// Package runtime owns immutable, digest-pinned execution-runtime deployments.
package runtime

import (
	"archive/tar"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integrity"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/state"
	"github.com/ulikunitz/xz"
	"golang.org/x/sys/unix"
)

// MaxArtifactBytes bounds both the compressed runtime and its extracted bytes.
const MaxArtifactBytes int64 = 2 << 30

const (
	maxRuntimeEntries = 100000
	maxRuntimePath    = 4096
	maxRuntimeDepth   = 64
)

// admittedRuntimeRoots is the exact set of top-level directory names accepted
// inside a Valve Steam Linux Runtime deployment archive. The manifest cannot
// extend this set; it is hard-coded to the two supported runtime generations.
var admittedRuntimeRoots = map[string]bool{
	"SteamLinuxRuntime_4":      true,
	"SteamLinuxRuntime_sniper": true,
}

// Progress reports runtime acquisition. Stage is "downloading" while the
// pinned artifact is fetched and "extracting" while the Valve deployment is
// materialized. A total of -1 means the total is not known upfront.
type Progress func(stage string, current, total int64)

// Ensure publishes one complete immutable deployment, or leaves no deployment
// visible. Callers hold TarLink's lifecycle lock; that lock also makes shared
// runtime acquisition converge across applications.
func Ensure(ctx context.Context, layout filesystem.Layout, client *download.Client, value *manifest.Runtime, progress Progress) (string, string, error) {
	return deploy(ctx, layout, client, value, progress, false)
}

// Repair replaces a damaged deployment only after reacquiring approved bytes.
// Callers hold the lifecycle lock and revalidate the referencing installation.
func Repair(ctx context.Context, layout filesystem.Layout, client *download.Client, value *manifest.Runtime, progress Progress) error {
	_, _, err := deploy(ctx, layout, client, value, progress, true)
	return err
}

func deploy(ctx context.Context, layout filesystem.Layout, client *download.Client, value *manifest.Runtime, progress Progress, replace bool) (string, string, error) {
	if value == nil {
		return "", "", errors.New("runtime is nil")
	}
	if err := value.Validate(); err != nil {
		return "", "", err
	}
	fingerprint, err := value.Fingerprint()
	if err != nil {
		return "", "", err
	}
	destination, err := layout.RuntimePath(value.ID, value.Version, fingerprint)
	if err != nil {
		return "", "", err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(layout.Home, layout.Runtimes); err != nil && !os.IsNotExist(err) {
		return "", "", err
	}
	if err := filesystem.CheckOwnedDirectoryWithin(layout.Home, filepath.Dir(destination)); err != nil && !os.IsNotExist(err) {
		return "", "", err
	}
	existed := false
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("runtime destination is not an owned directory")
		}
		if err := filesystem.CheckOwnedDirectoryWithin(layout.Home, destination); err != nil {
			return "", "", err
		}
		existed = true
		if !replace {
			if err := validateDeployment(destination); err != nil {
				return "", "", err
			}
			return destination, fingerprint, nil
		}
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	if err := filesystem.SecureMkdirAll(filepath.Dir(destination), 0700); err != nil {
		return "", "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".tarlink-runtime-stage-")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = filesystem.SafeRemove(filepath.Dir(destination), stage) }()
	if client == nil {
		return "", "", errors.New("runtime download client is not configured")
	}
	if client.ArtifactCache == "" && layout.Cache != "" {
		client.ArtifactCache = layout.ArtifactCacheRoot()
	}
	artifact, err := client.AcquireVerified(ctx, download.VerifiedRequest{
		URL: value.Artifact.URL, Algorithm: "sha256", Digest: value.Artifact.Verification.Digest,
		MaxBytes: MaxArtifactBytes, ReportProgress: func(current, total int64) {
			if progress != nil {
				progress("downloading", current, total)
			}
		},
	})
	if err != nil {
		return "", "", err
	}
	defer artifact.Close()
	extracted := filepath.Join(stage, "extracted")
	if err := os.Mkdir(extracted, 0700); err != nil {
		return "", "", err
	}
	if err := extractValveDeployment(ctx, artifact.File, extracted, progress); err != nil {
		return "", "", err
	}
	root, err := singleRoot(extracted)
	if err != nil {
		return "", "", err
	}
	if err := validateDeployment(root); err != nil {
		return "", "", err
	}
	if err := integrity.Record(ctx, root, integrity.Identity{App: value.ID, Version: value.Version, Fingerprint: fingerprint}); err != nil {
		return "", "", err
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if existed {
		flags = unix.RENAME_EXCHANGE
	}
	if err := unix.Renameat2(unix.AT_FDCWD, root, unix.AT_FDCWD, destination, flags); err != nil {
		return "", "", err
	}
	if err := syncDirectory(filepath.Dir(destination)); err != nil {
		return "", "", err
	}
	return destination, fingerprint, nil
}

// GC removes incomplete TarLink staging directories and deployments proven
// unreferenced by every valid retained application closure. Any malformed
// state or unexpected runtime-tree entry stops collection before deletion.
func GC(layout filesystem.Layout) error {
	if err := validateOwnedOrMissing(layout.Home, layout.States); err != nil {
		return err
	}
	if err := validateOwnedOrMissing(layout.Home, layout.Runtimes); err != nil {
		return err
	}
	states, err := os.ReadDir(layout.States)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	live := map[string]bool{}
	for _, entry := range states {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".json") {
			return errors.New("cannot determine runtime liveness from state directory")
		}
		value, err := state.LoadForApp(layout, strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			return fmt.Errorf("cannot determine runtime liveness: %w", err)
		}
		for _, candidate := range []*manifest.Runtime{value.Runtime, value.PreviousRuntime} {
			if candidate == nil {
				continue
			}
			fingerprint, err := candidate.Fingerprint()
			if err != nil {
				return err
			}
			path, err := layout.RuntimePath(candidate.ID, candidate.Version, fingerprint)
			if err != nil {
				return err
			}
			live[path] = true
		}
	}
	root, err := os.ReadDir(layout.Runtimes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, id := range root {
		if !id.IsDir() || id.Type()&os.ModeSymlink != 0 || filesystem.ValidateID(id.Name()) != nil {
			return errors.New("runtime root contains unexpected entry")
		}
		versions, err := os.ReadDir(filepath.Join(layout.Runtimes, id.Name()))
		if err != nil {
			return err
		}
		for _, version := range versions {
			if !version.IsDir() || version.Type()&os.ModeSymlink != 0 || filesystem.ValidateVersion(version.Name()) != nil {
				return errors.New("runtime version root contains unexpected entry")
			}
			deployments, err := os.ReadDir(filepath.Join(layout.Runtimes, id.Name(), version.Name()))
			if err != nil {
				return err
			}
			for _, deployment := range deployments {
				candidate := filepath.Join(layout.Runtimes, id.Name(), version.Name(), deployment.Name())
				if strings.HasPrefix(deployment.Name(), ".tarlink-runtime-stage-") {
					if !deployment.IsDir() || deployment.Type()&os.ModeSymlink != 0 || !validStageName(deployment.Name()) {
						return errors.New("runtime version contains unexpected entry")
					}
					if err := filesystem.SafeRemove(filepath.Join(layout.Runtimes, id.Name(), version.Name()), candidate); err != nil {
						return err
					}
					continue
				}
				if !deployment.IsDir() || deployment.Type()&os.ModeSymlink != 0 || !validDeploymentName(deployment.Name()) {
					return errors.New("runtime version contains unexpected entry")
				}
				if !live[candidate] {
					if err := filesystem.SafeRemove(filepath.Join(layout.Runtimes, id.Name(), version.Name()), candidate); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func validStageName(name string) bool {
	const prefix = ".tarlink-runtime-stage-"
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) {
		return false
	}
	for _, character := range name[len(prefix):] {
		if !(character >= 'a' && character <= 'z') && !(character >= '0' && character <= '9') {
			return false
		}
	}
	return true
}

func validDeploymentName(name string) bool {
	const prefix = ".tarlink-runtime-"
	if !strings.HasPrefix(name, prefix) || len(name) != len(prefix)+64 {
		return false
	}
	digest := name[len(prefix):]
	if strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func validateOwnedOrMissing(root, path string) error {
	err := filesystem.CheckOwnedDirectoryWithin(root, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func extractValveDeployment(ctx context.Context, source io.Reader, destination string, progress Progress) error {
	reader, err := xz.NewReader(source)
	if err != nil {
		return err
	}
	tarReader := tar.NewReader(reader)
	entries := 0
	var declared, done int64
	report := func() {
		if progress != nil {
			progress("extracting", done, -1)
		}
	}
	report()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > maxRuntimeEntries || header.Size < 0 || header.Size > MaxArtifactBytes || declared > MaxArtifactBytes-header.Size {
			return errors.New("runtime archive exceeds extraction budget")
		}
		declared += header.Size
		name, err := runtimePath(header.Name)
		if err != nil {
			return err
		}
		output := filepath.Join(destination, filepath.FromSlash(name))
		if err := mkdirParents(destination, path.Dir(name)); err != nil {
			return err
		}
		mode := os.FileMode(header.Mode)
		if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errors.New("runtime archive has special mode bits")
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(output, 0755); err != nil && !os.IsExist(err) {
				return err
			}
			report()
		case tar.TypeReg, tar.TypeRegA:
			f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
			if err != nil {
				return err
			}
			copyErr := copyWithProgress(ctx, f, io.LimitReader(tarReader, header.Size), header.Size, func(n int64) {
				done += n
				report()
			})
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if header.Mode&0111 != 0 {
				if err := os.Chmod(output, 0755); err != nil {
					return err
				}
			}
		case tar.TypeSymlink:
			if err := safeLink(name, header.Linkname); err != nil {
				return err
			}
			if err := os.Symlink(header.Linkname, output); err != nil {
				return err
			}
			report()
		default:
			return errors.New("runtime archive contains unsupported entry type")
		}
	}
	return nil
}

func copyWithProgress(ctx context.Context, dst io.Writer, src io.Reader, size int64, report func(n int64)) error {
	if size == 0 {
		return nil
	}
	buf := make([]byte, 1<<20)
	remaining := size
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := int64(len(buf))
		if chunk > remaining {
			chunk = remaining
		}
		n, err := io.ReadFull(src, buf[:chunk])
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			remaining -= int64(n)
			report(int64(n))
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if remaining > 0 {
					return io.ErrUnexpectedEOF
				}
				return nil
			}
			return err
		}
	}
	return nil
}

func runtimePath(value string) (string, error) {
	trimmed := strings.TrimSuffix(value, "/")
	if value == "" || len(value) > maxRuntimePath || path.Clean(value) != trimmed || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") || strings.Contains(value, "../") || pathDepth(trimmed) > maxRuntimeDepth {
		return "", errors.New("unsafe runtime archive path")
	}
	root := strings.SplitN(trimmed, "/", 2)[0]
	if !admittedRuntimeRoots[root] {
		return "", errors.New("unsafe runtime archive path")
	}
	return trimmed, nil
}

func pathDepth(value string) int { return len(strings.Split(value, "/")) }
func safeLink(name, target string) error {
	if target == "" || path.IsAbs(target) || strings.Contains(target, "\\") {
		return errors.New("unsafe runtime symlink")
	}
	nameRoot := strings.SplitN(name, "/", 2)[0]
	resolved := path.Clean(path.Join(path.Dir(name), target))
	resolvedRoot := strings.SplitN(resolved, "/", 2)[0]
	if resolvedRoot != nameRoot {
		return errors.New("runtime symlink escapes deployment")
	}
	return nil
}
func mkdirParents(root, relative string) error {
	if relative == "." {
		return nil
	}
	current := root
	for _, component := range strings.Split(relative, "/") {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("runtime archive parent is unsafe")
		}
	}
	return nil
}
func singleRoot(root string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 || !entries[0].IsDir() || entries[0].Type()&os.ModeSymlink != 0 || !admittedRuntimeRoots[entries[0].Name()] {
		return "", errors.New("runtime archive must contain a single admitted deployment root")
	}
	return filepath.Join(root, entries[0].Name()), nil
}
func validateDeployment(root string) error {
	entry := filepath.Join(root, "_v2-entry-point")
	info, err := os.Lstat(entry)
	if err != nil {
		return fmt.Errorf("runtime entry point: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return errors.New("runtime entry point is not executable")
	}
	rootName := filepath.Base(root)
	return filepath.WalkDir(root, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return safeLink(rootName+"/"+filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator))), target)
		}
		if !entry.Type().IsRegular() && !entry.IsDir() {
			return errors.New("runtime deployment contains special file")
		}
		return nil
	})
}
func syncDirectory(directory string) error {
	file, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
