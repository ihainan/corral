-- Per-user explicit "mark as unread" state for completed agent panes,
-- persisted across devices and gateway restarts until the user opens the
-- agent again or a new working/blocked turn begins.
ALTER TABLE agent_seen ADD COLUMN unread INTEGER NOT NULL DEFAULT 0;
