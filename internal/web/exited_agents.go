package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
)

const (
	// exitedAgentMaxPerHost caps retained exited-agent records per (owner, host).
	// When exceeded, the oldest seen records are evicted first, then oldest unseen.
	exitedAgentMaxPerHost = 50

	// exitedAgentSeenTTL is how long seen (and normal) exit records remain visible
	// before automatic expiration.
	exitedAgentSeenTTL = 24 * time.Hour

	// exitedAgentUnseenAbnormalTTL is how long unseen abnormal (or explicitly
	// marked-unread) exit records remain retained before automatic expiration.
	exitedAgentUnseenAbnormalTTL = 7 * 24 * time.Hour

	// exitedPendingEventMaxPerSession caps unmatched early exit events waiting
	// for a snapshot so short-lived panes that never appear in a snapshot cannot
	// accumulate unboundedly.
	exitedPendingEventMaxPerSession = 64

	// exitedPendingEventTTL bounds how long an unmatched early exit event is kept.
	exitedPendingEventTTL = 60 * time.Second

	// exitedAgentPruneInterval controls periodic background SQLite cleanup of
	// expired exited-agent records.
	exitedAgentPruneInterval = time.Hour

	// exitedInstMACPurpose is the vault MAC domain for opaque exited-agent instance IDs.
	exitedInstMACPurpose = "exited-agent-inst-v2"

	// exitedPendingInferTimeout bounds how long an inferred close-callback exit
	// waits for a delayed remote exit token file before finalizing as exit_unknown.
	exitedPendingInferTimeout = 10 * time.Minute

	// exitedPendingMaxAge bounds how long an unconsumed pending launch stays in DB
	// since its last observed activity (N14).
	exitedPendingMaxAge = 24 * time.Hour

	// exitedEvictedTombstoneMaxPerHost caps per-(owner, host) evicted/expired
	// instance tombstones so repeated herdr/tmux snapshots cannot resurrect
	// evicted records (R3-7).
	exitedEvictedTombstoneMaxPerHost = 512

	// Exit metadata confidence tiers (higher always wins when merging for the same instance).
	exitConfInferred = 1 // pane disappeared / returned to shell / event without code or signal
	exitConfReason   = 2 // explicit fatal text reason without numeric code or signal
	exitConfExplicit = 3 // explicit exit code (0 or non-zero) or signal
)

var (
	exitedNowFn        = time.Now
	exitedTokenRE      = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,64}$`)
	exitedInstanceIDRE = regexp.MustCompile(`^[a-zA-Z0-9_.:%#-]{1,160}$`)

	// exitedPendingTouchInterval throttles DB updates to exited_pending_launches.last_seen_at.
	exitedPendingTouchInterval = 15 * time.Minute
)

func exitedNow() time.Time {
	if exitedNowFn != nil {
		return exitedNowFn()
	}
	return time.Now()
}

func newExitToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("c%x", time.Now().UnixNano())
	}
	return "c" + hex.EncodeToString(b[:])
}

func validExitInstanceID(id string) bool {
	return id != "" && len(id) <= 160 && exitedInstanceIDRE.MatchString(id)
}

// exitedAgentInstanceID derives a deterministic, opaque, URL-safe, server-scoped
// instance ID ("inst_<24-hex>") from the agent's process identity:
// (ownerID, hostID, backend, serverKey, stablePaneID, procKey).
//
//   - tmux:  serverKey = "<server_pid>:<server_start_time>" (or "<server_pid>"),
//     stablePaneID = "<pane_id>" ("%N"),
//     procKey = "proc:<agent_pid>:<agent_proc_start>" (fallback "pane:<pane_pid>:<pane_start>"
//     or "pane:<pane_pid>" when only launch pane info is available).
//   - herdr: serverKey = herdr server key,
//     stablePaneID = "term:<terminal_id>" (or "pane:<pane_id>"),
//     procKey = "proc:<pid>:<start>" (from /proc locate when available) ->
//     "sess:<agent>:<session>" -> "agent:<agent>" fallback.
//
// Identical physical processes always yield the exact same instance ID across
// multiple watchers, pane moves, and gateway restarts; a new agent process in
// the same pane naturally produces a distinct ID without launchSeq counters.
func exitedAgentInstanceID(s *Server, ownerID, hostID int64, backend, serverKey, stablePaneID, procKey string) string {
	canonical := fmt.Sprintf("v2\x00%d\x00%d\x00%s\x00%s\x00%s\x00%s",
		ownerID, hostID, backend, serverKey, stablePaneID, procKey)
	var tag []byte
	if s != nil && s.vault != nil {
		if signed, err := s.vault.SignMAC(exitedInstMACPurpose, []byte(canonical)); err == nil && len(signed) >= 12 {
			tag = signed
		}
	}
	if len(tag) < 12 {
		mac := hmac.New(sha256.New, []byte(exitedInstMACPurpose))
		_, _ = mac.Write([]byte(canonical))
		tag = mac.Sum(nil)
	}
	return "inst_" + hex.EncodeToString(tag[:12])
}

func tmuxServerIdentityKey(serverPID, serverStart string) string {
	if serverPID == "" {
		return ""
	}
	if serverStart != "" {
		return serverPID + ":" + serverStart
	}
	return serverPID
}

func tmuxProcIdentityKey(agentPID, agentStart, panePID, paneStart int64) string {
	if agentPID > 0 && agentStart > 0 {
		return fmt.Sprintf("proc:%d:%d", agentPID, agentStart)
	}
	if panePID > 0 && paneStart > 0 {
		return fmt.Sprintf("proc:%d:%d", panePID, paneStart)
	}
	if agentPID > 0 {
		return fmt.Sprintf("pid:%d", agentPID)
	}
	if panePID > 0 {
		return fmt.Sprintf("pid:%d", panePID)
	}
	return "unknown"
}

func herdrProcIdentityKey(procPID, procStart int64, agent, agentSession string) string {
	if procPID > 0 && procStart > 0 {
		return fmt.Sprintf("proc:%d:%d", procPID, procStart)
	}
	if sid := normalizeSessionID(agentSession); sid != "" {
		return "sess:" + agent + ":" + sid
	}
	return "agent:" + agent
}

func posixSignalName(sig int) string {
	switch sig {
	case 1:
		return "SIGHUP"
	case 2:
		return "SIGINT"
	case 3:
		return "SIGQUIT"
	case 4:
		return "SIGILL"
	case 5:
		return "SIGTRAP"
	case 6:
		return "SIGABRT"
	case 7:
		return "SIGBUS"
	case 8:
		return "SIGFPE"
	case 9:
		return "SIGKILL"
	case 11:
		return "SIGSEGV"
	case 13:
		return "SIGPIPE"
	case 14:
		return "SIGALRM"
	case 15:
		return "SIGTERM"
	default:
		return ""
	}
}

// classifyAgentExitDetailed classifies an agent exit with confidence tier:
//   - explicit signal (non-empty, != "0") -> abnormal ("exit_signal:<SIG>"), exitConfExplicit
//   - explicit non-zero exit code -> abnormal ("exit_code:<N>"), exitConfExplicit
//   - explicit exit code 0 -> normal (""), exitConfExplicit
//   - explicit fatal reason -> abnormal ("crash"), exitConfReason
//   - missing code, signal, and fatal reason -> exited with unknown code, NOT abnormal
//     (no alert, per pivot-v2 §2.4 & pivot-v9 §1).
func classifyAgentExitDetailed(code *int, signal, reason string, wasActive bool) (abnormal bool, failKind string, conf int) {
	sig := strings.TrimSpace(signal)
	if sig != "" && sig != "0" {
		if n, err := strconv.Atoi(sig); err == nil && n > 0 {
			if name := posixSignalName(n); name != "" {
				sig = name
			}
		}
		if len(sig) > 32 {
			sig = sig[:32]
		}
		return true, "exit_signal:" + sig, exitConfExplicit
	}
	if code != nil {
		if *code != 0 {
			return true, fmt.Sprintf("exit_code:%d", *code), exitConfExplicit
		}
		return false, "", exitConfExplicit
	}
	low := strings.ToLower(strings.TrimSpace(reason))
	if low != "" && (strings.Contains(low, "crash") || strings.Contains(low, "panic") ||
		strings.Contains(low, "kill") || strings.Contains(low, "signal") ||
		strings.Contains(low, "oom") || strings.Contains(low, "error") || strings.Contains(low, "abort")) {
		return true, "crash", exitConfReason
	}
	if wasActive {
		return false, "exit_unknown", exitConfInferred
	}
	return false, "", exitConfInferred
}

// tmuxExitFileRecord represents one exit-status record written by a pane-level
// tmux pane-died hook into ${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits/<token>.
// ExitCode and Signal are populated strictly from tmux's #{pane_dead_status}
// and #{pane_dead_signal}; 128+N exit codes are never guessed as signals.
type tmuxExitFileRecord struct {
	Token       string
	ServerPID   string
	ServerStart string
	PaneID      string
	PanePID     int64
	ExitCode    *int
	Signal      string
	UnixSec     int64
}

func quoteShellFixed(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func sanitizeExitTokens(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if !exitedTokenRE.MatchString(tok) {
			continue
		}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	sort.Strings(out)
	return out
}

// tmuxReadExitTokensSnippet returns a POSIX sh snippet reading ONLY readTokens
// (both v9 wrapper files + live /proc/<cpid> probes and legacy v2 exit files),
// deleting ONLY deleteTokens, and pruning 7-day stale orphaned diagnostic files.
func tmuxReadExitTokensSnippet(readTokens, deleteTokens []string) string {
	return wrapperReadAndProbeTokensSnippet(readTokens, deleteTokens)
}

// tmuxCheckLiveAndReadExitTokensCommand builds a single read-only SSH command
// run in onSessionBeforeClose (before the SSH transport closes on StateExited):
//   - Lists ALL panes on the tmux server (`list-panes -a`) with \x1f separators
//     so neither a client detach nor a cross-session pane move is mistaken for
//     an exit.
//   - Reads ONLY readTokens (never deleting before SQLite persistence succeeds).
//   - Deletes ONLY deleteTokens (already persisted).
func tmuxCheckLiveAndReadExitTokensCommand(sock, sid string, readTokens, deleteTokens []string) string {
	var rSpecs, dSpecs []wrapperTokenSpec
	for _, tok := range readTokens {
		rSpecs = append(rSpecs, wrapperTokenSpec{Token: tok})
	}
	for _, tok := range deleteTokens {
		dSpecs = append(dSpecs, wrapperTokenSpec{Token: tok})
	}
	return tmuxCheckLiveAndReadExitTokenSpecsCommand(sock, sid, rSpecs, dSpecs, nil)
}

func tmuxCheckLiveAndReadExitTokenSpecsCommand(sock, sid string, readSpecs, deleteSpecs []wrapperTokenSpec, keepTokens []string) string {
	return tmuxCheckLiveAndReadExitTokenSpecsCommandWithCleanup(sock, sid, readSpecs, deleteSpecs, keepTokens, true)
}

func tmuxCheckLiveAndReadExitTokenSpecsCommandWithCleanup(sock, sid string, readSpecs, deleteSpecs []wrapperTokenSpec, keepTokens []string, allowOrphanCleanup bool) string {
	sock = sanitizeTmuxSocketArg(sock)
	var b strings.Builder
	b.WriteString(agentExtraPathSh)
	b.WriteString("\nexport PATH\nunset TMUX TMUX_PANE\ntsock=")
	b.WriteString(quoteShellFixed(sock))
	b.WriteByte('\n')
	b.WriteString(tmuxCmdHelperSh)
	b.WriteByte('\n')
	b.WriteString("_corral_us=$(printf '\\037')\n")
	b.WriteString("_corral_lp=\"\"\n")
	b.WriteString("_corral_lp_rc=0\n")
	b.WriteString("_corral_lp=$(tcmd list-panes -a -F \"#{pane_id}${_corral_us}#{pane_dead}${_corral_us}#{pane_dead_status}${_corral_us}#{pane_dead_signal}${_corral_us}#{pane_pid}${_corral_us}#{session_id}\" 2>&1) || _corral_lp_rc=$?\n")
	b.WriteString("if [ \"$_corral_lp_rc\" -eq 0 ]; then\n")
	b.WriteString("  printf 'tmuxlive_ok=1\\0'\n")
	b.WriteString("  _corral_srv=$(tcmd display-message -p '#{pid}:#{start_time}' 2>/dev/null || true)\n")
	b.WriteString("  [ -n \"$_corral_srv\" ] && printf 'tmuxlive_srv=%s\\0' \"$_corral_srv\"\n")
	b.WriteString("  [ -n \"$_corral_lp\" ] && printf 'tmuxlive=%s\\0' \"$_corral_lp\"\n")
	b.WriteString("elif [ \"$_corral_lp_rc\" -eq 1 ]; then\n")
	b.WriteString("  case \"$_corral_lp\" in\n")
	b.WriteString("    *\"no server running\"*|*\"error connecting to \"*\"(No such file or directory)\"*|*\"error connecting to \"*\"(Connection refused)\"*)\n")
	b.WriteString("      printf 'tmuxlive_ok=1\\0'\n")
	b.WriteString("      ;;\n")
	b.WriteString("    *)\n")
	if sid != "" && tmuxSessionIDRE.MatchString(sid) {
		b.WriteString("      _corral_ls_rc=0\n")
		b.WriteString("      _corral_ls=$(tcmd list-sessions -F '#{session_id}' 2>/dev/null) || _corral_ls_rc=$?\n")
		b.WriteString("      if [ \"$_corral_ls_rc\" -eq 0 ] && ! printf '%s\\n' \"$_corral_ls\" | grep -qxF -- ")
		b.WriteString(quoteShellFixed(sid))
		b.WriteString("; then\n")
		b.WriteString("        printf 'tmuxlive_ok=1\\0'\n")
		b.WriteString("        _corral_srv=$(tcmd display-message -p '#{pid}:#{start_time}' 2>/dev/null || true)\n")
		b.WriteString("        [ -n \"$_corral_srv\" ] && printf 'tmuxlive_srv=%s\\0' \"$_corral_srv\"\n")
		b.WriteString("      fi\n")
	} else {
		b.WriteString("      :\n")
	}
	b.WriteString("      ;;\n")
	b.WriteString("  esac\n")
	b.WriteString("fi\n")
	if sn := wrapperReadAndProbeTokenSpecsSnippetWithCleanup(readSpecs, deleteSpecs, keepTokens, allowOrphanCleanup); sn != "" {
		b.WriteString(sn)
		b.WriteByte('\n')
	}
	return "/bin/sh -c " + quoteShellFixed(b.String())
}

// tmuxDeleteExitTokensCommand deletes ONLY the specified persisted exit token files.
func tmuxDeleteExitTokensCommand(deleteTokens []string) string {
	var dSpecs []wrapperTokenSpec
	for _, tok := range deleteTokens {
		dSpecs = append(dSpecs, wrapperTokenSpec{Token: tok})
	}
	return tmuxDeleteExitTokenSpecsCommand(dSpecs, nil)
}

func tmuxDeleteExitTokenSpecsCommand(deleteSpecs []wrapperTokenSpec, keepTokens []string) string {
	dels := sanitizeWrapperTokenSpecs(deleteSpecs)
	if len(dels) == 0 {
		return ""
	}
	// Delete-only commands never run 7-day orphan pruning (Review P1-9).
	sn := wrapperReadAndProbeTokenSpecsSnippetWithCleanup(nil, dels, keepTokens, false)
	return "/bin/sh -c " + quoteShellFixed(sn)
}

func parseTmuxExitFiles(raw string) []tmuxExitFileRecord {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []tmuxExitFileRecord
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 4 || f[0] != "v2" {
			continue
		}
		// Supported v2 formats:
		//  - New: v2 <tok> <srv_pid> <srv_start> <pane_id> <pane_pid> status=<N> signal=<M> ts=<T>
		//  - Old: v2 <tok> <srv_pid> <pane_id> status=<N> signal=<M> ts=<T>
		tok, srvPID := f[1], f[2]
		if !exitedTokenRE.MatchString(tok) {
			continue
		}
		if srvPID != "" && srvPID != "-" {
			if _, err := strconv.ParseInt(srvPID, 10, 64); err != nil {
				continue
			}
		} else {
			srvPID = ""
		}
		var srvStart, paneID string
		var panePID int64
		kvIdx := 4
		if tmuxPane.MatchString(f[3]) {
			paneID = f[3]
			kvIdx = 4
		} else if len(f) >= 6 && tmuxPane.MatchString(f[4]) {
			if f[3] != "" && f[3] != "-" {
				if _, err := strconv.ParseInt(f[3], 10, 64); err != nil {
					continue
				}
				srvStart = f[3]
			}
			paneID = f[4]
			if !strings.Contains(f[5], "=") {
				panePID, _ = strconv.ParseInt(f[5], 10, 64)
				kvIdx = 6
			} else {
				kvIdx = 5
			}
		} else {
			continue
		}
		var exitCode *int
		var sig string
		var ts int64
		for _, kv := range f[kvIdx:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			switch k {
			case "status":
				if v != "" {
					if ec, err := strconv.Atoi(v); err == nil && ec >= 0 && ec <= 255 {
						c := ec
						exitCode = &c
					}
				}
			case "signal":
				if v != "" && v != "0" {
					if n, err := strconv.Atoi(v); err == nil && n > 0 {
						if name := posixSignalName(n); name != "" {
							sig = name
						} else {
							sig = strconv.Itoa(n)
						}
					} else if len(v) <= 32 {
						sig = v
					}
				}
			case "ts":
				ts, _ = strconv.ParseInt(v, 10, 64)
			}
		}
		out = append(out, tmuxExitFileRecord{
			Token:       tok,
			ServerPID:   srvPID,
			ServerStart: srvStart,
			PaneID:      paneID,
			PanePID:     panePID,
			ExitCode:    exitCode,
			Signal:      sig,
			UnixSec:     ts,
		})
	}
	return out
}

// tmuxLivePaneCheck parses the \x1f-delimited tmuxlive= output from
// tmuxCheckLiveAndReadExitTokensCommand without collapsing empty fields.
type tmuxLivePaneCheck struct {
	PaneID     string
	Dead       bool
	DeadStatus *int
	DeadSignal string
	PanePID    int64
	SessionID  string
}

func parseTmuxLiveCheck(raw string) map[string]tmuxLivePaneCheck {
	out := map[string]tmuxLivePaneCheck{}
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		// tmux 3.x octal-escapes control byte 0x1f as \037 in list-panes -F output;
		// normalize \037 to \x1f before splitting so empty fields never collapse.
		f := strings.Split(strings.ReplaceAll(line, `\037`, "\x1f"), "\x1f")
		if len(f) < 2 || !tmuxPane.MatchString(f[0]) {
			continue
		}
		rec := tmuxLivePaneCheck{
			PaneID: f[0],
			Dead:   f[1] == "1",
		}
		if rec.Dead {
			if len(f) >= 3 && f[2] != "" && f[2] != "-" {
				if ec, err := strconv.Atoi(f[2]); err == nil && ec >= 0 && ec <= 255 {
					c := ec
					rec.DeadStatus = &c
				}
			}
			if len(f) >= 4 && f[3] != "" && f[3] != "0" && f[3] != "-" {
				if n, err := strconv.Atoi(f[3]); err == nil && n > 0 {
					if name := posixSignalName(n); name != "" {
						rec.DeadSignal = name
					} else {
						rec.DeadSignal = strconv.Itoa(n)
					}
				}
			}
		}
		if len(f) >= 5 && f[4] != "" {
			rec.PanePID, _ = strconv.ParseInt(f[4], 10, 64)
		}
		if len(f) >= 6 && tmuxSessionIDRE.MatchString(f[5]) {
			rec.SessionID = f[5]
		}
		out[rec.PaneID] = rec
	}
	return out
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneExitedAgent(r store.ExitedAgent) store.ExitedAgent {
	r.ExitCode = cloneIntPtr(r.ExitCode)
	r.PaneIndex = cloneIntPtr(r.PaneIndex)
	return r
}

func exitedRecordStatus(r store.ExitedAgent) string {
	if !r.Seen {
		return herdr.StatusDone
	}
	return herdr.StatusIdle
}

func normalizeExitUnknownReason(r store.ExitedAgent) string {
	if r.ExitAbnormal || r.ExitCode != nil || r.ExitSignal != "" {
		return ""
	}
	switch r.Source {
	case "wrapper:path_q_unknown":
		return "fast_exit"
	case "wrapper:forwarder_unknown":
		return "npm_launcher"
	case "wrapper:unverified_unknown":
		return "unverified_body"
	case "wrapper:survivors_unknown":
		return "survivors"
	case "wrapper:invalidated_unknown":
		return "wrapper_invalidated"
	}
	switch strings.TrimSpace(r.ExitReason) {
	case "fast_exit", "npm_launcher", "unverified_body", "survivors", "wrapper_invalidated", "unknown":
		return strings.TrimSpace(r.ExitReason)
	}
	return ""
}

func exitedRecordToHerdrAgent(r store.ExitedAgent) herdrAgent {
	thread, bare := codexTitleParts(r.Agent, r.Title, r.Cwd)
	if isAgyAgent(r.Agent) {
		agThread, agBare := agyTitleParts(r.Agent, r.Title, r.Cwd)
		if agThread != "" && thread == "" {
			thread = agThread
		}
		if agBare {
			bare = true
		}
	}
	if r.ThreadTitle != "" {
		thread = r.ThreadTitle
	}
	ag := herdrAgent{
		PaneID:            r.PaneID,
		PaneIndex:         cloneIntPtr(r.PaneIndex),
		InstanceID:        r.InstanceID,
		Agent:             r.Agent,
		Name:              r.Name,
		Status:            exitedRecordStatus(r),
		Title:             r.Title,
		ThreadTitle:       truncate(thread, 120),
		BareTitle:         bare,
		Cwd:               r.Cwd,
		Session:           r.AgentSession,
		Since:             r.ExitedAt,
		Round:             r.Round,
		TurnMark:          "exit:" + r.InstanceID,
		TerminalID:        r.TerminalID,
		Exited:            true,
		ExitCode:          cloneIntPtr(r.ExitCode),
		ExitSignal:        r.ExitSignal,
		ExitReason:        r.ExitReason,
		ExitUnknownReason: normalizeExitUnknownReason(r),
		ExitAbnormal:      r.ExitAbnormal,
	}
	if r.ExitAbnormal {
		if r.FailKind == "launch_failed" && r.ExitReason != "" {
			ag.Failed = "launch_failed:" + r.ExitReason
		} else if r.FailKind != "" {
			ag.Failed = r.FailKind
		} else {
			ag.Failed = "exit_unknown"
		}
	}
	return ag
}

func isForeignKeyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "foreign key")
}

// exitedAgentManager manages bounded, monotonically merged, SQLite-persisted
// exited-agent records keyed by (ownerID, hostID, instanceID).
type exitedAgentManager struct {
	mu          sync.Mutex
	writeMu     sync.Mutex // serializes SQLite mutations so concurrent recordExit calls never write out of order
	s           *Server
	loaded      map[int64]bool                                    // ownerID -> loaded from SQLite
	records     map[int64]map[int64]map[string]*store.ExitedAgent // ownerID -> hostID -> instanceID -> record
	unpersisted map[int64]map[int64]map[string]bool               // ownerID -> hostID -> instanceID -> SQLite write still pending (R3-3)
	evicted     map[int64]map[int64]map[string]int64              // ownerID -> hostID -> instanceID -> evictedAtMs tombstones (R3-7)
	stateGen    uint64                                            // monotonic generation bumped on any record/seen/unread/evict mutation (#6)
	onEvict     func(ownerID, hostID int64, evicted []string)
	stopCh      chan struct{}
	stopOnce    sync.Once
	wg          sync.WaitGroup
}

func (m *exitedAgentManager) currentStateGen() uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	g := m.stateGen
	m.mu.Unlock()
	return g
}

func (m *exitedAgentManager) isUnpersistedLocked(ownerID, hostID int64, instID string) bool {
	return m.unpersisted[ownerID][hostID][instID]
}

func (m *exitedAgentManager) setUnpersistedLocked(ownerID, hostID int64, instID string, v bool) {
	if !v {
		if hm := m.unpersisted[ownerID][hostID]; hm != nil {
			delete(hm, instID)
			if len(hm) == 0 {
				delete(m.unpersisted[ownerID], hostID)
			}
			if len(m.unpersisted[ownerID]) == 0 {
				delete(m.unpersisted, ownerID)
			}
		}
		return
	}
	if m.unpersisted == nil {
		m.unpersisted = map[int64]map[int64]map[string]bool{}
	}
	if m.unpersisted[ownerID] == nil {
		m.unpersisted[ownerID] = map[int64]map[string]bool{}
	}
	if m.unpersisted[ownerID][hostID] == nil {
		m.unpersisted[ownerID][hostID] = map[string]bool{}
	}
	m.unpersisted[ownerID][hostID][instID] = true
}

func (m *exitedAgentManager) markEvictedLocked(ownerID, hostID int64, instID string, nowMs int64) {
	if instID == "" {
		return
	}
	if m.evicted == nil {
		m.evicted = map[int64]map[int64]map[string]int64{}
	}
	if m.evicted[ownerID] == nil {
		m.evicted[ownerID] = map[int64]map[string]int64{}
	}
	em := m.evicted[ownerID][hostID]
	if em == nil {
		em = map[string]int64{}
		m.evicted[ownerID][hostID] = em
	}
	em[instID] = nowMs
	if len(em) > exitedEvictedTombstoneMaxPerHost {
		type kv struct {
			id string
			at int64
		}
		all := make([]kv, 0, len(em))
		for id, at := range em {
			all = append(all, kv{id: id, at: at})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].at != all[j].at {
				return all[i].at < all[j].at
			}
			return all[i].id < all[j].id
		})
		for i := 0; i < len(all)-exitedEvictedTombstoneMaxPerHost; i++ {
			delete(em, all[i].id)
		}
	}
}

func (m *exitedAgentManager) isEvictedLocked(ownerID, hostID int64, instID string) bool {
	return m.evicted[ownerID][hostID][instID] > 0
}

func (m *exitedAgentManager) isEvicted(ownerID, hostID int64, instID string) bool {
	if m == nil || instID == "" || ownerID <= 0 || hostID <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isEvictedLocked(ownerID, hostID, instID)
}

func (m *exitedAgentManager) startPruner() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.stopCh != nil {
		m.mu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	m.stopCh = stopCh
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.pruneAllExpired(context.Background())
		t := time.NewTicker(exitedAgentPruneInterval)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-t.C:
				m.pruneAllExpired(context.Background())
			}
		}
	}()
}

func (m *exitedAgentManager) shutdown() {
	if m == nil {
		return
	}
	m.mu.Lock()
	stopCh := m.stopCh
	m.mu.Unlock()
	if stopCh == nil {
		return
	}
	m.stopOnce.Do(func() { close(stopCh) })
	m.wg.Wait()
}

func (m *exitedAgentManager) ensureLoadedLocked(ctx context.Context, ownerID int64, nowMs int64) bool {
	if m.records == nil {
		m.records = map[int64]map[int64]map[string]*store.ExitedAgent{}
	}
	if m.loaded == nil {
		m.loaded = map[int64]bool{}
	}
	if m.loaded[ownerID] {
		return true
	}
	if m.s == nil || m.s.store == nil || ownerID <= 0 {
		m.loaded[ownerID] = true
		return true
	}
	// Detach from request cancellation so a single aborted browser navigation
	// does not fail the initial SQLite load; on genuine DB error leave loaded=false
	// so the next call retries.
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	qctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	rows, err := m.s.store.ListExitedAgents(qctx, ownerID, nowMs)
	cancel()
	if err != nil {
		if m.s.log != nil {
			m.s.log.Warn("exited agents load failed", "owner", ownerID, "err", err)
		}
		return false
	}
	byHost := m.records[ownerID]
	if byHost == nil {
		byHost = map[int64]map[string]*store.ExitedAgent{}
		m.records[ownerID] = byHost
	}
	for _, r := range rows {
		rc := cloneExitedAgent(r)
		if byHost[rc.HostID] == nil {
			byHost[rc.HostID] = map[string]*store.ExitedAgent{}
		}
		if _, exists := byHost[rc.HostID][rc.InstanceID]; !exists {
			byHost[rc.HostID][rc.InstanceID] = &rc
		}
	}
	m.loaded[ownerID] = true
	return true
}

// removeRecordLocked removes one expired or evicted exited-agent record from
// memory, clears any pending unpersisted flag, records an eviction tombstone,
// and advances stateGen so every deletion path stays consistent (Review #2).
func (m *exitedAgentManager) removeRecordLocked(ownerID, hostID int64, instID string, nowMs int64) {
	if hm := m.records[ownerID][hostID]; hm != nil {
		delete(hm, instID)
	}
	m.setUnpersistedLocked(ownerID, hostID, instID, false)
	m.markEvictedLocked(ownerID, hostID, instID, nowMs)
	m.stateGen++
}

func (m *exitedAgentManager) pruneAndCapLocked(ownerID, hostID, nowMs int64) []string {
	byHost := m.records[ownerID]
	if byHost == nil {
		return nil
	}
	hm := byHost[hostID]
	if len(hm) == 0 {
		return nil
	}
	var evicted []string
	for id, r := range hm {
		if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
			m.removeRecordLocked(ownerID, hostID, id, nowMs)
			evicted = append(evicted, id)
		}
	}
	if len(hm) <= exitedAgentMaxPerHost {
		return evicted
	}
	// Evict oldest seen records first, then oldest unseen records if still over cap.
	type cand struct {
		id       string
		seen     bool
		exitedAt int64
	}
	cands := make([]cand, 0, len(hm))
	for id, r := range hm {
		cands = append(cands, cand{id: id, seen: r.Seen, exitedAt: r.ExitedAt})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].seen != cands[j].seen {
			return cands[i].seen // seen records evicted before unseen
		}
		if cands[i].exitedAt != cands[j].exitedAt {
			return cands[i].exitedAt < cands[j].exitedAt
		}
		return cands[i].id < cands[j].id
	})
	over := len(hm) - exitedAgentMaxPerHost
	for i := 0; i < over && i < len(cands); i++ {
		m.removeRecordLocked(ownerID, hostID, cands[i].id, nowMs)
		evicted = append(evicted, cands[i].id)
	}
	return evicted
}

func (m *exitedAgentManager) deleteFromStore(ctx context.Context, ownerID, hostID int64, ids []string) {
	if m == nil || len(ids) == 0 || m.s == nil || m.s.store == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	m.writeMu.Lock()
	ectx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
	_ = m.s.store.DeleteExitedAgents(ectx, ownerID, hostID, ids)
	cancel()
	m.writeMu.Unlock()
}

func (m *exitedAgentManager) notifyEvicted(ownerID, hostID int64, evicted []string) {
	if m == nil || len(evicted) == 0 {
		return
	}
	if m.onEvict != nil {
		m.onEvict(ownerID, hostID, evicted)
	}
}

// recordExit merges an exited-agent observation into the store for (ownerID, hostID, instanceID).
// Higher confidence always beats lower confidence; at equal confidence, stale lower-seq updates
// are ignored. Returns (merged record, changed in memory, persisted to SQLite).
// Callers MUST only consume/delete remote exit tokens and pending launches when persisted == true.
func (m *exitedAgentManager) recordExit(ctx context.Context, in store.ExitedAgent) (store.ExitedAgent, bool, bool) {
	if m == nil || in.InstanceID == "" {
		return in, false, false
	}
	if m.s != nil && in.PaneID != "" && m.s.isIntentionalRestart(in.OwnerID, in.HostID, in.ServerKey, in.PaneID, in.ProcPID) {
		return in, false, false
	}
	nowMs := exitedNow().UnixMilli()
	if in.ExitedAt <= 0 {
		in.ExitedAt = nowMs
	}
	if in.Confidence <= 0 {
		in.Confidence = exitConfInferred
	}
	if in.Round <= 0 {
		in.Round = 1
	}

	// Serialize memory-merge + SQLite write so two concurrent recordExit calls for
	// the same instance cannot commit to SQLite out of order.
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	m.mu.Lock()
	m.ensureLoadedLocked(ctx, in.OwnerID, nowMs)
	if m.records[in.OwnerID] == nil {
		m.records[in.OwnerID] = map[int64]map[string]*store.ExitedAgent{}
	}
	if m.records[in.OwnerID][in.HostID] == nil {
		m.records[in.OwnerID][in.HostID] = map[string]*store.ExitedAgent{}
	}
	hm := m.records[in.OwnerID][in.HostID]
	existing := hm[in.InstanceID]
	if existing == nil && m.isEvictedLocked(in.OwnerID, in.HostID, in.InstanceID) {
		m.mu.Unlock()
		return in, false, false
	}

	var result store.ExitedAgent
	changed := false
	if existing == nil {
		r := cloneExitedAgent(in)
		if r.ExitAbnormal {
			if r.FailKind == "" {
				r.FailKind = "exit_unknown"
			}
			if r.Seen {
				if r.SeenAt <= 0 {
					r.SeenAt = nowMs
				}
				r.ExpiresAt = r.SeenAt + exitedAgentSeenTTL.Milliseconds()
			} else {
				r.ExpiresAt = r.ExitedAt + exitedAgentUnseenAbnormalTTL.Milliseconds()
			}
		} else {
			r.FailKind = ""
			if !r.Seen {
				// Normal exits start seen (idle in regular list) unless explicitly marked unread later.
				r.Seen = true
				r.SeenAt = r.ExitedAt
			}
			r.ExpiresAt = r.ExitedAt + exitedAgentSeenTTL.Milliseconds()
		}
		r.UpdatedAt = nowMs
		hm[in.InstanceID] = &r
		result = cloneExitedAgent(r)
		changed = true
	} else {
		r := cloneExitedAgent(*existing)
		if in.ProcPID > 0 && r.ProcPID == 0 {
			r.ProcPID = in.ProcPID
			changed = true
		}
		if in.ProcStart > 0 && r.ProcStart == 0 {
			r.ProcStart = in.ProcStart
			changed = true
		}
		if in.PanePID > 0 && r.PanePID == 0 {
			r.PanePID = in.PanePID
			changed = true
		}
		if in.PaneStart > 0 && r.PaneStart == 0 {
			r.PaneStart = in.PaneStart
			changed = true
		}
		if r.ServiceBootID == "" && in.ServiceBootID != "" {
			r.ServiceBootID = in.ServiceBootID
			changed = true
		}
		// Enrich missing descriptive fields regardless of exit-classification precedence.
		if r.Agent == "" && in.Agent != "" {
			r.Agent = in.Agent
			changed = true
		}
		if r.Title == "" && in.Title != "" {
			r.Title = in.Title
			changed = true
		}
		if r.ThreadTitle == "" && in.ThreadTitle != "" {
			r.ThreadTitle = in.ThreadTitle
			changed = true
		}
		if r.Cwd == "" && in.Cwd != "" {
			r.Cwd = in.Cwd
			changed = true
		}
		if r.AgentSession == "" && in.AgentSession != "" {
			r.AgentSession = in.AgentSession
			changed = true
		}
		if r.WorkspaceID == "" && in.WorkspaceID != "" {
			r.WorkspaceID = in.WorkspaceID
			r.WorkspaceLabel = in.WorkspaceLabel
			r.WorkspaceNum = in.WorkspaceNum
			changed = true
		}
		if r.PaneID == "" && in.PaneID != "" {
			r.PaneID = in.PaneID
			changed = true
		}
		if r.TerminalID == "" && in.TerminalID != "" {
			r.TerminalID = in.TerminalID
			changed = true
		}

		// Monotonic confidence + sequence merge for exit classification.
		shouldReplaceExit := false
		if in.Confidence > r.Confidence {
			shouldReplaceExit = true
		} else if in.Confidence == r.Confidence {
			if in.Seq > 0 && r.Seq > 0 && in.Seq < r.Seq {
				shouldReplaceExit = false
			} else if r.Confidence == exitConfExplicit {
				if r.ExitSignal == "" && in.ExitSignal != "" {
					r.ExitSignal = in.ExitSignal
					r.ExitAbnormal = true
					r.FailKind = "exit_signal:" + in.ExitSignal
					if in.Seq > r.Seq {
						r.Seq = in.Seq
					}
					changed = true
				}
				if r.ExitCode == nil && in.ExitCode != nil {
					r.ExitCode = cloneIntPtr(in.ExitCode)
					if in.Seq > r.Seq {
						r.Seq = in.Seq
					}
					changed = true
				}
			} else if in.ExitAbnormal && !r.ExitAbnormal {
				shouldReplaceExit = true
			} else if r.ExitReason == "" && in.ExitReason != "" {
				// N3: Enrich same-confidence inferred unknown exits with specific
				// diagnostic reason (e.g. npm_launcher, fast_exit, survivors).
				r.ExitReason = in.ExitReason
				if in.Source != "" && (r.Source == "" || r.Source == "tmux:inferred") {
					r.Source = in.Source
				}
				changed = true
			}
		}

		if shouldReplaceExit {
			wasAbnormal := r.ExitAbnormal
			r.ExitCode = cloneIntPtr(in.ExitCode)
			r.ExitSignal = in.ExitSignal
			r.ExitReason = in.ExitReason
			r.ExitAbnormal = in.ExitAbnormal
			r.FailKind = in.FailKind
			r.Confidence = in.Confidence
			r.Source = in.Source
			if in.Seq > r.Seq {
				r.Seq = in.Seq
			} else if r.Seq > 0 {
				r.Seq++
			}
			if r.ExitAbnormal {
				if r.FailKind == "" {
					r.FailKind = "exit_unknown"
				}
				if !wasAbnormal {
					nextRound := r.Round + 1
					if in.Round > nextRound {
						nextRound = in.Round
					}
					r.Round = nextRound
					r.Seen = false
					r.SeenAt = 0
					r.ExpiresAt = nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
				}
			} else {
				r.FailKind = ""
				r.Seen = true
				r.SeenAt = nowMs
				r.ExpiresAt = nowMs + exitedAgentSeenTTL.Milliseconds()
			}
			changed = true
		}
		if changed {
			r.UpdatedAt = nowMs
			hm[in.InstanceID] = &r
		}
		result = cloneExitedAgent(r)
	}

	evicted := m.pruneAndCapLocked(in.OwnerID, in.HostID, nowMs)
	if changed || len(evicted) > 0 {
		m.stateGen++
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	// R3-3: if a previous SQLite write failed for this instance, we MUST retry
	// persistence even when the arriving observation is identical (changed==false)
	// and only report persisted=true once SQLite actually accepts the upsert.
	needPersist := changed || m.isUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID)
	if changed && st != nil && in.OwnerID > 0 && in.HostID > 0 {
		m.setUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID, true)
	}
	m.mu.Unlock()

	persisted := true
	if st != nil && in.OwnerID > 0 && in.HostID > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		if needPersist {
			pctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
			err := st.UpsertExitedAgent(pctx, result)
			cancel()
			if err != nil {
				persisted = false
				if isForeignKeyErr(err) {
					// Host or user was deleted concurrently: purge the orphaned in-memory copy.
					m.mu.Lock()
					if hm := m.records[in.OwnerID][in.HostID]; hm != nil {
						delete(hm, in.InstanceID)
					}
					m.setUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID, false)
					m.mu.Unlock()
					return result, false, false
				}
				m.mu.Lock()
				if hm := m.records[in.OwnerID][in.HostID]; hm != nil && hm[in.InstanceID] != nil {
					m.setUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID, true)
				}
				m.mu.Unlock()
				if m.s != nil && m.s.log != nil {
					m.s.log.Warn("exited agent persist failed; will retry", "owner", in.OwnerID, "host", in.HostID, "inst", in.InstanceID, "err", err)
				}
			} else {
				m.mu.Lock()
				if hm := m.records[in.OwnerID][in.HostID]; hm != nil {
					if cur := hm[in.InstanceID]; cur == nil || cur.UpdatedAt == result.UpdatedAt {
						m.setUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID, false)
					}
				} else {
					m.setUnpersistedLocked(in.OwnerID, in.HostID, in.InstanceID, false)
				}
				m.mu.Unlock()
			}
		}
		if len(evicted) > 0 {
			ectx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
			_ = st.DeleteExitedAgents(ectx, in.OwnerID, in.HostID, evicted)
			cancel()
		}
	}
	if len(evicted) > 0 {
		m.notifyEvicted(in.OwnerID, in.HostID, evicted)
	}
	if persisted && m.s != nil && (result.ExitAbnormal || strings.TrimSpace(result.FailKind) != "") {
		m.s.recordExitedAgentInboxDelivery(result)
	}
	return result, changed, persisted
}

// markSeen marks an exited instance as seen only if (ownerID, hostID when > 0,
// instanceID, round) match (and session matches when both are non-empty).
func (m *exitedAgentManager) markSeen(ctx context.Context, ownerID, hostID int64, instanceID string, round int64, session string) (bool, *store.ExitedAgent, error) {
	if m == nil || instanceID == "" || round <= 0 {
		return false, nil, nil
	}
	nowMs := exitedNow().UnixMilli()
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var target *store.ExitedAgent
	resolvedHostID := hostID
	var expiredByHost map[int64][]string
	addExpired := func(hid int64, id string) {
		if expiredByHost == nil {
			expiredByHost = map[int64][]string{}
		}
		expiredByHost[hid] = append(expiredByHost[hid], id)
	}
	if hostID > 0 {
		if hm := m.records[ownerID][hostID]; hm != nil {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					m.removeRecordLocked(ownerID, hostID, instanceID, nowMs)
					addExpired(hostID, instanceID)
				} else {
					target = r
				}
			}
		}
	} else {
		for hid, hm := range m.records[ownerID] {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					m.removeRecordLocked(ownerID, hid, instanceID, nowMs)
					addExpired(hid, instanceID)
					resolvedHostID = hid
					continue
				}
				target = r
				resolvedHostID = hid
				break
			}
		}
	}
	if target == nil || target.Seen || target.Round != round {
		st := (*store.Store)(nil)
		if m.s != nil {
			st = m.s.store
		}
		m.mu.Unlock()
		for hid, ids := range expiredByHost {
			if st != nil && ownerID > 0 && hid > 0 {
				ectx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = st.DeleteExitedAgents(ectx, ownerID, hid, ids)
				cancel()
			}
			m.notifyEvicted(ownerID, hid, ids)
		}
		return false, nil, nil
	}
	if session != "" && target.AgentSession != "" && target.AgentSession != session {
		m.mu.Unlock()
		return false, nil, nil
	}
	expiresAt := nowMs + exitedAgentSeenTTL.Milliseconds()
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && ownerID > 0 && resolvedHostID > 0 {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := st.MarkExitedAgentSeen(pctx, ownerID, resolvedHostID, instanceID, round, nowMs, expiresAt, nowMs)
		cancel()
		if err != nil {
			return false, nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if hm := m.records[ownerID][resolvedHostID]; hm != nil {
		if r, ok := hm[instanceID]; ok && !r.Seen && r.Round == round {
			r.Seen = true
			r.SeenAt = nowMs
			r.ExpiresAt = expiresAt
			r.UpdatedAt = nowMs
			m.stateGen++
			cp := cloneExitedAgent(*r)
			return true, &cp, nil
		}
	}
	return false, nil, nil
}

// markUnread marks an exited instance (normal or abnormal) as unread and advances
// its round monotonically so delayed /seen requests for the prior round cannot
// silently undo the user's unread action.
func (m *exitedAgentManager) markUnread(ctx context.Context, ownerID, hostID int64, instanceID string, expectedRound int64, session string) (bool, *store.ExitedAgent, error) {
	if m == nil || instanceID == "" {
		return false, nil, nil
	}
	nowMs := exitedNow().UnixMilli()
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var target *store.ExitedAgent
	resolvedHostID := hostID
	var expiredByHost map[int64][]string
	addExpired := func(hid int64, id string) {
		if expiredByHost == nil {
			expiredByHost = map[int64][]string{}
		}
		expiredByHost[hid] = append(expiredByHost[hid], id)
	}
	if hostID > 0 {
		if hm := m.records[ownerID][hostID]; hm != nil {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					m.removeRecordLocked(ownerID, hostID, instanceID, nowMs)
					addExpired(hostID, instanceID)
				} else {
					target = r
				}
			}
		}
	} else {
		for hid, hm := range m.records[ownerID] {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					m.removeRecordLocked(ownerID, hid, instanceID, nowMs)
					addExpired(hid, instanceID)
					continue
				}
				target = r
				resolvedHostID = hid
				break
			}
		}
	}
	if target == nil {
		st := (*store.Store)(nil)
		if m.s != nil {
			st = m.s.store
		}
		m.mu.Unlock()
		for hid, ids := range expiredByHost {
			if st != nil && ownerID > 0 && hid > 0 {
				ectx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = st.DeleteExitedAgents(ectx, ownerID, hid, ids)
				cancel()
			}
			m.notifyEvicted(ownerID, hid, ids)
		}
		return false, nil, nil
	}
	if expectedRound > 0 && target.Round != expectedRound {
		m.mu.Unlock()
		return false, nil, nil
	}
	if session != "" && target.AgentSession != "" && target.AgentSession != session {
		m.mu.Unlock()
		return false, nil, nil
	}
	prevRound := target.Round
	nextRound := prevRound + 1
	if nextRound <= 0 {
		nextRound = 1
	}
	expiresAt := nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && ownerID > 0 && resolvedHostID > 0 {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := st.MarkExitedAgentUnread(pctx, ownerID, resolvedHostID, instanceID, prevRound, nextRound, expiresAt, nowMs)
		cancel()
		if err != nil {
			return false, nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if hm := m.records[ownerID][resolvedHostID]; hm != nil {
		if r, ok := hm[instanceID]; ok && r.Round == prevRound {
			r.Seen = false
			r.SeenAt = 0
			r.Round = nextRound
			r.ExpiresAt = expiresAt
			r.UpdatedAt = nowMs
			m.stateGen++
			cp := cloneExitedAgent(*r)
			return true, &cp, nil
		}
	}
	return false, nil, nil
}

// dismiss explicitly removes a retained exited-agent record for (ownerID, hostID
// when > 0, instID) from memory, SQLite, and live watchers (tombstoning dead-pane
// snapshots so they do not resurrect) without closing any interactive shell.
func (m *exitedAgentManager) dismiss(ctx context.Context, ownerID, hostID int64, instID, session string) (bool, int64, error) {
	if m == nil || instID == "" {
		return false, 0, nil
	}
	nowMs := exitedNow().UnixMilli()
	m.writeMu.Lock()

	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var target *store.ExitedAgent
	resolvedHostID := hostID
	if hostID > 0 {
		if hm := m.records[ownerID][hostID]; hm != nil {
			if r, ok := hm[instID]; ok {
				target = r
			}
		}
	} else {
		for hid, hm := range m.records[ownerID] {
			if r, ok := hm[instID]; ok {
				target = r
				resolvedHostID = hid
				break
			}
		}
	}
	if target == nil {
		m.mu.Unlock()
		m.writeMu.Unlock()
		return false, 0, nil
	}
	if session != "" && target.AgentSession != "" && target.AgentSession != session {
		m.mu.Unlock()
		m.writeMu.Unlock()
		return false, 0, nil
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && ownerID > 0 && resolvedHostID > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		ectx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		err := st.DeleteExitedAgents(ectx, ownerID, resolvedHostID, []string{instID})
		cancel()
		if err != nil {
			m.writeMu.Unlock()
			return false, 0, err
		}
	}

	m.mu.Lock()
	m.removeRecordLocked(ownerID, resolvedHostID, instID, nowMs)
	m.mu.Unlock()
	m.writeMu.Unlock()

	m.notifyEvicted(ownerID, resolvedHostID, []string{instID})
	return true, resolvedHostID, nil
}

func (m *exitedAgentManager) listForOwner(ctx context.Context, ownerID int64) []store.ExitedAgent {
	if m == nil {
		return nil
	}
	nowMs := exitedNow().UnixMilli()
	type evPair struct {
		hostID int64
		ids    []string
	}
	var evictedAll []evPair
	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var out []store.ExitedAgent
	for hid := range m.records[ownerID] {
		if ev := m.pruneAndCapLocked(ownerID, hid, nowMs); len(ev) > 0 {
			evictedAll = append(evictedAll, evPair{hostID: hid, ids: ev})
		}
		for _, r := range m.records[ownerID][hid] {
			out = append(out, cloneExitedAgent(*r))
		}
	}
	m.mu.Unlock()

	for _, ep := range evictedAll {
		m.deleteFromStore(ctx, ownerID, ep.hostID, ep.ids)
		m.notifyEvicted(ownerID, ep.hostID, ep.ids)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExitedAt != out[j].ExitedAt {
			return out[i].ExitedAt > out[j].ExitedAt
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
}

func (m *exitedAgentManager) listForScope(ctx context.Context, ownerID, hostID int64, backend, serverKey, sessionID string) ([]store.ExitedAgent, bool) {
	if m == nil {
		return nil, true
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	loaded := m.ensureLoadedLocked(ctx, ownerID, nowMs)
	ev := m.pruneAndCapLocked(ownerID, hostID, nowMs)
	hm := m.records[ownerID][hostID]
	var out []store.ExitedAgent
	for _, r := range hm {
		if backend != "" && r.Backend != backend {
			continue
		}
		if serverKey != "" && r.ServerKey != "" && r.ServerKey != serverKey {
			continue
		}
		if sessionID != "" && r.SessionID != "" && r.SessionID != sessionID {
			continue
		}
		out = append(out, cloneExitedAgent(*r))
	}
	m.mu.Unlock()

	if len(ev) > 0 {
		m.deleteFromStore(ctx, ownerID, hostID, ev)
		m.notifyEvicted(ownerID, hostID, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExitedAt != out[j].ExitedAt {
			return out[i].ExitedAt > out[j].ExitedAt
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out, loaded
}

// keptIDsForHost returns the exact set of instance IDs currently retained by the
// central manager for (ownerID, hostID), allowing watchers to filter published
// summaries strictly against the 50-record cap (#21). Returns nil when unscoped
// (ownerID <= 0 || hostID <= 0).
func (m *exitedAgentManager) keptIDsForHost(ownerID, hostID int64) map[string]bool {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded[ownerID] && m.records[ownerID] == nil {
		return nil
	}
	hm := m.records[ownerID][hostID]
	out := make(map[string]bool, len(hm))
	for id := range hm {
		out[id] = true
	}
	return out
}

// tmuxPendingIdentity represents a pending tmux launch's process & server identity.
type tmuxPendingIdentity struct {
	ServerKey       string // "<serverPID>" or "<serverPID>:<serverStart>"
	PaneID          string
	PanePID         int64
	PaneStart       int64
	ChildPID        int64
	ChildStart      int64
	AllowDescendant bool // ONLY true for forwarding launchers (e.g. npm_launcher) deduplicating non-abnormal unknown exits (P1-新4)
}

// tmuxRecordIdentity represents a tracked live pane, queued exit, or persisted
// exited record's process & server identity.
type tmuxRecordIdentity struct {
	ServerKey    string // optional "<serverPID>" or "<serverPID>:<serverStart>"
	StablePaneID string // optional "tmux:<serverKey>:<paneID>"
	PaneID       string
	PanePID      int64
	PaneStart    int64
	ProcPID      int64
	ProcStart    int64
}

func extractTmuxServerIdentity(serverKey, stablePaneID, paneID string) string {
	if stablePaneID != "" {
		if rest, ok := strings.CutPrefix(stablePaneID, "tmux:"); ok {
			if paneID != "" {
				if srv, ok2 := strings.CutSuffix(rest, ":"+paneID); ok2 && srv != "" {
					return srv
				}
			}
			if idx := strings.LastIndex(rest, ":"); idx > 0 {
				return rest[:idx]
			}
		}
	}
	return serverKey
}

func tmuxServerIdentitiesMatch(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	if a == b {
		return true
	}
	aPID, aStart, aHas := strings.Cut(a, ":")
	bPID, bStart, bHas := strings.Cut(b, ":")
	if aPID != bPID {
		return false
	}
	if aHas && bHas && aStart != "" && bStart != "" && aStart != bStart {
		return false
	}
	return true
}

// tmuxPendingMatchesIdentity is the single unified identity matcher shared by
// preload token restoration, live pane binding, same-scan dedup, and cross-scan
// dedup (Review R1 #4, #5). Whenever a server lifecycle, pane PID, or process
// start time is known on both sides and conflicts, it MUST reject the match.
func tmuxPendingMatchesIdentity(pl tmuxPendingIdentity, cand tmuxRecordIdentity) bool {
	if pl.PaneID == "" || cand.PaneID == "" || pl.PaneID != cand.PaneID {
		return false
	}
	candSrv := extractTmuxServerIdentity(cand.ServerKey, cand.StablePaneID, cand.PaneID)
	if !tmuxServerIdentitiesMatch(pl.ServerKey, candSrv) {
		return false
	}
	if pl.PanePID > 0 && cand.PanePID > 0 && pl.PanePID != cand.PanePID {
		return false
	}
	if pl.PaneStart > 0 {
		if cand.PaneStart > 0 && cand.PaneStart != pl.PaneStart {
			return false
		}
		if cand.PaneStart == 0 && cand.ProcStart > 0 {
			if pl.PanePID > 0 && cand.ProcPID == pl.PanePID && cand.ProcStart != pl.PaneStart {
				return false
			}
			if pl.PanePID > 0 && cand.ProcPID != pl.PanePID && cand.ProcStart < pl.PaneStart {
				return false
			}
			if pl.PanePID == 0 && cand.ProcStart != pl.PaneStart {
				return false
			}
		}
	}
	if !pl.AllowDescendant && pl.ChildPID > 0 && cand.ProcPID > 0 {
		if cand.ProcPID != pl.ChildPID {
			return false
		}
		if pl.ChildStart > 0 && cand.ProcStart > 0 && cand.ProcStart != pl.ChildStart {
			return false
		}
	}
	return true
}

// findMatchingRecentForPane returns an existing non-hook (inferred or dead_pane)
// instance ID for the same (owner, host, backend, serverKey, paneID, panePID,
// paneStart) recorded at or after sinceMs, preventing duplicate records when a
// fast child-process exit was observed by a watcher before the pending launch's
// exit file arrived (N10, Review #4/#5), while strictly rejecting PID reuse
// with a different start time or different server (R3-5 / #4).
func (m *exitedAgentManager) findMatchingRecentForPane(ownerID, hostID int64, backend, serverKey, paneID string, panePID, paneStart, sinceMs int64) (string, bool) {
	return m.findMatchingRecentForPaneWithChild(ownerID, hostID, backend, serverKey, paneID, panePID, paneStart, 0, 0, sinceMs)
}

func (m *exitedAgentManager) findMatchingRecentForPaneWithChild(ownerID, hostID int64, backend, serverKey, paneID string, panePID, paneStart, childPID, childStart, sinceMs int64) (string, bool) {
	return m.findMatchingRecentForPaneWithIdentity(ownerID, hostID, backend, tmuxPendingIdentity{
		ServerKey:  serverKey,
		PaneID:     paneID,
		PanePID:    panePID,
		PaneStart:  paneStart,
		ChildPID:   childPID,
		ChildStart: childStart,
	}, sinceMs)
}

func (m *exitedAgentManager) findMatchingRecentForPaneWithIdentity(ownerID, hostID int64, backend string, plID tmuxPendingIdentity, sinceMs int64) (string, bool) {
	if m == nil || ownerID <= 0 || hostID <= 0 || plID.PaneID == "" {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	hm := m.records[ownerID][hostID]
	var bestID string
	var bestAt int64
	for id, r := range hm {
		if r.Backend != backend {
			continue
		}
		// Never hijack a record already authored by another hook token file;
		// allow matching inferred or tmux:dead_pane records from the same launch (Review #4).
		if r.Confidence >= exitConfExplicit && r.Source != "tmux:dead_pane" {
			continue
		}
		if !tmuxPendingMatchesIdentity(plID, tmuxRecordIdentity{
			ServerKey:    r.ServerKey,
			StablePaneID: r.StablePaneID,
			PaneID:       r.PaneID,
			PanePID:      r.PanePID,
			PaneStart:    r.PaneStart,
			ProcPID:      r.ProcPID,
			ProcStart:    r.ProcStart,
		}) {
			continue
		}
		if sinceMs > 0 && r.ExitedAt < sinceMs {
			continue
		}
		if bestID == "" || r.ExitedAt > bestAt {
			bestID = id
			bestAt = r.ExitedAt
		}
	}
	return bestID, bestID != ""
}

// pruneAllExpired deletes expired exited-agent records and timed-out pending
// launches from both memory and SQLite, and retries unpersisted writes under
// writeMu using live re-checked versions (Review #1, #2).
func (m *exitedAgentManager) pruneAllExpired(ctx context.Context) {
	if m == nil {
		return
	}
	nowMs := exitedNow().UnixMilli()
	type evKey struct {
		ownerID int64
		hostID  int64
		ids     []string
	}
	type retryKey struct {
		ownerID int64
		hostID  int64
		instID  string
	}
	var evicted []evKey

	// Lock order matches recordExit/markSeen/markUnread: writeMu -> mu.
	// Re-checking live records and unpersisted state AFTER acquiring writeMu
	// ensures a queued background retry can NEVER overwrite a newer seen/unread
	// or deleted record in SQLite (Review #1).
	m.writeMu.Lock()
	var retryKeys []retryKey
	m.mu.Lock()
	for uid, byHost := range m.records {
		for hid := range byHost {
			if ev := m.pruneAndCapLocked(uid, hid, nowMs); len(ev) > 0 {
				evicted = append(evicted, evKey{ownerID: uid, hostID: hid, ids: ev})
			}
		}
	}
	for uid, byHost := range m.unpersisted {
		for hid, byInst := range byHost {
			for id := range byInst {
				if uid > 0 && hid > 0 && id != "" {
					retryKeys = append(retryKeys, retryKey{ownerID: uid, hostID: hid, instID: id})
				}
			}
		}
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil {
		for _, rk := range retryKeys {
			m.mu.Lock()
			if !m.isUnpersistedLocked(rk.ownerID, rk.hostID, rk.instID) {
				m.mu.Unlock()
				continue
			}
			cur := m.records[rk.ownerID][rk.hostID][rk.instID]
			if cur == nil {
				m.setUnpersistedLocked(rk.ownerID, rk.hostID, rk.instID, false)
				m.mu.Unlock()
				continue
			}
			rec := cloneExitedAgent(*cur)
			m.mu.Unlock()

			rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
			err := st.UpsertExitedAgent(rctx, rec)
			rcancel()
			if err == nil {
				m.mu.Lock()
				if hm := m.records[rec.OwnerID][rec.HostID]; hm == nil || hm[rec.InstanceID] == nil || hm[rec.InstanceID].UpdatedAt == rec.UpdatedAt {
					m.setUnpersistedLocked(rec.OwnerID, rec.HostID, rec.InstanceID, false)
				}
				m.mu.Unlock()
			} else if isForeignKeyErr(err) {
				m.mu.Lock()
				if hm := m.records[rec.OwnerID][rec.HostID]; hm != nil {
					delete(hm, rec.InstanceID)
				}
				m.setUnpersistedLocked(rec.OwnerID, rec.HostID, rec.InstanceID, false)
				m.stateGen++
				m.mu.Unlock()
			}
		}
		for _, e := range evicted {
			if e.ownerID > 0 && e.hostID > 0 && len(e.ids) > 0 {
				ectx, ecancel := context.WithTimeout(ctx, 3*time.Second)
				_ = st.DeleteExitedAgents(ectx, e.ownerID, e.hostID, e.ids)
				ecancel()
			}
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = st.PruneExitedAgents(pctx, nowMs)
		_ = st.PruneExitedPendingLaunches(pctx, nowMs-exitedPendingMaxAge.Milliseconds(), nowMs-exitedPendingInferTimeout.Milliseconds())
		cancel()
	}
	m.writeMu.Unlock()

	for _, e := range evicted {
		m.notifyEvicted(e.ownerID, e.hostID, e.ids)
	}
}

func (m *exitedAgentManager) forgetHost(ownerID, hostID int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if byHost := m.records[ownerID]; byHost != nil {
		delete(byHost, hostID)
	}
	if byHost := m.unpersisted[ownerID]; byHost != nil {
		delete(byHost, hostID)
	}
	if byHost := m.evicted[ownerID]; byHost != nil {
		delete(byHost, hostID)
	}
	m.stateGen++
	m.mu.Unlock()
}

func (m *exitedAgentManager) forgetOwner(ownerID int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.records, ownerID)
	delete(m.unpersisted, ownerID)
	delete(m.evicted, ownerID)
	delete(m.loaded, ownerID)
	m.mu.Unlock()
}

type apiExitedAgentItem struct {
	HostID         int64      `json:"host_id"`
	HostName       string     `json:"host_name"`
	Backend        string     `json:"backend"`
	MuxSession     string     `json:"mux_session,omitempty"`
	SessionID      string     `json:"session_id,omitempty"`
	WorkspaceID    string     `json:"workspace_id,omitempty"`
	WorkspaceLabel string     `json:"workspace_label,omitempty"`
	WorkspaceNum   int        `json:"workspace_num,omitempty"`
	AlertTag       string     `json:"alert_tag,omitempty"`
	Agent          herdrAgent `json:"agent"`
}

// GET /api/exited-agents — returns retained exited-agent records for the
// signed-in user (including single-pane tmux sessions whose session already
// ended and records recovered after a gateway restart).
func (s *Server) apiListExitedAgents(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "agents": []apiExitedAgentItem{}})
		return
	}
	u := currentUser(r)
	recs := s.exitedAgents.listForOwner(r.Context(), u.ID)
	hostNames := map[int64]string{}
	hostsByID := map[int64]*store.Host{}
	acctsByHost := map[int64]hostAccountID{}
	if s.store != nil && len(recs) > 0 {
		if hosts, err := s.store.ListHosts(r.Context(), u.ID); err == nil {
			for _, h := range hosts {
				hostNames[h.ID] = h.Name
				hostsByID[h.ID] = h
			}
		}
	}
	items := make([]apiExitedAgentItem, 0, len(recs))
	for _, rec := range recs {
		hname := hostNames[rec.HostID]
		if hname == "" {
			// Skip any record whose host no longer exists.
			if s.store != nil {
				continue
			}
			hname = fmt.Sprintf("host-%d", rec.HostID)
		}
		alertTag := ""
		if rec.Backend == "herdr" && rec.PaneID != "" && rec.ServerKey != "" {
			if idx := strings.LastIndexByte(rec.ServerKey, '\x00'); idx >= 0 {
				if sock := rec.ServerKey[idx+1:]; sock != "" {
					if h := hostsByID[rec.HostID]; h != nil && rec.ServerKey == herdrServerKey(h, sock) {
						acct, ok := acctsByHost[rec.HostID]
						if !ok {
							acct = s.hostAccountOf(r.Context(), u.ID, rec.HostID, h)
							acctsByHost[rec.HostID] = acct
						}
						alertTag = corraldAlertTag(u.ID, acct, sock, rec.PaneID)
					}
				}
			}
		}
		items = append(items, apiExitedAgentItem{
			HostID:         rec.HostID,
			HostName:       hname,
			Backend:        rec.Backend,
			MuxSession:     rec.MuxSession,
			SessionID:      rec.SessionID,
			WorkspaceID:    rec.WorkspaceID,
			WorkspaceLabel: rec.WorkspaceLabel,
			WorkspaceNum:   rec.WorkspaceNum,
			AlertTag:       alertTag,
			Agent:          exitedRecordToHerdrAgent(rec),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "agents": items})
}

// POST /api/exited-agents/seen {"instance_id": "...", "host_id": H, "round": N, "session": "..."}
func (s *Server) apiExitedAgentSeen(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]bool{"seen": false})
		return
	}
	var b struct {
		InstanceID string `json:"instance_id"`
		HostID     int64  `json:"host_id"`
		Round      int64  `json:"round"`
		Session    string `json:"session"`
	}
	if err := readJSON(r, &b); err != nil || !validExitInstanceID(b.InstanceID) || b.Round <= 0 || len(b.Session) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "instance_id and round are required")
		return
	}
	u := currentUser(r)
	marked, rec, err := s.exitedAgents.markSeen(r.Context(), u.ID, b.HostID, b.InstanceID, b.Round, b.Session)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
		return
	}
	if marked && rec != nil {
		s.syncExitedRecordStateToWatchers(u.ID, *rec)
		s.syncInboxDeliveryReadFromExitedSeen(r.Context(), u.ID, *rec)
		s.events.NotifyAgentsChanged(u.ID, rec.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"seen": marked})
}

// POST /api/exited-agents/unread {"instance_id": "...", "host_id": H, "round": N, "session": "..."}
func (s *Server) apiExitedAgentUnread(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]bool{"unread": false})
		return
	}
	var b struct {
		InstanceID string `json:"instance_id"`
		HostID     int64  `json:"host_id"`
		Round      int64  `json:"round"`
		Session    string `json:"session"`
	}
	if err := readJSON(r, &b); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if !validExitInstanceID(b.InstanceID) || len(b.Session) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "valid instance_id is required")
		return
	}
	u := currentUser(r)
	marked, rec, err := s.exitedAgents.markUnread(r.Context(), u.ID, b.HostID, b.InstanceID, b.Round, b.Session)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be noted")
		return
	}
	if marked && rec != nil {
		s.syncExitedRecordStateToWatchers(u.ID, *rec)
		s.syncInboxDeliveryUnreadFromExited(r.Context(), u.ID, *rec)
		s.events.NotifyAgentsChanged(u.ID, rec.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"unread": marked})
}

// POST /api/exited-agents/dismiss {"instance_id": "...", "host_id": H, "session": "..."}
func (s *Server) apiExitedAgentDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]bool{"dismissed": false})
		return
	}
	var b struct {
		InstanceID string `json:"instance_id"`
		HostID     int64  `json:"host_id"`
		Session    string `json:"session"`
	}
	if err := readJSON(r, &b); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if !validExitInstanceID(b.InstanceID) || len(b.Session) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "valid instance_id is required")
		return
	}
	u := currentUser(r)
	dismissed, resolvedHostID, err := s.exitedAgents.dismiss(r.Context(), u.ID, b.HostID, b.InstanceID, b.Session)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_kept", "it could not be dismissed")
		return
	}
	if dismissed {
		s.events.NotifyAgentsChanged(u.ID, resolvedHostID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"dismissed": dismissed})
}

// syncExitedRecordStateToWatchers updates any running herdr or tmux watcher's
// in-memory copy of an exited record (strictly scoped to ownerID and hostID)
// and republishes its summary.
func (s *Server) syncExitedRecordStateToWatchers(ownerID int64, rec store.ExitedAgent) {
	if s == nil {
		return
	}
	if rec.Backend == store.PersistHerdr {
		s.herdrSocks.syncExitedSeenState(ownerID, rec.HostID, rec.InstanceID, rec.Seen, rec.Round, rec.ExpiresAt)
	} else if rec.Backend == store.PersistTmux {
		s.tmuxWatch.syncExitedRecord(ownerID, rec.HostID, rec)
	}
}

// evictExitedRecordsFromWatchers removes records evicted by the central
// per-(owner, host) 50-record cap from all running herdr and tmux watchers.
func (s *Server) evictExitedRecordsFromWatchers(ownerID, hostID int64, evicted []string) {
	if s == nil || len(evicted) == 0 {
		return
	}
	s.herdrSocks.evictExitedInstances(ownerID, hostID, evicted)
	s.tmuxWatch.evictExitedInstances(ownerID, hostID, evicted)
}
