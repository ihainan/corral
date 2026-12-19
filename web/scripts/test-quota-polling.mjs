import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const convoPath = fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url))
const convoSrc = readFileSync(convoPath, 'utf8')

// Old quotaPolling.ts module should be removed (simplified into Conversation.tsx).
assert.equal(
  existsSync(fileURLToPath(new URL('../src/terminal/quotaPolling.ts', import.meta.url))),
  false,
  'quotaPolling.ts should be removed',
)

const convoFile = ts.createSourceFile('Conversation.tsx', convoSrc, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
const passiveFn = convoFile.statements.find(
  (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'attachPassiveQuota',
)
assert.ok(passiveFn, 'expected attachPassiveQuota in Conversation.tsx')

const QUOTA_BAR_EVERY = 5 * 60_000
const { outputText } = ts.transpileModule(
  `const QUOTA_BAR_EVERY = ${QUOTA_BAR_EVERY};\n${passiveFn.getText(convoFile)}`,
  { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
)
const { attachPassiveQuota } = await import(
  `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
)

function makeHarness({ hidden = false, nowMs = 1_000_000 } = {}) {
  let nowVal = nowMs
  let isHidden = hidden
  const visListeners = new Set()
  let cached = undefined
  let fetchCount = 0
  const seenEvents = []

  const origSetInterval = globalThis.setInterval
  const origSetTimeout = globalThis.setTimeout
  let timerStarted = 0

  const withTimerGuard = (fn) => {
    globalThis.setInterval = (...args) => {
      timerStarted++
      return origSetInterval(...args)
    }
    globalThis.setTimeout = (...args) => {
      timerStarted++
      return origSetTimeout(...args)
    }
    try {
      return fn()
    } finally {
      globalThis.setInterval = origSetInterval
      globalThis.setTimeout = origSetTimeout
    }
  }

  const run = ({ active, failFetch = false }) =>
    withTimerGuard(() =>
      attachPassiveQuota({
        active,
        readCached: () => cached,
        onSeen: (v) => seenEvents.push(v),
        fetchQuota: async () => {
          fetchCount++
          cached = failFetch
            ? { at: nowVal, q: 'failed' }
            : { at: nowVal, q: { known: true, n: fetchCount } }
          return cached
        },
        isHidden: () => isHidden,
        addVisibilityListener: (fn) => {
          visListeners.add(fn)
          return () => visListeners.delete(fn)
        },
        now: () => nowVal,
      }),
    )

  return {
    run,
    visListeners,
    seenEvents,
    get fetchCount() { return fetchCount },
    get timerStarted() { return timerStarted },
    setCached(v) { cached = v },
    advance(ms) { nowVal += ms },
    setHidden(v) {
      isHidden = v
      withTimerGuard(() => {
        for (const fn of visListeners) fn()
      })
    },
  }
}

// 1. Inactive (background conversation or closed SessionCard): does nothing, starts no timers.
{
  const h = makeHarness()
  const stop = h.run({ active: false })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.visListeners.size, 0)
  assert.equal(h.timerStarted, 0)
  stop()
}

// 2. Active while document.hidden === true: does not fetch until becoming visible, no timers.
{
  const h = makeHarness({ hidden: true })
  const stop = h.run({ active: true })
  assert.equal(h.fetchCount, 0)
  assert.equal(h.visListeners.size, 1)
  assert.equal(h.timerStarted, 0)

  // Becoming visible with empty cache reads once.
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)
  assert.equal(h.seenEvents.length, 1)
  assert.equal(h.timerStarted, 0, 'passive quota must never start any timer')

  // Repeated hide/show at 61s intervals (< 5 min) reuses cache without fetching.
  for (let i = 0; i < 4; i++) {
    h.setHidden(true)
    h.advance(61_000)
    h.setHidden(false)
    await Promise.resolve()
  }
  assert.equal(h.fetchCount, 1, '61s repeated visibility toggles within 5 min must not re-fetch')
  assert.equal(h.timerStarted, 0)

  // Once >= 5 min have elapsed since the cached timestamp, becoming visible reads once.
  h.setHidden(true)
  h.advance(60_000) // total elapsed = 4 * 61s + 60s = 304s >= 300s
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  assert.equal(h.timerStarted, 0)

  stop()
  assert.equal(h.visListeners.size, 0)
}

// 3. Failed cache entries also count toward the 5-minute window (no retry storm on repeated toggles).
{
  const h = makeHarness({ nowMs: 2_000_000 })
  const stop = h.run({ active: true, failFetch: true })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)

  // Switching away and back 61s later sees failed cache < 5 min: does NOT retry.
  stop()
  h.advance(61_000)
  const stop2 = h.run({ active: true, failFetch: true })
  await Promise.resolve()
  assert.equal(h.fetchCount, 1, 'failed cache within QUOTA_BAR_EVERY must not retry')
  assert.equal(h.seenEvents.at(-1)?.q, 'failed')

  // Hiding and showing again at 4 min total still does not retry.
  h.setHidden(true)
  h.advance(180_000)
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 1)

  // After 5 full minutes, retries once.
  h.setHidden(true)
  h.advance(60_000) // total = 301s >= 300s
  h.setHidden(false)
  await Promise.resolve()
  assert.equal(h.fetchCount, 2)
  assert.equal(h.timerStarted, 0)
  stop2()
}

// 4. Context popover QuotaPart keeps original 680649a polling behavior, while Dock & SessionCard use passive mode
// and QuotaChip reads Antigravity cached-only so keeping an agy pane open never runs `agy -p`.
assert.match(
  convoSrc,
  /function QuotaPart\(\{ sid, session, agent \}: \{ sid: string; session: string; agent\?: 'agy' \}\) \{[\s\S]*?useRedraw\(30000\)[\s\S]*?const timer = setInterval\(\(\) => look\(false\), QUOTA_EVERY\)/,
  'context popover QuotaPart must preserve original 1-min polling while open and support agy',
)
assert.match(
  convoSrc,
  /askQuota\(of\.sid, of\.session, key, of\.agent, of\.agent === 'agy'\)/,
  'QuotaChip must pass cachedOnly=true for agy so idle open panes never trigger agy -p',
)
assert.match(
  convoSrc,
  /t\('quota\.updatedAt', \{ at: relTime\(shown\.updated_at!\) \}\)/,
  'QuotaSeenView must show data timestamp for Antigravity quota',
)
assert.match(
  convoSrc,
  /readFailed && shown && <p className="convo-runs-note">\{t\('quota\.failedKept'/,
  'QuotaSeenView must show failedKept prompt when serving cached quota after read failure',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} passive active=\{active && !!card\} \/>/,
  'SessionCard must use passive QuotaSection',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quotaOf\} where=\{quotaWhere\} passive active=\{dockInfoVisible\} \/>/,
  'Dock Info must use passive QuotaSection',
)
assert.match(
  convoSrc,
  /<QuotaSection quota=\{quota\} where=\{where\} \/>/,
  'context popover must use non-passive QuotaSection',
)
assert.match(
  convoSrc,
  /const going = quotaAsked\.get\(reqKey\)\s*if \(going\) return going/,
  'askQuota must keep in-flight deduplication',
)

// 5. Host-scoped monotonic subscription -> status bar quota sync & multi-group attribution.
const quotaPlanPath = fileURLToPath(new URL('../src/terminal/quotaPlan.ts', import.meta.url))
const quotaPlanSrc = readFileSync(quotaPlanPath, 'utf8')
const { outputText: qpOut } = ts.transpileModule(quotaPlanSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const qp = await import(`data:text/javascript;base64,${Buffer.from(qpOut).toString('base64')}`)

// Monotonic guard: newer wins, older rejected, same timestamp only replaces failed/unknown.
assert.equal(qp.shouldApplyQuotaSync(undefined, undefined, 1000), true)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 900), false)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 1000), false)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000, read_failed: true }, undefined, 1000), true)
assert.equal(qp.shouldApplyQuotaSync('failed', { known: true, updated_at: 1000 }, 950), false)
assert.equal(qp.shouldApplyQuotaSync('failed', { known: true, updated_at: 1000 }, 1000), true)
assert.equal(qp.shouldApplyQuotaSync({ known: true, updated_at: 1000 }, undefined, 1001), true)

// Pub-sub host-scoped sync keeps newest per (provider, host_id) and rejects stale emits.
// Direct payload sync is strictly restricted to provider='agy'; claude uses invalidation signals.
qp.clearLatestSyncedQuota()
const received = []
const off = qp.onSubscriptionQuotaSync((ev) => received.push(ev))
qp.emitSubscriptionQuotaSync({
  provider: 'agy',
  host_id: 42,
  updated_at: 2000,
  quota: { known: true, updated_at: 2000, groups: [{ name: 'Gemini Models', five_hour: { used: 30, resets_at: 9999 } }] },
})
qp.emitSubscriptionQuotaSync({
  provider: 'agy',
  host_id: 42,
  updated_at: 1900,
  quota: { known: true, updated_at: 1900, groups: [{ name: 'Gemini Models', five_hour: { used: 10, resets_at: 9999 } }] },
})
qp.emitSubscriptionQuotaSync({
  provider: 'claude',
  host_id: 42,
  updated_at: 2500,
  quota: { known: true, updated_at: 2500, five_hour: { used: 95, resets_at: 9999 } },
})
off()
assert.equal(received.length, 1, 'older emit and non-agy direct payload sync must be ignored')
assert.equal(qp.getLatestSyncedQuota('agy', 42)?.updated_at, 2000)

// P1-1: Claude invalidation pub-sub emits once per newer updated_at per host and deduplicates repeats.
const invalidated = []
const offInv = qp.onSubscriptionQuotaInvalidate((ev) => invalidated.push(ev))
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3000 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3000 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 2900 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3060 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'agy', host_id: 11, updated_at: 4000 })
offInv()
assert.deepEqual(
  invalidated,
  [
    { provider: 'claude', host_id: 11, updated_at: 3000 },
    { provider: 'claude', host_id: 11, updated_at: 3060 },
  ],
  'claude invalidation must fire only on strictly newer updated_at for claude',
)
qp.clearLatestSyncedQuota()

// P2-2: Unified updated_at monotonicity across askQuota and subscription sync (both race directions).
{
  const T = 1_700_000_000
  const nowMs = T * 1000
  // Race 1: askQuota started (n=1), Subscriptions synced 30-min-old snapshot (n=2, T-1800),
  // then askQuota returns fresh 95% (n=1, T) -> fresher askQuota MUST win and bump n=max(2,1)=2.
  const syncedOld = qp.mergeQuotaSeen(
    undefined,
    { at: (T - 1800) * 1000, q: { known: true, updated_at: T - 1800, used: 40 }, lastAt: (T - 1800) * 1000, cachedOnly: true },
    2,
  )
  assert.equal(syncedOld.changed, true)
  const freshAsk = qp.mergeQuotaSeen(
    syncedOld.entry,
    { at: nowMs, q: { known: true, updated_at: T, used: 95 }, lastAt: nowMs, cachedOnly: false },
    1,
  )
  assert.equal(freshAsk.changed, true, 'fresher askQuota response must beat older subscription sync even when n < was.n')
  assert.equal(freshAsk.entry.q.updated_at, T)
  assert.equal(freshAsk.entry.q.used, 95)
  assert.equal(freshAsk.entry.n, 2, 'stored n must bump to Math.max(was.n, n)')
  assert.equal(freshAsk.entry.cachedOnly, false)

  // Race 2: quotaSeen already holds updated_at=T (78%, n=1), then later cached=1 poll (n=2)
  // returns older updated_at=T-600 (22%) -> older poll MUST NOT overwrite newer snapshot.
  const existingNew = {
    at: nowMs,
    q: { known: true, updated_at: T, used: 78 },
    last: { known: true, updated_at: T, used: 78 },
    lastAt: nowMs,
    n: 1,
    cachedOnly: false,
  }
  const stalePoll = qp.mergeQuotaSeen(
    existingNew,
    { at: nowMs + 5000, q: { known: true, updated_at: T - 600, used: 22 }, lastAt: (T - 600) * 1000, cachedOnly: true },
    2,
  )
  assert.equal(stalePoll.changed, false, 'older cached=1 poll must never overwrite newer updated_at')
  assert.equal(stalePoll.entry.q.updated_at, T)
  assert.equal(stalePoll.entry.q.used, 78)

  // Same updated_at tie-breakers: active upgrades cachedOnly, cachedOnly never downgrades active, healthy replaces failed.
  const sameTsCachedOnly = {
    at: (T - 30) * 1000,
    q: { known: true, updated_at: T, used: 50 },
    lastAt: T * 1000,
    n: 5,
    cachedOnly: true,
  }
  const activeUpgrade = qp.mergeQuotaSeen(
    sameTsCachedOnly,
    { at: nowMs, q: { known: true, updated_at: T, used: 50 }, lastAt: T * 1000, cachedOnly: false },
    4,
  )
  assert.equal(activeUpgrade.changed, true, 'active probe at equal updated_at must upgrade cachedOnly=true')
  assert.equal(activeUpgrade.entry.cachedOnly, false)
  assert.equal(activeUpgrade.entry.n, 5)

  const cachedDowngrade = qp.mergeQuotaSeen(
    activeUpgrade.entry,
    { at: (T - 10) * 1000, q: { known: true, updated_at: T, used: 50 }, lastAt: T * 1000, cachedOnly: true },
    6,
  )
  assert.equal(cachedDowngrade.changed, false, 'cachedOnly sync at equal updated_at must not downgrade healthy active entry')

  const failedWithLast = {
    at: nowMs,
    q: 'failed',
    last: { known: true, updated_at: T, used: 50 },
    lastAt: T * 1000,
    n: 10,
    cachedOnly: false,
  }
  const olderAfterFail = qp.mergeQuotaSeen(
    failedWithLast,
    { at: nowMs, q: { known: true, updated_at: T - 100, used: 10 }, lastAt: (T - 100) * 1000, cachedOnly: true },
    11,
  )
  assert.equal(olderAfterFail.changed, false, 'older snapshot must not replace failed entry whose last snapshot is newer')
  const sameTsRecover = qp.mergeQuotaSeen(
    failedWithLast,
    { at: nowMs, q: { known: true, updated_at: T, used: 50 }, lastAt: T * 1000, cachedOnly: true },
    9,
  )
  assert.equal(sameTsRecover.changed, true, 'healthy read at equal updated_at must recover failed entry')
}

// P2-3: Historical 2-hour-old Antigravity subscription snapshot preserves real capture age and does NOT block QuotaPart or QuotaChip.
{
  const nowSec = 1_700_010_000
  const nowMs = nowSec * 1000
  const twoHoursAgoSec = nowSec - 7200
  const ev = {
    provider: 'agy',
    host_id: 9,
    updated_at: twoHoursAgoSec,
    quota: {
      known: true,
      updated_at: twoHoursAgoSec,
      groups: [{ name: 'Gemini Models', five_hour: { used: 45, resets_at: nowSec + 3600 } }],
    },
  }
  const seeded = qp.buildSyncedQuotaEntry(undefined, ev, nowMs)
  assert.equal(seeded.cachedOnly, true, 'subscription-seeded entry must set cachedOnly=true so QuotaPart still probes on open')
  assert.equal(seeded.lastAt, twoHoursAgoSec * 1000, 'lastAt must reflect real capture timestamp, never Date.now()')
  assert.equal(seeded.at, twoHoursAgoSec * 1000, 'at must not mask 2-hour-old snapshot as freshly fetched')
  assert.ok(nowMs - seeded.at >= QUOTA_BAR_EVERY, '2-hour-old snapshot must not suppress QuotaChip cached=1 check for 5 minutes')
  // QuotaPart on-open check: `opened && was && !was.cachedOnly && was.q !== 'failed' && nowMs - was.at < 60000`
  assert.equal(Boolean(!seeded.cachedOnly && nowMs - seeded.at < 60_000), false, '2-hour-old seeded snapshot must never block QuotaPart')

  // Future clock-skew updated_at is clamped to <= nowMs.
  const futureSeeded = qp.buildSyncedQuotaEntry(undefined, { ...ev, updated_at: nowSec + 600 }, nowMs)
  assert.equal(futureSeeded.at, nowMs)
  assert.equal(futureSeeded.lastAt, nowMs)
}

// Multi-group peak window attribution returns winning group name.
const picked = qp.pickMostUsedQuotaWindowWithGroup(
  [
    { name: 'Gemini Models', five_hour: { used: 82, resets_at: 5000 } },
    { name: 'Claude and GPT models', five_hour: { used: 14, resets_at: 5000 } },
  ],
  (g) => g.five_hour,
  1000,
)
assert.equal(picked?.groupName, 'Gemini Models')
assert.equal(picked?.window.used, 82)

// P2-6: useThoughtTranslation exposes pending=true before IntersectionObserver activates (active=false),
// without enqueueing any API call until active=true.
{
  const ttPath = fileURLToPath(new URL('../src/terminal/thoughtTranslate.ts', import.meta.url))
  let ttSrc = readFileSync(ttPath, 'utf8')
  const effects = []
  const apiCalls = []
  let testCfg = {
    enabled: true,
    default_enabled: false,
    mode: 'summarize',
    target_lang: 'zh-CN',
    aux_source: 'org',
    active_source: 'org',
    active_model: 'qwen-flash',
    conn_version: 'org:v1',
    org_aux: { configured: true, model: 'qwen-flash', allow_user: true },
    base_url: '',
    model: '',
    has_key: false,
  }
  globalThis.__QP_TT_EFFECTS__ = effects
  globalThis.__QP_TT_API__ = (method, path, body) => {
    apiCalls.push({ method, path, body })
    if (method === 'GET' && path === '/api/me/translate') return Promise.resolve(testCfg)
    if (method === 'POST' && path === '/api/translate/thoughts') {
      return Promise.resolve({ target_lang: 'zh-CN', results: [{ hash: 'h', status: 'ok', text: '中文摘要' }] })
    }
    return Promise.resolve({})
  }
  const reactStub = `data:text/javascript;base64,${Buffer.from(
    `export function useEffect(fn) { globalThis.__QP_TT_EFFECTS__.push(fn) }
     export function useSyncExternalStore(_sub, snap) { return snap() }`,
  ).toString('base64')}`
  const apiStub = `data:text/javascript;base64,${Buffer.from(
    `export class ApiError extends Error {}
     export const api = (...args) => globalThis.__QP_TT_API__(...args)
     export const onAuthChange = () => () => {}`,
  ).toString('base64')}`
  const storageStub = `data:text/javascript;base64,${Buffer.from(
    `const m = new Map()
     export const local = { get: (k) => m.get(k) ?? null, set: (k, v) => m.set(k, v) }
     export const onClearUserStorage = () => () => {}
     export const storageUser = () => 1`,
  ).toString('base64')}`
  ttSrc = ttSrc
    .replaceAll("'react'", `'${reactStub}'`)
    .replaceAll("'../api'", `'${apiStub}'`)
    .replaceAll("'../storage'", `'${storageStub}'`)
  const { outputText: ttOut } = ts.transpileModule(ttSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const tt = await import(`data:text/javascript;base64,${Buffer.from(ttOut).toString('base64')}`)
  await tt.ensureTranslateConfig(true)
  apiCalls.length = 0
  effects.length = 0
  const englishThought = 'Inspecting the cache layer and checking why the header flashed raw English on frame one.'
  const stInactive = tt.useThoughtTranslation(englishThought, { active: false, priority: false })
  for (const fn of effects) fn()
  assert.equal(stInactive.status, 'idle', 'inactive thought before IntersectionObserver keeps status=idle')
  assert.equal(stInactive.pending, true, 'inactive thought that needs translation must expose pending=true to suppress raw-English flash')
  assert.equal(apiCalls.filter((c) => c.path === '/api/translate/thoughts').length, 0, 'inactive thought must not enqueue API requests')

  // When config is marked stale, pending must be false until refreshed.
  tt.markTranslateConfigStale()
  const stStale = tt.useThoughtTranslation(englishThought, { active: false, priority: false })
  assert.equal(stStale.pending, false, 'pending must be false while configStale is true')
}

// 6. Conversation.tsx & Subscriptions.tsx invariants for Round 1 & Round 2 fixes.
assert.match(convoSrc, /onSubscriptionQuotaSync\(\(ev\) =>/, 'Conversation.tsx must subscribe to host-scoped agy quota sync events')
assert.match(convoSrc, /onSubscriptionQuotaInvalidate\(\(ev\) =>/, 'Conversation.tsx must subscribe to claude invalidation events')
assert.match(convoSrc, /mergeQuotaSeen\(/, 'Conversation.tsx must share mergeQuotaSeen across askQuota and subscription sync')
assert.match(convoSrc, /buildSyncedQuotaEntry<Quota>\(/, 'Conversation.tsx must use buildSyncedQuotaEntry to preserve capture age and cachedOnly=true')
assert.match(convoSrc, /function Thinking\([\s\S]*?const wantOpen = openAll >= 2/, 'Thinking must expand at openAll >= 2')
assert.match(convoSrc, /const isTranslating = tr\.status === 'loading' \|\| !!tr\.pending/, 'Thinking must hide raw English when tr.pending is true before IntersectionObserver fires')
assert.match(convoSrc, /const previewLoading = !thoughtStreaming && previewTr\.enabled && \(previewTr\.status === 'loading' \|\| !!previewTr\.pending\)/, 'Work preview must hide raw English when previewTr.pending is true')
assert.match(convoSrc, /className="convo-thinking-loading"/, 'Thinking must render shimmer placeholder while translating/summarizing')
assert.match(convoSrc, /function ArtifactBanner\(/, 'Conversation.tsx must render first-class ArtifactBanner for artifact metadata')
assert.match(convoSrc, /const hasAsks = Array\.isArray\(tool\.asks\) && tool\.asks\.length > 0[\s\S]*?const more = hasAsks\s*\?\s*false/, 'ask_question must exclude tool.detail from raw <pre> when tool.asks is present')
// P2-4: Single waiting banner that remains visible in vertical split (.is-split-col) with collapsed sidebar (!sideShown).
assert.match(convoSrc, /if \(!side \|\| !rows\.length \|\| !waitingOthers\.length\) return null/, '.convo-other-waiting must render regardless of sideShown so .is-split.is-split-col + !sideShown still shows a banner')
assert.match(convoSrc, /\{!\(side && rows\.length > 0\) && !sideShown && waitingOthers\.length > 0 && \(/, '.convo-nudge must be suppressed whenever side && rows.length > 0 drives .convo-other-waiting')
// P2-5: Completed Codex request_user_input_async with tool.result and no tool.answers must NOT show Unanswered.
assert.match(convoSrc, /const hasAskResult = !!\(result && result\.trim\(\)\)/, 'ToolRow must detect non-empty tool.result for completed ask tools without tool.answers')
assert.match(
  convoSrc,
  /tool\.rejected \? \(\s*<dd className="convo-ask-ans is-unanswered">\{t\('convo\.toolRejected'\)\}<\/dd>\s*\) : !tool\.done \? \(\s*<dd className="convo-ask-ans is-pending">\{t\('convo\.ask\.waiting'\)\}<\/dd>\s*\) : !hasAskResult \? \(\s*<dd className="convo-ask-ans is-unanswered">\{t\('ask\.notAnswered'\)\}<\/dd>\s*\) : null/,
  'ToolRow ask card must omit Unanswered when tool.done && hasAskResult, show waiting when !tool.done, and show rejected when tool.rejected',
)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.equal((i18nSrc.match(/'convo\.ask\.waiting':/g) ?? []).length, 2, 'convo.ask.waiting must exist in both zh-CN and en')

console.log('quota-polling: all tests passed')
