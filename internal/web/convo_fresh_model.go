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

// Fresh-session (pre-first-message) model detection in priority order:
//  1. Live screen ("screen"): Antigravity status bar, Claude Code startup
//     banner (structurally framed above an empty input box), Codex bottom
//     status line (below an ANSI grey/dim placeholder input with no non-grey
//     draft text). Skipped whenever any unsent draft sits in the input box or
//     when Codex screen lacks ANSI color. Confirmed; never reads files.
//  2. Process argv ("cmdline"): /proc/<pid>/cmdline --model / -m / -c model=...
//     parsed on the host skipping known option values (handling optional-value
//     flags like --resume/-r) and stopping at "--"; only known model families
//     (<= 64 chars) pass. If a model flag is present with a rejected value,
//     detection stops (no fallback to config).
//  3. Process config ("config"): host-side python3 -I reads only the model
//     field from the process's own config directory (using HOME,
//     CLAUDE_CONFIG_DIR, CODEX_HOME from /proc/<pid>/environ on-host, never
//     returned) and Codex profile; skipped for Claude when --settings or
//     --setting-sources is passed; if a higher-priority source defines model
//     with a rejected value, detection stops without falling back.
//  4. None found: nil Meta; frontend displays "Default model" with explanation.

const (
	freshModelMaxLen = 64
	freshMetaTTL     = 4 * time.Second
)

var (
	// Known model family patterns (matched on lowercased core after optional
	// provider prefix and optional trailing "[1m]"). Mirrored verbatim in
	// freshProcModelScript on the host.
	freshFamilyClaudeAliasRe = regexp.MustCompile(`^(?:opus|sonnet|haiku|opusplan|default)$`)
	freshFamilyClaudeIDRe    = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]*(?:@[0-9]{8})?$`)
	freshFamilyBedrockRe     = regexp.MustCompile(`^(?:(?:us|eu|apac|global)\.)?anthropic\.claude-[a-z0-9][a-z0-9.-]*(?:-v[0-9]+:[0-9]+)?$`)
	freshFamilyOpenAIRe      = regexp.MustCompile(`^(?:gpt-[a-z0-9][a-z0-9.-]*|o[0-9]+(?:-[a-z0-9][a-z0-9.-]*)?|codex-[a-z0-9][a-z0-9.-]*)$`)
	freshFamilyGeminiRe      = regexp.MustCompile(`^gemini-[a-z0-9][a-z0-9.-]*$`)

	freshHasLetterRe = regexp.MustCompile(`[A-Za-z]`)
	freshPureAlnumRe = regexp.MustCompile(`^[A-Za-z0-9]+$`)

	freshSecretPrefixes = []string{
		"sk-", "sk_", "ghp_", "github_pat_", "xox", "akia", "aiza", "eyj",
	}

	// Claude Code startup banner: both version line and model line sit inside
	// the same mascot block-element frame (U+2580..U+259F) or box frame (╭/│).
	claudeMascotVerRe  = regexp.MustCompile(`^[ \t]*[\x{2580}-\x{259F}][\x{2580}-\x{259F} \t]*[ \t]{2,}Claude Code v\d`)
	claudeMascotLineRe = regexp.MustCompile(`^[ \t]*[\x{2580}-\x{259F}][\x{2580}-\x{259F} \t]*[ \t]{2,}(.+)$`)
	claudeBoxVerRe     = regexp.MustCompile(`\bClaude Code v\d`)
	codexScreenModelRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._:/ -]{0,63}$`)

	freshEffortAllowed = map[string]bool{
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

// isValidProcModel enforces the P1 known-model-family allowlist (identical to
// valid_model in freshProcModelScript on the host):
//   - total length 1..64, case-insensitive, optional trailing "[1m]"
//   - optional provider prefix: "openrouter/" and/or one of "anthropic/",
//     "openai/", "google/"
//   - core must match one of the known families: Claude aliases/IDs (including
//     Vertex @YYYYMMDD), Bedrock anthropic.claude-... (never ARN), OpenAI/Codex
//     (gpt-/o<digit>/codex-), or Gemini (gemini-)
//   - no [-_./:@]-separated pure-alphanumeric segment of length >= 24.
func isValidProcModel(s string) bool {
	if s == "" || len(s) > freshModelMaxLen {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f {
			return false
		}
	}
	low := strings.ToLower(s)
	core := strings.TrimSuffix(low, "[1m]")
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
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	if agyIdleInput(plain) != nil {
		return "", ""
	}
	m, eff := agyStatusModelEffort(plain)
	m = strings.TrimSpace(m)
	if !isSafeScreenModel(m) {
		return "", ""
	}
	return m, sanitizeFreshEffort(eff)
}

// claudeInputTopLine returns the line index of the top horizontal rule of
// Claude Code's input box (matching idleInput's exact box detection).
func claudeInputTopLine(lines []string) int {
	for i := len(lines) - 2; i >= 1; i-- {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "❯") || !boxTop(lines[i-1]) {
			continue
		}
		top := strings.TrimRight(lines[i-1], " \r")
		for j := i + 1; j < len(lines) && j <= i+inputLinesMost; j++ {
			if boxFoot(top, strings.TrimRight(lines[j], " \r")) {
				return i - 1
			}
		}
	}
	return -1
}

func extractClaudeBannerModel(rest string) string {
	rest = strings.TrimSpace(rest)
	dot := strings.IndexRune(rest, '·')
	if dot <= 0 {
		return ""
	}
	cand := strings.TrimSpace(rest[:dot])
	if !isSafeScreenModel(cand) {
		return ""
	}
	low := strings.ToLower(cand)
	if strings.HasPrefix(low, "new sessions:") {
		return ""
	}
	if strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "~/") || strings.HasPrefix(cand, "./") {
		return ""
	}
	first := cand[0]
	if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
		return ""
	}
	return cand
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
// banner strictly above an idle, draft-free input box. Version line and model
// line must sit inside the same startup banner frame (mascot block-element
// frame or box frame); unframed text or drafts are never matched.
func claudeScreenModel(screen string) string {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screen), "")
	if idleInput(plain) != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(plain, "\n"), "\n")
	boxTopIdx := claudeInputTopLine(lines)
	if boxTopIdx <= 0 {
		return ""
	}
	for i := 0; i < boxTopIdx; i++ {
		trimmed := strings.TrimSpace(lines[i])
		// Stop before any user prompt history above the input box so pasted
		// message content can never spoof the startup banner.
		if strings.HasPrefix(trimmed, "❯") {
			break
		}
		// Pattern A: mascot block-element banner (both version and model line
		// share the mascot column).
		if i+1 < boxTopIdx && claudeMascotVerRe.MatchString(lines[i]) {
			if m := claudeMascotLineRe.FindStringSubmatch(lines[i+1]); m != nil {
				if model := extractClaudeBannerModel(m[1]); model != "" {
					return model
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
				if model := extractClaudeBannerModel(stripClaudeMascotPrefix(jInner)); model != "" {
					return model
				}
			}
		}
	}
	return ""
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
// (e.g. "gemini-4-neon-high" -> "high"), matching internal/convo/agy.go.
func agyEffortFromModelID(model string) string {
	low := strings.ToLower(strings.TrimSpace(model))
	for _, lvl := range []string{"xhigh", "medium", "high", "low", "max"} {
		if strings.HasSuffix(low, "-"+lvl) {
			return lvl
		}
	}
	return ""
}

// freshProcModelScript runs on the host under `python3 -I` (isolated mode).
// It inspects ONLY the bound process's /proc/<pid>/cmdline (Source 2) and, if
// no CLI flag sets the model (and Claude did not pass --settings or
// --setting-sources), reads ONLY the configured model field from that
// process's config file using HOME / CLAUDE_CONFIG_DIR / CODEX_HOME from
// /proc/<pid>/environ (Source 3). Whenever a higher-priority source specifies
// a model field whose value is rejected by the known-model-family allowlist,
// detection stops immediately without falling back to any lower-priority
// source. Environment variables, secrets, rejected values, and raw config
// contents are never printed — stdout is at most one short line:
//
//	<source>\t<model>[\t<effort>]\n
//
// where <source> is "cmdline" or "config" and <model> matches the known-family
// allowlist (<= 64 chars).
const freshProcModelScript = `import json, os, re, sys

EFFORTS = {'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'}
CLAUDE_ALIAS_RE = re.compile(r'^(?:opus|sonnet|haiku|opusplan|default)$')
CLAUDE_ID_RE = re.compile(r'^claude-[a-z0-9][a-z0-9.-]*(?:@[0-9]{8})?$')
BEDROCK_RE = re.compile(r'^(?:(?:us|eu|apac|global)\.)?anthropic\.claude-[a-z0-9][a-z0-9.-]*(?:-v[0-9]+:[0-9]+)?$')
OPENAI_RE = re.compile(r'^(?:gpt-[a-z0-9][a-z0-9.-]*|o[0-9]+(?:-[a-z0-9][a-z0-9.-]*)?|codex-[a-z0-9][a-z0-9.-]*)$')
GEMINI_RE = re.compile(r'^gemini-[a-z0-9][a-z0-9.-]*$')
PURE_ALNUM_RE = re.compile(r'^[a-z0-9]+$')

CLAUDE_VALUE_FLAGS = {
    '--system-prompt', '--system-prompt-file',
    '--append-system-prompt', '--append-system-prompt-file',
    '--settings', '--setting-sources',
    '--name', '--agent', '--agents', '--fallback-model', '--effort',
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
    '-C', '--cd', '-s', '--sandbox', '-a', '--ask-for-approval',
    '-i', '--image', '--add-dir', '--local-provider',
}

def clean_small(s):
    if not isinstance(s, str):
        return ''
    s = s.strip()
    if not s or len(s) > 200:
        return ''
    for ch in s:
        o = ord(ch)
        if o < 32 or o == 127:
            return ''
    return s

def valid_model(s):
    if not isinstance(s, str):
        return ''
    s = s.strip()
    if not s or len(s) > 64:
        return ''
    for ch in s:
        o = ord(ch)
        if o < 33 or o == 127:
            return ''
    low = s.lower()
    core = low[:-4] if low.endswith('[1m]') else low
    if core.startswith('openrouter/'):
        core = core[11:]
    for p in ('anthropic/', 'openai/', 'google/'):
        if core.startswith(p):
            core = core[len(p):]
            break
    if not (
        CLAUDE_ALIAS_RE.match(core)
        or CLAUDE_ID_RE.match(core)
        or BEDROCK_RE.match(core)
        or OPENAI_RE.match(core)
        or GEMINI_RE.match(core)
    ):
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

def parse_codex_kv(kv, model, effort, profile, saw_model):
    if '=' not in kv:
        return model, effort, profile, saw_model
    k, v = kv.split('=', 1)
    k = k.strip()
    raw_v = unquote(v)
    if k == 'model':
        saw_model = True
        model = valid_model(raw_v)
    elif k == 'model_reasoning_effort':
        ev = clean_small(raw_v).lower()
        if ev in EFFORTS:
            effort = ev
    elif k == 'profile':
        pv = clean_small(raw_v)
        if pv:
            profile = pv
    return model, effort, profile, saw_model

def parse_cmdline(argv, agent):
    model = ''
    effort = ''
    profile = ''
    saw_model = False
    skip_config = False
    i = 1
    n = len(argv)
    while i < n:
        a = argv[i]
        if a == '--':
            break
        if a in ('--model', '-m'):
            saw_model = True
            if i + 1 < n:
                model = valid_model(argv[i + 1])
                i += 2
                continue
            model = ''
            i += 1
            continue
        if a.startswith('--model='):
            saw_model = True
            model = valid_model(a[8:])
            i += 1
            continue
        if a.startswith('-m='):
            saw_model = True
            model = valid_model(a[3:])
            i += 1
            continue
        if agent == 'claude':
            if a in ('--settings', '--setting-sources'):
                skip_config = True
                i += 2
                continue
            if a.startswith('--settings=') or a.startswith('--setting-sources='):
                skip_config = True
                i += 1
                continue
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
                    model, effort, profile, saw_model = parse_codex_kv(argv[i + 1], model, effort, profile, saw_model)
                i += 2
                continue
            if a.startswith('-c=') or a.startswith('--config='):
                kv = a.split('=', 1)[1]
                model, effort, profile, saw_model = parse_codex_kv(kv, model, effort, profile, saw_model)
                i += 1
                continue
            if a in ('-p', '--profile'):
                if i + 1 < n:
                    pv = clean_small(argv[i + 1])
                    if pv:
                        profile = pv
                i += 2
                continue
            if a.startswith('--profile=') or a.startswith('-p='):
                pv = clean_small(a.split('=', 1)[1])
                if pv:
                    profile = pv
                i += 1
                continue
            if a in CODEX_VALUE_FLAGS:
                i += 2
                continue
        i += 1
    return model, effort, profile, saw_model, skip_config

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

def read_proc_env_vars(pid, keys):
    out = {}
    if pid <= 0:
        return out
    try:
        with open(f'/proc/{pid}/environ', 'rb') as f:
            raw = f.read(262144)
    except Exception:
        return out
    wanted = {k.encode('ascii') + b'=': k for k in keys}
    for item in raw.split(b'\x00'):
        for prefix, k in wanted.items():
            if k not in out and item.startswith(prefix):
                val = item[len(prefix):].decode('utf-8', 'replace')
                if val and '\n' not in val and '\r' not in val and '\x00' not in val:
                    out[k] = val
                break
    return out

def resolve_proc_dir(pid, raw_val, default_dir):
    if not raw_val:
        return default_dir
    if os.path.isabs(raw_val):
        return raw_val
    if pid > 0:
        try:
            pcwd = os.readlink(f'/proc/{pid}/cwd')
            if os.path.isabs(pcwd):
                return os.path.join(pcwd, raw_val)
        except Exception:
            pass
    return default_dir

def strip_toml_comment(s):
    in_dq = False
    in_sq = False
    esc = False
    for idx, ch in enumerate(s):
        if esc:
            esc = False
            continue
        if in_dq:
            if ch == '\\':
                esc = True
            elif ch == '"':
                in_dq = False
        elif in_sq:
            if ch == "'":
                in_sq = False
        else:
            if ch == '"':
                in_dq = True
            elif ch == "'":
                in_sq = True
            elif ch == '#':
                return s[:idx]
    return s

def parse_toml_basic(raw):
    top = {}
    profiles = {}
    cur_prof = None
    in_top = True
    for line in raw.splitlines():
        s = strip_toml_comment(line).strip()
        if not s:
            continue
        if s.startswith('[') and s.endswith(']'):
            hdr = s[1:-1].strip()
            in_top = False
            cur_prof = None
            m = re.match(r'^profiles\.(.+)$', hdr)
            if m:
                pk = m.group(1).strip()
                if '.' not in pk or (len(pk) >= 2 and pk[0] == pk[-1] and pk[0] in ('"', "'")):
                    cur_prof = unquote(pk)
                    profiles.setdefault(cur_prof, {})
            continue
        if '=' not in s:
            continue
        k, v = s.split('=', 1)
        k = k.strip()
        if k not in ('model', 'profile', 'model_reasoning_effort'):
            continue
        v = v.strip()
        if len(v) >= 2 and ((v[0] == '"' and v[-1] == '"') or (v[0] == "'" and v[-1] == "'")):
            if v[0] == '"':
                try:
                    val = json.loads(v)
                except Exception:
                    val = v[1:-1]
            else:
                val = v[1:-1]
        else:
            continue
        if in_top:
            top[k] = val
        elif cur_prof is not None:
            profiles[cur_prof][k] = val
    top['profiles'] = profiles
    return top

def parse_codex_toml(path):
    try:
        with open(path, 'r', encoding='utf-8', errors='replace') as f:
            raw = f.read(262144)
    except Exception:
        return {}
    try:
        import tomllib
        d = tomllib.loads(raw)
        if isinstance(d, dict):
            return d
    except Exception:
        pass
    return parse_toml_basic(raw)

def read_json_model_field(path):
    try:
        with open(path, 'r', encoding='utf-8', errors='replace') as f:
            raw = f.read(262144)
        d = json.loads(raw)
    except Exception:
        return False, ''
    if not isinstance(d, dict):
        return False, ''
    raw_m = d.get('model')
    if not isinstance(raw_m, str) or not raw_m.strip():
        return False, ''
    return True, valid_model(raw_m)

def read_opencode_cfg_model(cwd, proc_home):
    paths = []
    if isinstance(cwd, str) and cwd:
        paths += [os.path.join(cwd, 'opencode.json'), os.path.join(cwd, 'opencode.jsonc')]
    xdg = os.environ.get('XDG_CONFIG_HOME') or os.path.join(proc_home, '.config')
    for n in ('opencode.json', 'opencode.jsonc', 'config.json'):
        paths.append(os.path.join(xdg, 'opencode', n))
    for p in paths:
        try:
            with open(p, 'r', encoding='utf-8') as f:
                raw = f.read(65536)
        except Exception:
            continue
        raw = re.sub(r'"(?:\\.|[^"\\])*"|//[^\n]*|/\*[\s\S]*?\*/', lambda m: m.group(0) if m.group(0).startswith('"') else '', raw)
        raw = re.sub(r',(\s*[}\]])', r'\1', raw)
        try:
            d = json.loads(raw)
        except Exception:
            continue
        if isinstance(d, dict):
            raw_m = d.get('model')
            if isinstance(raw_m, str) and raw_m.strip():
                m = valid_model(raw_m)
                return m if (m and '/' in m) else ''
            ag = d.get('agent')
            if isinstance(ag, dict) and isinstance(ag.get('build'), dict):
                raw_bm = ag['build'].get('model')
                if isinstance(raw_bm, str) and raw_bm.strip():
                    bm = valid_model(raw_bm)
                    return bm if (bm and '/' in bm) else ''
    return ''

def emit(src, model, effort=''):
    model = valid_model(model)
    if not model:
        return
    if effort and effort.lower() in EFFORTS:
        sys.stdout.write(f'{src}\t{model}\t{effort.lower()}\n')
    else:
        sys.stdout.write(f'{src}\t{model}\n')

def main():
    agent = sys.argv[1] if len(sys.argv) > 1 else ''
    pid = int(sys.argv[2]) if len(sys.argv) > 2 and sys.argv[2].isdigit() else 0
    start = int(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[3].isdigit() else 0
    cwd = sys.argv[4] if len(sys.argv) > 4 else ''

    if pid > 0 and not proc_matches(pid, start):
        return

    cmd_model, cmd_effort, cmd_profile, saw_model, skip_config = ('', '', '', False, False)
    if pid > 0:
        argv = read_cmdline(pid)
        if argv:
            cmd_model, cmd_effort, cmd_profile, saw_model, skip_config = parse_cmdline(argv, agent)
            if saw_model:
                if cmd_model and (agent != 'opencode' or '/' in cmd_model):
                    emit('cmdline', cmd_model, cmd_effort)
                return

    if agent == 'claude' and skip_config:
        return

    penv = read_proc_env_vars(pid, ('HOME', 'CLAUDE_CONFIG_DIR', 'CODEX_HOME'))
    proc_home = penv.get('HOME', '')
    if not proc_home or not os.path.isabs(proc_home):
        proc_home = os.path.expanduser('~')

    if agent == 'claude':
        cfg_dir = resolve_proc_dir(pid, penv.get('CLAUDE_CONFIG_DIR', ''), os.path.join(proc_home, '.claude'))
        paths = []
        if cwd:
            paths += [os.path.join(cwd, '.claude', 'settings.local.json'), os.path.join(cwd, '.claude', 'settings.json')]
        paths += [os.path.join(cfg_dir, 'settings.local.json'), os.path.join(cfg_dir, 'settings.json')]
        for p in paths:
            present, m = read_json_model_field(p)
            if present:
                if m:
                    emit('config', m)
                return
    elif agent == 'codex':
        codex_home = resolve_proc_dir(pid, penv.get('CODEX_HOME', ''), os.path.join(proc_home, '.codex'))
        data = parse_codex_toml(os.path.join(codex_home, 'config.toml'))
        if isinstance(data, dict):
            prof = cmd_profile or clean_small(data.get('profile'))
            psec = None
            profs = data.get('profiles')
            if prof and isinstance(profs, dict) and isinstance(profs.get(prof), dict):
                psec = profs[prof]
            e = cmd_effort or (clean_small(psec.get('model_reasoning_effort')) if psec else '') or clean_small(data.get('model_reasoning_effort'))
            raw_pm = psec.get('model') if psec else None
            if isinstance(raw_pm, str) and raw_pm.strip():
                m = valid_model(raw_pm)
                if m:
                    emit('config', m, e)
                return
            raw_tm = data.get('model')
            if isinstance(raw_tm, str) and raw_tm.strip():
                m = valid_model(raw_tm)
                if m:
                    emit('config', m, e)
                return
    elif agent == 'agy':
        present, m = read_json_model_field(os.path.join(proc_home, '.gemini', 'antigravity-cli', 'settings.json'))
        if present and m:
            emit('config', m)
            return
    elif agent == 'opencode':
        m = read_opencode_cfg_model(cwd, proc_home)
        if m:
            emit('config', m)
            return

main()
`

// freshProcModelCommand builds a fixed read-only host command that uses
// python3 -I to read /proc/<pid>/cmdline and, if needed, only a known-family
// model field of the process's config file (resolving HOME / CLAUDE_CONFIG_DIR
// / CODEX_HOME from /proc/<pid>/environ on the host without ever returning env
// vars or config contents).
func freshProcModelCommand(agent string, pid, start int64, cwd string) string {
	switch agent {
	case "claude", "codex", "agy", "opencode":
	default:
		return ""
	}
	sh := `command -v python3 >/dev/null 2>&1 || exit 3
exec python3 -I -c ` + sshx.QuoteShell(freshProcModelScript) + ` "$1" "$2" "$3" "$4"`
	return "sh -c " + sshx.QuoteShell(sh) + " corral " +
		sshx.QuoteShell(agent) + " " +
		sshx.QuoteShell(strconv.FormatInt(pid, 10)) + " " +
		sshx.QuoteShell(strconv.FormatInt(start, 10)) + " " +
		sshx.QuoteShell(cwd)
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
	src := parts[0]
	if src != "cmdline" && src != "config" {
		return nil
	}
	model := strings.TrimSpace(parts[1])
	if !isValidProcModel(model) {
		return nil
	}
	if agent == "opencode" {
		p, id, ok := splitOpenCodeModelRef(model)
		if !ok {
			return nil
		}
		model = p + "/" + id
	}
	var effort string
	if len(parts) == 3 {
		effort = sanitizeFreshEffort(parts[2])
	}
	if agent == "agy" && effort == "" {
		effort = agyEffortFromModelID(model)
	}
	return &convo.Meta{
		Model:       model,
		ModelSource: src,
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
	st.freshMetaFor = freshMetaKey(b)
	st.freshMetaAt = began
	st.freshMeta = out
	st.freshMetaPID.Store(b.PID)
	st.freshMetaStart.Store(b.Start)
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
	if sess.Persistence == "herdr" {
		p = pane
	}
	s.convos.invalidateFreshMeta(sess.ID, p, pid, start)
}

func (s *Server) readFreshAgentScreen(ctx context.Context, sess *term.Session, b *convoBind) (string, bool) {
	if b.Pane == "" {
		return "", false
	}
	if sess.Persistence == "herdr" {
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
			scr, rerr := c.ReadPaneSource(ctx, b.Pane, "recent", 60)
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
		case "codex":
			// Codex requires ANSI color to distinguish grey/dim placeholder
			// from typed drafts; if color cannot be read, skip screen source.
			scr, rerr := c.ReadPaneANSI(ctx, b.Pane, "visible", 0)
			c.Close()
			return scr, rerr == nil
		default:
			scr, rerr := c.ReadPane(ctx, b.Pane, 0)
			c.Close()
			return scr, rerr == nil
		}
	}
	switch b.Agent {
	case "agy":
		res, err := sshx.Exec(ctx, sess.Client(), agyScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	case "codex":
		res, err := sshx.Exec(ctx, sess.Client(), convoColorScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	default:
		res, err := sshx.Exec(ctx, sess.Client(), convoScreenCommand(sess.Persistence, b.Pane, ""), 256<<10, sshx.ExecOptions{})
		if err != nil {
			return "", false
		}
		return string(res.Out), true
	}
}

func (s *Server) resolveFreshScreenMeta(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	switch b.Agent {
	case "agy", "claude", "codex":
	default:
		return nil
	}
	scr, ok := s.readFreshAgentScreen(ctx, sess, b)
	if !ok || scr == "" {
		return nil
	}
	var model, effort string
	switch b.Agent {
	case "agy":
		model, effort = agyScreenModelEffort(scr)
	case "claude":
		model = claudeScreenModel(scr)
	case "codex":
		model, effort = codexScreenModelEffort(scr)
	}
	if model == "" {
		return nil
	}
	return &convo.Meta{
		Model:       model,
		ModelSource: "screen",
		Effort:      effort,
	}
}

func (s *Server) readFreshProcModel(ctx context.Context, sess *term.Session, b *convoBind) *convo.Meta {
	cmd := freshProcModelCommand(b.Agent, b.PID, b.Start, b.cwd)
	if cmd == "" {
		return nil
	}
	res, err := sshx.Exec(ctx, sess.Client(), cmd, 256, sshx.ExecOptions{})
	if err != nil {
		return nil
	}
	return parseFreshProcModelOutput(b.Agent, res.Out)
}
