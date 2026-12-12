package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integration"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/state"
	"golang.org/x/sys/unix"
)

// activateMaterialized publishes a validated staged application and commits
// its integration, active version, state, and retention policy atomically.
//
// Each phase pushes the undo for its change onto one ordered stack as soon as
// the change exists. Until the state write commits, any failure unwinds the
// stack newest first: the current link, then integration, then the package
// directory and application root.
func (manager *Manager) activateMaterialized(item *manifest.Manifest, installed *state.State, options Options, progress SubjectProgress, materialized materializedArtifact) (outcome Outcome, returnErr error) {
	itemFingerprint, err := item.ResolvedPackageFingerprint()
	if err != nil {
		return Outcome{}, fmt.Errorf("fingerprint manifest: %w", err)
	}
	candidate, err := manager.Layout.PackagePath(item.ID, item.Release.Version, itemFingerprint)
	if err != nil {
		return Outcome{}, err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, filepath.Dir(candidate)); err != nil && !os.IsNotExist(err) {
		return Outcome{}, err
	}
	if _, err := os.Lstat(candidate); err == nil {
		return Outcome{}, fmt.Errorf("%w: package directory already exists", ErrConflict)
	} else if !os.IsNotExist(err) {
		return Outcome{}, err
	}
	prepared, err := manager.materializedIntegrationSpec(item, filepath.Join(manager.Layout.Apps, item.ID), materialized.applicationRoot, materialized)
	if err != nil {
		return Outcome{}, err
	}
	intent := materializedState(item, installed, options, itemFingerprint, prepared, integration.ExpectedPaths(prepared), materialized.iconSource)
	if err := manager.beginActivation(installed, intent); err != nil {
		return Outcome{}, err
	}
	defer func() {
		if !errors.Is(returnErr, integration.ErrRollbackIncomplete) {
			returnErr = errors.Join(returnErr, manager.finishActivation())
		}
	}()
	var undo activationUndo
	committed := false
	defer func() {
		if !committed {
			returnErr = undo.unwind(returnErr)
		}
	}()

	appRoot, finalPath, err := manager.publishPackage(item, itemFingerprint, materialized.applicationRoot, progress, &undo)
	if err != nil {
		return Outcome{}, err
	}

	if err := manager.inject("after_package"); err != nil {
		return Outcome{}, err
	}
	manager.report(progress, "integrating", 0, 0)
	spec, err := manager.materializedIntegrationSpec(item, appRoot, finalPath, materialized)
	if err != nil {
		return Outcome{}, err
	}
	spec, paths, err := manager.integrateMaterialized(spec, installed, &undo)
	if err != nil {
		return Outcome{}, err
	}
	if err := manager.inject("after_integration"); err != nil {
		return Outcome{}, err
	}

	if err := manager.activateMaterializedCurrent(item, installed, itemFingerprint, appRoot, progress, &undo); err != nil {
		return Outcome{}, err
	}
	if err := manager.inject("after_activation"); err != nil {
		return Outcome{}, err
	}

	newState := materializedState(item, installed, options, itemFingerprint, spec, paths, materialized.iconSource)
	if !reflect.DeepEqual(newState, intent) {
		return Outcome{}, errors.New("activation differs from journal")
	}
	if err := manager.inject("before_state"); err != nil {
		return Outcome{}, err
	}
	stateCommitted, stateErr := manager.persistState(newState)
	if stateCommitted {
		committed = true
		outcome.State = newState
	}
	if stateErr != nil {
		return outcome, stateErr
	}

	if err := manager.inject("after_state"); err != nil {
		return outcome, err
	}
	outcome.Warnings = manager.removeSupersededPackage(item.ID, installed, newState, appRoot, progress)
	return outcome, nil
}

// activationUndo is the ordered undo stack of a materialized activation.
// Unwinding runs the undos newest first and joins each failure into the
// activation error; best-effort undos always report nil.
type activationUndo []func() error

func (undo *activationUndo) push(step func() error) {
	*undo = append(*undo, step)
}

func (undo activationUndo) unwind(err error) error {
	for index := len(undo) - 1; index >= 0; index-- {
		err = integration.JoinRollback(err, undo[index]())
	}
	return err
}

// removeEmptyDirectory removes a directory this run created. A directory that
// is already gone or still holds other content (an existing installation, or a
// payload whose own removal failed and was reported) is not an undo failure.
func removeEmptyDirectory(path string) error {
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) || errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return nil
	}
	return err
}

// publishPackage moves the staged application root into its versioned package
// directory, creating the application root and version directory when they
// are absent. It pushes undos that remove the application root and version
// directory it created and the published package directory.
func (manager *Manager) publishPackage(item *manifest.Manifest, fingerprint, applicationRoot string, progress SubjectProgress, undo *activationUndo) (string, string, error) {
	appRoot := filepath.Join(manager.Layout.Apps, item.ID)
	appRootCreated := false
	if _, err := os.Lstat(appRoot); os.IsNotExist(err) {
		if err := os.Mkdir(appRoot, 0o700); err != nil {
			return "", "", err
		}
		appRootCreated = true
	} else if err != nil {
		return "", "", err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, appRoot); err != nil {
		return "", "", err
	}
	undo.push(func() error {
		if appRootCreated {
			return removeEmptyDirectory(appRoot)
		}
		return nil
	})
	finalPath, err := manager.Layout.PackagePath(item.ID, item.Release.Version, fingerprint)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(finalPath); err == nil {
		return "", "", fmt.Errorf("%w: package directory already exists", ErrConflict)
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	// Each directory this run creates (app root, version directory) has its own
	// undo; the package undo removes only the package. An existing version
	// directory must be an owned real directory, never a symlink.
	parentCreated := false
	if parent := filepath.Dir(finalPath); parent != appRoot {
		if _, err := os.Lstat(parent); os.IsNotExist(err) {
			parentCreated = true
		} else if err != nil {
			return "", "", err
		} else if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, parent); err != nil {
			// A planted symlink here would send the package outside the tree.
			return "", "", err
		}
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return "", "", err
		}
		if parentCreated {
			undo.push(func() error { return removeEmptyDirectory(parent) })
		}
	}
	manager.report(progress, "installing", 0, 0)
	if err := os.Rename(applicationRoot, finalPath); err != nil {
		return "", "", fmt.Errorf("publish version: %w", err)
	}
	undo.push(func() error {
		if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, finalPath); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if err := protectPackage(finalPath); err != nil {
			return err
		}
		if err := filesystem.SafeRemove(appRoot, finalPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, finalPath); err != nil {
		return "", "", err
	}
	if err := syncDirectory(filepath.Dir(finalPath)); err != nil {
		return "", "", err
	}
	if err := syncDirectory(appRoot); err != nil {
		return "", "", err
	}
	return appRoot, finalPath, nil
}

// materializedIntegrationSpec describes the integration of the package
// published at finalPath, including the expected desktop and icon digests.
func (manager *Manager) materializedIntegrationSpec(item *manifest.Manifest, appRoot, finalPath string, materialized materializedArtifact) (integration.Spec, error) {
	spec := integration.Spec{
		ID: item.ID, Name: item.Name,
		ApplicationRoot: appRoot, LocalBinDirectory: manager.Layout.Bin,
		DesktopDirectory: manager.Layout.Desktop, IconDirectory: manager.Layout.Icons,
		Icon: materialized.iconSource, IconSize: materialized.iconSize, IconSourceRoot: finalPath, DesktopEnabled: item.Desktop.Enabled,
		DesktopCategories: item.Desktop.Categories, WorkingDirectory: item.Desktop.WorkingDirectory == "application-root",
	}
	for _, executable := range item.Application.Executables {
		spec.Executables = append(spec.Executables, integration.ExecutableSpec{Name: executable.Name, Path: executable.Path, CreateBinLink: executable.CreateBinLink})
	}
	spec.DesktopExecutable = filepath.Join(manager.Layout.Apps, item.ID, "current", desktopExecutablePath(item))
	if item.Runtime != nil {
		spec.DesktopExecutable = filepath.Join(manager.Layout.Bin, "tarlink")
		spec.DesktopArguments = []string{"run", item.ID}
	}
	if spec.DesktopEnabled {
		spec.DesktopSHA256 = integration.DesktopDigest(spec, integration.ExpectedPaths(spec).Executables[0].Link)
	}
	if spec.Icon != "" {
		var err error
		spec.IconSHA256, err = integration.IconDigest(spec.IconSourceRoot, spec.Icon)
		if err != nil {
			return integration.Spec{}, err
		}
	}
	return spec, nil
}

// integrateMaterialized creates the integration for a fresh install or
// replaces the owned integration of an update, and pushes the integration
// cleanup, whose failure is reported as an incomplete rollback. It returns
// the spec as recorded in state.
func (manager *Manager) integrateMaterialized(spec integration.Spec, installed *state.State, undo *activationUndo) (integration.Spec, integration.Paths, error) {
	var paths integration.Paths
	var cleanupIntegration func() error
	var err error
	if installed == nil {
		paths, cleanupIntegration, err = integration.Ensure(spec)
		if err != nil {
			return integration.Spec{}, integration.Paths{}, err
		}
	} else {
		existingSpec, specErr := manager.integrationSpec(*installed, "", nil)
		if specErr != nil {
			return integration.Spec{}, integration.Paths{}, specErr
		}
		if err := integration.ValidateOwned(existingSpec); err != nil {
			return integration.Spec{}, integration.Paths{}, err
		}
		if spec.DesktopEnabled {
			spec.DesktopSHA256 = integration.DesktopDigest(spec, integration.ExpectedPaths(spec).Executables[0].Link)
		} else {
			spec.DesktopSHA256 = ""
		}
		paths, cleanupIntegration, err = integration.Update(spec, existingSpec)
		if err != nil {
			return integration.Spec{}, integration.Paths{}, err
		}
		spec.DesktopEnabled = installed.DesktopEnabled
	}
	undo.push(cleanupIntegration)
	return spec, paths, nil
}

// activateMaterializedCurrent switches the current link from the installed
// version, if any, to the published package and pushes its restore, whose
// failure is reported as an incomplete rollback.
func (manager *Manager) activateMaterializedCurrent(item *manifest.Manifest, installed *state.State, fingerprint, appRoot string, progress SubjectProgress, undo *activationUndo) error {
	manager.report(progress, "activating", 0, 0)
	oldTarget := ""
	if installed != nil {
		var err error
		oldTarget, err = manager.currentTarget(item.ID, installed.Current, installed.CurrentFingerprint)
		if err != nil {
			return err
		}
	}
	newTarget, err := manager.currentTarget(item.ID, item.Release.Version, fingerprint)
	if err != nil {
		return err
	}
	restore, err := switchCurrent(appRoot, oldTarget, newTarget)
	if err != nil {
		return err
	}
	undo.push(restore)
	return nil
}

// materializedState builds the state recorded for the activated package; the
// installed version, if any, becomes the previous one.
func materializedState(item *manifest.Manifest, installed *state.State, options Options, fingerprint string, spec integration.Spec, paths integration.Paths, iconSource string) state.State {
	desktopEnabled := item.Desktop.Enabled
	desktopPath := ""
	if desktopEnabled {
		desktopPath = paths.DesktopEntry
	}
	channel := options.Channel
	if channel == "" && installed != nil {
		channel = installed.Channel
	}
	pinned := false
	if installed != nil {
		pinned = installed.Pinned
	}
	if options.Pinned != nil {
		pinned = *options.Pinned
	}
	newState := state.State{
		Authority: item.Authority,
		Schema:    state.Schema, App: item.ID, Current: item.Release.Version, CurrentFingerprint: fingerprint,
		Channel: channel, Pinned: pinned,
		Executables: manifestExecutables(item.Application.Executables), Artifact: item.Release.Archive, DesktopEnabled: desktopEnabled,
		Runtime: copyRuntime(item.Runtime),
		Integration: state.Integration{
			DesktopEntry:      desktopPath,
			DesktopSHA256:     spec.DesktopSHA256,
			DesktopExecutable: desktopExecutableName(item),
			WorkingDirectory:  spec.WorkingDirectory,
			IconFile:          paths.IconFile, IconSHA256: spec.IconSHA256,
			IconSize: spec.IconSize, IconSource: iconSource,
		},
	}
	if installed != nil {
		newState.Previous = installed.Current
		newState.PreviousFingerprint = installed.CurrentFingerprint
		newState.PreviousArtifact = installed.Artifact
		newState.PreviousChannel = installed.Channel
		newState.PreviousRuntime = copyRuntime(installed.Runtime)
	}
	for _, executable := range paths.Executables {
		value := findManifestExecutable(item.Application.Executables, executable.Name)
		newState.Integration.Executables = append(newState.Integration.Executables, state.ExecutableIntegration{Name: executable.Name, Path: executablePath(item.Application.Executables, executable.Name), Link: executable.Link, Target: executable.Target, CreateBinLink: value.CreateBinLink})
	}
	if installed != nil && desktopEnabled {
		newState.Integration.PreviousIconFile = installed.Integration.IconFile
		newState.Integration.PreviousIconSHA256 = installed.Integration.IconSHA256
		newState.Integration.PreviousIconSize = installed.Integration.IconSize
		newState.Integration.PreviousIconSource = installed.Integration.IconSource
	}
	return newState
}

// removeSupersededPackage enforces current-plus-one-previous retention after
// a committed update by removing the formerly previous package when it is
// neither the new current nor the new previous package. Failures are
// returned as warnings because the activation has already committed.
func (manager *Manager) removeSupersededPackage(appID string, installed *state.State, newState state.State, appRoot string, progress SubjectProgress) []string {
	if installed == nil || installed.Previous == "" {
		return nil
	}
	previousVersion := installed.Previous
	if (previousVersion == newState.Current && installed.PreviousFingerprint == newState.CurrentFingerprint) ||
		(previousVersion == newState.Previous && installed.PreviousFingerprint == newState.PreviousFingerprint) {
		return nil
	}
	manager.report(progress, "cleaning", 0, 0)
	oldPath, err := manager.Layout.PackagePath(appID, previousVersion, installed.PreviousFingerprint)
	if err != nil {
		return []string{err.Error()}
	}
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, oldPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []string{err.Error()}
	}
	if err := protectPackage(oldPath); err != nil {
		return []string{err.Error()}
	}
	if err := filesystem.SafeRemove(appRoot, oldPath); err != nil {
		return []string{err.Error()}
	}
	return nil
}

func (manager *Manager) activateRetained(appID string, installed state.State, progress SubjectProgress) (_ Outcome, returnErr error) {
	appRoot := filepath.Join(manager.Layout.Apps, appID)
	if err := manager.validateManagedApp(appID); err != nil {
		return Outcome{}, err
	}
	for _, packageRef := range []struct{ version, fingerprint string }{{installed.Current, installed.CurrentFingerprint}, {installed.Previous, installed.PreviousFingerprint}} {
		if packageRef.version == "" {
			continue
		}
		if err := manager.validateManagedPackage(appID, packageRef.version, packageRef.fingerprint); err != nil {
			return Outcome{}, err
		}
	}
	retained, err := manager.Layout.PackagePath(appID, installed.Previous, installed.PreviousFingerprint)
	if err != nil {
		return Outcome{}, err
	}
	for _, executable := range installed.Executables {
		if err := validateExecutable(retained, executable.Path); err != nil {
			return Outcome{}, fmt.Errorf("application %s release %q executable %q: %w", appID, installed.Previous, executable.Name, err)
		}
	}
	spec, err := manager.integrationSpec(installed, "", nil)
	if err != nil {
		return Outcome{}, err
	}
	if err := integration.ValidateOwned(spec); err != nil {
		return Outcome{}, err
	}
	manager.report(progress, "activating", 0, 0)
	currentTarget, err := manager.currentTarget(appID, installed.Current, installed.CurrentFingerprint)
	if err != nil {
		return Outcome{}, err
	}
	previousTarget, err := manager.currentTarget(appID, installed.Previous, installed.PreviousFingerprint)
	if err != nil {
		return Outcome{}, err
	}
	next := installed
	next.Current, next.Previous = next.Previous, next.Current
	next.CurrentFingerprint, next.PreviousFingerprint = next.PreviousFingerprint, next.CurrentFingerprint
	next.Artifact, next.PreviousArtifact = next.PreviousArtifact, next.Artifact
	next.Runtime, next.PreviousRuntime = next.PreviousRuntime, next.Runtime
	next.Channel, next.PreviousChannel = next.PreviousChannel, next.Channel
	next.Integration.IconFile, next.Integration.PreviousIconFile = next.Integration.PreviousIconFile, next.Integration.IconFile
	next.Integration.IconSHA256, next.Integration.PreviousIconSHA256 = next.Integration.PreviousIconSHA256, next.Integration.IconSHA256
	next.Integration.IconSize, next.Integration.PreviousIconSize = next.Integration.PreviousIconSize, next.Integration.IconSize
	next.Integration.IconSource, next.Integration.PreviousIconSource = next.Integration.PreviousIconSource, next.Integration.IconSource
	if err := manager.beginActivation(&installed, next); err != nil {
		return Outcome{}, err
	}
	defer func() {
		if !errors.Is(returnErr, integration.ErrRollbackIncomplete) {
			returnErr = errors.Join(returnErr, manager.finishActivation())
		}
	}()
	restore, err := switchCurrent(appRoot, currentTarget, previousTarget)
	if err != nil {
		return Outcome{}, err
	}
	if err := manager.inject("rollback_after_switch"); err != nil {
		return Outcome{}, integration.JoinRollback(err, restore())
	}
	nextSpec := spec
	nextSpec.Icon = installed.Integration.PreviousIconSource
	if nextSpec.Icon == "" && installed.Integration.PreviousIconFile != "" {
		nextSpec.Icon = "icon" + filepath.Ext(installed.Integration.PreviousIconFile)
	}
	nextSpec.IconSHA256 = installed.Integration.PreviousIconSHA256
	nextSpec.IconSize = installed.Integration.PreviousIconSize
	// The previous version's payload is a real directory; the retained icon
	// bytes live inside it so rollback needs no network. The switched current
	// link itself is a symlink and is never used as an icon source root.
	nextSpec.IconSourceRoot, err = manager.Layout.PackagePath(appID, installed.Previous, installed.PreviousFingerprint)
	if err != nil {
		return Outcome{}, integration.JoinRollback(err, restore())
	}
	iconRestore, err := integration.SwitchIcon(spec, nextSpec)
	if err != nil {
		return Outcome{}, integration.JoinRollback(err, restore())
	}
	iconCommitted := false
	committed := false
	defer func() {
		if committed {
			return
		}
		var rollbackErr error
		if !iconCommitted {
			rollbackErr = iconRestore()
		}
		returnErr = integration.JoinRollback(returnErr, errors.Join(rollbackErr, restore()))
	}()
	installed = next
	if err := manager.inject("before_state"); err != nil {
		return Outcome{}, err
	}
	stateCommitted, stateErr := manager.persistState(installed)
	if stateCommitted {
		committed = true
		iconCommitted = true
	}
	if stateErr != nil {
		return Outcome{State: installed}, stateErr
	}
	return Outcome{State: installed}, nil
}
