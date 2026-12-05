package convo

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrMenuChanged is returned by PressMenuEnterFor when the live terminal screen
// highlights a different option (name or scope) after navigation than the user
// chose.
var ErrMenuChanged = errors.New("approval menu changed")

// ErrMenuUnreadable is returned whenever a menu Enter verification cannot
// clearly read the cursor option, cannot resolve the target option, finds a
// mismatch between the frontend-clicked option name and the backend target, or
// receives an empty target. No keys are sent.
var ErrMenuUnreadable = errors.New("could not read the options clearly in the terminal; please answer in the terminal")

// MenuEnterRepaintPause is the brief settle delay after sending arrow keys
// before re-reading the live screen to verify cursor position prior to Enter.
// Overridable in tests.
var MenuEnterRepaintPause = 150 * time.Millisecond

const (
	// Shared narrow-screen continuation lookback and footer limits, kept in
	// exact parity with web/src/terminal/menu.ts.
	maxMenuContLines = 12
	menuFooterLimit  = 6
)

var (
	menuSGRRe         = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	menuBroadScopeRe  = regexp.MustCompile(`(?i)\b(?:always|session|workspace|project|directory|permanent|forever)\b`)
	menuNumberedRowRe = regexp.MustCompile(`^[\s│|]*([❯›>▶→●◉])?\s*([1-9])[.)]\s+(\S.*?)\s*[│|]?\s*$`)
	menuMoreLineRe    = regexp.MustCompile(`^[\s│|]{3,}(\S.*?)\s*[│|]?\s*$`)
	menuKeyHintRe     = regexp.MustCompile(`(?i)^[\s│|]*(?:(?:press\s+)?(?:esc|enter|tab|ctrl|shift|space)\b|[↑↓←→]+)(?:\s+(?:to\b|select|confirm|continue|cancel|skip|back|navigate|add|submit|interrupt)|[\s·•|])`)
	menuHintOrBlankRe = regexp.MustCompile(`(?i)^[\s│|╭╮╰╯─━┌┐└┘]*$|\b(esc|cancel|confirm|continue|navigate|select|skip|back|submit|amend)\b|^\s*(?:auto|plan|accept-edits)\s*·`)
	menuBetweenRuleRe = regexp.MustCompile(`^[\s│|]*[─━]{4,}[\s─━]*$`)
	menuCursorFootRe  = regexp.MustCompile(`(?i)^[\s│|]*(?:enter\s+to\s+confirm\b|↑/?↓\s+navigate\s*·\s*enter\s+confirm\b)`)
	menuCursorRowRe   = regexp.MustCompile(`^([\s│|]*)([❯>]\s+)?(\S.*?)\s*[│|]?\s*$`)
	menuChoiceHeadRe  = regexp.MustCompile(`^[\s│|]*(?:[❯›>▶→●◉])?\s*[1-9][.)]\s+`)
	menuDescribesRe   = regexp.MustCompile(`(?i)to navigate`)
	menuOwnAnswerRe   = regexp.MustCompile(`^(?:Type something\.?|Chat about this)$`)
	menuNumPrefixRe   = regexp.MustCompile(`^[1-9][.)]\s+`)
	menuCodexHintRe   = regexp.MustCompile(`(?i)(?:press\s+)?(?:tab|enter|esc|space|←/→|↑/↓)\s+(?:to\s+)?(?:add\s+notes|submit(?:\s+(?:all|answer))?|navigate(?:\s+questions)?|interrupt|confirm|continue|cancel|skip|go\s+back|back|select)\b`)
	menuCodexCleanRe  = regexp.MustCompile(`(?i)[|·\s]+|\bor\b`)
	menuASCIIWordRe   = regexp.MustCompile(`(?i)^\s+([a-z]+)\b`)
)

// MenuOption represents a single selectable option parsed from a terminal
// approval or choice menu (Devin, Claude Code, Codex, Antigravity).
type MenuOption struct {
	Target   string // canonical target verified before Enter (label + scope when present)
	Label    string // normalized option text without number prefix or Devin scope
	Selected bool
}

// ParsedMenu holds the parsed options and cursor index of an on-screen menu.
type ParsedMenu struct {
	Kind     string // "devin" | "numbered" | "cursor"
	Options  []MenuOption
	Selected int
}

// cleanMenuScreen strips NUL, CR, and ANSI SGR escape sequences.
func cleanMenuScreen(screen string) string {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	return menuSGRRe.ReplaceAllString(s, "")
}

func normMenuText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func menuJoinWrapped(a, b string) string {
	if len(a) >= 2 && a[len(a)-1] == '-' {
		c := a[len(a)-2]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return a + b
		}
	}
	return a + " " + b
}

// stripCodexHints mirrors menu.ts's codexHint stripping without negative
// lookahead (for Go's RE2 engine).
func stripCodexHints(tail string) string {
	var out strings.Builder
	pos := 0
	for pos < len(tail) {
		loc := menuCodexHintRe.FindStringIndex(tail[pos:])
		if loc == nil {
			out.WriteString(tail[pos:])
			break
		}
		out.WriteString(tail[pos : pos+loc[0]])
		matched := tail[pos+loc[0] : pos+loc[1]]
		nextPos := pos + loc[1]
		if strings.HasSuffix(strings.ToLower(matched), "select") {
			for words := 0; words < 3 && nextPos < len(tail); words++ {
				wm := menuASCIIWordRe.FindStringSubmatchIndex(tail[nextPos:])
				if wm == nil {
					break
				}
				word := strings.ToLower(tail[nextPos+wm[2] : nextPos+wm[3]])
				if word == "or" || word == "esc" {
					break
				}
				nextPos += wm[1]
			}
		}
		out.WriteByte(' ')
		pos = nextPos
	}
	return menuCodexCleanRe.ReplaceAllString(out.String(), "")
}

// codexMenuLines mirrors web/src/terminal/menu.ts's codexLinesWithFooter.
func codexMenuLines(lines []string) ([]string, bool) {
	last := -1
	for i := len(lines) - 1; i >= 0 && len(lines)-i <= maxMenuContLines; i-- {
		if menuNumberedRowRe.MatchString(lines[i]) {
			last = i
			break
		}
	}
	if last < 0 {
		return lines, true
	}
	end := last + 1
	for end < len(lines) && menuGoesOn(lines, end) {
		end++
	}
	var tailParts []string
	for _, l := range lines[end:] {
		if t := strings.TrimSpace(l); t != "" {
			tailParts = append(tailParts, t)
		}
	}
	tail := strings.Join(tailParts, " ")
	if stripCodexHints(tail) != "" {
		return nil, false
	}
	return lines[:end], true
}

// ParseChoiceMenu parses an approval or choice menu at the bottom of screen
// across Devin, Claude Code, Codex, and Antigravity CLI.
func ParseChoiceMenu(screen string) (*ParsedMenu, bool) {
	return ParseChoiceMenuFor("", screen)
}

// ParseChoiceMenuFor parses an approval or choice menu using agent-specific
// wrapping and footer rules matching web/src/terminal/menu.ts.
func ParseChoiceMenuFor(agent, screen string) (*ParsedMenu, bool) {
	plain := cleanMenuScreen(screen)
	ag := strings.ToLower(strings.TrimSpace(agent))
	parseDevin := func() (*ParsedMenu, bool) {
		dv := ParseDevinScreen(plain)
		if dv.State != DevinStateApproval || dv.Approval == nil ||
			dv.Approval.Selected < 0 || dv.Approval.Selected >= len(dv.Approval.Options) {
			return nil, false
		}
		opts := make([]MenuOption, len(dv.Approval.Options))
		for i, o := range dv.Approval.Options {
			opts[i] = MenuOption{
				Target:   DevinApprovalOptionTarget(o),
				Label:    normMenuText(o.Label),
				Selected: i == dv.Approval.Selected,
			}
		}
		return &ParsedMenu{Kind: "devin", Options: opts, Selected: dv.Approval.Selected}, true
	}
	if ag == "devin" {
		return parseDevin()
	}

	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if ag == "codex" {
		cxLines, ok := codexMenuLines(lines)
		if !ok {
			return nil, false
		}
		return parseNumberedChoiceMenuAt(cxLines, true)
	}
	if m, ok := parseNumberedChoiceMenuAt(lines, false); ok {
		return m, true
	}
	if m, ok := parseCursorChoiceMenu(lines); ok {
		return m, true
	}
	if ag == "" {
		if cxLines, ok := codexMenuLines(lines); ok {
			if m, ok := parseNumberedChoiceMenuAt(cxLines, true); ok {
				return m, true
			}
		}
		return parseDevin()
	}
	return nil, false
}

func menuLead(l string) int {
	n := 0
	for _, r := range l {
		if r == ' ' || r == '\t' || r == '│' || r == '|' {
			n++
		} else {
			break
		}
	}
	return n
}

func menuGoesOn(lines []string, i int) bool {
	if !menuMoreLineRe.MatchString(lines[i]) || menuKeyHintRe.MatchString(lines[i]) {
		return false
	}
	for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
		head := menuChoiceHeadRe.FindString(lines[j])
		if head != "" && menuNumberedRowRe.MatchString(lines[j]) {
			return menuLead(lines[i]) == len([]rune(head))
		}
		if !menuMoreLineRe.MatchString(lines[j]) {
			return false
		}
	}
	return false
}

func menuGoesBetween(lines []string, i int, nextKey int) bool {
	if nextKey <= 1 {
		return false
	}
	trimmed := strings.TrimSpace(lines[i])
	if trimmed == "" || menuKeyHintRe.MatchString(lines[i]) || menuBetweenRuleRe.MatchString(lines[i]) ||
		strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	for j := i - 1; j >= 0 && i-j <= maxMenuContLines; j-- {
		if m := menuNumberedRowRe.FindStringSubmatch(lines[j]); m != nil {
			n, _ := strconv.Atoi(m[2])
			return n == nextKey-1
		}
		t := strings.TrimSpace(lines[j])
		if t == "" || menuKeyHintRe.MatchString(lines[j]) || menuBetweenRuleRe.MatchString(lines[j]) ||
			strings.HasSuffix(t, "?") || strings.HasSuffix(t, "？") {
			return false
		}
	}
	return false
}

func parseNumberedChoiceMenuAt(lines []string, codex bool) (*ParsedMenu, bool) {
	if !codex {
		start := len(lines) - 6
		if start < 0 {
			start = 0
		}
		hasDescribes := false
		for _, l := range lines[start:] {
			if menuDescribesRe.MatchString(l) {
				hasDescribes = true
				break
			}
		}
		if hasDescribes {
			if q, ok := parseNumberedChoiceMenu(lines, true, false); ok {
				for _, o := range q.Options {
					if menuOwnAnswerRe.MatchString(o.Label) {
						return q, true
					}
				}
			}
		}
	}
	return parseNumberedChoiceMenu(lines, false, codex)
}

func parseNumberedChoiceMenu(lines []string, told, codex bool) (*ParsedMenu, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	footerLimit := 0
	for end > 0 && footerLimit < menuFooterLimit && !menuNumberedRowRe.MatchString(lines[end-1]) && !menuGoesOn(lines, end-1) {
		if !menuHintOrBlankRe.MatchString(lines[end-1]) && !menuKeyHintRe.MatchString(lines[end-1]) {
			break
		}
		end--
		footerLimit++
	}
	if end <= 0 {
		return nil, false
	}
	type row struct {
		num      int
		text     string
		selected bool
	}
	var rows []row
	var more []string
	marked := 0
	for i := end - 1; i >= 0; i-- {
		m := menuNumberedRowRe.FindStringSubmatch(lines[i])
		if m == nil {
			if menuGoesOn(lines, i) {
				if mm := menuMoreLineRe.FindStringSubmatch(lines[i]); mm != nil {
					more = append([]string{mm[1]}, more...)
				}
				continue
			}
			if !told && len(rows) > 0 && menuGoesBetween(lines, i, rows[0].num) {
				more = append([]string{strings.TrimSpace(lines[i])}, more...)
				continue
			}
			if told && len(rows) > 0 && len(more) == 0 && menuBetweenRuleRe.MatchString(lines[i]) {
				j := i - 1
				for j >= 0 && i-j <= 3 && menuBetweenRuleRe.MatchString(lines[j]) {
					j--
				}
				if j >= 0 && i-j <= 3 && (menuNumberedRowRe.MatchString(lines[j]) || menuGoesOn(lines, j)) {
					i = j + 1
					continue
				}
			}
			break
		}
		n, _ := strconv.Atoi(m[2])
		var joined string
		if told {
			joined = m[3]
		} else if codex {
			joined = m[3]
			for _, part := range more {
				joined = menuJoinWrapped(joined, part)
			}
		} else {
			parts := append([]string{m[3]}, more...)
			joined = strings.Join(parts, " ")
		}
		text := normMenuText(joined)
		more = nil
		sel := m[1] != ""
		if sel {
			marked++
		}
		rows = append([]row{{num: n, text: text, selected: sel}}, rows...)
	}
	if len(rows) < 2 || marked != 1 {
		return nil, false
	}
	selIdx := -1
	opts := make([]MenuOption, len(rows))
	for i, r := range rows {
		if r.num != i+1 {
			return nil, false
		}
		if r.selected {
			selIdx = i
		}
		opts[i] = MenuOption{
			Target:   strconv.Itoa(r.num) + ". " + r.text,
			Label:    r.text,
			Selected: r.selected,
		}
	}
	if selIdx < 0 {
		return nil, false
	}
	return &ParsedMenu{Kind: "numbered", Options: opts, Selected: selIdx}, true
}

func parseCursorChoiceMenu(lines []string) (*ParsedMenu, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	footerIdx := -1
	for i := end - 1; i >= 0 && end-1-i < 4; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if menuCursorFootRe.MatchString(lines[i]) {
			footerIdx = i
			break
		}
		if !menuHintOrBlankRe.MatchString(lines[i]) {
			break
		}
	}
	if footerIdx <= 0 {
		return nil, false
	}
	e := footerIdx
	for e > 0 && strings.Trim(lines[e-1], " \t│|") == "" {
		e--
	}
	type row struct {
		text     string
		selected bool
	}
	var rows []row
	col := -1
	marked := 0
	for i := e - 1; i >= 0 && len(rows) <= 4; i-- {
		m := menuCursorRowRe.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		at := len([]rune(m[1])) + len([]rune(m[2]))
		if col < 0 {
			col = at
		}
		if at != col || (m[2] == "" && len([]rune(m[1])) < 2) {
			break
		}
		text := normMenuText(m[3])
		if menuNumberedRowRe.MatchString("  " + text) {
			return nil, false
		}
		sel := m[2] != ""
		if sel {
			marked++
		}
		rows = append([]row{{text: text, selected: sel}}, rows...)
	}
	if len(rows) < 2 || len(rows) > 4 || marked != 1 {
		return nil, false
	}
	selIdx := -1
	opts := make([]MenuOption, len(rows))
	for i, r := range rows {
		if r.selected {
			selIdx = i
		}
		opts[i] = MenuOption{Target: r.text, Label: r.text, Selected: r.selected}
	}
	if selIdx < 0 {
		return nil, false
	}
	return &ParsedMenu{Kind: "cursor", Options: opts, Selected: selIdx}, true
}

// MenuSelectedTarget extracts the currently highlighted option's canonical
// target (name + scope when present) from any supported approval/choice menu.
func MenuSelectedTarget(screen string) (string, bool) {
	return MenuSelectedTargetFor("", screen)
}

// MenuSelectedTargetFor extracts the currently highlighted option's canonical
// target using agent-specific menu parsing rules.
func MenuSelectedTargetFor(agent, screen string) (string, bool) {
	m, ok := ParseChoiceMenuFor(agent, screen)
	if !ok || m.Selected < 0 || m.Selected >= len(m.Options) {
		return "", false
	}
	return m.Options[m.Selected].Target, true
}

func menuKeysHaveEnter(keys []string) bool {
	for _, k := range keys {
		if k == "enter" || k == "Enter" {
			return true
		}
	}
	return false
}

// MenuChoiceMatchesTarget checks whether the frontend-clicked choice name
// matches the backend-resolved canonical menu target.
func MenuChoiceMatchesTarget(choice, target string) bool {
	choice = strings.TrimSpace(choice)
	target = strings.TrimSpace(target)
	if choice == "" || target == "" {
		return false
	}
	if strings.ContainsRune(choice, '\t') {
		return MenuTargetMatches(target, choice)
	}
	wantLabel := normMenuText(menuNumPrefixRe.ReplaceAllString(choice, ""))
	tLabel, _, _ := strings.Cut(target, "\t")
	gotLabel := normMenuText(menuNumPrefixRe.ReplaceAllString(tLabel, ""))
	if wantLabel == "" || gotLabel == "" {
		return false
	}
	return wantLabel == gotLabel
}

// ResolveMenuEnterTarget is the fail-closed pre-key resolver for menu Enter
// replies. For any key sequence containing Enter, it refuses (returning
// ErrMenuUnreadable) unless:
//  1. A recognized menu with a highlighted cursor option is parsed from screen.
//  2. The requested keys cleanly resolve to an in-bounds, non-empty target.
//  3. When wantChoice is provided by the frontend, its option name matches the
//     resolved target option name.
//
// For non-Enter keys (e.g. Esc), it returns ("", nil).
func ResolveMenuEnterTarget(agent, screen string, keys []string, wantChoice string) (string, error) {
	if len(keys) == 0 {
		return "", ErrMenuUnreadable
	}
	if !menuKeysHaveEnter(keys) {
		return "", nil
	}
	m, ok := ParseChoiceMenuFor(agent, screen)
	if !ok || m.Selected < 0 || m.Selected >= len(m.Options) {
		return "", ErrMenuUnreadable
	}
	last := keys[len(keys)-1]
	if last != "enter" && last != "Enter" {
		return "", ErrMenuUnreadable
	}
	idx := m.Selected
	for _, k := range keys[:len(keys)-1] {
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", ErrMenuUnreadable
		}
	}
	if idx < 0 || idx >= len(m.Options) {
		return "", ErrMenuUnreadable
	}
	target := strings.TrimSpace(m.Options[idx].Target)
	if target == "" {
		return "", ErrMenuUnreadable
	}
	if strings.TrimSpace(wantChoice) != "" && !MenuChoiceMatchesTarget(wantChoice, target) {
		return "", ErrMenuUnreadable
	}
	return target, nil
}

// MenuTargetForKeys resolves which menu option target will be confirmed by
// keys on screen. Returns (target, hasMenu, valid):
//   - hasMenu=false when screen does not show a recognized approval/choice menu.
//   - For Esc-only cancellation, returns ("", true, true).
//   - For arrow-navigation + Enter sequences (e.g. ["enter"], ["down","enter"]),
//     computes the target option and returns (target, true, true) when in bounds,
//     or ("", true, false) when invalid/out of bounds.
func MenuTargetForKeys(screen string, keys []string) (target string, hasMenu bool, valid bool) {
	m, ok := ParseChoiceMenu(screen)
	if !ok {
		return "", false, false
	}
	if len(keys) == 0 {
		return "", true, false
	}
	if len(keys) == 1 && (keys[0] == "esc" || keys[0] == "Escape") {
		return "", true, true
	}
	last := keys[len(keys)-1]
	if last != "enter" && last != "Enter" {
		return "", true, false
	}
	idx := m.Selected
	for _, k := range keys[:len(keys)-1] {
		switch k {
		case "down", "Down":
			idx++
		case "up", "Up":
			idx--
		default:
			return "", true, false
		}
	}
	if idx < 0 || idx >= len(m.Options) {
		return "", true, false
	}
	return m.Options[idx].Target, true, true
}

// MenuTargetMatches checks whether liveTarget (from MenuSelectedTarget on a
// freshly re-read screen) matches wantTarget (computed from the user's click).
//
// Exact equality always matches. When wantTarget carries a scope tab
// ("<label>\t<scope>"), exact equality is strictly required so any scope
// escalation (e.g. Once -> Always) is rejected. When wantTarget is a bare
// Devin label (3000.15.14 where cursor started on another row and the benign
// tool hint like "Write(~/proj)" wasn't painted yet), accepts that benign tool
// hint on the same label while still rejecting any scope selector ("←") or
// broad/permanent scope keyword.
func MenuTargetMatches(liveTarget, wantTarget string) bool {
	if wantTarget == "" || liveTarget == "" {
		return false
	}
	if liveTarget == wantTarget {
		return true
	}
	if strings.ContainsRune(wantTarget, '\t') {
		return false
	}
	liveLabel, liveScope, hasScope := strings.Cut(liveTarget, "\t")
	if !hasScope || liveLabel != wantTarget {
		return false
	}
	if strings.Contains(liveScope, "←") || menuBroadScopeRe.MatchString(liveScope) {
		return false
	}
	return true
}

// PressMenuEnter is the SINGLE unified verification gate for pressing Enter on
// any approval or choice menu across all transports (herdr direct reply, tmux,
// corrald, and SSH shell fallback) and all agents (Devin, Claude, Codex, agy).
func PressMenuEnter(
	ctx context.Context,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	return PressMenuEnterFor(ctx, "", wantTarget, moved, readScreen, sendEnter)
}

// PressMenuEnterFor is the agent-aware entry point of the unified menu Enter
// verification gate. Never allows an empty target: returns ErrMenuUnreadable
// when wantTarget is empty or the live screen cannot be parsed, and
// ErrMenuChanged when the highlighted item's name or scope disagrees with
// wantTarget.
func PressMenuEnterFor(
	ctx context.Context,
	agent string,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	if strings.TrimSpace(wantTarget) == "" {
		return ErrMenuUnreadable
	}
	if moved && MenuEnterRepaintPause > 0 {
		t := time.NewTimer(MenuEnterRepaintPause)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	live, err := readScreen(ctx)
	if err != nil {
		return err
	}
	if strings.TrimSpace(live) == "" {
		return ErrMenuUnreadable
	}
	sel, ok := MenuSelectedTargetFor(agent, live)
	if !ok {
		return ErrMenuUnreadable
	}
	if !MenuTargetMatches(sel, wantTarget) {
		return ErrMenuChanged
	}
	return sendEnter(ctx)
}
