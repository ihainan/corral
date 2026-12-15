package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
)

// Claude Code Rewind screen parsers and 2-phase key-driving state machine
// (supporting 2.1.330 through 2.1.347+, wide and narrow panes, code and
// conversation-only checkpoints). Screen parsing only inspects the region
// strictly below the last ▔ divider line (and rejects if a normal prompt box
// follows it), so prose in the conversation transcript can never spoof a
// picker or confirm screen.

const rewindPanelFooter = "Enter to continue · Esc to cancel"

var (
	rewindOptLineRe      = regexp.MustCompile(`^\s*(❯)?\s*(\d+)\.\s+(.+?)\s*$`)
	rewindAgoOnlyRe      = regexp.MustCompile(`^\((?:just now|\d+[smhd]\s+ago|[^()]*\bago)\)$`)
	rewindAgoTailRe      = regexp.MustCompile(`\s+\((?:just now|\d+[smhd]\s+ago)\)$`)
	rewindDiffLineRe     = regexp.MustCompile(`(?i)^(?:⚠\s+(?:no code restore|can't restore|cannot restore)|code changes unknown|no code changes|\d+\s+files?\s+changed(?:\s+[+-]\d+(?:,\d+)*){0,2}|more than \d+\s+files?\s+changed,\s*can't restore|[+-]\d+(?:,\d+)*(?:\s+[+-]\d+(?:,\d+)*)?|\(previous session\)|(?:[./][^\r\n]*|\S[^\r\n]*[./_-]\S*)\s+[+-]\d+(?:,\d+)*(?:\s+[+-]\d+(?:,\d+)*)?)$`)
	rewindAnyDiffRe      = regexp.MustCompile(`^\S[^\r\n]*\s\+\d+(?:,\d+)*(?:\s+-\d+(?:,\d+)*)?$|^\S[^\r\n]*\s-\d+(?:,\d+)*$`)
	rewindMoreLineRe     = regexp.MustCompile(`^([↑↓])\s+(\d+)\s+more$`)
	rewindCheckingCodeRe = regexp.MustCompile(`(?i)^checking for code changes(?:…|\.\.\.)?$`)
	rewindPrevSessionRe  = regexp.MustCompile(`(?i)\s+\(previous session\)$`)
	rewindImageTokenRe   = regexp.MustCompile(`\[Image #\d+\]`)
	// (A long paste folded by Claude Code, spaces squeezed out.)
	rewindFoldRe         = regexp.MustCompile(`\[Pastedtext#\d+\+(\d+)lines\]`)
	rewindCodeRestoredRe = regexp.MustCompile(`^The code will be restored(?: [+-][0-9]+(?:,[0-9]+)*)* in `)
	rewindSafeShellPath  = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./~-]+$`)
)

func rewindNormSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := true
	for _, r := range s {
		switch r {
		case '\u200b', '\ufeff', '\u2060':
			continue
		}
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimRight(b.String(), " ")
}

func rewindNoSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\u200b', '\ufeff', '\u2060':
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeImageTokens(s string) string {
	return rewindImageTokenRe.ReplaceAllString(s, "[Image #]")
}

func rewindLineDiag(line string) (runes int, hasImageToken bool) {
	return len([]rune(rewindNormSpace(line))), rewindImageTokenRe.MatchString(line)
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func isRewindPickerFooter(t string) bool {
	l := strings.ToLower(rewindNormSpace(t))
	return l == "enter to continue · esc to cancel" ||
		l == "↑/↓ to navigate · enter to continue · esc to cancel"
}

func isRewindConfirmFooter(t string) bool {
	l := strings.ToLower(rewindNormSpace(t))
	return l == "enter to confirm · esc to go back" ||
		l == "enter to continue · esc to cancel"
}

func isRewindPanelFooter(t string) bool {
	return isRewindPickerFooter(t) || isRewindConfirmFooter(t)
}

func isRewindPickerHintText(s string) bool {
	l := strings.ToLower(rewindNormSpace(s))
	if strings.Contains(l, "you sent this message") {
		return false
	}
	return strings.Contains(l, "restore the code and/or conversation") ||
		strings.Contains(l, "restore the conversation to the point before")
}

func isRewindConfirmHeaderText(s string) bool {
	l := strings.ToLower(rewindNormSpace(s))
	return strings.Contains(l, "restore to the point before you sent this message:") ||
		strings.Contains(l, "restore the conversation to the point before you sent this message:")
}

func findRewindConfirmHeader(panel []string) int {
	sawTitle := false
	for i := 0; i < len(panel); i++ {
		t := strings.TrimSpace(panel[i])
		if t == "" {
			continue
		}
		if !sawTitle && t == "Rewind" {
			sawTitle = true
			continue
		}
		if strings.HasPrefix(t, "│") || strings.HasPrefix(t, "❯") {
			break
		}
		if isRewindConfirmHeaderText(t) {
			return i
		}
		if i+1 < len(panel) {
			next := strings.TrimSpace(panel[i+1])
			if next != "" && !strings.HasPrefix(next, "│") && !strings.HasPrefix(next, "❯") {
				two := t + " " + next
				if isRewindConfirmHeaderText(two) {
					return i + 1
				}
				if i+2 < len(panel) {
					next2 := strings.TrimSpace(panel[i+2])
					if next2 != "" && !strings.HasPrefix(next2, "│") && !strings.HasPrefix(next2, "❯") && isRewindConfirmHeaderText(two+" "+next2) {
						return i + 2
					}
				}
			}
		}
		// Only inspect the header block right after optional "Rewind" title, so a
		// user message whose text equals the confirm header inside a picker list
		// is never mistaken for a confirm screen.
		break
	}
	return -1
}

func findRewindPickerHint(panel []string, from, to int) (start, end int, ok bool) {
	for i := from; i < to; i++ {
		t := strings.TrimSpace(panel[i])
		if t == "" {
			continue
		}
		// Reject wrapped confirm headers (e.g. "Restore the conversation to the point before you\nsent this message:").
		if i+1 < to {
			next := strings.TrimSpace(panel[i+1])
			if next != "" {
				two := t + " " + next
				if isRewindConfirmHeaderText(two) {
					return -1, -1, false
				}
				if i+2 < to {
					next2 := strings.TrimSpace(panel[i+2])
					if next2 != "" && isRewindConfirmHeaderText(two+" "+next2) {
						return -1, -1, false
					}
				}
			}
		}
		if isRewindPickerHintText(t) {
			// Check whether the hint wraps onto the immediately following line
			// (e.g. narrow 46-col "Restore the code and/or conversation to\n  the point before…").
			end = i
			if i+1 < to {
				next := strings.TrimSpace(panel[i+1])
				nl := strings.ToLower(rewindNormSpace(next))
				if next != "" && !strings.HasPrefix(next, "❯") && !rewindMoreLineRe.MatchString(next) &&
					(strings.HasPrefix(nl, "the point before") || strings.HasPrefix(nl, "to the point before") || strings.HasPrefix(nl, "point before")) {
					end = i + 1
				}
			}
			return i, end, true
		}
		if i+1 < to {
			next := strings.TrimSpace(panel[i+1])
			if next != "" && !strings.HasPrefix(next, "❯") && isRewindPickerHintText(t+" "+next) {
				return i, i + 1, true
			}
		}
		// Only inspect the header block before the first list item.
		break
	}
	return -1, -1, false
}

func isOverlineRule(line string) bool {
	t := strings.TrimSpace(strings.TrimRight(line, "\r"))
	return len([]rune(t)) >= 8 && strings.Trim(t, "▔") == ""
}

func hasNormalInputBox(lines []string) bool {
	for i := len(lines) - 2; i >= 1; i-- {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "❯") || !boxTop(lines[i-1]) {
			continue
		}
		top := strings.TrimRight(lines[i-1], " \r")
		for j := i + 1; j < len(lines) && j <= i+inputLinesMost; j++ {
			if boxFoot(top, strings.TrimRight(lines[j], " \r")) {
				return true
			}
		}
	}
	return false
}

func rewindPanelLines(screen string) ([]string, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if isOverlineRule(lines[i]) {
			panel := lines[i+1:]
			if hasNormalInputBox(panel) {
				return nil, false
			}
			return panel, true
		}
	}
	return nil, false
}

// extractRewindPanelBody returns the exact normalized panel body strictly below
// the last ▔ divider (from the first non-empty line, normally "  Rewind", down
// to the last non-empty line, normally the footer), preserving line order,
// interior blank lines, indentation, and cursor ❯ position while trimming only
// trailing horizontal whitespace per line.
func extractRewindPanelBody(screen string) (string, bool) {
	panel, ok := rewindPanelLines(screen)
	if !ok {
		return "", false
	}
	first, last := -1, -1
	trimmed := make([]string, len(panel))
	for i, raw := range panel {
		if strings.IndexByte(raw, 0) >= 0 {
			return "", false
		}
		r := strings.TrimRight(raw, " \t\r")
		trimmed[i] = r
		if r != "" {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return "", false
	}
	return strings.Join(trimmed[first:last+1], "\n"), true
}

// extractRewindInputBox returns the exact rtrimmed lines inside the last normal
// Claude Code prompt box (between the top and bottom ─── rules), or false when
// no idle prompt box is present or the agent is running ("esc to interrupt").
func extractRewindInputBox(screen string) (string, bool) {
	if strings.Contains(screen, "esc to interrupt") || strings.IndexByte(screen, 0) >= 0 {
		return "", false
	}
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 2; i >= 1; i-- {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "❯") || !boxTop(lines[i-1]) {
			continue
		}
		top := strings.TrimRight(lines[i-1], " \r")
		for j := i + 1; j < len(lines) && j <= i+inputLinesMost; j++ {
			if boxFoot(top, strings.TrimRight(lines[j], " \r")) {
				boxLines := make([]string, 0, j-i)
				for k := i; k < j; k++ {
					boxLines = append(boxLines, strings.TrimRight(lines[k], " \t\r"))
				}
				return strings.Join(boxLines, "\n"), true
			}
		}
	}
	return "", false
}

type rewindPicker struct {
	selected             string
	hasCursor            bool
	onCurrent            bool
	items                []string
	selIdx               int
	prevItem             string
	nextItem             string
	moreAbove            int
	moreBelow            int
	hasMoreAbove         bool
	hasMoreBelow         bool
	sawCurrentBottom     bool
	selectedCheckingCode bool
	skippedStatus        []string
}

// position returns the selected item's distance from "(current)" (steps >= 1,
// or 0 if indeterminate) and its 0-based global index from the start of the
// list (globalIdx >= 0, or -1 if indeterminate).
func (p rewindPicker) position() (steps, globalIdx int) {
	if p.selIdx < 0 || p.onCurrent {
		return 0, -1
	}
	if p.moreBelow > 0 {
		steps = (len(p.items) - 1 - p.selIdx) + p.moreBelow
	} else if p.sawCurrentBottom {
		steps = len(p.items) - p.selIdx
	}
	return steps, p.moreAbove + p.selIdx
}

func (p rewindPicker) matchCount(targets ...string) int {
	n := 0
	for _, it := range p.items {
		if matchPickerSelectionAny(it, targets) {
			n++
		}
	}
	return n
}

func isRewindConfirmOptionLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "restore code and conversation",
		"restore conversation",
		"restore code",
		"summarize from here",
		"summarize up to here",
		"never mind":
		return true
	}
	return false
}

func isRewindConfirmOptionLine(raw string) bool {
	m := rewindOptLineRe.FindStringSubmatch(raw)
	return m != nil && isRewindConfirmOptionLabel(m[3])
}

func hasRewindConfirmOptions(panel []string) bool {
	optLines, knownOpts := 0, 0
	for _, raw := range panel {
		if m := rewindOptLineRe.FindStringSubmatch(raw); m != nil {
			optLines++
			if isRewindConfirmOptionLabel(m[3]) {
				knownOpts++
			}
		}
	}
	return optLines >= 2 && knownOpts >= 1
}

// isRewindPanelOpen reports whether a rewind picker or confirm panel appears
// open strictly below the last ▔ divider (with no normal prompt box below it).
// Intentionally lightweight so cleanup never relies on full screen parsing.
func isRewindPanelOpen(screen string) bool {
	panel, ok := rewindPanelLines(screen)
	if !ok {
		return false
	}
	if findRewindConfirmHeader(panel) >= 0 {
		return true
	}
	for _, raw := range panel {
		t := strings.TrimSpace(raw)
		if t == "Rewind" || isRewindPanelFooter(t) || isRewindConfirmOptionLine(raw) || isRewindPickerHintText(t) {
			return true
		}
	}
	return false
}

func hasNonEmptyAfter(lines []string, idx int) bool {
	for i := idx + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			return true
		}
	}
	return false
}

// rewindSecondOfTwo: line i ends a group of two lines set off by blank ones
// (or by "↑ N more"). Claude Code draws each message so, its code status right
// under it: there even "Makefile +1", a name no pattern tells from words, is
// the status and not a message.
func rewindSecondOfTwo(lines []string, i int) bool {
	blank := func(k int) bool { return k < 0 || k >= len(lines) || strings.TrimSpace(lines[k]) == "" }
	return i >= 1 && !blank(i-1) && blank(i+1) &&
		(blank(i-2) || rewindMoreLineRe.MatchString(strings.TrimSpace(lines[i-2])))
}

func parseRewindPicker(screen string) (rewindPicker, bool) {
	panel, ok := rewindPanelLines(screen)
	if !ok {
		return rewindPicker{}, false
	}
	if findRewindConfirmHeader(panel) >= 0 {
		return rewindPicker{}, false
	}
	titleIdx := -1
	titleIndent := 0
	footerIdx := -1
	for i, raw := range panel {
		t := strings.TrimSpace(raw)
		if titleIdx < 0 && t == "Rewind" {
			titleIdx = i
			titleIndent = leadingSpaces(raw)
		}
		if titleIdx >= 0 && i > titleIdx && isRewindPickerFooter(t) {
			footerIdx = i
		}
	}
	if titleIdx < 0 {
		return rewindPicker{}, false
	}
	endIdx := len(panel)
	if footerIdx > titleIdx {
		endIdx = footerIdx
	}
	_, hintEnd, hasPickerHint := findRewindPickerHint(panel, titleIdx+1, endIdx)
	if !hasPickerHint && footerIdx <= titleIdx {
		return rewindPicker{}, false
	}
	if hasRewindConfirmOptions(panel) && !hasPickerHint {
		return rewindPicker{}, false
	}
	scanStart := titleIdx + 1
	if hasPickerHint && hintEnd >= scanStart {
		scanStart = hintEnd + 1
	}
	pk := rewindPicker{selIdx: -1}
	cursorCount := 0
	justSawCursor := false
	justSawMessage := false
	sub := panel[scanStart:endIdx]
	for i, raw := range sub {
		t := strings.TrimSpace(raw)
		if t == "" {
			justSawCursor = false
			justSawMessage = false
			continue
		}
		ind := leadingSpaces(raw)
		if m := rewindMoreLineRe.FindStringSubmatch(t); m != nil && ind >= titleIndent+2 {
			n, _ := strconv.Atoi(m[2])
			if m[1] == "↑" && len(pk.items) == 0 && !pk.hasCursor {
				pk.hasMoreAbove = true
				pk.moreAbove = n
				justSawCursor = false
				justSawMessage = false
				continue
			}
			if m[1] == "↓" && !hasNonEmptyAfter(sub, i) {
				pk.hasMoreBelow = true
				pk.moreBelow = n
				justSawCursor = false
				justSawMessage = false
				continue
			}
		}
		isCursor := ind == titleIndent && strings.HasPrefix(t, "❯")
		if !isCursor && justSawMessage && ind >= titleIndent+2 {
			if rewindCheckingCodeRe.MatchString(t) {
				if justSawCursor {
					pk.selectedCheckingCode = true
				}
				pk.skippedStatus = append(pk.skippedStatus, t)
				justSawCursor = false
				justSawMessage = false
				continue
			}
			if rewindDiffLineRe.MatchString(t) || (rewindAnyDiffRe.MatchString(t) && rewindSecondOfTwo(sub, i)) {
				pk.skippedStatus = append(pk.skippedStatus, t)
				justSawCursor = false
				justSawMessage = false
				continue
			}
		}
		if isCursor {
			cursorCount++
			val := strings.TrimSpace(strings.TrimPrefix(t, "❯"))
			pk.hasCursor, pk.selected = true, val
			justSawCursor = true
			if val == "(current)" && !hasNonEmptyAfter(sub, i) {
				pk.onCurrent = true
				pk.sawCurrentBottom = true
				pk.selIdx = -1
				justSawMessage = false
			} else if val != "" {
				pk.selIdx = len(pk.items)
				pk.items = append(pk.items, val)
				justSawMessage = true
			} else {
				justSawMessage = false
			}
			continue
		}
		justSawCursor = false
		if t == "(current)" && !hasNonEmptyAfter(sub, i) {
			pk.sawCurrentBottom = true
			justSawMessage = false
			continue
		}
		pk.items = append(pk.items, t)
		justSawMessage = true
	}
	if cursorCount != 1 {
		return rewindPicker{}, false
	}
	if pk.selIdx > 0 {
		pk.prevItem = pk.items[pk.selIdx-1]
	}
	if pk.selIdx >= 0 && pk.selIdx+1 < len(pk.items) {
		pk.nextItem = pk.items[pk.selIdx+1]
	}
	return pk, pk.hasCursor
}

type rewindOption struct {
	num      int
	label    string
	selected bool
}

type rewindConfirm struct {
	quoted     []string
	options    []rewindOption
	codeLine   string
	codeBlocks int
}

// matchRewindCodeLine verifies Claude Code 2.1.330's confirmation description
// line by constructing the exact expected "in ..." suffix from expectedPaths
// (instead of splitting the screen text on " and ", which breaks filenames
// containing " and "):
//   - 1 file:   "in <name>."
//   - 2 files:  "in <name1> and <name2>." (either order)
//   - 3+ files: "in <any expected name> and <N-1> other files."
func matchRewindCodeLine(line string, expectedPaths []string) bool {
	if line == "" || len(expectedPaths) == 0 {
		return false
	}
	loc := rewindCodeRestoredRe.FindStringIndex(line)
	if loc == nil {
		return false
	}
	// rewindCodeRestoredRe ends with " in ", so keep "in " at the start of tail.
	tail := line[loc[1]-3:]
	expBases, _, err := normalizeRewindFiles(expectedPaths)
	if err != nil || len(expBases) == 0 {
		return false
	}
	switch len(expBases) {
	case 1:
		return tail == "in "+expBases[0]+"."
	case 2:
		return tail == "in "+expBases[0]+" and "+expBases[1]+"." ||
			tail == "in "+expBases[1]+" and "+expBases[0]+"."
	default:
		suffix := " and " + strconv.Itoa(len(expBases)-1) + " other files."
		for _, name := range expBases {
			if tail == "in "+name+suffix {
				return true
			}
		}
		return false
	}
}

func isRewindEditTool(name string) bool {
	switch name {
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return true
	}
	return false
}

// rewindEditedFiles collects the distinct full paths modified by Claude's edit
// tools (Write/Edit/MultiEdit/NotebookEdit) in active entries strictly after
// targetID, matching web/src/terminal/rewindFiles.ts identically.
func rewindEditedFiles(entries []convo.Entry, targetID string) []string {
	if targetID == "" {
		return nil
	}
	targetIdx := -1
	for i, e := range entries {
		if e.Role == convo.RoleUser && !e.Gone && !e.Mid && e.ID == targetID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, e := range entries[targetIdx+1:] {
		if e.Gone {
			continue
		}
		for _, p := range e.Parts {
			if p.Kind != convo.KindTool || p.Tool == nil || p.Tool.Error {
				continue
			}
			if !isRewindEditTool(p.Tool.Name) {
				continue
			}
			raw := p.Tool.Detail
			if nl := strings.IndexByte(raw, '\n'); nl >= 0 {
				raw = raw[:nl]
			}
			raw = strings.TrimRight(strings.TrimSpace(raw), "/\\")
			if raw == "" || seen[raw] || rewindFileBase(raw) == "" {
				continue
			}
			seen[raw] = true
			out = append(out, raw)
		}
	}
	return out
}

func samePathSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, p := range a {
		set[p] = true
	}
	if len(set) != len(b) {
		return false
	}
	for _, p := range b {
		if !set[p] {
			return false
		}
	}
	return true
}

// verifyRewindCodePaths compares the client-supplied full paths against the
// freshly read session log before any keys are sent to the terminal.
func verifyRewindCodePaths(entries []convo.Entry, targetID string, requestedFiles []string) ([]string, *rewindError) {
	if len(requestedFiles) == 0 {
		return nil, rwErr(http.StatusConflict, "no_code_changes", "no restorable code changes after this message")
	}
	_, reqPaths, err := normalizeRewindFiles(requestedFiles)
	if err != nil {
		return nil, rwErr(http.StatusBadRequest, "bad_request", err.Error())
	}
	logPaths := rewindEditedFiles(entries, targetID)
	if len(logPaths) == 0 {
		return nil, rwErr(http.StatusConflict, "no_code_changes", "no restorable code changes after this message")
	}
	if !samePathSet(reqPaths, logPaths) {
		return nil, rwErr(http.StatusConflict, "code_mismatch", "files to restore do not match the session log")
	}
	return logPaths, nil
}

func (c rewindConfirm) selectedOption() (rewindOption, bool) {
	for _, o := range c.options {
		if o.selected {
			return o, true
		}
	}
	return rewindOption{}, false
}

func parseRewindConfirm(screen string) (rewindConfirm, bool) {
	panel, ok := rewindPanelLines(screen)
	if !ok {
		return rewindConfirm{}, false
	}
	hdr := findRewindConfirmHeader(panel)
	if hdr < 0 {
		return rewindConfirm{}, false
	}
	startIdx := hdr + 1
	footerIdx := -1
	for i := startIdx; i < len(panel); i++ {
		if isRewindConfirmFooter(strings.TrimSpace(panel[i])) {
			footerIdx = i
		}
	}
	endIdx := len(panel)
	if footerIdx >= startIdx {
		endIdx = footerIdx
	}
	var cf rewindConfirm
	inOpts, selectedCount, knownOpts := false, 0, 0
	inCode := 0
	checkingCode := false
	for _, raw := range panel[startIdx:endIdx] {
		t := strings.TrimSpace(raw)
		if t == "" {
			if inCode == 1 {
				inCode = 2
			}
			continue
		}
		if m := rewindOptLineRe.FindStringSubmatch(raw); m != nil {
			inOpts = true
			if inCode == 1 {
				inCode = 2
			}
			n, _ := strconv.Atoi(m[2])
			sel := m[1] == "❯"
			if sel {
				selectedCount++
			}
			label := strings.TrimSpace(m[3])
			if isRewindConfirmOptionLabel(label) {
				knownOpts++
			}
			cf.options = append(cf.options, rewindOption{num: n, label: label, selected: sel})
			continue
		}
		if !inOpts && strings.HasPrefix(t, "│") {
			if inCode == 1 {
				inCode = 2
			}
			if body := strings.TrimSpace(strings.TrimPrefix(t, "│")); body != "" {
				cf.quoted = append(cf.quoted, body)
			}
			continue
		}
		if !inOpts {
			if rewindCheckingCodeRe.MatchString(t) {
				checkingCode = true
			}
			os := oneSpaced(raw)
			if os == "The code will be restored" || strings.HasPrefix(os, "The code will be restored ") {
				cf.codeBlocks++
				cf.codeLine = os
				inCode = 1
			} else if inCode == 1 {
				if strings.HasPrefix(os, "The conversation ") || strings.HasPrefix(os, "The code ") || strings.HasPrefix(os, "⚠") {
					inCode = 2
				} else {
					cf.codeLine += " " + os
				}
			}
		}
	}
	if checkingCode {
		return rewindConfirm{}, false
	}
	if len(cf.quoted) > 1 && rewindAgoOnlyRe.MatchString(cf.quoted[len(cf.quoted)-1]) {
		cf.quoted = cf.quoted[:len(cf.quoted)-1]
	} else if len(cf.quoted) > 0 {
		if trimmed := rewindAgoTailRe.ReplaceAllString(cf.quoted[len(cf.quoted)-1], ""); trimmed != "" {
			cf.quoted[len(cf.quoted)-1] = trimmed
		}
	}
	if len(cf.quoted) == 0 || len(cf.options) < 2 || selectedCount != 1 || knownOpts < 1 {
		return rewindConfirm{}, false
	}
	return cf, true
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func matchEllipsisPrefix(got, wantFirst, wantAll string) bool {
	if !strings.HasSuffix(got, "…") && !strings.HasSuffix(got, "...") {
		return false
	}
	prefix := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(got, "…"), "..."))
	if prefix == "" {
		return false
	}
	prefRunes := len([]rune(prefix))
	firstRunes := len([]rune(wantFirst))
	if prefRunes < min(4, firstRunes) {
		return false
	}
	// Ellipsis only matches when the target actually has more content beyond prefix
	// (either later on the first line or on subsequent lines).
	if (strings.HasPrefix(wantFirst, prefix) && len(wantFirst) > len(prefix)) ||
		(strings.HasPrefix(wantAll, prefix) && len(wantAll) > len(prefix)) {
		return true
	}
	sqPref, sqFirst, sqAll := rewindNoSpace(prefix), rewindNoSpace(wantFirst), rewindNoSpace(wantAll)
	if len([]rune(sqPref)) < min(4, len([]rune(sqFirst))) {
		return false
	}
	return (strings.HasPrefix(sqFirst, sqPref) && len(sqFirst) > len(sqPref)) ||
		(strings.HasPrefix(sqAll, sqPref) && len(sqAll) > len(sqPref))
}

func matchPickerSelection(selected, targetText string) bool {
	wantFirst, wantAll := rewindNormSpace(firstNonEmptyLine(targetText)), rewindNormSpace(targetText)
	if wantFirst == "" {
		return false
	}
	check := func(sel string) bool {
		got := rewindNormSpace(sel)
		if got == "" {
			return false
		}
		if got == wantFirst || got == wantAll {
			return true
		}
		if strings.HasSuffix(got, "…") || strings.HasSuffix(got, "...") {
			return matchEllipsisPrefix(got, wantFirst, wantAll)
		}
		return false
	}
	if check(selected) {
		return true
	}
	if !rewindPrevSessionRe.MatchString(targetText) {
		if stripped := rewindPrevSessionRe.ReplaceAllString(strings.TrimSpace(selected), ""); stripped != strings.TrimSpace(selected) {
			return check(stripped)
		}
	}
	return false
}

func matchPickerSelectionAny(selected string, candidates []string) bool {
	for _, c := range candidates {
		if matchPickerSelection(selected, c) {
			return true
		}
	}
	return false
}

func matchConfirmQuote(quoted []string, targetText string) bool {
	got, wantFirst, wantAll := rewindNormSpace(strings.Join(quoted, " ")), rewindNormSpace(firstNonEmptyLine(targetText)), rewindNormSpace(targetText)
	if got == "" || wantAll == "" {
		return false
	}
	if got == wantAll || got == wantFirst {
		return true
	}
	if len(quoted) > 1 {
		sqGot := rewindNoSpace(got)
		if sqGot == rewindNoSpace(wantAll) || sqGot == rewindNoSpace(wantFirst) {
			return true
		}
	}
	if strings.HasSuffix(got, "…") || strings.HasSuffix(got, "...") {
		return matchEllipsisPrefix(got, wantFirst, wantAll)
	}
	return false
}

func matchConfirmQuoteAny(quoted []string, candidates []string) bool {
	for _, c := range candidates {
		if matchConfirmQuote(quoted, c) {
			return true
		}
	}
	return false
}

func pickerSelectionIsTruncated(selected string, displayTexts []string) bool {
	sel := strings.TrimSpace(selected)
	if stripped := rewindPrevSessionRe.ReplaceAllString(sel, ""); stripped != sel {
		sel = strings.TrimSpace(stripped)
	}
	got := rewindNormSpace(sel)
	if !strings.HasSuffix(got, "…") && !strings.HasSuffix(got, "...") {
		return false
	}
	for _, c := range displayTexts {
		wantFirst := rewindNormSpace(firstNonEmptyLine(c))
		wantAll := rewindNormSpace(c)
		if got == wantAll {
			return false
		}
		if got == wantFirst && wantFirst == wantAll {
			return false
		}
	}
	return true
}

func confirmQuoteIsTruncated(quoted []string, displayTexts []string) bool {
	got := rewindNormSpace(strings.Join(quoted, " "))
	if !strings.HasSuffix(got, "…") && !strings.HasSuffix(got, "...") {
		return false
	}
	for _, c := range displayTexts {
		wantFirst := rewindNormSpace(firstNonEmptyLine(c))
		wantAll := rewindNormSpace(c)
		if got == wantAll {
			return false
		}
		if got == wantFirst && wantFirst == wantAll {
			return false
		}
	}
	return true
}

func screenAboveAndBox(screen string) (above, box string, hasBox bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 2; i >= 1; i-- {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "❯") || !boxTop(lines[i-1]) {
			continue
		}
		top := strings.TrimRight(lines[i-1], " \r")
		for j := i + 1; j < len(lines) && j <= i+inputLinesMost; j++ {
			if boxFoot(top, strings.TrimRight(lines[j], " \r")) {
				parts := []string{strings.TrimSpace(strings.TrimPrefix(t, "❯"))}
				for k := i + 1; k < j; k++ {
					parts = append(parts, strings.TrimSpace(lines[k]))
				}
				return strings.Join(lines[:i-1], "\n"), strings.Join(parts, "\n"), true
			}
		}
	}
	return "", "", false
}

func countImageTokens(s string) int {
	return len(rewindImageTokenRe.FindAllStringIndex(s, -1))
}

func hasNonImageText(s string) bool {
	return rewindNormSpace(rewindImageTokenRe.ReplaceAllString(s, "")) != ""
}

// matchInputRefill is the single rule authorizing Ctrl+C on Claude Code's
// refilled input box: every paragraph (preserving blank-line boundaries while
// normalizing soft wraps and [Image #N] numbers) and the total image token
// count must match the target exactly.
func matchInputRefill(boxText, targetText string) bool {
	if countImageTokens(boxText) != countImageTokens(targetText) {
		return false
	}
	if hasNonImageText(targetText) && !hasNonImageText(boxText) {
		return false
	}
	gotParas := normParagraphs(normalizeImageTokens(boxText))
	wantParas := normParagraphs(normalizeImageTokens(targetText))
	return len(wantParas) > 0 && slices.Equal(gotParas, wantParas)
}

// matchInputRefillFolded is matchInputRefill for a long message, which Claude
// Code puts back folded ("[Pasted text #8 +39 lines]"): what is written around
// the one fold must be the target's beginning and end, and the part between
// must have exactly as many newlines as the fold says. (The box was empty
// before the rewind, so a fold of that size is the message just put back.)
func matchInputRefillFolded(boxText, targetText string) bool {
	if countImageTokens(boxText) != countImageTokens(targetText) {
		return false
	}
	box := squeeze(normalizeImageTokens(boxText))
	m := rewindFoldRe.FindStringSubmatchIndex(box)
	if m == nil || rewindFoldRe.MatchString(box[m[1]:]) {
		return false
	}
	want := strings.ReplaceAll(normalizeImageTokens(targetText), "\r\n", "\n")
	rest, ok := cutSqueezed(want, box[:m[0]], false)
	if !ok {
		return false
	}
	if rest, ok = cutSqueezed(rest, box[m[1]:], true); !ok {
		return false
	}
	n, err := strconv.Atoi(box[m[2]:m[3]])
	return err == nil && n > 0 && strings.Count(strings.Trim(rest, "\n"), "\n") == n
}

// cutSqueezed takes part (its white space squeezed out) off the beginning or
// the end of s, whose white space does not count.
func cutSqueezed(s, part string, atEnd bool) (string, bool) {
	left, rs := []rune(part), []rune(s)
	for len(left) > 0 {
		if len(rs) == 0 {
			return "", false
		}
		i, k := 0, 0
		if atEnd {
			i, k = len(rs)-1, len(left)-1
		}
		if squeeze(string(rs[i])) != "" {
			if rs[i] != left[k] {
				return "", false
			}
			left = slices.Delete(left, k, k+1)
		}
		rs = slices.Delete(rs, i, i+1)
	}
	return string(rs), true
}

func matchInputRefillAny(boxText string, candidates []string) bool {
	for _, c := range candidates {
		if matchInputRefill(boxText, c) || matchInputRefillFolded(boxText, c) {
			return true
		}
	}
	return false
}

// matchInputRefillLandedAny checks whether Claude Code's input box shows the
// rewound message landed (including folded/scrolled boxes where Ctrl+C will be
// skipped and Warning="input_not_cleared" returned).
func matchInputRefillLandedAny(boxText string, candidates []string) bool {
	if matchInputRefillAny(boxText, candidates) {
		return true
	}
	gotParas := normParagraphs(normalizeImageTokens(boxText))
	if len(gotParas) == 0 {
		return false
	}
	for _, c := range candidates {
		wantParas := normParagraphs(normalizeImageTokens(c))
		if len(wantParas) == 0 {
			continue
		}
		if hasNonImageText(firstNonEmptyLine(c)) && strings.HasPrefix(gotParas[0], firstRunes(wantParas[0], 40)) {
			return true
		}
		if typedPasted.MatchString(gotParas[0]) && strings.Contains(strings.TrimRight(c, "\n"), "\n") {
			return true
		}
	}
	return false
}

type claudeRewindPlan struct {
	Steps             int
	TargetIndex       int      // 0-based index of target among loaded active user messages (oldest = 0)
	HasTargetIndex    bool     // true when TargetIndex is the exact global index from start of log
	PartialLog        bool     // true when earlier log entries were not loaded (tail-only load)
	TargetText        string   // refill text for web composer (without [Image #N]; may be empty for image-only)
	DisplayTexts      []string // candidate display texts as Claude Code renders them in picker/confirm
	RawText           string   // raw text as Claude Code refills into terminal input box
	PrevDisplay       string   // display text of previous active user message (for disambiguating duplicates)
	NextDisplay       string   // display text of next active user message (for disambiguating duplicates)
	OtherDisplays     []string // display texts of all other loaded active user messages (for prefix-collision checks)
	Ambiguous         bool
	CanDisambiguate   bool
	WithdrawnSnippets []string
	RestoreCode       bool
	ExpectedFiles     []string
}

func (p claudeRewindPlan) displayTexts() []string {
	if len(p.DisplayTexts) > 0 {
		return p.DisplayTexts
	}
	if strings.TrimSpace(p.TargetText) != "" {
		return []string{p.TargetText}
	}
	return nil
}

// tellsAlikeApart reports whether messages that begin alike can be told apart
// at all: by their neighbours, or — the whole log being loaded — by the place
// in the list, counted from both its ends (checked by pickerDisambiguated).
func (p claudeRewindPlan) tellsAlikeApart() bool {
	return p.CanDisambiguate || (p.Ambiguous && p.HasTargetIndex && !p.PartialLog)
}

func (p claudeRewindPlan) otherMatchesPicker(selected string) bool {
	for _, other := range p.OtherDisplays {
		if matchPickerSelection(selected, other) {
			return true
		}
	}
	return false
}

func (p claudeRewindPlan) otherMatchesConfirm(quoted []string) bool {
	for _, other := range p.OtherDisplays {
		if matchConfirmQuote(quoted, other) {
			return true
		}
	}
	return false
}

func (p claudeRewindPlan) refillMatchCandidates() []string {
	var out []string
	refText := p.RawText
	if strings.TrimSpace(refText) == "" {
		refText = p.TargetText
	}
	refHasText := hasNonImageText(refText)
	refImgs := countImageTokens(refText)
	add := func(s string) {
		if strings.TrimSpace(s) == "" {
			return
		}
		// Never allow a tag-stripped display candidate to drop all non-image
		// text or alter the image token count relative to the raw original.
		if strings.TrimSpace(refText) != "" {
			if countImageTokens(s) != refImgs {
				return
			}
			if refHasText && !hasNonImageText(s) {
				return
			}
		}
		for _, prev := range out {
			if prev == s {
				return
			}
		}
		out = append(out, s)
	}
	add(p.RawText)
	for _, d := range p.DisplayTexts {
		add(d)
	}
	if refImgs == 0 {
		add(p.TargetText)
	}
	return out
}

// claudeRewindShellPath mirrors web/src/terminal/paths.ts shellPath so the
// pre-rewind 100 KiB length check accounts for expanded host image paths.
func claudeRewindShellPath(p string) string {
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f {
			return ""
		}
	}
	if rewindSafeShellPath.MatchString(p) {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// claudeRewindExpandedLen computes the UTF-8 byte length that the web composer
// will send to Claude Code after isolating each image path on its own line.
func claudeRewindExpandedLen(refillText string, imgPaths []string) int {
	n := len(refillText)
	validCount := 0
	for _, p := range imgPaths {
		if !isValidRewindImagePath(p) {
			continue
		}
		q := claudeRewindShellPath(p)
		if q == "" {
			continue
		}
		if validCount > 0 {
			n++ // '\n' between image path lines
		}
		n += len(q)
		validCount++
	}
	if validCount > 0 && len(refillText) > 0 {
		n++ // '\n' between last image path and text
	}
	return n
}

func entryUserText(e convo.Entry) (text string, truncated bool) {
	var parts []string
	for _, p := range e.Parts {
		if p.Kind == convo.KindText && p.Text != "" {
			parts = append(parts, p.Text)
			if p.Truncated {
				truncated = true
			}
		}
	}
	return strings.Join(parts, "\n"), truncated
}

func entryDisplayText(e convo.Entry) string {
	if strings.TrimSpace(e.RewindDisplay) != "" {
		return e.RewindDisplay
	}
	txt, _ := entryUserText(e)
	if strings.TrimSpace(txt) == "" {
		return ""
	}
	return convo.StripClaudeDisplayTags(txt)
}

func entryImagePaths(entries []convo.Entry, targetID string) (paths []string, total int) {
	for _, e := range entries {
		if e.Role != convo.RoleUser || e.Gone || e.Mid || e.ID != targetID {
			continue
		}
		for _, p := range e.Parts {
			if p.Kind == convo.KindImage {
				total++
				paths = append(paths, p.Path)
			}
		}
		return paths, total
	}
	return nil, 0
}

func entryMessageTime(entries []convo.Entry, targetID string) time.Time {
	for _, e := range entries {
		if e.Role != convo.RoleUser || e.Gone || e.Mid || e.ID != targetID {
			continue
		}
		ts := strings.TrimSpace(e.Time)
		if ts == "" {
			return time.Time{}
		}
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			return t.UTC()
		}
		return time.Time{}
	}
	return time.Time{}
}

func hasActiveRewindTarget(entries []convo.Entry, targetID string) bool {
	for _, e := range entries {
		if e.Role == convo.RoleUser && !e.Gone && !e.Mid && e.ID != "" && e.ID == targetID {
			return true
		}
	}
	return false
}

func buildClaudeRewindPlan(entries []convo.Entry, targetID, fullText string) (claudeRewindPlan, *rewindError) {
	var msg *convo.ClaudeRewindMessage
	if fullText != "" {
		m := convo.ClaudeRewindMessage{
			RefillText:   fullText,
			DisplayTexts: []string{convo.StripClaudeDisplayTags(fullText)},
			RawText:      fullText,
		}
		msg = &m
	}
	return buildClaudeRewindPlanWithMsg(entries, targetID, msg)
}

func buildClaudeRewindPlanWithMsg(entries []convo.Entry, targetID string, fullMsg *convo.ClaudeRewindMessage) (claudeRewindPlan, *rewindError) {
	type activeUser struct {
		idx       int
		text      string
		disp      string
		dispFirst string
		truncated bool
	}
	var users []activeUser
	targetIdx := -1
	for i, e := range entries {
		if e.Role != convo.RoleUser || e.Gone || e.Mid || e.ID == "" {
			continue
		}
		txt, trunc := entryUserText(e)
		disp := entryDisplayText(e)
		if e.ID == targetID {
			targetIdx = len(users)
		}
		users = append(users, activeUser{
			idx:       i,
			text:      txt,
			disp:      disp,
			dispFirst: rewindNormSpace(firstNonEmptyLine(disp)),
			truncated: trunc,
		})
	}
	if targetIdx < 0 {
		return claudeRewindPlan{}, rwErr(http.StatusConflict, "message_not_found", "that message is no longer in the active conversation")
	}
	target := users[targetIdx]
	var displayTexts []string
	var rawText string
	if fullMsg != nil {
		if len(fullMsg.RefillText) > maxSendText {
			return claudeRewindPlan{}, rwErr(http.StatusConflict, "message_too_long", "message exceeds the 100 KiB composer limit and cannot be restored completely")
		}
		target.text = fullMsg.RefillText
		displayTexts = append([]string(nil), fullMsg.DisplayTexts...)
		rawText = fullMsg.RawText
		if len(displayTexts) > 0 {
			target.disp = displayTexts[0]
			target.dispFirst = rewindNormSpace(firstNonEmptyLine(displayTexts[0]))
		}
		target.truncated = false
	} else {
		if target.truncated {
			return claudeRewindPlan{}, rwErr(http.StatusConflict, "message_text_unavailable", "could not read the full original text of this message from the session log")
		}
		if len(target.text) > maxSendText {
			return claudeRewindPlan{}, rwErr(http.StatusConflict, "message_too_long", "message exceeds the 100 KiB composer limit and cannot be restored completely")
		}
		if target.disp != "" {
			displayTexts = []string{target.disp}
		}
		rawText = target.text
	}
	imgPaths, _ := entryImagePaths(entries, targetID)
	if claudeRewindExpandedLen(target.text, imgPaths) > maxSendText {
		return claudeRewindPlan{}, rwErr(http.StatusConflict, "message_too_long", "message exceeds the 100 KiB composer limit and cannot be restored completely")
	}
	if target.dispFirst == "" || len(displayTexts) == 0 {
		return claudeRewindPlan{}, rwErr(http.StatusConflict, "not_ready", "cannot match an empty message in the rewind list")
	}
	users[targetIdx] = target
	steps := len(users) - targetIdx
	if steps < 1 || steps > rewindMaxSteps {
		return claudeRewindPlan{}, rwErr(http.StatusConflict, "not_ready", "message is too far back to rewind automatically")
	}

	var prevDisp, nextDisp string
	if targetIdx > 0 {
		prevDisp = users[targetIdx-1].disp
	}
	if targetIdx+1 < len(users) {
		nextDisp = users[targetIdx+1].disp
	}
	// (The first and the last message have no neighbour on one side: an alike
	// one that has a neighbour there is told apart by that.)
	ambiguous := false
	targetPrevFirst := rewindNormSpace(firstNonEmptyLine(prevDisp))
	targetNextFirst := rewindNormSpace(firstNonEmptyLine(nextDisp))
	canDisambiguate := true
	otherDisplays := make([]string, 0, max(0, len(users)-1))
	for i, u := range users {
		if i == targetIdx {
			continue
		}
		if u.disp != "" {
			otherDisplays = append(otherDisplays, u.disp)
		}
		if u.dispFirst != target.dispFirst {
			continue
		}
		ambiguous = true
		if canDisambiguate {
			otherPrev := ""
			if i > 0 {
				otherPrev = users[i-1].dispFirst
			}
			otherNext := ""
			if i+1 < len(users) {
				otherNext = users[i+1].dispFirst
			}
			if otherPrev == targetPrevFirst && otherNext == targetNextFirst {
				canDisambiguate = false
			}
		}
	}

	var keptBuf strings.Builder
	for _, e := range entries[:target.idx] {
		if e.Gone {
			continue
		}
		for _, p := range e.Parts {
			if p.Kind == convo.KindText && p.Text != "" {
				keptBuf.WriteString(oneSpaced(p.Text) + "\n")
			}
		}
	}
	kept, seen := keptBuf.String(), map[string]bool{}
	var snippets []string
	for _, e := range entries[target.idx:] {
		if e.Gone || (e.Role != convo.RoleUser && e.Role != convo.RoleAssistant) {
			continue
		}
		for _, p := range e.Parts {
			if p.Kind != convo.KindText {
				continue
			}
			line := oneSpaced(firstNonEmptyLine(p.Text))
			if r := []rune(line); len(r) < 3 {
				continue
			} else if len(r) > 36 {
				line = string(r[:36])
			}
			if !seen[line] && !strings.Contains(kept, line) {
				seen[line] = true
				snippets = append(snippets, line)
			}
			if len(snippets) >= 12 {
				break
			}
		}
		if len(snippets) >= 12 {
			break
		}
	}
	return claudeRewindPlan{
		Steps:             steps,
		TargetIndex:       targetIdx,
		HasTargetIndex:    true,
		TargetText:        target.text,
		DisplayTexts:      displayTexts,
		RawText:           rawText,
		PrevDisplay:       prevDisp,
		NextDisplay:       nextDisp,
		OtherDisplays:     otherDisplays,
		Ambiguous:         ambiguous,
		CanDisambiguate:   ambiguous && canDisambiguate,
		WithdrawnSnippets: snippets,
	}, nil
}

type claudeRewindCommit struct {
	started  bool
	remoteAt time.Time
}

type claudeRewindPane interface {
	verify(ctx context.Context) error
	press(ctx context.Context, keys ...string) error
	pickerEnter(ctx context.Context, panelBody string) error
	commitEnter(ctx context.Context, panelBody string, restoreCode bool, expectedFiles []string) (claudeRewindCommit, error)
	clearInput(ctx context.Context, boxBody string) error
	waitInFlight(ctx context.Context) error
	screen(ctx context.Context) (string, error)
	colorScreen(ctx context.Context) (string, error)
}

type claudeRewindResult struct {
	OK            bool      `json:"ok"`
	Text          string    `json:"text,omitempty"`
	Images        []string  `json:"images,omitempty"`
	MissingImages int       `json:"missing_images,omitempty"`
	Warning       string    `json:"warning,omitempty"`
	RestoredCode  bool      `json:"restored_code,omitempty"`
	remoteAt      time.Time // remote host clock captured at commit time
	needsCleanup  bool      // true when Phase-1 cleanup could not finish before returning
}

func logRewindMismatch(code, stage, actualLine string, plan claudeRewindPlan) {
	selRunes, selHasImg := rewindLineDiag(actualLine)
	wantFirst := ""
	if d := plan.displayTexts(); len(d) > 0 {
		wantFirst = firstNonEmptyLine(d[0])
	}
	wantRunes, wantHasImg := rewindLineDiag(wantFirst)
	slog.Warn("claude rewind mismatch",
		"code", code,
		"stage", stage,
		"steps", plan.Steps,
		"selected_runes", selRunes,
		"selected_has_image_token", selHasImg,
		"target_runes", wantRunes,
		"target_has_image_token", wantHasImg,
	)
}

// pickerDisambiguated reports whether the selected item in p is uniquely
// identified by both immediately adjacent picker items matching plan's
// PrevDisplay and NextDisplay. A single-side check is only permitted when the
// target is genuinely at the start/end of the conversation OR backed by an
// exact "↑/↓ N more" scroll count matching the expected list position. When
// plan.PartialLog is true (tail-only load), TargetIndex is local and must not
// be compared against the global picker index; stepsFromCurrent is required
// instead. Any ambiguity with skipped status sub-lines causes immediate refusal.
func pickerDisambiguated(p rewindPicker, plan claudeRewindPlan, displayTexts []string) bool {
	steps, globalIdx := p.position()
	if globalIdx < 0 {
		return false
	}
	for _, st := range p.skippedStatus {
		if matchPickerSelectionAny(st, displayTexts) ||
			(plan.PrevDisplay != "" && matchPickerSelection(st, plan.PrevDisplay)) ||
			(plan.NextDisplay != "" && matchPickerSelection(st, plan.NextDisplay)) {
			return false
		}
	}
	if plan.Steps > 0 {
		if plan.PartialLog {
			if steps <= 0 || steps != plan.Steps {
				return false
			}
		} else if steps > 0 && steps != plan.Steps {
			return false
		}
	}
	useGlobalIndex := !plan.PartialLog && (plan.HasTargetIndex || plan.TargetIndex > 0)
	if useGlobalIndex && globalIdx != plan.TargetIndex {
		return false
	}
	upperVerified := false
	if plan.PrevDisplay == "" {
		if !plan.PartialLog {
			if p.prevItem != "" || globalIdx != 0 {
				return false
			}
			upperVerified = true
		} else if plan.Steps <= 0 || steps != plan.Steps {
			return false
		}
	} else if p.prevItem != "" {
		if !matchPickerSelection(p.prevItem, plan.PrevDisplay) {
			return false
		}
		upperVerified = true
	} else {
		if !p.hasMoreAbove || p.moreAbove <= 0 || plan.Steps <= 0 || steps != plan.Steps {
			return false
		}
	}
	lowerVerified := false
	if plan.NextDisplay == "" {
		if p.nextItem != "" || steps != 1 {
			return false
		}
		lowerVerified = true
	} else if p.nextItem != "" {
		if !matchPickerSelection(p.nextItem, plan.NextDisplay) {
			return false
		}
		lowerVerified = true
	} else {
		if !p.hasMoreBelow || p.moreBelow <= 0 || plan.Steps <= 0 || steps != plan.Steps {
			return false
		}
	}
	if !upperVerified && !lowerVerified {
		return false
	}
	if p.prevItem != "" && p.nextItem != "" {
		// Ensure no other visible item in the picker matches the same (prev, item, next) triple.
		tripleMatches := 0
		for i := 1; i+1 < len(p.items); i++ {
			if matchPickerSelectionAny(p.items[i], displayTexts) &&
				matchPickerSelection(p.items[i-1], plan.PrevDisplay) &&
				matchPickerSelection(p.items[i+1], plan.NextDisplay) {
				tripleMatches++
			}
		}
		if tripleMatches == 1 {
			return true
		}
	} else if plan.CanDisambiguate || !plan.Ambiguous {
		return true
	}
	// Alike with the same neighbours ("continue" three times over): only the
	// place tells, and only when it is known from both ends of the list, which
	// then is as long as the log says.
	return useGlobalIndex && plan.Steps > 0 && steps == plan.Steps
}

type pickerAnchor struct {
	set       bool
	selected  string
	steps     int
	globalIdx int
	prevItem  string
	nextItem  string
}

func makePickerAnchor(p rewindPicker) pickerAnchor {
	steps, globalIdx := p.position()
	return pickerAnchor{
		set:       true,
		selected:  p.selected,
		steps:     steps,
		globalIdx: globalIdx,
		prevItem:  p.prevItem,
		nextItem:  p.nextItem,
	}
}

func (p rewindPicker) sameAnchor(a pickerAnchor) bool {
	steps, globalIdx := p.position()
	return p.selected == a.selected &&
		steps == a.steps &&
		globalIdx == a.globalIdx &&
		p.prevItem == a.prevItem &&
		p.nextItem == a.nextItem
}

func verifyPickerTarget(p rewindPicker, plan claudeRewindPlan, displayTexts []string) (matched, ambiguous, posVerified bool) {
	steps, globalIdx := p.position()
	if globalIdx < 0 || !matchPickerSelectionAny(p.selected, displayTexts) {
		return false, false, false
	}
	if steps > 0 && plan.Steps > 0 && steps != plan.Steps {
		return false, false, false
	}
	useGlobalIndex := !plan.PartialLog && (plan.HasTargetIndex || plan.TargetIndex > 0)
	if useGlobalIndex && globalIdx != plan.TargetIndex {
		return false, false, false
	}
	truncated := pickerSelectionIsTruncated(p.selected, displayTexts)
	prefixCollides := plan.otherMatchesPicker(p.selected)
	multi := plan.Ambiguous || p.matchCount(displayTexts...) > 1 || prefixCollides
	if multi {
		if !pickerDisambiguated(p, plan, displayTexts) {
			return false, true, false
		}
		return true, false, true
	}
	if truncated && plan.Steps > 0 && steps != plan.Steps {
		return false, false, false
	}
	posOK := plan.Steps > 0 && steps == plan.Steps && (!useGlobalIndex || globalIdx == plan.TargetIndex)
	return true, false, posOK
}

func verifyConfirmQuote(cf rewindConfirm, plan claudeRewindPlan, displayTexts []string, pickerPosVerified bool) bool {
	if !matchConfirmQuoteAny(cf.quoted, displayTexts) {
		return false
	}
	if confirmQuoteIsTruncated(cf.quoted, displayTexts) && plan.otherMatchesConfirm(cf.quoted) {
		return pickerPosVerified
	}
	return true
}

type rewindCloseStatus int

const (
	rewindCloseDone rewindCloseStatus = iota
	rewindCloseStillOpen
	rewindCloseIncomplete
)

// closeRewindPanel checks the screen and sends Esc only while a rewind picker
// or confirm panel is visibly open. Returns rewindCloseDone once verified
// closed (or after an identity change, when no further keys may be sent),
// rewindCloseStillOpen if the panel remains visibly open after two Esc presses,
// or rewindCloseIncomplete if screen reads/presses failed due to transport/ctx.
func closeRewindPanel(ctx context.Context, pane claudeRewindPane, recheck bool) rewindCloseStatus {
	checked := false
	pressed := false
	for range 2 {
		scr, serr := pane.screen(ctx)
		if serr != nil {
			if isIdentityErr(serr) {
				return rewindCloseDone
			}
			return rewindCloseIncomplete
		}
		if !isRewindPanelOpen(scr) {
			if recheck && !checked && !pressed {
				checked = true
				sleepCtx(ctx, claudeRewindStep)
				scr, serr = pane.screen(ctx)
				if serr != nil {
					if isIdentityErr(serr) {
						return rewindCloseDone
					}
					return rewindCloseIncomplete
				}
			}
			if !isRewindPanelOpen(scr) {
				return rewindCloseDone
			}
		}
		if perr := pane.press(ctx, "esc"); perr != nil {
			if isIdentityErr(perr) {
				return rewindCloseDone
			}
			return rewindCloseIncomplete
		}
		pressed = true
		sleepCtx(ctx, claudeRewindStep)
	}
	scr, serr := pane.screen(ctx)
	if serr != nil {
		if isIdentityErr(serr) {
			return rewindCloseDone
		}
		return rewindCloseIncomplete
	}
	if !isRewindPanelOpen(scr) {
		return rewindCloseDone
	}
	return rewindCloseStillOpen
}

func claudeRewind(ctx context.Context, pane claudeRewindPane, plan claudeRewindPlan) (claudeRewindResult, *rewindError) {
	if plan.Ambiguous && !plan.tellsAlikeApart() {
		return claudeRewindResult{}, rwErr(http.StatusConflict, "ambiguous_message", "multiple messages share the same first line")
	}
	displayTexts := plan.displayTexts()
	if plan.Steps < 1 || len(displayTexts) == 0 {
		return claudeRewindResult{}, rwErr(http.StatusConflict, "not_ready", "invalid rewind target")
	}
	if plan.RestoreCode && len(plan.ExpectedFiles) == 0 {
		return claudeRewindResult{}, rwErr(http.StatusConflict, "no_code_changes", "no restorable code changes after this message")
	}
	if err := pane.verify(ctx); err != nil {
		return claudeRewindResult{}, asRewindErr(err)
	}
	checkGreyed := func(cctx context.Context) func() string {
		return func() string {
			raw, err := pane.colorScreen(cctx)
			if err != nil || raw == "" || claudeOwner(sgr.ReplaceAllString(raw, ""), false) != "main" {
				return ""
			}
			return greyedIn(raw)
		}
	}

	initialScreen, err := pane.screen(ctx)
	if err != nil {
		return claudeRewindResult{}, asRewindErr(err)
	}
	if isRewindPanelOpen(initialScreen) {
		return claudeRewindResult{}, rwErr(http.StatusConflict, "not_ready", "a rewind panel is already open")
	}
	if ierr := idleInput(initialScreen, checkGreyed(ctx)); ierr != nil {
		switch {
		case errors.Is(ierr, errBusyAgent):
			return claudeRewindResult{}, rwErr(http.StatusConflict, "agent_busy", "the agent is busy")
		case errors.Is(ierr, errDraft):
			return claudeRewindResult{}, rwErr(http.StatusConflict, "input_not_empty", "terminal input box has unsent text")
		default:
			return claudeRewindResult{}, rwErr(http.StatusConflict, "not_ready", "terminal is not ready for rewind")
		}
	}

	initialAbove, _, _ := screenAboveAndBox(initialScreen)
	initialAboveNorm := oneSpaced(initialAbove)
	var markers []string
	for _, sn := range plan.WithdrawnSnippets {
		if strings.Contains(initialAboveNorm, sn) {
			markers = append(markers, sn)
		}
	}

	// Phase 1 cleanup: independent bounded context; waits for all in-flight
	// remote commands to finish first, then presses Esc ONLY while a rewind
	// panel is visibly open and NEVER after identity change or commit.
	committed := false
	keysSent := false
	cleanup := func(cause error) (claudeRewindResult, *rewindError) {
		re := asRewindErr(cause)
		if committed || isIdentityErr(re) || !keysSent {
			return claudeRewindResult{}, re
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeRewindCleanupWait)
		defer cancel()
		if pane.waitInFlight(cctx) != nil {
			return claudeRewindResult{needsCleanup: true}, re
		}
		switch closeRewindPanel(cctx, pane, ctx.Err() != nil) {
		case rewindCloseDone:
			return claudeRewindResult{}, re
		case rewindCloseStillOpen:
			return claudeRewindResult{}, rwErr(http.StatusBadGateway, "panel_not_closed", "could not close the rewind panel; press Esc in the terminal")
		default:
			return claudeRewindResult{needsCleanup: true}, re
		}
	}

	// Open picker via rapid double-Esc, step up to target, verify selection.
	keysSent = true
	if err := pane.press(ctx, "esc", "esc"); err != nil {
		return cleanup(err)
	}
	var pk rewindPicker
	if !waitScreen(ctx, pane, claudeRewindWait, func(scr string) bool { var ok bool; pk, ok = parseRewindPicker(scr); return ok }) {
		if ctx.Err() != nil {
			return cleanup(ctx.Err())
		}
		return cleanup(rwErr(http.StatusConflict, "picker_not_opened", "rewind picker did not open"))
	}
	if pk.matchCount(displayTexts...) > 1 && !plan.tellsAlikeApart() {
		return cleanup(rwErr(http.StatusConflict, "ambiguous_message", "multiple messages share the same first line"))
	}
	for range plan.Steps {
		if err := pane.press(ctx, "up"); err != nil {
			return cleanup(err)
		}
	}
	const maxScreenVerifyAttempts = 3
	var firstAnchor pickerAnchor
	pickerPosVerified := false
	for attempt := 0; attempt < maxScreenVerifyAttempts; attempt++ {
		var pickedOK, sawPicker, sawAmbiguous, anchorChanged bool
		var lastPk rewindPicker
		var verifiedPickBody string
		var attemptPosVerified bool
		waitScreen(ctx, pane, claudeRewindWait, func(scr string) bool {
			p, ok := parseRewindPicker(scr)
			if !ok {
				return false
			}
			sawPicker, lastPk = true, p
			if firstAnchor.set && !p.sameAnchor(firstAnchor) {
				anchorChanged = true
				pickedOK = false
				return true
			}
			matched, isAmb, posOK := verifyPickerTarget(p, plan, displayTexts)
			if !matched {
				if isAmb {
					sawAmbiguous = true
					pickedOK = false
					return true
				}
				pickedOK = false
				return false
			}
			sawAmbiguous = false
			if plan.RestoreCode && p.selectedCheckingCode {
				pickedOK = false
				return false
			}
			body, okBody := extractRewindPanelBody(scr)
			if !okBody {
				pickedOK = false
				return false
			}
			verifiedPickBody = body
			attemptPosVerified = posOK
			pickedOK = true
			return true
		})
		if ctx.Err() != nil {
			return cleanup(ctx.Err())
		}
		if anchorChanged {
			logRewindMismatch("target_mismatch", "picker_retry_changed", lastPk.selected, plan)
			return cleanup(rwErr(http.StatusConflict, "target_mismatch", "rewind list changed before confirmation"))
		}
		if sawPicker && sawAmbiguous {
			return cleanup(rwErr(http.StatusConflict, "ambiguous_message", "multiple messages share the same first line"))
		}
		if !pickedOK {
			logRewindMismatch("target_mismatch", "picker_verify", lastPk.selected, plan)
			return cleanup(rwErr(http.StatusConflict, "target_mismatch", "selected message in rewind list does not match target"))
		}
		if !firstAnchor.set {
			firstAnchor = makePickerAnchor(lastPk)
			pickerPosVerified = attemptPosVerified
		}
		// Atomically verify the entire verified picker panel body on host before
		// sending Enter; retry up to 3 times if the screen changed in flight.
		err := pane.pickerEnter(ctx, verifiedPickBody)
		if err == nil {
			break
		}
		re := asRewindErr(err)
		if re.code == "screen_changed" {
			if attempt+1 < maxScreenVerifyAttempts {
				continue
			}
			logRewindMismatch("target_mismatch", "picker_enter", lastPk.selected, plan)
			return cleanup(rwErr(http.StatusConflict, "target_mismatch", "selected message in rewind list does not match target"))
		}
		if re.code == "target_mismatch" {
			logRewindMismatch(re.code, "picker_enter", lastPk.selected, plan)
		}
		return cleanup(err)
	}
	var cf rewindConfirm
	if !waitScreen(ctx, pane, claudeRewindWait, func(scr string) bool { var ok bool; cf, ok = parseRewindConfirm(scr); return ok }) {
		if ctx.Err() != nil {
			return cleanup(ctx.Err())
		}
		return cleanup(rwErr(http.StatusConflict, "not_ready", "rewind confirmation screen did not appear"))
	}
	if !verifyConfirmQuote(cf, plan, displayTexts, pickerPosVerified) {
		firstQuote := ""
		if len(cf.quoted) > 0 {
			firstQuote = cf.quoted[0]
		}
		logRewindMismatch("confirm_mismatch", "confirm_quote", firstQuote, plan)
		return cleanup(rwErr(http.StatusConflict, "confirm_mismatch", "quoted message on confirmation screen does not match target"))
	}
	initialConfirmQuoted := append([]string(nil), cf.quoted...)
	wantOpt := rewindConfirmOpt
	if plan.RestoreCode {
		wantOpt = rewindConfirmCodeOpt
	}
	targetOptIdx, curOptIdx := -1, -1
	for i, o := range cf.options {
		if strings.EqualFold(o.label, wantOpt) {
			targetOptIdx = i
		}
		if o.selected {
			curOptIdx = i
		}
	}
	if targetOptIdx < 0 {
		if plan.RestoreCode {
			return cleanup(rwErr(http.StatusConflict, "no_code_changes", "no restorable code changes after this message"))
		}
		return cleanup(rwErr(http.StatusConflict, "option_not_found", "conversation-only restore option not found"))
	}
	if curOptIdx < 0 {
		return cleanup(rwErr(http.StatusConflict, "option_not_found", "selected restore option not found"))
	}
	for delta := targetOptIdx - curOptIdx; delta != 0; {
		key := "down"
		if delta < 0 {
			key, delta = "up", delta+1
		} else {
			delta--
		}
		if err := pane.press(ctx, key); err != nil {
			return cleanup(err)
		}
	}
	if targetOptIdx != curOptIdx && !waitScreen(ctx, pane, claudeRewindWait, func(scr string) bool {
		c, ok := parseRewindConfirm(scr)
		sel, selOK := c.selectedOption()
		return ok && selOK && strings.EqualFold(sel.label, wantOpt)
	}) {
		if ctx.Err() != nil {
			return cleanup(ctx.Err())
		}
		logRewindMismatch("confirm_mismatch", "confirm_select_opt", cf.quoted[0], plan)
		return cleanup(rwErr(http.StatusConflict, "confirm_mismatch", "could not select expected restore option"))
	}

	// Phase 2: COMMIT — mandatory full-screen Go verification followed by
	// host-side line-by-line panel-body match + immediate Enter. Retries up to
	// 3 times when the screen ticks (e.g. relative time "59s ago" -> "1m ago").
	var commit claudeRewindCommit
	var enterErr error
	for attempt := 0; attempt < maxScreenVerifyAttempts; attempt++ {
		preCommitScr, err := pane.screen(ctx)
		if err != nil {
			return cleanup(err)
		}
		preCf, ok := parseRewindConfirm(preCommitScr)
		selOpt, selOK := preCf.selectedOption()
		if !ok || !selOK || !strings.EqualFold(selOpt.label, wantOpt) ||
			!verifyConfirmQuote(preCf, plan, displayTexts, pickerPosVerified) ||
			!slices.Equal(preCf.quoted, initialConfirmQuoted) {
			firstQuote := ""
			if len(preCf.quoted) > 0 {
				firstQuote = preCf.quoted[0]
			}
			logRewindMismatch("confirm_mismatch", "confirm_precommit", firstQuote, plan)
			return cleanup(rwErr(http.StatusConflict, "confirm_mismatch", "confirmation screen did not match expected option and target"))
		}
		if plan.RestoreCode && (preCf.codeBlocks != 1 || !matchRewindCodeLine(preCf.codeLine, plan.ExpectedFiles)) {
			return cleanup(rwErr(http.StatusConflict, "code_mismatch", "files to restore do not match the expected list"))
		}
		verifiedConfirmBody, okBody := extractRewindPanelBody(preCommitScr)
		if !okBody {
			logRewindMismatch("confirm_mismatch", "confirm_precommit", preCf.quoted[0], plan)
			return cleanup(rwErr(http.StatusConflict, "confirm_mismatch", "confirmation screen did not match expected option and target"))
		}
		commit, enterErr = pane.commitEnter(ctx, verifiedConfirmBody, plan.RestoreCode, plan.ExpectedFiles)
		if enterErr == nil {
			break
		}
		re := asRewindErr(enterErr)
		if re.code == "screen_changed" && !commit.started {
			if attempt+1 < maxScreenVerifyAttempts {
				continue
			}
			logRewindMismatch("confirm_mismatch", "commit_enter", preCf.quoted[0], plan)
			return cleanup(rwErr(http.StatusConflict, "confirm_mismatch", "confirmation screen did not match expected option and target"))
		}
		if re.code == "confirm_mismatch" {
			logRewindMismatch(re.code, "commit_enter", preCf.quoted[0], plan)
		}
		if !commit.started || isIdentityErr(enterErr) || re.code == "confirm_mismatch" || re.code == "code_mismatch" {
			return cleanup(enterErr)
		}
		break
	}
	committed = true
	refillCands := plan.refillMatchCandidates()
	vctx, vcancel := context.WithTimeout(context.WithoutCancel(ctx), claudeRewindPostWait+2*time.Second)
	defer vcancel()
	var postScr, postBox string
	confirmed := waitScreen(vctx, pane, claudeRewindPostWait, func(scr string) bool {
		if strings.Contains(scr, "esc to interrupt") {
			return false
		}
		if _, ok := parseRewindPicker(scr); ok {
			return false
		}
		if _, ok := parseRewindConfirm(scr); ok {
			return false
		}
		above, box, hasBox := screenAboveAndBox(scr)
		if !hasBox {
			return false
		}
		if len(markers) > 0 {
			aboveNorm := oneSpaced(above)
			for _, m := range markers {
				if strings.Contains(aboveNorm, m) {
					return false
				}
			}
			postScr, postBox = scr, box
			return true
		}
		if matchInputRefillLandedAny(box, refillCands) {
			postScr, postBox = scr, box
			return true
		}
		return false
	})
	if !confirmed {
		return claudeRewindResult{}, rwErr(http.StatusBadGateway, "rewind_uncertain", "could not confirm whether rewind succeeded; check the terminal")
	}

	res := claudeRewindResult{OK: true, Text: plan.TargetText, RestoredCode: plan.RestoreCode, remoteAt: commit.remoteAt}
	if idleInput(postScr, checkGreyed(vctx)) == nil {
		return res, nil
	}
	boxBody, okBox := extractRewindInputBox(postScr)
	if !okBox || !matchInputRefillAny(postBox, refillCands) || pane.clearInput(vctx, boxBody) != nil ||
		!waitScreen(vctx, pane, claudeRewindClearWait, func(scr string) bool { return idleInput(scr, checkGreyed(vctx)) == nil }) {
		res.Warning = "input_not_cleared"
	}
	return res, nil
}

func waitScreen(ctx context.Context, pane claudeRewindPane, within time.Duration, ok func(string) bool) bool {
	until := time.Now().Add(within)
	for {
		if scr, err := pane.screen(ctx); err == nil && ok(scr) {
			return true
		}
		if time.Now().After(until) || ctx.Err() != nil {
			return false
		}
		sleepCtx(ctx, claudeRewindStep)
	}
}
