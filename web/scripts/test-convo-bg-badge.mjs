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

const { rowTasks, splitRowTasks, mergeAndSortChildren, splitIdleChildEntries, idleFoldLabelKey, buildAgentGroups } = order
const { resolveAgentBgTasks, summarizeBgTasks, liveRowCmds, mergeRowTasks, agentStatusMark } = side

function makeSharedFixture() {
  const herdrTasks = rowTasks(
    [
      {
        id: 'codex-uuid-1',
        what: 'Codex review pickbar+statusbar',
        since: 1700000100000,
        agent: 'codex',
        task: 'b-codex',
        cmd: 'codex exec review',
      },
      {
        id: 'native-sub-1',
        what: 'Inspect deployment logs',
        since: 1700000150000,
      },
    ],
    {
      n: 3,
      list: [
        { task: 'b-codex', title: 'codex exec review', desc: 'Codex review pickbar+statusbar', since: 1700000100000 },
        { task: 'b1', title: 'watch -n 180 check-platform.sh', desc: '后台每 3 分钟巡检平台，连续异常时唤醒我', since: 1700000200000, out: '/tmp/b1.out' },
        { task: 'b2', title: 'gh run watch --exit-status', desc: '等待 main 上合并后的 CI 结果', since: 1700000300000, out: '/tmp/b2.out' },
      ],
    },
  )
  const convoRunning = [
    { id: 'b-codex', kind: 'cmd', what: 'Codex review pickbar+statusbar', cmd: 'codex exec review' },
    { id: 'b3', kind: 'cmd', what: '后台等待空闲后执行切换与验证', cmd: 'wait-and-switch.sh', ts: new Date(1700000400000).toISOString(), out: '/tmp/b3.out' },
  ]
  const endedCmds = [
    { id: 'e1', what: 'Build frontend', cmd: 'pnpm build', ts: new Date(1700000010000).toISOString(), ended_at: new Date(1700000020000).toISOString(), status: 'done', code: 0 },
    { id: 'e2', what: 'Run unit tests', cmd: 'pnpm test', ts: new Date(1700000030000).toISOString(), ended_at: new Date(1700000040000).toISOString(), status: 'done', code: 0 },
    { id: 'e3', what: 'Sync manifests', cmd: 'kubectl diff', ts: new Date(1700000050000).toISOString(), ended_at: new Date(1700000060000).toISOString(), status: 'done', code: 0 },
  ]
  return { herdrTasks, convoRunning, endedCmds }
}

function listLiveIds(tasks) {
  const { cliAgents, bgCmds, bgTasks } = splitRowTasks(tasks)
  return [...cliAgents, ...bgTasks, ...bgCmds]
    .filter((x) => x.live !== false)
    .map((x) => `${x.kind}:${x.id}`)
    .sort()
}

// 1. Parity between list row and conversation header across ALL three states:
//    working, blocked (等确认), and idle.
for (const state of ['working', 'blocked', 'idle']) {
  const { herdrTasks, convoRunning, endedCmds } = makeSharedFixture()

  // List row side (AgentsChat rows -> AgentList)
  const listBg = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds, lost: false })
  const listTasks = listBg.tasks

  // Conversation page side (AgentsChat agent -> ConversationView summarizeBgTasks(agent.tasks))
  const convoBgFromResolver = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds, lost: false })
  const convoBg = summarizeBgTasks(convoBgFromResolver.tasks)

  // Both produce the exact same live count (2 live agents + 3 live cmds = 5) and exact same entries.
  assert.equal(listBg.count, 5, `${state}: list live count must be 5`)
  assert.equal(convoBg.count, 5, `${state}: conversation badge count must be 5`)
  assert.equal(convoBg.count, listBg.count, `${state}: conversation count must equal list count`)
  assert.deepEqual(
    convoBg.live.map((x) => `${x.kind}:${x.id}`),
    listBg.live.map((x) => `${x.kind}:${x.id}`),
    `${state}: live entries must match identically`,
  )
  assert.deepEqual(
    convoBg.live.map((x) => `${x.kind}:${x.id}`).sort(),
    listLiveIds(listTasks),
    `${state}: conversation live entries must match splitRowTasks live entries`,
  )
  assert.deepEqual(
    convoBg.ended.map((x) => x.id),
    listBg.ended.map((x) => x.id),
    `${state}: ended entries must match identically`,
  )
  assert.deepEqual(
    convoBg.ended.map((x) => x.id),
    ['e1', 'e2', 'e3'],
  )

  // Verify liveRowCmds preserves its turnOver/blocked gate semantics (untouched for other callers):
  const rawCmds = {
    n: 3,
    list: [
      { task: 'b-codex', title: 'codex exec review', desc: 'Codex review pickbar+statusbar', since: 1700000100000 },
      { task: 'b1', title: 'watch -n 180 check-platform.sh', desc: '后台每 3 分钟巡检平台，连续异常时唤醒我', since: 1700000200000 },
      { task: 'b2', title: 'gh run watch --exit-status', desc: '等待 main 上合并后的 CI 结果', since: 1700000300000 },
    ],
  }
  const cmds = liveRowCmds(listTasks, {
    rawCmds,
    endedCmds,
    turnOver: state === 'idle',
    blocked: state === 'blocked',
    lost: false,
  })
  if (state === 'idle') {
    assert.ok(cmds && cmds.n === 3, 'idle: liveRowCmds still returns live cmds when turnOver is true')
  } else {
    assert.equal(cmds, undefined, `${state}: liveRowCmds must keep returning undefined when working or blocked`)
  }

  // Verify list status marks and grouping are unaffected (blocked stays blocked / in todo group).
  const mark = agentStatusMark({ status: state, cmds, tasks: listTasks })
  if (state === 'blocked') {
    assert.equal(mark, 'blocked', 'blocked row mark must remain blocked even with live bg tasks')
    const groups = buildAgentGroups(
      [{ key: 'a1', title: 'Blocked agent', where: '', status: 'blocked', liveStatus: 'blocked', tasks: listTasks, cmds, current: false, onPick: () => {} }],
      { group: 'status' },
    )
    assert.equal(groups[0]?.kind, 'todo', 'blocked row must stay in attention/todo group')
  } else if (state === 'working') {
    assert.equal(mark, 'working')
  } else {
    assert.equal(mark, 'bg')
  }
}

// 2. N=0 cases: no running tasks (empty, lost, or only ended cmds) -> count === 0 (badge hidden).
{
  const empty = resolveAgentBgTasks({})
  assert.equal(empty.count, 0)
  assert.deepEqual(empty.live, [])
  assert.deepEqual(empty.ended, [])

  const { herdrTasks, convoRunning, endedCmds } = makeSharedFixture()
  const lost = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds, lost: true })
  assert.equal(lost.count, 0)
  assert.equal(lost.tasks, undefined)

  const endedOnly = resolveAgentBgTasks({ endedCmds })
  assert.equal(endedOnly.count, 0, 'ended-only commands must not produce a non-zero live badge count')
  assert.equal(endedOnly.ended.length, 3)

  // Original mergeRowTasks blocked:true contract stays intact.
  assert.equal(mergeRowTasks(herdrTasks, convoRunning, { blocked: true }), undefined)
}

// 3. Ended folding rule in read-only list matches AgentList (IDLE_CHILDREN_KEEP = 2).
{
  const { herdrTasks, convoRunning, endedCmds } = makeSharedFixture()
  const bg = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds })
  const sortedEnded = mergeAndSortChildren([], bg.ended)
  const collapsed = splitIdleChildEntries(sortedEnded, false)
  assert.equal(collapsed.visible.length, 2, 'keeps newest 2 ended commands visible')
  assert.equal(collapsed.foldedCount, 1, 'folds oldest 1 ended command')
  assert.equal(
    idleFoldLabelKey(collapsed.foldedCmdCount, collapsed.foldedAgentCount, false),
    'convo.lineage.idleFoldCmds1',
  )
  const expanded = splitIdleChildEntries(sortedEnded, true)
  assert.equal(expanded.visible.length, 3, 'expanding reveals all ended commands')
  assert.equal(
    idleFoldLabelKey(expanded.collapsibleCmdCount, expanded.collapsibleAgentCount, true),
    'convo.lineage.idleFoldCmdsLess',
  )
}

// 4. Wiring guards: header status is not replaced by hostCmds, badge uses bgSummary,
//    both zh/en i18n keys exist, and BgTasksList reuses splitIdleChildEntries.
{
  const convoTsx = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cardTsx = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
  const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

  assert.equal(
    convoTsx.includes("else if (hostCmds) status ="),
    false,
    'header status text must not be replaced by hostCmds background command count',
  )
  assert.ok(convoTsx.includes('className="convo-bar-bg"'), 'header must render persistent .convo-bar-bg badge')
  assert.ok(convoTsx.includes('bgSummary.count > 0'), 'badge must hide when N === 0')
  assert.ok(convoTsx.includes('bgSummary.live.length === 1 && bgSummary.ended.length === 0'), 'single-item direct-open preserved')
  assert.ok(cardTsx.includes('export function BgTasksList'), 'shared BgTasksList exported from sessionCard.tsx')
  assert.ok(cardTsx.includes('splitIdleChildEntries'), 'BgTasksList must reuse list ended-command folding rule')
  for (const key of ['convo.bgBadge', 'convo.bgBadgeShow', 'convo.bgBadgeShow1', 'convo.bgListTitle']) {
    const matches = i18nTs.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length ?? 0
    assert.equal(matches, 2, `i18n key ${key} must exist in both zh and en`)
  }
}

console.log('convo-bg-badge: all tests passed')
