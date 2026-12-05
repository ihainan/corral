-- Store the terminal session name or title alongside each recording so
-- recordings on the same host can be told apart in the list and player.
ALTER TABLE recordings ADD COLUMN session_name TEXT NOT NULL DEFAULT '';
