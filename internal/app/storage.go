package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/filesystem"
)

type StorageReport struct {
	Current, Previous, Runtimes, Registry, Artifacts int64
}

func (core *Core) Storage(ctx context.Context) (StorageReport, error) {
	var report StorageReport
	count := func(root string, total *int64) error {
		if err := filesystem.CheckOwnedDirectoryWithin(core.layout.Home, root); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		return filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.Type().IsRegular() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				*total += info.Size()
			}
			return nil
		})
	}
	states, err := core.installedStates()
	if err != nil {
		return report, err
	}
	for _, s := range states {
		for _, ref := range []struct {
			version, fp string
			size        *int64
		}{{s.Current, s.CurrentFingerprint, &report.Current}, {s.Previous, s.PreviousFingerprint, &report.Previous}} {
			if ref.version == "" {
				continue
			}
			path, err := core.layout.PackagePath(s.App, ref.version, ref.fp)
			if err != nil {
				return report, err
			}
			if err := count(path, ref.size); err != nil {
				return report, err
			}
		}
	}
	if err := count(core.layout.Runtimes, &report.Runtimes); err != nil {
		return report, err
	}
	if err := count(filepath.Join(core.layout.Cache, "registry"), &report.Registry); err != nil {
		return report, err
	}
	report.Artifacts, err = core.CleanCache(ctx, true)
	return report, err
}

func (core *Core) CleanCache(ctx context.Context, preview bool) (int64, error) {
	var total int64
	scan := func() error {
		for _, root := range []string{core.layout.ArtifactCacheRoot(), filepath.Join(core.layout.Cache, "private-recit", "artifacts")} {
			n, err := download.CacheBytes(ctx, core.layout.Home, root, !preview)
			total += n
			if err != nil {
				return err
			}
		}
		return nil
	}
	if preview {
		err := scan()
		return total, err
	}
	err := core.installer.WithLifecycle(ctx, scan)
	return total, err
}
