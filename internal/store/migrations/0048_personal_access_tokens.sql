-- Personal access tokens for script and CLI access to /api/v1.

CREATE TABLE personal_access_tokens (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name         TEXT    NOT NULL,
  token_hash   TEXT    NOT NULL UNIQUE,
  prefix       TEXT    NOT NULL,
  scope        TEXT    NOT NULL CHECK (scope IN ('read', 'write')),
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER,
  last_used_at INTEGER,
  last_used_ip TEXT    NOT NULL DEFAULT '',
  revoked_at   INTEGER
);

CREATE INDEX idx_personal_access_tokens_user_id
  ON personal_access_tokens(user_id, created_at DESC, id DESC);
