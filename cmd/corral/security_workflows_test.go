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

	for _, wf := range []string{".github/workflows/ci.yml", ".github/workflows/release.yml"} {
		body := repoRootFile(t, wf)
		if !strings.Contains(body, "permissions:\n  contents: read") {
			t.Errorf("%s must declare top-level permissions: contents: read", wf)
		}
		if strings.Contains(body, "go-version-file: go.mod") {
			t.Errorf("%s must not pin Go to go.mod exact version; use go-version: '1.26.x' with check-latest: true", wf)
		}
		if !strings.Contains(body, "go-version: '1.26.x'") || !strings.Contains(body, "check-latest: true") {
			t.Errorf("%s must configure actions/setup-go with go-version: '1.26.x' and check-latest: true", wf)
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
