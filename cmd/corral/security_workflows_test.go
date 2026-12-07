package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func repoRootFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(raw)
}

func TestReleaseAndCIWorkflowSupplyChain(t *testing.T) {
	pinSHARe := regexp.MustCompile(`@[0-9a-f]{40}\b`)

	// CI, releases and the image build with one Go minor line: the image's
	// golang:<minor>-alpine decides it, so a version bump of only one of
	// them (as dependabot proposes for the image) fails here.
	m := regexp.MustCompile(`(?m)^FROM .*golang:(1\.\d+)-alpine`).FindStringSubmatch(repoRootFile(t, "Dockerfile"))
	if m == nil {
		t.Fatal("Dockerfile must build with golang:<minor>-alpine")
	}
	wantGo := "go-version: '" + m[1] + ".x'"

	for _, wf := range []string{".github/workflows/ci.yml", ".github/workflows/release.yml"} {
		body := repoRootFile(t, wf)
		if !strings.Contains(body, "permissions:\n  contents: read") {
			t.Errorf("%s must declare top-level permissions: contents: read", wf)
		}
		if strings.Contains(body, "go-version-file: go.mod") {
			t.Errorf("%s must not pin Go to go.mod exact version; use %s with check-latest: true", wf, wantGo)
		}
		if strings.Count(body, "go-version: '") != strings.Count(body, wantGo) || !strings.Contains(body, wantGo) || !strings.Contains(body, "check-latest: true") {
			t.Errorf("%s must configure every actions/setup-go with %s (the Dockerfile's Go line) and check-latest: true", wf, wantGo)
		}
		for i, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "- uses:") || strings.HasPrefix(trimmed, "uses:") {
				if !pinSHARe.MatchString(line) {
					t.Errorf("%s:%d uses action without a commit SHA pin: %q", wf, i+1, trimmed)
				}
			}
		}
	}

	release := repoRootFile(t, ".github/workflows/release.yml")
	vulnIdx := strings.Index(release, "govulncheck ./...")
	binIdx := strings.Index(release, "- name: Binaries")
	if vulnIdx < 0 {
		t.Fatalf("release.yml must run govulncheck ./...")
	}
	if binIdx < 0 || vulnIdx > binIdx {
		t.Fatalf("release.yml must run govulncheck ./... before building release binaries")
	}
	for _, want := range []string{
		"SHA256SUMS",
		"actions/attest-build-provenance",
		"id-token: write",
		"attestations: write",
	} {
		if !strings.Contains(release, want) {
			t.Errorf("release.yml missing %q", want)
		}
	}

	dependabot := repoRootFile(t, ".github/dependabot.yml")
	if !strings.Contains(dependabot, `package-ecosystem: "github-actions"`) {
		t.Errorf(".github/dependabot.yml must include github-actions ecosystem")
	}
}

func TestDockerfileDataDirPermissions(t *testing.T) {
	df := repoRootFile(t, "Dockerfile")
	if !strings.Contains(df, "install -d -m 0700") || !strings.Contains(df, "chmod 0700 /data") {
		t.Fatalf("Dockerfile must create and ensure /data with 0700 permissions")
	}
}
