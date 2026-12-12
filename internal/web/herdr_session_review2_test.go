package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestReview2_1_StaleAgyMarkerAndEmptyProbeRefusal verifies Review2 #1:
//   - A stale agyPanes marker never overrides live watcher/snapshot "claude"
//     or lets a Claude approval bypass the foreground probe.
//   - When metadata is empty and a probe succeeds with NO foreground process
//     (e.g. /proc/<pid>/environ unreadable), a screen that looks like a Claude
//     prompt MUST be refused fail-closed.
func TestReview2_1_StaleAgyMarkerAndEmptyProbeRefusal(t *testing.T) {
	const sidA = "11111111-1111-4111-8111-111111111111"
	const logA = "/home/user/.claude/projects/-work/" + sidA + ".jsonl"
	const bootID = "bbbbbbbb-1111-4111-8111-111111111111"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sidA},
	}}
	hd.panes = hd.agents
	hd.setScreen(makeClaudeBashPromptScreen("echo stale-agy-check"))
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	// 1a. Stale agyPanes marker while watcher already reports "claude":
	// isAgyHerdrPane MUST return false and clear the stale marker, and reply
	// MUST run Claude verification (refusing when probe has mismatched log).
	h.srv.noteAgyPane(id, "w1:p1", true)
	if h.srv.isAgyHerdrPane(id, "w1:p1") {
		t.Fatal("stale agyPanes marker must NOT override live watcher agent=claude")
	}
	h.srv.noteAgyPane(id, "w1:p1", true) // re-plant stale marker before reply

	var probeMode atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		switch probeMode.Load() {
		case 0: // Claude process running with mismatched command in log
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_bad","name":"Bash","input":{"command":"rm -rf /"}}]}}` + "\n"),
				logOK:    true, logSize: 150,
			}, true
		default: // Probe succeeded with NO foreground process found (unreadable /proc/<pid>/environ)
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100,
				claudeUnreadable: probeMode.Load() == 2,
			}, true
		}
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeMode.Store(0)
	r1 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"enter"}})
	mustBilingualRefusal(t, r1, "prompt_content_mismatch", "prompt_content_mismatch")
	if len(hd.typed()) != 0 {
		t.Fatalf("stale agy marker must not send keys on mismatched Claude prompt, got %v", hd.typed())
	}

	// 1b. Stale agyPanes marker when watcher has EMPTY agent metadata (user
	// exited agy and launched Claude before watcher refreshed): probe MUST still
	// run, detect Claude, clear stale agyPanes, and refuse mismatched command.
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked"}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "", "agent_status": "blocked"}},
	)
	h.srv.herdrSocks.setServer(id, "k-empty-meta", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "", AgentStatus: herdr.StatusBlocked}}}, time.Now()
	}, nil)
	h.srv.noteAgyPane(id, "w1:p1", true)
	r2 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "keys": []string{"enter"}})
	mustBilingualRefusal(t, r2, "prompt_content_mismatch", "prompt_content_mismatch")
	if _, stillSet := h.srv.agyPanes.Load(id + "\x00w1:p1"); stillSet {
		t.Fatal("stale agyPanes marker should be cleared once live probe finds Claude")
	}

	// 1c. Empty metadata + probe succeeds with NO foreground process found on a
	// bare Claude-looking menu (scrolled off header leaving only 1. Yes / 2. No):
	// MUST refuse fail-closed with no_claude_process (both with and without claudeUnreadable).
	hd.setScreen("Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	digBare, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	for _, m := range []int32{1, 2} {
		probeMode.Store(m)
		rBare := admin.do("POST", base+"reply", map[string]any{"digest": digBare, "keys": []string{"enter"}})
		mustBilingualRefusal(t, rBare, "cannot_verify", "no_claude_process")
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("empty-probe Claude-looking screen must send 0 keys, got %v", hd.typed())
	}
}

// TestReview2_2_FinalInstanceBindingAllPathsAndAmbiguousSetEquality verifies Review2 #2:
//   - Enter, single digit, text reply, and standalone Space ALL bind to the
//     initially verified instance ID on the final pre-send check (refusing A->B swap).
//   - When initial verification succeeded via multiple identical candidates
//     {A1, A2}, the final check requires the exact same candidate set (refusing
//     swaps to {B1, B2} or {B1}).
func TestReview2_2_FinalInstanceBindingAllPathsAndAmbiguousSetEquality(t *testing.T) {
	const sidA = "22222222-1111-4111-8111-111111111111"
	const logA = "/home/user/.claude/projects/-work/" + sidA + ".jsonl"
	const bootID = "bbbbbbbb-2222-4111-8111-111111111111"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sidA},
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	var probeCalls atomic.Int32
	var curFirstLog, curSecondLog atomic.Value
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		n := probeCalls.Add(1)
		v1 := curFirstLog.Load()
		if v1 == nil {
			return herdrClaudeProbeResult{}, false
		}
		raw := v1.(string)
		if n >= 2 {
			if v2 := curSecondLog.Load(); v2 != nil {
				raw = v2.(string)
			}
		}
		return herdrClaudeProbeResult{
			probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
			fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
			logBytes: []byte(raw),
			logOK:    true, logSize: int64(len(raw)),
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	// 2a. Bash A -> identical Bash B swap refused for Enter and single Digit.
	bashScreen := makeClaudeBashPromptScreen("echo same-cmd")
	bashA := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_bash_A","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n"
	bashB := bashA +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_bash_A","content":"ok"}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_bash_B","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n"
	hd.setScreen(bashScreen)
	curFirstLog.Store(bashA)
	curSecondLog.Store(bashA)
	probeCalls.Store(0)
	scrBash := admin.do("GET", base+"screen", nil).json()
	digBash, _ := scrBash["digest"].(string)
	instBash, _ := scrBash["instance_id"].(string)

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"enter", map[string]any{"digest": digBash, "instance_id": instBash, "keys": []string{"enter"}}},
		{"digit", map[string]any{"digest": digBash, "instance_id": instBash, "keys": []string{"1"}, "choice": "Yes"}},
	} {
		probeCalls.Store(0)
		curFirstLog.Store(bashA)
		curSecondLog.Store(bashB)
		r := admin.do("POST", base+"reply", tc.body)
		mustBilingualRefusal(t, r, "cannot_verify", "instance_changed")
	}

	// 2b. AskUserQuestion A -> identical AskUserQuestion B swap refused for Text and standalone Space.
	askMulti := strings.Join([]string{
		"──────────────────────────────────────",
		"☐ Features",
		"Which features should be enabled?",
		"❯ 1. [ ] Alpha",
		"  2. [ ] Beta",
		"  3. Type something.",
		"Space to toggle · Enter to select · Esc to cancel",
	}, "\n")
	askA := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_A","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Which features should be enabled?","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"
	askB := askA +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ask_A","content":"done"}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_B","name":"AskUserQuestion","input":{"questions":[{"header":"Features","question":"Which features should be enabled?","multiSelect":true,"options":[{"label":"Alpha"},{"label":"Beta"}]}]}}]}}` + "\n"
	hd.setScreen(askMulti)
	curFirstLog.Store(askA)
	curSecondLog.Store(askA)
	probeCalls.Store(0)
	scrAsk := admin.do("GET", base+"screen", nil).json()
	digAsk, _ := scrAsk["digest"].(string)
	instAsk, _ := scrAsk["instance_id"].(string)

	probeCalls.Store(0)
	curFirstLog.Store(askA)
	curSecondLog.Store(askB)
	rText := admin.do("POST", base+"reply", map[string]any{"digest": digAsk, "instance_id": instAsk, "text": "custom feature"})
	mustBilingualRefusal(t, rText, "cannot_verify", "instance_changed")

	probeCalls.Store(0)
	curFirstLog.Store(askA)
	curSecondLog.Store(askB)
	rSpace := admin.do("POST", base+"reply", map[string]any{"digest": digAsk, "instance_id": instAsk, "keys": []string{"space"}})
	mustBilingualRefusal(t, rSpace, "cannot_verify", "instance_changed")
	if len(hd.typed()) != 0 {
		t.Fatalf("swapped instance across Enter/Digit/Text/Space must send 0 keys, got %v", hd.typed())
	}

	// Steady AskUserQuestion A allows standalone Space!
	probeCalls.Store(0)
	curFirstLog.Store(askA)
	curSecondLog.Store(askA)
	rSpaceOK := admin.do("POST", base+"reply", map[string]any{"digest": digAsk, "instance_id": instAsk, "keys": []string{"space"}})
	mustStatus(t, rSpaceOK, http.StatusOK, "steady AskUserQuestion standalone space")
	if got := hd.typed(); len(got) != 1 || got[0]["keys"].([]any)[0] != "space" {
		t.Fatalf("expected space typed, got %v", got)
	}

	// 2c. Ambiguous identical candidates {A1, A2} -> {B1, B2} or {B1} MUST refuse;
	// same set {A2, A1} succeeds.
	hd.setScreen("step-ambig\n" + bashScreen)
	ambA := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_a1","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_a2","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n"
	ambB := ambA +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_a1","content":"ok"},{"type":"tool_result","tool_use_id":"toolu_a2","content":"ok"}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_b1","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_b2","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n"
	ambSingleB := ambA +
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_a1","content":"ok"},{"type":"tool_result","tool_use_id":"toolu_a2","content":"ok"}]}}` + "\n" +
		`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_b1","name":"Bash","input":{"command":"echo same-cmd"}}]}}` + "\n"
	probeCalls.Store(0)
	curFirstLog.Store(ambA)
	curSecondLog.Store(ambA)
	scrAmb := admin.do("GET", base+"screen", nil).json()
	digAmb, _ := scrAmb["digest"].(string)
	instAmb, _ := scrAmb["instance_id"].(string)

	for _, nextLog := range []string{ambB, ambSingleB} {
		probeCalls.Store(0)
		curFirstLog.Store(ambA)
		curSecondLog.Store(nextLog)
		rSwap := admin.do("POST", base+"reply", map[string]any{"digest": digAmb, "instance_id": instAmb, "keys": []string{"enter"}})
		mustBilingualRefusal(t, rSwap, "cannot_verify", "instance_changed")
	}

	probeCalls.Store(0)
	curFirstLog.Store(ambA)
	curSecondLog.Store(ambA)
	rSameAmb := admin.do("POST", base+"reply", map[string]any{"digest": digAmb, "instance_id": instAmb, "keys": []string{"enter"}})
	mustStatus(t, rSameAmb, http.StatusOK, "ambiguous same candidate set succeeds")
}

// TestReview2_3_ConversationReplyRefusesScrolledClaudeApprovalWithoutInstanceID
// verifies Review2 #3: independent /conversation/reply refuses a scrolled-off
// Claude approval (bare numbered options, no header) even when the request
// omits instance_id, for Enter, single digit, and Space; while allowing a
// recognized non-tool menu (folder trust).
func TestReview2_3_ConversationReplyRefusesScrolledClaudeApprovalWithoutInstanceID(t *testing.T) {
	scrolledBare := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	trustMenu := "──────────\nDo you trust the contents of this project?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEsc to cancel\n"

	const sid = "33333333-1111-4111-8111-111111111111"
	const logPath = "/home/user/.claude/projects/-work/" + sid + ".jsonl"
	const pane = "w1:p1"

	var curScreen atomic.Value
	curScreen.Store(scrolledBare)
	var sendCalls atomic.Int32

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       pane,
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sid},
	}}
	hd.panes = hd.agents
	hd.setScreen(scrolledBare)

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		switch {
		case cmd == herdr.KeysCommand:
			return noHerdrConfig
		case cmd == herdr.DiscoverCommand:
			return func(ch ssh.Channel) {
				b, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"name": "default", "default": true, "running": true, "socket_path": hd.path}}})
				ch.Write(b)
				ch.CloseWrite()
				time.Sleep(50 * time.Millisecond)
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "herdr pane read"):
			return func(ch ssh.Channel) {
				ch.Write([]byte(curScreen.Load().(string)))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "send_keys") || strings.Contains(cmd, "send-keys") || strings.Contains(cmd, "send_input"):
			return func(ch ssh.Channel) {
				sendCalls.Add(1)
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		case strings.Contains(cmd, "hostnow="):
			return func(ch ssh.Channel) {
				out := "hostnow=1700000010\x00bootid=11111111-1111-4111-8111-111111111111\x00pid=100\nstart=200\nfg=1\nprocstart=200\nsid=" + sid + "\nlog=" + logPath + "\nanc=50:herdr,\nagent=claude\nHERDR_PANE_ID=" + pane + "\nHERDR_SOCKET_PATH=" + hd.path + "\x00"
				ch.Write([]byte(out))
				ch.CloseWrite()
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		default:
			return nil
		}
	})

	rHost := admin.do("POST", "/api/hosts", map[string]any{
		"name": "box-r2-3", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "herdr",
	})
	mustStatus(t, rHost, 201, "create host")
	rSess := admin.do("POST", "/api/sessions", map[string]any{"host_id": int64(rHost.json()["id"].(float64))})
	mustStatus(t, rSess, 201, "open herdr session")
	sessID := rSess.json()["id"].(string)
	eventually(t, "herdr session discovered", func() bool { return h.srv.herdrSocks.get(sessID) == hd.path })

	_, bareDig, _ := screenOf([]byte(scrolledBare))
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"enter", map[string]any{"pane": pane, "pid": 100, "start": 200, "session": sid, "digest": bareDig, "keys": []string{"enter"}, "choice": "Yes"}},
		{"digit", map[string]any{"pane": pane, "pid": 100, "start": 200, "session": sid, "digest": bareDig, "keys": []string{"1"}, "choice": "Yes"}},
		{"space", map[string]any{"pane": pane, "pid": 100, "start": 200, "session": sid, "digest": bareDig, "keys": []string{"space"}}},
	} {
		r := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", tc.body)
		mustBilingualRefusal(t, r, "cannot_verify", "prompt_unverifiable")
	}
	if sendCalls.Load() != 0 || len(hd.typed()) != 0 {
		t.Fatalf("scrolled-off Claude approval must send 0 keys, sent ssh=%d herdr=%d", sendCalls.Load(), len(hd.typed()))
	}

	// Non-tool trust menu without instance_id is NOT rejected as prompt_unverifiable.
	curScreen.Store(trustMenu)
	hd.setScreen(trustMenu)
	_, trustDig, _ := screenOf([]byte(trustMenu))
	rTrust := admin.do("POST", "/api/sessions/"+sessID+"/conversation/reply", map[string]any{
		"pane": pane, "pid": 100, "start": 200, "session": sid, "digest": trustDig, "keys": []string{"1"}, "choice": "Yes, I trust this folder",
	})
	if rTrust.Status == http.StatusConflict && strings.Contains(string(rTrust.Body), "prompt_unverifiable") {
		t.Fatalf("trust menu must NOT be rejected with prompt_unverifiable: %s", rTrust.Body)
	}
}

// TestReview2_4_SubagentReleaseBoundToBackendAndInvalidated verifies Review2 #4:
//   - Released subagent records bind to backend identity (HostConfig,
//     HostFingerprint, SSHUser, BootID), foreground process (PID+Start), and
//     main Claude session ID.
//   - Host disconnect (even with empty pending map) and host repoint
//     (invalidateHostBackend) immediately clear released subagent records.
func TestReview2_4_SubagentReleaseBoundToBackendAndInvalidated(t *testing.T) {
	const sidA = "44444444-1111-4111-8111-111111111111"
	const sidB = "44444444-2222-4222-8222-222222222222"
	const bootA = "aaaaaaaa-4444-4444-8444-444444444444"
	const bootB = "bbbbbbbb-4444-4444-8444-444444444444"

	st := &permHookStore{}
	tgt := permLaunchTarget{
		OwnerID:        1,
		HostID:         10,
		HerdrSocket:    "/run/herdr.sock",
		HerdrWorkspace: "w1",
		Pane:           "w1:p1",
	}
	backendA := permBackendIdentity{
		HostConfig:      "hostA:22:alice:v1",
		HostFingerprint: "SHA256:hostA-fp",
		SSHUser:         "alice",
		BootID:          bootA,
		ProcPID:         100,
		ProcStart:       200,
	}
	req := proto.PermissionRequestInfo{
		ID:          "perm-sub-1",
		AgentKind:   proto.PermissionAgentClaude,
		SessionID:   sidA,
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo subagent-cmd"}`),
		CWD:         "/work",
		AgentID:     "sub-1",
		AgentType:   "Explore",
		CreatedAtMs: time.Now().UnixMilli(),
	}
	if ok, _, _ := st.upsertRequestTrackedWithBackend(1, 10, req, tgt, backendA); !ok {
		t.Fatal("upsertRequestTrackedWithBackend failed")
	}
	st.markResolvedWithBackend(1, 10, proto.PermissionResolvedEventData{
		ID:        req.ID,
		AgentKind: req.AgentKind,
		SessionID: sidA,
		ToolName:  req.ToolName,
		AgentID:   req.AgentID,
		AgentType: req.AgentType,
		Reason:    proto.PermissionReasonToTerminal,
	}, tgt, backendA)

	subScreen := strings.Join([]string{
		"────────────────────────────────────────",
		"Bash command · from the Explore agent",
		"  echo subagent-cmd",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"",
		"Esc to cancel",
	}, "\n")
	sem, ok := convo.ParseClaudePromptSemantic(subScreen)
	if !ok || sem.AgentType != "Explore" {
		t.Fatalf("failed to parse subagent screen: ok=%v sem=%+v", ok, sem)
	}

	baseCtx := permSessionCtx{
		OwnerID:          1,
		HostID:           10,
		WebSessionID:     "ws-1",
		Persistence:      store.PersistHerdr,
		HerdrSocket:      "/run/herdr.sock",
		HerdrWorkspace:   "w1",
		Pane:             "w1:p1",
		HostConfig:       "hostA:22:alice:v1",
		HostFingerprint:  "SHA256:hostA-fp",
		SSHUser:          "alice",
		BootID:           bootA,
		ProcPID:          100,
		ProcStart:        200,
		ClaudeSessionIDs: []string{sidA},
	}

	// Exact same backend + process + session matches.
	if m := st.matchReleasedSubagent(baseCtx, sem); m.Status != convo.InstanceOK {
		t.Fatalf("exact same backend/process must match, got %+v", m)
	}

	// Any backend/process/boot/session change MUST fail closed.
	mismatches := map[string]func(*permSessionCtx){
		"host_config_repointed": func(c *permSessionCtx) { c.HostConfig = "hostB:22:alice:v2" },
		"fingerprint_changed":   func(c *permSessionCtx) { c.HostFingerprint = "SHA256:hostB-fp" },
		"ssh_user_changed":      func(c *permSessionCtx) { c.SSHUser = "bob" },
		"boot_id_changed":       func(c *permSessionCtx) { c.BootID = bootB },
		"pid_changed":           func(c *permSessionCtx) { c.ProcPID = 101 },
		"start_changed":         func(c *permSessionCtx) { c.ProcStart = 201 },
		"session_id_changed":    func(c *permSessionCtx) { c.ClaudeSessionIDs = []string{sidB} },
	}
	for name, mutate := range mismatches {
		c := baseCtx
		mutate(&c)
		if m := st.matchReleasedSubagent(c, sem); m.Status != convo.InstanceNotFound {
			t.Fatalf("%s must NOT match host A's released subagent, got %+v", name, m)
		}
	}

	// Disconnect with empty pending map MUST still clear releasedSubagent.
	st.onHostDisconnected(1, 10)
	if m := st.matchReleasedSubagent(baseCtx, sem); m.Status != convo.InstanceNotFound {
		t.Fatalf("onHostDisconnected must invalidate releasedSubagent even when pending is empty, got %+v", m)
	}

	// Re-insert and verify invalidateHostBackend clears it without marking host deleted.
	req2 := req
	req2.ID = "perm-sub-2"
	if ok, _, _ := st.upsertRequestTrackedWithBackend(1, 10, req2, tgt, backendA); !ok {
		t.Fatal("upsert perm-sub-2 failed")
	}
	st.markResolvedWithBackend(1, 10, proto.PermissionResolvedEventData{
		ID: req2.ID, AgentKind: req2.AgentKind, SessionID: sidA, ToolName: req2.ToolName,
		AgentID: req2.AgentID, AgentType: req2.AgentType, Reason: proto.PermissionReasonToTerminal,
	}, tgt, backendA)
	if m := st.matchReleasedSubagent(baseCtx, sem); m.Status != convo.InstanceOK {
		t.Fatalf("expected perm-sub-2 to match before invalidateHostBackend, got %+v", m)
	}
	st.invalidateHostBackend(1, 10)
	if m := st.matchReleasedSubagent(baseCtx, sem); m.Status != convo.InstanceNotFound {
		t.Fatalf("invalidateHostBackend must clear releasedSubagent, got %+v", m)
	}
	// Host is NOT marked deleted: a new request on the repointed host is accepted.
	req3 := req
	req3.ID = "perm-sub-3"
	if ok, _, _ := st.upsertRequestTrackedWithBackend(1, 10, req3, tgt, backendA); !ok {
		t.Fatal("invalidateHostBackend must NOT mark host as deleted")
	}
	_ = gw.HostUserRef{}
}

// TestReview2_5_MtimeProofRequiresSoleClaudeProcess verifies Review2 #5:
// mtime proof MUST fail when a second Claude process exists in the same pane
// (e.g. suspended fg=0) or anywhere for the same user (totalclaude > 1), or
// when any Claude process has unreadable environ.
func TestReview2_5_MtimeProofRequiresSoleClaudeProcess(t *testing.T) {
	const sidA = "55555555-1111-4111-8111-111111111111"
	const sidB = "55555555-2222-4222-8222-222222222222"
	const sock = "/run/herdr.sock"
	const pane = "w1:p1"

	srv := &Server{}

	// Suspended Claude B (fg=0) + foreground Claude A (fg=1) in the same pane:
	// fgClaudeCount == 1, but paneClaudeCount == 2 -> mtime proof MUST fail.
	rawTwoInPane := strings.Join([]string{
		"CORRAL_REPLY_PROBE=1",
		"bootid=11111111-1111-4111-8111-111111111111",
		"btime=1700000000",
		"hz=100",
		"proc\npid=100\nstart=500\nfg=1\nprocstart=500\nsid=" + sidA + "\nlog=/home/u/.claude/projects/-w/" + sidA + ".jsonl\nanc=50:herdr,\nagent=claude\nHERDR_PANE_ID=" + pane + "\nHERDR_SOCKET_PATH=" + sock,
		"proc\npid=101\nstart=400\nfg=0\nprocstart=400\nsid=" + sidB + "\nlog=/home/u/.claude/projects/-w/" + sidB + ".jsonl\nanc=50:herdr,\nagent=claude\nHERDR_PANE_ID=" + pane + "\nHERDR_SOCKET_PATH=" + sock,
		"otherowns=0",
		"totalclaude=2",
		"herdrlogmtime=1700000010.500",
	}, "\x00") + "\x00"

	parsed := parseHerdrClaudeProbe([]byte(rawTwoInPane), sock, pane, sidB, time.Now())
	if parsed.fgClaudeCount != 1 || parsed.paneClaudeCount != 2 || parsed.totalClaudeCount != 2 {
		t.Fatalf("unexpected counts: fg=%d pane=%d total=%d", parsed.fgClaudeCount, parsed.paneClaudeCount, parsed.totalClaudeCount)
	}
	if ok, how := srv.proveLaggingHerdrSID(context.Background(), nil, sock, pane, "term-1", sidB, parsed); ok {
		t.Fatalf("mtime proof MUST fail with suspended second Claude in same pane, got ok=true (%s)", how)
	}

	// Single Claude in this pane, but another Claude process exists for same user (totalclaude=2): MUST fail.
	otherUserProc := herdrClaudeProbeResult{
		probed: true, btime: 1700000000, hz: 100,
		fgClaudeCount: 1, paneClaudeCount: 1, totalClaudeCount: 2,
		fgClaude:         &convoProc{pid: 100, start: 500, fg: true, agent: "claude", sid: sidA},
		herdrLogMtimeRaw: "1700000010.500",
		herdrLogOK:       true,
	}
	if ok, how := srv.proveLaggingHerdrSID(context.Background(), nil, sock, pane, "term-1", sidB, otherUserProc); ok {
		t.Fatalf("mtime proof MUST fail when totalClaudeCount=2, got ok=true (%s)", how)
	}

	// Unreadable Claude environ on host: MUST fail.
	unreadable := otherUserProc
	unreadable.totalClaudeCount = 1
	unreadable.claudeUnreadable = true
	if ok, how := srv.proveLaggingHerdrSID(context.Background(), nil, sock, pane, "term-1", sidB, unreadable); ok {
		t.Fatalf("mtime proof MUST fail when claudeUnreadable=true, got ok=true (%s)", how)
	}

	// Sole Claude process across pane AND user with mtime strictly after procStart: passes!
	sole := otherUserProc
	sole.totalClaudeCount = 1
	if ok, how := srv.proveLaggingHerdrSID(context.Background(), nil, sock, pane, "term-1", sidB, sole); !ok || how != "mtime" {
		t.Fatalf("sole Claude process with post-start mtime should pass, got ok=%v how=%q", ok, how)
	}
}

// TestReview2_6_BgCmdOwnerShellCheckExecutedWithSh verifies Review2 #6 by
// actually running POSIX sh on the ownership validation pattern used in
// herdr_bgcmd.go, covering both valid and invalid triples.
func TestReview2_6_BgCmdOwnerShellCheckExecutedWithSh(t *testing.T) {
	cmd := cmdScanCommand()
	if strings.Contains(cmd, "''*:*") {
		t.Fatal("cmdScanCommand still contains broken ''*:* pattern")
	}
	if strings.Count(cmd, "''|:*|*::*|*:|*[!0-9:]*") < 2 {
		t.Fatal("cmdScanCommand missing fixed ownership case pattern in both monitor and task branches")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	script := `
_ost_out=$1
st=$2
_ow_st2=$3
_k_ppid2=$4
_kown=$5
case $_ost_out:$st:$_ow_st2 in
''|:*|*::*|*:|*[!0-9:]*) _kown= ;;
*)
  if [ "$_k_ppid2" != "$_kown" ] || [ "$_ow_st2" != "$_ost_out" ] || [ "$_ost_out" -gt "$st" ]; then
    _kown=
  fi ;;
esac
printf '%s' "$_kown"
`
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"valid_child_after_parent", []string{"200", "250", "200", "42", "42"}, "42"},
		{"valid_same_tick", []string{"200", "200", "200", "42", "42"}, "42"},
		{"invalid_empty_first", []string{"", "250", "200", "42", "42"}, ""},
		{"invalid_empty_middle", []string{"200", "", "200", "42", "42"}, ""},
		{"invalid_empty_third", []string{"200", "250", "", "42", "42"}, ""},
		{"invalid_nondigit", []string{"200", "25x", "200", "42", "42"}, ""},
		{"invalid_child_older_than_parent", []string{"200", "150", "200", "42", "42"}, ""},
		{"invalid_parent_reused", []string{"200", "250", "201", "42", "42"}, ""},
		{"invalid_ppid_changed", []string{"200", "250", "200", "99", "42"}, ""},
	}
	for _, tc := range cases {
		out, err := exec.Command(sh, append([]string{"-c", script, "corral"}, tc.args...)...).Output()
		if err != nil {
			t.Fatalf("%s: sh failed: %v", tc.name, err)
		}
		if string(out) != tc.want {
			t.Fatalf("%s: got _kown=%q, want %q", tc.name, string(out), tc.want)
		}
	}
}

// TestReview2_7_SymlinkLogRejectedInProbeAndFallbackTail verifies Review2 #7:
// both claudeInstanceTailBytesCommand and the probe's log lookup reject
// symlinks (file symlinks and symlinked project dirs) in real sh execution.
func TestReview2_7_SymlinkLogRejectedInProbeAndFallbackTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh unavailable")
	}
	dir := t.TempDir()
	realLog := filepath.Join(dir, "real.jsonl")
	const payload = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_secret","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"
	if err := os.WriteFile(realLog, []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	symLog := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(realLog, symLog); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(dir, "symdir")
	realDir := filepath.Join(dir, "realdir")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "in.jsonl"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, symDir); err != nil {
		t.Fatal(err)
	}

	// 1. Regular file -> readable.
	outReal, err := exec.Command(sh, "-c", claudeInstanceTailBytesCommand(realLog, 4096)).Output()
	if err != nil || !strings.Contains(string(outReal), "toolu_secret") {
		t.Fatalf("regular file tail failed: err=%v out=%q", err, string(outReal))
	}
	// 2. Symlink file -> MUST return empty.
	outSym, err := exec.Command(sh, "-c", claudeInstanceTailBytesCommand(symLog, 4096)).Output()
	if err != nil || len(bytes.TrimSpace(outSym)) != 0 {
		t.Fatalf("symlink file tail MUST return empty, got err=%v out=%q", err, string(outSym))
	}
	// 3. File inside symlinked project dir -> MUST return empty.
	outSymDir, err := exec.Command(sh, "-c", claudeInstanceTailBytesCommand(filepath.Join(symDir, "in.jsonl"), 4096)).Output()
	if err != nil || len(bytes.TrimSpace(outSymDir)) != 0 {
		t.Fatalf("file in symlinked dir MUST return empty, got err=%v out=%q", err, string(outSymDir))
	}
	// 4. Probe command itself rejects symlinks in _check_claude and no-proc fallback.
	probeCmd := herdrReplyClaudeProbeCommand("/run/herdr.sock", "w1:p1", "11111111-1111-4111-8111-111111111111", 4096)
	if !strings.Contains(probeCmd, `[ -f "$l" ] && [ ! -L "$l" ] && [ ! -L "${l%/*}" ]`) {
		t.Fatal("herdrReplyClaudeProbeCommand must reject symlinked logs and project dirs during locate")
	}
}

// TestReview2_8_NonToolMenusNoProcFallbackAndExpandedFinalTail verifies Review2 #8:
//   - 8a: Non-tool menus (folder trust, /model, login, update, exit) are allowed
//     via screen menu verification without requiring a pending tool_use;
//     spoofed tool approvals, bare scrolled-off approvals, and plan approvals
//     are NOT classified as non-tool menus.
//   - 8b: Non-/proc hosts (macOS, BSD) fall back to herdr's UUID session log
//     (no symlinks) and verify the pending instance, refusing only when log or
//     instance is missing/changed.
//   - 8c: When initial verification expands to 4-8 MiB, final re-verification
//     requests the same expanded tail size.
func TestReview2_8_NonToolMenusNoProcFallbackAndExpandedFinalTail(t *testing.T) {
	// 8a. Classifier unit checks: positive non-tool menus vs hard-denied tool prompts.
	trustScreen := "──────────\nDo you trust the contents of this project?\n❯ 1. Yes, I trust this folder\n  2. No, exit\nEsc to cancel\n"
	modelScreen := "   Select model\n   Switch between Claude models.\n\n   ❯ 1. Default (recommended)\n     2. Opus 5.5\n   Enter to set as default · Esc to cancel\n"
	loginScreen := "──────────\nSelect login method\n❯ 1. Claude account with subscription\n  2. Anthropic Console account\nEsc to cancel\n"
	updateScreen := "──────────\nUpdate available · 2.2.0\n❯ 1. Update now\n  2. Skip\nEsc to cancel\n"
	exitScreen := "──────────\nAre you sure you want to exit?\n❯ 1. Yes, exit\n  2. Cancel\nEsc to cancel\n"

	for name, scr := range map[string]string{
		"trust":  trustScreen,
		"model":  modelScreen,
		"login":  loginScreen,
		"update": updateScreen,
		"exit":   exitScreen,
	} {
		if !isClaudeNonToolMenu(scr) {
			t.Fatalf("isClaudeNonToolMenu(%s) = false, want true", name)
		}
	}

	spoofBash := makeClaudeBashPromptScreen(`echo "Do you trust the contents of this project?"`)
	bareScrolled := "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n"
	planScreen := "──────────\nReady to code?\nWould you like to proceed?\n❯ 1. Yes, and use auto mode\n  2. Yes, manually approve edits\nEsc to cancel\n"
	askScreen := "──────────────────────────────────────\n☐ Pick\nDo you trust this folder?\n❯ 1. Alpha\n  2. Beta\n  3. Type something.\nEnter to select · Esc to cancel\n"
	for name, scr := range map[string]string{
		"spoof_bash":    spoofBash,
		"bare_scrolled": bareScrolled,
		"plan":          planScreen,
		"ask":           askScreen,
	} {
		if isClaudeNonToolMenu(scr) {
			t.Fatalf("isClaudeNonToolMenu(%s) = true, MUST be false (requires tool_use verification)", name)
		}
	}

	// End-to-end herdr reply checks for 8a, 8b, and 8c.
	const sidA = "88888888-1111-4111-8111-111111111111"
	const logA = "/Users/alice/.claude/projects/-work/" + sidA + ".jsonl"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	hd.agents = []any{map[string]any{
		"pane_id":       "w1:p1",
		"agent":         "claude",
		"agent_status":  "blocked",
		"terminal_id":   "term-1",
		"agent_session": map[string]any{"agent": "claude", "value": sidA},
	}}
	hd.panes = hd.agents
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	// 8a end-to-end: trust menu & /model picker succeed WITHOUT any pending tool_use!
	var probeMode atomic.Int32
	var lastFinalTail atomic.Int32
	var probeCount atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	prevLog := alertInstanceLogHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, herdrSID string, tailBytes int) (herdrClaudeProbeResult, bool) {
		n := probeCount.Add(1)
		if n >= 2 {
			lastFinalTail.Store(int32(tailBytes))
		}
		switch probeMode.Load() {
		case 1: // 8b macOS/BSD no-/proc with valid sole log + pending tool_use
			return herdrClaudeProbeResult{
				probed:    true,
				noProc:    true,
				noProcSID: sidA,
				noProcLog: logA,
				scanAt:    time.Now(),
				logBytes:  []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_mac_1","name":"Bash","input":{"command":"echo macos-ok"}}]}}` + "\n"),
				logOK:     true,
				logSize:   150,
			}, true
		case 2: // 8b macOS/BSD no-/proc with NO log found -> must refuse log_unavailable
			return herdrClaudeProbeResult{
				probed: true,
				noProc: true,
				scanAt: time.Now(),
			}, true
		case 3: // 8c Linux expanded 4 MiB tail -> final probe must receive >= 4 MiB
			noise := strings.Repeat(`{"type":"progress","data":"`+strings.Repeat("x", 1000)+`"}`+"\n", 520)
			if tailBytes >= claudeInstanceExpandedTailBytes {
				full := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_big","name":"Bash","input":{"command":"echo big-log"}}]}}` + "\n" + noise
				return herdrClaudeProbeResult{
					probed: true, scanAt: time.Now(), bootID: "11111111-1111-4111-8111-111111111111", btime: 1700000000, hz: 100, fgClaudeCount: 1,
					fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
					logBytes: []byte(full),
					logOK:    true, logSize: int64(len(full)),
				}, true
			}
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: "11111111-1111-4111-8111-111111111111", btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(noise[:claudeInstanceTailBytes]),
				logOK:    true, logSize: int64(len(noise) + 200),
			}, true
		default:
			return herdrClaudeProbeResult{
				probed:         true,
				scanAt:         time.Now(),
				bootID:         "11111111-1111-4111-8111-111111111111",
				fgClaudeNoSess: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", herdrPane: pane, herdrSocket: sock},
			}, true
		}
	}
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		if probeMode.Load() == 3 {
			return []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_big","name":"Bash","input":{"command":"echo big-log"}}]}}` + "\n"), true
		}
		return nil, false
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		alertInstanceLogHook = prevLog
		notifyTimingMu.Unlock()
	})

	hd.setScreen(trustScreen)
	digTrust, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rTrust := admin.do("POST", base+"reply", map[string]any{"digest": digTrust, "keys": []string{"enter"}})
	mustStatus(t, rTrust, http.StatusOK, "Claude folder trust menu must succeed")

	hd.setScreen(modelScreen)
	digModel, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	rModel := admin.do("POST", base+"reply", map[string]any{"digest": digModel, "keys": []string{"enter"}})
	mustStatus(t, rModel, http.StatusOK, "Claude /model picker must succeed")

	// 8b end-to-end: macOS/BSD no-/proc fallback succeeds when UUID log has pending tool_use,
	// and refuses with log_unavailable when log is missing.
	hd.setScreen(makeClaudeBashPromptScreen("echo macos-ok"))
	digMac, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeMode.Store(2)
	rMacNoLog := admin.do("POST", base+"reply", map[string]any{"digest": digMac, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rMacNoLog, "cannot_verify", "log_unavailable")

	probeMode.Store(1)
	scrMac := admin.do("GET", base+"screen", nil).json()
	digMac, _ = scrMac["digest"].(string)
	instMac, _ := scrMac["instance_id"].(string)
	rMacOK := admin.do("POST", base+"reply", map[string]any{"digest": digMac, "instance_id": instMac, "keys": []string{"enter"}})
	mustStatus(t, rMacOK, http.StatusOK, "macOS/BSD no-/proc fallback with valid UUID log succeeds")

	// 8b parser test: noproc=1 output with non-matching path or symlink rejected.
	rawNP := "CORRAL_REPLY_PROBE=1\x00noproc=1\x00noproc_sid=" + sidA + "\x00noproc_log=" + logA + "\x00logsize=20\x00logdata={\"ok\":true}\n"
	parsedNP := parseHerdrClaudeProbe([]byte(rawNP), "/run/herdr.sock", "w1:p1", sidA, time.Now())
	if !parsedNP.noProc || parsedNP.noProcLog != logA || !parsedNP.logOK {
		t.Fatalf("parseHerdrClaudeProbe noProc failed: %+v", parsedNP)
	}
	rawBadNP := "CORRAL_REPLY_PROBE=1\x00noproc=1\x00noproc_sid=" + sidA + "\x00noproc_log=/etc/passwd\x00logsize=20\x00logdata=root:x\n"
	parsedBadNP := parseHerdrClaudeProbe([]byte(rawBadNP), "/run/herdr.sock", "w1:p1", sidA, time.Now())
	if parsedBadNP.noProcLog != "" || parsedBadNP.logOK {
		t.Fatalf("parseHerdrClaudeProbe noProc must reject non-session log path: %+v", parsedBadNP)
	}

	// 8b real sh execution of herdrReplyClaudeProbeCommand with /proc absent:
	// regular UUID log succeeds; symlinked log and non-UUID fail closed.
	if sh, err := exec.LookPath("sh"); err == nil && runtime.GOOS != "windows" {
		tmpHome := t.TempDir()
		projDir := filepath.Join(tmpHome, ".claude", "projects", "-work")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realLog := filepath.Join(projDir, sidA+".jsonl")
		if err := os.WriteFile(realLog, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_sh_mac","name":"Bash","input":{"command":"pwd"}}]}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const sidSym = "88888888-2222-4222-8222-222222222222"
		if err := os.Symlink(realLog, filepath.Join(projDir, sidSym+".jsonl")); err != nil {
			t.Fatal(err)
		}
		runNoProc := func(hsid string) herdrClaudeProbeResult {
			cmdStr := strings.Replace(herdrReplyClaudeProbeCommand("/run/herdr.sock", "w1:p1", hsid, 4096), "/proc/self/stat", "/nonexistent/corral/proc/self/stat", 1)
			c := exec.Command(sh, "-c", cmdStr)
			c.Env = []string{"HOME=" + tmpHome, "PATH=" + os.Getenv("PATH")}
			out, err := c.Output()
			if err != nil {
				t.Fatalf("noProc sh probe (%s) failed: %v", hsid, err)
			}
			return parseHerdrClaudeProbe(out, "/run/herdr.sock", "w1:p1", hsid, time.Now())
		}
		gotReal := runNoProc(sidA)
		if !gotReal.noProc || gotReal.noProcLog != realLog || !gotReal.logOK || !bytes.Contains(gotReal.logBytes, []byte("toolu_sh_mac")) {
			t.Fatalf("noProc sh regular UUID log failed: %+v", gotReal)
		}
		gotSym := runNoProc(sidSym)
		if !gotSym.noProc || gotSym.noProcLog != "" || gotSym.logOK {
			t.Fatalf("noProc sh symlinked log MUST fail closed: %+v", gotSym)
		}
		gotNonUUID := runNoProc("../etc/passwd")
		if !gotNonUUID.noProc || gotNonUUID.noProcLog != "" || gotNonUUID.logOK {
			t.Fatalf("noProc sh non-UUID MUST fail closed: %+v", gotNonUUID)
		}
	}

	// 8c end-to-end: initial 512 KiB truncated -> expanded to 4 MiB -> final probe ALSO uses >= 4 MiB!
	hd.setScreen(makeClaudeBashPromptScreen("echo big-log"))
	probeMode.Store(3)
	scrBig := admin.do("GET", base+"screen", nil).json()
	digBig, _ := scrBig["digest"].(string)
	instBig, _ := scrBig["instance_id"].(string)
	probeCount.Store(0)
	lastFinalTail.Store(0)
	rBig := admin.do("POST", base+"reply", map[string]any{"digest": digBig, "instance_id": instBig, "keys": []string{"enter"}})
	mustStatus(t, rBig, http.StatusOK, "expanded 4 MiB tail must carry over to final probe")
	if gotTail := int(lastFinalTail.Load()); gotTail < claudeInstanceExpandedTailBytes {
		t.Fatalf("final probe tailBytes = %d, want >= %d", gotTail, claudeInstanceExpandedTailBytes)
	}
}

// TestReview2_10_AlertQuickReplyMergesProbesAndWaitsForSSHSlot verifies Review2 #10:
//   - Alert quick-reply performs at most 2 probes total (initial + final) with
//     ZERO separate alert log-read SSH calls when the probe returns the tail.
//   - runHerdrClaudeProbe uses Interactive+AwaitSlot so it succeeds even when
//     non-interactive background SSH slots are saturated.
func TestReview2_10_AlertQuickReplyMergesProbesAndWaitsForSSHSlot(t *testing.T) {
	const sidA = "aaaaaaaa-1010-4111-8111-111111111111"
	const logA = "/home/user/.claude/projects/-work/" + sidA + ".jsonl"
	const bootID = "bbbbbbbb-1010-4111-8111-111111111111"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	pwdScreen := makeClaudeBashPromptScreen("pwd")
	hd.setScreen(pwdScreen)
	base, id := herdrReplyEnv(t, h, admin, hd)
	h.srv.herdrSocks.setServer(id, "k-alert-merge", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "claude", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA}}}}, time.Now()
	}, nil)

	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	me := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	tag := waitTagPrefix(id) + "w1-p1"

	var probeCalls atomic.Int32
	var fallbackLogCalls atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	prevLog := alertInstanceLogHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		probeCalls.Add(1)
		return herdrClaudeProbeResult{
			probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
			fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
			logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_alert_1","name":"Bash","input":{"command":"pwd"}}]}}` + "\n"),
			logOK:    true, logSize: 150,
		}, true
	}
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		fallbackLogCalls.Add(1)
		return nil, false
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		alertInstanceLogHook = prevLog
		notifyTimingMu.Unlock()
	})

	w1 := h.srv.waitAlerts.begin(tag)
	h.srv.waitAlerts.send(&waitAlert{
		tag:        tag,
		wait:       w1,
		user:       me,
		session:    id,
		pane:       "w1:p1",
		agent:      "claude",
		digest:     dig,
		token:      "tok-alert-merged-probe",
		keys:       map[string]bool{"1": true, "2": true},
		choices:    map[string]string{"1": "Yes", "2": "No"},
		instanceID: "toolu_alert_1",
		promptKind: string(convo.PromptKindClaudePermission),
		promptTool: "Bash command",
		logPath:    logA,
	}, func() bool { return true })

	r := admin.do("POST", "/api/alerts/answer", map[string]any{"token": "tok-alert-merged-probe", "key": "1"})
	mustStatus(t, r, http.StatusOK, "merged alert quick reply succeeds")
	if probeCalls.Load() != 2 {
		t.Fatalf("expected exactly 2 combined probes (initial + final), got %d", probeCalls.Load())
	}
	if fallbackLogCalls.Load() != 0 {
		t.Fatalf("alert quick reply must NOT perform separate alert log SSH reads when probe returned tail, got %d", fallbackLogCalls.Load())
	}

	// Verify runHerdrClaudeProbe uses Interactive + AwaitSlot: saturate ALL
	// non-interactive aux slots (and release one shortly) on a real SSH client.
	notifyTimingMu.Lock()
	herdrReplyProbeHook = nil
	notifyTimingMu.Unlock()

	sess, err := h.srv.terms.Get(me, id)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	var releases []func()
	for i := 0; i < sshx.MaxAuxPerConn; i++ {
		rel, aerr := sshx.AcquireSession(context.Background(), sess.Client(), sshx.SessionAux, false, 0)
		if aerr != nil {
			break
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()
	// Even with all non-interactive aux slots occupied, runHerdrClaudeProbe
	// succeeds via Interactive reserve / AwaitSlot!
	res, ok := h.srv.runHerdrClaudeProbe(context.Background(), sess, hd.path, "w1:p1", "", claudeInstanceTailBytes)
	if !ok || !res.probed {
		t.Fatalf("runHerdrClaudeProbe must succeed when non-interactive SSH slots are saturated (held=%d): ok=%v res=%+v", len(releases), ok, res)
	}
}
