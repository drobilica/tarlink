package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/drobilica/tarlink/internal/filesystem"
)

// Refuse destructive maintenance even for untracked payloads or damaged state.
// Walk only real directories down to the package boundary, never user data.
func (manager *Manager) protectPortableData(id string) error {
	root := manager.Layout.Apps
	if id != "" {
		if err := filesystem.ValidateID(id); err != nil {
			return err
		}
		root = filepath.Join(root, id)
	}
	if err := filesystem.CheckOwnedDirectoryWithin(manager.Layout.Home, root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(manager.Layout.Apps, path)
		if err != nil {
			return err
		}
		if strings.Count(relative, string(os.PathSeparator)) < 2 {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tarlink-package-") {
			if err := protectPackage(path); err != nil {
				return err
			}
		}
		return fs.SkipDir
	})
}

func protectPackage(path string) error {
	for _, name := range []string{"appimage.home", "appimage.config"} {
		data := filepath.Join(path, name)
		if _, err := os.Lstat(data); err == nil {
			return fmt.Errorf("%w: portable data at %q. Close the application and move the data outside TarLink before retrying", ErrConflict, data)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
