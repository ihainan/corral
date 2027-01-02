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

	"github.com/ihainan/corral/internal/convo"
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
		MuxStep      string `json:"mux_step"`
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
	muxStep := strings.TrimSpace(b.MuxStep)
	if muxStep == "failed_not_run" {
		muxStep = store.LaunchStepProvenNotRun
	}
	if muxStep != "" && !store.ValidLaunchStep(muxStep, false) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid mux_step")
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
	initMuxStep := store.LaunchStepPending
	if muxStep != "" {
		initMuxStep = muxStep
	}
	promptStep := store.LaunchStepNotApplicable
	if b.HasFirstTurn {
		promptStep = store.LaunchStepPending
	}
	reqCwd := strings.TrimSpace(b.Cwd)
	reqMuxSession := strings.TrimSpace(b.MuxSession)
	reqSessionID := strings.TrimSpace(b.SessionID)
	saved, created, err := s.store.CreateLaunchIntent(r.Context(), &store.AgentLaunchIntent{
		IntentID:     b.IntentID,
		OwnerID:      u.ID,
		HostID:       b.HostID,
		AgentKind:    b.AgentKind,
		Cwd:          reqCwd,
		MuxKind:      b.MuxKind,
		MuxSession:   reqMuxSession,
		SessionID:    reqSessionID,
		MuxStep:      initMuxStep,
		CliStep:      store.LaunchStepPending,
		PromptStep:   promptStep,
		HasFirstTurn: b.HasFirstTurn,
		PromptSHA256: shaHex,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to persist launch intent")
		return
	}
	if !created {
		home := ""
		if reqSessionID != "" {
			home = s.newAgents.homeOf(reqSessionID)
		} else if saved.SessionID != "" {
			home = s.newAgents.homeOf(saved.SessionID)
		}
		cwdCompat := saved.Cwd == "" || reqCwd == "" || normalizeLaunchDir(saved.Cwd, home) == normalizeLaunchDir(reqCwd, home)
		if saved.HostID == b.HostID && saved.AgentKind == b.AgentKind && cwdCompat && saved.CliStep == store.LaunchStepPending {
			var patch store.LaunchIntentPatch
			changed := false
			if muxStep != "" && !(saved.MuxStep == store.LaunchStepSucceeded && (muxStep == store.LaunchStepPending || muxStep == store.LaunchStepInFlight)) && saved.MuxStep != muxStep {
				v := muxStep
				patch.MuxStep = &v
				changed = true
			}
			if reqSessionID != "" && saved.SessionID != reqSessionID {
				v := reqSessionID
				patch.SessionID = &v
				changed = true
			}
			if reqMuxSession != "" && saved.MuxSession != reqMuxSession {
				v := reqMuxSession
				patch.MuxSession = &v
				changed = true
			}
			if b.MuxKind != "" && saved.MuxKind != b.MuxKind {
				v := b.MuxKind
				patch.MuxKind = &v
				changed = true
			}
			if changed {
				updated, uerr := s.store.UpdateLaunchIntent(r.Context(), u.ID, b.IntentID, patch)
				if uerr != nil {
					writeError(w, http.StatusInternalServerError, "store_error", "failed to update launch intent")
					return
				}
				if updated != nil {
					saved = updated
				}
			}
		}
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
	PaneID    string `json:"pane_id"`
	Agent     string `json:"agent"`
	Cwd       string `json:"cwd"`
	CreatedAt int64  `json:"created_at"`
	Since     int64  `json:"since"`
}

type launchMetaWorkspace struct {
	Agents []launchMetaAgent `json:"agents"`
}

type launchMetaSummary struct {
	T          string                `json:"t"`
	Session    string                `json:"session"`
	SocketPath string                `json:"socket_path"`
	Lost       bool                  `json:"lost"`
	Workspaces []launchMetaWorkspace `json:"workspaces"`
}

func launchAgentStartUnixSec(ag launchMetaAgent) int64 {
	ts := ag.CreatedAt
	if ts <= 0 {
		return 0
	}
	if ts > 1_000_000_000_000 {
		ts /= 1000
	}
	return ts
}

func launchMuxSessionMatches(persistence, wantMuxSession, infoMuxSession, metaSession string) bool {
	if wantMuxSession == "" {
		return true
	}
	if infoMuxSession == wantMuxSession || metaSession == wantMuxSession {
		return true
	}
	if persistence == store.PersistHerdr {
		wn := normalizeHerdrSessionName(wantMuxSession)
		if (infoMuxSession != "" && normalizeHerdrSessionName(infoMuxSession) == wn) ||
			(metaSession != "" && normalizeHerdrSessionName(metaSession) == wn) {
			return true
		}
	}
	return false
}

// matchIntentInSessionInfos strictly reconciles a persisted launch intent
// against live/observed sessions. It NEVER matches an arbitrary pre-existing
// conversation merely by (cwd, agent_kind):
//   - If intent.PaneID is recorded: matches ONLY when pane_id matches
//     intent.PaneID (plus host_id and any recorded mux/agent constraints).
//   - If intent.PaneID is empty: matches ONLY when (mux_kind, mux_session)
//     matches AND the candidate agent's start timestamp is >= intent.CreatedAt - 2
//     AND exactly one unambiguous candidate matches (multiple -> keep unknown).
func matchIntentInSessionInfos(intent *store.AgentLaunchIntent, infos []term.Info) (sessionID, muxKind, muxSession, paneID string, matched bool) {
	if intent == nil {
		return "", "", "", "", false
	}
	type candidate struct {
		sessionID  string
		muxKind    string
		muxSession string
		paneID     string
	}
	wantCwd := normalizeLaunchDir(intent.Cwd, "")
	var matches []candidate
	for _, info := range infos {
		if info.HostID != intent.HostID || info.Ephemeral {
			continue
		}
		if info.State != term.StateRunning && info.State != term.StateReconnecting {
			continue
		}
		if intent.MuxKind != "" && info.Persistence != "" && info.Persistence != intent.MuxKind {
			continue
		}
		if len(info.Meta) == 0 {
			continue
		}
		var meta launchMetaSummary
		if err := json.Unmarshal(info.Meta, &meta); err != nil || meta.Lost {
			continue
		}
		if intent.MuxKind != "" && info.Persistence == "" && meta.T != "" && meta.T != intent.MuxKind {
			continue
		}
		if intent.MuxSession != "" && !launchMuxSessionMatches(info.Persistence, intent.MuxSession, info.MuxSession, meta.Session) {
			continue
		}
		if intent.SessionID != "" && info.ID != intent.SessionID {
			if intent.MuxSession == "" || intent.MuxKind == "" || info.Persistence != intent.MuxKind || !launchMuxSessionMatches(info.Persistence, intent.MuxSession, info.MuxSession, meta.Session) {
				continue
			}
		}
		for _, ws := range meta.Workspaces {
			for _, ag := range ws.Agents {
				if ag.PaneID == "" {
					continue
				}
				if intent.PaneID != "" {
					if ag.PaneID != intent.PaneID {
						continue
					}
					if intent.MuxKind != "" && info.Persistence != intent.MuxKind {
						continue
					}
					if intent.MuxSession != "" {
						if !launchMuxSessionMatches(info.Persistence, intent.MuxSession, info.MuxSession, meta.Session) {
							continue
						}
					} else if intent.SessionID == "" || info.ID != intent.SessionID {
						continue
					}
					if intent.AgentKind != "" && ag.Agent != "" && !strings.EqualFold(ag.Agent, intent.AgentKind) {
						continue
					}
					if startSec := launchAgentStartUnixSec(ag); startSec > 0 && intent.CreatedAt > 0 && startSec < intent.CreatedAt-30 {
						continue
					}
					matches = append(matches, candidate{
						sessionID:  info.ID,
						muxKind:    info.Persistence,
						muxSession: info.MuxSession,
						paneID:     ag.PaneID,
					})
					continue
				}
				// Without a recorded pane_id, require explicit (mux_kind, mux_session)
				// identity AND a candidate start timestamp >= intent.CreatedAt - 2.
				if intent.MuxKind == "" || intent.MuxSession == "" {
					continue
				}
				if info.Persistence != intent.MuxKind || !launchMuxSessionMatches(info.Persistence, intent.MuxSession, info.MuxSession, meta.Session) {
					continue
				}
				if intent.AgentKind != "" && !strings.EqualFold(ag.Agent, intent.AgentKind) {
					continue
				}
				if wantCwd != "" && (ag.Cwd == "" || normalizeLaunchDir(ag.Cwd, "") != wantCwd) {
					continue
				}
				startSec := launchAgentStartUnixSec(ag)
				if startSec <= 0 || intent.CreatedAt <= 0 || startSec < intent.CreatedAt-2 {
					continue
				}
				matches = append(matches, candidate{
					sessionID:  info.ID,
					muxKind:    info.Persistence,
					muxSession: info.MuxSession,
					paneID:     ag.PaneID,
				})
			}
		}
	}
	if len(matches) != 1 {
		return "", "", "", "", false
	}
	m := matches[0]
	return m.sessionID, m.muxKind, m.muxSession, m.paneID, true
}

func (s *Server) convoHasConfirmedUserTurn(sessionID, paneID, intentID, wantSHA256 string) bool {
	if sessionID == "" || intentID == "" || wantSHA256 == "" {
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
		if e.Role != convo.RoleUser || e.Gone || len(e.Parts) == 0 {
			continue
		}
		var texts []string
		for _, p := range e.Parts {
			if p.Kind != convo.KindText || strings.TrimSpace(p.Text) == "" {
				continue
			}
			if launchPromptDigest(intentID, p.Text) == wantSHA256 {
				return true
			}
			texts = append(texts, p.Text)
		}
		if len(texts) > 1 {
			if launchPromptDigest(intentID, strings.Join(texts, "\n")) == wantSHA256 ||
				launchPromptDigest(intentID, strings.Join(texts, "")) == wantSHA256 {
				return true
			}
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
	if effCliSucceeded && intent.HasFirstTurn && intent.PromptSHA256 != "" && (intent.PromptStep == store.LaunchStepUnknown || intent.PromptStep == store.LaunchStepInFlight) {
		if s.convoHasConfirmedUserTurn(effSid, effPane, intent.IntentID, intent.PromptSHA256) {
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

// claimNewAgentIntent atomically claims (ownerID, intentID) in SQLite BEFORE
// any remote mux/CLI write runs. Prompt plaintext is NEVER persisted.
func (s *Server) claimNewAgentIntent(ctx context.Context, ownerID int64, sess *term.Session, intentID, kind, dir, home, prompt string) (store.LaunchIntentClaimOutcome, *store.AgentLaunchIntent, error) {
	if intentID == "" || sess == nil || !launchIntentIDRE.MatchString(intentID) {
		return store.LaunchClaimProceed, nil, nil
	}
	if home == "" && dir != "" {
		if existing, err := s.store.GetLaunchIntent(ctx, ownerID, intentID); err == nil && existing != nil && existing.Cwd != "" {
			if (strings.HasPrefix(existing.Cwd, "~") && strings.HasPrefix(dir, "/")) ||
				(strings.HasPrefix(existing.Cwd, "/") && strings.HasPrefix(dir, "~")) {
				home = s.resolveSessionHome(ctx, sess)
			}
		}
	}
	normDir := normalizeLaunchDir(dir, home)
	hasFirst := strings.TrimSpace(prompt) != ""
	muxSess := sess.CurrentMuxSession()
	if muxSess == "" && sess.CurrentPersistence() == store.PersistHerdr {
		muxSess = "default"
	}
	return s.store.ClaimOrInspectLaunchIntent(ctx, &store.AgentLaunchIntent{
		IntentID:     intentID,
		OwnerID:      ownerID,
		HostID:       sess.HostID,
		AgentKind:    kind,
		Cwd:          normDir,
		MuxKind:      sess.CurrentPersistence(),
		MuxSession:   muxSess,
		SessionID:    sess.ID,
		HasFirstTurn: hasFirst,
		PromptSHA256: launchPromptDigest(intentID, prompt),
	}, home)
}

// revertClaimedNewAgentIntent resets a freshly claimed intent back to
// proven_not_run when execution is aborted locally before any remote write
// (e.g., in-memory session busy or recent_uncertain duplicate guard).
func (s *Server) revertClaimedNewAgentIntent(ctx context.Context, ownerID int64, intentID, errCode string, hasFirstTurn, muxAlreadySucceeded bool) {
	if intentID == "" || s.store == nil || !launchIntentIDRE.MatchString(intentID) {
		return
	}
	notRun := store.LaunchStepProvenNotRun
	muxStep := notRun
	if muxAlreadySucceeded {
		muxStep = store.LaunchStepSucceeded
	}
	promptStep := store.LaunchStepNotApplicable
	if hasFirstTurn {
		promptStep = store.LaunchStepProvenNotRun
	}
	_, _ = s.store.UpdateLaunchIntent(ctx, ownerID, intentID, store.LaunchIntentPatch{
		MuxStep:    &muxStep,
		CliStep:    &notRun,
		PromptStep: &promptStep,
		ErrorCode:  &errCode,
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
	muxSess := sess.CurrentMuxSession()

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
	var promptRes promptDeliveryResult
	promptRecorded := false
	if run != nil {
		stage = run.stage
		promptRes = run.promptResult
		promptRecorded = run.promptRecorded
		if paneID == "" && run.pane != "" {
			paneID = run.pane
		}
	}
	s.newAgents.mu.Unlock()

	if status == http.StatusOK && !unconfirmed {
		muxStep = store.LaunchStepSucceeded
		cliStep = store.LaunchStepSucceeded
		if hasFirstTurn {
			switch {
			case promptRecorded:
				switch promptRes {
				case promptSucceeded:
					promptStep = store.LaunchStepSucceeded
				case promptNotRun:
					promptStep = store.LaunchStepProvenNotRun
				default:
					promptStep = store.LaunchStepUnknown
				}
			case parsed != nil:
				if pu, ok := parsed["prompt_unknown"].(bool); ok && pu {
					promptStep = store.LaunchStepUnknown
				} else if ps, ok := parsed["prompt_sent"].(bool); ok {
					if ps {
						promptStep = store.LaunchStepSucceeded
					} else {
						promptStep = store.LaunchStepProvenNotRun
					}
				} else {
					promptStep = store.LaunchStepUnknown
				}
			default:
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
