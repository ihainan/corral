package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
	"golang.org/x/crypto/ssh"
)

func TestCmdProberNativeSubsOfFiltersEndedAndFreshness(t *testing.T) {
	now := time.Now()
	p := newCmdSubProber(nil)
	sid := "11111111-2222-4333-8444-555555555500"
	liveSub := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1"
	endedSub := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2"

	p.mu.Lock()
	p.at = now
	p.working["w1:p1"] = cmdPane{session: sid, aliases: []string{sid}, told: now}
	p.subs = map[string][]bgAgent{
		sid: {
			{ID: liveSub, What: "Multi-Protocol Core & Migration", Since: now.Add(-10 * time.Minute).UnixMilli()},
			{ID: endedSub, What: "Finished Subagent", Since: now.Add(-15 * time.Minute).UnixMilli()},
		},
	}
	p.endedSubs = map[string]map[string]int64{
		sid: {
			strings.ToUpper(endedSub): now.Add(-1 * time.Minute).Unix(),
		},
	}
	p.mu.Unlock()

	got := p.nativeSubsOf("w1:p1", sid)
	if len(got) != 1 || got[0].ID != liveSub {
		t.Fatalf("nativeSubsOf(w1:p1) = %+v, want only %s", got, liveSub)
	}

	// Fallback by session when pane is not registered in working/ended (e.g. legacy single-pane tmux).
	gotFallback := p.nativeSubsOf("", strings.ToUpper(sid))
	if len(gotFallback) != 1 || gotFallback[0].ID != liveSub {
		t.Fatalf("nativeSubsOf('', upper sid) = %+v, want only %s", gotFallback, liveSub)
	}

	// Stale scan beyond kept TTL returns nil.
	p.mu.Lock()
	p.at = now.Add(-cmdKept - time.Minute)
	p.mu.Unlock()
	if stale := p.nativeSubsOf("w1:p1", sid); len(stale) != 0 {
		t.Fatalf("expected nil when scan is stale, got %+v", stale)
	}
}

func TestAgyScreenIdleBoxStateClassifier(t *testing.T) {
	rule80 := strings.Repeat("─", 80)
	rule36 := strings.Repeat("─", 36)

	cases := []struct {
		name      string
		screen    string
		cols      int
		wantIdle  bool
		wantInter bool
	}{
		{
			name: "idle_box_with_interrupt_notice",
			screen: strings.Join([]string{
				"● Ran command go test ./...",
				"✓ Completed step 1",
				rule80,
				"  ⎿  Interrupted · What should Antigravity CLI do instead?",
				"> ",
				rule80,
				"  auto · Gemini Carbon (High) · high · ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: true,
		},
		{
			name: "idle_box_with_wrapped_36col_interrupt_notice_and_pcols",
			screen: "CORRAL_PCOLS=36\n" + strings.Join([]string{
				rule36,
				"  ⎿  Interrupted · What should",
				"     Antigravity CLI do instead?",
				"> ",
				rule36,
				"  ? for shortcuts",
			}, "\n"),
			cols:      0,
			wantIdle:  true,
			wantInter: true,
		},
		{
			name: "idle_box_with_short_interrupted_notice_and_bg_subagent_footer",
			screen: strings.Join([]string{
				"• Check status",
				"● Checked everything.",
				rule80,
				"  ⎿  Interrupted",
				"> ",
				rule80,
				"  auto · Gemini Carbon (High) · high · 1 background task · /tasks",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: true,
		},
		{
			name: "plain_idle_box_without_interrupt_notice",
			screen: strings.Join([]string{
				"• Summarize the repo",
				"● All done, tests passed.",
				"✓ 42 tests passed",
				"✗ 0 failed",
				rule80,
				"> ",
				rule80,
				"  auto · Gemini Carbon (High) · high · 1 subagent · /agents",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "historical_interrupt_above_box_not_counted_as_current_interrupt",
			screen: strings.Join([]string{
				"  ⎿  Interrupted · What should Antigravity CLI do instead?",
				"• Next prompt",
				"● Finished next prompt.",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "working_box_with_esc_to_cancel",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"  esc to cancel · auto · Gemini Carbon (High)",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_spinner_above",
			screen: strings.Join([]string{
				"⠋ Thinking about architecture...",
				rule80,
				"> ",
				rule80,
				"  auto · Gemini Carbon (High)",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_narrow_circle_running_without_esc_to_cancel",
			screen: strings.Join([]string{
				"○ Running (sleep 60)",
				rule36,
				"> ",
				rule36,
				"  auto · Gemini Carbon",
			}, "\n"),
			cols:      36,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_plain_thinking_above",
			screen: strings.Join([]string{
				"Thinking...",
				rule80,
				"> ",
				rule80,
				"  auto · Gemini Carbon (High)",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_standalone_working_timer_above",
			screen: strings.Join([]string{
				"  Working... (14s)",
				rule80,
				"> ",
				rule80,
				"  auto · Gemini Carbon (High)",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "idle_box_with_active_items_footer_background_task",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"  ○ [00:14] Running tests",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "interrupted_box_with_active_items_in_progress_and_queued_footer",
			screen: strings.Join([]string{
				"● Ran go test ./...",
				rule80,
				"  ⎿  Interrupted · What should Antigravity CLI do instead?",
				"> ",
				rule80,
				"· 4 background tasks",
				"● [00:10] task-1 working",
				"◐ [00:06] task-5 in progress",
				"○ [00:04] task-7 queued",
				"▸ [00:02] task-9 working",
				"  auto · Gemini Carbon (High) · high · ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: true,
		},
		{
			name: "working_box_with_braille_spinner_in_footer",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"  ⠋ Working on task...",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_active_items_AND_esc_to_cancel_in_footer",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"◐ [00:06] task-5 in progress",
				"  esc to cancel · auto · Gemini Carbon",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_queued_active_footer",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"  Press ↑ to edit queued messages · Alt+M to send immediately",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_unpaused_queued_alt_m_above",
			screen: strings.Join([]string{
				"▸ queued follow-up (alt+m to send immediately)",
				rule80,
				"> ",
				rule80,
				"  press ↑ to edit queued messages",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "working_box_with_unpaused_queued_footer_only",
			screen: strings.Join([]string{
				rule80,
				"> ",
				rule80,
				"  press ↑ to edit queued messages",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "idle_box_with_paused_queued_messages_and_running_word",
			screen: strings.Join([]string{
				"Queued messages are paused",
				"▸ check why job is running",
				rule80,
				"> ",
				rule80,
				"  press ↑ to edit queued messages",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "idle_box_with_historical_running_above_completed_bullet",
			screen: strings.Join([]string{
				"○ Running (old-cmd)",
				"⠋ Thinking...",
				"● Ran (python3 -c \"print('ok')\")",
				"  ok",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "idle_box_with_historical_spinner_above_completed_step_bullet",
			screen: strings.Join([]string{
				"⠋ Thinking...",
				"• Ran command go test",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "idle_box_with_collapsed_thought_header",
			screen: strings.Join([]string{
				"▸ Thought for 8s",
				"▸ Thought for 8s, 695 tokens",
				"Here is the summary.",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "idle_box_with_indented_assistant_prose",
			screen: strings.Join([]string{
				"Summary of checks:",
				"  running tests for 3 channels...",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  true,
			wantInter: false,
		},
		{
			name: "picker_open_in_footer_not_idle_box",
			screen: strings.Join([]string{
				rule80,
				"> /model",
				rule80,
				"  ↑/↓ Navigate · Enter Select · Esc to close",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "search_mode_colon_chevron_not_idle_box",
			screen: strings.Join([]string{
				rule80,
				": search",
				rule80,
				"  reverse-i-search",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
		{
			name: "subagent_approval_above_box_not_idle_box",
			screen: strings.Join([]string{
				"Subagent \"Worker\" is requesting permission for: run_command",
				"Run this command?",
				"› 1. Allow once",
				"  2. Deny",
				"Enter confirm · Esc cancel",
				rule80,
				"> ",
				rule80,
				"  ? for shortcuts",
			}, "\n"),
			cols:      80,
			wantIdle:  false,
			wantInter: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotIdle, gotInter := agyScreenIdleBoxState(tc.screen, tc.cols)
			if gotIdle != tc.wantIdle || gotInter != tc.wantInter {
				t.Fatalf("agyScreenIdleBoxState() = (%v, %v), want (%v, %v)", gotIdle, gotInter, tc.wantIdle, tc.wantInter)
			}
		})
	}
}

func TestAgyStopExit10AlreadyStoppedVsRealDialog(t *testing.T) {
	rule := strings.Repeat("─", 80)
	sid := "11111111-1111-4111-8111-111111111111"
	logPath := "/home/dev/.gemini/antigravity-cli/brain/" + sid + "/.system_generated/logs/transcript_full.jsonl"
	busyLog := []byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Check hub</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60"}}]}`,
	}, "\n") + "\n")

	setupStopEnv := func(t *testing.T, screen string) (*harness, *client, string, *convoState, *convo.Agy) {
		t.Helper()
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setScreen(screen)
		hd.setRecent(screen)
		hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID:              "w1:p1",
				ShellPID:            50,
				ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy"}},
			},
		}
		locateOut := convoRec(
			"pid=501", "start=601", "fg=1", "procstart=601", "sid="+sid,
			"log="+logPath,
			"anc=50:zsh,40:herdr,", "agent=agy",
			"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
		)
		sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "'astop'") {
				return sshExecReply("", 10)
			}
			if strings.Contains(cmd, "CORRAL_PCOLS=") {
				return sshExecReply("CORRAL_PCOLS=80\n"+screen, 0)
			}
			if strings.Contains(cmd, "corral 'herdr'") {
				return sshExecReply(locateOut, 0)
			}
			return nil
		})
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, sessID)
		if err != nil {
			t.Fatal(err)
		}
		st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		ag := convo.NewAgy()
		ag.Feed(busyLog)
		st.agent = "agy"
		st.sid = sid
		st.log = logPath
		st.parser = ag
		st.status = ag.Status()
		st.bind = &convoBind{
			Pane:    "w1:p1",
			PID:     501,
			Start:   601,
			Session: sid,
			Agent:   "agy",
		}
		st.mu.Unlock()
		return h, admin, sessID, st, ag
	}

	t.Run("already_stopped_with_interrupt_notice_returns_200_and_reconciles", func(t *testing.T) {
		interruptedScreen := strings.Join([]string{
			"● Ran sleep 60",
			rule,
			"  ⎿  Interrupted · What should Antigravity CLI do instead?",
			"> ",
			rule,
			"  auto · Gemini Carbon (High) · high · ? for shortcuts",
		}, "\n")

		_, admin, sessID, st, ag := setupStopEnv(t, interruptedScreen)

		res := admin.do("POST", "/api/sessions/"+sessID+"/conversation/interrupt", map[string]any{
			"pane":    "w1:p1",
			"pid":     501,
			"start":   601,
			"session": sid,
		})
		if res.Status != http.StatusOK {
			t.Fatalf("POST /conversation/interrupt on already-stopped pane: status=%d body=%s, want 200", res.Status, string(res.Body))
		}
		body := res.json()
		if body["ok"] != true || body["already_stopped"] != true {
			t.Fatalf("unexpected response body: %v", body)
		}
		st.mu.Lock()
		gotStatus := st.status
		gotEntries := ag.Since(0)
		st.mu.Unlock()
		if gotStatus != "idle" {
			t.Fatalf("st.status after already_stopped = %q, want idle", gotStatus)
		}
		foundInt := false
		for _, e := range gotEntries {
			if e.Role == convo.RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
				foundInt = true
			}
		}
		if !foundInt {
			t.Fatalf("expected [Request interrupted by user] appended to parser entries, got %+v", gotEntries)
		}
	})

	t.Run("real_picker_open_preserves_409_dialog_open", func(t *testing.T) {
		pickerScreen := strings.Join([]string{
			"Select Model",
			"  › 1. Gemini Carbon (High)",
			"    2. Gemini Neon (High)",
			"  ↑/↓ Navigate · Enter Select · Esc to close",
		}, "\n")

		_, admin, sessID, _, _ := setupStopEnv(t, pickerScreen)

		res := admin.do("POST", "/api/sessions/"+sessID+"/conversation/interrupt", map[string]any{
			"pane":    "w1:p1",
			"pid":     501,
			"start":   601,
			"session": sid,
		})
		if res.Status != http.StatusConflict {
			t.Fatalf("POST /conversation/interrupt with picker open: status=%d body=%s, want 409", res.Status, string(res.Body))
		}
		if code := res.code(); code != "dialog_open" {
			t.Fatalf("error code = %q, want dialog_open (body=%s)", code, string(res.Body))
		}
	})

	setupRealFileStopEnv := func(t *testing.T, screen string, initial []byte, appended []byte) (*client, string, *convoState, *convo.Agy) {
		t.Helper()
		dir := t.TempDir()
		realLog := filepath.Join(dir, "transcript_full.jsonl")
		if err := os.WriteFile(realLog, initial, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(realLog)
		if err != nil {
			t.Fatal(err)
		}
		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setScreen(screen)
		hd.setRecent(screen)
		hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID:              "w1:p1",
				ShellPID:            50,
				ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy"}},
			},
		}
		locateOut := convoRec(
			"pid=501", "start=601", "fg=1", "procstart=601", "sid="+sid,
			"log="+realLog,
			"anc=50:zsh,40:herdr,", "agent=agy",
			"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
		)
		sessID := herdrExecEnv(t, h, admin, hd, dir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "'astop'") {
				// Simulate transcript_full.jsonl flushing while/before astop runs.
				if len(appended) > 0 {
					f, oerr := os.OpenFile(realLog, os.O_WRONLY|os.O_APPEND, 0o600)
					if oerr == nil {
						_, _ = f.Write(appended)
						_ = f.Close()
					}
				}
				return sshExecReply("", 10)
			}
			if strings.Contains(cmd, "CORRAL_PCOLS=") {
				return sshExecReply("CORRAL_PCOLS=80\n"+screen, 0)
			}
			if strings.Contains(cmd, "corral 'herdr'") {
				return sshExecReply(locateOut, 0)
			}
			return nil
		})
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		sess, err := h.srv.terms.Get(me, sessID)
		if err != nil {
			t.Fatal(err)
		}
		st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
		st.mu.Lock()
		ag := convo.NewAgy()
		ag.Feed(initial)
		st.agent = "agy"
		st.sid = sid
		st.log = realLog
		st.gen = 1
		st.size = fi.Size()
		st.offset = fi.Size()
		st.mtime = fi.ModTime()
		st.parser = ag
		st.status = ag.Status()
		st.bind = &convoBind{
			Pane:    "w1:p1",
			PID:     501,
			Start:   601,
			Session: sid,
			Agent:   "agy",
		}
		st.mu.Unlock()
		return admin, sessID, st, ag
	}

	t.Run("already_stopped_syncs_flushed_generic_and_answer_before_reconciling", func(t *testing.T) {
		idleScreen := strings.Join([]string{
			"● All checks passed.",
			rule,
			"> ",
			rule,
			"  auto · Gemini Carbon (High) · high · ? for shortcuts",
		}, "\n")
		flushed := []byte(strings.Join([]string{
			`{"step_index":3,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:05Z","content":"build succeeded"}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:06Z","content":"All checks passed."}`,
		}, "\n") + "\n")
		admin, sessID, st, ag := setupRealFileStopEnv(t, idleScreen, busyLog, flushed)

		res := admin.do("POST", "/api/sessions/"+sessID+"/conversation/interrupt", map[string]any{
			"pane":    "w1:p1",
			"pid":     501,
			"start":   601,
			"session": sid,
		})
		if res.Status != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", res.Status, string(res.Body))
		}
		st.mu.Lock()
		gotStatus := st.status
		entries := ag.Since(0)
		st.mu.Unlock()
		if gotStatus != "idle" {
			t.Fatalf("st.status = %q, want idle", gotStatus)
		}
		var sawToolOut, sawFinalText, sawIntNote bool
		for _, e := range entries {
			if e.Role == convo.RoleNote {
				sawIntNote = true
			}
			for _, pt := range e.Parts {
				if pt.Kind == convo.KindTool && pt.Tool != nil && pt.Tool.Result == "build succeeded" && !pt.Tool.Rejected {
					sawToolOut = true
				}
				if pt.Kind == convo.KindText && pt.Text == "All checks passed." {
					sawFinalText = true
				}
			}
		}
		if !sawToolOut || !sawFinalText || sawIntNote {
			t.Fatalf("flushed sync mismatch: sawToolOut=%v sawFinalText=%v sawIntNote=%v entries=%+v", sawToolOut, sawFinalText, sawIntNote, entries)
		}
	})

	t.Run("already_stopped_refuses_to_clobber_concurrent_new_turn", func(t *testing.T) {
		interruptedScreen := strings.Join([]string{
			"● Ran sleep 60",
			rule,
			"  ⎿  Interrupted · What should Antigravity CLI do instead?",
			"> ",
			rule,
			"  auto · Gemini Carbon (High) · high · ? for shortcuts",
		}, "\n")
		newTurn := []byte(`{"step_index":3,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:10Z","content":"<USER_REQUEST>Start new turn</USER_REQUEST>"}` + "\n")
		admin, sessID, st, ag := setupRealFileStopEnv(t, interruptedScreen, busyLog, newTurn)

		res := admin.do("POST", "/api/sessions/"+sessID+"/conversation/interrupt", map[string]any{
			"pane":    "w1:p1",
			"pid":     501,
			"start":   601,
			"session": sid,
		})
		if res.Status != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", res.Status, string(res.Body))
		}
		st.mu.Lock()
		gotStatus := st.status
		maxStep := ag.MaxStep()
		entries := ag.Since(0)
		st.mu.Unlock()
		if gotStatus != "busy" || maxStep != 3 {
			t.Fatalf("concurrent new turn was clobbered: status=%q maxStep=%d, want busy/3", gotStatus, maxStep)
		}
		for _, e := range entries {
			if e.Role == convo.RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
				t.Fatalf("must not append synthetic interrupt note onto concurrent new turn: %+v", entries)
			}
		}
	})

	t.Run("already_stopped_without_pre_snapshot_does_not_clobber_concurrent_new_turn", func(t *testing.T) {
		interruptedScreen := strings.Join([]string{
			"● Ran sleep 60",
			rule,
			"  ⎿  Interrupted · What should Antigravity CLI do instead?",
			"> ",
			rule,
			"  auto · Gemini Carbon (High) · high · ? for shortcuts",
		}, "\n")
		newTurnLog := []byte(strings.Join([]string{
			`{"step_index":3,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:01:00Z","content":"<USER_REQUEST>New concurrent turn</USER_REQUEST>"}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:01:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 30"}}]}`,
		}, "\n") + "\n")

		h := newHarness(t)
		admin := h.admin()
		hd := newFakeHerdr(t)
		hd.setScreen(interruptedScreen)
		hd.setRecent(interruptedScreen)
		hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
		hd.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID:              "w1:p1",
				ShellPID:            50,
				ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy"}},
			},
		}
		locateOut := convoRec(
			"pid=501", "start=601", "fg=1", "procstart=601", "sid="+sid,
			"log="+logPath,
			"anc=50:zsh,40:herdr,", "agent=agy",
			"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hd.path,
		)
		var (
			sess    *term.Session
			raceSt  *convoState
			raceAgy *convo.Agy
		)
		sessID := herdrExecEnv(t, h, admin, hd, t.TempDir(), func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "'astop'") {
				// Simulate a concurrent GET /conversation initializing st with a brand-new
				// busy turn while runOnce(done) is executing against an older idle screen.
				stNew := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
				stNew.mu.Lock()
				agNew := convo.NewAgy()
				agNew.Feed(newTurnLog)
				stNew.agent = "agy"
				stNew.sid = sid
				stNew.log = logPath
				stNew.gen = 1
				stNew.parser = agNew
				stNew.status = agNew.Status()
				stNew.bind = &convoBind{
					Pane:    "w1:p1",
					PID:     501,
					Start:   601,
					Session: sid,
					Agent:   "agy",
				}
				stNew.mu.Unlock()
				raceSt = stNew
				raceAgy = agNew
				return sshExecReply("", 10)
			}
			if strings.Contains(cmd, "CORRAL_PCOLS=") {
				return sshExecReply("CORRAL_PCOLS=80\n"+interruptedScreen, 0)
			}
			if strings.Contains(cmd, "corral 'herdr'") {
				return sshExecReply(locateOut, 0)
			}
			return nil
		})
		me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
		var err error
		sess, err = h.srv.terms.Get(me, sessID)
		if err != nil {
			t.Fatal(err)
		}
		if pre := h.srv.convos.peek(convoStateKey(sess, "w1:p1")); pre != nil {
			t.Fatalf("expected no convoState before POST (hasPreAgy=false), got %+v", pre)
		}

		res := admin.do("POST", "/api/sessions/"+sessID+"/conversation/interrupt", map[string]any{
			"pane":    "w1:p1",
			"pid":     501,
			"start":   601,
			"session": sid,
		})
		if res.Status != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", res.Status, string(res.Body))
		}
		body := res.json()
		if body["ok"] != true || body["already_stopped"] != true {
			t.Fatalf("unexpected response body: %v", body)
		}
		if raceSt == nil || raceAgy == nil {
			t.Fatalf("expected astop callback to initialize concurrent convoState")
		}
		raceSt.mu.Lock()
		gotStStatus := raceSt.status
		gotAgyStatus := raceAgy.Status()
		gotMaxStep := raceAgy.MaxStep()
		entries := raceAgy.Since(0)
		raceSt.mu.Unlock()
		if gotStStatus != "busy" || gotAgyStatus != "busy" || gotMaxStep != 4 {
			t.Fatalf("missing pre-snapshot clobbered concurrent new turn: st.status=%q agy.Status=%q maxStep=%d, want busy/busy/4", gotStStatus, gotAgyStatus, gotMaxStep)
		}
		for _, e := range entries {
			if e.Role == convo.RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
				t.Fatalf("must not append synthetic interrupt note onto concurrent new turn without pre-snapshot: %+v", entries)
			}
		}
	})
}

func TestAgyReadConversationScreenStoppedSyncAndSubagentsMerge(t *testing.T) {
	rule := strings.Repeat("─", 80)
	interruptedScreen := strings.Join([]string{
		"● Running check",
		rule,
		"  ⎿  Interrupted · What should Antigravity CLI do instead?",
		"> ",
		rule,
		"  auto · Gemini Carbon (High) · high · ? for shortcuts",
	}, "\n")

	busyLog := []byte(strings.Join([]string{
		`{"step_index":1,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-24T07:00:00Z","content":"<USER_REQUEST>Run verification</USER_REQUEST>"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
	}, "\n") + "\n")

	// Verify agyWaits populates agyIdleBox + agyInterruptNotice + streak on a fresh herdr screen read.
	h, admin, hd, _, id := setupHerdrAgyEnv(t, interruptedScreen, func() []byte { return busyLog })
	hd.panes = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}
	hd.agents = []any{map[string]any{"pane_id": "w1:p1", "agent": "agy", "agent_status": "idle"}}

	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatal(err)
	}
	st := h.srv.convos.get(convoStateKey(sess, "w1:p1"))
	st.mu.Lock()
	ag := convo.NewAgy()
	ag.Feed(busyLog)
	st.parser = ag
	st.status = ag.Status()
	st.grewAt = time.Now().Add(-10 * time.Second)
	waits := h.srv.agyWaits(t.Context(), sess, st)
	if waits {
		st.mu.Unlock()
		t.Fatalf("expected waits=false on interrupted idle box")
	}
	if !st.agyIdleBox || !st.agyInterruptNotice || st.agyIdleBoxStreak != 1 {
		st.mu.Unlock()
		t.Fatalf("after 1st fresh read: idleBox=%v intNotice=%v streak=%d, want true/true/1", st.agyIdleBox, st.agyInterruptNotice, st.agyIdleBoxStreak)
	}
	// Cached read within TTL must NOT increment streak.
	_ = h.srv.agyWaits(t.Context(), sess, st)
	if st.agyIdleBoxStreak != 1 {
		st.mu.Unlock()
		t.Fatalf("cached agyWaits incremented streak to %d, want 1", st.agyIdleBoxStreak)
	}
	// Second fresh read (after TTL expiry) increments streak to 2.
	st.agyWaitAt = time.Now().Add(-convoTitleTTL - time.Second)
	_ = h.srv.agyWaits(t.Context(), sess, st)
	if st.agyIdleBoxStreak != 2 {
		st.mu.Unlock()
		t.Fatalf("2nd fresh agyWaits streak = %d, want 2", st.agyIdleBoxStreak)
	}
	st.mu.Unlock()

	// Verify apiConversationSubagents merges scrolled-out native subagents from cmdProber
	// without resurrecting explicitly ended (!Alive) subagents.
	scrolledSubID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee9"
	endedSubID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee8"
	st.mu.Lock()
	ag2 := convo.NewAgy()
	ag2.Feed([]byte(strings.Join([]string{
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-24T07:00:00Z","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Already Ended"}}]}`,
		`{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-12-24T07:00:01Z","content":"conversationId: ` + endedSubID + `"}`,
		`{"step_index":3,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-24T07:01:00Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-24T07:01:00Z sender=` + endedSubID + ` priority=MESSAGE_PRIORITY_NORMAL content=done\n</SYSTEM_MESSAGE>"}`,
	}, "\n") + "\n"))
	st.parser = ag2
	st.mu.Unlock()

	prober := newCmdSubProber(nil)
	now := time.Now()
	prober.mu.Lock()
	prober.at = now
	prober.working["w1:p1"] = cmdPane{session: st.sid, aliases: []string{st.sid}, told: now}
	prober.subs = map[string][]bgAgent{
		st.sid: {
			{ID: scrolledSubID, What: "Multi-Protocol Core & Migration", Since: now.Add(-5 * time.Minute).UnixMilli()},
			{ID: endedSubID, What: "Already Ended", Since: now.Add(-10 * time.Minute).UnixMilli()},
		},
	}
	prober.mu.Unlock()

	// Confirm nativeSubsOf returns both, and merge filter keeps scrolledSubID while skipping !Alive endedSubID.
	agySubs := ag2.Subagents()
	seen := map[string]bool{}
	for _, as := range agySubs {
		seen[strings.ToLower(as.ID)] = true
	}
	for _, ns := range prober.nativeSubsOf("w1:p1", st.sid) {
		idLow := strings.ToLower(ns.ID)
		if !convoUUID.MatchString(idLow) || seen[idLow] {
			continue
		}
		seen[idLow] = true
		agySubs = append(agySubs, convo.AgySubagent{ID: idLow, Title: ns.What, StartedUnix: ns.Since / 1000, Alive: true})
	}
	var aliveIDs []string
	for _, as := range agySubs {
		if as.Alive {
			aliveIDs = append(aliveIDs, as.ID)
		}
	}
	if len(aliveIDs) != 1 || aliveIDs[0] != scrolledSubID {
		t.Fatalf("merged alive agySubs = %+v, want only [%s]", aliveIDs, scrolledSubID)
	}

	// Verify initial-open (prevRev == 0) immediate interrupt sync when file mtime >= 1.5s,
	// vs keeping busy when file mtime < 1.5s.
	setupInitialOpenEnv := func(t *testing.T, staleAge time.Duration) (*client, string) {
		t.Helper()
		dir := t.TempDir()
		sidInit := "11111111-1111-4111-8111-111111111119"
		realLog := filepath.Join(dir, "brain", sidInit, ".system_generated", "logs", "transcript_full.jsonl")
		if err := os.MkdirAll(filepath.Dir(realLog), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(realLog, busyLog, 0o600); err != nil {
			t.Fatal(err)
		}
		hInit := newHarness(t)
		adminInit := hInit.admin()
		hdInit := newFakeHerdr(t)
		hdInit.setScreen(interruptedScreen)
		hdInit.setRecent(interruptedScreen)
		hdInit.setSnapshot(
			[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle"}},
			[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "agy", "agent_status": "idle"}},
		)
		hdInit.procInfo = map[string]herdr.PaneProcessInfoResult{
			"w1:p1": {
				PaneID:              "w1:p1",
				ShellPID:            50,
				ForegroundProcesses: []herdr.ProcessEntry{{PID: 501, Name: "agy"}},
			},
		}
		locateOut := convoRec(
			"pid=501", "start=601", "fg=1", "procstart=601", "sid="+sidInit,
			"log="+realLog,
			"anc=50:zsh,40:herdr,", "agent=agy",
			"HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH="+hdInit.path,
		)
		sessInit := herdrExecEnv(t, hInit, adminInit, hdInit, dir, func(cmd string) func(ssh.Channel) {
			if strings.Contains(cmd, "CORRAL_PCOLS=") {
				return sshExecReply("CORRAL_PCOLS=80\n"+interruptedScreen, 0)
			}
			if strings.Contains(cmd, "'tree:50:501'") || strings.Contains(cmd, "corral 'herdr'") {
				return sshExecReply(locateOut, 0)
			}
			return nil
		})
		// Stamp mtime AFTER harness startup (~0.6s). For brand-new files (staleAge == 0),
		// add +1s so SFTP v3 whole-second truncation never makes the file appear >1.5s old
		// (readConvoWithCtx clamps future mtime to time.Now()).
		var mt time.Time
		if staleAge > 0 {
			mt = time.Now().Add(-staleAge)
		} else {
			mt = time.Now().Add(time.Second)
		}
		if err := os.Chtimes(realLog, mt, mt); err != nil {
			t.Fatal(err)
		}
		return adminInit, sessInit
	}

	t.Run("initial_open_prevRev_0_syncs_stale_interrupted_log_immediately", func(t *testing.T) {
		adminInit, sessInit := setupInitialOpenEnv(t, 10*time.Second)
		res := adminInit.do("GET", "/api/sessions/"+sessInit+"/conversation?pane=w1:p1", nil)
		if res.Status != http.StatusOK {
			t.Fatalf("initial GET /conversation status=%d body=%s", res.Status, string(res.Body))
		}
		var ans convoAnswer
		if err := json.Unmarshal(res.Body, &ans); err != nil {
			t.Fatal(err)
		}
		if ans.AgentStatus != "idle" {
			t.Fatalf("initial GET agent_status = %q, want idle (body=%s)", ans.AgentStatus, string(res.Body))
		}
		foundInt := false
		for _, e := range ans.Entries {
			if e.Role == convo.RoleNote && len(e.Parts) > 0 && e.Parts[0].Text == "[Request interrupted by user]" {
				foundInt = true
			}
		}
		if !foundInt {
			t.Fatalf("initial GET missing [Request interrupted by user] entry: %+v", ans.Entries)
		}
	})

	t.Run("initial_open_prevRev_0_skips_brand_new_file_under_1500ms", func(t *testing.T) {
		adminFresh, sessFresh := setupInitialOpenEnv(t, 0)
		res := adminFresh.do("GET", "/api/sessions/"+sessFresh+"/conversation?pane=w1:p1", nil)
		if res.Status != http.StatusOK {
			t.Fatalf("fresh initial GET /conversation status=%d body=%s", res.Status, string(res.Body))
		}
		var ans convoAnswer
		if err := json.Unmarshal(res.Body, &ans); err != nil {
			t.Fatal(err)
		}
		if ans.AgentStatus != "busy" {
			t.Fatalf("fresh initial GET agent_status = %q, want busy (body=%s)", ans.AgentStatus, string(res.Body))
		}
	})

	// P2 #2: tmux BgAgentList caps nativeSubs to maxSubsShown (8) and keptCLIs
	// to maxCmdsShown (8) independently, placing nativeSubs first so 8 CLI
	// subagents never starve native subagents (matching herdr parity).
	t.Run("tmux_bg_agent_list_native_subs_not_starved_by_8_cli_subagents", func(t *testing.T) {
		nativeSubs := []bgAgent{{ID: scrolledSubID, What: "Scrolled Native Subagent"}}
		var keptCLIs []bgAgent
		for i := 0; i < maxCmdsShown+2; i++ {
			keptCLIs = append(keptCLIs, bgAgent{ID: fmt.Sprintf("cli-%d", i), What: fmt.Sprintf("CLI %d", i), Agent: "codex"})
		}
		merged := mergeTmuxBgAgentList(nativeSubs, keptCLIs)
		if len(merged) != maxCmdsShown+1 {
			t.Fatalf("len(merged) = %d, want %d", len(merged), maxCmdsShown+1)
		}
		if merged[0].ID != scrolledSubID {
			t.Fatalf("merged[0].ID = %q, want native subagent %q first", merged[0].ID, scrolledSubID)
		}

		// > maxSubsShown native subagents + > maxCmdsShown CLI subagents ->
		// capped independently to maxSubsShown + maxCmdsShown (8 native + 8 CLI = 16).
		var manyNative []bgAgent
		for i := 0; i < maxSubsShown+2; i++ {
			manyNative = append(manyNative, bgAgent{ID: fmt.Sprintf("native-%d", i), What: fmt.Sprintf("Native %d", i)})
		}
		mergedCap := mergeTmuxBgAgentList(manyNative, keptCLIs)
		wantTotal := maxSubsShown + maxCmdsShown
		if len(mergedCap) != wantTotal {
			t.Fatalf("len(mergedCap) = %d, want %d (8 native + 8 CLI)", len(mergedCap), wantTotal)
		}
		for i := 0; i < maxSubsShown; i++ {
			wantID := fmt.Sprintf("native-%d", i)
			if mergedCap[i].ID != wantID {
				t.Fatalf("mergedCap[%d].ID = %q, want %q", i, mergedCap[i].ID, wantID)
			}
		}
		for i := 0; i < maxCmdsShown; i++ {
			wantID := fmt.Sprintf("cli-%d", i)
			if mergedCap[maxSubsShown+i].ID != wantID {
				t.Fatalf("mergedCap[%d].ID = %q, want %q", maxSubsShown+i, mergedCap[maxSubsShown+i].ID, wantID)
			}
		}
	})

	// Silence unused imports if any future refactor trims direct uses.
	_ = json.Valid
	_ = httptest.NewRecorder
	_ = herdr.StatusIdle
	_ = term.Session{}
}
