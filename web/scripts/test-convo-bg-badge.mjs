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

const { rowTasks, splitRowTasks, mergeAndSortChildren, splitIdleChildEntries, idleFoldLabelKey, buildAgentGroups } = order
const {
  resolveAgentBgTasks,
  summarizeBgTasks,
  parentChildCounts,
  shouldKeepBgSheetOpen,
  shouldShowHeaderBgBadge,
  shouldSuppressHeaderBgStatus,
  shouldShowHeaderBgNote,
  liveRowCmds,
  mergeRowTasks,
  agentStatusMark,
} = side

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

// 3. Ended folding rule in read-only list matches AgentList (IDLE_CHILDREN_KEEP = 0: all normally ended fold).
{
  const { herdrTasks, convoRunning, endedCmds } = makeSharedFixture()
  const bg = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds })
  const sortedEnded = mergeAndSortChildren([], bg.ended)
  const collapsed = splitIdleChildEntries(sortedEnded, false)
  assert.equal(collapsed.visible.length, 0, 'all normally ended commands fold immediately')
  assert.equal(collapsed.foldedCount, 3, 'folds all 3 ended commands')
  assert.equal(
    idleFoldLabelKey(collapsed.foldedCmdCount, collapsed.foldedAgentCount, false),
    'convo.lineage.idleFoldCmds',
  )
  const expanded = splitIdleChildEntries(sortedEnded, true)
  assert.equal(expanded.visible.length, 3, 'expanding reveals all ended commands')
  assert.equal(
    idleFoldLabelKey(expanded.collapsibleCmdCount, expanded.collapsibleAgentCount, true),
    'convo.lineage.idleFoldCmdsLess',
  )
}

// 4. Truncated host-scan overflow (maxCmdsShown=8, bg_cmds=9, bg_cmd_list=8, bg_cmd_tasks=all 9):
//    Counts only visible live items in `tasks` (overflowCount=0, never phantom host overflow)
//    so parent capsules and the conversation header "后台 N" always equal the visible items.
{
  const hostList8 = Array.from({ length: 8 }, (_, i) => ({
    task: `codex-${1000 + i}`,
    title: `sleep ${100 + i}`,
    desc: `Host bg cmd ${i + 1}`,
    since: 1700001000000 + i * 1000,
    out: `/tmp/h${i + 1}.out`,
  }))
  const all9Ids = [...hostList8.map((c) => c.task), 'codex-1008']
  const rawCmds9 = { n: 9, list: hostList8, tasks: all9Ids }
  const herdrTasks8 = rowTasks([], rawCmds9)

  // (a) 9 host-only commands (only 8 in list): idle / working / blocked all show count=8 (matching the 8 visible items), overflow=0.
  for (const state of ['idle', 'working', 'blocked']) {
    const listBg = resolveAgentBgTasks({ herdrTasks: herdrTasks8, rawCmds: rawCmds9, lost: false })
    const convoBg = resolveAgentBgTasks({ herdrTasks: herdrTasks8, rawCmds: rawCmds9, lost: false })
    const summarized = summarizeBgTasks(listBg.tasks, { rawCmds: rawCmds9, lost: false })

    assert.equal(convoBg.count, 8, `${state}: conversation badge count must match the 8 visible live items`)
    assert.equal(convoBg.live.length, 8, `${state}: visible live list must have 8 items`)
    assert.equal(convoBg.overflowCount, 0, `${state}: overflowCount must be 0`)

    assert.equal(listBg.count, 8, `${state}: list bg count must be 8`)
    assert.equal(summarized.count, 8, `${state}: summarizeBgTasks must also report count 8`)
    assert.equal(summarized.overflowCount, 0, `${state}: summarizeBgTasks must report overflowCount 0`)

    // Sidebar/mobile list parent chip count via shared parentChildCounts === 8 (excludes phantom overflow)
    assert.equal(
      parentChildCounts({ tasks: listBg.tasks, bgOverflow: 1 }, []).count,
      8,
      `${state}: list parent chip count must equal visible live items (8)`,
    )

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

  // (b) 9 host commands + 8 log commands with DIFFERENT IDs -> count equals the 8 visible live items, overflow 0.
  const log8DiffIds = Array.from({ length: 8 }, (_, i) => ({
    id: `call_log_${i + 1}`,
    kind: 'cmd',
    what: `Host bg cmd ${i + 1}`,
    cmd: `sleep ${100 + i}`,
    ts: new Date(1700001000000 + i * 1000 + 500).toISOString(),
  }))
  for (const state of ['idle', 'working', 'blocked']) {
    const res = resolveAgentBgTasks({
      herdrTasks: herdrTasks8,
      convoRunning: log8DiffIds,
      rawCmds: rawCmds9,
      lost: false,
    })
    assert.equal(res.live.length, 8, `${state}: 8 log cmds merge cleanly with 8 host cmds`)
    assert.equal(res.overflowCount, 0, `${state}: no phantom overflow`)
    assert.equal(res.count, 8, `${state}: count matches 8 visible live items`)
  }

  // (c) 9 host commands + 9 log commands with DIFFERENT IDs -> all 9 visible via log, count is 9 (NOT 10), overflow 0.
  const log9DiffIds = [
    ...log8DiffIds,
    {
      id: 'call_log_9',
      kind: 'cmd',
      what: 'Host bg cmd 9',
      cmd: 'sleep 108',
      ts: new Date(1700001008500).toISOString(),
    },
  ]
  const res9Diff = resolveAgentBgTasks({
    herdrTasks: herdrTasks8,
    convoRunning: log9DiffIds,
    rawCmds: rawCmds9,
    lost: false,
  })
  assert.equal(res9Diff.live.length, 9, 'all 9 live cmds visible via log')
  assert.equal(res9Diff.overflowCount, 0, 'no false overflow when all 9 cmds are already visible')
  assert.equal(res9Diff.count, 9, '9 host + 9 log (different IDs) must NOT double-count to 10')

  // (d) 8 visible host commands + 1 native background agent -> count is 9 (8 cmds + 1 agent), overflow 0.
  for (const state of ['idle', 'working', 'blocked']) {
    const withNativeAgent = resolveAgentBgTasks({
      herdrTasks: rowTasks([{ id: 'native-a', what: 'Subagent', since: 1700000900000 }], rawCmds9),
      rawCmds: rawCmds9,
      lost: false,
    })
    assert.equal(withNativeAgent.live.length, 9, `${state}: 8 host cmds + 1 native agent live`)
    assert.equal(withNativeAgent.overflowCount, 0, `${state}: overflow excluded`)
    assert.equal(withNativeAgent.count, 9, `${state}: 8 visible host cmds + 1 native agent = 9`)
  }

  // (e) All 9 commands ended per log while stale host snapshot still reports bg_cmds=9 ->
  //     count immediately drops to 0 (no phantom "后台 9" when 0 items are live).
  const all9Ended = Array.from({ length: 9 }, (_, i) => ({
    id: `call_log_${i + 1}`,
    what: `Host bg cmd ${i + 1}`,
    cmd: `sleep ${100 + i}`,
    ts: new Date(1700001000000 + i * 1000 + 500).toISOString(),
    ended_at: new Date(1700001020000 + i * 1000).toISOString(),
    status: 'done',
    code: 0,
  }))
  const staleHostAfterAllEnded = resolveAgentBgTasks({
    herdrTasks: herdrTasks8,
    endedCmds: all9Ended,
    rawCmds: rawCmds9,
    lost: false,
  })
  assert.equal(staleHostAfterAllEnded.live.length, 0, 'all 8 visible host cmds superseded by ended log records')
  assert.equal(staleHostAfterAllEnded.ended.length, 9, 'all 9 ended cmds preserved')
  assert.equal(staleHostAfterAllEnded.count, 0, 'stale host bg_cmds=9 must not produce phantom count when 0 live')
  assert.equal(staleHostAfterAllEnded.overflowCount, 0, 'overflow is 0 when 0 live')

  // (f) Legacy fallback without rawCmds.tasks still counts only the 8 visible items.
  const legacyNoTasks = resolveAgentBgTasks({
    herdrTasks: herdrTasks8,
    rawCmds: { n: 9, list: hostList8 },
  })
  assert.equal(legacyNoTasks.overflowCount, 0)
  assert.equal(legacyNoTasks.count, 8)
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
  assert.match(
    convoTsx,
    /const showBgBadge = shouldShowHeaderBgBadge\(\{\s*bgCount:\s*bgSummary\.count,\s*hasStopNote:\s*!!stop,\s*hasConvo:\s*!!convo\.of,\s*convoStatus:\s*convo\.status,\s*\}\)/,
    'Conversation.tsx must compute showBgBadge via single-source shouldShowHeaderBgBadge',
  )
  assert.ok(convoTsx.includes('{showBgBadge && (() => {'), 'badge JSX must reuse showBgBadge')
  assert.ok(
    convoTsx.includes("else if (barDisplay.primary === 'bg') {\n      if (!showBgBadge) status = t('convo.status.bg')"),
    'header status must omit convo.status.bg when showBgBadge is true',
  )
  assert.ok(
    convoTsx.includes('shouldShowHeaderBgNote({ bgBadgeShown: showBgBadge, barPrimary: barDisplay?.primary, hasBg: barDisplay?.hasBg })'),
    'barBgNote must be gated by shouldShowHeaderBgNote using showBgBadge',
  )
  assert.match(
    convoTsx,
    /shouldSuppressHeaderBgStatus\(\{\s*bgBadgeShown:\s*showBgBadge,\s*barPrimary:\s*barDisplay\?\.primary,\s*failing:\s*convo\.failing,\s*hasStopNote:\s*!!stop,\s*\}\)\s*\)\s*\{\s*return null\s*\}/,
    'Conversation.tsx must return null for .convo-bar-status when shouldSuppressHeaderBgStatus is true so no empty container or dot remains',
  )
  assert.ok(
    convoTsx.includes("(tipRow.bg === 'stale' && tipMark !== 'stale')"),
    'sidebar hover card must not duplicate convo.status.bgStale when header status is already stale',
  )
  assert.ok(convoTsx.includes('const bgOverflowCount = bgSummary.overflowCount'), 'overflow count must come from bgSummary, not turnOver-gated hostCmds')
  assert.ok(convoTsx.includes('shouldKeepBgSheetOpen('), 'Conversation.tsx must guard bgSheet via shouldKeepBgSheetOpen')
  assert.ok(convoTsx.includes('if (bgSheet && !bgSheetOpen) setBgSheet(false)'), 'Conversation.tsx must clear bgSheet when list empties')
  assert.ok(convoTsx.includes('const subCounts = parentChildCounts('), 'AgentList row count must use shared parentChildCounts')
  assert.ok(agentsChatTsx.includes('rawCmds: rawCmdsOf('), 'AgentsChat must pass status-independent rawCmdsOf to resolveAgentBgTasks')
  assert.ok(convoTsx.includes('bgSummary.live.length === 1 && bgSummary.ended.length === 0'), 'single-item direct-open preserved')
  assert.ok(cardTsx.includes('export function BgTasksList'), 'shared BgTasksList exported from sessionCard.tsx')
  assert.ok(cardTsx.includes('splitIdleChildEntries'), 'BgTasksList must reuse list ended-command folding rule')
  for (const key of ['convo.bgBadge', 'convo.bgBadgeShow', 'convo.bgBadgeShow1', 'convo.bgListTitle']) {
    const matches = i18nTs.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))?.length ?? 0
    assert.equal(matches, 2, `i18n key ${key} must exist in both zh and en`)
  }
}

// 7. Header background status & badge deduplication (requirements 1-4):
//    - Single-source visibility condition shouldShowHeaderBgBadge
//    - Badge shown: omit bg status text/dot and omit done/failed barBgNote
//    - Badge hidden (not ready, no convo, count 0, stop): preserve both texts
//    - bgStale ('stale') is never suppressed even when badge is shown
{
  // (1) Single-source badge visibility
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 1, hasStopNote: false, hasConvo: true, convoStatus: 'ready' }), true)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 2, hasStopNote: false, hasConvo: true, convoStatus: 'none' }), true)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 0, hasStopNote: false, hasConvo: true, convoStatus: 'ready' }), false)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 1, hasStopNote: true, hasConvo: true, convoStatus: 'ready' }), false)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 1, hasStopNote: false, hasConvo: false, convoStatus: 'ready' }), false)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 1, hasStopNote: false, hasConvo: true, convoStatus: 'loading' }), false)
  assert.equal(shouldShowHeaderBgBadge({ bgCount: 1, hasStopNote: false, hasConvo: true, convoStatus: 'error' }), false)

  // (2) Badge shown -> suppress bg status and suppress done/failed barBgNote
  assert.equal(
    shouldSuppressHeaderBgStatus({ bgBadgeShown: true, barPrimary: 'bg', failing: false, hasStopNote: false }),
    true,
    'primary=bg must be suppressed when header bg badge is shown',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: true, barPrimary: 'done', hasBg: true }),
    false,
    'done barBgNote must be suppressed when header bg badge is shown',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: true, barPrimary: 'failed', hasBg: true }),
    false,
    'failed barBgNote must be suppressed when header bg badge is shown',
  )

  // (3) Badge hidden (loading/error/no convo/count 0) -> both texts stay visible
  assert.equal(
    shouldSuppressHeaderBgStatus({ bgBadgeShown: false, barPrimary: 'bg', failing: false, hasStopNote: false }),
    false,
    'primary=bg text stays visible when header bg badge is hidden',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: false, barPrimary: 'done', hasBg: true }),
    true,
    'done barBgNote stays visible when header bg badge is hidden',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: false, barPrimary: 'failed', hasBg: true }),
    true,
    'failed barBgNote stays visible when header bg badge is hidden',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: false, barPrimary: 'done', hasBg: false }),
    false,
    'done without bg work shows no barBgNote',
  )
  assert.equal(
    shouldShowHeaderBgNote({ bgBadgeShown: false, barPrimary: 'working', hasBg: true }),
    false,
    'working primary does not append done/failed barBgNote',
  )

  // Failing / stop notes are never suppressed by bg badge
  assert.equal(
    shouldSuppressHeaderBgStatus({ bgBadgeShown: true, barPrimary: 'bg', failing: true, hasStopNote: false }),
    false,
    'failing read notice must not be suppressed',
  )
  assert.equal(
    shouldSuppressHeaderBgStatus({ bgBadgeShown: true, barPrimary: 'bg', failing: false, hasStopNote: true }),
    false,
    'stop note must not be suppressed',
  )

  // (4) bgStale ('stale') and all other non-bg primaries are never suppressed
  for (const primary of ['stale', 'blocked', 'done', 'failed', 'working', 'idle', 'unknown']) {
    assert.equal(
      shouldSuppressHeaderBgStatus({ bgBadgeShown: true, barPrimary: primary, failing: false, hasStopNote: false }),
      false,
      `primary=${primary} must never be suppressed by bg badge`,
    )
  }
}

console.log('convo-bg-badge: all tests passed')
