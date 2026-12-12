package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integration"
	"github.com/drobilica/tarlink/internal/integrity"
	"github.com/drobilica/tarlink/internal/state"
	"golang.org/x/sys/unix"
)

// Only one publisher can hold the lifecycle lock. Publish the two strict
// state records together before the first externally visible rename.
func (m *Manager) journal() string { return filepath.Join(m.Layout.Locks, "activation") }

func (m *Manager) Pending() error {
	if err := filesystem.CheckOwnedDirectoryWithin(m.Layout.Home, m.Layout.Locks); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, err := os.Lstat(m.journal())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: interrupted activation at %q. Run tarlink recover", ErrConflict, m.journal())
}

func (m *Manager) beginActivation(old *state.State, next state.State) error {
	if err := next.ValidateForLayout(m.Layout); err != nil {
		return err
	}
	if err := m.Pending(); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(m.Layout.Locks, ".activation-")
	if err != nil {
		return err
	}
	defer filesystem.SafeRemoveIfExists(m.Layout.Locks, stage)
	if old != nil {
		if err := state.Write(filepath.Join(stage, "old"), *old); err != nil {
			return err
		}
	}
	if err := state.Write(filepath.Join(stage, "next"), next); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, m.journal(), unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return syncDirectory(m.Layout.Locks)
}

func (m *Manager) finishActivation() error {
	// Retire the entire journal atomically. A crash during cleanup cannot
	// change an update into an apparent first installation.
	dir, err := os.MkdirTemp(m.Layout.Locks, ".retired-")
	if err != nil {
		return err
	}
	defer filesystem.SafeRemoveIfExists(m.Layout.Locks, dir)
	if err := os.Rename(m.journal(), filepath.Join(dir, "activation")); err != nil {
		return err
	}
	return syncDirectory(m.Layout.Locks)
}

func (m *Manager) Recover(ctx context.Context) error {
	return m.withLock(ctx, func() error {
		dir := m.journal()
		if err := filesystem.CheckOwnedDirectoryWithin(m.Layout.Home, dir); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		next, err := state.Load(filepath.Join(dir, "next"))
		if err != nil {
			return err
		}
		if err := next.ValidateForLayout(m.Layout); err != nil {
			return err
		}
		id := next.App
		lock, err := m.lock(ctx, id)
		if err != nil {
			return err
		}
		defer lock.Release()
		if err := m.validateManagedRoots(); err != nil {
			return err
		}
		old, err := state.Load(filepath.Join(dir, "old"))
		fresh := os.IsNotExist(err)
		if fresh {
			if next.Previous != "" {
				return ErrConflict
			}
		} else if err != nil {
			return err
		} else if old.ValidateForLayout(m.Layout) != nil || old.App != id || old.Authority != next.Authority || old.Current != next.Previous || old.CurrentFingerprint != next.PreviousFingerprint ||
			old.Channel != next.PreviousChannel || old.Artifact != next.PreviousArtifact || !reflect.DeepEqual(old.Runtime, next.PreviousRuntime) {
			return ErrConflict
		}
		current, err := state.LoadForApp(m.Layout, id)
		committed := err == nil && reflect.DeepEqual(current, next)
		if !committed && !(fresh && os.IsNotExist(err)) && (fresh || err != nil || !reflect.DeepEqual(current, old)) {
			return fmt.Errorf("%w: state differs from both activation records", ErrConflict)
		}
		path, err := m.Layout.PackagePath(id, next.Current, next.CurrentFingerprint)
		if err != nil {
			return err
		}
		root := filepath.Join(m.Layout.Apps, id)
		target, err := m.currentTarget(id, next.Current, next.CurrentFingerprint)
		if err != nil {
			return err
		}
		previous := ""
		if !fresh {
			previous, err = m.currentTarget(id, old.Current, old.CurrentFingerprint)
			if err != nil {
				return err
			}
			if err := m.validateManagedPackage(id, old.Current, old.CurrentFingerprint); err != nil {
				return err
			}
		}
		spec, err := m.integrationSpec(next, "", nil)
		if err != nil {
			return err
		}
		if err := filesystem.CheckOwnedDirectoryWithin(m.Layout.Home, root); err != nil {
			if fresh && !committed && os.IsNotExist(err) {
				if err := integration.RemoveOwned(spec); err != nil {
					return err
				}
				return m.finishActivation()
			}
			return err
		}
		active, err := os.Readlink(filepath.Join(root, "current"))
		if err != nil && !(fresh && os.IsNotExist(err)) {
			return err
		}
		if active != target && (active != previous || committed) {
			return fmt.Errorf("%w: unexpected active package", ErrConflict)
		}
		if err := filesystem.CheckOwnedDirectoryWithin(m.Layout.Home, path); err != nil {
			if os.IsNotExist(err) && !committed {
				if fresh {
					if err := integration.RemoveOwned(spec); err != nil {
						return err
					}
					if active == target {
						if err := os.Remove(filepath.Join(root, "current")); err != nil {
							return err
						}
						if err := syncDirectory(root); err != nil {
							return err
						}
					}
					if err := removeEmptyDirectory(filepath.Dir(path)); err != nil {
						return err
					}
					if err := removeEmptyDirectory(root); err != nil {
						return err
					}
				} else {
					before, err := m.integrationSpec(old, "", nil)
					if err != nil {
						return err
					}
					if err := validateTransition(before, next, old); err != nil {
						return err
					}
					if active != previous {
						if _, err := switchCurrent(root, target, previous); err != nil {
							return err
						}
					}
				}
				return m.finishActivation()
			}
			return err
		}
		// A rollback reuses an existing deployment. Before state commit, the
		// old integration can still be intact even after the link has switched.
		// Restore the old pointer in that case, without deleting either payload
		// or requiring a baseline from an older installation.
		retained := !fresh && old.Previous == next.Current && old.PreviousFingerprint == next.CurrentFingerprint
		if retained && !committed {
			before, err := m.integrationSpec(old, "", nil)
			if err != nil {
				return err
			}
			if validateTransition(before, next, old) == nil {
				if active != previous {
					if _, err := switchCurrent(root, target, previous); err != nil {
						return err
					}
				}
				return m.finishActivation()
			}
		}
		changes, err := integrity.Verify(ctx, path, integrity.Identity{App: id, Version: next.Current, Fingerprint: next.CurrentFingerprint, AppImage: next.Artifact == "appimage"})
		if err != nil {
			return err
		}
		if len(changes) > 0 {
			return fmt.Errorf("%w: interrupted payload has changed", ErrConflict)
		}
		if err := validateTransition(spec, old, next); err != nil {
			// Only discard a staged package if the old installation is provably
			// intact and the candidate is not a retained rollback package.
			if committed || active != previous {
				return err
			}
			if fresh {
				if check := integration.ValidateOwnedForRemoval(spec); check != nil {
					return check
				}
				if err := integration.RemoveOwned(spec); err != nil {
					return err
				}
			} else {
				before, check := m.integrationSpec(old, "", nil)
				if check != nil {
					return check
				}
				if check := validateTransition(before, next, old); check != nil {
					return errors.Join(err, check)
				}
				if retained {
					return m.finishActivation()
				}
			}
			if err := protectPackage(path); err != nil {
				return err
			}
			if err := filesystem.SafeRemove(root, path); err != nil {
				return err
			}
			if err := removeEmptyDirectory(filepath.Dir(path)); err != nil {
				return err
			}
			if fresh {
				if err := removeEmptyDirectory(root); err != nil {
					return err
				}
			}
			return m.finishActivation()
		}
		if active != target {
			if _, err := switchCurrent(root, previous, target); err != nil {
				return err
			}
		}
		if !committed {
			if _, err := m.persistState(next); err != nil {
				return err
			}
		}
		if !fresh {
			if warnings := m.removeSupersededPackage(id, &old, next, root, nil); len(warnings) > 0 {
				return fmt.Errorf("activation cleanup: %v", warnings)
			}
		}
		return m.finishActivation()
	})
}

// A change may remove links, icons or the desktop entry. Checking the new
// set alone cannot distinguish an interrupted removal from a completed one.
func validateTransition(spec integration.Spec, from, to state.State) error {
	if err := integration.ValidateOwned(spec); err != nil {
		return err
	}
	paths := func(s state.State) map[string]bool {
		p := map[string]bool{s.Integration.IconFile: true, s.Integration.DesktopEntry: true}
		for _, exe := range s.Integration.Executables {
			p[exe.Link] = true
		}
		delete(p, "")
		return p
	}
	kept := paths(to)
	for path := range paths(from) {
		if kept[path] {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%w: obsolete integration still present at %q", ErrConflict, path)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
