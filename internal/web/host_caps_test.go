package web

import (
	"fmt"
	"net/http"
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseHostCapabilities(tc.out, nonce, 1700000000)
			if *got != tc.want {
				t.Fatalf("got  %+v\nwant %+v", *got, tc.want)
			}
		})
	}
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
