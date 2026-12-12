-- Remembers session IDs observed as the active current session of a specific
-- live Claude Code process so gateway restarts do not falsely reject replies
-- when herdr's reported agent_session lags behind /branch or /clear.
CREATE TABLE claude_proc_sessions (
    owner_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    host_id        INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    host_config    TEXT    NOT NULL,
    boot_id        TEXT    NOT NULL,
    herdr_instance TEXT    NOT NULL,
    terminal_id    TEXT    NOT NULL,
    pid            INTEGER NOT NULL,
    proc_start     INTEGER NOT NULL,
    session_id     TEXT    NOT NULL,
    observed_at    INTEGER NOT NULL,
    PRIMARY KEY (owner_id, host_id, host_config, boot_id, herdr_instance, terminal_id, pid, proc_start, session_id)
);

CREATE INDEX idx_claude_proc_sessions_observed ON claude_proc_sessions(observed_at);
CREATE INDEX idx_claude_proc_sessions_owner_observed ON claude_proc_sessions(owner_id, observed_at);
