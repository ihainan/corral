package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/ihainan/corral/internal/sshx"
)

// A trailing slash-command list, not slash commands quoted higher in a
// conversation. A single remaining match is still a palette. Wrapped
// descriptions are indented beyond their command; a new unrecognised
// section resets the evidence. This is used only after owner says none.
const claudePaletteAwk = `
{
  line = $0
  sub(/\r$/, "", line)
  if (line ~ /^[ \t]*$/) next
  rule = line
  gsub(/[─━ \t]/, "", rule)
  if (rule == "") next
  text = line
  sub(/^[ \t]*(❯[ \t]*)?/, "", text)
  if (text ~ /^\/[A-Za-z0-9_-]+([ \t]|$)/) {
    count++
    indent = match(line, /[^ \t]/) - 1
    next
  }
  if (count && match(line, /[^ \t]/) - 1 > indent && text !~ /^(❯|[0-9]+\.)/) next
  count = 0
}
END { exit !(count > 0) }
`

// Who has Claude Code's input box (plans/send-view.md).
//
// A message is sent by pasting it into the pane and pressing Enter: it goes
// to whatever Claude Code's interface has in front. Claude Code's session
// file only says whether it waits for an answer; it says nothing of a
// subagent's conversation brought to the front (its footer's list of
// agents, ↓ and Enter), of the background sessions' view (← on an empty
// input), or of that list holding the keys. Typed there, a message goes to
// the subagent, or starts a session of its own, and never reaches the
// conversation the page shows: the page waited for it for ever.
//
// So before anything is typed (and again before Enter) the host reads the
// screen and types only where the input box is plainly the conversation's
// own: positively, not by ruling out states known so far. What it is not
// sure of, it does not type into.
//
// The rules, of the bottom input box and what is under it only (never the
// thread above, which may quote any screen):
//   - the box: a line beginning with ❯ under a rule (one with a title too:
//     a renamed session's name is drawn there, so a title says nothing), and
//     a whole rule further down;
//   - under it, the list of agents: "◯ main" (the main conversation not the
//     one shown) → subagent; a row of it with the list's ❯ cursor, or
//     "↑/↓ to select" → list (the keys go to the list);
//     "enter to return" → sessions (the background sessions' view);
//   - its line (before typing: then it holds no text of ours): a placeholder
//     "Message @…" → subagent; "describe a task for a new session" →
//     sessions;
//   - no box → none. Else → main.
//
// Two of it: claudeOwner here (the look after a message did not turn up),
// claudeOwnerAwk on the host (the gate). The test runs both over the same
// screens, real ones (testdata/view), and wants them to agree.

// claudeOwner says who has the input box of the screen (plain text, as
// read). after: the box holds a text of ours (just pasted, or left there by
// an Enter lost): what it holds is not read — a message of the person's may
// begin "Message @…" too.
// (Words are matched with spaces taken out, across the lines they wrap to
// in a narrow pane.)
func claudeOwner(screen string, after bool) string {
	return claudeOwnerFor(screen, after, "")
}

// claudeOwnerFor is claudeOwner with the message text being sent (want).
// Only when after is true and want begins with "!" (Claude Code's shell mode:
// the prompt switches from "❯" to "!" with "! for shell mode" or "paste again
// to expand" in the footer) does it accept a shell-mode input box — and only
// when the box's squeezed contents match want or hold a folded paste
// placeholder ("! [Pasted text #N +M lines]") whose line count matches want.
// Any other message (or after=false) still refuses a shell-mode input box.
func claudeOwnerFor(screen string, after bool, want string) string {
	bang := after && strings.HasPrefix(want, "!")
	wantSq := ""
	wantNL := 0
	if bang {
		wantSq = claudeBoxSqueeze(want)
		wantNL = strings.Count(strings.TrimRight(strings.ReplaceAll(want, "\r", ""), "\n"), "\n")
	}
	// (As the awk reads it: a CR only at a line's end taken off; blank, a
	// line of spaces, tabs and no-break spaces only — review551-3.)
	lines := strings.Split(screen, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	n := len(lines)
	for n > 0 && ownerSqueeze(lines[n-1]) == "" {
		n--
	}
	for i := n - 1; i >= 1; i-- {
		isMain := ownerPrompt.MatchString(lines[i])
		isShell := !isMain && ownerShellPrompt.MatchString(lines[i])
		if (!isMain && !isShell) || !ownerRule.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < n; j++ {
			if ownerRule.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		foot := lines[end+1 : n]
		said := ownerSqueeze(strings.Join(foot, ""))
		if isShell && !ownerShellFooter(said) {
			continue
		}
		for _, l := range foot {
			if ownerOtherMain.MatchString(l) {
				return "subagent"
			}
		}
		// (The footer's words, all of them, the agents' rows too: telling a
		// row of the list from a picker's or a hint's drawn alike cannot be
		// done for sure (review552/554/556), and where unsure it refuses — a
		// subagent whose description happens to hold a hint's words ("Enter
		// to confirm") costs a refusal that says why, never a message sent
		// elsewhere. The list's rows are left out of the count of status
		// lines only: many subagents are no dialog.)
		agents := ownerAgents(foot)
		// (A ❯ on a row of the list where the box's own status line is drawn
		// over it: where it was last clicked or tapped (a mouse-reporting
		// terminal), not the list's cursor — that one takes the status line's
		// place with its keys. Read as the cursor, it refused every message
		// once main's row had been tapped to go back to it — agent-view.md.)
		hover := ownerBoxStatus(foot, agents) || (isShell && ownerShellFootLine(ownerKeysLine(foot, agents)))
		for k, l := range foot {
			if ownerListCursor.MatchString(l) && !(hover && agents[k]) {
				return "list"
			}
		}
		if strings.Contains(said, "\u2191/\u2193toselect") {
			return "list"
		}
		if strings.Contains(said, "entertoreturn") {
			return "sessions"
		}
		// (Under it, a dialog's or a picker's lines — a choice, its cursor,
		// its keys — or more than status lines: it is not the box in front.)
		other := 0
		for k, l := range foot {
			if (strings.Contains(l, "\u276f") && !(hover && agents[k])) || ownerChoice.MatchString(l) {
				return "none"
			}
			if !agents[k] {
				other++
			}
		}
		if strings.Contains(said, "Esctocancel") || strings.Contains(said, "Entertoselect") || strings.Contains(said, "Entertoconfirm") {
			return "none"
		}
		if other > ownerFoot {
			return "none"
		}
		if isShell {
			if !bang {
				return "none"
			}
			var box strings.Builder
			for j := i; j < end; j++ {
				box.WriteString(ownerSqueeze(lines[j]))
			}
			got := box.String()
			if got == wantSq {
				return "main"
			}
			if m := ownerShellPasted.FindStringSubmatch(got); m != nil {
				pn, _ := strconv.Atoi(m[1])
				if wantNL > 0 && (pn == wantNL || pn == wantNL+1) {
					return "main"
				}
			}
			return "none"
		}
		// (The list showing main as the one shown ("● main"): the box is the
		// conversation's, what it holds a draft of the person's whatever its
		// words — review561.)
		shown := false
		for k, l := range foot {
			if agents[k] && ownerMainRow.MatchString(l) && strings.Contains(l, "●") {
				shown = true
			}
		}
		if !after && !shown {
			if ownerPlaceholder(lines[i:end]) {
				return "subagent"
			}
			box := ownerSqueeze(ownerPrompt.ReplaceAllString(strings.Join(lines[i:end], ""), ""))
			if box == "describeataskforanewsession" {
				return "sessions"
			}
		}
		return "main"
	}
	return "none"
}

// ownerAgents marks the rows of the footer that are the list of agents: a
// run of rows each shaped as one ("● main", "◯ general-purpose  what it
// does"), one of them main. A row with a bullet elsewhere (a picker's, a
// hint drawn with one) is not.
func ownerAgents(foot []string) []bool {
	mask := make([]bool, len(foot))
	for k := 0; k < len(foot); {
		if !ownerAgentRow.MatchString(foot[k]) {
			k++
			continue
		}
		e, hasMain := k, false
		for e < len(foot) && ownerAgentRow.MatchString(foot[e]) {
			hasMain = hasMain || ownerMainRow.MatchString(foot[e])
			e++
		}
		for x := k; x < e && hasMain; x++ {
			mask[x] = true
		}
		k = e
	}
	return mask
}

// ownerKeysLine: the line under the box saying what its keys do — the last
// one not blank above the list of agents (the box's own status line: its
// permission mode, "⏵⏵ auto mode on · …", "⏸ manual mode on · …", or "?
// for shortcuts" alone; the list's keys "↑/↓ to select · …" in its place
// while the list has them); "" where there is no list. Only that line, by
// how it begins: words of a subagent's description, or of a picker's
// title, say nothing (review559).
func ownerKeysLine(foot []string, agents []bool) string {
	last := ""
	for k, l := range foot {
		if agents[k] {
			return last
		}
		if ownerSqueeze(l) != "" {
			last = l
		}
	}
	return ""
}

// ownerBoxStatus: that line is the box's own: the box has the keys (a ❯ on
// a row of the list is where it was clicked, not the list's cursor).
func ownerBoxStatus(foot []string, agents []bool) bool {
	return ownerModeLine(ownerKeysLine(foot, agents))
}

func ownerModeLine(l string) bool {
	t := strings.TrimLeft(l, " \t\u00a0")
	return strings.HasPrefix(t, "⏵") || strings.HasPrefix(t, "⏸") || strings.HasPrefix(ownerSqueeze(l), "?forshortcuts")
}

// ownerPlaceholder: the box (its lines, the prompt's first) holds a
// subagent's placeholder and nothing else: "Message @<name>…" whole, its
// name of the letters agents' names have, its lines' blanks at their ends
// as one space (a narrow pane wraps it). A draft of the person beginning
// with those words is not one — review560/562.
func ownerPlaceholder(box []string) bool {
	parts := make([]string, 0, len(box))
	for k, l := range box {
		if k == 0 {
			l = ownerPrompt.ReplaceAllString(l, "")
		}
		if l = strings.Trim(l, " \t\u00a0"); l != "" {
			parts = append(parts, l)
		}
	}
	return ownerPlaceholderRe.MatchString(strings.Join(parts, " "))
}

// (A long name is cut and ends in "…" of its own before the placeholder's:
// "Message @code-modernization:……" — review563.)
var ownerPlaceholderRe = regexp.MustCompile(`^Message @[A-Za-z0-9_.:-]+…?…$`)

// boxFootClear: what is under Claude Code's input box (foot, the lines
// after its lower rule) is its status lines and its list of agents only —
// no picker's or dialog's choice (a ❯, "1. …"), at most n lines of status
// (the list's rows not counted: many subagents are no dialog). A ❯ on a
// row of the list where the box's own status line is drawn is where it was
// last clicked, not a cursor (agent-view.md): read as one, the suggestion,
// the card and a message still in the box were no longer seen once a row
// had been tapped.
func boxFootClear(foot []string, n int) bool {
	agents := ownerAgents(foot)
	hover := ownerBoxStatus(foot, agents)
	other := 0
	for k, l := range foot {
		if agents[k] {
			if strings.Contains(l, "❯") && !hover {
				return false
			}
			continue
		}
		if strings.Contains(l, "❯") || typedChoice.MatchString(l) {
			return false
		}
		other++
	}
	return other <= n
}

// boxSame: the words in the box (its lines, as boxDraftLines reads them)
// are the message's: each line's own as the message has them there (blanks
// run together), each break between two lines a blank or none — a wrap on
// the screen (in a word, or at a blank) and a line break of the words' own
// cannot be told apart there (review573/574), and nowhere else is a blank
// let go of (review575: "a b" for "ab" in a line is other words). The page
// finds such a message in the log blanks aside (sameWords). Not a folded
// paste: its words are not there to compare.
func boxSame(lines []string, text string) bool {
	if len(lines) == 0 || strings.Contains(strings.Join(lines, " "), "[Pasted text #") {
		return false
	}
	norm := func(s string) string {
		return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\u00a0' }), " ")
	}
	want := norm(text)
	at := 0
	for k, l := range lines {
		l = norm(l)
		if !strings.HasPrefix(want[at:], l) {
			return false
		}
		at += len(l)
		if k < len(lines)-1 && at < len(want) && want[at] == ' ' {
			at++ // (the break a blank; else none)
		}
	}
	return want != "" && at == len(want)
}

// boxDigest: the bottom input box's words, a line each, its blanks (space,
// tab, no-break space) run together as one and none at its ends, the
// prompt's mark taken off, the lines one after another with a line break,
// hashed (SHA-256, hex, of them and a line break) — as claudeBoxAwk on the
// host, piped to sha256sum: as strict as boxSame, a blank in a line not let
// go of (review576). "" where no box.
func boxDigest(screen string) string {
	lines := strings.Split(screen, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	for i := len(lines) - 1; i >= 1; i-- {
		if !ownerPrompt.MatchString(lines[i]) || !ownerRule.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if ownerRule.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		var b strings.Builder
		for j := i; j < end; j++ {
			l := lines[j]
			if j == i {
				l = ownerPrompt.ReplaceAllString(l, "")
			}
			if j > i {
				b.WriteString("\n")
			}
			b.WriteString(strings.Join(strings.FieldsFunc(l, func(r rune) bool { return r == ' ' || r == '\t' || r == '\u00a0' }), " "))
		}
		sum := sha256.Sum256([]byte(b.String() + "\n"))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

// boxRawDigest hashes Claude Code's bottom input box while preserving internal
// consecutive spaces and leading indentation (stripping only the prompt mark
// plus at most one separator space/NBSP on row 0 and right-edge padding).
// Matches claudeBoxRawAwk on the host and claudeBoxRawDigest in corrald.
func boxRawDigest(screen string) string {
	lines := strings.Split(screen, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	for i := len(lines) - 1; i >= 1; i-- {
		if !ownerPrompt.MatchString(lines[i]) || !ownerRule.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if ownerRule.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		var b strings.Builder
		for j := i; j < end; j++ {
			l := lines[j]
			if j == i {
				l = ownerPrompt.ReplaceAllString(l, "")
				if strings.HasPrefix(l, "\u00a0") {
					l = l[len("\u00a0"):]
				} else if strings.HasPrefix(l, " ") {
					l = l[1:]
				}
			}
			l = strings.TrimRight(l, " \t")
			if j > i {
				b.WriteString("\n")
			}
			b.WriteString(l)
		}
		sum := sha256.Sum256([]byte(b.String() + "\n"))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

// claudeBoxRawAwk mirrors boxRawDigest on the host (preserving internal spaces
// and leading indentation for expected_text draft withdrawal).
var claudeBoxRawAwk = strings.ReplaceAll(`function isrule(s) { sub(/^[ \t]*/, "", s); return index(s, "────────") == 1 || index(s, "━━━━━━━━") == 1 }
function isprompt(s) { sub(/^[ \t]*/, "", s); return index(s, "❯") == 1 }
{ sub(/\r$/, ""); L[NR] = $0 }
END {
  for (i = NR; i >= 2; i--) {
    if (!isprompt(L[i]) || !isrule(L[i-1])) continue
    e = 0
    for (j = i + 1; j <= NR; j++) if (isrule(L[j])) { e = j; break }
    if (!e) continue
    b = ""
    for (j = i; j < e; j++) {
      t = L[j]
      if (j == i) {
        sub(/^[ \t]*❯/, "", t)
        if (index(t, "NBSP") == 1) t = substr(t, length("NBSP") + 1)
        else if (index(t, " ") == 1) t = substr(t, 2)
      }
      sub(/[ \t]+$/, "", t)
      b = (j == i) ? t : b "\n" t
    }
    print b; exit
  }
}`, "NBSP", "\u00a0")

// claudeBoxAwk is boxDigest's words on the host (the hashing: sha256sum).
// When invoked with -v bang=1 (after pasting a "!" shell-mode command), it
// also reads a "!" shell-mode box (with "! for shell mode" in its footer),
// prefixing "\t!" so pasted()/taken() can tell it apart from any normal ❯ box.
var claudeBoxAwk = strings.ReplaceAll(`function isrule(s) { sub(/^[ \t]*/, "", s); return index(s, "────────") == 1 || index(s, "━━━━━━━━") == 1 }
function isprompt(s) { sub(/^[ \t]*/, "", s); return index(s, "❯") == 1 }
function isshellprompt(s) { sub(/^[ \t]*/, "", s); return s ~ /^!([ \t]|NBSP|$)/ }
function squeeze(s) { gsub(/[ \t]/, "", s); gsub(/NBSP/, "", s); return s }
{ sub(/\r$/, ""); L[NR] = $0 }
END {
  for (i = NR; i >= 2; i--) {
    sh = 0
    if (isprompt(L[i])) {
    } else if (bang == 1 && isshellprompt(L[i])) {
      sh = 1
    } else continue
    if (!isrule(L[i-1])) continue
    e = 0
    for (j = i + 1; j <= NR; j++) if (isrule(L[j])) { e = j; break }
    if (!e) continue
    if (sh) {
      f = ""
      for (j = e + 1; j <= NR; j++) f = f squeeze(L[j])
      if (!index(f, "!forshellmode") && !index(f, "pasteagaintoexpand")) continue
    }
    b = ""
    for (j = i; j < e; j++) {
      t = L[j]
      if (j == i) { if (sh) sub(/^[ \t]*!/, "", t); else sub(/^[ \t]*❯/, "", t) }
      gsub(/NBSP/, " ", t); gsub(/[ \t]+/, " ", t); sub(/^ /, "", t); sub(/ $/, "", t)
      if (j == i && sh) t = "\t!" t
      b = (j == i) ? t : b "\n" t
    }
    print b; exit
  }
}`, "NBSP", "\u00a0")

// ownerFoot: how many status lines under the box (the list of agents aside)
// are taken for its own.
const ownerFoot = 12

func ownerSqueeze(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

func claudeBoxSqueeze(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

func ownerShellFooter(said string) bool {
	return strings.Contains(said, "!forshellmode") || strings.Contains(said, "pasteagaintoexpand")
}

func ownerShellFootLine(l string) bool {
	sq := ownerSqueeze(l)
	return strings.HasPrefix(sq, "!forshellmode") || strings.HasPrefix(sq, "pasteagaintoexpand")
}

var (
	ownerRule        = regexp.MustCompile(`^[ \t]*(?:[─]{8}|[━]{8})`)
	ownerPrompt      = regexp.MustCompile(`^[ \t]*❯`)
	ownerShellPrompt = regexp.MustCompile(`^[ \t]*!(?:[ \t\x{00a0}]|$)`)
	ownerShellPasted = regexp.MustCompile(`^!\[Pastedtext#[0-9]+\+([0-9]+)lines?\]$`)
	ownerOtherMain   = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?◯ main(?:[ \t]|$)`)
	ownerListCursor  = regexp.MustCompile(`^[ \t]*❯[ \t]+[◯●] `)
	ownerAgentRow    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?[◯●] [^ \t]+(?:[ \t][ \t]+.*|[ \t]*)$`)
	ownerMainRow     = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?[◯●] main[ \t]*$`)
	ownerChoice      = regexp.MustCompile(`^[ \t]*\d+\.[ \t]`)
)

// claudeOwnerAwk is claudeOwner as an awk program (POSIX: busybox's, mawk,
// gawk; any locale): the screen on its input, after=1 for "after", optional
// haswant=1 with want-file as ARGV[1] and "-" as ARGV[2] (for "!" shell mode
// matching without -v backslash expansion), the owner printed. (Its characters
// as bytes: ❯ ◯ ● ─ ━ ↑ ↓, and the no-break space put in by the gateway,
// NBSP below.)
var claudeOwnerAwk = strings.ReplaceAll(`BEGIN {
  bang = 0; want = ""; wnl = 0
  if (haswant == 1 && ARGC > 1) {
    wf = ARGV[1]; ARGV[1] = ""
    first = 1; wtot = 0; wlast = 0
    while ((getline wl < wf) > 0) {
      wtot++
      gsub(/\r/, "", wl)
      if (wl != "") wlast = wtot
      if (first) {
        if (substr(wl, 1, 1) == "!") bang = 1
        first = 0
      }
      want = want squeeze(wl)
    }
    close(wf)
    if (wlast > 1) wnl = wlast - 1
  }
  if (after != 1) bang = 0
}
function isrule(s) { sub(/^[ \t]*/, "", s); return index(s, "────────") == 1 || index(s, "━━━━━━━━") == 1 }
function isprompt(s) { sub(/^[ \t]*/, "", s); return index(s, "❯") == 1 }
function isshellprompt(s) { sub(/^[ \t]*/, "", s); return s ~ /^!([ \t]|NBSP|$)/ }
function isshellfoot(f) { return index(f, "!forshellmode") || index(f, "pasteagaintoexpand") }
function squeeze(s) { gsub(/[ \t]/, "", s); gsub(/NBSP/, "", s); return s }
function agentrow(s) { return s ~ /^[ \t]*(❯[ \t]+)?(◯|●) [^ \t]+([ \t][ \t]+.*|[ \t]*)$/ }
function mainrow(s) { return s ~ /^[ \t]*(❯[ \t]+)?(◯|●) main[ \t]*$/ }
function placeholder(i, e,  j, t, r) { r = ""; for (j = i; j < e; j++) { t = L[j]; if (j == i) sub(/^[ \t]*❯/, "", t); sub(/^([ \t]|NBSP)+/, "", t); sub(/([ \t]|NBSP)+$/, "", t); if (t != "") r = (r == "" ? t : r " " t) }; return r ~ /^Message @[A-Za-z0-9_.:-]+(…)?…$/ }
function modeline(s,  t) { t = s; sub(/^[ \tNBSP]*/, "", t); return index(t, "⏵") == 1 || index(t, "⏸") == 1 || index(squeeze(s), "?forshortcuts") == 1 }
{ sub(/\r$/, ""); L[NR] = $0 }
END {
  n = NR
  while (n > 0 && squeeze(L[n]) == "") n--
  for (i = n; i >= 2; i--) {
    shbox = 0
    if (isprompt(L[i])) {
    } else if (isshellprompt(L[i])) {
      shbox = 1
    } else continue
    if (!isrule(L[i-1])) continue
    e = 0
    for (j = i + 1; j <= n; j++) if (isrule(L[j])) { e = j; break }
    if (!e) continue
    f = ""
    for (j = e + 1; j <= n; j++) f = f squeeze(L[j])
    if (shbox && !isshellfoot(f)) continue
    for (j = e + 1; j <= n; j++) if (L[j] ~ /^[ \t]*(❯[ \t]+)?◯ main([ \t]|$)/) { print "subagent"; exit }
    for (j = e + 1; j <= n; j++) A[j] = 0
    j = e + 1
    while (j <= n) {
      if (!agentrow(L[j])) { j++; continue }
      k = j; m = 0
      while (k <= n && agentrow(L[k])) { if (mainrow(L[k])) m = 1; k++ }
      if (m) for (x = j; x < k; x++) A[x] = 1
      j = k
    }
    hv = 0; kl = ""
    for (j = e + 1; j <= n; j++) {
      if (A[j]) { hv = modeline(kl) || (shbox && (index(squeeze(kl), "!forshellmode") == 1 || index(squeeze(kl), "pasteagaintoexpand") == 1)); break }
      if (squeeze(L[j]) != "") kl = L[j]
    }
    for (j = e + 1; j <= n; j++) {
      if (L[j] ~ /^[ \t]*❯[ \t]+(◯|●) / && !(hv && A[j])) { print "list"; exit }
    }
    if (index(f, "↑/↓toselect")) { print "list"; exit }
    if (index(f, "entertoreturn")) { print "sessions"; exit }
    other = 0
    for (j = e + 1; j <= n; j++) {
      if ((index(L[j], "❯") && !(hv && A[j])) || L[j] ~ /^[ \t]*[0-9]+\.[ \t]/) { print "none"; exit }
      if (!A[j]) other++
    }
    if (index(f, "Esctocancel") || index(f, "Entertoselect") || index(f, "Entertoconfirm")) { print "none"; exit }
    if (other > FOOT) { print "none"; exit }
    if (shbox) {
      if (!bang) { print "none"; exit }
      b = ""
      for (j = i; j < e; j++) b = b squeeze(L[j])
      if ((b "") == (want "")) { print "main"; exit }
      if (b ~ /^!\[Pastedtext#[0-9]+\+[0-9]+lines?\]$/) {
        pn = b
        sub(/^!\[Pastedtext#[0-9]+\+/, "", pn)
        sub(/lines?\]$/, "", pn)
        pn = pn + 0
        if (wnl > 0 && (pn == wnl || pn == wnl + 1)) { print "main"; exit }
      }
      print "none"; exit
    }
    sh = 0
    for (j = e + 1; j <= n; j++) if (A[j] && mainrow(L[j]) && L[j] ~ /●/) sh = 1
    if (after != 1 && !sh) {
      b = ""
      for (j = i; j < e; j++) { t = L[j]; if (j == i) sub(/^[ \t]*❯/, "", t); b = b squeeze(t) }
      if (placeholder(i, e)) { print "subagent"; exit }
      if (b == "describeataskforanewsession") { print "sessions"; exit }
    }
    print "main"; exit
  }
  print "none"
}`, "NBSP", "\u00a0")

func init() { claudeOwnerAwk = strings.ReplaceAll(claudeOwnerAwk, "FOOT", strconv.Itoa(ownerFoot)) }

// claudeBoxSqueezeAwk squeezes blanks and line breaks out of a box or message
// text so boxbefore() can tell when Claude Code's greyed-out suggestion already
// has the exact words being pasted (even wrapped across lines).
var claudeBoxSqueezeAwk = strings.ReplaceAll(`{ gsub(/[ \t\r]/, ""); gsub(/NBSP/, ""); s = s $0 } END { print s }`, "NBSP", "\u00a0")

// The gate's exits for who has the box (convoGated: 13–15 before anything
// is typed, 16 typed and Enter held back, 19 screen could not be read before typing).
const (
	exitOwnerSubagent = 13
	exitOwnerOther    = 14
	exitOwnerNone     = 15
	exitOwnerTyped    = 16
	exitOwnerLast     = exitOwnerTyped
	exitOwnerUnread   = 19
)

// ownerRefusal: the error of a gate's exit for who has the input box
// (code, message, and whether the text was typed), ok false for any other.
func ownerRefusal(err error) (code, msg string, typed, ok bool) {
	var exitErr *sshx.ExitError
	if !errors.As(err, &exitErr) {
		return "", "", false, false
	}
	switch exitErr.Status {
	case exitOwnerSubagent:
		return "subagent_view", "the terminal shows a subagent's conversation: a message would go to it", false, true
	case exitOwnerOther:
		return "other_view", "the terminal's keys go elsewhere (the list of agents or of sessions)", false, true
	case exitOwnerNone:
		return "no_input", "the conversation's input box is not on the screen", false, true
	case exitOwnerTyped:
		return "typed_other_view", "typed into its input, not sent: the terminal went to another view before Enter", true, true
	}
	return "", "", false, false
}

// writeOwnerRefusal writes it (409), true where it was one.
func writeOwnerRefusal(w http.ResponseWriter, err error) (code string, typed, ok bool) {
	code, msg, typed, ok := ownerRefusal(err)
	if ok {
		writeError(w, http.StatusConflict, code, msg)
	}
	return code, typed, ok
}
