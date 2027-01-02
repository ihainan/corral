package proto

import (
	"encoding/json"
	"regexp"
	"strings"
)

// ChangelogEntry holds user-facing release notes for one corrald version.
// Keep lines plain and understandable to end users (no internal jargon).
type ChangelogEntry struct {
	Version string   `json:"version"`
	Zh      []string `json:"zh"`
	En      []string `json:"en"`
}

// defaultChangelog is maintained in corrald source and distributed with each
// release, ordered newest-first, one entry per release date ("YYYY-MM-DD", the
// date of the build stamp in "v0.2.0-workbench-YYYYMMDD-HHMMSS-<commit>"). A
// build shows the newest entry dated on or before its own date.
//
// Add or extend the entry for today whenever the helper daemon's behavior
// changes: TestChangelogCoversLatestCorraldChange fails while the newest
// change to corrald code is newer than the newest entry. (Every build was once
// shown the same "0.2.0" notes because nothing made anyone add new ones.)
var defaultChangelog = []ChangelogEntry{
	{
		Version: "2027-01-02",
		Zh: []string{
			"改进主机辅助进程在启动与热升级交接期间对 Antigravity 原生协议（ACP）会话的恢复顺序，确保待处理的授权与表单确认在交接完成前完整同步，避免偶发漏投或重复连接。",
		},
		En: []string{
			"Improved Antigravity native ACP session recovery during host helper startup and live handoff so pending permission and form requests are always restored before handoff completes, preventing intermittent missed prompts or duplicate worker connections.",
		},
	},
	{
		Version: "2026-12-31",
		Zh: []string{
			"改进 Antigravity 终端在斜杠命令自动补全列表展开时的输入框识别，避免误判或漏发；同时提升存在活跃后台任务与倒计时器时的发送校验稳定性，并优化动态计时刷新下体验评价卡片的点击响应稳定性。",
		},
		En: []string{
			"Improved Antigravity terminal input-box detection when the slash-command autocomplete menu is open, strengthened pre-send verification while background tasks and live timers are active, and stabilized experience feedback card submissions during live timer ticks.",
		},
	},
	{
		Version: "2026-12-30",
		Zh: []string{
			"新增 Antigravity 原生协议（ACP）托管与会话管理能力，支持在后台直接收发消息、同步实时进度、处理结构化授权与表单确认，并与终端模式双向切换。",
		},
		En: []string{
			"Added Antigravity native ACP session management, supporting background prompt delivery, live progress updates, structured permission and form approvals, and two-way switching with terminal mode.",
		},
	},
	{
		Version: "2026-12-29",
		Zh: []string{
			"在持续观测模式下读取 JSONL 会话日志的最后一条记录时间，避免 Claude Code 定期刷新空闲日志文件时间戳时将历史闲置会话误标为刚活跃。",
			"支持在 Antigravity 体验评价卡片中直接提交「好 / 一般 / 差 / 跳过」四个选项，而不仅限于跳过。",
		},
		En: []string{
			"Read the last record timestamp of JSONL session logs during continuous watch scans so periodic idle file timestamp touches by Claude Code no longer mark old idle sessions as newly active.",
			"Support submitting all four Antigravity experience feedback choices (Good, Fine, Bad, and Skip) directly from the feedback card instead of skip-only.",
		},
	},
	{
		Version: "2026-12-26",
		Zh: []string{
			"在主机侧智能体发现中补充采集父子智能体关联环境变量（CORRAL_PARENT_PANE、CORRAL_PARENT_TERM、CORRAL_PARENT_SESSION），使后台观测也能完整识别父子智能体谱系。",
		},
		En: []string{
			"Capture parent-child agent lineage environment variables (CORRAL_PARENT_PANE, CORRAL_PARENT_TERM, CORRAL_PARENT_SESSION) during host-side agent discovery so background observation preserves parent-child agent hierarchy.",
		},
	},
	{
		Version: "2026-12-23",
		Zh: []string{
			"改进向 Antigravity 发送消息前的空输入框核对：若终端仅发生边框或宽度重绘且输入框仍确认空白，不再误判为存在未发草稿，而会按画面刚更新处理并允许安全重试；一旦出现真实草稿或附件仍立即拦截。",
			"增强撤回 Claude Code 终端草稿时的主机侧核对：在清空输入框前按原始空格与缩进逐字比对内容，若终端里的草稿在此期间被改动（包括增删空格或缩进），立即放弃清空并保留内容。",
		},
		En: []string{
			"Improved pre-send empty-input verification for Antigravity: when the terminal only redraws its frame or width while the input box remains provably empty, the host helper reports a transient screen update instead of a false draft conflict so a safe retry can succeed, while real drafts or attachments are still blocked immediately.",
			"Strengthened host-side verification when withdrawing a Claude Code terminal draft: input-box text is now checked verbatim including spaces and indentation before clearing, so any edit in the terminal aborts clearing and preserves the draft.",
		},
	},
	{
		Version: "2026-12-22",
		Zh: []string{
			"升级 Antigravity 终端的输入框与安全门禁核对：兼容窄屏下中断提示、压缩取消提示及展开态附件列表的折行显示；存在折叠草稿行或已附加媒体时不再误判为空输入框；为中断、面板关闭 Esc 与立即发送增加发键前实时画面核对，防止面板或审批切换瞬间误按；同时补齐新审批标题与子智能体只读视图的排除规则。",
			"识别 Antigravity 终端对多行或超长单行粘贴内容的折叠占位显示以及输入框首行内联的向上折叠行提示，并将粘贴后、提交前的门禁收口为核对进程归属、普通输入态提示符、无审批或弹窗遮挡以及输入框非空四项硬安全不变量，避免因折叠占位、折行或媒体附件芯片触发误拦。",
		},
		En: []string{
			"Upgraded Antigravity terminal input-box and send-gate verification: handles narrow-width wrapped interrupted/compaction headers and expanded attachment rows, treats folded draft lines and attached media as non-empty so new messages cannot overwrite them, adds live pre-send screen gates for interrupt, panel Escape, and send-now actions so rapid UI transitions cannot misdeliver keys, and expands exclusions for new approval prompts and read-only subagent views.",
			"Recognizes Antigravity terminal collapsed paste placeholders and inline scrolled-up fold indicators on the prompt row, and aligns post-paste pre-submit checks on four hard safety invariants (foreground process identity, normal chat prompt chevron, no active approval/modal/subagent view, and non-empty draft box) so collapsed chips, wrapped lines, or media attachments no longer trigger false rejections.",
		},
	},
	{
		Version: "2026-12-21",
		Zh: []string{
			"当 Antigravity 终端在回合结束后弹出体验反馈问卷时，主机辅助进程会在发送对话消息或切换权限模式前自动跳过该问卷并恢复输入框，兼容窄屏折行状态栏，无需切回终端手动处理。",
		},
		En: []string{
			"When Antigravity displays its post-turn experience feedback prompt in the terminal, the host helper now automatically skips it and restores the input box before sending chat messages or switching permission modes, including on narrow wrapped status bars.",
		},
	},
	{
		Version: "2026-12-20",
		Zh: []string{
			"主机辅助进程默认启用基于日志调用编号的严格审批核对，在向 Claude Code 与 Codex 终端发送审批按键前逐字确认当前待决调用仍未变化，并移除了旧版基于屏幕折行文本的匹配路径，进一步防止审批界面切换瞬间发生误按。",
			"主机辅助进程升级 Antigravity 终端屏幕抓取与核对能力：抓屏窗口扩至 90 行，支持识别带上下文百分比的顶部分隔线、输入框附属头行及真彩色灰字占位符，并新增内联草稿发送/清空核对门禁，同时在进程定位中排除非交互子命令与网页服务参数。",
		},
		En: []string{
			"The host helper now enforces strict log call-ID verification by default before sending approval keys to Claude Code and Codex terminals, confirming the exact pending call is still active and retiring the legacy screen-wrap text matching path so rapid prompt transitions cannot trigger unintended key presses.",
			"Upgraded Antigravity terminal screen capture and verification in the host helper: expanded capture to 90 lines, added support for context-percentage top dividers, auxiliary input headers, and truecolor grey placeholders, added an inline draft send/clear verification gate, and excluded non-interactive subcommands and web-hub flags during process detection.",
		},
	},
	{
		Version: "2026-12-19",
		Zh: []string{
			"主机辅助进程在收到缺少窗格或工作区列表的不完整 herdr 会话快照时，会直接忽略该次异常快照并保留原有状态，避免将仍在运行的智能体误判为已退出。",
			"主机辅助进程不再代为向 Antigravity 和 Devin 的终端发送审批菜单按键，此类审批需在终端内完成；普通对话发送与模式切换保持不变。",
			"新增对 Devin 命令审批钩子（PermissionRequest 与 PostToolUse）的独立处理能力：仅接管由 Corral 启动且通过身份核验的 Devin 会话，网页无在线连接时立即空退，网页可提交窗口为 600 秒、辅助进程最多持有 630 秒后以空输出交还给 Devin 终端处理，在写完并关闭标准输出后单独上报送达确认，且在执行参数与审批内容不一致时立即熔断并撤销待决卡片。",
		},
		En: []string{
			"When the host helper receives an incomplete herdr session snapshot missing the panes or workspaces list, it now ignores that malformed snapshot and preserves the previous state so running agents are not falsely marked as exited.",
			"The host helper no longer sends approval-menu keys to Antigravity or Devin terminals—those approvals must be completed directly in the terminal—while normal chat input and mode switching remain unchanged.",
			"Added dedicated handling for Devin command-approval hooks (PermissionRequest and PostToolUse): only Corral-launched Devin sessions passing identity binding checks are intercepted; requests release back to Devin's terminal with empty output immediately when no web client is online, after the 600-second web submit window closes, or at the 630-second helper hold limit; delivery confirmation is reported separately only after stdout is written and closed; and any mismatch between PostToolUse input and the approved request immediately trips the host circuit breaker and revokes pending cards.",
		},
	},
	{
		Version: "2026-12-18",
		Zh: []string{
			"启用审批回执或新版屏幕核对时，主机辅助进程改为按原样精确比对审批调用编号，避免空白字符差异导致误判；未开启相关开关时保持既有核对行为不变。",
		},
		En: []string{
			"When approval receipts or the updated screen verification are enabled, the host helper now matches approval call IDs verbatim so whitespace differences cannot cause misreads; when those switches are off, existing verification behavior is unchanged.",
		},
	},
	{
		Version: "2026-12-16",
		Zh: []string{
			"向 Claude Code 发送斜杠命令后，若终端画面正好处于重绘中途、命令补全面板尚未画完，主机组件不再只读一帧就放弃发送，而会在短时间内复看画面（最多约 300 毫秒），待面板出现后正常关闭并发送命令；复看期间每次仍会核对窗格归属且绝不误发给审批或提问界面。",
		},
		En: []string{
			"After pasting a slash command into Claude Code, if the terminal happens to be mid-redraw and the command completion palette has not finished drawing yet, the host helper no longer gives up on a single capture; it now rechecks briefly (up to about 300 ms) so the palette is dismissed and the command is sent once ready, while still re-verifying pane ownership and refusing immediately if an approval or question prompt appears.",
		},
	},
	{
		Version: "2026-12-15",
		Zh: []string{
			"在卡片上修改 Claude Code 提问里终端中已输入但未提交的草稿时，主机辅助进程会在清空前核对光标仍在草稿行且题目未变，并支持逐行清空多行折行草稿。",
			"主机组件更新失败、恢复到旧版本时，随后立即重新连接的客户端不再被一并断开。",
			"发送斜杠命令（包括菜单里的 /compact）并按下 Escape 关闭补全面板后，主机组件改为轮询确认面板已关闭、焦点回到主输入框且输入框里仍是原命令（最多约 2 至 3 秒）再发送回车，不再在固定 300 毫秒后直接放弃；单次发送最多只按一次 Escape，等待期间若输入框内容被改动或出现审批、提问等其他界面会立即停止，绝不误发回车。",
		},
		En: []string{
			"When editing an unsent terminal draft in a Claude Code question card, the host helper now verifies the cursor is still on the draft row for the same question before clearing, and supports clearing wrapped multi-line drafts line by line.",
			"When a host helper update fails and the old version resumes, a client that reconnects right away is no longer disconnected along with the old connections.",
			"After sending Escape to close Claude Code's slash-command completion palette (including menu commands such as /compact), the host helper now polls up to 2–3 seconds to confirm the palette has closed, focus is back on the main input, and the input box still holds the command before pressing Enter instead of giving up after a fixed 300 ms wait; Escape is sent at most once per send, and if the input box was modified or an approval/question prompt appears while waiting, it refuses immediately without pressing Enter.",
		},
	},
	{
		Version: "2026-12-14",
		Zh: []string{
			"主机辅助进程在保留旧版本目录和清理重试结果时，遇到时间相同的条目改为按名称或编号确定先后，每次清理保留的内容一致。",
		},
		En: []string{
			"When the host helper keeps older version directories and prunes retry results, entries with the same time are now ordered by name or ID, so every cleanup keeps the same items.",
		},
	},
	{
		Version: "2026-12-13",
		Zh: []string{
			"在卡片上用数字键回答审批或选择题时，主机组件会核对这个数字对应的正是你点的那个选项；勾选多选题的选项前会重新读一次屏幕，确认光标仍在菜单上，避免数字被输入到文本框里。",
			"主机辅助进程新增对菜单最终核对（数字键提交前重读、多选勾选状态校验、滚动菜单识别，以及 Codex 计划正文完整核对）的能力声明；当网关先于主机组件升级时，需要对应核对的回复会自动走带完整校验的 SSH 路径而不会跳过检查，升级主机组件后即切换为本机核对。",
			"主机辅助进程在定位对话进程时会一并上报本机启动标识，让网关重启后仍能准确确认 Claude Code 会话归属同一主机与同一进程，避免误判会话冲突。",
			"先升级主机辅助进程、后升级网关时，旧版网关发来的不带选项目标的数字键回复也会在发键前重新核对实时菜单（无法识别则拒绝，不再跳过最终校验）；窄窗格里上下翻页浏览 Claude Code 单选/多选选项时，可见范围随光标滚动变化不再误判为题目变化而中断。",
			"收紧卡片回答 Claude Code 提问（AskUserQuestion）与审批时的屏幕核对：两次读屏间哪怕只是题目或选项的行内空格个数变化，内容哈希也会立刻察觉并拒绝发送按键；题签的行内空格按原样核对，同时校验调用的单选/多选属性与屏幕复选框一致；切换题签后的后续按键也会对照最新画面重新核验。",
			"兼容新版 Codex（0.177+）信任与启动菜单底栏的 `^c quit` 快捷键提示，使主机侧菜单核对能稳定识别并验证目标选项。",
			"主机辅助进程在定位 Claude Code 进程时会顺带读取其会话文件中的消息名（name），不增加额外文件读取，供智能体详情页展示与复制。",
		},
		En: []string{
			"When a card answers an approval or choice with a digit key, the host helper checks that the digit is the option you clicked; before ticking a multi-select choice it reads the screen again to make sure the cursor is still on the menu, so the digit cannot land in a text box.",
			"The host helper now advertises support for final menu verification (re-reading before digit replies, checking multi-select checkbox state, recognizing scrolled menus, and comparing the full Codex plan body); when the gateway is upgraded ahead of an older host helper, replies requiring these checks automatically use the fully verified SSH path instead of skipping them, and switch back to host-side checks once the helper is updated.",
			"The helper daemon now reports the host kernel boot ID when locating conversation processes so the gateway can confirm a Claude Code session belongs to the same host boot and process after a gateway restart instead of falsely reporting a session conflict.",
			"When the host helper is upgraded ahead of an older gateway, legacy digit replies that omit the option target still re-verify the live menu before pressing the digit (and refuse fail-closed if unreadable); navigating narrow scrolled Claude Code single-select or multi-select menus across viewport shifts no longer falsely aborts as a prompt change.",
			"Tightened screen verification when answering Claude Code questions (AskUserQuestion) and approvals from cards: content hashes now preserve intra-line whitespace so even an intra-line space change between screen reads is caught before pressing Enter, question tab headers require exact intra-line spacing, single-select vs. multi-select checkboxes must match the pending call, and follow-up keys after switching tabs re-verify against the live tab.",
			"Recognized the `^c quit` footer hint in newer Codex (0.177+) trust and startup menus so host-side menu verification parses and checks the highlighted option reliably.",
			"The helper daemon now extracts Claude Code's session message name (`name`) from the session JSON it already reads during process location, with no extra file reads, so agent details can display and copy it.",
		},
	},
	{
		Version: "2026-12-11",
		Zh: []string{
			"在卡片上回答 Claude Code 的审批时，长命令、长路径、网址、搜索词或问题被 Claude Code 在提示框内自动折行，不再被误判为与智能体要执行的内容不一致而拒绝。现在会按绘制该提示的 Claude Code 版本重新排版预期内容，与屏幕逐行一致才放行；内容哪怕只差一个字符仍会拒绝。",
			"回答提问（AskUserQuestion）时，问题按屏幕宽度重新排版后必须逐行一致，每个选项的标签和说明必须正是屏幕上它自己的那几行，「Review your answers」页必须列出全部问题。",
			"文件类审批只认提示框里的完整路径，问句里的文件名、折行路径中的某一行、路径下方显示的文件内容都不再算数；网址必须是框内的第一个字段。",
			"复核页里折到第二行的答案（包括以「- 」开头的）不再被当成多出来的一道题；与内置的「Type something else」「Chat about this」同名的选项，无论是最后一项还是带说明，都不再被误删；被「…」截断的问题必须占满整行；顶部被截掉、从空行开始的命令框总会把这个空行一并核对。",
		},
		En: []string{
			"Answering a Claude Code approval from a card no longer fails as not matching what the agent is about to run when Claude Code wraps a long command, path, URL, search query or question inside its prompt box. The expected value is redrawn the way the Claude Code version that drew the prompt wraps it and must match the screen row by row; a value that differs by one character is still refused.",
			"When answering a question (AskUserQuestion), the question redrawn at the screen's width must match row by row, each choice's label and description must be exactly its own rows on screen, and the Review page must list every question.",
			"A file approval is bound to the full path in the prompt box: the file name in the question, one row of a wrapped path, or the file contents shown below the path no longer count; a URL must be the box's first field.",
			"On the Review page an answer that wraps onto a second row, even one starting with \"- \", is no longer counted as another question; a choice named like the built-in \"Type something else\" or \"Chat about this\" is no longer dropped, whether it is the last choice or has a description; a question cut with \"…\" must fill its row; a command box cut at the top that starts on a blank row always has that row checked.",
		},
	},
	{
		Version: "2026-12-10",
		Zh: []string{
			"辅助进程热更新后，在主机上偶尔显示为名为「6」的进程，按名字查找 corrald 会找不到。现在无论更新方式如何，进程名都稳定显示为 corrald。",
		},
		En: []string{
			"After a hot update the helper daemon was now and then listed on the host as a process named \"6\", so looking for corrald by name missed it. It is now always named corrald.",
		},
	},
	{
		Version: "2026-12-09",
		Zh: []string{
			"Claude Code 2.1.340 在自动模式下遇到看不懂的命令时会弹出带倒计时的确认框，窗格较矮时框的顶部会被截掉。现在卡片能认出这种确认框，注明命令被收起，并显示倒计时；在卡片或终端面板里选「是」都能生效，不会因为倒计时在走而被当成画面已变化。",
			"主机辅助进程新增对截断确认框语义核对的能力声明；网关升级后如果主机还运行旧版辅助进程，会自动回退到带实例核对的安全路径，不再误拒这类截断卡片，升级辅助进程后即切换为本机语义核对。",
		},
		En: []string{
			"Claude Code 2.1.340 asks with a countdown before a command it cannot read in auto mode, and in a short pane the top of that dialog is cut off. The card now recognizes it, says the command is partly hidden and shows the countdown; choosing Yes on the card or in the terminal panel goes through instead of being refused because the countdown moved.",
			"The helper daemon now advertises support for semantic verification of top-clipped approval prompts; an upgraded gateway falls back safely to instance-checked SSH replies against older helper daemons instead of falsely refusing clipped cards, and uses host-side semantic verification once the helper is updated.",
		},
	},
	{
		Version: "2026-12-08",
		Zh: []string{
			"Claude Code 的「检查你的答案」页面在输入框边框里显示会话名时，不再被当成无法识别的画面而转到终端，可以直接在卡片上提交。",
			"从终端回退卡片回答 Claude Code 审批前，会额外核对卡片上的命令或文件路径与日志里实际等待执行的调用一致，不一致时拒绝发送按键。",
			"子智能体转到终端的审批记录严格绑定到原请求实例，不会被后续出现的同命令请求误用。",
			"Codex 文件改动过大而省略差异时，会在卡片里明确提醒改动未展示差异，并保留带首尾空格的原始文件路径。",
			"网页和主机组件识别提问、审批与确认页面时改用同一套规则：窄屏折行、带标题或虚线的边框、末尾的「还有几行」提示都能认出来，显示成卡片；确实认不出的画面仍转到终端。",
			"安装和更新辅助进程时，会在真正执行和复制的文件句柄上再次核对校验和，不匹配会立即中止并清理临时目录。",
			"共享连接除了核对家目录令牌，还会核对主机本地运行时令牌、系统启动标识和主机名，避免共享主目录的克隆主机串连或互相改写状态。",
			"打开窗格发送锁与安装锁时不再在异常管道文件上卡住，并校验锁文件属主为当前用户。",
			"连接 OpenCode 本机服务前，先确认监听端口属于被跟踪的 OpenCode 进程并识别协议，不向未识别服务发送凭据。",
			"加固安装清理的完整性与跨架构权限清单核验，以主机实时启动标识与在线实例身份稳定识别共享连接与失败记录，并避免单条记录审批超限影响同机其他记录的 OpenCode 卡片。",
		},
		En: []string{
			"Claude Code's Review your answers page no longer falls back to the terminal when the session name is shown in the input box border; you can submit it from the card.",
			"Before sending keys from a Claude Code screen fallback card, the helper now checks that the command or file path shown matches the actual pending call in the session log, refusing on mismatch.",
			"Subagent approval records moved to the terminal now stay bound to their original request instance and cannot be reused by a later request with the same command.",
			"When a Codex file change is too large to include its diff, the helper flags the omitted diff so the card warns clearly, and preserves raw file paths with leading or trailing spaces.",
			"The web page and the host component now recognise question, approval and review screens with one shared set of rules: wrapped lines on narrow terminals, titled or dashed borders and a trailing \"more lines\" hint no longer push the screen to the terminal; screens that really can't be read still go there.",
			"During install and update, the helper re-verifies the binary's SHA-256 on the exact opened file descriptor before executing or copying it, aborting and cleaning up staging files on mismatch.",
			"Shared connections now also verify a non-shared local runtime token, kernel boot ID, and hostname so cloned machines sharing an NFS home directory never share a daemon connection or overwrite each other's state.",
			"Pane send locks and lifecycle locks open non-blockingly without hanging on FIFOs and verify the lock file is owned by the current user.",
			"Before sending credentials to a local OpenCode service, the helper verifies the listening port belongs to a tracked OpenCode process and identifies the OpenCode protocol first.",
			"Hardened staged cleanup integrity and per-architecture manifest verification, anchored shared connections and failed-release records on live host boot and instance identity, and isolated OpenCode approval cap overflow to the affected host record.",
		},
	},
	{
		Version: "2026-12-07",
		Zh: []string{
			"从 Corral 启动的 Claude Code，提问和工具审批直接通过它的审批接口送到网页，卡片显示要批准的全部内容；在终端里先回答，网页上的卡片会自动收起。",
			"子智能体的审批也能在网页上回答；等待多久转到终端可在「设置 → 对话与智能体」里调整。",
			"新版本如果只新增低风险的读取范围，会自动更新并告诉你新增了什么；需要更多权限时，会在页面顶部请你确认。",
			"Claude Code 写好计划后，可以在网页上直接看到完整计划并选择批准方式，或附上意见让它继续规划。",
			"把主机上的辅助进程换成网关的版本后，主机重启也会保持这个版本。",
			"Codex 要运行命令、改文件或向你提问时，网页上会出现对应的卡片，可以允许、本会话都允许、拒绝或取消本轮；这需要你在主机页同意新增的两项 Codex 权限。",
			"OpenCode 2.x 需要权限确认或填写提问表单时，网页上会出现对应的结构化卡片，可以允许一次、总是允许、拒绝或提交表单；这需要你在主机页同意新增的 OpenCode 权限。",
			"修复在 herdr 里给 Devin、Antigravity、OpenCode 发消息时提示「没在终端里看到输入框」而发不出去的问题。",
		},
		En: []string{
			"For Claude Code started from Corral, questions and tool approvals now reach the page through its approval hook, and the card shows everything being approved. Answering in the terminal first closes the card.",
			"Subagent approvals can be answered on the page too; how long they wait before moving to the terminal is set in Settings → Chat & Agents.",
			"A release that only adds low-risk read access now updates automatically and tells you what was added; one that needs more asks you at the top of the page.",
			"When Claude Code finishes a plan, the page shows the whole plan and lets you approve it the way the terminal does, or send feedback and keep planning.",
			"After replacing the host's helper daemon with the gateway's version, host restarts keep that version.",
			"When Codex wants to run a command, change files or ask you something, the page shows a card to allow it, allow it for the session, decline, or cancel the turn. This needs your OK for two new Codex permissions on the host page.",
			"When OpenCode 2.x asks for permission or shows a question form, the page displays a structured card to allow once, always allow, reject, or submit the form. This needs your OK for the new OpenCode permissions on the host page.",
			"Fixed messages to Devin, Antigravity and OpenCode in herdr being refused because their input box was \"not seen\".",
		},
	},
	{
		Version: "2026-12-06",
		Zh: []string{
			"回答卡片按提问本身核对，状态栏、计时器和后台任务的变化不再被误认为「屏幕已变化」而拒绝回答。",
			"支持自定义 tmux socket 和任意会话名。",
			"只有确认是同一台机器时，才共享辅助进程的连接。",
		},
		En: []string{
			"Answer cards are checked against the question itself, so status bars, timers and background tasks no longer cause a \"screen changed\" refusal.",
			"Custom tmux sockets and any session name are supported.",
			"A helper daemon connection is shared only when the machine is confirmed to be the same one.",
		},
	},
	{
		Version: "2026-12-05",
		Zh: []string{
			"Claude Code 审批的倒计时在主机上核对，倒计时中的提问也能可靠回答。",
			"对 tmux 窗格归属的检查更严格，找不到可信的 tmux 时会安全地退回原来的方式。",
		},
		En: []string{
			"Claude Code approval countdowns are checked on the host, so prompts with a countdown are answered reliably.",
			"Stricter checks that a tmux pane belongs to you; without a trusted tmux binary it falls back safely.",
		},
	},
	{
		Version: "2026-12-02",
		Zh: []string{
			"可以在对话页直接操作 Devin：发消息、中断、回答审批、切换模型和推理强度。",
			"支持只读查看 Pi 智能体的会话。",
			"自动识别主机上已安装的智能体，新建时可以先选模型。",
		},
		En: []string{
			"Devin can be driven from the chat page: send, interrupt, answer approvals, switch model and reasoning effort.",
			"Pi agent sessions can be viewed (read-only).",
			"Agents installed on the host are detected, and a model can be picked when starting one.",
		},
	},
	{
		Version: "2026-11-29",
		Zh: []string{
			"智能体需要你时，即使没有打开浏览器也会收到通知；断线重连后不会重复提醒。",
		},
		En: []string{
			"You are notified when an agent needs you even with no browser open, without repeats after a reconnect.",
		},
	},
	{
		Version: "2026-11-28",
		Zh: []string{
			"向智能体发送消息和回答审批卡片改由辅助进程执行，响应更快。",
			"智能体对话和状态变化实时推送到页面，减少等待与重复刷新。",
			"卸载只删除辅助进程自己创建的文件，也绝不运行未经校验的程序。",
		},
		En: []string{
			"Sending messages and answering approval cards now run through the helper daemon for faster responses.",
			"Agent conversation and status changes push to the page in real time, reducing wait time and repeated refreshes.",
			"Removing it deletes only the files it created, and it never runs a binary that has not been verified.",
		},
	},
}

// Changelog returns a defensive copy of the built-in corrald changelog
// (ordered newest-first).
func Changelog() []ChangelogEntry {
	out := make([]ChangelogEntry, len(defaultChangelog))
	for i, e := range defaultChangelog {
		out[i] = ChangelogEntry{
			Version: e.Version,
			Zh:      append([]string(nil), e.Zh...),
			En:      append([]string(nil), e.En...),
		}
	}
	return out
}

// MarshalChangelog encodes a changelog slice as JSON.
func MarshalChangelog(entries []ChangelogEntry) ([]byte, error) {
	if entries == nil {
		entries = []ChangelogEntry{}
	}
	return json.Marshal(entries)
}

// NormalizeVersion strips a leading "v" and any git-describe suffix
// (e.g. "v0.2.0-5-g1f9a7f0-dirty" -> "0.2.0") for changelog version matching.
func NormalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	if idx := strings.IndexByte(v, '-'); idx > 0 {
		// Keep base version before git-describe or pre-release suffix.
		base := v[:idx]
		if strings.ContainsRune(base, '.') {
			v = base
		}
	}
	return v
}

func versionMatches(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return NormalizeVersion(a) == NormalizeVersion(b)
}

var (
	buildStampDate = regexp.MustCompile(`-(\d{4})(\d{2})(\d{2})-\d{6}-`)
	entryDate      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// BuildDate is the release date ("YYYY-MM-DD") in a build stamp such as
// "v0.2.0-workbench-20261207-111238-23113366" (or "0.2.0-e2e-..." builds made
// the same way); "" when v carries none.
func BuildDate(v string) string {
	m := buildStampDate.FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	return m[1] + "-" + m[2] + "-" + m[3]
}

// entryIndex is the index of the entry describing version v: for a dated build,
// the newest entry dated on or before the build; otherwise the entry whose
// version matches. -1 when there is none.
func entryIndex(entries []ChangelogEntry, v string) int {
	if strings.TrimSpace(v) == "" {
		return -1
	}
	if d := BuildDate(v); d != "" {
		for i, e := range entries {
			if entryDate.MatchString(e.Version) && e.Version <= d {
				return i
			}
		}
		return -1
	}
	for i, e := range entries {
		if versionMatches(e.Version, v) {
			return i
		}
	}
	return -1
}

func hasNotes(e ChangelogEntry) bool {
	for _, s := range e.Zh {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	for _, s := range e.En {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// FilterChangelog selects the entries to display for a user opening the
// changelog at currentVersion given the last version they previously viewed
// (lastSeenVersion, empty if never viewed).
//
// Rules:
//   - entries is ordered newest-first.
//   - Versions without any notes are never emitted (no empty entries).
//   - When currentVersion matches an entry in entries, entries newer than
//     currentVersion are excluded; if currentVersion is not found (e.g. "dev"
//     or a version with no notes), all available entries up to the latest
//     documented version are eligible without fabricating an empty entry.
//   - When lastSeenVersion matches an entry:
//   - all eligible entries strictly newer than lastSeenVersion are included;
//   - if currentVersion itself has notes, it is always included even if
//     lastSeenVersion == currentVersion (so reopening from host settings
//     still shows the current version's notes).
//   - if currentVersion has no entry in entries (e.g. "dev") and
//     lastSeenVersion matches the latest entry, that latest entry is shown
//     so the user still sees the current version's notes when reopening.
func FilterChangelog(entries []ChangelogEntry, currentVersion, lastSeenVersion string) []ChangelogEntry {
	if len(entries) == 0 {
		return []ChangelogEntry{}
	}
	// Locate the entries for currentVersion and lastSeenVersion.
	currentIdx := entryIndex(entries, currentVersion)
	startIdx := 0
	if currentIdx >= 0 {
		startIdx = currentIdx
	}
	seenIdx := entryIndex(entries, lastSeenVersion)

	// If neither currentVersion nor lastSeenVersion matched an entry (e.g. an
	// undocumented build version reopened after already viewing it), show only
	// the newest entry that has notes instead of replaying old history.
	if currentIdx == -1 && seenIdx == -1 && versionMatches(currentVersion, lastSeenVersion) {
		for _, e := range entries {
			if hasNotes(e) {
				return []ChangelogEntry{cleanChangelogEntry(e)}
			}
		}
		return []ChangelogEntry{}
	}

	var out []ChangelogEntry
	for i := startIdx; i < len(entries); i++ {
		if seenIdx >= 0 && i >= seenIdx {
			// Include the current version itself if the user already saw it and
			// explicitly reopened changelog.
			if i == startIdx && (currentIdx == i || (currentIdx == -1 && i == 0 && versionMatches(entries[i].Version, lastSeenVersion))) {
				if hasNotes(entries[i]) {
					out = append(out, cleanChangelogEntry(entries[i]))
				}
			}
			break
		}
		if hasNotes(entries[i]) {
			out = append(out, cleanChangelogEntry(entries[i]))
		}
	}
	if out == nil {
		return []ChangelogEntry{}
	}
	return out
}

func cleanChangelogEntry(e ChangelogEntry) ChangelogEntry {
	clean := func(xs []string) []string {
		var r []string
		for _, s := range xs {
			if t := strings.TrimSpace(s); t != "" {
				r = append(r, t)
			}
		}
		return r
	}
	return ChangelogEntry{
		Version: strings.TrimSpace(e.Version),
		Zh:      clean(e.Zh),
		En:      clean(e.En),
	}
}
