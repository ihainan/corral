import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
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
// and QuotaChip gates Antigravity live refresh behind watched visibility/focus + 15-min freshness rules.
assert.match(
  convoSrc,
  /function QuotaPart\(\{ sid, session, agent \}: \{ sid: string; session: string; agent\?: 'agy' \}\) \{[\s\S]*?useRedraw\(30000\)[\s\S]*?const timer = setInterval\(\(\) => look\(false\), QUOTA_EVERY\)/,
  'context popover QuotaPart must preserve original 1-min polling while open and support agy',
)
assert.match(
  convoSrc,
  /shouldTriggerWatchedAgyLiveRefresh\(\{[\s\S]*?visible:\s*!document\.hidden,[\s\S]*?focused,[\s\S]*?lastLiveAskedAtMs:\s*agyWatchedLiveAskedAt\.get\(hostScopeKey\)/,
  'QuotaChip must gate agy live refresh on watched visibility/focus and per-host 15-min throttle',
)
assert.match(
  convoSrc,
  /askQuota\(of\.sid, of\.session, key, 'agy', true\)/,
  'QuotaChip must read cached gateway snapshot first for agy',
)
assert.match(
  convoSrc,
  /window\.addEventListener\('focus', look\)[\s\S]*?window\.removeEventListener\('focus', look\)/,
  'QuotaChip must listen and clean up window focus events to refresh immediately on return',
)
assert.match(
  convoSrc,
  /isExpired\s*\?\s*t\(kind === 'five_hour' \? 'wb\.quotaResetFiveHour' : 'wb\.quotaResetWeekly'\)/,
  'QuotaChip must display honest reset copy instead of fabricating 0% for expired windows',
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

// P1-1: Claude & multi-account AGY invalidation pub-sub emits once per newer updated_at per (provider, host) and deduplicates repeats.
const invalidated = []
const offInv = qp.onSubscriptionQuotaInvalidate((ev) => invalidated.push(ev))
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3000 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3000 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 2900 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 11, updated_at: 3060 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'agy', host_id: 11, updated_at: 4000 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'agy', host_id: 11, updated_at: 3900 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'agy', host_id: 11, updated_at: 4060 })
qp.emitSubscriptionQuotaInvalidate({ provider: 'codex', host_id: 11, updated_at: 5000 })
offInv()
assert.deepEqual(
  invalidated,
  [
    { provider: 'claude', host_id: 11, updated_at: 3000 },
    { provider: 'claude', host_id: 11, updated_at: 3060 },
    { provider: 'agy', host_id: 11, updated_at: 4000 },
    { provider: 'agy', host_id: 11, updated_at: 4060 },
  ],
  'invalidation must fire only on strictly newer updated_at for claude and agy',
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

  // P2-B: Overwriting a 3-second-old `q: 'failed'` or `read_failed: true` cache entry with a 2-hour-old
  // historical snapshot must NOT inherit the recent failed `cur.at`, keeping `at = capturedMs`.
  const recentFailed = {
    at: nowMs - 3000,
    q: 'failed',
    last: undefined,
    lastAt: undefined,
    n: 3,
    cachedOnly: false,
  }
  const overFailed = qp.buildSyncedQuotaEntry(recentFailed, ev, nowMs)
  assert.equal(overFailed.at, twoHoursAgoSec * 1000, 'failed cur.at must not leak into historical snapshot')
  assert.ok(nowMs - overFailed.at >= QUOTA_BAR_EVERY, 'overwriting recent failed cache must not suppress QuotaChip polling')

  const recentReadFailed = {
    at: nowMs - 3000,
    q: { known: true, read_failed: true, updated_at: twoHoursAgoSec },
    lastAt: twoHoursAgoSec * 1000,
    n: 4,
    cachedOnly: false,
  }
  const overReadFailed = qp.buildSyncedQuotaEntry(recentReadFailed, ev, nowMs)
  assert.equal(overReadFailed.at, twoHoursAgoSec * 1000, 'read_failed cur.at must not leak into historical snapshot')

  const recentOlderHealthy = {
    at: nowMs - 3000,
    q: { known: true, updated_at: twoHoursAgoSec - 3600 },
    lastAt: (twoHoursAgoSec - 3600) * 1000,
    n: 5,
    cachedOnly: false,
  }
  const overOlderHealthy = qp.buildSyncedQuotaEntry(recentOlderHealthy, ev, nowMs)
  assert.equal(overOlderHealthy.at, twoHoursAgoSec * 1000, 'older healthy cur.at must not override newer historical snapshot age')

  const recentSameHealthy = {
    at: nowMs - 3000,
    q: { known: true, updated_at: twoHoursAgoSec },
    lastAt: twoHoursAgoSec * 1000,
    n: 6,
    cachedOnly: false,
  }
  const overSameHealthy = qp.buildSyncedQuotaEntry(recentSameHealthy, ev, nowMs)
  assert.equal(overSameHealthy.at, nowMs - 3000, 'same-or-newer healthy snapshot keeps Math.max(cur.at, capturedMs)')
}

// P1 + P2-A: mergeQuotaSeen enforceTimestampMonotonicity toggle & Conversation.tsx askQuota / onSubscriptionQuotaInvalidate runtime behavior.
{
  const T = 1_700_020_000
  const nowMs = T * 1000
  const acctA = {
    at: nowMs,
    q: { known: true, updated_at: T, five_hour: { used: 88, resets_at: T + 3600 } },
    last: { known: true, updated_at: T, five_hour: { used: 88, resets_at: T + 3600 } },
    lastAt: nowMs,
    n: 1,
    cachedOnly: false,
  }
  const acctBIncoming = {
    at: nowMs + 1000,
    q: { known: true, updated_at: T - 300, five_hour: { used: 12, resets_at: T + 3600 } },
    last: { known: true, updated_at: T - 300, five_hour: { used: 12, resets_at: T + 3600 } },
    lastAt: (T - 300) * 1000,
    cachedOnly: false,
  }
  // Default (agy): strictly older updated_at is rejected.
  const agyMerged = qp.mergeQuotaSeen(acctA, acctBIncoming, 2)
  assert.equal(agyMerged.changed, false, 'agy default monotonicity must reject older updated_at')
  assert.equal(agyMerged.entry.q.five_hour.used, 88)

  // Multi-account claude (enforceTimestampMonotonicity: false): newer sequence n immediately adopts switched account B (12%) despite earlier updated_at.
  const claudeMerged = qp.mergeQuotaSeen(acctA, acctBIncoming, 2, { enforceTimestampMonotonicity: false })
  assert.equal(claudeMerged.changed, true, 'claude account switch with earlier updated_at must update immediately')
  assert.equal(claudeMerged.entry.q.five_hour.used, 12)
  assert.equal(claudeMerged.entry.q.updated_at, T - 300)

  // Extract Conversation.tsx's actual quota cache + invalidation + askQuota block and run end-to-end async race tests.
  const quotaStartIdx = convoFile.statements.findIndex(
    (s) => ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === 'QUOTA_EVERY'),
  )
  const quotaEndIdx = convoFile.statements.findIndex(
    (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'askQuota',
  )
  assert.ok(quotaStartIdx >= 0 && quotaEndIdx > quotaStartIdx, 'expected quota cache block through askQuota in Conversation.tsx')
  const quotaBlockSrc = convoFile.statements
    .slice(quotaStartIdx, quotaEndIdx + 1)
    .map((s) => s.getText(convoFile))
    .join('\n')

  const qpDataUrl = `data:text/javascript;base64,${Buffer.from(qpOut).toString('base64')}`
  const authListeners = new Set()
  const apiQueue = []
  globalThis.__QP_RUNTIME_API__ = (_method, path) => {
    let resolve, reject
    const promise = new Promise((res, rej) => {
      resolve = res
      reject = rej
    })
    apiQueue.push({ path, resolve, reject })
    return promise
  }
  globalThis.__QP_RUNTIME_AUTH__ = (fn) => {
    authListeners.add(fn)
    return () => authListeners.delete(fn)
  }

  const runtimeModuleSrc = `
    import {
      buildSyncedQuotaEntry,
      clearLatestSyncedQuota,
      emitSubscriptionQuotaInvalidate,
      getLatestSyncedQuota,
      mergeQuotaSeen,
      onSubscriptionQuotaInvalidate,
      onSubscriptionQuotaSync,
      shouldApplyQuotaSync,
      shouldPreserveQuotaLast,
    } from '${qpDataUrl}';
    const api = (...args) => globalThis.__QP_RUNTIME_API__(...args);
    const onAuthChange = (fn) => globalThis.__QP_RUNTIME_AUTH__(fn);
    ${quotaBlockSrc}
    export {
      quotaSeen,
      quotaAsked,
      quotaObservers,
      quotaInvalidatedFloorN,
      registerQuotaKeyMeta,
      askQuota,
      emitSubscriptionQuotaInvalidate,
    };
  `
  const { outputText: rtOut } = ts.transpileModule(runtimeModuleSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  const prevDoc = globalThis.document
  globalThis.document = { hidden: false }
  try {
    const rt = await import(`data:text/javascript;base64,${Buffer.from(rtOut).toString('base64')}`)
    const key = 's1 sess1'
    const observed = []
    rt.registerQuotaKeyMeta(key, { provider: 'claude', hostId: 77, sid: 's1', session: 'sess1' })
    const obs = { key, sid: 's1', session: 'sess1', cachedOnly: false, setSeen: (v) => observed.push(v) }
    rt.quotaObservers.add(obs)

    // Step 1: Initial read returns Claude account A (88%, updated_at = T).
    const pInit = rt.askQuota('s1', 'sess1', key)
    assert.equal(apiQueue.length, 1)
    apiQueue.shift().resolve({ known: true, updated_at: T, five_hour: { used: 88, resets_at: T + 3600 } })
    const resA = await pInit
    assert.equal(resA.q.five_hour.used, 88)

    // Step 2: Direct askQuota after switching to account B (12%, updated_at = T - 300) updates immediately.
    const pDirectB = rt.askQuota('s1', 'sess1', key)
    assert.equal(apiQueue.length, 1)
    apiQueue.shift().resolve({ known: true, updated_at: T - 300, five_hour: { used: 12, resets_at: T + 3600 } })
    const resB = await pDirectB
    assert.equal(resB.q.five_hour.used, 12, 'direct askQuota for claude must accept switched account B with earlier updated_at')
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 12)

    // Step 3: Reset cache back to account A (88%, updated_at = T), start an in-flight askQuota P1,
    // then fire emitSubscriptionQuotaInvalidate while P1 is still in flight!
    const pBackA = rt.askQuota('s1', 'sess1', key)
    apiQueue.shift().resolve({ known: true, updated_at: T, five_hour: { used: 88, resets_at: T + 3600 } })
    await pBackA
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 88)

    const pOld = rt.askQuota('s1', 'sess1', key)
    assert.equal(apiQueue.length, 1, 'old in-flight request P1 started')
    const reqOld = apiQueue.shift()

    // Invalidation arrives while P1 is in flight -> must NOT reuse P1, must launch fresh P2!
    rt.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 77, updated_at: T + 30 })
    assert.equal(rt.quotaSeen.get(key).at, 0, 'invalidation must mark existing cache stale immediately')
    assert.equal(apiQueue.length, 1, 'invalidation must launch a new request P2 instead of reusing in-flight P1')
    const reqNew = apiQueue.shift()

    // Case 3a: P1 settles BEFORE P2 with stale account A (88%) -> must NOT overwrite quotaSeen or restore at=now!
    reqOld.resolve({ known: true, updated_at: T, five_hour: { used: 88, resets_at: T + 3600 } })
    await pOld
    assert.equal(rt.quotaSeen.get(key).at, 0, 'stale pre-invalidation P1 must not overwrite cache at=0')

    // Now P2 settles with switched account B (12%, updated_at = T - 300) -> updates cache and observer!
    reqNew.resolve({ known: true, updated_at: T - 300, five_hour: { used: 12, resets_at: T + 3600 } })
    for (let i = 0; i < 6; i++) await Promise.resolve()
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 12, 'post-invalidation P2 must update cache to 12%')
    assert.equal(observed.at(-1)?.q?.five_hour?.used, 12, 'mounted observer must receive switched account 12%')

    // Case 3b: Reverse resolution order — P2 resolves FIRST (12%), then pre-invalidation P1 resolves LATE (88%).
    const pOld2 = rt.askQuota('s1', 'sess1', key)
    const reqOld2 = apiQueue.shift()
    rt.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 77, updated_at: T + 60 })
    assert.equal(apiQueue.length, 1)
    const reqNew2 = apiQueue.shift()
    reqNew2.resolve({ known: true, updated_at: T - 600, five_hour: { used: 19, resets_at: T + 3600 } })
    for (let i = 0; i < 6; i++) await Promise.resolve()
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 19)
    reqOld2.resolve({ known: true, updated_at: T + 50, five_hour: { used: 91, resets_at: T + 3600 } })
    const lateVal = await pOld2
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 19, 'late pre-invalidation P1 must never overwrite post-invalidation P2')
    assert.equal(lateVal.q.five_hour.used, 19, 'late pre-invalidation P1 resolves to current post-invalidation entry')

    // Case 3c: Hidden tab — invalidation BEFORE document.hidden check still invalidates in-flight P1 and sets at=0,
    // does NOT launch P2 while hidden, and P1 resolving while hidden does NOT refresh at to Date.now().
    const pHiddenOld = rt.askQuota('s1', 'sess1', key)
    const reqHiddenOld = apiQueue.shift()
    globalThis.document.hidden = true
    rt.emitSubscriptionQuotaInvalidate({ provider: 'claude', host_id: 77, updated_at: T + 120 })
    assert.equal(apiQueue.length, 0, 'hidden tab must not fire immediate network fetch')
    assert.equal(rt.quotaAsked.has(key), false, 'hidden tab must still drop pre-invalidation in-flight promise')
    assert.equal(rt.quotaSeen.get(key).at, 0, 'hidden tab must still mark cache stale (at=0)')
    reqHiddenOld.resolve({ known: true, updated_at: T + 100, five_hour: { used: 95, resets_at: T + 3600 } })
    await pHiddenOld
    assert.equal(rt.quotaSeen.get(key).at, 0, 'pre-invalidation P1 resolving while hidden must not refresh cache at')
    assert.equal(rt.quotaSeen.get(key).q.five_hour.used, 19, 'pre-invalidation P1 resolving while hidden must not overwrite payload')

    // Auth change clears quotaInvalidatedFloorN along with caches.
    assert.ok(rt.quotaInvalidatedFloorN.size > 0)
    for (const fn of authListeners) fn()
    assert.equal(rt.quotaInvalidatedFloorN.size, 0, 'onAuthChange must clear quotaInvalidatedFloorN')
  } finally {
    if (prevDoc === undefined) delete globalThis.document
    else globalThis.document = prevDoc
    qp.clearLatestSyncedQuota()
  }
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

  // Same-language summarize threshold lowered to 90 chars to match backend needsThoughtProcessing.
  const zhMonologue105 = '我先看看为什么分屏模式下侧栏没有自动折叠，再核对一下外层工作台宽度判断逻辑和子窗格布局边界，确认是不是按单窗格宽度算错了，接着检查对应测试有没有覆盖平板横屏尺寸，如果缺了就一并补上验证并看看有没有残留边界情况。'
  const stZhLong = tt.useThoughtTranslation(zhMonologue105, { active: false, priority: false })
  assert.equal(stZhLong.pending, true, '105-char Chinese monologue must be eligible for summarize mode (>= 90 chars)')
  const stZhShort = tt.useThoughtTranslation('先看下日志报错原因。', { active: false, priority: false })
  assert.equal(stZhShort.status, 'skipped', 'short Chinese note must still be skipped in summarize mode')

  // When config is marked stale, pending must be false until refreshed.
  tt.markTranslateConfigStale()
  const stStale = tt.useThoughtTranslation(englishThought, { active: false, priority: false })
  assert.equal(stStale.pending, false, 'pending must be false while configStale is true')
}

// P2-C, P2-D, P2-E: Behavioral SSR render tests for ToolRow (unfinished/queued asks), Thinking (streaming), and Work (showBusyInHead + lastThought).
{
  const findFn = (name) => {
    const fn = convoFile.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === name)
    assert.ok(fn, `expected function ${name} in Conversation.tsx`)
    return fn.getText(convoFile)
  }
  const thinkingSrc = findFn('Thinking')
  const toolRowSrc = findFn('ToolRow')
  const workSrc = findFn('Work')
  const thoughtTitleSrc = findFn('thoughtTitle')
  const firstLineSrc = findFn('firstLine')
  const splitRecSrc = findFn('splitRecommendedLabel')

  const uiTestState = {
    openAll: 2,
    seen: false,
    trResult: { enabled: true, mode: 'translate', status: 'idle', pending: true },
    trCalls: [],
  }
  globalThis.__QP_UI_REACT__ = React
  globalThis.__QP_UI_STATE__ = uiTestState

  const uiHarnessSrc = `
    const React = globalThis.__QP_UI_REACT__;
    const { useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } = React;
    const __st = globalThis.__QP_UI_STATE__;
    const OpenAllOf = React.createContext(0);
    const OpenSub = React.createContext(null);
    const SubReadOnlyHint = React.createContext('');
    const RunbarShown = React.createContext(false);
    const WorkStepCtx = React.createContext({ scope: 's1', agent: 'claude', waitingToolName: undefined });
    const WaitSince = React.createContext(0);
    const ConvoActiveOf = React.createContext(true);
    const useSeen = () => __st.seen;
    const useInViewport = () => __st.seen;
    const useRunWhileSeen = () => {};
    const useTick = () => 2000;
    const useThoughtTranslation = (text, opts) => {
      __st.trCalls.push({ text, opts });
      if (!text) return { enabled: __st.trResult.enabled, mode: __st.trResult.mode, status: 'idle', pending: false };
      return __st.trResult;
    };
    const t = (k) => k;
    const mac = false;
    const isTouchOnly = false;
    const SENT_SHOWN = 4;
    const partTime = new WeakMap();
    const toolShown = new Map();
    const keepShown = () => {};
    const getPartKey = (p) => p.id || p.kind || 'k';
    const toolShownStorageKey = (s, k) => s + ':' + k;
    const selectActiveStep = (steps) => {
      const busy = steps.find((p) => p.kind === 'tool' && p.tool && !p.tool.done);
      return busy ? { busy, runningParts: new Set(), queuedParts: new Set() } : null;
    };
    const collectVisibleWorkSteps = (steps, opts) => {
      const visibleSteps = steps.map((step, i) => ({
        key: 'k' + i,
        storageKey: 'sk' + i,
        hasExplicitToolId: true,
        step,
        isThinking: step.kind === 'thinking',
        isTool: step.kind === 'tool',
        isNote: false,
        tool: step.tool,
        isBusy: step === opts.busy,
      }));
      return { visibleSteps, bodySteps: visibleSteps, solo: null, soloStatus: undefined };
    };
    const deduplicateToolCalls = (tools) => tools;
    const deduplicateSubagentTools = () => [];
    const isSubagentDispatchTool = () => false;
    const isPureSubagentWorkGroup = () => false;
    const childRowTextCandidates = () => [];
    const resolveWorkHeaderText = () => ({ text: 'head', isThoughtTitle: false });
    const category = () => 'other';
    const said = () => 'said';
    const count = () => '1';
    const duration = () => '1s';
    const ms = () => 1000;
    const clip = (s) => s;
    const waitText = () => 'waiting';
    const liveText = () => 'running';
    const verbOf = () => 'ask';
    const object = (tl) => ({ text: tl.title || 'ask', code: false });
    const toolVerbLabel = () => 'Ask';
    const exitCode = () => undefined;
    const isNote = () => false;
    const noteText = () => '';
    const translateErrorLabel = () => 'err';
    const Icon = () => React.createElement('span');
    const ThinkIcon = Icon;
    const WorkIcon = Icon;
    const ChevronRight = Icon;
    const Sparkles = Icon;
    const Ban = Icon;
    const Check = Icon;
    const stepIcon = () => Icon;
    const categoryIcon = () => Icon;
    const Markdown = ({ text }) => React.createElement('div', { className: 'md-stub' }, text);
    const DefaultTranslateConsent = () => React.createElement('div', { className: 'consent-stub' });
    const LiveFigures = () => null;
    const SubagentBatch = () => null;
    const ListItem = () => null;
    const EventNote = () => null;
    const NoteParts = () => null;
    const TroubleNote = () => null;
    const ArtifactBanner = () => null;
    const shouldShowSwarmCard = () => false;
    const SwarmCard = () => null;
    const FileCard = () => null;
    const Code = ({ text }) => React.createElement('code', null, text);
    const LineCounts = () => null;
    const Hunks = () => null;
    const Diff = () => null;

    ${firstLineSrc}
    ${thoughtTitleSrc}
    ${splitRecSrc}
    ${thinkingSrc}
    ${toolRowSrc}
    ${workSrc}

    export { OpenAllOf, Thinking, ToolRow, Work, thoughtTitle };
  `
  const { outputText: uiOut } = ts.transpileModule(uiHarnessSrc, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  })
  const ui = await import(`data:text/javascript;base64,${Buffer.from(uiOut).toString('base64')}`)

  // thoughtTitle strips leading bullet and single-digit list markers without corrupting status codes or multi-digit numbers.
  assert.equal(ui.thoughtTitle('- 排查协议隔离\n- 核对独立端点'), '排查协议隔离')
  assert.equal(ui.thoughtTitle('* 检查读取屏幕接口'), '检查读取屏幕接口')
  assert.equal(ui.thoughtTitle('• 核对缓存隔离'), '核对缓存隔离')
  assert.equal(ui.thoughtTitle('1. 定位宽度计算缺陷'), '定位宽度计算缺陷')
  assert.equal(ui.thoughtTitle('2) 补齐回归测试'), '补齐回归测试')
  assert.equal(ui.thoughtTitle('401、403 均需重试。'), '401、403 均需重试。')
  assert.equal(ui.thoughtTitle('401. Unauthorized 需要重新登录'), '401. Unauthorized 需要重新登录')

  // P2-C: ToolRow asks in unfinished / queued states must NOT render convo-ask-ans is-pending ("waiting").
  const askTool = {
    id: 'ask-1',
    name: 'AskUserQuestion',
    title: 'Pick approach',
    done: false,
    asks: [{ question: 'Which option should we take?' }],
  }
  const renderToolRow = (unfinishedState) =>
    renderToStaticMarkup(
      React.createElement(
        ui.OpenAllOf.Provider,
        { value: 2 },
        React.createElement(ui.ToolRow, {
          tool: askTool,
          onCopy: () => {},
          unfinishedState,
        }),
      ),
    )
  const htmlUnfinished = renderToolRow('unfinished')
  assert.doesNotMatch(htmlUnfinished, /convo-ask-ans is-pending/, 'unfinished ask must not render waiting answer badge')
  assert.doesNotMatch(htmlUnfinished, /convo\.ask\.waiting/, 'unfinished ask must not render convo.ask.waiting')
  assert.match(htmlUnfinished, /convo\.toolNotFinished/, 'unfinished ask must still display toolNotFinished')

  const htmlQueued = renderToolRow('queued')
  assert.doesNotMatch(htmlQueued, /convo-ask-ans is-pending/, 'queued ask must not render waiting answer badge')
  assert.doesNotMatch(htmlQueued, /convo\.ask\.waiting/, 'queued ask must not render convo.ask.waiting')
  assert.match(htmlQueued, /convo\.toolQueued/, 'queued ask must still display toolQueued')

  const htmlWaiting = renderToolRow('waiting')
  assert.match(htmlWaiting, /convo-ask-ans is-pending/, 'actively waiting ask must render pending answer badge')
  assert.match(htmlWaiting, /convo\.ask\.waiting/, 'actively waiting ask must render convo.ask.waiting')

  const htmlRunning = renderToolRow('running')
  assert.match(htmlRunning, /convo-ask-ans is-pending/, 'actively running ask must render pending answer badge')

  // P2-D: Streaming Thinking must NOT show translation/summarization loading indicators even when tr.pending === true.
  const renderThinking = (streaming, mode) => {
    uiTestState.trCalls.length = 0
    uiTestState.trResult = { enabled: true, mode, status: 'idle', pending: true }
    return renderToStaticMarkup(
      React.createElement(
        ui.OpenAllOf.Provider,
        { value: 2 },
        React.createElement(ui.Thinking, {
          text: 'Streaming reasoning tokens still arriving from the model...',
          live: false,
          streaming,
        }),
      ),
    )
  }
  const htmlStreamTranslate = renderThinking(true, 'translate')
  assert.match(htmlStreamTranslate, /Streaming reasoning tokens/, 'streaming Thinking shows live raw text')
  assert.doesNotMatch(htmlStreamTranslate, /convo-thinking-status/, 'streaming Thinking must not show translate loading status')
  assert.doesNotMatch(htmlStreamTranslate, /convo-thinking-loading/, 'streaming Thinking must not show shimmer loading placeholder')
  assert.doesNotMatch(htmlStreamTranslate, /convo\.translate\.loading/, 'streaming Thinking must not render loading label')

  const htmlStreamSummarize = renderThinking(true, 'summarize')
  assert.doesNotMatch(htmlStreamSummarize, /convo-thinking-summary/, 'streaming Thinking in summarize mode must not render premature summary box')
  assert.doesNotMatch(htmlStreamSummarize, /convo\.translate\.summarizing/, 'streaming Thinking must not render summarizing label')

  const htmlDoneTranslate = renderThinking(false, 'translate')
  assert.match(htmlDoneTranslate, /convo-thinking-loading/, 'non-streaming Thinking with pending=true hides raw English behind shimmer')
  assert.match(htmlDoneTranslate, /convo\.translate\.loading/, 'non-streaming Thinking with pending=true shows loading status')

  // P2-E: Collapsed Work with showBusyInHead=true and completed lastThought still translates lastThought with zero frame-1 English flash.
  const workItem = {
    key: 'w1',
    live: true,
    moving: false, // waiting on user -> showBusyInHead=true
    steps: [
      { id: 'th-1', kind: 'thinking', text: 'Checking why collapsed Work flashed raw English while waiting.' },
      { id: 'tl-1', kind: 'tool', tool: { id: 'tl-1', name: 'Bash', title: 'run test', done: true } },
      { id: 'tl-2', kind: 'tool', tool: { id: 'tl-2', name: 'AskUserQuestion', title: 'confirm', done: false } },
    ],
  }
  uiTestState.seen = false
  uiTestState.trCalls.length = 0
  uiTestState.trResult = { enabled: true, mode: 'summarize', status: 'idle', pending: true }
  const htmlWorkFrame1 = renderToStaticMarkup(
    React.createElement(ui.Work, { it: workItem, open: false, onToggle: () => {}, onCopy: () => {} }),
  )
  assert.equal(
    uiTestState.trCalls.at(-1)?.text,
    'Checking why collapsed Work flashed raw English while waiting.',
    'collapsed Work with showBusyInHead=true must pass lastThought.text to useThoughtTranslation',
  )
  assert.match(htmlWorkFrame1, /convo-work-said convo-thinking-head-loading/, 'frame 1 must apply loading style to collapsed lastThought')
  assert.match(htmlWorkFrame1, /convo\.translate\.summarizing/, 'frame 1 must render summarizing placeholder instead of raw English')
  assert.doesNotMatch(htmlWorkFrame1, /Checking why collapsed Work/, 'frame 1 must never flash raw English in collapsed lastThought')

  uiTestState.seen = true
  uiTestState.trResult = { enabled: true, mode: 'summarize', status: 'done', pending: false, text: '排查折叠工作组英文闪烁问题' }
  const htmlWorkDone = renderToStaticMarkup(
    React.createElement(ui.Work, { it: workItem, open: false, onToggle: () => {}, onCopy: () => {} }),
  )
  assert.match(htmlWorkDone, /排查折叠工作组英文闪烁问题/, 'collapsed Work with showBusyInHead=true renders translated lastThought when done')
  assert.doesNotMatch(htmlWorkDone, /Checking why collapsed Work/, 'translated lastThought must not expose raw English')
}

// 6. Conversation.tsx & Subscriptions.tsx invariants for Round 1-4 fixes.
assert.match(convoSrc, /onSubscriptionQuotaSync\(\(ev\) =>/, 'Conversation.tsx must subscribe to host-scoped agy quota sync events')
assert.match(convoSrc, /onSubscriptionQuotaInvalidate\(\(ev\) =>/, 'Conversation.tsx must subscribe to claude invalidation events')
assert.match(convoSrc, /mergeQuotaSeen\(/, 'Conversation.tsx must share mergeQuotaSeen across askQuota and subscription sync')
assert.match(convoSrc, /buildSyncedQuotaEntry<Quota>\(/, 'Conversation.tsx must use buildSyncedQuotaEntry to preserve capture age and cachedOnly=true')
assert.match(convoSrc, /function Thinking\([\s\S]*?const wantOpen = openAll >= 2/, 'Thinking must expand at openAll >= 2')
assert.match(convoSrc, /const isTranslating = !isStreaming && \(tr\.status === 'loading' \|\| !!tr\.pending\)/, 'Thinking must hide raw English when tr.pending is true (excluding streaming)')
assert.match(convoSrc, /const usingHeadThought = !showBusyInHead && !!thought/, 'Work preview must distinguish head thought from collapsed lastThought')
assert.match(convoSrc, /const previewLoading =\s*\(usingHeadThought \? !thoughtStreaming : true\) &&\s*!!previewThoughtText &&\s*previewTr\.enabled &&\s*\(previewTr\.status === 'loading' \|\| !!previewTr\.pending\)/, 'Work preview must hide raw English when previewTr.pending is true including showBusyInHead + lastThought')
assert.match(convoSrc, /className="convo-thinking-loading"/, 'Thinking must render shimmer placeholder while translating/summarizing')
assert.match(convoSrc, /function ArtifactBanner\(/, 'Conversation.tsx must render first-class ArtifactBanner for artifact metadata')
assert.match(convoSrc, /const hasAsks = Array\.isArray\(tool\.asks\) && tool\.asks\.length > 0[\s\S]*?const more = hasAsks\s*\?\s*false/, 'ask_question must exclude tool.detail from raw <pre> when tool.asks is present')
// P2-4: Single waiting banner that remains visible in vertical split (.is-split-col) with collapsed sidebar (!sideShown).
assert.match(convoSrc, /if \(!side \|\| !rows\.length \|\| !waitingOthers\.length\) return null/, '.convo-other-waiting must render regardless of sideShown so .is-split.is-split-col + !sideShown still shows a banner')
assert.match(convoSrc, /\{!\(side && rows\.length > 0\) && !sideShown && waitingOthers\.length > 0 && \(/, '.convo-nudge must be suppressed whenever side && rows.length > 0 drives .convo-other-waiting')
// P2-5 + P2-C: Completed Codex request_user_input_async with tool.result and no tool.answers must NOT show Unanswered; unfinished/queued must NOT show waiting.
assert.match(convoSrc, /const hasAskResult = !!\(result && result\.trim\(\)\)/, 'ToolRow must detect non-empty tool.result for completed ask tools without tool.answers')
assert.match(
  convoSrc,
  /tool\.rejected \? \(\s*<dd className="convo-ask-ans is-unanswered">\{t\('convo\.toolRejected'\)\}<\/dd>\s*\) : !tool\.done \? \(\s*unfinishedState !== 'unfinished' && unfinishedState !== 'queued' \? \(\s*<dd className="convo-ask-ans is-pending">\{t\('convo\.ask\.waiting'\)\}<\/dd>\s*\) : null\s*\) : !hasAskResult \? \(\s*<dd className="convo-ask-ans is-unanswered">\{t\('ask\.notAnswered'\)\}<\/dd>\s*\) : null/,
  'ToolRow ask card must omit Unanswered when tool.done && hasAskResult, omit waiting when unfinished/queued, show waiting when active, and show rejected when tool.rejected',
)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
assert.equal((i18nSrc.match(/'convo\.ask\.waiting':/g) ?? []).length, 2, 'convo.ask.waiting must exist in both zh-CN and en')

// 7. P1-2 simulated-clock regression test for real QuotaChip in Conversation.tsx:
//    After initial empty-cache active refresh (cachedOnly=false) succeeds at t=0,
//    subsequent ?cached=1 responses returning the same updated_at leave quotaSeen.at at t0
//    (because mergeQuotaSeen protects cachedOnly=false), yet QuotaChip MUST throttle
//    ?cached=1 strictly to minute 5 and minute 10 across 15 minutes of 1-min ticks + focus events.
{
  const quotaStartIdx = convoFile.statements.findIndex(
    (s) => ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === 'QUOTA_EVERY'),
  )
  const quotaEndIdx = convoFile.statements.findIndex(
    (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'askQuota',
  )
  const barEveryStmt = convoFile.statements.find(
    (s) => ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === 'QUOTA_BAR_EVERY'),
  )
  const quotaChipFn = convoFile.statements.find(
    (s) => ts.isFunctionDeclaration(s) && s.name?.text === 'QuotaChip',
  )
  assert.ok(quotaStartIdx >= 0 && quotaEndIdx > quotaStartIdx && barEveryStmt && quotaChipFn)

  const quotaBlockSrc = convoFile.statements
    .slice(quotaStartIdx, quotaEndIdx + 1)
    .map((s) => s.getText(convoFile))
    .join('\n')
  const qpDataUrl = `data:text/javascript;base64,${Buffer.from(qpOut).toString('base64')}`

  const p12Src = `
    import {
      buildSyncedQuotaEntry,
      clearLatestSyncedQuota,
      emitSubscriptionQuotaInvalidate,
      emitSubscriptionQuotaSync,
      formatShortAccountPrefix,
      getLatestSyncedQuota,
      mergeQuotaSeen,
      onSubscriptionQuotaInvalidate,
      onSubscriptionQuotaSync,
      pickMostUsedQuotaWindow,
      shouldApplyQuotaSync,
      shouldPreserveQuotaLast,
      shouldProbeUnknownAgyBinding,
      shouldFetchAgyChipCache,
      shouldRenderAgyChipWithoutWindows,
      shouldShowAgyChipAccountPrefix,
      shouldTriggerWatchedAgyLiveRefresh,
    } from '${qpDataUrl}';
    const TriangleAlert = () => null;
    const React = globalThis.__P12_REACT__;
    const { useState, useEffect, useLayoutEffect, useRef } = globalThis.__P12_HOOKS__;
    const createPortal = (node) => node;
    const computeQuotaPopPos = () => ({ left: 12, bottom: 40 });
    const useRedraw = () => {};
    const api = (...args) => globalThis.__P12_API__(...args);
    const onAuthChange = (fn) => globalThis.__P12_AUTH__(fn);
    const quotaWindowCapturedAt = (wAt, fallback) => (wAt && wAt > 0 ? wAt : fallback ?? 0);
    const isSubscriptionStale = () => false;
    const subscriptionWindowForecast = () => ({ status: 'none' });
    const effectiveWindowTone = (tone) => tone;
    const formatForecastSummary = () => null;
    const quotaTone = () => '';
    const untilShort = () => '';
    const quotaClock = () => '';
    const openSettingsModal = () => {};
    const StatusItem = () => null;
    const LazyDialogSlot = ({ children }) => children;
    const AgentIcon = () => null;
    const LazyQuotaChipPopover = Object.assign(() => null, { reset: () => {} });
    const globalSubsCache = null;
    const t = (k) => k;
    const getLang = () => 'en';
    ${quotaBlockSrc}
    ${barEveryStmt.getText(convoFile)}
    ${quotaChipFn.getText(convoFile)}
    export { QuotaChip, quotaSeen, agyChipCacheCheckedAt, agyWatchedLiveAskedAt };
  `
  const { outputText: p12Out } = ts.transpileModule(p12Src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  })

  const realDateNow = Date.now
  const realSetInterval = globalThis.setInterval
  const realClearInterval = globalThis.clearInterval
  const prevDoc = globalThis.document
  const prevWin = globalThis.window

  let fakeNow = 1_700_000_000_000
  const t0 = fakeNow
  const t0Sec = Math.floor(t0 / 1000)
  const intervals = new Map()
  let nextIntervalId = 1
  const docListeners = new Map()
  const winListeners = new Map()
  const authListeners = new Set()
  const apiCalls = []
  let hasLiveSnapshot = false

  const hookStates = []
  const hookEffects = []
  let sIdx = 0
  globalThis.__P12_REACT__ = React
  globalThis.__P12_HOOKS__ = {
    useState(init) {
      const i = sIdx++
      if (i >= hookStates.length) hookStates.push(typeof init === 'function' ? init() : init)
      return [
        hookStates[i],
        (v) => {
          hookStates[i] = typeof v === 'function' ? v(hookStates[i]) : v
        },
      ]
    },
    useEffect(fn) {
      hookEffects.push(fn)
    },
    useLayoutEffect(fn) {
      hookEffects.push(fn)
    },
    useRef(init) {
      const i = sIdx++
      if (i >= hookStates.length) hookStates.push({ current: init })
      return hookStates[i]
    },
  }
  globalThis.__P12_AUTH__ = (fn) => {
    authListeners.add(fn)
    return () => authListeners.delete(fn)
  }
  globalThis.__P12_API__ = (_method, path) => {
    const isCached = path.includes('cached=1')
    apiCalls.push({ atMs: fakeNow, minOffset: (fakeNow - t0) / 60_000, cached: isCached, path })
    if (isCached && !hasLiveSnapshot) {
      return Promise.resolve({ known: false })
    }
    hasLiveSnapshot = true
    return Promise.resolve({
      known: true,
      updated_at: t0Sec,
      plan: 'Google AI Ultra',
      groups: [
        {
          name: 'Gemini Models',
          five_hour: { used: 35, resets_at: t0Sec + 3600, at: t0Sec },
          weekly: { used: 20, resets_at: t0Sec + 86400, at: t0Sec },
        },
      ],
    })
  }

  Date.now = () => fakeNow
  globalThis.setInterval = (fn, ms) => {
    const id = nextIntervalId++
    intervals.set(id, { fn, ms })
    return id
  }
  globalThis.clearInterval = (id) => {
    intervals.delete(id)
  }
  globalThis.document = {
    hidden: false,
    hasFocus: () => true,
    addEventListener: (type, fn) => {
      let s = docListeners.get(type)
      if (!s) {
        s = new Set()
        docListeners.set(type, s)
      }
      s.add(fn)
    },
    removeEventListener: (type, fn) => docListeners.get(type)?.delete(fn),
  }
  globalThis.window = {
    addEventListener: (type, fn) => {
      let s = winListeners.get(type)
      if (!s) {
        s = new Set()
        winListeners.set(type, s)
      }
      s.add(fn)
    },
    removeEventListener: (type, fn) => winListeners.get(type)?.delete(fn),
  }

  const flushMicrotasks = async () => {
    await new Promise((r) => setImmediate(r))
    await new Promise((r) => setImmediate(r))
  }
  const fireFocus = async () => {
    for (const fn of [...(winListeners.get('focus') ?? [])]) fn()
    await flushMicrotasks()
  }
  const fireIntervals = async () => {
    for (const { fn } of [...intervals.values()]) fn()
    await flushMicrotasks()
  }

  try {
    const p12 = await import(`data:text/javascript;base64,${Buffer.from(p12Out).toString('base64')}`)
    const key = 's-agy sess-agy agy'

    // Mount QuotaChip at t = 0: initial ?cached=1 returns { known: false } -> triggers active refresh (cachedOnly=false).
    sIdx = 0
    hookEffects.length = 0
    p12.QuotaChip({ of: { sid: 's-agy', session: 'sess-agy', agent: 'agy', hostId: 88 } })
    const cleanups = hookEffects.map((fn) => fn()).filter((c) => typeof c === 'function')
    await flushMicrotasks()

    assert.equal(apiCalls.length, 2, 'initial mount should do 1 cached=1 check + 1 live refresh when cache empty')
    assert.equal(apiCalls[0].cached, true)
    assert.equal(apiCalls[1].cached, false)
    assert.equal(p12.quotaSeen.get(key)?.cachedOnly, false, 'active refresh must store cachedOnly=false')
    assert.equal(p12.quotaSeen.get(key)?.at, t0)

    apiCalls.length = 0

    // Simulate minutes 1..14 with 1-min setInterval ticks AND multiple focus events per minute.
    for (let m = 1; m <= 14; m++) {
      fakeNow = t0 + m * 60_000
      await fireIntervals()
      // Focus events at +10s and +35s inside each minute must NOT trigger extra ?cached=1 requests.
      fakeNow = t0 + m * 60_000 + 10_000
      await fireFocus()
      fakeNow = t0 + m * 60_000 + 35_000
      await fireFocus()
    }

    const cachedMinutes = apiCalls.filter((c) => c.cached).map((c) => c.minOffset)
    const liveMinutes = apiCalls.filter((c) => !c.cached).map((c) => c.minOffset)
    assert.deepEqual(
      cachedMinutes,
      [5, 10],
      `P1-2: ?cached=1 must fire strictly at minutes 5 and 10 over 1..14m (got ${JSON.stringify(cachedMinutes)})`,
    )
    assert.deepEqual(liveMinutes, [], 'no live refresh should fire before 15m throttle elapses')
    assert.equal(p12.quotaSeen.get(key)?.cachedOnly, false, 'mergeQuotaSeen must keep cachedOnly=false untouched')
    assert.equal(p12.quotaSeen.get(key)?.at, t0, 'mergeQuotaSeen must keep original active probe timestamp untouched')
    assert.equal(p12.agyChipCacheCheckedAt.get(key), t0 + 10 * 60_000, 'agyChipCacheCheckedAt must track latest cache check')

    // onAuthChange clears agyChipCacheCheckedAt.
    for (const fn of authListeners) fn()
    assert.equal(p12.agyChipCacheCheckedAt.size, 0, 'onAuthChange must clear agyChipCacheCheckedAt')

    for (const c of cleanups) c()
  } finally {
    Date.now = realDateNow
    globalThis.setInterval = realSetInterval
    globalThis.clearInterval = realClearInterval
    if (prevDoc === undefined) delete globalThis.document
    else globalThis.document = prevDoc
    if (prevWin === undefined) delete globalThis.window
    else globalThis.window = prevWin
    delete globalThis.__P12_REACT__
    delete globalThis.__P12_HOOKS__
    delete globalThis.__P12_API__
    delete globalThis.__P12_AUTH__
    qp.clearLatestSyncedQuota()
  }
}

console.log('quota-polling: all tests passed')
