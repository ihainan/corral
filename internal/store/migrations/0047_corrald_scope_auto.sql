-- Low-risk corrald scope auto-extension history, notice scope details, and
-- per-(user, host, kind, version, manifest_hash) notification deduplication.

ALTER TABLE corrald_update_notices ADD COLUMN added_scope_json TEXT NOT NULL DEFAULT '[]';

CREATE TABLE corrald_scope_auto_added (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  host_id      INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  from_version TEXT    NOT NULL DEFAULT '',
  to_version   TEXT    NOT NULL DEFAULT '',
  added_json   TEXT    NOT NULL DEFAULT '[]',
  created_at   INTEGER NOT NULL
);

CREATE INDEX idx_corrald_scope_auto_added_host
  ON corrald_scope_auto_added(host_id, created_at DESC, id DESC);

CREATE TABLE corrald_scope_notifications (
  user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  host_id        INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  kind           TEXT    NOT NULL,
  target_version TEXT    NOT NULL,
  manifest_hash  TEXT    NOT NULL DEFAULT '',
  sent_at        INTEGER NOT NULL,
  PRIMARY KEY (user_id, host_id, kind, target_version, manifest_hash)
);
