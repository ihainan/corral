-- Track last observed activity on pending tmux exit-token launches (so long-running
-- agents do not expire 24h after initial launch, N14) and store pane_start on exited
-- records so PID reuse matching checks process start time (R3-5 / #4).

ALTER TABLE exited_pending_launches ADD COLUMN last_seen_at INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET last_seen_at = launched_at WHERE last_seen_at = 0;

ALTER TABLE exited_agents ADD COLUMN pane_start INTEGER NOT NULL DEFAULT 0;
