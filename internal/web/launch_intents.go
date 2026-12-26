package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
)

var (
	launchIntentIDRE     = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	launchPromptSHA256RE = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// launchPromptDigest returns a non-reversible, intent-salted SHA-256 hex digest
// for an initial turn when one is present. Plaintext is never persisted.
func launchPromptDigest(intentID, prompt string) string {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(intentID + "\x00" + p))
	return hex.EncodeToString(sum[:])
}

type launchIntentRecovery struct {
	Status            string `json:"status"`
	CanAutoRetry      bool   `json:"can_auto_retry"`
	ReconcilingPrompt bool   `json:"reconciling_prompt"`
	LockResend        bool   `json:"lock_resend"`
}

func evaluateLaunchIntentRecovery(intent *store.AgentLaunchIntent) launchIntentRecovery {
	if intent == nil {
		return launchIntentRecovery{Status: "unknown", LockResend: true}
	}
	mux := intent.MuxStep
	cli := intent.CliStep
	prompt := intent.PromptStep
	hasFirst := intent.HasFirstTurn

	reconcilingPrompt := cli == store.LaunchStepSucceeded &&
		hasFirst &&
		(prompt == store.LaunchStepUnknown || prompt == store.LaunchStepInFlight)

	anyUncertain := mux == store.LaunchStepUnknown ||
		mux == store.LaunchStepInFlight ||
		cli == store.LaunchStepUnknown ||
		cli == store.LaunchStepInFlight ||
		reconcilingPrompt

	canAutoRetry := false
	if !anyUncertain {
		if mux == store.LaunchStepProvenNotRun {
			canAutoRetry = true
		} else if mux == store.LaunchStepSucceeded && cli == store.LaunchStepProvenNotRun {
			if !hasFirst || prompt == store.LaunchStepPending || prompt == store.LaunchStepProvenNotRun || prompt == store.LaunchStepNotApplicable {
				canAutoRetry = true
			}
		}
	}

	status := "pending"
	switch {
	case reconcilingPrompt:
		status = "reconciling"
	case mux == store.LaunchStepUnknown || cli == store.LaunchStepUnknown:
		status = "unknown"
	case mux == store.LaunchStepInFlight || cli == store.LaunchStepInFlight:
		status = "in_flight"
	case canAutoRetry:
		status = "failed_retryable"
	case mux == store.LaunchStepSucceeded && cli == store.LaunchStepSucceeded:
		if !hasFirst || prompt == store.LaunchStepSucceeded || prompt == store.LaunchStepNotApplicable || prompt == store.LaunchStepProvenNotRun {
			status = "succeeded"
		} else {
			status = "pending"
		}
	}

	return launchIntentRecovery{
		Status:            status,
		CanAutoRetry:      canAutoRetry,
		ReconcilingPrompt: reconcilingPrompt,
		LockResend:        anyUncertain,
	}
}

type launchIntentView struct {
	IntentID          string `json:"intent_id"`
	HostID            int64  `json:"host_id"`
	AgentKind         string `json:"agent_kind"`
	Cwd               string `json:"cwd"`
	MuxKind           string `json:"mux_kind"`
	MuxSession        string `json:"mux_session"`
	PaneID            string `json:"pane_id"`
	SessionID         string `json:"session_id"`
	MuxStep           string `json:"mux_step"`
	CliStep           string `json:"cli_step"`
	PromptStep        string `json:"prompt_step"`
	HasFirstTurn      bool   `json:"has_first_turn"`
	PromptSHA256      string `json:"prompt_sha256,omitempty"`
	ErrorCode         string `json:"error_code,omitempty"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
	Status            string `json:"status"`
	CanAutoRetry      bool   `json:"can_auto_retry"`
	ReconcilingPrompt bool   `json:"reconciling_prompt"`
	LockResend        bool   `json:"lock_resend"`
}

func makeLaunchIntentView(intent *store.AgentLaunchIntent) launchIntentView {
	rec := evaluateLaunchIntentRecovery(intent)
	return launchIntentView{
		IntentID:          intent.IntentID,
		HostID:            intent.HostID,
		AgentKind:         intent.AgentKind,
		Cwd:               intent.Cwd,
		MuxKind:           intent.MuxKind,
		MuxSession:        intent.MuxSession,
		PaneID:            intent.PaneID,
		SessionID:         intent.SessionID,
		MuxStep:           intent.MuxStep,
		CliStep:           intent.CliStep,
		PromptStep:        intent.PromptStep,
		HasFirstTurn:      intent.HasFirstTurn,
		PromptSHA256:      intent.PromptSHA256,
		ErrorCode:         intent.ErrorCode,
		CreatedAt:         intent.CreatedAt,
		UpdatedAt:         intent.UpdatedAt,
		Status:            rec.Status,
		CanAutoRetry:      rec.CanAutoRetry,
		ReconcilingPrompt: rec.ReconcilingPrompt,
		LockResend:        rec.LockResend,
	}
}

// POST /api/launch-intents
// Write-ahead creates a zero-secret launch intent record before any remote write.
func (s *Server) apiCreateLaunchIntent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		IntentID     string `json:"intent_id"`
		HostID       int64  `json:"host_id"`
		AgentKind    string `json:"agent_kind"`
		Cwd          string `json:"cwd"`
		MuxKind      string `json:"mux_kind"`
		MuxSession   string `json:"mux_session"`
		SessionID    string `json:"session_id"`
		HasFirstTurn bool   `json:"has_first_turn"`
		PromptSHA256 string `json:"prompt_sha256"`
		Prompt       string `json:"prompt"` // explicitly rejected so prompt plaintext is never accepted here
	}
	if err := readJSON(r, &b); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if b.Prompt != "" {
		writeError(w, http.StatusBadRequest, "prompt_not_allowed", "launch intents must not contain prompt plaintext")
		return
	}
	if b.AgentKind == "pi" {
		writeError(w, http.StatusConflict, "read_only_agent", "pi is read-only here; start or resume it in the terminal")
		return
	}
	if !launchIntentIDRE.MatchString(b.IntentID) || b.HostID <= 0 || !agentKinds[b.AgentKind] {
		writeError(w, http.StatusBadRequest, "bad_request", "intent_id, host_id and valid agent_kind are required")
		return
	}
	if b.MuxKind != "" && b.MuxKind != "herdr" && b.MuxKind != "tmux" {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid mux_kind")
		return
	}
	if len(b.Cwd) > maxAgentDir {
		writeError(w, http.StatusBadRequest, "bad_folder", "directory path is too long")
		return
	}
	shaHex := strings.ToLower(strings.TrimSpace(b.PromptSHA256))
	if shaHex != "" && !launchPromptSHA256RE.MatchString(shaHex) {
		writeError(w, http.StatusBadRequest, "bad_request", "prompt_sha256 must be 64 hex characters")
		return
	}
	u := currentUser(r)
	if _, err := s.store.Host(r.Context(), u.ID, b.HostID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "host not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load host")
		return
	}
	promptStep := store.LaunchStepNotApplicable
	if b.HasFirstTurn {
		promptStep = store.LaunchStepPending
	}
	saved, created, err := s.store.CreateLaunchIntent(r.Context(), &store.AgentLaunchIntent{
		IntentID:     b.IntentID,
		OwnerID:      u.ID,
		HostID:       b.HostID,
		AgentKind:    b.AgentKind,
		Cwd:          strings.TrimSpace(b.Cwd),
		MuxKind:      b.MuxKind,
		MuxSession:   strings.TrimSpace(b.MuxSession),
		SessionID:    strings.TrimSpace(b.SessionID),
		MuxStep:      store.LaunchStepPending,
		CliStep:      store.LaunchStepPending,
		PromptStep:   promptStep,
		HasFirstTurn: b.HasFirstTurn,
		PromptSHA256: shaHex,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to persist launch intent")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, makeLaunchIntentView(saved))
}

// GET /api/launch-intents/{id}
// Reconciles a persisted launch intent against live HostObserver / terminal
// sessions and conversation logs so the browser knows whether auto-retry is
// safe or prompt resend must remain locked while confirming delivery.
func (s *Server) apiGetLaunchIntent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !launchIntentIDRE.MatchString(id) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid intent id")
		return
	}
	u := currentUser(r)
	intent, err := s.store.GetLaunchIntent(r.Context(), u.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "launch intent not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load launch intent")
		return
	}
	reconciled := s.reconcileLaunchIntent(r.Context(), u.ID, intent)
	writeJSON(w, http.StatusOK, makeLaunchIntentView(reconciled))
}

type launchMetaAgent struct {
	PaneID string `json:"pane_id"`
	Agent  string `json:"agent"`
	Cwd    string `json:"cwd"`
}

type launchMetaWorkspace struct {
	Agents []launchMetaAgent `json:"agents"`
}

type launchMetaSummary struct {
	T          string                `json:"t"`
	Lost       bool                  `json:"lost"`
	Workspaces []launchMetaWorkspace `json:"workspaces"`
}

func matchIntentInSessionInfos(intent *store.AgentLaunchIntent, infos []term.Info) (sessionID, muxKind, muxSession, paneID string, matched bool) {
	if intent == nil {
		return "", "", "", "", false
	}
	wantCwd := normalizeLaunchDir(intent.Cwd, "")
	for _, info := range infos {
		if info.HostID != intent.HostID || info.Ephemeral {
			continue
		}
		if info.State != term.StateRunning && info.State != term.StateReconnecting {
			continue
		}
		if intent.SessionID != "" && info.ID != intent.SessionID {
			// If session_id was recorded as an attached session, still allow observed
			// match on the same host when mux_session + pane_id match.
			if intent.MuxSession == "" || info.MuxSession != intent.MuxSession {
				continue
			}
		}
		if len(info.Meta) == 0 {
			continue
		}
		var meta launchMetaSummary
		if err := json.Unmarshal(info.Meta, &meta); err != nil || meta.Lost {
			continue
		}
		for _, ws := range meta.Workspaces {
			for _, ag := range ws.Agents {
				if intent.PaneID != "" {
					if ag.PaneID != intent.PaneID {
						continue
					}
					if intent.AgentKind != "" && ag.Agent != "" && !strings.EqualFold(ag.Agent, intent.AgentKind) {
						continue
					}
					return info.ID, info.Persistence, info.MuxSession, ag.PaneID, true
				}
				if intent.AgentKind != "" && !strings.EqualFold(ag.Agent, intent.AgentKind) {
					continue
				}
				if intent.MuxSession != "" && info.MuxSession != "" && info.MuxSession != intent.MuxSession {
					continue
				}
				if wantCwd != "" && ag.Cwd != "" && normalizeLaunchDir(ag.Cwd, "") != wantCwd {
					continue
				}
				return info.ID, info.Persistence, info.MuxSession, ag.PaneID, true
			}
		}
	}
	return "", "", "", "", false
}

func (s *Server) convoHasConfirmedUserTurn(sessionID, paneID string) bool {
	if sessionID == "" {
		return false
	}
	key := sessionID + "\x00" + paneID
	s.convos.mu.Lock()
	st := s.convos.m[key]
	s.convos.mu.Unlock()
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.parser == nil {
		return false
	}
	for _, e := range st.parser.Since(0) {
		if e.Role == "user" && !e.Gone && len(e.Parts) > 0 {
			return true
		}
	}
	return false
}

func (s *Server) reconcileLaunchIntent(ctx context.Context, ownerID int64, intent *store.AgentLaunchIntent) *store.AgentLaunchIntent {
	if intent == nil {
		return nil
	}
	needLiveCheck := intent.MuxStep == store.LaunchStepInFlight ||
		intent.MuxStep == store.LaunchStepUnknown ||
		intent.CliStep == store.LaunchStepInFlight ||
		intent.CliStep == store.LaunchStepUnknown ||
		(intent.HasFirstTurn && (intent.PromptStep == store.LaunchStepUnknown || intent.PromptStep == store.LaunchStepInFlight))
	if !needLiveCheck {
		return intent
	}
	var infos []term.Info
	if s.terms != nil {
		infos = append(infos, s.terms.List(ownerID)...)
	}
	if s.observer != nil {
		infos = append(infos, s.observer.ListObservedInfos(ownerID)...)
	}
	sid, muxKind, muxSession, paneID, matched := matchIntentInSessionInfos(intent, infos)
	patch := store.LaunchIntentPatch{}
	changed := false
	if matched {
		if intent.MuxStep == store.LaunchStepInFlight || intent.MuxStep == store.LaunchStepUnknown {
			v := store.LaunchStepSucceeded
			patch.MuxStep = &v
			changed = true
		}
		if intent.CliStep == store.LaunchStepInFlight || intent.CliStep == store.LaunchStepUnknown {
			v := store.LaunchStepSucceeded
			patch.CliStep = &v
			changed = true
		}
		if sid != "" && intent.SessionID == "" {
			patch.SessionID = &sid
			changed = true
		}
		if muxKind != "" && intent.MuxKind == "" {
			patch.MuxKind = &muxKind
			changed = true
		}
		if muxSession != "" && intent.MuxSession == "" {
			patch.MuxSession = &muxSession
			changed = true
		}
		if paneID != "" && intent.PaneID == "" {
			patch.PaneID = &paneID
			changed = true
		}
	}
	effSid := intent.SessionID
	if sid != "" {
		effSid = sid
	}
	effPane := intent.PaneID
	if paneID != "" {
		effPane = paneID
	}
	effCliSucceeded := intent.CliStep == store.LaunchStepSucceeded || (patch.CliStep != nil && *patch.CliStep == store.LaunchStepSucceeded)
	if effCliSucceeded && intent.HasFirstTurn && (intent.PromptStep == store.LaunchStepUnknown || intent.PromptStep == store.LaunchStepInFlight) {
		if s.convoHasConfirmedUserTurn(effSid, effPane) {
			v := store.LaunchStepSucceeded
			patch.PromptStep = &v
			changed = true
		}
	}
	if !changed {
		return intent
	}
	updated, err := s.store.UpdateLaunchIntent(ctx, ownerID, intent.IntentID, patch)
	if err != nil || updated == nil {
		return intent
	}
	return updated
}

// recordNewAgentIntentBegin writes the write-ahead in_flight intent row before
// any remote mux/CLI step runs. Prompt plaintext is NEVER persisted.
func (s *Server) recordNewAgentIntentBegin(ctx context.Context, ownerID int64, sess *term.Session, intentID, kind, dir, prompt string) {
	if intentID == "" || sess == nil || !launchIntentIDRE.MatchString(intentID) {
		return
	}
	hasFirst := strings.TrimSpace(prompt) != ""
	promptStep := store.LaunchStepNotApplicable
	if hasFirst {
		promptStep = store.LaunchStepPending
	}
	_ = s.store.UpsertLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     intentID,
		OwnerID:      ownerID,
		HostID:       sess.HostID,
		AgentKind:    kind,
		Cwd:          dir,
		MuxKind:      sess.CurrentPersistence(),
		MuxSession:   sess.CurrentTmuxSession(),
		SessionID:    sess.ID,
		MuxStep:      store.LaunchStepInFlight,
		CliStep:      store.LaunchStepInFlight,
		PromptStep:   promptStep,
		HasFirstTurn: hasFirst,
		PromptSHA256: launchPromptDigest(intentID, prompt),
	})
}

// recordNewAgentIntentFinish updates the persisted intent row based on the
// exact outcome of apiNewAgent without ever writing prompt plaintext.
func (s *Server) recordNewAgentIntentFinish(ctx context.Context, ownerID int64, sess *term.Session, intentID string, run *newAgentRun, status int, respBody []byte, hasFirstTurn bool) {
	if intentID == "" || sess == nil || !launchIntentIDRE.MatchString(intentID) {
		return
	}
	var parsed map[string]any
	_ = json.Unmarshal(respBody, &parsed)

	muxStep := store.LaunchStepUnknown
	cliStep := store.LaunchStepUnknown
	promptStep := store.LaunchStepNotApplicable
	if hasFirstTurn {
		promptStep = store.LaunchStepUnknown
	}
	errCode := ""
	paneID := ""
	muxSess := sess.CurrentTmuxSession()

	if parsed != nil {
		if p, ok := parsed["pane"].(string); ok && p != "" {
			paneID = p
		}
		if tname, ok := parsed["tmux"].(string); ok && tname != "" {
			muxSess = tname
		}
		if eobj, ok := parsed["error"].(map[string]any); ok {
			if c, ok := eobj["code"].(string); ok {
				errCode = c
			}
		}
	}

	s.newAgents.mu.Lock()
	paneAttempted := run != nil && run.paneAttempted
	definiteFail := run != nil && run.definiteFail
	unconfirmed := run != nil && run.unconfirmed
	stage := ""
	if run != nil {
		stage = run.stage
		if paneID == "" && run.pane != "" {
			paneID = run.pane
		}
	}
	s.newAgents.mu.Unlock()

	if status == http.StatusOK && !unconfirmed {
		muxStep = store.LaunchStepSucceeded
		cliStep = store.LaunchStepSucceeded
		if hasFirstTurn {
			if ps, ok := parsed["prompt_sent"].(bool); ok {
				if ps {
					promptStep = store.LaunchStepSucceeded
				} else {
					promptStep = store.LaunchStepProvenNotRun
				}
			} else {
				promptStep = store.LaunchStepUnknown
			}
		}
	} else if !paneAttempted || (definiteFail && (stage == "tmux_create" || stage == "create_workspace" || stage == "create_worktree" || stage == "split_pane")) {
		muxStep = store.LaunchStepProvenNotRun
		cliStep = store.LaunchStepProvenNotRun
		if hasFirstTurn {
			promptStep = store.LaunchStepProvenNotRun
		}
	} else if definiteFail {
		muxStep = store.LaunchStepSucceeded
		cliStep = store.LaunchStepProvenNotRun
		if hasFirstTurn {
			promptStep = store.LaunchStepProvenNotRun
		}
	}

	patch := store.LaunchIntentPatch{
		MuxStep:    &muxStep,
		CliStep:    &cliStep,
		PromptStep: &promptStep,
		ErrorCode:  &errCode,
	}
	if paneID != "" {
		patch.PaneID = &paneID
	}
	if muxSess != "" {
		patch.MuxSession = &muxSess
	}
	_, _ = s.store.UpdateLaunchIntent(ctx, ownerID, intentID, patch)
}
