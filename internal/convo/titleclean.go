package convo

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	reTitleUserReqClosed = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	reTitleSysBlock      = regexp.MustCompile(`(?is)<(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE|SYSTEM_MESSAGE|system-reminder|local-command-caveat|command-message|command-args|lead-report|send_user_message_question_reply|task-notification)(?:\s[^>]*)?>.*?</(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE|SYSTEM_MESSAGE|system-reminder|local-command-caveat|command-message|command-args|lead-report|send_user_message_question_reply|task-notification)>`)
	reTitleUnclosedTail  = regexp.MustCompile(`(?is)<(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE|SYSTEM_MESSAGE|system-reminder|local-command-caveat|command-message|command-args|lead-report|send_user_message_question_reply|task-notification)(?:\s[^>]*)?>[\s\S]*$`)
	reTitleStrayClose    = regexp.MustCompile(`(?i)</?(?:ADDITIONAL_METADATA|CONTEXT_SUMMARY|SYSTEM_INSTRUCTION|USER_SETTINGS_CHANGE|SYSTEM_MESSAGE|USER_REQUEST|system-reminder|local-command-caveat|command-message|command-args|lead-report|send_user_message_question_reply|task-notification)(?:\s[^>]*)?>`)

	reTitleUploadPath  = regexp.MustCompile(`(?:file://)?(?:/[^\s"'<>]+)*/\.cache/corral/uploads/[^\s"'<>]+`)
	reTitleHomeImgPath = regexp.MustCompile(`(?i)(?:file://)?/home/[^\s"'<>]+\.(?:png|jpg|jpeg|webp|gif|bin)\b`)
	reTitleAttachment  = regexp.MustCompile(`\[(?:Image #\d+|Attachment:[^\]]*|Pasted text(?:\s+#\d+)?(?:\s*\+\d+\s+lines)?|external [^\]\n]{0,80})\]`)

	reTitleHandoffParen = regexp.MustCompile(`^\s*请接手\s+[A-Za-z0-9_.-]+:[A-Za-z0-9_-]+\s*[（(]\s*([^）)\n]+?)\s*[）)]`)
	reTitleHandoffBare  = regexp.MustCompile(`^\s*请接手\s+[A-Za-z0-9_.-]+:[A-Za-z0-9_-]+(?:\s+|$|[，,。.:：;；、\-\n])`)

	reTitleFenceLine    = regexp.MustCompile(`^\s*(?:` + "```" + `+|~~~+)`)
	reTitleMDHeading    = regexp.MustCompile(`^#{1,6}\s+`)
	reTitleMDBlockquote = regexp.MustCompile(`^>+\s*`)
	reTitleMDList       = regexp.MustCompile(`^[-*+]\s+`)

	reTitlePureURL   = regexp.MustCompile(`(?i)^https?://\S+$`)
	reTitlePurePath  = regexp.MustCompile(`^(?:file://)?(?:/|~/?|\.{1,2}/)\S+$`)
	reTitleSlashCmd  = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9:_-]*(?:\s|$)`)
	reTitleOptionCJK = regexp.MustCompile(`^(?:方案|选项|选|选择|就选|用|采用|按|按方案|走|走方案|第)\s*[A-Za-z0-9一二三四五六七八九十]+(?:个|项|吧|就行|即可|好了)?$`)
	reTitleOptionEN  = regexp.MustCompile(`(?i)^(?:option|choice|plan|pick|choose|select)\s*[A-Za-z0-9]+$`)
	reTitleSingleOpt = regexp.MustCompile(`^(?:[A-Fa-f]|[Yy]|[Nn]|[0-9]{1,2})$`)

	reTitleLaunchCmd   = regexp.MustCompile(`(?i)^(?:(?:agy|antigravity|claude|codex|opencode|devin|pi)(?:\s+-\S+(?:\s+[^-\s]\S*)?)*|aswap\s+run\b.*)$`)
	reTitleShellPath   = regexp.MustCompile(`^(?:-)?(?:/[^\s]+/)?(?:sh|bash|zsh|fish|dash|ash|csh|tcsh|ksh|nu|nushell|pwsh|tmux|herdr|login|sudo|su|ssh)$`)
	reTitleCDChain     = regexp.MustCompile(`^\s*cd\s+(?:'[^']+'|"[^"]+"|\S+)\s*(?:&&|;)\s*.*`)
	reTitleExecChain   = regexp.MustCompile(`&&\s*(?:env\s+|(?:[A-Za-z_][A-Za-z0-9_]*=(?:'[^']*'|"[^"]*"|\S+)\s+)*)*exec\s+\S+`)
	reTitleLeadingExec = regexp.MustCompile(`^\s*exec\s+(?:(?:/\S+/)?(?:agy|antigravity|antigravit|antigravi|antigrav|antigra|antigr|antig|ag|claude|claud|clau|codex|opencode|opencod|openco|openc|devin|devi|pi|sh|bash|zsh|dash|fish|ksh|aswap))(?:\s|$)`)
	reTitleShellDashC  = regexp.MustCompile(`^\s*(?:/\S+/)?(?:sh|bash|zsh|dash|fish|ksh)\s+-[A-Za-z]*c(?:\s|$)`)
	reTitleEnvLaunch   = regexp.MustCompile(`^\s*(?:env\s+(?:-(?:i|u\s+\S+)\s+)*)?(?:[A-Za-z_][A-Za-z0-9_]*=(?:'[^']*'|"[^"]*"|\S+)\s+)+(?:exec\s+)?(?:/\S+/)?(?:agy|antigravity|antigravit|antigravi|antigrav|antigra|antigr|antig|ag|claude|claud|clau|codex|opencode|opencod|openco|openc|devin|devi|pi|sh|bash|zsh)(?:\s|$)`)
	reTitleBareEnvExec = regexp.MustCompile(`^\s*env\s+(?:-(?:i|u\s+\S+)\s+)*(?:exec\s+)?(?:/\S+/)?(?:agy|antigravity|antigravit|antigravi|antigrav|antigra|antigr|antig|ag|claude|claud|clau|codex|opencode|opencod|openco|openc|devin|devi|pi|sh|bash|zsh)(?:\s|$)`)
)

// CleanPromptTitle turns a raw user prompt into a clean single-line session
// title candidate, stripping system XML wrappers, upload paths, attachment
// placeholders, agent handoff envelopes, markdown fence/heading/list syntax,
// and returning "" when the cleaned prompt is a terse conversational follow-up.
func CleanPromptTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}

	// 1. Unwrap <USER_REQUEST> or strip system XML envelopes.
	if m := reTitleUserReqClosed.FindStringSubmatch(s); len(m) == 2 {
		s = m[1]
	} else if idx := strings.Index(s, "<USER_REQUEST>"); idx >= 0 {
		s = s[idx+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	} else {
		// Only strip system XML wrappers when not already inside a literal
		// <USER_REQUEST> body (so a user quoting "<SYSTEM_MESSAGE>" stays intact).
		s = reTitleSysBlock.ReplaceAllString(s, "\n")
		s = reTitleUnclosedTail.ReplaceAllString(s, "\n")
		if strings.HasPrefix(strings.TrimSpace(s), "</") {
			s = reTitleStrayClose.ReplaceAllString(s, "\n")
		}
	}

	// 2. Strip Corral upload paths, bare local image paths, and attachment placeholders.
	s = reTitleUploadPath.ReplaceAllString(s, " ")
	s = reTitleHomeImgPath.ReplaceAllString(s, " ")
	s = reTitleAttachment.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	// 3. Unwrap structured agent handoff prompts:
	//    "请接手 claude:858958eb（完善门户模型白名单需求）..." -> "完善门户模型白名单需求"
	if m := reTitleHandoffParen.FindStringSubmatch(s); len(m) == 2 {
		cand := cleanTitleLine(m[1])
		if cand != "" && !IsFollowUpPrompt(cand) {
			return cand
		}
		return ""
	}
	if loc := reTitleHandoffBare.FindStringIndex(s); loc != nil {
		rest := strings.TrimSpace(s[loc[1]:])
		rest = strings.TrimLeft(rest, "，,。.:：;；、-—– \t")
		s = strings.TrimSpace(rest)
		if s == "" {
			return ""
		}
	}

	// 4. Pick the first substantive non-fence line (skipping fenced code headers
	//    like ```ts so "ts" never becomes a title, and preferring prose outside
	//    fenced blocks).
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	inFence := false
	var proseCandidates []string
	var codeCandidates []string
	for _, rawLine := range lines {
		if reTitleFenceLine.MatchString(rawLine) {
			inFence = !inFence
			continue
		}
		cleaned := cleanTitleLine(rawLine)
		if cleaned == "" {
			continue
		}
		if inFence {
			codeCandidates = append(codeCandidates, cleaned)
		} else {
			proseCandidates = append(proseCandidates, cleaned)
		}
	}

	for _, cand := range proseCandidates {
		if !IsFollowUpPrompt(cand) {
			return cand
		}
	}
	for _, cand := range codeCandidates {
		if !IsFollowUpPrompt(cand) {
			return cand
		}
	}
	return ""
}

func cleanTitleLine(line string) string {
	s := strings.TrimSpace(line)
	if s == "" {
		return ""
	}
	// Strip markdown prefixes (heading #, blockquote >, unordered list - / * / +).
	for {
		next := reTitleMDHeading.ReplaceAllString(s, "")
		next = reTitleMDBlockquote.ReplaceAllString(next, "")
		next = reTitleMDList.ReplaceAllString(next, "")
		next = strings.TrimSpace(next)
		if next == s {
			break
		}
		s = next
	}
	// Collapse whitespace and control characters.
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	// Trim leading punctuation and trailing separator punctuation (preserving
	// trailing '?' and balanced brackets/parens in real questions).
	s = strings.TrimLeft(s, " \t:：;；,，.。!！?？·—–_|/\\")
	s = strings.TrimRight(s, " \t:：;；,，·—–_|/\\")
	s = strings.TrimSpace(s)
	return s
}

var cjkFollowUpPrefixes = []string{
	"按照你的建议", "按你的建议", "按照你说的", "按你说的", "照你说的", "按上面说的",
	"没啥问题", "没有问题", "没问题",
	"可以的", "好的", "好吧", "行吧", "可以", "收到", "确认", "同意", "认可", "明白", "了解", "知道了", "知道",
	"谢谢", "感谢", "麻烦", "帮忙", "帮我", "请你", "你来", "你就", "那就", "然后", "接着",
	"直接", "全部", "全都", "一起", "一并", "顺便", "顺手", "赶紧", "马上", "现在",
	"是的", "对的", "请", "你", "那", "先", "再", "就", "都", "好", "行", "嗯", "对", "是",
}

var cjkFollowUpActions = map[string]bool{
	"做": true, "做吧": true, "来做": true, "去做": true, "做完": true,
	"弄": true, "弄吧": true, "搞": true, "搞吧": true, "干": true, "干吧": true,
	"执行": true, "执行吧": true, "处理": true, "处理吧": true, "推进": true, "推进吧": true, "实施": true, "落地": true,
	"继续": true, "继续吧": true, "继续做": true, "继续弄": true, "继续搞": true, "继续执行": true, "继续推进": true,
	"继续你的工作": true, "继续当前工作": true, "继续当前任务": true, "继续下一步": true, "下一步": true, "往下走": true, "接着做": true, "接着来": true,
	"改": true, "改吧": true, "改一下": true, "修改": true, "修改吧": true, "修改一下": true,
	"修": true, "修一下": true, "修复": true, "修复一下": true, "调整": true, "调整一下": true, "更新": true, "更新一下": true,
	"优化": true, "优化一下": true, "补上": true, "加上": true, "去掉": true, "删掉": true,
	"开始": true, "开始吧": true, "启动": true, "动手": true, "动手吧": true, "开工": true, "开工吧": true, "来吧": true,
	"提交": true, "提交吧": true, "提交代码": true, "推送": true, "推送吧": true, "提交并推送": true, "提交推送": true,
	"合入": true, "合并": true, "commit": true, "push": true, "commit + push": true, "commit & push": true,
	"commit and push": true, "commit+push": true, "git commit": true, "git push": true,
	"部署": true, "部署吧": true, "部署一下": true, "部署到测试环境": true, "部署到测试集群": true,
	"部署到生产环境": true, "部署到生产": true, "部署到线上": true, "发测试": true, "发测试环境": true, "发生产": true,
	"发布": true, "发布吧": true, "发布一下": true, "上线": true, "上线吧": true,
	"重启": true, "重启一下": true, "重启服务": true, "删除": true, "删除吧": true, "清理": true, "清理一下": true, "回滚": true, "回滚吧": true,
	"试一下": true, "试试": true, "试试看": true, "测一下": true, "测测": true, "测试一下": true,
	"跑一下": true, "跑一遍": true, "运行一下": true, "验证": true, "验证一下": true,
	"检查": true, "检查一下": true, "核对": true, "核对一下": true, "核实": true, "核实一下": true,
	"看看": true, "看一下": true, "查一下": true, "排查一下": true, "确认一下": true,
	"复测": true, "复测一下": true, "重试": true, "重试一下": true, "再试一次": true, "再来一次": true,
	"汇报进度": true, "汇报一下进度": true, "汇报一下当前的进度": true, "汇报当前进度": true,
	"同步进度": true, "同步一下进度": true, "进度如何": true, "进度怎么样": true, "现在怎么样了": true, "怎么样了": true,
	"好了吗": true, "完了吗": true, "完成了吗": true, "搞定了吗": true,
	"整理方案": true, "整理一下方案": true, "设计方案": true, "整理和设计方案": true, "出个方案": true, "给个方案": true,
	"说说方案": true, "分析一下": true, "总结一下": true,
	"被 kill 了": true, "又被 kill 了": true, "被kill了": true, "又被kill了": true,
	"挂了": true, "又挂了": true, "断了": true, "又断了": true, "卡住了": true, "超时了": true,
}

var enFollowUpExact = map[string]bool{
	"ok": true, "okay": true, "yes": true, "yeah": true, "yep": true, "yup": true,
	"no": true, "nope": true, "nah": true, "sure": true, "fine": true, "good": true,
	"great": true, "nice": true, "cool": true, "alright": true, "all right": true,
	"sounds good": true, "looks good": true, "lgtm": true, "sgtm": true,
	"go ahead": true, "continue": true, "proceed": true, "do it": true, "do that": true,
	"carry on": true, "keep going": true, "resume": true, "start": true, "begin": true,
	"confirm": true, "confirmed": true, "approved": true, "approve": true,
	"agreed": true, "agree": true, "accept": true, "accepted": true,
	"thanks": true, "thank you": true, "thx": true, "ty": true,
	"done": true, "next": true, "retry": true, "try again": true,
	"run it": true, "test it": true, "check it": true, "fix it": true,
	"commit": true, "push": true, "commit and push": true, "commit + push": true,
	"commit & push": true, "commit+push": true, "deploy": true, "ship it": true,
	"merge": true, "merge it": true, "restart": true, "reboot": true, "delete": true, "remove": true,
	"status": true, "progress": true, "any update": true, "update me": true,
	"please continue": true, "please proceed": true, "please do": true, "yes please": true,
	"ok go ahead": true, "ok continue": true, "ok do it": true, "ok commit": true, "ok push": true, "ok deploy": true,
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func hasLetterOrHan(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func stripOuterPunct(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
}

func isFollowUpCJKClause(clause string) bool {
	c := stripOuterPunct(clause)
	if c == "" {
		return true
	}
	// Iteratively strip optional polite / transition prefixes.
	for {
		matched := false
		for _, pfx := range cjkFollowUpPrefixes {
			if strings.HasPrefix(c, pfx) {
				rest := strings.TrimLeft(c[len(pfx):], " \t，,、。.:：;；")
				c = rest
				matched = true
				break
			}
		}
		if !matched || c == "" {
			break
		}
	}
	if c == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(c))
	if cjkFollowUpActions[low] || enFollowUpExact[low] {
		return true
	}
	// Try stripping trailing modal particle ("吧"/"啊"/"呀"/"呢"/"了") on CJK action.
	for _, suf := range []string{"吧", "啊", "呀", "呢", "了"} {
		if strings.HasSuffix(low, suf) && len(low) > len(suf) {
			trimmed := strings.TrimSpace(strings.TrimSuffix(low, suf))
			if cjkFollowUpActions[trimmed] {
				return true
			}
		}
	}
	return false
}

// IsFollowUpPrompt reports whether s is a terse conversational follow-up,
// option pick, bare slash command, pure URL/path, or empty/punctuation noise
// that should not be used as a conversation title. Short domain noun titles
// ("UI", "PR", "Go", "DB", "V2", "P0", "KVM", "Corral Dev", "修复登录 403")
// return false.
func IsFollowUpPrompt(s string) bool {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return true
	}
	if reTitlePureURL.MatchString(raw) || reTitlePurePath.MatchString(raw) {
		return true
	}
	if reTitleSlashCmd.MatchString(raw) {
		return true
	}
	if reTitleHandoffBare.MatchString(raw) && !reTitleHandoffParen.MatchString(raw) {
		loc := reTitleHandoffBare.FindStringIndex(raw)
		rest := strings.TrimSpace(strings.TrimLeft(raw[loc[1]:], "，,。.:：;；、-—– \t"))
		if rest == "" || IsFollowUpPrompt(rest) {
			return true
		}
	}

	t := stripOuterPunct(raw)
	if t == "" || !hasLetterOrHan(t) {
		return true
	}
	if reTitleSingleOpt.MatchString(t) || reTitleOptionCJK.MatchString(t) || reTitleOptionEN.MatchString(t) {
		return true
	}

	runes := utf8.RuneCountInString(t)
	if hasCJK(t) {
		if runes > 24 {
			return false
		}
		// Direct match on whole phrase first (handles "你被 kill 了" / "汇报一下当前的进度").
		if isFollowUpCJKClause(t) {
			return true
		}
		// Split on clause separators (not spaces, so "commit + push" / "被 kill 了" stay intact).
		clauses := strings.FieldsFunc(t, func(r rune) bool {
			return r == '，' || r == ',' || r == '。' || r == '！' || r == '!' || r == '？' || r == '?' || r == '；' || r == ';' || r == '、'
		})
		if len(clauses) > 1 {
			for _, cl := range clauses {
				if !isFollowUpCJKClause(cl) {
					return false
				}
			}
			return true
		}
		return false
	}

	// Latin / ASCII short follow-up check (<= 40 chars).
	if len(t) > 40 {
		return false
	}
	low := strings.ToLower(strings.Join(strings.Fields(t), " "))
	if enFollowUpExact[low] {
		return true
	}
	// Comma-separated English acks like "ok, continue" / "yes, go ahead".
	clauses := strings.FieldsFunc(low, func(r rune) bool {
		return r == ',' || r == ';' || r == '!' || r == '.'
	})
	if len(clauses) > 1 {
		for _, cl := range clauses {
			cl = strings.TrimSpace(cl)
			if cl == "" {
				continue
			}
			if !enFollowUpExact[cl] && !reTitleOptionEN.MatchString(cl) {
				return false
			}
		}
		return true
	}
	return false
}

var genericTitles = map[string]bool{
	"new chat": true, "new conversation": true, "new session": true,
	"untitled": true, "untitled chat": true, "untitled conversation": true,
	"greeting": true, "oc | greeting": true, "hello": true, "hi": true,
	"chat": true, "conversation": true, "session": true,
	"claude": true, "claude code": true, "antigravity": true, "antigravity cli": true,
	"agy": true, "codex": true, "codex cli": true, "opencode": true, "devin": true, "pi": true,
	"用户要求继续": true, "继续当前任务": true, "继续当前工作": true, "继续工作": true,
	"继续任务": true, "继续执行": true, "继续操作": true, "用户请求继续": true,
	"用户确认": true, "用户同意": true, "确认继续": true,
	"新对话": true, "新会话": true, "未命名": true, "未命名对话": true,
	"问候": true, "打招呼": true, "通用对话": true, "日常对话": true,
}

// IsGenericGeneratedTitle reports whether s is a generic filler/brand title
// (e.g. "用户要求继续", "Greeting", "OC | Greeting", "New Chat", "Claude Code",
// "Antigravity CLI", "Codex") that carries no real conversation topic.
func IsGenericGeneratedTitle(s string) bool {
	t := strings.TrimSpace(s)
	t = strings.Trim(t, "\"'“”‘’`《》「」【】")
	t = strings.TrimRight(t, "。.,!！?？;；:：")
	t = strings.Join(strings.Fields(t), " ")
	if t == "" {
		return true
	}
	low := strings.ToLower(t)
	if genericTitles[low] {
		return true
	}
	if IsFollowUpPrompt(t) {
		return true
	}
	return false
}

var terminalAgentPrefixes = []string{
	"antigravity cli · ", "antigravity cli - ", "antigravity cli | ", "antigravity cli: ", "antigravity cli：",
	"antigravity · ", "antigravity - ", "antigravity | ", "antigravity: ", "antigravity：",
	"claude code · ", "claude code - ", "claude code | ", "claude code: ",
	"claude · ", "claude - ", "claude | ",
	"codex cli · ", "codex cli - ", "codex cli | ",
	"codex · ", "codex - ", "codex | ",
	"opencode · ", "opencode - ", "opencode | ", "oc | ", "oc · ", "oc - ",
	"devin · ", "devin - ", "devin | ",
	"pi · ", "pi - ", "pi | ",
}

func stripLeadingSpinners(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) ||
			(r >= 0x2800 && r <= 0x28ff) ||
			strings.ContainsRune("·✢✳✶✻✽*◐◑◒◓○●◌▶▸►•◆◇★☆", r)
	})
}

// IsShellLaunchTitle reports whether s looks like a terminal shell launch
// command (such as "cd /work/app && exec ag", "PATH=... exec claude",
// "bash -lc '...'", "exec agy", or bare agent/shell commands) rather than a
// semantic task or conversation title.
func IsShellLaunchTitle(s string) bool {
	t := stripLeadingSpinners(s)
	t = strings.Join(strings.FieldsFunc(t, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if t == "" {
		return false
	}
	if reTitleShellPath.MatchString(strings.ToLower(t)) || reTitleLaunchCmd.MatchString(t) {
		return true
	}
	return reTitleCDChain.MatchString(t) ||
		reTitleExecChain.MatchString(t) ||
		reTitleLeadingExec.MatchString(t) ||
		reTitleShellDashC.MatchString(t) ||
		reTitleEnvLaunch.MatchString(t) ||
		reTitleBareEnvExec.MatchString(t)
}

// FallbackTitleFromCwd returns the final directory name of cwd suitable as a
// clean project-name fallback title, excluding empty paths, "/", ".", "..",
// "~", and bare home directories such as "/home/<user>", "/Users/<user>", or
// "/root".
func FallbackTitleFromCwd(cwd string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(cwd), "/")
	if trimmed == "" || trimmed == "." || trimmed == ".." || trimmed == "~" {
		return ""
	}
	if trimmed == "/root" || trimmed == "/home" || trimmed == "/Users" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/home/") || strings.HasPrefix(trimmed, "/Users/") {
		parts := strings.Split(strings.TrimPrefix(trimmed, "/"), "/")
		if len(parts) <= 2 {
			return ""
		}
	}
	base := path.Base(trimmed)
	if base == "" || base == "/" || base == "." || base == ".." || base == "~" {
		return ""
	}
	return base
}

var autoWorkspaceSlugDevWords = map[string]bool{
	"fixes": true, "tests": true, "build": true, "debug": true, "clean": true,
	"patch": true, "draft": true, "setup": true, "check": true, "tools": true,
	"agent": true, "admin": true, "proxy": true, "panel": true, "modal": true,
	"inbox": true, "theme": true, "types": true, "utils": true, "hooks": true,
	"store": true, "views": true, "pages": true, "model": true, "bench": true,
	"probe": true, "audit": true, "guard": true, "merge": true, "split": true,
	"shell": true, "local": true, "cloud": true, "infra": true, "webui": true,
	"stage": true, "alpha": true, "smoke": true, "login": true, "oauth": true,
	"token": true, "cache": true, "queue": true, "route": true, "style": true,
	"table": true, "chart": true, "image": true, "video": true, "audio": true,
	"voice": true, "files": true, "hosts": true, "users": true, "roles": true,
	"certs": true, "ports": true, "locks": true, "tasks": true, "notes": true,
	"docs1": true, "phase": true,
}

// IsAutoWorkspaceSlugTitle reports whether title is a herdr auto-generated
// workspace slug matching "<cwd-base>-<5 lowercase alnum>" (e.g. "ai-zkipf",
// "corral-wbdrs"), while excluding common 5-letter English dev words so real
// branch or topic names like "api-fixes" or "web-tests" are preserved.
func IsAutoWorkspaceSlugTitle(title, cwd string) bool {
	base := FallbackTitleFromCwd(cwd)
	if base == "" {
		return false
	}
	t := strings.TrimSpace(title)
	if len(t) <= 6 || t[len(t)-6] != '-' {
		return false
	}
	prefix := t[:len(t)-6]
	suffix := t[len(t)-5:]
	if !strings.EqualFold(prefix, base) {
		return false
	}
	for i := 0; i < 5; i++ {
		c := suffix[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	if autoWorkspaceSlugDevWords[suffix] {
		return false
	}
	return true
}

// CleanTerminalAgentTitle cleans an agent pane's terminal OSC title by
// stripping leading spinners/icons and agent brand prefixes (such as
// "Antigravity CLI · ", "OC | ", "Claude Code - ", "Codex · ").
// When the remaining text is empty or a bare brand/greeting/shell/launch/path
// title, it returns ("", true). When a real topic remains, it returns
// (cleaned, false).
func CleanTerminalAgentTitle(agent, raw string) (cleaned string, bare bool) {
	t := stripLeadingSpinners(raw)
	t = strings.Join(strings.FieldsFunc(t, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if t == "" {
		return "", true
	}

	// Strip known agent prefixes (up to two passes in case of nested prefix + spinner).
	for pass := 0; pass < 2; pass++ {
		low := strings.ToLower(t)
		stripped := false
		for _, pfx := range terminalAgentPrefixes {
			if strings.HasPrefix(low, pfx) {
				t = stripLeadingSpinners(t[len(pfx):])
				t = strings.TrimSpace(t)
				stripped = true
				break
			}
		}
		if !stripped {
			break
		}
	}

	if t == "" {
		return "", true
	}
	if IsShellLaunchTitle(t) {
		return "", true
	}
	if reTitlePurePath.MatchString(t) || t == "~" {
		return "", true
	}
	if IsGenericGeneratedTitle(t) {
		return "", true
	}
	return t, false
}
