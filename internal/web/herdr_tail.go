package web

// herdrTailSh is the shell that reads a herdr pane's live tail: its last 90
// lines ("recent", which follows the bottom even while the user has scrolled
// up), or its screen ("visible") when that read fails or comes back blank.
// A full-screen program (Devin, Antigravity, OpenCode) draws on the
// terminal's alternate screen, which has no scrollback: herdr answers
// "recent" for it with no text and exit 0 (12-07: every Devin message
// refused as "its input is not seen"). pane is a shell word ("$p"); the
// script must have $sock set.
func herdrTailSh(pane string, ansi bool) string {
	f := ""
	if ansi {
		f = " --format ansi"
	}
	return `{ { _hr=$(HERDR_SOCKET_PATH=$sock herdr pane read ` + pane + ` --source recent --lines 90` + f + ` 2>/dev/null 9>&-) && [ -n "$(printf '%s' "$_hr" | LC_ALL=C sed "s/$(printf '\033')\[[0-9;:?]*[A-Za-z]//g" | tr -d ' \t\r\n')" ] && printf '%s\n' "$_hr"; } || HERDR_SOCKET_PATH=$sock herdr pane read ` + pane + ` --source visible` + f + ` 2>/dev/null 9>&-; }`
}
