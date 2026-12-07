package agent

import (
	"context"
	"os"
	"sync"
	"testing"
)

// TestHerdrExecutorReadPaneRecentBlankReadsVisible: herdr answers "recent"
// for a full-screen program (its alternate screen has no scrollback) with no
// text and no error; corrald then reads its screen from "visible", in ANSI or
// plain, and never a pane's empty tail as its screen.
func TestHerdrExecutorReadPaneRecentBlankReadsVisible(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Geteuid())
	procRoot, _, _ := makeFakeClaudeProcRoot(t, home, "herdr", "w1:p1", "22222222-2222-4222-8222-222222222222", "")
	val := NewPathValidator(home, uid, procRoot)
	for _, tc := range []struct{ name, recent, want string }{
		{"alternate screen", "", "❭ Ask Devin\n"},
		{"colour resets only", "\x1b[0m\n", "❭ Ask Devin\n"},
		{"scrollback", "tail\n", "tail\n"},
	} {
		for _, ansi := range []bool{false, true} {
			var mu sync.Mutex
			var asked []map[string]any
			sock := startFakeHerdrSocketServer(t, func(method string, params map[string]any) (any, *struct{ Code, Message string }) {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, params)
				text := "❭ Ask Devin\n"
				if params["source"] == "recent" {
					text = tc.recent
				}
				return map[string]any{"read": map[string]any{"text": text}}, nil
			})
			val.UpdateHerdrSockets(LocateScopeFull, []string{sock})
			e := NewHerdrExecutor(uid, newCapReader(procRoot), val)
			got, err := e.ReadPane(context.Background(), sock, "w1:p1", "recent", 60, ansi)
			if err != nil || got != tc.want {
				t.Fatalf("%s (ansi %v): %q %v", tc.name, ansi, got, err)
			}
			mu.Lock()
			last := asked[len(asked)-1]
			mu.Unlock()
			if _, hasFmt := last["format"]; hasFmt != ansi {
				t.Fatalf("%s: the second read changed format: %v", tc.name, last)
			}
			if tc.recent == "tail\n" && len(asked) != 1 {
				t.Fatalf("scrollback read twice: %v", asked)
			}
		}
	}
}
