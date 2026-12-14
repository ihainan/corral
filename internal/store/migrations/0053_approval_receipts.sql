-- Persistent approval card receipts: recorded once a permission/approval
-- decision is confirmed (prompt dismissed on terminal screen or structured
-- hook decision delivered). Survives page refresh and syncs across users
-- viewing the same conversation/server pane.
CREATE TABLE approval_receipts (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id    TEXT NOT NULL,
  host_id       INTEGER NOT NULL DEFAULT 0,
  server_key    TEXT NOT NULL DEFAULT '',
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

CREATE INDEX idx_approval_receipts_session ON approval_receipts (session_id, pane, created_at DESC);
CREATE INDEX idx_approval_receipts_shared ON approval_receipts (server_key, pane, created_at DESC);
