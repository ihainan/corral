package convo

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrMenuChanged is returned by PressMenuEnter when the live terminal screen
// no longer highlights the exact option (name + scope) the user chose, or when
// the live screen could not be read before pressing Enter.
var ErrMenuChanged = errors.New("approval menu changed")

// MenuEnterRepaintPause is the brief settle delay after sending arrow keys
// before re-reading the live screen to verify cursor position prior to Enter.
// Overridable in tests.
var MenuEnterRepaintPause = 150 * time.Millisecond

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
)

// MenuOption represents a single selectable option parsed from a terminal
// approval or choice menu (Devin, Claude Code, Codex, Antigravity).
type MenuOption struct {
	Target   string // canonical target verified before Enter (label + scope when present)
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

// ParseChoiceMenu parses an approval or choice menu at the bottom of screen
// across Devin, Claude Code, Codex, and Antigravity CLI.
func ParseChoiceMenu(screen string) (*ParsedMenu, bool) {
	plain := cleanMenuScreen(screen)
	if dv := ParseDevinScreen(plain); dv.State == DevinStateApproval && dv.Approval != nil &&
		dv.Approval.Selected >= 0 && dv.Approval.Selected < len(dv.Approval.Options) {
		opts := make([]MenuOption, len(dv.Approval.Options))
		for i, o := range dv.Approval.Options {
			opts[i] = MenuOption{
				Target:   DevinApprovalOptionTarget(o),
				Selected: i == dv.Approval.Selected,
			}
		}
		return &ParsedMenu{Kind: "devin", Options: opts, Selected: dv.Approval.Selected}, true
	}

	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if m, ok := parseNumberedChoiceMenu(lines); ok {
		return m, true
	}
	if m, ok := parseCursorChoiceMenu(lines); ok {
		return m, true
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
	for j := i - 1; j >= 0 && i-j <= 4; j-- {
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
	for j := i - 1; j >= 0 && i-j <= 4; j-- {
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

func parseNumberedChoiceMenu(lines []string) (*ParsedMenu, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	// Skip up to 6 trailing footer/border/hint lines below the last numbered choice.
	footerLimit := 0
	for end > 0 && footerLimit < 6 && !menuNumberedRowRe.MatchString(lines[end-1]) && !menuGoesOn(lines, end-1) {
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
			if len(rows) > 0 && menuGoesBetween(lines, i, rows[0].num) {
				more = append([]string{strings.TrimSpace(lines[i])}, more...)
				continue
			}
			if len(rows) > 0 && len(more) == 0 && menuBetweenRuleRe.MatchString(lines[i]) {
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
		parts := append([]string{m[3]}, more...)
		text := normMenuText(strings.Join(parts, " "))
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
	for e > 0 && strings.TrimSpace(lines[e-1]) == "" {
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
		opts[i] = MenuOption{Target: r.text, Selected: r.selected}
	}
	if selIdx < 0 {
		return nil, false
	}
	return &ParsedMenu{Kind: "cursor", Options: opts, Selected: selIdx}, true
}

// MenuSelectedTarget extracts the currently highlighted option's canonical
// target (name + scope when present) from any supported approval/choice menu.
func MenuSelectedTarget(screen string) (string, bool) {
	m, ok := ParseChoiceMenu(screen)
	if !ok || m.Selected < 0 || m.Selected >= len(m.Options) {
		return "", false
	}
	return m.Options[m.Selected].Target, true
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
//
// Before calling sendEnter, it optionally pauses for terminal repaint after
// arrow navigation, re-reads the live screen via readScreen, and verifies via
// MenuSelectedTarget + MenuTargetMatches that the highlighted item's exact
// name + scope matches wantTarget. On any mismatch or unread screen it returns
// ErrMenuChanged without calling sendEnter.
func PressMenuEnter(
	ctx context.Context,
	wantTarget string,
	moved bool,
	readScreen func(context.Context) (string, error),
	sendEnter func(context.Context) error,
) error {
	if wantTarget == "" {
		return ErrMenuChanged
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
		return ErrMenuChanged
	}
	sel, ok := MenuSelectedTarget(live)
	if !ok || !MenuTargetMatches(sel, wantTarget) {
		return ErrMenuChanged
	}
	return sendEnter(ctx)
}
