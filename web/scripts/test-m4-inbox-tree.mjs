import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

const sanitizerSrc = readSrc('../src/terminal/displaySanitizer.ts')
const sanitizerUrl = `data:text/javascript;base64,${Buffer.from(
  ts.transpileModule(sanitizerSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText,
).toString('base64')}`

function transpileUrl(rel, replacements = {}) {
  let src = readSrc(rel)
  for (const [spec, target] of Object.entries(replacements)) {
    src = src.replaceAll(`'${spec}'`, `'${target}'`).replaceAll(`"${spec}"`, `"${target}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

function loadModule(rel, replacements = {}) {
  return import(transpileUrl(rel, { './displaySanitizer': sanitizerUrl, ...replacements }))
}

const inboxPolicyUrl = transpileUrl('../src/terminal/inboxPolicy.ts', { './displaySanitizer': sanitizerUrl })
const inbox = await import(inboxPolicyUrl)
const inboxView = await loadModule('../src/terminal/inboxViewLogic.ts', { './inboxPolicy': inboxPolicyUrl })
const tree = await loadModule('../src/terminal/hostTreePolicy.ts')
const push = await loadModule('../src/terminal/pushEventsLogic.ts')

const NOW = 1_750_000_000_000

function makeInput(overrides = {}) {
  return {
    key: 'sess-1:p1',
    hostId: 1,
    hostName: 'alpha',
    server: 'herdr:default',
    pane: 'p1',
    sessionId: 'sess-1',
    agentSession: 'ag-1',
    sourceLabel: 'herdr:default',
    cwd: '/work/corral',
    title: 'Parent Task',
    where: 'alpha · corral',
    program: 'claude',
    mux: 'herdr',
    status: 'working',
    since: NOW - 5_000,
    createdAt: NOW - 60_000,
    mark: 'term#1',
    round: 1,
    ...overrides,
  }
}

// ============================================================================
// 1. Parent-only admission & child-Worker hard-ask aggregation
// ============================================================================
{
  const items = [
    makeInput({ key: 's1:p-parent', pane: 'p-parent', title: 'Build API', status: 'working', since: NOW - 20_000 }),
    makeInput({
      key: 's1:p-child-run',
      pane: 'p-child-run',
      parentKey: 's1:p-parent',
      title: 'Worker Lint',
      status: 'working',
    }),
    makeInput({
      key: 's1:p-child-ask',
      pane: 'p-child-ask',
      parentKey: 's1:p-parent',
      title: 'Worker Migration',
      status: 'blocked',
      now: 'Approve: rm -rf tmp/',
      waitKind: 'approve',
      waitingSince: NOW - 2_000,
    }),
    makeInput({
      key: 's1:p-done',
      pane: 'p-done',
      title: 'Docs Update',
      status: 'done',
      mark: 'term#9',
      gitLanded: { state: 'ahead', branch: 'feat/docs', base_branch: 'main', ahead: 3, checked_at: NOW },
    }),
    makeInput({
      key: 's1:p-done-unknown',
      pane: 'p-done-unknown',
      title: 'Scratch Task',
      status: 'done',
      mark: 'term#10',
      gitLanded: { state: 'unknown', checked_at: NOW },
    }),
    makeInput({
      key: 's1:p-run-ok',
      pane: 'p-run-ok',
      title: 'Background Indexer',
      status: 'working',
    }),
    makeInput({
      key: 's1:p-run-snoozed',
      pane: 'p-run-snoozed',
      title: 'Long Benchmark',
      status: 'working',
    }),
    makeInput({
      key: 's1:p-idle-read',
      pane: 'p-idle-read',
      title: 'Old Idle',
      status: 'idle',
    }),
  ]

  const persisted = new Map([
    [
      inbox.inboxStateLookupKey(1, 'herdr:default', 'p-run-snoozed'),
      {
        hostId: 1,
        server: 'herdr:default',
        pane: 'p-run-snoozed',
        snoozedUntil: NOW + 3_600_000,
      },
    ],
    // Even if persisted snooze existed on p-parent before child blocked,
    // projection MUST auto-wake it into asks with canSnooze === false!
    [
      inbox.inboxStateLookupKey(1, 'herdr:default', 'p-parent'),
      {
        hostId: 1,
        server: 'herdr:default',
        pane: 'p-parent',
        snoozedUntil: NOW + 7_200_000,
      },
    ],
  ])

  const proj = inbox.buildInboxProjection(items, persisted, NOW)

  // Child workers must NEVER appear as standalone rows in any section.
  const allProjectedKeys = [
    ...proj.asks.map((c) => c.key),
    ...proj.outcomes.map((c) => c.key),
    ...proj.runningActive.map((c) => c.key),
    ...proj.runningSnoozed.map((c) => c.key),
  ]
  assert.equal(allProjectedKeys.includes('s1:p-child-run'), false, 'child running worker must not be top-level row')
  assert.equal(allProjectedKeys.includes('s1:p-child-ask'), false, 'child blocked worker must not be top-level row')
  assert.equal(allProjectedKeys.includes('s1:p-idle-read'), false, 'read idle row must be excluded')

  // Parent carrying blocked child aggregates into asks with canSnooze === false.
  assert.equal(proj.asks.length, 1)
  assert.equal(proj.asks[0].key, 's1:p-parent')
  assert.equal(proj.asks[0].canSnooze, false, 'hard ask parent MUST have canSnooze === false')
  assert.equal(proj.asks[0].isSnoozed, false, 'hard ask parent MUST be auto-woken')
  assert.deepEqual(proj.asks[0].aggregatedChild, {
    key: 's1:p-child-ask',
    title: 'Worker Migration',
    pane: 'p-child-ask',
    sessionId: 'sess-1',
    commandOrQuestionSummary: 'Approve: rm -rf tmp/',
    waitKind: 'approve',
    count: 1,
  })

  // Outcomes carry accurate Git landed badges (unknown => null, no false badge!) and canSnooze === true in Inbox v2.
  assert.equal(proj.outcomes.length, 2)
  const docsCard = proj.outcomes.find((c) => c.key === 's1:p-done')
  const scratchCard = proj.outcomes.find((c) => c.key === 's1:p-done-unknown')
  assert.equal(docsCard.canSnooze, true)
  assert.deepEqual(docsCard.gitLandedBadge, { kind: 'ahead', tone: 'warn', baseBranch: 'main', count: 3 })
  assert.equal(scratchCard.gitLandedBadge, null, 'unknown git landed state must not show a false badge')

  // Inbox v2 removes the Running Shelf from Inbox completely.
  assert.equal(proj.runningActive.length, 0)
  assert.equal(proj.runningSnoozed.length, 0)
  assert.equal(proj.nextSnoozeWakeMs, null)

  // Orphan blocked child worker (whose root parent is absent) MUST be promoted as standalone top-level ask!
  const orphanProj = inbox.buildInboxProjection(
    [
      makeInput({
        key: 's1:p-orphan-ask',
        pane: 'p-orphan-ask',
        parentKey: 's1:p-missing-parent',
        title: 'Orphan Worker',
        status: 'blocked',
        waitKind: 'approve',
      }),
    ],
    undefined,
    NOW,
  )
  assert.equal(orphanProj.asks.length, 1, 'orphan blocked child must be promoted to top-level ask')
  assert.equal(orphanProj.asks[0].key, 's1:p-orphan-ask')
  assert.equal(orphanProj.asks[0].isOrphanChild, true)

  // Archiving outcomes via readCursor clears outcomes while leaving asks untouched!
  const persistedRead = new Map(persisted)
  persistedRead.set(inbox.inboxStateLookupKey(1, 'herdr:default', 'p-done'), {
    hostId: 1,
    server: 'herdr:default',
    pane: 'p-done',
    unread: false,
    readCursor: docsCard.readCursor,
  })
  persistedRead.set(inbox.inboxStateLookupKey(1, 'herdr:default', 'p-done-unknown'), {
    hostId: 1,
    server: 'herdr:default',
    pane: 'p-done-unknown',
    unread: false,
    readCursor: scratchCard.readCursor,
  })
  // Even if someone erroneously wrote a readCursor on an ask pane, asks MUST NOT disappear!
  persistedRead.set(inbox.inboxStateLookupKey(1, 'herdr:default', 'p-parent'), {
    hostId: 1,
    server: 'herdr:default',
    pane: 'p-parent',
    unread: false,
    readCursor: proj.asks[0].readCursor,
  })
  const projAfterRead = inbox.buildInboxProjection(items, persistedRead, NOW)
  assert.equal(projAfterRead.outcomes.length, 0, 'archived outcomes cleared by readCursor')
  assert.equal(projAfterRead.asks.length, 1, 'mark-outcomes-read must never clear hard asks')
}

// ============================================================================
// 2. Git landed badge mapping (dirty / ahead / landed / unknown)
// ============================================================================
{
  assert.deepEqual(
    inbox.formatGitLandedBadge({ state: 'dirty', dirty_count: 4, base_branch: 'main', checked_at: NOW }),
    { kind: 'dirty', tone: 'warn', baseBranch: 'main', count: 4 },
  )
  assert.deepEqual(
    inbox.formatGitLandedBadge({ state: 'ahead', ahead: 2, base_branch: 'main', checked_at: NOW }),
    { kind: 'ahead', tone: 'warn', baseBranch: 'main', count: 2 },
  )
  assert.deepEqual(
    inbox.formatGitLandedBadge({ state: 'landed', base_branch: 'main', checked_at: NOW }),
    { kind: 'landed', tone: 'muted', baseBranch: 'main', count: 0 },
  )
  assert.equal(inbox.formatGitLandedBadge({ state: 'unknown', checked_at: NOW }), null)
  assert.equal(inbox.formatGitLandedBadge(undefined), null)
}

// ============================================================================
// 3. 2000ms Exit Settle Grace (holds flicker, immediate on ask & user bypass)
// ============================================================================
{
  assert.equal(inbox.SETTLE_GRACE_MS, 2000)
  const doneProj = inbox.buildInboxProjection(
    [makeInput({ key: 's1:p1', pane: 'p1', status: 'done' })],
    undefined,
    NOW,
  )
  const r0 = inbox.applyInboxSettleGrace({}, doneProj, NOW)
  assert.equal(r0.projection.outcomes.length, 1)

  // Brief flicker from 'outcome' -> 'excluded' at NOW + 500ms -> held during 2000ms grace!
  const emptyProj0 = inbox.buildInboxProjection([], undefined, NOW + 500)
  const r1 = inbox.applyInboxSettleGrace(r0.state, emptyProj0, NOW + 500)
  assert.equal(r1.projection.outcomes.length, 1, 'outcome flicker held before 2000ms')
  assert.equal(r1.nextCheckDelayMs, 2000)

  // Still held at NOW + 2400ms (1900ms elapsed since flicker start at NOW + 500)
  const r2 = inbox.applyInboxSettleGrace(r1.state, emptyProj0, NOW + 2400)
  assert.equal(r2.projection.outcomes.length, 1)
  assert.equal(r2.nextCheckDelayMs, 100)

  // Commits to excluded at NOW + 2500ms (2000ms elapsed)
  const r3 = inbox.applyInboxSettleGrace(r2.state, emptyProj0, NOW + 2500)
  assert.equal(r3.projection.outcomes.length, 0, 'commits after 2000ms grace')

  // Urgent transition into 'ask' bypasses grace immediately (0ms)!
  const askProj = inbox.buildInboxProjection(
    [makeInput({ key: 's1:p1', pane: 'p1', status: 'blocked', now: 'Allow bash?' })],
    undefined,
    NOW + 2600,
  )
  const rAsk = inbox.applyInboxSettleGrace(r0.state, askProj, NOW + 2600)
  assert.equal(rAsk.projection.asks.length, 1, 'urgent ask bypasses settle grace immediately')

  // Explicit user action (bypassKeys) bypasses grace immediately!
  const emptyProj = inbox.buildInboxProjection([], undefined, NOW + 2700)
  const rBypass = inbox.applyInboxSettleGrace(r0.state, emptyProj, NOW + 2700, {
    bypassKeys: new Set(['s1:p1']),
  })
  assert.equal(rBypass.projection.outcomes.length, 0, 'user mark-read bypasses settle grace immediately')
}

// ============================================================================
// 4. Auto-Wake Focus Preservation & User-Resolve Auto-Advance
// ============================================================================
{
  const asks = [{ key: 'ask-new' }, { key: 'ask-old' }]
  const outcomes = [{ key: 'out-1' }]

  // External wake inserts 'ask-new' at top while user is reviewing 'out-1':
  // focus MUST NOT be hijacked!
  assert.equal(
    inbox.resolveInboxActiveSelection('out-1', asks, outcomes, 'external_wake'),
    'out-1',
    'external_wake must preserve current focus without hijacking right pane',
  )
  assert.equal(
    inbox.resolveInboxActiveSelection('ask-old', asks, outcomes, 'external_wake'),
    'ask-old',
  )

  // User resolves currently focused 'ask-new' -> auto-advances to 'ask-old'!
  assert.equal(
    inbox.resolveInboxActiveSelection('ask-new', asks, outcomes, 'user_resolved_current'),
    'ask-old',
  )
  // User resolves last ask -> auto-advances to 'out-1'!
  assert.equal(
    inbox.resolveInboxActiveSelection('ask-old', [{ key: 'ask-old' }], outcomes, 'user_resolved_current'),
    'out-1',
  )
  // User resolves last outcome -> returns null (empty inbox)!
  assert.equal(
    inbox.resolveInboxActiveSelection('out-1', [], [{ key: 'out-1' }], 'user_resolved_current'),
    null,
  )
}

// ============================================================================
// 5. 500ms Non-Voluntary Displacement ShiftGuard across BOTH asks & outcomes
// ============================================================================
{
  assert.equal(inboxView.SHIFT_GUARD_MS, 500)
  let sg = inboxView.createShiftGuardState()

  // Initial layout: 1 ask at index 0, 2 outcomes at index 1 and 2.
  sg = inboxView.recordRowPositions(
    sg,
    [
      { key: 'ask-1', index: 0, section: 'ask', top: 100 },
      { key: 'out-1', index: 1, section: 'outcome', top: 200 },
      { key: 'out-2', index: 2, section: 'outcome', top: 290 },
    ],
    NOW,
  )
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW), false)
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW), false)

  // Non-voluntary external wake inserts 'ask-top' at index 0, displacing ask-1, out-1, out-2!
  sg = inboxView.recordRowPositions(
    sg,
    [
      { key: 'ask-top', index: 0, section: 'ask', top: 100 },
      { key: 'ask-1', index: 1, section: 'ask', top: 190 },
      { key: 'out-1', index: 2, section: 'outcome', top: 290 },
      { key: 'out-2', index: 3, section: 'outcome', top: 380 },
    ],
    NOW + 100,
    { voluntary: false },
  )
  // Newly inserted top row wasn't displaced; ALL shifted rows in BOTH sections are guarded for 500ms!
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-top', NOW + 150), false)
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 150), true, 'displaced ask row blocked within 500ms')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 150), true, 'displaced outcome row & archive button blocked within 500ms')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-2', NOW + 599), true, 'still blocked at 499ms')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-2', NOW + 600), false, 'unblocked at exactly 500ms')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 600), false)

  // Voluntary user action must NOT arm ShiftGuard!
  sg = inboxView.recordRowPositions(
    sg,
    [
      { key: 'ask-1', index: 0, section: 'ask', top: 100 },
      { key: 'out-1', index: 1, section: 'outcome', top: 200 },
    ],
    NOW + 1000,
    { voluntary: true },
  )
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 1010), false, 'voluntary shift must not block clicks')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 1010), false)

  // Stationary container/banner layout shift (same rows, same index & section, top moves 100 -> 124)
  // must NOT arm ShiftGuard or block clicks on stationary rows!
  sg = inboxView.recordRowPositions(
    sg,
    [
      { key: 'ask-1', index: 0, section: 'ask', top: 124 },
      { key: 'out-1', index: 1, section: 'outcome', top: 224 },
    ],
    NOW + 1200,
    { voluntary: false },
  )
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 1210), false, 'stationary layout top shift must not block ask click')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 1210), false, 'stationary layout top shift must not block outcome click')

  // Reordering rows (same set, changed index) still arms 500ms ShiftGuard.
  sg = inboxView.recordRowPositions(
    sg,
    [
      { key: 'out-1', index: 0, section: 'outcome', top: 124 },
      { key: 'ask-1', index: 1, section: 'ask', top: 224 },
    ],
    NOW + 1500,
    { voluntary: false },
  )
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 1510), true, 'reordered ask row must arm ShiftGuard')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 1510), true, 'reordered outcome row must arm ShiftGuard')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'ask-1', NOW + 2000), false, 'reordered ask row unblocks at 500ms')

  // Removing a row (rowSetChanged === true) that shifts a remaining row's top by >= 12px still arms 500ms ShiftGuard,
  // even if the remaining row's index stays 0.
  sg = inboxView.recordRowPositions(
    sg,
    [{ key: 'out-1', index: 0, section: 'outcome', top: 100 }],
    NOW + 2100,
    { voluntary: false },
  )
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 2110), true, 'top shift with changed row set must arm ShiftGuard')
  assert.equal(inboxView.shouldBlockShiftedClick(sg, 'out-1', NOW + 2600), false, 'top shift guard expires at 500ms')
}

// ============================================================================
// 6. Bottom Statusbar Synchronization (including empty-inbox reset!)
// ============================================================================
{
  const projWithItems = inbox.buildInboxProjection(
    [
      makeInput({ key: 's1:p1', hostName: 'gpu-1', sourceLabel: 'herdr:main', title: 'Train LoRA', status: 'blocked' }),
      makeInput({ key: 's1:p2', hostName: 'gpu-2', sourceLabel: 'tmux:eval', title: 'Eval Suite', status: 'done' }),
    ],
    undefined,
    NOW,
  )
  const sb1 = inbox.resolveWorkbenchStatusBarSummary({
    sidebarView: 'inbox',
    inboxProjection: projWithItems,
    activeInboxKey: 's1:p1',
  })
  assert.equal(sb1.isGlobalReady, false)
  assert.equal(sb1.hostName, 'gpu-1')
  assert.equal(sb1.sourceLabel, 'herdr:main')
  assert.equal(sb1.agentTitle, 'Train LoRA')

  // Switching to s1:p2 updates statusbar cleanly.
  const sb2 = inbox.resolveWorkbenchStatusBarSummary({
    sidebarView: 'inbox',
    inboxProjection: projWithItems,
    activeInboxKey: 's1:p2',
  })
  assert.equal(sb2.hostName, 'gpu-2')
  assert.equal(sb2.sourceLabel, 'tmux:eval')

  // Empty inbox (asks === 0 && outcomes === 0) MUST reset to clean global ready with ZERO stale session leftovers!
  const emptyProj = inbox.buildInboxProjection(
    [makeInput({ key: 's1:p-bg', hostName: 'gpu-1', status: 'working' })],
    undefined,
    NOW,
  )
  const sbEmpty = inbox.resolveWorkbenchStatusBarSummary({
    sidebarView: 'inbox',
    inboxProjection: emptyProj,
    activeInboxKey: 's1:p2', // stale key from before last card was archived!
  })
  assert.equal(sbEmpty.isGlobalReady, true, 'empty inbox must switch statusbar to clean global ready')
  assert.equal(sbEmpty.hostName, '', 'zero stale hostName leftover')
  assert.equal(sbEmpty.sessionLabel, '', 'zero stale sessionLabel leftover')
  assert.equal(sbEmpty.sourceLabel, '', 'zero stale sourceLabel leftover')
  assert.equal(sbEmpty.agentTitle, '', 'zero stale agentTitle leftover')
  assert.equal(sbEmpty.runningCount, 0)
}

// ============================================================================
// 7. Stable Host -> Directory -> Session Tree, Folded Child Badges & >100 Virtualization
// ============================================================================
{
  const mkTreeItem = (key, hostId, hostName, cwd, title, status, extra = {}) => ({
    key,
    hostId,
    hostName,
    cwd,
    title,
    status,
    createdAt: NOW - 100_000,
    since: NOW - 5_000,
    ...extra,
  })

  const baseItems = [
    mkTreeItem('b-parent', 2, 'beta', '/repo/web', 'Web UI', 'working', { createdAt: 1000, since: NOW - 5_000 }),
    mkTreeItem('a-parent-2', 1, 'alpha', '/repo/api', 'Second Task', 'idle', { createdAt: 2000, since: NOW - 10_000 }),
    mkTreeItem('a-parent-1', 1, 'alpha', '/repo/api', 'First Task', 'working', { createdAt: 1000, since: NOW - 3_000 }),
    mkTreeItem('a-child-1', 1, 'alpha', '/repo/api', 'Child Approver', 'blocked', { parentKey: 'a-parent-1', createdAt: 1500, since: NOW - 2_000 }),
    mkTreeItem('a-old-idle', 1, 'alpha', '/repo/api', 'Ancient Idle', 'idle', { createdAt: 500, since: NOW - 8 * 3600_000 }),
  ]

  const t1 = tree.buildHostProjectTree(baseItems, { filter: 'all', nowMs: NOW })
  const sessionOrder1 = t1.nodes.filter((n) => n.kind === 'session').map((n) => n.key)
  assert.deepEqual(sessionOrder1, ['a-parent-1', 'a-child-1', 'a-parent-2', 'b-parent'])

  // Long-idle row is grouped into a default-collapsed idle_group!
  const idleGroupNode = t1.nodes.find((n) => n.kind === 'idle_group')
  assert.ok(idleGroupNode, 'long-idle session must be grouped into collapsible idle_group')
  assert.equal(idleGroupNode.collapsed, true)
  assert.equal(idleGroupNode.count, 1)

  // Flip statuses ONLY (working <-> blocked <-> done, unchanged since): row order MUST NOT JUMP!
  const statusOnlyFlipped = baseItems.map((it) => {
    if (it.key === 'a-parent-2') return { ...it, status: 'blocked' }
    if (it.key === 'a-parent-1') return { ...it, status: 'done' }
    if (it.key === 'b-parent') return { ...it, status: 'done' }
    return it
  })
  const t2 = tree.buildHostProjectTree(statusOnlyFlipped, { filter: 'all', nowMs: NOW })
  const sessionOrder2 = t2.nodes.filter((n) => n.kind === 'session').map((n) => n.key)
  assert.deepEqual(sessionOrder2, sessionOrder1, 'status-only flips without timestamp changes must NEVER jump rows')

  // With Order Latch engaged, even timestamp updates + crossing 30m idle stay frozen!
  const latch1 = tree.createHostTreeOrderLatch(baseItems, { filter: 'all', nowMs: NOW })
  const mutatedUnderLatch = [
    ...baseItems.map((it) => {
      if (it.key === 'a-parent-2') return { ...it, status: 'working', since: NOW } // newer timestamp!
      if (it.key === 'a-parent-1') return { ...it, status: 'idle', since: NOW - 40 * 60_000 } // crossed 30m idle!
      if (it.key === 'a-child-1') return { ...it, status: 'idle', since: NOW - 40 * 60_000 }
      return it
    }),
    mkTreeItem('a-new-arrived', 1, 'alpha', '/repo/api', 'Brand New', 'working', { createdAt: NOW, since: NOW }),
  ]
  const tLatched = tree.buildHostProjectTree(mutatedUnderLatch, {
    filter: 'all',
    nowMs: NOW,
    orderLatch: latch1,
  })
  const latchedApiOrder = tLatched.nodes
    .filter((n) => n.kind === 'session' && n.dirPath === '/repo/api' && !n.isChild)
    .map((n) => n.key)
  assert.deepEqual(
    latchedApiOrder,
    ['a-parent-1', 'a-parent-2', 'a-new-arrived'],
    'orderLatch must freeze existing order across since/idle transitions and append newly arrived sessions at tail',
  )

  // Urgent promotion during latch: an idle session becoming current or blocked surfaces immediately!
  const urgentPromoted = baseItems.map((it) =>
    it.key === 'a-old-idle' ? { ...it, status: 'blocked', since: NOW } : it,
  )
  const tUrgent = tree.buildHostProjectTree(urgentPromoted, {
    filter: 'all',
    nowMs: NOW,
    orderLatch: latch1,
  })
  const urgentKeys = tUrgent.nodes.filter((n) => n.kind === 'session' && !n.isChild).map((n) => n.key)
  assert.equal(urgentKeys.includes('a-old-idle'), true, 'new Hard Ask must immediately surface out of idle even under orderLatch')

  // Folding parent 'a-parent-1' exposes explicit foldedChildAskCount === 1 so child approvals are never missed!
  const tFolded = tree.buildHostProjectTree(baseItems, {
    filter: 'all',
    nowMs: NOW,
    collapsedParents: new Set(['a-parent-1']),
  })
  const parentNode = tFolded.nodes.find((n) => n.kind === 'session' && n.key === 'a-parent-1')
  assert.equal(parentNode.childrenCollapsed, true)
  assert.equal(parentNode.foldedChildAskCount, 1, 'folded parent must display waiting child count badge')
  assert.equal(tFolded.nodes.some((n) => n.kind === 'session' && n.key === 'a-child-1'), false)

  // Filter pill 'needs' returns parents with self-ask OR waiting child Workers!
  const tNeeds = tree.buildHostProjectTree(baseItems, { filter: 'needs', nowMs: NOW })
  assert.deepEqual(
    tNeeds.nodes.filter((n) => n.kind === 'session' && !n.isChild).map((n) => n.key),
    ['a-parent-1'],
  )

  // >100-row virtualization: 250 sessions -> renders ONLY visible viewport slice + exact spacers!
  const manyItems = []
  for (let i = 0; i < 250; i++) {
    manyItems.push(
      mkTreeItem(
        `sess-${String(i).padStart(3, '0')}`,
        (i % 5) + 1,
        `host-${(i % 5) + 1}`,
        `/repo/proj-${i % 10}`,
        `Task ${i}`,
        i % 3 === 0 ? 'working' : 'done',
        { createdAt: 1000 + i },
      ),
    )
  }
  const bigTree = tree.buildHostProjectTree(manyItems, { filter: 'all', nowMs: NOW, activeDirPreviewLimit: 50 })
  assert.ok(bigTree.nodes.length > 250, `expected >250 flattened tree rows, got ${bigTree.nodes.length}`)

  const winSmall = tree.computeVirtualTreeWindow({
    totalRows: 80,
    scrollTop: 0,
    viewportHeight: 600,
    rowHeight: 36,
    overscan: 8,
    threshold: 100,
  })
  assert.equal(winSmall.virtualized, false, '<=100 rows should not virtualize')
  assert.equal(winSmall.endIndex - winSmall.startIndex, 80)

  const winBig = tree.computeVirtualTreeWindow({
    totalRows: bigTree.nodes.length,
    scrollTop: 3600, // scrolled to row 100
    viewportHeight: 600, // ~17 rows visible
    rowHeight: 36,
    overscan: 8,
    threshold: 100,
  })
  assert.equal(winBig.virtualized, true, '>100 rows MUST activate virtual scrolling')
  const renderedCount = winBig.endIndex - winBig.startIndex
  assert.ok(renderedCount > 0 && renderedCount < 45, `expected bounded visible slice (<45), got ${renderedCount}`)
  assert.equal(winBig.topSpacerPx, winBig.startIndex * 36)
  assert.equal(winBig.bottomSpacerPx, (bigTree.nodes.length - winBig.endIndex) * 36)
  assert.equal(
    winBig.topSpacerPx + renderedCount * 36 + winBig.bottomSpacerPx,
    bigTree.nodes.length * 36,
    'virtual spacers + rendered slice must equal exact total height',
  )
}

// ============================================================================
// 7b. Adaptive single-host mode, basename disambiguation, smart title promotion,
//     isLastChild lineage flags & formatTreeShortAgo
// ============================================================================
{
  const mkTreeItem = (key, hostId, hostName, cwd, title, status, extra = {}) => ({
    key,
    hostId,
    hostName,
    cwd,
    title,
    status,
    createdAt: NOW - 100_000,
    since: NOW - 5_000,
    ...extra,
  })

  // Single-host mode omits kind: 'host' when effectiveHostCount <= 1 and no lost/reconnecting.
  const singleItems = [
    mkTreeItem('s-1', 1, 'solo', '/home/dev/shared/Projects/AI', 'AI', 'working', {
      where: 'solo · AI · 当前分支代码变更提交',
      createdAt: 1000,
    }),
    mkTreeItem('s-child-1', 1, 'solo', '/home/dev/shared/Projects/AI', 'Worker A', 'working', {
      parentKey: 's-1',
      createdAt: 1100,
    }),
    mkTreeItem('s-child-2', 1, 'solo', '/home/dev/shared/Projects/AI', 'Worker B', 'idle', {
      parentKey: 's-1',
      createdAt: 1200,
    }),
    // Two distinct directories sharing basename 'web' -> disambiguated via shortTreeDirLabel
    mkTreeItem('s-2', 1, 'solo', '/srv/alpha/web', 'alpha-task', 'idle', { createdAt: 2000 }),
    mkTreeItem('s-3', 1, 'solo', '/srv/beta/web', 'beta-task', 'idle', { createdAt: 2100 }),
    // Duplicate sibling workspace titles in same directory -> preserve explicit displayTitle, disambiguate via inlineDetail
    mkTreeItem('s-dup-1', 1, 'solo', '/srv/acme-slides', 'acme-platform', 'idle', {
      titleSource: 'workspace',
      where: '50人并发下的交互稳定性与并发安全',
      createdAt: 3000,
    }),
    mkTreeItem('s-dup-2', 1, 'solo', '/srv/acme-slides', 'acme-platform', 'idle', {
      titleSource: 'workspace',
      where: '请先读取 ~/tmp/handoff/HANDOFF.md',
      createdAt: 3100,
    }),
    // Generic pane/workspace label (w2) -> promote conversation title
    mkTreeItem('s-w2', 1, 'solo', '/srv/boot', 'w2', 'idle', {
      where: 'agent-host-2',
      createdAt: 4000,
    }),
    // Same explicit workspace title across TWO different directories on the same host -> preserve displayTitle, show where in inlineDetail
    mkTreeItem('s-xdir-1', 1, 'solo', '/repo/one', 'corral', 'working', {
      titleSource: 'workspace',
      where: 'Inspect sheet pipeline',
      createdAt: 4100,
    }),
    mkTreeItem('s-xdir-2', 1, 'solo', '/repo/two', 'corral', 'done', {
      titleSource: 'workspace',
      where: 'Second session pane',
      createdAt: 4200,
    }),
    // Terse follow-up ("做吧") must NEVER be promoted OR shown as inlineDetail!
    mkTreeItem('s-terse', 1, 'solo', '/repo/corral-wb', 'Corral Dev', 'working', {
      titleSource: 'workspace',
      where: '做吧',
      createdAt: 4250,
    }),
    mkTreeItem('s-terse-exited', 1, 'solo', '/repo/corral-wb', 'Corral Dev', 'idle', {
      titleSource: 'workspace',
      exited: true,
      where: '全部做吧',
      createdAt: 4260,
    }),
    // Custom workspace label + prefix-matching conversation title -> keep displayTitle & strip prefix for inlineDetail
    mkTreeItem('s-dgx', 1, 'solo', '/srv/dgx', 'DGX Spark', 'working', {
      where: 'DGX Spark 机器状态检查',
      createdAt: 4300,
    }),
    // Custom workspace label + distinct conversation title -> keep displayTitle & expose inlineDetail
    mkTreeItem('s-workws', 1, 'solo', '/srv/sample', 'work-ws', 'idle', {
      where: 'Fresh Live Replacement',
      createdAt: 4400,
    }),
  ]

  const tSingle = tree.buildHostProjectTree(singleItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  assert.equal(tSingle.singleHostMode, true, 'single host without issues must enable singleHostMode')
  assert.equal(tSingle.nodes.some((n) => n.kind === 'host'), false, 'singleHostMode must omit host nodes')

  // Basename-first directory labels + collision disambiguation
  const dirs = tSingle.nodes.filter((n) => n.kind === 'dir')
  assert.equal(dirs.find((d) => d.dirPath === '/home/dev/shared/Projects/AI')?.dirLabel, 'AI')
  assert.equal(dirs.find((d) => d.dirPath === '/home/dev/shared/Projects/AI')?.runningCount, 1)
  assert.equal(dirs.find((d) => d.dirPath === '/srv/acme-slides')?.dirLabel, 'acme-slides')
  assert.equal(dirs.find((d) => d.dirPath === '/srv/alpha/web')?.dirLabel, 'alpha/web')
  assert.equal(dirs.find((d) => d.dirPath === '/srv/beta/web')?.dirLabel, 'beta/web')

  // Smart title promotion, inlineDetail & noise filtering
  const s1Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-1')
  assert.equal(s1Node?.displayTitle, '当前分支代码变更提交', 'dir-echoing title must promote clean where task')
  assert.equal(s1Node?.inlineDetail, '', 'promoted title must not duplicate inlineDetail')
  const dup1Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-dup-1')
  const dup2Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-dup-2')
  assert.equal(dup1Node?.displayTitle, 'acme-platform', 'explicit workspace title must NOT be overwritten by sibling duplicate count')
  assert.equal(dup1Node?.inlineDetail, '50人并发下的交互稳定性与并发安全', 'disambiguating clean where must appear in inlineDetail')
  assert.equal(dup2Node?.displayTitle, 'acme-platform', 'handoff file-read noise in where must be dropped and keep title')
  assert.equal(dup2Node?.inlineDetail, '')

  // Generic pane/workspace label (w2) promotion
  const w2Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-w2')
  assert.equal(w2Node?.displayTitle, 'agent-host-2', 'generic w2 workspace label must promote conversation title')
  assert.equal(w2Node?.inlineDetail, '')

  // Cross-directory shared explicit workspace title stays intact while inlineDetail disambiguates
  const xdir1Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-xdir-1')
  const xdir2Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-xdir-2')
  assert.equal(xdir1Node?.displayTitle, 'corral', 'explicit workspace title must be preserved across directories (pane 1)')
  assert.equal(xdir1Node?.inlineDetail, 'Inspect sheet pipeline', 'clean where disambiguates via inlineDetail (pane 1)')
  assert.equal(xdir2Node?.displayTitle, 'corral', 'explicit workspace title must be preserved across directories (pane 2)')
  assert.equal(xdir2Node?.inlineDetail, 'Second session pane', 'clean where disambiguates via inlineDetail (pane 2)')

  // Terse follow-ups ("做吧" / "全部做吧") must NEVER overwrite displayTitle or pollute inlineDetail
  const terseNode = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-terse')
  assert.equal(terseNode?.displayTitle, 'Corral Dev', 'workspace title must stay Corral Dev despite exited duplicate and terse where')
  assert.equal(terseNode?.inlineDetail, '', 'terse follow-up "做吧" must never appear in inlineDetail')

  // Custom workspace label + prefix-stripped inlineDetail & non-prefix inlineDetail
  const dgxNode = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-dgx')
  assert.equal(dgxNode?.displayTitle, 'DGX Spark', 'distinct custom workspace label must remain displayTitle')
  assert.equal(dgxNode?.inlineDetail, '机器状态检查', 'inlineDetail must strip redundant leading displayTitle prefix')

  const workWsNode = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-workws')
  assert.equal(workWsNode?.displayTitle, 'work-ws')
  assert.equal(workWsNode?.inlineDetail, 'Fresh Live Replacement', 'non-promoted meaningful where must appear in inlineDetail')

  // isLastChild flags on child Workers
  const c1Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-child-1')
  const c2Node = tSingle.nodes.find((n) => n.kind === 'session' && n.key === 's-child-2')
  assert.equal(c1Node?.isLastChild, false)
  assert.equal(c2Node?.isLastChild, true)

  // Multi-host via totalHosts >= 2 OR lost/reconnecting disables singleHostMode
  const tMultiByTotal = tree.buildHostProjectTree(singleItems, { filter: 'all', nowMs: NOW, totalHosts: 2 })
  assert.equal(tMultiByTotal.singleHostMode, false)
  assert.equal(tMultiByTotal.nodes.some((n) => n.kind === 'host'), true)

  const tReconn = tree.buildHostProjectTree(
    [mkTreeItem('s-r', 1, 'solo', '/srv/app', 'Task', 'working', { reconnecting: true })],
    { filter: 'all', nowMs: NOW, totalHosts: 1 },
  )
  assert.equal(tReconn.singleHostMode, true, 'single host transient reconnect must keep singleHostMode to avoid 28px layout jump')
  assert.equal(tReconn.nodes.some((n) => n.kind === 'host'), false)

  // formatTreeShortAgo handles ms, Unix seconds, and boundaries
  assert.equal(tree.formatTreeShortAgo(undefined, NOW), '')
  assert.equal(tree.formatTreeShortAgo(NOW - 10_000, NOW), '1m')
  assert.equal(tree.formatTreeShortAgo(NOW - 5 * 60_000, NOW), '5m')
  assert.equal(tree.formatTreeShortAgo(Math.floor((NOW - 3 * 3600_000) / 1000), NOW), '3h')
  assert.equal(tree.formatTreeShortAgo(NOW - 4 * 86400_000, NOW), '4d')
  assert.equal(tree.formatTreeShortAgo(NOW - 65 * 86400_000, NOW), '2mo')
}

// ============================================================================
// 8. PushEvent inbox_state_changed parsing
// ============================================================================
{
  const parsed = push.parsePushMessage(JSON.stringify({ t: 'inbox_state_changed', reason: 'auto_wake', host: 7, pane: 'p1' }))
  assert.deepEqual(parsed, { t: 'inbox_state_changed', reason: 'auto_wake', host: 7, pane: 'p1' })
}

// ============================================================================
// 8b. P1-08: Collision-free canonical inbox server key across custom tmux sockets
// ============================================================================
{
  const sockASess = {
    id: 'obs_1_tmux_a',
    persistence: 'tmux',
    mux_session: 'main',
    tmux_session_id: '$1',
    tmux_socket: '/tmp/tmux-a.sock',
    source_label: 'tmux:main',
    identity_tuple: { mux_kind: 'tmux', socket_path: '/tmp/tmux-a.sock', session_id: '$1', session_name: 'main' },
  }
  const sockBSess = {
    id: 'obs_1_tmux_b',
    persistence: 'tmux',
    mux_session: 'main',
    tmux_session_id: '$1',
    tmux_socket: '/tmp/tmux-b.sock',
    source_label: 'tmux:main',
    identity_tuple: { mux_kind: 'tmux', socket_path: '/tmp/tmux-b.sock', session_id: '$1', session_name: 'main' },
  }
  const keyA = inbox.canonicalInboxServerKey(sockASess)
  const keyB = inbox.canonicalInboxServerKey(sockBSess)
  assert.notEqual(keyA, keyB, 'two custom tmux sockets sharing session name main MUST produce distinct canonical keys')
  assert.notEqual(keyA, 'tmux:main', 'canonical key must never collapse to display label tmux:main')
  assert.equal(keyA, 'tmux:/tmp/tmux-a.sock:$1')
  assert.equal(keyB, 'tmux:/tmp/tmux-b.sock:$1')

  // Backend-supplied inbox_server_key is preferred verbatim.
  assert.equal(
    inbox.canonicalInboxServerKey({ ...sockASess, inbox_server_key: 'tmux:srv-custom-1:$1' }),
    'tmux:srv-custom-1:$1',
  )

  // Snoozing/marking pane %1 on socket A MUST NOT cross-contaminate pane %1 on socket B,
  // even if a legacy empty-server fallback entry exists in the persisted map.
  const persistedMulti = new Map([
    [
      inbox.inboxStateLookupKey(1, keyA, '%1'),
      { hostId: 1, server: keyA, pane: '%1', snoozedUntil: NOW + 3_600_000, readCursor: 'ag-a:term#1' },
    ],
    [
      inbox.inboxStatePaneFallbackKey(1, '%1'),
      { hostId: 1, server: '', pane: '%1', snoozedUntil: NOW + 3_600_000, readCursor: 'ag-legacy:term#1' },
    ],
  ])
  assert.ok(inbox.lookupInboxPersistedState(persistedMulti, 1, keyA, '%1'), 'exact socket A lookup succeeds')
  assert.equal(
    inbox.lookupInboxPersistedState(persistedMulti, 1, keyB, '%1'),
    undefined,
    'non-empty server key B must NEVER fall back to cross-socket empty-server entry for pane %1',
  )

  // End-to-end projection: socket A pane %1 already read via readCursor, socket B pane %1 stays pending outcome!
  const projMulti = inbox.buildInboxProjection(
    [
      makeInput({ key: 'a:%1', hostId: 1, server: keyA, sourceLabel: 'tmux:main', pane: '%1', agentSession: 'ag-a', mark: 'term#1', status: 'done' }),
      makeInput({ key: 'b:%1', hostId: 1, server: keyB, sourceLabel: 'tmux:main', pane: '%1', agentSession: 'ag-b', mark: 'term#1', status: 'done' }),
    ],
    persistedMulti,
    NOW,
  )
  assert.deepEqual(projMulti.outcomes.map((c) => c.key), ['b:%1'])
  assert.equal(projMulti.outcomes[0].sourceLabel, 'tmux:main', 'UI display label stays readable tmux:main')
}

// ============================================================================
// 9. Static wiring checks on InboxWorkspaceView, InboxDetailPane, HostProjectTree, AgentsChat
// ============================================================================
{
  const inboxWsSrc = readSrc('../src/terminal/InboxWorkspaceView.tsx')
  const inboxDetailSrc = readSrc('../src/terminal/InboxDetailPane.tsx')
  const treeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')

  assert.match(inboxWsSrc, /shouldBlockShiftedClick\(/, 'InboxWorkspaceView must wire ShiftGuard')
  assert.match(inboxWsSrc, /inbox\.markAllResultsDone/, 'InboxWorkspaceView must render batch complete-all-results action')
  assert.match(inboxWsSrc, /inbox\.action\.markDone/, 'InboxWorkspaceView must render inline done button')
  assert.match(inboxDetailSrc, /inbox-detail-targets/, 'InboxDetailPane must render multi-target ask tabs')
  assert.match(treeSrc, /computeVirtualTreeWindow\(/, 'HostProjectTree must wire >100-row virtual windowing')
  assert.match(treeSrc, /inbox\.childAskCount/, 'HostProjectTree must render folded child approval badge')
  assert.match(agentsChatSrc, /wb\.view\.inbox/, 'AgentsChat must render mobile Inbox view switch tab')
  assert.match(agentsChatSrc, /wb\.view\.tree/, 'AgentsChat must render Host Project Tree header/tab')
  assert.match(agentsChatSrc, /buildInboxV2Projection\(/, 'AgentsChat must wire buildInboxV2Projection')
  assert.match(agentsChatSrc, /InboxWorkspaceView/, 'AgentsChat must render InboxWorkspaceView')
  assert.match(agentsChatSrc, /canonicalInboxServerKey\(/, 'AgentsChat must use collision-free canonicalInboxServerKey')
  assert.match(agentsChatSrc, /GlobalQuotaOverviewChip/, 'AgentsChat must wire GlobalQuotaOverviewChip in status bar')
  assert.match(treeSrc, /GitFork/, 'HostProjectTree must render GitFork for linked worktree dirs')
  assert.match(treeSrc, /SquareTerminal/, 'HostProjectTree must render SquareTerminal for bg process indicator')
  assert.match(treeSrc, /wb-tree-child-idle-group/, 'HostProjectTree must render single-line child_idle_group')
}

// ============================================================================
// 10. Batch 1 / Change 01: Worktree dir ordering, bg process separation & stale,
//     running shelf main-turn-only, and >=2 idle herdr-child auto-folding
// ============================================================================
{
  const mkTreeItem = (key, hostId, hostName, cwd, title, status, extra = {}) => ({
    key,
    hostId,
    hostName,
    cwd,
    title,
    status,
    createdAt: NOW - 100_000,
    since: NOW - 5_000,
    ...extra,
  })

  // 10a. Linked worktrees sort immediately after their main repo, and by visible dirLabel A-Z in 'name' mode
  const wtItems = [
    mkTreeItem('s-other', 1, 'dev', '/work/alpha-app', 'Alpha', 'idle', { createdAt: 100 }),
    mkTreeItem('s-wt-a', 1, 'dev', '/tmp/wt-feature-a', 'WT A', 'idle', {
      createdAt: 200,
      worktreeInfo: { isLinked: true, branch: 'feat/a', mainDir: '/work/corral' },
    }),
    mkTreeItem('s-main', 1, 'dev', '/work/corral', 'Main Repo', 'working', { createdAt: 300 }),
    mkTreeItem('s-wt-b', 1, 'dev', '/work/corral-wb', 'WT B', 'idle', {
      createdAt: 400,
      worktreeInfo: { isLinked: true, branch: 'feat/workbench', mainDir: '/work/corral' },
    }),
    mkTreeItem('s-zeta', 1, 'dev', '/work/zeta-app', 'Zeta', 'idle', { createdAt: 500 }),
  ]
  const wtTree = tree.buildHostProjectTree(wtItems, { filter: 'all', sortMode: 'name', nowMs: NOW, totalHosts: 1 })
  const dirNodes = wtTree.nodes.filter((n) => n.kind === 'dir')
  assert.deepEqual(
    dirNodes.map((d) => d.dirPath),
    ['/work/alpha-app', '/work/corral', '/work/corral-wb', '/tmp/wt-feature-a', '/work/zeta-app'],
    'in name mode, linked worktrees follow main repo ordered by visible dirLabel (corral-wb before wt-feature-a)',
  )
  const wtANode = dirNodes.find((d) => d.dirPath === '/tmp/wt-feature-a')
  assert.equal(wtANode.isLinkedWorktree, true)
  assert.equal(wtANode.worktreeBranch, 'feat/a')
  assert.equal(wtANode.worktreeMainDir, '/work/corral')
  assert.equal(dirNodes.find((d) => d.dirPath === '/work/corral').isLinkedWorktree, false)

  // 10b. isTreeRunning vs resolveTreeBgIndicator (running vs stale) + idle_group protection
  const itemWorking = mkTreeItem('bg-work', 1, 'dev', '/work/corral', 'Working AI', 'working', { cmdsCount: 2 })
  const itemBgCmd = mkTreeItem('bg-cmd', 1, 'dev', '/work/corral', 'Vite Server', 'idle', {
    cmdsCount: 2,
    bgCmdCount: 2,
    bgNote: '2 个后台命令运行中 · vite dev',
    since: NOW - 8 * 3600_000, // older than 6h LONG_IDLE_AGE_MS
  })
  const itemBgStale = mkTreeItem('bg-stale', 1, 'dev', '/work/corral', 'Long Bg Task', 'idle', {
    bg: 'stale',
    bgCmdCount: 1,
    cmdsCount: 0,
    bgNote: '1 个后台子任务运行中',
    since: NOW - 5_000,
  })
  assert.equal(tree.isTreeRunning(itemWorking), true, 'main turn working => isTreeRunning true')
  assert.equal(tree.resolveTreeBgIndicator(itemWorking), null, 'main turn working suppresses bg indicator')
  assert.equal(tree.isTreeRunning(itemBgCmd), false, 'idle + bg cmds must NOT spin as main turn running')
  assert.deepEqual(tree.resolveTreeBgIndicator(itemBgCmd), {
    kind: 'running',
    count: 2,
    note: '2 个后台命令运行中 · vite dev',
  })
  assert.equal(tree.isTreeRunning(itemBgStale), false, 'stale bg must NOT spin as main turn running')
  assert.deepEqual(tree.resolveTreeBgIndicator(itemBgStale), {
    kind: 'stale',
    count: 1,
    note: '1 个后台子任务运行中',
  })

  const bgTree = tree.buildHostProjectTree([itemWorking, itemBgCmd, itemBgStale], { filter: 'all', nowMs: NOW, totalHosts: 1 })
  // itemBgCmd must NOT be folded into idle_group despite 2h old since!
  assert.equal(bgTree.nodes.some((n) => n.kind === 'idle_group'), false, 'running bg indicator must not fold into idle_group')
  const bgCmdNode = bgTree.nodes.find((n) => n.kind === 'session' && n.key === 'bg-cmd')
  const bgStaleNode = bgTree.nodes.find((n) => n.kind === 'session' && n.key === 'bg-stale')
  assert.equal(bgCmdNode.isRunning, false)
  assert.equal(bgCmdNode.bgIndicator?.kind, 'running')
  assert.ok(bgCmdNode.tooltipText.includes('vite dev'), 'bg note must be included in session tooltipText')
  assert.equal(bgStaleNode.isRunning, false)
  assert.equal(bgStaleNode.bgIndicator?.kind, 'stale')

  // Inbox v2 removes the running shelf entirely (working/idle/bg tasks stay out of Inbox).
  const inboxBgProj = inbox.buildInboxProjection(
    [
      makeInput({ key: 's1:p-vite', pane: 'p-vite', status: 'idle', cmdsCount: 1, bgCmdCount: 1 }),
      makeInput({ key: 's1:p-stale', pane: 'p-stale', status: 'idle', bg: 'stale' }),
      makeInput({ key: 's1:p-real', pane: 'p-real', status: 'working' }),
      makeInput({ key: 's1:p-child-owner', pane: 'p-child-owner', status: 'idle' }),
      makeInput({ key: 's1:p-child-work', pane: 'p-child-work', parentKey: 's1:p-child-owner', status: 'working' }),
    ],
    undefined,
    NOW,
  )
  assert.deepEqual(inboxBgProj.runningActive, [], 'Inbox v2 must not render a running shelf')
  assert.deepEqual(inboxBgProj.asks, [])
  assert.deepEqual(inboxBgProj.outcomes, [])

  // 10c. Auto-collapse >=2 finished/idle herdr-child panes into single child_idle_group row
  const childFoldItems = [
    mkTreeItem('p-main', 1, 'dev', '/work/corral', 'Coordinator', 'working', { createdAt: 1000 }),
    mkTreeItem('c-active', 1, 'dev', '/work/corral', 'Worker Active', 'working', { parentKey: 'p-main', createdAt: 1100 }),
    mkTreeItem('c-idle-1', 1, 'dev', '/work/corral', 'Worker Done 1', 'idle', { parentKey: 'p-main', createdAt: 1200 }),
    mkTreeItem('c-idle-2', 1, 'dev', '/work/corral', 'Worker Done 2', 'idle', { parentKey: 'p-main', createdAt: 1300 }),
    mkTreeItem('c-idle-3', 1, 'dev', '/work/corral', 'Worker Exited', 'idle', { parentKey: 'p-main', exited: true, createdAt: 1400 }),
  ]
  const foldedChildTree = tree.buildHostProjectTree(childFoldItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const childGroup = foldedChildTree.nodes.find((n) => n.kind === 'child_idle_group')
  assert.ok(childGroup, '>=2 idle children must collapse into a child_idle_group row')
  assert.equal(childGroup.collapsed, true)
  assert.equal(childGroup.count, 3)
  assert.equal(childGroup.isLastChild, true)
  const visibleChildKeys = foldedChildTree.nodes.filter((n) => n.kind === 'session' && n.isChild).map((n) => n.key)
  assert.deepEqual(visibleChildKeys, ['c-active'], 'only active child visible while child_idle_group collapsed')
  assert.equal(
    foldedChildTree.nodes.find((n) => n.kind === 'session' && n.key === 'c-active').isLastChild,
    false,
    'active child before child_idle_group must have isLastChild === false',
  )

  // Expanding child_idle_group reveals all 3 idle children with accurate isLastChild (sorted newest-first)
  const expandedChildTree = tree.buildHostProjectTree(childFoldItems, {
    filter: 'all',
    nowMs: NOW,
    totalHosts: 1,
    expandedChildIdleGroups: new Set([childGroup.id]),
  })
  const expandedChildGroup = expandedChildTree.nodes.find((n) => n.kind === 'child_idle_group')
  assert.equal(expandedChildGroup.collapsed, false)
  assert.equal(expandedChildGroup.isLastChild, false)
  const expandedVisibleChildKeys = expandedChildTree.nodes.filter((n) => n.kind === 'session' && n.isChild).map((n) => n.key)
  assert.deepEqual(expandedVisibleChildKeys, ['c-active', 'c-idle-3', 'c-idle-2', 'c-idle-1'])
  assert.equal(expandedChildTree.nodes.find((n) => n.kind === 'session' && n.key === 'c-idle-1').isLastChild, true)

  // With only 1 idle child, no child_idle_group is created
  const oneIdleChildTree = tree.buildHostProjectTree(childFoldItems.slice(0, 3), { filter: 'all', nowMs: NOW, totalHosts: 1 })
  assert.equal(oneIdleChildTree.nodes.some((n) => n.kind === 'child_idle_group'), false)
}

// ============================================================================
// 11. Batch 1 / Change 02: Parent+child concurrent asks target alignment &
//     same-group consecutive resolution advance
// ============================================================================
{
  const items = [
    makeInput({
      key: 's1:p-both',
      pane: 'p-both',
      title: 'Deploy Release',
      status: 'blocked',
      now: 'Approve parent deploy?',
      waitKind: 'approve',
      waitingSince: NOW - 10_000,
    }),
    makeInput({
      key: 's1:c-newer',
      pane: 'c-newer',
      parentKey: 's1:p-both',
      title: 'Worker DB',
      status: 'blocked',
      now: 'Run prisma migrate?',
      waitKind: 'approve',
      waitingSince: NOW - 1_000,
    }),
    makeInput({
      key: 's1:c-older',
      pane: 'c-older',
      parentKey: 's1:p-both',
      title: 'Worker CDN',
      status: 'blocked',
      now: 'Purge cache?',
      waitKind: 'approve',
      waitingSince: NOW - 5_000,
    }),
    makeInput({
      key: 's1:p-other',
      pane: 'p-other',
      title: 'Other Urgent',
      status: 'blocked',
      now: 'Allow git push?',
      waitKind: 'approve',
      waitingSince: NOW - 500, // newer than p-both so sits ABOVE p-both in asks!
    }),
  ]

  const proj = inbox.buildInboxProjection(items, undefined, NOW)
  assert.equal(proj.asks.length, 2)
  assert.equal(proj.asks[0].key, 's1:p-other')
  const bothCard = proj.asks[1]
  assert.equal(bothCard.key, 's1:p-both')
  assert.equal(bothCard.askSummary, 'Approve parent deploy?', 'parent+child askSummary must match parent')
  assert.equal(bothCard.askTargets.length, 3)
  assert.deepEqual(
    bothCard.askTargets.map((t) => [t.key, t.role, t.summary]),
    [
      ['s1:p-both', 'parent', 'Approve parent deploy?'],
      ['s1:c-newer', 'child', 'Run prisma migrate?'],
      ['s1:c-older', 'child', 'Purge cache?'],
    ],
    'askTargets must put parent first followed by sorted children so askTargets[0] aligns 100% with askSummary',
  )
  assert.equal(bothCard.aggregatedChild.key, 's1:c-newer', 'aggregatedChild preserved for compatibility')

  // Consecutive same-group resolution: resolving parent 's1:p-both' advances to sibling 's1:c-newer'
  // (NOT jumping away to s1:p-other before finishing the group!)
  assert.equal(
    inbox.resolveInboxActiveSelection('s1:p-both', proj.asks, proj.outcomes, 'user_resolved_current'),
    's1:c-newer',
    'resolving parent ask must advance to next pending child in the same group',
  )

  // Resolving 's1:c-newer' when only children [c-newer, c-older] remain on p-both advances to 's1:c-older'
  const asksChildrenOnly = [
    proj.asks[0],
    { ...bothCard, askTargets: bothCard.askTargets.slice(1) },
  ]
  assert.equal(
    inbox.resolveInboxActiveSelection('s1:c-newer', asksChildrenOnly, proj.outcomes, 'user_resolved_current'),
    's1:c-older',
    'resolving first child ask must advance to second child in the same group even when another card is above',
  )

  // Resolving last remaining target 's1:c-older' advances to next ask card 's1:p-other'
  const asksLastChild = [
    proj.asks[0],
    { ...bothCard, askTargets: [bothCard.askTargets[2]] },
  ]
  assert.equal(
    inbox.resolveInboxActiveSelection('s1:c-older', asksLastChild, proj.outcomes, 'user_resolved_current'),
    's1:p-other',
    'resolving last target in group must advance to next ask card',
  )
}

// ============================================================================
// 12. Projects Tree Overhaul: visible-label A-Z sort, recent/pinned(0) sort,
//     idle newest-first order, A2 dormant_group (no double-collapse), worktree
//     family ownership, 8-row active preview cap with protected items, &
//     pinned child preservation
// ============================================================================
{
  const mkTreeItem = (key, overrides = {}) => ({
    key,
    hostId: 1,
    hostName: 'dev',
    cwd: '/home/dev/shared/Projects/AI',
    title: key,
    status: 'working',
    createdAt: NOW - 100_000,
    since: NOW - 5_000,
    ...overrides,
  })

  // 12a. Name sort uses visible dirLabel (NOT hidden full path!):
  // /home/dev/shared/Projects/AI ("AI") MUST precede /home/dev/Projects/Zeta-Benchmark ("Zeta-Benchmark")!
  const visiblePathItems = [
    mkTreeItem('s-bench', { cwd: '/home/dev/Projects/Zeta-Benchmark', title: 'Bench', since: NOW - 1_000 }),
    mkTreeItem('s-ai', { cwd: '/home/dev/shared/Projects/AI', title: 'AI Task', since: NOW - 10_000 }),
  ]
  const nameSorted = tree.buildHostProjectTree(visiblePathItems, {
    filter: 'all',
    sortMode: 'name',
    nowMs: NOW,
    totalHosts: 1,
  })
  assert.deepEqual(
    nameSorted.nodes.filter((n) => n.kind === 'dir').map((d) => d.dirLabel),
    ['AI', 'Zeta-Benchmark'],
    'name mode must sort directories by visible dirLabel, never hidden full path',
  )
  // In default recent mode, Zeta-Benchmark (1s ago) precedes AI (10s ago).
  const recentSorted = tree.buildHostProjectTree(visiblePathItems, {
    filter: 'all',
    sortMode: 'recent',
    nowMs: NOW,
    totalHosts: 1,
  })
  assert.deepEqual(
    recentSorted.nodes.filter((n) => n.kind === 'dir').map((d) => d.dirLabel),
    ['Zeta-Benchmark', 'AI'],
    'recent mode must sort directories by latest active session timestamp DESC',
  )

  // 12b. Pinned index 0 MUST sort first (never falsy!), followed by pinned 1, then recent DESC.
  const pinnedItems = [
    mkTreeItem('p-unpinned-new', { since: NOW - 1_000 }),
    mkTreeItem('p-pin-1', { pinned: 1, since: NOW - 50_000 }),
    mkTreeItem('p-pin-0', { pinned: 0, since: NOW - 90_000 }),
    mkTreeItem('p-unpinned-old', { since: NOW - 20_000 }),
  ]
  const pinTree = tree.buildHostProjectTree(pinnedItems, { filter: 'all', sortMode: 'recent', nowMs: NOW, totalHosts: 1 })
  assert.deepEqual(
    pinTree.nodes.filter((n) => n.kind === 'session').map((n) => n.key),
    ['p-pin-0', 'p-pin-1', 'p-unpinned-new', 'p-unpinned-old'],
    'pinned: 0 must be treated as pinned and ordered before pinned: 1 and unpinned rows',
  )

  // 12c. Long idle / exited strictly sorted newest-to-oldest (9m -> 7h -> 12h -> 3d -> 10d) in BOTH modes!
  const MIN = 60_000
  const HOUR = 60 * MIN
  const DAY = 24 * HOUR
  assert.equal(tree.LONG_IDLE_AGE_MS, 6 * HOUR, 'LONG_IDLE_AGE_MS must be 6 hours')
  assert.equal(tree.DORMANT_PROJECT_AGE_MS, 3 * DAY, 'DORMANT_PROJECT_AGE_MS must be 72 hours (3 days)')
  const idleOrderItems = [
    mkTreeItem('active-anchor', { status: 'working', since: NOW - 1_000 }),
    mkTreeItem('idle-10d', { status: 'idle', exited: true, since: NOW - 10 * DAY }),
    mkTreeItem('idle-12h', { status: 'idle', since: NOW - 12 * HOUR }),
    mkTreeItem('idle-3d', { status: 'idle', exited: true, since: NOW - 3 * DAY }),
    mkTreeItem('idle-7h', { status: 'idle', since: NOW - 7 * HOUR }),
    mkTreeItem('idle-9m', { status: 'idle', exited: true, since: NOW - 9 * MIN }),
  ]
  for (const mode of ['recent', 'name']) {
    const tIdle = tree.buildHostProjectTree(idleOrderItems, {
      filter: 'all',
      sortMode: mode,
      nowMs: NOW,
      totalHosts: 1,
      expandedIdleGroups: new Set(['idle:1:/home/dev/shared/Projects/AI']),
    })
    const idleKeys = tIdle.nodes
      .filter((n) => n.kind === 'session' && n.key.startsWith('idle-'))
      .map((n) => n.key)
    assert.deepEqual(
      idleKeys,
      ['idle-9m', 'idle-7h', 'idle-12h', 'idle-3d', 'idle-10d'],
      `idle_group must strictly sort newest-to-oldest in ${mode} mode`,
    )
  }

  // 12d. A2 dormant_group: pure idle dirs >= 72h old collected into default-collapsed drawer;
  //      expanding drawer shows single-line collapsed dirs at depth 1; expanding a dormant dir directly lists sessions with NO inner idle_group!
  const dormantMixItems = [
    mkTreeItem('act-1', { cwd: '/repo/active-app', status: 'working', since: NOW - 5_000 }),
    mkTreeItem('dorm-a-1', { cwd: '/repo/old-alpha', status: 'idle', since: NOW - 5 * DAY }),
    mkTreeItem('dorm-a-2', { cwd: '/repo/old-alpha', status: 'idle', exited: true, since: NOW - 4 * DAY }),
    mkTreeItem('dorm-b-1', { cwd: '/repo/old-beta', status: 'idle', exited: true, since: NOW - 6 * DAY }),
  ]
  const tDormCollapsed = tree.buildHostProjectTree(dormantMixItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const dg = tDormCollapsed.nodes.find((n) => n.kind === 'dormant_group')
  assert.ok(dg, 'mixed host must render dormant_group drawer')
  assert.equal(dg.collapsed, true, 'dormant_group defaults collapsed when active dirs exist')
  assert.equal(dg.dirCount, 2)
  assert.equal(dg.sessionCount, 3)
  assert.deepEqual(
    tDormCollapsed.nodes.filter((n) => n.kind === 'dir').map((d) => d.dirLabel),
    ['active-app'],
    'dormant dirs hidden while dormant_group is collapsed',
  )

  // 12d-2. Relaxed dormancy threshold (72h): 2h-old and 24h-old idle projects stay in the main tree
  //        with their latest session visible (NOT in dormant_group), while a 4d-old (96h) project enters dormant_group!
  const thresholdItems = [
    mkTreeItem('now-work', { cwd: '/repo/active-now', status: 'working', since: NOW - 5_000 }),
    mkTreeItem('idle-2h', { cwd: '/repo/recent-2h', status: 'idle', since: NOW - 2 * HOUR }),
    mkTreeItem('idle-24h-older', { cwd: '/repo/recent-24h', status: 'idle', since: NOW - 30 * HOUR }),
    mkTreeItem('idle-24h-latest', { cwd: '/repo/recent-24h', status: 'idle', since: NOW - 24 * HOUR }),
    mkTreeItem('idle-24h-exited', { cwd: '/repo/recent-24h', status: 'idle', exited: true, since: NOW - 12 * HOUR }),
    mkTreeItem('idle-96h', { cwd: '/repo/stale-4d', status: 'idle', since: NOW - 96 * HOUR }),
  ]
  const tThreshold = tree.buildHostProjectTree(thresholdItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const visibleDirs = tThreshold.nodes.filter((n) => n.kind === 'dir')
  assert.deepEqual(
    visibleDirs.map((d) => [d.dirLabel, d.isDormant]),
    [
      ['active-now', false],
      ['recent-2h', false],
      ['recent-24h', false],
    ],
    '2h-old and 24h-old idle projects must remain in main project tree (not dormant)',
  )
  const visibleSessions2h = tThreshold.nodes.filter((n) => n.kind === 'session' && n.dirPath === '/repo/recent-2h').map((n) => n.key)
  assert.deepEqual(visibleSessions2h, ['idle-2h'], '2h-old idle session must stay directly visible')
  const visibleSessions24h = tThreshold.nodes.filter((n) => n.kind === 'session' && n.dirPath === '/repo/recent-24h').map((n) => n.key)
  assert.deepEqual(
    visibleSessions24h,
    ['idle-24h-latest'],
    '24h-old project (<72h) must promote its most recently active non-exited session directly into active list',
  )
  const thresholdDg = tThreshold.nodes.find((n) => n.kind === 'dormant_group')
  assert.ok(thresholdDg && thresholdDg.dirCount === 1 && thresholdDg.sessionCount === 1, 'only the 96h-old project enters dormant_group')

  // Expand dormant_group -> dormant dirs appear at depth 1 and default single-line collapsed (isDormant === true)
  const tDormOpen = tree.buildHostProjectTree(dormantMixItems, {
    filter: 'all',
    nowMs: NOW,
    totalHosts: 1,
    expandedDormantHosts: new Set([dg.id]),
  })
  const dormAlphaDir = tDormOpen.nodes.find((n) => n.kind === 'dir' && dPathMatch(n, '/repo/old-alpha'))
  const dormBetaDir = tDormOpen.nodes.find((n) => n.kind === 'dir' && dPathMatch(n, '/repo/old-beta'))
  assert.equal(dormAlphaDir?.depth, 1)
  assert.equal(dormAlphaDir?.isDormant, true)
  assert.equal(dormAlphaDir?.collapsed, true, 'dormant dirs default single-line collapsed inside dormant_group')
  assert.equal(dormBetaDir?.collapsed, true)

  // Expand /repo/old-alpha -> directly emits its idle sessions sorted newest-first with ZERO inner idle_group!
  const tDormDirOpen = tree.buildHostProjectTree(dormantMixItems, {
    filter: 'all',
    nowMs: NOW,
    totalHosts: 1,
    expandedDormantHosts: new Set([dg.id]),
    dirExpandOverrides: new Map([['dir:1:/repo/old-alpha:dormant', true]]),
  })
  assert.equal(
    tDormDirOpen.nodes.some((n) => n.kind === 'idle_group' && n.dirPath === '/repo/old-alpha'),
    false,
    'dormant directory must NOT render an inner idle_group (no double collapse)',
  )
  assert.deepEqual(
    tDormDirOpen.nodes.filter((n) => n.kind === 'session' && n.dirPath === '/repo/old-alpha').map((n) => n.key),
    ['dorm-a-2', 'dorm-a-1'],
  )

  // Cold host (0 active families): dormant_group defaults EXPANDED so host never looks empty!
  const tColdHost = tree.buildHostProjectTree(dormantMixItems.slice(1), { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const coldDg = tColdHost.nodes.find((n) => n.kind === 'dormant_group')
  assert.ok(coldDg && coldDg.collapsed === false, 'cold host with 0 active dirs must default dormant_group expanded')

  // 12e. Worktree family unified ownership + no child worktree pollution
  const wtFamilyItems = [
    // Dormant main repo (>= 72h old)
    mkTreeItem('main-old', { cwd: '/repo/corral', status: 'idle', since: NOW - 4 * DAY }),
    // Active linked worktree -> keeps entire family in active area!
    mkTreeItem('wt-active', {
      cwd: '/repo/corral-wt',
      status: 'working',
      since: NOW - 2_000,
      worktreeInfo: { isLinked: true, branch: 'feat/tree', mainDir: '/repo/corral' },
    }),
    // Child worker in a different worktree must NOT pollute its parent's plain repo dir!
    mkTreeItem('plain-parent', { cwd: '/repo/plain', status: 'working', since: NOW - 5_000 }),
    mkTreeItem('child-other-wt', {
      cwd: '/repo/other-wt',
      parentKey: 'plain-parent',
      status: 'working',
      since: NOW - 4_000,
      worktreeInfo: { isLinked: true, branch: 'feat/other', mainDir: '/repo/other' },
    }),
  ]
  const tWtFam = tree.buildHostProjectTree(wtFamilyItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  assert.equal(tWtFam.nodes.some((n) => n.kind === 'dormant_group'), false, 'active worktree keeps dormant main repo in active area')
  const famDirs = tWtFam.nodes.filter((n) => n.kind === 'dir')
  assert.deepEqual(
    famDirs.map((d) => [d.dirPath, d.isDormant, d.collapsed, d.isLinkedWorktree]),
    [
      ['/repo/corral', true, true, false],
      ['/repo/corral-wt', false, false, true],
      ['/repo/plain', false, false, false],
    ],
    'dormant main repo stays first & single-line collapsed before active linked worktree; plain parent dir not polluted by child worktreeInfo',
  )

  // 12f. Single directory >8 active sessions soft preview cap + protected items at ranks 11 & 12
  const twelveItems = []
  for (let i = 1; i <= 12; i++) {
    twelveItems.push(
      mkTreeItem(`act-${String(i).padStart(2, '0')}`, {
        cwd: '/repo/big-ai',
        status: i === 12 ? 'blocked' : 'working',
        current: i === 11,
        since: NOW - i * 1_000, // act-01 newest .. act-12 oldest
      }),
    )
  }
  const tCap = tree.buildHostProjectTree(twelveItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const visibleCapKeys = tCap.nodes.filter((n) => n.kind === 'session').map((n) => n.key)
  assert.deepEqual(
    visibleCapKeys,
    ['act-01', 'act-02', 'act-03', 'act-04', 'act-05', 'act-06', 'act-11', 'act-12'],
    '8-row cap must keep protected current(11) & Hard Ask(12) in their exact original relative order',
  )
  const moreNode = tCap.nodes.find((n) => n.kind === 'more_sessions')
  assert.ok(moreNode && moreNode.expanded === false && moreNode.hiddenCount === 4)

  // Expanding more_sessions reveals all 12 active sessions in exact order
  const tCapExpanded = tree.buildHostProjectTree(twelveItems, {
    filter: 'all',
    nowMs: NOW,
    totalHosts: 1,
    expandedMoreDirs: new Set([moreNode.id]),
  })
  assert.equal(tCapExpanded.nodes.filter((n) => n.kind === 'session').length, 12)
  assert.equal(tCapExpanded.nodes.find((n) => n.kind === 'more_sessions')?.expanded, true)

  // Discovery mode (search query) bypasses more_sessions cap & dormant_group!
  const tSearch = tree.buildHostProjectTree(twelveItems, { filter: 'all', query: 'act-09', nowMs: NOW, totalHosts: 1 })
  assert.deepEqual(
    tSearch.nodes.filter((n) => n.kind === 'session').map((n) => n.key),
    ['act-09'],
  )
  assert.equal(tSearch.nodes.some((n) => n.kind === 'more_sessions'), false)

  // 12g. Pinned child worker (pinned: 0) stays in activeChildren and is NOT collapsed into child_idle_group
  const pinnedChildItems = [
    mkTreeItem('pc-parent', { cwd: '/repo/pchild', status: 'working', since: NOW - 1_000 }),
    mkTreeItem('pc-pin', { cwd: '/repo/pchild', parentKey: 'pc-parent', status: 'idle', pinned: 0, since: NOW - 5_000 }),
    mkTreeItem('pc-idle-1', { cwd: '/repo/pchild', parentKey: 'pc-parent', status: 'idle', since: NOW - 2_000 }),
    mkTreeItem('pc-idle-2', { cwd: '/repo/pchild', parentKey: 'pc-parent', status: 'idle', since: NOW - 3_000 }),
  ]
  const tPinChild = tree.buildHostProjectTree(pinnedChildItems, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  assert.deepEqual(
    tPinChild.nodes.filter((n) => n.kind === 'session' && n.isChild).map((n) => n.key),
    ['pc-pin'],
    'pinned: 0 child worker must remain visible outside child_idle_group',
  )
  assert.equal(tPinChild.nodes.find((n) => n.kind === 'child_idle_group')?.count, 2)

  // 12h. P2-1: compareVisibleName strict transitivity with zero-width characters across all 6 permutations
  const zwNames = ['alpha', 'Alpha', 'alpha\u200b']
  const perms = [
    [zwNames[0], zwNames[1], zwNames[2]],
    [zwNames[0], zwNames[2], zwNames[1]],
    [zwNames[1], zwNames[0], zwNames[2]],
    [zwNames[1], zwNames[2], zwNames[0]],
    [zwNames[2], zwNames[0], zwNames[1]],
    [zwNames[2], zwNames[1], zwNames[0]],
  ]
  const canonicalOrder = [...perms[0]].sort(tree.compareVisibleName)
  for (const p of perms) {
    assert.deepEqual(
      [...p].sort(tree.compareVisibleName),
      canonicalOrder,
      'compareVisibleName must produce identical strict total order for all permutations including zero-width chars',
    )
  }

  // 12i. P2-3: createHostTreeOrderLatch snapshots collapsed hosts/dirs AND freezes child active->idle transitions
  const collapsedLatchItems = [
    mkTreeItem('h2-s1', { hostId: 2, hostName: 'beta', cwd: '/repo/beta-app', status: 'working', since: NOW - 2_000 }),
    mkTreeItem('h2-s2', { hostId: 2, hostName: 'beta', cwd: '/repo/beta-app', status: 'working', since: NOW - 8_000 }),
    mkTreeItem('h2-c1', { hostId: 2, hostName: 'beta', cwd: '/repo/beta-app', parentKey: 'h2-s1', status: 'working', since: NOW - 1_000 }),
    mkTreeItem('h2-c2', { hostId: 2, hostName: 'beta', cwd: '/repo/beta-app', parentKey: 'h2-s1', status: 'idle', since: NOW - 3_000 }),
    mkTreeItem('h1-s1', { hostId: 1, hostName: 'alpha', cwd: '/repo/alpha-app', status: 'working', since: NOW - 5_000 }),
  ]
  const collapsedLatch = tree.createHostTreeOrderLatch(collapsedLatchItems, {
    filter: 'all',
    sortMode: 'recent',
    nowMs: NOW,
    totalHosts: 2,
    collapsedHosts: new Set(['host:2']),
    collapsedDirs: new Set(['dir:2:/repo/beta-app']),
    collapsedParents: new Set(['h2-s1']),
  })
  // Now expand host:2, dir, and parent while h2-s2 gets newer timestamp AND h2-c1 turns idle!
  const mutatedAfterExpand = collapsedLatchItems.map((it) => {
    if (it.key === 'h2-s2') return { ...it, since: NOW } // newer than h2-s1!
    if (it.key === 'h2-c1') return { ...it, status: 'idle', since: NOW - 1_000 } // working -> idle!
    return it
  })
  const tExpandedLatched = tree.buildHostProjectTree(mutatedAfterExpand, {
    filter: 'all',
    sortMode: 'recent',
    nowMs: NOW,
    totalHosts: 2,
    orderLatch: collapsedLatch,
  })
  assert.deepEqual(
    tExpandedLatched.nodes
      .filter((n) => n.kind === 'session' && n.dirPath === '/repo/beta-app' && !n.isChild)
      .map((n) => n.key),
    ['h2-s1', 'h2-s2'],
    'expanding a host/dir that was collapsed when latch was created must preserve frozen order',
  )
  assert.equal(
    tExpandedLatched.nodes.some((n) => n.kind === 'child_idle_group' && n.parentKey === 'h2-s1'),
    false,
    'working child turning idle under orderLatch must NOT suddenly collapse into child_idle_group',
  )
  assert.deepEqual(
    tExpandedLatched.nodes
      .filter((n) => n.kind === 'session' && n.isChild && n.parentKey === 'h2-s1')
      .map((n) => n.key),
    ['h2-c1', 'h2-c2'],
  )

  // 12j. Discovery mode (search matching >8 sessions, e.g. all 12) returns ALL 12 without 8-row cap
  const tSearchAll12 = tree.buildHostProjectTree(twelveItems, {
    filter: 'all',
    query: 'act-',
    nowMs: NOW,
    totalHosts: 1,
  })
  assert.equal(
    tSearchAll12.nodes.filter((n) => n.kind === 'session').length,
    12,
    'search matching 12 active sessions must display all 12 without 8-row preview truncation',
  )
  assert.equal(tSearchAll12.nodes.some((n) => n.kind === 'more_sessions'), false)

  // 12k. P2-3: mergeHostTreeOrderLatch returns same reference when no new keys arrive, and
  //      incrementally records new child's first bucket so working -> idle never collapses into child_idle_group
  const baseMergeItems = [
    mkTreeItem('m-p1', { cwd: '/repo/merge', status: 'working', since: NOW - 5_000 }),
    mkTreeItem('m-c-old', { cwd: '/repo/merge', parentKey: 'm-p1', status: 'idle', since: NOW - 10_000 }),
  ]
  const mergeOpts = { filter: 'all', sortMode: 'recent', nowMs: NOW, totalHosts: 1 }
  const latch0 = tree.createHostTreeOrderLatch(baseMergeItems, mergeOpts)
  const latchNoop = tree.mergeHostTreeOrderLatch(latch0, baseMergeItems, mergeOpts)
  assert.equal(latchNoop, latch0, 'mergeHostTreeOrderLatch must return exact same reference when no new keys appear')

  const withNewWorkingChild = [
    ...baseMergeItems,
    mkTreeItem('m-c-new', { cwd: '/repo/merge', parentKey: 'm-p1', status: 'working', since: NOW - 1_000 }),
  ]
  const latchMerged = tree.mergeHostTreeOrderLatch(latch0, withNewWorkingChild, mergeOpts)
  assert.notEqual(latchMerged, latch0, 'mergeHostTreeOrderLatch must update latch when a brand-new child arrives')
  assert.equal(latchMerged.childBucketByKey.get('m-c-new'), 'active')

  // While still latched, the newly arrived child transitions working -> idle.
  const newChildNowIdle = withNewWorkingChild.map((it) =>
    it.key === 'm-c-new' ? { ...it, status: 'idle', since: NOW } : it,
  )
  const tStillVisible = tree.buildHostProjectTree(newChildNowIdle, {
    ...mergeOpts,
    orderLatch: latchMerged,
  })
  assert.equal(
    tStillVisible.nodes.some((n) => n.kind === 'child_idle_group' && n.parentKey === 'm-p1'),
    false,
    'newly arrived working child turning idle while latched must NOT suddenly collapse both children into child_idle_group',
  )
  assert.deepEqual(
    tStillVisible.nodes
      .filter((n) => n.kind === 'session' && n.isChild && n.parentKey === 'm-p1')
      .map((n) => n.key),
    ['m-c-new', 'm-c-old'],
  )
}

// ============================================================================
// 13. P1-2: Real React 19 Suspense + ErrorBoundary test for lazyRetry + LazyDialogSlot
//     Verifies: single failure calls load() ONCE (zero infinite retry), calls
//     onError ONCE, preserves host UI/draft, and a subsequent open retries cleanly.
// ============================================================================
{
  const reactUrl = new URL('../node_modules/react/index.js', import.meta.url).href
  const reactJsxUrl = new URL('../node_modules/react/jsx-runtime.js', import.meta.url).href
  const reactDomClientUrl = new URL('../node_modules/react-dom/client.js', import.meta.url).href
  const React = (await import(reactUrl)).default
  const { act, useState } = await import(reactUrl)
  const { createRoot } = await import(reactDomClientUrl)

  const lazyDialogSrc = readSrc('../src/components/lazyDialog.tsx')
  const { outputText: lazyDialogJs } = ts.transpileModule(lazyDialogSrc, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  })
  const lazyDialogPatched = lazyDialogJs
    .replace(/from\s+['"]react\/jsx-runtime['"]/g, `from '${reactJsxUrl}'`)
    .replace(/from\s+['"]react['"]/g, `from '${reactUrl}'`)
  const { lazyRetry, LazyDialogSlot } = await import(
    `data:text/javascript;base64,${Buffer.from(lazyDialogPatched).toString('base64')}`
  )

  // Minimal DOM environment for React 19 createRoot in Node
  const prevWindow = globalThis.window
  const prevDocument = globalThis.document
  const prevActEnv = globalThis.IS_REACT_ACT_ENVIRONMENT
  const prevElement = globalThis.Element
  const prevHTMLElement = globalThis.HTMLElement
  const prevNode = globalThis.Node

  class FakeNode {
    constructor(nodeType, tag = '') {
      this.nodeType = nodeType
      this.nodeName = tag.toUpperCase()
      this.tagName = tag.toUpperCase()
      this.childNodes = []
      this.parentNode = null
      this.ownerDocument = fakeDoc
      this.style = {}
      this.attributes = {}
      this._text = ''
    }
    get firstChild() { return this.childNodes[0] ?? null }
    get lastChild() { return this.childNodes[this.childNodes.length - 1] ?? null }
    get nextSibling() {
      if (!this.parentNode) return null
      const i = this.parentNode.childNodes.indexOf(this)
      return i >= 0 ? (this.parentNode.childNodes[i + 1] ?? null) : null
    }
    get textContent() {
      return this.nodeType === 3 ? this._text : this.childNodes.map((c) => c.textContent).join('')
    }
    set textContent(v) {
      const str = String(v)
      this._text = str
      if (this.nodeType === 1) {
        this.childNodes = []
        if (str) {
          const tn = fakeDoc.createTextNode(str)
          tn.parentNode = this
          this.childNodes.push(tn)
        }
      }
    }
    get nodeValue() { return this._text }
    set nodeValue(v) { this._text = String(v) }
    appendChild(c) {
      if (c.parentNode) c.parentNode.removeChild(c)
      c.parentNode = this
      this.childNodes.push(c)
      return c
    }
    insertBefore(c, ref) {
      if (!ref) return this.appendChild(c)
      if (c.parentNode) c.parentNode.removeChild(c)
      c.parentNode = this
      const i = this.childNodes.indexOf(ref)
      if (i < 0) this.childNodes.push(c)
      else this.childNodes.splice(i, 0, c)
      return c
    }
    removeChild(c) {
      const i = this.childNodes.indexOf(c)
      if (i >= 0) this.childNodes.splice(i, 1)
      c.parentNode = null
      return c
    }
    setAttribute(k, v) { this.attributes[k] = String(v) }
    removeAttribute(k) { delete this.attributes[k] }
    addEventListener() {}
    removeEventListener() {}
    dispatchEvent() { return true }
  }
  const fakeDoc = {
    nodeType: 9,
    documentElement: null,
    body: null,
    defaultView: { HTMLIFrameElement: class {} },
    createElement: (tag) => new FakeNode(1, tag),
    createElementNS: (_ns, tag) => new FakeNode(1, tag),
    createTextNode: (t) => { const n = new FakeNode(3); n._text = String(t); return n },
    createComment: (t) => { const n = new FakeNode(8); n._text = String(t); return n },
    addEventListener() {},
    removeEventListener() {},
  }
  fakeDoc.documentElement = new FakeNode(1, 'html')
  fakeDoc.body = new FakeNode(1, 'body')
  fakeDoc.documentElement.appendChild(fakeDoc.body)

  globalThis.window = globalThis
  globalThis.document = fakeDoc
  globalThis.IS_REACT_ACT_ENVIRONMENT = true
  globalThis.Element = FakeNode
  globalThis.HTMLElement = FakeNode
  globalThis.Node = FakeNode

  const prevConsoleError = console.error
  console.error = () => {}

  try {
    let loadCalls = 0
    let shouldFail = true
    const errors = []

    const TestDialog = lazyRetry(() => {
      loadCalls += 1
      if (shouldFail) {
        return Promise.reject(new Error('chunk-404'))
      }
      return Promise.resolve({
        default: function LoadedDialog() {
          return React.createElement('span', null, 'dialog-loaded-ok')
        },
      })
    })

    let setOpenExternal = null
    let currentOpen = false

    function Harness() {
      const [open, setOpen] = useState(false)
      setOpenExternal = setOpen
      currentOpen = open
      return React.createElement(
        'div',
        null,
        React.createElement('span', null, 'draft-preserved'),
        open
          ? React.createElement(
              LazyDialogSlot,
              {
                reset: TestDialog.reset,
                onError: (err) => {
                  errors.push(err)
                  setOpen(false)
                },
              },
              React.createElement(TestDialog, null),
            )
          : null,
      )
    }

    const container = fakeDoc.createElement('div')
    fakeDoc.body.appendChild(container)
    const root = createRoot(container)

    await act(async () => {
      root.render(React.createElement(Harness, null))
    })
    assert.equal(container.textContent, 'draft-preserved')

    // Attempt 1: chunk fails -> load() called ONCE (no infinite loop), onError fires ONCE, dialog closes, draft intact
    await act(async () => {
      setOpenExternal(true)
    })
    assert.equal(loadCalls, 1, 'failed chunk load must call load() exactly once without infinite Suspense retries')
    assert.equal(errors.length, 1, 'LazyChunkBoundary onError must fire exactly once')
    assert.equal(errors[0].message, 'chunk-404')
    assert.equal(currentOpen, false, 'onError must close dialog state cleanly')
    assert.equal(container.textContent, 'draft-preserved', 'main UI and unsent draft must stay mounted')

    // Attempt 2: chunk recovers -> re-opening retries cleanly because boundary invoked TestDialog.reset()
    shouldFail = false
    await act(async () => {
      setOpenExternal(true)
    })
    assert.equal(loadCalls, 2, 're-opening after error must call load() a second time')
    assert.equal(errors.length, 1, 'successful retry must not fire onError again')
    assert.equal(currentOpen, true)
    assert.equal(container.textContent, 'draft-preserveddialog-loaded-ok')

    await act(async () => {
      root.unmount()
    })
  } finally {
    console.error = prevConsoleError
    globalThis.window = prevWindow
    globalThis.document = prevDocument
    globalThis.IS_REACT_ACT_ENVIRONMENT = prevActEnv
    globalThis.Element = prevElement
    globalThis.HTMLElement = prevHTMLElement
    globalThis.Node = prevNode
  }
}

function dPathMatch(node, dirPath) {
  return node.kind === 'dir' && node.dirPath === dirPath
}

// ============================================================================
// Sidebar session icon de-greying class modifiers (has-bg-running / is-dead)
// ============================================================================
{
  const treeCompSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  assert.match(
    treeCompSrc,
    /const\s+bgInd\s*=\s*!node\.isHardAsk\s*&&\s*!node\.isRunning\s*&&\s*!node\.isOutcome\s*&&\s*node\.bgIndicator\?\.kind\s*===\s*'running'\s*\?\s*node\.bgIndicator\s*:\s*null/,
    'HostProjectTree.tsx must only show .wb-tree-bg-ind when bgIndicator.kind === running (hiding stale gray icon on idle rows)',
  )
  assert.match(
    treeCompSrc,
    /const\s+hasBgRunning\s*=\s*node\.bgIndicator\?\.kind\s*===\s*'running'\s*\|\|\s*it\.bg\s*===\s*'running'/,
    'HostProjectTree.tsx must compute hasBgRunning from node.bgIndicator.kind === running or it.bg === running',
  )
  assert.match(
    treeCompSrc,
    /const\s+isDead\s*=\s*Boolean\(it\.exited\s*\|\|\s*it\.lost\)/,
    'HostProjectTree.tsx must compute isDead from it.exited || it.lost',
  )
  assert.match(
    treeCompSrc,
    /\(hasBgRunning\s*\?\s*' has-bg-running'\s*:\s*''\)/,
    'HostProjectTree.tsx must emit has-bg-running class modifier on .wb-tree-session',
  )
  assert.match(
    treeCompSrc,
    /\(isDead\s*\?\s*' is-dead'\s*:\s*''\)/,
    'HostProjectTree.tsx must emit is-dead class modifier on .wb-tree-session',
  )
}

console.log('m4-inbox-tree: all assertions passed')
