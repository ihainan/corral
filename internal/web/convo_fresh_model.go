package web

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/sshx"
	"github.com/ihainan/corral/internal/term"
)

// Fresh-session (pre-first-message) model detection for Claude Code, Codex,
// and Antigravity in priority order (never reads config files or process
// environment variables):
//  1. Live screen ("screen"): Antigravity status bar, Claude Code startup
//     banner (structurally framed above an empty input box), Codex bottom
//     status line (below an ANSI grey/dim placeholder input with no non-grey
//     draft text). Skipped whenever any unsent draft sits in the input box or
//     when Codex screen lacks ANSI color.
//  2. Process argv ("cmdline"): host-side python3 -I reads ONLY /proc/<pid>/stat
//     (start-time check) and /proc/<pid>/cmdline (--model / -m / Codex
//     -c model=...), skipping known option values (handling optional-value
//     flags like --resume/-r) and stopping at "--"; only ASCII known model
//     families (<= 64 chars) pass.
//  3. None found: nil Meta; frontend displays "Default model" with explanation.

const (
	freshModelMaxLen = 64
	freshMetaTTL     = 4 * time.Second
)

var (
	// Known model family patterns (matched on lowercased ASCII core after
	// optional trailing "[1m]", optional OpenRouter colon suffix, and optional
	// provider prefix). Mirrored verbatim in freshProcModelScript on the host.
	freshFamilyClaudeAliasRe = regexp.MustCompile(`^(?:opus|sonnet|haiku|opusplan|default)$`)
	freshFamilyClaudeIDRe    = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]*(?:@[0-9]{8})?$`)
	freshFamilyBedrockRe     = regexp.MustCompile(`^(?:(?:us|eu|apac|global)\.)?anthropic\.claude-[a-z0-9][a-z0-9.-]*(?:-v[0-9]+:[0-9]+)?$`)
	freshFamilyOpenAIRe      = regexp.MustCompile(`^(?:gpt-[a-z0-9][a-z0-9.-]*|chatgpt-[a-z0-9][a-z0-9.-]*|o[0-9]+(?:-[a-z0-9][a-z0-9.-]*)?|codex-[a-z0-9][a-z0-9.-]*)$`)
	freshFamilyGeminiRe      = regexp.MustCompile(`^gemini-(?:api:[a-z0-9][a-z0-9._/-]*|[a-z0-9][a-z0-9.-]*)$`)
	freshFamilyDevinRe       = regexp.MustCompile(`^(?:adaptive|fusion|swe-[a-z0-9][a-z0-9.-]*|glm-[a-z0-9][a-z0-9.-]*|kimi-[a-z0-9][a-z0-9.-]*|deepseek-[a-z0-9][a-z0-9.-]*|qwen[0-9a-z][a-z0-9.-]*|minimax-[a-z0-9][a-z0-9.-]*)$`)

	freshColonSuffixes = map[string]bool{
		"free":     true,
		"thinking": true,
		"beta":     true,
		"extended": true,
		"online":   true,
		"nitro":    true,
		"floor":    true,
	}

	freshHasLetterRe = regexp.MustCompile(`[A-Za-z]`)
	freshPureAlnumRe = regexp.MustCompile(`^[A-Za-z0-9]+$`)

	freshSecretPrefixes = []string{
		"sk-", "sk_", "ghp_", "github_pat_", "xox", "akia", "aiza", "eyj",
	}

	// Claude Code startup banner: both version line and model line sit inside
	// the same mascot block-element frame (U+2580..U+259F) or box frame (╭/│).
	claudeMascotVerRe    = regexp.MustCompile(`^[ \t]*[\x{2580}-\x{259F}][\x{2580}-\x{259F} \t]*[ \t]{2,}Claude Code v\d`)
	claudeMascotLineRe   = regexp.MustCompile(`^[ \t]*[\x{2580}-\x{259F}][\x{2580}-\x{259F} \t]*[ \t]{2,}(.+)$`)
	claudeBoxVerRe       = regexp.MustCompile(`\bClaude Code v\d`)
	claudeWithEffortRe   = regexp.MustCompile(`(?i)\s+with\s+(minimal|low|medium|high|xhigh|max|ultra)\s+effort(?:\s*\(default\))?\s*$`)
	claudeDefaultTagRe   = regexp.MustCompile(`(?i)\s*\(default\)\s*$`)
	claudeModelKeptSetRe = regexp.MustCompile(`^(?:Kept model as|Set model to)\s+(.+?)(?:\s+for this session(?:\s+only)?|\s+and saved as your default)?\s*$`)
	claudeStatusModelRe  = regexp.MustCompile(`^((?:Opus|Sonnet|Haiku|Claude|Fable)\s+[A-Za-z0-9._ -]{1,36}?)\s*·\s*(L|M|H|XH|low|medium|high|xhigh|max|minimal|ultra)(?:\s+effort)?(?:\s*[·│|]|\s{2,}|$)`)
	codexScreenModelRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._:/ -]{0,63}$`)

	freshEffortAllowed = map[string]bool{
		"none":    true,
		"minimal": true,
		"low":     true,
		"medium":  true,
		"high":    true,
		"xhigh":   true,
		"max":     true,
		"ultra":   true,
	}

	codexNonModelWords = map[string]bool{
		"context":      true,
		"ready":        true,
		"working":      true,
		"fast":         true,
		"waiting":      true,
		"paused":       true,
		"stopped":      true,
		"error":        true,
		"connected":    true,
		"disconnected": true,
		"git":          true,
		"branch":       true,
		"plan":         true,
		"default":      true,
		"auto":         true,
		"shortcuts":    true,
		"esc":          true,
		"ctrl":         true,
	}
)

// isValidProcModel enforces the known-model-family allowlist (identical to
// valid_model in freshProcModelScript on the host):
//   - strict printable non-space ASCII (0x21..0x7e), length 1..64
//   - case-insensitive, optional trailing "[1m]"
//   - optional OpenRouter colon suffix (free|thinking|beta|extended|online|nitro|floor)
//   - optional provider prefix: "openrouter/" and/or one of "anthropic/",
//     "openai/", "google/"
//   - core must match one of the known families: Claude aliases/IDs (including
//     Vertex @YYYYMMDD), Bedrock anthropic.claude-... (never ARN), OpenAI/Codex
//     (gpt-/chatgpt-/o<digit>/codex-), or Gemini (gemini-)
//   - no [-_./:@]-separated pure-alphanumeric segment of length >= 24.
func isValidProcModel(s string) bool {
	if s == "" || len(s) > freshModelMaxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	low := strings.ToLower(s)
	core := strings.TrimSuffix(low, "[1m]")
	if idx := strings.LastIndexByte(core, ':'); idx > 0 {
		if freshColonSuffixes[core[idx+1:]] {
			core = core[:idx]
		}
	}
	if rest, ok := strings.CutPrefix(core, "openrouter/"); ok {
		core = rest
	}
	for _, p := range []string{"anthropic/", "openai/", "google/"} {
		if rest, ok := strings.CutPrefix(core, p); ok {
			core = rest
			break
		}
	}
	matched := freshFamilyClaudeAliasRe.MatchString(core) ||
		freshFamilyClaudeIDRe.MatchString(core) ||
		freshFamilyBedrockRe.MatchString(core) ||
		freshFamilyOpenAIRe.MatchString(core) ||
		freshFamilyGeminiRe.MatchString(core)
	if !matched {
		return false
	}
	for _, seg := range strings.FieldsFunc(core, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@'
	}) {
		if len(seg) >= 24 && freshPureAlnumRe.MatchString(seg) {
			return false
		}
	}
	return true
}

// isValidProcModelForAgent validates a process cmdline model value for agent.
// Claude/Codex/Antigravity keep the strict known-family allowlist; OpenCode
// accepts provider/id refs; Devin accepts known families plus Devin slugs.
func isValidProcModelForAgent(agent, s string) bool {
	if isValidProcModel(s) {
		return true
	}
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	low := strings.ToLower(s)
	for _, p := range freshSecretPrefixes {
		if strings.HasPrefix(low, p) {
			return false
		}
	}
	switch agent {
	case "opencode":
		if len(s) > 120 || strings.Contains(s, "://") || strings.ContainsRune(s, '@') {
			return false
		}
		if _, _, ok := splitOpenCodeModelRef(s); !ok {
			return false
		}
		for _, seg := range strings.FieldsFunc(low, func(r rune) bool {
			return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@'
		}) {
			if len(seg) >= 24 && freshPureAlnumRe.MatchString(seg) {
				return false
			}
		}
		return true
	case "devin":
		if len(s) > freshModelMaxLen {
			return false
		}
		if !freshFamilyDevinRe.MatchString(low) {
			return false
		}
		for _, seg := range strings.FieldsFunc(low, func(r rune) bool {
			return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@'
		}) {
			if len(seg) >= 24 && freshPureAlnumRe.MatchString(seg) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// isSafeScreenModel validates UI display names parsed from an agent's own
// screen (allowing spaces and parentheses such as "Opus 5.5", "Gemini 4 Neon",
// "Orchestrator (Neon)", "GPT-6.1 Terra") while still rejecting truncation,
// secrets, URLs, emails, control characters, and values > 64 chars.
func isSafeScreenModel(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > freshModelMaxLen {
		return false
	}
	if strings.HasSuffix(s, "…") || strings.HasSuffix(s, "...") {
		return false
	}
	if strings.Contains(s, "://") || strings.ContainsRune(s, '@') || !freshHasLetterRe.MatchString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	low := strings.ToLower(s)
	for _, p := range freshSecretPrefixes {
		if strings.HasPrefix(low, p) {
			return false
		}
	}
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == ' ' || r == '(' || r == ')'
	}) {
		if len(seg) >= 24 && freshPureAlnumRe.MatchString(seg) {
			return false
		}
	}
	return true
}

func sanitizeFreshEffort(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	if freshEffortAllowed[low] {
		return low
	}
	return ""
}

// agyScreenModelEffort reads Antigravity's status bar only when its input box
// is idle and holds no unsent draft, with truncation/whitelist guards.
func agyScreenModelEffort(screen string) (model, effort string) {
	plain := panelSGR.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	if strings.Contains(screen, "\x1b[") {
		if agyIdleInputColor(screen) != nil {
			return "", ""
		}
	} else if agyIdleInput(plain) != nil {
		return "", ""
	}
	m, eff := agyStatusModelEffort(plain)
	m = strings.TrimSpace(m)
	if !isSafeScreenModel(m) {
		return "", ""
	}
	return m, sanitizeFreshEffort(eff)
}

// devinScreenModelEffort reads Devin CLI's active model name and optional
// reasoning effort from the status line directly below its idle input box
// (e.g. "SWE-2 High   Use /bug ..." -> ("SWE-2", "high")). Returns ("", "")
// whenever Devin is working, holds an unsent draft, or shows a dialog/picker.
func devinScreenModelEffort(screen string) (model, effort string) {
	parsed := convo.ParseDevinScreen(screen)
	if parsed.State != convo.DevinStateIdle {
		return "", ""
	}
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	_, bot, ok := convo.DevinBoxBounds(lines)
	if !ok || bot+1 >= len(lines) {
		return "", ""
	}
	status := strings.TrimSpace(lines[bot+1])
	if status == "" {
		return "", ""
	}
	left := strings.TrimSpace(agyStatusWideGap.Split(status, 2)[0])
	if idx := strings.Index(left, " · "); idx > 0 {
		left = strings.TrimSpace(left[:idx])
	}
	if left == "" || strings.HasPrefix(strings.ToLower(left), "context:") {
		return "", ""
	}
	words := strings.Fields(left)
	if len(words) == 0 {
		return "", ""
	}
	if len(words) >= 2 {
		lastLow := strings.ToLower(words[len(words)-1])
		if lastLow == "fast" || lastLow == "ultrafast" {
			words = words[:len(words)-1]
		}
	}
	var eff string
	if len(words) >= 3 && strings.EqualFold(words[len(words)-2], "no") && strings.EqualFold(words[len(words)-1], "thinking") {
		eff = "none"
		words = words[:len(words)-2]
	} else if len(words) >= 2 {
		if norm := convo.NormalizeDevinEffort(words[len(words)-1]); norm != "" {
			eff = norm
			words = words[:len(words)-1]
		}
	}
	cand := strings.TrimSpace(strings.Join(words, " "))
	if !isSafeScreenModel(cand) {
		return "", ""
	}
	return cand, eff
}

// claudeInputBounds returns the top and bottom horizontal rule line indices of
// Claude Code's input box (matching idleInput's exact box detection).
func claudeInputBounds(lines []string) (topIdx, botIdx int) {
	for i := len(lines) - 2; i >= 1; i-- {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "❯") || !boxTop(lines[i-1]) {
			continue
		}
		top := strings.TrimRight(lines[i-1], " \r")
		for j := i + 1; j < len(lines) && j <= i+inputLinesMost; j++ {
			if boxFoot(top, strings.TrimRight(lines[j], " \r")) {
				return i - 1, j
			}
		}
	}
	return -1, -1
}

func splitClaudeModelAndEffort(raw string) (model, effort string) {
	s := strings.TrimSpace(raw)
	if m := claudeWithEffortRe.FindStringSubmatchIndex(s); m != nil {
		effort = strings.ToLower(s[m[2]:m[3]])
		s = strings.TrimSpace(s[:m[0]])
	}
	s = strings.TrimSpace(claudeDefaultTagRe.ReplaceAllString(s, ""))
	return s, effort
}

func extractClaudeBannerModel(rest string) (model, effort string) {
	rest = strings.TrimSpace(rest)
	dot := strings.IndexRune(rest, '·')
	if dot <= 0 {
		return "", ""
	}
	cand, eff := splitClaudeModelAndEffort(rest[:dot])
	if !isSafeScreenModel(cand) {
		return "", ""
	}
	low := strings.ToLower(cand)
	if strings.HasPrefix(low, "new sessions:") {
		return "", ""
	}
	if strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "~/") || strings.HasPrefix(cand, "./") {
		return "", ""
	}
	first := cand[0]
	if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
		return "", ""
	}
	return cand, eff
}

func claudeEffortAbbrev(tok string) string {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "l", "low":
		return "low"
	case "m", "medium":
		return "medium"
	case "h", "high":
		return "high"
	case "xh", "xhigh":
		return "xhigh"
	case "max":
		return "max"
	case "minimal":
		return "minimal"
	case "ultra":
		return "ultra"
	default:
		return ""
	}
}

func isClaudeBoxBorderLine(line string) (inner string, kind rune, ok bool) {
	t := strings.TrimSpace(line)
	if t == "" {
		return "", 0, false
	}
	runes := []rune(t)
	if len(runes) < 2 {
		return "", 0, false
	}
	first, last := runes[0], runes[len(runes)-1]
	switch {
	case first == '╭' && last == '╮':
		return strings.TrimSpace(string(runes[1 : len(runes)-1])), '╭', true
	case (first == '│' && last == '│') || (first == '┃' && last == '┃'):
		return strings.TrimSpace(string(runes[1 : len(runes)-1])), '│', true
	case first == '╰' && last == '╯':
		return "", '╰', true
	default:
		return "", 0, false
	}
}

func stripClaudeMascotPrefix(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || (r >= 0x2580 && r <= 0x259F)
	})
}

// claudeScreenModel extracts only the model name from Claude Code's startup
// banner / status line (wrapper around claudeScreenModelEffort).
func claudeScreenModel(screen string) string {
	m, _ := claudeScreenModelEffort(screen)
	return m
}

// claudeScreenModelEffort extracts the model name and optional reasoning effort from
// Claude Code's startup banner strictly above an idle, draft-free input box,
// falling back to Claude Code's own /model confirmation or bottom status bar
// when the startup banner scrolled off (e.g. after opening and cancelling /model).
func claudeScreenModelEffort(screen string) (model, effort string) {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	if idleInput(plain) != nil {
		return "", ""
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	boxTopIdx, boxBotIdx := claudeInputBounds(lines)
	if boxTopIdx <= 0 {
		return "", ""
	}
	// First check for Claude Code's own system confirmation from /model above
	// the input box (scan upward, stopping at the last non-slash user prompt),
	// since an explicit /model switch supersedes the startup banner.
	for i := boxTopIdx - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "❯") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "❯"))
			if strings.HasPrefix(rest, "/model") {
				continue
			}
			break
		}
		clean := strings.TrimSpace(strings.TrimLeft(trimmed, "⎿└╰│ "))
		if m := claudeModelKeptSetRe.FindStringSubmatch(clean); m != nil {
			cand, eff := splitClaudeModelAndEffort(m[1])
			if isSafeScreenModel(cand) {
				if eff == "" {
					eff = claudeFooterEffort(lines, boxBotIdx)
				}
				return cand, eff
			}
		}
	}
	// Startup banner (Pattern A mascot block-element frame, Pattern B box frame).
	for i := 0; i < boxTopIdx; i++ {
		trimmed := strings.TrimSpace(lines[i])
		// Stop before any user prompt history above the input box so pasted
		// message content can never spoof the startup banner (allow /model).
		if strings.HasPrefix(trimmed, "❯") {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "❯"))
			if !strings.HasPrefix(rest, "/model") {
				break
			}
			continue
		}
		// Pattern A: mascot block-element banner (both version and model line
		// share the mascot column).
		if i+1 < boxTopIdx && claudeMascotVerRe.MatchString(lines[i]) {
			if m := claudeMascotLineRe.FindStringSubmatch(lines[i+1]); m != nil {
				if cand, eff := extractClaudeBannerModel(m[1]); cand != "" {
					return cand, eff
				}
			}
			continue
		}
		// Pattern B: box-framed banner (╭─...─╮ / │ ... │ / ╰─...─╯) with both
		// version and model line inside the same box.
		if inner, kind, ok := isClaudeBoxBorderLine(lines[i]); ok && (kind == '╭' || kind == '│') && claudeBoxVerRe.MatchString(inner) {
			for j := i + 1; j < boxTopIdx; j++ {
				jInner, jKind, jOK := isClaudeBoxBorderLine(lines[j])
				if !jOK || jKind == '╰' {
					break
				}
				if jKind != '│' {
					continue
				}
				if cand, eff := extractClaudeBannerModel(stripClaudeMascotPrefix(jInner)); cand != "" {
					return cand, eff
				}
			}
		}
	}
	// Fallback: bottom status line under the input box (e.g. "Sonnet 5.5 · H"
	// or "Sonnet 5.5·H") when the startup banner scrolled out of view.
	for i := boxBotIdx + 1; i < len(lines) && i <= boxBotIdx+4; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if m := claudeStatusModelRe.FindStringSubmatch(trimmed); m != nil {
			cand, eff := splitClaudeModelAndEffort(m[1])
			if eff == "" && m[2] != "" {
				eff = claudeEffortAbbrev(m[2])
			}
			if isSafeScreenModel(cand) {
				return cand, eff
			}
		}
	}
	return "", ""
}

func claudeFooterEffort(lines []string, boxBotIdx int) string {
	for i := boxBotIdx + 1; i < len(lines) && i <= boxBotIdx+4; i++ {
		if m := claudeStatusModelRe.FindStringSubmatch(strings.TrimSpace(lines[i])); m != nil && m[2] != "" {
			return claudeEffortAbbrev(m[2])
		}
	}
	return ""
}

// ocScreenModelEffort extracts the primary agent mode ("build"/"plan"),
// display model string, and optional reasoning variant from OpenCode 2's
// bottom input box ONLY when the input is idle and draft-free (ocIdleInput)
// and no /models dialog is open above it.
func ocScreenModelEffort(screen string) (mode, model, effort string) {
	if ocAnyDialogOpen(screen) {
		return "", "", ""
	}
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	if ocIdleInput(plain) != nil {
		return "", "", ""
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	edge := ocEdge(lines)
	if edge < 4 {
		return "", "", ""
	}
	width := len([]rune(strings.TrimRight(lines[edge], " ")))
	l := []rune(lines[edge-1])
	if len(l) > width {
		l = l[:width]
	}
	t := strings.TrimLeft(string(l), " ")
	if !strings.HasPrefix(t, "┃") {
		return "", "", ""
	}
	metaLine := strings.TrimSpace(strings.TrimPrefix(t, "┃"))
	parts := strings.Split(metaLine, " · ")
	if len(parts) < 2 {
		return "", "", ""
	}
	if m := strings.ToLower(strings.TrimSpace(parts[0])); ocModes[m] {
		mode = m
	}
	rest := parts[1:]
	if len(rest) >= 2 {
		last := strings.ToLower(strings.TrimSpace(rest[len(rest)-1]))
		if ocVariantRe.MatchString(last) {
			effort = last
			rest = rest[:len(rest)-1]
		}
	}
	cand := strings.TrimSpace(strings.Join(rest, " · "))
	if !isSafeScreenModel(cand) {
		return mode, "", effort
	}
	return mode, cand, effort
}

// codexLineAllGrey checks ANSI SGR styling on a Codex screen line (mirroring
// agyLineAllGrey / allDim): every visible non-whitespace rune (after the
// leading "›" prompt when stripPrompt is true) must be styled dim (SGR 2) or
// grey (SGR 90, 38;5;8, or 38;5;238..250). Plain uncolored text returns
// allGrey=false so plain-text screens or uncolored user drafts are rejected.
func codexLineAllGrey(line string, stripPrompt bool) (allGrey, hasVisible bool) {
	dim, grey := false, false
	pastPrompt := !stripPrompt
	for len(line) > 0 {
		if loc := sgr.FindStringIndex(line); loc != nil && loc[0] == 0 {
			params := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line[:loc[1]], "\x1b["), "m"), ";")
			for i := 0; i < len(params); i++ {
				switch params[i] {
				case "", "0":
					dim, grey = false, false
				case "2":
					dim = true
				case "22":
					dim = false
				case "90":
					grey = true
				case "39":
					grey = false
				case "38":
					if i+2 < len(params) && params[i+1] == "5" {
						n, err := strconv.Atoi(params[i+2])
						grey = err == nil && (n == 8 || (n >= 238 && n <= 250))
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						i += 4
						grey = false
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
			if r == '›' {
				pastPrompt = true
				continue
			}
			return false, true
		}
		if unicode.IsSpace(r) || r == '\r' {
			continue
		}
		hasVisible = true
		if !dim && !grey {
			return false, true
		}
	}
	return pastPrompt, hasVisible
}

// codexScreenModelEffort extracts the model display name and optional reasoning
// effort from Codex's bottom status line ONLY when the screen carries ANSI
// colors showing a grey/dim placeholder in the input box, zero non-grey text
// between the input and footer, and Codex's empty-input hints line in the
// footer. Plain-text screens (no color) and any user draft return ("", "").
func codexScreenModelEffort(ansiScreen string) (model, effort string) {
	cleanANSI := strings.NewReplacer("\x00", "", "\r", "").Replace(ansiScreen)
	plain := sgr.ReplaceAllString(cleanANSI, "")
	if codexIdleInput(plain) != nil {
		return "", ""
	}
	rawLines := strings.Split(strings.TrimRight(cleanANSI, "\n"), "\n")
	plainLines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	if len(rawLines) != len(plainLines) {
		return "", ""
	}
	at, foot, footed, ok := codexInputSpan(plainLines)
	if !ok || !footed || foot >= len(plainLines) {
		return "", ""
	}
	// Require the placeholder text on the prompt line to be visibly styled
	// grey/dim (rejects both plain text without ANSI and typed drafts).
	if allGrey, hasVis := codexLineAllGrey(rawLines[at], true); !allGrey || !hasVis {
		return "", ""
	}
	// Require zero non-grey text between the input line and the status footer.
	for i := at + 1; i < foot; i++ {
		if allGrey, _ := codexLineAllGrey(rawLines[i], false); !allGrey {
			return "", ""
		}
	}
	hasHints := false
	for _, raw := range plainLines[foot:] {
		if codexEmptyHints.MatchString(strings.TrimSpace(raw)) {
			hasHints = true
			break
		}
	}
	if !hasHints {
		return "", ""
	}
	for _, raw := range plainLines[foot:] {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lowLine := strings.ToLower(line)
		if strings.HasPrefix(lowLine, "← for agents") ||
			strings.HasPrefix(lowLine, "? for shortcuts") ||
			strings.HasPrefix(lowLine, "esc again") ||
			strings.HasPrefix(lowLine, "ctrl + c") ||
			strings.HasPrefix(line, "⚠") {
			continue
		}
		dot := strings.IndexRune(line, '·')
		if dot <= 0 {
			return "", ""
		}
		seg0 := strings.TrimSpace(line[:dot])
		if seg0 == "" || strings.Contains(seg0, "…") || strings.Contains(seg0, "...") {
			return "", ""
		}
		if strings.HasPrefix(seg0, "~") || strings.HasPrefix(seg0, "/") || strings.HasPrefix(seg0, ".") ||
			strings.ContainsAny(seg0, "@%()") {
			return "", ""
		}
		words := strings.Fields(seg0)
		if len(words) == 0 {
			return "", ""
		}
		if len(words) >= 2 && words[len(words)-1] == "Fast" {
			words = words[:len(words)-1]
		}
		var eff string
		if len(words) >= 2 {
			lastLow := strings.ToLower(words[len(words)-1])
			if freshEffortAllowed[lastLow] {
				eff = lastLow
				words = words[:len(words)-1]
			} else if lastLow == "default" {
				words = words[:len(words)-1]
			}
		}
		cand := strings.TrimSpace(strings.Join(words, " "))
		if !isSafeScreenModel(cand) || !codexScreenModelRe.MatchString(cand) || convoUUID.MatchString(cand) {
			return "", ""
		}
		if codexNonModelWords[strings.ToLower(cand)] || codexNonModelWords[strings.ToLower(words[0])] {
			return "", ""
		}
		return cand, eff
	}
	return "", ""
}

// agyEffortFromModelID extracts a trailing effort suffix from an agy model ID
// (e.g. "gemini-4-neon-high" -> "high", "gemini-4-neon-extra" -> "xhigh",
// "gemini-4-neon-none" -> "none"), matching internal/convo/agy.go.
func agyEffortFromModelID(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	for _, lvl := range []string{"xhigh", "extra", "medium", "high", "low", "max", "none"} {
		if strings.HasSuffix(low, "-"+lvl) {
			if lvl == "extra" {
				return "xhigh"
			}
			return lvl
		}
	}
	return ""
}

// freshProcModelScript runs on the host under `python3 -I` (isolated mode).
// It reads ONLY /proc/<pid>/stat (to verify process start time) and
// /proc/<pid>/cmdline (to extract an explicit --model / -m / Codex -c model=
// flag). It NEVER reads /proc/<pid>/environ or any config file (settings.json,
// config.toml, opencode.json, etc.). Stdout is at most one short ASCII line:
//
//	cmdline\t<model>[\t<effort>]\n
//
// where <model> matches the ASCII known-family allowlist (<= 64 chars).
const freshProcModelScript = `import re, sys

EFFORTS = {'none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'}
COLON_SUFFIXES = {'free', 'thinking', 'beta', 'extended', 'online', 'nitro', 'floor'}
CLAUDE_ALIAS_RE = re.compile(r'^(?:opus|sonnet|haiku|opusplan|default)$')
CLAUDE_ID_RE = re.compile(r'^claude-[a-z0-9][a-z0-9.-]*(?:@[0-9]{8})?$')
BEDROCK_RE = re.compile(r'^(?:(?:us|eu|apac|global)\.)?anthropic\.claude-[a-z0-9][a-z0-9.-]*(?:-v[0-9]+:[0-9]+)?$')
OPENAI_RE = re.compile(r'^(?:gpt-[a-z0-9][a-z0-9.-]*|chatgpt-[a-z0-9][a-z0-9.-]*|o[0-9]+(?:-[a-z0-9][a-z0-9.-]*)?|codex-[a-z0-9][a-z0-9.-]*)$')
GEMINI_RE = re.compile(r'^gemini-(?:api:[a-z0-9][a-z0-9._/-]*|[a-z0-9][a-z0-9.-]*)$')
DEVIN_RE = re.compile(r'^(?:adaptive|fusion|swe-[a-z0-9][a-z0-9.-]*|glm-[a-z0-9][a-z0-9.-]*|kimi-[a-z0-9][a-z0-9.-]*|deepseek-[a-z0-9][a-z0-9.-]*|qwen[0-9a-z][a-z0-9.-]*|minimax-[a-z0-9][a-z0-9.-]*)$')
OC_PROV_RE = re.compile(r'^[A-Za-z0-9._-]{1,64}$')
OC_ID_RE = re.compile(r'^[A-Za-z0-9._:/-]{1,120}$')
SECRET_PREFIXES = ('sk-', 'sk_', 'ghp_', 'github_pat_', 'xox', 'akia', 'aiza', 'eyj')
PURE_ALNUM_RE = re.compile(r'^[a-z0-9]+$')

CLAUDE_VALUE_FLAGS = {
    '--system-prompt', '--system-prompt-file',
    '--append-system-prompt', '--append-system-prompt-file',
    '--settings', '--setting-sources',
    '-n', '--name', '--agent', '--agents', '--fallback-model', '--effort',
    '--mcp-config', '--add-dir',
    '--allowedTools', '--allowed-tools',
    '--disallowedTools', '--disallowed-tools',
    '--tools', '--permission-mode', '--permission-prompt-tool',
    '--session-id', '--output-format', '--input-format', '--json-schema',
    '--max-turns', '--max-budget-usd', '--betas', '--plugin-dir',
    '--file', '--debug-file', '--teammate-mode',
}
CLAUDE_OPT_VALUE_FLAGS = {
    '--resume', '-r', '--debug', '-d', '--worktree', '-w',
    '--from-pr', '--teleport', '--remote',
}
CODEX_VALUE_FLAGS = {
    '-p', '--profile', '-C', '--cd', '-s', '--sandbox',
    '-a', '--ask-for-approval', '-i', '--image',
    '--add-dir', '--local-provider',
}
DEVIN_VALUE_FLAGS = {
    '--prompt-file', '--config', '--permission-mode',
    '--process-model', '--verbosity',
}
DEVIN_OPT_VALUE_FLAGS = {
    '-r', '--resume', '--export', '--respect-workspace-trust',
}
OPENCODE_VALUE_FLAGS = {
    '--session', '-s', '--agent', '--port', '--hostname',
}

def valid_model(s, agent=''):
    if not isinstance(s, str):
        return ''
    s = s.strip()
    max_len = 120 if agent == 'opencode' else 64
    if not s or len(s) > max_len or not s.isascii():
        return ''
    for ch in s:
        o = ord(ch)
        if o < 33 or o > 126:
            return ''
    low = s.lower()
    if any(low.startswith(p) for p in SECRET_PREFIXES):
        return ''
    if agent == 'opencode':
        if '://' in s or '@' in s or '/' not in s:
            return ''
        prov, mid = s.split('/', 1)
        if not (OC_PROV_RE.match(prov) and OC_ID_RE.match(mid)):
            return ''
        for seg in re.split(r'[-_./:@]', low):
            if len(seg) >= 24 and PURE_ALNUM_RE.match(seg):
                return ''
        return s
    core = low[:-4] if low.endswith('[1m]') else low
    idx = core.rfind(':')
    if idx > 0 and core[idx + 1:] in COLON_SUFFIXES:
        core = core[:idx]
    if core.startswith('openrouter/'):
        core = core[11:]
    for p in ('anthropic/', 'openai/', 'google/'):
        if core.startswith(p):
            core = core[len(p):]
            break
    ok = (
        CLAUDE_ALIAS_RE.match(core)
        or CLAUDE_ID_RE.match(core)
        or BEDROCK_RE.match(core)
        or OPENAI_RE.match(core)
        or GEMINI_RE.match(core)
        or (agent == 'devin' and DEVIN_RE.match(low))
    )
    if not ok:
        return ''
    for seg in re.split(r'[-_./:@]', core):
        if len(seg) >= 24 and PURE_ALNUM_RE.match(seg):
            return ''
    return s

def unquote(s):
    s = s.strip()
    if len(s) >= 2 and s[0] == s[-1] and s[0] in ('"', "'"):
        return s[1:-1]
    return s

def proc_matches(pid, want_start):
    if pid <= 0:
        return False
    if want_start <= 0:
        return True
    try:
        with open(f'/proc/{pid}/stat', 'r', encoding='utf-8', errors='replace') as f:
            s = f.read(4096)
        r = s.rfind(')')
        if r < 0:
            return False
        fields = s[r + 2:].split()
        return len(fields) > 19 and int(fields[19]) == want_start
    except Exception:
        return False

def parse_codex_kv(kv, model, effort):
    if '=' not in kv:
        return model, effort
    k, v = kv.split('=', 1)
    k = k.strip()
    raw_v = unquote(v)
    if k == 'model':
        model = valid_model(raw_v)
    elif k == 'model_reasoning_effort':
        ev = raw_v.strip().lower()
        if ev in EFFORTS:
            effort = ev
    return model, effort

def parse_cmdline(argv, agent):
    model = ''
    effort = ''
    i = 1
    n = len(argv)
    while i < n:
        a = argv[i]
        if a == '--':
            break
        if a in ('--model', '-m'):
            if i + 1 < n:
                model = valid_model(argv[i + 1], agent)
                i += 2
                continue
            model = ''
            i += 1
            continue
        if a.startswith('--model='):
            model = valid_model(a[8:], agent)
            i += 1
            continue
        if a.startswith('-m='):
            model = valid_model(a[3:], agent)
            i += 1
            continue
        if agent == 'claude':
            if a in CLAUDE_OPT_VALUE_FLAGS:
                if i + 1 < n and not argv[i + 1].startswith('-'):
                    i += 2
                else:
                    i += 1
                continue
            if a in CLAUDE_VALUE_FLAGS:
                i += 2
                continue
        elif agent == 'codex':
            if a in ('-c', '--config'):
                if i + 1 < n:
                    model, effort = parse_codex_kv(argv[i + 1], model, effort)
                i += 2
                continue
            if a.startswith('-c=') or a.startswith('--config='):
                kv = a.split('=', 1)[1]
                model, effort = parse_codex_kv(kv, model, effort)
                i += 1
                continue
            if a in CODEX_VALUE_FLAGS:
                i += 2
                continue
        elif agent == 'devin':
            if a in DEVIN_OPT_VALUE_FLAGS:
                if i + 1 < n and not argv[i + 1].startswith('-'):
                    i += 2
                else:
                    i += 1
                continue
            if a in DEVIN_VALUE_FLAGS:
                i += 2
                continue
        elif agent == 'opencode':
            if a in OPENCODE_VALUE_FLAGS:
                i += 2
                continue
        elif agent == 'agy':
            if a == '--effort':
                if i + 1 < n:
                    ev = argv[i + 1].strip().lower()
                    if ev == 'extra':
                        ev = 'xhigh'
                    if ev in EFFORTS:
                        effort = ev
                    i += 2
                    continue
                i += 1
                continue
            if a.startswith('--effort='):
                ev = a[9:].strip().lower()
                if ev == 'extra':
                    ev = 'xhigh'
                if ev in EFFORTS:
                    effort = ev
                i += 1
                continue
            if a in ('-i', '--prompt-interactive', '-r', '--resume', '--add-dir', '--agent', '--conversation', '--hub-port', '--input-format', '--json-schema', '--log-file', '--mode', '--output-format', '--print-timeout', '--project', '--settings'):
                i += 2
                continue
        i += 1
    return model, effort

def read_cmdline(pid):
    try:
        with open(f'/proc/{pid}/cmdline', 'rb') as f:
            raw = f.read(65536)
    except Exception:
        return []
    if not raw:
        return []
    parts = raw.split(b'\x00')
    if parts and parts[-1] == b'':
        parts = parts[:-1]
    return [p.decode('utf-8', 'replace') for p in parts]

def main():
    agent = sys.argv[1] if len(sys.argv) > 1 else ''
    pid = int(sys.argv[2]) if len(sys.argv) > 2 and sys.argv[2].isdigit() else 0
    start = int(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[3].isdigit() else 0

    if pid <= 0 or not proc_matches(pid, start):
        return
    argv = read_cmdline(pid)
    if not argv:
        return
    model, effort = parse_cmdline(argv, agent)
    model = valid_model(model, agent)
    if not model:
        return
    if effort and effort in EFFORTS:
        sys.stdout.write(f'cmdline\t{model}\t{effort}\n')
    else:
        sys.stdout.write(f'cmdline\t{model}\n')

main()
`

// freshProcModelCommand builds a fixed read-only host command that uses
// python3 -I to read ONLY /proc/<pid>/stat and /proc/<pid>/cmdline for an
// explicit model flag (never reading /proc/<pid>/environ or any config file).
func freshProcModelCommand(agent string, pid, start int64) string {
	switch agent {
	case "claude", "codex", "agy", "opencode", "devin":
	default:
		return ""
	}
	sh := `command -v python3 >/dev/null 2>&1 || exit 3
exec python3 -I -c ` + sshx.QuoteShell(freshProcModelScript) + ` "$1" "$2" "$3"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " +
		sshx.QuoteShell(agent) + " " +
		sshx.QuoteShell(strconv.FormatInt(pid, 10)) + " " +
		sshx.QuoteShell(strconv.FormatInt(start, 10))
}

func parseFreshProcModelOutput(agent string, raw []byte) *convo.Meta {
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return nil
	}
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	parts := strings.Split(line, "\t")
	if len(parts) < 2 || len(parts) > 3 {
		return nil
	}
	if parts[0] != "cmdline" {
		return nil
	}
	model := strings.TrimSpace(parts[1])
	if !isValidProcModelForAgent(agent, model) {
		return nil
	}
	var effort string
	if len(parts) == 3 {
		effort = sanitizeFreshEffort(parts[2])
	}
	if agent == "agy" && effort == "" {
		effort = agyEffortFromModelID(model)
	}
	if agent == "devin" && effort == "" {
		effort = convo.DevinEffortOfModel(model)
	}
	return &convo.Meta{
		Model:       model,
		ModelSource: "cmdline",
		Effort:      effort,
	}
}

func freshMetaKey(b *convoBind) string {
	if b == nil {
		return ""
	}
	return b.Agent + ":" + strconv.FormatInt(b.PID, 10) + ":" + strconv.FormatInt(b.Start, 10) + ":" + b.Session
}

func (st *convoState) cachedFreshMeta(b *convoBind, now time.Time) (*convo.Meta, bool) {
	if st == nil || b == nil {
		return nil, false
	}
	if st.freshMetaFor == "" || st.freshMetaFor != freshMetaKey(b) {
		return nil, false
	}
	if st.freshMetaAt.IsZero() || now.Sub(st.freshMetaAt) >= freshMetaTTL {
		return nil, false
	}
	if st.freshMetaAt.UnixNano() <= st.freshMetaInvalidAfter.Load() {
		return nil, false
	}
	return st.freshMeta, true
}

func (st *convoState) setFreshMeta(b *convoBind, began time.Time, out *convo.Meta) {
	if st == nil || b == nil {
		return
	}
	key := freshMetaKey(b)
	st.freshMetaFor = key
	st.freshMetaAt = began
	st.freshMeta = out
	st.freshMetaPID.Store(b.PID)
	st.freshMetaStart.Store(b.Start)
	st.freshKnownMu.Lock()
	if st.freshKnownFor != key {
		st.freshKnownFor = key
		st.freshKnownModel = ""
		st.freshKnownEffort = ""
		st.freshKnownMode = ""
		st.freshKnownSwitched = false
	}
	if out != nil && out.Model != "" {
		st.freshKnownModel = out.Model
		st.freshKnownEffort = out.Effort
		if out.Mode != "" {
			st.freshKnownMode = out.Mode
		}
	} else if out != nil && out.Mode != "" {
		st.freshKnownMode = out.Mode
	}
	st.freshKnownMu.Unlock()
}

func (st *convoState) fallbackFreshKnown(b *convoBind) *convo.Meta {
	if st == nil || b == nil {
		return nil
	}
	key := freshMetaKey(b)
	st.freshKnownMu.Lock()
	defer st.freshKnownMu.Unlock()
	if st.freshKnownFor != key || (st.freshKnownModel == "" && st.freshKnownMode == "") {
		return nil
	}
	return &convo.Meta{
		Model:       st.freshKnownModel,
		ModelSource: "screen",
		Effort:      st.freshKnownEffort,
		Mode:        st.freshKnownMode,
	}
}

func (st *convoState) hasSwitchedFreshModel(b *convoBind) bool {
	if st == nil || b == nil {
		return false
	}
	key := freshMetaKey(b)
	st.freshKnownMu.Lock()
	defer st.freshKnownMu.Unlock()
	return st.freshKnownFor == key && st.freshKnownSwitched && st.freshKnownModel != ""
}

func (st *convoState) rememberFreshModelFor(b *convoBind, model, effort string) {
	if st == nil || b == nil || (model == "" && effort == "") {
		return
	}
	key := freshMetaKey(b)
	st.freshKnownMu.Lock()
	if st.freshKnownFor != key {
		st.freshKnownFor = key
		st.freshKnownModel = ""
		st.freshKnownEffort = ""
		st.freshKnownMode = ""
		st.freshKnownSwitched = false
	}
	if model != "" {
		st.freshKnownModel = model
		st.freshKnownSwitched = true
	}
	if effort != "" {
		st.freshKnownEffort = effort
	}
	st.freshKnownMu.Unlock()
}

func (s *Server) rememberFreshModel(sess *term.Session, pane string, pid, start int64, sid, model, effort string) {
	if s == nil || sess == nil || (model == "" && effort == "") {
		return
	}
	exact := convoStateKey(sess, pane)
	tmuxKey := sess.ID + "\x00"
	s.convos.mu.Lock()
	var targets []*convoState
	for k, st := range s.convos.m {
		if k == exact || k == tmuxKey || (pid > 0 && st.freshMetaPID.Load() == pid && st.freshMetaStart.Load() == start) {
			targets = append(targets, st)
		}
	}
	s.convos.mu.Unlock()
	for _, st := range targets {
		st.mu.Lock()
		b := st.bind
		st.mu.Unlock()
		if b != nil && (pid == 0 || (b.PID == pid && b.Start == start)) && (sid == "" || b.Session == sid) {
			st.rememberFreshModelFor(b, model, effort)
		}
	}
}

func (st *convoState) invalidateFreshMetaAt(nowNano int64) {
	for {
		was := st.freshMetaInvalidAfter.Load()
		if was >= nowNano || st.freshMetaInvalidAfter.CompareAndSwap(was, nowNano) {
			break
		}
	}
}

func (c *convoStates) invalidateFreshMeta(sessID, pane string, pid, start int64) {
	if c == nil {
		return
	}
	now := time.Now().UnixNano()
	exact := sessID + "\x00" + pane
	tmuxKey := sessID + "\x00"
	c.mu.Lock()
	var targets []*convoState
	for k, st := range c.m {
		if k == exact || k == tmuxKey || (pid > 0 && st.freshMetaPID.Load() == pid && st.freshMetaStart.Load() == start) {
			targets = append(targets, st)
		}
	}
	c.mu.Unlock()
	for _, st := range targets {
		st.invalidateFreshMetaAt(now)
	}
}

func (s *Server) invalidateFreshMeta(sess *term.Session, pane string, pid, start int64) {
	if s == nil || sess == nil {
		return
	}
	p := ""
	if sess.CurrentPersistence() == "herdr" || (sess.CurrentPersistence() == "tmux" && pane != "") {
		p = pane
	}
	s.convos.invalidateFreshMeta(sess.ID, p, pid, start)
}

func (s *Server) readFreshAgentScreen(ctx context.Context, sess *term.Session, b *convoBind) (string, bool) {
	if b.Pane == "" {
		return "", false
	}
	if sess.CurrentPersistence() == "herdr" {
		socket := s.herdrSocks.get(sess.ID)
		if socket == "" {
			return "", false
		}
		c, err := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
		if err != nil {
			return "", false
		}
		switch b.Agent {
		case "agy":
			scr, rerr := c.ReadPaneANSI(ctx, b.Pane, "recent", 90)
			c.Close()
			if rerr == nil {
				return scr, true
			}
			c2, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
			if derr != nil {
				return "", false
			}
			scr, rerr = c2.ReadPaneSource(ctx, b.Pane, "recent", 90)
			c2.Close()
			if rerr == nil {
				return scr, true
			}
			c3, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
			if derr != nil {
				return "", false
			}
			scr, rerr = c3.ReadPane(ctx, b.Pane, 0)
			c3.Close()
			return scr, rerr == nil
		case "codex":
			// Codex requires ANSI color to distinguish grey/dim placeholder
			// from typed drafts; if color cannot be read, skip screen source.
			scr, rerr := c.ReadPaneANSI(ctx, b.Pane, "visible", 0)
			c.Close()
			return scr, rerr == nil
		case "opencode":
			scr, rerr := c.ReadPaneANSI(ctx, b.Pane, "visible", 0)
			c.Close()
			if rerr == nil {
				return scr, true
			}
			c2, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
			if derr != nil {
				return "", false
			}
			scr, rerr = c2.ReadPane(ctx, b.Pane, 0)
			c2.Close()
			return scr, rerr == nil
		case "devin":
			scr, rerr := c.ReadPaneANSI(ctx, b.Pane, "recent", 60)
			c.Close()
			if rerr == nil {
				return scr, true
			}
			c2, derr := herdr.DialWait(ctx, sess.Client(), socket, 2*time.Second)
			if derr != nil {
				return "", false
			}
			scr, rerr = c2.ReadPane(ctx, b.Pane, 0)
			c2.Close()
			return scr, rerr == nil
		default:
			scr, rerr := c.ReadPane(ctx, b.Pane, 0)
			c.Close()
			return scr, rerr == nil
		}
	}
	switch b.Agent {
	case "agy":
		res, err := sshx.Exec(ctx, sess.Client(), agyColorScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		clean, _ := s.unwrapAndNoteAgyScreen(sess, b.Pane, res.Out)
		return string(clean), true
	case "codex", "devin", "opencode":
		res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	default:
		res, err := sshx.Exec(ctx, sess.Client(), convoScreenForSession(sess, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	}
}

func (s *Server) resolveFreshScreenMeta(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	switch b.Agent {
	case "agy", "claude", "codex", "devin", "opencode":
	default:
		return nil
	}
	scr, ok := s.readFreshAgentScreen(ctx, sess, b)
	if !ok || scr == "" {
		return nil
	}
	var model, modelName, effort, mode string
	switch b.Agent {
	case "agy":
		model, effort = agyScreenModelEffort(scr)
		mode = agyModeOnScreen(scr)
	case "claude":
		model, effort = claudeScreenModelEffort(scr)
	case "codex":
		model, effort = codexScreenModelEffort(scr)
	case "devin":
		model, effort = devinScreenModelEffort(scr)
	case "opencode":
		var rawModel string
		mode, rawModel, effort = ocScreenModelEffort(scr)
		if rawModel != "" {
			model, modelName = s.ocResolveScreenModelWithName(ctx, sess.HostID, rawModel)
		}
	}
	if model == "" && mode == "" {
		return nil
	}
	src := ""
	if model != "" {
		src = "screen"
	}
	return &convo.Meta{
		Model:       model,
		ModelName:   modelName,
		ModelSource: src,
		Effort:      effort,
		Mode:        mode,
	}
}

func (s *Server) readFreshProcModel(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	cmd := freshProcModelCommand(b.Agent, b.PID, b.Start)
	if cmd == "" {
		return nil
	}
	res, err := sshx.Exec(ctx, sess.Client(), cmd, 256, sshx.ExecOptions{})
	if err != nil {
		return nil
	}
	return parseFreshProcModelOutput(b.Agent, res.Out)
}
