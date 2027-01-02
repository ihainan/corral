package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihainan/corral/internal/corrald/gw"
	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// dvRejectionVerifyScript opens Devin CLI's sessions.db strictly read-only
// (mode=ro) and checks whether message_nodes has a role='tool' row with exact
// tool_call_id whose content starts with "Tool execution was rejected: " AND
// contains the exact per-request marker read from stdin (NEVER argv).
// Uses SQLite instr() prefilter across the full session (no 256-row truncation, P2-06).
// Outputs ONLY {"found":bool,"matched":bool,"tool_call_state":str} — never echoes the marker.
const dvRejectionVerifyScript = `import sys, json, os
try:
    import sqlite3
except ImportError:
    sys.stdout.write('{"found":false,"matched":false}\n'); sys.exit(0)
from urllib.parse import quote
db, sid, call_id = sys.argv[1], sys.argv[2], sys.argv[3]
marker = sys.stdin.read().strip()
if not db:
    base = os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share')
    db = os.path.join(base, 'devin', 'cli', 'sessions.db')
def out(o):
    sys.stdout.write(json.dumps(o, ensure_ascii=False, separators=(',', ':')) + '\n')
if not marker or len(marker) < 32 or not os.path.isfile(db) or os.path.islink(db):
    out({'found': False, 'matched': False}); sys.exit(0)
try:
    c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
    c.execute('PRAGMA busy_timeout = 5000')
    c.execute('begin')
    tc_state = ''
    try:
        r_tc = c.execute('select state from tool_call_state where session_id = ? and tool_call_id = ? limit 1', (sid, call_id)).fetchone()
        if r_tc and isinstance(r_tc[0], str):
            tc_state = r_tc[0]
    except sqlite3.Error:
        pass
    tag = '[corral:' + marker + ']'
    prefix = 'Tool execution was rejected: '
    found = False
    matched = False
    for (raw_msg,) in c.execute('select chat_message from message_nodes where session_id = ? and instr(chat_message, ?) > 0 order by node_id desc', (sid, call_id)):
        if not isinstance(raw_msg, str) or len(raw_msg) > (2 << 20):
            continue
        try:
            m = json.loads(raw_msg)
        except ValueError:
            continue
        if not isinstance(m, dict) or m.get('role') != 'tool':
            continue
        if m.get('tool_call_id') != call_id:
            continue
        found = True
        content = m.get('content')
        if isinstance(content, list):
            parts = []
            for p in content:
                if isinstance(p, dict) and isinstance(p.get('text'), str):
                    parts.append(p['text'])
                elif isinstance(p, str):
                    parts.append(p)
            content = '\n'.join(parts)
        if isinstance(content, str) and content.startswith(prefix) and tag in content:
            matched = True
            break
    out({'found': found, 'matched': matched, 'tool_call_state': tc_state})
except sqlite3.Error:
    out({'found': False, 'matched': False})
`

// dvToolCallStateScript reads ONLY tool_call_state for (session_id, tool_call_id)
// from Devin CLI's sessions.db strictly read-only (mode=ro) for v5 §1.3 / §2 cross-check.
const dvToolCallStateScript = `import sys, json, os
try:
    import sqlite3
except ImportError:
    sys.stdout.write('{"state":""}\n'); sys.exit(0)
from urllib.parse import quote
db, sid, call_id = sys.argv[1], sys.argv[2], sys.argv[3]
if not db:
    base = os.environ.get('XDG_DATA_HOME') or os.path.expanduser('~/.local/share')
    db = os.path.join(base, 'devin', 'cli', 'sessions.db')
def out(o):
    sys.stdout.write(json.dumps(o, ensure_ascii=False, separators=(',', ':')) + '\n')
if not os.path.isfile(db) or os.path.islink(db):
    out({'state': ''}); sys.exit(0)
try:
    c = sqlite3.connect('file:' + quote(db) + '?mode=ro', uri=True, timeout=5, isolation_level=None)
    c.execute('PRAGMA busy_timeout = 5000')
    c.execute('begin')
    st = ''
    try:
        r = c.execute('select state from tool_call_state where session_id = ? and tool_call_id = ? limit 1', (sid, call_id)).fetchone()
        if r and isinstance(r[0], str):
            st = r[0]
    except sqlite3.Error:
        pass
    out({'state': st})
except sqlite3.Error:
    out({'state': ''})
`

func dvRejectionVerifyCommand(db, sid, callID string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { printf '{"found":false,"matched":false}\n'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(dvRejectionVerifyScript) + ` "$@"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(sid) + " " + sshx.QuoteShell(callID)
}

func dvToolCallStateCommand(db, sid, callID string) string {
	sh := `command -v python3 >/dev/null 2>&1 || { printf '{"state":""}\n'; exit 0; }
exec python3 -I -c ` + sshx.QuoteShell(dvToolCallStateScript) + ` "$@"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " + sshx.QuoteShell(db) + " " + sshx.QuoteShell(sid) + " " + sshx.QuoteShell(callID)
}

type devinPendingRejectMarker struct {
	requestID    string
	marker       string
	hostID       int64
	ownerID      int64
	webSessionID string
	pane         string
	agentSession string
	toolUseID    string
	dbPath       string
	createdAt    time.Time
}

type devinRejectSlot struct {
	pm        *devinPendingRejectMarker
	delivered bool
	failed    bool
	started   bool
	createdAt time.Time
}

// devinRejectMarkerStore coordinates per-request 128-bit rejection markers with
// independent hook delivery confirmations without race conditions (P1-11):
// whichever of registerMarker() or markDelivered(true) arrives second atomically
// claims and returns the marker exactly once to trigger sessions.db verification.
type devinRejectMarkerStore struct {
	mu    sync.Mutex
	slots map[string]*devinRejectSlot // key: requestID
}

func (m *devinRejectMarkerStore) pruneLocked(now time.Time) {
	for k, v := range m.slots {
		if now.Sub(v.createdAt) > 10*time.Minute {
			if v.pm != nil {
				v.pm.marker = ""
			}
			delete(m.slots, k)
		}
	}
}

func (m *devinRejectMarkerStore) registerMarker(reqID string, entry *devinPendingRejectMarker) *devinPendingRejectMarker {
	if reqID == "" || entry == nil || entry.marker == "" {
		return nil
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots == nil {
		m.slots = make(map[string]*devinRejectSlot)
	}
	m.pruneLocked(now)
	slot, ok := m.slots[reqID]
	if !ok {
		m.slots[reqID] = &devinRejectSlot{pm: entry, createdAt: now}
		return nil
	}
	if slot.failed {
		entry.marker = ""
		delete(m.slots, reqID)
		return nil
	}
	if slot.delivered && !slot.started {
		slot.started = true
		delete(m.slots, reqID)
		return entry
	}
	slot.pm = entry
	return nil
}

func (m *devinRejectMarkerStore) markDelivered(reqID string, delivered bool) *devinPendingRejectMarker {
	if reqID == "" {
		return nil
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots == nil {
		m.slots = make(map[string]*devinRejectSlot)
	}
	m.pruneLocked(now)
	slot, ok := m.slots[reqID]
	if !ok {
		m.slots[reqID] = &devinRejectSlot{
			delivered: delivered,
			failed:    !delivered,
			createdAt: now,
		}
		return nil
	}
	if !delivered {
		slot.failed = true
		if slot.pm != nil {
			slot.pm.marker = ""
			slot.pm = nil
		}
		return nil
	}
	slot.delivered = true
	if slot.pm != nil && !slot.started {
		slot.started = true
		pm := slot.pm
		delete(m.slots, reqID)
		return pm
	}
	return nil
}

func (m *devinRejectMarkerStore) cancel(reqID string) {
	if reqID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if slot, ok := m.slots[reqID]; ok {
		if slot.pm != nil {
			slot.pm.marker = ""
		}
		delete(m.slots, reqID)
	}
}

type devinToolStateTask struct {
	ownerID      int64
	hostID       int64
	webSessionID string
	pane         string
	dbPath       string
	requestID    string
	agentSession string
	toolUseID    string
	parsed       devinhook.PostToolUseOutcome
	atMs         int64
}

// Test hooks and bounded backoff delays for read-only sessions.db verification.
var (
	devinVerifyMu            sync.RWMutex
	devinRejectionVerifyHook func(ctx context.Context, hostID int64, sid, callID, marker string) (found, matched bool, toolCallState string)
	devinToolCallStateHook   func(ctx context.Context, hostID int64, sid, callID string) string
	// P2-06: Bounded backoff spanning >60s to cover slow parallel hooks delaying sessions.db writes.
	devinRejectionVerifyDelays = []time.Duration{
		250 * time.Millisecond,
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		6 * time.Second,
		10 * time.Second,
		15 * time.Second,
		25 * time.Second,
	}
	devinPolicySeqCounter atomic.Uint64
)

func hashLaunchInstance(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("corral-devin-launch-v1:" + tok))
	return hex.EncodeToString(sum[:16])
}

// devinApprovalAcceptanceOpen reports whether the baseline whitelisted version
// (3000.17.20) is open for hosts that have explicitly enabled the toggle.
// Controlled by s.devinAcceptOverride (for tests) or CORRAL_DEVIN_APPROVAL_OPEN
// (default open once host opt-in & full capability/runtime checks pass; setting
// CORRAL_DEVIN_APPROVAL_OPEN=0 holds it closed until manually opened).
func (s *Server) devinApprovalAcceptanceOpen() bool {
	if s != nil && s.devinAcceptOverride != nil {
		return *s.devinAcceptOverride
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("CORRAL_DEVIN_APPROVAL_OPEN")))
	if v == "0" || v == "false" || v == "off" || v == "no" {
		return false
	}
	return true
}

// effectiveHostDevinCaps loads the host's Devin version and disabled capability
// overrides fail-closed (P1-15: any DB error returns empty/disabled CapabilitySet).
func (s *Server) effectiveHostDevinCaps(ctx context.Context, ownerID, hostID int64) (devinhook.CapabilitySet, store.HostDevinApprovalState, bool) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return devinhook.CapabilitySet{}, store.HostDevinApprovalState{}, false
	}
	st, ok, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil || !ok {
		return devinhook.CapabilitySet{}, store.HostDevinApprovalState{}, false
	}
	if st.DevinVersion == "" {
		return devinhook.CapabilitySet{}, st, false
	}
	disabled, derr := s.store.ListDisabledDevinCapabilities(ctx, st.DevinVersion)
	if derr != nil {
		// P1-15: fail closed when capability overrides cannot be read.
		return devinhook.CapabilitySet{}, st, false
	}
	caps, wl := devinhook.EffectiveCapabilities(st.DevinVersion, disabled)
	return caps, st, wl
}

const (
	devinToolStateWorkers  = 4
	devinToolStateQueueCap = 256
)

type devinToolStatePool struct {
	mu      sync.Mutex
	stopped bool
	ch      chan devinToolStateTask
	wg      sync.WaitGroup
}

func (p *devinToolStatePool) enqueue(s *Server, task devinToolStateTask) bool {
	if p == nil || s == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return false
	}
	if p.ch == nil {
		ch := make(chan devinToolStateTask, devinToolStateQueueCap)
		p.ch = ch
		for i := 0; i < devinToolStateWorkers; i++ {
			p.wg.Add(1)
			go func(work <-chan devinToolStateTask) {
				defer p.wg.Done()
				for item := range work {
					s.runDevinToolStateTask(item)
				}
			}(ch)
		}
	}
	// Non-blocking send under p.mu prevents any send-on-closed-channel race with shutdown().
	select {
	case p.ch <- task:
		return true
	default:
		return false
	}
}

func (p *devinToolStatePool) shutdown() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	ch := p.ch
	p.ch = nil
	p.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	p.wg.Wait()
}

// devinGatewayInstanceID returns a process-stable 128-bit random identifier for
// this gateway instance so corrald resets per-scope PolicySeq across gateway
// restarts and enforces cross-gateway release isolation (Round 3 §4/§5).
func (s *Server) devinGatewayInstanceID() string {
	if s == nil {
		return ""
	}
	s.devinGatewayIDOnce.Do(func() {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err == nil {
			s.devinGatewayID = hex.EncodeToString(buf[:])
		} else {
			s.devinGatewayID = hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
		}
	})
	return s.devinGatewayID
}

func (s *Server) devinPolicyScopeLock(ownerID, hostID int64) *sync.Mutex {
	k := [2]int64{ownerID, hostID}
	s.devinPolicyMu.Lock()
	defer s.devinPolicyMu.Unlock()
	if s.devinPolicyScopeLocks == nil {
		s.devinPolicyScopeLocks = make(map[[2]int64]*sync.Mutex)
	}
	mu, ok := s.devinPolicyScopeLocks[k]
	if !ok {
		mu = &sync.Mutex{}
		s.devinPolicyScopeLocks[k] = mu
	}
	return mu
}

// syncHostDevinPolicy computes the current scoped Devin admission verdict,
// effective capability set, and online web client presence for (ownerID, hostID)
// serialized per scope and pushes it to corrald (P1-06, P1-07, P1-15, Round 3 §4/§6).
func (s *Server) syncHostDevinPolicy(ctx context.Context, ownerID, hostID int64, revokeReason string) {
	s.syncHostDevinPolicyWithManaged(ctx, ownerID, hostID, revokeReason, nil)
}

func (s *Server) syncHostDevinPolicyWithManaged(ctx context.Context, ownerID, hostID int64, revokeReason string, managed []proto.DevinManagedDecision) {
	mgr := s.CorraldManager()
	if s == nil || mgr == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	if !mgr.SupportsDevinPermission(ownerID, hostID) {
		return
	}
	// Round 3 §4: Serialize snapshot generation + seq assignment + RPC per (ownerID, hostID).
	scopeMu := s.devinPolicyScopeLock(ownerID, hostID)
	scopeMu.Lock()
	defer scopeMu.Unlock()

	st, _, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil {
		return
	}
	var disabledCaps map[string]bool
	capErr := false
	if st.DevinVersion != "" {
		var derr error
		disabledCaps, derr = s.store.ListDisabledDevinCapabilities(ctx, st.DevinVersion)
		if derr != nil {
			// P1-15: fail closed if disabled capability table query fails.
			capErr = true
		}
	}
	adm := devinhook.EvaluateAdmission(devinhook.AdmissionInput{
		HostEnabled:      st.Enabled,
		HookInstalled:    st.HookInstalled,
		CorraldSupported: true,
		DevinVersion:     st.DevinVersion,
		DisabledCaps:     disabledCaps,
		OtherPermHooks:   st.OtherHooksDetected,
		CircuitBroken:    st.CircuitBroken || capErr,
		AcceptanceOpen:   s.devinApprovalAcceptanceOpen(),
	})
	webOnline := s.events != nil && s.events.HasOnlineWebClient(ownerID)
	seq := devinPolicySeqCounter.Add(1)
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = mgr.DevinPolicy(pctx, ownerID, hostID, proto.DevinPolicyParams{
		Scope:             proto.DevinScopeKey(ownerID, hostID),
		GatewayInstanceID: s.devinGatewayInstanceID(),
		PolicySeq:         seq,
		Enabled:           st.Enabled && st.HookInstalled && !capErr,
		WebOnline:         webOnline,
		DevinVersion:      st.DevinVersion,
		VersionAdmitted:   adm.Allowed,
		AllowPermitted:    adm.AllowPermitted,
		Capabilities:      adm.Capabilities,
		CircuitBroken:     st.CircuitBroken,
		CircuitGen:        st.CircuitGen,
		RevokeReason:      revokeReason,
		ManagedDecisions:  managed,
	})
}

// resyncDevinOnCorraldConnect pushes current scoped Devin policies (including
// live online web client status and in-flight managed decisions) and restores
// surviving pinned launch bindings whenever a gateway connects or reconnects
// to corrald (P1-06, P2-04, Round 3 §3/§11/§13).
func (s *Server) resyncDevinOnCorraldConnect(ctx context.Context, refs []gw.HostUserRef) {
	mgr := s.CorraldManager()
	if s == nil || s.store == nil || mgr == nil || len(refs) == 0 {
		return
	}
	gwID := s.devinGatewayInstanceID()
	now := time.Now()
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		if !mgr.SupportsDevinPermission(ref.UserID, ref.HostID) {
			continue
		}
		scope := proto.DevinScopeKey(ref.UserID, ref.HostID)
		bindings, err := s.store.ListDevinLaunchBindingsForHost(ctx, ref.UserID, ref.HostID, 7*24*time.Hour)
		if err != nil {
			bindings = nil
		}
		// Map launch_instance hash -> raw launchToken for surviving bindings (Round 3 §11).
		liveTokByHash := make(map[string]string, len(bindings))
		for _, b := range bindings {
			if !b.ProcBound {
				// Round 3 §3: Never restore an unpinned binding past the 60s claim window!
				if now.Sub(time.UnixMilli(b.CreatedAt)) > 60*time.Second {
					_ = s.store.DeleteDevinLaunchBinding(ctx, b.LaunchToken)
					s.permHooks.removeLaunch(b.LaunchToken)
					continue
				}
			}
			bctx, bcancel := context.WithTimeout(ctx, 2*time.Second)
			res, berr := mgr.DevinBind(bctx, ref.UserID, ref.HostID, proto.DevinBindParams{
				LaunchToken:       b.LaunchToken,
				Scope:             scope,
				GatewayInstanceID: gwID,
				RequirePinned:     b.ProcBound,
				PinnedDevinPID:    b.DevinPID,
				PinnedDevinStart:  b.DevinStart,
				PinnedACPPID:      b.ACPPID,
				PinnedACPStart:    b.ACPStart,
				PinNow:            !b.ProcBound,
				Mode:              b.Mode,
				HerdrSocket:       b.HerdrSocket,
				HerdrWorkspace:    b.HerdrWorkspace,
				Pane:              b.Pane,
				TmuxSocket:        b.TmuxSocket,
				TmuxSessionID:     b.TmuxSessionID,
				TmuxPane:          b.TmuxPane,
				WebSessionID:      b.WebSessionID,
				DevinVersion:      b.DevinVersion,
				ConfigHash:        b.ConfigHash,
			})
			bcancel()
			if berr == nil && res != nil && !res.OK && b.ProcBound {
				// Pinned process exited while corrald was down -> prune stale binding (Round 3 §3).
				_ = s.store.DeleteDevinLaunchBinding(ctx, b.LaunchToken)
				s.permHooks.removeLaunch(b.LaunchToken)
				continue
			}
			s.permHooks.restoreDevinLaunch(b)
			liveTokByHash[hashLaunchInstance(b.LaunchToken)] = b.LaunchToken
			if berr == nil && res != nil && res.OK {
				if res.ProcBound && !b.ProcBound {
					_ = s.store.UpdateDevinLaunchBindingProc(ctx, b.LaunchToken, res.DevinPID, res.DevinStart, res.ACPPID, res.ACPStart)
				} else {
					// Round 3 §13: Keep active >24h sessions alive in SQLite.
					_ = s.store.TouchDevinLaunchBinding(ctx, b.LaunchToken)
				}
			}
		}

		// Round 3 §11: Collect recent in-flight allow submissions whose PostToolUse
		// has not yet arrived so corrald re-hydrates decidedByReq after restart.
		var managed []proto.DevinManagedDecision
		if len(liveTokByHash) > 0 {
			if subs, serr := s.store.ListInFlightDevinSubmissionsForHost(ctx, ref.UserID, ref.HostID, now.Add(-4*time.Hour).UnixMilli(), 512); serr == nil {
				for _, sub := range subs {
					tok := liveTokByHash[sub.LaunchInstance]
					if tok == "" {
						continue
					}
					managed = append(managed, proto.DevinManagedDecision{
						RequestID:     sub.RequestID,
						LaunchToken:   tok,
						SessionID:     sub.AgentSession,
						ToolUseID:     sub.ToolUseID,
						ToolName:      sub.ToolName,
						ToolInputHash: sub.ToolInputHash,
						Behavior:      sub.Behavior,
					})
				}
			}
		}
		s.syncHostDevinPolicyWithManaged(ctx, ref.UserID, ref.HostID, "", managed)
	}
}

// lookupDevinLaunch resolves a Devin launch token from in-memory permHooks
// first, falling back to SQLite devin_launch_bindings so gateway restarts or
// cache evictions never strand running Devin sessions (P2-04).
func (s *Server) lookupDevinLaunch(ctx context.Context, tok string) (permLaunchTarget, bool) {
	if s == nil || strings.TrimSpace(tok) == "" {
		return permLaunchTarget{}, false
	}
	if tgt, ok := s.permHooks.lookupLaunch(tok); ok {
		return tgt, true
	}
	if s.store != nil {
		rec, err := s.store.GetDevinLaunchBinding(ctx, tok)
		if err == nil && rec != nil {
			if tgt, ok := s.permHooks.restoreDevinLaunch(*rec); ok {
				return tgt, true
			}
		}
	}
	return permLaunchTarget{}, false
}

// onWebClientPresenceChanged notifies connected corrald daemons whenever a user's
// browser client count transitions between 0 and >=1 so Devin hooks immediately
// release when no web client is online (v4 三, P1-06).
func (s *Server) onWebClientPresenceChanged(userID int64, online bool) {
	if s == nil || s.store == nil || s.CorraldManager() == nil || s.closed.Load() || userID <= 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		states, err := s.store.ListEnabledHostDevinStates(ctx)
		if err != nil {
			return
		}
		revokeReason := ""
		if !online {
			revokeReason = proto.PermissionReasonNoWebClient
		}
		for _, st := range states {
			if st.OwnerID != userID {
				continue
			}
			s.syncHostDevinPolicy(ctx, st.OwnerID, st.HostID, revokeReason)
		}
	}()
}

// broadcastDevinApprovalReceipt sends the reconciled Devin receipt to authorized
// viewers of the matching Corral session (if running).
func (s *Server) broadcastDevinApprovalReceipt(ctx context.Context, hostID int64, reqID, agentSession, toolUseID string) {
	if s == nil || !s.approvalReceiptsOn() || s.store == nil || s.events == nil || reqID == "" {
		return
	}
	rec, err := s.store.GetDevinApprovalRecord(ctx, hostID, reqID, agentSession, toolUseID)
	if err != nil || rec == nil {
		return
	}
	receipt := rec.ToApprovalReceipt()
	if s.terms == nil {
		return
	}
	for _, sess := range s.terms.Running(rec.Submission.OwnerID, rec.Submission.HostID) {
		if sess.ID == rec.Submission.SessionID {
			viewers := s.approvalReceiptViewers(sess)
			s.events.BroadcastApprovalReceipt(viewers, receipt)
			return
		}
	}
}

func (s *Server) onCorraldPermissionDelivered(refs []gw.HostUserRef, ev proto.PermissionDeliveredEventData) {
	if s == nil || len(refs) == 0 || ev.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tgt, ok := s.lookupDevinLaunch(ctx, ev.LaunchToken)
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		return
	}
	status := store.DevinDeliveryFailed
	if ev.Delivered {
		status = store.DevinDeliveryDelivered
	}
	if s.store != nil {
		if err := s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID:         tgt.HostID,
			RequestID:      ev.ID,
			AgentSession:   ev.SessionID,
			ToolUseID:      ev.ToolUseID,
			LaunchInstance: hashLaunchInstance(ev.LaunchToken),
			Status:         status,
			ErrorDetail:    ev.Error,
			DeliveredAt:    ev.AtMs,
		}); err != nil && s.log != nil {
			s.log.Warn("record devin delivery failed", "request_id", ev.ID, "err", err)
		}
		s.broadcastDevinApprovalReceipt(ctx, tgt.HostID, ev.ID, ev.SessionID, ev.ToolUseID)
	}
	s.wakeMatchingPermissionSessions(tgt)

	// P1-11: Race-free coordination with Decide(deny). Whichever finishes second
	// claims the marker once and starts read-only sessions.db verification.
	if pm := s.devinRejectMarkers.markDelivered(ev.ID, ev.Delivered); pm != nil {
		s.startDevinRejectionVerify(pm)
	}
}

func (s *Server) startDevinRejectionVerify(pm *devinPendingRejectMarker) {
	if s == nil || pm == nil || pm.marker == "" || pm.requestID == "" || s.closed.Load() {
		return
	}
	// P1-15 / Round 3 §12: Must strictly require whitelisted AND rejection_adoption=true.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	caps, _, wl := s.effectiveHostDevinCaps(ctx, pm.ownerID, pm.hostID)
	cancel()
	if !wl || !caps.RejectionAdoption {
		pm.marker = ""
		return
	}
	s.receiptVerifyWg.Add(1)
	go func() {
		defer s.receiptVerifyWg.Done()
		defer func() { pm.marker = "" }()
		s.runDevinRejectionVerify(pm)
	}()
}

func (s *Server) runDevinRejectionVerify(pm *devinPendingRejectMarker) {
	devinVerifyMu.RLock()
	delays := append([]time.Duration(nil), devinRejectionVerifyDelays...)
	hook := devinRejectionVerifyHook
	devinVerifyMu.RUnlock()

	for _, wait := range delays {
		if s.closed.Load() {
			return
		}
		if wait > 0 {
			t := time.NewTimer(wait)
			<-t.C
		}
		if s.closed.Load() {
			return
		}
		// Re-check rejection_adoption capability before each probe (P1-15, Round 3 §12).
		cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
		caps, _, wl := s.effectiveHostDevinCaps(cctx, pm.ownerID, pm.hostID)
		ccancel()
		if !wl || !caps.RejectionAdoption {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var (
			found, matched bool
			tcState        string
		)
		if hook != nil {
			found, matched, tcState = hook(ctx, pm.hostID, pm.agentSession, pm.toolUseID, pm.marker)
		} else {
			found, matched, tcState = s.queryDevinRejectionRecord(ctx, pm)
		}
		cancel()

		// Round 3 §14: Do NOT return early on found && !matched — an older row
		// with the same tool_call_id may exist while our new rejection row is
		// still flushing to sessions.db. Keep retrying until matched or window ends.
		if !found || !matched {
			continue
		}
		// Re-verify rejection_adoption immediately before writing adoption evidence (Round 3 §12).
		wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
		caps2, _, wl2 := s.effectiveHostDevinCaps(wctx, pm.ownerID, pm.hostID)
		wcancel()
		if !wl2 || !caps2.RejectionAdoption {
			return
		}
		if s.store != nil {
			uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.store.UpsertDevinExecution(uctx, store.DevinApprovalExecution{
				HostID:           pm.hostID,
				RequestID:        pm.requestID,
				AgentSession:     pm.agentSession,
				ToolUseID:        pm.toolUseID,
				Outcome:          store.DevinOutcomeRejectedWeb,
				ToolCallState:    tcState,
				RejectionAdopted: true,
				UpdatedAt:        time.Now().UnixMilli(),
			})
			s.broadcastDevinApprovalReceipt(uctx, pm.hostID, pm.requestID, pm.agentSession, pm.toolUseID)
			ucancel()
		}
		return
	}
}

func (s *Server) findRunningSessionSSH(ownerID, hostID int64, webSessionID string) *term.Session {
	if s == nil || s.terms == nil {
		return nil
	}
	var fallback *term.Session
	for _, sess := range s.terms.Running(ownerID, hostID) {
		if sess.Client() == nil {
			continue
		}
		if webSessionID != "" && sess.ID == webSessionID {
			return sess
		}
		if fallback == nil {
			fallback = sess
		}
	}
	return fallback
}

func (s *Server) queryDevinRejectionRecord(ctx context.Context, pm *devinPendingRejectMarker) (found, matched bool, tcState string) {
	if !devinSessionID.MatchString(pm.agentSession) {
		return false, false, ""
	}
	sess := s.findRunningSessionSSH(pm.ownerID, pm.hostID, pm.webSessionID)
	if sess == nil || sess.Client() == nil {
		return false, false, ""
	}
	cmd := dvRejectionVerifyCommand(pm.dbPath, pm.agentSession, pm.toolUseID)
	res, err := sshx.Exec(ctx, sess.Client(), cmd, 4096, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second, Stdin: strings.NewReader(pm.marker + "\n")})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return false, false, ""
	}
	var parsed struct {
		Found         bool   `json:"found"`
		Matched       bool   `json:"matched"`
		ToolCallState string `json:"tool_call_state"`
	}
	if json.Unmarshal(bytes.TrimSpace(res.Out), &parsed) != nil {
		return false, false, ""
	}
	return parsed.Found, parsed.Matched, parsed.ToolCallState
}

func (s *Server) queryDevinToolCallState(ctx context.Context, ownerID, hostID int64, webSessionID, dbPath, sid, callID string) string {
	devinVerifyMu.RLock()
	hook := devinToolCallStateHook
	devinVerifyMu.RUnlock()
	if hook != nil {
		return hook(ctx, hostID, sid, callID)
	}
	if !devinSessionID.MatchString(sid) {
		return ""
	}
	sess := s.findRunningSessionSSH(ownerID, hostID, webSessionID)
	if sess == nil || sess.Client() == nil {
		return ""
	}
	res, err := sshx.Exec(ctx, sess.Client(), dvToolCallStateCommand(dbPath, sid, callID), 2048, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil || len(bytes.TrimSpace(res.Out)) == 0 {
		return ""
	}
	var parsed struct {
		State string `json:"state"`
	}
	if json.Unmarshal(bytes.TrimSpace(res.Out), &parsed) != nil {
		return ""
	}
	return strings.TrimSpace(parsed.State)
}

// enqueueDevinToolStateCheck dispatches tool_call_state cross-checking to the
// bounded 4-worker / 256-slot pool off corrald's event loop (P2-07, Round 3 §15).
func (s *Server) enqueueDevinToolStateCheck(task devinToolStateTask) {
	if s == nil || s.closed.Load() || s.store == nil || task.requestID == "" {
		return
	}
	_ = s.devinToolStatePool.enqueue(s, task)
}

func (s *Server) runDevinToolStateTask(task devinToolStateTask) {
	if s == nil || s.closed.Load() || s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	tcState := s.queryDevinToolCallState(ctx, task.ownerID, task.hostID, task.webSessionID, task.dbPath, task.agentSession, task.toolUseID)
	cancel()
	if tcState == "" || s.closed.Load() {
		return
	}
	// Re-check execution_result capability before writing reconciled state (Round 3 §12).
	uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer ucancel()
	caps, _, wl := s.effectiveHostDevinCaps(uctx, task.ownerID, task.hostID)
	if !wl || !caps.ExecutionResult {
		return
	}
	reconciled := devinhook.ReconcileOutcomeWithToolCallState(task.parsed, tcState)
	_ = s.store.UpsertDevinExecution(uctx, store.DevinApprovalExecution{
		HostID:        task.hostID,
		RequestID:     task.requestID,
		AgentSession:  task.agentSession,
		ToolUseID:     task.toolUseID,
		Outcome:       reconciled.Kind,
		ExitCode:      reconciled.ExitCode,
		BackgroundID:  reconciled.BackgroundID,
		ToolCallState: tcState,
		UpdatedAt:     task.atMs + 1,
	})
	s.broadcastDevinApprovalReceipt(uctx, task.hostID, task.requestID, task.agentSession, task.toolUseID)
}

func (s *Server) onCorraldPermissionPostToolUse(refs []gw.HostUserRef, ev proto.PermissionPostToolUseEventData) {
	if s == nil || len(refs) == 0 || ev.ToolUseID == "" || ev.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tgt, ok := s.lookupDevinLaunch(ctx, ev.LaunchToken)
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		return
	}
	if s.store == nil {
		return
	}

	// P1-01: Only record execution outcomes for managed web-submitted approval instances.
	existingRec, err := s.store.GetDevinApprovalRecord(ctx, tgt.HostID, ev.ID, ev.SessionID, ev.ToolUseID)
	if err != nil || existingRec == nil {
		return
	}

	// P1-14: Secondary gateway-side tamper verification using persisted tool_input_hash
	// even if corrald's in-memory decided cache evicted the entry.
	inputMismatch := ev.InputMismatch
	if !inputMismatch && existingRec.Submission.ToolInputHash != "" {
		gotSHA := strings.TrimSpace(ev.ToolInputSHA)
		if gotSHA == "" && len(ev.ToolInput) > 0 {
			gotSHA = devinhook.ToolInputSHA256(ev.ToolInput)
		}
		if gotSHA == "" || gotSHA != existingRec.Submission.ToolInputHash {
			inputMismatch = true
		}
	}

	// P1-15 / Round 3 §12: Must strictly require whitelisted AND execution_result=true
	// (tamper detection inputMismatch remains independent and always active).
	caps, _, wl := s.effectiveHostDevinCaps(ctx, tgt.OwnerID, tgt.HostID)
	execResultEnabled := wl && caps.ExecutionResult

	parsed := devinhook.PostToolUseOutcome{
		Kind:         ev.OutcomeKind,
		ExitCode:     ev.ExitCode,
		BackgroundID: ev.BackgroundID,
	}
	outcome := parsed.Kind
	if inputMismatch {
		outcome = store.DevinOutcomeInputMismatch
		parsed.ExitCode = nil
		parsed.BackgroundID = ""
	} else if !execResultEnabled {
		outcome = store.DevinOutcomeUnknown
		parsed.ExitCode = nil
		parsed.BackgroundID = ""
	}

	if err := s.store.UpsertDevinExecution(ctx, store.DevinApprovalExecution{
		HostID:        tgt.HostID,
		RequestID:     ev.ID,
		AgentSession:  ev.SessionID,
		ToolUseID:     ev.ToolUseID,
		Outcome:       outcome,
		ExitCode:      parsed.ExitCode,
		BackgroundID:  parsed.BackgroundID,
		InputMismatch: inputMismatch,
		UpdatedAt:     ev.AtMs,
	}); err != nil && s.log != nil {
		s.log.Warn("upsert devin execution failed", "request_id", ev.ID, "err", err)
	}

	if inputMismatch {
		// P1-07 / Round 3 §5: Trip circuit breaker across ALL shared host records
		// using an independent bounded context per ref so one slow sync cannot starve others.
		for _, ref := range refs {
			if ref.UserID <= 0 || ref.HostID <= 0 {
				continue
			}
			rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.store.TripHostDevinCircuitBreaker(rctx, ref.UserID, ref.HostID, "tool_input_mismatch")
			s.syncHostDevinPolicy(rctx, ref.UserID, ref.HostID, proto.PermissionReasonCircuitBreaker)
			rcancel()
		}
	}

	s.broadcastDevinApprovalReceipt(ctx, tgt.HostID, ev.ID, ev.SessionID, ev.ToolUseID)
	s.wakeMatchingPermissionSessions(tgt)

	// P2-07 / Round 3 §15: Run sessions.db tool_call_state cross-check asynchronously
	// using the fixed dbPath snapshotted at decision submission time (NEVER reading a
	// pane's live st.log that may have switched to another session), via bounded worker pool.
	if !inputMismatch && execResultEnabled && (outcome == store.DevinOutcomeCompleted || outcome == store.DevinOutcomeFailed) {
		s.enqueueDevinToolStateCheck(devinToolStateTask{
			ownerID:      tgt.OwnerID,
			hostID:       tgt.HostID,
			webSessionID: existingRec.Submission.SessionID,
			pane:         existingRec.Submission.Pane,
			dbPath:       existingRec.Submission.DBPath,
			requestID:    ev.ID,
			agentSession: ev.SessionID,
			toolUseID:    ev.ToolUseID,
			parsed:       parsed,
			atMs:         ev.AtMs,
		})
	}
}

func (s *Server) onCorraldDevinCircuitBreak(refs []gw.HostUserRef, ev proto.DevinCircuitBreakEventData) {
	if s == nil || len(refs) == 0 {
		return
	}
	reason := strings.TrimSpace(ev.Reason)
	if reason == "" {
		reason = "tool_input_mismatch"
	}

	// P1-07 / Round 3 §5: Persist circuit break & sync policy across EVERY shared
	// host record with an independent bounded timeout per ref.
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		if s.store != nil {
			_ = s.store.TripHostDevinCircuitBreaker(rctx, ref.UserID, ref.HostID, reason)
		}
		s.syncHostDevinPolicy(rctx, ref.UserID, ref.HostID, proto.PermissionReasonCircuitBreaker)
		rcancel()
	}
	lctx, lcancel := context.WithTimeout(context.Background(), 3*time.Second)
	if tgt, ok := s.lookupDevinLaunch(lctx, ev.LaunchToken); ok {
		s.wakeMatchingPermissionSessions(tgt)
	}
	lcancel()
}

// registerDevinLaunchBinding persists the Devin launch token routing metadata
// in SQLite (P2-04) and pushes the scoped binding + latest policy to corrald
// (P1-05, P1-07). When pinNow is true, performs bounded short retries (4 x 250ms)
// until devin acp is spawned and persists the pinned (DevinPID, DevinStart,
// ACPPID, ACPStart) identity to SQLite (Round 3 §3).
func (s *Server) registerDevinLaunchBinding(
	ctx context.Context,
	sess *term.Session,
	how agentStart,
	mode, herdrSocket, herdrWS, pane, tmuxSock, tmuxSess, tmuxSID, tmuxPane string,
	pinNow bool,
) {
	if s == nil || sess == nil || strings.TrimSpace(how.permHookLaunch) == "" {
		return
	}
	scope := proto.DevinScopeKey(sess.OwnerID, sess.HostID)
	gwID := s.devinGatewayInstanceID()
	if s.store != nil {
		bctx, bcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.store.SaveDevinLaunchBinding(bctx, store.DevinLaunchBindingRecord{
			LaunchToken:    how.permHookLaunch,
			OwnerID:        sess.OwnerID,
			HostID:         sess.HostID,
			Mode:           mode,
			HerdrSocket:    herdrSocket,
			HerdrWorkspace: herdrWS,
			Pane:           pane,
			TmuxSocket:     tmuxSock,
			TmuxSessionID:  tmuxSID,
			TmuxPane:       tmuxPane,
			WebSessionID:   sess.ID,
			DevinVersion:   how.devinLiveVersion,
			ConfigHash:     how.devinConfigHash,
			CreatedAt:      time.Now().UnixMilli(),
		})
		bcancel()
	}
	if mgr := s.CorraldManager(); mgr != nil {
		params := proto.DevinBindParams{
			LaunchToken:       how.permHookLaunch,
			Scope:             scope,
			GatewayInstanceID: gwID,
			Mode:              mode,
			HerdrSocket:       herdrSocket,
			HerdrWorkspace:    herdrWS,
			Pane:              pane,
			TmuxSocket:        tmuxSock,
			TmuxSessionID:     tmuxSID,
			TmuxPane:          tmuxPane,
			WebSessionID:      sess.ID,
			PinNow:            pinNow,
			DevinVersion:      how.devinLiveVersion,
			ConfigHash:        how.devinConfigHash,
		}
		attempts := 1
		if pinNow {
			attempts = 4
		}
		var pinned *proto.DevinBindResult
		for i := 0; i < attempts; i++ {
			if i > 0 {
				t := time.NewTimer(250 * time.Millisecond)
				select {
				case <-ctx.Done():
					t.Stop()
				case <-t.C:
				}
			}
			pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
			res, err := mgr.DevinBind(pctx, sess.OwnerID, sess.HostID, params)
			pcancel()
			if err == nil && res != nil && res.ProcBound {
				pinned = res
				break
			}
			if !pinNow {
				break
			}
		}
		if pinned != nil && pinned.ProcBound && s.store != nil {
			uctx, ucancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.store.UpdateDevinLaunchBindingProc(uctx, how.permHookLaunch, pinned.DevinPID, pinned.DevinStart, pinned.ACPPID, pinned.ACPStart)
			ucancel()
		}
		sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
		s.syncHostDevinPolicy(sctx, sess.OwnerID, sess.HostID, "")
		scancel()
	}
}

// cleanupDevinLaunch revokes a launch token from in-memory routing, SQLite,
// and corrald when agent startup fails (P1-05).
func (s *Server) cleanupDevinLaunch(ctx context.Context, ownerID, hostID int64, kind, tok string) {
	if s == nil {
		return
	}
	s.permHooks.removeLaunch(tok)
	if kind != "devin" || strings.TrimSpace(tok) == "" {
		return
	}
	if s.store != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.store.DeleteDevinLaunchBinding(dctx, tok)
		dcancel()
	}
	if mgr := s.CorraldManager(); mgr != nil {
		uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = mgr.DevinBind(uctx, ownerID, hostID, proto.DevinBindParams{
			LaunchToken: tok,
			Scope:       proto.DevinScopeKey(ownerID, hostID),
			Unbind:      true,
		})
		ucancel()
	}
}

// GET /api/admin/devin-capabilities and GET /api/v1/admin/devin-capabilities
func (s *Server) apiAdminGetDevinCapabilities(w http.ResponseWriter, r *http.Request) {
	versions := devinhook.WhitelistedVersions()
	var overrides []store.DevinCapabilityOverride
	if s.store != nil {
		var err error
		overrides, err = s.store.ListAllDevinCapabilityOverrides(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "failed to load capability overrides")
			return
		}
	}
	effective := make(map[string]devinhook.CapabilitySet, len(versions))
	for _, ver := range versions {
		dis := make(map[string]bool)
		for _, ov := range overrides {
			if ov.DevinVersion == ver && ov.Disabled {
				dis[ov.Capability] = true
			}
		}
		caps, _ := devinhook.EffectiveCapabilities(ver, dis)
		effective[ver] = caps
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"acceptance_open":      s.devinApprovalAcceptanceOpen(),
		"whitelisted_versions": versions,
		"all_capabilities":     devinhook.AllCapabilities,
		"effective":            effective,
		"overrides":            overrides,
	})
}

type degradeDevinCapBody struct {
	Version      string   `json:"version"`
	Capability   string   `json:"capability,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Source       string   `json:"source,omitempty"`
}

// POST /api/admin/devin-capabilities/degrade and POST /api/v1/admin/devin-capabilities/degrade
// Degrade-only endpoint called by cliprobe daily probes (via admin Bearer PAT) or
// browser administrators (v4 §3 二.9, task §4, P1-16, P2-10).
// It can ONLY disable failing capabilities on an exact whitelisted version and
// revoke in-flight pending Devin cards; it NEVER adds or auto-opens new versions.
func (s *Server) apiAdminDegradeDevinCapabilities(w http.ResponseWriter, r *http.Request) {
	var b degradeDevinCapBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	// P2-10: Exact raw version validation (never truncate 3000.17.20.1 / +build / -rc1).
	ver := strings.TrimSpace(b.Version)
	targetCaps := append([]string(nil), b.Capabilities...)
	if strings.TrimSpace(b.Capability) != "" {
		targetCaps = append(targetCaps, strings.TrimSpace(b.Capability))
	}
	if ver == "" || len(targetCaps) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "version and capabilities are required")
		return
	}
	if !devinhook.IsVersionWhitelisted(ver) {
		writeError(w, http.StatusBadRequest, "version_not_whitelisted", "version is not in the Devin structured approval whitelist")
		return
	}
	for _, c := range targetCaps {
		if !devinhook.ValidCapability(strings.TrimSpace(c)) {
			writeError(w, http.StatusBadRequest, "bad_request", "unknown capability: "+c)
			return
		}
	}
	source := strings.TrimSpace(b.Source)
	if source == "" {
		source = "cliprobe"
	}
	reason := devinhook.StripRejectMarker(strings.TrimSpace(b.Reason))
	if reason == "" {
		reason = "probe_degraded"
	}

	if s.store != nil {
		for _, c := range targetCaps {
			if err := s.store.DisableDevinCapability(r.Context(), ver, strings.TrimSpace(c), reason, source); err != nil {
				writeError(w, http.StatusInternalServerError, "store_error", err.Error())
				return
			}
		}
		// Immediately sync policy and revoke in-flight pending cards on affected hosts.
		if states, err := s.store.ListEnabledHostDevinStates(r.Context()); err == nil {
			for _, st := range states {
				if st.DevinVersion == ver || st.DevinVersion == "" {
					s.syncHostDevinPolicy(r.Context(), st.OwnerID, st.HostID, proto.PermissionReasonCircuitBreaker)
				}
			}
		}
	}

	s.audit(r, "admin.devin_capability_degrade", ver, map[string]any{
		"version":      ver,
		"capabilities": targetCaps,
		"reason":       reason,
		"source":       source,
	})
	var disabled map[string]bool
	if s.store != nil {
		var derr error
		disabled, derr = s.store.ListDisabledDevinCapabilities(r.Context(), ver)
		if derr != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "failed to verify updated capability state")
			return
		}
	}
	caps, whitelisted := devinhook.EffectiveCapabilities(ver, disabled)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"version":      ver,
		"whitelisted":  whitelisted,
		"capabilities": caps,
		"degrade_only": true,
	})
}

// orphanDevinReleaseRef returns the unique local (ownerID, hostID) HostUserRef
// that owns an unroutable pending Devin request from this exact gateway instance.
// Requests owned by another gateway instance or another scope on a shared corrald
// are never released (Round 3 §5).
func (s *Server) orphanDevinReleaseRef(refs []gw.HostUserRef, req proto.PermissionRequestInfo) (gw.HostUserRef, bool) {
	if s == nil || req.ID == "" {
		return gw.HostUserRef{}, false
	}
	reqGW := strings.TrimSpace(req.GatewayInstanceID)
	reqScope := strings.TrimSpace(req.Scope)
	if reqGW == "" || reqGW != s.devinGatewayInstanceID() || reqScope == "" {
		return gw.HostUserRef{}, false
	}
	for _, ref := range refs {
		if ref.UserID > 0 && ref.HostID > 0 && proto.DevinScopeKey(ref.UserID, ref.HostID) == reqScope {
			return ref, true
		}
	}
	return gw.HostUserRef{}, false
}
