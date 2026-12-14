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
	exitedInstMACPurpose = "exited-agent-inst-v1"

	// Exit metadata confidence tiers (higher always wins when merging for the same instance).
	exitConfInferred = 1 // pane disappeared / returned to shell / event without code or signal
	exitConfReason   = 2 // explicit fatal text reason without numeric code or signal
	exitConfExplicit = 3 // explicit exit code (0 or non-zero) or signal
)

var (
	exitedNowFn        = time.Now
	exitedTokenRE      = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,64}$`)
	exitedInstanceIDRE = regexp.MustCompile(`^[a-zA-Z0-9_.:%#-]{1,160}$`)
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

// exitedAgentInstanceID derives an opaque, URL-safe, server-scoped instance ID
// ("inst_<24-hex>") from (ownerID, hostID, backend, serverKey, stablePaneID, launchSeq).
// Raw herdr terminal_id, host IDs, and '#' characters are never exposed to the browser,
// and identical pane names on different users or hosts never collide.
func exitedAgentInstanceID(s *Server, ownerID, hostID int64, backend, serverKey, stablePaneID string, launchSeq int) string {
	canonical := fmt.Sprintf("v1\x00%d\x00%d\x00%s\x00%s\x00%s\x00%d",
		ownerID, hostID, backend, serverKey, stablePaneID, launchSeq)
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
//   - missing metadata: if wasActive -> abnormal ("exit_unknown"), exitConfInferred;
//     otherwise normal (""), exitConfInferred.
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
		return true, "exit_unknown", exitConfInferred
	}
	return false, "", exitConfInferred
}

// tmuxExitFileRecord represents one exit-status record written by a pane-level
// tmux pane-died hook into ${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits/<token>.
// ExitCode and Signal are populated strictly from tmux's #{pane_dead_status}
// and #{pane_dead_signal}; 128+N exit codes are never guessed as signals.
type tmuxExitFileRecord struct {
	Token     string
	ServerPID string
	PaneID    string
	ExitCode  *int
	Signal    string
	UnixSec   int64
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

// tmuxReadExitTokensSnippet returns a POSIX sh snippet that:
//  1. Deletes ONLY deleteTokens (already durably persisted in SQLite).
//  2. Reads ONLY readTokens (owned by the querying host/session) WITHOUT deleting them.
//  3. Opportunistically removes stale orphaned exit files older than 24 hours.
func tmuxReadExitTokensSnippet(readTokens, deleteTokens []string) string {
	reads := sanitizeExitTokens(readTokens)
	dels := sanitizeExitTokens(deleteTokens)
	if len(reads) == 0 && len(dels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("_corral_edir=\"${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits\"\n")
	b.WriteString("if [ -d \"$_corral_edir\" ]; then\n")
	if len(dels) > 0 {
		b.WriteString("  for _corral_dt in")
		for _, tok := range dels {
			b.WriteByte(' ')
			b.WriteString(tok)
		}
		b.WriteString("; do\n")
		b.WriteString("    rm -f \"$_corral_edir/$_corral_dt\" \"$_corral_edir/.$_corral_dt.tmp\" 2>/dev/null\n")
		b.WriteString("  done\n")
	}
	if len(reads) > 0 {
		b.WriteString("  _corral_ex=\"\"\n")
		b.WriteString("  for _corral_rt in")
		for _, tok := range reads {
			b.WriteByte(' ')
			b.WriteString(tok)
		}
		b.WriteString("; do\n")
		b.WriteString("    _corral_ef=\"$_corral_edir/$_corral_rt\"\n")
		b.WriteString("    [ -f \"$_corral_ef\" ] && [ ! -L \"$_corral_ef\" ] || continue\n")
		b.WriteString("    if _corral_ln=$(head -n 1 \"$_corral_ef\" 2>/dev/null); then\n")
		b.WriteString("      _corral_ex=\"${_corral_ex}${_corral_ln}\n\"\n")
		b.WriteString("    fi\n")
		b.WriteString("  done\n")
		b.WriteString("  [ -n \"$_corral_ex\" ] && printf 'tmuxexits=%s\\0' \"$_corral_ex\"\n")
	}
	b.WriteString("  find \"$_corral_edir\" -maxdepth 1 -type f -mmin +1440 -delete 2>/dev/null || true\n")
	b.WriteString("fi")
	return b.String()
}

// tmuxCheckLiveAndReadExitTokensCommand builds a single read-only SSH command
// run in onSessionBeforeClose (before the SSH transport closes on StateExited):
//   - Lists live non-dead panes of tmux session sid (so a client detach never
//     creates a fake exit for a still-running agent).
//   - Reads ONLY readTokens (never deleting before SQLite persistence succeeds).
//   - Deletes ONLY deleteTokens (already persisted).
func tmuxCheckLiveAndReadExitTokensCommand(sock, sid string, readTokens, deleteTokens []string) string {
	sock = sanitizeTmuxSocketArg(sock)
	var b strings.Builder
	b.WriteString(agentExtraPathSh)
	b.WriteString("\nexport PATH\nunset TMUX TMUX_PANE\ntsock=")
	b.WriteString(quoteShellFixed(sock))
	b.WriteByte('\n')
	b.WriteString(tmuxCmdHelperSh)
	b.WriteByte('\n')
	if sid != "" && tmuxSessionIDRE.MatchString(sid) {
		b.WriteString("_corral_lp=$(tcmd list-panes -s -t ")
		b.WriteString(quoteShellFixed(sid))
		b.WriteString(" -F '#{pane_id} #{pane_dead} #{pane_dead_status} #{pane_dead_signal}' 2>/dev/null || true)\n")
		b.WriteString("[ -n \"$_corral_lp\" ] && printf 'tmuxlive=%s\\0' \"$_corral_lp\"\n")
	}
	if sn := tmuxReadExitTokensSnippet(readTokens, deleteTokens); sn != "" {
		b.WriteString(sn)
		b.WriteByte('\n')
	}
	return "/bin/sh -c " + quoteShellFixed(b.String())
}

// tmuxDeleteExitTokensCommand deletes ONLY the specified persisted exit token files.
func tmuxDeleteExitTokensCommand(deleteTokens []string) string {
	dels := sanitizeExitTokens(deleteTokens)
	if len(dels) == 0 {
		return ""
	}
	sn := tmuxReadExitTokensSnippet(nil, dels)
	return "/bin/sh -c " + quoteShellFixed(sn)
}

func parseTmuxExitFiles(raw string) []tmuxExitFileRecord {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []tmuxExitFileRecord
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 4 {
			continue
		}
		if f[0] == "v2" {
			// v2 <tok> <srv_pid> <pane_id> status=<N> signal=<M> ts=<T>
			tok, srvPID, paneID := f[1], f[2], f[3]
			if !exitedTokenRE.MatchString(tok) || !tmuxPane.MatchString(paneID) {
				continue
			}
			if srvPID != "" && srvPID != "-" {
				if _, err := strconv.ParseInt(srvPID, 10, 64); err != nil {
					continue
				}
			} else {
				srvPID = ""
			}
			var exitCode *int
			var sig string
			var ts int64
			for _, kv := range f[4:] {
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
				Token:     tok,
				ServerPID: srvPID,
				PaneID:    paneID,
				ExitCode:  exitCode,
				Signal:    sig,
				UnixSec:   ts,
			})
		}
	}
	return out
}

// tmuxLivePaneCheck parses the tmuxlive= output from tmuxCheckLiveAndReadExitTokensCommand.
type tmuxLivePaneCheck struct {
	PaneID     string
	Dead       bool
	DeadStatus *int
	DeadSignal string
}

func parseTmuxLiveCheck(raw string) map[string]tmuxLivePaneCheck {
	out := map[string]tmuxLivePaneCheck{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		f := strings.Fields(line)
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

func exitedRecordToHerdrAgent(r store.ExitedAgent) herdrAgent {
	thread, bare := codexTitleParts(r.Agent, r.Title, r.Cwd)
	if r.ThreadTitle != "" {
		thread = r.ThreadTitle
	}
	ag := herdrAgent{
		PaneID:       r.PaneID,
		PaneIndex:    cloneIntPtr(r.PaneIndex),
		InstanceID:   r.InstanceID,
		Agent:        r.Agent,
		Name:         r.Name,
		Status:       exitedRecordStatus(r),
		Title:        r.Title,
		ThreadTitle:  truncate(thread, 120),
		BareTitle:    bare,
		Cwd:          r.Cwd,
		Session:      r.AgentSession,
		Since:        r.ExitedAt,
		Round:        r.Round,
		TerminalID:   r.TerminalID,
		Exited:       true,
		ExitCode:     cloneIntPtr(r.ExitCode),
		ExitSignal:   r.ExitSignal,
		ExitReason:   r.ExitReason,
		ExitAbnormal: r.ExitAbnormal,
	}
	if r.ExitAbnormal {
		if r.FailKind != "" {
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
	mu       sync.Mutex
	writeMu  sync.Mutex // serializes SQLite mutations so concurrent recordExit calls never write out of order
	s        *Server
	loaded   map[int64]bool                                    // ownerID -> loaded from SQLite
	records  map[int64]map[int64]map[string]*store.ExitedAgent // ownerID -> hostID -> instanceID -> record
	onEvict  func(ownerID, hostID int64, evicted []string)
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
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
			delete(hm, id)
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
		delete(hm, cands[i].id)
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
// are ignored. Returns the resulting record and whether it changed.
func (m *exitedAgentManager) recordExit(ctx context.Context, in store.ExitedAgent) (store.ExitedAgent, bool) {
	if m == nil || in.InstanceID == "" {
		return in, false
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
		if in.LaunchSeq > r.LaunchSeq {
			r.LaunchSeq = in.LaunchSeq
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
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && in.OwnerID > 0 && in.HostID > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		if changed {
			pctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
			err := st.UpsertExitedAgent(pctx, result)
			cancel()
			if isForeignKeyErr(err) {
				// Host or user was deleted concurrently: purge the orphaned in-memory copy.
				m.mu.Lock()
				if hm := m.records[in.OwnerID][in.HostID]; hm != nil {
					delete(hm, in.InstanceID)
				}
				m.mu.Unlock()
				return result, false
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
	return result, changed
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
	var expiredIDs []string
	if hostID > 0 {
		if hm := m.records[ownerID][hostID]; hm != nil {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					delete(hm, instanceID)
					expiredIDs = append(expiredIDs, instanceID)
				} else {
					target = r
				}
			}
		}
	} else {
		for hid, hm := range m.records[ownerID] {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					delete(hm, instanceID)
					expiredIDs = append(expiredIDs, instanceID)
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
		if st != nil && len(expiredIDs) > 0 && ownerID > 0 && resolvedHostID > 0 {
			ectx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = st.DeleteExitedAgents(ectx, ownerID, resolvedHostID, expiredIDs)
			cancel()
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
	if hostID > 0 {
		if hm := m.records[ownerID][hostID]; hm != nil {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					delete(hm, instanceID)
				} else {
					target = r
				}
			}
		}
	} else {
		for hid, hm := range m.records[ownerID] {
			if r, ok := hm[instanceID]; ok {
				if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
					delete(hm, instanceID)
					continue
				}
				target = r
				resolvedHostID = hid
				break
			}
		}
	}
	if target == nil {
		m.mu.Unlock()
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
			cp := cloneExitedAgent(*r)
			return true, &cp, nil
		}
	}
	return false, nil, nil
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

// maxLaunchSeqsForHost returns the highest persisted launch_seq per stablePaneID
// for (ownerID, hostID, backend, serverKey) so restart recovery never resets
// launchSeq back to 0 and collides with a historical instance.
func (m *exitedAgentManager) maxLaunchSeqsForHost(ctx context.Context, ownerID, hostID int64, backend, serverKey string) (map[string]int, bool) {
	if m == nil || ownerID <= 0 || hostID <= 0 {
		return nil, true
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	loaded := m.ensureLoadedLocked(ctx, ownerID, nowMs)
	hm := m.records[ownerID][hostID]
	var seqs map[string]int
	for _, r := range hm {
		if backend != "" && r.Backend != backend {
			continue
		}
		if serverKey != "" && r.ServerKey != "" && r.ServerKey != serverKey {
			continue
		}
		if r.StablePaneID == "" {
			continue
		}
		ls := r.LaunchSeq
		if ls <= 0 {
			ls = 1
		}
		if seqs == nil {
			seqs = map[string]int{}
		}
		if ls > seqs[r.StablePaneID] {
			seqs[r.StablePaneID] = ls
		}
	}
	m.mu.Unlock()
	return seqs, loaded
}

// pruneAllExpired deletes expired exited-agent records from both memory and SQLite.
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
	var evicted []evKey
	m.mu.Lock()
	for uid, byHost := range m.records {
		for hid := range byHost {
			if ev := m.pruneAndCapLocked(uid, hid, nowMs); len(ev) > 0 {
				evicted = append(evicted, evKey{ownerID: uid, hostID: hid, ids: ev})
			}
		}
	}
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil {
		m.writeMu.Lock()
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = st.PruneExitedAgents(pctx, nowMs)
		cancel()
		m.writeMu.Unlock()
	}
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
	m.mu.Unlock()
}

func (m *exitedAgentManager) forgetOwner(ownerID int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.records, ownerID)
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
	Agent          herdrAgent `json:"agent"`
}

// GET /api/exited-agents — returns retained exited-agent records for the
// signed-in user (including single-pane tmux sessions whose session already
// ended and records recovered after a gateway restart).
func (s *Server) apiListExitedAgents(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]any{"agents": []apiExitedAgentItem{}})
		return
	}
	u := currentUser(r)
	recs := s.exitedAgents.listForOwner(r.Context(), u.ID)
	hostNames := map[int64]string{}
	if s.store != nil && len(recs) > 0 {
		if hosts, err := s.store.ListHosts(r.Context(), u.ID); err == nil {
			for _, h := range hosts {
				hostNames[h.ID] = h.Name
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
		items = append(items, apiExitedAgentItem{
			HostID:         rec.HostID,
			HostName:       hname,
			Backend:        rec.Backend,
			MuxSession:     rec.MuxSession,
			SessionID:      rec.SessionID,
			WorkspaceID:    rec.WorkspaceID,
			WorkspaceLabel: rec.WorkspaceLabel,
			WorkspaceNum:   rec.WorkspaceNum,
			Agent:          exitedRecordToHerdrAgent(rec),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"agents": items})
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
		s.events.NotifyAgentsChanged(u.ID, rec.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"unread": marked})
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
