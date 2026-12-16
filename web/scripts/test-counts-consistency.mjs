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

// Stub minimal browser globals for Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {} }
let fakeTitle = ''
const badgeCalls = []
globalThis.document = {
  get title() {
    return fakeTitle
  },
  set title(v) {
    fakeTitle = v
  },
}
Object.defineProperty(globalThis, 'navigator', {
  value: {
    language: 'zh-CN',
    setAppBadge: (n) => {
      badgeCalls.push(['set', n])
      return Promise.resolve()
    },
    clearAppBadge: () => {
      badgeCalls.push(['clear', 0])
      return Promise.resolve()
    },
  },
  configurable: true,
})

let currentNotifySubagents = 'needs'
const sessionNameUrl = transpileToDataURL('../src/terminal/sessionName.ts', [
  ["import { t } from '../i18n'", 'const t = (k) => k'],
])
const sideStateUrl = transpileToDataURL('../src/terminal/sideState.ts')
const agentOrderUrl = transpileToDataURL('../src/terminal/agentOrder.ts')
const screenDecorUrl = transpileToDataURL('../src/terminal/screenDecor.ts')
const wrapWidthUrl = transpileToDataURL('../src/terminal/wrapWidth.ts')
const askScreenUrl = transpileToDataURL('../src/terminal/askScreen.ts', [
  ["'./screenDecor'", `'${screenDecorUrl}'`],
  ["'./wrapWidth'", `'${wrapWidthUrl}'`],
])
const menuUrl = transpileToDataURL('../src/terminal/menu.ts', [["'./screenDecor'", `'${screenDecorUrl}'`]])
const tmuxRowUrl = transpileToDataURL('../src/terminal/tmuxRow.ts', [
  ["import type { HerdrAgent, SessionInfo } from '../api'", ''],
  ["import { readAskScreen } from './askScreen'", `import { readAskScreen } from '${askScreenUrl}'`],
  // (Only the module path: the imported names grow, and an exact line silently stopped matching.)
  ["from './menu'", `from '${menuUrl}'`],
])
const agentsUrl = transpileToDataURL('../src/terminal/agents.ts', [
  ["import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]'],
  ["import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'", 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}'],
  [/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false'],
  ["import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: globalThis.__notifySubagents }); const usePrefs = getPrefs'],
  [
    "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
    'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
  ],
  [
    /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
    'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
  ],
  ["from './sessionName'", `from '${sessionNameUrl}'`],
  ["from './sideState'", `from '${sideStateUrl}'`],
  ["from './tmuxRow'", `from '${tmuxRowUrl}'`],
])
const hostsLogicUrl = transpileToDataURL('../src/pages/hostsLogic.ts', [
  ["import { usefulSessionTitle } from '../terminal/tmuxRow'", `import { usefulSessionTitle } from '${tmuxRowUrl}'`],
])

globalThis.__notifySubagents = currentNotifySubagents

const { agentKey } = await import(sessionNameUrl)
const {
  buildAgentGroups,
  groupHeaderCount,
  isTodoRow,
  isWorkingRow,
  rowMatchesQuery,
  rowTasks,
  sliceFoldedGroup,
  visibleChildTasks,
} = await import(agentOrderUrl)
const { parentChildCounts, resolveAgentBgTasks, summarizeBgTasks } = await import(sideStateUrl)
const {
  countedAgents,
  countSummaryAgents,
  listAgents,
  matchQuery,
  noteSessions,
  paneName,
  selectCountedAgents,
  sessionAgents,
  waitingAgents,
  waitingTitle,
  workingAgents,
} = await import(agentsUrl)
const {
  dedupeRowSubtitle,
  isDefaultShellTitle,
  resolveTmuxRowLabels,
  tmuxSingleSubtitle,
  usefulSessionTitle,
} = await import(tmuxRowUrl)
const { buildSessionRowModel } = await import(hostsLogicUrl)

function makeAgent(overrides = {}) {
  return {
    pane_id: 'p1',
    agent: 'claude',
    status: 'idle',
    title: '',
    cwd: '/work/app',
    since: 1000,
    ...overrides,
  }
}

function makeHerdrSession(id, agents, overrides = {}) {
  return {
    id,
    host_id: 1,
    host_name: 'test',
    state: 'running',
    created_at: 1000,
    viewers: 1,
    cols: 80,
    rows: 24,
    title: '',
    persistence: 'herdr',
    mux_session: 'main',
    meta: {
      t: 'herdr',
      workspaces: [{ id: 'w1', label: 'main', agents }],
    },
    ...overrides,
  }
}

function makeListRow(overrides = {}) {
  return {
    key: 'r',
    title: 'Agent',
    where: 'main',
    status: 'idle',
    liveStatus: overrides.status ?? 'idle',
    since: 1000,
    current: false,
    onPick: () => {},
    ...overrides,
  }
}

// ============================================================================
// 1. Table-driven tests for shared waiting / working counting function
// ============================================================================
{
  const NOW = 1_700_000_000_000
  const cases = [
    {
      name: 'notifySubagents=needs: subagent blocked counts, subagent done excluded',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-root', status: 'idle' }),
          makeAgent({ pane_id: 'p-sub-blocked', status: 'blocked', parent_pane: 'p-root' }),
          makeAgent({ pane_id: 'p-sub-done', status: 'done', parent_pane: 'p-root' }),
          makeAgent({ pane_id: 'p-sub-idle-1', status: 'idle', parent_pane: 'p-root' }),
          makeAgent({ pane_id: 'p-sub-idle-2', status: 'idle', parent_pane: 'p-root' }),
        ]),
      ],
      wantWaiting: 1,
      wantWorking: 0,
      wantTabDone: 0,
    },
    {
      name: 'notifySubagents=all: subagent blocked AND subagent done both counted',
      subMode: 'all',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-root', status: 'idle' }),
          makeAgent({ pane_id: 'p-sub-blocked', status: 'blocked', parent_pane: 'p-root' }),
          makeAgent({ pane_id: 'p-sub-done', status: 'done', parent_pane: 'p-root' }),
        ]),
      ],
      wantWaiting: 1,
      wantWorking: 0,
      wantTabDone: 1,
    },
    {
      name: 'notifySubagents=off: subagent blocked excluded, top-level blocked still counted',
      subMode: 'off',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-top-blocked', status: 'blocked' }),
          makeAgent({ pane_id: 'p-root', status: 'idle' }),
          makeAgent({ pane_id: 'p-sub-blocked', status: 'blocked', parent_pane: 'p-root' }),
          makeAgent({ pane_id: 'p-sub-done', status: 'done', parent_pane: 'p-root' }),
        ]),
      ],
      wantWaiting: 1,
      wantWorking: 0,
      wantTabDone: 0,
    },
    {
      name: 'working parent with 5 folded idle subagents -> working=1 (not 6)',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-work', status: 'working' }),
          ...Array.from({ length: 5 }, (_, i) =>
            makeAgent({ pane_id: `p-idle-${i}`, status: 'idle', parent_pane: 'p-work' }),
          ),
        ]),
      ],
      wantWaiting: 0,
      wantWorking: 1,
      wantTabDone: 0,
    },
    {
      name: 'done agent with background server (bg_cmds > 0) -> done=1, working=0, waiting=0',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({
            pane_id: 'p-bg-server',
            status: 'done',
            bg_cmds: 1,
            bg_cmd_list: [{ task: 'srv-1', title: 'pnpm dev', since: NOW - 5000 }],
          }),
        ]),
      ],
      wantWaiting: 0,
      wantWorking: 0,
      wantTabDone: 1,
    },
    {
      name: 'done agent with bg=running (not stale) -> done=1, working=0',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-bg-sub', status: 'done', bg: 'running', bg_since: NOW - 10_000 }),
        ]),
      ],
      wantWaiting: 0,
      wantWorking: 0,
      wantTabDone: 1,
    },
    {
      name: 'idle (seen) agent with background server (bg_cmds > 0) -> working=1, done=0, waiting=0',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({
            pane_id: 'p-idle-server',
            status: 'idle',
            bg_cmds: 1,
            bg_cmd_list: [{ task: 'srv-2', title: 'pnpm dev', since: NOW - 5000 }],
          }),
        ]),
      ],
      wantWaiting: 0,
      wantWorking: 1,
      wantTabDone: 0,
    },
    {
      name: 'idle (seen) agent with bg=running (not stale) -> working=1, done=0',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s1', [
          makeAgent({ pane_id: 'p-idle-bg-sub', status: 'idle', bg: 'running', bg_since: NOW - 10_000 }),
        ]),
      ],
      wantWaiting: 0,
      wantWorking: 1,
      wantTabDone: 0,
    },
    {
      name: 'unopened herdr session (not in terminal tabs) still counted globally, deduplicated across duplicate tabs',
      subMode: 'needs',
      sessions: [
        makeHerdrSession('s-tab', [makeAgent({ pane_id: 'p1', status: 'blocked' })], { host_id: 1, mux_session: 'main' }),
        // Duplicate tab pointing at same herdr session on host 1: must NOT double-count.
        makeHerdrSession('s-tab-dup', [makeAgent({ pane_id: 'p1', status: 'blocked' })], { host_id: 1, mux_session: 'main' }),
        // Another herdr session on host 2 never opened as a terminal tab: MUST be counted.
        makeHerdrSession('s-unopened', [makeAgent({ pane_id: 'p2', status: 'blocked' }), makeAgent({ pane_id: 'p3', status: 'working' })], { host_id: 2, host_name: 'box2', mux_session: 'bg' }),
      ],
      wantWaiting: 2,
      wantWorking: 1,
      wantTabDone: 0,
    },
  ]

  for (const tc of cases) {
    globalThis.__notifySubagents = tc.subMode
    noteSessions(tc.sessions)
    const sel = selectCountedAgents(tc.sessions, { notifySubagents: tc.subMode, now: NOW })
    assert.equal(sel.waiting.length, tc.wantWaiting, `${tc.name}: selectCountedAgents.waiting`)
    assert.equal(sel.working.length, tc.wantWorking, `${tc.name}: selectCountedAgents.working`)
    assert.equal(waitingAgents(tc.sessions, { notifySubagents: tc.subMode, now: NOW }), tc.wantWaiting, `${tc.name}: waitingAgents`)
    assert.equal(workingAgents(tc.sessions, { notifySubagents: tc.subMode, now: NOW }), tc.wantWorking, `${tc.name}: workingAgents`)
    const popup = countedAgents({ notifySubagents: tc.subMode, now: NOW })
    assert.equal(popup.waiting.length, tc.wantWaiting, `${tc.name}: status bar popup waiting`)
    assert.equal(popup.working.length, tc.wantWorking, `${tc.name}: status bar popup working`)
    // Terminal tab counts before mount (sessionAgents) and after mount (countSummaryAgents) must match identically.
    const s0 = tc.sessions[0]
    const beforeMount = sessionAgents(s0, { notifySubagents: tc.subMode, now: NOW })
    const afterMount = countSummaryAgents(s0.meta, { session: s0, notifySubagents: tc.subMode, now: NOW })
    assert.deepEqual(beforeMount, afterMount, `${tc.name}: tab counts before/after mount must match`)
    if (tc.sessions.length === 1) {
      assert.equal(beforeMount.waiting, tc.wantWaiting, `${tc.name}: tab waiting`)
      assert.equal(beforeMount.working, tc.wantWorking, `${tc.name}: tab working`)
      assert.equal(beforeMount.done, tc.wantTabDone, `${tc.name}: tab done`)
    }
  }
  globalThis.__notifySubagents = 'needs'
}

// ============================================================================
// 2. Same-dataset cross-surface consistency:
//    group headers, phone filter button, status bar, popup list, page title,
//    app badge, PageSwitch, and long-group "N more"
// ============================================================================
{
  const NOW = 1_700_000_000_000
  globalThis.__notifySubagents = 'needs'

  const s1 = makeHerdrSession('s1', [
    // Tree 1: idle parent + 1 blocked subagent + 3 idle siblings (all 5 pulled into "todo")
    makeAgent({ pane_id: 'p-t1', status: 'idle', since: 500 }),
    makeAgent({ pane_id: 'p-t1-blk', status: 'blocked', parent_pane: 'p-t1', since: 900 }),
    makeAgent({ pane_id: 'p-t1-i1', status: 'idle', parent_pane: 'p-t1', since: 400 }),
    makeAgent({ pane_id: 'p-t1-i2', status: 'idle', parent_pane: 'p-t1', since: 300 }),
    makeAgent({ pane_id: 'p-t1-i3', status: 'idle', parent_pane: 'p-t1', since: 200 }),
    // Tree 2: working parent + 5 idle subagents (all 6 pulled into "working")
    makeAgent({ pane_id: 'p-t2', status: 'working', since: 800 }),
    ...Array.from({ length: 5 }, (_, i) =>
      makeAgent({ pane_id: `p-t2-i${i}`, status: 'idle', parent_pane: 'p-t2', since: 100 + i }),
    ),
    // Tree 3: done agent with background dev server running -> stays in "todo" until seen!
    makeAgent({
      pane_id: 'p-srv',
      status: 'done',
      bg_cmds: 1,
      bg_cmd_list: [{ task: 'dev-srv', title: 'pnpm dev', since: NOW - 3000 }],
      since: 700,
    }),
    // Tree 4: seen (idle) agent with background dev server running -> belongs to "working"!
    makeAgent({
      pane_id: 'p-srv-seen',
      status: 'idle',
      bg_cmds: 1,
      bg_cmd_list: [{ task: 'dev-srv-2', title: 'pnpm dev', since: NOW - 4000 }],
      since: 650,
    }),
  ])
  // Session 2 (e.g., unopened in terminal tabs): 1 top-level blocked agent
  const s2 = makeHerdrSession(
    's2',
    [makeAgent({ pane_id: 'p-s2-blk', status: 'blocked', since: 950 })],
    { host_id: 2, host_name: 'box2', mux_session: 'work' },
  )
  const sessions = [s1, s2]
  noteSessions(sessions)

  // Build ConvoListRow[] mirroring AgentsChat.buildAgentListRows
  const { rows: agentRows } = listAgents(sessions, NOW)
  const listRows = agentRows.map((r) => {
    const cmds =
      (r.a.status === 'done' || r.a.status === 'idle') && r.a.bg_cmds
        ? { n: r.a.bg_cmds, list: r.a.bg_cmd_list ?? [] }
        : undefined
    return makeListRow({
      key: r.key,
      title: r.a.pane_id,
      status: r.status,
      liveStatus: r.status,
      cmds,
      parentKey: r.a.parent_pane ? agentKey(r.s, r.a.parent_pane) : undefined,
      since: r.a.since,
    })
  })
  const liveKeys = new Set(listRows.map((r) => r.key))
  const groups = buildAgentGroups(listRows, { group: 'status', sort: 'recent', nestChildren: true })
  const todoGroup = groups.find((g) => g.kind === 'todo')
  const workGroup = groups.find((g) => g.kind === 'working')

  // Phone "待处理 {n}" filter button uses isTodoRow (same predicate as todoGroup.headerCount).
  const phoneMineRows = listRows.filter((r) => isTodoRow(r, liveKeys))
  // Status bar + nav badge + PageSwitch + page title + app badge all use selectCountedAgents / waitingAgents.
  const statusBarWaiting = waitingAgents(sessions, { now: NOW })
  const statusBarWorking = workingAgents(sessions, { now: NOW })
  const statusBarPopup = countedAgents({ now: NOW })
  badgeCalls.length = 0
  waitingTitle(statusBarWaiting, sessions)
  const pageSwitchWaiting = waitingAgents(sessions, { now: NOW })

  // Waiting = 2 (p-t1-blk + p-s2-blk); todo headerCount = 3 (2 blocked + 1 unseen done with bg cmd p-srv).
  assert.equal(todoGroup.rows.length, 7, 'todo group contains 5 tree members + 1 top-level blocked row + unseen done p-srv')
  assert.equal(todoGroup.headerCount, 3, 'todo group header count = 3')
  assert.equal(phoneMineRows.length, 3, 'phone filter button count = 3')
  assert.equal(statusBarWaiting, 2, 'status bar waiting = 2')
  assert.equal(statusBarPopup.waiting.length, 2, 'status bar popup waiting list = 2')
  assert.equal(pageSwitchWaiting, 2, 'PageSwitch waiting = 2')
  assert.equal(fakeTitle, '(2) Corral', 'document.title = "(2) Corral"')
  assert.deepEqual(badgeCalls[badgeCalls.length - 1], ['set', 2], 'setAppBadge(2)')

  // Working = 2 (p-t2 + p-srv-seen); NOT 7 (didn't count 5 folded idle subagents under p-t2), NOT including unseen done p-srv.
  assert.equal(workGroup.rows.length, 7, 'working group contains 6 tree members + p-srv-seen')
  assert.equal(workGroup.headerCount, 2, 'working group header count = 2')
  assert.equal(statusBarWorking, 2, 'status bar working = 2')
  assert.equal(statusBarPopup.working.length, 2, 'status bar popup working list = 2')
  assert.equal(isWorkingRow(listRows.find((r) => r.title === 'p-srv')), false)
  assert.equal(isTodoRow(listRows.find((r) => r.title === 'p-srv'), liveKeys), true)
  assert.equal(isWorkingRow(listRows.find((r) => r.title === 'p-srv-seen')), true)
  assert.equal(isTodoRow(listRows.find((r) => r.title === 'p-srv-seen'), liveKeys), false)

  // Search filtering in AgentList: searching for "p-t2" keeps only matching rows and updates headerCount accurately.
  const searchQuery = 'p-t2'
  const filtered = listRows.filter((r) => rowMatchesQuery(r, searchQuery, matchQuery))
  const filteredGroups = buildAgentGroups(filtered, { group: 'status', sort: 'recent', nestChildren: true, allKeys: liveKeys })
  assert.equal(filteredGroups.find((g) => g.kind === 'working')?.headerCount, 1)
  assert.equal(filteredGroups.find((g) => g.kind === 'todo'), undefined)

  // Long idle group with nested children: headerCount and "还有 {n} 个" count TOP-LEVEL rows only!
  const idleRows = []
  for (let i = 1; i <= 7; i++) {
    idleRows.push(makeListRow({ key: `idle-p${i}`, title: `Idle Parent ${i}`, status: 'idle', since: 1000 - i * 10 }))
    for (let j = 1; j <= 3; j++) {
      idleRows.push(
        makeListRow({
          key: `idle-p${i}-c${j}`,
          title: `Idle Child ${i}.${j}`,
          status: 'idle',
          parentKey: `idle-p${i}`,
          since: 900 - i * 10 - j,
        }),
      )
    }
  }
  const idleGroups = buildAgentGroups(idleRows, { group: 'status', sort: 'recent', nestChildren: true })
  const idleGroup = idleGroups.find((g) => g.kind === 'idle')
  assert.equal(idleGroup.rows.length, 28, '7 parents + 21 nested idle children')
  assert.equal(idleGroup.headerCount, 7, 'idle group header shows 7 top-level rows (not 28)')
  const slicedClosed = sliceFoldedGroup(idleGroup.rows, {
    tree: idleGroup.tree,
    labelKey: idleGroup.labelKey,
    collapsed: false,
    opened: false,
    searching: false,
    limit: 5,
  })
  assert.equal(slicedClosed.long, true)
  assert.equal(slicedClosed.folds, true)
  assert.equal(slicedClosed.restTopCount, 2, '"还有 2 个" (2 hidden top-level parents, NOT 8 with children)')
  // 3 top-level idle parents with 3 children each (12 rows total > 5) must NOT trigger long folding!
  const shortIdleGroups = buildAgentGroups(idleRows.slice(0, 12), { group: 'status', sort: 'recent', nestChildren: true })
  const shortIdle = shortIdleGroups.find((g) => g.kind === 'idle')
  assert.equal(shortIdle.headerCount, 3)
  const shortSlice = sliceFoldedGroup(shortIdle.rows, {
    tree: shortIdle.tree,
    labelKey: shortIdle.labelKey,
    collapsed: false,
    opened: false,
    searching: false,
    limit: 5,
  })
  assert.equal(shortSlice.long, false, '3 top-level parents must not fold even when 12 rows including children')
  assert.equal(shortSlice.restTopCount, 0)
}

// ============================================================================
// 3. Parent row capsule count === visible active children when expanded
//    (including search filtering & host-scan overflow exclusion)
// ============================================================================
{
  const hostList8 = Array.from({ length: 8 }, (_, i) => ({
    task: `cmd-${i + 1}`,
    title: `watch-task-${i + 1}`,
    desc: i === 0 ? 'Watch deployment logs' : `Run worker ${i + 1}`,
    since: 1000 + i,
  }))
  const rawCmds9 = { n: 9, list: hostList8, tasks: [...hostList8.map((c) => c.task), 'cmd-9-overflow'] }
  const bg = resolveAgentBgTasks({ herdrTasks: rowTasks([], rawCmds9), rawCmds: rawCmds9 })
  assert.equal(bg.count, 8, 'header "后台 N" excludes non-rendered host overflow (8, not 9)')
  assert.equal(bg.overflowCount, 0)

  const parentRow = makeListRow({
    key: 'parent',
    title: 'Main Agent',
    where: 'main',
    status: 'working',
    tasks: bg.tasks,
    cmds: rawCmds9,
    bgOverflow: 1,
  })
  const kids = [
    makeListRow({ key: 'kid-work', title: 'Working Sub', status: 'working', parentKey: 'parent' }),
    makeListRow({ key: 'kid-idle', title: 'Idle Sub', status: 'idle', parentKey: 'parent' }),
  ]

  // Unfiltered: 1 active nested subagent + 8 visible live cmds = 9 (NOT 10 with overflow, NOT 11 with idle sub)
  const unfilteredCounts = parentChildCounts(parentRow, kids)
  const unfilteredVisibleActive =
    kids.filter((k) => k.status === 'working' || k.status === 'blocked').length +
    visibleChildTasks(parentRow, '', false, matchQuery).filter((t) => t.live !== false).length
  assert.equal(unfilteredCounts.count, 9)
  assert.equal(unfilteredCounts.count, unfilteredVisibleActive, 'capsule count equals visible active child rows')

  // Search matching ONLY one child command ("deployment"):
  const q = 'deployment'
  const matchedKids = kids.filter((k) => rowMatchesQuery(k, q, matchQuery))
  const matchedTasks = visibleChildTasks(parentRow, q, false, matchQuery)
  const searchedCounts = parentChildCounts(parentRow, matchedKids, { tasks: matchedTasks })
  assert.equal(matchedKids.length, 0)
  assert.equal(matchedTasks.length, 1)
  assert.equal(searchedCounts.count, 1, 'search-filtered capsule count must match the 1 visible matching command')
  assert.equal(searchedCounts.count, matchedTasks.filter((t) => t.live !== false).length)
}

// ============================================================================
// 4. Item 9: Default shell title filtering & title/subtitle deduplication
// ============================================================================
{
  // Shell default title detection
  assert.equal(isDefaultShellTitle('dc200318ea8f: ~'), true)
  assert.equal(isDefaultShellTitle('dc200318ea8f: ~/projects/corral'), true)
  assert.equal(isDefaultShellTitle('dc200318ea8f: /var/log'), true)
  assert.equal(isDefaultShellTitle('alice@dev-box: ~'), true)
  assert.equal(isDefaultShellTitle('root@10.0.0.1: /etc/nginx'), true)
  assert.equal(isDefaultShellTitle('~'), true)
  assert.equal(isDefaultShellTitle('dc200318ea8f', 'dc200318ea8f'), true)

  // Real informative titles MUST be preserved
  assert.equal(isDefaultShellTitle('fix-auth-flow'), false)
  assert.equal(isDefaultShellTitle('Approve DB migration'), false)
  assert.equal(isDefaultShellTitle('cargo build --release'), false)
  assert.equal(isDefaultShellTitle('fix: /api/auth'), false)
  assert.equal(isDefaultShellTitle('feat: /users endpoint'), false)
  assert.equal(isDefaultShellTitle('https://example.com/docs'), false)

  // paneName also filters shell default titles
  assert.equal(paneName(makeAgent({ title: 'dc200318ea8f: ~' })), '')
  assert.equal(paneName(makeAgent({ title: 'alice@box: ~/work' })), '')
  assert.equal(paneName(makeAgent({ title: '修复首页图片懒加载' })), '修复首页图片懒加载')

  // Hosts page running herdr session row: filters "dc200318ea8f: ~" from subtitle!
  const tr = (key, params = {}) =>
    ({
      'hosts.herdrWaiting': `${params.n} 个智能体在等你`,
      'hosts.herdrWorking': `${params.n} 个智能体在工作`,
      'hosts.herdrDone': `${params.n} 个智能体做完了`,
    })[key] ?? key
  const hostRow = buildSessionRowModel({
    session: makeHerdrSession('s-host', [], { host_name: 'test', title: 'dc200318ea8f: ~' }),
    which: 'main',
    agents: { waiting: 1, working: 0, done: 0, lost: false },
    stale: false,
    relCreated: '刚刚',
    tr,
  })
  assert.equal(hostRow.subtitle, '1 个智能体在等你 · test · 刚刚')
  assert.equal(hostRow.confirmLabel, 'main')

  // usefulSessionTitle also drops title === host_name
  assert.equal(usefulSessionTitle('test', { which: 'main', hostName: 'test' }), '')
  assert.equal(usefulSessionTitle('fix-auth-flow', { which: 'main', hostName: 'test' }), 'fix-auth-flow')

  // Subtitle deduplication: "tmux-box · corral-admin" must not repeat "tmux-box"
  assert.equal(dedupeRowSubtitle('tmux-box · corral-admin', ['tmux-box']), '')
  assert.equal(dedupeRowSubtitle('tmux-box · corral-admin', ['tmux-box', 'corral-admin']), '')
  assert.equal(dedupeRowSubtitle('Fix login', ['tmux-box']), 'tmux-box')
  assert.equal(dedupeRowSubtitle('acme-web', ['test', '修复首页图片懒加载', 'test']), 'test · 修复首页图片懒加载')
  assert.equal(dedupeRowSubtitle('mybot', ['mybot', 'box']), 'box')

  // tmuxSingleSubtitle & resolveTmuxRowLabels also dedupe against title & filter shell default paneTitle
  assert.equal(
    tmuxSingleSubtitle({ hostName: 'tmux-box', sessionName: 'corral-admin', title: 'tmux-box · corral-admin' }),
    '',
  )
  const tmuxResolved = resolveTmuxRowLabels(
    [
      {
        key: 'k1',
        sessionKey: 'g1',
        hostName: 'tmux-box',
        sessionName: 'corral-admin',
        hostShort: 'dc200318ea8f',
        windowName: 'claude',
        autoRename: true,
        paneId: '%1',
        currentCmd: 'claude',
        agent: 'mybot',
        cwd: '',
        paneTitle: 'dc200318ea8f: ~',
        sessionTitle: '',
      },
    ],
    { hosts: 2, hasAgentIcon: () => false },
  )
  // title falls back to 'mybot'; unknownAgent 'mybot' must not repeat in `where`, and 'dc200318ea8f: ~' is filtered.
  assert.deepEqual(tmuxResolved.get('k1'), { title: 'mybot', where: 'tmux-box · corral-admin' })
}

// ============================================================================
// 5. Wiring guards for all 10 items + unused i18n cleanup
// ============================================================================
{
  const appSrc = readSrc('../src/app.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
  const termSrc = readSrc('../src/pages/Terminal.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

  // Item 1 & 7: Conversation.tsx renders g.headerCount and uses sliceFoldedGroup
  assert.ok(!convoSrc.includes('>{all.length}<'), 'group headers must not render raw all.length')
  assert.ok(convoSrc.includes('{g.headerCount}'), 'group headers must render g.headerCount')
  assert.ok(convoSrc.includes('sliceFoldedGroup('), 'long group folding must use sliceFoldedGroup')

  // Item 2 & C05: AgentsChat PhoneList uses shared waiting/unseen predicates from agentOrder
  assert.ok(agentsChatSrc.includes('rows.filter((r) => isWaitingForUserRow(r))'), 'PhoneList waiting filter must use isWaitingForUserRow')
  assert.ok(agentsChatSrc.includes('rows.filter((r) => isUnseenDoneRow(r, liveKeys))'), 'PhoneList unseen filter must use isUnseenDoneRow')

  // Item 4: Global WaitingTitleSync in App.tsx, removed from AgentsChat & TerminalTabs
  assert.ok(appSrc.includes('<WaitingTitleSync />'), 'App.tsx must mount WaitingTitleSync')
  assert.ok(!agentsChatSrc.includes('waitingTitle('), 'AgentsChat must not manage waitingTitle separately')
  assert.ok(!tabsSrc.includes('waitingTitle('), 'TerminalTabs must not manage waitingTitle separately')

  // Item 5 & 8: PageSwitch uses global useWaitingCount; TabBar uses sessionAgents; Terminal uses countSummaryAgents
  assert.ok(tabsSrc.includes('const globalWaiting = useWaitingCount(false)'), 'PageSwitch must use global useWaitingCount')
  assert.ok(!tabsSrc.includes('waitingAgents(tabs)'), 'PageSwitch must not count only open tabs')
  assert.ok(tabsSrc.includes('sessionAgents(s, { notifySubagents })'), 'TabBar must use shared sessionAgents')
  assert.ok(termSrc.includes('countSummaryAgents(herdr, { notifySubagents: prefs.notifySubagents })'), 'Terminal.tsx must use shared countSummaryAgents')

  // Item 9: whereOf does not hardcode duplicate 'tmux'
  assert.ok(!agentsChatSrc.includes("[host, 'tmux']"), 'whereOf must not duplicate inline tmux badge')

  // Item 10: Unused i18n keys deleted
  for (const dead of [
    'agents.sumWaiting',
    'agents.sumWorking',
    'agents.sumDone',
    'agents.sumAll',
    'agents.sumHint',
    'convo.statusBar.waiting',
    'convo.statusBar.working',
  ]) {
    assert.ok(!i18nSrc.includes(`'${dead}'`), `unused i18n key ${dead} must be deleted`)
  }
}

console.log('counts-consistency: all tests passed')
