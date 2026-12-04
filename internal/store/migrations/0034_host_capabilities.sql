-- Cached host capabilities (tmux/herdr versions, OS/arch) and per-host install suggestion mute.
ALTER TABLE hosts ADD COLUMN capabilities_json       TEXT    NOT NULL DEFAULT '';
ALTER TABLE hosts ADD COLUMN capabilities_checked_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE hosts ADD COLUMN install_hints_muted     INTEGER NOT NULL DEFAULT 0;
