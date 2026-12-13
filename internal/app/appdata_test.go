package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/drobilica/tarlink/internal/filesystem"
)

func TestDataLaunch(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home with spaces")
	layout, err := filesystem.LayoutFor(home, nil)
	if err != nil {
		t.Fatal(err)
	}
	core := Core{layout: layout}
	if _, err := core.PrepareDataRun("other"); err == nil {
		t.Fatal("accepted unknown profile")
	}
	if _, err := core.PrepareDataRun("devilutionx"); err == nil {
		t.Fatal("accepted missing install")
	}
	input := Launch{Program: "game", Args: []string{"game"}}
	dir := filepath.Join(layout.DataHome, "tarlink-user-data", "devilutionx")
	for range 2 {
		launch, err := devilutionDataLaunch(layout, input)
		if err != nil || !slices.Equal(launch.Args, []string{"game", "--data-dir", dir}) {
			t.Fatal(launch, err)
		}
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := devilutionDataLaunch(layout, input); err == nil {
		t.Fatal("accepted symlink")
	}
}
