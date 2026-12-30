package convo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// AgyInstanceMatch is the resolved v2 synthetic call-ID binding result for an
// Antigravity CLI ToolConfirmationModel or AskQuestionModel dialog.
type AgyInstanceMatch struct {
	Status             InstanceStatus
	CallID             string // deterministic synthetic agy:<stepIndex>:<callIdx>:<toolName>:<hash16>
	ToolName           string
	Command            string
	CWD                string
	Description        string
	BypassSandbox      bool
	ToolInput          json.RawMessage
	ToolInputTruncated bool
	QuestionCur        int
	QuestionTotal      int
	Asks               []Ask
	Candidates         []AgyPendingCandidate
}

// AgyDialogMeta captures agy-specific dialog metadata parsed from the active
// screen region (after stripping ActiveItemsModel / status footer).
type AgyDialogMeta struct {
	ExpandedView    bool
	AmendActive     bool
	WriteInActive   bool
	EscDisabled     bool
	IsAskQuestion   bool
	IsPermission    bool
	PermCategory    string // "command" | "file_edit" | "file_access" | "url_access" | "tool_call" | "remote_debugging" | "generic" | ""
	QuestionCur     int
	QuestionTotal   int
	SecurityWarning string
}

var (
	agyExpandedTitleRe       = regexp.MustCompile(`(?i)\bExpanded Tool Permission Editor\b`)
	agyExpandedReqPermRe     = regexp.MustCompile(`(?i)\bRequested Permission \(Editable\):`)
	agyExpandedScrollCmdRe   = regexp.MustCompile(`(?i)\bscroll Full Command\b`)
	agyExpandedFullCmdLineRe = regexp.MustCompile(`(?i)\bFull Command:\s*\(\d+[–-]\d+\s+of\s+\d+\s+lines\)`)

	agyYourAnswerRe     = regexp.MustCompile(`(?i)^[\s│┃║|]*Your answer:(?:[ \t]*[│┃║])*[ \t]*$`)
	agyAmendInputLineRe = regexp.MustCompile(`^[\s│┃║|]*[>❯›](?:[ \t].*)?$`)
	agyEnterSubmitRe    = regexp.MustCompile(`(?i)\benter\s+(?:to\s+)?submit\b`)
	agyEnterConfirmRe   = regexp.MustCompile(`(?i)\benter\s+(?:to\s+)?confirm\b`)

	// Positive ToolConfirmationModel headers verified in agy 1.6.1.
	agyPermCmdHeaderRe         = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Run this command\?|Allow sandbox bypass for command execution\?|Allow administrator elevation\?)\s*$`)
	agyPermEditHeaderRe        = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Accept this file edit\?|Allow creation of this file\?)\s*$`)
	agyPermAccessHeaderRe      = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Allow access to this file\?|Allow external directory access\?)\s*$`)
	agyPermURLAccessHeaderRe   = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow access to this URL\?\s*$`)
	agyPermToolCallHeaderRe    = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow calling this tool\?\s*$`)
	agyPermRemoteDebugHeaderRe = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow remote debugging\?\s*$`)
	agyPermGenericHeaderRe     = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Grant requested permission\?|Requesting permission for:)\s*`)
	agyWorkspaceTrustHeaderRe  = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?(?:Do you trust the contents of this project\?|Do you trust the files in this folder\?)\s*$`)

	// SubagentDetailModel / Agent View markers verified in agy 1.6.1.
	agySubagentTrajectoryRe = regexp.MustCompile(`(?i)^Trajectory\s*[—–-]+\s*.+\(\s*\d+\s+steps?\s*\)\s*$`)
	agySubagentReadOnlyRe   = regexp.MustCompile(`(?i)\bRead-only trajectory view\b`)
	agySubagentBotsReturnRe = regexp.MustCompile(`(?i)\buse\s+/bots\s+to\s+return\b`)
	agySubagentViewingRe    = regexp.MustCompile(`(?i)^(?:[🔓⚠●◉▸►▶]\x{fe0f}?\s*)?Viewing subagent\b`)
	agyParentPromptLineRe   = regexp.MustCompile(`^>(?:[ \t].*)?$`)

	// Security warning cues rendered by ToolConfirmationModel.
	agySecSandboxBypassRe = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow sandbox bypass for command execution\?\s*$`)
	agySecSandboxSafeRe   = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Confirm the command is safe to run outside the sandbox\.?\s*$`)
	agySecOutsideWsRe     = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Reason:\s*outside workspace\b`)
	agySecAdminElevRe     = regexp.MustCompile(`(?i)^(?:[🔓⚠]\x{fe0f}?\s*)?Allow administrator elevation\?\s*$`)

	// Positive AskQuestionModel headers & cues verified in agy 1.6.1.
	agyQuestionFractionHeaderRe = regexp.MustCompile(`(?i)^[ \t]*(?:─+[ \t]+)?Question[ \t]+(\d+)\s*/\s*(\d+)(?:[ \t]+─+|[ \t]*:[ \t]*(.*))?[ \t]*$`)
	agyQuestionRuleHeaderRe     = regexp.MustCompile(`(?i)^[ \t]*(?:─+[ \t]+)?Question(?:[ \t]+─+|[ \t]*:.*)?[ \t]*$`)
	agyAskFooterCueRe           = regexp.MustCompile(`(?i)\b(?:space\s+(?:to\s+)?toggle|submit\s+all|esc\s+(?:to\s+)?(?:skip|later)|←\s*back|→\s*next)\b`)

	// Preview extraction helpers for ToolConfirmationModel subjects.
	agyPreviewPathLabelRe     = regexp.MustCompile(`(?i)^(?:Edit|New file|Create file|File|Directory|Dir|Folder|Path|Read|Write|Access)\s*:\s*(\S.*?)\s*$`)
	agyPreviewPathStatsTailRe = regexp.MustCompile(`\s+\+\d+(?:\s+-\d+)?\s*$`)
	agyPreviewFileStatLineRe  = regexp.MustCompile(`^(\S+?)\s+\+\d+(?:\s+-\d+)?$`)
	agyPreviewCmdLabelRe      = regexp.MustCompile(`(?i)^(?:Full command|Command|Requesting permission for)\s*:\s*(.*)$`)
	agyPreviewPathTokenRe     = regexp.MustCompile(`(?:^|[\s"'(\[])((?:\.{0,2}/|~/|[A-Za-z0-9_.-]+/)[A-Za-z0-9_./-]+|[A-Za-z0-9_-]+\.[A-Za-z0-9]{1,8})(?:$|[\s"')\],:;])`)
	agyPreviewURLRe           = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>]+`)
	agyPreviewToolLabelRe     = regexp.MustCompile(`(?i)^(?:Tool|MCP\s+tool|Function)\s*:\s*(\S.*?)\s*$`)
	agyPreviewServerLabelRe   = regexp.MustCompile(`(?i)^(?:Server|MCP\s+server)\s*:\s*(\S.*?)\s*$`)
	agyPreviewPortRe          = regexp.MustCompile(`(?i)(?::|\bport\s*[:=]?\s*)(\d{2,5})\b`)
	agyDiffNumLineRe          = regexp.MustCompile(`^\d+\s+[-+|│]`)
	agyDiffUnifiedLineRe      = regexp.MustCompile(`^(?:[-+](?:\s|$)|@@\s|diff --git\s|index [0-9a-f]+\.\.[0-9a-f]+|---\s|\+\+\+\s)`)
	agyCmdHintSkipRe          = regexp.MustCompile(`(?i)^(?:reason\s*:|warning\s*:|⚠️?|to make auto\b|open antigravity\b|confirm the command is safe\b)`)
	agyWriteInPromptPrefixRe  = regexp.MustCompile(`^[>❯›](?:[ \t]+|$)`)
	agyBrainUUIDRe            = regexp.MustCompile(`(?i)(?:^|/)brain/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:/|$)`)
	agyHeaderIconPrefixRe     = regexp.MustCompile(`^(?:[🔓⚠]\x{fe0f}?\s*)`)

	agySanitizeIDPartRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
)

func agyLeadSpaceCount(unboxed string) int {
	n := 0
	for _, r := range unboxed {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func agyTrailSpaceCount(unboxed string) int {
	n := 0
	runes := []rune(unboxed)
	for i := len(runes) - 1; i >= 0; i-- {
		if runes[i] == ' ' {
			n++
		} else if runes[i] == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func agyIsCenteredInBox(raw, unboxed string) bool {
	if unboxed == raw {
		return false
	}
	lead := agyLeadSpaceCount(unboxed)
	trail := agyTrailSpaceCount(unboxed)
	if lead < 2 || trail < 2 {
		return false
	}
	diff := lead - trail
	if diff < 0 {
		diff = -diff
	}
	return diff <= 2
}

// agyBoxPaddingAllowed reports whether a boxed line (unboxed != raw) has
// leading spaces consistent with dialog box inner padding (up to 3 spaces) or
// horizontal centering inside the box.
func agyBoxPaddingAllowed(raw, unboxed string) bool {
	lead := agyLeadSpaceCount(unboxed)
	if lead <= 1 {
		return true
	}
	if unboxed == raw {
		return false
	}
	if lead <= 3 {
		return true
	}
	return agyIsCenteredInBox(raw, unboxed)
}

// agyUniformBoxLeadSpaces returns the minimum leading space count across
// non-empty boxed content lines in rawLines (0 when no boxed lines are
// present), used to discount uniform inner box padding when checking relative
// indentation inside a bordered dialog.
func agyUniformBoxLeadSpaces(rawLines []string) int {
	minLead := -1
	for _, raw := range rawLines {
		unboxed := stripBoxBorders(raw)
		if unboxed == raw {
			continue
		}
		if strings.TrimSpace(unboxed) == "" || IsDecorativeLine(raw) || IsBoxLine(raw) {
			continue
		}
		lead := agyLeadSpaceCount(unboxed)
		if minLead < 0 || lead < minLead {
			minLead = lead
		}
	}
	if minLead < 0 {
		return 0
	}
	return minLead
}

func agyStripLeadSpaces(s string, maxSpaces int) string {
	if maxSpaces <= 0 {
		return s
	}
	rem := maxSpaces
	i := 0
	for i < len(s) && rem > 0 {
		if s[i] == ' ' {
			i++
			rem--
		} else if s[i] == '\t' && rem >= 2 {
			i++
			rem -= 2
		} else {
			break
		}
	}
	return s[i:]
}

func agyIsHeaderReflowCandidate(raw string) (string, bool) {
	if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
		return "", false
	}
	if menuNumberedRowRe.MatchString(raw) || menuSubmitRowRe.MatchString(raw) || agyYourAnswerRe.MatchString(raw) {
		return "", false
	}
	if IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) || IsStatusFooterLine(raw) {
		return "", false
	}
	unboxed := stripBoxBorders(raw)
	if !agyBoxPaddingAllowed(raw, unboxed) {
		return "", false
	}
	t := strings.TrimSpace(unboxed)
	if t == "" {
		return "", false
	}
	if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
		return "", false
	}
	if strings.HasPrefix(t, "> ") || t == ">" || strings.HasPrefix(t, "! ") || t == "!" ||
		strings.HasPrefix(t, "❯ ") || t == "❯" || strings.HasPrefix(t, "› ") || t == "›" {
		return "", false
	}
	return normMenuText(t), true
}

func agyMatchSingleHeaderText(s string) (cat, canonical string, ok bool) {
	t := normMenuText(s)
	if t == "" {
		return "", "", false
	}
	bare := strings.TrimSpace(agyHeaderIconPrefixRe.ReplaceAllString(t, ""))
	switch {
	case agyPermCmdHeaderRe.MatchString(t):
		return "command", bare, true
	case agyPermEditHeaderRe.MatchString(t):
		return "file_edit", bare, true
	case agyPermAccessHeaderRe.MatchString(t):
		return "file_access", bare, true
	case agyPermURLAccessHeaderRe.MatchString(t):
		return "url_access", bare, true
	case agyPermToolCallHeaderRe.MatchString(t):
		return "tool_call", bare, true
	case agyPermRemoteDebugHeaderRe.MatchString(t):
		return "remote_debugging", bare, true
	case agyWorkspaceTrustHeaderRe.MatchString(t):
		return "workspace_trust", bare, true
	case agyPermGenericHeaderRe.MatchString(t):
		return "generic", bare, true
	default:
		return "", "", false
	}
}

// MatchAgyDialogHeaderAt tests lines[i] (1 line) and lines[i..i+1] (2 lines
// joined via both soft space wrap " " and mid-word hard wrap "") against the
// finite catalog of agy 1.6.1 confirmation and workspace-trust headers without
// crossing numbered options, input rows, code fences, or turn boundaries.
func MatchAgyDialogHeaderAt(lines []string, i int) (cat, canonical string, span int, ok bool) {
	if i < 0 || i >= len(lines) {
		return "", "", 0, false
	}
	a, aOK := agyIsHeaderReflowCandidate(lines[i])
	if !aOK {
		return "", "", 0, false
	}
	if cat, canonical, ok := agyMatchSingleHeaderText(a); ok {
		return cat, canonical, 1, true
	}
	if i+1 < len(lines) {
		if b, bOK := agyIsHeaderReflowCandidate(lines[i+1]); bOK {
			// Do not merge with a line that is already a standalone header.
			if _, _, bIsHead := agyMatchSingleHeaderText(b); !bIsHead {
				if cat, canonical, ok := agyMatchSingleHeaderText(a + " " + b); ok {
					return cat, canonical, 2, true
				}
				if cat, canonical, ok := agyMatchSingleHeaderText(a + b); ok {
					return cat, canonical, 2, true
				}
			}
		}
	}
	return "", "", 0, false
}

func agyMatchSingleSecWarnText(s string) (string, bool) {
	t := normMenuText(s)
	if t == "" {
		return "", false
	}
	if agySecSandboxBypassRe.MatchString(t) || agySecSandboxSafeRe.MatchString(t) ||
		agySecOutsideWsRe.MatchString(t) || agySecAdminElevRe.MatchString(t) {
		return t, true
	}
	return "", false
}

func agyIsSecWarnReflowCandidate(raw string) (string, bool) {
	if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
		return "", false
	}
	if menuNumberedRowRe.MatchString(raw) || menuSubmitRowRe.MatchString(raw) || agyYourAnswerRe.MatchString(raw) {
		return "", false
	}
	if IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) || IsStatusFooterLine(raw) {
		return "", false
	}
	t := strings.TrimSpace(stripBoxBorders(raw))
	if t == "" {
		return "", false
	}
	if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
		return "", false
	}
	if strings.HasPrefix(t, "> ") || t == ">" || strings.HasPrefix(t, "! ") || t == "!" ||
		strings.HasPrefix(t, "❯ ") || t == "❯" || strings.HasPrefix(t, "› ") || t == "›" {
		return "", false
	}
	return normMenuText(t), true
}

func agyMatchSecWarnAt(lines []string, i int) (canonical string, span int, ok bool) {
	if i < 0 || i >= len(lines) {
		return "", 0, false
	}
	a, aOK := agyIsSecWarnReflowCandidate(lines[i])
	if !aOK {
		return "", 0, false
	}
	if m, ok := agyMatchSingleSecWarnText(a); ok {
		return m, 1, true
	}
	if i+1 < len(lines) {
		if b, bOK := agyIsSecWarnReflowCandidate(lines[i+1]); bOK {
			if _, bSelf := agyMatchSingleSecWarnText(b); !bSelf {
				if m, ok := agyMatchSingleSecWarnText(a + " " + b); ok {
					return m, 2, true
				}
				if m, ok := agyMatchSingleSecWarnText(a + b); ok {
					return m, 2, true
				}
			}
		}
	}
	return "", 0, false
}

func agyMatchSubagentCueText(s string) (isStrongFooter bool, isTrajectory bool) {
	t := normMenuText(s)
	if t == "" {
		return false, false
	}
	if agySubagentReadOnlyRe.MatchString(t) || agySubagentBotsReturnRe.MatchString(t) || agySubagentViewingRe.MatchString(t) {
		return true, false
	}
	if agySubagentTrajectoryRe.MatchString(t) {
		return false, true
	}
	return false, false
}

// agyHasParentReturnBoundaryAfter reports whether lines[afterIdx+1:] contains
// a complete parent-session PromptModel input box (top solid rule + col-0 ">"
// line that is not a numbered menu option + closing solid rule) proving a
// subagent view above afterIdx is historical scrollback rather than an active
// subagent view.
//
// ToolConfirmationModel headers, numbered menus, "Enter confirm" footers, and
// loose prose lines (e.g. "echo back to parent session") NEVER qualify because
// a subagent view itself can render command previews and approval menus.
func agyHasParentReturnBoundaryAfter(lines []string, afterIdx int) bool {
	if afterIdx+1 >= len(lines) {
		return false
	}
	for j := afterIdx + 1; j < len(lines); j++ {
		raw := lines[j]
		if IsSolidRuleLine(raw) {
			// Look for a complete PromptModel box: solid rule -> col-0 ">"
			// prompt (not a numbered choice row) -> closing solid rule within
			// a bounded vertical window.
			sawPrompt := false
			limit := j + 10
			if limit > len(lines) {
				limit = len(lines)
			}
			for k := j + 1; k < limit; k++ {
				lk := lines[k]
				if menuNumberedRowRe.MatchString(lk) {
					break
				}
				if IsSolidRuleLine(lk) {
					if sawPrompt {
						return true
					}
					break
				}
				if agyParentPromptLineRe.MatchString(lk) {
					sawPrompt = true
				}
			}
		}
	}
	return false
}

// IsAgySubagentOrAgentViewScreen reports whether the active bottom screen block
// is Antigravity CLI's read-only SubagentDetailModel / Agent View, anchored to
// the live bottom view so historical scrollback occurrences never lock out an
// active parent session dialog, while subagent-embedded approval menus MUST
// remain isolated from parent session call binding.
func IsAgySubagentOrAgentViewScreen(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end == 0 {
		return false
	}
	// Strip trailing ActiveItems / status lines before examining the active view.
	trimmed := trimAgyActiveItemsFooter(lines[:end])
	end = len(trimmed)
	for end > 0 && strings.TrimSpace(trimmed[end-1]) == "" {
		end--
	}
	if end == 0 {
		return false
	}

	// Scan the entire visible capture upward, deliberately scanning right
	// through any numbered approval menu or long trajectory trace (>50 lines)
	// to locate the bottom-most subagent view marker.
	start := 0
	subEnd := -1
	for i := end - 1; i >= start; i-- {
		raw := trimmed[i]
		t := normMenuText(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if strong, traj := agyMatchSubagentCueText(t); strong || traj {
			subEnd = i
			break
		}
		if i > start && !IsDecorativeLine(trimmed[i-1]) && !IsDecorativeLine(raw) &&
			!menuNumberedRowRe.MatchString(trimmed[i-1]) && !menuNumberedRowRe.MatchString(raw) &&
			!isMenuTurnBoundary(raw) {
			prev := normMenuText(stripBoxBorders(trimmed[i-1]))
			if prev != "" {
				if pStrong, pTraj := agyMatchSubagentCueText(prev); !pStrong && !pTraj {
					if strong, traj := agyMatchSubagentCueText(prev + " " + t); strong || traj {
						subEnd = i
						break
					}
					if strong, traj := agyMatchSubagentCueText(prev + t); strong || traj {
						subEnd = i
						break
					}
				}
			}
		}
	}
	if subEnd < 0 {
		return false
	}
	// Only treat the subagent marker as historical scrollback when a complete
	// parent-session PromptModel input box appears strictly below it.
	return !agyHasParentReturnBoundaryAfter(trimmed[:end], subEnd)
}

// IsAgyWorkspaceTrustDialog reports whether a ready Antigravity CLI dialog is
// WorkspaceTrustModel ("Do you trust the contents of this project?" / "Do you
// trust the files in this folder?"), including 36-48 col 2-line soft/hard
// wraps. WorkspaceTrustModel is a valid rendered dialog (Ready=true) but MUST
// never bind to a transcript tool call_id.
func IsAgyWorkspaceTrustDialog(rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	subj := agyMenuRawSubject(rd.Menu)
	if subj == "" {
		return false
	}
	lines := strings.Split(subj, "\n")
	lastCat := ""
	for i := 0; i < len(lines); i++ {
		if cat, _, span, ok := MatchAgyDialogHeaderAt(lines, i); ok {
			lastCat = cat
			if span > 1 {
				i += span - 1
			}
		}
	}
	return lastCat == "workspace_trust"
}

// IsAgyWorkspaceTrustScreen reports whether the active bottom dialog is
// Antigravity CLI's WorkspaceTrustModel ("Do you trust the contents of this
// project?" / "Do you trust the files in this folder?"), including 36-48 col
// 2-line soft/hard wraps, without triggering on historical scrollback.
func IsAgyWorkspaceTrustScreen(lines []string) bool {
	if len(lines) == 0 {
		return false
	}
	trimmed := trimAgyActiveItemsFooter(lines)
	end := len(trimmed)
	for end > 0 && strings.TrimSpace(trimmed[end-1]) == "" {
		end--
	}
	if end == 0 {
		return false
	}
	limit := end - 26
	if limit < 0 {
		limit = 0
	}
	trustIdx := -1
	trustSpan := 0
	for i := end - 1; i >= limit; i-- {
		raw := trimmed[i]
		if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
			break
		}
		if cat, _, span, ok := MatchAgyDialogHeaderAt(trimmed, i); ok {
			if cat == "workspace_trust" {
				trustIdx = i
				trustSpan = span
			}
			break
		}
	}
	if trustIdx < 0 {
		return false
	}
	// Ensure no active conversation output or tool confirmation follows below
	// the trust prompt (only options, short explanation, chrome, or footer).
	sawOptionOrFooter := false
	for j := trustIdx + trustSpan; j < end; j++ {
		raw := trimmed[j]
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" || IsDecorativeLine(raw) || IsBoxLine(raw) || IsRuleLine(raw) || IsScrollHint(raw) || IsStatusFooterLine(raw) {
			continue
		}
		if isMenuTurnBoundary(raw) || strings.HasPrefix(raw, "• ") || strings.HasPrefix(raw, "■ ") {
			return false
		}
		if menuNumberedRowRe.MatchString(raw) || menuCursorRowRe.MatchString(raw) || isAgyFooterLine(raw) || menuCursorFootRe.MatchString(raw) {
			sawOptionOrFooter = true
			continue
		}
		if sawOptionOrFooter && !strings.HasPrefix(raw, "  ") && !strings.HasPrefix(raw, "\t") {
			// Check for wrapped 2-line footer after options.
			if j+1 < end {
				a := strings.TrimSpace(stripBoxBorders(raw))
				b := strings.TrimSpace(stripBoxBorders(trimmed[j+1]))
				if isAgyFooterLine(a+" "+b) || isAgyFooterLine(a+b) {
					j++
					continue
				}
			}
			return false
		}
	}
	return true
}

func agyRawAndTrimmedLines(rawScreen string) (rawLines, trimmed []string) {
	plain := cleanMenuScreen(rawScreen)
	rawLines = strings.Split(strings.TrimRight(plain, "\n"), "\n")
	trimmed = trimAgyActiveItemsFooter(rawLines)
	return rawLines, trimmed
}

func agyHasExpandedView(lines []string) bool {
	start := len(lines) - 50
	if start < 0 {
		start = 0
	}
	sawFullCmd := false
	for i := start; i < len(lines); i++ {
		l := strings.TrimSpace(stripBoxBorders(lines[i]))
		if l == "" {
			continue
		}
		if agyExpandedTitleRe.MatchString(l) || agyExpandedReqPermRe.MatchString(l) || agyExpandedScrollCmdRe.MatchString(l) || agyExpandedFullCmdLineRe.MatchString(l) {
			return true
		}
		if strings.Contains(l, "Full Command:") {
			sawFullCmd = true
		}
		if sawFullCmd && regexp.MustCompile(`\(\d+[–-]\d+\s+of\s+\d+\s+lines\)`).MatchString(l) {
			return true
		}
	}
	return false
}

// isAgyFooterLine reports whether a single line at the bottom of an agy dialog
// is a recognized key-hint or file-edit Esc-disabled footer line (excluding
// numbered options, Submit rows, and input prompts).
func isAgyFooterLine(l string) bool {
	t := strings.TrimSpace(stripBoxBorders(l))
	if t == "" {
		return false
	}
	if menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || agyAmendInputLineRe.MatchString(l) {
		return false
	}
	if IsAgyEscDisabledFooter(t) {
		return true
	}
	return isStrictMenuKeyHintLine(l)
}

// agySplitTrailingFooter peels trailing blank lines, decorative rules, status
// lines, and genuine agy footer hint lines from the bottom of lines.
func agySplitTrailingFooter(lines []string) (bodyEnd int, footerLines []string, hasRealFooter bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	skipped := 0
	for end > 0 && skipped < 12 {
		l := lines[end-1]
		t := strings.TrimSpace(stripBoxBorders(l))
		if t == "" {
			end--
			skipped++
			continue
		}
		if menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || agyYourAnswerRe.MatchString(l) || agyAmendInputLineRe.MatchString(l) {
			break
		}
		if st, joined, ok := MatchWrappedAgyEscDisabledFooter(lines, end-1); ok {
			footerLines = append([]string{joined}, footerLines...)
			hasRealFooter = true
			span := end - st
			end = st
			skipped += span
			continue
		}
		if st, joined, ok := JoinWrappedAskKeyHint(lines, end-1); ok && st < end-1 {
			footerLines = append([]string{joined}, footerLines...)
			hasRealFooter = true
			span := end - st
			end = st
			skipped += span
			continue
		}
		if isAgyFooterLine(l) {
			footerLines = append([]string{t}, footerLines...)
			hasRealFooter = true
			end--
			skipped++
			continue
		}
		// Allow two-line wrapped key-hint footer (both word-wrapped " " and
		// mid-word hard-wrapped "" on narrow 36-48 col panes).
		if end >= 2 && !menuNumberedRowRe.MatchString(lines[end-2]) && !agyAmendInputLineRe.MatchString(lines[end-2]) && !agyYourAnswerRe.MatchString(lines[end-2]) {
			a := strings.TrimSpace(stripBoxBorders(lines[end-2]))
			if a != "" {
				if isAgyFooterLine(a + " " + t) {
					footerLines = append([]string{a + " " + t}, footerLines...)
					hasRealFooter = true
					end -= 2
					skipped += 2
					continue
				}
				if isAgyFooterLine(a + t) {
					footerLines = append([]string{a + t}, footerLines...)
					hasRealFooter = true
					end -= 2
					skipped += 2
					continue
				}
			}
		}
		if IsDecorativeLine(l) || IsStatusFooterLine(l) || IsScrollHint(l) {
			end--
			skipped++
			continue
		}
		break
	}
	return end, footerLines, hasRealFooter
}

// agyFindWriteInSection locates an active AskQuestionModel `Your answer:` edit
// block directly below the numbered options and above the trailing footer.
func agyFindWriteInSection(lines []string, bodyEnd int) (yaIdx int, ok bool) {
	if bodyEnd <= 1 {
		return -1, false
	}
	limit := bodyEnd - 14
	if limit < 0 {
		limit = 0
	}
	for i := bodyEnd - 1; i >= limit; i-- {
		l := lines[i]
		if agyYourAnswerRe.MatchString(l) {
			// Verify no numbered row or turn boundary appears below Your answer:,
			// and that a numbered menu exists directly above it.
			for j := i + 1; j < bodyEnd; j++ {
				if menuNumberedRowRe.MatchString(lines[j]) || isMenuTurnBoundary(lines[j]) {
					return -1, false
				}
			}
			// Find a numbered option row within 6 non-blank lines above yaIdx.
			seenNum := false
			nonBlank := 0
			for j := i - 1; j >= 0 && nonBlank < 6; j-- {
				t := strings.TrimSpace(stripBoxBorders(lines[j]))
				if t == "" || IsDecorativeLine(lines[j]) {
					continue
				}
				if menuNumberedRowRe.MatchString(lines[j]) || menuSubmitRowRe.MatchString(lines[j]) {
					seenNum = true
					break
				}
				nonBlank++
			}
			if seenNum {
				return i, true
			}
			return -1, false
		}
		if menuNumberedRowRe.MatchString(l) {
			break
		}
	}
	return -1, false
}

// agyHasAmendInputBelowOptions reports whether lines[:bodyEnd] shows a
// ToolConfirmationModel renderAmendInput prompt (`>` / `❯` / `›` box, even
// when empty) directly below a numbered choice block.
func agyHasAmendInputBelowOptions(lines []string, bodyEnd int) bool {
	if bodyEnd <= 1 {
		return false
	}
	limit := bodyEnd - 12
	if limit < 0 {
		limit = 0
	}
	sawPrompt := false
	for i := bodyEnd - 1; i >= limit; i-- {
		l := lines[i]
		if menuNumberedRowRe.MatchString(l) {
			return sawPrompt
		}
		if menuSubmitRowRe.MatchString(l) || agyYourAnswerRe.MatchString(l) {
			return false
		}
		if IsScrollHint(l) {
			continue
		}
		if agyAmendInputLineRe.MatchString(l) {
			sawPrompt = true
			continue
		}
		t := strings.TrimSpace(stripBoxBorders(l))
		if t == "" || IsDecorativeLine(l) {
			continue
		}
		// Allow wrapped continuation lines inside the amend EditArea below `> `.
		if sawPrompt {
			break
		}
	}
	return false
}

func agyMenuRawSubject(m *ParsedMenu) string {
	if m == nil {
		return ""
	}
	if m.agyRawSubject != "" {
		return m.agyRawSubject
	}
	return m.Subject
}

func agyClassifySubject(subject, footer string, menu *ParsedMenu, writeInActive bool) (isPerm bool, permCat string, isAsk bool, qCur, qTotal int) {
	lines := strings.Split(subject, "\n")
	hasQuestionRule := false
	specificCat := ""
	hasConflict := false
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if cat, _, span, ok := MatchAgyDialogHeaderAt(lines, i); ok && cat != "workspace_trust" {
			isPerm = true
			if cat == "generic" {
				if permCat == "" {
					permCat = "generic"
				}
			} else {
				if specificCat != "" && specificCat != cat {
					hasConflict = true
				}
				specificCat = cat
				permCat = cat
			}
			if span > 1 {
				i += span - 1
			}
			continue
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			c, err1 := strconv.Atoi(m[1])
			tot, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && c >= 1 && tot >= 1 && c <= tot && tot <= 20 {
				qCur, qTotal = c, tot
			}
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			hasQuestionRule = true
		}
	}
	if hasConflict {
		return true, "conflict", false, 0, 0
	}
	if isPerm {
		return true, permCat, false, 0, 0
	}
	hasWriteInOpt := false
	hasCheckbox := false
	hasSubmitRow := false
	if menu != nil {
		for _, o := range menu.Options {
			if o.Checkbox {
				hasCheckbox = true
			}
			if o.IsSubmit {
				hasSubmitRow = true
			}
			if isAgyWriteInLabel(o.Label) {
				hasWriteInOpt = true
			}
		}
	}
	hasAskFooter := agyAskFooterCueRe.MatchString(footer)
	if qTotal > 0 || writeInActive {
		return false, "", true, qCur, qTotal
	}
	if hasCheckbox && (hasSubmitRow || hasAskFooter || hasQuestionRule) {
		return false, "", true, qCur, qTotal
	}
	if hasQuestionRule && (hasWriteInOpt || hasCheckbox || hasSubmitRow || hasAskFooter || strings.Contains(strings.ToLower(footer), "enter select")) {
		return false, "", true, qCur, qTotal
	}
	if hasWriteInOpt && (hasAskFooter || strings.Contains(strings.ToLower(footer), "enter select")) {
		return false, "", true, qCur, qTotal
	}
	return false, "", false, 0, 0
}

func isAgyWriteInLabel(label string) bool {
	lbl := strings.TrimSpace(stripTargetNumberLabel(label))
	lbl = strings.TrimSpace(menuCheckboxRe.ReplaceAllString(lbl, ""))
	lbl = strings.TrimSuffix(lbl, "...")
	lbl = strings.TrimSuffix(lbl, "…")
	return strings.EqualFold(strings.TrimSpace(lbl), "Write-in")
}

// agyDialogSubjectSlice isolates the active ToolConfirmationModel or
// AskQuestionModel dialog body directly above lines[top].
//
// In agy 1.6.1, ToolConfirmationModel.View() renders a top divider rule, then
// the command/file preview, then optional "Reason: outside workspace", then the
// confirmation question ("Run this command?", "Accept this file edit?", etc.),
// and finally the numbered options. We therefore NEVER truncate at the
// confirmation question when a top divider/box exists OR when no preview lines
// appear below the question (preview is above it). Only for rule-less dialogs
// where preview lines sit below the confirmation header do we anchor the
// subject at that header so widened scrollback above a rule-less prompt does
// not pollute Subject.
func agyDialogSubjectSlice(lines []string, top int) (int, []string) {
	if top <= 0 || len(lines) == 0 {
		return 0, nil
	}
	if top > len(lines) {
		top = len(lines)
	}
	bound := 0
	hasRuleBound := false
	permHeadIdx := -1
	hasPreviewBelowHead := false
	boxDepth := 0
	seenContent := false
	for i := top - 1; i >= 0; i-- {
		l := lines[i]
		if IsBoxBotLine(l) {
			boxDepth++
			continue
		}
		if IsBoxTopLine(l) {
			if boxDepth > 0 {
				boxDepth--
				continue
			}
			bound = i
			hasRuleBound = true
			break
		}
		if boxDepth > 0 {
			continue
		}
		indented := strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "\t")
		if isMenuTurnBoundary(l) {
			if seenContent {
				bound = i + 1
				break
			}
			continue
		}
		unboxed := stripBoxBorders(l)
		unboxedTrim := strings.TrimSpace(unboxed)
		// Keep AskQuestion titled rules (e.g. "── Question ──" / "── Question 1/2 ──")
		// inside the active dialog subject.
		if agyQuestionRuleHeaderRe.MatchString(unboxedTrim) || agyQuestionFractionHeaderRe.MatchString(unboxedTrim) {
			seenContent = true
			continue
		}
		if !indented && (IsSolidRuleLine(l) || (unboxed != l && IsSolidRuleLine(unboxed))) {
			if seenContent {
				if isRuleInsideHeredoc(lines, i, top, 0) {
					continue
				}
				bound = i + 1
				hasRuleBound = true
				break
			}
			continue
		}
		if seenContent && !isAgyDiffBodyLine(l, unboxedTrim) &&
			(menuNumberedRowRe.MatchString(l) || menuSubmitRowRe.MatchString(l) || isAgyFooterLine(l) || IsAskKeyHintLine(unboxedTrim) || isCompleteMenuFooter(unboxedTrim)) {
			if !isRuleInsideHeredoc(lines, i, top, 0) {
				bound = i + 1
				break
			}
		}
		if unboxedTrim == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(unboxedTrim) {
			continue
		}
		clean := unboxedTrim
		if permHeadIdx < 0 && agyBoxPaddingAllowed(l, unboxed) && !isRuleInsideHeredoc(lines, i, top, 0) {
			if menuPromptHeaderRe.MatchString(clean) {
				permHeadIdx = i
				hasPreviewBelowHead = seenContent
				seenContent = true
				continue
			}
			if _, _, span, ok := MatchAgyDialogHeaderAt(lines[:top], i); ok && span >= 1 {
				permHeadIdx = i
				hasPreviewBelowHead = seenContent && span == 1
				seenContent = true
				continue
			}
		}
		if _, _, ok := agyMatchSecWarnAt(lines[:top], i); !ok {
			seenContent = true
		}
	}
	subjStart := bound
	if !hasRuleBound && permHeadIdx >= bound && hasPreviewBelowHead {
		subjStart = permHeadIdx
	}
	return bound, lines[subjStart:top]
}

// ExtractAgySecurityWarning extracts prominent ToolConfirmationModel security
// warnings (sandbox bypass, outside-workspace reason, admin elevation) from
// the active dialog region of rawScreen.
func ExtractAgySecurityWarning(rawScreen string) string {
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return ""
	}
	lines := trimmed
	var menu *ParsedMenu
	if len(trimmed) < len(rawLines) {
		if rd, definitive := checkAgyDialogReadyOnLines(trimmed); definitive {
			if rd.Ready && rd.Menu != nil {
				menu = rd.Menu
			}
		} else {
			lines = rawLines
			if rd2, _ := checkAgyDialogReadyOnLines(rawLines); rd2.Ready && rd2.Menu != nil {
				menu = rd2.Menu
			}
		}
	} else {
		lines = rawLines
		if rd2, _ := checkAgyDialogReadyOnLines(rawLines); rd2.Ready && rd2.Menu != nil {
			menu = rd2.Menu
		}
	}
	if len(lines) == 0 {
		return ""
	}
	start := len(lines) - 45
	if start < 0 {
		start = 0
	}
	// Narrow to the active dialog block above the bottom menu if a menu parses.
	if menu != nil && menu.MenuTop > 0 {
		floor, _ := agyDialogSubjectSlice(lines, menu.MenuTop)
		if floor > 0 || start == 0 {
			start = floor
		}
	}
	var out []string
	seen := make(map[string]struct{})
	add := func(s string) {
		s = normMenuText(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	for i := start; i < len(lines); i++ {
		if canonical, span, ok := agyMatchSecWarnAt(lines, i); ok {
			add(canonical)
			if span > 1 {
				i += span - 1
			}
		}
	}
	return strings.Join(out, "\n")
}

// ParseAgyDialogMeta inspects an Antigravity CLI screen capture (after
// stripping ActiveItemsModel / status footer) and returns structured dialog
// metadata including ExpandedView, AmendActive, WriteInActive, EscDisabled,
// permission/question classification, question progress, and security warnings.
func ParseAgyDialogMeta(rawScreen string) AgyDialogMeta {
	var meta AgyDialogMeta
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return meta
	}
	meta.SecurityWarning = ExtractAgySecurityWarning(rawScreen)
	rd := checkAgyDialogReady(rawScreen)
	switch rd.Reason {
	case "agy_expanded_view":
		meta.ExpandedView = true
		return meta
	case "agy_amend_active":
		meta.AmendActive = true
		return meta
	case "agy_subagent_view":
		return meta
	}
	meta.WriteInActive = rd.AgyWriteInActive
	if rd.Ready && rd.Menu != nil {
		if IsAgyWorkspaceTrustDialog(rd) {
			return meta
		}
		footer := rd.Menu.Footer
		if footer == "" {
			_, footerLines, _ := agySplitTrailingFooter(trimmed)
			if len(footerLines) == 0 {
				_, footerLines, _ = agySplitTrailingFooter(rawLines)
			}
			footer = strings.Join(footerLines, " · ")
		}
		rawSubj := agyMenuRawSubject(rd.Menu)
		if IsAgyEscDisabledFooter(footer) {
			meta.EscDisabled = true
		} else {
			subjLines := strings.Split(rawSubj, "\n")
			for i := 0; i < len(subjLines); i++ {
				if cat, canonical, _, ok := MatchAgyDialogHeaderAt(subjLines, i); ok && cat == "file_edit" && strings.EqualFold(canonical, "Accept this file edit?") {
					meta.EscDisabled = true
					break
				}
			}
		}
		isPerm, permCat, isAsk, qCur, qTotal := agyClassifySubject(rawSubj, footer, rd.Menu, meta.WriteInActive)
		meta.IsPermission = isPerm
		meta.PermCategory = permCat
		meta.IsAskQuestion = isAsk
		meta.QuestionCur = qCur
		meta.QuestionTotal = qTotal
	} else {
		tailStart := max(0, len(rawLines)-40)
		tailLines := rawLines[tailStart:]
		for i := 0; i < len(tailLines); i++ {
			if _, _, ok := MatchWrappedAgyEscDisabledFooter(tailLines, i); ok {
				meta.EscDisabled = true
				break
			}
			if cat, canonical, _, ok := MatchAgyDialogHeaderAt(tailLines, i); ok && cat == "file_edit" && strings.EqualFold(canonical, "Accept this file edit?") {
				meta.EscDisabled = true
				break
			}
		}
	}
	return meta
}

// agySubjectFromLines cleans an Antigravity dialog subject slice while
// preserving ASCII '|' (shell pipes) and CLI flags on command lines.
func agySubjectFromLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		clean := stripBoxBorders(l)
		clean = menuBlinkingMarkRe.ReplaceAllString(clean, "${1} ")
		t := strings.TrimSpace(clean)
		if t == "" {
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) || agyQuestionFractionHeaderRe.MatchString(t) {
			out = append(out, t)
			continue
		}
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || IsDecorativeLine(l) || IsBoxLine(l) || menuSpinnerLineRe.MatchString(t) {
			continue
		}
		// Only strip Unicode box-drawing chrome — NEVER trim ASCII '|' so
		// wrapped shell pipe commands (e.g. "echo ready |\n./deploy.sh") stay intact.
		if stripped := strings.Trim(t, " \t│┃║╭╮╰╯─━═┌┐└┘╔╗╚╝├┤┣┫╠╣"); stripped != "" {
			out = append(out, stripped)
		}
	}
	return strings.Join(out, "\n")
}

// parseAgyWriteInMenu parses the AskQuestionModel menu sitting above an active
// `Your answer:` block, returning a ParsedMenu with Kind == "agy_ask_writein"
// and OwnDraft populated with any visible draft lines typed below `Your answer:`.
func parseAgyWriteInMenu(lines []string, yaIdx, bodyEnd int, footerLines []string, hasRealFooter bool) (*ParsedMenu, bool) {
	if yaIdx <= 0 || !hasRealFooter {
		return nil, false
	}
	head := make([]string, 0, yaIdx+len(footerLines)+1)
	head = append(head, lines[:yaIdx]...)
	// Check whether any numbered row in the bottom block above yaIdx already
	// has a cursor marker; if EditArea took focus and no numbered row is marked,
	// mark the Write-in row (or last numbered row) so parseNumberedChoiceMenuAt
	// yields the enclosing AskQuestionModel options cleanly.
	hasCursor := false
	writeInRow := -1
	lastNumRow := -1
	for i := yaIdx - 1; i >= 0 && yaIdx-i <= 24; i-- {
		m := menuNumberedRowRe.FindStringSubmatch(lines[i])
		if m != nil {
			if lastNumRow < 0 {
				lastNumRow = i
			}
			if m[1] != "" {
				hasCursor = true
			}
			if writeInRow < 0 && isAgyWriteInLabel(m[3]) {
				writeInRow = i
			}
			continue
		}
		if lastNumRow >= 0 && (isMenuTurnBoundary(lines[i]) || IsUnindentedSolidPureRule(lines[i])) {
			break
		}
	}
	if !hasCursor {
		markIdx := writeInRow
		if markIdx < 0 {
			markIdx = lastNumRow
		}
		if markIdx >= 0 {
			l := head[markIdx]
			if strings.HasPrefix(l, "  ") {
				head[markIdx] = "› " + l[2:]
			} else {
				head[markIdx] = "› " + strings.TrimLeft(l, " \t")
			}
		}
	}
	head = append(head, "")
	head = append(head, footerLines...)
	m, ok := parseNumberedChoiceMenuAt(head, false, false, false, true, true)
	if !ok || m == nil {
		return nil, false
	}
	if m.MenuTop > 0 {
		_, subjSlice := agyDialogSubjectSlice(head, m.MenuTop)
		m.Subject = agySubjectFromLines(subjSlice)
		m.agyRawSubject = strings.Join(subjSlice, "\n")
	}
	m.Kind = "agy_ask_writein"
	if m.Footer == "" && len(footerLines) > 0 {
		m.Footer = strings.Join(footerLines, " · ")
	}
	if bodyEnd > len(lines) {
		bodyEnd = len(lines)
	}
	var draftLines []string
	for i := yaIdx + 1; i < bodyEnd; i++ {
		raw := lines[i]
		if IsDecorativeLine(raw) || IsBoxLine(raw) {
			continue
		}
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if len(draftLines) == 0 {
			t = strings.TrimSpace(agyWriteInPromptPrefixRe.ReplaceAllString(t, ""))
			if t == "" {
				continue
			}
		}
		draftLines = append(draftLines, t)
	}
	m.OwnDraft = strings.Join(draftLines, "\n")
	return m, true
}

// parseAgyChoiceMenu parses an Antigravity CLI approval, workspace-trust, or
// AskQuestion menu while failing closed on SubagentDetailModel, ExpandedView,
// and active ToolConfirmationModel Amend prompts, and preserving
// AskQuestionModel Write-in state as Kind="agy_ask_writein".
func parseAgyChoiceMenu(rawScreen string) (*ParsedMenu, bool) {
	rd := checkAgyDialogReady(rawScreen)
	if rd.Ready && rd.Menu != nil {
		return rd.Menu, true
	}
	return nil, false
}

func checkAgyDialogReadyOnLines(lines []string) (DialogReadiness, bool) {
	if len(lines) == 0 {
		return DialogReadiness{Ready: false, Reason: "empty_screen"}, false
	}
	if IsAgySubagentOrAgentViewScreen(lines) {
		return DialogReadiness{Ready: false, Reason: "agy_subagent_view"}, true
	}
	if agyHasExpandedView(lines) {
		return DialogReadiness{Ready: false, Reason: "agy_expanded_view"}, true
	}
	bodyEnd, footerLines, hasRealFooter := agySplitTrailingFooter(lines)
	footerJoined := strings.Join(footerLines, " · ")
	if yaIdx, ok := agyFindWriteInSection(lines, bodyEnd); ok {
		if !hasRealFooter {
			return DialogReadiness{Ready: false, Reason: "agy_missing_footer"}, false
		}
		m, mok := parseAgyWriteInMenu(lines, yaIdx, bodyEnd, footerLines, true)
		if !mok || m == nil {
			return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
		}
		isPerm, _, isAsk, _, _ := agyClassifySubject(agyMenuRawSubject(m), footerJoined, m, true)
		if isPerm || !isAsk {
			return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
		}
		return DialogReadiness{Ready: true, Menu: m, AgyWriteInActive: true}, true
	}
	if agyHasAmendInputBelowOptions(lines, bodyEnd) {
		return DialogReadiness{Ready: false, Reason: "agy_amend_active"}, true
	}
	m, ok := parseNumberedChoiceMenuAt(lines, false, false, false, true, true)
	if !ok || m == nil {
		if mc, cok := parseCursorChoiceMenu(lines); cok && mc != nil {
			m = mc
			ok = true
		}
	}
	if !ok || m == nil {
		if _, looseOK := parseNumberedChoiceMenuAt(lines, false, false, false, true, false); looseOK {
			return DialogReadiness{Ready: false, Reason: "agy_missing_footer"}, false
		}
		return DialogReadiness{Ready: false, Reason: "agy_dialog_not_ready"}, false
	}
	if m.MenuTop > 0 {
		_, subjSlice := agyDialogSubjectSlice(lines, m.MenuTop)
		m.Subject = agySubjectFromLines(subjSlice)
		m.agyRawSubject = strings.Join(subjSlice, "\n")
	}
	if m.Footer == "" && footerJoined != "" {
		m.Footer = footerJoined
	}
	isPerm, _, isAsk, _, _ := agyClassifySubject(agyMenuRawSubject(m), m.Footer, m, false)
	if isPerm && !isAsk && agyEnterSubmitRe.MatchString(m.Footer) && !agyEnterConfirmRe.MatchString(m.Footer) {
		return DialogReadiness{Ready: false, Reason: "agy_amend_active"}, true
	}
	return DialogReadiness{Ready: true, Menu: m}, true
}

func checkAgyDialogReady(rawScreen string) DialogReadiness {
	rawLines, trimmed := agyRawAndTrimmedLines(rawScreen)
	if len(rawLines) == 0 {
		return DialogReadiness{Ready: false, Reason: "empty_screen"}
	}
	if len(trimmed) < len(rawLines) {
		if rd, definitive := checkAgyDialogReadyOnLines(trimmed); definitive {
			return rd
		}
	}
	rd, _ := checkAgyDialogReadyOnLines(rawLines)
	return rd
}

func classifyAgyDialogKind(rd DialogReadiness) V2DialogKind {
	if !rd.Ready || rd.Menu == nil {
		return V2DialogUnknown
	}
	if IsAgyWorkspaceTrustDialog(rd) {
		return V2DialogNonTool
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	isPerm, _, isAsk, _, _ := agyClassifySubject(agyMenuRawSubject(rd.Menu), rd.Menu.Footer, rd.Menu, writeIn)
	if isPerm {
		return V2DialogPermission
	}
	if isAsk {
		return V2DialogQuestion
	}
	return V2DialogNonTool
}

func isAgyQuestionToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "ask_question", "askuserquestion":
		return true
	default:
		return false
	}
}

func isAgyCommandToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "run_command":
		return true
	default:
		return false
	}
}

func isAgyFileEditToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "edit", "write", "multiedit", "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content":
		return true
	default:
		return false
	}
}

func isAgyFileAccessToolName(toolName string) bool {
	if isAgyFileEditToolName(toolName) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "read", "read_file", "view_file", "view_file_outline", "view_code_item",
		"ls", "list_dir", "list_directory",
		"glob", "find_by_name",
		"grep", "grep_search", "code_search",
		"delete_file", "remove_file", "stat_file":
		return true
	default:
		return false
	}
}

func isAgyURLAccessToolName(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "webfetch", "read_url_content", "fetch_url", "web_fetch", "open_url", "browse_url", "http_get", "http_fetch", "get_url":
		return true
	default:
		return false
	}
}

func isAgyRemoteDebuggingToolName(toolName string) bool {
	low := strings.ToLower(strings.TrimSpace(toolName))
	if low == "" {
		return false
	}
	if strings.Contains(low, "remote_debug") || strings.Contains(low, "devtools") ||
		strings.Contains(low, "attach_browser") || strings.Contains(low, "browser_attach") ||
		strings.Contains(low, "browser_debug") || strings.Contains(low, "debug_browser") ||
		strings.Contains(low, "chrome_debug") || strings.Contains(low, "connect_cdp") ||
		strings.Contains(low, "cdp_") || strings.HasSuffix(low, "_cdp") || low == "cdp" {
		return true
	}
	return false
}

func isAgyToolCallToolName(toolName string) bool {
	low := strings.ToLower(strings.TrimSpace(toolName))
	if low == "" {
		return false
	}
	if low == "call_mcp_tool" || strings.HasPrefix(low, "mcp__") {
		return true
	}
	// Exclude built-in command, file, question, and URL tools from the generic
	// MCP/extension "Allow calling this tool?" class.
	if isAgyQuestionToolName(low) || isAgyCommandToolName(low) || isAgyFileEditToolName(low) || isAgyURLAccessToolName(low) || isAgyRemoteDebuggingToolName(low) {
		return false
	}
	switch low {
	case "read", "read_file", "view_file", "ls", "list_dir", "list_directory",
		"grep", "grep_search", "code_search", "glob", "find_by_name",
		"websearch", "search_web", "todowrite", "update_steps",
		"agent", "invoke_subagent", "sendmessage", "send_message",
		"croncreate", "schedule", "taskstop", "tasklist", "taskget",
		"manage_task", "manage_subagents", "listmcpresources", "readmcpresource",
		"list_resources", "read_resource":
		return false
	}
	return true
}

func isAgyStrictEvidenceCategory(permCat string) bool {
	switch permCat {
	case "url_access", "tool_call", "remote_debugging":
		return true
	default:
		return false
	}
}

// AgyToolCompatibleWithDialog reports whether an Antigravity CLI pending tool
// call name is compatible with the ready dialog currently rendered on screen.
func AgyToolCompatibleWithDialog(toolName string, rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if IsAgyWorkspaceTrustDialog(rd) {
		return false
	}
	name := strings.TrimSpace(toolName)
	if name == "" {
		return false
	}
	dk := classifyAgyDialogKind(rd)
	switch dk {
	case V2DialogQuestion:
		return isAgyQuestionToolName(name)
	case V2DialogPermission:
		if isAgyQuestionToolName(name) {
			return false
		}
		_, permCat, _, _, _ := agyClassifySubject(agyMenuRawSubject(rd.Menu), rd.Menu.Footer, rd.Menu, false)
		switch permCat {
		case "command":
			return isAgyCommandToolName(name)
		case "file_edit":
			return isAgyFileEditToolName(name)
		case "url_access":
			return isAgyURLAccessToolName(name)
		case "tool_call":
			return isAgyToolCallToolName(name)
		case "remote_debugging":
			return isAgyRemoteDebuggingToolName(name)
		case "file_access":
			return isAgyFileAccessToolName(name)
		case "generic", "":
			return true
		default:
			// Includes "conflict" and any unknown category -> fail closed.
			return false
		}
	default:
		return false
	}
}

func agyDialogStepKey(rd DialogReadiness) string {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return ""
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	_, _, _, qCur, qTotal := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, writeIn)
	var subjLines []string
	for _, raw := range strings.Split(rd.Menu.Subject, "\n") {
		t := collapseStepWhitespace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			if rest := collapseStepWhitespace(m[3]); rest != "" {
				subjLines = append(subjLines, rest)
			}
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			continue
		}
		subjLines = append(subjLines, t)
	}
	var b strings.Builder
	b.WriteString("agy_q")
	if qTotal > 0 {
		b.WriteString("|q=")
		b.WriteString(strconv.Itoa(qCur))
		b.WriteByte('/')
		b.WriteString(strconv.Itoa(qTotal))
	}
	if len(subjLines) > 0 {
		b.WriteByte('|')
		b.WriteString(strings.Join(subjLines, "\n"))
	}
	if writeIn {
		b.WriteString("|writein=1")
	} else {
		b.WriteString("|writein=0")
	}
	if isMultiSelectDialog(rd) {
		var cs []int
		for _, o := range rd.Menu.Options {
			if o.Checkbox && o.Checked {
				cs = append(cs, o.Number)
			}
		}
		slices.Sort(cs)
		b.WriteString("|checked=")
		for i, n := range cs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(n))
		}
	}
	if writeIn && rd.Menu != nil {
		b.WriteString("|draft=")
		b.WriteString(collapseStepWhitespace(rd.Menu.OwnDraft))
	}
	return b.String()
}

func isAgyIntermediateQuestionStep(rd DialogReadiness) bool {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return false
	}
	writeIn := rd.AgyWriteInActive || rd.Menu.Kind == "agy_ask_writein"
	_, _, _, qCur, qTotal := agyClassifySubject(rd.Menu.Subject, rd.Menu.Footer, rd.Menu, writeIn)
	return qCur >= 1 && qTotal > 1 && qCur < qTotal
}

func isAgyWriteInDigitAction(rd DialogReadiness, keys []string) bool {
	if !rd.Ready || rd.Menu == nil || classifyAgyDialogKind(rd) != V2DialogQuestion {
		return false
	}
	digit, ok := menuDigitKey(keys)
	if !ok {
		return false
	}
	for _, opt := range rd.Menu.Options {
		if opt.Number == digit {
			return isAgyWriteInLabel(opt.Label)
		}
	}
	return false
}

type agyTrackedCall struct {
	synthID            string
	stepIdx            int
	callIdx            int
	rawName            string
	toolName           string
	mcpServer          string
	mcpTool            string
	fileTarget         string
	cmd                string
	cwd                string
	rawArgs            json.RawMessage
	argsDigest         string
	description        string
	bypassSandbox      bool
	toolInput          json.RawMessage
	toolInputTruncated bool
	asks               []Ask
	complete           bool
}

func agyExtractCallTargets(tc agyToolCall, mappedName string) (mcpServer, mcpTool, fileTarget string) {
	var args map[string]any
	if len(tc.Args) == 0 || json.Unmarshal(tc.Args, &args) != nil || args == nil {
		return "", "", ""
	}
	str := func(keys ...string) string {
		return strings.TrimSpace(agyArgString(args, keys...))
	}
	if tc.Name == "call_mcp_tool" {
		return str("ServerName", "server_name"), str("ToolName", "tool_name"), ""
	}
	switch mappedName {
	case "Read", "Write", "Edit", "MultiEdit":
		return "", "", str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path")
	case "LS", "Grep", "Glob":
		return "", "", str("SearchPath", "search_path", "SearchDirectory", "DirectoryPath", "Directory", "directory", "Path", "path")
	}
	switch strings.ToLower(strings.TrimSpace(tc.Name)) {
	case "read_file", "view_file", "write_file", "write_to_file", "edit_file", "replace_file_content", "multi_replace_file_content":
		return "", "", str("Path", "TargetFile", "FilePath", "AbsolutePath", "file_path", "path")
	case "grep_search", "code_search", "grep", "find_by_name", "glob", "list_dir", "list_directory":
		return "", "", str("SearchPath", "search_path", "SearchDirectory", "DirectoryPath", "Directory", "directory", "Path", "path")
	}
	return "", "", ""
}

// AgyCallScope derives a canonical session scope string from sid / logPath so
// synthetic agy call IDs cannot replay across sessions sharing the same
// stepIndex, callIdx, and command text.
func AgyCallScope(sid, logPath string) string {
	s := strings.ToLower(strings.TrimSpace(sid))
	if s != "" && s != "none" {
		return s
	}
	lp := strings.TrimSpace(logPath)
	if lp == "" {
		return ""
	}
	if m := agyBrainUUIDRe.FindStringSubmatch(lp); m != nil {
		return strings.ToLower(m[1])
	}
	return lp
}

func agySynthesizeCallID(scope string, stepIdx, callIdx int, rawName, toolName, cmd string, asks []Ask, rawArgs json.RawMessage) string {
	cleanTool := agySanitizeIDPartRe.ReplaceAllString(strings.TrimSpace(toolName), "_")
	cleanTool = strings.Trim(cleanTool, "_")
	if cleanTool == "" {
		cleanTool = "tool"
	}
	if len(cleanTool) > 40 {
		cleanTool = cleanTool[:40]
	}
	payload := cmd
	if len(asks) > 0 {
		if b, err := json.Marshal(asks); err == nil {
			payload = string(b)
		}
	}
	rawCanon := strings.ToLower(strings.TrimSpace(rawName))
	if rawCanon == "" {
		rawCanon = strings.ToLower(cleanTool)
	}
	hashInput := rawCanon + "\x00" + payload
	if argsDigest := agyCanonicalArgsDigest(rawArgs); argsDigest != "" {
		hashInput += "\x00" + argsDigest
	}
	if sc := strings.TrimSpace(scope); sc != "" {
		hashInput = sc + "\x00" + hashInput
	}
	sum := sha256.Sum256([]byte(hashInput))
	hash16 := hex.EncodeToString(sum[:8])
	return fmt.Sprintf("agy:%d:%d:%s:%s", stepIdx, callIdx, cleanTool, hash16)
}

type agyTranscriptPendingState struct {
	pending                  []agyTrackedCall
	answered                 map[string]bool
	turnStepIdx              int
	turnCalls                []agyTrackedCall
	hadAmbiguousMultiGeneric bool
	sawMalBad                bool
}

// LatestAgyPlannerStepIndex returns the latest active PLANNER_RESPONSE
// step_index and its tool-call count from transcript_full.jsonl tail bytes.
// Returns (0, 0) when malformed, absent, or terminated by USER_INPUT / ERROR_MESSAGE.
func LatestAgyPlannerStepIndex(raw []byte) (stepIdx int, callCount int) {
	lines := bytes.Split(raw, []byte("\n"))
	sawPlanner := false
	for i, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r agyRow
		if json.Unmarshal(line, &r) != nil || r.Type == "" {
			if i == 0 && !sawPlanner {
				continue
			}
			if sawPlanner {
				return 0, 0
			}
			continue
		}
		switch r.Type {
		case "USER_INPUT":
			if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				continue
			}
			stepIdx, callCount = 0, 0
		case "ERROR_MESSAGE":
			stepIdx, callCount = 0, 0
		case "PLANNER_RESPONSE":
			sawPlanner = true
			if r.StepIndex > 0 && len(r.ToolCalls) > 0 {
				stepIdx = r.StepIndex
				callCount = len(r.ToolCalls)
			} else {
				stepIdx, callCount = 0, 0
			}
		}
	}
	return stepIdx, callCount
}

func parseAgyTranscriptPending(raw []byte, scope string) agyTranscriptPendingState {
	lines := bytes.Split(raw, []byte("\n"))
	var st agyTranscriptPendingState
	st.answered = make(map[string]bool)
	sawPlanner := false
	plannerOrdinal := 0

	for i, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r agyRow
		if json.Unmarshal(line, &r) != nil || r.Type == "" {
			if i == 0 && !sawPlanner {
				continue
			}
			if sawPlanner {
				st.pending = nil
				st.turnStepIdx = 0
				st.turnCalls = nil
				st.sawMalBad = true
				return st
			}
			continue
		}
		switch r.Type {
		case "USER_INPUT":
			if !strings.Contains(r.Content, "<USER_REQUEST>") && strings.Contains(r.Content, "<SYSTEM_MESSAGE>") {
				continue
			}
			for _, p := range st.pending {
				st.answered[p.synthID] = true
			}
			st.pending = nil
			st.turnStepIdx = 0
			st.turnCalls = nil
			st.hadAmbiguousMultiGeneric = false
		case "ERROR_MESSAGE":
			for _, p := range st.pending {
				st.answered[p.synthID] = true
			}
			st.pending = nil
			st.turnStepIdx = 0
			st.turnCalls = nil
			st.hadAmbiguousMultiGeneric = false
		case "PLANNER_RESPONSE":
			sawPlanner = true
			plannerOrdinal++
			stepIdx := r.StepIndex
			if stepIdx <= 0 {
				stepIdx = plannerOrdinal
			}
			st.pending = nil
			st.turnStepIdx = 0
			st.turnCalls = nil
			st.hadAmbiguousMultiGeneric = false
			if len(r.ToolCalls) > 0 {
				st.pending = make([]agyTrackedCall, 0, len(r.ToolCalls))
				for idx, tc := range r.ToolCalls {
					tn, cmd, cwd, asks, complete := agyExtractPendingCall(tc)
					mcpSrv, mcpTool, fileTarget := agyExtractCallTargets(tc, tn)
					toolInput, toolInputTruncated, bypassSandbox, desc := agyNormalizeStructuredToolInput(tc, tn, cmd, cwd)
					synthKey := tc.Name
					if mcpSrv != "" || mcpTool != "" {
						synthKey = tc.Name + "\x00" + mcpSrv + "\x00" + mcpTool
					}
					synthID := agySynthesizeCallID(scope, stepIdx, idx, synthKey, tn, cmd, asks, tc.Args)
					st.pending = append(st.pending, agyTrackedCall{
						synthID:            synthID,
						stepIdx:            stepIdx,
						callIdx:            idx,
						rawName:            tc.Name,
						toolName:           tn,
						mcpServer:          mcpSrv,
						mcpTool:            mcpTool,
						fileTarget:         fileTarget,
						cmd:                cmd,
						cwd:                cwd,
						rawArgs:            tc.Args,
						argsDigest:         agyCanonicalArgsDigest(tc.Args),
						description:        desc,
						bypassSandbox:      bypassSandbox,
						toolInput:          toolInput,
						toolInputTruncated: toolInputTruncated,
						asks:               asks,
						complete:           complete,
					})
				}
				if r.StepIndex > 0 {
					st.turnStepIdx = r.StepIndex
				}
				st.turnCalls = append([]agyTrackedCall(nil), st.pending...)
			}
		case "GENERIC":
			if len(st.pending) > 1 {
				body := agyStripTimestamps(r.Content)
				if named := agyErrorNamedTool(r, body); named != "" {
					matchIdx := -1
					matchCount := 0
					for idx := range st.pending {
						if st.pending[idx].rawName == named {
							matchIdx = idx
							matchCount++
						}
					}
					if matchCount == 1 && matchIdx >= 0 {
						st.answered[st.pending[matchIdx].synthID] = true
						st.pending = append(st.pending[:matchIdx], st.pending[matchIdx+1:]...)
						continue
					}
				}
				st.hadAmbiguousMultiGeneric = true
			}
			if len(st.pending) > 0 {
				st.answered[st.pending[0].synthID] = true
				st.pending = st.pending[1:]
			}
		}
	}
	return st
}

// applyAgyDBTurnSteps reconciles transcript pending state with authoritative
// read-only SQLite step_type=15 / step_type=132 rows for the latest turn.
// Returns a map from synthID -> DB status for matched calls (nil when unused).
func applyAgyDBTurnSteps(st *agyTranscriptPendingState, dbSteps *AgyDBTurnSteps) map[string]int {
	if st == nil || dbSteps == nil || st.sawMalBad || len(st.turnCalls) == 0 || st.turnStepIdx <= 0 || dbSteps.PlannerStepIdx != st.turnStepIdx {
		return nil
	}
	if len(dbSteps.ToolExecs) == 0 {
		return nil
	}
	usedExec := make([]bool, len(dbSteps.ToolExecs))
	matched := make([]bool, len(st.turnCalls))
	dbStatus := make(map[string]int, len(st.turnCalls))
	matchedCount := 0

	// Pass 1: native call_id match via step_type=15 f20.f7[callIdx].f1 == step_type=132 f5.f4.f1.
	if len(dbSteps.PlannerCalls) > 0 {
		for i, tc := range st.turnCalls {
			if tc.callIdx < 0 || tc.callIdx >= len(dbSteps.PlannerCalls) {
				continue
			}
			pcall := dbSteps.PlannerCalls[tc.callIdx]
			if pcall.CallID == "" {
				continue
			}
			if pcall.RawName != "" && pcall.RawName != tc.rawName {
				continue
			}
			for j, ex := range dbSteps.ToolExecs {
				if usedExec[j] || ex.CallID == "" {
					continue
				}
				if ex.CallID == pcall.CallID {
					usedExec[j] = true
					matched[i] = true
					dbStatus[tc.synthID] = ex.Status
					matchedCount++
					break
				}
			}
		}
	}

	// Pass 2: fallback exact (rawName, canonicalArgsDigest) in ordinal order.
	for i, tc := range st.turnCalls {
		if matched[i] || tc.rawName == "" || tc.argsDigest == "" {
			continue
		}
		for j, ex := range dbSteps.ToolExecs {
			if usedExec[j] {
				continue
			}
			if ex.RawName == tc.rawName && ex.ArgsDigest != "" && ex.ArgsDigest == tc.argsDigest {
				usedExec[j] = true
				matched[i] = true
				dbStatus[tc.synthID] = ex.Status
				matchedCount++
				break
			}
		}
	}

	if matchedCount == 0 {
		return nil
	}

	if matchedCount == len(st.turnCalls) {
		// All tool calls in the turn matched a DB step_type=132 row: DB step
		// status is authoritative over blind FIFO GENERIC consumption.
		st.hadAmbiguousMultiGeneric = false
		newPending := make([]agyTrackedCall, 0, len(st.turnCalls))
		for _, tc := range st.turnCalls {
			delete(st.answered, tc.synthID)
			if agyDBStepIsTerminal(dbStatus[tc.synthID]) {
				st.answered[tc.synthID] = true
			} else {
				newPending = append(newPending, tc)
			}
		}
		st.pending = newPending
		return dbStatus
	}

	// Partial match: positively mark any call with terminal DB status as answered
	// and remove it from st.pending.
	for _, tc := range st.turnCalls {
		if status, ok := dbStatus[tc.synthID]; ok && agyDBStepIsTerminal(status) {
			st.answered[tc.synthID] = true
		}
	}
	if len(st.pending) > 0 {
		kept := make([]agyTrackedCall, 0, len(st.pending))
		for _, tc := range st.pending {
			if !st.answered[tc.synthID] {
				kept = append(kept, tc)
			}
		}
		st.pending = kept
	}
	return dbStatus
}

func agyPendingCandidates(pending []agyTrackedCall) []AgyPendingCandidate {
	cands := make([]AgyPendingCandidate, 0, min(len(pending), maxAgyPendingCandidates))
	for _, tc := range pending {
		if len(cands) >= maxAgyPendingCandidates {
			break
		}
		if tc.toolName == "" {
			continue
		}
		cands = append(cands, AgyPendingCandidate{
			ToolName:      tc.toolName,
			Command:       tc.cmd,
			CWD:           tc.cwd,
			Description:   tc.description,
			BypassSandbox: tc.bypassSandbox,
		})
	}
	return cands
}

func agyStripPreviewEllipsis(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "...")
	s = strings.TrimSuffix(s, "…")
	return strings.TrimSpace(s)
}

func agyCompactAlphaNum(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '/' || r == '.' || r == '_' || r == '-' || r > 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func agyCompactCommand(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isAgyDiffBodyLine(raw, trimmed string) bool {
	if agyDiffNumLineRe.MatchString(trimmed) || agyDiffUnifiedLineRe.MatchString(trimmed) {
		return true
	}
	return false
}

func isAgyStatFilenameToken(p string) bool {
	if p == "" || strings.HasPrefix(p, "+") || strings.HasPrefix(p, "-") || strings.HasSuffix(p, ":") {
		return false
	}
	hasLetter := false
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r > 0x7f {
			hasLetter = true
		} else if (r >= '0' && r <= '9') || r == '/' || r == '.' || r == '_' || r == '-' || r == '~' {
			// valid filename / path character
		} else {
			return false
		}
	}
	if !hasLetter {
		return false
	}
	switch strings.ToLower(p) {
	case "total", "lines", "line", "changes", "change", "changed", "diff", "file", "files", "summary", "insertions", "deletions", "added", "removed":
		return false
	}
	return true
}

func agySubjectPreviewLines(subject string) (cmdLines, explicitPaths, loosePaths, questionLines []string, hasCmdLabel bool) {
	rawLines := strings.Split(subject, "\n")
	boxPad := agyUniformBoxLeadSpaces(rawLines)
	lineIsIndented := func(raw, unboxed string) bool {
		rel := unboxed
		if unboxed != raw {
			if agyIsCenteredInBox(raw, unboxed) {
				return false
			}
			rel = agyStripLeadSpaces(unboxed, boxPad)
		}
		return strings.HasPrefix(rel, "  ") || strings.HasPrefix(rel, "\t")
	}

	// Locate the first structural command label ("Requesting permission for:",
	// "Full command:", or "Command:"). When present, command preview lines MUST
	// only be collected from cmdLabelIdx onward so wrapped Reason:/Warning:
	// paragraphs above it never pollute cmdLines.
	cmdLabelIdx := -1
	hasPermCmdHeader := false
	hasPermFileHeader := false
	headerSkip := make([]bool, len(rawLines))
	for i := 0; i < len(rawLines); i++ {
		raw := rawLines[i]
		unboxed := stripBoxBorders(raw)
		t := strings.TrimSpace(unboxed)
		if t == "" || IsDecorativeLine(raw) {
			continue
		}
		isIndented := lineIsIndented(raw, unboxed)
		if !isIndented {
			if cat, _, span, ok := MatchAgyDialogHeaderAt(rawLines, i); ok {
				if cat == "command" {
					hasPermCmdHeader = true
				} else if cat == "file_edit" || cat == "file_access" {
					hasPermFileHeader = true
				}
				if cat != "generic" {
					for k := i; k < i+span && k < len(rawLines); k++ {
						headerSkip[k] = true
					}
				}
			}
			if _, span, ok := agyMatchSecWarnAt(rawLines, i); ok {
				for k := i; k < i+span && k < len(rawLines); k++ {
					headerSkip[k] = true
				}
			}
		}
		if !isIndented && cmdLabelIdx < 0 && agyPreviewCmdLabelRe.MatchString(t) {
			cmdLabelIdx = i
		}
	}
	hasCmdLabel = cmdLabelIdx >= 0
	isCmdDialog := hasPermCmdHeader || (cmdLabelIdx >= 0 && !hasPermFileHeader)

	inMetaParagraph := false
	inCmdSection := cmdLabelIdx < 0
	sawBlankInCmd := false
	for i, raw := range rawLines {
		unboxed := stripBoxBorders(raw)
		t := strings.TrimSpace(unboxed)
		if t == "" {
			inMetaParagraph = false
			if inCmdSection && len(cmdLines) > 0 {
				sawBlankInCmd = true
			}
			continue
		}
		if IsDecorativeLine(raw) {
			inMetaParagraph = false
			continue
		}
		if headerSkip[i] {
			inMetaParagraph = false
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			continue
		}
		isIndented := lineIsIndented(raw, unboxed)
		if isCmdDialog && cmdLabelIdx >= 0 && i > cmdLabelIdx && inCmdSection {
			if !isIndented && (agyPermCmdHeaderRe.MatchString(t) || agyPermGenericHeaderRe.MatchString(t) ||
				agyPermEditHeaderRe.MatchString(t) || agyPermAccessHeaderRe.MatchString(t) ||
				agyPermURLAccessHeaderRe.MatchString(t) || agyPermToolCallHeaderRe.MatchString(t) ||
				agyPermRemoteDebugHeaderRe.MatchString(t) ||
				agySecSandboxSafeRe.MatchString(t) || agySecOutsideWsRe.MatchString(t)) {
				inMetaParagraph = false
				inCmdSection = false
				continue
			}
			if sawBlankInCmd && !isIndented && agyCmdHintSkipRe.MatchString(t) {
				inCmdSection = false
				inMetaParagraph = true
				continue
			}
			sawBlankInCmd = false
			cmdLines = append(cmdLines, t)
			questionLines = append(questionLines, t)
			for _, pm := range agyPreviewPathTokenRe.FindAllStringSubmatch(t, -1) {
				if p := strings.TrimSpace(pm[1]); p != "" {
					loosePaths = append(loosePaths, p)
				}
			}
			continue
		}
		if agyPermCmdHeaderRe.MatchString(t) || agyPermEditHeaderRe.MatchString(t) || agyPermAccessHeaderRe.MatchString(t) ||
			agySecSandboxSafeRe.MatchString(t) || agySecOutsideWsRe.MatchString(t) {
			inMetaParagraph = false
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			continue
		}
		if m := agyQuestionFractionHeaderRe.FindStringSubmatch(t); m != nil {
			inMetaParagraph = false
			if rest := strings.TrimSpace(m[3]); rest != "" {
				questionLines = append(questionLines, rest)
			}
			continue
		}
		if agyQuestionRuleHeaderRe.MatchString(t) {
			inMetaParagraph = false
			continue
		}
		inCmdPreview := isCmdDialog && (cmdLabelIdx < 0 || (i > cmdLabelIdx && inCmdSection))
		if !inCmdPreview {
			if m := agyPreviewPathLabelRe.FindStringSubmatch(t); m != nil {
				inMetaParagraph = false
				p := strings.TrimSpace(agyPreviewPathStatsTailRe.ReplaceAllString(m[1], ""))
				if p != "" {
					explicitPaths = append(explicitPaths, p)
				}
				continue
			}
			if m := agyPreviewFileStatLineRe.FindStringSubmatch(t); m != nil {
				p := strings.TrimSpace(m[1])
				if isAgyStatFilenameToken(p) {
					inMetaParagraph = false
					explicitPaths = append(explicitPaths, p)
					continue
				}
			}
		}
		if !isIndented {
			if m := agyPreviewCmdLabelRe.FindStringSubmatch(t); m != nil {
				inMetaParagraph = false
				if i == cmdLabelIdx {
					inCmdSection = true
				}
				if rest := strings.TrimSpace(m[1]); rest != "" && inCmdSection {
					sawBlankInCmd = false
					cmdLines = append(cmdLines, rest)
				}
				continue
			}
		}
		if agyPermGenericHeaderRe.MatchString(t) {
			inMetaParagraph = false
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			continue
		}
		if !inCmdPreview && isAgyDiffBodyLine(raw, t) {
			inMetaParagraph = false
			continue
		}
		if agyCmdHintSkipRe.MatchString(t) && (!isCmdDialog || (!isIndented && (len(cmdLines) == 0 || sawBlankInCmd))) {
			if cmdLabelIdx >= 0 && i > cmdLabelIdx {
				inCmdSection = false
			}
			if !isIndented {
				inMetaParagraph = true
			}
			continue
		}
		if inMetaParagraph {
			if !isIndented {
				continue
			}
			inMetaParagraph = false
		}
		if inCmdSection {
			sawBlankInCmd = false
			cmdLines = append(cmdLines, t)
		}
		questionLines = append(questionLines, t)
		if cmdLabelIdx < 0 || inCmdSection {
			for _, pm := range agyPreviewPathTokenRe.FindAllStringSubmatch(t, -1) {
				if p := strings.TrimSpace(pm[1]); p != "" {
					loosePaths = append(loosePaths, p)
				}
			}
		}
	}
	return cmdLines, explicitPaths, loosePaths, questionLines, hasCmdLabel
}

func agyCommandMatchesScreenPreview(cmdLines []string, hasCmdLabel bool, rawSubject, candCmd string, strict bool) bool {
	ct := collapseStepWhitespace(candCmd)
	if ct == "" {
		return false
	}
	// !hasCmdLabel: command header scrolled off the top of a short viewport.
	// Concurrent multi-command disambiguation MUST fail closed before any
	// exact/suffix/substring comparison because the leading lines of a
	// multi-line command may have scrolled off, leaving a tail identical to a
	// sibling pending command.
	if strict && !hasCmdLabel {
		return false
	}
	cleaned := make([]string, 0, len(cmdLines))
	truncated := false
	for _, raw := range cmdLines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if t == "..." || t == "…" {
			truncated = true
			continue
		}
		t = strings.TrimSpace(strings.TrimPrefix(t, "$ "))
		if t == "" {
			continue
		}
		cleaned = append(cleaned, t)
	}
	if len(cleaned) == 0 {
		return !strict
	}
	joined := collapseStepWhitespace(strings.Join(cleaned, " "))
	if joined == "" {
		return !strict
	}
	if strings.HasSuffix(joined, "...") || strings.HasSuffix(joined, "…") {
		truncated = true
	}
	if strings.EqualFold(joined, ct) {
		return true
	}
	joinedComp := agyCompactCommand(joined)
	ctComp := agyCompactCommand(ct)
	if joinedComp != "" && joinedComp == ctComp {
		return true
	}
	sp := agyStripPreviewEllipsis(joined)
	spComp := agyCompactCommand(sp)
	if sp == "" || spComp == "" {
		return !strict
	}
	if hasCmdLabel {
		// "Requesting permission for:" / "Full command:" / "Command:" is visible
		// on screen, so the command did not scroll off the top: non-truncated
		// previews require exact match (already checked above); truncated
		// previews may ONLY prefix-match and NEVER arbitrary substring-match.
		if !truncated {
			return false
		}
		if strict && len([]rune(spComp)) < 6 {
			return false
		}
		return strings.HasPrefix(strings.ToLower(ct), strings.ToLower(sp)) || strings.HasPrefix(ctComp, spComp)
	}
	// !hasCmdLabel: command header scrolled off the top of a short viewport.
	// Concurrent multi-command disambiguation MUST fail closed because
	// distinguishing command binary/flags at the start may have scrolled off.
	if strict {
		return false
	}
	if len([]rune(spComp)) < 12 {
		return false
	}
	if !truncated {
		return strings.HasSuffix(ctComp, spComp)
	}
	return strings.Contains(ctComp, spComp)
}

func agyTextMatchesCandidatePreview(screenPreview, candText string, strict bool) bool {
	sp := agyStripPreviewEllipsis(collapseStepWhitespace(screenPreview))
	ct := collapseStepWhitespace(candText)
	if sp == "" {
		return !strict
	}
	if strict && len([]rune(sp)) < 3 {
		return false
	}
	if ct == "" {
		return false
	}
	spLow := strings.ToLower(sp)
	ctLow := strings.ToLower(ct)
	if strings.Contains(ctLow, spLow) || strings.Contains(spLow, ctLow) {
		return true
	}
	// Handle narrow-pane soft wrapping where whitespace may have been inserted
	// mid-token or dropped at a line break.
	spComp := agyCompactAlphaNum(sp)
	ctComp := agyCompactAlphaNum(ct)
	if len(spComp) >= 3 && (strings.Contains(ctComp, spComp) || strings.Contains(spComp, ctComp)) {
		return true
	}
	// Handle multi-line preview where only the first visible line(s) match a
	// truncated prefix of candText (full visible length, no 24-char cap).
	if len(spComp) >= 6 && len(ctComp) >= 6 && strings.HasPrefix(ctComp, spComp) {
		return true
	}
	return false
}

func agySinglePathMatchesCandidate(cp, rawHint string, strict bool) bool {
	rawTrim := strings.TrimSpace(rawHint)
	truncated := strings.HasSuffix(rawTrim, "...") || strings.HasSuffix(rawTrim, "…")
	h := normalizePatchMatchPath(agyStripPreviewEllipsis(rawTrim))
	if h == "" {
		return false
	}
	if patchPathMatchesScreenPath(cp, h) {
		return true
	}
	if strict {
		if truncated && len(h) >= 4 && (strings.HasPrefix(cp, h) || strings.HasSuffix(cp, h)) {
			return true
		}
		return false
	}
	cpBase := path.Base(cp)
	if strings.HasSuffix(cp, "/"+h) || cp == h || (cpBase != "" && h == cpBase) {
		return true
	}
	if truncated && (strings.HasPrefix(cp, h) || strings.HasSuffix(cp, h)) {
		return true
	}
	return false
}

func agyFilePathMatchesCandidate(explicitPaths, loosePaths []string, candPath string, strict bool) bool {
	cp := normalizePatchMatchPath(candPath)
	if len(explicitPaths) > 0 {
		if cp == "" {
			return false
		}
		matchedAny := false
		for _, rawHint := range explicitPaths {
			if strings.TrimSpace(rawHint) == "" {
				continue
			}
			if !agySinglePathMatchesCandidate(cp, rawHint, strict) {
				return false
			}
			matchedAny = true
		}
		return matchedAny
	}
	if cp == "" {
		return !strict
	}
	if len(loosePaths) == 0 {
		return !strict
	}
	for _, rawHint := range loosePaths {
		if agySinglePathMatchesCandidate(cp, rawHint, strict) {
			return true
		}
	}
	return false
}

func agyStripSubjectHeaders(subject string) []string {
	rawLines := strings.Split(subject, "\n")
	skip := make([]bool, len(rawLines))
	for i := 0; i < len(rawLines); i++ {
		if cat, _, span, ok := MatchAgyDialogHeaderAt(rawLines, i); ok && cat != "generic" {
			for k := i; k < i+span && k < len(rawLines); k++ {
				skip[k] = true
			}
		}
		if _, span, ok := agyMatchSecWarnAt(rawLines, i); ok {
			for k := i; k < i+span && k < len(rawLines); k++ {
				skip[k] = true
			}
		}
	}
	var out []string
	for i, raw := range rawLines {
		if skip[i] || IsDecorativeLine(raw) {
			continue
		}
		t := strings.TrimSpace(stripBoxBorders(raw))
		if t == "" {
			continue
		}
		out = append(out, t)
	}
	return out
}

type agyParsedURL struct {
	scheme          string // lowercased scheme ("http", "https", "ws", "wss") or ""
	hasScheme       bool
	host            string // lowercased hostname (IPv6 brackets stripped)
	port            string // effective port (explicit or 80/443 default when hasScheme)
	explicitPort    string // explicit port in raw input, if any
	path            string // case-sensitive EscapedPath ("" normalized to "/")
	hasExplicitPath bool   // true when non-empty path (including "/" after host) was present
	hadSlashAfter   bool   // true when "/" appeared after host[:port] in raw input
	rawQuery        string // case-sensitive RawQuery
	hasQuery        bool
	truncated       bool // true when input explicitly ended in "..." or "…"
}

var agyURLFieldPrefixRe = regexp.MustCompile(`(?i)^(?:url|uri|endpoint|target|address|host)\s*:\s*`)

func agyDefaultPortForScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http", "ws":
		return "80"
	case "https", "wss":
		return "443"
	default:
		return ""
	}
}

func agyIsValidBareHostname(h string) bool {
	if h == "" {
		return false
	}
	if h == "localhost" || h == "::1" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return true
	}
	if !strings.Contains(h, ".") {
		return false
	}
	hasAlpha := false
	labels := strings.Split(h, ".")
	for _, lbl := range labels {
		if lbl == "" || strings.HasPrefix(lbl, "-") || strings.HasSuffix(lbl, "-") {
			return false
		}
		for _, r := range lbl {
			if r >= 'a' && r <= 'z' {
				hasAlpha = true
			} else if (r >= '0' && r <= '9') || r == '-' {
				// ok
			} else {
				return false
			}
		}
	}
	return hasAlpha
}

func agyBalancedDelim(s string, open, close byte) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case open:
			depth++
		case close:
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func agyStripOuterURLWrappers(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Strip ONLY outer paired wrappers ("...", '...', `...`, (...), [...], <...>).
	// Never strip one-sided leading delimiters or trailing characters such as
	// ',', ';', '.', '!', '?', ')', ']', '>', '"', '\'', or '`' that may be part
	// of a distinct URL path or query string.
	for len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		switch {
		case (first == '"' && last == '"') ||
			(first == '\'' && last == '\'') ||
			(first == '`' && last == '`'):
			s = s[1 : len(s)-1]
		case first == '(' && last == ')' && agyBalancedDelim(s[1:len(s)-1], '(', ')'):
			s = s[1 : len(s)-1]
		case first == '[' && last == ']' && agyBalancedDelim(s[1:len(s)-1], '[', ']'):
			s = s[1 : len(s)-1]
		case first == '<' && last == '>' && agyBalancedDelim(s[1:len(s)-1], '<', '>'):
			s = s[1 : len(s)-1]
		default:
			return strings.TrimSpace(s)
		}
	}
	return strings.TrimSpace(s)
}

func agyParseStructuredURL(raw string, allowEllipsis bool) (agyParsedURL, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return agyParsedURL{}, false
	}
	if allowEllipsis {
		s = agyStripOuterURLWrappers(s)
		if s == "" {
			return agyParsedURL{}, false
		}
	}
	// Strip leading "URL:" / "Endpoint:" / "Target:" when glued to the token.
	if allowEllipsis {
		if loc := agyURLFieldPrefixRe.FindStringIndex(s); loc != nil {
			rest := agyStripOuterURLWrappers(s[loc[1]:])
			if rest != "" {
				s = rest
			}
		}
	}
	truncated := false
	if allowEllipsis {
		if strings.HasSuffix(s, "...") {
			if prefix := strings.TrimSuffix(s, "..."); utf8.RuneCountInString(prefix) >= 36 {
				truncated = true
				s = prefix
			}
		} else if strings.HasSuffix(s, "…") {
			if prefix := strings.TrimSuffix(s, "…"); utf8.RuneCountInString(prefix) >= 36 {
				truncated = true
				s = prefix
			}
		}
	}
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return agyParsedURL{}, false
	}
	hasScheme := strings.Contains(s, "://")
	parseInput := s
	if !hasScheme {
		// Reject filesystem paths and tokens starting with / or . or ~.
		if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
			return agyParsedURL{}, false
		}
		parseInput = "http://" + s
	}
	u, err := url.Parse(parseInput)
	if err != nil || u.Host == "" || u.User != nil {
		return agyParsedURL{}, false
	}
	scheme := ""
	if hasScheme {
		scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
		switch scheme {
		case "http", "https", "ws", "wss":
		default:
			return agyParsedURL{}, false
		}
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return agyParsedURL{}, false
	}
	if !hasScheme && !agyIsValidBareHostname(host) {
		return agyParsedURL{}, false
	}
	expPort := strings.TrimSpace(u.Port())
	if expPort != "" {
		if pn, perr := strconv.Atoi(expPort); perr != nil || pn <= 0 || pn > 65535 {
			return agyParsedURL{}, false
		}
	}
	effPort := expPort
	if effPort == "" && hasScheme {
		effPort = agyDefaultPortForScheme(scheme)
	}
	afterAuth := s
	if hasScheme {
		if idx := strings.Index(afterAuth, "://"); idx >= 0 {
			afterAuth = afterAuth[idx+3:]
		}
	}
	hadSlash := strings.Contains(afterAuth, "/")
	rawPath := u.EscapedPath()
	hasExplicitPath := rawPath != ""
	normPath := rawPath
	if normPath == "" {
		normPath = "/"
	}
	return agyParsedURL{
		scheme:          scheme,
		hasScheme:       hasScheme,
		host:            host,
		port:            effPort,
		explicitPort:    expPort,
		path:            normPath,
		hasExplicitPath: hasExplicitPath,
		hadSlashAfter:   hadSlash,
		rawQuery:        u.RawQuery,
		hasQuery:        u.ForceQuery || u.RawQuery != "",
		truncated:       truncated,
	}, true
}

func agyMatchStructuredURL(cand, scr agyParsedURL, allowBareHostPortOnly bool) bool {
	if scr.host != cand.host {
		return false
	}
	if scr.hasScheme && cand.hasScheme && scr.scheme != cand.scheme {
		return false
	}
	// Effective port comparison: default ports (80/443) normalize cleanly when
	// both sides have schemes, and explicit non-default ports are strictly enforced.
	switch {
	case scr.hasScheme && cand.hasScheme:
		if scr.port != cand.port {
			return false
		}
	case scr.explicitPort != "":
		if cand.port != "" {
			if scr.explicitPort != cand.port {
				return false
			}
		} else if cand.explicitPort != scr.explicitPort {
			return false
		}
	default:
		// Bare host preview without explicit port: candidate must NOT carry a
		// non-default explicit port.
		if cand.explicitPort != "" {
			defPort := agyDefaultPortForScheme(cand.scheme)
			if defPort == "" || cand.explicitPort != defPort {
				return false
			}
		}
	}

	// For remote_debugging, allow a bare "host:port" summary without scheme,
	// path, or query to match a candidate like "http://127.0.0.1:9222/json"
	// once exact host + port match is already verified above.
	if allowBareHostPortOnly && !scr.hasScheme && !scr.hasExplicitPath && !scr.hasQuery && scr.explicitPort != "" {
		return !scr.truncated
	}

	if !scr.truncated {
		if scr.path != cand.path {
			return false
		}
		if scr.hasQuery != cand.hasQuery || scr.rawQuery != cand.rawQuery {
			return false
		}
		return true
	}

	// Controlled narrow-pane ellipsis truncation: host + effective port MUST
	// already be complete and closed by "/" (never accept "https://example.org..."
	// which could have truncated "example.org.evil.com").
	if !scr.hadSlashAfter {
		return false
	}
	if scr.hasQuery {
		if scr.path != cand.path {
			return false
		}
		return cand.hasQuery && strings.HasPrefix(cand.rawQuery, scr.rawQuery)
	}
	return strings.HasPrefix(cand.path, scr.path)
}

func agyRejoinWrappedURLBodyLines(bodyLines []string) []string {
	var joined []string
	for _, l := range bodyLines {
		if len(joined) > 0 {
			prev := joined[len(joined)-1]
			isLabel := agyURLFieldPrefixRe.MatchString(l) || agyPreviewServerLabelRe.MatchString(l) || agyPreviewToolLabelRe.MatchString(l)
			if agyPreviewURLRe.MatchString(prev) && !strings.ContainsAny(l, " \t") && !isLabel &&
				(!strings.Contains(l, ":") || strings.HasPrefix(l, ":")) {
				joined[len(joined)-1] = prev + l
				continue
			}
		}
		joined = append(joined, l)
	}
	return joined
}

var agyAllowFetchingURLTitleRe = regexp.MustCompile("(?i)^(?:[🔓⚠]\\x{fe0f}?\\s*)?allow\\s+fetching\\s+[\"'`(\\[<]*(?:https?|wss?)://\\S+\\?$")

// agyExtractScreenURLs extracts all structured full URLs and bare host/endpoint
// tokens from screen body lines using strict whitespace/delimiter boundaries so
// "127.0.0.1:9222" can never substring-match "127.0.0.10:9222".
func agyExtractScreenURLs(bodyLines []string, requirePortForBare bool) (fullURLs, bareURLs []agyParsedURL) {
	joined := agyRejoinWrappedURLBodyLines(bodyLines)
	for _, line := range joined {
		trimmedLine := strings.TrimSpace(line)
		if agyAllowFetchingURLTitleRe.MatchString(trimmedLine) {
			trimmedLine = strings.TrimSuffix(trimmedLine, "?")
		}
		for _, field := range strings.Fields(trimmedLine) {
			u, ok := agyParseStructuredURL(field, true)
			if !ok {
				continue
			}
			if u.hasScheme {
				fullURLs = append(fullURLs, u)
			} else {
				if requirePortForBare && u.explicitPort == "" {
					continue
				}
				// Require either explicit port or explicit path (or bare domain token)
				// so prose words with trailing periods never parse as hosts.
				if u.explicitPort != "" || u.hasExplicitPath || strings.Contains(u.host, ".") {
					bareURLs = append(bareURLs, u)
				}
			}
		}
	}
	return fullURLs, bareURLs
}

// agyURLAccessMatchesPreview verifies positive structured URL evidence on
// screen for "Allow access to this URL?" dialogs: scheme, host, effective port,
// case-sensitive path, and visible query parameters are strictly compared.
// Missing, truncated-host, or contradictory URL previews fail closed even for a
// single pending candidate.
func agyURLAccessMatchesPreview(subject, candURL string) bool {
	cand, ok := agyParseStructuredURL(candURL, false)
	if !ok {
		return false
	}
	bodyLines := agyStripSubjectHeaders(subject)
	if len(bodyLines) == 0 {
		return false
	}
	fullURLs, bareURLs := agyExtractScreenURLs(bodyLines, false)
	if len(fullURLs) > 0 {
		for _, scr := range fullURLs {
			if !agyMatchStructuredURL(cand, scr, false) {
				return false
			}
		}
		return true
	}
	if len(bareURLs) == 0 {
		return false
	}
	for _, scr := range bareURLs {
		if !agyMatchStructuredURL(cand, scr, false) {
			return false
		}
	}
	return true
}

func agyCanonIdent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, "\"'`()[]<>,;:!?")
	return strings.TrimSpace(s)
}

// agyExactIdent preserves original case and leading/trailing underscores for
// MCP server and tool identifier binding (P0-3).
func agyExactIdent(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'`()[]<>,;:!?")
	return strings.TrimSpace(s)
}

func agyIsGenericMCPWrapper(name string) bool {
	switch agyCanonIdent(name) {
	case "call_mcp_tool", "callmcptool":
		return true
	default:
		return false
	}
}

func agyIsIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.'
}

// agyContainsWholeIdent reports whether ident appears as a complete, exact-case
// identifier token (preserving leading/trailing underscores and never matching
// as a prefix/substring of a longer identifier such as "notion-dev" or inside
// a composite "mcp__server__tool__suffix" token) inside text.
func agyContainsWholeIdent(text, ident string) bool {
	id := agyExactIdent(ident)
	if id == "" {
		return false
	}
	for off := 0; off < len(text); {
		idx := strings.Index(text[off:], id)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(id)
		leftOK := start == 0 || !agyIsIdentChar(text[start-1])
		rightOK := end == len(text) || !agyIsIdentChar(text[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

// agyExtractUnlabelledMCPTokens extracts all standalone "mcp__<server>__<tool>"
// identifier tokens from line, splitting at the first "__" after "mcp__" so
// the tool part preserves any remaining "__" segments (e.g. "search_pages__list").
func agyExtractUnlabelledMCPTokens(line string) [][2]string {
	var pairs [][2]string
	n := len(line)
	for i := 0; i < n; {
		if !agyIsIdentChar(line[i]) {
			i++
			continue
		}
		start := i
		for i < n && agyIsIdentChar(line[i]) {
			i++
		}
		tok := line[start:i]
		if !strings.HasPrefix(tok, "mcp__") {
			continue
		}
		rest := strings.TrimPrefix(tok, "mcp__")
		if idx := strings.Index(rest, "__"); idx > 0 && idx+2 < len(rest) {
			pairs = append(pairs, [2]string{rest[:idx], rest[idx+2:]})
		}
	}
	return pairs
}

func agySplitCompositeToolLabel(raw string) (srv, tool string) {
	s := agyExactIdent(raw)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "mcp__") {
		rest := strings.TrimPrefix(s, "mcp__")
		if idx := strings.Index(rest, "__"); idx > 0 {
			return rest[:idx], rest[idx+2:]
		}
		return "", rest
	}
	if idx := strings.IndexAny(s, "/:"); idx > 0 && idx+1 < len(s) {
		return agyExactIdent(s[:idx]), agyExactIdent(s[idx+1:])
	}
	return "", s
}

var agyCompositeToolTokenRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)[/:]([A-Za-z0-9_.-]+)$`)

// agyToolCallMatchesPreview verifies positive exact-case, underscore-preserving
// server and tool identifier evidence on screen for "Allow calling this tool?"
// dialogs.
//   - Server and tool names are matched strictly with original case, leading/
//     trailing underscores, and separators preserved ("notion/_search_pages" !=
//     "notion/search_pages", "Notion" != "notion", "Search_Pages" != "search_pages").
//   - Unlabelled "server/tool" pairs on screen MUST match as a single pair
//     (never allowing "notion/update_pages" + "Source: search_pages" to stitch
//     together "notion/search_pages").
//   - The generic wrapper name "call_mcp_tool" is NEVER accepted as positive
//     tool-target evidence.
func agyToolCallMatchesPreview(subject string, cand agyTrackedCall) bool {
	bodyLines := agyStripSubjectHeaders(subject)
	if len(bodyLines) == 0 {
		return false
	}
	var wantServer, wantTool string
	if cand.mcpServer != "" || cand.mcpTool != "" {
		wantServer = agyExactIdent(cand.mcpServer)
		wantTool = agyExactIdent(cand.mcpTool)
	} else {
		exactTool := agyExactIdent(cand.toolName)
		if strings.HasPrefix(exactTool, "mcp__") {
			rest := strings.TrimPrefix(exactTool, "mcp__")
			if idx := strings.Index(rest, "__"); idx > 0 {
				wantServer = rest[:idx]
				wantTool = rest[idx+2:]
			} else {
				wantTool = rest
			}
		} else if idx := strings.Index(exactTool, "/"); idx > 0 && idx+1 < len(exactTool) {
			wantServer = agyExactIdent(exactTool[:idx])
			wantTool = agyExactIdent(exactTool[idx+1:])
		} else {
			wantTool = exactTool
		}
	}
	wantRaw := agyExactIdent(cand.rawName)
	if wantTool == "" || agyIsGenericMCPWrapper(wantTool) {
		if wantRaw != "" && !agyIsGenericMCPWrapper(wantRaw) {
			wantTool = wantRaw
		} else {
			return false
		}
	}
	if len(wantTool) < 2 {
		return false
	}

	toolMatched := false
	serverMatched := wantServer == ""
	sawExplicitTool := false
	sawExplicitServer := false

	for _, l := range bodyLines {
		if m := agyPreviewServerLabelRe.FindStringSubmatch(l); m != nil {
			sawExplicitServer = true
			gotSrv := agyExactIdent(m[1])
			if wantServer != "" {
				if gotSrv != wantServer {
					return false
				}
				serverMatched = true
			} else if gotSrv == "" {
				return false
			}
		}
		if m := agyPreviewToolLabelRe.FindStringSubmatch(l); m != nil {
			sawExplicitTool = true
			gotSrv, gotTool := agySplitCompositeToolLabel(m[1])
			if gotTool == "" || agyIsGenericMCPWrapper(gotTool) {
				return false
			}
			if gotSrv != "" {
				if wantServer == "" || gotSrv != wantServer {
					return false
				}
				serverMatched = true
			}
			if gotTool == wantTool || (wantRaw != "" && !agyIsGenericMCPWrapper(wantRaw) && gotTool == wantRaw) {
				toolMatched = true
			} else {
				return false
			}
		}
	}

	// Enforce paired matching for any unlabelled "server/tool", "server:tool",
	// or "mcp__<server>__<tool>" composite tokens on non-label lines: a
	// mismatched pair rejects immediately, and presence of any unlabelled
	// composite pair forbids falling back to whole-body scattered-word stitching.
	sawCompositePair := false
	fullBody := strings.Join(bodyLines, "\n")
	matchWantTool := func(tTok string) bool {
		return tTok == wantTool || (wantRaw != "" && !agyIsGenericMCPWrapper(wantRaw) && tTok == wantRaw)
	}
	checkCompositePair := func(sTok, tTok string) bool {
		if sTok == "" || tTok == "" {
			return true
		}
		sawCompositePair = true
		if wantServer != "" {
			if sTok != wantServer || !matchWantTool(tTok) {
				return false
			}
			serverMatched = true
			toolMatched = true
			return true
		}
		if !matchWantTool(tTok) {
			return false
		}
		toolMatched = true
		return true
	}

	for _, l := range bodyLines {
		if agyPreviewServerLabelRe.MatchString(l) || agyPreviewToolLabelRe.MatchString(l) {
			continue
		}
		for _, field := range strings.Fields(l) {
			mcpPairs := agyExtractUnlabelledMCPTokens(field)
			if len(mcpPairs) > 0 {
				for _, pair := range mcpPairs {
					if !checkCompositePair(pair[0], pair[1]) {
						return false
					}
				}
				continue
			}
			if strings.Contains(field, "://") {
				continue
			}
			tok := agyExactIdent(field)
			if m := agyCompositeToolTokenRe.FindStringSubmatch(tok); m != nil {
				sTok := agyExactIdent(m[1])
				tTok := agyExactIdent(m[2])
				if !checkCompositePair(sTok, tTok) {
					return false
				}
			}
		}
	}

	if sawCompositePair {
		return toolMatched && serverMatched
	}
	if !sawExplicitTool && !toolMatched {
		if agyContainsWholeIdent(fullBody, wantTool) {
			toolMatched = true
		} else if wantRaw != "" && !agyIsGenericMCPWrapper(wantRaw) && agyContainsWholeIdent(fullBody, wantRaw) {
			toolMatched = true
		}
	}
	if !sawExplicitServer && !serverMatched && wantServer != "" {
		if agyContainsWholeIdent(fullBody, wantServer) {
			serverMatched = true
		}
	}
	return toolMatched && serverMatched
}

// agyRemoteDebuggingMatchesPreview verifies positive structured endpoint/port
// evidence on screen for "Allow remote debugging?" dialogs. Bare endpoints such
// as "127.0.0.1:9222" are parsed with strict token boundaries so
// "127.0.0.10:9222" is strictly rejected.
func agyRemoteDebuggingMatchesPreview(subject string, cand agyTrackedCall) bool {
	bodyLines := agyStripSubjectHeaders(subject)
	if len(bodyLines) == 0 {
		return false
	}
	fullText := strings.Join(bodyLines, "\n")

	// Extract expected ports from candidate command.
	candPorts := map[string]bool{}
	for _, m := range agyPreviewPortRe.FindAllStringSubmatch(cand.cmd, -1) {
		candPorts[m[1]] = true
	}
	screenPorts := map[string]bool{}
	for _, m := range agyPreviewPortRe.FindAllStringSubmatch(fullText, -1) {
		screenPorts[m[1]] = true
	}
	if len(candPorts) > 0 && len(screenPorts) > 0 {
		for sp := range screenPorts {
			if !candPorts[sp] {
				return false
			}
		}
	}

	// If candidate specifies a structured URL or host:port endpoint, require
	// exact structured endpoint match (no substring matching on host/IP!).
	if candURL, ok := agyParseStructuredURL(cand.cmd, false); ok {
		fullURLs, bareURLs := agyExtractScreenURLs(bodyLines, true)
		allEndpoints := make([]agyParsedURL, 0, len(fullURLs)+len(bareURLs))
		allEndpoints = append(allEndpoints, fullURLs...)
		allEndpoints = append(allEndpoints, bareURLs...)
		if len(allEndpoints) == 0 {
			return false
		}
		for _, scr := range allEndpoints {
			if !agyMatchStructuredURL(candURL, scr, true) {
				return false
			}
		}
		return true
	}

	if len(candPorts) > 0 {
		for cp := range candPorts {
			if screenPorts[cp] {
				return true
			}
		}
		return false
	}
	// Fallback when candidate has a non-URL target string (must match positively).
	if strings.TrimSpace(cand.cmd) != "" && agyTextMatchesCandidatePreview(strings.Join(bodyLines, " "), cand.cmd, true) {
		return true
	}
	return false
}

func agyFileCandidatePaths(cand agyTrackedCall) []string {
	if p := strings.TrimSpace(cand.fileTarget); p != "" {
		return []string{p}
	}
	if isAgyFileAccessToolName(cand.toolName) {
		return nil
	}
	if p := strings.TrimSpace(cand.cmd); p != "" {
		return []string{p}
	}
	return nil
}

// agyCallMatchesScreenPreview checks whether cand is consistent with the
// visible dialog preview on rd. When strict is true (multi-pending
// disambiguation or strict-evidence permission categories), a concrete,
// non-empty positive preview match is required.
func agyCallMatchesScreenPreview(cand agyTrackedCall, rd DialogReadiness, strict bool) bool {
	if !rd.Ready || rd.Menu == nil {
		return false
	}
	if IsAgyWorkspaceTrustDialog(rd) {
		return false
	}
	subj := agyMenuRawSubject(rd.Menu)
	_, permCat, _, qCur, qTotal := agyClassifySubject(subj, rd.Menu.Footer, rd.Menu, rd.AgyWriteInActive)
	switch permCat {
	case "conflict":
		return false
	case "url_access":
		return agyURLAccessMatchesPreview(subj, cand.cmd)
	case "tool_call":
		return agyToolCallMatchesPreview(subj, cand)
	case "remote_debugging":
		return agyRemoteDebuggingMatchesPreview(subj, cand)
	}
	cmdLines, explicitPaths, loosePaths, qLines, hasCmdLabel := agySubjectPreviewLines(subj)
	switch {
	case isAgyQuestionToolName(cand.toolName):
		if len(cand.asks) > 0 {
			if qTotal > 0 && qTotal != len(cand.asks) {
				return false
			}
			if qCur > len(cand.asks) {
				return false
			}
			if qCur >= 1 && qCur <= len(cand.asks) {
				qPreview := strings.Join(qLines, " ")
				if strings.TrimSpace(qPreview) == "" {
					return !strict
				}
				targetQ := cand.asks[qCur-1].Question
				if agyTextMatchesCandidatePreview(qPreview, targetQ, strict) {
					return true
				}
				for _, ql := range qLines {
					if len([]rune(strings.TrimSpace(ql))) >= 4 && agyTextMatchesCandidatePreview(ql, targetQ, strict) {
						return true
					}
				}
				return false
			}
		}
		qPreview := strings.Join(qLines, " ")
		if strings.TrimSpace(qPreview) == "" {
			return !strict
		}
		for _, a := range cand.asks {
			if agyTextMatchesCandidatePreview(qPreview, a.Question, strict) {
				return true
			}
			// Also check individual lines when a header/description precedes the question.
			for _, ql := range qLines {
				if len([]rune(strings.TrimSpace(ql))) >= 4 && agyTextMatchesCandidatePreview(ql, a.Question, strict) {
					return true
				}
			}
		}
		if len(cand.asks) == 0 && cand.cmd != "" {
			return agyTextMatchesCandidatePreview(qPreview, cand.cmd, strict)
		}
		return false

	case isAgyCommandToolName(cand.toolName):
		// If the screen shows explicit File:/Directory:/Path: lines with no
		// command preview lines, NEVER pass via empty-preview !strict fallback.
		if len(explicitPaths) > 0 && len(cmdLines) == 0 {
			return false
		}
		return agyCommandMatchesScreenPreview(cmdLines, hasCmdLabel, rd.Menu.Subject, cand.cmd, strict)

	case isAgyFileAccessToolName(cand.toolName):
		candPaths := agyFileCandidatePaths(cand)
		if len(explicitPaths) > 0 {
			if len(candPaths) == 0 {
				return false
			}
			for _, cp := range candPaths {
				if agyFilePathMatchesCandidate(explicitPaths, nil, cp, strict) {
					return true
				}
			}
			return false
		}
		if len(loosePaths) > 0 {
			for _, cp := range candPaths {
				if agyFilePathMatchesCandidate(nil, loosePaths, cp, strict) {
					return true
				}
			}
			return false
		}
		if len(cmdLines) > 0 {
			for _, cp := range candPaths {
				if agyTextMatchesCandidatePreview(strings.Join(cmdLines, " "), cp, strict) {
					return true
				}
			}
			return false
		}
		return !strict

	default:
		if len(explicitPaths) > 0 {
			candPaths := agyFileCandidatePaths(cand)
			if len(candPaths) == 0 {
				return false
			}
			for _, cp := range candPaths {
				if agyFilePathMatchesCandidate(explicitPaths, nil, cp, strict) {
					return true
				}
			}
			return false
		}
		if len(cmdLines) == 0 {
			return !strict
		}
		joined := strings.Join(cmdLines, " ")
		if agyTextMatchesCandidatePreview(joined, cand.cmd, strict) || agyTextMatchesCandidatePreview(joined, cand.toolName, strict) || agyTextMatchesCandidatePreview(joined, cand.rawName, strict) {
			return true
		}
		return false
	}
}

// ResolveAgyCallV2 resolves a deterministic synthetic V2 call_id for a ready
// Antigravity CLI dialog from transcript_full.jsonl tail bytes without session
// scoping (retained for pure unit tests).
func ResolveAgyCallV2(raw []byte, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return ResolveAgyCallV2Scoped(raw, "", rawScreen)
}

func agyMatchFromTrackedCall(cand agyTrackedCall, candidates []AgyPendingCandidate, isAsk bool, qCur, qTotal int) AgyInstanceMatch {
	m := AgyInstanceMatch{
		Status:             InstanceOK,
		CallID:             cand.synthID,
		ToolName:           cand.toolName,
		Command:            cand.cmd,
		CWD:                cand.cwd,
		Description:        cand.description,
		BypassSandbox:      cand.bypassSandbox,
		ToolInput:          cand.toolInput,
		ToolInputTruncated: cand.toolInputTruncated,
		Asks:               cand.asks,
		Candidates:         candidates,
	}
	if isAsk || isAgyQuestionToolName(cand.toolName) {
		if len(cand.asks) == 1 && qCur == 0 && qTotal == 0 {
			qCur, qTotal = 1, 1
		}
		m.QuestionCur = qCur
		m.QuestionTotal = qTotal
	}
	return m
}

// ResolveAgyCallV2Scoped resolves a deterministic session-scoped synthetic V2
// call_id for a ready Antigravity CLI dialog from transcript_full.jsonl tail bytes.
func ResolveAgyCallV2Scoped(raw []byte, scope, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return ResolveAgyCallV2WithDB(raw, scope, rawScreen, nil)
}

// ResolveAgyCallV2WithDB resolves a deterministic session-scoped synthetic V2
// call_id for a ready Antigravity CLI dialog, optionally consulting read-only
// SQLite step_type=15 / step_type=132 rows to disambiguate concurrent multi-call
// turns and out-of-order completions.
//
// Fail-closed contract:
//   - Non-ready dialog, WorkspaceTrustModel, or non-tool dialog -> InstanceNotFound.
//   - Malformed JSONL after PLANNER_RESPONSE -> InstanceNotFound.
//   - Single pending call: must be complete, compatible with dialog kind/category,
//     and non-contradicting with any visible screen preview (and for url_access /
//     tool_call / remote_debugging, or whenever explicit paths are extracted,
//     MUST have positive preview evidence) -> InstanceOK. If an earlier unnamed
//     multi-call GENERIC completion was not reconciled by full DB matches, also
//     fail closed whenever >1 non-DB-terminal compatible turn calls exist unless
//     strictly st.pending[0] uniquely passes strict preview matching.
//   - Multiple pending calls: when dbSteps identifies WAITING (status=9)
//     compatible candidates, only excludes candidates with a KNOWN non-WAITING
//     DB status (unknown DB status stays eligible); binds via DB status alone
//     ONLY when knownWaitingCount == 1 && len(eligible) == 1; otherwise requires
//     strictly 1 compatible complete candidate uniquely matching the concrete
//     screen preview; else fails closed with InstanceAmbiguous and Candidates.
func ResolveAgyCallV2WithDB(raw []byte, scope, rawScreen string, dbSteps *AgyDBTurnSteps) (AgyInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("agy", rawScreen)
	if !rd.Ready {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	_, trimmed := agyRawAndTrimmedLines(rawScreen)
	if IsAgyWorkspaceTrustDialog(rd) || IsAgyWorkspaceTrustScreen(trimmed) {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	dk := classifyAgyDialogKind(rd)
	if dk != V2DialogPermission && dk != V2DialogQuestion {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	st := parseAgyTranscriptPending(raw, scope)
	if st.sawMalBad {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	dbStatus := applyAgyDBTurnSteps(&st, dbSteps)
	if len(st.pending) == 0 {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	_, permCat, isAsk, qCur, qTotal := agyClassifySubject(agyMenuRawSubject(rd.Menu), rd.Menu.Footer, rd.Menu, rd.AgyWriteInActive)
	if permCat == "conflict" {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	strictSingle := isAgyStrictEvidenceCategory(permCat)

	// When an earlier unnamed multi-call GENERIC completion was not reconciled
	// by full DB matches, blind FIFO may have popped the wrong call even when
	// len(st.pending) > 1 (e.g. 3-way concurrent calls). Evaluate all
	// non-known-non-WAITING compatible calls from st.turnCalls uniformly and
	// require a strictly unique preview match that is also in st.pending.
	if st.hadAmbiguousMultiGeneric {
		pendingSet := make(map[string]bool, len(st.pending))
		for _, p := range st.pending {
			pendingSet[p.synthID] = true
		}
		var nonTermTurnCompat []agyTrackedCall
		for _, tc := range st.turnCalls {
			if status, ok := dbStatus[tc.synthID]; ok && status != AgyStepStatusWaiting {
				continue
			}
			if AgyToolCompatibleWithDialog(tc.toolName, rd) {
				nonTermTurnCompat = append(nonTermTurnCompat, tc)
			}
		}
		if len(nonTermTurnCompat) == 0 {
			var cands []AgyPendingCandidate
			if len(st.pending) > 1 {
				cands = agyPendingCandidates(st.pending)
			}
			return AgyInstanceMatch{
				Status:     InstanceNotFound,
				Candidates: cands,
			}, rd
		}
		if len(nonTermTurnCompat) > 1 {
			var strictMatches []agyTrackedCall
			for _, c := range nonTermTurnCompat {
				if !c.complete {
					return AgyInstanceMatch{
						Status:     InstanceAmbiguous,
						Candidates: agyPendingCandidates(nonTermTurnCompat),
					}, rd
				}
				if agyCallMatchesScreenPreview(c, rd, true) {
					strictMatches = append(strictMatches, c)
				}
			}
			if len(strictMatches) != 1 || !pendingSet[strictMatches[0].synthID] {
				return AgyInstanceMatch{
					Status:     InstanceAmbiguous,
					Candidates: agyPendingCandidates(nonTermTurnCompat),
				}, rd
			}
			return agyMatchFromTrackedCall(strictMatches[0], agyPendingCandidates(nonTermTurnCompat), isAsk, qCur, qTotal), rd
		}
		if !pendingSet[nonTermTurnCompat[0].synthID] {
			return AgyInstanceMatch{
				Status:     InstanceAmbiguous,
				Candidates: agyPendingCandidates(nonTermTurnCompat),
			}, rd
		}
	}

	if len(st.pending) == 1 {
		cand := st.pending[0]
		if !cand.complete || !AgyToolCompatibleWithDialog(cand.toolName, rd) {
			return AgyInstanceMatch{Status: InstanceNotFound}, rd
		}
		if !agyCallMatchesScreenPreview(cand, rd, strictSingle) {
			return AgyInstanceMatch{Status: InstanceNotFound}, rd
		}
		return agyMatchFromTrackedCall(cand, nil, isAsk, qCur, qTotal), rd
	}

	// Multiple concurrent pending tool calls: filter by dialog compatibility.
	var compat []agyTrackedCall
	for _, c := range st.pending {
		if AgyToolCompatibleWithDialog(c.toolName, rd) {
			compat = append(compat, c)
		}
	}
	if len(compat) == 0 {
		return AgyInstanceMatch{
			Status:     InstanceNotFound,
			Candidates: agyPendingCandidates(st.pending),
		}, rd
	}

	// If DB step status shows at least one compatible candidate in WAITING (9),
	// exclude ONLY candidates with a KNOWN non-WAITING DB status (e.g. RUNNING=2
	// or terminal); candidates whose DB status is unknown remain eligible.
	if len(dbStatus) > 0 {
		var eligible []agyTrackedCall
		knownWaitingCount := 0
		for _, c := range compat {
			status, ok := dbStatus[c.synthID]
			if ok {
				if status == AgyStepStatusWaiting {
					eligible = append(eligible, c)
					knownWaitingCount++
				}
			} else {
				eligible = append(eligible, c)
			}
		}
		if knownWaitingCount == 1 && len(eligible) == 1 {
			cand := eligible[0]
			if !cand.complete || !agyCallMatchesScreenPreview(cand, rd, strictSingle) {
				return AgyInstanceMatch{
					Status:     InstanceAmbiguous,
					Candidates: agyPendingCandidates(st.pending),
				}, rd
			}
			return agyMatchFromTrackedCall(cand, agyPendingCandidates(st.pending), isAsk, qCur, qTotal), rd
		}
		if knownWaitingCount >= 1 {
			compat = eligible
		}
	}

	var strictMatches []agyTrackedCall
	for _, c := range compat {
		if !c.complete {
			// Incomplete compatible candidate cannot be ruled out: fail closed.
			return AgyInstanceMatch{
				Status:     InstanceAmbiguous,
				Candidates: agyPendingCandidates(st.pending),
			}, rd
		}
		if agyCallMatchesScreenPreview(c, rd, true) {
			strictMatches = append(strictMatches, c)
		}
	}
	if len(strictMatches) == 1 {
		return agyMatchFromTrackedCall(strictMatches[0], agyPendingCandidates(st.pending), isAsk, qCur, qTotal), rd
	}
	return AgyInstanceMatch{
		Status:     InstanceAmbiguous,
		Candidates: agyPendingCandidates(st.pending),
	}, rd
}

// VerifyAgyCallPendingV2 confirms before sending keys that wantCallID has not
// already received a GENERIC tool result (or been wiped by USER_INPUT /
// ERROR_MESSAGE) AND resolves uniquely to wantCallID against the live ready
// Antigravity CLI screen (unscoped compatibility wrapper).
func VerifyAgyCallPendingV2(raw []byte, wantCallID, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return VerifyAgyCallPendingV2Scoped(raw, "", wantCallID, rawScreen)
}

// VerifyAgyCallPendingV2Scoped confirms before sending keys that wantCallID
// (computed under session scope) is still pending and resolves uniquely against
// the live ready Antigravity CLI screen.
func VerifyAgyCallPendingV2Scoped(raw []byte, scope, wantCallID, rawScreen string) (AgyInstanceMatch, DialogReadiness) {
	return VerifyAgyCallPendingV2WithDB(raw, scope, wantCallID, rawScreen, nil)
}

// VerifyAgyCallPendingV2WithDB confirms before sending keys that wantCallID is
// still pending (neither answered in transcript nor terminal in dbSteps) and
// resolves uniquely against the live ready Antigravity CLI screen.
func VerifyAgyCallPendingV2WithDB(raw []byte, scope, wantCallID, rawScreen string, dbSteps *AgyDBTurnSteps) (AgyInstanceMatch, DialogReadiness) {
	rd := CheckDialogReady("agy", rawScreen)
	if wantCallID == "" {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	_, trimmed := agyRawAndTrimmedLines(rawScreen)
	if IsAgyWorkspaceTrustDialog(rd) || IsAgyWorkspaceTrustScreen(trimmed) {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	st := parseAgyTranscriptPending(raw, scope)
	if st.sawMalBad {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	applyAgyDBTurnSteps(&st, dbSteps)
	if st.answered[wantCallID] {
		return AgyInstanceMatch{
			Status: InstanceAnswered,
			CallID: wantCallID,
		}, rd
	}
	match, rd := ResolveAgyCallV2WithDB(raw, scope, rawScreen, dbSteps)
	if !rd.Ready {
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
	switch match.Status {
	case InstanceOK:
		if match.CallID != wantCallID {
			match.Status = InstanceSuperseded
			return match, rd
		}
		return match, rd
	case InstanceAmbiguous:
		return match, rd
	default:
		return AgyInstanceMatch{Status: InstanceNotFound}, rd
	}
}
