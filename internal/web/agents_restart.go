package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

const (
	restartSuppressTTL     = 20 * time.Second
	restartGraceTimeout    = 2500 * time.Millisecond
	restartPollInterval    = 250 * time.Millisecond
	restartActionTimeout   = 60 * time.Second
	restartFallbackProcMax = 16 << 10
)

var (
	restartSafeSessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	restartSafeFlagValRE = regexp.MustCompile(`^[A-Za-z0-9._:/@=-]{1,128}$`)
	restartTmuxPaneRE    = regexp.MustCompile(`^%[0-9]+$`)
)

// restartSuppressor tracks short-lived intentional in-place restarts so that
// exiting the old CLI process in a pane never records a spurious abnormal exit
// row in herdrExitTracker, tmuxWatch, or exitedAgentManager.
type restartSuppressor struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func restartSupKey(ownerID, hostID int64, muxKey, paneID string) string {
	return strconv.FormatInt(ownerID, 10) + "\x00" + strconv.FormatInt(hostID, 10) + "\x00" + muxKey + "\x00" + paneID
}

func (r *restartSuppressor) mark(ownerID, hostID int64, muxKey, paneID string, ttl time.Duration) {
	if r == nil || paneID == "" || ttl <= 0 {
		return
	}
	exp := time.Now().Add(ttl)
	r.mu.Lock()
	if r.until == nil {
		r.until = map[string]time.Time{}
	}
	now := time.Now()
	for k, t := range r.until {
		if !now.Before(t) {
			delete(r.until, k)
		}
	}
	if muxKey != "" {
		r.until[restartSupKey(ownerID, hostID, muxKey, paneID)] = exp
	}
	r.until[restartSupKey(ownerID, hostID, "*", paneID)] = exp
	r.mu.Unlock()
}

func (r *restartSuppressor) isSuppressed(ownerID, hostID int64, muxKey, paneID string) bool {
	if r == nil || paneID == "" {
		return false
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.until) == 0 {
		return false
	}
	if muxKey != "" {
		if t, ok := r.until[restartSupKey(ownerID, hostID, muxKey, paneID)]; ok {
			if now.Before(t) {
				return true
			}
			delete(r.until, restartSupKey(ownerID, hostID, muxKey, paneID))
		}
	}
	if t, ok := r.until[restartSupKey(ownerID, hostID, "*", paneID)]; ok {
		if now.Before(t) {
			return true
		}
		delete(r.until, restartSupKey(ownerID, hostID, "*", paneID))
	}
	return false
}

func (r *restartSuppressor) clear(ownerID, hostID int64, muxKey, paneID string) {
	if r == nil || paneID == "" {
		return
	}
	r.mu.Lock()
	if muxKey != "" {
		delete(r.until, restartSupKey(ownerID, hostID, muxKey, paneID))
	}
	delete(r.until, restartSupKey(ownerID, hostID, "*", paneID))
	r.mu.Unlock()
}

func (s *Server) markIntentionalRestart(ownerID, hostID int64, muxKey, paneID string, ttl time.Duration) {
	if s == nil {
		return
	}
	s.restartSup.mark(ownerID, hostID, muxKey, paneID, ttl)
}

func (s *Server) isIntentionalRestart(ownerID, hostID int64, muxKey, paneID string) bool {
	if s == nil {
		return false
	}
	return s.restartSup.isSuppressed(ownerID, hostID, muxKey, paneID)
}

// restartTestOps provides optional test-only seams for apiRestartAgent without
// requiring live SSH/herdr sockets. Nil in production.
type restartTestOps struct {
	herdrSnapshot   func(ctx context.Context, sess *term.Session, socket string) (*herdr.Snapshot, error)
	herdrProcInfo   func(ctx context.Context, sess *term.Session, socket, pane string) (*herdr.PaneProcessInfoResult, error)
	sendStopKeys    func(ctx context.Context, sess *term.Session, socket, pane string, keys []string) error
	herdrSendInput  func(ctx context.Context, sess *term.Session, socket, pane, text string, keys []string) error
	herdrKillGroup  func(ctx context.Context, sess *term.Session, shellPID, fgPGID int) error
	herdrStartAgent func(ctx context.Context, sess *term.Session, socket, pane, name, kind string, how agentStart) (failed, busy bool, why string)
	tmuxRestartPane func(ctx context.Context, sess *term.Session, cmd string) ([]byte, error)
	graceTimeout    time.Duration
	pollInterval    time.Duration
}

// normalizeRestartAgentKind normalizes a pane's agent label or request kind to
// one of the five agents that support safe session-ID in-place restart.
func normalizeRestartAgentKind(raw string) (string, bool) {
	a := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case a == "":
		return "", false
	case a == "claude" || strings.Contains(a, "claude"):
		return "claude", true
	case a == "codex" || strings.Contains(a, "codex"):
		return "codex", true
	case a == "agy" || strings.Contains(a, "antigravity"):
		return "agy", true
	case a == "opencode" || strings.Contains(a, "opencode"):
		return "opencode", true
	case a == "devin" || strings.HasPrefix(a, "devin"):
		return "devin", true
	default:
		return "", false
	}
}

func restartSessionIDValid(kind, sid string) bool {
	if sid == "" || strings.HasPrefix(sid, "-") || !restartSafeSessionRE.MatchString(sid) {
		return false
	}
	switch kind {
	case "claude", "codex", "agy":
		return sessionUUID.MatchString(sid)
	case "opencode":
		return ocSessionID.MatchString(sid)
	case "devin":
		return devinSessionID.MatchString(sid)
	default:
		return false
	}
}

// extractRestartSessionFromArgv extracts a validated conversation/session ID
// from the foreground agent's process argv when Herdr's snapshot didn't carry
// one.
func extractRestartSessionFromArgv(kind string, argv []string) string {
	if len(argv) < 2 {
		return ""
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		switch kind {
		case "agy":
			if v, ok := strings.CutPrefix(a, "--conversation="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if a == "--conversation" && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "claude":
			for _, pfx := range []string{"--resume=", "--session-id="} {
				if v, ok := strings.CutPrefix(a, pfx); ok && restartSessionIDValid(kind, v) {
					return v
				}
			}
			if (a == "--resume" || a == "-r" || a == "--session-id") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "codex":
			if (a == "resume" || a == "fork") && i+1 < len(argv) {
				for j := i + 1; j < len(argv); j++ {
					if strings.HasPrefix(argv[j], "-") {
						continue
					}
					if restartSessionIDValid(kind, argv[j]) {
						return argv[j]
					}
					break
				}
			}
		case "opencode":
			if v, ok := strings.CutPrefix(a, "--session="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if (a == "--session" || a == "-s") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		case "devin":
			if v, ok := strings.CutPrefix(a, "--resume="); ok && restartSessionIDValid(kind, v) {
				return v
			}
			if (a == "-r" || a == "--resume") && i+1 < len(argv) && restartSessionIDValid(kind, argv[i+1]) {
				return argv[i+1]
			}
		}
	}
	return ""
}

// extractRestartKeptFlags extracts safe runtime flags from the foreground
// agent's argv while stripping one-shot prompts, previous inline --settings
// hook tokens, and old resume/session/fork/continue flags.
func extractRestartKeptFlags(kind string, argv []string) []string {
	if len(argv) < 2 {
		return nil
	}
	boolFlags := map[string]bool{}
	valFlags := map[string]string{} // raw flag -> canonical flag
	switch kind {
	case "claude":
		boolFlags["--dangerously-skip-permissions"] = true
		boolFlags["--allow-dangerously-skip-permissions"] = true
		valFlags["--permission-mode"] = "--permission-mode"
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		valFlags["--effort"] = "--effort"
	case "codex":
		boolFlags["--dangerously-bypass-approvals-and-sandbox"] = true
		boolFlags["--full-auto"] = true
		valFlags["--sandbox"] = "--sandbox"
		valFlags["-a"] = "--ask-for-approval"
		valFlags["--ask-for-approval"] = "--ask-for-approval"
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
	case "agy":
		boolFlags["--sandbox"] = true
		boolFlags["--yolo"] = true
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
		valFlags["--effort"] = "--effort"
		valFlags["--mode"] = "--mode"
	case "opencode", "devin":
		valFlags["--model"] = "--model"
		valFlags["-m"] = "--model"
	}
	skipWithVal := map[string]bool{
		"-i": true, "--prompt-interactive": true,
		"-p": true, "--print": true, "--prompt": true,
		"--settings": true,
		"--resume":   true, "-r": true,
		"--conversation": true,
		"-s":             true, "--session": true, "--session-id": true,
	}

	var kept []string
	seenBool := map[string]bool{}
	seenVal := map[string]bool{}
	safeVal := func(v string) bool {
		return v != "" && !strings.HasPrefix(v, "-") && restartSafeFlagValRE.MatchString(v)
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			break
		}
		if skipWithVal[a] {
			i++ // skip its value
			continue
		}
		if a == "--fork-session" || a == "-c" || a == "--continue" {
			continue
		}
		if boolFlags[a] {
			if !seenBool[a] {
				seenBool[a] = true
				kept = append(kept, a)
			}
			continue
		}
		if canon, ok := valFlags[a]; ok {
			if i+1 < len(argv) && safeVal(argv[i+1]) {
				if !seenVal[canon] {
					seenVal[canon] = true
					kept = append(kept, canon, argv[i+1])
				}
				i++
			}
			continue
		}
		if eq := strings.IndexByte(a, '='); eq > 0 {
			flag, val := a[:eq], a[eq+1:]
			if canon, ok := valFlags[flag]; ok && safeVal(val) {
				if !seenVal[canon] {
					seenVal[canon] = true
					kept = append(kept, canon, val)
				}
			}
		}
	}
	return kept
}

func (s *Server) unbindConvoPIDForRestart(sess *term.Session, pane string) {
	if s == nil || sess == nil {
		return
	}
	keys := []string{sess.ID + "\x00" + pane}
	if sess.CurrentPersistence() == "tmux" {
		keys = append(keys, sess.ID)
	}
	nowNano := time.Now().UnixNano()
	for _, k := range keys {
		st := s.convos.peek(k)
		if st == nil {
			continue
		}
		st.mu.Lock()
		st.bind = nil
		st.located = time.Time{}
		st.screenPID, st.screenStart = 0, 0
		st.relocAfter.Store(nowNano)
		st.mu.Unlock()
	}
}

// POST /api/sessions/{id}/agents/restart
// Restarts a live running agent CLI in place inside the exact same herdr or
// tmux pane, picking up upgraded CLI binaries / auth state while resuming the
// exact same conversation session ID.
func (s *Server) apiRestartAgent(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	sess, err := s.resolveWorkSession(u.ID, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}

	var b struct {
		Pane    string `json:"pane"`
		Kind    string `json:"kind"`
		Session string `json:"session"`
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON request body")
		return
	}
	b.Pane = strings.TrimSpace(b.Pane)
	b.Kind = strings.TrimSpace(b.Kind)
	b.Session = strings.TrimSpace(b.Session)
	if b.Pane == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "pane is required")
		return
	}
	if b.Kind != "" {
		if _, ok := normalizeRestartAgentKind(b.Kind); !ok {
			writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
			return
		}
	}
	if b.Session != "" {
		if strings.HasPrefix(b.Session, "-") || !restartSafeSessionRE.MatchString(b.Session) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid session id")
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), restartActionTimeout)
	defer cancel()

	if sess.CurrentPersistence() == "tmux" || restartTmuxPaneRE.MatchString(b.Pane) {
		if sess.CurrentPersistence() != "tmux" {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid pane id for this session")
			return
		}
		if !restartTmuxPaneRE.MatchString(b.Pane) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid tmux pane id")
			return
		}
		if sess.State() != term.StateRunning {
			writeError(w, http.StatusConflict, "not_running", "this session is not running")
			return
		}
		s.restartTmuxAgent(ctx, w, r, sess, b.Pane, b.Kind, b.Session)
		return
	}

	if !herdrPaneID.MatchString(b.Pane) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid herdr pane id")
		return
	}
	var socket string
	if s.restartOps != nil && s.restartOps.herdrSnapshot != nil {
		socket = s.herdrSocks.get(sess.ID)
		if socket == "" {
			socket = "/tmp/herdr-test.sock"
		}
	} else {
		sess, socket = s.herdrSessionWait(w, r, 5*time.Second)
		if sess == nil {
			return
		}
	}
	s.restartHerdrAgent(ctx, w, r, sess, socket, b.Pane, b.Kind, b.Session)
}

func (s *Server) restartHerdrAgent(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session, socket, pane, reqKind, reqSession string) {
	ops := s.restartOps
	getSnap := func(cctx context.Context) (*herdr.Snapshot, error) {
		if ops != nil && ops.herdrSnapshot != nil {
			return ops.herdrSnapshot(cctx, sess, socket)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return c.Snapshot(cctx)
	}
	getProc := func(cctx context.Context) (*herdr.PaneProcessInfoResult, error) {
		if ops != nil && ops.herdrProcInfo != nil {
			return ops.herdrProcInfo(cctx, sess, socket, pane)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err == nil {
			pi, perr := c.PaneProcessInfo(cctx, pane)
			_ = c.Close()
			if perr == nil && pi != nil {
				return pi, nil
			}
		}
		// Fallback for older herdr daemons without pane.process_info RPC.
		res, xerr := sshx.Exec(cctx, sess.Client(), herdrPaneProcFallbackCommand(socket, pane), restartFallbackProcMax, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if xerr != nil {
			return nil, xerr
		}
		return parseHerdrPaneProcFallback(pane, res.Out), nil
	}
	sendKeys := func(cctx context.Context, keys []string) error {
		if ops != nil && ops.sendStopKeys != nil {
			return ops.sendStopKeys(cctx, sess, socket, pane, keys)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		return c.SendKeys(cctx, pane, keys)
	}
	sendInput := func(cctx context.Context, text string, keys []string) error {
		if ops != nil && ops.herdrSendInput != nil {
			return ops.herdrSendInput(cctx, sess, socket, pane, text, keys)
		}
		c, err := herdr.DialWait(cctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return err
		}
		defer c.Close()
		return c.SendInput(cctx, pane, text, keys)
	}
	killGroup := func(cctx context.Context, shellPID, fgPGID int) error {
		if ops != nil && ops.herdrKillGroup != nil {
			return ops.herdrKillGroup(cctx, sess, shellPID, fgPGID)
		}
		if shellPID <= 1 || fgPGID <= 1 || fgPGID == shellPID {
			return nil
		}
		_, err := sshx.Exec(cctx, sess.Client(), killPaneFgGroupCommand(shellPID, fgPGID), 1024, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		return err
	}
	startFn := func(cctx context.Context, startName, kind string, how agentStart) (bool, bool, string) {
		if ops != nil && ops.herdrStartAgent != nil {
			return ops.herdrStartAgent(cctx, sess, socket, pane, startName, kind, how)
		}
		return s.startAgent(cctx, sess, socket, pane, startName, kind, how)
	}

	snap, err := getSnap(ctx)
	if err != nil || snap == nil {
		writeError(w, http.StatusBadGateway, "herdr_unavailable", "could not reach herdr to inspect pane")
		return
	}
	var targetPane *herdr.Pane
	for i := range snap.Agents {
		if snap.Agents[i].ID == pane {
			cp := snap.Agents[i]
			targetPane = &cp
			break
		}
	}
	for i := range snap.Panes {
		if snap.Panes[i].ID == pane {
			if targetPane == nil {
				cp := snap.Panes[i]
				targetPane = &cp
			} else {
				if targetPane.Cwd == "" {
					targetPane.Cwd = snap.Panes[i].Cwd
				}
				if targetPane.ForegroundCwd == "" {
					targetPane.ForegroundCwd = snap.Panes[i].ForegroundCwd
				}
				if targetPane.Label == "" {
					targetPane.Label = snap.Panes[i].Label
				}
			}
			break
		}
	}
	if targetPane == nil {
		writeError(w, http.StatusNotFound, "pane_not_found", "pane not found in herdr session")
		return
	}

	procInfo, _ := getProc(ctx)
	var fgArgv []string
	var fgCwd string
	if procInfo != nil {
		for _, fp := range procInfo.ForegroundProcesses {
			if len(fp.Argv) > 0 && len(fgArgv) == 0 {
				fgArgv = fp.Argv
			}
			if fp.Cwd != "" && fgCwd == "" {
				fgCwd = fp.Cwd
			}
		}
	}

	// Resolve agent kind.
	rawKind := reqKind
	if rawKind == "" {
		rawKind = targetPane.Agent
	}
	kind, ok := normalizeRestartAgentKind(rawKind)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
		return
	}

	// Resolve resumable conversation session ID.
	resumeID := ""
	if reqSession != "" {
		if !restartSessionIDValid(kind, reqSession) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid session id for agent kind")
			return
		}
		resumeID = reqSession
	}
	if resumeID == "" && isTrackedProcAgent(kind) {
		if info := s.paneClaudeSession(sess, *targetPane); restartSessionIDValid(kind, info.Current) {
			resumeID = info.Current
		}
	}
	if resumeID == "" {
		if sid := agentSession(*targetPane); restartSessionIDValid(kind, sid) {
			resumeID = sid
		}
	}
	if resumeID == "" && len(fgArgv) > 0 {
		resumeID = extractRestartSessionFromArgv(kind, fgArgv)
	}
	if resumeID == "" {
		if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
			st.mu.Lock()
			csid := st.sid
			st.mu.Unlock()
			if restartSessionIDValid(kind, csid) {
				resumeID = csid
			}
		}
	}
	if resumeID == "" {
		writeError(w, http.StatusConflict, "no_agent_session", "agent has no resumable session yet")
		return
	}

	// Resolve target cwd and preserved CLI flags.
	targetCwd := fgCwd
	if targetCwd == "" {
		targetCwd = targetPane.WorkCwd()
	}
	shellCwd := targetPane.Cwd
	keptFlags := extractRestartKeptFlags(kind, fgArgv)

	how := agentStart{
		resume:     resumeID,
		extraFlags: keptFlags,
	}
	// Re-attach fresh Corral inline hooks (permission_hook + askhook) just like apiNewAgent.
	if kind == "claude" {
		if ops == nil {
			how.claudeVersion = s.claudeVersionForStart(ctx, sess)
		}
		if s.corrald != nil {
			if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok {
				how.permHookBin = tgt.BinPath
				how.permHookSocket = tgt.SocketPath
				how.permHookSubagent = tgt.SupportsSubagent
				if tgt.SupportsSubagent {
					how.permHookSubagentHold = s.subagentPermHoldSeconds(ctx, sess.OwnerID)
				}
				if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
					OwnerID:        sess.OwnerID,
					HostID:         sess.HostID,
					HerdrSocket:    socket,
					HerdrWorkspace: targetPane.WorkspaceID,
					Pane:           pane,
				}); terr == nil {
					how.permHookLaunch = tok
				}
			}
		}
	} else if kind == "devin" && s.corrald != nil && ops == nil {
		if admitted, liveVer, liveBin, cfgHash := s.probeLiveDevinForLaunch(ctx, sess.OwnerID, sess.HostID, sess.Client()); admitted {
			if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok && tgt.SupportsDevin {
				how.permHookBin = tgt.BinPath
				how.permHookSocket = tgt.SocketPath
				how.devinLiveVersion = liveVer
				how.devinLiveBin = liveBin
				how.devinConfigHash = cfgHash
				if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
					OwnerID:        sess.OwnerID,
					HostID:         sess.HostID,
					HerdrSocket:    socket,
					HerdrWorkspace: targetPane.WorkspaceID,
					Pane:           pane,
				}); terr == nil {
					how.permHookLaunch = tok
				}
			}
		}
	}

	// Suppress spurious exited-agent records and clear old PID binding before stopping.
	srvKey := sess.Info().InboxServerKey
	s.markIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartSuppressTTL)
	s.unbindConvoPIDForRestart(sess, pane)

	// Gracefully stop the foreground agent process without closing the pane or killing shell_pid.
	grace := restartGraceTimeout
	pollEvery := restartPollInterval
	if ops != nil {
		if ops.graceTimeout > 0 {
			grace = ops.graceTimeout
		}
		if ops.pollInterval > 0 {
			pollEvery = ops.pollInterval
		}
	}
	isFgAlive := func(pi *herdr.PaneProcessInfoResult) bool {
		if pi == nil {
			return false
		}
		if pi.ShellPID > 0 && pi.ForegroundProcessGroupID > 0 {
			return pi.ForegroundProcessGroupID != pi.ShellPID
		}
		return len(pi.ForegroundProcesses) > 0
	}
	if isFgAlive(procInfo) {
		_ = sendKeys(ctx, []string{"esc"})
		if !sleepWithCtx(ctx, 250*time.Millisecond) {
			writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while stopping agent")
			return
		}
		_ = sendKeys(ctx, []string{"ctrl+c"})
		if !sleepWithCtx(ctx, 150*time.Millisecond) {
			writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while stopping agent")
			return
		}
		_ = sendKeys(ctx, []string{"ctrl+c"})

		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			if !sleepWithCtx(ctx, pollEvery) {
				writeError(w, http.StatusGatewayTimeout, "timeout", "restart canceled while waiting for shell")
				return
			}
			cur, perr := getProc(ctx)
			if perr == nil && cur != nil {
				procInfo = cur
				if !isFgAlive(cur) {
					break
				}
			}
		}
		if isFgAlive(procInfo) && procInfo.ShellPID > 1 && procInfo.ForegroundProcessGroupID > 1 && procInfo.ForegroundProcessGroupID != procInfo.ShellPID {
			_ = killGroup(ctx, procInfo.ShellPID, procInfo.ForegroundProcessGroupID)
			_ = sleepWithCtx(ctx, 300*time.Millisecond)
		}
	}

	// If shell cwd differs from the agent's working directory, cd into targetCwd first.
	if targetCwd != "" && shellCwd != "" && targetCwd != shellCwd {
		if err := sendInput(ctx, "cd -- "+sshx.QuoteShell(targetCwd), []string{"enter"}); err == nil {
			_ = sleepWithCtx(ctx, 200*time.Millisecond)
		}
	}

	startName := agentName(targetPane.Label, kind)
	failed, busy, why := startFn(ctx, startName, kind, how)
	if busy {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		writeError(w, http.StatusServiceUnavailable, "busy", "host connection is busy")
		return
	}
	if failed || why != "" {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		status := http.StatusUnprocessableEntity
		code := "start_failed"
		if !failed {
			status = http.StatusBadGateway
			code = "unknown"
		}
		writeError(w, status, code, why)
		return
	}

	if kind == "devin" && how.permHookLaunch != "" && ops == nil {
		s.registerDevinLaunchBinding(ctx, sess, how, "herdr", socket, targetPane.WorkspaceID, pane, "", "", "", "", true)
	}

	s.herdrSocks.poke(sess.ID)
	if s.observer != nil {
		s.observer.WakeHost(sess.OwnerID, sess.HostID)
	}
	if s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pane":    pane,
		"kind":    kind,
		"session": resumeID,
	})
}

func (s *Server) restartTmuxAgent(ctx context.Context, w http.ResponseWriter, r *http.Request, sess *term.Session, pane, reqKind, reqSession string) {
	ops := s.restartOps
	paneAg, _, hasPane := s.tmuxWatch.paneSummaryInfo(sess.ID, pane)
	var convoAgent, convoSID string
	if st := s.convos.peek(sess.ID + "\x00" + pane); st != nil {
		st.mu.Lock()
		convoAgent, convoSID = st.agent, st.sid
		st.mu.Unlock()
	} else if st := s.convos.peek(sess.ID); st != nil {
		st.mu.Lock()
		convoAgent, convoSID = st.agent, st.sid
		st.mu.Unlock()
	}

	rawKind := reqKind
	if rawKind == "" && hasPane {
		rawKind = paneAg.Agent
	}
	if rawKind == "" {
		rawKind = convoAgent
	}
	kind, ok := normalizeRestartAgentKind(rawKind)
	if !ok {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_agent", "in-place restart is not supported for this agent")
		return
	}

	resumeID := ""
	if reqSession != "" {
		if !restartSessionIDValid(kind, reqSession) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid session id for agent kind")
			return
		}
		resumeID = reqSession
	}
	if resumeID == "" && hasPane && restartSessionIDValid(kind, paneAg.Session) {
		resumeID = paneAg.Session
	}
	if resumeID == "" && restartSessionIDValid(kind, convoSID) {
		resumeID = convoSID
	}
	if resumeID == "" {
		writeError(w, http.StatusConflict, "no_agent_session", "agent has no resumable session yet")
		return
	}

	cwd := ""
	if hasPane && paneAg.Cwd != "" {
		cwd = paneAg.Cwd
	}

	tmuxSock := tmuxSocketOf(sess)
	tmuxSID := sess.CurrentTmuxSessionID()
	tmuxName := sess.CurrentTmuxSession()

	how := agentStart{resume: resumeID}
	home := ""
	if ops == nil {
		if kind == "claude" {
			how.claudeVersion = s.claudeVersionForStart(ctx, sess)
			if src, ferr := s.findForkSourcePath(ctx, sess, "claude", resumeID); ferr == nil && src != "" {
				if cfgDir, ok := claudeConfigDirFromLog(src); ok {
					home = cfgDir
				}
			}
			if s.corrald != nil {
				if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok {
					how.permHookBin = tgt.BinPath
					how.permHookSocket = tgt.SocketPath
					how.permHookSubagent = tgt.SupportsSubagent
					if tgt.SupportsSubagent {
						how.permHookSubagentHold = s.subagentPermHoldSeconds(ctx, sess.OwnerID)
					}
					if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
						OwnerID:       sess.OwnerID,
						HostID:        sess.HostID,
						TmuxSession:   tmuxName,
						TmuxSessionID: tmuxSID,
						TmuxSocket:    tmuxSock,
						Pane:          pane,
					}); terr == nil {
						how.permHookLaunch = tok
					}
				}
			}
		} else if kind == "codex" {
			if src, _, ferr := s.forkSource(ctx, sess, "codex", resumeID); ferr == nil && src != "" {
				home = codexHomeFromLog(src)
			}
		} else if kind == "devin" && s.corrald != nil {
			if admitted, liveVer, liveBin, cfgHash := s.probeLiveDevinForLaunch(ctx, sess.OwnerID, sess.HostID, sess.Client()); admitted {
				if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok && tgt.SupportsDevin {
					how.permHookBin = tgt.BinPath
					how.permHookSocket = tgt.SocketPath
					how.devinLiveVersion = liveVer
					how.devinLiveBin = liveBin
					how.devinConfigHash = cfgHash
					if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
						OwnerID:       sess.OwnerID,
						HostID:        sess.HostID,
						TmuxSession:   tmuxName,
						TmuxSessionID: tmuxSID,
						TmuxSocket:    tmuxSock,
						Pane:          pane,
					}); terr == nil {
						how.permHookLaunch = tok
					}
				}
			}
		}
	}

	srvKey := sess.Info().InboxServerKey
	s.markIntentionalRestart(sess.OwnerID, sess.HostID, srvKey, pane, restartSuppressTTL)
	s.unbindConvoPIDForRestart(sess, pane)

	cmd := tmuxRestartPaneCommand(tmuxSock, tmuxSID, tmuxName, pane, cwd, kind, home, how)
	var out []byte
	var execErr error
	if ops != nil && ops.tmuxRestartPane != nil {
		out, execErr = ops.tmuxRestartPane(ctx, sess, cmd)
	} else {
		res, err := sshx.Exec(ctx, sess.Client(), cmd, 16<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		out, execErr = res.Out, err
	}
	if execErr != nil {
		if how.permHookLaunch != "" {
			s.permHooks.removeLaunch(how.permHookLaunch)
		}
		if errors.Is(execErr, sshx.ErrBusy) {
			writeError(w, http.StatusServiceUnavailable, "busy", "host connection is busy")
			return
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = execErr.Error()
		}
		if strings.Contains(msg, "pane_not_found") {
			writeError(w, http.StatusNotFound, "pane_not_found", "pane not found in tmux session")
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "restart_failed", truncate(maskSecrets(msg), 400))
		return
	}

	if kind == "devin" && how.permHookLaunch != "" && ops == nil {
		s.registerDevinLaunchBinding(ctx, sess, how, "tmux", "", "", "", tmuxSock, tmuxName, tmuxSID, pane, true)
	}

	s.tmuxWatch.nudge(sess.ID)
	if s.observer != nil {
		s.observer.WakeHost(sess.OwnerID, sess.HostID)
	}
	if s.events != nil {
		s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pane":    pane,
		"kind":    kind,
		"session": resumeID,
	})
}

// herdrPaneProcFallbackCommand is a read-only /proc fallback for older herdr
// daemons that lack pane.process_info RPC. Validated socket and pane are
// passed shell-quoted.
func herdrPaneProcFallbackCommand(socket, pane string) string {
	q := sshx.QuoteShell
	return `command -v python3 >/dev/null 2>&1 || exit 0
exec python3 -I -c ` + q(herdrPaneProcFallbackScript) + ` ` + q(socket) + ` ` + q(pane)
}

const herdrPaneProcFallbackScript = `import json, os, sys

sock = sys.argv[1]
pane = sys.argv[2]
uid = os.geteuid()
shell_names = {'sh', 'bash', 'zsh', 'fish', 'dash', 'ash', 'ksh', 'csh', 'tcsh', 'nu'}
shell_pid = 0
fg_pgid = 0
fg_procs = []

for name in os.listdir('/proc'):
    if not name.isdigit():
        continue
    pid = int(name)
    pdir = '/proc/' + name
    try:
        if os.stat(pdir).st_uid != uid:
            continue
        raw_env = open(pdir + '/environ', 'rb').read()
    except Exception:
        continue
    esock = ''
    epane = ''
    for item in raw_env.split(b'\x00'):
        if item.startswith(b'HERDR_SOCKET_PATH='):
            esock = item[18:].decode('utf-8', 'replace')
        elif item.startswith(b'HERDR_PANE_ID='):
            epane = item[14:].decode('utf-8', 'replace')
    if epane != pane or (sock and esock and esock != sock):
        continue
    try:
        stat_s = open(pdir + '/stat', 'rb').read().decode('utf-8', 'replace')
        rp = stat_s.rfind(')')
        if rp < 0:
            continue
        parts = stat_s[rp+2:].split()
        pgrp = int(parts[2])
        tpgid = int(parts[5])
        comm = open(pdir + '/comm', 'rb').read().decode('utf-8', 'replace').strip()
        raw_cmd = open(pdir + '/cmdline', 'rb').read()
        argv = [x.decode('utf-8', 'replace') for x in raw_cmd.split(b'\x00') if x]
        cwd = ''
        try:
            cwd = os.readlink(pdir + '/cwd')
        except Exception:
            pass
    except Exception:
        continue
    if comm.lstrip('-') in shell_names and (shell_pid == 0 or pid < shell_pid):
        shell_pid = pid
    if tpgid > 1 and pgrp == tpgid:
        fg_pgid = tpgid
        if comm.lstrip('-') not in shell_names:
            fg_procs.append({'pid': pid, 'name': comm, 'argv': argv, 'cwd': cwd})

sys.stdout.write(json.dumps({
    'pane_id': pane,
    'shell_pid': shell_pid,
    'foreground_process_group_id': fg_pgid,
    'foreground_processes': fg_procs,
}))
`

func parseHerdrPaneProcFallback(pane string, raw []byte) *herdr.PaneProcessInfoResult {
	var res herdr.PaneProcessInfoResult
	if json.Unmarshal(raw, &res) != nil {
		return &herdr.PaneProcessInfoResult{PaneID: pane}
	}
	if res.PaneID == "" {
		res.PaneID = pane
	}
	return &res
}

// killPaneFgGroupCommand sends SIGTERM then SIGKILL to -fgPGID ONLY after
// verifying fgPGID > 1, shellPID > 1, fgPGID != shellPID, and that /proc/fgPGID
// is owned by the current SSH user.
func killPaneFgGroupCommand(shellPID, fgPGID int) string {
	script := `spid=$1 pgid=$2
case "$spid" in ''|*[!0-9]*) exit 1;; esac
case "$pgid" in ''|*[!0-9]*) exit 1;; esac
[ "$spid" -gt 1 ] && [ "$pgid" -gt 1 ] && [ "$pgid" -ne "$spid" ] || exit 1
[ -O "/proc/$pgid" ] || exit 0
kill -TERM -- "-$pgid" 2>/dev/null || true
sleep 0.5
if kill -0 -- "-$pgid" 2>/dev/null; then
  kill -KILL -- "-$pgid" 2>/dev/null || true
fi`
	return "/bin/sh -c " + sshx.QuoteShell(script) + " corral " + strconv.Itoa(shellPID) + " " + strconv.Itoa(fgPGID)
}

// tmuxRestartPaneCommand builds an atomic POSIX shell script that restarts a
// running agent in place inside verified tmux pane %N without closing the pane
// or altering split layout. All arguments are strictly validated and quoted.
func tmuxRestartPaneCommand(sock, tmuxSID, tmuxName, pane, cwd, kind, home string, how agentStart) string {
	q := sshx.QuoteShell
	sock = sanitizeTmuxSocketArg(sock)
	cmdBin := kind
	if kind == "devin" && how.devinLiveBin != "" {
		cmdBin = how.devinLiveBin
	}

	// Build inline command line for interactive-shell panes AND exec command for respawn-pane.
	envPrefix := ""
	if kind == "devin" && how.permHookLaunch != "" && how.permHookSocket != "" {
		envPrefix += devinhook.EnvLaunchToken + "=" + q(how.permHookLaunch) + " " + devinhook.EnvSocketPath + "=" + q(how.permHookSocket) + " "
	}
	if home != "" {
		if kind == "claude" {
			envPrefix += "CLAUDE_CONFIG_DIR=" + q(home) + " "
		} else if kind == "codex" {
			envPrefix += "CODEX_HOME=" + q(home) + " "
		}
	}
	var quotedArgs strings.Builder
	for _, a := range agentArgs(kind, how) {
		quotedArgs.WriteByte(' ')
		quotedArgs.WriteString(q(a))
	}
	shellLine := envPrefix + q(cmdBin) + quotedArgs.String()
	execRun := envPrefix + "exec " + q(cmdBin) + quotedArgs.String()
	postProfile := agentSupplementPathBody + "\nexport PATH\nunset _corral_run\n" + execRun
	respawnInner := `/bin/sh -c 'export _corral_run="$1"; exec "${SHELL:-/bin/sh}" -lc "$2"' corral ` + q(postProfile) + ` 'exec /bin/sh -c "$_corral_run"'`

	target := ""
	if tmuxSID != "" && tmuxSessionIDRE.MatchString(tmuxSID) {
		target = tmuxSID
	} else if tmuxName != "" && validTmuxSessionName(tmuxName) {
		target = tmuxName
	}

	outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + `
target=` + q(target) + `
pane=` + q(pane) + `
want_cwd=` + q(cwd) + `
shell_cmd=` + q(shellLine) + `
respawn_cmd=` + q(respawnInner) + `

info=$(tcmd display-message -p -t "$pane" '#{session_id}	#{pane_id}	#{pane_pid}	#{pane_tty}	#{pane_current_command}	#{pane_current_path}	#{pane_dead}' 2>/dev/null) || { echo pane_not_found; exit 2; }
IFS='	' read -r got_sid got_pane pane_pid pane_tty pane_cmd pane_path pane_dead <<EOF
$info
EOF
[ "$got_pane" = "$pane" ] || { echo pane_not_found; exit 2; }
if [ -n "$target" ]; then
  case "$target" in
    '$'[0-9]*) [ "$got_sid" = "$target" ] || { echo pane_not_found; exit 2; } ;;
  esac
fi

dir="$want_cwd"
[ -n "$dir" ] || dir="$pane_path"
[ -n "$dir" ] || dir="$HOME"

pane_comm=$(cat "/proc/$pane_pid/comm" 2>/dev/null | tr -d '\n' || true)
[ -n "$pane_comm" ] || pane_comm="$pane_cmd"
is_shell=0
case "${pane_comm#-}" in
  sh|bash|zsh|fish|dash|ash|ksh|csh|tcsh|nu) is_shell=1 ;;
esac

if [ "$pane_dead" != "1" ] && [ "$is_shell" = "1" ]; then
  fg_pgid=
  for d in /proc/[0-9]*; do
    [ -O "$d" ] || continue
    tty_link=$(readlink "$d/fd/0" 2>/dev/null || true)
    [ "$tty_link" = "$pane_tty" ] || continue
    st=$(tr '\n' ' ' <"$d/stat" 2>/dev/null || true)
    rest=${st##*) }
    pg=$(printf '%s' "$rest" | cut -d' ' -f3)
    tp=$(printf '%s' "$rest" | cut -d' ' -f6)
    case "$tp" in ''|*[!0-9]*) continue;; esac
    if [ "$tp" -gt 1 ] && [ "$pg" = "$tp" ] && [ "$tp" -ne "$pane_pid" ]; then
      fg_pgid=$tp
      break
    fi
  done
  if [ -n "$fg_pgid" ]; then
    kill -INT -- "-$fg_pgid" 2>/dev/null || true
    i=0
    while [ "$i" -lt 8 ]; do
      sleep 0.25
      kill -0 -- "-$fg_pgid" 2>/dev/null || break
      i=$((i + 1))
    done
    if kill -0 -- "-$fg_pgid" 2>/dev/null; then
      kill -TERM -- "-$fg_pgid" 2>/dev/null || true
      sleep 0.4
      kill -KILL -- "-$fg_pgid" 2>/dev/null || true
    fi
  fi
  line="cd -- '$(printf '%s' "$dir" | sed "s/'/'\\\\''/g")' && $shell_cmd"
  tcmd send-keys -l -t "$pane" -- "$line" || exit 3
  tcmd send-keys -t "$pane" Enter || exit 3
  echo restarted_shell
else
  tcmd respawn-pane -k -t "$pane" -c "$dir" "$respawn_cmd" || exit 4
  echo restarted_respawn
fi
`
	return "/bin/sh -c " + q(outer)
}
