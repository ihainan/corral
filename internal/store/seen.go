package store

import "context"

// AgentSeen is when a pane's agent "done" was last looked at (or explicitly
// marked unread), and of which agent session.
type AgentSeen struct {
	Session string
	At      int64  // (unix ms)
	Mark    string // which status of herdr's it was ("" where not known)
	Unread  bool   // explicitly marked as unread by this user
}

// AgentsSeen gives what was looked at of a herdr server's panes (server:
// which machine and socket), none older than since (unix ms); the older are
// let go.
func (s *Store) AgentsSeen(ctx context.Context, ownerID, hostID int64, server string, since int64) (map[string]AgentSeen, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_seen WHERE owner_id = ? AND host_id = ? AND server = ? AND seen_at < ?`, ownerID, hostID, server, since); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT pane, session, seen_at, mark, unread FROM agent_seen WHERE owner_id = ? AND host_id = ? AND server = ?`, ownerID, hostID, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AgentSeen{}
	for rows.Next() {
		var pane string
		var a AgentSeen
		var unreadInt int
		if err := rows.Scan(&pane, &a.Session, &a.At, &a.Mark, &unreadInt); err != nil {
			return nil, err
		}
		a.Unread = unreadInt != 0
		out[pane] = a
	}
	return out, rows.Err()
}

// SetAgentSeen notes a pane's agent "done" looked at (or explicitly marked
// unread when a.Unread is true). Out-of-order older writes do not overwrite a
// newer timestamp; within the same millisecond a state transition (seen <-> unread)
// still takes effect while identical-kind ties keep the first write.
func (s *Store) SetAgentSeen(ctx context.Context, ownerID, hostID int64, server, pane string, a AgentSeen) error {
	unreadInt := 0
	if a.Unread {
		unreadInt = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_seen (owner_id, host_id, server, pane, session, seen_at, mark, unread) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_id, host_id, server, pane) DO UPDATE SET session = excluded.session, seen_at = excluded.seen_at, mark = excluded.mark, unread = excluded.unread
		WHERE excluded.seen_at > agent_seen.seen_at OR (excluded.seen_at = agent_seen.seen_at AND excluded.unread != agent_seen.unread)`,
		ownerID, hostID, server, pane, a.Session, a.At, a.Mark, unreadInt)
	return err
}

// SetAgentUnread explicitly marks a completed agent pane as unread for ownerID.
func (s *Store) SetAgentUnread(ctx context.Context, ownerID, hostID int64, server, pane string, a AgentSeen) error {
	a.Unread = true
	return s.SetAgentSeen(ctx, ownerID, hostID, server, pane, a)
}
