package convo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PromptSemanticVersion identifies the semantic prompt parser and canonical
// hash schema version stored in refusal records and negotiated in sem: gates.
const PromptSemanticVersion = 1

// PromptKind classifies a parsed Claude Code interactive prompt.
type PromptKind string

const (
	PromptKindClaudeAsk        PromptKind = "claude_ask"
	PromptKindClaudeReview     PromptKind = "claude_review"
	PromptKindClaudePermission PromptKind = "claude_permission"
)

// PromptDiffKind distinguishes whether two parsed prompts are identical,
// differ only in interactive state (cursor, checkboxes, tab answered marks),
// or represent different prompt content/questions.
type PromptDiffKind string

const (
	PromptDiffSame           PromptDiffKind = "same"
	PromptDiffStateChanged   PromptDiffKind = "state_changed"
	PromptDiffContentChanged PromptDiffKind = "content_changed"
)

// PromptTab represents one question tab in a multi-question AskUserQuestion bar.
type PromptTab struct {
	Label    string `json:"label"`
	Answered bool   `json:"answered,omitempty"`
}

// PromptReviewEntry represents one header/answer pair on a compact Review page
// (Claude Code 2.1.340+ where full question text is omitted and each row is
// formatted as "<header>: <answer>").
type PromptReviewEntry struct {
	Header string
	Answer string
}

// PromptOption represents a single selectable option in a parsed prompt.
type PromptOption struct {
	Number      int    `json:"number,omitempty"` // 1..N; 0 for Submit row
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Checkbox    bool   `json:"checkbox,omitempty"`
	Checked     bool   `json:"checked,omitempty"`
	Selected    bool   `json:"selected,omitempty"`
	IsSubmit    bool   `json:"is_submit,omitempty"`
	Target      string `json:"target"` // canonical menu target matching ResolveMenuEnterTarget
	// Rows are the option's rows as drawn, label row first, with the number and
	// indent stripped (AskUserQuestion with descriptions under the labels, or
	// beside-preview wrapped labels).
	Rows []string `json:"-"`
	// RowIndents are the display-column indents of each row in Rows (row 0 is
	// the start column of the label text after "N. " / "N. [ ] "; subsequent
	// rows are leading whitespace widths).
	RowIndents []int `json:"-"`
	// Beside is true when the option was drawn in a side-by-side preview layout
	// (no descriptions under options; continuation rows belong to the label).
	Beside bool `json:"-"`
}

// PromptSemantic is the structured semantic representation of an active Claude
// Code prompt (AskUserQuestion, Review your answers, or tool permission menu).
//
// ContentHash captures the prompt's stable decision-relevant content (kind,
// tab labels, tool name, command/path subject, question/review summary, option
// order/labels/descriptions/scopes). StateHash captures interactive state
// (tab answered flags, cursor index, checked option set). FullHash combines
// both. Screen chrome outside the prompt's own bounds (status bars, timers,
// background task lines, tips, Heads up notices, unknown footer lines) is
// excluded completely.
type PromptSemantic struct {
	Version       int            `json:"version"`
	Kind          PromptKind     `json:"kind"`
	Tabs          []PromptTab    `json:"tabs,omitempty"`
	HasSubmitTab  bool           `json:"has_submit_tab,omitempty"`
	ToolName      string         `json:"tool_name,omitempty"`
	AgentType     string         `json:"agent_type,omitempty"`
	Subject       string         `json:"subject,omitempty"`
	Question      string         `json:"question,omitempty"`
	ReviewSummary []string       `json:"review_summary,omitempty"`
	HasCountdown  bool           `json:"has_countdown,omitempty"`
	Options       []PromptOption `json:"options"`

	SelectedIndex int   `json:"selected_index"`
	CheckedSet    []int `json:"checked_set,omitempty"`
	// OwnNumber is the 1-based on-screen number of the free-text "Type something"
	// row when identified from the screen alone (0 if absent or ambiguous).
	OwnNumber int `json:"own_number,omitempty"`
	// OwnDraft is the rejoined draft text already typed into OwnNumber (empty when
	// the row still displays its placeholder).
	OwnDraft string `json:"own_draft,omitempty"`

	ContentHash string `json:"content_hash"`
	StateHash   string `json:"state_hash"`
	FullHash    string `json:"full_hash"`

	// RegionText holds ONLY the prompt's own lines (never the full screen),
	// excluded from JSON marshaling of PromptStruct and returned separately as
	// refusal evidence.
	RegionText          string   `json:"-"`
	RegionStart         int      `json:"-"`
	RegionEnd           int      `json:"-"`
	SubjectBody         string   `json:"-"`
	SubjectHasRules     bool     `json:"-"`
	SubjectHasBothRules bool     `json:"-"` // both upper and lower dashed rules framing the body are visible
	RawSubjectLines     []string `json:"-"` // raw subject lines preserving consecutive spaces
	RawSubjectBody      string   `json:"-"` // raw command/body lines with only gutter + uniform UI margin stripped
	RawQuestion         string   `json:"-"` // raw question text preserving consecutive spaces
	// QuestionLines are the screen rows the question is drawn on, as Claude Code
	// wrapped it, so a comparison can tell a space lost at a row break from a
	// space that is really missing.
	QuestionLines []string `json:"-"`
	// QuestionScreenRows are those rows as drawn, gutter and margin kept, for
	// redrawing the question at the screen's width.
	QuestionScreenRows []string            `json:"-"`
	RawReviewSummary   []string            `json:"-"` // raw review summary lines (from soft-wrap-joined screen when available)
	ReviewEntries      []PromptReviewEntry `json:"-"` // parsed compact review entries ("Header: Answer") when present
	TopClipped         bool                `json:"-"` // true when prompt header was clipped above the visible pane ("↑ N more lines")
	// BoxLines are the lines of the box Claude Code draws the command in,
	// between its dashed rules (or above the only one when the top scrolled
	// off), exactly as drawn: gutter, indentation and blank lines kept, so
	// box-wrapped commands can be matched (prompt_wrap.go).
	BoxLines []string `json:"-"`
	// SubjectScreenLines are the subject lines as drawn (RawSubjectLines with
	// their margin kept), so a wrapped path's row width can be told.
	SubjectScreenLines []string `json:"-"`
	// SubjectRuleRows are the indexes in SubjectScreenLines of the subject's
	// dashed rules. A file prompt draws its path above the first rule (Write,
	// Edit: the file's contents follow below it) or, with nothing above, inside
	// the first box (Read).
	SubjectRuleRows []int `json:"-"`
	// HiddenAbove is N of a "↑ N more lines" hint below the options (the
	// prompt's lines above the screen), 0 when there is none.
	HiddenAbove int `json:"-"`
	// ScreenCols is the terminal width, taken from the prompt's rules; 0 when unknown.
	ScreenCols int `json:"-"`
	// Scrolled reports whether this prompt is a scrolled/partial slice of a
	// longer menu (options starting >1, numbering gap before "Chat about this",
	// or header/question scrolled off with scroll cues).
	Scrolled bool `json:"scrolled,omitempty"`
	// TabWrapped is true when a multi-question AskUserQuestion tab bar wrapped
	// across two or more screen lines.
	TabWrapped bool `json:"-"`
	// HasActiveTab and ActiveTab record which tab in a multi-question tab bar
	// was uniquely highlighted by ANSI SGR styling (0..len(Tabs)-1 for a
	// question tab, len(Tabs) for the Submit tab). HasActiveTab is false when
	// the screen carries no distinguishing ANSI tab styling.
	HasActiveTab bool `json:"-"`
	ActiveTab    int  `json:"-"`
	// HasFooterCue reports whether a valid bottom key-hint footer appeared
	// beneath the option list (used by strict CheckDialogReady("claude", ...)).
	HasFooterCue bool `json:"-"`
}

var (
	semInputCursorRe         = regexp.MustCompile(`^[ \t]*❯(?:[ \t].*)?$`)
	semReviewHdRe            = regexp.MustCompile(`^[ \t]*Review your answers[ \t]*$`)
	semMultiTabRe            = regexp.MustCompile(`^[ \t]*(?:←[ \t]+)?(?:[☐☒☑✔✓][ \t]+\S.*?[ \t]+)+[✔✓][ \t]+Submit(?:[ \t]+→)?[ \t]*$`)
	semArrowTabRe            = regexp.MustCompile(`^[ \t]*←[ \t]+[☐☒☑✔✓][ \t]+\S.*→[ \t]*$`)
	semLoneTabRe             = regexp.MustCompile(`^[ \t]*[☐☒☑][ \t]+\S.*$`)
	semNewMultiTabRe         = regexp.MustCompile(`^[ \t]*Ask[ \t]{2,}\S.*?[ \t]{2,}Submit[ \t]*$`)
	semNewMultiTabStartRe    = regexp.MustCompile(`^[ \t]*Ask[ \t]{2,}\S.*$`)
	semNewTabSubmitEndRe     = regexp.MustCompile(`^[ \t]*(?:\S.*?[ \t]{2,})?Submit[ \t]*$`)
	semLegacyMultiTabStartRe = regexp.MustCompile(`^[ \t]*(?:←[ \t]+)?[☐☒☑✔✓][ \t]+\S.*$`)
	semLegacyTabContRe       = regexp.MustCompile(`^[ \t]*[☐☒☑✔✓][ \t]+\S.*$`)
	semLegacyTabSubmitEndRe  = regexp.MustCompile(`^[ \t]*(?:[☐☒☑✔✓][ \t]+\S.*?[ \t]+)?[✔✓][ \t]+Submit(?:[ \t]+→)?[ \t]*$`)
	semNewLoneTabRe          = regexp.MustCompile(`^[ \t]*Ask[ \t]+·[ \t]+\S.*$`)
	semNewTabSplitRe         = regexp.MustCompile(`[ \t]{2,}`)
	semTabIconTokenRe        = regexp.MustCompile(`[☐☒☑✔✓][ \t]+`)
	semOptLineRe             = regexp.MustCompile(`^[\s│┃║|]*(?:[↑↓]\s*)?(❯)?(?:\s*[↑↓])?\s*([1-9][0-9]?)[.)]\s+(?:\[([ ✔✓xX])\]\s+)?(\S.*?)(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	semSubmitLineRe          = regexp.MustCompile(`^[\s│┃║|]*(❯)?\s*(Submit|Next)(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	semChatLineRe            = regexp.MustCompile(`(?i)^[\s│┃║|]*(❯)?\s*(?:([1-9][0-9]?)[.)]\s+)?Chat about this(?:(?:\s*[│┃║]){1,3}|\s*\|)?\s*$`)
	semOwnTypeRe             = regexp.MustCompile(`(?i)^Type something(?:\s+else)?\.?$`)
	semVimEditHintRe         = regexp.MustCompile(`(?i)ctrl\+g\s+to\s+edit\s+in\s+Vim`)
	semPermToolHeadRe        = regexp.MustCompile(`(?i)^(?:Bash command|Edit file|Update file|Write file|Create file|Overwrite file|Delete file|Read file|Edit notebook|WebFetch|Web fetch|WebSearch|Web search|Fetch|NotebookEdit|MultiEdit|MCP tool|Tool call|Command|File edit|Shell command|Run command)\b`)
	semSubagentSuffixRe      = regexp.MustCompile(`(?i)\s+·\s+from the (.+?) agent$`)
	semGutterRe              = regexp.MustCompile(`^\s*│ ?`)
	semPermNoteLineRe        = regexp.MustCompile(`(?i)^(?:⚠|This command requires approval\b|Claude Code will automatically (?:deny|block) this request\b|Claude Code can['’]t be sure it read this command\b)`)
	semUpScrollHintRe        = regexp.MustCompile(`(?i)^↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?$`)
	semAmendHintRe           = regexp.MustCompile(`(?i)\bTab to amend\b`)
	semParseWarnCueRe        = regexp.MustCompile(`(?i)Claude(?:[ \t]+|[ \t]*\n[ \t]*)Code(?:[ \t]+|[ \t]*\n[ \t]*)can['’]t(?:[ \t]+|[ \t]*\n[ \t]*)be(?:[ \t]+|[ \t]*\n[ \t]*)sure\b`)
	semPermOptYesRe          = regexp.MustCompile(`(?i)^(?:Yes\b|Allow\b|Approve\b|Proceed\b|Accept\b|Run\b|Continue\b)`)
	semPermOptNoRe           = regexp.MustCompile(`(?i)^(?:No\b|Deny\b|Reject\b|Cancel\b|Decline\b|Block\b|Don't\b|Do not\b)`)
	semTipLineRe             = regexp.MustCompile(`(?i)^[ \t]*(?:└[ \t]*)?Tip:[ \t]`)
	semBoxSideRe             = regexp.MustCompile(`^[ \t]*[│┃║](.*?)[│┃║][ \t]*$`)
	semBoxLeftSideRe         = regexp.MustCompile(`^[ \t]*[│┃║](.*)$`)
	semBoxRightSideRe        = regexp.MustCompile(`^(.*?)[│┃║][ \t]*$`)
	semBoxDoubleLeftRe       = regexp.MustCompile(`^[ \t]*[│┃║][ \t]*[│┃║](.*)$`)
	semScopeClauseRe         = regexp.MustCompile(`(?i)\b(?:always allow|don't ask again|do not ask again|switch to auto mode|for this session|for this project|from this project|in this directory|for this workspace|allow all edits|permanent)\b.*`)
	semHintLineRe            = regexp.MustCompile(`(?i)^[ \t]*(?:Enter to select|Esc to cancel|Tab(?:/Arrow keys)? to navigate|Space to toggle|Use arrow keys|↑/↓|←/→|Notes:\s*press\s+n\b)`)
)

// ParseClaudePromptSemanticWithJoined parses an active Claude Code prompt from
// rawScreen (preserving exact ContentHash/StateHash compatibility with visible
// screen digests) and, when joinedScreen (terminal soft-wrap-restored via
// UnwrapScreen) is provided, overlays the raw character-preserving subject,
// body, question, and review-summary fields from joinedScreen so soft-wrapped
// commands, paths, and questions are compared without losing real newlines or
// internal whitespace.
func ParseClaudePromptSemanticWithJoined(rawScreen, joinedScreen string) (*PromptSemantic, bool) {
	sem, ok := ParseClaudePromptSemantic(rawScreen)
	if !ok {
		return nil, false
	}
	if joinedScreen != "" && joinedScreen != rawScreen {
		if jSem, jok := ParseClaudePromptSemantic(joinedScreen); jok && jSem.Kind == sem.Kind {
			sem.RawSubjectLines = jSem.RawSubjectLines
			sem.SubjectScreenLines = jSem.SubjectScreenLines
			sem.SubjectRuleRows = jSem.SubjectRuleRows
			sem.RawSubjectBody = jSem.RawSubjectBody
			sem.RawQuestion = jSem.RawQuestion
			sem.QuestionLines = jSem.QuestionLines
			sem.QuestionScreenRows = jSem.QuestionScreenRows
			sem.RawReviewSummary = jSem.RawReviewSummary
			if len(jSem.BoxLines) > 0 {
				sem.BoxLines = jSem.BoxLines
			}
			if len(jSem.ReviewEntries) > 0 {
				sem.ReviewEntries = jSem.ReviewEntries
			}
			sem.SubjectHasRules = jSem.SubjectHasRules
		}
	}
	return sem, true
}

// ParseClaudePromptSemantic parses an active Claude Code prompt
// (AskUserQuestion, Review your answers, or tool permission approval menu)
// from a plain or ANSI terminal screen snapshot.
//
// Prompt bounds are anchored on the active numbered option menu and its top
// border/header rather than footer recognition, so arbitrary status bars,
// timers, background task lines, tips, Heads up cards, or unknown lines below
// the prompt never affect recognition or fingerprints.
func ParseClaudePromptSemantic(rawScreen string) (*PromptSemantic, bool) {
	rawNoCR := strings.NewReplacer("\x00", "", "\r", "").Replace(rawScreen)
	ansiLines := strings.Split(strings.TrimRight(rawNoCR, "\n"), "\n")
	plain := cleanMenuScreen(rawScreen)
	if strings.TrimSpace(plain) == "" {
		return nil, false
	}
	rawLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	// Strip trailing blank lines.
	for len(rawLines) > 0 && strings.TrimSpace(rawLines[len(rawLines)-1]) == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	if len(rawLines) < 2 {
		return nil, false
	}

	// If an active Claude Code main input box (solid rule + ❯ + solid rule)
	// is present, any prompt must appear strictly below it; never match stale
	// scrollback above an active working/idle input box.
	searchFloor := 0
	if boxTop, boxBot, hasBox := findClaudeInputBox(rawLines); hasBox {
		_ = boxTop
		searchFloor = boxBot + 1
		if searchFloor >= len(rawLines) {
			return nil, false
		}
	}

	// Strip side-by-side preview box if present (reuses menu_enter.go).
	workLines, previewOnly, beside := StripMenuBesidePreview(rawLines)

	// Locate the bottom-most valid numbered choice menu block with exactly one
	// active cursor (❯) strictly above/at searchFloor..len(workLines)-1.
	block, ok := findBottomPromptMenu(workLines, previewOnly, beside, searchFloor)
	if !ok {
		return nil, false
	}
	dialogFloor := max(searchFloor, ActiveDialogFloor(workLines, block.firstOptLine))
	if HasEarlierCursorMenuInRange(workLines, dialogFloor, block.firstOptLine) {
		return nil, false
	}

	// Find the header block immediately above block.firstOptLine up to the top
	// solid horizontal rule (not stopping at dashed ╌ command dividers).
	headerStart := findPromptHeaderStart(workLines, block.firstOptLine, searchFloor)
	headerLines := workLines[headerStart:block.firstOptLine]

	// Classify prompt kind and extract structured fields.
	sem, ok := classifyAndBuildPrompt(rawLines, ansiLines, workLines, searchFloor, headerStart, headerLines, block, beside)
	if !ok {
		return nil, false
	}
	sem.HasFooterCue = block.hasFooterCue
	computePromptHashes(sem)
	return sem, true
}

// ComparePromptSemantic compares two parsed PromptSemantic snapshots and
// reports whether they are identical, differ only in interactive state, or
// differ in prompt content.
func ComparePromptSemantic(a, b *PromptSemantic) PromptDiffKind {
	if a == nil || b == nil {
		return PromptDiffContentChanged
	}
	if a.FullHash == b.FullHash && a.ContentHash == b.ContentHash && a.StateHash == b.StateHash {
		return PromptDiffSame
	}
	if a.ContentHash == b.ContentHash {
		return PromptDiffStateChanged
	}
	return PromptDiffContentChanged
}

// SamePromptTabSet reports whether a and b share the same multi-question tab
// labels (used to verify Tab/Arrow tab switches within the same AskUserQuestion).
func SamePromptTabSet(a, b *PromptSemantic) bool {
	if a == nil || b == nil || len(a.Tabs) == 0 || len(a.Tabs) != len(b.Tabs) {
		return false
	}
	if a.HasSubmitTab != b.HasSubmitTab {
		return false
	}
	for i := range a.Tabs {
		if a.Tabs[i].Label != b.Tabs[i].Label {
			return false
		}
	}
	return true
}

// SelectedTarget returns the canonical menu target of the currently
// highlighted option in sem.
func (p *PromptSemantic) SelectedTarget() (string, bool) {
	if p == nil || p.SelectedIndex < 0 || p.SelectedIndex >= len(p.Options) {
		return "", false
	}
	t := strings.TrimSpace(p.Options[p.SelectedIndex].Target)
	return t, t != ""
}

// SummaryJSON returns a compact JSON representation of p (without RegionText)
// suitable for refusal evidence and RPC responses.
func (p *PromptSemantic) SummaryJSON() string {
	if p == nil {
		return ""
	}
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// findClaudeInputBox detects a fenced Claude Code input prompt box:
// solid rule, then a ❯ line (NOT a numbered choice row like "❯ 1. Yes"),
// followed within a few lines by another solid rule (pure or titled).
// Intentionally solid-only (excludes dashed ╌/┄/┈ dividers).
func findClaudeInputBox(lines []string) (top, bot int, ok bool) {
	n := len(lines)
	for i := n - 1; i >= 2; i-- {
		if !IsSolidRuleLine(lines[i]) {
			continue
		}
		// Look up to 8 lines above for the matching top solid rule containing
		// a bare input cursor line.
		lim := i - 8
		if lim < 0 {
			lim = 0
		}
		hasCursor := false
		for j := i - 1; j >= lim; j-- {
			if IsSolidPureRule(lines[j]) {
				if hasCursor && i-j >= 2 {
					return j, i, true
				}
				break
			}
			l := lines[j]
			if semOptLineRe.MatchString(l) || semSubmitLineRe.MatchString(l) {
				hasCursor = false
				break
			}
			if semInputCursorRe.MatchString(l) {
				hasCursor = true
			}
		}
	}
	return 0, 0, false
}

type rawPromptRow struct {
	lineIdx      int
	num          int
	label        string
	labelIndent  int
	extra        []string
	extraIndents []int
	checkbox     bool
	checked      bool
	rawBox       string
	selected     bool
	isSubmit     bool
	isChat       bool
	scrolled     bool
}

type promptMenuBlock struct {
	firstOptLine int
	lastLine     int
	rows         []rawPromptRow
	selectedIdx  int
	startNum     int
	hasCheckbox  bool
	hasOwnType   bool
	hasChat      bool
	hasChatRule  bool
	hasVimHint   bool
	hasSubmitRow bool
	hasScrollCue bool
	hasFooterCue bool
	hasChatGap   bool
}

func stripBoxBorders(l string) string {
	cur := l
	const maxLayers = 3
	layers := 0
	for layers < maxLayers {
		if m := semBoxSideRe.FindStringSubmatch(cur); m != nil {
			cur = m[1]
			layers++
			continue
		}
		break
	}
	if layers > 0 && layers < maxLayers {
		for layers < maxLayers {
			if m := semBoxLeftSideRe.FindStringSubmatch(cur); m != nil {
				cur = m[1]
				layers++
				continue
			}
			if m := semBoxRightSideRe.FindStringSubmatch(cur); m != nil {
				cur = m[1]
				layers++
				continue
			}
			break
		}
	} else if layers == 0 && semBoxDoubleLeftRe.MatchString(cur) {
		for layers < maxLayers {
			if m := semBoxLeftSideRe.FindStringSubmatch(cur); m != nil {
				cur = m[1]
				layers++
				continue
			}
			break
		}
	}
	return cur
}

var optScrollArrowStripRe = regexp.MustCompile(`[↑↓] ?`)

func logicalOptDigitCol(prefix string) int {
	return wrapWidth(wrapExpandTabs(optScrollArrowStripRe.ReplaceAllString(prefix, "")))
}

func anchorDigitColFromRange(minLogical, minPhys int) int {
	if minPhys < 0 {
		return -1
	}
	if minPhys-1 > minLogical {
		return minPhys - 1
	}
	return minLogical
}

func optLineDigitCol(l string) int {
	idx := semOptLineRe.FindStringSubmatchIndex(l)
	if idx == nil || idx[4] < 0 {
		return -1
	}
	prefix := l[:idx[4]]
	return anchorDigitColFromRange(logicalOptDigitCol(prefix), wrapWidth(wrapExpandTabs(prefix)))
}

// isIndentedContNumberedLine reports whether l matches semOptLineRe solely
// because an option's wrapped description/label continuation begins with a
// literal numbered token (e.g. "     1. Keep snapshot copies" indented at least
// 2 columns deeper than the menu's option digit column, with no cursor or
// scroll arrow).
func isIndentedContNumberedLine(l string, baseDigitCol int) bool {
	if baseDigitCol < 0 {
		return false
	}
	idx := semOptLineRe.FindStringSubmatchIndex(l)
	if idx == nil || idx[4] < 0 {
		return false
	}
	if idx[2] >= 0 || menuScrolledRowRe.MatchString(l) {
		return false
	}
	return wrapWidth(wrapExpandTabs(l[:idx[4]])) >= baseDigitCol+2
}

func isOptionContLine(lines []string, i int, optLine int, beside bool, baseDigitCol int) bool {
	if i <= optLine || i >= len(lines) {
		return false
	}
	l := stripBoxBorders(lines[i])
	trimmed := strings.TrimSpace(l)
	if trimmed == "" {
		return false
	}
	if IsRuleLine(l) || IsBoxLine(l) {
		return false
	}
	optDigitCol := optLineDigitCol(stripBoxBorders(lines[optLine]))
	if baseDigitCol >= 0 && (optDigitCol < 0 || baseDigitCol < optDigitCol) {
		optDigitCol = baseDigitCol
	}
	if (semOptLineRe.MatchString(l) && !isIndentedContNumberedLine(l, optDigitCol)) || semSubmitLineRe.MatchString(l) || semChatLineRe.MatchString(l) {
		return false
	}
	if IsAskKeyHintLine(trimmed) || isCompleteMenuFooter(trimmed) || menuBareCutRe.MatchString(l) || IsScrollHint(l) {
		return false
	}
	if strings.Contains(l, "❯") {
		return false
	}
	// Continuation / description lines are indented at least 3 columns (or match
	// the option label column).
	lead := menuLead(l)
	if lead < 3 {
		return false
	}
	// Verify it aligns reasonably with the preceding option's head or description indent.
	// When a selected scrolled row renders both cursor and scroll arrow (e.g.
	// "❯ ↓ 2. Label"), its head is 2 columns wider than the description indent.
	head := menuChoiceHeadRe.FindString(stripBoxBorders(lines[optLine]))
	if head != "" {
		headLen := len([]rune(head))
		minSlack := 1
		if strings.Contains(head, "↑") || strings.Contains(head, "↓") {
			minSlack = 3
		}
		if beside {
			return lead >= headLen-minSlack && lead <= headLen+2
		}
		return lead >= headLen-minSlack && lead <= headLen+4
	}
	return true
}

func isBottomDialogBoundary(lines []string, i int) bool {
	if i < 0 || i >= len(lines) {
		return false
	}
	l := lines[i]
	if IsBoxTopLine(l) {
		return true
	}
	if !IsUnindentedSolidPureRule(l) && !IsOverlineChrome(lines, i) {
		return false
	}
	fb := i + 1
	for fb < len(lines) && (IsBlankLine(lines[fb]) || IsScrollHint(lines[fb]) || IsBoxLine(lines[fb])) {
		fb++
	}
	if fb >= len(lines) {
		return false
	}
	return isRecognizedRuledDialogStart(lines, fb, len(lines), false)
}

// isInBottomAgentList reports whether lines[idx] belongs to Claude Code's
// bottom subagent switcher list (>= 2 consecutive agent rows containing
// "● main"/"◯ main", or a single row with explicit switcher cursor/hint
// context). A standalone single-line "● main" assistant reply returns false.
func isInBottomAgentList(lines []string, idx int) bool {
	if idx < 0 || idx >= len(lines) || !boundsAgentRow.MatchString(lines[idx]) {
		return false
	}
	hi := idx
	for hi+1 < len(lines) && boundsAgentRow.MatchString(lines[hi+1]) && !boundsAgentMain.MatchString(lines[hi+1]) {
		hi++
	}
	lo := bottomAgentListStart(lines, hi)
	return lo >= 0 && idx >= lo
}

func findBottomPromptMenu(lines []string, previewOnly []bool, beside bool, floor int) (promptMenuBlock, bool) {
	n := len(lines)
	for anchor := n - 1; anchor >= floor; anchor-- {
		if previewOnly != nil && previewOnly[anchor] {
			continue
		}
		raw := lines[anchor]
		l := stripBoxBorders(raw)
		isAnchor := semOptLineRe.MatchString(l) || semSubmitLineRe.MatchString(l) || semChatLineRe.MatchString(l)
		if isAnchor {
			if blk, ok := tryCollectMenuFrom(lines, previewOnly, beside, floor, anchor); ok {
				return blk, true
			}
			// Never skip past an active cursor-marked option/submit/chat row
			// when menu collection fails (e.g. double cursor "❯ 1. / 2. / ❯ 3.")
			// so a malformed multi-cursor menu can never truncate to options 1..2.
			if strings.Contains(l, "❯") {
				break
			}
		}
		if isInBottomAgentList(lines, anchor) {
			continue
		}
		// Never cross an assistant reply, tool output, spinner summary, user turn
		// line, or bottom dialog's top border into an earlier finished dialog.
		trimmedLeft := strings.TrimLeft(raw, " \t")
		if strings.HasPrefix(raw, "● ") || strings.HasPrefix(raw, "⏺ ") || strings.HasPrefix(raw, "✻ ") ||
			strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") ||
			strings.HasPrefix(trimmedLeft, "⎿ ") ||
			(!isAnchor && (strings.HasPrefix(raw, "❯ ") || strings.HasPrefix(raw, "› "))) {
			break
		}
		if isBottomDialogBoundary(lines, anchor) {
			break
		}
	}
	return promptMenuBlock{}, false
}

func lineLeadWidth(l string) int {
	trimmedLeft := strings.TrimLeft(l, " \t")
	return wrapWidth(wrapExpandTabs(l[:len(l)-len(trimmedLeft)]))
}

// findSemAnchorOptDigitCol determines the anchored option digit column for the
// contiguous numbered option block ending at anchor, preferring the
// cursor-marked non-scrolled row and falling back to the minimum non-scrolled
// numbered column in the block.
func findSemAnchorOptDigitCol(lines []string, previewOnly []bool, floor, anchor int) int {
	limit := anchor - 80
	if limit < floor {
		limit = floor
	}
	minPhys := -1
	minLogical := -1
	seenNumbered := false
	for i := anchor; i >= limit; i-- {
		if previewOnly != nil && previewOnly[i] {
			continue
		}
		raw := lines[i]
		l := stripBoxBorders(raw)
		t := strings.TrimSpace(l)
		if t == "" {
			if seenNumbered {
				break
			}
			continue
		}
		if strings.HasPrefix(raw, "● ") || strings.HasPrefix(raw, "⏺ ") || strings.HasPrefix(raw, "✻ ") ||
			strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") ||
			strings.HasPrefix(strings.TrimLeft(raw, " \t"), "⎿ ") ||
			IsUnindentedSolidPureRule(raw) || IsBoxTopLine(raw) || isAskTabBarLine(l) || semReviewHdRe.MatchString(l) {
			break
		}
		if semSubmitLineRe.MatchString(l) || semChatLineRe.MatchString(l) || IsRuleLine(l) {
			continue
		}
		idx := semOptLineRe.FindStringSubmatchIndex(l)
		if idx == nil || idx[4] < 0 {
			continue
		}
		seenNumbered = true
		prefix := l[:idx[4]]
		phys := wrapWidth(wrapExpandTabs(prefix))
		logical := logicalOptDigitCol(prefix)
		if minPhys < 0 || phys < minPhys {
			minPhys = phys
		}
		if minLogical < 0 || logical < minLogical {
			minLogical = logical
		}
	}
	return anchorDigitColFromRange(minLogical, minPhys)
}

func tryCollectMenuFrom(lines []string, previewOnly []bool, beside bool, floor, anchor int) (promptMenuBlock, bool) {
	optDigitCol := findSemAnchorOptDigitCol(lines, previewOnly, floor, anchor)
	if isIndentedContNumberedLine(stripBoxBorders(lines[anchor]), optDigitCol) {
		return promptMenuBlock{}, false
	}

	var rows []rawPromptRow
	var pendingExtra []string
	var pendingExtraIndents []int
	marked := 0
	seenSubmit := false
	seenChat := false
	seenChatRule := false
	firstOptLine := anchor

	// Collect any continuation/description lines immediately below anchor.
	lastLine := anchor
	if !semSubmitLineRe.MatchString(stripBoxBorders(lines[anchor])) && !semChatLineRe.MatchString(stripBoxBorders(lines[anchor])) {
		for k := anchor + 1; k < len(lines) && k-anchor <= maxMenuContLines; k++ {
			if previewOnly != nil && previewOnly[k] {
				break
			}
			if !isOptionContLine(lines, k, anchor, beside, optDigitCol) {
				break
			}
			cl := stripBoxBorders(lines[k])
			pendingExtra = append(pendingExtra, strings.TrimSpace(cl))
			pendingExtraIndents = append(pendingExtraIndents, lineLeadWidth(cl))
			lastLine = k
		}
	}

	limit := anchor - 80
	if limit < floor {
		limit = floor
	}

	for i := anchor; i >= limit; i-- {
		if previewOnly != nil && previewOnly[i] {
			continue
		}
		l := stripBoxBorders(lines[i])

		// Check numbered option row (which also matches numbered "N. Chat about this"),
		// skipping deeply indented wrapped description/label continuations whose
		// text happens to start with "1. ..." without a cursor or scroll arrow.
		if idx := semOptLineRe.FindStringSubmatchIndex(l); idx != nil && !isIndentedContNumberedLine(l, optDigitCol) {
			sub := func(g int) string {
				if idx[2*g] < 0 {
					return ""
				}
				return l[idx[2*g]:idx[2*g+1]]
			}
			num, _ := strconv.Atoi(sub(2))
			sel := sub(1) != ""
			cb := sub(3) != ""
			chk := sub(3) == "✔" || sub(3) == "✓" || sub(3) == "x" || sub(3) == "X"
			lbl := strings.TrimSpace(sub(4))
			lblIndent := wrapWidth(wrapExpandTabs(l[:idx[8]]))
			isChat := strings.EqualFold(lbl, "Chat about this")
			if optDigitCol < 0 && idx[4] >= 0 {
				optDigitCol = wrapWidth(wrapExpandTabs(l[:idx[4]]))
			}

			// Verify strictly descending numbering against previously collected numbered row,
			// allowing a gap ONLY directly above a trailing "Chat about this" row (when
			// middle options scrolled out of a narrow AskUserQuestion viewport).
			if prevNum := firstNumberedRowNum(rows); prevNum > 0 && num != prevNum-1 {
				if !(len(rows) == 1 && rows[0].isChat && num < prevNum) {
					return promptMenuBlock{}, false
				}
			}
			if sel {
				marked++
			}
			extra := pendingExtra
			extraIndents := pendingExtraIndents
			pendingExtra = nil
			pendingExtraIndents = nil
			rows = append([]rawPromptRow{{
				lineIdx:      i,
				num:          num,
				label:        lbl,
				labelIndent:  lblIndent,
				extra:        extra,
				extraIndents: extraIndents,
				checkbox:     cb,
				checked:      chk,
				rawBox:       sub(3),
				selected:     sel,
				isChat:       isChat,
				scrolled:     menuScrolledRowRe.MatchString(l),
			}}, rows...)
			if isChat {
				seenChat = true
			}
			firstOptLine = i
			if num == 1 {
				break
			}
			continue
		}

		// Check unnumbered "Chat about this" row at the bottom.
		if !seenChat && len(rows) == 0 {
			if cm := semChatLineRe.FindStringSubmatch(l); cm != nil && cm[2] == "" {
				// Unnumbered chat footer is outside the numbered option list; skip it
				// if cursor isn't on it.
				if cm[1] != "" {
					return promptMenuBlock{}, false
				}
				seenChat = true
				pendingExtra = nil
				pendingExtraIndents = nil
				continue
			}
		}

		// Check multi-select "Submit" / "Next" row.
		if !seenSubmit && (len(rows) == 0 || (len(rows) == 1 && rows[0].isChat)) {
			if sm := semSubmitLineRe.FindStringSubmatch(l); sm != nil {
				sel := sm[1] != ""
				if sel {
					marked++
				}
				rows = append([]rawPromptRow{{
					lineIdx:  i,
					label:    sm[2],
					selected: sel,
					isSubmit: true,
				}}, rows...)
				seenSubmit = true
				pendingExtra = nil
				pendingExtraIndents = nil
				firstOptLine = i
				continue
			}
		}

		// Bridge inner divider rule between numbered options and "Chat about this"
		// (or Submit), or above an unnumbered "Chat about this" line.
		if ((len(rows) > 0 && (rows[0].isChat || rows[0].isSubmit)) || (seenChat && len(rows) == 0)) && len(pendingExtra) == 0 && (IsRuleLine(l) || IsBlankLine(l)) {
			j := i - 1
			bridgedRule := IsRuleLine(l)
			for j >= limit && i-j <= 3 && (IsRuleLine(stripBoxBorders(lines[j])) || IsBlankLine(stripBoxBorders(lines[j]))) {
				if IsRuleLine(stripBoxBorders(lines[j])) {
					bridgedRule = true
				}
				j--
			}
			if j >= limit && (semOptLineRe.MatchString(stripBoxBorders(lines[j])) || semSubmitLineRe.MatchString(stripBoxBorders(lines[j])) || menuMoreLineRe.MatchString(stripBoxBorders(lines[j]))) {
				if bridgedRule && !beside && len(rows) > 0 && rows[0].isChat && rows[0].num > 0 {
					seenChatRule = true
				}
				i = j + 1
				continue
			}
			break
		}

		// Stray cursor inside option block invalidates it.
		if strings.Contains(l, "❯") {
			return promptMenuBlock{}, false
		}

		// Continuation / description lines belonging to the option above this line.
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			// A blank line inside a multi-select/ask menu can separate Submit from the last option,
			// or terminate the menu above option 1.
			if len(rows) > 0 && rows[0].isSubmit {
				continue
			}
			break
		}
		if IsRuleLine(l) || IsBoxLine(l) || isAskTabBarLine(l) || semReviewHdRe.MatchString(l) {
			break
		}
		if semHintLineRe.MatchString(l) || IsAskKeyHintLine(l) || menuKeyHintRe.MatchString(l) || menuBareCutRe.MatchString(l) || IsScrollHint(l) {
			break
		}
		// Check if line is a continuation/description of an earlier numbered option.
		if len(rows) > 0 {
			optAbove := findNearestOptionAbove(lines, i, limit, optDigitCol)
			if optAbove >= 0 && isOptionContLine(lines, i, optAbove, beside, optDigitCol) {
				pendingExtra = append([]string{trimmed}, pendingExtra...)
				pendingExtraIndents = append([]int{lineLeadWidth(l)}, pendingExtraIndents...)
				continue
			}
			// Handle narrow wrapped lines in permission menus (menuGoesBetween).
			nextNum := firstNumberedRowNum(rows)
			if nextNum > 1 && menuGoesBetween(lines, i, nextNum) {
				pendingExtra = append([]string{trimmed}, pendingExtra...)
				pendingExtraIndents = append([]int{lineLeadWidth(l)}, pendingExtraIndents...)
				continue
			}
		}
		break
	}

	// Validate collected menu rows.
	if len(rows) < 2 || marked != 1 {
		return promptMenuBlock{}, false
	}
	numCount := 0
	regularNonOwnCount := 0
	cbCount := 0
	hasChecked := false
	startNum := 0
	prevNum := 0
	hasChatGap := false
	hasScrollCue := false
	selIdx := -1
	hasCheckbox := false
	hasOwnType := false
	hasChat := false
	submitIdx := -1
	for i, r := range rows {
		if r.selected {
			selIdx = i
		}
		if r.scrolled {
			hasScrollCue = true
		}
		if r.isSubmit {
			if submitIdx >= 0 || numCount < 2 {
				return promptMenuBlock{}, false
			}
			submitIdx = i
			continue
		}
		if numCount == 0 {
			startNum = r.num
		} else if r.num != prevNum+1 {
			if !(r.isChat && i == len(rows)-1 && r.num > prevNum+1) {
				return promptMenuBlock{}, false
			}
			hasChatGap = true
		}
		prevNum = r.num
		numCount++
		if r.checkbox {
			cbCount++
			if r.checked {
				hasChecked = true
			}
		}
		if semOwnTypeRe.MatchString(r.label) {
			hasOwnType = true
		} else if !r.isChat {
			regularNonOwnCount++
		}
		if r.isChat {
			hasChat = true
		}
	}
	if numCount < 2 || selIdx < 0 {
		return promptMenuBlock{}, false
	}
	// Only treat "[ ] " / "[✔] " as interactive checkboxes when the menu is
	// actually a multi-select prompt (not a single-select menu whose literal
	// option text happens to begin with "[ ] ").
	hasSpaceToggle := false
	hasFooterCue := false
	var footerParts []string
	for k := lastLine + 1; k < len(lines) && k <= lastLine+8; k++ {
		clean := stripBoxBorders(lines[k])
		trimmed := strings.TrimSpace(clean)
		if trimmed != "" {
			footerParts = append(footerParts, trimmed)
		}
		if IsScrollHint(clean) {
			hasScrollCue = true
		}
		if strings.Contains(strings.ToLower(clean), "space to toggle") {
			hasSpaceToggle = true
			hasFooterCue = true
		}
		if semHintLineRe.MatchString(clean) || IsAskKeyHintLine(clean) || isStrictMenuKeyHintLine(clean) {
			hasFooterCue = true
		}
	}
	hasVimHint := semVimEditHintRe.MatchString(strings.Join(footerParts, " "))
	hasAskTabAbove := false
	for k := firstOptLine - 1; k >= floor && firstOptLine-k <= 20; k-- {
		clean := stripBoxBorders(lines[k])
		if firstOptLine-k <= 4 && IsScrollHint(clean) {
			hasScrollCue = true
		}
		if isAskTabBarLine(clean) {
			hasAskTabAbove = true
			break
		}
	}
	lastNumIdx := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if !rows[i].isSubmit && !rows[i].isChat && rows[i].num > 0 {
			lastNumIdx = i
			break
		}
	}
	onlyLastHasCb := cbCount == 1 && numCount >= 2 && lastNumIdx >= 0 && rows[lastNumIdx].checkbox
	isCheckboxMenu := cbCount > 0 && !onlyLastHasCb &&
		(submitIdx >= 0 || hasSpaceToggle || (cbCount >= 2 && cbCount >= regularNonOwnCount && (hasChecked || hasAskTabAbove))) &&
		(cbCount >= regularNonOwnCount || (cbCount >= 2 && (submitIdx >= 0 || hasSpaceToggle)))
	if isCheckboxMenu {
		hasCheckbox = true
	} else if cbCount > 0 {
		for i := range rows {
			if rows[i].checkbox {
				rows[i].label = "[" + rows[i].rawBox + "] " + rows[i].label
				rows[i].checkbox = false
				rows[i].checked = false
				rows[i].rawBox = ""
			}
		}
	}
	if submitIdx >= 0 && !hasCheckbox && !rows[submitIdx].selected {
		return promptMenuBlock{}, false
	}
	// Require scroll cues or genuine menu features when numbering does not start
	// at 1 or has a gap before "Chat about this" (parity with askScreen.ts and
	// menu_enter.go).
	if startNum > 1 && !hasScrollCue && !hasCheckbox && !hasFooterCue && submitIdx < 0 {
		return promptMenuBlock{}, false
	}
	if hasChatGap && !hasScrollCue && !hasFooterCue {
		return promptMenuBlock{}, false
	}
	return promptMenuBlock{
		firstOptLine: firstOptLine,
		lastLine:     lastLine,
		rows:         rows,
		selectedIdx:  selIdx,
		startNum:     startNum,
		hasCheckbox:  hasCheckbox,
		hasOwnType:   hasOwnType,
		hasChat:      hasChat,
		hasChatRule:  seenChatRule,
		hasVimHint:   hasVimHint,
		hasSubmitRow: submitIdx >= 0,
		hasScrollCue: hasScrollCue,
		hasFooterCue: hasFooterCue,
		hasChatGap:   hasChatGap,
	}, true
}

func firstNumberedRowNum(rows []rawPromptRow) int {
	for _, r := range rows {
		if !r.isSubmit && r.num > 0 {
			return r.num
		}
	}
	return 0
}

func findNearestOptionAbove(lines []string, from, floor, baseDigitCol int) int {
	lim := from - maxMenuContLines
	if lim < floor {
		lim = floor
	}
	for j := from - 1; j >= lim; j-- {
		l := stripBoxBorders(lines[j])
		if semOptLineRe.MatchString(l) && !isIndentedContNumberedLine(l, baseDigitCol) {
			return j
		}
		if IsBlankLine(l) || IsRuleLine(l) || IsBoxTopLine(l) {
			return -1
		}
	}
	return -1
}

// findPromptHeaderStart scans upward from firstOptLine-1 until the prompt's
// top solid border rule (───, ━━━, ▔▔▔) or box top (╭──, ┌──), NOT stopping at
// inner dashed dividers (╌╌╌) used inside permission command blocks.
//
// In some Claude Code versions (e.g. 2.1.31x countdown prompts), a solid rule
// also separates the command body ("Bash command\n  <cmd>") from the countdown
// warning and "Do you want to proceed?". When the section below a solid rule
// contains only a permission question/countdown (no tab bar, no Review header,
// and no tool header), peek one ruled section above for a recognized tool
// header and include it in the prompt header.
func isUnindentedPermHead(l string) bool {
	if boundsIsIndented(l) {
		return false
	}
	s := strings.TrimSpace(stripBoxBorders(l))
	if s == "" {
		return false
	}
	base, _, _ := splitSubagentHeaderSuffix(s)
	return semPermToolHeadRe.MatchString(base)
}

var heredocOpenRe = regexp.MustCompile(`<<-?\s*(?:'([A-Za-z0-9_.-]+)'|"([A-Za-z0-9_.-]+)"|\\?([A-Za-z0-9_.-]+))`)

// isRuleInsideHeredoc reports whether the candidate horizontal rule at
// lines[ruleIdx] sits strictly inside a shell heredoc (opened above ruleIdx
// by <<TAG and closed below ruleIdx before endIdx by a line whose trimmed
// text equals TAG, with no earlier closure before ruleIdx).
func isRuleInsideHeredoc(lines []string, ruleIdx, endIdx, floor int) bool {
	if ruleIdx <= floor || ruleIdx >= endIdx || endIdx > len(lines) {
		return false
	}
	scanMin := ruleIdx - 60
	if scanMin < floor {
		scanMin = floor
	}
	for op := ruleIdx - 1; op >= scanMin; op-- {
		raw := lines[op]
		if !boundsIsIndented(raw) && (strings.HasPrefix(raw, "● ") || strings.HasPrefix(raw, "⏺ ") || strings.HasPrefix(raw, "❯ ") || strings.HasPrefix(raw, "› ") || strings.HasPrefix(raw, "⎿ ")) {
			break
		}
		clean := strings.TrimSpace(stripBoxBorders(raw))
		ms := heredocOpenRe.FindAllStringSubmatch(clean, -1)
		for _, m := range ms {
			tag := m[1]
			if tag == "" {
				tag = m[2]
			}
			if tag == "" {
				tag = m[3]
			}
			if tag == "" {
				continue
			}
			closedBefore := false
			for k := op + 1; k < ruleIdx; k++ {
				if strings.TrimSpace(semGutterRe.ReplaceAllString(stripBoxBorders(lines[k]), "")) == tag {
					closedBefore = true
					break
				}
			}
			if closedBefore {
				continue
			}
			for k := ruleIdx + 1; k < endIdx; k++ {
				if strings.TrimSpace(semGutterRe.ReplaceAllString(stripBoxBorders(lines[k]), "")) == tag {
					return true
				}
			}
		}
	}
	return false
}

func findPromptHeaderStart(lines []string, firstOptLine, floor int) int {
	lim := firstOptLine - 80
	if lim < floor {
		lim = floor
	}
	start := lim
	ruleIdx := -1
	permHeadStart := -1
	sawAskOrReview := false
	for j := firstOptLine - 1; j >= lim; j-- {
		l := lines[j]
		if strings.HasPrefix(l, "● ") || strings.HasPrefix(l, "⏺ ") || strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "⎿ ") {
			if permHeadStart < 0 && ruleIdx < 0 {
				start = j + 1
			}
			break
		}
		clean := stripBoxBorders(l)
		trimmedClean := strings.TrimSpace(clean)
		if permHeadStart >= 0 && (semOptLineRe.MatchString(clean) || isAskTabBarAt(lines, j, firstOptLine) || semReviewHdRe.MatchString(clean) || IsAskKeyHintLine(trimmedClean) || isStrictMenuKeyHintLine(trimmedClean) || decorPermConfirmQRe.MatchString(trimmedClean)) {
			if isRuleInsideHeredoc(lines, j, firstOptLine, lim) {
				continue
			}
			break
		}
		if !boundsIsIndented(l) && (IsUnindentedSolidPureRule(l) || IsBoxTopLine(l) || (sawAskOrReview && IsSolidTitledRule(l))) {
			if !IsBoxTopLine(l) && isRuleInsideHeredoc(lines, j, firstOptLine, lim) {
				continue
			}
			if sawAskOrReview {
				start = j + 1
				ruleIdx = j
				break
			}
			fb := j + 1
			for fb < firstOptLine && strings.TrimSpace(stripBoxBorders(lines[fb])) == "" {
				fb++
			}
			if fb < firstOptLine && isUnindentedPermHead(lines[fb]) {
				permHeadStart = j + 1
				ruleIdx = j
				break
			} else if ruleIdx < 0 {
				start = j + 1
				ruleIdx = j
			}
			continue
		}
		if isAskTabBarAt(lines, j, firstOptLine) || semReviewHdRe.MatchString(clean) {
			sawAskOrReview = true
		}
	}
	if permHeadStart >= 0 {
		start = permHeadStart
	}
	// Advance past leading blank lines in the header region.
	for start < firstOptLine && strings.TrimSpace(stripBoxBorders(lines[start])) == "" {
		start++
	}
	return start
}

const maxWrappedAskTabLines = 5

func isAskTabBarLine(l string) bool {
	s := stripBoxBorders(l)
	return semMultiTabRe.MatchString(s) || semArrowTabRe.MatchString(s) || semLoneTabRe.MatchString(s) ||
		semNewMultiTabRe.MatchString(s) || semNewLoneTabRe.MatchString(s)
}

func isAskTabBarAt(lines []string, start, endLimit int) bool {
	if start < 0 || start >= len(lines) {
		return false
	}
	if endLimit > len(lines) {
		endLimit = len(lines)
	}
	_, _, _, _, _, _, ok := parseAskTabBarBlock(lines[:endLimit], start)
	return ok
}

func isWrappedAskTabContLine(raw string) bool {
	s := stripBoxBorders(raw)
	if IsBlankLine(s) || strings.Contains(s, "❯") || semGutterRe.MatchString(s) {
		return false
	}
	if IsRuleLine(s) || IsBoxLine(s) || IsScrollHint(s) {
		return false
	}
	if semOptLineRe.MatchString(s) || semChatLineRe.MatchString(s) || semReviewHdRe.MatchString(s) {
		return false
	}
	if semHintLineRe.MatchString(s) || IsAskKeyHintLine(s) {
		return false
	}
	return true
}

func parseNewAskTabSegment(s string) ([]PromptTab, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil, true
	}
	parts := semNewTabSplitRe.Split(t, -1)
	var out []PromptTab
	for _, part := range parts {
		label, answered := stripTrailingTabCheck(part)
		if label == "" || label == "✔" || label == "✓" || len([]rune(label)) > 48 {
			return nil, false
		}
		out = append(out, PromptTab{
			Label:    label,
			Answered: answered,
		})
	}
	return out, len(out) > 0
}

// parseAskTabBarBlock parses a single-line or multi-line wrapped AskUserQuestion
// tab bar starting at lines[start]. A wrapped tab bar spans consecutive non-blank
// lines starting with "Ask  <tabs>" (2.1.340+) or legacy icon-prefixed tabs
// ("[← ]☐/☒/☑/✔/✓ <tab>") and terminating with a strict Submit continuation line
// ("Submit" / "<tabs>  Submit" for 2.1.340+, or "[<icon tabs> ]✔ Submit [→]" for
// legacy), yielding at least 2 question tabs.
func parseAskTabBarBlock(lines []string, start int) (tabs []PromptTab, hasSubmit bool, endIdx int, agentType string, wrapped bool, isNew bool, ok bool) {
	if start < 0 || start >= len(lines) {
		return nil, false, start, "", false, false, false
	}
	firstRaw := stripBoxBorders(lines[start])
	baseFirst, agFirst, _ := splitSubagentRawSuffix(firstRaw)

	// (1) Complete single-line tab bars: match before wrapped forms so a complete
	// bar never consumes a following question line (e.g. one starting with "Submit").
	if semNewMultiTabRe.MatchString(baseFirst) {
		if t, hs, parsed := parseAskTabBar(baseFirst); parsed {
			return t, hs, start, agFirst, false, true, true
		}
	}
	if semNewLoneTabRe.MatchString(baseFirst) {
		if t, hs, parsed := parseAskTabBar(baseFirst); parsed {
			return t, hs, start, agFirst, false, true, true
		}
	}
	if semMultiTabRe.MatchString(baseFirst) || semArrowTabRe.MatchString(baseFirst) {
		if t, hs, parsed := parseAskTabBar(baseFirst); parsed {
			return t, hs, start, agFirst, false, false, true
		}
	}

	// (2) Wrapped 2.1.340+ multi-question tab bar.
	if semNewMultiTabStartRe.MatchString(firstRaw) && !semNewLoneTabRe.MatchString(firstRaw) {
		firstTrim := strings.TrimSpace(firstRaw)
		restFirst := strings.TrimSpace(strings.TrimPrefix(firstTrim, "Ask"))
		if restFirst != "" && !strings.HasPrefix(restFirst, "·") {
			if headTabs, segOK := parseNewAskTabSegment(restFirst); segOK && len(headTabs) > 0 {
				collected := append([]PromptTab(nil), headTabs...)
				lim := start + maxWrappedAskTabLines
				if lim > len(lines) {
					lim = len(lines)
				}
				for k := start + 1; k < lim; k++ {
					if !isWrappedAskTabContLine(lines[k]) {
						break
					}
					cand := stripBoxBorders(lines[k])
					base, ag, _ := splitSubagentRawSuffix(cand)
					if semNewTabSubmitEndRe.MatchString(base) {
						t := strings.TrimSpace(base)
						tail := ""
						if t != "Submit" {
							tail = strings.TrimSpace(strings.TrimSuffix(t, "Submit"))
						}
						if tailTabs, tailOK := parseNewAskTabSegment(tail); tailOK {
							collected = append(collected, tailTabs...)
							if len(collected) >= 2 {
								return collected, true, k, ag, true, true, true
							}
						}
						break
					}
					midTabs, midOK := parseNewAskTabSegment(cand)
					if !midOK || len(midTabs) == 0 {
						break
					}
					collected = append(collected, midTabs...)
				}
			}
		}
	}

	// (3) Wrapped legacy multi-question tab bar.
	if semLegacyMultiTabStartRe.MatchString(firstRaw) {
		parts := []string{strings.TrimSpace(firstRaw)}
		lim := start + maxWrappedAskTabLines
		if lim > len(lines) {
			lim = len(lines)
		}
		for k := start + 1; k < lim; k++ {
			if !isWrappedAskTabContLine(lines[k]) {
				break
			}
			cand := stripBoxBorders(lines[k])
			base, ag, _ := splitSubagentRawSuffix(cand)
			if semLegacyTabSubmitEndRe.MatchString(base) {
				joined := strings.Join(append(parts, strings.TrimSpace(base)), "  ")
				if t, hs, parsed := parseAskTabBar(joined); parsed && hs && len(t) >= 2 {
					return t, true, k, ag, true, false, true
				}
				break
			}
			if !semLegacyTabContRe.MatchString(cand) {
				break
			}
			parts = append(parts, strings.TrimSpace(cand))
		}
	}

	// (4) Legacy single-question lone tab bar ("☐ <Header>").
	if semLoneTabRe.MatchString(baseFirst) {
		if t, hs, parsed := parseAskTabBar(baseFirst); parsed {
			return t, hs, start, agFirst, false, false, true
		}
	}
	return nil, false, start, "", false, false, false
}

func stripTrailingTabCheck(s string) (label string, answered bool) {
	t := strings.TrimSpace(s)
	for _, suf := range []string{" ✔", " ✓", "\t✔", "\t✓"} {
		if strings.HasSuffix(t, suf) {
			return strings.TrimSpace(strings.TrimSuffix(t, suf)), true
		}
	}
	return t, false
}

func parseAskTabBar(line string) (tabs []PromptTab, hasSubmit bool, ok bool) {
	s := strings.TrimSpace(stripBoxBorders(line))
	if s == "" {
		return nil, false, false
	}

	// New Claude Code 2.1.340+ single-question header: "Ask · <Header>".
	if semNewLoneTabRe.MatchString(s) {
		rest := strings.TrimPrefix(s, "Ask")
		rest = strings.TrimSpace(rest)
		rest = strings.TrimPrefix(rest, "·")
		label, answered := stripTrailingTabCheck(rest)
		if label == "" {
			return nil, false, false
		}
		return []PromptTab{{Label: label, Answered: answered}}, false, true
	}

	// New Claude Code 2.1.340+ multi-question tab bar:
	// "Ask  <Header1> [✔]   <Header2> [✔]   Submit".
	if semNewMultiTabRe.MatchString(s) {
		rest := strings.TrimPrefix(s, "Ask")
		rest = strings.TrimSpace(rest)
		if !strings.HasSuffix(rest, "Submit") {
			return nil, false, false
		}
		rest = strings.TrimSpace(strings.TrimSuffix(rest, "Submit"))
		if rest == "" {
			return nil, false, false
		}
		parts := semNewTabSplitRe.Split(rest, -1)
		for _, part := range parts {
			label, answered := stripTrailingTabCheck(part)
			if label == "" {
				continue
			}
			tabs = append(tabs, PromptTab{
				Label:    label,
				Answered: answered,
			})
		}
		if len(tabs) == 0 {
			return nil, false, false
		}
		return tabs, true, true
	}

	s = strings.TrimPrefix(s, "←")
	s = strings.TrimSuffix(s, "→")
	s = strings.TrimSpace(s)

	// Check and strip trailing "✔ Submit" or "✓ Submit".
	for _, suf := range []string{"✔ Submit", "✓ Submit"} {
		if strings.HasSuffix(s, suf) {
			hasSubmit = true
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
	}

	locs := semTabIconTokenRe.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return nil, false, false
	}
	for i, loc := range locs {
		icon := string([]rune(s[loc[0]:loc[1]])[0])
		end := len(s)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		label := strings.TrimSpace(s[loc[1]:end])
		if label == "" {
			continue
		}
		tabs = append(tabs, PromptTab{
			Label:    label,
			Answered: icon != "☐",
		})
	}
	if len(tabs) == 0 {
		return nil, false, false
	}
	return tabs, hasSubmit, true
}

func stripReviewGutter(s string) string {
	t := strings.TrimSpace(s)
	for _, g := range []string{"│", "┃"} {
		if t == g {
			return ""
		}
		if strings.HasPrefix(t, g+" ") {
			return strings.TrimSpace(strings.TrimPrefix(t, g))
		}
	}
	return t
}

func isReviewAnswerLine(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "→") || strings.HasPrefix(t, "->") || strings.HasPrefix(t, "↳")
}

func isReviewBulletLine(s string) bool {
	t := strings.TrimSpace(s)
	for _, pfx := range []string{"● ", "⏺ ", "• ", "- ", "* "} {
		if strings.HasPrefix(t, pfx) {
			return true
		}
	}
	return false
}

func parseCompactReviewHeaderAnswer(s string) (header, answer string, ok bool) {
	t := strings.TrimSpace(s)
	if t == "" || isReviewBulletLine(t) || isReviewAnswerLine(t) {
		return "", "", false
	}
	idx := strings.IndexByte(t, ':')
	if idx <= 0 || idx+1 >= len(t) {
		return "", "", false
	}
	if t[idx+1] != ' ' && t[idx+1] != '\t' {
		return "", "", false
	}
	h := strings.TrimSpace(t[:idx])
	a := normMenuText(t[idx+1:])
	if h == "" || a == "" || len([]rune(h)) > 48 {
		return "", "", false
	}
	return h, a, true
}

// parseCompactReviewSummary parses Claude Code 2.1.340+ compact review lines
// ("Header:  Answer", with optional wrapped continuation lines) located between
// the "Ask  ...  Submit" tab bar and the "1. Submit answers / 2. Cancel" menu.
func parseCompactReviewSummary(lines []string) (entries []PromptReviewEntry, summary []string, rawSummary []string, ok bool) {
	blankSeen := false
	for _, raw := range lines {
		if IsBlankLine(raw) {
			blankSeen = true
			continue
		}
		if IsRuleLine(raw) || IsBoxLine(raw) || IsScrollHint(raw) {
			continue
		}
		hasBar := semGutterRe.MatchString(raw)
		trimmedLeft := strings.TrimLeft(raw, " \t")
		indent := len(raw) - len(trimmedLeft)
		clean := stripReviewGutter(raw)
		if clean == "" {
			blankSeen = true
			continue
		}
		if h, a, matched := parseCompactReviewHeaderAnswer(clean); matched {
			entries = append(entries, PromptReviewEntry{Header: h, Answer: a})
			summary = append(summary, normMenuText(clean))
			rawSummary = append(rawSummary, strings.TrimRight(raw, " \t"))
			blankSeen = false
			continue
		}
		if len(entries) > 0 && !blankSeen && (hasBar || indent >= 2) {
			entries[len(entries)-1].Answer = joinSmartWrapped([]string{entries[len(entries)-1].Answer, clean})
			summary = append(summary, normMenuText(clean))
			rawSummary = append(rawSummary, strings.TrimRight(raw, " \t"))
			continue
		}
		return nil, nil, nil, false
	}
	if len(entries) == 0 {
		return nil, nil, nil, false
	}
	return entries, summary, rawSummary, true
}

func joinSmartWrapped(lines []string) string {
	var out string
	for _, raw := range lines {
		part := normMenuText(raw)
		if part == "" {
			continue
		}
		if out == "" {
			out = part
			continue
		}
		lastRune := []rune(out)[len([]rune(out))-1]
		firstRune := []rune(part)[0]
		if isCJK(lastRune) || isCJK(firstRune) {
			out += part
		} else {
			out = menuJoinWrapped(out, part)
		}
	}
	return out
}

// joinSmartWrappedPreserveSpaces joins wrapped screen rows across line breaks
// (identical break handling to joinSmartWrapped) while preserving intra-line
// whitespace verbatim so ContentHash detects intra-line spacing changes.
func joinSmartWrappedPreserveSpaces(lines []string) string {
	var out string
	for _, raw := range lines {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		if out == "" {
			out = part
			continue
		}
		lastRune := []rune(out)[len([]rune(out))-1]
		firstRune := []rune(part)[0]
		if isCJK(lastRune) || isCJK(firstRune) {
			out += part
		} else {
			out = menuJoinWrapped(out, part)
		}
	}
	return out
}

func isCJK(r rune) bool {
	return (r >= 0x3000 && r <= 0x9fff) || (r >= 0xff00 && r <= 0xffef)
}

func hasUpScrollHintBelow(lines []string, lastOptLine int) bool {
	return upScrollHiddenBelow(lines, lastOptLine) >= 0
}

// upScrollHiddenBelow is N of a "↑ N more lines" hint just below the
// options, or -1 when there is none.
func upScrollHiddenBelow(lines []string, lastOptLine int) int {
	lim := lastOptLine + 6
	if lim > len(lines) {
		lim = len(lines)
	}
	for i := lastOptLine + 1; i < lim; i++ {
		l := StripBar(lines[i])
		if semUpScrollHintRe.MatchString(l) {
			n := 0
			for _, f := range strings.Fields(l) {
				if v, err := strconv.Atoi(f); err == nil {
					n = v
					break
				}
			}
			return n
		}
	}
	return -1
}

func hasAmendHintBelow(lines []string, lastOptLine int) bool {
	lim := lastOptLine + 6
	if lim > len(lines) {
		lim = len(lines)
	}
	for i := lastOptLine + 1; i < lim; i++ {
		if semAmendHintRe.MatchString(StripBar(lines[i])) {
			return true
		}
	}
	return false
}

func hasClaudeParseWarn(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	unbarred := make([]string, len(lines))
	for i, l := range lines {
		unbarred[i] = semGutterRe.ReplaceAllString(l, "")
	}
	return semParseWarnCueRe.MatchString(strings.Join(unbarred, "\n"))
}

func isClaudePlanHeader(lines []string) bool {
	hasReady := false
	hasProceed := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.Contains(t, "Ready to code?") || strings.Contains(t, "Exit plan mode?") {
			hasReady = true
		}
		if strings.Contains(t, "Would you like to proceed?") || strings.Contains(t, "Claude wants to exit plan mode") {
			hasProceed = true
		}
	}
	return hasReady && hasProceed
}

func inferClippedPermToolName(question string, rawSubj []string, dashIndices []int, hasAmendFooter, hasParseWarn, hasCountdown bool) string {
	qLow := strings.ToLower(strings.TrimSpace(question))
	switch {
	case strings.HasPrefix(qLow, "do you want to make this edit"):
		return "Edit file"
	case strings.HasPrefix(qLow, "do you want to create"):
		return "Create file"
	case strings.HasPrefix(qLow, "do you want to overwrite"):
		return "Overwrite file"
	case qLow == "do you want to proceed?":
		if len(dashIndices) > 0 || hasAmendFooter || hasParseWarn || hasCountdown {
			return "Bash command"
		}
		for _, l := range rawSubj {
			if semGutterRe.MatchString(l) {
				return "Bash command"
			}
		}
	}
	return ""
}

type askTabSGRStyle struct {
	reverse   bool
	hasBg     bool
	bold      bool
	underline bool
}

func (s *askTabSGRStyle) apply(params string) {
	parts := strings.Split(params, ";")
	if len(parts) == 0 || (len(parts) == 1 && parts[0] == "") {
		*s = askTabSGRStyle{}
		return
	}
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if p == "" || p == "0" {
			*s = askTabSGRStyle{}
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			continue
		}
		switch {
		case v == 1:
			s.bold = true
		case v == 2 || v == 22:
			s.bold = false
		case v == 4:
			s.underline = true
		case v == 24:
			s.underline = false
		case v == 7:
			s.reverse = true
		case v == 27:
			s.reverse = false
		case v == 49:
			s.hasBg = false
		case (v >= 40 && v <= 47) || (v >= 100 && v <= 107):
			s.hasBg = true
		case v == 48:
			s.hasBg = true
			if i+1 < len(parts) {
				if parts[i+1] == "5" {
					i += 2
				} else if parts[i+1] == "2" {
					i += 4
				}
			}
		case v == 38:
			if i+1 < len(parts) {
				if parts[i+1] == "5" {
					i += 2
				} else if parts[i+1] == "2" {
					i += 4
				}
			}
		}
	}
}

// findRuneTokensInOrder finds the rune span [start, end) of needle's
// whitespace-separated tokens inside haystack starting at cursor, skipping
// only whitespace between tokens.
func findRuneTokensInOrder(haystack []rune, cursor int, needle string) (start, end int, ok bool) {
	fields := strings.Fields(needle)
	if len(fields) == 0 {
		return 0, 0, false
	}
	first := []rune(fields[0])
	for pos := cursor; pos+len(first) <= len(haystack); pos++ {
		if !slices.Equal(haystack[pos:pos+len(first)], first) {
			continue
		}
		// Avoid matching inside the middle of a longer word when possible.
		cur := pos + len(first)
		allOK := true
		for _, f := range fields[1:] {
			wsStart := cur
			for cur < len(haystack) && unicode.IsSpace(haystack[cur]) {
				cur++
			}
			if cur == wsStart {
				allOK = false
				break
			}
			fr := []rune(f)
			if cur+len(fr) > len(haystack) || !slices.Equal(haystack[cur:cur+len(fr)], fr) {
				allOK = false
				break
			}
			cur += len(fr)
		}
		if allOK {
			return pos, cur, true
		}
	}
	return 0, 0, false
}

// detectActiveAskTab inspects raw ANSI tab-bar lines to determine whether
// exactly one tab (or the trailing Submit tab) is uniquely highlighted via
// reverse video, background color, or bold/underline styling. Returns
// (index, true) where 0..len(tabs)-1 is a question tab and len(tabs) is Submit.
func detectActiveAskTab(ansiTabLines []string, tabs []PromptTab, hasSubmit bool) (int, bool) {
	if len(ansiTabLines) == 0 || (len(tabs) <= 1 && !hasSubmit) {
		return 0, false
	}
	joined := strings.Join(ansiTabLines, "\n")
	if !strings.Contains(joined, "\x1b[") {
		return 0, false
	}
	var plain []rune
	var styles []askTabSGRStyle
	var curStyle askTabSGRStyle
	for pos := 0; pos < len(joined); {
		if joined[pos] == '\x1b' && pos+1 < len(joined) && joined[pos+1] == '[' {
			if loc := menuSGRRe.FindStringIndex(joined[pos:]); loc != nil && loc[0] == 0 {
				seq := joined[pos : pos+loc[1]]
				if strings.HasSuffix(seq, "m") {
					curStyle.apply(seq[2 : len(seq)-1])
				}
				pos += loc[1]
				continue
			}
		}
		r, sz := utf8.DecodeRuneInString(joined[pos:])
		plain = append(plain, r)
		styles = append(styles, curStyle)
		pos += sz
	}
	cursor := 0
	for cursor < len(plain) && (plain[cursor] == ' ' || plain[cursor] == '\t') {
		cursor++
	}
	if cursor+3 < len(plain) && string(plain[cursor:cursor+3]) == "Ask" && (plain[cursor+3] == ' ' || plain[cursor+3] == '\t') {
		cursor += 3
	}
	items := make([]string, 0, len(tabs)+1)
	for _, tab := range tabs {
		items = append(items, tab.Label)
	}
	if hasSubmit {
		items = append(items, "Submit")
	}
	strong := make([]bool, len(items))
	soft := make([]bool, len(items))
	for i, lbl := range items {
		st, en, ok := findRuneTokensInOrder(plain, cursor, lbl)
		if !ok {
			return 0, false
		}
		cursor = en
		hasNonSpace := false
		allStrong := true
		allSoft := true
		for k := st; k < en; k++ {
			if unicode.IsSpace(plain[k]) {
				continue
			}
			hasNonSpace = true
			if !styles[k].reverse && !styles[k].hasBg {
				allStrong = false
			}
			if !styles[k].bold && !styles[k].underline {
				allSoft = false
			}
		}
		if hasNonSpace {
			strong[i] = allStrong
			soft[i] = allSoft
		}
	}
	strongCount, strongIdx := 0, -1
	for i, ok := range strong {
		if ok {
			strongCount++
			strongIdx = i
		}
	}
	if strongCount == 1 {
		return strongIdx, true
	}
	if strongCount > 1 {
		return 0, false
	}
	softCount, softIdx := 0, -1
	for i, ok := range soft {
		if ok {
			softCount++
			softIdx = i
		}
	}
	if softCount == 1 {
		return softIdx, true
	}
	return 0, false
}

func sliceAnsiLines(ansiLines []string, start, end int) []string {
	if start < 0 || start > end || start >= len(ansiLines) {
		return nil
	}
	if end >= len(ansiLines) {
		end = len(ansiLines) - 1
	}
	return ansiLines[start : end+1]
}

func classifyAndBuildPrompt(rawLines, ansiLines, workLines []string, searchFloor, headerStart int, headerLines []string, blk promptMenuBlock, beside bool) (*PromptSemantic, bool) {
	// Clean header lines (strip optional box borders).
	cleanHeader := make([]string, len(headerLines))
	for i, l := range headerLines {
		cleanHeader[i] = stripBoxBorders(l)
	}

	// (1) Review your answers dialog (legacy "Review your answers" or 2.1.340+
	// compact review under "Ask  <tabs>  Submit" with "Header: Answer" lines).
	isSubmitCancel := len(blk.rows) == 2 && !blk.rows[0].isSubmit && !blk.rows[1].isSubmit &&
		normMenuText(blk.rows[0].label) == "Submit answers" && normMenuText(blk.rows[1].label) == "Cancel"
	if isSubmitCancel {
		revIdx := -1
		for i, l := range cleanHeader {
			if semReviewHdRe.MatchString(l) {
				revIdx = i
			}
		}
		if revIdx >= 0 {
			// A horizontal rule (even dashed) between "Review your answers" and the
			// options means another dialog started below a stale review summary.
			ruleAfterRev := false
			for _, l := range cleanHeader[revIdx+1:] {
				if IsRuleLine(l) || IsBoxTopLine(l) {
					ruleAfterRev = true
					break
				}
			}
			if !ruleAfterRev {
				var tabs []PromptTab
				var hasSubmit bool
				var tabWrapped bool
				tabStart, tabEnd := -1, -1
				regionStart := headerStart + revIdx
				for i := revIdx - 1; i >= 0; i-- {
					if IsBlankLine(cleanHeader[i]) || IsScrollHint(cleanHeader[i]) || IsBoxLine(cleanHeader[i]) {
						continue
					}
					if t, hs, endIdx, _, wrapped, _, parsed := parseAskTabBarBlock(cleanHeader[:revIdx], i); parsed && endIdx == i {
						tabs, hasSubmit, tabWrapped = t, hs, wrapped
						tabStart, tabEnd = i, endIdx
						regionStart = headerStart + i
					} else {
						for st := max(0, i-maxWrappedAskTabLines+1); st < i; st++ {
							if t, hs, endIdx, _, wrapped, _, parsed := parseAskTabBarBlock(cleanHeader[:revIdx], st); parsed && endIdx == i {
								tabs, hasSubmit, tabWrapped = t, hs, wrapped
								tabStart, tabEnd = st, endIdx
								regionStart = headerStart + st
								break
							}
						}
					}
					break
				}
				activeTab, hasActiveTab := 0, false
				if tabStart >= 0 {
					activeTab, hasActiveTab = detectActiveAskTab(sliceAnsiLines(ansiLines, headerStart+tabStart, headerStart+tabEnd), tabs, hasSubmit)
				}
				var summary []string
				var rawSummary []string
				for _, l := range cleanHeader[revIdx+1:] {
					if IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) {
						continue
					}
					if t := normMenuText(l); t != "" {
						summary = append(summary, t)
						rawSummary = append(rawSummary, strings.TrimRight(l, " \t"))
					}
				}
				opts, checked := buildPromptOptions(blk, true, beside)
				return &PromptSemantic{
					Version:          PromptSemanticVersion,
					Kind:             PromptKindClaudeReview,
					Tabs:             tabs,
					HasSubmitTab:     hasSubmit,
					TabWrapped:       tabWrapped,
					HasActiveTab:     hasActiveTab,
					ActiveTab:        activeTab,
					Question:         "Review your answers",
					ReviewSummary:    summary,
					RawReviewSummary: rawSummary,
					Options:          opts,
					SelectedIndex:    blk.selectedIdx,
					CheckedSet:       checked,
					RegionText:       joinRegionLines(rawLines, regionStart, blk.lastLine),
					RegionStart:      regionStart,
					RegionEnd:        blk.lastLine,
				}, true
			}
		}

		// New 2.1.340+ compact review page: no "Review your answers" heading;
		// starts with "Ask  <tabs>  Submit" (possibly wrapped onto multiple lines)
		// followed by "<Header>:  <Answer>" rows.
		newTabIdx := -1
		newTabEnd := -1
		var revTabs []PromptTab
		var revHasSubmit bool
		var revTabWrapped bool
		revAgentType := ""
		for i := range cleanHeader {
			if t, hs, endIdx, ag, wrapped, isNew, parsed := parseAskTabBarBlock(cleanHeader, i); parsed && isNew && hs {
				newTabIdx = i
				newTabEnd = endIdx
				revTabs, revHasSubmit, revAgentType, revTabWrapped = t, hs, ag, wrapped
			}
		}
		if newTabIdx >= 0 {
			ruleAfterTab := false
			for _, l := range cleanHeader[newTabEnd+1:] {
				if IsRuleLine(l) || IsBoxTopLine(l) {
					ruleAfterTab = true
					break
				}
			}
			if !ruleAfterTab {
				if entries, summary, rawSummary, ok := parseCompactReviewSummary(cleanHeader[newTabEnd+1:]); ok {
					opts, checked := buildPromptOptions(blk, true, beside)
					regionStart := headerStart + newTabIdx
					activeTab, hasActiveTab := detectActiveAskTab(sliceAnsiLines(ansiLines, headerStart+newTabIdx, headerStart+newTabEnd), revTabs, revHasSubmit)
					return &PromptSemantic{
						Version:          PromptSemanticVersion,
						Kind:             PromptKindClaudeReview,
						Tabs:             revTabs,
						HasSubmitTab:     revHasSubmit,
						TabWrapped:       revTabWrapped,
						HasActiveTab:     hasActiveTab,
						ActiveTab:        activeTab,
						AgentType:        revAgentType,
						Question:         "Review your answers",
						ReviewSummary:    summary,
						RawReviewSummary: rawSummary,
						ReviewEntries:    entries,
						Options:          opts,
						SelectedIndex:    blk.selectedIdx,
						CheckedSet:       checked,
						RegionText:       joinRegionLines(rawLines, regionStart, blk.lastLine),
						RegionStart:      regionStart,
						RegionEnd:        blk.lastLine,
					}, true
				}
			}
			// A Submit answers / Cancel menu under a new multi-tab bar whose
			// review summary failed validation must not fall through as a question.
			return nil, false
		}
	}

	// (2) AskUserQuestion dialog: tab bar at top of header, OR checkboxes / Type something. / Chat about this.
	tabIdx := -1
	tabEnd := -1
	var tabs []PromptTab
	var hasSubmit bool
	var tabWrapped bool
	var isNewAskTab bool
	askAgentType := ""
	for i, tabCand := range cleanHeader {
		if IsBlankLine(tabCand) || IsScrollHint(tabCand) || IsBoxLine(tabCand) {
			continue
		}
		if t, hs, endIdx, ag, wrapped, isNew, parsed := parseAskTabBarBlock(cleanHeader, i); parsed {
			tabIdx = i
			tabEnd = endIdx
			tabs, hasSubmit, tabWrapped, isNewAskTab = t, hs, wrapped, isNew
			askAgentType = ag
		}
		break
	}
	isAsk := tabIdx >= 0 || blk.hasCheckbox || blk.hasOwnType || blk.hasChat
	if isAsk {
		qStart := 0
		if tabIdx >= 0 {
			qStart = tabEnd + 1
		}
		// On a scrolled menu whose first visible option is >1 and whose tab bar
		// scrolled off, deeply indented lines directly above the first option are
		// leftover description rows of the scrolled-off option (startNum-1), not
		// question text.
		skipIndentedDesc := -1
		if blk.startNum > 1 && tabIdx < 0 && blk.firstOptLine >= 0 && blk.firstOptLine < len(workLines) {
			optLine := stripBoxBorders(workLines[blk.firstOptLine])
			if idx := strings.Index(optLine, strconv.Itoa(blk.startNum)+"."); idx >= 0 {
				skipIndentedDesc = len([]rune(optLine[:idx])) + 2
			}
		}
		var qLines, qRows []string
		for _, l := range cleanHeader[qStart:] {
			if skipIndentedDesc > 0 && len(qLines) == 0 && menuLead(l) >= skipIndentedDesc {
				continue
			}
			if strings.TrimSpace(l) == "│" && len(qRows) > 0 {
				qRows = append(qRows, l) // (a blank row between paragraphs)
				continue
			}
			if IsRuleLine(l) || IsBoxLine(l) || IsScrollHint(l) {
				continue
			}
			if t := StripBar(l); t != "" {
				if askAgentType == "" && len(qLines) == 0 {
					if base, ag, ok := splitSubagentHeaderSuffix(t); ok && !strings.HasSuffix(base, "?") && !strings.HasSuffix(base, "？") {
						askAgentType = ag
						continue
					}
				}
				qLines = append(qLines, t)
				qRows = append(qRows, l)
			} else if len(qRows) > 0 {
				qRows = append(qRows, l) // (a blank row between paragraphs)
			}
		}
		for len(qRows) > 0 && StripBar(qRows[len(qRows)-1]) == "" {
			qRows = qRows[:len(qRows)-1]
		}
		question := joinSmartWrapped(qLines)
		scrolled := blk.startNum > 1 || blk.hasChatGap || blk.hasScrollCue
		// Require at least a question or a tab bar so random lists don't match,
		// EXCEPT on scrolled partial AskUserQuestion screens where header and
		// question scrolled off the top (guarded by scroll cues + Ask menu features).
		if question == "" && len(tabs) == 0 {
			if !(blk.hasScrollCue && (blk.hasChat || blk.hasOwnType || blk.hasCheckbox || blk.hasFooterCue || blk.hasVimHint)) {
				return nil, false
			}
		}
		opts, checked := buildPromptOptions(blk, true, beside)
		activeTab, hasActiveTab := 0, false
		if tabIdx >= 0 {
			activeTab, hasActiveTab = detectActiveAskTab(sliceAnsiLines(ansiLines, headerStart+tabIdx, headerStart+tabEnd), tabs, hasSubmit)
		}
		screenCols := promptScreenCols(rawLines[max(0, headerStart-2) : headerStart+1])
		if screenCols == 0 {
			screenCols = promptScreenCols(rawLines[max(0, headerStart-2):min(len(rawLines), blk.lastLine+4)])
		}
		if screenCols == 0 {
			screenCols = promptScreenCols(rawLines)
		}
		ownNum, ownDraft := detectSemanticOwn(opts, blk, screenCols, isNewAskTab)
		askNoTopBorder := true
		for i := headerStart - 1; i >= searchFloor; i-- {
			if strings.TrimSpace(stripBoxBorders(workLines[i])) != "" {
				askNoTopBorder = false
				break
			}
		}
		askTopClipped := hasUpScrollHintBelow(workLines, blk.lastLine) || (tabIdx < 0 && (askNoTopBorder || scrolled))
		return &PromptSemantic{
			Version:            PromptSemanticVersion,
			Kind:               PromptKindClaudeAsk,
			Tabs:               tabs,
			HasSubmitTab:       hasSubmit,
			TabWrapped:         tabWrapped,
			HasActiveTab:       hasActiveTab,
			ActiveTab:          activeTab,
			AgentType:          askAgentType,
			Question:           question,
			QuestionLines:      qLines,
			QuestionScreenRows: qRows,
			ScreenCols:         screenCols,
			TopClipped:         askTopClipped,
			Scrolled:           scrolled,
			Options:            opts,
			SelectedIndex:      blk.selectedIdx,
			CheckedSet:         checked,
			OwnNumber:          ownNum,
			OwnDraft:           ownDraft,
			RegionText:         joinRegionLines(rawLines, headerStart, blk.lastLine),
			RegionStart:        headerStart,
			RegionEnd:          blk.lastLine,
		}, true
	}

	// (3) Permission prompt (Bash / Edit / Write / Read / WebFetch / MCP / general approval).
	if len(cleanHeader) == 0 {
		return nil, false
	}

	// Mask any single auto-deny countdown sentence in the header so ticking
	// seconds do not alter ContentHash.
	hasCountdown := false
	headerBlock := strings.Join(cleanHeader, "\n") + "\n"
	if masked, _, _, ok := MaskSteadyCountdown([]byte(headerBlock)); ok {
		hasCountdown = true
		cleanHeader = strings.Split(strings.TrimSuffix(string(masked), "\n"), "\n")
	}

	// Find question line (last non-blank line ending in ? / ？).
	qIdx := -1
	for i := len(cleanHeader) - 1; i >= 0; i-- {
		t := strings.TrimSpace(cleanHeader[i])
		if t == "" || IsDashedRule(cleanHeader[i]) {
			continue
		}
		if strings.HasSuffix(t, "?") || strings.HasSuffix(t, "？") {
			qIdx = i
		}
		break
	}
	firstNonBlank := -1
	for i, l := range cleanHeader {
		if strings.TrimSpace(l) != "" {
			firstNonBlank = i
			break
		}
	}
	if firstNonBlank < 0 {
		return nil, false
	}

	headLine := normMenuText(cleanHeader[firstNonBlank])
	headBase, headAgent, hasSubagentSuffix := splitSubagentHeaderSuffix(headLine)
	hasPermTool := semPermToolHeadRe.MatchString(headBase)
	hasPermOpts := semPermOptYesRe.MatchString(blk.rows[0].label) || semPermOptNoRe.MatchString(blk.rows[len(blk.rows)-1].label)
	if qIdx < 0 && !(hasPermTool && hasPermOpts) {
		return nil, false
	}
	if !hasPermTool && !hasPermOpts {
		return nil, false
	}

	noTopBorder := true
	for i := headerStart - 1; i >= searchFloor; i-- {
		if strings.TrimSpace(stripBoxBorders(workLines[i])) != "" {
			noTopBorder = false
			break
		}
	}
	// Clipped Claude Code permission prompts (whose top solid rule and tool
	// header scrolled off) require at least one Claude Code-specific cue:
	// "↑ N more lines" or "Tab to amend" below the options, the "Claude Code
	// can't be sure…" parse-check warning, or the auto-deny/block countdown.
	// A lone dashed rule is not sufficient.
	noteStart := 0
	noteEnd := len(cleanHeader)
	if qIdx >= 0 {
		noteEnd = qIdx
	}
	for i := noteEnd - 1; i >= 0; i-- {
		if !boundsIsIndented(cleanHeader[i]) && IsDashedRule(cleanHeader[i]) {
			noteStart = i + 1
			break
		}
	}
	noteLines := cleanHeader[noteStart:noteEnd]
	hasUpScroll := hasUpScrollHintBelow(workLines, blk.lastLine)
	hasAmendFooter := hasAmendHintBelow(workLines, blk.lastLine)
	hasParseWarn := hasClaudeParseWarn(noteLines)
	hasNoteCountdown := false
	if hasCountdown {
		for _, l := range noteLines {
			if strings.Contains(l, " this request in <CD>, to avoid ") {
				hasNoteCountdown = true
				break
			}
		}
	}
	hasClaudeClippedCue := hasUpScroll || hasAmendFooter || hasParseWarn || hasNoteCountdown
	topClipped := !hasPermTool && noTopBorder && hasClaudeClippedCue
	if !hasPermTool && noTopBorder && !topClipped && !isClaudePlanHeader(cleanHeader) {
		return nil, false
	}

	toolName := ""
	agentType := ""
	subjectStart := firstNonBlank
	firstRaw := cleanHeader[firstNonBlank]
	firstTrim := strings.TrimSpace(firstRaw)
	canBeGenericHead := !topClipped &&
		!IsRuleLine(firstRaw) &&
		!semGutterRe.MatchString(firstRaw) &&
		!semPermNoteLineRe.MatchString(firstTrim) &&
		qIdx > firstNonBlank &&
		len(headBase) <= 64 &&
		!strings.HasSuffix(headBase, "?") &&
		!strings.HasSuffix(headBase, "？")
	if hasPermTool || canBeGenericHead {
		if hasSubagentSuffix {
			toolName = headBase
			agentType = headAgent
		} else {
			toolName = headLine
		}
		subjectStart = firstNonBlank + 1
	}

	subjectEnd := len(cleanHeader)
	question := ""
	rawQuestion := ""
	if qIdx >= 0 {
		// Collect multi-line wrapped question immediately above options if any.
		qTop := qIdx
		for qTop > subjectStart {
			prev := strings.TrimSpace(cleanHeader[qTop-1])
			if prev == "" || IsDashedRule(cleanHeader[qTop-1]) || semTipLineRe.MatchString(cleanHeader[qTop-1]) {
				break
			}
			// Keep single-line "Do you want to proceed?" distinct from command body above it.
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(cleanHeader[qIdx])), "do you want to") {
				break
			}
			qTop--
		}
		question = joinSmartWrapped(cleanHeader[qTop : qIdx+1])
		rawQuestion = joinRawQuestionLines(cleanHeader[qTop : qIdx+1])
		subjectEnd = qTop
	}

	var subjLines []string
	var rawSubjLines []string
	var subjScreen []string
	var rawSubj []string
	var dashIndices []int
	var dashLines []int // indexes into cleanHeader, for BoxLines
	var subjRuleRows []int
	for i := subjectStart; i < subjectEnd; i++ {
		l := cleanHeader[i]
		if !boundsIsIndented(l) && IsDashedRule(l) {
			subjRuleRows = append(subjRuleRows, len(subjScreen))
			dashLines = append(dashLines, i)
			dashIndices = append(dashIndices, len(rawSubj))
			rawSubj = append(rawSubj, l)
			subjScreen = append(subjScreen, "") // (a rule ends the block above it)
			continue
		}
		if semTipLineRe.MatchString(l) {
			subjScreen = append(subjScreen, "")
			continue
		}
		if !boundsIsIndented(l) && IsUnindentedSolidPureRule(l) && hasCountdown {
			subjScreen = append(subjScreen, "")
			continue
		}
		if normMenuText(l) == "" {
			subjScreen = append(subjScreen, "")
		}
		if t := normMenuText(l); t != "" {
			subjLines = append(subjLines, t)
			rawLine := strings.TrimRight(l, " \t")
			rawSubjLines = append(rawSubjLines, strings.TrimLeft(rawLine, " \t"))
			subjScreen = append(subjScreen, rawLine)
			rawSubj = append(rawSubj, rawLine)
		}
	}
	if topClipped && toolName == "" {
		toolName = inferClippedPermToolName(question, rawSubj, dashIndices, hasAmendFooter, hasParseWarn, hasNoteCountdown)
		if toolName == "" {
			return nil, false
		}
	}
	subject := strings.Join(subjLines, "\n")
	subjectBody, subjectHasRules := extractPromptSubjectBody(rawSubj, dashIndices, subjLines, topClipped)
	rawSubjectBody, _ := extractRawPromptSubjectBody(rawSubj, dashIndices, topClipped)
	var boxLines []string
	boxFrom, boxTo := -1, -1
	if len(dashLines) >= 2 {
		boxFrom, boxTo = dashLines[0]+1, dashLines[len(dashLines)-1]
	} else if topClipped && len(dashLines) == 1 {
		boxFrom, boxTo = subjectStart, dashLines[0]
	}
	for i := boxFrom; i >= 0 && i < boxTo; i++ {
		if IsDashedRule(cleanHeader[i]) {
			continue
		}
		// (A "Tip:" line inside the box is part of the command: Claude Code
		// draws its tips above the box. As drawn: cleanHeader strips "│ … │" borders, which a command line
		// that starts and ends with "│" also looks like.)
		l := cleanHeader[i]
		if i < len(headerLines) {
			l = headerLines[i]
		}
		boxLines = append(boxLines, l)
	}

	opts, checked := buildPromptOptions(blk, false, beside)
	return &PromptSemantic{
		Version:             PromptSemanticVersion,
		Kind:                PromptKindClaudePermission,
		ToolName:            toolName,
		AgentType:           agentType,
		Subject:             subject,
		SubjectBody:         subjectBody,
		SubjectHasRules:     subjectHasRules,
		SubjectHasBothRules: len(dashIndices) >= 2,
		RawSubjectLines:     rawSubjLines,
		SubjectScreenLines:  subjScreen,
		SubjectRuleRows:     subjRuleRows,
		RawSubjectBody:      rawSubjectBody,
		BoxLines:            boxLines,
		ScreenCols:          promptScreenCols(headerLines),
		Question:            question,
		RawQuestion:         rawQuestion,
		HasCountdown:        hasCountdown,
		TopClipped:          topClipped,
		HiddenAbove:         max(0, upScrollHiddenBelow(workLines, blk.lastLine)),
		Options:             opts,
		SelectedIndex:       blk.selectedIdx,
		CheckedSet:          checked,
		RegionText:          joinRegionLines(rawLines, headerStart, blk.lastLine),
		RegionStart:         headerStart,
		RegionEnd:           blk.lastLine,
	}, true
}

func buildPromptOptions(blk promptMenuBlock, isAsk, beside bool) ([]PromptOption, []int) {
	opts := make([]PromptOption, len(blk.rows))
	var checked []int
	for i, r := range blk.rows {
		if r.isSubmit {
			lbl := r.label
			if lbl == "" {
				lbl = "Submit"
			}
			opts[i] = PromptOption{
				Label:    lbl,
				Selected: r.selected,
				IsSubmit: true,
				Target:   lbl,
			}
			continue
		}
		var label, desc, scope, targetText string
		var optRows []string
		var optIndents []int
		optRows = append([]string{strings.TrimSpace(r.label)}, r.extra...)
		for j := range optRows {
			optRows[j] = strings.TrimSpace(optRows[j])
		}
		if isAsk {
			label = normMenuText(r.label)
			if len(r.extraIndents) == len(r.extra) {
				optIndents = append([]int{r.labelIndent}, r.extraIndents...)
			}
			if len(r.extra) > 0 {
				if beside {
					parts := append([]string{r.label}, r.extra...)
					label = normMenuText(strings.Join(parts, " "))
				} else {
					desc = joinSmartWrapped(r.extra)
				}
			}
			targetText = label
			if r.checkbox {
				box := "[ ] "
				if r.checked {
					box = "[✔] "
				}
				targetText = box + label
			}
		} else {
			// Permission prompt: continuation lines are wrapped parts of the option
			// label and scope clause (matches menu_enter.go and menu.ts for Claude,
			// which join wrapped lines with a single space rather than Codex hyphen elision).
			parts := append([]string{r.label}, r.extra...)
			label = normMenuText(strings.Join(parts, " "))
			if sm := semScopeClauseRe.FindString(label); sm != "" {
				scope = normMenuText(sm)
			}
			targetText = label
		}
		if r.checkbox && r.checked {
			checked = append(checked, r.num)
		}
		opts[i] = PromptOption{
			Number:      r.num,
			Label:       label,
			Description: desc,
			Scope:       scope,
			Checkbox:    r.checkbox,
			Checked:     r.checked,
			Selected:    r.selected,
			Target:      strconv.Itoa(r.num) + ". " + targetText,
			Rows:        optRows,
			RowIndents:  optIndents,
			Beside:      isAsk && beside,
		}
	}
	slices.Sort(checked)
	return opts, checked
}

func joinRegionLines(lines []string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end >= len(lines) {
		end = len(lines) - 1
	}
	if start > end {
		return ""
	}
	return strings.TrimRight(strings.Join(lines[start:end+1], "\n"), "\n")
}

func computePromptHashes(p *PromptSemantic) {
	type contentOption struct {
		Number      int    `json:"n,omitempty"`
		Label       string `json:"l"`
		Description string `json:"d,omitempty"`
		Scope       string `json:"s,omitempty"`
		Checkbox    bool   `json:"cb,omitempty"`
		IsSubmit    bool   `json:"sub,omitempty"`
	}
	type contentPayload struct {
		Version       int             `json:"v"`
		Kind          PromptKind      `json:"k"`
		TabLabels     []string        `json:"tl,omitempty"`
		HasSubmitTab  bool            `json:"hst,omitempty"`
		ToolName      string          `json:"tn,omitempty"`
		AgentType     string          `json:"at,omitempty"`
		Subject       string          `json:"subj,omitempty"`
		Question      string          `json:"q,omitempty"`
		ReviewSummary []string        `json:"rs,omitempty"`
		HasCountdown  bool            `json:"cd,omitempty"`
		Options       []contentOption `json:"opts"`
	}
	var tabLabels []string
	var tabAnswered []bool
	for _, t := range p.Tabs {
		tabLabels = append(tabLabels, t.Label)
		tabAnswered = append(tabAnswered, t.Answered)
	}
	hashQuestion := p.Question
	if len(p.QuestionLines) > 0 {
		hashQuestion = joinSmartWrappedPreserveSpaces(p.QuestionLines)
	} else if p.RawQuestion != "" {
		hashQuestion = p.RawQuestion
	}
	hashSubject := p.Subject
	if len(p.RawSubjectLines) > 0 {
		hashSubject = strings.Join(p.RawSubjectLines, "\n")
	}
	hashReview := p.ReviewSummary
	if len(p.RawReviewSummary) > 0 {
		hashReview = make([]string, 0, len(p.RawReviewSummary))
		for _, l := range p.RawReviewSummary {
			if t := strings.TrimSpace(l); t != "" {
				hashReview = append(hashReview, t)
			}
		}
	}
	cOpts := make([]contentOption, len(p.Options))
	for i, o := range p.Options {
		lbl, desc := o.Label, o.Description
		if !o.IsSubmit && len(o.Rows) > 0 {
			if p.Kind == PromptKindClaudeAsk {
				if o.Beside {
					lbl = joinSmartWrappedPreserveSpaces(o.Rows)
					desc = ""
				} else if p.OwnNumber > 0 && o.Number == p.OwnNumber {
					// Confirmed own-answer/draft row: merge wrapped visual lines
					// before hashing so cursor-width reflow keeps ContentHash
					// stable while any intra-line character/space edit still changes it.
					lbl = joinSmartWrappedPreserveSpaces(o.Rows)
					desc = ""
				} else {
					lbl = strings.TrimSpace(o.Rows[0])
					if len(o.Rows) > 1 {
						desc = joinSmartWrappedPreserveSpaces(o.Rows[1:])
					} else {
						desc = ""
					}
				}
			} else {
				lbl = joinSmartWrappedPreserveSpaces(o.Rows)
			}
		}
		cOpts[i] = contentOption{
			Number:      o.Number,
			Label:       lbl,
			Description: desc,
			Scope:       o.Scope,
			Checkbox:    o.Checkbox,
			IsSubmit:    o.IsSubmit,
		}
	}
	cb, _ := json.Marshal(contentPayload{
		Version:       p.Version,
		Kind:          p.Kind,
		TabLabels:     tabLabels,
		HasSubmitTab:  p.HasSubmitTab,
		ToolName:      p.ToolName,
		AgentType:     p.AgentType,
		Subject:       hashSubject,
		Question:      hashQuestion,
		ReviewSummary: hashReview,
		HasCountdown:  p.HasCountdown,
		Options:       cOpts,
	})
	csum := sha256.Sum256(cb)
	p.ContentHash = hex.EncodeToString(csum[:])

	type statePayload struct {
		TabAnswered   []bool `json:"ta,omitempty"`
		SelectedIndex int    `json:"sel"`
		CheckedSet    []int  `json:"chk,omitempty"`
	}
	sb, _ := json.Marshal(statePayload{
		TabAnswered:   tabAnswered,
		SelectedIndex: p.SelectedIndex,
		CheckedSet:    p.CheckedSet,
	})
	ssum := sha256.Sum256(sb)
	p.StateHash = hex.EncodeToString(ssum[:])

	fsum := sha256.Sum256([]byte(p.ContentHash + ":" + p.StateHash))
	p.FullHash = hex.EncodeToString(fsum[:])
}

func splitSubagentRawSuffix(line string) (base, agent string, ok bool) {
	s := strings.TrimRight(line, " \t")
	if strings.TrimSpace(s) == "" {
		return "", "", false
	}
	idx := semSubagentSuffixRe.FindStringSubmatchIndex(s)
	if idx == nil {
		return s, "", false
	}
	base = strings.TrimRight(s[:idx[0]], " \t")
	agent = normMenuText(s[idx[2]:idx[3]])
	if strings.TrimSpace(base) == "" || agent == "" {
		return s, "", false
	}
	return base, agent, true
}

func splitSubagentHeaderSuffix(line string) (base, agent string, ok bool) {
	s := normMenuText(line)
	if s == "" {
		return "", "", false
	}
	idx := semSubagentSuffixRe.FindStringSubmatchIndex(s)
	if idx == nil {
		return s, "", false
	}
	base = strings.TrimSpace(s[:idx[0]])
	agent = strings.TrimSpace(s[idx[2]:idx[3]])
	if base == "" || agent == "" {
		return s, "", false
	}
	return base, agent, true
}

func filterPermNoteLines(lines []string) []string {
	var out []string
	inWarnBlock := false
	for _, l := range lines {
		if IsDashedRule(l) {
			inWarnBlock = false
			continue
		}
		trimmed := strings.TrimSpace(l)
		unbarred := strings.TrimSpace(semGutterRe.ReplaceAllString(l, ""))
		if trimmed == "" {
			inWarnBlock = false
			continue
		}
		if semPermNoteLineRe.MatchString(trimmed) || semPermNoteLineRe.MatchString(unbarred) {
			if strings.HasPrefix(strings.ToLower(unbarred), "claude code can") {
				inWarnBlock = true
			}
			continue
		}
		if inWarnBlock && semGutterRe.MatchString(l) {
			continue
		}
		inWarnBlock = false
		out = append(out, l)
	}
	return out
}

func extractPromptSubjectBody(rawSubj []string, dashIndices []int, subjLines []string, topClipped bool) (string, bool) {
	stripGutter := func(lines []string) []string {
		nonBlank := 0
		allGutter := true
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			nonBlank++
			if !semGutterRe.MatchString(l) {
				allGutter = false
				break
			}
		}
		out := make([]string, 0, len(lines))
		for _, l := range lines {
			if allGutter && nonBlank > 0 {
				l = semGutterRe.ReplaceAllString(l, "")
			}
			if t := normMenuText(l); t != "" {
				out = append(out, t)
			}
		}
		return out
	}

	if len(dashIndices) >= 2 {
		first := dashIndices[0]
		last := dashIndices[len(dashIndices)-1]
		var between []string
		for i := first + 1; i < last; i++ {
			if IsDashedRule(rawSubj[i]) {
				continue
			}
			between = append(between, rawSubj[i])
		}
		return strings.Join(stripGutter(between), "\n"), true
	}
	if topClipped && len(dashIndices) == 1 {
		var before []string
		for i := 0; i < dashIndices[0]; i++ {
			if IsDashedRule(rawSubj[i]) {
				continue
			}
			before = append(before, rawSubj[i])
		}
		return strings.Join(stripGutter(before), "\n"), true
	}

	return strings.Join(stripGutter(filterPermNoteLines(subjLines)), "\n"), false
}

func joinRawQuestionLines(lines []string) string {
	var out string
	for _, raw := range lines {
		part := strings.Trim(raw, " \t")
		if part == "" {
			continue
		}
		if out == "" {
			out = part
			continue
		}
		lastRune := []rune(out)[len([]rune(out))-1]
		firstRune := []rune(part)[0]
		if isCJK(lastRune) || isCJK(firstRune) {
			out += part
		} else {
			out += " " + part
		}
	}
	return out
}

// extractRawPromptSubjectBody extracts the permission prompt's subject body
// while preserving internal consecutive spaces, relative indentation, and real
// newlines byte-for-byte (stripping only uniform prompt box gutter/margin).
func extractRawPromptSubjectBody(rawSubj []string, dashIndices []int, topClipped bool) (string, bool) {
	dedent := func(lines []string) []string {
		nonBlank := 0
		allGutter := true
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			nonBlank++
			if !semGutterRe.MatchString(l) {
				allGutter = false
				break
			}
		}
		stripped := make([]string, 0, len(lines))
		for _, l := range lines {
			if allGutter && nonBlank > 0 {
				l = semGutterRe.ReplaceAllString(l, "")
			}
			l = strings.TrimRight(l, " \t")
			if strings.TrimSpace(l) == "" {
				continue
			}
			stripped = append(stripped, l)
		}
		if len(stripped) == 0 {
			return nil
		}
		minIndent := -1
		for _, l := range stripped {
			indent := 0
			for indent < len(l) && l[indent] == ' ' {
				indent++
			}
			if minIndent < 0 || indent < minIndent {
				minIndent = indent
			}
		}
		if minIndent > 0 {
			for i, l := range stripped {
				stripped[i] = l[minIndent:]
			}
		}
		return stripped
	}

	if len(dashIndices) >= 2 {
		first := dashIndices[0]
		last := dashIndices[len(dashIndices)-1]
		var between []string
		for i := first + 1; i < last; i++ {
			if IsDashedRule(rawSubj[i]) {
				continue
			}
			between = append(between, rawSubj[i])
		}
		return strings.Join(dedent(between), "\n"), true
	}
	if topClipped && len(dashIndices) == 1 {
		var before []string
		for i := 0; i < dashIndices[0]; i++ {
			if IsDashedRule(rawSubj[i]) {
				continue
			}
			before = append(before, rawSubj[i])
		}
		return strings.Join(dedent(before), "\n"), true
	}

	return strings.Join(dedent(filterPermNoteLines(rawSubj)), "\n"), false
}

// promptScreenCols is the terminal width as the prompt's rules show it (they
// run edge to edge); 0 when no rule is visible.
func promptScreenCols(lines []string) int {
	cols := 0
	for _, l := range lines {
		t := strings.TrimRight(l, " \t")
		if IsRuleLine(t) || IsDashedRule(t) {
			if w := devinDisplayWidth(t); w > cols {
				cols = w
			}
		}
	}
	return cols
}

func isOwnDraftCJK(r rune) bool {
	return (r >= 0x3000 && r <= 0x9FFF) || (r >= 0xFF00 && r <= 0xFFEF)
}

func joinOwnDraftRowsWithCols(rawRows []string, rawIndents []int, screenCols int) string {
	hasIndents := len(rawIndents) == len(rawRows)
	var rows []string
	var indents []int
	for i, raw := range rawRows {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		rows = append(rows, part)
		if hasIndents {
			indents = append(indents, rawIndents[i])
		}
	}
	if len(rows) == 0 {
		return ""
	}
	out := rows[0]
	for i := 0; i < len(rows)-1; i++ {
		prev := rows[i]
		next := rows[i+1]
		lastRune, _ := utf8.DecodeLastRuneInString(prev)
		firstRune, _ := utf8.DecodeRuneInString(next)
		bothCJK := isOwnDraftCJK(lastRune) && isOwnDraftCJK(firstRune)
		noSpace := false
		if bothCJK {
			noSpace = screenCols <= 0 || !hasIndents || indents[i]+wrapWidth(prev)+wrapWidth(string(firstRune)) > screenCols-4
		} else if screenCols > 0 && hasIndents {
			rw := indents[i] + wrapWidth(prev)
			avail := screenCols - indents[i]
			prevTok := prev
			if idx := strings.LastIndexFunc(prev, unicode.IsSpace); idx >= 0 {
				prevTok = prev[idx+1:]
			}
			nextTok := next
			if idx := strings.IndexFunc(next, unicode.IsSpace); idx >= 0 {
				nextTok = next[:idx]
			}
			if rw >= screenCols-2 && avail > 0 && wrapWidth(prevTok)+wrapWidth(nextTok) > avail {
				noSpace = true
			}
		}
		if noSpace {
			out += next
		} else {
			out += " " + next
		}
	}
	return out
}

func joinPromptOwnDraft(opt PromptOption, screenCols int) string {
	if len(opt.Rows) > 0 {
		return joinOwnDraftRowsWithCols(opt.Rows, opt.RowIndents, screenCols)
	}
	if strings.TrimSpace(opt.Description) != "" {
		return joinOwnDraftRowsWithCols([]string{opt.Label, opt.Description}, nil, screenCols)
	}
	return strings.TrimSpace(opt.Label)
}

func ownDraftLooksWrappedPromptOpt(opt PromptOption, screenCols int) bool {
	rawRows := opt.Rows
	if len(rawRows) == 0 {
		if strings.TrimSpace(opt.Description) != "" {
			rawRows = []string{opt.Label, opt.Description}
		} else {
			rawRows = []string{opt.Label}
		}
	}
	hasIndents := len(opt.RowIndents) == len(rawRows)
	var rows []string
	var indents []int
	for i, r := range rawRows {
		if t := strings.TrimSpace(r); t != "" {
			rows = append(rows, t)
			if hasIndents {
				indents = append(indents, opt.RowIndents[i])
			}
		}
	}
	if len(rows) <= 1 {
		return true
	}
	if semOwnTypeRe.MatchString(rows[0]) {
		return false
	}
	if hasIndents {
		for i := 1; i < len(indents); i++ {
			if indents[i] != indents[0] {
				return false
			}
		}
	}
	effCols := screenCols
	if effCols <= 0 && hasIndents {
		for i, r := range rows {
			if w := indents[i] + wrapWidth(r); w > effCols {
				effCols = w
			}
		}
	}
	if effCols <= 0 || !hasIndents {
		return true
	}
	for i := 0; i < len(rows)-1; i++ {
		next := rows[i+1]
		lastRune, _ := utf8.DecodeLastRuneInString(rows[i])
		firstRune, _ := utf8.DecodeRuneInString(next)
		isCjkJoin := isOwnDraftCJK(lastRune) || isOwnDraftCJK(firstRune)
		nextWord := string(firstRune)
		if !isCjkJoin {
			fields := strings.Fields(next)
			if len(fields) > 0 {
				nextWord = fields[0]
			}
		}
		rw := indents[i] + wrapWidth(rows[i])
		gap := 1
		if isCjkJoin {
			gap = 0
		}
		if rw+gap+wrapWidth(nextWord) < effCols-askWrapSlack {
			return false
		}
	}
	return true
}

const askWrapSlack = 3

// detectSemanticOwn identifies the free-text "Type something" row and any
// draft already typed into it from the screen structure alone, keeping exact
// parity with web/src/terminal/askScreen.ts detectScreenOwn.
func detectSemanticOwn(opts []PromptOption, blk promptMenuBlock, screenCols int, isNewAskTab bool) (int, string) {
	if blk.hasChatGap {
		return 0, ""
	}
	// Locate the last numbered non-Submit, non-"Chat about this" option.
	lastIdx := -1
	for i := len(opts) - 1; i >= 0; i-- {
		o := opts[i]
		if o.IsSubmit {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(o.Label), "Chat about this") && len(o.Rows) <= 1 && strings.TrimSpace(o.Description) == "" {
			continue
		}
		lastIdx = i
		break
	}
	if lastIdx < 0 {
		return 0, ""
	}
	last := opts[lastIdx]
	if last.Number < 2 {
		return 0, ""
	}
	isBare := len(last.Rows) <= 1 && strings.TrimSpace(last.Description) == ""
	// (1) Exact placeholder ("Type something." / "Type something else") with no description.
	if semOwnTypeRe.MatchString(strings.TrimSpace(last.Label)) && isBare {
		return last.Number, ""
	}
	// (2) Legacy layout: divider rule directly before numbered "Chat about this".
	if blk.hasChatRule && !blk.hasChatGap {
		draft := joinPromptOwnDraft(last, screenCols)
		if semOwnTypeRe.MatchString(draft) {
			draft = ""
		}
		return last.Number, draft
	}
	// (3) Footer shows "ctrl+g to edit in Vim" while cursor sits on the last numbered row.
	if blk.hasVimHint && last.Selected {
		draft := joinPromptOwnDraft(last, screenCols)
		if semOwnTypeRe.MatchString(draft) {
			draft = ""
		}
		return last.Number, draft
	}
	// (4) New-style (2.1.340+) multi-select: ticked checkbox row immediately
	// before "Submit"/"Next".
	if blk.hasCheckbox && blk.hasSubmitRow && isNewAskTab && last.Checkbox && last.Checked && (isBare || ownDraftLooksWrappedPromptOpt(last, screenCols)) {
		draft := joinPromptOwnDraft(last, screenCols)
		if semOwnTypeRe.MatchString(draft) {
			draft = ""
		}
		return last.Number, draft
	}
	return 0, ""
}

// IsSemanticCursorOnOwnRow reports whether sem is a Claude AskUserQuestion
// prompt whose cursor currently sits on the own-answer / draft row (safe to
// clear with Ctrl+U).
func IsSemanticCursorOnOwnRow(sem *PromptSemantic) bool {
	if sem == nil || sem.Kind != PromptKindClaudeAsk {
		return false
	}
	return isSemanticOwnOption(sem, sem.SelectedIndex)
}
