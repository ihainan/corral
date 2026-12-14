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

const agentOrder = await loadTs('../src/terminal/agentOrder.ts')
const receiptLogic = await loadTs('../src/terminal/approvalReceiptLogic.ts')
const pushLogic = await loadTs('../src/terminal/pushEventsLogic.ts')

const { buildAgentGroups, buildHostFilterChips, otherWaitingAgents, todoReasonOf } = agentOrder
const {
  COMMAND_FOLD_LINES,
  RECEIPT_CONFIRM_TIMEOUT_MS,
  foldCommandLines,
  formatReceiptText,
  formatReceiptWhen,
  isPromptDismissed,
  mergeApprovalReceipts,
  receiptMatchesConversation,
  resolveAuthoritativeCommand,
} = receiptLogic
const { parsePushMessage } = pushLogic

function row(partial) {
  return {
    key: 's1:p1',
    title: 'Task',
    where: 'dev-box',
    status: 'idle',
    current: false,
    onPick: () => {},
    ...partial,
  }
}

// ============================================================================
// A1: todoReasonOf classification for "Needs you" rows
// ============================================================================
assert.deepEqual(todoReasonOf(row({ status: 'blocked', waitKind: 'approve' })), { key: 'convo.reason.approve', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'blocked', waitKind: 'plan' })), { key: 'convo.reason.approve', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'blocked', waitKind: 'confirm' })), { key: 'convo.reason.approve', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'blocked', waitKind: 'question' })), { key: 'convo.reason.question', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'blocked', waitKind: 'waiting' })), { key: 'convo.reason.input', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'blocked' })), { key: 'convo.reason.input', tone: 'blocked' })
assert.deepEqual(todoReasonOf(row({ status: 'done', failed: 'rate_limit' })), { key: 'convo.reason.error', tone: 'failed' })
assert.deepEqual(todoReasonOf(row({ status: 'done', exited: true })), { key: 'convo.reason.exited', tone: 'exited' })
assert.equal(todoReasonOf(row({ status: 'done' })), null, 'plain completed-unread row uses unread dot, not reason pill')
assert.deepEqual(
  todoReasonOf(row({ status: 'unknown', lost: true, lastStatus: 'blocked' })),
  { key: 'convo.reason.input', tone: 'blocked' },
)

// ============================================================================
// A3: buildHostFilterChips (multi-host filter bar with pending dots)
// ============================================================================
{
  const singleHost = [
    row({ key: 'a', hostId: 1, hostName: 'dev-box', status: 'blocked' }),
    row({ key: 'b', hostId: 1, hostName: 'dev-box', status: 'idle' }),
  ]
  assert.deepEqual(buildHostFilterChips(singleHost), [], 'single host does not render host filter bar')

  const multiHost = [
    row({ key: 'a', hostId: 2, hostName: 'gpu-01', status: 'working' }),
    row({ key: 'b', hostId: 1, hostName: 'dev-box', status: 'blocked' }),
    row({ key: 'c', hostId: 3, hostName: 'laptop', status: 'done' }),
    row({ key: 'd', hostId: 2, hostName: 'gpu-01', status: 'idle' }),
    row({ key: 'e', hostId: 4, hostName: 'offline-box', status: 'blocked', lost: true }),
  ]
  const chips = buildHostFilterChips(multiHost)
  assert.deepEqual(chips.map((c) => c.name), ['dev-box', 'gpu-01', 'laptop', 'offline-box'])
  assert.equal(chips[0].hasPending, true)
  assert.equal(chips[0].blockedCount, 1)
  assert.equal(chips[1].hasPending, false)
  assert.equal(chips[2].hasPending, true)
  assert.equal(chips[2].blockedCount, 0)
  assert.equal(chips[2].todoCount, 1)
  assert.equal(chips[3].hasPending, false, 'lost/stale rows must not light up pending host dot')
}

// ============================================================================
// A4: otherWaitingAgents (top clickable waiting banner)
// ============================================================================
{
  const rows = [
    row({ key: 'cur', title: 'Current chat', status: 'blocked', since: 500, current: true }),
    row({ key: 'split', title: 'Split chat', status: 'blocked', since: 600, inSplit: true }),
    row({ key: 'other1', title: 'Auth fix', status: 'blocked', since: 200 }),
    row({ key: 'other2', title: 'DB migrate', status: 'blocked', since: 400 }),
    row({ key: 'work', title: 'Working', status: 'working', since: 900 }),
  ]
  const waiting = otherWaitingAgents(rows, 'cur', new Set(['split']))
  assert.deepEqual(waiting.map((r) => r.key), ['other2', 'other1'], 'excludes current and split sessions, newest first')
  assert.deepEqual(otherWaitingAgents([rows[0]], 'cur'), [], 'never prompts when only the viewed session is waiting')
}

// ============================================================================
// C1/C2/C3/C4: Approval receipt logic, >12-line folding, screen confirmation,
// log-authoritative command, and multi-user WS parsing
// ============================================================================
assert.equal(COMMAND_FOLD_LINES, 12)
assert.equal(RECEIPT_CONFIRM_TIMEOUT_MS, 5000)

{
  const lines12 = Array.from({ length: 12 }, (_, i) => `line ${i + 1}`)
  const f12 = foldCommandLines(lines12, false)
  assert.equal(f12.folded, false)
  assert.equal(f12.visible.length, 12)

  const lines18 = Array.from({ length: 18 }, (_, i) => `echo step_${i + 1}`)
  const f18Closed = foldCommandLines(lines18, false)
  assert.equal(f18Closed.folded, true)
  assert.equal(f18Closed.canCollapse, false)
  assert.equal(f18Closed.visible.length, 12)
  assert.equal(f18Closed.total, 18)

  const f18Open = foldCommandLines(lines18, true)
  assert.equal(f18Open.folded, false)
  assert.equal(f18Open.canCollapse, true)
  assert.equal(f18Open.visible.length, 18)
}

{
  // C3: Prefers backend-verified log_command over clipped/wrapped screen text.
  const fromBackend = resolveAuthoritativeCommand({
    screenLogCommand: 'npm test -- --run src/auth/login.test.ts\n&& echo done',
    screenLogDesc: 'Run auth suite',
    screenText: '│ npm test -- --run src/au… │',
  })
  assert.ok(fromBackend)
  assert.equal(fromBackend.fromLog, true)
  assert.deepEqual(fromBackend.lines, ['npm test -- --run src/auth/login.test.ts', '&& echo done'])
  assert.equal(fromBackend.desc, 'Run auth suite')

  // Falls back to verified pending log tool call (e.g. Claude / Agy).
  const fromPending = resolveAuthoritativeCommand({
    pending: { name: 'Bash', detail: 'pytest -q tests/test_login.py', title: 'Run login tests' },
    screenText: 'Bash command\n  pytest -q tests/test_login.py\n1. Yes\n2. No',
  })
  assert.ok(fromPending)
  assert.equal(fromPending.fromLog, true)
  assert.deepEqual(fromPending.lines, ['pytest -q tests/test_login.py'])

  // Returns null when log does not have command (e.g. Devin screen-only approval).
  const noLog = resolveAuthoritativeCommand({
    screenText: 'Allow command?\n1. Allow\n2. Deny',
  })
  assert.equal(noLog, null)
}

{
  // C1/C2: Screen re-read confirmation logic.
  const sent = { text: 'Bash command\nnpm test\n1. Yes\n2. No', digest: 'd1', instance_id: 'toolu_1' }
  const sentOpts = [{ key: '1', label: 'Yes' }, { key: '2', label: 'No' }]

  // Same digest -> NOT dismissed (still waiting -> triggers timeout revert).
  assert.equal(isPromptDismissed(sent, { ...sent }, sentOpts, sentOpts), false)
  // Same instance_id even with minor screen redraw -> NOT dismissed.
  assert.equal(isPromptDismissed(sent, { text: sent.text + '\n ', digest: 'd2', instance_id: 'toolu_1' }, sentOpts, sentOpts), false)
  // Choices gone & digest changed -> DISMISSED (confirmed!).
  assert.equal(isPromptDismissed(sent, { text: 'Running npm test...', digest: 'd3' }, sentOpts, []), true)
  // Countdown tick only on screen without instance_id -> NOT dismissed.
  const cdSent = { text: 'Bash\n1. Yes\n2. No\nautomatically deny this request in 1:05', digest: 'c1' }
  const cdNext = { text: 'Bash\n1. Yes\n2. No\nautomatically deny this request in 1:04', digest: 'c2' }
  assert.equal(isPromptDismissed(cdSent, cdNext, sentOpts, sentOpts), false)
}

{
  // C1/C4: Receipt formatting & multi-user deduplication + WS message parsing.
  const tr = (k, p) => {
    if (k === 'reply.receiptJustNow') return '刚刚'
    if (k === 'reply.receiptLine') return `✓ ${p.choice} · ${p.when} · ${p.user}`
    if (k === 'reply.receiptLineNoUser') return `✓ ${p.choice} · ${p.when}`
    return k
  }
  const now = 1_700_000_000_000
  assert.equal(formatReceiptWhen(now - 5000, now, tr), '刚刚')
  assert.equal(
    formatReceiptText({ choice_label: 'Yes', username: 'alice', created_at: now - 2000 }, now, tr, (l) => ({ text: l === 'Yes' ? '已允许' : l })),
    '✓ 已允许 · 刚刚 · alice',
  )

  const wsMsg = parsePushMessage(JSON.stringify({
    t: 'approval_receipt',
    receipt: {
      id: 7,
      session_id: 'sess-alice',
      pane: 'w1:p1',
      agent_session: 'claude-1',
      instance_id: 'toolu_7',
      choice_label: 'Yes',
      username: 'alice',
      created_at: now,
    },
  }))
  assert.equal(wsMsg?.t, 'approval_receipt')
  assert.equal(wsMsg.receipt.username, 'alice')
  assert.equal(receiptMatchesConversation(wsMsg.receipt, { sessionId: 'sess-bob', pane: 'w1:p1', agentSession: 'claude-1' }), true)
  assert.equal(receiptMatchesConversation(wsMsg.receipt, { sessionId: 'sess-bob', pane: 'w1:p2', agentSession: 'claude-1' }), false)

  const merged1 = mergeApprovalReceipts([], { ...wsMsg.receipt, id: 0 })
  const merged2 = mergeApprovalReceipts(merged1, wsMsg.receipt)
  assert.equal(merged2.length, 1, 'same instance_id deduplicates optimistic + server receipt')
  assert.equal(merged2[0].id, 7)
}

// ============================================================================
// Performance check: 200 sessions list grouping + host chips + reason tags + waiting banner
// ============================================================================
{
  const hosts = ['dev-box', 'gpu-01', 'gpu-02', 'laptop', 'staging']
  const statuses = ['blocked', 'done', 'working', 'idle', 'idle', 'idle']
  const waitKinds = ['approve', 'question', 'plan', 'confirm', 'relogin', 'waiting']
  const now = Date.now()
  const rows200 = []
  for (let i = 0; i < 200; i++) {
    const st = statuses[i % statuses.length]
    rows200.push({
      key: `s${i % 5}:p${i}`,
      title: `Session task ${i} fix auth flow`,
      where: `${hosts[i % hosts.length]} · ~/repo-${i % 10}`,
      now: st === 'blocked' ? 'Allow command: npm test' : undefined,
      program: i % 2 === 0 ? 'claude' : 'codex',
      status: st,
      liveStatus: st,
      waitKind: st === 'blocked' ? waitKinds[i % waitKinds.length] : undefined,
      hostId: (i % hosts.length) + 1,
      hostName: hosts[i % hosts.length],
      since: now - i * 60000,
      current: i === 0,
      projectKey: `/work/repo-${i % 10}`,
      sessionGroup: `${hosts[i % hosts.length]} · herdr`,
      onPick: () => {},
    })
  }
  const runLegacyPass = () => {
    const groups = buildAgentGroups(rows200, { group: 'status', sort: 'recent' })
    let found = 0
    for (const g of groups) {
      for (const r of g.rows) {
        if (rows200.find((x) => x.key === r.key)) found++
      }
    }
    return found
  }
  const runPass = () => {
    const byKey = new Map(rows200.map((r) => [r.key, r]))
    const chips = buildHostFilterChips(rows200, byKey)
    const groups = buildAgentGroups(rows200, { group: 'status', sort: 'recent' })
    const others = otherWaitingAgents(rows200, 's0:p0')
    let reasons = 0
    for (const g of groups) {
      if (g.kind === 'todo') {
        for (const r of g.rows) {
          if (byKey.get(r.key) && todoReasonOf(r)) reasons++
        }
      }
    }
    return { chips: chips.length, groups: groups.length, others: others.length, reasons }
  }
  for (let w = 0; w < 20; w++) {
    runLegacyPass()
    runPass()
  }
  const iters = 200
  const tLegacy0 = performance.now()
  for (let k = 0; k < iters; k++) runLegacyPass()
  const legacyMs = (performance.now() - tLegacy0) / iters
  const tGroups0 = performance.now()
  for (let k = 0; k < iters; k++) buildAgentGroups(rows200, { group: 'status', sort: 'recent' })
  const groupsOnlyMs = (performance.now() - tGroups0) / iters
  const t0 = performance.now()
  let last
  for (let k = 0; k < iters; k++) last = runPass()
  const msPerIter = (performance.now() - t0) / iters
  assert.ok(last.chips === 5 && last.others > 0 && last.reasons > 0)
  assert.ok(msPerIter < 15, `200-session list compute took ${msPerIter.toFixed(3)}ms (> 15ms budget)`)
  console.log(
    `alma1-ux: all unit tests passed (200 sessions: legacy O(N^2) ${legacyMs.toFixed(3)} ms/iter, buildAgentGroups ${groupsOnlyMs.toFixed(3)} ms/iter, new full pass ${msPerIter.toFixed(3)} ms/iter)`,
  )
}
