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

const { rowTasks, showWhenParentCollapsed } = order
const {
  collapsedParentCounts,
  isActiveSubagentRow,
  liveRowCmds,
  parentChildCounts,
  parentToggleLabels,
  resolveAgentBgTasks,
  summarizeBgTasks,
} = side

// Helper: simulates AgentsChat building BOTH the sidebar/phone row and the
// conversation header bgSummary from the exact same inputs across states.
function buildParity(input, state = 'idle', nestedChildren = []) {
  const bgInfo = resolveAgentBgTasks(input)
  const cmds = liveRowCmds(bgInfo.tasks, {
    rawCmds: input.rawCmds,
    endedCmds: input.endedCmds,
    turnOver: state === 'idle',
    blocked: state === 'blocked',
    lost: input.lost,
  })
  const row = {
    tasks: bgInfo.tasks,
    cmds,
    bgOverflow: bgInfo.overflowCount || undefined,
    lost: input.lost,
  }
  const counts = parentChildCounts(row, nestedChildren)
  const headerBg = summarizeBgTasks(bgInfo.tasks, { rawCmds: input.rawCmds, lost: input.lost })
  return { bgInfo, row, counts, headerBg }
}

// 1. Only running background tasks (commands and/or CLI subagents)
{
  const runningCmds = [
    { kind: 'cmd', id: 'c1', name: 'Watch CI', cmd: 'gh run watch', live: true },
    { kind: 'cmd', id: 'c2', name: 'Dev server', cmd: 'pnpm dev', live: true },
    { kind: 'cmd', id: 'c3', name: 'Tail logs', cmd: 'tail -f app.log' }, // live undefined -> live
  ]
  const rawCmds = {
    n: 3,
    list: runningCmds.map((c) => ({ task: c.id, title: c.cmd, desc: c.name })),
  }
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity({ herdrTasks: runningCmds, rawCmds }, state, [])
    assert.equal(counts.count, 3, `${state}: chip count`)
    assert.equal(counts.count, headerBg.count, `${state}: chip count must equal header "后台 N"`)
    assert.equal(counts.runningCmdCount, 3)
    assert.equal(counts.endedBgCount, 0)
    assert.equal(counts.hasToggle, true)
  }

  // Running CLI subagent + running command
  const cliAndCmd = [
    { kind: 'agent', id: 'a1', name: 'Codex review', agent: 'codex', task: 't-cli', live: true },
    { kind: 'cmd', id: 'c1', name: 'Watch CI', cmd: 'gh run watch', live: true },
  ]
  const cliRes = buildParity({ herdrTasks: cliAndCmd, rawCmds: { n: 1, list: [{ task: 'c1', title: 'gh run watch' }] } }, 'idle', [])
  assert.equal(cliRes.counts.count, 2)
  assert.equal(cliRes.counts.count, cliRes.headerBg.count)
  assert.equal(cliRes.counts.runningCliCount, 1)
  assert.equal(cliRes.counts.runningCmdCount, 1)
  assert.equal(cliRes.counts.hasToggle, true)

  const cmdOnlyCounts = parentChildCounts({ tasks: runningCmds, cmds: rawCmds }, [])
  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(cmdOnlyCounts, false, i18n.t), {
    ariaLabel: '收起 3 条运行中的命令',
    title: '后台命令 3',
  })
  assert.deepEqual(parentToggleLabels(cmdOnlyCounts, true, i18n.t), {
    ariaLabel: '展开 3 条运行中的命令',
    title: '后台命令 3',
  })
  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(cmdOnlyCounts, false, i18n.t), {
    ariaLabel: 'Collapse 3 running commands',
    title: '3 background commands',
  })
  assert.deepEqual(parentToggleLabels(cmdOnlyCounts, true, i18n.t), {
    ariaLabel: 'Expand 3 running commands',
    title: '3 background commands',
  })
}

// 2. Only ended / failed background tasks -> count is 0, fold button stays visible (arrow-only) with accurate aria-label
{
  const endedCmds = [
    { id: 'e1', what: 'Build web', cmd: 'pnpm build', status: 'done', code: 0, ended_at: '2026-12-03T09:00:00.000Z' },
    { id: 'e2', what: 'Run tests', cmd: 'pnpm test', status: 'failed', code: 2, ended_at: '2026-12-03T09:05:00.000Z' },
    { id: 'e3', what: 'Watch PR', cmd: 'gh pr checks', status: 'stopped', ended_at: '2026-12-03T09:10:00.000Z' },
  ]
  const { counts, headerBg } = buildParity({ endedCmds }, 'idle', [])
  assert.equal(counts.count, 0)
  assert.equal(headerBg.count, 0)
  assert.equal(counts.endedCmdCount, 3)
  assert.equal(counts.endedBgCount, 3)
  assert.equal(counts.hasToggle, true)

  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
    ariaLabel: '展开 3 条已结束的命令',
    title: '展开 3 条已结束的命令',
  })
  assert.deepEqual(parentToggleLabels(counts, false, i18n.t), {
    ariaLabel: '收起 3 条已结束的命令',
    title: '收起 3 条已结束的命令',
  })

  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
    ariaLabel: 'Expand 3 finished commands',
    title: 'Expand 3 finished commands',
  })
  assert.deepEqual(parentToggleLabels(counts, false, i18n.t), {
    ariaLabel: 'Collapse 3 finished commands',
    title: 'Collapse 3 finished commands',
  })

  // Singular ended command
  const singleEnded = parentChildCounts({ tasks: [{ kind: 'cmd', id: 'e1', name: 'Build web', live: false }] }, [])
  assert.equal(singleEnded.count, 0)
  assert.equal(singleEnded.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(singleEnded, true, i18n.t).ariaLabel, '展开 1 条已结束的命令')
  assert.equal(parentToggleLabels(singleEnded, false, i18n.t).ariaLabel, '收起 1 条已结束的命令')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(singleEnded, true, i18n.t).ariaLabel, 'Expand 1 finished command')
  assert.equal(parentToggleLabels(singleEnded, false, i18n.t).ariaLabel, 'Collapse 1 finished command')

  // Ended background CLI agent + ended command -> generic ended background task label
  const endedMixed = parentChildCounts(
    {
      tasks: [
        { kind: 'agent', id: 'cli-old', name: 'Old codex', agent: 'codex', live: false },
        { kind: 'cmd', id: 'e1', name: 'Build web', live: false },
      ],
    },
    [],
  )
  assert.equal(endedMixed.count, 0)
  assert.equal(endedMixed.endedBgCount, 2)
  assert.equal(endedMixed.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(endedMixed, true, i18n.t).ariaLabel, '展开 2 个已结束的后台任务')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(endedMixed, false, i18n.t).ariaLabel, 'Collapse 2 finished background tasks')
}

// 3. Mixed: 5 running + 14 ended/failed (exact Corral Dev repro from .brief/now.png)
{
  const liveFive = Array.from({ length: 5 }, (_, i) => ({
    task: `run-${i + 1}`,
    title: `sleep ${60 + i}`,
    desc: `Running cmd ${i + 1}`,
    since: 1700000000000 + i * 1000,
  }))
  const endedFourteen = Array.from({ length: 14 }, (_, i) => ({
    id: `end-${i + 1}`,
    what: `Finished cmd ${i + 1}`,
    cmd: `echo ${i + 1}`,
    status: i % 4 === 0 ? 'failed' : 'done',
    code: i % 4 === 0 ? 1 : 0,
    ended_at: new Date(1700000500000 + i * 1000).toISOString(),
  }))
  const rawCmds = { n: 5, list: liveFive, tasks: liveFive.map((c) => c.task) }
  const { counts, headerBg } = buildParity(
    { herdrTasks: rowTasks([], rawCmds), rawCmds, endedCmds: endedFourteen },
    'idle',
    [],
  )
  assert.equal(counts.count, 5, 'chip count must be 5 (not 19)')
  assert.equal(counts.count, headerBg.count, 'chip count must match conversation header "后台 5"')
  assert.equal(counts.runningCmdCount, 5)
  assert.equal(counts.endedCmdCount, 14)
  assert.equal(counts.hasToggle, true)
}

// 4. Nested subagent rows: ONLY working / waiting (blocked) count; idle / done / failed are excluded!
{
  // isActiveSubagentRow classification
  assert.equal(isActiveSubagentRow({ status: 'working' }), true)
  assert.equal(isActiveSubagentRow({ status: 'blocked' }), true)
  assert.equal(isActiveSubagentRow({ status: 'idle', liveStatus: 'blocked' }), true)
  assert.equal(isActiveSubagentRow({ status: 'idle', bg: 'running' }), true)
  assert.equal(isActiveSubagentRow({ status: 'idle' }), false)
  assert.equal(isActiveSubagentRow({ status: 'done' }), false)
  assert.equal(isActiveSubagentRow({ status: 'done', failed: 'rate_limit' }), false)
  assert.equal(isActiveSubagentRow({ status: 'idle', failed: 'rate_limit' }), false)
  assert.equal(isActiveSubagentRow({ status: 'working', lost: true }), false)

  // 4a. Docs Sync scenario: 1 working subagent + 1 idle subagent + 1 running cmd + 2 ended cmds -> 2 (NOT 3!)
  const docsTasks = [
    { kind: 'cmd', id: 'd1', name: 'Watch API docs build', live: true },
    { kind: 'cmd', id: 'de-1', name: 'Check broken links', status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'de-2', name: 'Generate OpenAPI schema', status: 'done', code: 0, live: false },
  ]
  const docsKids = [
    { status: 'working' }, // API Reference Worker
    { status: 'idle' }, // Changelog Helper (folded)
  ]
  const docsCounts = parentChildCounts(
    { tasks: docsTasks, cmds: { n: 1, list: [{ task: 'd1', title: 'pnpm docs:watch' }] } },
    docsKids,
  )
  assert.equal(docsCounts.count, 2, 'Docs Sync must count 1 working subagent + 1 running cmd = 2')
  assert.equal(docsCounts.activeSubagentCount, 1)
  assert.equal(docsCounts.inactiveSubagentCount, 1)
  assert.equal(docsCounts.runningCmdCount, 1)
  assert.equal(docsCounts.endedCmdCount, 2)
  assert.equal(docsCounts.hasToggle, true)

  // 4b. Waiting (blocked) subagent IS counted; failed/done/idle subagents are NOT counted
  const mixedKids = [
    { status: 'working' },
    { status: 'blocked', liveStatus: 'blocked' },
    { status: 'idle' },
    { status: 'done' },
    { status: 'done', failed: 'rate_limit' },
  ]
  const mixedRes = parentChildCounts(
    {
      tasks: [
        { kind: 'agent', id: 'cli-1', name: 'Neon audit', agent: 'agy', task: 't-agy', live: true },
        { kind: 'cmd', id: 'r1', name: 'Watch CI', live: true },
        { kind: 'cmd', id: 'e1', name: 'Done build', status: 'done', live: false },
      ],
    },
    mixedKids,
  )
  // 2 active subagents (working + blocked) + 2 running bg tasks (cli + cmd) = 4
  assert.equal(mixedRes.activeSubagentCount, 2)
  assert.equal(mixedRes.inactiveSubagentCount, 3)
  assert.equal(mixedRes.count, 4)

  // 4c. ONLY idle / done / failed subagents -> count is 0 (arrow-only!), accurate aria-label
  const idleSubsOnly = parentChildCounts({}, [{ status: 'idle' }, { status: 'done' }])
  assert.equal(idleSubsOnly.count, 0, 'idle-only subagents must show arrow only (count === 0)')
  assert.equal(idleSubsOnly.activeSubagentCount, 0)
  assert.equal(idleSubsOnly.inactiveSubagentCount, 2)
  assert.equal(idleSubsOnly.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(idleSubsOnly, true, i18n.t), {
    ariaLabel: '展开 2 个空闲子智能体',
    title: '展开 2 个空闲子智能体',
  })
  assert.deepEqual(parentToggleLabels(idleSubsOnly, false, i18n.t), {
    ariaLabel: '收起 2 个空闲子智能体',
    title: '收起 2 个空闲子智能体',
  })
  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(idleSubsOnly, true, i18n.t), {
    ariaLabel: 'Expand 2 idle subagents',
    title: 'Expand 2 idle subagents',
  })
  assert.deepEqual(parentToggleLabels(idleSubsOnly, false, i18n.t), {
    ariaLabel: 'Collapse 2 idle subagents',
    title: 'Collapse 2 idle subagents',
  })

  // 4d. Idle subagent + ended commands (0 active) -> count is 0 (arrow-only!), mixed finished items aria-label
  const idleSubAndEndedCmds = parentChildCounts(
    {
      tasks: [
        { kind: 'cmd', id: 'e1', name: 'Done 1', live: false },
        { kind: 'cmd', id: 'e2', name: 'Failed 2', status: 'failed', code: 1, live: false },
      ],
    },
    [{ status: 'idle' }],
  )
  assert.equal(idleSubAndEndedCmds.count, 0)
  assert.equal(idleSubAndEndedCmds.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(idleSubAndEndedCmds, true, i18n.t).ariaLabel, '展开 3 个已结束的子项')
  assert.equal(parentToggleLabels(idleSubAndEndedCmds, false, i18n.t).ariaLabel, '收起 3 个已结束的子项')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(idleSubAndEndedCmds, true, i18n.t).ariaLabel, 'Expand 3 finished items')
  assert.equal(parentToggleLabels(idleSubAndEndedCmds, false, i18n.t).ariaLabel, 'Collapse 3 finished items')

  // 4e. Failed subagents must NEVER be described as "idle subagents" or counted into "idle/finished" wording
  const oneFailedSub = parentChildCounts({}, [{ status: 'done', failed: 'rate_limit' }])
  assert.equal(oneFailedSub.count, 0)
  assert.equal(oneFailedSub.failedSubagentCount, 1)
  assert.equal(oneFailedSub.idleSubagentCount, 0)
  assert.equal(oneFailedSub.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(oneFailedSub, true, i18n.t), {
    ariaLabel: '展开 1 个失败的子智能体',
    title: '展开 1 个失败的子智能体',
  })
  assert.deepEqual(parentToggleLabels(oneFailedSub, false, i18n.t), {
    ariaLabel: '收起 1 个失败的子智能体',
    title: '收起 1 个失败的子智能体',
  })
  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(oneFailedSub, true, i18n.t), {
    ariaLabel: 'Expand 1 failed subagent',
    title: 'Expand 1 failed subagent',
  })
  assert.deepEqual(parentToggleLabels(oneFailedSub, false, i18n.t), {
    ariaLabel: 'Collapse 1 failed subagent',
    title: 'Collapse 1 failed subagent',
  })

  // Multiple failed subagents
  const twoFailedSubs = parentChildCounts({}, [
    { status: 'done', failed: 'rate_limit' },
    { status: 'idle', failed: 'timeout' },
  ])
  assert.equal(twoFailedSubs.failedSubagentCount, 2)
  assert.equal(twoFailedSubs.idleSubagentCount, 0)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(twoFailedSubs, true, i18n.t).ariaLabel, '展开 2 个失败的子智能体')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(twoFailedSubs, false, i18n.t).ariaLabel, 'Collapse 2 failed subagents')

  // Failed subagent + idle subagents: counts kept distinct (failed NOT counted into idle)
  const failedAndIdle = parentChildCounts({}, [
    { status: 'done', failed: 'rate_limit' },
    { status: 'idle' },
    { status: 'done' },
  ])
  assert.equal(failedAndIdle.count, 0)
  assert.equal(failedAndIdle.failedSubagentCount, 1)
  assert.equal(failedAndIdle.idleSubagentCount, 2)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(failedAndIdle, true, i18n.t).ariaLabel, '展开 1 个失败的子智能体、2 个空闲子智能体')
  assert.equal(parentToggleLabels(failedAndIdle, false, i18n.t).ariaLabel, '收起 1 个失败的子智能体、2 个空闲子智能体')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(failedAndIdle, true, i18n.t).ariaLabel, 'Expand 1 failed subagent, 2 idle subagents')
  assert.equal(parentToggleLabels(failedAndIdle, false, i18n.t).ariaLabel, 'Collapse 1 failed subagent, 2 idle subagents')

  // Failed subagent + ended commands: failed NOT counted into ended commands
  const failedAndCmds = parentChildCounts(
    {
      tasks: [
        { kind: 'cmd', id: 'c1', name: 'Done 1', live: false },
        { kind: 'cmd', id: 'c2', name: 'Done 2', live: false },
      ],
    },
    [{ status: 'done', failed: 'rate_limit' }],
  )
  assert.equal(failedAndCmds.count, 0)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(failedAndCmds, true, i18n.t).ariaLabel, '展开 1 个失败的子智能体、2 条已结束的命令')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(failedAndCmds, true, i18n.t).ariaLabel, 'Expand 1 failed subagent, 2 finished commands')

  // Failed subagent + idle subagent + ended commands: failed NOT counted into finished items (3 = 1 idle + 2 cmds)
  const failedIdleCmds = parentChildCounts(
    {
      tasks: [
        { kind: 'cmd', id: 'c1', name: 'Done 1', live: false },
        { kind: 'cmd', id: 'c2', name: 'Done 2', live: false },
      ],
    },
    [{ status: 'done', failed: 'rate_limit' }, { status: 'idle' }],
  )
  assert.equal(failedIdleCmds.count, 0)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(failedIdleCmds, true, i18n.t).ariaLabel, '展开 1 个失败的子智能体、3 个已结束的子项')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(failedIdleCmds, false, i18n.t).ariaLabel, 'Collapse 1 failed subagent, 3 finished items')
}

// 5. Parity on 9 host-truncated commands, cross-source IDs, and native background subagents
{
  const hostList8 = Array.from({ length: 8 }, (_, i) => ({
    task: `codex-${1000 + i}`,
    title: `sleep ${100 + i}`,
    desc: `Host bg cmd ${i + 1}`,
    since: 1700001000000 + i * 1000,
  }))
  const rawCmds9 = {
    n: 9,
    list: hostList8,
    tasks: [...hostList8.map((c) => c.task), 'codex-1008'],
  }
  const herdrTasks8 = rowTasks([], rawCmds9)
  const endedCmds = [
    { id: 'done-1', what: 'Old build', cmd: 'make build', status: 'done', ended_at: '2026-12-03T09:00:00.000Z' },
    { id: 'done-2', what: 'Old test', cmd: 'make test', status: 'failed', code: 1, ended_at: '2026-12-03T09:05:00.000Z' },
  ]

  // 5a. 9 host-truncated commands (only 8 visible in list) + 2 ended across idle / working / blocked -> count matches 8 visible
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity(
      { herdrTasks: herdrTasks8, rawCmds: rawCmds9, endedCmds },
      state,
      [],
    )
    assert.equal(headerBg.count, 8, `${state}: header must show 8 visible items`)
    assert.equal(counts.count, 8, `${state}: parent chip must show 8 visible items`)
    assert.equal(counts.count, headerBg.count, `${state}: parent chip must equal header "后台 N"`)
    assert.equal(counts.runningCmdCount, 8)
    assert.equal(counts.endedCmdCount, 2)
    assert.equal(counts.hasToggle, true)
  }

  // 5b. Cross-source IDs: 9 host commands + 9 log commands with DIFFERENT IDs -> all 9 visible, both equal 9
  const log9DiffIds = Array.from({ length: 9 }, (_, i) => ({
    id: `call_log_${i + 1}`,
    kind: 'cmd',
    what: `Host bg cmd ${i + 1}`,
    cmd: `sleep ${100 + i}`,
    ts: new Date(1700001000000 + i * 1000 + 500).toISOString(),
  }))
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity(
      { herdrTasks: herdrTasks8, convoRunning: log9DiffIds, rawCmds: rawCmds9, endedCmds },
      state,
      [],
    )
    assert.equal(headerBg.count, 9, `${state}: cross-source header must be 9`)
    assert.equal(counts.count, 9, `${state}: cross-source parent chip must be 9`)
    assert.equal(counts.count, headerBg.count)
  }

  // 5c. Native background subagent + 8 visible host commands + 2 ended commands -> both equal 9
  const herdrWithNative = rowTasks(
    [{ id: 'native-sub-1', what: 'Explore codebase', since: 1700000900000 }],
    rawCmds9,
  )
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity(
      { herdrTasks: herdrWithNative, rawCmds: rawCmds9, endedCmds },
      state,
      [],
    )
    assert.equal(headerBg.count, 9)
    assert.equal(counts.count, 9)
    assert.equal(counts.count, headerBg.count)
    assert.equal(counts.runningNativeAgentCount, 1)
    assert.equal(counts.runningCmdCount, 8)
    assert.equal(counts.endedCmdCount, 2)
    assert.equal(counts.hasToggle, true)
  }

  // 5d. Native background subagent + 1 working + 1 blocked + 1 idle nested subagent + 8 visible host cmds -> 2 + 9 = 11
  const { counts: withNested, headerBg: nestedHeader } = buildParity(
    { herdrTasks: herdrWithNative, rawCmds: rawCmds9, endedCmds },
    'idle',
    [{ status: 'working' }, { status: 'blocked' }, { status: 'idle' }],
  )
  assert.equal(withNested.count, 2 + nestedHeader.count)
  assert.equal(withNested.count, 11)

  // 5e. Native background subagent alone: count matches header (1), hasToggle is false
  const { counts: nativeOnly, headerBg: nativeOnlyHeader } = buildParity(
    { herdrTasks: [{ kind: 'agent', id: 'native-1', name: 'Explore codebase', live: true }] },
    'idle',
    [],
  )
  assert.equal(nativeOnly.count, 1)
  assert.equal(nativeOnly.count, nativeOnlyHeader.count)
  assert.equal(nativeOnly.hasToggle, false)
}

// 6. Empty row and lost row produce 0 with no fold button
{
  const empty = parentChildCounts({}, [])
  assert.equal(empty.count, 0)
  assert.equal(empty.hasToggle, false)

  const lost = parentChildCounts(
    {
      lost: true,
      tasks: [{ kind: 'cmd', id: 'c1', name: 'Running', live: true }],
      cmds: { n: 2, list: [{ task: 'c1', title: 'sleep 10' }] },
      bgOverflow: 1,
    },
    [],
  )
  assert.equal(lost.count, 0)
  assert.equal(lost.hasToggle, false)
}

// 7. i18n parity & single-source UI wiring guards
{
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  const orderSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentOrder.ts', import.meta.url)), 'utf8')

  for (const key of [
    'convo.lineage.expandEndedCmd1',
    'convo.lineage.expandEndedCmds',
    'convo.lineage.collapseEndedCmd1',
    'convo.lineage.collapseEndedCmds',
    'convo.lineage.expandEndedTask1',
    'convo.lineage.expandEndedTasks',
    'convo.lineage.collapseEndedTask1',
    'convo.lineage.collapseEndedTasks',
    'convo.lineage.expandEndedSub1',
    'convo.lineage.expandEndedSubs',
    'convo.lineage.collapseEndedSub1',
    'convo.lineage.collapseEndedSubs',
    'convo.lineage.expandFailedSub1',
    'convo.lineage.expandFailedSubs',
    'convo.lineage.collapseFailedSub1',
    'convo.lineage.collapseFailedSubs',
    'convo.lineage.partFailedSub1',
    'convo.lineage.partFailedSubs',
    'convo.lineage.partEndedTask1',
    'convo.lineage.partEndedTasks',
    'convo.lineage.expandWhat',
    'convo.lineage.collapseWhat',
    'convo.lineage.expandEndedItem1',
    'convo.lineage.expandEndedItems',
    'convo.lineage.collapseEndedItem1',
    'convo.lineage.collapseEndedItems',
    'convo.lineage.expandRunningCmd1',
    'convo.lineage.expandRunningCmds',
    'convo.lineage.collapseRunningCmd1',
    'convo.lineage.collapseRunningCmds',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }

  assert.ok(!orderSrc.includes('runningBgCmdCount'), 'duplicate runningBgCmdCount must be removed from agentOrder.ts')
  assert.ok(!convoSrc.includes('hostCmdCount'), 'old hostCmdCount header path must not coexist with main bgSummary badge')
  assert.ok(convoSrc.includes('const subCounts = parentChildCounts('), 'AgentList must pass nested child rows to shared parentChildCounts')
  assert.ok(convoSrc.includes('const subLabels = sub ? parentToggleLabels(sub.counts, sub.collapsed, t) : null'), 'AgentList must use shared parentToggleLabels')
  assert.ok(convoSrc.includes('const tipBg = summarizeBgTasks(tipRow.tasks, { lost: tipRow.lost })'), 'hover tooltip must use shared summarizeBgTasks')
  const sideSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sideState.ts', import.meta.url)), 'utf8')
  assert.ok(convoSrc.includes('resolveAgentDisplayStatus(r)') && sideSrc.includes('(input.bgOverflow ?? 0) > 0'), 'row status display must preserve bgOverflow check via resolveAgentDisplayStatus')
  assert.ok(convoSrc.includes('{sub.count > 0 && sub.count}'), 'flat fold pill must omit number when count is 0')
  assert.ok(convoSrc.includes('{sub.count > 0 && <span>{sub.count}</span>}'), 'accessible fold pill must omit number when count is 0')
  assert.ok(cssSrc.includes('.convo-list-kids.is-icon-only'), 'terminal.css must style icon-only flat fold pill')
  assert.ok(cssSrc.includes('.convo-list-subpill.is-icon-only'), 'terminal.css must style icon-only accessible fold pill')
}

// 8. Collapsed parent pill count, dot, and toggle labels match ONLY hidden items
//    (never contradicting exposed working/done/blocked/current subagent rows)
{
  const makeChild = (partial) => ({ where: '', status: 'idle', current: false, onPick: () => {}, ...partial })

  // 8a. 1 working + 1 done exposed, 2 idle hidden, 0 bg tasks -> count=0, no dot, "Expand 2 idle subagents"
  {
    const kids = [
      makeChild({ key: 'w1', status: 'working' }),
      makeChild({ key: 'd1', status: 'done' }),
      makeChild({ key: 'i1', status: 'idle' }),
      makeChild({ key: 'i2', status: 'idle' }),
    ]
    const hidden = kids.filter((k) => !showWhenParentCollapsed(k))
    assert.deepEqual(hidden.map((k) => k.key), ['i1', 'i2'])
    const { counts, dot } = collapsedParentCounts({}, hidden, [])
    assert.equal(counts.count, 0)
    assert.equal(counts.idleSubagentCount, 2)
    assert.equal(dot, '')
    i18n.setLang('zh-CN')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: '展开 2 个空闲子智能体',
      title: '展开 2 个空闲子智能体',
    })
    i18n.setLang('en')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: 'Expand 2 idle subagents',
      title: 'Expand 2 idle subagents',
    })
  }

  // 8b. 1 blocked + 1 working exposed, 1 idle + 2 running cmds + 1 ended cmd hidden -> count=2, working dot (NOT blocked!)
  {
    const kids = [
      makeChild({ key: 'b1', status: 'blocked', liveStatus: 'blocked' }),
      makeChild({ key: 'w1', status: 'working' }),
      makeChild({ key: 'i1', status: 'idle' }),
    ]
    const hiddenTasks = [
      { kind: 'cmd', id: 'c1', name: 'Watch 1', live: true },
      { kind: 'cmd', id: 'c2', name: 'Watch 2', live: true },
      { kind: 'cmd', id: 'e1', name: 'Ended 1', live: false, status: 'done', code: 0 },
    ]
    const hidden = kids.filter((k) => !showWhenParentCollapsed(k))
    const { counts, dot } = collapsedParentCounts({ tasks: hiddenTasks }, hidden, hiddenTasks)
    assert.equal(counts.count, 2, 'only the 2 hidden running cmds are counted')
    assert.equal(dot, 'working', 'blocked child is already exposed, so dot reflects hidden working cmds')
    i18n.setLang('zh-CN')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: '展开 2 条运行中的命令',
      title: '后台命令 2',
    })
    i18n.setLang('en')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: 'Expand 2 running commands',
      title: '2 background commands',
    })
  }

  // 8c. All children exposed (2 working + 1 done, 0 idle, 0 bg tasks) -> count=0, no dot, generic toggle label (NEVER "0 sub")
  {
    const kids = [
      makeChild({ key: 'w1', status: 'working' }),
      makeChild({ key: 'w2', status: 'working' }),
      makeChild({ key: 'd1', status: 'done' }),
    ]
    const hidden = kids.filter((k) => !showWhenParentCollapsed(k))
    assert.deepEqual(hidden, [])
    const { counts, dot } = collapsedParentCounts({}, hidden, [])
    assert.equal(counts.count, 0)
    assert.equal(dot, '')
    i18n.setLang('zh-CN')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: '展开或折叠子智能体',
      title: '展开或折叠子智能体',
    })
    i18n.setLang('en')
    assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
      ariaLabel: 'Toggle child agents',
      title: 'Toggle child agents',
    })
  }

  // 8d. 1 unseen failed (done + failed) exposed + 1 viewed failed (idle + failed) hidden -> label says 1 failed subagent (NOT 2)
  {
    const kids = [
      makeChild({ key: 'f-unseen', status: 'done', failed: 'rate_limit' }),
      makeChild({ key: 'f-seen', status: 'idle', failed: 'timeout' }),
    ]
    const hidden = kids.filter((k) => !showWhenParentCollapsed(k))
    assert.deepEqual(hidden.map((k) => k.key), ['f-seen'])
    const { counts, dot } = collapsedParentCounts({}, hidden, [])
    assert.equal(counts.count, 0)
    assert.equal(counts.failedSubagentCount, 1)
    assert.equal(dot, '')
    i18n.setLang('zh-CN')
    assert.equal(parentToggleLabels(counts, true, i18n.t).ariaLabel, '展开 1 个失败的子智能体')
    i18n.setLang('en')
    assert.equal(parentToggleLabels(counts, true, i18n.t).ariaLabel, 'Expand 1 failed subagent')
  }

  // 8e. 1 working subagent exposed + 1 running CLI + 1 running cmd hidden -> count=2, dot='working'
  {
    const kids = [makeChild({ key: 'w1', status: 'working' })]
    const hiddenTasks = [
      { kind: 'agent', id: 'cli-1', name: 'Codex', agent: 'codex', live: true },
      { kind: 'cmd', id: 'c1', name: 'Dev', live: true },
    ]
    const hidden = kids.filter((k) => !showWhenParentCollapsed(k))
    const { counts, dot } = collapsedParentCounts({ tasks: hiddenTasks }, hidden, hiddenTasks)
    assert.equal(counts.count, 2)
    assert.equal(dot, 'working')
  }
}

console.log('test-parent-chip-count: ok')
