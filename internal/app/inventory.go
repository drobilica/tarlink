package app

import (
	"context"
	"os"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/install"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/state"
)

func (core *Core) List(ctx context.Context) ([]Application, error) {
	states, err := core.installedStates()
	if err != nil {
		return nil, err
	}
	result := make([]Application, 0, len(states))
	for _, v := range states {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result = append(result, installedApplication(v))
	}
	return result, nil
}

// ListAvailable returns the platform-specific catalog, including installed
// state where a local installation exists.
func (core *Core) ListAvailable(ctx context.Context) ([]Application, error) {
	available, _, err := core.Workspace(ctx, "")
	return available, err
}

// Workspace enriches a local inventory using one catalog snapshot. The
// installed view remains usable when the catalog cannot be opened.
func (core *Core) Workspace(ctx context.Context, query string) ([]Application, []Application, error) {
	states, err := core.installedStates()
	if err != nil {
		return nil, nil, err
	}
	local := make([]Application, len(states))
	for i, v := range states {
		local[i] = installedApplication(v)
	}
	catalog, err := core.catalog(ctx, nil)
	if err != nil {
		return nil, local, err
	}
	goos, goarch := core.platform()
	byID := make(map[string]int, len(local))
	for i, v := range local {
		byID[v.ID] = i
		item := catalog.Variants[v.ID][manifest.Platform{OS: goos, Arch: goarch}]
		if item == nil || !item.WantsEnabled() || item.Authority != v.Authority {
			continue
		}
		item = core.itemForInstalledChannel(catalog, item, v.InstalledChannel)
		local[i] = applicationSummary(item, &states[i])
	}
	items := catalog.SearchForPlatform(query, goos, goarch)
	available := make([]Application, 0, len(items))
	for _, item := range items {
		if i, ok := byID[item.ID]; ok {
			available = append(available, local[i])
		} else {
			available = append(available, applicationSummary(item, nil))
		}
	}
	return available, local, nil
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
			result = append(result, applicationSummary(item, nil))
			continue
		}
		if stateErr != nil {
			return nil, classify("read state", stateErr)
		}
		item = core.itemForInstalledChannel(catalog, item, installed.Channel)
		result = append(result, applicationSummary(item, &installed))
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
