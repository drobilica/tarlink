package app

import (
	"strings"
	"testing"
)

func TestReviewedRegistryAssetChoices(t *testing.T) {
	for _, tc := range []struct{ app, format, good, excluded string }{
		{"diddy-kong-racing-recompiled", "appimage", "DKR-R-1.0.12-Linux-x86_64.AppImage", "DKR-R-1.0.12-SteamDeck-x86_64.AppImage"},
		{"rage-racer-pc", "zip", "Rage-Racer-0.6.13-alpha-linux-x86_64.zip", "Rage-Racer-Editor-0.6.13-alpha-linux-x86_64.zip"},
		{"sonic-3-recompiled", "appimage", "Sonic3Recomp-linux-x86_64-v0.6.3.AppImage", "Sonic3KRecomp-linux-x86_64-v0.6.3.AppImage"},
		{"xemu", "appimage", "xemu-0.8.139-x86_64.AppImage", "xemu-0.8.139-dbg-x86_64.AppImage"},
	} {
		t.Run(tc.app, func(t *testing.T) {
			result := assessRegistryAssets(tc.app, "linux-amd64", tc.format, []string{tc.good, tc.excluded})
			if result.Status != "matched" || len(result.Matches) != 1 || result.Matches[0] != tc.good || len(result.Rejected) != 1 || !strings.Contains(result.Rejected[0].Reason, "reviewed") {
				t.Fatalf("%+v", result)
			}
		})
	}
}

func TestRegistryAssetDiagnostics(t *testing.T) {
	names := []string{"app.AppImage", "app-arm64.AppImage", "app-linux-amd64.zip"}
	result := assessRegistryAssets("godot", "linux-amd64", "appimage", names)
	if result.Status != "missing" || len(result.Rejected) != 3 {
		t.Fatalf("%+v", result)
	}
	detail := describeRegistryAssets(result)
	for _, name := range names {
		if !strings.Contains(detail, name) {
			t.Fatal(detail)
		}
	}
	names = []string{"a-amd64.AppImage", "b-amd64.AppImage"}
	result = assessRegistryAssets("godot", "linux-amd64", "appimage", names)
	if result.Status != "ambiguous" || len(result.Matches) != 2 {
		t.Fatalf("%+v", result)
	}
}

func TestSolidCraftRegistryAssets(t *testing.T) {
	names := []string{
		"solidcraft-0.61.0-linux-x86_64.tar.gz",
		"solidcraft-0.61.0-linux-aarch64.tar.gz",
		"solidcraft-cli-0.61.0-linux-x86_64.tar.gz",
		"solidcraft-cli-0.61.0-linux-aarch64.tar.gz",
		"solidcraft-0.61.0-linux-x86_64.AppImage",
		"solidcraft-0.61.0-freebsd-x86_64.tar.gz",
	}
	for _, tc := range []struct{ platform, want string }{
		{"linux-amd64", names[0]},
		{"linux-arm64", names[1]},
	} {
		result := assessRegistryAssets("solidcraft", tc.platform, "tar.gz", names)
		if result.Status != "matched" || len(result.Matches) != 1 || result.Matches[0] != tc.want {
			t.Fatalf("%s: %+v", tc.platform, result)
		}
	}
}

func TestReviewedReleaseNames(t *testing.T) {
	for id, name := range map[string]string{
		"conker-recompiled":  "ConkerRecompiled-V0.1.7-Linux.tar.gz",
		"openggf":            "OpenGGF-linux.tar.gz",
		"pixelorama":         "Pixelorama-Linux-64bit.tar.gz",
		"shipwright":         "SoH-Dewey-Charlie.appimage",
		"trx":                "TRX-1.12-Linux.zip",
		"godot":              "Godot_v4.8-stable_linux.x86_64.zip",
		"mega-man-x5-recomp": "MegaManX5Recomp-v1.0.4-linux-x86_64.AppImage",
	} {
		names := []string{name, "Godot_v4.8-stable_linux.x86_64.debugsymbols.zip", "Godot_v4.8-stable_mono_linux_x86_64.zip", "Pixelorama-Linux-32bit.tar.gz", "MegaManX5Recomp-v1.0.4-playtest-linux-x86_64.AppImage"}
		if id != "godot" && id != "mega-man-x5-recomp" {
			names = []string{name, "other-linux.zip", "Pixelorama-Linux-32bit.tar.gz"}
		}
		a := assessRegistryAssets(id, "linux-amd64", registryAssetFormat(name), names)
		if len(a.Matches) != 1 || a.Matches[0] != name {
			t.Errorf("%s: %+v", id, a)
		}
		if a := assessRegistryAssets(id, "linux-arm64", registryAssetFormat(name), []string{name}); len(a.Matches) > 0 {
			t.Error(id)
		}
	}
}

func TestTargetTripleSelection(t *testing.T) {
	names := []string{"bat-v0.27.0-x86_64-unknown-linux-gnu.tar.gz", "bat-v0.27.0-x86_64-unknown-linux-musl.tar.gz", "bat-v0.27.0-aarch64-unknown-linux-musl.tar.gz"}
	a := assessRegistryAssets("bat", "linux-amd64", "tar.gz", names)
	if a.Status != "matched" || a.Matches[0] != names[1] {
		t.Fatal(a)
	}
	if assessRegistryAssets("bat", "linux-amd64", "tar.gz", names[:1]).Status != "missing" {
		t.Fatal("unexpected fallback")
	}
}
