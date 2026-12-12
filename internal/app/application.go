package app

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/registry"
	"github.com/drobilica/tarlink/internal/state"
)

func (core *Core) installedStates() ([]state.State, error) {
	if err := filesystem.CheckOwnedDirectoryWithin(core.layout.Home, core.layout.States); err != nil {
		if os.IsNotExist(err) {
			return []state.State{}, nil
		}
		return nil, classify("list installed applications", err)
	}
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
		if err := installed.ValidateForLayout(core.layout); err != nil {
			return nil, classify("validate installed "+appID, err)
		}
		result = append(result, installed)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].App < result[j].App })
	return result, nil
}

func installedApplication(v state.State) Application {
	return Application{Authority: v.Authority, ID: v.App, Name: v.App, InstalledVersion: v.Current, InstalledFingerprint: v.CurrentFingerprint, PreviousVersion: v.Previous, PreviousFingerprint: v.PreviousFingerprint, InstalledChannel: v.Channel, Pinned: v.Pinned}
}

func applicationFrom(item *manifest.Manifest, installed *state.State) Application {
	value := applicationSummary(item, installed)
	if value.RegistryVersion == "" {
		return value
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

	return value
}

func applicationSummary(item *manifest.Manifest, installed *state.State) Application {
	if installed != nil && installed.Authority != item.Authority {
		return installedApplication(*installed)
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
