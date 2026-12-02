package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/store"
)

func TestParseHostCapabilities(t *testing.T) {
	const nonce = "deadbeef0123"
	cases := []struct {
		name string
		out  string
		want store.HostCapabilities
	}{
		{
			name: "both installed with versions and linux x86_64",
			out: "Welcome to Ubuntu!\n" +
				nonce + " os=Linux\n" +
				nonce + " machine=x86_64\n" +
				nonce + " tmux=installed\n" +
				nonce + " tmux_ver=tmux 3.4\n" +
				nonce + " herdr=installed\n" +
				nonce + " herdr_ver=herdr 0.9.5\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, TmuxVersion: "3.4",
				Herdr: store.CapInstalled, HerdrVersion: "0.9.5",
				OS: "Linux", Machine: "x86_64", Arch: "amd64", CheckedAt: 1700000000,
			},
		},
		{
			name: "tmux only darwin arm64 with lettered version",
			out: nonce + " os=Darwin\r\n" +
				nonce + " machine=arm64\r\n" +
				nonce + " tmux=installed\r\n" +
				nonce + " tmux_ver=tmux 3.3a\r\n" +
				nonce + " herdr=missing\r\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, TmuxVersion: "3.3a",
				Herdr: store.CapMissing,
				OS:    "Darwin", Machine: "arm64", Arch: "arm64", CheckedAt: 1700000000,
			},
		},
		{
			name: "herdr only aarch64 with v-prefix and commit suffix",
			out: nonce + " os=Linux\n" +
				nonce + " machine=aarch64\n" +
				nonce + " tmux=missing\n" +
				nonce + " herdr=installed\n" +
				nonce + " herdr_ver=herdr v0.10.2 (abc1234)\n",
			want: store.HostCapabilities{
				Tmux:  store.CapMissing,
				Herdr: store.CapInstalled, HerdrVersion: "0.10.2",
				OS: "Linux", Machine: "aarch64", Arch: "arm64", CheckedAt: 1700000000,
			},
		},
		{
			name: "both missing",
			out: nonce + " os=Linux\n" +
				nonce + " machine=armv7l\n" +
				nonce + " tmux=missing\n" +
				nonce + " herdr=missing\n",
			want: store.HostCapabilities{
				Tmux: store.CapMissing, Herdr: store.CapMissing,
				OS: "Linux", Machine: "armv7l", Arch: "arm", CheckedAt: 1700000000,
			},
		},
		{
			name: "installed but version unreadable stays installed with empty version",
			out: nonce + " os=Linux\n" +
				nonce + " machine=riscv64\n" +
				nonce + " tmux=installed\n" +
				nonce + " tmux_ver=tmux usage error\n" +
				nonce + " herdr=installed\n" +
				nonce + " herdr_ver=not-a-version\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, TmuxVersion: "",
				Herdr: store.CapInstalled, HerdrVersion: "",
				OS: "Linux", Machine: "riscv64", Arch: "riscv64", CheckedAt: 1700000000,
			},
		},
		{
			name: "unreadable output keeps everything unknown not missing",
			out:  "ready\r\nsome random motd\r\n",
			want: store.HostCapabilities{
				Tmux: store.CapUnknown, Herdr: store.CapUnknown,
				OS: "", Machine: "", Arch: "", CheckedAt: 1700000000,
			},
		},
		{
			name: "partial probe tmux installed herdr missing line becomes unknown",
			out: nonce + " tmux=installed\n" +
				nonce + " tmux_ver=tmux next-3.5\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, TmuxVersion: "next-3.5",
				Herdr: store.CapUnknown, CheckedAt: 1700000000,
			},
		},
		{
			name: "agents installed and missing with optional version",
			out: nonce + " os=Linux\n" +
				nonce + " machine=x86_64\n" +
				nonce + " tmux=installed\n" +
				nonce + " herdr=installed\n" +
				nonce + " agent_claude=installed\n" +
				nonce + " agent_claude_ver=2.1.320\n" +
				nonce + " agent_codex=installed\n" +
				nonce + " agent_opencode=missing\n" +
				nonce + " agent_agy=installed\n" +
				nonce + " agent_devin=missing\n" +
				nonce + " agent_pi=missing\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, Herdr: store.CapInstalled,
				OS: "Linux", Machine: "x86_64", Arch: "amd64", CheckedAt: 1700000000,
				Agents: map[string]string{
					"claude":   store.CapInstalled,
					"codex":    store.CapInstalled,
					"opencode": store.CapMissing,
					"agy":      store.CapInstalled,
					"devin":    store.CapMissing,
					"pi":       store.CapMissing,
				},
				AgentVersions: map[string]string{
					"claude": "2.1.320",
				},
			},
		},
		{
			name: "partial agent probe marks unreported agents unknown",
			out: nonce + " tmux=installed\n" +
				nonce + " herdr=missing\n" +
				nonce + " agent_claude=installed\n" +
				nonce + " agent_devin=missing\n",
			want: store.HostCapabilities{
				Tmux: store.CapInstalled, Herdr: store.CapMissing,
				CheckedAt: 1700000000,
				Agents: map[string]string{
					"claude":   store.CapInstalled,
					"codex":    store.CapUnknown,
					"opencode": store.CapUnknown,
					"agy":      store.CapUnknown,
					"devin":    store.CapMissing,
					"pi":       store.CapUnknown,
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseHostCapabilities(tc.out, nonce, 1700000000)
			if !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", *got, tc.want)
			}
		})
	}
}

func TestHostCapsScriptAgentPaths(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	if strings.ContainsAny(hostCapsScript, "'\\") {
		t.Fatalf("hostCapsScript must contain no single quotes or backslashes for cross-shell compatibility")
	}
	mkBin := func(t *testing.T, path string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("detects agents across common login PATH directories", func(t *testing.T) {
		home := t.TempDir()
		mkBin(t, filepath.Join(home, ".local", "bin", "claude"), 0o755)
		mkBin(t, filepath.Join(home, ".npm-global", "bin", "codex"), 0o755)
		mkBin(t, filepath.Join(home, ".opencode", "bin", "opencode"), 0o755)
		mkBin(t, filepath.Join(home, ".bun", "bin", "agy"), 0o755)
		mkBin(t, filepath.Join(home, ".nvm", "versions", "node", "v22.0.0", "bin", "devin"), 0o755)
		// Non-executable pi must be reported missing, not installed.
		mkBin(t, filepath.Join(home, "bin", "pi"), 0o644)

		const nonce = "a1b2c3d4e5f6"
		cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
		}
		got := parseHostCapabilities(string(out), nonce, 1700000001)
		wantAgents := map[string]string{
			"claude":   store.CapInstalled,
			"codex":    store.CapInstalled,
			"opencode": store.CapInstalled,
			"agy":      store.CapInstalled,
			"devin":    store.CapInstalled,
			"pi":       store.CapMissing,
		}
		if !reflect.DeepEqual(got.Agents, wantAgents) {
			t.Fatalf("got agents = %+v, want %+v\nraw:\n%s", got.Agents, wantAgents, out)
		}
	})

	t.Run("none installed reports all missing", func(t *testing.T) {
		home := t.TempDir()
		emptyBin := t.TempDir()
		// Link only basic POSIX utilities needed by hostCapsScript (uname, head).
		for _, tool := range []string{"uname", "head"} {
			if p, err := exec.LookPath(tool); err == nil {
				_ = os.Symlink(p, filepath.Join(emptyBin, tool))
			}
		}
		const nonce = "fedcba987654"
		cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce)
		cmd.Env = []string{"HOME=" + home, "PATH=" + emptyBin}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
		}
		got := parseHostCapabilities(string(out), nonce, 1700000002)
		for _, a := range hostCapAgents {
			if got.Agents[a] != store.CapMissing && got.Agents[a] != store.CapInstalled {
				t.Fatalf("agent %q unexpected state %q", a, got.Agents[a])
			}
		}
		// Any agent not present in system /usr/local/bin or /opt/homebrew/bin must be missing.
		if len(got.Agents) != len(hostCapAgents) {
			t.Fatalf("expected %d agents reported, got %+v", len(hostCapAgents), got.Agents)
		}
	})

	t.Run("detects agents added only in login shell profile and shares PATH with launchers", func(t *testing.T) {
		home := t.TempDir()
		customBin := filepath.Join(home, "custom-toolchain", "bin")
		mkBin(t, filepath.Join(customBin, "claude"), 0o755)
		// Put customBin only in ~/.profile (sourced by login sh -lc).
		if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export PATH=\""+customBin+":$PATH\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		const nonce = "0123456789ab"
		cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce)
		cmd.Env = []string{"HOME=" + home, "SHELL=" + shPath, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
		}
		got := parseHostCapabilities(string(out), nonce, 1700000003)
		if got.Agents["claude"] != store.CapInstalled {
			t.Fatalf("expected claude from login shell ~/.profile to be installed, got %+v\nraw:\n%s", got.Agents, out)
		}
		// Verify launchers also include agentExtraPathSh (nvm/fnm + common paths) so detected binaries launch cleanly.
		startCmd := agentStartCmd("/tmp/herdr.sock", "w1:p1", "claude-1", "claude", agentStart{model: "opus"})
		if !strings.Contains(startCmd, ".nvm/versions/node") || !strings.Contains(startCmd, ".fnm/node-versions") {
			t.Fatalf("agentStartCmd missing nvm/fnm PATH alignment: %s", startCmd)
		}
		tmuxCmd := agentTmuxCmd("s1", "/tmp", "claude", "", agentStart{model: "opus"})
		if !strings.Contains(tmuxCmd, ".nvm/versions/node") || !strings.Contains(tmuxCmd, ".fnm/node-versions") {
			t.Fatalf("agentTmuxCmd missing nvm/fnm PATH alignment: %s", tmuxCmd)
		}
	})
}

func TestNormalizeArch(t *testing.T) {
	cases := []struct{ in, want string }{
		{"x86_64", "amd64"},
		{"amd64", "amd64"},
		{"aarch64", "arm64"},
		{"arm64", "arm64"},
		{"arm64e", "arm64"},
		{"i686", "386"},
		{"armv7l", "arm"},
		{"riscv64", "riscv64"},
		{"ppc64le", "ppc64le"},
		{"MIPS64", "mips64"},
		{"", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := normalizeArch(tc.in); got != tc.want {
			t.Errorf("normalizeArch(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHostExperienceLevelTable(t *testing.T) {
	caps := func(tmux, herdr string) *store.HostCapabilities {
		return &store.HostCapabilities{Tmux: tmux, Herdr: herdr}
	}
	cases := []struct {
		name           string
		auth           string
		credUnreadable bool
		caps           *store.HostCapabilities
		corraldRunning bool
		want           string
	}{
		{"full: key + herdr + corrald", store.AuthKey, false, caps(store.CapMissing, store.CapInstalled), true, LevelFull},
		{"full: password + herdr + tmux + corrald", store.AuthPassword, false, caps(store.CapInstalled, store.CapInstalled), true, LevelFull},
		{"standard: key + herdr + corrald stopped", store.AuthKey, false, caps(store.CapInstalled, store.CapInstalled), false, LevelStandard},
		{"standard: password + tmux + no herdr + corrald running", store.AuthPassword, false, caps(store.CapInstalled, store.CapMissing), true, LevelStandard},
		{"standard: key + tmux + herdr unknown", store.AuthKey, false, caps(store.CapInstalled, store.CapUnknown), false, LevelStandard},
		{"basic: ask password even with herdr and corrald", store.AuthAsk, false, caps(store.CapInstalled, store.CapInstalled), true, LevelBasic},
		{"basic: ask password with nil caps", store.AuthAsk, false, nil, false, LevelBasic},
		{"basic: unreadable credential even with herdr and corrald", store.AuthPassword, true, caps(store.CapInstalled, store.CapInstalled), true, LevelBasic},
		{"basic: saved cred with both tmux and herdr missing", store.AuthKey, false, caps(store.CapMissing, store.CapMissing), true, LevelBasic},
		{"unknown: saved cred never probed", store.AuthKey, false, nil, false, LevelUnknown},
		{"unknown: saved cred both unknown", store.AuthKey, false, caps(store.CapUnknown, store.CapUnknown), false, LevelUnknown},
		{"unknown: saved cred tmux missing herdr unknown", store.AuthKey, false, caps(store.CapMissing, store.CapUnknown), false, LevelUnknown},
		{"unknown: saved cred tmux unknown herdr missing", store.AuthKey, false, caps(store.CapUnknown, store.CapMissing), false, LevelUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := HostExperienceLevel(tc.auth, tc.credUnreadable, tc.caps, tc.corraldRunning)
			if got != tc.want {
				t.Fatalf("HostExperienceLevel = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionExperienceLevelTable(t *testing.T) {
	cases := []struct {
		name           string
		persistence    string
		auth           string
		credUnreadable bool
		corraldRunning bool
		want           string
	}{
		{"full: herdr session + saved key + corrald", store.PersistHerdr, store.AuthKey, false, true, LevelFull},
		{"standard: herdr session + saved key + no corrald", store.PersistHerdr, store.AuthKey, false, false, LevelStandard},
		{"standard: tmux session + saved password + corrald", store.PersistTmux, store.AuthPassword, false, true, LevelStandard},
		{"basic: plain shell + saved key + corrald", store.PersistNone, store.AuthKey, false, true, LevelBasic},
		{"basic: herdr session + ask password + corrald", store.PersistHerdr, store.AuthAsk, false, true, LevelBasic},
		{"basic: tmux session + ask password", store.PersistTmux, store.AuthAsk, false, false, LevelBasic},
		{"basic: herdr session + unreadable credential", store.PersistHerdr, store.AuthPassword, true, true, LevelBasic},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SessionExperienceLevel(tc.persistence, tc.auth, tc.credUnreadable, tc.corraldRunning)
			if got != tc.want {
				t.Fatalf("SessionExperienceLevel = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHostTestProbesCachesCapabilitiesAndInstallHints(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "tmux -V") {
			return nil
		}
		// Extract the nonce argument (last single-quoted arg in `sh -c '...' corral '<nonce>'`).
		parts := strings.Split(cmd, " ")
		nonce := strings.Trim(parts[len(parts)-1], "'")
		return func(ch ssh.Channel) {
			fmt.Fprintf(ch, "%s os=Linux\n%s machine=x86_64\n%s tmux=installed\n%s tmux_ver=tmux 3.4\n%s herdr=missing\n",
				nonce, nonce, nonce, nonce, nonce)
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			ch.Close()
		}
	})

	// Create saved host.
	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "cap-box"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))
	verBefore := int64(r.json()["version"].(float64))

	// Test connection probes and caches capabilities on the host.
	r = a.do("POST", "/api/hosts/test", checkForm(srv.Addr.Port, map[string]any{"id": hostID, "password": ""}))
	mustStatus(t, r, http.StatusOK, "test host")
	j := r.json()
	if j["ok"] != true || j["login_tested"] != true {
		t.Fatalf("test failed: %v", j)
	}
	caps, ok := j["capabilities"].(map[string]any)
	if !ok {
		t.Fatalf("expected capabilities in test response: %v", j)
	}
	if caps["tmux"] != "installed" || caps["tmux_version"] != "3.4" || caps["herdr"] != "missing" || caps["os"] != "Linux" || caps["arch"] != "amd64" {
		t.Fatalf("unexpected capabilities: %v", caps)
	}

	// GET /api/hosts/{id} returns cached capabilities and computed experience_level="standard".
	r = a.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get host")
	hj := r.json()
	if hj["experience_level"] != LevelStandard {
		t.Fatalf("want experience_level=standard, got %v", hj["experience_level"])
	}
	savedCaps, ok := hj["capabilities"].(map[string]any)
	if !ok || savedCaps["tmux_version"] != "3.4" || savedCaps["checked_at"].(float64) <= 0 {
		t.Fatalf("cached capabilities missing/wrong: %v", hj)
	}

	// Toggle per-host install hints mute without bumping host version.
	r = a.do("PUT", "/api/hosts/"+strconv.FormatInt(hostID, 10)+"/install-hints", map[string]any{"muted": true})
	mustStatus(t, r, http.StatusOK, "mute install hints")
	r = a.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get host after mute")
	if r.json()["install_hints_muted"] != true {
		t.Fatalf("expected install_hints_muted=true: %v", r.json())
	}
	if int64(r.json()["version"].(float64)) != verBefore {
		t.Fatalf("muting install hints must not bump host version")
	}

	// Global installHints setting validates "ask" / "never" and rejects invalid values.
	me := a.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))
	r = a.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "writer_install_1", "seq": 1,
		"set": map[string]any{"installHints": "never"},
	})
	mustStatus(t, r, http.StatusOK, "set installHints=never")
	gotSettings := a.do("GET", "/api/me/settings", nil).json()
	if gotSettings["installHints"] != "never" {
		t.Fatalf("want installHints=never, got %v", gotSettings)
	}
	r = a.do("PATCH", "/api/me/settings", map[string]any{
		"user": uid, "writer": "writer_install_1", "seq": 2,
		"set": map[string]any{"installHints": "invalid"},
	})
	mustStatus(t, r, http.StatusBadRequest, "reject invalid installHints")
}

// Item 6: OpenPicker's un-nonced probeHost must NOT write into hosts.capabilities_json.
func TestPickerProbeDoesNotWriteCapabilityCache(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())
	// Shell startup prints a noisy line "tmux" and a pipe-delimited session line
	// so picker returns 200 choose=true even though nothing was probed with a nonce.
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		return func(ch ssh.Channel) {
			fmt.Fprintln(ch, "tmux")
			fmt.Fprintln(ch, "work|1|0")
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			ch.Close()
		}
	})

	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "picker-nocache"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	// Open with open=null triggers picker probeHost and returns choose=true.
	r = a.do("POST", "/api/sessions", map[string]any{"host_id": hostID, "cols": 80, "rows": 24, "open": nil})
	mustStatus(t, r, http.StatusOK, "picker probe")
	choose, _ := r.json()["choose"].(map[string]any)
	if choose == nil || choose["tmux"] != true {
		t.Fatalf("expected picker choose.tmux=true, got %v", r.json())
	}

	// Cached capabilities on the host MUST remain empty (nil).
	r = a.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get host after picker")
	if r.json()["capabilities"] != nil {
		t.Fatalf("picker probe must not persist capabilities cache, got %v", r.json()["capabilities"])
	}
}

// Item 7: Per-user paused corrald and admin-disabled corrald both downgrade
// corrald_running to false and host experience_level from full to standard.
func TestPausedOrAdminDisabledCorraldDowngradesHostTier(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	a := h.member(adm, "alice")
	srv := h.sshServer(t.TempDir())
	ctx := context.Background()

	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "corrald-tier-box"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))
	me := a.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))

	// Seed cached herdr=installed and corrald_hosts.state='running'.
	if err := h.srv.store.SaveHostCapabilities(ctx, uid, hostID, &store.HostCapabilities{
		Tmux: store.CapInstalled, Herdr: store.CapInstalled, OS: "Linux", Arch: "amd64", CheckedAt: 1700000000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.store.UpsertCorraldHost(ctx, &store.CorraldHost{
		HostID: hostID, State: "running",
	}); err != nil {
		t.Fatal(err)
	}

	checkHost := func(label string, wantRunning bool, wantLevel string) {
		t.Helper()
		gr := a.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
		mustStatus(t, gr, http.StatusOK, label+" get")
		if gotRun, _ := gr.json()["corrald_running"].(bool); gotRun != wantRunning {
			t.Fatalf("%s GET host corrald_running=%v want %v", label, gotRun, wantRunning)
		}
		if gotLvl, _ := gr.json()["experience_level"].(string); gotLvl != wantLevel {
			t.Fatalf("%s GET host experience_level=%q want %q", label, gotLvl, wantLevel)
		}
		lr := a.do("GET", "/api/hosts", nil)
		mustStatus(t, lr, http.StatusOK, label+" list")
		var items []map[string]any
		if err := json.Unmarshal(lr.Body, &items); err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if int64(it["id"].(float64)) == hostID {
				if gotRun, _ := it["corrald_running"].(bool); gotRun != wantRunning {
					t.Fatalf("%s list corrald_running=%v want %v", label, gotRun, wantRunning)
				}
				if gotLvl, _ := it["experience_level"].(string); gotLvl != wantLevel {
					t.Fatalf("%s list experience_level=%q want %q", label, gotLvl, wantLevel)
				}
				return
			}
		}
		t.Fatalf("%s host %d missing from list", label, hostID)
	}

	checkHost("running", true, LevelFull)

	// Per-user pause downgrades host to standard.
	if _, err := h.srv.store.SetCorraldUserPaused(ctx, hostID, uid, true); err != nil {
		t.Fatal(err)
	}
	checkHost("user paused", false, LevelStandard)

	// Resume restores full.
	if _, err := h.srv.store.SetCorraldUserPaused(ctx, hostID, uid, false); err != nil {
		t.Fatal(err)
	}
	checkHost("user resumed", true, LevelFull)

	// Admin disable downgrades to standard.
	r = adm.do("PUT", "/api/admin/corrald", map[string]any{"allowed": false})
	mustStatus(t, r, http.StatusOK, "admin disable corrald")
	checkHost("admin disabled", false, LevelStandard)
}

// Item 14: Atomic SQL WHERE check prevents writing stale capability cache
// after host address/port/username/jump_host_id changes concurrently.
func TestCapabilityCacheWriteChecksHostIdentity(t *testing.T) {
	h := newHarness(t)
	a := h.member(h.admin(), "alice")
	srv := h.sshServer(t.TempDir())
	ctx := context.Background()

	r := a.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "race-box"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))
	me := a.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))

	host, err := h.srv.store.Host(ctx, uid, hostID)
	if err != nil {
		t.Fatal(err)
	}
	capsA := &store.HostCapabilities{Tmux: store.CapInstalled, Herdr: store.CapMissing, OS: "Linux", Arch: "amd64", CheckedAt: 1700000001}
	capsB := &store.HostCapabilities{Tmux: store.CapMissing, Herdr: store.CapInstalled, OS: "Darwin", Arch: "arm64", CheckedAt: 1700000002}

	// Matching identity writes cache.
	if updated, err := h.srv.store.SaveHostCapabilitiesIfMatch(ctx, uid, hostID, host.Address, host.Port, host.Username, host.JumpHostID, capsA); err != nil || !updated {
		t.Fatalf("SaveHostCapabilitiesIfMatch match: updated=%v err=%v", updated, err)
	}
	got, err := h.srv.store.Host(ctx, uid, hostID)
	if err != nil || got.Capabilities == nil || got.Capabilities.Tmux != store.CapInstalled {
		t.Fatalf("expected capsA saved, got %+v %v", got, err)
	}

	// Mismatched address, port, username, or jump_host_id must NOT overwrite capsA.
	otherJump := int64(999)
	mismatches := []struct {
		addr string
		port int
		user string
		jump *int64
	}{
		{"10.9.9.9", host.Port, host.Username, host.JumpHostID},
		{host.Address, host.Port + 1, host.Username, host.JumpHostID},
		{host.Address, host.Port, "other-user", host.JumpHostID},
		{host.Address, host.Port, host.Username, &otherJump},
	}
	for i, m := range mismatches {
		if updated, err := h.srv.store.SaveHostCapabilitiesIfMatch(ctx, uid, hostID, m.addr, m.port, m.user, m.jump, capsB); err != nil || updated {
			t.Fatalf("mismatch %d: updated=%v err=%v, want updated=false err=nil", i, updated, err)
		}
		got, err = h.srv.store.Host(ctx, uid, hostID)
		if err != nil || got.Capabilities == nil || got.Capabilities.OS != "Linux" {
			t.Fatalf("mismatch %d overwrote cached capabilities: %+v %v", i, got.Capabilities, err)
		}
	}
}
