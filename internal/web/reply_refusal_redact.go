package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
)

const (
	redactedPrefix     = "[REDACTED:"
	redactedToken      = "[REDACTED]"
	redactedPrivateKey = "[REDACTED PRIVATE KEY]"
)

var (
	// Complete or truncated PEM private key blocks.
	reRedactPEMFull = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reRedactPEMOpen = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*$`)

	// Provider API keys / tokens by recognizable shape.
	reRedactOpenAIAnthropic = regexp.MustCompile(`\bsk-(?:proj-|ant-|live-|test-|svcacct-)?[A-Za-z0-9_-]{8,}`)
	reRedactGitHubClassic   = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{16,}`)
	reRedactGitHubFine      = regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)
	reRedactSlack           = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)
	reRedactAWSKey          = regexp.MustCompile(`\b(?:AKIA|ASIA|AIDA|AROA)[0-9A-Z]{16}\b`)
	reRedactGoogleKey       = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}`)
	reRedactOtherProvider   = regexp.MustCompile(`\b(?:glpat-[A-Za-z0-9_-]{16,}|npm_[A-Za-z0-9]{20,}|pypi-[A-Za-z0-9_-]{20,}|hf_[A-Za-z0-9]{20,})`)
	reRedactJWT             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)

	// Standalone Authorization / Bearer / Basic tokens without header prefix.
	reRedactAuthScheme = regexp.MustCompile(`(?i)\b(Bearer|Basic)([ \t]+)([A-Za-z0-9._~+/=-]{8,})`)

	// Credentials embedded in URLs: scheme://user:password@host (single-line and wrapped).
	reRedactURLCreds        = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15}://)([^/\s:@"'<>]+):([^/\s@"'<>]+)@`)
	reRedactURLCredsWrapped = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15}://[^/\s:@"'<>]+:)([^/\s@"'<>]+)(\r?\n[ \t│┃|║┆┇┊┋▏▎▍▌]*)([^/\s@"'<>]*@)`)

	// Sensitive query parameters inside URLs.
	reRedactURLQuerySecret = regexp.MustCompile(`(?i)([?&][A-Za-z0-9_.-]*(?:token|secret|password|passwd|pwd|api[_-]?key|apikey|auth|credential|private[_-]?key|sig|signature)[A-Za-z0-9_.-]*=)([^&#\s"'<>]+)`)

	// Optional ANSI SGR/CSI escape sequences for width calculations.
	reANSIStrip = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// sensitiveKeySubstrings matches key names that hold credentials regardless of
// surrounding prefix/suffix or casing (e.g. FOO_TOKEN, db_password, X-API-Key).
var sensitiveKeySubstrings = []string{
	"token",
	"secret",
	"password",
	"passwd",
	"pwd",
	"api_key",
	"api-key",
	"apikey",
	"auth",
	"credential",
	"private_key",
	"private-key",
	"passphrase",
	"access_key",
	"access-key",
	"cookie",
}

// refusalRedactor applies secret redaction using a per-record random salt so
// identical secrets within the same refusal record map to the same placeholder
// ("[REDACTED:<hex>]") while distinct secrets map to distinct placeholders.
// This preserves mismatch behavior when replaying exported fixtures without
// allowing cross-record correlation.
type refusalRedactor struct {
	salt [16]byte
}

func newRefusalRedactor() *refusalRedactor {
	var r refusalRedactor
	if _, err := rand.Read(r.salt[:]); err != nil {
		binary.LittleEndian.PutUint64(r.salt[:8], uint64(time.Now().UnixNano()))
	}
	return &r
}

func isRedactedPlaceholder(s string) bool {
	if s == redactedToken || s == redactedPrivateKey {
		return true
	}
	if !strings.HasPrefix(s, redactedPrefix) || !strings.HasSuffix(s, "]") {
		return false
	}
	hexPart := s[len(redactedPrefix) : len(s)-1]
	if len(hexPart) < 4 || len(hexPart) > 16 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func trimTrailingRedactedPlaceholder(s string) (string, bool) {
	if strings.HasSuffix(s, redactedToken) {
		return s[:len(s)-len(redactedToken)], true
	}
	if !strings.HasSuffix(s, "]") {
		return "", false
	}
	idx := strings.LastIndex(s, redactedPrefix)
	if idx < 0 {
		return "", false
	}
	if isRedactedPlaceholder(s[idx:]) {
		return s[:idx], true
	}
	return "", false
}

// matchWrappedRedactedAt reports whether s[pos:] begins with a redacted
// placeholder (including one soft-wrapped across lines with an optional box
// border prefix on continuation lines), returning the byte offset just after
// the closing ']'.
func matchWrappedRedactedAt(s string, pos int) (int, bool) {
	if pos < 0 || pos >= len(s) || s[pos] != '[' {
		return 0, false
	}
	var buf strings.Builder
	p := pos
	n := len(s)
	for p < n && buf.Len() < 32 {
		c := s[p]
		if c == '\r' || c == '\n' {
			if c == '\r' && p+1 < n && s[p+1] == '\n' {
				p += 2
			} else {
				p++
			}
			lineEnd := p
			for lineEnd < n && s[lineEnd] != '\n' && s[lineEnd] != '\r' {
				lineEnd++
			}
			_, rest := stripLeadingGutter(s[p:lineEnd])
			p = lineEnd - len(rest)
			continue
		}
		buf.WriteByte(c)
		p++
		if c == ']' {
			if isRedactedPlaceholder(buf.String()) {
				return p, true
			}
			return 0, false
		}
	}
	return 0, false
}

func (r *refusalRedactor) placeholder(raw string) string {
	if isRedactedPlaceholder(raw) {
		return raw
	}
	h := sha256.New()
	h.Write(r.salt[:])
	h.Write([]byte{0})
	h.Write([]byte(raw))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return fmt.Sprintf("[REDACTED:%x]", sum[:4])
}

func isSensitiveKeyName(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	for _, sub := range sensitiveKeySubstrings {
		if strings.Contains(k, sub) {
			return true
		}
	}
	return false
}

// redactRefusalText masks common credentials, API keys, private key blocks,
// Authorization headers, Corral launch tokens, URL passwords, and sensitive
// key-value assignments before refusal diagnostics are persisted or exported.
func redactRefusalText(s string) string {
	return newRefusalRedactor().redactTextWithCols(s, 0)
}

// redactRefusalTextWithCols first rejoins terminal soft-wrapped lines using
// cols (when cols > 0) so credentials split across lines are redacted whole and
// re-wrapped cleanly, then runs multi-line redaction (including headless PEM
// private key bodies and continuation-line fragments that could not be rejoined).
func redactRefusalTextWithCols(s string, cols int) string {
	return newRefusalRedactor().redactTextWithCols(s, cols)
}

func (r *refusalRedactor) redactText(s string) string {
	return r.redactTextWithCols(s, 0)
}

func (r *refusalRedactor) redactTextWithCols(s string, cols int) string {
	if s == "" {
		return ""
	}
	if cols > 0 && strings.Contains(s, "\n") {
		s = r.redactSoftWrappedLines(s, cols)
	}
	s = r.redactCore(s)
	if strings.Contains(s, "\n") {
		s = r.redactContinuationFragments(s)
	}
	return s
}

func replaceSubmatchGroup(re *regexp.Regexp, s string, group int, fn func(s string, start, end int) string) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var out strings.Builder
	last := 0
	changed := false
	for _, m := range matches {
		gStart, gEnd := m[2*group], m[2*group+1]
		if gStart < 0 || gEnd < 0 {
			continue
		}
		val := s[gStart:gEnd]
		rep := fn(s, gStart, gEnd)
		if rep == val {
			continue
		}
		out.WriteString(s[last:gStart])
		out.WriteString(rep)
		last = gEnd
		changed = true
	}
	if !changed {
		return s
	}
	out.WriteString(s[last:])
	return out.String()
}

func (r *refusalRedactor) redactPermLaunchTokens(s string) string {
	if s == "" {
		return s
	}
	if strings.Contains(s, "-launch") {
		s = replaceSubmatchGroup(launchFlagTokenRE, s, 2, func(full string, start, end int) string {
			val := full[start:end]
			if val == "…" {
				return val
			}
			if _, ok := matchWrappedRedactedAt(full, start); ok {
				return val
			}
			return r.placeholder(val)
		})
	}
	if strings.Contains(s, "launch_token") || strings.Contains(s, "launchToken") {
		s = replaceSubmatchGroup(launchJSONTokenRE, s, 2, func(full string, start, end int) string {
			val := full[start:end]
			if val == "" || val == "…" {
				return val
			}
			if _, ok := matchWrappedRedactedAt(full, start); ok {
				return val
			}
			return r.placeholder(val)
		})
	}
	return s
}

func (r *refusalRedactor) redactURLCredsWrapped(s string) string {
	matches := reRedactURLCredsWrapped.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var out strings.Builder
	last := 0
	changed := false
	for _, m := range matches {
		g1 := s[m[2]:m[3]]
		pw1 := s[m[4]:m[5]]
		g3 := s[m[6]:m[7]]
		pw2WithAt := s[m[8]:m[9]]
		pw2 := strings.TrimSuffix(pw2WithAt, "@")
		fullPw := pw1 + pw2
		if isRedactedPlaceholder(fullPw) {
			continue
		}
		out.WriteString(s[last:m[0]])
		out.WriteString(g1)
		out.WriteString(r.placeholder(fullPw))
		out.WriteString(g3)
		out.WriteByte('@')
		last = m[1]
		changed = true
	}
	if !changed {
		return s
	}
	out.WriteString(s[last:])
	return out.String()
}

func (r *refusalRedactor) redactCore(s string) string {
	if s == "" {
		return ""
	}
	s = r.redactPermLaunchTokens(s)
	if strings.Contains(s, "PRIVATE KEY-----") {
		s = reRedactPEMFull.ReplaceAllString(s, redactedPrivateKey)
		s = reRedactPEMOpen.ReplaceAllString(s, redactedPrivateKey)
	}
	if strings.Contains(s, "\n") {
		s = redactHeadlessPEMBody(s)
	}
	s = replaceSubmatchGroup(reRedactURLCreds, s, 3, func(full string, start, end int) string {
		val := full[start:end]
		if _, ok := matchWrappedRedactedAt(full, start); ok {
			return val
		}
		return r.placeholder(val)
	})
	if strings.Contains(s, "\n") {
		s = r.redactURLCredsWrapped(s)
	}
	s = replaceSubmatchGroup(reRedactURLQuerySecret, s, 2, func(full string, start, end int) string {
		val := full[start:end]
		if _, ok := matchWrappedRedactedAt(full, start); ok {
			return val
		}
		return r.placeholder(val)
	})
	s = r.redactSensitiveAssignments(s)
	s = replaceSubmatchGroup(reRedactAuthScheme, s, 3, func(full string, start, end int) string {
		val := full[start:end]
		if _, ok := matchWrappedRedactedAt(full, start); ok {
			return val
		}
		return r.placeholder(val)
	})
	s = reRedactOpenAIAnthropic.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactGitHubClassic.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactGitHubFine.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactSlack.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactAWSKey.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactGoogleKey.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactOtherProvider.ReplaceAllStringFunc(s, r.placeholder)
	s = reRedactJWT.ReplaceAllStringFunc(s, r.placeholder)
	return s
}

// isBoxRuleLine reports whether a screen line consists only of whitespace and
// box-drawing / horizontal divider characters (which fill terminal cols but
// never wrap text onto the following line).
func isBoxRuleLine(line string) bool {
	trimmed := strings.TrimSpace(reANSIStrip.ReplaceAllString(line, ""))
	if trimmed == "" {
		return true
	}
	for _, r := range trimmed {
		switch {
		case r >= 0x2500 && r <= 0x257F: // Unicode box drawing
		case r == '-' || r == '=' || r == '_' || r == ' ':
		default:
			return false
		}
	}
	return true
}

func isBoxBorderRune(r rune) bool {
	switch r {
	case '│', '┃', '|', '║', '┆', '┇', '┊', '┋', '▏', '▎', '▍', '▌':
		return true
	default:
		return false
	}
}

func skipANSI(s string, pos int) int {
	for pos+1 < len(s) && s[pos] == '\x1b' && s[pos+1] == '[' {
		p := pos + 2
		for p < len(s) && ((s[p] >= '0' && s[p] <= '?') || (s[p] >= ' ' && s[p] <= '/')) {
			p++
		}
		if p < len(s) && s[p] >= '@' && s[p] <= '~' {
			pos = p + 1
			continue
		}
		break
	}
	return pos
}

// splitBoxGutter parses optional leading whitespace/ANSI + a box border rune
// (│, ┃, |, ║, dashed/block card gutters, or └/╰ when allowCorner is true) +
// optional ANSI + spaces after the border.
func splitBoxGutter(line string, allowCorner bool) (hasBorder bool, afterBorder int, spacesAfter int) {
	p := skipANSI(line, 0)
	for p < len(line) && (line[p] == ' ' || line[p] == '\t') {
		p++
	}
	p = skipANSI(line, p)
	if p >= len(line) {
		return false, 0, 0
	}
	r, size := utf8.DecodeRuneInString(line[p:])
	if !isBoxBorderRune(r) && !(allowCorner && (r == '└' || r == '╰')) {
		return false, 0, 0
	}
	p = skipANSI(line, p+size)
	afterBorder = p
	for p < len(line) && (line[p] == ' ' || line[p] == '\t') {
		p++
		spacesAfter++
	}
	return true, afterBorder, spacesAfter
}

func stripBoxGutterSpaces(line string, allowCorner bool, maxSpaces int) (prefix, rest string, hasBorder bool) {
	ok, afterBorder, spacesAfter := splitBoxGutter(line, allowCorner)
	if !ok {
		return "", line, false
	}
	take := min(spacesAfter, maxSpaces)
	cut := afterBorder + take
	return line[:cut], line[cut:], true
}

func stripTrailingBoxBorder(s string) string {
	t := strings.TrimRight(s, " \t")
	if t == "" {
		return t
	}
	r, size := utf8.DecodeLastRuneInString(t)
	if isBoxBorderRune(r) {
		return strings.TrimRight(t[:len(t)-size], " \t")
	}
	return t
}

// stripTrailingBoxBorderSingleSpace strips a trailing box border rune and at
// most one immediately preceding space (leaving any earlier padding spaces
// intact so short padded lines do not glue adjacent tokens together).
func stripTrailingBoxBorderSingleSpace(s string) string {
	end := len(s)
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	if end == 0 {
		return s
	}
	r, size := utf8.DecodeLastRuneInString(s[:end])
	if !isBoxBorderRune(r) {
		return s
	}
	cut := end - size
	if cut > 0 && s[cut-1] == ' ' {
		cut--
	}
	return s[:cut]
}

func firstVisibleRuneWidth(line string) int {
	clean := reANSIStrip.ReplaceAllString(line, "")
	for _, r := range clean {
		if w := convo.RuneDisplayWidth(r); w > 0 {
			return w
		}
	}
	return 1
}

// splitLineAtCols splits s into lines of at most cols display columns.
func splitLineAtCols(s string, cols int) []string {
	return splitLineAtColsWithPrefix(s, cols, "")
}

// splitLineAtColsWithPrefix splits s into lines of at most cols display
// columns, prepending contPrefix to wrapped continuation lines when it fits.
func splitLineAtColsWithPrefix(s string, cols int, contPrefix string) []string {
	if cols <= 0 || s == "" {
		return []string{s}
	}
	prefixW := 0
	if contPrefix != "" {
		prefixW = convo.StringDisplayWidth(reANSIStrip.ReplaceAllString(contPrefix, ""))
		if prefixW <= 0 || prefixW >= cols {
			contPrefix = ""
			prefixW = 0
		}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	for _, r := range s {
		rw := convo.RuneDisplayWidth(r)
		if curW > 0 && curW+rw > cols {
			out = append(out, cur.String())
			cur.Reset()
			curW = 0
			if contPrefix != "" {
				cur.WriteString(contPrefix)
				curW = prefixW
			}
		}
		cur.WriteRune(r)
		curW += rw
	}
	if cur.Len() > 0 || len(out) == 0 {
		out = append(out, cur.String())
	}
	return out
}

// redactSoftWrappedLines joins consecutive terminal lines that reached cols
// (stripping leading box-border gutters on continuation lines), redacts the
// logical line, and splits it back to cols ONLY when redaction changed the
// logical line (leaving non-secret screen geometry untouched).
func (r *refusalRedactor) redactSoftWrappedLines(s string, cols int) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	out := make([]string, 0, len(lines))
	i := 0
	for i < len(lines) {
		j := i
		for j+1 < len(lines) {
			curLine := strings.TrimSuffix(lines[j], "\r")
			nextLine := strings.TrimSuffix(lines[j+1], "\r")
			if nextLine == "" || isBoxRuleLine(curLine) || isBoxRuleLine(nextLine) {
				break
			}
			w := convo.StringDisplayWidth(reANSIStrip.ReplaceAllString(curLine, ""))
			nextForWidth := nextLine
			if _, rest, ok := stripBoxGutterSpaces(nextLine, true, 1); ok && rest != "" {
				nextForWidth = rest
			}
			if w >= cols || (w == cols-1 && firstVisibleRuneWidth(nextForWidth) == 2) {
				j++
				continue
			}
			break
		}
		if j == i {
			out = append(out, lines[i])
			i++
			continue
		}
		group := lines[i : j+1]
		line0 := strings.TrimSuffix(group[0], "\r")
		hasBorder0, _, spaces0 := splitBoxGutter(line0, false)
		contWrapPrefix := ""

		var joinedBuf strings.Builder
		if hasBorder0 {
			joinedBuf.WriteString(stripTrailingBoxBorderSingleSpace(line0))
		} else {
			joinedBuf.WriteString(line0)
		}
		for k := 1; k < len(group); k++ {
			lk := strings.TrimSuffix(group[k], "\r")
			hasBorderK, _, spacesK := splitBoxGutter(lk, hasBorder0)
			piece := lk
			if hasBorderK {
				stripSpaces := min(spacesK, 1)
				if hasBorder0 && spaces0 > 1 && spacesK > 1 {
					stripSpaces = min(spaces0, spacesK)
				}
				strippedPrefix, rest, _ := stripBoxGutterSpaces(lk, hasBorder0, stripSpaces)
				if contWrapPrefix == "" {
					contWrapPrefix = strippedPrefix
				}
				piece = rest
			}
			if k < len(group)-1 && (hasBorder0 || hasBorderK) {
				piece = stripTrailingBoxBorderSingleSpace(piece)
			}
			joinedBuf.WriteString(piece)
		}
		joined := joinedBuf.String()
		redacted := r.redactCore(joined)
		if redacted == joined {
			out = append(out, group...)
		} else {
			out = append(out, splitLineAtColsWithPrefix(redacted, cols, contWrapPrefix)...)
		}
		i = j + 1
	}
	return strings.Join(out, "\n")
}

// stripLeadingGutter splits optional leading whitespace and a single box-border
// gutter (e.g. "│ ", "┃ ", "| ") from a screen line, returning (prefix, body).
func stripLeadingGutter(line string) (string, string) {
	if hasBorder, afterBorder, spacesAfter := splitBoxGutter(line, false); hasBorder {
		cut := afterBorder + spacesAfter
		return line[:cut], line[cut:]
	}
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i], line[i:]
}

func isBase64Body(s string, minLen int) bool {
	return isBase64BodyMode(s, minLen, false)
}

func isBase64BodyMode(s string, minLen int, allowUniform bool) bool {
	if len(s) < minLen {
		return false
	}
	eqCount := 0
	hasLetter := false
	hasAlnum := false
	first := s[0]
	allSame := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != first {
			allSame = false
		}
		if eqCount > 0 {
			if c != '=' {
				return false
			}
			eqCount++
			if eqCount > 2 {
				return false
			}
			continue
		}
		switch {
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
			hasLetter = true
			hasAlnum = true
		case c >= '0' && c <= '9':
			hasAlnum = true
		case c == '+' || c == '/':
		case c == '=':
			eqCount = 1
		default:
			return false
		}
	}
	if allowUniform {
		return hasAlnum
	}
	return hasLetter && !allSame
}

func isPEMEndLine(s string) bool {
	return strings.HasPrefix(s, "-----END ") && strings.HasSuffix(s, "PRIVATE KEY-----")
}

// redactHeadlessPEMBody masks PEM private keys whose BEGIN header has scrolled
// off screen:
//  1. When an explicit "-----END ... PRIVATE KEY-----" line is visible, all
//     contiguous base64 body lines directly above it are masked regardless of
//     line count (including single-line Ed25519 PKCS#8 keys).
//  2. When neither BEGIN nor END is visible, runs of 3+ consecutive base64
//     lines of >=40 chars each (plus an optional shorter final base64 line) are
//     masked.
func redactHeadlessPEMBody(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	cleanBody := func(line string) (prefix, body string) {
		prefix, rest := stripLeadingGutter(strings.TrimSuffix(line, "\r"))
		body = stripTrailingBoxBorder(strings.TrimSpace(reANSIStrip.ReplaceAllString(rest, "")))
		return prefix, body
	}

	changed := false

	// Pass 1: Anchored on any visible "-----END ... PRIVATE KEY-----" line.
	type pemSpan struct {
		start, end int
		prefix     string
	}
	var endSpans []pemSpan
	for k := 0; k < len(lines); k++ {
		prefixK, bodyK := cleanBody(lines[k])
		if !isPEMEndLine(bodyK) {
			continue
		}
		start := k
		firstPrefix := prefixK
		for p := k - 1; p >= 0; p-- {
			if len(endSpans) > 0 && p <= endSpans[len(endSpans)-1].end {
				break
			}
			prefixP, bodyP := cleanBody(lines[p])
			if !isBase64BodyMode(bodyP, 4, true) {
				break
			}
			start = p
			firstPrefix = prefixP
		}
		if start < k {
			endSpans = append(endSpans, pemSpan{start: start, end: k, prefix: firstPrefix})
		}
	}
	if len(endSpans) > 0 {
		out := make([]string, 0, len(lines))
		pos := 0
		for _, sp := range endSpans {
			out = append(out, lines[pos:sp.start]...)
			out = append(out, sp.prefix+redactedPrivateKey)
			pos = sp.end + 1
		}
		out = append(out, lines[pos:]...)
		lines = out
		changed = true
	}

	// Pass 2: Unanchored headless PEM body (neither BEGIN nor END on screen).
	if len(lines) >= 3 {
		out := make([]string, 0, len(lines))
		pass2Changed := false
		i := 0
		for i < len(lines) {
			prefix, body := cleanBody(lines[i])
			if !isBase64Body(body, 40) {
				out = append(out, lines[i])
				i++
				continue
			}
			j := i + 1
			for j < len(lines) {
				_, nb := cleanBody(lines[j])
				if !isBase64Body(nb, 40) {
					break
				}
				j++
			}
			if j-i < 3 {
				out = append(out, lines[i:j]...)
				i = j
				continue
			}
			// Consume optional shorter final base64 line of the PEM body (e.g. padded tail).
			if j < len(lines) {
				_, nb := cleanBody(lines[j])
				if isBase64Body(nb, 4) {
					j++
				}
			}
			out = append(out, prefix+redactedPrivateKey)
			pass2Changed = true
			i = j
		}
		if pass2Changed {
			lines = out
			changed = true
		}
	}

	if !changed {
		return s
	}
	return strings.Join(lines, "\n")
}

func isIdentKeyChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func isQuotedKeyChar(c byte) bool {
	return isIdentKeyChar(c) || c == '.' || c == '/'
}

// redactSensitiveAssignments scans s for sensitive key-value assignments
// (unquoted or quoted keys containing TOKEN/SECRET/PASSWORD/PASSWD/PWD/API_KEY/
// APIKEY/AUTH/CREDENTIAL/PRIVATE_KEY etc., assigned with '=' or ':') and masks
// their values whether scalar, quoted string, number, JSON array/object, or
// Authorization header with any authentication scheme.
func (r *refusalRedactor) redactSensitiveAssignments(s string) string {
	n := len(s)
	var out strings.Builder
	i := 0
	lastCopy := 0

	for i < n {
		c := s[i]
		var keyStart, keyEnd, afterKey int
		var keyQuote byte
		var key string

		if c == '"' || c == '\'' {
			// Potential quoted key: "password": ..., 'api_key': ...
			q := c
			j := i + 1
			for j < n && isQuotedKeyChar(s[j]) {
				j++
			}
			if j > i+1 && j < n && s[j] == q {
				cand := s[i+1 : j]
				if isSensitiveKeyName(cand) {
					keyStart = i
					keyEnd = j + 1
					afterKey = j + 1
					keyQuote = q
					key = cand
				}
			}
		} else if isIdentKeyChar(c) && (i == 0 || !isIdentKeyChar(s[i-1])) {
			// Avoid matching URL hostnames right after "://".
			if i >= 3 && s[i-3:i] == "://" {
				i++
				continue
			}
			j := i
			for j < n && isIdentKeyChar(s[j]) {
				j++
			}
			cand := s[i:j]
			if isSensitiveKeyName(cand) {
				keyStart = i
				keyEnd = j
				afterKey = j
				key = cand
			}
		}

		if key == "" {
			i++
			continue
		}

		// Parse separator: optional spaces/tabs, then '=' or ':', then optional spaces/tabs.
		p := afterKey
		for p < n && (s[p] == ' ' || s[p] == '\t') {
			p++
		}
		if p >= n || (s[p] != '=' && s[p] != ':') {
			i = afterKey
			continue
		}
		sepChar := s[p]
		// Skip URL schemes like "auth://..."
		if sepChar == ':' && p+2 < n && s[p+1] == '/' && s[p+2] == '/' {
			i = afterKey
			continue
		}
		p++
		// Allow "==" comparison without losing the second '='.
		if sepChar == '=' && p < n && s[p] == '=' {
			p++
		}
		for p < n && (s[p] == ' ' || s[p] == '\t') {
			p++
		}
		if p >= n || s[p] == '\n' || s[p] == '\r' {
			i = p
			continue
		}

		valStart := p
		isAuthHeader := strings.EqualFold(key, "authorization") || strings.EqualFold(key, "proxy-authorization")
		var valEnd int
		var replacement string

		switch {
		case s[valStart] == '"' || s[valStart] == '\'':
			// Quoted string value.
			vq := s[valStart]
			qEnd, closed := scanQuotedValue(s, valStart, vq)
			valEnd = qEnd
			inner := ""
			if closed {
				inner = s[valStart+1 : qEnd-1]
			} else {
				inner = s[valStart+1 : qEnd]
			}
			if inner == "" || isRedactedPlaceholder(inner) || inner == "…" {
				i = valEnd
				continue
			}
			ph := r.placeholder(inner)
			if closed {
				replacement = string(vq) + ph + string(vq)
			} else {
				// Leave quote unclosed so continuation pass redacts wrapped lines.
				replacement = string(vq) + ph
			}

		case s[valStart] == '[' || s[valStart] == '{':
			// Preserve already-redacted placeholders (including soft-wrapped ones).
			if end, ok := matchWrappedRedactedAt(s, valStart); ok {
				i = end
				continue
			}
			// JSON array or object value (e.g. {"Authorization":["Token a","Basic b"]}).
			end := scanBalancedComposite(s, valStart)
			valEnd = end
			replacement = `"` + r.placeholder(s[valStart:valEnd]) + `"`

		case isAuthHeader && keyQuote == 0:
			// Unquoted Authorization / Proxy-Authorization header: redact the
			// entire value to end of line (or enclosing quote / JSON string end),
			// including quoted comma-separated schemes such as Digest.
			outerQuote := findEnclosingQuoteOnLine(s, keyStart)
			valEnd = scanAuthHeaderValue(s, valStart, outerQuote)
			rawVal := strings.TrimSpace(s[valStart:valEnd])
			if rawVal == "" || isRedactedPlaceholder(rawVal) {
				i = valEnd
				continue
			}
			replacement = r.placeholder(rawVal)

		default:
			// Unquoted scalar value (env var, YAML, JSON number, scheme+token).
			valEnd = scanScalarValue(s, valStart, keyStart)
			rawVal := s[valStart:valEnd]
			if rawVal == "" || isRedactedPlaceholder(rawVal) || rawVal == "…" ||
				strings.EqualFold(rawVal, "null") || strings.EqualFold(rawVal, "true") || strings.EqualFold(rawVal, "false") {
				i = valEnd
				continue
			}
			replacement = r.placeholder(rawVal)
		}

		_ = keyEnd
		out.WriteString(s[lastCopy:valStart])
		out.WriteString(replacement)
		lastCopy = valEnd
		i = valEnd
	}

	if lastCopy == 0 {
		return s
	}
	out.WriteString(s[lastCopy:])
	return out.String()
}

func scanQuotedValue(s string, start int, quote byte) (end int, closed bool) {
	n := len(s)
	p := start + 1
	for p < n {
		c := s[p]
		if c == '\n' || c == '\r' {
			return p, false
		}
		if c == '\\' && p+1 < n && s[p+1] != '\n' && s[p+1] != '\r' {
			p += 2
			continue
		}
		if c == quote {
			return p + 1, true
		}
		p++
	}
	return n, false
}

// scanBalancedComposite scans a JSON-like [...] or {...} value starting at start.
func scanBalancedComposite(s string, start int) int {
	n := len(s)
	depth := 0
	inStr := byte(0)
	p := start
	for p < n {
		c := s[p]
		if inStr != 0 {
			if c == '\\' && p+1 < n {
				p += 2
				continue
			}
			if c == inStr {
				inStr = 0
			}
			p++
			continue
		}
		switch c {
		case '"', '\'':
			inStr = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth <= 0 {
				return p + 1
			}
		}
		p++
	}
	return n
}

// findEnclosingQuoteOnLine reports the active enclosing single or double quote
// on the current line at keyStart (e.g. -H 'Authorization: ...' or a JSON
// string containing "Authorization: ..."), or 0 when unquoted.
func findEnclosingQuoteOnLine(s string, keyStart int) byte {
	lineStart := keyStart
	for lineStart > 0 && s[lineStart-1] != '\n' && s[lineStart-1] != '\r' {
		lineStart--
	}
	var openQuote byte
	for p := lineStart; p < keyStart; p++ {
		c := s[p]
		if openQuote != 0 {
			if c == '\\' && p+1 < keyStart {
				p++
				continue
			}
			if c == openQuote {
				openQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			// Ignore apostrophes or stray closing quotes immediately after word chars.
			if p == lineStart || !isIdentKeyChar(s[p-1]) {
				openQuote = c
			}
		}
	}
	return openQuote
}

// scanAuthHeaderValue scans an Authorization header value to end of line, or
// to the matching unescaped enclosing quote (such as the end of a curl -H
// argument or a JSON string literal) when outerQuote != 0.
func scanAuthHeaderValue(s string, start int, outerQuote byte) int {
	n := len(s)
	p := start
	for p < n {
		c := s[p]
		if c == '\n' || c == '\r' {
			return p
		}
		if outerQuote != 0 {
			if c == '\\' && p+1 < n && s[p+1] != '\n' && s[p+1] != '\r' {
				p += 2
				continue
			}
			if c == outerQuote {
				return p
			}
		}
		p++
	}
	return n
}

func isScalarStop(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '"', '\'', '`', ',', ';', ')', '}', ']':
		return true
	default:
		return false
	}
}

func scanUnquotedWord(s string, start int) int {
	n := len(s)
	p := start
	for p < n {
		if s[p] == '\\' && p+1 < n && s[p+1] != '\n' && s[p+1] != '\r' {
			p += 2
			continue
		}
		if isScalarStop(s[p]) {
			break
		}
		p++
	}
	return p
}

func scanScalarValue(s string, start, keyStart int) int {
	n := len(s)
	p := scanUnquotedWord(s, start)
	// If the first word is an auth scheme (Bearer, Token, Basic, ApiKey, Digest),
	// also consume the following credential token (or the full parameter list
	// for multi-parameter schemes like Digest/OAuth).
	word := s[start:p]
	if strings.EqualFold(word, "digest") || strings.EqualFold(word, "oauth") {
		q := p
		for q < n && (s[q] == ' ' || s[q] == '\t') {
			q++
		}
		if q > p && q < n && s[q] != '\n' && s[q] != '\r' {
			return scanAuthHeaderValue(s, start, findEnclosingQuoteOnLine(s, keyStart))
		}
	}
	if isAuthSchemeWord(word) {
		q := p
		for q < n && (s[q] == ' ' || s[q] == '\t') {
			q++
		}
		if q > p && q < n && !isScalarStop(s[q]) {
			return scanUnquotedWord(s, q)
		}
	}
	return p
}

func isAuthSchemeWord(w string) bool {
	switch strings.ToLower(w) {
	case "bearer", "basic", "token", "apikey", "api-key", "digest", "oauth", "bot", "mac", "ssws":
		return true
	default:
		return false
	}
}

// lineEndsWithUnclosedRedactedQuote checks whether line ends with an unclosed
// quoted placeholder (e.g. KEY="[REDACTED:xxxx] or -H 'Authorization: [REDACTED:xxxx]).
func lineEndsWithUnclosedRedactedQuote(line string) byte {
	trimmed := strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t")
	before, ok := trimTrailingRedactedPlaceholder(trimmed)
	if !ok {
		return 0
	}
	// Direct quote immediately before placeholder: KEY="[REDACTED:xxxx]
	if len(before) > 0 && (before[len(before)-1] == '"' || before[len(before)-1] == '\'') {
		return before[len(before)-1]
	}
	// Header enclosed in quote: -H 'Authorization: [REDACTED:xxxx]
	if idx := strings.LastIndexAny(before, `"'`); idx >= 0 {
		q := before[idx]
		// Count unescaped occurrences of q in before: odd means unclosed.
		count := 0
		for i := 0; i < len(before); i++ {
			if before[i] == '\\' && i+1 < len(before) {
				i++
				continue
			}
			if before[i] == q {
				count++
			}
		}
		if count%2 == 1 {
			return q
		}
	}
	return 0
}

var nonContinuationWords = map[string]bool{
	"done": true, "exit": true, "ok": true, "yes": true, "no": true,
	"true": true, "false": true, "null": true, "esc": true, "cancel": true,
	"allow": true, "deny": true, "submit": true, "back": true, "next": true,
}

func isTokenContinuationSingle(core string) bool {
	if core == "" || isRedactedPlaceholder(core) || isBoxRuleLine(core) {
		return false
	}
	low := strings.ToLower(core)
	if nonContinuationWords[low] || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return false
	}
	for i := 0; i < len(core); i++ {
		c := core[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		case c == '.' || c == '_' || c == '~' || c == '+' || c == '/' || c == '=' || c == '-':
		default:
			return false
		}
	}
	return true
}

func looksLikeHighEntropyFragment(core string) bool {
	if len(core) < 6 || isRedactedPlaceholder(core) {
		return false
	}
	low := strings.ToLower(core)
	if strings.HasPrefix(core, "--") || strings.HasPrefix(core, "/") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return false
	}
	hasUpper, hasLower, hasDigit, hasTokSym := false, false, false, false
	for i := 0; i < len(core); i++ {
		c := core[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '_' || c == '+' || c == '/' || c == '=':
			hasTokSym = true
		case c == '-' || c == '.' || c == '~':
		default:
			return false
		}
	}
	return hasDigit || hasTokSym || (hasUpper && hasLower)
}

func trimClosingDelims(tok string) (core, closers string) {
	end := len(tok)
	for end > 0 {
		switch tok[end-1] {
		case '"', '\'', ',', ';', ')', '}', ']':
			end--
		default:
			return tok[:end], tok[end:]
		}
	}
	return "", tok
}

// redactContinuationFragments masks continuation fragments on lines immediately
// following a line that ended with a redacted placeholder, for wrapped secrets
// when column width is unavailable or wrapping occurred inside a narrower box.
func (r *refusalRedactor) redactContinuationFragments(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s
	}
	changed := false
	var openQuote byte
	endedRedacted := false

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSuffix(lines[i], "\r")
		if openQuote != 0 {
			prefix, body := stripLeadingGutter(line)
			if body == "" || isBoxRuleLine(body) {
				openQuote = 0
				endedRedacted = false
				continue
			}
			// Find closing quote on this continuation line.
			closeIdx := -1
			for p := 0; p < len(body); p++ {
				if body[p] == '\\' && p+1 < len(body) {
					p++
					continue
				}
				if body[p] == openQuote {
					closeIdx = p
					break
				}
			}
			if closeIdx >= 0 {
				lines[i] = prefix + r.placeholder(body[:closeIdx]) + body[closeIdx:]
				openQuote = 0
				endedRedacted = false
			} else {
				lines[i] = prefix + r.placeholder(body)
			}
			changed = true
			continue
		}

		if endedRedacted {
			prefix, body := stripLeadingGutter(line)
			trimmed := strings.TrimSpace(body)
			if trimmed != "" && !isBoxRuleLine(trimmed) && !strings.HasPrefix(trimmed, "❯") && !unicode.IsSpace(rune(trimmed[0])) {
				spIdx := strings.IndexAny(body, " \t")
				var firstTok, tail string
				if spIdx < 0 {
					firstTok = body
				} else {
					firstTok = body[:spIdx]
					tail = body[spIdx:]
				}
				core, closers := trimClosingDelims(firstTok)
				if (tail == "" && isTokenContinuationSingle(core)) || (tail != "" && looksLikeHighEntropyFragment(core)) {
					lines[i] = prefix + r.placeholder(core) + closers + tail
					changed = true
					endedRedacted = (tail == "" && closers == "")
					continue
				}
			}
		}

		// Update state from current line for the next line.
		openQuote = lineEndsWithUnclosedRedactedQuote(line)
		if openQuote != 0 {
			endedRedacted = false
			continue
		}
		trimmedRight := strings.TrimRight(line, " \t")
		_, endedRedacted = trimTrailingRedactedPlaceholder(trimmedRight)
	}

	if !changed {
		return s
	}
	return strings.Join(lines, "\n")
}

func isSensitiveJSONKey(key string) bool {
	return isSensitiveKeyName(key)
}

func (r *refusalRedactor) redactJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		return r.redactText(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = r.redactJSONValue(elem)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveJSONKey(k) {
				switch tv := val.(type) {
				case nil:
					out[k] = nil
				case bool:
					out[k] = tv
				case string:
					if tv == "" || isRedactedPlaceholder(tv) {
						out[k] = tv
					} else {
						out[k] = r.placeholder(tv)
					}
				default:
					// Redact numbers, arrays, objects, and any other non-empty value.
					raw, err := json.Marshal(val)
					if err != nil {
						out[k] = r.placeholder(fmt.Sprint(val))
					} else {
						out[k] = r.placeholder(string(raw))
					}
				}
				continue
			}
			out[k] = r.redactJSONValue(val)
		}
		return out
	default:
		return v
	}
}

// redactRefusalJSON redacts secrets inside a JSON payload while preserving valid
// JSON structure. Non-JSON payloads fall back to string redaction wrapped as a
// JSON string.
func redactRefusalJSON(raw json.RawMessage) json.RawMessage {
	return newRefusalRedactor().redactJSON(raw)
}

func (r *refusalRedactor) redactJSON(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		redacted := r.redactText(trimmed)
		b, _ := json.Marshal(redacted)
		return b
	}
	redacted := r.redactJSONValue(parsed)
	b, err := json.Marshal(redacted)
	if err != nil {
		return nil
	}
	return b
}

// truncateUTF8Bytes cuts s to at most maxBytes bytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
