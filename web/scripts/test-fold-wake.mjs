import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)

const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
const rewindFilesUrl = loadTs('../src/terminal/rewindFiles.ts')
const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
const stepFormatUrl = loadTs('../src/terminal/stepFormat.ts')
const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
  '../i18n': i18nUrl,
  './activeStep': activeStepUrl,
  './rewindFiles': rewindFilesUrl,
  './shellCard': shellCardUrl,
})
const workGroupUrl = loadTs('../src/terminal/workGroup.ts', {
  './activeStep': activeStepUrl,
})
const convoSearchUrl = loadTs('../src/terminal/convoSearch.ts', {
  './convoItems': convoItemsUrl,
  './shellCard': shellCardUrl,
  './workGroup': workGroupUrl,
})
const convoFoldsUrl = loadTs('../src/terminal/convoFolds.ts', {
  '../i18n': i18nUrl,
  './convoItems': convoItemsUrl,
  './convoSearch': convoSearchUrl,
  './stepFormat': stepFormatUrl,
})

const convoItems = await import(convoItemsUrl)
const convoSearch = await import(convoSearchUrl)
const convoFolds = await import(convoFoldsUrl)
const { items } = convoItems
const { itemKey } = convoSearch
const { computeFolds, isWakeNote } = convoFolds

const userEntry = (seq, text, extra = {}) => ({
  seq,
  rev: 1,
  id: `u-${seq}`,
  role: 'user',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:00.000Z`,
  parts: [{ kind: 'text', text }],
  ...extra,
})

const textEntry = (seq, text) => ({
  seq,
  rev: 1,
  id: `a-${seq}`,
  role: 'assistant',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:05.000Z`,
  parts: [{ kind: 'text', text }],
})

const toolEntry = (seq, name, title, extra = {}) => ({
  seq,
  rev: 1,
  id: `t-${seq}`,
  role: 'assistant',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:02.000Z`,
  parts: [{ kind: 'tool', tool: { id: `tool_${seq}`, name, title, done: true, ...extra } }],
})

const thinkingEntry = (seq, text) => ({
  seq,
  rev: 1,
  id: `th-${seq}`,
  role: 'assistant',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:01.000Z`,
  parts: [{ kind: 'thinking', text }],
})

const eventEntry = (seq, event) => ({
  seq,
  rev: 1,
  id: `ev-${seq}`,
  role: 'note',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:03.000Z`,
  parts: [{ kind: 'event', event }],
})

const rawNoteEntry = (seq, text) => ({
  seq,
  rev: 1,
  id: `n-${seq}`,
  role: 'note',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:03.000Z`,
  parts: [{ kind: 'text', text }],
})

const summaryEntry = (seq, text) => ({
  seq,
  rev: 1,
  id: `sum-${seq}`,
  role: 'summary',
  ts: `2026-12-09T04:${String(seq % 60).padStart(2, '0')}:04.000Z`,
  parts: [{ kind: 'text', text }],
})

// Sanitized fixture mirroring the structure of a multi-wakeup turn (seq 1760–1786):
// - seq 1764–1767: ordinary turn (mid-work text + subagent call + final answer)
// - seq 1768–1785: turn woken multiple times by peer hand-backs, background agent/cmd completions,
//   and a Monitor event, finished once user message 1786 arrives.
function makeWakeTurnFixture() {
  return [
    rawNoteEntry(1760, 'Monitor event: "pipeline watch"\n[Monitor expired after 30m with 2 events delivered.]'),
    toolEntry(1761, 'Bash', 'Check pipeline log'),
    toolEntry(1762, 'Monitor', 'batch milestones'),
    textEntry(1763, 'Monitor is armed and watching batch milestones.'),
    userEntry(1764, 'Compare hosting options for a small demo service.'),
    textEntry(1765, 'Delegating pricing research to a background worker.'),
    toolEntry(1766, 'Agent', 'Research hosting options', { agent_id: 'agent-hosting' }),
    textEntry(1767, 'Research started; I will report back once results arrive.'),
    userEntry(1768, 'It will run for two months with a strict monthly budget.'),
    toolEntry(1769, 'SendMessage', 'agent-hosting', { detail: 'Budget constraint update' }),
    textEntry(1770, 'Noted: two months within budget. Passed the constraint to the research worker.'),
    eventEntry(1771, { kind: 'peer', from: 'general-purpose', text: '[Subagent hand-back] Dataset archive report.' }),
    textEntry(1772, 'Dataset archive was located. Starting a local backup before summarizing.'),
    toolEntry(1773, 'Bash', 'Archive dataset repository locally'),
    eventEntry(1774, { kind: 'task', task: 'agent', task_id: 'task-agent-1', status: 'done', text: 'Locate dataset archive' }),
    textEntry(1775, 'Dataset findings summary: repository verified, backup started, license check required.'),
    eventEntry(1776, { kind: 'task', task: 'cmd', task_id: 'task-cmd-1', status: 'done', code: 0, text: 'Archive dataset repository locally' }),
    toolEntry(1777, 'Bash', 'Verify archive contents and write note'),
    textEntry(1778, 'The local backup completed and passed verification.'),
    eventEntry(1779, { kind: 'peer', from: 'general-purpose', text: '[Subagent hand-back] Hosting comparison report.' }),
    textEntry(1780, 'Hosting comparison results: scale-to-zero GPU fits within the two-month budget.'),
    eventEntry(1781, { kind: 'task', task: 'agent', task_id: 'task-agent-2', status: 'done', text: 'Research hosting options' }),
    rawNoteEntry(1782, 'Monitor event: "batch milestones"\n12:56:02 job RUNNING=0 DONE=100'),
    textEntry(1783, 'Batch job finished 100/100; checking collection status.'),
    toolEntry(1784, 'Bash', 'Check collection status', { error: true, result: 'Command blocked' }),
    textEntry(1785, 'The monitor will report when collection finishes, so there is no need to wait here.'),
    userEntry(1786, 'How much does the cheapest on-demand option cost for two months?'),
  ]
}

const byKey = (list, key) => {
  const it = list.find((x) => itemKey(x) === key)
  assert.ok(it, `expected item with key ${key}`)
  return it
}

// 1. Multi-wakeup finished turn keeps post-wakeup answers visible & folds only per-segment process steps
{
  i18n.setLang('zh-CN')
  const list = items(makeWakeTurnFixture(), false, false)
  const folds = computeFolds(list)

  // Every reply written before a wake-up notification (or at turn end) MUST NOT be folded.
  for (const visibleKey of ['x1770.0', 'x1775.0', 'x1778.0', 'x1780.0', 'a1785.0']) {
    const it = byKey(list, visibleKey)
    assert.equal(folds.of.has(it), false, `${visibleKey} must stay visible (not folded)`)
  }

  // Single-item process segments (1769 before 1770; 1777 before 1778) must NOT be folded (< 2 items).
  assert.equal(folds.of.has(byKey(list, 'g1769.0')), false, 'single work item 1769 before answer 1770 must not fold')
  assert.equal(folds.of.has(byKey(list, 'g1777.0')), false, 'single work item 1777 before answer 1778 must not fold')

  // Segment [1772, 1773] before task-done note 1774: 1772 is mid-work text followed by work 1773 -> folded together.
  const f1772 = folds.of.get(byKey(list, 'x1772.0'))
  const f1773 = folds.of.get(byKey(list, 'g1773.0'))
  assert.ok(f1772, 'x1772.0 should be folded with g1773.0')
  assert.equal(f1772, f1773, 'x1772.0 and g1773.0 share one segment fold')
  const idx1772 = list.findIndex((x) => itemKey(x) === 'x1772.0')
  const fold1772 = folds.at.get(idx1772)
  assert.ok(fold1772, 'FoldLine placed at start of segment [1772, 1773]')
  assert.equal(fold1772.label, '1 条命令、1 段说明')

  // Last segment [1783, 1784] before answer 1785: folded together with failed command + text count.
  const f1783 = folds.of.get(byKey(list, 'x1783.0'))
  const f1784 = folds.of.get(byKey(list, 'g1784.0'))
  assert.ok(f1783, 'x1783.0 should be folded with g1784.0')
  assert.equal(f1783, f1784, 'x1783.0 and g1784.0 share the last segment fold')
  assert.notEqual(f1772, f1783, 'different wake segments in the same turn must have distinct fold keys')
  const idx1783 = list.findIndex((x) => itemKey(x) === 'x1783.0')
  const fold1783 = folds.at.get(idx1783)
  assert.ok(fold1783, 'FoldLine placed at start of last segment [1783, 1784]')
  assert.equal(fold1783.summary.failedTotal, 1)
  assert.equal(fold1783.label, '1 条命令（1 条出错）、1 段说明')

  // Earlier ordinary turn (1764 -> 1768): [text 1765, Agent 1766] before answer 1767 folds as before, now with text count.
  const f1765 = folds.of.get(byKey(list, 'x1765.0'))
  const f1766 = folds.of.get(byKey(list, 'g1766.0'))
  assert.ok(f1765 && f1765 === f1766, 'ordinary turn 1764 folds [x1765.0, g1766.0]')
  assert.equal(folds.of.has(byKey(list, 'a1767.0')), false, 'answer 1767 stays visible')
  const idx1765 = list.findIndex((x) => itemKey(x) === 'x1765.0')
  assert.equal(folds.at.get(idx1765)?.label, '1 个子智能体、1 段说明')

  // English labels check on the same fixture
  i18n.setLang('en')
  const listEn = items(makeWakeTurnFixture(), false, false)
  const foldsEn = computeFolds(listEn)
  assert.equal(foldsEn.at.get(listEn.findIndex((x) => itemKey(x) === 'x1765.0'))?.label, '1 subagent, 1 note')
  assert.equal(foldsEn.at.get(listEn.findIndex((x) => itemKey(x) === 'x1772.0'))?.label, '1 command, 1 note')
  assert.equal(foldsEn.at.get(listEn.findIndex((x) => itemKey(x) === 'x1783.0'))?.label, '1 command (1 failed), 1 note')
  i18n.setLang('zh-CN')
}

// 2. Ordinary turns (no wake-up notifications) behave identically to before, plus text count when texts are folded
{
  const ordinaryEntries = [
    userEntry(10, 'Inspect the build scripts.'),
    toolEntry(11, 'Read', 'package.json'),
    textEntry(12, 'Checking script targets next.'),
    toolEntry(13, 'Bash', 'npm test'),
    textEntry(14, 'Found another file to inspect.'),
    toolEntry(15, 'Read', 'tsconfig.json'),
    textEntry(16, 'All build scripts look healthy.'),
    // Second ordinary turn with only tool calls (no mid-work text): no text count in label
    userEntry(20, 'Run checks.'),
    toolEntry(21, 'Bash', 'lint'),
    eventEntry(22, { kind: 'compact', trigger: 'auto', pre: 100000, post: 10000 }),
    summaryEntry(23, 'Compacted summary.'),
    toolEntry(24, 'Bash', 'typecheck'),
    textEntry(25, 'Checks passed.'),
    // Third turn with only 1 step before answer: must not fold
    userEntry(30, 'Quick read.'),
    toolEntry(31, 'Read', 'README.md'),
    textEntry(32, 'Done.'),
    // Fourth turn (latest): must not fold even with many steps and a wake-up
    userEntry(40, 'Latest turn.'),
    toolEntry(41, 'Bash', 'step 1'),
    textEntry(42, 'Intermediate answer.'),
    eventEntry(43, { kind: 'task', task: 'cmd', status: 'done', text: 'bg job' }),
    toolEntry(44, 'Bash', 'step 2'),
    textEntry(45, 'Latest final answer.'),
  ]
  const list = items(ordinaryEntries, false, false)
  const folds = computeFolds(list)

  // Turn 10: 5 items folded into 1 fold, label lists 1 command, read 2 files, 2 notes
  const f10 = folds.of.get(byKey(list, 'g11.0'))
  assert.ok(f10)
  for (const k of ['g11.0', 'x12.0', 'g13.0', 'x14.0', 'g15.0']) {
    assert.equal(folds.of.get(byKey(list, k)), f10)
  }
  assert.equal(folds.of.has(byKey(list, 'a16.0')), false)
  const fold10 = folds.at.get(list.findIndex((x) => itemKey(x) === 'g11.0'))
  assert.equal(fold10?.label, '1 条命令、读取 2 个文件、2 段说明')

  // Turn 20: compact + summary does NOT split the turn; 2 tool calls folded with NO text part
  const f20 = folds.of.get(byKey(list, 'g21.0'))
  assert.ok(f20)
  assert.equal(folds.of.get(byKey(list, 'g24.0')), f20, 'compact note must not split a turn fold')
  assert.equal(folds.of.has(byKey(list, 'a25.0')), false)
  const fold20 = folds.at.get(list.findIndex((x) => itemKey(x) === 'g21.0'))
  assert.equal(fold20?.label, '2 条命令')
  assert.equal(fold20?.summary.parts.some((p) => p.cat === 'text'), false)

  // Turn 30: only 1 step -> not folded
  assert.equal(folds.of.has(byKey(list, 'g31.0')), false)

  // Turn 40 (latest): not folded
  assert.equal(folds.of.has(byKey(list, 'g41.0')), false)
  assert.equal(folds.of.has(byKey(list, 'x42.0')), false)
  assert.equal(folds.of.has(byKey(list, 'g44.0')), false)

  // English pluralization for 2 notes
  i18n.setLang('en')
  const listEn = items(ordinaryEntries, false, false)
  const foldsEn = computeFolds(listEn)
  assert.equal(
    foldsEn.at.get(listEn.findIndex((x) => itemKey(x) === 'g11.0'))?.label,
    '1 command, read 2 files, 2 notes',
  )
  i18n.setLang('zh-CN')
}

// 3. Non-wake-up notes (compact, warning/error notice, model, recap) do NOT split folds or expose mid-work text
{
  const entries = [
    userEntry(100, 'Refactor module.'),
    toolEntry(101, 'Read', 'a.ts'),
    textEntry(102, 'Still digging into callers before editing.'),
    eventEntry(103, { kind: 'compact', trigger: 'auto', pre: 80000, post: 12000 }),
    eventEntry(104, { kind: 'notice', level: 'warning', text: 'Session warning' }),
    eventEntry(105, { kind: 'notice', level: 'error', text: 'API retry error' }),
    rawNoteEntry(106, 'Set model to sonnet'),
    toolEntry(107, 'Edit', 'a.ts'),
    textEntry(108, 'Refactor complete.'),
    userEntry(109, 'Next task.'),
  ]
  const list = items(entries, false, false)
  const folds = computeFolds(list)
  const fk = folds.of.get(byKey(list, 'g101.0'))
  assert.ok(fk)
  assert.equal(folds.of.get(byKey(list, 'x102.0')), fk, 'mid-work text before non-wake notes must stay folded')
  assert.equal(folds.of.get(byKey(list, 'g107.0')), fk, 'work after non-wake notes stays in the same fold')
}

// 4. Multi-step segment before wake-up folds its own process while preserving trailing text(s),
//    even when a non-wake note (e.g. idle_compact + summary) sits between the text and the wake-up.
{
  const entries = [
    userEntry(200, 'Start two tasks.'),
    toolEntry(201, 'Read', 'config.yaml'),
    textEntry(202, 'Opening runner.'),
    toolEntry(203, 'Bash', 'start-worker'),
    textEntry(204, 'Worker launched; waiting for completion.'),
    eventEntry(205, { kind: 'idle_compact' }),
    summaryEntry(206, 'Idle summary.'),
    eventEntry(207, { kind: 'task', task: 'cmd', status: 'done', text: 'start-worker' }),
    toolEntry(208, 'Read', 'out.log'),
    textEntry(209, 'Inspecting output.'),
    toolEntry(210, 'Bash', 'summarize'),
    textEntry(211, 'Final report ready.'),
    userEntry(212, 'Thanks.'),
  ]
  const list = items(entries, false, false)
  const folds = computeFolds(list)

  // Segment 1: [201, 202, 203] folded; 204 stays visible despite idle_compact + summary before wake-up 207
  assert.equal(folds.of.has(byKey(list, 'x204.0')), false, 'segment answer 204 before idle_compact+wakeup must stay visible')
  const fSeg1 = folds.of.get(byKey(list, 'g201.0'))
  assert.ok(fSeg1)
  assert.equal(folds.of.get(byKey(list, 'x202.0')), fSeg1)
  assert.equal(folds.of.get(byKey(list, 'g203.0')), fSeg1)

  // Segment 2: [208, 209, 210] folded into a second fold; 211 stays visible
  assert.equal(folds.of.has(byKey(list, 'a211.0')), false)
  const fSeg2 = folds.of.get(byKey(list, 'g208.0'))
  assert.ok(fSeg2)
  assert.notEqual(fSeg1, fSeg2)
  assert.equal(folds.of.get(byKey(list, 'x209.0')), fSeg2)
  assert.equal(folds.of.get(byKey(list, 'g210.0')), fSeg2)
}

// 5. Scheduled task firing between two user messages splits cleanly and preserves both answers
{
  const entries = [
    userEntry(300, 'Set up periodic check.'),
    toolEntry(301, 'Read', 'job.yaml'),
    textEntry(302, 'Creating schedule.'),
    toolEntry(303, 'CronCreate', 'hourly check'),
    textEntry(304, 'Periodic check is scheduled.'),
    eventEntry(305, { kind: 'scheduled', text: 'Check service health', loop: true }),
    toolEntry(306, 'Bash', 'curl health'),
    textEntry(307, 'Parsing health metrics.'),
    toolEntry(308, 'Read', 'metrics.json'),
    textEntry(309, 'Service is healthy.'),
    userEntry(310, 'Stop the schedule.'),
  ]
  const list = items(entries, false, false)
  const folds = computeFolds(list)

  assert.equal(folds.of.has(byKey(list, 'a304.0')), false, 'user turn answer before scheduled task stays visible')
  assert.equal(folds.of.has(byKey(list, 'a309.0')), false, 'scheduled turn answer stays visible')
  const fUser = folds.of.get(byKey(list, 'g301.0'))
  const fSched = folds.of.get(byKey(list, 'g306.0'))
  assert.ok(fUser && fSched && fUser !== fSched, 'user turn and scheduled turn fold separately')
  assert.equal(folds.of.get(byKey(list, 'x302.0')), fUser)
  assert.equal(folds.of.get(byKey(list, 'g303.0')), fUser)
  assert.equal(folds.of.get(byKey(list, 'x307.0')), fSched)
  assert.equal(folds.of.get(byKey(list, 'g308.0')), fSched)
}

// 6. Fold containing thinking-only work + text shows text count (not generic fallback)
{
  const entries = [
    userEntry(400, 'Explain design.'),
    thinkingEntry(401, 'Thinking about option A.'),
    textEntry(402, 'Drafting first point.'),
    thinkingEntry(403, 'Refining.'),
    textEntry(404, 'Final design explanation.'),
    userEntry(405, 'Got it.'),
  ]
  const list = items(entries, false, false)
  const folds = computeFolds(list)
  const idx = list.findIndex((x) => itemKey(x) === 'g401.0')
  assert.equal(folds.at.get(idx)?.label, '1 段说明')
}

// 7. Fold key stability across re-renders, appended new entries, and prepended older entries
{
  const base = makeWakeTurnFixture()
  const list1 = items(base, false, false)
  const folds1 = computeFolds(list1)
  const keys1 = [...folds1.at.values()].map((f) => f.key)
  assert.equal(new Set(keys1).size, keys1.length, 'all fold keys in a conversation must be unique')
  assert.ok(keys1.length >= 3, 'fixture should produce at least 3 folds')

  // Repeated render with identical data produces identical keys
  const list2 = items(makeWakeTurnFixture(), false, false)
  const folds2 = computeFolds(list2)
  assert.deepEqual([...folds2.at.values()].map((f) => f.key), keys1, 'keys must be deterministic across renders')

  // Appending new entries (live turn streaming and then another turn starting) keeps all earlier fold keys unchanged
  const withAppended = [
    ...makeWakeTurnFixture(),
    toolEntry(1787, 'Read', 'pricing.md'),
    textEntry(1788, 'Cheapest option is around 220 RMB.'),
    userEntry(1789, 'Sounds good.'),
  ]
  const list3 = items(withAppended, false, false)
  const folds3 = computeFolds(list3)
  const keys3 = new Set([...folds3.at.values()].map((f) => f.key))
  for (const k of keys1) {
    assert.equal(keys3.has(k), true, `appending new entries must preserve fold key ${k}`)
  }

  // Prepending older entries (loadOlder) keeps all existing fold keys unchanged
  const withPrepended = [
    userEntry(1750, 'Earlier question.'),
    toolEntry(1751, 'Read', 'old.md'),
    textEntry(1752, 'Checking old notes.'),
    toolEntry(1753, 'Bash', 'ls'),
    textEntry(1754, 'Earlier answer.'),
    ...makeWakeTurnFixture(),
  ]
  const list4 = items(withPrepended, false, false)
  const folds4 = computeFolds(list4)
  const keys4 = new Set([...folds4.at.values()].map((f) => f.key))
  for (const k of keys1) {
    assert.equal(keys4.has(k), true, `prepending older entries must preserve fold key ${k}`)
  }
}

// 8. isWakeNote classification relies on structured event kinds / said icons, never raw English wording
{
  const makeNote = (e) => ({ kind: 'note', e })
  assert.equal(isWakeNote(makeNote(eventEntry(1, { kind: 'peer', from: 'sub', text: '任意中文报告' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(2, { kind: 'task', task: 'cmd', status: 'done', text: '构建完成' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(3, { kind: 'task', task: 'agent', status: 'failed', text: '子代理失败' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(4, { kind: 'scheduled', text: '定时巡检' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(5, { kind: 'said', ic: 'monitor', text: '监控事件' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(6, { kind: 'said', ic: 'bg', text: '后台命令已停止' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(7, { kind: 'said', ic: 'agent', text: '后台智能体失败' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(8, { kind: 'said', ic: 'goal', text: '目标巡检' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(9, { kind: 'goal', met: false, set: false, goal: '完成报告' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(13, { kind: 'notice', level: 'notice', text: 'Background command is still running after 120s' }))), true)
  assert.equal(isWakeNote(makeNote(eventEntry(17, { kind: 'notice', text: 'Default-level notice wakeup' }))), true)

  // Non-wake notes
  assert.equal(isWakeNote(makeNote(eventEntry(10, { kind: 'goal', set: true, goal: '完成报告' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(11, { kind: 'compact', trigger: 'auto' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(12, { kind: 'idle_compact' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(18, { kind: 'notice', level: 'warning', text: 'Unknown command: /restart' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(19, { kind: 'notice', level: 'warn', text: 'Rate limit retry warning' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(20, { kind: 'notice', level: 'error', text: 'API error notice' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(14, { kind: 'model', model: 'sonnet' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(15, { kind: 'said', ic: 'rename', text: '已改名' }))), false)
  assert.equal(isWakeNote(makeNote(eventEntry(16, { kind: 'recap', text: 'Away recap' }))), false)
}

// 9. AGY background-command / timer EventNotice (kind='notice', level='notice') preserves
//    pre-wakeup LLM text while folding each segment's own tool steps cleanly.
{
  const agyWakeEntries = [
    userEntry(500, 'Build and verify the release package.'),
    toolEntry(501, 'Read', 'Makefile'),
    textEntry(502, 'Starting background build command.'),
    toolEntry(503, 'Bash', 'make release'),
    textEntry(504, 'Release build started in background; waiting for completion.'),
    eventEntry(505, { kind: 'notice', level: 'notice', text: 'Background command is still running after 120s: make release' }),
    toolEntry(506, 'Read', 'build.log'),
    textEntry(507, 'Checking remaining build steps.'),
    toolEntry(508, 'Bash', 'tail -n 20 build.log'),
    textEntry(509, 'Build is at 80% and making steady progress.'),
    userEntry(510, 'Thanks, keep watching.'),
  ]
  const list = items(agyWakeEntries, false, false)
  const folds = computeFolds(list)

  // Both pre-wakeup LLM text 1 (504) and post-wakeup LLM text 2 (509) MUST stay visible!
  assert.equal(folds.of.has(byKey(list, 'x504.0')), false, 'AGY pre-wakeup LLM text 504 must stay visible')
  assert.equal(folds.of.has(byKey(list, 'a509.0')), false, 'AGY post-wakeup LLM text 509 must stay visible')

  // Segment 1 tool steps [501, 502, 503] fold together above 504
  const f1 = folds.of.get(byKey(list, 'g501.0'))
  assert.ok(f1, 'AGY segment 1 tool steps must fold')
  assert.equal(folds.of.get(byKey(list, 'x502.0')), f1)
  assert.equal(folds.of.get(byKey(list, 'g503.0')), f1)

  // Segment 2 tool steps [506, 507, 508] fold together above 509
  const f2 = folds.of.get(byKey(list, 'g506.0'))
  assert.ok(f2, 'AGY segment 2 tool steps must fold')
  assert.notEqual(f1, f2, 'pre-wakeup and post-wakeup segments must have separate folds')
  assert.equal(folds.of.get(byKey(list, 'x507.0')), f2)
  assert.equal(folds.of.get(byKey(list, 'g508.0')), f2)

  // Also verify foldLatest=true when turn 500 is the latest ended turn (no user 510 yet)
  const endedLatest = agyWakeEntries.slice(0, -1)
  const listLatest = items(endedLatest, false, false)
  const foldsLatest = computeFolds(listLatest, undefined, { foldLatest: true })
  assert.equal(foldsLatest.of.has(byKey(listLatest, 'x504.0')), false, 'foldLatest must keep AGY pre-wakeup LLM text visible')
  assert.equal(foldsLatest.of.has(byKey(listLatest, 'a509.0')), false, 'foldLatest must keep AGY final LLM text visible')
  assert.ok(foldsLatest.of.get(byKey(listLatest, 'g501.0')))
  assert.ok(foldsLatest.of.get(byKey(listLatest, 'g506.0')))
}

console.log('test-fold-wake: ok')
