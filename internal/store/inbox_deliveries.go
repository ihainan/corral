package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/ihainan/corral/internal/convo"
)

const (
	InboxDeliveryStatePending = "pending"
	InboxDeliveryStateSnoozed = "snoozed"
	InboxDeliveryStateDone    = "done"

	InboxOutcomeDone         = "done"
	InboxOutcomeFailed       = "failed"
	InboxOutcomeRateLimit    = "rate_limit"
	InboxOutcomeAbnormalExit = "abnormal_exit"

	InboxDeliveryDoneRetentionMs    = int64(14 * 24 * 60 * 60 * 1000)
	InboxDeliveryDoneMaxKeep        = 200
	InboxDeliveryUndoGraceMs        = int64(60 * 1000) // 60s grace window so 5s Undo can restore >200 batch done items
	InboxDeliveryEventRetentionMs   = int64(30 * 24 * 60 * 60 * 1000)
	InboxDeliveryEventMaxKeep       = 4000
	InboxDeliveryRecentDefaultLimit = 100
	InboxDeliveryRecentMaxLimit     = 200
)

// InboxDelivery is one bounded per-turn outcome item stored in inbox_deliveries.
type InboxDelivery struct {
	ID           int64  `json:"id"`
	HostID       int64  `json:"host_id"`
	HostName     string `json:"host_name"`
	Server       string `json:"server"`
	Pane         string `json:"pane"`
	EventKey     string `json:"event_key"`
	TurnMark     string `json:"turn_mark"`
	AgentSession string `json:"agent_session"`
	InstanceID   string `json:"instance_id"`
	AgentKind    string `json:"agent_kind"`
	SourceLabel  string `json:"source_label"`
	Title        string `json:"title"`
	Cwd          string `json:"cwd"`
	Branch       string `json:"branch"`
	Summary      string `json:"summary"`
	OutcomeKind  string `json:"outcome_kind"`
	FilesChanged *int   `json:"files_changed"`
	LinesAdded   *int   `json:"lines_added"`
	LinesRemoved *int   `json:"lines_removed"`
	CreatedAt    int64  `json:"created_at"`
	ReadAt       int64  `json:"read_at"`
	State        string `json:"state"`
	SnoozedUntil int64  `json:"snoozed_until"`
	DoneAt       int64  `json:"done_at"`
	Version      int64  `json:"version"`
}

// InboxDeliveryCounts reports exact user-wide counts across inbox_deliveries.
type InboxDeliveryCounts struct {
	PendingDeliveries int `json:"pending_deliveries"`
	SnoozedDeliveries int `json:"snoozed_deliveries"`
	RecentDone        int `json:"recent_done"`
}

// InboxDeliveryWatermark tracks persistent deduplication and first-seen baselines
// per (owner_id, host_id, scope_key).
type InboxDeliveryWatermark struct {
	OwnerID      int64
	HostID       int64
	ScopeKey     string
	LastEventKey string
	LastStatus   string
	Seq          int64
	UpdatedAt    int64
}

// InboxDeliveryUpdateItem specifies one delivery row, its optimistic-lock
// expected version, and optional exact-restore target fields (for action="restore").
type InboxDeliveryUpdateItem struct {
	ID                  int64  `json:"id"`
	ExpectedVersion     int64  `json:"expected_version"`
	RestoreState        string `json:"restore_state,omitempty"`
	RestoreSnoozedUntil *int64 `json:"restore_snoozed_until,omitempty"`
	RestoreReadAt       *int64 `json:"restore_read_at,omitempty"`
}

// InboxDeliveryUpdated describes one successfully mutated delivery row so clients
// can perform exact Undo rollback.
type InboxDeliveryUpdated struct {
	ID               int64  `json:"id"`
	PrevState        string `json:"prev_state"`
	PrevSnoozedUntil int64  `json:"prev_snoozed_until"`
	PrevReadAt       int64  `json:"prev_read_at"`
	Version          int64  `json:"version"`
}

// InboxDeliveryUpdateInput carries parameters for updating a batch of
// deliveries with optional atomic all-or-nothing rollback and outcome guards.
type InboxDeliveryUpdateInput struct {
	Action            string                    `json:"action"`
	Items             []InboxDeliveryUpdateItem `json:"items"`
	SnoozedUntilMs    int64                     `json:"snoozed_until_ms,omitempty"`
	NowMs             int64                     `json:"now_ms,omitempty"`
	OnlyOutcomeDone   bool                      `json:"only_outcome_done,omitempty"`
	Atomic            bool                      `json:"atomic,omitempty"`
	HasSkippedBlocked bool                      `json:"-"`
}

// InboxDeliveryUpdateResult aggregates the outcomes of UpdateUserInboxDeliveries.
type InboxDeliveryUpdateResult struct {
	Updated         []InboxDeliveryUpdated
	UpdatedRecords  []InboxDelivery
	SkippedConflict []int64
	SkippedNotFound []int64
}

// InboxDeliveryRecordInput carries normalized turn-outcome metadata for idempotent
// recording into inbox_deliveries + inbox_delivery_watermarks + inbox_delivery_events.
type InboxDeliveryRecordInput struct {
	HostID                      int64
	ScopeKey                    string
	EventKey                    string
	EventKeyPrefix              string
	Status                      string
	AllowBaselineCreate         bool
	RequireTransitionFromActive bool
	MergeInstanceExit           bool
	Delivery                    InboxDelivery
	NowMs                       int64
}

// InboxDeliveryRecordResult summarizes what RecordInboxDelivery did.
type InboxDeliveryRecordResult struct {
	ID                    int64
	EventKey              string
	TurnMark              string
	Created               bool
	Enriched              bool
	SuppressedByWatermark bool
	WokeSnoozed           bool
}

func scanInboxDelivery(row interface{ Scan(...any) error }, withHostName bool) (InboxDelivery, error) {
	var d InboxDelivery
	var filesChanged, linesAdded, linesRemoved sql.NullInt64
	var err error
	if withHostName {
		err = row.Scan(
			&d.ID, &d.HostID, &d.HostName, &d.EventKey, &d.Server, &d.Pane,
			&d.TurnMark, &d.AgentSession, &d.InstanceID, &d.AgentKind, &d.SourceLabel,
			&d.Title, &d.Cwd, &d.Branch, &d.Summary, &d.OutcomeKind,
			&filesChanged, &linesAdded, &linesRemoved,
			&d.CreatedAt, &d.ReadAt, &d.State, &d.SnoozedUntil, &d.DoneAt, &d.Version,
		)
	} else {
		err = row.Scan(
			&d.ID, &d.HostID, &d.EventKey, &d.Server, &d.Pane,
			&d.TurnMark, &d.AgentSession, &d.InstanceID, &d.AgentKind, &d.SourceLabel,
			&d.Title, &d.Cwd, &d.Branch, &d.Summary, &d.OutcomeKind,
			&filesChanged, &linesAdded, &linesRemoved,
			&d.CreatedAt, &d.ReadAt, &d.State, &d.SnoozedUntil, &d.DoneAt, &d.Version,
		)
	}
	if err != nil {
		return InboxDelivery{}, err
	}
	if filesChanged.Valid {
		v := int(filesChanged.Int64)
		d.FilesChanged = &v
	}
	if linesAdded.Valid {
		v := int(linesAdded.Int64)
		d.LinesAdded = &v
	}
	if linesRemoved.Valid {
		v := int(linesRemoved.Int64)
		d.LinesRemoved = &v
	}
	return d, nil
}

func nullIntPtr(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func outcomeKindSeverity(kind string) int {
	switch kind {
	case InboxOutcomeRateLimit:
		return 4
	case InboxOutcomeFailed:
		return 3
	case InboxOutcomeAbnormalExit:
		return 2
	default:
		return 1
	}
}

func normalizeOutcomeKind(kind string) string {
	switch kind {
	case InboxOutcomeDone, InboxOutcomeFailed, InboxOutcomeRateLimit, InboxOutcomeAbnormalExit:
		return kind
	default:
		return InboxOutcomeDone
	}
}

func isActiveWatermarkStatus(status string) bool {
	return status == "working" || status == "blocked" || status == "waiting"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func sameLogicalConversation(d, row InboxDelivery, paneRowCount int) bool {
	ds := normalizeDeliveryAgentSessionFilter(d.AgentSession)
	rs := normalizeDeliveryAgentSessionFilter(row.AgentSession)
	if ds != "" && rs != "" {
		return ds == rs
	}
	di := strings.TrimSpace(d.InstanceID)
	ri := strings.TrimSpace(row.InstanceID)
	if di != "" && ri != "" {
		return di == ri
	}
	// Incomplete identity (at least one agent_session is empty AND at least one
	// instance_id is empty): only match when this is the sole active row in the pane.
	return paneRowCount == 1
}

func definiteDuplicateOfTarget(target, extra InboxDelivery) bool {
	ts := normalizeDeliveryAgentSessionFilter(target.AgentSession)
	es := normalizeDeliveryAgentSessionFilter(extra.AgentSession)
	if ts != "" && es != "" {
		return ts == es
	}
	ti := strings.TrimSpace(target.InstanceID)
	ei := strings.TrimSpace(extra.InstanceID)
	if ti != "" && ei == ti {
		if es == "" && (ts == "" || extra.CreatedAt < target.CreatedAt || (extra.CreatedAt == target.CreatedAt && extra.ID < target.ID)) {
			return true
		}
	}
	return false
}

func isFallbackOrShellTitle(title, cwd string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return true
	}
	if convo.IsShellLaunchTitle(t) {
		return true
	}
	if convo.IsAutoWorkspaceSlugTitle(t, cwd) {
		return true
	}
	if _, bare := convo.CleanTerminalAgentTitle("", t); bare {
		return true
	}
	if trimmedCwd := strings.TrimRight(strings.TrimSpace(cwd), "/"); trimmedCwd != "" && trimmedCwd != "." && trimmedCwd != ".." && trimmedCwd != "~" {
		if base := path.Base(trimmedCwd); base != "" && base != "/" && base != "." && base != ".." && base != "~" && t == base {
			return true
		}
	}
	return false
}

func mergeNonDestructiveDelivery(cur InboxDelivery, in InboxDelivery) (InboxDelivery, bool) {
	next := cur
	changed := false

	if in.TurnMark != "" && next.TurnMark == "" {
		next.TurnMark = in.TurnMark
		changed = true
	}
	curInst := strings.TrimSpace(next.InstanceID)
	inInst := strings.TrimSpace(in.InstanceID)
	if inInst != "" && curInst == "" {
		next.InstanceID = in.InstanceID
		changed = true
		if normalizeDeliveryAgentSessionFilter(in.AgentSession) != "" && next.AgentSession != in.AgentSession {
			next.AgentSession = in.AgentSession
		}
	} else if in.AgentSession != "" && next.AgentSession == "" {
		next.AgentSession = in.AgentSession
		changed = true
	}
	if in.AgentKind != "" && next.AgentKind == "" {
		next.AgentKind = in.AgentKind
		changed = true
	}
	if in.SourceLabel != "" && next.SourceLabel == "" {
		next.SourceLabel = in.SourceLabel
		changed = true
	}
	if in.Cwd != "" && next.Cwd == "" {
		next.Cwd = in.Cwd
		changed = true
	}
	if in.Branch != "" && next.Branch == "" {
		next.Branch = in.Branch
		changed = true
	}
	inTitle := strings.TrimSpace(in.Title)
	nextTitle := strings.TrimSpace(next.Title)
	if inTitle != "" && !convo.IsShellLaunchTitle(inTitle) {
		switch {
		case nextTitle == "" || convo.IsShellLaunchTitle(nextTitle):
			next.Title = inTitle
			changed = true
		default:
			curFallback := isFallbackOrShellTitle(nextTitle, next.Cwd)
			inFallback := isFallbackOrShellTitle(inTitle, next.Cwd)
			if curFallback && !inFallback {
				next.Title = inTitle
				changed = true
			} else if !curFallback && inFallback {
				// Never downgrade a semantic title to a fallback/generic/directory title.
			} else if len(inTitle) > len(nextTitle) {
				next.Title = inTitle
				changed = true
			}
		}
	}
	if in.Summary != "" && (next.Summary == "" || len(in.Summary) > len(next.Summary)) {
		next.Summary = in.Summary
		changed = true
	}
	inKind := normalizeOutcomeKind(in.OutcomeKind)
	curKind := normalizeOutcomeKind(next.OutcomeKind)
	if outcomeKindSeverity(inKind) > outcomeKindSeverity(curKind) {
		next.OutcomeKind = inKind
		changed = true
	}
	if next.FilesChanged == nil && in.FilesChanged != nil {
		v := *in.FilesChanged
		next.FilesChanged = &v
		changed = true
	}
	if next.LinesAdded == nil && in.LinesAdded != nil {
		v := *in.LinesAdded
		next.LinesAdded = &v
		changed = true
	}
	if next.LinesRemoved == nil && in.LinesRemoved != nil {
		v := *in.LinesRemoved
		next.LinesRemoved = &v
		changed = true
	}
	return next, changed
}

func getWatermarkTx(ctx context.Context, tx *sql.Tx, ownerID, hostID int64, scopeKey string) (InboxDeliveryWatermark, bool, error) {
	var wm InboxDeliveryWatermark
	wm.OwnerID = ownerID
	wm.HostID = hostID
	wm.ScopeKey = scopeKey
	err := tx.QueryRowContext(ctx,
		`SELECT last_event_key, last_status, seq, updated_at
		 FROM inbox_delivery_watermarks
		 WHERE owner_id = ? AND host_id = ? AND scope_key = ?`,
		ownerID, hostID, scopeKey,
	).Scan(&wm.LastEventKey, &wm.LastStatus, &wm.Seq, &wm.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxDeliveryWatermark{}, false, nil
	}
	if err != nil {
		return InboxDeliveryWatermark{}, false, err
	}
	return wm, true, nil
}

func upsertWatermarkTx(ctx context.Context, tx *sql.Tx, ownerID, hostID int64, scopeKey, lastEventKey, lastStatus string, seq, updatedAt int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO inbox_delivery_watermarks (owner_id, host_id, scope_key, last_event_key, last_status, seq, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(owner_id, host_id, scope_key) DO UPDATE SET
		   last_event_key = CASE WHEN excluded.last_event_key != '' THEN excluded.last_event_key ELSE inbox_delivery_watermarks.last_event_key END,
		   last_status    = excluded.last_status,
		   seq            = MAX(inbox_delivery_watermarks.seq, excluded.seq),
		   updated_at     = excluded.updated_at`,
		ownerID, hostID, scopeKey, lastEventKey, lastStatus, seq, updatedAt,
	)
	return err
}

func hasSeenDeliveryEventTx(ctx context.Context, tx *sql.Tx, ownerID, hostID int64, eventKey string) (bool, error) {
	if eventKey == "" {
		return false, nil
	}
	var one int
	err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM inbox_delivery_events WHERE owner_id = ? AND host_id = ? AND event_key = ?`,
		ownerID, hostID, eventKey,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

func recordSeenDeliveryEventTx(ctx context.Context, tx *sql.Tx, ownerID, hostID int64, eventKey string, seenAt int64) error {
	if eventKey == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO inbox_delivery_events (owner_id, host_id, event_key, seen_at)
		 VALUES (?, ?, ?, ?)`,
		ownerID, hostID, eventKey, seenAt,
	)
	return err
}

// GetInboxScopeWatermark reads the persisted watermark for (ownerID, hostID, scopeKey).
func (s *Store) GetInboxScopeWatermark(ctx context.Context, ownerID, hostID int64, scopeKey string) (InboxDeliveryWatermark, bool, error) {
	if ownerID <= 0 || hostID <= 0 || scopeKey == "" {
		return InboxDeliveryWatermark{}, false, nil
	}
	var wm InboxDeliveryWatermark
	wm.OwnerID = ownerID
	wm.HostID = hostID
	wm.ScopeKey = scopeKey
	err := s.db.QueryRowContext(ctx,
		`SELECT last_event_key, last_status, seq, updated_at
		 FROM inbox_delivery_watermarks
		 WHERE owner_id = ? AND host_id = ? AND scope_key = ?`,
		ownerID, hostID, scopeKey,
	).Scan(&wm.LastEventKey, &wm.LastStatus, &wm.Seq, &wm.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxDeliveryWatermark{}, false, nil
	}
	if err != nil {
		return InboxDeliveryWatermark{}, false, err
	}
	return wm, true, nil
}

// ObserveInboxScopeStatus records a non-delivery baseline or live status update
// into inbox_delivery_watermarks without creating a delivery row.
// enteredWorking is true only on the transition into "working" from a missing
// or non-active prior watermark (so steady-state "working" heartbeats and
// "blocked" -> "working" resumptions return enteredWorking == false).
func (s *Store) ObserveInboxScopeStatus(ctx context.Context, ownerID, hostID int64, scopeKey, status string, nowMs int64) (InboxDeliveryWatermark, bool, bool, error) {
	if ownerID <= 0 || hostID <= 0 || scopeKey == "" {
		return InboxDeliveryWatermark{}, false, false, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InboxDeliveryWatermark{}, false, false, err
	}
	defer func() { _ = tx.Rollback() }()

	wm, had, err := getWatermarkTx(ctx, tx, ownerID, hostID, scopeKey)
	if err != nil {
		return InboxDeliveryWatermark{}, false, false, err
	}
	if had && wm.LastStatus == status {
		return wm, true, false, nil
	}
	enteredWorking := status == "working" && (!had || !isActiveWatermarkStatus(wm.LastStatus))
	seq := int64(0)
	lastKey := ""
	if had {
		seq = wm.Seq
		lastKey = wm.LastEventKey
		// When an active turn (working/blocked) ends without producing a
		// delivery (e.g. user-interrupted or aborted back to idle), advance seq
		// so the ended non-delivery round never reuses the prior delivery's seq:<N>.
		if isActiveWatermarkStatus(wm.LastStatus) && !isActiveWatermarkStatus(status) {
			seq = wm.Seq + 1
		}
	}
	if err := upsertWatermarkTx(ctx, tx, ownerID, hostID, scopeKey, lastKey, status, seq, nowMs); err != nil {
		return InboxDeliveryWatermark{}, false, false, err
	}
	if err := tx.Commit(); err != nil {
		return InboxDeliveryWatermark{}, false, false, err
	}
	wm.LastStatus = status
	wm.Seq = seq
	wm.LastEventKey = lastKey
	wm.UpdatedAt = nowMs
	return wm, had, enteredWorking, nil
}

// RecordInboxDelivery idempotently records or non-destructively enriches a
// per-turn inbox delivery while enforcing persistent seen-event ledger
// deduplication (so pruned done deliveries are never resurrected even when
// multiple deliveries share the same scope_key). Earlier snoozed deliveries
// on the same pane remain snoozed until expiry or a live blocked state.
func (s *Store) RecordInboxDelivery(ctx context.Context, ownerID int64, in InboxDeliveryRecordInput) (InboxDeliveryRecordResult, error) {
	var res InboxDeliveryRecordResult
	if ownerID <= 0 || in.HostID <= 0 || in.ScopeKey == "" {
		return res, nil
	}
	nowMs := in.NowMs
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	d := in.Delivery
	d.HostID = in.HostID
	d.OutcomeKind = normalizeOutcomeKind(d.OutcomeKind)
	d.Title = strings.TrimSpace(d.Title)
	if convo.IsShellLaunchTitle(d.Title) || convo.IsAutoWorkspaceSlugTitle(d.Title, d.Cwd) {
		d.Title = convo.FallbackTitleFromCwd(d.Cwd)
	}
	if d.CreatedAt <= 0 {
		d.CreatedAt = nowMs
	}
	wmStatus := strings.TrimSpace(in.Status)
	if wmStatus == "" {
		wmStatus = d.OutcomeKind
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	wm, hadWM, err := getWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey)
	if err != nil {
		return res, err
	}

	eventKey := strings.TrimSpace(in.EventKey)
	nextSeq := wm.Seq
	if eventKey == "" {
		prefix := strings.TrimSpace(in.EventKeyPrefix)
		if prefix == "" {
			prefix = in.ScopeKey
		}
		if !hadWM {
			if !in.AllowBaselineCreate {
				if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, "", wmStatus, 0, nowMs); err != nil {
					return res, err
				}
				return res, tx.Commit()
			}
			nextSeq = 1
			eventKey = prefix + ":seq1"
		} else if isActiveWatermarkStatus(wm.LastStatus) {
			nextSeq = wm.Seq + 1
			eventKey = prefix + ":seq" + strconv.FormatInt(nextSeq, 10)
		} else if wm.LastEventKey != "" {
			eventKey = wm.LastEventKey
		} else if !in.RequireTransitionFromActive && in.AllowBaselineCreate {
			nextSeq = wm.Seq + 1
			eventKey = prefix + ":seq" + strconv.FormatInt(nextSeq, 10)
		} else {
			if wm.LastStatus != wmStatus {
				if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, wm.LastEventKey, wmStatus, wm.Seq, nowMs); err != nil {
					return res, err
				}
				return res, tx.Commit()
			}
			return res, nil
		}
	}
	if strings.TrimSpace(d.TurnMark) == "" && nextSeq > 0 {
		d.TurnMark = "seq:" + strconv.FormatInt(nextSeq, 10)
	}
	res.EventKey = eventKey
	res.TurnMark = d.TurnMark

	// 1. Check if this exact (owner_id, host_id, event_key) already exists.
	existing, err := scanInboxDelivery(tx.QueryRowContext(ctx,
		`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
		        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
		        files_changed, lines_added, lines_removed,
		        created_at, read_at, state, snoozed_until, done_at, version
		 FROM inbox_deliveries
		 WHERE owner_id = ? AND host_id = ? AND event_key = ?`,
		ownerID, in.HostID, eventKey,
	), false)
	if err == nil {
		merged, changed := mergeNonDestructiveDelivery(existing, d)
		wokeSnoozed := false
		if changed {
			oldRank := outcomeKindSeverity(normalizeOutcomeKind(existing.OutcomeKind))
			newRank := outcomeKindSeverity(normalizeOutcomeKind(merged.OutcomeKind))
			versionBump := int64(0)
			nextState := existing.State
			nextSnoozedUntil := existing.SnoozedUntil
			nextReadAt := existing.ReadAt
			nextDoneAt := existing.DoneAt
			if newRank > oldRank {
				versionBump = 1
				if normalizeOutcomeKind(d.OutcomeKind) != InboxOutcomeDone {
					if existing.State == InboxDeliveryStateSnoozed {
						nextState = InboxDeliveryStatePending
						nextSnoozedUntil = 0
						nextReadAt = 0
						wokeSnoozed = true
					} else if existing.State == InboxDeliveryStateDone && normalizeOutcomeKind(existing.OutcomeKind) == InboxOutcomeDone {
						nextState = InboxDeliveryStatePending
						nextDoneAt = 0
						nextSnoozedUntil = 0
						nextReadAt = 0
						wokeSnoozed = true
					}
				}
			}
			_, err = tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET turn_mark = ?, agent_session = ?, instance_id = ?, agent_kind = ?,
				     source_label = ?, title = ?, cwd = ?, branch = ?, summary = ?,
				     outcome_kind = ?, files_changed = ?, lines_added = ?, lines_removed = ?,
				     state = ?, snoozed_until = ?, read_at = ?, done_at = ?,
				     version = version + ?
				 WHERE id = ? AND owner_id = ?`,
				merged.TurnMark, merged.AgentSession, merged.InstanceID, merged.AgentKind,
				merged.SourceLabel, merged.Title, merged.Cwd, merged.Branch, merged.Summary,
				merged.OutcomeKind, nullIntPtr(merged.FilesChanged), nullIntPtr(merged.LinesAdded), nullIntPtr(merged.LinesRemoved),
				nextState, nextSnoozedUntil, nextReadAt, nextDoneAt,
				versionBump, existing.ID, ownerID,
			)
			if err != nil {
				return res, err
			}
		}
		if merged.AgentKind == "agy" && strings.TrimSpace(existing.InstanceID) == "" && strings.TrimSpace(merged.InstanceID) != "" && merged.Server != "" && merged.Pane != "" {
			if archived, aerr := archiveAgyInstEmptyDriftByPaneTx(ctx, tx, ownerID, in.HostID, merged.Server, merged.Pane, merged.AgentSession, existing.ID, nowMs); aerr != nil {
				return res, aerr
			} else if archived > 0 {
				if _, perr := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); perr != nil {
					return res, perr
				}
				changed = true
			}
		}
		if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
			return res, err
		}
		// Never regress watermark when a stale/older event_key is re-reported
		// after a newer delivery has already advanced this scope's watermark.
		if !hadWM || wm.LastEventKey == "" || wm.LastEventKey == eventKey {
			if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, eventKey, wmStatus, nextSeq, nowMs); err != nil {
				return res, err
			}
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.ID = existing.ID
		res.TurnMark = merged.TurnMark
		res.Enriched = changed
		res.WokeSnoozed = wokeSnoozed
		return res, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return res, err
	}

	// 2. Anti-resurrection guard: check BOTH the persistent seen-event ledger
	//    (covers multi-delivery scopes after 200-row done pruning!) AND the
	//    scope watermark. Never recreate a pruned event and never regress watermark.
	seenBefore, err := hasSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey)
	if err != nil {
		return res, err
	}
	if seenBefore || (hadWM && wm.LastEventKey == eventKey) {
		if !seenBefore {
			if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
				return res, err
			}
		}
		if hadWM && wm.LastEventKey == eventKey && wm.LastStatus != wmStatus {
			if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, eventKey, wmStatus, nextSeq, nowMs); err != nil {
				return res, err
			}
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		if strings.TrimSpace(res.TurnMark) == "" && wm.Seq > 0 {
			res.TurnMark = "seq:" + strconv.FormatInt(wm.Seq, 10)
		}
		res.SuppressedByWatermark = true
		return res, nil
	}

	// 3. Optional abnormal-exit merge: ONLY merge into an unarchived (state != 'done')
	//    failure delivery from the SAME terminal turn (never into an already-done
	//    round, and never if the candidate's own canonical pane watermark has
	//    already moved into a newer working/blocked turn or newer event_key!).
	if in.MergeInstanceExit && d.OutcomeKind == InboxOutcomeAbnormalExit {
		allowMerge := true
		if d.Server != "" && d.Pane != "" {
			paneWM, hasPaneWM, werr := getWatermarkTx(ctx, tx, ownerID, in.HostID, d.Server+"\x00"+d.Pane)
			if werr != nil {
				return res, werr
			}
			if hasPaneWM && isActiveWatermarkStatus(paneWM.LastStatus) {
				allowMerge = false
			}
		}

		candWatermarkAllows := func(cand InboxDelivery) (bool, error) {
			if cand.Server == "" || cand.Pane == "" {
				return true, nil
			}
			candWM, hasCandWM, werr := getWatermarkTx(ctx, tx, ownerID, in.HostID, cand.Server+"\x00"+cand.Pane)
			if werr != nil {
				return false, werr
			}
			if !hasCandWM {
				return true, nil
			}
			if isActiveWatermarkStatus(candWM.LastStatus) {
				return false, nil
			}
			if candWM.LastEventKey != "" && candWM.LastEventKey != cand.EventKey {
				return false, nil
			}
			return true, nil
		}

		var target InboxDelivery
		var found bool
		if allowMerge && d.InstanceID != "" {
			cand, qerr := scanInboxDelivery(tx.QueryRowContext(ctx,
				`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
				        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
				        files_changed, lines_added, lines_removed,
				        created_at, read_at, state, snoozed_until, done_at, version
				 FROM inbox_deliveries
				 WHERE owner_id = ? AND host_id = ? AND instance_id = ?
				   AND state != 'done'
				   AND outcome_kind IN ('failed', 'rate_limit', 'abnormal_exit')
				 ORDER BY created_at DESC, id DESC
				 LIMIT 1`,
				ownerID, in.HostID, d.InstanceID,
			), false)
			if qerr == nil {
				okMerge, cerr := candWatermarkAllows(cand)
				if cerr != nil {
					return res, cerr
				}
				if okMerge {
					target, found = cand, true
				}
			} else if !errors.Is(qerr, sql.ErrNoRows) {
				return res, qerr
			}
		}
		if allowMerge && !found && d.Server != "" && d.Pane != "" && d.AgentSession != "" {
			cand, qerr := scanInboxDelivery(tx.QueryRowContext(ctx,
				`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
				        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
				        files_changed, lines_added, lines_removed,
				        created_at, read_at, state, snoozed_until, done_at, version
				 FROM inbox_deliveries
				 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND agent_session = ?
				   AND state != 'done'
				   AND outcome_kind IN ('failed', 'rate_limit', 'abnormal_exit')
				 ORDER BY created_at DESC, id DESC
				 LIMIT 1`,
				ownerID, in.HostID, d.Server, d.Pane, d.AgentSession,
			), false)
			if qerr == nil {
				okMerge, cerr := candWatermarkAllows(cand)
				if cerr != nil {
					return res, cerr
				}
				if okMerge {
					target, found = cand, true
				}
			} else if !errors.Is(qerr, sql.ErrNoRows) {
				return res, qerr
			}
		}
		if found {
			merged, changed := mergeNonDestructiveDelivery(target, d)
			// Bind merged abnormal-exit card's turn_mark to "exit:<instanceID>"
			// so exited-agent /seen & /unread stay bidirectionally synchronized.
			if strings.HasPrefix(eventKey, "exit:") && merged.TurnMark != eventKey {
				merged.TurnMark = eventKey
				changed = true
			}
			if changed {
				versionBump := int64(0)
				if outcomeKindSeverity(normalizeOutcomeKind(merged.OutcomeKind)) > outcomeKindSeverity(normalizeOutcomeKind(target.OutcomeKind)) {
					versionBump = 1
				}
				_, err = tx.ExecContext(ctx,
					`UPDATE inbox_deliveries
					 SET turn_mark = ?, agent_session = ?, instance_id = ?, agent_kind = ?,
					     source_label = ?, title = ?, cwd = ?, branch = ?, summary = ?,
					     outcome_kind = ?, files_changed = ?, lines_added = ?, lines_removed = ?,
					     version = version + ?
					 WHERE id = ? AND owner_id = ?`,
					merged.TurnMark, merged.AgentSession, merged.InstanceID, merged.AgentKind,
					merged.SourceLabel, merged.Title, merged.Cwd, merged.Branch, merged.Summary,
					merged.OutcomeKind, nullIntPtr(merged.FilesChanged), nullIntPtr(merged.LinesAdded), nullIntPtr(merged.LinesRemoved),
					versionBump, target.ID, ownerID,
				)
				if err != nil {
					return res, err
				}
			}
			if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
				return res, err
			}
			if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, eventKey, wmStatus, nextSeq, nowMs); err != nil {
				return res, err
			}
			if err := tx.Commit(); err != nil {
				return res, err
			}
			res.ID = target.ID
			res.TurnMark = merged.TurnMark
			res.Enriched = changed
			return res, nil
		}
	}

	// 3.5. In-place conversation-level superseding: keep at most 1 active
	//      (pending/snoozed) non-crash delivery per logical conversation on
	//      (owner_id, host_id, server, pane), preserving row ID & semantic title
	//      while replacing turn-specific fields with Turn N's outcome.
	var paneRows []InboxDelivery
	if d.OutcomeKind != InboxOutcomeAbnormalExit && d.Server != "" && d.Pane != "" {
		rows, qerr := tx.QueryContext(ctx,
			`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
			        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
			        files_changed, lines_added, lines_removed,
			        created_at, read_at, state, snoozed_until, done_at, version
			 FROM inbox_deliveries
			 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			   AND state IN ('pending', 'snoozed')
			   AND outcome_kind != 'abnormal_exit'
			 ORDER BY created_at DESC, id DESC`,
			ownerID, in.HostID, d.Server, d.Pane,
		)
		if qerr != nil {
			return res, qerr
		}
		for rows.Next() {
			row, serr := scanInboxDelivery(rows, false)
			if serr != nil {
				rows.Close()
				return res, serr
			}
			paneRows = append(paneRows, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return res, err
		}
		rows.Close()

		var matches []InboxDelivery
		if ds := normalizeDeliveryAgentSessionFilter(d.AgentSession); ds != "" {
			di := strings.TrimSpace(d.InstanceID)
			hasConflictingInstanceSession := false
			if di != "" {
				for _, row := range paneRows {
					if rs := normalizeDeliveryAgentSessionFilter(row.AgentSession); rs != "" && rs != ds && strings.TrimSpace(row.InstanceID) == di {
						hasConflictingInstanceSession = true
						break
					}
				}
			}
			var exact []InboxDelivery
			for _, row := range paneRows {
				if normalizeDeliveryAgentSessionFilter(row.AgentSession) == ds {
					exact = append(exact, row)
				}
			}
			if len(exact) > 0 {
				matches = exact
				if di != "" && !hasConflictingInstanceSession {
					head := exact[0]
					for _, row := range paneRows {
						if normalizeDeliveryAgentSessionFilter(row.AgentSession) == "" &&
							strings.TrimSpace(row.InstanceID) == di &&
							(row.CreatedAt < head.CreatedAt || (row.CreatedAt == head.CreatedAt && row.ID < head.ID)) {
							matches = append(matches, row)
						}
					}
				}
			} else if !hasConflictingInstanceSession {
				for _, row := range paneRows {
					if sameLogicalConversation(d, row, len(paneRows)) {
						matches = append(matches, row)
					}
				}
			}
		} else {
			for _, row := range paneRows {
				if sameLogicalConversation(d, row, len(paneRows)) {
					matches = append(matches, row)
				}
			}
			if len(matches) > 1 {
				distinctNonEmpty := make(map[string]struct{}, len(matches))
				hasEmpty := false
				for _, m := range matches {
					if ms := normalizeDeliveryAgentSessionFilter(m.AgentSession); ms != "" {
						distinctNonEmpty[ms] = struct{}{}
					} else {
						hasEmpty = true
					}
				}
				if len(distinctNonEmpty) > 1 || (len(distinctNonEmpty) == 1 && hasEmpty) {
					matches = nil
				}
			}
		}

		if len(matches) > 0 {
			target := matches[0]
			// Out-of-order late-arrival guard: never let an older turn overwrite a newer one.
			if d.CreatedAt > 0 && target.CreatedAt > 0 && d.CreatedAt < target.CreatedAt {
				if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
					return res, err
				}
				if err := tx.Commit(); err != nil {
					return res, err
				}
				res.ID = target.ID
				res.TurnMark = target.TurnMark
				res.SuppressedByWatermark = true
				return res, nil
			}

			nextCwd := firstNonEmpty(d.Cwd, target.Cwd)
			inTitle := strings.TrimSpace(d.Title)
			if convo.IsShellLaunchTitle(inTitle) || convo.IsAutoWorkspaceSlugTitle(inTitle, nextCwd) {
				inTitle = convo.FallbackTitleFromCwd(nextCwd)
			}
			targetTitle := strings.TrimSpace(target.Title)
			nextTitle := inTitle
			if !isFallbackOrShellTitle(targetTitle, nextCwd) && (inTitle == "" || isFallbackOrShellTitle(inTitle, nextCwd)) {
				nextTitle = targetTitle
			} else if nextTitle == "" {
				nextTitle = targetTitle
			}

			nextAgentSession := firstNonEmpty(d.AgentSession, target.AgentSession)
			nextInstanceID := firstNonEmpty(d.InstanceID, target.InstanceID)
			nextAgentKind := firstNonEmpty(d.AgentKind, target.AgentKind)
			nextSourceLabel := firstNonEmpty(d.SourceLabel, target.SourceLabel)
			nextBranch := firstNonEmpty(d.Branch, target.Branch)

			nextCreatedAt := target.CreatedAt
			if d.CreatedAt > nextCreatedAt {
				nextCreatedAt = d.CreatedAt
			}

			nextReadAt := int64(0)
			nextState := InboxDeliveryStatePending
			nextSnoozedUntil := int64(0)
			wokeSnoozed := false
			if target.State == InboxDeliveryStateSnoozed && target.SnoozedUntil > nowMs {
				if d.OutcomeKind != InboxOutcomeDone {
					nextState = InboxDeliveryStatePending
					nextSnoozedUntil = 0
					wokeSnoozed = true
				} else {
					nextState = InboxDeliveryStateSnoozed
					nextSnoozedUntil = target.SnoozedUntil
				}
			}

			if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, target.EventKey, nowMs); err != nil {
				return res, err
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET event_key = ?, turn_mark = ?, agent_session = ?, instance_id = ?,
				     agent_kind = ?, source_label = ?, title = ?, cwd = ?, branch = ?,
				     summary = ?, outcome_kind = ?, files_changed = ?, lines_added = ?, lines_removed = ?,
				     created_at = ?, read_at = ?, state = ?, snoozed_until = ?, done_at = 0,
				     version = version + 1
				 WHERE id = ? AND owner_id = ?`,
				eventKey, d.TurnMark, nextAgentSession, nextInstanceID,
				nextAgentKind, nextSourceLabel, nextTitle, nextCwd, nextBranch,
				d.Summary, d.OutcomeKind, nullIntPtr(d.FilesChanged), nullIntPtr(d.LinesAdded), nullIntPtr(d.LinesRemoved),
				nextCreatedAt, nextReadAt, nextState, nextSnoozedUntil,
				target.ID, ownerID,
			); err != nil {
				return res, err
			}

			for _, extra := range matches[1:] {
				if !definiteDuplicateOfTarget(target, extra) {
					continue
				}
				if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, extra.EventKey, nowMs); err != nil {
					return res, err
				}
				if _, err := tx.ExecContext(ctx,
					`DELETE FROM inbox_deliveries WHERE id = ? AND owner_id = ?`,
					extra.ID, ownerID,
				); err != nil {
					return res, err
				}
			}

			if nextAgentKind == "agy" && strings.TrimSpace(nextInstanceID) != "" {
				if archived, aerr := archiveAgyInstEmptyDriftRowsTx(ctx, tx, ownerID, paneRows, nextAgentSession, target.ID, nowMs); aerr != nil {
					return res, aerr
				} else if archived > 0 {
					if _, perr := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); perr != nil {
						return res, perr
					}
				}
			}

			if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
				return res, err
			}
			if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, eventKey, wmStatus, nextSeq, nowMs); err != nil {
				return res, err
			}
			if err := tx.Commit(); err != nil {
				return res, err
			}
			res.ID = target.ID
			res.EventKey = eventKey
			res.TurnMark = d.TurnMark
			res.Created = true
			res.WokeSnoozed = wokeSnoozed
			return res, nil
		}

		// Defensive guard for AGY inst='' drift: if this pane ALREADY has an
		// active authoritative AGY delivery (instance_id != ''), suppress creating
		// a new low-confidence instance_id == '' normal 'done' row without
		// permanently poisoning inbox_delivery_events.
		if d.AgentKind == "agy" && d.OutcomeKind == InboxOutcomeDone && strings.TrimSpace(d.InstanceID) == "" && hasActiveAuthoritativeAgyRow(paneRows) {
			if err := tx.Commit(); err != nil {
				return res, err
			}
			res.SuppressedByWatermark = true
			return res, nil
		}
	}

	// 4. Insert brand-new pending delivery row + record event_key in seen ledger.
	insRes, err := tx.ExecContext(ctx,
		`INSERT INTO inbox_deliveries (
		     owner_id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
		     agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
		     files_changed, lines_added, lines_removed,
		     created_at, read_at, state, snoozed_until, done_at, version
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'pending', 0, 0, 1)`,
		ownerID, in.HostID, eventKey, d.Server, d.Pane, d.TurnMark, d.AgentSession, d.InstanceID,
		d.AgentKind, d.SourceLabel, d.Title, d.Cwd, d.Branch, d.Summary, d.OutcomeKind,
		nullIntPtr(d.FilesChanged), nullIntPtr(d.LinesAdded), nullIntPtr(d.LinesRemoved),
		d.CreatedAt,
	)
	if err != nil {
		return res, err
	}
	newID, _ := insRes.LastInsertId()

	if d.AgentKind == "agy" && strings.TrimSpace(d.InstanceID) != "" && len(paneRows) > 0 {
		if archived, aerr := archiveAgyInstEmptyDriftRowsTx(ctx, tx, ownerID, paneRows, d.AgentSession, newID, nowMs); aerr != nil {
			return res, aerr
		} else if archived > 0 {
			if _, perr := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); perr != nil {
				return res, perr
			}
		}
	}

	if err := recordSeenDeliveryEventTx(ctx, tx, ownerID, in.HostID, eventKey, nowMs); err != nil {
		return res, err
	}
	if err := upsertWatermarkTx(ctx, tx, ownerID, in.HostID, in.ScopeKey, eventKey, wmStatus, nextSeq, nowMs); err != nil {
		return res, err
	}

	if err := tx.Commit(); err != nil {
		return res, err
	}
	res.ID = newID
	res.Created = true
	return res, nil
}

func hasActiveAuthoritativeAgyRow(paneRows []InboxDelivery) bool {
	for _, row := range paneRows {
		if row.AgentKind == "agy" &&
			strings.TrimSpace(row.InstanceID) != "" &&
			(row.State == InboxDeliveryStatePending || row.State == InboxDeliveryStateSnoozed) &&
			row.OutcomeKind != InboxOutcomeAbnormalExit {
			return true
		}
	}
	return false
}

func archiveAgyInstEmptyDriftRowsTx(ctx context.Context, tx *sql.Tx, ownerID int64, paneRows []InboxDelivery, authSession string, excludeID, nowMs int64) (int64, error) {
	wantSess := normalizeDeliveryAgentSessionFilter(authSession)
	var archived int64
	for _, row := range paneRows {
		if row.ID == excludeID {
			continue
		}
		if row.State != InboxDeliveryStatePending || row.OutcomeKind != InboxOutcomeDone || row.AgentKind != "agy" || strings.TrimSpace(row.InstanceID) != "" {
			continue
		}
		if normalizeDeliveryAgentSessionFilter(row.AgentSession) == wantSess {
			continue
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done',
			     done_at = ?,
			     read_at = CASE WHEN read_at > 0 THEN read_at ELSE ? END,
			     version = version + 1
			 WHERE id = ? AND owner_id = ? AND state = 'pending'`,
			nowMs, nowMs, row.ID, ownerID,
		)
		if err != nil {
			return archived, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			archived += n
		}
	}
	return archived, nil
}

func archiveAgyInstEmptyDriftByPaneTx(ctx context.Context, tx *sql.Tx, ownerID, hostID int64, server, pane, authSession string, excludeID, nowMs int64) (int64, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
		        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
		        files_changed, lines_added, lines_removed,
		        created_at, read_at, state, snoozed_until, done_at, version
		 FROM inbox_deliveries
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
		   AND state = 'pending'
		   AND outcome_kind = 'done'
		   AND agent_kind = 'agy'
		   AND TRIM(instance_id) = ''`,
		ownerID, hostID, server, pane,
	)
	if err != nil {
		return 0, err
	}
	var paneRows []InboxDelivery
	for rows.Next() {
		row, serr := scanInboxDelivery(rows, false)
		if serr != nil {
			rows.Close()
			return 0, serr
		}
		paneRows = append(paneRows, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(paneRows) == 0 {
		return 0, nil
	}
	return archiveAgyInstEmptyDriftRowsTx(ctx, tx, ownerID, paneRows, authSession, excludeID, nowMs)
}

func normalizeDeliveryAgentSessionFilter(agentSession string) string {
	s := strings.TrimSpace(agentSession)
	if s == "" || s == "NO_SESSION" || s == "00000000-0000-0000-0000-000000000000" {
		return ""
	}
	return s
}

// UpgradePendingDeliveryTitle upgrades pending or snoozed delivery titles on
// (ownerID, hostID, server, pane) matching agentSession strictly (an empty or
// NO_SESSION filter only matches rows with agent_session = ” so a new session
// never overwrites an older session's delivery title) when the current title
// is empty, a shell launch command, a generic filler, or a bare cwd directory
// fallback. Returns the number of rows upgraded.
func (s *Store) UpgradePendingDeliveryTitle(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, agentSession, cleanTitle string,
) (int64, error) {
	server = strings.TrimSpace(server)
	pane = strings.TrimSpace(pane)
	agentSession = normalizeDeliveryAgentSessionFilter(agentSession)
	cleanTitle = strings.TrimSpace(cleanTitle)
	if ownerID <= 0 || hostID <= 0 || server == "" || pane == "" || cleanTitle == "" {
		return 0, nil
	}
	if convo.IsShellLaunchTitle(cleanTitle) {
		return 0, nil
	}
	if _, bare := convo.CleanTerminalAgentTitle("", cleanTitle); bare {
		return 0, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, cwd
		 FROM inbox_deliveries
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
		   AND state IN ('pending', 'snoozed')
		   AND agent_session = ?`,
		ownerID, hostID, server, pane, agentSession,
	)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		id    int64
		title string
	}
	var toUpgrade []candidate
	for rows.Next() {
		var id int64
		var curTitle, curCwd string
		if serr := rows.Scan(&id, &curTitle, &curCwd); serr != nil {
			rows.Close()
			return 0, serr
		}
		if strings.TrimSpace(curTitle) == cleanTitle {
			continue
		}
		if isFallbackOrShellTitle(curTitle, curCwd) && !isFallbackOrShellTitle(cleanTitle, curCwd) {
			toUpgrade = append(toUpgrade, candidate{id: id, title: curTitle})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	if len(toUpgrade) == 0 {
		return 0, nil
	}

	var upgraded int64
	for _, c := range toUpgrade {
		uRes, uerr := s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET title = ?
			 WHERE id = ? AND owner_id = ? AND state IN ('pending', 'snoozed')
			   AND title = ? AND COALESCE(agent_session, '') = ?`,
			cleanTitle, c.id, ownerID, c.title, agentSession,
		)
		if uerr != nil {
			return upgraded, uerr
		}
		if n, _ := uRes.RowsAffected(); n > 0 {
			upgraded += n
		}
	}
	return upgraded, nil
}

// AutoCompletePendingDeliveriesOnContinue automatically marks pending non-crash
// deliveries for (ownerID, hostID, server, pane) matching agentSession strictly
// (empty/NO_SESSION matches only agent_session = ”) as done when the user
// continues the conversation (either directly via Corral send with
// requireRead=false, or after reading a delivery and entering a new working
// turn externally with requireRead=true). When maxCreatedAt > 0, only rows
// with created_at <= maxCreatedAt are affected. Abnormal-exit rows are never
// auto-completed.
func (s *Store) AutoCompletePendingDeliveriesOnContinue(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, agentSession string,
	requireRead bool,
	maxCreatedAt int64,
	nowMs int64,
) (int64, error) {
	server = strings.TrimSpace(server)
	pane = strings.TrimSpace(pane)
	agentSession = normalizeDeliveryAgentSessionFilter(agentSession)
	if ownerID <= 0 || hostID <= 0 || server == "" || pane == "" {
		return 0, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	query := `UPDATE inbox_deliveries
		 SET state = 'done', done_at = ?, snoozed_until = 0,
		     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
		     version = version + 1
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
		   AND state = 'pending'
		   AND outcome_kind != 'abnormal_exit'
		   AND agent_session = ?`
	args := []any{nowMs, nowMs, ownerID, hostID, server, pane, agentSession}
	if maxCreatedAt > 0 {
		query += ` AND created_at <= ?`
		args = append(args, maxCreatedAt)
	}
	if requireRead {
		query += ` AND read_at > 0`
	}

	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	// Also clean up any older low-confidence AGY inst='' pending 'done' drift
	// row on this pane when an active or newer-done authoritative AGY (inst != '')
	// row exists on the same pane and the conversation resumes working.
	driftQuery := `UPDATE inbox_deliveries
		 SET state = 'done', done_at = ?, snoozed_until = 0,
		     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
		     version = version + 1
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
		   AND state = 'pending'
		   AND outcome_kind = 'done'
		   AND agent_kind = 'agy'
		   AND TRIM(instance_id) = ''
		   AND EXISTS (
		       SELECT 1 FROM inbox_deliveries AS auth
		       WHERE auth.owner_id = inbox_deliveries.owner_id
		         AND auth.host_id = inbox_deliveries.host_id
		         AND auth.server = inbox_deliveries.server
		         AND auth.pane = inbox_deliveries.pane
		         AND auth.agent_kind = 'agy'
		         AND TRIM(auth.instance_id) != ''
		         AND auth.outcome_kind != 'abnormal_exit'
		         AND (
		             auth.state IN ('pending', 'snoozed')
		             OR (auth.state = 'done' AND auth.created_at >= inbox_deliveries.created_at)
		         )`
	driftArgs := []any{nowMs, nowMs, ownerID, hostID, server, pane}
	if agentSession != "" {
		driftQuery += ` AND (inbox_deliveries.agent_session = '' OR inbox_deliveries.agent_session = ? OR auth.agent_session = ?)`
		driftArgs = append(driftArgs, agentSession, agentSession)
	}
	driftQuery += `)`
	if maxCreatedAt > 0 {
		driftQuery += ` AND created_at <= ?`
		driftArgs = append(driftArgs, maxCreatedAt)
	}
	if requireRead {
		driftQuery += ` AND read_at > 0`
	}
	dres, derr := tx.ExecContext(ctx, driftQuery, driftArgs...)
	if derr != nil {
		return 0, derr
	}
	if dn, _ := dres.RowsAffected(); dn > 0 {
		n += dn
	}

	if n > 0 {
		if _, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// WakeSnoozedInboxDeliveries wakes any snoozed deliveries for a pane (e.g. when
// the pane or a child worker enters live blocked state). Returns rows woken.
func (s *Store) WakeSnoozedInboxDeliveries(ctx context.Context, ownerID, hostID int64, server, pane string) (int64, error) {
	if ownerID <= 0 || hostID <= 0 || pane == "" {
		return 0, nil
	}
	var res sql.Result
	var err error
	if server != "" {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'pending', snoozed_until = 0, version = version + 1
			 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND state = 'snoozed'`,
			ownerID, hostID, server, pane,
		)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'pending', snoozed_until = 0, version = version + 1
			 WHERE owner_id = ? AND host_id = ? AND pane = ? AND state = 'snoozed'`,
			ownerID, hostID, pane,
		)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// HasActiveSnoozedDelivery reports whether ownerID has any snoozed delivery row
// on hostID so hot polling loops avoid unnecessary write transactions.
func (s *Store) HasActiveSnoozedDelivery(ctx context.Context, ownerID, hostID int64) (bool, error) {
	if ownerID <= 0 || hostID <= 0 {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM inbox_deliveries WHERE owner_id = ? AND host_id = ? AND state = 'snoozed' LIMIT 1`,
		ownerID, hostID,
	).Scan(&one)
	if err != nil {
		return false, nil
	}
	return one == 1, nil
}

// ListUserInboxDeliveries wakes expired snoozed deliveries (snoozed_until <= nowMs),
// returns all pending and snoozed deliveries plus up to recentLimit recent done
// deliveries (ordered by done_at DESC, id DESC), and accurate user-wide counts.
func (s *Store) ListUserInboxDeliveries(ctx context.Context, ownerID, nowMs int64, recentLimit int) ([]InboxDelivery, InboxDeliveryCounts, error) {
	var counts InboxDeliveryCounts
	if ownerID <= 0 {
		return []InboxDelivery{}, counts, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	if recentLimit <= 0 {
		recentLimit = InboxDeliveryRecentDefaultLimit
	}
	if recentLimit > InboxDeliveryRecentMaxLimit {
		recentLimit = InboxDeliveryRecentMaxLimit
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, counts, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`UPDATE inbox_deliveries
		 SET state = 'pending', snoozed_until = 0, version = version + 1
		 WHERE owner_id = ? AND state = 'snoozed' AND snoozed_until > 0 AND snoozed_until <= ?`,
		ownerID, nowMs,
	); err != nil {
		return nil, counts, err
	}

	if err := tx.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN state = 'pending' THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN state = 'snoozed' THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN state = 'done'    THEN 1 ELSE 0 END), 0)
		 FROM inbox_deliveries
		 WHERE owner_id = ?`,
		ownerID,
	).Scan(&counts.PendingDeliveries, &counts.SnoozedDeliveries, &counts.RecentDone); err != nil {
		return nil, counts, err
	}

	out := make([]InboxDelivery, 0, counts.PendingDeliveries+counts.SnoozedDeliveries+min(counts.RecentDone, recentLimit))

	// Pending + snoozed rows (newest first).
	rows, err := tx.QueryContext(ctx,
		`SELECT d.id, d.host_id, COALESCE(h.name, ''), d.event_key, d.server, d.pane,
		        d.turn_mark, d.agent_session, d.instance_id, d.agent_kind, d.source_label,
		        d.title, d.cwd, d.branch, d.summary, d.outcome_kind,
		        d.files_changed, d.lines_added, d.lines_removed,
		        d.created_at, d.read_at, d.state, d.snoozed_until, d.done_at, d.version
		 FROM inbox_deliveries d
		 LEFT JOIN hosts h ON h.id = d.host_id AND h.owner_id = d.owner_id
		 WHERE d.owner_id = ? AND d.state IN ('pending', 'snoozed')
		 ORDER BY d.created_at DESC, d.id DESC`,
		ownerID,
	)
	if err != nil {
		return nil, counts, err
	}
	for rows.Next() {
		d, serr := scanInboxDelivery(rows, true)
		if serr != nil {
			rows.Close()
			return nil, counts, serr
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, counts, err
	}
	rows.Close()

	// Bounded recent done rows.
	drows, err := tx.QueryContext(ctx,
		`SELECT d.id, d.host_id, COALESCE(h.name, ''), d.event_key, d.server, d.pane,
		        d.turn_mark, d.agent_session, d.instance_id, d.agent_kind, d.source_label,
		        d.title, d.cwd, d.branch, d.summary, d.outcome_kind,
		        d.files_changed, d.lines_added, d.lines_removed,
		        d.created_at, d.read_at, d.state, d.snoozed_until, d.done_at, d.version
		 FROM inbox_deliveries d
		 LEFT JOIN hosts h ON h.id = d.host_id AND h.owner_id = d.owner_id
		 WHERE d.owner_id = ? AND d.state = 'done'
		 ORDER BY d.done_at DESC, d.id DESC
		 LIMIT ?`,
		ownerID, recentLimit,
	)
	if err != nil {
		return nil, counts, err
	}
	for drows.Next() {
		d, serr := scanInboxDelivery(drows, true)
		if serr != nil {
			drows.Close()
			return nil, counts, serr
		}
		out = append(out, d)
	}
	if err := drows.Err(); err != nil {
		drows.Close()
		return nil, counts, err
	}
	drows.Close()

	if err := tx.Commit(); err != nil {
		return nil, counts, err
	}
	return out, counts, nil
}

// GetUserInboxDeliveriesByIDs loads deliveries owned by ownerID for the given IDs.
func (s *Store) GetUserInboxDeliveriesByIDs(ctx context.Context, ownerID int64, ids []int64) (map[int64]InboxDelivery, error) {
	out := make(map[int64]InboxDelivery, len(ids))
	if ownerID <= 0 || len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, ownerID)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	q := fmt.Sprintf(
		`SELECT d.id, d.host_id, COALESCE(h.name, ''), d.event_key, d.server, d.pane,
		        d.turn_mark, d.agent_session, d.instance_id, d.agent_kind, d.source_label,
		        d.title, d.cwd, d.branch, d.summary, d.outcome_kind,
		        d.files_changed, d.lines_added, d.lines_removed,
		        d.created_at, d.read_at, d.state, d.snoozed_until, d.done_at, d.version
		 FROM inbox_deliveries d
		 LEFT JOIN hosts h ON h.id = d.host_id AND h.owner_id = d.owner_id
		 WHERE d.owner_id = ? AND d.id IN (%s)`,
		strings.Join(placeholders, ","),
	)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		d, serr := scanInboxDelivery(rows, true)
		if serr != nil {
			return nil, serr
		}
		out[d.ID] = d
	}
	return out, rows.Err()
}

// UpdateUserInboxDeliveries applies mark_read, mark_unread, mark_done, reopen,
// snooze, unsnooze, or restore to a batch of deliveries with strict owner_id
// and expected_version optimistic locking.
func (s *Store) UpdateUserInboxDeliveries(
	ctx context.Context,
	ownerID int64,
	action string,
	items []InboxDeliveryUpdateItem,
	snoozedUntilMs int64,
	nowMs int64,
) (InboxDeliveryUpdateResult, error) {
	return s.UpdateUserInboxDeliveriesWithInput(ctx, ownerID, InboxDeliveryUpdateInput{
		Action:         action,
		Items:          items,
		SnoozedUntilMs: snoozedUntilMs,
		NowMs:          nowMs,
	})
}

// UpdateUserInboxDeliveriesWithInput applies a batch delivery state transition
// with optional OnlyOutcomeDone guard and Atomic all-or-nothing rollback.
func (s *Store) UpdateUserInboxDeliveriesWithInput(
	ctx context.Context,
	ownerID int64,
	in InboxDeliveryUpdateInput,
) (InboxDeliveryUpdateResult, error) {
	action := in.Action
	items := in.Items
	snoozedUntilMs := in.SnoozedUntilMs
	nowMs := in.NowMs

	res := InboxDeliveryUpdateResult{
		Updated:         make([]InboxDeliveryUpdated, 0, len(items)),
		UpdatedRecords:  make([]InboxDelivery, 0, len(items)),
		SkippedConflict: make([]int64, 0),
		SkippedNotFound: make([]int64, 0),
	}
	if ownerID <= 0 || len(items) == 0 {
		return res, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	// Normalize expired snoozes first so optimistic versions reflect current state.
	if _, err := tx.ExecContext(ctx,
		`UPDATE inbox_deliveries
		 SET state = 'pending', snoozed_until = 0, version = version + 1
		 WHERE owner_id = ? AND state = 'snoozed' AND snoozed_until > 0 AND snoozed_until <= ?`,
		ownerID, nowMs,
	); err != nil {
		return res, err
	}

	seenIDs := make(map[int64]struct{}, len(items))
	for _, it := range items {
		if it.ID <= 0 {
			res.SkippedNotFound = append(res.SkippedNotFound, it.ID)
			continue
		}
		if _, dup := seenIDs[it.ID]; dup {
			continue
		}
		seenIDs[it.ID] = struct{}{}

		cur, err := scanInboxDelivery(tx.QueryRowContext(ctx,
			`SELECT id, host_id, event_key, server, pane, turn_mark, agent_session, instance_id,
			        agent_kind, source_label, title, cwd, branch, summary, outcome_kind,
			        files_changed, lines_added, lines_removed,
			        created_at, read_at, state, snoozed_until, done_at, version
			 FROM inbox_deliveries
			 WHERE id = ? AND owner_id = ?`,
			it.ID, ownerID,
		), false)
		if errors.Is(err, sql.ErrNoRows) {
			res.SkippedNotFound = append(res.SkippedNotFound, it.ID)
			continue
		}
		if err != nil {
			return res, err
		}
		if cur.Version != it.ExpectedVersion {
			res.SkippedConflict = append(res.SkippedConflict, it.ID)
			continue
		}
		if action == "mark_done" && in.OnlyOutcomeDone && normalizeOutcomeKind(cur.OutcomeKind) != InboxOutcomeDone {
			res.SkippedConflict = append(res.SkippedConflict, it.ID)
			continue
		}

		nextState := cur.State
		nextReadAt := cur.ReadAt
		nextSnoozedUntil := cur.SnoozedUntil
		nextDoneAt := cur.DoneAt
		nextVer := cur.Version + 1

		switch action {
		case "mark_read":
			if nextReadAt == 0 {
				nextReadAt = nowMs
			}
		case "mark_unread":
			nextReadAt = 0
		case "mark_done":
			nextState = InboxDeliveryStateDone
			nextDoneAt = nowMs
			nextSnoozedUntil = 0
			if nextReadAt == 0 {
				nextReadAt = nowMs
			}
		case "reopen":
			nextState = InboxDeliveryStatePending
			nextDoneAt = 0
			nextSnoozedUntil = 0
		case "snooze":
			nextState = InboxDeliveryStateSnoozed
			nextSnoozedUntil = snoozedUntilMs
			nextDoneAt = 0
		case "unsnooze":
			nextState = InboxDeliveryStatePending
			nextSnoozedUntil = 0
		case "restore":
			rs := strings.TrimSpace(it.RestoreState)
			if rs == "" {
				rs = InboxDeliveryStatePending
			}
			switch rs {
			case InboxDeliveryStatePending, InboxDeliveryStateSnoozed, InboxDeliveryStateDone:
				nextState = rs
			default:
				return res, fmt.Errorf("invalid restore_state %q", rs)
			}
			if it.RestoreReadAt != nil {
				if *it.RestoreReadAt < 0 {
					nextReadAt = 0
				} else {
					nextReadAt = *it.RestoreReadAt
				}
			}
			switch nextState {
			case InboxDeliveryStatePending:
				nextSnoozedUntil = 0
				nextDoneAt = 0
			case InboxDeliveryStateSnoozed:
				nextDoneAt = 0
				var until int64
				if it.RestoreSnoozedUntil != nil {
					until = *it.RestoreSnoozedUntil
				}
				if until <= nowMs {
					// If the original snooze window already expired before Undo,
					// normalize cleanly back to pending.
					nextState = InboxDeliveryStatePending
					nextSnoozedUntil = 0
				} else {
					nextSnoozedUntil = until
				}
			case InboxDeliveryStateDone:
				nextSnoozedUntil = 0
				if nextDoneAt == 0 {
					nextDoneAt = nowMs
				}
			}
		default:
			return res, fmt.Errorf("invalid inbox delivery action %q", action)
		}

		uRes, err := tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = ?, read_at = ?, snoozed_until = ?, done_at = ?, version = ?
			 WHERE id = ? AND owner_id = ? AND version = ?`,
			nextState, nextReadAt, nextSnoozedUntil, nextDoneAt, nextVer,
			cur.ID, ownerID, cur.Version,
		)
		if err != nil {
			return res, err
		}
		if n, _ := uRes.RowsAffected(); n == 0 {
			res.SkippedConflict = append(res.SkippedConflict, it.ID)
			continue
		}

		res.Updated = append(res.Updated, InboxDeliveryUpdated{
			ID:               cur.ID,
			PrevState:        cur.State,
			PrevSnoozedUntil: cur.SnoozedUntil,
			PrevReadAt:       cur.ReadAt,
			Version:          nextVer,
		})
		cur.State = nextState
		cur.ReadAt = nextReadAt
		cur.SnoozedUntil = nextSnoozedUntil
		cur.DoneAt = nextDoneAt
		cur.Version = nextVer
		res.UpdatedRecords = append(res.UpdatedRecords, cur)
	}

	if in.Atomic && (in.HasSkippedBlocked || len(res.SkippedConflict) > 0 || len(res.SkippedNotFound) > 0) {
		res.Updated = make([]InboxDeliveryUpdated, 0)
		res.UpdatedRecords = make([]InboxDelivery, 0)
		return res, nil
	}

	if action == "mark_done" && len(res.Updated) > 0 {
		if _, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); err != nil {
			return res, err
		}
	}

	if err := tx.Commit(); err != nil {
		return res, err
	}
	return res, nil
}

func pruneUserInboxDeliveriesTx(ctx context.Context, tx *sql.Tx, ownerID, nowMs int64) (int64, error) {
	graceCutoff := nowMs - InboxDeliveryUndoGraceMs
	retentionCutoff := nowMs - InboxDeliveryDoneRetentionMs
	// Protect done rows archived within the last 60s so batch "done all"
	// (e.g. >200 items) remains 100% restorable during the 5s Undo window.
	res, err := tx.ExecContext(ctx,
		`DELETE FROM inbox_deliveries
		 WHERE owner_id = ?
		   AND state = 'done'
		   AND done_at < ?
		   AND (
		       (done_at > 0 AND done_at < ?)
		       OR id NOT IN (
		           SELECT id FROM inbox_deliveries
		           WHERE owner_id = ? AND state = 'done'
		           ORDER BY done_at DESC, id DESC
		           LIMIT ?
		       )
		   )`,
		ownerID, graceCutoff, retentionCutoff, ownerID, InboxDeliveryDoneMaxKeep,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	// Bounded cleanup of seen-event ledger: ONLY prune keys older than 30 days
	// AND beyond the newest 4000 keys per user.
	evCutoff := nowMs - InboxDeliveryEventRetentionMs
	_, _ = tx.ExecContext(ctx,
		`DELETE FROM inbox_delivery_events
		 WHERE owner_id = ?
		   AND seen_at < ?
		   AND rowid NOT IN (
		       SELECT rowid FROM inbox_delivery_events
		       WHERE owner_id = ?
		       ORDER BY seen_at DESC, rowid DESC
		       LIMIT ?
		   )`,
		ownerID, evCutoff, ownerID, InboxDeliveryEventMaxKeep,
	)
	return n, nil
}

// PruneUserInboxDeliveries deletes done deliveries older than 14 days or beyond
// the newest 200 done rows for ownerID (exempting rows archived within the last
// 60 seconds so Undo can restore batch operations). Pending and snoozed rows are
// never pruned.
func (s *Store) PruneUserInboxDeliveries(ctx context.Context, ownerID, nowMs int64) (int64, error) {
	if ownerID <= 0 {
		return 0, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	n, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// MarkInboxDeliveryReadByTurn synchronizes Chat Workbench /seen with
// inbox_deliveries:
//   - When allowAutoArchive is true and an exact turnMark (or exited instanceID)
//     matches pending normal 'done' deliveries, it auto-archives them into Recent
//     (state = 'done', done_at = nowMs, preserving an earlier read_at if already
//     previewed) and prunes excess done history.
//   - When allowAutoArchive is false (e.g. turnMark was synthesized from the
//     scope watermark because the caller supplied an empty turnMark), or for
//     failure outcomes ('failed', 'rate_limit', 'abnormal_exit'), active
//     'snoozed' rows, and empty-turnMark fallbacks, it NEVER auto-archives; it
//     only sets read_at = nowMs where read_at = 0 while preserving state.
func (s *Store) MarkInboxDeliveryReadByTurn(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, turnMark, agentSession, instanceID string,
	isExited bool,
	allowAutoArchive bool,
	nowMs int64,
) (int64, error) {
	if ownerID <= 0 || hostID <= 0 {
		return 0, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var total int64
	var archivedAny bool

	switch {
	case isExited && instanceID != "":
		// Match both standalone exited deliveries (event_key="exit:<inst>") and
		// same-turn merged failure+exit deliveries (turn_mark="exit:<inst>"),
		// never touching earlier non-merged turns of the same instance.
		exitKey := "exit:" + instanceID
		if allowAutoArchive {
			resDone, err := tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET state = 'done', done_at = ?,
				     read_at = CASE WHEN read_at > 0 THEN read_at ELSE ? END,
				     version = version + 1
				 WHERE owner_id = ? AND host_id = ?
				   AND (event_key = ? OR turn_mark = ?)
				   AND state = 'pending' AND outcome_kind = 'done'`,
				nowMs, nowMs, ownerID, hostID, exitKey, exitKey,
			)
			if err != nil {
				return 0, err
			}
			if n, _ := resDone.RowsAffected(); n > 0 {
				total += n
				archivedAny = true
			}
		}
		resRead, err := tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET read_at = ?, version = version + 1
			 WHERE owner_id = ? AND host_id = ?
			   AND (event_key = ? OR turn_mark = ?)
			   AND read_at = 0`,
			nowMs, ownerID, hostID, exitKey, exitKey,
		)
		if err != nil {
			return 0, err
		}
		if n, _ := resRead.RowsAffected(); n > 0 {
			total += n
		}
	case turnMark != "" && server != "" && pane != "":
		if allowAutoArchive {
			resDone, err := tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET state = 'done', done_at = ?,
				     read_at = CASE WHEN read_at > 0 THEN read_at ELSE ? END,
				     version = version + 1
				 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND turn_mark = ?
				   AND state = 'pending' AND outcome_kind = 'done'`,
				nowMs, nowMs, ownerID, hostID, server, pane, turnMark,
			)
			if err != nil {
				return 0, err
			}
			if n, _ := resDone.RowsAffected(); n > 0 {
				total += n
				archivedAny = true
			}
		}
		resRead, err := tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET read_at = ?, version = version + 1
			 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND turn_mark = ?
			   AND read_at = 0`,
			nowMs, ownerID, hostID, server, pane, turnMark,
		)
		if err != nil {
			return 0, err
		}
		if n, _ := resRead.RowsAffected(); n > 0 {
			total += n
		}
	case server != "" && pane != "":
		// Fallback when turnMark is absent: select the single latest delivery
		// on this pane (including already-archived 'done' rows) and apply
		// AND state IN ('pending', 'snoozed') AND read_at = 0 in the outer
		// UPDATE so an already-read/archived latest turn (e.g. seq:3) is never
		// skipped to mark an older unread turn (e.g. seq:2), and NEVER auto-archive.
		var res sql.Result
		if agentSession != "" {
			res, err = tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET read_at = ?, version = version + 1
				 WHERE id = (
				     SELECT id FROM inbox_deliveries
				     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
				       AND (agent_session = '' OR agent_session = ?)
				     ORDER BY created_at DESC, id DESC
				     LIMIT 1
				 ) AND state IN ('pending', 'snoozed') AND read_at = 0`,
				nowMs, ownerID, hostID, server, pane, agentSession,
			)
		} else {
			res, err = tx.ExecContext(ctx,
				`UPDATE inbox_deliveries
				 SET read_at = ?, version = version + 1
				 WHERE id = (
				     SELECT id FROM inbox_deliveries
				     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
				     ORDER BY created_at DESC, id DESC
				     LIMIT 1
				 ) AND state IN ('pending', 'snoozed') AND read_at = 0`,
				nowMs, ownerID, hostID, server, pane,
			)
		}
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += n
		}
	default:
		return 0, nil
	}

	if archivedAny {
		if _, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return total, nil
}

// MarkInboxDeliveryUnreadByEventKey resets read_at = 0 on the exact matching
// exited delivery row (standalone event_key="exit:<inst>" or same-turn merged
// turn_mark="exit:<inst>") when POST /api/exited-agents/unread is invoked.
func (s *Store) MarkInboxDeliveryUnreadByEventKey(ctx context.Context, ownerID, hostID int64, eventKey string) (int64, error) {
	if ownerID <= 0 || hostID <= 0 || eventKey == "" {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE inbox_deliveries
		 SET read_at = 0, version = version + 1
		 WHERE owner_id = ? AND host_id = ? AND (event_key = ? OR turn_mark = ?) AND read_at != 0`,
		ownerID, hostID, eventKey, eventKey,
	)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func markInboxDeliveriesDoneByPaneTx(
	ctx context.Context,
	tx *sql.Tx,
	ownerID, hostID int64,
	server, pane, turnMark, agentSession string,
	nowMs int64,
) (int64, error) {
	if ownerID <= 0 || hostID <= 0 || pane == "" {
		return 0, nil
	}
	var res sql.Result
	var err error
	switch {
	case turnMark != "" && server != "":
		res, err = tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done', done_at = ?, snoozed_until = 0,
			     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
			     version = version + 1
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			       AND state = 'pending' AND turn_mark = ?
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			nowMs, nowMs, ownerID, hostID, server, pane, turnMark,
		)
	case turnMark != "":
		res, err = tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done', done_at = ?, snoozed_until = 0,
			     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
			     version = version + 1
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND pane = ?
			       AND state = 'pending' AND turn_mark = ?
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			nowMs, nowMs, ownerID, hostID, pane, turnMark,
		)
	case server != "" && agentSession != "":
		res, err = tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done', done_at = ?, snoozed_until = 0,
			     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
			     version = version + 1
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			       AND state = 'pending' AND (agent_session = '' OR agent_session = ?)
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			nowMs, nowMs, ownerID, hostID, server, pane, agentSession,
		)
	case server != "":
		res, err = tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done', done_at = ?, snoozed_until = 0,
			     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
			     version = version + 1
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			       AND state = 'pending'
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			nowMs, nowMs, ownerID, hostID, server, pane,
		)
	default:
		res, err = tx.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET state = 'done', done_at = ?, snoozed_until = 0,
			     read_at = CASE WHEN read_at = 0 THEN ? ELSE read_at END,
			     version = version + 1
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND pane = ?
			       AND state = 'pending'
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			nowMs, nowMs, ownerID, hostID, pane,
		)
	}
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// MarkInboxDeliveriesDoneByPane marks ONLY the single exact matching pending
// delivery for a pane as done (used by legacy POST /api/inbox/mark-outcomes-read
// compatibility). When turnMark is non-empty, ONLY rows with turn_mark = turnMark
// match; when turnMark is empty, ONLY the single newest pending row for that
// pane/session is archived so older turns on the same pane are never swept away.
func (s *Store) MarkInboxDeliveriesDoneByPane(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, turnMark, agentSession string,
	nowMs int64,
) (int64, error) {
	if ownerID <= 0 || hostID <= 0 || pane == "" {
		return 0, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	n, err := markInboxDeliveriesDoneByPaneTx(ctx, tx, ownerID, hostID, server, pane, turnMark, agentSession, nowMs)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		if _, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// BatchMarkOutcomesReadAndSyncDeliveries atomically updates agent_seen and
// archives at most one matching pending inbox_delivery per unique item within
// the same SQLite write transaction. Duplicate entries in the same batch or
// concurrent retries carrying the same read_cursor with an empty turn_mark are
// deduplicated atomically so older pending deliveries are never swept away.
func (s *Store) BatchMarkOutcomesReadAndSyncDeliveries(ctx context.Context, ownerID int64, items []OutcomeReadItem, nowMs int64) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	type batchDedupKey struct {
		hostID     int64
		server     string
		pane       string
		effMark    string
		readCursor string
	}
	seenDeliv := make(map[batchDedupKey]struct{}, len(items))
	marked := 0
	anyArchived := false

	for _, it := range items {
		if it.HostID <= 0 || it.Pane == "" {
			continue
		}
		at := it.At
		if at <= 0 {
			at = nowMs
		}
		ver := it.Version
		if ver <= 0 {
			ver = NextSeenVersion(0, s.now())
		}
		effMark := strings.TrimSpace(it.DeliveryTurnMark)

		// Atomically check inside the write transaction whether this empty-mark
		// read_cursor was already persisted in agent_seen before updating it.
		skipDeliv := false
		if effMark == "" && it.ReadCursor != "" {
			var prevUnread int
			var prevCursor string
			qerr := tx.QueryRowContext(ctx,
				`SELECT unread, read_cursor FROM agent_seen
				 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?`,
				ownerID, it.HostID, it.Server, it.Pane,
			).Scan(&prevUnread, &prevCursor)
			if qerr == nil && prevUnread == 0 && prevCursor != "" && prevCursor == it.ReadCursor {
				skipDeliv = true
			} else if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
				return 0, qerr
			}
		}

		res, err := tx.ExecContext(ctx,
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, 0, ?)
			 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
			   session     = CASE WHEN excluded.session != '' THEN excluded.session ELSE agent_seen.session END,
			   seen_at     = MAX(agent_seen.seen_at, excluded.seen_at),
			   mark        = CASE WHEN excluded.mark != '' THEN excluded.mark ELSE agent_seen.mark END,
			   unread      = 0,
			   read_cursor = CASE WHEN excluded.read_cursor != '' THEN excluded.read_cursor ELSE agent_seen.read_cursor END,
			   version     = CASE WHEN excluded.version > agent_seen.version THEN excluded.version ELSE agent_seen.version + 1 END`,
			ownerID, it.HostID, it.Server, it.Pane, it.Session, at, it.Mark, ver, it.ReadCursor,
		)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			marked++
		}

		dk := batchDedupKey{
			hostID:     it.HostID,
			server:     it.Server,
			pane:       it.Pane,
			effMark:    effMark,
			readCursor: it.ReadCursor,
		}
		if !skipDeliv {
			if _, dup := seenDeliv[dk]; !dup {
				seenDeliv[dk] = struct{}{}
				n, derr := markInboxDeliveriesDoneByPaneTx(ctx, tx, ownerID, it.HostID, it.Server, it.Pane, effMark, it.Session, nowMs)
				if derr != nil {
					return 0, derr
				}
				if n > 0 {
					anyArchived = true
				}
			}
		}
	}

	if anyArchived {
		if _, err := pruneUserInboxDeliveriesTx(ctx, tx, ownerID, nowMs); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return marked, nil
}

// EnrichInboxDeliverySummary non-destructively fills a richer summary on an
// existing delivery row (e.g. after async log tail extraction).
func (s *Store) EnrichInboxDeliverySummary(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, turnMark, agentSession, summary string,
) (bool, error) {
	if ownerID <= 0 || hostID <= 0 || pane == "" || summary == "" {
		return false, nil
	}
	var res sql.Result
	var err error
	if server != "" && turnMark != "" {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET summary = ?
			 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND turn_mark = ?
			   AND (summary = '' OR length(summary) < length(?))`,
			summary, ownerID, hostID, server, pane, turnMark, summary,
		)
	} else if server != "" {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET summary = ?
			 WHERE id = (
			     SELECT id FROM inbox_deliveries
			     WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			       AND (? = '' OR agent_session = '' OR agent_session = ?)
			       AND (summary = '' OR length(summary) < length(?))
			     ORDER BY created_at DESC, id DESC
			     LIMIT 1
			 )`,
			summary, ownerID, hostID, server, pane, agentSession, agentSession, summary,
		)
	} else {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// EnrichActiveInboxDeliveryFromConvo opportunistically enriches the newest
// active non-crash delivery for (ownerID, hostID, server, pane) from an
// already-loaded conversation view without bumping optimistic-lock version.
// It upgrades fallback/shell/slug titles, fills empty summaries ONLY when
// turnMark matches the row's turn_mark and snapshot/reply freshness holds, and
// fills an empty agent_session ONLY when turn_mark matches, snapshot freshness
// holds, and no other active row on the pane owns that agent_session.
// Returns (true, nil) only when at least one column changed.
func (s *Store) EnrichActiveInboxDeliveryFromConvo(
	ctx context.Context,
	ownerID, hostID int64,
	server, pane, agentSession, turnMark, cwd, title, summary string,
	snapAtMs, replyAtMs int64,
) (bool, error) {
	server = strings.TrimSpace(server)
	pane = strings.TrimSpace(pane)
	agentSession = normalizeDeliveryAgentSessionFilter(agentSession)
	turnMark = strings.TrimSpace(turnMark)
	cwd = strings.TrimSpace(cwd)
	title = strings.TrimSpace(title)
	summary = strings.TrimSpace(summary)
	if ownerID <= 0 || hostID <= 0 || server == "" || pane == "" {
		return false, nil
	}
	if title == "" && summary == "" && agentSession == "" {
		return false, nil
	}

	var id, curCreatedAt int64
	var curTurnMark, curSession, curTitle, curCwd, curSummary string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, turn_mark, agent_session, title, cwd, summary, created_at
		 FROM inbox_deliveries
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
		   AND state IN ('pending', 'snoozed')
		   AND outcome_kind != 'abnormal_exit'
		   AND (? = '' OR agent_session = '' OR agent_session = ?)
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`,
		ownerID, hostID, server, pane, agentSession, agentSession,
	).Scan(&id, &curTurnMark, &curSession, &curTitle, &curCwd, &curSummary, &curCreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	effCwd := firstNonEmpty(cwd, curCwd)
	nextTitle := curTitle
	nextSummary := curSummary
	nextSession := curSession
	changed := false

	sameTurnOK := turnMark != "" && curTurnMark == turnMark
	freshSnap := snapAtMs <= 0 || curCreatedAt <= snapAtMs
	if sameTurnOK && freshSnap && title != "" && !convo.IsShellLaunchTitle(title) && !isFallbackOrShellTitle(title, effCwd) && isFallbackOrShellTitle(curTitle, effCwd) {
		nextTitle = title
		changed = true
	}
	if sameTurnOK && freshSnap && strings.TrimSpace(curSummary) == "" && summary != "" &&
		(replyAtMs <= 0 || curCreatedAt <= 0 || replyAtMs+15000 >= curCreatedAt) {
		nextSummary = summary
		changed = true
	}
	upgradeSession := false
	if sameTurnOK && freshSnap && strings.TrimSpace(curSession) == "" && agentSession != "" {
		var dup int
		qerr := s.db.QueryRowContext(ctx,
			`SELECT 1 FROM inbox_deliveries
			 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			   AND id != ?
			   AND state IN ('pending', 'snoozed')
			   AND outcome_kind != 'abnormal_exit'
			   AND agent_session = ?
			 LIMIT 1`,
			ownerID, hostID, server, pane, id, agentSession,
		).Scan(&dup)
		if errors.Is(qerr, sql.ErrNoRows) {
			nextSession = agentSession
			upgradeSession = true
			changed = true
		} else if qerr != nil {
			return false, qerr
		}
	}
	if !changed {
		return false, nil
	}

	var res sql.Result
	if upgradeSession {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET title = ?, summary = ?, agent_session = ?
			 WHERE id = ? AND owner_id = ?
			   AND state IN ('pending', 'snoozed')
			   AND outcome_kind != 'abnormal_exit'
			   AND turn_mark = ? AND created_at = ? AND title = ? AND summary = ? AND agent_session = ?
			   AND NOT EXISTS (
			       SELECT 1 FROM inbox_deliveries
			       WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ?
			         AND id != ?
			         AND state IN ('pending', 'snoozed')
			         AND outcome_kind != 'abnormal_exit'
			         AND agent_session = ?
			   )`,
			nextTitle, nextSummary, nextSession,
			id, ownerID,
			curTurnMark, curCreatedAt, curTitle, curSummary, curSession,
			ownerID, hostID, server, pane, id, nextSession,
		)
	} else {
		res, err = s.db.ExecContext(ctx,
			`UPDATE inbox_deliveries
			 SET title = ?, summary = ?, agent_session = ?
			 WHERE id = ? AND owner_id = ?
			   AND state IN ('pending', 'snoozed')
			   AND outcome_kind != 'abnormal_exit'
			   AND turn_mark = ? AND created_at = ? AND title = ? AND summary = ? AND agent_session = ?`,
			nextTitle, nextSummary, nextSession,
			id, ownerID,
			curTurnMark, curCreatedAt, curTitle, curSummary, curSession,
		)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
