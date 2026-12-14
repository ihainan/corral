package web

import (
	"context"
	"crypto/rand"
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

// tmuxWrapperExitToCodeAndSignal converts a POSIX shell wait status ($?) from
// our tmux launch wrapper into an exit code and (for 128+N fatal signals) signal name.
func tmuxWrapperExitToCodeAndSignal(rawCode int) (*int, string) {
	c := rawCode
	if rawCode > 128 && rawCode <= 192 {
		if sig := posixSignalName(rawCode - 128); sig != "" {
			return &c, sig
		}
	}
	return &c, ""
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

// tmuxExitFileRecord represents one exit-status record written by the tmux
// launch wrapper into ${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits/<token>.
type tmuxExitFileRecord struct {
	Token     string
	ServerPID string
	PaneID    string
	ExitCode  int
	Signal    string
	UnixSec   int64
}

// tmuxReadExitFilesSnippet is a POSIX sh snippet (no user input) that prints
// valid Corral exit-status files from ~/.cache/corral/exits and removes them
// once collected (also cleaning stale >24h files).
const tmuxReadExitFilesSnippet = `_corral_edir="${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits"
if [ -d "$_corral_edir" ]; then
  _corral_ex=""
  _corral_cnt=0
  for _corral_ef in "$_corral_edir"/*; do
    [ -f "$_corral_ef" ] && [ ! -L "$_corral_ef" ] || continue
    case "$_corral_ef" in *.tmp) continue ;; esac
    _corral_cnt=$((_corral_cnt + 1))
    [ "$_corral_cnt" -le 64 ] || break
    if _corral_ln=$(head -n 1 "$_corral_ef" 2>/dev/null); then
      _corral_ex="${_corral_ex}${_corral_ln}
"
    fi
    rm -f "$_corral_ef" 2>/dev/null
  done
  [ -n "$_corral_ex" ] && printf 'tmuxexits=%s\0' "$_corral_ex"
fi`

func tmuxReadExitFilesCommand() string {
	return "/bin/sh -c " + quoteShellFixed(tmuxReadExitFilesSnippet)
}

func quoteShellFixed(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func parseTmuxExitFiles(raw string) []tmuxExitFileRecord {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []tmuxExitFileRecord
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 6 || f[0] != "v1" {
			continue
		}
		tok, srvPID, paneID, codeStr, tsStr := f[1], f[2], f[3], f[4], f[5]
		if !exitedTokenRE.MatchString(tok) || !tmuxPane.MatchString(paneID) {
			continue
		}
		if srvPID != "" {
			if _, err := strconv.ParseInt(srvPID, 10, 64); err != nil {
				continue
			}
		}
		ec, err := strconv.Atoi(codeStr)
		if err != nil || ec < 0 || ec > 255 {
			continue
		}
		ts, _ := strconv.ParseInt(tsStr, 10, 64)
		_, sig := tmuxWrapperExitToCodeAndSignal(ec)
		out = append(out, tmuxExitFileRecord{
			Token:     tok,
			ServerPID: srvPID,
			PaneID:    paneID,
			ExitCode:  ec,
			Signal:    sig,
			UnixSec:   ts,
		})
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

// exitedAgentManager manages bounded, monotonically merged, SQLite-persisted
// exited-agent records keyed by (ownerID, hostID, instanceID).
type exitedAgentManager struct {
	mu      sync.Mutex
	s       *Server
	loaded  map[int64]bool                                 // ownerID -> loaded from SQLite
	records map[int64]map[int64]map[string]*store.ExitedAgent // ownerID -> hostID -> instanceID -> record
}

func (m *exitedAgentManager) ensureLoadedLocked(ctx context.Context, ownerID int64, nowMs int64) {
	if m.records == nil {
		m.records = map[int64]map[int64]map[string]*store.ExitedAgent{}
	}
	if m.loaded == nil {
		m.loaded = map[int64]bool{}
	}
	if m.loaded[ownerID] {
		return
	}
	m.loaded[ownerID] = true
	if m.s == nil || m.s.store == nil || ownerID <= 0 {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	rows, err := m.s.store.ListExitedAgents(qctx, ownerID, nowMs)
	cancel()
	if err != nil {
		if m.s.log != nil {
			m.s.log.Warn("exited agents load failed", "owner", ownerID, "err", err)
		}
		return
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
		byHost[rc.HostID][rc.InstanceID] = &rc
	}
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
				// Stale older observation at equal confidence: ignore.
				shouldReplaceExit = false
			} else if r.Confidence == exitConfExplicit {
				// Already have explicit exit metadata: only enrich missing complementary code/signal.
				if r.ExitSignal == "" && in.ExitSignal != "" {
					r.ExitSignal = in.ExitSignal
					r.ExitAbnormal = true
					r.FailKind = "exit_signal:" + in.ExitSignal
					changed = true
				}
				if r.ExitCode == nil && in.ExitCode != nil {
					r.ExitCode = cloneIntPtr(in.ExitCode)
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
			}
			if r.ExitAbnormal {
				if r.FailKind == "" {
					r.FailKind = "exit_unknown"
				}
				if !wasAbnormal {
					// Upgraded from normal -> abnormal: allocate a fresh unread round so
					// any prior seen request cannot silence the newly confirmed failure.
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
				// Downgraded from inferred abnormal -> explicit normal (exit_code=0).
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
		if changed {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = st.UpsertExitedAgent(pctx, result)
			cancel()
		}
		if len(evicted) > 0 {
			ectx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = st.DeleteExitedAgents(ectx, in.OwnerID, in.HostID, evicted)
			cancel()
		}
	}
	return result, changed
}

// markSeen marks an exited instance as seen only if instanceID and round match
// (and session matches when both are non-empty).
func (m *exitedAgentManager) markSeen(ctx context.Context, ownerID int64, instanceID string, round int64, session string) (bool, *store.ExitedAgent, error) {
	if m == nil || instanceID == "" || round <= 0 {
		return false, nil, nil
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var target *store.ExitedAgent
	var hostID int64
	for hid, hm := range m.records[ownerID] {
		if r, ok := hm[instanceID]; ok {
			if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
				delete(hm, instanceID)
				continue
			}
			target = r
			hostID = hid
			break
		}
	}
	if target == nil || target.Seen || target.Round != round {
		m.mu.Unlock()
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

	if st != nil && ownerID > 0 && hostID > 0 {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := st.MarkExitedAgentSeen(pctx, ownerID, hostID, instanceID, round, nowMs, expiresAt, nowMs)
		cancel()
		if err != nil {
			return false, nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if hm := m.records[ownerID][hostID]; hm != nil {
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

// markUnread marks an exited instance (normal or abnormal) as unread so it
// re-enters "Needs you" until viewed again.
func (m *exitedAgentManager) markUnread(ctx context.Context, ownerID int64, instanceID string, session string) (bool, *store.ExitedAgent, error) {
	if m == nil || instanceID == "" {
		return false, nil, nil
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var target *store.ExitedAgent
	var hostID int64
	for hid, hm := range m.records[ownerID] {
		if r, ok := hm[instanceID]; ok {
			if r.ExpiresAt > 0 && nowMs >= r.ExpiresAt {
				delete(hm, instanceID)
				continue
			}
			target = r
			hostID = hid
			break
		}
	}
	if target == nil {
		m.mu.Unlock()
		return false, nil, nil
	}
	if session != "" && target.AgentSession != "" && target.AgentSession != session {
		m.mu.Unlock()
		return false, nil, nil
	}
	nextRound := target.Round
	if nextRound <= 0 {
		nextRound = 1
	}
	expiresAt := nowMs + exitedAgentUnseenAbnormalTTL.Milliseconds()
	st := (*store.Store)(nil)
	if m.s != nil {
		st = m.s.store
	}
	m.mu.Unlock()

	if st != nil && ownerID > 0 && hostID > 0 {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := st.MarkExitedAgentUnread(pctx, ownerID, hostID, instanceID, nextRound, expiresAt, nowMs)
		cancel()
		if err != nil {
			return false, nil, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if hm := m.records[ownerID][hostID]; hm != nil {
		if r, ok := hm[instanceID]; ok {
			r.Seen = false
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	var out []store.ExitedAgent
	for hid := range m.records[ownerID] {
		_ = m.pruneAndCapLocked(ownerID, hid, nowMs)
		for _, r := range m.records[ownerID][hid] {
			out = append(out, cloneExitedAgent(*r))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExitedAt != out[j].ExitedAt {
			return out[i].ExitedAt > out[j].ExitedAt
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
}

func (m *exitedAgentManager) listForScope(ctx context.Context, ownerID, hostID int64, backend, serverKey, sessionID string) []store.ExitedAgent {
	if m == nil {
		return nil
	}
	nowMs := exitedNow().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLoadedLocked(ctx, ownerID, nowMs)
	_ = m.pruneAndCapLocked(ownerID, hostID, nowMs)
	hm := m.records[ownerID][hostID]
	if len(hm) == 0 {
		return nil
	}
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
	sort.Slice(out, func(i, j int) bool {
		if out[i].ExitedAt != out[j].ExitedAt {
			return out[i].ExitedAt > out[j].ExitedAt
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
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

// POST /api/exited-agents/seen {"instance_id": "...", "round": N, "session": "..."}
func (s *Server) apiExitedAgentSeen(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]bool{"seen": false})
		return
	}
	var b struct {
		InstanceID string `json:"instance_id"`
		Round      int64  `json:"round"`
		Session    string `json:"session"`
	}
	if err := readJSON(r, &b); err != nil || !validExitInstanceID(b.InstanceID) || b.Round <= 0 || len(b.Session) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "instance_id and round are required")
		return
	}
	u := currentUser(r)
	marked, rec, err := s.exitedAgents.markSeen(r.Context(), u.ID, b.InstanceID, b.Round, b.Session)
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

// POST /api/exited-agents/unread {"instance_id": "...", "session": "..."}
func (s *Server) apiExitedAgentUnread(w http.ResponseWriter, r *http.Request) {
	if !s.exitedAgentsEnabled() {
		writeJSON(w, http.StatusOK, map[string]bool{"unread": false})
		return
	}
	var b struct {
		InstanceID string `json:"instance_id"`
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
	marked, rec, err := s.exitedAgents.markUnread(r.Context(), u.ID, b.InstanceID, b.Session)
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
// in-memory copy of an exited record and republishes its summary.
func (s *Server) syncExitedRecordStateToWatchers(ownerID int64, rec store.ExitedAgent) {
	if s == nil {
		return
	}
	if rec.Backend == store.PersistHerdr {
		s.herdrSocks.syncExitedSeenState(rec.InstanceID, rec.Seen, rec.Round, rec.ExpiresAt)
	} else if rec.Backend == store.PersistTmux {
		s.tmuxWatch.syncExitedRecord(ownerID, rec)
	}
}
