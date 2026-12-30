package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/askhook"
	"github.com/ihainan/corral/internal/convo"
	corraldproto "github.com/ihainan/corral/internal/corrald/proto"
	"github.com/ihainan/corral/internal/devinhook"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sftplite"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

// A new agent from the conversation page: in a herdr session, a workspace of
// its own in the folder asked for, the agent started in its pane (herdr's
// own start, which waits until it is ready), or Claude Code taking up a
// session of before (--resume). All through herdr's socket API: the folder
// and the arguments go as they are, read by no shell. One at a time per
// person and session; a request said again (its key) gets the first one's
// answer, not a second agent.

var (
	agentKinds = map[string]bool{"claude": true, "codex": true, "opencode": true, "agy": true, "devin": true}
	// modelFlag: startup CLI flag each agent accepts to choose a model for the
	// new session. All five startable agents accept --model.
	modelFlag = map[string]string{
		"claude":   "--model",
		"codex":    "--model",
		"opencode": "--model",
		"agy":      "--model",
		"devin":    "--model",
	}
	// effortKinds: agent kinds that accept a standalone startup effort flag
	// (--effort for claude and agy, -c model_reasoning_effort="<lvl>" for codex).
	// Devin selects effort via variant model slugs passed to --model.
	effortKinds       = map[string]bool{"claude": true, "codex": true, "agy": true}
	agyStartupEfforts = map[string]bool{"none": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	agyStartupModes   = map[string]bool{"accept-edits": true, "auto": true, "plan": true}
	agentEffortRe     = regexp.MustCompile(`^[a-z]{1,32}$`)
	reClaudeHaiku     = regexp.MustCompile(`(?:^|[^a-z0-9])haiku(?:$|[^a-z0-9])`)
	// worktreeFlag: what starts a kind in a git worktree of its own, which it
	// makes and manages itself (none for OpenCode, Devin, or Antigravity).
	worktreeFlag = map[string]string{"claude": "-w", "codex": "--worktree"}
	// tmuxGitWorktreeKinds: agent kinds without a native CLI --worktree flag
	// for which tmux launch creates a dedicated git worktree before starting.
	tmuxGitWorktreeKinds = map[string]bool{"agy": true}
	newAgentKey          = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	sessionUUID          = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	worktreeBranch       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,119}$`)
)

// agentModelOK reports whether model is a safe CLI --model argument for kind.
// Reuses sideModel (ASCII alnum start, model-name characters only, <= 128 chars)
// so flags starting with "-" and shell metacharacters are always rejected.
func agentModelOK(kind, model string) bool {
	if model == "" {
		return true
	}
	if modelFlag[kind] == "" {
		return false
	}
	return sideModel.MatchString(model)
}

// agentEffortOK reports whether effort is a safe startup reasoning effort for
// kind (strict allowlist for agy; lowercase ASCII letters <= 32 chars for
// claude and codex).
func agentEffortOK(kind, effort string) bool {
	if effort == "" {
		return true
	}
	if !effortKinds[kind] {
		return false
	}
	if kind == "agy" {
		return agyStartupEfforts[effort]
	}
	return agentEffortRe.MatchString(effort)
}

// agentModeOK reports whether mode is a safe startup --mode value for kind.
func agentModeOK(kind, mode string) bool {
	if mode == "" {
		return true
	}
	return kind == "agy" && agyStartupModes[mode]
}

func worktreeBranchOK(b string) bool {
	if b == "" {
		return true
	}
	if !worktreeBranch.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") || strings.HasSuffix(b, ".") {
		return false
	}
	return true
}

const (
	newAgentWait   = 45 * time.Second // herdr's wait for the agent to be ready
	newAgentKept   = 10 * time.Minute // a request's answer, kept for it said again
	maxAgentLabel  = 40
	maxAgentDir    = 1024
	maxDevinPrompt = 32 << 10
)

var (
	newAgentConfirmTries      = 3
	newAgentConfirmStep       = 600 * time.Millisecond
	newAgentCheckWait         = 3 * time.Second
	newAgentCodexAfterTimeout = 30 * time.Second
	newAgentDirStatLimit      = convoReadLimit
	newAgentUncertainTTL      = 3 * time.Minute
	newAgentHomeFailTTL       = 1 * time.Minute
)

type newAgentRun struct {
	done              chan struct{}
	status            int
	body              []byte
	at                time.Time
	sessionID         string
	userID            int64
	reqKey            string
	kind              string
	dir               string
	workspace         string
	pane              string
	termID            string
	stage             string
	startName         string
	wtPath            string
	wtBranch          string
	prompt            string
	confirmedKey      string
	isTmux            bool
	paneAttempted     bool
	definiteFail      bool
	unconfirmed       bool
	panePID           int64
	exitTok           string
	codexFork         bool
	resume            string
	label             string
	rewindBack        int
	rewindAtText      string
	rewindAtImages    int
	rewindHasAtImages bool
	rewindClear       bool
	codexAfterState   int                  // 0=not started, 1=running, 2=done (guarded by newAgents.mu)
	codexAfterCh      chan struct{}        // closed when codexAfterState becomes 2
	rewound           bool                 // guarded by newAgents.mu once run.done closes
	rewoundCleared    bool                 // guarded by newAgents.mu once run.done closes
	named             bool                 // guarded by newAgents.mu once run.done closes
	promptRecorded    bool                 // guarded by newAgents.mu
	promptResult      promptDeliveryResult // guarded by newAgents.mu
}

type uncertainLaunch struct {
	run       *newAgentRun
	key       string
	pane      string
	workspace string
	stage     string
	dir       string
	kind      string
	expiresAt time.Time
}

// classifyNewAgentLaunchErr maps a launch failure error to a bounded,
// controlled classification token for structured server logs. It never emits
// raw error text, remote API messages, or terminal output.
func classifyNewAgentLaunchErr(err error) string {
	switch {
	case err == nil:
		return "launch_protocol_failed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, sshx.ErrBusy):
		return "ssh_busy"
	}
	var apiErr *herdr.APIError
	if errors.As(err, &apiErr) {
		var b strings.Builder
		for i := 0; i < len(apiErr.Code) && b.Len() < 40; i++ {
			ch := apiErr.Code[i]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.' || ch == '-' {
				b.WriteByte(ch)
			}
		}
		if b.Len() > 0 {
			return "herdr_api:" + b.String()
		}
		return "herdr_api"
	}
	var exitErr *sshx.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Sprintf("ssh_exit:%d", exitErr.Status)
	}
	return "rpc_or_exec_error"
}

type cachedHome struct {
	dir        string
	retryAfter time.Time
}

type cachedSpawnPath struct {
	val        string
	retryAfter time.Time
}

const herdrSpawnPathMarker = "__CORRAL_SPAWN_PATH__="

var herdrSpawnPathCommand = "/bin/sh -c " + sshx.QuoteShell(agentExtraPathSh+"\nprintf '"+herdrSpawnPathMarker+"%s\\n' \"$PATH\"")

type newAgents struct {
	mu         sync.Mutex
	runs       map[string]*newAgentRun     // by person, session, key
	busy       map[string]bool             // by person and session
	uncertain  map[string]*uncertainLaunch // by person, session, normalized dir, kind
	homes      map[string]cachedHome       // cached remote home dir (or failure backoff) by session ID
	spawnPaths map[string]cachedSpawnPath  // cached supplemental PATH (or failure backoff) by session ID
}

// POST /api/sessions/{id}/agents {"dir", "kind", "label", "resume", "fork", "at", "worktree", "key"}
// → {"workspace", "pane"} (from a tmux session: {"tmux": its own session's
// name}); 409 unsupported (neither), in_progress (that
// key under way), 429 busy (another under way); 400 bad_folder; 422
// start_failed (herdr's own words; "closed": the workspace made for it was
// closed again).
func (s *Server) apiNewAgent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Dir    string `json:"dir"`
		Kind   string `json:"kind"`
		Label  string `json:"label"`
		Resume string `json:"resume"`
		Fork   bool   `json:"fork"` // (resume a copy: Claude Code's or Codex's; the folder, the session's own)
		At     string `json:"at"`   // (fork: of it up to before this message the person typed; Claude Code's)
		// (fork, Codex's: rewound in its own terminal to before the person's
		// message back-th from the last, its words at_text — codexRewind.)
		Back             int    `json:"back"`
		AtText           string `json:"at_text"`
		AtImages         *int   `json:"at_images"`
		Clear            bool   `json:"clear"`           // (its input emptied after: the message taken to the page's own)
		Worktree         bool   `json:"worktree"`        // (not with resume: a session taken up stays where it was)
		WorktreeBranch   string `json:"worktree_branch"` // (optional branch name when creating a Herdr Git worktree)
		ParentPane       string `json:"parent_pane"`     // (optional herdr parent pane to record corral_spawn lineage)
		Placement        string `json:"placement"`       // ("workspace" (default) or "split" inside parent_pane's workspace)
		Prompt           string `json:"prompt"`          // (initial prompt for new Devin sessions, delivered via gated pane paste after startup)
		Model            string `json:"model"`           // (optional startup --model value for new sessions)
		Effort           string `json:"effort"`          // (optional startup reasoning/thinking effort for claude/codex/agy)
		Mode             string `json:"mode"`            // (optional startup --mode for agy: accept-edits|auto|plan)
		Sandbox          bool   `json:"sandbox"`         // (optional startup --sandbox for agy)
		AgyTransport     string `json:"agy_transport"`   // (optional "terminal" | "acp" for agy)
		Key              string `json:"key"`
		IntentID         string `json:"intent_id"`
		ConfirmDuplicate bool   `json:"confirm_duplicate"` // (user confirmed starting another agent despite a recent uncertain launch)
		InSession        bool   `json:"in_session"`        // (tmux: start the agent in a new window of this tmux session instead of creating another tmux session)
	}
	err := readJSON(r, &b)
	if err == nil && b.Kind == "pi" {
		writeError(w, http.StatusConflict, "read_only_agent", "pi is read-only here; start or resume it in the terminal")
		return
	}
	model := strings.TrimSpace(b.Model)
	if err == nil && model != "" && (!agentModelOK(b.Kind, model) || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "invalid_model", "model name contains invalid characters or cannot be used here")
		return
	}
	effort := strings.TrimSpace(b.Effort)
	if err == nil && effort != "" && (!agentEffortOK(b.Kind, effort) || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "invalid_effort", "effort level is invalid or not supported for this agent")
		return
	}
	mode := strings.TrimSpace(b.Mode)
	agyTransport := strings.TrimSpace(b.AgyTransport)
	if agyTransport != "" && agyTransport != "terminal" && agyTransport != persistACP {
		writeError(w, http.StatusBadRequest, "bad_request", "agy_transport must be terminal or acp")
		return
	}
	if agyTransport == persistACP && b.Kind != "agy" {
		writeError(w, http.StatusBadRequest, "bad_request", "agy_transport=acp is only supported for Antigravity")
		return
	}
	if agyTransport == persistACP && mode != "" {
		mode = uiModeToACP(mode)
	}
	if err == nil && mode != "" && (!agentModeOK(b.Kind, mode) || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "invalid_mode", "execution mode is invalid or not supported for this agent")
		return
	}
	if err == nil && b.Sandbox && (b.Kind != "agy" || b.Resume != "") {
		writeError(w, http.StatusBadRequest, "bad_request", "sandbox option is only supported for new Antigravity sessions")
		return
	}
	prompt := ""
	promptOK := true
	if b.Prompt != "" {
		if b.Kind != "devin" || b.Resume != "" {
			promptOK = false
		} else if p, ok := sendText(b.Prompt); !ok || len(p) > maxDevinPrompt {
			promptOK = false
		} else {
			prompt = p
		}
	}
	hasAtImages := b.AtImages != nil
	atImages := 0
	if b.AtImages != nil {
		atImages = *b.AtImages
	}
	isTerminal := b.Kind == "terminal"
	if err != nil || !promptOK || (!agentKinds[b.Kind] && !isTerminal) ||
		(isTerminal && (b.Resume != "" || b.Fork || b.Worktree || b.ParentPane != "" || b.Placement != "" || model != "" || effort != "" || mode != "" || b.Sandbox || b.Prompt != "")) ||
		!newAgentKey.MatchString(b.Key) ||
		(b.IntentID != "" && !launchIntentIDRE.MatchString(b.IntentID)) ||
		(b.ParentPane != "" && !herdrPaneID.MatchString(b.ParentPane)) ||
		(b.Placement != "" && b.Placement != "workspace" && b.Placement != "split") ||
		(b.Placement == "split" && b.ParentPane == "") ||
		(b.Resume != "" && !((b.Kind == "opencode" && ocSessionID.MatchString(b.Resume)) || (b.Kind == "devin" && devinSessionID.MatchString(b.Resume)) || ((b.Kind == "claude" || b.Kind == "codex" || b.Kind == "agy") && sessionUUID.MatchString(b.Resume)))) ||
		(b.Fork && (b.Resume == "" || b.Kind == "agy" || b.Kind == "opencode" || b.Kind == "devin")) || (b.At != "" && (!b.Fork || b.Kind != "claude" || !sessionUUID.MatchString(b.At))) ||
		(b.Worktree && (b.Resume != "" || b.Placement == "split")) ||
		(!b.Worktree && b.WorktreeBranch != "") ||
		!worktreeBranchOK(strings.TrimSpace(b.WorktreeBranch)) ||
		(b.Back != 0 && (!b.Fork || b.Kind != "codex" || b.Back < 1 || b.Back > codexRewindMax || strings.TrimSpace(b.AtText) == "" || utf8.RuneCountInString(b.AtText) > 4000 || atImages < 0 || atImages > 100 || (atImages > 0 && b.Clear))) ||
		(b.Back == 0 && (b.AtText != "" || (b.AtImages != nil && *b.AtImages != 0) || b.Clear)) {
		writeError(w, http.StatusBadRequest, "bad_request", "folder, kind and key are required")
		return
	}
	b.WorktreeBranch = strings.TrimSpace(b.WorktreeBranch)
	dir, ok := agentDir(b.Dir)
	if !ok && !b.Fork {
		writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required", map[string]any{"reason": "format"})
		return
	}
	if b.Kind == "agy" && agyTransport == persistACP {
		u := currentUser(r)
		ts, rerr := s.resolveWorkSession(u.ID, r.PathValue("id"))
		if rerr != nil {
			writeError(w, http.StatusNotFound, "not_found", "no such session")
			return
		}
		if b.Placement == "split" || b.Fork {
			writeError(w, http.StatusBadRequest, "bad_request", "split and fork are not supported in ACP mode")
			return
		}
		cleanLabel := strings.TrimSpace(b.Label)
		if utf8.RuneCountInString(cleanLabel) > maxAgentLabel {
			cleanLabel = string([]rune(cleanLabel)[:maxAgentLabel])
		}
		sctx, scancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer scancel()
		res, serr := s.spawnAgyACPWorkerRemote(sctx, u.ID, ts.HostID, dir, b.Resume, cleanLabel, model, effort, uiModeToACP(mode), b.Sandbox, b.Worktree, b.WorktreeBranch, ts.Client())
		if serr != nil {
			writeSpawnACPError(w, serr)
			return
		}
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer acancel()
		s.audit(r.WithContext(actx), "agents.new", ts.HostName, map[string]any{"session": res.ObsSess.ID, "kind": "agy", "transport": "acp", "resume": b.Resume != "", "worktree": b.Worktree, "outcome": "started"})
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id": res.ObsSess.ID,
			"pane":       persistACP,
			"workspace":  persistACP,
			"acp_sid":    res.SID,
			"transport":  persistACP,
		})
		return
	}
	// (A tmux session's: the agent in a tmux session of its own — or in a new
	// window of this tmux session when in_session is set — see newAgent.)
	var sess *term.Session
	var socket string
	var targetTmuxSession string
	if ts, err := s.resolveWorkSession(currentUser(r).ID, r.PathValue("id")); err == nil && ts.CurrentPersistence() == "tmux" {
		if b.Placement == "split" {
			writeError(w, http.StatusConflict, "unsupported", "split subagent is only supported in herdr sessions")
			return
		}
		if b.Worktree && !tmuxGitWorktreeKinds[b.Kind] && (worktreeFlag[b.Kind] == "" || b.WorktreeBranch != "") {
			writeError(w, http.StatusBadRequest, "bad_request", "git worktree isolation for this agent requires a herdr session")
			return
		}
		if ts.State() != term.StateRunning {
			writeError(w, http.StatusConflict, "not_running", "this session is not running")
			return
		}
		if b.InSession {
			targetTmuxSession = ts.CurrentTmuxSessionID()
			if targetTmuxSession == "" {
				targetTmuxSession = ts.CurrentTmuxSession()
			}
			if targetTmuxSession == "" || (!tmuxSessionIDRE.MatchString(targetTmuxSession) && !validTmuxSessionName(targetTmuxSession)) {
				writeError(w, http.StatusConflict, "not_running", "this session is not running")
				return
			}
		}
		sess = ts
	} else if sess, socket = s.herdrSessionWait(w, r, 15*time.Second); sess == nil {
		return
	}
	u := currentUser(r)
	who := sess.ID + "\x00" + strconv.FormatInt(u.ID, 10)
	key := who + "\x00" + b.Key
	if existing, isBusy := s.newAgents.checkReplayOrBusy(key, who); existing != nil || isBusy {
		if isBusy {
			writeError(w, http.StatusTooManyRequests, "busy", "another agent is being started in this session")
			return
		}
		s.replayNewAgentRun(w, r, sess, who, key, existing)
		return
	}
	var forkSrc string
	if b.Fork || (b.Kind == "codex" && b.Resume != "") {
		fctx, fcancel := context.WithTimeout(r.Context(), newAgentWait)
		var ferr error
		forkSrc, dir, ferr = s.forkSource(fctx, sess, b.Kind, b.Resume)
		fcancel()
		if errors.Is(ferr, errForkNotFound) {
			writeError(w, http.StatusNotFound, "no_session", "that conversation's record was not found on the host")
			return
		}
		if ferr != nil {
			writeFileError(w, ferr)
			return
		}
	}
	home := s.newAgents.homeOf(sess.ID)
	if dir != "" && home == "" && s.newAgents.needsHomeForUncertain(who, sess.ID, dir) {
		home = s.resolveSessionHome(r.Context(), sess)
	}
	normDir := normalizeLaunchDir(dir, home)
	devinPrompt := ""
	if b.Kind == "devin" && b.Resume == "" && prompt != "" {
		devinPrompt = prompt
	}
	// True write-ahead claim in SQLite BEFORE reserving or executing any remote
	// launch so retries across gateway restarts never spawn duplicate agents.
	claimedMuxSucceeded := false
	if b.IntentID != "" {
		outcome, existingIntent, cerr := s.claimNewAgentIntent(r.Context(), u.ID, sess, b.IntentID, b.Kind, dir, home, devinPrompt)
		if cerr != nil {
			writeError(w, http.StatusInternalServerError, "store_error", "failed to persist launch intent")
			return
		}
		if existingIntent != nil && existingIntent.MuxStep == store.LaunchStepSucceeded {
			claimedMuxSucceeded = true
		}
		switch outcome {
		case store.LaunchClaimConflict:
			writeErrorExtra(w, http.StatusConflict, "intent_conflict", "launch intent_id was already used with different target parameters", map[string]any{
				"intent": makeLaunchIntentView(existingIntent),
			})
			return
		case store.LaunchClaimAlreadySucceeded:
			writeErrorExtra(w, http.StatusConflict, "launch_already_succeeded", "agent launch intent already succeeded", map[string]any{
				"session_id": existingIntent.SessionID,
				"pane_id":    existingIntent.PaneID,
				"intent":     makeLaunchIntentView(existingIntent),
			})
			return
		case store.LaunchClaimUncertain:
			writeErrorExtra(w, http.StatusConflict, "launch_intent_uncertain", "agent launch intent is in flight or has an uncertain outcome", map[string]any{
				"intent": makeLaunchIntentView(existingIntent),
			})
			return
		}
	}
	run, first, busy, dup := s.newAgents.takeWithOpts(key, who, newAgentTakeOpts{
		sessionID:         sess.ID,
		userID:            u.ID,
		reqKey:            b.Key,
		kind:              b.Kind,
		dir:               normDir,
		home:              home,
		prompt:            devinPrompt,
		isTmux:            socket == "",
		confirmDuplicate:  b.ConfirmDuplicate,
		codexFork:         b.Kind == "codex" && b.Fork,
		resume:            b.Resume,
		rewindBack:        b.Back,
		rewindAtText:      b.AtText,
		rewindAtImages:    atImages,
		rewindHasAtImages: hasAtImages,
		rewindClear:       b.Clear,
	})
	switch {
	case busy:
		if b.IntentID != "" {
			s.revertClaimedNewAgentIntent(r.Context(), u.ID, b.IntentID, "busy", devinPrompt != "", claimedMuxSucceeded)
		}
		writeError(w, http.StatusTooManyRequests, "busy", "another agent is being started in this session")
		return
	case dup != nil:
		if b.IntentID != "" {
			s.revertClaimedNewAgentIntent(r.Context(), u.ID, b.IntentID, "recent_uncertain", devinPrompt != "", claimedMuxSucceeded)
		}
		extra := map[string]any{"key": dup.key}
		if dup.pane != "" {
			extra["pane"] = dup.pane
		}
		if dup.workspace != "" {
			extra["workspace"] = dup.workspace
		}
		if dup.stage != "" {
			extra["stage"] = dup.stage
		}
		writeErrorExtra(w, http.StatusConflict, "recent_uncertain", "a recent launch for this folder and agent has an uncertain outcome", extra)
		return
	case !first:
		s.replayNewAgentRun(w, r, sess, who, key, run)
		return
	}
	// (Not the asking request's: once begun, it is seen through, what it
	// made closed again where it failed, whoever is still waiting.)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), newAgentWait+30*time.Second)
	defer cancel()
	rec := &recorder{header: http.Header{}}
	s.newAgent(ctx, rec, sess, socket, dir, b.Kind, b.Label, agentStart{resume: b.Resume, fork: b.Fork, forkSrc: forkSrc, at: b.At, worktree: b.Worktree, worktreeBranch: b.WorktreeBranch, back: b.Back, atText: b.AtText, atImages: atImages, hasAtImages: hasAtImages, clear: b.Clear, parentPane: b.ParentPane, placement: b.Placement, prompt: prompt, model: model, effort: effort, mode: mode, sandbox: b.Sandbox, key: b.Key, intentID: b.IntentID, inSession: b.InSession && socket == "", targetTmuxSession: targetTmuxSession}, run)
	if b.IntentID != "" {
		s.recordNewAgentIntentFinish(ctx, u.ID, sess, b.IntentID, run, rec.status, rec.body.Bytes(), devinPrompt != "")
	}
	clientLost := r.Context().Err() != nil
	s.newAgents.finishRun(key, who, run, rec.status, rec.body.Bytes(), clientLost)
	for k, v := range rec.header {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.status)
	if _, writeErr := w.Write(rec.body.Bytes()); writeErr != nil && rec.status == http.StatusOK {
		s.newAgents.markUncertain(who, run)
	}
	outcome := "started"
	if rec.status != http.StatusOK {
		outcome = "failed"
	}
	actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer acancel()
	auditDetail := map[string]any{"session": sess.ID, "kind": b.Kind, "resume": b.Resume != "", "fork": b.Fork, "at": b.At != "" || b.Back > 0, "worktree": b.Worktree, "placement": b.Placement, "outcome": outcome}
	if st := s.newAgents.runStage(run); st != "" {
		auditDetail["stage"] = st
	}
	s.audit(r.WithContext(actx), "agents.new", sess.HostName, auditDetail)
}

// agentStart: how an agent is started: anew (in a worktree of its own, or
// not), taking up a session of before (resume), or a copy of one (fork; of
// it up to the message at, where at is given).
type agentStart struct {
	resume               string
	fork                 bool
	forkSrc              string // pre-resolved log path from forkSource in apiNewAgent
	at                   string
	worktree             bool
	worktreeBranch       string   // optional custom branch for Herdr worktree.create
	herdrWorktree        bool     // true when Herdr already created the git worktree workspace
	back                 int      // (a Codex's copy: rewound to before the person's message back-th from the last — codexRewind)
	atText               string   // (its words)
	atImages             int      // (how many images the rewound message itself had)
	hasAtImages          bool     // (false when an older client omitted at_images)
	clear                bool     // (its input emptied once seen holding them)
	parentPane           string   // (optional herdr parent pane for corral_spawn lineage)
	placement            string   // ("workspace" or "split")
	prompt               string   // (optional initial prompt for new Devin sessions, delivered via gated pane paste after startup)
	model                string   // (optional validated startup model, passed via modelFlag[kind])
	effort               string   // (optional validated startup effort for claude/codex/agy)
	mode                 string   // (optional validated startup --mode for agy)
	sandbox              bool     // (optional startup --sandbox for agy)
	allowResumeConfig    bool     // (internal: allow model/effort/mode/sandbox with resume during ACP->Terminal conversion)
	key                  string   // (idempotency key, reused as spawn evidence_key)
	intentID             string   // (optional persistent write-ahead launch_intent id)
	noExitRecord         bool     // (when CORRAL_EXITED_AGENTS=off, launch with bare exec without exit-code capture)
	exitTok              string   // (pre-generated launch token when CORRAL_EXITED_AGENTS=on)
	claudeVersion        string   // host's Claude Code version (empty: unknown -> keep inline ask hook)
	permHookBin          string   // absolute host corrald binary path when host advertises permission_hook
	permHookSocket       string   // host corrald unix socket path when host advertises permission_hook
	permHookLaunch       string   // random URL-safe launch token routing hook requests back to this owner/session/pane
	permHookSubagent     bool     // host corrald advertises permission_hook_subagent
	permHookSubagentHold int      // per-user subagent hold seconds (0..600) passed via --subagent-hold when permHookSubagent is true
	devinLiveVersion     string   // live-probed Devin CLI version right before launch (P1-02)
	devinLiveBin         string   // exact resolved Devin CLI absolute path probed right before launch (Round 3 §2)
	devinConfigHash      string   // live-probed ~/.config/devin/config.json hash right before launch
	inSession            bool     // tmux: launch in a new window of targetTmuxSession instead of creating a new tmux session
	targetTmuxSession    string   // validated tmux session ID or name when inSession is true
	extraFlags           []string // validated preserved CLI flags for in-place agent restart (agents_restart.go)
}

func (s *Server) newAgent(ctx context.Context, w http.ResponseWriter, sess *term.Session, socket, dir, kind, label string, how agentStart, run *newAgentRun) {
	// A copy: of the session's log found by its id, in the folder it began
	// in (not the one asked for: the copy is of that folder's session).
	src := how.forkSrc
	// (A Codex's taken up: in the folder it began in, as its copy's is.)
	if src == "" && (how.fork || (kind == "codex" && how.resume != "")) {
		var err error
		src, dir, err = s.forkSource(ctx, sess, kind, how.resume)
		if errors.Is(err, errForkNotFound) {
			writeError(w, http.StatusNotFound, "no_session", "that conversation's record was not found on the host")
			return
		}
		if err != nil {
			writeFileError(w, err)
			return
		}
	} else if src == "" && kind == "claude" && how.resume != "" {
		// Best-effort source lookup for plain Claude resume so both herdr and tmux
		// pass the log's CLAUDE_CONFIG_DIR; if not found, keep existing behavior.
		if foundSrc, ferr := s.findForkSourcePath(ctx, sess, "claude", how.resume); ferr == nil {
			src = foundSrc
		}
	}
	// Resolve config home from the source log path (CLAUDE_CONFIG_DIR / CODEX_HOME)
	// so both herdr and tmux launch against the exact home that holds the log.
	var claudeCfgDir, codexHome string
	err := s.withSFTP(ctx, sess, newAgentDirStatLimit, func(c *sftplite.Client) error {
		if strings.HasPrefix(dir, "~") {
			home, rerr := c.RealPath(".")
			if rerr != nil {
				return rerr
			}
			if strings.HasPrefix(home, "/") {
				home = path.Clean(home)
				s.newAgents.rememberHome(sess.ID, home)
				dir = normalizeLaunchDir(dir, home)
			} else {
				dir = path.Join(home, strings.TrimPrefix(dir, "~"))
			}
		}
		if kind == "claude" && src != "" {
			realCfg := ""
			if cfgDir, ok := claudeConfigDirFromLog(src); ok {
				if rp, rerr := c.RealPath(cfgDir); rerr == nil {
					realCfg = rp
				}
			}
			claudeCfgDir = claudeForkConfigDir(src, realCfg)
		} else if kind == "codex" && src != "" {
			if ch := codexHomeFromLog(src); ch != "" {
				if rp, rerr := c.RealPath(ch); rerr == nil && strings.HasPrefix(rp, "/") {
					codexHome = path.Clean(rp)
				} else {
					codexHome = ch
				}
			}
		}
		fi, err := c.Stat(dir)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return errNotDir
		}
		return nil
	})
	if errors.Is(err, errNotDir) {
		writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "not a directory", map[string]any{"reason": "not_dir"})
		return
	}
	if errors.Is(err, fs.ErrNotExist) {
		writeErrorExtra(w, http.StatusBadRequest, "bad_folder", "no such folder", map[string]any{"reason": "not_found"})
		return
	}
	if err != nil {
		writeFileError(w, err)
		return
	}
	s.newAgents.setRunDir(run, dir)
	rawLabel := cleanAgentLabel(label)
	label = agentLabel(label, dir)
	s.newAgents.setRunLabel(run, label)
	// Claude Code's: its log (up to a message, where one is named) a
	// session of its own, taken up as one. (Gone again where no agent was
	// started on it.)
	keep := true
	if how.fork && kind == "claude" {
		id, err := s.forkCopy(ctx, sess, src, how.resume, how.at)
		switch {
		case errors.Is(err, sshx.ErrBusy):
			writeSSHChannelsBusy(w)
			return
		case errors.Is(err, errForkAt):
			writeError(w, http.StatusBadRequest, "bad_message", "that is not a message of yours in this conversation")
			return
		case err != nil:
			writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", err.Error(), map[string]any{"closed": true})
			return
		}
		how.resume, how.fork = id, false
		defer func() {
			if !keep {
				s.dropForkCopy(sess, src, id)
			}
		}()
	}
	if kind == "claude" {
		how.claudeVersion = s.claudeVersionForStart(ctx, sess)
		if s.corrald != nil {
			if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok {
				how.permHookBin = tgt.BinPath
				how.permHookSocket = tgt.SocketPath
				how.permHookSubagent = tgt.SupportsSubagent
				if tgt.SupportsSubagent {
					how.permHookSubagentHold = s.subagentPermHoldSeconds(ctx, sess.OwnerID)
				}
			}
		}
	} else if kind == "devin" && s.corrald != nil {
		if admitted, liveVer, liveBin, cfgHash := s.probeLiveDevinForLaunch(ctx, sess.OwnerID, sess.HostID, sess.Client()); admitted {
			if tgt, ok := s.corrald.PermissionHookTargetForHost(sess.OwnerID, sess.HostID); ok && tgt.SupportsDevin {
				how.permHookBin = tgt.BinPath
				how.permHookSocket = tgt.SocketPath
				how.devinLiveVersion = liveVer
				how.devinLiveBin = liveBin
				how.devinConfigHash = cfgHash
			}
		}
	}
	// From a tmux session (no herdr): the agent in a tmux session of its own
	// (or in a new window of this tmux session when how.inSession is set),
	// named after it, in the folder; the page opens a terminal on it.
	if socket == "" {
		name := agentName(label, kind)
		sessionName := name
		if how.inSession {
			if cur := sess.CurrentTmuxSession(); cur != "" {
				sessionName = cur
			}
		}
		// (A Codex's or Claude Code's conversation taken up or copied: in the
		// config home its log is in.)
		home := ""
		if kind == "codex" && codexHome != "" {
			home = codexHome
		} else if kind == "claude" && claudeCfgDir != "" {
			home = claudeCfgDir
		}
		tmuxSock := tmuxSocketOf(sess)
		if (kind == "claude" || kind == "devin") && how.permHookBin != "" && how.permHookSocket != "" {
			if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
				OwnerID:     sess.OwnerID,
				HostID:      sess.HostID,
				TmuxSession: sessionName,
				TmuxSocket:  tmuxSock,
			}); terr == nil {
				how.permHookLaunch = tok
			}
		}
		if !s.exitedAgentsEnabled() {
			how.noExitRecord = true
		} else if kind != "terminal" {
			how.exitTok = newExitToken()
			// Pre-register the launch token in SQLite (state="requested") BEFORE
			// running the remote creation script so an SSH disconnect before receipt
			// can still bind via .created + .claimed on the next scan (v2 §2.3, v6 §1).
			s.tmuxWatch.registerPendingLaunch(ctx, tmuxPendingLaunch{
				ownerID:    sess.OwnerID,
				hostID:     sess.HostID,
				muxSession: sessionName,
				agent:      kind,
				title:      label,
				cwd:        dir,
				exitTok:    how.exitTok,
				launchedAt: exitedNow().UnixMilli(),
				state:      store.PendingStateRequested,
			})
		}
		s.newAgents.markPaneAttempted(run)
		tmuxCreateAt := time.Now()
		res, err := sshx.Exec(ctx, sess.Client(), agentTmuxCmdWithSocket(name, dir, kind, home, how, tmuxSock), 8<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		out := res.Out
		if errors.Is(err, sshx.ErrBusy) {
			keep = false
			s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
			if how.exitTok != "" {
				s.tmuxWatch.endPendingLaunch(ctx, how.exitTok)
			}
			s.newAgents.markDefiniteFail(run)
			s.newAgents.setRunStage(run, "tmux_create")
			s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "tmux", "kind", kind, "stage", "tmux_create", "elapsed_ms", time.Since(tmuxCreateAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
			writeSSHChannelsBusy(w)
			return
		}
		if s.exitedAgentsEnabled() && kind != "terminal" {
			proto, hasProto := parseTmuxWrapperProto(string(out), how.exitTok)
			if !hasProto {
				// Creation command failed before emitting our token-scoped protocol block
				// (e.g. tmux new-session/new-window returned exit 1 or SSH dropped).
				keep = false
				s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
				trimmed := strings.TrimSpace(string(out))
				why := trimmed
				if why == "" && err != nil {
					why = err.Error()
				}
				safeWhy := truncate(maskSecrets(why), 600)
				s.newAgents.setRunStage(run, "tmux_create")
				s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "tmux", "kind", kind, "stage", "tmux_create", "elapsed_ms", time.Since(tmuxCreateAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
				var exitErr *sshx.ExitError
				if res.Ended && errors.As(err, &exitErr) && exitErr.Status == 1 {
					if how.exitTok != "" {
						s.tmuxWatch.endPendingLaunchScoped(ctx, sess.OwnerID, sess.HostID, how.exitTok)
					}
					s.newAgents.markDefiniteFail(run)
					writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", safeWhy, map[string]any{"closed": true, "stage": "tmux_create"})
					return
				}
				// Uncertain (e.g. SSH disconnect before protocol receipt): keep state="requested"
				// so the watcher can bind via .created + .claimed on the next scan!
				writeError(w, http.StatusUnprocessableEntity, "start_failed", safeWhy)
				return
			}
			// Valid token-scoped protocol block received (P1-1, P1-2, P1-3).
			created := proto.Created
			tmuxSID := proto.SessionID
			srvKey := ""
			var paneID string
			var panePID, shellStart int64
			var bootID, cacheDir string
			if created != nil {
				srvKey = tmuxServerIdentityKey(created.ServerPID, created.ServerStart)
				paneID = created.PaneID
				panePID = created.PanePID
				shellStart = created.ShellStart
				bootID = created.BootID
				cacheDir = created.CacheDir
			}
			if paneID == "" && proto.PaneID != "" {
				paneID = proto.PaneID
				panePID = proto.PanePID
			}
			if created != nil && created.PanePID > 0 {
				s.newAgents.setRunTmuxIdentity(run, created.PanePID, how.exitTok)
			} else if how.exitTok != "" {
				s.newAgents.setRunTmuxIdentity(run, 0, how.exitTok)
			}
			srvPID, _, _ := strings.Cut(srvKey, ":")
			boundOK := wrapperBindingMatchesCreatedAndClaimed(how.exitTok, created, proto.Claimed)
			instID := ""
			if srvKey != "" && paneID != "" && panePID > 0 {
				instID = exitedAgentInstanceID(
					s, sess.OwnerID, sess.HostID, store.PersistTmux,
					srvKey, paneID, tmuxProcIdentityKey(0, 0, panePID, shellStart),
				)
			}
			nowMs := exitedNow().UnixMilli()
			// Helper to emit a unified unconfirmed response (P1-2, P2-新1, P2-新2):
			// keeps pending launch registered for watcher, preserves the uncertain
			// dedup guard in newAgents, and NEVER sends Devin initial prompt or runs
			// codex fork mutations against a potentially respawned pane.
			respondUnconfirmed := func() {
				state := store.PendingStateRequested
				if boundOK {
					state = store.PendingStateBound
				}
				if created != nil {
					s.tmuxWatch.registerPendingLaunch(ctx, tmuxPendingLaunch{
						ownerID:    sess.OwnerID,
						hostID:     sess.HostID,
						serverKey:  srvKey,
						muxSession: sessionName,
						sessionID:  tmuxSID,
						paneID:     paneID,
						panePID:    panePID,
						paneStart:  shellStart,
						shellPID:   panePID,
						shellStart: shellStart,
						bootID:     bootID,
						cacheDir:   cacheDir,
						state:      state,
						agent:      kind,
						title:      label,
						cwd:        dir,
						exitTok:    how.exitTok,
						instanceID: instID,
						launchedAt: nowMs,
					})
				}
				s.newAgents.setRunTarget(run, sessionName, paneID, "", "", "", "")
				s.newAgents.markUnconfirmed(run)
				out2 := map[string]any{
					"tmux":        sessionName,
					"tmux_socket": tmuxSock,
					"unconfirmed": true,
				}
				if how.inSession {
					out2["in_session"] = true
					if paneID != "" {
						out2["pane"] = paneID
					}
				}
				if tmuxSID != "" {
					out2["tmux_session_id"] = tmuxSID
				}
				if kind == "devin" && how.resume == "" && how.prompt != "" {
					out2["prompt_sent"] = false
					out2["prompt"] = how.prompt
				}
				if how.worktree {
					wtPath, wtBranch := tmuxMadeWorktree(string(out))
					if wtPath == "" {
						wtPath = dir
					}
					if wtBranch == "" {
						wtBranch = how.worktreeBranch
					}
					out2["worktree_path"] = wtPath
					out2["worktree_branch"] = wtBranch
				}
				if how.inSession {
					s.tmuxWatch.nudge(sess.ID)
				}
				writeJSON(w, http.StatusOK, out2)
			}
			switch proto.Outcome {
			case "launchfail":
				lf := proto.LaunchFail
				// Strict token + full shell identity verification for launchfail (P1-2, P1-3, P2-新2):
				// require ShellPID, ShellStart (>0), AND BootID to all match .created.
				lfValid := lf != nil && created != nil && created.Token == how.exitTok && lf.Token == how.exitTok &&
					wrapperShellIdentityMatches(created.PanePID, created.ShellStart, created.BootID, lf.ShellPID, lf.ShellStart, lf.BootID)
				if !lfValid {
					// P2-新2: Incomplete identity (e.g. missing boot_id or shellStart) or
					// mismatched launchfail degrades uniformly to unconfirmed rather than
					// returning 422 start_failed + "launch status unconfirmed".
					respondUnconfirmed()
					return
				}
				keep = false
				s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
				detail := fmt.Sprintf("%s (%s)", lf.Cmd, lf.Reason)
				if lf.Path != "" && lf.Path != "not_found" {
					detail = fmt.Sprintf("%s (%s: %s)", lf.Cmd, lf.Path, lf.Reason)
				}
				if instID == "" {
					instID = exitedAgentInstanceID(
						s, sess.OwnerID, sess.HostID, store.PersistTmux,
						srvKey, paneID, "tok:"+how.exitTok,
					)
				}
				rec := store.ExitedAgent{
					OwnerID:        sess.OwnerID,
					HostID:         sess.HostID,
					InstanceID:     instID,
					Backend:        store.PersistTmux,
					ServerKey:      tmuxSeenServerKey(sess.HostConfig, tmuxSock, srvPID),
					MuxSession:     sessionName,
					SessionID:      tmuxSID,
					PaneID:         paneID,
					StablePaneID:   fmt.Sprintf("tmux:%s:%s", srvKey, paneID),
					PanePID:        panePID,
					PaneStart:      shellStart,
					WorkspaceID:    "@exited-" + paneID,
					WorkspaceLabel: sessionName,
					Agent:          kind,
					Title:          label,
					Cwd:            dir,
					ExitAbnormal:   true,
					FailKind:       "launch_failed",
					ExitReason:     truncate(detail, 240),
					Confidence:     exitConfExplicit,
					Source:         "wrapper:launch_failed",
					Seq:            1,
					Round:          1,
					Seen:           false,
					ExitedAt:       nowMs,
				}
				// P1-1 & P1-新6: Persist explicit preflight launch_failed so it stays in "Needs you"
				// with Error tag; only queue remote file delete after SQLite tombstone succeeds.
				if mergedRec, changed, persisted := s.exitedAgents.recordExit(ctx, rec); persisted {
					if s.tmuxWatch.endPendingLaunchScoped(ctx, sess.OwnerID, sess.HostID, how.exitTok) {
						s.tmuxWatch.queueDeleteTokenSpecs(tmuxHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig}, []wrapperTokenSpec{{Token: how.exitTok, CacheDir: cacheDir}})
					}
					if changed {
						s.tmuxWatch.syncExitedRecord(mergedRec.OwnerID, mergedRec.HostID, mergedRec)
					}
					if s.events != nil {
						s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
					}
				} else if boundOK {
					s.tmuxWatch.registerPendingLaunch(ctx, tmuxPendingLaunch{
						ownerID: sess.OwnerID, hostID: sess.HostID, serverKey: srvKey,
						muxSession: sessionName, sessionID: tmuxSID, paneID: paneID,
						panePID: panePID, paneStart: shellStart, shellPID: panePID,
						shellStart: shellStart, bootID: bootID, cacheDir: cacheDir,
						state: store.PendingStateBound, agent: kind, title: label, cwd: dir,
						exitTok: how.exitTok, instanceID: instID, launchedAt: nowMs,
					})
				}
				s.newAgents.markDefiniteFail(run)
				s.newAgents.setRunStage(run, "tmux_launch")
				safeDetail := truncate(maskSecrets(detail), 600)
				s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "tmux", "kind", kind, "stage", "tmux_launch", "elapsed_ms", time.Since(tmuxCreateAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
				writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", safeDetail, map[string]any{"closed": true, "launch_failed": true, "stage": "tmux_launch"})
				return

			case "exited_fast":
				// P1-新1 & P1-1: Fast exit during startup poll MUST check whether the
				// watcher already observed & verified the child body (Path R) during
				// the startup window before falling back to Path Q unknown!
				existingPL, hasExisting := s.tmuxWatch.snapshotPendingLaunch(how.exitTok)
				if hasExisting && existingPL.verifiedKind != "" && proto.Exit == nil {
					// Watcher already observed child body, but protocol receipt did not
					// carry .exit yet: defer final classification to watcher instead of
					// overwriting Path R with Path Q!
					respondUnconfirmed()
					return
				}
				s.permHooks.removeLaunch(how.permHookLaunch)
				if instID == "" {
					if hasExisting && existingPL.instanceID != "" {
						instID = existingPL.instanceID
					} else {
						instID = exitedAgentInstanceID(
							s, sess.OwnerID, sess.HostID, store.PersistTmux,
							srvKey, paneID, "tok:"+how.exitTok,
						)
					}
				}
				dec := wrapperDecision{
					Ready:        true,
					ExitAbnormal: false,
					FailKind:     "exit_unknown",
					ExitReason:   "fast_exit",
					Confidence:   exitConfInferred,
					Source:       "wrapper:path_q_unknown",
				}
				if hasExisting && (existingPL.verifiedKind != "" || existingPL.invalidated) {
					effShellPID, effShellStart, effBoot := panePID, shellStart, bootID
					if effShellPID <= 0 {
						effShellPID = existingPL.shellPID
					}
					if effShellStart <= 0 {
						effShellStart = existingPL.shellStart
					}
					if effBoot == "" {
						effBoot = existingPL.bootID
					}
					dec = evaluateWrapperExit(
						effShellPID, effShellStart, effBoot,
						existingPL.childPID, existingPL.childStart,
						wrapperBodyClass(existingPL.verifiedKind),
						existingPL.invalidated,
						nil, proto.Exit,
					)
				}
				var exitSig string
				if dec.ExitCode != nil {
					exitSig = wrapperSignalHintForExitCode(*dec.ExitCode)
				}
				rec := store.ExitedAgent{
					OwnerID:        sess.OwnerID,
					HostID:         sess.HostID,
					InstanceID:     instID,
					Backend:        store.PersistTmux,
					ServerKey:      tmuxSeenServerKey(sess.HostConfig, tmuxSock, srvPID),
					MuxSession:     sessionName,
					SessionID:      tmuxSID,
					PaneID:         paneID,
					StablePaneID:   fmt.Sprintf("tmux:%s:%s", srvKey, paneID),
					PanePID:        panePID,
					PaneStart:      shellStart,
					WorkspaceID:    "@exited-" + paneID,
					WorkspaceLabel: sessionName,
					Agent:          kind,
					Title:          label,
					Cwd:            dir,
					ExitCode:       dec.ExitCode,
					ExitSignal:     exitSig,
					ExitAbnormal:   dec.ExitAbnormal,
					FailKind:       dec.FailKind,
					ExitReason:     dec.ExitReason,
					Confidence:     dec.Confidence,
					Source:         dec.Source,
					Seq:            1,
					Round:          1,
					Seen:           !dec.ExitAbnormal,
					ExitedAt:       nowMs,
				}
				if hasExisting && existingPL.childPID > 0 {
					rec.ProcPID = existingPL.childPID
					rec.ProcStart = existingPL.childStart
				}
				respAbnormal := dec.ExitAbnormal
				respCode := dec.ExitCode
				if mergedRec, changed, persisted := s.exitedAgents.recordExit(ctx, rec); persisted {
					if mergedRec.InstanceID != "" {
						respAbnormal = mergedRec.ExitAbnormal
						respCode = mergedRec.ExitCode
					}
					if s.tmuxWatch.endPendingLaunchScoped(ctx, sess.OwnerID, sess.HostID, how.exitTok) {
						s.tmuxWatch.queueDeleteTokenSpecs(tmuxHostKey{ownerID: sess.OwnerID, hostID: sess.HostID, hostConfig: sess.HostConfig}, []wrapperTokenSpec{{Token: how.exitTok, CacheDir: cacheDir}})
					}
					if changed {
						s.tmuxWatch.syncExitedRecord(mergedRec.OwnerID, mergedRec.HostID, mergedRec)
					}
					if s.events != nil {
						s.events.NotifyAgentsChanged(sess.OwnerID, sess.HostID)
					}
				} else if boundOK {
					// Keep bound row so watcher retries persistence on next scan.
					s.tmuxWatch.registerPendingLaunch(ctx, tmuxPendingLaunch{
						ownerID: sess.OwnerID, hostID: sess.HostID, serverKey: srvKey,
						muxSession: sessionName, sessionID: tmuxSID, paneID: paneID,
						panePID: panePID, paneStart: shellStart, shellPID: panePID,
						shellStart: shellStart, bootID: bootID, cacheDir: cacheDir,
						state: store.PendingStateBound, agent: kind, title: label, cwd: dir,
						exitTok: how.exitTok, instanceID: instID, launchedAt: nowMs,
					})
				}
				out2 := map[string]any{
					"tmux":          sessionName,
					"tmux_socket":   tmuxSock,
					"exited":        true,
					"exit_abnormal": respAbnormal,
					"instance_id":   instID,
				}
				if respCode != nil {
					out2["exit_code"] = *respCode
				} else {
					out2["exit_unknown"] = true
				}
				if how.inSession {
					out2["in_session"] = true
					if paneID != "" {
						out2["pane"] = paneID
					}
				}
				if tmuxSID != "" {
					out2["tmux_session_id"] = tmuxSID
				}
				if how.inSession {
					s.tmuxWatch.nudge(sess.ID)
				}
				writeJSON(w, http.StatusOK, out2)
				return

			case "unconfirmed":
				respondUnconfirmed()
				return

			case "started":
				// P1-2 & P1-3: Only transition to PendingStateBound when .claimed matched .created!
				// Otherwise stay PendingStateRequested so the watcher binds once .claimed arrives.
				state := store.PendingStateRequested
				if boundOK {
					state = store.PendingStateBound
				}
				if created != nil {
					s.tmuxWatch.registerPendingLaunch(ctx, tmuxPendingLaunch{
						ownerID:    sess.OwnerID,
						hostID:     sess.HostID,
						serverKey:  srvKey,
						muxSession: sessionName,
						sessionID:  tmuxSID,
						paneID:     paneID,
						panePID:    panePID,
						paneStart:  shellStart,
						shellPID:   panePID,
						shellStart: shellStart,
						bootID:     bootID,
						cacheDir:   cacheDir,
						state:      state,
						agent:      kind,
						title:      label,
						cwd:        dir,
						exitTok:    how.exitTok,
						instanceID: instID,
						launchedAt: nowMs,
					})
				}
				out2 := map[string]any{"tmux": sessionName, "tmux_socket": tmuxSock}
				if how.inSession {
					out2["in_session"] = true
					if paneID != "" {
						out2["pane"] = paneID
					}
				}
				if tmuxSID != "" {
					out2["tmux_session_id"] = tmuxSID
				}
				if how.permHookLaunch != "" {
					s.permHooks.updateTmuxLaunch(how.permHookLaunch, tmuxSID, paneID)
					if kind == "devin" {
						s.registerDevinLaunchBinding(ctx, sess, how, "tmux", "", "", "", tmuxSock, sessionName, tmuxSID, paneID, true)
					}
				}
				if kind == "codex" && how.fork {
					tp := tmuxRewindPane{sess: sess, tmuxSock: tmuxSock, pane: paneID, panePID: strconv.FormatInt(panePID, 10)}
					ok := paneID != "" && panePID > 0 && tmuxCopyCodex(ctx, &tp, how.resume, true)
					s.codexForkAfter(ctx, out2, tp, ok, how, label, dir)
					rwDone, _ := out2["rewound"].(bool)
					clDone, _ := out2["rewound_cleared"].(bool)
					nmDone, _ := out2["named"].(bool)
					s.newAgents.setCodexAfterResult(run, rwDone, clDone, nmDone)
				}
				if kind == "devin" && how.resume == "" && how.prompt != "" {
					pRes := promptNotRun
					if paneID != "" && tmuxSID != "" {
						pRes = s.devinSendInitialPrompt(ctx, sess, "tmux", sessionName, tmuxSID, tmuxSock, paneID, "", how.prompt, how.intentID)
					}
					s.recordPromptDeliveryOutcome(run, out2, pRes, how.prompt)
				}
				if how.worktree {
					wtPath, wtBranch := tmuxMadeWorktree(string(out))
					if wtPath == "" {
						wtPath = dir
					}
					if wtBranch == "" {
						wtBranch = how.worktreeBranch
					}
					out2["worktree_path"] = wtPath
					out2["worktree_branch"] = wtBranch
				}
				if how.inSession {
					s.tmuxWatch.nudge(sess.ID)
				}
				writeJSON(w, http.StatusOK, out2)
				return
			default:
				respondUnconfirmed()
				return
			}
		}
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "started") {
			keep = false
			s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
			trimmed := strings.TrimSpace(string(out))
			why := strings.TrimSpace(strings.TrimPrefix(trimmed, "exited"))
			if why == "" && err != nil {
				why = err.Error()
			}
			safeWhy := truncate(maskSecrets(why), 600)
			s.newAgents.setRunStage(run, "tmux_create")
			s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "tmux", "kind", kind, "stage", "tmux_create", "elapsed_ms", time.Since(tmuxCreateAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
			var exitErr *sshx.ExitError
			var extra map[string]any
			if res.Ended && errors.As(err, &exitErr) {
				switch exitErr.Status {
				case 1:
					extra = map[string]any{"closed": true, "stage": "tmux_create"}
				case 3:
					if strings.HasPrefix(trimmed, "exited") {
						extra = map[string]any{"closed": true, "stage": "tmux_create"}
					}
				case 4:
					extra = map[string]any{"closed": false, "stage": "tmux_create"}
				}
			}
			if extra != nil {
				s.newAgents.markDefiniteFail(run)
				writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", safeWhy, extra)
			} else {
				writeError(w, http.StatusUnprocessableEntity, "start_failed", safeWhy)
			}
			return
		}
		out2 := map[string]any{"tmux": sessionName, "tmux_socket": tmuxSock}
		if kind == "terminal" {
			out2["terminal"] = true
		}
		if how.inSession {
			out2["in_session"] = true
		}
		tmuxSID := tmuxMadeSessionID(string(out))
		if tmuxSID != "" {
			out2["tmux_session_id"] = tmuxSID
		}
		if how.inSession {
			if tp, ok := tmuxMadePane(sess, string(out)); ok && tp.pane != "" {
				out2["pane"] = tp.pane
			}
		}
		if how.permHookLaunch != "" {
			var tmuxPaneID string
			if tp, ok := tmuxMadePane(sess, string(out)); ok {
				tmuxPaneID = tp.pane
			}
			s.permHooks.updateTmuxLaunch(how.permHookLaunch, tmuxSID, tmuxPaneID)
			if kind == "devin" {
				s.registerDevinLaunchBinding(ctx, sess, how, "tmux", "", "", "", tmuxSock, sessionName, tmuxSID, tmuxPaneID, true)
			}
		}
		if kind == "codex" && how.fork {
			tp, ok := tmuxMadePane(sess, string(out))
			// (Its Codex, started as the copy — review fork6-1, fork7-2.)
			ok = ok && tmuxCopyCodex(ctx, &tp, how.resume, s.exitedAgentsEnabled())
			s.codexForkAfter(ctx, out2, tp, ok, how, label, dir)
			rwDone, _ := out2["rewound"].(bool)
			clDone, _ := out2["rewound_cleared"].(bool)
			nmDone, _ := out2["named"].(bool)
			s.newAgents.setCodexAfterResult(run, rwDone, clDone, nmDone)
		}
		if kind == "devin" && how.resume == "" && how.prompt != "" {
			tp, ok := tmuxMadePane(sess, string(out))
			pRes := promptNotRun
			if ok && tmuxSID != "" {
				pRes = s.devinSendInitialPrompt(ctx, sess, "tmux", sessionName, tmuxSID, tmuxSock, tp.pane, "", how.prompt, how.intentID)
			}
			s.recordPromptDeliveryOutcome(run, out2, pRes, how.prompt)
		}
		if how.worktree {
			wtPath, wtBranch := tmuxMadeWorktree(string(out))
			if wtPath == "" {
				wtPath = dir
			}
			if wtBranch == "" {
				wtBranch = how.worktreeBranch
			}
			out2["worktree_path"] = wtPath
			out2["worktree_branch"] = wtBranch
		}
		if how.inSession {
			s.tmuxWatch.nudge(sess.ID)
		}
		writeJSON(w, http.StatusOK, out2)
		return
	}
	var (
		spawnEnv   map[string]string
		parentTerm string
		parentSess string
		hasParent  bool
	)
	if how.parentPane != "" {
		if p, ok := s.herdrSocks.paneOf(sess.ID, how.parentPane); ok {
			hasParent = true
			parentTerm = sanitizeTermID(p.TerminalID)
			parentSess = s.paneClaudeSession(sess, p).Current
			if parentSess == "" {
				parentSess = agentSession(p)
			}
			spawnEnv = map[string]string{"CORRAL_PARENT_PANE": how.parentPane}
			if parentTerm != "" {
				spawnEnv["CORRAL_PARENT_TERM"] = parentTerm
			}
			if parentSess != "" {
				spawnEnv["CORRAL_PARENT_SESSION"] = parentSess
			}
		}
	}
	spawnEnv = applyResumeConfigEnv(spawnEnv, claudeCfgDir, codexHome)
	if kind == "devin" && how.permHookBin != "" && how.permHookSocket != "" {
		if tok, terr := s.permHooks.mintDevinPreLaunchToken(sess.OwnerID, sess.HostID, socket); terr == nil {
			how.permHookLaunch = tok
			if spawnEnv == nil {
				spawnEnv = map[string]string{}
			}
			spawnEnv[devinhook.EnvLaunchToken] = tok
			spawnEnv[devinhook.EnvSocketPath] = how.permHookSocket
		}
	}
	if how.placement == "split" && !hasParent {
		keep = false
		writeError(w, http.StatusNotFound, "not_found", "parent pane was not found in this herdr session")
		return
	}
	if kind != "terminal" {
		if sp := s.resolveHerdrSpawnPath(ctx, sess); sp != "" {
			if spawnEnv == nil {
				spawnEnv = map[string]string{}
			}
			spawnEnv["PATH"] = sp
		}
	}
	c := herdrDialWait(w, ctx, sess, socket, 2*time.Second)
	if c == nil {
		keep = false
		return
	}
	var ws, pane, termID, wtPath, wtBranch string
	useHerdrWorktree := how.worktree && how.placement != "split" && (worktreeFlag[kind] == "" || how.worktreeBranch != "")
	createStage := "create_workspace"
	if how.placement == "split" {
		createStage = "split_pane"
	} else if useHerdrWorktree {
		createStage = "create_worktree"
	}
	s.newAgents.markPaneAttempted(run)
	createAt := time.Now()
	if how.placement == "split" {
		ws, pane, termID, err = c.SplitPaneWithEnv(ctx, how.parentPane, "right", dir, spawnEnv)
		if err == nil && rawLabel != "" && herdrPaneID.MatchString(pane) {
			_ = c.RenamePane(ctx, pane, rawLabel)
		}
	} else if useHerdrWorktree {
		ws, pane, termID, wtPath, wtBranch, err = c.CreateWorktreeWithEnv(ctx, dir, how.worktreeBranch, label, spawnEnv)
		if err == nil {
			how.herdrWorktree = true
		}
	} else {
		ws, pane, termID, err = c.CreateWorkspaceWithEnv(ctx, dir, label, spawnEnv)
	}
	c.Close()
	var apiErr *herdr.APIError
	switch {
	case errors.As(err, &apiErr):
		keep = false
		s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
		s.newAgents.markDefiniteFail(run)
		s.newAgents.setRunStage(run, createStage)
		s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "herdr", "kind", kind, "stage", createStage, "elapsed_ms", time.Since(createAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
		writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", apiErr.Message, map[string]any{"closed": true, "stage": createStage})
		return
	case err != nil || ws == "" || !herdrPaneID.MatchString(pane):
		// (Made or not, or made in part, it cannot be told: not closed on a
		// guess. No agent was started: no copy for one.)
		keep = false
		s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
		s.newAgents.setRunStage(run, createStage)
		s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "herdr", "kind", kind, "stage", createStage, "elapsed_ms", time.Since(createAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(err))
		writeErrorExtra(w, http.StatusBadGateway, "unknown", "herdr did not say what it made", map[string]any{"workspace": ws, "pane": "", "stage": createStage})
		return
	}
	// The agent: started by herdr's own start (which waits until herdr
	// finds it ready, not just started), told plainly whether it failed.
	startName := agentName(label, kind)
	if how.placement == "split" && rawLabel == "" {
		startName = agentName(kind, kind)
	}
	s.newAgents.setRunTarget(run, ws, pane, termID, startName, wtPath, wtBranch)
	if kind == "terminal" {
		if fc, ferr := herdr.Dial(ctx, sess.Client(), socket); ferr == nil {
			_ = fc.FocusWorkspace(ctx, ws)
			fc.Close()
		}
		s.herdrSocks.poke(sess.ID)
		writeJSON(w, http.StatusOK, map[string]any{"workspace": ws, "pane": pane, "terminal": true})
		return
	}
	if kind == "claude" && how.permHookBin != "" && how.permHookSocket != "" {
		if tok, terr := s.permHooks.mintLaunchToken(permLaunchTarget{
			OwnerID:        sess.OwnerID,
			HostID:         sess.HostID,
			HerdrSocket:    socket,
			HerdrWorkspace: ws,
			Pane:           pane,
		}); terr == nil {
			how.permHookLaunch = tok
		}
	} else if kind == "devin" && how.permHookLaunch != "" {
		s.permHooks.bindHerdrLaunch(how.permHookLaunch, socket, ws, pane)
		s.registerDevinLaunchBinding(ctx, sess, how, "herdr", socket, ws, pane, "", "", "", "", false)
	}
	startAgentAt := time.Now()
	failed, busy, why := s.startAgent(ctx, sess, socket, pane, startName, kind, how)
	switch {
	case busy:
		keep = false
		s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
		s.newAgents.markDefiniteFail(run)
		s.newAgents.setRunStage(run, "start_agent")
		s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "herdr", "kind", kind, "stage", "start_agent", "elapsed_ms", time.Since(startAgentAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(sshx.ErrBusy))
		if how.placement == "split" {
			_ = s.closePane(sess, socket, pane)
		} else if how.herdrWorktree {
			if s.removeWorktree(sess, socket, ws) != nil {
				_ = s.closeWorkspace(sess, socket, ws)
			}
		} else {
			_ = s.closeWorkspace(sess, socket, ws)
		}
		writeSSHChannelsBusy(w)
		return
	case failed:
		keep = false
		s.cleanupDevinLaunch(ctx, sess.OwnerID, sess.HostID, kind, how.permHookLaunch)
		s.newAgents.markDefiniteFail(run)
		s.newAgents.setRunStage(run, "start_agent")
		s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "herdr", "kind", kind, "stage", "start_agent", "elapsed_ms", time.Since(startAgentAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(ctx.Err()))
		var closed bool
		if how.placement == "split" {
			closed = s.closePane(sess, socket, pane) == nil
		} else if how.herdrWorktree {
			closed = s.removeWorktree(sess, socket, ws) == nil || s.closeWorkspace(sess, socket, ws) == nil
		} else {
			closed = s.closeWorkspace(sess, socket, ws) == nil
		}
		writeErrorExtra(w, http.StatusUnprocessableEntity, "start_failed", why, map[string]any{"closed": closed, "workspace": ws, "stage": "start_agent"})
		return
	case why != "":
		// Before returning "unknown", verify against herdr whether the exact
		// pane (and terminal_id) created for this launch is already running the
		// requested agent.
		if confirmedWS, confirmedTerm, ok := s.confirmHerdrPaneStarted(sess, socket, pane, termID, kind); ok {
			if confirmedWS != "" {
				ws = confirmedWS
			}
			if confirmedTerm != "" {
				termID = confirmedTerm
				s.newAgents.setRunTarget(run, ws, pane, termID, startName, wtPath, wtBranch)
				if kind == "terminal" {
					if fc, ferr := herdr.Dial(ctx, sess.Client(), socket); ferr == nil {
						_ = fc.FocusWorkspace(ctx, ws)
						fc.Close()
					}
					s.herdrSocks.poke(sess.ID)
					writeJSON(w, http.StatusOK, map[string]any{"workspace": ws, "pane": pane, "terminal": true})
					return
				}
			}
			s.herdrSocks.poke(sess.ID)
			goto startedOK
		}
		// (Started or not, it cannot be told: left as it is, for the person to see.)
		s.newAgents.setRunStage(run, "start_agent")
		s.log.Warn("new agent launch failed", "session", sess.ID, "mux", "herdr", "kind", kind, "stage", "start_agent", "elapsed_ms", time.Since(startAgentAt).Milliseconds(), "err_class", classifyNewAgentLaunchErr(ctx.Err()))
		writeErrorExtra(w, http.StatusBadGateway, "unknown", why, map[string]any{"workspace": ws, "pane": pane, "stage": "start_agent"})
		return
	}
startedOK:
	if kind == "devin" && how.permHookLaunch != "" {
		// Immediately pin the launched Devin + devin acp process pair so that
		// if this process later exits without firing a hook, a manually
		// restarted `devin` in the same herdr pane cannot inherit the token (P1-05).
		s.registerDevinLaunchBinding(ctx, sess, how, "herdr", socket, ws, pane, "", "", "", "", true)
	}
	if hasParent && pane != how.parentPane {
		tokens := map[string]string{"corral_parent_pane": how.parentPane}
		if parentTerm != "" {
			tokens["corral_parent_term"] = parentTerm
		}
		if parentSess != "" {
			tokens["corral_parent_session"] = parentSess
		}
		if how.key != "" {
			tokens["corral_spawn_op"] = "spawn:" + how.key
		}
		// Best-effort metadata token so other Corral instances/restarts see it immediately.
		mctx, mcancel := context.WithTimeout(context.Background(), 5*time.Second)
		if mc, merr := herdr.Dial(mctx, sess.Client(), socket); merr == nil {
			_ = mc.ReportMetadata(mctx, pane, "corral-lineage", tokens, lineageMetadataTTLMs)
			mc.Close()
		}
		mcancel()
		if lt := s.herdrSocks.lineageOf(sess.ID); lt != nil {
			lt.RecordCorralSpawn(ctx, pane, termID, how.parentPane, parentTerm, parentSess, "spawn:"+how.key)
		}
	}
	out := map[string]any{"workspace": ws, "pane": pane}
	if wtPath != "" {
		out["worktree_path"] = wtPath
	}
	if wtBranch != "" {
		out["worktree_branch"] = wtBranch
	}
	if kind == "codex" && how.fork {
		hp, found := s.herdrRewindPaneOf(ctx, sess, socket, pane, how.resume)
		s.codexForkAfter(ctx, out, hp, found, how, label, dir)
		rwDone, _ := out["rewound"].(bool)
		clDone, _ := out["rewound_cleared"].(bool)
		nmDone, _ := out["named"].(bool)
		s.newAgents.setCodexAfterResult(run, rwDone, clDone, nmDone)
	}
	if kind == "devin" && how.resume == "" && how.prompt != "" {
		pRes := s.devinSendInitialPrompt(ctx, sess, "herdr", "", "", "", pane, socket, how.prompt, how.intentID)
		s.recordPromptDeliveryOutcome(run, out, pRes, how.prompt)
	}
	writeJSON(w, http.StatusOK, out)
}

// codexHomeFromLog extracts <home> from <home>/sessions/<year>/<month>/<day>/rollout-….
func codexHomeFromLog(src string) string {
	if s := path.Dir(path.Dir(path.Dir(path.Dir(src)))); path.Base(s) == "sessions" {
		return path.Dir(s)
	}
	return ""
}

// applyResumeConfigEnv injects CLAUDE_CONFIG_DIR / CODEX_HOME into herdr spawnEnv.
func applyResumeConfigEnv(env map[string]string, claudeCfgDir, codexHome string) map[string]string {
	if claudeCfgDir == "" && codexHome == "" {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	if claudeCfgDir != "" {
		env["CLAUDE_CONFIG_DIR"] = claudeCfgDir
	}
	if codexHome != "" {
		env["CODEX_HOME"] = codexHome
	}
	return env
}

// agentStartCmd: herdr's own `agent start` of the agent, every value quoted.
// Claude Code gets the question hook inline (--settings): its questions
// written to its log as it asks them, so the card has them whole, nothing of
// the person's own settings changed (internal/askhook). In a worktree:
// the kind's own flag for it (worktreeFlag).
func agentStartCmd(socket, pane, name, kind string, how agentStart) string {
	q := sshx.QuoteShell
	// Run PATH resolution inside an explicit /bin/sh -c wrapper so zsh
	// unmatched-glob errors and fish syntax differences never break launch,
	// while keeping the herdr argv intact for quoting and shell safety.
	wrap := agentExtraPathSh + "\nexport PATH\nexec \"$@\""
	cmd := `/bin/sh -c ` + q(wrap) + ` corral env HERDR_SOCKET_PATH=` + q(socket) +
		` herdr agent start ` + q(name) + ` --kind ` + q(kind) + ` --pane ` + q(pane) + ` --timeout ` + strconv.FormatInt(newAgentWait.Milliseconds(), 10)
	args := agentArgs(kind, how)
	if len(args) > 0 {
		cmd += ` --`
		for _, a := range args {
			cmd += " " + q(a)
		}
	}
	return cmd + ` 2>&1`
}

// permissionHookTimeoutSec is the Claude Code hook timeout in seconds passed
// inline with the PermissionRequest hook (660 s > corrald's 10-minute hold).
const permissionHookTimeoutSec = 660

// permissionHookCommand builds the shell-quoted corrald hook invocation passed
// as the inline PermissionRequest hook command when starting Claude Code.
func permissionHookCommand(binPath, socketPath, launchToken string) string {
	return permissionHookCommandWithSubagentHold(binPath, socketPath, launchToken, false, 0)
}

// permissionHookCommandWithSubagentHold builds the inline PermissionRequest
// hook command, appending --subagent-hold <seconds> ONLY when the host's
// corrald advertises permission_hook_subagent.
func permissionHookCommandWithSubagentHold(binPath, socketPath, launchToken string, includeSubagentHold bool, subagentHoldSec int) string {
	binPath = strings.TrimSpace(binPath)
	socketPath = strings.TrimSpace(socketPath)
	launchToken = strings.TrimSpace(launchToken)
	if binPath == "" || socketPath == "" || !corraldproto.ValidPermissionLaunchToken(launchToken) {
		return ""
	}
	cmd := sshx.QuoteShell(binPath) + " hook permission-request --socket " + sshx.QuoteShell(socketPath) + " --launch " + sshx.QuoteShell(launchToken)
	if includeSubagentHold {
		if subagentHoldSec < 0 {
			subagentHoldSec = 0
		} else if subagentHoldSec > corraldproto.MaxPermissionSubagentHoldSec {
			subagentHoldSec = corraldproto.MaxPermissionSubagentHoldSec
		}
		cmd += " --subagent-hold " + strconv.Itoa(subagentHoldSec)
	}
	return cmd
}

// agentArgs: what an agent of kind is started with, after its program's
// name: Claude Code gets inline --settings merging the question hook (only
// when its version is below askhook.NoHookMinVersion or unknown) and the
// PermissionRequest hook (only when the host's corrald advertises
// permission_hook); a session taken up or copied; a worktree of its own
// (worktreeFlag).
func agentArgs(kind string, how agentStart) []string {
	var args []string
	if kind == "claude" {
		includeAsk := askhook.NeedsHook(how.claudeVersion)
		permCmd := permissionHookCommandWithSubagentHold(how.permHookBin, how.permHookSocket, how.permHookLaunch, how.permHookSubagent, how.permHookSubagentHold)
		if settings := askhook.InlineSettings(includeAsk, permCmd, permissionHookTimeoutSec); settings != "" {
			args = append(args, "--settings", settings)
		}
	}
	switch {
	case how.resume != "" && how.fork && kind == "codex":
		args = append(args, "fork", how.resume)
	case how.resume != "" && kind == "codex":
		args = append(args, "resume", how.resume) // (taken up: codex resume <id>)
	case how.resume != "" && kind == "agy":
		args = append(args, "--conversation", how.resume) // (taken up: agy --conversation <id>)
	case how.resume != "" && kind == "opencode":
		args = append(args, "--session", how.resume) // (taken up: opencode --session <id>)
	case how.resume != "" && kind == "devin":
		args = append(args, "-r", how.resume) // (taken up: devin -r <id>)
	case how.resume != "" && how.fork:
		args = append(args, "--resume", how.resume, "--fork-session")
	case how.resume != "":
		args = append(args, "--resume", how.resume)
	}
	if how.model != "" && (how.resume == "" || how.allowResumeConfig) && agentModelOK(kind, how.model) {
		if flag := modelFlag[kind]; flag != "" {
			args = append(args, flag, how.model)
		}
	}
	if how.effort != "" && (how.resume == "" || how.allowResumeConfig) && agentEffortOK(kind, how.effort) {
		switch kind {
		case "claude", "agy":
			args = append(args, "--effort", how.effort)
		case "codex":
			args = append(args, "-c", `model_reasoning_effort="`+how.effort+`"`)
		}
	}
	if kind == "agy" && (how.resume == "" || how.allowResumeConfig) {
		if how.mode != "" && agentModeOK(kind, how.mode) {
			args = append(args, "--mode", how.mode)
		}
		if how.sandbox {
			args = append(args, "--sandbox")
		}
	}
	if how.worktree && !how.herdrWorktree && worktreeFlag[kind] != "" {
		args = append(args, worktreeFlag[kind])
	}
	if len(how.extraFlags) > 0 {
		args = append(args, how.extraFlags...)
	}
	return args
}

const (
	devinInitialPromptWait = 15 * time.Second
	devinInitialPromptStep = 300 * time.Millisecond
)

// devinPaneProcCmd locates the foreground interactive Devin process inside the
// given tmux or herdr pane and prints "<pid> <start> <sid>" (using
// convoNoSession when no session lock is held yet). Fixed read-only script.
func devinPaneProcCmd(mode, pane, socket string, id tmuxTargetID) string {
	id = sanitizeTmuxTarget(id)
	script := `PATH="$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
mode=$1 pane=$2 sock=$3 sidwant=$4 pidwant=$5 tsock=$6
nl='
'
` + devinFdsSh + `
tty=
if [ "$mode" = tmux ]; then
` + tmuxCheckPaneSh + `check_tmux_pane || exit 22
  tty=$(tcmd display-message -p -t "$pane" '#{pane_tty}' 2>/dev/null)
  [ -n "$tty" ] || exit 3
fi
env_of() {
  tr '\0\n' '\n\001' <"$1/environ" 2>/dev/null | sed -n "s/^$2=//p" | head -n 1
}
found=
for d in /proc/[0-9]*; do
  [ -O "$d" ] && [ "$(head -c 16 "$d/comm" 2>/dev/null)" = devin ] || continue
  pid=${d#/proc/}
  [ -n "$(dv_inter "$pid")" ] || continue
  s=$(tr '\n' ' ' <"$d/stat" 2>/dev/null) || continue
  r=${s##*) }
  g=$(printf '%s' "$r" | cut -d' ' -f3)
  f=$(printf '%s' "$r" | cut -d' ' -f6)
  st=$(printf '%s' "$r" | cut -d' ' -f20)
  [ -n "$g" ] && [ "$g" = "$f" ] && [ -n "$st" ] || continue
  if [ "$mode" = tmux ]; then
    [ "$(readlink "$d/fd/0" 2>/dev/null)" = "$tty" ] || continue
  else
    [ "$(env_of "$d" HERDR_PANE_ID)" = "$pane" ] || continue
    _hs=$(env_of "$d" HERDR_SOCKET_PATH)
    if [ -n "$sock" ] && [ -n "$_hs" ] && [ "$_hs" != "$sock" ]; then continue; fi
  fi
  [ -z "$found" ] || exit 3
  found="$pid $st"
done
[ -n "$found" ] || exit 3
pid=${found%% *}
st=${found#* }
_dvs= _dvn=0
for _kd in /proc/[0-9]*; do
  [ "$_kd" = "/proc/$pid" ] && continue
  [ -O "$_kd" ] && [ "$(head -c 16 "$_kd/comm" 2>/dev/null)" = devin ] || continue
  _ks=$(tr '\n' ' ' <"$_kd/stat" 2>/dev/null) || continue
  _kr=${_ks##*) }
  [ "$(printf '%s' "$_kr" | cut -d' ' -f2)" = "$pid" ] || continue
  dv_fds "$_kd"
  [ -n "$dvsid" ] || continue
  if [ "$_dvs" != "$dvsid" ]; then _dvs=$dvsid _dvn=$((_dvn + 1)); fi
done
if [ "$_dvn" -gt 1 ]; then exit 3; fi
if [ "$_dvn" = 1 ]; then sid=$_dvs; else sid=` + convoNoSession + `; fi
printf '%s %s %s\n' "$pid" "$st" "$sid"`
	return "sh -c " + sshx.QuoteShell(script) + " corral " + sshx.QuoteShell(mode) + " " + sshx.QuoteShell(pane) + " " + sshx.QuoteShell(socket) + " " + sshx.QuoteShell(id.SessionID) + " " + sshx.QuoteShell(id.ServerPID) + " " + sshx.QuoteShell(id.SocketPath)
}

func parseDevinPaneProc(out []byte) (pid, start int64, sid string, ok bool) {
	f := strings.Fields(string(out))
	if len(f) != 3 {
		return 0, 0, "", false
	}
	p, err1 := strconv.ParseInt(f[0], 10, 64)
	st, err2 := strconv.ParseInt(f[1], 10, 64)
	if err1 != nil || err2 != nil || p <= 0 || st <= 0 {
		return 0, 0, "", false
	}
	if f[2] != convoNoSession && !devinSessionID.MatchString(f[2]) {
		return 0, 0, "", false
	}
	return p, st, f[2], true
}

type promptDeliveryResult int

const (
	promptNotRun promptDeliveryResult = iota
	promptSucceeded
	promptUnknown
)

type devinInitialPromptIO struct {
	findProc     func(ctx context.Context) (pid, start int64, sid string, ok bool)
	screen       func(ctx context.Context) (string, error)
	onBeforeSend func() error
	send         func(ctx context.Context, pid, start int64, sid, boxDigest, prompt string) error
}

func (s *Server) recordPromptDeliveryOutcome(run *newAgentRun, out map[string]any, res promptDeliveryResult, prompt string) {
	if run != nil {
		s.newAgents.mu.Lock()
		run.promptRecorded = true
		run.promptResult = res
		s.newAgents.mu.Unlock()
	}
	switch res {
	case promptSucceeded:
		out["prompt_sent"] = true
	case promptUnknown:
		out["prompt_sent"] = false
		out["prompt_unknown"] = true
	default:
		out["prompt_sent"] = false
		out["prompt"] = prompt
	}
}

// deliverDevinInitialPrompt waits for a newly started Devin pane to reach an
// idle input box and delivers prompt via the gated pane-paste path (never on
// CLI argv). Distinguishes 3 exact states:
//   - promptNotRun: pre-send validation/refusal/timeout before bytes were sent
//   - promptSucceeded: confirmed delivery
//   - promptUnknown: transport error / mid-send timeout after send started (lock_resend=true)
func deliverDevinInitialPrompt(ctx context.Context, prompt string, io devinInitialPromptIO, wait, step time.Duration) promptDeliveryResult {
	if prompt == "" {
		return promptSucceeded
	}
	deadline := time.Now().Add(wait)
	for {
		if ctx.Err() != nil {
			return promptNotRun
		}
		pid, start, sid, ok := io.findProc(ctx)
		if ok {
			if raw, err := io.screen(ctx); err == nil && devinIdleInput(raw) == nil {
				plain := panelSGR.ReplaceAllString(raw, "")
				if boxDigest, boxed := convo.DevinBoxDigest([]byte(plain)); boxed {
					if io.onBeforeSend != nil {
						if berr := io.onBeforeSend(); berr != nil {
							return promptNotRun
						}
					}
					serr := io.send(ctx, pid, start, sid, boxDigest, prompt)
					if serr == nil {
						return promptSucceeded
					}
					if !devinPreSendRefused(serr) {
						return promptUnknown
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return promptNotRun
		}
		if !sleepWithCtx(ctx, step) {
			return promptNotRun
		}
	}
}

// devinSendInitialPrompt delivers the optional initial prompt to a newly
// started Devin pane via gated bracketed paste over stdin (never via CLI args).
func (s *Server) devinSendInitialPrompt(ctx context.Context, sess *term.Session, mode, tmuxName, tmuxSID, tmuxSock, pane, socket, prompt, intentID string) promptDeliveryResult {
	tgt := sanitizeTmuxTarget(tmuxTargetID{SessionID: tmuxSID, SocketPath: tmuxSock})
	io := devinInitialPromptIO{
		findProc: func(pctx context.Context) (int64, int64, string, bool) {
			res, err := sshx.Exec(pctx, sess.Client(), devinPaneProcCmd(mode, pane, socket, tgt), 256, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			if err != nil {
				return 0, 0, "", false
			}
			return parseDevinPaneProc(res.Out)
		},
		screen: func(pctx context.Context) (string, error) {
			res, err := sshx.Exec(pctx, sess.Client(), devinColorScreenCommandWithTmux(mode, pane, socket, tgt), 512<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
			if err != nil {
				return "", err
			}
			return string(res.Out), nil
		},
		onBeforeSend: func() error {
			if intentID == "" || s.store == nil || !launchIntentIDRE.MatchString(intentID) {
				return nil
			}
			muxOK := store.LaunchStepSucceeded
			cliOK := store.LaunchStepSucceeded
			inFlight := store.LaunchStepInFlight
			patch := store.LaunchIntentPatch{
				MuxStep:    &muxOK,
				CliStep:    &cliOK,
				PromptStep: &inFlight,
			}
			if pane != "" {
				p := pane
				patch.PaneID = &p
			}
			if tmuxName != "" {
				m := tmuxName
				patch.MuxSession = &m
			}
			_, err := s.store.UpdateLaunchIntent(ctx, sess.OwnerID, intentID, patch)
			return err
		},
		send: func(pctx context.Context, pid, start int64, sid, boxDigest, text string) error {
			_, err := s.runGated(pctx, sess, gatedReq{
				Gate:          "dfree:" + boxDigest,
				Mode:          mode,
				Session:       tmuxName,
				TmuxSessionID: tgt.SessionID,
				TmuxSocket:    tgt.SocketPath,
				Pane:          pane,
				Socket:        socket,
				PID:           pid,
				Start:         start,
				SID:           sid,
				Text:          text,
				AwaitSlot:     2 * time.Second,
				What:          "send",
			})
			return err
		},
	}
	return deliverDevinInitialPrompt(ctx, prompt, io, devinInitialPromptWait, devinInitialPromptStep)
}

// agentTmuxCmd: a tmux session of its own (name) on the host, in dir,
// running the agent of kind through the account's login shell (its
// profile read: where its programs are, its CODEX_HOME; home, where given:
// the CODEX_HOME the conversation taken up is in), every value quoted.
// Its pane kept a moment if the agent exits at once: then what it said is
// printed after "exited" and the session closed, exit 3 (a tmux session
// made is no agent started — review b2-4). "started" otherwise.
func agentTmuxCmd(name, dir, kind, home string, how agentStart) string {
	return agentTmuxCmdWithSocket(name, dir, kind, home, how, "")
}

func agentTmuxCmdWithSocket(name, dir, kind, home string, how agentStart, sock string) string {
	q := sshx.QuoteShell
	sock = sanitizeTmuxSocketArg(sock)
	if kind == "terminal" {
		createSnippet := `made=$(tcmd new-session -d -P -F '#{session_id} #{pane_id} #{pane_pid}' -s ` + q(name) + ` -c ` + q(dir) + ` 2>&1) || { printf '%s\n' "$made"; exit 1; }
sid=${made%% *}
pane_info=${made#* }`
		if how.inSession && how.targetTmuxSession != "" {
			createSnippet = `made=$(tcmd new-window -P -F '#{window_id} #{session_id} #{pane_id} #{pane_pid}' -t ` + q(how.targetTmuxSession) + ` -c ` + q(dir) + ` 2>&1) || { printf '%s\n' "$made"; exit 1; }
wid=${made%% *}
rest=${made#* }
sid=${rest%% *}
pane_info=${rest#* }`
		}
		outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + "\n" +
			createSnippet + `
case $sid in '$'[0-9]*) echo "session $sid";; esac
case $pane_info in %*' '*) echo "pane $pane_info";; esac
echo started`
		return "/bin/sh -c " + q(outer)
	}
	cmdBin := kind
	if kind == "devin" && how.devinLiveBin != "" {
		cmdBin = how.devinLiveBin
	}
	run := "exec " + q(cmdBin)
	if kind == "devin" && how.permHookLaunch != "" && how.permHookSocket != "" {
		run = devinhook.EnvLaunchToken + "=" + q(how.permHookLaunch) + " " + devinhook.EnvSocketPath + "=" + q(how.permHookSocket) + " " + run
	}
	if home != "" {
		if kind == "claude" {
			run = "CLAUDE_CONFIG_DIR=" + q(home) + " " + run
		} else {
			run = "CODEX_HOME=" + q(home) + " " + run
		}
	}
	for _, a := range agentArgs(kind, how) {
		run += " " + q(a)
	}
	// Run the user's login shell first (so /etc/profile and user rc files load
	// CODEX_HOME, API keys, and login PATH), then hand off to POSIX /bin/sh to
	// append common + nvm/fnm paths afterward (so /etc/profile cannot clear
	// them and zsh/fish glob/syntax rules never apply). The agent itself is
	// always launched with `exec`, keeping pane_current_command, pane_current_path,
	// process tree, and environment probing identical to a direct launch.
	//
	// Known limitation: outer single-quote escaping when the remote SSH account's
	// login shell is fish has not been verified on a real fish binary.
	sock = sanitizeTmuxSocketArg(sock)
	postProfile := agentSupplementPathBody + "\nexport PATH\nunset _corral_run\n" + run
	inner := `/bin/sh -c 'export _corral_run="$1"; exec "${SHELL:-/bin/sh}" -lc "$2"' corral ` + q(postProfile) + ` 'exec /bin/sh -c "$_corral_run"'`

	exitTok := ""
	if !how.noExitRecord && how.exitTok != "" && exitedTokenRE.MatchString(how.exitTok) {
		exitTok = how.exitTok
	}

	useGitWorktree := how.worktree && !how.herdrWorktree && tmuxGitWorktreeKinds[kind]
	wtSetup := ""
	wtCleanup := ""
	wtPrint := ""
	tmuxDirArg := q(dir)
	if useGitWorktree {
		wtBranchInit := `wt_branch="corral-` + kind + `-$(date +%Y%m%d%H%M%S)-$$"`
		if how.worktreeBranch != "" && worktreeBranchOK(how.worktreeBranch) {
			wtBranchInit = `wt_branch=` + q(how.worktreeBranch)
		}
		wtSetup = `wt_repo=$(git -C ` + q(dir) + ` rev-parse --show-toplevel 2>/dev/null) || { printf '%s\n' "not a git repository"; exit 1; }
` + wtBranchInit + `
wt_base="${XDG_CACHE_HOME:-$HOME/.cache}/corral/worktrees"
( umask 077; mkdir -p "$wt_base" ) 2>/dev/null || { printf '%s\n' "could not create worktree cache directory"; exit 1; }
wt_rslug=$(basename "$wt_repo" | tr -c 'A-Za-z0-9._-' '_')
wt_bslug=$(printf '%s' "$wt_branch" | tr -c 'A-Za-z0-9._-' '_')
wt_dir="$wt_base/${wt_rslug}-${wt_bslug}-$$"
wt_created_branch=0
if git -C "$wt_repo" show-ref --verify --quiet "refs/heads/$wt_branch" 2>/dev/null; then
  wt_out=$(git -C "$wt_repo" worktree add "$wt_dir" "$wt_branch" 2>&1) || { printf '%s\n' "$wt_out"; exit 1; }
else
  wt_out=$(git -C "$wt_repo" worktree add -b "$wt_branch" "$wt_dir" 2>&1) || { printf '%s\n' "$wt_out"; exit 1; }
  wt_created_branch=1
fi
`
		wtCleanup = `git -C "$wt_repo" worktree remove --force "$wt_dir" >/dev/null 2>&1 || true; if [ "${wt_created_branch:-0}" = 1 ]; then git -C "$wt_repo" branch -D "$wt_branch" >/dev/null 2>&1 || true; fi; `
		wtPrint = "printf 'worktree_path %s\\n' \"$wt_dir\"\nprintf 'worktree_branch %s\\n' \"$wt_branch\"\n"
		tmuxDirArg = `"$wt_dir"`
	}

	// When CORRAL_EXITED_AGENTS is off (noExitRecord=true or no exitTok requested),
	// emit the exact baseline launch script (byte-for-byte identical to origin/main).
	if exitTok == "" {
		createSnippet := `made=$(tcmd new-session -d -P -F '#{session_id} #{pane_id} #{pane_pid}' -s ` + q(name) + ` -c ` + tmuxDirArg + ` ` + q(inner) + ` \; set-option -q remain-on-exit on 2>&1) || { ` + wtCleanup + `printf '%s\n' "$made"; exit 1; }
sid=${made%% *}
pane_info=${made#* }
t="${sid}:"
sh=$(basename "${SHELL:-/bin/sh}")
dead() {
  [ "$(tcmd list-panes -t "$t" -F '#{pane_dead}' 2>/dev/null | head -n 1)" != 0 ] || return 1
  echo exited
  tcmd capture-pane -p -t "$t" 2>/dev/null | grep -v '^$' | tail -n 8
  tcmd kill-session -t "$sid" 2>/dev/null || ! tcmd has-session -t "$sid" 2>/dev/null || exit 4
  ` + wtCleanup + `exit 3
}`
		if how.inSession && how.targetTmuxSession != "" {
			createSnippet = `made=$(tcmd new-window -P -F '#{window_id} #{session_id} #{pane_id} #{pane_pid}' -t ` + q(how.targetTmuxSession) + ` -c ` + tmuxDirArg + ` ` + q(inner) + ` \; set-option -q remain-on-exit on 2>&1) || { ` + wtCleanup + `printf '%s\n' "$made"; exit 1; }
wid=${made%% *}
rest=${made#* }
sid=${rest%% *}
pane_info=${rest#* }
t="$wid"
sh=$(basename "${SHELL:-/bin/sh}")
dead() {
  [ "$(tcmd list-panes -t "$t" -F '#{pane_dead}' 2>/dev/null | head -n 1)" != 0 ] || return 1
  echo exited
  tcmd capture-pane -p -t "$t" 2>/dev/null | grep -v '^$' | tail -n 8
  tcmd kill-window -t "$wid" 2>/dev/null || ! tcmd list-panes -t "$wid" >/dev/null 2>&1 || exit 4
  ` + wtCleanup + `exit 3
}`
		}
		outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + "\n" +
			wtSetup + createSnippet + `
# (Its login shell's profile read first, however long that takes (10 s
# at most): the agent in its place, then a moment for it to fail at once
# — review b2b-4.)
i=0
while [ $i -lt 20 ]; do
  sleep 0.5; dead
  [ "$(tcmd list-panes -t "$t" -F '#{pane_current_command}' 2>/dev/null | head -n 1)" = "$sh" ] || break
  i=$((i + 1))
done
sleep 1.5; dead
tcmd set-option -u -t "$t" remain-on-exit 2>/dev/null
# (The pane it was made with, as tmux said on making it: the one the agent
# runs in, whichever is active there later. Not split by the shell: zsh
# does not split words — review fork4b-4.)
` + wtPrint + `case $sid in '$'[0-9]*) echo "session $sid";; esac
case $pane_info in %*' '*) echo "pane $pane_info";; esac
echo started`
		return "/bin/sh -c " + q(outer)
	}

	// When CORRAL_EXITED_AGENTS is on, launch via the v9 POSIX /bin/sh wrapper
	// shell (pivot-v6..v9):
	//   - NO remain-on-exit, NO pane-died hook, NO @corral_* options, NO kill-pane.
	//   - Creation script records t0, creates one-time .ticket, spawns pane using
	//     tmux multi-arg exec, samples /proc/<pane_pid>/stat within 500ms budget,
	//     and atomically publishes .created.
	//   - Outer wrapper claims .ticket atomically, runs external-file preflight
	//     (writing .launchfail on failure without invoking inner sh), writes
	//     .child/.cpid, runs locked inner sh `echo $$ > "$1"; shift; exec "$@"`,
	//     scans foreground pgrp survivors, and atomically writes .exit.
	envPrefix := ""
	if home != "" {
		if kind == "claude" {
			envPrefix = "export CLAUDE_CONFIG_DIR=" + q(home)
		} else {
			envPrefix = "export CODEX_HOME=" + q(home)
		}
	}
	if kind == "devin" && how.permHookLaunch != "" && how.permHookSocket != "" {
		devinEnv := "export " + devinhook.EnvLaunchToken + "=" + q(how.permHookLaunch) + " " + devinhook.EnvSocketPath + "=" + q(how.permHookSocket)
		if envPrefix != "" {
			envPrefix += "\n" + devinEnv
		} else {
			envPrefix = devinEnv
		}
	}
	var setArgs strings.Builder
	setArgs.WriteString("set -- ")
	setArgs.WriteString(q(exitTok))
	setArgs.WriteString(` "$_corral_dir" `)
	setArgs.WriteString(q(cmdBin))
	for _, a := range agentArgs(kind, how) {
		setArgs.WriteByte(' ')
		setArgs.WriteString(q(a))
	}
	setArgs.WriteString("\nunset _corral_dir\n")
	wrapperWithArgs := setArgs.String() + buildExitedWrapperScript(envPrefix)

	var createCmd string
	if how.inSession && how.targetTmuxSession != "" {
		createCmd = wtSetup + `made=$(tcmd new-window -P -F '#{window_id} #{session_id} #{pane_id} #{pane_pid} #{pid} #{start_time}' -t ` + q(how.targetTmuxSession) + ` -c ` + tmuxDirArg + ` /bin/sh -c 'export _corral_run="$1" _corral_dir="$2"; exec "${SHELL:-/bin/sh}" -lc "$3"' corral ` + q(wrapperWithArgs) + ` "$cdir" 'exec /bin/sh -c "$_corral_run"' 2>&1) || { ` + wtCleanup + `printf '%s\n' "$made"; exit 1; }
set -- $made
wid=$1; sid=$2; pid_pane=$3; pane_pid=$4; srv_pid=$5; srv_start=$6`
	} else {
		createCmd = wtSetup + `made=$(tcmd new-session -d -P -F '#{session_id} #{pane_id} #{pane_pid} #{pid} #{start_time}' -s ` + q(name) + ` -c ` + tmuxDirArg + ` /bin/sh -c 'export _corral_run="$1" _corral_dir="$2"; exec "${SHELL:-/bin/sh}" -lc "$3"' corral ` + q(wrapperWithArgs) + ` "$cdir" 'exec /bin/sh -c "$_corral_run"' 2>&1) || { ` + wtCleanup + `printf '%s\n' "$made"; exit 1; }
set -- $made
sid=$1; pid_pane=$2; pane_pid=$3; srv_pid=$4; srv_start=$5`
	}

	outer := agentExtraPathSh + "\nexport PATH\nunset TMUX TMUX_PANE\ntsock=" + q(sock) + "\n" + tmuxCmdHelperSh + "\n" +
		wrapperDirVerifySh + "\n" + wrapperReadStartSh + "\n" + wrapperAtomicWriteSh + `
corral_now_ms() {
  if [ -r /proc/uptime ]; then
    _u=$(awk '{printf "%d", $1 * 1000}' /proc/uptime 2>/dev/null || true)
    case "$_u" in ''|*[!0-9]*) ;; *) printf '%s' "$_u"; return ;; esac
  fi
  _d=$(date +%s%3N 2>/dev/null || true)
  case "$_d" in ''|*[!0-9]*) printf '0' ;; *) printf '%s' "$_d" ;; esac
}
tok=` + q(exitTok) + `
cdir="${XDG_CACHE_HOME:-$HOME/.cache}/corral/exits"
if [ -e "$cdir" ] || [ -L "$cdir" ]; then
  if ! corral_dir_safe "$cdir"; then
    cdir="-"
  fi
else
  ( umask 077; mkdir -p "$cdir" ) 2>/dev/null || true
  if ! corral_dir_safe "$cdir"; then
    cdir="-"
  fi
fi
t0=$(corral_proc_start "$$" 2>/dev/null || echo 0)
if [ "$cdir" != "-" ]; then
  ( umask 077; set -C; : > "$cdir/$tok.ticket" ) 2>/dev/null || cdir="-"
fi
` + createCmd + `
s=""
t0_ms=$(corral_now_ms)
if _raw_s=$(corral_proc_start "$pane_pid" 2>/dev/null); then
  t1_ms=$(corral_now_ms)
  if [ "$t0_ms" -gt 0 ] && [ "$t1_ms" -ge "$t0_ms" ] && [ "$t0" -gt 0 ]; then
    _dt=$((t1_ms - t0_ms))
    if [ "$_dt" -le ` + strconv.Itoa(wrapperSamplingBudgetMs) + ` ] && [ "$_raw_s" -ge "$t0" ]; then
      s=$_raw_s
    fi
  fi
fi
bootid=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null | tr -d ' \t\r\n' || true)
[ -n "$bootid" ] || bootid="-"
ts=$(date +%s 2>/dev/null || echo 0)
created_line=$(printf 'v9\tcreated\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$tok" "$pid_pane" "$pane_pid" "${s:--}" "$bootid" "${srv_pid:--}" "${srv_start:--}" "$t0" "$ts" "$cdir")
if [ "$cdir" != "-" ]; then
  corral_atomic_pub "$cdir" "$tok.created" "$created_line" || true
fi
_outcome="unconfirmed"
_lf=""
_ex=""
_cp_ok=0
i=0
while [ $i -lt 35 ]; do
  if [ "$cdir" != "-" ] && [ -f "$cdir/$tok.launchfail" ]; then
    _lf=$(head -n 1 "$cdir/$tok.launchfail" 2>/dev/null || true)
    _outcome="launchfail"
    break
  fi
  if [ "$cdir" != "-" ] && [ -f "$cdir/$tok.exit" ]; then
    _ex=$(head -n 1 "$cdir/$tok.exit" 2>/dev/null || true)
    _outcome="exited_fast"
    break
  fi
  _lp_rc=0
  _lp=$(tcmd list-panes -a -F '#{pane_id} #{pane_pid} #{pane_dead}' 2>/dev/null) || _lp_rc=$?
  _lp_alive=0
  if [ "$_lp_rc" -eq 0 ]; then
    _pinfo=$(printf '%s\n' "$_lp" | awk -v p="$pid_pane" '$1 == p {print $2, $3; exit}')
    if [ -z "$_pinfo" ]; then
      if [ "$cdir" != "-" ] && [ -f "$cdir/$tok.launchfail" ]; then
        _lf=$(head -n 1 "$cdir/$tok.launchfail" 2>/dev/null || true)
        _outcome="launchfail"
      elif [ "$cdir" != "-" ] && [ -f "$cdir/$tok.exit" ]; then
        _ex=$(head -n 1 "$cdir/$tok.exit" 2>/dev/null || true)
        _outcome="exited_fast"
      else
        # P1-新1 / P1-7: Pane vanished without .exit or .launchfail (e.g. wrapper
        # SIGKILLed while child may still be alive) -> report unconfirmed so
        # watcher probes child liveness instead of recording a premature exit.
        _outcome="unconfirmed"
      fi
      break
    fi
    _cur_pid=${_pinfo%% *}
    _cur_dead=${_pinfo#* }
    if [ "$_cur_pid" != "$pane_pid" ]; then
      _outcome="unconfirmed"
      break
    fi
    if [ "$_cur_dead" = "1" ]; then
      if [ "$cdir" != "-" ] && [ -f "$cdir/$tok.launchfail" ]; then
        _lf=$(head -n 1 "$cdir/$tok.launchfail" 2>/dev/null || true)
        _outcome="launchfail"
      elif [ "$cdir" != "-" ] && [ -f "$cdir/$tok.exit" ]; then
        _ex=$(head -n 1 "$cdir/$tok.exit" 2>/dev/null || true)
        _outcome="exited_fast"
      else
        _outcome="unconfirmed"
      fi
      break
    fi
    _lp_alive=1
  fi
  _cp_live=0
  if [ "$_lp_alive" -eq 1 ] && [ "$cdir" != "-" ] && [ -s "$cdir/$tok.cpid" ] && [ ! -f "$cdir/$tok.exit" ] && [ ! -f "$cdir/$tok.launchfail" ]; then
    IFS='	 ' read -r _cp _cs < "$cdir/$tok.cpid" 2>/dev/null || _cp=""
    case "$_cp" in
      ''|*[!0-9]*) ;;
      *)
        if [ -r "/proc/$_cp/stat" ]; then
          _cst=$(tr '\n' ' ' < "/proc/$_cp/stat" 2>/dev/null || true)
          case "$_cst" in
            *') '[ZX]*|*') '|'') ;;
            *') '*) _cp_live=1 ;;
          esac
        elif kill -0 "$_cp" 2>/dev/null; then
          _cp_live=1
        fi
        ;;
    esac
  fi
  if [ "$_cp_live" -eq 1 ]; then
    _cp_ok=$((_cp_ok + 1))
    if [ "$_cp_ok" -ge 3 ]; then
      _outcome="started"
      break
    fi
  else
    _cp_ok=0
  fi
  sleep 0.1
  i=$((i + 1))
done
claimed_line=""
if [ "$cdir" != "-" ] && [ -n "$s" ] && [ -f "$cdir/$tok.claimed.$pane_pid.$s" ]; then
  claimed_line=$(printf 'v9\tclaimed\t%s\t%s\t%s' "$tok" "$pane_pid" "$s")
fi
printf '%s\n' "---CORRAL-PROTO-BEGIN-$tok---"
printf 'outcome %s\n' "$_outcome"
printf 'created %s\n' "$created_line"
[ -n "$claimed_line" ] && printf 'claimed %s\n' "$claimed_line"
[ -n "$_lf" ] && printf 'launchfail %s\n' "$_lf"
[ -n "$_ex" ] && printf 'exit %s\n' "$_ex"
case $sid in '$'[0-9]*) echo "session $sid";; esac
case "$pid_pane $pane_pid" in %*' '*) echo "pane $pid_pane $pane_pid";; esac
` + wtPrint + `printf '%s\n' "---CORRAL-PROTO-END-$tok---"
printf '%s\n' "$_outcome"
if [ "$_outcome" = "launchfail" ]; then
  ` + wtCleanup + `exit 3
fi
exit 0`
	return "/bin/sh -c " + q(outer)
}

func tmuxMadeWorktree(out string) (wtPath, wtBranch string) {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "worktree_path "); ok {
			wtPath = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "worktree_branch "); ok {
			wtBranch = strings.TrimSpace(v)
		}
	}
	return wtPath, wtBranch
}

type tmuxExitTokenInfo struct {
	tok       string
	srvPID    string
	srvStart  string
	panePID   int64
	paneStart int64
}

type tmuxWrapperProtoResult struct {
	Token      string
	Outcome    string // "started" | "exited_fast" | "launchfail" | "unconfirmed"
	Created    *wrapperCreatedRecord
	Claimed    *wrapperClaimedRecord
	LaunchFail *wrapperLaunchFailRecord
	Exit       *wrapperExitRecord
	SessionID  string
	PaneID     string
	PanePID    int64
}

// parseTmuxWrapperProto parses ONLY lines inside the strict sentinel block
// `---CORRAL-PROTO-BEGIN-<tok>---` .. `---CORRAL-PROTO-END-<tok>---`, ignoring
// any surrounding profile/terminal output and requiring an exact unique outcome,
// valid matching created receipt, and end sentinel (P1-2).
func parseTmuxWrapperProto(out, expectedTok string) (tmuxWrapperProtoResult, bool) {
	lines := strings.Split(out, "\n")
	var tok string
	inBlock := false
	foundEnd := false
	outcomeCount := 0
	createdCount := 0
	var res tmuxWrapperProtoResult
	for _, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if !inBlock {
			if rest, ok := strings.CutPrefix(line, "---CORRAL-PROTO-BEGIN-"); ok {
				if cand, ok2 := strings.CutSuffix(rest, "---"); ok2 && exitedTokenRE.MatchString(cand) {
					if expectedTok != "" && cand != expectedTok {
						continue
					}
					tok = cand
					res.Token = cand
					inBlock = true
				}
			}
			continue
		}
		if line == "---CORRAL-PROTO-END-"+tok+"---" {
			foundEnd = true
			break
		}
		switch {
		case strings.HasPrefix(line, "outcome "):
			outcomeCount++
			if outcomeCount > 1 {
				return tmuxWrapperProtoResult{}, false
			}
			oc := strings.TrimSpace(strings.TrimPrefix(line, "outcome "))
			switch oc {
			case "started", "exited_fast", "launchfail", "unconfirmed":
				res.Outcome = oc
			default:
				return tmuxWrapperProtoResult{}, false
			}
		case strings.HasPrefix(line, "created v9\tcreated\t"):
			createdCount++
			if createdCount > 1 {
				return tmuxWrapperProtoResult{}, false
			}
			if rec, ok := parseWrapperCreatedLine(line); ok && rec.Token == tok {
				cp := rec
				res.Created = &cp
			} else {
				return tmuxWrapperProtoResult{}, false
			}
		case strings.HasPrefix(line, "claimed v9\tclaimed\t"):
			if rec, ok := parseWrapperClaimedLine(line); ok && rec.Token == tok {
				cp := rec
				res.Claimed = &cp
			}
		case strings.HasPrefix(line, "launchfail v9\tlaunchfail\t"):
			if rec, ok := parseWrapperLaunchFailLine(line); ok && rec.Token == tok {
				cp := rec
				res.LaunchFail = &cp
			}
		case strings.HasPrefix(line, "exit v9\texit\t"):
			if rec, ok := parseWrapperExitLine(strings.TrimPrefix(line, "exit ")); ok && rec.Token == tok {
				cp := rec
				res.Exit = &cp
			}
		case strings.HasPrefix(line, "session "):
			if sid := strings.TrimSpace(strings.TrimPrefix(line, "session ")); tmuxSessionIDRE.MatchString(sid) {
				res.SessionID = sid
			}
		case strings.HasPrefix(line, "pane "):
			f := strings.Fields(strings.TrimPrefix(line, "pane "))
			if len(f) >= 2 && tmuxPane.MatchString(f[0]) {
				if pid, err := strconv.ParseInt(f[1], 10, 64); err == nil && pid > 0 {
					res.PaneID = f[0]
					res.PanePID = pid
				}
			}
		}
	}
	if !inBlock || !foundEnd || outcomeCount != 1 || res.Outcome == "" || createdCount != 1 || res.Created == nil || res.Created.Token != tok {
		return tmuxWrapperProtoResult{}, false
	}
	return res, true
}

// tmuxMadeWrapperCreated extracts the v9 creation receipt from the strict
// sentinel block printed by agentTmuxCmdWithSocket.
func tmuxMadeWrapperCreated(out string) (wrapperCreatedRecord, bool) {
	if proto, ok := parseTmuxWrapperProto(out, ""); ok && proto.Created != nil {
		return *proto.Created, true
	}
	return wrapperCreatedRecord{}, false
}

// tmuxMadeExitToken extracts launch token metadata from either a v9 creation
// receipt ("created v9\tcreated\t...") or legacy "exittok ..." output.
func tmuxMadeExitToken(out string) (tmuxExitTokenInfo, bool) {
	if created, ok := tmuxMadeWrapperCreated(out); ok {
		return tmuxExitTokenInfo{
			tok:       created.Token,
			srvPID:    created.ServerPID,
			srvStart:  created.ServerStart,
			panePID:   created.PanePID,
			paneStart: created.ShellStart,
		}, true
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "exittok" && exitedTokenRE.MatchString(f[1]) {
			info := tmuxExitTokenInfo{tok: f[1]}
			if len(f) >= 3 && f[2] != "-" {
				if _, err := strconv.ParseInt(f[2], 10, 64); err == nil {
					info.srvPID = f[2]
				}
			}
			if len(f) >= 4 && f[3] != "-" {
				if _, err := strconv.ParseInt(f[3], 10, 64); err == nil {
					info.srvStart = f[3]
				}
			}
			if len(f) >= 5 && f[4] != "-" {
				if n, err := strconv.ParseInt(f[4], 10, 64); err == nil && n > 0 {
					info.panePID = n
				}
			}
			if len(f) >= 6 && f[5] != "-" {
				if n, err := strconv.ParseInt(f[5], 10, 64); err == nil && n > 0 {
					info.paneStart = n
				}
			}
			return info, true
		}
	}
	return tmuxExitTokenInfo{}, false
}

// tmuxMadeSessionID extracts the immutable tmux #{session_id} ("$N") printed by
// agentTmuxCmdWithSocket ("session $N").
func tmuxMadeSessionID(out string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "session" && tmuxSessionIDRE.MatchString(f[1]) {
			return f[1]
		}
	}
	return ""
}

// isHerdrPaneShellNotReady reports whether herdr rejected `agent start --pane`
// because the newly created pane's shell has not finished initializing yet.
func isHerdrPaneShellNotReady(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "not an available shell")
}

// shellReadyBackoff lists the bounded retry delays when waiting for a newly
// created herdr pane's shell to become available (~5.7s max across 8 retries).
var shellReadyBackoff = []time.Duration{
	200 * time.Millisecond,
	300 * time.Millisecond,
	500 * time.Millisecond,
	700 * time.Millisecond,
	1 * time.Second,
	1 * time.Second,
	1 * time.Second,
	1 * time.Second,
}

func sleepWithCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func parseHerdrAgentStartOut(out []byte, execErr error) (failed bool, why string) {
	var res struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	line := bytes.TrimSpace(out)
	if i := bytes.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:] // (its answer: the last line)
	}
	if json.Unmarshal(line, &res) != nil {
		if execErr == nil {
			return false, "herdr said nothing that can be read"
		}
		return false, "herdr did not answer"
	}
	if res.Error != nil {
		why := clipText(res.Error.Message, 300)
		codeLower := strings.ToLower(res.Error.Code)
		// (herdr lost hold of it, timed out waiting for readiness, or lost its
		// name on the way: started or not, it must be verified against herdr.)
		if strings.Contains(codeLower, "transport") || strings.Contains(codeLower, "timeout") || res.Error.Code == "agent_name_not_found" {
			return false, why
		}
		return true, why
	}
	if execErr != nil || len(res.Result) == 0 {
		return false, "herdr did not say whether it started"
	}
	return false, ""
}

// startAgent runs herdr's own `agent start` on the host, against the
// session's herdr: failed (with why) where herdr said it failed; why alone
// where what became of it is not known. Retries with bounded backoff when a
// newly created pane's shell is not yet ready in herdr.
func (s *Server) startAgent(ctx context.Context, sess *term.Session, socket, pane, name, kind string, how agentStart) (failed, busy bool, why string) {
	cmd := agentStartCmd(socket, pane, name, kind, how)
	return runHerdrAgentStartWithRetry(ctx, func(callCtx context.Context) (bool, bool, string) {
		execRes, err := sshx.Exec(ctx, sess.Client(), cmd, 64<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
		if errors.Is(err, sshx.ErrBusy) {
			return false, true, ""
		}
		f, w := parseHerdrAgentStartOut(execRes.Out, err)
		return f, false, w
	})
}

func runHerdrAgentStartWithRetry(ctx context.Context, attempt func(context.Context) (failed, busy bool, why string)) (failed, busy bool, why string) {
	for i := 0; ; i++ {
		failed, busy, why = attempt(ctx)
		if !failed || busy || !isHerdrPaneShellNotReady(why) || i >= len(shellReadyBackoff) {
			return failed, busy, why
		}
		if !sleepWithCtx(ctx, shellReadyBackoff[i]) {
			return failed, busy, why
		}
	}
}

// closeWorkspace closes the workspace made for an agent that did not
// start: by its id, on a context of its own.
func (s *Server) closeWorkspace(sess *term.Session, socket, ws string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := herdr.Dial(ctx, sess.Client(), socket)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.CloseWorkspace(ctx, ws)
}

func (s *Server) removeWorktree(sess *term.Session, socket, ws string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := herdr.Dial(ctx, sess.Client(), socket)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.RemoveWorktree(ctx, ws, true)
}

// closePane closes a split pane made for a subagent that failed to start,
// leaving the parent workspace untouched.
func (s *Server) closePane(sess *term.Session, socket, pane string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := herdr.Dial(ctx, sess.Client(), socket)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ClosePane(ctx, pane)
}

type newAgentTakeOpts struct {
	sessionID         string
	userID            int64
	reqKey            string
	kind              string
	dir               string
	home              string
	prompt            string
	isTmux            bool
	confirmDuplicate  bool
	codexFork         bool
	resume            string
	rewindBack        int
	rewindAtText      string
	rewindAtImages    int
	rewindHasAtImages bool
	rewindClear       bool
}

func (a *newAgents) pruneLocked(now time.Time) {
	for k, r := range a.runs {
		select {
		case <-r.done:
			if now.Sub(r.at) > newAgentKept {
				delete(a.runs, k)
			}
		default:
		}
	}
	for k, u := range a.uncertain {
		if !now.Before(u.expiresAt) {
			delete(a.uncertain, k)
		}
	}
	for sid, h := range a.homes {
		if h.dir == "" && !now.Before(h.retryAfter) {
			delete(a.homes, sid)
		}
	}
	for sid, sp := range a.spawnPaths {
		if sp.val == "" && !now.Before(sp.retryAfter) {
			delete(a.spawnPaths, sid)
		}
	}
}

func uncertainMapKey(who, dir, kind string) string {
	return who + "\x00" + dir + "\x00" + kind
}

// isNonReconcilable5xxLocked reports whether r already finished with a 5xx
// response without ever obtaining a pane ID. Such runs cannot be reconciled via
// /agents/check and must not be replayed as cached 502s for 10 minutes.
func isNonReconcilable5xxLocked(r *newAgentRun) bool {
	if r == nil {
		return false
	}
	select {
	case <-r.done:
	default:
		return false
	}
	return r.status >= 500 && r.pane == ""
}

func (a *newAgents) checkReplayOrBusy(key, who string) (existing *newAgentRun, busy bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs == nil {
		return nil, false
	}
	a.pruneLocked(time.Now())
	if r, ok := a.runs[key]; ok && !isNonReconcilable5xxLocked(r) {
		return r, false
	}
	if a.busy[who] {
		return nil, true
	}
	return nil, false
}

func (a *newAgents) take(key, who string) (run *newAgentRun, first, busy bool) {
	r, f, b, _ := a.takeWithOpts(key, who, newAgentTakeOpts{})
	return r, f, b
}

func (a *newAgents) takeWithOpts(key, who string, opts newAgentTakeOpts) (run *newAgentRun, first, busy bool, dup *uncertainLaunch) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs == nil {
		a.runs = map[string]*newAgentRun{}
		a.busy = map[string]bool{}
		a.uncertain = map[string]*uncertainLaunch{}
		a.homes = map[string]cachedHome{}
	}
	now := time.Now()
	a.pruneLocked(now)
	if r, ok := a.runs[key]; ok && !isNonReconcilable5xxLocked(r) {
		return r, false, false, nil
	}
	if a.busy[who] {
		return nil, false, true, nil
	}
	home := opts.home
	if home == "" {
		home = a.homes[opts.sessionID].dir
	}
	confirmedKey := ""
	if opts.dir != "" {
		aliases := uncertainDirAliases(opts.dir, home)
		for _, d := range aliases {
			if u, ok := a.uncertain[uncertainMapKey(who, d, opts.kind)]; ok && now.Before(u.expiresAt) {
				if !opts.confirmDuplicate {
					cp := *u
					return nil, false, false, &cp
				}
				confirmedKey = u.key
				break
			}
		}
	}
	r := &newAgentRun{
		done:              make(chan struct{}),
		at:                now,
		sessionID:         opts.sessionID,
		userID:            opts.userID,
		reqKey:            opts.reqKey,
		kind:              opts.kind,
		dir:               normalizeLaunchDir(opts.dir, home),
		prompt:            opts.prompt,
		confirmedKey:      confirmedKey,
		isTmux:            opts.isTmux,
		codexFork:         opts.codexFork,
		resume:            opts.resume,
		rewindBack:        opts.rewindBack,
		rewindAtText:      opts.rewindAtText,
		rewindAtImages:    opts.rewindAtImages,
		rewindHasAtImages: opts.rewindHasAtImages,
		rewindClear:       opts.rewindClear,
	}
	a.runs[key], a.busy[who] = r, true
	return r, true, false, nil
}

func (a *newAgents) lookup(key string) *newAgentRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs == nil {
		return nil
	}
	return a.runs[key]
}

func (a *newAgents) homeOf(sessionID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.homes[sessionID].dir
}

func (a *newAgents) homeLookup(sessionID string) (dir string, skipResolve bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	h, ok := a.homes[sessionID]
	if !ok {
		return "", false
	}
	if h.dir != "" {
		return h.dir, true
	}
	if time.Now().Before(h.retryAfter) {
		return "", true
	}
	delete(a.homes, sessionID)
	return "", false
}

func (a *newAgents) rememberHome(sessionID, home string) {
	if sessionID == "" || home == "" || !strings.HasPrefix(home, "/") {
		return
	}
	home = path.Clean(home)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.homes == nil {
		a.homes = map[string]cachedHome{}
	}
	a.homes[sessionID] = cachedHome{dir: home}
}

func (a *newAgents) rememberHomeFailure(sessionID string) {
	if sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.homes == nil {
		a.homes = map[string]cachedHome{}
	}
	if cur, ok := a.homes[sessionID]; ok && cur.dir != "" {
		return
	}
	a.homes[sessionID] = cachedHome{retryAfter: time.Now().Add(newAgentHomeFailTTL)}
}

func (a *newAgents) spawnPathLookup(sessionID string) (val string, skipResolve bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.spawnPaths[sessionID]
	if !ok {
		return "", false
	}
	if p.val != "" {
		return p.val, true
	}
	if time.Now().Before(p.retryAfter) {
		return "", true
	}
	delete(a.spawnPaths, sessionID)
	return "", false
}

func (a *newAgents) rememberSpawnPath(sessionID, val string) {
	if sessionID == "" || val == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.spawnPaths == nil {
		a.spawnPaths = map[string]cachedSpawnPath{}
	}
	a.spawnPaths[sessionID] = cachedSpawnPath{val: val}
}

func (a *newAgents) rememberSpawnPathFailure(sessionID string) {
	if sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.spawnPaths == nil {
		a.spawnPaths = map[string]cachedSpawnPath{}
	}
	if cur, ok := a.spawnPaths[sessionID]; ok && cur.val != "" {
		return
	}
	a.spawnPaths[sessionID] = cachedSpawnPath{retryAfter: time.Now().Add(newAgentHomeFailTTL)}
}

// resolveHerdrSpawnPath evaluates agentExtraPathSh once per session so herdr's
// spawned shell inherits non-default nvm/fnm and user-local tool directories
// matching capability probing and tmux launches.
func (s *Server) resolveHerdrSpawnPath(ctx context.Context, sess *term.Session) string {
	if sess == nil || sess.Client() == nil {
		return ""
	}
	if cached, skip := s.newAgents.spawnPathLookup(sess.ID); skip {
		return cached
	}
	pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
	defer pcancel()
	res, err := sshx.Exec(pctx, sess.Client(), herdrSpawnPathCommand, 32<<10, sshx.ExecOptions{Interactive: true, AwaitSlot: 2 * time.Second})
	if err == nil {
		var found string
		for _, raw := range strings.Split(string(res.Out), "\n") {
			line := strings.TrimSuffix(raw, "\r")
			if p, ok := strings.CutPrefix(line, herdrSpawnPathMarker); ok {
				found = p
			}
		}
		if found != "" && len(found) <= 16384 && !strings.ContainsAny(found, "\x00\n\r") {
			s.newAgents.rememberSpawnPath(sess.ID, found)
			return found
		}
	}
	s.newAgents.rememberSpawnPathFailure(sess.ID)
	return ""
}

// needsHomeForUncertain reports whether sessionID has an active uncertain
// launch for who whose directory comparison against dir requires resolving the
// remote home directory (and no cached home or active failure backoff exists).
func (a *newAgents) needsHomeForUncertain(who, sessionID, dir string) bool {
	if dir == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.uncertain) == 0 {
		return false
	}
	now := time.Now()
	if h, ok := a.homes[sessionID]; ok {
		if h.dir != "" || now.Before(h.retryAfter) {
			return false
		}
		delete(a.homes, sessionID)
	}
	wantTilde := strings.HasPrefix(strings.TrimSpace(dir), "~")
	prefix := who + "\x00"
	for k, u := range a.uncertain {
		if !now.Before(u.expiresAt) {
			delete(a.uncertain, k)
			continue
		}
		if strings.HasPrefix(k, prefix) {
			if wantTilde || strings.HasPrefix(u.dir, "~") {
				return true
			}
		}
	}
	return false
}

func (a *newAgents) forgetSession(sessionID string) {
	if sessionID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.homes, sessionID)
	delete(a.spawnPaths, sessionID)
	prefix := sessionID + "\x00"
	for k := range a.uncertain {
		if strings.HasPrefix(k, prefix) {
			delete(a.uncertain, k)
		}
	}
	for k, r := range a.runs {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		select {
		case <-r.done:
			delete(a.runs, k)
		default:
		}
	}
}

func (a *newAgents) deleteRun(key string, r *newAgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs[key] == r {
		delete(a.runs, key)
	}
}

func (a *newAgents) setRunDir(r *newAgentRun, dir string) {
	if r == nil || dir == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.dir = normalizeLaunchDir(dir, a.homes[r.sessionID].dir)
}

func (a *newAgents) setRunLabel(r *newAgentRun, label string) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.label = label
}

func (a *newAgents) setRunStage(r *newAgentRun, stage string) {
	if r == nil || stage == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.stage = stage
}

func (a *newAgents) runStage(r *newAgentRun) string {
	if r == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return r.stage
}

func (a *newAgents) markPaneAttempted(r *newAgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.paneAttempted = true
}

func (a *newAgents) markDefiniteFail(r *newAgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.definiteFail = true
}

func (a *newAgents) markUnconfirmed(r *newAgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.unconfirmed = true
}

func (a *newAgents) setRunTmuxIdentity(r *newAgentRun, panePID int64, exitTok string) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if panePID > 0 {
		r.panePID = panePID
	}
	if exitTok != "" {
		r.exitTok = exitTok
	}
}

func (a *newAgents) runTmuxIdentity(r *newAgentRun) (panePID int64, exitTok string, unconfirmed bool) {
	if r == nil {
		return 0, "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return r.panePID, r.exitTok, r.unconfirmed
}

func (a *newAgents) setCodexAfterResult(r *newAgentRun, rewound, cleared, named bool) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.rewound = rewound
	r.rewoundCleared = cleared
	r.named = named
	r.codexAfterState = 2
}

func (a *newAgents) setRunTarget(r *newAgentRun, ws, pane, termID, startName, wtPath, wtBranch string) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.workspace = ws
	r.pane = pane
	if t := strings.TrimSpace(termID); t != "" {
		r.termID = t
	}
	r.startName = startName
	r.wtPath = wtPath
	r.wtBranch = wtBranch
}

func (a *newAgents) recordUncertainLocked(who string, r *newAgentRun, now time.Time) {
	if r == nil || r.dir == "" || r.kind == "" {
		return
	}
	if a.uncertain == nil {
		a.uncertain = map[string]*uncertainLaunch{}
	}
	home := a.homes[r.sessionID].dir
	normDir := normalizeLaunchDir(r.dir, home)
	if normDir == "" {
		return
	}
	aliases := uncertainDirAliases(normDir, home)
	// When a confirm_duplicate retry ends uncertain without obtaining a pane
	// (e.g. workspace.create transport error), never overwrite an active guard
	// record for the prior launch; only replace it once the new launch has a pane.
	hasLaunchTarget := r.pane != "" || (r.isTmux && r.status == http.StatusOK)
	if r.confirmedKey != "" && !hasLaunchTarget {
		for _, d := range aliases {
			if prev, ok := a.uncertain[uncertainMapKey(who, d, r.kind)]; ok && now.Before(prev.expiresAt) && prev.key == r.confirmedKey {
				return
			}
		}
	}
	for _, d := range aliases {
		delete(a.uncertain, uncertainMapKey(who, d, r.kind))
	}
	a.uncertain[uncertainMapKey(who, normDir, r.kind)] = &uncertainLaunch{
		run:       r,
		key:       r.reqKey,
		pane:      r.pane,
		workspace: r.workspace,
		stage:     r.stage,
		dir:       normDir,
		kind:      r.kind,
		expiresAt: now.Add(newAgentUncertainTTL),
	}
}

func (a *newAgents) clearUncertainByKeyLocked(who, reqKey string) {
	if reqKey == "" || len(a.uncertain) == 0 {
		return
	}
	prefix := who + "\x00"
	for k, u := range a.uncertain {
		if strings.HasPrefix(k, prefix) && u.key == reqKey {
			delete(a.uncertain, k)
		}
	}
}

func (a *newAgents) clearUncertainForRunLocked(who string, r *newAgentRun) {
	if r == nil || len(a.uncertain) == 0 {
		return
	}
	prefix := who + "\x00"
	for k, u := range a.uncertain {
		if strings.HasPrefix(k, prefix) && u.run == r {
			delete(a.uncertain, k)
		}
	}
}

func (a *newAgents) clearUncertainForRun(who string, r *newAgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clearUncertainForRunLocked(who, r)
}

func (a *newAgents) markUncertain(who string, r *newAgentRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recordUncertainLocked(who, r, time.Now())
}

func (a *newAgents) finish(key, who string, r *newAgentRun, status int, body []byte) {
	a.finishRun(key, who, r, status, body, false)
}

func (a *newAgents) finishRun(key, who string, r *newAgentRun, status int, body []byte, clientLost bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	r.status, r.body, r.at = status, append([]byte(nil), body...), now
	if status >= 400 && !r.paneAttempted {
		r.definiteFail = true
	}
	switch {
	case status == http.StatusOK && (clientLost || r.unconfirmed):
		a.recordUncertainLocked(who, r, now)
	case status == http.StatusOK:
		a.clearUncertainForRunLocked(who, r)
		if r.confirmedKey != "" {
			a.clearUncertainByKeyLocked(who, r.confirmedKey)
		}
	case status >= 500 && !r.definiteFail:
		a.recordUncertainLocked(who, r, now)
	case status >= 400 && status < 500:
		a.clearUncertainForRunLocked(who, r)
	}
	close(r.done)
	delete(a.busy, who)
}

// agentDir: a folder as asked for, cleaned: a full path, or one under ~
// (the home's); none with control characters, or too long.
func agentDir(d string) (string, bool) {
	d = strings.TrimSpace(d)
	if d == "" || len(d) > maxAgentDir || !utf8.ValidString(d) || strings.ContainsFunc(d, unicode.IsControl) {
		return "", false
	}
	switch {
	case d == "~":
		return "~", true
	case strings.HasPrefix(d, "~/"):
		return "~" + path.Clean("/"+d[2:]), true
	case strings.HasPrefix(d, "/"):
		return path.Clean(d), true
	}
	return "", false
}

func cleanAgentLabel(l string) string {
	l = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, l))
	if utf8.RuneCountInString(l) > maxAgentLabel {
		l = string([]rune(l)[:maxAgentLabel])
	}
	return l
}

// agentLabel: the workspace's name, as asked for (without control
// characters, at most maxAgentLabel), else the folder's own.
func agentLabel(l, dir string) string {
	l = cleanAgentLabel(l)
	if l == "" {
		l = path.Base(dir)
		if utf8.RuneCountInString(l) > maxAgentLabel {
			l = string([]rune(l)[:maxAgentLabel])
		}
	}
	return l
}

// agentName: the name herdr knows the agent by (a lowercase letter first,
// then letters, digits and dashes, at most 32): the label's, else the
// kind, with a few letters of its own after (names are herdr's, one each).
func agentName(label, kind string) string {
	base := agentNameBase(label, kind)
	if len(base) > 26 {
		base = strings.TrimRight(base[:26], "-")
	}
	return base + "-" + randomLetters(5)
}

func agentNameBase(label, kind string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(label) {
		if r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 32 {
			break
		}
	}
	n := strings.Trim(b.String(), "-")
	if n == "" {
		return kind
	}
	if n[0] < 'a' || n[0] > 'z' {
		n = kind + "-" + n
	}
	return n
}

func randomLetters(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// recorder keeps an answer to give it again (see apiNewAgent).
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}

// Claude Code's sessions of a folder, the latest first, to take one up again.

type claudeSession struct {
	ID       string `json:"id"`
	Modified int64  `json:"modified"` // (unix ms)
	Size     int64  `json:"size"`
	Title    string `json:"title,omitempty"`
	First    string `json:"first,omitempty"` // the first thing the person said
}

const (
	maxSessionsListed = 30
	maxSessionsLooked = 2000 // (folder entries looked at)
	sessionHead       = 16 << 10
)

type sessionLists struct {
	mu sync.Mutex
	m  map[string]sessionList
}

type sessionList struct {
	at      time.Time
	list    []claudeSession
	partial bool
}

// GET /api/sessions/{id}/claude-sessions?dir= → {"sessions": [...], "partial"}:
// of the folder's sessions in ~/.claude/projects (its name made of the
// folder's as Claude Code makes it), the latest maxSessionsListed by when
// they were written, each only if its log says it is of that very folder.
func (s *Server) apiClaudeSessions(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	dir, ok := agentDir(r.URL.Query().Get("dir"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_folder", "a folder's full path (or one under ~/) is required")
		return
	}
	u := currentUser(r)
	key := sess.ID + "\x00" + strconv.FormatInt(u.ID, 10) + "\x00" + dir
	s.claudeLists.mu.Lock()
	if l, ok := s.claudeLists.m[key]; ok && time.Since(l.at) < time.Minute {
		s.claudeLists.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"sessions": l.list, "partial": l.partial})
		return
	}
	s.claudeLists.mu.Unlock()
	var list []claudeSession
	partial := false
	// (All of it within its time, the connection's making too: what was
	// read by then is given.)
	until := time.Now().Add(8 * time.Second)
	err := s.withSFTPUntil(r.Context(), sess, time.Now().Add(12*time.Second), func(c *sftplite.Client) error {
		home, err := c.RealPath(".")
		if err != nil {
			return err
		}
		if strings.HasPrefix(dir, "~") {
			dir = path.Join(home, strings.TrimPrefix(dir, "~"))
		}
		projects := home + "/.claude/projects"
		folder := projects + "/" + claudeProjectName(dir)
		for _, p := range []string{home + "/.claude", projects, folder} {
			fi, err := c.Lstat(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil // (none of that folder)
			}
			if err != nil {
				return err
			}
			if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
				return nil // (not followed: a link is no folder of sessions)
			}
		}
		entries, more, err := c.ReadDirLimit(folder, maxSessionsLooked)
		if err != nil {
			return err
		}
		partial = more
		var logs []fs.FileInfo
		for _, e := range entries {
			id, ok := strings.CutSuffix(e.Name(), ".jsonl")
			if ok && sessionUUID.MatchString(id) && e.Mode().IsRegular() {
				logs = append(logs, e)
			}
		}
		sort.SliceStable(logs, func(i, j int) bool {
			ti, tj := logs[i].ModTime(), logs[j].ModTime()
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return logs[i].Name() < logs[j].Name()
		})
		if len(logs) > maxSessionsListed {
			logs = logs[:maxSessionsListed]
		}
		for _, e := range logs {
			if time.Now().After(until) {
				partial = true
				break
			}
			head, err := c.ReadRange(folder+"/"+e.Name(), 0, sessionHead)
			if err != nil {
				partial = true // (one not read: the list is not whole)
				continue
			}
			cs, cwd := readSessionHead(head)
			if cwd != dir {
				continue // (another folder's, named alike; or not told)
			}
			cs.ID, cs.Modified, cs.Size = strings.TrimSuffix(e.Name(), ".jsonl"), e.ModTime().UnixMilli(), e.Size()
			list = append(list, cs)
		}
		return nil
	})
	if err != nil && len(list) == 0 {
		writeFileError(w, err)
		return
	}
	if err != nil {
		partial = true // (cut short: what was read is given)
	}
	if list == nil {
		list = []claudeSession{}
	}
	s.claudeLists.mu.Lock()
	if s.claudeLists.m == nil {
		s.claudeLists.m = map[string]sessionList{}
	}
	for k, l := range s.claudeLists.m {
		if time.Since(l.at) > time.Minute {
			delete(s.claudeLists.m, k)
		}
	}
	s.claudeLists.m[key] = sessionList{at: time.Now(), list: list, partial: partial}
	s.claudeLists.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list, "partial": partial})
}

// claudeProjectName: the name of a folder's sessions in ~/.claude/projects,
// as Claude Code makes it (each character not a letter or digit a dash):
// more than one folder may have it.
func claudeProjectName(dir string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '-'
	}, dir)
}

// readSessionHead reads the start of a session's log: its folder (cwd),
// its title, the first thing the person said.
func readSessionHead(head []byte) (cs claudeSession, cwd string) {
	for _, line := range bytes.Split(head, []byte("\n")) {
		var r struct {
			Type        string          `json:"type"`
			Cwd         string          `json:"cwd"`
			IsMeta      bool            `json:"isMeta"`
			IsSidechain bool            `json:"isSidechain"`
			AITitle     string          `json:"aiTitle"`
			CustomTitle string          `json:"customTitle"`
			Message     json.RawMessage `json:"message"`
		}
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if cwd == "" && r.Cwd != "" && !r.IsSidechain {
			cwd = r.Cwd
		}
		switch r.Type {
		case "custom-title":
			cs.Title = clipText(r.CustomTitle, 120)
		case "ai-title":
			if cs.Title == "" {
				cs.Title = clipText(r.AITitle, 120)
			}
		case "user":
			if cs.First != "" || r.IsMeta || r.IsSidechain {
				continue
			}
			var m struct {
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(r.Message, &m) != nil {
				continue
			}
			var text string
			if json.Unmarshal(m.Content, &text) != nil {
				var blocks []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if json.Unmarshal(m.Content, &blocks) == nil && len(blocks) > 0 && blocks[0].Type == "text" {
					text = blocks[0].Text
				}
			}
			if t := strings.TrimSpace(text); t != "" && !strings.HasPrefix(t, "<") {
				cs.First = clipText(t, 200)
			}
		}
	}
	return cs, cwd
}

func clipText(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

func claudeHostModelStoreKey(hostID int64) string {
	return "claude:" + strconv.FormatInt(hostID, 10)
}

func codexHostModelStoreKey(hostID int64) string {
	return "codex-host:" + strconv.FormatInt(hostID, 10)
}

type agentModelEffort struct {
	Level string `json:"level"`
	Value string `json:"value,omitempty"`
}

type agentModelChoice struct {
	Value         string             `json:"value"`
	Label         string             `json:"label"`
	Desc          string             `json:"desc,omitempty"`
	Provider      string             `json:"provider,omitempty"`
	Efforts       []agentModelEffort `json:"efforts,omitempty"`
	DefaultEffort string             `json:"default_effort,omitempty"`
	Aliases       []string           `json:"aliases,omitempty"`
}

// MarshalJSON preserves the distinction between unknown efforts (nil -> omitted)
// and explicitly unsupported efforts (non-nil empty slice -> "efforts":[]).
func (c agentModelChoice) MarshalJSON() ([]byte, error) {
	type wire struct {
		Value         string              `json:"value"`
		Label         string              `json:"label"`
		Desc          string              `json:"desc,omitempty"`
		Provider      string              `json:"provider,omitempty"`
		Efforts       *[]agentModelEffort `json:"efforts,omitempty"`
		DefaultEffort string              `json:"default_effort,omitempty"`
		Aliases       []string            `json:"aliases,omitempty"`
	}
	w := wire{
		Value:         c.Value,
		Label:         c.Label,
		Desc:          c.Desc,
		Provider:      c.Provider,
		DefaultEffort: c.DefaultEffort,
		Aliases:       c.Aliases,
	}
	if c.Efforts != nil {
		e := c.Efforts
		w.Efforts = &e
	}
	return json.Marshal(w)
}

const agentModelStaleAfter = 12 * time.Hour

var reClaudeChoiceVer = regexp.MustCompile(`(?i)\b(?:claude-)?(opus|sonnet|haiku|fable)[-\s]+(\d+)(?:[-.](\d{1,2}))?\b`)

// claudeModelKnownEfforts returns the documented effort choices for a Claude
// model entry: non-empty slice when supported, non-nil empty slice when
// confirmed unsupported (e.g. Haiku 4.5, Sonnet 4.5, Opus 4.5), and nil when
// unknown (e.g. bare "haiku" alias whose version depends on provider/CLI).
func claudeModelKnownEfforts(val, label string) []agentModelEffort {
	for _, s := range []string{strings.TrimSpace(val), strings.TrimSpace(label)} {
		m := reClaudeChoiceVer.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		fam := strings.ToLower(m[1])
		maj, _ := strconv.Atoi(m[2])
		minor := 0
		if m[3] != "" {
			minor, _ = strconv.Atoi(m[3])
		}
		switch fam {
		case "fable":
			return claudeEffortChoices()
		case "opus":
			if maj > 4 || (maj == 4 && minor >= 7) {
				return claudeEffortChoices()
			}
			if maj == 4 && minor == 6 {
				return claudeFourEffortChoices()
			}
			return []agentModelEffort{}
		case "sonnet":
			if maj >= 5 {
				return claudeEffortChoices()
			}
			if maj == 4 && minor == 6 {
				return claudeFourEffortChoices()
			}
			return []agentModelEffort{}
		case "haiku":
			if maj > 5 || (maj == 5 && minor >= 5) {
				return claudeEffortChoices()
			}
			return []agentModelEffort{}
		}
	}
	lowVal := strings.ToLower(strings.TrimSpace(val))
	lowLbl := strings.ToLower(strings.TrimSpace(label))
	if reClaudeHaiku.MatchString(lowVal) || reClaudeHaiku.MatchString(lowLbl) {
		// Bare "haiku" alias without version: unknown (Haiku 5.5 supports 5 levels,
		// Haiku 4.5 does not) — omit efforts rather than claiming unsupported.
		return nil
	}
	return claudeEffortChoices()
}

func claudeFourEffortChoices() []agentModelEffort {
	return []agentModelEffort{
		{Level: "low", Value: "low"},
		{Level: "medium", Value: "medium"},
		{Level: "high", Value: "high"},
		{Level: "max", Value: "max"},
	}
}

func claudeEffortChoices() []agentModelEffort {
	out := make([]agentModelEffort, 0, len(effortLevels))
	for _, lvl := range effortLevels {
		out = append(out, agentModelEffort{Level: lvl, Value: lvl})
	}
	return out
}

var (
	reModelAnthropic = regexp.MustCompile(`(?:^|[^a-z0-9])(?:claude|anthropic|opus|opusplan|sonnet|haiku)(?:$|[^a-z0-9])`)
	reModelOpenAI    = regexp.MustCompile(`(?:^|[^a-z0-9])(?:gpt[0-9.]*|codex|openai|chatgpt|o[134](?:-(?:mini|pro|preview|high|medium|low))?)(?:$|[^a-z0-9])`)
	reModelGemini    = regexp.MustCompile(`(?:^|[^a-z0-9])(?:gemini[0-9.]*|gemma[0-9.]*)(?:$|[^a-z0-9])`)
	reModelDeepSeek  = regexp.MustCompile(`(?:^|[^a-z0-9])deepseek[0-9.]*(?:$|[^a-z0-9])`)
	reModelMoonshot  = regexp.MustCompile(`(?:^|[^a-z0-9])(?:kimi[0-9.]*|moonshot|moonshotai)(?:$|[^a-z0-9])`)
	reModelZhipu     = regexp.MustCompile(`(?:^|[^a-z0-9])(?:glm[0-9.]*|chatglm[0-9.]*|zhipu|zhipuai)(?:$|[^a-z0-9])`)
	reModelBailian   = regexp.MustCompile(`(?:^|[^a-z0-9])(?:qwen[0-9.]*|qwq|qvq)(?:$|[^a-z0-9])`)
)

// inferModelProvider guesses the canonical LLM provider icon ID from a model
// value and/or display label. Returns "" when unrecognized so the UI omits the
// icon cleanly. Matches the model identifier segment before falling back to
// direct vendor prefixes (e.g. "openrouter/anthropic/claude-sonnet-4" -> "anthropic").
func inferModelProvider(value, label string) string {
	matchFamily := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			return ""
		}
		switch {
		case reModelAnthropic.MatchString(s):
			return "anthropic"
		case reModelOpenAI.MatchString(s):
			return "openai"
		case reModelGemini.MatchString(s):
			return "gemini"
		case reModelDeepSeek.MatchString(s):
			return "deepseek"
		case reModelMoonshot.MatchString(s):
			return "moonshot"
		case reModelZhipu.MatchString(s):
			return "zhipu"
		case reModelBailian.MatchString(s):
			return "bailian"
		}
		return ""
	}

	val := strings.TrimSpace(value)
	// 1. Check the trailing model segment (after last '/') first so aggregator
	//    prefixes like "openrouter/..." or "opencode-go/..." yield the model's maker.
	if i := strings.LastIndexByte(val, '/'); i >= 0 && i+1 < len(val) {
		if p := matchFamily(val[i+1:]); p != "" {
			return p
		}
	}
	// 2. Check the full model value, then display label.
	if p := matchFamily(val); p != "" {
		return p
	}
	if p := matchFamily(label); p != "" {
		return p
	}
	// 3a. Direct first-party vendor prefix fallback (including OpenCode provider IDs).
	lowVal := strings.ToLower(val)
	segs := strings.Split(lowVal, "/")
	for _, seg := range segs {
		switch seg {
		case "anthropic", "google-vertex-anthropic", "claude":
			return "anthropic"
		case "openai", "azure-openai":
			return "openai"
		case "google", "google-ai", "google-vertex", "google-generative-ai", "vertex", "gemini":
			return "gemini"
		case "deepseek":
			return "deepseek"
		case "moonshot", "moonshotai", "moonshotai-cn", "kimi", "kimi-for-coding":
			return "moonshot"
		case "zhipu", "zhipuai", "zhipuai-coding-plan", "z-ai", "zai", "zai-coding-plan", "bigmodel":
			return "zhipu"
		case "bailian", "dashscope", "alibaba", "alibaba-cn", "alibaba-coding-plan", "alibaba-coding-plan-cn", "qwen":
			return "bailian"
		}
	}
	// 3b. OpenCode hosting/gateway provider prefix fallback (only for provider/model refs
	//     when neither the model name nor a first-party vendor segment matched).
	if strings.Contains(lowVal, "/") {
		for _, seg := range segs {
			switch seg {
			case "groq":
				return "groq"
			case "siliconflow", "siliconflow-cn":
				return "siliconflow"
			case "ollama", "ollama-cloud":
				return "ollama"
			case "openrouter":
				return "openrouter"
			}
		}
	}
	return ""
}

// fallbackAgentModels returns built-in, officially documented stable model
// aliases for agent kinds that define them, used when no host-specific model
// list has been cached yet. Kinds without stable built-in aliases return an
// empty slice (never fabricated versioned slugs).
func fallbackAgentModels(kind string) []agentModelChoice {
	var raw []agentModelChoice
	switch kind {
	case "claude":
		// Official Claude Code CLI aliases (https://docs.anthropic.com / claude.com):
		raw = []agentModelChoice{
			{Value: "opus", Label: "Opus"},
			{Value: "sonnet", Label: "Sonnet"},
			{Value: "haiku", Label: "Haiku"},
			{Value: "opus[1m]", Label: "Opus (1M)"},
			{Value: "sonnet[1m]", Label: "Sonnet (1M)"},
		}
	case "devin":
		// Official Devin CLI family short names (resolve to latest in each family):
		raw = []agentModelChoice{
			{Value: "opus", Label: "Opus"},
			{Value: "sonnet", Label: "Sonnet"},
			{Value: "swe", Label: "SWE"},
			{Value: "codex", Label: "Codex"},
			{Value: "gemini", Label: "Gemini"},
		}
	default:
		return []agentModelChoice{}
	}
	out := make([]agentModelChoice, 0, len(raw))
	for _, m := range raw {
		if !agentModelOK(kind, m.Value) {
			continue
		}
		m.Provider = inferModelProvider(m.Value, m.Label)
		if kind == "claude" {
			m.Efforts = claudeModelKnownEfforts(m.Value, m.Label)
		}
		out = append(out, m)
	}
	return out
}

// agentKindCanSFTPRefresh reports whether kind has a known local CLI cache file
// on the host that can be read strictly over SFTP without running remote commands.
func agentKindCanSFTPRefresh(kind string) bool {
	return kind == "codex" || kind == "devin"
}

// agentKindCanExecRefresh reports whether kind supports refreshing its model
// list via the reviewed remote CLI command reused from the conversation picker.
func agentKindCanExecRefresh(kind string) bool {
	return kind == "opencode" || kind == "agy"
}

func agentKindCanRefresh(kind string) bool {
	return agentKindCanSFTPRefresh(kind) || agentKindCanExecRefresh(kind)
}

// parseCodexModelsCacheLenient extracts visible models from Codex's on-disk
// ~/.codex/models_cache.json for the New Agent startup picker without failing
// on cache age > 12h or supported_in_api=false (which only affect live API-key
// TUI switching).
func parseCodexModelsCacheLenient(raw []byte) ([]modelOpt, time.Time, bool) {
	var doc struct {
		FetchedAt string `json:"fetched_at"`
		Models    []struct {
			Slug                     string                `json:"slug"`
			DisplayName              string                `json:"display_name"`
			Description              string                `json:"description"`
			Visibility               string                `json:"visibility"`
			Priority                 int                   `json:"priority"`
			SupportedReasoningLevels []codexReasoningLevel `json:"supported_reasoning_levels"`
			DefaultReasoningLevel    string                `json:"default_reasoning_level"`
		} `json:"models"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil || len(doc.Models) == 0 {
		return nil, time.Time{}, false
	}
	var fetchedAt time.Time
	if s := strings.TrimSpace(doc.FetchedAt); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			fetchedAt = t
		} else if t, err := time.Parse(time.RFC3339, s); err == nil {
			fetchedAt = t
		}
	}
	type item struct {
		opt      modelOpt
		priority int
	}
	var items []item
	for _, m := range doc.Models {
		vis := strings.TrimSpace(m.Visibility)
		if vis != "" && !strings.EqualFold(vis, "list") {
			continue
		}
		slug := strings.TrimSpace(m.Slug)
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = slug
		}
		if label == "" {
			continue
		}
		efforts, defEffort := sanitizeCodexEfforts(m.SupportedReasoningLevels, m.DefaultReasoningLevel)
		items = append(items, item{
			opt:      modelOpt{Label: label, Slug: slug, Desc: strings.TrimSpace(m.Description), Efforts: efforts, DefaultEffort: defEffort},
			priority: m.Priority,
		})
	}
	if len(items) == 0 {
		return nil, time.Time{}, false
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].priority < items[j].priority
	})
	seen := make(map[string]struct{}, len(items))
	out := make([]modelOpt, 0, len(items))
	for _, it := range items {
		k := strings.ToLower(it.opt.Slug)
		if k == "" {
			k = strings.ToLower(it.opt.Label)
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, it.opt)
	}
	return out, fetchedAt, true
}

// claudeModelCLIArg derives a safe `claude --model` CLI argument from a cached
// picker option (e.g. "Opus 5.5" -> "opus", "Opus 5.5 (1M context)" -> "opus[1m]").
func claudeModelCLIArg(o modelOpt) string {
	if s := strings.TrimSpace(o.Slug); s != "" && agentModelOK("claude", s) {
		return s
	}
	label := strings.TrimSpace(o.Label)
	if label == "" {
		return ""
	}
	low := strings.ToLower(label)
	want1M := strings.Contains(low, "(1m") || strings.Contains(low, "[1m]")
	base := label
	if idx := strings.IndexByte(base, '('); idx > 0 {
		base = strings.TrimSpace(base[:idx])
	}
	if w, ok := lineWord(base); ok {
		if want1M {
			return w + "[1m]"
		}
		return w
	}
	if agentModelOK("claude", label) {
		return label
	}
	return ""
}

func buildAgentModelChoices(kind string, emit func(add func(val, label, desc string))) []agentModelChoice {
	out := []agentModelChoice{}
	seen := map[string]bool{}
	add := func(val, label, desc string) {
		val = strings.TrimSpace(val)
		if val == "" || seen[val] || !agentModelOK(kind, val) {
			return
		}
		seen[val] = true
		label = strings.TrimSpace(label)
		if label == "" {
			label = val
		}
		out = append(out, agentModelChoice{
			Value:    val,
			Label:    label,
			Desc:     strings.TrimSpace(desc),
			Provider: inferModelProvider(val, label),
		})
	}
	emit(add)
	return out
}

func codexChoicesFromOpts(opts []modelOpt) []agentModelChoice {
	out := []agentModelChoice{}
	seen := map[string]bool{}
	for _, o := range opts {
		val := strings.TrimSpace(o.Slug)
		if val == "" {
			val = strings.TrimSpace(o.Label)
		}
		if val == "" || seen[val] || !agentModelOK("codex", val) {
			continue
		}
		seen[val] = true
		label := strings.TrimSpace(o.Label)
		if label == "" {
			label = val
		}
		var efforts []agentModelEffort
		seenEff := map[string]bool{}
		for _, e := range o.Efforts {
			lvl := strings.ToLower(strings.TrimSpace(e))
			if lvl == "" || seenEff[lvl] || !agentEffortOK("codex", lvl) {
				continue
			}
			seenEff[lvl] = true
			efforts = append(efforts, agentModelEffort{Level: lvl, Value: lvl})
		}
		defEff := strings.ToLower(strings.TrimSpace(o.DefaultEffort))
		if defEff != "" && !agentEffortOK("codex", defEff) {
			defEff = ""
		}
		out = append(out, agentModelChoice{
			Value:         val,
			Label:         label,
			Desc:          strings.TrimSpace(o.Desc),
			Provider:      inferModelProvider(val, label),
			Efforts:       efforts,
			DefaultEffort: defEff,
		})
	}
	return out
}

func devinChoicesFromCatalog(cat devinModelCatalog) []agentModelChoice {
	out := []agentModelChoice{}
	seen := map[string]bool{}
	for _, g := range cat.Groups {
		val := strings.TrimSpace(g.DefaultSlug)
		if val == "" {
			val = strings.TrimSpace(g.BaseSlug)
		}
		if val == "" && len(g.Variants) > 0 {
			val = strings.TrimSpace(g.Variants[0].Slug)
		}
		if val == "" || !agentModelOK("devin", val) {
			// Fall back to first valid variant slug if DefaultSlug failed validation.
			val = ""
			for _, v := range g.Variants {
				s := strings.TrimSpace(v.Slug)
				if s != "" && agentModelOK("devin", s) {
					val = s
					break
				}
			}
		}
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		label := strings.TrimSpace(g.Name)
		if label == "" {
			label = val
		}
		var efforts []agentModelEffort
		seenEff := map[string]bool{}
		defEff := ""
		var aliases []string
		seenAlias := map[string]bool{strings.ToLower(val): true}
		addAlias := func(a string) {
			a = strings.TrimSpace(a)
			if a == "" {
				return
			}
			low := strings.ToLower(a)
			if seenAlias[low] {
				return
			}
			seenAlias[low] = true
			aliases = append(aliases, a)
		}
		addAlias(g.BaseSlug)
		for _, v := range g.Variants {
			vSlug := strings.TrimSpace(v.Slug)
			if vSlug == "" || !agentModelOK("devin", vSlug) {
				continue
			}
			for _, alt := range v.Alts {
				addAlias(alt)
			}
			lvl := strings.ToLower(strings.TrimSpace(v.Effort))
			if lvl == "" {
				continue
			}
			if vSlug == val && defEff == "" {
				defEff = lvl
			}
			if seenEff[lvl] {
				continue
			}
			seenEff[lvl] = true
			efforts = append(efforts, agentModelEffort{Level: lvl, Value: vSlug})
		}
		out = append(out, agentModelChoice{
			Value:         val,
			Label:         label,
			Desc:          val,
			Provider:      inferModelProvider(val, label),
			Efforts:       efforts,
			DefaultEffort: defEff,
			Aliases:       aliases,
		})
	}
	return out
}

func opencodeChoicesFromModels(models []ocModelItem, provs map[string]bool) []agentModelChoice {
	if len(models) == 0 {
		return []agentModelChoice{}
	}
	choices := buildAgentModelChoices("opencode", func(add func(val, label, desc string)) {
		for _, o := range ocModelOpts(models, provs, ocSessionRef{}) {
			label := o.Label
			if slash := strings.IndexByte(o.Label, '/'); slash >= 0 && slash+1 < len(o.Label) {
				prov := o.Label[:slash]
				short := o.Label[slash+1:]
				if o.Desc != "" && o.Desc != prov {
					label = o.Desc
				} else {
					label = short
				}
			}
			add(o.Label, label, o.Desc)
		}
	})
	for i := range choices {
		if choices[i].Provider == "" && choices[i].Desc != "" {
			choices[i].Provider = inferModelProvider(choices[i].Value, choices[i].Desc)
		}
	}
	return choices
}

func agyChoicesFromGroups(groups []agyModelGroup) []agentModelChoice {
	if len(groups) == 0 {
		return []agentModelChoice{}
	}
	out := []agentModelChoice{}
	seen := map[string]bool{}
	for _, g := range groups {
		var valid []agyModelVariant
		for _, v := range g.variants {
			id := strings.TrimSpace(v.id)
			if id == "" || !agentModelOK("agy", id) {
				continue
			}
			valid = append(valid, agyModelVariant{id: id, display: strings.TrimSpace(v.display), effort: strings.ToLower(strings.TrimSpace(v.effort))})
		}
		if len(valid) == 0 {
			continue
		}
		var efforts []agentModelEffort
		seenEff := map[string]bool{}
		for _, v := range valid {
			if v.effort == "" || seenEff[v.effort] {
				continue
			}
			seenEff[v.effort] = true
			efforts = append(efforts, agentModelEffort{Level: v.effort, Value: v.id})
		}
		// Pick group default variant matching conversation picker precedence (high -> medium -> first).
		def := valid[0]
		if len(efforts) > 0 {
			found := false
			for _, want := range []string{"high", "medium"} {
				for _, v := range valid {
					if v.effort == want {
						def = v
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}
		if seen[def.id] {
			continue
		}
		seen[def.id] = true
		label := strings.TrimSpace(g.display)
		if label == "" {
			label = def.display
		}
		if label == "" {
			label = def.id
		}
		desc := strings.TrimSpace(g.baseID)
		if desc == "" {
			desc = def.id
		}
		var aliases []string
		if b := strings.TrimSpace(g.baseID); b != "" && !strings.EqualFold(b, def.id) {
			aliases = []string{b}
		}
		out = append(out, agentModelChoice{
			Value:         def.id,
			Label:         label,
			Desc:          desc,
			Provider:      inferModelProvider(def.id, label),
			Efforts:       efforts,
			DefaultEffort: def.effort,
			Aliases:       aliases,
		})
	}
	return out
}

// cachedAgentModels returns the last cached model options for (hostID, kind)
// from in-memory / SQLite caches without issuing any SSH command.
func (s *Server) cachedAgentModels(ctx context.Context, hostID int64, kind string) []agentModelChoice {
	choices, _ := s.cachedAgentModelsWithTime(ctx, hostID, kind)
	return choices
}

func (s *Server) cachedAgentModelsWithTime(ctx context.Context, hostID int64, kind string) ([]agentModelChoice, time.Time) {
	if hostID <= 0 || modelFlag[kind] == "" {
		return []agentModelChoice{}, time.Time{}
	}
	out := []agentModelChoice{}
	seen := map[string]bool{}

	switch kind {
	case "claude":
		if s.store == nil {
			return out, time.Time{}
		}
		atUnix, raw, found, err := s.store.ModelList(ctx, claudeHostModelStoreKey(hostID))
		if err != nil || !found {
			return out, time.Time{}
		}
		var opts []modelOpt
		if json.Unmarshal(raw, &opts) != nil {
			return out, time.Time{}
		}
		for _, o := range opts {
			arg := strings.TrimSpace(claudeModelCLIArg(o))
			if arg == "" || seen[arg] || !agentModelOK("claude", arg) {
				continue
			}
			seen[arg] = true
			label := strings.TrimSpace(o.Label)
			if label == "" {
				label = arg
			}
			var efforts []agentModelEffort
			if len(o.Efforts) > 0 {
				for _, e := range o.Efforts {
					lvl := strings.ToLower(strings.TrimSpace(e))
					if lvl != "" && agentEffortOK("claude", lvl) {
						efforts = append(efforts, agentModelEffort{Level: lvl, Value: lvl})
					}
				}
			} else {
				efforts = claudeModelKnownEfforts(arg, label)
			}
			out = append(out, agentModelChoice{
				Value:    arg,
				Label:    label,
				Desc:     strings.TrimSpace(o.Desc),
				Provider: inferModelProvider(arg, label),
				Efforts:  efforts,
			})
		}
		var at time.Time
		if atUnix > 0 {
			at = time.Unix(atUnix, 0)
		}
		return out, at

	case "codex":
		prefix := "codex:" + strconv.FormatInt(hostID, 10) + "\x00"
		var bestChoices []agentModelChoice
		var bestAt time.Time
		haveBest := false
		consider := func(cand []modelOpt, at time.Time) {
			if len(cand) == 0 {
				return
			}
			choices := codexChoicesFromOpts(cand)
			if len(choices) == 0 {
				return
			}
			if !haveBest || at.After(bestAt) {
				bestChoices = choices
				bestAt = at
				haveBest = true
			}
		}
		codexModelsCacheMu.Lock()
		for k, ent := range codexModelsCache {
			if strings.HasPrefix(k, prefix) && len(ent.opts) > 0 {
				consider(append([]modelOpt(nil), ent.opts...), ent.at)
			}
		}
		codexModelsCacheMu.Unlock()
		if s.store != nil {
			if atUnix, raw, found, err := s.store.LatestModelListByPrefix(ctx, prefix); err == nil && found {
				var parsed []modelOpt
				if json.Unmarshal(raw, &parsed) == nil && len(parsed) > 0 {
					consider(parsed, time.Unix(atUnix, 0))
				}
			}
			if atUnix, raw, found, err := s.store.ModelList(ctx, codexHostModelStoreKey(hostID)); err == nil && found {
				var parsed []modelOpt
				if json.Unmarshal(raw, &parsed) == nil && len(parsed) > 0 {
					consider(parsed, time.Unix(atUnix, 0))
				}
			}
		}
		if len(bestChoices) > 0 {
			return bestChoices, bestAt
		}

	case "opencode":
		var models []ocModelItem
		var provs map[string]bool
		var at time.Time
		ocModelCache.mu.Lock()
		if ent, ok := ocModelCache.m[hostID]; ok && len(ent.models) > 0 {
			models = append([]ocModelItem(nil), ent.models...)
			provs = ent.providers
			at = ent.at
		}
		ocModelCache.mu.Unlock()
		if len(models) == 0 && s.store != nil {
			if atUnix, raw, found, err := s.store.ModelList(ctx, ocModelStoreKey(hostID)); err == nil && found {
				var stored storedOCModelCache
				if json.Unmarshal(raw, &stored) == nil && len(stored.Models) > 0 {
					models = stored.Models
					if atUnix > 0 {
						at = time.Unix(atUnix, 0)
					}
					if len(stored.Providers) > 0 {
						provs = make(map[string]bool, len(stored.Providers))
						for _, p := range stored.Providers {
							provs[p] = true
						}
					}
				}
			}
		}
		if len(models) > 0 {
			return opencodeChoicesFromModels(models, provs), at
		}

	case "agy":
		var groups []agyModelGroup
		var at time.Time
		agyModelsCacheMu.Lock()
		if ent, ok := agyModelsCache[hostID]; ok && len(ent.groups) > 0 {
			groups = ent.groups
			at = ent.at
		}
		agyModelsCacheMu.Unlock()
		if len(groups) == 0 && s.store != nil {
			if atUnix, raw, found, err := s.store.ModelList(ctx, agyModelStoreKey(hostID)); err == nil && found {
				if parsed, ok := unmarshalAgyGroups(raw); ok {
					groups = parsed
					if atUnix > 0 {
						at = time.Unix(atUnix, 0)
					}
				}
			}
		}
		if len(groups) > 0 {
			return agyChoicesFromGroups(groups), at
		}

	case "devin":
		var cat devinModelCatalog
		var at time.Time
		devinModelsCacheMu.Lock()
		if ent, ok := devinModelsCache[hostID]; ok && len(ent.catalog.Groups) > 0 {
			cat = ent.catalog
			at = ent.at
		}
		devinModelsCacheMu.Unlock()
		if len(cat.Groups) == 0 && s.store != nil {
			if atUnix, raw, found, err := s.store.ModelList(ctx, devinModelStoreKey(hostID)); err == nil && found {
				if json.Unmarshal(raw, &cat) == nil && len(cat.Groups) > 0 && atUnix > 0 {
					at = time.Unix(atUnix, 0)
				}
			}
		}
		if len(cat.Groups) > 0 {
			return devinChoicesFromCatalog(cat), at
		}
	}
	return out, time.Time{}
}

const (
	codexSFTPCap = 4 << 20
	devinSFTPCap = 8 << 20
)

func readAgentModelsSFTP(c *sftplite.Client, kind string) ([]byte, error) {
	checkDirNoSymlink := func(p string) error {
		fi, err := c.Lstat(p)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
			return fs.ErrNotExist
		}
		return nil
	}
	// Open first, then FSTAT the already-opened handle to verify regular file
	// and size cap, verify parent directories and path Lstat/RealPath match the
	// open handle before reading, read strictly from that handle, and re-verify
	// while the handle is still open.
	readSafeRegularFile := func(parentDirs []string, filePath string, maxSize int64) (data []byte, err error) {
		f, err := c.Open(filePath)
		if err != nil {
			return nil, err
		}
		defer func() {
			if cerr := f.Close(); errors.Is(cerr, io.ErrUnexpectedEOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				data, err = nil, cerr
			}
		}()

		ffi, err := f.Fstat()
		if err != nil {
			return nil, err
		}
		if ffi.Mode()&fs.ModeSymlink != 0 || !ffi.Mode().IsRegular() || ffi.Size() <= 0 || ffi.Size() > maxSize {
			return nil, fs.ErrNotExist
		}

		verifyPathMatchesHandle := func(ref os.FileInfo) error {
			for _, dir := range parentDirs {
				if err := checkDirNoSymlink(dir); err != nil {
					return err
				}
			}
			lfi, err := c.Lstat(filePath)
			if err != nil {
				return err
			}
			if lfi.Mode()&fs.ModeSymlink != 0 || !lfi.Mode().IsRegular() {
				return fs.ErrNotExist
			}
			if lfi.Size() != ref.Size() || lfi.Mode() != ref.Mode() || !lfi.ModTime().Equal(ref.ModTime()) {
				return fs.ErrNotExist
			}
			rp, err := c.RealPath(filePath)
			if err != nil {
				return err
			}
			if path.Clean(rp) != path.Clean(filePath) {
				return fs.ErrNotExist
			}
			return nil
		}

		if err := verifyPathMatchesHandle(ffi); err != nil {
			return nil, err
		}

		// Read up to ffi.Size()+1 from the already-opened handle so concurrent
		// growth beyond the verified size or cap is caught.
		raw, err := f.ReadRange(0, int(ffi.Size())+1)
		if err != nil {
			return nil, err
		}
		if int64(len(raw)) != ffi.Size() || int64(len(raw)) > maxSize {
			return nil, fs.ErrNotExist
		}

		ffiAfter, err := f.Fstat()
		if err != nil {
			return nil, err
		}
		if ffiAfter.Mode() != ffi.Mode() || ffiAfter.Size() != ffi.Size() || !ffiAfter.ModTime().Equal(ffi.ModTime()) {
			return nil, fs.ErrNotExist
		}
		if err := verifyPathMatchesHandle(ffiAfter); err != nil {
			return nil, err
		}
		return raw, nil
	}

	home, err := c.RealPath(".")
	if err != nil {
		return nil, err
	}
	switch kind {
	case "codex":
		codexDir := path.Join(home, ".codex")
		cachePath := path.Join(codexDir, "models_cache.json")
		return readSafeRegularFile([]string{codexDir}, cachePath, codexSFTPCap)

	case "devin":
		cur := home
		parentDirs := make([]string, 0, 3)
		for _, seg := range []string{".cache", "devin", "cli"} {
			cur = path.Join(cur, seg)
			if err := checkDirNoSymlink(cur); err != nil {
				return nil, err
			}
			parentDirs = append(parentDirs, cur)
		}
		entries, _, err := c.ReadDirLimit(cur, 256)
		if err != nil {
			return nil, err
		}
		var bestName string
		var bestMtime time.Time
		for _, e := range entries {
			name := e.Name()
			if strings.ContainsRune(name, '/') || !(name == "model_configs_v7.bin" || (strings.HasPrefix(name, "model_configs_v7.") && strings.HasSuffix(name, ".bin"))) {
				continue
			}
			if e.Mode()&fs.ModeSymlink != 0 || !e.Mode().IsRegular() || e.Size() <= 0 || e.Size() > devinSFTPCap {
				continue
			}
			if bestName == "" || e.ModTime().After(bestMtime) {
				bestName = name
				bestMtime = e.ModTime()
			}
		}
		if bestName == "" {
			return nil, fs.ErrNotExist
		}
		return readSafeRegularFile(parentDirs, path.Join(cur, bestName), devinSFTPCap)
	}
	return nil, fs.ErrNotExist
}

// refreshAgentModelsViaSFTP reads a CLI's local on-disk model cache file over
// SFTP (no remote command executed) and updates the persistent SQLite cache.
// Supported kinds: codex (~/.codex/models_cache.json) and devin
// (~/.cache/devin/cli/model_configs_v7.*.bin).
func (s *Server) refreshAgentModelsViaSFTP(ctx context.Context, sess *term.Session, kind string) (bool, string, []agentModelChoice) {
	if sess == nil || sess.HostID <= 0 || !agentKindCanSFTPRefresh(kind) {
		return false, "unsupported", nil
	}
	var rawData []byte
	err := s.withSFTP(ctx, sess, convoReadLimit, func(c *sftplite.Client) error {
		b, rerr := readAgentModelsSFTP(c, kind)
		if rerr != nil {
			return rerr
		}
		rawData = b
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false, "not_found", nil
		case errors.Is(err, fs.ErrPermission):
			return false, "permission_denied", nil
		case errors.Is(err, sshx.ErrBusy):
			return false, "ssh_channels_busy", nil
		default:
			return false, "sftp_failed", nil
		}
	}

	switch kind {
	case "codex":
		codexRaw := rawData
		now := time.Now()
		if opts, fetchedAt, ok := parseCodexModelsCache(codexRaw, now); ok {
			if choices := codexChoicesFromOpts(opts); len(choices) > 0 {
				s.noteCodexDiskModels(ctx, sess.HostID, "", "", opts, fetchedAt)
				return true, "", choices
			}
		}
		if opts, fetchedAt, ok := parseCodexModelsCacheLenient(codexRaw); ok {
			if choices := codexChoicesFromOpts(opts); len(choices) > 0 {
				ts := now
				if !fetchedAt.IsZero() && !fetchedAt.After(now) {
					ts = fetchedAt
				}
				if s.store != nil {
					if raw, err := json.Marshal(opts); err == nil {
						_ = s.store.PutModelList(context.WithoutCancel(ctx), codexHostModelStoreKey(sess.HostID), ts.Unix(), raw)
					}
				}
				return true, "", choices
			}
		}
		if len(codexRaw) > 0 && !json.Valid(codexRaw) {
			return false, "parse_failed", nil
		}
		return false, "empty", nil

	case "devin":
		groups, perr := parseDevinModelConfigsBin(ctx, rawData)
		if perr != nil {
			if errors.Is(perr, errDevinModelCacheEmpty) {
				return false, "empty", nil
			}
			return false, "parse_failed", nil
		}
		cat := devinModelCatalog{Groups: groups, Source: "cache"}
		choices := devinChoicesFromCatalog(cat)
		if len(choices) == 0 {
			return false, "empty", nil
		}
		s.storeDevinCatalog(ctx, sess.HostID, cat)
		return true, "", choices
	}
	return false, "unsupported", nil
}

func classifyExecModelRefreshError(err error) string {
	var exitErr *sshx.ExitError
	switch {
	case errors.As(err, &exitErr) && exitErr.Status == 127:
		return "command_not_found"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, sshx.ErrBusy):
		return "ssh_channels_busy"
	case errors.Is(err, errAgyModelsEmpty), errors.Is(err, errOCModelsEmpty):
		return "empty"
	case errors.Is(err, errAgyModelsParseFailed), errors.Is(err, errOCModelsParseFailed), errors.Is(err, errOCProvidersParseFailed):
		return "parse_failed"
	default:
		return "exec_failed"
	}
}

// refreshAgentModelsViaExec refreshes Antigravity or OpenCode model lists by
// reusing the conversation model picker's reviewed remote commands, parsers,
// per-host singleflight, in-memory cache, and SQLite persistence.
func (s *Server) refreshAgentModelsViaExec(ctx context.Context, sess *term.Session, kind string) (bool, string, []agentModelChoice, time.Time) {
	if sess == nil || sess.HostID <= 0 || sess.Client() == nil || !agentKindCanExecRefresh(kind) {
		return false, "unsupported", nil, time.Time{}
	}
	switch kind {
	case "agy":
		groups, cachedAt, updated, recheckErr, err := s.fetchAgyModelsMeta(ctx, sess, true)
		if err != nil {
			return false, classifyExecModelRefreshError(err), nil, time.Time{}
		}
		choices := agyChoicesFromGroups(groups)
		if len(choices) == 0 {
			return false, "empty", nil, time.Time{}
		}
		if !updated {
			errCode := ""
			if recheckErr != nil {
				errCode = classifyExecModelRefreshError(recheckErr)
			}
			return false, errCode, choices, cachedAt
		}
		return true, "", choices, cachedAt

	case "opencode":
		models, provs, err := s.ocFetchModelsFresh(ctx, sess, true)
		if err != nil {
			return false, classifyExecModelRefreshError(err), nil, time.Time{}
		}
		choices := opencodeChoicesFromModels(models, provs)
		if len(choices) == 0 {
			return false, "empty", nil, time.Time{}
		}
		return true, "", choices, time.Now()
	}
	return false, "unsupported", nil, time.Time{}
}

// GET /api/sessions/{id}/agent-models?kind=<kind>[&refresh=1]
// Returns the last cached model options for the session's host and agent kind
// without issuing any SSH command. When refresh=1 is passed:
//   - codex, devin: read the CLI's local on-disk model cache over SFTP only.
//   - opencode, agy: run the reviewed remote model-list command reused from the
//     conversation model switcher (with per-host singleflight and SQLite cache).
func (s *Server) apiAgentModels(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.runningSession(w, r)
	if !ok {
		return
	}
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if !agentKinds[kind] {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid agent kind")
		return
	}
	canRefresh := agentKindCanRefresh(kind)
	wantRefresh := r.URL.Query().Get("refresh") == "1"
	var refreshed bool
	var refreshErr string
	var models []agentModelChoice
	var cachedAt time.Time
	if wantRefresh && canRefresh {
		if agentKindCanSFTPRefresh(kind) {
			refreshed, refreshErr, models = s.refreshAgentModelsViaSFTP(r.Context(), sess, kind)
			if refreshed && len(models) > 0 {
				cachedAt = time.Now()
			}
		} else if agentKindCanExecRefresh(kind) {
			refreshed, refreshErr, models, cachedAt = s.refreshAgentModelsViaExec(r.Context(), sess, kind)
			if refreshed && len(models) > 0 && cachedAt.IsZero() {
				cachedAt = time.Now()
			}
		}
	}
	if len(models) == 0 {
		models, cachedAt = s.cachedAgentModelsWithTime(r.Context(), sess.HostID, kind)
	}
	source := "detected"
	if len(models) == 0 {
		models = fallbackAgentModels(kind)
		if len(models) > 0 {
			source = "fallback"
		} else {
			source = "none"
		}
	}
	res := map[string]any{
		"models":      models,
		"source":      source,
		"can_refresh": canRefresh,
	}
	if source == "detected" && !cachedAt.IsZero() {
		res["cached_at"] = cachedAt.Unix()
		res["stale"] = !refreshed && time.Since(cachedAt) > agentModelStaleAfter
	}
	if wantRefresh {
		res["refreshed"] = refreshed
		if refreshErr != "" {
			res["refresh_error"] = refreshErr
		}
	}
	writeJSON(w, http.StatusOK, res)
}
