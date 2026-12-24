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
  conversationRunningItems,
  parentChildCounts,
  shouldKeepBgSheetOpen,
  shouldShowRunningStrip,
  isBgBadgeCoveredByRunningStrip,
  shouldShowHeaderBgBadge,
  shouldSuppressHeaderBgStatus,
  shouldShowHeaderBgNote,
  liveRowCmds,
  mergeRowTasks,
  agentStatusMark,
  countBgWork,
  buildWorkItems,
  reconcileBgSummaryWithRunning,
  countUncoveredLiveBgItems,
  resolveHeaderBgBadge,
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
  assert.ok(convoTsx.includes("'convo-bar-bg' + (isEndedBadge ? ' is-ended' : '')"), 'header must render .convo-bar-bg with .is-ended variant for ended-only badge')
  assert.match(
    convoTsx,
    /const showRunning = shouldShowRunningStrip\(\{\s*termShown,\s*convoStatus:\s*convo\.status,\s*runningCount:\s*runningItems\.length,\s*\}\)/,
    'Conversation.tsx must compute showRunning via single-source shouldShowRunningStrip',
  )
  assert.match(
    convoTsx,
    /const headerBgBadge = resolveHeaderBgBadge\(\{\s*runningStripShown:\s*showRunning,\s*bgSummary,\s*runningItems,\s*hasStopNote:\s*!!stop,\s*hasConvo:\s*!!convo\.of,\s*convoStatus:\s*convo\.status,\s*\}\)/,
    'Conversation.tsx must compute headerBgBadge via single-source resolveHeaderBgBadge',
  )
  assert.ok(convoTsx.includes('{showBgBadge && (() => {'), 'badge JSX must reuse showBgBadge')
  assert.ok(
    convoTsx.includes("else if (barDisplay.primary === 'bg') {\n      if (!showLiveBgBadge && !bgCoveredByRunningStrip) status = t('convo.status.bg')"),
    'header status must omit convo.status.bg when live badge or running strip covers bg work',
  )
  assert.ok(
    convoTsx.includes('shouldShowHeaderBgNote({ bgBadgeShown: showLiveBgBadge, coveredByRunningStrip: bgCoveredByRunningStrip, barPrimary: barDisplay?.primary, hasBg: barDisplay?.hasBg })'),
    'barBgNote must be gated by shouldShowHeaderBgNote using showLiveBgBadge and bgCoveredByRunningStrip',
  )
  assert.match(
    convoTsx,
    /shouldSuppressHeaderBgStatus\(\{\s*bgBadgeShown:\s*showLiveBgBadge,\s*coveredByRunningStrip:\s*bgCoveredByRunningStrip,\s*barPrimary:\s*barDisplay\?\.primary,\s*failing:\s*convo\.failing,\s*hasStopNote:\s*!!stop,\s*\}\)\s*\)\s*\{\s*return null\s*\}/,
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
  for (const key of [
    'convo.bgBadge',
    'convo.bgBadgeShow',
    'convo.bgBadgeShow1',
    'convo.bgBadgeEnded',
    'convo.bgBadgeEndedShow',
    'convo.bgBadgeEndedShow1',
    'convo.bgListTitle',
  ]) {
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
    assert.equal(
      shouldSuppressHeaderBgStatus({ bgBadgeShown: false, coveredByRunningStrip: true, barPrimary: primary, failing: false, hasStopNote: false }),
      false,
      `primary=${primary} must never be suppressed by running strip`,
    )
  }
}

// 8. Round 2: Subagent running strip vs header "后台 N" badge coverage & three-way invariant:
//    - Subagents-only + running strip shown -> badge hidden, header bg text/barBgNote stay hidden (strip is the single display)
//    - Mixed (subagent + cmd) -> badge shown with total count
//    - Commands-only -> badge shown
//    - Subagents + ended inspectable items -> badge shown
//    - Overflow > 0 -> badge shown
//    - Strip not shown (terminal view, session not ready, empty runningItems) -> badge shown (or fallback text if session not ready)
//    - Herdr-only native subagent absent from runningItems -> NOT covered, badge stays shown
{
  // shouldShowRunningStrip single-source checks
  assert.equal(shouldShowRunningStrip({ termShown: false, convoStatus: 'ready', runningCount: 1 }), true)
  assert.equal(shouldShowRunningStrip({ termShown: true, convoStatus: 'ready', runningCount: 1 }), false, 'terminal view hides running strip')
  assert.equal(shouldShowRunningStrip({ termShown: false, convoStatus: 'none', runningCount: 1 }), false, 'convoStatus=none hides running strip')
  assert.equal(shouldShowRunningStrip({ termShown: false, convoStatus: 'loading', runningCount: 1 }), false, 'convoStatus=loading hides running strip')
  assert.equal(shouldShowRunningStrip({ termShown: false, convoStatus: 'ready', runningCount: 0 }), false, 'empty runningItems hides running strip')

  // Helper simulating the exact Conversation.tsx wiring for all three displays
  function evalHeaderAndStrip({ herdrTasks, convoRunning, endedCmds, rawCmds, termShown = false, convoStatus = 'ready', hasConvo = true, hasStopNote = false, failing = false, barPrimary = 'bg', hasBg = true, overflowOverride }) {
    const bg = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds, rawCmds, lost: false })
    const bgSummary = overflowOverride !== undefined ? { ...bg, overflowCount: overflowOverride } : bg
    const runningItems = conversationRunningItems(convoRunning, bgSummary.tasks)
    const showRunning = shouldShowRunningStrip({ termShown, convoStatus, runningCount: runningItems.length })
    const covered = isBgBadgeCoveredByRunningStrip({ runningStripShown: showRunning, bgSummary, runningItems })
    const showBadge = shouldShowHeaderBgBadge({
      bgCount: bgSummary.count,
      hasStopNote,
      hasConvo,
      convoStatus,
      coveredByRunningStrip: covered,
    })
    const suppressBgStatus = shouldSuppressHeaderBgStatus({
      bgBadgeShown: showBadge,
      coveredByRunningStrip: covered,
      barPrimary,
      failing,
      hasStopNote,
    })
    const showBgNote = shouldShowHeaderBgNote({
      bgBadgeShown: showBadge,
      coveredByRunningStrip: covered,
      barPrimary,
      hasBg,
    })
    return { bgSummary, runningItems, showRunning, covered, showBadge, suppressBgStatus, showBgNote }
  }

  // (a) Subagents only (CLI + native) while strip is shown -> covered=true, badge hidden, bg text/note suppressed
  {
    const herdrTasks = rowTasks([
      { id: 'codex-1', what: 'Review PR', since: 1700000100000, agent: 'codex' },
    ])
    const convoRunning = [
      { id: 'native-1', kind: 'agent', what: 'Explore codebase', ts: new Date(1700000120000).toISOString() },
    ]
    const r = evalHeaderAndStrip({ herdrTasks, convoRunning, barPrimary: 'bg' })
    assert.equal(r.bgSummary.count, 2)
    assert.equal(r.showRunning, true)
    assert.equal(r.covered, true, 'subagents-only with visible strip must be covered')
    assert.equal(r.showBadge, false, 'header badge must hide when subagent strip covers everything')
    assert.equal(r.suppressBgStatus, true, 'header bg text stays hidden while strip expresses background work')

    const rDone = evalHeaderAndStrip({ herdrTasks, convoRunning, barPrimary: 'done', hasBg: true })
    assert.equal(rDone.showBadge, false, 'done + subagents-only hides header badge')
    assert.equal(rDone.showBgNote, false, 'done + subagents-only suppresses barBgNote while strip is shown')
  }

  // (b) Subagents + background command (mixed) -> covered=false, badge shown with total count
  {
    const herdrTasks = rowTasks(
      [{ id: 'codex-1', what: 'Review PR', since: 1700000100000, agent: 'codex' }],
      { n: 1, list: [{ task: 'cmd-1', title: 'pnpm test', desc: 'Run tests', since: 1700000200000 }] },
    )
    const r = evalHeaderAndStrip({ herdrTasks, barPrimary: 'bg' })
    assert.equal(r.bgSummary.count, 2)
    assert.equal(r.showRunning, true)
    assert.equal(r.covered, false, 'mixed subagent + background command must NOT be marked covered')
    assert.equal(r.showBadge, true, 'header badge must remain shown for mixed work')
    assert.equal(r.suppressBgStatus, true, 'header bg text suppressed because badge is shown')

    // When the command IS in convoRunning (so RunningWork displays both),
    // both live items are covered by the running strip so the header badge hides.
    const rLogCmd = evalHeaderAndStrip({
      herdrTasks,
      convoRunning: [{ id: 'cmd-1', kind: 'cmd', what: 'Run tests', cmd: 'pnpm test', ts: new Date(1700000200000).toISOString() }],
      barPrimary: 'bg',
    })
    assert.equal(rLogCmd.covered, true, 'mixed log cmd + subagent both in strip must be marked covered')
    assert.equal(rLogCmd.showBadge, false, 'header badge must hide when both subagent and log cmd are in strip')
    assert.equal(rLogCmd.suppressBgStatus, true, 'header bg text must stay suppressed while strip covers both')
  }

  // (c) Commands only: host-only (absent from strip) keeps badge; log-tracked (in strip) hides badge
  {
    const herdrTasks = rowTasks([], { n: 1, list: [{ task: 'cmd-only', title: 'npm run watch', since: 1700000200000 }] })
    const rHost = evalHeaderAndStrip({ herdrTasks, barPrimary: 'bg' })
    assert.equal(rHost.bgSummary.count, 1)
    assert.equal(rHost.covered, false, 'host cmd-only (not in strip) must NOT be covered')
    assert.equal(rHost.showBadge, true, 'header badge stays visible for host cmd-only')

    const rLog = evalHeaderAndStrip({
      convoRunning: [{ id: 'cmd-log', kind: 'cmd', what: 'Watch build', cmd: 'vite build --watch' }],
      barPrimary: 'bg',
    })
    assert.equal(rLog.bgSummary.count, 1)
    assert.equal(rLog.showRunning, true)
    assert.equal(rLog.covered, true, 'log cmd-only already in visible strip must be covered')
    assert.equal(rLog.showBadge, false, 'header badge must hide when sole log cmd is in visible strip')
    assert.equal(rLog.suppressBgStatus, true, 'header bg text must stay suppressed while strip shows the cmd')
  }

  // (d) Subagents + ended inspectable items -> covered=false, badge shown
  {
    const herdrTasks = rowTasks([{ id: 'codex-1', what: 'Review PR', since: 1700000100000, agent: 'codex' }])
    const endedCmds = [
      { id: 'e1', what: 'Build frontend', cmd: 'pnpm build', ts: new Date(1700000010000).toISOString(), ended_at: new Date(1700000020000).toISOString(), status: 'done', code: 0 },
    ]
    const r = evalHeaderAndStrip({ herdrTasks, endedCmds, barPrimary: 'bg' })
    assert.equal(r.bgSummary.count, 1)
    assert.equal(r.bgSummary.ended.length, 1)
    assert.equal(r.showRunning, true)
    assert.equal(r.covered, false, 'ended inspectable items are not in running strip -> not covered')
    assert.equal(r.showBadge, true, 'header badge stays visible when ended inspectable items exist')
  }

  // (e) Overflow count > 0 -> covered=false, badge shown
  {
    const herdrTasks = rowTasks([{ id: 'codex-1', what: 'Review PR', since: 1700000100000, agent: 'codex' }])
    const r = evalHeaderAndStrip({ herdrTasks, overflowOverride: 1, barPrimary: 'bg' })
    assert.equal(r.covered, false, 'overflow items are not in running strip -> not covered')
    assert.equal(r.showBadge, true, 'header badge stays visible when overflowCount > 0')
  }

  // (f) Strip NOT shown (terminal view, convoStatus=none, convoStatus=loading)
  {
    const herdrTasks = rowTasks([{ id: 'codex-1', what: 'Review PR', since: 1700000100000, agent: 'codex' }])

    // Terminal view: strip hidden -> badge appears, bg text stays hidden
    const rTerm = evalHeaderAndStrip({ herdrTasks, termShown: true, convoStatus: 'ready', barPrimary: 'bg' })
    assert.equal(rTerm.showRunning, false)
    assert.equal(rTerm.covered, false)
    assert.equal(rTerm.showBadge, true, 'terminal view hides strip -> header badge must appear')
    assert.equal(rTerm.suppressBgStatus, true, 'terminal view with badge suppresses duplicate bg status text')

    // convoStatus='none': strip hidden -> badge appears
    const rNone = evalHeaderAndStrip({ herdrTasks, termShown: false, convoStatus: 'none', barPrimary: 'bg' })
    assert.equal(rNone.showRunning, false)
    assert.equal(rNone.covered, false)
    assert.equal(rNone.showBadge, true, 'convoStatus=none hides strip -> header badge must appear')

    // convoStatus='loading': strip hidden AND badge hidden -> fallback bg text and barBgNote MUST appear!
    const rLoading = evalHeaderAndStrip({ herdrTasks, termShown: false, convoStatus: 'loading', barPrimary: 'bg' })
    assert.equal(rLoading.showRunning, false)
    assert.equal(rLoading.covered, false)
    assert.equal(rLoading.showBadge, false)
    assert.equal(rLoading.suppressBgStatus, false, 'when neither strip nor badge is shown, header bg text must be visible')

    const rLoadingDone = evalHeaderAndStrip({ herdrTasks, termShown: false, convoStatus: 'loading', barPrimary: 'done', hasBg: true })
    assert.equal(rLoadingDone.showBadge, false)
    assert.equal(rLoadingDone.showBgNote, true, 'when neither strip nor badge is shown, done barBgNote must be visible')
  }

  // (g) Scrolled-out native subagent present in herdr tasks (absent from convo.running)
  //     IS surfaced in conversationRunningItems so the running strip covers it and hides
  //     the redundant header badge; partial coverage (e.g. a host-only command absent from
  //     runningItems) still keeps the header badge visible.
  {
    const herdrTasks = rowTasks([{ id: 'native-herdr-only', what: 'Native subagent', since: 1700000100000 }])
    const r = evalHeaderAndStrip({ herdrTasks, convoRunning: [], barPrimary: 'bg' })
    assert.equal(r.bgSummary.count, 1)
    assert.equal(r.runningItems.length, 1)
    assert.equal(r.runningItems[0].id, 'native-herdr-only')
    assert.equal(r.showRunning, true)
    assert.equal(r.covered, true)
    assert.equal(r.showBadge, false, 'scrolled-out native subagent surfaced in runningItems must not duplicate in header badge')

    // Partial coverage: 1 CLI subagent in strip + 1 host-only plain cmd NOT in strip -> NOT covered!
    const herdrPartial = rowTasks(
      [{ id: 'codex-1', what: 'CLI subagent', since: 1700000100000, agent: 'codex' }],
      { n: 1, list: [{ task: 'host-cmd-only', title: 'sleep 99', since: 1700000110000 }] },
    )
    const rPartial = evalHeaderAndStrip({ herdrTasks: herdrPartial, convoRunning: [], barPrimary: 'bg' })
    assert.equal(rPartial.bgSummary.count, 2)
    assert.equal(rPartial.runningItems.length, 1)
    assert.equal(rPartial.showRunning, true)
    assert.equal(rPartial.covered, false, 'partial strip coverage must NOT hide header badge')
    assert.equal(rPartial.showBadge, true, 'header badge must stay visible when any live background item is missing from strip')
  }
}

// 9. Promoted CLI subagents (Codex, Claude Code, Devin, OpenCode, Antigravity):
//    Single-source coverage & deduplication across header badge, running strip,
//    reconcileBgSummaryWithRunning, summarizeBgTasks, parentChildCounts,
//    splitRowTasks, countBgWork, and buildWorkItems.
{
  const nowMs = Date.now()
  const startedMs = nowMs - 7 * 60 * 1000 - 15 * 1000
  const startedIso = new Date(startedMs).toISOString()
  const clis = [
    { cli: 'agy', sid: '11111111-2222-4333-8444-555555555501', cmd: 'agy --conversation 11111111-2222-4333-8444-555555555501 -p "Resume Neon with round-5"' },
    { cli: 'codex', sid: '22222222-3333-4444-8555-666666666602', cmd: 'codex exec "Review authentication PR"' },
    { cli: 'claude', sid: '33333333-4444-4555-8666-777777777703', cmd: 'claude -p "Audit database migrations"' },
    { cli: 'devin', sid: '44444444-5555-4666-8777-888888888804', cmd: 'devin -p "Investigate flaky CI job"' },
    { cli: 'opencode', sid: '55555555-6666-4777-8888-999999999905', cmd: 'opencode run "Refactor parser helpers"' },
  ]

  for (const { cli, sid, cmd } of clis) {
    const taskId = `b-${cli}-1`
    // Realistic server-shaped herdr bg_cmd_list before CLI promotion
    const staleBgTasks = summarizeBgTasks(
      rowTasks([], {
        n: 1,
        list: [{ task: taskId, title: cmd, desc: `Resume ${cli} subagent task`, since: startedMs, out: `/tmp/${taskId}.output` }],
      }),
    )
    // Realistic agent.tasks after CLI promotion (subagent UUID id + original cmd task ID)
    const promotedAgentTasks = rowTasks([
      { id: sid, what: `Resume ${cli} subagent task`, since: startedMs, agent: cli, task: taskId, cmd },
    ])
    // Conversation log still had raw cmd, upgraded by conversationRunningItems via promotedAgentTasks
    const runningItems = conversationRunningItems(
      [{ id: taskId, kind: 'cmd', what: `Resume ${cli} subagent task`, cmd, ts: startedIso, out: `/tmp/${taskId}.output` }],
      promotedAgentTasks,
    )
    assert.equal(runningItems.length, 1, `${cli}: runningItems must have 1 upgraded item`)
    assert.equal(runningItems[0].kind, 'agent', `${cli}: runningItems[0] must be upgraded to kind=agent`)
    assert.equal(runningItems[0].id, sid, `${cli}: runningItems[0] id must be CLI session id`)
    assert.equal(runningItems[0].task, taskId, `${cli}: runningItems[0] must retain original cmd task id`)

    // (a) Direct coverage check even when bgSummary.live still carries the unpromoted cmd entry
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: staleBgTasks, runningItems }),
      true,
      `${cli}: bgSummary.live cmd promoted to runningItems CLI subagent must be covered (hide header badge)`,
    )

    // (b) Direct coverage check when bgSummary.live carries an agent keyed by original task id
    const taskIdKeyedSummary = {
      ...staleBgTasks,
      live: [{ kind: 'agent', id: taskId, name: `Resume ${cli} subagent task`, agent: cli, since: startedMs, live: true }],
    }
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: taskIdKeyedSummary, runningItems }),
      true,
      `${cli}: bgSummary.live agent keyed by original task ID must match runningItems promoted CLI`,
    )

    // (c) reconcileBgSummaryWithRunning upgrades staleBgTasks to the promoted CLI subagent
    assert.equal(typeof reconcileBgSummaryWithRunning, 'function', 'reconcileBgSummaryWithRunning must be exported')
    const reconciled = reconcileBgSummaryWithRunning(staleBgTasks, runningItems)
    assert.equal(reconciled.count, 1, `${cli}: reconciled count must remain 1`)
    assert.equal(reconciled.live.length, 1, `${cli}: reconciled live must have 1 item`)
    assert.equal(reconciled.live[0].kind, 'agent', `${cli}: reconciled item must be upgraded to kind=agent`)
    assert.equal(reconciled.live[0].id, sid, `${cli}: reconciled item id must be CLI session id`)
    assert.equal(reconciled.live[0].agent, cli, `${cli}: reconciled item agent must preserve CLI kind`)
    assert.equal(reconciled.live[0].task, taskId, `${cli}: reconciled item task must preserve original cmd task id`)

    // (d) Mixed with an ordinary plain background command -> NOT covered, badge count = 2 (no double count)
    const mixedStaleBg = summarizeBgTasks(
      rowTasks([], {
        n: 2,
        list: [
          { task: taskId, title: cmd, desc: `Resume ${cli} subagent task`, since: startedMs },
          { task: 'b-plain', title: 'pnpm run dev', desc: 'Watch dev server', since: startedMs + 1000 },
        ],
      }),
    )
    const mixedRunning = conversationRunningItems(
      [
        { id: taskId, kind: 'cmd', what: `Resume ${cli} subagent task`, cmd, ts: startedIso },
        { id: 'b-plain', kind: 'cmd', what: 'Watch dev server', cmd: 'pnpm run dev', ts: new Date(startedMs + 1000).toISOString() },
      ],
      promotedAgentTasks,
    )
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: mixedStaleBg, runningItems: mixedRunning }),
      true,
      `${cli}: mixed promoted CLI + plain cmd both in runningItems must hide header badge`,
    )
    // If plain cmd is host-only (not in runningItems), mixed work MUST keep badge visible
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: mixedStaleBg, runningItems }),
      false,
      `${cli}: host-only plain cmd alongside promoted CLI must NOT hide header badge`,
    )
    const mixedReconciled = reconcileBgSummaryWithRunning(mixedStaleBg, mixedRunning)
    assert.equal(mixedReconciled.count, 2, `${cli}: mixed reconciled count must be 2`)
    assert.deepEqual(
      mixedReconciled.live.map((x) => `${x.kind}:${x.id}`),
      [`agent:${sid}`, 'cmd:b-plain'],
      `${cli}: mixed reconciled live must upgrade promoted cmd and keep plain cmd`,
    )

    // (e) Overflow or ended inspectable items MUST still show header badge
    assert.equal(
      isBgBadgeCoveredByRunningStrip({
        runningStripShown: true,
        bgSummary: { ...staleBgTasks, overflowCount: 1 },
        runningItems,
      }),
      false,
      `${cli}: overflowCount > 0 must keep header badge visible`,
    )
    assert.equal(
      isBgBadgeCoveredByRunningStrip({
        runningStripShown: true,
        bgSummary: {
          ...staleBgTasks,
          ended: [{ kind: 'cmd', id: 'b-ended', name: 'Confirm run started', since: startedMs - 60_000, endedAt: startedMs - 30_000, status: 'done', code: 0, live: false }],
        },
        runningItems,
      }),
      false,
      `${cli}: ended inspectable items must keep header badge visible`,
    )
  }

  // Anti-relaxation: equal count (1 vs 1) with DIFFERENT IDs must NEVER hide header badge!
  {
    const plainOnlyBg = summarizeBgTasks(
      rowTasks([], { n: 1, list: [{ task: 'b-unrelated', title: 'sleep 300', since: startedMs }] }),
    )
    const unrelatedNativeRunning = [{ id: 'native-sub-1', kind: 'agent', what: 'Explore codebase', ts: startedIso }]
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: plainOnlyBg, runningItems: unrelatedNativeRunning }),
      false,
      'equal count (1 plain cmd vs 1 unrelated native subagent) must NEVER hide header badge',
    )
    const unrelatedCliRunning = [
      { id: '99999999-aaaa-4bbb-8ccc-dddddddddddd', kind: 'agent', agent: 'agy', task: 'b-other', what: 'Other CLI', ts: startedIso },
    ]
    assert.equal(
      isBgBadgeCoveredByRunningStrip({ runningStripShown: true, bgSummary: plainOnlyBg, runningItems: unrelatedCliRunning }),
      false,
      'equal count (1 plain cmd b-unrelated vs 1 CLI promoted from b-other) must NEVER hide header badge',
    )
  }

  // Cross-surface deduplication when both promoted CLI and its original cmd appear together:
  // summarizeBgTasks, parentChildCounts (sidebar fold chip), splitRowTasks (sidebar child rows),
  // countBgWork (header status suffix / sidebar / tab / palette), buildWorkItems (panel stepper),
  // and reconcileBgSummaryWithRunning (SessionCard / phone bgSheet).
  {
    const dupTasks = [
      { kind: 'agent', id: '11111111-2222-4333-8444-555555555501', name: 'Resume Neon', agent: 'agy', task: 'b1', since: startedMs, live: true },
      { kind: 'cmd', id: 'b1', name: 'Resume Neon', cmd: 'agy -p resume', since: startedMs, live: true },
      { kind: 'cmd', id: 'b2', name: 'Watch tests', cmd: 'pnpm test --watch', since: startedMs + 1000, live: true },
    ]
    const sum = summarizeBgTasks(dupTasks)
    assert.equal(sum.count, 2, 'summarizeBgTasks must drop live cmd superseded by promoted CLI')
    assert.deepEqual(sum.live.map((x) => `${x.kind}:${x.id}`), ['agent:11111111-2222-4333-8444-555555555501', 'cmd:b2'])

    const pCounts = parentChildCounts({ tasks: dupTasks }, [])
    assert.equal(pCounts.count, 2, 'parentChildCounts must not double-count promoted CLI command')
    assert.equal(pCounts.runningCliCount, 1)
    assert.equal(pCounts.runningCmdCount, 1)

    const split = splitRowTasks(dupTasks)
    assert.equal(split.cliAgents.length, 1, 'splitRowTasks keeps promoted CLI')
    assert.deepEqual(split.bgCmds.map((x) => x.id), ['b2'], 'splitRowTasks drops live cmd superseded by promoted CLI')

    assert.deepEqual(
      countBgWork({
        tasks: dupTasks,
        cmds: { n: 2, list: [{ task: 'b1', title: 'agy -p resume' }, { task: 'b2', title: 'pnpm test --watch' }] },
      }),
      { agents: 1, cmds: 1, total: 2 },
      'countBgWork must not double-count promoted CLI task in tasks or cmds.list',
    )
    assert.deepEqual(
      countBgWork({
        tasks: [dupTasks[0]],
        cmds: { n: 1, list: [{ task: 'b1', title: 'agy -p resume' }] },
      }),
      { agents: 1, cmds: 0, total: 1 },
      'countBgWork must yield 1 agent and 0 cmds when sole host cmd was promoted',
    )

    const work = buildWorkItems(
      [{ id: '11111111-2222-4333-8444-555555555501', kind: 'agent', agent: 'agy', task: 'b1', what: 'Resume Neon', ts: startedIso }],
      { n: 2, list: [{ task: 'b1', title: 'agy -p resume' }, { task: 'b2', title: 'pnpm test --watch' }] },
    )
    assert.deepEqual(
      work.map((x) => `${x.kind}:${x.id}`),
      ['agent:11111111-2222-4333-8444-555555555501', 'cmd:b2'],
      'buildWorkItems must not duplicate promoted CLI command in panel prev/next stepper',
    )

    const prebuiltDupSummary = { tasks: dupTasks, live: dupTasks, ended: [], overflowCount: 0, count: 3 }
    const dedupedSummary = reconcileBgSummaryWithRunning(prebuiltDupSummary, [
      { id: '11111111-2222-4333-8444-555555555501', kind: 'agent', agent: 'agy', task: 'b1', what: 'Resume Neon', ts: startedIso },
    ])
    assert.equal(dedupedSummary.count, 2, 'reconcileBgSummaryWithRunning must deduplicate prebuilt bgSummary containing both CLI and its raw cmd')
    assert.deepEqual(dedupedSummary.live.map((x) => `${x.kind}:${x.id}`), ['agent:11111111-2222-4333-8444-555555555501', 'cmd:b2'])
  }
}

// 10. Round 2 header badge rules (uncovered-only live count + ended-only mode):
//     Rule 1: Live items count ONLY items NOT covered by the running strip (all live uncovered when strip hidden).
//     Rule 2: When all live items are covered by the running strip (or 0 live) and ended items exist -> mode='ended', count=ended.length (no live dot, distinct copy/style).
//     Rule 3: When BOTH uncovered live items AND ended items exist -> mode='live', count=uncoveredLiveCount (ended not added to number).
//     Rule 4: When neither uncovered live nor ended items remain -> mode='none', count=0 (badge hidden).
{
  assert.equal(typeof countUncoveredLiveBgItems, 'function', 'countUncoveredLiveBgItems must be exported')
  assert.equal(typeof resolveHeaderBgBadge, 'function', 'resolveHeaderBgBadge must be exported')

  const nowMs = Date.now()
  const startedMs = nowMs - 5 * 60 * 1000
  const startedIso = new Date(startedMs).toISOString()
  const ended3 = [1, 2, 3].map((i) => ({
    id: `e-${i}`,
    what: `Finished command ${i}`,
    cmd: `check-${i}.sh`,
    ts: new Date(startedMs - i * 60_000).toISOString(),
    ended_at: new Date(startedMs - i * 60_000 + 5_000).toISOString(),
    status: 'done',
    code: 0,
  }))
  const clis = [
    { cli: 'agy', sid: '11111111-2222-4333-8444-555555555501' },
    { cli: 'codex', sid: '22222222-3333-4444-8555-666666666602' },
    { cli: 'claude', sid: '33333333-4444-4555-8666-777777777703' },
    { cli: 'devin', sid: '44444444-5555-4666-8777-888888888804' },
    { cli: 'opencode', sid: '55555555-6666-4777-8888-999999999905' },
  ]

  function evalRound2({
    herdrTasks,
    convoRunning,
    endedCmds,
    termShown = false,
    convoStatus = 'ready',
    hasConvo = true,
    hasStopNote = false,
    failing = false,
    barPrimary = 'bg',
    hasBg = true,
    overflowOverride,
  }) {
    const rawBg = resolveAgentBgTasks({ herdrTasks, convoRunning, endedCmds, lost: false })
    const rawWithOverflow = overflowOverride !== undefined ? { ...rawBg, overflowCount: overflowOverride } : rawBg
    const runningItems = conversationRunningItems(convoRunning, rawWithOverflow.tasks)
    const bgSummary = reconcileBgSummaryWithRunning(rawWithOverflow, runningItems)
    const showRunning = shouldShowRunningStrip({ termShown, convoStatus, runningCount: runningItems.length })
    const badge = resolveHeaderBgBadge({
      runningStripShown: showRunning,
      bgSummary,
      runningItems,
      hasStopNote,
      hasConvo,
      convoStatus,
    })
    const showLiveBgBadge = badge.mode === 'live'
    const suppressBgStatus = shouldSuppressHeaderBgStatus({
      bgBadgeShown: showLiveBgBadge,
      coveredByRunningStrip: badge.allLiveCoveredByStrip,
      barPrimary,
      failing,
      hasStopNote,
    })
    const showBgNote = shouldShowHeaderBgNote({
      bgBadgeShown: showLiveBgBadge,
      coveredByRunningStrip: badge.allLiveCoveredByStrip,
      barPrimary,
      hasBg,
    })
    return { bgSummary, runningItems, showRunning, badge, suppressBgStatus, showBgNote }
  }

  for (const { cli, sid } of clis) {
    const taskId = `b-${cli}-r2`
    const herdrCliOnly = rowTasks([{ id: sid, what: `Run ${cli}`, since: startedMs, agent: cli, task: taskId, cmd: `${cli} -p work` }])

    // Rule 4: 1 promoted CLI covered by running strip, 0 ended -> mode='none' (hidden)
    {
      const r = evalRound2({ herdrTasks: herdrCliOnly, convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }] })
      assert.equal(r.badge.mode, 'none', `${cli}: Rule 4 sole covered CLI must hide badge`)
      assert.equal(r.badge.count, 0)
      assert.equal(r.badge.allLiveCoveredByStrip, true)
      assert.equal(r.suppressBgStatus, true, `${cli}: header bg status suppressed while strip covers live work`)
    }

    // Rule 2 (EXACT screenshot scenario): 1 promoted CLI covered by strip + 3 ended commands -> mode='ended', count=3
    {
      const r = evalRound2({
        herdrTasks: herdrCliOnly,
        convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }],
        endedCmds: ended3,
        barPrimary: 'bg',
      })
      assert.equal(r.showRunning, true)
      assert.equal(r.badge.mode, 'ended', `${cli}: Rule 2 all live covered + 3 ended -> mode='ended' (NOT live '后台 1')`)
      assert.equal(r.badge.count, 3, `${cli}: Rule 2 ended badge count must equal ended.length (3)`)
      assert.equal(r.badge.uncoveredLiveCount, 0)
      assert.equal(r.badge.allLiveCoveredByStrip, true)
      assert.equal(r.suppressBgStatus, true, `${cli}: header bg status must NOT repeat while strip covers live work`)

      // Done header must NOT show redundant "· 1 subagent running" while strip covers it
      const rDone = evalRound2({
        herdrTasks: herdrCliOnly,
        convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }],
        endedCmds: ended3,
        barPrimary: 'done',
        hasBg: true,
      })
      assert.equal(rDone.badge.mode, 'ended')
      assert.equal(rDone.badge.count, 3)
      assert.equal(rDone.showBgNote, false, `${cli}: done barBgNote suppressed because strip already covers live CLI`)
    }

    // Rule 1 + Rule 3: 1 promoted CLI (covered) + 1 plain cmd (uncovered) + 3 ended -> mode='live', count=1 (NOT 2, NOT 4!)
    {
      const herdrMixed = rowTasks(
        [{ id: sid, what: `Run ${cli}`, since: startedMs, agent: cli, task: taskId, cmd: `${cli} -p work` }],
        { n: 1, list: [{ task: 'b-plain', title: 'pnpm watch', desc: 'Watch build', since: startedMs + 5_000 }] },
      )
      // Host-only plain cmd + ended
      const rHost = evalRound2({
        herdrTasks: herdrMixed,
        convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }],
        endedCmds: ended3,
      })
      assert.equal(rHost.badge.mode, 'live', `${cli}: Rule 3 uncovered live cmd + ended -> mode='live'`)
      assert.equal(rHost.badge.count, 1, `${cli}: Rule 1+3 counts ONLY uncovered plain cmd (1), excluding covered CLI and ended cmds`)
      assert.equal(rHost.badge.endedCount, 3)
      assert.equal(rHost.bgSummary.count, 2, `${cli}: bgSummary still preserves full live count (2) for sidebar/SessionCard/sheet`)

      // Log-tracked plain cmd alongside promoted CLI -> BOTH are in runningItems, so only ended badge remains!
      const rLog = evalRound2({
        herdrTasks: herdrMixed,
        convoRunning: [
          { id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso },
          { id: 'b-plain', kind: 'cmd', what: 'Watch build', cmd: 'pnpm watch', ts: startedIso },
        ],
        endedCmds: ended3,
      })
      assert.equal(rLog.badge.mode, 'ended', `${cli}: mixed promoted CLI + log plain cmd both in strip -> only ended badge remains`)
      assert.equal(rLog.badge.count, 3, `${cli}: ended badge counts ended cmds (3), not covered live items`)
      assert.equal(rLog.badge.uncoveredLiveCount, 0)
      assert.equal(rLog.badge.allLiveCoveredByStrip, true)
      assert.equal(rLog.suppressBgStatus, true, `${cli}: header bg status suppressed when strip covers all live items`)
      assert.equal(rLog.badge.endedCount, 3)
    }

    // Rule 1 (overflow): 1 promoted CLI (covered) + overflow=2 -> mode='live', count=2 (only uncovered overflow)
    {
      const rOv = evalRound2({
        herdrTasks: herdrCliOnly,
        convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }],
        overflowOverride: 2,
      })
      assert.equal(rOv.badge.mode, 'live', `${cli}: overflow keeps live badge visible`)
      assert.equal(rOv.badge.count, 2, `${cli}: live badge counts only uncovered overflow (2)`)
    }

    // Rule 1 (running strip hidden: terminal view or convoStatus='none'): ALL live count as uncovered!
    {
      const rTerm = evalRound2({
        herdrTasks: herdrCliOnly,
        convoRunning: [{ id: taskId, kind: 'cmd', what: `Run ${cli}`, ts: startedIso }],
        endedCmds: ended3,
        termShown: true,
      })
      assert.equal(rTerm.showRunning, false)
      assert.equal(rTerm.badge.mode, 'live', `${cli}: terminal view hides strip -> all live count as uncovered`)
      assert.equal(rTerm.badge.count, 1)
      assert.equal(rTerm.badge.allLiveCoveredByStrip, false)
    }
  }

  // Rule 2 (0 live + 3 ended): mode='ended', count=3
  {
    const rEndedOnly = evalRound2({ endedCmds: ended3, barPrimary: 'idle', hasBg: false })
    assert.equal(rEndedOnly.showRunning, false)
    assert.equal(rEndedOnly.badge.mode, 'ended', '0 live + 3 ended -> mode=ended')
    assert.equal(rEndedOnly.badge.count, 3)
    assert.equal(rEndedOnly.badge.allLiveCoveredByStrip, false)
  }

  // Rule 4 (0 live + 0 ended): mode='none', count=0
  {
    const rEmpty = evalRound2({ barPrimary: 'idle', hasBg: false })
    assert.equal(rEmpty.badge.mode, 'none', '0 live + 0 ended -> hidden')
    assert.equal(rEmpty.badge.count, 0)
  }

  // Scrolled-out native subagent with CLI subagent -> both covered by strip (badge hidden);
  // partial coverage when a live host-only command is NOT in strip -> live count=1.
  {
    const herdrBothSubs = rowTasks([
      { id: '22222222-3333-4444-8555-666666666602', what: 'Codex CLI', since: startedMs, agent: 'codex', task: 'b-codex' },
      { id: 'native-herdr-only', what: 'Native subagent', since: startedMs + 1000 },
    ])
    const rBothSubs = evalRound2({ herdrTasks: herdrBothSubs, convoRunning: [] })
    assert.equal(rBothSubs.badge.mode, 'none', 'scrolled-out native subagent and CLI subagent are both covered by running strip')
    assert.equal(rBothSubs.badge.count, 0)

    const herdrPartial = rowTasks(
      [{ id: '22222222-3333-4444-8555-666666666602', what: 'Codex CLI', since: startedMs, agent: 'codex', task: 'b-codex' }],
      { n: 1, list: [{ task: 'host-cmd-only', title: 'sleep 99', since: startedMs + 1000 }] },
    )
    const rPartial = evalRound2({ herdrTasks: herdrPartial, convoRunning: [] })
    assert.equal(rPartial.badge.mode, 'live')
    assert.equal(rPartial.badge.count, 1, 'only the 1 uncovered host-only command is counted in header badge')
  }

  // Loading / stop / no-convo gates hide badge even when ended or live exist
  {
    const rLoading = evalRound2({ endedCmds: ended3, convoStatus: 'loading', barPrimary: 'idle', hasBg: false })
    assert.equal(rLoading.badge.mode, 'none', 'convoStatus=loading hides ended badge')
    const rStop = evalRound2({ endedCmds: ended3, hasStopNote: true, barPrimary: 'idle', hasBg: false })
    assert.equal(rStop.badge.mode, 'none', 'hasStopNote hides ended badge')
    const rNoConvo = evalRound2({ endedCmds: ended3, hasConvo: false, barPrimary: 'idle', hasBg: false })
    assert.equal(rNoConvo.badge.mode, 'none', 'hasConvo=false hides ended badge')
  }
}

// 11. Single-surface display matrix (each live background item appears in EXACTLY ONE
//     surface across: running strip, header live badge, and header fallback status text):
//     subagent only / cmd only / both / promoted cmd / synthetic host ID / overflow / ended / strip hidden
{
  const nowMs = Date.now()
  const startedMs = nowMs - 120_000
  const startedIso = new Date(startedMs).toISOString()
  const ended2 = [
    { id: 'end-1', what: 'Build', cmd: 'pnpm build', ts: new Date(startedMs - 60_000).toISOString(), ended_at: new Date(startedMs - 30_000).toISOString(), status: 'done', code: 0 },
    { id: 'end-2', what: 'Lint', cmd: 'make lint', ts: new Date(startedMs - 25_000).toISOString(), ended_at: new Date(startedMs - 10_000).toISOString(), status: 'done', code: 0 },
  ]

  function evalMatrix({
    bgSummary,
    runningItems,
    termShown = false,
    convoStatus = 'ready',
    hasConvo = true,
    hasStopNote = false,
    failing = false,
    barPrimary = 'bg',
    hasBg = true,
  }) {
    const showRunning = shouldShowRunningStrip({ termShown, convoStatus, runningCount: runningItems.length })
    const badge = resolveHeaderBgBadge({
      runningStripShown: showRunning,
      bgSummary,
      runningItems,
      hasStopNote,
      hasConvo,
      convoStatus,
    })
    const showLiveBadge = badge.mode === 'live'
    const suppressStatus = shouldSuppressHeaderBgStatus({
      bgBadgeShown: showLiveBadge,
      coveredByRunningStrip: badge.allLiveCoveredByStrip,
      barPrimary,
      failing,
      hasStopNote,
    })
    const showBgNote = shouldShowHeaderBgNote({
      bgBadgeShown: showLiveBadge,
      coveredByRunningStrip: badge.allLiveCoveredByStrip,
      barPrimary: 'done',
      hasBg,
    })
    const statusTextShown = !suppressStatus && barPrimary === 'bg' && !failing && !hasStopNote
    const stripCount = showRunning ? runningItems.length : 0
    const badgeLiveCount = showLiveBadge ? badge.count : 0
    return { showRunning, badge, showLiveBadge, suppressStatus, showBgNote, statusTextShown, stripCount, badgeLiveCount }
  }

  function assertExactlyOnce(label, res, totalLive) {
    // Strip items + header live badge count + fallback status text (which stands in for all live when neither strip nor badge shows)
    // must cover every live item exactly once without duplication or total disappearance.
    const fallbackCovered = res.statusTextShown ? totalLive : 0
    assert.equal(
      res.stripCount + res.badgeLiveCount + fallbackCovered,
      totalLive,
      `${label}: expected each live item to surface once (strip=${res.stripCount}, badge=${res.badgeLiveCount}, statusFallback=${fallbackCovered}, total=${totalLive})`,
    )
  }

  // (1) Subagent only
  {
    const live = [{ kind: 'agent', id: 'sub-1', name: 'Explore', since: startedMs, live: true }]
    const runningItems = [{ id: 'sub-1', kind: 'agent', what: 'Explore', ts: startedIso }]
    const r = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems })
    assert.equal(r.badge.mode, 'none')
    assert.equal(r.suppressStatus, true)
    assert.equal(r.showBgNote, false)
    assertExactlyOnce('subagent-only', r, 1)
  }

  // (2) Command only (in strip -> badge hidden, status suppressed; host-only -> badge shows 1)
  {
    const live = [{ kind: 'cmd', id: 'cmd-1', name: 'Watch tests', cmd: 'pnpm test --watch', since: startedMs, live: true }]
    const runningItems = [{ id: 'cmd-1', kind: 'cmd', what: 'Watch tests', cmd: 'pnpm test --watch', ts: startedIso }]
    const rInStrip = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems })
    assert.equal(rInStrip.badge.mode, 'none', 'cmd-only in visible strip must hide header badge')
    assert.equal(rInStrip.badge.allLiveCoveredByStrip, true)
    assert.equal(rInStrip.suppressStatus, true, 'cmd-only in visible strip must not fall back to header bg status text')
    assert.equal(rInStrip.showBgNote, false, 'cmd-only in visible strip must not show done barBgNote')
    assertExactlyOnce('cmd-only-in-strip', rInStrip, 1)

    const rHostOnly = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems: [] })
    assert.equal(rHostOnly.badge.mode, 'live', 'host-only cmd absent from strip must show header live badge')
    assert.equal(rHostOnly.badge.count, 1)
    assert.equal(rHostOnly.suppressStatus, true)
    assertExactlyOnce('cmd-only-host-only', rHostOnly, 1)
  }

  // (3) Both subagent and command (both in strip -> badge hidden; host-only cmd -> badge=1)
  {
    const live = [
      { kind: 'agent', id: 'sub-1', name: 'Audit PR', since: startedMs, live: true },
      { kind: 'cmd', id: 'cmd-1', name: 'Run server', cmd: 'npm run dev', since: startedMs + 1000, live: true },
    ]
    const runningBoth = [
      { id: 'sub-1', kind: 'agent', what: 'Audit PR', ts: startedIso },
      { id: 'cmd-1', kind: 'cmd', what: 'Run server', cmd: 'npm run dev', ts: new Date(startedMs + 1000).toISOString() },
    ]
    const rBoth = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems: runningBoth })
    assert.equal(rBoth.badge.mode, 'none', 'subagent + cmd both in strip must hide header badge')
    assert.equal(rBoth.badge.allLiveCoveredByStrip, true)
    assert.equal(rBoth.suppressStatus, true)
    assert.equal(rBoth.showBgNote, false)
    assertExactlyOnce('both-in-strip', rBoth, 2)

    const rMixedHost = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems: [runningBoth[0]] })
    assert.equal(rMixedHost.badge.mode, 'live')
    assert.equal(rMixedHost.badge.count, 1)
    assert.equal(rMixedHost.suppressStatus, true)
    assertExactlyOnce('subagent-in-strip-cmd-host-only', rMixedHost, 2)
  }

  // (4) Promoted command (stale cmd id in bgSummary matched by promoted agent's task id in runningItems)
  {
    const live = [{ kind: 'cmd', id: 'b-codex-1', name: 'Codex review', cmd: 'codex exec review', since: startedMs, live: true }]
    const runningItems = [{ id: '22222222-3333-4444-8555-666666666602', kind: 'agent', agent: 'codex', task: 'b-codex-1', what: 'Codex review', cmd: 'codex exec review', ts: startedIso }]
    const r = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems })
    assert.equal(r.badge.mode, 'none')
    assert.equal(r.suppressStatus, true)
    assertExactlyOnce('promoted-cmd', r, 1)
  }

  // (5) Synthetic host IDs (env-N, codex-N, monitor-N, agy-N) matching real log task ID via sameBgCmd
  for (const synthId of ['env-4242', 'codex-9101', 'monitor-77', 'agy-888']) {
    const live = [{ kind: 'cmd', id: synthId, name: 'Sleep watcher', cmd: 'sleep 120', since: startedMs, fromHost: true, live: true }]
    const runningItems = [{ id: 'toolu_real_1', kind: 'cmd', what: 'Sleep watcher', cmd: 'sleep 120', ts: new Date(startedMs + 1500).toISOString() }]
    const r = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems })
    assert.equal(r.badge.mode, 'none', `${synthId}: synthetic host cmd matching real log cmd via sameBgCmd must hide badge`)
    assert.equal(r.badge.allLiveCoveredByStrip, true)
    assert.equal(r.suppressStatus, true)
    assertExactlyOnce(`synthetic-${synthId}`, r, 1)
  }
  // Synthetic host ID with truncated (>= 80 rune) command must NOT falsely match (fails closed)
  {
    const longCmd = 'python3 scripts/run_long_task.py --config=/srv/corral/very-long-config-path-name-here --verbose'
    assert.ok(longCmd.length >= 80)
    const live = [{ kind: 'cmd', id: 'env-5555', name: 'Long task', cmd: longCmd.slice(0, 80), since: startedMs, fromHost: true, live: true }]
    const runningItems = [{ id: 'toolu_real_long', kind: 'cmd', what: 'Long task', cmd: longCmd, ts: startedIso }]
    assert.equal(countUncoveredLiveBgItems({ runningStripShown: true, bgSummary: { live, overflowCount: 0 }, runningItems }), 1)
  }
  // Synthetic host ID with start time > 5s apart must NOT match (different execution)
  {
    const live = [{ kind: 'cmd', id: 'env-6666', name: 'Sleep', cmd: 'sleep 120', since: startedMs + 10_000, fromHost: true, live: true }]
    const runningItems = [{ id: 'toolu_real_old', kind: 'cmd', what: 'Sleep', cmd: 'sleep 120', ts: startedIso }]
    assert.equal(countUncoveredLiveBgItems({ runningStripShown: true, bgSummary: { live, overflowCount: 0 }, runningItems }), 1)
  }
  // Two distinct real-ID cmds with identical text within 5s where only 1 is in strip: 2nd must remain uncovered!
  {
    const live = [
      { kind: 'cmd', id: 'b-real-1', name: 'Sleep 1', cmd: 'sleep 60', since: startedMs, live: true },
      { kind: 'cmd', id: 'b-real-2', name: 'Sleep 2', cmd: 'sleep 60', since: startedMs + 1000, live: true },
    ]
    const runningItems = [{ id: 'b-real-1', kind: 'cmd', what: 'Sleep 1', cmd: 'sleep 60', ts: startedIso }]
    const r = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems })
    assert.equal(r.badge.mode, 'live', 'second distinct real-ID cmd absent from strip must remain uncovered')
    assert.equal(r.badge.count, 1)
    assertExactlyOnce('two-real-ids-one-in-strip', r, 2)
  }

  // (6) With overflow
  {
    const live = [{ kind: 'cmd', id: 'cmd-1', name: 'Watch', cmd: 'pnpm watch', since: startedMs, live: true }]
    const runningItems = [{ id: 'cmd-1', kind: 'cmd', what: 'Watch', cmd: 'pnpm watch', ts: startedIso }]
    const r = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 2 }, runningItems })
    assert.equal(r.badge.mode, 'live')
    assert.equal(r.badge.count, 2, 'badge counts only uncovered overflow')
    assert.equal(r.suppressStatus, true)
    assertExactlyOnce('with-overflow', r, 3)
  }

  // (7) With ended items (cmd only covered by strip + ended -> mode='ended', count=2, status suppressed)
  {
    const live = [{ kind: 'cmd', id: 'cmd-1', name: 'Watch', cmd: 'pnpm watch', since: startedMs, live: true }]
    const runningItems = [{ id: 'cmd-1', kind: 'cmd', what: 'Watch', cmd: 'pnpm watch', ts: startedIso }]
    const r = evalMatrix({ bgSummary: { live, ended: ended2, overflowCount: 0 }, runningItems })
    assert.equal(r.badge.mode, 'ended', 'cmd covered by strip + ended -> ended badge')
    assert.equal(r.badge.count, 2)
    assert.equal(r.badge.allLiveCoveredByStrip, true)
    assert.equal(r.suppressStatus, true)
    assert.equal(r.showBgNote, false)
    assertExactlyOnce('cmd-covered-with-ended', r, 1)
  }

  // (8) Strip not visible (terminal view / convoStatus=none / convoStatus=loading)
  {
    const live = [
      { kind: 'agent', id: 'sub-1', name: 'Explore', since: startedMs, live: true },
      { kind: 'cmd', id: 'cmd-1', name: 'Watch', cmd: 'pnpm watch', since: startedMs, live: true },
    ]
    const runningItems = [
      { id: 'sub-1', kind: 'agent', what: 'Explore', ts: startedIso },
      { id: 'cmd-1', kind: 'cmd', what: 'Watch', cmd: 'pnpm watch', ts: startedIso },
    ]
    const rTerm = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems, termShown: true })
    assert.equal(rTerm.showRunning, false)
    assert.equal(rTerm.badge.mode, 'live')
    assert.equal(rTerm.badge.count, 2)
    assert.equal(rTerm.suppressStatus, true)
    assertExactlyOnce('strip-hidden-terminal', rTerm, 2)

    const rNone = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems, convoStatus: 'none' })
    assert.equal(rNone.showRunning, false)
    assert.equal(rNone.badge.mode, 'live')
    assert.equal(rNone.badge.count, 2)
    assert.equal(rNone.suppressStatus, true)
    assertExactlyOnce('strip-hidden-none', rNone, 2)

    const rLoading = evalMatrix({ bgSummary: { live, ended: [], overflowCount: 0 }, runningItems, convoStatus: 'loading' })
    assert.equal(rLoading.showRunning, false)
    assert.equal(rLoading.badge.mode, 'none')
    assert.equal(rLoading.statusTextShown, true, 'when neither strip nor badge is visible, header status text must appear')
    assert.equal(rLoading.showBgNote, true)
    assertExactlyOnce('strip-hidden-loading', rLoading, 2)
  }
}

console.log('convo-bg-badge: all tests passed')
