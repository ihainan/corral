-- Consolidated v2 migration for exited-agent tracking under the v9 wrapper-shell
-- architecture (replaces unmerged 0058/0059):
--   - exited_agents: process start time (PID-reuse defense) and herdr service_boot_id
--     (lifecycle isolation across restarts).
--   - exited_pending_launches: activity-based TTL (last_seen_at), per-server upgrade
--     probe grace (needs_probe), wrapper lifecycle state (requested/bound/ended),
--     per-host cache_dir, host boot_id, wrapper shell/child identity, Path-R
--     verification kind (verified_kind), and restart-proof invalidation flag.

ALTER TABLE exited_agents ADD COLUMN pane_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE exited_agents ADD COLUMN service_boot_id TEXT NOT NULL DEFAULT '';

ALTER TABLE exited_pending_launches ADD COLUMN last_seen_at INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET last_seen_at = launched_at WHERE last_seen_at = 0;

ALTER TABLE exited_pending_launches ADD COLUMN needs_probe INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET needs_probe = 1 WHERE last_seen_at <= launched_at;

ALTER TABLE exited_pending_launches ADD COLUMN state TEXT NOT NULL DEFAULT 'requested';
UPDATE exited_pending_launches SET state = 'bound' WHERE pane_pid > 0;

ALTER TABLE exited_pending_launches ADD COLUMN cache_dir TEXT NOT NULL DEFAULT '';
ALTER TABLE exited_pending_launches ADD COLUMN boot_id TEXT NOT NULL DEFAULT '';

ALTER TABLE exited_pending_launches ADD COLUMN shell_pid INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET shell_pid = pane_pid WHERE pane_pid > 0;

ALTER TABLE exited_pending_launches ADD COLUMN shell_start INTEGER NOT NULL DEFAULT 0;
UPDATE exited_pending_launches SET shell_start = pane_start WHERE pane_start > 0;

ALTER TABLE exited_pending_launches ADD COLUMN child_pid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE exited_pending_launches ADD COLUMN child_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE exited_pending_launches ADD COLUMN verified_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE exited_pending_launches ADD COLUMN invalidated INTEGER NOT NULL DEFAULT 0;
