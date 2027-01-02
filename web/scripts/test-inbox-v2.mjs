import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

function transpile(rel, replacements = {}) {
  let src = readSrc(rel)
  for (const [spec, target] of Object.entries(replacements)) {
    src = src.replaceAll(`'${spec}'`, `'${target}'`).replaceAll(`"${spec}"`, `"${target}"`)
  }
  return ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const sanitizerUrl = toDataUrl(transpile('../src/terminal/displaySanitizer.ts'))
const sanitizer = await import(sanitizerUrl)
const inboxPolicyUrl = toDataUrl(
  transpile('../src/terminal/inboxPolicy.ts', {
    './displaySanitizer': sanitizerUrl,
  }),
)
const inboxPolicy = await import(inboxPolicyUrl)
const inboxView = await import(
  toDataUrl(
    transpile('../src/terminal/inboxViewLogic.ts', {
      './inboxPolicy': inboxPolicyUrl,
    }),
  ),
)
assert.equal('computeSnoozePresets' in inboxPolicy, false, 'inboxPolicy.ts must stay slim and not re-export /inbox-view-only helpers')
assert.equal('resolveInboxShortcut' in inboxPolicy, false, 'inboxPolicy.ts must not export resolveInboxShortcut')
assert.equal(readSrc('../src/terminal/inboxPolicy.ts').includes('inboxViewLogic'), false, 'inboxPolicy.ts must never import inboxViewLogic')
const inbox = { ...inboxPolicy, ...inboxView }
const mobilePol = await import(toDataUrl(transpile('../src/terminal/mobileRoundTripPolicy.ts')))

const NOW = 1_798_812_345_000

function makeLive(overrides = {}) {
  return {
    key: 'sess-1:p1',
    hostId: 1,
    hostName: 'gpu-01',
    server: 'herdr:/run/herdr.sock:default',
    pane: 'p1',
    sessionId: 'sess-1',
    agentSession: 'ag-1',
    instanceId: '',
    sourceLabel: 'herdr:default',
    cwd: '/work/corral',
    branch: 'feat/inbox-v2',
    title: 'Implement Inbox v2',
    where: 'gpu-01 · corral',
    program: 'claude',
    mux: 'herdr',
    status: 'working',
    since: NOW - 10_000,
    createdAt: NOW - 60_000,
    mark: 'term1#7',
    round: 7,
    ...overrides,
  }
}

function makeDelivery(overrides = {}) {
  return {
    id: 101,
    host_id: 1,
    host_name: 'gpu-01',
    server: 'herdr:/run/herdr.sock:default',
    pane: 'p1',
    event_key: 'herdr:default:p1:term1#7',
    turn_mark: 'term1#7',
    agent_session: 'ag-1',
    instance_id: '',
    agent_kind: 'claude',
    source_label: 'herdr:default',
    title: 'Implement Inbox v2',
    cwd: '/work/corral',
    branch: 'feat/inbox-v2',
    summary: 'Finished migration and added tests.',
    outcome_kind: 'done',
    files_changed: 4,
    lines_added: 120,
    lines_removed: 35,
    created_at: NOW - 5_000,
    read_at: 0,
    state: 'pending',
    snoozed_until: 0,
    done_at: 0,
    version: 1,
    ...overrides,
  }
}

// ============================================================================
// 1. Strict Mutual Exclusion: asks = live blocked ONLY; rate_limit/failed/abnormal_exit -> deliveries
// ============================================================================
{
  const liveItems = [
    makeLive({ key: 's1:p-ask', pane: 'p-ask', status: 'blocked', waitKind: 'approve', now: '' }),
    makeLive({ key: 's1:p-rate', pane: 'p-rate', status: 'idle', failed: 'rate_limit' }),
    makeLive({ key: 's1:p-fail', pane: 'p-fail', status: 'idle', failed: 'server_error' }),
    makeLive({ key: 's1:p-exit', pane: 'p-exit', status: 'idle', exited: true, exitAbnormal: true }),
    makeLive({ key: 's1:p-work', pane: 'p-work', status: 'working' }),
  ]
  const deliveries = [
    makeDelivery({ id: 201, pane: 'p-rate', outcome_kind: 'rate_limit', summary: '', title: 'Rate Limited Task' }),
    makeDelivery({ id: 202, pane: 'p-fail', outcome_kind: 'failed', summary: '', title: 'Errored Task' }),
    makeDelivery({ id: 203, pane: 'p-exit', outcome_kind: 'abnormal_exit', summary: '', title: 'Crashed Task' }),
  ]

  const proj = inbox.buildInboxV2Projection(liveItems, deliveries, NOW)
  assert.equal(proj.asks.length, 1, 'ONLY live blocked belongs in asks')
  assert.equal(proj.asks[0].key, 's1:p-ask')
  assert.equal(proj.asks[0].summary, '等待批准执行命令', 'empty now/waitSummary must fall back to localized waitKind text')

  // Rate limit, failed, abnormal_exit appear strictly once in pendingDeliveries with non-empty summaries
  assert.equal(proj.pendingDeliveries.length, 3, 'rate_limit/failed/abnormal_exit must not double-count with local fallback')
  for (const d of proj.pendingDeliveries) {
    assert.ok(d.summary.length > 0, `delivery ${d.id} must have 100% non-empty summary`)
    assert.equal(d.canSnooze, true, `non-blocked delivery ${d.id} (incl. rate_limit) must allow snooze`)
  }
  assert.equal(proj.pendingTotal, 4)
  assert.equal(proj.hasUrgentAsks, true)
}

// ============================================================================
// 2. Orphan Blocked Child Promotion (never dropped!) & Parent-Child Aggregation
// ============================================================================
{
  const liveItems = [
    makeLive({ key: 's1:p-parent', pane: 'p-parent', status: 'working', title: 'Coordinator' }),
    makeLive({
      key: 's1:p-child-attached',
      pane: 'p-child-attached',
      parentKey: 's1:p-parent',
      status: 'blocked',
      waitKind: 'question',
      title: 'Attached Child',
      waitSummary: 'Which database driver should we use?',
    }),
    makeLive({
      key: 's1:p-child-orphan',
      pane: 'p-child-orphan',
      parentKey: 's1:p-gone-parent', // root parent does not exist!
      status: 'blocked',
      waitKind: 'plan',
      title: 'Orphan Worker',
    }),
  ]
  const proj = inbox.buildInboxV2Projection(liveItems, [], NOW)
  assert.equal(proj.asks.length, 2, 'must contain aggregated parent + promoted orphan child')
  const parentCard = proj.asks.find((a) => a.key === 's1:p-parent')
  const orphanCard = proj.asks.find((a) => a.key === 's1:p-child-orphan')
  assert.ok(parentCard)
  assert.equal(parentCard.isOrphanChild, false)
  assert.equal(parentCard.aggregatedChild?.key, 's1:p-child-attached')
  assert.equal(parentCard.summary, 'Which database driver should we use?')

  assert.ok(orphanCard, 'orphan blocked child MUST be promoted as standalone top-level ask')
  assert.equal(orphanCard.isOrphanChild, true)
  assert.equal(orphanCard.summary, '等待确认计划')
}

// ============================================================================
// 3. Live Same-Turn vs Historical Snapshot Detection + Nullable Diff Stats
// ============================================================================
{
  const baseDeliv = makeDelivery({
    id: 301,
    pane: 'p1',
    turn_mark: 'term1#7',
    agent_session: 'ag-1',
    files_changed: null,
    lines_added: null,
    lines_removed: null,
  })

  // Case A: exact same turn, idle -> LIVE
  const matchLive = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: 'term1#7', agentSession: 'ag-1' }),
  ])
  assert.equal(matchLive.isLive, true)
  assert.equal(matchLive.reason, 'live')

  // Case B: pane already started N+1 working -> HISTORICAL SNAPSHOT (never leak N+1!)
  const matchWorking = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'working', mark: 'term1#7', agentSession: 'ag-1' }),
  ])
  assert.equal(matchWorking.isLive, false)
  assert.equal(matchWorking.reason, 'next_turn_working')

  // Case C: turn_mark advanced to term1#8 -> HISTORICAL SNAPSHOT
  const matchNextMark = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: 'term1#8', agentSession: 'ag-1' }),
  ])
  assert.equal(matchNextMark.isLive, false)
  assert.equal(matchNextMark.reason, 'next_turn_changed')

  // Case D: agent session replaced -> HISTORICAL SNAPSHOT
  const matchSessChanged = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: 'term1#7', agentSession: 'ag-2' }),
  ])
  assert.equal(matchSessChanged.isLive, false)
  assert.equal(matchSessChanged.reason, 'session_changed')

  // Case E: exited -> HISTORICAL SNAPSHOT
  const matchExited = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'idle', exited: true }),
  ])
  assert.equal(matchExited.isLive, false)
  assert.equal(matchExited.reason, 'exited')

  // Case F: live pane is blocked -> Fail-Closed historical snapshot AND isBlockedNow === true -> canSnooze === false
  const matchBlocked = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'blocked', mark: 'term1#7', agentSession: 'ag-1' }),
  ])
  assert.equal(matchBlocked.isLive, false, 'blocked live pane must NEVER match as live same-turn delivery')
  assert.equal(matchBlocked.reason, 'next_turn_changed')
  assert.equal(matchBlocked.isBlockedNow, true)

  const projBlocked = inbox.buildInboxV2Projection(
    [makeLive({ pane: 'p1', status: 'blocked', mark: 'term1#7' })],
    [baseDeliv],
    NOW,
  )
  assert.equal(projBlocked.pendingDeliveries[0].canSnooze, false, 'delivery on currently blocked pane must not allow snooze')
  assert.equal(projBlocked.pendingDeliveries[0].liveMatch.isLive, false, 'delivery on currently blocked pane must degrade to snapshot')
  assert.equal(projBlocked.pendingDeliveries[0].linesAdded, null, 'null diff stats must stay null (never fabricated 0)')
  assert.equal(projBlocked.pendingDeliveries[0].linesRemoved, null)

  // Case G (P0-01 Fail-Closed): delivery has turn_mark, live pane has empty mark -> HISTORICAL SNAPSHOT
  const matchEmptyLiveMark = inbox.evaluateDeliveryLiveMatch(baseDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: '', agentSession: 'ag-1' }),
  ])
  assert.equal(matchEmptyLiveMark.isLive, false, 'empty live mark must Fail-Closed to historical snapshot')
  assert.equal(matchEmptyLiveMark.reason, 'next_turn_changed')

  // Case H (P0-01 Fail-Closed): delivery has empty turn_mark and live pane has empty mark
  // Only matches live if BOTH have explicit equal positive rounds; otherwise Fail-Closed snapshot
  const emptyMarkDeliv = makeDelivery({ id: 302, pane: 'p1', turn_mark: '', event_key: 'herdr:default:p1:evt', agent_session: 'ag-1' })
  const matchNoRound = inbox.evaluateDeliveryLiveMatch(emptyMarkDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: '', round: 0, agentSession: 'ag-1' }),
  ])
  assert.equal(matchNoRound.isLive, false, 'empty marks without matching positive round must Fail-Closed')

  const roundMarkDeliv = makeDelivery({ id: 303, pane: 'p1', turn_mark: '', event_key: 'herdr:default:p1:r7', agent_session: 'ag-1' })
  const matchSameRound = inbox.evaluateDeliveryLiveMatch(roundMarkDeliv, [
    makeLive({ pane: 'p1', status: 'idle', mark: '', round: 7, agentSession: 'ag-1' }),
  ])
  assert.equal(matchSameRound.isLive, true, 'matching explicit positive round when both marks empty is live')
  const matchNextRound = inbox.evaluateDeliveryLiveMatch(roundMarkDeliv, [
    makeLive({ pane: 'p1', status: 'done', mark: '', round: 8, agentSession: 'ag-1' }),
  ])
  assert.equal(matchNextRound.isLive, false, 'advanced round N+1 must Fail-Closed to historical snapshot')
}

// ============================================================================
// 4. openedItemKey Pinning (never vanishes mid-read & doesn't inflate pendingTotal)
// ============================================================================
{
  const doneElsewhere = makeDelivery({ id: 401, state: 'done', done_at: NOW - 1_000, read_at: NOW - 2_000 })
  const pendingOther = makeDelivery({ id: 402, pane: 'p2', state: 'pending', read_at: NOW - 500 })

  const projPinned = inbox.buildInboxV2Projection([], [doneElsewhere, pendingOther], NOW, {
    openedItemKey: 'deliv:401',
  })
  assert.equal(projPinned.pendingDeliveries.length, 2, 'opened remotely-completed delivery remains pinned in place')
  const pinnedItem = projPinned.pendingDeliveries.find((d) => d.id === 401)
  assert.equal(pinnedItem?.pinnedCompleted, true)
  assert.equal(projPinned.pendingDeliveryCount, 1, 'pinnedCompleted item must NOT count toward pending badge')
  assert.equal(projPinned.pendingTotal, 1)
  assert.equal(projPinned.recentDeliveries.length, 1, 'still listed in Recent')

  // Switching away unpins it cleanly
  const projUnpinned = inbox.buildInboxV2Projection([], [doneElsewhere, pendingOther], NOW, {
    openedItemKey: 'deliv:402',
  })
  assert.equal(projUnpinned.pendingDeliveries.length, 1)
  assert.equal(projUnpinned.pendingDeliveries[0].id, 402)
}

// ============================================================================
// 5. Snooze Presets (incl. quota reset + 7d clamp) & Split-Pane Width Clamp
// ============================================================================
{
  const presetsNoQuota = inbox.computeSnoozePresets(NOW)
  assert.deepEqual(
    presetsNoQuota.map((p) => p.id),
    ['30m', '2h', 'tomorrow_9am'],
  )

  const quotaIn3h = NOW + 3 * 3600_000
  const presetsWithQuota = inbox.computeSnoozePresets(NOW, { quotaResetMs: quotaIn3h })
  assert.equal(presetsWithQuota[0].id, 'quota_reset', 'future quota reset must be prepended first')
  assert.equal(presetsWithQuota[0].untilMs, quotaIn3h)

  // Quota > 7d away is clamped to 7 days max
  const quotaIn20d = NOW + 20 * 24 * 3600_000
  const presetsClamped = inbox.computeSnoozePresets(NOW, { quotaResetMs: quotaIn20d })
  assert.equal(presetsClamped[0].untilMs, NOW + inbox.MAX_DELIVERY_SNOOZE_MS)

  // Responsive split width clamp guarantees right pane >= 440px (+ 5px grip) at 860px
  assert.equal(inbox.clampInboxListWidth(500, 860), 415, 'at 860px, max list width is 415 so right pane >= 440px')
  assert.equal(inbox.clampInboxListWidth(360, 860), 360)
  assert.equal(inbox.clampInboxListWidth(200, 1280), 300, 'min width is 300px')
  assert.equal(inbox.clampInboxListWidth(700, 1440), 500, 'max width is 500px')
}

// ============================================================================
// 6. Safe Keyboard Navigation & Forbidden Key Guards
// ============================================================================
{
  const baseCtx = {
    active: true,
    modalOpen: false,
    menuOpen: false,
    inInput: false,
    inTerminal: false,
    inApprovalForm: false,
    tab: 'pending',
    selectedKind: 'delivery',
    selectedPinnedCompleted: false,
    selectedCanSnooze: true,
    canUndo: true,
  }

  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'j' }, baseCtx), { action: 'move', delta: 1 })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'ArrowDown' }, baseCtx), { action: 'move', delta: 1 })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'k' }, baseCtx), { action: 'move', delta: -1 })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'ArrowUp' }, baseCtx), { action: 'move', delta: -1 })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, baseCtx), { action: 'mark_done' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'u' }, baseCtx), { action: 'toggle_read' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'h' }, baseCtx), { action: 'open_snooze' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'o' }, baseCtx), { action: 'open_workbench' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: '/' }, baseCtx), { action: 'focus_search' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'z', metaKey: true }, baseCtx), { action: 'undo' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'z', ctrlKey: true }, baseCtx), { action: 'undo' })

  // R focuses Quick-Reply on pending non-pinned delivery and Reopens on Recent tab;
  // E/H only work on pending deliveries (not asks or pinnedCompleted)
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'r' }, baseCtx), { action: 'focus_reply' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'R' }, baseCtx), { action: 'focus_reply' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'r' }, { ...baseCtx, selectedKind: 'ask' }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'r' }, { ...baseCtx, selectedPinnedCompleted: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'r' }, { ...baseCtx, tab: 'recent' }), { action: 'reopen' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, { ...baseCtx, selectedKind: 'ask' }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, { ...baseCtx, selectedPinnedCompleted: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'h' }, { ...baseCtx, selectedKind: 'ask' }), { action: 'ignore' })

  // Forbidden keys MUST NEVER be bound
  for (const forbidden of [
    { key: 'Backspace' },
    { key: 'Enter' },
    { key: '1' },
    { key: '2' },
    { key: 'I', ctrlKey: true, shiftKey: true },
    { key: 'f', ctrlKey: true },
    { key: 'e', repeat: true },
    { key: 'e', isComposing: true },
  ]) {
    assert.deepEqual(
      inbox.resolveInboxShortcut(forbidden, baseCtx),
      { action: 'ignore' },
      `forbidden key ${JSON.stringify(forbidden)} must be ignored`,
    )
  }

  // Blocked inside inputs, terminals, approval forms, modals, and menus
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, { ...baseCtx, inInput: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'z', metaKey: true }, { ...baseCtx, inInput: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, { ...baseCtx, inTerminal: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'e' }, { ...baseCtx, inApprovalForm: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'j' }, { ...baseCtx, modalOpen: true }), { action: 'ignore' })
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'j' }, { ...baseCtx, menuOpen: true }), { action: 'ignore' })
  // Escape still allowed from search input so user can clear search
  assert.deepEqual(inbox.resolveInboxShortcut({ key: 'Escape' }, { ...baseCtx, inInput: true }), { action: 'escape' })
}

// ============================================================================
// 7. Deep-Link Compatibility Matrix & Mobile FAB Gating
// ============================================================================
{
  // Concrete session always wins -> 'none'
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/agents', search: '?s=s1&pane=p1&group=needs', isPhone: false }),
    { action: 'none' },
  )
  // alert_tag always waits for exact corrald resolution -> 'none'
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/agents', search: '?group=needs&alert_tag=tag-1', isPhone: false }),
    { action: 'none' },
  )
  // Pure summary /agents?group=needs -> desktop /inbox, phone inbox segment
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/agents', search: '?group=needs', isPhone: false }),
    { action: 'desktop_inbox', replace: true },
  )
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/agents', search: '?group=needs', isPhone: true }),
    { action: 'mobile_inbox_segment', replacePath: '/agents' },
  )
  // /inbox on phone redirects to /agents + mobile inbox segment
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/inbox', search: '', isPhone: true }),
    { action: 'mobile_inbox_segment', replacePath: '/agents' },
  )
  assert.deepEqual(
    inbox.resolveInboxDeepLink({ pathname: '/inbox', search: '', isPhone: false }),
    { action: 'none' },
  )

  // Phone '+' FAB hidden in Inbox segment, shown in Projects segment
  assert.equal(
    mobilePol.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'list', isColdStart: false, mobileView: 'inbox' }),
    false,
  )
  assert.equal(
    mobilePol.shouldShowMobileNewAgentFab({ isPhone: true, screen: 'list', isColdStart: false, mobileView: 'tree' }),
    true,
  )
  assert.equal(mobilePol.mobileAgentsViewStorageKey(42), 'corral.u42.mobileAgentsView')
}

// ============================================================================
// 8. inboxStore Concurrency Hardening (dirtyWhileLoading, chunking > 200, auth reset)
// ============================================================================
{
  let curGen = 1
  const authCbs = new Set()
  const inboxPushCbs = new Set()
  const statePushCbs = new Set()
  let pushConn = false
  const apiCalls = []
  let pendingGetResolvers = []

  globalThis.__inboxStoreTestApi = (method, path, body) => {
    apiCalls.push({ method, path, body })
    if (method === 'GET' && path.startsWith('/api/inbox/state')) {
      return new Promise((resolve) => {
        pendingGetResolvers.push(resolve)
      })
    }
    if (method === 'POST' && path === '/api/inbox/deliveries/update') {
      return Promise.resolve({
        updated: (body.items || []).map((it) => ({
          id: it.id,
          prev_state: 'pending',
          prev_snoozed_until: 0,
          prev_read_at: 0,
          version: it.expected_version + 1,
        })),
        skipped_conflict: [],
        skipped_blocked: [],
        skipped_not_found: [],
        deliveries: [],
        counts: { pending_deliveries: 0, snoozed_deliveries: 0, recent_done: (body.items || []).length },
        now: NOW,
      })
    }
    return Promise.resolve({})
  }
  globalThis.__inboxStoreTestAuth = {
    authGen: () => curGen,
    onAuthChange: (fn) => {
      authCbs.add(fn)
      return () => authCbs.delete(fn)
    },
  }
  globalThis.__inboxStoreTestPush = {
    isPushConnected: () => pushConn,
    onPushInboxStateChanged: (fn) => {
      inboxPushCbs.add(fn)
      return () => inboxPushCbs.delete(fn)
    },
    onPushStateChange: (fn) => {
      statePushCbs.add(fn)
      return () => statePushCbs.delete(fn)
    },
  }

  const reactStub = toDataUrl(
    'export function useEffect(fn) {} export function useMemo(fn) { return fn() } export function useSyncExternalStore(_s, g) { return g() }',
  )
  const apiStub = toDataUrl(
    'export const api = (...a) => globalThis.__inboxStoreTestApi(...a); export const authGen = () => globalThis.__inboxStoreTestAuth.authGen(); export const onAuthChange = (fn) => globalThis.__inboxStoreTestAuth.onAuthChange(fn);',
  )
  const agentsStub = toDataUrl('export const useWaitingCount = () => ({ n: 0, working: 0, stale: false });')
  const pushStub = toDataUrl(
    'export const isPushConnected = () => globalThis.__inboxStoreTestPush.isPushConnected(); export const onPushInboxStateChanged = (fn) => globalThis.__inboxStoreTestPush.onPushInboxStateChanged(fn); export const onPushStateChange = (fn) => globalThis.__inboxStoreTestPush.onPushStateChange(fn);',
  )
  const inboxPolUrl = toDataUrl(
    transpile('../src/terminal/inboxPolicy.ts', {
      './displaySanitizer': sanitizerUrl,
    }),
  )
  const storeUrl = toDataUrl(
    transpile('../src/terminal/inboxStore.ts', {
      react: reactStub,
      '../api': apiStub,
      './agents': agentsStub,
      './inboxPolicy': inboxPolUrl,
      './pushEvents': pushStub,
    }),
  )
  const storeBase = await import(storeUrl)
  const storeActions = await import(
    toDataUrl(
      transpile('../src/terminal/inboxStoreActions.ts', {
        '../api': apiStub,
        './inboxPolicy': inboxPolUrl,
        './inboxStore': storeUrl,
      }),
    ),
  )
  assert.equal('updateInboxDeliveries' in storeBase, false, 'inboxStore.ts must keep lazy /inbox mutations out of eager index chunk')
  const store = { ...storeBase, ...storeActions }

  // (a) dirtyWhileLoading: calling refreshInboxState() while first GET is in-flight queues a follow-up GET!
  const p1 = store.refreshInboxState()
  assert.equal(pendingGetResolvers.length, 1)
  const p2 = store.refreshInboxState() // marks dirtyWhileLoading = true
  assert.equal(p1, p2)
  assert.equal(pendingGetResolvers.length, 1, 'must not launch parallel GET while in-flight')

  pendingGetResolvers.shift()({
    states: [],
    deliveries: [makeDelivery({ id: 1 })],
    counts: { pending_deliveries: 1, snoozed_deliveries: 0, recent_done: 0 },
    now: NOW,
  })
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(pendingGetResolvers.length, 1, 'dirtyWhileLoading MUST trigger a follow-up GET automatically')
  pendingGetResolvers.shift()({
    states: [],
    deliveries: [makeDelivery({ id: 1 }), makeDelivery({ id: 2, pane: 'p2' })],
    counts: { pending_deliveries: 2, snoozed_deliveries: 0, recent_done: 0 },
    now: NOW + 100,
  })
  await p1
  assert.equal(store.useInboxStore(false).counts.pending_deliveries, 2)

  // (b) Chunking > 200 items in updateInboxDeliveries (e.g. 450 items -> 3 chunks: 200, 200, 50)
  apiCalls.length = 0
  const bigItems = Array.from({ length: 450 }, (_, idx) => ({ id: idx + 1, expected_version: 1 }))
  const chunkRes = await store.updateInboxDeliveries({ action: 'mark_done', items: bigItems })
  const postCalls = apiCalls.filter((c) => c.method === 'POST' && c.path === '/api/inbox/deliveries/update')
  assert.equal(postCalls.length, 3, '450 items must be chunked into 3 requests (200 + 200 + 50)')
  assert.deepEqual(
    postCalls.map((c) => c.body.items.length),
    [200, 200, 50],
  )
  assert.equal(chunkRes.updated.length, 450)
  assert.equal(chunkRes.updated[0].version, 2)

  // (b2) P1-09: action: 'restore' forwards exact restore_state / restore_snoozed_until / restore_read_at + atomic
  apiCalls.length = 0
  await store.updateInboxDeliveries({
    action: 'restore',
    atomic: true,
    items: [
      {
        id: 77,
        expected_version: 3,
        restore_state: 'snoozed',
        restore_snoozed_until: NOW + 1_800_000,
        restore_read_at: 0,
      },
    ],
  })
  const restoreCall = apiCalls.find((c) => c.method === 'POST' && c.path === '/api/inbox/deliveries/update')
  assert.equal(restoreCall?.body?.action, 'restore')
  assert.equal(restoreCall?.body?.atomic, true)
  assert.deepEqual(restoreCall?.body?.items?.[0], {
    id: 77,
    expected_version: 3,
    restore_state: 'snoozed',
    restore_snoozed_until: NOW + 1_800_000,
    restore_read_at: 0,
  })

  // (b3) only_outcome_done forwards cleanly
  apiCalls.length = 0
  await store.updateInboxDeliveries({
    action: 'mark_done',
    only_outcome_done: true,
    items: [{ id: 88, expected_version: 1 }],
  })
  const batchDoneCall = apiCalls.find((c) => c.method === 'POST' && c.path === '/api/inbox/deliveries/update')
  assert.equal(batchDoneCall?.body?.only_outcome_done, true)

  // (b4) P1-R2-01: atomic: true NEVER splits into 200-item chunks, and rejects > MAX_INBOX_ATOMIC_BATCH before firing any HTTP request
  apiCalls.length = 0
  const atomic220 = Array.from({ length: 220 }, (_, idx) => ({ id: idx + 1, expected_version: 1 }))
  const atomicRes = await store.updateInboxDeliveries({ action: 'mark_done', atomic: true, items: atomic220 })
  const atomicPosts = apiCalls.filter((c) => c.method === 'POST' && c.path === '/api/inbox/deliveries/update')
  assert.equal(atomicPosts.length, 1, 'atomic batch <= 256 must fire strictly 1 HTTP request (never split at 200)')
  assert.equal(atomicPosts[0].body.items.length, 220)
  assert.equal(atomicRes.updated.length, 220)

  apiCalls.length = 0
  const atomic257 = Array.from({ length: 257 }, (_, idx) => ({ id: idx + 1, expected_version: 1 }))
  await assert.rejects(
    () => store.updateInboxDeliveries({ action: 'mark_done', atomic: true, items: atomic257 }),
    /max batch size/,
    'atomic batch > MAX_INBOX_ATOMIC_BATCH (256) must throw before issuing any HTTP request',
  )
  assert.equal(apiCalls.length, 0, 'rejected oversized atomic batch must issue 0 HTTP calls')

  // (c) Account switch clears store cleanly
  curGen++
  for (const fn of authCbs) fn()
  assert.equal(store.useInboxStore(false).deliveries.length, 0)
  assert.equal(store.useInboxStore(false).counts.pending_deliveries, 0)
}

// ============================================================================
// 9. Static Architectural Isolation & Wiring Checks
// ============================================================================
{
  const detailSrc = readSrc('../src/terminal/InboxDetailPane.tsx')
  const wsSrc = readSrc('../src/terminal/InboxWorkspaceView.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const apiSrc = readSrc('../src/api.ts')
  const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
  const wbSrc = readSrc('../src/workbench.tsx')
  const paletteSrc = readSrc('../src/palette.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')
  const termCss = readSrc('../src/styles/terminal.css')

  // CSS Containing Block Guard: .convo uses `position: absolute; inset: 0; z-index: 5`,
  // so Inbox detail containers MUST establish containing blocks AND constrain `.inbox-detail-live-body > .convo`.
  for (const sel of ['.inbox-ws-detail', '.inbox-detail', '.inbox-detail-body', '.inbox-detail-live-body']) {
    const escaped = sel.replace('.', '\\.')
    assert.match(
      termCss,
      new RegExp(`${escaped}\\s*\\{[^}]*position:\\s*relative;`),
      `${sel} must establish position: relative containing block`,
    )
  }
  assert.match(
    termCss,
    /\.inbox-detail-live-body\s*>\s*\.convo\s*\{[^}]*position:\s*relative;[^}]*inset:\s*auto;[^}]*z-index:\s*1;/,
    '.inbox-detail-live-body > .convo must override absolute inset: 0 so it never covers .inbox-ws-list or .inbox-detail-head',
  )
  // Narrow-screen visual polish guards: back button never mixes .icon-btn (no vertical single-char stack)
  assert.equal(
    detailSrc.includes('icon-btn inbox-detail-back'),
    false,
    'InboxDetailPane .inbox-detail-back must not mix .icon-btn fixed square width',
  )
  assert.match(
    detailSrc,
    /className="btn btn-sm btn-ghost inbox-detail-back"/,
    'InboxDetailPane .inbox-detail-back must use btn btn-sm btn-ghost',
  )
  assert.match(
    termCss,
    /\.inbox-detail-back\s*\{[^}]*flex-shrink:\s*0;[^}]*white-space:\s*nowrap;/,
    '.inbox-detail-back must enforce flex-shrink: 0 and white-space: nowrap',
  )
  assert.match(
    termCss,
    /\.inbox-ws-search-input\s*\{[^}]*text-overflow:\s*ellipsis;/,
    '.inbox-ws-search-input must declare text-overflow: ellipsis',
  )
  assert.match(
    termCss,
    /\.md-table\s+th:not\(:first-child\),\s*\.md-table\s+td:not\(:first-child\)\s*\{[^}]*min-width:\s*8em;/,
    '.md-table non-first cells must declare min-width: 8em so trailing columns never collapse into tall ribbons',
  )
  assert.match(
    termCss,
    /\.md-table\s+td\s*\{[^}]*overflow-wrap:\s*break-word;/,
    '.md-table td must declare overflow-wrap: break-word',
  )
  assert.match(
    termCss,
    /\.md-table\s+td\s+code\s*\{[^}]*overflow-wrap:\s*anywhere;/,
    '.md-table td code must declare overflow-wrap: anywhere to constrain table min-content width',
  )

  // Inbox v3 Streamlined UI removal guards: no multi-turn pills/subturns, no turn switcher, no filter select, no mobile chips
  assert.equal(wsSrc.includes('inbox-card-turns-bar'), false, 'must remove .inbox-card-turns-bar (> N turns pill)')
  assert.equal(wsSrc.includes('inbox-subturns'), false, 'must remove .inbox-subturns')
  assert.equal(wsSrc.includes('expandedGroups'), false, 'must remove expandedGroups state')
  assert.equal(wsSrc.includes('inbox-ws-filter-wrap'), false, 'must remove .inbox-ws-filter-wrap select')
  assert.equal(wsSrc.includes('inbox-mobile-chips'), false, 'must remove .inbox-mobile-chips')
  assert.equal(detailSrc.includes('inbox-detail-turns'), false, 'must remove .inbox-detail-turns switcher')
  assert.equal(termCss.includes('.inbox-detail-turns'), false, 'must remove .inbox-detail-turns CSS')
  assert.equal(termCss.includes('.inbox-card-turns-bar'), false, 'must remove .inbox-card-turns-bar CSS')
  assert.equal(termCss.includes('.inbox-ws-filter'), false, 'must remove .inbox-ws-filter CSS')
  assert.equal(termCss.includes('.inbox-mobile-chips'), false, 'must remove .inbox-mobile-chips CSS')

  // Unified header on both desktop & phone, conditional section headers, labeled snooze, empty summary omission
  assert.doesNotMatch(wsSrc, /\{!isPhone && \(\s*<div className="inbox-ws-head">/, '.inbox-ws-head must render on both desktop and phone')
  assert.match(wsSrc, /const showSectionHeaders = filteredAsks\.length > 0 && filteredPendingDeliveries\.length > 0/, 'section headers must only render when both asks and deliveries are non-empty')
  assert.match(wsSrc, /t\('inbox\.section\.deliveriesPlain'\)/, 'deliveries section header must use plain label without count')
  assert.match(wsSrc, /\{item\.summary && <span className="inbox-card-summary">\{item\.summary\}<\/span>\}/, 'card must omit .inbox-card-summary when summary is empty')
  assert.match(wsSrc, /formatInboxCardSourceLabel\(item\.sourceLabel\)/, 'card must clean sourceLabel via formatInboxCardSourceLabel')
  assert.match(detailSrc, /className="btn btn-sm btn-ghost inbox-detail-snooze-btn"/, 'desktop snooze must be a labeled ghost button')
  assert.match(detailSrc, /inbox-detail-snooze-label/, 'desktop snooze label must support narrow container hiding')
  assert.match(termCss, /@container inbox-detail-head \(max-width:\s*519\.98px\)/, 'snooze label must hide via container query below 520px')

  // Orphan model label removal + Smart Reading Scroll Anchor + Inline Quick-Reply Composer
  assert.match(convoSrc, /hideRunsFooter\?: boolean/, 'ConversationView must accept hideRunsFooter prop')
  assert.match(convoSrc, /initialAnchor\?: 'bottom' \| 'latest-answer'/, 'ConversationView must accept initialAnchor prop')
  assert.match(convoSrc, /\(!head && hideRunsFooter\)\s*\?\s*null/, 'hideRunsFooter must suppress runsAt(false)')
  assert.match(convoSrc, /applyLatestAnswerAnchor/, 'ConversationView must implement latest-answer smart scroll anchor')
  assert.match(detailSrc, /hideRunsFooter=\{true\}/, 'InboxDetailLiveBody must pass hideRunsFooter={true}')
  assert.match(detailSrc, /initialAnchor=\{isAsk \? 'bottom' : 'latest-answer'\}/, 'InboxDetailLiveBody must pass initialAnchor={isAsk ? "bottom" : "latest-answer"}')
  assert.match(termCss, /\.inbox-detail-live-body \.convo-runs[\s\S]*?display:\s*none;/, 'terminal.css must hide .convo-runs inside InboxDetailLiveBody')
  assert.match(detailSrc, /data-inbox-quick-reply="true"/, 'InboxDetailPane must render Quick-Reply textarea with data-inbox-quick-reply="true"')
  assert.match(detailSrc, /postConversationSend\(\{/, 'InboxDetailPane Quick-Reply must reuse postConversationSend')
  assert.match(detailSrc, /prepareConversationSendText\(\{/, 'InboxDetailPane Quick-Reply must reuse prepareConversationSendText')
  assert.match(detailSrc, /CONVO_NO_SESSION/, 'InboxDetailPane Quick-Reply must pass requireInitialSession via CONVO_NO_SESSION')
  assert.match(detailSrc, /classifyConversationSendError\(/, 'InboxDetailPane Quick-Reply must classify send errors')
  assert.match(detailSrc, /durationMs:\s*6000/, 'Quick-Reply sent toast must stay visible for 6000ms with View chat action')
  assert.match(detailSrc, /className="inbox-detail-mobile-reply"/, 'Mobile Quick-Reply must use dedicated .inbox-detail-mobile-reply bar')
  assert.doesNotMatch(termCss, /html\.kb-open\s+\.inbox-detail-mobile-reply\s*\{[^}]*display:\s*none/, 'html.kb-open must NEVER hide active mobile Quick-Reply bar')
  assert.doesNotMatch(detailSrc, /inbox\.mobile\.workbenchShort/, 'Mobile bottom bar must use Open chat only when Reply is absent (<=3 buttons in bottom bar)')
  assert.match(detailSrc, /\{canQuickReply \? \([\s\S]*?inbox\.action\.reply[\s\S]*?\) : \(liveBinding \|\| isAsk\) \? \([\s\S]*?inbox\.openInWorkbench/, 'Mobile bottom bar must show Reply when canQuickReply or Open chat when !canQuickReply && (liveBinding || isAsk)')

  // P0 Isolation & P0-01 double-lock: InboxDetailPane must NEVER mount AgentChat, Composer, or delivery approval cards
  assert.equal(detailSrc.includes('<AgentChat'), false, 'InboxDetailPane must NEVER mount <AgentChat>')
  assert.equal(detailSrc.includes('ComposerActionBtn'), false, 'InboxDetailPane must NEVER mount Composer')
  assert.match(detailSrc, /readOnly=\{true\}/, 'InboxDetailPane live view must pass readOnly={true}')
  assert.match(detailSrc, /data-inbox-detail-mode="snapshot"/, 'InboxDetailPane must render historical snapshot mode')
  assert.match(detailSrc, /awaitingApproval=\{isAsk &&/, 'Approval stack must be strictly gated on isAsk')
  assert.match(detailSrc, /const waits = isAsk &&/, 'waits must be strictly gated on isAsk')
  assert.match(detailSrc, /renderSubAsk=\{isAsk \? renderSubAsk : undefined\}/, 'renderSubAsk must be strictly gated on isAsk')
  // P1-11 & P1-R2-04: auto mark_read keyed by selectSeq + item.id (never version),
  // requires visible focused window, and respects suppressAutoRead on Undo restore
  assert.match(detailSrc, /autoReadCycleRef/, 'InboxDetailPane must track auto mark_read per selection cycle')
  assert.match(detailSrc, /const cycleKey = `\$\{selectSeq\}:\$\{item\.id\}`/, 'autoReadCycleRef must key on selectSeq + item.id')
  assert.match(detailSrc, /document\.hidden/, 'auto mark_read must require visible tab (!document.hidden)')
  assert.match(
    detailSrc,
    /autoReadCycleRef\.current = cycleKey[\s\S]*?if \(suppressAutoRead\) return/,
    'P1-R2-04: suppressAutoRead must record cycleKey and skip mark_read for restored unread delivery',
  )

  // P0-01: HerdrAgent.turn_mark wired through AgentsChat -> inboxInputs
  assert.match(apiSrc, /turn_mark\?: string/, 'HerdrAgent must declare turn_mark?: string')
  assert.match(agentsChatSrc, /mark: e\?\.row\?\.a\.turn_mark \?\? ''/, 'AgentsChat inboxInputs must forward real turn_mark')
  // B1: Lazy-load InboxWorkspaceView to keep index-*.js Brotli savings > 180 KiB
  assert.match(agentsChatSrc, /const LazyInboxWorkspaceView = lazyRetry\(/, 'AgentsChat must lazy-load InboxWorkspaceView')
  // P1-07, P1-08 & P1-R2-06: workbench isolation guards
  assert.match(agentsChatSrc, /if \(!activeNowRef\.current\) return/, 'doneVisit cleanup must skip seenIfNone when workbench is inactive')
  assert.match(agentsChatSrc, /if \(!active\) \{[\s\S]*?autoSendRetryTimerRef/, 'auto-send retry must pause while workbench is inactive')
  assert.match(
    agentsChatSrc,
    /const deferredCloseTabsRef = useRef<Set<string>>\(new Set\(\)\)/,
    'P1-R2-06: AgentsChat must declare deferredCloseTabsRef for draft tab closures while on /inbox',
  )
  assert.match(
    agentsChatSrc,
    /if \(!workbenchActiveRef\.current\) \{\s*deferredCloseTabsRef\.current\.add\(tabIdToClose\)/,
    'P1-R2-06: NewAgentDraftPane onDone must defer closeTabs when workbenchActiveRef.current is false',
  )
  assert.match(
    agentsChatSrc,
    /if \(matched\.length > 0\) \{\s*(?:\/\/[^\n]*\n\s*)*if \(!workbenchActiveRef\.current\) return/,
    'P1-R2-06: arriving effect must defer hidden workbench tab/draft migration while on /inbox',
  )
  assert.match(
    agentsChatSrc,
    /\}, \[arriving, entries, workbenchActive\]\)/,
    'P1-R2-06: arriving effect must re-run when workbenchActive becomes true',
  )

  // InboxWorkspaceView removes Running Shelf / Pause / Play icons completely & wires P1-09/P1-10/P1-R2-04
  assert.equal(wsSrc.includes('running_shelf'), false, 'InboxWorkspaceView must not have running_shelf')
  assert.equal(/\bPause\b|\bPlay\b/.test(wsSrc), false, 'InboxWorkspaceView must not import/use Pause or Play icons')
  assert.match(wsSrc, /INBOX_UNDO_TTL_MS/, 'InboxWorkspaceView must wire 5s Undo Toast')
  assert.match(wsSrc, /action: 'restore'/, 'Undo must call action: restore')
  assert.match(wsSrc, /restore_state: e\.prev_state/, 'Undo restore must pass prev_state')
  assert.match(wsSrc, /res\.updated\.length === 0/, 'Undo must detect conflict / empty updated list')
  assert.match(wsSrc, /if \(item\.pinnedCompleted \|\| item\.state === 'done'\) return/, 'pinnedCompleted items must not re-fire mark_done')
  assert.match(wsSrc, /mark: item\.turnMark \|\| item\.mark/, 'transient local dismiss must forward exact turnMark')
  assert.match(
    wsSrc,
    /prevOpenedItemKey: string \| null/,
    'P1-R2-04: ActiveUndoBatch must record prevOpenedItemKey before mutating selection',
  )
  assert.match(
    wsSrc,
    /const unreadRestoreIds = batch\.entries\.filter\(\(e\) => e\.prev_read_at === 0\)\.map\(\(e\) => e\.id\)/,
    'P1-R2-04: executeUndo must pre-register unread restored delivery IDs before awaiting restore',
  )
  assert.match(
    wsSrc,
    /if \(suppressAutoReadIdsRef\.current\.has\(item\.id\)\) return/,
    'P1-R2-04: handleAutoMarkRead must skip suppressed unread restored delivery IDs',
  )
  assert.match(
    wsSrc,
    /if \(prevKey && prevKey !== restoredKey\)/,
    'P1-R2-04: executeUndo must preserve prior selected card instead of stealing focus to restored card',
  )

  // AgentsChat removes prefs.sidebarView reads/writes & isolates workbenchActive
  assert.equal(agentsChatSrc.includes('prefs.sidebarView'), false, 'AgentsChat must stop reading prefs.sidebarView')
  assert.equal(agentsChatSrc.includes("sidebarView: 'inbox'"), false, 'AgentsChat must stop writing prefs.sidebarView')
  assert.equal(paletteSrc.includes('sidebarView'), false, 'palette.tsx must stop reading/writing prefs.sidebarView')
  assert.match(agentsChatSrc, /const workbenchActive =/, 'AgentsChat must explicitly separate workbenchActive')
  assert.match(agentsChatSrc, /const inboxActive =/, 'AgentsChat must explicitly separate inboxActive')
  assert.match(agentsChatSrc, /active=\{workbenchActive\}/, 'AgentChat instances must receive active={workbenchActive}')
  assert.match(agentsChatSrc, /is-surface-hidden/, 'Desktop workbench layout must stay mounted (hidden) when surface === inbox')

  // TerminalTabs handles INBOX constant without treating it as terminal ID
  assert.match(tabsSrc, /export const INBOX = 'inbox'/, 'TerminalTabs must export INBOX constant')
  assert.match(tabsSrc, /surface=\{inbox \? 'inbox' : 'workbench'\}/, 'TerminalTabs must pass surface to AgentsChat')

  // Rail has inbox icon & unique badge via useGlobalInboxBadge
  assert.match(wbSrc, /useGlobalInboxBadge\(/, 'workbench.tsx must use useGlobalInboxBadge')
  assert.match(wbSrc, /key: 'inbox', href: '\/inbox'/, 'Rail must include /inbox entry')
  assert.match(wbSrc, /i\.key === 'inbox' && n > 0/, 'Desktop Rail numeric badge must live uniquely on inbox')

  // Bilingual i18n parity check for Inbox keys
  for (const key of [
    'nav.inbox',
    'nav.inboxPendingN',
    'palette.toInbox',
    'wb.openInbox',
    'wb.openInboxN',
    'inbox.tab.pending',
    'inbox.tab.recent',
    'inbox.section.asks',
    'inbox.section.deliveriesPlain',
    'inbox.markAllDone',
    'inbox.markAllDoneTip',
    'inbox.markAllResultsDone',
    'inbox.action.markDone',
    'inbox.action.snoozeShort',
    'inbox.action.reply',
    'inbox.action.viewChat',
    'inbox.action.undo',
    'inbox.snooze.quotaReset',
    'inbox.snoozedBar',
    'inbox.snapshot.nextTurnNote',
    'inbox.snapshot.endedNote',
    'inbox.waitFallback.approve',
    'inbox.outcomeFallback.rateLimit',
    'inbox.recentRetentionHint',
    'inbox.statusShortcutHint',
    'inbox.returnToInbox',
    'inbox.returnToInboxRemaining',
    'inbox.returnToInboxShort',
    'inbox.returnToInboxShortN',
    'inbox.doneAndNext',
    'inbox.doneAndNextShort',
    'inbox.nextPending',
    'inbox.nextPendingShort',
    'inbox.quickReply.aria',
    'inbox.quickReply.placeholder',
    'inbox.quickReply.placeholderMobile',
    'inbox.quickReply.runningPlaceholder',
    'inbox.quickReply.connectingPlaceholder',
    'inbox.quickReply.sessionMismatchPlaceholder',
    'inbox.quickReply.send',
    'inbox.quickReply.cancel',
    'inbox.quickReply.sentToast',
    'inbox.syncingTitle',
    'inbox.syncErrorTitle',
  ]) {
    const count = (i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []).length
    assert.equal(count, 2, `i18n key ${key} must exist in both zh-CN and en (found ${count})`)
  }
  assert.match(i18nSrc, /'inbox\.statusShortcutHint': 'J\/K 切换 · E 已处理 · R 回复 · H 稍后 · O 打开会话 · \/ 搜索'/)
  assert.match(i18nSrc, /'inbox\.statusShortcutHint': 'J\/K move · E done · R reply · H snooze · O open chat · \/ search'/)
  assert.match(i18nSrc, /'inbox\.openInWorkbench': '打开会话'/)
  assert.match(i18nSrc, /'inbox\.openInWorkbench': 'Open chat'/)
}

// ============================================================================
// 10. sanitizeAgentDisplayTitle: shell launch command cleaning & cwd fallback
// ============================================================================
{
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle(
      'cd /home/alice/shared/Projects/AI/Corral-wb && exec ag',
      '/home/alice/shared/Projects/AI/Corral-wb',
    ),
    'Corral-wb',
    'cd ... && exec ag must fall back to project directory basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle(
      "cd '/work/my-app' ; env FOO=1 BAR=2 exec claude --resume",
      '/work/my-app/',
    ),
    'my-app',
    'cd ... ; env ... exec claude must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('env FOO=1 exec claude --resume', '/work/demo-repo'),
    'demo-repo',
    'env FOO=1 exec claude must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('exec agy --model fast', '/work/demo-repo'),
    'demo-repo',
    'exec agy must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('/bin/zsh', '/work/demo-repo'),
    'demo-repo',
    'bare /bin/zsh must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('-bash', '/work/demo-repo'),
    'demo-repo',
    'bare -bash must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('/bin/bash -lc "codex run"', '/Users/alice/service-api'),
    'service-api',
    'bash -lc must fall back to project basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('sh -c "claude"', '/home/alice'),
    '',
    '/home/<user> is excluded so launch command never leaks',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('cd /tmp && exec ag', '~'),
    '',
    '~ is excluded so launch command never leaks',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('  ', '/Users/alice/corral-ui/'),
    'corral-ui',
    'blank title falls back to valid cwd basename',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('Fix OAuth token refresh', '/work/Corral-wb'),
    'Fix OAuth token refresh',
    'normal task title must not be altered',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('Run cd test suite', '/work/Corral-wb'),
    'Run cd test suite',
    'normal title containing "cd" must not be misclassified',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('exec code review', '/work/Corral-wb'),
    'exec code review',
    'P2-2: "exec code review" must NOT be misclassified as a launch command',
  )
  assert.equal(
    sanitizer.sanitizeAgentDisplayTitle('exec device diagnostics', '/work/Corral-wb'),
    'exec device diagnostics',
    'P2-2: "exec device diagnostics" must NOT be misclassified as a launch command',
  )

  // Verify buildInboxV2Projection cleans dirty DB delivery & live ask titles,
  // and prefers live semantic title over cwd basename when delivery title is empty/dirty.
  const projDirty = inbox.buildInboxV2Projection(
    [
      makeLive({
        key: 's1:p-dirty-ask',
        pane: 'p-dirty-ask',
        status: 'blocked',
        waitKind: 'approve',
        title: 'cd /home/alice/shared/Projects/AI/Corral-wb && exec ag',
        cwd: '/home/alice/shared/Projects/AI/Corral-wb',
      }),
      makeLive({
        key: 's1:p-live-title',
        pane: 'p-live-title',
        status: 'idle',
        title: 'Refactor auth middleware',
        cwd: '/home/alice/shared/Projects/AI/Corral-wb',
      }),
    ],
    [
      makeDelivery({
        id: 501,
        pane: 'p-dirty-deliv',
        title: 'cd /home/alice/shared/Projects/AI/Corral-wb && exec ag',
        cwd: '/home/alice/shared/Projects/AI/Corral-wb',
      }),
      makeDelivery({
        id: 502,
        pane: 'p-live-title',
        title: '',
        cwd: '/home/alice/shared/Projects/AI/Corral-wb',
      }),
    ],
    NOW,
  )
  assert.equal(projDirty.asks[0].title, 'Corral-wb')
  assert.equal(projDirty.pendingDeliveries.find((d) => d.id === 501)?.title, 'Corral-wb')
  assert.equal(
    projDirty.pendingDeliveries.find((d) => d.id === 502)?.title,
    'Refactor auth middleware',
    'P2-3: live semantic title must take precedence over cwd basename when delivery title is blank',
  )
}

// ============================================================================
// 11. Abnormal outcomes prioritized ahead of normal 'done' in pendingDeliveries
// ============================================================================
{
  const deliveries = [
    makeDelivery({ id: 601, pane: 'p-done-new', outcome_kind: 'done', created_at: NOW - 1_000 }),
    makeDelivery({ id: 602, pane: 'p-fail-old', outcome_kind: 'failed', created_at: NOW - 20_000 }),
    makeDelivery({ id: 603, pane: 'p-rl-mid', outcome_kind: 'rate_limit', created_at: NOW - 10_000 }),
    makeDelivery({ id: 604, pane: 'p-exit-older', outcome_kind: 'abnormal_exit', created_at: NOW - 30_000 }),
    makeDelivery({ id: 605, pane: 'p-done-old', outcome_kind: 'done', created_at: NOW - 5_000 }),
  ]
  const proj = inbox.buildInboxV2Projection([], deliveries, NOW)
  assert.deepEqual(
    proj.pendingDeliveries.map((d) => d.id),
    [603, 602, 604, 601, 605],
    'abnormal outcomes (rate_limit/failed/abnormal_exit) must sort before done, newest first within each tier',
  )
}

// ============================================================================
// 12. 1-Conversation-1-Card Deduplication, abnormal_exit Distinction & Selection Preservation
// ============================================================================
{
  const deliveries = [
    makeDelivery({ id: 701, pane: 'p1', agent_session: 'ag-1', created_at: NOW - 1_000, outcome_kind: 'done', summary: 'Latest turn reply' }),
    makeDelivery({ id: 702, pane: 'p1', agent_session: 'ag-1', created_at: NOW - 10_000, outcome_kind: 'failed', summary: 'Older failed turn' }),
    makeDelivery({ id: 703, pane: 'p1', agent_session: 'ag-1', created_at: NOW - 20_000, outcome_kind: 'done', summary: 'Oldest turn' }),
    // Same pane + same session, but abnormal_exit MUST stay distinct!
    makeDelivery({ id: 709, pane: 'p1', agent_session: 'ag-1', event_key: 'exit:p1:1', created_at: NOW - 15_000, outcome_kind: 'abnormal_exit', summary: '' }),
    // Different session on same pane stays distinct
    makeDelivery({ id: 704, pane: 'p1', agent_session: 'ag-2', created_at: NOW - 500, outcome_kind: 'done', summary: '' }),
    // Empty identities stay separate
    makeDelivery({ id: 705, pane: '', agent_session: '', instance_id: '', created_at: NOW - 3_000, outcome_kind: 'done' }),
    makeDelivery({ id: 706, pane: '', agent_session: '', instance_id: '', created_at: NOW - 4_000, outcome_kind: 'done' }),
    // Older snoozed delivery for same conversation p1/ag-1 is excluded when active pending exists,
    // while two snoozed deliveries for p3/ag-3 collapse to the newest snoozed card!
    makeDelivery({ id: 707, pane: 'p1', agent_session: 'ag-1', state: 'snoozed', snoozed_until: NOW + 3_600_000, created_at: NOW - 30_000 }),
    makeDelivery({ id: 708, pane: 'p3', agent_session: 'ag-3', state: 'snoozed', snoozed_until: NOW + 3_600_000, created_at: NOW - 5_000 }),
    makeDelivery({ id: 710, pane: 'p3', agent_session: 'ag-3', state: 'snoozed', snoozed_until: NOW + 7_200_000, created_at: NOW - 25_000 }),
  ]
  const proj = inbox.buildInboxV2Projection([], deliveries, NOW)

  // p1/ag-1 collapses to 701 only; 709 (abnormal_exit) stays distinct; 704 (ag-2), 705, 706 stay distinct -> 5 pending deliveries
  assert.deepEqual(
    proj.pendingDeliveries.map((d) => d.id),
    [709, 704, 701, 705, 706],
    '1-conversation-1-card must keep newest turn per logical conversation while keeping abnormal_exit & distinct sessions separate',
  )
  assert.equal(proj.pendingDeliveryCount, 5)
  assert.equal(proj.pendingTotal, 5)

  // Empty summary for normal done is omitted (''), while abnormal_exit retains factual fallback summary!
  assert.equal(proj.pendingDeliveries.find((d) => d.id === 704)?.summary, '', 'normal done with empty raw summary must omit placeholder summary on card')
  assert.ok((proj.pendingDeliveries.find((d) => d.id === 709)?.summary ?? '').length > 0, 'abnormal_exit must retain factual fallback summary')

  // Snoozed deduplication: 707 excluded because p1/ag-1 is pending; p3/ag-3 collapses to newest 708
  assert.deepEqual(
    proj.snoozedDeliveries.map((d) => d.id),
    [708],
    'snoozedDeliveries must dedupe per conversation and exclude conversations already pending',
  )

  // Selection preservation across superseding: deliv:702 replaced by deliv:701 of same conversation
  const conv702 = inbox.inboxDeliveryConversationKey({
    itemKey: 'deliv:702',
    hostId: 1,
    server: 'herdr:/run/herdr.sock:default',
    pane: 'p1',
    agentSession: 'ag-1',
    instanceId: '',
    outcomeKind: 'done',
    eventKey: 'evt-702',
    pinnedCompleted: false,
  })
  const convMap = new Map(proj.pendingDeliveries.map((d) => [d.itemKey, inbox.inboxDeliveryConversationKey(d)]))
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:702',
      navigableKeys: proj.pendingDeliveries.map((d) => d.itemKey),
      isSplitLayout: true,
      openedConversationKey: conv702,
      navigableConversationKeys: convMap,
    }),
    { nextKey: 'deliv:701', closeDrill: false },
    'selection must stay on the same logical conversation when delivery ID is superseded',
  )
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:702',
      navigableKeys: proj.pendingDeliveries.map((d) => d.itemKey),
      isSplitLayout: false,
      openedConversationKey: conv702,
      navigableConversationKeys: convMap,
    }),
    { nextKey: 'deliv:701', closeDrill: false },
    'mobile/single-column drill must NOT close when delivery ID is superseded for same conversation',
  )
}

// ============================================================================
// 12b. Auto-Slug Title Cleanup & Card SourceLabel Formatting
// ============================================================================
{
  assert.equal(sanitizer.isAutoWorkspaceSlugTitle('ai-zkipf', '/home/alice/Projects/AI'), true)
  assert.equal(sanitizer.isAutoWorkspaceSlugTitle('corral-wbdrs', '/home/alice/Corral'), true)
  assert.equal(sanitizer.isAutoWorkspaceSlugTitle('api-fixes', '/home/alice/api'), false, 'common 5-letter dev word "fixes" must be preserved')
  assert.equal(sanitizer.isAutoWorkspaceSlugTitle('web-tests', '/home/alice/web'), false, 'common 5-letter dev word "tests" must be preserved')
  assert.equal(sanitizer.isAutoWorkspaceSlugTitle('ai-build', '/home/alice/AI'), false, 'common 5-letter dev word "build" must be preserved')
  assert.equal(sanitizer.sanitizeAgentDisplayTitle('ai-zkipf', '/home/alice/Projects/AI'), 'AI')
  assert.equal(sanitizer.sanitizeAgentDisplayTitle('corral-wbdrs', '/home/alice/Corral'), 'Corral')
  assert.equal(sanitizer.sanitizeAgentDisplayTitle('api-fixes', '/home/alice/api'), 'api-fixes')

  const projSlug = inbox.buildInboxV2Projection(
    [],
    [
      makeDelivery({ id: 801, pane: 'p-slug1', title: 'ai-zkipf', cwd: '/home/alice/Projects/AI', summary: '' }),
      makeDelivery({ id: 802, pane: 'p-slug2', title: 'corral-wbdrs', cwd: '/home/alice/Corral', summary: '' }),
      makeDelivery({ id: 803, pane: 'p-slug3', title: 'api-fixes', cwd: '/home/alice/api', summary: '' }),
    ],
    NOW,
  )
  assert.equal(projSlug.pendingDeliveries.find((d) => d.id === 801)?.title, 'AI')
  assert.equal(projSlug.pendingDeliveries.find((d) => d.id === 802)?.title, 'Corral')
  assert.equal(projSlug.pendingDeliveries.find((d) => d.id === 803)?.title, 'api-fixes')

  assert.equal(inbox.formatInboxCardSourceLabel('herdr:default'), '', 'herdr:default must be hidden on cards')
  assert.equal(inbox.formatInboxCardSourceLabel('herdr:corral-dev-3'), 'corral-dev-3', 'herdr: prefix must be stripped on cards')
  assert.equal(inbox.formatInboxCardSourceLabel('tmux:work'), 'tmux:work', 'non-herdr labels must remain intact')
  assert.equal(inbox.formatInboxCardSourceLabel(''), '')

  // Quick-Reply draft persistence wiring, send payload construction, session-mismatch guard,
  // itemKey-scoped liveSendState (no child-before-parent race), and latest-turn-scoped anchor
  const wsSrc2 = readSrc('../src/terminal/InboxWorkspaceView.tsx')
  const detailSrc2 = readSrc('../src/terminal/InboxDetailPane.tsx')
  const convoSrc2 = readSrc('../src/terminal/Conversation.tsx')
  const sendSrc2 = readSrc('../src/terminal/conversationSend.ts')
  assert.match(wsSrc2, /const \[quickReplyDrafts, setQuickReplyDrafts\] = useState<ReadonlyMap<string, string>>/, 'InboxWorkspaceView must persist per-conversation Quick-Reply drafts across J/K switches')
  assert.match(wsSrc2, /handleQuickReplyDraftChange/, 'InboxWorkspaceView must expose draft change handler keyed by logical conversation')
  assert.match(detailSrc2, /const requireInitialSession = liveBind\.session === CONVO_NO_SESSION \|\| !liveBind\.session/, 'Quick-Reply must compute requireInitialSession from CONVO_NO_SESSION')
  assert.match(detailSrc2, /openChatAfter[\s\S]*?onOpenInWorkbench\(item\)/, 'Cmd/Ctrl+Enter must open chat on 200 OK')
  assert.match(detailSrc2, /onQuickReplySent\?\.\(item\)/, 'Enter/Send must advance inbox selection via onQuickReplySent on 200 OK')
  assert.match(sendSrc2, /\.\.\.\(requireInitialSession \? \{ require_initial_session: true \} : \{\}\)/, 'buildConversationSendBody must include require_initial_session when true')

  // P1 #2 & R2-P1 #2: isInboxQuickReplySessionMismatch unit tests (incl. liveRowSession) & InboxDetailPane wiring
  assert.equal(inbox.isInboxQuickReplySessionMismatch('sess-a', 'sess-b'), true, 'different non-empty sessions must report mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch(' sess-a ', 'sess-a'), false, 'equal trimmed sessions must match')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('', 'sess-b'), false, 'empty delivery session without liveRowSession must not falsely mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('', 'sess-B', 'sess-A'), true, 'R2-P1 #2: empty delivery session with liveRowSession !== bindSession must report mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('sess-A', '', 'sess-B'), true, 'R2-P1 #2: delivery session !== liveRowSession must report mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('', 'sess-A', 'sess-A'), false, 'matching liveRowSession and bindSession must not mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('', 'sess-B', '__none__'), false, '__none__ liveRowSession sentinel must not falsely mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('sess-a', ''), false, 'empty bind session must not falsely mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('sess-a', '00000000-0000-0000-0000-000000000000'), false, 'CONVO_NO_SESSION UUID sentinel must not falsely mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('sess-a', '__none__'), false, '__none__ sentinel must not falsely mismatch')
  assert.equal(inbox.isInboxQuickReplySessionMismatch('__none__', 'sess-b'), false, '__none__ delivery sentinel must not falsely mismatch')
  assert.match(detailSrc2, /isInboxQuickReplySessionMismatch\(\s*item\.agentSession,\s*liveBind\?\.session,\s*liveBinding\?\.row\?\.a\.session,?\s*\)/, 'InboxDetailPane must pass item.agentSession, liveBind?.session, and liveBinding?.row?.a.session')
  assert.match(detailSrc2, /isSessionMismatch \|\|\s*sendingReply/, 'submitQuickReply must reject sending on session mismatch')

  // R2-P2 & R3-P2: itemKey-only draft storage (no stale p:X key left behind across agentSession enrichment) + convKey read fallback
  {
    let drafts = new Map()
    const beforeEnrich = {
      itemKey: 'deliv:901',
      hostId: 1,
      server: 'herdr:default',
      pane: 'p1',
      agentSession: '',
      instanceId: 'inst-X',
      outcomeKind: 'done',
      eventKey: 'evt-1',
      pinnedCompleted: false,
    }
    const convBefore = inbox.inboxDeliveryConversationKey(beforeEnrich)
    assert.ok(convBefore.endsWith('\0p:inst-X'))
    drafts = inbox.writeInboxQuickReplyDraft(drafts, beforeEnrich.itemKey, convBefore, 'continue working on tests')
    assert.equal(drafts.has(beforeEnrich.itemKey), true, 'draft must be stored under itemKey')
    assert.equal(drafts.has(convBefore), false, 'R3-P2: writeInboxQuickReplyDraft must NOT leave a p:X conversationKey entry in map')
    assert.equal(inbox.readInboxQuickReplyDraft(drafts, beforeEnrich.itemKey, convBefore), 'continue working on tests')

    // Async EnrichActiveInboxDeliveryFromConvo enriches agentSession (p:inst-X -> s:sess-A) preserving id 901:
    const afterEnrich = { ...beforeEnrich, agentSession: 'sess-A' }
    const convAfter = inbox.inboxDeliveryConversationKey(afterEnrich)
    assert.ok(convAfter.endsWith('\0s:sess-A'))
    assert.notEqual(convAfter, convBefore)
    assert.equal(
      inbox.readInboxQuickReplyDraft(drafts, afterEnrich.itemKey, convAfter),
      'continue working on tests',
      'R2-P2: draft keyed by itemKey must survive async agentSession enrichment (p:X -> s:A)',
    )

    // Pre-existing conversationKey entry is readable as fallback and cleaned up once written under itemKey or cleared:
    let legacyDrafts = new Map([[convAfter, 'legacy conv draft']])
    assert.equal(
      inbox.readInboxQuickReplyDraft(legacyDrafts, 'deliv:902', convAfter),
      'legacy conv draft',
      'readInboxQuickReplyDraft keeps conversationKey fallback when itemKey is absent',
    )
    legacyDrafts = inbox.writeInboxQuickReplyDraft(legacyDrafts, 'deliv:902', convAfter, 'updated draft')
    assert.equal(legacyDrafts.get('deliv:902'), 'updated draft')
    assert.equal(legacyDrafts.has(convAfter), false, 'R3-P2: writing under itemKey deletes old conversationKey entry')

    // Clearing on send removes both itemKey and any conversationKey entry:
    legacyDrafts = new Map([
      ['deliv:902', 'updated draft'],
      [convAfter, 'stale conv draft'],
    ])
    legacyDrafts = inbox.writeInboxQuickReplyDraft(legacyDrafts, 'deliv:902', convAfter, '')
    assert.equal(legacyDrafts.size, 0, 'clearing removes both itemKey and conversationKey')
  }
  assert.match(wsSrc2, /readInboxQuickReplyDraft\(quickReplyDrafts, selectedItem\.itemKey, selectedConvKey\)/, 'InboxWorkspaceView must read Quick-Reply draft primarily by itemKey with convKey fallback')
  assert.match(detailSrc2, /onQuickReplyDraftChange\?\.\(item\.itemKey, '', convKey\)/, 'InboxDetailPane must clear both itemKey and convKey on send')

  // P1 #4: itemKey-scoped InboxLiveSendState (no parent setLiveSendState(null) clobbering child mount)
  assert.match(detailSrc2, /interface InboxLiveSendState \{\s*itemKey: string/, 'InboxLiveSendState must carry itemKey')
  assert.match(detailSrc2, /setLiveSendState\(\(prev\) => \(prev\?\.itemKey === key \? null : prev\)\)/, 'unmount clear must only clear matching itemKey')
  assert.match(detailSrc2, /const activeLiveSendState = liveSendState && item && liveSendState\.itemKey === item\.itemKey \? liveSendState : null/, 'InboxDetailPane must derive activeLiveSendState synchronously by itemKey')
  assert.equal(detailSrc2.includes('setLiveSendState(null)'), false, 'parent useEffect must NEVER call bare setLiveSendState(null)')

  // P2 #8: applyLatestAnswerAnchor scoped strictly to latest turn after last .convo-user
  assert.match(convoSrc2, /if \(kids\[i\]\.classList\.contains\('convo-user'\)\)/, 'applyLatestAnswerAnchor must locate last .convo-user boundary')
  assert.match(convoSrc2, /const turnKids = lastUserIdx >= 0 \? kids\.slice\(lastUserIdx \+ 1\) : kids/, 'applyLatestAnswerAnchor must slice strictly to latest turn')
  assert.match(convoSrc2, /turnKids\[prevIdx\]\.classList\.contains\('convo-fold'\)/, 'preceding .convo-fold check must stay inside turnKids')
}

// ============================================================================
// 13. formatSnoozeUntil (same-day / tomorrow / multi-day) & formatInboxShortAgo
// ============================================================================
{
  const base = new Date(2027, 4, 10, 14, 0, 0, 0).getTime() // 2027-05-10 14:00 local
  const sameDay = new Date(2027, 4, 10, 16, 30, 0, 0).getTime()
  const tomorrow = new Date(2027, 4, 11, 9, 0, 0, 0).getTime()
  const threeDaysLater = new Date(2027, 4, 13, 8, 5, 0, 0).getTime()

  assert.equal(inbox.formatSnoozeUntil(sameDay, base, 'zh-CN'), '16:30')
  assert.equal(inbox.formatSnoozeUntil(sameDay, base, 'en'), '16:30')
  assert.equal(inbox.formatSnoozeUntil(tomorrow, base, 'zh-CN'), '明天 09:00')
  assert.equal(inbox.formatSnoozeUntil(tomorrow, base, 'en'), 'Tomorrow 09:00')
  assert.equal(inbox.formatSnoozeUntil(threeDaysLater, base, 'zh-CN'), '05-13 08:05')
  assert.equal(inbox.formatSnoozeUntil(threeDaysLater, base, 'en'), '05-13 08:05')

  assert.equal(inbox.formatInboxShortAgo(base - 20_000, base, 'zh-CN'), '刚刚')
  assert.equal(inbox.formatInboxShortAgo(base - 20_000, base, 'en'), 'now')
  assert.equal(inbox.formatInboxShortAgo(base - 5 * 60_000, base, 'zh-CN'), '5 分钟')
  assert.equal(inbox.formatInboxShortAgo(base - 5 * 60_000, base, 'en'), '5m')
  assert.equal(inbox.formatInboxShortAgo(base - 3 * 3_600_000, base, 'zh-CN'), '3 小时')
  assert.equal(inbox.formatInboxShortAgo(base - 3 * 3_600_000, base, 'en'), '3h')
  assert.equal(inbox.formatInboxShortAgo(base - 2 * 86_400_000, base, 'zh-CN'), '2 天')
  assert.equal(inbox.formatInboxShortAgo(base - 2 * 86_400_000, base, 'en'), '2d')
}

// ============================================================================
// 14. Single-column Enter drill-down & Visible Queue Selection Consistency
// ============================================================================
{
  const baseCtx = {
    active: true,
    modalOpen: false,
    menuOpen: false,
    inInput: false,
    inTerminal: false,
    inApprovalForm: false,
    tab: 'pending',
    selectedKind: 'delivery',
    selectedPinnedCompleted: false,
    selectedCanSnooze: true,
    canUndo: false,
  }
  assert.deepEqual(
    inbox.resolveInboxShortcut({ key: 'Enter' }, { ...baseCtx, canOpenDetail: false }),
    { action: 'ignore' },
    'Enter stays ignored in split layout or when canOpenDetail is false',
  )
  assert.deepEqual(
    inbox.resolveInboxShortcut({ key: 'Enter' }, { ...baseCtx, canOpenDetail: true }),
    { action: 'open_detail' },
    'Enter opens detail in single-column list mode when an item is selected',
  )
  assert.deepEqual(
    inbox.resolveInboxShortcut({ key: 'Enter' }, { ...baseCtx, canOpenDetail: true, selectedKind: null }),
    { action: 'ignore' },
    'Enter stays ignored when no item is selected',
  )

  // Visible queue selection consistency:
  // If previously selected item A is filtered out (only B remains), split layout jumps to B;
  // if filtered list is empty, split layout clears to null (never retains hidden A!).
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:A',
      navigableKeys: ['deliv:B', 'deliv:C'],
      isSplitLayout: true,
    }),
    { nextKey: 'deliv:B', closeDrill: false },
  )
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:A',
      navigableKeys: [],
      isSplitLayout: true,
    }),
    { nextKey: null, closeDrill: false },
  )
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:A',
      navigableKeys: ['deliv:B'],
      isSplitLayout: false,
    }),
    { nextKey: null, closeDrill: true },
    'single-column mode clears selection and closes drill when opened item leaves visible queue',
  )
  assert.deepEqual(
    inbox.resolveVisibleInboxSelection({
      openedItemKey: 'deliv:B',
      navigableKeys: ['deliv:B', 'deliv:C'],
      isSplitLayout: false,
    }),
    { nextKey: 'deliv:B', closeDrill: false },
  )
}

// ============================================================================
// 15. Active Background Work Suppression & Workbench Auto-Archive Matcher
// ============================================================================
{
  assert.equal(inbox.hasActiveInboxBgWork({}), false)
  assert.equal(inbox.hasActiveInboxBgWork({ bg: 'stale', bgCmds: 0, bgAgents: 0 }), false)
  assert.equal(inbox.hasActiveInboxBgWork({ bg: 'running' }), true)
  assert.equal(inbox.hasActiveInboxBgWork({ bg: 'checking' }), true)
  assert.equal(inbox.hasActiveInboxBgWork({ bgCmds: 1 }), true)
  assert.equal(inbox.hasActiveInboxBgWork({ bgAgents: 2 }), true)

  // Normal 'done' suppressed when bg work / timers / subagents are running
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', bgCmds: 1 })),
    null,
    'bgCmds > 0 must suppress provisional local done fallback',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', bgAgents: 1 })),
    null,
    'bgAgents > 0 must suppress provisional local done fallback',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', bg: 'running' })),
    null,
    'bg: running must suppress provisional local done fallback',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', bg: 'checking' })),
    null,
    'bg: checking must suppress provisional local done fallback',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', bg: 'stale', bgCmds: 0, bgAgents: 0 })),
    'done',
    'stale bg with 0 bgCmds/bgAgents still classifies normal done',
  )

  // Abnormal outcomes & blocked asks STILL classify normally even while bgCmds/bgAgents > 0
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', failed: 'server_error', bgCmds: 1 })),
    'failed',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', failed: 'rate_limit', bgAgents: 1 })),
    'rate_limit',
  )
  assert.equal(
    inbox.classifyLocalOutcomeKind(makeLive({ status: 'done', exited: true, exitAbnormal: true, bgCmds: 1 })),
    'abnormal_exit',
  )
  assert.equal(
    inbox.isHardAskInput(makeLive({ status: 'blocked', waitKind: 'approve', bgCmds: 1, bgAgents: 2 })),
    true,
  )

  // buildInboxV2Projection also produces 0 transient done cards when bgCmds > 0
  const projBg = inbox.buildInboxV2Projection(
    [
      makeLive({ key: 's1:p-bg-done', pane: 'p-bg-done', status: 'done', bgCmds: 1 }),
      makeLive({ key: 's1:p-bg-ask', pane: 'p-bg-ask', status: 'blocked', waitKind: 'question', bgCmds: 1 }),
      makeLive({ key: 's1:p-bg-fail', pane: 'p-bg-fail', status: 'done', failed: 'rate_limit', bgAgents: 1 }),
    ],
    [],
    NOW,
  )
  assert.equal(projBg.asks.length, 1)
  assert.equal(projBg.asks[0].key, 's1:p-bg-ask')
  assert.deepEqual(
    projBg.pendingDeliveries.map((d) => `${d.pane}:${d.outcomeKind}`),
    ['p-bg-fail:rate_limit'],
    'bgCmds/bgAgents suppresses local done card while keeping blocked asks and rate_limit',
  )

  // findAutoArchiveDoneDeliveries: matches pending normal 'done' on same pane/session/turn,
  // and NEVER archives snoozed, failed/rate_limit/abnormal_exit, working/blocked/bg-active, or mismatched session/turn
  const liveIdle = makeLive({ status: 'idle', mark: 'term1#7', agentSession: 'ag-1' })
  const mixedDeliveries = [
    makeDelivery({ id: 901, outcome_kind: 'done', state: 'pending', turn_mark: 'term1#7', agent_session: 'ag-1', version: 2 }),
    makeDelivery({ id: 902, outcome_kind: 'done', state: 'snoozed', turn_mark: 'term1#7', agent_session: 'ag-1' }),
    makeDelivery({ id: 903, outcome_kind: 'failed', state: 'pending', turn_mark: 'term1#7', agent_session: 'ag-1' }),
    makeDelivery({ id: 904, outcome_kind: 'rate_limit', state: 'pending', turn_mark: 'term1#7', agent_session: 'ag-1' }),
    makeDelivery({ id: 905, outcome_kind: 'abnormal_exit', state: 'pending', turn_mark: 'term1#7', agent_session: 'ag-1' }),
    makeDelivery({ id: 906, outcome_kind: 'done', state: 'pending', turn_mark: 'term1#7', agent_session: 'ag-OTHER' }),
    makeDelivery({ id: 907, outcome_kind: 'done', state: 'pending', turn_mark: 'term1#8', agent_session: 'ag-1' }),
    makeDelivery({ id: 908, outcome_kind: 'done', state: 'done', turn_mark: 'term1#7', agent_session: 'ag-1' }),
  ]
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(mixedDeliveries, liveIdle).map((d) => d.id),
    [901],
    'findAutoArchiveDoneDeliveries must match strictly pending done on exact session & turn',
  )
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(mixedDeliveries, makeLive({ status: 'working', mark: 'term1#7', agentSession: 'ag-1' })),
    [],
    'must not auto-archive while working',
  )
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(mixedDeliveries, makeLive({ status: 'blocked', mark: 'term1#7', agentSession: 'ag-1' })),
    [],
    'must not auto-archive while blocked',
  )
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(mixedDeliveries, makeLive({ status: 'idle', bgCmds: 1, mark: 'term1#7', agentSession: 'ag-1' })),
    [],
    'must not auto-archive while bgCmds > 0',
  )
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(mixedDeliveries, makeLive({ status: 'idle', bgAgents: 1, mark: 'term1#7', agentSession: 'ag-1' })),
    [],
    'must not auto-archive while bgAgents > 0',
  )
  // Fail-closed positive identity confirmation: never archive an older session's delivery
  // when viewing a brand-new uninitialized agent on the same pane with empty session/instance/mark.
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(
      [makeDelivery({ id: 909, outcome_kind: 'done', state: 'pending', agent_session: 'sess-A', instance_id: '', turn_mark: 'term1#7' })],
      makeLive({ status: 'idle', agentSession: '', instanceId: '', mark: '' }),
    ),
    [],
    'must not auto-archive sess-A when live pane has empty session/instance/mark',
  )
  assert.deepEqual(
    inbox.findAutoArchiveDoneDeliveries(
      [makeDelivery({ id: 910, outcome_kind: 'done', state: 'pending', agent_session: '', instance_id: '', turn_mark: '' })],
      makeLive({ status: 'idle', agentSession: '', instanceId: '', mark: '' }),
    ),
    [],
    'must require at least one positive identity anchor (session/instance/mark)',
  )
  assert.deepEqual(
    inbox
      .findAutoArchiveDoneDeliveries(
        [makeDelivery({ id: 911, outcome_kind: 'done', state: 'pending', agent_session: 'sess-A', instance_id: 'inst-1', turn_mark: '' })],
        makeLive({ status: 'idle', agentSession: '', instanceId: 'inst-1', mark: '' }),
      )
      .map((d) => d.id),
    [911],
    'exact matching instanceId still confirms identity even if live agentSession is empty',
  )
}

// ============================================================================
// 16. InboxReturnBar Auto-Archive Transition & In-Flight Race Idempotency
// ============================================================================
{
  // (a) Pending failure item stays on 'done_and_next'
  const failOrigin = {
    targetKey: 'sess-1:p1',
    agentSession: 'ag-1',
    expectedItems: [
      { id: 501, initialVersion: 1, initialReadAt: 0, outcomeKind: 'failed', agentSession: 'ag-1' },
    ],
    nextItemKey: 'deliv:502',
  }
  const failState = inbox.resolveInboxReturnBarAction({
    origin: failOrigin,
    matchesCurrent: true,
    pendingDeliveries: [
      { id: 501, version: 2, state: 'pending', outcomeKind: 'failed', agentSession: 'ag-1', readAt: NOW },
    ],
    recentDeliveries: [],
    pendingTotal: 2,
  })
  assert.equal(failState.action, 'done_and_next')
  assert.deepEqual(failState.verifiedItems, [{ id: 501, expected_version: 2 }])

  // (b) Auto-archived Completed ('done') item transitions cleanly to 'next_item' when remaining items exist
  const doneOrigin = {
    targetKey: 'sess-1:p1',
    agentSession: 'ag-1',
    expectedItems: [
      { id: 601, initialVersion: 2, initialReadAt: NOW - 1000, outcomeKind: 'done', agentSession: 'ag-1' },
    ],
    nextItemKey: 'deliv:602',
  }
  const archivedRec = inbox.normalizeReturnDeliveryRecord(
    makeDelivery({ id: 601, state: 'done', outcome_kind: 'done', agent_session: 'ag-1', version: 3, read_at: NOW - 1000 }),
  )
  const archivedState = inbox.resolveInboxReturnBarAction({
    origin: doneOrigin,
    matchesCurrent: true,
    pendingDeliveries: [],
    recentDeliveries: [archivedRec],
    pendingTotal: 1,
  })
  assert.equal(archivedState.action, 'next_item')
  assert.equal(archivedState.allExpectedAlreadyArchived, true)
  assert.equal(
    inbox.areExpectedReturnItemsArchived(doneOrigin, true, [archivedRec]),
    true,
    'in-flight mark_done race against already-archived same turn must be treated as idempotent success',
  )

  // (c) No remaining items (nextItemKey === null && pendingTotal === 0) -> 'none' (back button suffices)
  const noNextState = inbox.resolveInboxReturnBarAction({
    origin: { ...doneOrigin, nextItemKey: null },
    matchesCurrent: true,
    pendingDeliveries: [],
    recentDeliveries: [archivedRec],
    pendingTotal: 0,
  })
  assert.equal(noNextState.action, 'none')
  assert.equal(noNextState.allExpectedAlreadyArchived, true)

  // (d) Mismatched session, outcomeKind, or reopened/snoozed conflict MUST reject safely
  assert.equal(
    inbox.areExpectedReturnItemsArchived(doneOrigin, false, [archivedRec]),
    false,
    'session mismatch (matchesCurrent=false) must reject safely',
  )
  assert.equal(
    inbox.areExpectedReturnItemsArchived(doneOrigin, true, [
      { ...archivedRec, agentSession: 'ag-OTHER' },
    ]),
    false,
    'different agentSession on archived record must reject safely',
  )
  assert.equal(
    inbox.areExpectedReturnItemsArchived(doneOrigin, true, [
      { ...archivedRec, outcomeKind: 'failed' },
    ]),
    false,
    'different outcomeKind on archived record must reject safely',
  )
  assert.equal(
    inbox.resolveInboxReturnBarAction({
      origin: doneOrigin,
      matchesCurrent: true,
      pendingDeliveries: [
        { id: 601, version: 4, state: 'pending', outcomeKind: 'done', agentSession: 'ag-1', readAt: NOW },
      ],
      recentDeliveries: [],
      pendingTotal: 2,
    }).action,
    'none',
    'reopened item with unexpected version bump must reject safely without offering Done & next or Next item',
  )

  // Static wiring checks for lazy dynamic import in AgentsChat.tsx & idempotent race check in InboxReturnBar.tsx
  const agentsChatSrc3 = readSrc('../src/pages/AgentsChat.tsx')
  const returnBarSrc3 = readSrc('../src/terminal/InboxReturnBar.tsx')
  assert.doesNotMatch(
    agentsChatSrc3,
    /^import\s+.*from\s+['"]\.\.\/terminal\/inboxStoreActions['"]/m,
    'AgentsChat.tsx must NEVER statically import inboxStoreActions (must stay dynamically imported for index.js budget)',
  )
  assert.match(
    agentsChatSrc3,
    /import\('\.\.\/terminal\/inboxStoreActions'\)/,
    'AgentsChat.tsx workbench auto-archive must dynamically import inboxStoreActions',
  )
  assert.match(
    agentsChatSrc3,
    /only_outcome_done:\s*true/,
    'AgentsChat.tsx workbench auto-archive must pass only_outcome_done: true',
  )
  assert.match(
    agentsChatSrc3,
    /autoArchiveTriedRef\.current\.delete\(k\)/,
    'AgentsChat.tsx workbench auto-archive must clear tried keys on transient request failure for retry',
  )
  assert.match(
    agentsChatSrc3,
    /convoReadyKey !== cur\.key \|\|\s*manuallyUnreadKeys\.has\(cur\.key\)/,
    'P1-5: AgentsChat.tsx auto-archive must gate on convoReadyKey and manuallyUnreadKeys',
  )
  assert.match(
    agentsChatSrc3,
    /someoneHere\(\)/,
    'P1-5: AgentsChat.tsx auto-archive must require someoneHere()',
  )
  assert.match(
    agentsChatSrc3,
    /isWorkbenchConvoReadyForAutoArchive\(/,
    'P1-5: AgentChat must compute inboxConvoReady via isWorkbenchConvoReadyForAutoArchive',
  )

  // P1-5 unit tests: isWorkbenchConvoReadyForAutoArchive
  const baseConvoReady = {
    isExitedRow: false,
    rowStatus: 'idle',
    status: 'ready',
    failing: false,
    readAt: NOW - 1000,
    freshSince: NOW,
    heldUnread: false,
    someoneHere: true,
  }
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, status: 'loading', readAt: 0 }),
    false,
    'P1-5: loading conversation must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, failing: true }),
    false,
    'P1-5: failing conversation must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, status: 'error' }),
    false,
    'P1-5: error conversation must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, status: 'ready', readAt: 0 }),
    false,
    'P1-5: ready without completed read (readAt=0) must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, heldUnread: true }),
    false,
    'P1-5: manually marked unread conversation must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, someoneHere: false }),
    false,
    'P1-5: unattended window (!someoneHere) must block silent auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive(baseConvoReady),
    true,
    'P1-5: idle conversation (after /inbox preview) with loaded ready transcript and !failing allows auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, status: 'none', readAt: 0 }),
    true,
    'P1-5: idle conversation with status none and !failing allows auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, rowStatus: 'done', readAt: NOW - 1000, freshSince: NOW }),
    false,
    'P1-5: done conversation with stale cached readAt < freshSince must wait for fresh read',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, rowStatus: 'done', readAt: NOW, freshSince: NOW }),
    true,
    'P1-5: done conversation once fresh readAt >= freshSince allows auto-archive',
  )
  assert.equal(
    inbox.isWorkbenchConvoReadyForAutoArchive({ ...baseConvoReady, isExitedRow: true, status: 'loading', readAt: 0 }),
    true,
    'P1-5: standalone exited row allows auto-archive when present and not held unread',
  )
  assert.match(
    returnBarSrc3,
    /areExpectedReturnItemsArchived\(/,
    'InboxReturnBar.tsx must treat already-archived expected items as idempotent success without conflict toast',
  )
}

console.log('test-inbox-v2: all assertions passed')
