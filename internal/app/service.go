package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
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

func (core *Core) RepositorySources() ([]string, error) {
	return artifactrepo.LoadSources(core.layout.RepositoryConfig)
}

func (core *Core) AddRepositorySource(value string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	normalized, err := artifactrepo.NormalizeSource(value, cwd)
	if err != nil {
		return err
	}
	if err := artifactrepo.AddSource(core.layout.RepositoryConfig, normalized); err != nil {
		return err
	}
	core.installer.Client.Sources, err = artifactrepo.LoadSources(core.layout.RepositoryConfig)
	core.installer.Client.SourceConfigError = err
	return err
}

func (core *Core) RemoveRepositorySource(value string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	normalized, err := artifactrepo.NormalizeSource(value, cwd)
	if err != nil {
		normalized = value
	}
	if err := artifactrepo.RemoveSource(core.layout.RepositoryConfig, normalized); err != nil {
		return err
	}
	core.installer.Client.Sources, err = artifactrepo.LoadSources(core.layout.RepositoryConfig)
	core.installer.Client.SourceConfigError = err
	return err
}

const repositoryRetention = "all-retained"

type RepositoryPlan struct {
	Acquire []artifactrepo.Status `json:"acquire"`
	Repair  []artifactrepo.Status `json:"repair"`
}

type RepositoryReport struct {
	Operation       string                        `json:"operation"`
	Revision        string                        `json:"revision"`
	FetchedAt       time.Time                     `json:"fetched_at"`
	Path            string                        `json:"path"`
	Selection       artifactrepo.Selection        `json:"selection"`
	Retention       string                        `json:"retention"`
	DryRun          bool                          `json:"dry_run"`
	Required        int                           `json:"required"`
	Downloaded      int                           `json:"downloaded"`
	Repaired        int                           `json:"repaired"`
	Unchanged       int                           `json:"unchanged"`
	Removed         int                           `json:"removed"`
	Missing         int                           `json:"missing"`
	Corrupt         int                           `json:"corrupt"`
	Retained        int                           `json:"retained"`
	Objects         []artifactrepo.Status         `json:"objects"`
	RetainedObjects []artifactrepo.RetainedObject `json:"retained_objects"`
	Plan            *RepositoryPlan               `json:"plan,omitempty"`
	Unsupported     []string                      `json:"unsupported,omitempty"`
	AvailableBytes  int64                         `json:"available_bytes,omitempty"`
}

func (core *Core) RepositoryInit(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return artifactrepo.Init(absolute)
}

func classifyPlanError(operation string, err error) error {
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "unknown application"),
		strings.Contains(message, "has no "),
		strings.Contains(message, "unsupported platform"),
		strings.Contains(message, "selection matched no retained releases"):
		return &Error{Code: CodeInvalidArguments, Op: operation, Err: err}
	default:
		return &Error{Code: CodeRegistry, Op: operation, Err: err}
	}
}

func repositoryFetch(core *Core) artifactrepo.Fetch {
	return func(ctx context.Context, url, algorithm, digest, destination string) error {
		client := core.installer.Client
		if client.ArtifactCache == "" && core.layout.Cache != "" {
			client.ArtifactCache = core.layout.ArtifactCacheRoot()
		}
		verified, err := client.OpenCachedVerified(ctx, download.VerifiedRequest{URL: url, Algorithm: algorithm, Digest: digest})
		if err != nil {
			return err
		}
		if verified != nil {
			defer verified.Close()
			if err := copyVerifiedTo(destination, verified.File); err != nil {
				return fmt.Errorf("%w: %v", artifactrepo.ErrDestinationWrite, err)
			}
			return nil
		}
		// A cache miss or corrupt object uses the existing destination-oriented
		// acquisition and never populates the persistent CAS.
		_, err = client.FetchArtifact(ctx, download.ArtifactRequest{
			URL: url, Algorithm: algorithm, Digest: digest, Destination: destination,
		})
		if errors.Is(err, download.ErrDestinationWrite) {
			return fmt.Errorf("%w: %v", artifactrepo.ErrDestinationWrite, err)
		}
		return err
	}
}

// copyVerifiedTo copies a verified cache object into the repository staging
// file. The repository must own its bytes, so the object is copied rather than
// linked.
func copyVerifiedTo(destination string, source *os.File) error {
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, source); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (core *Core) RepositoryVerify(ctx context.Context, path string) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	report := RepositoryReport{Operation: "verify", Path: absolute, Retention: repositoryRetention}
	if _, statErr := os.Lstat(absolute); os.IsNotExist(statErr) {
		return report, &Error{Code: CodeNotFound, Op: "verify repository", Err: statErr}
	}
	healthy, corrupt, verifyErr := artifactrepo.VerifyAllCollect(ctx, absolute)
	if verifyErr != nil {
		return report, classify("verify repository", verifyErr)
	}
	report.Objects = append(append([]artifactrepo.Status{}, healthy...), corrupt...)
	report.Required = len(report.Objects)
	report.Unchanged = len(healthy)
	report.Corrupt = len(corrupt)
	if len(corrupt) != 0 {
		return report, &Error{Code: CodeChecksum, Op: "verify repository", Err: errors.New("repository objects failed digest verification")}
	}
	return report, nil
}

func (core *Core) RepositoryStatus(ctx context.Context, path string, selection artifactrepo.Selection) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	catalog, err := registry.Open(filepath.Join(core.layout.Cache, "registry"))
	if err != nil {
		return RepositoryReport{}, classify("open validated registry", err)
	}
	plan, err := artifactrepo.BuildPlan(catalog, selection)
	if err != nil {
		return RepositoryReport{Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention}, classifyPlanError("status repository", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	statuses, retained, inspectErr := artifactrepo.InspectRead(ctx, absolute, plan)
	if inspectErr != nil {
		return RepositoryReport{Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: absolute, Selection: selection, Retention: repositoryRetention, Unsupported: plan.Unsupported}, classify("status repository", inspectErr)
	}
	report := RepositoryReport{
		Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
		Path: absolute, Selection: selection, Retention: repositoryRetention,
		Required: len(statuses), Objects: statuses, RetainedObjects: retained, Unsupported: plan.Unsupported,
	}
	for _, status := range statuses {
		switch status.State {
		case artifactrepo.StateUnchanged:
			report.Unchanged++
		case artifactrepo.StateMissing:
			report.Missing++
		case artifactrepo.StateCorrupt:
			report.Corrupt++
		}
	}
	for _, extra := range retained {
		if extra.State == artifactrepo.StateRetained {
			report.Retained++
		}
	}
	if report.Corrupt != 0 {
		return report, &Error{Code: CodeChecksum, Op: "status repository", Err: errors.New("repository objects failed digest verification")}
	}
	if report.Missing != 0 {
		return report, &Error{Code: CodeNotFound, Op: "status repository", Err: errors.New("repository objects are missing")}
	}
	return report, nil
}

func (core *Core) RepositorySync(ctx context.Context, path string, selection artifactrepo.Selection, dryRun bool) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dryRun {
		catalog, err := registry.Open(filepath.Join(core.layout.Cache, "registry"))
		if err != nil {
			return RepositoryReport{}, classify("open validated registry", err)
		}
		plan, err := artifactrepo.BuildPlan(catalog, selection)
		if err != nil {
			return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention, DryRun: true}, classifyPlanError("sync repository", err)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return RepositoryReport{}, err
		}
		statuses, retained, inspectErr := artifactrepo.InspectRead(ctx, absolute, plan)
		if inspectErr != nil {
			return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: absolute, Selection: selection, Retention: repositoryRetention, DryRun: true, Unsupported: plan.Unsupported}, classify("sync repository", inspectErr)
		}
		report := RepositoryReport{
			Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
			Path: absolute, Selection: selection, Retention: repositoryRetention, DryRun: true,
			Required: len(statuses), Objects: statuses, RetainedObjects: retained, Unsupported: plan.Unsupported,
		}
		planned := &RepositoryPlan{}
		for _, status := range statuses {
			switch status.State {
			case artifactrepo.StateUnchanged:
				report.Unchanged++
			case artifactrepo.StateMissing:
				report.Missing++
				planned.Acquire = append(planned.Acquire, status)
			case artifactrepo.StateCorrupt:
				report.Corrupt++
				planned.Repair = append(planned.Repair, status)
			}
		}
		for _, extra := range retained {
			if extra.State == artifactrepo.StateRetained {
				report.Retained++
			}
		}
		report.Plan = planned
		return report, nil
	}
	catalog, err := core.catalog(ctx, nil)
	if err != nil {
		return RepositoryReport{}, err
	}
	plan, err := artifactrepo.BuildPlan(catalog, selection)
	if err != nil {
		return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention}, classifyPlanError("sync repository", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	result, syncErr := artifactrepo.Reconcile(ctx, absolute, plan, repositoryFetch(core))
	report := RepositoryReport{
		Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
		Path: absolute, Selection: selection, Retention: repositoryRetention,
		Required: result.Required, Downloaded: result.Downloaded, Repaired: result.Repaired,
		Unchanged: result.Unchanged, Removed: result.Removed, Missing: result.Missing,
		Corrupt: result.Corrupt, Retained: result.Retained,
		Objects: result.Statuses, RetainedObjects: result.RetainedObjects, Unsupported: plan.Unsupported,
		AvailableBytes: result.AvailableBytes,
	}
	if syncErr != nil {
		return report, classify("sync repository", syncErr)
	}
	return report, nil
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

func (core *Core) List(ctx context.Context) ([]Application, error) {
	states, err := core.installedStates()
	if err != nil {
		return nil, err
	}
	catalog, catalogErr := core.catalog(ctx, nil)
	goos, goarch := core.platform()
	result := make([]Application, 0, len(states))
	for _, installed := range states {
		value := Application{
			Authority: installed.Authority, ID: installed.App, Name: installed.App, InstalledVersion: installed.Current,
			PreviousVersion: installed.Previous, InstalledChannel: installed.Channel, Pinned: installed.Pinned,
		}
		if catalogErr == nil {
			if item := catalog.Variants[installed.App][manifest.Platform{OS: goos, Arch: goarch}]; item != nil {
				item = core.itemForInstalledChannel(catalog, item, installed.Channel)
				value = applicationFrom(item, &installed)
			}
		}
		result = append(result, value)
	}
	return result, nil
}

// ListAvailable returns the platform-specific catalog, including installed
// state where a local installation exists.
func (core *Core) ListAvailable(ctx context.Context) ([]Application, error) {
	catalog, err := core.catalog(ctx, nil)
	if err != nil {
		return nil, err
	}
	goos, goarch := core.platform()
	installed, err := core.installedStates()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]state.State, len(installed))
	for _, value := range installed {
		byID[value.App] = value
	}
	items := catalog.SearchForPlatform("", goos, goarch)
	result := make([]Application, 0, len(items))
	for _, item := range items {
		if value, ok := byID[item.ID]; ok {
			item = core.itemForInstalledChannel(catalog, item, value.Channel)
			result = append(result, applicationFrom(item, &value))
		} else {
			result = append(result, applicationFrom(item, nil))
		}
	}
	return result, nil
}

func (core *Core) Info(ctx context.Context, appID string) (Application, error) {
	item, catalog, err := core.resolve(ctx, appID, nil)
	if err != nil {
		return Application{}, err
	}
	installed, stateErr := state.LoadForApp(core.layout, appID)
	if os.IsNotExist(stateErr) {
		return applicationFrom(item, nil), nil
	}
	if stateErr != nil {
		return Application{}, classify("read state", stateErr)
	}
	item = core.itemForInstalledChannel(catalog, item, installed.Channel)
	return applicationFrom(item, &installed), nil
}

func (core *Core) Search(ctx context.Context, query string) ([]Application, error) {
	catalog, err := core.catalog(ctx, nil)
	if err != nil {
		return nil, err
	}
	goos, goarch := core.platform()
	items := catalog.SearchForPlatform(query, goos, goarch)
	result := make([]Application, 0, len(items))
	for _, item := range items {
		installed, stateErr := state.LoadForApp(core.layout, item.ID)
		if os.IsNotExist(stateErr) {
			result = append(result, applicationFrom(item, nil))
			continue
		}
		if stateErr != nil {
			return nil, classify("read state", stateErr)
		}
		item = core.itemForInstalledChannel(catalog, item, installed.Channel)
		result = append(result, applicationFrom(item, &installed))
	}
	return result, nil
}

func (core *Core) Versions(ctx context.Context, appID string) ([]Version, error) {
	if err := filesystem.ValidateID(appID); err != nil {
		return nil, &Error{Code: CodeInvalidArguments, Op: "versions", Err: err}
	}
	installed, err := state.LoadForApp(core.layout, appID)
	if os.IsNotExist(err) {
		return nil, &Error{Code: CodeNotInstalled, Op: "versions " + appID, Err: install.ErrNotInstalled}
	}
	if err != nil {
		return nil, classify("versions "+appID, err)
	}
	result := []Version{{Version: installed.Current, Fingerprint: installed.CurrentFingerprint, Status: "current", Channel: installed.Channel, Pinned: installed.Pinned}}
	if installed.Previous != "" {
		result = append(result, Version{Version: installed.Previous, Fingerprint: installed.PreviousFingerprint, Status: "previous", Channel: installed.PreviousChannel})
	}
	if catalog, catErr := core.catalog(ctx, nil); catErr == nil {
		goos, goarch := core.platform()
		if item, itemErr := catalog.ManifestForPlatform(appID, goos, goarch); itemErr == nil {
			seen := map[string]bool{installed.Current: true, installed.Previous: true}
			for _, release := range item.ReleaseHistory.Releases {
				if seen[release.Version] {
					continue
				}
				current := item.ReleaseHistory.Channels[release.Channel].Current == release.Version
				projection := item.SelectRelease(release)
				fingerprint, _ := projection.ResolvedPackageFingerprint()
				result = append(result, Version{Version: release.Version, Fingerprint: fingerprint, Status: "approved", Channel: release.Channel, Current: current, Default: item.ReleaseHistory.DefaultChannel == release.Channel})
				seen[release.Version] = true
			}
		}
	}
	return result, nil
}

// SyncRegistry explicitly fetches and validates the official registry,
// regardless of cache age. The checked-at value is generated by the syncer
// only after successful validation and activation.
func (core *Core) SyncRegistry(ctx context.Context, sink ProgressSink) (time.Time, error) {
	var checkedAt time.Time
	err := core.installer.WithLifecycle(ctx, func() error {
		var syncErr error
		checkedAt, syncErr = core.syncRegistryAt(ctx, sink)
		return syncErr
	})
	if err != nil {
		return time.Time{}, classify("registry sync", err)
	}
	return checkedAt, nil
}

func (core *Core) syncRegistry(ctx context.Context, sink ProgressSink) error {
	_, err := core.syncRegistryAt(ctx, sink)
	return err
}

func (core *Core) syncRegistryAt(ctx context.Context, sink ProgressSink) (time.Time, error) {
	if core.offline() {
		return time.Time{}, download.ErrOffline
	}
	core.syncer.Progress = func(stage string, current, total int64) {
		mapped := ProgressVerifying
		if stage == "downloading" {
			mapped = ProgressDownloading
		}
		if stage == "validating" {
			mapped = ProgressVerifying
		}
		core.emit(sink, mapped, "", current, total)
	}
	if core.now != nil {
		core.syncer.Now = core.now
	} else if core.syncer.Now == nil {
		core.syncer.Now = time.Now
	}
	return core.syncer.SyncWithCheckedAt(ctx)
}

func (core *Core) catalog(ctx context.Context, sink ProgressSink) (*registry.Catalog, error) {
	cacheRoot := filepath.Join(core.layout.Cache, "registry")
	cached, cacheErr := registry.Open(cacheRoot)
	if core.offline() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if cacheErr != nil {
			return nil, &Error{Code: CodeRegistry, Op: "offline catalog", Err: fmt.Errorf("a validated local official catalog is required: %w", cacheErr)}
		}
		return cached, nil
	}
	now := time.Now
	if core.now != nil {
		now = core.now
	}
	maxAge := core.registryMaxAge
	if maxAge <= 0 {
		maxAge = registry.DefaultMaxAge
	}
	if cacheErr == nil && !cached.Stale(now(), maxAge) {
		return cached, nil
	}
	var syncErr error
	if lifecycleErr := core.installer.WithLifecycle(ctx, func() error {
		syncErr = core.syncRegistry(ctx, sink)
		return syncErr
	}); lifecycleErr != nil {
		syncErr = lifecycleErr
	}
	if syncErr != nil {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if cacheErr == nil {
			return cached, nil
		}
		return nil, classify("refresh registry", syncErr)
	}
	refreshed, err := registry.Open(cacheRoot)
	if err != nil {
		return nil, classify("open refreshed registry", err)
	}
	return refreshed, nil
}

func (core *Core) resolve(ctx context.Context, appID string, sink ProgressSink) (*manifest.Manifest, *registry.Catalog, error) {
	_, item, catalog, err := core.resolveSelector(ctx, appID, sink)
	return item, catalog, err
}

func (core *Core) resolveSelector(ctx context.Context, value string, sink ProgressSink) (Selector, *manifest.Manifest, *registry.Catalog, error) {
	selector, err := ParseSelector(value)
	if err != nil {
		return Selector{}, nil, nil, &Error{Code: CodeInvalidArguments, Op: "resolve application", Err: err}
	}
	catalog, err := core.catalog(ctx, sink)
	if err != nil {
		return selector, nil, nil, err
	}
	goos, goarch := core.platform()
	var item *manifest.Manifest
	if selector.Target == "" {
		item, err = catalog.ManifestForPlatform(selector.App, goos, goarch)
	} else {
		item, err = catalog.ReleaseForPlatform(selector.App, goos, goarch, selector.Target)
	}
	if err != nil {
		if errors.Is(err, registry.ErrUnavailableForPlatform) {
			return selector, nil, catalog, &Error{Code: CodeUnsupportedPlatform, Op: "resolve application", Err: err}
		}
		return selector, nil, catalog, &Error{Code: CodeNotFound, Op: "resolve application", Err: err}
	}
	if !item.WantsEnabled() {
		return selector, nil, catalog, &Error{
			Code: CodeInvalidArguments,
			Op:   "resolve application",
			Err:  fmt.Errorf("application %q is disabled", selector.App),
		}
	}
	return selector, item, catalog, nil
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

func (core *Core) installedStates() ([]state.State, error) {
	entries, err := os.ReadDir(core.layout.States)
	if os.IsNotExist(err) {
		return []state.State{}, nil
	}
	if err != nil {
		return nil, classify("list installed applications", err)
	}
	result := make([]state.State, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".json") {
			if strings.HasPrefix(entry.Name(), ".state-") {
				continue
			}
			return nil, &Error{Code: CodeStateCorrupt, Op: "list installed applications", Err: fmt.Errorf("unexpected state entry %q", entry.Name())}
		}
		appID := strings.TrimSuffix(entry.Name(), ".json")
		installed, err := state.LoadForApp(core.layout, appID)
		if err != nil {
			return nil, classify("load state "+appID, err)
		}
		result = append(result, installed)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].App < result[j].App })
	return result, nil
}

func applicationFrom(item *manifest.Manifest, installed *state.State) Application {
	if installed != nil && installed.Authority != item.Authority {
		return Application{Authority: installed.Authority, ID: installed.App, Name: installed.App, InstalledVersion: installed.Current, InstalledFingerprint: installed.CurrentFingerprint, PreviousVersion: installed.Previous, PreviousFingerprint: installed.PreviousFingerprint, InstalledChannel: installed.Channel, Pinned: installed.Pinned}
	}

	value := Application{
		Authority: item.Authority, ID: item.ID, Name: item.Name, Summary: item.Summary, Homepage: item.Homepage,
		Categories: append([]string(nil), item.Categories...), Requirements: append([]string(nil), item.Requirements...), RegistryVersion: item.Release.Version,
		DefaultChannel: item.ReleaseHistory.DefaultChannel,
		ChannelHeads:   make(map[string]string, len(item.ReleaseHistory.Channels)),
	}
	value.RegistryFingerprint, _ = item.ResolvedPackageFingerprint()
	for channel, head := range item.ReleaseHistory.Channels {
		value.ChannelHeads[channel] = head.Current
	}
	value.ApprovedReleases = make([]Version, 0, len(item.ReleaseHistory.Releases))
	for _, release := range item.ReleaseHistory.Releases {
		projection := item.SelectRelease(release)
		fingerprint, _ := projection.ResolvedPackageFingerprint()
		value.ApprovedReleases = append(value.ApprovedReleases, Version{
			Version: release.Version, Fingerprint: fingerprint, Status: "approved", Channel: release.Channel,
			Current: item.ReleaseHistory.Channels[release.Channel].Current == release.Version,
			Default: item.ReleaseHistory.DefaultChannel == release.Channel,
		})
	}
	if installed != nil {
		value.InstalledVersion = installed.Current
		value.InstalledFingerprint = installed.CurrentFingerprint
		value.PreviousVersion = installed.Previous
		value.PreviousFingerprint = installed.PreviousFingerprint
		value.InstalledChannel = installed.Channel
		value.Pinned = installed.Pinned
		value.UpdateAvailable = installed.Current != item.Release.Version || installed.CurrentFingerprint != value.RegistryFingerprint
	}
	return value
}

// itemForInstalledChannel changes only the selected release view. The
// manifest metadata and history remain those of the same approved platform
// variant, while update availability follows the channel retained in state.
func (core *Core) itemForInstalledChannel(catalog *registry.Catalog, item *manifest.Manifest, channel string) *manifest.Manifest {
	if channel == "" || catalog == nil {
		return item
	}
	selected, err := catalog.ReleaseForPlatform(item.ID, item.Platform.OS, item.Platform.Arch, channel)
	if err != nil {
		// A corrupt/retired tracking channel must not silently switch to the
		// default channel. Keep the approved manifest view for diagnostics.
		return item
	}
	return selected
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
	return &Error{Code: code, Op: operation, Err: err}
}
