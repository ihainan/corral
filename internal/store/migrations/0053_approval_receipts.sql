-- Persistent approval card receipts: written exclusively by the server after
-- sending keys/hook decisions and verifying prompt dismissal. Scoped strictly
-- to the Corral session (never matched across different users' sessions by
-- shared socket/address), deduplicated atomically by (session_id, pane, instance_id),
-- pruned after 14 days, and deleted when the session, host, or user is deleted.
CREATE TABLE approval_receipts (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id    TEXT NOT NULL,
  owner_id      INTEGER NOT NULL DEFAULT 0,
  host_id       INTEGER NOT NULL DEFAULT 0,
  pane          TEXT NOT NULL DEFAULT '',
  agent_session TEXT NOT NULL DEFAULT '',
  instance_id   TEXT NOT NULL DEFAULT '',
  tool_name     TEXT NOT NULL DEFAULT '',
  command       TEXT NOT NULL DEFAULT '',
  choice_key    TEXT NOT NULL DEFAULT '',
  choice_label  TEXT NOT NULL,
  user_id       INTEGER NOT NULL DEFAULT 0,
  username      TEXT NOT NULL,
  created_at    INTEGER NOT NULL
);

CREATE UNIQUE INDEX idx_approval_receipts_uniq_instance
  ON approval_receipts (session_id, pane, instance_id)
  WHERE instance_id != '';
CREATE INDEX idx_approval_receipts_session
  ON approval_receipts (session_id, pane, created_at DESC);
CREATE INDEX idx_approval_receipts_created
  ON approval_receipts (created_at);
CREATE INDEX idx_approval_receipts_host
  ON approval_receipts (owner_id, host_id);
CREATE INDEX idx_approval_receipts_user
  ON approval_receipts (user_id);
