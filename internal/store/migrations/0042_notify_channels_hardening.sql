-- Harden user_webhook_config:
-- 1. Drop plaintext endpoint_base column so path-based webhook credentials are
--    never persisted outside ciphertext.
-- 2. Clear legacy display_url values that may have retained path segments;
--    startup migration recomputes origin-only display_url and keyed HMAC
--    endpoint_fingerprint from vault-sealed ciphertext.
-- 3. Add version column for optimistic concurrency control (409 settings_conflict).
CREATE TABLE user_webhook_config_new (
    user_id              INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    channel              TEXT    NOT NULL DEFAULT 'generic',
    display_url          TEXT    NOT NULL DEFAULT '',
    endpoint_fingerprint TEXT    NOT NULL DEFAULT '',
    chat_id              TEXT    NOT NULL DEFAULT '',
    topic                TEXT    NOT NULL DEFAULT '',
    has_secret           INTEGER NOT NULL DEFAULT 0,
    ciphertext           BLOB,
    wrapped_key          BLOB,
    key_id               TEXT    NOT NULL DEFAULT '',
    version              INTEGER NOT NULL DEFAULT 1,
    updated_at           INTEGER NOT NULL DEFAULT 0
);

INSERT INTO user_webhook_config_new (
    user_id, channel, display_url, endpoint_fingerprint,
    chat_id, topic, has_secret, ciphertext, wrapped_key, key_id, version, updated_at
)
SELECT
    user_id, channel, '', '',
    chat_id, topic, has_secret, ciphertext, wrapped_key, key_id, 1, updated_at
FROM user_webhook_config;

DROP TABLE user_webhook_config;
ALTER TABLE user_webhook_config_new RENAME TO user_webhook_config;
