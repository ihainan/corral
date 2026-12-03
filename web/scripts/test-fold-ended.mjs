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

const order = await loadTs('../src/terminal/agentOrder.ts')
const side = await loadTs('../src/terminal/sideState.ts')
const {
  IDLE_CHILDREN_KEEP,
  hasRunningBgWork,
  idleFoldLabelKey,
  isChildCompleted,
  isFoldableIdleChild,
  isFoldableIdleTask,
  mergeAndSortChildren,
  splitIdleChildEntries,
  splitIdleChildRows,
  splitIdleChildren,
} = order
const { createOpenTaskRegistry, parentChildCounts } = side

function makeRow(partial) {
  return {
    where: '',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  }
}

const NOW = Date.parse('2026-12-03T10:00:00.000Z')

// 1. Ended 1 second ago folds IMMEDIATELY (no grace period / no timer / keep === 0)
{
  assert.equal(IDLE_CHILDREN_KEEP, 0)
  const justEndedCmd = {
    kind: 'cmd',
    id: 'just-1s',
    name: '后台跑Neon实现评审',
    cmd: 'neon review',
    since: NOW - 60_000,
    endedAt: NOW - 1_000,
    status: 'done',
    code: 0,
    live: false,
  }
  const justEndedCli = {
    kind: 'agent',
    id: 'cli-1s',
    name: 'Finished CLI subagent',
    agent: 'codex',
    since: NOW - 30_000,
    endedAt: NOW - 1_000,
    status: 'done',
    code: 0,
    live: false,
  }
  const justDoneSub = makeRow({
    key: 'sub-1s',
    title: 'Just finished subagent',
    status: 'done',
    since: NOW - 1_000,
    createdAt: NOW - 60_000,
  })

  assert.equal(isFoldableIdleTask(justEndedCmd), true)
  assert.equal(isFoldableIdleTask(justEndedCli), true)
  assert.equal(isFoldableIdleChild(justDoneSub), true)

  const cmdOnly = splitIdleChildEntries(mergeAndSortChildren([], [justEndedCmd]), false)
  assert.deepEqual(cmdOnly.visible, [], 'command finished 1s ago must fold immediately')
  assert.deepEqual(cmdOnly.folded.map((e) => e.task.id), ['just-1s'])
  assert.equal(cmdOnly.foldedCount, 1)
  assert.equal(idleFoldLabelKey(cmdOnly.foldedCmdCount, cmdOnly.foldedAgentCount, false), 'convo.lineage.idleFoldCmds1')

  const subOnly = splitIdleChildren([justDoneSub], false)
  assert.deepEqual(subOnly.visible, [], 'subagent finished 1s ago must fold immediately')
  assert.deepEqual(subOnly.folded.map((r) => r.key), ['sub-1s'])
}

// 2. Failed tasks and failed subagents NEVER fold (status === 'failed' OR non-zero exit code)
{
  const failedByStatus = {
    kind: 'cmd',
    id: 'fail-status',
    name: 'Verify checksums',
    status: 'failed',
    endedAt: NOW - 120_000,
    live: false,
  }
  const failedByCode = {
    kind: 'cmd',
    id: 'fail-code',
    name: 'Lint CSS',
    status: 'done',
    code: 2,
    endedAt: NOW - 60_000,
    live: false,
  }
  const failedCli = {
    kind: 'agent',
    id: 'fail-cli',
    name: 'Failed Codex',
    agent: 'codex',
    status: 'failed',
    code: 1,
    endedAt: NOW - 30_000,
    live: false,
  }
  const okCmd = {
    kind: 'cmd',
    id: 'ok-1',
    name: 'Build archive',
    status: 'done',
    code: 0,
    endedAt: NOW - 10_000,
    live: false,
  }
  const stoppedCmd = {
    kind: 'cmd',
    id: 'stop-1',
    name: 'Stopped watcher',
    status: 'stopped',
    endedAt: NOW - 5_000,
    live: false,
  }
  const failedSub = makeRow({ key: 'sub-fail', title: 'Rate limited sub', status: 'idle', failed: 'rate_limit' })

  assert.equal(isFoldableIdleTask(failedByStatus), false)
  assert.equal(isFoldableIdleTask(failedByCode), false)
  assert.equal(isFoldableIdleTask(failedCli), false)
  assert.equal(isFoldableIdleTask(okCmd), true)
  assert.equal(isFoldableIdleTask(stoppedCmd), true)
  assert.equal(isFoldableIdleChild(failedSub), false)

  const res = splitIdleChildEntries(
    mergeAndSortChildren([failedSub], [failedByStatus, failedByCode, failedCli, okCmd, stoppedCmd]),
    false,
  )
  assert.deepEqual(
    res.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)).sort(),
    ['fail-cli', 'fail-code', 'fail-status', 'sub-fail'],
    'all failed tasks and failed subagents must stay visible outside the fold',
  )
  assert.deepEqual(
    res.folded.map((e) => e.task.id).sort(),
    ['ok-1', 'stop-1'],
    'only non-failed ended tasks fold',
  )
}

// 3. Currently open ended task MUST NOT fold while open; closing it folds it immediately
{
  const e1 = { kind: 'cmd', id: 'open-ended', name: '后台跑Neon实现评审', status: 'done', code: 0, endedAt: NOW - 1800_000, live: false }
  const e2 = { kind: 'cmd', id: 'other-ended', name: '重跑GPT对抗式审查', status: 'done', code: 0, endedAt: NOW - 1680_000, live: false }
  const openSet = new Set(['open-ended'])

  assert.equal(isFoldableIdleTask(e1, openSet), false, 'currently open ended command must not fold')
  assert.equal(isFoldableIdleTask(e2, openSet), true, 'other ended command still folds')

  const entries = mergeAndSortChildren([], [e1, e2])
  const whileOpen = splitIdleChildEntries(entries, false, { openTaskIds: openSet })
  assert.deepEqual(whileOpen.visible.map((e) => e.task.id), ['open-ended'])
  assert.deepEqual(whileOpen.folded.map((e) => e.task.id), ['other-ended'])
  assert.equal(whileOpen.foldedCount, 1)

  // Closing the detail panel immediately folds both
  const afterClose = splitIdleChildEntries(entries, false)
  assert.deepEqual(afterClose.visible, [])
  assert.deepEqual(afterClose.folded.map((e) => e.task.id).sort(), ['open-ended', 'other-ended'])
  assert.equal(afterClose.foldedCount, 2)
}

// 4. Multiple ended tasks + non-foldable states (running, waiting/blocked, current, split, pinned)
{
  const kids = [
    makeRow({ key: 'k-blocked', title: 'Waiting', status: 'blocked', liveStatus: 'blocked', createdAt: 10 }),
    makeRow({ key: 'k-working', title: 'Working', status: 'working', createdAt: 20 }),
    makeRow({ key: 'k-current', title: 'Current', status: 'idle', current: true, createdAt: 30 }),
    makeRow({ key: 'k-split', title: 'In split', status: 'idle', inSplit: true, createdAt: 40 }),
    makeRow({ key: 'k-pinned', title: 'Pinned', status: 'idle', pinned: 0, createdAt: 50 }),
    makeRow({ key: 'k-idle-1', title: 'Idle 1', status: 'idle', createdAt: 60 }),
    makeRow({ key: 'k-done-2', title: 'Done 2', status: 'done', createdAt: 70 }),
  ]
  const tasks = [
    { kind: 'cmd', id: 'live-1', name: 'Running cmd', since: 15, live: true },
    { kind: 'agent', id: 'live-cli', name: 'Running CLI', agent: 'agy', since: 25, live: true },
    { kind: 'cmd', id: 'end-1', name: 'Ended 1', since: 80, endedAt: 90, status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'end-2', name: 'Ended 2', since: 85, endedAt: 95, status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'end-3', name: 'Ended 3', since: 88, endedAt: 99, status: 'done', code: 0, live: false },
  ]
  const res = splitIdleChildRows(kids, tasks, false)
  assert.deepEqual(res.visibleKids.map((k) => k.key), ['k-blocked', 'k-working', 'k-current', 'k-split', 'k-pinned'])
  assert.deepEqual(res.visibleTasks.map((t) => t.id), ['live-1', 'live-cli'])
  assert.equal(res.foldedCount, 5, 'all 3 ended cmds + 2 idle/done subagents must fold')

  const expanded = splitIdleChildRows(kids, tasks, true)
  assert.equal(expanded.foldedCount, 0)
  assert.equal(expanded.visibleKids.length, kids.length)
  assert.equal(expanded.visibleTasks.length, tasks.length)
}

// 5. All ended -> ONLY the fold row remains (visible is completely empty); expanding shows all rows
{
  const allEnded = [
    { kind: 'cmd', id: 'e1', name: 'Step 1', since: 100, endedAt: 200, status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'e2', name: 'Step 2', since: 300, endedAt: 400, status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'e3', name: 'Step 3', since: 500, endedAt: 600, status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'e4', name: 'Step 4', since: 700, endedAt: 800, status: 'done', code: 0, live: false },
  ]
  const sorted = mergeAndSortChildren([], allEnded)
  const collapsed = splitIdleChildEntries(sorted, false)
  assert.deepEqual(collapsed.visible, [], 'when all tasks ended normally, zero rows remain outside')
  assert.equal(collapsed.foldedCount, 4)
  assert.equal(collapsed.foldedCmdCount, 4)
  assert.equal(collapsed.foldedAgentCount, 0)
  assert.equal(idleFoldLabelKey(collapsed.foldedCmdCount, collapsed.foldedAgentCount, false), 'convo.lineage.idleFoldCmds')

  const expanded = splitIdleChildEntries(sorted, true)
  assert.equal(expanded.foldedCount, 0)
  assert.equal(expanded.visible.length, 4)
  assert.equal(expanded.collapsibleCmdCount, 4)
  assert.equal(idleFoldLabelKey(expanded.collapsibleCmdCount, expanded.collapsibleAgentCount, true), 'convo.lineage.idleFoldCmdsLess')
}

// 6. Split-pane shared openTaskIds registry: aggregates open tasks from ALL visible panes
{
  const reg = createOpenTaskRegistry()
  let notifications = 0
  const unsub = reg.subscribe(() => notifications++)

  assert.equal(reg.snapshot(), undefined)

  // Left pane opens an ended command
  reg.set('pane-left', ['ended-left'])
  assert.equal(notifications, 1)
  const snap1 = reg.snapshot()
  assert.deepEqual([...snap1].sort(), ['ended-left'])

  // Setting identical IDs is a no-op (referentially stable snapshot, no extra notification)
  reg.set('pane-left', ['ended-left'])
  assert.equal(notifications, 1)
  assert.equal(reg.snapshot(), snap1)

  // Right split pane opens its own ended command -> union contains both sides
  reg.set('pane-right', ['ended-right'])
  assert.equal(notifications, 2)
  const bothOpen = reg.snapshot()
  assert.deepEqual([...bothOpen].sort(), ['ended-left', 'ended-right'])

  // Both non-current (inSplit) left row and current right row keep their open ended tasks unfolded
  const leftSplit = splitIdleChildEntries(
    mergeAndSortChildren([], [
      { kind: 'cmd', id: 'ended-left', name: 'Left done', status: 'done', code: 0, live: false },
      { kind: 'cmd', id: 'ended-left-other', name: 'Left other', status: 'done', code: 0, live: false },
    ]),
    false,
    { openTaskIds: bothOpen },
  )
  assert.deepEqual(leftSplit.visible.map((e) => e.task.id), ['ended-left'])
  assert.deepEqual(leftSplit.folded.map((e) => e.task.id), ['ended-left-other'])

  const rightSplit = splitIdleChildEntries(
    mergeAndSortChildren([], [
      { kind: 'cmd', id: 'ended-right', name: 'Right done', status: 'done', code: 0, live: false },
    ]),
    false,
    { openTaskIds: bothOpen },
  )
  assert.deepEqual(rightSplit.visible.map((e) => e.task.id), ['ended-right'])
  assert.equal(rightSplit.foldedCount, 0)

  // Closing right pane panel removes only right pane's task; left pane stays open
  reg.remove('pane-right')
  assert.equal(notifications, 3)
  assert.deepEqual([...reg.snapshot()].sort(), ['ended-left'])

  // Hiding / unmounting left pane clears registry -> snapshot returns undefined
  reg.remove('pane-left')
  assert.equal(notifications, 4)
  assert.equal(reg.snapshot(), undefined)
  unsub()
}

// 7. Subagent with bg: 'stale' and done/idle status MUST NOT fold if it still has ANY running bg task
{
  const nativeRunning = {
    kind: 'agent',
    id: 'native-running',
    name: 'Explore large codebase',
    live: true,
    since: NOW - 3700_000,
  }
  const staleWithNative = makeRow({
    key: 'sub-stale-native',
    title: 'Stale native worker',
    parentKey: 'p1',
    status: 'done',
    bg: 'stale',
    tasks: [nativeRunning],
  })
  assert.equal(hasRunningBgWork(staleWithNative), true)
  assert.equal(isFoldableIdleChild(staleWithNative), false, 'stale subagent with running native task must not fold')
  assert.equal(isChildCompleted(staleWithNative), false)
  assert.equal(parentChildCounts({}, [staleWithNative]).count, 1, 'stale subagent with running native task counts in parent chip')

  const staleWithCmd = makeRow({
    key: 'sub-stale-cmd',
    title: 'Stale cmd worker',
    parentKey: 'p1',
    status: 'idle',
    bg: 'stale',
    tasks: [{ kind: 'cmd', id: 'c-live', name: 'Watch build', live: true }],
  })
  assert.equal(isFoldableIdleChild(staleWithCmd), false)
  assert.equal(parentChildCounts({}, [staleWithCmd]).count, 1)

  const staleWithOverflow = makeRow({
    key: 'sub-stale-ovf',
    title: 'Stale overflow worker',
    parentKey: 'p1',
    status: 'idle',
    bg: 'stale',
    tasks: [],
    bgOverflow: 2,
  })
  assert.equal(isFoldableIdleChild(staleWithOverflow), false)
  assert.equal(parentChildCounts({}, [staleWithOverflow]).count, 1)

  const staleWithRawCmds = makeRow({
    key: 'sub-stale-raw',
    title: 'Stale raw cmds worker',
    parentKey: 'p1',
    status: 'done',
    bg: 'stale',
    cmds: { n: 1, list: [{ task: 't1', title: 'pnpm dev' }] },
  })
  assert.equal(isFoldableIdleChild(staleWithRawCmds), false)
  assert.equal(parentChildCounts({}, [staleWithRawCmds]).count, 1)

  // Stale subagent whose tasks all finished DOES fold and does NOT count
  const staleEnded = makeRow({
    key: 'sub-stale-ended',
    title: 'Stale ended worker',
    parentKey: 'p1',
    status: 'done',
    bg: 'stale',
    tasks: [{ kind: 'agent', id: 'native-done', name: 'Explore done', live: false, status: 'done' }],
  })
  assert.equal(hasRunningBgWork(staleEnded), false)
  assert.equal(isFoldableIdleChild(staleEnded), true)
  assert.equal(parentChildCounts({}, [staleEnded]).count, 0)

  // Lost subagent ignores stale live tasks
  const staleLost = makeRow({
    key: 'sub-stale-lost',
    title: 'Lost worker',
    parentKey: 'p1',
    status: 'unknown',
    lastStatus: 'done',
    lost: true,
    bg: 'stale',
    tasks: [nativeRunning],
  })
  assert.equal(hasRunningBgWork(staleLost), false)
  assert.equal(isFoldableIdleChild(staleLost), true)
  assert.equal(parentChildCounts({}, [staleLost]).count, 0)
}

// 8. Nested subagent's own ended commands fold via splitIdleChildEntries (and respect openTaskIds & failed)
{
  const nestedTasks = [
    { kind: 'cmd', id: 'n-live', name: 'Nested watch', live: true, since: NOW - 120_000 },
    { kind: 'cmd', id: 'n-fail', name: 'Nested failed', status: 'failed', code: 1, live: false, endedAt: NOW - 60_000 },
    { kind: 'cmd', id: 'n-done-1', name: 'Nested build', status: 'done', code: 0, live: false, endedAt: NOW - 30_000 },
    { kind: 'cmd', id: 'n-done-2', name: 'Nested lint', status: 'done', code: 0, live: false, endedAt: NOW - 10_000 },
  ]
  const nestedEntries = mergeAndSortChildren([], nestedTasks)
  const foldedNested = splitIdleChildEntries(nestedEntries, false)
  assert.deepEqual(foldedNested.visible.map((e) => e.task.id), ['n-live', 'n-fail'])
  assert.deepEqual(foldedNested.folded.map((e) => e.task.id), ['n-done-1', 'n-done-2'])
  assert.equal(
    idleFoldLabelKey(foldedNested.foldedCmdCount, foldedNested.foldedAgentCount, false, foldedNested.foldedTaskAgentCount),
    'convo.lineage.idleFoldCmds',
  )

  // Opening n-done-1 keeps it outside the fold; closing folds both
  const openNested = splitIdleChildEntries(nestedEntries, false, { openTaskIds: new Set(['n-done-1']) })
  assert.deepEqual(openNested.visible.map((e) => e.task.id), ['n-live', 'n-done-1', 'n-fail'])
  assert.deepEqual(openNested.folded.map((e) => e.task.id), ['n-done-2'])
}

// 9. Theoretical item: ended (live: false) CLI sub-tasks use "finished item(s)" label, NOT "idle subagent(s)"
{
  const endedCli1 = { kind: 'agent', id: 'cli-done-1', name: 'Codex review', agent: 'codex', status: 'done', code: 0, live: false, endedAt: NOW - 5_000 }
  const endedCli2 = { kind: 'agent', id: 'cli-done-2', name: 'Agy audit', agent: 'agy', status: 'done', code: 0, live: false, endedAt: NOW - 2_000 }

  const oneCli = splitIdleChildEntries(mergeAndSortChildren([], [endedCli1]), false)
  assert.equal(oneCli.foldedCount, 1)
  assert.equal(oneCli.foldedCmdCount, 0)
  assert.equal(oneCli.foldedAgentCount, 0)
  assert.equal(oneCli.foldedTaskAgentCount, 1)
  assert.equal(
    idleFoldLabelKey(oneCli.foldedCmdCount, oneCli.foldedAgentCount, false, oneCli.foldedTaskAgentCount),
    'convo.lineage.idleFoldMixed1',
    'single ended CLI task must use finished item label, not idle subagent label',
  )

  const twoCli = splitIdleChildEntries(mergeAndSortChildren([], [endedCli1, endedCli2]), false)
  assert.equal(twoCli.foldedTaskAgentCount, 2)
  assert.equal(
    idleFoldLabelKey(twoCli.foldedCmdCount, twoCli.foldedAgentCount, false, twoCli.foldedTaskAgentCount),
    'convo.lineage.idleFoldMixed',
  )
  assert.equal(
    idleFoldLabelKey(twoCli.collapsibleCmdCount, twoCli.collapsibleAgentCount, true, twoCli.collapsibleTaskAgentCount),
    'convo.lineage.idleFoldMixedLess',
  )

  // Ended CLI task + idle subagent row -> finished items (2)
  const cliAndIdle = splitIdleChildEntries(
    mergeAndSortChildren([makeRow({ key: 'idle-sub', title: 'Idle sub', status: 'idle' })], [endedCli1]),
    false,
  )
  assert.equal(cliAndIdle.foldedAgentCount, 1)
  assert.equal(cliAndIdle.foldedTaskAgentCount, 1)
  assert.equal(
    idleFoldLabelKey(cliAndIdle.foldedCmdCount, cliAndIdle.foldedAgentCount, false, cliAndIdle.foldedTaskAgentCount),
    'convo.lineage.idleFoldMixed',
  )
}

// 10. UI wiring guards: shared openTaskIds across split panes, uniform AgentList check, and nested child task folding
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('const visibleOpenTasks = createOpenTaskRegistry()'), 'Conversation.tsx must aggregate openTaskIds across visible panes')
  assert.ok(convoSrc.includes('const openTaskIds = useVisibleOpenTaskIds('), 'ConversationView must subscribe to shared visible openTaskIds')
  assert.ok(convoSrc.includes('openTaskIds={openTaskIds}'), 'ConversationView / AgentSidePane must pass openTaskIds to AgentList/Picker/BgTasksList')
  assert.ok(!convoSrc.includes('const rowOpenTasks = r.current ? openTaskIds : undefined'), 'AgentList must not restrict openTaskIds to r.current only')
  assert.ok(convoSrc.includes('splitIdleChildEntries(mergedChildren, isIdleOpen, { openTaskIds })'), 'AgentList top-level rows must use shared openTaskIds')
  assert.ok(convoSrc.includes('splitIdleChildEntries(nestedEntries, isNestedIdleOpen, { openTaskIds })'), 'AgentList nested subagent tasks must fold via splitIdleChildEntries with openTaskIds')
  assert.ok(convoSrc.includes('renderIdleFoldRow(r.key, nestedIdleSplit!, canCollapseNested)'), 'AgentList nested subagents must render the ended-items fold row')
  assert.ok(cardSrc.includes('splitIdleChildEntries(sortedEnded, endedOpen, { openTaskIds })'), 'BgTasksList must pass openTaskIds into splitIdleChildEntries')
  assert.ok(cardSrc.includes('endedSplit.foldedTaskAgentCount'), 'BgTasksList must pass foldedTaskAgentCount to idleFoldLabelKey')
}

console.log('test-fold-ended: ok')
