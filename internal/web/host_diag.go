package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/vault"
)

// Diagnostic feature identifiers returned in HostDiagnostics.Items.
const (
	DiagFeatureAgentsConvo    = "agents_convo"
	DiagFeatureTmuxPanes      = "tmux_panes"
	DiagFeatureHerdrWorkbench = "herdr_workbench"
	DiagFeatureSQLiteConvo    = "sqlite_convo"
	DiagFeatureCorraldPush    = "corrald_push"
	DiagFeatureHerdrInstall   = "herdr_install"
)

// HostDiagInput supplies everything needed to evaluate host capability
// diagnostics on the server without performing any remote SSH calls.
type HostDiagInput struct {
	Auth                 string
	CredUnreadable       bool
	TmuxSocket           string
	Caps                 *store.HostCapabilities
	CorraldGatewayAvail  bool
	CorraldAdminDisabled bool
	CorraldRawState      string
	CorraldUserPaused    bool
	HerdrDist            *herdr.Dist
}

// EvaluateHostDiagnostics computes per-feature readiness, actionable reasons
// and suggestions, environment notes, and the primary issue for a host.
func EvaluateHostDiagnostics(in HostDiagInput) *store.HostDiagnostics {
	caps := in.Caps
	corraldState := resolveCorraldDiagState(in)

	var checkedAt int64
	if caps != nil {
		checkedAt = caps.CheckedAt
	}

	herdrInstallItem := evalHerdrInstall(in)
	items := []store.HostDiagItem{
		evalAgentsConvo(in),
		evalTmuxPanes(in),
		evalHerdrWorkbench(in, herdrInstallItem.Status == store.DiagAvailable),
		evalSQLiteConvo(in),
		evalCorraldPush(in, corraldState),
		herdrInstallItem,
	}

	var notes []store.HostDiagIssue
	if caps != nil {
		if caps.InContainer == store.TriYes {
			notes = append(notes, store.HostDiagIssue{Code: "in_container"})
		}
		if caps.IsWSL == store.TriYes {
			notes = append(notes, store.HostDiagIssue{Code: "is_wsl"})
		}
		if caps.Tmux == store.CapInstalled && caps.TmuxSessions == store.TriNo {
			if sock := strings.TrimSpace(in.TmuxSocket); sock != "" {
				notes = append(notes, store.HostDiagIssue{
					Code:   "tmux_no_sessions_custom_socket",
					Params: map[string]string{"socket": sock},
				})
			} else {
				notes = append(notes, store.HostDiagIssue{Code: "tmux_no_sessions"})
			}
		}
	}

	return &store.HostDiagnostics{
		CheckedAt:    checkedAt,
		NeedsProbe:   capsNeedDiagProbe(caps),
		CorraldState: corraldState,
		PrimaryIssue: evalPrimaryIssue(in),
		Notes:        notes,
		Items:        items,
	}
}

func capsPlatform(caps *store.HostCapabilities) (osNorm, friendlyOS, archNorm, distro string) {
	if caps == nil {
		return "", "", "", ""
	}
	osNorm = herdr.NormalizeOS(caps.OS)
	friendlyOS = herdr.FriendlyOS(caps.OS)
	archSrc := caps.Arch
	if archSrc == "" {
		archSrc = caps.Machine
	}
	archNorm = herdr.NormalizeArch(archSrc)
	distro = strings.ToLower(strings.TrimSpace(caps.Distro))
	return osNorm, friendlyOS, archNorm, distro
}

func isUncheckedCaps(caps *store.HostCapabilities) bool {
	if caps == nil {
		return true
	}
	return caps.OS == "" &&
		caps.Arch == "" &&
		caps.Machine == "" &&
		caps.ProcStat == "" &&
		(caps.Tmux == "" || caps.Tmux == store.CapUnknown) &&
		(caps.Herdr == "" || caps.Herdr == store.CapUnknown) &&
		caps.Python3 == "" &&
		len(caps.Agents) == 0
}

// capsNeedDiagProbe reports whether a host has never been probed or only has a
// legacy capability cache missing the extended diagnostic probe fields.
func capsNeedDiagProbe(caps *store.HostCapabilities) bool {
	if isUncheckedCaps(caps) {
		return true
	}
	if caps.ProcStat == "" || caps.ProcEnviron == "" || caps.Python3 == "" || caps.InContainer == "" || caps.IsWSL == "" {
		return true
	}
	if caps.Tmux == store.CapInstalled && caps.TmuxSessions == "" {
		return true
	}
	return false
}

func uncheckedDiagItem(feature, auth string) store.HostDiagItem {
	if auth == store.AuthAsk {
		return store.HostDiagItem{
			Feature:        feature,
			Status:         store.DiagUnknown,
			ReasonCode:     "auth_ask_unchecked",
			SuggestionCode: "switch_to_key_for_check",
		}
	}
	return store.HostDiagItem{
		Feature:        feature,
		Status:         store.DiagUnknown,
		ReasonCode:     "not_checked",
		SuggestionCode: "run_check",
	}
}

func resolveCorraldDiagState(in HostDiagInput) string {
	osNorm, _, archNorm, _ := capsPlatform(in.Caps)
	if (osNorm != "" && osNorm != "linux") || (archNorm != "" && !slices.Contains(gw.SupportedArches, archNorm)) {
		return store.CorraldDiagUnsupported
	}
	if in.CorraldRawState == "" || in.CorraldRawState == gw.StateOff {
		return store.CorraldDiagNotInstalled
	}
	if in.CorraldRawState == gw.StateRunning && !in.CorraldUserPaused && !in.CorraldAdminDisabled {
		return store.CorraldDiagRunning
	}
	return store.CorraldDiagStopped
}

func tmuxInstallCmdFor(osNorm, distro string) string {
	if osNorm == "darwin" {
		return "brew install tmux"
	}
	return linuxPkgInstallCmd(distro, "tmux", "tmux")
}

func python3InstallCmdFor(distro string) string {
	switch matchDistroFamily(distro) {
	case "alpine":
		return "apk add python3 py3-sqlite3"
	case "debian":
		return "sudo apt install python3"
	case "fedora":
		return "sudo dnf install python3"
	case "arch":
		return "sudo pacman -S python"
	case "suse":
		return "sudo zypper install python3"
	default:
		return ""
	}
}

func python3SQLiteCmdFor(distro string) string {
	switch matchDistroFamily(distro) {
	case "alpine":
		return "apk add py3-sqlite3"
	case "debian":
		return "sudo apt install python3"
	case "fedora":
		return "sudo dnf install python3"
	case "arch":
		return "sudo pacman -S python"
	case "suse":
		return "sudo zypper install python3"
	default:
		return ""
	}
}

func matchDistroFamily(distro string) string {
	d := strings.ToLower(strings.TrimSpace(distro))
	if d == "" {
		return ""
	}
	for _, tok := range strings.Fields(d) {
		switch tok {
		case "alpine":
			return "alpine"
		case "debian", "ubuntu", "pop", "linuxmint", "raspbian", "kali":
			return "debian"
		case "fedora", "rhel", "centos", "rocky", "almalinux", "ol", "amzn":
			return "fedora"
		case "arch", "manjaro", "endeavouros":
			return "arch"
		case "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "suse":
			return "suse"
		}
	}
	return ""
}

func linuxPkgInstallCmd(distro, pkg, archPkg string) string {
	switch matchDistroFamily(distro) {
	case "alpine":
		return "apk add " + pkg
	case "debian":
		return "sudo apt install " + pkg
	case "fedora":
		return "sudo dnf install " + pkg
	case "arch":
		return "sudo pacman -S " + archPkg
	case "suse":
		return "sudo zypper install " + pkg
	default:
		return ""
	}
}

func evalAgentsConvo(in HostDiagInput) store.HostDiagItem {
	caps := in.Caps
	if isUncheckedCaps(caps) {
		return uncheckedDiagItem(DiagFeatureAgentsConvo, in.Auth)
	}
	osNorm, friendlyOS, _, distro := capsPlatform(caps)
	if osNorm != "" && osNorm != "linux" {
		return store.HostDiagItem{
			Feature:        DiagFeatureAgentsConvo,
			Status:         store.DiagUnavailable,
			ReasonCode:     "non_linux",
			SuggestionCode: "non_linux_agents",
			Params:         map[string]string{"os": friendlyOS},
		}
	}
	if caps.ProcStat == "" {
		return store.HostDiagItem{
			Feature:        DiagFeatureAgentsConvo,
			Status:         store.DiagUnknown,
			ReasonCode:     "legacy_probe",
			SuggestionCode: "run_check",
		}
	}
	if caps.ProcStat == store.ProcMissing || caps.ProcStat == store.ProcUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureAgentsConvo,
			Status:         store.DiagUnavailable,
			ReasonCode:     "proc_stat_unreadable",
			SuggestionCode: "fix_proc_mount",
		}
	}
	if caps.ProcStat != store.ProcReadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureAgentsConvo,
			Status:         store.DiagUnknown,
			ReasonCode:     "proc_unknown",
			SuggestionCode: "run_check",
		}
	}
	if caps.ProcEnviron == store.ProcUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureAgentsConvo,
			Status:         store.DiagPartial,
			ReasonCode:     "proc_environ_unreadable",
			SuggestionCode: "fix_proc_environ",
		}
	}
	if caps.Herdr == store.CapMissing && caps.Tmux == store.CapMissing {
		item := store.HostDiagItem{
			Feature:    DiagFeatureAgentsConvo,
			Status:     store.DiagPartial,
			ReasonCode: "agents_no_mux",
		}
		if cmd := tmuxInstallCmdFor(osNorm, distro); cmd != "" {
			item.SuggestionCode = "install_herdr_or_tmux_cmd"
			item.Params = map[string]string{"cmd": cmd}
		} else {
			item.SuggestionCode = "install_herdr_or_tmux"
		}
		return item
	}
	return store.HostDiagItem{
		Feature:    DiagFeatureAgentsConvo,
		Status:     store.DiagAvailable,
		ReasonCode: "agents_ready",
	}
}

func evalTmuxPanes(in HostDiagInput) store.HostDiagItem {
	caps := in.Caps
	if isUncheckedCaps(caps) {
		return uncheckedDiagItem(DiagFeatureTmuxPanes, in.Auth)
	}
	osNorm, friendlyOS, _, distro := capsPlatform(caps)
	if caps.Tmux == store.CapMissing {
		item := store.HostDiagItem{
			Feature:    DiagFeatureTmuxPanes,
			Status:     store.DiagUnavailable,
			ReasonCode: "tmux_missing",
		}
		if cmd := tmuxInstallCmdFor(osNorm, distro); cmd != "" {
			item.SuggestionCode = "install_tmux_cmd"
			item.Params = map[string]string{"cmd": cmd}
		} else {
			item.SuggestionCode = "install_tmux_generic"
		}
		return item
	}
	if caps.Tmux != store.CapInstalled {
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagUnknown,
			ReasonCode:     "tmux_unknown",
			SuggestionCode: "run_check",
		}
	}
	if osNorm != "" && osNorm != "linux" {
		params := map[string]string{"os": friendlyOS}
		if caps.TmuxVersion != "" {
			params["version"] = caps.TmuxVersion
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagUnavailable,
			ReasonCode:     "tmux_non_linux",
			SuggestionCode: "tmux_non_linux_hint",
			Params:         params,
		}
	}
	if caps.ProcStat == "" {
		if caps.TmuxVersion != "" {
			if atLeast30, parsed := tmuxVersionAtLeast(caps.TmuxVersion, 3, 0); parsed && !atLeast30 {
				item := store.HostDiagItem{
					Feature:    DiagFeatureTmuxPanes,
					Status:     store.DiagPartial,
					ReasonCode: "tmux_too_old",
					Params: map[string]string{
						"version":     caps.TmuxVersion,
						"min_version": MinTmuxVersion,
					},
				}
				if cmd := tmuxInstallCmdFor(osNorm, distro); cmd != "" {
					item.SuggestionCode = "upgrade_tmux_cmd"
					item.Params["cmd"] = cmd
				} else {
					item.SuggestionCode = "upgrade_tmux_generic"
				}
				return item
			}
			return store.HostDiagItem{
				Feature:        DiagFeatureTmuxPanes,
				Status:         store.DiagUnknown,
				ReasonCode:     "legacy_probe_tmux",
				SuggestionCode: "run_check",
				Params:         map[string]string{"version": caps.TmuxVersion},
			}
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagUnknown,
			ReasonCode:     "legacy_probe",
			SuggestionCode: "run_check",
		}
	}
	if caps.ProcStat == store.ProcMissing || caps.ProcStat == store.ProcUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagUnavailable,
			ReasonCode:     "proc_stat_unreadable",
			SuggestionCode: "fix_proc_mount",
		}
	}
	if caps.ProcEnviron == store.ProcUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagUnavailable,
			ReasonCode:     "proc_environ_unreadable",
			SuggestionCode: "fix_proc_environ",
		}
	}
	atLeast30, parsed := tmuxVersionAtLeast(caps.TmuxVersion, 3, 0)
	if !parsed {
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagPartial,
			ReasonCode:     "tmux_version_unknown",
			SuggestionCode: "check_tmux_version",
			Params:         map[string]string{"min_version": MinTmuxVersion},
		}
	}
	if !atLeast30 {
		item := store.HostDiagItem{
			Feature:    DiagFeatureTmuxPanes,
			Status:     store.DiagPartial,
			ReasonCode: "tmux_too_old",
			Params: map[string]string{
				"version":     caps.TmuxVersion,
				"min_version": MinTmuxVersion,
			},
		}
		if cmd := tmuxInstallCmdFor(osNorm, distro); cmd != "" {
			item.SuggestionCode = "upgrade_tmux_cmd"
			item.Params["cmd"] = cmd
		} else {
			item.SuggestionCode = "upgrade_tmux_generic"
		}
		return item
	}
	if caps.TmuxSessions == store.TriNo {
		return store.HostDiagItem{
			Feature:        DiagFeatureTmuxPanes,
			Status:         store.DiagAvailable,
			ReasonCode:     "tmux_ready_no_sessions",
			SuggestionCode: "start_tmux_session",
			Params:         map[string]string{"version": caps.TmuxVersion},
		}
	}
	return store.HostDiagItem{
		Feature:    DiagFeatureTmuxPanes,
		Status:     store.DiagAvailable,
		ReasonCode: "tmux_ready",
		Params:     map[string]string{"version": caps.TmuxVersion},
	}
}

func evalHerdrWorkbench(in HostDiagInput, canOneClickInstall bool) store.HostDiagItem {
	caps := in.Caps
	if isUncheckedCaps(caps) {
		return uncheckedDiagItem(DiagFeatureHerdrWorkbench, in.Auth)
	}
	if caps.Herdr == store.CapMissing {
		sugg := "herdr_install_manual"
		if canOneClickInstall {
			sugg = "herdr_install_one_click"
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrWorkbench,
			Status:         store.DiagUnavailable,
			ReasonCode:     "herdr_missing",
			SuggestionCode: sugg,
		}
	}
	if caps.Herdr != store.CapInstalled {
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrWorkbench,
			Status:         store.DiagUnknown,
			ReasonCode:     "herdr_unknown",
			SuggestionCode: "run_check",
		}
	}
	if caps.HerdrVersion != "" && !herdr.VersionAtLeast(caps.HerdrVersion, herdr.MinVersion) {
		sugg := "upgrade_herdr_manual"
		if canOneClickInstall {
			sugg = "upgrade_herdr"
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrWorkbench,
			Status:         store.DiagPartial,
			ReasonCode:     "herdr_too_old",
			SuggestionCode: sugg,
			Params: map[string]string{
				"version":     caps.HerdrVersion,
				"min_version": herdr.MinVersion,
			},
		}
	}
	osNorm, friendlyOS, _, _ := capsPlatform(caps)
	if osNorm != "" && osNorm != "linux" {
		params := map[string]string{"os": friendlyOS}
		if caps.HerdrVersion != "" {
			params["version"] = caps.HerdrVersion
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrWorkbench,
			Status:         store.DiagPartial,
			ReasonCode:     "herdr_non_linux",
			SuggestionCode: "non_linux_agents",
			Params:         params,
		}
	}
	if caps.HerdrVersion != "" {
		return store.HostDiagItem{
			Feature:    DiagFeatureHerdrWorkbench,
			Status:     store.DiagAvailable,
			ReasonCode: "herdr_ready",
			Params:     map[string]string{"version": caps.HerdrVersion},
		}
	}
	return store.HostDiagItem{
		Feature:    DiagFeatureHerdrWorkbench,
		Status:     store.DiagAvailable,
		ReasonCode: "herdr_ready_no_ver",
	}
}

func evalSQLiteConvo(in HostDiagInput) store.HostDiagItem {
	caps := in.Caps
	if isUncheckedCaps(caps) {
		return uncheckedDiagItem(DiagFeatureSQLiteConvo, in.Auth)
	}
	osNorm, friendlyOS, _, distro := capsPlatform(caps)
	if osNorm != "" && osNorm != "linux" {
		return store.HostDiagItem{
			Feature:        DiagFeatureSQLiteConvo,
			Status:         store.DiagUnavailable,
			ReasonCode:     "non_linux",
			SuggestionCode: "non_linux_agents",
			Params:         map[string]string{"os": friendlyOS},
		}
	}
	if caps.ProcStat == store.ProcMissing || caps.ProcStat == store.ProcUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureSQLiteConvo,
			Status:         store.DiagUnavailable,
			ReasonCode:     "proc_stat_unreadable",
			SuggestionCode: "fix_proc_mount",
		}
	}
	if caps.Python3 == "" {
		return store.HostDiagItem{
			Feature:        DiagFeatureSQLiteConvo,
			Status:         store.DiagUnknown,
			ReasonCode:     "legacy_probe",
			SuggestionCode: "run_check",
		}
	}
	if caps.Python3 == store.CapMissing {
		item := store.HostDiagItem{
			Feature:    DiagFeatureSQLiteConvo,
			Status:     store.DiagUnavailable,
			ReasonCode: "python3_missing",
		}
		if cmd := python3InstallCmdFor(distro); cmd != "" {
			item.SuggestionCode = "install_python3_cmd"
			item.Params = map[string]string{"cmd": cmd}
		} else {
			item.SuggestionCode = "install_python3_generic"
		}
		return item
	}
	if caps.Python3 != store.CapInstalled {
		return store.HostDiagItem{
			Feature:        DiagFeatureSQLiteConvo,
			Status:         store.DiagUnknown,
			ReasonCode:     "python3_unknown",
			SuggestionCode: "run_check",
		}
	}
	if caps.Python3SQLite3 == store.CapMissing {
		item := store.HostDiagItem{
			Feature:    DiagFeatureSQLiteConvo,
			Status:     store.DiagUnavailable,
			ReasonCode: "python3_no_sqlite3",
			Params:     map[string]string{},
		}
		if caps.Python3Version != "" {
			item.Params["version"] = caps.Python3Version
		}
		if cmd := python3SQLiteCmdFor(distro); cmd != "" {
			item.SuggestionCode = "install_python3_sqlite3_cmd"
			item.Params["cmd"] = cmd
		} else {
			item.SuggestionCode = "install_python3_sqlite3_generic"
		}
		if len(item.Params) == 0 {
			item.Params = nil
		}
		return item
	}
	if caps.Python3SQLite3 != store.CapInstalled {
		return store.HostDiagItem{
			Feature:        DiagFeatureSQLiteConvo,
			Status:         store.DiagUnknown,
			ReasonCode:     "python3_sqlite3_unknown",
			SuggestionCode: "run_check",
		}
	}
	if caps.Python3Version != "" {
		return store.HostDiagItem{
			Feature:    DiagFeatureSQLiteConvo,
			Status:     store.DiagAvailable,
			ReasonCode: "sqlite_convo_ready",
			Params:     map[string]string{"version": caps.Python3Version},
		}
	}
	return store.HostDiagItem{
		Feature:    DiagFeatureSQLiteConvo,
		Status:     store.DiagAvailable,
		ReasonCode: "sqlite_convo_ready_no_ver",
	}
}

func evalCorraldPush(in HostDiagInput, corraldState string) store.HostDiagItem {
	_, friendlyOS, archNorm, _ := capsPlatform(in.Caps)
	if corraldState == store.CorraldDiagUnsupported {
		params := map[string]string{}
		if friendlyOS != "" {
			params["os"] = friendlyOS
		}
		if archNorm != "" {
			params["arch"] = archNorm
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureCorraldPush,
			Optional:       true,
			Status:         store.DiagNotEnabled,
			ReasonCode:     "corrald_unsupported_platform",
			SuggestionCode: "corrald_fallback_ssh",
			Params:         params,
		}
	}
	if in.Auth == store.AuthAsk || in.CredUnreadable {
		return store.HostDiagItem{
			Feature:        DiagFeatureCorraldPush,
			Optional:       true,
			Status:         store.DiagNotEnabled,
			ReasonCode:     "corrald_needs_saved_cred",
			SuggestionCode: "switch_to_key",
		}
	}
	if in.CorraldAdminDisabled {
		return store.HostDiagItem{
			Feature:        DiagFeatureCorraldPush,
			Optional:       true,
			Status:         store.DiagNotEnabled,
			ReasonCode:     "corrald_admin_disabled",
			SuggestionCode: "corrald_fallback_ssh",
		}
	}
	if corraldState == store.CorraldDiagRunning {
		return store.HostDiagItem{
			Feature:    DiagFeatureCorraldPush,
			Optional:   true,
			Status:     store.DiagAvailable,
			ReasonCode: "corrald_running",
		}
	}
	if !in.CorraldGatewayAvail {
		return store.HostDiagItem{
			Feature:        DiagFeatureCorraldPush,
			Optional:       true,
			Status:         store.DiagNotConfigured,
			ReasonCode:     "corrald_gateway_unavailable",
			SuggestionCode: "corrald_fallback_ssh",
		}
	}
	if corraldState == store.CorraldDiagStopped {
		if in.CorraldUserPaused || in.CorraldRawState == gw.StatePaused {
			return store.HostDiagItem{
				Feature:        DiagFeatureCorraldPush,
				Optional:       true,
				Status:         store.DiagNotEnabled,
				ReasonCode:     "corrald_paused",
				SuggestionCode: "corrald_resume",
			}
		}
		if in.CorraldRawState == gw.StateError || in.CorraldRawState == gw.StateIncompatible {
			return store.HostDiagItem{
				Feature:        DiagFeatureCorraldPush,
				Optional:       true,
				Status:         store.DiagPartial,
				ReasonCode:     "corrald_error",
				SuggestionCode: "corrald_retry",
			}
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureCorraldPush,
			Optional:       true,
			Status:         store.DiagNotEnabled,
			ReasonCode:     "corrald_stopped",
			SuggestionCode: "corrald_start_or_connect",
		}
	}
	return store.HostDiagItem{
		Feature:        DiagFeatureCorraldPush,
		Optional:       true,
		Status:         store.DiagNotEnabled,
		ReasonCode:     "corrald_not_installed",
		SuggestionCode: "corrald_install",
	}
}

func evalHerdrInstall(in HostDiagInput) store.HostDiagItem {
	caps := in.Caps
	if caps != nil && caps.Herdr == store.CapInstalled {
		if caps.HerdrVersion == "" || herdr.VersionAtLeast(caps.HerdrVersion, herdr.MinVersion) {
			if caps.HerdrVersion != "" {
				return store.HostDiagItem{
					Feature:    DiagFeatureHerdrInstall,
					Optional:   true,
					Status:     store.DiagNotNeeded,
					ReasonCode: "herdr_already_installed",
					Params:     map[string]string{"version": caps.HerdrVersion},
				}
			}
			return store.HostDiagItem{
				Feature:    DiagFeatureHerdrInstall,
				Optional:   true,
				Status:     store.DiagNotNeeded,
				ReasonCode: "herdr_already_installed_no_ver",
			}
		}
	}
	if in.HerdrDist == nil {
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrInstall,
			Optional:       true,
			Status:         store.DiagNotConfigured,
			ReasonCode:     "herdr_dist_unavailable",
			SuggestionCode: "herdr_dist_admin",
		}
	}
	osNorm, friendlyOS, archNorm, _ := capsPlatform(caps)
	if caps == nil || osNorm == "" || archNorm == "" {
		item := uncheckedDiagItem(DiagFeatureHerdrInstall, in.Auth)
		item.Optional = true
		return item
	}
	if _, ok := in.HerdrDist.Binary(osNorm, archNorm); ok {
		sugg := ""
		params := map[string]string{"os": friendlyOS, "arch": archNorm}
		if caps.Herdr == store.CapMissing {
			sugg = "herdr_install_ready_action"
		} else if caps.Herdr == store.CapInstalled && caps.HerdrVersion != "" && !herdr.VersionAtLeast(caps.HerdrVersion, herdr.MinVersion) {
			sugg = "upgrade_herdr"
			params["min_version"] = herdr.MinVersion
		}
		return store.HostDiagItem{
			Feature:        DiagFeatureHerdrInstall,
			Optional:       true,
			Status:         store.DiagAvailable,
			ReasonCode:     "herdr_install_supported",
			SuggestionCode: sugg,
			Params:         params,
		}
	}
	return store.HostDiagItem{
		Feature:        DiagFeatureHerdrInstall,
		Optional:       true,
		Status:         store.DiagNotConfigured,
		ReasonCode:     "herdr_install_unsupported",
		SuggestionCode: "herdr_install_manual",
		Params:         map[string]string{"os": friendlyOS, "arch": archNorm},
	}
}

func evalPrimaryIssue(in HostDiagInput) *store.HostDiagIssue {
	caps := in.Caps
	if isUncheckedCaps(caps) {
		if in.Auth == store.AuthAsk {
			return &store.HostDiagIssue{Code: "auth_ask_unchecked"}
		}
		return &store.HostDiagIssue{Code: "not_checked"}
	}
	osNorm, friendlyOS, _, _ := capsPlatform(caps)
	if osNorm != "" && osNorm != "linux" {
		return &store.HostDiagIssue{
			Code:   "non_linux",
			Params: map[string]string{"os": friendlyOS},
		}
	}
	if caps.ProcStat == store.ProcMissing || caps.ProcStat == store.ProcUnreadable {
		return &store.HostDiagIssue{Code: "proc_stat_unreadable"}
	}
	if caps.ProcEnviron == store.ProcUnreadable {
		return &store.HostDiagIssue{Code: "proc_environ_unreadable"}
	}
	if caps.Herdr == store.CapMissing && caps.Tmux == store.CapMissing {
		return &store.HostDiagIssue{Code: "agents_no_mux"}
	}
	if caps.Herdr != store.CapInstalled && caps.Tmux == store.CapInstalled {
		if ok30, parsed := tmuxVersionAtLeast(caps.TmuxVersion, 3, 0); parsed && !ok30 {
			return &store.HostDiagIssue{
				Code: "tmux_too_old",
				Params: map[string]string{
					"version":     caps.TmuxVersion,
					"min_version": MinTmuxVersion,
				},
			}
		}
	}
	if caps.Python3 == store.CapMissing {
		return &store.HostDiagIssue{Code: "python3_missing"}
	}
	if caps.Python3 == store.CapInstalled && caps.Python3SQLite3 == store.CapMissing {
		return &store.HostDiagIssue{Code: "python3_no_sqlite3"}
	}
	return nil
}

func (s *Server) buildHostDiagnostics(h *store.Host, cs store.CorraldHostSummary, hasCorraldRow bool) *store.HostDiagnostics {
	rawState := ""
	userPaused := false
	if hasCorraldRow {
		rawState = cs.State
		userPaused = cs.UserPaused
	}
	return EvaluateHostDiagnostics(HostDiagInput{
		Auth:                 h.Auth,
		CredUnreadable:       h.CredentialUnreadable,
		TmuxSocket:           h.TmuxSocket,
		Caps:                 h.Capabilities,
		CorraldGatewayAvail:  s.corrald != nil && s.corrald.Available(),
		CorraldAdminDisabled: s.corraldAdminDisabled(),
		CorraldRawState:      rawState,
		CorraldUserPaused:    userPaused,
		HerdrDist:            s.herdrDist,
	})
}

// POST /api/hosts/{id}/probe performs a read-only capability probe for a saved
// host, caches the result, and returns the updated host with diagnostics.
// Rate-limited per user like POST /api/hosts/test.
func (s *Server) apiProbeHost(w http.ResponseWriter, r *http.Request) {
	if !s.hostCheckAllowed(w, r) {
		return
	}
	h, ok := s.ownedHost(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	u := currentUser(r)

	// Fast path: reuse an already-authenticated open terminal SSH connection
	// for this host if its config still matches (also works for ask-password
	// hosts while connected).
	cfg := hostConfig(h)
	triedOpenSession := false
	for _, rs := range s.terms.Running(u.ID, h.ID) {
		if baseHostConfig(rs.HostConfig) == cfg && rs.Client() != nil {
			triedOpenSession = true
			startedAt := time.Now()
			caps := probeHostCapabilities(ctx, rs.Client(), startedAt.Unix(), h.TmuxSocket)
			if caps != nil && !isUncheckedCaps(caps) {
				s.maybeCacheHostCapabilities(ctx, u.ID, h.ID, h, caps, startedAt)
				refreshed, err := s.store.Host(ctx, u.ID, h.ID)
				if err != nil {
					refreshed = h
					refreshed.Capabilities = caps
				}
				s.enrichHosts(ctx, u.ID, refreshed)
				s.audit(r, "host.probe", hostTarget(h), map[string]any{"host": h.ID, "ok": true, "reused": true})
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":           true,
					"host":         refreshed,
					"capabilities": refreshed.Capabilities,
					"diagnostics":  refreshed.Diagnostics,
				})
				return
			}
			break
		}
	}

	if h.Auth == store.AuthAsk {
		if triedOpenSession {
			refreshed, rerr := s.store.Host(ctx, u.ID, h.ID)
			if rerr != nil {
				refreshed = h
			}
			s.enrichHosts(ctx, u.ID, refreshed)
			c := hostCheck{OK: false, Stage: "probe", Reason: "failed", Host: refreshed, Diagnostics: refreshed.Diagnostics}
			s.audit(r, "host.probe", hostTarget(h), checkDetail(h.ID, c))
			writeJSON(w, http.StatusOK, c)
			return
		}
		writeError(w, http.StatusConflict, "ask_auth_requires_session", "open a terminal session or switch to key authentication to check this host")
		return
	}

	t := sshx.Target{Address: h.Address, Port: h.Port, User: h.Username}
	switch h.Auth {
	case store.AuthKey, store.AuthPassword:
		if h.CredentialID == nil {
			writeError(w, http.StatusConflict, "credential_missing", "this host has no saved credential; edit the host")
			return
		}
		_, sec, err := s.openCredential(ctx, u.ID, *h.CredentialID)
		if err != nil {
			if errors.Is(err, vault.ErrDecrypt) {
				writeError(w, http.StatusConflict, "credential_unreadable", "stored credential cannot be decrypted; please re-enter it")
				return
			}
			s.internalError(w, r, err)
			return
		}
		if h.Auth == store.AuthKey {
			t.PrivateKey, t.Passphrase = []byte(sec.PrivateKey), []byte(sec.Passphrase)
		} else {
			t.Password = sec.Password
		}
	default:
		writeError(w, http.StatusConflict, "credential_missing", "this host has no saved credential; edit the host")
		return
	}

	var pinned *store.HostKey
	k, err := checkHostKey(s, ctx, u.ID, h.ID)
	switch {
	case err == nil:
		pinned = k
	case !errors.Is(err, store.ErrNotFound):
		s.internalError(w, r, err)
		return
	}
	t.Verify = func(seen *sshx.Pinned) error {
		if pinned != nil && !bytesEqual(pinned.KeyData, seen.KeyData) {
			return &sshx.HostKeyChangedError{Expected: pinned.Fingerprint, Got: seen.Fingerprint}
		}
		return nil
	}

	c, err := s.checkDial(ctx, h, t)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "please sign in")
		return
	}
	if c.OK && c.Capabilities != nil && !isUncheckedCaps(c.Capabilities) {
		s.maybeCacheHostCapabilities(ctx, u.ID, h.ID, h, c.Capabilities, c.probeStartedAt)
	} else if c.OK {
		c.OK = false
		c.Stage = "probe"
		c.Reason = "failed"
		c.Capabilities = nil
	}
	refreshed, rerr := s.store.Host(ctx, u.ID, h.ID)
	if rerr != nil {
		refreshed = h
		if c.OK && c.Capabilities != nil {
			refreshed.Capabilities = c.Capabilities
		}
	}
	s.enrichHosts(ctx, u.ID, refreshed)
	c.Host = refreshed
	c.Diagnostics = refreshed.Diagnostics
	s.audit(r, "host.probe", hostTarget(h), checkDetail(h.ID, c))
	writeJSON(w, http.StatusOK, c)
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
