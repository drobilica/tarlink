// Package install implements TarLink's per-application transactional lifecycle.
package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/drobilica/tarlink/internal/appimage"
	"github.com/drobilica/tarlink/internal/archive"
	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integration"
	"github.com/drobilica/tarlink/internal/integrity"
	"github.com/drobilica/tarlink/internal/locking"
	"github.com/drobilica/tarlink/internal/manifest"
	taruntime "github.com/drobilica/tarlink/internal/runtime"
	"github.com/drobilica/tarlink/internal/standalone"
	"github.com/drobilica/tarlink/internal/state"
)

var (
	ErrAlreadyInstalled = errors.New("application is already installed")
	ErrNotInstalled     = errors.New("application is not installed")
	ErrNoUpdate         = errors.New("no update is available")
	ErrPinned           = errors.New("application is pinned")
	ErrNoPrevious       = errors.New("no previous version is retained")
	ErrConflict         = errors.New("unexpected filesystem conflict")
)

type UninstallConflictError struct {
	Path string
}

func (e *UninstallConflictError) Error() string {
	return fmt.Sprintf("integration path is occupied by a non-TarLink file: %s", e.Path)
}

func (e *UninstallConflictError) Unwrap() error { return integration.ErrConflict }

const (
	// remoteIconFile is the reserved basename where a verified remote
	// desktop icon is retained inside each version payload so activation,
	// doctor checks, and rollback never need the network again.
	remoteIconFile = ".tarlink-icon"
	// maxRemoteIconBytes bounds remote desktop icon downloads. The manifest
	// URL must reference a PNG or SVG and the archive source limit is identical.
	maxRemoteIconBytes = 4 << 20
)

type Progress func(stage string, current, total int64)
type SubjectProgress func(stage, subject string, current, total int64)

type Outcome struct {
	State    state.State
	Warnings []string
}

// materializedArtifact is a validated application tree that remains private
// to the staging directory. Publishing it and changing activation/state are a
// separate transaction phase.
type materializedArtifact struct {
	stage           string
	applicationRoot string
	// iconSource is the relative source path of the desktop icon inside the
	// version payload. It is either the declared archive path or the reserved
	// retained remote-icon file.
	iconSource string
	// iconSize is the hicolor raster size of a remote PNG icon; SVG and
	// archive-contained icons use zero so SVG maps to scalable.
	iconSize int
}

// Options carries lifecycle metadata selected by the application service. The
// installer does not resolve channels or versions; it only persists the
// already-validated choice alongside the installation transaction.
type Options struct {
	Channel string
	// Explicit permits a deliberate target change while pinned. It is set by
	// the service only for an explicit channel/version selector.
	Explicit bool
	// Pinned is only meaningful for an existing installation. A fresh install
	// starts unpinned, while updates preserve the existing pin unless callers
	// explicitly change it through state management.
	Pinned *bool
}

type Manager struct {
	Layout      filesystem.Layout
	Client      *download.Client
	Limits      archive.Limits
	LockTimeout time.Duration
	fail        func(stage string) error
	writeState  func(filesystem.Layout, state.State) (bool, error)
}

func New(layout filesystem.Layout, client *download.Client) *Manager {
	if client == nil {
		client = download.NewClient()
	}
	return &Manager{Layout: layout, Client: client, Limits: archive.DefaultLimits()}
}

// ensureArtifactCache points the shared download client at the canonical
// verified-blob cache for this layout when the caller supplied a client without
// one. It is a no-op once configured and never overrides an explicit root.
func (manager *Manager) ensureArtifactCache() {
	if manager.Client == nil {
		manager.Client = download.NewClient()
	}
	if manager.Client.ArtifactCache == "" && manager.Layout.Cache != "" {
		manager.Client.ArtifactCache = manager.Layout.ArtifactCacheRoot()
	}
}

func (manager *Manager) Install(ctx context.Context, item *manifest.Manifest, progress Progress) (Outcome, error) {
	return manager.InstallWithOptions(ctx, item, Options{}, progress)
}

func (manager *Manager) InstallWithOptions(ctx context.Context, item *manifest.Manifest, options Options, progress Progress) (Outcome, error) {
	return manager.InstallWithOptionsSubject(ctx, item, options, func(stage, _ string, current, total int64) { manager.report(progress, stage, current, total) })
}

func (manager *Manager) InstallWithOptionsSubject(ctx context.Context, item *manifest.Manifest, options Options, progress SubjectProgress) (Outcome, error) {
	var outcome Outcome
	err := manager.WithLifecycle(ctx, func() error {
		var err error
		outcome, err = manager.installUnlocked(ctx, item, nil, options, progress)
		return err
	})
	return outcome, err
}

func (manager *Manager) installUnlocked(ctx context.Context, item *manifest.Manifest, installed *state.State, options Options, progress SubjectProgress) (Outcome, error) {
	if item == nil {
		return Outcome{}, errors.New("manifest is nil")
	}
	if err := item.Validate(); err != nil {
		return Outcome{}, fmt.Errorf("invalid manifest: %w", err)
	}
	if err := manager.Layout.Ensure(); err != nil {
		return Outcome{}, err
	}
	lock, err := manager.lock(ctx, item.ID)
	if err != nil {
		return Outcome{}, err
	}
	defer lock.Release()
	statePath, err := manager.Layout.StatePath(item.ID)
	if err != nil {
		return Outcome{}, err
	}
	if _, err := state.Load(statePath); err == nil {
		return Outcome{}, ErrAlreadyInstalled
	} else if !os.IsNotExist(err) {
		return Outcome{}, err
	}
	appRoot := filepath.Join(manager.Layout.Apps, item.ID)
	if _, err := os.Lstat(appRoot); err == nil {
		return Outcome{}, fmt.Errorf("%w: untracked application directory %s", ErrConflict, appRoot)
	} else if !os.IsNotExist(err) {
		return Outcome{}, err
	}
	return manager.installVersion(ctx, item, installed, options, progress)
}

func (manager *Manager) Update(ctx context.Context, item *manifest.Manifest, progress Progress) (Outcome, error) {
	return manager.UpdateWithOptions(ctx, item, Options{}, progress)
}

func (manager *Manager) UpdateWithOptions(ctx context.Context, item *manifest.Manifest, options Options, progress Progress) (Outcome, error) {
	return manager.UpdateWithOptionsSubject(ctx, item, options, func(stage, _ string, current, total int64) { manager.report(progress, stage, current, total) })
}

func (manager *Manager) UpdateWithOptionsSubject(ctx context.Context, item *manifest.Manifest, options Options, progress SubjectProgress) (Outcome, error) {
	var outcome Outcome
	err := manager.WithLifecycle(ctx, func() error {
		var err error
		outcome, err = manager.updateUnlocked(ctx, item, options, nil, progress)
		return err
	})
	return outcome, err
}

// UpdatePlannedUnderLifecycle applies a frozen update. The caller must hold
// WithLifecycle while revalidating registry targets and applying the batch.
func (manager *Manager) UpdatePlannedUnderLifecycle(ctx context.Context, item *manifest.Manifest, options Options, expected state.State, progress SubjectProgress) (Outcome, error) {
	return manager.updateUnlocked(ctx, item, options, &expected, progress)
}

func (manager *Manager) updateUnlocked(ctx context.Context, item *manifest.Manifest, options Options, expected *state.State, progress SubjectProgress) (Outcome, error) {
	if item == nil {
		return Outcome{}, errors.New("manifest is nil")
	}
	if err := item.Validate(); err != nil {
		return Outcome{}, fmt.Errorf("invalid manifest: %w", err)
	}
	lock, err := manager.lock(ctx, item.ID)
	if err != nil {
		return Outcome{}, err
	}
	defer lock.Release()
	if err := manager.validateManagedRoots(); err != nil {
		return Outcome{}, err
	}
	installed, err := state.LoadForApp(manager.Layout, item.ID)
	if os.IsNotExist(err) {
		return Outcome{}, ErrNotInstalled
	}
	if err != nil {
		return Outcome{}, err
	}
	if installed.Authority != item.Authority {
		return Outcome{}, errors.New("package authority cannot change during update")
	}
	if expected != nil && !reflect.DeepEqual(installed, *expected) {
		return Outcome{}, fmt.Errorf("%w: installed state changed since update planning", ErrConflict)
	}
	if installed.Pinned && !options.Explicit {
		return Outcome{}, ErrPinned
	}
	if err := manager.validateManagedApp(item.ID); err != nil {
		return Outcome{}, err
	}
	itemFingerprint, err := item.ResolvedPackageFingerprint()
	if err != nil {
		return Outcome{}, fmt.Errorf("fingerprint manifest: %w", err)
	}
	if installed.Current == item.Release.Version && installed.CurrentFingerprint == itemFingerprint {
		return Outcome{}, ErrNoUpdate
	}
	if installed.Previous == item.Release.Version && installed.PreviousFingerprint == itemFingerprint {
		return manager.activateRetained(item.ID, installed, progress)
	}
	if err := manager.protectPortableData(item.ID); err != nil {
		return Outcome{}, err
	}
	return manager.installVersion(ctx, item, &installed, options, progress)
}

func (manager *Manager) Rollback(ctx context.Context, appID string, progress Progress) (Outcome, error) {
	return manager.RollbackSubject(ctx, appID, func(stage, _ string, current, total int64) { manager.report(progress, stage, current, total) })
}

func (manager *Manager) RollbackSubject(ctx context.Context, appID string, progress SubjectProgress) (Outcome, error) {
	var outcome Outcome
	err := manager.WithLifecycle(ctx, func() error {
		var err error
		outcome, err = manager.rollbackUnlocked(ctx, appID, progress)
		return err
	})
	return outcome, err
}

func (manager *Manager) rollbackUnlocked(ctx context.Context, appID string, progress SubjectProgress) (Outcome, error) {
	lock, err := manager.lock(ctx, appID)
	if err != nil {
		return Outcome{}, err
	}
	defer lock.Release()
	if err := manager.validateManagedRoots(); err != nil {
		return Outcome{}, err
	}
	installed, err := state.LoadForApp(manager.Layout, appID)
	if os.IsNotExist(err) {
		return Outcome{}, ErrNotInstalled
	}
	if err != nil {
		return Outcome{}, err
	}
	if err := manager.validateManagedApp(appID); err != nil {
		return Outcome{}, err
	}
	if installed.Previous == "" {
		return Outcome{}, ErrNoPrevious
	}
	return manager.activateRetained(appID, installed, progress)
}

// SetPinned updates only the pin bit under the same lifecycle and per-app
// locks used by install/update, after validating the complete managed state.
func (manager *Manager) SetPinned(ctx context.Context, appID string, pinned bool) error {
	return manager.WithLifecycle(ctx, func() error {
		lock, err := manager.lock(ctx, appID)
		if err != nil {
			return err
		}
		defer lock.Release()
		installed, err := state.LoadForApp(manager.Layout, appID)
		if err != nil {
			return err
		}
		if err := installed.ValidateForLayout(manager.Layout); err != nil {
			return err
		}
		if err := manager.validateManagedApp(appID); err != nil {
			return err
		}
		installed.Pinned = pinned
		_, err = manager.persistState(installed)
		return err
	})
}

func (manager *Manager) WithLifecycle(ctx context.Context, operation func() error) error {
	return manager.withLock(ctx, func() error {
		if err := manager.Pending(); err != nil {
			return err
		}
		if operation == nil {
			return errors.New("lifecycle operation is nil")
		}
		return operation()
	})
}

func (manager *Manager) withLock(ctx context.Context, operation func() error) error {
	timeout := manager.LockTimeout
	if timeout <= 0 {
		timeout = locking.DefaultTimeout
	}
	lock, err := locking.AcquireDirectoryWithTimeout(ctx, manager.Layout.Home, timeout)
	if errors.Is(err, locking.ErrConflict) {
		return fmt.Errorf("another TarLink operation is busy after %s. Retry when it finishes: %w", timeout, err)
	}
	if err != nil {
		return err
	}
	operationErr := operation()
	if releaseErr := lock.Release(); releaseErr != nil {
		return errors.Join(operationErr, releaseErr)
	}
	return operationErr
}

func removeStateFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("state path is not a regular file")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (manager *Manager) installVersion(ctx context.Context, item *manifest.Manifest, installed *state.State, options Options, progress SubjectProgress) (outcome Outcome, returnErr error) {
	manager.ensureArtifactCache()
	if err := manager.PreflightOffline(ctx, []*manifest.Manifest{item}); err != nil {
		return Outcome{}, err
	}
	if item.Runtime != nil {
		if _, _, err := taruntime.Ensure(ctx, manager.Layout, manager.Client, item.Runtime, func(stage string, current, total int64) { manager.report(progress, stage, current, total, "runtime") }); err != nil {
			return Outcome{}, fmt.Errorf("install runtime: %w", err)
		}
	}
	materialized, err := manager.materializeArtifact(ctx, item, progress)
	if err != nil {
		return Outcome{}, err
	}
	defer func() {
		if cleanupErr := filesystem.SafeRemove(manager.Layout.Apps, materialized.stage); cleanupErr != nil && returnErr == nil {
			returnErr = cleanupErr
		}
	}()
	return manager.activateMaterialized(item, installed, options, progress, materialized)
}

// materializeArtifact acquires, verifies, extracts, and validates an artifact
// into a private staging directory. It never publishes application files or
// changes integration, activation, or state.
func (manager *Manager) materializeArtifact(ctx context.Context, item *manifest.Manifest, progress SubjectProgress) (materializedArtifact, error) {
	manager.report(progress, "downloading", 0, 0)
	manager.ensureArtifactCache()
	verification := item.Release.Verification
	artifact, err := manager.Client.AcquireVerified(ctx, download.VerifiedRequest{
		URL: item.Release.URL, Algorithm: verification.Algorithm, Digest: verification.Digest,
		ReportProgress: func(current, total int64) { manager.report(progress, "downloading", current, total) },
	})
	if err != nil {
		return materializedArtifact{}, err
	}
	defer artifact.Close()
	manager.report(progress, "verifying", 0, 0)
	if err := manager.inject("after_download"); err != nil {
		return materializedArtifact{}, err
	}

	stage, err := os.MkdirTemp(manager.Layout.Apps, ".staging-"+item.ID+"-*")
	if err != nil {
		return materializedArtifact{}, err
	}
	materialized := materializedArtifact{stage: stage}
	cleanup := true
	defer func() {
		if cleanup {
			_ = filesystem.SafeRemove(manager.Layout.Apps, stage)
		}
	}()
	var applicationRoot string
	if item.Release.Archive == "elf" || item.Release.Archive == "appimage" {
		if item.Release.Archive == "elf" {
			info, err := artifact.File.Stat()
			if err != nil {
				return materializedArtifact{}, err
			}
			if err := standalone.Validate(artifact.File, info.Size(), item.Platform.Arch); err != nil {
				return materializedArtifact{}, err
			}
		} else {
			manager.report(progress, "validating-appimage", 0, 0)
			if err := appimage.ValidateReader(artifact.File, item.Platform.Arch); err != nil {
				return materializedArtifact{}, err
			}
		}
		applicationRoot = stage
		if _, err := artifact.File.Seek(0, io.SeekStart); err != nil {
			return materializedArtifact{}, err
		}
		destination := filepath.Join(stage, item.Release.Archive)
		out, createErr := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
		if createErr == nil {
			_, createErr = io.Copy(out, artifact.File)
			closeErr := out.Close()
			if createErr == nil {
				createErr = closeErr
			}
		}
		if createErr != nil {
			return materializedArtifact{}, fmt.Errorf("stage executable: %w", createErr)
		}
		if err := os.Chmod(destination, 0o755); err != nil {
			return materializedArtifact{}, fmt.Errorf("set executable permission: %w", err)
		}
	} else {
		outer := filepath.Join(stage, "outer")
		if err := os.Mkdir(outer, 0o700); err != nil {
			return materializedArtifact{}, err
		}
		extracted := outer
		manager.report(progress, "extracting", 0, 0)
		if !item.Release.NestedArchive.IsZero() {
			final := filepath.Join(stage, "final")
			if err := os.Mkdir(final, 0o700); err != nil {
				return materializedArtifact{}, err
			}
			if err := archive.ExtractNestedWithProgress(ctx, artifact.File, outer, final, archive.Format(item.Release.Archive), item.Release.NestedArchive.Path, archive.Format(item.Release.NestedArchive.Archive), manager.Limits, func(stage string, current, total int64) {
				progressStage := "extracting"
				if stage == archive.ProgressPreparing {
					progressStage = "extracting-preparing"
				}
				manager.report(progress, progressStage, current, total)
			}); err != nil {
				return materializedArtifact{}, err
			}
			extracted = final
		} else if err := archive.ExtractWithProgress(ctx, artifact.File, outer, archive.Format(item.Release.Archive), manager.Limits, func(stage string, current, total int64) {
			progressStage := "extracting"
			if stage == archive.ProgressPreparing {
				progressStage = "extracting-preparing"
			}
			manager.report(progress, progressStage, current, total)
		}); err != nil {
			return materializedArtifact{}, err
		}
		applicationRoot, err = normalizedApplicationRoot(extracted)
		if err != nil {
			return materializedArtifact{}, err
		}
	}
	for _, executable := range item.Application.Executables {
		if err := validateExecutable(applicationRoot, executable.Path); err != nil {
			return materializedArtifact{}, fmt.Errorf("application %s release %q (%s/%s) executable %q: %w", item.ID, item.Release.Version, item.Platform.OS, item.Platform.Arch, executable.Name, err)
		}
	}
	if !item.Desktop.Icon.IsZero() {
		iconSource, iconSize, err := manager.materializeIcon(ctx, item, applicationRoot, progress)
		if err != nil {
			return materializedArtifact{}, err
		}
		materialized.iconSource = iconSource
		materialized.iconSize = iconSize
		if _, err := integration.IconDigest(applicationRoot, iconSource); err != nil {
			return materializedArtifact{}, fmt.Errorf("validate desktop icon: %w", err)
		}
	}
	if err := manager.inject("after_extract"); err != nil {
		return materializedArtifact{}, err
	}
	fingerprint, err := item.ResolvedPackageFingerprint()
	if err != nil {
		return materializedArtifact{}, err
	}
	if err := integrity.Record(ctx, applicationRoot, integrity.Identity{App: item.ID, Version: item.Release.Version, Fingerprint: fingerprint, AppImage: item.Release.Archive == "appimage"}); err != nil {
		return materializedArtifact{}, fmt.Errorf("record payload integrity: %w", err)
	}
	materialized.applicationRoot = applicationRoot
	cleanup = false
	return materialized, nil
}

// materializeIcon returns the relative icon source path inside the staged
// application root. Archive-contained icons are returned unchanged; remote
// PNG and SVG icons are downloaded through the same bounded artifact client
// and retained byte-for-byte at a format-specific reserved path inside the
// version payload. PNG dimensions determine the raster hicolor size; SVG is
// installed in the scalable hicolor directory after strict static-XML checks.
func (manager *Manager) materializeIcon(ctx context.Context, item *manifest.Manifest, applicationRoot string, progress SubjectProgress) (string, int, error) {
	if !item.Desktop.Icon.Remote() {
		return item.Desktop.Icon.Path, 0, nil
	}
	iconSource := remoteIconFile + item.Desktop.Icon.Extension()
	destination := filepath.Join(applicationRoot, iconSource)
	if _, err := os.Lstat(destination); err == nil {
		return "", 0, fmt.Errorf("%w: reserved icon path %q is occupied", ErrConflict, iconSource)
	} else if !os.IsNotExist(err) {
		return "", 0, err
	}
	manager.report(progress, "downloading", 0, 0, "remote-desktop-icon")
	manager.ensureArtifactCache()
	verified, err := manager.Client.AcquireVerified(ctx, download.VerifiedRequest{
		URL: item.Desktop.Icon.URL, Algorithm: "sha256", Digest: item.Desktop.Icon.SHA256,
		MaxBytes: maxRemoteIconBytes,
		ReportProgress: func(current, total int64) {
			manager.report(progress, "downloading", current, total, "remote-desktop-icon")
		},
	})
	if err != nil {
		return "", 0, fmt.Errorf("download desktop icon: %w", err)
	}
	defer verified.Close()
	content, err := io.ReadAll(io.LimitReader(verified.File, maxRemoteIconBytes+1))
	if err != nil {
		return "", 0, err
	}
	if int64(len(content)) > maxRemoteIconBytes {
		return "", 0, fmt.Errorf("%w: retained icon exceeds size limit", ErrConflict)
	}
	size, err := manifest.ValidateRemoteDesktopIcon(content, item.Desktop.Icon.Extension())
	if err != nil {
		return "", 0, fmt.Errorf("desktop icon: %w", err)
	}
	if err := writeRetainedIcon(destination, content); err != nil {
		return "", 0, err
	}
	return iconSource, size, nil
}

// writeRetainedIcon publishes already-verified icon bytes at the reserved
// payload path. The caller has proven the destination is unoccupied.
func writeRetainedIcon(destination string, content []byte) error {
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := out.Write(content); err != nil {
		_ = out.Close()
		_ = os.Remove(destination)
		return err
	}
	return out.Close()
}

func copyRuntime(value *manifest.Runtime) *manifest.Runtime {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func (manager *Manager) validateManagedApp(appID string) error {
	if err := filesystem.ValidateID(appID); err != nil {
		return err
	}
	if err := manager.validateManagedRoots(); err != nil {
		return err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, filepath.Join(manager.Layout.Apps, appID)); err != nil {
		return err
	}
	return nil
}

func (manager *Manager) validateManagedPackage(appID, version, fingerprint string) error {
	path, err := manager.Layout.PackagePath(appID, version, fingerprint)
	if err != nil {
		return err
	}
	return filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, path)
}

func (manager *Manager) validateManagedRoots() error {
	for _, path := range []string{manager.Layout.States, manager.Layout.Apps} {
		if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, path); err != nil {
			return err
		}
	}
	return nil
}

func (manager *Manager) persistState(installed state.State) (bool, error) {
	if manager.writeState != nil {
		return manager.writeState(manager.Layout, installed)
	}
	return state.WriteForAppWithCommit(manager.Layout, installed)
}

func (manager *Manager) integrationSpec(installed state.State, name string, categories []string) (integration.Spec, error) {
	appRoot := filepath.Join(manager.Layout.Apps, installed.App)
	spec := integration.Spec{
		ID: installed.App, Name: name, ApplicationRoot: appRoot,
		LocalBinDirectory: manager.Layout.Bin, DesktopDirectory: manager.Layout.Desktop, IconDirectory: manager.Layout.Icons,
		DesktopEnabled: installed.DesktopEnabled, DesktopCategories: categories, WorkingDirectory: installed.Integration.WorkingDirectory,
		DesktopSHA256:  installed.Integration.DesktopSHA256,
		IconSHA256:     installed.Integration.IconSHA256,
		IconSize:       installed.Integration.IconSize,
		IconSourceRoot: filepath.Join(appRoot, "current"), Icon: installed.Integration.IconSource,
	}
	for _, executable := range installed.Executables {
		spec.Executables = append(spec.Executables, integration.ExecutableSpec{Name: executable.Name, Path: executable.Path, CreateBinLink: executable.CreateBinLink})
	}
	expected := integration.ExpectedPaths(spec)
	if installed.Integration.DesktopExecutable != "" {
		if installed.Runtime != nil {
			spec.DesktopExecutable = filepath.Join(manager.Layout.Bin, "tarlink")
			spec.DesktopArguments = []string{"run", installed.App}
		} else {
			spec.DesktopExecutable = filepath.Join(appRoot, "current", executablePathState(installed.Executables, installed.Integration.DesktopExecutable))
		}
	} else if len(expected.Executables) > 0 {
		// State written before direct desktop targets used the bin link. Keep
		// that historical ownership digest valid long enough for the update
		// transaction to replace it with the new direct-target entry.
		spec.DesktopExecutable = expected.Executables[0].Link
	}
	if spec.Icon == "" && installed.Integration.IconFile != "" {
		spec.Icon = "icon" + filepath.Ext(installed.Integration.IconFile)
	}
	expected = integration.ExpectedPaths(spec)
	expectedDesktop := ""
	if installed.DesktopEnabled {
		expectedDesktop = expected.DesktopEntry
	}
	if installed.Integration.DesktopEntry != expectedDesktop || installed.Integration.IconFile != expected.IconFile || len(installed.Integration.Executables) != len(expected.Executables) {
		return integration.Spec{}, fmt.Errorf("%w: state integration paths do not match the canonical layout", ErrConflict)
	}
	for index, executable := range expected.Executables {
		recorded := installed.Integration.Executables[index]
		if recorded.Link != executable.Link || recorded.Target != executable.Target {
			return integration.Spec{}, fmt.Errorf("%w: executable integration paths do not match", ErrConflict)
		}
	}
	return spec, nil
}

func (manager *Manager) currentTarget(appID, version, fingerprint string) (string, error) {
	packagePath, err := manager.Layout.PackagePath(appID, version, fingerprint)
	if err != nil {
		return "", err
	}
	return filepath.Rel(filepath.Join(manager.Layout.Apps, appID), packagePath)
}

func manifestExecutables(values []manifest.Executable) []state.Executable {
	result := make([]state.Executable, 0, len(values))
	for _, value := range values {
		result = append(result, state.Executable{Name: value.Name, Path: value.Path, CreateBinLink: value.CreateBinLink})
	}
	return result
}

func findManifestExecutable(values []manifest.Executable, name string) manifest.Executable {
	for _, value := range values {
		if value.Name == name {
			return value
		}
	}
	return manifest.Executable{}
}

func desktopExecutableName(item *manifest.Manifest) string {
	if item.Desktop.Executable != "" {
		return item.Desktop.Executable
	}
	return item.Application.Executables[0].Name
}

func desktopExecutablePath(item *manifest.Manifest) string {
	return executablePath(item.Application.Executables, desktopExecutableName(item))
}

func executablePathState(values []state.Executable, name string) string {
	for _, value := range values {
		if value.Name == name {
			return value.Path
		}
	}
	return ""
}
func executablePath(values []manifest.Executable, name string) string {
	for _, value := range values {
		if value.Name == name {
			return value.Path
		}
	}
	return ""
}
func (manager *Manager) lock(ctx context.Context, appID string) (*locking.Lock, error) {
	if err := filesystem.ValidateID(appID); err != nil {
		return nil, err
	}
	return locking.AcquireAppWithTimeout(ctx, manager.Layout.Locks, appID, manager.LockTimeout)
}

func (manager *Manager) report(progress any, stage string, current, total int64, subject ...string) {
	resource := "package-artifact"
	if len(subject) != 0 {
		resource = subject[0]
	}
	switch callback := progress.(type) {
	case SubjectProgress:
		if callback != nil {
			callback(stage, resource, current, total)
		}
	case Progress:
		if callback != nil {
			callback(stage, current, total)
		}
	}
}

func (manager *Manager) inject(stage string) error {
	if manager.fail != nil {
		return manager.fail(stage)
	}
	return nil
}

func normalizedApplicationRoot(extracted string) (string, error) {
	entries, err := os.ReadDir(extracted)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", errors.New("archive extracted no files")
	}
	if len(entries) == 1 && entries[0].IsDir() && entries[0].Type()&os.ModeSymlink == 0 {
		return filepath.Join(extracted, entries[0].Name()), nil
	}
	return extracted, nil
}

func validateExecutable(root, executable string) error {
	if err := manifest.ValidateRelativePath(executable); err != nil {
		return err
	}
	target := filepath.Join(root, filepath.FromSlash(executable))
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == "." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("declared executable escapes extracted application")
	}
	current := root
	rootInfo, err := os.Lstat(current)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return errors.New("application root is not a real directory")
	}
	parts := strings.Split(filepath.FromSlash(executable), string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		parentInfo, parentErr := os.Lstat(current)
		if parentErr != nil || parentInfo.Mode()&os.ModeSymlink != 0 || !parentInfo.IsDir() {
			return errors.New("declared executable has an unsafe parent directory")
		}
	}
	info, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("declared executable does not exist: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("declared executable is not a regular file")
	}
	if err := os.Chmod(target, 0o755); err != nil {
		return fmt.Errorf("set declared executable permission: %w", err)
	}
	return nil
}

func switchCurrent(appRoot, expectedOld, next string) (func() error, error) {
	return switchCurrentWithSync(appRoot, expectedOld, next, syncDirectory)
}

// A failed directory flush gets one compensating rename. A second flush
// failure must leave the activation journal intact for explicit recovery.
func switchCurrentWithSync(appRoot, expectedOld, next string, flush func(string) error) (func() error, error) {
	if err := renameCurrent(appRoot, expectedOld, next); err != nil {
		return nil, err
	}
	current := filepath.Join(appRoot, "current")
	restore := func() error {
		if expectedOld == "" {
			info, err := os.Lstat(current)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink == 0 {
				return ErrConflict
			}
			target, err := os.Readlink(current)
			if err != nil || target != next {
				return ErrConflict
			}
			if err := os.Remove(current); err != nil {
				return err
			}
			return flush(appRoot)
		}
		if err := renameCurrent(appRoot, next, expectedOld); err != nil {
			return err
		}
		return flush(appRoot)
	}
	if err := flush(appRoot); err != nil {
		return nil, integration.JoinRollback(err, restore())
	}
	return restore, nil
}

func renameCurrent(appRoot, expectedOld, next string) error {
	current := filepath.Join(appRoot, "current")
	if expectedOld == "" {
		if _, err := os.Lstat(current); err == nil {
			return fmt.Errorf("%w: current already exists", ErrConflict)
		} else if !os.IsNotExist(err) {
			return err
		}
	} else {
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%w: current is not the expected symlink", ErrConflict)
		}
		target, err := os.Readlink(current)
		if err != nil || target != expectedOld {
			return fmt.Errorf("%w: current points to an unexpected version", ErrConflict)
		}
	}
	nextInfo, err := os.Lstat(filepath.Join(appRoot, next))
	if err != nil {
		return fmt.Errorf("activate version: %w", err)
	}
	if nextInfo.Mode()&os.ModeSymlink != 0 || !nextInfo.IsDir() {
		return fmt.Errorf("%w: activated version is not a real directory", ErrConflict)
	}
	temporary, err := os.CreateTemp(appRoot, ".current-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Remove(temporaryPath); err != nil {
		return err
	}
	if err := os.Symlink(next, temporaryPath); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, current); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
