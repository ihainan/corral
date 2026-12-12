package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// TestUX12EnvHostCapsAndTier covers B27 (non-Linux, old tmux, /proc unreadable),
// B30 (broken herdr binary), and B33 (unified login-shell PATH across detection,
// discovery, and launch).
func TestUX12EnvHostCapsAndTier(t *testing.T) {
	t.Run("HostExperienceLevel table", func(t *testing.T) {
		cases := []struct {
			name    string
			auth    string
			caps    *store.HostCapabilities
			corrald bool
			want    string
		}{
			{
				name: "macOS with tmux is basic (terminal and files only)",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "Darwin", Tmux: store.CapInstalled, TmuxVersion: "3.4", Herdr: store.CapMissing},
				want: LevelBasic,
			},
			{
				name: "FreeBSD with tmux is basic",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "FreeBSD", Tmux: store.CapInstalled, TmuxVersion: "3.4", Herdr: store.CapMissing},
				want: LevelBasic,
			},
			{
				name: "Linux with unreadable proc is basic",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcUnreadable, Tmux: store.CapInstalled, TmuxVersion: "3.4", Herdr: store.CapMissing},
				want: LevelBasic,
			},
			{
				name: "Linux with tmux 2.9a and no herdr is basic",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapInstalled, TmuxVersion: "2.9a", Herdr: store.CapMissing},
				want: LevelBasic,
			},
			{
				name: "Linux with broken herdr and no tmux is basic",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapMissing, Herdr: store.CapBroken},
				want: LevelBasic,
			},
			{
				name:    "Linux with broken herdr and corrald running is still basic",
				auth:    store.AuthKey,
				caps:    &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapMissing, Herdr: store.CapBroken},
				corrald: true,
				want:    LevelBasic,
			},
			{
				name:    "Linux with runnable herdr and corrald is full",
				auth:    store.AuthKey,
				caps:    &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapMissing, Herdr: store.CapInstalled, HerdrVersion: "0.9.5"},
				corrald: true,
				want:    LevelFull,
			},
			{
				name: "Linux with tmux 3.4 is standard",
				auth: store.AuthKey,
				caps: &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapInstalled, TmuxVersion: "3.4", Herdr: store.CapMissing},
				want: LevelStandard,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := HostExperienceLevel(tc.auth, false, tc.caps, tc.corrald); got != tc.want {
					t.Fatalf("HostExperienceLevel = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("hostCapsScript marks non-runnable herdr as broken (B30)", func(t *testing.T) {
		shPath, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh not available")
		}
		binDir := filepath.Join(t.TempDir(), "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Failing herdr executable producing no stdout on --version / version.
		herdrBin := filepath.Join(binDir, "herdr")
		if err := os.WriteFile(herdrBin, []byte("#!/bin/sh\nexit 127\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		const nonce = "deadbeef0011"
		cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce, "")
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + binDir + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
		}
		caps, done := parseHostCapabilitiesWithDone(string(out), nonce, 1700000500)
		if !done {
			t.Fatalf("expected probe_done=1 in output:\n%s", out)
		}
		if caps.Herdr != store.CapBroken {
			t.Fatalf("Herdr = %q, want %q\n%s", caps.Herdr, store.CapBroken, out)
		}
	})

	t.Run("PATH resolution unified across detection, discovery, and launch (B33)", func(t *testing.T) {
		if strings.ContainsAny(sshx.LoginShellPathSh, "'\\") {
			t.Fatalf("LoginShellPathSh must not contain single quotes or backslashes")
		}
		for name, cmd := range map[string]string{
			"picker.tmuxListCommandForSocket": tmuxListCommandForSocket(""),
			"herdr.DiscoverCommand":           herdr.DiscoverCommand,
			"term.TmuxNewCommand":             term.TmuxNewCommand("demo"),
			"term.HerdrCommand":               term.HerdrCommand("demo"),
			"term.HerdrAttachCommand":         term.HerdrAttachCommand("demo"),
		} {
			if !strings.Contains(cmd, "lpath=$(") {
				t.Errorf("%s missing login-shell PATH fallback: %s", name, cmd)
			}
		}
	})
}

// TestUX12EnvHostDiagnosticsAndReadiness covers B26, B30, B42, B44, B48, and
// the canonical 6-item HostDiagnostics.Readiness structure.
func TestUX12EnvHostDiagnosticsAndReadiness(t *testing.T) {
	dist := testHerdrDist()
	healthyCaps := func() *store.HostCapabilities {
		return &store.HostCapabilities{
			OS:             "Linux",
			Machine:        "x86_64",
			Arch:           "amd64",
			Distro:         "ubuntu",
			ProcStat:       store.ProcReadable,
			ProcEnviron:    store.ProcReadable,
			Python3:        store.CapInstalled,
			Python3Version: "3.12.3",
			Python3SQLite3: store.CapInstalled,
			Tmux:           store.CapInstalled,
			TmuxVersion:    "3.4",
			TmuxSessions:   store.TriYes,
			Herdr:          store.CapInstalled,
			HerdrVersion:   "0.9.5",
			SFTP:           store.ProtoAvailable,
			StreamLocal:    store.ProtoAvailable,
			InContainer:    store.TriNo,
			IsWSL:          store.TriNo,
			Agents: map[string]string{
				"claude":   store.CapInstalled,
				"codex":    store.CapMissing,
				"opencode": store.CapMissing,
				"agy":      store.CapMissing,
				"devin":    store.CapMissing,
				"pi":       store.CapMissing,
			},
			CheckedAt: 1700001000,
		}
	}

	t.Run("zero agents installed marks agent_clis unavailable and sets primary issue (B26)", func(t *testing.T) {
		c := healthyCaps()
		c.Agents["claude"] = store.CapMissing
		d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: c, HerdrDist: dist})
		it := findDiagItem(t, d, DiagFeatureAgentCLIs)
		if it.Status != store.DiagUnavailable || it.ReasonCode != "agents_none_installed" {
			t.Fatalf("agent_clis = %+v, want unavailable/agents_none_installed", it)
		}
		if d.PrimaryIssue == nil || d.PrimaryIssue.Code != "agents_none_installed" {
			t.Fatalf("PrimaryIssue = %+v, want agents_none_installed", d.PrimaryIssue)
		}
	})

	t.Run("broken herdr marks workbench unavailable and offers reinstall (B30)", func(t *testing.T) {
		c := healthyCaps()
		c.Herdr = store.CapBroken
		c.HerdrVersion = ""
		d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: c, HerdrDist: dist})
		wb := findDiagItem(t, d, DiagFeatureHerdrWorkbench)
		if wb.Status != store.DiagUnavailable || wb.ReasonCode != "herdr_broken" || wb.SuggestionCode != "herdr_reinstall" {
			t.Fatalf("herdr_workbench = %+v", wb)
		}
		inst := findDiagItem(t, d, DiagFeatureHerdrInstall)
		if inst.Status != store.DiagAvailable || inst.SuggestionCode != "herdr_reinstall" {
			t.Fatalf("herdr_install = %+v", inst)
		}
	})

	t.Run("SFTP and streamlocal disabled are surfaced in diagnostics and readiness (B42, B44)", func(t *testing.T) {
		c := healthyCaps()
		c.SFTP = store.ProtoUnavailable
		c.StreamLocal = store.ProtoUnavailable
		d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: c, HerdrDist: dist})
		sftpItem := findDiagItem(t, d, DiagFeatureSFTP)
		if sftpItem.Status != store.DiagUnavailable || sftpItem.ReasonCode != "sftp_unavailable" {
			t.Fatalf("sftp item = %+v", sftpItem)
		}
		slItem := findDiagItem(t, d, DiagFeatureStreamLocal)
		if slItem.Status != store.DiagUnavailable || slItem.ReasonCode != "streamlocal_unavailable" {
			t.Fatalf("streamlocal item = %+v", slItem)
		}
		if d.PrimaryIssue == nil || d.PrimaryIssue.Code != "sftp_unavailable" {
			t.Fatalf("PrimaryIssue = %+v, want sftp_unavailable", d.PrimaryIssue)
		}
		if len(d.Readiness) != 6 {
			t.Fatalf("expected 6 readiness items, got %d", len(d.Readiness))
		}
		byID := map[string]store.HostReadinessItem{}
		for _, r := range d.Readiness {
			byID[r.ID] = r
		}
		if byID[ReadinessFiles].Status != store.DiagUnavailable || byID[ReadinessFiles].ReasonCode != "sftp_unavailable" {
			t.Fatalf("readiness.files = %+v", byID[ReadinessFiles])
		}
		if byID[ReadinessLiveUpdates].Status != store.DiagUnavailable || byID[ReadinessLiveUpdates].ReasonCode != "streamlocal_unavailable" {
			t.Fatalf("readiness.live_updates = %+v", byID[ReadinessLiveUpdates])
		}
	})

	t.Run("no bundled herdr dist does not recommend one-click herdr install (B48)", func(t *testing.T) {
		c := healthyCaps()
		c.Tmux = store.CapMissing
		c.Herdr = store.CapMissing
		c.HerdrVersion = ""
		d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: c, HerdrDist: nil})
		ac := findDiagItem(t, d, DiagFeatureAgentsConvo)
		if ac.SuggestionCode != "install_tmux_or_manual_herdr_cmd" {
			t.Fatalf("agents_convo suggestion = %q, want install_tmux_or_manual_herdr_cmd", ac.SuggestionCode)
		}
		byID := map[string]store.HostReadinessItem{}
		for _, r := range d.Readiness {
			byID[r.ID] = r
		}
		if byID[ReadinessPersistence].NextAction != "install_tmux" || byID[ReadinessPersistence].Command != "sudo apt install tmux" {
			t.Fatalf("readiness.persistence = %+v", byID[ReadinessPersistence])
		}
	})
}

// TestUX12EnvProbeHostTmuxHerdrIsolated covers B32: a failing tmux query (e.g.
// stale socket returning Connection refused) must not prevent herdr discovery.
func TestUX12EnvProbeHostTmuxHerdrIsolated(t *testing.T) {
	h := newHarness(t)
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "list-sessions") {
			return func(ch ssh.Channel) {
				fmt.Fprint(ch.Stderr(), "error connecting to /tmp/tmux-1000/default (Connection refused)\n")
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
				ch.Close()
			}
		}
		if strings.Contains(cmd, "herdr session list --json") {
			return func(ch ssh.Channel) {
				fmt.Fprint(ch, `{"missing":false,"sessions":[{"name":"main","default":true,"running":true}]}`)
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				ch.Close()
			}
		}
		return nil
	})
	dialed, err := sshx.Dial(context.Background(), h.srv.guard, sshx.Target{
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		User:     "alice",
		Password: "alice-pass",
	})
	if err != nil {
		t.Fatalf("dial ssh: %v", err)
	}
	defer dialed.Client.Close()

	hc := probeHost(context.Background(), dialed.Client, "")
	if !hc.Herdr {
		t.Fatalf("expected herdr=true despite tmux socket error, got %+v", hc)
	}
	if len(hc.HerdrList) != 1 || hc.HerdrList[0].Name != "main" {
		t.Fatalf("expected herdr session 'main', got %+v", hc.HerdrList)
	}
}

// TestUX12EnvCreateHostPersistsRecentTestCaps covers B19 and B23.
func TestUX12EnvCreateHostPersistsRecentTestCaps(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "proc_stat") {
			return nil
		}
		nonce := hostCapsNonce(cmd)
		return func(ch ssh.Channel) {
			fmt.Fprintf(ch, "%s os=Linux\n%s machine=x86_64\n%s distro=ubuntu\n%s proc_stat=readable\n%s proc_environ=readable\n%s python3=installed\n%s python3_ver=Python 3.12.0\n%s python3_sqlite3=installed\n%s in_container=no\n%s is_wsl=no\n%s tmux=installed\n%s tmux_ver=tmux 3.4\n%s tmux_sessions=no\n%s herdr=missing\n%s agent_claude=installed\n%s probe_done=1\n",
				nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce)
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			ch.Close()
		}
	})

	form := checkForm(srv.Addr.Port, map[string]any{"name": "fresh-box"})
	// 1. Test new host (id=0): verifies SSH login + probe_status="ok" and caches server-side.
	r := alice.do("POST", "/api/hosts/test", form)
	mustStatus(t, r, http.StatusOK, "test new host")
	var chk hostCheck
	if err := json.Unmarshal(r.Body, &chk); err != nil {
		t.Fatal(err)
	}
	if !chk.OK || chk.ProbeStatus != "ok" || chk.Capabilities == nil {
		t.Fatalf("unexpected test result: %+v", chk)
	}

	// 2. Create host with the exact tested config: capabilities must be retained (B19).
	r2 := alice.do("POST", "/api/hosts", form)
	mustStatus(t, r2, http.StatusCreated, "create host")
	var created store.Host
	if err := json.Unmarshal(r2.Body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Capabilities == nil || created.Capabilities.Tmux != store.CapInstalled || created.ExperienceLevel != LevelStandard {
		t.Fatalf("created host did not retain capabilities: caps=%+v level=%q", created.Capabilities, created.ExperienceLevel)
	}
}

// TestUX12EnvHostCheckProbeFailureLayered covers B23: SSH login succeeds while
// environment probe fails/returns no output.
func TestUX12EnvHostCheckProbeFailureLayered(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "proc_stat") {
			return nil
		}
		return func(ch ssh.Channel) {
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
			ch.Close()
		}
	})

	r := alice.do("POST", "/api/hosts/test", checkForm(srv.Addr.Port, map[string]any{"name": "probe-fail"}))
	mustStatus(t, r, http.StatusOK, "test host with failing probe")
	var chk hostCheck
	if err := json.Unmarshal(r.Body, &chk); err != nil {
		t.Fatal(err)
	}
	if !chk.OK || !chk.LoginTested {
		t.Fatalf("expected SSH login OK, got %+v", chk)
	}
	if chk.ProbeStatus != "failed" || chk.ProbeReason == "" {
		t.Fatalf("expected layered probe_status=failed with reason, got status=%q reason=%q", chk.ProbeStatus, chk.ProbeReason)
	}
}

// TestUX12EnvHerdrInstallTargetAndVersion covers B21: GET returns saved host
// target, and POST rejects stale expected_version with 409 host_changed.
func TestUX12EnvHerdrInstallTargetAndVersion(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")
	h.srv.SetHerdrDist(testHerdrDist())

	srv := h.sshServer(t.TempDir())
	r := alice.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "host-a"}))
	mustStatus(t, r, http.StatusCreated, "create host-a")
	var hostA store.Host
	_ = json.Unmarshal(r.Body, &hostA)

	rGet := alice.do("GET", fmt.Sprintf("/api/hosts/%d/install-herdr", hostA.ID), nil)
	mustStatus(t, rGet, http.StatusOK, "get install status")
	var st herdrInstallStatus
	_ = json.Unmarshal(rGet.Body, &st)
	wantTarget := fmt.Sprintf("%s@%s:%d", hostA.Username, hostA.Address, hostA.Port)
	if st.Target != wantTarget {
		t.Fatalf("install status target = %q, want %q", st.Target, wantTarget)
	}

	rPost := alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostA.ID), map[string]any{
		"expected_version": hostA.Version + 99,
	})
	mustStatus(t, rPost, http.StatusConflict, "stale expected_version rejected")
}

// TestUX12EnvForwardProhibitedAndPortsUnreadable covers B43.
func TestUX12EnvForwardProhibitedAndPortsUnreadable(t *testing.T) {
	prohibitedErr := &ssh.OpenChannelError{Reason: ssh.Prohibited, Message: "administratively prohibited"}
	tcpMsg := classifyForwardProxyError(prohibitedErr, "Nothing is answering on port 3000 of the host.", false)
	if !strings.Contains(tcpMsg, "AllowTcpForwarding") {
		t.Fatalf("expected AllowTcpForwarding hint, got %q", tcpMsg)
	}
	codeMsg := classifyForwardProxyError(prohibitedErr, "VS Code is not answering", true)
	if !strings.Contains(codeMsg, "AllowStreamLocalForwarding") {
		t.Fatalf("expected AllowStreamLocalForwarding hint, got %q", codeMsg)
	}
	fallback := classifyForwardProxyError(errors.New("connection refused"), "Nothing is answering on port 3000 of the host.", false)
	if fallback != "Nothing is answering on port 3000 of the host." {
		t.Fatalf("unexpected fallback message: %q", fallback)
	}

	// Verify listeningPorts returns an error when both ss and /proc/net/tcp are unreadable.
	h := newHarness(t)
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "ss -ltnH") {
			return func(ch ssh.Channel) {
				fmt.Fprint(ch, "#unreadable\n")
				ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
				ch.Close()
			}
		}
		return nil
	})
	dialed, err := sshx.Dial(context.Background(), h.srv.guard, sshx.Target{
		Address:  "127.0.0.1",
		Port:     srv.Addr.Port,
		User:     "alice",
		Password: "alice-pass",
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer dialed.Client.Close()
	if _, err := listeningPorts(context.Background(), dialed.Client); err == nil {
		t.Fatalf("expected error when listening ports are unreadable, got nil")
	}
}

// TestUX12EnvSQLiteMissingNoRetry covers B41.
func TestUX12EnvSQLiteMissingNoRetry(t *testing.T) {
	rows, _, _, ok := dvRows([]byte("{\"k\":\"nosqlite\"}\n"))
	if ok || rows.errCode != convoNoSQLite {
		t.Fatalf("dvRows(nosqlite) = (ok=%v, errCode=%q), want (false, %q)", ok, rows.errCode, convoNoSQLite)
	}
	if !strings.Contains(dvQueryScript, `"nosqlite"`) || !strings.Contains(ocQueryScript, `"nosqlite"`) {
		t.Fatalf("expected both dvQueryScript and ocQueryScript to handle missing sqlite3 with nosqlite")
	}
}

// TestUX12EnvCorraldPreconditionAndBootstrap covers B51 and D21.
func TestUX12EnvCorraldPreconditionAndBootstrap(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")

	// Set up a dummy corrald dist so the endpoint is active.
	dir := t.TempDir()
	bin := filepath.Join(dir, "corrald-linux-amd64")
	_ = os.WriteFile(bin, []byte("fake"), 0o755)
	h.srv.corrald = gw.NewManager(gw.ManagerConfig{
		Store: h.srv.store,
		Dist: &gw.Dist{
			Version:      "0.5.0",
			Release:      500,
			ManifestHash: "abc123",
		},
		SSH: &webSSHProvider{s: h.srv},
	})

	// Create a new host with NO pinned host key and NO open terminal session.
	srv := h.sshServer(t.TempDir())
	r := alice.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "unpinned-box"}))
	mustStatus(t, r, http.StatusCreated, "create unpinned host")
	var created store.Host
	_ = json.Unmarshal(r.Body, &created)

	rInst := alice.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/install", created.ID), map[string]any{
		"manifest_hash": "abc123",
	})
	mustStatus(t, rInst, http.StatusConflict, "unpinned host without open session rejected synchronously")
	var errResp struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rInst.Body, &errResp)
	if errResp.Error != "corrald_needs_session" {
		t.Fatalf("error code = %q, want corrald_needs_session", errResp.Error)
	}

	// Verify /api/bootstrap includes corrald_admin_disabled (D21).
	rBoot := alice.do("GET", "/api/bootstrap", nil)
	mustStatus(t, rBoot, http.StatusOK, "bootstrap")
	var boot map[string]any
	_ = json.Unmarshal(rBoot.Body, &boot)
	if _, ok := boot["corrald_admin_disabled"]; !ok {
		t.Fatalf("expected corrald_admin_disabled in /api/bootstrap, got keys: %v", boot)
	}
}
