package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/drobilica/tarlink/internal/archive"
	"github.com/drobilica/tarlink/internal/artifactrepo"
	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/install"
	"github.com/drobilica/tarlink/internal/integration"
	"github.com/drobilica/tarlink/internal/locking"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/registry"
	taruntime "github.com/drobilica/tarlink/internal/runtime"
	"github.com/drobilica/tarlink/internal/state"
	"github.com/drobilica/tarlink/internal/upgrade"
	"github.com/drobilica/tarlink/internal/version"
)

type Core struct {
	layout         filesystem.Layout
	installer      *install.Manager
	syncer         *registry.Syncer
	now            func() time.Time
	registryMaxAge time.Duration
	goos           string
	goarch         string
	upgrader       *upgrade.Service
}

func NewCore(layout filesystem.Layout, client *download.Client) (*Core, error) {
	if client == nil {
		client = download.NewClient()
	}
	sources, sourceErr := artifactrepo.LoadSources(layout.RepositoryConfig)
	if sourceErr != nil {
		// Repository configuration is optional for local lifecycle commands. Do
		// not parse or partially use malformed content; acquisition receives the
		// error explicitly through SourceConfigError instead.
		sources = nil
	}
	client.Sources = sources
	client.SourceConfigError = sourceErr
	if layout.Cache != "" {
		client.ArtifactCache = layout.ArtifactCacheRoot()
	}
	installer := install.New(layout, client)
	upgradeClient := download.NewClient()
	upgradeClient.HTTP = client.HTTP
	upgradeClient.RedirectLimit = client.RedirectLimit
	upgradeClient.Offline = client.Offline
	syncer := &registry.Syncer{
		CacheRoot: filepath.Join(layout.Cache, "registry"),
		LocksRoot: layout.Locks,
		Client:    client,
	}
	return &Core{
		layout: layout, installer: installer, syncer: syncer,
		now: time.Now, registryMaxAge: registry.DefaultMaxAge,
		goos: runtime.GOOS, goarch: runtime.GOARCH,
		upgrader: &upgrade.Service{Layout: layout, Client: upgradeClient, Current: version.Current},
	}, nil
}

func (core *Core) CheckTarLinkVersion(ctx context.Context) (TarLinkVersion, error) {
	if core.offline() {
		return TarLinkVersion{Current: version.Current}, nil
	}
	value, err := core.upgrader.Check(ctx)
	return TarLinkVersion{Current: value.Current, Latest: value.Latest, UpgradeAvailable: upgrade.IsNewer(value.Current, value.Latest)}, err
}

func (core *Core) CheckTarLinkVersionFresh(ctx context.Context) (TarLinkVersion, error) {
	if core.offline() {
		return TarLinkVersion{Current: version.Current}, nil
	}
	value, err := core.upgrader.CheckFresh(ctx)
	return TarLinkVersion{Current: value.Current, Latest: value.Latest, UpgradeAvailable: upgrade.IsNewer(value.Current, value.Latest)}, err
}

func (core *Core) UpgradeTarLink(ctx context.Context, sink ProgressSink) (TarLinkVersion, error) {
	if core.offline() {
		return TarLinkVersion{}, classify("update", download.ErrOffline)
	}
	var value upgrade.Version
	err := core.installer.WithLifecycle(ctx, func() error {
		var upgradeErr error
		value, upgradeErr = core.upgrader.Upgrade(ctx, func(stage string, done, total int64) {
			mapped := ProgressUpgrading
			if stage == "verifying" {
				mapped = ProgressVerifying
			}
			if stage == "installing" {
				mapped = ProgressInstalling
			}
			if stage == "complete" {
				return
			}
			core.emit(sink, mapped, "", done, total)
		})
		return upgradeErr
	})
	if err != nil {
		err = classify("upgrade TarLink", err)
	} else {
		core.emit(sink, ProgressComplete, "", 0, 0)
	}
	return TarLinkVersion{Current: value.Current, Latest: value.Latest, UpgradeAvailable: upgrade.IsNewer(value.Current, value.Latest)}, err
}

// CheckInstallPath inspects the current PATH for conflicts that could hide or
// shadow the executable TarLink would install for appID. It is a read-only,
// pre-install advisory and never modifies the environment or filesystem.
func (core *Core) CheckInstallPath(appID string) ([]integration.PathConflict, error) {
	if err := filesystem.ValidateID(appID); err != nil {
		return nil, &Error{Code: CodeInvalidArguments, Op: "check install path", Err: err}
	}
	// The CLI performs this check before installation. Resolve the manifest so
	// every declared command is checked.
	item, _, err := core.resolve(context.Background(), appID, nil)
	if err != nil {
		return nil, err
	}
	if !item.WantsEnabled() {
		return nil, &Error{
			Code: CodeInvalidArguments,
			Op:   "check install path",
			Err:  fmt.Errorf("application %q is disabled", appID),
		}
	}
	if err := core.checkManifestPlatform(item); err != nil {
		return nil, err
	}
	return core.checkItemPath(item), nil
}

func (core *Core) Install(ctx context.Context, appID string, sink ProgressSink) (Result, error) {
	selector, item, _, err := core.resolveSelector(ctx, appID, sink)
	if err != nil {
		return Result{}, err
	}
	if err := core.checkManifestPlatform(item); err != nil {
		return Result{}, err
	}
	core.emit(sink, ProgressResolving, appID, 0, 0)
	outcome, err := core.installer.InstallWithOptionsSubject(ctx, item, install.Options{Channel: item.Release.Channel, Explicit: selector.Target != ""}, core.progress(sink, item.ID))
	if err != nil {
		return Result{}, classify("install "+appID, err)
	}
	if gcErr := core.runtimeGC(ctx); gcErr != nil {
		outcome.Warnings = append(outcome.Warnings, "runtime cleanup deferred: "+gcErr.Error())
	}
	core.emit(sink, ProgressComplete, item.ID, 0, 0)
	return Result{AppID: item.ID, Version: outcome.State.Current, Fingerprint: outcome.State.CurrentFingerprint, Previous: outcome.State.Previous, PreviousFingerprint: outcome.State.PreviousFingerprint, Channel: outcome.State.Channel, Pinned: outcome.State.Pinned, Warnings: outcome.Warnings}, nil
}

func (core *Core) Update(ctx context.Context, appID string, sink ProgressSink) (Result, error) {
	plan, err := core.PlanUpdates(ctx, []string{appID})
	if err != nil {
		return Result{}, err
	}
	result, err := core.ApplyUpdatePlan(ctx, plan, sink)
	if err != nil {
		return Result{}, err
	}
	if len(result.Updated) > 0 {
		updated := result.Updated[0]
		if plan.RegistryWarning != "" {
			updated.Warnings = append(updated.Warnings, plan.RegistryWarning)
		}
		return updated, nil
	}
	withRegistryWarning := func(err error) error {
		if plan.RegistryWarning != "" {
			return fmt.Errorf("%w. %s", err, plan.RegistryWarning)
		}
		return err
	}
	if failure, ok := result.Failed[plan.Applications[0].ID]; ok {
		return Result{}, withRegistryWarning(&Error{Code: result.FailureCodes[plan.Applications[0].ID], Op: "update " + appID, Err: errors.New(failure)})
	}
	if len(result.Pinned) > 0 {
		return Result{}, withRegistryWarning(classify("update "+appID, install.ErrPinned))
	}
	return Result{}, withRegistryWarning(classify("update "+appID, install.ErrNoUpdate))
}

func (core *Core) Pin(ctx context.Context, appID string) error {
	return core.setPinned(ctx, appID, true)
}
func (core *Core) Unpin(ctx context.Context, appID string) error {
	return core.setPinned(ctx, appID, false)
}

func (core *Core) setPinned(ctx context.Context, appID string, pinned bool) error {
	if err := filesystem.ValidateID(appID); err != nil {
		return &Error{Code: CodeInvalidArguments, Op: "pin", Err: err}
	}
	if err := core.installer.SetPinned(ctx, appID, pinned); err != nil {
		return classify("pin "+appID, err)
	}
	return nil
}

func (core *Core) UpdateAll(ctx context.Context, sink ProgressSink) (UpdateAllResult, error) {
	plan, err := core.PlanUpdates(ctx, nil)
	if err != nil {
		return UpdateAllResult{}, err
	}
	return core.ApplyUpdatePlan(ctx, plan, sink)
}

func (core *Core) Rollback(ctx context.Context, appID string, sink ProgressSink) (Result, error) {
	if err := filesystem.ValidateID(appID); err != nil {
		return Result{}, &Error{Code: CodeInvalidArguments, Op: "rollback", Err: err}
	}
	outcome, err := core.installer.RollbackSubject(ctx, appID, core.progress(sink, appID))
	if err != nil {
		return Result{}, classify("rollback "+appID, err)
	}
	if gcErr := core.runtimeGC(ctx); gcErr != nil {
		outcome.Warnings = append(outcome.Warnings, "runtime cleanup deferred: "+gcErr.Error())
	}
	core.emit(sink, ProgressComplete, appID, 0, 0)
	return Result{AppID: appID, Version: outcome.State.Current, Fingerprint: outcome.State.CurrentFingerprint, Previous: outcome.State.Previous, PreviousFingerprint: outcome.State.PreviousFingerprint, Channel: outcome.State.Channel, Pinned: outcome.State.Pinned, Warnings: outcome.Warnings}, nil
}

func (core *Core) runtimeGC(ctx context.Context) error {
	return core.installer.WithLifecycle(ctx, func() error { return taruntime.GC(core.layout) })
}

func (core *Core) checkManifestPlatform(item *manifest.Manifest) error {
	goos, goarch := core.platform()
	if item.Platform.OS != goos || item.Platform.Arch != goarch {
		return &Error{
			Code: CodeUnsupportedPlatform,
			Op:   "resolve application",
			Err:  fmt.Errorf("%s is available for %s/%s, not %s/%s", item.ID, item.Platform.OS, item.Platform.Arch, goos, goarch),
		}
	}
	return nil
}

func (core *Core) platform() (string, string) {
	goos, goarch := core.goos, core.goarch
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

func (core *Core) progress(sink ProgressSink, appID string) install.SubjectProgress {
	return func(stage, subject string, current, total int64) {
		mapped := ProgressVerifying
		description := ""
		switch stage {
		case "downloading":
			mapped = ProgressDownloading
		case "verifying":
			mapped = ProgressVerifying
		case "validating-appimage":
			mapped, description = ProgressVerifying, "Validating AppImage"
		case "extracting", "extracting-preparing":
			mapped, description = ProgressExtracting, "Preparing extraction"
		case "installing":
			mapped = ProgressInstalling
		case "integrating":
			mapped = ProgressIntegrating
		case "activating":
			mapped = ProgressActivating
		case "cleaning":
			mapped = ProgressCleaning
		default:
			return
		}
		resource := ProgressSubjectPackageArtifact
		if subject == "remote-desktop-icon" {
			resource = ProgressSubjectRemoteDesktopIcon
		} else if subject == "runtime" {
			resource = ProgressSubjectRuntime
			if stage == "extracting" {
				description = "Extracting runtime"
			} else if description == "" {
				stageLabel := string(mapped)
				if stageLabel != "" {
					stageLabel = strings.ToUpper(stageLabel[:1]) + stageLabel[1:]
				}
				description = stageLabel + " runtime"
			} else if description == "Preparing extraction" {
				description = "Preparing runtime extraction"
			}
		}
		core.emitDetailed(sink, mapped, appID, resource, description, current, total)
	}
}

func (core *Core) emit(sink ProgressSink, stage ProgressStage, appID string, current, total int64) {
	core.emitDetailed(sink, stage, appID, "", "", current, total)
}

func (core *Core) emitDetailed(sink ProgressSink, stage ProgressStage, appID string, subject ProgressSubject, description string, current, total int64) {
	if sink != nil {
		sink(Progress{Stage: stage, Subject: subject, Description: description, AppID: appID, BytesDone: current, BytesTotal: total})
	}
}

func classify(operation string, err error) error {
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	// A failed undo is reported in the message, but the code describes what
	// failed, never which undo step also failed (see integration.CauseIs).
	code := ErrorCode("")
	switch {
	case integration.CauseIs(err, install.ErrAlreadyInstalled):
		code = CodeAlreadyInstalled
	case integration.CauseIs(err, install.ErrNotInstalled):
		code = CodeNotInstalled
	case integration.CauseIs(err, install.ErrNoUpdate):
		code = CodeNoUpdate
	case integration.CauseIs(err, install.ErrPinned):
		code = CodePinned
	case integration.CauseIs(err, install.ErrNoPrevious):
		code = CodeNoUpdate
	case integration.CauseIs(err, locking.ErrConflict):
		code = CodeLockConflict
	case integration.CauseIs(err, state.ErrCorrupt):
		code = CodeStateCorrupt
	case integration.CauseIs(err, download.ErrChecksumMismatch):
		code = CodeChecksum
	case integration.CauseIs(err, download.ErrTooLarge):
		code = CodeNetwork
	case integration.CauseIs(err, download.ErrOffline):
		code = CodeNetwork
	case integration.CauseIs(err, download.ErrNetwork):
		code = CodeNetwork
	case integration.CauseIs(err, archive.ErrInvalidFormat), integration.CauseIs(err, archive.ErrPath), integration.CauseIs(err, archive.ErrLimit), integration.CauseIs(err, archive.ErrEntryType), integration.CauseIs(err, archive.ErrCollision), integration.CauseIs(err, archive.ErrDestination):
		code = CodeArchive
	case integration.CauseIs(err, integration.ErrConflict), integration.CauseIs(err, install.ErrConflict):
		code = CodeConflict
	case integration.CauseIs(err, registry.ErrUnavailable):
		code = CodeRegistry
	case integration.CauseIs(err, upgrade.ErrNotOwned), integration.CauseIs(err, upgrade.ErrDevelopment):
		code = CodeConflict
	case integration.CauseIs(err, upgrade.ErrUnsupportedAsset):
		code = CodeUnsupportedPlatform
	case integration.CauseIs(err, syscall.EACCES), integration.CauseIs(err, syscall.EPERM):
		code = CodePermission
	case strings.Contains(operation, "registry"):
		code = CodeRegistry
	case strings.Contains(operation, "download"):
		code = CodeNetwork
	default:
		code = ""
	}
	if integration.CauseIs(err, syscall.ENOSPC) {
		err = fmt.Errorf("free disk space before retrying (see `tarlink storage`): %w", err)
	}
	return &Error{Code: code, Op: operation, Err: err}
}
