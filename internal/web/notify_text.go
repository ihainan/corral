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
	"github.com/ihainan/corral/internal/notify"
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
	alertTerminal     alertKind = "terminal"
)

type alertActionLabel struct {
	en, zh       string
	subEn, subZh string
}

// alertActions is the single source of truth for bilingual notification titles.
// The waiting kinds (approve, question, plan, confirm, relogin, waiting) are
// loaded in init() from web/src/terminal/askTextData.json so push alerts and
// in-page waiting-subagent banners share one bilingual table.
var alertActions = map[alertKind]alertActionLabel{
	alertFailed:       {en: "Stopped with an error", zh: "出错停止", subEn: "Subagent stopped with an error", subZh: "子智能体出错停止"},
	alertDone:         {en: "Done", zh: "已完成", subEn: "Subagent done", subZh: "子智能体已完成"},
	alertHandled:      {en: "Handled", zh: "已处理", subEn: "Subagent handled", subZh: "子智能体已处理"},
	alertSessionEnded: {en: "Session ended", zh: "会话已结束", subEn: "Session ended", subZh: "会话已结束"},
	alertTerminal:     {en: "Terminal alert", zh: "终端提醒", subEn: "Terminal alert", subZh: "终端提醒"},
}

const (
	alertTitleMaxZh       = 30  // keep Chinese titles readable on phone lock screens
	alertTaskMaxEn        = 40  // max English task name length
	alertTitleDetailMaxZh = 48  // max Chinese title length when command/question is included
	alertTitleDetailMaxEn = 72  // max English title length when command/question is included
	alertReasonMax        = 100 // max length for body line 1 (reason / question)
	alertParentMaxZh      = 20  // max parent task name length in context line
	alertParentMaxEn      = 30
	inPageDetailMax       = 160 // max length for rich in-page card summary (~160 chars)
	inPageTaskMax         = 120 // max length for rich in-page task name (2 lines)
	inPageParentMax       = 60  // max length for rich in-page parent session name
)

// formatWaitingAlertTitle formats approval and question notification titles in
// the "Task: Request to run <cmd>" / "任务名：请求运行 <cmd>" style when a
// concrete command or question is known, keeping secrets masked before clipping.
// Falls back to fallbackEn/fallbackZh when no detail is available.
func formatWaitingAlertTitle(kind alertKind, subagent bool, taskEn, taskZh, detailEn, detailZh, fallbackEn, fallbackZh string) (titleEn, titleZh string) {
	if kind != alertApprove && kind != alertQuestion {
		return fallbackEn, fallbackZh
	}
	dEn := strings.TrimSpace(maskSecrets(normalizeSpace(detailEn)))
	dZh := strings.TrimSpace(maskSecrets(normalizeSpace(detailZh)))
	if dEn == "" && dZh == "" {
		return fallbackEn, fallbackZh
	}
	if dEn == "" {
		dEn = dZh
	}
	if dZh == "" {
		dZh = dEn
	}
	tEn := strings.TrimSpace(maskSecrets(normalizeSpace(taskEn)))
	tZh := strings.TrimSpace(maskSecrets(normalizeSpace(taskZh)))

	var verbEn, verbZh string
	if kind == alertApprove {
		if subagent {
			verbEn, verbZh = "Subagent request to run ", "子智能体请求运行 "
		} else {
			verbEn, verbZh = "Request to run ", "请求运行 "
		}
	} else {
		if subagent {
			verbEn, verbZh = "Subagent question: ", "子智能体提问："
		} else {
			verbEn, verbZh = "Question: ", "提问："
		}
	}

	if tEn != "" {
		clippedTask := clipWords(tEn, 28)
		budget := alertTitleDetailMaxEn - len([]rune(clippedTask)) - 2 - len([]rune(verbEn))
		if budget < 16 {
			budget = 16
		}
		titleEn = clippedTask + ": " + verbEn + clipWords(dEn, budget)
	} else {
		titleEn = verbEn + clipWords(dEn, alertTitleDetailMaxEn-len([]rune(verbEn)))
	}

	if tZh != "" {
		clippedTask := clipWords(tZh, 18)
		budget := alertTitleDetailMaxZh - len([]rune(clippedTask)) - 1 - len([]rune(verbZh))
		if budget < 12 {
			budget = 12
		}
		titleZh = clippedTask + "：" + verbZh + clipWords(dZh, budget)
	} else {
		titleZh = verbZh + clipWords(dZh, alertTitleDetailMaxZh-len([]rune(verbZh)))
	}
	return maskSecrets(titleEn), maskSecrets(titleZh)
}

// appendApprovalCountSuffix appends " (#N)" / "（第 N 次）" to a notification
// title for consecutive approval requests (N >= 2) on the same session pane.
func appendApprovalCountSuffix(titleEn, titleZh string, count int) (string, string) {
	if count < 2 {
		return titleEn, titleZh
	}
	if titleEn != "" {
		titleEn = fmt.Sprintf("%s (#%d)", titleEn, count)
	}
	if titleZh != "" {
		titleZh = fmt.Sprintf("%s（第 %d 次）", titleZh, count)
	}
	return titleEn, titleZh
}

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

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normalizeAlertText(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return normalizeSpace(s)
	}
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	for _, l := range rawLines {
		if t := normalizeSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

func shownAlertLine(raw string) string {
	s := normalizeAlertText(raw)
	if s == "" {
		return ""
	}
	return clipWords(maskSecrets(s), alertReasonMax)
}

// inPageDetailLine formats a single-paragraph detail summary for the rich
// in-page alert card: preserves command newlines, masks secrets BEFORE clipping,
// and clips cleanly at word boundaries to ~160 runes.
func inPageDetailLine(raw string) string {
	s := normalizeAlertText(raw)
	if s == "" {
		return ""
	}
	return clipWords(maskSecrets(s), inPageDetailMax)
}

// exactAlertDisplay reports whether the final displayed notification lines
// (after secret masking and length clipping) match the raw unmasked, unclipped
// prompt character-for-character apart from horizontal whitespace normalization.
// Multiline commands/prompts never allow blind quick-approve buttons.
func exactAlertDisplay(rawEn, rawZh, shownEn, shownZh string) bool {
	if strings.ContainsAny(rawEn, "\r\n") || strings.ContainsAny(rawZh, "\r\n") {
		return false
	}
	return normalizeSpace(shownEn) == normalizeSpace(rawEn) &&
		normalizeSpace(shownZh) == normalizeSpace(rawZh)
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
	taskEn = strings.TrimSpace(maskSecrets(normalizeSpace(taskEn)))
	taskZh = strings.TrimSpace(maskSecrets(normalizeSpace(taskZh)))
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
	rEn := shownAlertLine(reasonEn)
	rZh := shownAlertLine(reasonZh)
	cEn := strings.TrimSpace(maskSecrets(normalizeSpace(ctxEn)))
	cZh := strings.TrimSpace(maskSecrets(normalizeSpace(ctxZh)))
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

// alertWhoMeta carries both the formatted bilingual task/context strings and
// the structured metadata (host, agent type, parent session) for rich in-page
// alert cards.
type alertWhoMeta struct {
	taskEn, taskZh     string
	ctxEn, ctxZh       string
	host               string
	agentEn, agentZh   string
	parentEn, parentZh string
}

func (m alertWhoMeta) applyTo(note *notify.Note) {
	if note == nil {
		return
	}
	note.Task = clipWords(maskSecrets(normalizeSpace(m.taskEn)), inPageTaskMax)
	note.TaskZh = clipWords(maskSecrets(normalizeSpace(m.taskZh)), inPageTaskMax)
	note.Host = strings.TrimSpace(maskSecrets(normalizeSpace(m.host)))
	note.Agent = strings.TrimSpace(maskSecrets(normalizeSpace(m.agentEn)))
	note.AgentZh = strings.TrimSpace(maskSecrets(normalizeSpace(m.agentZh)))
	if p := strings.TrimSpace(maskSecrets(normalizeSpace(m.parentEn))); p != "" {
		note.Parent = clipWords(p, inPageParentMax)
	}
	if p := strings.TrimSpace(maskSecrets(normalizeSpace(m.parentZh))); p != "" {
		note.ParentZh = clipWords(p, inPageParentMax)
	}
}

// alertWhoDetail computes structured alert identity and context for a herdr or
// tmux pane without performing extra SSH reads.
func (s *Server) alertWhoDetail(sess *term.Session, h *store.Host, tr herdr.Transition, parentPane string) alertWhoMeta {
	var taskEn, taskZh string
	if sess != nil && sess.CurrentPersistence() == store.PersistTmux {
		taskEn, taskZh = s.tmuxPaneTaskName(sess.ID, tr.Pane)
	} else {
		taskEn, taskZh = s.paneTaskName(sess.ID, tr.Pane, tr.Workspace)
	}
	hostName := ""
	if h != nil {
		hostName = strings.TrimSpace(h.Name)
	}
	if hostName == "" && sess != nil {
		hostName = strings.TrimSpace(sess.HostName)
	}
	prog, progZh := agentProgram(tr.Pane.Agent)
	meta := alertWhoMeta{
		taskEn:  taskEn,
		taskZh:  taskZh,
		host:    hostName,
		agentEn: prog,
		agentZh: progZh,
	}
	if parentPane != "" {
		parentEn, parentZh := s.parentTaskName(sess.ID, parentPane)
		meta.parentEn, meta.parentZh = parentEn, parentZh
		meta.ctxEn, meta.ctxZh = subagentContextLine(parentEn, parentZh, prog, progZh, hostName)
		return meta
	}
	meta.ctxEn, meta.ctxZh = alertContextLine(prog, progZh, hostName, tr.Workspace, taskEn, taskZh)
	return meta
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
	if dir := cwdDirName(pane.WorkCwd()); dir != "" {
		return prog + " · " + dir, progZh + " · " + dir
	}
	return prog, progZh
}

// existingConvoTitle returns an already-known conversation title for pane from
// in-memory state (never issuing SSH reads).
// For agy and codex, trusted ThreadTitle (agyTitleOf / codexTitleOf / parsed
// terminal topic) is preferred over a potentially tail-truncated parser.Title().
func (s *Server) existingConvoTitle(sessionID string, pane herdr.Pane) string {
	if isCodexAgent(pane.Agent) {
		if thread, _ := codexTitleParts(pane.Agent, pane.Title, pane.WorkCwd()); thread != "" {
			return thread
		}
		if s != nil {
			if t := strings.TrimSpace(s.herdrSocks.codexTitleOf(sessionID, pane.ID)); t != "" {
				return t
			}
		}
	}
	if isAgyAgent(pane.Agent) {
		if thread, _ := agyTitleParts(pane.Agent, pane.Title, pane.WorkCwd()); thread != "" {
			return thread
		}
		if s != nil {
			if t := strings.TrimSpace(s.herdrSocks.agyTitleOf(sessionID, pane.ID)); t != "" {
				return t
			}
		}
	}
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
				// Avoid showing a previous conversation's title if the pane's
				// resolved active session (located > herdr for Claude/agy)
				// disagrees with the cached conversation's session.
				paneSID := agentSession(pane)
				if isTrackedProcAgent(pane.Agent) {
					if info := s.paneClaudeSessionByID(sessionID, pane); info.Current != "" {
						paneSID = info.Current
					}
				}
				if paneSID == "" || sid == "" || strings.EqualFold(paneSID, sid) || strings.Contains(strings.ToLower(paneSID), strings.ToLower(sid)) {
					if isAgyAgent(pane.Agent) || isCodexAgent(pane.Agent) {
						if cleaned := convo.CleanPromptTitle(title); cleaned != "" {
							return cleaned
						}
						return ""
					}
					return title
				}
			}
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
	paneFgCwd := map[string]string{}
	for _, p := range snap.Panes {
		if p.Label != "" {
			paneLabel[p.ID] = p.Label
		}
		if p.ForegroundCwd != "" {
			paneFgCwd[p.ID] = p.ForegroundCwd
		}
	}
	for _, list := range [][]herdr.Pane{snap.Agents, snap.Panes} {
		for _, p := range list {
			if p.ID == parentPane {
				if p.Label == "" {
					p.Label = paneLabel[p.ID]
				}
				if p.ForegroundCwd == "" {
					p.ForegroundCwd = paneFgCwd[p.ID]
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

var (
	tmuxLaunchCmdRE = regexp.MustCompile(`^(?:claude|codex|opencode|gemini|agy|devin|pi)(?:\s+-\S+(?:\s+[^-\s]\S*)?)*$`)
	tmuxDevinPrefRE = regexp.MustCompile(`(?i)^devin:\s*`)
)

func isTmuxPaneSpinnerRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	if r >= 0x2800 && r <= 0x28ff { // Braille spinner frames
		return true
	}
	switch r {
	case '·', '✢', '✳', '✶', '✻', '✽', '*', '◐', '◑', '◒', '◓', '○', '●', '◌':
		return true
	}
	return false
}

// cleanTmuxPaneTitle mirrors web/src/terminal/agents.ts paneTitle().
func cleanTmuxPaneTitle(s string) string {
	return strings.TrimSpace(strings.TrimLeftFunc(s, isTmuxPaneSpinnerRune))
}

// tmuxCwdName mirrors web/src/terminal/tmuxRow.ts tmuxCwdName():
// last path component, "~" for home directories, "/" for root, "" if empty.
func tmuxCwdName(cwd string) string {
	raw := strings.TrimSpace(cwd)
	if raw == "" {
		return ""
	}
	if raw == "~" {
		return "~"
	}
	p := strings.TrimRight(raw, "/")
	if p == "" {
		return "/"
	}
	if homeDir.MatchString(p) {
		return "~"
	}
	return path.Base(p)
}

// tmuxPaneTitleName mirrors web/src/terminal/agents.ts paneName(a, hostShort).
func tmuxPaneTitleName(agent, rawTitle, threadTitle string, bareTitle bool, cwd, hostShort string) string {
	if tt := strings.TrimSpace(threadTitle); tt != "" {
		return tt
	}
	if bareTitle {
		return ""
	}
	t := cleanTmuxPaneTitle(rawTitle)
	if t == "" || isTmuxDefaultHostTitle(t, hostShort) {
		return ""
	}
	if isDevinAgent(agent) {
		t = strings.TrimSpace(tmuxDevinPrefRE.ReplaceAllString(t, ""))
		if p := strings.TrimRight(strings.TrimSpace(cwd), "/"); p != "" && t == path.Base(p) {
			t = ""
		}
	}
	if tmuxLaunchCmdRE.MatchString(t) {
		return ""
	}
	return t
}

// tmuxPaneTaskName resolves a tmux agent pane's notification title using the
// exact same priority as the frontend agent list (web/src/terminal/tmuxRow.ts):
//  1. Agent's own session title (thread_title / in-memory convo title / non-default pane title)
//  2. Last directory component of cwd ("~" for home directory)
//  3. Agent program name
//
// It intentionally does NOT use the tmux window name as the title.
func (s *Server) tmuxPaneTaskName(sessionID string, pane herdr.Pane) (string, string) {
	agent := pane.Agent
	rawTitle := pane.Title
	cwd := pane.Cwd
	var (
		threadTitle string
		bareTitle   bool
		hostShort   string
	)
	if s != nil {
		if sumAgent, hs, ok := s.tmuxWatch.paneSummaryInfo(sessionID, pane.ID); ok {
			hostShort = hs
			threadTitle = sumAgent.ThreadTitle
			bareTitle = sumAgent.BareTitle
			if rawTitle == "" {
				rawTitle = sumAgent.Title
			}
			if cwd == "" {
				cwd = sumAgent.Cwd
			}
			if agent == "" {
				agent = sumAgent.Agent
			}
		} else {
			hostShort = hs
			threadTitle, bareTitle = codexTitleParts(agent, rawTitle, cwd)
			if isCodexAgent(agent) && threadTitle == "" && codexTitleWaits(rawTitle) {
				bareTitle = true
			}
			if !bareTitle && agyTitleBare(agent, rawTitle, cwd) {
				bareTitle = true
			}
			if isTmuxDefaultHostTitle(rawTitle, hostShort) {
				threadTitle, bareTitle = "", true
			}
		}
	} else {
		threadTitle, bareTitle = codexTitleParts(agent, rawTitle, cwd)
		if isCodexAgent(agent) && threadTitle == "" && codexTitleWaits(rawTitle) {
			bareTitle = true
		}
		if !bareTitle && agyTitleBare(agent, rawTitle, cwd) {
			bareTitle = true
		}
	}

	// Same priority as AgentsChat.tsx:
	// ((isCodex || isAgy) && thread_title) || cached convo title || paneName(a, hostShort)
	sessionTitle := ""
	if (isCodexAgent(agent) || isAgyAgent(agent)) && strings.TrimSpace(threadTitle) != "" {
		sessionTitle = strings.TrimSpace(threadTitle)
	}
	if sessionTitle == "" {
		sessionTitle = s.existingConvoTitle(sessionID, pane)
	}
	if sessionTitle == "" {
		sessionTitle = tmuxPaneTitleName(agent, rawTitle, threadTitle, bareTitle, cwd, hostShort)
	}
	if sessionTitle != "" {
		return sessionTitle, sessionTitle
	}
	if dir := tmuxCwdName(cwd); dir != "" {
		return dir, dir
	}
	return agentProgram(agent)
}

// terminalSessionName chooses the human-readable name for a terminal alert:
// Corral display name > named mux session > host display name.
func terminalSessionName(info term.Info) string {
	if s := strings.TrimSpace(info.DisplayName); s != "" {
		return s
	}
	if s := strings.TrimSpace(info.MuxSession); s != "" && s != "default" {
		return s
	}
	return strings.TrimSpace(info.HostName)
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
		WaitKinds map[string]struct {
			En    string `json:"en"`
			Zh    string `json:"zh"`
			SubEn string `json:"subEn"`
			SubZh string `json:"subZh"`
		} `json:"waitKinds"`
	}
	if err := json.Unmarshal(asktext.Data, &raw); err != nil {
		panic("invalid askTextData.json: " + err.Error())
	}
	for _, k := range []alertKind{alertApprove, alertQuestion, alertPlan, alertConfirm, alertRelogin, alertWaiting} {
		entry, ok := raw.WaitKinds[string(k)]
		if !ok || entry.En == "" || entry.Zh == "" || entry.SubEn == "" || entry.SubZh == "" {
			panic("askTextData.json missing waitKinds entry: " + string(k))
		}
		alertActions[k] = alertActionLabel{
			en:    entry.En,
			zh:    entry.Zh,
			subEn: entry.SubEn,
			subZh: entry.SubZh,
		}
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

// devinApprovalZh gives the Chinese of a Devin approval summary ("Title: first
// body line"): the title through the shared question table, the rest as is.
func devinApprovalZh(title, summary string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return summary
	}
	tz := translateQuestionZh(t)
	if tz == t {
		return summary
	}
	if rest, ok := strings.CutPrefix(summary, t+": "); ok {
		return tz + " " + rest
	}
	return tz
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
	kind          waitKind
	question      string       // raw unclipped English question (may include option/question count for body)
	questionZh    string       // raw unclipped Chinese question (may include option/question count for body)
	questionTitle string       // concise raw question text for notification titles (without option/question count suffix)
	command       string       // raw unclipped command line(s) for command approvals
	menu          []waitChoice // choices when asking with a numbered menu
	complete      bool         // the box's full prompt fits verbatim (unmasked & unclipped) in the alert: buttons may answer it
}

// reasonFor returns the raw, unmasked, unclipped reason lines for this wait.
// alertText performs masking and length clipping for display; button gating
// compares the final displayed line against this raw text verbatim.
func (w waitAsk) reasonFor(agent string) (en, zh string) {
	prog, progZh := agentProgram(agent)
	if w.kind == waitKindApprove && w.command != "" {
		return prog + " wants to run: " + w.command, progZh + " 要运行命令：" + w.command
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
	waitMenuLine  = regexp.MustCompile(`^[\s│|]*([❯›>▶→●◉])?\s*([1-9])[.)]\s+(?:\[[ ✔✓xX]\]\s+)?(\S.*?)\s*[│|]?\s*$`)
	waitBorder    = regexp.MustCompile(`^[\s│|╭╮╰╯─━╌┌┐└┘├┤]*$`)
	waitRuleLine  = regexp.MustCompile(`^\s*[╭┌]?[─━╌]{3,}[╮┐]?\s*$`)
	waitChatLine  = regexp.MustCompile(`(?i)^\s*(?:[0-9]{1,2}\.\s+)?Chat about this\s*$`)
	waitNotesCont = regexp.MustCompile(`(?i)^\s+(?:to\s+add\s+notes|add\s+notes|notes)\s*$`)

	// Exact whole-line key-hint patterns matching real Claude Code, Codex, and
	// Antigravity CLI footers (never matching ordinary prose/questions containing
	// common words like "select" or "queue").
	waitKeyHint = regexp.MustCompile(`(?i)^(?:` +
		`(?:press\s+)?esc(?:\s+to\s+\S.*|\s+or\s+\S.*)?|` +
		`(?:press\s+)?enter\s+(?:to\s+)?(?:confirm|select|submit|continue|send|accept)\b.*|` +
		`(?:press\s+)?tab\s+(?:to\s+)?(?:queue|amend|switch|cycle|navigate|complete|edit)\b.*|` +
		`shift\+tab\s+to\s+\S.*|` +
		`ctrl\+[a-z](?:\s+to\s+\S.*)?|` +
		`(?:↑/?↓|↑↓|←/?→|←→)\s+(?:to\s+)?(?:navigate|select|switch|move)\b.*|` +
		`\?\s+for\s+shortcuts\b.*|` +
		`notes:\s+press\s+n\b.*` +
		`)$`)

	// Status bar patterns across Antigravity CLI, Claude Code, and Codex.
	statusEffortChip    = regexp.MustCompile(`(?i)(?:^|\s|·)\s*(?:low|medium|high|xhigh|max)\s*(?:·|$)`)
	statusEffortDot     = regexp.MustCompile(`(?i)·\s*(?:low|medium|high|xhigh|max)\b`)
	statusContextLeft   = regexp.MustCompile(`(?i)\b\d+%\s*(?:context\s+)?left\b|\bcontext\s+left\b`)
	statusClaudeBar     = regexp.MustCompile(`(?i)(?:bypass permissions|accept edits on|plan mode on|shift\+tab to cycle|background task.*view|thinking (?:on|off)|auto mode\b)`)
	statusCodexBar      = regexp.MustCompile(`(?i)(?:gpt-\S+|codex|o[1-9]\S*)\s+.*·.*(?:left|~/|/)|^tab to queue\b|ask codex to do`)
	statusAgyBar        = regexp.MustCompile(`(?i)(?:\?\s*for shortcuts|esc to cancel|\d+\s+task\(s\)|/tasks\b|(?:auto|plan|accept-edits)\s+·)`)
	statusEmptyPrompt   = regexp.MustCompile(`^[\s│|]*[❯›>]\s*(?:Try\s+"[^"]*"|Ask\s+Codex.*|Type\s+a\s+message.*|Message\s+.*)?$`)
	statusTokenFooter   = regexp.MustCompile(`(?i)(?:^|\s)[↑↓]\s*[\d.,]+k?\s*tokens\b`)
	askTabHeaderLine    = regexp.MustCompile(`^\s*(?:←\s+)?(?:[☐☒☑]\s+\S.*?\s*)+(?:\s*[✔✓]\s*Submit(?:\s+→)?)?\s*$`)
	askNewTabHeaderLine = regexp.MustCompile(`^\s*Ask(?:\s+·\s+\S.*|\s{2,}\S.*?\s{2,}Submit)\s*$`)
	askNewMultiTabLine  = regexp.MustCompile(`^\s*Ask\s{2,}\S.*?\s{2,}Submit\s*$`)
	askCommandHeaderRe  = regexp.MustCompile(`(?i)^(?:bash command|shell command|run command|command|execute command)$`)
	askEditHeaderRe     = regexp.MustCompile(`(?i)^(?:edit file|write file|create file|update file|modify file)$`)

	// Classification regexes.
	// Relogin matches only explicit agent authentication/sign-in prompts, never
	// bare "login" in file paths (e.g. src/login.ts) or shell commands (cat login.log).
	reReloginText     = regexp.MustCompile(`(?i)(?:^|\s)(?:please\s+(?:sign|log)\s+in(?:\s+again)?|sign\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|required|expired)|log\s+in\s+(?:to\s+(?:continue|claude|codex|antigravity)|again|required)|re-?authenticate(?:\s+to\s+continue)?|your\s+session\s+has\s+expired|session\s+expired|authentication\s+(?:expired|required|failed)|invalid\s+api\s+key|oauth\s+token\s+(?:expired|revoked)|select\s+(?:a\s+)?login\s+method|choose\s+(?:a\s+)?login\s+method)\b|^\s*sign\s+in\s+with\s+(?:chatgpt|openai|claude|anthropic|google|api\s+key|device\s+code|browser)\b|请重新登录|需要重新登录|登录已失效|会话已过期`)
	reConfirmText     = regexp.MustCompile(`(?i)\btrust (?:this folder|the contents|the files|this project|this workspace)\b|信任此文件夹|信任这个项目`)
	reWorkspaceHead   = regexp.MustCompile(`(?i)^(?:accessing\s+workspace|folder\s+access):?$`)
	reTrustChoiceOpt  = regexp.MustCompile(`(?i)(?:\btrust\s+(?:this\s+folder|this\s+project|this\s+workspace|and\s+continue)\b|^yes,\s*i\s+trust\b|信任此文件夹)`)
	reExitChoiceOpt   = regexp.MustCompile(`(?i)(?:^(?:no,\s*)?(?:exit|quit)\b|^back\s+to\s+agent\s+command\s+center\b|不信任.*退出|退出)`)
	reUpdateHeader    = regexp.MustCompile(`(?i)^(?:[✨⚡⬆]\s*)?update available(?:\s*[·!:]\s*\S.*|\s*!)?$`)
	reUpdateOpt       = regexp.MustCompile(`(?i)^(?:update now\b|skip(?:\s+until\s+next\s+version)?$)`)
	reMigrationHeader = regexp.MustCompile(`(?i)(?:codex\s+just\s+got\s+an\s+upgrade|model\s+migration|new\s+model\s+available|introducing\s+\S.*\bmodel\b)`)
	reMigrationOpt    = regexp.MustCompile(`(?i)^(?:try\s+new\s+model\b|use\s+existing\s+model\b|keep\s+current\s+model\b|switch\s+to\b)`)
	reTrustFolderLine = regexp.MustCompile(`(?i)^(Trust this folder\?)(?:\s+.*)?$`)
	rePlanText        = regexp.MustCompile(`(?i)\b(?:implement this plan|ready to code|approve (?:this |the )?plan|exit plan mode|manually approve edits|use auto mode|tell claude what to change)\b|批准.*计划|执行.*计划`)
	reApproveText     = regexp.MustCompile(`(?i)\b(?:do you want to proceed|would you like to proceed|would you like to run|run this command|allow command|would you like to make|do you want to make this edit|do you want to create|do you want to make these changes|do you want to allow|bash command|shell command|edit file|write file|webfetch|web search|mcp tool|permission)\b`)
	reApproveOpt      = regexp.MustCompile(`(?i)^(?:yes,? proceed|yes,? run command|yes,? and don['’]t ask again|yes,? and always allow|yes,? allow all edits|yes,? and switch to|no,? and tell (?:claude|codex) what to do differently|no,? cancel)\b`)
	reCmdPrompt       = regexp.MustCompile(`(?i)\b(?:run (?:the following |this )?command|allow command|bash command|shell command|run command|execute command)\b`)
	reReviewLine      = regexp.MustCompile(`(?i)^review your answers$`)
)

// isHintOrStatus reports whether l is a blank line, border, key hint, empty
// prompt, or an agent status bar (Antigravity, Claude Code, Codex).
func isHintOrStatus(agent, l string) bool {
	trimmed := strings.TrimSpace(l)
	if trimmed == "" || convo.IsDecorativeLine(l) || waitBorder.MatchString(l) || waitRuleLine.MatchString(l) || agyRule.MatchString(l) || convo.IsMenuPreviewTruncationLine(l) {
		return true
	}
	if statusEmptyPrompt.MatchString(l) {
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

// waitQuestion parses a pane screen without knowing the agent type.
func waitQuestion(text string) waitAsk {
	return waitQuestionFor("", text)
}

// waitQuestionFor finds what a waiting agent asks on its screen, stripping
// agent-specific status bars and never falling back to echoing arbitrary screen
// lines.
func waitQuestionFor(agent, text string) waitAsk {
	return waitQuestionForMode(agent, text, true)
}

// isStartupPromptScreen reports whether text currently shows a structured
// startup card (folder trust, CLI update available, or login/re-auth menu).
// Unlike waitQuestionFor, it NEVER falls back to plain-text trailing question
// lines (fallbackQuestionOnly), so normal assistant prose containing phrases
// like "Do you trust this folder?" is never mistaken for a startup dialog.
func isStartupPromptScreen(agent, text string) bool {
	w := waitQuestionForMode(agent, text, false)
	return w.kind == waitKindConfirm || w.kind == waitKindRelogin
}

func waitQuestionForMode(agent, text string, allowFallback bool) waitAsk {
	plain := sgr.ReplaceAllString(strings.NewReplacer("\x00", "", "\r", "").Replace(text), "")
	lines := strings.Split(plain, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return waitAsk{kind: waitKindUnknown}
	}
	// (Devin CLI: its approval box is not a numbered menu; its own parser
	// gives the request, shown without buttons.)
	if dv := convo.ParseDevinScreen(plain); dv.State == convo.DevinStateApproval && dv.Approval != nil {
		if q := convo.DevinApprovalSummary(dv.Approval); q != "" {
			return waitAsk{kind: waitKindApprove, question: q, questionZh: devinApprovalZh(dv.Approval.Title, q)}
		}
	}

	// Strip Claude Code AskUserQuestion side-by-side preview box (including
	// truncated previews like "├─── ✂ ─── N lines hidden ───┤") before scanning.
	var previewOnly []bool
	beside := false
	if agent == "" || strings.EqualFold(agent, "claude") {
		lines, previewOnly, beside = convo.StripMenuBesidePreview(lines)
	}

	// Scan from the bottom past trailing blank/border/hint/status-bar lines to
	// find a numbered selection menu.
	end := len(lines)
	maxFoot := 12
	if beside {
		maxFoot = 48
	}
	for end > 0 && len(lines)-end < maxFoot {
		l := lines[end-1]
		if !strings.Contains(l, "❯") && waitChatLine.MatchString(l) {
			end--
			continue
		}
		if waitMenuLine.MatchString(l) {
			break
		}
		if previewOnly != nil && previewOnly[end-1] {
			end--
			continue
		}
		if end >= 2 && waitNotesCont.MatchString(l) && waitKeyHint.MatchString(strings.TrimSpace(lines[end-2])) {
			end -= 2
			continue
		}
		if st, _, ok := convo.JoinWrappedAskKeyHint(lines, end-1); ok {
			end = st
			continue
		}
		if isHintOrStatus(agent, l) || convo.IsStatusFooterLine(l) {
			end--
			continue
		}
		break
	}

	hasAskDescCue := false
	for i := end; i < len(lines); i++ {
		low := strings.ToLower(lines[i])
		if strings.Contains(low, "to navigate") || strings.Contains(low, "space to toggle") ||
			strings.Contains(low, "enter to select") || strings.Contains(low, "enter to submit") {
			hasAskDescCue = true
			break
		}
	}
	if !hasAskDescCue {
		joinedFoot := strings.ToLower(strings.Join(lines[end:], " "))
		if strings.Contains(joinedFoot, "to navigate") || strings.Contains(joinedFoot, "space to toggle") ||
			strings.Contains(joinedFoot, "enter to select") || strings.Contains(joinedFoot, "enter to submit") {
			hasAskDescCue = true
		} else if strings.Contains(joinedFoot, "enter to confirm") {
			if _, _, ok := convo.AskDialogBounds(lines); ok {
				hasAskDescCue = true
			}
		}
	}
	var menu []waitChoice
	var pendingCont []string
	marked, start := 0, end
	isContLine := func(l string) bool {
		t := strings.TrimSpace(l)
		if t == "" || strings.Contains(l, "❯") || convo.IsRuleLine(l) || convo.IsBoxLine(l) || isHintOrStatus(agent, l) || convo.IsStatusFooterLine(l) {
			return false
		}
		return true
	}
	for i := end - 1; i >= 0; i-- {
		m := waitMenuLine.FindStringSubmatch(lines[i])
		if m == nil {
			if isContLine(lines[i]) {
				indented := strings.HasPrefix(lines[i], "   ") || strings.HasPrefix(lines[i], "\t")
				if len(menu) > 0 {
					nextNum, _ := strconv.Atoi(menu[0].key)
					if nextNum > 1 {
						hasPrevOpt := false
						for j := i - 1; j >= 0 && i-j <= 6; j-- {
							if pm := waitMenuLine.FindStringSubmatch(lines[j]); pm != nil {
								pn, _ := strconv.Atoi(pm[2])
								hasPrevOpt = pn == nextNum-1
								break
							}
							if !isContLine(lines[j]) {
								break
							}
							if indented && !(strings.HasPrefix(lines[j], "   ") || strings.HasPrefix(lines[j], "\t")) {
								break
							}
							if !indented && (hasAskDescCue || strings.HasSuffix(strings.TrimSpace(lines[j]), "?") || strings.HasSuffix(strings.TrimSpace(lines[j]), "？")) {
								break
							}
						}
						if hasPrevOpt && (indented || (!hasAskDescCue && !strings.HasSuffix(strings.TrimSpace(lines[i]), "?") && !strings.HasSuffix(strings.TrimSpace(lines[i]), "？"))) {
							pendingCont = append([]string{strings.TrimSpace(lines[i])}, pendingCont...)
							continue
						}
					}
				} else if indented {
					// Continuation/description lines immediately below the last option.
					hasPrevOpt := false
					for j := i - 1; j >= 0 && i-j <= 6; j-- {
						if waitMenuLine.MatchString(lines[j]) {
							hasPrevOpt = true
							break
						}
						if !isContLine(lines[j]) || !(strings.HasPrefix(lines[j], "   ") || strings.HasPrefix(lines[j], "\t")) {
							break
						}
					}
					if hasPrevOpt {
						pendingCont = append([]string{strings.TrimSpace(lines[i])}, pendingCont...)
						continue
					}
				}
			}
			break
		}
		lbl := m[3]
		if len(pendingCont) > 0 && !hasAskDescCue {
			parts := append([]string{lbl}, pendingCont...)
			lbl = strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
		}
		pendingCont = nil
		menu = append([]waitChoice{{key: m[2], label: lbl}}, menu...)
		if m[1] != "" {
			marked++
		}
		start = i
	}
	inOrder := true
	for i, c := range menu {
		inOrder = inOrder && c.key == strconv.Itoa(i+1)
	}
	trimmed := func(i int) string { return strings.Trim(lines[i], " \t│|╭╮╰╯─━╌┌┐└┘├┤") }

	if len(menu) >= 2 && inOrder && marked == 1 && convo.HasEarlierCursorMenu(lines, start) {
		return waitAsk{kind: waitKindUnknown}
	}

	if len(menu) < 2 || !inOrder || marked != 1 {
		// Check for unnumbered cursor-selected trust prompts (e.g. Antigravity's
		// "> Yes, I trust this folder / No, exit / ↑/↓ Navigate · enter Confirm",
		// or Claude Code's "❯ No, exit / Yes, I trust this folder").
		if w, ok := cursorTrustWaitAsk(agent, lines); ok {
			return w
		}
		if !allowFallback {
			return waitAsk{kind: waitKindUnknown}
		}
		// No selectable menu: do NOT echo the last 3 lines. Strip input box /
		// status bars and only accept a trailing genuine question sentence.
		return fallbackQuestionOnly(agent, lines)
	}

	// Reconcile parsed menu labels against convo.ParseChoiceMenuFor so wrapped
	// option labels (including agent-specific hyphen/soft-wrap joins) match the
	// exact canonical option text verified by ResolveMenuDigitTarget.
	if pm, ok := convo.ParseChoiceMenuFor(agent, plain); ok && pm.Kind == "numbered" {
		byNum := make(map[string]string, len(pm.Options))
		for _, o := range pm.Options {
			if o.Number > 0 && !o.IsSubmit {
				byNum[strconv.Itoa(o.Number)] = o.Label
			}
		}
		for i := range menu {
			if fullLbl, found := byNum[menu[i].key]; found && strings.TrimSpace(fullLbl) != "" {
				menu[i].label = fullLbl
			}
		}
	}

	hasUpScroll := false
	for i := end; i < len(lines) && i < end+6; i++ {
		if convo.IsScrollHint(lines[i]) && strings.HasPrefix(convo.StripBar(lines[i]), "↑") {
			hasUpScroll = true
			break
		}
	}

	var q []string
	var dashQIdx []int
	top := false
	// Review your answers page can span >waitAboveMax lines on narrow panes or
	// lack a visible top border rule. Scan up to 48 lines (stopping at any
	// horizontal rule so a stale review above another dialog is never matched).
	if len(menu) == 2 && strings.TrimSpace(menu[0].label) == "Submit answers" && strings.TrimSpace(menu[1].label) == "Cancel" {
		hasCompactRow := false
		for i := start - 1; i >= 0 && start-i <= 48; i-- {
			if waitRuleLine.MatchString(lines[i]) || convo.IsRuleLine(lines[i]) || convo.IsBoxTopLine(lines[i]) || agyRule.MatchString(lines[i]) {
				break
			}
			if reReviewLine.MatchString(trimmed(i)) {
				q = []string{"Review your answers"}
				break
			}
			if (askNewMultiTabLine.MatchString(lines[i]) || convo.WrappedNewTabStartEndingAt(lines, i) >= 0) && hasCompactRow {
				q = []string{"Review your answers"}
				break
			}
			if strings.Contains(trimmed(i), ": ") {
				hasCompactRow = true
			}
		}
	}
	if len(q) == 0 {
		sawDashed := false
		maxAbove := waitAboveMax
		dialogFloor := convo.ActiveDialogFloor(lines, start)
		for i := start - 1; i >= dialogFloor && start-i <= maxAbove; i-- {
			indented := strings.HasPrefix(lines[i], "  ") || strings.HasPrefix(lines[i], "\t")
			if strings.HasPrefix(lines[i], "● ") || strings.HasPrefix(lines[i], "⏺ ") ||
				strings.HasPrefix(lines[i], "• ") || strings.HasPrefix(lines[i], "■ ") ||
				strings.HasPrefix(lines[i], "❯ ") || strings.HasPrefix(lines[i], "› ") ||
				strings.HasPrefix(lines[i], "> ") ||
				strings.HasPrefix(lines[i], "⎿ ") {
				break
			}
			if !indented && convo.IsDashedRule(lines[i]) {
				sawDashed = true
				maxAbove = 24
				dashQIdx = append([]int{0}, dashQIdx...)
				for k := 1; k < len(dashQIdx); k++ {
					dashQIdx[k]++
				}
				q = append([]string{lines[i]}, q...)
				continue
			}
			if !indented && (waitRuleLine.MatchString(lines[i]) || convo.IsSolidRuleLine(lines[i]) || convo.IsBoxTopLine(lines[i]) || agyRule.MatchString(lines[i])) {
				top = true
				break
			}
			l := trimmed(i)
			if st := convo.WrappedAskTabBarStartEndingAt(lines, i); st >= 0 && start-st <= maxAbove {
				i = st
				continue
			}
			if len(q) > 0 && l != "" && !indented && (convo.IsAskKeyHintLine(l) || isHintOrStatus(agent, l)) {
				break
			}
			if l == "" || askTabHeaderLine.MatchString(l) || askNewTabHeaderLine.MatchString(l) || convo.IsScrollHint(lines[i]) || (!indented && isHintOrStatus(agent, l)) {
				continue
			}
			for k := range dashQIdx {
				dashQIdx[k]++
			}
			q = append([]string{l}, q...)
			if !indented && strings.HasPrefix(strings.ToLower(l), "requesting permission for") {
				// Include at most a contiguous Reason/Safety check/Warning block directly above, then stop.
				for r := i - 1; r >= dialogFloor && i-r <= 12; r-- {
					rt := trimmed(r)
					if rt == "" {
						break
					}
					if strings.HasPrefix(strings.ToLower(rt), "reason:") ||
						strings.HasPrefix(strings.ToLower(rt), "safety check:") ||
						strings.HasPrefix(strings.ToLower(rt), "warning:") {
						for k := range dashQIdx {
							dashQIdx[k]++
						}
						q = append([]string{rt}, q...)
						break
					}
				}
				break
			}
		}
		if hasUpScroll {
			top = false
		}
		if !top && !sawDashed {
			keepFull := false
			for _, l := range q {
				if reWorkspaceHead.MatchString(l) || reConfirmText.MatchString(l) || reUpdateHeader.MatchString(l) || reReloginText.MatchString(l) || reMigrationHeader.MatchString(l) {
					keepFull = true
					break
				}
			}
			if !keepFull && len(q) > 3 {
				q = q[len(q)-3:]
			}
		}
	}

	var qPlain []string
	for _, l := range q {
		if convo.IsDashedRule(l) {
			continue
		}
		qPlain = append(qPlain, l)
	}
	kind := classifyWait(qPlain, menu)
	cmd := ""
	if kind == waitKindApprove {
		if len(dashQIdx) >= 2 {
			var cmdParts []string
			for i := dashQIdx[0] + 1; i < dashQIdx[len(dashQIdx)-1]; i++ {
				if convo.IsDashedRule(q[i]) {
					continue
				}
				if t := strings.TrimSpace(q[i]); t != "" {
					cmdParts = append(cmdParts, t)
				}
			}
			cmd = strings.Join(cmdParts, "\n")
		} else {
			cmd = extractApprovalCommand(qPlain)
		}
	}
	qEn, qZh := formatWaitLines(kind, qPlain, menu)
	w := waitAsk{
		kind:       kind,
		question:   qEn,
		questionZh: qZh,
		command:    cmd,
		menu:       menu,
	}
	// Action buttons are permitted ONLY when the dialog top was seen, the
	// command is single-line, AND the final displayed text (after secret masking
	// and length clipping) matches the raw prompt verbatim apart from whitespace.
	rawEn, rawZh := w.reasonFor(agent)
	w.complete = top && len(qPlain) > 0 && !strings.Contains(w.command, "\n") && exactAlertDisplay(rawEn, rawZh, shownAlertLine(rawEn), shownAlertLine(rawZh))
	return w
}

// cursorTrustWaitAsk detects unnumbered cursor-selected startup menus:
// workspace/folder trust prompts (e.g. Claude Code 2.1.346's "Accessing
// workspace:" + "❯ No, exit / Yes, I trust this folder" or Antigravity's
// "Do you trust the contents of this project?" + "> Yes, I trust this folder /
// No, exit"), as well as unnumbered login/update startup dialogs.
var cursorTrustFooterRe = regexp.MustCompile(`(?i)^[\s│|]*(?:enter\s+to\s+confirm\b|↑/?↓\s+navigate\s*·\s*enter\s+confirm\b)`)
var cursorTrustRowRe = regexp.MustCompile(`^([\s│|]*)([❯>]\s+)?(\S.*?)\s*[│|]?\s*$`)

func hasTrustAndExitOptions(labels []string) bool {
	hasTrust := false
	hasExit := false
	for _, lbl := range labels {
		t := strings.TrimSpace(lbl)
		if reTrustChoiceOpt.MatchString(t) {
			hasTrust = true
		}
		if reExitChoiceOpt.MatchString(t) {
			hasExit = true
		}
	}
	return hasTrust && hasExit
}

func cursorTrustWaitAsk(agent string, lines []string) (waitAsk, bool) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	footerIdx := -1
	for i := end - 1; i >= 0 && end-1-i < 10; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if cursorTrustFooterRe.MatchString(lines[i]) {
			footerIdx = i
			break
		}
		if i > 0 {
			a := strings.TrimSpace(strings.Trim(lines[i-1], " \t│|"))
			b := strings.TrimSpace(strings.Trim(lines[i], " \t│|"))
			if a != "" && b != "" && (cursorTrustFooterRe.MatchString(a+" "+b) || cursorTrustFooterRe.MatchString(a+b)) {
				footerIdx = i - 1
				break
			}
		}
		if isHintOrStatus(agent, lines[i]) || convo.IsStatusFooterLine(lines[i]) || convo.IsDecorativeLine(lines[i]) {
			continue
		}
		break
	}
	if footerIdx < 2 {
		return waitAsk{}, false
	}
	e := footerIdx
	for e > 0 && strings.Trim(lines[e-1], " \t│|") == "" {
		e--
	}
	var rows []string
	marked := 0
	col := -1
	top := e
	for i := e - 1; i >= 0 && len(rows) <= 4; i-- {
		m := cursorTrustRowRe.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		at := len([]rune(m[1])) + len([]rune(m[2]))
		if col < 0 {
			col = at
		}
		if at != col || (m[2] == "" && len([]rune(m[1])) < 2) {
			break
		}
		rows = append([]string{strings.TrimSpace(m[3])}, rows...)
		if m[2] != "" {
			marked++
		}
		top = i
	}
	if len(rows) < 2 || len(rows) > 4 || marked != 1 {
		return waitAsk{}, false
	}

	var hdr []string
	for i := top - 1; i >= 0 && top-i <= 20; i-- {
		raw := lines[i]
		if strings.HasPrefix(raw, "● ") || strings.HasPrefix(raw, "⏺ ") || strings.HasPrefix(raw, "❯ ") || strings.HasPrefix(raw, "⎿ ") {
			break
		}
		if !strings.HasPrefix(raw, "  ") && !strings.HasPrefix(raw, "\t") &&
			(waitRuleLine.MatchString(raw) || convo.IsSolidRuleLine(raw) || convo.IsBoxTopLine(raw) || agyRule.MatchString(raw)) {
			break
		}
		t := strings.TrimSpace(strings.Trim(raw, " \t│|╭╮╰╯─━╌┌┐└┘├┤"))
		if t == "" {
			continue
		}
		hdr = append([]string{t}, hdr...)
	}
	if len(hdr) == 0 {
		return waitAsk{}, false
	}

	// Check single and wrapped-pair header lines (soft " " and mid-word hard "")
	// for an explicit trust question, including agy's "Do you trust the contents
	// of this project?" and "Do you trust the files in this folder?".
	for i := len(hdr) - 1; i >= 0; i-- {
		if cat, canonical, _, ok := convo.MatchAgyDialogHeaderAt(hdr, i); ok && cat == "workspace_trust" {
			zh := translateQuestionZh(canonical)
			return waitAsk{
				kind:       waitKindConfirm,
				question:   clipWords(canonical, waitQuestionMax),
				questionZh: clipWords(zh, waitQuestionMax),
			}, true
		}
		if i > 0 {
			if cat, canonical, span, ok := convo.MatchAgyDialogHeaderAt(hdr, i-1); ok && cat == "workspace_trust" && span == 2 {
				zh := translateQuestionZh(canonical)
				return waitAsk{
					kind:       waitKindConfirm,
					question:   clipWords(canonical, waitQuestionMax),
					questionZh: clipWords(zh, waitQuestionMax),
				}, true
			}
		}
		if reConfirmText.MatchString(hdr[i]) {
			q := hdr[i]
			if m := reTrustFolderLine.FindStringSubmatch(q); m != nil {
				q = m[1]
			}
			zh := translateQuestionZh(q)
			return waitAsk{
				kind:       waitKindConfirm,
				question:   clipWords(q, waitQuestionMax),
				questionZh: clipWords(zh, waitQuestionMax),
			}, true
		}
		if i > 0 {
			for _, pair := range []string{hdr[i-1] + " " + hdr[i], hdr[i-1] + hdr[i]} {
				if reConfirmText.MatchString(pair) && (strings.HasSuffix(hdr[i], "?") || strings.HasSuffix(hdr[i], "？")) {
					zh := translateQuestionZh(pair)
					return waitAsk{
						kind:       waitKindConfirm,
						question:   clipWords(pair, waitQuestionMax),
						questionZh: clipWords(zh, waitQuestionMax),
					}, true
				}
			}
		}
	}

	// Structural workspace trust dialog (e.g. Claude Code 2.1.346):
	// "Accessing workspace:" header + both a trust-folder choice and an exit choice.
	hasWorkspaceHead := false
	for _, h := range hdr {
		if reWorkspaceHead.MatchString(h) {
			hasWorkspaceHead = true
			break
		}
	}
	if hasWorkspaceHead && hasTrustAndExitOptions(rows) {
		return waitAsk{
			kind:       waitKindConfirm,
			question:   "Trust this folder?",
			questionZh: "你信任这个文件夹吗？",
		}, true
	}

	// Unnumbered cursor update / login prompts.
	var menuChoices []waitChoice
	for i, r := range rows {
		menuChoices = append(menuChoices, waitChoice{key: strconv.Itoa(i + 1), label: r})
	}
	if isStartupUpdatePrompt(hdr, menuChoices) {
		q := hdr[0]
		return waitAsk{
			kind:       waitKindConfirm,
			question:   clipWords(q, waitQuestionMax),
			questionZh: clipWords(translateQuestionZh(q), waitQuestionMax),
		}, true
	}
	for _, h := range hdr {
		if reReloginText.MatchString(h) {
			return waitAsk{
				kind:       waitKindRelogin,
				question:   clipWords(h, waitQuestionMax),
				questionZh: clipWords(translateQuestionZh(h), waitQuestionMax),
			}, true
		}
	}
	return waitAsk{}, false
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

// isStartupUpdatePrompt matches a CLI startup update dialog ONLY when the
// prompt's title/header line itself is "Update available…" (never inside an
// approval command body like `$ printf 'Update available'`) and its options look
// like update choices.
func isStartupUpdatePrompt(qLines []string, menu []waitChoice) bool {
	head := ""
	for _, l := range qLines {
		if t := strings.TrimSpace(l); t != "" {
			head = t
			break
		}
	}
	if head == "" || !reUpdateHeader.MatchString(head) {
		return false
	}
	for _, c := range menu {
		if reUpdateOpt.MatchString(strings.TrimSpace(c.label)) {
			return true
		}
	}
	return false
}

func isStartupMigrationPrompt(qLines []string, menu []waitChoice) bool {
	if len(menu) < 2 {
		return false
	}
	hasMigHead := false
	for _, l := range qLines {
		if reMigrationHeader.MatchString(strings.TrimSpace(l)) {
			hasMigHead = true
			break
		}
	}
	hasMigOpt := false
	for _, c := range menu {
		if reMigrationOpt.MatchString(strings.TrimSpace(c.label)) {
			hasMigOpt = true
			break
		}
	}
	return hasMigHead && hasMigOpt
}

func classifyWait(qLines []string, menu []waitChoice) waitKind {
	joined := strings.Join(qLines, " ")
	var optLabels []string
	for _, c := range menu {
		optLabels = append(optLabels, c.label)
	}
	allText := joined + " " + strings.Join(optLabels, " ")

	if isStartupUpdatePrompt(qLines, menu) || isStartupMigrationPrompt(qLines, menu) {
		return waitKindConfirm
	}
	// Check explicit trust dialogs with an exit option ("No, exit" / "Back to
	// Agent Command Center") before generic approval cues so legacy trust body
	// text like "With your permission Claude Code may execute files..." +
	// "1. Yes, proceed / 2. No, exit" classifies as confirm, never approve.
	hasExitOpt := false
	for _, lbl := range optLabels {
		if reExitChoiceOpt.MatchString(strings.TrimSpace(lbl)) {
			hasExitOpt = true
			break
		}
	}
	hasToolApproveHeader := false
	for _, l := range qLines {
		t := strings.TrimSpace(l)
		if askCommandHeaderRe.MatchString(t) || askEditHeaderRe.MatchString(t) || reCmdPrompt.MatchString(t) || reClaudePermCueLine.MatchString(t) {
			hasToolApproveHeader = true
			break
		}
	}
	hasAgyTrust := false
	for i := 0; i < len(qLines); i++ {
		if cat, _, _, ok := convo.MatchAgyDialogHeaderAt(qLines, i); ok && cat == "workspace_trust" {
			hasAgyTrust = true
			break
		}
	}
	if (reConfirmText.MatchString(joined) || hasAgyTrust) && hasExitOpt && !hasToolApproveHeader {
		return waitKindConfirm
	}
	// Check explicit approval options/headers before trust confirmation text so
	// a command body containing "trust this folder" or "Update available" is
	// never misclassified as a startup dialog.
	hasApproveOpt := false
	for _, c := range menu {
		if reApproveOpt.MatchString(strings.TrimSpace(c.label)) {
			hasApproveOpt = true
			break
		}
	}
	if reApproveText.MatchString(joined) && hasApproveOpt {
		return waitKindApprove
	}
	if reConfirmText.MatchString(allText) {
		return waitKindConfirm
	}
	for _, l := range qLines {
		if reWorkspaceHead.MatchString(strings.TrimSpace(l)) && hasTrustAndExitOptions(optLabels) {
			return waitKindConfirm
		}
	}
	if rePlanText.MatchString(allText) {
		return waitKindPlan
	}
	if reApproveText.MatchString(joined) || hasApproveOpt {
		return waitKindApprove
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
		if t == "" || (len(parts) == 0 && askCommandHeaderRe.MatchString(t)) {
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
	return strings.Join(parts, "\n")
}

func formatWaitLines(kind waitKind, qLines []string, menu []waitChoice) (en, zh string) {
	if len(qLines) == 0 {
		return "", ""
	}
	// Review page of AskUserQuestion: summarize cleanly.
	if reReviewLine.MatchString(strings.TrimSpace(qLines[0])) {
		return "Review your answers before submitting", "请确认并提交你的回答"
	}
	// Multi-line folder trust prompt (e.g. Codex 0.177's "Trust this folder? Codex can read...").
	if kind == waitKindConfirm {
		for _, l := range qLines {
			t := strings.TrimSpace(l)
			if m := reTrustFolderLine.FindStringSubmatch(t); m != nil {
				return m[1], translateQuestionZh(m[1])
			}
		}
		for _, l := range qLines {
			if reWorkspaceHead.MatchString(strings.TrimSpace(l)) {
				var optLabels []string
				for _, c := range menu {
					optLabels = append(optLabels, c.label)
				}
				if hasTrustAndExitOptions(optLabels) {
					return "Trust this folder?", "你信任这个文件夹吗？"
				}
			}
		}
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
		// Count selectable options (excluding free-text "Type something" / "Type something else").
		nOpts := 0
		for _, c := range menu {
			lbl := strings.TrimRight(strings.TrimSpace(c.label), ".")
			if !strings.EqualFold(lbl, "Type something") && !strings.EqualFold(lbl, "Type something else") {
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
	paneSID := agentSession(pane)
	if isTrackedProcAgent(pane.Agent) {
		if info := s.paneClaudeSessionByID(sessionID, pane); info.Current != "" {
			paneSID = info.Current
		}
	}
	if paneSID != "" && sid != "" && !strings.EqualFold(paneSID, sid) && !strings.Contains(strings.ToLower(paneSID), strings.ToLower(sid)) {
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
					kind:          waitKindQuestion,
					question:      en,
					questionZh:    zh,
					questionTitle: q,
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
	case "compact_failed":
		return "Compacting the context failed.", "压缩上下文失败"
	default:
		return "API request failed; the turn did not finish.", "请求没有成功，这一轮没有完成"
	}
}
