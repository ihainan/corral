-- Optional per-host tmux socket name (-L) or absolute socket path (-S).
-- Empty string means the user's default tmux server socket.
ALTER TABLE hosts ADD COLUMN tmux_socket TEXT NOT NULL DEFAULT '';
