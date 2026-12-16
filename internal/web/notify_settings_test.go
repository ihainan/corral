package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/notify"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

func TestNotifyPrefsDefaultsMatchDesign(t *testing.T) {
	p := parseNotifyPrefs("")
	if !p.NotifyNeeds || !p.NotifyFailed || !p.NotifyDone || p.NotifyDoneSound ||
		p.NotifySubagents != "needs" || p.NotifySubagentDelay != 30 || !p.NotifyBells {
		t.Fatalf("unexpected default notifyPrefs: %+v", p)
	}
	// Invalid values in stored JSON fall back to defaults.
	p2 := parseNotifyPrefs(`{"notifySubagents":"bogus","notifySubagentDelay":999}`)
	if p2.NotifySubagents != "needs" || p2.NotifySubagentDelay != 30 {
		t.Fatalf("invalid stored values did not fall back to defaults: %+v", p2)
	}
}

func TestNotifySettingsAPIValidationAndWebhookGate(t *testing.T) {
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	patch := func(seq int, set map[string]any) resp {
		return admin.do("PATCH", "/api/me/settings", map[string]any{"user": uid, "writer": "notify-test", "seq": seq, "set": set})
	}

	// Valid notification settings save and read back.
	mustStatus(t, patch(1, map[string]any{
		"notifyNeeds":         false,
		"notifyFailed":        false,
		"notifyDone":          false,
		"notifyDoneSound":     true,
		"notifySubagents":     "all",
		"notifySubagentDelay": 120,
		"notifyBells":         false,
	}), http.StatusOK, "valid notify settings")
	got := admin.do("GET", "/api/me/settings", nil).json()
	if got["notifyNeeds"] != false || got["notifyFailed"] != false || got["notifyDone"] != false ||
		got["notifyDoneSound"] != true || got["notifySubagents"] != "all" ||
		got["notifySubagentDelay"] != float64(120) || got["notifyBells"] != false {
		t.Fatalf("saved settings mismatch: %v", got)
	}

	// All allowed delay values and subagent modes pass.
	for i, d := range []int{0, 30, 60, 120} {
		mustStatus(t, patch(10+i, map[string]any{"notifySubagentDelay": d}), http.StatusOK, "allowed delay")
	}
	for i, m := range []string{"needs", "all", "off"} {
		mustStatus(t, patch(20+i, map[string]any{"notifySubagents": m}), http.StatusOK, "allowed subagents")
	}

	// Invalid values are rejected with 400.
	badCases := []map[string]any{
		{"notifyNeeds": "yes"},
		{"notifyFailed": 1},
		{"notifyDone": nil},
		{"notifyDoneSound": "true"},
		{"notifySubagents": "always"},
		{"notifySubagentDelay": 15},
		{"notifySubagentDelay": "30"},
		{"notifyBells": 0},
	}
	for i, set := range badCases {
		mustStatus(t, patch(30+i, set), http.StatusBadRequest, "invalid notify setting")
	}

	// Without webhooks enabled on the server, PATCH webhook is rejected (403)
	// and GET /api/push reports webhooks=false (when notifier is present).
	nNoHook, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nNoHook.Stop)
	h.srv.notifier = nNoHook

	pushInfo := admin.do("GET", "/api/push", nil).json()
	if pushInfo["webhooks"] != false {
		t.Fatalf("GET /api/push webhooks = %v, want false", pushInfo["webhooks"])
	}
	if _, leaked := pushInfo["webhook_prefixes"]; leaked {
		t.Fatalf("GET /api/push must not expose raw webhook_prefixes: %#v", pushInfo)
	}
	if origins, ok := pushInfo["webhook_origins"].([]any); !ok || len(origins) != 0 {
		t.Fatalf("GET /api/push webhook_origins = %#v, want empty list", pushInfo["webhook_origins"])
	}
	mustStatus(t, patch(50, map[string]any{"webhook": "https://hooks.example.com/a"}), http.StatusForbidden, "webhook rejected when disabled")
	mustStatus(t, patch(51, map[string]any{"webhook": ""}), http.StatusForbidden, "webhook clear rejected when disabled")

	// With webhooks enabled for allowed prefixes, allowed URL saves,
	// disallowed prefix is rejected (422), and empty string clears (200).
	nWithHook, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		WebhookPrefixes: []string{"https://hooks.example.com/team/", "https://api.day.app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nWithHook.Stop)
	h.srv.notifier = nWithHook

	pushInfo = admin.do("GET", "/api/push", nil).json()
	if pushInfo["webhooks"] != true {
		t.Fatalf("GET /api/push webhooks = %v, want true", pushInfo["webhooks"])
	}
	if _, leaked := pushInfo["webhook_prefixes"]; leaked {
		t.Fatalf("GET /api/push must not expose raw webhook_prefixes: %#v", pushInfo)
	}
	if origins, ok := pushInfo["webhook_origins"].([]any); !ok || len(origins) != 2 || origins[0] != "https://hooks.example.com" || origins[1] != "https://api.day.app" {
		t.Fatalf("GET /api/push webhook_origins = %#v, want [https://hooks.example.com https://api.day.app]", pushInfo["webhook_origins"])
	}
	mustStatus(t, patch(60, map[string]any{"webhook": "https://evil.example.com/team/x"}), http.StatusUnprocessableEntity, "disallowed webhook prefix")
	mustStatus(t, patch(61, map[string]any{"webhook": "https://hooks.example.com/team/abc?token=1"}), http.StatusOK, "allowed webhook prefix")
	if got := admin.do("GET", "/api/me/settings", nil).json(); got["webhook"] != "https://hooks.example.com/••••" {
		t.Fatalf("saved webhook must be origin-only masked: got %v", got["webhook"])
	}
	mustStatus(t, patch(62, map[string]any{"webhook": ""}), http.StatusOK, "clear webhook")
	if got := admin.do("GET", "/api/me/settings", nil).json(); got["webhook"] != "" {
		t.Fatalf("cleared webhook = %v", got["webhook"])
	}

	// Disabling webhooks again hides any stored webhook from GET /api/me/settings.
	mustStatus(t, patch(63, map[string]any{"webhook": "https://hooks.example.com/team/saved"}), http.StatusOK, "save before disable")
	h.srv.notifier = nNoHook
	if got := admin.do("GET", "/api/me/settings", nil).json(); got["webhook"] != nil {
		t.Fatalf("webhook leaked in GET /api/me/settings while disabled: %v", got["webhook"])
	}
}

func TestNotifySettingsTakeEffectImmediately(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "dig-1", true
	})

	var recordedDelays []int
	var delayMu sync.Mutex
	notifyTimingMu.Lock()
	origSubDelayFn := subagentDelayFn
	subagentDelayFn = func(sec int) time.Duration {
		delayMu.Lock()
		recordedDelays = append(recordedDelays, sec)
		delayMu.Unlock()
		return 20 * time.Millisecond
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		subagentDelayFn = origSubDelayFn
		notifyTimingMu.Unlock()
	})

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	seq := 0
	patch := func(set map[string]any) {
		seq++
		mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
			"user": uid, "writer": "live-notify", "seq": seq, "set": set,
		}), http.StatusOK, "patch settings")
	}

	sessID := "fedcba9876543210"
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "Main Task", TerminalID: "t-parent"},
			{ID: "w1:p2", WorkspaceID: "w1", Agent: "codex", AgentStatus: herdr.StatusBlocked, Label: "Sub Task", TerminalID: "t-child"},
		},
	}
	lt := makeLineageTracker(
		map[string]livePaneInfo{
			"w1:p1": {PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "t-parent", Agent: "claude", Status: herdr.StatusBlocked},
			"w1:p2": {PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "t-child", Agent: "codex", Status: herdr.StatusBlocked},
		},
		[]store.AgentLineage{
			{ChildPane: "w1:p2", ChildTermID: "t-child", ParentPane: "w1:p1", ParentTermID: "t-parent", State: store.LineageConfirmed, Source: store.LineageMetadata},
		},
	)
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	h.srv.herdrSocks.setLineage(sessID, lt)
	chimes := newChimeCounts()
	h.srv.herdrSocks.setChimes(sessID, chimes)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "host-a", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "host-a"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	// 1. Default: done notification is Quiet=true; failed is Quiet=false.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || !got[0].Quiet {
		t.Fatalf("default done alert: got %+v, want 1 quiet alert", got)
	}

	// 2. Enable notifyDoneSound -> next done notification immediately has Quiet=false.
	resetNotes()
	patch(map[string]any{"notifyDoneSound": true})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || got[0].Quiet {
		t.Fatalf("notifyDoneSound=true: got %+v, want Quiet=false", got)
	}

	// 3. Disable notifyDone -> next done notification is suppressed immediately.
	resetNotes()
	patch(map[string]any{"notifyDone": false})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifyDone=false still sent %d notes", len(*notes))
	}
	mu.Unlock()

	// 4. Disable notifyNeeds -> waiting alert suppressed immediately; re-enable -> sent.
	resetNotes()
	patch(map[string]any{"notifyNeeds": false})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifyNeeds=false still sent %d notes", len(*notes))
	}
	mu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})

	patch(map[string]any{"notifyNeeds": true})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || got[0].Quiet {
		t.Fatalf("notifyNeeds=true: got %+v, want 1 loud wait alert", got)
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})

	// 5. Subagent delay setting (60s -> injected via subagentDelayFn; 0 -> immediate).
	resetNotes()
	patch(map[string]any{"notifySubagentDelay": 60})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 {
		t.Fatalf("subagent blocked with delay=60: got %d notes, want 1", len(got))
	}
	delayMu.Lock()
	if len(recordedDelays) == 0 || recordedDelays[len(recordedDelays)-1] != 60 {
		delayMu.Unlock()
		t.Fatalf("expected subagentDelayFn called with 60, got %v", recordedDelays)
	}
	delayMu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})

	// delay=0 ("立即"): subagentDelayFn is not even called; sends immediately.
	resetNotes()
	delayMu.Lock()
	beforeCalls := len(recordedDelays)
	delayMu.Unlock()
	patch(map[string]any{"notifySubagentDelay": 0})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 {
		t.Fatalf("subagent blocked with delay=0: got %d notes, want 1", len(got))
	}
	delayMu.Lock()
	if len(recordedDelays) != beforeCalls {
		delayMu.Unlock()
		t.Fatalf("delay=0 should not invoke delay wait, calls %v", recordedDelays)
	}
	delayMu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})

	// 6. notifySubagents = "all": subagent completion notifies and chimes.
	resetNotes()
	patch(map[string]any{"notifyDone": true, "notifySubagents": "all"})
	h.srv.onAgentTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 {
		t.Fatalf("notifySubagents=all subagent done: got %d notes, want 1", len(got))
	}
	chimes.mu.Lock()
	subDoneChime := chimes.n["w1:p2"].done
	chimes.mu.Unlock()
	if subDoneChime != 1 {
		t.Fatalf("notifySubagents=all subagent done chime = %d, want 1", subDoneChime)
	}

	// 7. notifySubagents = "off": subagent waiting alert suppressed AND excluded from badge.
	resetNotes()
	patch(map[string]any{"notifySubagents": "off"})
	// Warm the cache via notifyPrefs so agentsWaiting's leaf-lock peek sees "off".
	_ = h.srv.notifyPrefs(uid)
	if badge := h.srv.agentsWaiting(uid); badge != 1 {
		t.Fatalf("agentsWaiting with notifySubagents=off = %d, want 1 (only top-level)", badge)
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[1], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifySubagents=off still sent %d subagent wait notes", len(*notes))
	}
	mu.Unlock()

	// 8. notifyFailed = false suppresses error stop alerts.
	resetNotes()
	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	bg.panes["w1:p1"] = &bgPane{
		round:       0,
		state:       bgNone,
		settled:     settled,
		failed:      "rate_limit",
		failedFresh: true,
	}
	h.srv.herdrSocks.setBg(sessID, bg)

	patch(map[string]any{"notifyFailed": false})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifyFailed=false still sent %d failed notes", len(*notes))
	}
	mu.Unlock()

	patch(map[string]any{"notifyFailed": true})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: snap.Panes[0], Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Quiet {
		t.Fatalf("notifyFailed=true: got %+v, want 1 loud failed alert", got)
	}
}

func TestTerminalAlertFormatBelAndHerdrDedup(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	curNow := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	notifyTimingMu.Lock()
	origNowFn := notifyNowFn
	notifyNowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		notifyNowFn = origNowFn
		notifyTimingMu.Unlock()
	})
	advance := func(d time.Duration) {
		nowMu.Lock()
		curNow = curNow.Add(d)
		nowMu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// Plain BEL (empty message) is in-page only and never pushed.
	sess := &term.Session{
		ID:          "1122334455667788",
		OwnerID:     uid,
		HostID:      1,
		HostName:    "host-a",
		Persistence: "tmux",
		TmuxSession: "deploy",
	}
	h.srv.onTerminalAlert(sess, term.Alert{Message: ""})
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("plain BEL pushed %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// OSC 9 with message pushes with title "终端提醒：{会话名}" / "Terminal alert: {session}".
	h.srv.onTerminalAlert(sess, term.Alert{Message: "Build finished"})
	mu.Lock()
	if len(*notes) != 1 {
		t.Fatalf("OSC 9 pushed %d notes, want 1", len(*notes))
	}
	n0 := (*notes)[0]
	*notes = nil
	mu.Unlock()
	if n0.TitleZh != "终端提醒：deploy" || n0.Title != "Terminal alert: deploy" {
		t.Fatalf("terminal alert titles = (%q, %q), want (终端提醒：deploy, Terminal alert: deploy)", n0.TitleZh, n0.Title)
	}
	if n0.Body != "Build finished\nhost-a" || n0.BodyZh != "Build finished\nhost-a" {
		t.Fatalf("terminal alert body = (%q, %q)", n0.Body, n0.BodyZh)
	}

	// DisplayName takes priority over MuxSession and HostName.
	sess.DisplayName = "生产发布"
	h.srv.onTerminalAlert(sess, term.Alert{Message: "Done"})
	mu.Lock()
	if len(*notes) != 1 || (*notes)[0].TitleZh != "终端提醒：生产发布" {
		t.Fatalf("DisplayName title = %+v", *notes)
	}
	*notes = nil
	mu.Unlock()

	// notifyBells=false suppresses OSC 9 alerts too.
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "bell-test", "seq": 1, "set": map[string]any{"notifyBells": false},
	}), http.StatusOK, "disable notifyBells")
	h.srv.onTerminalAlert(sess, term.Alert{Message: "Muted OSC 9"})
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("notifyBells=false pushed %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "bell-test", "seq": 2, "set": map[string]any{"notifyBells": true},
	}), http.StatusOK, "re-enable notifyBells")

	// Herdr session: OSC 9 within 3s of an agent alert for the same session is dropped;
	// past 3s it is sent normally.
	herdrSess := &term.Session{
		ID:          "aabbccddeeff0011",
		OwnerID:     uid,
		HostID:      1,
		HostName:    "host-a",
		Persistence: "herdr",
		DisplayName: "工作区",
	}
	h.srv.noteHerdrAgentAlert(herdrSess.ID)
	advance(2 * time.Second)
	h.srv.onTerminalAlert(herdrSess, term.Alert{Message: "Codex duplicate OSC 9"})
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("herdr OSC 9 within 3s pushed %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// Advance past 3 seconds -> now allowed.
	advance(1100 * time.Millisecond)
	h.srv.onTerminalAlert(herdrSess, term.Alert{Message: "Later OSC 9"})
	mu.Lock()
	if len(*notes) != 1 || (*notes)[0].TitleZh != "终端提醒：工作区" {
		t.Fatalf("herdr OSC 9 past 3s: got %+v", *notes)
	}
	mu.Unlock()
}

// Item 6: blocked -> done via replaceAlert must also record herdrAlertAt so
// an OSC 9 alert within 3s on the same herdr session is dropped.
func TestReplacementDoneUpdatesHerdrBellDedup(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "dig-rep", true
	})

	curNow := time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	notifyTimingMu.Lock()
	origNowFn := notifyNowFn
	notifyNowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		notifyNowFn = origNowFn
		notifyTimingMu.Unlock()
	})
	advance := func(d time.Duration) {
		nowMu.Lock()
		curNow = curNow.Add(d)
		nowMu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sessID := "1234567890abcdef"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "修复登录"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "host-a", Persistence: "herdr", DisplayName: "工作区"}
	host := &store.Host{ID: 1, Name: "host-a"}

	// Initial blocked wait alert.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, time.Second)

	// Move clock well past 3s so the initial wait alert's dedup window has expired.
	advance(10 * time.Second)
	mu.Lock()
	*notes = nil
	mu.Unlock()

	// blocked -> done goes through replaceAlert (upgraded to alertDone).
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, time.Second)
	if len(got) != 1 || !got[0].Replace || !strings.HasPrefix(got[0].TitleZh, "已完成：") {
		t.Fatalf("expected upgraded done replacement, got %+v", got)
	}
	mu.Lock()
	*notes = nil
	mu.Unlock()

	// OSC 9 arriving 1.5s after the replacement must be dropped.
	advance(1500 * time.Millisecond)
	h.srv.onTerminalAlert(sess, term.Alert{Message: "Duplicate OSC after replace"})
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("OSC 9 within 3s of blocked->done replacement pushed %+v, want 0", *notes)
	}
	mu.Unlock()

	// Past 3s from replacement -> allowed again.
	advance(2 * time.Second)
	h.srv.onTerminalAlert(sess, term.Alert{Message: "Allowed OSC"})
	mu.Lock()
	if len(*notes) != 1 || (*notes)[0].TitleZh != "终端提醒：工作区" {
		t.Fatalf("OSC 9 past 3s of replacement = %+v", *notes)
	}
	mu.Unlock()
}

// Items 2 & 4: rate-limited wait alert is registered in waitAlerts so a
// subsequent blocked -> working replacement removes it from the pending summary,
// and user settings changed before flushHeld filter the summary via allowSummaryItem.
func TestHeldWaitRemovedByReplaceAndFilteredBySettings(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notifyTimingMu.Lock()
	origScreen := waitScreenDelay
	origSub := subagentNotifyDelay
	origScreenHook := waitScreenHook
	origSendHook := sendAlertHook
	waitScreenDelay = 10 * time.Millisecond
	subagentNotifyDelay = 10 * time.Millisecond
	waitScreenHook = func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "dig-held", true
	}
	sendAlertHook = nil // use real Notifier end-to-end
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		waitScreenDelay = origScreen
		subagentNotifyDelay = origSub
		waitScreenHook = origScreenHook
		sendAlertHook = origSendHook
		notifyTimingMu.Unlock()
	})

	type hookPayload struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	var hookMu sync.Mutex
	var delivered []hookPayload
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p hookPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		hookMu.Lock()
		delivered = append(delivered, p)
		hookMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer plainSrv.Close()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		WebhookPrefixes: []string{plainSrv.URL + "/"},
		WebhookChinese:  true,
		RateMax:         1,
		RateWindow:      180 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	n.SetBadges(h.srv.agentsWaiting)
	n.SetSummaryFilter(h.srv.allowSummaryItem)
	h.srv.notifier = n
	if err := h.store.SaveUserSettings(context.Background(), uid, `{"webhook":"`+plainSrv.URL+`/hook"}`); err != nil {
		t.Fatal(err)
	}
	h.srv.invalidateNotifyPrefs(uid)

	sessID := "abcdef0123456789"
	p1 := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "任务一"}
	p2 := herdr.Pane{ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "任务二"}
	p3 := herdr.Pane{ID: "w1:p3", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "任务三"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{p1, p2, p3}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "host-a", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "host-a"}

	// Part A: p1 fills rateMax=1; p2 is held in summary; p2 recovers before window
	// ends -> replaceAlert removes p2 from held -> NO summary delivered!
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p1, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		hookMu.Lock()
		c := len(delivered)
		hookMu.Unlock()
		if c >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p2, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	// Wait for p2's alertWaiting goroutine to queue p2 into held & register waitAlerts.
	time.Sleep(50 * time.Millisecond)
	// p2 is handled (blocked -> working): must remove p2 from held summary.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p2, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})

	// Wait past rateWindow: no summary should arrive.
	time.Sleep(240 * time.Millisecond)
	hookMu.Lock()
	if len(delivered) != 1 {
		got := append([]hookPayload(nil), delivered...)
		hookMu.Unlock()
		t.Fatalf("held wait removed by replace still produced summary: %+v", got)
	}
	delivered = nil
	hookMu.Unlock()

	// Part B: p1 fills new window; p3 is held; user disables notifyNeeds via PATCH
	// before window ends -> allowSummaryItem filters p3 out -> NO summary sent!
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p1, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusWorking})
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p1, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		hookMu.Lock()
		c := len(delivered)
		hookMu.Unlock()
		if c >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p3, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(50 * time.Millisecond)
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "filter-test", "seq": 1, "set": map[string]any{"notifyNeeds": false},
	}), http.StatusOK, "disable notifyNeeds before flushHeld")

	time.Sleep(240 * time.Millisecond)
	hookMu.Lock()
	defer hookMu.Unlock()
	if len(delivered) != 1 {
		t.Fatalf("disabled notifyNeeds still sent summary: %+v", delivered)
	}
}

// Fix2 #4 end-to-end: a rate-limited wait alert held in the summary that then
// transitions blocked -> done with a failed reason upgrades its held entry to
// SummaryFailed instead of pushing a standalone replacement (which bypassed
// rate-limiting and skipped webhook); the end-of-window summary delivered to
// webhook reports the error stop.
func TestHeldWaitUpgradedToFailedEndToEnd(t *testing.T) {
	approvalScreen := "──────────────\nBash command\nnpm test\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n"
	notifyTimingMu.Lock()
	origScreen := waitScreenDelay
	origSub := subagentNotifyDelay
	origScreenHook := waitScreenHook
	origSendHook := sendAlertHook
	waitScreenDelay = 10 * time.Millisecond
	subagentNotifyDelay = 10 * time.Millisecond
	waitScreenHook = func(_ *term.Session, _ string) (string, string, bool) {
		return approvalScreen, "dig-upgrade", true
	}
	sendAlertHook = nil
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		waitScreenDelay = origScreen
		subagentNotifyDelay = origSub
		waitScreenHook = origScreenHook
		sendAlertHook = origSendHook
		notifyTimingMu.Unlock()
	})

	type hookPayload struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	var hookMu sync.Mutex
	var delivered []hookPayload
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p hookPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		hookMu.Lock()
		delivered = append(delivered, p)
		hookMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer plainSrv.Close()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	n, err := notify.New(context.Background(), h.store, slog.New(slog.NewTextHandler(io.Discard, nil)), notify.Options{
		WebhookPrefixes: []string{plainSrv.URL + "/"},
		WebhookChinese:  true,
		RateMax:         1,
		RateWindow:      180 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	n.SetBadges(h.srv.agentsWaiting)
	n.SetSummaryFilter(h.srv.allowSummaryItem)
	h.srv.notifier = n
	if err := h.store.SaveUserSettings(context.Background(), uid, `{"webhook":"`+plainSrv.URL+`/hook"}`); err != nil {
		t.Fatal(err)
	}
	h.srv.invalidateNotifyPrefs(uid)

	sessID := "fedcba9876543210"
	p1 := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "任务一"}
	p2 := herdr.Pane{ID: "w1:p2", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "任务二"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{p1, p2}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	settled := make(chan struct{})
	close(settled)
	bg := newBgProber(nil)
	bg.panes["w1:p2"] = &bgPane{
		round:       0,
		state:       bgNone,
		settled:     settled,
		failed:      "rate_limit",
		failedFresh: true,
	}
	h.srv.herdrSocks.setBg(sessID, bg)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "host-a", Persistence: "herdr"}
	host := &store.Host{ID: 1, Name: "host-a"}

	// p1 fills rateMax=1.
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p1, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		hookMu.Lock()
		c := len(delivered)
		hookMu.Unlock()
		if c >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// p2 is held in summary as SummaryNeeds, then immediately fails (blocked -> done).
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p2, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	time.Sleep(50 * time.Millisecond)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: p2, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})

	// Wait past rateWindow: webhook receives p1 (initial) + 1 error-stop summary for p2.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hookMu.Lock()
		c := len(delivered)
		hookMu.Unlock()
		if c >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	hookMu.Lock()
	defer hookMu.Unlock()
	if len(delivered) != 2 {
		t.Fatalf("delivered = %+v, want 2 (initial p1 + failed summary for p2)", delivered)
	}
	if delivered[1].Title != "1 个智能体出错停止：任务二" || delivered[1].URL != "/agents?group=needs" {
		t.Fatalf("summary webhook = %+v, want 1 个智能体出错停止：任务二", delivered[1])
	}
}
