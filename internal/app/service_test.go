package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/drobilica/tarlink/internal/artifactrepo"
	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/install"
	"github.com/drobilica/tarlink/internal/integration"
)

func repositoryServiceDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func repositoryServiceArchive(t *testing.T, artifacts map[string][]byte) []byte {
	t.Helper()
	var output bytes.Buffer
	gzipWriter := gzip.NewWriter(&output)
	tarWriter := tar.NewWriter(gzipWriter)
	add := func(name string, mode int64, body []byte) {
		t.Helper()
		typeFlag := byte(tar.TypeDir)
		if body != nil {
			typeFlag = tar.TypeReg
		}
		header := &tar.Header{Name: name, Mode: mode, Typeflag: typeFlag, Size: int64(len(body))}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if len(body) != 0 {
			if _, err := tarWriter.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("tarlink-registry-main/", 0o755, nil)
	add("tarlink-registry-main/apps/", 0o755, nil)
	for id, content := range artifacts {
		manifest := `schema: 5
id: ` + id + `
name: ` + id + `
summary: Registry service fixture
homepage: https://example.com/
categories: [utilities]
release:
  current: "1.0"
  archive: tar.gz
  verification:
    algorithm: sha256
  releases:
    - version: "1.0"
      artifacts:
        linux-amd64:
          url: https://example.com/` + id + `.tar.gz
          verification:
            digest: ` + repositoryServiceDigest(content) + `
            source: https://example.com/SHA256SUMS
application:
  executable:
    name: ` + id + `
    path: ` + id + `
`
		add("tarlink-registry-main/apps/"+id+"/", 0o755, nil)
		add("tarlink-registry-main/apps/"+id+"/manifest.yaml", 0o644, []byte(manifest))
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func repositoryServiceCore(t *testing.T, archive []byte, artifacts map[string][]byte) (*Core, *int) {
	t.Helper()
	return registryRuntimeCore(t, func(request *http.Request) (*http.Response, error) {
		var payload []byte
		if request.URL.Host == "example.com" {
			name := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/"), ".tar.gz")
			payload = artifacts[name]
			if payload == nil {
				return nil, errors.New("no artifact fixture for " + name)
			}
		} else {
			payload = archive
		}
		return &http.Response{
			StatusCode:    http.StatusOK,
			Body:          io.NopCloser(bytes.NewReader(payload)),
			Header:        make(http.Header),
			Request:       request,
			ContentLength: int64(len(payload)),
		}, nil
	})
}

func repositoryServiceBootstrap(t *testing.T, core *Core) {
	t.Helper()
	if _, err := core.Search(context.Background(), "bravo"); err != nil {
		t.Fatal(err)
	}
}

func repositoryServiceObject(t *testing.T, repo, digest string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(repo, "v1", "sha256", digest))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestRepositorySyncReusesCanonicalVerifiedCache(t *testing.T) {
	content := []byte("bravo artifact bytes")
	digest := repositoryServiceDigest(content)
	artifacts := map[string][]byte{"bravo": content}
	archive := repositoryServiceArchive(t, artifacts)
	artifactUnavailable := false
	core, _ := registryRuntimeCore(t, func(request *http.Request) (*http.Response, error) {
		payload := archive
		if request.URL.Host == "example.com" {
			if artifactUnavailable {
				return nil, errors.New("artifact network disabled")
			}
			payload = artifacts[strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/"), ".tar.gz")]
		}
		return &http.Response{
			StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload)),
			Header: make(http.Header), Request: request, ContentLength: int64(len(payload)),
		}, nil
	})
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	core.installer.Client.ArtifactCache = core.layout.ArtifactCacheRoot()
	verified, err := core.installer.Client.AcquireVerified(context.Background(), download.VerifiedRequest{
		URL: "https://example.com/bravo.tar.gz", Algorithm: "sha256", Digest: digest,
	})
	if err != nil {
		t.Fatalf("prepare canonical cache object: %v", err)
	}
	_ = verified.Close()
	if _, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false); err != nil {
		t.Fatalf("initial sync error = %v", err)
	}
	if got := repositoryServiceObject(t, repo, digest); got != string(content) {
		t.Fatalf("synced object = %q", got)
	}
	// The verified object is now in the canonical cache. Removing the
	// repository object and disabling the network must still repair it from
	// the cache, proving the sync adapter reuses verified bytes.
	if err := os.Remove(filepath.Join(repo, "v1", "sha256", digest)); err != nil {
		t.Fatal(err)
	}
	artifactUnavailable = true
	report, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false)
	if err != nil {
		t.Fatalf("cache-reuse sync error = %v", err)
	}
	if report.Downloaded != 1 {
		t.Fatalf("cache-reuse sync report = %+v, want one downloaded object", report)
	}
	if got := repositoryServiceObject(t, repo, digest); got != string(content) {
		t.Fatalf("restored object = %q", got)
	}
}

func TestRepositoryStatusMissingOnlyIsNotFound(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	report, err := core.RepositoryStatus(context.Background(), repo, artifactrepo.Selection{})
	if CodeOf(err) != CodeNotFound {
		t.Fatalf("error = %v, want CodeNotFound", err)
	}
	if report.Missing == 0 || report.Missing != report.Required {
		t.Fatalf("report = %+v", report)
	}
	if report.Revision == "" {
		t.Fatal("revision is not visible")
	}
}

func TestRepositoryStatusCorruptWinsOverMissing(t *testing.T) {
	artifacts := map[string][]byte{
		"bravo":   []byte("bravo artifact bytes"),
		"charlie": []byte("charlie artifact bytes"),
	}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	if _, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false); err != nil {
		t.Fatal(err)
	}
	charlieDigest := repositoryServiceDigest(artifacts["charlie"])
	if err := os.Remove(filepath.Join(repo, "v1", "sha256", charlieDigest)); err != nil {
		t.Fatal(err)
	}
	bravoDigest := repositoryServiceDigest(artifacts["bravo"])
	if err := os.WriteFile(filepath.Join(repo, "v1", "sha256", bravoDigest), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := core.RepositoryStatus(context.Background(), repo, artifactrepo.Selection{})
	if CodeOf(err) != CodeChecksum {
		t.Fatalf("error = %v, want CodeChecksum", err)
	}
	if report.Corrupt != 1 || report.Missing != 1 {
		t.Fatalf("report = %+v", report)
	}
}

func TestRepositoryVerifyAbsentIsNotFound(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	_, err := core.RepositoryVerify(context.Background(), filepath.Join(t.TempDir(), "absent"))
	if CodeOf(err) != CodeNotFound {
		t.Fatalf("error = %v, want CodeNotFound", err)
	}
}

func TestRepositoryVerifyCorruptIsChecksum(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	if _, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false); err != nil {
		t.Fatal(err)
	}
	bravoDigest := repositoryServiceDigest(artifacts["bravo"])
	if err := os.WriteFile(filepath.Join(repo, "v1", "sha256", bravoDigest), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := core.RepositoryVerify(context.Background(), repo)
	if CodeOf(err) != CodeChecksum {
		t.Fatalf("error = %v, want CodeChecksum", err)
	}
	if report.Corrupt != 1 {
		t.Fatalf("report = %+v", report)
	}
}

func TestRepositoryDryRunPlansWithoutMutating(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, requests := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	before := *requests
	repo := filepath.Join(t.TempDir(), "repository")
	report, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !report.DryRun || report.Plan == nil {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Plan.Acquire) != report.Required || report.Required == 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.Plan.Repair) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if report.Downloaded != 0 || report.Repaired != 0 || report.Removed != 0 {
		t.Fatalf("completed counters are nonzero: %+v", report)
	}
	if _, statErr := os.Lstat(repo); !os.IsNotExist(statErr) {
		t.Fatal("dry run created the absent path")
	}
	if *requests != before {
		t.Fatalf("registry cache was refreshed: %d requests", *requests-before)
	}
}

func TestRepositorySyncFailureKeepsPartialReport(t *testing.T) {
	artifacts := map[string][]byte{
		"bravo":   []byte("bravo artifact bytes"),
		"charlie": []byte("charlie artifact bytes"),
	}
	served := map[string][]byte{
		"bravo":   artifacts["bravo"],
		"charlie": []byte("wrong bytes for charlie"),
	}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), served)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	report, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false)
	if err == nil {
		t.Fatal("expected sync failure")
	}
	if report.Downloaded != 1 || report.Missing != 1 {
		t.Fatalf("report = %+v", report)
	}
	if report.Removed != 0 {
		t.Fatalf("report = %+v", report)
	}
	if report.Revision == "" {
		t.Fatal("revision is not visible on failure")
	}
	bravoDigest := repositoryServiceDigest(artifacts["bravo"])
	if got := repositoryServiceObject(t, repo, bravoDigest); got != string(artifacts["bravo"]) {
		t.Fatalf("bravo object = %q", got)
	}
}

func TestRepositorySyncSecondRunIsIdempotent(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	first, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Downloaded != first.Required || first.Required == 0 {
		t.Fatalf("first report = %+v", first)
	}
	bravoDigest := repositoryServiceDigest(artifacts["bravo"])
	if got := repositoryServiceObject(t, repo, bravoDigest); got != string(artifacts["bravo"]) {
		t.Fatalf("bravo object = %q", got)
	}
	descriptor := filepath.Join(repo, "repository.json")
	beforeDescriptor, err := os.ReadFile(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Lstat(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	second, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if second.Downloaded != 0 || second.Repaired != 0 || second.Removed != 0 {
		t.Fatalf("second report = %+v", second)
	}
	if second.Unchanged != second.Required {
		t.Fatalf("second report = %+v", second)
	}
	if got := repositoryServiceObject(t, repo, bravoDigest); got != string(artifacts["bravo"]) {
		t.Fatalf("bravo object = %q", got)
	}
	afterDescriptor, err := os.ReadFile(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterDescriptor) != string(beforeDescriptor) {
		t.Fatalf("repository.json rewritten: %q", afterDescriptor)
	}
	afterInfo, err := os.Lstat(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatal("repository.json metadata rewritten by idempotent sync")
	}
}

func TestRepositorySyncPreservesOrphanEverywhere(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	if _, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false); err != nil {
		t.Fatal(err)
	}
	orphanDigest := repositoryServiceDigest([]byte("orphan bytes"))
	if err := os.WriteFile(filepath.Join(repo, "v1", "sha256", orphanDigest), []byte("orphan bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	narrowed, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{App: "bravo"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.Removed != 0 {
		t.Fatalf("narrowed report = %+v", narrowed)
	}
	if narrowed.Retained != 1 {
		t.Fatalf("narrowed report = %+v", narrowed)
	}
	if len(narrowed.RetainedObjects) != 1 || narrowed.RetainedObjects[0].Digest != orphanDigest || narrowed.RetainedObjects[0].State != artifactrepo.StateRetained {
		t.Fatalf("narrowed report = %+v", narrowed)
	}
	if got := repositoryServiceObject(t, repo, orphanDigest); got != "orphan bytes" {
		t.Fatalf("orphan object = %q", got)
	}
	unrestricted, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if unrestricted.Removed != 0 {
		t.Fatalf("unrestricted report = %+v", unrestricted)
	}
	if unrestricted.Retained != 1 {
		t.Fatalf("unrestricted report = %+v", unrestricted)
	}
	if len(unrestricted.RetainedObjects) != 1 || unrestricted.RetainedObjects[0].Digest != orphanDigest || unrestricted.RetainedObjects[0].State != artifactrepo.StateRetained {
		t.Fatalf("unrestricted report = %+v", unrestricted)
	}
	if got := repositoryServiceObject(t, repo, orphanDigest); got != "orphan bytes" {
		t.Fatalf("orphan object = %q", got)
	}
}

func TestRepositoryStatusRetainedExtrasAreHealthy(t *testing.T) {
	artifacts := map[string][]byte{"bravo": []byte("bravo artifact bytes")}
	core, _ := repositoryServiceCore(t, repositoryServiceArchive(t, artifacts), artifacts)
	repositoryServiceBootstrap(t, core)
	repo := filepath.Join(t.TempDir(), "repository")
	if _, err := core.RepositorySync(context.Background(), repo, artifactrepo.Selection{}, false); err != nil {
		t.Fatal(err)
	}
	orphanDigest := repositoryServiceDigest([]byte("orphan bytes"))
	if err := os.WriteFile(filepath.Join(repo, "v1", "sha256", orphanDigest), []byte("orphan bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := core.RepositoryStatus(context.Background(), repo, artifactrepo.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Missing != 0 || report.Corrupt != 0 {
		t.Fatalf("report = %+v", report)
	}
	if report.Unchanged != report.Required {
		t.Fatalf("report = %+v", report)
	}
	if report.Retained != 1 {
		t.Fatalf("report = %+v", report)
	}
	if len(report.RetainedObjects) != 1 || report.RetainedObjects[0].Digest != orphanDigest || report.RetainedObjects[0].State != artifactrepo.StateRetained {
		t.Fatalf("report = %+v", report)
	}
}

func TestRuntimeSubjectProgressKeepsRuntimeIdentity(t *testing.T) {
	core := &Core{}
	var events []Progress
	sink := func(event Progress) { events = append(events, event) }
	report := core.progress(sink, "magic-sushi")
	report("downloading", "runtime", 10, 100)
	report("extracting", "runtime", 5, -1)
	report("downloading", "package-artifact", 10, 100)
	if len(events) != 3 {
		t.Fatalf("progress events = %d, want 3", len(events))
	}
	if events[0].Subject != ProgressSubjectRuntime || events[0].Stage != ProgressDownloading || events[0].Description != "Downloading runtime" || events[0].AppID != "magic-sushi" {
		t.Fatalf("runtime download event = %+v", events[0])
	}
	if events[1].Subject != ProgressSubjectRuntime || events[1].Stage != ProgressExtracting || events[1].Description != "Extracting runtime" {
		t.Fatalf("runtime extraction event = %+v", events[1])
	}
	if events[2].Subject != ProgressSubjectPackageArtifact || events[2].Description != "" {
		t.Fatalf("package event = %+v", events[2])
	}
}

func TestClassifyKeepsErrorsBesideAnIncompleteRollback(t *testing.T) {
	// One entry failed with a conflict while another failed with a plain error
	// whose undo also failed: the conflict still decides the code.
	rollback := integration.JoinRollback(errors.New("validation failed"), syscall.EACCES)
	err := classify("uninstall", errors.Join(rollback, integration.ErrConflict))
	if got := CodeOf(err); got != CodeConflict {
		t.Fatalf("code = %q, want %q (err: %v)", got, CodeConflict, err)
	}
}

func TestClassifyIgnoresUndoErrorsWhenARollbackIsJoined(t *testing.T) {
	// An update failed, its undo hit EACCES, and releasing the lock failed too:
	// the undo's permission error must not become the code.
	rollback := integration.JoinRollback(errors.New("disk write failed"), syscall.EACCES)
	err := classify("update", errors.Join(rollback, errors.New("release lock")))
	if got := CodeOf(err); got != "" {
		t.Fatalf("code = %q, want no code (err: %v)", got, err)
	}
}

func TestClassifyUsesTheFailureThatStartedAnIncompleteRollback(t *testing.T) {
	for _, test := range []struct {
		name  string
		cause error
		want  ErrorCode
	}{
		{"plain failure keeps no code", errors.New("disk write failed"), ""},
		{"conflict stays a conflict", install.ErrConflict, CodeConflict},
		{"nested rollback uses innermost cause", integration.JoinRollback(install.ErrPinned, errors.New("inner undo")), CodePinned},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The undo failed with permission and conflict errors; neither may
			// replace the code of the failure that started the rollback.
			undo := errors.Join(syscall.EACCES, integration.ErrConflict)
			err := classify("update", integration.JoinRollback(fmt.Errorf("activate: %w", test.cause), undo))
			if got := CodeOf(err); got != test.want {
				t.Fatalf("code = %q, want %q (err: %v)", got, test.want, err)
			}
			if !errors.Is(err, integration.ErrRollbackIncomplete) {
				t.Fatalf("classified error lost ErrRollbackIncomplete: %v", err)
			}
		})
	}
}

func TestDiskSpaceAdvicePreservesCause(t *testing.T) {
	err := classify("install", &os.PathError{Op: "write", Path: "state", Err: syscall.ENOSPC})
	if !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "tarlink storage") || !strings.Contains(err.Error(), "write state") {
		t.Fatal(err)
	}
	if err := classify("install", syscall.EACCES); CodeOf(err) != CodePermission || strings.Contains(err.Error(), "tarlink storage") {
		t.Fatal(err)
	}
}
