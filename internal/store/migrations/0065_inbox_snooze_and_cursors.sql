-- Focus Inbox per-user snooze deadline (unix ms) and outcome read cursor
-- so snoozed running tasks and archived outcomes persist across reloads/devices.
ALTER TABLE agent_seen ADD COLUMN snoozed_until INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_seen ADD COLUMN read_cursor TEXT NOT NULL DEFAULT '';
