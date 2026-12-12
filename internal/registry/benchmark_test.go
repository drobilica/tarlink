package registry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkCatalog(b *testing.B) {
	root := b.TempDir()
	for i := range 250 {
		id := fmt.Sprintf("app-%04d", i)
		dir := filepath.Join(root, "apps", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(strings.NewReplacer("blender", id, "Blender", id).Replace(testManifest)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	catalog, err := ValidateTree(root)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("validate-250", func(b *testing.B) {
		for b.Loop() {
			if _, err := ValidateTree(root); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("search-250", func(b *testing.B) {
		for b.Loop() {
			catalog.SearchForPlatform("app", "linux", "amd64")
		}
	})
}
