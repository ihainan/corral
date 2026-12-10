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
  ["import { api, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([])'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    "import { agentsNextPollDelay, allVisibleHostsCovered, createAgentsHintCoalescer } from './pushEventsLogic'",
    'const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} })',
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
  agentStatusMark,
  reconcileAgentStatus,
  countBgWork,
  formatBgRunningNote,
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

console.log('bg-done-priority: all tests passed')
