package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drobilica/tarlink/internal/integrity"
	"github.com/drobilica/tarlink/internal/state"
)

func TestLocalMaintenanceAndOfflineReadiness(t *testing.T) {
	core, _, _ := updatePlanFixture(t)
	ctx := t.Context()
	transport := &verifyNoNetwork{}
	core.installer.Client.HTTP.Transport = transport
	file := filepath.Join(t.TempDir(), "test.lock")
	if err := core.WriteLock(ctx, file); err != nil {
		t.Fatal(err)
	}
	check := func(ready bool) {
		report, err := core.CheckLock(ctx, file)
		if err != nil || len(report) != 3 {
			t.Fatal(report, err)
		}
		for _, entry := range report {
			if (entry.Problem == "") != ready {
				t.Fatal(entry)
			}
		}
	}
	check(true)
	storage, err := core.Storage(ctx)
	if err != nil || storage.Current == 0 || storage.Artifacts == 0 || storage.Registry == 0 {
		t.Fatal(storage, err)
	}
	private := filepath.Join(core.layout.Cache, "private-recit", "artifacts", "v1", "sha256", strings.Repeat("b", 64))
	if err := os.MkdirAll(filepath.Dir(private), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(private, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	root := core.layout.ArtifactCacheRoot()
	outside := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(outside, []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "v1", "sha256", strings.Repeat("a", 64))
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, preview := range []bool{true, false} {
		size, err := core.CleanCache(ctx, preview)
		if err != nil || size != storage.Artifacts+7 {
			t.Fatal(size, err)
		}
		check(preview)
		if _, err := os.Lstat(private); preview && err != nil || !preview && !os.IsNotExist(err) {
			t.Fatal("private cleanup", err)
		}
	}
	if _, err := os.Readlink(link); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "user" {
		t.Fatal("removed external file", err)
	}
	if report, err := core.Verify(ctx, ""); err != nil || report.Issues != 0 {
		t.Fatal(report, err)
	}
	report, err := core.DoctorFor(ctx, "alpha")
	if err != nil || len(report.Applications) != 1 || report.Applications[0].ID != "alpha" {
		t.Fatal(report, err)
	}
	if err := os.RemoveAll(filepath.Join(core.layout.Cache, "registry")); err != nil {
		t.Fatal(err)
	}
	inventory, err := core.List(ctx)
	if err != nil || len(inventory) != 3 || transport.calls != 0 {
		t.Fatal(inventory, err, transport.calls)
	}
	_, installed, err := core.Workspace(ctx, "")
	if err == nil || len(installed) != 3 {
		t.Fatal(installed, err)
	}
}

func TestSharedRuntimeDriftAndUnapprovedRepair(t *testing.T) {
	core, _, _ := updatePlanFixture(t)
	transport := &verifyNoNetwork{}
	core.installer.Client.HTTP.Transport = transport
	runtime := preflightRuntime()
	fp, err := runtime.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	path, err := core.layout.RuntimePath(runtime.ID, runtime.Version, fp)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(path, "_v2-entry-point")
	if err := os.WriteFile(entry, []byte("original"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := integrity.Record(t.Context(), path, integrity.Identity{App: runtime.ID, Version: runtime.Version, Fingerprint: fp}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alpha", "bravo"} {
		s, err := state.LoadForApp(core.layout, id)
		if err != nil {
			t.Fatal(err)
		}
		if id == "alpha" {
			s.Runtime = runtime
		} else {
			s.Previous = "old"
			s.PreviousFingerprint = testStateFingerprint
			s.PreviousArtifact = s.Artifact
			s.PreviousChannel = s.Channel
			s.PreviousRuntime = runtime
		}
		if err := state.WriteForApp(core.layout, s); err != nil {
			t.Fatal(err)
		}
	}
	report, err := core.Runtimes(t.Context(), true)
	if err != nil || len(report.Payloads) != 1 || report.Issues != 0 || !strings.Contains(report.Payloads[0].Detail, "bravo (previous)") {
		t.Fatal(report, err)
	}
	if err := os.WriteFile(entry, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	report, err = core.Runtimes(t.Context(), true)
	if err != nil || len(report.Payloads) != 1 || report.Issues != 1 {
		t.Fatal(report, err)
	}
	if core.RepairRuntime(t.Context(), "alpha", false) == nil || core.RepairRuntime(t.Context(), "bravo", true) == nil || transport.calls != 0 {
		t.Fatal("unapproved runtime acquired")
	}
	if data, err := os.ReadFile(entry); err != nil || string(data) != "changed" {
		t.Fatal("unapproved repair touched runtime", err)
	}
}
