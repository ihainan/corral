package web

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

const (
	idleCompactFixtureSID   = "2911db01-1111-4111-8111-111111111111"
	idleCompactPrecompSID   = "9120ac03-2222-4222-8222-222222222222"
	idleCompactAnchorUUID   = "1f5d49a8-6f61-4a47-9fa2-13028dc73869"
	idleCompactBoundaryUUID = "8e0763fe-ed4a-4c95-a622-7258d017856e"
	idleCompactInfoUUID     = "f7cc9da9-451a-4f5a-8b85-2b6f4cc22f46"
	idlePrecompAnchorUUID   = "19c6f487-4196-4e13-b90a-cf94a5191415"
	idlePrecompBoundaryUUID = "5929d313-1861-42ba-87ab-fa822003926f"
	idlePrecompInfoUUID     = "d2d69fe8-ca08-4873-abf6-bf6fbb686a55"
)

func loadJSONLFixture(t *testing.T, name, sid string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, strings.ReplaceAll(line, `"SID"`, `"`+sid+`"`))
	}
	return out
}

func fixtureUpToAnchor(t *testing.T, lines []string, anchorUUID string) []string {
	t.Helper()
	for i, l := range lines {
		if strings.Contains(l, anchorUUID) && strings.Contains(l, `"turn_duration"`) {
			return append([]string(nil), lines[:i+1]...)
		}
	}
	t.Fatalf("anchor %s not found in fixture", anchorUUID)
	return nil
}

func replaceUUIDs(lines []string, pairs ...string) []string {
	r := strings.NewReplacer(pairs...)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = r.Replace(l)
	}
	return out
}

func padCompactSummary(lines []string, extraBytes int) []string {
	pad := strings.Repeat("x", extraBytes)
	out := make([]string, len(lines))
	replaced := false
	for i, l := range lines {
		if !replaced && strings.Contains(l, `"neutral summary text"`) {
			out[i] = strings.Replace(l, `"neutral summary text"`, `"neutral summary text `+pad+`"`, 1)
			replaced = true
		} else {
			out[i] = l
		}
	}
	return out
}

func parseTailArgFromCmd(cmd string) int {
	idx := strings.LastIndex(cmd, " corral ")
	if idx < 0 {
		return 0
	}
	fields := strings.Fields(cmd[idx+len(" corral "):])
	if len(fields) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(fields[0])
	return n
}

func sliceTailBytes(content string, tail int) string {
	if tail <= 0 || len(content) <= tail {
		return content
	}
	return content[len(content)-tail:]
}

// TestIdleCompactRealFixturesParser covers T1–T6, T9–T11, manual /compact with
// Claude Code 2.1.333 bookkeeping/attachments, and safe handling of unknown
// record types at the parser layer.
func TestIdleCompactRealFixturesParser(t *testing.T) {
	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t2Lines := loadJSONLFixture(t, "idle-compact-precomputed-fixture.jsonl", idleCompactPrecompSID)

	// T1: Non-precomputed real idle compaction sequence.
	rec := parseBgTails(bgTailPayload(idleCompactFixtureSID, t1Lines...))[idleCompactFixtureSID]
	if rec.uuid != idleCompactAnchorUUID || !rec.compactOnly || !rec.compactAfterTurn || rec.compactFailed != "" {
		t.Fatalf("T1 idle-compact-fixture: got %+v", rec)
	}
	wantT1UUIDs := []string{idleCompactBoundaryUUID, idleCompactInfoUUID}
	if !reflect.DeepEqual(rec.compactUUIDs, wantT1UUIDs) {
		t.Fatalf("T1 compactUUIDs = %v, want %v", rec.compactUUIDs, wantT1UUIDs)
	}

	// T2: Precomputed real idle compaction sequence (away_summary, derived-from,
	// pr-link, frame-link, api-request-route, invoked_skills).
	rec = parseBgTails(bgTailPayload(idleCompactPrecompSID, t2Lines...))[idleCompactPrecompSID]
	if rec.uuid != idlePrecompAnchorUUID || !rec.compactOnly || !rec.compactAfterTurn || rec.compactFailed != "" {
		t.Fatalf("T2 precomputed-fixture: got %+v", rec)
	}
	wantT2UUIDs := []string{idlePrecompBoundaryUUID, idlePrecompInfoUUID}
	if !reflect.DeepEqual(rec.compactUUIDs, wantT2UUIDs) {
		t.Fatalf("T2 compactUUIDs = %v, want %v", rec.compactUUIDs, wantT2UUIDs)
	}

	// T3: Non-meta user text appended after T1 -> compactOnly=false.
	t3 := append(append([]string{}, t1Lines...),
		`{"type":"user","uuid":"u-t3","isSidechain":false,"message":{"role":"user","content":"please check the deploy"}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t3...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T3 user text after idle compact must NOT be compactOnly: %+v", r)
	}

	// T4: Assistant text appended after T1 -> compactOnly=false.
	t4 := append(append([]string{}, t1Lines...),
		`{"type":"assistant","uuid":"a-t4","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Checked the deploy."}]}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t4...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T4 assistant text after idle compact must NOT be compactOnly: %+v", r)
	}

	// T5: attachment queued_command appended after T1 -> compactOnly=false.
	t5 := append(append([]string{}, t1Lines...),
		`{"type":"attachment","uuid":"att-t5","isSidechain":false,"attachment":{"type":"queued_command","commandMode":"prompt","prompt":"run the test suite"}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t5...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T5 queued_command after idle compact must NOT be compactOnly: %+v", r)
	}

	// T6: <task-notification> user row (and queued_command task-notification / queue-operation)
	// appended after T1 -> compactOnly=false.
	t6User := append(append([]string{}, t1Lines...),
		`{"type":"user","uuid":"u-t6","isSidechain":false,"message":{"role":"user","content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Subagent finished</summary>\n</task-notification>"}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t6User...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T6 <task-notification> user row after idle compact must NOT be compactOnly: %+v", r)
	}
	t6Att := append(append([]string{}, t1Lines...),
		`{"type":"attachment","uuid":"att-t6","isSidechain":false,"attachment":{"type":"queued_command","commandMode":"task-notification","prompt":"<task-notification><task-id>b1</task-id><status>completed</status></task-notification>"}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t6Att...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T6 task-notification attachment after idle compact must NOT be compactOnly: %+v", r)
	}
	t6QueueOp := append(append([]string{}, t1Lines...),
		`{"type":"queue-operation","operation":"enqueue","content":"<task-notification><task-id>b2</task-id><status>completed</status></task-notification>"}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t6QueueOp...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("T6 queue-operation after idle compact must NOT be compactOnly: %+v", r)
	}

	// T9: Non-whitelist attachment (e.g. file) BEFORE compact marker -> compactOnly=false (conservative).
	t9 := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"attachment","uuid":"att-pre-file","isSidechain":false,"attachment":{"type":"file"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-t9","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-t9","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"Summary"}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, t9...))[compactManualSID]; r.compactOnly {
		t.Fatalf("T9 pre-marker file attachment must NOT be compactOnly: %+v", r)
	}

	// T10: Summary row with array message.content and isCompactSummary=true -> neutral.
	t10 := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"ai-title","sessionId":"`+compactManualSID+`"}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-t10","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-arr","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"Session summary block"}]}}`,
		`{"type":"attachment","uuid":"att-t10","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, t10...))[compactManualSID]; !r.compactOnly || !reflect.DeepEqual(r.compactUUIDs, []string{"cb-t10"}) {
		t.Fatalf("T10 array isCompactSummary must be neutral: got %+v", r)
	}

	// T11: API error after compaction with compact_file_reference (and other post-compact
	// attachments) -> compact_failed, both before and after turn_duration flushes.
	t11NoTD := append(append([]string{}, t1Lines...),
		`{"type":"assistant","uuid":"a-err-t11","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t11NoTD...))[idleCompactFixtureSID]; r.compactOnly || r.compactFailed != "compact_failed" || r.compactFailUUID != "a-err-t11" {
		t.Fatalf("T11 (no turn_duration) expected compact_failed: got %+v", r)
	}
	t11WithTD := append(append([]string{}, t11NoTD...),
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-t11","isSidechain":false}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, t11WithTD...))[idleCompactFixtureSID]; r.compactOnly || r.failed != "compact_failed" || r.failedUUID != "a-err-t11" {
		t.Fatalf("T11 (with turn_duration / compactOnlyContextBefore) expected compact_failed: got %+v", r)
	}
	// T11 + T10 combined: array isCompactSummary + compact_file_reference + API error + turn_duration.
	t11ArrWithTD := append(append([]string{}, t10...),
		`{"type":"assistant","uuid":"a-err-t11-arr","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-t11-arr","isSidechain":false}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, t11ArrWithTD...))[compactManualSID]; r.failed != "compact_failed" || r.failedUUID != "a-err-t11-arr" {
		t.Fatalf("T11 with array summary expected compact_failed: got %+v", r)
	}
	// compactOnlyContextBefore conservative checks: pre-marker file attachment or
	// post-marker queued_command must NOT be classified as compact_failed.
	preAttErrWithTD := append(append([]string{}, t9...),
		`{"type":"assistant","uuid":"a-err-pre","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-pre","isSidechain":false}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, preAttErrWithTD...))[compactManualSID]; r.failed != "server_error" {
		t.Fatalf("pre-marker file attachment + API error must stay server_error, got %+v", r)
	}
	queuedErrWithTD := append(append([]string{}, t5...),
		`{"type":"assistant","uuid":"a-err-q","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-q","isSidechain":false}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, queuedErrWithTD...))[idleCompactFixtureSID]; r.failed != "server_error" {
		t.Fatalf("queued_command + API error must stay server_error, got %+v", r)
	}

	// Manual /compact with Claude Code 2.1.333 bookkeeping + post-compact attachments.
	manual333 := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"ai-title","sessionId":"`+compactManualSID+`"}`,
		`{"type":"session-owner","sessionId":"`+compactManualSID+`"}`,
		`{"type":"data-flow-records","sessionId":"`+compactManualSID+`"}`,
	)
	manual333 = append(manual333, compactManualTailLines("cb-manual-333", "")...)
	manual333 = append(manual333,
		`{"type":"attachment","uuid":"att-m-cfr","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"attachment","uuid":"att-m-file","isSidechain":false,"attachment":{"type":"file"}}`,
		`{"type":"attachment","uuid":"att-m-mcp","isSidechain":false,"attachment":{"type":"mcp_instructions_delta"}}`,
		`{"type":"attachment","uuid":"att-m-hook","isSidechain":false,"attachment":{"type":"hook_success"}}`,
		`{"type":"ai-title","sessionId":"`+compactManualSID+`"}`,
		`{"type":"session-owner","sessionId":"`+compactManualSID+`"}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, manual333...))[compactManualSID]; !r.compactOnly || !reflect.DeepEqual(r.compactUUIDs, []string{"cb-manual-333"}) {
		t.Fatalf("manual /compact with 2.1.333 records: got %+v", r)
	}

	// Safety direction: unknown record type with assistant/user message content
	// or with uuid MUST NOT suppress (compactOnly=false).
	unknownWithMsg := append(append([]string{}, t1Lines...),
		`{"type":"future-turn-event","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, unknownWithMsg...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("unknown record carrying message must NOT be compactOnly: %+v", r)
	}
	unknownWithUUID := append(append([]string{}, t1Lines...),
		`{"type":"future-chain-event","uuid":"u-future-1"}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, unknownWithUUID...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("unknown record carrying uuid must NOT be compactOnly: %+v", r)
	}
}

// TestIdleCompactRealFixturesHerdr verifies the herdr bgProber path end-to-end
// using both sanitized real fixtures: T1, T2, T3–T7, T11, manual /compact with
// 2.1.333 rows, and normal completed turns with new turn_duration.
func TestIdleCompactRealFixturesHerdr(t *testing.T) {
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}
	countNotes := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(*notes)
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t1AnchorLines := fixtureUpToAnchor(t, t1Lines, idleCompactAnchorUUID)
	t2Lines := loadJSONLFixture(t, "idle-compact-precomputed-fixture.jsonl", idleCompactPrecompSID)
	t2AnchorLines := fixtureUpToAnchor(t, t2Lines, idlePrecompAnchorUUID)

	setupHerdrSession := func(sessID, sid string) (*term.Session, *store.Host, herdr.Pane, *seenRounds, *bgProber, func([]string) int64) {
		pane := herdr.Pane{
			ID:           "w1:p1",
			WorkspaceID:  "w1",
			Agent:        "claude",
			AgentStatus:  herdr.StatusDone,
			AgentSession: &herdr.AgentSessionInfo{Value: sid},
			Label:        "IdleCompactHerdr",
			TerminalID:   "t-" + sessID,
		}
		snap := &herdr.Snapshot{
			Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
			Panes:      []herdr.Pane{pane},
		}
		h.srv.herdrSocks.path[sessID] = "/tmp/" + sessID + ".sock"
		h.srv.herdrSocks.setServer(sessID, "srv-"+sessID, uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
		rs := newSeenRounds(nil, nil)
		h.srv.herdrSocks.setRounds(sessID, rs)

		var tailMu sync.Mutex
		var currentLog string
		bg := newBgProber(func(_ context.Context, sids []string, tail int) (map[string]bgRecord, error) {
			tailMu.Lock()
			raw := sliceTailBytes(currentLog, tail)
			tailMu.Unlock()
			return parseBgTails([]byte("\n@@corral-bg " + sids[0] + "\n" + raw + "\n")), nil
		})
		bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
			h.srv.maySuppressDone(sessID, p, round, ev)
		})
		h.srv.herdrSocks.setBg(sessID, bg)
		bgCtx, bgCancel := context.WithCancel(context.Background())
		t.Cleanup(bgCancel)
		go bg.run(bgCtx)

		sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
		host := &store.Host{ID: 1, Name: "box1"}
		t.Cleanup(func() {
			h.srv.endSessionAlerts(sess)
			h.srv.notifyWg.Wait()
		})
		runTurn := func(lines []string) int64 {
			rs.changed(pane.ID, herdr.StatusWorking, sid)
			curW, _ := rs.current(pane.ID)
			bg.consider(pane.ID, "claude", herdr.StatusWorking, sid, curW.n)
			tailMu.Lock()
			currentLog = strings.Join(lines, "\n") + "\n"
			tailMu.Unlock()
			rs.changed(pane.ID, herdr.StatusDone, sid)
			curD, _ := rs.current(pane.ID)
			bg.consider(pane.ID, "claude", herdr.StatusDone, sid, curD.n)
			h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
			return curD.n
		}
		return sess, host, pane, rs, bg, runTurn
	}

	// T7: Fresh herdr session (no anchor recorded yet, simulating gateway restart)
	// MUST send done even on T1 fixture.
	_, _, paneT7, rsT7, _, runT7 := setupHerdrSession("herdr-idle-t7", idleCompactFixtureSID)
	resetNotes()
	rT7 := runT7(t1Lines)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || rsT7.isSuppressed(paneT7.ID, rT7) {
		t.Fatalf("T7 herdr without baseline must send done: got=%+v suppressed=%v", got, rsT7.isSuppressed(paneT7.ID, rT7))
	}

	// T1 + >64 KiB widening + manual /compact 2.1.333 + T3–T6 + real completed turn + T11 on herdr.
	_, _, paneA, rsA, bgA, runA := setupHerdrSession("herdr-idle-main", idleCompactFixtureSID)
	sidebarStatus := func(round int64) herdrAgent {
		sum := rsA.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: paneA.ID, Agent: "claude", Session: idleCompactFixtureSID, Status: herdr.StatusDone, Round: round}},
		}}})
		bgA.decorate(&sum)
		return sum.Workspaces[0].Agents[0]
	}

	// Round 1: establish baseline anchor (1f5d49a8-...).
	resetNotes()
	_ = runA(t1AnchorLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr baseline round: got %+v, want 1 done note", got)
	}

	// Round 2 (T1): real idle compaction padded past 64 KiB (~170 KiB) -> widens to 512 KiB and suppresses!
	resetNotes()
	rT1 := runA(padCompactSummary(t1Lines, 170<<10))
	h.srv.notifyWg.Wait()
	if n := countNotes(); n != 0 {
		t.Fatalf("T1 herdr idle compact sent %d notes, want 0", n)
	}
	if ag := sidebarStatus(rT1); ag.Status != herdr.StatusIdle || ag.Failed != "" {
		t.Fatalf("T1 herdr sidebar = %+v, want idle", ag)
	}

	// Round 3: Manual /compact with 2.1.333 metadata + post-compact attachments -> suppressed.
	manualLines := append(append([]string{}, t1AnchorLines...),
		`{"type":"ai-title","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"session-owner","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"data-flow-records","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"user","uuid":"u-mcmd","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-m333-herdr","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"manual"}}`,
		`{"type":"user","uuid":"u-msum","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"neutral summary"}}`,
		`{"type":"user","uuid":"u-mcout","isSidechain":false,"message":{"role":"user","content":"<local-command-stdout>Compacted</local-command-stdout>"}}`,
		`{"type":"attachment","uuid":"att-mcfr","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"attachment","uuid":"att-mfile","isSidechain":false,"attachment":{"type":"file"}}`,
		`{"type":"attachment","uuid":"att-mmcp","isSidechain":false,"attachment":{"type":"mcp_instructions_delta"}}`,
		`{"type":"attachment","uuid":"att-mhook","isSidechain":false,"attachment":{"type":"hook_success"}}`,
		`{"type":"ai-title","sessionId":"`+idleCompactFixtureSID+`"}`,
	)
	resetNotes()
	rManual := runA(manualLines)
	h.srv.notifyWg.Wait()
	if n := countNotes(); n != 0 {
		t.Fatalf("herdr manual /compact 2.1.333 sent %d notes, want 0", n)
	}
	if ag := sidebarStatus(rManual); ag.Status != herdr.StatusIdle {
		t.Fatalf("herdr manual /compact 2.1.333 sidebar = %+v, want idle", ag)
	}

	// Rounds 4–7 (T3, T4, T5, T6): T1 with fresh compact UUIDs + real activity -> sends done!
	activityCases := []struct {
		name string
		tag  string
		line string
	}{
		{"T3 user text", "t3", `{"type":"user","uuid":"u-herdr-t3","isSidechain":false,"message":{"role":"user","content":"follow up question"}}`},
		{"T4 assistant text", "t4", `{"type":"assistant","uuid":"a-herdr-t4","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Follow up answer."}]}}`},
		{"T5 queued_command", "t5", `{"type":"attachment","uuid":"att-herdr-t5","isSidechain":false,"attachment":{"type":"queued_command","commandMode":"prompt","prompt":"also check lint"}}`},
		{"T6 task-notification", "t6", `{"type":"user","uuid":"u-herdr-t6","isSidechain":false,"message":{"role":"user","content":"<task-notification>\n<task-id>sub1</task-id>\n<status>completed</status>\n<summary>Subagent done</summary>\n</task-notification>"}}`},
	}
	for _, tc := range activityCases {
		freshT1 := replaceUUIDs(t1Lines,
			idleCompactBoundaryUUID, "cb-herdr-"+tc.tag,
			idleCompactInfoUUID, "info-herdr-"+tc.tag,
		)
		lines := append(freshT1, tc.line)
		resetNotes()
		_ = runA(lines)
		got = waitForNotes(t, notes, mu, 1, 2*time.Second)
		h.srv.notifyWg.Wait()
		if len(got) != 1 || got[0].Kind != "done" {
			t.Fatalf("%s herdr: got %+v, want 1 done note", tc.name, got)
		}
	}

	// Round 8: Real completed turn (new turn_duration) -> sends done with assistant reply.
	realTurn := append(append([]string{}, t1Lines...),
		`{"type":"user","uuid":"u-herdr-real","isSidechain":false,"message":{"role":"user","content":"finish task"}}`,
		`{"type":"assistant","uuid":"a-herdr-real","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Task finished cleanly."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-herdr-real","isSidechain":false}`,
	)
	resetNotes()
	_ = runA(realTurn)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Task finished cleanly.") {
		t.Fatalf("herdr real completed turn: got %+v, want done note with reply", got)
	}

	// Round 9 (T11): compaction with compact_file_reference + API error + turn_duration -> sends failed (compact_failed).
	t11Herdr := append(append([]string{}, realTurn...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-herdr-t11","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-t11","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"summary"}}`,
		`{"type":"attachment","uuid":"att-cfr-t11","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"assistant","uuid":"a-err-herdr-t11","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-herdr-t11","isSidechain":false}`,
	)
	resetNotes()
	_ = runA(t11Herdr)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("T11 herdr compact API error with compact_file_reference: got %+v, want failed note", got)
	}

	// T2: Precomputed real idle compaction sequence on herdr.
	_, _, paneB, rsB, bgB, runB := setupHerdrSession("herdr-idle-t2", idleCompactPrecompSID)
	resetNotes()
	_ = runB(t2AnchorLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("T2 herdr baseline round: got %+v, want 1 done note", got)
	}

	resetNotes()
	rT2 := runB(padCompactSummary(t2Lines, 240<<10))
	h.srv.notifyWg.Wait()
	if n := countNotes(); n != 0 {
		t.Fatalf("T2 herdr precomputed idle compact sent %d notes, want 0", n)
	}
	sumB := rsB.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
		Agents: []herdrAgent{{PaneID: paneB.ID, Agent: "claude", Session: idleCompactPrecompSID, Status: herdr.StatusDone, Round: rT2}},
	}}})
	bgB.decorate(&sumB)
	if ag := sumB.Workspaces[0].Agents[0]; ag.Status != herdr.StatusIdle {
		t.Fatalf("T2 herdr sidebar = %+v, want idle", ag)
	}
}

// TestIdleCompactRealFixturesTmux verifies the tmux live-tail path end-to-end
// using both sanitized real fixtures: T1, T2, T3–T8 (including >64 KiB tail
// widening to 512 KiB), T11, manual /compact with 2.1.333 rows, and normal
// completed turns.
func TestIdleCompactRealFixturesTmux(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t1AnchorLines := fixtureUpToAnchor(t, t1Lines, idleCompactAnchorUUID)
	t2Lines := loadJSONLFixture(t, "idle-compact-precomputed-fixture.jsonl", idleCompactPrecompSID)
	t2AnchorLines := fixtureUpToAnchor(t, t2Lines, idlePrecompAnchorUUID)

	var logMu sync.Mutex
	logsBySID := map[string]string{}
	var tailsSeen []int
	resetTails := func() {
		logMu.Lock()
		tailsSeen = nil
		logMu.Unlock()
	}
	getTails := func() []int {
		logMu.Lock()
		defer logMu.Unlock()
		return append([]int(nil), tailsSeen...)
	}
	setLog := func(sid string, lines []string) {
		logMu.Lock()
		logsBySID[sid] = strings.Join(lines, "\n") + "\n"
		logMu.Unlock()
	}

	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				tail := parseTailArgFromCmd(cmd)
				logMu.Lock()
				tailsSeen = append(tailsSeen, tail)
				var sid, content string
				for k, v := range logsBySID {
					if strings.Contains(cmd, k) {
						sid, content = k, v
						break
					}
				}
				logMu.Unlock()
				if sid != "" {
					_, _ = ch.Write([]byte("\n@@corral-bg " + sid + "\n" + sliceTailBytes(content, tail)))
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.Password("alice-pass")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	sess, err := h.terms.Start(context.Background(), resv, uid, 21, "box21", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	sess.SetPersistence(store.PersistTmux)
	host := &store.Host{ID: 21, Name: "box21"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 21, hostConfig: ""},
		sessions: map[string]*tmuxWatchedSession{sess.ID: {sess: sess, host: host, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.tmuxWatch.remove(sess)
		h.srv.notifyWg.Wait()
	})

	var roundSeq atomic.Int64
	runTmux := func(paneID, sid string, lines []string) {
		rn := roundSeq.Add(1)
		setLog(sid, lines)
		pane := herdr.Pane{
			ID:           paneID,
			WorkspaceID:  "main",
			Agent:        "claude",
			AgentStatus:  herdr.StatusDone,
			AgentSession: &herdr.AgentSessionInfo{Value: sid},
			Label:        "TmuxIdle",
		}
		w.mu.Lock()
		tracker.panes[paneID] = &tmuxPaneState{
			occupantID: "srv21:" + paneID + ":100:1",
			serverPID:  "2121",
			agent:      "claude",
			sid:        sid,
			status:     herdr.StatusDone,
			round:      rn,
		}
		w.mu.Unlock()
		h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}
	paneStatus := func(paneID string) string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[paneID].status
	}

	// T7 on tmux (pane %1): without baseline, T1 MUST send done and NOT suppress.
	resetNotes()
	runTmux("%1", idleCompactFixtureSID, t1Lines)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || paneStatus("%1") != herdr.StatusDone {
		t.Fatalf("T7 tmux without baseline: got=%+v status=%q, want 1 done note and status=done", got, paneStatus("%1"))
	}

	// Pane %0: baseline -> T1+T8 (>64 KiB widening to 512 KiB) -> manual /compact 2.1.333 -> T3–T6 -> real turn -> T11.
	resetNotes()
	resetTails()
	runTmux("%0", idleCompactFixtureSID, t1AnchorLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux baseline round: got %+v, want 1 done note", got)
	}
	// Normal turn within 64 KiB should only issue a single bgTail read.
	if ts := getTails(); !reflect.DeepEqual(ts, []int{bgTail}) {
		t.Fatalf("tmux normal turn tails = %v, want [%d]", ts, bgTail)
	}

	// T1 + T8: post-anchor compaction payload ~180 KiB (>64 KiB, <512 KiB).
	// tmux widens from bgTail (64 KiB) to bgFar (512 KiB), finds anchor, suppresses done!
	resetNotes()
	resetTails()
	runTmux("%0", idleCompactFixtureSID, padCompactSummary(t1Lines, 180<<10))
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		mu.Unlock()
		t.Fatalf("T1/T8 tmux >64KiB idle compact sent %d notes, want 0 (%+v)", len(*notes), *notes)
	}
	mu.Unlock()
	if st := paneStatus("%0"); st != herdr.StatusIdle {
		t.Fatalf("T1/T8 tmux >64KiB idle compact status = %q, want idle", st)
	}
	if ts := getTails(); !reflect.DeepEqual(ts, []int{bgTail, bgFar}) {
		t.Fatalf("T8 tmux widening tails = %v, want [%d %d]", ts, bgTail, bgFar)
	}

	// Manual /compact with 2.1.333 rows on tmux -> suppressed.
	manualLines := append(append([]string{}, t1AnchorLines...),
		`{"type":"ai-title","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"session-owner","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"data-flow-records","sessionId":"`+idleCompactFixtureSID+`"}`,
		`{"type":"user","uuid":"u-tmcmd","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-m333-tmux","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"manual"}}`,
		`{"type":"user","uuid":"u-tmsum","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"neutral summary"}}`,
		`{"type":"attachment","uuid":"att-tmcfr","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"attachment","uuid":"att-tmfile","isSidechain":false,"attachment":{"type":"file"}}`,
		`{"type":"attachment","uuid":"att-tmmcp","isSidechain":false,"attachment":{"type":"mcp_instructions_delta"}}`,
		`{"type":"attachment","uuid":"att-tmhook","isSidechain":false,"attachment":{"type":"hook_success"}}`,
	)
	resetNotes()
	runTmux("%0", idleCompactFixtureSID, manualLines)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		mu.Unlock()
		t.Fatalf("tmux manual /compact 2.1.333 sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	if st := paneStatus("%0"); st != herdr.StatusIdle {
		t.Fatalf("tmux manual /compact 2.1.333 status = %q, want idle", st)
	}

	// T3–T6 on tmux: appending real activity after T1 -> sends done!
	activityCases := []struct {
		name string
		tag  string
		line string
	}{
		{"T3 user text", "t3", `{"type":"user","uuid":"u-tmux-t3","isSidechain":false,"message":{"role":"user","content":"follow up"}}`},
		{"T4 assistant text", "t4", `{"type":"assistant","uuid":"a-tmux-t4","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Follow up done."}]}}`},
		{"T5 queued_command", "t5", `{"type":"attachment","uuid":"att-tmux-t5","isSidechain":false,"attachment":{"type":"queued_command","commandMode":"prompt","prompt":"run check"}}`},
		{"T6 task-notification", "t6", `{"type":"user","uuid":"u-tmux-t6","isSidechain":false,"message":{"role":"user","content":"<task-notification>\n<task-id>sub2</task-id>\n<status>completed</status>\n<summary>Subagent done</summary>\n</task-notification>"}}`},
	}
	for _, tc := range activityCases {
		freshT1 := replaceUUIDs(t1Lines,
			idleCompactBoundaryUUID, "cb-tmux-"+tc.tag,
			idleCompactInfoUUID, "info-tmux-"+tc.tag,
		)
		resetNotes()
		runTmux("%0", idleCompactFixtureSID, append(freshT1, tc.line))
		got = waitForNotes(t, notes, mu, 1, 2*time.Second)
		h.srv.notifyWg.Wait()
		if len(got) != 1 || got[0].Kind != "done" {
			t.Fatalf("%s tmux: got %+v, want 1 done note", tc.name, got)
		}
	}

	// Real completed turn (new turn_duration) on tmux -> sends done.
	realTurn := append(append([]string{}, t1Lines...),
		`{"type":"user","uuid":"u-tmux-real","isSidechain":false,"message":{"role":"user","content":"ship it"}}`,
		`{"type":"assistant","uuid":"a-tmux-real","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Shipped."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-tmux-real","isSidechain":false}`,
	)
	resetNotes()
	runTmux("%0", idleCompactFixtureSID, realTurn)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux real completed turn: got %+v, want 1 done note", got)
	}

	// T11 on tmux: compaction with compact_file_reference + API error + turn_duration -> sends failed.
	t11Tmux := append(append([]string{}, realTurn...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-tmux-t11","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-tmux-t11","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"summary"}}`,
		`{"type":"attachment","uuid":"att-cfr-tmux-t11","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"assistant","uuid":"a-err-tmux-t11","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-tmux-t11","isSidechain":false}`,
	)
	resetNotes()
	runTmux("%0", idleCompactFixtureSID, t11Tmux)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("T11 tmux compact API error: got %+v, want failed note", got)
	}

	// T2 on tmux (pane %2): precomputed idle compaction padded > 64 KiB (~240 KiB) -> widens and suppresses!
	resetNotes()
	runTmux("%2", idleCompactPrecompSID, t2AnchorLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("T2 tmux baseline round: got %+v, want 1 done note", got)
	}

	resetNotes()
	resetTails()
	runTmux("%2", idleCompactPrecompSID, padCompactSummary(t2Lines, 240<<10))
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		mu.Unlock()
		t.Fatalf("T2 tmux precomputed idle compact sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	if st := paneStatus("%2"); st != herdr.StatusIdle {
		t.Fatalf("T2 tmux precomputed idle compact status = %q, want idle", st)
	}
	if ts := getTails(); !reflect.DeepEqual(ts, []int{bgTail, bgFar}) {
		t.Fatalf("T2 tmux widening tails = %v, want [%d %d]", ts, bgTail, bgFar)
	}
}

// Review #1: Any unknown record carrying assistant/user role, non-empty
// top-level or nested content, message/attachment, or task-notification type
// MUST be treated as real activity (never suppressing Done) on both herdr and tmux.
func TestIdleCompactReview1_UnknownRecordWithContentNotSuppressed(t *testing.T) {
	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t1AnchorLines := fixtureUpToAnchor(t, t1Lines, idleCompactAnchorUUID)

	unknownCases := []struct {
		name string
		tag  string
		line string
	}{
		{"top-level role=assistant + content", "role-asst", `{"type":"future-turn-event","role":"assistant","content":"已完成"}`},
		{"top-level role=user without content", "role-user", `{"type":"future-turn-event","role":"user","text":"next step"}`},
		{"nested non-empty content", "nested-content", `{"type":"future-turn-event","payload":{"content":"nested reply"}}`},
		{"nested role=assistant", "nested-role", `{"type":"future-turn-event","payload":{"role":"assistant","text":"nested role"}}`},
		{"uuid-less task-notification type", "task-notif-type", `{"type":"task-notification","summary":"subagent finished"}`},
	}

	// Parser checks: compactStatusIn and compactOnlyContextBefore.
	for _, tc := range unknownCases {
		withUnknown := append(append([]string{}, t1Lines...), tc.line)
		if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, withUnknown...))[idleCompactFixtureSID]; r.compactOnly {
			t.Fatalf("%s: parser must NOT set compactOnly=true, got %+v", tc.name, r)
		}
		errWithTD := append(append([]string{}, withUnknown...),
			`{"type":"assistant","uuid":"a-err-`+tc.tag+`","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
			`{"type":"system","subtype":"turn_duration","uuid":"td-err-`+tc.tag+`","isSidechain":false}`,
		)
		if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, errWithTD...))[idleCompactFixtureSID]; r.failed != "server_error" {
			t.Fatalf("%s: parser with API error must stay server_error (not compact_failed), got %+v", tc.name, r)
		}
	}

	// End-to-end herdr + tmux checks.
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// A. herdr
	sessID := "herdr-review1"
	pane := herdr.Pane{
		ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev1Herdr", TerminalID: "t-r1h",
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr-r1.sock"
	h.srv.herdrSocks.setServer(sessID, "srv-r1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var curTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), curTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	herdrSess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	herdrHost := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(herdrSess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string) {
		rs.changed(pane.ID, herdr.StatusWorking, idleCompactFixtureSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, idleCompactFixtureSID, curW.n)
		tailMu.Lock()
		curTail = bgTailPayload(idleCompactFixtureSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, idleCompactFixtureSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, idleCompactFixtureSID, curD.n)
		h.srv.onHerdrTransition(herdrSess, herdrHost, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	resetNotes()
	runHerdr(t1AnchorLines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	for _, tc := range unknownCases {
		fresh := replaceUUIDs(t1Lines, idleCompactBoundaryUUID, "cb-r1h-"+tc.tag, idleCompactInfoUUID, "info-r1h-"+tc.tag)
		resetNotes()
		runHerdr(append(fresh, tc.line))
		got := waitForNotes(t, notes, mu, 1, 2*time.Second)
		h.srv.notifyWg.Wait()
		if len(got) != 1 || got[0].Kind != "done" {
			t.Fatalf("herdr %s: got %+v, want 1 done note", tc.name, got)
		}
	}

	// B. tmux
	var tmuxLog atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxLog.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 31, "box31", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 31, Name: "box31"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch, key: tmuxHostKey{ownerID: uid, hostID: 31},
		sessions: map[string]*tmuxWatchedSession{tmuxSess.ID: {sess: tmuxSess, host: tmuxHost, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{tmuxSess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.tmuxWatch.remove(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev1Tmux"}
	var rSeq atomic.Int64
	runTmux := func(lines []string) {
		rn := rSeq.Add(1)
		tmuxLog.Store(string(bgTailPayload(idleCompactFixtureSID, lines...)))
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv31:%0:100:1", serverPID: "3131", agent: "claude", sid: idleCompactFixtureSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	resetNotes()
	runTmux(t1AnchorLines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	for _, tc := range unknownCases {
		fresh := replaceUUIDs(t1Lines, idleCompactBoundaryUUID, "cb-r1t-"+tc.tag, idleCompactInfoUUID, "info-r1t-"+tc.tag)
		resetNotes()
		runTmux(append(fresh, tc.line))
		got := waitForNotes(t, notes, mu, 1, 2*time.Second)
		h.srv.notifyWg.Wait()
		if len(got) != 1 || got[0].Kind != "done" {
			t.Fatalf("tmux %s: got %+v, want 1 done note", tc.name, got)
		}
	}
}

// Review #2: compactOnlyContextBefore MUST start strictly after the previous
// turn_duration baseline (not after an intermediate assistant tool call), and
// MUST return false when no previous turn_duration baseline is present.
func TestIdleCompactReview2_RealTurnWithToolCallAndMissingBaselineNotCompactFailed(t *testing.T) {
	// Real turn: prev turn_duration -> user prompt -> assistant tool_use ->
	// compact_boundary -> compact_file_reference -> API error -> new turn_duration.
	realTurnThenCompactErr := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-r2-prompt","isSidechain":false,"message":{"role":"user","content":"refactor auth"}}`,
		`{"type":"assistant","uuid":"a-r2-tool","isSidechain":false,"message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-r2-mid","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-r2-sum","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"summary"}}`,
		`{"type":"attachment","uuid":"att-r2-cfr","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"assistant","uuid":"a-r2-apierr","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-r2-end","isSidechain":false}`,
	)
	rec := parseBgTails(bgTailPayload(compactManualSID, realTurnThenCompactErr...))[compactManualSID]
	if rec.failed != "server_error" {
		t.Fatalf("real turn + tool_use + mid-turn compact + API error: failed=%q, want server_error (not compact_failed)", rec.failed)
	}

	// Missing prior turn_duration baseline (tail begins directly at compact_boundary).
	noBaselineCompactErr := []string{
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-r2-nobase","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-r2-nb-sum","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"summary"}}`,
		`{"type":"attachment","uuid":"att-r2-nb-cfr","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"assistant","uuid":"a-r2-nb-err","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-r2-nb-end","isSidechain":false}`,
	}
	rec = parseBgTails(bgTailPayload(compactManualSID, noBaselineCompactErr...))[compactManualSID]
	if rec.failed != "server_error" {
		t.Fatalf("missing prior turn_duration baseline: failed=%q, want server_error (not compact_failed)", rec.failed)
	}

	// End-to-end herdr + tmux checks.
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// A. herdr: reports ordinary server_error (NOT compact_failed copy).
	sessID := "herdr-review2"
	pane := herdr.Pane{
		ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Rev2Herdr", TerminalID: "t-r2h",
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr-r2.sock"
	h.srv.herdrSocks.setServer(sessID, "srv-r2", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var curTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), curTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	herdrSess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	herdrHost := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(herdrSess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string) {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		tailMu.Lock()
		curTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curD.n)
		h.srv.onHerdrTransition(herdrSess, herdrHost, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	resetNotes()
	runHerdr(compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	runHerdr(realTurnThenCompactErr)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("herdr real turn with tool_use + API error must NOT report compact_failed: got %+v", got)
	}

	// B. tmux: must NOT rewrite real turn or missing-baseline turn into compact_failed.
	var tmuxLog atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxLog.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 32, "box32", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 32, Name: "box32"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch, key: tmuxHostKey{ownerID: uid, hostID: 32},
		sessions: map[string]*tmuxWatchedSession{tmuxSess.ID: {sess: tmuxSess, host: tmuxHost, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{tmuxSess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.tmuxWatch.remove(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Rev2Tmux"}
	var rSeq atomic.Int64
	runTmux := func(lines []string) {
		rn := rSeq.Add(1)
		tmuxLog.Store(string(bgTailPayload(compactManualSID, lines...)))
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv32:%0:100:1", serverPID: "3232", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	resetNotes()
	runTmux(realTurnThenCompactErr)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux real turn with tool_use + API error must NOT report compact_failed: got %+v", got)
	}

	resetNotes()
	runTmux(noBaselineCompactErr)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux missing baseline + API error must NOT report compact_failed: got %+v", got)
	}
}

// Review #3: Content-less queue-operation bookkeeping rows (e.g. dequeue/popAll)
// are neutral for both compactOnly and compactOnlyContextBefore across herdr and tmux.
func TestIdleCompactReview3_ContentlessQueueOperationIsNeutral(t *testing.T) {
	compactWithDequeue := append(append([]string{}, compactManualRound1Lines...),
		compactManualTailLines("cb-r3-deq", "")...,
	)
	compactWithDequeue = append(compactWithDequeue,
		`{"type":"queue-operation","operation":"dequeue"}`,
		`{"type":"queue-operation","operation":"popAll"}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, compactWithDequeue...))[compactManualSID]; !r.compactOnly || !reflect.DeepEqual(r.compactUUIDs, []string{"cb-r3-deq"}) {
		t.Fatalf("content-less queue-operation must keep compactOnly=true: got %+v", r)
	}

	compactFailWithDequeue := append(append([]string{}, compactWithDequeue...),
		`{"type":"assistant","uuid":"a-r3-deq-err","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-r3-deq-err","isSidechain":false}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, compactFailWithDequeue...))[compactManualSID]; r.failed != "compact_failed" || r.failedUUID != "a-r3-deq-err" {
		t.Fatalf("content-less queue-operation before API error must still be compact_failed: got %+v", r)
	}

	// End-to-end herdr + tmux checks.
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// A. herdr
	sessID := "herdr-review3"
	pane := herdr.Pane{
		ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Rev3Herdr", TerminalID: "t-r3h",
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr-r3.sock"
	h.srv.herdrSocks.setServer(sessID, "srv-r3", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var curTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), curTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	herdrSess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	herdrHost := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(herdrSess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		tailMu.Lock()
		curTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curD.n)
		h.srv.onHerdrTransition(herdrSess, herdrHost, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
		return curD.n
	}

	resetNotes()
	_ = runHerdr(compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	rSup := runHerdr(compactWithDequeue)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, rSup) {
		mu.Unlock()
		t.Fatalf("herdr compact + queue-operation dequeue must suppress: notes=%d suppressed=%v", len(*notes), rs.isSuppressed(pane.ID, rSup))
	}
	mu.Unlock()

	resetNotes()
	_ = runHerdr(compactFailWithDequeue)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("herdr compact fail + queue-operation dequeue: got %+v, want compact_failed", got)
	}

	// B. tmux
	var tmuxLog atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxLog.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 33, "box33", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 33, Name: "box33"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch, key: tmuxHostKey{ownerID: uid, hostID: 33},
		sessions: map[string]*tmuxWatchedSession{tmuxSess.ID: {sess: tmuxSess, host: tmuxHost, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{tmuxSess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.tmuxWatch.remove(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Rev3Tmux"}
	var rSeq atomic.Int64
	runTmux := func(lines []string) {
		rn := rSeq.Add(1)
		tmuxLog.Store(string(bgTailPayload(compactManualSID, lines...)))
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv33:%0:100:1", serverPID: "3333", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}
	paneStatus := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[tmuxPane.ID].status
	}

	resetNotes()
	runTmux(compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	runTmux(compactWithDequeue)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || paneStatus() != herdr.StatusIdle {
		mu.Unlock()
		t.Fatalf("tmux compact + queue-operation dequeue must suppress: notes=%d status=%q", len(*notes), paneStatus())
	}
	mu.Unlock()

	resetNotes()
	runTmux(compactFailWithDequeue)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux compact fail + queue-operation dequeue: got %+v, want compact_failed", got)
	}
}

// Review #4: A second automatic/precomputed compaction under the same
// turn_duration baseline (with no real activity in between) MUST still be
// suppressed on both herdr and tmux; re-reading that second compaction must
// NOT suppress a third round; real activity between the two compactions must
// NOT be suppressed.
func TestIdleCompactReview4_SecondCompactionUnderSameBaselineSuppressed(t *testing.T) {
	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t1AnchorLines := fixtureUpToAnchor(t, t1Lines, idleCompactAnchorUUID)

	// Append a second idle compaction directly after T1 (same turn_duration anchor).
	secondCompactTail := []string{
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-second-r4","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto","precomputed":true}}`,
		`{"type":"user","uuid":"u-sum-second-r4","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"second summary"}}`,
		`{"type":"attachment","uuid":"att-second-r4","isSidechain":false,"attachment":{"type":"compact_file_reference"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-second-r4","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	}
	twoCompacts := append(append([]string{}, t1Lines...), secondCompactTail...)

	// Parser returns ONLY the latest compaction segment's markers.
	rec := parseBgTails(bgTailPayload(idleCompactFixtureSID, twoCompacts...))[idleCompactFixtureSID]
	if !rec.compactOnly || !reflect.DeepEqual(rec.compactUUIDs, []string{"cb-second-r4", "info-second-r4"}) {
		t.Fatalf("two compactions under same baseline: got %+v, want compactUUIDs=[cb-second-r4 info-second-r4]", rec)
	}

	// Standalone second idle informational notice also advances segment markers.
	twoInfos := append(append([]string{}, t1AnchorLines...),
		`{"type":"system","subtype":"informational","uuid":"info-only-1","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired"}`,
		`{"type":"system","subtype":"informational","uuid":"info-only-2","isSidechain":false,"content":"Compacted using a summary written while you were away"}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, twoInfos...))[idleCompactFixtureSID]; !r.compactOnly || !reflect.DeepEqual(r.compactUUIDs, []string{"info-only-2"}) {
		t.Fatalf("two standalone idle informational rows: got %+v, want compactUUIDs=[info-only-2]", r)
	}

	// Real activity between compaction #1 and compaction #2 MUST prevent suppression.
	withActivityBetween := append(append([]string{}, t1Lines...),
		`{"type":"user","uuid":"u-mid-r4","isSidechain":false,"message":{"role":"user","content":"check metrics"}}`,
		`{"type":"assistant","uuid":"a-mid-r4","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Metrics look good."}]}}`,
	)
	withActivityBetween = append(withActivityBetween,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-third-r4","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-third-r4","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired"}`,
	)
	if r := parseBgTails(bgTailPayload(idleCompactFixtureSID, withActivityBetween...))[idleCompactFixtureSID]; r.compactOnly {
		t.Fatalf("real activity between two compactions must NOT be compactOnly: got %+v", r)
	}

	// End-to-end herdr + tmux checks.
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	// A. herdr
	sessID := "herdr-review4"
	pane := herdr.Pane{
		ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev4Herdr", TerminalID: "t-r4h",
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr-r4.sock"
	h.srv.herdrSocks.setServer(sessID, "srv-r4", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var curTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), curTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	herdrSess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	herdrHost := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(herdrSess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, idleCompactFixtureSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, idleCompactFixtureSID, curW.n)
		tailMu.Lock()
		curTail = bgTailPayload(idleCompactFixtureSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, idleCompactFixtureSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, idleCompactFixtureSID, curD.n)
		h.srv.onHerdrTransition(herdrSess, herdrHost, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
		return curD.n
	}

	// Baseline -> 1st compact (suppressed) -> 2nd compact (ALSO suppressed) -> replay 2nd (NOT suppressed) -> activity between (NOT suppressed).
	resetNotes()
	_ = runHerdr(t1AnchorLines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	r1 := runHerdr(t1Lines)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, r1) {
		mu.Unlock()
		t.Fatalf("herdr 1st compaction must suppress: notes=%d suppressed=%v", len(*notes), rs.isSuppressed(pane.ID, r1))
	}
	mu.Unlock()

	resetNotes()
	r2 := runHerdr(twoCompacts)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, r2) {
		mu.Unlock()
		t.Fatalf("herdr 2nd compaction under same baseline must suppress: notes=%d suppressed=%v", len(*notes), rs.isSuppressed(pane.ID, r2))
	}
	mu.Unlock()

	resetNotes()
	_ = runHerdr(twoCompacts)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr re-reading consumed 2nd compaction must NOT suppress: got %+v", got)
	}

	resetNotes()
	_ = runHerdr(withActivityBetween)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr activity between compactions must send done: got %+v", got)
	}

	// B. tmux
	var tmuxLog atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxLog.Load().(string)))
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 34, "box34", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 34, Name: "box34"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch, key: tmuxHostKey{ownerID: uid, hostID: 34},
		sessions: map[string]*tmuxWatchedSession{tmuxSess.ID: {sess: tmuxSess, host: tmuxHost, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{tmuxSess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.tmuxWatch.remove(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev4Tmux"}
	var rSeq atomic.Int64
	runTmux := func(lines []string) {
		rn := rSeq.Add(1)
		tmuxLog.Store(string(bgTailPayload(idleCompactFixtureSID, lines...)))
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv34:%0:100:1", serverPID: "3434", agent: "claude", sid: idleCompactFixtureSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}
	paneStatus := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[tmuxPane.ID].status
	}

	resetNotes()
	runTmux(t1AnchorLines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	runTmux(t1Lines)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || paneStatus() != herdr.StatusIdle {
		mu.Unlock()
		t.Fatalf("tmux 1st compaction must suppress: notes=%d status=%q", len(*notes), paneStatus())
	}
	mu.Unlock()

	resetNotes()
	runTmux(twoCompacts)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || paneStatus() != herdr.StatusIdle {
		mu.Unlock()
		t.Fatalf("tmux 2nd compaction under same baseline must suppress: notes=%d status=%q", len(*notes), paneStatus())
	}
	mu.Unlock()

	resetNotes()
	runTmux(twoCompacts)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux re-reading consumed 2nd compaction must NOT suppress: got %+v", got)
	}

	resetNotes()
	runTmux(withActivityBetween)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux activity between compactions must send done: got %+v", got)
	}
}

// Review #5: tmux tail widening gives each read attempt (64 KiB, then 512 KiB)
// its own timeout budget matching herdr, and fails open without consuming
// compaction markers when the widened read fails.
func TestIdleCompactReview5_TmuxWidenedReadPerAttemptTimeoutAndFailureParity(t *testing.T) {
	oldTmuxWait := tmuxTailReadWait
	tmuxTailReadWait = 180 * time.Millisecond
	defer func() { tmuxTailReadWait = oldTmuxWait }()
	// The fake SSH handler can still be sleeping when the deferred restore runs,
	// so it uses this copy rather than reading the package variable.
	farTimeoutSleep := tmuxTailReadWait + 120*time.Millisecond

	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	t1Lines := loadJSONLFixture(t, "idle-compact-fixture.jsonl", idleCompactFixtureSID)
	t1AnchorLines := fixtureUpToAnchor(t, t1Lines, idleCompactAnchorUUID)
	paddedT1 := padCompactSummary(t1Lines, 180<<10)

	// A. tmux: per-read timeout budget + fail-open on widened read error.
	var cfgMu sync.Mutex
	var curLog string
	var readDelay time.Duration
	var farErrMode string // "", "timeout", "readerr"
	var tailsSeen []int

	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				tail := parseTailArgFromCmd(cmd)
				cfgMu.Lock()
				tailsSeen = append(tailsSeen, tail)
				delay := readDelay
				mode := farErrMode
				content := curLog
				cfgMu.Unlock()
				if tail == bgFar && mode == "timeout" {
					time.Sleep(farTimeoutSleep)
				} else if delay > 0 {
					time.Sleep(delay)
				}
				if tail == bgFar && mode == "readerr" {
					_, _ = ch.Write([]byte("\n@@corral-bg-err " + idleCompactFixtureSID + "\n"))
				} else {
					_, _ = ch.Write([]byte("\n@@corral-bg " + idleCompactFixtureSID + "\n" + sliceTailBytes(content, tail)))
				}
			}
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(&struct{ Status uint32 }{0}))
		}
	})
	client, err := ssh.Dial("tcp", sshSrv.Addr.String(), &ssh.ClientConfig{
		User: "alice", Auth: []ssh.AuthMethod{ssh.Password("alice-pass")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatalf("ssh dial: %v", err)
	}
	defer client.Close()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 35, "box35", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 35, Name: "box35"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch, key: tmuxHostKey{ownerID: uid, hostID: 35},
		sessions: map[string]*tmuxWatchedSession{tmuxSess.ID: {sess: tmuxSess, host: tmuxHost, tracker: tracker}},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{tmuxSess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.endSessionAlerts(tmuxSess)
		h.srv.tmuxWatch.remove(tmuxSess)
		h.srv.notifyWg.Wait()
	})
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev5Tmux"}
	var rSeq atomic.Int64
	runTmux := func(lines []string, delay time.Duration, errMode string) {
		rn := rSeq.Add(1)
		cfgMu.Lock()
		curLog = strings.Join(lines, "\n") + "\n"
		readDelay = delay
		farErrMode = errMode
		tailsSeen = nil
		cfgMu.Unlock()
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv35:%0:100:1", serverPID: "3535", agent: "claude", sid: idleCompactFixtureSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}
	paneStatus := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[tmuxPane.ID].status
	}

	// 1. Establish baseline.
	resetNotes()
	runTmux(t1AnchorLines, 0, "")
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// 2. Widened read fails (timeout): fails open, sends done, does NOT consume T1 markers.
	resetNotes()
	runTmux(paddedT1, 0, "timeout")
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || paneStatus() != herdr.StatusDone {
		t.Fatalf("tmux widened read timeout must fail open with done: got=%+v status=%q", got, paneStatus())
	}

	// 3. Widened read fails (@@corral-bg-err): also fails open with done.
	resetNotes()
	runTmux(paddedT1, 0, "readerr")
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || paneStatus() != herdr.StatusDone {
		t.Fatalf("tmux widened read @@corral-bg-err must fail open with done: got=%+v status=%q", got, paneStatus())
	}

	// 4. Per-read timeout: each of bgTail and bgFar takes 110ms (combined 220ms > 180ms
	//    tmuxTailReadWait, but each individual attempt < 180ms). Must succeed and suppress!
	resetNotes()
	runTmux(paddedT1, 110*time.Millisecond, "")
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || paneStatus() != herdr.StatusIdle {
		mu.Unlock()
		t.Fatalf("tmux per-read timeout widening must suppress: notes=%d status=%q", len(*notes), paneStatus())
	}
	mu.Unlock()
	cfgMu.Lock()
	gotTails := append([]int(nil), tailsSeen...)
	cfgMu.Unlock()
	if !reflect.DeepEqual(gotTails, []int{bgTail, bgFar}) {
		t.Fatalf("tmux per-read widening tails = %v, want [%d %d]", gotTails, bgTail, bgFar)
	}

	// B. herdr parity: widened bgFar read error fails open with done, and
	//    does not consume markers so a subsequent healthy widened read suppresses.
	sessID := "herdr-review5"
	pane := herdr.Pane{
		ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: idleCompactFixtureSID}, Label: "Rev5Herdr", TerminalID: "t-r5h",
	}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path[sessID] = "/tmp/herdr-r5.sock"
	h.srv.herdrSocks.setServer(sessID, "srv-r5", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var hMu sync.Mutex
	var hLog string
	var hFailFar bool
	bg := newBgProber(func(_ context.Context, sids []string, tail int) (map[string]bgRecord, error) {
		hMu.Lock()
		logStr := hLog
		failFar := hFailFar
		hMu.Unlock()
		if tail == bgFar && failFar {
			return nil, context.DeadlineExceeded
		}
		return parseBgTails([]byte("\n@@corral-bg " + sids[0] + "\n" + sliceTailBytes(logStr, tail) + "\n")), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	herdrSess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	herdrHost := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(herdrSess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string, failFar bool) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, idleCompactFixtureSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, idleCompactFixtureSID, curW.n)
		hMu.Lock()
		hLog = strings.Join(lines, "\n") + "\n"
		hFailFar = failFar
		hMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, idleCompactFixtureSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, idleCompactFixtureSID, curD.n)
		h.srv.onHerdrTransition(herdrSess, herdrHost, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
		return curD.n
	}

	resetNotes()
	_ = runHerdr(t1AnchorLines, false)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	_ = runHerdr(paddedT1, true)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr widened read failure must fail open with done: got %+v", got)
	}

	resetNotes()
	rOK := runHerdr(paddedT1, false)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, rOK) {
		mu.Unlock()
		t.Fatalf("herdr subsequent healthy widened read must suppress: notes=%d suppressed=%v", len(*notes), rs.isSuppressed(pane.ID, rOK))
	}
	mu.Unlock()
}
