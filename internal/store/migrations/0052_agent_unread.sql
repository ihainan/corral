-- Per-user explicit unread state and monotonic version for agent panes
-- (survives reloads/reconnects, prevents stale concurrent updates, syncs across devices).
ALTER TABLE agent_seen ADD COLUMN unread INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_seen ADD COLUMN version INTEGER NOT NULL DEFAULT 0;
