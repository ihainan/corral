package web

import (
	"context"
	"io"
	"net/http"
	"reflect"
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

// Real Claude Code 2.1.312 lines adapted from .brief/compact-manual.jsonl
// (trimming only large prompt_snapshot / skill_listing attachment payloads).
const compactManualSID = "0eccbbb8-bae9-414f-953e-d5bc2fc81516"

var compactManualRound1Lines = []string{
	`{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":"first question"},"uuid":"dec84f57-1111-4111-8111-111111111111","timestamp":"2026-12-10T14:51:58.000Z","sessionId":"` + compactManualSID + `"}`,
	`{"parentUuid":"89dddc8f-e6c4-4b73-b31f-adda5bf6edfd","isSidechain":false,"type":"assistant","message":{"id":"msg_mock0002","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"Reply ONE."}],"stop_reason":"end_turn"},"uuid":"447c69b1-62f7-4fa7-bf3e-e4e3ce59d9c3","timestamp":"2026-12-10T14:52:07.000Z","sessionId":"` + compactManualSID + `"}`,
	`{"parentUuid":"b1934242-00cf-4a3c-96c4-678852a9d429","isSidechain":false,"type":"system","subtype":"turn_duration","durationMs":10113,"messageCount":14,"timestamp":"2026-12-10T14:52:08.397Z","uuid":"16b5d2ad-c48d-424f-991b-9e18c2ddaef5","isMeta":false,"sessionId":"` + compactManualSID + `"}`,
}

func compactManualTailLines(boundaryUUID, args string) []string {
	cmdText := "/compact"
	if args != "" {
		cmdText = "/compact " + args
	}
	return []string{
		`{"type":"last-prompt","lastPrompt":"first question","leafUuid":"16b5d2ad-c48d-424f-991b-9e18c2ddaef5","sessionId":"` + compactManualSID + `"}`,
		`{"type":"mode","mode":"normal","sessionId":"` + compactManualSID + `"}`,
		`{"type":"permission-mode","permissionMode":"auto","sessionId":"` + compactManualSID + `"}`,
		`{"type":"atis-latch","atis":"","sessionId":"` + compactManualSID + `"}`,
		`{"type":"file-history-snapshot","messageId":"ccd3a4e3-f491-423e-94b2-7f7011a51754","snapshot":{"messageId":"ccd3a4e3-f491-423e-94b2-7f7011a51754","trackedFileBackups":{}},"isSnapshotUpdate":false}`,
		`{"parentUuid":"16b5d2ad-c48d-424f-991b-9e18c2ddaef5","isSidechain":false,"promptId":"19082cb6-19f3-49c1-9571-10c10c832995","type":"user","message":{"role":"user","content":"` + cmdText + `"},"uuid":"ccd3a4e3-f491-423e-94b2-7f7011a51754","timestamp":"2026-12-10T14:52:33.532Z","sessionId":"` + compactManualSID + `"}`,
		`{"type":"last-prompt","lastPrompt":"` + cmdText + `","leafUuid":"ccd3a4e3-f491-423e-94b2-7f7011a51754","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":null,"logicalParentUuid":"16b5d2ad-c48d-424f-991b-9e18c2ddaef5","isSidechain":false,"type":"system","subtype":"compact_boundary","content":"Conversation compacted","level":"info","compactMetadata":{"trigger":"manual","preTokens":1020,"postTokens":2791,"cumulativeDroppedTokens":0,"durationMs":12074},"uuid":"` + boundaryUUID + `","timestamp":"2026-12-10T14:52:45.624Z","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"` + boundaryUUID + `","isSidechain":false,"type":"user","message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. Summary of the conversation so far: the user asked a question and got ONE."},"isVisibleInTranscriptOnly":true,"isCompactSummary":true,"uuid":"4bf8ebfb-1f1a-44d3-8fdd-161fce52d5f0","timestamp":"2026-12-10T14:52:45.611Z","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"4bf8ebfb-1f1a-44d3-8fdd-161fce52d5f0","isSidechain":false,"type":"user","message":{"role":"user","content":"<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user.</local-command-caveat>"},"isMeta":true,"uuid":"f39b4dcb-9496-4e26-bd52-3b63c31cab65","timestamp":"2026-12-10T14:52:33.538Z","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"f39b4dcb-9496-4e26-bd52-3b63c31cab65","isSidechain":false,"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>\n            <command-message>compact</command-message>\n            <command-args>` + args + `</command-args>"},"uuid":"6428329d-4c3a-4311-89a7-d958e3d2382c","timestamp":"2026-12-10T14:52:33.537Z","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"6428329d-4c3a-4311-89a7-d958e3d2382c","isSidechain":false,"type":"user","message":{"role":"user","content":"<local-command-stdout>\u001b[2mCompacted (ctrl+o to see full summary)\u001b[22m</local-command-stdout>"},"uuid":"86b5209a-4e63-41fd-a65c-94979cb3bf8f","timestamp":"2026-12-10T14:52:45.723Z","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"86b5209a-4e63-41fd-a65c-94979cb3bf8f","isSidechain":false,"type":"attachment","attachment":{"type":"environment","snapshot":{"workingDirectory":"/home/alice/cccompact"}},"uuid":"70f51190-3bf0-41dc-9cdb-a0f2f7284e19","sessionId":"` + compactManualSID + `"}`,
		`{"parentUuid":"70f51190-3bf0-41dc-9cdb-a0f2f7284e19","isSidechain":false,"type":"attachment","attachment":{"type":"model","identity":{"modelId":"claude-opus-5-5"}},"uuid":"3581cdc3-1111-4111-8111-111111111111","sessionId":"` + compactManualSID + `"}`,
	}
}

func bgTailPayload(sid string, lines ...string) []byte {
	return []byte("\n@@corral-bg " + sid + "\n" + strings.Join(lines, "\n") + "\n")
}

func TestParseBgTailsCompact(t *testing.T) {
	// 1. Real manual /compact after turn_duration.
	fullManual := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("02324725-1e3e-4c7c-a58f-29a64c5134d3", "")...)
	rec := parseBgTails(bgTailPayload(compactManualSID, fullManual...))[compactManualSID]
	if !rec.compactOnly || !reflect.DeepEqual(rec.compactUUIDs, []string{"02324725-1e3e-4c7c-a58f-29a64c5134d3"}) || !rec.compactAfterTurn || rec.compactFailed != "" {
		t.Fatalf("manual /compact: got %+v", rec)
	}

	// 2. Manual /compact with arguments.
	withArgs := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-args-1", "focus on auth")...)
	rec = parseBgTails(bgTailPayload(compactManualSID, withArgs...))[compactManualSID]
	if !rec.compactOnly || !reflect.DeepEqual(rec.compactUUIDs, []string{"cb-args-1"}) || rec.compactFailed != "" {
		t.Fatalf("manual /compact with args: got %+v", rec)
	}

	// 3. Tail without turn_duration (e.g. 64 KiB truncation) MUST NOT be compactOnly or compactFailed (Codex #1).
	noTurnDur := append([]string{compactManualRound1Lines[0], compactManualRound1Lines[1]}, compactManualTailLines("cb-notd-1", "")...)
	rec = parseBgTails(bgTailPayload(compactManualSID, noTurnDur...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "" {
		t.Fatalf("tail without turn_duration must not suppress or fail: got %+v", rec)
	}

	// 4. Idle compaction (compact_boundary + informational "Compacted while idle...") records BOTH UUIDs (Codex #4).
	idleLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-idle-1","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-1","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
		`{"type":"system","subtype":"informational","uuid":"info-idle-1","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, idleLines...))[compactManualSID]
	if !rec.compactOnly || !reflect.DeepEqual(rec.compactUUIDs, []string{"cb-idle-1", "info-idle-1"}) || rec.compactFailed != "" {
		t.Fatalf("idle compaction: got %+v", rec)
	}

	// 5. Idle compaction via informational row alone ("Compacted using a summary written while you were away...").
	awayLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"informational","uuid":"info-away-1","isSidechain":false,"content":"Compacted using a summary written while you were away · turn off with \"idleCompaction\": false","level":"notice"}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, awayLines...))[compactManualSID]
	if !rec.compactOnly || !reflect.DeepEqual(rec.compactUUIDs, []string{"info-away-1"}) || rec.compactFailed != "" {
		t.Fatalf("away idle compaction: got %+v", rec)
	}

	// 6. Mid-turn auto-compact followed by real assistant reply (with and without new turn_duration).
	midTurnNoTD := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-real-2","isSidechain":false,"message":{"role":"user","content":"refactor auth"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-mid-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-2","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"Summary..."}}`,
		`{"type":"assistant","uuid":"a-real-2","isSidechain":false,"message":{"content":[{"type":"text","text":"Refactored auth."}]}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, midTurnNoTD...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "" {
		t.Fatalf("mid-turn auto-compact (before turn_duration): got %+v, want compactOnly=false", rec)
	}
	midTurnWithTD := append(midTurnNoTD, `{"type":"system","subtype":"turn_duration","uuid":"td-2","isSidechain":false}`)
	rec = parseBgTails(bgTailPayload(compactManualSID, midTurnWithTD...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "" || rec.said != "Refactored auth." {
		t.Fatalf("mid-turn auto-compact (with turn_duration): got %+v, want said='Refactored auth.'", rec)
	}

	// 7. Real user prompt followed by auto compact_boundary (no assistant yet) -> NOT compactOnly.
	midTurnPending := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-real-3","isSidechain":false,"message":{"role":"user","content":"explain auth"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-mid-2","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-3","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"Summary..."}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, midTurnPending...))[compactManualSID]
	if rec.compactOnly {
		t.Fatalf("real user prompt + mid-turn auto-compact must NOT be compactOnly: %+v", rec)
	}

	// 8. Sidechain compact_boundary is ignored.
	sidechainCompact := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-sub-1","isSidechain":true,"compactMetadata":{"trigger":"auto"}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, sidechainCompact...))[compactManualSID]
	if rec.compactOnly {
		t.Fatalf("sidechain compact_boundary must NOT set compactOnly: %+v", rec)
	}

	// 9. Compact failure via <local-command-stderr> (without compact_boundary, no new turn_duration).
	stderrFailNoCB := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-cmd-1","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-cav-1","isSidechain":false,"isMeta":true,"message":{"role":"user","content":"<local-command-caveat>caveat</local-command-caveat>"}}`,
		`{"type":"user","uuid":"u-env-1","isSidechain":false,"message":{"role":"user","content":"<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args></command-args>"}}`,
		`{"type":"user","uuid":"u-err-1","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: Error during compaction: Conversation too long</local-command-stderr>"}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, stderrFailNoCB...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "compact_failed" || rec.compactFailUUID != "u-err-1" {
		t.Fatalf("stderr failure (no compact_boundary): got %+v", rec)
	}

	// 10. Compact failure via <local-command-stderr> WITH a compact_boundary before it.
	stderrFailWithCB := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-err-1","isSidechain":false,"compactMetadata":{"trigger":"manual"}}`,
		`{"type":"user","uuid":"u-err-2","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: compaction failed</local-command-stderr>"}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, stderrFailWithCB...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "compact_failed" || rec.compactFailUUID != "u-err-2" {
		t.Fatalf("stderr failure (with compact_boundary): got %+v", rec)
	}

	// 11. Compact failure via <local-command-stderr> followed by a new turn_duration.
	stderrFailWithTD := append(append([]string{}, stderrFailNoCB...),
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-1","isSidechain":false}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, stderrFailWithTD...))[compactManualSID]
	if rec.compactOnly || rec.failed != "compact_failed" {
		t.Fatalf("stderr failure (with turn_duration): got %+v", rec)
	}

	// 12. Compact failure via API error row (without new turn_duration, and with new turn_duration).
	apiErrNoTD := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-cmd-2","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"assistant","uuid":"a-err-1","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, apiErrNoTD...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "compact_failed" || rec.compactFailUUID != "a-err-1" {
		t.Fatalf("API error during /compact (no turn_duration): got %+v", rec)
	}
	apiErrWithTD := append(append([]string{}, apiErrNoTD...),
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-2","isSidechain":false}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, apiErrWithTD...))[compactManualSID]
	if rec.compactOnly || rec.failed != "compact_failed" {
		t.Fatalf("API error during /compact (with turn_duration): got %+v", rec)
	}

	// 13. Real user prose quoting <local-command-stderr> must NOT trigger compact failure.
	proseQuote := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-quote","isSidechain":false,"message":{"role":"user","content":"Why did it print <local-command-stderr>boom</local-command-stderr>?"}}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, proseQuote...))[compactManualSID]
	if rec.compactOnly || rec.compactFailed != "" {
		t.Fatalf("prose quoting <local-command-stderr> must not trigger compact failure: %+v", rec)
	}
}

func TestNotifyCompactSuppressionAndFailure(t *testing.T) {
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

	sessID := "compact-herdr-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Compact Task",
		TerminalID:   "t-compact",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-compact.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-compact", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)

	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	setTail := func(lines ...string) {
		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
	}

	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	bg.setOnInterrupt(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.mayMarkRoundInterrupted(sessID, p, round, ev)
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	runWorkingToDone := func(lines []string) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curWork, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curWork.n)
		setTail(lines...)
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curDone, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curDone.n)
		h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
		return curDone.n
	}

	sidebarStatus := func(round int64) herdrAgent {
		sum := rs.withSeen(herdrSummary{Workspaces: []herdrWorkspace{{
			Agents: []herdrAgent{{PaneID: pane.ID, Agent: "claude", Session: compactManualSID, Status: herdr.StatusDone, Round: round}},
		}}})
		bg.decorate(&sum)
		return sum.Workspaces[0].Agents[0]
	}

	// 1. Round 1: normal question + reply -> sends "done" notification with "Reply ONE.".
	resetNotes()
	r1 := runWorkingToDone(compactManualRound1Lines)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Reply ONE.") {
		t.Fatalf("round 1 normal turn: got %+v, want 1 done note with Reply ONE.", got)
	}
	if ag := sidebarStatus(r1); ag.Status != herdr.StatusDone {
		t.Fatalf("round 1 sidebar status = %q, want done", ag.Status)
	}

	// 2. Round 2: manual /compact -> suppressed, NO push, sidebar is idle (not done, not interrupted).
	resetNotes()
	manualLines := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("02324725-1e3e-4c7c-a58f-29a64c5134d3", "")...)
	r2 := runWorkingToDone(manualLines)
	h.srv.notifyWg.Wait()
	if n := countNotes(); n != 0 {
		t.Fatalf("round 2 manual /compact sent %d notes, want 0", n)
	}
	if ag := sidebarStatus(r2); ag.Status != herdr.StatusIdle || ag.Interrupted || ag.Failed != "" {
		t.Fatalf("round 2 manual /compact sidebar = %+v, want idle/not-interrupted/no-failed", ag)
	}

	// 3. Round 3: blocked -> done path on manual /compact -> sends quiet "handled" replacement ONLY (not upgraded to "done").
	resetNotes()
	blockedPane := pane
	blockedPane.AgentStatus = herdr.StatusBlocked
	rs.changed(pane.ID, herdr.StatusBlocked, compactManualSID)
	curBlk, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusBlocked, compactManualSID, curBlk.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	resetNotes()

	manualLines2 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-blocked-2", "keep details")...)
	setTail(manualLines2...)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r3Cur, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r3Cur.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "handled" || !got[0].Quiet {
		t.Fatalf("round 3 blocked->done /compact: got %+v, want 1 quiet handled replacement", got)
	}
	if ag := sidebarStatus(r3Cur.n); ag.Status != herdr.StatusIdle || ag.Interrupted {
		t.Fatalf("round 3 blocked->done /compact sidebar = %+v, want idle", ag)
	}

	// 4. Round 4: idle compaction -> suppressed, NO push, sidebar stays idle.
	resetNotes()
	idleLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-idle-4","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-4","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
		`{"type":"system","subtype":"informational","uuid":"info-idle-4","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	r4 := runWorkingToDone(idleLines)
	h.srv.notifyWg.Wait()
	if n := countNotes(); n != 0 {
		t.Fatalf("round 4 idle compaction sent %d notes, want 0", n)
	}
	if ag := sidebarStatus(r4); ag.Status != herdr.StatusIdle || ag.Interrupted {
		t.Fatalf("round 4 idle compaction sidebar = %+v, want idle", ag)
	}

	// 5. Round 5 (dedup): same compact_boundary UUID ("cb-idle-4") MUST NOT suppress the next round
	// even if the new turn hasn't flushed to disk yet.
	resetNotes()
	r5 := runWorkingToDone(idleLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("round 5 reusing same compact_boundary UUID: got %+v, want 1 done note (not suppressed)", got)
	}
	if ag := sidebarStatus(r5); ag.Status != herdr.StatusDone {
		t.Fatalf("round 5 sidebar status = %q, want done", ag.Status)
	}

	// 6. Round 6: mid-turn auto-compact followed by a real assistant reply -> sends "done" notification normally.
	resetNotes()
	midTurnLines := append(append([]string{}, idleLines...),
		`{"type":"user","uuid":"u-6","isSidechain":false,"message":{"role":"user","content":"implement feature X"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-mid-6","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-6","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"Summary..."}}`,
		`{"type":"assistant","uuid":"a-6","isSidechain":false,"message":{"content":[{"type":"text","text":"Feature X implemented."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-6","isSidechain":false}`,
	)
	r6 := runWorkingToDone(midTurnLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Feature X implemented.") {
		t.Fatalf("round 6 mid-turn auto-compact + reply: got %+v, want done note with reply", got)
	}
	if ag := sidebarStatus(r6); ag.Status != herdr.StatusDone {
		t.Fatalf("round 6 sidebar status = %q, want done", ag.Status)
	}

	// 7. Round 7: compact failure via <local-command-stderr> -> sends "failed" notification with compact_failed copy.
	resetNotes()
	stderrFailLines := append(append([]string{}, midTurnLines...),
		`{"type":"user","uuid":"u-cmd-7","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-env-7","isSidechain":false,"message":{"role":"user","content":"<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args></command-args>"}}`,
		`{"type":"user","uuid":"u-err-7","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error during compaction</local-command-stderr>"}}`,
	)
	r7 := runWorkingToDone(stderrFailLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" {
		t.Fatalf("round 7 compact stderr failure: got %+v, want 1 failed note", got)
	}
	if !strings.Contains(got[0].Body, "Compacting the context failed.") || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("round 7 compact stderr failure body = %q / %q", got[0].Body, got[0].BodyZh)
	}
	if ag := sidebarStatus(r7); ag.Status != herdr.StatusDone || ag.Failed != "compact_failed" {
		t.Fatalf("round 7 compact stderr failure sidebar = %+v, want done + failed=compact_failed", ag)
	}

	// 8. Round 8: compact failure via API error during /compact -> sends "failed" notification with compact_failed copy.
	resetNotes()
	apiFailLines := append(append([]string{}, midTurnLines...),
		`{"type":"user","uuid":"u-cmd-8","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"assistant","uuid":"a-err-8","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
	)
	r8 := runWorkingToDone(apiFailLines)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" {
		t.Fatalf("round 8 compact API error: got %+v, want 1 failed note", got)
	}
	if !strings.Contains(got[0].Body, "Compacting the context failed.") || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("round 8 compact API error body = %q / %q", got[0].Body, got[0].BodyZh)
	}
	if ag := sidebarStatus(r8); ag.Status != herdr.StatusDone || ag.Failed != "compact_failed" {
		t.Fatalf("round 8 compact API error sidebar = %+v, want done + failed=compact_failed", ag)
	}
}

func TestNotifyCompactWhitelistGateNegative(t *testing.T) {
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

	sessID := "compact-neg-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Gate Task",
		TerminalID:   "t-gate",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-compact-neg.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-neg", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 1. In-memory bgPane without a live read (liveRead=false) MUST NOT suppress Done.
	settled := make(chan struct{})
	close(settled)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)

	pMem := newBgProber(nil)
	pMem.panes[pane.ID] = &bgPane{session: compactManualSID, round: r1.n, state: bgNone, compactOnly: true, settled: settled}
	h.srv.herdrSocks.setBg(sessID, pMem)
	if ev := pMem.compactOnlyEvidence(pane.ID, r1.n); ev.LiveRead || ev.allowedFor(r1.n) {
		t.Fatalf("in-memory compactOnly without liveRead must not be allowed: %+v", ev)
	}
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("non-live compactOnly must NOT suppress done push: got %+v", got)
	}
	if rs.isSuppressed(pane.ID, r1.n) {
		t.Fatalf("non-live compactOnly must NOT mark round %d suppressed", r1.n)
	}

	// 2. Round mismatch: evidence bound to an older round is rejected by maySuppressDone.
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r2, _ := rs.current(pane.ID)
	staleEv := doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: r1.n, Source: "claude_bg_prober_compact"}
	if h.srv.maySuppressDone(sessID, pane.ID, r2.n, staleEv) {
		t.Fatalf("stale round %d evidence must not suppress round %d", r1.n, r2.n)
	}
	if h.srv.maySuppressDone(sessID, pane.ID, 0, doneDecisionEvidence{LiveRead: true, Complete: true, Positive: true, Round: 0}) {
		t.Fatalf("round 0 must never be suppressed")
	}

	// 3. Host read failure (err != nil) MUST NOT suppress Done.
	pErr := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		return nil, context.DeadlineExceeded
	})
	h.srv.herdrSocks.setBg(sessID, pErr)
	errCtx, errCancel := context.WithCancel(context.Background())
	defer errCancel()
	go pErr.run(errCtx)

	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r3, _ := rs.current(pane.ID)
	pErr.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r3.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("read error must NOT suppress done push: got %+v", got)
	}
}

func TestNotifyCompactTmuxLiveRead(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	var tailPayload atomic.Value
	manualLines := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-tmux-1", "")...)
	tailPayload.Store(string(bgTailPayload(compactManualSID, manualLines...)))

	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tailPayload.Load().(string)))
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
	sess, err := h.terms.Start(context.Background(), resv, uid, 1, "box1", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	sess.SetPersistence(store.PersistTmux)
	host := &store.Host{ID: 1, Name: "box1"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr: &h.srv.tmuxWatch,
		key: tmuxHostKey{ownerID: uid, hostID: 1, hostConfig: ""},
		sessions: map[string]*tmuxWatchedSession{
			sess.ID: {sess: sess, host: host, tracker: tracker},
		},
		nudgeCh: make(chan struct{}, 1),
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

	pane := herdr.Pane{
		ID:           "%0",
		WorkspaceID:  "main",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Tmux Claude",
	}

	setTmuxDoneRound := func(round int64) {
		w.mu.Lock()
		tracker.panes[pane.ID] = &tmuxPaneState{
			occupantID: "srv1:%0:100:1",
			serverPID:  "1234",
			agent:      "claude",
			sid:        compactManualSID,
			status:     herdr.StatusDone,
			round:      round,
		}
		w.mu.Unlock()
	}

	// 0. Round 9: normal turn establishes tmux baseline ("16b5d2ad-...", round 9).
	tailPayload.Store(string(bgTailPayload(compactManualSID, compactManualRound1Lines...)))
	setTmuxDoneRound(9)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux round 9 baseline turn: got %+v, want 1 done note", got)
	}

	// 1. Round 10: manual /compact on tmux -> live tail read suppresses Done and flips pane to idle.
	tailPayload.Store(string(bgTailPayload(compactManualSID, manualLines...)))
	setTmuxDoneRound(10)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("tmux manual /compact sent %d notes, want 0 (%+v)", len(*notes), *notes)
	}
	mu.Unlock()
	w.mu.Lock()
	st10 := tracker.panes[pane.ID].status
	w.mu.Unlock()
	if st10 != herdr.StatusIdle {
		t.Fatalf("tmux manual /compact status = %q, want idle", st10)
	}

	// 2. Round 11: same compact_boundary UUID ("cb-tmux-1") MUST NOT suppress the next round.
	setTmuxDoneRound(11)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux round 11 reusing same compact UUID: got %+v, want 1 done note", got)
	}

	// 3. Round 12: compact failure (<local-command-stderr>) on tmux -> sends failed alert.
	stderrFailLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-tcmd","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-terr","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: failed to compact</local-command-stderr>"}}`,
	)
	tailPayload.Store(string(bgTailPayload(compactManualSID, stderrFailLines...)))
	setTmuxDoneRound(12)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux compact failure: got %+v, want failed note with 压缩上下文失败", got)
	}
}

func TestNotifyCompactNotifyPathsWithoutOnCompactCallback(t *testing.T) {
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

	sessID := "compact-no-cb-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Direct Path Task",
		TerminalID:   "t-direct",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-compact-nocb.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-nocb", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	setTail := func(lines ...string) {
		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
	}

	// Intentionally leave bg.setOnCompact UNSET to verify notify.go's own
	// working->done and blocked->done paths suppress via outcome.compactOnly.
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 0. Baseline normal turn establishes p.taken["16b5d2ad-..."].
	setTail(compactManualRound1Lines...)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r0, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r0.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// 1. working -> done suppressed directly in notify.go.
	manual1 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-nocb-1", "")...)
	setTail(manual1...)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	curW1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW1.n)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("working->done without onCompact sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	if !rs.isSuppressed(pane.ID, r1.n) {
		t.Fatalf("working->done without onCompact must mark round %d suppressed", r1.n)
	}

	// 2. blocked -> done suppressed directly in notify.go (quiet handled only).
	resetNotes()
	blockedPane := pane
	blockedPane.AgentStatus = herdr.StatusBlocked
	rs.changed(pane.ID, herdr.StatusBlocked, compactManualSID)
	curBlk, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusBlocked, compactManualSID, curBlk.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: blockedPane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusBlocked})
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	resetNotes()

	manual2 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-nocb-2", "")...)
	setTail(manual2...)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r2, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r2.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusBlocked, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "handled" || !got[0].Quiet {
		t.Fatalf("blocked->done without onCompact: got %+v, want quiet handled only", got)
	}
	if !rs.isSuppressed(pane.ID, r2.n) {
		t.Fatalf("blocked->done without onCompact must mark round %d suppressed", r2.n)
	}
}

// Codex #1:
//   - 64 KiB truncated tail (no turn_duration) MUST NOT suppress; herdr widens
//     to 512 KiB (b.far=true) before deciding.
//   - Assistant reply followed by auto compact_boundary (no new turn_duration)
//     MUST NOT suppress.
//   - When p.taken already records a prior turn_duration UUID and a newer
//     turn_duration arrives followed by idle compaction, herdr MUST NOT suppress
//     the brand-new turn.
func TestCompactCodex1_TruncatedTailReplyBeforeAutoCompactAndTakenAnchor(t *testing.T) {
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	// A. Parser check: assistant reply before auto compact_boundary (both with
	//    and without a preceding turn_duration) MUST NOT be compactOnly.
	replyThenCompactNoTD := []string{
		`{"type":"user","uuid":"u1","isSidechain":false,"message":{"role":"user","content":"summarize logs"}}`,
		`{"type":"assistant","uuid":"a1","isSidechain":false,"message":{"content":[{"type":"text","text":"Here is the summary."}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-after-reply-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
	}
	if r := parseBgTails(bgTailPayload(compactManualSID, replyThenCompactNoTD...))[compactManualSID]; r.compactOnly || r.compactFailed != "" {
		t.Fatalf("reply->auto compact (no turn_duration) must not suppress: %+v", r)
	}
	replyThenCompactWithTD := append(append([]string{}, compactManualRound1Lines...), replyThenCompactNoTD...)
	if r := parseBgTails(bgTailPayload(compactManualSID, replyThenCompactWithTD...))[compactManualSID]; r.compactOnly || r.compactFailed != "" {
		t.Fatalf("turn_duration->reply->auto compact must not suppress: %+v", r)
	}

	// B. herdr 64 KiB truncation does NOT short-circuit before widening to 512 KiB (bgFar).
	notes, mu := withNotifyTestTiming(t, nil)
	resetNotes := func() {
		mu.Lock()
		*notes = nil
		mu.Unlock()
	}

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sessID := "compact-codex1-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Codex1 Task",
		TerminalID:   "t-c1",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-c1.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-c1", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var tailsSeen []int
	var tail64, tail512 []byte
	bg := newBgProber(func(_ context.Context, _ []string, tail int) (map[string]bgRecord, error) {
		tailMu.Lock()
		tailsSeen = append(tailsSeen, tail)
		var raw []byte
		if tail < bgFar {
			raw = append([]byte(nil), tail64...)
		} else {
			raw = append([]byte(nil), tail512...)
		}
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

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// 64 KiB tail has only compact_boundary (no turn_duration); 512 KiB reveals
	// a real reply followed by auto compact (still no new turn_duration).
	tailMu.Lock()
	tail64 = bgTailPayload(compactManualSID, compactManualTailLines("cb-trunc-1", "")...)
	tail512 = bgTailPayload(compactManualSID, replyThenCompactWithTD...)
	tailMu.Unlock()

	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("truncated 64KB + reply before auto-compact: got %+v, want 1 done note", got)
	}
	tailMu.Lock()
	sawFar := len(tailsSeen) >= 2 && tailsSeen[0] == bgTail && tailsSeen[1] == bgFar
	tailMu.Unlock()
	if !sawFar {
		t.Fatalf("expected bgProber to widen from bgTail (%d) to bgFar (%d), got %v", bgTail, bgFar, tailsSeen)
	}

	// C. p.taken anchor rule: Round 1 establishes taken="t1". Round 2 has a
	//    brand-new turn_duration "t2" ("Reply TWO.") followed immediately by an
	//    idle compact_boundary. Because r.uuid ("t2") != taken ("t1"), herdr
	//    MUST NOT suppress Round 2!
	bg.mu.Lock()
	bg.taken[compactManualSID] = "16b5d2ad-c48d-424f-991b-9e18c2ddaef5"
	bg.mu.Unlock()
	newTurnPlusIdleCompact := []string{
		`{"type":"user","uuid":"u2","isSidechain":false,"message":{"role":"user","content":"second question"}}`,
		`{"type":"assistant","uuid":"a2","isSidechain":false,"message":{"content":[{"type":"text","text":"Reply TWO."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-new-2","isSidechain":false}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-after-td2","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-after-td2","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired"}`,
	}
	tailMu.Lock()
	tail64 = bgTailPayload(compactManualSID, newTurnPlusIdleCompact...)
	tail512 = tail64
	tailMu.Unlock()

	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	curW, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r2, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r2.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Reply TWO.") {
		t.Fatalf("new turn_duration + idle compact must NOT be suppressed: got %+v", got)
	}
}

// Codex #2: If an earlier /compact round failed to read the log (so its
// compact_boundary was NEVER consumed into takenCompact), a subsequent real
// turn containing real user input and assistant reply MUST still notify
// normally (both before and after its new turn_duration flushes).
func TestCompactCodex2_UnconsumedCompactDoesNotSwallowNextRealTurn(t *testing.T) {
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
	sessID := "compact-codex2-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "Codex2 Task",
		TerminalID:   "t-c2",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-c2.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-c2", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	var failReads bool
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		defer tailMu.Unlock()
		if failReads {
			return nil, context.DeadlineExceeded
		}
		return parseBgTails(currentTail), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	runTurn := func(lines []string, fail bool) {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		failReads = fail
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curD.n)
		h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	// Round 1: normal turn establishes taken="16b5d2ad-...".
	resetNotes()
	runTurn(compactManualRound1Lines, false)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// Round 2: /compact happens, but log read FAILS so cb-unconsumed-2 is NEVER consumed.
	compactLines := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-unconsumed-2", "")...)
	resetNotes()
	runTurn(compactLines, true)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// Round 3a: real user prompt + reply after the unconsumed compact, BEFORE new turn_duration flushes.
	nextRealNoTD := append(append([]string{}, compactLines...),
		`{"type":"user","uuid":"u-real-3","isSidechain":false,"message":{"role":"user","content":"check prod"}}`,
		`{"type":"assistant","uuid":"a-real-3","isSidechain":false,"message":{"content":[{"type":"text","text":"Prod looks healthy."}]}}`,
	)
	resetNotes()
	runTurn(nextRealNoTD, false)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("round 3a (after unconsumed compact, before turn_duration): got %+v, want 1 done note", got)
	}

	// Round 3b: same real turn with turn_duration flushed -> done note carries reply text.
	nextRealWithTD := append(nextRealNoTD, `{"type":"system","subtype":"turn_duration","uuid":"td-real-3","isSidechain":false}`)
	resetNotes()
	runTurn(nextRealWithTD, false)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Prod looks healthy.") {
		t.Fatalf("round 3b (after unconsumed compact, with turn_duration): got %+v, want done note with reply", got)
	}
}

// Codex #3: Image-only user input, tool_result array content, and
// attachment.queued_command MUST break the compactOnly whitelist and never
// suppress Done.
func TestCompactCodex3_ImageOnlyInputAndQueuedCommandNotSuppressed(t *testing.T) {
	// 1. Image-only user input before auto compact_boundary.
	imageInput := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-img-1","isSidechain":false,"message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-img-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-img","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, imageInput...))[compactManualSID]; r.compactOnly {
		t.Fatalf("image-only user input before compact_boundary must NOT be compactOnly: %+v", r)
	}

	// 2. attachment.queued_command before/after compact_boundary.
	queuedCmd := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"attachment","uuid":"att-q-1","isSidechain":false,"attachment":{"type":"queued_command","prompt":"please also update docs"}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-q-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-q","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, queuedCmd...))[compactManualSID]; r.compactOnly {
		t.Fatalf("attachment.queued_command must NOT be compactOnly: %+v", r)
	}

	// 3. tool_result array content, non-caveat isMeta user row, non-idle informational, and non-whitelist attachment.
	toolResult := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-tr-1","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-tr-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, toolResult...))[compactManualSID]; r.compactOnly {
		t.Fatalf("tool_result array user row must NOT be compactOnly: %+v", r)
	}
	nonCaveatMeta := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-meta-1","isSidechain":false,"compactMetadata":{"trigger":"manual"}}`,
		`{"type":"user","uuid":"u-meta-1","isSidechain":false,"isMeta":true,"message":{"role":"user","content":"injected system prompt"}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, nonCaveatMeta...))[compactManualSID]; r.compactOnly {
		t.Fatalf("non-caveat isMeta user row must NOT be compactOnly: %+v", r)
	}
	otherInfo := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-oi-1","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-oi-1","isSidechain":false,"content":"Usage limit reset"}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, otherInfo...))[compactManualSID]; r.compactOnly {
		t.Fatalf("non-idle informational row must NOT be compactOnly: %+v", r)
	}

	// 4. End-to-end notification check: image-only input + auto-compact sends Done!
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()
	notes, mu := withNotifyTestTiming(t, nil)
	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))
	sessID := "compact-codex3-1"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Img Task", TerminalID: "t-c3"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-c3.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-c3", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		return parseBgTails(bgTailPayload(compactManualSID, imageInput...)), nil
	})
	bg.setOnCompact(func(p string, round int64, ev doneDecisionEvidence) {
		h.srv.maySuppressDone(sessID, p, round, ev)
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("image-only input + auto-compact: got %+v, want 1 done note", got)
	}
}

// Codex #4: A single idle compaction containing both compact_boundary and
// informational UUIDs records BOTH UUIDs, so a later round seeing only the
// informational UUID (or only the boundary UUID) CANNOT suppress a second round.
func TestCompactCodex4_SameIdleCompactionCannotSuppressTwoRounds(t *testing.T) {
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
	sessID := "compact-codex4-1"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "IdleDedup", TerminalID: "t-c4"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-c4.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-c4", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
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

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// Round 0: normal turn establishes baseline p.taken["16b5d2ad-..."].
	tailMu.Lock()
	currentTail = bgTailPayload(compactManualSID, compactManualRound1Lines...)
	tailMu.Unlock()
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r0, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r0.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// Round 1: idle compaction with BOTH compact_boundary ("cb-same-4") and informational ("info-same-4").
	idleBoth := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-same-4","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-4","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
		`{"type":"system","subtype":"informational","uuid":"info-same-4","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	curW0, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW0.n)
	tailMu.Lock()
	currentTail = bgTailPayload(compactManualSID, idleBoth...)
	tailMu.Unlock()
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("round 1 idle compaction sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()

	// Round 2: only the sibling informational UUID ("info-same-4") remains in the window -> MUST NOT suppress!
	idleInfoOnly := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"informational","uuid":"info-same-4","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	curW, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
	tailMu.Lock()
	currentTail = bgTailPayload(compactManualSID, idleInfoOnly...)
	tailMu.Unlock()
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r2, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r2.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("round 2 seeing sibling info-same-4 UUID must NOT suppress: got %+v", got)
	}
}

// Codex #5:
//   - herdr: if a compact failure is reported BEFORE turn_duration flushes,
//     a subsequent round that sees the newly flushed turn_duration MUST NOT
//     double-report the same failure UUID, and normal turns MUST NOT clear
//     takenCompactFail.
//   - tmux: compact failure followed by a new turn_duration (where error is in
//     r.failed rather than r.compactFailed) MUST still report "compact_failed"
//     once and dedup by the same failure row UUID.
func TestCompactCodex5_CompactFailureDedupAcrossTurnDurationAndTmuxParity(t *testing.T) {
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

	// --- Part A: herdr pre-turn_duration failure followed by flushed turn_duration ---
	sessID := "compact-codex5-herdr"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "FailDedup", TerminalID: "t-c5"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-c5.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-c5", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
		tailMu.Unlock()
		return parseBgTails(raw), nil
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	runHerdr := func(lines []string) {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curD.n)
		h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	}

	// Round 1: establish taken="16b5d2ad-...".
	resetNotes()
	runHerdr(compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// Round 2: /compact fails with stderr "u-err-c5" BEFORE turn_duration flushes -> failed note.
	failBeforeTD := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-cmd-c5","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-err-c5","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: failed</local-command-stderr>"}}`,
	)
	resetNotes()
	runHerdr(failBeforeTD)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("round 2 pre-turn_duration compact fail: got %+v, want failed note", got)
	}

	// Round 3: turn_duration "td-err-c5" flushes after "u-err-c5" -> MUST NOT re-report "compact_failed"!
	failAfterTD := append(append([]string{}, failBeforeTD...),
		`{"type":"system","subtype":"turn_duration","uuid":"td-err-c5","isSidechain":false}`,
	)
	resetNotes()
	runHerdr(failAfterTD)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind == "failed" {
		t.Fatalf("round 3 after turn_duration flushed MUST NOT double-report compact_failed: got %+v", got)
	}

	// --- Part B: tmux with compact failure ALREADY followed by turn_duration (r.failed path) ---
	var tmuxTail atomic.Value
	tmuxFailAfterTD := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-tcmd-c5","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-terr-c5","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: compaction failed</local-command-stderr>"}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-terr-c5","isSidechain":false}`,
	)
	tmuxTail.Store(string(bgTailPayload(compactManualSID, tmuxFailAfterTD...)))

	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxTail.Load().(string)))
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

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 2, "box2", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 2, Name: "box2"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 2, hostConfig: ""},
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

	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "TmuxFail"}
	setTmuxRound := func(rn int64) {
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv2:%0:100:1", serverPID: "2222", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
	}

	// Round 20: tmux detects compact_failed via r.failed (after turn_duration).
	setTmuxRound(20)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux r.failed compact_failed: got %+v, want failed note", got)
	}

	// Round 21: same failure UUID ("u-terr-c5") MUST NOT be reported as failed a second time.
	setTmuxRound(21)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind == "failed" {
		t.Fatalf("tmux round 21 must not double-report u-terr-c5: got %+v", got)
	}
}

// Codex #6: Even when push notifications are disabled by user preferences
// (notifyDone=false && notifyFailed=false) OR notifier is nil, tmux still runs
// a background compact probe and suppresses StatusDone back to StatusIdle.
func TestCompactCodex6_TmuxNoNotifierAndPrefsDisabledStillSuppressToIdle(t *testing.T) {
	var tailPayload atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tailPayload.Load().(string)))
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
	sess, err := h.terms.Start(context.Background(), resv, uid, 3, "box3", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	sess.SetPersistence(store.PersistTmux)
	host := &store.Host{ID: 3, Name: "box3"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 3, hostConfig: ""},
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

	pane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "TmuxOff"}
	setRound := func(rn int64, cbUUID string) {
		lines := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines(cbUUID, "")...)
		tailPayload.Store(string(bgTailPayload(compactManualSID, lines...)))
		w.mu.Lock()
		tracker.panes[pane.ID] = &tmuxPaneState{occupantID: "srv3:%0:100:1", serverPID: "3333", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
	}
	statusOf := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[pane.ID].status
	}

	// 0. Normal turn with nil notifier STILL reads log and establishes tmux baseline (round 29).
	tailPayload.Store(string(bgTailPayload(compactManualSID, compactManualRound1Lines...)))
	w.mu.Lock()
	tracker.panes[pane.ID] = &tmuxPaneState{occupantID: "srv3:%0:100:1", serverPID: "3333", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: 29}
	w.mu.Unlock()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	if st := statusOf(); st != herdr.StatusDone {
		t.Fatalf("tmux normal baseline turn: status = %q, want done", st)
	}

	// 1. notifier == nil && sendAlertHook == nil (push completely off): /compact still flips to idle.
	setRound(30, "cb-tmux-nonotifier")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	if st := statusOf(); st != herdr.StatusIdle {
		t.Fatalf("tmux with nil notifier: status = %q, want idle", st)
	}

	// 2. notifier enabled (via hook), but user disabled BOTH notifyDone and notifyFailed: /compact still flips to idle and sends 0 notes.
	notes, mu := withNotifyTestTiming(t, nil)
	mustStatus(t, admin.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "codex6-prefs", "seq": 1,
		"set": map[string]any{"notifyDone": false, "notifyFailed": false},
	}), http.StatusOK, "disable done+failed prefs")
	setRound(31, "cb-tmux-prefsoff")
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	nSent := len(*notes)
	mu.Unlock()
	if nSent != 0 {
		t.Fatalf("tmux with prefs off sent %d notes, want 0", nSent)
	}
	if st := statusOf(); st != herdr.StatusIdle {
		t.Fatalf("tmux with notifyDone=false & notifyFailed=false: status = %q, want idle", st)
	}
}

// Codex #7: If Round A's SSH tail read is in flight while the tmux pane
// advances to Round B, Round A MUST NOT consume Round B's compact dedup marker
// before verifying that Round A is still current; Round B must still be able
// to claim that marker and suppress itself to StatusIdle.
func TestCompactCodex7_TmuxStaleRoundDoesNotConsumeDedupMarker(t *testing.T) {
	notes, mu := withNotifyTestTiming(t, nil)

	baselinePayload := string(bgTailPayload(compactManualSID, compactManualRound1Lines...))
	lines := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-race-7", "")...)
	compactPayload := string(bgTailPayload(compactManualSID, lines...))

	var reqCount atomic.Int32
	roundAInFlight := make(chan struct{})
	releaseRoundA := make(chan struct{})

	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				switch reqCount.Add(1) {
				case 1:
					// Round 39 baseline normal turn.
					_, _ = ch.Write([]byte(baselinePayload))
				case 2:
					// Round A (40): block until Round B (41) takes over.
					close(roundAInFlight)
					<-releaseRoundA
					_, _ = ch.Write([]byte(compactPayload))
				default:
					_, _ = ch.Write([]byte(compactPayload))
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
	sess, err := h.terms.Start(context.Background(), resv, uid, 4, "box4", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	sess.SetPersistence(store.PersistTmux)
	host := &store.Host{ID: 4, Name: "box4"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 4, hostConfig: ""},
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

	pane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "RacePane"}
	setRound := func(rn int64) {
		w.mu.Lock()
		tracker.panes[pane.ID] = &tmuxPaneState{occupantID: "srv4:%0:100:1", serverPID: "4444", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
	}

	// Establish baseline in Round 39 before testing the Round A/B race.
	setRound(39)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	mu.Lock()
	*notes = nil
	mu.Unlock()

	// Start Round A (round 40) -> blocks inside SSH exec.
	setRound(40)
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	select {
	case <-roundAInFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Round A SSH read")
	}

	// While Round A is in flight, pane advances to Round B (round 41).
	setRound(41)
	// Release Round A: it receives Round B's "cb-race-7", sees round 40 != 41,
	// and MUST NOT consume "cb-race-7" in takenCompact.
	close(releaseRoundA)
	h.srv.notifyWg.Wait()

	// Now Round B fires its own transition -> must still claim "cb-race-7",
	// suppress to StatusIdle, and send 0 notes!
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()

	mu.Lock()
	nSent := len(*notes)
	mu.Unlock()
	if nSent != 0 {
		t.Fatalf("Round B after stale Round A sent %d notes, want 0 (%+v)", nSent, *notes)
	}
	w.mu.Lock()
	stB := tracker.panes[pane.ID].status
	w.mu.Unlock()
	if stB != herdr.StatusIdle {
		t.Fatalf("Round B status = %q, want idle (stale Round A must not have stolen cb-race-7)", stB)
	}
}

// Codex R2 #1 (P1): Without an established baseline turn_duration from a prior
// round (first probe / reconnect / gateway restart), NEITHER herdr NOR tmux
// may suppress a Done round — even when the tail after turn_duration contains
// only compaction lines. Once that round establishes the baseline, a subsequent
// compaction on the same anchor turn_duration suppresses cleanly.
func TestCompactR2Item1_NoBaselineNeverSuppressesHerdrAndTmux(t *testing.T) {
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

	// --- Part A: herdr without p.taken baseline ---
	sessID := "compact-r2-nobase-herdr"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "NoBaseHerdr",
		TerminalID:   "t-nb-h",
	}
	snap := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}},
		Panes:      []herdr.Pane{pane},
	}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-r2-nb.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-r2-nb", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	firstTurnPlusIdle := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-r2-nb-1","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-r2-sum-1","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
		`{"type":"system","subtype":"informational","uuid":"info-r2-nb-1","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	var tailMu sync.Mutex
	currentTail := bgTailPayload(compactManualSID, firstTurnPlusIdle...)
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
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

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})

	// Round 1 (no p.taken): MUST NOT suppress! Sends Done with "Reply ONE." and establishes baseline.
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" || !strings.Contains(got[0].Body, "Reply ONE.") {
		t.Fatalf("herdr without baseline MUST notify done: got %+v", got)
	}
	if rs.isSuppressed(pane.ID, r1.n) {
		t.Fatalf("herdr round 1 without baseline must NOT be suppressed")
	}

	// Round 2 (baseline now established for "16b5d2ad-..."): manual /compact suppresses cleanly!
	nextManual := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-r2-nb-2", "")...)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	curW, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
	tailMu.Lock()
	currentTail = bgTailPayload(compactManualSID, nextManual...)
	tailMu.Unlock()
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r2, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r2.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("herdr round 2 after baseline established sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	if !rs.isSuppressed(pane.ID, r2.n) {
		t.Fatalf("herdr round 2 after baseline established must be suppressed")
	}

	// --- Part B: tmux without baseline record ---
	var tmuxTail atomic.Value
	tmuxTail.Store(string(bgTailPayload(compactManualSID, firstTurnPlusIdle...)))
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxTail.Load().(string)))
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

	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 11, "box11", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 11, Name: "box11"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 11, hostConfig: ""},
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

	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "NoBaseTmux"}
	setTmuxRound := func(rn int64) {
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv11:%0:100:1", serverPID: "1111", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
	}

	// Round 50 (no tmux baseline): MUST NOT suppress! Sends Done and records baseline ("16b5d2ad-...", round 50).
	setTmuxRound(50)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux without baseline MUST notify done: got %+v", got)
	}
	w.mu.Lock()
	st50 := tracker.panes[tmuxPane.ID].status
	w.mu.Unlock()
	if st50 != herdr.StatusDone {
		t.Fatalf("tmux round 50 without baseline status = %q, want done", st50)
	}

	// Round 51 (baseline now recorded at round 50 for "16b5d2ad-..."): /compact suppresses to idle!
	tmuxTail.Store(string(bgTailPayload(compactManualSID, nextManual...)))
	setTmuxRound(51)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		t.Fatalf("tmux round 51 after baseline sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	w.mu.Lock()
	st51 := tracker.panes[tmuxPane.ID].status
	w.mu.Unlock()
	if st51 != herdr.StatusIdle {
		t.Fatalf("tmux round 51 after baseline status = %q, want idle", st51)
	}

	// Round 52: brand-new turn_duration "td-new-52" + idle compact -> baseline mismatch, MUST NOT suppress!
	newTurnIdle := []string{
		`{"type":"user","uuid":"u52","isSidechain":false,"message":{"role":"user","content":"another task"}}`,
		`{"type":"assistant","uuid":"a52","isSidechain":false,"message":{"content":[{"type":"text","text":"All done."}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"td-new-52","isSidechain":false}`,
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-52","isSidechain":false,"compactMetadata":{"trigger":"auto"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-52","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired"}`,
	}
	tmuxTail.Store(string(bgTailPayload(compactManualSID, newTurnIdle...)))
	setTmuxRound(52)
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux round 52 new turn_duration + idle compact MUST notify done: got %+v", got)
	}
}

// Codex R2 #2 (P1): Real activity appearing after a compact failure row
// (such as non-meta attachment.queued_command, image input, real user text, or
// assistant reply) MUST clear pendingFail so the round is treated as normal
// completion (neither compactOnly nor compactFailed) on both herdr and tmux.
func TestCompactR2Item2_RealActivityAfterCompactFailClearsPendingFail(t *testing.T) {
	failThenQueued := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-cmd-f2","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-err-f2","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: compaction failed</local-command-stderr>"}}`,
		`{"type":"attachment","uuid":"att-q-f2","isSidechain":false,"attachment":{"type":"queued_command","prompt":"continue fixing tests"}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, failThenQueued...))[compactManualSID]; r.compactOnly || r.compactFailed != "" {
		t.Fatalf("compact fail -> queued_command must return empty compact info: got %+v", r)
	}

	apiFailThenImg := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-cmd-f2b","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"assistant","uuid":"a-err-f2b","isSidechain":false,"isApiErrorMessage":true,"error":"server_error","message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"user","uuid":"u-img-f2b","isSidechain":false,"message":{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}}`,
	)
	if r := parseBgTails(bgTailPayload(compactManualSID, apiFailThenImg...))[compactManualSID]; r.compactOnly || r.compactFailed != "" {
		t.Fatalf("compact API error -> image input must return empty compact info: got %+v", r)
	}

	// End-to-end check on both herdr and tmux: sends "done", NOT "failed".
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
	sessID := "compact-r2-item2-herdr"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Item2H", TerminalID: "t-i2h"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-r2-i2.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-r2-i2", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		return parseBgTails(bgTailPayload(compactManualSID, failThenQueued...)), nil
	})
	bg.mu.Lock()
	bg.taken[compactManualSID] = "16b5d2ad-c48d-424f-991b-9e18c2ddaef5"
	bg.mu.Unlock()
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)
	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
	rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
	r1, _ := rs.current(pane.ID)
	bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, r1.n)
	resetNotes()
	h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr fail->queued_command: got %+v, want 1 done note (not failed)", got)
	}

	// B. tmux
	payload := string(bgTailPayload(compactManualSID, failThenQueued...))
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(payload))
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
	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 12, "box12", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 12, Name: "box12"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 12, hostConfig: ""},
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
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "Item2T"}
	w.mu.Lock()
	tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv12:%0:100:1", serverPID: "1212", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: 60}
	w.mu.Unlock()
	resetNotes()
	h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("tmux fail->queued_command: got %+v, want 1 done note (not failed)", got)
	}
}

// Codex R2 #3 (P2): Two consecutive /compact runs without an intervening
// turn_duration (using real lines from .brief/compact-manual.jsonl):
//   - both succeed -> both suppressed (herdr & tmux), and re-reading 2nd is not suppressed again
//   - second fails -> reports "compact_failed" (herdr & tmux)
//   - second in progress (only "/compact", no marker/error yet) -> neither suppressed nor failed
func TestCompactR2Item3_ConsecutiveManualCompacts(t *testing.T) {
	seg1 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-consec-1", "")...)
	seg2BothOK := append(append([]string{}, seg1...), compactManualTailLines("cb-consec-2", "shorter")...)
	seg2Fail := append(append([]string{}, seg1...),
		`{"parentUuid":"3581cdc3-1111-4111-8111-111111111111","isSidechain":false,"type":"user","message":{"role":"user","content":"/compact"},"uuid":"u-consec-cmd2","sessionId":"`+compactManualSID+`"}`,
		`{"parentUuid":"u-consec-cmd2","isSidechain":false,"type":"user","message":{"role":"user","content":"<command-name>/compact</command-name>\n            <command-message>compact</command-message>\n            <command-args></command-args>"},"uuid":"u-consec-env2","sessionId":"`+compactManualSID+`"}`,
		`{"parentUuid":"u-consec-env2","isSidechain":false,"type":"user","message":{"role":"user","content":"<local-command-stderr>Error: nothing left to compact</local-command-stderr>"},"uuid":"u-consec-err2","sessionId":"`+compactManualSID+`"}`,
	)
	seg2InProgress := append(append([]string{}, seg1...),
		`{"parentUuid":"3581cdc3-1111-4111-8111-111111111111","isSidechain":false,"type":"user","message":{"role":"user","content":"/compact"},"uuid":"u-consec-wip2","sessionId":"`+compactManualSID+`"}`,
	)

	// Parser checks
	if r := parseBgTails(bgTailPayload(compactManualSID, seg2BothOK...))[compactManualSID]; !r.compactOnly || !reflect.DeepEqual(r.compactUUIDs, []string{"cb-consec-2"}) || r.compactFailed != "" {
		t.Fatalf("two consecutive /compact (both OK): got %+v, want compactOnly=true compactUUIDs=[cb-consec-2]", r)
	}
	if r := parseBgTails(bgTailPayload(compactManualSID, seg2Fail...))[compactManualSID]; r.compactOnly || r.compactFailed != "compact_failed" || r.compactFailUUID != "u-consec-err2" {
		t.Fatalf("two consecutive /compact (2nd failed): got %+v, want compactFailed=compact_failed u-consec-err2", r)
	}
	if r := parseBgTails(bgTailPayload(compactManualSID, seg2InProgress...))[compactManualSID]; r.compactOnly || r.compactFailed != "" {
		t.Fatalf("two consecutive /compact (2nd in progress): got %+v, want neither compactOnly nor compactFailed", r)
	}

	// End-to-end herdr + tmux checks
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
	sessID := "compact-r2-item3-herdr"
	pane := herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "ConsecH", TerminalID: "t-i3h"}
	snap := &herdr.Snapshot{Workspaces: []herdr.Workspace{{ID: "w1", Label: "Proj"}}, Panes: []herdr.Pane{pane}}
	h.srv.herdrSocks.path = map[string]string{sessID: "/tmp/herdr-r2-i3.sock"}
	h.srv.herdrSocks.setServer(sessID, "srv-r2-i3", uid, func() (*herdr.Snapshot, time.Time) { return snap, time.Now() }, nil)
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)

	var tailMu sync.Mutex
	var currentTail []byte
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		raw := append([]byte(nil), currentTail...)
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

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	host := &store.Host{ID: 1, Name: "box1"}
	t.Cleanup(func() {
		h.srv.endSessionAlerts(sess)
		h.srv.notifyWg.Wait()
	})
	runHerdr := func(lines []string) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		tailMu.Unlock()
		rs.changed(pane.ID, herdr.StatusDone, compactManualSID)
		curD, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusDone, compactManualSID, curD.n)
		h.srv.onHerdrTransition(sess, host, herdr.Transition{Pane: pane, Workspace: "Proj", From: herdr.StatusWorking, To: herdr.StatusDone})
		return curD.n
	}

	// Baseline normal turn
	resetNotes()
	runHerdr(compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	// 1st /compact -> suppressed
	resetNotes()
	r1 := runHerdr(seg1)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, r1) {
		mu.Unlock()
		t.Fatalf("herdr 1st /compact must be suppressed")
	}
	mu.Unlock()

	// 2nd /compact (OK) -> also suppressed via fresh cb-consec-2
	resetNotes()
	r2 := runHerdr(seg2BothOK)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 || !rs.isSuppressed(pane.ID, r2) {
		mu.Unlock()
		t.Fatalf("herdr 2nd consecutive /compact must be suppressed (notes=%d suppressed=%v)", len(*notes), rs.isSuppressed(pane.ID, r2))
	}
	mu.Unlock()

	// Re-reading seg2BothOK again -> cb-consec-2 already consumed, MUST NOT suppress
	resetNotes()
	runHerdr(seg2BothOK)
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "done" {
		t.Fatalf("herdr re-reading consumed cb-consec-2 must NOT suppress: got %+v", got)
	}

	// 2nd /compact (failed) -> sends failed note with 压缩上下文失败
	resetNotes()
	runHerdr(seg2Fail)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("herdr 2nd consecutive /compact failed: got %+v, want failed note", got)
	}

	// B. tmux consecutive /compact (both OK, then 2nd failed)
	var tmuxTail atomic.Value
	sshSrv := testutil.StartSSHServer(t, "alice", "alice-pass", t.TempDir())
	sshSrv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			defer ch.Close()
			_, _ = io.Copy(io.Discard, ch)
			if strings.Contains(cmd, "@@corral-bg") {
				_, _ = ch.Write([]byte(tmuxTail.Load().(string)))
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
	resv, err := h.terms.Reserve(uid)
	if err != nil {
		t.Fatalf("reserve: %v", err)
	}
	tmuxSess, err := h.terms.Start(context.Background(), resv, uid, 13, "box13", client, term.StartOptions{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	tmuxSess.SetPersistence(store.PersistTmux)
	tmuxHost := &store.Host{ID: 13, Name: "box13"}
	tracker := newTmuxSessionTracker()
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: 13, hostConfig: ""},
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
	tmuxPane := herdr.Pane{ID: "%0", WorkspaceID: "main", Agent: "claude", AgentStatus: herdr.StatusDone, AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID}, Label: "ConsecT"}
	runTmux := func(rn int64, lines []string) {
		tmuxTail.Store(string(bgTailPayload(compactManualSID, lines...)))
		w.mu.Lock()
		tracker.panes[tmuxPane.ID] = &tmuxPaneState{occupantID: "srv13:%0:100:1", serverPID: "1313", agent: "claude", sid: compactManualSID, status: herdr.StatusDone, round: rn}
		w.mu.Unlock()
		h.srv.onHerdrTransition(tmuxSess, tmuxHost, herdr.Transition{Pane: tmuxPane, Workspace: "main", From: herdr.StatusWorking, To: herdr.StatusDone})
	}
	tmuxStatus := func() string {
		w.mu.Lock()
		defer w.mu.Unlock()
		return tracker.panes[tmuxPane.ID].status
	}

	resetNotes()
	runTmux(70, compactManualRound1Lines)
	_ = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()

	resetNotes()
	runTmux(71, seg1)
	h.srv.notifyWg.Wait()
	if tmuxStatus() != herdr.StatusIdle {
		t.Fatalf("tmux 1st /compact status = %q, want idle", tmuxStatus())
	}

	resetNotes()
	runTmux(72, seg2BothOK)
	h.srv.notifyWg.Wait()
	mu.Lock()
	if len(*notes) != 0 {
		mu.Unlock()
		t.Fatalf("tmux 2nd consecutive /compact sent %d notes, want 0", len(*notes))
	}
	mu.Unlock()
	if tmuxStatus() != herdr.StatusIdle {
		t.Fatalf("tmux 2nd consecutive /compact status = %q, want idle", tmuxStatus())
	}

	resetNotes()
	runTmux(73, seg2Fail)
	got = waitForNotes(t, notes, mu, 1, 2*time.Second)
	h.srv.notifyWg.Wait()
	if len(got) != 1 || got[0].Kind != "failed" || !strings.Contains(got[0].BodyZh, "压缩上下文失败") {
		t.Fatalf("tmux 2nd consecutive /compact failed: got %+v, want failed note", got)
	}
}

// Codex R2 #4 (P2): herdr web completion chime (chimeOn / chime_done) MUST NOT
// increment for compaction-only rounds (even when bg.onCompact has not run yet
// or when the pane finished directly in StatusIdle), while normal completions
// and compaction failures still chime normally.
func TestCompactR2Item4_HerdrChimeSuppressedOnCompactOnly(t *testing.T) {
	oldRetry := bgRetry
	bgRetry = 15 * time.Millisecond
	defer func() { bgRetry = oldRetry }()

	h := newHarness(t)
	admin := h.admin()
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	sessID := "compact-r2-chime-1"
	pane := herdr.Pane{
		ID:           "w1:p1",
		WorkspaceID:  "w1",
		Agent:        "claude",
		AgentStatus:  herdr.StatusDone,
		AgentSession: &herdr.AgentSessionInfo{Value: compactManualSID},
		Label:        "ChimeTask",
		TerminalID:   "t-chime",
	}
	rs := newSeenRounds(nil, nil)
	h.srv.herdrSocks.setRounds(sessID, rs)
	chimes := newChimeCounts()
	h.srv.herdrSocks.setChimes(sessID, chimes)

	var tailMu sync.Mutex
	var currentTail []byte
	var failReads bool
	// Intentionally leave bg.setOnCompact UNSET to verify chimeOn does not race
	// ahead of onCompact and still suppresses the chime via compactOnlyEvidence + maySuppressDone.
	bg := newBgProber(func(_ context.Context, _ []string, _ int) (map[string]bgRecord, error) {
		tailMu.Lock()
		defer tailMu.Unlock()
		if failReads {
			return nil, context.DeadlineExceeded
		}
		return parseBgTails(currentTail), nil
	})
	h.srv.herdrSocks.setBg(sessID, bg)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	go bg.run(bgCtx)

	sess := &term.Session{ID: sessID, OwnerID: uid, HostID: 1, HostName: "box1", Persistence: store.PersistHerdr}
	chimeDone := func() int64 {
		chimes.mu.Lock()
		defer chimes.mu.Unlock()
		return chimes.n[pane.ID].done
	}
	waitChime := func(want int64) {
		t.Helper()
		eventually(t, "chime_done reaches expected count", func() bool {
			return chimeDone() == want
		})
	}
	runChimeTurn := func(toStatus string, lines []string, fail bool) int64 {
		rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
		curW, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", herdr.StatusWorking, compactManualSID, curW.n)
		h.srv.chimeOn(sess, herdr.Transition{Pane: pane, From: herdr.StatusIdle, To: herdr.StatusWorking})

		tailMu.Lock()
		currentTail = bgTailPayload(compactManualSID, lines...)
		failReads = fail
		tailMu.Unlock()

		rs.changed(pane.ID, toStatus, compactManualSID)
		curEnd, _ := rs.current(pane.ID)
		bg.consider(pane.ID, "claude", toStatus, compactManualSID, curEnd.n)
		pEnd := pane
		pEnd.AgentStatus = toStatus
		h.srv.chimeOn(sess, herdr.Transition{Pane: pEnd, From: herdr.StatusWorking, To: toStatus})
		return curEnd.n
	}

	// 1. Normal completion (Working -> Done) -> chimes once (establishes baseline).
	runChimeTurn(herdr.StatusDone, compactManualRound1Lines, false)
	waitChime(1)

	// 2. Manual /compact (Working -> Done) -> MUST NOT chime, and marks round suppressed.
	manual1 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-chime-1", "")...)
	r2 := runChimeTurn(herdr.StatusDone, manual1, false)
	_ = bg.await(bgCtx, pane.ID, r2)
	time.Sleep(60 * time.Millisecond)
	if got := chimeDone(); got != 1 {
		t.Fatalf("manual /compact (Working->Done) must NOT chime: chime_done=%d, want 1", got)
	}
	if !rs.isSuppressed(pane.ID, r2) {
		t.Fatalf("manual /compact round %d must be suppressed via maySuppressDone", r2)
	}

	// 3. Idle compaction while focused in herdr (Working -> Idle) -> MUST NOT chime.
	idle2 := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-chime-2","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"system","subtype":"informational","uuid":"info-chime-2","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	r3 := runChimeTurn(herdr.StatusIdle, idle2, false)
	_ = bg.await(bgCtx, pane.ID, r3)
	time.Sleep(60 * time.Millisecond)
	if got := chimeDone(); got != 1 {
		t.Fatalf("idle compaction (Working->Idle) must NOT chime: chime_done=%d, want 1", got)
	}

	// 4. Compact failure (<local-command-stderr>) -> MUST still chime!
	failLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"user","uuid":"u-chime-cmd","isSidechain":false,"message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","uuid":"u-chime-err","isSidechain":false,"message":{"role":"user","content":"<local-command-stderr>Error: failed</local-command-stderr>"}}`,
	)
	runChimeTurn(herdr.StatusDone, failLines, false)
	waitChime(2)

	// 5. Log read error -> fail open, MUST still chime!
	runChimeTurn(herdr.StatusDone, manual1, true)
	waitChime(3)
}
