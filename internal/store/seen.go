package store

import (
	"context"
	"time"
)

// AgentSeen is the last time a user looked at one herdr pane's finished
// agent on the agents page: which agent session was running there, when it
// was looked at (unix milliseconds, gateway clock), and herdr's mark of the
// status that was looked at (empty where herdr did not name it).
// Unread is true when the user explicitly marked the pane as unread (persisted
// per-user across devices until opened again or a new turn begins).
// Version is a per-(user, host, server, pane) monotonic write version used for
// conditional updates so stale concurrent requests cannot overwrite newer state.
type AgentSeen struct {
	Session string
	At      int64
	Mark    string
	Unread  bool
	Version int64
}

// AgentsSeen returns what a user has looked at on one herdr server, by pane,
// dropping seen entries older than since (unix ms; 0 keeps all) while keeping
// explicitly unread rows.
func (s *Store) AgentsSeen(ctx context.Context, ownerID, hostID int64, server string, since int64) (map[string]AgentSeen, error) {
	if since > 0 {
		_, _ = s.db.ExecContext(ctx,
			`DELETE FROM agent_seen WHERE owner_id = ? AND host_id = ? AND server = ? AND seen_at < ? AND unread = 0`,
			ownerID, hostID, server, since,
		)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT pane, session, seen_at, mark, unread, version
		 FROM agent_seen
		 WHERE owner_id = ? AND host_id = ? AND server = ? AND (seen_at >= ? OR unread = 1)`,
		ownerID, hostID, server, since,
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
		if err := rows.Scan(&pane, &a.Session, &a.At, &a.Mark, &unreadInt, &a.Version); err != nil {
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
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
			   session = excluded.session,
			   seen_at = excluded.seen_at,
			   mark    = excluded.mark,
			   unread  = excluded.unread,
			   version = excluded.version
			 WHERE excluded.version > agent_seen.version`,
			ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt, a.Version,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET
		   session = excluded.session,
		   seen_at = excluded.seen_at,
		   mark    = excluded.mark,
		   unread  = excluded.unread
		 WHERE agent_seen.version = 0 AND excluded.seen_at > agent_seen.seen_at`,
		ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt,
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
			`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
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
		`INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread, version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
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

// PruneAgentSeen drops entries older than olderThan (unix ms) that are not
// explicitly marked unread.
func (s *Store) PruneAgentSeen(ctx context.Context, olderThan int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_seen WHERE seen_at < ? AND unread = 0`, olderThan)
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
