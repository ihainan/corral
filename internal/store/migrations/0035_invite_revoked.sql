-- Admin phase 1: invite management (opaque ID for list/revoke, revocation timestamp).
ALTER TABLE invites ADD COLUMN id TEXT NOT NULL DEFAULT '';
ALTER TABLE invites ADD COLUMN revoked_at INTEGER NOT NULL DEFAULT 0;
UPDATE invites SET id = lower(hex(randomblob(12))) WHERE id = '';
CREATE UNIQUE INDEX invites_id ON invites(id);
CREATE INDEX invites_created_at ON invites(created_at DESC);
