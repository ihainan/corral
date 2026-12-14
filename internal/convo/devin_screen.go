package convo

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DevinScreenState classifies what a Devin CLI terminal screen currently shows.
type DevinScreenState string

const (
	DevinStateUnknown  DevinScreenState = ""
	DevinStateIdle     DevinScreenState = "idle"     // input box present and empty, not working
	DevinStateDraft    DevinScreenState = "draft"    // input box present with unsent user text
	DevinStateWorking  DevinScreenState = "working"  // actively thinking/running ("Guide Devin while it works" / "(esc twice|again to interrupt)")
	DevinStateApproval DevinScreenState = "approval" // tool execution / edit approval menu
	DevinStatePicker   DevinScreenState = "picker"   // interactive picker (e.g. /model)
)

// DevinApprovalOption is one selectable row in Devin's approval menu.
type DevinApprovalOption struct {
	Label      string `json:"label"`
	Scope      string `json:"scope,omitempty"`
	ScopeLevel string `json:"scope_level,omitempty"`
	ScopeRule  string `json:"scope_rule,omitempty"`
	Selected   bool   `json:"selected"`
}

// DevinApproval describes a pending tool-approval prompt parsed from Devin's screen.
type DevinApproval struct {
	Kind             string                `json:"kind"` // "exec", "edit", or "tool"
	Title            string                `json:"title"`
	Body             string                `json:"body"`
	Lines            []string              `json:"lines,omitempty"`
	Options          []DevinApprovalOption `json:"options"`
	Selected         int                   `json:"selected"`
	CanEdit          bool                  `json:"can_edit,omitempty"`
	HasScopeSelector bool                  `json:"has_scope_selector,omitempty"`
}

// DevinModelRow is one selectable model row parsed from Devin's /model picker screen.
type DevinModelRow struct {
	Name            string `json:"name"`
	Selected        bool   `json:"selected"`
	Effort          string `json:"effort,omitempty"`
	EffortTotal     int    `json:"effort_total,omitempty"`
	EffortFilled    int    `json:"effort_filled,omitempty"`
	HasEffortArrows bool   `json:"has_effort_arrows,omitempty"`
	FastMode        string `json:"fast_mode,omitempty"`
}

// DevinModelPicker describes an open Devin /model picker parsed from screen capture.
type DevinModelPicker struct {
	Open          bool            `json:"open"`
	Query         string          `json:"query,omitempty"`
	Rows          []DevinModelRow `json:"rows,omitempty"`
	Selected      int             `json:"selected"` // index in Rows, or -1 if none / ambiguous
	MoreAbove     bool            `json:"more_above,omitempty"`
	MoreBelow     bool            `json:"more_below,omitempty"`
	HasSessionKey bool            `json:"has_session_key,omitempty"`
}

// DevinScreen is the structured state parsed from a Devin CLI screen capture
// (plain text or ANSI SGR coloured).
type DevinScreen struct {
	State       DevinScreenState  `json:"state"`
	Interrupted bool              `json:"interrupted,omitempty"`
	EscOnce     bool              `json:"esc_once,omitempty"`
	Draft       string            `json:"draft,omitempty"`
	DraftLines  []string          `json:"draft_lines,omitempty"`
	Approval    *DevinApproval    `json:"approval,omitempty"`
	Picker      *DevinModelPicker `json:"picker,omitempty"`
}

var (
	dvSGRRe          = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	dvPureRuleRe     = regexp.MustCompile(`^─{12,}[ \t]*$`)
	dvTopRuleTitleRe = regexp.MustCompile(`^─{4,}.*─[ \t]*$`)
	dvPlaceholderRe  = regexp.MustCompile(`^(?:Ask Devin to build features, fix bugs, or work on your code|Guide Devin while it works)$`)
	dvGuideRe        = regexp.MustCompile(`^Guide Devin while it works$`)
	dvWorkingRe      = regexp.MustCompile(`(?i)\(esc (?:twice|again) to interrupt\)`)
	dvEscOnceRe      = regexp.MustCompile(`(?i)\(esc again to interrupt\)`)
	dvCanceledRe     = regexp.MustCompile(`✱\s*Canceled\.`)
	dvTreeLineRe     = regexp.MustCompile(`^[ \t]*[│└](?: (.*)|$)`)
	dvToolHeadRe     = regexp.MustCompile(`^[ \t]*●[ \t]+(.+?)[ \t]*$`)
	dvSelectedOptRe  = regexp.MustCompile(`^[ \t]?❭[ \t]+(\S.*?)[ \t]*$`)
	dvPlainOptRe     = regexp.MustCompile(`^  (\S.*?)[ \t]*$`)
	dvOptContRe      = regexp.MustCompile(`^ {4,}(\S.*?)[ \t]*$`)
	dvScopeSplitRe   = regexp.MustCompile(`  +`)
	dvScopeArrowRe   = regexp.MustCompile(`[ \t]+←`)
	dvScopeBarRe     = regexp.MustCompile(`^←[ \t]*[◼◻■□]+[ \t]*→[ \t]*(\S+)(?:[ \t]+(.*))?$`)
)

const dvPromptGlyph = '❭' // U+276D

func devinRuneWidth(r rune) int {
	if r < 0x80 {
		return 1
	}
	if (r >= 0x1100 && r <= 0x115F) || (r >= 0x2329 && r <= 0x232A) ||
		(r >= 0x2E80 && r <= 0xA4CF && r != 0x303F) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6B) ||
		(r >= 0xFF01 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		r >= 0x10000 {
		return 2
	}
	return 1
}

func devinDisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		w += devinRuneWidth(r)
	}
	return w
}

func isDevinBottomRule(line string) bool {
	return dvPureRuleRe.MatchString(line)
}

func isDevinTopRule(line string, wantWidth int) bool {
	t := strings.TrimRight(line, " \t")
	if isDevinBottomRule(t) {
		return len(t)/3 == wantWidth
	}
	if !dvTopRuleTitleRe.MatchString(t) || strings.Count(t, "─") < 8 {
		return false
	}
	return devinDisplayWidth(t) == wantWidth
}

func isDevinStatusLine(line string) bool {
	t := strings.TrimRight(line, " \t")
	if t == "" {
		return false
	}
	c := t[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func isDevinSlashCompletionLine(line string) bool {
	t := strings.TrimRight(line, " \t")
	return strings.HasPrefix(t, "○ /") ||
		strings.HasPrefix(t, "  /") ||
		strings.HasPrefix(t, "❭ /") ||
		strings.HasPrefix(t, "  ↓ ") ||
		strings.HasPrefix(t, "↓ ")
}

// DevinBoxBounds finds the top and bottom horizontal rule indices enclosing
// Devin's input box near the bottom of plainLines. The bottom border must be
// the full-width rule directly above the status bar (model line, e.g.
// "SWE-2 High", optionally followed by a slash-command completion list), and
// the top border must have the exact same display width with the first inner
// line starting with Devin's prompt glyph '❭' (U+276D). Never falls back to
// horizontal rules inside a multi-line draft.
func DevinBoxBounds(plainLines []string) (top, bot int, ok bool) {
	last := -1
	for i := len(plainLines) - 1; i >= 0; i-- {
		if strings.TrimSpace(plainLines[i]) != "" {
			last = i
			break
		}
	}
	if last < 3 {
		return 0, 0, false
	}
	statusIdx := last
	if isDevinSlashCompletionLine(plainLines[statusIdx]) {
		steps := 0
		for statusIdx >= 0 && steps < 16 {
			if strings.TrimSpace(plainLines[statusIdx]) == "" {
				statusIdx--
				continue
			}
			if !isDevinSlashCompletionLine(plainLines[statusIdx]) {
				break
			}
			statusIdx--
			steps++
		}
	}
	if statusIdx < 3 || !isDevinStatusLine(plainLines[statusIdx]) {
		return 0, 0, false
	}
	b := statusIdx - 1
	if !isDevinBottomRule(plainLines[b]) {
		return 0, 0, false
	}
	botW := len(strings.TrimRight(plainLines[b], " \t")) / 3
	for i := b - 2; i >= 0 && b-i <= 40; i-- {
		if !isDevinTopRule(plainLines[i], botW) {
			continue
		}
		if strings.HasPrefix(plainLines[i+1], string(dvPromptGlyph)) {
			return i, b, true
		}
	}
	return 0, 0, false
}

// DevinBox returns the lines of Devin's input box (top rule through bottom
// rule, trailing spaces trimmed), matching the host-side dvBoxPipe.
func DevinBox(raw []byte) ([]string, bool) {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(string(raw))
	s = dvSGRRe.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	top, bot, ok := DevinBoxBounds(lines)
	if !ok {
		return nil, false
	}
	return lines[top : bot+1], true
}

// DevinBoxDigest returns the SHA-256 hex digest of Devin's input box lines.
func DevinBoxDigest(raw []byte) (string, bool) {
	box, ok := DevinBox(raw)
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.Join(box, "\n") + "\n"))
	return hex.EncodeToString(sum[:]), true
}

// ParseDevinScreen parses a Devin CLI terminal screen (plain text or ANSI)
// into its state, interrupted/working indicators, draft text, or approval menu.
func ParseDevinScreen(screen string) DevinScreen {
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	hasANSI := strings.Contains(cleanANSI, "\x1b[")
	plain := dvSGRRe.ReplaceAllString(cleanANSI, "")
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	useANSI := hasANSI && len(rawLines) == len(plainLines)

	if top, bot, ok := DevinBoxBounds(plainLines); ok {
		return parseDevinBoxed(plainLines, rawLines, top, bot, useANSI)
	}
	if pk := parseDevinModelPickerLines(plainLines, rawLines, useANSI); pk.Open {
		return DevinScreen{State: DevinStatePicker, Picker: &pk}
	}
	if app := parseDevinApproval(plainLines); app != nil {
		return DevinScreen{State: DevinStateApproval, Approval: app}
	}
	return DevinScreen{State: DevinStateUnknown}
}

func parseDevinBoxed(plainLines, rawLines []string, top, bot int, useANSI bool) DevinScreen {
	var out DevinScreen
	// Inspect up to 8 non-blank lines directly above the input box for working
	// or interrupted indicators, stopping at any previous user prompt line so
	// an older turn's interrupt marker never taints a newer completed turn.
	working := false
	seen := 0
	for i := top - 1; i >= 0 && seen < 8; i-- {
		t := strings.TrimSpace(plainLines[i])
		if t == "" {
			continue
		}
		seen++
		if seen <= 4 && dvWorkingRe.MatchString(t) {
			working = true
			if dvEscOnceRe.MatchString(t) {
				out.EscOnce = true
			}
			break
		}
		if isDevinInterruptedLine(t) {
			out.Interrupted = true
		}
		if strings.HasPrefix(t, "❯ ") || strings.HasPrefix(t, "❭ ") {
			break
		}
	}

	var parts []string
	allGrey := useANSI
	for i := top + 1; i < bot; i++ {
		t := strings.TrimSpace(plainLines[i])
		if i == top+1 {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimLeft(plainLines[i], " \t"), string(dvPromptGlyph)))
		}
		if t != "" {
			parts = append(parts, t)
			if useANSI && !devinLineAllGrey(rawLines[i], i == top+1) {
				allGrey = false
			}
		}
	}
	joined := strings.Join(parts, " ")
	norm := strings.Join(strings.Fields(joined), " ")
	matchesPlaceholder := dvPlaceholderRe.MatchString(norm)
	if len(parts) > 0 && useANSI && allGrey && !matchesPlaceholder {
		// All-grey text that does not match any sampled placeholder: classify as
		// unknown (refuse sending) rather than assuming idle or draft.
		out.State = DevinStateUnknown
		return out
	}
	isGuidePlaceholder := dvGuideRe.MatchString(norm) && (!useANSI || allGrey)
	if isGuidePlaceholder {
		working = true
	}
	isPlaceholder := len(parts) == 0 || (useANSI && allGrey && matchesPlaceholder) || (!useANSI && matchesPlaceholder)

	if working {
		out.State = DevinStateWorking
		if !isPlaceholder {
			out.Draft = joined
			out.DraftLines = parts
		}
		return out
	}
	if !isPlaceholder {
		out.State = DevinStateDraft
		out.Draft = joined
		out.DraftLines = parts
		return out
	}
	out.State = DevinStateIdle
	return out
}

var (
	dvPickerSquaresRe  = regexp.MustCompile(`◼+`)
	dvPickerFastModeRe = regexp.MustCompile(`(?i)\bFast Mode\s+(On|Off)\b`)
	dvPickerSections   = map[string]bool{
		"recently used": true,
		"recommended":   true,
		"pinned":        true,
		"favorites":     true,
		"all models":    true,
		"other models":  true,
		"more models":   true,
		"custom":        true,
		"providers":     true,
	}
)

// ParseDevinModelPicker parses Devin CLI's interactive /model picker from a
// plain text or ANSI-coloured screen capture (wide or narrow terminal width,
// unfiltered or with an active search query).
func ParseDevinModelPicker(screen string) DevinModelPicker {
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(screen)
	hasANSI := strings.Contains(cleanANSI, "\x1b[")
	plain := dvSGRRe.ReplaceAllString(cleanANSI, "")
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	useANSI := hasANSI && len(rawLines) == len(plainLines)
	return parseDevinModelPickerLines(plainLines, rawLines, useANSI)
}

func isDevinPickerFooter(line string) (ok, hasSessionKey bool) {
	l := strings.ToLower(strings.TrimSpace(line))
	hasEsc := strings.Contains(l, "esc cancel") || strings.Contains(l, "esc clear search")
	if !strings.Contains(l, "↑↓ select") || !strings.Contains(l, "↵ confirm") || !hasEsc {
		return false, false
	}
	// Approval footers carry "e edit" or "scope"; never confuse them with the /model picker.
	if strings.Contains(l, "e edit") || strings.Contains(l, "1-4 scope") || strings.Contains(l, "scope") {
		return false, false
	}
	hasSessionKey = strings.Contains(l, "alt+↵ this session only") || strings.Contains(l, "this session only")
	return true, hasSessionKey
}

// NormalizeDevinEffort normalizes a Devin picker effort label ("Low", "Medium",
// "High", "XHigh", "Max", "None", "Minimal", "No Thinking") to a canonical
// lowercase effort token.
func NormalizeDevinEffort(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "no thinking", "none":
		return "none"
	case "minimal":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra high", "extra-high":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}

func parseDevinModelPickerLines(plainLines, rawLines []string, useANSI bool) DevinModelPicker {
	// 1. Locate picker footer in the last 4 non-blank lines.
	footerIdx := -1
	hasSessionKey := false
	seen := 0
	for i := len(plainLines) - 1; i >= 0 && seen < 4; i-- {
		if strings.TrimSpace(plainLines[i]) == "" {
			continue
		}
		seen++
		if ok, sessKey := isDevinPickerFooter(plainLines[i]); ok {
			footerIdx = i
			hasSessionKey = sessKey
			break
		}
	}
	if footerIdx < 3 {
		return DevinModelPicker{Selected: -1}
	}

	// 2. Locate the search bar bounded by two equal-width full horizontal rules:
	//    ──────────
	//    / Type to search   (or "/ <query>")
	//    ──────────
	botRule := -1
	query := ""
	for i := footerIdx - 1; i >= 2 && footerIdx-i <= 36; i-- {
		if dvToolHeadRe.MatchString(plainLines[i]) || dvTreeLineRe.MatchString(plainLines[i]) {
			break
		}
		if !isDevinBottomRule(plainLines[i]) {
			continue
		}
		botW := len(strings.TrimRight(plainLines[i], " \t")) / 3
		if !isDevinBottomRule(plainLines[i-2]) {
			continue
		}
		topW := len(strings.TrimRight(plainLines[i-2], " \t")) / 3
		if topW != botW {
			continue
		}
		searchLine := strings.TrimSpace(plainLines[i-1])
		if !strings.HasPrefix(searchLine, "/") {
			continue
		}
		botRule = i
		rest := strings.TrimSpace(strings.TrimPrefix(searchLine, "/"))
		if strings.EqualFold(rest, "Type to search") {
			query = ""
		} else {
			query = rest
		}
		break
	}
	if botRule < 0 {
		return DevinModelPicker{Selected: -1}
	}

	// 3. Parse selectable model rows below botRule until blank line / legend / footer.
	pk := DevinModelPicker{
		Open:          true,
		Query:         query,
		Selected:      -1,
		HasSessionKey: hasSessionKey,
	}
	selectedCount := 0
	for i := botRule + 1; i < footerIdx; i++ {
		raw := strings.TrimRight(plainLines[i], " \t")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			break
		}
		if strings.HasPrefix(trimmed, "↓") && strings.Contains(strings.ToLower(trimmed), "more below") {
			pk.MoreBelow = true
			continue
		}
		if strings.HasPrefix(trimmed, "↑") && strings.Contains(strings.ToLower(trimmed), "more above") {
			pk.MoreAbove = true
			continue
		}
		lowTrim := strings.ToLower(trimmed)
		if strings.HasPrefix(trimmed, "✱") || strings.Contains(lowTrim, "no quota consumed") ||
			strings.HasPrefix(lowTrim, "no matching") || strings.HasPrefix(lowTrim, "no models") {
			break
		}

		var body string
		var selected bool
		if m := dvSelectedOptRe.FindStringSubmatch(raw); m != nil {
			body = m[1]
			selected = true
		} else if m := dvPlainOptRe.FindStringSubmatch(raw); m != nil {
			body = m[1]
		} else {
			// Indented detail lines (e.g. narrow-mode "    Fast Mode Off") sit below the row list.
			break
		}

		if !selected {
			lowBody := strings.ToLower(strings.TrimSpace(body))
			if dvPickerSections[lowBody] {
				continue
			}
			// In ANSI captures, section headers are rendered entirely grey without effort squares.
			if useANSI && !strings.ContainsRune(body, '◼') && devinLineAllGrey(rawLines[i], false) {
				continue
			}
		}

		row := parseDevinModelRow(body, selected)
		if row.Name == "" {
			continue
		}
		if useANSI && row.EffortTotal > 0 {
			row.EffortFilled = countDevinFilledSquares(rawLines[i])
		}
		if selected {
			selectedCount++
			pk.Selected = len(pk.Rows)
		}
		pk.Rows = append(pk.Rows, row)
	}
	if selectedCount != 1 {
		pk.Selected = -1
	}
	return pk
}

func parseDevinModelRow(body string, selected bool) DevinModelRow {
	row := DevinModelRow{Selected: selected}
	if fm := dvPickerFastModeRe.FindStringSubmatch(body); fm != nil {
		row.FastMode = strings.ToLower(fm[1])
	}
	if loc := dvPickerSquaresRe.FindStringIndex(body); loc != nil {
		before := strings.TrimSpace(body[:loc[0]])
		if b, hadArrow := strings.CutSuffix(before, "←"); hadArrow {
			row.HasEffortArrows = true
			before = strings.TrimSpace(b)
		}
		if b, hadBadge := strings.CutSuffix(before, "✱"); hadBadge {
			before = strings.TrimSpace(b)
		}
		row.Name = strings.TrimSpace(before)
		row.EffortTotal = len([]rune(body[loc[0]:loc[1]]))

		after := strings.TrimSpace(body[loc[1]:])
		if a, hadArrow := strings.CutPrefix(after, "→"); hadArrow {
			row.HasEffortArrows = true
			after = strings.TrimSpace(a)
		}
		// Match two-word "No Thinking" before single-word effort labels.
		if strings.HasPrefix(strings.ToLower(after), "no thinking") {
			row.Effort = "none"
		} else if fields := strings.Fields(after); len(fields) > 0 {
			row.Effort = NormalizeDevinEffort(fields[0])
		}
		return row
	}

	// Row without effort squares (e.g. "Adaptive", "Kimi K2.6").
	name := body
	if loc := dvScopeSplitRe.FindStringIndex(name); loc != nil {
		name = strings.TrimSpace(name[:loc[0]])
	}
	if b, hadBadge := strings.CutSuffix(strings.TrimSpace(name), "✱"); hadBadge {
		name = strings.TrimSpace(b)
	}
	row.Name = strings.TrimSpace(name)
	return row
}

// countDevinFilledSquares counts bright/accent-coloured '◼' squares in an ANSI
// picker row (unfilled squares use dim grey 38;2;68;68;68 / SGR 2 / 90).
func countDevinFilledSquares(rawLine string) int {
	dim := false
	filled := 0
	line := rawLine
	for len(line) > 0 {
		if loc := dvSGRRe.FindStringIndex(line); loc != nil && loc[0] == 0 {
			params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line[:loc[1]], "\x1b["), "m"), ";")
			for i := 0; i < len(params); i++ {
				switch params[i] {
				case "", "0", "22", "39":
					dim = false
				case "2", "90":
					dim = true
				case "38":
					if i+2 < len(params) && params[i+1] == "5" {
						n, err := strconv.Atoi(params[i+2])
						dim = err == nil && (n == 8 || (n >= 236 && n <= 244))
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						r, e1 := strconv.Atoi(params[i+2])
						g, e2 := strconv.Atoi(params[i+3])
						b, e3 := strconv.Atoi(params[i+4])
						dim = e1 == nil && e2 == nil && e3 == nil && r == g && g == b && r <= 100
						i += 4
					}
				case "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
					dim = false
				}
			}
			line = line[loc[1]:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		line = line[size:]
		if r == '◼' && !dim {
			filled++
		}
	}
	return filled
}

var (
	dvApprovalSegRe   = regexp.MustCompile(`^(?:↑/?↓ select|←/?→ (?:1-4 )?scope|e edit|(?:↵|enter) confirm|esc cancel)$`)
	dvFooterSplitRe   = regexp.MustCompile(`\s*[·•]\s*`)
	dvNonFooterLeadRe = regexp.MustCompile(`^[✓✗●│└✱❭❯›$]`)
)

func isDevinApprovalFooter(line string) bool {
	l := strings.ToLower(strings.TrimSpace(line))
	if l == "" {
		return false
	}
	if strings.HasPrefix(l, "·") || strings.HasPrefix(l, "•") || strings.HasSuffix(l, "·") || strings.HasSuffix(l, "•") {
		return false
	}
	parts := dvFooterSplitRe.Split(l, -1)
	if len(parts) < 3 {
		return false
	}
	hasSelect, hasConfirm, hasCancel := false, false, false
	for _, p := range parts {
		seg := strings.Join(strings.Fields(p), " ")
		if !dvApprovalSegRe.MatchString(seg) {
			return false
		}
		switch {
		case strings.HasSuffix(seg, "select"):
			hasSelect = true
		case strings.HasSuffix(seg, "confirm"):
			hasConfirm = true
		case seg == "esc cancel":
			hasCancel = true
		}
	}
	return hasSelect && hasConfirm && hasCancel
}

func isDevinApprovalChrome(s string) bool {
	return strings.HasPrefix(s, "●") || strings.HasPrefix(s, "│") || strings.HasPrefix(s, "└") ||
		strings.HasPrefix(s, "✓") || strings.HasPrefix(s, "✗") || strings.HasPrefix(s, "─") ||
		strings.HasPrefix(s, "✱") || strings.HasPrefix(s, "↓")
}

// findDevinApprovalFooter locates Devin's approval footer at the very bottom
// of the screen (skipping only blank lines and decorative horizontal/box rules
// beneath it so a stale approval in scrollback above chat output never matches),
// supporting both single-line and narrow-pane 2-line wrapped footers.
func findDevinApprovalFooter(lines []string) (footerStart int, footerText string, ok bool) {
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 4; i-- {
		cur := strings.TrimSpace(lines[i])
		if cur == "" {
			continue
		}
		seen++
		if isDevinApprovalFooter(cur) {
			return i, cur, true
		}
		if i > 0 && !dvNonFooterLeadRe.MatchString(cur) {
			prev := strings.TrimSpace(lines[i-1])
			if prev != "" && !isDevinApprovalFooter(prev) {
				joined := prev + " " + cur
				if isDevinApprovalFooter(joined) {
					return i - 1, joined, true
				}
			}
		}
		if !IsRuleLine(lines[i]) && !IsBoxLine(lines[i]) {
			break
		}
	}
	return -1, "", false
}

func parseDevinApproval(lines []string) *DevinApproval {
	footerIdx, footerText, ok := findDevinApprovalFooter(lines)
	if !ok || footerIdx < 0 {
		return nil
	}
	lowFooter := strings.ToLower(footerText)
	canEdit := strings.Contains(lowFooter, "e edit")
	hasScopeSelector := strings.Contains(lowFooter, "1-4 scope") || strings.Contains(lowFooter, "←→") && strings.Contains(lowFooter, "scope")

	// Skip blank lines directly above the footer.
	optEnd := footerIdx - 1
	for optEnd >= 0 && strings.TrimSpace(lines[optEnd]) == "" {
		optEnd--
	}
	if optEnd < 0 {
		return nil
	}

	// Scan contiguous option lines upward (2..8 options, exactly one marked with ❭),
	// attaching indented continuation lines (e.g. narrow-pane wrapped Exec(...) rules).
	var opts []DevinApprovalOption
	var cont []string
	optStart := optEnd
	selectedCount := 0
	for i := optEnd; i >= 0 && len(opts) < 8; i-- {
		raw := strings.TrimRight(lines[i], " \t")
		if raw == "" {
			break
		}
		var text string
		var selected bool
		if m := dvSelectedOptRe.FindStringSubmatch(raw); m != nil {
			text = m[1]
			selected = true
			selectedCount++
		} else if m := dvPlainOptRe.FindStringSubmatch(raw); m != nil {
			// Guard against tool-block lines or bulleted chrome.
			if isDevinApprovalChrome(m[1]) {
				break
			}
			text = m[1]
		} else if m := dvOptContRe.FindStringSubmatch(raw); m != nil && !isDevinApprovalChrome(m[1]) && len(cont) < 2 {
			cont = append([]string{m[1]}, cont...)
			continue
		} else {
			break
		}
		if len(cont) > 0 {
			text = text + "  " + strings.Join(cont, " ")
			cont = nil
		}
		label, scope, scopeLevel, scopeRule := splitDevinOptionScope(text)
		if scopeLevel != "" {
			hasScopeSelector = true
		}
		opts = append(opts, DevinApprovalOption{
			Label:      label,
			Scope:      scope,
			ScopeLevel: scopeLevel,
			ScopeRule:  scopeRule,
			Selected:   selected,
		})
		optStart = i
	}
	if len(opts) < 2 || selectedCount != 1 {
		return nil
	}
	// Reverse options into top-to-bottom order.
	for l, r := 0, len(opts)-1; l < r; l, r = l+1, r-1 {
		opts[l], opts[r] = opts[r], opts[l]
	}
	selectedIdx := -1
	hasAllowOrDeny := false
	for i, o := range opts {
		if o.Selected {
			selectedIdx = i
		}
		low := strings.ToLower(o.Label)
		if low == "allow" || low == "deny" || strings.HasPrefix(low, "allow ") {
			hasAllowOrDeny = true
		}
	}
	if selectedIdx < 0 || !hasAllowOrDeny {
		return nil
	}

	// Parse pending tool block directly above the options (skip blank lines).
	blockEnd := optStart - 1
	for blockEnd >= 0 && strings.TrimSpace(lines[blockEnd]) == "" {
		blockEnd--
	}
	var bodyLines []string
	title := ""
	i := blockEnd
	for i >= 0 && len(bodyLines) < 60 {
		raw := strings.TrimRight(lines[i], " \t")
		if m := dvTreeLineRe.FindStringSubmatch(raw); m != nil {
			bodyLines = append(bodyLines, m[1])
			i--
			continue
		}
		break
	}
	for l, r := 0, len(bodyLines)-1; l < r; l, r = l+1, r-1 {
		bodyLines[l], bodyLines[r] = bodyLines[r], bodyLines[l]
	}
	if i >= 0 {
		if m := dvToolHeadRe.FindStringSubmatch(lines[i]); m != nil {
			title = strings.TrimSpace(m[1])
		}
	}

	kind := "tool"
	lowTitle := strings.ToLower(title)
	switch {
	case strings.HasPrefix(lowTitle, "running command") || (len(bodyLines) > 0 && strings.HasPrefix(strings.TrimSpace(bodyLines[0]), "$ ")):
		kind = "exec"
	case strings.HasPrefix(lowTitle, "editing ") || strings.HasPrefix(lowTitle, "writing ") || strings.HasPrefix(lowTitle, "creating "):
		kind = "edit"
	}

	return &DevinApproval{
		Kind:             kind,
		Title:            title,
		Body:             strings.Join(bodyLines, "\n"),
		Lines:            bodyLines,
		Options:          opts,
		Selected:         selectedIdx,
		CanEdit:          canEdit,
		HasScopeSelector: hasScopeSelector,
	}
}

func splitDevinOptionScope(text string) (label, scope, scopeLevel, scopeRule string) {
	splitAt := -1
	scopeStart := -1
	if loc := dvScopeSplitRe.FindStringIndex(text); loc != nil {
		splitAt, scopeStart = loc[0], loc[1]
	}
	if aloc := dvScopeArrowRe.FindStringIndex(text); aloc != nil && (splitAt < 0 || aloc[0] < splitAt) {
		splitAt = aloc[0]
		scopeStart = strings.Index(text[aloc[0]:], "←") + aloc[0]
	}
	if splitAt < 0 {
		return text, "", "", ""
	}
	label = strings.TrimSpace(text[:splitAt])
	scope = strings.TrimSpace(text[scopeStart:])
	if m := dvScopeBarRe.FindStringSubmatch(scope); m != nil {
		scopeLevel = strings.TrimSpace(m[1])
		scopeRule = strings.TrimSpace(m[2])
	} else {
		scopeRule = scope
	}
	return label, scope, scopeLevel, scopeRule
}

// DevinApprovalOptionTarget returns the canonical selection target string
// verified right before pressing Enter: bare label when no scope is shown,
// or "<label>\t<normalized scope>" when a scope is present so a scope change
// (e.g. Once -> Always) between navigation and Enter is always caught.
func DevinApprovalOptionTarget(o DevinApprovalOption) string {
	scope := strings.Join(strings.Fields(o.Scope), " ")
	if scope == "" {
		return o.Label
	}
	return o.Label + "\t" + scope
}

// DevinApprovalSelectedLabel returns the currently highlighted option's label
// (stripped of any trailing scope) when screen shows a Devin approval menu.
func DevinApprovalSelectedLabel(screen string) (string, bool) {
	s := ParseDevinScreen(screen)
	if s.State != DevinStateApproval || s.Approval == nil {
		return "", false
	}
	if s.Approval.Selected < 0 || s.Approval.Selected >= len(s.Approval.Options) {
		return "", false
	}
	return s.Approval.Options[s.Approval.Selected].Label, true
}

// DevinApprovalSelectedTarget returns the canonical target (label plus
// normalized scope when present) of the currently highlighted approval option.
func DevinApprovalSelectedTarget(screen string) (string, bool) {
	s := ParseDevinScreen(screen)
	if s.State != DevinStateApproval || s.Approval == nil {
		return "", false
	}
	if s.Approval.Selected < 0 || s.Approval.Selected >= len(s.Approval.Options) {
		return "", false
	}
	return DevinApprovalOptionTarget(s.Approval.Options[s.Approval.Selected]), true
}

func isDevinInterruptedLine(t string) bool {
	if dvCanceledRe.MatchString(t) {
		return true
	}
	low := strings.ToLower(t)
	if strings.Contains(low, "canceled due to user interrupt") ||
		strings.Contains(low, "cancelled due to user interrupt") ||
		strings.Contains(low, "interrupted by user") ||
		low == "interrupted" {
		return true
	}
	return strings.HasPrefix(low, "✗ ") &&
		(strings.Contains(low, "canceled") || strings.Contains(low, "cancelled") || strings.Contains(low, "interrupted"))
}

// DevinScreenCanceled reports whether a Devin terminal screen is currently back
// at its idle input box with a recent user-interrupt / canceled-approval marker
// immediately above the input box (never true while working or showing an
// approval menu). Directly reuses ParseDevinScreen as the single source of truth.
func DevinScreenCanceled(screen string) bool {
	s := ParseDevinScreen(cleanMenuScreen(screen))
	return (s.State == DevinStateIdle || s.State == DevinStateDraft) && s.Interrupted
}

// DevinApprovalKeys returns the herdr-format key sequence ("up"/"down" followed
// by "enter") to select option targetIndex (0-based) in a.
func DevinApprovalKeys(a *DevinApproval, targetIndex int) ([]string, bool) {
	if a == nil || targetIndex < 0 || targetIndex >= len(a.Options) || a.Selected < 0 || a.Selected >= len(a.Options) {
		return nil, false
	}
	delta := targetIndex - a.Selected
	key := "down"
	steps := delta
	if delta < 0 {
		key = "up"
		steps = -delta
	}
	out := make([]string, 0, steps+1)
	for i := 0; i < steps; i++ {
		out = append(out, key)
	}
	out = append(out, "enter")
	return out, true
}

// DevinApprovalDigest returns a canonical SHA-256 hex digest identifying the
// approval menu's tool title, command/diff body, option labels, and cursor
// position. Any change to the menu, cursor, or command produces a different digest.
func DevinApprovalDigest(a *DevinApproval) string {
	if a == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(a.Kind)
	b.WriteByte('\x00')
	b.WriteString(a.Title)
	b.WriteByte('\x00')
	b.WriteString(a.Body)
	b.WriteByte('\x00')
	b.WriteString(strconv.Itoa(a.Selected))
	for _, o := range a.Options {
		b.WriteByte('\x00')
		b.WriteString(o.Label)
		if o.Scope != "" {
			b.WriteByte('\x01')
			b.WriteString(o.Scope)
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// DevinApprovalSummary returns a compact single-line description of an approval
// prompt suitable for push notifications.
func DevinApprovalSummary(a *DevinApproval) string {
	if a == nil {
		return ""
	}
	title := strings.TrimSpace(a.Title)
	body := strings.TrimSpace(a.Body)
	if body != "" {
		first := strings.TrimSpace(strings.SplitN(body, "\n", 2)[0])
		if title != "" && first != "" {
			return title + ": " + first
		}
		if first != "" {
			return first
		}
	}
	return title
}

// devinLineAllGrey reports whether every visible non-whitespace character in
// line (after the leading '❭' when firstLine is true) is styled dim or grey
// (SGR 2, 90, 256-colour 8/240-248, or neutral mid-grey truecolour like
// Devin's 38;2;124;124;124 placeholder colour).
func devinLineAllGrey(line string, firstLine bool) bool {
	grey := false
	pastPrompt := !firstLine
	for len(line) > 0 {
		if loc := dvSGRRe.FindStringIndex(line); loc != nil && loc[0] == 0 {
			params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line[:loc[1]], "\x1b["), "m"), ";")
			for i := 0; i < len(params); i++ {
				switch params[i] {
				case "", "0":
					grey = false
				case "2", "90":
					grey = true
				case "22", "39":
					grey = false
				case "38":
					if i+2 < len(params) && params[i+1] == "5" {
						n, err := strconv.Atoi(params[i+2])
						grey = err == nil && (n == 8 || (n >= 240 && n <= 248))
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						r, e1 := strconv.Atoi(params[i+2])
						g, e2 := strconv.Atoi(params[i+3])
						b, e3 := strconv.Atoi(params[i+4])
						grey = e1 == nil && e2 == nil && e3 == nil && r == g && g == b && r >= 60 && r <= 180
						i += 4
					}
				case "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
					grey = false
				}
			}
			line = line[loc[1]:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		line = line[size:]
		if !pastPrompt {
			if unicode.IsSpace(r) {
				continue
			}
			if r == dvPromptGlyph {
				pastPrompt = true
				continue
			}
			return false
		}
		if unicode.IsSpace(r) {
			continue
		}
		if !grey {
			return false
		}
	}
	return pastPrompt
}
