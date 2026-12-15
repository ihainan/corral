-- Persist the bound remote multiplexer instance identity (tmux #{session_id}
-- and socket/server_pid, or herdr session_dir and socket_path) on open_tabs so
-- gateway restore and browser takeover never inherit an old Corral session ID
-- when a remote session was destroyed and recreated under the same name.
ALTER TABLE open_tabs ADD COLUMN remote_id TEXT NOT NULL DEFAULT '';
ALTER TABLE open_tabs ADD COLUMN remote_server TEXT NOT NULL DEFAULT '';
