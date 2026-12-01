import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

function loadTs(rel) {
  const srcPath = fileURLToPath(new URL(rel, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const subMod = await loadTs('../src/terminal/subagentSummary.ts')
const orderMod = await loadTs('../src/terminal/agentOrder.ts')
const storageMod = await loadTs('../src/storage.ts')

const {
  collectTurnSubagentBatches,
  extractSubagentResultLine,
  isPureSubagentWorkGroup,
  summarizeDispatchedSubagents,
} = subMod
const {
  allChildrenByParent,
  buildAgentGroups,
  childProgressOf,
  IDLE_CHILDREN_KEEP,
  idleFoldKey,
  isFoldableIdleChild,
  listOrder,
  showMobileChildProgress,
  splitIdleChildren,
  visibleNavEntries,
} = orderMod
const { keptNames, keepNames, subscribeKeptNames, toggleKeptName } = storageMod

function row(partial) {
  return {
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  }
}

// =============================================================================
// 1. Multi-subagent dispatch summary card
// =============================================================================

// 1a. Single subagent does NOT produce a summary card (keeps existing single-link UI).
{
  const one = [{ id: 't1', name: 'Agent', title: 'Audit logs', agent_id: 'abc12345', done: true, result: 'All clean.' }]
  assert.equal(summarizeDispatchedSubagents(one), null)
  assert.equal(summarizeDispatchedSubagents([]), null)
}

// 1b. Multiple subagents: running (via RunningWork list + !done live), done, failed omitted when error field missing.
{
  const now = Date.parse('2026-12-02T05:00:30.000Z')
  const tools = [
    // Async Claude agent: tool_result returned (done: true), still listed in RunningWork.
    { id: 't1', name: 'Agent', title: 'Inspect backend', agent_id: 'sub00001', done: true, result: 'Async agent launched successfully.' },
    // Completed subagent whose text mentions "error" but has NO `error` boolean -> must NOT be counted as failed!
    { id: 't2', name: 'Agent', title: 'Check tests', agent_id: 'sub00002', done: true, result: 'Found 0 error cases in tests.\nSecond line.' },
    // Synchronous subagent still running (!done && live).
    { id: 't3', name: 'Agent', title: 'Scan docs', done: false },
  ]
  const running = [
    { id: 'sub00001', what: 'Inspect backend', kind: 'agent', ts: '2026-12-02T05:00:00.000Z', note: 'Reading herdr.go' },
  ]
  const scanned = [
    { id: 'sub00001', what: 'Inspect backend', ts: '2026-12-02T04:59:50.000Z', tokens: 12400 },
  ]
  const startTimes = new Map([[tools[2], Date.parse('2026-12-02T05:00:20.000Z')]])

  const sum = summarizeDispatchedSubagents(tools, { live: true, running, scanned, startTimes, now })
  assert.ok(sum)
  assert.equal(sum.total, 3)
  assert.equal(sum.runningCount, 2)
  assert.equal(sum.doneCount, 1)
  assert.equal(sum.failedCount, 0) // missing error field -> 0 (not displayed!)
  assert.equal(sum.hasRunning, true)
  // sub00001 ran 40s (from scan.ts), t3 ran 10s -> total wall-clock 40s.
  assert.equal(sum.totalDurationMs, 40000)
  assert.equal(sum.totalTokens, 12400)
  assert.equal(sum.items[0].status, 'running')
  assert.equal(sum.items[0].durationMs, 40000)
  assert.equal(sum.items[0].tokens, 12400)
  assert.equal(sum.items[0].resultLine, 'Reading herdr.go')
  assert.equal(sum.items[1].status, 'done')
  assert.equal(sum.items[1].resultLine, 'Found 0 error cases in tests.')
  assert.equal(sum.items[2].status, 'running')
  assert.equal(sum.items[2].durationMs, 10000)
}

// 1c. Explicit reliable `error: true` IS counted as failed; `error: false` / undefined is NOT.
{
  const tools = [
    { id: 't1', name: 'Agent', title: 'Task A', agent_id: 'sub10001', done: true, error: true, result: 'Tool execution failed: permission denied' },
    { id: 't2', name: 'Agent', title: 'Task B', agent_id: 'sub10002', done: true, error: false, result: 'Completed cleanly' },
    { id: 't3', name: 'Agent', title: 'Task C', agent_id: 'sub10003', done: true, result: '{"agent_id":"01a1909b-aa1e-76f1-ad4d-0bf3d35d3293","nickname":"Euclid"}' },
  ]
  const sum = summarizeDispatchedSubagents(tools, { live: false })
  assert.ok(sum)
  assert.equal(sum.total, 3)
  assert.equal(sum.runningCount, 0)
  assert.equal(sum.doneCount, 2)
  assert.equal(sum.failedCount, 1)
  assert.equal(sum.items[0].status, 'failed')
  assert.equal(sum.items[0].resultLine, 'Tool execution failed: permission denied')
  assert.equal(sum.items[1].status, 'done')
  assert.equal(sum.items[1].resultLine, 'Completed cleanly')
  // Codex launch JSON receipt is filtered out rather than displayed as result text.
  assert.equal(sum.items[2].resultLine, '')
  assert.equal(extractSubagentResultLine('Async agent launched successfully.'), '')
}

// =============================================================================
// 2. Idle child row folding, persistence, and keyboard order
// =============================================================================

// 2a. <= 2 idle children are NOT folded.
{
  const kids = [
    row({ key: 'c1', title: 'Idle 1', status: 'idle', parentKey: 'p', createdAt: 100 }),
    row({ key: 'c2', title: 'Idle 2', status: 'idle', parentKey: 'p', createdAt: 200 }),
  ]
  const sp = splitIdleChildren(kids, false)
  assert.equal(IDLE_CHILDREN_KEEP, 2)
  assert.deepEqual(sp.visible.map((r) => r.key), ['c1', 'c2'])
  assert.deepEqual(sp.folded, [])
}

// 2b. > 2 idle children fold only excess idle rows; working/blocked/failed/current/pinned stay visible!
{
  const kids = [
    row({ key: 'blocked', title: 'Waiting', status: 'blocked', parentKey: 'p', createdAt: 50 }),
    row({ key: 'working', title: 'Working', status: 'working', parentKey: 'p', createdAt: 100 }),
    row({ key: 'failed', title: 'Failed', status: 'done', failed: 'rate_limit', parentKey: 'p', createdAt: 150 }),
    row({ key: 'current', title: 'Viewing', status: 'idle', current: true, parentKey: 'p', createdAt: 200 }),
    row({ key: 'pinned', title: 'Pinned', status: 'idle', pinned: 0, parentKey: 'p', createdAt: 250 }),
    row({ key: 'idle1', title: 'Idle 1', status: 'idle', parentKey: 'p', createdAt: 300 }),
    row({ key: 'idle2', title: 'Idle 2', status: 'idle', parentKey: 'p', createdAt: 400 }),
    row({ key: 'idle3', title: 'Idle 3', status: 'idle', parentKey: 'p', createdAt: 500 }),
    row({ key: 'idle4', title: 'Idle 4', status: 'done', parentKey: 'p', createdAt: 600 }),
  ]
  assert.equal(isFoldableIdleChild(kids[0]), false) // blocked
  assert.equal(isFoldableIdleChild(kids[1]), false) // working
  assert.equal(isFoldableIdleChild(kids[2]), false) // failed
  assert.equal(isFoldableIdleChild(kids[3]), false) // current
  assert.equal(isFoldableIdleChild(kids[4]), false) // pinned
  assert.equal(isFoldableIdleChild(kids[5]), true)  // idle1
  assert.equal(isFoldableIdleChild(kids[8]), true)  // idle4 (done, not failed)

  const collapsed = splitIdleChildren(kids, false)
  assert.deepEqual(
    collapsed.visible.map((r) => r.key),
    ['blocked', 'working', 'failed', 'current', 'pinned', 'idle1', 'idle2'],
  )
  assert.deepEqual(collapsed.folded.map((r) => r.key), ['idle3', 'idle4'])

  const expanded = splitIdleChildren(kids, true)
  assert.equal(expanded.visible.length, kids.length)
  assert.deepEqual(expanded.folded, [])
}

// 2c. Keyboard order: listOrder skips folded rows; visibleNavEntries includes selectable idle-fold row;
// expanding via expandedIdleParents reveals all folded children.
{
  const rows = [
    row({ key: 'p', title: 'Parent', status: 'idle', since: 100 }),
    row({ key: 'w1', title: 'Worker', status: 'working', since: 500, parentKey: 'p', createdAt: 10 }),
    row({ key: 'i1', title: 'Idle 1', status: 'idle', since: 200, parentKey: 'p', createdAt: 20 }),
    row({ key: 'i2', title: 'Idle 2', status: 'idle', since: 210, parentKey: 'p', createdAt: 30 }),
    row({ key: 'i3', title: 'Idle 3', status: 'idle', since: 220, parentKey: 'p', createdAt: 40 }),
    row({ key: 'i4', title: 'Idle 4', status: 'idle', since: 230, parentKey: 'p', createdAt: 50 }),
    row({ key: 'solo', title: 'Other', status: 'idle', since: 50 }),
  ]

  // Folded (default): i3 and i4 are skipped by listOrder.
  assert.deepEqual(
    listOrder(rows, { group: 'status', sort: 'recent', nestChildren: true }).map((r) => r.key),
    ['p', 'w1', 'i1', 'i2', 'solo'],
  )

  // Keyboard navigation sequence includes the selectable merged row after i2.
  const navCollapsed = visibleNavEntries(rows, { group: 'status', sort: 'recent', nestChildren: true })
  assert.deepEqual(
    navCollapsed.map((e) => (e.kind === 'row' ? e.key : `${e.kind}:${e.parentKey}:${e.count}`)),
    ['p', 'w1', 'i1', 'i2', 'idle-fold:p:2', 'solo'],
  )
  assert.equal(navCollapsed[4].key, idleFoldKey('p'))
  assert.deepEqual(navCollapsed[4].hiddenKeys, ['i3', 'i4'])

  // Expanded: all rows included, merged fold entry gone.
  assert.deepEqual(
    listOrder(rows, { group: 'status', sort: 'recent', nestChildren: true, expandedIdleParents: ['p'] }).map((r) => r.key),
    ['p', 'w1', 'i1', 'i2', 'i3', 'i4', 'solo'],
  )
  const navExpanded = visibleNavEntries(rows, { group: 'status', sort: 'recent', nestChildren: true, expandedIdleParents: ['p'] })
  assert.deepEqual(
    navExpanded.map((e) => e.key),
    ['p', 'w1', 'i1', 'i2', 'i3', 'i4', 'solo'],
  )
}

// 2d. Expansion state persistence via localStorage (keptNames / keepNames, same as SIDE_PARENT_FOLD_KEY).
{
  const store = new Map()
  globalThis.window = {
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
  }
  const KEY = 'corral.convo.idleOpen'
  assert.deepEqual(keptNames(KEY), [])
  keepNames(KEY, ['p1', 'p2'])
  assert.deepEqual(keptNames(KEY), ['p1', 'p2'])
  keepNames(KEY, ['p2'])
  assert.deepEqual(keptNames(KEY), ['p2'])
  delete globalThis.window
}

// =============================================================================
// 3. Stable child ordering (waiting first, rest by createdAt ascending)
// =============================================================================
{
  const makeSnapshot = (c1Status, c1Since, c2Status, c2Since, c3Status, c3Since) => [
    row({ key: 'parentA', title: 'Tree A', status: 'idle', since: 100 }),
    row({ key: 'c1', title: 'First Born', status: c1Status, since: c1Since, parentKey: 'parentA', createdAt: 1000 }),
    row({ key: 'c2', title: 'Second Born', status: c2Status, since: c2Since, parentKey: 'parentA', createdAt: 2000 }),
    row({ key: 'c3', title: 'Third Born', status: c3Status, since: c3Since, parentKey: 'parentA', createdAt: 3000 }),
    row({ key: 'parentB', title: 'Tree B', status: 'working', since: 400 }),
  ]

  // Wave 1: c1 working (since 500), c2 idle (since 900), c3 working (since 800).
  // Children MUST stay in creation order [c1, c2, c3] despite different `since` and status!
  const g1 = buildAgentGroups(makeSnapshot('working', 500, 'idle', 900, 'working', 800), { group: 'status', sort: 'recent', nestChildren: true })
  const work1 = g1.find((g) => g.kind === 'working')
  assert.ok(work1)
  // Tree A has maxSince=900 > Tree B since=400, so Tree A comes before Tree B.
  assert.deepEqual(work1.rows.map((r) => r.key), ['parentA', 'c1', 'c2', 'c3', 'parentB'])

  // Wave 2: c1 becomes idle (since 1200), c2 becomes working (since 1100), c3 stays idle (since 1300).
  // Child order MUST NOT jump! Still [c1, c2, c3].
  const g2 = buildAgentGroups(makeSnapshot('idle', 1200, 'working', 1100, 'idle', 1300), { group: 'status', sort: 'recent', nestChildren: true })
  const work2 = g2.find((g) => g.kind === 'working')
  assert.deepEqual(work2.rows.map((r) => r.key), ['parentA', 'c1', 'c2', 'c3', 'parentB'])

  // Wave 3: c3 becomes blocked (waiting for user) -> c3 jumps to the front of parentA's children,
  // while c1 and c2 keep creation order [c3, c1, c2].
  const g3 = buildAgentGroups(makeSnapshot('idle', 1200, 'working', 1100, 'blocked', 1400), { group: 'status', sort: 'recent', nestChildren: true })
  const todo3 = g3.find((g) => g.kind === 'todo')
  assert.ok(todo3)
  assert.deepEqual(todo3.rows.map((r) => r.key), ['parentA', 'c3', 'c1', 'c2'])
}

// =============================================================================
// 4. Mobile (< 760px) flat-list parent progress badge
// =============================================================================
{
  // Narrow phone (< 760, flat) -> shown; tablet portrait (820), landscape (1180), desktop (1440), and 760 -> hidden.
  assert.equal(showMobileChildProgress(390, true), true)
  assert.equal(showMobileChildProgress(759, true), true)
  assert.equal(showMobileChildProgress(760, true), false)
  assert.equal(showMobileChildProgress(820, true), false)
  assert.equal(showMobileChildProgress(1180, true), false)
  assert.equal(showMobileChildProgress(1440, true), false)
  assert.equal(showMobileChildProgress(390, false), false)

  // Progress counts: completed (idle / non-failed done) over total (herdr children + running bg CLI agents).
  const kids = [
    row({ key: 'k1', title: 'K1', status: 'done' }),
    row({ key: 'k2', title: 'K2', status: 'idle' }),
    row({ key: 'k3', title: 'K3', status: 'working' }),
    row({ key: 'k4', title: 'K4', status: 'blocked' }),
    row({ key: 'k5', title: 'K5', status: 'done', failed: 'server_error' }),
  ]
  assert.deepEqual(childProgressOf(kids, 0), { done: 2, total: 5 })
  assert.deepEqual(childProgressOf(kids, 1), { done: 2, total: 6 })
  assert.equal(childProgressOf([], 0), null)
}

// =============================================================================
// 5. Source & CSS contract guards (lazy subscan, responsive & touch >= 44px)
// =============================================================================
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

  // SubagentBatch only invokes useSubScan when expanded && hasRunningNative.
  assert.match(convoSrc, /useSubScan\(scanOf,\s*expanded\s*&&\s*hasRunningNative,\s*true\)/)
  // Idle fold persistence key matches SIDE_PARENT_FOLD_KEY pattern.
  assert.match(convoSrc, /const SIDE_IDLE_OPEN_KEY = 'corral\.convo\.idleOpen'/)
  // Merged idle row is a keyboard-navigable button with data-row and rowNav.
  assert.match(convoSrc, /data-row=\{foldRowKey\}/)
  // Mobile progress badge hidden >= 760px in CSS too.
  assert.match(css, /@media \(min-width: 760px\) \{\s*\.convo-list-subprog \{ display: none; \}\s*\}/)
  // Coarse pointer touch targets >= 44px for summary card & idle fold row.
  assert.match(css, /\.convo-subbatch-head \{ min-height: 44px;/)
  assert.match(css, /\.convo-subbatch-row \{ min-height: 44px;/)
  assert.match(css, /\.convo-list-row\.is-child,\s*\.convo-list-row\.is-idle-fold \{ min-height: 44px;/)
}

// =============================================================================
// 6. Round-1 Review Regressions (Fixes 1, 2, 3, 4, 5, 9, 10)
// =============================================================================

// fix1_terminal_states_and_count_invariant
{
  const tools = [
    { id: 'c1', name: 'Agent', title: 'Codex errored', agent_id: 'a1', done: true, sub_status: 'errored', error: true, result: 'boom' },
    { id: 'c2', name: 'Agent', title: 'Codex not_found', agent_id: 'a2', done: true, sub_status: 'not_found', error: true },
    { id: 'c3', name: 'Agent', title: 'Codex shutdown', agent_id: 'a3', done: true, sub_status: 'shutdown' },
    { id: 'c4', name: 'Agent', title: 'Codex completed', agent_id: 'a4', done: true, sub_status: 'completed', result: 'all good' },
    // Claude sync subagent interrupted before tool_result returned (!done, turn no longer live).
    { id: 'c5', name: 'Agent', title: 'Claude interrupted sync', done: false },
  ]
  const sum = summarizeDispatchedSubagents(tools, { live: false })
  assert.ok(sum)
  assert.equal(sum.total, 5)
  assert.equal(sum.runningCount, 0)
  assert.equal(sum.doneCount, 1)
  assert.equal(sum.failedCount, 2)
  assert.equal(sum.interruptedCount, 2)
  assert.equal(sum.runningCount + sum.doneCount + sum.failedCount + sum.interruptedCount, sum.total)
  assert.deepEqual(
    sum.items.map((x) => x.status),
    ['failed', 'failed', 'interrupted', 'done', 'interrupted'],
  )

  // Both Claude sync calls interrupted before returning: must NOT produce total=2 with 0/0/0 counts.
  const interruptedPair = [
    { id: 's1', name: 'Agent', title: 'Sync A', done: false },
    { id: 's2', name: 'Agent', title: 'Sync B', done: false },
  ]
  const sumPair = summarizeDispatchedSubagents(interruptedPair, { live: false })
  assert.ok(sumPair)
  assert.equal(sumPair.total, 2)
  assert.equal(sumPair.interruptedCount, 2)
  assert.equal(sumPair.runningCount + sumPair.doneCount + sumPair.failedCount + sumPair.interruptedCount, sumPair.total)

  // Both zh and en i18n keys must exist for interrupted state.
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  assert.match(i18nSrc, /'convo\.subBatch\.interrupted':\s*'\{n\} 个已中断'/)
  assert.match(i18nSrc, /'convo\.subBatch\.interrupted':\s*'\{n\} interrupted'/)
  assert.match(i18nSrc, /'convo\.subBatch\.status\.interrupted':\s*'已中断'/)
  assert.match(i18nSrc, /'convo\.subBatch\.status\.interrupted':\s*'Interrupted'/)
}

// fix2_dedup_replayed_call_id
{
  const replayedSingle = [
    { id: 'call_same', name: 'Agent', title: 'Check build', agent_id: 'a1', done: false },
    { id: 'call_same', name: 'Agent', title: 'Check build', agent_id: 'a1', done: true, result: 'OK' },
  ]
  // Single subagent replayed twice must NOT be counted as 2 dispatches!
  assert.equal(summarizeDispatchedSubagents(replayedSingle, { live: false }), null)

  const t0 = Date.parse('2026-12-02T05:00:00.000Z')
  const t1 = Date.parse('2026-12-02T05:00:10.000Z')
  const t2 = Date.parse('2026-12-02T05:00:25.000Z')
  const aFirst = { id: 'call_1', name: 'Agent', title: 'Task 1', agent_id: 'a1', done: false }
  const aReplay = { id: 'call_1', name: 'Agent', title: 'Task 1', agent_id: 'a1', done: true, result: 'Done 1', ended_at: '2026-12-02T05:00:30.000Z' }
  const bOnly = { id: 'call_2', name: 'Agent', title: 'Task 2', agent_id: 'a2', done: true, result: 'Done 2', ended_at: '2026-12-02T05:00:40.000Z' }
  const starts = new Map([
    [aFirst, t0],
    [aReplay, t1],
    [bOnly, t2],
  ])
  const sum = summarizeDispatchedSubagents([aFirst, aReplay, bOnly], { live: false, startTimes: starts })
  assert.ok(sum)
  assert.equal(sum.total, 2)
  assert.equal(sum.doneCount, 2)
  assert.equal(sum.items[0].startMs, t0) // earliest start kept
  assert.equal(sum.items[0].resultLine, 'Done 1') // freshest result kept
  assert.equal(sum.totalDurationMs, 40000) // t0 -> 05:00:40
}

// fix3_monotonic_and_retained_duration
{
  const t0 = Date.parse('2026-12-02T05:00:00.000Z')
  const t30 = Date.parse('2026-12-02T05:00:30.000Z')
  const t60 = Date.parse('2026-12-02T05:01:00.000Z')
  const t65 = Date.parse('2026-12-02T05:01:05.000Z')
  const t80 = Date.parse('2026-12-02T05:01:20.000Z')

  const taskA = { id: 'a', name: 'Agent', title: 'Early Task', agent_id: 'subA', done: true }
  const taskB = { id: 'b', name: 'Agent', title: 'Later Task', agent_id: 'subB', done: true }
  const starts = new Map([
    [taskA, t0],
    [taskB, t30],
  ])

  // T=60s: both running -> 60s
  const s1 = summarizeDispatchedSubagents([taskA, taskB], {
    live: true,
    startTimes: starts,
    running: [
      { id: 'subA', what: 'Early Task', kind: 'agent', ts: '2026-12-02T05:00:00.000Z' },
      { id: 'subB', what: 'Later Task', kind: 'agent', ts: '2026-12-02T05:00:30.000Z' },
    ],
    now: t60,
  })
  assert.equal(s1.totalDurationMs, 60000)

  // T=65s: earlier-started taskA finishes, taskB still running -> MUST stay monotonic at 65s (NOT drop to 35s!)
  const taskADone = { ...taskA, ended_at: '2026-12-02T05:01:05.000Z' }
  const starts2 = new Map([
    [taskADone, t0],
    [taskB, t30],
  ])
  const s2 = summarizeDispatchedSubagents([taskADone, taskB], {
    live: true,
    startTimes: starts2,
    running: [{ id: 'subB', what: 'Later Task', kind: 'agent', ts: '2026-12-02T05:00:30.000Z' }],
    now: t65,
  })
  assert.equal(s2.totalDurationMs, 65000)

  // T=80s: all finished -> final duration retained as earliestStart -> latestEnd (80s), NOT undefined!
  const taskBDone = { ...taskB, ended_at: '2026-12-02T05:01:20.000Z' }
  const starts3 = new Map([
    [taskADone, t0],
    [taskBDone, t30],
  ])
  const s3 = summarizeDispatchedSubagents([taskADone, taskBDone], {
    live: false,
    startTimes: starts3,
    running: [],
    now: t80 + 10000,
  })
  assert.equal(s3.hasRunning, false)
  assert.equal(s3.totalDurationMs, 80000)

  // Legacy log without ended_at falls back to batchEndMs and still retains final duration.
  const sFallback = summarizeDispatchedSubagents([taskA, taskB], {
    live: false,
    startTimes: starts,
    batchEndMs: t80,
    now: t80 + 10000,
  })
  assert.equal(sFallback.totalDurationMs, 80000)
}

// fix4_turn_level_batch_across_interleaved_text
{
  const p1 = { kind: 'tool', tool: { id: 'k1', name: 'Agent', title: 'First sub', agent_id: 'a1', done: true } }
  const p2 = { kind: 'tool', tool: { id: 'k2', name: 'Agent', title: 'Second sub', agent_id: 'a2', done: true } }
  const p3 = { kind: 'tool', tool: { id: 'k3', name: 'Agent', title: 'Next turn sub', agent_id: 'a3', done: true } }
  const times = new Map([
    [p1, '2026-12-02T05:00:00.000Z'],
    [p2, '2026-12-02T05:00:05.000Z'],
    [p3, '2026-12-02T05:01:00.000Z'],
  ])
  const list = [
    { kind: 'user', e: { id: 'u1', role: 'user', parts: [] } },
    { kind: 'work', key: 'w1', steps: [p1], live: false },
    { kind: 'text', key: 'txt1' },
    { kind: 'work', key: 'w2', steps: [p2], live: false },
    { kind: 'answer', key: 'ans1', ts: '2026-12-02T05:00:40.000Z' },
    // Next turn has only 1 subagent -> must NOT produce a batch.
    { kind: 'user', e: { id: 'u2', role: 'user', parts: [] } },
    { kind: 'work', key: 'w3', steps: [p3], live: false },
    { kind: 'answer', key: 'ans2', ts: '2026-12-02T05:01:20.000Z' },
  ]
  const batches = collectTurnSubagentBatches(list, (p) => times.get(p))
  assert.equal(batches.byWorkKey.has('w1'), true)
  assert.equal(batches.byWorkKey.get('w1').tools.length, 2)
  assert.deepEqual(batches.byWorkKey.get('w1').tools.map((x) => x.id), ['k1', 'k2'])
  assert.equal(batches.byWorkKey.get('w1').turnEndMs, Date.parse('2026-12-02T05:00:40.000Z'))
  assert.equal(batches.absorbedWorkKeys.has('w2'), true)
  assert.equal(batches.byWorkKey.has('w3'), false)
  assert.equal(batches.absorbedWorkKeys.has('w3'), false)
}

// fix5_cross_tab_fold_state_merge_and_sync
{
  const store = new Map()
  const listeners = new Map()
  globalThis.window = {
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, String(v)),
      removeItem: (k) => store.delete(k),
    },
    addEventListener: (type, fn) => {
      if (!listeners.has(type)) listeners.set(type, new Set())
      listeners.get(type).add(fn)
    },
    removeEventListener: (type, fn) => {
      listeners.get(type)?.delete(fn)
    },
    dispatchEvent: (ev) => {
      for (const fn of listeners.get(ev.type) ?? []) fn(ev)
      return true
    },
  }
  const KEY = 'corral.convo.idleOpen'
  let tabAState = keptNames(KEY)
  let tabBState = keptNames(KEY)
  const unsubA = subscribeKeptNames(KEY, (next) => {
    tabAState = next
  })
  const unsubB = subscribeKeptNames(KEY, (next) => {
    tabBState = next
  })

  // Tab A opens p1 -> Tab B syncs immediately.
  tabAState = toggleKeptName(KEY, 'p1')
  assert.deepEqual(tabAState, ['p1'])
  assert.deepEqual(tabBState, ['p1'])

  // Tab B opens p2 -> merges with storage instead of overwriting p1!
  tabBState = toggleKeptName(KEY, 'p2')
  assert.deepEqual(keptNames(KEY), ['p1', 'p2'])
  assert.deepEqual(tabAState, ['p1', 'p2'])
  assert.deepEqual(tabBState, ['p1', 'p2'])

  // Cross-window storage event updates both tabs.
  store.set(KEY, JSON.stringify(['p2', 'p3']))
  globalThis.window.dispatchEvent({ type: 'storage', key: KEY })
  assert.deepEqual(tabAState, ['p2', 'p3'])
  assert.deepEqual(tabBState, ['p2', 'p3'])

  unsubA()
  unsubB()
  delete globalThis.window
}

// fix9_phone_progress_unaffected_by_search
{
  const fullRows = [
    row({ key: 'p', title: 'Parent Orchestrator', status: 'idle', since: 100 }),
    row({ key: 'c1', title: 'Match Alpha', status: 'idle', parentKey: 'p', createdAt: 1 }),
    row({ key: 'c2', title: 'Beta', status: 'idle', parentKey: 'p', createdAt: 2 }),
    row({ key: 'c3', title: 'Gamma', status: 'idle', parentKey: 'p', createdAt: 3 }),
    row({ key: 'c4', title: 'Delta', status: 'working', parentKey: 'p', createdAt: 4 }),
    row({ key: 'c5', title: 'Epsilon', status: 'working', parentKey: 'p', createdAt: 5 }),
  ]
  const byParent = allChildrenByParent(fullRows)
  assert.deepEqual(childProgressOf(byParent.get('p'), 0), { done: 3, total: 5 })

  // Guard: Conversation.tsx must compute progressKids from unfiltered allKidsByParent, not search-filtered allKids.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.match(convoSrc, /const progressKids = allKidsByParent\.get\(r\.key\)/)
}

// fix10_no_duplicate_outer_header_on_pure_subagent_group
{
  const a1 = { kind: 'tool', tool: { id: '1', name: 'Agent', title: 'Sub 1', done: true } }
  const a2 = { kind: 'tool', tool: { id: '2', name: 'Task', title: 'Sub 2', done: true } }
  const readTool = { kind: 'tool', tool: { id: '3', name: 'Read', title: 'Read foo.ts', done: true } }
  const thinking = { kind: 'thinking', text: 'Plan next step' }
  const inlineNote = { id: 'n1', role: 'note', parts: [{ kind: 'text', text: 'Note' }] }

  assert.equal(isPureSubagentWorkGroup([a1, a2]), true)
  assert.equal(isPureSubagentWorkGroup([a1]), true)
  assert.equal(isPureSubagentWorkGroup([readTool, a1, a2]), false)
  assert.equal(isPureSubagentWorkGroup([thinking, a1, a2]), false)
  assert.equal(isPureSubagentWorkGroup([inlineNote, a1, a2]), false)
  assert.equal(isPureSubagentWorkGroup([]), false)

  // Source & CSS guard: pure subagent batch omits outer .convo-work-head and renders flush left.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(convoSrc, /if \(turnBatch && pureSubagent && !open && !asks\)/)
  assert.match(convoSrc, /className="convo-work is-subbatch-only"/)
  assert.match(css, /\.convo-subbatch\.is-flush \{\s*margin: 2px 0 0 0; max-width: 100%;\s*\}/)
}

console.log('multiagent-ui: all tests passed')
