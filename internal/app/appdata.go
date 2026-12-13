package app

import (
	"errors"
	"path/filepath"

	"github.com/drobilica/tarlink/internal/filesystem"
)

// PrepareDataRun accepts no user paths or manifest arguments. Keep user data
// outside both versioned deployments and TarLink's uninstall roots.
func (core *Core) PrepareDataRun(id string) (Launch, error) {
	if id != "devilutionx" {
		return Launch{}, errors.New("no built-in data directory profile for this application")
	}
	launch, err := core.PrepareRun(id, nil)
	if err != nil {
		return Launch{}, err
	}
	return devilutionDataLaunch(core.layout, launch)
}

func devilutionDataLaunch(layout filesystem.Layout, launch Launch) (Launch, error) {
	dir := filepath.Join(layout.DataHome, "tarlink-user-data", "devilutionx")
	if err := filesystem.SecureMkdirAll(dir, 0700); err != nil {
		return Launch{}, err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(layout.Home, dir); err != nil {
		return Launch{}, err
	}
	launch.Args = append(launch.Args, "--data-dir", dir)
	return launch, nil
}
