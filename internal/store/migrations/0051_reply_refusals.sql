-- Persists sanitized answer-card refusal diagnostics for administrators.
-- Retention (14 days, max 1000 rows) is enforced on startup and hourly; admins
-- can clear all rows from the audit console.
CREATE TABLE reply_refusals (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    created_at      INTEGER NOT NULL,
    user_id         INTEGER NOT NULL DEFAULT 0,
    host_id         INTEGER NOT NULL DEFAULT 0,
    host_name       TEXT    NOT NULL DEFAULT '',
    pane            TEXT    NOT NULL DEFAULT '',
    agent           TEXT    NOT NULL DEFAULT '',
    agent_version   TEXT    NOT NULL DEFAULT '',
    cols            INTEGER NOT NULL DEFAULT 0,
    rows            INTEGER NOT NULL DEFAULT 0,
    gate_type       TEXT    NOT NULL DEFAULT '',
    stage           TEXT    NOT NULL DEFAULT '',
    key_index       INTEGER NOT NULL DEFAULT 0,
    reason          TEXT    NOT NULL DEFAULT '',
    error_code      TEXT    NOT NULL DEFAULT '',
    error_message   TEXT    NOT NULL DEFAULT '',
    parser_version  INTEGER NOT NULL DEFAULT 1,
    keys_sent       INTEGER NOT NULL DEFAULT 0,
    prompt_struct   TEXT    NOT NULL DEFAULT '',
    prompt_region   TEXT    NOT NULL DEFAULT '',
    screen_text     TEXT    NOT NULL DEFAULT '',
    screen_source   TEXT    NOT NULL DEFAULT '',
    log_expected    TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_reply_refusals_created_at ON reply_refusals(created_at DESC, id DESC);
CREATE INDEX idx_reply_refusals_host_reason_created ON reply_refusals(host_id, reason, created_at DESC);
CREATE INDEX idx_reply_refusals_agent ON reply_refusals(agent);
