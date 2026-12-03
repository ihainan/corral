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

if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}

const i18n = await loadTs('../src/i18n.ts')
const order = await loadTs('../src/terminal/agentOrder.ts')
const side = await loadTs('../src/terminal/sideState.ts')

const { rowTasks } = order
const {
  liveRowCmds,
  parentChildCounts,
  parentToggleLabels,
  resolveAgentBgTasks,
  summarizeBgTasks,
} = side

// Helper: simulates AgentsChat building BOTH the sidebar/phone row and the
// conversation header bgSummary from the exact same inputs across states.
function buildParity(input, state = 'idle', nestedChildCount = 0) {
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
  const counts = parentChildCounts(row, nestedChildCount)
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
    const { counts, headerBg } = buildParity({ herdrTasks: runningCmds, rawCmds }, state, 0)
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
  const cliRes = buildParity({ herdrTasks: cliAndCmd, rawCmds: { n: 1, list: [{ task: 'c1', title: 'gh run watch' }] } }, 'idle', 0)
  assert.equal(cliRes.counts.count, 2)
  assert.equal(cliRes.counts.count, cliRes.headerBg.count)
  assert.equal(cliRes.counts.runningCliCount, 1)
  assert.equal(cliRes.counts.runningCmdCount, 1)
  assert.equal(cliRes.counts.hasToggle, true)

  const cmdOnlyCounts = parentChildCounts({ tasks: runningCmds, cmds: rawCmds }, 0)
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
  const { counts, headerBg } = buildParity({ endedCmds }, 'idle', 0)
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
  const singleEnded = parentChildCounts({ tasks: [{ kind: 'cmd', id: 'e1', name: 'Build web', live: false }] }, 0)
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
    0,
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
    0,
  )
  assert.equal(counts.count, 5, 'chip count must be 5 (not 19)')
  assert.equal(counts.count, headerBg.count, 'chip count must match conversation header "后台 5"')
  assert.equal(counts.runningCmdCount, 5)
  assert.equal(counts.endedCmdCount, 14)
  assert.equal(counts.hasToggle, true)
}

// 4. With nested subagent rows (regardless of subagent status) + running & ended background tasks
{
  const tasks = [
    { kind: 'agent', id: 'cli-1', name: 'Neon audit', agent: 'agy', task: 't-agy', live: true },
    { kind: 'cmd', id: 'r1', name: 'Watch CI', live: true },
    { kind: 'cmd', id: 'e1', name: 'Done build', status: 'done', live: false },
    { kind: 'cmd', id: 'e2', name: 'Failed lint', status: 'failed', code: 1, live: false },
  ]
  const rawCmds = { n: 1, list: [{ task: 'r1', title: 'gh run watch' }] }
  // 3 nested subagents (any status) + 2 running bg tasks = 5; 2 ended cmds excluded
  const counts = parentChildCounts({ tasks, cmds: rawCmds }, 3)
  const headerBg = summarizeBgTasks(tasks, { rawCmds })
  assert.equal(counts.count, 3 + headerBg.count)
  assert.equal(counts.count, 5)
  assert.equal(counts.subagentCount, 3)
  assert.equal(counts.runningBgCount, 2)
  assert.equal(counts.endedCmdCount, 2)
  assert.equal(counts.hasToggle, true)

  // Nested subagents + ONLY ended commands -> counts nested subagents, excludes ended commands
  const subAndEndedOnly = parentChildCounts(
    {
      tasks: [
        { kind: 'cmd', id: 'e1', name: 'Done 1', live: false },
        { kind: 'cmd', id: 'e2', name: 'Failed 2', status: 'failed', code: 1, live: false },
      ],
    },
    2,
  )
  assert.equal(subAndEndedOnly.count, 2)
  assert.equal(subAndEndedOnly.runningBgCount, 0)
  assert.equal(subAndEndedOnly.endedCmdCount, 2)
  assert.equal(subAndEndedOnly.hasToggle, true)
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

  // 5a. 9 host-truncated commands + 2 ended across idle / working / blocked:
  //     parent chip count === conversation header "后台 N" === 9 (even when working/blocked clears r.cmds!)
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity(
      { herdrTasks: herdrTasks8, rawCmds: rawCmds9, endedCmds },
      state,
      0,
    )
    assert.equal(headerBg.count, 9, `${state}: header must show 9`)
    assert.equal(counts.count, 9, `${state}: parent chip must show 9 (not 10, not 8, not 11)`)
    assert.equal(counts.count, headerBg.count, `${state}: parent chip must equal header "后台 N"`)
    assert.equal(counts.runningCmdCount, 9)
    assert.equal(counts.endedCmdCount, 2)
    assert.equal(counts.hasToggle, true)
  }

  // 5b. Cross-source IDs: 9 host commands + 9 log commands with DIFFERENT IDs -> both equal 9 (no double-count to 10)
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
      0,
    )
    assert.equal(headerBg.count, 9, `${state}: cross-source header must be 9`)
    assert.equal(counts.count, 9, `${state}: cross-source parent chip must be 9`)
    assert.equal(counts.count, headerBg.count)
  }

  // 5c. Native background subagent + 9 host-truncated commands + 2 ended commands -> both equal 10
  const herdrWithNative = rowTasks(
    [{ id: 'native-sub-1', what: 'Explore codebase', since: 1700000900000 }],
    rawCmds9,
  )
  for (const state of ['idle', 'working', 'blocked']) {
    const { counts, headerBg } = buildParity(
      { herdrTasks: herdrWithNative, rawCmds: rawCmds9, endedCmds },
      state,
      0,
    )
    assert.equal(headerBg.count, 10, `${state}: header with native agent + 9 cmds must be 10`)
    assert.equal(counts.count, 10, `${state}: parent chip with native agent + 9 cmds must be 10`)
    assert.equal(counts.count, headerBg.count)
    assert.equal(counts.runningNativeAgentCount, 1)
    assert.equal(counts.runningCmdCount, 9)
    assert.equal(counts.endedCmdCount, 2)
    assert.equal(counts.hasToggle, true)
  }

  // 5d. Native background subagent + 2 nested subagents + 9 host cmds -> 2 + 10 = 12
  const { counts: withNested, headerBg: nestedHeader } = buildParity(
    { herdrTasks: herdrWithNative, rawCmds: rawCmds9, endedCmds },
    'idle',
    2,
  )
  assert.equal(withNested.count, 2 + nestedHeader.count)
  assert.equal(withNested.count, 12)

  // 5e. Native background subagent alone: count matches header (1), hasToggle is false (rendered via .convo-bgtasks)
  const { counts: nativeOnly, headerBg: nativeOnlyHeader } = buildParity(
    { herdrTasks: [{ kind: 'agent', id: 'native-1', name: 'Explore codebase', live: true }] },
    'idle',
    0,
  )
  assert.equal(nativeOnly.count, 1)
  assert.equal(nativeOnly.count, nativeOnlyHeader.count)
  assert.equal(nativeOnly.hasToggle, false)
}

// 6. Empty row and lost row produce 0 with no fold button
{
  const empty = parentChildCounts({}, 0)
  assert.equal(empty.count, 0)
  assert.equal(empty.hasToggle, false)

  const lost = parentChildCounts(
    {
      lost: true,
      tasks: [{ kind: 'cmd', id: 'c1', name: 'Running', live: true }],
      cmds: { n: 2, list: [{ task: 'c1', title: 'sleep 10' }] },
      bgOverflow: 1,
    },
    0,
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
    'convo.lineage.expandRunningCmd1',
    'convo.lineage.expandRunningCmds',
    'convo.lineage.collapseRunningCmd1',
    'convo.lineage.collapseRunningCmds',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }

  // No duplicate runningBgCmdCount or old header hostCmdCount path
  assert.ok(!orderSrc.includes('runningBgCmdCount'), 'duplicate runningBgCmdCount must be removed from agentOrder.ts')
  assert.ok(!convoSrc.includes('hostCmdCount'), 'old hostCmdCount header path must not coexist with main bgSummary badge')

  // Single-source wiring via summarizeBgTasks / parentChildCounts across header, AgentList, BgCmds, hover tooltip
  assert.ok(convoSrc.includes('const subCounts = parentChildCounts(r, kidsInList.length)'), 'AgentList must use shared parentChildCounts')
  assert.ok(convoSrc.includes('const subLabels = sub ? parentToggleLabels(sub.counts, sub.collapsed, t) : null'), 'AgentList must use shared parentToggleLabels')
  assert.ok(convoSrc.includes('const tipBg = summarizeBgTasks(tipRow.tasks, { rawCmds: tipRow.tasks ? undefined : tipRow.cmds, lost: tipRow.lost, bgOverflow: tipRow.bgOverflow })'), 'hover tooltip must use shared summarizeBgTasks')
  assert.ok(convoSrc.includes('|| (r.bgOverflow ?? 0) > 0'), 'hasBgWork must preserve main bgOverflow check')
  assert.ok(convoSrc.includes('{sub.count > 0 && sub.count}'), 'flat fold pill must omit number when count is 0')
  assert.ok(convoSrc.includes('{sub.count > 0 && <span>{sub.count}</span>}'), 'accessible fold pill must omit number when count is 0')
  assert.ok(cssSrc.includes('.convo-list-kids.is-icon-only'), 'terminal.css must style icon-only flat fold pill')
  assert.ok(cssSrc.includes('.convo-list-subpill.is-icon-only'), 'terminal.css must style icon-only accessible fold pill')
}

console.log('test-parent-chip-count: ok')
