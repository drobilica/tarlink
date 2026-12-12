package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/locking"
)

// CacheBytes only counts canonical regular blobs. Keep lock files and
// in-flight downloads. Removal serializes with per-object publication.
func CacheBytes(ctx context.Context, home, root string, remove bool) (int64, error) {
	var total int64
	for _, algorithm := range []string{"sha256", "sha512"} {
		dir := filepath.Join(root, "v1", algorithm)
		if err := filesystem.CheckOwnedDirectoryWithin(home, dir); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return total, err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return total, err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			path, err := artifactCachePath(root, algorithm, entry.Name())
			if err != nil || !entry.Type().IsRegular() {
				continue
			}
			inspect := func() error {
				info, err := os.Lstat(path)
				if os.IsNotExist(err) {
					return nil
				}
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					return nil
				}
				if remove {
					if err := os.Remove(path); err != nil {
						return err
					}
				}
				total += info.Size()
				return nil
			}
			if !remove {
				if err := inspect(); err != nil {
					return total, err
				}
				continue
			}
			lock, err := locking.AcquireWithTimeout(ctx, artifactCacheLock(root, algorithm, entry.Name()), locking.DefaultTimeout)
			if err != nil {
				return total, err
			}
			if err := errors.Join(inspect(), lock.Release()); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}
