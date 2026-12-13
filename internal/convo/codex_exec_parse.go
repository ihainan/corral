package convo

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// maxCodexExecBindBytes caps the size of a custom_tool_call "exec" input
	// eligible for call-ID approval binding. Larger scripts fail closed and fall
	// back to exact screen-digest matching.
	maxCodexExecBindBytes = 16 << 10 // 16 KiB
	maxJSLitDepth         = 8
	maxJSUnicodeHexDigits = 16
)

// codexExecCall holds the statically parsed fields of one tools.<execHelper>({...})
// call inside a Codex 0.177+ custom_tool_call "exec" JavaScript payload.
type codexExecCall struct {
	Tool               string
	Cmd                string
	Justification      string
	SandboxPermissions string
	Workdir            string
}

func isCodexExecHelperName(name string) bool {
	switch name {
	case "exec_command", "shell_command", "shell", "local_shell":
		return true
	default:
		return false
	}
}

// extractCodexExecCall parses a Codex custom_tool_call "exec" JavaScript input
// under a narrow single-call grammar suitable for binding call_id to a terminal
// approval screen.
//
// An input is bindable ONLY if:
//   - len(src) <= maxCodexExecBindBytes (16 KiB);
//   - After stripping JS whitespace and comments (including first-line
//     `// @exec: ...` pragmas) and an optional single trailing `;`, the ENTIRE
//     input is exactly one of the explicitly enumerated wrapper shapes around a
//     single `tools.<helper>({...})` call (where `<helper>` is `exec_command`,
//     `shell_command`, `shell`, or `local_shell`):
//     1. `tools.<helper>({...})`
//     2. `await tools.<helper>({...})`
//     3. `(tools.<helper>({...}))` or `(await tools.<helper>({...}))`
//     4. `(tools.<helper>({...})).output` or `(await tools.<helper>({...})).output`
//     (with optional `?.output`)
//     5. `text(<any of 1..4>)`
//   - The single argument is a static JS object literal whose keys are all known
//     static exec properties (no unknown keys, no duplicate/computed/shorthand/
//     spread properties, no `\u` escapes in identifiers) and whose values are
//     static literals (no variables, expressions, regexes, or template
//     interpolations), with a non-empty static string or static string-array
//     `cmd`/`command`.
//
// Everything else returns ok=false (no instance_id, strict screen digest).
// Runs in a single linear O(len(src)) pass with no backtracking.
func extractCodexExecCall(src string) (codexExecCall, bool) {
	if len(src) == 0 || len(src) > maxCodexExecBindBytes {
		return codexExecCall{}, false
	}
	p := jsLitParser{src: src, limit: len(src)}
	if !p.skipWSAndComments() || p.pos >= p.limit {
		return codexExecCall{}, false
	}
	call, ok := p.parseBindableTopExpr()
	if !ok {
		return codexExecCall{}, false
	}
	if !p.skipWSAndComments() {
		return codexExecCall{}, false
	}
	if p.pos < p.limit && p.src[p.pos] == ';' {
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
	}
	if p.pos != p.limit {
		return codexExecCall{}, false
	}
	return call, true
}

func (p *jsLitParser) parseBindableTopExpr() (codexExecCall, bool) {
	ident, end := readJSIdent(p.src, p.pos, p.limit)
	if ident == "text" {
		p.pos = end
		if !p.skipWSAndComments() || p.pos >= p.limit || p.src[p.pos] != '(' {
			return codexExecCall{}, false
		}
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
		call, ok := p.parseBindableInnerExpr()
		if !ok {
			return codexExecCall{}, false
		}
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
		if p.pos < p.limit && p.src[p.pos] == ',' {
			p.pos++
			if !p.skipWSAndComments() {
				return codexExecCall{}, false
			}
		}
		if p.pos >= p.limit || p.src[p.pos] != ')' {
			return codexExecCall{}, false
		}
		p.pos++
		return call, true
	}
	return p.parseBindableInnerExpr()
}

func (p *jsLitParser) parseBindableInnerExpr() (codexExecCall, bool) {
	if p.pos < p.limit && p.src[p.pos] == '(' {
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
		call, ok := p.parseBindableCoreCall()
		if !ok {
			return codexExecCall{}, false
		}
		if !p.skipWSAndComments() || p.pos >= p.limit || p.src[p.pos] != ')' {
			return codexExecCall{}, false
		}
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
		// Allow optional `.output` or `?.output` on the parenthesized call.
		if p.pos < p.limit && p.src[p.pos] == '.' {
			p.pos++
			if !p.skipWSAndComments() {
				return codexExecCall{}, false
			}
			prop, end := readJSIdent(p.src, p.pos, p.limit)
			if prop != "output" {
				return codexExecCall{}, false
			}
			p.pos = end
		} else if p.pos+1 < p.limit && p.src[p.pos] == '?' && p.src[p.pos+1] == '.' {
			p.pos += 2
			if !p.skipWSAndComments() {
				return codexExecCall{}, false
			}
			prop, end := readJSIdent(p.src, p.pos, p.limit)
			if prop != "output" {
				return codexExecCall{}, false
			}
			p.pos = end
		}
		return call, true
	}
	return p.parseBindableCoreCall()
}

func (p *jsLitParser) parseBindableCoreCall() (codexExecCall, bool) {
	ident, end := readJSIdent(p.src, p.pos, p.limit)
	if ident == "await" {
		p.pos = end
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
		ident, end = readJSIdent(p.src, p.pos, p.limit)
	}
	if ident != "tools" {
		return codexExecCall{}, false
	}
	p.pos = end
	if !p.skipWSAndComments() || p.pos >= p.limit || p.src[p.pos] != '.' {
		return codexExecCall{}, false
	}
	p.pos++
	if !p.skipWSAndComments() {
		return codexExecCall{}, false
	}
	helper, end := readJSIdent(p.src, p.pos, p.limit)
	if !isCodexExecHelperName(helper) {
		return codexExecCall{}, false
	}
	p.pos = end
	if !p.skipWSAndComments() || p.pos >= p.limit || p.src[p.pos] != '(' {
		return codexExecCall{}, false
	}
	p.pos++
	if !p.skipWSAndComments() {
		return codexExecCall{}, false
	}
	obj, ok := p.parseObject(0)
	if !ok {
		return codexExecCall{}, false
	}
	if !p.skipWSAndComments() {
		return codexExecCall{}, false
	}
	if p.pos < p.limit && p.src[p.pos] == ',' {
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, false
		}
	}
	if p.pos >= p.limit || p.src[p.pos] != ')' {
		return codexExecCall{}, false
	}
	p.pos++
	return codexExecCallFromObjectStrict(helper, obj)
}

func codexExecCallFromObjectStrict(tool string, obj map[string]any) (codexExecCall, bool) {
	for k := range obj {
		switch k {
		case "cmd", "command",
			"justification", "workdir", "cwd", "sandbox_permissions", "shell",
			"login", "tty", "with_escalated_permissions",
			"yield_time_ms", "max_output_tokens", "timeout_ms",
			"prefix_rule":
		default:
			return codexExecCall{}, false
		}
	}

	_, hasCmd := obj["cmd"]
	_, hasCommand := obj["command"]
	if hasCmd == hasCommand {
		// Must specify exactly one of cmd or command.
		return codexExecCall{}, false
	}
	var rawCmd any
	if hasCmd {
		rawCmd = obj["cmd"]
	} else {
		rawCmd = obj["command"]
	}
	cmd, ok := extractStaticCmdValue(rawCmd)
	if !ok || strings.TrimSpace(cmd) == "" {
		return codexExecCall{}, false
	}

	_, hasWD := obj["workdir"]
	_, hasCwd := obj["cwd"]
	if hasWD && hasCwd {
		return codexExecCall{}, false
	}

	optStr := func(key string) (string, bool) {
		v, exists := obj[key]
		if !exists || v == nil {
			return "", true
		}
		s, ok := v.(string)
		if !ok {
			return "", false
		}
		return s, true
	}
	optBool := func(key string) bool {
		v, exists := obj[key]
		if !exists || v == nil {
			return true
		}
		_, ok := v.(bool)
		return ok
	}
	optNum := func(key string) bool {
		v, exists := obj[key]
		if !exists || v == nil {
			return true
		}
		_, ok := v.(float64)
		return ok
	}
	optStrSlice := func(key string) bool {
		v, exists := obj[key]
		if !exists || v == nil {
			return true
		}
		arr, ok := v.([]any)
		if !ok {
			return false
		}
		for _, el := range arr {
			if _, ok := el.(string); !ok {
				return false
			}
		}
		return true
	}

	just, ok := optStr("justification")
	if !ok {
		return codexExecCall{}, false
	}
	perms, ok := optStr("sandbox_permissions")
	if !ok {
		return codexExecCall{}, false
	}
	if _, ok := optStr("shell"); !ok {
		return codexExecCall{}, false
	}
	workdir, ok := optStr("workdir")
	if !ok {
		return codexExecCall{}, false
	}
	if hasCwd {
		workdir, ok = optStr("cwd")
		if !ok {
			return codexExecCall{}, false
		}
	}
	if !optBool("login") || !optBool("tty") || !optBool("with_escalated_permissions") {
		return codexExecCall{}, false
	}
	if !optNum("yield_time_ms") || !optNum("max_output_tokens") || !optNum("timeout_ms") {
		return codexExecCall{}, false
	}
	if !optStrSlice("prefix_rule") {
		return codexExecCall{}, false
	}

	return codexExecCall{
		Tool:               tool,
		Cmd:                cmd,
		Justification:      just,
		SandboxPermissions: perms,
		Workdir:            workdir,
	}, true
}

func extractStaticCmdValue(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case []any:
		if len(x) == 0 {
			return "", false
		}
		argv := make([]string, len(x))
		for i, el := range x {
			s, ok := el.(string)
			if !ok {
				return "", false
			}
			argv[i] = s
		}
		return shellLine(argv), true
	default:
		return "", false
	}
}

// ExtractCodexExecCommands returns the statically parsed command strings from
// exec-like tools.*({...}) calls in a Codex code-mode script, for display and
// herdr lineage bookkeeping. Unrelated dynamic properties (such as
// `yield_time_ms: ms`) are skipped so static `cmd` values are preserved.
// Runs in linear O(len(src)) time.
func ExtractCodexExecCommands(src string) []string {
	calls := extractCodexExecCallsForDisplayLimit(src, jsCode(src), 64)
	if len(calls) == 0 {
		return nil
	}
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.Cmd)
	}
	return out
}

func extractCodexExecCallsForDisplay(src, code string) []codexExecCall {
	return extractCodexExecCallsForDisplayLimit(src, code, 16)
}

func extractCodexExecCallsForDisplayLimit(src, code string, maxCalls int) []codexExecCall {
	if maxCalls <= 0 || !strings.Contains(code, "tools") {
		return nil
	}
	closeOf := matchJSDelimiters(code)
	var out []codexExecCall
	for i := 0; i < len(code) && len(out) < maxCalls; {
		at, prop, callOpen, ok := nextToolsExecCall(code, i)
		if !ok {
			break
		}
		if callOpen < 0 {
			i = at + len("tools")
			continue
		}
		closeParen, hasClose := closeOf[callOpen]
		if !hasClose {
			i = callOpen + 1
			continue
		}
		if call, parsed := parseExecCallArgForDisplay(src, code, prop, callOpen, closeParen, closeOf); parsed {
			out = append(out, call)
		}
		i = closeParen + 1
	}
	return out
}

// matchJSDelimiters returns the matching closing index for every balanced
// '(', '[', and '{' in comment/string/regex-blanked JS code in one O(N) pass.
func matchJSDelimiters(code string) map[int]int {
	type openDelim struct {
		ch  byte
		pos int
	}
	var stack []openDelim
	var closeOf map[int]int
	for i := 0; i < len(code); i++ {
		switch ch := code[i]; ch {
		case '(', '[', '{':
			stack = append(stack, openDelim{ch: ch, pos: i})
		case ')', ']', '}':
			var want byte
			switch ch {
			case ')':
				want = '('
			case ']':
				want = '['
			case '}':
				want = '{'
			}
			for len(stack) > 0 && stack[len(stack)-1].ch != want {
				stack = stack[:len(stack)-1]
			}
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if closeOf == nil {
					closeOf = make(map[int]int)
				}
				closeOf[top.pos] = i
			}
		}
	}
	return closeOf
}

// parseExecCallArgForDisplay leniently extracts static cmd/command and optional
// justification from `({ ... })` for conversation display and herdr lineage.
// Unrelated dynamic properties (e.g. `yield_time_ms: ms`, spreads, callbacks)
// are skipped in O(1) per nested block using closeOf.
func parseExecCallArgForDisplay(src, code, tool string, openParen, closeParen int, closeOf map[int]int) (codexExecCall, bool) {
	if openParen < 0 || closeParen > len(src) || closeParen <= openParen || src[openParen] != '(' {
		return codexExecCall{}, false
	}
	p := jsLitParser{src: src, pos: openParen + 1, limit: closeParen}
	if !p.skipWSAndComments() || p.pos >= closeParen || p.src[p.pos] != '{' {
		return codexExecCall{}, false
	}
	openBrace := p.pos
	closeBrace, ok := closeOf[openBrace]
	if !ok || closeBrace >= closeParen {
		return codexExecCall{}, false
	}

	p.pos = openBrace + 1
	p.limit = closeBrace

	var cmd string
	var just string
	hasCmd := false

	for p.pos < closeBrace {
		if !p.skipWSAndComments() {
			break
		}
		if p.pos >= closeBrace {
			break
		}
		if p.src[p.pos] == ',' {
			p.pos++
			continue
		}
		propStart := p.pos
		key, ok := p.parseKey()
		if !ok || !p.skipWSAndComments() || p.pos >= closeBrace || p.src[p.pos] != ':' {
			p.pos = skipJSPropValue(code, propStart, closeBrace, closeOf)
			continue
		}
		p.pos++ // skip ':'
		if !p.skipWSAndComments() || p.pos >= closeBrace {
			break
		}
		valStart := p.pos
		switch key {
		case "cmd", "command":
			if v, ok := p.parseStaticCmdOrString(); ok && p.skipWSAndComments() && (p.pos == closeBrace || p.src[p.pos] == ',') {
				if extracted, ok := extractStaticCmdValue(v); ok && strings.TrimSpace(extracted) != "" {
					cmd = extracted
					hasCmd = true
				}
				if p.pos < closeBrace && p.src[p.pos] == ',' {
					p.pos++
				}
				continue
			}
			p.pos = skipJSPropValue(code, valStart, closeBrace, closeOf)
		case "justification":
			if v, ok := p.parseStaticString(); ok && p.skipWSAndComments() && (p.pos == closeBrace || p.src[p.pos] == ',') {
				just = v
				if p.pos < closeBrace && p.src[p.pos] == ',' {
					p.pos++
				}
				continue
			}
			p.pos = skipJSPropValue(code, valStart, closeBrace, closeOf)
		default:
			p.pos = skipJSPropValue(code, valStart, closeBrace, closeOf)
		}
	}

	if !hasCmd {
		return codexExecCall{}, false
	}
	return codexExecCall{
		Tool:          tool,
		Cmd:           cmd,
		Justification: just,
	}, true
}

func (p *jsLitParser) parseStaticString() (string, bool) {
	if p.pos >= p.limit {
		return "", false
	}
	switch ch := p.src[p.pos]; ch {
	case '"', '\'':
		return p.parseQuotedString(ch)
	case '`':
		return p.parseTemplateLiteral()
	default:
		return "", false
	}
}

func (p *jsLitParser) parseStaticCmdOrString() (any, bool) {
	if p.pos >= p.limit {
		return nil, false
	}
	switch ch := p.src[p.pos]; ch {
	case '"', '\'':
		return p.parseQuotedString(ch)
	case '`':
		return p.parseTemplateLiteral()
	case '[':
		return p.parseArray(0)
	default:
		return nil, false
	}
}

func skipJSPropValue(code string, pos, limit int, closeOf map[int]int) int {
	for pos < limit {
		switch code[pos] {
		case ',':
			return pos + 1
		case '(', '[', '{':
			if c, ok := closeOf[pos]; ok && c < limit {
				pos = c + 1
				continue
			}
			return limit
		}
		pos++
	}
	return limit
}

// nextToolsExecCall finds the next tools.<execHelper>( occurrence in blanked
// JS code starting at from.
func nextToolsExecCall(code string, from int) (toolsAt int, prop string, callOpen int, found bool) {
	for i := from; i < len(code); {
		rel := strings.Index(code[i:], "tools")
		if rel < 0 {
			return 0, "", -1, false
		}
		at := i + rel
		afterTools := at + len("tools")
		if (at > 0 && jsWordByte(code[at-1])) || (afterTools < len(code) && jsWordByte(code[afterTools])) {
			i = afterTools
			continue
		}
		if prevIdx := prevNonSpaceByte(code, at); prevIdx >= 0 && code[prevIdx] == '.' {
			i = afterTools
			continue
		}
		j := skipJSBlank(code, afterTools, len(code))
		if j < len(code) && code[j] == '?' && j+1 < len(code) && code[j+1] == '.' {
			j = skipJSBlank(code, j+2, len(code))
		} else if j < len(code) && code[j] == '.' {
			j = skipJSBlank(code, j+1, len(code))
		} else {
			i = afterTools
			continue
		}
		p, propEnd := readJSIdent(code, j, len(code))
		if !isCodexExecHelperName(p) {
			i = max(propEnd, afterTools)
			continue
		}
		k := skipJSBlank(code, propEnd, len(code))
		if k+1 < len(code) && code[k] == '?' && code[k+1] == '.' {
			k = skipJSBlank(code, k+2, len(code))
		}
		if k < len(code) && code[k] == '(' {
			return at, p, k, true
		}
		i = propEnd
	}
	return 0, "", -1, false
}

func prevNonSpaceByte(s string, before int) int {
	for i := before - 1; i >= 0; i-- {
		if !isASCIIJSBlank(s[i]) {
			return i
		}
	}
	return -1
}

func isASCIIJSBlank(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isASCIIHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func skipJSBlank(s string, i, limit int) int {
	for i < limit {
		if isASCIIJSBlank(s[i]) {
			i++
			continue
		}
		if s[i] >= 0x80 {
			r, sz := utf8.DecodeRuneInString(s[i:limit])
			if r == '\u00a0' || r == '\u2028' || r == '\u2029' || r == '\ufeff' || unicode.IsSpace(r) {
				i += sz
				continue
			}
		}
		break
	}
	return i
}

// readJSIdent reads a plain JS identifier without `\u` escapes.
func readJSIdent(s string, i, limit int) (string, int) {
	if i >= limit {
		return "", i
	}
	r, sz := utf8.DecodeRuneInString(s[i:limit])
	if !(r == '_' || r == '$' || unicode.IsLetter(r)) {
		return "", i
	}
	end := i + sz
	for end < limit {
		r, sz = utf8.DecodeRuneInString(s[end:limit])
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			break
		}
		end += sz
	}
	return s[i:end], end
}

// jsLitParser is a strict linear recursive-descent parser for statically-known
// JS object/array/string/template/number/boolean/null/undefined literals.
type jsLitParser struct {
	src   string
	pos   int
	limit int
}

func (p *jsLitParser) skipWSAndComments() bool {
	for p.pos < p.limit {
		p.pos = skipJSBlank(p.src, p.pos, p.limit)
		if p.pos+1 < p.limit && p.src[p.pos] == '/' {
			if p.src[p.pos+1] == '/' {
				p.pos += 2
				for p.pos < p.limit {
					if p.src[p.pos] == '\n' || p.src[p.pos] == '\r' {
						p.pos++
						break
					}
					if p.src[p.pos] == 0xe2 && p.pos+2 < p.limit && p.src[p.pos+1] == 0x80 && (p.src[p.pos+2] == 0xa8 || p.src[p.pos+2] == 0xa9) {
						p.pos += 3
						break
					}
					p.pos++
				}
				continue
			}
			if p.src[p.pos+1] == '*' {
				p.pos += 2
				closed := false
				for p.pos+1 < p.limit {
					if p.src[p.pos] == '*' && p.src[p.pos+1] == '/' {
						p.pos += 2
						closed = true
						break
					}
					p.pos++
				}
				if !closed {
					return false
				}
				continue
			}
		}
		break
	}
	return true
}

func (p *jsLitParser) parseObject(depth int) (map[string]any, bool) {
	if depth > maxJSLitDepth || p.pos >= p.limit || p.src[p.pos] != '{' {
		return nil, false
	}
	p.pos++
	out := make(map[string]any)
	for {
		if !p.skipWSAndComments() || p.pos >= p.limit {
			return nil, false
		}
		if p.src[p.pos] == '}' {
			p.pos++
			return out, true
		}
		key, ok := p.parseKey()
		if !ok {
			return nil, false
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		if !p.skipWSAndComments() || p.pos >= p.limit || p.src[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		val, ok := p.parseValue(depth + 1)
		if !ok {
			return nil, false
		}
		out[key] = val
		if !p.skipWSAndComments() || p.pos >= p.limit {
			return nil, false
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return out, true
		default:
			return nil, false
		}
	}
}

func (p *jsLitParser) parseKey() (string, bool) {
	if p.pos >= p.limit {
		return "", false
	}
	switch p.src[p.pos] {
	case '"', '\'':
		return p.parseQuotedString(p.src[p.pos])
	default:
		ident, end := readJSIdent(p.src, p.pos, p.limit)
		if ident == "" {
			return "", false
		}
		p.pos = end
		return ident, true
	}
}

func (p *jsLitParser) parseValue(depth int) (any, bool) {
	if depth > maxJSLitDepth || !p.skipWSAndComments() || p.pos >= p.limit {
		return nil, false
	}
	switch ch := p.src[p.pos]; {
	case ch == '"' || ch == '\'':
		return p.parseQuotedString(ch)
	case ch == '`':
		return p.parseTemplateLiteral()
	case ch == '[':
		return p.parseArray(depth)
	case ch == '{':
		return p.parseObject(depth)
	case ch == '-' || ch == '+' || (ch >= '0' && ch <= '9'):
		return p.parseNumber()
	default:
		ident, end := readJSIdent(p.src, p.pos, p.limit)
		switch ident {
		case "true":
			p.pos = end
			return true, true
		case "false":
			p.pos = end
			return false, true
		case "null", "undefined":
			p.pos = end
			return nil, true
		default:
			return nil, false
		}
	}
}

func (p *jsLitParser) parseArray(depth int) ([]any, bool) {
	if depth > maxJSLitDepth || p.pos >= p.limit || p.src[p.pos] != '[' {
		return nil, false
	}
	p.pos++
	var out []any
	for {
		if !p.skipWSAndComments() || p.pos >= p.limit {
			return nil, false
		}
		if p.src[p.pos] == ']' {
			p.pos++
			return out, true
		}
		val, ok := p.parseValue(depth + 1)
		if !ok {
			return nil, false
		}
		out = append(out, val)
		if !p.skipWSAndComments() || p.pos >= p.limit {
			return nil, false
		}
		switch p.src[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return out, true
		default:
			return nil, false
		}
	}
}

func (p *jsLitParser) parseNumber() (float64, bool) {
	start := p.pos
	if p.pos < p.limit && (p.src[p.pos] == '-' || p.src[p.pos] == '+') {
		p.pos++
	}
	digits := 0
	for p.pos < p.limit && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
		digits++
	}
	if p.pos < p.limit && p.src[p.pos] == '.' {
		p.pos++
		for p.pos < p.limit && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			digits++
		}
	}
	if digits == 0 {
		return 0, false
	}
	if p.pos < p.limit && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		p.pos++
		if p.pos < p.limit && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		expDigits := 0
		for p.pos < p.limit && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			expDigits++
		}
		if expDigits == 0 {
			return 0, false
		}
	}
	// Reject trailing identifier characters like `10n` (BigInt) or `0x10` or `12abc`.
	if p.pos < p.limit && jsWordByte(p.src[p.pos]) {
		return 0, false
	}
	v, err := strconv.ParseFloat(p.src[start:p.pos], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (p *jsLitParser) parseQuotedString(quote byte) (string, bool) {
	if p.pos >= p.limit || p.src[p.pos] != quote {
		return "", false
	}
	p.pos++
	var b strings.Builder
	for p.pos < p.limit {
		ch := p.src[p.pos]
		if ch == quote {
			p.pos++
			return b.String(), true
		}
		if ch == '\n' || ch == '\r' {
			return "", false
		}
		if ch == '\\' {
			if !p.parseEscape(&b) {
				return "", false
			}
			continue
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", false
}

func (p *jsLitParser) parseTemplateLiteral() (string, bool) {
	if p.pos >= p.limit || p.src[p.pos] != '`' {
		return "", false
	}
	p.pos++
	var b strings.Builder
	for p.pos < p.limit {
		ch := p.src[p.pos]
		if ch == '`' {
			p.pos++
			return b.String(), true
		}
		if ch == '$' && p.pos+1 < p.limit && p.src[p.pos+1] == '{' {
			// Dynamic interpolation: cannot determine value statically.
			return "", false
		}
		if ch == '\\' {
			if !p.parseEscape(&b) {
				return "", false
			}
			continue
		}
		if ch == '\r' {
			// Per ECMAScript TV normalization, CR and CRLF in template literals become LF.
			if p.pos+1 < p.limit && p.src[p.pos+1] == '\n' {
				p.pos += 2
			} else {
				p.pos++
			}
			b.WriteByte('\n')
			continue
		}
		b.WriteByte(ch)
		p.pos++
	}
	return "", false
}

func (p *jsLitParser) parseEscape(b *strings.Builder) bool {
	if p.pos >= p.limit || p.src[p.pos] != '\\' {
		return false
	}
	p.pos++
	if p.pos >= p.limit {
		return false
	}
	ch := p.src[p.pos]
	p.pos++
	switch ch {
	case '\\', '\'', '"', '`', '/':
		b.WriteByte(ch)
		return true
	case 'n':
		b.WriteByte('\n')
		return true
	case 'r':
		b.WriteByte('\r')
		return true
	case 't':
		b.WriteByte('\t')
		return true
	case 'b':
		b.WriteByte('\b')
		return true
	case 'f':
		b.WriteByte('\f')
		return true
	case 'v':
		b.WriteByte('\v')
		return true
	case '\n':
		// Line continuation: backslash + LF produces nothing.
		return true
	case '\r':
		// Line continuation: backslash + CR or CRLF produces nothing.
		if p.pos < p.limit && p.src[p.pos] == '\n' {
			p.pos++
		}
		return true
	case '0':
		// Strict-mode JS allows \0 only when not followed by a decimal digit.
		if p.pos < p.limit && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			return false
		}
		b.WriteByte(0)
		return true
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		// Legacy octal or invalid numeric escape in strict mode.
		return false
	case 'x':
		if p.pos+2 > p.limit {
			return false
		}
		v, err := strconv.ParseUint(p.src[p.pos:p.pos+2], 16, 8)
		if err != nil {
			return false
		}
		p.pos += 2
		b.WriteRune(rune(v))
		return true
	case 'u':
		r, ok := p.parseUnicodeEscape()
		if !ok {
			return false
		}
		b.WriteRune(r)
		return true
	default:
		// U+2028 / U+2029 line continuation.
		if ch == 0xe2 && p.pos+1 < p.limit && p.src[p.pos] == 0x80 && (p.src[p.pos+1] == 0xa8 || p.src[p.pos+1] == 0xa9) {
			p.pos += 2
			return true
		}
		// Standard JS single-character non-escape (e.g. `\$` in template literal).
		if ch >= 0x80 {
			r, sz := utf8.DecodeRuneInString(p.src[p.pos-1 : p.limit])
			if r == utf8.RuneError && sz == 1 {
				return false
			}
			p.pos += sz - 1
			b.WriteRune(r)
			return true
		}
		b.WriteByte(ch)
		return true
	}
}

func (p *jsLitParser) parseUnicodeEscape() (rune, bool) {
	if p.pos >= p.limit {
		return 0, false
	}
	if p.src[p.pos] == '{' {
		p.pos++
		start := p.pos
		for p.pos < p.limit && p.pos-start < maxJSUnicodeHexDigits && isASCIIHex(p.src[p.pos]) {
			p.pos++
		}
		if p.pos >= p.limit || p.pos == start || p.src[p.pos] != '}' {
			return 0, false
		}
		hexStr := p.src[start:p.pos]
		p.pos++ // skip '}'
		v, err := strconv.ParseUint(hexStr, 16, 32)
		if err != nil || v > unicode.MaxRune || (v >= 0xd800 && v <= 0xdfff) {
			return 0, false
		}
		return rune(v), true
	}
	if p.pos+4 > p.limit {
		return 0, false
	}
	v, err := strconv.ParseUint(p.src[p.pos:p.pos+4], 16, 16)
	if err != nil {
		return 0, false
	}
	p.pos += 4
	r := rune(v)
	if utf16.IsSurrogate(r) {
		if r < 0xd800 || r > 0xdbff {
			return 0, false
		}
		if p.pos+6 > p.limit || p.src[p.pos] != '\\' || p.src[p.pos+1] != 'u' {
			return 0, false
		}
		v2, err2 := strconv.ParseUint(p.src[p.pos+2:p.pos+6], 16, 16)
		if err2 != nil || v2 < 0xdc00 || v2 > 0xdfff {
			return 0, false
		}
		p.pos += 6
		return utf16.DecodeRune(r, rune(v2)), true
	}
	return r, true
}
