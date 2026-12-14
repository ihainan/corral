-- Persisted exited-agent records, keyed by stable agent instance ID per (owner, host),
-- so normal and abnormal exits (with their exit code/signal and seen/unread state)
-- survive gateway restarts and single-pane tmux session closures.

CREATE TABLE exited_agents (
    owner_id        INTEGER NOT NULL,
    host_id         INTEGER NOT NULL,
    instance_id     TEXT    NOT NULL,
    backend         TEXT    NOT NULL,
    server_key      TEXT    NOT NULL DEFAULT '',
    mux_session     TEXT    NOT NULL DEFAULT '',
    session_id      TEXT    NOT NULL DEFAULT '',
    pane_id         TEXT    NOT NULL DEFAULT '',
    stable_pane_id  TEXT    NOT NULL DEFAULT '',
    launch_seq      INTEGER NOT NULL DEFAULT 0,
    workspace_id    TEXT    NOT NULL DEFAULT '',
    workspace_label TEXT    NOT NULL DEFAULT '',
    workspace_num   INTEGER NOT NULL DEFAULT 0,
    pane_index      INTEGER NOT NULL DEFAULT -1,
    agent           TEXT    NOT NULL DEFAULT '',
    name            TEXT    NOT NULL DEFAULT '',
    title           TEXT    NOT NULL DEFAULT '',
    thread_title    TEXT    NOT NULL DEFAULT '',
    cwd             TEXT    NOT NULL DEFAULT '',
    agent_session   TEXT    NOT NULL DEFAULT '',
    terminal_id     TEXT    NOT NULL DEFAULT '',
    exit_code       INTEGER,
    exit_signal     TEXT    NOT NULL DEFAULT '',
    exit_reason     TEXT    NOT NULL DEFAULT '',
    exit_abnormal   INTEGER NOT NULL DEFAULT 0,
    fail_kind       TEXT    NOT NULL DEFAULT '',
    confidence      INTEGER NOT NULL DEFAULT 1,
    source          TEXT    NOT NULL DEFAULT '',
    seq             INTEGER NOT NULL DEFAULT 0,
    round           INTEGER NOT NULL DEFAULT 1,
    seen            INTEGER NOT NULL DEFAULT 0,
    seen_at         INTEGER NOT NULL DEFAULT 0,
    exited_at       INTEGER NOT NULL DEFAULT 0,
    expires_at      INTEGER NOT NULL DEFAULT 0,
    updated_at      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (owner_id, host_id, instance_id),
    FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (host_id)  REFERENCES hosts(id) ON DELETE CASCADE
);

CREATE INDEX idx_exited_agents_owner_expires ON exited_agents (owner_id, expires_at);
CREATE INDEX idx_exited_agents_owner_host ON exited_agents (owner_id, host_id, exited_at DESC);
