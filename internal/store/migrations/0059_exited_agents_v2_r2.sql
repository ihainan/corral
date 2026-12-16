-- Persist herdr service lifecycle identifier so post-restart dead-pane snapshots
-- from a restarted herdr service never reuse a prior service's seen exit record
-- (Review R1 #7).
ALTER TABLE exited_agents ADD COLUMN service_boot_id TEXT NOT NULL DEFAULT '';

-- Give pre-upgrade pending launches (whose last_seen_at was backfilled from
-- launched_at by 0058 without live activity tracking) one recovery probe before
-- applying the 24h expiry cutoff (Review R1 #18).
ALTER TABLE exited_pending_launches ADD COLUMN needs_probe INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET needs_probe = 1 WHERE last_seen_at <= launched_at;
