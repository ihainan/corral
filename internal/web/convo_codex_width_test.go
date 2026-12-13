package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexResizeTolerantReplyGate(t *testing.T) {
	wideBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-142x40-exec-long-path-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	narrowBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-long-path-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}
	otherBytes, err := os.ReadFile(filepath.Join("..", "convo", "testdata", "codex-width", "0.177.4-40x40-exec-cjk-visible.txt"))
	if err != nil {
		t.Fatal(err)
	}

	_, wideDigest, _ := screenOf(wideBytes)
	_, narrowDigest, _ := screenOf(narrowBytes)
	if wideDigest == narrowDigest {
		t.Fatal("expected wide and narrow digests to differ")
	}

	srv := &Server{}
	sessID := "sess-1"
	pane := "%1"
	srv.codexScreens.remember(semScreenKey(sessID, pane, wideDigest), string(wideBytes))

	// 1. Same Codex prompt resized from 142x40 -> 40x40 succeeds and returns live digest.
	wantOpt2 := "Yes, and don't ask again for commands that start with `touch /home/alice/projects/corral-gateway/very-long-service-name/internal/pkg/sub-module/notifications/channels/made-by-codex-narrow-test.txt` (p)"
	target, liveDig, code, msg, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", narrowBytes, wideDigest, []string{"down", "enter"}, wantOpt2)
	if !ok || liveDig != narrowDigest || target != "2. "+wantOpt2 {
		t.Fatalf("resized Codex reply = (target=%q, liveDig=%q, code=%q, msg=%q, ok=%v)", target, liveDig, code, msg, ok)
	}

	// 2. Different Codex command at 40x40 must still refuse with screen_changed.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", otherBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)"); ok || code != "screen_changed" {
		t.Fatalf("different Codex command = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 3. Cursor moved on resized screen must refuse with screen_changed.
	narrowAt2 := strings.Replace(
		strings.Replace(string(narrowBytes), "› 1. Yes, proceed (y)", "  1. Yes, proceed (y)", 1),
		"  2. Yes, and don't ask again for", "› 2. Yes, and don't ask again for", 1,
	)
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, pane, "codex", []byte(narrowAt2), wideDigest, []string{"enter"}, "Yes, proceed (y)"); ok || code != "screen_changed" {
		t.Fatalf("resized Codex with moved cursor = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 4. Different pane cannot reuse another pane's remembered digest.
	if _, _, code, _, ok := srv.replyMenuTargetForPane(sessID, "%2", "codex", narrowBytes, wideDigest, []string{"enter"}, "Yes, proceed (y)"); ok || code != "screen_changed" {
		t.Fatalf("wrong pane = (code=%q, ok=%v), want (screen_changed, false)", code, ok)
	}

	// 5. Expired entry must refuse.
	var exp codexScreenStore
	t0 := time.Now()
	exp.rememberAt("k", string(wideBytes), t0)
	if exp.matchesResizeAt("k", string(narrowBytes), t0.Add(codexScreenTTL+time.Second)) {
		t.Fatal("expired codexScreenStore entry must not match")
	}
}
