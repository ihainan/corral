-- Per-user webhook / notification channel configuration.
-- All sensitive material (webhook URLs containing path/query tokens or keys,
-- signing secrets, Telegram bot tokens, ntfy topics, ntfy access tokens) is
-- vault-sealed in ciphertext/wrapped_key/key_id. Plaintext columns hold only
-- origin-only display strings, non-secret routing metadata, presence flags,
-- a keyed HMAC endpoint fingerprint, and a monotonic concurrency version.
CREATE TABLE user_webhook_config (
    user_id              INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    channel              TEXT    NOT NULL DEFAULT 'generic',
    display_url          TEXT    NOT NULL DEFAULT '',
    endpoint_fingerprint TEXT    NOT NULL DEFAULT '',
    chat_id              TEXT    NOT NULL DEFAULT '',
    has_topic            INTEGER NOT NULL DEFAULT 0,
    has_secret           INTEGER NOT NULL DEFAULT 0,
    ciphertext           BLOB,
    wrapped_key          BLOB,
    key_id               TEXT    NOT NULL DEFAULT '',
    version              INTEGER NOT NULL DEFAULT 1,
    updated_at           INTEGER NOT NULL DEFAULT 0
);

-- Monotonic version counter for user_webhook_config optimistic concurrency.
-- Never hands out a version twice, even after rows are deleted and recreated.
CREATE TABLE webhook_config_version_seq (id INTEGER PRIMARY KEY AUTOINCREMENT);

-- Per-user recent notification delivery attempts (bounded to latest 50 rows per user).
-- Never stores secrets, tokens, topics, or raw URL query parameters.
CREATE TABLE push_deliveries (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    channel    TEXT    NOT NULL,
    target     TEXT    NOT NULL DEFAULT '',
    kind       TEXT    NOT NULL DEFAULT '',
    title      TEXT    NOT NULL DEFAULT '',
    status     TEXT    NOT NULL, -- 'sent', 'suppressed', 'failed'
    reason     TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_push_deliveries_user_id ON push_deliveries(user_id, id DESC);
