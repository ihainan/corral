package convo

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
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
// strictly and returns the single comparable exec call suitable for binding
// call_id to a terminal approval screen.
//
// Fail-closed rules:
//   - Any dynamic tools access, aliasing of tools, loop/function around an exec
//     helper call, or unparseable/non-literal argument fails closed (ok=false).
//   - More than one escalated exec call (sandbox_permissions=="require_escalated")
//     fails closed.
//   - If exactly one escalated exec call exists, it is returned.
//   - If zero escalated exec calls exist and exactly one exec call exists in
//     total, it is returned (covers approval_policy prompts without explicit
//     sandbox_permissions).
//   - Otherwise (zero exec calls, or multiple non-escalated exec calls), fails
//     closed so the caller falls back to strict exact-digest matching.
func extractCodexExecCall(src string) (codexExecCall, bool) {
	calls, ok := parseCodexExecScriptStrict(src)
	if !ok || len(calls) == 0 {
		return codexExecCall{}, false
	}
	var escalated []codexExecCall
	for _, c := range calls {
		if c.SandboxPermissions == "require_escalated" {
			escalated = append(escalated, c)
		}
	}
	if len(escalated) > 1 {
		return codexExecCall{}, false
	}
	if len(escalated) == 1 {
		return escalated[0], true
	}
	if len(calls) == 1 {
		return calls[0], true
	}
	return codexExecCall{}, false
}

// ExtractCodexExecCommands returns the statically parsed command strings from
// exec-like tools.*({...}) calls in a Codex code-mode script, for display and
// lineage extraction. Unparseable individual calls are skipped.
func ExtractCodexExecCommands(src string) []string {
	calls := extractCodexExecCallsForDisplay(src, jsCode(src))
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
	var out []codexExecCall
	for i := 0; i < len(code) && len(out) < 16; {
		at, prop, callOpen, ok := nextToolsExecCall(code, i)
		if !ok {
			break
		}
		if callOpen < 0 {
			i = at + len("tools")
			continue
		}
		call, endPos, parsed := parseExecCallArg(src, prop, callOpen)
		if parsed {
			out = append(out, call)
			i = endPos
		} else {
			i = callOpen + 1
		}
	}
	return out
}

// parseCodexExecScriptStrict strictly parses every exec-like tools.<helper>({...})
// call in src. Returns ok=false if src contains any dynamic/aliased access to
// tools, any exec helper call whose argument is not a statically-known JS
// object literal, or an exec helper call nested inside a loop or function body.
func parseCodexExecScriptStrict(src string) ([]codexExecCall, bool) {
	if strings.TrimSpace(src) == "" {
		return nil, false
	}
	code := jsCode(src)
	var calls []codexExecCall

	for i := 0; i < len(code); {
		rel := strings.Index(code[i:], "tools")
		if rel < 0 {
			break
		}
		at := i + rel
		afterTools := at + len("tools")
		// Word boundaries around "tools".
		if at > 0 && jsWordByte(code[at-1]) {
			i = afterTools
			continue
		}
		if afterTools < len(code) && jsWordByte(code[afterTools]) {
			i = afterTools
			continue
		}
		// Property access on another object (e.g. foo.tools) is not global tools.
		prevIdx := prevNonSpaceByte(code, at)
		if prevIdx >= 0 && code[prevIdx] == '.' {
			i = afterTools
			continue
		}

		j := skipJSBlank(code, afterTools)
		// Object property key `{ tools: ... }` is not a reference to global tools.
		if j < len(code) && code[j] == ':' && prevIdx >= 0 && (code[prevIdx] == '{' || code[prevIdx] == ',') {
			i = afterTools
			continue
		}
		// Optional chaining or dot property access on tools.
		if j >= len(code) {
			return nil, false
		}
		if code[j] == '?' && j+1 < len(code) && code[j+1] == '.' {
			j = skipJSBlank(code, j+2)
		} else if code[j] == '.' {
			j = skipJSBlank(code, j+1)
		} else {
			// Bracket access tools[...] or bare reference/aliasing (const t = tools, const { exec_command } = tools).
			return nil, false
		}

		prop, propEnd := readJSIdent(code, j)
		if prop == "" {
			return nil, false
		}
		if !isCodexExecHelperName(prop) {
			i = propEnd
			continue
		}

		k := skipJSBlank(code, propEnd)
		if k+1 < len(code) && code[k] == '?' && code[k+1] == '.' {
			k = skipJSBlank(code, k+2)
		}
		if k >= len(code) || code[k] != '(' {
			// Aliased exec helper (e.g. const fn = tools.exec_command).
			return nil, false
		}
		if execCallInLoopOrFn(code, at) {
			return nil, false
		}
		call, endPos, ok := parseExecCallArg(src, prop, k)
		if !ok {
			return nil, false
		}
		calls = append(calls, call)
		i = endPos
	}

	return calls, true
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
		j := skipJSBlank(code, afterTools)
		if j < len(code) && code[j] == '?' && j+1 < len(code) && code[j+1] == '.' {
			j = skipJSBlank(code, j+2)
		} else if j < len(code) && code[j] == '.' {
			j = skipJSBlank(code, j+1)
		} else {
			i = afterTools
			continue
		}
		p, propEnd := readJSIdent(code, j)
		if !isCodexExecHelperName(p) {
			i = max(propEnd, afterTools)
			continue
		}
		k := skipJSBlank(code, propEnd)
		if k+1 < len(code) && code[k] == '?' && code[k+1] == '.' {
			k = skipJSBlank(code, k+2)
		}
		if k < len(code) && code[k] == '(' {
			return at, p, k, true
		}
		i = propEnd
	}
	return 0, "", -1, false
}

// execCallInLoopOrFn reports whether callPos in blanked JS code sits inside a
// loop (for/while/do) or a function/arrow body that could invoke the same call
// site multiple times under one custom_tool_call id.
func execCallInLoopOrFn(code string, callPos int) bool {
	type braceKind int
	const (
		braceOther braceKind = iota
		braceRepeating
	)
	var stack []braceKind
	for i := 0; i < callPos; i++ {
		switch code[i] {
		case '{':
			kind := braceOther
			if isRepeatingBlockOpen(code, i) {
				kind = braceRepeating
			}
			stack = append(stack, kind)
		case '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	for _, k := range stack {
		if k == braceRepeating {
			return true
		}
	}
	// Also catch braceless single-statement loops or arrows directly preceding
	// the call, e.g. `for (let i = 0; i < 2; i++) await tools.exec_command(...)`
	// or `xs.map(async () => await tools.exec_command(...))`.
	stmtStart := 0
	for i := callPos - 1; i >= 0; i-- {
		if code[i] == ';' || code[i] == '{' || code[i] == '}' {
			stmtStart = i + 1
			break
		}
	}
	prefix := code[stmtStart:callPos]
	if strings.Contains(prefix, "=>") {
		return true
	}
	for _, kw := range []string{"for", "while", "do"} {
		if containsJSKeyword(prefix, kw) {
			return true
		}
	}
	return false
}

func isRepeatingBlockOpen(code string, braceIdx int) bool {
	j := prevNonSpaceByte(code, braceIdx)
	if j < 0 {
		return false
	}
	// Arrow function: `(...) => {` or `x => {`
	if j >= 1 && code[j] == '>' && code[j-1] == '=' {
		return true
	}
	// `do {`
	if kw, start := prevJSWord(code, j); kw == "do" {
		prev := prevNonSpaceByte(code, start)
		if prev < 0 || code[prev] != '.' {
			return true
		}
	}
	// `for (...) {`, `while (...) {`, `function [name](...) {`
	if code[j] == ')' {
		open := matchOpenParen(code, j)
		if open < 0 {
			return false
		}
		before := prevNonSpaceByte(code, open)
		if before < 0 {
			return false
		}
		w, wStart := prevJSWord(code, before)
		switch w {
		case "for", "while", "function":
			prev := prevNonSpaceByte(code, wStart)
			return prev < 0 || code[prev] != '.'
		}
		// Named function: `function foo(...) {` or `async function foo(...) {`
		if w != "" {
			beforeName := prevNonSpaceByte(code, wStart)
			if beforeName >= 0 {
				w2, w2Start := prevJSWord(code, beforeName)
				if w2 == "function" {
					prev := prevNonSpaceByte(code, w2Start)
					return prev < 0 || code[prev] != '.'
				}
			}
		}
	}
	return false
}

func matchOpenParen(code string, closeIdx int) int {
	depth := 0
	for i := closeIdx; i >= 0; i-- {
		if code[i] == ')' {
			depth++
		} else if code[i] == '(' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func prevJSWord(s string, endInclusive int) (string, int) {
	if endInclusive < 0 || !jsWordByte(s[endInclusive]) {
		return "", endInclusive
	}
	start := endInclusive
	for start > 0 && jsWordByte(s[start-1]) {
		start--
	}
	return s[start : endInclusive+1], start
}

func containsJSKeyword(s, kw string) bool {
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], kw)
		if rel < 0 {
			return false
		}
		at := off + rel
		end := at + len(kw)
		off = end
		if at > 0 && (jsWordByte(s[at-1]) || s[at-1] == '.') {
			continue
		}
		if end < len(s) && jsWordByte(s[end]) {
			continue
		}
		return true
	}
	return false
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

func skipJSBlank(s string, i int) int {
	for i < len(s) {
		if isASCIIJSBlank(s[i]) {
			i++
			continue
		}
		if s[i] >= 0x80 {
			r, sz := utf8.DecodeRuneInString(s[i:])
			if r == '\u00a0' || r == '\u2028' || r == '\u2029' || r == '\ufeff' || unicode.IsSpace(r) {
				i += sz
				continue
			}
		}
		break
	}
	return i
}

func readJSIdent(s string, i int) (string, int) {
	if i >= len(s) {
		return "", i
	}
	r, sz := utf8.DecodeRuneInString(s[i:])
	if !(r == '_' || r == '$' || unicode.IsLetter(r)) {
		return "", i
	}
	end := i + sz
	for end < len(s) {
		r, sz = utf8.DecodeRuneInString(s[end:])
		if !(r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			break
		}
		end += sz
	}
	return s[i:end], end
}

// parseExecCallArg parses `({ ... })` starting at openParen in src.
func parseExecCallArg(src, tool string, openParen int) (codexExecCall, int, bool) {
	if openParen < 0 || openParen >= len(src) || src[openParen] != '(' {
		return codexExecCall{}, openParen, false
	}
	p := jsLitParser{src: src, pos: openParen + 1}
	if !p.skipWSAndComments() {
		return codexExecCall{}, openParen, false
	}
	obj, ok := p.parseObject(0)
	if !ok {
		return codexExecCall{}, openParen, false
	}
	if !p.skipWSAndComments() {
		return codexExecCall{}, openParen, false
	}
	// Allow optional ES2017 trailing comma in call arguments.
	if p.pos < len(p.src) && p.src[p.pos] == ',' {
		p.pos++
		if !p.skipWSAndComments() {
			return codexExecCall{}, openParen, false
		}
	}
	if p.pos >= len(p.src) || p.src[p.pos] != ')' {
		return codexExecCall{}, openParen, false
	}
	p.pos++

	call, ok := codexExecCallFromObject(tool, obj)
	if !ok {
		return codexExecCall{}, openParen, false
	}
	return call, p.pos, true
}

func codexExecCallFromObject(tool string, obj map[string]any) (codexExecCall, bool) {
	extractCmd := func(v any) (string, bool) {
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

	var cmd string
	if v, hasCmd := obj["cmd"]; hasCmd {
		s, ok := extractCmd(v)
		if !ok {
			return codexExecCall{}, false
		}
		cmd = s
	} else if v, hasCommand := obj["command"]; hasCommand {
		s, ok := extractCmd(v)
		if !ok {
			return codexExecCall{}, false
		}
		cmd = s
	} else {
		return codexExecCall{}, false
	}
	cmd = clean(cmd)
	if strings.TrimSpace(cmd) == "" {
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
		return clean(s), true
	}

	just, ok := optStr("justification")
	if !ok {
		return codexExecCall{}, false
	}
	perms, ok := optStr("sandbox_permissions")
	if !ok {
		return codexExecCall{}, false
	}
	workdir, ok := optStr("workdir")
	if !ok {
		return codexExecCall{}, false
	}
	if workdir == "" {
		if cwd, ok := optStr("cwd"); ok {
			workdir = cwd
		} else {
			return codexExecCall{}, false
		}
	}

	return codexExecCall{
		Tool:               tool,
		Cmd:                cmd,
		Justification:      just,
		SandboxPermissions: perms,
		Workdir:            workdir,
	}, true
}

// jsLitParser is a strict recursive-descent parser for statically-known JS
// object/array/string/template/number/boolean/null/undefined literals.
type jsLitParser struct {
	src string
	pos int
}

const maxJSLitDepth = 8

func (p *jsLitParser) skipWSAndComments() bool {
	for p.pos < len(p.src) {
		p.pos = skipJSBlank(p.src, p.pos)
		if p.pos+1 < len(p.src) && p.src[p.pos] == '/' {
			if p.src[p.pos+1] == '/' {
				p.pos += 2
				for p.pos < len(p.src) {
					if p.src[p.pos] == '\n' || p.src[p.pos] == '\r' {
						p.pos++
						break
					}
					if p.src[p.pos] == 0xe2 && p.pos+2 < len(p.src) && p.src[p.pos+1] == 0x80 && (p.src[p.pos+2] == 0xa8 || p.src[p.pos+2] == 0xa9) {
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
				for p.pos+1 < len(p.src) {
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
	if depth > maxJSLitDepth || p.pos >= len(p.src) || p.src[p.pos] != '{' {
		return nil, false
	}
	p.pos++
	out := make(map[string]any)
	for {
		if !p.skipWSAndComments() || p.pos >= len(p.src) {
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
		if !p.skipWSAndComments() || p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return nil, false
		}
		p.pos++
		val, ok := p.parseValue(depth + 1)
		if !ok {
			return nil, false
		}
		out[key] = val
		if !p.skipWSAndComments() || p.pos >= len(p.src) {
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
	if p.pos >= len(p.src) {
		return "", false
	}
	switch p.src[p.pos] {
	case '"', '\'':
		return p.parseQuotedString(p.src[p.pos])
	default:
		ident, end := readJSIdent(p.src, p.pos)
		if ident == "" {
			return "", false
		}
		p.pos = end
		return ident, true
	}
}

func (p *jsLitParser) parseValue(depth int) (any, bool) {
	if depth > maxJSLitDepth || !p.skipWSAndComments() || p.pos >= len(p.src) {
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
		ident, end := readJSIdent(p.src, p.pos)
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
	if depth > maxJSLitDepth || p.pos >= len(p.src) || p.src[p.pos] != '[' {
		return nil, false
	}
	p.pos++
	var out []any
	for {
		if !p.skipWSAndComments() || p.pos >= len(p.src) {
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
		if !p.skipWSAndComments() || p.pos >= len(p.src) {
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
	if p.pos < len(p.src) && (p.src[p.pos] == '-' || p.src[p.pos] == '+') {
		p.pos++
	}
	digits := 0
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
		digits++
	}
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			digits++
		}
	}
	if digits == 0 {
		return 0, false
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		expDigits := 0
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			expDigits++
		}
		if expDigits == 0 {
			return 0, false
		}
	}
	// Reject trailing identifier characters like `10n` (BigInt) or `0x10` or `12abc`.
	if p.pos < len(p.src) && jsWordByte(p.src[p.pos]) {
		return 0, false
	}
	v, err := strconv.ParseFloat(p.src[start:p.pos], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (p *jsLitParser) parseQuotedString(quote byte) (string, bool) {
	if p.pos >= len(p.src) || p.src[p.pos] != quote {
		return "", false
	}
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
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
	if p.pos >= len(p.src) || p.src[p.pos] != '`' {
		return "", false
	}
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '`' {
			p.pos++
			return b.String(), true
		}
		if ch == '$' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '{' {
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
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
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
	if p.pos >= len(p.src) || p.src[p.pos] != '\\' {
		return false
	}
	p.pos++
	if p.pos >= len(p.src) {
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
		if p.pos < len(p.src) && p.src[p.pos] == '\n' {
			p.pos++
		}
		return true
	case '0':
		// Strict-mode JS allows \0 only when not followed by a decimal digit.
		if p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			return false
		}
		b.WriteByte(0)
		return true
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		// Legacy octal or invalid numeric escape in strict mode.
		return false
	case 'x':
		if p.pos+2 > len(p.src) {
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
		if ch == 0xe2 && p.pos+1 < len(p.src) && p.src[p.pos] == 0x80 && (p.src[p.pos+1] == 0xa8 || p.src[p.pos+1] == 0xa9) {
			p.pos += 2
			return true
		}
		// Standard JS single-character non-escape (e.g. `\$` in template literal).
		if ch >= 0x80 {
			r, sz := utf8.DecodeRuneInString(p.src[p.pos-1:])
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
	if p.pos >= len(p.src) {
		return 0, false
	}
	if p.src[p.pos] == '{' {
		p.pos++
		start := p.pos
		for p.pos < len(p.src) && p.src[p.pos] != '}' {
			p.pos++
		}
		if p.pos >= len(p.src) || p.pos == start {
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
	if p.pos+4 > len(p.src) {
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
		if p.pos+6 > len(p.src) || p.src[p.pos] != '\\' || p.src[p.pos+1] != 'u' {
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
