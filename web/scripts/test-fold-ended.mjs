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
const {
  IDLE_CHILDREN_KEEP,
  idleFoldLabelKey,
  isFoldableIdleChild,
  isFoldableIdleTask,
  mergeAndSortChildren,
  splitIdleChildEntries,
  splitIdleChildRows,
  splitIdleChildren,
} = order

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

// 6. UI wiring guards: openTaskIds flows from ConversationView to AgentList, Picker, and BgTasksList
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('const openTaskIds = useMemo('), 'ConversationView must track openTaskIds from bgCmd/subs')
  assert.ok(convoSrc.includes('openTaskIds={openTaskIds}'), 'ConversationView must pass openTaskIds to AgentList/Picker/BgTasksList')
  assert.ok(convoSrc.includes('splitIdleChildEntries(mergedChildren, isIdleOpen, { openTaskIds: rowOpenTasks })'), 'AgentList must pass rowOpenTasks into splitIdleChildEntries')
  assert.ok(cardSrc.includes('splitIdleChildEntries(sortedEnded, endedOpen, { openTaskIds })'), 'BgTasksList must pass openTaskIds into splitIdleChildEntries')
}

console.log('test-fold-ended: ok')
