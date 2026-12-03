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

const {
  parentChildCounts,
  parentToggleLabels,
  rowTasks,
  runningBgCmdCount,
  runningBgTaskCount,
} = order

const {
  conversationRunningItems,
  filterHostCmds,
  liveRowCmds,
  mergeRowTasks,
} = side

// 1. Only running background tasks (commands and/or CLI subagents)
{
  const runningCmds = [
    { kind: 'cmd', id: 'c1', name: 'Watch CI', cmd: 'gh run watch', live: true },
    { kind: 'cmd', id: 'c2', name: 'Dev server', cmd: 'pnpm dev', live: true },
    { kind: 'cmd', id: 'c3', name: 'Tail logs', cmd: 'tail -f app.log' }, // live undefined -> treated as live
  ]
  const cmds = {
    n: 3,
    list: runningCmds.map((c) => ({ task: c.id, title: c.cmd, desc: c.name })),
  }
  const counts = parentChildCounts({ tasks: runningCmds, cmds }, 0)
  assert.equal(counts.count, 3)
  assert.equal(counts.subagentCount, 0)
  assert.equal(counts.runningCmdCount, 3)
  assert.equal(counts.runningCliCount, 0)
  assert.equal(counts.runningBgCount, 3)
  assert.equal(counts.endedBgCount, 0)
  assert.equal(counts.hasToggle, true)
  // Matches conversation header running count from the same shared function
  assert.equal(runningBgCmdCount(cmds), 3)
  assert.equal(runningBgTaskCount({ tasks: runningCmds, cmds }), 3)

  // While parent is working (cmds is undefined, only tasks present)
  const workingCounts = parentChildCounts({ tasks: runningCmds }, 0)
  assert.equal(workingCounts.count, 3)
  assert.equal(workingCounts.runningCmdCount, 3)
  assert.equal(workingCounts.hasToggle, true)

  // Running CLI subagent + running command
  const cliAndCmd = [
    { kind: 'agent', id: 'a1', name: 'Codex review', agent: 'codex', task: 't-cli', live: true },
    { kind: 'cmd', id: 'c1', name: 'Watch CI', cmd: 'gh run watch', live: true },
  ]
  const cliCounts = parentChildCounts({ tasks: cliAndCmd, cmds: { n: 1, list: [{ task: 'c1', title: 'gh run watch' }] } }, 0)
  assert.equal(cliCounts.count, 2)
  assert.equal(cliCounts.runningCliCount, 1)
  assert.equal(cliCounts.runningCmdCount, 1)
  assert.equal(cliCounts.runningBgCount, 2)
  assert.equal(cliCounts.hasToggle, true)

  i18n.setLang('zh-CN')
  assert.deepEqual(parentToggleLabels(counts, false, i18n.t), {
    ariaLabel: '收起 3 条运行中的命令',
    title: '后台命令 3',
  })
  assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
    ariaLabel: '展开 3 条运行中的命令',
    title: '后台命令 3',
  })
  i18n.setLang('en')
  assert.deepEqual(parentToggleLabels(counts, false, i18n.t), {
    ariaLabel: 'Collapse 3 running commands',
    title: '3 background commands',
  })
  assert.deepEqual(parentToggleLabels(counts, true, i18n.t), {
    ariaLabel: 'Expand 3 running commands',
    title: '3 background commands',
  })
}

// 2. Only ended / failed background tasks -> count is 0, fold button stays visible (arrow-only) with accurate aria-label
{
  const endedTasks = [
    { kind: 'cmd', id: 'e1', name: 'Build web', status: 'done', code: 0, live: false },
    { kind: 'cmd', id: 'e2', name: 'Run tests', status: 'failed', code: 2, live: false },
    { kind: 'cmd', id: 'e3', name: 'Watch PR', status: 'stopped', live: false },
  ]
  const counts = parentChildCounts({ tasks: endedTasks }, 0)
  assert.equal(counts.count, 0)
  assert.equal(counts.runningBgCount, 0)
  assert.equal(counts.endedCmdCount, 3)
  assert.equal(counts.endedBgCount, 3)
  assert.equal(counts.hasToggle, true)
  assert.equal(runningBgTaskCount({ tasks: endedTasks }), 0)

  // Stale cmds referencing those same ended IDs must still yield 0
  const staleCmds = { n: 3, list: endedTasks.map((x) => ({ task: x.id, title: x.name })) }
  assert.equal(runningBgCmdCount(staleCmds, endedTasks), 0)
  assert.equal(parentChildCounts({ tasks: endedTasks, cmds: staleCmds }, 0).count, 0)

  // Accurate aria-label & title for plural ended commands (zh-CN and en)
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
  const singleEnded = parentChildCounts({ tasks: [endedTasks[0]] }, 0)
  assert.equal(singleEnded.count, 0)
  assert.equal(singleEnded.hasToggle, true)
  i18n.setLang('zh-CN')
  assert.equal(parentToggleLabels(singleEnded, true, i18n.t).ariaLabel, '展开 1 条已结束的命令')
  assert.equal(parentToggleLabels(singleEnded, false, i18n.t).ariaLabel, '收起 1 条已结束的命令')
  i18n.setLang('en')
  assert.equal(parentToggleLabels(singleEnded, true, i18n.t).ariaLabel, 'Expand 1 finished command')
  assert.equal(parentToggleLabels(singleEnded, false, i18n.t).ariaLabel, 'Collapse 1 finished command')

  // Ended background CLI agent + ended command -> generic ended background task label
  const endedMixed = parentChildCounts({
    tasks: [
      { kind: 'agent', id: 'cli-old', name: 'Old codex', agent: 'codex', live: false },
      endedTasks[0],
    ],
  }, 0)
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
    kind: 'cmd',
    id: `run-${i + 1}`,
    name: `Running cmd ${i + 1}`,
    cmd: `sleep ${60 + i}`,
    live: true,
  }))
  const endedFourteen = Array.from({ length: 14 }, (_, i) => ({
    kind: 'cmd',
    id: `end-${i + 1}`,
    name: `Finished cmd ${i + 1}`,
    cmd: `echo ${i + 1}`,
    status: i % 4 === 0 ? 'failed' : 'done',
    code: i % 4 === 0 ? 1 : 0,
    live: false,
  }))
  const rawCmds = {
    n: 5,
    list: liveFive.map((c) => ({ task: c.id, title: c.cmd, desc: c.name })),
  }
  const tasks = [...liveFive, ...endedFourteen]
  const cmds = liveRowCmds(tasks, { rawCmds, turnOver: true })
  const counts = parentChildCounts({ tasks, cmds }, 0)
  assert.equal(counts.count, 5, 'chip count must be 5 (not 19)')
  assert.equal(counts.runningCmdCount, 5)
  assert.equal(counts.endedCmdCount, 14)
  assert.equal(counts.hasToggle, true)
  // Header count matches chip count via shared runningBgCmdCount
  assert.equal(runningBgCmdCount(cmds), 5)
}

// 4. With nested subagent rows (regardless of subagent status) + running & ended background tasks
{
  const tasks = [
    { kind: 'agent', id: 'cli-1', name: 'Neon audit', agent: 'agy', task: 't-agy', live: true },
    { kind: 'cmd', id: 'r1', name: 'Watch CI', live: true },
    { kind: 'cmd', id: 'e1', name: 'Done build', status: 'done', live: false },
    { kind: 'cmd', id: 'e2', name: 'Failed lint', status: 'failed', code: 1, live: false },
  ]
  const cmds = { n: 1, list: [{ task: 'r1', title: 'gh run watch' }] }
  // 3 nested subagents (e.g. 1 working, 1 idle, 1 done) + 1 live CLI + 1 live cmd = 5; 2 ended cmds excluded
  const counts = parentChildCounts({ tasks, cmds }, 3)
  assert.equal(counts.count, 5)
  assert.equal(counts.subagentCount, 3)
  assert.equal(counts.runningCliCount, 1)
  assert.equal(counts.runningCmdCount, 1)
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
  assert.equal(subAndEndedOnly.subagentCount, 2)
  assert.equal(subAndEndedOnly.runningBgCount, 0)
  assert.equal(subAndEndedOnly.endedCmdCount, 2)
  assert.equal(subAndEndedOnly.hasToggle, true)
}

// 5. Host-truncated 9 running commands (cmds.n = 9, cmds.list capped at 8)
{
  const eightHostList = Array.from({ length: 8 }, (_, i) => ({
    task: `h${i + 1}`,
    title: `watch-job-${i + 1}`,
    desc: `Job ${i + 1}`,
    since: 1700000000000 + i * 1000,
  }))
  const endedCmds = [
    { id: 'done-1', what: 'Old build', cmd: 'make build', status: 'done', ended_at: '2026-12-03T09:00:00.000Z' },
    { id: 'done-2', what: 'Old test', cmd: 'make test', status: 'failed', code: 1, ended_at: '2026-12-03T09:05:00.000Z' },
  ]

  // 5a. Host sends n=9 with 8 items in list and explicit 9 task IDs in cmds.tasks
  const raw9WithTasks = {
    n: 9,
    list: eightHostList,
    tasks: [...eightHostList.map((c) => c.task), 'h9'],
  }
  const mergedTasks = mergeRowTasks(rowTasks([], raw9WithTasks), undefined, { endedCmds })
  const mergedCmds = liveRowCmds(mergedTasks, { rawCmds: raw9WithTasks, endedCmds, turnOver: true })
  const runningItems = conversationRunningItems([], mergedTasks)
  const hostCmds = filterHostCmds(mergedCmds, runningItems)

  assert.equal(runningBgCmdCount(hostCmds), 9, 'conversation header must count all 9 host-truncated commands')
  const counts9 = parentChildCounts({ tasks: mergedTasks, cmds: mergedCmds }, 0)
  assert.equal(counts9.count, 9, 'parent chip must count all 9 host-truncated commands and exclude the 2 ended ones')
  assert.equal(counts9.runningCmdCount, 9)
  assert.equal(counts9.endedCmdCount, 2)
  assert.equal(counts9.hasToggle, true)

  // 5b. Host sends n=9 with 8 items in list and NO cmds.tasks array
  const raw9NoTaskIds = { n: 9, list: eightHostList }
  const mergedCmdsNoIds = liveRowCmds(mergedTasks, { rawCmds: raw9NoTaskIds, endedCmds, turnOver: true })
  assert.equal(runningBgCmdCount(mergedCmdsNoIds), 9)
  assert.equal(parentChildCounts({ tasks: mergedTasks, cmds: mergedCmdsNoIds }, 0).count, 9)

  // 5c. 9 host commands where the 9th overflow command (h9) is promoted to a live CLI subagent -> still 9 total (no double-count)
  const promotedOverflowTasks = [
    { kind: 'agent', id: 'cli-9', name: 'Codex on h9', agent: 'codex', task: 'h9', live: true },
    ...mergedTasks,
  ]
  const countsPromoted = parentChildCounts({ tasks: promotedOverflowTasks, cmds: raw9WithTasks }, 0)
  assert.equal(countsPromoted.runningCliCount, 1)
  assert.equal(countsPromoted.runningCmdCount, 8)
  assert.equal(countsPromoted.count, 9)

  // 5d. 9 host commands + 2 nested subagents + 2 ended commands -> 2 + 9 = 11
  assert.equal(parentChildCounts({ tasks: mergedTasks, cmds: mergedCmds }, 2).count, 11)
}

// 6. Empty row and native non-CLI bgTasks (otherTasks) do not trigger parent fold toggle
{
  const empty = parentChildCounts({}, 0)
  assert.equal(empty.count, 0)
  assert.equal(empty.hasToggle, false)

  const onlyNativeSub = parentChildCounts(
    { tasks: [{ kind: 'agent', id: 'native-1', name: 'Explore codebase', live: true }] },
    0,
  )
  assert.equal(onlyNativeSub.count, 0)
  assert.equal(onlyNativeSub.hasToggle, false)
}

// 7. i18n parity & UI wiring guards across desktop sidebar, phone list, tablet picker, header, and hover tooltip
{
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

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

  assert.ok(convoSrc.includes('const hostCmdCount = runningBgCmdCount(hostCmds)'), 'conversation header must use shared runningBgCmdCount')
  assert.ok(convoSrc.includes('const subCounts = parentChildCounts(r, kidsInList.length)'), 'AgentList must use shared parentChildCounts')
  assert.ok(convoSrc.includes('const subLabels = sub ? parentToggleLabels(sub.counts, sub.collapsed, t) : null'), 'AgentList must use shared parentToggleLabels')
  assert.ok(convoSrc.includes('const tipLiveCmdCount = runningBgCmdCount(tipRow.cmds, tipRow.tasks)'), 'hover tooltip must use shared runningBgCmdCount')
  assert.ok(convoSrc.includes('{sub.count > 0 && sub.count}'), 'flat fold pill must omit number when count is 0')
  assert.ok(convoSrc.includes('{sub.count > 0 && <span>{sub.count}</span>}'), 'accessible fold pill must omit number when count is 0')
  assert.ok(cssSrc.includes('.convo-list-kids.is-icon-only'), 'terminal.css must style icon-only flat fold pill')
  assert.ok(cssSrc.includes('.convo-list-subpill.is-icon-only'), 'terminal.css must style icon-only accessible fold pill')
}

console.log('test-parent-chip-count: ok')
