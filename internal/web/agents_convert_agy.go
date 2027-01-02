package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// strKeyedMutex serializes concurrent transport conversions per (owner, host, sid)
// while allowing concurrent ACP sends via non-blocking shared read locks (tryRLock).
type strKeyedMutex struct {
	mu    sync.Mutex
	locks map[string]*sync.RWMutex
}

func (k *strKeyedMutex) get(key string) *sync.RWMutex {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*sync.RWMutex)
	}
	m, ok := k.locks[key]
	if !ok {
		m = &sync.RWMutex{}
		k.locks[key] = m
	}
	k.mu.Unlock()
	return m
}

func (k *strKeyedMutex) lock(key string) func() {
	m := k.get(key)
	m.Lock()
	return m.Unlock
}

func (k *strKeyedMutex) tryRLock(key string) (func(), bool) {
	m := k.get(key)
	if !m.TryRLock() {
		return nil, false
	}
	return m.RUnlock, true
}

func convertLockKey(ownerID, hostID int64, sid string) string {
	return fmt.Sprintf("%d:%d:%s", ownerID, hostID, strings.ToLower(strings.TrimSpace(sid)))
}

var errConvertSSHBusy = errors.New("ssh_busy")

const (
	zeroUUIDString         = "00000000-0000-0000-0000-000000000000"
	convertBusyTokenTTL    = 5 * time.Minute
	convertStopWaitTimeout = 5 * time.Second
	convertOpTimeout       = 45 * time.Second
)

type convertBusyState struct {
	TurnActive         bool
	TurnID             string
	PendingPermissions int
	ActiveSubagents    int
	BgCmds             int
}

func (b convertBusyState) isBusy() bool {
	return b.TurnActive || b.PendingPermissions > 0 || b.ActiveSubagents > 0 || b.BgCmds > 0
}

func (b convertBusyState) fingerprint() string {
	return fmt.Sprintf("t=%t:id=%s:p=%d:s=%d:c=%d", b.TurnActive, b.TurnID, b.PendingPermissions, b.ActiveSubagents, b.BgCmds)
}

func acpSnapTurnID(snap proto.AgyACPSessionSnap) string {
	if snap.Live != nil {
		return strings.TrimSpace(snap.Live.TurnID)
	}
	return ""
}

type convertTerminalAgyInfo struct {
	PID           int64
	Start         int64
	SID           string
	CWD           string
	Model         string
	Mode          string
	Effort        string
	Sandbox       bool
	SandboxKnown  bool
	Busy          convertBusyState
	HerdrSocket   string
	HerdrShellPID int
	HerdrFgPGID   int
}

// convertAgyTestOps allows deterministic unit testing of bidirectional
// conversion without spawning real SSH/herdr/tmux processes. Nil in production.
type convertAgyTestOps struct {
	inspectTerminal func(ctx context.Context, sess *term.Session, pane string) (*convertTerminalAgyInfo, error)
	agyPlainScreen  func(ctx context.Context, sess *term.Session, socket, pane string) ([]byte, error)
	stopTerminal    func(ctx context.Context, sess *term.Session, pane string, info *convertTerminalAgyInfo) error
	rollbackStart   func(ctx context.Context, sess *term.Session, pane string, sid string, info *convertTerminalAgyInfo) error
	spawnACP        func(ctx context.Context, ownerID, hostID int64, dir, resumeSID, label, model, effort, mode string, sandbox bool) (*spawnACPResult, error)
	closeACP        func(ctx context.Context, ownerID, hostID int64, sid, expectedInst string) error
	verifyUnlocked  func(ctx context.Context, ownerID, hostID int64, sid string) error
	launchTerminal  func(ctx context.Context, targetSess *term.Session, sid string, snap proto.AgyACPSessionSnap) (newPane string, err error)
	nowFn           func() time.Time
}

func (s *Server) convertNow() time.Time {
	if s != nil && s.convertOps != nil && s.convertOps.nowFn != nil {
		return s.convertOps.nowFn()
	}
	return time.Now()
}

func (s *Server) convertTokenMAC(ts int64, ownerID, hostID int64, sid, instance, targetMode, turnState string) string {
	mac := hmac.New(sha256.New, s.v1TargetFallbackKey[:])
	fmt.Fprintf(mac, "agy-convert-v1|%d|%d|%d|%s|%s|%s|%s",
		ts, ownerID, hostID, strings.ToLower(sid), instance, targetMode, turnState)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) mintConvertBusyToken(ownerID, hostID int64, sid, instance, targetMode string, busy convertBusyState) string {
	ts := s.convertNow().Unix()
	sig := s.convertTokenMAC(ts, ownerID, hostID, sid, instance, targetMode, busy.fingerprint())
	return fmt.Sprintf("%d.%s", ts, sig)
}

func (s *Server) verifyConvertBusyToken(tok string, ownerID, hostID int64, sid, instance, targetMode string, busy convertBusyState) bool {
	tsStr, sigHex, ok := strings.Cut(strings.TrimSpace(tok), ".")
	if !ok || tsStr == "" || sigHex == "" {
		return false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return false
	}
	now := s.convertNow().Unix()
	if now-ts < -5 || time.Duration(now-ts)*time.Second > convertBusyTokenTTL {
		return false
	}
	want := s.convertTokenMAC(ts, ownerID, hostID, sid, instance, targetMode, busy.fingerprint())
	return hmac.Equal([]byte(sigHex), []byte(want))
}

func (s *Server) writeConvertBusyConfirm(w http.ResponseWriter, ownerID, hostID int64, sid, instance, targetMode string, busy convertBusyState) {
	tok := s.mintConvertBusyToken(ownerID, hostID, sid, instance, targetMode, busy)
	writeErrorExtra(w, http.StatusConflict, "agent_busy_confirm",
		"Antigravity agent is currently active or waiting; confirm conversion to interrupt and switch transport",
		map[string]any{
			"confirm_busy_token":  tok,
			"turn_active":         busy.TurnActive,
			"pending_permissions": busy.PendingPermissions,
			"active_subagents":    busy.ActiveSubagents,
			"bg_cmds":             busy.BgCmds,
		})
}

// POST /api/sessions/{id}/agents/convert-mode
// Bidirectional precondition-guarded conversion between Antigravity Terminal
// mode and Antigravity ACP native mode.
func (s *Server) apiConvertAgentMode(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Pane             string `json:"pane"`
		ExpectedSID      string `json:"expected_sid"`
		ExpectedInstance string `json:"expected_instance"`
		TargetMode       string `json:"target_mode"`
		TargetSessionID  string `json:"target_session_id"`
		TargetMux        string `json:"target_mux"`
		ConfirmBusyToken string `json:"confirm_busy_token"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	b.Pane = strings.TrimSpace(b.Pane)
	b.ExpectedSID = strings.ToLower(strings.TrimSpace(b.ExpectedSID))
	b.ExpectedInstance = strings.TrimSpace(b.ExpectedInstance)
	b.TargetMode = strings.TrimSpace(b.TargetMode)
	b.TargetSessionID = strings.TrimSpace(b.TargetSessionID)
	b.TargetMux = strings.TrimSpace(b.TargetMux)
	b.ConfirmBusyToken = strings.TrimSpace(b.ConfirmBusyToken)

	if b.TargetMode != persistACP && b.TargetMode != "terminal" {
		writeError(w, http.StatusBadRequest, "bad_request", "target_mode must be acp or terminal")
		return
	}
	if b.TargetMux != "" && b.TargetMux != store.PersistHerdr && b.TargetMux != store.PersistTmux {
		writeError(w, http.StatusBadRequest, "bad_request", "target_mux must be herdr or tmux")
		return
	}
	if b.ExpectedSID == "" || b.ExpectedSID == zeroUUIDString || !sessionUUID.MatchString(b.ExpectedSID) {
		writeError(w, http.StatusConflict, "session_not_committed", "Antigravity session ID is not committed yet; send at least one message before converting")
		return
	}

	// Serialize per (ownerID, hostID, expectedSID) in-process.
	lockKey := convertLockKey(u.ID, sess.HostID, b.ExpectedSID)
	unlock := s.convertAgyLocks.lock(lockKey)
	defer unlock()

	ctx, cancel := context.WithTimeout(r.Context(), convertOpTimeout)
	defer cancel()

	if b.TargetMode == persistACP {
		if sess.CurrentPersistence() == persistACP {
			writeError(w, http.StatusConflict, "already_in_mode", "session is already running in Antigravity ACP mode")
			return
		}
		if b.Pane == "" || !validSessionPane(sess.CurrentPersistence(), b.Pane) {
			writeError(w, http.StatusBadRequest, "bad_request", "valid pane id is required")
			return
		}
		s.convertTerminalToACP(ctx, w, r, u, sess, b.Pane, b.ExpectedSID, b.ExpectedInstance, b.ConfirmBusyToken)
		return
	}

	// target_mode == "terminal"
	if sess.CurrentPersistence() != persistACP {
		writeError(w, http.StatusConflict, "already_in_mode", "session is already running in terminal mode")
		return
	}
	s.convertACPToTerminal(ctx, w, r, u, sess, b.ExpectedSID, b.ExpectedInstance, b.TargetSessionID, b.TargetMux, b.ConfirmBusyToken)
}

func (s *Server) convertTerminalToACP(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	u *store.User,
	sess *term.Session,
	pane, expectedSID, expectedInstance, confirmBusyToken string,
) {
	// Verify ACP readiness on host BEFORE touching the running terminal agent!
	if s.convertOps == nil || s.convertOps.spawnACP == nil {
		avail, reason := s.agyACPReadinessForHostID(ctx, u.ID, sess.HostID)
		if !avail {
			writeErrorExtra(w, http.StatusConflict, reason, "Antigravity ACP is not available on this host", map[string]any{"reason": reason})
			return
		}
	}

	var (
		info *convertTerminalAgyInfo
		err  error
	)
	if s.convertOps != nil && s.convertOps.inspectTerminal != nil {
		info, err = s.convertOps.inspectTerminal(ctx, sess, pane)
	} else {
		info, err = s.inspectTerminalAgyForConvert(ctx, sess, pane)
	}
	if err != nil || info == nil {
		writeError(w, http.StatusConflict, "agent_not_found", "could not inspect live Antigravity CLI process in this pane")
		return
	}
	if info.SID != "" && !strings.EqualFold(info.SID, expectedSID) {
		writeError(w, http.StatusConflict, "session_mismatch", "pane is running a different Antigravity session")
		return
	}
	liveInstance := ""
	if info.PID > 0 {
		if info.Start > 0 {
			liveInstance = fmt.Sprintf("%d:%d", info.PID, info.Start)
		} else {
			liveInstance = strconv.FormatInt(info.PID, 10)
		}
	}
	if expectedInstance != "" && !s.matchesTerminalExpectedInstance(u.ID, sess, pane, expectedSID, expectedInstance, info, liveInstance) {
		writeError(w, http.StatusConflict, "instance_mismatch", "terminal process instance changed; reload and try again")
		return
	}
	tokenInstance := liveInstance
	if tokenInstance == "" {
		tokenInstance = expectedInstance
	}

	if info.Busy.isBusy() && !s.verifyConvertBusyToken(confirmBusyToken, u.ID, sess.HostID, expectedSID, tokenInstance, persistACP, info.Busy) {
		s.writeConvertBusyConfirm(w, u.ID, sess.HostID, expectedSID, tokenInstance, persistACP, info.Busy)
		return
	}

	// Default sandbox=true for safety when process argv did not prove sandbox=false.
	sandbox := true
	if info.SandboxKnown {
		sandbox = info.Sandbox
	}
	cwd := strings.TrimSpace(info.CWD)
	if cwd == "" {
		cwd = "~"
	}

	// Suppress false "exited abnormally" alerts during intentional conversion stop.
	srvKey := sess.Info().InboxServerKey
	s.markIntentionalRestart(u.ID, sess.HostID, srvKey, pane, info.PID, restartSuppressTTL)

	// Acquire remote persistent convert flock around stop + resume when running on real SSH.
	var remoteLockRelease func()
	if mgr := s.CorraldManager(); s.convertOps == nil && mgr != nil && sess.Client() != nil {
		if tgt, ok := mgr.AgyACPWorkerTargetForHost(u.ID, sess.HostID); ok && tgt.StateDir != "" {
			rel, lerr := acquireRemoteConvertLock(ctx, sess.Client(), tgt.StateDir, expectedSID)
			if lerr != nil {
				writeError(w, http.StatusConflict, "conversion_in_progress", "another conversion for this session is already in progress on the host")
				return
			}
			remoteLockRelease = rel
		}
	}
	if remoteLockRelease != nil {
		defer remoteLockRelease()
	}

	// Stop TUI agy and wait up to 5s for exit + presence lock release.
	if s.convertOps != nil && s.convertOps.stopTerminal != nil {
		err = s.convertOps.stopTerminal(ctx, sess, pane, info)
	} else {
		err = s.stopTerminalAgyForConvert(ctx, sess, pane, expectedSID, info)
	}
	if err != nil {
		writeError(w, http.StatusConflict, "stop_failed", "could not stop terminal Antigravity process cleanly: "+err.Error())
		return
	}

	// Start detached ACP worker with --resume <expectedSID>.
	var spawned *spawnACPResult
	if s.convertOps != nil && s.convertOps.spawnACP != nil {
		spawned, err = s.convertOps.spawnACP(ctx, u.ID, sess.HostID, cwd, expectedSID, "", info.Model, info.Effort, info.Mode, sandbox)
	} else {
		spawned, err = s.spawnAgyACPWorkerRemote(ctx, u.ID, sess.HostID, cwd, expectedSID, "", info.Model, info.Effort, info.Mode, sandbox, false, "", sess.Client())
	}
	if err != nil {
		// Rollback safety: restart `agy --conversation <sid>` in the original terminal pane!
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer rbCancel()
		var rbErr error
		if s.convertOps != nil && s.convertOps.rollbackStart != nil {
			rbErr = s.convertOps.rollbackStart(rbCtx, sess, pane, expectedSID, info)
		} else {
			rbErr = s.rollbackTerminalAgyStart(rbCtx, sess, pane, expectedSID, info, sandbox)
		}
		var extra map[string]any
		if rbErr != nil {
			if s.log != nil {
				s.log.Warn("convert Terminal->ACP rollback failed", "session", sess.ID, "pane", pane, "sid", expectedSID, "err", rbErr)
			}
			extra = map[string]any{"rollback_failed": true}
		}
		writeSpawnACPErrorExtra(w, err, extra)
		return
	}

	obsID := ""
	if spawned.ObsSess != nil {
		obsID = spawned.ObsSess.ID
	} else {
		obsID = term.ObservedSessionID(term.ObservedIdentity{HostID: sess.HostID, MuxKind: persistACP, SessionID: expectedSID})
	}
	s.recordAgyLaunchBinding(ctx, u.ID, sess.HostID, expectedSID, persistACP)
	s.audit(r, "agents.convert_mode", sess.HostName, map[string]any{
		"from_session": sess.ID,
		"to_session":   obsID,
		"target_mode":  persistACP,
		"acp_sid":      expectedSID,
		"outcome":      "ok",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"session_id": obsID,
		"pane":       persistACP,
		"acp_sid":    expectedSID,
		"transport":  persistACP,
	})
}

func (s *Server) convertACPToTerminal(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	u *store.User,
	sess *term.Session,
	expectedSID, expectedInstance, targetSessionID, targetMux, confirmBusyToken string,
) {
	acpSID := ""
	if sess.IdentityTuple != nil {
		acpSID = strings.ToLower(strings.TrimSpace(sess.IdentityTuple.SessionID))
	}
	if acpSID == "" || acpSID != expectedSID {
		writeError(w, http.StatusConflict, "session_mismatch", "ACP session ID does not match expected_sid")
		return
	}

	var snap proto.AgyACPSessionSnap
	if mgr := s.CorraldManager(); mgr != nil {
		if got, err := mgr.AgyACPGet(ctx, u.ID, sess.HostID, acpSID); err == nil && got != nil {
			snap = *got
		}
	}
	if snap.SID == "" && s.observer != nil {
		if cached, ok := s.observer.GetACPSnap(u.ID, sess.HostID, acpSID); ok {
			snap = cached
		}
	}
	if snap.SID == "" {
		writeError(w, http.StatusNotFound, "not_found", "ACP session is no longer active")
		return
	}
	if expectedInstance != "" && snap.WorkerInstanceID != "" && expectedInstance != snap.WorkerInstanceID {
		writeError(w, http.StatusConflict, "instance_mismatch", "ACP worker instance changed; reload and try again")
		return
	}

	// Compute busy state for ACP session (binding TurnID so a token minted for
	// Turn A cannot be reused if Turn B starts with identical counts, R3-#1).
	busy := convertBusyState{
		TurnActive:         snap.Phase == proto.AgyACPPhaseStreaming || snap.Phase == proto.AgyACPPhaseDraining,
		TurnID:             acpSnapTurnID(snap),
		PendingPermissions: len(snap.PendingPermissions),
	}
	if st := s.convos.peek(convoStateKey(sess, persistACP)); st != nil {
		st.mu.Lock()
		if st.parser != nil {
			for _, run := range st.parser.Running() {
				if run.Kind == "agent" {
					busy.ActiveSubagents++
				} else {
					busy.BgCmds++
				}
			}
		}
		st.mu.Unlock()
	}
	if busy.isBusy() && !s.verifyConvertBusyToken(confirmBusyToken, u.ID, sess.HostID, expectedSID, snap.WorkerInstanceID, "terminal", busy) {
		s.writeConvertBusyConfirm(w, u.ID, sess.HostID, expectedSID, snap.WorkerInstanceID, "terminal", busy)
		return
	}

	// Resolve target herdr/tmux session on the SAME host BEFORE stopping ACP!
	targetSess, err := s.resolveConvertTargetMuxSession(ctx, u.ID, sess.HostID, targetSessionID, targetMux)
	if err != nil {
		writeError(w, http.StatusConflict, "mux_unavailable", err.Error())
		return
	}
	// Pre-verify herdr socket reachability BEFORE stopping ACP so an unreachable
	// mux fails cleanly without tearing down the live ACP worker (P1-5).
	if s.convertOps == nil && targetSess.CurrentPersistence() == store.PersistHerdr {
		sock := s.herdrSocks.get(targetSess.ID)
		if sock == "" {
			sock, _ = targetSess.CurrentHerdrIdentity()
		}
		if sock == "" || targetSess.Client() == nil {
			writeError(w, http.StatusConflict, "mux_unavailable", "herdr socket is unavailable on this host")
			return
		}
		hc, derr := herdr.DialWait(ctx, targetSess.Client(), sock, 2*time.Second)
		if derr != nil {
			if errors.Is(derr, sshx.ErrBusy) {
				writeError(w, http.StatusServiceUnavailable, "ssh_busy", "SSH session is busy; retry conversion in a moment")
				return
			}
			writeError(w, http.StatusConflict, "mux_unavailable", "cannot reach herdr on target terminal session")
			return
		}
		_ = hc.Close()
	}

	// Acquire remote convert lock when running on real SSH.
	var remoteLockRelease func()
	if mgr := s.CorraldManager(); s.convertOps == nil && mgr != nil && targetSess.Client() != nil {
		if tgt, ok := mgr.AgyACPWorkerTargetForHost(u.ID, sess.HostID); ok && tgt.StateDir != "" {
			rel, lerr := acquireRemoteConvertLock(ctx, targetSess.Client(), tgt.StateDir, expectedSID)
			if lerr != nil {
				writeError(w, http.StatusConflict, "conversion_in_progress", "another conversion for this session is already in progress on the host")
				return
			}
			remoteLockRelease = rel
		}
	}
	if remoteLockRelease != nil {
		defer remoteLockRelease()
	}

	// Stop ACP worker cleanly & wait for lock release. When confirm_busy_token
	// was not provided, set RequireIdle=true so any prompt/permission that arrived
	// after our snapshot check aborts close without killing the live ACP worker (P1-6).
	requireIdle := confirmBusyToken == ""
	if s.convertOps != nil && s.convertOps.closeACP != nil {
		err = s.convertOps.closeACP(ctx, u.ID, sess.HostID, expectedSID, snap.WorkerInstanceID)
	} else if mgr := s.CorraldManager(); mgr != nil {
		_, err = mgr.AgyACPClose(ctx, u.ID, sess.HostID, proto.AgyACPCloseParams{
			SID:              expectedSID,
			ExpectedInstance: snap.WorkerInstanceID,
			ForceCancel:      !requireIdle,
			RequireIdle:      requireIdle,
		})
	} else {
		err = errors.New("corrald unavailable")
	}
	if err != nil {
		if isAgyACPBusyErr(err) {
			// Worker became busy concurrently: re-read snapshot and issue confirm_busy_token!
			latestBusy := busy
			latestBusy.TurnActive = true
			if mgr := s.CorraldManager(); mgr != nil {
				if fresh, ferr := mgr.AgyACPGet(ctx, u.ID, sess.HostID, expectedSID); ferr == nil && fresh != nil {
					latestBusy.TurnActive = fresh.Phase == proto.AgyACPPhaseStreaming || fresh.Phase == proto.AgyACPPhaseDraining || latestBusy.TurnActive
					latestBusy.TurnID = acpSnapTurnID(*fresh)
					latestBusy.PendingPermissions = len(fresh.PendingPermissions)
				}
			}
			s.writeConvertBusyConfirm(w, u.ID, sess.HostID, expectedSID, snap.WorkerInstanceID, "terminal", latestBusy)
			return
		}
		writeError(w, http.StatusBadGateway, "acp_close_failed", "could not close ACP worker cleanly: "+err.Error())
		return
	}
	if s.observer != nil {
		s.observer.RemoveACPSession(u.ID, sess.HostID, expectedSID)
	}

	// Verify session & presence locks are unlocked before starting TUI agy.
	if s.convertOps != nil && s.convertOps.verifyUnlocked != nil {
		if uerr := s.convertOps.verifyUnlocked(ctx, u.ID, sess.HostID, expectedSID); uerr != nil {
			writeErrorExtra(w, http.StatusConflict, "presence_locked", uerr.Error(), map[string]any{"acp_closed_resume_sid": expectedSID})
			return
		}
	} else if targetSess.Client() != nil {
		_ = waitRemotePresenceUnlocked(ctx, targetSess.Client(), expectedSID, 3*time.Second)
	}

	// Launch `agy --conversation <sid>` in target herdr/tmux session!
	var newPane string
	if s.convertOps != nil && s.convertOps.launchTerminal != nil {
		newPane, err = s.convertOps.launchTerminal(ctx, targetSess, expectedSID, snap)
	} else {
		newPane, err = s.launchConvertedTerminalAgy(ctx, targetSess, expectedSID, snap)
	}
	if err != nil {
		if errors.Is(err, errConvertSSHBusy) {
			writeErrorExtra(w, http.StatusServiceUnavailable, "ssh_busy", "SSH session was busy while starting terminal Antigravity CLI", map[string]any{"acp_closed_resume_sid": expectedSID})
			return
		}
		writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", "could not launch Antigravity CLI in terminal: "+err.Error(), map[string]any{"acp_closed_resume_sid": expectedSID})
		return
	}

	s.recordAgyLaunchBinding(ctx, u.ID, sess.HostID, expectedSID, newPane)
	s.audit(r, "agents.convert_mode", sess.HostName, map[string]any{
		"from_session": sess.ID,
		"to_session":   targetSess.ID,
		"pane":         newPane,
		"target_mode":  "terminal",
		"acp_sid":      expectedSID,
		"outcome":      "ok",
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"session_id": targetSess.ID,
		"pane":       newPane,
		"acp_sid":    expectedSID,
		"transport":  "terminal",
	})
}

func (s *Server) resolveConvertTargetMuxSession(ctx context.Context, ownerID, hostID int64, targetSessionID, targetMux string) (*term.Session, error) {
	isValidMux := func(sess *term.Session) bool {
		if sess == nil || sess.HostID != hostID || sess.State() != term.StateRunning {
			return false
		}
		// Never target an unattached observed session (obs_...): /t/obs_... cannot
		// open a live terminal WS without first attaching a real terminal session (R2-#6).
		if strings.HasPrefix(sess.ID, "obs_") || sess.Observed {
			return false
		}
		p := sess.CurrentPersistence()
		if p != store.PersistHerdr && p != store.PersistTmux {
			return false
		}
		if targetMux != "" && p != targetMux {
			return false
		}
		return true
	}

	if targetSessionID != "" {
		sess, err := s.resolveWorkSession(ownerID, targetSessionID)
		if err != nil || !isValidMux(sess) {
			return nil, errors.New("target terminal mux session is not available on this host")
		}
		return sess, nil
	}

	// Only auto-pick attached live herdr/tmux sessions on the same host (never unattached obs_*).
	var best *term.Session
	if s.terms != nil {
		for _, rs := range s.terms.Running(ownerID, hostID) {
			if !isValidMux(rs) {
				continue
			}
			if best == nil || (rs.CurrentPersistence() == store.PersistHerdr && best.CurrentPersistence() != store.PersistHerdr) {
				best = rs
			}
		}
	}
	if best != nil {
		return best, nil
	}

	return nil, errors.New("no attached herdr or tmux terminal session found on this host; open a terminal session first")
}

func (s *Server) inspectTerminalAgyForConvert(ctx context.Context, sess *term.Session, pane string) (*convertTerminalAgyInfo, error) {
	info := &convertTerminalAgyInfo{}
	if st := s.convos.peek(convoStateKey(sess, pane)); st != nil {
		st.mu.Lock()
		if st.bind != nil {
			info.PID = st.bind.PID
			info.Start = st.bind.Start
			info.SID = strings.ToLower(strings.TrimSpace(st.bind.Session))
			info.CWD = st.bind.cwd
		}
		if st.status == "busy" || strings.HasPrefix(st.status, "waiting:") {
			info.Busy.TurnActive = true
		}
		if st.parser != nil {
			m := st.meta()
			if m.Model != "" {
				info.Model = m.Model
			}
			if m.Mode != "" {
				info.Mode = uiModeToACP(m.Mode)
			}
			if m.Effort != "" {
				info.Effort = m.Effort
			}
			for _, run := range st.parser.Running() {
				if run.Kind == "agent" {
					info.Busy.ActiveSubagents++
				} else {
					info.Busy.BgCmds++
				}
			}
		}
		st.mu.Unlock()
	}

	// Count any pending structured permissions for this pane.
	pctx := s.permSessionCtx(sess, pane)
	if reqs, _ := s.permHooks.matchAllForConversation(pctx, "", ""); len(reqs) > 0 {
		info.Busy.PendingPermissions = len(reqs)
	}

	if sess.CurrentPersistence() == store.PersistHerdr {
		sock := s.herdrSocks.get(sess.ID)
		if sock == "" {
			sock, _ = sess.CurrentHerdrIdentity()
		}
		info.HerdrSocket = sock
		if sock != "" && sess.Client() != nil {
			if c, err := herdr.DialWait(ctx, sess.Client(), sock, 2*time.Second); err == nil {
				if pi, perr := c.PaneProcessInfo(ctx, pane); perr == nil && pi != nil {
					info.HerdrShellPID = pi.ShellPID
					info.HerdrFgPGID = pi.ForegroundProcessGroupID
					var agyArgv []string
					var matchedPID int
					var matched bool
					for _, fp := range pi.ForegroundProcesses {
						if info.PID == 0 && fp.PID > 0 {
							info.PID = int64(fp.PID)
						}
						if info.CWD == "" && fp.Cwd != "" {
							info.CWD = fp.Cwd
						}
						if len(fp.Argv) > 0 && len(agyArgv) == 0 {
							agyArgv = fp.Argv
						}
						if inferRestartKindFromProc(fp.Name, fp.Argv) == "agy" {
							if !matched || (fp.PID > 0 && (matchedPID == 0 || fp.PID < matchedPID)) {
								matched = true
								if fp.PID > 0 {
									if info.PID != 0 && info.PID != int64(fp.PID) {
										info.Start = 0
									}
									matchedPID = fp.PID
									info.PID = int64(fp.PID)
								}
								if fp.Cwd != "" {
									info.CWD = fp.Cwd
								}
								agyArgv = fp.Argv
							}
						}
					}
					if (matched || len(pi.ForegroundProcesses) == 1) && len(agyArgv) > 0 {
						parseAgyArgvForConvert(agyArgv, info)
					}
				}
				_ = c.Close()
			}
		}
	} else if sess.CurrentPersistence() == store.PersistTmux && sess.Client() != nil && info.PID > 0 {
		// Inspect /proc/<pid>/cmdline and /proc/<pid>/cwd on Linux.
		cmd := fmt.Sprintf("sh -c 'readlink /proc/%d/cwd 2>/dev/null; printf \"\\001\"; tr \"\\0\" \"\\n\" </proc/%d/cmdline 2>/dev/null'", info.PID, info.PID)
		if res, err := sshx.Exec(ctx, sess.Client(), cmd, 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second}); err == nil {
			cwdPart, argvPart, _ := strings.Cut(string(res.Out), "\x01")
			if c := strings.TrimSpace(cwdPart); c != "" && info.CWD == "" {
				info.CWD = c
			}
			var argv []string
			for _, line := range strings.Split(argvPart, "\n") {
				if line != "" {
					argv = append(argv, line)
				}
			}
			if len(argv) > 0 {
				parseAgyArgvForConvert(argv, info)
			}
		}
	}

	// Read live agy terminal status bar BEFORE stopping the process so mid-session
	// /model, /effort, or Shift+Tab mode switches (including on brand-new or idle
	// sessions) are captured and override stale startup argv flags. Prefers ANSI
	// color + live pane cols so narrow-terminal grey mode placeholders are detected.
	var scrHook func(ctx context.Context, sess *term.Session, socket, pane string) ([]byte, error)
	if s.convertOps != nil {
		scrHook = s.convertOps.agyPlainScreen
	}
	scrModel, scrEffort, scrMode, modeDefaultAuth := s.readLiveAgyScreenStatus(ctx, sess, info.HerdrSocket, pane, scrHook, s.convertOps == nil)
	if scrModel != "" {
		info.Model = scrModel
		info.Effort = scrEffort
	} else if scrEffort != "" {
		info.Effort = scrEffort
	}
	if strings.EqualFold(scrMode, "default") {
		if modeDefaultAuth {
			info.Mode = ""
		}
	} else if scrMode != "" {
		if nm := uiModeToACP(scrMode); nm != "" {
			info.Mode = nm
		}
	}
	if strings.EqualFold(strings.TrimSpace(info.Mode), "default") {
		info.Mode = ""
	}

	// Canonicalize display names (e.g. "Gemini Carbon" + "high") into real model
	// IDs (e.g. "gemini-4-carbon-high") so session/set_model and rollback flags
	// never receive raw UI display text.
	if info.Model != "" || info.Effort != "" {
		canonModel, canonEffort, noEffort := s.canonicalizeAgyModelEffort(ctx, sess, info.Model, info.Effort, s.convertOps == nil)
		if canonModel != "" {
			info.Model = canonModel
			if noEffort {
				info.Effort = ""
			} else if canonEffort != "" {
				info.Effort = canonEffort
			}
		} else {
			if info.Model != "" && !agentModelOK("agy", info.Model) {
				info.Model = ""
			}
			if canonEffort != "" {
				info.Effort = canonEffort
			}
		}
	}

	return info, nil
}

func parseAgyArgvForConvert(argv []string, info *convertTerminalAgyInfo) {
	if len(argv) == 0 || info == nil {
		return
	}
	info.SandboxKnown = true
	info.Sandbox = false
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--sandbox":
			info.Sandbox = true
		case arg == "--no-sandbox":
			info.Sandbox = false
		case arg == "--model" && i+1 < len(argv):
			if info.Model == "" {
				info.Model = argv[i+1]
			}
			i++
		case arg == "--mode" && i+1 < len(argv):
			if info.Mode == "" {
				info.Mode = uiModeToACP(argv[i+1])
			}
			i++
		case arg == "--effort" && i+1 < len(argv):
			if info.Effort == "" {
				info.Effort = strings.ToLower(argv[i+1])
			}
			i++
		}
	}
}

// matchesTerminalExpectedInstance validates expectedInstance sent by the browser
// against the live terminal process, accepting:
//   - "pid:start" or "pid",
//   - the pane's current live inst_<hex> from sess.Info().Meta (herdr/tmux), and
//   - deterministic exitedAgentInstanceID candidates for herdr/tmux (P1-1).
func (s *Server) matchesTerminalExpectedInstance(ownerID int64, sess *term.Session, pane, expectedSID, expectedInstance string, info *convertTerminalAgyInfo, liveInstance string) bool {
	if expectedInstance == "" {
		return true
	}
	if liveInstance != "" && expectedInstance == liveInstance {
		return true
	}
	if info != nil && info.PID > 0 && expectedInstance == strconv.FormatInt(info.PID, 10) {
		return true
	}
	if sess == nil {
		return liveInstance == ""
	}
	// 1. Check live Meta published by herdr/tmux watcher for this pane & session.
	if rawMeta := sess.Info().Meta; len(rawMeta) > 0 {
		var sum herdrSummary
		if json.Unmarshal(rawMeta, &sum) == nil {
			for _, ws := range sum.Workspaces {
				for _, ag := range ws.Agents {
					if ag.PaneID == pane && ag.InstanceID != "" && ag.InstanceID == expectedInstance {
						if ag.Session == "" || expectedSID == "" || strings.EqualFold(ag.Session, expectedSID) {
							return true
						}
					}
				}
			}
		}
	}
	// 2. Compute deterministic inst_<hex> candidates for herdr/tmux panes.
	if strings.HasPrefix(expectedInstance, "inst_") && info != nil {
		switch sess.CurrentPersistence() {
		case store.PersistTmux:
			srvPID, _ := sess.CurrentTmuxServerIdentity()
			srvKeys := []string{srvPID}
			if info.Start > 0 && srvPID != "" {
				srvKeys = append(srvKeys, tmuxServerIdentityKey(srvPID, ""))
			}
			procKeys := []string{
				tmuxProcIdentityKey(info.PID, info.Start, 0, 0),
				tmuxProcIdentityKey(info.PID, 0, 0, 0),
			}
			for _, sk := range srvKeys {
				if sk == "" {
					continue
				}
				for _, pk := range procKeys {
					if exitedAgentInstanceID(s, ownerID, sess.HostID, store.PersistTmux, sk, pane, pk) == expectedInstance {
						return true
					}
				}
			}
		case store.PersistHerdr:
			srvKey := sess.Info().InboxServerKey
			if srvKey == "" {
				srvKey = sess.ID
			}
			stables := []string{"pane:" + pane}
			if hp, ok := s.herdrSocks.paneOf(sess.ID, pane); ok && hp.TerminalID != "" {
				stables = append(stables, "term:"+hp.TerminalID)
			}
			procKeys := []string{
				herdrProcIdentityKey(info.PID, info.Start, "agy", expectedSID),
				herdrProcIdentityKey(0, 0, "agy", expectedSID),
				herdrProcIdentityKey(0, 0, "agy", ""),
			}
			for _, sk := range []string{srvKey, sess.ID} {
				for _, st := range stables {
					for _, pk := range procKeys {
						if exitedAgentInstanceID(s, ownerID, sess.HostID, store.PersistHerdr, sk, st, pk) == expectedInstance {
							return true
						}
					}
				}
			}
		}
	}
	return liveInstance == ""
}

func (s *Server) stopTerminalAgyForConvert(ctx context.Context, sess *term.Session, pane, sid string, info *convertTerminalAgyInfo) error {
	if sess.Client() == nil {
		return errors.New("ssh client unavailable")
	}
	if sess.CurrentPersistence() == store.PersistHerdr && info.HerdrSocket != "" {
		if c, err := herdr.DialWait(ctx, sess.Client(), info.HerdrSocket, 2*time.Second); err == nil {
			_ = c.SendKeys(ctx, pane, []string{"ctrl+c"})
			time.Sleep(150 * time.Millisecond)
			_ = c.SendKeys(ctx, pane, []string{"ctrl+c"})
			_ = c.Close()
		}
		if info.HerdrShellPID > 1 && info.HerdrFgPGID > 1 && info.HerdrFgPGID != info.HerdrShellPID {
			_, _ = sshx.Exec(ctx, sess.Client(), killPaneFgGroupCommand(info.HerdrShellPID, info.HerdrFgPGID), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		}
	} else if sess.CurrentPersistence() == store.PersistTmux {
		sock := sanitizeTmuxSocketArg(tmuxSocketOf(sess))
		stopScript := "unset TMUX TMUX_PANE\ntsock=$1\npane=$2\npid=$3\n" + tmuxCmdHelperSh + `
tcmd send-keys -t "$pane" C-c 2>/dev/null || true
sleep 0.15
tcmd send-keys -t "$pane" C-c 2>/dev/null || true
case "$pid" in ''|*[!0-9]*) ;; *) [ "$pid" -gt 1 ] && kill -TERM "$pid" 2>/dev/null || true ;; esac
`
		pidStr := ""
		if info.PID > 1 {
			pidStr = strconv.FormatInt(info.PID, 10)
		}
		killCmd := "sh -c " + sshx.QuoteShell(stopScript) + " corral-convert-stop " + sshx.QuoteShell(sock) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(pidStr)
		_, _ = sshx.Exec(ctx, sess.Client(), killCmd, 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	}
	return waitRemotePresenceUnlocked(ctx, sess.Client(), sid, convertStopWaitTimeout)
}

func waitRemotePresenceUnlocked(ctx context.Context, client *ssh.Client, sid string, timeout time.Duration) error {
	if client == nil || !sessionUUID.MatchString(sid) {
		return nil
	}
	script := `sid=$1
lock="$HOME/.gemini/antigravity-cli/presence/${sid}.lock"
[ -e "$lock" ] || exit 0
if command -v flock >/dev/null 2>&1; then
  flock -n -x "$lock" true 2>/dev/null && exit 0 || exit 1
fi
exit 0
`
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral-probe " + sshx.QuoteShell(sid)
	deadline := time.Now().Add(timeout)
	for {
		res, err := sshx.Exec(ctx, client, cmd, 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 1 * time.Second})
		if err == nil && res.Ended {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return errors.New("presence lock still held after timeout")
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func acquireRemoteConvertLock(ctx context.Context, client *ssh.Client, stateDir, sid string) (func(), error) {
	if client == nil || stateDir == "" || !sessionUUID.MatchString(sid) {
		return func() {}, nil
	}
	lockPath := stateDir + "/acp/locks/" + sid + ".convert.lock"
	script := `mkdir -p "$(dirname "$1")" && chmod 700 "$(dirname "$1")" 2>/dev/null || true
if command -v flock >/dev/null 2>&1; then
  exec 9>>"$1"
  flock -n 9 || exit 11
  echo locked
  read _unused || true
else
  echo locked
  read _unused || true
fi
`
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, err
	}
	cmd := "sh -c " + sshx.QuoteShell(script) + " corral-conv-lock " + sshx.QuoteShell(lockPath)
	if err := sess.Start(cmd); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, err
	}
	readyCh := make(chan bool, 1)
	go func() {
		var buf [32]byte
		n, _ := stdout.Read(buf[:])
		readyCh <- strings.Contains(string(buf[:n]), "locked")
	}()
	select {
	case ok := <-readyCh:
		if !ok {
			_ = stdin.Close()
			_ = sess.Close()
			return nil, errors.New("convert lock busy")
		}
		return func() {
			_ = stdin.Close()
			_ = sess.Close()
		}, nil
	case <-time.After(3 * time.Second):
		_ = stdin.Close()
		_ = sess.Close()
		return nil, errors.New("convert lock timed out")
	case <-ctx.Done():
		_ = stdin.Close()
		_ = sess.Close()
		return nil, ctx.Err()
	}
}

func (s *Server) launchConvertedTmuxWindow(ctx context.Context, targetSess *term.Session, dir string, how agentStart, allowRecreateSession bool) (string, error) {
	if targetSess == nil || targetSess.Client() == nil {
		return "", errors.New("tmux ssh client unavailable")
	}
	if strings.TrimSpace(dir) == "" {
		dir = "~"
	}
	args := append([]string{"agy"}, agentArgs("agy", how)...)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = sshx.QuoteShell(a)
	}
	agentCmd := agentExtraPathSh + "\nexec " + strings.Join(quoted, " ")
	sock := sanitizeTmuxSocketArg(tmuxSocketOf(targetSess))
	target := targetSess.CurrentTmuxSessionID()
	sessName := targetSess.CurrentTmuxSession()
	if target == "" {
		target = sessName
	}
	if !validTmuxSessionName(sessName) {
		sessName = ""
	}
	script := "unset TMUX TMUX_PANE\ntsock=$1\ntarget=$2\ndir=$3\ncmd=$4\n" + tmuxCmdHelperSh + "\n"
	if allowRecreateSession {
		// Rollback fallback for sole-window tmux sessions: if exiting agy closed
		// the entire tmux session, recreate the named session cleanly (R3-#2).
		script += "sess_name=" + sshx.QuoteShell(sessName) + "\n" +
			`if tcmd has-session -t "$target" 2>/dev/null; then
  tcmd new-window -P -F '#{session_id}	#{pane_id}' -t "$target" -c "$dir" "$cmd"
elif [ -n "$sess_name" ]; then
  tcmd new-session -d -P -F '#{session_id}	#{pane_id}' -s "$sess_name" -c "$dir" "$cmd"
else
  tcmd new-session -d -P -F '#{session_id}	#{pane_id}' -c "$dir" "$cmd"
fi`
	} else {
		script += `tcmd new-window -P -F '#{session_id}	#{pane_id}' -t "$target" -c "$dir" "$cmd"`
	}
	res, err := sshx.Exec(ctx, targetSess.Client(), "sh -c "+sshx.QuoteShell(script)+" corral-convert-tmux "+sshx.QuoteShell(sock)+" "+sshx.QuoteShell(target)+" "+sshx.QuoteShell(dir)+" "+sshx.QuoteShell("sh -c "+sshx.QuoteShell(agentCmd)), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err != nil {
		if errors.Is(err, sshx.ErrBusy) {
			return "", errConvertSSHBusy
		}
		return "", err
	}
	outLine := strings.TrimSpace(string(res.Out))
	newPane := outLine
	if gotSID, gotPane, hasTab := strings.Cut(outLine, "\t"); hasTab {
		newPane = strings.TrimSpace(gotPane)
		gotSID = strings.TrimSpace(gotSID)
		if tmuxSessionIDRE.MatchString(gotSID) && gotSID != targetSess.CurrentTmuxSessionID() {
			srvPID, sockPath := targetSess.CurrentTmuxServerIdentity()
			targetSess.SetTmuxIdentity(gotSID, srvPID, sockPath)
		}
	}
	if !tmuxPane.MatchString(newPane) {
		return "", fmt.Errorf("unexpected tmux pane id %q", newPane)
	}
	return newPane, nil
}

func (s *Server) rollbackTerminalAgyStart(ctx context.Context, sess *term.Session, pane, sid string, info *convertTerminalAgyInfo, sandbox bool) error {
	how := agentStart{
		resume:            sid,
		allowResumeConfig: true,
		model:             info.Model,
		mode:              info.Mode,
		effort:            info.Effort,
		sandbox:           sandbox,
	}
	if sess.CurrentPersistence() == store.PersistHerdr {
		if info.HerdrSocket == "" || sess.Client() == nil {
			return errors.New("herdr socket or ssh client unavailable during rollback")
		}
		failed, busy, why := s.startAgent(ctx, sess, info.HerdrSocket, pane, "agy", "agy", how)
		if failed || busy || strings.TrimSpace(why) != "" {
			if why == "" {
				why = "rollback herdr start failed"
			}
			return errors.New(why)
		}
		return nil
	}
	if sess.CurrentPersistence() == store.PersistTmux {
		if sess.Client() == nil {
			return errors.New("tmux ssh client disconnected during rollback")
		}
		// Reuse tmuxRestartPaneCommand which sets tsock properly and handles
		// interactive shells (send-keys) as well as dead/wrapper panes (respawn-pane -k) (P1-3, P1-4).
		sock := sanitizeTmuxSocketArg(tmuxSocketOf(sess))
		cmd := tmuxRestartPaneCommand(sock, sess.CurrentTmuxSessionID(), sess.CurrentTmuxSession(), pane, info.CWD, "agy", "", how, 0, 0)
		_, err := sshx.Exec(ctx, sess.Client(), cmd, 4<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if err != nil {
			// If the original pane (or sole-window tmux session) was closed when
			// the direct-exec agy wrapper exited, recreate a window or session
			// running `agy --conversation <sid>` so rollback recovers cleanly (R2-#3, R3-#2).
			if _, fbErr := s.launchConvertedTmuxWindow(ctx, sess, info.CWD, how, true); fbErr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

func (s *Server) launchConvertedTerminalAgy(ctx context.Context, targetSess *term.Session, sid string, snap proto.AgyACPSessionSnap) (string, error) {
	effort := strings.ToLower(strings.TrimSpace(snap.ThoughtLevel))
	if effort == "extra" {
		effort = "xhigh"
	}
	if !agentEffortOK("agy", effort) {
		effort = ""
	}
	mode := uiModeToACP(snap.CurrentModeID)
	if !agentModeOK("agy", mode) {
		mode = ""
	}
	model := strings.TrimSpace(snap.CurrentModelID)
	if !agentModelOK("agy", model) {
		model = ""
	}
	how := agentStart{
		resume:            sid,
		allowResumeConfig: true,
		model:             model,
		mode:              mode,
		effort:            effort,
		sandbox:           snap.Sandbox == proto.AgyACPSandboxEnabled,
	}
	dir := strings.TrimSpace(snap.CWD)
	if dir == "" {
		dir = "~"
	}

	if targetSess.CurrentPersistence() == store.PersistHerdr {
		sock := s.herdrSocks.get(targetSess.ID)
		if sock == "" {
			sock, _ = targetSess.CurrentHerdrIdentity()
		}
		if sock == "" || targetSess.Client() == nil {
			return "", errors.New("herdr socket unavailable")
		}
		c, err := herdr.DialWait(ctx, targetSess.Client(), sock, 3*time.Second)
		if err != nil {
			if errors.Is(err, sshx.ErrBusy) {
				return "", errConvertSSHBusy
			}
			return "", err
		}
		label := snap.Label
		if label == "" {
			label = agentLabel("", dir)
		}
		wsID, paneID, err := c.CreateWorkspace(ctx, dir, label)
		_ = c.Close()
		paneID = strings.TrimSpace(paneID)
		if err != nil || paneID == "" {
			if err == nil {
				err = errors.New("herdr workspace creation returned empty pane")
			}
			return "", err
		}
		failed, busy, why := s.startAgent(ctx, targetSess, sock, paneID, "agy", "agy", how)
		if failed || busy || strings.TrimSpace(why) != "" {
			// Clean up the newly created empty workspace so no orphan blank tab remains (P1-5 / R2-#4).
			if wsID != "" {
				cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				if c2, derr := herdr.DialWait(cctx, targetSess.Client(), sock, 2*time.Second); derr == nil {
					_ = c2.CloseWorkspace(cctx, wsID)
					_ = c2.Close()
				}
				ccancel()
			}
			if busy {
				return "", errConvertSSHBusy
			}
			if why == "" {
				why = "herdr agent start failed"
			}
			return "", errors.New(why)
		}
		return paneID, nil
	}

	if targetSess.CurrentPersistence() == store.PersistTmux && targetSess.Client() != nil {
		return s.launchConvertedTmuxWindow(ctx, targetSess, dir, how, false)
	}
	return "", errors.New("unsupported target terminal session")
}
