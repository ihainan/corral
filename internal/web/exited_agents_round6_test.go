package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

// Round 6 N1 (P2): Live herdr and tmux summaries MUST serialize `terminal_id`
// when CORRAL_EXITED_AGENTS is off (matching origin/main 23b1b894), so stale
// frontend manual-lineage requests after a pane's terminal is replaced return
// HTTP 409 occupant_changed and write zero rows to SQLite.
func TestRound6_N1_SummaryIncludesTerminalIDAndBlocksStaleLineage(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = false })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))

	sshSrv := h.sshServer(t.TempDir())
	hr := me.do("POST", "/api/hosts", map[string]any{
		"name": "dev-n1", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hid := int64(hr.json()["id"].(float64))

	// 1. Live tmux summary JSON under Flag-OFF MUST include "terminal_id" and omit "instance_id".
	srTmux := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
	mustStatus(t, srTmux, http.StatusCreated, "open tmux session")
	tmuxSessID := srTmux.json()["id"].(string)
	tmuxSess, err := h.srv.terms.Get(uid, tmuxSessID)
	if err != nil {
		t.Fatalf("terms.Get tmux: %v", err)
	}
	tmuxSess.Persistence = store.PersistTmux
	tmuxSess.TmuxSession = "dev"
	tmuxSess.HostConfig = "cfg-n1"
	tmuxSess.SetTmuxIdentity("$0", "555", "/tmp/tmux-n1.sock")
	deadline := time.Now().Add(5 * time.Second)
	for tmuxSess.Client() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		return []byte(strings.Join([]string{
			"tmuxpanes=/tmp/tmux-n1.sock\x1f555\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1fTask",
			fmt.Sprintf("hostnow=%d", now.Unix()),
			fmt.Sprintf("pid=100\nstart=50\nbtime=1700000000\nhz=100\nfg=1\nprocstart=50\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-n1.sock,555,0\nTMUX_PANE=%%0", now.Unix()),
		}, "\x00")), nil
	}
	h.srv.tmuxWatch.add(tmuxSess, &store.Host{ID: hid, Name: "dev-n1"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(tmuxSess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[tmuxSess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	w.scanOnce(ctx)
	w.mu.Lock()
	rawTmuxJSON := string(w.sessions[tmuxSess.ID].tracker.lastJSON)
	w.mu.Unlock()
	if !strings.Contains(rawTmuxJSON, `"terminal_id":"555:%0:100:50"`) {
		t.Fatalf("N1: Flag-OFF live tmux summary missing terminal_id, got:\n%s", rawTmuxJSON)
	}
	if strings.Contains(rawTmuxJSON, `"instance_id"`) {
		t.Fatalf("N1: Flag-OFF live tmux summary must omit instance_id, got:\n%s", rawTmuxJSON)
	}

	// 2. Live herdr summary decorated by lineageTracker MUST serialize `terminal_id`,
	//    and once pane w1:p2 is occupied by a new terminal (`termReplaced`), a stale
	//    manual link request using the prior summary's `terminal_id` MUST return 409
	//    `occupant_changed` and persist zero rows in agent_lineage.
	srHerdr := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
	mustStatus(t, srHerdr, http.StatusCreated, "open herdr session")
	herdrSessID := srHerdr.json()["id"].(string)
	herdrSess, err := h.srv.terms.Get(uid, herdrSessID)
	if err != nil {
		t.Fatalf("terms.Get herdr: %v", err)
	}
	herdrSess.Persistence = store.PersistHerdr

	srvKey := "host-n1|/tmp/herdr.sock"
	lt := h.srv.newLineageTracker(herdrSess, srvKey, "/tmp/herdr.sock", "default")
	lt.mu.Lock()
	lt.live["w1:p1"] = livePaneInfo{PaneID: "w1:p1", WorkspaceID: "w1", TerminalID: "termParent", Agent: "claude", Status: herdr.StatusIdle}
	lt.live["w1:p2"] = livePaneInfo{PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "termChild", Agent: "claude", Status: herdr.StatusIdle}
	lt.termToPane["termParent"] = "w1:p1"
	lt.termToPane["termChild"] = "w1:p2"
	lt.mu.Unlock()
	h.srv.herdrSocks.mu.Lock()
	if h.srv.herdrSocks.path == nil {
		h.srv.herdrSocks.path = map[string]string{}
	}
	h.srv.herdrSocks.path[herdrSessID] = "/tmp/herdr.sock"
	h.srv.herdrSocks.mu.Unlock()
	h.srv.herdrSocks.setLineage(herdrSessID, lt)

	snap1 := &herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", Label: "work"}},
		Panes: []herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", TerminalID: "termParent", Agent: "claude", AgentStatus: herdr.StatusIdle},
			{ID: "w1:p2", WorkspaceID: "w1", TerminalID: "termChild", Agent: "claude", AgentStatus: herdr.StatusIdle},
		},
	}
	sum := summarize("default", snap1, &agentTimes{at: map[string]agentTime{}}, false, false)
	lt.decorate(&sum)
	rawHerdrBytes, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("marshal herdr summary: %v", err)
	}
	var decoded struct {
		Workspaces []struct {
			Agents []struct {
				PaneID     string `json:"pane_id"`
				TerminalID string `json:"terminal_id"`
			} `json:"agents"`
		} `json:"workspaces"`
	}
	if err := json.Unmarshal(rawHerdrBytes, &decoded); err != nil {
		t.Fatalf("unmarshal herdr summary: %v", err)
	}
	gotTerms := map[string]string{}
	for _, ws := range decoded.Workspaces {
		for _, ag := range ws.Agents {
			gotTerms[ag.PaneID] = ag.TerminalID
		}
	}
	if gotTerms["w1:p1"] != "termParent" || gotTerms["w1:p2"] != "termChild" {
		t.Fatalf("N1: serialized herdr summary missing terminal_id: got=%+v raw=%s", gotTerms, string(rawHerdrBytes))
	}

	// Replace pane w1:p2 with a new terminal (`termReplaced`, no agent session).
	lt.mu.Lock()
	lt.live["w1:p2"] = livePaneInfo{PaneID: "w1:p2", WorkspaceID: "w1", TerminalID: "termReplaced", Agent: "claude", Status: herdr.StatusIdle}
	delete(lt.termToPane, "termChild")
	lt.termToPane["termReplaced"] = "w1:p2"
	lt.mu.Unlock()

	// Replay the stale frontend manual-link request built from the old summary's terminal_id.
	linkResp := me.do("POST", "/api/sessions/"+herdrSessID+"/herdr/lineage", map[string]any{
		"action":         "link",
		"child_pane":     "w1:p2",
		"child_term_id":  gotTerms["w1:p2"],
		"child_session":  "",
		"parent_pane":    "w1:p1",
		"parent_term_id": gotTerms["w1:p1"],
		"parent_session": "",
	})
	if linkResp.Status != http.StatusConflict || linkResp.json()["error"] != "occupant_changed" {
		t.Fatalf("N1: stale manual link = %d %s, want 409 occupant_changed", linkResp.Status, linkResp.Body)
	}
	rows, err := h.store.ListAgentLineage(ctx, uid, hid, srvKey)
	if err != nil {
		t.Fatalf("ListAgentLineage: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("N1: stale manual link wrote %d rows to agent_lineage, want 0: %+v", len(rows), rows)
	}
}

// Round 6 N3 (P3): When CORRAL_EXITED_AGENTS is off, POST .../seen and .../unread
// MUST reject unknown fields (`instance_id`, including empty string, and `round`
// on `/unread`) with HTTP 400 leaving pane state untouched, and overlong session
// on `/unread` MUST return error message "session is too long" (matching 23b1b894).
func TestRound6_N3_SeenAndUnreadRejectUnknownFieldsWhenOff(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = false })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))

	sshSrv := h.sshServer(t.TempDir())
	hr := me.do("POST", "/api/hosts", map[string]any{
		"name": "dev-n3", "address": "127.0.0.1", "port": sshSrv.Addr.Port,
		"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
	})
	mustStatus(t, hr, http.StatusCreated, "create host")
	hid := int64(hr.json()["id"].(float64))

	sr := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
	mustStatus(t, sr, http.StatusCreated, "open session")
	sessID := sr.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("terms.Get: %v", err)
	}
	sess.Persistence = store.PersistTmux
	sess.TmuxSession = "dev"
	sess.HostConfig = "cfg-n3"
	sess.SetTmuxIdentity("$0", "556", "/tmp/tmux-n3.sock")
	deadline := time.Now().Add(5 * time.Second)
	for sess.Client() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	var nowUnix atomic.Int64
	nowUnix.Store(time.Date(2026, 12, 15, 11, 5, 0, 0, time.UTC).Unix())
	h.srv.tmuxWatch.nowFn = func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() }
	var scanStep atomic.Int32
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		ps := "idle"
		if scanStep.Add(1) == 1 {
			ps = "busy"
		}
		return []byte(strings.Join([]string{
			"tmuxpanes=/tmp/tmux-n3.sock\x1f556\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fclaude\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1fTask",
			fmt.Sprintf("hostnow=%d", nowUnix.Load()),
			fmt.Sprintf("pid=100\nstart=50\nbtime=1700000000\nhz=100\nfg=1\nprocstart=50\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux-n3.sock,556,0\nTMUX_PANE=%%0", nowUnix.Load(), ps),
		}, "\x00")), nil
	}
	h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-n3"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[sess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	w.scanOnce(ctx)
	nowUnix.Add(1)
	w.scanOnce(ctx)

	var curRound int64
	w.mu.Lock()
	curRound = w.sessions[sess.ID].tracker.panes["%0"].round
	w.mu.Unlock()

	// 1. /seen with instance_id (non-empty AND empty string) MUST return 400 and leave pane done.
	for _, body := range []map[string]any{
		{"round": curRound, "session": "11111111-1111-1111-1111-111111111111", "instance_id": "inst_aaaaaaaaaaaaaaaaaaaaaaaa"},
		{"round": curRound, "session": "11111111-1111-1111-1111-111111111111", "instance_id": ""},
	} {
		r := me.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/%250/seen", body)
		if r.Status != http.StatusBadRequest {
			t.Fatalf("N3 OFF POST /seen(%v) = %d %s, want 400", body, r.Status, r.Body)
		}
		w.mu.Lock()
		st := w.sessions[sess.ID].tracker.panes["%0"].status
		w.mu.Unlock()
		if st != herdr.StatusDone {
			t.Fatalf("N3 OFF rejected /seen mutated status to %q, want done", st)
		}
	}

	// Mark seen cleanly with baseline body -> transitions to idle.
	rOk := me.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/%250/seen", map[string]any{
		"round":   curRound,
		"session": "11111111-1111-1111-1111-111111111111",
	})
	if rOk.Status != http.StatusOK || rOk.json()["seen"] != true {
		t.Fatalf("baseline /seen = %d %s, want 200 seen=true", rOk.Status, rOk.Body)
	}

	// 2. /unread with instance_id (non-empty AND empty string) or round MUST return 400 and leave pane idle.
	for _, body := range []map[string]any{
		{"session": "11111111-1111-1111-1111-111111111111", "instance_id": "inst_aaaaaaaaaaaaaaaaaaaaaaaa"},
		{"session": "11111111-1111-1111-1111-111111111111", "instance_id": ""},
		{"session": "11111111-1111-1111-1111-111111111111", "round": 1},
	} {
		r := me.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/%250/unread", body)
		if r.Status != http.StatusBadRequest {
			t.Fatalf("N3 OFF POST /unread(%v) = %d %s, want 400", body, r.Status, r.Body)
		}
		w.mu.Lock()
		st := w.sessions[sess.ID].tracker.panes["%0"].status
		w.mu.Unlock()
		if st != herdr.StatusIdle {
			t.Fatalf("N3 OFF rejected /unread mutated status to %q, want idle", st)
		}
	}

	// 3. /unread with >128-byte session MUST return 400 with exact baseline message "session is too long".
	rLong := me.do("POST", "/api/sessions/"+sess.ID+"/herdr/panes/%250/unread", map[string]any{
		"session": strings.Repeat("a", 129),
	})
	if rLong.Status != http.StatusBadRequest || rLong.json()["message"] != "session is too long" {
		t.Fatalf("N3 OFF overlong /unread = %d %s, want 400 message=\"session is too long\"", rLong.Status, rLong.Body)
	}
}

// Round 6 N4 (P3): When CORRAL_EXITED_AGENTS is off, tmux watcher MUST NOT
// compute or check internal instance IDs, so marking unread while the pane's
// process is swapped (claude:100:50 -> claude:101:60 with the same agent
// session) returns unread=true and transitions to done (matching 23b1b894).
// When ON, the existing instance-mismatch protection remains active (false/idle).
func TestRound6_N4_TmuxMarkUnreadDuringProcessSwapMatchesBaselineWhenOff(t *testing.T) {
	ctx := context.Background()
	for _, flagOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("flagOn=%v", flagOn), func(t *testing.T) {
			h := newHarness(t, func(c *config.Config) { c.ExitedAgents = flagOn })
			me := h.admin()
			uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))

			sshSrv := h.sshServer(t.TempDir())
			hr := me.do("POST", "/api/hosts", map[string]any{
				"name": fmt.Sprintf("dev-n4-%v", flagOn), "address": "127.0.0.1", "port": sshSrv.Addr.Port,
				"username": "alice", "auth": "password", "password": "alice-pass", "persistence": "none",
			})
			mustStatus(t, hr, http.StatusCreated, "create host")
			hid := int64(hr.json()["id"].(float64))

			sr := me.do("POST", "/api/sessions", map[string]any{"host_id": hid})
			mustStatus(t, sr, http.StatusCreated, "open session")
			sessID := sr.json()["id"].(string)
			sess, err := h.srv.terms.Get(uid, sessID)
			if err != nil {
				t.Fatalf("terms.Get: %v", err)
			}
			sess.Persistence = store.PersistTmux
			sess.TmuxSession = "dev"
			sess.HostConfig = "cfg-n4"
			sess.SetTmuxIdentity("$0", "557", "/tmp/tmux-n4.sock")
			deadline := time.Now().Add(5 * time.Second)
			for sess.Client() == nil && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}

			var nowUnix atomic.Int64
			nowUnix.Store(time.Date(2026, 12, 15, 11, 10, 0, 0, time.UTC).Unix())
			h.srv.tmuxWatch.nowFn = func() time.Time { return time.Unix(nowUnix.Load(), 0).UTC() }

			var swapped atomic.Bool
			h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
				pid, start := 100, 50
				if swapped.Load() {
					pid, start = 101, 60
				}
				return []byte(strings.Join([]string{
					fmt.Sprintf("tmuxpanes=/tmp/tmux-n4.sock\x1f557\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%%0\x1f0\x1f%d\x1f/dev/pts/0\x1fclaude\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1fTask", pid),
					fmt.Sprintf("hostnow=%d", nowUnix.Load()),
					fmt.Sprintf("pid=%d\nstart=%d\nbtime=1700000000\nhz=100\nfg=1\nprocstart=%d\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=idle\nwaitingfor=\nTMUX=/tmp/tmux-n4.sock,557,0\nTMUX_PANE=%%0", pid, start, start, nowUnix.Load()),
				}, "\x00")), nil
			}
			h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-n4"})
			t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
			h.srv.tmuxWatch.mu.Lock()
			w := h.srv.tmuxWatch.sessToHost[sess.ID]
			h.srv.tmuxWatch.mu.Unlock()
			w.scanOnce(ctx)

			w.mu.Lock()
			initialInst := w.sessions[sess.ID].tracker.panes["%0"].instanceID
			w.mu.Unlock()
			if !flagOn && initialInst != "" {
				t.Fatalf("N4: Flag-OFF must not compute internal instanceID, got %q", initialInst)
			}
			if flagOn && initialInst == "" {
				t.Fatal("N4: Flag-ON must compute internal instanceID")
			}

			// Swap process (claude:100:50 -> claude:101:60, same agent session) while unread is in flight.
			h.srv.tmuxWatch.beforeUnreadPersist = func() {
				swapped.Store(true)
				nowUnix.Add(1)
				w.scanOnce(ctx)
			}
			t.Cleanup(func() { h.srv.tmuxWatch.beforeUnreadPersist = nil })

			marked, err := h.srv.tmuxWatch.markUnreadInst(ctx, sess, "%0", "11111111-1111-1111-1111-111111111111", "", 0)
			if err != nil {
				t.Fatalf("markUnreadInst: %v", err)
			}
			w.mu.Lock()
			finalStatus := w.sessions[sess.ID].tracker.panes["%0"].status
			var movedExitedStatus string
			if ex := w.sessions[sess.ID].tracker.exited[initialInst]; ex != nil {
				movedExitedStatus = ex.status
			}
			w.mu.Unlock()

			if !flagOn {
				if !marked || finalStatus != herdr.StatusDone {
					t.Fatalf("N4 Flag-OFF during process swap = (unread=%v, status=%q), want (true, done)", marked, finalStatus)
				}
			} else {
				// Under Flag-ON, the new live occupant (claude:101:60) MUST stay idle (protected by instanceID),
				// while the old instance (claude:100:50) in tracker.exited absorbs the unread mark.
				if finalStatus != herdr.StatusIdle || movedExitedStatus != herdr.StatusDone {
					t.Fatalf("N4 Flag-ON during process swap = (unread=%v, liveStatus=%q, oldExitedStatus=%q), want liveStatus=idle oldExitedStatus=done", marked, finalStatus, movedExitedStatus)
				}
			}
		})
	}
}
