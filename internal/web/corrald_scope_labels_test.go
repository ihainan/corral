package web

import (
	"strings"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
)

// Push notifications name each new permission through formatCorraldScopeItem: every manifest item must come out as
// words in both languages, never its raw id (a consent push once read "reads:codex-app-server").
func TestCorraldScopeItemsReadAsWords(t *testing.T) {
	for _, item := range proto.ScopeGrew(proto.Manifest{}, proto.DefaultManifest()) {
		if strings.HasPrefix(item, "schema:") {
			continue
		}
		for _, zh := range []bool{true, false} {
			if got := formatCorraldScopeItem(item, zh); got == item {
				t.Errorf("scope item %q (zh=%v) reads %q: add it to formatCorraldScopeItem's table", item, zh, got)
			}
		}
	}
}
