import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// Provide minimal browser globals for loading i18n.ts in Node 20.
if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}
// Load real i18n dictionary (both zh-CN and en) by transpiling i18n.ts without DOM dependencies.
const i18nSrc = readSrc('../src/i18n.ts')
const i18nUrl = toDataUrl(transpile(i18nSrc))
const i18nMod = await import(i18nUrl)
const tZh = (k, p) => {
  i18nMod.setLang('zh-CN')
  return i18nMod.t(k, p)
}
const tEn = (k, p) => {
  i18nMod.setLang('en')
  return i18nMod.t(k, p)
}

// Load pure modules for behavioral unit tests.
const bgTaskFormatUrl = toDataUrl(transpile(readSrc('../src/terminal/bgTaskFormat.ts')))
const stepFormatUrl = toDataUrl(transpile(readSrc('../src/terminal/stepFormat.ts')))
const interruptDraftUrl = toDataUrl(transpile(readSrc('../src/terminal/interruptDraft.ts')))
const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
const pickerNavUrl = toDataUrl(transpile(readSrc('../src/terminal/pickerNav.ts')))
const paletteLogicUrl = toDataUrl(
  transpile(readSrc('../src/paletteLogic.ts')).replace(/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`),
)
const screenDecorUrl = toDataUrl(transpile(readSrc('../src/terminal/screenDecor.ts')))
const wrapWidthUrl = toDataUrl(transpile(readSrc('../src/terminal/wrapWidth.ts')))
const askScreenUrl = toDataUrl(
  transpile(readSrc('../src/terminal/askScreen.ts'))
    .replace(/from\s+['"]\.\/screenDecor['"]/, `from '${screenDecorUrl}'`)
    .replace(/from\s+['"]\.\/wrapWidth['"]/, `from '${wrapWidthUrl}'`),
)
const menuUrl = toDataUrl(transpile(readSrc('../src/terminal/menu.ts')).replace(/from\s+['"]\.\/screenDecor['"]/, `from '${screenDecorUrl}'`))
const sessionNameUrl = toDataUrl(
  transpile(readSrc('../src/terminal/sessionName.ts')).replace(
    /from\s+['"]\.\.\/i18n['"]/,
    `from '${i18nUrl}'`,
  ),
)
const tmuxRowUrl = toDataUrl(
  transpile(readSrc('../src/terminal/tmuxRow.ts'))
    .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenUrl}'`)
    .replace(/from\s+['"]\.\/menu['"]/, `from '${menuUrl}'`),
)
const agentsUrl = toDataUrl(
  transpile(
    readSrc('../src/terminal/agents.ts')
      .replace("import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]')
      .replace(
        "import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'",
        'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}',
      )
      .replace(
        /import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/,
        'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, nextPollDelay: (ms) => ms, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false',
      )
      .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
      .replace(
        "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
        'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
      )
      .replace(
        /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
        'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
      ),
  )
    .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
    .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
    .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`),
)

const { formatRunningWorkSummary, formatWorkPanelKindLabel, formatTasksSummary } = await import(bgTaskFormatUrl)
const { summarizeFoldSteps } = await import(stepFormatUrl)
const { isExitedTurn, convoExitedAt } = await import(interruptDraftUrl)
const { reconcileAgentStatus, resolveHerdrKeptOverlay } = await import(sideStateUrl)
const { rankSearchMatches, searchMatchRank } = await import(pickerNavUrl)
const { resolveInitialAgentSession } = await import(paletteLogicUrl)
const { agentDisplayName, fallbackAgentTitle, tmuxRowTitle } = await import(tmuxRowUrl)
const { persistAgentTitle, readPersistedAgentTitle, rowTitle, unifiedAgentTitle } = await import(agentsUrl)

const convoSrc = readSrc('../src/terminal/Conversation.tsx')
const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
const agentTabsSrc = readSrc('../src/pages/agentTabs.tsx')
const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
const settingsSrc = readSrc('../src/pages/Settings.tsx')
const convoRailSrc = readSrc('../src/terminal/convoRail.tsx')
const convoItemsSrc = readSrc('../src/terminal/convoItems.ts')
const uiSrc = readSrc('../src/components/ui.tsx')
const appSrc = readSrc('../src/app.tsx')
const terminalCss = readSrc('../src/styles/terminal.css')
const appCss = readSrc('../src/styles/app.css')

// --- 027: "会话" disambiguated into 对话 (agent history) / 会话 (tmux/herdr) / 登录状态 (sign-in) ---
{
  assert.equal(tZh('settings.account.session'), '登录状态')
  assert.equal(tEn('settings.account.session'), 'Sign-in')

  assert.equal(tZh('newAgent.resume'), '继续这个对话')
  assert.equal(tEn('newAgent.resume'), 'Resume conversation')
  assert.equal(tZh('newAgent.old'), '以前的对话')
  assert.equal(tEn('newAgent.old'), 'Earlier conversations')
  assert.equal(tEn('newAgent.where'), 'Start in session')
  assert.equal(tZh('convo.copySession'), '复制对话 ID')
  assert.equal(tEn('convo.copySession'), 'Copy conversation ID')
  assert.equal(tZh('convo.lineage.link'), '挂到其他对话下…')
  assert.equal(tEn('convo.lineage.link'), 'Link under another conversation…')

  assert.doesNotMatch(i18nSrc, /'Take it up'/)
  assert.doesNotMatch(i18nSrc, /'Sessions of before'/)
}

// --- 028: Disambiguate rename items, remove duplicate pin icon in row menu, collapse infrequent items into "More" submenu ---
{
  assert.equal(tZh('rename.item'), '重命名工作区/窗格…')
  assert.equal(tEn('rename.item'), 'Rename workspace / pane…')
  assert.equal(tZh('ops.rename.item'), '改对话标题…')
  assert.equal(tEn('ops.rename.item'), 'Rename conversation…')
  assert.equal(tZh('menu.moreSub'), '更多')
  assert.equal(tEn('menu.moreSub'), 'More')

  // ui.tsx supports drill-down submenus on MenuItem / MenuLayer
  assert.match(uiSrc, /submenu\?:\s*\(MenuItem \| null\)\[\]/)
  assert.match(uiSrc, /aria-haspopup=\{hasSub \? 'menu' : undefined\}/)

  // Conversation.tsx wires moreSub into a "More" submenu
  assert.match(convoSrc, /label:\s*t\('menu\.moreSub'\)/)
  assert.match(convoSrc, /submenu:\s*subItems/)

  // AgentsChat.tsx moves copySession / link / unlink / ports / code / share into moreSub
  assert.match(agentsChatSrc, /const moreSub = \(\): \(MenuItem \| null\)\[\] => \[[\s\S]*?copySessionItem\(cur\)[\s\S]*?linkItem\(cur\)[\s\S]*?t\('ports\.title'\)/)
  assert.match(agentsChatSrc, /moreSub=\{moreSub\}/)

  // Sidebar row menu no longer puts "固定标签" (Pin icon) beside "置顶" (Pin icon)
  assert.doesNotMatch(agentsChatSrc, /t\('agentTabs\.pin'\)/)
  // Tab context menu uses BookmarkCheck instead of Pin for "固定标签"
  assert.match(agentTabsSrc, /label:\s*t\('agentTabs\.pin'\),\s*icon:\s*<BookmarkCheck size=\{16\} \/>/)
}

// --- 032: Separate counts for subagents vs background commands + consistent "子智能体" terminology ---
{
  // Waiting on 1 subagent with 2 background commands -> explicitly counts both types
  const mixed = [
    { kind: 'agent' },
    { kind: 'cmd' },
    { kind: 'cmd' },
  ]
  assert.equal(
    formatRunningWorkSummary(mixed, 1, 0, tZh),
    '在等 1 个子智能体，另有 2 条后台命令',
  )
  assert.equal(
    formatRunningWorkSummary(mixed, 1, 0, tEn),
    'Waiting on 1 subagent and 2 background commands',
  )
  // Not waiting, mixed running
  assert.equal(
    formatRunningWorkSummary(mixed, 0, 0, tZh),
    '1 个子智能体、2 条后台命令运行中',
  )
  assert.equal(
    formatRunningWorkSummary(mixed, 0, 0, tEn),
    '1 subagent, 2 background commands running',
  )
  // Only 1 subagent waiting
  assert.equal(formatRunningWorkSummary([{ kind: 'agent' }], 1, 0, tZh), '在等 1 个子智能体')
  assert.equal(formatRunningWorkSummary([{ kind: 'agent' }], 1, 0, tEn), 'Waiting on 1 subagent')
  // Only commands running
  assert.equal(formatRunningWorkSummary([{ kind: 'cmd' }, { kind: 'cmd' }], 0, 0, tZh), '2 条后台命令运行中')

  // Button label says "显示全部 N 项"
  assert.equal(tZh('convo.bgAll', { n: 3 }), '显示全部 3 项')

  // Panel header counter clarifies total background items when nav mixes subagents and commands
  assert.equal(
    formatWorkPanelKindLabel(tZh('sub.kind'), { i: 0, n: 3, mixed: true }, tZh),
    '子智能体 · 第 1 项，共 3 项后台任务',
  )
  assert.equal(
    formatWorkPanelKindLabel(tEn('sub.kind'), { i: 0, n: 3, mixed: true }, tEn),
    'Subagent · 1 of 3 background tasks',
  )
  assert.equal(
    formatWorkPanelKindLabel(tZh('sub.kind'), { i: 1, n: 3, mixed: false }, tZh),
    '子智能体 · 2/3',
  )

  // No remaining "子代理" in i18n.ts
  assert.doesNotMatch(i18nSrc, /子代理/)
}

// --- 033: Unified agent naming across sidebar, tabs, status bar, palette, and alerts ---
{
  assert.equal(agentDisplayName('claude'), 'Claude Code')
  assert.equal(agentDisplayName('codex'), 'Codex')
  assert.equal(fallbackAgentTitle('/home/alice/acme-api', 'claude'), 'acme-api · Claude Code')
  assert.equal(fallbackAgentTitle('/home/alice', 'claude'), 'Claude Code')
  assert.equal(fallbackAgentTitle('~', 'codex'), 'Codex')
  assert.equal(tmuxRowTitle({ sessionTitle: '', cwd: '/home/alice', agent: 'claude' }), 'Claude Code')

  // Herdr row with workspace name "acme-web" uses "acme-web" uniformly in status bar / palette / sidebar
  const herdrRow = {
    key: 'h1:%1',
    s: { id: 's1', host_id: 1, host_name: 'test', persistence: 'herdr' },
    a: { pane_id: '%1', agent: 'claude', status: 'working', title: '修复首页图片懒加载', cwd: '/home/alice/acme-web', session: 'sess-acme' },
    ws: 'acme-web',
    wsId: 'ws-1',
    status: 'working',
  }
  assert.equal(rowTitle(herdrRow), 'acme-web')

  // Herdr row in home dir (~) with no title never shows "alice", "~", or lowercase "claude"
  const homeHerdrRow = {
    key: 'h1:%2',
    s: { id: 's1', host_id: 1, host_name: 'test', persistence: 'herdr' },
    a: { pane_id: '%2', agent: 'claude', status: 'idle', title: '', cwd: '/home/alice', session: 'sess-home-1' },
    ws: '~',
    wsId: 'ws-2',
    status: 'idle',
  }
  assert.equal(rowTitle(homeHerdrRow), 'Claude Code')

  // Once a conversation title is read and persisted, it stays stable across reloads without jumping
  persistAgentTitle('sess-home-1', '给登录接口加上限流')
  assert.equal(readPersistedAgentTitle('sess-home-1'), '给登录接口加上限流')
  assert.equal(unifiedAgentTitle(homeHerdrRow), '给登录接口加上限流')
}

// --- 034: Exited conversation never shows "Working"; long quiet shows "May be stuck"; wait time unified + hover tips ---
{
  const exitedEntries = [
    { seq: 1, role: 'user', ts: '2026-12-01T10:00:00Z', parts: [{ kind: 'text', text: 'fix bug' }] },
    { seq: 2, role: 'note', ts: '2026-12-01T10:01:00Z', parts: [{ kind: 'text', text: 'Goodbye!' }] },
  ]
  assert.equal(isExitedTurn(exitedEntries), true)
  assert.equal(convoExitedAt(exitedEntries), Date.parse('2026-12-01T10:01:00Z'))

  // A subsequent user turn clears exited state
  const resumedEntries = [
    ...exitedEntries,
    { seq: 3, role: 'user', ts: '2026-12-01T10:05:00Z', parts: [{ kind: 'text', text: 'continue' }] },
  ]
  assert.equal(isExitedTurn(resumedEntries), false)

  // /exit command also counts as exited
  assert.equal(
    isExitedTurn([{ seq: 1, role: 'user', ts: '2026-12-01T10:02:00Z', parts: [{ kind: 'text', text: '/exit' }] }]),
    true,
  )

  // reconcileAgentStatus downgrades working/busy to idle+exited when live convo ended with exit
  const rec = reconcileAgentStatus({
    herdrStatus: 'working',
    herdrRawStatus: 'working',
    herdrSince: 1000,
    convoLive: true,
    convoAgent: 'claude',
    convoStatus: 'busy',
    convoExited: true,
    convoExitedAt: 5000,
  })
  assert.equal(rec.sideStatus, 'idle')
  assert.equal(rec.viewStatus, 'idle')
  assert.equal(rec.exited, true)
  assert.equal(rec.since, 5000)

  // resolveHerdrKeptOverlay propagates exited + exitedAt
  const ov = resolveHerdrKeptOverlay({
    herdr: { paneId: '%1', session: 's1', gen: 3 },
    kept: { herdrGen: 3, available: true, bind: { pane: '%1', session: 's1' }, exited: true, exitedAt: 5000 },
  })
  assert.equal(ov.exited, true)
  assert.equal(ov.exitedAt, 5000)

  // convoItems.ts does not append synthetic workingNow after an exit event
  assert.match(convoItemsSrc, /const endedWithExit = .*event\.ic === 'exit'/)
  assert.match(convoItemsSrc, /if \(goesOn && moving && !endsInRun && !live1 && !endedWithExit\)/)

  // Top bar displays "可能已卡住" on quietLong and "已退出" on exited; WaitSince unifies wait timestamp
  assert.equal(tZh('convo.status.exited'), '已退出')
  assert.equal(tEn('convo.status.exited'), 'Exited')
  assert.equal(tZh('convo.status.maybeStuck'), '可能已卡住')
  assert.equal(tEn('convo.status.maybeStuck'), 'May be stuck')
  assert.match(convoSrc, /convo\.status\.maybeStuck/)
  // (A pending structured approval card counts as waiting too, from when it arrived: codexapp 12-07.)
  assert.match(convoSrc, /<WaitSince\.Provider value=\{agent\?\.status === 'blocked' \? agent\.since : awaitingApproval \? awaitingApprovalSince : undefined\}>/)
  assert.match(convoSrc, /convo\.list\.timeTip\.blocked/)
}

// --- 035: Outer step fold surfaces failure counts in error color; both fold layers have left chevrons ---
{
  const summary = summarizeFoldSteps(
    [
      { name: 'Bash', error: true },
      { name: 'Bash', error: false },
      { name: 'Edit', error: false },
      { name: 'Read', error: false },
    ],
    (name) => (name === 'Bash' ? 'cmd' : name === 'Edit' ? 'edit' : 'read'),
    (cat, n) => (cat === 'cmd' ? `${n} 条命令` : cat === 'edit' ? `${n} 处修改` : `读取 ${n} 个文件`),
    (cat, f) => (cat === 'cmd' ? `（${f} 条出错）` : `（${f} 项出错）`),
  )
  assert.equal(summary.failedTotal, 1)
  assert.deepEqual(
    summary.parts.map((p) => p.text + (p.failedText ?? '')),
    ['2 条命令（1 条出错）', '1 处修改', '读取 1 个文件'],
  )
  // FoldLine adds .is-failed and renders .convo-failed.is-inline
  assert.match(convoSrc, /'convo-work-head convo-fold' \+ \(hasFailed \? ' is-failed' : ''\)/)
  assert.match(convoSrc, /p\.failedText && <span className="convo-failed is-inline">\{p\.failedText\}<\/span>/)
  // Inner Work button puts <ChevronRight ... className="convo-chev" /> on the left before <Mark>
  assert.match(convoSrc, /<ChevronRight size=\{14\} strokeWidth=\{1\.75\} className="convo-chev" aria-hidden="true" \/>\s*<Mark/)
}

// --- 042: Task progress clearly states completed count and 1-based active task number ---
{
  const tasks = [
    { subject: '准备数据', status: 'completed' },
    { subject: '跑回归测试', status: 'in_progress' },
    { subject: '更新文档', status: 'pending' },
  ]
  const zh = formatTasksSummary(tasks, false, tZh)
  assert.equal(zh.head, '任务：已完成 1/3')
  assert.equal(zh.detail, '正在做第 2 项：跑回归测试')

  const en = formatTasksSummary(tasks, false, tEn)
  assert.equal(en.head, 'Tasks: 1/3 done')
  assert.equal(en.detail, 'Working on #2: 跑回归测试')

  const openRes = formatTasksSummary(tasks, true, tZh)
  assert.equal(openRes.head, '任务：已完成 1/3')
  assert.equal(openRes.detail, '')
}

// --- 067: Phone Agents list keeps bottom tabbar and removes fixed back-to-hosts arrow ---
{
  assert.match(appSrc, /export function PhoneTabBar\b/)
  assert.match(agentsChatSrc, /className="term-bar agents-phone-list-bar"/)
  assert.match(agentsChatSrc, /\{screen === 'list' && !\(mobileView === 'inbox' && mobileInboxDetail\) && <PhoneTabBar active="agents" \/>\}/)
  // Phone list header has no navigate('/') back arrow
  const phoneHeaderMatch = /const phoneHeaderBar =[\s\S]*?const phoneBody =/.exec(agentsChatSrc)
  assert.ok(phoneHeaderMatch, 'expected phoneHeaderBar block in AgentsChat.tsx')
  assert.doesNotMatch(phoneHeaderMatch[0], /navigate\('\/'\)/)
}

// --- 072: Exact title matches rank first in search; picking open tab gives toast feedback; distinct tab-bar icon ---
{
  const rows = [
    { key: '1', title: 'acme-web', where: 'test', program: 'claude' },
    { key: '2', title: 'claude-helper', where: 'test', program: 'claude' },
    { key: '3', title: 'claude', where: 'test', program: 'claude' },
  ]
  assert.equal(searchMatchRank(rows[2], 'claude'), 0)
  assert.equal(searchMatchRank(rows[1], 'claude'), 1)
  assert.equal(searchMatchRank(rows[0], 'claude'), 4)
  assert.deepEqual(
    rankSearchMatches(rows, 'claude').map((r) => r.key),
    ['3', '2', '1'],
  )
  assert.equal(tZh('agentTabs.new'), '新建对话')
  assert.equal(tEn('agentTabs.new'), 'New conversation')
  assert.match(agentTabsSrc, /<Plus size=\{16\} \/>/)
  assert.match(agentsChatSrc, /toast\(t\('agentTabs\.alreadyOpen', \{ name \}\)\)/)
}

// --- 073: NewAgentDialog defaults to current session (then last used), and Resume tab does not auto-select ---
{
  const herdrs = [
    { id: 'other-tmux', host_id: 2 },
    { id: 'cur-herdr', host_id: 1 },
    { id: 'last-herdr', host_id: 3 },
  ]
  assert.deepEqual(
    resolveInitialAgentSession({ herdrs, currentSessionId: 'cur-herdr', lastUsedSessionId: 'last-herdr' }),
    { sid: 'cur-herdr', hostMissing: false },
  )
  assert.deepEqual(
    resolveInitialAgentSession({ herdrs, currentSessionId: 'gone', lastUsedSessionId: 'last-herdr' }),
    { sid: 'last-herdr', hostMissing: false },
  )
  assert.deepEqual(
    resolveInitialAgentSession({ herdrs, parentSessionId: 'other-tmux', currentSessionId: 'cur-herdr' }),
    { sid: 'other-tmux', hostMissing: false },
  )
  assert.match(agentsChatSrc, /currentSessionId=\{focusedEntry\?\.s\.id \?\? cur\?\.s\.id\}/)
  assert.doesNotMatch(newAgentSrc, /setPicked\(visibleOlds\[0\]/)
}

// --- 081: Sidebar always keeps a search entry even when agent count <= 5 ---
{
  assert.match(convoSrc, /const showSearchTrigger = !showBar && Math\.max\(rows\.length, totalCount \?\? 0\) > 0/)
  assert.match(convoSrc, /className="icon-btn list-search-btn"/)
}

// --- 082: Speech settings clearly states admin System Settings & HTTPS prerequisites ---
{
  assert.match(tZh('settings.speech.lockedUnconfigured'), /系统设置/)
  assert.match(tZh('settings.speech.lockedUnconfigured'), /HTTPS/)
  assert.match(tEn('settings.speech.orgUnconfiguredHint'), /System Settings/)
  assert.match(tEn('settings.speech.orgUnconfiguredHint'), /HTTPS/)
  assert.match(settingsSrc, /data-speech-https-note=""/)
}

// --- 083: Hovering italic preview tab explains replacement & double-click pinning ---
{
  assert.equal(tZh('agentTabs.previewTip'), '预览：打开其他智能体时会被替换，双击保持打开')
  assert.match(tEn('agentTabs.previewTip'), /double-click/i)
  assert.match(agentTabsSrc, /v\.tab\.preview \? t\('agentTabs\.previewTip'\) : ''/)
}

// --- 089: Touch targets >= 44px, clear English bgBadge, speech-bubble icon & mobile label for Side Question ---
{
  assert.equal(tEn('convo.bgBadge', { n: 3 }), '3 in background')
  assert.match(terminalCss, /\.convo-bar-bg::after \{[^}]*inset: -12px -4px; min-width: 44px; min-height: 44px;/)
  assert.match(terminalCss, /\.term-root \.composer-insert::after \{[^}]*width: max\(100%, 44px\); height: max\(100%, 44px\);/)
  assert.match(terminalCss, /\.convo-runs-side::after \{[^}]*width: max\(100%, 44px\); height: max\(100%, 44px\);/)
  assert.match(appCss, /@media \(pointer: coarse\), \(any-pointer: coarse\) \{[\s\S]*?\.access-tier-badge::after/)
  // Side question uses MessageSquarePlus instead of MessageCircleQuestion and stays visible on phone width
  assert.doesNotMatch(convoSrc, /MessageCircleQuestion/)
  assert.match(convoSrc, /<MessageSquarePlus size=\{13\}/)
  assert.doesNotMatch(terminalCss, /@media \(max-width: 520px\) \{ \.convo-runs-side-name \{ display: none; \} \}/)
}

// --- 092: Phone filter toggle keeps sort button mounted (disabled) so toolbar does not jump ---
{
  assert.match(agentsChatSrc, /totalCount=\{rows\.length\}/)
  assert.match(convoSrc, /const showOrder = Math\.max\(rows\.length, totalCount \?\? 0\) > 1/)
  assert.match(convoSrc, /<ListOrderMenu disabled=\{orderDisabled\} \/>/)
}

// --- 093: "Jump to latest" docked above composer (non-overlapping); turn arrows & rail ticks have clear labels ---
{
  assert.match(convoSrc, /className="convo-latest-row"/)
  assert.match(convoSrc, /className="convo-latest is-docked"/)
  assert.match(terminalCss, /\.convo-latest\.is-docked \{ position: static; transform: none;/)
  assert.match(convoRailSrc, /title=\{t\('convoRail\.label'\)\}/)
  assert.match(convoRailSrc, /t\('convoRail\.turnN'/)
  assert.equal(tZh('convo.jumpPrev'), '上一轮（我的消息）')
  assert.equal(tEn('convo.jumpNext'), 'Next turn (your message)')
}

console.log('agents ux fixes (027, 028, 032, 033, 034, 035, 042, 067, 072, 073, 081, 082, 083, 089, 092, 093): all tests passed')
