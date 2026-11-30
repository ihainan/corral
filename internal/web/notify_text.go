package web

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/ihainan/corral/internal/convo"
	"github.com/ihainan/corral/internal/herdr"
	"github.com/ihainan/corral/internal/store"
	"github.com/ihainan/corral/internal/term"
	asktext "github.com/ihainan/corral/web/src/terminal"
)

// alertKind classifies every agent notification into one unified action table.
type alertKind string

const (
	alertApprove      alertKind = "approve"
	alertQuestion     alertKind = "question"
	alertPlan         alertKind = "plan"
	alertConfirm      alertKind = "confirm"
	alertRelogin      alertKind = "relogin"
	alertWaiting      alertKind = "waiting"
	alertFailed       alertKind = "failed"
	alertDone         alertKind = "done"
	alertHandled      alertKind = "handled"
	alertSessionEnded alertKind = "session_ended"
)

type alertActionLabel struct {
	en, zh       string
	subEn, subZh string
}

// alertActions is the single source of truth for bilingual notification titles.
var alertActions = map[alertKind]alertActionLabel{
	alertApprove:      {en: "Approval needed", zh: "需要批准", subEn: "Sub-agent approval needed", subZh: "子智能体需要批准"},
	alertQuestion:     {en: "Question", zh: "需要回答", subEn: "Sub-agent question", subZh: "子智能体需要回答"},
	alertPlan:         {en: "Plan to approve", zh: "计划待批准", subEn: "Sub-agent plan to approve", subZh: "子智能体计划待批准"},
	alertConfirm:      {en: "Confirm needed", zh: "需要确认", subEn: "Sub-agent confirm needed", subZh: "子智能体需要确认"},
	alertRelogin:      {en: "Sign-in needed", zh: "需要重新登录", subEn: "Sub-agent sign-in needed", subZh: "子智能体需要重新登录"},
	alertWaiting:      {en: "Waiting for you", zh: "等你回复", subEn: "Sub-agent waiting for you", subZh: "子智能体等你回复"},
	alertFailed:       {en: "Stopped with an error", zh: "出错停止", subEn: "Sub-agent stopped with an error", subZh: "子智能体出错停止"},
	alertDone:         {en: "Done", zh: "已完成", subEn: "Sub-agent done", subZh: "子智能体已完成"},
	alertHandled:      {en: "Handled", zh: "已处理", subEn: "Sub-agent handled", subZh: "子智能体已处理"},
	alertSessionEnded: {en: "Session ended", zh: "会话已结束", subEn: "Session ended", subZh: "会话已结束"},
}

const (
	alertTitleMaxZh  = 30  // keep Chinese titles readable on phone lock screens
	alertTaskMaxEn   = 40  // max English task name length
	alertReasonMax   = 100 // max length for body line 1 (reason / question)
	alertParentMaxZh = 20  // max parent task name length in context line
	alertParentMaxEn = 30
)

// clipWords shortens s to at most maxRunes runes with a trailing ellipsis,
// avoiding cutting inside the middle of an ASCII word when a nearby boundary
// exists.
func clipWords(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	cut := maxRunes - 1
	// If we landed in the middle of an ASCII word, back up to the preceding
	// whitespace/separator within the last third so we don't split a word in half.
	if isASCIIWordRune(r[cut-1]) && isASCIIWordRune(r[cut]) {
		minCut := max(1, cut-(maxRunes/3))
		for i := cut - 1; i >= minCut; i-- {
			if unicode.IsSpace(r[i]) || strings.ContainsRune(",;:/|-·()[]{}", r[i]) {
				cut = i
				break
			}
		}
	}
	head := strings.TrimRightFunc(string(r[:cut]), func(ch rune) bool {
		return unicode.IsSpace(ch) || strings.ContainsRune(",;:-", ch)
	})
	if head == "" {
		head = strings.TrimSpace(string(r[:maxRunes-1]))
	}
	return head + "…"
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '\''
}

// alertText formats a notification's bilingual title and two-line body from the
// unified action table. Body line 1 is the sanitized reason/question; line 2 is
// the context (agent · host · project, or parent attribution for subagents).
// Every outgoing text component (task name, parent name, context line, reason,
// and final assembled strings) is passed through maskSecrets so credentials can
// never leak onto a lock screen.
func alertText(kind alertKind, subagent bool, taskEn, taskZh, reasonEn, reasonZh, ctxEn, ctxZh string) (titleEn, titleZh, bodyEn, bodyZh string) {
	act, ok := alertActions[kind]
	if !ok {
		act = alertActions[alertWaiting]
	}
	actEn, actZh := act.en, act.zh
	if subagent {
		actEn, actZh = act.subEn, act.subZh
	}
	// Mask secrets BEFORE clipping so a long token is never half-truncated into
	// a shorter stub that could evade tokenLike detection.
	taskEn = strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(taskEn), " ")))
	taskZh = strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(taskZh), " ")))
	if taskEn != "" {
		titleEn = actEn + ": " + clipWords(taskEn, alertTaskMaxEn)
	} else {
		titleEn = actEn
	}
	if taskZh != "" {
		budget := alertTitleMaxZh - len([]rune(actZh)) - 1
		if budget < 12 {
			budget = 12
		}
		titleZh = actZh + "：" + clipWords(taskZh, budget)
	} else {
		titleZh = actZh
	}
	cleanLine := func(s string) string {
		s = strings.Join(strings.Fields(s), " ")
		if s == "" {
			return ""
		}
		return clipWords(maskSecrets(s), alertReasonMax)
	}
	rEn := cleanLine(reasonEn)
	rZh := cleanLine(reasonZh)
	cEn := strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(ctxEn), " ")))
	cZh := strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(ctxZh), " ")))
	bodyEn = maskSecrets(joinAlertBody(rEn, cEn))
	bodyZh = maskSecrets(joinAlertBody(rZh, cZh))
	titleEn = maskSecrets(titleEn)
	titleZh = maskSecrets(titleZh)
	return titleEn, titleZh, bodyEn, bodyZh
}

func joinAlertBody(reason, ctx string) string {
	switch {
	case reason != "" && ctx != "":
		return reason + "\n" + ctx
	case reason != "":
		return reason
	default:
		return ctx
	}
}

// alertWho computes a pane's task name (in English/Chinese) and second-line
// context string according to the design priority:
//  1. pane rename (Label)
//  2. existing in-memory conversation title (convos.peek parser.Title, Codex thread title, Agy title)
//  3. workspace name (when not "~")
//  4. "<program> · <dir>" (or "<program>" when in home dir / unknown cwd)
//
// No extra SSH reads are performed.
func (s *Server) alertWho(sess *term.Session, h *store.Host, tr herdr.Transition, parentPane string) (taskEn, taskZh, ctxEn, ctxZh string) {
	taskEn, taskZh = s.paneTaskName(sess.ID, tr.Pane, tr.Workspace)
	hostName := ""
	if h != nil {
		hostName = strings.TrimSpace(h.Name)
	}
	if hostName == "" && sess != nil {
		hostName = strings.TrimSpace(sess.HostName)
	}
	prog, progZh := agentProgram(tr.Pane.Agent)
	if parentPane != "" {
		parentEn, parentZh := s.parentTaskName(sess.ID, parentPane)
		ctxEn, ctxZh = subagentContextLine(parentEn, parentZh, prog, progZh, hostName)
		return taskEn, taskZh, ctxEn, ctxZh
	}
	ctxEn, ctxZh = alertContextLine(prog, progZh, hostName, tr.Workspace, taskEn, taskZh)
	return taskEn, taskZh, ctxEn, ctxZh
}

func (s *Server) paneTaskName(sessionID string, pane herdr.Pane, workspace string) (string, string) {
	if lbl := strings.TrimSpace(pane.Label); lbl != "" {
		return lbl, lbl
	}
	if title := s.existingConvoTitle(sessionID, pane); title != "" {
		return title, title
	}
	if ws := strings.TrimSpace(workspace); ws != "" && ws != "~" {
		return ws, ws
	}
	prog, progZh := agentProgram(pane.Agent)
	if dir := cwdDirName(pane.Cwd); dir != "" {
		return prog + " · " + dir, progZh + " · " + dir
	}
	return prog, progZh
}

// existingConvoTitle returns an already-known conversation title for pane from
// in-memory state (never issuing SSH reads).
func (s *Server) existingConvoTitle(sessionID string, pane herdr.Pane) string {
	if s != nil {
		if st := s.convos.peek(sessionID + "\x00" + pane.ID); st != nil {
			st.mu.Lock()
			var title, sid, reason string
			if st.parser != nil {
				title = strings.TrimSpace(st.parser.Title())
			}
			sid, reason = st.sid, st.reason
			st.mu.Unlock()
			if title != "" && reason == "" {
				// Avoid showing a previous conversation's title if herdr already
				// reports a different session UUID in this pane.
				if paneSID := agentSession(pane); paneSID == "" || sid == "" || strings.EqualFold(paneSID, sid) || strings.Contains(strings.ToLower(paneSID), strings.ToLower(sid)) {
					return title
				}
			}
		}
	}
	if isCodexAgent(pane.Agent) {
		if !codexTitleWaits(pane.Title) {
			if thread, _ := codexTitleParts(pane.Agent, pane.Title, pane.Cwd); thread != "" {
				return thread
			}
		}
		if s != nil {
			if t := strings.TrimSpace(s.herdrSocks.codexTitleOf(sessionID, pane.ID)); t != "" {
				return t
			}
		}
	}
	if isAgyAgent(pane.Agent) && s != nil {
		if t := strings.TrimSpace(s.herdrSocks.agyTitleOf(sessionID, pane.ID)); t != "" {
			return t
		}
	}
	return ""
}

func (s *Server) parentTaskName(sessionID, parentPane string) (string, string) {
	if s == nil || parentPane == "" {
		return "", ""
	}
	snap, ok := s.herdrSocks.snapshotOf(sessionID)
	if !ok || snap == nil {
		return "", ""
	}
	wsLabel := map[string]string{}
	for _, w := range snap.Workspaces {
		wsLabel[w.ID] = w.Label
	}
	paneLabel := map[string]string{}
	for _, p := range snap.Panes {
		if p.Label != "" {
			paneLabel[p.ID] = p.Label
		}
	}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == parentPane {
				if p.Label == "" {
					p.Label = paneLabel[p.ID]
				}
				return s.paneTaskName(sessionID, p, wsLabel[p.WorkspaceID])
			}
		}
	}
	return "", ""
}

func cwdDirName(cwd string) string {
	p := strings.TrimRight(strings.TrimSpace(cwd), "/")
	if p == "" || homeDir.MatchString(p) {
		return ""
	}
	return path.Base(p)
}

func alertContextLine(prog, progZh, host, workspace, taskEn, taskZh string) (string, string) {
	ws := strings.TrimSpace(workspace)
	if ws == "~" {
		ws = ""
	}
	build := func(p, task string) string {
		var parts []string
		if p != "" {
			parts = append(parts, p)
		}
		if host != "" {
			parts = append(parts, host)
		}
		if ws != "" && ws != task {
			parts = append(parts, ws)
		}
		return strings.Join(parts, " · ")
	}
	return build(prog, taskEn), build(progZh, taskZh)
}

func subagentContextLine(parentEn, parentZh, prog, progZh, host string) (string, string) {
	var enParts, zhParts []string
	parentEn = strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(parentEn), " ")))
	parentZh = strings.TrimSpace(maskSecrets(strings.Join(strings.Fields(parentZh), " ")))
	if parentEn != "" {
		enParts = append(enParts, "Started by '"+clipWords(parentEn, alertParentMaxEn)+"'")
	}
	if parentZh != "" {
		zhParts = append(zhParts, "由「"+clipWords(parentZh, alertParentMaxZh)+"」派出")
	}
	if prog != "" {
		enParts = append(enParts, prog)
	}
	if progZh != "" {
		zhParts = append(zhParts, progZh)
	}
	if host != "" {
		host = maskSecrets(host)
		enParts = append(enParts, host)
		zhParts = append(zhParts, host)
	}
	return strings.Join(enParts, " · "), strings.Join(zhParts, " · ")
}

// Shared askTextData.json translation table --------------------------------

type askTextRule struct {
	re *regexp.Regexp
	zh string
}

var (
	askChoiceRules   []askTextRule
	askQuestionRules []askTextRule
)

func init() {
	var raw struct {
		Choices   []struct{ Pattern, Zh string } `json:"choices"`
		Questions []struct{ Pattern, Zh string } `json:"questions"`
	}
	if err := json.Unmarshal(asktext.Data, &raw); err != nil {
		panic("invalid askTextData.json: " + err.Error())
	}
	compile := func(in []struct{ Pattern, Zh string }) []askTextRule {
		out := make([]askTextRule, 0, len(in))
		for _, r := range in {
			out = append(out, askTextRule{
				re: regexp.MustCompile("(?i)" + r.Pattern),
				zh: r.Zh,
			})
		}
		return out
	}
	askChoiceRules = compile(raw.Choices)
	askQuestionRules = compile(raw.Questions)
}

var askPlaceholderRe = regexp.MustCompile(`\$(\d+)`)

func applyAskRules(rules []askTextRule, s string) (string, bool) {
	trimmed := strings.TrimSpace(s)
	for _, r := range rules {
		if m := r.re.FindStringSubmatch(trimmed); m != nil {
			out := askPlaceholderRe.ReplaceAllStringFunc(r.zh, func(ph string) string {
				idx, err := strconv.Atoi(ph[1:])
				if err != nil || idx < 0 || idx >= len(m) {
					return ""
				}
				return m[idx]
			})
			return out, true
		}
	}
	return s, false
}

func translateChoiceZh(label string) string {
	out, _ := applyAskRules(askChoiceRules, label)
	return out
}

func translateQuestionZh(q string) string {
	out, _ := applyAskRules(askQuestionRules, q)
	return out
}

// Wait classification & screen parsing ------------------------------------

type waitKind string

const (
	waitKindApprove  waitKind = "approve"
	waitKindQuestion waitKind = "question"
	waitKindPlan     waitKind = "plan"
	waitKindConfirm  waitKind = "confirm"
	waitKindRelogin  waitKind = "relogin"
	waitKindUnknown  waitKind = "unknown"
)

func (k waitKind) alertKind() alertKind {
	switch k {
	case waitKindApprove:
		return alertApprove
	case waitKindQuestion:
		return alertQuestion
	case waitKindPlan:
		return alertPlan
	case waitKindConfirm:
		return alertConfirm
	case waitKindRelogin:
		return alertRelogin
	default:
		return alertWaiting
	}
}

type waitAsk struct {
	kind        waitKind
	question    string       // concise English summary / screen question
	questionZh  string       // concise Chinese summary / translated question
	command     string       // extracted command line(s) for command approvals (unclipped for truncation check)
	menu        []waitChoice // choices when asking with a numbered menu
	complete    bool         // the displayed summary is unclipped and shows the whole prompt: buttons may answer it
	truncated   bool         // true when command or question was truncated for display
	rawQuestion string       // unformatted question text (used to verify log-vs-screen match)
	logOptions  []string     // option labels from AskUserQuestion log (used to verify log-vs-screen match)
}

func (w waitAsk) reasonFor(agent string) (en, zh string) {
	prog, progZh := agentProgram(agent)
	if w.kind == waitKindApprove && w.command != "" {
		cmd := maskSecrets(w.command)
		return prog + " wants to run: " + cmd, progZh + " 要运行命令：" + cmd
	}
	if w.kind == waitKindUnknown || (w.question == "" && w.questionZh == "") {
		return prog + " stopped for your input (no question found on screen)",
			progZh + " 停下来等你输入（没有读到具体问题）"
	}
	en = w.question
	zh = w.questionZh
	if zh == "" {
		zh = en
	}
	if en == "" {
		en = zh
	}
	return en, zh
}

var (
	// Menu lines: numbered choices with optional cursor and optional AskUserQuestion checkbox.
	waitMenuLine = regexp.MustCompile(`^[\s│|]*([❯›>▶→●◉])?\s*([1-9])[.)]\s+(?:\[[ ✔✓xX]\]\s+)?(\S.*?)\s*[│|]?\s*$`)
	waitBorder   = regexp.MustCompile(`^[\s│|╭╮╰╯─━╌┌┐└┘]*$`)
	waitRuleLine = regexp.MustCompile(`^\s*[╭┌]?[─━╌]{3,}[╮┐]?\s*$`)

	// Exact whole-line key-hint patterns matching real Claude Code, Codex, and
	// Antigravity CLI footers (never matching ordinary prose/questions containing
	// common words like "select" or "queue").
	waitKeyHint = regexp.MustCompile(`(?i)^(?:` +
		`(?:press\s+)?esc(?:\s+to\s+\S.*|\s+or\s+\S.*)?|` +
		`(?:press\s+)?enter\s+to\s+(?:confirm|select|submit|continue|send|accept)\b.*|` +
		`(?:press\s+)?tab\s+to\s+(?:queue|amend|switch|cycle|navigate|complete|edit)\b.*|` +
		`shift\+tab\s+to\s+\S.*|` +
		`ctrl\+[a-z](?:\s+to\s+\S.*)?|` +
		`(?:↑/?↓|↑↓|←/?→|←→)\s+to\s+(?:navigate|select|switch|move)\b.*|` +
		`\?\s+for\s+shortcuts\b.*|` +
		`notes:\s+press\s+n\b.*` +
		`)$`)

	// Status bar patterns across Antigravity CLI, Claude Code, and Codex.
	statusEffortChip   = regexp.MustCompile(`(?i)(?:^|\s|·)\s*(?:low|medium|high|xhigh|max)\s*(?:·|$)`)
	statusEffortDot    = regexp.MustCompile(`(?i)·\s*(?:low|medium|high|xhigh|max)\b`)
	statusContextLeft  = regexp.MustCompile(`(?i)\b\d+%\s*(?:context\s+)?left\b|\bcontext\s+left\b`)
	statusClaudeBar    = regexp.MustCompile(`(?i)(?:bypass permissions|accept edits on|plan mode on|shift\+tab to cycle|background task.*view|thinking (?:on|off)|auto mode\b)`)
	statusCodexBar     = regexp.MustCompile(`(?i)(?:gpt-\S+|codex|o[1-9]\S*)\s+.*·.*(?:left|~/|/)|^tab to queue\b|ask codex to do`)
	statusAgyBar       = regexp.MustCompile(`(?i)(?:\?\s*for shortcuts|esc to cancel|\d+\s+task\(s\)|/tasks\b|(?:auto|plan|accept-edits)\s+·)`)
	statusEmptyPrompt  = regexp.MustCompile(`^[\s│|]*[❯›>]\s*(?:Try\s+"[^"]*"|Ask\s+Codex.*|Type\s+a\s+message.*|Message\s+.*)?$`)
	statusTokenFooter  = regexp.MustCompile(`(?i)(?:^|\s)[↑↓]\s*[\d.,]+k?\s*tokens\b`)
	askTabHeaderLine   = regexp.MustCompile(`^\s*(?:←\s+)?(?:[☐☒☑]\s+\S.*?\s*)+(?:\s*[✔✓]\s*Submit(?:\s+→)?)?\s*$`)
	askScrollNoteLine  = regexp.MustCompile(`^\s*[↑↓]\s+\d+\s+more\s+lines?\s*$`)
	askCommandHeaderRe = regexp.MustCompile(`(?i)^(?:bash command|shell command|run command|command|execute command)$`)
	askEditHeaderRe    = regexp.MustCompile(`(?i)^(?:edit file|write file|create file|update file|modify file)$`)

	// Classification regexes.
	// Relogin matches only explicit agent authentication/sign-in prompts, never
	// bare "login" in file paths (e.g. src/login.ts) or shell commands (cat login.log).
	reReloginText = regexp.MustCompile(`(?i)(?:^|\s)(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|required|expired)|log\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|again|required)|re-?authenticate(?:\s+to\s+continue)?|your\s+session\s+has\s+expired|session\s+expired|authentication\s+(?:expired|required|failed)|invalid\s+api\s+key|oauth\s+token\s+(?:expired|revoked)|select\s+(?:a\s+)?login\s+method|choose\s+(?:a\s+)?login\s+method)\b|请重新登录|需要重新登录|登录已失效|会话已过期`)
	reConfirmText = regexp.MustCompile(`(?i)\btrust (?:this folder|the contents|the files|this project|this workspace)\b|信任此文件夹|信任这个项目`)
	rePlanText    = regexp.MustCompile(`(?i)\b(?:implement this plan|ready to code|approve (?:this |the )?plan|exit plan mode|manually approve edits|use auto mode|tell claude what to change)\b|批准.*计划|执行.*计划`)
	reApproveText = regexp.MustCompile(`(?i)\b(?:do you want to proceed|would you like to proceed|would you like to run|run this command|allow command|would you like to make|do you want to make this edit|do you want to create|do you want to make these changes|do you want to allow|bash command|shell command|edit file|write file|webfetch|web search|mcp tool|permission)\b`)
	reApproveOpt  = regexp.MustCompile(`(?i)^(?:yes,? proceed|yes,? run command|yes,? and don['’]t ask again|yes,? and always allow|yes,? allow all edits|yes,? and switch to|no,? and tell (?:claude|codex) what to do differently|no,? cancel)\b`)
	reCmdPrompt   = regexp.MustCompile(`(?i)\b(?:run (?:the following |this )?command|allow command|bash command|shell command|run command|execute command)\b`)
	reReviewLine  = regexp.MustCompile(`(?i)^review your answers$`)
)

// isHintOrStatus reports whether l is a blank line, border, key hint, empty
// prompt, or an agent status bar (Antigravity, Claude Code, Codex).
func isHintOrStatus(agent, l string) bool {
	trimmed := strings.TrimSpace(l)
	if trimmed == "" || waitBorder.MatchString(l) || waitRuleLine.MatchString(l) || agyRule.MatchString(l) {
		return true
	}
	if statusEmptyPrompt.MatchString(l) {
		return true
	}
	if askScrollNoteLine.MatchString(trimmed) {
		return true
	}
	// Never treat a line ending with '?' or '？' as a key hint or status bar.
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	if waitKeyHint.MatchString(trimmed) {
		return true
	}
	if statusContextLeft.MatchString(trimmed) || statusTokenFooter.MatchString(trimmed) {
		return true
	}
	// Agent-specific and cross-agent status bars (even when agent is "" in unit tests).
	if statusAgyBar.MatchString(trimmed) || agyModeRe.MatchString(trimmed) || agyStatusTaskRe.MatchString(strings.ToLower(trimmed)) {
		return true
	}
	if statusEffortDot.MatchString(trimmed) {
		// e.g. "Gemini 4 Neon · high", "auto · Gemini 4 Neon · high", "o3 · medium"
		if len([]rune(trimmed)) <= 80 {
			return true
		}
	}
	if statusClaudeBar.MatchString(trimmed) || statusCodexBar.MatchString(trimmed) {
		return true
	}
	if isAgyAgent(agent) && statusEffortChip.MatchString(trimmed) && strings.Contains(trimmed, "·") {
		return true
	}
	return false
}

// isHint keeps backward-compatible name for hint/border checks.
func isHint(l string) bool {
	return isHintOrStatus("", l)
}

// waitQuestion parses a pane screen without knowing the agent type.
func waitQuestion(text string) waitAsk {
	return waitQuestionFor("", text)
}

// waitQuestionFor finds what a waiting agent asks on its screen, stripping
// agent-specific status bars and never falling back to echoing arbitrary screen
// lines.
func waitQuestionFor(agent, text string) waitAsk {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(text), "")
	lines := strings.Split(plain, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return waitAsk{kind: waitKindUnknown}
	}

	// Scan from the bottom past trailing blank/border/hint/status-bar lines to
	// find a numbered selection menu.
	end := len(lines)
	for end > 0 && !waitMenuLine.MatchString(lines[end-1]) && isHintOrStatus(agent, lines[end-1]) && len(lines)-end < 8 {
		end--
	}

	var menu []waitChoice
	marked, start := 0, end
	for i := end - 1; i >= 0; i-- {
		m := waitMenuLine.FindStringSubmatch(lines[i])
		if m == nil {
			// Skip indented description lines under a choice only? No, keep the
			// contiguous menu invariant to avoid false positives on scrollback lists.
			break
		}
		menu = append([]waitChoice{{key: m[2], label: m[3]}}, menu...)
		if m[1] != "" {
			marked++
		}
		start = i
	}
	inOrder := true
	for i, c := range menu {
		inOrder = inOrder && c.key == strconv.Itoa(i+1)
	}
	trimmed := func(i int) string { return strings.Trim(lines[i], " \t│|╭╮╰╯─━╌┌┐└┘") }

	if len(menu) < 2 || !inOrder || marked != 1 {
		// No selectable menu: do NOT echo the last 3 lines. Strip input box /
		// status bars and only accept a trailing genuine question sentence.
		return fallbackQuestionOnly(agent, lines)
	}

	var q []string
	top := false
	for i := start - 1; i >= 0 && start-i <= waitAboveMax; i-- {
		if waitRuleLine.MatchString(lines[i]) || agyRule.MatchString(lines[i]) {
			top = true
			break
		}
		l := trimmed(i)
		if l == "" || askTabHeaderLine.MatchString(l) || askScrollNoteLine.MatchString(l) || isHintOrStatus(agent, l) {
			continue
		}
		q = append([]string{l}, q...)
	}
	if !top {
		if len(q) > 3 {
			q = q[len(q)-3:]
		}
	}

	kind := classifyWait(q, menu)
	cmd := ""
	if kind == waitKindApprove {
		cmd = extractApprovalCommand(q)
	}
	qEn, qZh := formatWaitLines(kind, q, menu)
	w := waitAsk{
		kind:        kind,
		question:    qEn,
		questionZh:  qZh,
		command:     cmd,
		menu:        menu,
		rawQuestion: strings.Join(q, " "),
	}
	// Evaluate completeness against the ACTUAL line shown to the user (after
	// secret masking and alertReasonMax cap): if any part of the command or
	// question would be clipped, buttons must NOT be attached.
	rEn, rZh := w.reasonFor(agent)
	fullEn := strings.Join(strings.Fields(maskSecrets(rEn)), " ")
	fullZh := strings.Join(strings.Fields(maskSecrets(rZh)), " ")
	truncated := len([]rune(fullEn)) > alertReasonMax || len([]rune(fullZh)) > alertReasonMax
	w.truncated = truncated
	w.complete = top && len(q) > 0 && !truncated
	w.question = clipWords(qEn, alertReasonMax)
	w.questionZh = clipWords(qZh, alertReasonMax)
	if cmd != "" {
		w.command = clipWords(cmd, alertReasonMax)
	}
	return w
}

// fallbackQuestionOnly handles screens with no numbered menu: strips agy's
// input box (via agyBoxBounds) and agent status bars, then checks ONLY the last
// remaining non-empty line for a clear question ending with '?' or '？'.
func fallbackQuestionOnly(agent string, lines []string) waitAsk {
	work := lines
	// Antigravity CLI (or any screen with agy's framed input box + status bar):
	// reuse agyBoxBounds so the input box and status bar below it are excluded.
	if top, _, ok := agyBoxBounds(work); ok {
		work = work[:top]
	}
	// Strip trailing status bars, borders, hints, and empty prompts.
	end := len(work)
	for end > 0 && isHintOrStatus(agent, work[end-1]) {
		end--
	}
	if end == 0 {
		return waitAsk{kind: waitKindUnknown}
	}
	last := strings.Trim(work[end-1], " \t│|╭╮╰╯─━╌┌┐└┘")
	if last == "" || isHintOrStatus(agent, last) {
		return waitAsk{kind: waitKindUnknown}
	}
	// Only accept a line that clearly asks a question (ends with ? or ？ and is
	// not just a status/shortcut line like "? for shortcuts").
	if (strings.HasSuffix(last, "?") || strings.HasSuffix(last, "？")) && len([]rune(last)) >= 4 {
		kind := classifyWait([]string{last}, nil)
		if kind == waitKindUnknown {
			kind = waitKindQuestion
		}
		zh := translateQuestionZh(last)
		return waitAsk{
			kind:       kind,
			question:   clipWords(last, waitQuestionMax),
			questionZh: clipWords(zh, waitQuestionMax),
		}
	}
	return waitAsk{kind: waitKindUnknown}
}

func classifyWait(qLines []string, menu []waitChoice) waitKind {
	joined := strings.Join(qLines, " ")
	var optLabels []string
	for _, c := range menu {
		optLabels = append(optLabels, c.label)
	}
	allText := joined + " " + strings.Join(optLabels, " ")

	if reConfirmText.MatchString(allText) {
		return waitKindConfirm
	}
	if rePlanText.MatchString(allText) {
		return waitKindPlan
	}
	if reApproveText.MatchString(joined) {
		return waitKindApprove
	}
	for _, c := range menu {
		if reApproveOpt.MatchString(strings.TrimSpace(c.label)) {
			return waitKindApprove
		}
	}
	// Relogin matches only explicit agent auth/sign-in prompts in qLines, never
	// file paths, shell commands, or approval options.
	for _, l := range qLines {
		t := strings.TrimSpace(l)
		if t == "" || askCommandHeaderRe.MatchString(t) || askEditHeaderRe.MatchString(t) {
			continue
		}
		if reReloginText.MatchString(t) {
			return waitKindRelogin
		}
	}
	// Simple Yes/No menu with no question-like custom options is typically an approval.
	if len(menu) == 2 && strings.EqualFold(menu[0].label, "Yes") && strings.EqualFold(menu[1].label, "No") && len(qLines) > 0 {
		return waitKindApprove
	}
	if len(menu) >= 2 || len(qLines) > 0 {
		return waitKindQuestion
	}
	return waitKindUnknown
}

// extractApprovalCommand pulls the full command text from a command approval
// dialog (Claude Code "Bash command", Codex "Would you like to run the following
// command?", Antigravity "Run this command?"), joining wrapped command lines so
// a dangerous suffix on a later line is never silently dropped.
func extractApprovalCommand(qLines []string) string {
	joined := strings.Join(qLines, " ")
	if !reCmdPrompt.MatchString(joined) {
		return ""
	}
	var parts []string
	for _, l := range qLines {
		t := strings.TrimSpace(l)
		if t == "" || askCommandHeaderRe.MatchString(t) {
			continue
		}
		if _, isStdQ := applyAskRules(askQuestionRules, t); isStdQ {
			continue
		}
		if strings.HasSuffix(t, "?") || strings.HasSuffix(t, "？") {
			continue
		}
		if len(parts) == 0 {
			t = strings.TrimSpace(strings.TrimPrefix(t, "$ "))
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

func formatWaitLines(kind waitKind, qLines []string, menu []waitChoice) (en, zh string) {
	if len(qLines) == 0 {
		return "", ""
	}
	// Review page of AskUserQuestion: summarize cleanly.
	if reReviewLine.MatchString(strings.TrimSpace(qLines[0])) {
		return "Review your answers before submitting", "请确认并提交你的回答"
	}
	// If the last line is a standard question (e.g. "Do you want to make this edit to main.go?")
	// and preceding lines are just redundant headers ("Edit file", "main.go"), keep it concise.
	last := strings.TrimSpace(qLines[len(qLines)-1])
	if lastZh, matched := applyAskRules(askQuestionRules, last); matched {
		var extra []string
		for _, l := range qLines[:len(qLines)-1] {
			t := strings.TrimSpace(l)
			if t == "" || askCommandHeaderRe.MatchString(t) || askEditHeaderRe.MatchString(t) {
				continue
			}
			if strings.Contains(last, t) {
				continue
			}
			extra = append(extra, t)
		}
		if len(extra) == 0 {
			return last, lastZh
		}
		ctx := strings.Join(extra, " ")
		return ctx + ": " + last, ctx + "：" + lastZh
	}

	// General menu question (e.g. AskUserQuestion / Codex / Agy question).
	var enParts, zhParts []string
	for _, l := range qLines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		enParts = append(enParts, t)
		zhParts = append(zhParts, translateQuestionZh(t))
	}
	en = strings.Join(enParts, " ")
	zh = strings.Join(zhParts, " ")
	if kind == waitKindQuestion && len(menu) >= 2 {
		// Count selectable options (excluding free-text "Type something").
		nOpts := 0
		for _, c := range menu {
			if !strings.EqualFold(strings.TrimRight(strings.TrimSpace(c.label), "."), "Type something") {
				nOpts++
			}
		}
		if nOpts >= 2 && !strings.Contains(en, "options)") && !strings.Contains(zh, "个选项") {
			en = fmt.Sprintf("%s (%d options)", en, nOpts)
			zh = fmt.Sprintf("%s（%d 个选项）", zh, nOpts)
		}
	}
	return en, zh
}

// pendingLogAsk reads a pending AskUserQuestion or ExitPlanMode from the
// already-parsed in-memory conversation state (no SSH reads).
func (s *Server) pendingLogAsk(sessionID string, pane herdr.Pane) (waitAsk, bool) {
	if s == nil {
		return waitAsk{}, false
	}
	st := s.convos.peek(sessionID + "\x00" + pane.ID)
	if st == nil {
		return waitAsk{}, false
	}
	st.mu.Lock()
	var entries []convo.Entry
	if st.parser != nil && st.reason == "" {
		entries = st.parser.Since(0)
	}
	sid := st.sid
	st.mu.Unlock()
	if len(entries) == 0 {
		return waitAsk{}, false
	}
	if paneSID := agentSession(pane); paneSID != "" && sid != "" && !strings.EqualFold(paneSID, sid) && !strings.Contains(strings.ToLower(paneSID), strings.ToLower(sid)) {
		return waitAsk{}, false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if e.Gone {
			continue
		}
		if e.Role == convo.RoleUser {
			return waitAsk{}, false
		}
		if e.Role != convo.RoleAssistant {
			continue
		}
		for j := len(e.Parts) - 1; j >= 0; j-- {
			t := e.Parts[j].Tool
			if t == nil {
				continue
			}
			if t.Done {
				return waitAsk{}, false
			}
			switch t.Name {
			case "AskUserQuestion":
				if len(t.Asks) == 0 {
					return waitAsk{}, false
				}
				q := strings.TrimSpace(t.Asks[0].Question)
				if q == "" {
					return waitAsk{}, false
				}
				var opts []string
				for _, o := range t.Asks[0].Options {
					if lbl := strings.TrimSpace(o.Label); lbl != "" {
						opts = append(opts, lbl)
					}
				}
				nOpts := len(t.Asks[0].Options)
				en, zh := q, q
				if len(t.Asks) > 1 {
					en = fmt.Sprintf("%s (%d questions)", q, len(t.Asks))
					zh = fmt.Sprintf("%s（共 %d 个问题）", q, len(t.Asks))
				} else if nOpts > 0 {
					en = fmt.Sprintf("%s (%d options)", q, nOpts)
					zh = fmt.Sprintf("%s（%d 个选项）", q, nOpts)
				}
				return waitAsk{
					kind:        waitKindQuestion,
					question:    clipWords(en, alertReasonMax),
					questionZh:  clipWords(zh, alertReasonMax),
					truncated:   len([]rune(maskSecrets(en))) > alertReasonMax || len([]rune(maskSecrets(zh))) > alertReasonMax,
					rawQuestion: q,
					logOptions:  opts,
				}, true
			case "ExitPlanMode":
				return waitAsk{
					kind:       waitKindPlan,
					question:   "Plan is ready for approval",
					questionZh: "计划已准备好，等待你批准",
				}, true
			default:
				return waitAsk{}, false
			}
		}
		return waitAsk{}, false
	}
	return waitAsk{}, false
}

// logAskMatchesScreen confirms that an in-memory cached AskUserQuestion or
// ExitPlanMode from the log actually matches what is currently drawn on the
// pane's live screen. Never merges an AskUserQuestion with a command/file
// approval or an unrelated screen.
func logAskMatchesScreen(logAsk, scrAsk waitAsk, screenText string) bool {
	if logAsk.kind == waitKindUnknown {
		return false
	}
	// Never merge a cached log question/plan when the screen shows a different
	// concrete prompt type (e.g. a Bash command approval or trust dialog).
	if scrAsk.kind != waitKindUnknown && scrAsk.kind != logAsk.kind {
		return false
	}
	if logAsk.kind == waitKindPlan {
		return scrAsk.kind == waitKindPlan
	}
	if logAsk.kind != waitKindQuestion {
		return false
	}
	plain := strings.ToLower(strings.Join(strings.Fields(sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(screenText), "")), " "))
	if plain == "" {
		return false
	}
	// 1. Check whether the question text (or its leading prefix if wrapped/long)
	// appears on the live screen.
	if q := strings.ToLower(strings.Join(strings.Fields(logAsk.rawQuestion), " ")); q != "" {
		probe := q
		if r := []rune(probe); len(r) > 20 {
			probe = string(r[:20])
		}
		if strings.Contains(plain, probe) {
			return true
		}
	}
	// 2. Check whether at least one of the log question's option labels matches
	// a menu option on the live screen.
	for _, opt := range logAsk.logOptions {
		o := strings.ToLower(strings.TrimSpace(opt))
		if len([]rune(o)) < 2 {
			continue
		}
		for _, c := range scrAsk.menu {
			lbl := strings.ToLower(strings.TrimSpace(c.label))
			if lbl == o || (len([]rune(o)) >= 4 && strings.Contains(lbl, o)) || (len([]rune(lbl)) >= 4 && strings.Contains(o, lbl)) {
				return true
			}
		}
	}
	return false
}

// failedReason returns human-readable English and Chinese explanations for a
// failed turn's API error kind (from herdr_bg.go failedIn).
func failedReason(kind string) (en, zh string) {
	switch kind {
	case "rate_limit":
		return "API rate limit reached; the turn did not finish.", "API 限流，这一轮没有完成"
	case "authentication_failed":
		return "Authentication failed; please sign in again.", "登录已失效，这一轮没有完成"
	case "billing_error":
		return "Billing or quota error; the turn did not finish.", "账户余额或额度不足，这一轮没有完成"
	case "server_error":
		return "Model service error; the turn did not finish.", "模型服务出错，这一轮没有完成"
	case "invalid_request":
		return "Request rejected by the API; the turn did not finish.", "请求被接口拒绝，这一轮没有完成"
	default:
		return "API request failed; the turn did not finish.", "请求没有成功，这一轮没有完成"
	}
}
