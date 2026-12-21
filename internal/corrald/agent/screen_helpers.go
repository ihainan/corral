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
	agyBoxMaxFooterLines       = 8
	agyBoxMaxAutocompleteLines = 20
	agyBoxMaxFooterScan        = 24
	agyBoxMaxShifts            = 2
)

var (
	agyContextDividerRe         = regexp.MustCompile(`^─{2,}[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?(?:[ \t]+ctx)?[ \t]+─{2,}[ \t]*$`)
	agyContextDividerCtxFirstRe = regexp.MustCompile(`^─{2,}[ \t]+ctx[ \t]+[0-9]{1,3}%(?:[ \t]*·[ \t]*[0-9]+(?:\.[0-9]+)?[kKmM]?/[0-9]+(?:\.[0-9]+)?[kKmM]?)?[ \t]+─{2,}[ \t]*$`)
	agyAuxMoreLinesRe           = regexp.MustCompile(`^[ \t]*↑[ \t]+[0-9]+[ \t]+more[ \t]+lines?[ \t]*$`)
	agyFoldedMoreLinesRe        = regexp.MustCompile(`^[ \t]*[↑↓][ \t]+([0-9]+)[ \t]+more[ \t]+lines?[ \t]*$`)
	agyAuxAttachRe              = regexp.MustCompile(`^[ \t]*(?:[▸►▶][ \t]+)?📎`)
	agyAuxInterruptedRe         = regexp.MustCompile(`^[ \t]*⎿[ \t]+(?:Interrupted|Compaction cancelled)(?:[ \t·]|$)`)
	agyCol0ChevronRe            = regexp.MustCompile(`^[>!:](?:[ \t]|$)`)
	agyFooterOptionLineRe       = regexp.MustCompile(`^[ \t]*(?:[>›❯][ \t]*)?[0-9]+\.[ \t]`)
	agyFooterCheckboxLineRe     = regexp.MustCompile(`^[ \t]*\[[ xX✓]\][ \t]`)
	agyCol0AssistantRe          = regexp.MustCompile(`^●[ \t]`)
	agyQuestionHeaderRe         = regexp.MustCompile(`(?im)^[ \t]*Question[ \t]+\d+/\d+`)
	agyWorkingCancelRe          = regexp.MustCompile(`(?i)^\s*esc\s+to\s+cancel\b`)
	agyActiveItemRowRe          = regexp.MustCompile(`(?i)^[ \t]*[●◐○◌▸►▶][ \t]+(?:\[[0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?\]|.*[ \t]+(?:running|working|queued|in progress|\(running\)|\(working\)|\(queued\)|[0-9]+[hms][0-9hms]*)[ \t]*$)`)
	agyActiveSummaryRe          = regexp.MustCompile(`(?i)^[ \t]*(?:·[ \t]*)?[0-9]+[ \t]+(?:background[ \t]+tasks?|task\(s\))(?:[^a-z0-9_]|$)`)
	agyFooterStatusRe           = regexp.MustCompile(`(?i)(?:^[ \t]*(?:\? for shortcuts|esc to cancel|press up to edit queued messages|press \? for help|update available|shift\+tab)(?:[ \t]|$)|^[ \t]*(?:auto|plan|accept[- ]edits|default)[ \t]+·[ \t]+|[ \t]{2,}(?:auto|plan|accept[- ]edits)[ \t]+·[ \t]+|^[ \t]*(?:gemini|orchestrator|gpt-oss|claude)[a-z0-9 .()_-]*[ \t]+·[ \t]+(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|^[ \t]*·[ \t]*(?:none|low|medium|high|xhigh|max|extra)(?:[ \t·]|$)|⚑[ \t]*[0-9]+[ \t]+needs[ \t]+you|alt\+\[[ \t]*agents)`)
)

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
	"do you trust",
	"do you want to",
	"enter confirm",
	"esc skip",
	"tab amend",
	"ctrl+g edit/expand",
	"ctrl+r review",
	"scroll full command",
	"your answer:",
	"submit all",
}

var agyPickerClosePhrases = []string{
	"esc to close",
	"esc close",
	"esc back",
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

func isAgyBoxAuxHeader(s string) bool {
	if trimAgyASCIISpace(s) == "" {
		return true
	}
	return agyAuxMoreLinesRe.MatchString(s) || agyAuxAttachRe.MatchString(s) || agyAuxInterruptedRe.MatchString(s)
}

func agyHasCol0Chevron(s string) bool {
	return agyCol0ChevronRe.MatchString(s)
}

func isAgyModalHardLine(s string) bool {
	if agyCol0AssistantRe.MatchString(s) ||
		agyFooterOptionLineRe.MatchString(s) ||
		agyFooterCheckboxLineRe.MatchString(s) ||
		agyQuestionHeaderRe.MatchString(s) {
		return true
	}
	low := strings.ToLower(s)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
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
	low := strings.ToLower(line)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return false
		}
	}
	if isAgyDivider(line) {
		return true
	}
	return agyFooterStatusRe.MatchString(line) || agyActiveItemRowRe.MatchString(line) || agyActiveSummaryRe.MatchString(line)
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
	low := strings.ToLower(line)
	for _, p := range agyModalHardPhrases {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

var agySurveyBlockerPhrases = []string{
	"viewing subagent",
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

func agyScreenShowsFeedbackSurvey(plainLines []string) bool {
	n := len(plainLines)
	if n < 2 {
		return false
	}
	scanStart := max(0, n-50)
	for i := scanStart; i < n; i++ {
		if isAgySurveyBlockerLine(plainLines[i]) {
			return false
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
		if agyWorkingCancelRe.MatchString(l) || isAgySurveyFooterRejectLine(l) {
			return false
		}
		if isAgyActiveFooterLine(l) {
			end--
			skipped++
			continue
		}
		break
	}
	if end < 0 {
		return false
	}
	nb := 0
	acc := ""
	for i := end; i >= 0 && nb < 10; i-- {
		l := plainLines[i]
		if trimAgyASCIISpace(l) == "" {
			continue
		}
		if agyCol0AssistantRe.MatchString(l) {
			break
		}
		if isAgyFeedbackSurveyLineExcluded(l) {
			return false
		}
		bsq := agySurveySqueeze(l)
		if bsq == "" {
			continue
		}
		acc = bsq + acc
		nb++
		if len(acc) > len(agySurveyCanonicalSqueezed) || !strings.HasSuffix(agySurveyCanonicalSqueezed, acc) {
			return false
		}
		if acc == agySurveyCanonicalSqueezed {
			return true
		}
	}
	return false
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
	for i := top + 1; i < bot; i++ {
		if isAgyBoxAuxHeader(lines[i]) {
			continue
		}
		if agyHasCol0Chevron(lines[i]) {
			return i, true
		}
		return 0, false
	}
	return 0, false
}

func agyBoxSpanHasUserDraft(rawLines, plainLines []string, promptIdx, bot int) bool {
	for i := promptIdx; i < bot; i++ {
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
	if agyScreenShowsFeedbackSurvey(plainLines) {
		return []string{agyCanonicalTopRule, "?", agyCanonicalTopRule}, true
	}
	return nil, false
}

func agyPromptBoxWithCols(rawLines, plainLines []string, paneCols int) ([]string, bool) {
	n := len(plainLines)
	if n < 3 {
		return nil, false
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
			return nil, false
		}
		footerNonBlank++
		if footerNonBlank > agyBoxMaxFooterScan {
			return nil, false
		}
		if isAgyModalHardLine(l) || isAgyPickerHardCloseLine(l) {
			return nil, false
		}
		if strings.Contains(l, "↑/↓") {
			hasUpDown = true
		}
		if strings.Contains(strings.ToLower(l), "tab complete") {
			hasTabComplete = true
		}
	}
	if candBot < 2 {
		return nil, false
	}
	if hasUpDown && !hasTabComplete {
		return nil, false
	}
	isAutocomplete := hasTabComplete
	if isAutocomplete {
		if footerNonBlank > agyBoxMaxAutocompleteLines {
			return nil, false
		}
	} else if footerNonBlank > agyBoxMaxFooterLines {
		return nil, false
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
			return nil, false
		}
		if pi, found := agyBoxPromptLine(plainLines, r, candBot); found {
			if isAutocomplete && !agyBoxSpanHasUserDraft(rawLines, plainLines, pi, candBot) {
				return nil, false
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
			return out, true
		}
		if shift == agyBoxMaxShifts {
			return nil, false
		}
		for k := r + 1; k < candBot; k++ {
			lk := plainLines[k]
			if trimAgyASCIISpace(lk) == "" {
				continue
			}
			if isAgyModalExclusionLine(lk) || agyHasCol0Chevron(lk) {
				return nil, false
			}
		}
		candBot = r
	}
	return nil, false
}

func agyBoxChevron(box []string) byte {
	if isAgyVirtualSurveyBox(box) {
		return '?'
	}
	if len(box) < 3 {
		return 0
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok || len(box[pi]) == 0 {
		return 0
	}
	return box[pi][0]
}

func agyBoxDraftLineCount(box []string) int {
	if len(box) < 3 {
		return 2
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok {
		return 2
	}
	n := len(box) - 1 - pi
	folded := 0
	for i := 1; i < len(box)-1; i++ {
		if m := agyFoldedMoreLinesRe.FindStringSubmatch(box[i]); m != nil {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				folded += v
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
	if len(box) < 3 {
		return false
	}
	pi, ok := agyBoxPromptLine(box, 0, len(box)-1)
	if !ok {
		return false
	}
	for i := pi; i < len(box)-1; i++ {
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
