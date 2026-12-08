package testutil

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var updateScreenFixtures = flag.Bool("update-screen-fixtures", false, "regenerate testdata/screens/generated/")

func TestGeneratedScreenFixturesSync(t *testing.T) {
	root, err := ScreenFixturesDir()
	if err != nil {
		t.Fatal(err)
	}
	genDir := filepath.Join(root, "generated")
	variants := GenerateScreenVariants()
	if len(variants) == 0 {
		t.Fatal("GenerateScreenVariants returned 0 variants")
	}

	if *updateScreenFixtures {
		if err := os.RemoveAll(genDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(genDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, v := range variants {
			if err := os.WriteFile(filepath.Join(genDir, v.Name+".txt"), []byte(v.Text), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(genDir, v.Name+".json"), v.JSONData, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	expectedFiles := make(map[string][]byte, len(variants)*2)
	for _, v := range variants {
		expectedFiles[v.Name+".txt"] = []byte(v.Text)
		expectedFiles[v.Name+".json"] = v.JSONData
	}

	entries, err := os.ReadDir(genDir)
	if err != nil {
		t.Fatalf("read %s: %v (run with -update-screen-fixtures to generate)", genDir, err)
	}
	actualSet := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("unexpected subdirectory in %s: %s", genDir, e.Name())
		}
		actualSet[e.Name()] = true
		want, ok := expectedFiles[e.Name()]
		if !ok {
			t.Errorf("stale extra file in testdata/screens/generated/: %s", e.Name())
			continue
		}
		got, err := os.ReadFile(filepath.Join(genDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("generated fixture %s is out of sync with generator (run `go test ./internal/testutil -run TestGeneratedScreenFixturesSync -update-screen-fixtures`)", e.Name())
		}
	}

	var missing []string
	for name := range expectedFiles {
		if !actualSet[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("missing generated files (%d): %s", len(missing), strings.Join(missing, ", "))
	}

	// Also verify LoadScreenFixtures validates every single fixture (handcrafted + generated).
	all, err := LoadScreenFixtures(root)
	if err != nil {
		t.Fatalf("LoadScreenFixtures(%s) failed: %v", root, err)
	}
	if len(all) < len(variants) {
		t.Fatalf("loaded %d fixtures, expected at least %d", len(all), len(variants))
	}
}
