-- Bounded per-turn inbox deliveries + persistent deduplication watermarks
-- so reading never auto-archives, starting round N+1 never erases round N's
-- unreviewed outcome, and pruning old done history never resurrects stale state.

CREATE TABLE IF NOT EXISTS inbox_deliveries (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    owner_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id       INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    event_key     TEXT    NOT NULL,
    server        TEXT    NOT NULL,
    pane          TEXT    NOT NULL,
    turn_mark     TEXT    NOT NULL DEFAULT '',
    agent_session TEXT    NOT NULL DEFAULT '',
    instance_id   TEXT    NOT NULL DEFAULT '',
    agent_kind    TEXT    NOT NULL DEFAULT '',
    source_label  TEXT    NOT NULL DEFAULT '',
    title         TEXT    NOT NULL DEFAULT '',
    cwd           TEXT    NOT NULL DEFAULT '',
    branch        TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '',
    outcome_kind  TEXT    NOT NULL DEFAULT 'done', -- 'done' | 'failed' | 'rate_limit' | 'abnormal_exit'
    files_changed INTEGER,
    lines_added   INTEGER,
    lines_removed INTEGER,
    created_at    INTEGER NOT NULL,
    read_at       INTEGER NOT NULL DEFAULT 0,
    state         TEXT    NOT NULL DEFAULT 'pending', -- 'pending' | 'snoozed' | 'done'
    snoozed_until INTEGER NOT NULL DEFAULT 0,
    done_at       INTEGER NOT NULL DEFAULT 0,
    version       INTEGER NOT NULL DEFAULT 1,
    UNIQUE(owner_id, host_id, event_key)
);

CREATE INDEX IF NOT EXISTS idx_inbox_deliveries_owner_state_created
    ON inbox_deliveries(owner_id, state, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_inbox_deliveries_owner_done_at
    ON inbox_deliveries(owner_id, state, done_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_inbox_deliveries_owner_host_pane
    ON inbox_deliveries(owner_id, host_id, server, pane);

CREATE TABLE IF NOT EXISTS inbox_delivery_watermarks (
    owner_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id        INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    scope_key      TEXT    NOT NULL,
    last_event_key TEXT    NOT NULL DEFAULT '',
    last_status    TEXT    NOT NULL DEFAULT '',
    seq            INTEGER NOT NULL DEFAULT 0,
    updated_at     INTEGER NOT NULL,
    PRIMARY KEY (owner_id, host_id, scope_key)
);

CREATE TABLE IF NOT EXISTS inbox_delivery_events (
    owner_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id   INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    event_key TEXT    NOT NULL,
    seen_at   INTEGER NOT NULL,
    PRIMARY KEY (owner_id, host_id, event_key)
);

CREATE INDEX IF NOT EXISTS idx_inbox_delivery_events_owner_seen
    ON inbox_delivery_events(owner_id, seen_at DESC, event_key DESC);
