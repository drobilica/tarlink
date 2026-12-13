package freshness

import "testing"

func TestLoadRules(t *testing.T) {
	value, err := LoadRules([]byte("- app: demo\n  repository: owner/project\n"))
	if err != nil {
		t.Fatal(err)
	}
	if value["demo"].Repository != "owner/project" {
		t.Fatalf("repository = %q", value["demo"].Repository)
	}
}

func TestLoadRulesRejectsMalformedData(t *testing.T) {
	for _, data := range []string{
		"- app: demo\n  repository: owner/project\n- app: demo\n  repository: other/project\n",
		"- app: demo\n  repository: https://github.com/owner/project\n",
		"- app: demo\n  repository: owner/project\n---\n- app: other\n  repository: owner/other\n",
	} {
		if _, err := LoadRules([]byte(data)); err == nil {
			t.Fatalf("accepted malformed metadata %q", data)
		}
	}
}

func TestRepositoryPreservesReviewedMappings(t *testing.T) {
	for _, test := range []struct {
		app        string
		repository string
	}{
		{app: "godot", repository: "godotengine/godot-builds"},
		{app: "2ship2harkinian", repository: "2ship2harkinian/2ship2harkinian"},
		{app: "pcsx2", repository: "PCSX2/pcsx2"},
		{app: "dusklight", repository: "TwilitRealm/dusklight"},
		{app: "solidcraft", repository: "tangency-labs/solidcraft"},
	} {
		repository, ok, err := Repository(test.app)
		if err != nil || !ok || repository != test.repository {
			t.Fatalf("Repository(%q) = %q, %t, %v", test.app, repository, ok, err)
		}
	}
	if _, ok, err := Repository("not-approved"); err != nil || ok {
		t.Fatalf("unknown repository mapping = ok:%t err:%v", ok, err)
	}
}

func TestLoadRulesRejectsInvalidAssetPlatforms(t *testing.T) {
	for _, rule := range []string{"linux-386: '^app$'", "linux-amd64: 'app'", "linux-amd64: '^[$'", "linux-amd64: '^path/app$'"} {
		if _, err := LoadRules([]byte("- app: demo\n  repository: owner/project\n  asset-platforms:\n    " + rule + "\n")); err == nil {
			t.Fatalf("accepted %s", rule)
		}
	}
}

func TestReviewedReleasePageSize(t *testing.T) {
	if ReleasePageSize("Tangency-Labs/SolidCraft") != 20 || ReleasePageSize("example/project") != 50 {
		t.Fatal("unexpected reviewed release page sizes")
	}
	for _, size := range []string{"-1", "51"} {
		if _, err := LoadRules([]byte("- app: demo\n  repository: owner/project\n  release-page-size: " + size + "\n")); err == nil {
			t.Fatalf("accepted invalid page size %s", size)
		}
	}
}

func TestSuggestRule(t *testing.T) {
	data := SuggestRule("demo", "org/demo", "v1.2.3", "demo+test-1.2.3-linux.tar.gz", "linux-amd64")
	if _, err := LoadRules([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if SuggestRule("demo", "org/demo", "v1", "../file", "linux-amd64") != "" {
		t.Fatal("accepted path")
	}
}
