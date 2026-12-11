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

if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}

const i18n = await loadTs('../src/i18n.ts')
const order = await loadTs('../src/terminal/agentOrder.ts')
const side = await loadTs('../src/terminal/sideState.ts')
const {
  IDLE_CHILDREN_KEEP,
  formatIdleFoldLabel,
  hasRunningBgWork,
  idleFoldLabelKey,
  isChildCompleted,
  isFailedChildEntry,
  isFailedTask,
  isFoldableChildEntry,
  isFoldableIdleChild,
  isFoldableIdleTask,
  mergeAndSortChildren,
  showWhenParentCollapsed,
  splitIdleChildEntries,
  splitIdleChildRows,
  splitIdleChildren,
} = order
const { collapsedParentCounts, createOpenTaskRegistry, parentChildCounts, parentToggleLabels } = side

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

// 1. Ended background tasks and viewed (idle) subagents fold IMMEDIATELY (keep === 0),
//    while unseen finished (done) subagents stay visible until viewed.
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
  const viewedIdleSub = makeRow({
    ...justDoneSub,
    status: 'idle',
  })

  assert.equal(isFoldableIdleTask(justEndedCmd), true)
  assert.equal(isFoldableIdleTask(justEndedCli), true)
  assert.equal(isFoldableIdleChild(justDoneSub), false, 'unseen done subagent must stay visible outside fold')
  assert.equal(isFoldableChildEntry({ kind: 'row', row: justDoneSub }), false)
  assert.equal(isFoldableIdleChild(viewedIdleSub), true, 'viewed (idle) subagent must fold immediately')
  assert.equal(isFoldableChildEntry({ kind: 'row', row: viewedIdleSub }), true)

  const cmdOnly = splitIdleChildEntries(mergeAndSortChildren([], [justEndedCmd]), false)
  assert.deepEqual(cmdOnly.visible, [], 'command finished 1s ago must fold immediately')
  assert.deepEqual(cmdOnly.folded.map((e) => e.task.id), ['just-1s'])
  assert.equal(cmdOnly.foldedCount, 1)
  assert.equal(idleFoldLabelKey(cmdOnly.foldedCmdCount, cmdOnly.foldedAgentCount, false), 'convo.lineage.idleFoldCmds1')

  const doneSubOnly = splitIdleChildren([justDoneSub], false)
  assert.deepEqual(doneSubOnly.visible.map((r) => r.key), ['sub-1s'], 'unseen done subagent stays visible')
  assert.deepEqual(doneSubOnly.folded, [])

  const viewedSubOnly = splitIdleChildren([viewedIdleSub], false)
  assert.deepEqual(viewedSubOnly.visible, [], 'after viewing (status -> idle), subagent folds immediately')
  assert.deepEqual(viewedSubOnly.folded.map((r) => r.key), ['sub-1s'])
}

// 2. Failed tasks (cmd / CLI agent) and failed subagents fold IMMEDIATELY and are counted as failed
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
  const unseenFailedSub = makeRow({ key: 'sub-fail-unseen', title: 'Unseen failed sub', status: 'done', failed: 'rate_limit' })
  const failedSubCurrent = makeRow({ key: 'sub-fail-cur', title: 'Open failed sub', status: 'idle', failed: 'rate_limit', current: true })
  const failedSubSplit = makeRow({ key: 'sub-fail-split', title: 'Split failed sub', status: 'done', failed: 'timeout', inSplit: true })
  const failedSubPinned = makeRow({ key: 'sub-fail-pin', title: 'Pinned failed sub', status: 'idle', failed: 'rate_limit', pinned: 0 })

  assert.equal(isFailedTask(failedByStatus), true)
  assert.equal(isFailedTask(failedByCode), true)
  assert.equal(isFailedTask(failedCli), true)
  assert.equal(isFailedTask(okCmd), false)
  assert.equal(isFailedTask(stoppedCmd), false)
  assert.equal(isFailedChildEntry({ kind: 'row', row: failedSub }), true)
  assert.equal(isFailedChildEntry({ kind: 'row', row: unseenFailedSub }), true)

  assert.equal(isFoldableIdleTask(failedByStatus), true)
  assert.equal(isFoldableIdleTask(failedByCode), true)
  assert.equal(isFoldableIdleTask(failedCli), true)
  assert.equal(isFoldableIdleTask(okCmd), true)
  assert.equal(isFoldableIdleTask(stoppedCmd), true)
  assert.equal(isFoldableIdleChild(failedSub), true)
  assert.equal(isFoldableIdleChild(unseenFailedSub), false, 'unseen failed (done) subagent must not fold')
  assert.equal(isFoldableChildEntry({ kind: 'row', row: unseenFailedSub }), false)
  assert.equal(isFoldableIdleChild(failedSubCurrent), false, 'current failed subagent must not fold')
  assert.equal(isFoldableIdleChild(failedSubSplit), false, 'in-split failed subagent must not fold')
  assert.equal(isFoldableIdleChild(failedSubPinned), false, 'pinned failed subagent must not fold')

  const res = splitIdleChildEntries(
    mergeAndSortChildren(
      [failedSub, unseenFailedSub, failedSubCurrent, failedSubSplit, failedSubPinned],
      [failedByStatus, failedByCode, failedCli, okCmd, stoppedCmd],
    ),
    false,
  )
  assert.deepEqual(
    res.visible.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)).sort(),
    ['sub-fail-cur', 'sub-fail-pin', 'sub-fail-split', 'sub-fail-unseen'],
    'unseen failed (done) and current/split/pinned failed subagents stay outside the fold',
  )
  assert.deepEqual(
    res.folded.map((e) => (e.kind === 'row' ? e.row.key : e.task.id)).sort(),
    ['fail-cli', 'fail-code', 'fail-status', 'ok-1', 'stop-1', 'sub-fail'],
    'viewed failed (idle) subagents and all ended tasks fold immediately',
  )
  assert.equal(res.foldedCount, 6)
  assert.equal(res.foldedFailedCount, 4)
  assert.equal(res.collapsibleFailedCount, 4)
  assert.equal(res.foldableFailedCount, 4)

  // Parent chip count remains 0 (failed items are still never counted in parent chip)
  assert.equal(
    parentChildCounts(
      { tasks: [failedByStatus, failedByCode, failedCli, okCmd, stoppedCmd] },
      [failedSub],
    ).count,
    0,
  )
}

// 3. Currently open ended OR failed task MUST NOT fold while open; closing it folds it immediately
{
  const e1 = { kind: 'cmd', id: 'open-ended', name: '后台跑Neon实现评审', status: 'done', code: 0, endedAt: NOW - 1800_000, live: false }
  const e2 = { kind: 'cmd', id: 'other-ended', name: '重跑GPT对抗式审查', status: 'done', code: 0, endedAt: NOW - 1680_000, live: false }
  const f1 = { kind: 'cmd', id: 'open-failed', name: 'Failed build', status: 'failed', code: 1, endedAt: NOW - 60_000, live: false }
  const f2 = { kind: 'cmd', id: 'closed-failed', name: 'Failed test', status: 'failed', code: 2, endedAt: NOW - 30_000, live: false }
  const openSet = new Set(['open-ended', 'open-failed'])

  assert.equal(isFoldableIdleTask(e1, openSet), false, 'currently open ended command must not fold')
  assert.equal(isFoldableIdleTask(e2, openSet), true, 'other ended command still folds')
  assert.equal(isFoldableIdleTask(f1, openSet), false, 'currently open failed command must not fold')
  assert.equal(isFoldableIdleTask(f2, openSet), true, 'non-open failed command folds immediately')

  const entries = mergeAndSortChildren([], [e1, e2, f1, f2])
  const whileOpen = splitIdleChildEntries(entries, false, { openTaskIds: openSet })
  assert.deepEqual(whileOpen.visible.map((e) => e.task.id).sort(), ['open-ended', 'open-failed'])
  assert.deepEqual(whileOpen.folded.map((e) => e.task.id).sort(), ['closed-failed', 'other-ended'])
  assert.equal(whileOpen.foldedCount, 2)
  assert.equal(whileOpen.foldedFailedCount, 1)

  // Closing the detail panel immediately folds all 4 (2 failed)
  const afterClose = splitIdleChildEntries(entries, false)
  assert.deepEqual(afterClose.visible, [])
  assert.deepEqual(afterClose.folded.map((e) => e.task.id).sort(), ['closed-failed', 'open-ended', 'open-failed', 'other-ended'])
  assert.equal(afterClose.foldedCount, 4)
  assert.equal(afterClose.foldedFailedCount, 2)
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
  assert.deepEqual(res.visibleKids.map((k) => k.key), ['k-blocked', 'k-working', 'k-current', 'k-split', 'k-pinned', 'k-done-2'])
  assert.deepEqual(res.visibleTasks.map((t) => t.id), ['live-1', 'live-cli'])
  assert.equal(res.foldedCount, 4, 'all 3 ended cmds + 1 idle subagent must fold; unseen done stays visible')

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

  // Stale subagent whose tasks all finished stays visible while unseen (done), and folds once viewed (idle)
  const staleEndedDone = makeRow({
    key: 'sub-stale-ended',
    title: 'Stale ended worker',
    parentKey: 'p1',
    status: 'done',
    bg: 'stale',
    tasks: [{ kind: 'agent', id: 'native-done', name: 'Explore done', live: false, status: 'done' }],
  })
  assert.equal(hasRunningBgWork(staleEndedDone), false)
  assert.equal(isFoldableIdleChild(staleEndedDone), false)
  assert.equal(parentChildCounts({}, [staleEndedDone]).count, 0)

  const staleEndedIdle = makeRow({ ...staleEndedDone, status: 'idle' })
  assert.equal(hasRunningBgWork(staleEndedIdle), false)
  assert.equal(isFoldableIdleChild(staleEndedIdle), true)
  assert.equal(parentChildCounts({}, [staleEndedIdle]).count, 0)

  // Lost subagent ignores stale live tasks (unseen lastStatus=done stays visible; lastStatus=idle folds)
  const staleLostDone = makeRow({
    key: 'sub-stale-lost',
    title: 'Lost worker',
    parentKey: 'p1',
    status: 'unknown',
    lastStatus: 'done',
    lost: true,
    bg: 'stale',
    tasks: [nativeRunning],
  })
  assert.equal(hasRunningBgWork(staleLostDone), false)
  assert.equal(isFoldableIdleChild(staleLostDone), false)
  assert.equal(parentChildCounts({}, [staleLostDone]).count, 0)

  const staleLostIdle = makeRow({ ...staleLostDone, lastStatus: 'idle' })
  assert.equal(hasRunningBgWork(staleLostIdle), false)
  assert.equal(isFoldableIdleChild(staleLostIdle), true)
  assert.equal(parentChildCounts({}, [staleLostIdle]).count, 0)
}

// 8. Nested subagent's own ended AND failed commands fold via splitIdleChildEntries (and respect openTaskIds)
{
  const nestedTasks = [
    { kind: 'cmd', id: 'n-live', name: 'Nested watch', live: true, since: NOW - 120_000 },
    { kind: 'cmd', id: 'n-fail', name: 'Nested failed', status: 'failed', code: 1, live: false, endedAt: NOW - 60_000 },
    { kind: 'cmd', id: 'n-done-1', name: 'Nested build', status: 'done', code: 0, live: false, endedAt: NOW - 30_000 },
    { kind: 'cmd', id: 'n-done-2', name: 'Nested lint', status: 'done', code: 0, live: false, endedAt: NOW - 10_000 },
  ]
  const nestedEntries = mergeAndSortChildren([], nestedTasks)
  const foldedNested = splitIdleChildEntries(nestedEntries, false)
  assert.deepEqual(foldedNested.visible.map((e) => e.task.id), ['n-live'])
  assert.deepEqual(foldedNested.folded.map((e) => e.task.id).sort(), ['n-done-1', 'n-done-2', 'n-fail'])
  assert.equal(foldedNested.foldedCount, 3)
  assert.equal(foldedNested.foldedCmdCount, 3)
  assert.equal(foldedNested.foldedFailedCount, 1)

  i18n.setLang('zh-CN')
  assert.deepEqual(
    formatIdleFoldLabel(
      foldedNested.foldedCmdCount,
      foldedNested.foldedAgentCount,
      false,
      i18n.t,
      foldedNested.foldedTaskAgentCount,
      foldedNested.foldedFailedCount,
    ),
    { main: '3 条已结束的命令，', failed: '1 条失败', ariaLabel: '3 条已结束的命令，1 条失败' },
  )
  i18n.setLang('en')
  assert.deepEqual(
    formatIdleFoldLabel(
      foldedNested.foldedCmdCount,
      foldedNested.foldedAgentCount,
      false,
      i18n.t,
      foldedNested.foldedTaskAgentCount,
      foldedNested.foldedFailedCount,
    ),
    { main: '3 finished commands, ', failed: '1 failed', ariaLabel: '3 finished commands, 1 failed' },
  )

  // Opening n-fail keeps it outside the fold; closing folds it back in
  const openNestedFail = splitIdleChildEntries(nestedEntries, false, { openTaskIds: new Set(['n-fail']) })
  assert.deepEqual(openNestedFail.visible.map((e) => e.task.id).sort(), ['n-fail', 'n-live'])
  assert.deepEqual(openNestedFail.folded.map((e) => e.task.id).sort(), ['n-done-1', 'n-done-2'])
  assert.equal(openNestedFail.foldedFailedCount, 0)

  // Opening n-done-1 keeps it outside the fold; n-fail + n-done-2 remain folded with 1 failed
  const openNestedDone = splitIdleChildEntries(nestedEntries, false, { openTaskIds: new Set(['n-done-1']) })
  assert.deepEqual(openNestedDone.visible.map((e) => e.task.id).sort(), ['n-done-1', 'n-live'])
  assert.deepEqual(openNestedDone.folded.map((e) => e.task.id).sort(), ['n-done-2', 'n-fail'])
  assert.equal(openNestedDone.foldedFailedCount, 1)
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

// 10. Fold row labels with failure counts (zh-CN & en, singular/plural, partial & all-failed, collapsed & expanded)
{
  // Chinese
  i18n.setLang('zh-CN')
  assert.deepEqual(formatIdleFoldLabel(1, 0, false, i18n.t, 0, 0), {
    main: '1 条已结束的命令',
    ariaLabel: '1 条已结束的命令',
  })
  assert.deepEqual(formatIdleFoldLabel(5, 0, false, i18n.t, 0, 1), {
    main: '5 条已结束的命令，',
    failed: '1 条失败',
    ariaLabel: '5 条已结束的命令，1 条失败',
  })
  assert.deepEqual(formatIdleFoldLabel(5, 0, false, i18n.t, 0, 2), {
    main: '5 条已结束的命令，',
    failed: '2 条失败',
    ariaLabel: '5 条已结束的命令，2 条失败',
  })
  assert.deepEqual(formatIdleFoldLabel(1, 0, false, i18n.t, 0, 1), {
    main: '',
    failed: '1 条失败的命令',
    ariaLabel: '1 条失败的命令',
  })
  assert.deepEqual(formatIdleFoldLabel(3, 0, false, i18n.t, 0, 3), {
    main: '',
    failed: '3 条失败的命令',
    ariaLabel: '3 条失败的命令',
  })
  assert.deepEqual(formatIdleFoldLabel(2, 1, false, i18n.t, 0, 1), {
    main: '3 个已结束的子项，',
    failed: '其中 1 个失败',
    ariaLabel: '3 个已结束的子项，其中 1 个失败',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 0, false, i18n.t, 1, 1), {
    main: '',
    failed: '1 个失败的子项',
    ariaLabel: '1 个失败的子项',
  })
  assert.deepEqual(formatIdleFoldLabel(1, 1, false, i18n.t, 0, 2), {
    main: '',
    failed: '2 个失败的子项',
    ariaLabel: '2 个失败的子项',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 3, false, i18n.t, 0, 1), {
    main: '3 个已结束的子智能体，',
    failed: '其中 1 个失败',
    ariaLabel: '3 个已结束的子智能体，其中 1 个失败',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 1, false, i18n.t, 0, 1), {
    main: '',
    failed: '1 个失败的子智能体',
    ariaLabel: '1 个失败的子智能体',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 2, false, i18n.t, 0, 2), {
    main: '',
    failed: '2 个失败的子智能体',
    ariaLabel: '2 个失败的子智能体',
  })
  // Expanded in Chinese
  assert.deepEqual(formatIdleFoldLabel(1, 0, true, i18n.t, 0, 1), {
    main: '收起失败的命令',
    ariaLabel: '收起失败的命令',
  })
  assert.deepEqual(formatIdleFoldLabel(5, 0, true, i18n.t, 0, 1), {
    main: '收起已结束的命令',
    ariaLabel: '收起已结束的命令',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 3, true, i18n.t, 0, 1), {
    main: '收起已结束的子智能体',
    ariaLabel: '收起已结束的子智能体',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 2, true, i18n.t, 0, 2), {
    main: '收起失败的子智能体',
    ariaLabel: '收起失败的子智能体',
  })

  // English
  i18n.setLang('en')
  assert.deepEqual(formatIdleFoldLabel(1, 0, false, i18n.t, 0, 0), {
    main: '1 finished command',
    ariaLabel: '1 finished command',
  })
  assert.deepEqual(formatIdleFoldLabel(5, 0, false, i18n.t, 0, 1), {
    main: '5 finished commands, ',
    failed: '1 failed',
    ariaLabel: '5 finished commands, 1 failed',
  })
  assert.deepEqual(formatIdleFoldLabel(5, 0, false, i18n.t, 0, 2), {
    main: '5 finished commands, ',
    failed: '2 failed',
    ariaLabel: '5 finished commands, 2 failed',
  })
  assert.deepEqual(formatIdleFoldLabel(1, 0, false, i18n.t, 0, 1), {
    main: '',
    failed: '1 failed command',
    ariaLabel: '1 failed command',
  })
  assert.deepEqual(formatIdleFoldLabel(3, 0, false, i18n.t, 0, 3), {
    main: '',
    failed: '3 failed commands',
    ariaLabel: '3 failed commands',
  })
  assert.deepEqual(formatIdleFoldLabel(2, 1, false, i18n.t, 0, 1), {
    main: '3 finished items, ',
    failed: '1 failed',
    ariaLabel: '3 finished items, 1 failed',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 0, false, i18n.t, 1, 1), {
    main: '',
    failed: '1 failed item',
    ariaLabel: '1 failed item',
  })
  assert.deepEqual(formatIdleFoldLabel(1, 1, false, i18n.t, 0, 2), {
    main: '',
    failed: '2 failed items',
    ariaLabel: '2 failed items',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 3, false, i18n.t, 0, 1), {
    main: '3 finished subagents, ',
    failed: '1 failed',
    ariaLabel: '3 finished subagents, 1 failed',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 1, false, i18n.t, 0, 1), {
    main: '',
    failed: '1 failed subagent',
    ariaLabel: '1 failed subagent',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 2, false, i18n.t, 0, 2), {
    main: '',
    failed: '2 failed subagents',
    ariaLabel: '2 failed subagents',
  })
  // Expanded in English (singular & plural)
  assert.deepEqual(formatIdleFoldLabel(1, 0, true, i18n.t, 0, 1), {
    main: 'Collapse failed command',
    ariaLabel: 'Collapse failed command',
  })
  assert.deepEqual(formatIdleFoldLabel(2, 0, true, i18n.t, 0, 2), {
    main: 'Collapse failed commands',
    ariaLabel: 'Collapse failed commands',
  })
  assert.deepEqual(formatIdleFoldLabel(1, 0, true, i18n.t, 1, 2), {
    main: 'Collapse failed items',
    ariaLabel: 'Collapse failed items',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 0, true, i18n.t, 1, 1), {
    main: 'Collapse failed item',
    ariaLabel: 'Collapse failed item',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 1, true, i18n.t, 0, 1), {
    main: 'Collapse failed subagent',
    ariaLabel: 'Collapse failed subagent',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 2, true, i18n.t, 0, 2), {
    main: 'Collapse failed subagents',
    ariaLabel: 'Collapse failed subagents',
  })
  assert.deepEqual(formatIdleFoldLabel(0, 3, true, i18n.t, 0, 1), {
    main: 'Collapse finished subagents',
    ariaLabel: 'Collapse finished subagents',
  })
}

// 11. UI wiring guards: shared openTaskIds across split panes, failure-aware fold labels, aria-label, danger text styling
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
  const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('const visibleOpenTasks = createOpenTaskRegistry()'), 'Conversation.tsx must aggregate openTaskIds across visible panes')
  assert.ok(convoSrc.includes('const openTaskIds = useVisibleOpenTaskIds('), 'ConversationView must subscribe to shared visible openTaskIds')
  assert.ok(convoSrc.includes('openTaskIds={openTaskIds}'), 'ConversationView / AgentSidePane must pass openTaskIds to AgentList/Picker/BgTasksList')
  assert.ok(!convoSrc.includes('const rowOpenTasks = r.current ? openTaskIds : undefined'), 'AgentList must not restrict openTaskIds to r.current only')
  assert.ok(convoSrc.includes('splitIdleChildEntries(mergedChildren, isIdleOpen, { openTaskIds })'), 'AgentList top-level rows must use shared openTaskIds')
  assert.ok(convoSrc.includes('splitIdleChildEntries(nestedEntries, isNestedIdleOpen, { openTaskIds })'), 'AgentList nested subagent tasks must fold via splitIdleChildEntries with openTaskIds')
  assert.ok(convoSrc.includes('renderIdleFoldRow(r.key, nestedIdleSplit!, canCollapseNested)'), 'AgentList nested subagents must render the ended-items fold row')
  assert.ok(convoSrc.includes('kidsInList.filter(showWhenParentCollapsed)'), 'AgentList collapsed parent must filter visible children via showWhenParentCollapsed')
  assert.ok(convoSrc.includes('(childMap.get(r.key) ?? kidsInList).filter((k) => !showWhenParentCollapsed(k))'), 'AgentList collapsed parent hiddenKids must fall back to childMap so sliced groups do not drop hidden children')
  assert.ok(convoSrc.includes('const rawVisibleTasks = isParentCollapsed ? [] : expandedVisibleTasks'), 'AgentList collapsed parent must keep background tasks hidden')
  assert.ok(convoSrc.includes('collapsedParentCounts(r, hiddenKids, expandedVisibleTasks)'), 'AgentList collapsed parent pill must count only hidden children')
  assert.ok(convoSrc.includes('formatIdleFoldLabel('), 'AgentList fold row must use formatIdleFoldLabel')
  assert.ok(convoSrc.includes('aria-label={label.ariaLabel}'), 'AgentList fold row must sync aria-label')
  assert.ok(convoSrc.includes('className="convo-idle-fold-failed"'), 'AgentList fold row must wrap failed segment in danger class')
  assert.ok(cardSrc.includes('splitIdleChildEntries(sortedEnded, endedOpen, { openTaskIds })'), 'BgTasksList must pass openTaskIds into splitIdleChildEntries')
  assert.ok(cardSrc.includes('endedSplit.foldedTaskAgentCount'), 'BgTasksList must pass foldedTaskAgentCount to formatIdleFoldLabel')
  assert.ok(cardSrc.includes('endedSplit.foldedFailedCount'), 'BgTasksList must pass foldedFailedCount to formatIdleFoldLabel')
  assert.ok(cardSrc.includes('aria-label={foldLabel.ariaLabel}'), 'BgTasksList fold row must sync aria-label')
  assert.ok(cardSrc.includes('className="scard-bg-fold-failed"'), 'BgTasksList fold row must wrap failed segment in danger class')
  assert.ok(termCss.includes('.convo-idle-fold-failed { flex: none; color: var(--term-danger-text, var(--danger)); }'), 'terminal.css must style failed fold label with danger text token and keep it from truncating')
  assert.ok(termCss.includes('.convo-idle-fold-main { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: pre; }'), 'only the leading part of the fold label truncates')
  assert.ok(appCss.includes('.scard-bg-fold-failed { color: var(--danger); }'), 'app.css must style BgTasksList failed fold label with --danger')

  for (const key of [
    'convo.lineage.idleFoldSubsEnded',
    'convo.lineage.idleFoldSubsEndedLess',
    'convo.lineage.idleFoldSubsFailed',
    'convo.lineage.idleFoldSubsFailed1',
    'convo.lineage.idleFoldSubsFailedLess',
    'convo.lineage.idleFoldSubsFailedLess1',
    'convo.lineage.idleFoldCmdsFailed',
    'convo.lineage.idleFoldCmdsFailed1',
    'convo.lineage.idleFoldCmdsFailedLess',
    'convo.lineage.idleFoldCmdsFailedLess1',
    'convo.lineage.idleFoldMixedFailed',
    'convo.lineage.idleFoldMixedFailed1',
    'convo.lineage.idleFoldMixedFailedLess',
    'convo.lineage.idleFoldMixedFailedLess1',
    'convo.lineage.idleFoldFailSep',
    'convo.lineage.idleFoldCmdsFailedPart',
    'convo.lineage.idleFoldItemsFailedPart',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }
}

// Expanded fold: live rows stay on top, finished ones follow (newest first).
{
  const cmd = (id, endedAt, live) => ({ kind: 'cmd', id, name: id, cmd: id, since: NOW - 3_600_000, ...(live ? { live: true } : { endedAt, status: 'done', code: 0, live: false }) })
  const tasks = [cmd('old-end', NOW - 40 * 60_000), cmd('run-a', 0, true), cmd('new-end', NOW - 5 * 60_000), cmd('run-b', 0, true), cmd('mid-end', NOW - 20 * 60_000)]
  const res = splitIdleChildEntries(mergeAndSortChildren([], tasks), true)
  const ids = res.visible.map((e) => e.task.id)
  assert.deepEqual(ids.slice(0, 2).sort(), ['run-a', 'run-b'], 'live rows come first when the fold is expanded')
  assert.deepEqual(ids.slice(2), ['new-end', 'mid-end', 'old-end'], 'finished rows follow, most recently finished first')
}

// 12. Collapsed parent exposes working/done/blocked/current children, hides idle & bg tasks,
//     and keeps collapsed pill count/dot/labels strictly consistent with hidden items.
{
  const parent = makeRow({
    key: 'p1',
    title: 'Lead',
    status: 'idle',
    tasks: [
      { kind: 'cmd', id: 'live-cmd', name: 'Watch tests', live: true },
      { kind: 'cmd', id: 'ended-cmd', name: 'Old lint', live: false, status: 'done', code: 0 },
    ],
  })
  const kids = [
    makeRow({ key: 'k-wrk', title: 'Working', status: 'working', parentKey: 'p1' }),
    makeRow({ key: 'k-done', title: 'Unseen Done', status: 'done', parentKey: 'p1' }),
    makeRow({ key: 'k-idle', title: 'Seen Idle', status: 'idle', parentKey: 'p1' }),
  ]
  const visibleWhenCollapsed = kids.filter(showWhenParentCollapsed)
  const hiddenWhenCollapsed = kids.filter((k) => !showWhenParentCollapsed(k))
  assert.deepEqual(visibleWhenCollapsed.map((k) => k.key), ['k-wrk', 'k-done'])
  assert.deepEqual(hiddenWhenCollapsed.map((k) => k.key), ['k-idle'])

  const pill = collapsedParentCounts(parent, hiddenWhenCollapsed, parent.tasks)
  assert.equal(pill.counts.count, 1, 'collapsed count reflects only the 1 hidden running cmd, not exposed working subagent')
  assert.equal(pill.dot, 'working')
  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(pill.counts, true, i18n.t), {
    ariaLabel: '展开 1 条运行中的命令',
    title: '后台命令',
  })
  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(pill.counts, true, i18n.t), {
    ariaLabel: 'Expand 1 running command',
    title: 'Background command',
  })
}

console.log('test-fold-ended: ok')
