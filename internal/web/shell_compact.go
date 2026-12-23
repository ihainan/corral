package web

import (
	"regexp"
	"strings"
)

var shellHeredocStartRe = regexp.MustCompile(`<<-?\s*([A-Za-z_][A-Za-z0-9_]*)\s*$`)

// stripShellCommentLines drops lines that hold only a comment (first
// non-blank character '#') from a host script before it is sent. The gated
// reply script carries long explanatory comments; with them it comes close
// to Linux's per-argument limit (MAX_ARG_STRLEN, 128 KiB) for `sh -c`.
// A whole-line comment is a comment in sh, awk and sed alike, and every
// quote-escape on such a line ('\”) is balanced within the line, so removing
// it changes nothing that runs. Heredoc bodies are copied as they are.
func stripShellCommentLines(script string) string {
	lines := strings.Split(script, "\n")
	out := lines[:0]
	heredocEnd := ""
	for _, l := range lines {
		if heredocEnd != "" {
			out = append(out, l)
			if l == heredocEnd {
				heredocEnd = ""
			}
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(l, " \t"), "#") {
			continue
		}
		if m := shellHeredocStartRe.FindStringSubmatch(l); m != nil {
			heredocEnd = m[1]
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// compactConvoShellScript strips whole-line comments and trims leading ASCII
// indentation outside heredocs and multi-line single-quoted literals (such as
// `_dvnl='\n'` or embedded awk programs already compacted by compactAwkPipe).
// This keeps generated convoGated scripts well below Linux's MAX_ARG_STRLEN
// (128 KiB) without altering runtime shell semantics.
func compactConvoShellScript(script string) string {
	lines := strings.Split(script, "\n")
	out := make([]string, 0, len(lines))
	heredocEnd := ""
	inSingle := false
	for _, l := range lines {
		if heredocEnd != "" {
			out = append(out, l)
			if l == heredocEnd {
				heredocEnd = ""
			}
			continue
		}
		if !inSingle {
			t := strings.TrimLeft(l, " \t")
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			if m := shellHeredocStartRe.FindStringSubmatch(l); m != nil {
				heredocEnd = m[1]
			}
			l = t
		}
		out = append(out, l)
		// Update single-quote state for next line (tracking double quotes and
		// backslash escapes outside single quotes).
		inDouble := false
		escaped := false
		for i := 0; i < len(l); i++ {
			c := l[i]
			if inSingle {
				if c == '\'' {
					inSingle = false
				}
				continue
			}
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = !inDouble
				continue
			}
			if !inDouble && c == '\'' {
				inSingle = true
			}
		}
	}
	return strings.Join(out, "\n")
}

// compactAwkPipe trims leading ASCII spaces and tabs on every line of an
// embedded awk pipe/program constant and drops blank lines, shrinking host
// scripts without altering runtime semantics (none of the embedded awk
// constants contain multiline string literals).
func compactAwkPipe(pipe string) string {
	lines := strings.Split(pipe, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		t := strings.TrimLeft(l, " \t")
		if t == "" {
			continue
		}
		if len(t) < len(l) && strings.HasPrefix(t, "}") {
			t = " " + t
		}
		out = append(out, t)
	}
	return strings.Join(out, "\n")
}
