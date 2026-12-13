package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
)

const (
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
	reRedactURLCredsWrapped = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15}://[^/\s:@"'<>]+:)([^/\s@"'<>]+)(\r?\n[ \t│]*)([^/\s@"'<>]*@)`)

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
	return redactRefusalTextWithCols(s, 0)
}

// redactRefusalTextWithCols first rejoins terminal soft-wrapped lines using
// cols (when cols > 0) so credentials split across lines are redacted whole and
// re-wrapped cleanly, then runs multi-line redaction (including headless PEM
// private key bodies and continuation-line fragments that could not be rejoined).
func redactRefusalTextWithCols(s string, cols int) string {
	if s == "" {
		return ""
	}
	if cols > 0 && strings.Contains(s, "\n") {
		s = redactSoftWrappedLines(s, cols)
	}
	s = redactRefusalCore(s)
	if strings.Contains(s, "\n") {
		s = redactContinuationFragments(s)
	}
	return s
}

func redactRefusalCore(s string) string {
	if s == "" {
		return ""
	}
	s = redactPermLaunchTokens(s)
	if strings.Contains(s, "PRIVATE KEY-----") {
		s = reRedactPEMFull.ReplaceAllString(s, redactedPrivateKey)
		s = reRedactPEMOpen.ReplaceAllString(s, redactedPrivateKey)
	}
	if strings.Contains(s, "\n") {
		s = redactHeadlessPEMBody(s)
	}
	s = reRedactURLCreds.ReplaceAllString(s, "${1}${2}:"+redactedToken+"@")
	if strings.Contains(s, "\n") {
		s = reRedactURLCredsWrapped.ReplaceAllString(s, "${1}"+redactedToken+"${3}@")
	}
	s = reRedactURLQuerySecret.ReplaceAllString(s, "${1}"+redactedToken)
	s = redactSensitiveAssignments(s)
	s = reRedactAuthScheme.ReplaceAllString(s, "${1}${2}"+redactedToken)
	s = reRedactOpenAIAnthropic.ReplaceAllString(s, redactedToken)
	s = reRedactGitHubClassic.ReplaceAllString(s, redactedToken)
	s = reRedactGitHubFine.ReplaceAllString(s, redactedToken)
	s = reRedactSlack.ReplaceAllString(s, redactedToken)
	s = reRedactAWSKey.ReplaceAllString(s, redactedToken)
	s = reRedactGoogleKey.ReplaceAllString(s, redactedToken)
	s = reRedactOtherProvider.ReplaceAllString(s, redactedToken)
	s = reRedactJWT.ReplaceAllString(s, redactedToken)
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
	if cols <= 0 || s == "" {
		return []string{s}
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
		}
		cur.WriteRune(r)
		curW += rw
	}
	if cur.Len() > 0 || len(out) == 0 {
		out = append(out, cur.String())
	}
	return out
}

// redactSoftWrappedLines joins consecutive terminal lines that reached cols,
// redacts the logical line, and splits it back to cols ONLY when redaction
// changed the logical line (leaving non-secret screen geometry untouched).
func redactSoftWrappedLines(s string, cols int) string {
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
			if w >= cols || (w == cols-1 && firstVisibleRuneWidth(nextLine) == 2) {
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
		var joinedBuf strings.Builder
		for _, g := range group {
			joinedBuf.WriteString(strings.TrimSuffix(g, "\r"))
		}
		joined := joinedBuf.String()
		redacted := redactRefusalCore(joined)
		if redacted == joined {
			out = append(out, group...)
		} else {
			out = append(out, splitLineAtCols(redacted, cols)...)
		}
		i = j + 1
	}
	return strings.Join(out, "\n")
}

// stripLeadingGutter splits optional leading whitespace and a single box-border
// gutter ("│ ") from a screen line, returning (prefix, body).
func stripLeadingGutter(line string) (string, string) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	rest := line[i:]
	if strings.HasPrefix(rest, "│") {
		j := i + len("│")
		for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
			j++
		}
		return line[:j], line[j:]
	}
	return line[:i], rest
}

func isBase64Body(s string, minLen int) bool {
	if len(s) < minLen {
		return false
	}
	eqCount := 0
	hasLetter := false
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
		case (c >= '0' && c <= '9') || c == '+' || c == '/':
		case c == '=':
			eqCount = 1
		default:
			return false
		}
	}
	return hasLetter && !allSame
}

func isPEMEndLine(s string) bool {
	return strings.HasPrefix(s, "-----END ") && strings.HasSuffix(s, "PRIVATE KEY-----")
}

// redactHeadlessPEMBody masks runs of 3+ consecutive base64 lines of >=40 chars
// each (as seen when a PEM private key's BEGIN header has scrolled off screen),
// along with any trailing partial base64 line and END marker.
func redactHeadlessPEMBody(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 3 {
		return s
	}
	out := make([]string, 0, len(lines))
	changed := false
	i := 0
	for i < len(lines) {
		prefix, body := stripLeadingGutter(strings.TrimSuffix(lines[i], "\r"))
		body = strings.TrimSpace(body)
		if !isBase64Body(body, 40) {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i + 1
		for j < len(lines) {
			_, nb := stripLeadingGutter(strings.TrimSuffix(lines[j], "\r"))
			nb = strings.TrimSpace(nb)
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
			_, nb := stripLeadingGutter(strings.TrimSuffix(lines[j], "\r"))
			nb = strings.TrimSpace(nb)
			if isBase64Body(nb, 4) {
				j++
			}
		}
		// Consume optional trailing END PRIVATE KEY line.
		if j < len(lines) {
			_, nb := stripLeadingGutter(strings.TrimSuffix(lines[j], "\r"))
			nb = strings.TrimSpace(nb)
			if isPEMEndLine(nb) {
				j++
			}
		}
		out = append(out, prefix+redactedPrivateKey)
		changed = true
		i = j
	}
	if !changed {
		return s
	}
	return strings.Join(out, "\n")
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
func redactSensitiveAssignments(s string) string {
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
		isAuthHeader := strings.EqualFold(key, "authorization")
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
			if inner == "" || inner == redactedToken || inner == "…" {
				i = valEnd
				continue
			}
			if closed {
				replacement = string(vq) + redactedToken + string(vq)
			} else {
				// Leave quote unclosed so continuation pass redacts wrapped lines.
				replacement = string(vq) + redactedToken
			}

		case s[valStart] == '[' || s[valStart] == '{':
			// JSON array or object value (e.g. {"Authorization":["Token a","Basic b"]}).
			end := scanBalancedComposite(s, valStart)
			valEnd = end
			replacement = `"` + redactedToken + `"`

		case isAuthHeader && keyQuote == 0:
			// Unquoted Authorization header: redact any auth scheme and credential
			// (Bearer, Token, Basic, Digest, ApiKey, AWS4-HMAC-SHA256, etc.).
			outerQuote := findEnclosingQuoteOnLine(s, keyStart)
			valEnd = scanAuthHeaderValue(s, valStart, outerQuote)
			rawVal := strings.TrimSpace(s[valStart:valEnd])
			if rawVal == "" || rawVal == redactedToken {
				i = valEnd
				continue
			}
			replacement = redactedToken

		default:
			// Unquoted scalar value (env var, YAML, JSON number, scheme+token).
			valEnd = scanScalarValue(s, valStart)
			rawVal := s[valStart:valEnd]
			if rawVal == "" || rawVal == redactedToken || rawVal == "…" ||
				strings.EqualFold(rawVal, "null") || strings.EqualFold(rawVal, "true") || strings.EqualFold(rawVal, "false") {
				i = valEnd
				continue
			}
			replacement = redactedToken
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

// findEnclosingQuoteOnLine checks if keyStart is immediately preceded by an
// opening single or double quote on the same line (e.g. -H 'Authorization: ...').
func findEnclosingQuoteOnLine(s string, keyStart int) byte {
	for p := keyStart - 1; p >= 0; p-- {
		c := s[p]
		if c == '\n' || c == '\r' {
			return 0
		}
		if c == '\'' || c == '"' {
			return c
		}
		if c != ' ' && c != '\t' {
			return 0
		}
	}
	return 0
}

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
		} else if c == '\'' || c == '"' || c == '}' || c == ']' {
			return p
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

func scanScalarValue(s string, start int) int {
	n := len(s)
	p := start
	for p < n && !isScalarStop(s[p]) {
		p++
	}
	// If the first word is an auth scheme (Bearer, Token, Basic, ApiKey, Digest),
	// also consume the following whitespace-separated credential token.
	word := s[start:p]
	if isAuthSchemeWord(word) {
		q := p
		for q < n && (s[q] == ' ' || s[q] == '\t') {
			q++
		}
		if q > p && q < n && !isScalarStop(s[q]) {
			for q < n && !isScalarStop(s[q]) {
				q++
			}
			return q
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
// quoted [REDACTED] (e.g. KEY="[REDACTED] or -H 'Authorization: [REDACTED]).
func lineEndsWithUnclosedRedactedQuote(line string) byte {
	trimmed := strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t")
	if !strings.HasSuffix(trimmed, redactedToken) {
		return 0
	}
	before := trimmed[:len(trimmed)-len(redactedToken)]
	// Direct quote immediately before [REDACTED]: KEY="[REDACTED]
	if len(before) > 0 && (before[len(before)-1] == '"' || before[len(before)-1] == '\'') {
		return before[len(before)-1]
	}
	// Header enclosed in quote: -H 'Authorization: [REDACTED]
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
	if core == "" || core == redactedToken || isBoxRuleLine(core) {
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
	if len(core) < 6 || core == redactedToken {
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
// following a line that ended with [REDACTED], for wrapped secrets when column
// width is unavailable or wrapping occurred inside a narrower prompt box.
func redactContinuationFragments(s string) string {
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
				lines[i] = prefix + redactedToken + body[closeIdx:]
				openQuote = 0
				endedRedacted = false
			} else {
				lines[i] = prefix + redactedToken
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
					lines[i] = prefix + redactedToken + closers + tail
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
		endedRedacted = strings.HasSuffix(trimmedRight, redactedToken)
	}

	if !changed {
		return s
	}
	return strings.Join(lines, "\n")
}

func isSensitiveJSONKey(key string) bool {
	return isSensitiveKeyName(key)
}

func redactJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		return redactRefusalText(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = redactJSONValue(elem)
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
					if tv == "" {
						out[k] = ""
					} else {
						out[k] = redactedToken
					}
				default:
					// Redact numbers, arrays, objects, and any other non-empty value.
					out[k] = redactedToken
				}
				continue
			}
			out[k] = redactJSONValue(val)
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
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		redacted := redactRefusalText(trimmed)
		b, _ := json.Marshal(redacted)
		return b
	}
	redacted := redactJSONValue(parsed)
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
