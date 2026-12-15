import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, stubs = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = fs.readFileSync(full, 'utf8')
  let out = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return 'data:text/javascript;base64,' + Buffer.from(out).toString('base64')
}

const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
const {
  computeElapsedMs,
  findCurrentTurnStartTs,
  formatElapsedClock,
  isPureLiveWorkItem,
  resolveActiveTurnStart,
  resolveRunningBarInfo,
  resolveRunningBarTokensText,
  shouldShowRunningBar,
  shouldSuppressHeaderWorkingStatus,
  shouldSuppressInlineLiveWork,
} = await import(loadTs('../src/terminal/runningStatusBar.ts', { './activeStep': activeStepUrl }))

const toolName = (n) => n
const partTime = (p) => p.ts

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')

// 1. Wall-clock elapsed calculation survives backgrounding/sleep jumps.
const start = 1_700_000_000_000
assert.equal(computeElapsedMs(start, start + 9_400), 9_400)
assert.equal(formatElapsedClock(computeElapsedMs(start, start + 9_400)), '0:09')
// Backgrounded for 5 minutes 42 seconds, then resumed:
assert.equal(formatElapsedClock(computeElapsedMs(start, start + (5 * 60 + 42) * 1000)), '5:42')
// Long running (>1 hour):
assert.equal(formatElapsedClock(computeElapsedMs(start, start + (3600 + 3 * 60 + 5) * 1000)), '1:03:05')
// Clock skew / missing timestamp guards:
assert.equal(computeElapsedMs(start, start - 5000), 0)
assert.equal(computeElapsedMs(0, start), 0)
assert.equal(formatElapsedClock(-100), '0:00')

// 2. Live Bash tool resolves cleanly, strips leading cd, keeps full command in fullText.
const bashPart = {
  kind: 'tool',
  tool: {
    id: 't1',
    name: 'Bash',
    title: '',
    detail: 'cd /home/dev/project && go test -v -count=1 ./internal/web -run TestTurnSummary',
    done: false,
  },
  ts: '2026-12-14T10:00:05Z',
}
const bashInfo = resolveRunningBarInfo({
  list: [
    { kind: 'user', e: { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'run tests' }] } },
    { kind: 'work', key: 'w1', steps: [bashPart], live: true, busy: bashPart },
  ],
  fallbackStartedAt: Date.parse('2026-12-14T10:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s.split('\n')[0],
  partTimeOf: partTime,
})
assert.equal(bashInfo.isTool, true)
assert.equal(bashInfo.toolLabel, 'Bash')
assert.equal(bashInfo.desc, 'go test -v -count=1 ./internal/web -run TestTurnSummary')
assert.equal(bashInfo.fullText, 'cd /home/dev/project && go test -v -count=1 ./internal/web -run TestTurnSummary')
assert.equal(bashInfo.startedAt, Date.parse('2026-12-14T10:00:00Z'))

// 3. Live Edit tool shortens deep file path in desc, preserves full path in fullText.
const editPart = {
  kind: 'tool',
  tool: {
    id: 't2',
    name: 'Edit',
    detail: '/home/ihainan/projects/corral/internal/convo/turn_summary_test.go',
    done: false,
  },
}
const editInfo = resolveRunningBarInfo({
  list: [
    { kind: 'user', e: { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'fix' }] } },
    { kind: 'work', key: 'w2', steps: [editPart], live: true },
  ],
  fallbackStartedAt: Date.parse('2026-12-14T10:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(editInfo.isTool, true)
assert.equal(editInfo.toolLabel, 'Edit')
assert.equal(editInfo.desc, '…/internal/convo/turn_summary_test.go')
assert.equal(editInfo.fullText, '/home/ihainan/projects/corral/internal/convo/turn_summary_test.go')

// 4. Thinking busy part resolves to thinkingLabel + summary + full thought text.
const thinkPart = {
  kind: 'thinking',
  text: 'Analyzing parser fixtures\nChecking Claude and Codex edge cases.',
}
const thinkInfo = resolveRunningBarInfo({
  list: [
    { kind: 'work', key: 'w3', steps: [thinkPart], live: true, busy: thinkPart },
  ],
  fallbackStartedAt: 12345,
  thinkingLabel: '思考中',
  workingLabel: '正在工作',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s.split('\n')[0],
  partTimeOf: partTime,
})
assert.equal(thinkInfo.isThinking, true)
assert.equal(thinkInfo.toolLabel, '思考中')
assert.equal(thinkInfo.desc, 'Analyzing parser fixtures')
assert.equal(thinkInfo.fullText, thinkPart.text)

// 5. Fallback when working with no live tool yet (and must NOT leak an earlier turn's tool).
const prevTool = { kind: 'tool', tool: { id: 'old', name: 'Bash', detail: 'echo old', done: false } }
const fallbackInfo = resolveRunningBarInfo({
  list: [
    { kind: 'work', key: 'w-old', steps: [prevTool], live: true, busy: prevTool },
    { kind: 'user', e: { seq: 2, role: 'user', ts: '2026-12-14T10:05:00Z', parts: [{ kind: 'text', text: 'next turn' }] } },
  ],
  fallbackStartedAt: Date.parse('2026-12-14T10:05:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(fallbackInfo.isTool, false)
assert.equal(fallbackInfo.toolLabel, 'Working')
assert.equal(fallbackInfo.desc, '')

// 5b. Review #10: Scheduled task turn fires at 11:00 after a 10:00 user prompt,
//     tool starts at 11:00:05, page opened/resumed at 11:00:10 -> MUST show 0:10
//     (NOT 1:00:10 from the 10:00 user prompt).
const schedTool = {
  kind: 'tool',
  tool: { id: 'cron_t1', name: 'Bash', detail: 'python3 check_health.py', done: false },
  ts: '2026-12-14T11:00:05Z',
}
const schedInfo = resolveRunningBarInfo({
  list: [
    { kind: 'user', e: { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'set up hourly cron' }] } },
    { kind: 'answer', key: 'a1', text: 'Scheduled.', ts: '2026-12-14T10:00:10Z' },
    { kind: 'note', e: { seq: 3, role: 'note', ts: '2026-12-14T11:00:00Z', parts: [{ kind: 'event', event: { kind: 'scheduled', text: 'hourly check' } }] } },
    { kind: 'work', key: 'w-sched', steps: [schedTool], live: true, busy: schedTool },
  ],
  // Even if caller passes stale 10:00 fallbackStartedAt, wake boundary MUST win!
  fallbackStartedAt: Date.parse('2026-12-14T10:00:00Z'),
  agentSince: Date.parse('2026-12-14T11:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(schedInfo.startedAt, Date.parse('2026-12-14T11:00:00Z'))
assert.equal(
  formatElapsedClock(computeElapsedMs(schedInfo.startedAt, Date.parse('2026-12-14T11:00:10Z'))),
  '0:10',
  'Review #10: scheduled turn timer must count from scheduled wake start (0:10), not 10:00 user message (1:00:10)',
)

// 5c. Post-answer wake turn without explicit note timestamp still uses agentSince/step time, not 10:00 user prompt.
const schedNoNoteTs = resolveRunningBarInfo({
  list: [
    { kind: 'user', e: { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'set up hourly cron' }] } },
    { kind: 'answer', key: 'a1', text: 'Scheduled.', ts: '2026-12-14T10:00:10Z' },
    { kind: 'work', key: 'w-sched2', steps: [schedTool], live: true, busy: schedTool },
  ],
  fallbackStartedAt: Date.parse('2026-12-14T10:00:00Z'),
  agentSince: Date.parse('2026-12-14T11:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(schedNoNoteTs.startedAt, Date.parse('2026-12-14T11:00:00Z'))

// 5d. Round 3 Review2 #14: Background task completion arriving MID-TURN while
//     a foreground Bash tool is still running MUST NOT reset the turn timer
//     (10:00 user -> 10:01 sleep 240 running -> 10:02 bg task done -> 10:02:10
//     must display 2:10, NOT 0:10, and still show Bash: sleep 240).
const fgSleepTool = {
  kind: 'tool',
  tool: { id: 'fg_sleep', name: 'Bash', detail: 'sleep 240', done: false },
  ts: '2026-12-14T10:01:00Z',
}
const midTurnTaskNote = {
  seq: 3,
  role: 'note',
  ts: '2026-12-14T10:02:00Z',
  parts: [{ kind: 'event', event: { kind: 'task', task: 'cmd', task_id: 'b1', status: 'done', code: 0, text: 'tests' } }],
}
const midTurnEntries = [
  { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'run task' }] },
  { seq: 2, role: 'assistant', ts: '2026-12-14T10:01:00Z', parts: [fgSleepTool] },
  midTurnTaskNote,
]
assert.equal(
  findCurrentTurnStartTs(midTurnEntries),
  Date.parse('2026-12-14T10:00:00Z'),
  'Review2 #14: findCurrentTurnStartTs must ignore mid-turn bg task completion note',
)
const midTurnInfo = resolveRunningBarInfo({
  list: [
    { kind: 'user', e: midTurnEntries[0] },
    { kind: 'work', key: 'w-fg', steps: [fgSleepTool], live: true, busy: fgSleepTool },
    { kind: 'note', e: midTurnTaskNote },
  ],
  fallbackStartedAt: findCurrentTurnStartTs(midTurnEntries),
  agentSince: Date.parse('2026-12-14T10:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(midTurnInfo.startedAt, Date.parse('2026-12-14T10:00:00Z'))
assert.equal(
  formatElapsedClock(computeElapsedMs(midTurnInfo.startedAt, Date.parse('2026-12-14T10:02:10Z'))),
  '2:10',
  'Review2 #14: timer must remain 2:10 after mid-turn bg task completion, not reset to 0:10',
)
assert.equal(midTurnInfo.isTool, true)
assert.equal(midTurnInfo.toolLabel, 'Bash')
assert.equal(midTurnInfo.desc, 'sleep 240')

// 5e. Round 4 #3: 10:00 user -> 10:01 assistant progress text -> 10:02 bg task
//     completed -> 10:03 Bash running. Neither the top header timer nor the
//     bottom running status bar may reset to 10:02; BOTH must share 10:00.
const progressEntries = [
  { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'deploy and verify' }] },
  { seq: 2, role: 'assistant', ts: '2026-12-14T10:01:00Z', parts: [{ kind: 'text', text: 'Step 1 done, running checks next.' }] },
  { seq: 3, role: 'note', ts: '2026-12-14T10:02:00Z', parts: [{ kind: 'event', event: { kind: 'task', task: 'cmd', task_id: 'b2', status: 'done', code: 0, text: 'build' } }] },
  { seq: 4, role: 'assistant', ts: '2026-12-14T10:03:00Z', parts: [{ kind: 'tool', tool: { id: 'fg_verify', name: 'Bash', detail: 'make verify', done: false } }] },
]
const progressBashPart = { kind: 'tool', tool: { id: 'fg_verify', name: 'Bash', detail: 'make verify', done: false }, ts: '2026-12-14T10:03:00Z' }
const progressList = [
  { kind: 'user', e: progressEntries[0] },
  { kind: 'text', key: 't2', text: 'Step 1 done, running checks next.' },
  { kind: 'note', e: progressEntries[2] },
  { kind: 'work', key: 'w4', steps: [progressBashPart], live: true, busy: progressBashPart },
]
const rawFallbackTs = findCurrentTurnStartTs(progressEntries)
assert.equal(rawFallbackTs, Date.parse('2026-12-14T10:00:00Z'), 'Round 4 #3: findCurrentTurnStartTs must not reset on mid-turn task notice after progress text')
const topStartedAt = resolveActiveTurnStart({
  list: progressList,
  fallbackStartedAt: rawFallbackTs,
  agentSince: Date.parse('2026-12-14T10:00:00Z'),
  partTimeOf: partTime,
})
const bottomInfo = resolveRunningBarInfo({
  list: progressList,
  fallbackStartedAt: topStartedAt,
  agentSince: Date.parse('2026-12-14T10:00:00Z'),
  thinkingLabel: 'Thinking',
  workingLabel: 'Working',
  toolDisplayName: toolName,
  thoughtTitleOf: (s) => s,
  partTimeOf: partTime,
})
assert.equal(topStartedAt, Date.parse('2026-12-14T10:00:00Z'), 'Round 4 #3: top header timer must stay at 10:00')
assert.equal(bottomInfo.startedAt, topStartedAt, 'Round 4 #3: top and bottom timers must share the exact same turn start')
assert.equal(formatElapsedClock(computeElapsedMs(bottomInfo.startedAt, Date.parse('2026-12-14T10:03:10Z'))), '3:10')

// 5f. Background task completion arriving AFTER a genuinely completed answer
//     (waking an idle agent into a new turn) starts a new turn timer consistently
//     on both top and bottom.
const postAnswerTaskList = [
  { kind: 'user', e: { seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: 'start build' }] } },
  { kind: 'answer', key: 'a1', text: 'Build running in background.', ts: '2026-12-14T10:00:10Z', edits: null },
  { kind: 'note', e: { seq: 3, role: 'note', ts: '2026-12-14T10:05:00Z', parts: [{ kind: 'event', event: { kind: 'task', task: 'cmd', task_id: 'b2', status: 'done', code: 0, text: 'build' } }] } },
  { kind: 'work', key: 'w5', steps: [progressBashPart], live: true, busy: progressBashPart },
]
assert.equal(
  resolveActiveTurnStart({ list: postAnswerTaskList, fallbackStartedAt: Date.parse('2026-12-14T10:00:00Z'), partTimeOf: partTime }),
  Date.parse('2026-12-14T10:05:00Z'),
  'post-answer task wake-up after completed answer starts a new turn timer',
)

// 6. Round 2: single progress indicator & turn tokens merged into RunningStatusBar.
assert.equal(shouldShowRunningBar({ working: true, hasAsk: false, compactIdle: false, termShown: false }), true)
assert.equal(shouldShowRunningBar({ working: false, hasAsk: false, compactIdle: false, termShown: false }), false)
assert.equal(shouldShowRunningBar({ working: true, hasAsk: true, compactIdle: false, termShown: false }), false)
assert.equal(shouldShowRunningBar({ working: true, hasAsk: false, compactIdle: true, termShown: false }), false)
assert.equal(shouldShowRunningBar({ working: true, hasAsk: false, compactIdle: false, termShown: true }), false)

const syntheticWorkingItem = { kind: 'work', key: 'gt1.on', steps: [], live: true, moving: true, busy: undefined }
const loneToolWorkItem = { kind: 'work', key: 'gw1', steps: [bashPart], live: true, moving: true, busy: bashPart }
const loneThinkWorkItem = { kind: 'work', key: 'gw2', steps: [thinkPart], live: true, moving: true, busy: thinkPart }
const doneToolPart = { kind: 'tool', tool: { id: 't0', name: 'Read', detail: 'a.ts', done: true } }
const multiStepLiveWorkItem = { kind: 'work', key: 'gw3', steps: [doneToolPart, bashPart], live: true, moving: true, busy: bashPart }
const askingWorkItem = { kind: 'work', key: 'gw4', steps: [bashPart], live: true, moving: false, busy: bashPart }
const finishedWorkItem = { kind: 'work', key: 'gw5', steps: [doneToolPart], live: false, moving: false, busy: undefined }

assert.equal(isPureLiveWorkItem(syntheticWorkingItem), true)
assert.equal(isPureLiveWorkItem(loneToolWorkItem), true)
assert.equal(isPureLiveWorkItem(loneThinkWorkItem), true)
assert.equal(isPureLiveWorkItem(multiStepLiveWorkItem), false)
assert.equal(isPureLiveWorkItem(askingWorkItem), false)
assert.equal(isPureLiveWorkItem(finishedWorkItem), false)

// When RunningStatusBar is visible, pure inline live indicators do not render.
assert.equal(shouldSuppressInlineLiveWork(syntheticWorkingItem, true), true)
assert.equal(shouldSuppressInlineLiveWork(loneToolWorkItem, true), true)
assert.equal(shouldSuppressInlineLiveWork(loneThinkWorkItem, true), true)
assert.equal(shouldSuppressInlineLiveWork(multiStepLiveWorkItem, true), false)
assert.equal(shouldSuppressInlineLiveWork(askingWorkItem, true), false)
// When RunningStatusBar is hidden, inline live indicators render normally.
assert.equal(shouldSuppressInlineLiveWork(syntheticWorkingItem, false), false)
assert.equal(shouldSuppressInlineLiveWork(loneToolWorkItem, false), false)
assert.equal(shouldSuppressInlineLiveWork(loneThinkWorkItem, false), false)

assert.equal(resolveRunningBarTokensText(undefined, (n) => `${n} tokens`), '')
assert.equal(resolveRunningBarTokensText(0, (n) => `${n} tokens`), '')
assert.equal(resolveRunningBarTokensText(-10, (n) => `${n} tokens`), '')
assert.equal(resolveRunningBarTokensText(Number.NaN, (n) => `${n} tokens`), '')
assert.equal(resolveRunningBarTokensText(2800, () => '2.8K tokens'), '2.8K tokens')

// 6b. Round 3: suppress header working status + duration when RunningStatusBar is visible;
//     keep it when runbar is hidden, when failing/stopping, or for any non-working status.
assert.equal(
  shouldSuppressHeaderWorkingStatus({ runbarShown: true, barPrimary: 'working', failing: false, hasStopNote: false }),
  true,
  'header must suppress working status + duration when RunningStatusBar is visible',
)
assert.equal(
  shouldSuppressHeaderWorkingStatus({ runbarShown: false, barPrimary: 'working', failing: false, hasStopNote: false }),
  false,
  'header must keep working status + duration when RunningStatusBar is hidden',
)
assert.equal(
  shouldSuppressHeaderWorkingStatus({ runbarShown: true, barPrimary: 'working', failing: true, hasStopNote: false }),
  false,
  'header must keep read-failing paused status even when runbar is visible',
)
assert.equal(
  shouldSuppressHeaderWorkingStatus({ runbarShown: true, barPrimary: 'working', failing: false, hasStopNote: true }),
  false,
  'header must keep stop feedback note even when runbar is visible',
)
for (const primary of ['blocked', 'done', 'failed', 'bg', 'stale', 'idle', undefined]) {
  assert.equal(
    shouldSuppressHeaderWorkingStatus({ runbarShown: true, barPrimary: primary, failing: false, hasStopNote: false }),
    false,
    `header must keep non-working status (${String(primary)})`,
  )
}

// 7. Wiring assertions in Conversation.tsx and AgentsChat.tsx.
const convoSrc = fs.readFileSync(path.join(root, 'src/terminal/Conversation.tsx'), 'utf8')
assert.match(convoSrc, /addEventListener\('visibilitychange', sync\)/, 'useTick must re-sync on visibilitychange')
assert.match(convoSrc, /addEventListener\('pageshow', sync\)/, 'useTick must re-sync on pageshow')
assert.match(convoSrc, /resolveActiveTurnStart\(\{/, 'Conversation.tsx must use resolveActiveTurnStart so top header and bottom running bar share one turn start')
assert.match(convoSrc, /const showRunbar = shouldShowRunningBar\(\{/, 'Conversation.tsx must share one showRunbar source of truth')
assert.match(convoSrc, /shouldSuppressInlineLiveWork\(it, showRunbar\)/, 'Conversation.tsx must suppress duplicate inline live indicator when RunningStatusBar is visible')
assert.match(
  convoSrc,
  /shouldSuppressHeaderWorkingStatus\(\{\s*runbarShown:\s*showRunbar,\s*barPrimary:\s*barDisplay\?\.primary,\s*failing:\s*convo\.failing,\s*hasStopNote:\s*!!stop,\s*\}\)\s*\)\s*\{\s*return null\s*\}/,
  'Conversation.tsx header must return null for working status when RunningStatusBar is visible without leaving an empty element',
)
assert.match(convoSrc, /runbarShown: showRunbar/, 'TurnLive context must propagate runbarShown so LiveFigures omits duplicated tokens')
assert.match(convoSrc, /live && turn\.out && !turn\.runbarShown/, 'LiveFigures must omit turn tokens when RunningStatusBar displays them')
assert.match(convoSrc, /\{showRunbar && \(\s*<RunningStatusBar[\s\S]*?turnTokens=\{convo\.meta\?\.turn_out\}[\s\S]*?<ComposerSlotOf\.Provider/, 'RunningStatusBar must render directly above composer slot with turnTokens')
assert.match(convoSrc, /\{tokensText && \(\s*<>\s*<span className="convo-runbar-tokens">\{tokensText\}<\/span>\s*<span className="convo-runbar-meta-sep" aria-hidden="true">·<\/span>\s*<\/>\s*\)\}/, 'token separator dot must render only when tokensText is present')
assert.doesNotMatch(convoSrc, /convo-runbar-stop/, 'RunningStatusBar must not render a duplicate stop button')
assert.doesNotMatch(convoSrc, /convo-runbar-dotsep/, 'RunningStatusBar must not render stray dot separators')
assert.doesNotMatch(convoSrc, /\bonInterrupt\b/, 'ConversationView/RunningStatusBar must not accept removed onInterrupt prop')
assert.doesNotMatch(convoSrc, /\binterruptDisabled\b/, 'ConversationView/RunningStatusBar must not accept removed interruptDisabled prop')

const chatSrc = fs.readFileSync(path.join(root, 'src/pages/AgentsChat.tsx'), 'utf8')
assert.doesNotMatch(chatSrc, /\bonInterrupt=/, 'AgentsChat must not pass onInterrupt to ConversationView')
assert.match(chatSrc, /const stopNote = said\?\.what === 'stop' && said\.bind === bindKey \? said\.text : undefined/, 'AgentsChat must compute stopNote for composer stop button')
assert.match(chatSrc, /const interruptDisabled = sending \|\| !!\(said\?\.busy && said\.bind === bindKey\)/, 'AgentsChat must compute interruptDisabled for composer stop button')
assert.match(chatSrc, /resolveComposerStopAttrs\(\{\s*interruptDisabled,\s*stopNote,/, 'composer stop button must apply interruptDisabled and stopNote via resolveComposerStopAttrs')

const termCss = fs.readFileSync(path.join(root, 'src/styles/terminal.css'), 'utf8')
assert.doesNotMatch(termCss, /\.convo-runbar-stop\b/, 'terminal.css must drop unused .convo-runbar-stop styles')
assert.doesNotMatch(termCss, /\.convo-runbar-dotsep\b/, 'terminal.css must drop unused .convo-runbar-dotsep styles')
assert.match(termCss, /\.convo-runbar-tokens\s*\{/, 'terminal.css must style .convo-runbar-tokens')
assert.match(termCss, /\.convo-runbar-meta-sep\s*\{/, 'terminal.css must style .convo-runbar-meta-sep')

const i18nSrc = fs.readFileSync(path.join(root, 'src/i18n.ts'), 'utf8')
assert.doesNotMatch(i18nSrc, /'convo\.runbar\.stop'/, 'i18n.ts must drop unused convo.runbar.stop key')

console.log('test-alma2-running-bar: PASS')
