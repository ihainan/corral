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
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	"github.com/ihainan/corral/internal/testutil"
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
				name:    "Linux with installed herdr (unknown version) and corrald is full",
				auth:    store.AuthKey,
				caps:    &store.HostCapabilities{OS: "Linux", ProcStat: store.ProcReadable, Tmux: store.CapMissing, Herdr: store.CapInstalled, HerdrVersion: ""},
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

	t.Run("hostCapsScript herdr execution-based broken vs stderr/notice/unknown version (B30)", func(t *testing.T) {
		shPath, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh not available")
		}
		runWithHerdr := func(t *testing.T, body string, perm os.FileMode) *store.HostCapabilities {
			t.Helper()
			binDir := filepath.Join(t.TempDir(), "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			herdrBin := filepath.Join(binDir, "herdr")
			if err := os.WriteFile(herdrBin, []byte(body), perm); err != nil {
				t.Fatal(err)
			}
			const nonce = "deadbeef0011"
			cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce, "")
			cmd.Env = []string{"HOME=" + t.TempDir(), "SHELL=/bin/sh", "PATH=" + binDir + ":/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
			}
			caps, done := parseHostCapabilitiesWithDone(string(out), nonce, 1700000500)
			if !done {
				t.Fatalf("expected probe_done=1 in output:\n%s", out)
			}
			return caps
		}

		// 1. Failing executable (non-zero exit on both --version and version) -> broken.
		cBroken := runWithHerdr(t, "#!/bin/sh\nexit 127\n", 0o755)
		if cBroken.Herdr != store.CapBroken {
			t.Fatalf("failing herdr: got %q, want %q", cBroken.Herdr, store.CapBroken)
		}

		// 2. Version printed only to stderr with exit 0 -> installed + parsed version.
		cStderr := runWithHerdr(t, "#!/bin/sh\necho 'herdr 0.9.8' >&2\nexit 0\n", 0o755)
		if cStderr.Herdr != store.CapInstalled || cStderr.HerdrVersion != "0.9.8" {
			t.Fatalf("stderr version herdr: got (%q, %q), want (installed, 0.9.8)", cStderr.Herdr, cStderr.HerdrVersion)
		}

		// 3. First line is a notice, second line has version -> installed + parsed version.
		cNotice := runWithHerdr(t, "#!/bin/sh\necho 'Notice: running in compatibility mode'\necho 'herdr v0.10.1'\nexit 0\n", 0o755)
		if cNotice.Herdr != store.CapInstalled || cNotice.HerdrVersion != "0.10.1" {
			t.Fatalf("notice-first herdr: got (%q, %q), want (installed, 0.10.1)", cNotice.Herdr, cNotice.HerdrVersion)
		}

		// 4. Exits 0 with only non-version notice text -> installed with empty version (NOT broken).
		cNoVer := runWithHerdr(t, "#!/bin/sh\necho 'herdr dev build'\nexit 0\n", 0o755)
		if cNoVer.Herdr != store.CapInstalled || cNoVer.HerdrVersion != "" {
			t.Fatalf("non-version output herdr: got (%q, %q), want (installed, \"\")", cNoVer.Herdr, cNoVer.HerdrVersion)
		}
	})

	t.Run("PATH resolution unified across detection, discovery, verify, and launch (B33)", func(t *testing.T) {
		if strings.ContainsAny(sshx.LoginShellPathSh, "'\\") {
			t.Fatalf("LoginShellPathSh must not contain single quotes or backslashes")
		}
		if !strings.Contains(hostCapsScript, "python3 -B -I") {
			t.Fatalf("hostCapsScript must invoke python3 with -B to avoid writing __pycache__")
		}
		for name, cmd := range map[string]string{
			"hostCapsCommand":                 hostCapsCommand("deadbeef"),
			"picker.tmuxListCommandForSocket": tmuxListCommandForSocket(""),
			"picker.tmuxResolveSessionByID":   tmuxResolveSessionByIDCommandWithSocket("$0", ""),
			"picker.tmuxResolveSessionID":     tmuxResolveSessionIDCommandWithSocket("main", ""),
			"herdr.DiscoverCommand":           herdr.DiscoverCommand,
			"term.TmuxNewCommand":             term.TmuxNewCommand("demo"),
			"term.HerdrCommand":               term.HerdrCommand("demo"),
			"term.HerdrAttachCommand":         term.HerdrAttachCommand("demo"),
		} {
			if !strings.Contains(cmd, "__CORRAL_PATH_BEGIN_7f3c9a__") || !strings.Contains(cmd, "__CORRAL_PATH_END_7f3c9a__") {
				t.Errorf("%s missing unified marker-wrapped login-shell PATH: %s", name, cmd)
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
		// SFTP disabled must NOT mark convo_read unavailable (OpenCode/Devin read via remote python3).
		if byID[ReadinessConvoRead].Status != store.DiagAvailable || byID[ReadinessConvoRead].ReasonCode != "convo_ready" {
			t.Fatalf("readiness.convo_read = %+v, want available/convo_ready even when SFTP is unavailable", byID[ReadinessConvoRead])
		}
		if byID[ReadinessLiveUpdates].Status != store.DiagUnavailable || byID[ReadinessLiveUpdates].ReasonCode != "streamlocal_unavailable" {
			t.Fatalf("readiness.live_updates = %+v", byID[ReadinessLiveUpdates])
		}
	})

	t.Run("installed herdr without version stays ready (not broken)", func(t *testing.T) {
		c := healthyCaps()
		c.Herdr = store.CapInstalled
		c.HerdrVersion = ""
		d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: c, HerdrDist: dist})
		wb := findDiagItem(t, d, DiagFeatureHerdrWorkbench)
		if wb.Status != store.DiagAvailable || wb.ReasonCode != "herdr_ready_no_ver" {
			t.Fatalf("herdr_workbench = %+v, want available/herdr_ready_no_ver", wb)
		}
		inst := findDiagItem(t, d, DiagFeatureHerdrInstall)
		if inst.Status != store.DiagNotNeeded || inst.ReasonCode != "herdr_already_installed_no_ver" {
			t.Fatalf("herdr_install = %+v, want not_needed/herdr_already_installed_no_ver", inst)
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
	if st.Version != hostA.Version {
		t.Fatalf("install status version = %d, want %d", st.Version, hostA.Version)
	}

	rPost := alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostA.ID), map[string]any{
		"expected_version": hostA.Version + 99,
	})
	mustStatus(t, rPost, http.StatusConflict, "stale expected_version rejected")

	// Omitting expected_version remains allowed for backwards compatibility with older pages.
	rLegacy := alice.do("POST", fmt.Sprintf("/api/hosts/%d/install-herdr", hostA.ID), map[string]any{})
	mustStatus(t, rLegacy, http.StatusAccepted, "omitted expected_version still allowed")
}

// TestUX12EnvForwardProhibitedAndPortsUnreadable covers B43.
func TestUX12EnvForwardProhibitedAndPortsUnreadable(t *testing.T) {
	prohibitedErr := &ssh.OpenChannelError{Reason: ssh.Prohibited, Message: "administratively prohibited"}
	tcpMsg := classifyForwardProxyError(prohibitedErr, "Nothing is answering on port 3000 of the host.", false)
	if !strings.Contains(tcpMsg, "AllowTcpForwarding") || !strings.Contains(tcpMsg, "PermitOpen") {
		t.Fatalf("expected AllowTcpForwarding and PermitOpen hints, got %q", tcpMsg)
	}
	if strings.Contains(tcpMsg, "is disabled on this host") {
		t.Fatalf("must not assert TCP forwarding is globally disabled: %q", tcpMsg)
	}
	codeMsg := classifyForwardProxyError(prohibitedErr, "VS Code is not answering", true)
	if !strings.Contains(codeMsg, "AllowStreamLocalForwarding") {
		t.Fatalf("expected AllowStreamLocalForwarding hint, got %q", codeMsg)
	}
	fallback := classifyForwardProxyError(errors.New("connection refused"), "Nothing is answering on port 3000 of the host.", false)
	if fallback != "Nothing is answering on port 3000 of the host." {
		t.Fatalf("unexpected fallback message: %q", fallback)
	}

	// Verify listeningPorts returns an error when both ss and /proc/net/tcp are unreadable,
	// even if a login banner precedes the #unreadable marker line.
	h := newHarness(t)
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if strings.Contains(cmd, "ss -ltnH") {
			return func(ch ssh.Channel) {
				fmt.Fprint(ch, "Welcome to restricted host!\n#unreadable\n")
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
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store: h.srv.store,
		Dist: &gw.Dist{
			Version:      "0.5.0",
			Release:      500,
			ManifestHash: "abc123",
		},
		SSH: &webSSHProvider{s: h.srv},
	}))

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

	// Online corrald update (replace=false) must NOT be blocked by checkCorraldSSHPrecondition,
	// even when the host uses ask-password auth with no open terminal session; replace=true
	// still requires the SSH precondition.
	ctx := context.Background()
	askHostPtr, err := h.store.CreateHost(ctx, &store.Host{
		OwnerID: h.userID(alice), Name: "online-ask-box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: store.AuthAsk, Persistence: store.PersistTmux,
	})
	if err != nil {
		t.Fatalf("seed legacy ask host: %v", err)
	}
	askHost := *askHostPtr
	baseM := proto.DefaultManifest()
	baseJSON, _ := proto.MarshalManifest(baseM)
	baseHash, _ := proto.ManifestSHA256(baseM)
	targetM := proto.DefaultManifest()
	targetM.Writes = append(targetM.Writes, "ux12-write")
	targetHash, _ := proto.ManifestSHA256(targetM)
	_ = h.store.RecordSSHVerified(ctx, askHost.ID, "fp-online", "alice")
	_ = h.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: askHost.ID, State: gw.StateRunning, BoundFingerprint: "fp-online", BoundUsername: "alice",
		ManifestJSON: string(baseJSON), Version: "0.4.0", Release: 400,
	})
	h.srv.setCorraldManager(gw.NewManager(gw.ManagerConfig{
		Store: h.srv.store,
		Dist:  &gw.Dist{Version: "0.5.0", Release: 500, Manifest: targetM, ManifestHash: targetHash},
		SSH:   &stubWebSSH{bindings: map[int64][2]string{askHost.ID: {"alice", "fp-online"}}},
	}))
	t.Cleanup(func() { h.srv.CorraldManager().Close() })

	// replace=false on an online corrald reaches StartUpdateWithBase (202 Accepted), not 409 corrald_needs_session.
	rUpd := alice.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", askHost.ID), map[string]any{
		"manifest_hash":      targetHash,
		"base_manifest_hash": baseHash,
		"replace":            false,
	})
	mustStatus(t, rUpd, http.StatusAccepted, "online corrald update bypasses SSH precondition")
	_ = h.srv.CorraldManager().WaitOpsIdle(ctx)

	// replace=true still triggers checkCorraldSSHPrecondition (409 corrald_needs_session).
	rRep := alice.do("POST", fmt.Sprintf("/api/hosts/%d/corrald/update", askHost.ID), map[string]any{
		"manifest_hash": targetHash,
		"replace":       true,
	})
	mustStatus(t, rRep, http.StatusConflict, "replace=true still enforces SSH precondition")
	if rRep.code() != "corrald_needs_session" {
		t.Fatalf("replace=true error = %q, want corrald_needs_session", rRep.code())
	}
}

// TestUX12EnvLoginPathMarkersAndPythonB verifies marker-wrapped login PATH
// extraction ignores banners and exit hooks, falls back to CommonUserPath when
// markers are absent, and capability probing passes -B to python3.
func TestUX12EnvLoginPathMarkersAndPythonB(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	t.Run("ignores banner and exit hook PATH= lines", func(t *testing.T) {
		tmp := t.TempDir()
		fakeBash := filepath.Join(tmp, "bash")
		// Simulate login shell printing banner with PATH= before running -lc command
		// and exit hook with PATH= after running it.
		script := `#!/bin/sh
printf 'Welcome without newline'
echo
echo 'PATH=/evil/banner/bin'
if [ "$1" = "-lc" ]; then
  PATH="/opt/login/custom bin:/usr/bin" sh -c "$2"
fi
echo 'PATH=/evil/logout/bin'
`
		if err := os.WriteFile(fakeBash, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(shPath, "-c", sshx.LoginShellPathSh+`printf '%s' "$PATH"`)
		cmd.Env = []string{"HOME=" + tmp, "SHELL=" + fakeBash, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("LoginShellPathSh failed: %v\n%s", err, out)
		}
		got := string(out)
		wantSub := ":/opt/login/custom bin:/usr/bin:"
		if !strings.Contains(got, wantSub) {
			t.Fatalf("resolved PATH = %q, want substring %q", got, wantSub)
		}
		if strings.Contains(got, "/evil/banner/bin") || strings.Contains(got, "/evil/logout/bin") {
			t.Fatalf("resolved PATH polluted by banner/logout: %q", got)
		}
	})

	t.Run("falls back to CommonUserPath when markers are missing", func(t *testing.T) {
		tmp := t.TempDir()
		fakeSh := filepath.Join(tmp, "bash")
		if err := os.WriteFile(fakeSh, []byte("#!/bin/sh\necho 'banner only, no markers'\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(shPath, "-c", sshx.LoginShellPathSh+`printf '%s' "$PATH"`)
		cmd.Env = []string{"HOME=" + tmp, "SHELL=" + fakeSh, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fallback failed: %v\n%s", err, out)
		}
		wantPrefix := filepath.Join(tmp, ".local/bin") + ":"
		if !strings.HasPrefix(string(out), wantPrefix) {
			t.Fatalf("fallback PATH = %q, want prefix %q", string(out), wantPrefix)
		}
	})
}

// TestUX12EnvLoginOnlyTmuxListAndAttach verifies that when tmux exists only in
// the login shell's PATH (and when login PATH overrides a copy in ~/.local/bin),
// capability probing, picker listing, pre-attach session ID verification, and
// tmux attach all resolve the exact same binary and attach without 409.
func TestUX12EnvLoginOnlyTmuxListAndAttach(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	h := newHarness(t)
	admin := h.admin()
	home := t.TempDir()
	srv := h.sshServer(home)

	sysDir := filepath.Join(t.TempDir(), "sys")
	loginBin := filepath.Join(t.TempDir(), "login-bin")
	localBin := filepath.Join(home, ".local/bin")
	for _, d := range []string{sysDir, loginBin, localBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Minimal sys dir with sh/printf/uname/etc. but NO tmux.
	if err := os.Symlink(shPath, filepath.Join(sysDir, "sh")); err != nil {
		t.Fatal(err)
	}
	for _, util := range []string{"printf", "uname", "date", "head"} {
		if p, err := exec.LookPath(util); err == nil {
			_ = os.Symlink(p, filepath.Join(sysDir, util))
		}
	}

	// Fake tmux in loginBin only (version 3.4, owns session $7 named "work").
	fakeTmux := `#!/bin/sh
[ "$1" = "-u" ] && shift
if [ "$1" = "-L" ] || [ "$1" = "-S" ]; then shift 2; fi
case "$1" in
  -V) echo "tmux 3.4"; exit 0 ;;
  list-sessions|ls)
    us=$(printf '\037')
    printf '$7%s1%s0%s4321%s/tmp/tmux-1000/default%swork\n' "$us" "$us" "$us" "$us" "$us"
    exit 0 ;;
  display-message)
    case "$*" in
      *'#{session_id}'*) echo '$7' ;;
      *'#{pid}'*) echo '4321 /tmp/tmux-1000/default' ;;
      *'#{session_name}'*) echo 'work' ;;
    esac
    exit 0 ;;
  has-session) exit 0 ;;
  set-option|show-options) exit 0 ;;
  attach-session)
    echo "attached-login-tmux"
    read _wait
    exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(loginBin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	// Put a stale/broken tmux in sysDir (default PATH) so loginBin must override
	// default PATH consistently across capability probe, picker list, pre-attach
	// verify, and tmux attach (while ~/.local/bin has no tmux).
	staleTmux := "#!/bin/sh\necho 'tmux 2.6'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(sysDir, "tmux"), []byte(staleTmux), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake login shell ("bash") that puts loginBin first in PATH.
	fakeBash := filepath.Join(sysDir, "bash")
	bashScript := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"-lc\" ]; then\n  PATH=%q exec %q -c \"$2\"\nfi\nread _x\n", loginBin+":"+sysDir, shPath)
	if err := os.WriteFile(fakeBash, []byte(bashScript), 0o755); err != nil {
		t.Fatal(err)
	}

	realExec := testutil.ShellExec(home, func(cmd string) bool {
		return strings.HasPrefix(cmd, "sh -c ")
	}, "PATH="+sysDir, "SHELL="+fakeBash)
	srv.HandleExec(realExec)

	// 1. Verify capability probe sees loginBin tmux (3.4), not ~/.local/bin tmux (2.6).
	dialed, err := sshx.Dial(context.Background(), h.srv.guard, sshx.Target{
		Address: "127.0.0.1", Port: srv.Addr.Port, User: "alice", Password: "alice-pass",
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	pr := probeHostCapabilitiesWithStatus(context.Background(), dialed.Client, 1700002000)
	dialed.Client.Close()
	if pr.Caps.Tmux != store.CapInstalled || pr.Caps.TmuxVersion != "3.4" {
		t.Fatalf("capability probe got tmux=(%q, %q), want (installed, 3.4)", pr.Caps.Tmux, pr.Caps.TmuxVersion)
	}

	// 2. Create host, open picker (lists $7 "work"), then attach with session_id="$7".
	rHost := admin.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "login-tmux-box"}))
	mustStatus(t, rHost, http.StatusCreated, "create host")
	hostID := int64(rHost.json()["id"].(float64))

	rPick := admin.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "open": nil})
	mustStatus(t, rPick, http.StatusOK, "open picker")
	choose := rPick.json()["choose"].(map[string]any)
	sessions := choose["tmux_sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatalf("expected 1 listed tmux session, got %+v", sessions)
	}
	s0 := sessions[0].(map[string]any)
	if s0["id"] != "$7" || s0["name"] != "work" {
		t.Fatalf("unexpected listed session: %+v", s0)
	}

	rAttach := admin.do("POST", "/api/sessions", map[string]any{
		"host_id": hostID,
		"pending": rPick.json()["pending"].(string),
		"open":    map[string]any{"kind": "tmux", "name": "work", "session_id": "$7"},
	})
	mustStatus(t, rAttach, http.StatusCreated, "attach login-PATH tmux session must not return 409 session_list_changed")
	sid := rAttach.json()["id"].(string)
	defer admin.do("DELETE", "/api/sessions/"+sid, nil)
	if rAttach.json()["persistence"] != store.PersistTmux {
		t.Fatalf("expected persistence=tmux, got %v", rAttach.json()["persistence"])
	}
}

// TestUX12EnvAutoNewFallbacks verifies every fallback step of openAutoNew:
// second listing failure (herdr -> tmux, tmux -> shell), herdr startup failure
// in PTY (-> tmux), and tmux startup failure in PTY (-> plain shell).
func TestUX12EnvAutoNewFallbacks(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	t.Run("second herdr.Discover failure falls back to tmux without 502", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv := h.sshServer(t.TempDir())
		var discoverCalls atomic.Int32
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if cmd == herdr.DiscoverCommand {
				n := discoverCalls.Add(1)
				return func(ch ssh.Channel) {
					if n == 1 {
						fmt.Fprint(ch, `{"missing":false,"sessions":[]}`)
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					} else {
						fmt.Fprint(ch.Stderr(), "transient herdr error\n")
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
					}
					ch.Close()
				}
			}
			if strings.Contains(cmd, "list-sessions") {
				return func(ch ssh.Channel) {
					fmt.Fprint(ch, "tmux\n")
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					ch.Close()
				}
			}
			if strings.Contains(cmd, "new-session") {
				return func(ch ssh.Channel) {
					fmt.Fprint(ch, "tmux-started\r\n")
					buf := make([]byte, 16)
					_, _ = ch.Read(buf)
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					ch.Close()
				}
			}
			return nil
		})
		rHost := admin.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "auto-fb-tmux"}))
		mustStatus(t, rHost, http.StatusCreated, "create host")
		hostID := int64(rHost.json()["id"].(float64))

		rOpen := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "auto_new"},
		})
		mustStatus(t, rOpen, http.StatusCreated, "auto_new second discover fail falls back to tmux")
		sid := rOpen.json()["id"].(string)
		defer admin.do("DELETE", "/api/sessions/"+sid, nil)
		if rOpen.json()["persistence"] != store.PersistTmux {
			t.Fatalf("persistence = %v, want tmux", rOpen.json()["persistence"])
		}
	})

	t.Run("second tmux listing failure falls back to plain shell without 502", func(t *testing.T) {
		h := newHarness(t)
		admin := h.admin()
		srv := h.sshServer(t.TempDir())
		var tmuxListCalls atomic.Int32
		srv.HandleExec(func(cmd string) func(ssh.Channel) {
			if cmd == herdr.DiscoverCommand {
				return func(ch ssh.Channel) {
					fmt.Fprint(ch, `{"missing":true}`)
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					ch.Close()
				}
			}
			if strings.Contains(cmd, "list-sessions") {
				n := tmuxListCalls.Add(1)
				return func(ch ssh.Channel) {
					if n == 1 {
						fmt.Fprint(ch, "tmux\n")
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					} else {
						fmt.Fprint(ch.Stderr(), "tmux error\n")
						ch.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
					}
					ch.Close()
				}
			}
			return nil
		})
		rHost := admin.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "auto-fb-shell"}))
		mustStatus(t, rHost, http.StatusCreated, "create host")
		hostID := int64(rHost.json()["id"].(float64))

		rOpen := admin.do("POST", "/api/sessions", map[string]any{
			"host_id": hostID,
			"open":    map[string]any{"kind": "auto_new"},
		})
		mustStatus(t, rOpen, http.StatusCreated, "auto_new second tmux list fail falls back to shell")
		sid := rOpen.json()["id"].(string)
		defer admin.do("DELETE", "/api/sessions/"+sid, nil)
		if rOpen.json()["persistence"] != store.PersistNone {
			t.Fatalf("persistence = %v, want none", rOpen.json()["persistence"])
		}
	})

	t.Run("PTY herdr start failure falls back to tmux; tmux start failure falls back to shell", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			herdrFail   bool
			tmuxFail    bool
			wantPersist string
		}{
			{name: "herdr fails -> tmux succeeds", herdrFail: true, tmuxFail: false, wantPersist: store.PersistTmux},
			{name: "herdr fails and tmux fails -> plain shell", herdrFail: true, tmuxFail: true, wantPersist: store.PersistNone},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				admin := h.admin()
				home := t.TempDir()
				srv := h.sshServer(home)
				binDir := filepath.Join(t.TempDir(), "bin")
				if err := os.MkdirAll(binDir, 0o755); err != nil {
					t.Fatal(err)
				}
				_ = os.Symlink(shPath, filepath.Join(binDir, "sh"))
				for _, util := range []string{"printf", "date"} {
					if p, err := exec.LookPath(util); err == nil {
						_ = os.Symlink(p, filepath.Join(binDir, util))
					}
				}
				fakeShell := filepath.Join(binDir, "fake-shell")
				_ = os.WriteFile(fakeShell, []byte("#!/bin/sh\necho plain-ready\nread _x\n"), 0o755)
				// Fake herdr: session list succeeds, starting a session fails with exit 1.
				herdrBody := "#!/bin/sh\nif [ \"$1\" = \"session\" ]; then echo '{\"missing\":false,\"sessions\":[]}'; exit 0; fi\nexit 1\n"
				_ = os.WriteFile(filepath.Join(binDir, "herdr"), []byte(herdrBody), 0o755)
				tmuxNewAction := "echo tmux-ready; read _x; exit 0"
				if tc.tmuxFail {
					tmuxNewAction = "exit 1"
				}
				tmuxBody := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = \"-u\" ] && shift\ncase \"$1\" in\nlist-sessions) exit 0 ;;\nnew-session) %s ;;\nesac\nexit 0\n", tmuxNewAction)
				_ = os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxBody), 0o755)

				srv.HandleExec(testutil.ShellExec(home, func(cmd string) bool {
					return strings.HasPrefix(cmd, "sh -c ")
				}, "PATH="+binDir, "SHELL="+fakeShell))

				rHost := admin.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "auto-pty-fb"}))
				mustStatus(t, rHost, http.StatusCreated, "create host")
				hostID := int64(rHost.json()["id"].(float64))

				rOpen := admin.do("POST", "/api/sessions", map[string]any{
					"host_id": hostID,
					"open":    map[string]any{"kind": "auto_new"},
				})
				mustStatus(t, rOpen, http.StatusCreated, "auto_new PTY fallback")
				sid := rOpen.json()["id"].(string)
				defer admin.do("DELETE", "/api/sessions/"+sid, nil)

				uid := h.userID(admin)
				sess, err := h.terms.Get(uid, sid)
				if err != nil {
					t.Fatalf("get session: %v", err)
				}
				eventually(t, "session did not fall back to "+tc.wantPersist, func() bool {
					return sess.CurrentPersistence() == tc.wantPersist && sess.State() == term.StateRunning
				})
			})
		}
	})
}

// TestUX12EnvSFTPProbeTimeoutNonBlocking verifies that an unresponsive SSH
// server hanging on the SFTP subsystem request is abandoned after the bounded
// timeout (recording sftp=unknown rather than unavailable) while keeping the
// overall probe status "ok".
func TestUX12EnvSFTPProbeTimeoutNonBlocking(t *testing.T) {
	prevTimeout := sftpProbeTimeout
	sftpProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { sftpProbeTimeout = prevTimeout })

	h := newHarness(t)
	srv := h.sshServer(t.TempDir())
	sftpBlocked := make(chan struct{})
	t.Cleanup(func() { close(sftpBlocked) })

	srv.HandleChannel(func(nc ssh.NewChannel) bool {
		if nc.ChannelType() != "session" {
			return false
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return true
		}
		go func() {
			for req := range reqs {
				switch req.Type {
				case "exec":
					var p struct{ Command string }
					_ = ssh.Unmarshal(req.Payload, &p)
					_ = req.Reply(true, nil)
					if strings.Contains(p.Command, "proc_stat") {
						nonce := hostCapsNonce(p.Command)
						fmt.Fprintf(ch, "%s os=Linux\n%s machine=x86_64\n%s proc_stat=readable\n%s proc_environ=readable\n%s python3=installed\n%s python3_sqlite3=installed\n%s tmux=installed\n%s tmux_ver=tmux 3.4\n%s herdr=missing\n%s probe_done=1\n",
							nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce)
					}
					_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
					_ = ch.Close()
					return
				case "subsystem":
					// Deliberately never reply to the subsystem request and never close the channel
					// until test cleanup, simulating an unresponsive SSH server.
					<-sftpBlocked
					_ = ch.Close()
					return
				default:
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}
		}()
		return true
	})

	dialed, err := sshx.Dial(context.Background(), h.srv.guard, sshx.Target{
		Address: "127.0.0.1", Port: srv.Addr.Port, User: "alice", Password: "alice-pass",
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer dialed.Client.Close()

	start := time.Now()
	pr := probeHostCapabilitiesWithStatus(context.Background(), dialed.Client, 1700003000)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("probeHostCapabilitiesWithStatus blocked for %v despite 150ms SFTP timeout", elapsed)
	}
	if pr.Status != "ok" {
		t.Fatalf("probe status = %q (reason %q), want ok when only SFTP timed out", pr.Status, pr.Reason)
	}
	if pr.Caps.SFTP != store.ProtoUnknown {
		t.Fatalf("caps.SFTP = %q, want %q (not unavailable)", pr.Caps.SFTP, store.ProtoUnknown)
	}
	d := EvaluateHostDiagnostics(HostDiagInput{Auth: store.AuthKey, Caps: pr.Caps})
	sftpItem := findDiagItem(t, d, DiagFeatureSFTP)
	if sftpItem.Status != store.DiagUnknown || sftpItem.ReasonCode != "sftp_unknown" {
		t.Fatalf("sftp diag item = %+v, want unknown/sftp_unknown", sftpItem)
	}
}

// TestUX12EnvRecentTestCapsCacheSignatureAndExpiry verifies that
// recentTestCapsCache binds to auth mode, credential ID / hashed password
// (without storing plaintext), and jump host address/port/fingerprint, and
// checks expiry after acquiring its lock.
func TestUX12EnvRecentTestCapsCacheSignatureAndExpiry(t *testing.T) {
	caps := &store.HostCapabilities{OS: "Linux", Tmux: store.CapInstalled, CheckedAt: 1700004000}
	key1, key2 := int64(11), int64(22)
	jumpID := int64(99)

	t.Run("different key credential ID does not reuse cache", func(t *testing.T) {
		var cache recentTestCapsCache
		h := &store.Host{Address: "10.0.0.1", Port: 22, Username: "alice", Auth: store.AuthKey, CredentialID: &key1}
		cache.put(recentTestCapsBinding{ownerID: 1, host: h, credentialID: &key1}, caps)
		if got := cache.take(recentTestCapsBinding{ownerID: 1, host: h, credentialID: &key2}); got != nil {
			t.Fatalf("different key ID reused cached caps: %+v", got)
		}
		if got := cache.take(recentTestCapsBinding{ownerID: 1, host: h, credentialID: &key1}); got == nil {
			t.Fatalf("matching key ID missed cache")
		}
	})

	t.Run("different password does not reuse cache and plaintext is not stored", func(t *testing.T) {
		var cache recentTestCapsCache
		h := &store.Host{Address: "10.0.0.1", Port: 22, Username: "alice", Auth: store.AuthPassword}
		cache.put(recentTestCapsBinding{ownerID: 1, host: h, password: "secret-password-A"}, caps)
		for k := range cache.entries {
			if strings.Contains(fmt.Sprintf("%#v", k), "secret-password-A") {
				t.Fatalf("cache key must never contain plaintext password")
			}
		}
		if got := cache.take(recentTestCapsBinding{ownerID: 1, host: h, password: "secret-password-B"}); got != nil {
			t.Fatalf("different password reused cached caps: %+v", got)
		}
		if got := cache.take(recentTestCapsBinding{ownerID: 1, host: h, password: "secret-password-A"}); got == nil {
			t.Fatalf("matching password missed cache")
		}
	})

	t.Run("modified jump host address, port, or fingerprint invalidates cache", func(t *testing.T) {
		var cache recentTestCapsCache
		h := &store.Host{Address: "10.0.0.2", Port: 22, Username: "alice", Auth: store.AuthKey, CredentialID: &key1, JumpHostID: &jumpID}
		base := recentTestCapsBinding{
			ownerID: 1, host: h, credentialID: &key1,
			jumpAddress: "jump-a.internal", jumpPort: 22, jumpFingerprint: "SHA256:aaa",
		}
		cache.put(base, caps)
		for _, mutated := range []recentTestCapsBinding{
			{ownerID: 1, host: h, credentialID: &key1, jumpAddress: "jump-b.internal", jumpPort: 22, jumpFingerprint: "SHA256:aaa"},
			{ownerID: 1, host: h, credentialID: &key1, jumpAddress: "jump-a.internal", jumpPort: 2222, jumpFingerprint: "SHA256:aaa"},
			{ownerID: 1, host: h, credentialID: &key1, jumpAddress: "jump-a.internal", jumpPort: 22, jumpFingerprint: "SHA256:bbb"},
		} {
			if got := cache.take(mutated); got != nil {
				t.Fatalf("mutated jump binding reused cached caps: %+v", got)
			}
		}
		if got := cache.take(base); got == nil {
			t.Fatalf("matching jump binding missed cache")
		}
	})

	t.Run("expired entry is rejected under lock", func(t *testing.T) {
		var cache recentTestCapsCache
		h := &store.Host{Address: "10.0.0.3", Port: 22, Username: "alice", Auth: store.AuthKey, CredentialID: &key1}
		bind := recentTestCapsBinding{ownerID: 1, host: h, credentialID: &key1}
		cache.put(bind, caps)
		key := makeRecentTestCapsKey(bind)
		cache.mu.Lock()
		e := cache.entries[key]
		e.expiresAt = time.Now().Add(30 * time.Millisecond)
		cache.entries[key] = e
		// Hold lock across expiry; take() must check time.Now() AFTER acquiring lock.
		done := make(chan *store.HostCapabilities, 1)
		go func() {
			done <- cache.take(bind)
		}()
		time.Sleep(60 * time.Millisecond)
		cache.mu.Unlock()
		if got := <-done; got != nil {
			t.Fatalf("take() returned expired entry captured before lock wait: %+v", got)
		}
	})
}
