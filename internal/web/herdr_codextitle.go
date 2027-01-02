package web

import (
	"context"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ihainan/corral/internal/convo"
)

// A Codex pane's name for what it does. Codex titles its terminal
// "<thread> | <project>" (its default [tui].terminal_title), or only the
// project while the thread has no name yet — and a thread resumed from one
// imported (from Claude Code, say) never gets one. Shown as it is, every
// such pane would read as its folder ("AI", "AI", "AI"). So the gateway
// takes the thread's name out of the title, and where the title has none,
// asks Codex's own database for the thread's name, else its title, else
// its first message: the thread being the one the pane's Codex resumed
// (`codex resume <id>`) or the log it has open. Looked for only while such
// a pane is there, at most every codexTitleEvery; what is found stands in
// for what was.

const (
	codexTitleEvery = 2 * time.Minute
	codexTitleSoon  = 2 * time.Second
	codexNameRunes  = 80
)

func isCodexSpinnerRune(r rune) bool {
	return (r >= 0x2800 && r <= 0x28ff) || strings.ContainsRune("·✢✳✶✻✽*◐◑◒◓○●◌", r)
}

// canonicalSpinnerRune is the single placeholder rune that leading spinner
// animation frames normalize to when diffing summaries for push notifications.
// Presence vs absence of a leading spinner prefix is preserved so busy->idle
// prefix disappearance still notifies immediately.
const canonicalSpinnerRune = '⠋'

// normalizeSpinnerTitle replaces a single leading spinner animation rune
// (after optional leading whitespace) with canonicalSpinnerRune only when it
// is followed by whitespace or the end of the string. Consecutive symbol
// prefixes such as "** 项目" or glued words like "*foo" are left untouched so
// real renames still trigger notifications.
func normalizeSpinnerTitle(s string) string {
	if s == "" {
		return ""
	}
	i := 0
	for i < len(s) {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsSpace(r) {
			break
		}
		i += sz
	}
	if i >= len(s) {
		return s
	}
	r, sz := utf8.DecodeRuneInString(s[i:])
	if !isCodexSpinnerRune(r) {
		return s
	}
	j := i + sz
	if j < len(s) {
		next, _ := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsSpace(next) {
			return s
		}
	}
	return s[:i] + string(canonicalSpinnerRune) + s[j:]
}

// semanticWorkspaces returns a deep copy of workspaces with leading spinner
// animation frames normalized on workspace/tab/pane title fields. The input
// slice and its nested Agents slices are never mutated.
func semanticWorkspaces(ws []herdrWorkspace) []herdrWorkspace {
	if ws == nil {
		return nil
	}
	out := make([]herdrWorkspace, len(ws))
	for i, w := range ws {
		w.Label = normalizeSpinnerTitle(w.Label)
		if w.Agents != nil {
			agents := make([]herdrAgent, len(w.Agents))
			for j, a := range w.Agents {
				a.Title = normalizeSpinnerTitle(a.Title)
				a.TabLabel = normalizeSpinnerTitle(a.TabLabel)
				a.Label = normalizeSpinnerTitle(a.Label)
				agents[j] = a
			}
			w.Agents = agents
		}
		out[i] = w
	}
	return out
}

func semanticHerdrSummary(sum herdrSummary) herdrSummary {
	sum.ScanSeq = 0
	sum.FGInputSeq = 0
	sum.Workspaces = semanticWorkspaces(sum.Workspaces)
	return sum
}

func semanticTmuxSummary(sum tmuxSummary) tmuxSummary {
	sum.ScanSeq = 0
	sum.FGInputSeq = 0
	sum.Workspaces = semanticWorkspaces(sum.Workspaces)
	return sum
}

// isCodexStatusSegment reports whether seg (a leading " | "-delimited item of
// a Codex terminal title) is a Codex 0.177 status segment: exactly
// "[ ! ] Action Required" or "[ . ] Action Required", or only spinner frames.
func isCodexStatusSegment(seg string) bool {
	s := strings.TrimSpace(seg)
	if s == "" {
		return false
	}
	if seg == "[ ! ] Action Required" || seg == "[ . ] Action Required" {
		return true
	}
	for _, r := range s {
		if !unicode.IsSpace(r) && !isCodexSpinnerRune(r) {
			return false
		}
	}
	return true
}

// codexTitleParts reads a Codex pane's terminal title (agent: herdr's
// name for its program): the thread's name in it, or none and bare — it
// names only where the agent runs (or nothing). Not a Codex's: none, not
// bare.
func codexTitleParts(agent, title, cwd string) (thread string, bare bool) {
	if !isCodexAgent(agent) {
		return "", false
	}
	t := title
	stripped := false
	if head, rest, ok := strings.Cut(t, " | "); ok {
		if isCodexStatusSegment(head) {
			t = rest
			stripped = true
		}
	} else if isCodexStatusSegment(t) {
		t = ""
		stripped = true
	}
	if !stripped {
		t = strings.TrimLeftFunc(t, func(r rune) bool {
			return unicode.IsSpace(r) || isCodexSpinnerRune(r) // (a spinner Codex may put before it)
		})
	}
	t = strings.TrimSpace(t)
	project := ""
	if p := strings.TrimRight(cwd, "/"); p != "" && !homeDir.MatchString(p) {
		project = path.Base(p)
	}
	isProject := func(s string) bool {
		if project == "" || s == "" {
			return false
		}
		if s == project {
			return true
		}
		// (Codex cuts a long one short: "Acme-Agent-Platform-...".)
		for _, cut := range []string{"...", "…"} {
			if head, ok := strings.CutSuffix(s, cut); ok && head != "" && strings.HasPrefix(project, head) {
				return true
			}
		}
		return false
	}
	if t == "" || isProject(t) {
		return "", true
	}
	if i := strings.LastIndex(t, " | "); i > 0 && isProject(strings.TrimSpace(t[i+3:])) {
		if name := strings.TrimSpace(t[:i]); name != "" {
			hasWord := false
			for _, r := range name {
				if unicode.IsLetter(r) {
					hasWord = true
					break
				}
			}
			if hasWord && convo.IsFollowUpPrompt(name) {
				// Terse conversational follow-up (e.g. "做吧 | project") should
				// not stand in as thread title; look up real title instead.
				return "", true
			}
			return name, false
		}
		return "", true
	}
	low := strings.ToLower(t)
	if low == "codex" || low == "codex cli" {
		return "", true
	}
	if strings.HasPrefix(low, "codex · ") || strings.HasPrefix(low, "codex - ") || strings.HasPrefix(low, "codex | ") {
		if cleaned, isBare := convo.CleanTerminalAgentTitle(agent, t); isBare {
			return "", true
		} else if cleaned != "" {
			return cleaned, false
		}
	}
	return "", false
}

var homeDir = regexp.MustCompile(`^(?:/home/[^/]+|/Users/[^/]+|/root)$`)

func isClaudeAgent(agent string) bool { return strings.Contains(strings.ToLower(agent), "claude") }

func isCodexAgent(agent string) bool { return strings.Contains(strings.ToLower(agent), "codex") }

// isOpenCodeAgent: herdr says the pane runs OpenCode (as the page tells it: agents.ts isOpenCode).
func isOpenCodeAgent(agent string) bool { return strings.Contains(strings.ToLower(agent), "opencode") }

func isDevinAgent(agent string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(agent)), "devin")
}

func isAgyAgent(agent string) bool {
	a := strings.ToLower(strings.TrimSpace(agent))
	return a == "agy" || strings.Contains(a, "antigravity")
}

// codexName: the name a thread is shown by, of what Codex's database has
// of it — its explicit name, else its title, else its first message: cleaned
// of image placeholders, upload paths, and terse follow-ups ("做吧"), cut
// short. "" where none has any.
func codexName(name, title, first string) string {
	if c := cleanCodexName(name); c != "" && !convo.IsGenericGeneratedTitle(c) {
		return c
	}
	for _, s := range []string{title, first} {
		if c := cleanCodexPromptName(s); c != "" {
			return c
		}
	}
	return ""
}

var codexPlaceholder = regexp.MustCompile(`\[(?:Image #\d+|external [^\]\n]{0,80}|Pasted text[^\]\n]{0,40})\]`)

func cleanCodexName(s string) string {
	s = codexPlaceholder.ReplaceAllString(s, " ")
	s = reUploadPath.ReplaceAllString(s, " ")
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.FieldsFunc(line, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > codexNameRunes {
			r := []rune(line)
			line = strings.TrimSpace(string(r[:codexNameRunes-1])) + "…"
		}
		return line
	}
	return ""
}

func cleanCodexPromptName(s string) string {
	s = codexPlaceholder.ReplaceAllString(s, " ")
	s = reUploadPath.ReplaceAllString(s, " ")
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.FieldsFunc(line, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
		if line == "" {
			continue
		}
		cleaned := convo.CleanPromptTitle(line)
		if cleaned == "" || convo.IsGenericGeneratedTitle(cleaned) {
			continue
		}
		// Keep original punctuation on the cleaned line when CleanPromptTitle
		// accepted it (preserves e.g. trailing "。"), while ensuring upload
		// paths and handoff envelopes are still unwrapped.
		out := line
		if len(cleaned) < len(line) && !strings.HasPrefix(line, cleaned) {
			out = cleaned
		}
		if utf8.RuneCountInString(out) > codexNameRunes {
			r := []rune(out)
			out = strings.TrimSpace(string(r[:codexNameRunes-1])) + "…"
		}
		return out
	}
	return ""
}

// codexTitler finds, for a herdr server's Codex panes whose title is bare,
// their thread's name (see above).
type codexTitler struct {
	mu    sync.Mutex
	want  map[string]bool   // panes whose title is bare, as the last summary had them
	found map[string]string // pane → its thread's name, as last found
	soon  bool              // one wanted since the last look
	wake  chan struct{}
	poke  func()
	scan  func(ctx context.Context) (map[string]string, error)
	every time.Duration
}

func newCodexTitler(scan func(context.Context) (map[string]string, error)) *codexTitler {
	return &codexTitler{want: map[string]bool{}, found: map[string]string{}, wake: make(chan struct{}, 1), scan: scan, every: codexTitleEvery}
}

func (c *codexTitler) setPoke(f func()) {
	c.mu.Lock()
	c.poke = f
	c.mu.Unlock()
}

// track takes the panes to look for from a summary (all of them: the rest
// are not looked for, and what was found of them is let go).
func (c *codexTitler) track(sum *herdrSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	want := map[string]bool{}
	for _, w := range sum.Workspaces {
		for _, a := range w.Agents {
			if a.BareTitle && isCodexAgent(a.Agent) {
				want[a.PaneID] = true
				if !c.want[a.PaneID] {
					c.soon = true
				}
			}
		}
	}
	for p := range c.found {
		if !want[p] {
			delete(c.found, p)
		}
	}
	c.want = want
	if c.soon {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// titleOf returns the cached Codex thread title for pane, or "".
func (c *codexTitler) titleOf(pane string) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.found[pane]
}

// decorate gives each Codex pane whose title is bare its thread's name,
// where it was found.
func (c *codexTitler) decorate(sum *herdrSummary) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range sum.Workspaces {
		for j := range sum.Workspaces[i].Agents {
			a := &sum.Workspaces[i].Agents[j]
			if a.BareTitle && isCodexAgent(a.Agent) && a.ThreadTitle == "" {
				a.ThreadTitle = c.found[a.PaneID]
			}
		}
	}
}

// run looks when due, until ctx ends: soon after a pane comes to be
// wanted, then every c.every while any is.
func (c *codexTitler) run(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var last time.Time
	for {
		c.mu.Lock()
		wait := time.Hour
		if len(c.want) > 0 {
			wait = max(0, time.Until(last.Add(c.every)))
			if c.soon {
				wait = min(wait, max(0, time.Until(last.Add(codexTitleSoon))))
			}
		}
		c.mu.Unlock()
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			continue
		case <-timer.C:
		}
		c.mu.Lock()
		due := len(c.want) > 0
		c.soon = false
		c.mu.Unlock()
		if !due {
			continue
		}
		last = time.Now()
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		got, err := c.scan(sctx)
		cancel()
		if err != nil {
			continue // (what was found stands; looked for again in its time)
		}
		c.mu.Lock()
		changed := false
		for p := range c.want {
			if got[p] != c.found[p] {
				changed = true
				if got[p] == "" {
					delete(c.found, p)
				} else {
					c.found[p] = got[p]
				}
			}
		}
		poke := c.poke
		c.mu.Unlock()
		if changed && poke != nil {
			poke()
		}
	}
}
