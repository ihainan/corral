//go:build linux

package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
)

// Screen-parsing and digest helpers ported verbatim from convoGated's awk/sed
// pipelines (convo_view.go, convo_panel.go, convo_card.go,
// convo_opencode_input.go, convo_agy_input.go).

const claudeOwnerFoot = 12

var (
	// Claude owner / box / palette patterns (convo_view.go).
	ownerRuleRe        = regexp.MustCompile(`^[ \t]*(?:────────|━━━━━━━━)`)
	ownerPromptRe      = regexp.MustCompile(`^[ \t]*❯`)
	ownerShellPromptRe = regexp.MustCompile(`^[ \t]*!(?:[ \t\x{00a0}]|$)`)
	ownerShellPastedRe = regexp.MustCompile(`^!\[Pastedtext#[0-9]+\+([0-9]+)lines?\]$`)
	ownerOtherMainRe   = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?◯ main(?:[ \t]|$)`)
	ownerStopMainRe    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?◯ main[ \t]*$`)
	ownerListCursorRe  = regexp.MustCompile(`^[ \t]*❯[ \t]+(?:◯|●) `)
	ownerAgentRowRe    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:◯|●) [^ \t]+(?:[ \t][ \t]+.*|[ \t]*)$`)
	ownerMainRowRe     = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:◯|●) main[ \t]*$`)
	ownerChoiceRe      = regexp.MustCompile(`^[ \t]*[0-9]+\.[ \t]`)
	ownerPlaceholderRe = regexp.MustCompile(`^Message @[A-Za-z0-9_.:-]+…?…$`)

	paletteLeadingPromptRe = regexp.MustCompile(`^[ \t]*(?:❯[ \t]*)?`)
	paletteCmdRe           = regexp.MustCompile(`^/[A-Za-z0-9_-]+(?:[ \t]|$)`)
	paletteStopRe          = regexp.MustCompile(`^(?:❯|[0-9]+\.)`)

	// Steady / panel / look digest patterns (convo_panel.go).
	panelSGRRe     = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	blinkingMarkRe = regexp.MustCompile(`(?m)^([ \t]*)(?:●|⏺)`)
	spinnerLineRe  = regexp.MustCompile(`(?m)^(?:\*|·|✢|✳|✶|✻|✽) (?:[A-Za-z0-9 -]*….*|Waiting for [0-9]+ background (?:task|agent|shell)s?.*)$`)
	agentRowRe     = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]`)
	agentMainRe    = regexp.MustCompile(`^[ \t]*(?:❯[ \t]+)?(?:●|◯)[ \t]+main[ \t]*$`)
	rowAgeRe       = regexp.MustCompile(`[ \t]+[0-9]+[hms][ \t]*$`)
	blankLineRe    = regexp.MustCompile(`^[ \t]*$`)

	ocSpinnerRe = regexp.MustCompile(`(?m)^([ \t]*┃[ \t]+)[\x{2800}-\x{28FF}]`)
	ocBarRe     = regexp.MustCompile(`(?m)^([ \t]*)[⬝■]+ `)

	// Card region patterns (convo_card.go).
	cardSGRRe    = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	cardRuleRe   = regexp.MustCompile(`^[ \t\f]*[─━]{8}`)
	cardChoiceRe = regexp.MustCompile(`^[ \t\f]*[0-9]+\.[ \t\f]`)

	// Image placeholder check for taken() with haspic.
	claudeImageTagRe = regexp.MustCompile(`(?s)\[Image #[0-9].*\]`)
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// tailNonBlankLines mirrors convoGated's screen() awk:
//
//	printf '%s\n' "$s" | awk -v n="$rd" '{ a[NR] = $0 } NF { last = NR } END { for (i = last - n + 1; i <= last; i++) if (i > 0) print a[i] }'
//
// where $s has already had trailing newlines stripped by shell command substitution.
func tailNonBlankLines(raw string, rd int) []byte {
	if rd <= 0 {
		return nil
	}
	s := strings.TrimRight(raw, "\n")
	lines := strings.Split(s, "\n")
	last := 0 // 1-indexed matching awk NR
	for i, l := range lines {
		if hasAwkFields(l) {
			last = i + 1
		}
	}
	if last == 0 {
		return nil
	}
	start := last - rd + 1
	if start < 1 {
		start = 1
	}
	var b bytes.Buffer
	for i := start; i <= last; i++ {
		b.WriteString(lines[i-1])
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// hasAwkFields reports whether s has at least one whitespace-separated field
// under POSIX awk's default FS=" " (spaces and tabs).
func hasAwkFields(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return true
		}
	}
	return false
}

func ownerSqueeze(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

func ownerAgents(foot []string) []bool {
	mask := make([]bool, len(foot))
	for k := 0; k < len(foot); {
		if !ownerAgentRowRe.MatchString(foot[k]) {
			k++
			continue
		}
		e, hasMain := k, false
		for e < len(foot) && ownerAgentRowRe.MatchString(foot[e]) {
			hasMain = hasMain || ownerMainRowRe.MatchString(foot[e])
			e++
		}
		for x := k; x < e && hasMain; x++ {
			mask[x] = true
		}
		k = e
	}
	return mask
}

func ownerModeLine(l string) bool {
	t := strings.TrimLeft(l, " \t\u00a0")
	return strings.HasPrefix(t, "⏵") || strings.HasPrefix(t, "⏸") || strings.HasPrefix(ownerSqueeze(l), "?forshortcuts")
}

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

func ownerBoxStatus(foot []string, agents []bool) bool {
	return ownerModeLine(ownerKeysLine(foot, agents))
}

func ownerPlaceholder(box []string) bool {
	parts := make([]string, 0, len(box))
	for k, l := range box {
		if k == 0 {
			l = ownerPromptRe.ReplaceAllString(l, "")
		}
		if l = strings.Trim(l, " \t\u00a0"); l != "" {
			parts = append(parts, l)
		}
	}
	return ownerPlaceholderRe.MatchString(strings.Join(parts, " "))
}

func ownerShellFooter(said string) bool {
	return strings.Contains(said, "!forshellmode") || strings.Contains(said, "pasteagaintoexpand")
}

func ownerShellFootLine(l string) bool {
	sq := ownerSqueeze(l)
	return strings.HasPrefix(sq, "!forshellmode") || strings.HasPrefix(sq, "pasteagaintoexpand")
}

// claudeOwnerFor mirrors claudeOwnerAwk with optional want text for "!"
// shell-mode matching (convo_view.go).
func claudeOwnerFor(osStr string, after bool, want string) string {
	bang := after && strings.HasPrefix(want, "!")
	wantSq := ""
	wantNL := 0
	if bang {
		wantSq = claudeBoxSqueeze(want)
		wantNL = strings.Count(strings.TrimRight(strings.ReplaceAll(want, "\r", ""), "\n"), "\n")
	}
	lines := strings.Split(osStr, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	n := len(lines)
	for n > 0 && ownerSqueeze(lines[n-1]) == "" {
		n--
	}
	for i := n - 1; i >= 1; i-- {
		isMain := ownerPromptRe.MatchString(lines[i])
		isShell := !isMain && ownerShellPromptRe.MatchString(lines[i])
		if (!isMain && !isShell) || !ownerRuleRe.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < n; j++ {
			if ownerRuleRe.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		foot := lines[end+1 : n]
		var saidB strings.Builder
		for _, l := range foot {
			saidB.WriteString(ownerSqueeze(l))
		}
		said := saidB.String()
		if isShell && !ownerShellFooter(said) {
			continue
		}
		for _, l := range foot {
			if ownerOtherMainRe.MatchString(l) {
				return "subagent"
			}
		}
		agents := ownerAgents(foot)
		hover := ownerBoxStatus(foot, agents) || (isShell && ownerShellFootLine(ownerKeysLine(foot, agents)))
		for k, l := range foot {
			if ownerListCursorRe.MatchString(l) && !(hover && agents[k]) {
				return "list"
			}
		}
		if strings.Contains(said, "↑/↓toselect") {
			return "list"
		}
		if strings.Contains(said, "entertoreturn") {
			return "sessions"
		}
		other := 0
		for k, l := range foot {
			if (strings.Contains(l, "❯") && !(hover && agents[k])) || ownerChoiceRe.MatchString(l) {
				return "none"
			}
			if !agents[k] {
				other++
			}
		}
		if strings.Contains(said, "Esctocancel") || strings.Contains(said, "Entertoselect") || strings.Contains(said, "Entertoconfirm") {
			return "none"
		}
		if other > claudeOwnerFoot {
			return "none"
		}
		if isShell {
			if !bang {
				return "none"
			}
			var boxB strings.Builder
			for j := i; j < end; j++ {
				boxB.WriteString(ownerSqueeze(lines[j]))
			}
			got := boxB.String()
			if got == wantSq {
				return "main"
			}
			if m := ownerShellPastedRe.FindStringSubmatch(got); m != nil {
				pn, _ := strconv.Atoi(m[1])
				if wantNL > 0 && (pn == wantNL || pn == wantNL+1) {
					return "main"
				}
			}
			return "none"
		}
		shown := false
		for k, l := range foot {
			if agents[k] && ownerMainRowRe.MatchString(l) && strings.Contains(l, "●") {
				shown = true
			}
		}
		if !after && !shown {
			if ownerPlaceholder(lines[i:end]) {
				return "subagent"
			}
			var boxB strings.Builder
			for j := i; j < end; j++ {
				t := lines[j]
				if j == i {
					t = ownerPromptRe.ReplaceAllString(t, "")
				}
				boxB.WriteString(ownerSqueeze(t))
			}
			if boxB.String() == "describeataskforanewsession" {
				return "sessions"
			}
		}
		return "main"
	}
	return "none"
}

// claudeHasOtherMainLine mirrors the stop-gate awk check:
// `/^[ \t]*(❯[ \t]+)?◯ main[ \t]*$/ { f = 1 } END { exit !f }`.
func claudeHasOtherMainLine(osStr string) bool {
	for _, l := range strings.Split(osStr, "\n") {
		if ownerStopMainRe.MatchString(l) {
			return true
		}
	}
	return false
}

// claudePalette mirrors claudePaletteAwk on `printf '%s\n' "$os"`.
func claudePalette(osStr string) bool {
	count := 0
	indent := 0
	for _, rawLine := range strings.Split(osStr, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if blankLineRe.MatchString(line) {
			continue
		}
		if isPaletteRuleOnly(line) {
			continue
		}
		text := paletteLeadingPromptRe.ReplaceAllString(line, "")
		if paletteCmdRe.MatchString(text) {
			count++
			indent = firstNonSpaceByte(line)
			continue
		}
		if count > 0 && firstNonSpaceByte(line) > indent && !paletteStopRe.MatchString(text) {
			continue
		}
		count = 0
	}
	return count > 0
}

func isPaletteRuleOnly(s string) bool {
	for _, r := range s {
		if r != '─' && r != '━' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func firstNonSpaceByte(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return i
		}
	}
	return -1
}

// claudeBoxText mirrors claudeBoxAwk on `printf '%s\n' "$bs"` (where bs already
// had trailing newlines stripped by shell command substitution).
// Returns (textWithoutTrailingNewline, found).
func claudeBoxText(bs string) (string, bool) {
	return claudeBoxTextFor(bs, false)
}

// claudeBoxTextFor mirrors claudeBoxAwk with optional bang=true (for "!"
// shell-mode boxes in boxRead after pasting a "!" command).
func claudeBoxTextFor(bs string, bang bool) (string, bool) {
	lines := strings.Split(bs, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	for i := len(lines) - 1; i >= 1; i-- {
		isMain := ownerPromptRe.MatchString(lines[i])
		isShell := !isMain && bang && ownerShellPromptRe.MatchString(lines[i])
		if (!isMain && !isShell) || !ownerRuleRe.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if ownerRuleRe.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		if isShell {
			var footB strings.Builder
			for j := end + 1; j < len(lines); j++ {
				footB.WriteString(ownerSqueeze(lines[j]))
			}
			if !ownerShellFooter(footB.String()) {
				continue
			}
		}
		var b strings.Builder
		for j := i; j < end; j++ {
			t := lines[j]
			if j == i {
				if isShell {
					t = strings.TrimPrefix(strings.TrimLeft(t, " \t"), "!")
				} else {
					t = ownerPromptRe.ReplaceAllString(t, "")
				}
			}
			if j > i {
				b.WriteByte('\n')
			}
			norm := strings.Join(strings.FieldsFunc(t, func(r rune) bool {
				return r == ' ' || r == '\t' || r == '\u00a0'
			}), " ")
			if j == i && isShell {
				b.WriteString("\t!")
			}
			b.WriteString(norm)
		}
		return b.String(), true
	}
	return "", false
}

// claudeBoxDigest mirrors `printf '%s\n' "$bs" | awk 'BOXAWK' | sha256sum`.
func claudeBoxDigest(bs string) string {
	txt, ok := claudeBoxText(bs)
	if !ok {
		return sha256Hex(nil)
	}
	return sha256Hex([]byte(txt + "\n"))
}

// claudeBoxRawText mirrors claudeBoxRawAwk on `printf '%s\n' "$bs"`: extracts
// the bottom ❯ input box while preserving internal consecutive spaces and
// leading indentation (stripping only the prompt prefix plus at most one
// separator space/NBSP on row 0 and right-edge padding spaces).
func claudeBoxRawText(bs string) (string, bool) {
	lines := strings.Split(bs, "\n")
	for k, l := range lines {
		lines[k] = strings.TrimSuffix(l, "\r")
	}
	for i := len(lines) - 1; i >= 1; i-- {
		if !ownerPromptRe.MatchString(lines[i]) || !ownerRuleRe.MatchString(lines[i-1]) {
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if ownerRuleRe.MatchString(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		var b strings.Builder
		for j := i; j < end; j++ {
			t := lines[j]
			if j == i {
				t = ownerPromptRe.ReplaceAllString(t, "")
				if strings.HasPrefix(t, "\u00a0") {
					t = t[len("\u00a0"):]
				} else if strings.HasPrefix(t, " ") {
					t = t[1:]
				}
			}
			t = strings.TrimRight(t, " \t")
			if j > i {
				b.WriteByte('\n')
			}
			b.WriteString(t)
		}
		return b.String(), true
	}
	return "", false
}

// claudeBoxRawDigest mirrors `printf '%s\n' "$bs" | awk 'RAWBOXAWK' | sha256sum`.
func claudeBoxRawDigest(bs string) string {
	txt, ok := claudeBoxRawText(bs)
	if !ok {
		return sha256Hex(nil)
	}
	return sha256Hex([]byte(txt + "\n"))
}

// claudeBoxSqueeze mirrors claudeBoxSqueezeAwk (with command substitution
// stripping trailing newline).
func claudeBoxSqueeze(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' {
			return -1
		}
		return r
	}, s)
}

func isOverlineChrome(plain []string, i int) bool {
	return convo.IsOverlineChrome(plain, i)
}

func askDialogBounds(lines []string) (top, end int, ok bool) {
	return convo.AskDialogBounds(lines)
}

func agentRowsAged(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	lines := bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	n := len(lines)
	for n > 0 && blankLineRe.Match(lines[n-1]) {
		n--
	}
	i, hasMain := n, false
	for i > 0 && agentRowRe.Match(lines[i-1]) {
		i--
		hasMain = hasMain || agentMainRe.Match(lines[i])
	}
	if hasMain {
		for k := i; k < n; k++ {
			for rowAgeRe.Match(lines[k]) {
				lines[k] = rowAgeRe.ReplaceAll(lines[k], nil)
			}
		}
	}
	return append(bytes.Join(lines, []byte("\n")), '\n')
}

// steadyScreen mirrors steadyPipe (`tr -d '\000' | LC_ALL=C awk 'steadyAwk'`).
func steadyScreen(raw []byte) []byte {
	b := bytes.ReplaceAll(raw, []byte{0}, nil)
	if len(b) == 0 {
		return b
	}
	trimmed := bytes.TrimSuffix(b, []byte("\n"))
	rawLines := bytes.Split(trimmed, []byte("\n"))
	plain := make([]string, len(rawLines))
	for i, rl := range rawLines {
		plain[i] = strings.TrimSuffix(string(rl), "\r")
	}
	if top, end, ok := askDialogBounds(plain); ok {
		var out bytes.Buffer
		for i := top; i <= end; i++ {
			out.Write(rawLines[i])
			out.WriteByte('\n')
		}
		return out.Bytes()
	}
	normLines := make([][]byte, len(rawLines))
	for i, rl := range rawLines {
		if isOverlineChrome(plain, i) {
			normLines[i] = []byte("▔")
		} else {
			normLines[i] = rl
		}
	}
	out := agentRowsAged(append(bytes.Join(normLines, []byte("\n")), '\n'))
	out = spinnerLineRe.ReplaceAll(out, nil)
	out = blinkingMarkRe.ReplaceAll(out, []byte("${1} "))
	return out
}

func steadyDigest(raw []byte) string {
	return sha256Hex(steadyScreen(raw))
}

// panelDigest mirrors panelDigestPipe (`tr -d '\000' | sed SGR | awk steadyAwk | sha256sum`).
func panelDigest(raw []byte) string {
	stripped := panelSGRRe.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), nil)
	return sha256Hex(steadyScreen(stripped))
}

// lookNormalized mirrors lookNormPipe.
func lookNormalized(raw []byte) []byte {
	b := panelSGRRe.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), nil)
	b = ocBarRe.ReplaceAll(ocSpinnerRe.ReplaceAll(b, []byte("${1} ")), []byte("${1}■ "))
	b = blinkingMarkRe.ReplaceAll(spinnerLineRe.ReplaceAll(agentRowsAged(b), nil), []byte("${1} "))
	return b
}

// lookDigest mirrors lookDigestPipe.
func lookDigest(raw []byte) string {
	return sha256Hex(lookNormalized(raw))
}

// rawLookDigest mirrors rawLookDigestPipe: exact ANSI screen bytes with only
// NUL, CR, and trailing newlines normalized.
func rawLookDigest(raw []byte) string {
	b := bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte{0}, nil), []byte{'\r'}, nil)
	b = bytes.TrimRight(b, "\n")
	return sha256Hex(b)
}

func cardRightNote(q string) bool {
	t := strings.TrimLeft(q, " ")
	return len(q)-len(t) >= 24 && t != ""
}

// cardRegionDigest mirrors `tr -d '\000' | awk 'CARDAWK' | sha256sum`.
func cardRegionDigest(raw []byte) string {
	b := bytes.ReplaceAll(raw, []byte{0}, nil)
	if len(b) == 0 {
		return sha256Hex(nil)
	}
	s := string(b)
	if strings.Contains(s, "\x01corral: unread") {
		return sha256Hex(nil)
	}
	s = strings.ReplaceAll(s, "\r", "")
	trimmed := strings.TrimSuffix(s, "\n")
	rawLines := strings.Split(trimmed, "\n")
	plain := make([]string, len(rawLines))
	for i, l := range rawLines {
		plain[i] = cardSGRRe.ReplaceAllString(l, "")
	}
	n := len(rawLines)
	for n >= 1 && rawLines[n-1] == "" {
		n--
	}
	mark := -1
	for i := n - 1; i >= 1; i-- {
		q := strings.TrimLeft(plain[i], " \t\f")
		if strings.HasPrefix(q, "❯") && cardRuleRe.MatchString(plain[i-1]) {
			mark = i
			break
		}
	}
	if mark < 0 {
		return sha256Hex(nil)
	}
	end := -1
	for j := mark + 1; j < n; j++ {
		if cardRuleRe.MatchString(plain[j]) {
			end = j
			break
		}
	}
	if end < 0 {
		return sha256Hex(nil)
	}
	foot := plain[end+1 : n]
	agents := ownerAgents(foot)
	hover := ownerBoxStatus(foot, agents)
	other := 0
	for j, l := range foot {
		if agents[j] {
			if strings.Contains(l, "❯") && !hover {
				return sha256Hex(nil)
			}
			continue
		}
		if strings.Contains(l, "❯") || cardChoiceRe.MatchString(l) {
			return sha256Hex(nil)
		}
		other++
	}
	if other > 10 {
		return sha256Hex(nil)
	}
	top := mark - 1
	star := -1
	for k := top - 1; k >= 0 && k >= top-60; k-- {
		if strings.HasPrefix(plain[k], "✦ ") {
			star = k
			break
		}
		q := plain[k]
		if strings.Trim(q, " \t\f") != "" && !strings.HasPrefix(q, "  ") && !cardRightNote(q) {
			return sha256Hex(nil)
		}
	}
	if star < 0 {
		return sha256Hex(nil)
	}
	var out bytes.Buffer
	for k := star; k <= end; k++ {
		out.WriteString(rawLines[k])
		out.WriteByte('\n')
	}
	return sha256Hex(out.Bytes())
}

// ocBox mirrors ocBoxPipe on `printf '%s\n' "$ocs"` (where ocs already had
// trailing newlines stripped by shell command substitution).
func ocBox(ocs string) ([]string, bool) {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(ocs)
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	e, seen := -1, 0
	for i := len(lines) - 1; i >= 0 && seen < 3; i-- {
		t := strings.TrimLeft(lines[i], " \t")
		if t == "" {
			continue
		}
		seen++
		if strings.HasPrefix(t, "╹▀") {
			e = i
			break
		}
	}
	if e < 0 {
		return nil, false
	}
	top := e
	for top > 0 && strings.HasPrefix(strings.TrimLeft(lines[top-1], " \t"), "┃") {
		top--
	}
	if top == e {
		return nil, false
	}
	return lines[top : e+1], true
}

func ocBoxDigest(ocs string) (string, bool) {
	box, ok := ocBox(ocs)
	if !ok {
		return "", false
	}
	return sha256Hex([]byte(strings.Join(box, "\n") + "\n")), true
}

const (
	agyCanonicalTopRule        = "────────────"
	agyBoxMaxHeight            = 88
	agyClearDraftMaxLines      = 256
	agyBoxMaxFooterLines       = 14
	agyBoxMaxAutocompleteLines = 20
	agyBoxMaxFooterScan        = 24
	agyBoxMaxShifts            = 2
)

var (
	agyContextDividerRe         = regexp.MustCompile(`^─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)
	agyContextDividerCtxFirstRe = regexp.MustCompile(`^─{2,}[ \t]+ctx[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?[ \t]+─{2,}[ \t]*$`)
	agyAuxMoreLinesRe           = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxMoreLinesDownRe       = regexp.MustCompile(`^[ \t]*↓[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyFoldedMoreLinesRe        = regexp.MustCompile(`^[ \t]*[↑↓][ \t]+([0-9]+)[ \t]+more[ \t]+lines?[ \t]*$`)
	agyTaggedInlineFoldUpRe     = regexp.MustCompile("^[>!:][ \t]*↑[ \t]+([0-9]+)[ \t]+more[ \t]+lines?\t$")
	agyAuxAttachCollapsedRe     = regexp.MustCompile(`^[ \t]*(?:[▸►▶][ \t]+)?📎`)
	agyAuxAttachExpandedRe      = regexp.MustCompile(`^[ \t]*▾[ \t]+📎`)
	agyAuxAttachItemStartRe     = regexp.MustCompile(`^[ \t]+[0-9]+\.[ \t]+[^ \t]`)
	agyAuxAttachItemFullRe      = regexp.MustCompile(`(?i)^[0-9]+\.[ \t]+.+[ \t]*·[ \t]*[a-z0-9.+-]+/[a-z0-9.+-]+[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[ \t]*(?:b|kb|mb|gb|tb|bytes?)$`)
	agyAuxAttachTailHintRe      = regexp.MustCompile(`(?i)(?:\(ctrl\+o[ \t]+to[ \t]+(?:expand|collapse)\)|[0-9]+(?:\.[0-9]+)?[ \t]*(?:b|kb|mb|gb|tb|bytes?)\))$`)
	agyAuxNoticeStartRe         = regexp.MustCompile(`^[ \t]*⎿[ \t]+`)
	agyAuxBlockStarterRe        = regexp.MustCompile(`^[ \t]*(?:↑|↓|▸|►|▶|▾|📎|⎿)`)
	agyCol0ChevronRe            = regexp.MustCompile(`^[>!:](?:[ \t]|$)`)
	agyFooterOptionLineRe       = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]`)
	agyOptionOneLineRe          = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?1\.[ \t]`)
	agyFooterCheckboxLineRe     = regexp.MustCompile(`^[ \t]*\[[ xX✓]\][ \t]`)
	agyCol0AssistantRe          = regexp.MustCompile(`^●[ \t]`)
	agyQuestionHeaderRe         = regexp.MustCompile(`(?im)^[ \t]*Question[ \t]+\d+/\d+`)
	agyWorkingCancelRe          = regexp.MustCompile(`(?i)^\s*esc\s+to\s+cancel\b`)
	agyActiveItemRowRe          = regexp.MustCompile(`(?i)^(?:●[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:.*[ \t]+)?\((?:running|working|queued|in progress)\)[ \t]*$)|(?:[ \t]+●|[ \t]*[◐◑◒◓○◌▸►▶⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏✽✢✳✶✻✼])[ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:agent|bash|run|command|task|timer|tool|mcp|skill)\([^)\n]*|.*(?:\.\.\.|…)[ \t]*$|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ \t]*$))`)
	agyActiveSummaryRe          = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)(?:[^a-z0-9_]|$)`)
	agyFooterMoreRe             = regexp.MustCompile(`(?i)^[ \t]*[↑↓][ \t]+[0-9]+[ \t]+more(?:[ \t]+(?:lines?|items?|tasks?|subagents?|agents?))?[ \t]*$`)
	agyFooterStatusRe           = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|hold shift \(or alt\) to select text|press (?:↑|up) to edit queued messages|press \? for help|update available|shift\+tab|bash mode|reverse-i-search|search mode|-- (?:normal|insert|visual|v-line|replace) --)(?:[ \t]|$)|^[ \t]*press[ \t]+[^ \t]+(?:[ \t]+[^ \t]+)?[ \t]+again[ \t]+to[ \t]+(?:exit|detach|send|clear|interrupt|cancel|quit)(?:[^a-z0-9_]|$)|^[ \t]*(?:auto|plan|accept[- ]edits|default)[ \t]+·(?:[ \t]|$)|[ \t]{2,}(?:auto|plan|accept[- ]edits)[ \t]+·(?:[ \t]|$)|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|^[ \t]*·[ \t]*(?:none|low|medium|high|xhigh|max|extra|/agents|/tasks|ai(?:[ \t]+credits)?:[ \t]*[0-9]|[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?))(?:[ \t·]|$)|^[ \t]*(?:·[ \t]*)?ai(?:[ \t]+credits)?:[ \t]*[0-9]|^[ \t]*(?:·[ \t]*)?/(?:agents|tasks)(?:[ \t·]|$)|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)`)
	agyStatusTailRe             = regexp.MustCompile(`(?i)^(?:(?:none|low|medium|high|xhigh|max|extra)(?:[ \t]+·|[ \t]*$)|(?:auto|plan|accept[- ]edits|default)[ \t]+·|(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*(?:[ \t]+·|[ \t]*$)|(?:[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\)|subagents?)|/(?:agents|tasks)|ai(?:[ \t]+credits)?:[ \t]*[0-9]|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)(?:[ \t·]|$))`)
	agyStatusHeadOnlyRe         = regexp.MustCompile(`(?i)^(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*$|^(?:auto|plan|accept[- ]edits|default)$`)
	agyPickerEnterActionRe      = regexp.MustCompile(`(?i)\benter[ \t]+(?:to[ \t]+)?(?:select|open|resume|save|switch|apply|restore|rewind|view|toggle)\b`)
	agyPickerEscCloseRe         = regexp.MustCompile(`(?i)\besc(?:ape)?\s+(?:to\s+)?(?:close|back|go\s+back|dismiss|exit|return|quit|cancel)\b`)
	agyPickerNavRe              = regexp.MustCompile(`(?i)(?:↑/?↓|↑↓|←/?→|j/k)\s*(?:to\s+)?(?:move|select|navigate|scroll|switch|browse)|enter\s+(?:to\s+)?(?:select|open|switch|view|apply|restore|rewind|resume|toggle)`)
	agyPickerEscWordRe          = regexp.MustCompile(`(?i)\besc(?:ape)?\b`)
	agyChoiceCursorRe           = regexp.MustCompile(`(?m)^[ \t]*[>›❯][ \t]*\d+\.[ \t]+\S`)
	agyQueuedBulletRe           = regexp.MustCompile(`^[ \t]*[▸►▶][ \t]+(.+?)\s*$`)
	agyQueuedHintRe             = regexp.MustCompile(`\s*\(alt\+m to send immediately\)\s*$`)
	agyQueuedPausedRe           = regexp.MustCompile(`(?i)^[ \t]*queued[ \t]+messages[ \t]+are[ \t]+paused\b`)
	agyQueuedEditRe             = regexp.MustCompile(`(?i)^[ \t]*press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages[ \t]*$`)
	agyQueuedEditFooterRe       = regexp.MustCompile(`(?i)^[ \t]*press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages(?:[ \t]|$)`)
	agyVimModeFooterRe          = regexp.MustCompile(`-- (?:NORMAL|VISUAL|V-LINE|V-BLOCK) --|\[(?:NORMAL|VISUAL|V-LINE|V-BLOCK)\]`)
	agyQueuedContRe             = regexp.MustCompile(`^(?:  |\t)[ \t]*[^ \t]`)
	agyQueuedNonCont            = regexp.MustCompile(`^[ \t]*(?:●|⎿|▸|►|▶|▾|⋮)`)
)

var agyAuxNoticeCanonicals = []string{
	"Interrupted · What should Antigravity CLI do instead?",
	"Compaction cancelled. Conversation was not compacted.",
	"Interrupted",
	"Compaction cancelled.",
	"Compaction cancelled",
}

var agyModalHardPhrases = []string{
	"requesting permission",
	"allow once",
	"allow always",
	"allow sandbox bypass",
	"accept this file edit?",
	"allow creation of this file?",
	"allow access to this file?",
	"allow administrator elevation?",
	"grant requested permission?",
	"run this command?",
	"allow calling this tool?",
	"allow access to this url?",
	"allow remote debugging?",
	"allow external directory access?",
	"do you trust",
	"do you want to",
	"enter confirm",
	"esc skip",
	"esc later",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
	"press enter/esc to dismiss",
	"esc to dismiss",
	"read-only trajectory view",
	"use /bots to return",
	"viewing subagent",
	"trajectory — ",
}

var agyStrongAskingPhrases = []string{
	"requesting permission for:",
	"requesting permission",
	"allow sandbox bypass",
	"accept this file edit?",
	"allow creation of this file?",
	"allow access to this file?",
	"allow administrator elevation?",
	"grant requested permission?",
	"run this command?",
	"allow calling this tool?",
	"allow access to this url?",
	"allow remote debugging?",
	"allow external directory access?",
	"do you trust the contents of this project?",
	"do you trust the files in this folder?",
	"do you trust",
	"do you want to",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
	"esc skip",
	"esc later",
}

var agyNonToolPickerPhrases = []string{
	"quota limit reached",
	"out of ai credits",
	"upgrade to keep going",
	"what went wrong? select a category",
	"mind telling us more?",
	"authenticate mcp server:",
	"could not overwrite the file:",
	"⚠ unpair ",
	"press enter/esc to dismiss",
}

var agySubagentViewPhrases = []string{
	"read-only trajectory view",
	"use /bots to return",
	"viewing subagent",
	"trajectory — ",
	"esc to return",
	"ctrl+o to return",
}

var agyPickerClosePhrases = []string{
	"esc to close",
	"esc close",
	"esc back",
	"esc to dismiss",
}

func isAgyASCIISpace(r rune) bool {
	return r == ' ' || r == '\t'
}

func trimAgyASCIISpace(s string) string {
	return strings.Trim(s, " \t")
}

func trimRightAgyASCIISpace(s string) string {
	return strings.TrimRight(s, " \t")
}

func agyRuneDisplayWidth(r rune) int {
	if r < 0x20 || r == 0x7f {
		return -1
	}
	if (r >= 0x0300 && r <= 0x036F) ||
		(r >= 0x200B && r <= 0x200D) ||
		(r >= 0xFE00 && r <= 0xFE0F) {
		return 0
	}
	if r >= 0x10000 {
		return 2
	}
	if (r >= 0x1100 && r <= 0x115F) ||
		(r >= 0x2329 && r <= 0x232A) ||
		(r >= 0x2E80 && r <= 0xA4CF && r != 0x303F) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) {
		return 2
	}
	if (r >= 0x231A && r <= 0x231B) ||
		(r >= 0x23E9 && r <= 0x23EC) ||
		r == 0x23F0 || r == 0x23F3 ||
		(r >= 0x25FD && r <= 0x25FE) ||
		(r >= 0x2614 && r <= 0x2615) ||
		(r >= 0x2648 && r <= 0x2653) ||
		r == 0x267F || r == 0x2693 || r == 0x26A1 ||
		(r >= 0x26AA && r <= 0x26AB) ||
		(r >= 0x26BD && r <= 0x26BE) ||
		(r >= 0x26C4 && r <= 0x26C5) ||
		r == 0x26CE || r == 0x26D4 || r == 0x26EA ||
		(r >= 0x26F2 && r <= 0x26F3) ||
		r == 0x26F5 || r == 0x26FA || r == 0x26FD ||
		r == 0x2705 ||
		(r >= 0x270A && r <= 0x270B) ||
		r == 0x2728 ||
		r == 0x274C || r == 0x274E ||
		(r >= 0x2753 && r <= 0x2755) ||
		r == 0x2757 ||
		(r >= 0x2795 && r <= 0x2797) ||
		r == 0x27B0 || r == 0x27BF ||
		(r >= 0x2B1B && r <= 0x2B1C) ||
		r == 0x2B50 || r == 0x2B55 {
		return 2
	}
	return 1
}

func agyDividerMetrics(line string) (width, dashes int, ok bool) {
	if line == "" {
		return 0, 0, false
	}
	for _, r := range line {
		cw := agyRuneDisplayWidth(r)
		if cw < 0 {
			return 0, 0, false
		}
		if r == '─' {
			dashes++
		}
		width += cw
	}
	return width, dashes, true
}

func isAgyPlainRule(s string) bool {
	t := trimRightAgyASCIISpace(s)
	w, d, ok := agyDividerMetrics(t)
	return ok && w == d && d >= 12
}

func isAgyContextDivider(s string) bool {
	return agyContextDividerRe.MatchString(s) || agyContextDividerCtxFirstRe.MatchString(s)
}

func isAgyThemedDivider(s string) bool {
	t := trimRightAgyASCIISpace(s)
	if !strings.HasPrefix(t, "──") || !strings.HasSuffix(t, "──") {
		return false
	}
	w, d, ok := agyDividerMetrics(t)
	if !ok || w < 12 {
		return false
	}
	return d >= (w*60)/100
}

func isAgyDivider(s string) bool {
	return isAgyPlainRule(s) || isAgyContextDivider(s) || isAgyThemedDivider(s)
}

func agyHasCol0Chevron(s string) bool {
	return agyCol0ChevronRe.MatchString(s)
}

func isAgyAuxIndentedCont(s string) bool {
	if len(s) == 0 || (s[0] != ' ' && s[0] != '\t') {
		return false
	}
	if trimAgyASCIISpace(s) == "" || agyHasCol0Chevron(s) || isAgyDivider(s) || agyAuxBlockStarterRe.MatchString(s) {
		return false
	}
	return true
}

func agyJoinCombosMatch(parts []string, pred func(string) bool) bool {
	n := len(parts)
	if n == 0 || n > 4 {
		return false
	}
	seams := n - 1
	combos := 1 << seams
	for mask := 0; mask < combos; mask++ {
		var b strings.Builder
		b.WriteString(parts[0])
		for i := 0; i < seams; i++ {
			if (mask>>i)&1 == 1 {
				b.WriteByte(' ')
			}
			b.WriteString(parts[i+1])
		}
		if pred(b.String()) {
			return true
		}
	}
	return false
}

func isAgyAuxNoticeCanonical(s string) bool {
	for _, c := range agyAuxNoticeCanonicals {
		if s == c {
			return true
		}
	}
	return false
}

func agyMatchAuxNoticeBlock(lines []string, start, bot int) int {
	loc := agyAuxNoticeStartRe.FindStringIndex(lines[start])
	if loc == nil {
		return 0
	}
	first := trimAgyASCIISpace(lines[start][loc[1]:])
	if first == "" {
		return 0
	}
	maxEnd := min(bot-1, start+3)
	for end := maxEnd; end >= start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, isAgyAuxNoticeCanonical) {
			return end + 1
		}
	}
	return 0
}

func agyMatchAuxAttachHeader(lines []string, start, bot int) (nextIdx int, expanded bool) {
	if agyAuxAttachExpandedRe.MatchString(lines[start]) {
		expanded = true
	} else if !agyAuxAttachCollapsedRe.MatchString(lines[start]) {
		return 0, false
	}
	first := trimAgyASCIISpace(lines[start])
	maxEnd := min(bot-1, start+2)
	for end := maxEnd; end > start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) || agyAuxAttachItemStartRe.MatchString(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, func(joined string) bool {
			return agyAuxAttachTailHintRe.MatchString(joined)
		}) {
			return end + 1, expanded
		}
	}
	return start + 1, expanded
}

func agyMatchAuxAttachItem(lines []string, start, bot int) int {
	if !agyAuxAttachItemStartRe.MatchString(lines[start]) {
		return 0
	}
	first := trimAgyASCIISpace(lines[start])
	maxEnd := min(bot-1, start+2)
	for end := maxEnd; end >= start; end-- {
		valid := true
		parts := make([]string, 0, end-start+1)
		parts = append(parts, first)
		for k := start + 1; k <= end; k++ {
			if !isAgyAuxIndentedCont(lines[k]) || agyAuxAttachItemStartRe.MatchString(lines[k]) {
				valid = false
				break
			}
			parts = append(parts, trimAgyASCIISpace(lines[k]))
		}
		if !valid {
			continue
		}
		if agyJoinCombosMatch(parts, func(joined string) bool {
			return agyAuxAttachItemFullRe.MatchString(joined)
		}) {
			return end + 1
		}
	}
	return 0
}

func isAgyModalHardPhrase(low string) bool {
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyModalHardPair(topLine, botLine string) bool {
	a := trimAgyASCIISpace(topLine)
	b := trimAgyASCIISpace(botLine)
	if a == "" || b == "" {
		return false
	}
	return isAgyModalHardPhrase(strings.ToLower(a+" "+b)) || isAgyModalHardPhrase(strings.ToLower(a+b))
}

func isAgyModalHardLine(s string) bool {
	if (agyCol0AssistantRe.MatchString(s) && !agyActiveItemRowRe.MatchString(s)) ||
		agyFooterOptionLineRe.MatchString(s) ||
		agyFooterCheckboxLineRe.MatchString(s) ||
		agyQuestionHeaderRe.MatchString(s) {
		return true
	}
	return isAgyModalHardPhrase(strings.ToLower(s))
}

func isAgyPickerHardCloseLine(s string) bool {
	low := strings.ToLower(s)
	for _, p := range agyPickerClosePhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgyModalExclusionLine(s string) bool {
	if isAgyModalHardLine(s) || isAgyPickerHardCloseLine(s) {
		return true
	}
	return strings.Contains(s, "↑/↓")
}

func isAgyActiveFooterLine(line string) bool {
	if trimAgyASCIISpace(line) == "" {
		return true
	}
	if agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) ||
		isAgyPickerHardCloseLine(line) ||
		strings.Contains(line, "↑/↓") {
		return false
	}
	if isAgyModalHardPhrase(strings.ToLower(line)) {
		return false
	}
	if isAgyDivider(line) {
		return true
	}
	return agyFooterStatusRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line) || agyFooterMoreRe.MatchString(line)
}

func isAgyWrappedStatusPair(a, b string) bool {
	ta := trimAgyASCIISpace(a)
	tb := trimAgyASCIISpace(b)
	if ta == "" || tb == "" {
		return false
	}
	if isAgyDivider(a) || isAgyDivider(b) || agyActiveItemRowRe.MatchString(a) || agyActiveItemRowRe.MatchString(b) {
		return false
	}
	if isAgyModalExclusionLine(a) || isAgyModalExclusionLine(b) || agyHasCol0Chevron(a) || agyHasCol0Chevron(b) || isAgyModalHardPair(a, b) {
		return false
	}
	if strings.HasSuffix(ta, "·") && agyStatusTailRe.MatchString(tb) {
		return isAgyActiveFooterLine(ta + " " + tb)
	}
	if strings.HasPrefix(tb, "·") && (isAgyActiveFooterLine(a) || agyStatusHeadOnlyRe.MatchString(ta)) {
		return isAgyActiveFooterLine(ta + " " + tb)
	}
	return false
}

func isAgyActiveFooterBlock(plainLines []string, start, end int) (nonBlank int, ok bool) {
	if start > end {
		return 0, true
	}
	var nb []string
	for i := start; i <= end; i++ {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyHasCol0Chevron(l) || isAgyModalExclusionLine(l) {
			return 0, false
		}
		if len(nb) > 0 && isAgyModalHardPair(nb[len(nb)-1], l) {
			return 0, false
		}
		nb = append(nb, l)
	}
	for i := 0; i < len(nb); {
		if i+1 < len(nb) && isAgyWrappedStatusPair(nb[i], nb[i+1]) {
			i += 2
			continue
		}
		if isAgyActiveFooterLine(nb[i]) {
			i++
			continue
		}
		return 0, false
	}
	return len(nb), true
}

func isAgyFeedbackSurveyLineExcluded(line string) bool {
	if agyFooterOptionLineRe.MatchString(line) ||
		agyFooterCheckboxLineRe.MatchString(line) ||
		agyQuestionHeaderRe.MatchString(line) ||
		isAgyPickerHardCloseLine(line) ||
		strings.Contains(line, "↑/↓") ||
		agyWorkingCancelRe.MatchString(line) ||
		(agyHasCol0Chevron(line) && trimAgyASCIISpace(line) != ":") {
		return true
	}
	return isAgyModalHardPhrase(strings.ToLower(line))
}

var agySurveyBlockerPhrases = []string{
	"viewing subagent",
	"read-only trajectory view",
	"use /bots to return",
	"trajectory — ",
	"esc to return",
	"ctrl+o to return",
	"transcript · (",
	"prev/next prompt",
	"do you trust",
	"sign in with google",
	"authentication required",
	"run agy login",
}

var agySurveyFooterRejectPhrases = []string{
	"esc to return",
	"ctrl+o to return",
	"esc to close",
	"esc close",
	"esc back",
	"esc to dismiss",
	"esc skip",
	"esc later",
	"transcript · (",
}

func isAgySurveyBlockerLine(line string) bool {
	low := strings.ToLower(line)
	for _, p := range agySurveyBlockerPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func isAgySurveyFooterRejectLine(line string) bool {
	low := strings.ToLower(line)
	for _, p := range agySurveyFooterRejectPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

const agySurveyCanonicalSqueezed = "how'sthecliexperiencesofar?helpusimprove:[1]good[2]fine[3]bad[0]skip"

func agySurveySqueeze(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

var (
	agySubagentEscDenyRe      = regexp.MustCompile(`(?i)\besc(?:ape)?[ \t]+(?:to[ \t]+)?deny\b`)
	agySubagentSelectRangeRe  = regexp.MustCompile(`(?i)\b1-[2-9][ \t]+select\b`)
	agySubagentApprovalHeadRe = regexp.MustCompile(`(?i)\bsubagent\b.*(?:needs[ \t]+approval|waiting[ \t]+for[ \t]+approval|awaiting[ \t]+approval|tool[ \t]+confirmation|wants[ \t]+to[ \t]+run|requesting[ \t]+permission|approval[ \t]+required|pending[ \t]+approval)`)
	agySubagentApproveTitleRe = regexp.MustCompile(`(?i)(?:subagent[ \t]+approval|approve[ \t]+subagent)`)
	agyFenceLineRe            = regexp.MustCompile("^[ \t]*(?:```|~~~)")
	agyNuxCardLineRe          = regexp.MustCompile(`^[ \t]*┃`)
	agyInFileSearchRe         = regexp.MustCompile(`(?i)(?:^[ \t]*(?:search|find)[ \t]*:|^[ \t]*[0-9]+[ \t]+of[ \t]+[0-9]+[ \t]+match(?:es)?\b|\b[0-9]+[ \t]+of[ \t]+[0-9]+[ \t]+match(?:es)?\b|\bno[ \t]+matches\b.*\besc\b|\breverse-i-search\b|\bsearch[ \t]+mode\b)`)
	agyPositiveRunSpinnerRe   = regexp.MustCompile(`^[ \t]*[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏◐◑◒◓✽✢✳✶✻✼][ \t]*\S`)
	agyPositiveRunVerbRe      = regexp.MustCompile(`(?i)(?:^|[ \t○◐▸►▶])(?:running|thinking|working|generating|searching|reading|writing|editing|analyzing|planning|compacting|executing|calling|fetching|building|testing|streaming|waiting[ \t]+for)\b.*(?:\.\.\.|…|\([0-9]+[smh]|\([0-9]+m[ \t]*[0-9]+s\)|\[[0-9]{1,2}:[0-9]{2}|running|working|in[ \t]+progress)`)
	agyPositiveRunQueuedRe    = regexp.MustCompile(`(?i)press[ \t]+(?:↑|up)[ \t]+to[ \t]+edit[ \t]+queued[ \t]+messages|alt\+m[ \t]+to[ \t]+send[ \t]+immediately`)
)

var (
	agySteadySpinnerRe     = regexp.MustCompile(`^([ \t]*)(?:⠋|⠙|⠹|⠸|⠼|⠴|⠦|⠧|⠇|⠏|◐|◑|◒|◓|○|◌|✽|✢|✳|✶|✻|✼)([ \t]+)`)
	agySteadyTrailDurRe    = regexp.MustCompile(`[ \t]*·[ \t]*[0-9]+[hms](?:[ \t]*[0-9]+[hms])*$`)
	agySteadyParenDurRe    = regexp.MustCompile(`[ \t]*\([0-9]+[hms](?:[ \t]*[0-9]+[hms])*\)`)
	agySteadyTimerPrefixRe = regexp.MustCompile(`\[[0-9]{2}:[0-9]{2}:[0-9]{2}\][ \t]+[0-9]+[hms][0-9hms]*[ \t]+timer[ \t]+running`)
)

func agySteadyNormalizeLine(line string) string {
	l := trimRightAgyASCIISpace(line)
	l = agySteadySpinnerRe.ReplaceAllString(l, "${1} ${2}")
	l = agySteadyTrailDurRe.ReplaceAllString(l, "")
	l = agySteadyParenDurRe.ReplaceAllString(l, "")
	l = agySteadyTimerPrefixRe.ReplaceAllString(l, "[timer] timer running")
	return trimRightAgyASCIISpace(l)
}

func agyScreenDigest16(raw []byte) string {
	norm := lookNormalized(raw)
	s := strings.ReplaceAll(string(norm), "\r", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = agySteadyNormalizeLine(l)
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return sha256Hex(nil)[:16]
	}
	return sha256Hex([]byte(strings.Join(lines, "\n") + "\n"))[:16]
}

// AgyScreenDigest16ForTest exposes agyScreenDigest16 for cross-package parity tests.
func AgyScreenDigest16ForTest(raw []byte) string {
	return agyScreenDigest16(raw)
}

func stripAgyCardBorders(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "│┃╭╮╰╯┌┐└┘─━ ")
	s = strings.TrimRight(s, "│┃╭╮╰╯┌┐└┘─━ ")
	return strings.TrimSpace(s)
}

var (
	agyCloseFenceLineRe       = regexp.MustCompile("^[ \t]*(?:```|~~~)[ \t]*$")
	agyApprovalOptionOrCueRe  = regexp.MustCompile(`(?i)(?:^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]+\S|^[ \t]*[>›❯][ \t]+(?:allow|approve|deny|reject|yes|no)\b|\b(?:allow once|allow always|deny|reject|confirm|cancel|1-[2-9][ \t]+select|enter[ \t]+confirm|esc(?:ape)?[ \t]+(?:to[ \t]+)?deny)\b)`)
	agyToolApprNumOptRe       = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[1-9][.)][ \t]+\S`)
	agyToolApprCurOptRe       = regexp.MustCompile(`^[ \t]*[>›❯][ \t]+\S`)
	agyToolApprWordOptRe      = regexp.MustCompile(`(?i)^[ \t]*(?:yes|no|allow|deny|approve|reject)\b`)
	agyToolApprFooterCueRe    = regexp.MustCompile(`(?i)\b(?:enter[ \t]+confirm|esc(?:ape)?[ \t]+cancel|esc(?:ape)?[ \t]+(?:to[ \t]+)?deny|esc[ \t]+skip|esc[ \t]+later|tab[ \t]+amend)\b|(?:↑/?↓|↑↓)[ \t]+navigate\b`)
	agyToolApprQuestionRe     = regexp.MustCompile(`(?i)^[ \t]*question[ \t]+[0-9]+/[0-9]+`)
	agyPositiveRunStrictTimRe = regexp.MustCompile(`(?i)^[ \t]*(?:[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏◐◑◒◓✽✢✳✶✻✼]|[○◐▸►▶][ \t]+)?(?:running|thinking|working|generating|searching|reading|writing|editing|analyzing|planning|compacting|executing|calling|fetching|building|testing|streaming|waiting[ \t]+for)\b.*(?:\([0-9]+s\)|\([0-9]+m[ \t]*[0-9]+s\))`)
	agyActiveItemGlyphRe      = regexp.MustCompile(`(?i)^[ \t]*[◐◑◒◓○◌▸►▶][ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|(?:agent|bash|run|command|task|timer|tool|mcp|skill)\([^)\n]*|.*(?:\.\.\.|…)[ \t]*$|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|\(in progress\)|[0-9]+[hms][0-9hms]*)[ \t]*$)`)
	agyCompletedItemPrefixRe  = regexp.MustCompile(`^[ \t]*[●✓✔✗✘](?:[ \t]|$)`)
	agyCompletedItemWordRe    = regexp.MustCompile(`(?i)\b(?:finished|completed|done|failed|error|cancelled|canceled|stopped|exited|passed)\b`)
)

func agyTextHasSubagentApprovalActionBar(s string) bool {
	if s == "" {
		return false
	}
	if agySubagentEscDenyRe.MatchString(s) {
		return true
	}
	low := strings.ToLower(s)
	if agySubagentSelectRangeRe.MatchString(s) && (strings.Contains(low, "confirm") || strings.Contains(low, "deny") || strings.Contains(low, "navigate")) {
		return true
	}
	if strings.Contains(low, "navigate") && strings.Contains(low, "select") && strings.Contains(low, "confirm") {
		return true
	}
	if strings.Contains(low, "enter confirm") && strings.Contains(low, "deny") {
		return true
	}
	return false
}

func agyTextHasSubagentApprovalHeader(s string) bool {
	if s == "" {
		return false
	}
	return agySubagentApprovalHeadRe.MatchString(s) || agySubagentApproveTitleRe.MatchString(s)
}

func agyIsInsideFenceBefore(plainLines []string, idx int) bool {
	fences := 0
	for i := 0; i < idx && i < len(plainLines); i++ {
		if agyFenceLineRe.MatchString(plainLines[i]) {
			fences++
		}
	}
	return fences%2 == 1
}

// agyIsInsideClosedFence reports true ONLY when idx lies strictly inside a
// closed fenced code block (odd fence count before idx AND a closing fence line
// after idx within [idx+1, maxEnd), never crossing a user/assistant turn
// boundary "• " or "● " or the PromptModel input box top).
func agyIsInsideClosedFence(plainLines []string, idx, maxEnd int) bool {
	if !agyIsInsideFenceBefore(plainLines, idx) {
		return false
	}
	if maxEnd <= 0 || maxEnd > len(plainLines) {
		maxEnd = len(plainLines)
	}
	for j := idx + 1; j < maxEnd; j++ {
		lj := plainLines[j]
		if strings.HasPrefix(lj, "• ") || agyCol0AssistantRe.MatchString(lj) {
			return false
		}
		if agyCloseFenceLineRe.MatchString(lj) {
			return true
		}
	}
	return false
}

func agyIsInsideAssistantBubbleQuoteBounded(plainLines []string, idx, maxEnd int) bool {
	if idx < 0 || idx >= len(plainLines) {
		return false
	}
	if agyIsInsideClosedFence(plainLines, idx, maxEnd) {
		return true
	}
	l := plainLines[idx]
	if strings.ContainsAny(l, "│┃╭┌") {
		return false
	}
	if agyCol0AssistantRe.MatchString(l) {
		return true
	}
	// If indented under a contiguous col-0 "● " assistant turn without a border
	// or blank line break, treat as assistant prose/quote.
	if len(l) >= 2 && (l[0] == ' ' && l[1] == ' ' || l[0] == '\t') {
		for j := idx - 1; j >= 0 && idx-j <= 16; j-- {
			lj := plainLines[j]
			if trimAgyASCIISpace(lj) == "" || isAgyDivider(lj) || strings.ContainsAny(lj, "╭┌╰└─━") {
				break
			}
			if agyCol0AssistantRe.MatchString(lj) {
				return true
			}
		}
	}
	return false
}

func agyFenceMaxEndFor(n, idx, skipStart int) int {
	if skipStart >= 0 && idx < skipStart {
		return skipStart
	}
	return n
}

func agyBlockHasApprovalCueNear(plainLines []string, idx, skipStart, skipEnd int) bool {
	n := len(plainLines)
	lo := max(0, idx-8)
	hi := min(n-1, idx+10)
	for j := lo; j <= hi; j++ {
		if skipStart >= 0 && j >= skipStart && j <= skipEnd {
			continue
		}
		raw := plainLines[j]
		if trimAgyASCIISpace(raw) == "" {
			continue
		}
		if agyIsInsideAssistantBubbleQuoteBounded(plainLines, j, agyFenceMaxEndFor(n, j, skipStart)) {
			continue
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) || agyApprovalOptionOrCueRe.MatchString(clean) {
			return true
		}
	}
	return false
}

// agyHasSubagentApprovalCard reports whether the active bottom screen region
// contains Antigravity CLI 1.6.3's subagentApprovalCard (with or without "> 1."
// cursor, including wrapped or partially truncated forms).
func agyHasSubagentApprovalCard(plainLines []string) bool {
	return agyHasSubagentApprovalCardExcluding(plainLines, -1, -1)
}

func agyHasSubagentApprovalCardExcluding(plainLines []string, skipStart, skipEnd int) bool {
	n := len(plainLines)
	if n == 0 {
		return false
	}
	checked := 0
	prevClean := ""
	prevIdx := -1
	for i := n - 1; i >= 0 && checked < 36; i-- {
		if skipStart >= 0 && i >= skipStart && i <= skipEnd {
			prevClean = ""
			prevIdx = -1
			continue
		}
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			prevClean = ""
			prevIdx = -1
			continue
		}
		checked++
		if agyIsInsideAssistantBubbleQuoteBounded(plainLines, i, agyFenceMaxEndFor(n, i, skipStart)) {
			prevClean = ""
			prevIdx = -1
			continue
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) {
			return true
		}
		if agyTextHasSubagentApprovalHeader(clean) && agyBlockHasApprovalCueNear(plainLines, i, skipStart, skipEnd) {
			return true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			joinedSp := clean + " " + prevClean
			joinedTight := clean + prevClean
			if agyTextHasSubagentApprovalActionBar(joinedSp) || agyTextHasSubagentApprovalActionBar(joinedTight) {
				return true
			}
			if (agyTextHasSubagentApprovalHeader(joinedSp) || agyTextHasSubagentApprovalHeader(joinedTight)) &&
				agyBlockHasApprovalCueNear(plainLines, i, skipStart, skipEnd) {
				return true
			}
		}
		prevClean = clean
		prevIdx = i
	}
	return false
}

// agyHasSubagentApprovalAboveBox checks whether an active subagentApprovalCard
// is rendered directly above a PromptModel input box (aboveInputCard).
func agyHasSubagentApprovalAboveBox(plainLines []string, top int) bool {
	if top <= 0 || top > len(plainLines) {
		return false
	}
	i := top - 1
	blanks := 0
	for i >= 0 && trimAgyASCIISpace(plainLines[i]) == "" {
		blanks++
		if blanks > 1 {
			return false
		}
		i--
	}
	scanned := 0
	prevClean := ""
	prevIdx := -1
	hasHeader := false
	hasCue := false
	for ; i >= 0 && scanned < 16; i-- {
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			break
		}
		if agyCol0AssistantRe.MatchString(raw) || strings.HasPrefix(raw, "• ") || agyFenceLineRe.MatchString(raw) {
			break
		}
		scanned++
		if agyIsInsideClosedFence(plainLines, i, top) {
			break
		}
		clean := stripAgyCardBorders(raw)
		if agyTextHasSubagentApprovalActionBar(clean) {
			return true
		}
		if agyTextHasSubagentApprovalHeader(clean) {
			hasHeader = true
		}
		if agyApprovalOptionOrCueRe.MatchString(clean) {
			hasCue = true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			joinedSp := clean + " " + prevClean
			joinedTight := clean + prevClean
			if agyTextHasSubagentApprovalActionBar(joinedSp) || agyTextHasSubagentApprovalActionBar(joinedTight) {
				return true
			}
			if agyTextHasSubagentApprovalHeader(joinedSp) || agyTextHasSubagentApprovalHeader(joinedTight) {
				hasHeader = true
			}
		}
		if hasHeader && hasCue {
			return true
		}
		prevClean = clean
		prevIdx = i
	}
	return false
}

// agyHasUnboundToolApprovalAboveBox reports whether an active ordinary unbound
// tool approval prompt (question/header + cursor/numbered options + confirm/cancel
// action cue, e.g. "Run this command?" + "› 1. Yes, run command" + "Enter confirm")
// sits directly above a PromptModel box without being separated by a completed
// assistant/user turn ("● " / "• ") or enclosed in a closed code fence.
func agyHasUnboundToolApprovalAboveBox(plainLines []string, top int) bool {
	if top <= 0 || top > len(plainLines) {
		return false
	}
	i := top - 1
	blanks := 0
	for i >= 0 && trimAgyASCIISpace(plainLines[i]) == "" {
		blanks++
		if blanks > 2 {
			return false
		}
		i--
	}
	scanned := 0
	hasAskHdr := false
	hasFooter := false
	hasCursorOpt := false
	numOptCount := 0
	curOptCount := 0
	wordOptCount := 0
	hitAsst := false
	prevClean := ""
	prevIdx := -1
	for ; i >= 0 && scanned < 24; i-- {
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			prevClean = ""
			prevIdx = -1
			continue
		}
		if agyCol0AssistantRe.MatchString(raw) {
			hitAsst = true
			break
		}
		if strings.HasPrefix(raw, "• ") {
			break
		}
		if agyFenceLineRe.MatchString(raw) {
			if agyIsInsideClosedFence(plainLines, i, top) {
				break
			}
			continue
		}
		if !hasFooter && (strings.HasPrefix(raw, "> ") || strings.HasPrefix(raw, ">\t")) {
			continue
		}
		scanned++
		if agyIsInsideClosedFence(plainLines, i, top) {
			continue
		}
		clean := stripAgyCardBorders(raw)
		low := strings.ToLower(clean)
		for _, w := range agyStrongAskingPhrases {
			if strings.Contains(low, w) {
				hasAskHdr = true
				break
			}
		}
		if agyToolApprQuestionRe.MatchString(clean) {
			hasAskHdr = true
		}
		if prevClean != "" && prevIdx == i+1 && clean != "" {
			sp := strings.ToLower(clean + " " + prevClean)
			tight := strings.ToLower(clean + prevClean)
			for _, w := range agyStrongAskingPhrases {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					hasAskHdr = true
					break
				}
			}
		}
		if agyToolApprNumOptRe.MatchString(clean) {
			numOptCount++
			if agyToolApprCurOptRe.MatchString(clean) {
				hasCursorOpt = true
			}
		} else if agyToolApprCurOptRe.MatchString(clean) {
			curOptCount++
			hasCursorOpt = true
		} else if agyToolApprWordOptRe.MatchString(clean) && len(clean) <= 48 && !strings.Contains(clean, "。") && !strings.Contains(clean, ". ") {
			wordOptCount++
		}
		if agyToolApprFooterCueRe.MatchString(clean) {
			hasFooter = true
		}
		prevClean = clean
		prevIdx = i
	}
	totalOpts := numOptCount
	if hasCursorOpt {
		totalOpts = numOptCount + curOptCount + wordOptCount
	}
	if totalOpts < 2 {
		return false
	}
	if hitAsst && !hasFooter {
		return false
	}
	return hasFooter || hasAskHdr
}

// agyDetectFeedbackSurvey reports whether plainLines ends with agy 1.6.3's
// ProactiveFeedbackModel survey (allowing "esc to cancel" and
// "Hold Shift (or Alt) to select text" in the status footer), while strictly
// rejecting subagentApprovalCard, approvals/modals, fenced code blocks,
// assistant "● " bubble quotes, and duplicate survey blocks elsewhere on screen.
func agyDetectFeedbackSurvey(plainLines []string) (hasWorkingCancel bool, ok bool) {
	n := len(plainLines)
	if n < 2 {
		return false, false
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return false, false
	}
	scanStart := max(0, n-50)
	for i := scanStart; i < n; i++ {
		if isAgySurveyBlockerLine(plainLines[i]) {
			return false, false
		}
	}
	end := n - 1
	skipped := 0
	for end >= 0 && skipped < 16 {
		l := plainLines[end]
		if trimAgyASCIISpace(l) == "" {
			end--
			continue
		}
		if isAgySurveyFooterRejectLine(l) {
			return false, false
		}
		if agyWorkingCancelRe.MatchString(l) {
			hasWorkingCancel = true
			end--
			skipped++
			continue
		}
		if isAgyActiveFooterLine(l) {
			end--
			skipped++
			continue
		}
		prev := end - 1
		for prev >= 0 && trimAgyASCIISpace(plainLines[prev]) == "" {
			prev--
		}
		if prev >= 0 && !isAgySurveyFooterRejectLine(plainLines[prev]) && isAgyWrappedStatusPair(plainLines[prev], l) {
			if agyWorkingCancelRe.MatchString(plainLines[prev]) {
				hasWorkingCancel = true
			}
			end = prev - 1
			skipped += 2
			continue
		}
		break
	}
	if end < 0 {
		return false, false
	}
	nb := 0
	acc := ""
	surveyStart := -1
	allIndented := true
	for i := end; i >= 0 && nb < 10; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyCol0AssistantRe.MatchString(l) || agyFenceLineRe.MatchString(l) {
			return false, false
		}
		if strings.HasPrefix(strings.TrimSpace(l), "│") || strings.HasPrefix(strings.TrimSpace(l), "┃") || strings.HasPrefix(l, ">") {
			return false, false
		}
		if isAgyFeedbackSurveyLineExcluded(l) {
			return false, false
		}
		bsq := agySurveySqueeze(l)
		if bsq == "" {
			continue
		}
		if !(len(l) >= 2 && (l[0] == ' ' && l[1] == ' ' || l[0] == '\t')) {
			allIndented = false
		}
		acc = bsq + acc
		nb++
		if len(acc) > len(agySurveyCanonicalSqueezed) || !strings.HasSuffix(agySurveyCanonicalSqueezed, acc) {
			return false, false
		}
		if acc == agySurveyCanonicalSqueezed {
			surveyStart = i
			break
		}
	}
	if surveyStart < 0 {
		return false, false
	}
	// P0-4: unbound tool approval anywhere in the active screen or above the
	// survey strictly outranks ProactiveFeedbackModel.
	if agyClassifyNonBoxed(plainLines) == "waiting" || (surveyStart > 0 && agyClassifyNonBoxed(plainLines[:surveyStart]) == "waiting") {
		return false, false
	}
	// Upward anti-quote checks above surveyStart:
	// 1. Inside an unclosed markdown code fence.
	if agyIsInsideFenceBefore(plainLines, surveyStart) {
		return false, false
	}
	// 2. Markdown quote directly above surveyStart, or indented survey block
	//    (>=2 spaces / tab on every matched line) below a col-0 "● " assistant
	//    bubble without a horizontal divider in between.
	for i := surveyStart - 1; i >= 0; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" || isAgyDivider(l) {
			break
		}
		if strings.HasPrefix(l, "> ") || strings.HasPrefix(l, ">\t") {
			return false, false
		}
		if allIndented && agyCol0AssistantRe.MatchString(l) {
			return false, false
		}
	}
	if allIndented {
		for i := surveyStart - 1; i >= 0 && surveyStart-i <= 20; i-- {
			l := plainLines[i]
			if isAgyDivider(l) {
				break
			}
			if agyCol0AssistantRe.MatchString(l) {
				return false, false
			}
		}
	}
	// 4. Duplicate survey block anywhere earlier on screen.
	var aboveSq strings.Builder
	for i := 0; i < surveyStart; i++ {
		aboveSq.WriteString(agySurveySqueeze(plainLines[i]))
	}
	above := aboveSq.String()
	if strings.Contains(above, "how'sthecliexperiencesofar?") || strings.Contains(above, "[1]good[2]fine[3]bad[0]skip") {
		return false, false
	}
	return hasWorkingCancel, true
}

func agyScreenShowsFeedbackSurvey(plainLines []string) bool {
	_, ok := agyDetectFeedbackSurvey(plainLines)
	return ok
}

func isAgyVirtualSurveyBox(box []string) bool {
	return len(box) == 3 && box[0] == agyCanonicalTopRule && box[1] == "?" && box[2] == agyCanonicalTopRule
}

func isAgyGreyRGB(r, g, b int) bool {
	if r < 0 || r > 255 || g < 0 || g > 255 || b < 0 || b > 255 {
		return false
	}
	mn := min(r, min(g, b))
	mx := max(r, max(g, b))
	if mx-mn > 24 {
		return false
	}
	lum := (r + g + b) / 3
	return lum >= 70 && lum <= 195
}

func isAgyGrey256(n int) bool {
	return n == 8 || (n >= 240 && n <= 250)
}

func agyLineAllGrey(line string, firstLine bool) bool {
	dim, fgGrey, fgOther := false, false, false
	pastPrompt := !firstLine
	for len(line) > 0 {
		if loc := panelSGRRe.FindStringIndex(line); loc != nil && loc[0] == 0 {
			body := strings.TrimSuffix(strings.TrimPrefix(line[:loc[1]], "\x1b["), "m")
			params := strings.Split(body, ";")
			for i := 0; i < len(params); i++ {
				p := params[i]
				if strings.ContainsRune(p, ':') {
					sub := strings.Split(p, ":")
					switch sub[0] {
					case "38":
						if len(sub) >= 3 && sub[1] == "5" {
							if n, err := strconv.Atoi(sub[2]); err == nil && isAgyGrey256(n) {
								fgGrey, fgOther = true, false
							} else {
								fgGrey, fgOther = false, true
							}
						} else if len(sub) >= 5 && sub[1] == "2" {
							off := 2
							if len(sub) >= 6 {
								off = 3 // ISO-8613-6 colorspace ID slot: 38:2:<cs>:R:G:B
							}
							r, err1 := strconv.Atoi(sub[off])
							g, err2 := strconv.Atoi(sub[off+1])
							b, err3 := strconv.Atoi(sub[off+2])
							if err1 == nil && err2 == nil && err3 == nil && isAgyGreyRGB(r, g, b) {
								fgGrey, fgOther = true, false
							} else {
								fgGrey, fgOther = false, true
							}
						}
					case "39":
						fgGrey, fgOther = false, false
					}
					continue
				}
				switch p {
				case "", "0":
					dim, fgGrey, fgOther = false, false, false
				case "2":
					dim = true
				case "22":
					dim = false
				case "90":
					fgGrey, fgOther = true, false
				case "39":
					fgGrey, fgOther = false, false
				case "38":
					if i+2 < len(params) && params[i+1] == "5" {
						if n, err := strconv.Atoi(params[i+2]); err == nil && isAgyGrey256(n) {
							fgGrey, fgOther = true, false
						} else {
							fgGrey, fgOther = false, true
						}
						i += 2
					} else if i+4 < len(params) && params[i+1] == "2" {
						r, err1 := strconv.Atoi(params[i+2])
						g, err2 := strconv.Atoi(params[i+3])
						b, err3 := strconv.Atoi(params[i+4])
						if err1 == nil && err2 == nil && err3 == nil && isAgyGreyRGB(r, g, b) {
							fgGrey, fgOther = true, false
						} else {
							fgGrey, fgOther = false, true
						}
						i += 4
					}
				case "30", "31", "32", "33", "34", "35", "36", "37", "91", "92", "93", "94", "95", "96", "97":
					fgGrey, fgOther = false, true
				}
			}
			line = line[loc[1]:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		line = line[size:]
		if !pastPrompt {
			if r == '>' || r == '!' || r == ':' {
				pastPrompt = true
				continue
			}
			return false
		}
		if isAgyASCIISpace(r) {
			continue
		}
		if !fgGrey && !(dim && !fgOther) {
			return false
		}
	}
	return pastPrompt
}

func agyBoxPromptLine(lines []string, top, bot int) (int, bool) {
	inExpandedAttach := false
	for i := top + 1; i < bot; {
		l := lines[i]
		if trimAgyASCIISpace(l) == "" {
			inExpandedAttach = false
			i++
			continue
		}
		if agyHasCol0Chevron(l) {
			return i, true
		}
		if agyAuxMoreLinesRe.MatchString(l) {
			inExpandedAttach = false
			i++
			continue
		}
		if next := agyMatchAuxNoticeBlock(lines, i, bot); next > i {
			inExpandedAttach = false
			i = next
			continue
		}
		if next, expanded := agyMatchAuxAttachHeader(lines, i, bot); next > i {
			inExpandedAttach = expanded
			i = next
			continue
		}
		if inExpandedAttach {
			if next := agyMatchAuxAttachItem(lines, i, bot); next > i {
				i = next
				continue
			}
		}
		return 0, false
	}
	return 0, false
}

func agyIsInlineFoldUp(plainLines []string, promptIdx, bot int) bool {
	return promptIdx+1 < bot && len(plainLines[promptIdx]) > 1 && agyAuxMoreLinesRe.MatchString(plainLines[promptIdx][1:])
}

func agyBoxSpanHasUserDraft(rawLines, plainLines []string, top, promptIdx, bot int) bool {
	for i := top + 1; i < promptIdx; i++ {
		if agyAuxMoreLinesRe.MatchString(plainLines[i]) || strings.Contains(plainLines[i], "📎") {
			return true
		}
	}
	if agyIsInlineFoldUp(plainLines, promptIdx, bot) && (rawLines == nil || agyLineAllGrey(rawLines[promptIdx], true)) {
		return true
	}
	for i := promptIdx; i < bot; i++ {
		if i > promptIdx && agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
			return true
		}
		var t string
		if i == promptIdx {
			if len(plainLines[i]) > 1 {
				t = trimAgyASCIISpace(plainLines[i][1:])
			}
		} else {
			t = trimAgyASCIISpace(plainLines[i])
		}
		if t != "" && !agyLineAllGrey(rawLines[i], i == promptIdx) {
			return true
		}
	}
	return false
}

// agyBox mirrors agyBoxPipe on `printf '%s\n' "$ags"` and web's agyBox
// byte-for-byte.
func agyBox(ags string) ([]string, bool) {
	return agyBoxWithCols(ags, 0)
}

func agyBoxWithCols(ags string, paneCols int) ([]string, bool) {
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if box, ok := agyPromptBoxWithCols(rawLines, plainLines, paneCols); ok {
		return box, true
	}
	return nil, false
}

func agyPromptBoxWithCols(rawLines, plainLines []string, paneCols int) ([]string, bool) {
	box, _, _, ok := agyPromptBoxWithBoundsCols(rawLines, plainLines, paneCols)
	return box, ok
}

func agyPromptBoxWithBoundsCols(rawLines, plainLines []string, paneCols int) ([]string, int, int, bool) {
	return agyPromptBoxWithBoundsColsOpt(rawLines, plainLines, paneCols, true)
}

func agyPromptBoxWithBoundsColsOpt(rawLines, plainLines []string, paneCols int, checkSubagentAbove bool) ([]string, int, int, bool) {
	n := len(plainLines)
	if n < 3 {
		return nil, 0, 0, false
	}
	maxPlainCols := 0
	if paneCols < 12 {
		winStart := max(0, n-120)
		for i := winStart; i < n; i++ {
			if isAgyPlainRule(plainLines[i]) {
				if w, _, valid := agyDividerMetrics(trimRightAgyASCIISpace(plainLines[i])); valid && w > maxPlainCols {
					maxPlainCols = w
				}
			}
		}
	}
	isCandDiv := func(line string) bool {
		if !isAgyDivider(line) {
			return false
		}
		w, _, valid := agyDividerMetrics(trimRightAgyASCIISpace(line))
		if !valid {
			return false
		}
		if paneCols >= 12 {
			return w == paneCols
		}
		if !isAgyPlainRule(line) {
			return true
		}
		return maxPlainCols >= 12 && w == maxPlainCols
	}

	candBot := -1
	footerNonBlank := 0
	hasTabComplete := false
	hasUpDown := false
	prevFooterNB := ""
	for i := n - 1; i >= 0; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if isCandDiv(l) {
			candBot = i
			break
		}
		if agyHasCol0Chevron(l) {
			if !(hasTabComplete && strings.HasPrefix(l, ">") && len(l) > 1 && isAgyASCIISpace(rune(l[1])) && trimAgyASCIISpace(l[1:]) != "") {
				return nil, 0, 0, false
			}
		}
		footerNonBlank++
		if footerNonBlank > agyBoxMaxFooterScan {
			return nil, 0, 0, false
		}
		if isAgyModalHardLine(l) || isAgyPickerHardCloseLine(l) || (prevFooterNB != "" && isAgyModalHardPair(l, prevFooterNB)) {
			return nil, 0, 0, false
		}
		if strings.Contains(l, "↑/↓") {
			hasUpDown = true
		}
		if strings.Contains(strings.ToLower(l), "tab complete") {
			hasTabComplete = true
		}
		prevFooterNB = l
	}
	if candBot < 2 {
		return nil, 0, 0, false
	}
	if hasUpDown && !hasTabComplete {
		return nil, 0, 0, false
	}
	isAutocomplete := hasTabComplete
	if isAutocomplete {
		if footerNonBlank > agyBoxMaxAutocompleteLines {
			return nil, 0, 0, false
		}
	} else {
		if footerNonBlank > agyBoxMaxFooterLines {
			return nil, 0, 0, false
		}
		if _, okFooter := isAgyActiveFooterBlock(plainLines, candBot+1, n-1); !okFooter {
			return nil, 0, 0, false
		}
	}

	for shift := 0; shift <= agyBoxMaxShifts; shift++ {
		r := -1
		for i := candBot - 1; i >= 0 && candBot-i <= agyBoxMaxHeight; i-- {
			if isCandDiv(plainLines[i]) {
				r = i
				break
			}
		}
		if r < 0 || candBot-r < 2 {
			return nil, 0, 0, false
		}
		if pi, found := agyBoxPromptLine(plainLines, r, candBot); found {
			if checkSubagentAbove && (agyHasSubagentApprovalAboveBox(plainLines, r) || agyHasUnboundToolApprovalAboveBox(plainLines, r)) {
				return nil, 0, 0, false
			}
			if isAutocomplete && !agyBoxSpanHasUserDraft(rawLines, plainLines, r, pi, candBot) {
				return nil, 0, 0, false
			}
			out := make([]string, candBot-r+1)
			if !isAgyPlainRule(plainLines[r]) {
				out[0] = agyCanonicalTopRule
			} else {
				out[0] = plainLines[r]
			}
			for i := r + 1; i < pi; i++ {
				out[i-r] = plainLines[i]
			}
			chev := plainLines[pi][0]
			for i := pi; i < candBot; i++ {
				if i == pi && agyIsInlineFoldUp(plainLines, pi, candBot) && rawLines != nil && agyLineAllGrey(rawLines[pi], true) {
					out[i-r] = string(chev) + " " + trimAgyASCIISpace(plainLines[i][1:]) + "\t"
					continue
				}
				if i > pi && agyAuxMoreLinesDownRe.MatchString(plainLines[i]) {
					out[i-r] = plainLines[i]
					continue
				}
				t := trimAgyASCIISpace(plainLines[i])
				if i == pi {
					t = trimAgyASCIISpace(plainLines[i][1:])
				}
				if t == "" || agyLineAllGrey(rawLines[i], i == pi) {
					if i == pi {
						out[i-r] = string(chev)
					} else {
						out[i-r] = ""
					}
				} else {
					out[i-r] = plainLines[i]
				}
			}
			if !isAgyPlainRule(plainLines[candBot]) {
				out[candBot-r] = agyCanonicalTopRule
			} else {
				out[candBot-r] = plainLines[candBot]
			}
			return out, r, candBot, true
		}
		if shift == agyBoxMaxShifts {
			return nil, 0, 0, false
		}
		spanNB, okSpan := isAgyActiveFooterBlock(plainLines, r+1, candBot-1)
		if !okSpan {
			return nil, 0, 0, false
		}
		footerNonBlank += 1 + spanNB
		maxFooter := agyBoxMaxFooterLines
		if isAutocomplete {
			maxFooter = agyBoxMaxAutocompleteLines
		}
		if footerNonBlank > maxFooter {
			return nil, 0, 0, false
		}
		candBot = r
	}
	return nil, 0, 0, false
}

func agyBoxChevron(box []string) byte {
	if isAgyVirtualSurveyBox(box) {
		return '?'
	}
	if len(box) < 3 {
		return 0
	}
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			return box[i][0]
		}
	}
	return 0
}

func agyBoxDraftLineCount(box []string) int {
	if len(box) < 3 {
		return 2
	}
	pi := 0
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			pi = i
			break
		}
	}
	if pi == 0 {
		return 2
	}
	n := len(box) - 1 - pi
	folded := 0
	for i := 1; i < len(box)-1; i++ {
		if i < pi && agyAuxMoreLinesRe.MatchString(box[i]) {
			if m := agyFoldedMoreLinesRe.FindStringSubmatch(box[i]); m != nil {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					folded += v
				}
			}
		} else if i == pi && pi+1 < len(box)-1 {
			if m := agyTaggedInlineFoldUpRe.FindStringSubmatch(box[i]); m != nil {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					folded += v
				}
			}
		} else if i > pi && agyAuxMoreLinesDownRe.MatchString(box[i]) {
			if m := agyFoldedMoreLinesRe.FindStringSubmatch(box[i]); m != nil {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					folded += v
				}
			}
		}
	}
	if folded > 0 {
		n += folded + 2
	}
	if n < 2 {
		n = 2
	}
	if n > agyClearDraftMaxLines {
		n = agyClearDraftMaxLines
	}
	return n
}

func agyBoxHasText(box []string) bool {
	if isAgyVirtualSurveyBox(box) || len(box) < 3 {
		return false
	}
	pi := 0
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			pi = i
			break
		}
	}
	if pi == 0 {
		return false
	}
	for i := 1; i < pi; i++ {
		if agyAuxMoreLinesRe.MatchString(box[i]) || strings.Contains(box[i], "📎") {
			return true
		}
	}
	for i := pi; i < len(box)-1; i++ {
		if i > pi && agyAuxMoreLinesDownRe.MatchString(box[i]) {
			return true
		}
		t := trimAgyASCIISpace(box[i])
		if i == pi {
			t = trimAgyASCIISpace(box[i][1:])
		}
		if t != "" {
			return true
		}
	}
	return false
}

func agyBoxDigest(ags string) (string, bool) {
	return agyBoxDigestWithCols(ags, 0)
}

func agyBoxDigestWithCols(ags string, paneCols int) (string, bool) {
	box, ok := agyBoxWithCols(ags, paneCols)
	if !ok {
		return "", false
	}
	return sha256Hex([]byte(strings.Join(box, "\n") + "\n")), true
}

func agyAnchoredTailLinesWith24(plainLines []string) (tail12, tail24 []string, hasWorkingCancel bool) {
	end := len(plainLines) - 1
	skipped := 0
	for end >= 0 && skipped < 32 {
		l := plainLines[end]
		if trimAgyASCIISpace(l) == "" {
			end--
			continue
		}
		if agyWorkingCancelRe.MatchString(l) {
			hasWorkingCancel = true
		}
		if isAgyActiveFooterLine(l) {
			end--
			skipped++
			continue
		}
		break
	}
	for i := end; i >= 0 && len(tail24) < 24; i-- {
		if trimAgyASCIISpace(plainLines[i]) == "" {
			continue
		}
		if len(tail24) < 12 && agyWorkingCancelRe.MatchString(plainLines[i]) {
			hasWorkingCancel = true
		}
		tail24 = append(tail24, plainLines[i])
	}
	for l, r := 0, len(tail24)-1; l < r; l, r = l+1, r-1 {
		tail24[l], tail24[r] = tail24[r], tail24[l]
	}
	if len(tail24) > 12 {
		tail12 = tail24[len(tail24)-12:]
	} else {
		tail12 = tail24
	}
	return tail12, tail24, hasWorkingCancel
}

func agyTailLastStrongAskingIdx(tail []string) int {
	if len(tail) == 0 {
		return -1
	}
	last := -1
	for i, l := range tail {
		low := strings.ToLower(l)
		for _, w := range agyStrongAskingPhrases {
			if strings.Contains(low, w) {
				last = i
			}
		}
		if agyQuestionHeaderRe.MatchString(l) {
			last = i
		}
		if i > 0 {
			a := trimAgyASCIISpace(tail[i-1])
			b := trimAgyASCIISpace(l)
			sp := strings.ToLower(a + " " + b)
			tight := strings.ToLower(a + b)
			for _, w := range agyStrongAskingPhrases {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					last = i
				}
			}
		}
	}
	allowOnceIdx := -1
	allowPairIdx := -1
	for i, l := range tail {
		low := strings.ToLower(l)
		if strings.Contains(low, "allow once") {
			allowOnceIdx = i
		}
		if strings.Contains(low, "allow always") || strings.Contains(low, "deny") || strings.Contains(low, "reject") || strings.Contains(low, "confirm") || strings.Contains(low, "skip") {
			allowPairIdx = i
		}
	}
	if allowOnceIdx >= 0 && allowPairIdx >= 0 {
		if m := max(allowOnceIdx, allowPairIdx); m > last {
			last = m
		}
	}
	return last
}

func agyTailLastSubagentIdx(tail []string) int {
	if len(tail) == 0 {
		return -1
	}
	trimmed := make([]string, len(tail))
	for i, l := range tail {
		trimmed[i] = trimAgyASCIISpace(l)
	}
	last := -1
	for i, l := range trimmed {
		low := strings.ToLower(l)
		for _, w := range agySubagentViewPhrases {
			if strings.Contains(low, w) {
				last = i
			}
		}
		if i > 0 && trimmed[i-1] != "" && l != "" {
			sp := strings.ToLower(trimmed[i-1] + " " + l)
			tight := strings.ToLower(trimmed[i-1] + l)
			for _, w := range agySubagentViewPhrases {
				if strings.Contains(sp, w) || strings.Contains(tight, w) {
					last = i
				}
			}
		}
		if i >= 2 && trimmed[i-2] != "" && trimmed[i-1] != "" && l != "" {
			sp3 := strings.ToLower(trimmed[i-2] + " " + trimmed[i-1] + " " + l)
			for _, w := range agySubagentViewPhrases {
				if strings.Contains(sp3, w) {
					last = i
				}
			}
		}
	}
	return last
}

func agyLineHasNonToolPickerPhrase(line string) bool {
	low := strings.ToLower(line)
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func agyTailHasNonToolPickerPhrase(tail []string) bool {
	lowFoot := strings.ToLower(strings.Join(tail, "\n"))
	for _, w := range agyNonToolPickerPhrases {
		if strings.Contains(lowFoot, w) {
			return true
		}
	}
	return false
}

var agyQANonContMarkerRe = regexp.MustCompile(`^(?:[>!:●⎿▸►▶▾⋮]|[ \t]*(?:●|⎿|▸|►|▶|▾|⋮|─|━)|(?i)\?[ \t]+for[ \t]+shortcuts(?:[ \t]|$))`)

func agyIsNumberedQAContLine(line string) bool {
	if trimAgyASCIISpace(line) == "" || isAgyDivider(line) {
		return false
	}
	if agyQANonContMarkerRe.MatchString(line) || agyFooterOptionLineRe.MatchString(line) {
		return false
	}
	if agyLineHasNonToolPickerPhrase(line) {
		return false
	}
	return true
}

func agyMenuHasActivePickerHeader(tail24 []string, menuStart int, isConfirmFoot bool) bool {
	if menuStart <= 0 {
		return false
	}
	if agyLineHasNonToolPickerPhrase(tail24[menuStart-1]) {
		return true
	}
	if isConfirmFoot {
		return false
	}
	for k := 1; k <= 3 && menuStart-k >= 0; k++ {
		l := tail24[menuStart-k]
		if agyLineHasNonToolPickerPhrase(l) {
			return true
		}
		t := trimAgyASCIISpace(l)
		if t == "" || strings.HasSuffix(t, "?") || isAgyDivider(l) || agyCol0AssistantRe.MatchString(l) {
			return false
		}
	}
	return false
}

func agyTailNumberedQAMenuIdx(tail24 []string, tail12Len int) int {
	if len(tail24) == 0 || tail12Len <= 0 {
		return -1
	}
	menuEnd := -1
	for i := len(tail24) - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail24[i]) {
			menuEnd = i
			break
		}
	}
	if menuEnd < 0 || menuEnd+1 >= len(tail24) {
		return -1
	}
	foot := strings.Join(tail24[menuEnd+1:], "\n")
	lowFoot := strings.ToLower(foot)
	isConfirmFoot := strings.Contains(lowFoot, "enter confirm") || strings.Contains(lowFoot, "esc skip") || strings.Contains(lowFoot, "esc later")
	isCancelFoot := strings.Contains(lowFoot, "esc cancel") && !agyPickerEnterActionRe.MatchString(foot)
	isAnyEscDialogFoot := isConfirmFoot || isCancelFoot || agyPickerEscWordRe.MatchString(foot)
	if !isAnyEscDialogFoot {
		return -1
	}
	menuStart := menuEnd
	hasCursor := agyChoiceCursorRe.MatchString(tail24[menuEnd])
	for i := menuEnd - 1; i >= 0; i-- {
		if agyFooterOptionLineRe.MatchString(tail24[i]) {
			menuStart = i
			if agyChoiceCursorRe.MatchString(tail24[i]) {
				hasCursor = true
			}
			continue
		}
		if agyIsNumberedQAContLine(tail24[i]) {
			optIdx := -1
			for j := i - 1; j >= 0 && i-j <= 10; j-- {
				if agyFooterOptionLineRe.MatchString(tail24[j]) {
					optIdx = j
					break
				}
				if !agyIsNumberedQAContLine(tail24[j]) {
					break
				}
			}
			if optIdx >= 0 {
				menuStart = optIdx
				if agyChoiceCursorRe.MatchString(tail24[optIdx]) {
					hasCursor = true
				}
				i = optIdx
				continue
			}
		}
		break
	}
	if !hasCursor {
		for i := menuEnd - 1; i >= 0; i-- {
			if isAgyDivider(tail24[i]) || agyCol0AssistantRe.MatchString(tail24[i]) {
				break
			}
			if agyChoiceCursorRe.MatchString(tail24[i]) {
				hasCursor = true
				if i < menuStart {
					menuStart = i
				}
				break
			}
		}
	}
	if !agyOptionOneLineRe.MatchString(tail24[menuStart]) {
		return tail12Len - 1
	}
	if (!isConfirmFoot && !isCancelFoot) || !hasCursor {
		return -1
	}
	if agyMenuHasActivePickerHeader(tail24, menuStart, isConfirmFoot) {
		return -1
	}
	return tail12Len - 1
}

func agyClassifyNonBoxed(plainLines []string) string {
	if agyHasSubagentApprovalCard(plainLines) {
		return "waiting"
	}
	tail, tail24, hasWorkingCancel := agyAnchoredTailLinesWith24(plainLines)
	if len(tail) == 0 {
		if hasWorkingCancel {
			return "working"
		}
		return "unknown"
	}
	strongIdx := max(agyTailLastStrongAskingIdx(tail), agyTailNumberedQAMenuIdx(tail24, len(tail)))
	subIdx := agyTailLastSubagentIdx(tail)
	if strongIdx >= 0 && strongIdx >= subIdx {
		return "waiting"
	}
	if subIdx >= 0 {
		if hasWorkingCancel {
			return "subagent_working"
		}
		return "subagent"
	}
	if agyTailLooksLikePicker(tail) {
		if hasWorkingCancel {
			return "dialog_working"
		}
		return "dialog"
	}
	foot := strings.Join(tail, "\n")
	lowFoot := strings.ToLower(foot)
	if strings.Contains(lowFoot, "enter confirm") || strings.Contains(lowFoot, "↑/↓ navigate") || agyChoiceCursorRe.MatchString(foot) {
		return "waiting"
	}
	if hasWorkingCancel {
		return "working"
	}
	return "unknown"
}

func agyTailLooksLikePicker(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	if agyTailHasNonToolPickerPhrase(tail) {
		return true
	}
	start := max(0, len(tail)-4)
	hasNav := false
	hasEsc := false
	for _, l := range tail[start:] {
		if agyNuxCardLineRe.MatchString(l) {
			continue
		}
		t := strings.TrimSpace(l)
		if t == "" || agyWorkingCancelRe.MatchString(t) {
			continue
		}
		if agyPickerEscCloseRe.MatchString(t) {
			return true
		}
		if agyPickerNavRe.MatchString(t) {
			hasNav = true
		}
		if agyPickerEscWordRe.MatchString(t) {
			hasEsc = true
		}
	}
	return hasNav && hasEsc
}

func agyIsActiveRunningItemRow(l string) bool {
	if agyCompletedItemPrefixRe.MatchString(l) {
		return false
	}
	if agyCompletedItemWordRe.MatchString(l) {
		return false
	}
	return agyPositiveRunSpinnerRe.MatchString(l) || agyActiveItemGlyphRe.MatchString(l)
}

func agyHasPositiveRunningEvidence(bodyLines, footerLines []string) bool {
	for _, l := range footerLines {
		if agyPositiveRunQueuedRe.MatchString(l) || agyIsActiveRunningItemRow(l) || agyActiveSummaryRe.MatchString(l) {
			return true
		}
	}
	checked := 0
	for i := len(bodyLines) - 1; i >= 0 && checked < 24; i-- {
		l := bodyLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		checked++
		if agyWorkingCancelRe.MatchString(l) || isAgyDivider(l) {
			continue
		}
		// Never treat completed assistant/task bullets ("● ...", "✓ ...", "✗ ..."),
		// user message bullets ("• ..."), or prompt lines ("> ...", "! ...", ": ...")
		// as active running indicators (prevents "● Running tests is now complete."
		// or "● [00:01:02] Background tests finished" + stale cancel footer from
		// passing strict astop).
		if agyCompletedItemPrefixRe.MatchString(l) || strings.HasPrefix(l, "• ") || agyHasCol0Chevron(l) {
			continue
		}
		if agyPositiveRunSpinnerRe.MatchString(l) ||
			agyPositiveRunVerbRe.MatchString(l) ||
			agyPositiveRunStrictTimRe.MatchString(l) ||
			agyPositiveRunQueuedRe.MatchString(l) ||
			agyIsActiveRunningItemRow(l) ||
			agyActiveSummaryRe.MatchString(l) {
			return true
		}
	}
	return false
}

func agyHasAutocompleteOrInFileSearch(lines []string) bool {
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 20; i-- {
		l := lines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		checked++
		low := strings.ToLower(l)
		if strings.Contains(low, "tab complete") || agyInFileSearchRe.MatchString(l) {
			return true
		}
	}
	return false
}

// agyStopGateState classifies a live agy screen for the strict astop interrupt
// gate using positive running evidence:
//   - "waiting": active subagentApprovalCard / approval / question / trust /
//     numbered-QA dialog (refuse, exit 9)
//   - "survey":  ProactiveFeedbackModel survey (refuse, exit 10, proactive_feedback)
//   - "dialog":  non-tool picker, /btw, subagent view, autocomplete, in-file
//     search, idle prompt, or any screen lacking positive running evidence
//     (refuse, exit 10)
//   - "running": explicit positive running/tool-execution evidence + "esc to
//     cancel" footer, with all modals/surveys/approvals/autocomplete excluded
func agyStopGateState(ags string, paneCols int) string {
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if box, top, bot, hasRawBox := agyPromptBoxWithBoundsColsOpt(rawLines, plainLines, paneCols, false); hasRawBox {
		if agyHasSubagentApprovalAboveBox(plainLines, top) || agyHasUnboundToolApprovalAboveBox(plainLines, top) || agyHasSubagentApprovalCardExcluding(plainLines, top, bot) {
			return "waiting"
		}
		if agyBoxChevron(box) == ':' {
			return "dialog"
		}
		footer := plainLines[bot+1:]
		hasWC := false
		for _, fl := range footer {
			low := strings.ToLower(fl)
			if strings.Contains(low, "tab complete") || strings.Contains(fl, "↑/↓") || agyInFileSearchRe.MatchString(fl) || isAgyPickerHardCloseLine(fl) {
				return "dialog"
			}
			if agyWorkingCancelRe.MatchString(fl) {
				hasWC = true
			}
		}
		if !hasWC {
			return "dialog"
		}
		if agyHasAutocompleteOrInFileSearch(plainLines[:top]) {
			return "dialog"
		}
		if agyHasPositiveRunningEvidence(plainLines[:top], footer) {
			return "running"
		}
		return "dialog"
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return "waiting"
	}
	cls := agyClassifyNonBoxed(plainLines)
	if cls == "waiting" {
		return "waiting"
	}
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return "survey"
	}
	if agyHasAutocompleteOrInFileSearch(plainLines) {
		return "dialog"
	}
	switch cls {
	case "working":
		if agyHasPositiveRunningEvidence(plainLines, nil) {
			return "running"
		}
		return "dialog"
	default:
		return "dialog"
	}
}

// agyPostPasteWaitState classifies a live agy screen during post-paste
// verification when waiting() returned r.st == "waiting":
//   - "waiting": active subagentApprovalCard / approval / question / trust /
//     numbered-QA dialog (immediate exit 5, 0 retries, 0 Enter keys)
//   - "survey":  ProactiveFeedbackModel survey (immediate exit 27, 0 retries)
//   - "dialog":  explicit picker, /btw, subagent view, autocomplete, or
//     in-file search (immediate exit 27, 0 retries)
//   - "unknown": unrecognized / transient mid-redraw frame lacking any
//     approval, survey, or explicit dialog (retry briefly before failing closed)
func agyPostPasteWaitState(ags string, paneCols int) string {
	if agyHasSubagentApprovalOrUnboundApproval([]byte(ags), paneCols) {
		return "waiting"
	}
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return "waiting"
	}
	cls := agyClassifyNonBoxed(plainLines)
	if cls == "waiting" {
		return "waiting"
	}
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return "survey"
	}
	if cls == "dialog" || cls == "dialog_working" || cls == "subagent" || cls == "subagent_working" || agyHasAutocompleteOrInFileSearch(plainLines) {
		return "dialog"
	}
	return "unknown"
}

// agyEscPanelSafe reports whether an agy screen is currently showing an active
// non-input, non-working, non-approval panel where sending Esc is safe
// (i.e. has NOT closed back to PromptModel, entered a working turn, or switched
// to an approval/question/subagentApprovalCard dialog).
func agyEscPanelSafe(ags string, paneCols int) bool {
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	if strings.TrimSpace(panelSGRRe.ReplaceAllString(clean, "")) == "" {
		return false
	}
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if _, _, _, hasRawBox := agyPromptBoxWithBoundsColsOpt(rawLines, plainLines, paneCols, false); hasRawBox {
		return false
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return false
	}
	cls := agyClassifyNonBoxed(plainLines)
	if cls == "waiting" {
		return false
	}
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return false
	}
	switch cls {
	case "dialog", "subagent":
		return true
	default:
		return false
	}
}

// agyHasSubagentApprovalOrUnboundApproval reports whether an agy screen is
// showing subagentApprovalCard or any unbound tool approval / question / trust
// dialog that MUST NOT receive keys via look / look:<digest> or panel channels.
func agyHasSubagentApprovalOrUnboundApproval(raw []byte, paneCols int) bool {
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(string(raw)), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	if _, top, bot, hasRawBox := agyPromptBoxWithBoundsColsOpt(rawLines, plainLines, paneCols, false); hasRawBox {
		return agyHasSubagentApprovalAboveBox(plainLines, top) || agyHasUnboundToolApprovalAboveBox(plainLines, top) || agyHasSubagentApprovalCardExcluding(plainLines, top, bot)
	}
	if agyHasSubagentApprovalCard(plainLines) {
		return true
	}
	return agyClassifyNonBoxed(plainLines) == "waiting"
}

func agyBoxHasAttachments(box []string) bool {
	if isAgyVirtualSurveyBox(box) || len(box) < 3 {
		return false
	}
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			break
		}
		if strings.Contains(box[i], "📎") {
			return true
		}
	}
	return false
}

func agyBoxFoldedCounts(box []string) (up, down int) {
	if isAgyVirtualSurveyBox(box) || len(box) < 3 {
		return 0, 0
	}
	pi := 0
	for i := 1; i < len(box)-1; i++ {
		if agyHasCol0Chevron(box[i]) {
			pi = i
			break
		}
	}
	if pi == 0 {
		return 0, 0
	}
	for i := 1; i < pi; i++ {
		if m := agyFoldedMoreLinesRe.FindStringSubmatch(box[i]); m != nil && strings.Contains(box[i], "↑") {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				up += v
			}
		}
	}
	if pi+1 < len(box)-1 {
		if m := agyTaggedInlineFoldUpRe.FindStringSubmatch(box[pi]); m != nil {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				up += v
			}
		}
	}
	for i := pi + 1; i < len(box)-1; i++ {
		if m := agyFoldedMoreLinesRe.FindStringSubmatch(box[i]); m != nil && strings.Contains(box[i], "↓") {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				down += v
			}
		}
	}
	return up, down
}

// agyScreenHasVimModeFooter reports whether the status footer strictly below
// agy's active PromptModel box carries an explicit Vim mode marker
// ("-- NORMAL --", "-- VISUAL --", "-- V-LINE --", "-- V-BLOCK --", "[NORMAL]",
// etc.) so Stage 2 ggdG can NEVER be spoofed by user draft text or triggered
// blindly in Insert mode.
func agyScreenHasVimModeFooter(plain string) bool {
	lines := strings.Split(strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(plain), "\n"), "\n")
	n := len(lines)
	bot := -1
	for i := n - 1; i >= 1; i-- {
		if agyHasCol0Chevron(lines[i]) {
			for j := i + 1; j < n && j-i <= agyBoxMaxHeight; j++ {
				if isAgyDivider(lines[j]) {
					bot = j
					break
				}
			}
			break
		}
	}
	if bot < 0 {
		return false
	}
	for i := bot + 1; i < n; i++ {
		if agyVimModeFooterRe.MatchString(lines[i]) {
			return true
		}
	}
	return false
}

// agyPostPasteHasDraft verifies the post-paste PromptModel safety invariants:
//   - box is a valid non-virtual PromptModel box (not a "?" feedback survey),
//   - the prompt chevron is normal chat '>' (rejects '!' shell mode and ':' search mode),
//   - the box holds non-empty draft content (visible non-grey draft row,
//     standalone or inline '↑/↓ N more lines' folded draft, or '📎' attachment chip).
//
// Post-paste pre-Enter never reverse-renders wantText from terminal layout so
// collapsed paste placeholders, inline fold indicators, tab expansion, narrow
// wrapping, media attachment chips, and future CLI visual updates cannot cause
// false refusals.
func agyPostPasteHasDraft(box []string) bool {
	if isAgyVirtualSurveyBox(box) || len(box) < 3 {
		return false
	}
	if agyBoxChevron(box) != '>' {
		return false
	}
	if agyBoxHasText(box) {
		return true
	}
	up, down := agyBoxFoldedCounts(box)
	return up > 0 || down > 0 || agyBoxHasAttachments(box)
}

// agyActiveQueuedDigestWithCols returns a SHA-256 hex digest of ALL active
// (non-paused) queued messages directly above agy's empty ">" input box, or
// ok=false if the box is absent/non-empty/non-">" or the queue is paused,
// gone, or extends past the scan limit.
func agyActiveQueuedDigestWithCols(ags string, paneCols int) (string, bool) {
	clean := strings.TrimRight(strings.NewReplacer("\x00", "", "\r", "").Replace(ags), "\n")
	rawLines := strings.Split(clean, "\n")
	plainLines := make([]string, len(rawLines))
	for i, l := range rawLines {
		plainLines[i] = trimRightAgyASCIISpace(panelSGRRe.ReplaceAllString(l, ""))
	}
	box, ok := agyPromptBoxWithCols(rawLines, plainLines, paneCols)
	if !ok || isAgyVirtualSurveyBox(box) || agyBoxChevron(box) != '>' || agyBoxHasText(box) {
		return "", false
	}
	// Locate the exact top & bottom line indices of the active prompt box.
	n := len(plainLines)
	top, bot := -1, -1
	for i := n - 1; i >= 1; i-- {
		if agyHasCol0Chevron(plainLines[i]) && plainLines[i][0] == '>' {
			for j := i - 1; j >= 0 && i-j <= 12; j-- {
				if isAgyDivider(plainLines[j]) {
					top = j
					break
				}
			}
			for j := i + 1; j < n && j-i <= agyBoxMaxHeight; j++ {
				if isAgyDivider(plainLines[j]) {
					bot = j
					break
				}
			}
			break
		}
	}
	if top < 1 || bot <= top {
		return "", false
	}
	hasFooterHint := false
	for i := bot + 1; i < n; i++ {
		if agyQueuedEditFooterRe.MatchString(plainLines[i]) || strings.Contains(strings.ToLower(plainLines[i]), "alt+m to send immediately") {
			hasFooterHint = true
			break
		}
	}
	end := top - 1
	if end >= 0 && trimAgyASCIISpace(plainLines[end]) == "" {
		end--
	}
	if end < 0 {
		return "", false
	}
	minStart := max(0, end-64)
	blockStart := end + 1
	sawBlockHint := false
	pendingCont := false
	bounded := false
	stopIdx := -1
	for i := end; i >= minStart; i-- {
		raw := plainLines[i]
		if trimAgyASCIISpace(raw) == "" {
			bounded = true
			break
		}
		if agyQueuedPausedRe.MatchString(raw) {
			return "", false
		}
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			b := strings.TrimSpace(m[1])
			if strings.Contains(b, "(ctrl+o to expand)") || strings.Contains(b, "(ctrl+o to collapse)") {
				return "", false
			}
			pendingCont = false
			blockStart = i
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			if pendingCont {
				return "", false
			}
			sawBlockHint = true
			blockStart = i
			continue
		}
		if agyQueuedContRe.MatchString(raw) && !agyQueuedNonCont.MatchString(raw) && !isAgyDivider(raw) {
			pendingCont = true
			blockStart = i
			continue
		}
		stopIdx = i
		bounded = true
		break
	}
	if !bounded && minStart > 0 {
		return "", false
	}
	if pendingCont {
		return "", false
	}
	if stopIdx >= 0 {
		sr := plainLines[stopIdx]
		if !isAgyDivider(sr) && !agyCol0AssistantRe.MatchString(sr) {
			for j := stopIdx - 1; j >= 0; j-- {
				if isAgyDivider(plainLines[j]) || agyCol0AssistantRe.MatchString(plainLines[j]) {
					break
				}
				if agyQueuedBulletRe.MatchString(plainLines[j]) {
					return "", false
				}
			}
		}
	}
	if blockStart > end {
		return "", false
	}
	var rawItems []string
	for i := blockStart; i <= end; i++ {
		raw := plainLines[i]
		if m := agyQueuedBulletRe.FindStringSubmatch(raw); m != nil {
			rawItems = append(rawItems, strings.TrimSpace(m[1]))
			continue
		}
		if agyQueuedEditRe.MatchString(raw) {
			continue
		}
		if len(rawItems) > 0 && agyQueuedContRe.MatchString(raw) {
			rawItems[len(rawItems)-1] += " " + strings.TrimSpace(raw)
		}
	}
	if len(rawItems) == 0 {
		return "", false
	}
	hasInlineHint := false
	for _, it := range rawItems {
		if strings.Contains(it, "(ctrl+o to expand)") || strings.Contains(it, "(ctrl+o to collapse)") {
			return "", false
		}
		if agyQueuedHintRe.MatchString(it) {
			hasInlineHint = true
		}
	}
	if !sawBlockHint && !hasFooterHint && !hasInlineHint {
		return "", false
	}
	items := make([]string, 0, len(rawItems))
	for _, it := range rawItems {
		text := strings.TrimSpace(agyQueuedHintRe.ReplaceAllString(it, ""))
		if text == "" {
			text = strings.TrimSpace(it)
		}
		if text == "" {
			continue
		}
		items = append(items, text)
	}
	if len(items) == 0 {
		return "", false
	}
	return sha256Hex([]byte(strings.Join(items, "\n") + "\n")), true
}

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
	t := strings.TrimRight(line, " \t")
	if len(t) < 36 {
		return false
	}
	return strings.ReplaceAll(t, "─", "") == ""
}

func isDevinTopRule(line string, wantWidth int) bool {
	t := strings.TrimRight(line, " \t")
	if isDevinBottomRule(t) {
		return len(t)/3 == wantWidth
	}
	if !strings.HasPrefix(t, "────") || !strings.HasSuffix(t, "─") || strings.Count(t, "─") < 8 {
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

// devinBox mirrors devinBoxPipe and convo.DevinBox on `printf '%s\n' "$dvs"`.
// The bottom border must be the full-width rule directly above the status bar
// (optionally followed by slash-completion rows), with matching top-border
// display width and '❭' on top+1. Never falls back to rules inside a draft.
func devinBox(dvs string) ([]string, bool) {
	s := strings.NewReplacer("\x00", "", "\r", "").Replace(dvs)
	s = panelSGRRe.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	last := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			last = i
			break
		}
	}
	if last < 3 {
		return nil, false
	}
	statusIdx := last
	if isDevinSlashCompletionLine(lines[statusIdx]) {
		steps := 0
		for statusIdx >= 0 && steps < 16 {
			if strings.TrimSpace(lines[statusIdx]) == "" {
				statusIdx--
				continue
			}
			if !isDevinSlashCompletionLine(lines[statusIdx]) {
				break
			}
			statusIdx--
			steps++
		}
	}
	if statusIdx < 3 || !isDevinStatusLine(lines[statusIdx]) {
		return nil, false
	}
	bot := statusIdx - 1
	if !isDevinBottomRule(lines[bot]) {
		return nil, false
	}
	botW := len(lines[bot]) / 3
	for i := bot - 2; i >= 0 && bot-i <= 40; i-- {
		if !isDevinTopRule(lines[i], botW) {
			continue
		}
		if strings.HasPrefix(lines[i+1], "❭") {
			return lines[i : bot+1], true
		}
	}
	return nil, false
}

func devinBoxDigest(dvs string) (string, bool) {
	box, ok := devinBox(dvs)
	if !ok {
		return "", false
	}
	return sha256Hex([]byte(strings.Join(box, "\n") + "\n")), true
}

// devinApprovalSelectedTarget delegates to convo.CheckDialogReady("devin", ...)
// so Devin approval selection requires the strict "↵ confirm" footer contract.
func devinApprovalSelectedTarget(raw []byte) (string, bool) {
	rd := convo.CheckDialogReady("devin", string(raw))
	if !rd.Ready || rd.Menu == nil || rd.Menu.Selected < 0 || rd.Menu.Selected >= len(rd.Menu.Options) {
		return "", false
	}
	return rd.Menu.Options[rd.Menu.Selected].Target, true
}
