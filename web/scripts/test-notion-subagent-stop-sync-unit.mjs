// Unit tests for Notion #16 (scrolled-out live native subagents in right
// conversation pane + immediate transcript completion dedup) and #17
// (interrupted turn reconciliation with sideState/interruptDraft).
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(rel) {
  const srcPath = fileURLToPath(new URL(rel, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const order = await loadTs('../src/terminal/agentOrder.ts')
const side = await loadTs('../src/terminal/sideState.ts')
const intr = await loadTs('../src/terminal/interruptDraft.ts')

const { rowTasks } = order
const {
  endedNativeSubagentsOf,
  reconcileHerdrBgWithEndedNative,
  conversationRunningItems,
  mergeRowTasks,
  resolveAgentBgTasks,
  resolveAgentDisplayStatus,
  resolveHeaderBgBadge,
  resolveHerdrKeptOverlay,
  reconcileAgentStatus,
} = side
const { isInterruptedTurn } = intr

const SUB_ID = '5357029e-1fae-4207-8283-91c35bcf3e50'
const SUB_TITLE = 'Multi-Protocol Core & Migration'
const START_MS = 1700000100000
const END_MS = 1700000200000
const RESUME_MS = 1700000300000

// 1. Scrolled-out native subagent (agent === undefined in herdr bg_agent_list,
//    absent from convo.running) MUST appear in conversationRunningItems before
//    commands, and MUST be covered by the running strip so header bg badge is
//    hidden (mode === 'none').
{
  const agentTasks = rowTasks(
    [{ id: SUB_ID, what: SUB_TITLE, since: START_MS }],
    { n: 1, list: [{ task: 'cmd-1', title: 'npm test', desc: 'Run tests', since: START_MS + 1000 }] },
  )
  const convoRunning = [{ id: 'cmd-1', kind: 'cmd', what: 'Run tests', cmd: 'npm test' }]
  const items = conversationRunningItems(convoRunning, agentTasks, { entries: [] })

  assert.equal(items.length, 2, 'must include scrolled-out native subagent + command')
  assert.equal(items[0].kind, 'agent', 'native subagent must appear before commands')
  assert.equal(items[0].id, SUB_ID)
  assert.equal(items[0].what, SUB_TITLE)
  assert.equal(items[0].agent, undefined)
  assert.equal(items[0].ts, new Date(START_MS).toISOString())
  assert.equal(items[1].kind, 'cmd')

  const bgSummary = resolveAgentBgTasks({ herdrTasks: agentTasks, convoRunning })
  const badge = resolveHeaderBgBadge({
    runningStripShown: true,
    bgSummary,
    runningItems: items,
    hasStopNote: false,
    hasConvo: true,
    convoStatus: 'ready',
  })
  assert.equal(badge.mode, 'none', 'covered scrolled-out native subagent must not trigger redundant header bg badge')
  assert.equal(badge.uncoveredLiveCount, 0)
}

// 2. Deduplication against convo.running (case-insensitive UUID match) prevents
//    duplicates when subagent IS present in convo.running.
{
  const agentTasks = rowTasks([{ id: SUB_ID.toUpperCase(), what: SUB_TITLE, since: START_MS }])
  const convoRunning = [{ id: SUB_ID, kind: 'agent', what: SUB_TITLE, ts: new Date(START_MS).toISOString() }]
  const items = conversationRunningItems(convoRunning, agentTasks)
  assert.equal(items.length, 1, 'must deduplicate live native subagent present in both convoRunning and agentTasks')
}

// 3. endedNativeSubagentsOf parses terminal agent task events (AGY completed,
//    Claude done/failed/stopped), ignores gone entries and waiting status, and
//    clears stale host-scanned native subagents immediately from both
//    conversationRunningItems and mergeRowTasks / resolveAgentBgTasks.
{
  const entries = [
    {
      gone: true,
      ts: new Date(END_MS + 50_000).toISOString(),
      parts: [{ kind: 'event', event: { kind: 'task', task: 'agent', task_id: 'gone-sub', status: 'completed' } }],
    },
    {
      ts: new Date(END_MS).toISOString(),
      parts: [{ kind: 'event', event: { kind: 'task', task: 'agent', task_id: SUB_ID.toUpperCase(), status: 'completed', text: SUB_TITLE } }],
    },
    {
      ts: new Date(END_MS).toISOString(),
      parts: [{ kind: 'event', event: { kind: 'task', task: 'agent', task_id: 'claude-sub-1', status: 'waiting' } }],
    },
    {
      ts: new Date(END_MS).toISOString(),
      parts: [{ kind: 'event', event: { kind: 'task', task: 'agent', task_id: 'claude-sub-2', status: 'failed' } }],
    },
  ]

  const endedMap = endedNativeSubagentsOf(entries)
  assert.equal(endedMap.has('gone-sub'), false, 'gone entries must be ignored')
  assert.equal(endedMap.has('claude-sub-1'), false, 'non-terminal waiting status must be ignored')
  assert.equal(endedMap.get(SUB_ID), END_MS)
  assert.equal(endedMap.get('claude-sub-2'), END_MS)

  const staleHerdrTasks = rowTasks([
    { id: SUB_ID, what: SUB_TITLE, since: START_MS },
    { id: 'claude-sub-2', what: 'Failed Claude subagent', since: START_MS },
    { id: 'claude-sub-1', what: 'Still waiting Claude subagent', since: START_MS },
  ])

  const itemsAfterEnd = conversationRunningItems([], staleHerdrTasks, { entries })
  assert.deepEqual(
    itemsAfterEnd.map((x) => x.id),
    ['claude-sub-1'],
    'superseded native subagents must clear immediately from conversationRunningItems',
  )

  const mergedAfterEnd = mergeRowTasks(staleHerdrTasks, [], { entries })
  assert.deepEqual(
    (mergedAfterEnd ?? []).map((x) => x.id),
    ['claude-sub-1'],
    'superseded native subagents must clear immediately from mergeRowTasks',
  )

  const bgAfterEnd = resolveAgentBgTasks({ herdrTasks: staleHerdrTasks, convoRunning: [], entries })
  assert.equal(bgAfterEnd.count, 1)
  assert.equal(bgAfterEnd.live[0].id, 'claude-sub-1')

  // Multi-turn resumption: if host scan shows a newer since > endedAt, keep it!
  const resumedTasks = rowTasks([{ id: SUB_ID, what: SUB_TITLE, since: RESUME_MS }])
  const itemsResumed = conversationRunningItems([], resumedTasks, { entries })
  assert.equal(itemsResumed.length, 1, 'resumed native subagent with since > endedAt must be preserved')
  assert.equal(itemsResumed[0].id, SUB_ID)

  const mergedResumed = mergeRowTasks(resumedTasks, [], { entries })
  assert.equal(mergedResumed?.length, 1, 'mergeRowTasks must preserve resumed subagent with since > endedAt')
}

// 4. resolveHerdrKeptOverlay propagates endedNativeAgents so sidebar rows clear
//    stale native subagents immediately without waiting for the next host scan.
{
  const overlay = resolveHerdrKeptOverlay({
    herdr: { paneId: 'w1:p1', session: 'parent-1', gen: 3 },
    kept: {
      herdrGen: 3,
      available: true,
      bind: { pane: 'w1:p1', session: 'parent-1', agent: 'agy' },
      agentStatus: 'idle',
      endedNativeAgents: { [SUB_ID]: END_MS },
    },
  })
  assert.equal(overlay.usable, true)
  assert.deepEqual(overlay.endedNativeAgents, { [SUB_ID]: END_MS })

  const bgSidebar = resolveAgentBgTasks({
    herdrTasks: rowTasks([{ id: SUB_ID, what: SUB_TITLE, since: START_MS }]),
    convoRunning: overlay.convoRunning,
    endedNativeAgents: overlay.endedNativeAgents,
  })
  assert.equal(bgSidebar.count, 0, 'sidebar row bgTasks must drop completed native subagent via overlay.endedNativeAgents')
  assert.equal(bgSidebar.tasks, undefined)
}

// 5. P1 #5: reconcileHerdrBgWithEndedNative clears stale parent bg='running' /
//    bgN=1 immediately when the sole scrolled-out native subagent completes in
//    convo.entries / overlay.endedNativeAgents, while preserving remaining bg
//    work when other tasks/subagents are still alive or the subagent resumed.
{
  const soleNativeTask = rowTasks([{ id: SUB_ID, what: SUB_TITLE, since: START_MS }])
  const endedEntries = [
    {
      ts: new Date(END_MS).toISOString(),
      parts: [{ kind: 'event', event: { kind: 'task', task: 'agent', task_id: SUB_ID, status: 'completed', text: SUB_TITLE } }],
    },
  ]

  // 5a. Sole scrolled-out native subagent finishes -> bg=undefined, bgN=0, parent leaves bg state.
  const cleared = reconcileHerdrBgWithEndedNative({
    bg: 'running',
    bgChecking: false,
    bgN: 1,
    herdrTasks: soleNativeTask,
    convoRunning: [],
    entries: endedEntries,
  })
  assert.deepEqual(cleared, { bg: undefined, bgChecking: false, bgN: 0 })

  const recCleared = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    bg: cleared.bg,
    bgChecking: cleared.bgChecking,
    convoLive: true,
    convoAgent: 'agy',
    convoStatus: 'idle',
  })
  assert.equal(recCleared.bg, undefined)
  assert.equal(recCleared.sideStatus, 'idle')
  assert.equal(recCleared.viewStatus, 'idle')
  const dispCleared = resolveAgentDisplayStatus({ status: recCleared.sideStatus, bg: recCleared.bg })
  assert.equal(dispCleared.primary, 'idle')
  assert.equal(dispCleared.hasBg, false)

  // 5b. Also works via sidebar overlay.endedNativeAgents and clears bg='stale'.
  const clearedStale = reconcileHerdrBgWithEndedNative({
    bg: 'stale',
    bgChecking: true,
    bgN: 1,
    herdrTasks: soleNativeTask,
    convoRunning: [],
    endedNativeAgents: { [SUB_ID]: END_MS },
  })
  assert.deepEqual(clearedStale, { bg: undefined, bgChecking: false, bgN: 0 })

  // 5c. 2 background items (1 completed native + 1 still-running item) -> decrements bgN to 1 and keeps bg='running'.
  const partial = reconcileHerdrBgWithEndedNative({
    bg: 'running',
    bgChecking: false,
    bgN: 2,
    herdrTasks: rowTasks([
      { id: SUB_ID, what: SUB_TITLE, since: START_MS },
      { id: 'other-sub', what: 'Still running worker', since: START_MS },
    ]),
    convoRunning: [],
    entries: endedEntries,
  })
  assert.deepEqual(partial, { bg: 'running', bgChecking: false, bgN: 1 })

  // 5d. Resumed native subagent (since > endedAt) is NOT suppressed.
  const resumed = reconcileHerdrBgWithEndedNative({
    bg: 'running',
    bgChecking: false,
    bgN: 1,
    herdrTasks: rowTasks([{ id: SUB_ID, what: SUB_TITLE, since: RESUME_MS }]),
    convoRunning: [],
    entries: endedEntries,
  })
  assert.deepEqual(resumed, { bg: 'running', bgChecking: false, bgN: 1 })

  // 5e. CLI subagent (agent: 'codex') is NOT suppressed by native subagent reconciliation.
  const cliOnly = reconcileHerdrBgWithEndedNative({
    bg: 'running',
    bgChecking: false,
    bgN: 1,
    herdrTasks: rowTasks([{ id: SUB_ID, what: 'Codex worker', agent: 'codex', since: START_MS }]),
    convoRunning: [],
    entries: endedEntries,
  })
  assert.deepEqual(cliOnly, { bg: 'running', bgChecking: false, bgN: 1 })
}

// 6. #17: Once backend reconciles AGY to idle + [Request interrupted by user],
//    reconcileAgentStatus stays idle and isInterruptedTurn returns true.
{
  const rec = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    convoLive: true,
    convoAgent: 'agy',
    convoStatus: 'idle',
  })
  assert.equal(rec.viewStatus, 'idle')
  assert.equal(rec.sideStatus, 'idle')

  assert.equal(
    isInterruptedTurn([
      { seq: 1, role: 'user', parts: [{ kind: 'text', text: 'Run check' }] },
      { seq: 2, role: 'note', parts: [{ kind: 'text', text: '[Request interrupted by user]' }] },
    ]),
    true,
  )
}

console.log('test-notion-subagent-stop-sync-unit: all assertions passed')
