ALTER TABLE subscription_snapshots ADD COLUMN hidden_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE subscription_snapshots ADD COLUMN hidden_updated_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE subscription_host_cooldowns ADD COLUMN signed_out_at INTEGER NOT NULL DEFAULT 0;
