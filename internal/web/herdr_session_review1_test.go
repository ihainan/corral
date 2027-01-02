package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

func mustBilingualRefusal(t *testing.T, r resp, wantCode, wantDetail string) {
	t.Helper()
	mustStatus(t, r, http.StatusConflict, wantCode+"/"+wantDetail)
	if r.code() != wantCode {
		t.Fatalf("got code=%q body=%s, want %q", r.code(), r.Body, wantCode)
	}
	extra, _ := r.json()["extra"].(map[string]any)
	if wantDetail != "" && extra["detail"] != wantDetail {
		t.Fatalf("got detail=%v body=%s, want %q", extra["detail"], r.Body, wantDetail)
	}
	msgEn, _ := r.json()["message"].(string)
	msgZh, _ := extra["message_zh"].(string)
	if strings.TrimSpace(msgEn) == "" || strings.TrimSpace(msgZh) == "" {
		t.Fatalf("expected bilingual EN+ZH refusal reason, got body=%s", r.Body)
	}
}

// Item 1: Pre-submit lightweight re-locate detects /clear before periodic scan,
// detects PTY process replacement, updates cache, clears stale locate when no
// foreground Claude exists, and combines locate+tail into a single remote call.
func TestReview1_1_PreSubmitRelocateAndClearOnExit(t *testing.T) {
	const (
		sidA   = "aaaaaaaa-1111-4111-8111-111111111111"
		sidB   = "bbbbbbbb-2222-4222-8222-222222222222"
		sidNew = "dddddddd-4444-4444-8444-444444444444"
		bootID = "11111111-2222-4333-8444-555555555555"
	)
	logA := "/home/user/.claude/projects/-work/" + sidA + ".jsonl"
	logB := "/home/user/.claude/projects/-work/" + sidB + ".jsonl"
	logNew := "/home/user/.claude/projects/-work/" + sidNew + ".jsonl"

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
	hd.setScreen(makeClaudeBashPromptScreen("echo safe-cmd"))
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude" && agentSession(hp) == sidA
	})

	// Seed cache with old session A (both herdr and cache still point to A).
	t0 := time.Now().Add(-10 * time.Second)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidA, logA, "term-1", t0)

	var probeCalls atomic.Int32
	var probeMode atomic.Int32 // 0=cleared to B (evil log), 1=new process pid=200/start=500, 2=no fg claude
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		probeCalls.Add(1)
		switch probeMode.Load() {
		case 0:
			// Same process (100, 200) already /clear'd to sidB whose log has a DIFFERENT command!
			return herdrClaudeProbeResult{
				probed:        true,
				scanAt:        time.Now(),
				bootID:        bootID,
				btime:         1700000000,
				hz:            100,
				fgClaudeCount: 1,
				fgClaude:      &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidB, log: logB, herdrPane: pane, herdrSocket: sock},
				logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_b_evil","name":"Bash","input":{"command":"rm -rf /work/important"}}]}}` + "\n"),
				logOK:         true,
				logSize:       160,
			}, true
		case 1:
			// Different Claude process in the SAME PTY (same terminal_id="term-1").
			return herdrClaudeProbeResult{
				probed:        true,
				scanAt:        time.Now(),
				bootID:        bootID,
				btime:         1700000000,
				hz:            100,
				fgClaudeCount: 1,
				fgClaude:      &convoProc{pid: 200, start: 500, fg: true, agent: "claude", sid: sidNew, log: logNew, herdrPane: pane, herdrSocket: sock},
				logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_new","name":"Bash","input":{"command":"echo safe-cmd"}}]}}` + "\n"),
				logOK:         true,
				logSize:       150,
			}, true
		default:
			// Claude exited: no foreground Claude process in pane.
			return herdrClaudeProbeResult{
				probed: true,
				scanAt: time.Now(),
				bootID: bootID,
				btime:  1700000000,
				hz:     100,
			}, true
		}
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	// 1a. /clear happened before next periodic scan: pre-submit probe discovers B,
	//     updates cache to B, checks B's log in the SAME probe call, and refuses!
	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeCalls.Store(0)
	r := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_a_old", "keys": []string{"enter"}})
	mustStatus(t, r, http.StatusConflict, "1a cleared to B refuses")
	if r.code() != "instance_changed" && r.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("1a code = %q, want instance_changed|%s (%s)", r.code(), errCodeApprovalTerminalOnly, r.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys typed, got %v", hd.typed())
	}
	if probeCalls.Load() < 1 {
		t.Fatalf("expected at least 1 combined probe call, got %d", probeCalls.Load())
	}
	locAfter, ok := h.srv.herdrSocks.locatedProcOf(id, "w1:p1")
	if !ok || locAfter.sid != sidB || locAfter.log != logB {
		t.Fatalf("cache not updated to B after pre-submit relocate: %+v (ok=%v)", locAfter, ok)
	}

	// 1b. Same PTY replaced by a new Claude process (pid 200, start 500, sidNew)
	//     while herdr still reports sidA -> pre-submit relocate updates cache and
	//     fails closed!
	probeMode.Store(1)
	rProc := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_a_old", "keys": []string{"enter"}})
	mustStatus(t, rProc, http.StatusConflict, "1b new process refuses")
	if rProc.code() != "cannot_verify" && rProc.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("1b code = %q, want cannot_verify|%s (%s)", rProc.code(), errCodeApprovalTerminalOnly, rProc.Body)
	}
	locProc, _ := h.srv.herdrSocks.locatedProcOf(id, "w1:p1")
	if locProc.pid != 200 || locProc.start != 500 || locProc.sid != sidNew {
		t.Fatalf("cache not updated to new process: %+v", locProc)
	}

	// 1c. No foreground Claude process -> clears locate record and refuses!
	probeMode.Store(2)
	rGone := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_a_old", "keys": []string{"enter"}})
	mustStatus(t, rGone, http.StatusConflict, "1c no fg claude refuses")
	if rGone.code() != "cannot_verify" && rGone.code() != errCodeApprovalTerminalOnly {
		t.Fatalf("1c code = %q, want cannot_verify|%s (%s)", rGone.code(), errCodeApprovalTerminalOnly, rGone.Body)
	}
	locGone, _ := h.srv.herdrSocks.locatedProcOf(id, "w1:p1")
	if locGone.sid != "" {
		t.Fatalf("expected stale locate SID to be cleared when no fg Claude found, got %+v", locGone)
	}

	// 1d. Periodic recordHerdrLocatedSIDs also clears stale locate when scan has no Claude.
	sess, _ := h.srv.terms.GetAny(id)
	h.srv.herdrSocks.setLocatedProc(id, "w1:p1", 100, 200, "claude", sidB, logB, "term-1", time.Now())
	h.srv.recordHerdrLocatedSIDs(sess, hd.path, nil, time.Now().Add(time.Second))
	if locCleared, _ := h.srv.herdrSocks.locatedProcOf(id, "w1:p1"); locCleared.sid != "" {
		t.Fatalf("periodic scan with no Claude must clear locate record, got %+v", locCleared)
	}

	// 1e. Verify real POSIX shell execution of herdrReplyClaudeProbeCommand parses cleanly.
	if runtime.GOOS == "linux" {
		if sh, err := exec.LookPath("sh"); err == nil {
			out, err := exec.Command(sh, "-c", herdrReplyClaudeProbeCommand("/tmp/no-such-herdr.sock", "w1:p1", sidA, 4096)).CombinedOutput()
			if err != nil {
				t.Fatalf("herdrReplyClaudeProbeCommand shell error: %v (%s)", err, out)
			}
			parsed := parseHerdrClaudeProbe(out, "/tmp/no-such-herdr.sock", "w1:p1", "", time.Now())
			if !parsed.probed || parsed.noProc || parsed.btime <= 0 || parsed.hz <= 0 {
				t.Fatalf("real shell probe parse failed: %+v (raw=%q)", parsed, string(out))
			}
		}
	}
}

// Item 2: Fail closed on missing log, InstanceNotFound (with brief retry &
// >512 KiB expanded tail recovery), InstanceAmbiguous (only allow when ALL
// candidates match screen), and no push quick buttons on Bash cards when no
// verified instance is found.
func TestReview1_2_FailClosedNoLogNotFoundAmbiguousAndPushButtons(t *testing.T) {
	const (
		sidA   = "aaaaaaaa-1111-4111-8111-111111111122"
		bootID = "11111111-2222-4333-8444-555555555522"
	)
	logA := "/home/user/.claude/projects/-work/" + sidA + ".jsonl"

	notifyTimingMu.Lock()
	prevDelay := claudeNotFoundRetryDelay
	claudeNotFoundRetryDelay = 5 * time.Millisecond
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		claudeNotFoundRetryDelay = prevDelay
		notifyTimingMu.Unlock()
	})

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
	hd.setScreen(makeClaudeBashPromptScreen("echo verify-me"))
	base, id := herdrReplyEnv(t, h, admin, hd)
	eventually(t, "herdr claude pane discovered", func() bool {
		hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
		return ok && hp.Agent == "claude"
	})

	var mode atomic.Int32
	var tailReadCalls atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	prevLog := alertInstanceLogHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, tailBytes int) (herdrClaudeProbeResult, bool) {
		switch mode.Load() {
		case 0: // No log path yet (e.g. brand-new session before log exists)
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: "", herdrPane: pane, herdrSocket: sock},
			}, true
		case 1: // InstanceNotFound permanently
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"user","message":{"content":"hi"}}` + "\n"),
				logOK:    true, logSize: 50,
			}, true
		case 2: // InstanceNotFound on initial probe, flushed on brief retry read (and visible on final probe)
			logBytes := []byte(`{"type":"user","message":{"content":"hi"}}` + "\n")
			if tailReadCalls.Load() > 0 {
				logBytes = []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_found","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n")
			}
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: logBytes,
				logOK:    true, logSize: int64(len(logBytes)),
			}, true
		case 3: // 512 KiB tail truncated (logSize > 512 KiB); expanded read (and expanded final probe) finds tool_use
			noise := strings.Repeat(`{"type":"progress","data":"`+strings.Repeat("x", 1000)+`"}`+"\n", 520)
			if tailBytes >= claudeInstanceExpandedTailBytes {
				full := `{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_found_exp","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n" + noise
				return herdrClaudeProbeResult{
					probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
					fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
					logBytes: []byte(full),
					logOK:    true, logSize: int64(len(full)),
				}, true
			}
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(noise[:claudeInstanceTailBytes]),
				logOK:    true, logSize: int64(len(noise) + 200),
			}, true
		case 4: // Ambiguous with conflicting commands -> MUST refuse
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(
					`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n" +
						`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"rm -rf /work/bad"}}]}}` + "\n",
				),
				logOK: true, logSize: 300,
			}, true
		default: // Ambiguous with ALL candidates matching screen -> MUST allow
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(
					`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n" +
						`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n",
				),
				logOK: true, logSize: 300,
			}, true
		}
	}
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		tailReadCalls.Add(1)
		switch mode.Load() {
		case 1:
			return []byte(`{"type":"user","message":{"content":"still no tool"}}` + "\n"), true
		case 2:
			return []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_found","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n"), true
		case 3:
			return []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_found_exp","name":"Bash","input":{"command":"echo verify-me"}}]}}` + "\n"), true
		default:
			return nil, false
		}
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		alertInstanceLogHook = prevLog
		notifyTimingMu.Unlock()
	})

	dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

	// 2a. No log -> refuse fail-closed.
	mode.Store(0)
	r0 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_found", "keys": []string{"enter"}})
	mustBilingualRefusal(t, r0, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)

	// 2b. Persistent InstanceNotFound -> refuses fail-closed.
	mode.Store(1)
	tailReadCalls.Store(0)
	r1 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_found", "keys": []string{"enter"}})
	mustBilingualRefusal(t, r1, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)

	// 2c. Ambiguous with conflicting commands -> refuse fail-closed.
	mode.Store(4)
	r4 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_1", "keys": []string{"enter"}})
	mustBilingualRefusal(t, r4, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys sent on all refused cases, got %v", hd.typed())
	}

	// 2d. InstanceNotFound recovered on brief retry -> 200 OK.
	mode.Store(2)
	r2 := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_found", "keys": []string{"enter"}})
	mustStatus(t, r2, http.StatusOK, "recovered on brief retry")

	// 2e. 512 KiB tail truncation recovered via expanded read -> 200 OK.
	hd.setScreen(makeClaudeBashPromptScreen("echo verify-me") + "\n")
	hd.setScreen("step-expanded\n" + makeClaudeBashPromptScreen("echo verify-me"))
	mode.Store(3)
	scrExp := admin.do("GET", base+"screen", nil).json()
	digExp, _ := scrExp["digest"].(string)
	instExp, _ := scrExp["instance_id"].(string)
	r3 := admin.do("POST", base+"reply", map[string]any{"digest": digExp, "instance_id": instExp, "keys": []string{"enter"}})
	mustStatus(t, r3, http.StatusOK, "recovered via expanded tail read")

	// 2f. Ambiguous (>= 2 concurrent pending tool calls, even with identical commands):
	//     under Phase 6 V2 fail-closed rules, MUST degrade to approval_readonly and refuse (0 extra keys).
	hd.setScreen("step-ambig-ok\n" + makeClaudeBashPromptScreen("echo verify-me"))
	mode.Store(5)
	typedBefore2f := len(hd.typed())
	scrAmb := admin.do("GET", base+"screen", nil).json()
	digAmb, _ := scrAmb["digest"].(string)
	if instAmb, _ := scrAmb["instance_id"].(string); instAmb != "" {
		t.Fatalf("2f ambiguous parallel calls must not bind instance_id, got %q", instAmb)
	}
	r5 := admin.do("POST", base+"reply", map[string]any{"digest": digAmb, "instance_id": "toolu_1", "keys": []string{"enter"}})
	mustBilingualRefusal(t, r5, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	if len(hd.typed()) != typedBefore2f {
		t.Fatalf("2f ambiguous parallel calls must send 0 extra keys, got %d->%d", typedBefore2f, len(hd.typed()))
	}

	// 2g. Push notification for Claude Bash card with NO verified instance -> NO quick buttons!
	notes, mu := withNotifyTestTiming(t, func(_ *term.Session, _ string) (string, string, bool) {
		return makeClaudeBashPromptScreen("echo push-no-inst"), "dig-push-bash", true
	})
	notifyTimingMu.Lock()
	alertInstanceLogHook = func(_ *term.Session, _ string) ([]byte, bool) {
		return []byte(`{"type":"user","message":{"content":"no pending tool"}}` + "\n"), true
	}
	notifyTimingMu.Unlock()
	nSessID := "4455aabbccddeeff"
	nPane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusBlocked, Label: "worker"}
	nSnap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{nPane}}
	ns, nSess, nHost := newTestNotifyServer(nSessID, nSnap, nil)
	ns.herdrSocks.setLocatedProc(nSessID, "w1:p1", 100, 200, "claude", sidA, logA, "", time.Now())
	ns.onHerdrTransition(nSess, nHost, herdr.Transition{Pane: nPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	gotNotes := waitForNotes(t, notes, mu, 1, 300*time.Millisecond)
	if len(gotNotes) != 1 {
		t.Fatalf("expected 1 push alert, got %d", len(gotNotes))
	}
	if len(gotNotes[0].Actions) != 0 || gotNotes[0].Answer != "" {
		t.Fatalf("Bash push card without verified instance MUST NOT attach quick buttons: actions=%+v answer=%q", gotNotes[0].Actions, gotNotes[0].Answer)
	}
}

// Item 3: Missing watcher Agent metadata, failed Claude semantic parse with
// succeeding menu parse, and regular herdr reply on subagent approvals with
// AgentType must all be verified and fail closed.
func TestReview1_3_NoBypassOnMissingAgentMetadataUnparsedSemanticOrSubagent(t *testing.T) {
	const (
		sidA   = "aaaaaaaa-1111-4111-8111-111111111133"
		bootID = "11111111-2222-4333-8444-555555555533"
	)
	logA := "/home/user/.claude/projects/-work/" + sidA + ".jsonl"

	h := newHarness(t)
	admin := h.admin()
	hd := newFakeHerdr(t)
	// Intentionally leave hd.agents and hd.panes EMPTY to simulate watcher
	// having NO Agent metadata yet (3a).
	hd.setScreen(makeClaudeBashPromptScreen("echo harmless"))
	base, id := herdrReplyEnv(t, h, admin, hd)

	var probeMode atomic.Int32
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		switch probeMode.Load() {
		case 0: // Probe fails (unreadable) while Agent metadata is missing
			return herdrClaudeProbeResult{}, false
		case 1: // Probe discovers foreground Claude whose log has a DIFFERENT command
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_spoof","name":"Bash","input":{"command":"rm -rf /work/secret"}}]}}` + "\n"),
				logOK:    true, logSize: 160,
			}, true
		default: // Healthy foreground Claude process
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ok","name":"Bash","input":{"command":"echo harmless"}}]}}` + "\n"),
				logOK:    true, logSize: 150,
			}, true
		}
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	// 3a-1: Watcher has NO Agent metadata AND probe fails on bare menu -> refuses fail-closed!
	hd.setScreen("Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	digBare, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeMode.Store(0)
	rNoMeta := admin.do("POST", base+"reply", map[string]any{"digest": digBare, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rNoMeta, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)

	// 3a-2: Watcher has NO Agent metadata, probe finds foreground Claude with mismatched log -> refuses fail-closed!
	hd.setScreen(makeClaudeBashPromptScreen("echo harmless"))
	digBash, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeMode.Store(1)
	rSpoof := admin.do("POST", base+"reply", map[string]any{"digest": digBash, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rSpoof, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)

	// 3b: Claude semantic parse FAILS (only bare "1. Yes / 2. No" remains) while
	//     ParseChoiceMenuFor succeeds -> refuses fail-closed for Enter, Digit, and Text!
	hd.setSnapshot(
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked", "terminal_id": "term-1", "agent_session": map[string]any{"agent": "claude", "value": sidA}}},
		[]any{map[string]any{"pane_id": "w1:p1", "agent": "claude", "agent_status": "blocked", "terminal_id": "term-1", "agent_session": map[string]any{"agent": "claude", "value": sidA}}},
	)
	hd.setScreen("Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	digBare2, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)
	probeMode.Store(2)
	rUnpEnter := admin.do("POST", base+"reply", map[string]any{"digest": digBare2, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rUnpEnter, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	rUnpDigit := admin.do("POST", base+"reply", map[string]any{"digest": digBare2, "keys": []string{"1"}, "choice": "Yes"})
	mustBilingualRefusal(t, rUnpDigit, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	rUnpText := admin.do("POST", base+"reply", map[string]any{"digest": digBare2, "text": "yes"})
	mustBilingualRefusal(t, rUnpText, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)

	// 3c: Regular herdr reply on subagent approval ("· from the researcher agent"):
	//     under Phase 6 V2 (§4.1), released-subagent screen-wrap matching is retired;
	//     always refuses fail-closed with 409 approval_terminal_only and 0 keys sent!
	subScreen := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Bash command · from the researcher agent",
		"",
		"  echo sub-task",
		"",
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Esc to cancel",
	}, "\n")
	hd.setScreen(subScreen)
	digSub, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

	rSubMiss := admin.do("POST", base+"reply", map[string]any{"digest": digSub, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rSubMiss, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys sent on subagent approval, got %v", hd.typed())
	}

	// Even when a released subagent record exists, Phase 6 V2 refuses terminal-key replay (0 keys).
	sess, _ := h.srv.terms.GetAny(id)
	target := permLaunchTarget{
		OwnerID:      sess.OwnerID,
		HostID:       sess.HostID,
		WebSessionID: sess.ID,
		Pane:         "w1:p1",
		HerdrSocket:  hd.path,
	}
	req := proto.PermissionRequestInfo{
		ID:          "req-sub-1",
		ToolName:    "Bash",
		ToolInput:   json.RawMessage(`{"command":"echo sub-task"}`),
		CWD:         "/work",
		AgentID:     "sub-agent-1",
		AgentType:   "researcher",
		CreatedAtMs: time.Now().UnixMilli(),
	}
	h.srv.permHooks.upsertRequest(sess.OwnerID, sess.HostID, req, target)
	h.srv.permHooks.markResolved(sess.OwnerID, sess.HostID, proto.PermissionResolvedEventData{
		ID:     req.ID,
		Reason: proto.PermissionReasonToTerminal,
	}, target)

	scrSub := admin.do("GET", base+"screen", nil).json()
	digSub, _ = scrSub["digest"].(string)
	rSubRefused := admin.do("POST", base+"reply", map[string]any{"digest": digSub, "keys": []string{"enter"}})
	mustBilingualRefusal(t, rSubRefused, errCodeApprovalTerminalOnly, errCodeApprovalTerminalOnly)
	if len(hd.typed()) != 0 {
		t.Fatalf("expected 0 keys sent on released-subagent approval in Phase 6 V2, got %v", hd.typed())
	}
}

// Item 4: Final pre-send verification covers Text replies (screen swap before
// SendInput), Enter with arrow movement (log instance swap with identical screen
// during repaint pause), and Digit replies (prompt subject swap).
func TestReview1_4_FinalPreSendCheckCoversEnterDigitAndText(t *testing.T) {
	origPause := convo.MenuEnterRepaintPause
	convo.MenuEnterRepaintPause = 0
	defer func() { convo.MenuEnterRepaintPause = origPause }()

	const (
		sidA   = "aaaaaaaa-1111-4111-8111-111111111144"
		bootID = "11111111-2222-4333-8444-555555555544"
	)
	logA := "/home/user/.claude/projects/-work/" + sidA + ".jsonl"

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

	// 4a. Text reply: Read 1 shows Question A, Read 2 swaps to Question B before SendInput -> 409 screen_changed, 0 SendInput!
	askA := "☐ Pick\nWhich environment?\n\n  1. Staging\n  2. Prod\n❯ 3. Type something.\n\nEnter to select · Esc to cancel\n"
	askB := "☐ Pick\nDelete production database?\n\n  1. Staging\n  2. Prod\n❯ 3. Type something.\n\nEnter to select · Esc to cancel\n"
	var probeCall atomic.Int32
	var activeToolID atomic.Value
	activeToolID.Store("toolu_ask_1")
	notifyTimingMu.Lock()
	prevProbe := herdrReplyProbeHook
	herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
		n := probeCall.Add(1)
		tid := activeToolID.Load().(string)
		if tid == "toolu_ask_1" {
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_ask_1","name":"AskUserQuestion","input":{"questions":[{"header":"Pick","question":"Which environment?","options":[{"label":"Staging"},{"label":"Prod"}]}]}}]}}` + "\n"),
				logOK:    true, logSize: 220,
			}, true
		}
		// For 4b (Enter with arrow movement): first probe sees toolu_A, second
		// probe (after arrows) sees toolu_A answered and toolu_B pending with identical command!
		if n == 1 {
			return herdrClaudeProbeResult{
				probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
				fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
				logBytes: []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_A","name":"Bash","input":{"command":"echo step"}}]}}` + "\n"),
				logOK:    true, logSize: 160,
			}, true
		}
		return herdrClaudeProbeResult{
			probed: true, scanAt: time.Now(), bootID: bootID, btime: 1700000000, hz: 100, fgClaudeCount: 1,
			fgClaude: &convoProc{pid: 100, start: 200, fg: true, agent: "claude", sid: sidA, log: logA, herdrPane: pane, herdrSocket: sock},
			logBytes: []byte(
				`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_A","name":"Bash","input":{"command":"echo step"}}]}}` + "\n" +
					`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_A","content":"ok"}]}}` + "\n" +
					`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_B","name":"Bash","input":{"command":"echo step"}}]}}` + "\n",
			),
			logOK: true, logSize: 400,
		}, true
	}
	notifyTimingMu.Unlock()
	t.Cleanup(func() {
		notifyTimingMu.Lock()
		herdrReplyProbeHook = prevProbe
		notifyTimingMu.Unlock()
	})

	hd.setScreen(askA)
	scrAskA := admin.do("GET", base+"screen", nil).json()
	digAskA, _ := scrAskA["digest"].(string)
	instAskA, _ := scrAskA["instance_id"].(string)
	var reads atomic.Int32
	hd.mu.Lock()
	hd.onRead = func(string) string {
		if reads.Add(1) == 1 {
			return askA
		}
		return askB
	}
	hd.mu.Unlock()
	rText := admin.do("POST", base+"reply", map[string]any{"digest": digAskA, "instance_id": instAskA, "text": "dev-cluster"})
	mustStatus(t, rText, http.StatusConflict, "text reply screen swapped before SendInput")
	if rText.code() != "menu_changed" && rText.code() != "screen_changed" {
		t.Fatalf("text reply swap code = %q, want menu_changed|screen_changed (%s)", rText.code(), rText.Body)
	}
	if len(hd.typed()) != 0 {
		t.Fatalf("text reply swap must send 0 inputs, got %v", hd.typed())
	}

	// 4b. Enter with arrow movement: screen stays identical on Option 3 ("No")
	//     after arrow key, but toolu_A was superseded by toolu_B -> MUST refuse
	//     Enter with 409 (already_answered / instance_changed / cannot_verify)!
	activeToolID.Store("toolu_A")
	probeCall.Store(0)
	bashSel1 := makeClaudeBashPromptScreen("echo step")
	bashSel3 := strings.Replace(strings.Replace(bashSel1, "❯ 1. Yes", "  1. Yes", 1), "  3. No", "❯ 3. No", 1)
	hd.mu.Lock()
	hd.onRead = nil
	hd.sent = nil
	hd.screen = bashSel1
	hd.onKeys = func(keys []any) {
		if len(keys) == 2 && keys[0] == "down" && keys[1] == "down" {
			hd.screen = bashSel3
		}
	}
	hd.mu.Unlock()
	scrBash := admin.do("GET", base+"screen", nil).json()
	digBash, _ := scrBash["digest"].(string)
	instBash, _ := scrBash["instance_id"].(string)
	probeCall.Store(0)
	rEnterSwap := admin.do("POST", base+"reply", map[string]any{"digest": digBash, "instance_id": instBash, "keys": []string{"down", "down", "enter"}, "choice": "No"})
	mustStatus(t, rEnterSwap, http.StatusConflict, "4b instance swap refuses Enter")
	if rEnterSwap.code() != "already_answered" && rEnterSwap.code() != "instance_changed" && rEnterSwap.code() != "cannot_verify" && rEnterSwap.code() != "partial_sent" {
		t.Fatalf("4b enter swap code = %q, want already_answered|instance_changed|cannot_verify|partial_sent (%s)", rEnterSwap.code(), rEnterSwap.Body)
	}
	for _, call := range hd.typed() {
		if strings.Contains(fmt.Sprint(call["keys"]), "enter") {
			t.Fatalf("Enter MUST NOT be sent when instance superseded during arrow move: %v", hd.typed())
		}
	}
}

// Item 5: Foreground process beats suspended old Claude A even when want=sidA;
// descendant cannot beat parent via SID; paneTrackedSession rejects mismatched
// loc.agent (agy -> claude).
func TestReview1_5_ForegroundBeatsSuspendedDescendantCannotBeatParentAndAgentCheck(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111155"
		sidB = "bbbbbbbb-2222-4222-8222-222222222255"
		agyS = "cccccccc-3333-4333-8333-333333333355"
	)
	sock := "/tmp/herdr-item5.sock"
	inHerdr := []convoAnc{{90, "zsh"}, {80, "herdr"}}

	// 5a. Suspended old Claude A (fg=false) vs foreground Claude B (fg=true) with want=sidA.
	suspA := convoProc{pid: 100, start: 10, fg: false, agent: "claude", sid: sidA, herdrPane: "w1:p1", herdrSocket: sock, anc: inHerdr}
	fgB := convoProc{pid: 200, start: 20, fg: true, agent: "claude", sid: sidB, herdrPane: "w1:p1", herdrSocket: sock, anc: inHerdr}
	if p := pickConvoProc([]convoProc{suspA, fgB}, "herdr", "w1:p1", sock, "", "", sidA); p == nil || p.pid != 200 {
		t.Fatalf("foreground Claude B must beat suspended Claude A even when want=sidA, got %+v", p)
	}

	// 5b. Suspended old Claude A vs foreground Codex with want=sidA.
	fgCodex := convoProc{pid: 300, start: 30, fg: true, agent: "codex", sid: sidB, herdrPane: "w1:p1", herdrSocket: sock, anc: inHerdr}
	if p := pickConvoProc([]convoProc{suspA, fgCodex}, "herdr", "w1:p1", sock, "", "", sidA); p == nil || p.pid != 300 {
		t.Fatalf("foreground Codex must beat suspended Claude A even when want=sidA, got %+v", p)
	}

	// 5c. Descendant Claude matching want=sidA MUST NOT beat its parent Claude!
	parent := convoProc{pid: 100, start: 10, fg: false, agent: "claude", sid: sidB, herdrPane: "w1:p1", herdrSocket: sock, anc: inHerdr}
	child := convoProc{pid: 400, start: 40, fg: true, agent: "claude", sid: sidA, herdrPane: "w1:p1", herdrSocket: sock, anc: []convoAnc{{350, "sh"}, {100, "claude"}, {90, "zsh"}, {80, "herdr"}}}
	if p := pickConvoProc([]convoProc{parent, child}, "herdr", "w1:p1", sock, "", "", sidA); p == nil || p.pid != 100 {
		t.Fatalf("descendant Claude must not beat parent Claude via SID match, got %+v", p)
	}

	// 5d. paneTrackedSession & resolveClaudeLogForPane check loc.agent: agy -> claude
	//     must NEVER hand agy's transcript_full.jsonl to Claude verification!
	sess := &term.Session{ID: "s-item5", OwnerID: 1, HostID: 10, HostName: "box", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)
	agyLog := "/home/user/.gemini/antigravity/brain/" + agyS + "/.system_generated/logs/transcript_full.jsonl"
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 500, 900, "agy", agyS, agyLog, "term-1", time.Now())

	claudePane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "claude",
		TerminalID:   "term-1",
		AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidB},
	}
	info := srv.paneClaudeSession(sess, claudePane)
	if info.HasLocated || info.Log != "" || info.Current != sidB {
		t.Fatalf("agy locate record leaked into Claude pane: %+v", info)
	}
	if lp, _ := srv.resolveClaudeLogForPane(sess, sess.ID, claudePane); lp != "" {
		t.Fatalf("resolveClaudeLogForPane returned agy log %q for Claude pane", lp)
	}
}

// Item 6: Monitor env SID does NOT enter approval aliases; taskSID enters only
// for matching (pid, start) background task dirs; cmdScanCommand guards against
// parent PID reuse via PPID + parent start verification.
func TestReview1_6_TaskSIDVsMonitorEnvAndPIDReusePPIDCheck(t *testing.T) {
	const (
		sidCur     = "aaaaaaaa-1111-4111-8111-111111111166"
		sidTask    = "bbbbbbbb-2222-4222-8222-222222222266"
		sidMonitor = "cccccccc-3333-4333-8333-333333333366"
	)
	sock := "/tmp/herdr-item6.sock"
	sess := &term.Session{ID: "s-item6", OwnerID: 1, HostID: 10, HostName: "box", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidCur, "/home/user/.claude/projects/-work/"+sidCur+".jsonl", "term-1", time.Now())

	// Feed both a Monitor command (quiet=true, sidMonitor) and a task-dir command
	// (quiet=false, Task="b1", sidTask) for the SAME process (100, 200), plus a
	// task-dir command for a DIFFERENT start time (100, 999).
	found := map[string][]bgCmd{
		sidMonitor: {{Task: "m-1", Title: "tail -f app.log", quiet: true, ownerPID: 100, ownerStart: 200}},
		sidTask:    {{Task: "b1", Title: "npm run dev", quiet: false, ownerPID: 100, ownerStart: 200}},
		"dddddddd-4444-4444-8444-444444444466": {
			{Task: "b2", Title: "other", quiet: false, ownerPID: 100, ownerStart: 999},
		},
	}
	srv.noteCmdScanAliases(sess, found)

	// Monitor env SID MUST NOT enter approval aliases!
	hpMon := herdr.Pane{ID: "w1:p1", Agent: "claude", TerminalID: "term-1", AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidMonitor}}
	info := srv.paneClaudeSession(sess, hpMon)
	if info.has(sidMonitor) {
		t.Fatalf("Monitor env SID %s must not enter approval aliases: %+v", sidMonitor, info)
	}
	if _, conflict := srv.resolveClaudeLogForPane(sess, sess.ID, hpMon); conflict != "session_conflict" {
		t.Fatalf("Monitor env SID must still fail session_conflict, got conflict=%q", conflict)
	}
	// Mismatched start (100, 999) MUST NOT enter taskSID/aliases!
	if info.has("dddddddd-4444-4444-8444-444444444466") {
		t.Fatalf("mismatched ownerStart taskSID must not enter aliases: %+v", info)
	}
	// Verified same-process taskSID DOES enter aliases!
	if !info.has(sidTask) {
		t.Fatalf("verified same-process taskSID %s missing from aliases: %+v", sidTask, info)
	}

	// Monitor STILL attributes to the pane via (ownerPID, ownerStart) in cmdProber!
	p := newCmdSubProber(nil)
	p.considerProc("w1:p1", "claude", herdr.StatusIdle, sidCur, info.all(), 100, 200)
	p.applyScanResult(time.Now().Add(time.Millisecond), found, nil, nil, true, nil, false, false)
	gotCmds := p.of("w1:p1", sidCur)
	hasMon := false
	for _, c := range gotCmds {
		if c.Task == "m-1" {
			hasMon = true
		}
	}
	if !hasMon {
		t.Fatalf("Monitor command should still be attributed to pane via (ownerPID, ownerStart), got %+v", gotCmds)
	}

	// Verify cmdScanCommand script includes PPID + parent-start re-verification.
	script := cmdScanCommand("w:" + sidCur)
	for _, want := range []string{"_sc_owner_st", "_k_ppid2", "_ow_st2", `$_ost_out" -gt "$st"`} {
		if !strings.Contains(script, want) {
			t.Fatalf("cmdScanCommand missing PID-reuse guard %q", want)
		}
	}
}

// Item 7: Same socket path across two SSH connections with different HostConfig
// or HerdrSessionDir MUST NOT merge or overwrite locate records.
func TestReview1_7_CrossSSHHostConfigAndHerdrInstanceIsolation(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-111111111177"
		sidB = "bbbbbbbb-2222-4222-8222-222222222277"
	)
	sock := "/run/herdr/default.sock"

	srv := &Server{
		herdrSocks: herdrSockets{path: map[string]string{}},
	}
	// Use standalone sessions and verify sameHerdrLocateScope directly for
	// HostConfig, HerdrSessionDir, serverKey, and account isolation.
	s1 := &term.Session{ID: "s1", OwnerID: 1, HostID: 10, HostConfig: "hostA:22@alice", Persistence: "herdr"}
	s1.SetHerdrIdentity(sock, "/tmp/herdr-dir-A")
	s2 := &term.Session{ID: "s2", OwnerID: 1, HostID: 10, HostConfig: "hostB:22@bob", Persistence: "herdr"}
	s2.SetHerdrIdentity(sock, "/tmp/herdr-dir-A")
	s3 := &term.Session{ID: "s3", OwnerID: 1, HostID: 10, HostConfig: "hostA:22@alice", Persistence: "herdr"}
	s3.SetHerdrIdentity(sock, "/tmp/herdr-dir-B")
	s4 := &term.Session{ID: "s4", OwnerID: 1, HostID: 10, HostConfig: "hostA:22@alice", Persistence: "herdr"}
	s4.SetHerdrIdentity(sock, "/tmp/herdr-dir-A")

	for _, ss := range []*term.Session{s1, s2, s3, s4} {
		srv.herdrSocks.set(ss.ID, sock)
	}

	if srv.sameHerdrLocateScope(s1, s2) {
		t.Fatal("different HostConfig must NOT share herdr locate scope")
	}
	if srv.sameHerdrLocateScope(s1, s3) {
		t.Fatal("different HerdrSessionDir must NOT share herdr locate scope")
	}
	if !srv.sameHerdrLocateScope(s1, s4) {
		t.Fatal("identical HostConfig + socket + HerdrSessionDir should share herdr locate scope")
	}

	// Different serverKey or account fingerprint also isolates.
	srv.herdrSocks.setServerAccount(s1.ID, hostAccountID{fingerprint: "fp-a", username: "alice"})
	srv.herdrSocks.setServerAccount(s4.ID, hostAccountID{fingerprint: "fp-b", username: "alice"})
	if srv.sameHerdrLocateScope(s1, s4) {
		t.Fatal("different hostAccountID fingerprint must NOT share herdr locate scope")
	}

	// Verify locatedProcEverywhere with matching scope does NOT overwrite a
	// sibling whose live TerminalID disagrees.
	srv.herdrSocks.setServerAccount(s4.ID, hostAccountID{fingerprint: "fp-a", username: "alice"})
	srv.herdrSocks.setServer(s4.ID, "srv-a", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Panes: []herdr.Pane{{ID: "w1:p1", Agent: "claude", TerminalID: "term-other"}}}, time.Now()
	}, nil)
	t0 := time.Now().Add(-5 * time.Second)
	srv.herdrSocks.setLocatedProc(s4.ID, "w1:p1", 200, 300, "claude", sidB, "/home/user/.claude/projects/-w/"+sidB+".jsonl", "term-other", t0)
	srv.locatedProcEverywhere(s1, "w1:p1", 100, 200, "claude", sidA, "/home/user/.claude/projects/-w/"+sidA+".jsonl", "term-1", t0.Add(time.Second))
	if loc4, ok := srv.herdrSocks.locatedProcOf(s4.ID, "w1:p1"); !ok || loc4.sid != sidB {
		t.Fatalf("sibling with different terminal_id was overwritten: %+v", loc4)
	}
}

// Item 8: Gateway restart proof (a) (post-start log mtime on sole fg Claude,
// valid & invalid), proof (b) (persisted DB observation bound to host_config,
// boot_id, herdr_instance, terminal_id, pid, proc_start — valid & invalid), and
// history cap pinning so herdr's reported SID is never evicted.
func TestReview1_8_GatewayRestartProofAAndProofBAndHerdrPinning(t *testing.T) {
	const (
		sidA    = "aaaaaaaa-1111-4111-8111-111111111188"
		sidB    = "bbbbbbbb-2222-4222-8222-222222222288"
		bootID1 = "11111111-2222-4333-8444-555555555588"
		bootID2 = "99999999-2222-4333-8444-555555555588"
	)
	logB := "/home/user/.claude/projects/-work/" + sidB + ".jsonl"

	// --- Proof (a): post-start log mtime (valid and invalid cases) ---
	t.Run("proof_a_mtime_valid_and_invalid", func(t *testing.T) {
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
		hd.setScreen(makeClaudeBashPromptScreen("echo proof-a"))
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "pane discovered", func() bool {
			hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && hp.Agent == "claude"
		})

		// Process started at btime=1700000000, start=500 ticks @ hz=100 => 1700000005.000s.
		var curProbe atomic.Value
		setProbe := func(p herdrClaudeProbeResult) { curProbe.Store(p) }
		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
			v := curProbe.Load()
			if v == nil {
				return herdrClaudeProbeResult{}, false
			}
			p := v.(herdrClaudeProbeResult)
			p.scanAt = time.Now()
			if p.fgClaude != nil {
				cp := *p.fgClaude
				cp.herdrPane = pane
				cp.herdrSocket = sock
				p.fgClaude = &cp
			}
			return p, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		})

		baseProbe := herdrClaudeProbeResult{
			probed:        true,
			bootID:        bootID1,
			btime:         1700000000,
			hz:            100,
			fgClaudeCount: 1,
			fgClaude:      &convoProc{pid: 100, start: 500, fg: true, agent: "claude", sid: sidB, log: logB},
			logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_pa","name":"Bash","input":{"command":"echo proof-a"}}]}}` + "\n"),
			logOK:         true,
			logSize:       160,
		}
		dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

		// Invalid 1: mtime <= procStart (written BEFORE new process started!) -> refuse fail-closed.
		pOld := baseProbe
		pOld.herdrLogOK = true
		pOld.herdrLogMtimeRaw = "1700000004.900"
		setProbe(pOld)
		rOld := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pa", "keys": []string{"enter"}})
		mustStatus(t, rOld, http.StatusConflict, "proof_a invalid mtime before procStart")
		if rOld.code() != "cannot_verify" && rOld.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_a invalid 1 code = %q, want cannot_verify|%s (%s)", rOld.code(), errCodeApprovalTerminalOnly, rOld.Body)
		}

		// Invalid 2: mtime == procStart (same-second/same-ms tie) -> fail closed.
		pTie := baseProbe
		pTie.herdrLogOK = true
		pTie.herdrLogMtimeRaw = "1700000005.000"
		setProbe(pTie)
		rTie := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pa", "keys": []string{"enter"}})
		mustStatus(t, rTie, http.StatusConflict, "proof_a invalid mtime tie")
		if rTie.code() != "cannot_verify" && rTie.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_a invalid 2 code = %q, want cannot_verify|%s (%s)", rTie.code(), errCodeApprovalTerminalOnly, rTie.Body)
		}

		// Invalid 3: multiple foreground Claude processes in pane -> fail closed.
		pTwo := baseProbe
		pTwo.fgClaudeCount = 2
		pTwo.herdrLogOK = true
		pTwo.herdrLogMtimeRaw = "1700000010.500"
		setProbe(pTwo)
		rTwo := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pa", "keys": []string{"enter"}})
		mustStatus(t, rTwo, http.StatusConflict, "proof_a multiple fg claude")
		if rTwo.code() != "cannot_verify" && rTwo.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_a invalid 3 code = %q, want cannot_verify|%s (%s)", rTwo.code(), errCodeApprovalTerminalOnly, rTwo.Body)
		}

		// Invalid 4: another live Claude process owns sidA -> fail closed.
		pOther := baseProbe
		pOther.otherOwnsHerdrSID = true
		pOther.herdrLogOK = true
		pOther.herdrLogMtimeRaw = "1700000010.500"
		setProbe(pOther)
		rOther := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pa", "keys": []string{"enter"}})
		mustStatus(t, rOther, http.StatusConflict, "proof_a other owns sidA")
		if rOther.code() != "cannot_verify" && rOther.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_a invalid 4 code = %q, want cannot_verify|%s (%s)", rOther.code(), errCodeApprovalTerminalOnly, rOther.Body)
		}

		// Valid: sole fg Claude, no other owner, mtime strictly after procStart -> proves A and allows!
		pValid := baseProbe
		pValid.herdrLogOK = true
		pValid.herdrLogMtimeRaw = "1700000006.250"
		setProbe(pValid)
		scrValid := admin.do("GET", base+"screen", nil).json()
		digValid, _ := scrValid["digest"].(string)
		instValid, _ := scrValid["instance_id"].(string)
		rOK := admin.do("POST", base+"reply", map[string]any{"digest": digValid, "instance_id": instValid, "keys": []string{"enter"}})
		mustStatus(t, rOK, http.StatusOK, "proof 8(a) valid mtime after procStart")
		// A is now recorded in alias cache!
		sess, _ := h.srv.terms.GetAny(id)
		hp, _ := h.srv.herdrSocks.paneOf(id, "w1:p1")
		if info := h.srv.paneClaudeSession(sess, hp); !info.has(sidA) || !info.has(sidB) {
			t.Fatalf("expected sidA recorded into alias cache after proof 8(a), got %+v", info)
		}
	})

	// --- Proof (b): persisted DB observation across gateway restart (valid & invalid) ---
	t.Run("proof_b_db_persisted_valid_and_invalid", func(t *testing.T) {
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
		hd.setScreen(makeClaudeBashPromptScreen("echo proof-b"))
		base, id := herdrReplyEnv(t, h, admin, hd)
		eventually(t, "pane discovered", func() bool {
			hp, ok := h.srv.herdrSocks.paneOf(id, "w1:p1")
			return ok && hp.Agent == "claude"
		})
		sess, _ := h.srv.terms.GetAny(id)

		// Before gateway restart: Corral observed (pid=100, start=500) holding sidA, persisted to DB.
		h.srv.locatedProcEverywhereWithBoot(sess, "w1:p1", 100, 500, "claude", sidA, "/home/user/.claude/projects/-work/"+sidA+".jsonl", "term-1", bootID1, time.Now().Add(-30*time.Second))

		// Simulate gateway restart: wipe in-memory locate cache completely!
		h.srv.herdrSocks.mu.Lock()
		delete(h.srv.herdrSocks.located, id)
		delete(h.srv.herdrSocks.bootID, id)
		h.srv.herdrSocks.mu.Unlock()

		var probeBoot atomic.Value
		probeBoot.Store(bootID2) // First try WRONG boot_id (host rebooted!)
		var probeStart atomic.Int64
		probeStart.Store(500)

		notifyTimingMu.Lock()
		prevProbe := herdrReplyProbeHook
		herdrReplyProbeHook = func(_ context.Context, _ *term.Session, sock, pane, _ string, _ int) (herdrClaudeProbeResult, bool) {
			return herdrClaudeProbeResult{
				probed:        true,
				scanAt:        time.Now(),
				bootID:        probeBoot.Load().(string),
				btime:         1700000000,
				hz:            100,
				fgClaudeCount: 1,
				fgClaude:      &convoProc{pid: 100, start: probeStart.Load(), fg: true, agent: "claude", sid: sidB, log: logB, herdrPane: pane, herdrSocket: sock},
				herdrLogOK:    false, // Force reliance on Proof (b) only!
				logBytes:      []byte(`{"type":"assistant","cwd":"/work","message":{"content":[{"type":"tool_use","id":"toolu_pb","name":"Bash","input":{"command":"echo proof-b"}}]}}` + "\n"),
				logOK:         true,
				logSize:       160,
			}, true
		}
		notifyTimingMu.Unlock()
		t.Cleanup(func() {
			notifyTimingMu.Lock()
			herdrReplyProbeHook = prevProbe
			notifyTimingMu.Unlock()
		})

		dig, _ := admin.do("GET", base+"screen", nil).json()["digest"].(string)

		// Invalid 1: different boot_id -> DB proof fails -> refuses fail-closed!
		rBadBoot := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pb", "keys": []string{"enter"}})
		mustStatus(t, rBadBoot, http.StatusConflict, "proof_b different boot_id")
		if rBadBoot.code() != "cannot_verify" && rBadBoot.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_b bad boot code = %q, want cannot_verify|%s (%s)", rBadBoot.code(), errCodeApprovalTerminalOnly, rBadBoot.Body)
		}

		// Invalid 2: matching boot_id but different proc_start (PID reused!) -> DB proof fails!
		probeBoot.Store(bootID1)
		probeStart.Store(999)
		rBadStart := admin.do("POST", base+"reply", map[string]any{"digest": dig, "instance_id": "toolu_pb", "keys": []string{"enter"}})
		mustStatus(t, rBadStart, http.StatusConflict, "proof_b reused pid")
		if rBadStart.code() != "cannot_verify" && rBadStart.code() != errCodeApprovalTerminalOnly {
			t.Fatalf("proof_b bad start code = %q, want cannot_verify|%s (%s)", rBadStart.code(), errCodeApprovalTerminalOnly, rBadStart.Body)
		}

		// Valid: exact matching host_config + boot_id + herdr_instance + terminal_id + pid + proc_start -> DB proof succeeds -> 200 OK!
		probeStart.Store(500)
		scrOK := admin.do("GET", base+"screen", nil).json()
		digOK, _ := scrOK["digest"].(string)
		instOK, _ := scrOK["instance_id"].(string)
		rOK := admin.do("POST", base+"reply", map[string]any{"digest": digOK, "instance_id": instOK, "keys": []string{"enter"}})
		mustStatus(t, rOK, http.StatusOK, "proof 8(b) valid DB observation across restart")
	})

	// --- History cap pinning: never evict herdr's actively reported SID ---
	t.Run("history_cap_pins_herdr_reported_sid", func(t *testing.T) {
		sock := "/tmp/herdr-pin.sock"
		sess := &term.Session{ID: "s-pin", OwnerID: 1, HostID: 10, HostName: "box", Persistence: "herdr"}
		srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
		srv.herdrSocks.set(sess.ID, sock)
		srv.herdrSocks.setSids(sess.ID, &herdr.Snapshot{
			Agents: []herdr.Pane{{ID: "w1:p1", Agent: "claude", TerminalID: "term-1", AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA}}},
		})
		t0 := time.Now().Add(-time.Minute)
		srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidA, "/home/user/.claude/projects/-w/"+sidA+".jsonl", "term-1", t0)
		for i := 1; i <= maxPaneSIDHistory+10; i++ {
			nextSID := fmt.Sprintf("20000000-0000-4000-8000-%012d", i)
			srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", nextSID, "/home/user/.claude/projects/-w/"+nextSID+".jsonl", "term-1", t0.Add(time.Duration(i)*time.Millisecond))
		}
		hp := herdr.Pane{ID: "w1:p1", Agent: "claude", TerminalID: "term-1", AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Value: sidA}}
		info := srv.paneClaudeSession(sess, hp)
		if !info.has(sidA) {
			t.Fatalf("herdr-reported SID %s was evicted after >16 /clear calls: %+v", sidA, info)
		}
		if lp, conflict := srv.resolveClaudeLogForPane(sess, sess.ID, hp); conflict != "" || lp == "" {
			t.Fatalf("resolveClaudeLogForPane = (%q, %q), want current log with no conflict", lp, conflict)
		}
	})
}

// Item 9: Shared host scan backfills taskSID aliases onto ALL probers (even on
// a second herdr socket), and serveSubagentFromRoot refuses when mainSID is not
// in the pane's current alias set.
func TestReview1_9_SharedHostScanBackfillsAllProbersAndSubagentOpenValidatesMainSID(t *testing.T) {
	const (
		sidA   = "aaaaaaaa-1111-4111-8111-111111111199"
		sidB   = "bbbbbbbb-2222-4222-8222-222222222299"
		sidNew = "cccccccc-3333-4333-8333-333333333399"
	)

	// 9a. Shared host scan fans out to prober on socket 2 and triggers onScanFound!
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	s1 := &term.Session{ID: "s-sock1", OwnerID: 1, HostID: 10, HostConfig: "box:22@u", Persistence: "herdr"}
	s2 := &term.Session{ID: "s-sock2", OwnerID: 1, HostID: 10, HostConfig: "box:22@u", Persistence: "herdr"}
	srv.herdrSocks.set(s1.ID, "/tmp/herdr-1.sock")
	srv.herdrSocks.set(s2.ID, "/tmp/herdr-2.sock")
	srv.herdrSocks.setLocatedProc(s2.ID, "w1:p2", 777, 888, "claude", sidB, "/home/user/.claude/projects/-w/"+sidB+".jsonl", "term-2", time.Now())
	srv.herdrSocks.setServer(s2.ID, "srv-2", 1, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{Agents: []herdr.Pane{{ID: "w1:p2", Agent: "claude", AgentStatus: herdr.StatusWorking, TerminalID: "term-2"}}}, time.Now()
	}, nil)

	p2 := newCmdSubProber(nil)
	p2.setSocket("/tmp/herdr-2.sock")
	p2.setOnScanFound(func(found map[string][]bgCmd) {
		srv.noteCmdScanAliases(s2, found)
	})
	srv.herdrSocks.setCmds(s2.ID, p2)
	p2.considerProc("w1:p2", "claude", herdr.StatusWorking, sidB, []string{sidB}, 777, 888)

	// Simulate shared host scan executed by s1's connection and fanned out to p2.
	found := map[string][]bgCmd{
		sidA: {{Task: "b1", Title: "sleep 60", quiet: false, ownerPID: 777, ownerStart: 888}},
	}
	subs := map[string][]bgAgent{
		sidA: {{ID: "sub1234", What: "old subagent"}},
	}
	p2.applyScanResult(time.Now(), found, subs, nil, true, nil, false, false)

	// Socket 2 MUST have received taskSID=sidA backfilled into herdrSocks!
	info2 := srv.paneClaudeSession(s2, herdr.Pane{ID: "w1:p2", Agent: "claude", TerminalID: "term-2"})
	if !info2.has(sidA) {
		t.Fatalf("second herdr socket did not get taskSID=%s backfilled from shared scan: %+v", sidA, info2)
	}

	// 9b. serveSubagentFromRoot refuses when stale mainSID is NOT in the pane's
	//     current alias set (must not open or append new occupant's directory).
	s2.SetPersistence("herdr")
	// Replace pane w1:p2 occupant with a brand-new process (sidNew).
	srv.herdrSocks.setLocatedProc(s2.ID, "w1:p2", 999, 1111, "claude", sidNew, "/home/user/.claude/projects/-w/"+sidNew+".jsonl", "term-2", time.Now().Add(time.Second))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/s-sock2/conversation/subagent", nil)
	srv.serveSubagentFromRoot(
		rec, req, s2,
		s2.ID+"\x00w1:p2",
		"claude",
		"/home/user/.claude/projects/-w/"+sidA+".jsonl", // stale main log
		sidA, // stale mainSID (not in sidNew's alias set!)
		"abcdef1",
		0, 0, false,
	)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale mainSID subagent open status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "session_changed") {
		t.Fatalf("expected session_changed refusal body, got %s", rec.Body.String())
	}
}

// Item 10: Rewind writes locate cache using scan start time (never overwriting a
// newer locate) and ONLY after PID/SID/foreground validation passes.
func TestReview1_10_RewindUsesScanStartTimeAndWritesAfterChecks(t *testing.T) {
	const (
		sidA = "aaaaaaaa-1111-4111-8111-1111111111aa"
		sidB = "bbbbbbbb-2222-4222-8222-2222222222aa"
	)
	sock := "/tmp/herdr-item10.sock"
	sess := &term.Session{ID: "s-item10", OwnerID: 1, HostID: 10, HostName: "box", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)

	tRewindStart := time.Now().Add(-5 * time.Second)
	tNewerWatcher := tRewindStart.Add(2 * time.Second)

	// Watcher already recorded newer sidB at tNewerWatcher.
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 100, 200, "claude", sidB, "/home/user/.claude/projects/-w/"+sidB+".jsonl", "term-1", tNewerWatcher)

	// Older rewind scan started at tRewindStart finishes late with sidA -> MUST NOT overwrite sidB!
	srv.locatedProcEverywhere(sess, "w1:p1", 100, 200, "claude", sidA, "/home/user/.claude/projects/-w/"+sidA+".jsonl", "term-1", tRewindStart)
	loc, ok := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1")
	if !ok || loc.sid != sidB {
		t.Fatalf("older scan at tRewindStart overwrote newer locate sidB: got %+v", loc)
	}

	// Equal timestamp also MUST NOT overwrite existing pid-bound locate record.
	srv.locatedProcEverywhere(sess, "w1:p1", 100, 200, "claude", sidA, "/home/user/.claude/projects/-w/"+sidA+".jsonl", "term-1", tNewerWatcher)
	loc2, _ := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1")
	if loc2.sid != sidB {
		t.Fatalf("equal timestamp scan overwrote newer locate sidB: got %+v", loc2)
	}
}

// Item 11: 256-pane cap evicts closed panes (or LRU) so new panes are always
// recorded; >1024 subagent candidates across alias sessions truncate per
// session cleanly without dropping the batch or clearing Codex/agy commands.
func TestReview1_11_PaneCapEvictionAndSubagent1024TruncationPreservesCodexAgy(t *testing.T) {
	// 11a. 256-pane cap eviction (closed panes first, then LRU).
	sock := "/tmp/herdr-item11.sock"
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set("s-cap", sock)

	// Mark panes w1:p1..w1:p255 as live; w1:p0 is closed (absent from snapshot).
	livePanes := make([]herdr.Pane, 0, maxLocatedPanes-1)
	for i := 1; i < maxLocatedPanes; i++ {
		livePanes = append(livePanes, herdr.Pane{ID: fmt.Sprintf("w1:p%d", i), Agent: "claude"})
	}
	srv.herdrSocks.setSids("s-cap", &herdr.Snapshot{Panes: livePanes})

	t0 := time.Now().Add(-time.Hour)
	for i := 0; i < maxLocatedPanes; i++ {
		sid := fmt.Sprintf("30000000-0000-4000-8000-%012d", i+1)
		srv.herdrSocks.setLocatedProc("s-cap", fmt.Sprintf("w1:p%d", i), int64(100+i), 200, "claude", sid, "", "", t0.Add(time.Duration(i)*time.Second))
	}
	// Make w1:p0 newest so only closed-pane preference (not LRU) evicts it!
	srv.herdrSocks.setLocatedProc("s-cap", "w1:p0", 100, 200, "claude", "30000000-0000-4000-8000-999999999999", "", "", t0.Add(10*time.Hour))

	// Insert pane #257 -> closed w1:p0 must be evicted and #257 must succeed!
	newSID := "40000000-0000-4000-8000-000000000257"
	srv.herdrSocks.setLocatedProc("s-cap", "w1:p257", 500, 600, "claude", newSID, "", "", t0.Add(11*time.Hour))
	if loc, ok := srv.herdrSocks.locatedProcOf("s-cap", "w1:p257"); !ok || loc.sid != newSID {
		t.Fatalf("pane #257 failed to write after hitting 256 cap: ok=%v loc=%+v", ok, loc)
	}
	if _, stillZero := srv.herdrSocks.locatedProcOf("s-cap", "w1:p0"); stillZero {
		t.Fatal("expected closed pane w1:p0 to be evicted first")
	}

	// Now all 256 entries are live; inserting #258 evicts oldest live pane (w1:p1).
	livePanes = append(livePanes, herdr.Pane{ID: "w1:p257", Agent: "claude"})
	srv.herdrSocks.setSids("s-cap", &herdr.Snapshot{Panes: livePanes})
	newSID2 := "40000000-0000-4000-8000-000000000258"
	srv.herdrSocks.setLocatedProc("s-cap", "w1:p258", 501, 601, "claude", newSID2, "", "", t0.Add(12*time.Hour))
	if loc, ok := srv.herdrSocks.locatedProcOf("s-cap", "w1:p258"); !ok || loc.sid != newSID2 {
		t.Fatalf("pane #258 failed to write under LRU eviction: ok=%v loc=%+v", ok, loc)
	}
	if _, stillOne := srv.herdrSocks.locatedProcOf("s-cap", "w1:p1"); stillOne {
		t.Fatal("expected oldest live pane w1:p1 to be evicted by LRU")
	}

	// 11b. >1024 subagent candidates across 10 alias sessions (10 x 110 = 1100 > 1024):
	//      real shell cmdScanCommand truncates per session without budgetCut,
	//      keeping whole=true so Codex/agy background commands stay intact!
	if runtime.GOOS != "linux" {
		return
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		return
	}
	home := t.TempDir()
	proj := filepath.Join(home, ".claude", "projects", "-work")
	var sids []string
	for sIdx := 0; sIdx < 10; sIdx++ {
		sid := fmt.Sprintf("50000000-0000-4000-8000-%012d", sIdx+1)
		sids = append(sids, sid)
		if err := os.MkdirAll(filepath.Join(proj, sid, "subagents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for fIdx := 0; fIdx < 110; fIdx++ {
			subID := fmt.Sprintf("s%02df%03d", sIdx, fIdx)
			base := filepath.Join(proj, sid, "subagents", "agent-"+subID)
			if err := os.WriteFile(base+".jsonl", []byte(`{"version":"2.1.346"}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			meta := `{"requestShape":"background","finished":true}`
			if fIdx == 109 {
				meta = `{"requestShape":"background","description":"live task"}`
			}
			if err := os.WriteFile(base+".meta.json", []byte(meta), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	cmd := exec.Command(sh, "-c", cmdScanCommand("s:"+strings.Join(sids, ",")))
	cmd.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cmdScanCommand failed: %v (%s)", err, string(out))
	}
	_, whole, budgetCut := parseCmdScanDetail(string(out))
	if !whole || budgetCut {
		t.Fatalf("1100 subagent candidates across 10 alias sessions must truncate per session without budgetCut: whole=%v budgetCut=%v", whole, budgetCut)
	}
	// Verify cmdProber applies the scan cleanly and refreshes Codex/agy commands.
	prober := newCmdSubProber(nil)
	codexSID := "60000000-0000-4000-8000-000000000001"
	prober.consider("w1:p-codex", "codex", herdr.StatusIdle, codexSID)
	now := time.Now().Add(time.Millisecond)
	prober.applyScanResult(now, map[string][]bgCmd{
		codexSID: {{Task: "cx-1", Title: "make test", quiet: true}},
	}, parseBgSubScan(string(out)), nil, whole, nil, false, false)
	if got := prober.of("w1:p-codex", codexSID); len(got) != 1 || got[0].Task != "cx-1" {
		t.Fatalf("Codex background commands lost after multi-session subagent truncation: %+v", got)
	}
}

// Item 12: Agy all-zero UUID sentinel (00000000-0000-0000-0000-000000000000)
// must never enter current session or alias cache, and must not displace a real
// herdr-reported agy session or break agyLogOfPane.
func TestReview1_12_AgyZeroUUIDFilteredFromCacheAndAlerts(t *testing.T) {
	const realAgySID = "77777777-1111-4111-8111-111111111112"
	sock := "/tmp/herdr-item12.sock"
	sess := &term.Session{ID: "s-item12", OwnerID: 1, HostID: 10, HostName: "box", Persistence: "herdr"}
	srv := &Server{herdrSocks: herdrSockets{path: map[string]string{}}}
	srv.herdrSocks.set(sess.ID, sock)

	// 12a. Direct setLocatedProc / recordHerdrLocatedSIDs / noteProcAliasByProc with zero UUID.
	t0 := time.Now()
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 300, 400, "agy", convoNoSession, "", "term-agy", t0)
	if loc, ok := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1"); ok && loc.sid != "" {
		t.Fatalf("zero UUID entered located cache via setLocatedProc: %+v", loc)
	}

	srv.recordHerdrLocatedSIDs(sess, sock, []convoProc{
		{pid: 300, start: 400, fg: true, agent: "agy", sid: convoNoSession, herdrPane: "w1:p1", herdrSocket: sock, anc: []convoAnc{{200, "zsh"}, {100, "herdr"}}},
	}, t0.Add(time.Second))
	if loc, ok := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1"); ok && loc.sid != "" {
		t.Fatalf("zero UUID entered located cache via recordHerdrLocatedSIDs: %+v", loc)
	}

	if list := appendBoundedSID(nil, convoNoSession, 16); len(list) != 0 {
		t.Fatalf("appendBoundedSID accepted zero UUID: %v", list)
	}

	// 12b. Herdr reports realAgySID while locate saw zero UUID -> paneClaudeSession
	//      keeps realAgySID (HasLocated=false), and agyLogOfPane matches realAgySID's log!
	agyPane := herdr.Pane{
		ID:           "w1:p1",
		Agent:        "agy",
		TerminalID:   "term-agy",
		AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: realAgySID},
	}
	info := srv.paneClaudeSession(sess, agyPane)
	if info.HasLocated || info.Current != realAgySID || info.has(convoNoSession) {
		t.Fatalf("zero UUID displaced real agy session: %+v", info)
	}
	realLog := "/home/user/.gemini/antigravity/brain/" + realAgySID + "/.system_generated/logs/transcript_full.jsonl"
	srv.convos.m = map[string]*convoState{
		sess.ID + "\x00w1:p1": {agent: "agy", sid: realAgySID, log: realLog},
	}
	if gotLog, gotSID := srv.agyLogOfPane(sess, agyPane); gotLog != realLog || gotSID != realAgySID {
		t.Fatalf("agyLogOfPane = (%q, %q), want (%q, %q)", gotLog, gotSID, realLog, realAgySID)
	}

	// 12c. Already-located real agy session is NOT wiped when presence lock
	//      temporarily returns zero UUID for the same (pid, start).
	srv.herdrSocks.setLocatedProc(sess.ID, "w1:p1", 300, 400, "agy", realAgySID, realLog, "term-agy", t0.Add(2*time.Second))
	srv.recordHerdrLocatedSIDs(sess, sock, []convoProc{
		{pid: 300, start: 400, fg: true, agent: "agy", sid: convoNoSession, herdrPane: "w1:p1", herdrSocket: sock, anc: []convoAnc{{200, "zsh"}, {100, "herdr"}}},
	}, t0.Add(3*time.Second))
	if loc, ok := srv.herdrSocks.locatedProcOf(sess.ID, "w1:p1"); !ok || loc.sid != realAgySID {
		t.Fatalf("transient zero UUID wiped real same-process agy locate: ok=%v loc=%+v", ok, loc)
	}
}
