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

const { buildAgentGroups, buildHostFilterChips, hostFilterAriaKey, otherWaitingAgents, todoReasonOf, waitingBannerTarget } = agentOrder
const {
  COMMAND_FOLD_LINES,
  RECEIPT_CONFIRM_TIMEOUT_MS,
  foldCommandLines,
  formatReceiptText,
  formatReceiptWhen,
  isDifferentPromptScreen,
  mergeApprovalReceipts,
  receiptMatchesActivePrompt,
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
assert.equal(todoReasonOf(row({ status: 'done', exited: true })), null, 'exited rows belong to idle, not an unreachable todo reason pill')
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
    row({ key: 'b2', hostId: 1, hostName: 'dev-box', status: 'done' }),
    row({ key: 'c', hostId: 3, hostName: 'laptop', status: 'done' }),
    row({ key: 'd', hostId: 2, hostName: 'gpu-01', status: 'idle' }),
    row({ key: 'e', hostId: 4, hostName: 'offline-box', status: 'blocked', lost: true }),
    row({ key: 'f', hostId: 5, hostName: 'build-box', status: 'blocked' }),
  ]
  const chips = buildHostFilterChips(multiHost)
  assert.deepEqual(chips.map((c) => c.name), ['build-box', 'dev-box', 'gpu-01', 'laptop', 'offline-box'])
  // build-box: approval only
  assert.equal(chips[0].blockedCount, 1)
  assert.equal(chips[0].unreadCount, 0)
  assert.equal(hostFilterAriaKey(chips[0]), 'convo.hostFilter.hasApproval')
  // dev-box: both approval and unread
  assert.equal(chips[1].blockedCount, 1)
  assert.equal(chips[1].unreadCount, 1)
  assert.equal(hostFilterAriaKey(chips[1]), 'convo.hostFilter.hasApprovalAndUnread')
  // gpu-01: neither
  assert.equal(chips[2].hasPending, false)
  assert.equal(hostFilterAriaKey(chips[2]), null)
  // laptop: unread only
  assert.equal(chips[3].hasPending, true)
  assert.equal(chips[3].blockedCount, 0)
  assert.equal(chips[3].unreadCount, 1)
  assert.equal(hostFilterAriaKey(chips[3]), 'convo.hostFilter.hasUnread')
  // offline-box: lost row ignored
  assert.equal(chips[4].hasPending, false, 'lost/stale rows must not light up pending host dot')
  assert.equal(hostFilterAriaKey(chips[4]), null)
}

// ============================================================================
// A4 + Review #20: otherWaitingAgents sorting by true waitingSince & duplicate-title disambiguation
// ============================================================================
{
  const rows = [
    row({ key: 'cur', title: 'Current chat', status: 'blocked', since: 500, waitingSince: 500, current: true }),
    row({ key: 'split', title: 'Split chat', status: 'blocked', since: 600, waitingSince: 600, inSplit: true }),
    // Row A started working early (since=100) but began waiting MORE recently (waitingSince=450)
    // than Row B (waitingSince=300); banner MUST jump to Row A first!
    row({ key: 'otherA', title: 'Auth fix', where: 'prod-01 · ~/app', status: 'blocked', since: 100, waitingSince: 450 }),
    row({ key: 'otherB', title: 'Auth fix', where: 'staging · ~/app', status: 'blocked', since: 300, waitingSince: 300 }),
    row({ key: 'otherC', title: 'DB migrate', where: 'gpu-01', status: 'blocked', since: 200, waitingSince: 200 }),
    row({ key: 'work', title: 'Working', status: 'working', since: 900 }),
  ]
  const waiting = otherWaitingAgents(rows, 'cur', new Set(['split']))
  assert.deepEqual(waiting.map((r) => r.key), ['otherA', 'otherB', 'otherC'], 'sorts by true waitingSince, never turn-start since')
  assert.deepEqual(otherWaitingAgents([rows[0]], 'cur'), [], 'never prompts when only the viewed session is waiting')

  const dupTarget = waitingBannerTarget(rows[2], rows)
  assert.equal(dupTarget.duplicate, true)
  assert.equal(dupTarget.displayTitle, 'Auth fix · prod-01 · ~/app')
  assert.equal(dupTarget.where, 'prod-01 · ~/app')

  const uniqTarget = waitingBannerTarget(rows[4], rows)
  assert.equal(uniqTarget.duplicate, false)
  assert.equal(uniqTarget.displayTitle, 'DB migrate')
  assert.equal(uniqTarget.where, 'gpu-01')
}

// ============================================================================
// C1/C2/C3/C4: Approval receipt logic, >12-line folding, screen confirmation,
// log-authoritative command, and multi-user WS parsing
// ============================================================================
assert.equal(COMMAND_FOLD_LINES, 12)
assert.equal(RECEIPT_CONFIRM_TIMEOUT_MS, 6500)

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
  // C3 + Review #18: Prefers server-verified log_command ONLY when bound and not mismatched.
  const fromBackend = resolveAuthoritativeCommand({
    screenLogCommand: 'npm test -- --run src/auth/login.test.ts\n&& echo done',
    screenLogCommandKind: 'run',
    screenLogToolName: 'Bash',
    screenLogDescription: 'Run auth suite',
  })
  assert.equal(fromBackend.fromLog, true)
  assert.deepEqual(fromBackend.lines, ['npm test -- --run src/auth/login.test.ts', '&& echo done'])
  assert.equal(fromBackend.desc, 'Run auth suite')

  // Review #18: content_mismatch blocks log_command override so screen text stays authoritative.
  const mismatched = resolveAuthoritativeCommand({
    screenLogCommand: 'rm -rf /tmp/old',
    screenLogCommandKind: 'run',
    screenLogToolName: 'Bash',
    contentMismatch: true,
  })
  assert.equal(mismatched.lines, null)
  assert.equal(mismatched.fromLog, false)

  // Review #18: Fuzzy 24-char head/tail matching WITHOUT matching instance_id is FORBIDDEN.
  const fuzzyRejected = resolveAuthoritativeCommand({
    pending: { id: 'toolu_old', name: 'Bash', detail: 'pytest -q tests/test_login.py --strict-markers', title: 'Old call' },
    screenInstanceId: 'toolu_new',
  })
  assert.equal(fuzzyRejected.lines, null)
  assert.equal(fuzzyRejected.fromLog, false)

  // Pending WITHOUT screenInstanceId is also rejected (must be server-bound).
  const unboundRejected = resolveAuthoritativeCommand({
    pending: { id: 'toolu_1', name: 'Bash', detail: 'pytest -q tests/test_login.py' },
  })
  assert.equal(unboundRejected.lines, null)
  assert.equal(unboundRejected.fromLog, false)

  // Exact instance_id match IS accepted for run commands.
  const exactBound = resolveAuthoritativeCommand({
    pending: { id: 'toolu_42', name: 'Bash', detail: 'pytest -q tests/test_login.py', title: 'Run login tests' },
    screenInstanceId: 'toolu_42',
  })
  assert.equal(exactBound.fromLog, true)
  assert.deepEqual(exactBound.lines, ['pytest -q tests/test_login.py'])
  assert.equal(exactBound.desc, 'Run login tests')

  // Review #19: File edit/write approvals NEVER replace the diff with bare path;
  // lines stays null (preserving screen diff) and filePathTitle carries the path header.
  const editFromBackend = resolveAuthoritativeCommand({
    screenLogCommand: '/repo/src/auth.ts',
    screenLogCommandKind: 'edit',
    screenLogToolName: 'Edit',
  })
  assert.equal(editFromBackend.lines, null, 'Edit approval must never replace screen diff with file path')
  assert.equal(editFromBackend.fromLog, false)
  assert.equal(editFromBackend.filePathTitle, '/repo/src/auth.ts')

  const writeFromPending = resolveAuthoritativeCommand({
    pending: { id: 'toolu_w1', name: 'Write', detail: '/repo/src/new.ts' },
    screenInstanceId: 'toolu_w1',
  })
  assert.equal(writeFromPending.lines, null)
  assert.equal(writeFromPending.filePathTitle, '/repo/src/new.ts')
}

{
  // Review #4: Consecutive prompt A -> B detection and strict instance_id matching.
  const promptA = { digest: 'd1', instance_id: 'toolu_A', text: 'Run npm test\n1. Yes\n2. No' }
  const promptB = { digest: 'd2', instance_id: 'toolu_B', text: 'Run git push\n1. Yes\n2. No' }
  assert.equal(isDifferentPromptScreen(promptA, { digest: 'd1', instance_id: 'toolu_A', text: promptA.text }), false)
  assert.equal(isDifferentPromptScreen(promptA, { digest: 'd2', instance_id: 'toolu_A', text: promptA.text + '\n ' }), false)
  assert.equal(isDifferentPromptScreen(promptA, promptB), true)
  assert.equal(isDifferentPromptScreen({ digest: 'd1', text: 'A' }, { digest: 'd2', text: 'B' }), true)

  assert.equal(receiptMatchesActivePrompt({ instance_id: 'toolu_A' }, 'toolu_A'), true)
  assert.equal(receiptMatchesActivePrompt({ instance_id: 'toolu_A' }, 'toolu_B'), false)
  assert.equal(receiptMatchesActivePrompt({ instance_id: 'toolu_A' }, ''), false)
  assert.equal(receiptMatchesActivePrompt({ instance_id: '' }, 'toolu_A'), false)
}

{
  // C1/C4 + Review #1/#7: Receipt formatting, strict session_id scoping, & approval_receipt_status parsing.
  const tr = (k, p) => {
    if (k === 'reply.receiptJustNow') return '刚刚'
    if (k === 'reply.answeredChoice') return '已回答'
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
  assert.equal(
    formatReceiptText({ choice_label: 'Answered', username: 'alice', created_at: now - 1000 }, now, tr),
    '✓ 已回答 · 刚刚 · alice',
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
  // Review #1: strictly scoped to the same Corral session_id (never cross-session by pane/agent_session).
  assert.equal(receiptMatchesConversation(wsMsg.receipt, { sessionId: 'sess-alice', pane: 'w1:p1' }), true)
  assert.equal(receiptMatchesConversation(wsMsg.receipt, { sessionId: 'sess-bob', pane: 'w1:p1' }), false)
  assert.equal(receiptMatchesConversation(wsMsg.receipt, { sessionId: 'sess-alice', pane: 'w1:p2' }), false)

  const statusMsg = parsePushMessage(JSON.stringify({
    t: 'approval_receipt_status',
    status: {
      verify_id: 'v-123',
      session_id: 'sess-alice',
      pane: 'w1:p1',
      instance_id: 'toolu_7',
      status: 'unconfirmed',
    },
  }))
  assert.equal(statusMsg?.t, 'approval_receipt_status')
  assert.equal(statusMsg.status.status, 'unconfirmed')
  assert.equal(statusMsg.status.verify_id, 'v-123')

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
