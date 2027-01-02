package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/term"
)

func pbWebVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func pbWebBytes(field uint64, b []byte) []byte {
	out := pbWebVarint((field << 3) | 2)
	out = append(out, pbWebVarint(uint64(len(b)))...)
	return append(out, b...)
}

func pbWebInt(field uint64, v uint64) []byte {
	out := pbWebVarint(field << 3)
	return append(out, pbWebVarint(v)...)
}

func encodeWebTestPlannerPayload(calls [][3]string) []byte {
	var f20 []byte
	for _, c := range calls {
		var f7 []byte
		if c[0] != "" {
			f7 = append(f7, pbWebBytes(1, []byte(c[0]))...)
		}
		if c[1] != "" {
			f7 = append(f7, pbWebBytes(2, []byte(c[1]))...)
		}
		if c[2] != "" {
			f7 = append(f7, pbWebBytes(3, []byte(c[2]))...)
		}
		f20 = append(f20, pbWebBytes(7, f7)...)
	}
	return pbWebBytes(20, f20)
}

func encodeWebTestToolExecPayload(status int, callID, rawName, argsJSON string) []byte {
	var out []byte
	if status > 0 {
		out = append(out, pbWebInt(4, uint64(status))...)
	}
	var f4 []byte
	if callID != "" {
		f4 = append(f4, pbWebBytes(1, []byte(callID))...)
	}
	if rawName != "" {
		f4 = append(f4, pbWebBytes(2, []byte(rawName))...)
	}
	if argsJSON != "" {
		f4 = append(f4, pbWebBytes(3, []byte(argsJSON))...)
	}
	return append(out, pbWebBytes(5, pbWebBytes(4, f4))...)
}

func TestAgyFullPathAScreenStructuredFieldsAndReadonlySummary(t *testing.T) {
	scr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"🔓 Allow sandbox bypass for command execution?",
		"⚠️ Confirm the command is safe to run outside the sandbox.",
		"  curl -s https://example.com/health",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")
	logBytes := []byte(`{"step_index":7,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"curl -s https://example.com/health","Cwd":"/repo/app","BypassSandbox":true,"toolSummary":"Check health endpoint","IsDaemon":true}}]}` + "\n")

	_, admin, _, base, _ := setupHerdrAgyEnv(t, scr, func() []byte { return logBytes })

	scrResp := admin.do("GET", base+"screen", nil)
	mustStatus(t, scrResp, 200, "GET agy screen")
	j := scrResp.json()
	if j["log_tool_name"] != "Bash" || j["log_command"] != "curl -s https://example.com/health" || j["log_command_kind"] != "command" {
		t.Fatalf("unexpected basic log fields: %v", j)
	}
	if j["log_cwd"] != "/repo/app" || j["log_description"] != "Check health endpoint" || j["log_bypass_sandbox"] != true {
		t.Fatalf("missing structured metadata fields: cwd=%v desc=%v bypass=%v", j["log_cwd"], j["log_description"], j["log_bypass_sandbox"])
	}
	ti, ok := j["log_tool_input"].(map[string]any)
	if !ok {
		t.Fatalf("expected log_tool_input object, got %T (%v)", j["log_tool_input"], j["log_tool_input"])
	}
	if ti["command"] != "curl -s https://example.com/health" || ti["cwd"] != "/repo/app" || ti["description"] != "Check health endpoint" || ti["bypass_sandbox"] != true || ti["run_in_background"] != true {
		t.Fatalf("unexpected log_tool_input payload: %v", ti)
	}
	if _, hasTrunc := j["log_tool_input_truncated"]; hasTrunc {
		t.Fatalf("unexpected log_tool_input_truncated on small payload")
	}

	// Verify >64 KiB tool input sets log_tool_input_truncated=true and preserves
	// compact identity fields (file_path, description) without oversized content.
	writeScr := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Allow creation of this file?",
		"  File: /repo/huge.txt",
		"",
		"› 1. Yes, allow",
		"  2. No",
		"",
		"Enter confirm · Esc cancel",
	}, "\n")
	hugeArgs, _ := json.Marshal(map[string]any{
		"Path":        "/repo/huge.txt",
		"Content":     strings.Repeat("A", 70000),
		"Overwrite":   true,
		"Description": "Huge payload",
	})
	hugeLog := append([]byte(`{"step_index":14,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"write_file","args":`), hugeArgs...)
	hugeLog = append(hugeLog, []byte(`}]}`+"\n")...)
	_, adminBig, _, baseBig, _ := setupHerdrAgyEnv(t, writeScr, func() []byte { return hugeLog })
	bigResp := adminBig.do("GET", baseBig+"screen", nil)
	mustStatus(t, bigResp, 200, "GET agy big write screen")
	bj := bigResp.json()
	if bj["log_tool_input_truncated"] != true || bj["log_description"] != "Huge payload" {
		t.Fatalf("expected log_tool_input_truncated=true and description, got %v", bj)
	}
	bti, ok := bj["log_tool_input"].(map[string]any)
	if !ok {
		t.Fatalf("truncated write_file must keep compact log_tool_input object, got %T (%v)", bj["log_tool_input"], bj["log_tool_input"])
	}
	if bti["file_path"] != "/repo/huge.txt" || bti["edit_mode"] != "overwrite" || bti["description"] != "Huge payload" {
		t.Fatalf("unexpected compact log_tool_input: %v", bti)
	}
	if _, hasContent := bti["content"]; hasContent {
		t.Fatalf("compact log_tool_input must omit oversized content: %v", bti)
	}

	// Verify readonly approval summary surfaces the exact same fields.
	ro := agyReadonlySummaryFromBytes(logBytes, "/fallback")
	if !ro.Complete || ro.Description != "Check health endpoint" || !ro.BypassSandbox || ro.ToolInputTruncated || len(ro.ToolInput) == 0 {
		t.Fatalf("unexpected readonlyApprovalSummary: %+v", ro)
	}

	// Multi-pending readonly summary exposes candidate Description and BypassSandbox.
	multiLog := []byte(`{"step_index":8,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"cmd1","BypassSandbox":true,"toolSummary":"First"}},{"name":"run_command","args":{"CommandLine":"cmd2","toolSummary":"Second"}}]}` + "\n")
	roMulti := agyReadonlySummaryFromBytes(multiLog, "/fallback")
	if roMulti.Complete || len(roMulti.Candidates) != 2 || !roMulti.Candidates[0].BypassSandbox || roMulti.Candidates[0].Description != "First" || roMulti.Candidates[1].Description != "Second" {
		t.Fatalf("unexpected multi readonlyApprovalSummary: %+v", roMulti)
	}

	// AskUserQuestion emits log_asks, log_question_cur, log_question_total and omits log_command.
	// Scrollback mentions Question 1/2 while active dialog is Question 2/2.
	askScr := strings.Join([]string{
		"Question 1/2",
		"Pick environment?",
		"Selected: Staging",
		"────────────────────────────────────────────────────────────",
		"Question 2/2",
		"Deploy now?",
		"",
		"› 1. Yes",
		"  2. No",
		"",
		"Enter confirm · ← Back · Esc cancel",
	}, "\n")
	askLog := []byte(`{"step_index":9,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"ask_question","args":{"Questions":[{"Question":"Pick environment?","Options":[{"Label":"Staging"},{"Label":"Prod"}]},{"Question":"Deploy now?","Options":[{"Label":"Yes"},{"Label":"No"}]}]}}]}` + "\n")
	_, admin2, _, base2, _ := setupHerdrAgyEnv(t, askScr, func() []byte { return askLog })
	askResp := admin2.do("GET", base2+"screen", nil)
	mustStatus(t, askResp, 200, "GET agy ask screen")
	aj := askResp.json()
	if aj["log_tool_name"] != "AskUserQuestion" {
		t.Fatalf("log_tool_name = %v, want AskUserQuestion", aj["log_tool_name"])
	}
	if _, hasCmd := aj["log_command"]; hasCmd {
		t.Fatalf("AskUserQuestion must not emit log_command: %v", aj)
	}
	if asks, ok := aj["log_asks"].([]any); !ok || len(asks) != 2 {
		t.Fatalf("expected log_asks with 2 questions, got %v", aj["log_asks"])
	}
	if aj["log_question_cur"] != float64(2) || aj["log_question_total"] != float64(2) {
		t.Fatalf("expected log_question_cur=2 log_question_total=2, got cur=%v total=%v", aj["log_question_cur"], aj["log_question_total"])
	}
}

func TestAgyFullPathASQLiteTurnStepsEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	// Allow python3 read-only sqlite queries against temp dir in mock SSH server.
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if !strings.Contains(cmd, "python3 -I -c") {
			return nil
		}
		return func(ch ssh.Channel) {
			defer ch.Close()
			c := exec.Command("sh", "-c", cmd)
			out, err := c.Output()
			status := uint32(0)
			if err != nil {
				status = 1
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		}
	})

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-db-steps", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}

	sid := "33333333-4444-4555-8666-777777777777"
	logPath := filepath.Join(root, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs", "transcript_full.jsonl")
	dbPath := filepath.Join(root, ".gemini", "antigravity-cli", "conversations", sid+".db")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}

	argsA := `{"CommandLine":"echo alpha","BypassSandbox":true,"toolSummary":"Alpha"}`
	argsB := `{"CommandLine":"echo beta","BypassSandbox":false,"toolSummary":"Beta"}`
	logBytes := []byte(
		`{"step_index":30,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":` + argsA + `},{"name":"run_command","args":` + argsB + `}]}` + "\n" +
			`{"step_index":31,"type":"GENERIC","content":"beta finished"}` + "\n",
	)
	setTestAgyLogHook(t, func(_ context.Context, _ *term.Session, _ string) ([]byte, bool) {
		return logBytes, true
	})

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB)`); err != nil {
		t.Fatal(err)
	}
	p15 := encodeWebTestPlannerPayload([][3]string{
		{"call-a", "run_command", argsA},
		{"call-b", "run_command", argsB},
	})
	p132A := encodeWebTestToolExecPayload(convo.AgyStepStatusWaiting, "call-a", "run_command", argsA)
	p132B := encodeWebTestToolExecPayload(convo.AgyStepStatusDone, "call-b", "run_command", argsB)
	if _, err := db.Exec(`INSERT INTO steps(idx, step_type, status, step_payload) VALUES (30, 15, 3, ?), (31, 132, 9, ?), (32, 132, 3, ?)`, p15, p132A, p132B); err != nil {
		t.Fatal(err)
	}

	scrA := strings.Join([]string{
		"────────────────────────────────────────────────────────────",
		"Run this command?",
		"  echo alpha",
		"",
		"› 1. Yes, run command",
		"  2. No, and tell Antigravity CLI what to do differently",
		"",
		"Enter confirm · Tab amend · Esc cancel",
	}, "\n")

	// 1. resolveAgyCallV2WithFlushRetry rescues Call 0 via real SQLite read-only query.
	m, _ := h.srv.resolveAgyCallV2WithFlushRetry(context.Background(), sess, sid, logPath, scrA)
	if m.Status != convo.InstanceOK || !strings.HasPrefix(m.CallID, "agy:30:0:Bash:") || !m.BypassSandbox {
		t.Fatalf("resolveAgyCallV2WithFlushRetry = %+v, want InstanceOK for Call 0", m)
	}

	// 2. verifyAgyCallPendingV2 confirms Call 0 is pending.
	vOK, _ := h.srv.verifyAgyCallPendingV2(context.Background(), sess, sid, logPath, m.CallID, scrA, logBytes)
	if vOK.Status != convo.InstanceOK {
		t.Fatalf("verifyAgyCallPendingV2 (waiting) = %+v, want InstanceOK", vOK)
	}

	// 3. Once Call 0 transitions to DONE (3) in SQLite, verifyAgyCallPendingV2 returns InstanceAnswered.
	if _, err := db.Exec(`UPDATE steps SET status = 3 WHERE idx = 31`); err != nil {
		t.Fatal(err)
	}
	vAns, _ := h.srv.verifyAgyCallPendingV2(context.Background(), sess, sid, logPath, m.CallID, scrA, logBytes)
	if vAns.Status != convo.InstanceAnswered {
		t.Fatalf("verifyAgyCallPendingV2 (done in DB) = %+v, want InstanceAnswered", vAns)
	}
}

func TestAgyWaitingSubagentsDiscoveryCacheAndPaneResolution(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	h := newHarness(t)
	adm := h.admin()
	root := t.TempDir()
	srv := h.sshServer(root)

	var pyCalls atomic.Int32
	srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
		if !strings.Contains(cmd, "python3 -I -c") || !strings.Contains(cmd, "has_waiting_steps") {
			return nil
		}
		return func(ch ssh.Channel) {
			defer ch.Close()
			pyCalls.Add(1)
			c := exec.Command("sh", "-c", cmd)
			out, err := c.Output()
			status := uint32(0)
			if err != nil {
				status = 1
			}
			if len(out) > 0 {
				_, _ = ch.Write(out)
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		}
	})

	r := adm.do("POST", "/api/hosts", map[string]any{
		"name": "agy-wait-sub", "address": "127.0.0.1", "port": srv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass",
	})
	mustStatus(t, r, 201, "host")
	hostID := int64(r.json()["id"].(float64))
	r = adm.do("POST", "/api/sessions", map[string]any{"host_id": hostID})
	mustStatus(t, r, 201, "session")
	sessID := r.json()["id"].(string)
	uid := int64(adm.do("GET", "/api/me", nil).json()["id"].(float64))
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatal(err)
	}
	sess.SetPersistence("herdr")

	parentSID := "aaaaaaaa-1111-4111-8111-111111111111"
	child1SID := "bbbbbbbb-2222-4222-8222-222222222222"
	grand2SID := "cccccccc-3333-4333-8333-333333333333"
	killedSID := "dddddddd-4444-4444-8444-444444444444"
	idleSID := "eeeeeeee-5555-4555-8555-555555555555"
	otherSID := "ffffffff-6666-4666-8666-666666666666"

	baseDir := filepath.Join(root, ".gemini", "antigravity-cli")
	logPath := filepath.Join(baseDir, "brain", parentSID, ".system_generated", "logs", "transcript_full.jsonl")
	sumDBPath := filepath.Join(baseDir, "conversation_summaries.db")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}

	st := &convoState{
		agent:  "agy",
		sid:    parentSID,
		log:    logPath,
		pane:   "w1:parent",
		status: "busy",
		parser: convo.New("agy"),
	}

	// 1. Guard: no active subagents and no cached waiting subs -> ZERO calls.
	if got := h.srv.agyWaitingSubagents(context.Background(), sess, st, false); len(got) != 0 {
		t.Fatalf("expected nil when hasActiveSubagents=false, got %+v", got)
	}
	if pyCalls.Load() != 0 {
		t.Fatalf("pyCalls = %d, want 0 when guarded", pyCalls.Load())
	}

	// 2. Missing conversation_summaries.db -> SFTP notExist -> ZERO python3 execs.
	if got := h.srv.agyWaitingSubagents(context.Background(), sess, st, true); len(got) != 0 {
		t.Fatalf("expected nil when DB missing, got %+v", got)
	}
	if pyCalls.Load() != 0 {
		t.Fatalf("pyCalls = %d, want 0 when DB does not exist", pyCalls.Load())
	}

	// 3. Create real conversation_summaries.db + conversation_parents.
	db, err := sql.Open("sqlite", sumDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			agent_name TEXT,
			title TEXT,
			parent_conversation_id TEXT,
			spawner_conversation_id TEXT,
			has_waiting_steps INTEGER,
			killed INTEGER,
			last_modified_time TEXT
		);
		CREATE TABLE conversation_parents (
			conversation_id TEXT,
			parent_conversation_id TEXT
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO conversation_summaries VALUES
		(?, 'Backend Worker', 'Fix auth', ?, '', 1, 0, '2026-12-29T10:02:00Z'),
		(?, 'Deep Helper', 'Check DB', '', '', 1, 0, '2026-12-29T10:01:00Z'),
		(?, 'Killed Worker', 'Dead', ?, '', 1, 1, '2026-12-29T10:03:00Z'),
		(?, 'Idle Worker', 'Done', ?, '', 0, 0, '2026-12-29T10:04:00Z'),
		(?, 'Unrelated', 'Other', '99999999-9999-4999-8999-999999999999', '', 1, 0, '2026-12-29T10:05:00Z')
	`, child1SID, parentSID, grand2SID, killedSID, parentSID, idleSID, parentSID, otherSID)
	if err != nil {
		t.Fatal(err)
	}
	// Link grand2SID as child of child1SID via conversation_parents (depth 2).
	if _, err := db.Exec(`INSERT INTO conversation_parents VALUES (?, ?)`, grand2SID, child1SID); err != nil {
		t.Fatal(err)
	}

	// Register live herdr panes:
	// - w1:parent runs parentSID (must never match)
	// - w1:child1 uniquely runs child1SID -> must resolve SessionID & Pane
	// - w1:dup1 and w1:dup2 BOTH run grand2SID -> ambiguous, must leave SessionID & Pane empty
	h.srv.herdrSocks.set(sess.ID, "/tmp/test-herdr-sub.sock")
	h.srv.herdrSocks.setServer(sess.ID, "agy-sub-srv", uid, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{
			Panes: []herdr.Pane{
				{ID: "w1:parent", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: parentSID}},
				{ID: "w1:child1", Agent: "agy", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: child1SID}},
				{ID: "w1:dup1", Agent: "agy", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: grand2SID}},
				{ID: "w1:dup2", Agent: "agy", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: grand2SID}},
			},
		}, time.Now()
	}, nil)

	// Expire throttle so next call queries the newly created DB.
	st.agyWaitSubStatAt = time.Time{}
	got := h.srv.agyWaitingSubagents(context.Background(), sess, st, true)
	if pyCalls.Load() != 1 {
		t.Fatalf("pyCalls = %d, want 1", pyCalls.Load())
	}
	if len(got) != 2 {
		t.Fatalf("got %d waiting subagents (%+v), want 2 (child1 + grand2)", len(got), got)
	}
	if got[0].ID != child1SID || got[0].AgentName != "Backend Worker" || got[0].Title != "Fix auth" || got[0].SessionID != sess.ID || got[0].Pane != "w1:child1" {
		t.Fatalf("unexpected waiting subagent[0]: %+v", got[0])
	}
	if got[1].ID != grand2SID || got[1].AgentName != "Deep Helper" || got[1].Title != "Check DB" || got[1].SessionID != "" || got[1].Pane != "" {
		t.Fatalf("ambiguous waiting subagent[1] must leave Pane/SessionID empty: %+v", got[1])
	}

	// 4. Stat cache hit within 15s (after 3s busy throttle expires) -> ZERO extra python3 calls,
	// AND re-resolves live panes dynamically!
	h.srv.herdrSocks.setServer(sess.ID, "agy-sub-srv", uid, func() (*herdr.Snapshot, time.Time) {
		return &herdr.Snapshot{
			Panes: []herdr.Pane{
				{ID: "w1:parent", Agent: "agy", AgentStatus: herdr.StatusWorking, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: parentSID}},
				{ID: "w1:child1", Agent: "agy", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: child1SID}},
				{ID: "w1:grand2", Agent: "agy", AgentStatus: herdr.StatusBlocked, AgentSession: &herdr.AgentSessionInfo{Agent: "agy", Value: grand2SID}},
			},
		}, time.Now()
	}, nil)
	st.agyWaitSubStatAt = time.Now().Add(-5 * time.Second)
	got2 := h.srv.agyWaitingSubagents(context.Background(), sess, st, true)
	if pyCalls.Load() != 1 {
		t.Fatalf("expected stat cache hit with 0 extra python3 calls, got pyCalls=%d", pyCalls.Load())
	}
	if len(got2) != 2 || got2[1].Pane != "w1:grand2" || got2[1].SessionID != sess.ID {
		t.Fatalf("expected dynamic pane re-resolution on cache hit, got %+v", got2)
	}

	// Verify JSON wire format of convoAnswer.WaitingSubagents.
	b, err := json.Marshal(convoAnswer{Available: true, WaitingSubagents: got2, Entries: []convo.Entry{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"waiting_subagents":[`) || !strings.Contains(string(b), `"agent_name":"Backend Worker"`) {
		t.Fatalf("unexpected JSON serialization: %s", string(b))
	}
}
