-- Persists anonymized terminal screen-fallback shapes (never raw screen text)
-- grouped by shape_hash, along with per-day hit counts and affected users.
-- Retention (90 days, max 1000 shapes) is enforced on startup and hourly;
-- administrators can inspect, export, and clear records from the audit console.
CREATE TABLE screen_fallbacks (
    shape_hash         TEXT    PRIMARY KEY,
    agent              TEXT    NOT NULL DEFAULT '',
    agent_version      TEXT    NOT NULL DEFAULT '',
    rule               TEXT    NOT NULL DEFAULT '',
    fail_line          INTEGER NOT NULL DEFAULT -1,
    fail_index         INTEGER NOT NULL DEFAULT -1,
    fail_shape         TEXT    NOT NULL DEFAULT '',
    shapes_json        TEXT    NOT NULL DEFAULT '[]',
    lines              INTEGER NOT NULL DEFAULT 0,
    first_seen_at      INTEGER NOT NULL,
    last_seen_at       INTEGER NOT NULL,
    hit_count          INTEGER NOT NULL DEFAULT 1,
    last_user_id       INTEGER NOT NULL DEFAULT 0,
    last_host_id       INTEGER NOT NULL DEFAULT 0,
    last_host_name     TEXT    NOT NULL DEFAULT '',
    notified_milestone INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX idx_screen_fallbacks_last_seen ON screen_fallbacks(last_seen_at DESC, shape_hash ASC);
CREATE INDEX idx_screen_fallbacks_agent_rule ON screen_fallbacks(agent, rule);

CREATE TABLE screen_fallback_daily (
    shape_hash TEXT    NOT NULL,
    day        TEXT    NOT NULL,
    hit_count  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (shape_hash, day),
    FOREIGN KEY (shape_hash) REFERENCES screen_fallbacks(shape_hash) ON DELETE CASCADE
);

CREATE INDEX idx_screen_fallback_daily_day ON screen_fallback_daily(day);

CREATE TABLE screen_fallback_users (
    shape_hash   TEXT    NOT NULL,
    user_id      INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    PRIMARY KEY (shape_hash, user_id),
    FOREIGN KEY (shape_hash) REFERENCES screen_fallbacks(shape_hash) ON DELETE CASCADE
);

CREATE INDEX idx_screen_fallback_users_last_seen ON screen_fallback_users(last_seen_at);
CREATE INDEX idx_screen_fallback_users_user ON screen_fallback_users(user_id);
