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
const { resolveAgentBgTasks, summarizeBgTasks, shouldKeepBgSheetOpen, liveRowCmds, mergeRowTasks, agentStatusMark } = side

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

// 4. Truncated host-scan overflow (maxCmdsShown=8, bg_cmds=9, bg_cmd_list=8, bg_cmd_tasks=all 9):
//    Across idle, working, and blocked states, badge count is 9, visible live list is 8,
//    overflowCount is 1 ("还有 1 条"), and list row total count matches 9 — while liveRowCmds
//    retains its turnOver/blocked gate.
{
  const hostList8 = Array.from({ length: 8 }, (_, i) => ({
    task: `h${i + 1}`,
    title: `sleep ${100 + i}`,
    desc: `Host bg cmd ${i + 1}`,
    since: 1700001000000 + i * 1000,
    out: `/tmp/h${i + 1}.out`,
  }))
  const all9Ids = Array.from({ length: 9 }, (_, i) => `h${i + 1}`)
  const rawCmds9 = { n: 9, list: hostList8, tasks: all9Ids }
  const herdrTasks8 = rowTasks([], rawCmds9)

  for (const state of ['idle', 'working', 'blocked']) {
    // Both list row and conversation page call resolveAgentBgTasks with rawCmds9.
    const listBg = resolveAgentBgTasks({ herdrTasks: herdrTasks8, rawCmds: rawCmds9, lost: false })
    const convoBg = resolveAgentBgTasks({ herdrTasks: herdrTasks8, rawCmds: rawCmds9, lost: false })
    const summarized = summarizeBgTasks(listBg.tasks, { rawCmds: rawCmds9, lost: false })

    assert.equal(convoBg.count, 9, `${state}: conversation badge count must be 9`)
    assert.equal(convoBg.live.length, 8, `${state}: visible live list must have 8 items`)
    assert.equal(convoBg.overflowCount, 1, `${state}: overflowCount must be 1 ("还有 1 条")`)
    assert.deepEqual(convoBg.overflowTasks, ['h9'], `${state}: overflowTasks must contain h9`)

    assert.equal(listBg.count, 9, `${state}: list bg count must be 9`)
    assert.equal(summarized.count, 9, `${state}: summarizeBgTasks must also report count 9`)
    assert.equal(summarized.overflowCount, 1, `${state}: summarizeBgTasks must report overflowCount 1`)

    // Sidebar/mobile list row count = cliAgents + bgCmds + bgOverflow === 9
    const { cliAgents, bgCmds } = splitRowTasks(listBg.tasks)
    assert.equal(cliAgents.length + bgCmds.length + listBg.overflowCount, 9, `${state}: list row count must equal 9`)

    // liveRowCmds preserves turnOver/blocked gating.
    const cmds = liveRowCmds(listBg.tasks, {
      rawCmds: rawCmds9,
      turnOver: state === 'idle',
      blocked: state === 'blocked',
      lost: false,
    })
    if (state === 'idle') {
      assert.ok(cmds && cmds.n === 9 && cmds.list.length === 8, 'idle: liveRowCmds still returns n=9 with 8 listed')
    } else {
      assert.equal(cmds, undefined, `${state}: liveRowCmds stays undefined`)
    }
  }

  // Overflow deduplication when mixed with bg agents, promoted CLI agents, or ended commands:
  const withNativeAgent = resolveAgentBgTasks({
    herdrTasks: rowTasks([{ id: 'native-a', what: 'Subagent', since: 1700000900000 }], rawCmds9),
    rawCmds: rawCmds9,
  })
  assert.equal(withNativeAgent.live.length, 9, '8 host cmds + 1 native agent live')
  assert.equal(withNativeAgent.overflowCount, 1, '1 truncated cmd still counted')
  assert.equal(withNativeAgent.count, 10, 'total badge count = 10')

  const withPromoted9th = resolveAgentBgTasks({
    herdrTasks: rowTasks(
      [{ id: 'cli-uuid-9', what: 'Codex on h9', since: 1700001009000, agent: 'codex', task: 'h9', cmd: 'codex exec' }],
      rawCmds9,
    ),
    rawCmds: rawCmds9,
  })
  assert.equal(withPromoted9th.live.length, 9, 'promoted h9 appears as CLI agent + 8 plain cmds')
  assert.equal(withPromoted9th.overflowCount, 0, 'promoted h9 must not double-count in overflow')
  assert.equal(withPromoted9th.count, 9)

  const withEnded9th = resolveAgentBgTasks({
    herdrTasks: herdrTasks8,
    endedCmds: [{ id: 'h9', what: 'Host bg cmd 9', status: 'done', code: 0 }],
    rawCmds: rawCmds9,
  })
  assert.equal(withEnded9th.live.length, 8)
  assert.equal(withEnded9th.ended.length, 1)
  assert.equal(withEnded9th.overflowCount, 0, 'ended h9 must not count as live overflow')
  assert.equal(withEnded9th.count, 8)

  // Legacy fallback without rawCmds.tasks still computes n - list.length.
  const legacyNoTasks = resolveAgentBgTasks({
    herdrTasks: herdrTasks8,
    rawCmds: { n: 9, list: hostList8 },
  })
  assert.equal(legacyNoTasks.overflowCount, 1)
  assert.equal(legacyNoTasks.count, 9)
}

// 5. Phone bgSheet state resets when the background task list becomes empty so a
//    subsequent new task does NOT auto-open the sheet or steal focus.
{
  // Step 1: User opens sheet on phone while 2 bg agents are running.
  let bgSheet = true
  let open = shouldKeepBgSheetOpen({ open: bgSheet, active: true, dockable: false, liveCount: 2, endedCount: 0, overflowCount: 0 })
  assert.equal(open, true, 'sheet stays open while tasks are present')

  // Step 2: Both bg agents end with no ended commands -> sheet closes AND clears bgSheet.
  open = shouldKeepBgSheetOpen({ open: bgSheet, active: true, dockable: false, liveCount: 0, endedCount: 0, overflowCount: 0 })
  assert.equal(open, false, 'sheet closes when list becomes empty')
  if (bgSheet && !open) bgSheet = false
  assert.equal(bgSheet, false, 'bgSheet state must be cleared to false on empty list')

  // Step 3: A new background task starts later without user tapping the badge -> must NOT re-open.
  open = shouldKeepBgSheetOpen({ open: bgSheet, active: true, dockable: false, liveCount: 1, endedCount: 0, overflowCount: 0 })
  assert.equal(open, false, 'new task after empty list must not auto-open sheet')

  // Edge cases: overflow-only keeps sheet open; switching to desktop or inactive clears it.
  assert.equal(shouldKeepBgSheetOpen({ open: true, active: true, dockable: false, liveCount: 0, endedCount: 0, overflowCount: 1 }), true)
  assert.equal(shouldKeepBgSheetOpen({ open: true, active: true, dockable: true, liveCount: 2, endedCount: 0, overflowCount: 0 }), false)
  assert.equal(shouldKeepBgSheetOpen({ open: true, active: false, dockable: false, liveCount: 2, endedCount: 0, overflowCount: 0 }), false)
}

// 6. Wiring guards: header status is not replaced by hostCmds, badge uses bgSummary,
//    overflow is independent of hostCmds, bgSheet clears when empty, both zh/en i18n keys exist,
//    and BgTasksList reuses splitIdleChildEntries.
{
  const convoTsx = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const agentsChatTsx = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
  const cardTsx = readFileSync(fileURLToPath(new URL('../src/terminal/sessionCard.tsx', import.meta.url)), 'utf8')
  const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

  assert.equal(
    convoTsx.includes("else if (hostCmds) status ="),
    false,
    'header status text must not be replaced by hostCmds background command count',
  )
  assert.ok(convoTsx.includes('className="convo-bar-bg"'), 'header must render persistent .convo-bar-bg badge')
  assert.ok(convoTsx.includes('bgSummary.count > 0'), 'badge must hide when N === 0')
  assert.ok(convoTsx.includes('const bgOverflowCount = bgSummary.overflowCount'), 'overflow count must come from bgSummary, not turnOver-gated hostCmds')
  assert.ok(convoTsx.includes('shouldKeepBgSheetOpen('), 'Conversation.tsx must guard bgSheet via shouldKeepBgSheetOpen')
  assert.ok(convoTsx.includes('if (bgSheet && !bgSheetOpen) setBgSheet(false)'), 'Conversation.tsx must clear bgSheet when list empties')
  assert.ok(convoTsx.includes('kidsInList.length + cliAgents.length + bgCmds.length + (r.bgOverflow ?? 0)'), 'AgentList row count must include bgOverflow')
  assert.ok(agentsChatTsx.includes('rawCmds: rawCmdsOf('), 'AgentsChat must pass status-independent rawCmdsOf to resolveAgentBgTasks')
  assert.ok(convoTsx.includes('bgSummary.live.length === 1 && bgSummary.ended.length === 0'), 'single-item direct-open preserved')
  assert.ok(cardTsx.includes('export function BgTasksList'), 'shared BgTasksList exported from sessionCard.tsx')
  assert.ok(cardTsx.includes('splitIdleChildEntries'), 'BgTasksList must reuse list ended-command folding rule')
  for (const key of ['convo.bgBadge', 'convo.bgBadgeShow', 'convo.bgBadgeShow1', 'convo.bgListTitle']) {
    const matches = i18nTs.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length ?? 0
    assert.equal(matches, 2, `i18n key ${key} must exist in both zh and en`)
  }
}

console.log('convo-bg-badge: all tests passed')
