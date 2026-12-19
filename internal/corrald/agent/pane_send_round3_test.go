//go:build linux

package agent

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func (h *fakeTerminalHarness) setOpenCode() {
	_ = os.WriteFile(filepath.Join(h.pidDir, "comm"), []byte("opencode\n"), 0o644)
	_ = os.WriteFile(filepath.Join(h.pidDir, "cmdline"), []byte("opencode\x00"), 0o644)
	statLine := fmt.Sprintf("%d (opencode) S 1 %d %d 0 %d 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", h.pid, h.pid, h.pid, h.pid, h.start)
	_ = os.WriteFile(filepath.Join(h.pidDir, "stat"), []byte(statLine), 0o644)
}

func openCodeEmptyBoxScreen() string {
	return "┃  Ask anything...\n" +
		"┃\n" +
		"┃  Build  claude-sonnet-4\n" +
		"╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀\n" +
		"  tab agents   ctrl+p commands\n"
}

// Review2 Item 1: acde5fc7 retried box reads after Enter, causing duplicate
// submission of the same message or submission of an unrelated draft/image.
func TestRound3Repro_Item1_TakenMissedReadsNoDoubleEnter(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()

	t.Run("text_resubmitted_after_missed_reads", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		h.setOnAfterPaste(func(text string) {
			h.setScreen(claudeBoxScreen(text))
		})
		var enterCount atomic.Int32
		var afterEnterCaps atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterCount.Add(1)
				// First Enter actually submitted "hello" (box cleared).
				h.setScreen(claudeBoxScreen(""))
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterCount.Load() == 1 && kind == "capture_pane" {
				n := afterEnterCaps.Add(1)
				if n <= 4 {
					if n == 4 {
						// During the missed reads, user recalls "hello" to edit (without pressing Enter).
						h.setScreen(claudeBoxScreen("hello"))
					}
					return &fakeTmuxResp{Exit: 1, Stderr: "transient capture error"}
				}
			}
			return nil
		})

		res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
		_, keys := h.writes()
		if res.Exit != 0 {
			t.Fatalf("exit=%d reason=%q stage=%q keys=%v, want exit=0", res.Exit, res.Reason, res.Stage, keys)
		}
		if len(keys) != 1 || keys[0] != "Enter" {
			t.Fatalf("keys=%v, want exactly 1 Enter (no double submit after missed reads)", keys)
		}
	})

	t.Run("image_message_unrelated_draft_not_submitted", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		msg := "a.png first"
		h.setOnAfterPaste(func(_ string) {
			h.setScreen(claudeBoxScreen("[Image #1] first"))
		})
		var enterCount atomic.Int32
		var afterEnterCaps atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterCount.Add(1)
				h.setScreen(claudeBoxScreen(""))
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterCount.Load() == 1 && kind == "capture_pane" {
				n := afterEnterCaps.Add(1)
				if n == 1 {
					// User pastes a different image draft while read failed.
					h.setScreen(claudeBoxScreen("[Image #2] unrelated"))
					return &fakeTmuxResp{Exit: 1, Stderr: "transient capture error"}
				}
			}
			return nil
		})

		p := h.baseTextParams(msg, "free")
		p.LenSpec = strconv.Itoa(len(msg)) + "@"
		res := h.ps.Send(context.Background(), p)
		_, keys := h.writes()
		if res.Exit != 0 {
			t.Fatalf("exit=%d reason=%q keys=%v, want exit=0", res.Exit, res.Reason, keys)
		}
		if len(keys) != 1 || keys[0] != "Enter" {
			t.Fatalf("keys=%v, want exactly 1 Enter (must never submit unrelated [Image #2] draft)", keys)
		}
	})
}

// Review2 Item 2: OpenCode session switches during pre-write failure; corrald
// must NOT retry (it cannot re-check OpenCode's active session ID).
func TestRound3Repro_Item2_OpenCodeNoRetryInCorrald(t *testing.T) {
	h := newFakeTerminalHarness(t, "ses_oc_A")
	h.enableInProcess()
	h.reset("ses_oc_A", "idle", "", openCodeEmptyBoxScreen())
	h.setOpenCode()

	boxDig, ok := ocBoxDigest(openCodeEmptyBoxScreen())
	if !ok {
		t.Fatal("failed to compute OpenCode box digest")
	}

	var ttySeen atomic.Int32
	h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
		if kind == "pane_tty" && ttySeen.Add(1) == 2 {
			// OpenCode switched from session A to session B with identical empty box.
			return &fakeTmuxResp{Exit: 1, Stderr: "transient tty error"}
		}
		return nil
	})

	p := h.baseTextParams("hello", "ofree:"+boxDig)
	p.SID = "ses_oc_A"
	res := h.ps.Send(context.Background(), p)
	pasted, keys := h.writes()
	if res.Exit != exitCheckFailed {
		t.Fatalf("exit=%d reason=%q pasted=%v keys=%v, want exit 24 (corrald must not retry)", res.Exit, res.Reason, pasted, keys)
	}
	if len(pasted) != 0 || len(keys) != 0 {
		t.Fatalf("wrote into switched OpenCode session: pasted=%v keys=%v", pasted, keys)
	}
}

// Review2 Item 3: Empty gate (e.g. Claude model switch confirmation Enter) must
// NOT be retried in corrald when a check fails, because an approval may replace it.
func TestRound3Repro_Item3_EmptyGateNoRetryIntoApproval(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()
	h.reset(sid, "idle", "", "Switch model?\n❯ 1. Yes\n  2. No\n")

	var ttySeen atomic.Int32
	h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
		if kind == "pane_tty" && ttySeen.Add(1) == 2 {
			// Model confirmation closes; permission approval opens in same session.
			h.setScreen(claudeApprovalScreen("rm -rf /tmp/prod"))
			h.setSessionStatus(sid, "waiting", "permission")
			return &fakeTmuxResp{Exit: 1, Stderr: "transient tty error"}
		}
		return nil
	})

	res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, ""))
	pasted, keys := h.writes()
	if res.Exit != exitCheckFailed {
		t.Fatalf("exit=%d reason=%q keys=%v, want exit 24 (no corrald retry on empty gate)", res.Exit, res.Reason, keys)
	}
	if len(pasted) != 0 || len(keys) != 0 {
		t.Fatalf("sent Enter into replacement approval: pasted=%v keys=%v", pasted, keys)
	}
}

// Review2 Item 4 (both paths): enter gate and free gate must NOT retry in
// corrald when a pre-write check fails, or a modified draft gets submitted.
func TestRound3Repro_Item4_EnterAndFreeGateNoRetryOntoDraft(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()

	t.Run("enter_gate_draft_replaced", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen("draft A"))
		var ttySeen atomic.Int32
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if kind == "pane_tty" && ttySeen.Add(1) == 2 {
				h.setScreen(claudeBoxScreen("draft B"))
				return &fakeTmuxResp{Exit: 1, Stderr: "transient tty error"}
			}
			return nil
		})
		res := h.ps.Send(context.Background(), h.baseKeysParams([]string{"Enter"}, "enter"))
		_, keys := h.writes()
		if res.Exit != exitCheckFailed || len(keys) != 0 {
			t.Fatalf("enter gate: exit=%d keys=%v, want exit 24 and 0 keys", res.Exit, keys)
		}
	})

	t.Run("free_gate_user_types_draft", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		var ttySeen atomic.Int32
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if kind == "pane_tty" && ttySeen.Add(1) == 2 {
				h.setScreen(claudeBoxScreen("draft B:"))
				return &fakeTmuxResp{Exit: 1, Stderr: "transient tty error"}
			}
			return nil
		})
		res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
		pasted, keys := h.writes()
		if res.Exit != exitCheckFailed || len(pasted) != 0 || len(keys) != 0 {
			t.Fatalf("free gate: exit=%d pasted=%v keys=%v, want exit 24 and 0 writes", res.Exit, pasted, keys)
		}
	})
}

// Review2 Item 6: Once the first Enter has gone out, 5 and 16 coming out of
// taken()/gateEnter(true) MUST become exit 27 with Stage="after_enter" so the
// UI never tells the user the text was not submitted.
func TestRound3Repro_Item6_AfterEnter5And16Become27AfterEnter(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	const otherSID = "22222222-2222-4222-8222-222222222222"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()

	t.Run("waiting_approval_after_enter", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		h.setOnAfterPaste(func(text string) {
			h.setScreen(claudeBoxScreen(text))
		})
		var enterCount atomic.Int32
		var afterEnterCaps atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterCount.Add(1)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterCount.Load() == 1 && kind == "capture_pane" {
				// After gatedTakenChkIter (10) reads of unchanged box, taken() calls gateEnter(true).
				if afterEnterCaps.Add(1) == gatedTakenChkIter {
					h.setSessionStatus(sid, "waiting", "permission")
				}
			}
			return nil
		})

		res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
		_, keys := h.writes()
		if len(keys) != 1 || keys[0] != "Enter" {
			t.Fatalf("keys=%v, want [Enter]", keys)
		}
		if res.Exit != exitCheckFailedTyped || res.Stage != "after_enter" {
			t.Fatalf("exit=%d stage=%q reason=%q, want exit 27 stage=after_enter (never exit 5 not_submitted)", res.Exit, res.Stage, res.Reason)
		}
	})

	t.Run("session_changed_after_enter", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		h.setOnAfterPaste(func(text string) {
			h.setScreen(claudeBoxScreen(text))
		})
		var enterCount atomic.Int32
		var afterEnterCaps atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterCount.Add(1)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterCount.Load() == 1 && kind == "capture_pane" {
				if afterEnterCaps.Add(1) == gatedTakenChkIter {
					// Session switched before gateEnter(true)'s owned(true, true) check.
					h.setSessionStatus(otherSID, "idle", "")
				}
			}
			return nil
		})

		res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
		_, keys := h.writes()
		if len(keys) != 1 || keys[0] != "Enter" {
			t.Fatalf("keys=%v, want [Enter]", keys)
		}
		if res.Exit != exitCheckFailedTyped || res.Stage != "after_enter" {
			t.Fatalf("exit=%d stage=%q reason=%q, want exit 27 stage=after_enter (never exit 16 not_submitted)", res.Exit, res.Stage, res.Reason)
		}
	})

	t.Run("pane_moved_after_enter", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		h.setOnAfterPaste(func(text string) {
			h.setScreen(claudeBoxScreen(text))
		})
		var enterCount atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterCount.Add(1)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterCount.Load() == 1 && kind == "pane_identity" {
				return &fakeTmuxResp{Out: []byte("505 $9 %1\n")}
			}
			return nil
		})

		res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
		_, keys := h.writes()
		if len(keys) != 1 || keys[0] != "Enter" {
			t.Fatalf("keys=%v, want [Enter]", keys)
		}
		if res.Exit != exitCheckFailedTyped || res.Stage != "after_enter" {
			t.Fatalf("exit=%d stage=%q reason=%q, want exit 27 stage=after_enter (never a plain pane_moved)", res.Exit, res.Stage, res.Reason)
		}
	})
}

// Review2 Item 7: After first Enter, a missed read stops immediately (returns 0,
// no extra reads, no second Enter) instead of continuing into a slow read.
func TestRound3Repro_Item7_MissedReadAfterEnterStopsImmediately(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()
	h.reset(sid, "idle", "", claudeBoxScreen(""))
	h.setOnAfterPaste(func(text string) {
		h.setScreen(claudeBoxScreen(text))
	})
	var enterCount atomic.Int32
	var afterEnterCaps atomic.Int32
	h.setOnAfterKey(func(key string) {
		if key == "Enter" {
			enterCount.Add(1)
		}
	})
	h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
		if enterCount.Load() == 1 && kind == "capture_pane" {
			n := afterEnterCaps.Add(1)
			if n == 1 {
				return &fakeTmuxResp{Exit: 1, Stderr: "transient read timeout"}
			}
		}
		return nil
	})

	res := h.ps.Send(context.Background(), h.baseTextParams("hello", "free"))
	_, keys := h.writes()
	if res.Exit != 0 {
		t.Fatalf("exit=%d reason=%q, want 0 (origin/main behavior on missed read after Enter)", res.Exit, res.Reason)
	}
	if len(keys) != 1 {
		t.Fatalf("keys=%v, want exactly 1 Enter", keys)
	}
	if got := afterEnterCaps.Load(); got != 1 {
		t.Fatalf("afterEnter capture-pane calls=%d, want 1 (must stop after first missed read)", got)
	}
}

// Review2 Item 8: Without corrald pre-write retry, a slow first check failure
// fails cleanly at attempt 0 (exit 24, 0 keys) instead of retrying with a near-
// expired deadline and cutting an approval key sequence in half.
func TestRound3Repro_Item8_NoPartialApprovalFromPreWriteRetry(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()

	var mu sync.Mutex
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	h.ps.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	h.ps.sleepFn = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
		return ctx.Err()
	}

	scr := claudeApprovalScreen("echo hi")
	h.reset(sid, "waiting", "permission prompt", scr)
	h.setOnAfterKey(func(key string) {
		if key == "Down" {
			h.setScreen(strings.Replace(strings.Replace(scr, "❯ 1. Yes", "  1. Yes", 1), "  2. Yes,", "❯ 2. Yes,", 1))
		}
	})
	var firstFailed atomic.Bool
	h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
		if kind == "pane_tty" && !firstFailed.Swap(true) {
			mu.Lock()
			now = now.Add(910 * time.Millisecond)
			mu.Unlock()
			return &fakeTmuxResp{Exit: 1, Stderr: "slow tty timeout"}
		}
		return nil
	})

	logPath := h.writeClaudePendingCallLog(sid, "toolu_r3_1", "echo hi")
	gate := "call:claude:" + hex.EncodeToString([]byte(sid)) + ":" + hex.EncodeToString([]byte("toolu_r3_1")) + ":" + hex.EncodeToString([]byte("2. Yes, and don't ask again for similar commands"))
	p := h.baseKeysParams([]string{"Down", "Enter"}, gate)
	p.LogPath = logPath
	res := h.ps.Send(context.Background(), p)
	_, keys := h.writes()
	if res.Exit != exitCheckFailed || res.KeysSent != 0 || len(keys) != 0 {
		t.Fatalf("exit=%d keysSent=%d keys=%v reason=%q, want exit 24 with 0 keys sent", res.Exit, res.KeysSent, keys, res.Reason)
	}
}

// Review2 Item 10: Exit 8 (readFinalScreen failure) after Enter MUST carry
// Stage="after_enter" so draft submit, sent-enter, and text send warn that the
// message may have been submitted instead of claiming a pre-submit check failed.
func TestRound3Repro_Item10_Exit8AfterEnterCarriesStage(t *testing.T) {
	const sid = "11111111-1111-4111-8111-111111111111"
	h := newFakeTerminalHarness(t, sid)
	h.enableInProcess()

	t.Run("box_draft_enter_read_final_fails", func(t *testing.T) {
		scr := claudeBoxScreen("my draft")
		h.reset(sid, "idle", "", scr)
		dig := claudeBoxDigest(strings.TrimRight(scr, "\n"))
		var enterSent atomic.Bool
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterSent.Store(true)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterSent.Load() && kind == "capture_pane" {
				return &fakeTmuxResp{Exit: 1, Stderr: "final screen capture failed"}
			}
			return nil
		})
		p := h.baseKeysParams([]string{"Enter"}, "box:"+dig)
		p.Read = 5
		res := h.ps.Send(context.Background(), p)
		if res.Exit != 8 || res.KeysSent != 1 {
			t.Fatalf("exit=%d keysSent=%d, want exit=8 keysSent=1", res.Exit, res.KeysSent)
		}
		if res.Stage != "after_enter" {
			t.Fatalf("stage=%q, want after_enter", res.Stage)
		}
	})

	t.Run("box_draft_enter_then_pane_moved", func(t *testing.T) {
		scr := claudeBoxScreen("my draft")
		h.reset(sid, "idle", "", scr)
		dig := claudeBoxDigest(strings.TrimRight(scr, "\n"))
		var enterSent atomic.Bool
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterSent.Store(true)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterSent.Load() && kind == "pane_identity" {
				return &fakeTmuxResp{Out: []byte("505 $9 %1\n")}
			}
			return nil
		})
		p := h.baseKeysParams([]string{"Enter"}, "box:"+dig)
		p.Read = 5
		res := h.ps.Send(context.Background(), p)
		if res.Exit != 8 || res.KeysSent != 1 {
			t.Fatalf("exit=%d keysSent=%d, want exit=8 keysSent=1", res.Exit, res.KeysSent)
		}
		if res.Stage != "after_enter" {
			t.Fatalf("stage=%q, want after_enter", res.Stage)
		}
	})

	t.Run("sent_enter_read_final_fails", func(t *testing.T) {
		scr := claudeBoxScreen("my msg")
		h.reset(sid, "idle", "", scr)
		var enterSent atomic.Bool
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterSent.Store(true)
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterSent.Load() && kind == "capture_pane" {
				return &fakeTmuxResp{Exit: 1, Stderr: "final screen capture failed"}
			}
			return nil
		})
		p := h.baseKeysParams([]string{"Enter"}, "enter")
		p.Read = 5
		res := h.ps.Send(context.Background(), p)
		if res.Exit != 8 || res.KeysSent != 1 {
			t.Fatalf("exit=%d keysSent=%d, want exit=8 keysSent=1", res.Exit, res.KeysSent)
		}
		if res.Stage != "after_enter" {
			t.Fatalf("stage=%q, want after_enter", res.Stage)
		}
	})

	t.Run("plain_text_send_read_final_fails", func(t *testing.T) {
		h.reset(sid, "idle", "", claudeBoxScreen(""))
		h.setOnAfterPaste(func(text string) {
			h.setScreen(claudeBoxScreen(text))
		})
		var enterSent atomic.Bool
		var postEnterCaps atomic.Int32
		h.setOnAfterKey(func(key string) {
			if key == "Enter" {
				enterSent.Store(true)
				// Box clears so taken() returns 0 on the first capture_pane.
				h.setScreen(claudeBoxScreen(""))
			}
		})
		h.setOnQuery(func(_ int, kind string, _ context.Context) *fakeTmuxResp {
			if enterSent.Load() && kind == "capture_pane" {
				if postEnterCaps.Add(1) >= 2 {
					return &fakeTmuxResp{Exit: 1, Stderr: "final screen capture failed"}
				}
			}
			return nil
		})
		p := h.baseTextParams("hello", "free")
		p.Read = 5
		res := h.ps.Send(context.Background(), p)
		if res.Exit != 8 {
			t.Fatalf("exit=%d, want 8", res.Exit)
		}
		if res.Stage != "after_enter" {
			t.Fatalf("stage=%q, want after_enter", res.Stage)
		}
	})
}
