package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
)

func setupCoveredAgentsEventsWS(t *testing.T, v1Dir string, hostName string, extraExec func(cmd string) func(ch ssh.Channel)) (*harness, *testutil.SSHServer, *client, int64, int64, *wsPushReader) {
	t.Helper()
	h := newHarness(t, func(c *config.Config) {
		c.CorraldDir = v1Dir
		c.GatewayID = "gw-spinner-notify.local"
	})
	h.srv.events.SetCoalesceWindow(25 * time.Millisecond)
	admin := h.admin()
	srv, home := startCorraldSSH(t)
	var extraEnv []string
	if tb := os.TempDir(); tb != "" && tb != "/tmp" {
		extraEnv = append(extraEnv, "CORRALD_TEST_TMP_BASE="+tb)
	}
	corraldExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.Contains(cmd, gw.CommandTag) || strings.Contains(cmd, "corrald")
	}, extraEnv...)
	if extraExec != nil {
		srv.HandleExec(func(cmd string) func(ch ssh.Channel) {
			if fn := extraExec(cmd); fn != nil {
				return fn
			}
			return corraldExec(cmd)
		})
	}
	hostID, _ := createAndPinHost(t, admin, srv, hostName)
	uid := int64(admin.do("GET", "/api/me", nil).json()["id"].(float64))

	ws, _, err := dialEventsWS(t, h, admin, h.cfg.Origin())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	rd := startPushReader(ws)
	_ = rd.next(t, 2*time.Second) // initial cover=[]
	sendWatchHosts(t, ws, []int64{hostID})
	waitUserWatching(t, h.srv.events, uid, []int64{hostID})

	startCorraldInstall(t, admin, hostID)
	waitCorraldState(t, admin, hostID, "running")
	deadline := time.Now().Add(8 * time.Second)
	for {
		m := rd.next(t, time.Until(deadline))
		if m.T == "cover" && slices.Equal(m.Hosts, []int64{hostID}) {
			break
		}
	}
	return h, srv, admin, uid, hostID, rd
}

func waitNextAgentsPush(t *testing.T, rd *wsPushReader, hostID int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			t.Fatalf("timed out waiting for agents push for host %d", hostID)
		}
		m := rd.next(t, rem)
		if m.T == "agents" && m.Host == hostID {
			return
		}
	}
}

func expectNoAgentsPush(t *testing.T, rd *wsPushReader, hostID int64, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		select {
		case m := <-rd.ch:
			if m.T == "agents" && m.Host == hostID {
				t.Fatalf("unexpected agents push for host %d: %+v", hostID, m)
			}
		case <-rd.closed:
			t.Fatalf("events ws closed unexpectedly")
		case <-time.After(rem):
			return
		}
	}
}

func TestHerdrSpinnerPushSuppression(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)

	type snapState struct {
		wsLabel  string
		tabLabel string
		paneLbl  string
		title    string
		status   string
		stateSeq int64
	}
	var mu sync.Mutex
	cur := snapState{
		wsLabel:  "⠂ WS",
		tabLabel: "⠂ Tab",
		paneLbl:  "⠂ Pane",
		title:    "⠂ Fix auth",
		status:   herdr.StatusIdle,
		stateSeq: 1,
	}
	eventCh := make(chan string, 16)
	subscribed := make(chan struct{})
	var subOnce sync.Once

	extraExec := func(cmd string) func(ch ssh.Channel) {
		if cmd == herdr.KeysCommand {
			return noHerdrConfig
		}
		if cmd == herdr.DiscoverCommand {
			return func(ch ssh.Channel) {
				_, _ = ch.Write([]byte(`{"sessions":[{"name":"default","default":true,"running":true,"socket_path":"/run/herdr-spin.sock"}]}`))
				ch.CloseWrite()
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			}
		}
		return nil
	}

	h, srv, admin, uid, hostID, rd := setupCoveredAgentsEventsWS(t, v1Dir, "herdr-spin-box", extraExec)

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "direct-streamlocal@openssh.com" {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			defer ch.Close()
			r := bufio.NewReader(ch)
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(line, &req) != nil {
				return
			}
			switch req.Method {
			case "session.snapshot":
				mu.Lock()
				st := cur
				mu.Unlock()
				resp := map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"snapshot": map[string]any{
							"version":   "0.8.0",
							"server_id": "herdr-spin-srv-1",
							"workspaces": []map[string]any{{
								"workspace_id": "w1",
								"label":        st.wsLabel,
								"number":       1,
								"focused":      true,
								"agent_status": st.status,
							}},
							"tabs": []map[string]any{{
								"tab_id":       "t1",
								"workspace_id": "w1",
								"label":        st.tabLabel,
								"number":       1,
							}},
							"panes": []map[string]any{{
								"pane_id":                 "w1:p1",
								"workspace_id":            "w1",
								"tab_id":                  "t1",
								"label":                   st.paneLbl,
								"agent":                   "claude",
								"agent_status":            st.status,
								"terminal_title_stripped": st.title,
								"cwd":                     "/repo",
								"focused":                 true,
								"terminal_id":             "term-1",
								"state_change_seq":        st.stateSeq,
							}},
						},
					},
				}
				b, _ := json.Marshal(resp)
				_, _ = ch.Write(append(b, '\n'))
			case "events.subscribe":
				_, _ = ch.Write([]byte(`{"id":"` + req.ID + `","result":{"ok":true}}` + "\n"))
				subOnce.Do(func() { close(subscribed) })
				for ev := range eventCh {
					if _, err := ch.Write([]byte(ev + "\n")); err != nil {
						return
					}
				}
			}
		}()
		return true
	})

	// Update host persistence to herdr and open a session so watchHerdr runs.
	r := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": map[string]any{"kind": "herdr", "name": ""}})
	mustStatus(t, r, 201, "open herdr session")
	sessID := r.json()["id"].(string)
	sess, err := h.srv.terms.Get(uid, sessID)
	if err != nil {
		t.Fatalf("session %s not found: %v", sessID, err)
	}
	t.Cleanup(func() { close(eventCh) })

	select {
	case <-subscribed:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for herdr events.subscribe")
	}

	// Wait for initial summary AND ReadKeys completion to land, then drain initial agents pushes.
	eventually(t, "initial herdr meta published with keys read", func() bool {
		meta := string(sess.CurrentMeta())
		return strings.Contains(meta, `"title":"⠂ Fix auth"`) &&
			!strings.Contains(meta, `"keys_unknown":true`)
	})
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	// Wait past the 25ms CoalesceWindow so any follow-up push from ReadKeys finishing
	// has arrived on rd.ch, then drain thoroughly.
	time.Sleep(200 * time.Millisecond)
	for {
		select {
		case <-rd.ch:
		default:
			goto drained
		}
	}
drained:

	pushUpdate := func(next snapState, wantRawTitle, wantStatus string) {
		t.Helper()
		mu.Lock()
		cur = next
		mu.Unlock()
		eventCh <- `{"event":"pane.updated","data":{}}`
		eventually(t, "herdr meta updated to "+wantRawTitle+"/"+wantStatus, func() bool {
			meta := string(sess.CurrentMeta())
			return strings.Contains(meta, fmt.Sprintf(`"title":%q`, wantRawTitle)) &&
				strings.Contains(meta, fmt.Sprintf(`"status":%q`, wantStatus))
		})
	}

	// 1. Status change (idle -> working) -> 1 notification.
	pushUpdate(snapState{
		wsLabel:  "⠂ WS",
		tabLabel: "⠂ Tab",
		paneLbl:  "⠂ Pane",
		title:    "⠂ Fix auth",
		status:   herdr.StatusWorking,
		stateSeq: 2,
	}, "⠂ Fix auth", herdr.StatusWorking)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 2. Spinner-only frame swaps across braille, ◐◑◒◓, and Claude ·✢✳✶✻✽* -> 0 notifications,
	//    while PublishMeta still publishes the raw title.
	frames := []string{"⠐", "◐", "◑", "◒", "◓", "·", "✢", "✳", "✶", "✻", "✽", "*"}
	for _, f := range frames {
		next := snapState{
			wsLabel:  f + " WS",
			tabLabel: f + " Tab",
			paneLbl:  f + " Pane",
			title:    f + " Fix auth",
			status:   herdr.StatusWorking,
			stateSeq: 2,
		}
		pushUpdate(next, f+" Fix auth", herdr.StatusWorking)
		expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)
	}

	// 3. Non-spinner text change -> 1 notification.
	pushUpdate(snapState{
		wsLabel:  "* WS",
		tabLabel: "* Tab",
		paneLbl:  "* Pane",
		title:    "* Fix login",
		status:   herdr.StatusWorking,
		stateSeq: 2,
	}, "* Fix login", herdr.StatusWorking)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 4. Spinner prefix disappears (busy -> idle prefix drop) -> 1 notification.
	pushUpdate(snapState{
		wsLabel:  "* WS",
		tabLabel: "* Tab",
		paneLbl:  "* Pane",
		title:    "Fix login",
		status:   herdr.StatusWorking,
		stateSeq: 2,
	}, "Fix login", herdr.StatusWorking)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)
}

func TestTmuxSpinnerPushSuppression(t *testing.T) {
	v1Dir, _ := buildTestCorraldDist(t)
	h, _, _, uid, hostID, rd := setupCoveredAgentsEventsWS(t, v1Dir, "tmux-spin-box", nil)

	sess := &term.Session{
		ID: "tmux-spin-sess", OwnerID: uid, HostID: hostID, HostName: "tmux-spin-box", HostConfig: "cfg-spin",
		Persistence: store.PersistTmux, TmuxSession: "dev",
	}
	sess.SetTmuxIdentity("$0", "900", "/tmp/tmux/default")
	host := &store.Host{ID: hostID, Name: "tmux-spin-box"}
	sidA := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

	var scanMu sync.Mutex
	var currentScan string
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		scanMu.Lock()
		s := currentScan
		scanMu.Unlock()
		return []byte(s), nil
	}

	nowSec := time.Now().Unix()
	makeScan := func(winName, paneTitle, pStatus string) string {
		return strings.Join([]string{
			"tmuxpanes=" + tmuxPaneLine("/tmp/tmux/default", "900", "$0", "dev", 1, "@0", 0, winName, 1, "%0", 0, 100, "/dev/pts/1", "claude", "/home/alice/api", 1, 0, 0, paneTitle),
			fmt.Sprintf("hostnow=%d", nowSec),
			fmt.Sprintf("pid=501\nstart=10\nbtime=1700000000\nhz=100\nfg=1\nprocstart=10\nsid=%s\nlog=/home/alice/.claude/projects/a/%s.jsonl\nlogmtime=%d\nlogts=\ntty=/dev/pts/1\ncwd=/home/alice/api\nanc=100:bash,\nagent=claude\nvia=\nep=\nauth=\nac=\nprocstatus=%s\nwaitingfor=\nTMUX=/tmp/tmux/default,900,0\nTMUX_PANE=%%0", sidA, sidA, nowSec, pStatus),
		}, "\x00")
	}

	ws := &tmuxWatchedSession{sess: sess, host: host, tracker: newTmuxSessionTracker()}
	w := &tmuxHostWatcher{
		mgr:      &h.srv.tmuxWatch,
		key:      tmuxHostKey{ownerID: uid, hostID: hostID, hostConfig: "cfg-spin"},
		sessions: map[string]*tmuxWatchedSession{sess.ID: ws},
		nudgeCh:  make(chan struct{}, 1),
	}
	h.srv.tmuxWatch.mu.Lock()
	h.srv.tmuxWatch.hosts = map[tmuxHostKey]*tmuxHostWatcher{w.key: w}
	h.srv.tmuxWatch.sessToHost = map[string]*tmuxHostWatcher{sess.ID: w}
	h.srv.tmuxWatch.mu.Unlock()
	t.Cleanup(func() {
		h.srv.tmuxWatch.remove(sess)
	})

	runScan := func(winName, paneTitle, pStatus string) {
		t.Helper()
		scanMu.Lock()
		currentScan = makeScan(winName, paneTitle, pStatus)
		scanMu.Unlock()
		w.scanOnce(context.Background())
		if !strings.Contains(string(sess.CurrentMeta()), fmt.Sprintf(`"title":%q`, paneTitle)) {
			t.Fatalf("expected PublishMeta to contain raw title %q, got %s", paneTitle, string(sess.CurrentMeta()))
		}
	}

	// Initial scan -> 1 notification.
	runScan("⠂ main", "⠂ Fix auth", "busy")
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 1. Spinner-only frame swaps -> 0 notifications, PublishMeta still gets raw title.
	for _, f := range []string{"⠐", "◐", "◑", "·", "✢", "✳", "✶", "✻", "✽", "*"} {
		runScan(f+" main", f+" Fix auth", "busy")
		expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)
	}

	// 2. Text change -> 1 notification.
	runScan("* main", "* Fix login", "busy")
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 3. Prefix disappears while still busy -> 1 notification.
	runScan("* main", "Fix login", "busy")
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 4. Status change (busy -> idle => done) -> 1 notification.
	runScan("* main", "Fix login", "idle")
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	// 5. markSeen (rebuildSummaryLocked: done -> idle) -> 1 notification, and
	//    subsequent spinner-only swap on window name must NOT notify.
	w.mu.Lock()
	pb, changed := ws.tracker.markSeen("%0")
	ws.metaSeq++
	seq := ws.metaSeq
	w.mu.Unlock()
	if !changed || len(pb) == 0 {
		t.Fatalf("expected markSeen to rebuild summary")
	}
	ws.publishMeta(seq, pb, h.srv.events)
	waitNextAgentsPush(t, rd, hostID, 2*time.Second)
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)

	runScan("⠂ main", "Fix login", "idle")
	expectNoAgentsPush(t, rd, hostID, 120*time.Millisecond)
}

func TestNormalizeSpinnerTitle(t *testing.T) {
	// All spinner frame families normalize to the same canonical prefix.
	spinnerFrames := []string{"⠂", "⠐", "⠋", "⣿", "◐", "◑", "◒", "◓", "·", "✢", "✳", "✶", "✻", "✽", "*", "○", "●", "◌"}
	want := string(canonicalSpinnerRune) + " Fix auth"
	for _, f := range spinnerFrames {
		if got := normalizeSpinnerTitle(f + " Fix auth"); got != want {
			t.Errorf("normalizeSpinnerTitle(%q) = %q, want %q", f+" Fix auth", got, want)
		}
	}
	// Only a single leading spinner rune followed by whitespace or end-of-string is normalized.
	if got := normalizeSpinnerTitle("* 项目"); got != string(canonicalSpinnerRune)+" 项目" {
		t.Errorf("single spinner + space: got %q", got)
	}
	if got := normalizeSpinnerTitle("** 项目"); got != "** 项目" {
		t.Errorf("double asterisk must NOT collapse: got %q, want %q", got, "** 项目")
	}
	if normalizeSpinnerTitle("* 项目") == normalizeSpinnerTitle("** 项目") {
		t.Errorf("* 项目 and ** 项目 must remain distinct so renaming notifies")
	}
	if got := normalizeSpinnerTitle("*foo"); got != "*foo" {
		t.Errorf("spinner glued to word must NOT normalize: got %q, want %q", got, "*foo")
	}
	if got := normalizeSpinnerTitle("⠂⠐ Fix auth"); got != "⠂⠐ Fix auth" {
		t.Errorf("consecutive spinners without space must NOT collapse: got %q", got)
	}
	if got := normalizeSpinnerTitle("⠂"); got != string(canonicalSpinnerRune) {
		t.Errorf("spinner at end of string: got %q, want %q", got, string(canonicalSpinnerRune))
	}
	if normalizeSpinnerTitle("○ 项目") != normalizeSpinnerTitle("● 项目") {
		t.Errorf("○ 项目 and ● 项目 must stay equivalent animation frames")
	}
	// Leading whitespace before spinner is preserved while frame is normalized.
	if got := normalizeSpinnerTitle("  ⠐ Fix auth"); got != "  "+want {
		t.Errorf("leading spaces: got %q, want %q", got, "  "+want)
	}
	// Absence of prefix remains distinct from presence of prefix.
	if got := normalizeSpinnerTitle("Fix auth"); got != "Fix auth" || got == want {
		t.Errorf("no-prefix title: got %q, want %q (distinct from %q)", got, "Fix auth", want)
	}
	// Spinner in the middle of text is untouched.
	if got := normalizeSpinnerTitle("Fix ⠂ auth"); got != "Fix ⠂ auth" {
		t.Errorf("mid-string spinner: got %q", got)
	}
	// Codex status segment: spinner swaps match, Action Required stays distinct.
	if normalizeSpinnerTitle("⠂ | task | proj") != normalizeSpinnerTitle("⠐ | task | proj") {
		t.Errorf("codex spinner status segments should match")
	}
	if normalizeSpinnerTitle("⠂ | task | proj") == normalizeSpinnerTitle("[ ! ] Action Required | task | proj") {
		t.Errorf("codex Action Required must remain distinct from spinner")
	}
}

func TestSemanticWorkspacesDeepCopy(t *testing.T) {
	orig := herdrSummary{
		ScanSeq:    42,
		FGInputSeq: 7,
		Workspaces: []herdrWorkspace{{
			ID:    "w1",
			Label: "⠂ WS",
			Agents: []herdrAgent{{
				PaneID:   "w1:p1",
				Title:    "⠐ Fix auth",
				TabLabel: "◐ Tab",
				Label:    "✻ Pane",
			}},
		}},
	}
	sem := semanticHerdrSummary(orig)
	if sem.ScanSeq != 0 || sem.FGInputSeq != 0 {
		t.Fatalf("expected ScanSeq/FGInputSeq cleared, got %d/%d", sem.ScanSeq, sem.FGInputSeq)
	}
	if orig.Workspaces[0].Label != "⠂ WS" ||
		orig.Workspaces[0].Agents[0].Title != "⠐ Fix auth" ||
		orig.Workspaces[0].Agents[0].TabLabel != "◐ Tab" ||
		orig.Workspaces[0].Agents[0].Label != "✻ Pane" {
		t.Fatalf("semanticHerdrSummary mutated original data: %+v", orig)
	}
	if sem.Workspaces[0].Label != "⠋ WS" ||
		sem.Workspaces[0].Agents[0].Title != "⠋ Fix auth" ||
		sem.Workspaces[0].Agents[0].TabLabel != "⠋ Tab" ||
		sem.Workspaces[0].Agents[0].Label != "⠋ Pane" {
		t.Fatalf("unexpected semantic normalized titles: %+v", sem.Workspaces[0])
	}
}
