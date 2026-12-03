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
  clearSubBatchExpanded,
  deduplicateSubagentTools,
  extractSubagentResultLine,
  isPureSubagentWorkGroup,
  isSubBatchExpanded,
  setSubBatchExpanded,
  subBatchExpandKey,
  summarizeDispatchedSubagents,
  toggleSubBatchExpanded,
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
// 1. Multi-subagent dispatch summary card (Design A & B)
// =============================================================================

// 1a. Single subagent does NOT produce a summary card (keeps existing single-link UI).
{
  const one = [{ id: 't1', name: 'Agent', title: 'Audit logs', agent_id: 'abc12345', done: true, result: 'All clean.' }]
  assert.equal(summarizeDispatchedSubagents(one), null)
  assert.equal(summarizeDispatchedSubagents([]), null)
}

// 1b. designA_summary_uses_running_list_only_no_terminal_inference
{
  const now = Date.parse('2026-12-02T05:00:30.000Z')
  const tools = [
    // Present in existing RunningWork list -> counted as running with its own elapsed time & note.
    { id: 't1', name: 'Agent', title: 'Inspect backend', agent_id: 'sub00001', done: true, result: 'Async agent launched successfully.' },
    // Not in running list: card does NOT derive done/failed/interrupted counts or totalDurationMs.
    { id: 't2', name: 'Agent', title: 'Check tests', agent_id: 'sub00002', done: true, result: 'Found 0 error cases in tests.\nSecond line.' },
    // Not in running list (even if tool.done is false): running count strictly matches opts.running.
    { id: 't3', name: 'Agent', title: 'Scan docs', agent_id: 'sub00003', done: false, result: '{"agent_id":"01a1909b-aa1e-76f1-ad4d-0bf3d35d3293","nickname":"Euclid"}' },
  ]
  const running = [
    { id: 'sub00001', what: 'Inspect backend', kind: 'agent', ts: '2026-12-02T05:00:00.000Z', note: 'Reading herdr.go' },
  ]
  const scanned = [
    { id: 'sub00001', what: 'Inspect backend', ts: '2026-12-02T04:59:50.000Z', tokens: 12400 },
  ]

  const sum = summarizeDispatchedSubagents(tools, { running, scanned, now })
  assert.ok(sum)
  assert.equal(sum.total, 3)
  assert.equal(sum.runningCount, 1)
  assert.equal(sum.hasRunning, true)
  // Card does NOT expose inferred terminal counters or total wall-clock duration.
  assert.equal('doneCount' in sum, false)
  assert.equal('failedCount' in sum, false)
  assert.equal('interruptedCount' in sum, false)
  assert.equal('totalDurationMs' in sum, false)

  // Running row carries its own elapsed running duration (from running/scan), tokens, and note.
  assert.equal(sum.items[0].isRunning, true)
  assert.equal(sum.items[0].runningDurationMs, 40000)
  assert.equal(sum.items[0].tokens, 12400)
  assert.equal(sum.items[0].resultLine, 'Reading herdr.go')

  // Non-running rows keep result first line (filtering launch receipts) and no running duration.
  assert.equal(sum.items[1].isRunning, false)
  assert.equal(sum.items[1].runningDurationMs, undefined)
  assert.equal(sum.items[1].resultLine, 'Found 0 error cases in tests.')
  assert.equal(sum.items[2].isRunning, false)
  assert.equal(sum.items[2].resultLine, '')
  assert.equal(extractSubagentResultLine('Async agent launched successfully.'), '')

  // When running list is empty, runningCount is 0 and header only shows dispatched count.
  const idleSum = summarizeDispatchedSubagents(tools, { running: [], now })
  assert.ok(idleSum)
  assert.equal(idleSum.total, 3)
  assert.equal(idleSum.runningCount, 0)
  assert.equal(idleSum.hasRunning, false)

  // Source & i18n guard: no terminal-state counts or total duration in SubagentBatch header.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  assert.doesNotMatch(convoSrc, /convo\.subBatch\.(done|failed|interrupted)/)
  assert.doesNotMatch(convoSrc, /convo-subbatch-time/)
  assert.doesNotMatch(i18nSrc, /'convo\.subBatch\.(done|failed|interrupted)'/)
}

// 1c. designB_contiguous_group_only_no_turn_absorption
{
  // Turn-wide merging and group absorption are removed so separate work groups
  // (e.g. separated by text or scheduled turns) stay independent.
  assert.equal('collectTurnSubagentBatches' in subMod, false)
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.doesNotMatch(convoSrc, /collectTurnSubagentBatches/)
  assert.doesNotMatch(convoSrc, /subagentAbsorbed/)
}

// 1d. fix2_dedup_replayed_call_id
{
  const replayedSingle = [
    { id: 'call_same', name: 'Agent', title: 'Check build', agent_id: 'a1', done: false },
    { id: 'call_same', name: 'Agent', title: 'Check build', agent_id: 'a1', done: true, result: 'OK' },
  ]
  // Single subagent replayed twice must NOT be counted as 2 dispatches!
  assert.equal(summarizeDispatchedSubagents(replayedSingle), null)
  assert.equal(deduplicateSubagentTools(replayedSingle).length, 1)

  const aFirst = { id: 'call_1', name: 'Agent', title: 'Task 1', agent_id: 'a1', done: false }
  const aReplay = { id: 'call_1', name: 'Agent', title: 'Task 1', agent_id: 'a1', done: true, result: 'Done 1' }
  const bOnly = { id: 'call_2', name: 'Agent', title: 'Task 2', agent_id: 'a2', done: true, result: 'Done 2' }
  const sum = summarizeDispatchedSubagents([aFirst, aReplay, bOnly])
  assert.ok(sum)
  assert.equal(sum.total, 2)
  assert.equal(sum.items[0].resultLine, 'Done 1')
  assert.equal(sum.items[1].resultLine, 'Done 2')
}

// =============================================================================
// 2. Idle child row folding, persistence, and keyboard order
// =============================================================================

// 2a. Idle children fold immediately even when there are only 1 or 2 (IDLE_CHILDREN_KEEP = 0).
{
  const kids = [
    row({ key: 'c1', title: 'Idle 1', status: 'idle', parentKey: 'p', createdAt: 100 }),
    row({ key: 'c2', title: 'Idle 2', status: 'idle', parentKey: 'p', createdAt: 200 }),
  ]
  const sp = splitIdleChildren(kids, false)
  assert.equal(IDLE_CHILDREN_KEEP, 0)
  assert.deepEqual(sp.visible, [])
  assert.deepEqual(sp.folded.map((r) => r.key), ['c1', 'c2'])
}

// 2b. All idle/done children fold immediately; working/blocked/failed/current/pinned stay visible!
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
  assert.equal(isFoldableIdleChild(kids[0]), false)
  assert.equal(isFoldableIdleChild(kids[1]), false)
  assert.equal(isFoldableIdleChild(kids[2]), false)
  assert.equal(isFoldableIdleChild(kids[3]), false)
  assert.equal(isFoldableIdleChild(kids[4]), false)
  assert.equal(isFoldableIdleChild(kids[5]), true)
  assert.equal(isFoldableIdleChild(kids[8]), true)

  const collapsed = splitIdleChildren(kids, false)
  assert.deepEqual(
    collapsed.visible.map((r) => r.key),
    ['blocked', 'working', 'failed', 'current', 'pinned'],
  )
  assert.deepEqual(collapsed.folded.map((r) => r.key), ['idle1', 'idle2', 'idle3', 'idle4'])

  const expanded = splitIdleChildren(kids, true)
  assert.equal(expanded.visible.length, kids.length)
  assert.deepEqual(expanded.folded, [])
}

// 2c. Keyboard order: listOrder skips folded rows; visibleNavEntries includes selectable idle-fold row.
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

  assert.deepEqual(
    listOrder(rows, { group: 'status', sort: 'recent', nestChildren: true }).map((r) => r.key),
    ['p', 'w1', 'solo'],
  )

  const navCollapsed = visibleNavEntries(rows, { group: 'status', sort: 'recent', nestChildren: true })
  assert.deepEqual(
    navCollapsed.map((e) => (e.kind === 'row' ? e.key : `${e.kind}:${e.parentKey}:${e.count}`)),
    ['p', 'w1', 'idle-fold:p:4', 'solo'],
  )
  assert.equal(navCollapsed[2].key, idleFoldKey('p'))
  assert.deepEqual(navCollapsed[2].hiddenKeys, ['i1', 'i2', 'i3', 'i4'])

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

// 2d. Expansion state persistence via localStorage (keptNames / keepNames).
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

  const g1 = buildAgentGroups(makeSnapshot('working', 500, 'idle', 900, 'working', 800), { group: 'status', sort: 'recent', nestChildren: true })
  const work1 = g1.find((g) => g.kind === 'working')
  assert.ok(work1)
  assert.deepEqual(work1.rows.map((r) => r.key), ['parentA', 'c1', 'c2', 'c3', 'parentB'])

  const g2 = buildAgentGroups(makeSnapshot('idle', 1200, 'working', 1100, 'idle', 1300), { group: 'status', sort: 'recent', nestChildren: true })
  const work2 = g2.find((g) => g.kind === 'working')
  assert.deepEqual(work2.rows.map((r) => r.key), ['parentA', 'c1', 'c2', 'c3', 'parentB'])

  const g3 = buildAgentGroups(makeSnapshot('idle', 1200, 'working', 1100, 'blocked', 1400), { group: 'status', sort: 'recent', nestChildren: true })
  const todo3 = g3.find((g) => g.kind === 'todo')
  assert.ok(todo3)
  assert.deepEqual(todo3.rows.map((r) => r.key), ['parentA', 'c3', 'c1', 'c2'])
}

// =============================================================================
// 4. Mobile (< 760px) flat-list parent progress badge
// =============================================================================
{
  assert.equal(showMobileChildProgress(390, true), true)
  assert.equal(showMobileChildProgress(759, true), true)
  assert.equal(showMobileChildProgress(760, true), false)
  assert.equal(showMobileChildProgress(820, true), false)
  assert.equal(showMobileChildProgress(1180, true), false)
  assert.equal(showMobileChildProgress(1440, true), false)
  assert.equal(showMobileChildProgress(390, false), false)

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
// 5. Preserved Round-1 Regressions (Fixes 5, 9, 10)
// =============================================================================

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

  tabAState = toggleKeptName(KEY, 'p1')
  assert.deepEqual(tabAState, ['p1'])
  assert.deepEqual(tabBState, ['p1'])

  tabBState = toggleKeptName(KEY, 'p2')
  assert.deepEqual(keptNames(KEY), ['p1', 'p2'])
  assert.deepEqual(tabAState, ['p1', 'p2'])
  assert.deepEqual(tabBState, ['p1', 'p2'])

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

  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.match(convoSrc, /if \(hasSubBatch && pureSubagent && !open && !asks\)/)
  assert.match(convoSrc, /className="convo-work is-subbatch-only"/)
  assert.match(css, /\.convo-subbatch\.is-flush \{\s*margin: 2px 0 0 0; max-width: 100%;\s*\}/)
}

// =============================================================================
// 6. Round-2 Specific Fixes (Streaming expand persistence, Quota-full toggle, 44px touch targets)
// =============================================================================

// r2_fix1_expanded_state_persists_across_branch_switch_and_remount
{
  clearSubBatchExpanded()
  const a1 = { kind: 'tool', tool: { id: '1', name: 'Agent', title: 'Sub 1', done: true } }
  const a2 = { kind: 'tool', tool: { id: '2', name: 'Agent', title: 'Sub 2', done: true } }
  const thinking = { kind: 'thinking', text: 'Synthesizing results...' }

  const keyA = subBatchExpandKey('g2.0', 'host1/s1/p1')
  const keyB = subBatchExpandKey('g2.0', 'host1/s1/p2')

  // Pure-subagent branch starts collapsed; user expands g2.0 in conversation A.
  assert.equal(isPureSubagentWorkGroup([a1, a2]), true)
  assert.equal(isSubBatchExpanded(keyA), false)
  assert.equal(toggleSubBatchExpanded(keyA), true)
  assert.equal(isSubBatchExpanded(keyA), true)
  // Another conversation with the same local work key g2.0 stays independent.
  assert.equal(isSubBatchExpanded(keyB), false)

  // Streaming appends a thinking block to the SAME work group g2.0 -> flips render branch
  // from pure-subagent to mixed (remounting SubagentBatch). External store keeps it open!
  assert.equal(isPureSubagentWorkGroup([a1, a2, thinking]), false)
  assert.equal(isSubBatchExpanded(keyA), true)

  // User explicitly collapses -> persisted as false.
  assert.equal(setSubBatchExpanded(keyA, false), false)
  assert.equal(isSubBatchExpanded(keyA), false)
  clearSubBatchExpanded()

  // Source guard: SubagentBatch initializes & updates expanded state via external store by workKey+scope.
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.match(convoSrc, /const expandKey = subBatchExpandKey\(workKey, scope\)/)
  assert.match(convoSrc, /useState\(\(\) => isSubBatchExpanded\(expandKey\)\)/)
  assert.match(convoSrc, /setSubBatchExpanded\(expandKey, next\)/)
}

// r2_fix2_quota_exceeded_storage_does_not_stall_toggle
{
  const store = new Map()
  const listeners = new Map()
  globalThis.window = {
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: () => {
        throw new Error('QuotaExceededError')
      },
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
  let syncedTab = keptNames(KEY)
  const unsub = subscribeKeptNames(KEY, (next) => {
    syncedTab = next
  })

  // 1st click: expands p1 despite localStorage.setItem throwing QuotaExceededError.
  assert.deepEqual(toggleKeptName(KEY, 'p1'), ['p1'])
  assert.deepEqual(keptNames(KEY), ['p1'])
  assert.deepEqual(syncedTab, ['p1'])

  // 2nd click: MUST collapse p1 back to [] instead of re-reading stale empty storage!
  assert.deepEqual(toggleKeptName(KEY, 'p1'), [])
  assert.deepEqual(keptNames(KEY), [])
  assert.deepEqual(syncedTab, [])

  // Further toggles keep merging in memory cleanly.
  assert.deepEqual(toggleKeptName(KEY, 'p1'), ['p1'])
  assert.deepEqual(toggleKeptName(KEY, 'p2'), ['p1', 'p2'])
  assert.deepEqual(syncedTab, ['p1', 'p2'])

  // External write from another browser tab (storage event) still updates authoritative state.
  store.set(KEY, JSON.stringify(['p9']))
  globalThis.window.dispatchEvent({ type: 'storage', key: KEY })
  assert.deepEqual(syncedTab, ['p9'])
  assert.deepEqual(keptNames(KEY), ['p9'])

  unsub()
  delete globalThis.window
}

// r2_fix3_coarse_pointer_touch_targets_44px
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

  // SubagentBatch only invokes useSubScan when expanded && hasRunningNative.
  assert.match(convoSrc, /useSubScan\(scanOf,\s*expanded\s*&&\s*hasRunningNative,\s*true\)/)
  assert.match(convoSrc, /const SIDE_IDLE_OPEN_KEY = 'corral\.convo\.idleOpen'/)
  assert.match(convoSrc, /data-row=\{foldRowKey\}/)
  assert.match(css, /@media \(min-width: 760px\) \{\s*\.convo-list-subprog \{ display: none; \}\s*\}/)
  assert.match(css, /\.convo-subbatch-head \{ min-height: 44px;/)
  assert.match(css, /\.convo-subbatch-row \{ min-height: 44px;/)
  assert.match(css, /\.convo-list-row\.is-child,\s*\.convo-list-row\.is-idle-fold \{ min-height: 44px;/)

  // Coarse pointer sidebar toolbar buttons & group headers meet >= 44px touch target rule.
  // (Any coarse-pointer block: other features add their own, so not only the last one.)
  const coarseBlocks = css.split('@media (pointer: coarse)').slice(1)
  assert.ok(coarseBlocks.length > 0)
  const inSomeCoarse = (re) => assert.ok(coarseBlocks.some((b) => re.test(b)), `no coarse-pointer block matches ${re}`)
  inSomeCoarse(/\.list-toolbar \.list-order-btn,\s*\.list-toolbar \.list-new-btn \{[^}]*width: 44px; height: 44px;/)
  inSomeCoarse(/\.convo-list-head\.is-section,\s*\.convo-list-head\.is-tree,\s*\.convo-list-groups\.is-flat \.convo-list-head \{ min-height: 44px; \}/)

  // Desktop fine-pointer mode appearance remains untouched (28x28 toolbar buttons).
  assert.match(css, /@media \(pointer: fine\) \{[\s\S]*?\.convo-side \.list-order-btn \{\s*flex: none; width: 28px; height: 28px;/)
}

console.log('multiagent-ui: all tests passed')
