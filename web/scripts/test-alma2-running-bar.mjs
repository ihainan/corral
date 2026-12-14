import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { computeElapsedMs, formatElapsedClock, resolveRunningBarInfo } from '../src/terminal/runningStatusBar.ts'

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

// 6. Wiring assertions in Conversation.tsx and AgentsChat.tsx.
const convoSrc = fs.readFileSync(path.join(root, 'src/terminal/Conversation.tsx'), 'utf8')
assert.match(convoSrc, /addEventListener\('visibilitychange', sync\)/, 'useTick must re-sync on visibilitychange')
assert.match(convoSrc, /addEventListener\('pageshow', sync\)/, 'useTick must re-sync on pageshow')
assert.match(convoSrc, /<RunningStatusBar[\s\S]*?<ComposerSlotOf\.Provider/, 'RunningStatusBar must render directly above composer slot')

const chatSrc = fs.readFileSync(path.join(root, 'src/pages/AgentsChat.tsx'), 'utf8')
assert.match(chatSrc, /onInterrupt=\{!pi && canPress \? \(\) => press\('stop'\) : undefined\}/, 'RunningStatusBar stop must reuse existing press(stop) permission/interrupt path')

console.log('test-alma2-running-bar: PASS')
