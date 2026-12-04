-- Per-user speech-to-text preferences and optional personal connection
-- (API key is vault-sealed in ciphertext/wrapped_key/key_id).
CREATE TABLE user_speech_config (
    user_id     INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    source      TEXT    NOT NULL DEFAULT '', -- '', 'org', or 'user'
    base_url    TEXT    NOT NULL DEFAULT '',
    model       TEXT    NOT NULL DEFAULT '',
    ciphertext  BLOB,
    wrapped_key BLOB,
    key_id      TEXT    NOT NULL DEFAULT '',
    language    TEXT    NOT NULL DEFAULT 'auto', -- 'auto', 'zh', 'en'
    terms       TEXT    NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL DEFAULT 0
);

-- Per-user daily usage metering for organization speech connections (server local date).
-- Stores only counts and seconds; never audio or recognized text.
CREATE TABLE speech_usage (
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    usage_date   TEXT    NOT NULL, -- YYYY-MM-DD in server local timezone
    org_seconds  INTEGER NOT NULL DEFAULT 0,
    org_requests INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (user_id, usage_date)
);
