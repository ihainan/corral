package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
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
    for (raw_msg,) in c.execute('select chat_message from message_nodes where session_id = ? order by node_id desc limit 256', (sid,)):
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

type devinRejectMarkerStore struct {
	mu      sync.Mutex
	markers map[string]*devinPendingRejectMarker // key: requestID
}

func (m *devinRejectMarkerStore) put(reqID string, entry *devinPendingRejectMarker) {
	if reqID == "" || entry == nil || entry.marker == "" {
		return
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.markers == nil {
		m.markers = make(map[string]*devinPendingRejectMarker)
	}
	// Prune stale markers older than 5 minutes.
	for k, v := range m.markers {
		if now.Sub(v.createdAt) > 5*time.Minute {
			v.marker = ""
			delete(m.markers, k)
		}
	}
	m.markers[reqID] = entry
}

func (m *devinRejectMarkerStore) take(reqID string) *devinPendingRejectMarker {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.markers == nil {
		return nil
	}
	v, ok := m.markers[reqID]
	if !ok {
		return nil
	}
	delete(m.markers, reqID)
	return v
}

// Test hooks for read-only sessions.db rejection & tool_call_state verification.
var (
	devinVerifyMu              sync.RWMutex
	devinRejectionVerifyHook   func(ctx context.Context, hostID int64, sid, callID, marker string) (found, matched bool, toolCallState string)
	devinToolCallStateHook     func(ctx context.Context, hostID int64, sid, callID string) string
	devinRejectionVerifyDelays = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, 1 * time.Second, 2 * time.Second, 3 * time.Second}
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

func (s *Server) isHostDevinApprovalEnabled(ctx context.Context, ownerID, hostID int64) (bool, store.HostDevinApprovalState) {
	if s == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return false, store.HostDevinApprovalState{}
	}
	st, ok, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil || !ok {
		return false, store.HostDevinApprovalState{}
	}
	return st.Enabled && st.HookInstalled && !st.CircuitBroken, st
}

// syncHostDevinPolicy computes the current Devin admission verdict and online
// web client presence for (ownerID, hostID) and pushes it to corrald.
func (s *Server) syncHostDevinPolicy(ctx context.Context, ownerID, hostID int64, revokeReason string) {
	if s == nil || s.corrald == nil || s.store == nil || ownerID <= 0 || hostID <= 0 {
		return
	}
	if !s.corrald.SupportsDevinPermission(ownerID, hostID) {
		return
	}
	st, _, err := s.store.GetHostDevinApprovalState(ctx, ownerID, hostID)
	if err != nil {
		return
	}
	var disabledCaps map[string]bool
	if st.DevinVersion != "" {
		disabledCaps, _ = s.store.ListDisabledDevinCapabilities(ctx, st.DevinVersion)
	}
	adm := devinhook.EvaluateAdmission(devinhook.AdmissionInput{
		HostEnabled:      st.Enabled,
		HookInstalled:    st.HookInstalled,
		CorraldSupported: true,
		DevinVersion:     st.DevinVersion,
		DisabledCaps:     disabledCaps,
		OtherPermHooks:   st.OtherHooksDetected,
		CircuitBroken:    st.CircuitBroken,
		AcceptanceOpen:   s.devinApprovalAcceptanceOpen(),
	})
	webOnline := s.events != nil && s.events.HasOnlineWebClient(ownerID)
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, _ = s.corrald.DevinPolicy(pctx, ownerID, hostID, proto.DevinPolicyParams{
		Enabled:         st.Enabled && st.HookInstalled,
		WebOnline:       webOnline,
		DevinVersion:    st.DevinVersion,
		VersionAdmitted: adm.Allowed,
		AllowPermitted:  adm.AllowPermitted,
		CircuitBroken:   st.CircuitBroken,
		RevokeReason:    revokeReason,
	})
}

// onWebClientPresenceChanged notifies connected corrald daemons whenever a user's
// browser client count transitions between 0 and >=1 so Devin hooks immediately
// release when no web client is online (v4 三).
func (s *Server) onWebClientPresenceChanged(userID int64, online bool) {
	if s == nil || s.store == nil || s.corrald == nil || s.closed.Load() || userID <= 0 {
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
	if s == nil || s.store == nil || s.events == nil {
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
	tgt, ok := s.permHooks.lookupLaunch(ev.LaunchToken)
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		return
	}
	status := store.DevinDeliveryFailed
	if ev.Delivered {
		status = store.DevinDeliveryDelivered
	}
	if s.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.store.RecordDevinDelivery(ctx, store.DevinApprovalDelivery{
			HostID:         tgt.HostID,
			RequestID:      ev.ID,
			AgentSession:   ev.SessionID,
			ToolUseID:      ev.ToolUseID,
			LaunchInstance: hashLaunchInstance(ev.LaunchToken),
			Status:         status,
			ErrorDetail:    ev.Error,
			DeliveredAt:    ev.AtMs,
		})
		s.broadcastDevinApprovalReceipt(ctx, tgt.HostID, ev.ID, ev.SessionID, ev.ToolUseID)
		cancel()
	}
	s.wakeMatchingPermissionSessions(tgt)

	// If a web deny decision was confirmed delivered, start read-only sessions.db
	// verification for the per-request 128-bit marker (v5 §2).
	if ev.Delivered {
		if pm := s.devinRejectMarkers.take(ev.ID); pm != nil {
			s.startDevinRejectionVerify(pm)
		}
	} else {
		// Delivery explicitly failed: drop marker immediately.
		if pm := s.devinRejectMarkers.take(ev.ID); pm != nil {
			pm.marker = ""
		}
	}
}

func (s *Server) startDevinRejectionVerify(pm *devinPendingRejectMarker) {
	if s == nil || pm == nil || pm.marker == "" || s.closed.Load() {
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

		if !found {
			continue
		}
		if s.store != nil {
			uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
			if matched {
				_ = s.store.UpsertDevinExecution(uctx, store.DevinApprovalExecution{
					HostID:           pm.hostID,
					AgentSession:     pm.agentSession,
					ToolUseID:        pm.toolUseID,
					Outcome:          store.DevinOutcomeRejectedWeb,
					ToolCallState:    tcState,
					RejectionAdopted: true,
					UpdatedAt:        time.Now().UnixMilli(),
				})
			} else if tcState != "" {
				_ = s.store.UpsertDevinExecution(uctx, store.DevinApprovalExecution{
					HostID:        pm.hostID,
					AgentSession:  pm.agentSession,
					ToolUseID:     pm.toolUseID,
					ToolCallState: tcState,
					UpdatedAt:     time.Now().UnixMilli(),
				})
			}
			s.broadcastDevinApprovalReceipt(uctx, pm.hostID, "", pm.agentSession, pm.toolUseID)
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

func (s *Server) queryDevinToolCallState(ctx context.Context, ownerID, hostID int64, sid, callID string) string {
	devinVerifyMu.RLock()
	hook := devinToolCallStateHook
	devinVerifyMu.RUnlock()
	if hook != nil {
		return hook(ctx, hostID, sid, callID)
	}
	if !devinSessionID.MatchString(sid) {
		return ""
	}
	sess := s.findRunningSessionSSH(ownerID, hostID, "")
	if sess == nil || sess.Client() == nil {
		return ""
	}
	res, err := sshx.Exec(ctx, sess.Client(), dvToolCallStateCommand("", sid, callID), 2048, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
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

func (s *Server) onCorraldPermissionPostToolUse(refs []gw.HostUserRef, ev proto.PermissionPostToolUseEventData) {
	if s == nil || len(refs) == 0 || ev.ToolUseID == "" {
		return
	}
	tgt, ok := s.permHooks.lookupLaunch(ev.LaunchToken)
	if !ok || !hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Cross-check PostToolUse outcome with sessions.db tool_call_state (v5 §1.3, §2).
	tcState := s.queryDevinToolCallState(ctx, tgt.OwnerID, tgt.HostID, ev.SessionID, ev.ToolUseID)
	parsed := devinhook.PostToolUseOutcome{
		Kind:         ev.OutcomeKind,
		ExitCode:     ev.ExitCode,
		BackgroundID: ev.BackgroundID,
	}
	reconciled := devinhook.ReconcileOutcomeWithToolCallState(parsed, tcState)
	outcome := reconciled.Kind
	if ev.InputMismatch {
		outcome = store.DevinOutcomeInputMismatch
	}

	if s.store != nil {
		_ = s.store.UpsertDevinExecution(ctx, store.DevinApprovalExecution{
			HostID:        tgt.HostID,
			AgentSession:  ev.SessionID,
			ToolUseID:     ev.ToolUseID,
			RequestID:     ev.ID,
			Outcome:       outcome,
			ExitCode:      reconciled.ExitCode,
			BackgroundID:  reconciled.BackgroundID,
			ToolCallState: tcState,
			InputMismatch: ev.InputMismatch,
			UpdatedAt:     ev.AtMs,
		})
		if ev.InputMismatch {
			_ = s.store.TripHostDevinCircuitBreaker(ctx, tgt.OwnerID, tgt.HostID, "tool_input_mismatch")
		}
		s.broadcastDevinApprovalReceipt(ctx, tgt.HostID, ev.ID, ev.SessionID, ev.ToolUseID)
	}
	s.wakeMatchingPermissionSessions(tgt)
}

func (s *Server) onCorraldDevinCircuitBreak(refs []gw.HostUserRef, ev proto.DevinCircuitBreakEventData) {
	if s == nil || len(refs) == 0 {
		return
	}
	reason := strings.TrimSpace(ev.Reason)
	if reason == "" {
		reason = "tool_input_mismatch"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if tgt, ok := s.permHooks.lookupLaunch(ev.LaunchToken); ok && hasHostUserRef(refs, tgt.OwnerID, tgt.HostID) {
		if s.store != nil {
			_ = s.store.TripHostDevinCircuitBreaker(ctx, tgt.OwnerID, tgt.HostID, reason)
		}
		s.syncHostDevinPolicy(ctx, tgt.OwnerID, tgt.HostID, proto.PermissionReasonCircuitBreaker)
		s.wakeMatchingPermissionSessions(tgt)
		return
	}
	for _, ref := range refs {
		if ref.UserID <= 0 || ref.HostID <= 0 {
			continue
		}
		if s.store != nil {
			_ = s.store.TripHostDevinCircuitBreaker(ctx, ref.UserID, ref.HostID, reason)
		}
		s.syncHostDevinPolicy(ctx, ref.UserID, ref.HostID, proto.PermissionReasonCircuitBreaker)
	}
}

// GET /api/admin/devin-capabilities
func (s *Server) apiAdminGetDevinCapabilities(w http.ResponseWriter, r *http.Request) {
	versions := devinhook.WhitelistedVersions()
	var overrides []store.DevinCapabilityOverride
	if s.store != nil {
		overrides, _ = s.store.ListAllDevinCapabilityOverrides(r.Context())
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

// POST /api/admin/devin-capabilities/degrade
// Degrade-only endpoint called by cliprobe daily probes or administrators (v4 §3 二.9, task §4).
// It can ONLY disable failing capabilities and revoke in-flight pending Devin cards;
// it NEVER adds or auto-opens an unwhitelisted Devin version.
func (s *Server) apiAdminDegradeDevinCapabilities(w http.ResponseWriter, r *http.Request) {
	var b degradeDevinCapBody
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	ver := devinhook.ParseVersion(b.Version)
	if ver == "" {
		ver = strings.TrimSpace(b.Version)
	}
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
	reason := strings.TrimSpace(b.Reason)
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
		disabled, _ = s.store.ListDisabledDevinCapabilities(r.Context(), ver)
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
