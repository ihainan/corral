package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	claudeProcSessionMaxAge    = 7 * 24 * time.Hour
	claudeProcSessionMaxPerUsr = 4096
)

// ClaudeProcSession records an observation that a specific live Claude Code
// process (bound to owner, host, host_config, host boot_id, herdr instance,
// terminal_id, pid, and proc_start) held session_id as its active session.
type ClaudeProcSession struct {
	OwnerID       int64
	HostID        int64
	HostConfig    string
	BootID        string
	HerdrInstance string
	TerminalID    string
	PID           int64
	ProcStart     int64
	SessionID     string
	ObservedAt    int64 // unix ms
}

func (c ClaudeProcSession) valid() bool {
	return c.OwnerID > 0 &&
		c.HostID > 0 &&
		strings.TrimSpace(c.HostConfig) != "" &&
		strings.TrimSpace(c.BootID) != "" &&
		strings.TrimSpace(c.HerdrInstance) != "" &&
		strings.TrimSpace(c.TerminalID) != "" &&
		c.PID > 0 &&
		c.ProcStart > 0 &&
		strings.TrimSpace(c.SessionID) != ""
}

func (c ClaudeProcSession) normalized() ClaudeProcSession {
	c.HostConfig = strings.TrimSpace(c.HostConfig)
	c.BootID = strings.ToLower(strings.TrimSpace(c.BootID))
	c.HerdrInstance = strings.TrimSpace(c.HerdrInstance)
	c.TerminalID = strings.TrimSpace(c.TerminalID)
	c.SessionID = strings.ToLower(strings.TrimSpace(c.SessionID))
	return c
}

// RecordClaudeProcSession persists an observation that a live Claude Code
// process held SessionID as its current session, keeping the table bounded by
// age and per-owner row count.
func (s *Store) RecordClaudeProcSession(ctx context.Context, rec ClaudeProcSession) error {
	rec = rec.normalized()
	if !rec.valid() {
		return nil
	}
	nowMs := s.now().UnixMilli()
	if rec.ObservedAt <= 0 {
		rec.ObservedAt = nowMs
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO claude_proc_sessions (
			owner_id, host_id, host_config, boot_id, herdr_instance, terminal_id,
			pid, proc_start, session_id, observed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_id, host_id, host_config, boot_id, herdr_instance, terminal_id, pid, proc_start, session_id)
		DO UPDATE SET observed_at = CASE
			WHEN excluded.observed_at > claude_proc_sessions.observed_at THEN excluded.observed_at
			ELSE claude_proc_sessions.observed_at
		END`,
		rec.OwnerID, rec.HostID, rec.HostConfig, rec.BootID, rec.HerdrInstance, rec.TerminalID,
		rec.PID, rec.ProcStart, rec.SessionID, rec.ObservedAt,
	); err != nil {
		return err
	}
	cutoff := nowMs - claudeProcSessionMaxAge.Milliseconds()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM claude_proc_sessions WHERE observed_at < ?`, cutoff)
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM claude_proc_sessions
		WHERE rowid IN (
			SELECT rowid FROM claude_proc_sessions
			WHERE owner_id = ?
			ORDER BY observed_at DESC
			LIMIT -1 OFFSET ?
		)`, rec.OwnerID, claudeProcSessionMaxPerUsr)
	return nil
}

// HasClaudeProcSession reports whether rec's exact bound process identity was
// previously observed holding rec.SessionID as its active session.
func (s *Store) HasClaudeProcSession(ctx context.Context, rec ClaudeProcSession) (bool, error) {
	rec = rec.normalized()
	if !rec.valid() {
		return false, nil
	}
	cutoff := s.now().Add(-claudeProcSessionMaxAge).UnixMilli()
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM claude_proc_sessions
		WHERE owner_id = ?
		  AND host_id = ?
		  AND host_config = ?
		  AND boot_id = ?
		  AND herdr_instance = ?
		  AND terminal_id = ?
		  AND pid = ?
		  AND proc_start = ?
		  AND session_id = ?
		  AND observed_at >= ?
		LIMIT 1`,
		rec.OwnerID, rec.HostID, rec.HostConfig, rec.BootID, rec.HerdrInstance, rec.TerminalID,
		rec.PID, rec.ProcStart, rec.SessionID, cutoff,
	).Scan(&n)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return n == 1, nil
}
