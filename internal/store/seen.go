package store

import (
	"context"
	"time"
)

// AgentSeen is the last time a user looked at one herdr/tmux pane's finished
// agent on the agents page: which agent session was running there, when it
// was looked at (unix milliseconds, gateway clock), and herdr's mark of the
// status that was looked at (empty where herdr did not name it).
// Unread is true when the user explicitly marked the pane as unread (persisted
// per-user across devices until opened again or a new turn begins).
// Version is a per-(user, host, server, pane) monotonic write version used for
// conditional updates so stale concurrent requests cannot overwrite newer state.
// SnoozedUntil is the unix ms deadline until which a running parent agent is
// snoozed in Focus Inbox (0 = not snoozed).
// ReadCursor records the last archived outcome cursor for Focus Inbox.
type AgentSeen struct {
	Session      string
	At           int64
	Mark         string
	Unread       bool
	Version      int64
	SnoozedUntil int64
	ReadCursor   string
}

// InboxSeenState is one persisted Focus Inbox snooze / read-cursor record
// returned by ListUserInboxSeenStates across all of a user's hosts and servers.
type InboxSeenState struct {
	HostID       int64  `json:"host_id"`
	Server       string `json:"server"`
	Pane         string `json:"pane"`
	Session      string `json:"session"`
	At           int64  `json:"seen_at"`
	Mark         string `json:"mark"`
	Unread       bool   `json:"unread"`
	Version      int64  `json:"version"`
	SnoozedUntil int64  `json:"snoozed_until"`
	ReadCursor   string `json:"read_cursor"`
}

// OutcomeReadItem describes one finished outcome card to mark as read in batch.
type OutcomeReadItem struct {
	HostID           int64
	Server           string
	Pane             string
	Session          string
	Mark             string
	DeliveryTurnMark string
	ReadCursor       string
	At               int64
	Version          int64
}

// AgentsSeen returns what a user has looked at on one herdr server, by pane,
// dropping seen entries older than since (unix ms; 0 keeps all) while keeping
// explicitly unread rows and actively snoozed rows.
func (s *Store) AgentsSeen(ctx context.Context, ownerID, hostID int64, server string, since int64) (map[string]AgentSeen, error) {
	nowMs := s.now().UnixMilli()
	if since > 0 {
		_, _ = s.db.ExecContext(ctx,
			`DELETE FROM agent_seen
			 WHERE owner_id = ? AND host_id = ? AND server = ?
			   AND seen_at < ? AND unread = 0 AND snoozed_until <= ?`,
			ownerID, hostID, server, since, nowMs,
		)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor
		 FROM agent_seen
		 WHERE owner_id = ? AND host_id = ? AND server = ?
		   AND (seen_at >= ? OR unread = 1 OR snoozed_until > ?)`,
		ownerID, hostID, server, since, nowMs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AgentSeen{}
	for rows.Next() {
		var pane string
		var a AgentSeen
		var unreadInt int
		if err := rows.Scan(&pane, &a.Session, &a.At, &a.Mark, &unreadInt, &a.Version, &a.SnoozedUntil, &a.ReadCursor); err != nil {
			return nil, err
		}
		a.Unread = unreadInt != 0
		out[pane] = a
	}
	return out, rows.Err()
}

// SetAgentSeen records that a user looked at a pane (or updated its explicit
// unread state). When a.Version > 0, the upsert is conditional on
// excluded.version > agent_seen.version so an out-of-order stale write can
// never overwrite a newer seen/unread state. When a.Version == 0 (legacy
// callers), the update preserves the existing seen_at > agent_seen.seen_at guard.
func (s *Store) SetAgentSeen(ctx context.Context, ownerID, hostID int64, server, pane string, a AgentSeen) error {
	unreadInt := 0
	if a.Unread {
		unreadInt = 1
	}
	if a.Version > 0 {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
			   session       = excluded.session,
			   seen_at       = excluded.seen_at,
			   mark          = excluded.mark,
			   unread        = excluded.unread,
			   version       = excluded.version,
			   snoozed_until = CASE WHEN excluded.snoozed_until > 0 THEN excluded.snoozed_until ELSE agent_seen.snoozed_until END,
			   read_cursor   = CASE WHEN excluded.read_cursor != '' THEN excluded.read_cursor ELSE agent_seen.read_cursor END
			 WHERE excluded.version > agent_seen.version`,
			ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt, a.Version, a.SnoozedUntil, a.ReadCursor,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
		 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
		   session       = excluded.session,
		   seen_at       = excluded.seen_at,
		   mark          = excluded.mark,
		   unread        = excluded.unread,
		   snoozed_until = CASE WHEN excluded.snoozed_until > 0 THEN excluded.snoozed_until ELSE agent_seen.snoozed_until END,
		   read_cursor   = CASE WHEN excluded.read_cursor != '' THEN excluded.read_cursor ELSE agent_seen.read_cursor END
		 WHERE agent_seen.version = 0 AND excluded.seen_at > agent_seen.seen_at`,
		ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt, a.SnoozedUntil, a.ReadCursor,
	)
	return err
}

// SetAgentUnread updates the explicit unread flag (creating the row if absent)
// for a user's pane, guarded by monotonic version > agent_seen.version when
// a.Version > 0 so stale requests cannot clobber newer seen/unread updates.
func (s *Store) SetAgentUnread(ctx context.Context, ownerID, hostID int64, server, pane string, a AgentSeen) error {
	unreadInt := 1
	if !a.Unread {
		unreadInt = 0
	}
	if a.At <= 0 {
		a.At = s.now().UnixMilli()
	}
	if a.Version > 0 {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '')
			 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
			   session = CASE WHEN excluded.session != '' THEN excluded.session ELSE agent_seen.session END,
			   mark    = CASE WHEN excluded.mark != '' THEN excluded.mark ELSE agent_seen.mark END,
			   seen_at = MAX(agent_seen.seen_at, excluded.seen_at),
			   unread  = excluded.unread,
			   version = excluded.version
			 WHERE excluded.version > agent_seen.version`,
			ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt, a.Version,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, '')
		 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
		   session = CASE WHEN excluded.session != '' THEN excluded.session ELSE agent_seen.session END,
		   mark    = CASE WHEN excluded.mark != '' THEN excluded.mark ELSE agent_seen.mark END,
		   seen_at = MAX(agent_seen.seen_at, excluded.seen_at),
		   unread  = excluded.unread
		 WHERE agent_seen.version = 0`,
		ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt,
	)
	return err
}

// ListUserInboxSeenStates returns persisted snooze, unread, and read-cursor
// state across all (host_id, server, pane) entries belonging to ownerID.
// Any snoozed_until <= nowMs is normalized to 0 in the returned structs.
func (s *Store) ListUserInboxSeenStates(ctx context.Context, ownerID int64, nowMs int64) ([]InboxSeenState, error) {
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor
		 FROM agent_seen
		 WHERE owner_id = ?
		   AND (snoozed_until > ? OR unread = 1 OR read_cursor != '' OR seen_at > 0)
		 ORDER BY host_id ASC, server ASC, pane ASC`,
		ownerID, nowMs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]InboxSeenState, 0)
	for rows.Next() {
		var st InboxSeenState
		var unreadInt int
		if err := rows.Scan(
			&st.HostID, &st.Server, &st.Pane, &st.Session,
			&st.At, &st.Mark, &unreadInt, &st.Version,
			&st.SnoozedUntil, &st.ReadCursor,
		); err != nil {
			return nil, err
		}
		st.Unread = unreadInt != 0
		if st.SnoozedUntil <= nowMs {
			st.SnoozedUntil = 0
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// SetAgentSnooze sets or clears snoozed_until (unix ms; 0 = unsnooze) for a
// user's pane, guarded by monotonic version > agent_seen.version when version > 0.
func (s *Store) SetAgentSnooze(ctx context.Context, ownerID, hostID int64, server, pane, session string, snoozedUntilMs, version int64) error {
	nowMs := s.now().UnixMilli()
	if snoozedUntilMs < 0 {
		snoozedUntilMs = 0
	}
	if version > 0 {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
			 VALUES (?, ?, ?, ?, ?, ?, '', 0, ?, ?, '')
			 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
			   session       = CASE WHEN excluded.session != '' THEN excluded.session ELSE agent_seen.session END,
			   seen_at       = MAX(agent_seen.seen_at, excluded.seen_at),
			   snoozed_until = excluded.snoozed_until,
			   version       = excluded.version
			 WHERE excluded.version > agent_seen.version`,
			ownerID, hostID, server, pane, session, nowMs, version, snoozedUntilMs,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version, snoozed_until, read_cursor)
		 VALUES (?, ?, ?, ?, ?, ?, '', 0, 0, ?, '')
		 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
		   session       = CASE WHEN excluded.session != '' THEN excluded.session ELSE agent_seen.session END,
		   seen_at       = MAX(agent_seen.seen_at, excluded.seen_at),
		   snoozed_until = excluded.snoozed_until
		 WHERE agent_seen.version = 0`,
		ownerID, hostID, server, pane, session, nowMs, snoozedUntilMs,
	)
	return err
}

// ClearAgentSnooze clears snoozed_until = 0 for an existing snoozed pane (used
// for automatic wake when a parent agent or one of its child Workers enters
// waiting/blocked/abnormal error). When server == "", clears only legacy
// empty-server rows (server = ”) on (ownerID, hostID, pane) so it never
// clears a snooze belonging to another canonical multi-socket server.
// Reports whether at least one row was woken.
func (s *Store) ClearAgentSnooze(ctx context.Context, ownerID, hostID int64, server, pane string, version int64) (bool, error) {
	if pane == "" {
		return false, nil
	}
	var res interface {
		RowsAffected() (int64, error)
	}
	var err error
	if server != "" {
		if version > 0 {
			res, err = s.db.ExecContext(ctx,
				`UPDATE agent_seen
				 SET snoozed_until = 0,
				     version = CASE WHEN ? > version THEN ? ELSE version + 1 END
				 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND snoozed_until > 0`,
				version, version, ownerID, hostID, server, pane,
			)
		} else {
			res, err = s.db.ExecContext(ctx,
				`UPDATE agent_seen
				 SET snoozed_until = 0
				 WHERE owner_id = ? AND host_id = ? AND server = ? AND pane = ? AND snoozed_until > 0`,
				ownerID, hostID, server, pane,
			)
		}
	} else {
		if version > 0 {
			res, err = s.db.ExecContext(ctx,
				`UPDATE agent_seen
				 SET snoozed_until = 0,
				     version = CASE WHEN ? > version THEN ? ELSE version + 1 END
				 WHERE owner_id = ? AND host_id = ? AND server = '' AND pane = ? AND snoozed_until > 0`,
				version, version, ownerID, hostID, pane,
			)
		} else {
			res, err = s.db.ExecContext(ctx,
				`UPDATE agent_seen
				 SET snoozed_until = 0
				 WHERE owner_id = ? AND host_id = ? AND server = '' AND pane = ? AND snoozed_until > 0`,
				ownerID, hostID, pane,
			)
		}
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// HasActiveSnooze reports whether ownerID currently has any active snoozed
// panes on hostID (used to avoid unnecessary DB writes during normal polls).
func (s *Store) HasActiveSnooze(ctx context.Context, ownerID, hostID int64, nowMs int64) (bool, error) {
	if nowMs <= 0 {
		nowMs = s.now().UnixMilli()
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM agent_seen WHERE owner_id = ? AND host_id = ? AND snoozed_until > ? LIMIT 1`,
		ownerID, hostID, nowMs,
	).Scan(&one)
	if err != nil {
		return false, nil
	}
	return one == 1, nil
}

// BatchMarkOutcomesRead marks one or more finished outcome items as read in a
// single transaction, clearing unread = 0 and persisting seen_at, mark,
// read_cursor, and monotonic version. Callers must exclude any hard-ask/blocked
// items before calling this method.
func (s *Store) BatchMarkOutcomesRead(ctx context.Context, ownerID int64, items []OutcomeReadItem) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	nowMs := s.now().UnixMilli()
	marked := 0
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
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return marked, nil
}

// PruneAgentSeen drops entries older than olderThan (unix ms) that are neither
// explicitly marked unread nor actively snoozed (snoozed_until > now).
func (s *Store) PruneAgentSeen(ctx context.Context, olderThan int64) error {
	nowMs := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM agent_seen WHERE seen_at < ? AND unread = 0 AND snoozed_until <= ?`,
		olderThan, nowMs,
	)
	return err
}

// NextSeenVersion returns a monotonic version >= prev+1 seeded by current time.
func NextSeenVersion(prev int64, now time.Time) int64 {
	v := now.UnixMicro()
	if v <= prev {
		return prev + 1
	}
	return v
}
