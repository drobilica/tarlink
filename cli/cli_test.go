package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drobilica/tarlink/internal/app"
	"github.com/drobilica/tarlink/internal/artifactrepo"
	"github.com/drobilica/tarlink/internal/freshness"
	"github.com/drobilica/tarlink/internal/research"
	"github.com/drobilica/tarlink/internal/version"
)

func TestProgressNonTTYIsBoundedAndUsesIECBytes(t *testing.T) {
	var out bytes.Buffer
	progress := newProgressRenderer(&out, false)
	for i := int64(0); i < 40; i++ {
		progress.report(app.Progress{Stage: app.ProgressDownloading, BytesDone: (i + 1) << 20, BytesTotal: 64 << 20})
	}
	value := out.String()
	if strings.ContainsAny(value, "\r\x1b") || strings.Count(value, "Downloading") != 1 || !strings.Contains(value, "1.0 MiB / 64.0 MiB") {
		t.Fatalf("unexpected non-TTY progress output: %q", value)
	}
}

func TestPrintChangesIncludesCanonicalAnalysis(t *testing.T) {
	var out bytes.Buffer
	v := research.CandidateChanges{Summary: map[string]int{"RECHECK": 1}, Results: []research.CandidateDecision{{ID: "demo", Decision: "RECHECK", Reason: "NEW_RELEASE", Old: research.ReleaseIdentity{ReleaseTag: "v1", ReleaseID: 1}, Current: &research.ReleaseIdentity{ReleaseTag: "v2", ReleaseID: 2}, Analysis: &research.ReleaseAnalysis{Assessment: research.AssessmentNeedsReview, MissingLibraries: []string{"libSDL2.so.0"}}, Delta: []research.ReleaseDelta{research.DeltaNeedsReview}}}}
	if err := printChanges(&out, v); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"assessment: needs-review", "delta: NEEDS_REVIEW", "required-libs: libSDL2.so.0"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestProgressTTYFinishesBeforeFinalOutput(t *testing.T) {
	var out bytes.Buffer
	progress := newProgressRenderer(&out, true)
	progress.report(app.Progress{Stage: app.ProgressActivating})
	output := progressOutput{Writer: &out, finish: progress.finish}
	if _, err := fmt.Fprintln(output, "Installed tiled 1.12.2"); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "\rActivating                                                                      \nInstalled tiled 1.12.2\n"; got != want {
		t.Fatalf("TTY output=%q want=%q", got, want)
	}
}

type fakeService struct {
	applications   []app.Application
	uninstalled    []string
	uninstalledAll bool
	tarlinkVersion app.TarLinkVersion
	upgradeValue   app.TarLinkVersion
	pathConflicts  []app.PathConflict
	pathChecked    string
	installed      []string
	doctorReport   app.DoctorReport
	synced         bool
}

type batchFakeService struct {
	fakeService
	installBatch   app.BatchResult
	uninstallBatch app.BatchResult
	installIDs     []string
	uninstallIDs   []string
	forcePath      bool
}

func (f *batchFakeService) ResolveInstallBatch(context.Context, []string) ([]app.BatchTarget, error) {
	return nil, nil
}
func (f *batchFakeService) InstallBatch(context.Context, []string, app.ProgressSink) (app.BatchResult, error) {
	return f.installBatch, nil
}
func (f *batchFakeService) InstallBatchWithOptions(_ context.Context, ids []string, force bool, _ app.ProgressSink) (app.BatchResult, error) {
	f.installIDs = append([]string(nil), ids...)
	f.forcePath = force
	return f.installBatch, nil
}
func (f *batchFakeService) UninstallBatch(_ context.Context, ids []string, _ app.ProgressSink) (app.BatchResult, error) {
	f.uninstallIDs = append([]string(nil), ids...)
	return f.uninstallBatch, nil
}

func (f *fakeService) Install(_ context.Context, appID string, _ app.ProgressSink) (app.Result, error) {
	f.installed = append(f.installed, appID)
	return app.Result{AppID: "blender", Version: "5.2.0"}, nil
}
func (f *fakeService) Update(context.Context, string, app.ProgressSink) (app.Result, error) {
	return app.Result{}, errors.New("unused")
}
func (f *fakeService) UpdateAll(context.Context, app.ProgressSink) (app.UpdateAllResult, error) {
	return app.UpdateAllResult{}, errors.New("unused")
}
func (f *fakeService) Uninstall(_ context.Context, appID string, _ app.ProgressSink) (app.Result, error) {
	f.uninstalled = append(f.uninstalled, appID)
	return app.Result{AppID: appID}, nil
}
func (f *fakeService) UninstallAll(context.Context, app.ProgressSink) (app.UninstallAllResult, error) {
	f.uninstalledAll = true
	return app.UninstallAllResult{}, nil
}
func (f *fakeService) Rollback(context.Context, string, app.ProgressSink) (app.Result, error) {
	return app.Result{}, errors.New("unused")
}
func (f *fakeService) List(context.Context) ([]app.Application, error) { return f.applications, nil }
func (f *fakeService) ListAvailable(context.Context) ([]app.Application, error) {
	return f.applications, nil
}
func (f *fakeService) Info(context.Context, string) (app.Application, error) {
	return f.applications[0], nil
}
func (f *fakeService) Search(context.Context, string) ([]app.Application, error) {
	return f.applications, nil
}
func (f *fakeService) Versions(context.Context, string) ([]app.Version, error) {
	return []app.Version{{Version: "1", Status: "current"}}, nil
}
func (f *fakeService) SyncRegistry(context.Context, app.ProgressSink) (time.Time, error) {
	f.synced = true
	return time.Date(2026, 8, 27, 12, 34, 56, 0, time.UTC), nil
}
func (f *fakeService) CheckTarLinkVersion(context.Context) (app.TarLinkVersion, error) {
	return f.tarlinkVersion, nil
}
func (f *fakeService) CheckTarLinkVersionFresh(context.Context) (app.TarLinkVersion, error) {
	return f.tarlinkVersion, nil
}
func (f *fakeService) UpgradeTarLink(context.Context, app.ProgressSink) (app.TarLinkVersion, error) {
	if f.upgradeValue.Current != "" {
		return f.upgradeValue, nil
	}
	return app.TarLinkVersion{}, errors.New("unused")
}
func (f *fakeService) CheckInstallPath(appID string) ([]app.PathConflict, error) {
	f.pathChecked = appID
	return f.pathConflicts, nil
}
func (f *fakeService) Doctor(context.Context) (app.DoctorReport, error) {
	return f.doctorReport, nil
}

type freshnessService struct {
	fakeService
	report freshness.Report
}

type researchService struct {
	result  app.ResearchResult
	err     error
	options app.ResearchOptions
}

type registryCheckService struct {
	fakeService
	options app.RegistryCheckOptions
	result  app.RegistryCheckResult
	err     error
}

func (f *registryCheckService) CheckRegistry(_ context.Context, options app.RegistryCheckOptions) (app.RegistryCheckResult, error) {
	f.options = options
	return f.result, f.err
}

func (f *researchService) Research(_ context.Context, options app.ResearchOptions) (app.ResearchResult, error) {
	f.options = options
	return f.result, f.err
}

func TestRegistryProvenanceCommandIsRemoved(t *testing.T) {
	if code := (Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "provenance", "owner/repo"}); code != 2 {
		t.Fatalf("provenance exit code = %d, want 2", code)
	}
}

func TestRepositorySelectionFlags(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantUsage bool
	}{
		{name: "sync app", args: []string{"repository", "sync", "/tmp/repository", "--app", "magic-sushi", "--platform", "linux-amd64", "--dry-run"}},
		{name: "sync all", args: []string{"repository", "sync", "/tmp/repository", "--all-retained", "--dry-run"}},
		{name: "status app", args: []string{"repository", "status", "/tmp/repository", "--app", "magic-sushi"}},
		{name: "status all", args: []string{"repository", "status", "/tmp/repository", "--all-retained"}},
		{name: "sync neither", args: []string{"repository", "sync", "/tmp/repository", "--dry-run"}},
		{name: "sync both", args: []string{"repository", "sync", "/tmp/repository", "--app", "magic-sushi", "--all-retained", "--dry-run"}},
		{name: "status neither", args: []string{"repository", "status", "/tmp/repository"}},
		{name: "status both", args: []string{"repository", "status", "/tmp/repository", "--app", "magic-sushi", "--all-retained"}},
		{name: "sync no selector", args: []string{"repository", "sync", "/tmp/repository"}},
		{name: "status no selector", args: []string{"repository", "status", "/tmp/repository"}},
		{name: "sync missing path", args: []string{"repository", "sync"}, wantUsage: true},
		{name: "status missing path", args: []string{"repository", "status"}, wantUsage: true},
		{name: "sync unknown flag", args: []string{"repository", "sync", "/tmp/repository", "--bogus"}, wantUsage: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := Runner{Stdout: io.Discard, Stderr: io.Discard}
			root := runner.rootCommand(newProgressRenderer(io.Discard, false), io.Discard, io.Discard)
			root.SetArgs(test.args)
			_, err := root.ExecuteC()
			gotUsage := err != nil && strings.Contains(err.Error(), "usage: tarlink repository")
			if gotUsage != test.wantUsage {
				t.Fatalf("selection validation usage=%v, want %v: %v", gotUsage, test.wantUsage, err)
			}
			if err == nil {
				t.Fatal("command unexpectedly succeeded without a configured service")
			}
		})
	}
}

type repositoryStubService struct {
	fakeService
	syncReport         app.RepositoryReport
	syncErr            error
	statusReport       app.RepositoryReport
	statusErr          error
	verifyReport       app.RepositoryReport
	verifyErr          error
	gotSyncSelection   artifactrepo.Selection
	gotSyncDryRun      bool
	gotStatusSelection artifactrepo.Selection
}

func (s *repositoryStubService) RepositoryInit(string) error { return nil }
func (s *repositoryStubService) RepositoryVerify(context.Context, string) (app.RepositoryReport, error) {
	return s.verifyReport, s.verifyErr
}
func (s *repositoryStubService) RepositorySync(_ context.Context, _ string, selection artifactrepo.Selection, dryRun bool) (app.RepositoryReport, error) {
	s.gotSyncSelection = selection
	s.gotSyncDryRun = dryRun
	return s.syncReport, s.syncErr
}
func (s *repositoryStubService) RepositoryStatus(_ context.Context, _ string, selection artifactrepo.Selection) (app.RepositoryReport, error) {
	s.gotStatusSelection = selection
	return s.statusReport, s.statusErr
}

func decodeSingleJSONDocument(t *testing.T, data []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("stdout is not a JSON document: %v (%q)", err, data)
	}
	if decoder.More() {
		t.Fatalf("stdout contains more than one JSON document: %q", data)
	}
	return document
}

func TestRepositorySyncFlagsCompose(t *testing.T) {
	service := &repositoryStubService{syncReport: app.RepositoryReport{Revision: "rev", Retention: "all-retained"}}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "sync", "/tmp/repository", "--app", "demo", "--platform", "linux-amd64", "--all-retained", "--dry-run"})
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if service.gotSyncSelection != (artifactrepo.Selection{App: "demo", Platform: "linux-amd64", AllRetained: true}) || !service.gotSyncDryRun {
		t.Fatalf("selection=%+v dry=%v", service.gotSyncSelection, service.gotSyncDryRun)
	}
}

func TestRepositorySyncJSONEmitsSingleDocument(t *testing.T) {
	report := app.RepositoryReport{
		Operation: "sync", Revision: "rev", Path: "/tmp/repository",
		Selection: artifactrepo.Selection{App: "demo", Platform: "linux-amd64", AllRetained: true},
		Retention: "all-retained", Required: 2, Downloaded: 1, Unchanged: 1, Removed: 0, Retained: 1,
		Objects: []artifactrepo.Status{
			{Algorithm: "sha256", Digest: strings.Repeat("a", 64), Size: 3, URLs: []string{"https://example.test/a"}, State: artifactrepo.StateDownloaded},
			{Algorithm: "sha256", Digest: strings.Repeat("b", 64), Size: 5, URLs: []string{"https://example.test/b"}, State: artifactrepo.StateUnchanged},
		},
		RetainedObjects: []artifactrepo.RetainedObject{{Algorithm: "sha256", Digest: strings.Repeat("c", 64), Size: 7, State: artifactrepo.StateRetained}},
	}
	service := &repositoryStubService{syncReport: report}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "sync", "/tmp/repository", "--json"})
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	document := decodeSingleJSONDocument(t, out.Bytes())
	if document["operation"] != "sync" || document["revision"] != "rev" {
		t.Fatalf("document=%v", document)
	}
	selection, ok := document["selection"].(map[string]any)
	if !ok || selection["app"] != "demo" || selection["all_retained"] != true {
		t.Fatalf("selection=%v", document["selection"])
	}
	objects, ok := document["objects"].([]any)
	if !ok || len(objects) != 2 {
		t.Fatalf("objects=%v", document["objects"])
	}
	retained, ok := document["retained_objects"].([]any)
	if !ok || len(retained) != 1 {
		t.Fatalf("retained_objects=%v", document["retained_objects"])
	}
	if document["retained"] != float64(1) || document["removed"] != float64(0) {
		t.Fatalf("document=%v", document)
	}
	for _, absent := range []string{"excess", "preserved", "removals"} {
		if _, ok := document[absent]; ok {
			t.Fatalf("document still contains %q: %v", absent, document)
		}
	}
	if plan, ok := document["plan"]; ok && plan != nil {
		t.Fatalf("non-dry-run document contains plan: %v", document)
	}
}

func TestRepositorySyncJSONOnFailureDescribesPartialWork(t *testing.T) {
	report := app.RepositoryReport{Operation: "sync", Revision: "rev", Retention: "all-retained", Required: 2, Downloaded: 1, Missing: 1}
	service := &repositoryStubService{syncReport: report, syncErr: &app.Error{Code: app.CodeNetwork, Op: "sync repository", Err: errors.New("network download failed")}}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "sync", "/tmp/repository", "--json"})
	if code != exitNetwork {
		t.Fatalf("code=%d want %d stderr=%q", code, exitNetwork, errOut.String())
	}
	document := decodeSingleJSONDocument(t, out.Bytes())
	if document["downloaded"] != float64(1) || document["missing"] != float64(1) {
		t.Fatalf("document=%v", document)
	}
	if document["removed"] != float64(0) {
		t.Fatalf("document=%v", document)
	}
	if errOut.Len() == 0 {
		t.Fatal("error text missing from stderr")
	}
}

func TestRepositoryStatusExitCodes(t *testing.T) {
	for _, test := range []struct {
		name   string
		report app.RepositoryReport
		err    error
		code   int
	}{
		{name: "healthy with retained", report: app.RepositoryReport{Revision: "rev", Retention: "all-retained", Required: 1, Unchanged: 1, Retained: 2}, code: 0},
		{name: "corrupt", report: app.RepositoryReport{Revision: "rev", Retention: "all-retained", Required: 2, Unchanged: 1, Corrupt: 1}, err: &app.Error{Code: app.CodeChecksum, Op: "status repository", Err: errors.New("repository objects failed digest verification")}, code: exitChecksum},
		{name: "corrupt wins over missing", report: app.RepositoryReport{Revision: "rev", Retention: "all-retained", Required: 2, Missing: 1, Corrupt: 1}, err: &app.Error{Code: app.CodeChecksum, Op: "status repository", Err: errors.New("repository objects failed digest verification")}, code: exitChecksum},
		{name: "missing only", report: app.RepositoryReport{Revision: "rev", Retention: "all-retained", Required: 1, Missing: 1}, err: &app.Error{Code: app.CodeNotFound, Op: "status repository", Err: errors.New("repository objects are missing")}, code: exitNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &repositoryStubService{statusReport: test.report, statusErr: test.err}
			var out, errOut bytes.Buffer
			code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "status", "/tmp/repository"})
			if code != test.code {
				t.Fatalf("code=%d want %d stdout=%q stderr=%q", code, test.code, out.String(), errOut.String())
			}
			if !strings.Contains(out.String(), "retention=all-retained") {
				t.Fatalf("human output=%q", out.String())
			}
		})
	}
}

func TestRepositoryStatusHumanReportsRetained(t *testing.T) {
	report := app.RepositoryReport{
		Revision: "rev", Retention: "all-retained", Required: 1, Unchanged: 1, Retained: 2,
		RetainedObjects: []artifactrepo.RetainedObject{
			{Algorithm: "sha256", Digest: strings.Repeat("c", 64), State: artifactrepo.StateRetained},
			{Algorithm: "sha256", Digest: strings.Repeat("d", 64), State: artifactrepo.StateCorrupt},
		},
		Unsupported: []string{"legacy"},
	}
	service := &repositoryStubService{statusReport: report}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "status", "/tmp/repository"})
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	output := out.String()
	for _, want := range []string{"scope=all", "platform=all", "retained=2", "unsupported=legacy"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in %q", want, output)
		}
	}
}

func TestRepositorySyncHumanReportsRetained(t *testing.T) {
	report := app.RepositoryReport{
		Operation: "sync", Revision: "rev", Retention: "all-retained",
		Required: 2, Downloaded: 1, Unchanged: 1, Removed: 0, Retained: 3,
	}
	service := &repositoryStubService{syncReport: report}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "sync", "/tmp/repository"})
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	output := out.String()
	for _, want := range []string{"scope=all", "platform=all", "retention=all-retained:", "required=2 downloaded=1 repaired=0 unchanged=1 removed=0 retained=3"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in %q", want, output)
		}
	}
}

func TestRepositoryVerifyExitCodes(t *testing.T) {
	corrupt := app.RepositoryReport{Operation: "verify", Path: "/tmp/repository", Retention: "all-retained", Required: 2, Unchanged: 1, Corrupt: 1}
	service := &repositoryStubService{
		verifyReport: corrupt,
		verifyErr:    &app.Error{Code: app.CodeChecksum, Op: "verify repository", Err: errors.New("repository objects failed digest verification")},
	}
	var out, errOut bytes.Buffer
	if code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "verify", "/tmp/repository", "--json"}); code != exitChecksum {
		t.Fatalf("corrupt code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	decodeSingleJSONDocument(t, out.Bytes())
	absent := &repositoryStubService{verifyErr: &app.Error{Code: app.CodeNotFound, Op: "verify repository", Err: errors.New("no such file or directory")}}
	out.Reset()
	errOut.Reset()
	if code := (Runner{Service: absent, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"repository", "verify", "/tmp/missing"}); code != exitNotFound {
		t.Fatalf("absent code=%d", code)
	}
}

func TestRegistryInspectRepositoryJSONSelectors(t *testing.T) {
	var out bytes.Buffer
	service := &researchService{result: app.ResearchResult{Repository: "owner/repo", Release: research.Release{ID: 10, Tag: "v1"}, Asset: research.Asset{ID: 20, Name: "linux.zip", Digest: "sha256:abc"}, Provenance: research.Provenance{Verdict: research.Acceptable, Algorithm: "sha256", Digest: "sha256:abc", Message: "ok"}}}
	code := (Runner{Registry: RegistryTools{Research: service}, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "inspect", "owner/repo", "--release", "v1", "--asset", "linux.zip", "--refresh", "--json"})
	if code != 0 {
		t.Fatalf("code=%d output=%q", code, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte(`"release"`)) || service.options.Release != "v1" || !service.options.Refresh {
		t.Fatalf("output=%q options=%+v", out.String(), service.options)
	}
}

func TestRegistryResearchJSONErrorIsJSONOnly(t *testing.T) {
	var out bytes.Buffer
	service := &researchService{err: &app.ResearchFailure{ReasonCode: "ASSET_NOT_FOUND", Err: errors.New("asset not found")}}
	code := (Runner{Registry: RegistryTools{Research: service}, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "inspect", "owner/repo", "--json"})
	if code == 0 || !bytes.Contains(out.Bytes(), []byte(`"reason_code":"ASSET_NOT_FOUND"`)) || !bytes.Contains(out.Bytes(), []byte(`"error"`)) {
		t.Fatalf("code=%d output=%q", code, out.String())
	}
}

func TestRegistryResearchProviderFailureIsStructuredErrorResult(t *testing.T) {
	var out bytes.Buffer
	service := &researchService{
		result: app.ResearchResult{
			Repository: "owner/repo",
			Provenance: research.Provenance{Verdict: research.Error, ReasonCode: "RATE_LIMITED", Message: "GitHub API rate limit exceeded"},
			Status:     "ERROR",
			Error:      &app.ResearchError{Kind: research.APIErrorRateLimited, HTTPStatus: 429, ReasonCode: "RATE_LIMITED", Message: "GitHub API rate limit exceeded"},
		},
		err: &app.ResearchFailure{ReasonCode: "RATE_LIMITED", Kind: research.APIErrorRateLimited, HTTPStatus: 429, Err: errors.New("GitHub API rate limit exceeded")},
	}
	code := (Runner{Registry: RegistryTools{Research: service}, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "inspect", "owner/repo", "--json"})
	if code == 0 {
		t.Fatal("provider failure returned success")
	}
	var got app.ResearchResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v (%s)", err, out.String())
	}
	if got.Provenance.Verdict != research.Error || got.Status != "ERROR" || got.Error == nil || got.Error.Kind != research.APIErrorRateLimited {
		t.Fatalf("unexpected structured failure: %+v", got)
	}
}

func TestRegistryResearchJSONHasStableResultShape(t *testing.T) {
	for _, verdict := range []research.Verdict{research.Acceptable, research.Rejected, research.Error} {
		var out bytes.Buffer
		service := &researchService{result: app.ResearchResult{
			Repository: "owner/repo", Release: research.Release{ID: 10, Tag: "v1"},
			Asset:      research.Asset{ID: 20, Name: "linux.zip", Size: 42},
			Provenance: research.Provenance{Verdict: verdict, ReasonCode: "TEST", Message: "fixture"},
			Status:     map[research.Verdict]string{research.Acceptable: "READY_FOR_REVIEW", research.Rejected: "BLOCKED", research.Error: "ERROR"}[verdict],
		}}
		if code := (Runner{Registry: RegistryTools{Research: service}, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "inspect", "owner/repo", "--json"}); code != 0 {
			t.Fatalf("verdict %s code=%d", verdict, code)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("verdict %s invalid JSON: %v", verdict, err)
		}
		for _, field := range []string{"repository", "release", "asset", "provenance", "status"} {
			if _, ok := got[field]; !ok {
				t.Fatalf("verdict %s missing %q: %s", verdict, field, out.String())
			}
		}
	}
}

func TestRegistryInspectHumanOutputIncludesArchiveFacts(t *testing.T) {
	var out bytes.Buffer
	service := &researchService{result: app.ResearchResult{
		Repository: "owner/repo", Release: research.Release{ID: 10, Tag: "v1"}, Asset: research.Asset{ID: 20, Name: "linux.tar.gz"},
		Provenance: research.Provenance{Verdict: research.Acceptable, Algorithm: "sha256", Digest: "abc", Message: "ok"}, Status: "READY_FOR_REVIEW",
		Inspection: &research.Inspection{ArtifactType: "tar.gz", Executables: []string{"app"}, Nested: []string{"data.zip"}},
	}}
	if code := (Runner{Registry: RegistryTools{Research: service}, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "inspect", "owner/repo"}); code != 0 {
		t.Fatalf("inspect code=%d output=%q", code, out.String())
	}
	for _, field := range []string{"Executables: app", "Nested archives: data.zip"} {
		if !bytes.Contains(out.Bytes(), []byte(field)) {
			t.Fatalf("missing %q in output %q", field, out.String())
		}
	}
}

func (f *freshnessService) Freshness(context.Context, string) (freshness.Report, error) {
	return f.report, nil
}

func TestRegistryFreshnessIsReadOnlyAndSupportsJSON(t *testing.T) {
	var out bytes.Buffer
	service := &freshnessService{report: freshness.Report{Candidates: []freshness.Candidate{{App: "pcsx2", Repository: "PCSX2/pcsx2", Channel: "nightly", Version: "2.7.519"}}}}
	if code := (Runner{Service: service, Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"registry", "freshness", "pcsx2", "--json"}); code != 0 {
		t.Fatalf("freshness code=%d output=%q", code, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte(`"version":"2.7.519"`)) {
		t.Fatalf("freshness JSON=%q", out.String())
	}
}

func TestDoctorExitStatusDistinguishesWarningsAndErrors(t *testing.T) {
	warning := &fakeService{doctorReport: app.DoctorReport{Warnings: 1}}
	if code := (Runner{Service: warning, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), []string{"doctor"}); code != 0 {
		t.Fatalf("warning-only doctor code=%d", code)
	}
	errorReport := &fakeService{doctorReport: app.DoctorReport{Errors: 1}}
	if code := (Runner{Service: errorReport, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), []string{"doctor"}); code == 0 {
		t.Fatal("doctor integrity error returned success")
	}
}

func TestNoArgumentsLaunchesTUI(t *testing.T) {
	var out, errOut bytes.Buffer
	launched := false
	runner := Runner{Stdout: &out, Stderr: &errOut, LaunchTUI: func(_ context.Context, _ app.Service, stdout, stderr io.Writer) error {
		launched = true
		if stdout != &out || stderr != &errOut {
			t.Fatalf("TUI writers = (%T, %T), want original writers", stdout, stderr)
		}
		return nil
	}}
	if code := runner.Run(context.Background(), nil); code != 0 || !launched {
		t.Fatalf("code=%d launched=%t output=%q", code, launched, out.String())
	}
}

func TestTUICommandIsRejected(t *testing.T) {
	runner := Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}
	if code := runner.Run(context.Background(), []string{"tui"}); code != exitInvalidArguments {
		t.Fatalf("tui command code=%d", code)
	}
}

func TestHelpDoesNotAdvertiseTUICommand(t *testing.T) {
	var out bytes.Buffer
	if code := (Runner{Stdout: &out, Stderr: io.Discard}).Run(context.Background(), []string{"help"}); code != 0 || bytes.Contains(out.Bytes(), []byte("tarlink tui")) {
		t.Fatalf("code=%d help=%q", code, out.String())
	}
}

func TestJSONOutputContainsJSONOnly(t *testing.T) {
	var out, errOut bytes.Buffer
	service := &fakeService{applications: []app.Application{{ID: "blender", Name: "Blender", RegistryVersion: "5.2.0"}}}
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"list", "--available", "--json"})
	if code != 0 || out.String() != "[{\"id\":\"blender\",\"name\":\"Blender\",\"summary\":\"\",\"homepage\":\"\",\"categories\":null,\"registry_version\":\"5.2.0\",\"registry_fingerprint\":\"\",\"pinned\":false,\"update_available\":false}]\n" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestInstalledContractIsNarrowAndDeterministic(t *testing.T) {
	service := &fakeService{applications: []app.Application{
		{ID: "zeta", InstalledVersion: "2", RegistryFingerprint: "private"},
		{ID: "available-only", RegistryVersion: "9"},
		{ID: "alpha", InstalledVersion: "1", InstalledChannel: "stable"},
	}}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"installed", "--json"})
	want := "{\"version\":1,\"applications\":[{\"id\":\"alpha\",\"version\":\"1\"},{\"id\":\"zeta\",\"version\":\"2\"}]}\n"
	if code != 0 || out.String() != want || errOut.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if code := (Runner{Service: service, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), []string{"installed"}); code != exitInvalidArguments {
		t.Fatalf("installed without --json code=%d", code)
	}
}

func TestCompletionGenerationIsStaticAndRuntimeFree(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		var out, errOut bytes.Buffer
		code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"completion", shell})
		if code != 0 || out.Len() == 0 || errOut.Len() != 0 {
			t.Fatalf("shell=%s code=%d stdout=%q stderr=%q", shell, code, out.String(), errOut.String())
		}
	}
}

func TestGameDataRequirementIsPresented(t *testing.T) {
	var out bytes.Buffer
	service := &fakeService{applications: []app.Application{{ID: "banjo-recompiled", Name: "Banjo", Requirements: []string{"original-game-data"}}}}
	runner := Runner{Service: service, Stdout: &out, Stderr: io.Discard}
	if code := runner.Run(context.Background(), []string{"list", "--available"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("[GAME DATA]")) {
		t.Fatalf("list output = %q", out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"info", "banjo-recompiled"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("Requires:     Original game data")) {
		t.Fatalf("info output = %q", out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"info", "banjo-recompiled", "--json"}); code != 0 || !bytes.Contains(out.Bytes(), []byte(`"requirements":["original-game-data"]`)) {
		t.Fatalf("json output = %q", out.String())
	}
}

func TestVersionNoticeIsNotEmittedDuringCommands(t *testing.T) {
	var out, errOut bytes.Buffer
	service := &fakeService{applications: []app.Application{{ID: "blender"}}, tarlinkVersion: app.TarLinkVersion{Current: "0.4.2", Latest: "0.5.0", UpgradeAvailable: true}}
	if code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"list", "--json"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("[")) || errOut.Len() != 0 {
		t.Fatalf("JSON output was contaminated: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	errOut.Reset()
	if code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"list"}); code != 0 || errOut.Len() != 0 {
		t.Fatalf("unexpected version notice: code=%d stderr=%q", code, errOut.String())
	}
}

func TestUpdateCommandDelegatesAndReportsCurrent(t *testing.T) {
	var out bytes.Buffer
	service := &fakeService{upgradeValue: app.TarLinkVersion{Current: "0.5.0", Latest: "0.5.0"}}
	if code := (Runner{Service: service, Stdout: &out, Stderr: &bytes.Buffer{}}).Run(context.Background(), []string{"self", "update"}); code != 0 || out.String() != "TarLink 0.5.0 is already up to date.\n" {
		t.Fatalf("update output: code=%d output=%q", code, out.String())
	}
}

func TestInvalidArgumentsHaveStableExit(t *testing.T) {
	var errOut bytes.Buffer
	code := (Runner{Service: &fakeService{}, Stdout: &bytes.Buffer{}, Stderr: &errOut}).Run(context.Background(), []string{"info"})
	if code != exitInvalidArguments || errOut.Len() == 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	for _, arguments := range [][]string{{"--unknown"}, {"list", "--unknown"}, {"registry", "--unknown"}, {"completion", "unknown"}} {
		if code := (Runner{Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), arguments); code != exitInvalidArguments {
			t.Fatalf("arguments=%v code=%d", arguments, code)
		}
	}
}

func TestMalformedDispatchDoesNotPanic(t *testing.T) {
	for _, arguments := range [][]string{{"registry"}, {"registry", "freshness"}, {"install"}, {"list", "--available", "--updates"}} {
		code := (Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), arguments)
		if code != exitInvalidArguments && arguments[0] != "registry" {
			t.Fatalf("args=%v code=%d", arguments, code)
		}
	}
}

func TestListFiltersAreExclusiveAndDeterministic(t *testing.T) {
	service := &fakeService{applications: []app.Application{
		{ID: "zeta", InstalledVersion: "1", UpdateAvailable: true},
		{ID: "alpha"},
		{ID: "beta", InstalledVersion: "2"},
	}}
	var out bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: io.Discard}
	if code := runner.Run(context.Background(), []string{"list", "--updates"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("zeta")) || bytes.Contains(out.Bytes(), []byte("beta")) {
		t.Fatalf("updates code=%d output=%q", code, out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"list"}); code != 0 || !bytes.HasPrefix(out.Bytes(), []byte("beta")) {
		t.Fatalf("installed code=%d output=%q", code, out.String())
	}
	if code := runner.Run(context.Background(), []string{"list", "--available", "--updates"}); code != exitInvalidArguments {
		t.Fatalf("exclusive filters code=%d", code)
	}
}

func TestRefreshAndScopedHelp(t *testing.T) {
	service := &fakeService{}
	var out bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: io.Discard}
	if code := runner.Run(context.Background(), []string{"refresh"}); code != 0 || !service.synced || out.String() != "Application catalog refreshed. Checked at 2026-08-27T12:34:56Z.\n" {
		t.Fatalf("refresh code=%d synced=%t", code, service.synced)
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"registry"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("registry validate")) {
		t.Fatalf("registry help code=%d output=%q", code, out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"help", "list"}); code != 0 || !bytes.Contains(out.Bytes(), []byte("--updates")) {
		t.Fatalf("list help code=%d output=%q", code, out.String())
	}
}

func TestLegacyCommandsAreRejected(t *testing.T) {
	for _, command := range [][]string{{"upgrade"}, {"registry", "sync"}} {
		if code := (Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), command); code != exitInvalidArguments {
			t.Fatalf("legacy command %v code=%d", command, code)
		}
	}
}

func TestUninstallCommands(t *testing.T) {
	service := &fakeService{}
	var out, errOut bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: &errOut}
	if code := runner.Run(context.Background(), []string{"uninstall", "demo"}); code != 0 {
		t.Fatalf("uninstall code=%d stderr=%q", code, errOut.String())
	}
	if len(service.uninstalled) != 1 || service.uninstalled[0] != "demo" || out.String() != "Uninstalled demo\n" {
		t.Fatalf("uninstall calls=%v output=%q", service.uninstalled, out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"uninstall", "--all"}); code != 0 {
		t.Fatalf("uninstall all code=%d stderr=%q", code, errOut.String())
	}
	if !service.uninstalledAll || out.String() != "Uninstalled all applications\n" {
		t.Fatalf("uninstall all called=%t output=%q", service.uninstalledAll, out.String())
	}
}

func TestBatchInstallAndUninstallReportOrderedOutcomes(t *testing.T) {
	service := &batchFakeService{installBatch: app.BatchResult{Outcomes: []app.BatchOutcome{
		{AppID: "alpha", Status: "completed", Result: &app.Result{AppID: "alpha", Version: "1"}},
		{AppID: "beta", Status: "skipped", Reason: "already installed"},
	}}, uninstallBatch: app.BatchResult{Outcomes: []app.BatchOutcome{
		{AppID: "beta", Status: "skipped", Reason: "not installed"},
		{AppID: "alpha", Status: "completed", Result: &app.Result{AppID: "alpha", Version: "1"}},
	}}}
	var out, errOut bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: &errOut}
	if code := runner.Run(context.Background(), []string{"install", "alpha", "beta", "--force-path"}); code != 0 {
		t.Fatalf("install code=%d stderr=%q", code, errOut.String())
	}
	if got, want := strings.Join(service.installIDs, ","), "alpha,beta"; got != want || !service.forcePath || out.String() != "Installed alpha 1\nSkipped beta (already installed)\n" {
		t.Fatalf("install IDs=%q force=%t output=%q", got, service.forcePath, out.String())
	}
	out.Reset()
	if code := runner.Run(context.Background(), []string{"uninstall", "beta", "alpha"}); code != 0 {
		t.Fatalf("uninstall code=%d stderr=%q", code, errOut.String())
	}
	if got, want := strings.Join(service.uninstallIDs, ","), "beta,alpha"; got != want || out.String() != "Skipped beta (not installed)\nUninstalled alpha 1\n" {
		t.Fatalf("uninstall IDs=%q output=%q", got, out.String())
	}
}

func TestInstallCommandRejectsMixedLockAndApplications(t *testing.T) {
	for _, arguments := range [][]string{{"install"}, {"install", "-f", "tarlink.lock", "alpha"}, {"install", "--force-path"}} {
		if code := (Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), arguments); code != exitInvalidArguments {
			t.Fatalf("arguments=%v code=%d", arguments, code)
		}
	}
}

func TestLegacyRemoveCommandIsRejected(t *testing.T) {
	runner := Runner{Service: &fakeService{}, Stdout: io.Discard, Stderr: io.Discard}
	if code := runner.Run(context.Background(), []string{"remove", "demo"}); code != exitInvalidArguments {
		t.Fatalf("legacy remove command code=%d", code)
	}
}

func TestInstallPathConflictsRequireAcknowledgement(t *testing.T) {
	service := &fakeService{applications: []app.Application{{ID: "blender"}}}
	var out, errOut bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: &errOut}

	// A shadowing conflict refuses install unless acknowledged.
	service.pathConflicts = []app.PathConflict{{Type: "shadowed", Executable: "blender", Directory: "/usr/bin", Candidate: "/usr/bin/blender"}}
	if code := runner.Run(context.Background(), []string{"install", "blender"}); code != exitConflict || !bytes.Contains(errOut.Bytes(), []byte("--force-path")) {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	// Acknowledging proceeds with install.
	errOut.Reset()
	if code := runner.Run(context.Background(), []string{"install", "blender", "--force-path"}); code != 0 || out.String() != "Installed blender 5.2.0\n" {
		t.Fatalf("acknowledged install code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	// Without conflicts, install proceeds without the flag.
	service.pathConflicts = nil
	out.Reset()
	errOut.Reset()
	if code := runner.Run(context.Background(), []string{"install", "blender"}); code != 0 {
		t.Fatalf("clean install code=%d stderr=%q", code, errOut.String())
	}
}

func TestInstallSelectorPreflightUsesApplicationID(t *testing.T) {
	service := &fakeService{}
	var out, errOut bytes.Buffer
	runner := Runner{Service: service, Stdout: &out, Stderr: &errOut}
	if code := runner.Run(context.Background(), []string{"install", "blender@nightly", "--force-path"}); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if service.pathChecked != "blender" {
		t.Fatalf("PATH preflight checked %q", service.pathChecked)
	}
	if len(service.installed) != 1 || service.installed[0] != "blender@nightly" {
		t.Fatalf("install selectors=%v", service.installed)
	}
}

type registryValidationService struct {
	root string
	err  error
}

func (f *registryValidationService) ValidateRegistry(_ context.Context, root string) error {
	f.root = root
	return f.err
}

func TestRegistryValidateCommand(t *testing.T) {
	service := &registryValidationService{}
	var out, errOut bytes.Buffer
	code := (Runner{Registry: RegistryTools{Validation: service}, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "validate", "/registry"})
	if code != 0 || service.root != "/registry" || out.String() != "Registry is valid\n" {
		t.Fatalf("code=%d root=%q stdout=%q stderr=%q", code, service.root, out.String(), errOut.String())
	}
}

func TestRegistryValidateCommandFailurePath(t *testing.T) {
	service := &registryValidationService{err: errors.New("registry validation failed")}
	var out, errOut bytes.Buffer
	code := (Runner{Registry: RegistryTools{Validation: service}, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "validate", "/registry"})
	if code == 0 || !strings.Contains(errOut.String(), "registry validation failed") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryValidationCapabilityUnavailable(t *testing.T) {
	var out, errOut bytes.Buffer
	code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "validate", "/registry"})
	if code == 0 || !strings.Contains(errOut.String(), "registry validation is unavailable") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryMaintainerHelpNeedsNoRuntime(t *testing.T) {
	for _, args := range [][]string{{"registry", "validate", "--help"}, {"registry", "icons", "--help"}} {
		var out, errOut bytes.Buffer
		code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), args)
		if code != 0 || !bytes.Contains(out.Bytes(), []byte("usage: tarlink registry")) {
			t.Fatalf("args=%v code=%d output=%q stderr=%q", args, code, out.String(), errOut.String())
		}
	}
}

func TestRegistryCheckHelpAndCommandHelp(t *testing.T) {
	for _, args := range [][]string{{"registry", "--help"}, {"registry", "check", "--help"}} {
		var out bytes.Buffer
		code := (Runner{Stdout: &out, Stderr: io.Discard}).Run(context.Background(), args)
		if code != 0 || !bytes.Contains(out.Bytes(), []byte("registry check")) {
			t.Fatalf("args=%v code=%d output=%q", args, code, out.String())
		}
	}
}

func TestRegistryCheckCommandPassesScopeAndPrintsMaterializationCount(t *testing.T) {
	service := &registryCheckService{result: app.RegistryCheckResult{Materialized: 3}}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "check", "/registry", "--old-root", "/previous"})
	if code != 0 || service.options.Root != "/registry" || service.options.OldRoot != "/previous" || service.options.App != "" || service.options.AllArtifacts || len(service.options.Releases) != 0 || out.String() != "Registry is valid; materialized 3 artifact(s)\n" {
		t.Fatalf("code=%d options=%+v stdout=%q stderr=%q", code, service.options, out.String(), errOut.String())
	}
}

func TestRegistryCheckCommandRejectsAmbiguousScope(t *testing.T) {
	service := &registryCheckService{}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "check", "/registry", "--app", "fixture", "--all-artifacts"})
	if code == 0 || !bytes.Contains(errOut.Bytes(), []byte("usage: tarlink registry check")) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryCheckCommandRequiresAppForRelease(t *testing.T) {
	service := &registryCheckService{}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "check", "/registry", "--release", "1.0"})
	if code == 0 || !bytes.Contains(errOut.Bytes(), []byte("usage: tarlink registry check")) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryCheckCommandForwardsReleases(t *testing.T) {
	service := &registryCheckService{result: app.RegistryCheckResult{Materialized: 2}}
	var out, errOut bytes.Buffer
	code := (Runner{Service: service, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "check", "/registry", "--app", "fixture", "--release", "1.0", "--release", "1.1"})
	if code != 0 || service.options.App != "fixture" || len(service.options.Releases) != 2 || service.options.Releases[0] != "1.0" || service.options.Releases[1] != "1.1" {
		t.Fatalf("code=%d options=%+v stdout=%q stderr=%q", code, service.options, out.String(), errOut.String())
	}
}

type blockerService struct {
	results []research.BlockerSummary
}

type candidateService struct {
	ledger research.CandidateLedger
	called bool
}

type discoveryService struct {
	report  research.DiscoveryReport
	calls   int
	options research.DiscoveryOptions
	err     error
}

func (d *discoveryService) DiscoverCandidates(_ context.Context, options research.DiscoveryOptions) (research.DiscoveryReport, error) {
	d.calls++
	d.options = options
	return d.report, d.err
}

func (f *candidateService) CandidateLedger() (research.CandidateLedger, error) { return f.ledger, nil }
func (f *candidateService) CandidateChanges(context.Context) (research.CandidateChanges, error) {
	f.called = true
	return research.CandidateChanges{}, nil
}

func TestRegistryCandidatesMarkdownIsLocalAndExclusive(t *testing.T) {
	service := &candidateService{ledger: research.CandidateLedger{Candidates: []research.Candidate{{
		ID: "demo", Upstream: "Owner/Repo", Status: "ready", LastChecked: research.ReleaseIdentity{ReleaseTag: "v1", ReleaseID: 1},
	}}}}
	var out, errOut bytes.Buffer
	runner := Runner{Registry: RegistryTools{Candidates: service}, Stdout: &out, Stderr: &errOut}
	if code := runner.Run(context.Background(), []string{"registry", "candidates", "--markdown"}); code != 0 {
		t.Fatalf("markdown code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "# TarLink Registry Candidates") || service.called {
		t.Fatalf("output=%q changes-called=%v", out.String(), service.called)
	}
	for _, args := range [][]string{{"--markdown", "--json"}, {"--markdown", "--changed"}} {
		out.Reset()
		errOut.Reset()
		if code := runner.Run(context.Background(), append([]string{"registry", "candidates"}, args...)); code == 0 || !strings.Contains(errOut.String(), "mutually exclusive") {
			t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, out.String(), errOut.String())
		}
	}
}

func TestRegistryCandidatesDiscoverFlagsAndPairOutput(t *testing.T) {
	service := &discoveryService{report: research.DiscoveryReport{SchemaVersion: 1, Catalog: research.DiscoveryCatalog{Adapter: "quiver", Source: "local", Revision: ""}, Registry: research.DiscoveryRegistry{Source: "/registry"}, Entries: []research.DiscoveryEntry{}}}
	var out, errOut bytes.Buffer
	runner := Runner{Registry: RegistryTools{Discovery: service}, Stdout: &out, Stderr: &errOut}
	base := []string{"registry", "candidates", "discover", "--catalog", "quiver:/catalog", "--registry", "/registry"}
	if code := runner.Run(context.Background(), append(base, "--json", "--markdown")); code == 0 || !strings.Contains(errOut.String(), "mutually exclusive") || service.calls != 0 {
		t.Fatalf("mutual exclusion code=%d stderr=%q calls=%d", code, errOut.String(), service.calls)
	}
	out.Reset()
	errOut.Reset()
	dir := t.TempDir()
	if code := runner.Run(context.Background(), append(base, "--output-dir", dir)); code != 0 || service.calls != 1 {
		t.Fatalf("pair code=%d stderr=%q calls=%d", code, errOut.String(), service.calls)
	}
	for _, name := range []string{"discovery.json", "discovery.md"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
}

func (f *blockerService) Blockers(string) ([]research.BlockerSummary, error) {
	return f.results, nil
}
func (f *blockerService) CapabilityPreflight(string) ([]research.CapabilityResult, error) {
	return nil, errors.New("unused")
}

func TestRegistryBlockersRunsWithoutOperationalService(t *testing.T) {
	service := &blockerService{results: []research.BlockerSummary{{Blocker: "UNSUPPORTED_ARTIFACT", Count: 3}}}
	var out, errOut bytes.Buffer
	code := (Runner{Registry: RegistryTools{Blockers: service}, Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "blockers"})
	want := fmt.Sprintf("%-32s %d\n", "UNSUPPORTED_ARTIFACT", 3)
	if code != 0 || out.String() != want {
		t.Fatalf("code=%d stdout=%q want=%q stderr=%q", code, out.String(), want, errOut.String())
	}
}

func TestRegistryCheckRequiresOperationalService(t *testing.T) {
	var out, errOut bytes.Buffer
	code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "check", "/registry"})
	if code == 0 || !strings.Contains(errOut.String(), "TarLink core is unavailable") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryFreshnessRequiresOperationalService(t *testing.T) {
	var out, errOut bytes.Buffer
	code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{"registry", "freshness", "pcsx2"})
	if code == 0 || !strings.Contains(errOut.String(), "TarLink core is unavailable") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestRegistryMaintainerCommandClassifier(t *testing.T) {
	for _, subcommand := range []string{"validate", "inspect", "add", "candidates", "blockers", "icons"} {
		if !RegistryMaintainerCommand([]string{"registry", subcommand, "argument"}) {
			t.Fatalf("registry %s should be a maintainer command", subcommand)
		}
	}
	for _, arguments := range [][]string{
		{"registry", "check", "/registry"},
		{"registry", "freshness", "pcsx2"},
		{"registry"},
		{"install", "blender"},
		{"list"},
		{"version"},
	} {
		if RegistryMaintainerCommand(arguments) {
			t.Fatalf("args %v must not be a maintainer command", arguments)
		}
	}
}

func TestMetaCommandsRunWithoutRuntime(t *testing.T) {
	for _, argument := range []string{"version", "-v", "--version", "help", "--help", "-h"} {
		var out, errOut bytes.Buffer
		code := (Runner{Stdout: &out, Stderr: &errOut}).Run(context.Background(), []string{argument})
		if code != 0 || errOut.Len() != 0 {
			t.Fatalf("argument=%q code=%d stdout=%q stderr=%q", argument, code, out.String(), errOut.String())
		}
		if argument == "version" || argument == "-v" || argument == "--version" {
			if out.String() != "tarlink "+version.Current+"\n" {
				t.Fatalf("argument=%q output=%q", argument, out.String())
			}
		}
	}
}

func TestMetaCommandClassifier(t *testing.T) {
	for _, arguments := range [][]string{{"version"}, {"-v"}, {"--version"}, {"help"}, {"--help"}, {"-h"}} {
		if !MetaCommand(arguments) {
			t.Fatalf("arguments %v should be meta command", arguments)
		}
	}
	for _, arguments := range [][]string{{}, {"version", "--json"}, {"versions"}, {"registry", "version"}} {
		if MetaCommand(arguments) {
			t.Fatalf("arguments %v should not be meta command", arguments)
		}
	}
}

func TestOldSelfUpdateCommandIsRemoved(t *testing.T) {
	if code := (Runner{Stdout: io.Discard, Stderr: io.Discard}).Run(context.Background(), []string{"self-update"}); code != exitInvalidArguments {
		t.Fatalf("removed command exit=%d", code)
	}
}

func TestEmptyListSuggestsCatalogOnlyInText(t *testing.T) {
	var out bytes.Buffer
	runner := Runner{Service: &fakeService{}, Stdout: &out}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"list"}, "No installed applications. Browse the catalog with `tarlink list --available`.\n"},
		{[]string{"list", "--json"}, "[]\n"},
	} {
		out.Reset()
		if code := runner.Run(t.Context(), tc.args); code != 0 || out.String() != tc.want {
			t.Fatalf("%v returned %d, %q", tc.args, code, out.String())
		}
	}
}
