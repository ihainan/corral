import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function transpileToDataURL(relPath, transforms = []) {
  let src = readSrc(relPath)
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Minimal browser globals for storage / i18n / agents.ts.
const mem = new Map()
globalThis.localStorage = {
  getItem: (k) => mem.get(k) ?? null,
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}
Object.defineProperty(globalThis, 'navigator', {
  value: { language: 'zh-CN' },
  configurable: true,
})

const i18nUrl = transpileToDataURL('../src/i18n.ts')
const sideStateUrl = transpileToDataURL('../src/terminal/sideState.ts')
const agentOrderUrl = transpileToDataURL('../src/terminal/agentOrder.ts')
const paletteLogicUrl = transpileToDataURL('../src/paletteLogic.ts', [
  [/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`],
])
const sessionNameUrl = transpileToDataURL('../src/terminal/sessionName.ts', [
  [/from\s+['"]\.\.\/i18n['"]/, `from '${i18nUrl}'`],
])
const agentsUrl = transpileToDataURL('../src/terminal/agents.ts', [
  ["import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]'],
  ["import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}'],
  [/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
    'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
  ],
  [/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`],
  [/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`],
  [
    "import { fallbackAgentTitle, herdrRowTitle, isDefaultShellTitle, tmuxRowTitle } from './tmuxRow'",
    'const fallbackAgentTitle = () => ""; const herdrRowTitle = () => ""; const isDefaultShellTitle = () => false; const tmuxRowTitle = () => ""',
  ],
])

const i18n = await import(i18nUrl)
const {
  resolveAgentDisplayStatus,
  resolveUnreadDoneBgState,
  agentStatusMark,
  reconcileAgentStatus,
  countBgWork,
  formatBgRunningNote,
  nextConvoReadAt,
  canMarkConvoSeen,
  shouldUseLiveTabMark,
} = await import(sideStateUrl)
const { buildAgentGroups, isTodoRow, isWorkingRow, asHeld, rowFailedOf } = await import(agentOrderUrl)
const { agentPaletteStatus } = await import(paletteLogicUrl)
const { withBg, ackBg, BG_STALE, classifyAgentState } = await import(agentsUrl)

// ============================================================================
// 1. resolveAgentDisplayStatus: full priority matrix
//    blocked > failed > done (+ secondary bg) > working > bg (idle) > idle
// ============================================================================
{
  // done + background running (subagents / cmds / CLI subagent / live cmd task / overflow)
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', bg: 'running' }), {
    primary: 'done',
    mark: 'done',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', cmds: { n: 2 } }), {
    primary: 'done',
    mark: 'done',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', tasks: [{ kind: 'agent', agent: 'codex', live: true }] }), {
    primary: 'done',
    mark: 'done',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', tasks: [{ kind: 'cmd', live: true }] }), {
    primary: 'done',
    mark: 'done',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', bgOverflow: 1 }), {
    primary: 'done',
    mark: 'done',
    hasBg: true,
    bgStale: false,
  })

  // idle + background running (after user has viewed the turn -> downgrades to bg)
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'idle', bg: 'running' }), {
    primary: 'bg',
    mark: 'bg',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'idle', cmds: { n: 1 } }), {
    primary: 'bg',
    mark: 'bg',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'idle', tasks: [{ kind: 'agent', agent: 'claude', live: true }] }), {
    primary: 'bg',
    mark: 'bg',
    hasBg: true,
    bgStale: false,
  })

  // done/idle + stale (unchanged)
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', bg: 'stale' }), {
    primary: 'stale',
    mark: 'stale',
    hasBg: false,
    bgStale: true,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'idle', bg: 'stale' }), {
    primary: 'stale',
    mark: 'stale',
    hasBg: false,
    bgStale: true,
  })

  // blocked + background running / stale
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'blocked', bg: 'running' }), {
    primary: 'blocked',
    mark: 'blocked',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'blocked', bg: 'stale' }), {
    primary: 'blocked',
    mark: 'blocked',
    hasBg: false,
    bgStale: true,
  })

  // working + background running
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'working', bg: 'running' }), {
    primary: 'working',
    mark: 'working',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'working', cmds: { n: 3 } }), {
    primary: 'working',
    mark: 'working',
    hasBg: true,
    bgStale: false,
  })

  // failed + background running
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', failed: 'rate_limit', bg: 'running' }), {
    primary: 'failed',
    mark: 'failed',
    hasBg: true,
    bgStale: false,
  })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', failed: 'server_error', cmds: { n: 1 } }), {
    primary: 'failed',
    mark: 'failed',
    hasBg: true,
    bgStale: false,
  })

  // No background tasks across all statuses
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'blocked' }), { primary: 'blocked', mark: 'blocked', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', failed: 'rate_limit' }), { primary: 'failed', mark: 'failed', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done' }), { primary: 'done', mark: 'done', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'working' }), { primary: 'working', mark: 'working', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'idle' }), { primary: 'idle', mark: '', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'unknown' }), { primary: 'unknown', mark: '', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', bg: 'running', lost: true }), { primary: 'unknown', mark: '', hasBg: false, bgStale: false })
  assert.deepEqual(resolveAgentDisplayStatus({ status: 'done', bg: 'running', reconnecting: true }), { primary: 'unknown', mark: '', hasBg: false, bgStale: false })

  // agentStatusMark delegates identically
  assert.equal(agentStatusMark({ status: 'done', bg: 'running' }), 'done')
  assert.equal(agentStatusMark({ status: 'idle', bg: 'running' }), 'bg')
  assert.equal(agentStatusMark({ status: 'working', bg: 'running' }), 'working')
  assert.equal(agentStatusMark({ status: 'done', failed: 'err', bg: 'running' }), 'failed')
}

// ============================================================================
// 2. withBg + ackBg + classifyAgentState
// ============================================================================
{
  const NOW = 1_700_000_000_000
  const staleSince = NOW - BG_STALE - 1000
  const freshSince = NOW - 5_000

  const baseAgent = {
    pane_id: 'w1:p1',
    agent: 'claude',
    status: 'done',
    title: 'Claude',
    cwd: '/work',
    bg: 'running',
    bg_n: 2,
    bg_since: freshSince,
  }

  // Fresh done + bg='running' -> keeps status='done', bg='running'; classified as done (NOT working).
  assert.deepEqual(withBg('k1', baseAgent, 'done', NOW), { status: 'done', bg: 'running' })
  assert.deepEqual(classifyAgentState(baseAgent, { key: 'k1', notifySubagents: 'needs', now: NOW }), {
    waiting: false,
    working: false,
    done: true,
  })

  // Fresh idle (seen) + bg='running' -> keeps status='idle', bg='running'; classified as working (NOT done).
  const seenAgent = { ...baseAgent, status: 'idle' }
  assert.deepEqual(withBg('k1', seenAgent, 'idle', NOW), { status: 'idle', bg: 'running' })
  assert.deepEqual(classifyAgentState(seenAgent, { key: 'k1', notifySubagents: 'needs', now: NOW }), {
    waiting: false,
    working: true,
    done: false,
  })

  // Stale (> BG_STALE): unacked -> done + stale (classified as done); acked -> idle + stale (classified as idle).
  const staleAgent = { ...baseAgent, bg_since: staleSince }
  assert.deepEqual(withBg('k-stale', staleAgent, 'done', NOW), { status: 'done', bg: 'stale' })
  assert.deepEqual(classifyAgentState(staleAgent, { key: 'k-stale', notifySubagents: 'needs', now: NOW }), {
    waiting: false,
    working: false,
    done: true,
  })
  ackBg('k-stale', staleSince)
  assert.deepEqual(withBg('k-stale', staleAgent, 'done', NOW), { status: 'idle', bg: 'stale' })
  assert.deepEqual(classifyAgentState(staleAgent, { key: 'k-stale', notifySubagents: 'needs', now: NOW }), {
    waiting: false,
    working: false,
    done: false,
  })
}

// ============================================================================
// 3. reconcileAgentStatus preserves done + bg='running' and idle + bg='running'
// ============================================================================
{
  const doneBg = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 1000,
    bg: 'running',
    bgSince: 1000,
  })
  assert.equal(doneBg.sideStatus, 'done')
  assert.equal(doneBg.viewStatus, 'done')
  assert.equal(doneBg.bg, 'running')

  const idleBg = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 1000,
    bg: 'running',
    bgSince: 1000,
  })
  assert.equal(idleBg.sideStatus, 'idle')
  assert.equal(idleBg.viewStatus, 'idle')
  assert.equal(idleBg.bg, 'running')
}

// ============================================================================
// 4. agentOrder grouping, smart sort priority, asHeld downgrade, and rowFailedOf
// ============================================================================
{
  const mk = (partial) => ({
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  })
  const rows = [
    mk({ key: 'r-idle', title: 'Idle', status: 'idle', since: 900 }),
    mk({ key: 'r-bg', title: 'IdleBg', status: 'idle', bg: 'running', since: 800 }),
    mk({ key: 'r-work', title: 'Working', status: 'working', since: 700 }),
    mk({ key: 'r-done-bg', title: 'DoneBg', status: 'done', bg: 'running', since: 600 }),
    mk({ key: 'r-fail-bg', title: 'FailBg', status: 'done', failed: 'rate_limit', bg: 'running', since: 500 }),
    mk({ key: 'r-blocked', title: 'Blocked', status: 'blocked', bg: 'running', since: 400 }),
  ]
  const liveKeys = new Set(rows.map((r) => r.key))

  // Grouping: blocked, failed+bg, done+bg are in todo; working and idle+bg are in working; idle in idle.
  const groups = buildAgentGroups(rows, { group: 'status', sort: 'smart', nestChildren: false })
  assert.deepEqual(
    groups.map((g) => [g.kind, g.rows.map((r) => r.key)]),
    [
      ['todo', ['r-blocked', 'r-fail-bg', 'r-done-bg']],
      ['working', ['r-work', 'r-bg']],
      ['idle', ['r-idle']],
    ],
  )
  assert.equal(isTodoRow(rows.find((r) => r.key === 'r-done-bg'), liveKeys), true)
  assert.equal(isWorkingRow(rows.find((r) => r.key === 'r-done-bg')), false)
  assert.equal(isTodoRow(rows.find((r) => r.key === 'r-bg'), liveKeys), false)
  assert.equal(isWorkingRow(rows.find((r) => r.key === 'r-bg')), true)

  // asHeld: viewing a done + bg='running' row transitions it to idle + bg='running' without freezing as done.
  const seenBgRow = asHeld(
    mk({
      key: 'r-seen',
      title: 'SeenBg',
      status: 'idle',
      liveStatus: 'idle',
      bg: 'running',
      current: true,
      placeAs: { status: 'done', since: 100 },
    }),
  )
  assert.equal(seenBgRow.status, 'idle')

  // rowFailedOf: preserves failure when bg='running', suppresses when bg='stale'.
  assert.equal(rowFailedOf({ bg: 'running', a: { failed: 'rate_limit' } }, 'done'), 'rate_limit')
  assert.equal(rowFailedOf({ bg: 'stale', a: { failed: 'rate_limit' } }, 'done'), undefined)
}

// ============================================================================
// 5. Palette parity & bilingual secondary background text formatting
// ============================================================================
{
  assert.deepEqual(agentPaletteStatus({ status: 'done', bg: 'running' }), {
    tone: 'done',
    labelKey: 'convo.status.done',
    hasBg: true,
  })
  assert.deepEqual(agentPaletteStatus({ status: 'idle', bg: 'running' }), {
    tone: 'bg',
    labelKey: 'convo.status.bg',
  })
  assert.deepEqual(agentPaletteStatus({ status: 'working', bg: 'running' }), {
    tone: 'working',
    labelKey: 'convo.status.working',
  })
  assert.deepEqual(agentPaletteStatus({ status: 'done', failed: 'rate_limit', bg: 'running' }), {
    tone: 'failed',
    labelKey: 'convo.status.failed',
    hasBg: true,
  })

  const trZh = (k, p) => {
    i18n.setLang('zh-CN')
    return i18n.t(k, p)
  }
  const trEn = (k, p) => {
    i18n.setLang('en')
    return i18n.t(k, p)
  }

  assert.deepEqual(countBgWork({ bgN: 2 }), { agents: 2, cmds: 0, total: 2 })
  assert.deepEqual(countBgWork({ bgN: 1, cmds: { n: 2 } }), { agents: 1, cmds: 2, total: 3 })
  assert.equal(formatBgRunningNote({ agents: 2 }, trZh), '2 个子智能体运行中')
  assert.equal(formatBgRunningNote({ agents: 2 }, trEn), '2 subagents running')
  assert.equal(formatBgRunningNote({ agents: 1, cmds: 2 }, trZh), '1 个子智能体、2 条后台命令运行中')
  assert.equal(formatBgRunningNote({ agents: 1, cmds: 2 }, trEn), '1 subagent, 2 background commands running')
  assert.equal(formatBgRunningNote({ cmds: 1 }, trZh), '1 条后台命令运行中')
  assert.equal(formatBgRunningNote({ cmds: 1 }, trEn), '1 background command running')
  assert.equal(formatBgRunningNote({}, trZh, 'agentTabs.status.bg'), '后台任务运行中')
  assert.equal(formatBgRunningNote({}, trEn, 'agentTabs.status.bg'), 'Background task running')
}

// ============================================================================
// 6. Fix1 Item 1 + Fix3 Items 1 & 2:
//    - cross-generation / other-pane responses must NOT advance readAt()
//    - same-generation responses use arrival time (`now`) so a first read started
//      just before `freshSince` (opening an already-done session) confirms seen on arrival
//    - `none` responses are also gated by `readAt >= freshSince` via `canMarkConvoSeen`,
//      so a cross-generation `available: false` response never marks a newer round seen
// ============================================================================
{
  const freshSince = 2000
  // Stale in-flight response whose summary gen changed mid-flight (keepForSidebar=false):
  assert.equal(
    nextConvoReadAt({ prev: 500, now: 3500, samePane: true, keepForSidebar: false }),
    500,
    'cross-gen response must not advance readAt even when arriving after freshSince',
  )
  // Cross-generation `none` response arriving > 1s after freshSince must NOT mark seen:
  assert.equal(
    canMarkConvoSeen({ status: 'none', failing: false, readAt: 500, freshSince }),
    false,
    'cross-gen none response must not bypass readAt >= freshSince',
  )
  // Response for a previous pane:
  assert.equal(
    nextConvoReadAt({ prev: 500, now: 2500, samePane: false, keepForSidebar: true }),
    500,
    'other-pane response must not advance readAt',
  )
  // Fix3 Item 2: opening an already-done session — request starts BEFORE freshSince
  // (e.g. t=1999) and arrives AFTER freshSince (t=2050) in the SAME generation -> counts as seen!
  const sameGenArrival = nextConvoReadAt({ prev: 0, now: 2050, samePane: true, keepForSidebar: true })
  assert.equal(sameGenArrival, 2050)
  assert.equal(
    canMarkConvoSeen({ status: 'ready', failing: false, readAt: sameGenArrival, freshSince }),
    true,
    'same-gen response started before freshSince and arriving after freshSince must count as seen',
  )
  // Follow-up same-generation `none` response advances readAt and allows marking seen:
  assert.equal(
    canMarkConvoSeen({ status: 'none', failing: false, readAt: sameGenArrival, freshSince }),
    true,
    'same-gen none response with readAt >= freshSince marks seen',
  )
  // Failing or still-loading views never mark seen:
  assert.equal(canMarkConvoSeen({ status: 'ready', failing: true, readAt: sameGenArrival, freshSince }), false)
  assert.equal(canMarkConvoSeen({ status: 'loading', failing: false, readAt: sameGenArrival, freshSince }), false)

  const convoTs = readSrc('../src/terminal/conversation.ts')
  assert.ok(!convoTs.includes('const reqStartedAt = Date.now()'), 'conversation.ts must use response arrival time, not reqStartedAt')
  assert.ok(convoTs.includes('lastOk.current = nextConvoReadAt({'), 'conversation.ts must update lastOk via nextConvoReadAt')
  assert.ok(convoTs.includes('keepForSidebar || (snapBefore === undefined && snapAfter === undefined)'), 'a read with no summary row on either side still advances readAt (tmux sessions not listed yet)')

  const agentsChatTsx = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(agentsChatTsx.includes('canMarkConvoSeen({ status: convo.status, failing: convo.failing, readAt: convo.readAt(), freshSince })'), 'AgentsChat doneHere must gate both ready and none via canMarkConvoSeen')
  assert.ok(!agentsChatTsx.includes('shownNone'), 'AgentsChat must not keep the shownNone readAt bypass')
}

// ============================================================================
// 7. Fix1 Item 3: header bar parity for watched tmux done+cmds and reconnecting/lost
// ============================================================================
{
  // Watched tmux: summary says done, live process says idle -> reconciled keeps done (not idle+bg)
  const tmuxDone = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 1000,
    convoLive: true,
    convoAgent: 'claude',
    convoStatus: 'idle',
  })
  assert.equal(tmuxDone.sideStatus, 'done')
  assert.equal(tmuxDone.viewStatus, 'done')
  assert.deepEqual(
    resolveAgentDisplayStatus({ status: tmuxDone.viewStatus, cmds: { n: 1 } }),
    { primary: 'done', mark: 'done', hasBg: true, bgStale: false },
  )

  // Reconnecting host: reconciled yields unknown/no-bg, and display status never turns stale tasks into 'bg'
  const reconn = reconcileAgentStatus({
    herdrStatus: 'unknown',
    herdrRawStatus: 'done',
    herdrSince: 1000,
    herdrReconnecting: true,
    bg: 'running',
    convoLive: true,
    convoAgent: 'claude',
    convoStatus: 'idle',
  })
  assert.equal(reconn.sideStatus, 'unknown')
  assert.equal(reconn.viewStatus, 'unknown')
  assert.equal(reconn.bg, undefined)
  assert.deepEqual(
    resolveAgentDisplayStatus({ status: 'unknown', tasks: [{ kind: 'cmd', live: true }], reconnecting: true }),
    { primary: 'unknown', mark: '', hasBg: false, bgStale: false },
  )
  assert.deepEqual(
    resolveAgentDisplayStatus({ status: 'unknown', cmds: { n: 2 }, lost: true }),
    { primary: 'unknown', mark: '', hasBg: false, bgStale: false },
  )

  const convoTsx = readSrc('../src/terminal/Conversation.tsx')
  assert.ok(convoTsx.includes('lost: agent.lost,') && convoTsx.includes('reconnecting: agent.reconnecting,'), 'Conversation header must pass lost/reconnecting to resolveAgentDisplayStatus')
  const agentsChatTsx = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(agentsChatTsx.includes('herdrReconnecting: row.reconnecting'), 'AgentsChat must pass herdrReconnecting into reconcileAgentStatus')
}

// ============================================================================
// 8. Fix1 Item 4: asHeld covers CLI-subagent / live-cmd tasks & ackBg stale+cmds parity
// ============================================================================
{
  const NOW = 1_700_000_000_000
  const staleSince = NOW - BG_STALE - 1000
  const mk = (partial) => ({
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  })

  // 4a. Only bg_agent_list (CLI subagent in tasks), no bg='running' and no cmds:
  //     after viewing (done -> idle), asHeld must NOT revert status back to 'done'.
  const seenCliSub = asHeld(
    mk({
      key: 'r-cli-sub',
      title: 'CliSubParent',
      status: 'idle',
      liveStatus: 'idle',
      tasks: [{ kind: 'agent', id: 'c1', name: 'codex', agent: 'codex', live: true }],
      current: true,
      placeAs: { status: 'done', since: 100 },
    }),
  )
  assert.equal(seenCliSub.status, 'idle', 'asHeld must not hold done when live CLI subagent task is running')
  assert.equal(isWorkingRow(seenCliSub), true)
  assert.equal(isTodoRow(seenCliSub, new Set(['r-cli-sub'])), false)
  const cliGroups = buildAgentGroups([seenCliSub], { group: 'status', sort: 'recent', nestChildren: false })
  assert.deepEqual(
    cliGroups.map((g) => [g.kind, g.rows.map((r) => r.key)]),
    [['working', ['r-cli-sub']]],
  )

  // Live cmd task or bgOverflow also exempts asHeld from reverting idle back to done.
  const seenCmdTask = asHeld(
    mk({
      key: 'r-cmd-task',
      title: 'CmdTask',
      status: 'idle',
      liveStatus: 'idle',
      tasks: [{ kind: 'cmd', id: 't1', name: 'dev', live: true }],
      current: true,
      placeAs: { status: 'done', since: 100 },
    }),
  )
  assert.equal(seenCmdTask.status, 'idle')

  // 4b. ackBg stale + ordinary background command (bg_cmds > 0):
  //     tab mark is 'stale', classifyAgentState is not working/done, and sidebar must NOT count it as working!
  const staleWithCmdAgent = {
    pane_id: 'w1:p-stale-cmd',
    agent: 'claude',
    status: 'done',
    title: 'StaleWithCmd',
    cwd: '/work',
    bg: 'running',
    bg_n: 1,
    bg_since: staleSince,
    bg_cmds: 1,
    bg_cmd_list: [{ task: 'srv', title: 'pnpm dev', since: NOW - 5000 }],
  }
  ackBg('k-stale-cmd', staleSince)
  const eff = withBg('k-stale-cmd', staleWithCmdAgent, 'done', NOW)
  assert.deepEqual(eff, { status: 'idle', bg: 'stale' })
  assert.deepEqual(classifyAgentState(staleWithCmdAgent, { key: 'k-stale-cmd', notifySubagents: 'needs', now: NOW }), {
    waiting: false,
    working: false,
    done: false,
  })
  const staleRow = mk({
    key: 'k-stale-cmd',
    title: 'StaleWithCmd',
    status: eff.status,
    liveStatus: eff.status,
    bg: eff.bg,
    cmds: { n: 1, list: [{ task: 'srv', title: 'pnpm dev' }] },
    since: staleSince,
  })
  assert.equal(resolveAgentDisplayStatus(staleRow).mark, 'stale')
  assert.equal(isWorkingRow(staleRow), false, 'acked stale + cmds must not count as working in sidebar')
  assert.equal(isTodoRow(staleRow, new Set(['k-stale-cmd'])), false)
  const staleGroups = buildAgentGroups([staleRow], { group: 'status', sort: 'recent', nestChildren: false })
  assert.deepEqual(
    staleGroups.map((g) => [g.kind, g.workingCount, g.doneCount]),
    [['idle', 0, 0]],
  )

  // Fix3 Item 3: selected acked stale session (with stale subagent + ordinary bg cmd)
  // must NOT be reverted back to 'done' by asHeld while still selected, and stays out of todo/working.
  const selectedAckedStale = asHeld(
    mk({
      ...staleRow,
      current: true,
      placeAs: { status: 'done', since: staleSince },
    }),
  )
  assert.equal(selectedAckedStale.status, 'idle', 'asHeld must exempt bg=stale from reverting idle back to done')
  assert.equal(isTodoRow(selectedAckedStale, new Set(['k-stale-cmd'])), false)
  assert.equal(isWorkingRow(selectedAckedStale), false)
  const heldStaleGroups = buildAgentGroups([selectedAckedStale], { group: 'status', sort: 'recent', nestChildren: false })
  assert.deepEqual(
    heldStaleGroups.map((g) => [g.kind, g.workingCount, g.doneCount]),
    [['idle', 0, 0]],
  )

  // Plain selected done -> idle row with NO background work is still held as 'done' by asHeld.
  const plainHeld = asHeld(
    mk({
      key: 'k-plain-done',
      title: 'PlainDone',
      status: 'idle',
      liveStatus: 'idle',
      current: true,
      placeAs: { status: 'done', since: NOW - 1000 },
    }),
  )
  assert.equal(plainHeld.status, 'done', 'plain done -> idle without bg work stays held while selected')
}

// ============================================================================
// 9. Fix1 Item 5: cached live tab mark must not keep stale unread state after switch-away
// ============================================================================
{
  const live = {
    status: 'done',
    mark: 'done',
    bgNote: '2 个子智能体运行中',
    active: true,
    herdrGen: 5,
    round: 3,
    session: 's1',
    rawStatus: 'done',
  }
  const sameRow = { herdrGen: 5, round: 3, session: 's1', rawStatus: 'done', lost: false, reconnecting: false }
  assert.equal(shouldUseLiveTabMark(live, sameRow), true, 'active same-gen same-round live mark is valid')
  assert.equal(shouldUseLiveTabMark({ ...live, active: false }, sameRow), false, 'inactive tab must fall back to summary row')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, herdrGen: 6 }), false, 'newer summary gen invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, rawStatus: 'idle' }), false, 'done -> idle summary update invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, round: 4 }), false, 'newer round invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, session: 's2' }), false, 'new session invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, lost: true }), false, 'lost row invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, { ...sameRow, reconnecting: true }), false, 'reconnecting row invalidates cached live mark')
  assert.equal(shouldUseLiveTabMark(live, null), true, 'unwatched legacy tmux tab without row uses active live mark')
  assert.equal(shouldUseLiveTabMark({ ...live, active: false }, null), false, 'inactive legacy tmux tab clears live mark')

  const agentsChatTsx = readSrc('../src/pages/AgentsChat.tsx')
  assert.ok(agentsChatTsx.includes('onLiveMark({ key: cur.key, clear: true })'), 'AgentChat must clear liveMark on hide/cleanup')
  assert.ok(agentsChatTsx.includes('shouldUseLiveTabMark(rawLive, rowInfo)'), 'buildTabView must gate liveMarks with shouldUseLiveTabMark')
}

// ============================================================================
// 10. Fix1 Item 8: narrow phone header (<640px) hides secondary bg text to protect title width
// ============================================================================
{
  const termCss = readSrc('../src/styles/terminal.css')
  assert.match(
    termCss,
    /@media\s*\(max-width:\s*640px\)\s*\{[\s\S]{0,400}\.convo-bar-bg-sub\s*\{\s*display:\s*none;\s*\}/,
    'terminal.css must hide .convo-bar-bg-sub below 640px so title is not squeezed to zero width on 375px screens',
  )
}

// ============================================================================
// 11. Wave 2D: Dual Unread Done Green Dot + Background Command Count Badge &
//     ReadonlyApprovalCard multi-tool candidates + ask_question preview
// ============================================================================
{
  // (a) Unread finished main turn + independent background commands (no subagents):
  //     green unread dot (`mark === 'done'`) AND background count badge (`bgBadgeCount === 2`).
  const dual = resolveUnreadDoneBgState({
    status: 'done',
    cmds: { n: 2, list: [{ task: 'agy-1' }, { task: 'agy-2' }] },
    tasks: [
      { kind: 'cmd', id: 'agy-1', live: true },
      { kind: 'cmd', id: 'agy-2', live: true },
    ],
  })
  assert.deepEqual(dual, {
    mode: 'unread_done_with_bg_cmds',
    showUnreadDoneDot: true,
    bgBadgeCount: 2,
    subagentCount: 0,
    bgCmdCount: 2,
  })

  // (b) After user opens & reads the turn (`status === 'idle'`):
  //     green dot clears (`showUnreadDoneDot === false`), bg badge count persists (`bgBadgeCount === 2`).
  const afterRead = resolveUnreadDoneBgState({
    status: 'idle',
    cmds: { n: 2, list: [{ task: 'agy-1' }, { task: 'agy-2' }] },
    tasks: [
      { kind: 'cmd', id: 'agy-1', live: true },
      { kind: 'cmd', id: 'agy-2', live: true },
    ],
  })
  assert.deepEqual(afterRead, {
    mode: 'read_bg_only',
    showUnreadDoneDot: false,
    bgBadgeCount: 2,
    subagentCount: 0,
    bgCmdCount: 2,
  })

  // (c) Native subagents still running (parent awaiting wakeup to aggregate):
  //     classified distinctly as `subagent_waiting`.
  const subWaiting = resolveUnreadDoneBgState({
    status: 'done',
    bg: 'running',
    bgN: 1,
    tasks: [{ kind: 'agent', id: 'sub-1', live: true }],
  })
  assert.equal(subWaiting.mode, 'subagent_waiting')
  assert.equal(subWaiting.subagentCount, 1)

  // (d) ReadonlyApprovalCard multi-tool candidates & structured ask_question preview.
  const roLogicUrl = transpileToDataURL('../src/terminal/readonlyApprovalLogic.ts')
  const roLogic = await import(roLogicUrl)
  const normMulti = roLogic.normalizeReadonlySummary({
    complete: false,
    candidates: [
      { tool_name: 'Bash', command: 'go test ./...', cwd: '/repo' },
      { tool_name: 'Edit', command: '/repo/main.go' },
    ],
    source: 'agy_log',
  })
  assert.equal(normMulti.complete, false, 'multi-tool candidates must keep complete=false')
  assert.equal(normMulti.command, '', 'multi-tool candidates must never fabricate a single command')
  assert.equal(normMulti.candidates.length, 2)

  const normAsk = roLogic.normalizeReadonlySummary({
    complete: true,
    tool_name: 'AskUserQuestion',
    command: 'Which target?',
    asks: [
      {
        header: 'Deploy',
        question: 'Which target?',
        options: [
          { label: 'Staging', description: 'Test cluster' },
          { label: 'Prod', description: 'Production cluster' },
        ],
      },
    ],
    source: 'agy_log',
  })
  assert.equal(normAsk.complete, true)
  assert.equal(normAsk.asks.length, 1)
  assert.equal(normAsk.asks[0].options.length, 2)
}

console.log('bg-done-priority: all tests passed')
