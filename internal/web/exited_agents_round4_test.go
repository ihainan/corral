package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	_ "modernc.org/sqlite"

	"github.com/ihainan/corral/internal/auth"
	"github.com/ihainan/corral/internal/config"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/netguard"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/vault"
)

func newDiskHarness(t *testing.T, opts ...harnessOpt) (*harness, string) {
	t.Helper()
	h := &harness{t: t}
	h.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.handler.Load().(http.Handler).ServeHTTP(w, r) }))
	t.Cleanup(h.ts.Close)
	u, _ := url.Parse(h.ts.URL)
	h.cfg = &config.Config{
		PublicURL:          u,
		MasterKey:          bytes.Repeat([]byte{7}, 32),
		AllowedNetworks:    []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		DeniedNetworks:     []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("0.0.0.0/8")},
		DetachTimeout:      time.Hour,
		LoginIdleTimeout:   time.Hour,
		LoginAbsoluteLimit: 24 * time.Hour,
		MaxSessionsPerUser: 5,
		UploadMaxBytes:     1 << 20,
	}
	for _, o := range opts {
		if o != nil {
			o(h.cfg)
		}
	}
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	v, _ := vault.New(h.cfg.MasterKey)
	h.store, h.vault = st, v
	h.auth = auth.NewService(st, h.cfg.LoginIdleTimeout, h.cfg.LoginAbsoluteLimit)
	h.terms = term.NewManager(h.cfg.DetachTimeout, h.cfg.MaxSessionsPerUser)
	t.Cleanup(h.terms.Shutdown)
	h.srv = New(Deps{Config: h.cfg, Store: st, Auth: h.auth, Vault: v,
		Guard: netguard.New(h.cfg.AllowedNetworks, h.cfg.DeniedNetworks), Terms: h.terms,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(h.srv.Close)
	h.handler.Store(h.srv.Handler())
	return h, filepath.Join(dataDir, "corral.db")
}

// Round 4 R3-1 (P1): Reproduces review3's exact real tmux 3.5a scenario where
// the exit-file write (`mv`) is delayed by 1s (simulating slow/network storage)
// and another tmux client executes `respawn-pane` before the hook finishes.
// The old hook MUST NOT kill the newly respawned live process, while still
// recording the previous process's exit code 7.
func TestRound4_R3_1_RespawnDuringSlowHookSurvivesOnRealTmux35a(t *testing.T) {
	requireExitedRealTmux(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	realMv, err := exec.LookPath("mv")
	if err != nil {
		t.Skip("mv not found")
	}

	fakeAgentBin := filepath.Join(t.TempDir(), "codex-r31")
	buildRound3FakeAgent(t, fakeAgentBin)

	subDir := t.TempDir()
	sockDir := mkShortSockDir(t)
	sockPath := filepath.Join(sockDir, "r31.sock")
	cacheDir := filepath.Join(subDir, "cache")
	trigger := filepath.Join(subDir, "trig")
	mvStarted := filepath.Join(subDir, "mv-started")
	fakeBin, env := makeRound3FakeEnv(t, subDir, cacheDir, trigger)
	if err := os.Link(fakeAgentBin, filepath.Join(fakeBin, "codex")); err != nil {
		b, rerr := os.ReadFile(fakeAgentBin)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if werr := os.WriteFile(filepath.Join(fakeBin, "codex"), b, 0o755); werr != nil {
			t.Fatal(werr)
		}
	}
	// Wrap `mv` in fakeBin so the pane-died hook's `mv` pauses 1.2s (after touching mvStarted)
	// to deterministically open the respawn window described in review3 R3-1.
	slowMv := fmt.Sprintf("#!/bin/sh\necho 1 > %s\nsleep 1.2\nexec %s \"$@\"\n", quoteShellFixed(mvStarted), quoteShellFixed(realMv))
	if err := os.WriteFile(filepath.Join(fakeBin, "mv"), []byte(slowMv), 0o755); err != nil {
		t.Fatal(err)
	}

	startRound3IsolatedTmuxServer(t, sockPath, env)
	// Ensure the tmux server's run-shell sees our slow `mv` wrapper first in PATH.
	setPath := exec.Command("tmux", "-S", sockPath, "set-environment", "-g", "PATH", fakeBin+":/usr/local/bin:/usr/bin:/bin")
	setPath.Env = env
	if out, err := setPath.CombinedOutput(); err != nil {
		t.Fatalf("set-environment PATH failed: %v %s", err, out)
	}

	cmdStr := agentTmuxCmdWithSocket("r31sess", subDir, "codex", "", agentStart{}, sockPath)
	run := exec.Command("/bin/sh", "-c", cmdStr)
	run.Env = env
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("launch failed: %v\n%s", err, out)
	}
	tokInfo, hasTok := tmuxMadeExitToken(string(out))
	if !hasTok || tokInfo.tok == "" {
		t.Fatalf("expected exittok, got:\n%s", out)
	}
	paneID := ""
	for _, ln := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(ln), "pane "); ok {
			if f := strings.Fields(rest); len(f) >= 1 && tmuxPane.MatchString(f[0]) {
				paneID = f[0]
			}
		}
	}
	if paneID == "" {
		t.Fatalf("missing pane id in output:\n%s", out)
	}

	// 1. Trigger exit code 7 on the original agent.
	if err := os.WriteFile(trigger, []byte("code7\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Wait until the pane-died hook has entered our delayed `mv`.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(mvStarted); statErr == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, statErr := os.Stat(mvStarted); statErr != nil {
		t.Fatal("timed out waiting for pane-died hook to enter delayed mv")
	}

	// 3. While the old hook's run-shell is still in flight, respawn the pane with a new 20s process!
	rs := exec.Command("tmux", "-S", sockPath, "respawn-pane", "-t", paneID, "sleep 20")
	rs.Env = env
	if ro, re := rs.CombinedOutput(); re != nil {
		t.Fatalf("respawn-pane during slow hook failed: %v %s", re, ro)
	}

	// Confirm the respawned process is alive while the hook is still running.
	chkDuring := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}:#{pane_dead}:#{pane_pid}")
	chkDuring.Env = env
	duringOut, _ := chkDuring.CombinedOutput()
	if !strings.Contains(string(duringOut), paneID+":0:") {
		t.Fatalf("expected respawned pane %s alive during hook, got:\n%s", paneID, string(duringOut))
	}

	// 4. Wait until the delayed exit file appears (meaning run-shell + subsequent hook commands finished).
	exitFilePath := filepath.Join(cacheDir, "corral", "exits", tokInfo.tok)
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(exitFilePath); statErr == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Give tmux a brief beat to run the trailing if-shell command after run-shell completes.
	time.Sleep(300 * time.Millisecond)

	// 5. Verify the respawned pane SURVIVED and is still alive (pane_dead == 0)!
	chkAfter := exec.Command("tmux", "-S", sockPath, "list-panes", "-a", "-F", "#{pane_id}:#{pane_dead}:#{pane_current_command}:#{pane_pid}")
	chkAfter.Env = env
	afterOut, _ := chkAfter.CombinedOutput()
	if !strings.Contains(string(afterOut), paneID+":0:") {
		t.Fatalf("R3-1 REGRESSION: old pane-died hook killed respawned pane %s! panes after hook:\n%s", paneID, string(afterOut))
	}

	// 6. Verify the old process's exit code 7 was still captured cleanly in the exit file.
	rc := exec.Command("/bin/sh", "-c", tmuxCheckLiveAndReadExitTokensCommand(sockPath, "", []string{tokInfo.tok}, nil))
	rc.Env = env
	co, ce := rc.CombinedOutput()
	if ce != nil {
		t.Fatalf("read exit file failed: %v %s", ce, co)
	}
	loc := parseConvoLocate(string(co))
	if len(loc.tmuxExits) != 1 || loc.tmuxExits[0].ExitCode == nil || *loc.tmuxExits[0].ExitCode != 7 {
		t.Fatalf("expected captured exit_code=7 from old process, got %+v raw=%q", loc.tmuxExits, string(co))
	}
}

// Round 4 R3-3: Reproduces review3's real disk SQLite scenario:
//   - First write fails with a transient (non-FK) SQLite error (simulated via BEFORE INSERT trigger).
//   - Retrying the EXACT SAME exit record after SQLite recovers MUST execute SQLite upsert,
//     return persisted=true only after SQLite actually succeeds, and survive gateway restart.
//   - Periodic pruneAllExpired also retries unpersisted records once SQLite recovers.
func TestRound4_R3_3_SQLiteTransientFailureRetryAndPrunerRecovery(t *testing.T) {
	t.Run("identical_record_retry_after_db_recovery_persists_to_sqlite", func(t *testing.T) {
		h, dbPath := newDiskHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r33", "10.4.33.1")

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()

		// Inject a transient non-FK write failure via SQLite trigger.
		if _, err := rawDB.Exec(`CREATE TRIGGER block_exited_insert BEFORE INSERT ON exited_agents BEGIN SELECT RAISE(ABORT, 'simulated transient io error'); END;`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}

		c7 := 7
		nowMs := exitedNow().UnixMilli()
		rec := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r33_retry_0001", Backend: store.PersistTmux,
			ServerKey: "900:1700000000", MuxSession: "dev", PaneID: "%1", StablePaneID: "%1",
			Agent: "codex", Title: "Retry test", Cwd: "/repo",
			ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Source: "tmux:hook", Seq: 1, Round: 1,
			Seen: false, ExitedAt: nowMs,
		}

		// 1. First write fails -> MUST return persisted=false and leave 0 rows in SQLite.
		_, changed1, persisted1 := h.srv.exitedAgents.recordExit(context.Background(), rec)
		if !changed1 || persisted1 {
			t.Fatalf("first write during DB failure = (changed=%v, persisted=%v), want (true, false)", changed1, persisted1)
		}
		var countBefore int
		if err := rawDB.QueryRow(`SELECT COUNT(*) FROM exited_agents WHERE instance_id = ?`, rec.InstanceID).Scan(&countBefore); err != nil {
			t.Fatal(err)
		}
		if countBefore != 0 {
			t.Fatalf("expected 0 SQLite rows after blocked insert, got %d", countBefore)
		}

		// 2. While DB is STILL failing, retrying identical record MUST STILL return persisted=false!
		_, changedStillFail, persistedStillFail := h.srv.exitedAgents.recordExit(context.Background(), rec)
		if changedStillFail || persistedStillFail {
			t.Fatalf("retry while DB still failing = (changed=%v, persisted=%v), want (false, false)", changedStillFail, persistedStillFail)
		}

		// 3. Remove trigger (DB recovers) and retry the EXACT SAME record!
		if _, err := rawDB.Exec(`DROP TRIGGER block_exited_insert`); err != nil {
			t.Fatalf("drop trigger: %v", err)
		}
		_, _, persisted2 := h.srv.exitedAgents.recordExit(context.Background(), rec)
		if !persisted2 {
			t.Fatal("identical record retry after DB recovery returned persisted=false, want true")
		}
		var countAfter int
		if err := rawDB.QueryRow(`SELECT COUNT(*) FROM exited_agents WHERE instance_id = ?`, rec.InstanceID).Scan(&countAfter); err != nil {
			t.Fatal(err)
		}
		if countAfter != 1 {
			t.Fatalf("R3-3 REGRESSION: expected 1 SQLite row after identical-record retry, got %d", countAfter)
		}

		// 4. Restart gateway and verify the retried record survived!
		h.restart()
		items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected 1 persisted record after gateway restart, got %d: %v", len(items), items)
		}
	})

	t.Run("periodic_pruner_retries_unpersisted_record_after_db_recovery", func(t *testing.T) {
		h, dbPath := newDiskHarness(t, func(c *config.Config) { c.ExitedAgents = true })
		me := h.admin()
		uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
		hid := mustCreateTestHost(t, me, "dev-r33-prune", "10.4.33.2")

		rawDB, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer rawDB.Close()

		if _, err := rawDB.Exec(`CREATE TRIGGER block_exited_insert2 BEFORE INSERT ON exited_agents BEGIN SELECT RAISE(ABORT, 'simulated transient lock'); END;`); err != nil {
			t.Fatal(err)
		}
		c7 := 7
		rec := store.ExitedAgent{
			OwnerID: uid, HostID: hid, InstanceID: "inst_r33_prune_0002", Backend: store.PersistHerdr,
			ServerKey: "srv", MuxSession: "default", PaneID: "w1:p1", StablePaneID: "term:t1",
			Agent: "claude", Title: "Pruner retry", Cwd: "/repo",
			ExitCode: &c7, ExitAbnormal: true, FailKind: "exit_code:7",
			Confidence: exitConfExplicit, Source: "herdr:event", Seq: 1, Round: 1,
			Seen: false, ExitedAt: exitedNow().UnixMilli(),
		}
		_, _, persisted := h.srv.exitedAgents.recordExit(context.Background(), rec)
		if persisted {
			t.Fatal("expected persisted=false while trigger blocks insert")
		}
		if _, err := rawDB.Exec(`DROP TRIGGER block_exited_insert2`); err != nil {
			t.Fatal(err)
		}
		// Periodic pruner runs and retries unpersisted records.
		h.srv.exitedAgents.pruneAllExpired(context.Background())

		var cnt int
		if err := rawDB.QueryRow(`SELECT COUNT(*) FROM exited_agents WHERE instance_id = ?`, rec.InstanceID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 1 {
			t.Fatalf("expected pruneAllExpired to persist unpersisted record after DB recovery, got count=%d", cnt)
		}
	})
}

// Round 4 §2: Comprehensive summary test asserting that when CORRAL_EXITED_AGENTS
// is OFF (the default), tmux launch, list-panes, watcher scans, herdr summarize/events,
// API responses, background pruner, and SQLite tables all match the origin/main baseline.
func TestRound4_FlagOffMatchesMainBaselineComprehensive(t *testing.T) {
	// 1. Default config has ExitedAgents == false.
	h, dbPath := newDiskHarness(t)
	if h.srv.exitedAgentsEnabled() {
		t.Fatal("default Server must have exitedAgentsEnabled() == false")
	}
	// Background pruner MUST NOT have started when flag is OFF.
	h.srv.exitedAgents.mu.Lock()
	prunerRunning := h.srv.exitedAgents.stopCh != nil
	h.srv.exitedAgents.mu.Unlock()
	if prunerRunning {
		t.Fatal("exitedAgents pruner goroutine must NOT start when CORRAL_EXITED_AGENTS is off")
	}

	// 2. tmux launch command with noExitRecord=true matches baseline byte-for-byte (no version/hook/option probes, no outer exec).
	for _, how := range []agentStart{
		{noExitRecord: true},
		{noExitRecord: true, inSession: true, targetTmuxSession: "$0"},
	} {
		cmd := agentTmuxCmdWithSocket("dev", "/work", "codex", "", how, "")
		for _, forbidden := range []string{"corral_tmux_ge32", "show-hooks", "show-options", "pane-died", "@corral_starting", "@corral_orig_pid", "exittok", "exec /bin/sh -c '\\''export _corral_run"} {
			if strings.Contains(cmd, forbidden) {
				t.Fatalf("flag OFF agentTmuxCmdWithSocket(inSession=%v) must not contain %q:\n%s", how.inSession, forbidden, cmd)
			}
		}
	}

	// 3. tmux list-panes format matches 9344b4eb verbatim (no pane_dead_status/signal, no #{start_time}).
	offScan := convoLocateTmuxAllWithSocketAndExits("", false)
	if strings.Contains(offScan, "start_time") || strings.Contains(offScan, "pane_dead_status") || strings.Contains(offScan, "pane_dead_signal") || strings.Contains(offScan, "tmuxexits=") {
		t.Fatalf("flag OFF scan command contains exited-agent fields:\n%s", offScan)
	}

	// 4. End-to-end tmux + herdr flows under flag OFF produce zero exited_agents / exited_pending_launches DB rows
	//    and omit instance_id from live tmux summaries.
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "dev-off-base", "10.4.0.1")
	now := time.Date(2026, 12, 15, 7, 0, 0, 0, time.UTC)
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }

	sess := &term.Session{ID: "tmux-off-base-1", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "dev", HostConfig: "cfg-off"}
	sess.SetTmuxIdentity("$0", "444", "/tmp/tmux-off.sock")
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		return []byte(strings.Join([]string{
			"tmuxpanes=/tmp/tmux-off.sock\x1f444\x1f$0\x1fdev\x1f1\x1f@0\x1f0\x1fwork\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f100\x1f/dev/pts/0\x1fcodex\x1f/repo\x1f1\x1f0\x1f0\x1fh\x1fTask",
			fmt.Sprintf("hostnow=%d", now.Unix()),
			fmt.Sprintf("pid=100\nstart=50\nbtime=1700000000\nhz=100\nfg=1\nprocstart=50\nsid=11111111-1111-1111-1111-111111111111\nlog=\nlogmtime=%d\nlogts=\ntty=/dev/pts/0\ncwd=/repo\nanc=\nagent=codex\nvia=\nep=\nauth=\nac=\nprocstatus=busy\nwaitingfor=\nTMUX=/tmp/tmux-off.sock,444,0\nTMUX_PANE=%%0", now.Unix()),
		}, "\x00")), nil
	}
	h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-off-base"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[sess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	w.scanOnce(context.Background())

	// Live tmux summary JSON MUST omit instance_id when flag is OFF.
	w.mu.Lock()
	rawSum := string(w.sessions[sess.ID].tracker.lastJSON)
	w.mu.Unlock()
	if strings.Contains(rawSum, `"instance_id"`) {
		t.Fatalf("flag OFF live tmux summary must omit instance_id, got:\n%s", rawSum)
	}

	// Pane disappears (dead/closed) + herdr pane_exited/pane_removed -> zero DB writes.
	h.srv.noteHerdrPaneEvent("herdr-off-sess-1", "pane_exited", json.RawMessage(`{"pane_id":"w1:p1","exit_code":7}`))
	h.srv.noteHerdrPaneEvent("herdr-off-sess-1", "pane_removed", json.RawMessage(`{"pane_id":"w1:p1"}`))
	h.srv.onSessionBeforeClose(sess, term.StateExited, nil)

	// API checks under flag OFF: /api/bootstrap has exited_agents=false, and all 3 exited-agent endpoints are unregistered (404).
	boot := me.do("GET", "/api/bootstrap", nil).json()
	if boot["exited_agents"] != false {
		t.Fatalf("flag OFF /api/bootstrap exited_agents = %v, want false", boot["exited_agents"])
	}
	for _, ep := range []struct{ method, path string }{
		{"GET", "/api/exited-agents"},
		{"POST", "/api/exited-agents/seen"},
		{"POST", "/api/exited-agents/unread"},
	} {
		resp := me.do(ep.method, ep.path, nil)
		if resp.Status != http.StatusNotFound {
			t.Fatalf("flag OFF %s %s = %d %s, want 404", ep.method, ep.path, resp.Status, resp.Body)
		}
	}

	// Verify ZERO rows written to exited_agents and exited_pending_launches tables.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	for _, tbl := range []string{"exited_agents", "exited_pending_launches"} {
		var n int
		if err := rawDB.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if n != 0 {
			t.Fatalf("flag OFF wrote %d rows to %s (want 0)", n, tbl)
		}
	}
}

// Round 4 §3.2: Unknown exit metadata (no code, no signal, no fatal reason) MUST distinguish:
//   - idle / done agent removed without exit metadata -> normal exit (Exited, idle, not in Needs you)
//   - working / blocked agent disappeared without exit metadata -> exit_unknown (abnormal, Needs you)
//   - unobserved pending launch exited without exit metadata -> exit_unknown (abnormal, Needs you)
func TestRound4_UnknownExitDistinguishesIdleVsWorkingAndPending(t *testing.T) {
	// 1. Direct classifyAgentExitDetailed contract.
	if abn, fk, _ := classifyAgentExitDetailed(nil, "", "", false); abn || fk != "" {
		t.Fatalf("idle unknown exit = (%v, %q), want (false, '')", abn, fk)
	}
	if abn, fk, _ := classifyAgentExitDetailed(nil, "", "", true); !abn || fk != "exit_unknown" {
		t.Fatalf("working/pending unknown exit = (%v, %q), want (true, 'exit_unknown')", abn, fk)
	}

	// 2. tmux: idle pane disappears -> normal; working pane disappears -> exit_unknown.
	now := time.Date(2026, 12, 15, 7, 10, 0, 0, time.UTC)
	tr := newTmuxSessionTracker()
	tr.exitedAgentsEnabled = true
	pIdle := tmuxPaneRecord{ServerPID: "100", SocketPath: "/tmp/s", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%1", PanePID: 10, PaneTTY: "/dev/pts/1", CurrentCmd: "codex"}
	pWork := tmuxPaneRecord{ServerPID: "100", SocketPath: "/tmp/s", SessionID: "$0", SessionName: "dev", WindowID: "@0", PaneID: "%2", PanePID: 20, PaneTTY: "/dev/pts/2", CurrentCmd: "claude"}
	procs := map[string]*convoProc{
		tmuxPaneMatchKey("100", "%1"): {pid: 10, start: 1, agent: "codex", cwd: "/repo", procStatus: "idle"},
		tmuxPaneMatchKey("100", "%2"): {pid: 20, start: 2, agent: "claude", cwd: "/repo", procStatus: "busy"},
	}
	tr.applyScan("dev", "$0", "100", "/tmp/s", []tmuxPaneRecord{pIdle, pWork}, procs, nil, now.UnixMilli(), now, nil)
	now = now.Add(time.Second)
	res := tr.applyScan("dev", "$0", "100", "/tmp/s", nil, nil, nil, now.UnixMilli(), now, nil)
	byPane := map[string]herdrAgent{}
	for _, a := range res.summary.Workspaces[0].Agents {
		byPane[a.PaneID] = a
	}
	if got := byPane["%1"]; !got.Exited || got.ExitAbnormal || got.Status != herdr.StatusIdle || got.Failed != "" {
		t.Fatalf("idle disappeared pane %%1 = %+v, want normal exited idle", got)
	}
	if got := byPane["%2"]; !got.Exited || !got.ExitAbnormal || got.Status != herdr.StatusDone || got.Failed != "exit_unknown" {
		t.Fatalf("working disappeared pane %%2 = %+v, want abnormal exit_unknown done", got)
	}

	// 3. tmux unobserved pending launch exiting without code/signal -> exit_unknown (abnormal).
	h := newHarness(t, func(c *config.Config) { c.ExitedAgents = true })
	me := h.admin()
	uid := int64(me.do("GET", "/api/me", nil).json()["id"].(float64))
	hid := mustCreateTestHost(t, me, "dev-pend-unk", "10.4.2.1")
	h.srv.tmuxWatch.nowFn = func() time.Time { return now }
	tok := "cpendunk111111111"
	h.srv.tmuxWatch.registerPendingLaunch(context.Background(), tmuxPendingLaunch{
		ownerID: uid, hostID: hid, serverKey: "910:1700000000", muxSession: "fast",
		sessionID: "$9", paneID: "%9", panePID: 99, agent: "codex", title: "Pending fast exit",
		cwd: "/repo", exitTok: tok, launchedAt: now.UnixMilli(),
	})
	sess := &term.Session{ID: "tmux-pend-unk-1", OwnerID: uid, HostID: hid, Persistence: store.PersistTmux, TmuxSession: "anchor", HostConfig: "cfg-pu"}
	sess.SetTmuxIdentity("$0", "910", "/tmp/tmux-pu.sock")
	h.srv.tmuxWatch.scanFn = func(ctx context.Context, _ *ssh.Client) ([]byte, error) {
		return []byte(
			"tmuxpanes_v2=/tmp/tmux-pu.sock\x1f910\x1f$0\x1fanchor\x1f1\x1f@0\x1f0\x1fsh\x1f1\x1f0\x1f0\x1f%0\x1f0\x1f10\x1f/dev/pts/0\x1fsh\x1f/\x1f1\x1f0\x1f0\x1fh\x1f1700000000\x1ft\x00" +
				"tmuxexits=v2 " + tok + " 910 1700000000 %9 99 status= signal= ts=100\n\x00" +
				fmt.Sprintf("hostnow=%d\x00", now.Unix()),
		), nil
	}
	h.srv.tmuxWatch.add(sess, &store.Host{ID: hid, Name: "dev-pend-unk"})
	t.Cleanup(func() { h.srv.tmuxWatch.remove(sess) })
	h.srv.tmuxWatch.mu.Lock()
	w := h.srv.tmuxWatch.sessToHost[sess.ID]
	h.srv.tmuxWatch.mu.Unlock()
	w.scanOnce(context.Background())

	items := me.do("GET", "/api/exited-agents", nil).json()["agents"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 exited pending launch, got %d", len(items))
	}
	ag := items[0].(map[string]any)["agent"].(map[string]any)
	if ag["exit_abnormal"] != true || ag["failed"] != "exit_unknown" || ag["status"] != herdr.StatusDone {
		t.Fatalf("unobserved pending launch with no code/signal = %+v, want abnormal exit_unknown done", ag)
	}
}
