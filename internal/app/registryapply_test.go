package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/registry"
	"github.com/drobilica/tarlink/internal/research"
	"go.yaml.in/yaml/v3"
)

func registryApplyFixture(t *testing.T) (string, *Maintainer, *[]research.Release, *int) {
	t.Helper()
	root := t.TempDir()
	data := strings.ReplaceAll(onboardingValidManifest, "foo", "godot")
	data = strings.ReplaceAll(data, "archive: zip", "archive: appimage")
	data = strings.ReplaceAll(data, "path: godot", "path: appimage")
	writeOnboardingManifest(t, filepath.Join(root, "apps", "godot", "manifest.yaml"), data)
	payload := appImageELF(0x3e)
	sum := sha256.Sum256(payload)
	releases := []research.Release{{ID: 10, Tag: "v2.0", PublishedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Assets: []research.Asset{{ID: 20, Name: "godot-linux-amd64.AppImage", URL: "https://github.com/godotengine/godot-builds/releases/download/v2.0/godot-linux-amd64.AppImage", Size: int64(len(payload)), Digest: "sha256:" + hex.EncodeToString(sum[:]), State: "uploaded"}}}, {ID: 11, Tag: "v1.0", PublishedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}}
	downloads := 0
	client := &download.Client{HTTP: &http.Client{Transport: maintainerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" && r.URL.Path == "/repos/godotengine/godot-builds/releases" {
			data, err := json.Marshal(releases)
			if err != nil {
				t.Fatal(err)
			}
			return maintainerResponse(http.StatusOK, string(data)), nil
		}
		if r.URL.Host == "github.com" && strings.HasPrefix(r.URL.Path, "/godotengine/godot-builds/releases/download/") {
			downloads++
			return maintainerResponse(http.StatusOK, string(payload)), nil
		}
		t.Fatalf("unexpected URL %s", r.URL)
		return nil, nil
	})}}
	return root, &Maintainer{client: client}, &releases, &downloads
}

func TestRegistryApplyPreviewPublicationAndRepeat(t *testing.T) {
	root, m, _, downloads := registryApplyFixture(t)
	before := registryEditSnapshot(t, root)
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, DryRun: true})
	if err != nil || len(report.Results) != 1 || report.Results[0].Status != "would-update" || *downloads != 1 {
		t.Fatalf("report=%+v downloads=%d err=%v", report, *downloads, err)
	}
	if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatal("dry run changed checkout")
	}
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "updated" || !report.Results[0].Edit.Written {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	catalog, err := registry.ValidateTree(root)
	if err != nil {
		t.Fatal(err)
	}
	item := catalog.Variants["godot"][manifest.Platform{OS: "linux", Arch: "amd64"}]
	if item.Release.Version != "2.0" || len(item.ReleaseHistory.Releases) != 2 {
		t.Fatalf("history=%+v", item.ReleaseHistory)
	}
	before = registryEditSnapshot(t, root)
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "no-change" || *downloads != 2 {
		t.Fatalf("repeat report=%+v downloads=%d err=%v", report, *downloads, err)
	}
	if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatal("repeat changed checkout")
	}
}

func TestRegistryApplyFailurePreservesManifest(t *testing.T) {
	for _, kind := range []string{"ambiguous", "wrong-repository", "digest-mismatch", "malformed-digest", "unsupported-arch", "download-failure"} {
		t.Run(kind, func(t *testing.T) {
			root, m, releases, _ := registryApplyFixture(t)
			asset := &(*releases)[0].Assets[0]
			switch kind {
			case "ambiguous":
				copy := *asset
				copy.ID++
				copy.Name = "godot-other-linux-amd64.AppImage"
				copy.URL = strings.Replace(copy.URL, "godot-linux-amd64.AppImage", copy.Name, 1)
				(*releases)[0].Assets = append((*releases)[0].Assets, copy)
			case "wrong-repository":
				asset.URL = strings.Replace(asset.URL, "godotengine/godot-builds", "evil/project", 1)
			case "digest-mismatch":
				asset.Digest = "sha256:" + strings.Repeat("0", 64)
			case "malformed-digest":
				asset.Digest = "sha256:bad"
			case "unsupported-arch":
				asset.Name = "godot-linux-arm64.AppImage"
			case "download-failure":
				asset.Size++
			}
			before := registryEditSnapshot(t, root)
			report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
			if err == nil || report.Results[0].Status != "error" {
				t.Fatalf("report=%+v err=%v", report, err)
			}
			if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
				t.Fatal("failed apply changed checkout")
			}
		})
	}
}

func TestRegistryApplyNeverBackfillsOrDowngrades(t *testing.T) {
	for _, tag := range []string{"v1.2.3", "v0.9"} {
		root, m, releases, downloads := registryApplyFixture(t)
		(*releases)[0].Tag = tag
		before := registryEditSnapshot(t, root)
		report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
		if err != nil || report.Results[0].Status != "no-change" || *downloads != 0 {
			t.Fatalf("tag=%s report=%+v err=%v", tag, report, err)
		}
		if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
			t.Fatal("historical releases changed checkout")
		}
	}
}

func TestRegistryEditUpdateRejectsStaleExpectedBytes(t *testing.T) {
	root := registryEditFixture(t)
	before := registryEditSnapshot(t, root)
	_, err := (&Maintainer{}).EditRegistry(context.Background(), RegistryEditOptions{Root: root, ID: "foo", Update: []byte(onboardingValidManifest), Expected: []byte("stale")})
	if err == nil || !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatalf("stale write err=%v", err)
	}
}

func TestRegistryApplyRequiresEveryPlatformBeforePublishing(t *testing.T) {
	root, m, _, _ := registryApplyFixture(t)
	path := filepath.Join(root, "apps", "godot", "manifest.yaml")
	data, err := readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err := manifest.ParseBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	document.Release.Releases[0].Artifacts["linux-arm64"] = document.Release.Releases[0].Artifacts["linux-amd64"]
	data, err = yaml.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	writeOnboardingManifest(t, path, string(data))
	before := registryEditSnapshot(t, root)
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err == nil || report.Results[0].Status != "error" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatal("incomplete platform set published")
	}
}

func TestRegistryApplyPreservesChannelsAndHistory(t *testing.T) {
	root, m, releases, _ := registryApplyFixture(t)
	path := filepath.Join(root, "apps", "godot", "manifest.yaml")
	data, err := readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err := manifest.ParseBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	document.Release.Current = ""
	document.Release.DefaultChannel = "stable"
	document.Release.Channels = map[string]manifest.ChannelHead{"stable": {Current: "1.2.3"}, "nightly": {Current: "1.2.3-nightly"}}
	document.Release.Releases[0].Channel = "stable"
	nightly := document.Release.Releases[0]
	nightly.Channel = "nightly"
	nightly.Version = "1.2.3-nightly"
	document.Release.Releases = append(document.Release.Releases, nightly)
	data, err = yaml.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	writeOnboardingManifest(t, path, string(data))
	incoming := (*releases)[0]
	incoming.ID = 12
	incoming.Tag = "v3.0-nightly"
	incoming.Prerelease = true
	incoming.Assets = append([]research.Asset{}, incoming.Assets...)
	incoming.Assets[0].ID = 22
	incoming.Assets[0].URL = strings.Replace(incoming.Assets[0].URL, "/v2.0/", "/v3.0-nightly/", 1)
	*releases = append(*releases, incoming, research.Release{ID: 13, Tag: "v1.2.3-nightly", Prerelease: true, PublishedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)})
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "updated" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	data, err = readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err = manifest.ParseBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	if document.Release.Channels["stable"].Current != "2.0" || document.Release.Channels["nightly"].Current != "3.0-nightly" || len(document.Release.Releases) != 4 {
		t.Fatalf("release=%+v", document.Release)
	}
}

func TestRegistryApplyMissingDigestAndCancellation(t *testing.T) {
	root, m, releases, _ := registryApplyFixture(t)
	(*releases)[0].Assets[0].Digest = ""
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, DryRun: true})
	if err != nil || report.Results[0].Status != "would-update" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	before := registryEditSnapshot(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.ApplyRegistryUpdates(ctx, RegistryApplyOptions{Root: root}); err == nil {
		t.Fatal("cancellation ignored")
	}
	if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatal("cancellation changed checkout")
	}
}

func TestRegistryApplyRejectsYAMLAliasesWithoutWriting(t *testing.T) {
	root, m, _, _ := registryApplyFixture(t)
	path := filepath.Join(root, "apps", "godot", "manifest.yaml")
	data, err := readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(strings.Replace(string(data), "name: Foo", "name: &name Foo", 1), "summary: A portable application", "summary: *name", 1))
	writeOnboardingManifest(t, path, string(data))
	before := registryEditSnapshot(t, root)
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err == nil || len(report.Results) != 0 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	if !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatal("alias edit changed checkout")
	}
}

func TestRegistryApplyPreservesVerificationAlgorithm(t *testing.T) {
	root, m, _, _ := registryApplyFixture(t)
	path := filepath.Join(root, "apps", "godot", "manifest.yaml")
	data, err := readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(strings.Replace(string(data), "algorithm: sha256", "algorithm: sha512", 1), "digest: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "digest: "+strings.Repeat("a", 128), 1))
	writeOnboardingManifest(t, path, string(data))
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "updated" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	data, err = readRegistryManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	document, err := manifest.ParseBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	if document.Release.Verification.Algorithm != "sha512" || len(document.Release.Releases[1].Artifacts["linux-amd64"].Verification.Digest) != 128 {
		t.Fatal("verification algorithm changed")
	}
}

func TestRegistryApplyGodotStableTags(t *testing.T) {
	root, m, releases, _ := registryApplyFixture(t)
	(*releases)[0].Tag = "2.0-stable"
	(*releases)[1].Tag = "1.0-stable"
	(*releases)[0].Assets[0].URL = strings.ReplaceAll((*releases)[0].Assets[0].URL, "/v2.0/", "/2.0-stable/")
	report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "updated" || report.Results[0].Versions[0] != "stable:2.0" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	report, err = m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root})
	if err != nil || report.Results[0].Status != "no-change" {
		t.Fatalf("repeat=%+v err=%v", report, err)
	}
}

func TestRegistryApplySelectsReviewedSharedRepositoryAsset(t *testing.T) {
	root, m, releases, _ := registryApplyFixture(t)
	oldPath := filepath.Join(root, "apps", "godot", "manifest.yaml")
	data, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.ReplaceAll(string(data), "godot", "ace-driver"))
	if err := os.RemoveAll(filepath.Join(root, "apps", "godot")); err != nil {
		t.Fatal(err)
	}
	writeOnboardingManifest(t, filepath.Join(root, "apps", "ace-driver", "manifest.yaml"), string(data))
	asset := &(*releases)[0].Assets[0]
	asset.Name = "AceDriver-x86_64.AppImage"
	asset.URL = "https://github.com/spacestate1/namco22-decompile/releases/download/v2.0/" + asset.Name
	other := *asset
	other.ID++
	other.Name = "ArmadilloRacing-x86_64.AppImage"
	other.URL = strings.Replace(asset.URL, asset.Name, other.Name, 1)
	(*releases)[0].Assets = append((*releases)[0].Assets, other)
	m.client.HTTP.Transport = maintainerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			if r.URL.Path != "/repos/spacestate1/namco22-decompile/releases" {
				t.Fatal(r.URL)
			}
			data, err := json.Marshal(releases)
			if err != nil {
				t.Fatal(err)
			}
			return maintainerResponse(200, string(data)), nil
		}
		if r.URL.String() != (*releases)[0].Assets[0].URL {
			t.Fatalf("selected another application's artifact: %s", r.URL)
		}
		return maintainerResponse(200, string(appImageELF(0x3e))), nil
	})
	report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root, DryRun: true})
	if err != nil || report.Results[0].Status != "would-update" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	// Two matching assets must still fail closed rather than pick the first.
	duplicate := (*releases)[0].Assets[0]
	duplicate.ID += 2
	duplicate.Name = "AceDriver-other-x86_64.AppImage"
	duplicate.URL = strings.Replace(duplicate.URL, "AceDriver-x86_64.AppImage", duplicate.Name, 1)
	(*releases)[0].Assets = append((*releases)[0].Assets, duplicate)
	report, err = m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root, DryRun: true})
	if err == nil || report.Results[0].Reason != "ambiguous_platform_asset" || report.Results[0].Detail == "" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestRegistryUpdateAssetPlatformRequiresArchitecture(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"AceDriver-x86_64.AppImage", "linux-amd64"},
		{"demo-aarch64.appimage", "linux-arm64"},
		{"demo.AppImage", ""},
		{"demo-x86_64-arm64.AppImage", ""},
		{"demo-x64.zip", ""},
		{"demo-linux-arm64.tar.gz", "linux-arm64"},
	} {
		if got := registryUpdateAssetPlatform(tc.name); got != tc.want {
			t.Fatalf("%s = %s", tc.name, got)
		}
	}
}

func TestRegistryApplyMatchesCanonicalRepositoryCase(t *testing.T) {
	root, m, _, _ := registryApplyFixture(t)
	previous, err := os.ReadFile(filepath.Join(root, "apps", "godot", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	document, err := manifest.ParseBytes(previous)
	if err != nil {
		t.Fatal(err)
	}
	client := &research.Client{Refresh: true, CacheRoot: t.TempDir(), HTTP: m.client.HTTP}
	updated, versions, err := prepareRegistryUpdate(t.Context(), client, "GoDotEngine/GoDot-Builds", previous, document)
	if err != nil || len(updated) == 0 || len(versions) != 1 {
		t.Fatalf("versions=%v updated=%d err=%v", versions, len(updated), err)
	}
}

func TestRegistryApplyIgnoresUnrelatedDuplicateHistory(t *testing.T) {
	root, m, releases, _ := registryApplyFixture(t)
	old := research.Release{ID: 90, Tag: "v0.1", PublishedAt: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
	*releases = append(*releases, old, old)
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, DryRun: true})
	if err != nil || report.Results[0].Status != "would-update" {
		t.Fatalf("%+v %v", report, err)
	}
	// Conflicting selected metadata must still fail without writing a manifest.
	*releases = append(*releases, (*releases)[0])
	before := registryEditSnapshot(t, root)
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err == nil || report.Results[0].Status != "error" || !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestRegistryApplyTargetAndSummary(t *testing.T) {
	root, m, _, downloads := registryApplyFixture(t)
	writeOnboardingManifest(t, filepath.Join(root, "apps", "foo", "manifest.yaml"), strings.Replace(onboardingValidManifest, "name: Foo", "name: Other", 1))
	report, err := m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, App: "godot", DryRun: true})
	if err != nil || report.Summary.Total != 1 || report.Summary.WouldUpdate != 1 || *downloads != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, App: "missing"})
	if err == nil || len(report.Results) != 0 || *downloads != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root})
	if err != nil || report.Summary.Total != 2 || report.Summary.Updated != 1 || report.Summary.Skipped != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	report, err = m.ApplyRegistryUpdates(context.Background(), RegistryApplyOptions{Root: root, App: "godot"})
	if err != nil || report.Summary.Unchanged != 1 {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestRegistryApplySelectsNewestPlatformRelease(t *testing.T) {
	for _, kind := range []string{"windows-only", "ambiguous", "bad-digest", "prerelease", "already-current"} {
		t.Run(kind, func(t *testing.T) {
			root, m, releases, downloads := registryApplyFixture(t)
			newest := (*releases)[0]
			newest.ID = 30
			newest.Tag = "v3.0"
			newest.PublishedAt = newest.PublishedAt.Add(time.Hour)
			newest.Assets = append([]research.Asset(nil), newest.Assets...)
			newest.Assets[0].ID = 40
			newest.Assets[0].URL = strings.ReplaceAll(newest.Assets[0].URL, "v2.0", "v3.0")
			switch kind {
			case "windows-only", "already-current":
				newest.Assets = nil
			case "ambiguous":
				other := newest.Assets[0]
				other.ID++
				other.Name = "godot-other-linux-amd64.AppImage"
				other.URL = strings.ReplaceAll(other.URL, "godot-linux-amd64.AppImage", other.Name)
				newest.Assets = append(newest.Assets, other)
			case "bad-digest":
				newest.Assets[0].Digest = "sha256:" + strings.Repeat("0", 64)
			case "prerelease":
				newest.Prerelease = true
			}
			if kind == "already-current" {
				(*releases)[0].Assets = nil
			}
			*releases = append([]research.Release{newest}, *releases...)
			before := registryEditSnapshot(t, root)
			report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root})
			if kind == "ambiguous" || kind == "bad-digest" {
				if err == nil || !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
					t.Fatalf("unsafe fallback: %+v %v", report, err)
				}
				return
			}
			if kind == "already-current" {
				// With no matching assets anywhere, preserve the newest release's blocker.
				if err == nil || report.Results[0].Reason != "missing_platform_asset" || *downloads != 0 {
					t.Fatalf("%+v %v downloads=%d", report, err, *downloads)
				}
				return
			}
			if err != nil || report.Results[0].Status != "updated" || !reflect.DeepEqual(report.Results[0].Versions, []string{"stable:2.0"}) || *downloads != 1 {
				t.Fatalf("%+v %v downloads=%d", report, err, *downloads)
			}
			report, err = m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root})
			if err != nil || report.Results[0].Status != "no-change" || *downloads != 1 {
				t.Fatalf("repeat %+v %v downloads=%d", report, err, *downloads)
			}
		})
	}
}

func TestRegistryReviewedArchitectureNames(t *testing.T) {
	for _, tc := range []struct{ app, name, platform, format, want string }{
		{"steam-rom-manager", "Steam-ROM-Manager-2.6.2.AppImage", "linux-amd64", "appimage", "matched"},
		{"steam-rom-manager", "Steam-ROM-Manager-2.6.2-arm64.AppImage", "linux-amd64", "appimage", "missing"},
		{"steam-rom-manager", "Steam-ROM-Manager-2.6.2-arm64.AppImage", "linux-arm64", "appimage", "matched"},
		{"steam-rom-manager", "srm-cli-2.6.2-linux-x64.tar.gz", "linux-amd64", "appimage", "missing"},
		{"r2modman", "r2modman-3.2.21.AppImage", "linux-amd64", "appimage", "matched"},
		{"material-maker", "material_maker_1_8_linux.tar.gz", "linux-amd64", "tar.gz", "matched"},
		{"pt-pc", "P.T.PC.Port-portable-linux.zip", "linux-amd64", "zip", "matched"},
		{"pt-pc", "P.T.PC.Port-portable-windows.zip", "linux-amd64", "zip", "missing"},
		{"pt-pc", "P.T.PC.Port.Setup-linux", "linux-amd64", "zip", "missing"},
		{"godot", "r2modman-3.2.21.AppImage", "linux-amd64", "appimage", "missing"},
		{"r2modman", "r2modman-3.2.21.AppImage", "linux-arm64", "appimage", "missing"},
	} {
		if got := assessRegistryAssets(tc.app, tc.platform, tc.format, []string{tc.name}); got.Status != tc.want {
			t.Fatalf("%+v: %+v", tc, got)
		}
	}
}

func TestRegistryApplyReviewedPlatformStillVerifiesELF(t *testing.T) {
	for _, machine := range []uint16{0x3e, 0xb7} {
		t.Run(fmt.Sprintf("machine-%x", machine), func(t *testing.T) {
			root, m, releases, _ := registryApplyFixture(t)
			oldPath := filepath.Join(root, "apps", "godot", "manifest.yaml")
			data, err := os.ReadFile(oldPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Dir(oldPath)); err != nil {
				t.Fatal(err)
			}
			writeOnboardingManifest(t, filepath.Join(root, "apps", "r2modman", "manifest.yaml"), strings.ReplaceAll(string(data), "godot", "r2modman"))
			payload := appImageELF(machine)
			sum := sha256.Sum256(payload)
			asset := &(*releases)[0].Assets[0]
			asset.Name = "r2modman-2.0.AppImage"
			asset.URL = "https://github.com/ebkr/r2modmanPlus/releases/download/v2.0/" + asset.Name
			asset.Digest = "sha256:" + hex.EncodeToString(sum[:])
			asset.Size = int64(len(payload))
			m.client.HTTP.Transport = maintainerRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "api.github.com" {
					data, err := json.Marshal(releases)
					if err != nil {
						t.Fatal(err)
					}
					return maintainerResponse(200, string(data)), nil
				}
				if r.URL.String() != asset.URL {
					t.Fatalf("unexpected asset %s", r.URL)
				}
				return maintainerResponse(200, string(payload)), nil
			})
			before := registryEditSnapshot(t, root)
			report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root})
			if machine == 0x3e {
				if err != nil || report.Results[0].Status != "updated" {
					t.Fatalf("%+v %v", report, err)
				}
			} else if err == nil || !strings.Contains(report.Results[0].Detail, "UNSUPPORTED_ARCH") || !reflect.DeepEqual(before, registryEditSnapshot(t, root)) {
				t.Fatalf("wrong architecture accepted: %+v %v", report, err)
			}
		})
	}
}

func TestRegistryApplySkipsExcludedApps(t *testing.T) {
	root, m, _, _ := registryApplyFixture(t)
	m.client.HTTP.Transport = maintainerRoundTrip(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("excluded app requested %s", r.URL)
		return nil, nil
	})
	report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root, App: "godot", ExcludeApps: []string{"godot"}})
	if err != nil || report.Summary.Skipped != 1 || report.Results[0].Reason != "excluded" {
		t.Fatalf("report=%+v err=%v", report, err)
	}
}

func TestRegistryApplyRetriesTransientAPIFailure(t *testing.T) {
	root, m, _, downloads := registryApplyFixture(t)
	original := m.client.HTTP.Transport
	requests := 0
	m.client.HTTP.Transport = maintainerRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			requests++
			if requests == 1 {
				return maintainerResponse(http.StatusBadGateway, "temporary failure"), nil
			}
		}
		return original.RoundTrip(r)
	})
	report, err := m.ApplyRegistryUpdates(t.Context(), RegistryApplyOptions{Root: root, DryRun: true})
	if err != nil || requests != 2 || *downloads != 1 || report.Summary.WouldUpdate != 1 {
		t.Fatalf("report=%+v requests=%d downloads=%d err=%v", report, requests, *downloads, err)
	}
}

func TestUpstreamHealth(t *testing.T) {
	for _, tc := range []struct {
		reason string
		code   int
		want   string
	}{
		{"upstream_http_error", 451, "blocked"}, {"upstream_http_error", 403, "failed"}, {"missing_platform_asset", 0, "review"}, {"ambiguous_platform_asset", 0, "review"}, {"desktop_icon_changed", 0, "review"}, {"nested_archive", 0, "review"}, {"apply_failed", 0, "failed"}, {"artifact_download_failed", 0, "failed"},
	} {
		if got := upstreamHealth(RegistryApplyResult{Status: "error", Reason: tc.reason, HTTPStatus: tc.code}); got != tc.want {
			t.Error(tc, got)
		}
	}
}
