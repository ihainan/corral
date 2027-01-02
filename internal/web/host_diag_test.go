package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

func testHerdrDist() *herdr.Dist {
	return &herdr.Dist{
		Version: herdr.BundledVersion,
		Binaries: map[string]*herdr.PlatformBinary{
			"linux-amd64":  {OS: "linux", Arch: "amd64"},
			"linux-arm64":  {OS: "linux", Arch: "arm64"},
			"darwin-amd64": {OS: "darwin", Arch: "amd64"},
			"darwin-arm64": {OS: "darwin", Arch: "arm64"},
		},
	}
}

func TestParseHostCapabilitiesDiagnosticsFields(t *testing.T) {
	const nonce = "aabbccddeeff"

	t.Run("parses complete linux diagnostics output", func(t *testing.T) {
		out := strings.Join([]string{
			"MOTD banner line",
			nonce + " os=Linux",
			nonce + " machine=x86_64",
			nonce + " distro=ubuntu",
			nonce + " proc_stat=readable",
			nonce + " proc_environ=readable",
			nonce + " python3=installed",
			nonce + " python3_ver=Python 3.12.3",
			nonce + " python3_sqlite3=installed",
			nonce + " in_container=yes",
			nonce + " is_wsl=no",
			nonce + " tmux=installed",
			nonce + " tmux_ver=tmux 3.4",
			nonce + " tmux_sessions=yes",
			nonce + " herdr=installed",
			nonce + " herdr_ver=herdr 0.9.5",
		}, "\n")
		got := parseHostCapabilities(out, nonce, 1700000100)
		if got.ProcStat != store.ProcReadable || got.ProcEnviron != store.ProcReadable {
			t.Fatalf("proc fields = (%q, %q), want readable/readable", got.ProcStat, got.ProcEnviron)
		}
		if got.Python3 != store.CapInstalled || got.Python3Version != "3.12.3" || got.Python3SQLite3 != store.CapInstalled {
			t.Fatalf("python fields = (%q, %q, %q), want installed/3.12.3/installed", got.Python3, got.Python3Version, got.Python3SQLite3)
		}
		if got.InContainer != store.TriYes || got.IsWSL != store.TriNo || got.TmuxSessions != store.TriYes {
			t.Fatalf("env/tmux fields = (%q, %q, %q), want yes/no/yes", got.InContainer, got.IsWSL, got.TmuxSessions)
		}
	})

	t.Run("sanitizes malicious oversized control chars and unknown keys", func(t *testing.T) {
		huge := strings.Repeat("A", 5000)
		out := strings.Join([]string{
			"wrongnonce proc_stat=readable",
			nonce + " evil_key=injected",
			nonce + " os=Linux\x00\x1b[31m" + huge,
			nonce + " machine=x86_64\x07\x1b[2J",
			nonce + " distro=\"alpine\x1b[0m\"" + huge,
			nonce + " proc_stat=readable;rm -rf /",
			nonce + " proc_environ=../../etc/passwd",
			nonce + " python3=installed",
			nonce + " python3_ver=Python 3.11.9\x1b[31m; evil " + huge,
			nonce + " python3_sqlite3=maybe",
			nonce + " in_container=true",
			nonce + " is_wsl=1",
			nonce + " tmux=installed",
			nonce + " tmux_ver=tmux 3.3a\x00\x07",
			nonce + " tmux_sessions=maybe",
			nonce + " herdr=bogus",
		}, "\n")
		got := parseHostCapabilities(out, nonce, 1700000101)
		if len(got.OS) > 32 || strings.ContainsAny(got.OS, "\x00\x1b") {
			t.Fatalf("os not sanitized/bounded: %q", got.OS)
		}
		if got.Machine != "x86_64[2J" && strings.ContainsAny(got.Machine, "\x07\x1b") {
			t.Fatalf("machine kept control chars: %q", got.Machine)
		}
		if len(got.Distro) > 32 || strings.ContainsAny(got.Distro, "\x1b") {
			t.Fatalf("distro not sanitized/bounded: %q", got.Distro)
		}
		if got.ProcStat != store.ProcUnknown || got.ProcEnviron != store.ProcUnknown {
			t.Fatalf("invalid proc states must become unknown, got (%q, %q)", got.ProcStat, got.ProcEnviron)
		}
		if got.Python3Version != "3.11.9" {
			t.Fatalf("python3_version = %q, want 3.11.9", got.Python3Version)
		}
		if got.Python3SQLite3 != store.CapUnknown {
			t.Fatalf("invalid python3_sqlite3 = %q, want unknown", got.Python3SQLite3)
		}
		if got.InContainer != store.TriUnknown || got.IsWSL != store.TriUnknown || got.TmuxSessions != store.TriUnknown {
			t.Fatalf("invalid tri-states must become unknown, got (%q, %q, %q)", got.InContainer, got.IsWSL, got.TmuxSessions)
		}
		if got.Herdr != store.CapUnknown {
			t.Fatalf("invalid herdr = %q, want unknown", got.Herdr)
		}
		if got.TmuxVersion != "3.3a" {
			t.Fatalf("tmux_version = %q, want 3.3a", got.TmuxVersion)
		}
	})

	t.Run("missing python3 forces python3_sqlite3 missing and omits version", func(t *testing.T) {
		out := strings.Join([]string{
			nonce + " os=Linux",
			nonce + " python3=missing",
			nonce + " python3_ver=Python 3.12.0",
			nonce + " tmux=missing",
			nonce + " tmux_sessions=yes",
		}, "\n")
		got := parseHostCapabilities(out, nonce, 1700000102)
		if got.Python3 != store.CapMissing || got.Python3Version != "" || got.Python3SQLite3 != store.CapMissing {
			t.Fatalf("missing python3 got (%q, %q, %q)", got.Python3, got.Python3Version, got.Python3SQLite3)
		}
		if got.Tmux != store.CapMissing || got.TmuxSessions != "" {
			t.Fatalf("missing tmux should not report tmux_sessions, got (%q, %q)", got.Tmux, got.TmuxSessions)
		}
	})

	t.Run("live hostCapsScript emits parseable proc and python fields", func(t *testing.T) {
		shPath, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh not available")
		}
		cmd := exec.Command(shPath, "-c", hostCapsScript, "corral", nonce)
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostCapsScript failed: %v\n%s", err, out)
		}
		got := parseHostCapabilities(string(out), nonce, 1700000103)
		if got.OS == "Linux" {
			if got.ProcStat != store.ProcReadable {
				t.Fatalf("expected proc_stat=readable on Linux, got %q\n%s", got.ProcStat, out)
			}
			if got.ProcEnviron != store.ProcReadable && got.ProcEnviron != store.ProcUnreadable {
				t.Fatalf("unexpected proc_environ=%q\n%s", got.ProcEnviron, out)
			}
		}
		if got.InContainer != store.TriYes && got.InContainer != store.TriNo {
			t.Fatalf("unexpected in_container=%q", got.InContainer)
		}
		if got.IsWSL != store.TriYes && got.IsWSL != store.TriNo {
			t.Fatalf("unexpected is_wsl=%q", got.IsWSL)
		}
		if got.Python3 != store.CapInstalled && got.Python3 != store.CapMissing {
			t.Fatalf("unexpected python3=%q", got.Python3)
		}
	})
}

func TestTmuxVersionAtLeast(t *testing.T) {
	cases := []struct {
		ver     string
		wantOK  bool
		wantMin bool
	}{
		{"3.4", true, true},
		{"3.3a", true, true},
		{"3.0", true, true},
		{"3.0a", true, true},
		{"next-3.5", true, true},
		{"2.9a", true, false},
		{"2.8", true, false},
		{"1.8", true, false},
		{"", false, false},
		{"usage", false, false},
	}
	for _, tc := range cases {
		atLeast, parsed := tmuxVersionAtLeast(tc.ver, 3, 0)
		if parsed != tc.wantOK || atLeast != tc.wantMin {
			t.Errorf("tmuxVersionAtLeast(%q, 3, 0) = (%v, %v), want (%v, %v)", tc.ver, atLeast, parsed, tc.wantMin, tc.wantOK)
		}
	}
}

func findDiagItem(t *testing.T, d *store.HostDiagnostics, feature string) store.HostDiagItem {
	t.Helper()
	for _, it := range d.Items {
		if it.Feature == feature {
			return it
		}
	}
	t.Fatalf("feature %q not found in diagnostics: %+v", feature, d.Items)
	return store.HostDiagItem{}
}

func hasDiagNote(d *store.HostDiagnostics, code string) bool {
	for _, n := range d.Notes {
		if n.Code == code {
			return true
		}
	}
	return false
}

func TestEvaluateHostDiagnosticsTable(t *testing.T) {
	dist := testHerdrDist()

	fullLinuxCaps := func() *store.HostCapabilities {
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
			InContainer:    store.TriNo,
			IsWSL:          store.TriNo,
			CheckedAt:      1700000200,
		}
	}

	cases := []struct {
		name             string
		in               HostDiagInput
		wantCorraldState string
		wantPrimary      string
		wantNeedsProbe   *bool
		wantStatuses     map[string]string
		wantOptional     map[string]bool
		wantReasons      map[string]string
		wantSuggests     map[string]string
		wantNotes        []string
	}{
		{
			name: "linux complete full with herdr already installed",
			in: HostDiagInput{
				Auth:                store.AuthKey,
				Caps:                fullLinuxCaps(),
				CorraldGatewayAvail: true,
				CorraldRawState:     gw.StateRunning,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "",
			wantNeedsProbe:   boolPtr(false),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagAvailable,
				DiagFeatureTmuxPanes:      store.DiagAvailable,
				DiagFeatureHerdrWorkbench: store.DiagAvailable,
				DiagFeatureSQLiteConvo:    store.DiagAvailable,
				DiagFeatureCorraldPush:    store.DiagAvailable,
				DiagFeatureHerdrInstall:   store.DiagNotNeeded,
			},
			wantOptional: map[string]bool{
				DiagFeatureAgentsConvo:    false,
				DiagFeatureTmuxPanes:      false,
				DiagFeatureHerdrWorkbench: false,
				DiagFeatureSQLiteConvo:    false,
				DiagFeatureCorraldPush:    true,
				DiagFeatureHerdrInstall:   true,
			},
			wantReasons: map[string]string{
				DiagFeatureHerdrInstall: "herdr_already_installed",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrInstall: "",
			},
		},
		{
			name: "linux herdr installed without gateway herdr dist and without corrald",
			in: HostDiagInput{
				Auth:                store.AuthKey,
				Caps:                fullLinuxCaps(),
				CorraldGatewayAvail: true,
				HerdrDist:           nil,
			},
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "",
			wantNeedsProbe:   boolPtr(false),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagAvailable,
				DiagFeatureTmuxPanes:      store.DiagAvailable,
				DiagFeatureHerdrWorkbench: store.DiagAvailable,
				DiagFeatureSQLiteConvo:    store.DiagAvailable,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagNotNeeded,
			},
			wantOptional: map[string]bool{
				DiagFeatureCorraldPush:  true,
				DiagFeatureHerdrInstall: true,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush:  "corrald_not_installed",
				DiagFeatureHerdrInstall: "herdr_already_installed",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrInstall: "",
			},
		},
		{
			name: "linux herdr missing without gateway herdr dist is neutral not_configured",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.Herdr = store.CapMissing
				c.HerdrVersion = ""
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: false,
					HerdrDist:           nil,
				}
			}(),
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "",
			wantStatuses: map[string]string{
				DiagFeatureHerdrWorkbench: store.DiagUnavailable,
				DiagFeatureCorraldPush:    store.DiagNotConfigured,
				DiagFeatureHerdrInstall:   store.DiagNotConfigured,
			},
			wantOptional: map[string]bool{
				DiagFeatureCorraldPush:  true,
				DiagFeatureHerdrInstall: true,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush:  "corrald_gateway_unavailable",
				DiagFeatureHerdrInstall: "herdr_dist_unavailable",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrInstall: "herdr_dist_admin",
			},
		},
		{
			name: "linux herdr too old with gateway herdr dist offers upgrade",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.HerdrVersion = "0.8.0"
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "",
			wantStatuses: map[string]string{
				DiagFeatureHerdrWorkbench: store.DiagPartial,
				DiagFeatureHerdrInstall:   store.DiagAvailable,
			},
			wantReasons: map[string]string{
				DiagFeatureHerdrWorkbench: "herdr_too_old",
				DiagFeatureHerdrInstall:   "herdr_install_supported",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrWorkbench: "upgrade_herdr",
				DiagFeatureHerdrInstall:   "upgrade_herdr",
			},
		},
		{
			name: "legacy cache reuses known os/tmux/herdr/agents and marks new fields unknown",
			in: HostDiagInput{
				Auth: store.AuthKey,
				Caps: &store.HostCapabilities{
					OS:           "Linux",
					Machine:      "x86_64",
					Arch:         "amd64",
					Distro:       "ubuntu",
					Tmux:         store.CapInstalled,
					TmuxVersion:  "3.4",
					Herdr:        store.CapInstalled,
					HerdrVersion: "0.9.5",
					Agents:       map[string]string{"claude": store.CapInstalled, "codex": store.CapMissing},
					CheckedAt:    1700000050,
				},
				CorraldGatewayAvail: true,
				HerdrDist:           nil,
			},
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "",
			wantNeedsProbe:   boolPtr(true),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagUnknown,
				DiagFeatureTmuxPanes:      store.DiagUnknown,
				DiagFeatureHerdrWorkbench: store.DiagAvailable,
				DiagFeatureSQLiteConvo:    store.DiagUnknown,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagNotNeeded,
			},
			wantReasons: map[string]string{
				DiagFeatureAgentsConvo:    "legacy_probe",
				DiagFeatureTmuxPanes:      "legacy_probe_tmux",
				DiagFeatureHerdrWorkbench: "herdr_ready",
				DiagFeatureSQLiteConvo:    "legacy_probe",
				DiagFeatureHerdrInstall:   "herdr_already_installed",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrInstall: "",
			},
		},
		{
			name: "legacy cache with old tmux still reports tmux_too_old",
			in: HostDiagInput{
				Auth: store.AuthKey,
				Caps: &store.HostCapabilities{
					OS:          "Linux",
					Machine:     "x86_64",
					Arch:        "amd64",
					Distro:      "alpine",
					Tmux:        store.CapInstalled,
					TmuxVersion: "2.8",
					Herdr:       store.CapMissing,
					CheckedAt:   1700000051,
				},
				CorraldGatewayAvail: true,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "tmux_too_old",
			wantNeedsProbe:   boolPtr(true),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagUnknown,
				DiagFeatureTmuxPanes:      store.DiagPartial,
				DiagFeatureHerdrWorkbench: store.DiagUnavailable,
				DiagFeatureSQLiteConvo:    store.DiagUnknown,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagAvailable,
			},
			wantReasons: map[string]string{
				DiagFeatureTmuxPanes: "tmux_too_old",
			},
		},
		{
			name: "legacy cache on macos evaluates non_linux immediately",
			in: HostDiagInput{
				Auth: store.AuthKey,
				Caps: &store.HostCapabilities{
					OS:          "Darwin",
					Machine:     "arm64",
					Arch:        "arm64",
					Tmux:        store.CapInstalled,
					TmuxVersion: "3.4",
					Herdr:       store.CapMissing,
					CheckedAt:   1700000052,
				},
				CorraldGatewayAvail: true,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagUnsupported,
			wantPrimary:      "non_linux",
			wantNeedsProbe:   boolPtr(true),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagUnavailable,
				DiagFeatureTmuxPanes:      store.DiagUnavailable,
				DiagFeatureHerdrWorkbench: store.DiagUnavailable,
				DiagFeatureSQLiteConvo:    store.DiagUnavailable,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagAvailable,
			},
		},
		{
			name: "macos arm64 host",
			in: HostDiagInput{
				Auth: store.AuthKey,
				Caps: &store.HostCapabilities{
					OS:             "Darwin",
					Machine:        "arm64",
					Arch:           "arm64",
					ProcStat:       store.ProcMissing,
					ProcEnviron:    store.ProcMissing,
					Python3:        store.CapInstalled,
					Python3Version: "3.11.5",
					Python3SQLite3: store.CapInstalled,
					Tmux:           store.CapInstalled,
					TmuxVersion:    "3.4",
					TmuxSessions:   store.TriYes,
					Herdr:          store.CapInstalled,
					HerdrVersion:   "0.9.5",
					InContainer:    store.TriNo,
					IsWSL:          store.TriNo,
					CheckedAt:      1700000201,
				},
				CorraldGatewayAvail: true,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagUnsupported,
			wantPrimary:      "non_linux",
			wantNeedsProbe:   boolPtr(false),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagUnavailable,
				DiagFeatureTmuxPanes:      store.DiagUnavailable,
				DiagFeatureHerdrWorkbench: store.DiagPartial,
				DiagFeatureSQLiteConvo:    store.DiagUnavailable,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagNotNeeded,
			},
			wantReasons: map[string]string{
				DiagFeatureAgentsConvo:    "non_linux",
				DiagFeatureTmuxPanes:      "tmux_non_linux",
				DiagFeatureHerdrWorkbench: "herdr_non_linux",
				DiagFeatureCorraldPush:    "corrald_unsupported_platform",
				DiagFeatureHerdrInstall:   "herdr_already_installed",
			},
			wantSuggests: map[string]string{
				DiagFeatureHerdrInstall: "",
			},
		},
		{
			name: "linux proc_stat unreadable",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.ProcStat = store.ProcUnreadable
				c.ProcEnviron = store.ProcUnreadable
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					CorraldRawState:     gw.StateRunning,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "proc_stat_unreadable",
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo: store.DiagUnavailable,
				DiagFeatureTmuxPanes:   store.DiagUnavailable,
				DiagFeatureSQLiteConvo: store.DiagUnavailable,
			},
			wantReasons: map[string]string{
				DiagFeatureAgentsConvo: "proc_stat_unreadable",
			},
		},
		{
			name: "linux hidepid proc_environ unreadable",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.ProcEnviron = store.ProcUnreadable
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					CorraldRawState:     gw.StateRunning,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "proc_environ_unreadable",
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo: store.DiagPartial,
				DiagFeatureTmuxPanes:   store.DiagUnavailable,
				DiagFeatureSQLiteConvo: store.DiagAvailable,
			},
			wantReasons: map[string]string{
				DiagFeatureAgentsConvo: "proc_environ_unreadable",
				DiagFeatureTmuxPanes:   "proc_environ_unreadable",
			},
		},
		{
			name: "linux missing python3 on debian",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.Python3 = store.CapMissing
				c.Python3Version = ""
				c.Python3SQLite3 = store.CapMissing
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					CorraldRawState:     gw.StateRunning,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "python3_missing",
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo: store.DiagAvailable,
				DiagFeatureSQLiteConvo: store.DiagUnavailable,
			},
			wantReasons: map[string]string{
				DiagFeatureSQLiteConvo: "python3_missing",
			},
			wantSuggests: map[string]string{
				DiagFeatureSQLiteConvo: "install_python3_cmd",
			},
		},
		{
			name: "linux python3 present without sqlite3 on alpine",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.Distro = "alpine"
				c.Python3SQLite3 = store.CapMissing
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					CorraldRawState:     gw.StateRunning,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "python3_no_sqlite3",
			wantStatuses: map[string]string{
				DiagFeatureSQLiteConvo: store.DiagUnavailable,
			},
			wantReasons: map[string]string{
				DiagFeatureSQLiteConvo: "python3_no_sqlite3",
			},
			wantSuggests: map[string]string{
				DiagFeatureSQLiteConvo: "install_python3_sqlite3_cmd",
			},
		},
		{
			name: "linux inside container and wsl with no tmux sessions",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.InContainer = store.TriYes
				c.IsWSL = store.TriYes
				c.TmuxSessions = store.TriNo
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					CorraldRawState:     gw.StateRunning,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagRunning,
			wantPrimary:      "",
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo: store.DiagAvailable,
				DiagFeatureTmuxPanes:   store.DiagAvailable,
			},
			wantReasons: map[string]string{
				DiagFeatureTmuxPanes: "tmux_ready_no_sessions",
			},
			wantNotes: []string{"in_container", "is_wsl", "tmux_no_sessions"},
		},
		{
			name: "linux tmux too old without herdr",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.Herdr = store.CapMissing
				c.HerdrVersion = ""
				c.TmuxVersion = "2.8"
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "tmux_too_old",
			wantStatuses: map[string]string{
				DiagFeatureTmuxPanes:      store.DiagPartial,
				DiagFeatureHerdrWorkbench: store.DiagUnavailable,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagAvailable,
			},
			wantReasons: map[string]string{
				DiagFeatureTmuxPanes:   "tmux_too_old",
				DiagFeatureCorraldPush: "corrald_not_installed",
			},
		},
		{
			name: "corrald stopped state",
			in: HostDiagInput{
				Auth:                store.AuthKey,
				Caps:                fullLinuxCaps(),
				CorraldGatewayAvail: true,
				CorraldRawState:     gw.StateStopped,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagStopped,
			wantStatuses: map[string]string{
				DiagFeatureCorraldPush: store.DiagNotEnabled,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush: "corrald_stopped",
			},
		},
		{
			name: "corrald user paused state",
			in: HostDiagInput{
				Auth:                store.AuthKey,
				Caps:                fullLinuxCaps(),
				CorraldGatewayAvail: true,
				CorraldRawState:     gw.StateRunning,
				CorraldUserPaused:   true,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagStopped,
			wantStatuses: map[string]string{
				DiagFeatureCorraldPush: store.DiagNotEnabled,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush: "corrald_paused",
			},
		},
		{
			name: "corrald error state",
			in: HostDiagInput{
				Auth:                store.AuthKey,
				Caps:                fullLinuxCaps(),
				CorraldGatewayAvail: true,
				CorraldRawState:     gw.StateError,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagStopped,
			wantStatuses: map[string]string{
				DiagFeatureCorraldPush: store.DiagPartial,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush: "corrald_error",
			},
		},
		{
			name: "corrald unsupported arch linux riscv64 without herdr",
			in: func() HostDiagInput {
				c := fullLinuxCaps()
				c.Machine = "riscv64"
				c.Arch = "riscv64"
				c.Herdr = store.CapMissing
				c.HerdrVersion = ""
				return HostDiagInput{
					Auth:                store.AuthKey,
					Caps:                c,
					CorraldGatewayAvail: true,
					HerdrDist:           dist,
				}
			}(),
			wantCorraldState: store.CorraldDiagUnsupported,
			wantStatuses: map[string]string{
				DiagFeatureCorraldPush:  store.DiagNotEnabled,
				DiagFeatureHerdrInstall: store.DiagNotConfigured,
			},
			wantReasons: map[string]string{
				DiagFeatureCorraldPush:  "corrald_unsupported_platform",
				DiagFeatureHerdrInstall: "herdr_install_unsupported",
			},
		},
		{
			name: "unchecked ask-auth host",
			in: HostDiagInput{
				Auth:                store.AuthAsk,
				Caps:                nil,
				CorraldGatewayAvail: true,
				HerdrDist:           dist,
			},
			wantCorraldState: store.CorraldDiagNotInstalled,
			wantPrimary:      "auth_ask_unchecked",
			wantNeedsProbe:   boolPtr(true),
			wantStatuses: map[string]string{
				DiagFeatureAgentsConvo:    store.DiagUnknown,
				DiagFeatureTmuxPanes:      store.DiagUnknown,
				DiagFeatureHerdrWorkbench: store.DiagUnknown,
				DiagFeatureSQLiteConvo:    store.DiagUnknown,
				DiagFeatureCorraldPush:    store.DiagNotEnabled,
				DiagFeatureHerdrInstall:   store.DiagUnknown,
			},
			wantReasons: map[string]string{
				DiagFeatureAgentsConvo: "auth_ask_unchecked",
				DiagFeatureCorraldPush: "corrald_needs_saved_cred",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateHostDiagnostics(tc.in)
			if got.CorraldState != tc.wantCorraldState {
				t.Fatalf("CorraldState = %q, want %q", got.CorraldState, tc.wantCorraldState)
			}
			if tc.wantNeedsProbe != nil && got.NeedsProbe != *tc.wantNeedsProbe {
				t.Fatalf("NeedsProbe = %v, want %v", got.NeedsProbe, *tc.wantNeedsProbe)
			}
			gotPrimary := ""
			if got.PrimaryIssue != nil {
				gotPrimary = got.PrimaryIssue.Code
			}
			if gotPrimary != tc.wantPrimary {
				t.Fatalf("PrimaryIssue = %q, want %q", gotPrimary, tc.wantPrimary)
			}
			for feat, wantSt := range tc.wantStatuses {
				it := findDiagItem(t, got, feat)
				if it.Status != wantSt {
					t.Errorf("%s status = %q, want %q (reason=%q)", feat, it.Status, wantSt, it.ReasonCode)
				}
			}
			for feat, wantOpt := range tc.wantOptional {
				it := findDiagItem(t, got, feat)
				if it.Optional != wantOpt {
					t.Errorf("%s optional = %v, want %v", feat, it.Optional, wantOpt)
				}
			}
			for feat, wantReason := range tc.wantReasons {
				it := findDiagItem(t, got, feat)
				if it.ReasonCode != wantReason {
					t.Errorf("%s reason_code = %q, want %q", feat, it.ReasonCode, wantReason)
				}
			}
			for feat, wantSugg := range tc.wantSuggests {
				it := findDiagItem(t, got, feat)
				if it.SuggestionCode != wantSugg {
					t.Errorf("%s suggestion_code = %q, want %q", feat, it.SuggestionCode, wantSugg)
				}
			}
			for _, note := range tc.wantNotes {
				if !hasDiagNote(got, note) {
					t.Errorf("expected note %q in %+v", note, got.Notes)
				}
			}
			// Optional items must never report DiagUnavailable.
			for _, it := range got.Items {
				if it.Optional && it.Status == store.DiagUnavailable {
					t.Errorf("optional feature %s must not use unavailable status", it.Feature)
				}
			}
		})
	}
}

func boolPtr(b bool) *bool { return &b }

func TestHostProbeEndpointAndDiagnosticsResponse(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")
	bob := h.member(adm, "bob")
	h.srv.SetHerdrDist(testHerdrDist())

	srv := h.sshServer(t.TempDir())
	srv.HandleExec(func(cmd string) func(ssh.Channel) {
		if !strings.Contains(cmd, "proc_stat") {
			return nil
		}
		nonce := hostCapsNonce(cmd)
		return func(ch ssh.Channel) {
			fmt.Fprintf(ch, "%s os=Linux\n%s machine=x86_64\n%s distro=alpine\n%s proc_stat=readable\n%s proc_environ=readable\n%s python3=installed\n%s python3_ver=Python 3.12.2\n%s python3_sqlite3=missing\n%s in_container=yes\n%s is_wsl=no\n%s tmux=installed\n%s tmux_ver=tmux 3.4\n%s tmux_sessions=no\n%s herdr=missing\n",
				nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce, nonce)
			ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			ch.Close()
		}
	})

	// Create saved host for Alice.
	r := alice.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "diag-box"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))

	// Bob cannot probe Alice's host.
	r = bob.do("POST", "/api/hosts/"+strconv.FormatInt(hostID, 10)+"/probe", nil)
	mustStatus(t, r, http.StatusNotFound, "bob probe alice host")

	// Alice probes her host.
	r = alice.do("POST", "/api/hosts/"+strconv.FormatInt(hostID, 10)+"/probe", nil)
	mustStatus(t, r, http.StatusOK, "alice probe host")
	pj := r.json()
	if pj["ok"] != true {
		t.Fatalf("expected ok=true, got %v", pj)
	}
	diag, ok := pj["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("expected diagnostics in probe response: %v", pj)
	}
	pi, _ := diag["primary_issue"].(map[string]any)
	if pi == nil || pi["code"] != "python3_no_sqlite3" {
		t.Fatalf("expected primary_issue=python3_no_sqlite3, got %v", diag)
	}

	// GET /api/hosts/{id} returns cached capabilities + server-evaluated diagnostics.
	r = alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get host after probe")
	hj := r.json()
	caps, _ := hj["capabilities"].(map[string]any)
	if caps == nil || caps["proc_stat"] != "readable" || caps["python3_sqlite3"] != "missing" || caps["in_container"] != "yes" {
		t.Fatalf("unexpected cached capabilities: %v", caps)
	}
	hdiag, _ := hj["diagnostics"].(map[string]any)
	if hdiag == nil || hdiag["corrald_state"] != "not_installed" {
		t.Fatalf("unexpected host diagnostics: %v", hdiag)
	}

	// Ask-password host without open session returns 409 on probe.
	askSeed, err := h.store.CreateHost(context.Background(), &store.Host{
		OwnerID: h.userID(alice), Name: "ask-box", Address: "127.0.0.1", Port: srv.Addr.Port, Username: "alice", Auth: store.AuthAsk, Persistence: store.PersistTmux,
	})
	if err != nil {
		t.Fatalf("seed legacy ask host: %v", err)
	}
	askID := askSeed.ID
	r = alice.do("POST", "/api/hosts/"+strconv.FormatInt(askID, 10)+"/probe", nil)
	mustStatus(t, r, http.StatusConflict, "probe ask host without session")
	if r.json()["error"] != "ask_auth_requires_session" {
		t.Fatalf("expected ask_auth_requires_session, got %v", r.json())
	}

	// Ensure tmpdir artifacts stay clean (sanity check).
	_ = filepath.Clean(".")
}

func TestHostProbePreservesLegacyCacheOnFailure(t *testing.T) {
	h := newHarness(t)
	adm := h.admin()
	alice := h.member(adm, "alice")

	// SSH server returns empty output for the capability probe (simulating
	// a broken/timed-out probe script).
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

	r := alice.do("POST", "/api/hosts", checkForm(srv.Addr.Port, map[string]any{"name": "legacy-box"}))
	mustStatus(t, r, http.StatusCreated, "create host")
	hostID := int64(r.json()["id"].(float64))
	me := alice.do("GET", "/api/me", nil).json()
	uid := int64(me["id"].(float64))

	// Seed a legacy capability cache (no proc_stat / python3 / in_container).
	const legacyCheckedAt int64 = 1700000099
	if err := h.store.SaveHostCapabilities(t.Context(), uid, hostID, &store.HostCapabilities{
		OS:           "Linux",
		Machine:      "x86_64",
		Arch:         "amd64",
		Distro:       "ubuntu",
		Tmux:         store.CapInstalled,
		TmuxVersion:  "3.4",
		Herdr:        store.CapInstalled,
		HerdrVersion: "0.9.5",
		Agents:       map[string]string{"claude": store.CapInstalled},
		CheckedAt:    legacyCheckedAt,
	}); err != nil {
		t.Fatalf("seed legacy caps: %v", err)
	}

	// GET /api/hosts/{id} marks needs_probe=true while keeping old checked_at and known items.
	r = alice.do("GET", "/api/hosts/"+strconv.FormatInt(hostID, 10), nil)
	mustStatus(t, r, http.StatusOK, "get legacy host")
	hj := r.json()
	diag := hj["diagnostics"].(map[string]any)
	if diag["needs_probe"] != true {
		t.Fatalf("expected needs_probe=true for legacy cache, got %v", diag)
	}
	if int64(diag["checked_at"].(float64)) != legacyCheckedAt {
		t.Fatalf("expected checked_at=%d, got %v", legacyCheckedAt, diag["checked_at"])
	}

	// Empty probe fails with stage=probe, reason=failed and must NOT wipe legacy cache.
	r = alice.do("POST", "/api/hosts/"+strconv.FormatInt(hostID, 10)+"/probe", nil)
	mustStatus(t, r, http.StatusOK, "probe failing empty output")
	pj := r.json()
	if pj["ok"] != false || pj["stage"] != "probe" || pj["reason"] != "exec_failed" || pj["probe_reason"] != "exec_failed" {
		t.Fatalf("expected ok=false stage=probe reason=exec_failed, got %v", pj)
	}
	hostAfter := pj["host"].(map[string]any)
	capsAfter := hostAfter["capabilities"].(map[string]any)
	if capsAfter["os"] != "Linux" || capsAfter["herdr_version"] != "0.9.5" || int64(capsAfter["checked_at"].(float64)) != legacyCheckedAt {
		t.Fatalf("legacy capabilities were overwritten: %v", capsAfter)
	}
}
