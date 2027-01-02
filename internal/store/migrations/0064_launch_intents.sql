CREATE TABLE agent_launch_intents (
    intent_id       TEXT NOT NULL,
    owner_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id         INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    agent_kind      TEXT NOT NULL,
    cwd             TEXT NOT NULL DEFAULT '',
    mux_kind        TEXT NOT NULL DEFAULT '',
    mux_session     TEXT NOT NULL DEFAULT '',
    pane_id         TEXT NOT NULL DEFAULT '',
    session_id      TEXT NOT NULL DEFAULT '',
    mux_step        TEXT NOT NULL DEFAULT 'pending',
    cli_step        TEXT NOT NULL DEFAULT 'pending',
    prompt_step     TEXT NOT NULL DEFAULT 'pending',
    has_first_turn  INTEGER NOT NULL DEFAULT 0,
    prompt_sha256   TEXT NOT NULL DEFAULT '',
    error_code      TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY (owner_id, intent_id)
);
CREATE INDEX idx_agent_launch_intents_updated ON agent_launch_intents(owner_id, updated_at);
