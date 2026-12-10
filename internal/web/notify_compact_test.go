package web

import (
	"context"
	"io"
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
	if !rec.compactOnly || rec.compactUUID != "02324725-1e3e-4c7c-a58f-29a64c5134d3" || !rec.compactAfterTurn || rec.compactFailed != "" {
		t.Fatalf("manual /compact: got %+v", rec)
	}

	// 2. Manual /compact with arguments.
	withArgs := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-args-1", "focus on auth")...)
	rec = parseBgTails(bgTailPayload(compactManualSID, withArgs...))[compactManualSID]
	if !rec.compactOnly || rec.compactUUID != "cb-args-1" || rec.compactFailed != "" {
		t.Fatalf("manual /compact with args: got %+v", rec)
	}

	// 3. Manual /compact without turn_duration in tail (cut off by tail window).
	noTurnDur := append([]string{compactManualRound1Lines[0], compactManualRound1Lines[1]}, compactManualTailLines("cb-notd-1", "")...)
	rec = parseBgTails(bgTailPayload(compactManualSID, noTurnDur...))[compactManualSID]
	if !rec.compactOnly || rec.compactUUID != "cb-notd-1" || rec.compactFailed != "" {
		t.Fatalf("manual /compact without turn_duration: got %+v", rec)
	}

	// 4. Idle compaction (compact_boundary + informational "Compacted while idle...").
	idleLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"compact_boundary","uuid":"cb-idle-1","isSidechain":false,"content":"Conversation compacted","compactMetadata":{"trigger":"auto"}}`,
		`{"type":"user","uuid":"u-sum-1","isSidechain":false,"isCompactSummary":true,"message":{"role":"user","content":"This session is being continued..."}}`,
		`{"type":"system","subtype":"informational","uuid":"info-idle-1","isSidechain":false,"content":"Compacted while idle, before the prompt cache expired","level":"notice"}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, idleLines...))[compactManualSID]
	if !rec.compactOnly || rec.compactUUID != "cb-idle-1" || rec.compactFailed != "" {
		t.Fatalf("idle compaction: got %+v", rec)
	}

	// 5. Idle compaction via informational row alone ("Compacted using a summary written while you were away...").
	awayLines := append(append([]string{}, compactManualRound1Lines...),
		`{"type":"system","subtype":"informational","uuid":"info-away-1","isSidechain":false,"content":"Compacted using a summary written while you were away · turn off with \"idleCompaction\": false","level":"notice"}`,
	)
	rec = parseBgTails(bgTailPayload(compactManualSID, awayLines...))[compactManualSID]
	if !rec.compactOnly || rec.compactUUID != "info-away-1" || rec.compactFailed != "" {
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
	sess.Persistence = store.PersistTmux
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

	// 1. Round 10: manual /compact on tmux -> live tail read suppresses Done and flips pane to idle.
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
	got := waitForNotes(t, notes, mu, 1, 2*time.Second)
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

	// 1. working -> done suppressed directly in notify.go.
	manual1 := append(append([]string{}, compactManualRound1Lines...), compactManualTailLines("cb-nocb-1", "")...)
	setTail(manual1...)
	rs.changed(pane.ID, herdr.StatusWorking, compactManualSID)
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
