package store

import (
	"context"
	"path"
	"strings"
)

// normalizeStoreLaunchDir cleans d and expands a leading "~" using home when
// home is an absolute path, matching web.normalizeLaunchDir so pre-registered
// "~/repo" intents match expanded "/home/user/repo" claims cleanly.
func normalizeStoreLaunchDir(d, home string) string {
	d = strings.TrimSpace(d)
	if d == "" {
		return ""
	}
	home = strings.TrimSpace(home)
	if home != "" && strings.HasPrefix(home, "/") {
		home = path.Clean(home)
	} else {
		home = ""
	}
	switch {
	case d == "~":
		if home != "" {
			return home
		}
		return "~"
	case strings.HasPrefix(d, "~/"):
		clean := path.Clean("/" + d[2:])
		if clean == "/" {
			if home != "" {
				return home
			}
			return "~"
		}
		if home != "" {
			return path.Clean(home + clean)
		}
		return "~" + clean
	case strings.HasPrefix(d, "/"):
		return path.Clean(d)
	default:
		return path.Clean(d)
	}
}

const (
	LaunchStepPending       = "pending"
	LaunchStepInFlight      = "in_flight"
	LaunchStepSucceeded     = "succeeded"
	LaunchStepProvenNotRun  = "proven_not_run"
	LaunchStepUnknown       = "unknown"
	LaunchStepNotApplicable = "not_applicable"
)

// ValidLaunchStep reports whether s is one of the canonical launch step states.
// allowNotApplicable permits "not_applicable" (used for prompt_step when
// has_first_turn is false).
func ValidLaunchStep(s string, allowNotApplicable bool) bool {
	switch s {
	case LaunchStepPending, LaunchStepInFlight, LaunchStepSucceeded, LaunchStepProvenNotRun, LaunchStepUnknown:
		return true
	case LaunchStepNotApplicable:
		return allowNotApplicable
	default:
		return false
	}
}

// AgentLaunchIntent is the persistent zero-secret write-ahead ledger for
// launching a coding agent. It NEVER stores prompt plaintext; only a boolean
// has_first_turn flag and an optional non-reversible SHA-256 digest.
type AgentLaunchIntent struct {
	IntentID     string
	OwnerID      int64
	HostID       int64
	AgentKind    string
	Cwd          string
	MuxKind      string
	MuxSession   string
	PaneID       string
	SessionID    string
	MuxStep      string
	CliStep      string
	PromptStep   string
	HasFirstTurn bool
	PromptSHA256 string
	ErrorCode    string
	CreatedAt    int64
	UpdatedAt    int64
}

// LaunchIntentPatch updates selected fields of an existing agent_launch_intents row.
type LaunchIntentPatch struct {
	MuxKind      *string
	MuxSession   *string
	PaneID       *string
	SessionID    *string
	MuxStep      *string
	CliStep      *string
	PromptStep   *string
	HasFirstTurn *bool
	PromptSHA256 *string
	ErrorCode    *string
}

func (s *Store) GetLaunchIntent(ctx context.Context, ownerID int64, intentID string) (*AgentLaunchIntent, error) {
	row := &AgentLaunchIntent{}
	var hasFirst int
	err := s.db.QueryRowContext(ctx,
		`SELECT intent_id, owner_id, host_id, agent_kind, cwd, mux_kind, mux_session, pane_id, session_id,
		        mux_step, cli_step, prompt_step, has_first_turn, prompt_sha256, error_code, created_at, updated_at
		 FROM agent_launch_intents
		 WHERE owner_id = ? AND intent_id = ?`,
		ownerID, intentID,
	).Scan(
		&row.IntentID, &row.OwnerID, &row.HostID, &row.AgentKind, &row.Cwd,
		&row.MuxKind, &row.MuxSession, &row.PaneID, &row.SessionID,
		&row.MuxStep, &row.CliStep, &row.PromptStep, &hasFirst, &row.PromptSHA256,
		&row.ErrorCode, &row.CreatedAt, &row.UpdatedAt,
	)
	if err != nil {
		return nil, notFound(err)
	}
	row.HasFirstTurn = hasFirst != 0
	return row, nil
}

// CreateLaunchIntent inserts a new write-ahead launch intent if absent.
// If the (owner_id, intent_id) row already exists, created is false and the
// existing persisted row is returned unchanged for idempotency.
func (s *Store) CreateLaunchIntent(ctx context.Context, intent *AgentLaunchIntent) (*AgentLaunchIntent, bool, error) {
	now := s.unix()
	createdAt := intent.CreatedAt
	if createdAt == 0 {
		createdAt = now
	}
	muxStep := intent.MuxStep
	if muxStep == "" {
		muxStep = LaunchStepPending
	}
	cliStep := intent.CliStep
	if cliStep == "" {
		cliStep = LaunchStepPending
	}
	promptStep := intent.PromptStep
	if promptStep == "" {
		if intent.HasFirstTurn {
			promptStep = LaunchStepPending
		} else {
			promptStep = LaunchStepNotApplicable
		}
	}
	hasFirst := 0
	if intent.HasFirstTurn {
		hasFirst = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO agent_launch_intents (
		    intent_id, owner_id, host_id, agent_kind, cwd, mux_kind, mux_session, pane_id, session_id,
		    mux_step, cli_step, prompt_step, has_first_turn, prompt_sha256, error_code, created_at, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		intent.IntentID, intent.OwnerID, intent.HostID, intent.AgentKind, intent.Cwd,
		intent.MuxKind, intent.MuxSession, intent.PaneID, intent.SessionID,
		muxStep, cliStep, promptStep, hasFirst, intent.PromptSHA256, intent.ErrorCode, createdAt, now,
	)
	if err != nil {
		return nil, false, err
	}
	affected, _ := res.RowsAffected()
	saved, err := s.GetLaunchIntent(ctx, intent.OwnerID, intent.IntentID)
	if err != nil {
		return nil, false, err
	}
	return saved, affected > 0, nil
}

// LaunchIntentClaimOutcome reports the atomic claim decision for an
// agent launch intent across concurrent callers and gateway restarts.
type LaunchIntentClaimOutcome string

const (
	LaunchClaimProceed          LaunchIntentClaimOutcome = "proceed"
	LaunchClaimConflict         LaunchIntentClaimOutcome = "conflict"
	LaunchClaimAlreadySucceeded LaunchIntentClaimOutcome = "already_succeeded"
	LaunchClaimUncertain        LaunchIntentClaimOutcome = "uncertain"
)

// ClaimOrInspectLaunchIntent atomically claims (owner_id, intent_id) for
// execution inside a SQLite transaction before any remote mux/CLI write.
//
//   - If absent: inserts the row with mux_step='in_flight', cli_step='in_flight'
//     and returns (LaunchClaimProceed, saved, nil).
//   - If present with mismatched (host_id, agent_kind, cwd): returns
//     (LaunchClaimConflict, existing, nil).
//   - If present and cli_step=='succeeded' (and prompt is not in_flight/unknown/pending):
//     returns (LaunchClaimAlreadySucceeded, existing, nil) so restarts never
//     spawn a second agent.
//   - If any step is 'in_flight' or 'unknown' (or cli_step=='succeeded' with
//     prompt still pending): returns (LaunchClaimUncertain, existing, nil)
//     instead of overwriting back to 'in_flight'.
//   - If prior steps are cleanly 'pending' or 'proven_not_run': atomically
//     transitions mux_step/cli_step to 'in_flight' and returns
//     (LaunchClaimProceed, updated, nil).
func (s *Store) ClaimOrInspectLaunchIntent(ctx context.Context, intent *AgentLaunchIntent, homeDir ...string) (LaunchIntentClaimOutcome, *AgentLaunchIntent, error) {
	home := ""
	if len(homeDir) > 0 {
		home = homeDir[0]
	}
	now := s.unix()
	promptStep := LaunchStepNotApplicable
	hasFirst := 0
	if intent.HasFirstTurn {
		hasFirst = 1
		promptStep = LaunchStepPending
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()

	existing := &AgentLaunchIntent{}
	var existingHasFirst int
	err = tx.QueryRowContext(ctx,
		`SELECT intent_id, owner_id, host_id, agent_kind, cwd, mux_kind, mux_session, pane_id, session_id,
		        mux_step, cli_step, prompt_step, has_first_turn, prompt_sha256, error_code, created_at, updated_at
		 FROM agent_launch_intents
		 WHERE owner_id = ? AND intent_id = ?`,
		intent.OwnerID, intent.IntentID,
	).Scan(
		&existing.IntentID, &existing.OwnerID, &existing.HostID, &existing.AgentKind, &existing.Cwd,
		&existing.MuxKind, &existing.MuxSession, &existing.PaneID, &existing.SessionID,
		&existing.MuxStep, &existing.CliStep, &existing.PromptStep, &existingHasFirst, &existing.PromptSHA256,
		&existing.ErrorCode, &existing.CreatedAt, &existing.UpdatedAt,
	)
	if err != nil {
		if err = notFound(err); err != ErrNotFound {
			return "", nil, err
		}
		createdAt := intent.CreatedAt
		if createdAt == 0 {
			createdAt = now
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO agent_launch_intents (
			    intent_id, owner_id, host_id, agent_kind, cwd, mux_kind, mux_session, pane_id, session_id,
			    mux_step, cli_step, prompt_step, has_first_turn, prompt_sha256, error_code, created_at, updated_at
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
			intent.IntentID, intent.OwnerID, intent.HostID, intent.AgentKind, intent.Cwd,
			intent.MuxKind, intent.MuxSession, intent.PaneID, intent.SessionID,
			LaunchStepInFlight, LaunchStepInFlight, promptStep, hasFirst, intent.PromptSHA256,
			createdAt, now,
		); err != nil {
			return "", nil, err
		}
		if err := tx.Commit(); err != nil {
			return "", nil, err
		}
		saved := *intent
		saved.MuxStep = LaunchStepInFlight
		saved.CliStep = LaunchStepInFlight
		saved.PromptStep = promptStep
		saved.ErrorCode = ""
		saved.CreatedAt = createdAt
		saved.UpdatedAt = now
		return LaunchClaimProceed, &saved, nil
	}

	existing.HasFirstTurn = existingHasFirst != 0

	// Identity check: host_id, agent_kind, and non-empty normalized cwd must match.
	existingCwd := normalizeStoreLaunchDir(existing.Cwd, home)
	incomingCwd := normalizeStoreLaunchDir(intent.Cwd, home)
	if existing.HostID != intent.HostID || existing.AgentKind != intent.AgentKind ||
		(existingCwd != "" && incomingCwd != "" && existingCwd != incomingCwd) {
		return LaunchClaimConflict, existing, nil
	}

	// Already succeeded CLI: never spawn a second agent.
	if existing.CliStep == LaunchStepSucceeded {
		if !existing.HasFirstTurn ||
			existing.PromptStep == LaunchStepSucceeded ||
			existing.PromptStep == LaunchStepNotApplicable ||
			existing.PromptStep == LaunchStepProvenNotRun {
			return LaunchClaimAlreadySucceeded, existing, nil
		}
		return LaunchClaimUncertain, existing, nil
	}

	// Any step in_flight or unknown: refuse re-execution with uncertain lock.
	if existing.MuxStep == LaunchStepInFlight || existing.MuxStep == LaunchStepUnknown ||
		existing.CliStep == LaunchStepInFlight || existing.CliStep == LaunchStepUnknown ||
		(existing.HasFirstTurn && (existing.PromptStep == LaunchStepInFlight || existing.PromptStep == LaunchStepUnknown)) {
		return LaunchClaimUncertain, existing, nil
	}

	// Only proceed when prior steps are cleanly pending or proven_not_run.
	muxRetryable := existing.MuxStep == LaunchStepPending || existing.MuxStep == LaunchStepProvenNotRun || existing.MuxStep == LaunchStepSucceeded
	cliRetryable := existing.CliStep == LaunchStepPending || existing.CliStep == LaunchStepProvenNotRun
	if !muxRetryable || !cliRetryable {
		return LaunchClaimUncertain, existing, nil
	}

	nextMux := LaunchStepInFlight
	if existing.MuxStep == LaunchStepSucceeded {
		nextMux = LaunchStepSucceeded
	}
	nextPrompt := promptStep
	nextHasFirst := hasFirst
	nextSHA := intent.PromptSHA256
	if existing.HasFirstTurn && !intent.HasFirstTurn {
		nextHasFirst = 1
		nextPrompt = LaunchStepPending
	}
	if nextSHA == "" {
		nextSHA = existing.PromptSHA256
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE agent_launch_intents SET
		   cwd = CASE WHEN ? <> '' THEN ? ELSE cwd END,
		   mux_kind = CASE WHEN ? <> '' THEN ? ELSE mux_kind END,
		   mux_session = CASE WHEN ? <> '' THEN ? ELSE mux_session END,
		   session_id = CASE WHEN ? <> '' THEN ? ELSE session_id END,
		   mux_step = ?,
		   cli_step = ?,
		   prompt_step = ?,
		   has_first_turn = ?,
		   prompt_sha256 = CASE WHEN ? <> '' THEN ? ELSE prompt_sha256 END,
		   error_code = '',
		   updated_at = ?
		 WHERE owner_id = ? AND intent_id = ?`,
		intent.Cwd, intent.Cwd,
		intent.MuxKind, intent.MuxKind,
		intent.MuxSession, intent.MuxSession,
		intent.SessionID, intent.SessionID,
		nextMux, LaunchStepInFlight, nextPrompt, nextHasFirst,
		nextSHA, nextSHA,
		now,
		intent.OwnerID, intent.IntentID,
	); err != nil {
		return "", nil, err
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	updated := *existing
	if intent.Cwd != "" {
		updated.Cwd = intent.Cwd
	}
	if intent.MuxKind != "" {
		updated.MuxKind = intent.MuxKind
	}
	if intent.MuxSession != "" {
		updated.MuxSession = intent.MuxSession
	}
	if intent.SessionID != "" {
		updated.SessionID = intent.SessionID
	}
	updated.MuxStep = nextMux
	updated.CliStep = LaunchStepInFlight
	updated.PromptStep = nextPrompt
	updated.HasFirstTurn = nextHasFirst != 0
	updated.PromptSHA256 = nextSHA
	updated.ErrorCode = ""
	updated.UpdatedAt = now
	return LaunchClaimProceed, &updated, nil
}

// UpsertLaunchIntent writes or updates a launch intent row for (owner_id, intent_id).
func (s *Store) UpsertLaunchIntent(ctx context.Context, intent *AgentLaunchIntent) error {
	now := s.unix()
	createdAt := intent.CreatedAt
	if createdAt == 0 {
		createdAt = now
	}
	hasFirst := 0
	if intent.HasFirstTurn {
		hasFirst = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_launch_intents (
		    intent_id, owner_id, host_id, agent_kind, cwd, mux_kind, mux_session, pane_id, session_id,
		    mux_step, cli_step, prompt_step, has_first_turn, prompt_sha256, error_code, created_at, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, intent_id) DO UPDATE SET
		   host_id = excluded.host_id,
		   agent_kind = excluded.agent_kind,
		   cwd = CASE WHEN excluded.cwd <> '' THEN excluded.cwd ELSE agent_launch_intents.cwd END,
		   mux_kind = CASE WHEN excluded.mux_kind <> '' THEN excluded.mux_kind ELSE agent_launch_intents.mux_kind END,
		   mux_session = CASE WHEN excluded.mux_session <> '' THEN excluded.mux_session ELSE agent_launch_intents.mux_session END,
		   pane_id = CASE WHEN excluded.pane_id <> '' THEN excluded.pane_id ELSE agent_launch_intents.pane_id END,
		   session_id = CASE WHEN excluded.session_id <> '' THEN excluded.session_id ELSE agent_launch_intents.session_id END,
		   mux_step = excluded.mux_step,
		   cli_step = excluded.cli_step,
		   prompt_step = excluded.prompt_step,
		   has_first_turn = excluded.has_first_turn,
		   prompt_sha256 = CASE WHEN excluded.prompt_sha256 <> '' THEN excluded.prompt_sha256 ELSE agent_launch_intents.prompt_sha256 END,
		   error_code = excluded.error_code,
		   updated_at = excluded.updated_at`,
		intent.IntentID, intent.OwnerID, intent.HostID, intent.AgentKind, intent.Cwd,
		intent.MuxKind, intent.MuxSession, intent.PaneID, intent.SessionID,
		intent.MuxStep, intent.CliStep, intent.PromptStep, hasFirst, intent.PromptSHA256,
		intent.ErrorCode, createdAt, now,
	)
	if err == nil {
		intent.CreatedAt = createdAt
		intent.UpdatedAt = now
	}
	return err
}

func (s *Store) UpdateLaunchIntent(ctx context.Context, ownerID int64, intentID string, p LaunchIntentPatch) (*AgentLaunchIntent, error) {
	sets := make([]string, 0, 11)
	args := make([]any, 0, 13)
	if p.MuxKind != nil {
		sets = append(sets, "mux_kind = ?")
		args = append(args, *p.MuxKind)
	}
	if p.MuxSession != nil {
		sets = append(sets, "mux_session = ?")
		args = append(args, *p.MuxSession)
	}
	if p.PaneID != nil {
		sets = append(sets, "pane_id = ?")
		args = append(args, *p.PaneID)
	}
	if p.SessionID != nil {
		sets = append(sets, "session_id = ?")
		args = append(args, *p.SessionID)
	}
	if p.MuxStep != nil {
		sets = append(sets, "mux_step = ?")
		args = append(args, *p.MuxStep)
	}
	if p.CliStep != nil {
		sets = append(sets, "cli_step = ?")
		args = append(args, *p.CliStep)
	}
	if p.PromptStep != nil {
		sets = append(sets, "prompt_step = ?")
		args = append(args, *p.PromptStep)
	}
	if p.HasFirstTurn != nil {
		v := 0
		if *p.HasFirstTurn {
			v = 1
		}
		sets = append(sets, "has_first_turn = ?")
		args = append(args, v)
	}
	if p.PromptSHA256 != nil {
		sets = append(sets, "prompt_sha256 = ?")
		args = append(args, *p.PromptSHA256)
	}
	if p.ErrorCode != nil {
		sets = append(sets, "error_code = ?")
		args = append(args, *p.ErrorCode)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, s.unix(), ownerID, intentID)
	res, err := s.db.ExecContext(ctx,
		`UPDATE agent_launch_intents SET `+strings.Join(sets, ", ")+` WHERE owner_id = ? AND intent_id = ?`,
		args...,
	)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.GetLaunchIntent(ctx, ownerID, intentID)
}

func (s *Store) PruneLaunchIntents(ctx context.Context, olderThanUnix int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_launch_intents WHERE updated_at < ?`, olderThanUnix)
	return err
}
