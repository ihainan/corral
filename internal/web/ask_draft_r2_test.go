package web

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ihainan/corral/internal/corrald/proto"
)

func makeClaudeAskDraftScreen(cursorOnOwn bool, draft string) string {
	c1, c3 := "  ", "❯ "
	if !cursorOnOwn {
		c1, c3 = "❯ ", "  "
	}
	return strings.Join([]string{
		"────────────────────────────────────────────────────────────────────────────────",
		" ☐ Members",
		"",
		"│ Once enabled, how far may ordinary members go?",
		"",
		c1 + "1. none (Recommended)",
		"     Only the owner can create scheduled tasks.",
		"  2. propose",
		"     Members may propose; the owner confirms with a code.",
		c3 + "3. " + draft,
		"────────────────────────────────────────────────────────────────────────────────",
		"  4. Chat about this",
		"",
		"Enter to select · ↑/↓ to navigate · ctrl+g to edit in Vim · Esc to cancel",
	}, "\n")
}

func makeClaudeAskLogEntry(id string) string {
	return fmt.Sprintf(`{"type":"assistant","cwd":"/repo","message":{"content":[{"type":"tool_use","id":%q,"name":"AskUserQuestion","input":{"questions":[{"header":"Members","question":"Once enabled, how far may ordinary members go?","multiSelect":false,"options":[{"label":"none (Recommended)","description":"Only the owner can create scheduled tasks."},{"label":"propose","description":"Members may propose; the owner confirms with a code."}]}]}}]}}`+"\n", id)
}

func TestReplyAskDraftFillWithInstanceIDOnSSH(t *testing.T) {
	scr := makeClaudeAskDraftScreen(true, "Type something.")

	t.Run("matching_instance_id_succeeds", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, scr, makeClaudeAskLogEntry("toolu_ask_fill_1"))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_ask_fill_1" {
			t.Fatalf("screen instance_id = %q, want toolu_ask_fill_1", instID)
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["fill"] = true
		p["text"] = "allow admins only"
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("fill status = %d body=%v, want 200 OK", st, resp)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
	})

	t.Run("mismatched_instance_id_refuses_with_zero_sends", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, scr, makeClaudeAskLogEntry("toolu_ask_fill_old"))
		digest, instID, _ := f.readScreen(t)
		if instID != "toolu_ask_fill_old" {
			t.Fatalf("screen instance_id = %q, want toolu_ask_fill_old", instID)
		}
		// Prompt replaced by a new AskUserQuestion instance before fill arrives.
		f.mu.Lock()
		f.logFn = func() string { return makeClaudeAskLogEntry("toolu_ask_fill_new") }
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["fill"] = true
		p["text"] = "allow admins only"
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "instance_changed" {
			t.Fatalf("fill with stale instance_id = %d body=%v, want 409 instance_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
		}
	})

	t.Run("legacy_fill_without_instance_id_still_works", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, scr, makeClaudeAskLogEntry("toolu_ask_fill_legacy"))
		digest, _, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["fill"] = true
		p["text"] = "legacy text"
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != errCodeApprovalTerminalOnly {
			t.Fatalf("fill without instance_id = %d body=%v, want 409 %s", st, resp, errCodeApprovalTerminalOnly)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
		}
	})
}

func TestReplyAskDraftSSHCtrlUVerifiesCursorAndInstance(t *testing.T) {
	onDraft := makeClaudeAskDraftScreen(true, "draft text")
	offDraft := makeClaudeAskDraftScreen(false, "draft text")

	t.Run("cursor_on_own_row_succeeds", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, onDraft, makeClaudeAskLogEntry("toolu_ctrlu_ok"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("ctrl+u on draft row status = %d body=%v, want 200 OK", st, resp)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
	})

	t.Run("cursor_off_own_row_refuses_with_zero_sends", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, offDraft, makeClaudeAskLogEntry("toolu_ctrlu_off"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "state_changed" {
			t.Fatalf("ctrl+u off own row status = %d body=%v, want 409 state_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
		}
	})

	t.Run("cursor_moves_off_own_row_before_final_send_refuses_with_zero_sends", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, onDraft, makeClaudeAskLogEntry("toolu_ctrlu_race"))
		digest, instID, _ := f.readScreen(t)
		var reads atomic.Int32
		f.mu.Lock()
		f.liveScreenFn = func() string {
			if reads.Add(1) == 1 {
				return onDraft
			}
			return offDraft
		}
		f.mu.Unlock()

		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict {
			t.Fatalf("ctrl+u race status = %d body=%v, want 409", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
		}
	})
}

func TestReplyAskDraftCorraldOwnDraftFeatureGate(t *testing.T) {
	onDraft := makeClaudeAskDraftScreen(true, "draft text")
	noDraftOpt1 := makeClaudeAskDraftScreen(false, "Type something.")

	oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != "reply_own_draft" {
			oldFeatures = append(oldFeatures, feat)
		}
	}

	t.Run("old_corrald_flags_screen_and_refuses_ctrl_u_without_sending", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, oldFeatures, onDraft, makeClaudeAskLogEntry("toolu_old_corrald"))
		digest, instID, body := f.readScreen(t)
		if outdated, _ := body["own_draft_corrald_outdated"].(bool); !outdated {
			t.Fatalf("old corrald screen own_draft_corrald_outdated = %v, want true (body=%v)", body["own_draft_corrald_outdated"], body)
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+u"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || extra["detail"] != "own_draft_corrald_outdated" {
			t.Fatalf("old corrald ctrl+u status = %d body=%v, want 409 detail=own_draft_corrald_outdated", st, resp)
		}
		if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 0 {
			t.Fatalf("old corrald ctrl+u sent pane=%d ssh=%d, want 0/0", f.paneSendCalls.Load(), f.sshSendCalls.Load())
		}
	})

	t.Run("old_corrald_without_draft_normal_enter_still_works", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, oldFeatures, noDraftOpt1, makeClaudeAskLogEntry("toolu_old_corrald_nodraft"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("old corrald normal enter status = %d body=%v, want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 1 {
			t.Fatalf("old corrald normal enter paneSendCalls = %d, want 1", f.paneSendCalls.Load())
		}
	})

	t.Run("new_corrald_advertises_feature_and_allows_ctrl_u", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), onDraft, makeClaudeAskLogEntry("toolu_new_corrald"))
		digest, instID, body := f.readScreen(t)
		if outdated, _ := body["own_draft_corrald_outdated"].(bool); outdated {
			t.Fatalf("new corrald screen own_draft_corrald_outdated = true, want false/omitted")
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("new corrald ctrl+u status = %d body=%v, want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 1 {
			t.Fatalf("new corrald ctrl+u paneSendCalls = %d, want 1", f.paneSendCalls.Load())
		}
	})
}

func TestReplyAskDraftSingleCtrlUPerRequest(t *testing.T) {
	onDraft := makeClaudeAskDraftScreen(true, "draft text")
	offDraft := makeClaudeAskDraftScreen(false, "draft text")

	oldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat != "reply_own_draft" {
			oldFeatures = append(oldFeatures, feat)
		}
	}

	t.Run("ssh_ctrl_e_plus_single_ctrl_u_on_own_row_succeeds", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, onDraft, makeClaudeAskLogEntry("toolu_r5_ssh_ok"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+e", "ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("ssh [ctrl+e, ctrl+u] status = %d body=%v, want 200 OK", st, resp)
		}
		if f.sshSendCalls.Load() != 1 {
			t.Fatalf("sshSendCalls = %d, want 1", f.sshSendCalls.Load())
		}
	})

	t.Run("ssh_ctrl_e_plus_single_ctrl_u_off_own_row_refuses_with_zero_sends", func(t *testing.T) {
		f := newSSHFallbackReplyFixture(t, false, offDraft, makeClaudeAskLogEntry("toolu_r5_ssh_off"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+e", "ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusConflict || resp["error"] != "state_changed" {
			t.Fatalf("ssh [ctrl+e, ctrl+u] off own row status = %d body=%v, want 409 state_changed", st, resp)
		}
		if f.sshSendCalls.Load() != 0 {
			t.Fatalf("sshSendCalls = %d, want 0", f.sshSendCalls.Load())
		}
	})

	t.Run("multi_ctrl_u_and_standalone_ctrl_e_rejected_as_bad_request", func(t *testing.T) {
		for _, badKeys := range [][]string{
			{"ctrl+e"},
			{"ctrl+u", "ctrl+u"},
			{"ctrl+e", "ctrl+u", "ctrl+u"},
			{"ctrl+e", "ctrl+u", "enter"},
		} {
			f := newSSHFallbackReplyFixture(t, false, onDraft, makeClaudeAskLogEntry("toolu_r5_bad_keys"))
			digest, instID, _ := f.readScreen(t)
			p := f.basePayload()
			p["digest"] = digest
			p["instance_id"] = instID
			p["keys"] = badKeys
			st, resp := f.call("reply", p)
			if st != http.StatusBadRequest {
				t.Fatalf("keys=%v status = %d body=%v, want 400 bad_request", badKeys, st, resp)
			}
			if f.sshSendCalls.Load() != 0 {
				t.Fatalf("keys=%v sshSendCalls = %d, want 0", badKeys, f.sshSendCalls.Load())
			}
		}
	})

	t.Run("old_corrald_refuses_ctrl_e_and_ctrl_u_without_sending", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, oldFeatures, onDraft, makeClaudeAskLogEntry("toolu_r5_old_corrald"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+e", "ctrl+u"}
		st, resp := f.call("reply", p)
		extra, _ := resp["extra"].(map[string]any)
		if st != http.StatusConflict || extra["detail"] != "own_draft_corrald_outdated" {
			t.Fatalf("old corrald [ctrl+e, ctrl+u] status = %d body=%v, want 409 own_draft_corrald_outdated", st, resp)
		}
		if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 0 {
			t.Fatalf("old corrald sent pane=%d ssh=%d, want 0/0", f.paneSendCalls.Load(), f.sshSendCalls.Load())
		}
	})

	t.Run("new_corrald_accepts_ctrl_e_plus_single_ctrl_u_only", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, proto.DefaultFeatures(), onDraft, makeClaudeAskLogEntry("toolu_r5_new_corrald"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"ctrl+e", "ctrl+u"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("new corrald [ctrl+e, ctrl+u] status = %d body=%v, want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 1 {
			t.Fatalf("paneSendCalls = %d, want 1", f.paneSendCalls.Load())
		}
		f.mu.Lock()
		gotKeys := append([]string(nil), f.lastPaneSend.Keys...)
		f.mu.Unlock()
		if len(gotKeys) != 2 || gotKeys[0] != "C-e" || gotKeys[1] != "C-u" {
			t.Fatalf("corrald pane.send keys = %v, want [C-e C-u]", gotKeys)
		}
	})
}

func TestReplyAskDraftOldSemanticCorraldDisablesDraftQuestions(t *testing.T) {
	onDraft := makeClaudeAskDraftScreen(true, "draft text")
	offDraft := makeClaudeAskDraftScreen(false, "draft text")
	noDraftOpt1 := makeClaudeAskDraftScreen(false, "Type something.")

	semOldFeatures := make([]string, 0, len(proto.DefaultFeatures())+1)
	nonSemOldFeatures := make([]string, 0, len(proto.DefaultFeatures()))
	for _, feat := range proto.DefaultFeatures() {
		if feat == proto.FeatureReplyOwnDraft || feat == proto.FeatureCallIDStrictGate || feat == proto.FeatureCallIDSendGate {
			continue
		}
		semOldFeatures = append(semOldFeatures, feat)
		nonSemOldFeatures = append(nonSemOldFeatures, feat)
	}
	semOldFeatures = append(semOldFeatures, proto.FeatureReplySemanticGate)

	t.Run("sem_old_corrald_with_draft_flags_sem_outdated_and_refuses_normal_option_reply", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, semOldFeatures, offDraft, makeClaudeAskLogEntry("toolu_r5_sem_old_draft"))
		digest, instID, body := f.readScreen(t)
		if outdated, _ := body["own_draft_corrald_outdated"].(bool); !outdated {
			t.Fatalf("own_draft_corrald_outdated = %v, want true", body["own_draft_corrald_outdated"])
		}
		if semOutdated, _ := body["own_draft_corrald_sem_outdated"].(bool); !semOutdated {
			t.Fatalf("own_draft_corrald_sem_outdated = %v, want true", body["own_draft_corrald_sem_outdated"])
		}
		// Draft-clear keys on old corrald lacking FeatureReplyOwnDraft MUST still be refused.
		pClear := f.basePayload()
		pClear["digest"] = digest
		pClear["instance_id"] = instID
		pClear["keys"] = []string{"ctrl+u"}
		stClear, respClear := f.call("reply", pClear)
		extraClear, _ := respClear["extra"].(map[string]any)
		if stClear != http.StatusConflict || extraClear["detail"] != "own_draft_corrald_outdated" {
			t.Fatalf("old semantic corrald ctrl+u = %d body=%v, want 409 detail=own_draft_corrald_outdated", stClear, respClear)
		}
		// Normal option enter bypasses old sem: corrald via verified V2 SSH fallback (0 paneSend).
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("old semantic corrald normal enter via V2 SSH fallback = %d body=%v, want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 1 {
			t.Fatalf("old semantic corrald normal enter sent pane=%d ssh=%d, want 0/1", f.paneSendCalls.Load(), f.sshSendCalls.Load())
		}
	})

	t.Run("sem_old_corrald_without_draft_allows_normal_option_reply", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, semOldFeatures, noDraftOpt1, makeClaudeAskLogEntry("toolu_r5_sem_old_nodraft"))
		digest, instID, _ := f.readScreen(t)
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("old semantic corrald without draft enter status = %d body=%v, want 200 OK", st, resp)
		}
		if f.paneSendCalls.Load() != 0 || f.sshSendCalls.Load() != 1 {
			t.Fatalf("old semantic corrald without draft calls: pane=%d ssh=%d, want 0/1 via V2 SSH fallback", f.paneSendCalls.Load(), f.sshSendCalls.Load())
		}
	})

	t.Run("non_sem_old_corrald_with_draft_keeps_normal_option_working", func(t *testing.T) {
		f := newSSHFallbackReplyFixtureWithFeatures(t, true, nonSemOldFeatures, offDraft, makeClaudeAskLogEntry("toolu_r5_nonsem_old_draft"))
		digest, instID, body := f.readScreen(t)
		if outdated, _ := body["own_draft_corrald_outdated"].(bool); !outdated {
			t.Fatalf("own_draft_corrald_outdated = %v, want true", body["own_draft_corrald_outdated"])
		}
		if semOutdated, _ := body["own_draft_corrald_sem_outdated"].(bool); semOutdated {
			t.Fatalf("non-semantic old corrald must NOT set own_draft_corrald_sem_outdated=true")
		}
		p := f.basePayload()
		p["digest"] = digest
		p["instance_id"] = instID
		p["keys"] = []string{"enter"}
		st, resp := f.call("reply", p)
		if st != http.StatusOK {
			t.Fatalf("non-semantic old corrald normal enter with draft status = %d body=%v, want 200 OK", st, resp)
		}
		_ = onDraft
	})
}
