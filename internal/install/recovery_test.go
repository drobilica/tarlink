package install

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integration"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/state"
)

func TestInterruptedActivation(t *testing.T) {
	if home := os.Getenv("TARLINK_TEST_CRASH_HOME"); home != "" {
		layout, err := filesystem.LayoutFor(home, func(key string) string { return "" })
		if err != nil {
			t.Fatal(err)
		}
		server := newArtifactServer(t, fixtureArchive(t, "one"))
		manager := managerFor(t, layout, server)
		rollback := os.Getenv("TARLINK_TEST_CRASH_AT") == "rollback_after_switch"
		disable := os.Getenv("TARLINK_TEST_CRASH_AT") == "disable"
		update := os.Getenv("TARLINK_TEST_CRASH_AT") == "update" || rollback || disable
		if update {
			if _, err := manager.InstallWithOptions(t.Context(), server.manifest("1.0"), Options{Channel: "stable"}, nil); err != nil {
				t.Fatal(err)
			}
		}
		if rollback {
			server = newArtifactServer(t, fixtureWithIcon(t, "two", 32))
			manager.Client.HTTP = server.server.Client()
			if _, err := manager.UpdateWithOptions(t.Context(), server.manifest("2.0"), Options{Channel: "stable"}, nil); err != nil {
				t.Fatal(err)
			}
		}
		manager.fail = func(stage string) error {
			if stage == os.Getenv("TARLINK_TEST_CRASH_AT") || update && !rollback && !disable && stage == "before_state" || disable && stage == "after_package" {
				os.Exit(72)
			}
			return nil
		}
		if rollback {
			_, err = manager.Rollback(t.Context(), "fixture", nil)
		} else if update {
			item := server.manifest("2.0")
			if disable {
				item.Desktop = manifest.Desktop{}
			}
			_, err = manager.UpdateWithOptions(t.Context(), item, Options{Channel: "stable"}, nil)
		} else {
			_, err = manager.InstallWithOptions(t.Context(), server.manifest("1.0"), Options{Channel: "stable"}, nil)
		}
		t.Fatal("did not terminate at requested boundary", err)
	}
	for _, stage := range []string{"after_package", "after_integration", "after_activation", "before_state", "tamper", "update", "rollback_after_switch", "disable", "after_state", "metadata"} {
		t.Run(stage, func(t *testing.T) {
			home := t.TempDir()
			layout, err := filesystem.LayoutFor(home, func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			stop := stage
			if stop == "tamper" {
				stop = "before_state"
			}
			if stage == "metadata" {
				stop = "update"
			}
			child := exec.Command(os.Args[0], "-test.run=^TestInterruptedActivation$")
			child.Env = append(os.Environ(), "TARLINK_TEST_CRASH_HOME="+home, "TARLINK_TEST_CRASH_AT="+stop)
			output, err := child.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 72 {
				t.Fatalf("child: %v %s", err, output)
			}
			m := New(layout, nil)
			if !errors.Is(m.Pending(), ErrConflict) {
				t.Fatal("journal missing")
			}
			if err := m.WithLifecycle(t.Context(), func() error { t.Fatal("mutation ran"); return nil }); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			if stage == "metadata" {
				file := filepath.Join(m.journal(), "next")
				record, err := state.Load(file)
				if err != nil {
					t.Fatal(err)
				}
				record.PreviousChannel = "altered"
				if err := state.Write(file, record); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(m.Recover(t.Context()), ErrConflict) || m.Pending() == nil {
					t.Fatal("accepted changed metadata")
				}
				return
			}
			if stage == "tamper" {
				if err := os.WriteFile(filepath.Join(layout.Apps, "fixture", "current", "bin", "run"), []byte("changed"), 0700); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(m.Recover(t.Context()), ErrConflict) || m.Pending() == nil {
					t.Fatal("accepted changed payload")
				}
				return
			}
			for range 2 {
				if err := m.Recover(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			installed, err := state.LoadForApp(layout, "fixture")
			if stage == "after_package" {
				if !os.IsNotExist(err) || m.Pending() != nil {
					t.Fatal("unpublished install retained", err)
				}
				return
			}
			if stage == "disable" {
				if !installed.DesktopEnabled {
					t.Fatal("committed incomplete desktop removal")
				}
				if _, err := os.Stat(installed.Integration.DesktopEntry); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "rollback_after_switch" && installed.Integration.IconSHA256 == installed.Integration.PreviousIconSHA256 {
				t.Fatal("test needs distinct icons")
			}
			want := "1.0"
			if stage == "update" || stage == "rollback_after_switch" {
				want = "2.0"
				if installed.Previous != "1.0" {
					t.Fatal("previous lost", installed)
				}
			}
			if err != nil || installed.Current != want || m.Pending() != nil {
				t.Fatal(installed, err)
			}
		})
	}
}

func TestPortableDataBlocksDestructiveLifecycle(t *testing.T) {
	for _, name := range []string{"appimage.config", "appimage.home"} {
		t.Run(name, func(t *testing.T) {
			layout := testLayout(t)
			server := newArtifactServer(t, fixtureArchive(t, "one"))
			m := managerFor(t, layout, server)
			item := server.manifest("1.0")
			result, err := m.InstallWithOptions(t.Context(), item, Options{Channel: "stable"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			path, _ := layout.PackagePath(item.ID, result.State.Current, result.State.CurrentFingerprint)
			data := filepath.Join(path, name)
			if err := os.Mkdir(data, 0700); err != nil {
				t.Fatal(err)
			}
			pref := filepath.Join(data, "user")
			if err := os.WriteFile(pref, []byte("mine"), 0600); err != nil {
				t.Fatal(err)
			}
			_, repair := m.RepairSubject(t.Context(), item, nil)
			_, update := m.Update(t.Context(), server.manifest("2.0"), nil)
			_, remove := m.Uninstall(t.Context(), item.ID, nil)
			_, purge := m.UninstallAll(t.Context(), nil)
			for _, err := range []error{repair, update, remove, purge} {
				if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), data) {
					t.Fatalf("missing guard: %v", err)
				}
			}
			if content, err := os.ReadFile(pref); err != nil || string(content) != "mine" {
				t.Fatal("lost data", err)
			}
		})
	}
}

func TestPortableDataCreatedDuringUndo(t *testing.T) {
	layout := testLayout(t)
	server := newArtifactServer(t, fixtureArchive(t, "v1"))
	m := managerFor(t, layout, server)
	item := server.manifest("v1")
	fp, _ := item.ResolvedPackageFingerprint()
	path, _ := layout.PackagePath(item.ID, "v1", fp)
	data := filepath.Join(path, "appimage.home")
	m.fail = func(stage string) error {
		if stage == "before_state" {
			if err := os.Mkdir(data, 0700); err != nil {
				t.Fatal(err)
			}
			return errors.New("abort")
		}
		return nil
	}
	_, err := m.InstallWithOptions(t.Context(), item, Options{Channel: "stable"}, nil)
	if !errors.Is(err, integration.ErrRollbackIncomplete) || m.Pending() == nil {
		t.Fatal("journal not retained", err)
	}
	if _, err := os.Stat(data); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(data, filepath.Join(layout.Home, "saved")); err != nil {
		t.Fatal(err)
	}
	if err := m.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchCurrentDoubleSyncFailure(t *testing.T) {
	for _, previous := range []string{"", "old"} {
		root := t.TempDir()
		for _, dir := range []string{"old", "new"} {
			if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(root, "current")
		if previous != "" {
			if err := os.Symlink(previous, link); err != nil {
				t.Fatal(err)
			}
		}
		first, second := errors.New("publication flush"), errors.New("restoration flush")
		calls := 0
		_, err := switchCurrentWithSync(root, previous, "new", func(string) error {
			calls++
			if calls == 1 {
				return first
			}
			return second
		})
		if calls != 2 || !errors.Is(err, first) || !errors.Is(err, second) || !errors.Is(err, integration.ErrRollbackIncomplete) {
			t.Fatal(calls, err)
		}
		target, err := os.Readlink(link)
		if previous == "" && !os.IsNotExist(err) || previous != "" && (err != nil || target != previous) {
			t.Fatal(target, err)
		}
	}
}
