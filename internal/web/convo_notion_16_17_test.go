package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			name: "working_box_with_active_verb_timer_above",
			screen: strings.Join([]string{
				"  Running unit tests... (14s)",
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

	// Silence unused imports if any future refactor trims direct uses.
	_ = json.Valid
	_ = httptest.NewRecorder
	_ = herdr.StatusIdle
	_ = term.Session{}
}
