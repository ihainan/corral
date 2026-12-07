package proto

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Every scope item of the manifest must have a readable zh and en label in the web app: the consent dialog once showed
// "reads:codex-app-server" because a new item had none. Items covered by a generic label with a name in it
// (agent logs, pane screens, environment variables) are fine without one of their own.
func TestEveryManifestScopeItemHasLabels(t *testing.T) {
	_, self, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "..", "..", "web", "src", "i18n.ts"))
	if err != nil {
		t.Skipf("web sources not present: %v", err)
	}
	src := string(b)
	for _, item := range ScopeGrew(Manifest{}, DefaultManifest()) {
		if strings.HasPrefix(item, "reads:agent-logs:") || strings.HasPrefix(item, "reads:pane-screen:") ||
			strings.HasPrefix(item, "reads:env:") || strings.HasPrefix(item, "schema:") {
			continue
		}
		if n := strings.Count(src, "'corrald.scope."+item+"':"); n < 2 {
			t.Errorf("scope item %q has %d of 2 labels (zh and en) in web/src/i18n.ts: add 'corrald.scope.%s' to both", item, n, item)
		}
	}
}
