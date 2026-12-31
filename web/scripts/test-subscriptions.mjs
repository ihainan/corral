import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/subscriptions.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  SUBSCRIPTION_STALE_SEC,
  SUBSCRIPTION_POLL_EVERY_MS,
  SUBSCRIPTION_POLL_MAX_MS,
  SUBSCRIPTION_PROVIDER_ORDER,
  FORECAST_MIN_ELAPSED_FRAC,
  FORECAST_MIN_USED_PCT,
  FORECAST_WARN_PCT,
  FORECAST_EXHAUST_PCT,
  hasRefreshingSubscriptions,
  startSubscriptionRefreshPoll,
  isSubscriptionStale,
  isSubscriptionUnfetched,
  validWeeklyScoped,
  scopedAllowancePct,
  formatCreditsAmount,
  subscriptionCreditsState,
  refreshCooldownRemaining,
  formatCooldownShort,
  formatRefreshWaitButton,
  subscriptionRefreshCooldownMinutes,
  formatResetCountdown,
  forecastWindowDurationSec,
  quotaWindowCapturedAt,
  subscriptionWindowForecast,
  effectiveWindowTone,
  formatForecastExhaustTime,
  formatForecastSummary,
  formatRefreshAllSummary,
  mergeSubscriptionItems,
  applyAuthoritativeHiddenItem,
  subscriptionWindowDetailMode,
  subscriptionWindowState,
  providerDisplayName,
  providerIconProgram,
  subscriptionHostsSummary,
  dedupedSubscriptionAccountLabel,
  subscriptionPrimaryHost,
  subscriptionRefreshButtonState,
  subscriptionSourceCopy,
  subscriptionUpdateMode,
  subscriptionRefreshResultToastKey,
  subscriptionRefreshErrorKey,
  subscriptionBackgroundErrorKey,
  sortSubscriptions,
  refreshableSubscriptions,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const now = 1800000000

// Staleness threshold: <= 24h fresh, > 24h stale (strictly greater than 24 hours).
assert.equal(isSubscriptionStale(now - 3600, now), false)
assert.equal(isSubscriptionStale(now - SUBSCRIPTION_STALE_SEC + 1, now), false)
assert.equal(isSubscriptionStale(now - SUBSCRIPTION_STALE_SEC, now), false)
assert.equal(isSubscriptionStale(now - SUBSCRIPTION_STALE_SEC - 1, now), true)
assert.equal(isSubscriptionStale(0, now), true)

// Cooldown remaining and formatting.
assert.equal(refreshCooldownRemaining(undefined, now), 0)
assert.equal(refreshCooldownRemaining(now - 5, now), 0)
assert.equal(refreshCooldownRemaining(now + 125, now), 125)
assert.equal(formatCooldownShort(125, 'zh-CN'), '2 分 5 秒')
assert.equal(formatCooldownShort(125, 'en'), '2m 5s')
assert.equal(formatCooldownShort(300, 'en'), '5m')

// Refresh wait button copy ("how long until next refresh") and provider cooldown cadence.
assert.equal(formatRefreshWaitButton(0, 'zh-CN'), '')
assert.equal(formatRefreshWaitButton(-10, 'en'), '')
assert.equal(formatRefreshWaitButton(45, 'zh-CN'), '45 秒后可刷新')
assert.equal(formatRefreshWaitButton(45, 'en'), 'Wait 45s')
assert.equal(formatRefreshWaitButton(900, 'zh-CN'), '15 分钟后可刷新')
assert.equal(formatRefreshWaitButton(900, 'en'), 'Wait 15m')
assert.equal(formatRefreshWaitButton(865, 'zh-CN'), '14 分 25 秒后可刷新')
assert.equal(formatRefreshWaitButton(865, 'en'), 'Wait 14m 25s')
assert.equal(subscriptionRefreshCooldownMinutes('agy'), 15)
assert.equal(subscriptionRefreshCooldownMinutes('claude'), 5)
assert.equal(subscriptionRefreshCooldownMinutes('opencode'), 5)

// Reset countdown formatting.
assert.equal(formatResetCountdown(now + 37 * 3600, now, 'en'), '1d 13h')
assert.equal(formatResetCountdown(now + 37 * 3600, now, 'zh-CN'), '1 天 13 小时')
assert.equal(formatResetCountdown(now + 45, now, 'en'), '<1m')

// Window state tone: warn >= 80, danger >= 95, stale/expired always muted as 'stale'.
assert.deepEqual(subscriptionWindowState({ used: 50, resets_at: now + 3600 }, now, false), { usedPct: 50, expired: false, tone: '' })
assert.deepEqual(subscriptionWindowState({ used: 82, resets_at: now + 3600 }, now, false), { usedPct: 82, expired: false, tone: 'warn' })
assert.deepEqual(subscriptionWindowState({ used: 97, resets_at: now + 3600 }, now, false), { usedPct: 97, expired: false, tone: 'danger' })
assert.deepEqual(subscriptionWindowState({ used: 97, resets_at: now + 3600 }, now, true), { usedPct: 97, expired: false, tone: 'stale' })
assert.deepEqual(subscriptionWindowState({ used: 90, resets_at: now - 10 }, now, false), { usedPct: 90, expired: true, tone: 'stale' })

// Provider display & icons.
assert.equal(providerDisplayName('claude'), 'Claude Code')
assert.equal(providerDisplayName('codex'), 'Codex')
assert.equal(providerDisplayName('agy'), 'Antigravity')
assert.equal(providerDisplayName('devin'), 'Devin')
assert.equal(providerDisplayName('opencode'), 'OpenCode')
assert.equal(providerIconProgram('agy'), 'antigravity')
assert.equal(providerIconProgram('devin'), 'devin')
assert.equal(providerIconProgram('opencode'), 'opencode')

// Unfetched refresh-only placeholder detection & fixed sorting order (agent order, then account;
// refreshing or becoming stale/unfetched must never move cards).
assert.equal(isSubscriptionUnfetched({ updated_at: 0, quota: { known: false } }), true)
assert.equal(isSubscriptionUnfetched({ updated_at: now - 60, quota: { known: true } }), false)
assert.equal(isSubscriptionUnfetched({ updated_at: 0 }), false)
assert.deepEqual([...SUBSCRIPTION_PROVIDER_ORDER], ['claude', 'codex', 'opencode', 'devin', 'agy'])

const sortedWithUnfetched = sortSubscriptions(
  [
    { provider: 'devin', account_key: 'fresh', updated_at: now - 60, quota: { known: true } },
    { provider: 'agy', account_key: 'agy-1', updated_at: now - 10, quota: { known: true } },
    { provider: 'opencode', account_key: 'host:1', updated_at: 0, quota: { known: false } },
    { provider: 'claude', account_key: 'stale', updated_at: now - SUBSCRIPTION_STALE_SEC - 10, quota: { known: true } },
    { provider: 'codex', account_key: 'codex-1', updated_at: now - 500, quota: { known: true } },
  ],
  now,
)
assert.deepEqual(
  sortedWithUnfetched.map((x) => x.account_key),
  ['stale', 'codex-1', 'host:1', 'fresh', 'agy-1'],
)

// Weekly scoped validation and allowance formatting.
const scoped = validWeeklyScoped([
  { name: 'Fable', used: 0, resets_at: now + 3600, is_active: false, allowance_percent_of_weekly: 50 },
  { name: '', used: 10, resets_at: now + 3600 },
  { name: 'InvalidPct', used: 150, resets_at: now + 3600 },
])
assert.equal(scoped.length, 1)
assert.equal(scoped[0].name, 'Fable')
assert.equal(scopedAllowancePct(scoped[0]), 50)
assert.equal(scopedAllowancePct({ allowance_percent_of_weekly: 0 }), undefined)
assert.equal(scopedAllowancePct({ allowance_percent_of_weekly: undefined }), undefined)

// Credits amount formatting and state calculation.
assert.equal(formatCreditsAmount({ used: 12.5, limit: 50, unit: 'ACU' }), '12.5 / 50 ACU')
assert.equal(formatCreditsAmount({ used: 8.25, limit: 100, unit: 'USD' }), '$8.25 / $100')
assert.deepEqual(subscriptionCreditsState({ used: 42, limit: 50, unit: 'ACU', resets_at: now + 3600 }, now, false), {
  usedPct: 84,
  expired: false,
  tone: 'warn',
})

// Host deduplication with primary host first.
assert.deepEqual(
  subscriptionHostsSummary({
    host_name: 'box-b',
    hosts: [
      { host_id: 1, host_name: 'box-a', seen_at: 10 },
      { host_id: 2, host_name: 'box-b', seen_at: 20 },
      { host_id: 3, host_name: 'box-a', seen_at: 5 },
    ],
  }),
  ['box-b', 'box-a'],
)

// Sorting: fixed provider order (claude -> codex -> opencode -> devin -> agy), then strictly by account_key;
// updating updated_at OR account_label (display name) must never jump card position.
const beforeRefresh = sortSubscriptions([
  { provider: 'agy', account_key: 'fresh-new', updated_at: now - 60 },
  { provider: 'claude', account_key: 'b-key', account_label: 'aaa@example.com', updated_at: now - SUBSCRIPTION_STALE_SEC * 3 },
  { provider: 'codex', account_key: 'fresh-old', updated_at: now - 600 },
  { provider: 'claude', account_key: 'a-key', account_label: 'zzz@example.com', updated_at: now - SUBSCRIPTION_STALE_SEC - 10 },
])
assert.deepEqual(
  beforeRefresh.map((x) => x.account_key),
  ['a-key', 'b-key', 'fresh-old', 'fresh-new'],
  'within the same agent, cards must sort strictly by account_key regardless of account_label',
)
const afterLabelChange = sortSubscriptions(
  beforeRefresh.map((x) =>
    x.account_key === 'a-key' ? { ...x, account_label: 'a-renamed@example.com' } : x.account_key === 'fresh-new' ? { ...x, updated_at: now } : x,
  ),
)
assert.deepEqual(
  afterLabelChange.map((x) => x.account_key),
  beforeRefresh.map((x) => x.account_key),
  'refreshing an account or changing its display label must never jump its position in the list',
)

// Manual refresh error code mapping.
assert.equal(subscriptionRefreshErrorKey('account_changed'), 'subs.accountChanged')
assert.equal(subscriptionRefreshErrorKey('host_offline'), 'subs.hostOfflineHint')
assert.equal(subscriptionRefreshErrorKey('opencode_not_running'), 'subs.opencodeNotRunning')
assert.equal(subscriptionRefreshErrorKey('opencode_unsupported'), 'subs.opencodeUnsupported')
assert.equal(subscriptionRefreshErrorKey('refresh_failed'), 'subs.refreshFailedManual')
assert.equal(subscriptionRefreshErrorKey('other_unknown'), null)

// Limited flag escalates window tone to danger when not expired or stale.
assert.deepEqual(subscriptionWindowState({ used: 50, resets_at: now + 3600, limited: true }, now, false), {
  usedPct: 50,
  expired: false,
  tone: 'danger',
})

// Background refresh detection & polling policy (3s interval, 40s max, stop on done/hidden/unmount).
assert.equal(SUBSCRIPTION_POLL_EVERY_MS, 3000)
assert.equal(SUBSCRIPTION_POLL_MAX_MS, 40000)
assert.equal(hasRefreshingSubscriptions(null), false)
assert.equal(hasRefreshingSubscriptions({ items: [] }), false)
assert.equal(hasRefreshingSubscriptions({ refreshing: true, items: [] }), true)
assert.equal(hasRefreshingSubscriptions({ items: [{ refreshing: false }, { refreshing: true }] }), true)
assert.equal(hasRefreshingSubscriptions({ items: [{ refreshing: false }] }), false)

function makePollHarness({ hidden = false, nowMs = 1_000_000 } = {}) {
  let curNow = nowMs
  let isHidden = hidden
  let nextTimerId = 1
  const timers = new Map()
  const visListeners = new Set()

  const setTimer = (fn, ms) => {
    const id = nextTimerId++
    timers.set(id, { fn, at: curNow + ms })
    return id
  }
  const clearTimer = (id) => {
    timers.delete(id)
  }
  const advance = async (ms) => {
    const target = curNow + ms
    while (true) {
      let dueId = null
      let dueEntry = null
      for (const [id, ent] of timers) {
        if (ent.at <= target && (!dueEntry || ent.at < dueEntry.at)) {
          dueId = id
          dueEntry = ent
        }
      }
      if (!dueEntry) break
      curNow = dueEntry.at
      timers.delete(dueId)
      dueEntry.fn()
      await Promise.resolve()
      await Promise.resolve()
    }
    curNow = target
  }
  const setHidden = (v) => {
    isHidden = v
    for (const fn of visListeners) fn()
  }

  return {
    timers,
    visListeners,
    setTimer,
    clearTimer,
    advance,
    setHidden,
    isHidden: () => isHidden,
    addVisibilityListener: (fn) => {
      visListeners.add(fn)
      return () => visListeners.delete(fn)
    },
    now: () => curNow,
  }
}

// 1. Inactive does nothing.
{
  const h = makePollHarness()
  let polls = 0
  const stop = startSubscriptionRefreshPoll({
    active: false,
    onPoll: async () => {
      polls++
      return true
    },
    isHidden: h.isHidden,
    addVisibilityListener: h.addVisibilityListener,
    setTimer: h.setTimer,
    clearTimer: h.clearTimer,
    now: h.now,
  })
  await h.advance(10_000)
  assert.equal(polls, 0)
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
  stop()
}

// 2. Polls every 3s while visible and stops immediately once no items are refreshing.
{
  const h = makePollHarness()
  let polls = 0
  let stopped = 0
  startSubscriptionRefreshPoll({
    active: true,
    onPoll: async () => {
      polls++
      return polls < 3
    },
    onStop: () => stopped++,
    isHidden: h.isHidden,
    addVisibilityListener: h.addVisibilityListener,
    setTimer: h.setTimer,
    clearTimer: h.clearTimer,
    now: h.now,
  })
  await h.advance(2999)
  assert.equal(polls, 0)
  await h.advance(1)
  assert.equal(polls, 1)
  await h.advance(3000)
  assert.equal(polls, 2)
  await h.advance(3000)
  assert.equal(polls, 3)
  assert.equal(stopped, 1)
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
  await h.advance(15_000)
  assert.equal(polls, 3, 'must not poll after refreshing clears')
}

// 3. Caps polling at 40s even if server still reports refreshing=true.
{
  const h = makePollHarness()
  let polls = 0
  let stopped = 0
  startSubscriptionRefreshPoll({
    active: true,
    onPoll: async () => {
      polls++
      return true
    },
    onStop: () => stopped++,
    isHidden: h.isHidden,
    addVisibilityListener: h.addVisibilityListener,
    setTimer: h.setTimer,
    clearTimer: h.clearTimer,
    now: h.now,
  })
  await h.advance(60_000)
  assert.equal(polls, 13, 'floor(39000/3000) = 13 polls before 40s cap')
  assert.equal(stopped, 1, 'must invoke onStop at 40s cap')
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
}

// 4. Page hidden stops polling (0 requests while hidden); resumes if visible again before 40s, stops if past 40s.
{
  const h = makePollHarness()
  let polls = 0
  let stopped = 0
  startSubscriptionRefreshPoll({
    active: true,
    onPoll: async () => {
      polls++
      return true
    },
    onStop: () => stopped++,
    isHidden: h.isHidden,
    addVisibilityListener: h.addVisibilityListener,
    setTimer: h.setTimer,
    clearTimer: h.clearTimer,
    now: h.now,
  })
  await h.advance(3000)
  assert.equal(polls, 1)
  h.setHidden(true)
  assert.equal(h.timers.size, 0, 'hiding page must clear scheduled poll timer')
  await h.advance(15_000)
  assert.equal(polls, 1, 'must not poll while page is hidden')
  h.setHidden(false)
  await h.advance(3000)
  assert.equal(polls, 2, 'resumes polling when visible again within 40s')
  h.setHidden(true)
  await h.advance(30_000) // total elapsed > 40s
  h.setHidden(false)
  assert.equal(stopped, 1, 'returning after 40s cap stops immediately')
  assert.equal(polls, 2, 'no extra poll after 40s cap')
}

// 5. Unmount cleanup cancels timers and listeners immediately.
{
  const h = makePollHarness()
  let polls = 0
  const stop = startSubscriptionRefreshPoll({
    active: true,
    onPoll: async () => {
      polls++
      return true
    },
    isHidden: h.isHidden,
    addVisibilityListener: h.addVisibilityListener,
    setTimer: h.setTimer,
    clearTimer: h.clearTimer,
    now: h.now,
  })
  stop()
  await h.advance(10_000)
  assert.equal(polls, 0)
  assert.equal(h.timers.size, 0)
  assert.equal(h.visListeners.size, 0)
}

// 6. Stale window detail mode: expired -> 'expired'; stale with future reset -> 'stale' (no countdown);
//    fresh with future reset -> 'countdown'; fresh without reset -> 'no_reset'.
assert.equal(subscriptionWindowDetailMode(now - 60, now, false), 'expired')
assert.equal(subscriptionWindowDetailMode(now - 60, now, true), 'expired')
assert.equal(subscriptionWindowDetailMode(now + 3600, now, true), 'stale')
assert.equal(subscriptionWindowDetailMode(0, now, true), 'stale')
assert.equal(subscriptionWindowDetailMode(now + 3600, now, false), 'countdown')
assert.equal(subscriptionWindowDetailMode(0, now, false), 'no_reset')

// 7. Primary host resolution for offline open-host links.
assert.deepEqual(
  subscriptionPrimaryHost({ host_id: 101, host_name: 'box-101', hosts: [{ host_id: 102, host_name: 'box-102', seen_at: 10 }] }),
  { hostId: 101, hostName: 'box-101' },
)
assert.deepEqual(
  subscriptionPrimaryHost({ host_id: 0, host_name: '', hosts: [{ host_id: 102, host_name: 'box-102', seen_at: 10 }] }),
  { hostId: 102, hostName: 'box-102' },
)
assert.equal(subscriptionPrimaryHost({ host_id: 0, host_name: '', hosts: [] }), null)

// 8. Merged footer source copy (no duplicate top-right cache/log labels).
assert.deepEqual(subscriptionSourceCopy('devin', ['101']), { key: 'subs.fromDevinCache', host: '101' })
assert.deepEqual(subscriptionSourceCopy('devin', []), { key: 'subs.fromDevinCacheGeneric' })
assert.deepEqual(subscriptionSourceCopy('codex', ['101', '102']), { key: 'subs.fromCodexLogs', host: '101 · 102' })
assert.deepEqual(subscriptionSourceCopy('codex', []), { key: 'subs.fromCodexLogsGeneric' })
assert.deepEqual(subscriptionSourceCopy('opencode', ['101']), { key: 'subs.fromHost', host: '101' })
assert.equal(subscriptionSourceCopy('opencode', []), null)

// 9. Manual refresh toast (C49), per-provider update modes (C48), refreshable selection, & background error inline status.
assert.equal(subscriptionRefreshResultToastKey('devin', true), 'subs.devinUnchanged')
assert.equal(subscriptionRefreshResultToastKey('devin', false), 'subs.refreshed')
assert.equal(subscriptionRefreshResultToastKey('claude', true), 'subs.unchanged')
assert.equal(subscriptionRefreshResultToastKey('claude', false), 'subs.refreshed')
assert.equal(subscriptionRefreshResultToastKey('opencode', true), 'subs.unchanged')
assert.deepEqual(subscriptionUpdateMode('claude'), { labelKey: 'subs.modeManual', tipKey: 'subs.modeManualTip', autoOnOpen: false })
assert.deepEqual(subscriptionUpdateMode('codex'), { labelKey: 'subs.modePassive', tipKey: 'subs.modePassiveTip', autoOnOpen: false })
assert.deepEqual(subscriptionUpdateMode('opencode'), { labelKey: 'subs.modeAuto', tipKey: 'subs.modeAutoTip', autoOnOpen: true })
assert.deepEqual(subscriptionUpdateMode('devin'), { labelKey: 'subs.modeLocalCache', tipKey: 'subs.modeLocalCacheTip', autoOnOpen: true })
assert.deepEqual(subscriptionUpdateMode('agy'), { labelKey: 'subs.modeAuto', tipKey: 'subs.modeAutoAgyTip', autoOnOpen: true })
assert.deepEqual(
  refreshableSubscriptions(
    [
      { provider: 'claude', account_key: 'ok-1', can_refresh: true },
      { provider: 'codex', account_key: 'passive', can_refresh: false },
      { provider: 'devin', account_key: 'updating', can_refresh: true, refreshing: true },
      { provider: 'agy', account_key: 'cooldown', can_refresh: true, next_refresh_at: now + 120 },
      { provider: 'opencode', account_key: 'ok-2', can_refresh: true, next_refresh_at: now - 5 },
    ],
    now,
  ).map((x) => x.account_key),
  ['ok-1', 'ok-2'],
)
assert.equal(subscriptionBackgroundErrorKey(undefined), null)
assert.equal(subscriptionBackgroundErrorKey(''), null)
assert.equal(subscriptionBackgroundErrorKey('opencode_not_running'), 'subs.opencodeNotRunning')
assert.equal(subscriptionBackgroundErrorKey('account_changed'), 'subs.accountChanged')
assert.equal(subscriptionBackgroundErrorKey('refresh_failed'), 'subs.refreshFailed')
assert.equal(subscriptionBackgroundErrorKey('unknown_err'), 'subs.refreshFailed')

// 9b. Quota usage forecast pure function tests: capture-time invariance, strict >24h staleness,
//     monthly 30d default / backend period bounds, exhaust time regardless of early delta,
//     minute-ceiling formatting, and per-window capture timestamps.
{
  assert.equal(FORECAST_MIN_ELAPSED_FRAC, 0.15)
  assert.equal(FORECAST_MIN_USED_PCT, 5)
  assert.equal(FORECAST_WARN_PCT, 80)
  assert.equal(FORECAST_EXHAUST_PCT, 100)

  // Window durations: 5h, daily, weekly fixed; monthly uses backend startsAt/durationSec or 30d default
  // (never guessing backward by calendar month from resetsAt).
  assert.equal(forecastWindowDurationSec('five_hour', now + 3600), 5 * 3600)
  assert.equal(forecastWindowDurationSec('daily', now + 3600), 24 * 3600)
  assert.equal(forecastWindowDurationSec('weekly', now + 3600), 7 * 86400)
  const feb28 = Date.UTC(2026, 1, 28) / 1000
  const jan31 = Date.UTC(2026, 0, 31) / 1000
  assert.equal(forecastWindowDurationSec('monthly', feb28), 30 * 86400, 'monthly without backend bounds must default to 30d')
  assert.equal(forecastWindowDurationSec('monthly', Date.UTC(2026, 2, 1) / 1000), 30 * 86400)
  assert.equal(forecastWindowDurationSec('monthly', Date.UTC(2028, 2, 1) / 1000), 30 * 86400)
  assert.equal(forecastWindowDurationSec('monthly', feb28, { startsAt: jan31 }), 28 * 86400, 'monthly must use backend startsAt when given')
  assert.equal(forecastWindowDurationSec('monthly', feb28, { durationSec: 31 * 86400 }), 31 * 86400, 'monthly must use backend durationSec when given')
  assert.equal(forecastWindowDurationSec('monthly', 0), 30 * 86400)

  // Suppression rules -> status: 'none'.
  assert.deepEqual(subscriptionWindowForecast('weekly', 50, now + 3 * 86400, now, now, true), { status: 'none' }) // explicit stale
  assert.deepEqual(subscriptionWindowForecast('weekly', 50, now + 3 * 86400, 0, now, false), { status: 'none' }) // missing capture time
  assert.deepEqual(subscriptionWindowForecast('weekly', 50, now + 3 * 86400, undefined, now, false), { status: 'none' }) // missing capture time
  assert.deepEqual(subscriptionWindowForecast('weekly', 50, now + 3 * 86400, now - SUBSCRIPTION_STALE_SEC - 1, now, false), { status: 'none' }) // >24h old
  assert.equal(
    subscriptionWindowForecast('weekly', 50, now + 3 * 86400, now - SUBSCRIPTION_STALE_SEC, now, false).status,
    'exhaust',
    'exactly 24h old is not stale and must still forecast',
  )
  assert.deepEqual(subscriptionWindowForecast('weekly', 4, now + 3 * 86400, now, now, false), { status: 'none' }) // <5% used
  assert.deepEqual(subscriptionWindowForecast('weekly', 100, now + 3 * 86400, now, now, false), { status: 'none' }) // already 100%
  assert.deepEqual(subscriptionWindowForecast('weekly', 50, now - 10, now - 100, now, false), { status: 'none' }) // expired
  assert.deepEqual(subscriptionWindowForecast('weekly', 20, now + Math.round(6.5 * 86400), now, now, false), { status: 'none' }) // <15% elapsed
  assert.deepEqual(subscriptionWindowForecast('five_hour', 20, now + Math.round(4.5 * 3600), now, now, false), { status: 'none' }) // 10% elapsed in 5h

  // Capture-time invariance: same snapshot must not decay or become eligible as page wall-clock advances.
  const fiveHStart = now
  const fiveHReset = fiveHStart + 5 * 3600
  const capAt2h = fiveHStart + 2 * 3600
  const fcAt2h = subscriptionWindowForecast('five_hour', 60, fiveHReset, capAt2h, capAt2h, false)
  const fcAt3_5h = subscriptionWindowForecast('five_hour', 60, fiveHReset, capAt2h, fiveHStart + 3.5 * 3600, false)
  assert.equal(fcAt2h.status, 'exhaust')
  assert.equal(fcAt2h.projectedPct, 150)
  assert.deepEqual(fcAt3_5h, fcAt2h, 'same snapshot forecast must stay invariant as nowSec advances')

  // Snapshot captured before 15% elapsed must stay suppressed even hours later.
  const capAt30m = fiveHStart + 0.5 * 3600
  assert.deepEqual(
    subscriptionWindowForecast('five_hour', 20, fiveHReset, capAt30m, fiveHStart + 3 * 3600, false),
    { status: 'none' },
    'snapshot captured <15% into window must not become forecastable just by waiting',
  )

  // Per-window capture time helper (Codex StatusChip & cards): fresh five_hour forecasts even when weekly is >24h old.
  const freshAt = now - 300
  const staleAt = now - SUBSCRIPTION_STALE_SEC - 600
  assert.equal(quotaWindowCapturedAt(freshAt, staleAt), freshAt)
  assert.equal(quotaWindowCapturedAt(undefined, staleAt), staleAt)
  assert.equal(quotaWindowCapturedAt(undefined, undefined), 0)
  assert.equal(
    subscriptionWindowForecast('five_hour', 60, now + 3 * 3600, quotaWindowCapturedAt(freshAt, staleAt), now, false).status,
    'exhaust',
  )
  assert.deepEqual(
    subscriptionWindowForecast('weekly', 60, now + 3 * 86400, quotaWindowCapturedAt(staleAt, staleAt), now, false),
    { status: 'none' },
  )

  // Plenty (<= 80% projected): OpenCode weekly 19% with 38h left -> ~25%, no text summary.
  const plenty = subscriptionWindowForecast('weekly', 19, now + 38 * 3600, now, now, false)
  assert.equal(plenty.status, 'plenty')
  assert.equal(plenty.projectedPct, 25)
  assert.ok(plenty.barEndPct > 19 && plenty.barEndPct < 26)
  assert.equal(formatForecastSummary(plenty, now, 'zh-CN'), null)
  assert.equal(formatForecastSummary(plenty, now, 'en'), null)
  assert.equal(effectiveWindowTone('', plenty), '')

  // Approaching (80%–100%): Claude weekly 79% with 29.5h left -> ~96%; Devin weekly 86% with 22h left -> ~99%.
  const claudeApproach = subscriptionWindowForecast('weekly', 79, now + Math.round(29.5 * 3600), now, now, false)
  assert.equal(claudeApproach.status, 'approaching')
  assert.equal(claudeApproach.projectedPct, 96)
  assert.equal(effectiveWindowTone('', claudeApproach), 'warn')
  assert.equal(formatForecastSummary(claudeApproach, now, 'zh-CN'), '按目前速度，重置前约用到 96%')
  assert.equal(formatForecastSummary(claudeApproach, now, 'en'), 'At this pace, about 96% used before reset')

  const devinApproach = subscriptionWindowForecast('weekly', 86, now + 22 * 3600, now, now, false)
  assert.equal(devinApproach.status, 'approaching')
  assert.equal(devinApproach.projectedPct, 99)

  // Exhaust (> 100%): 5-hour, daily, weekly, monthly windows all compute exhaustion time and early delta.
  const fiveHExhaust = subscriptionWindowForecast('five_hour', 60, now + 3 * 3600, now, now, false)
  // 2h elapsed, 60% used -> 100% in 1h20m (4800s from capture), 1h40m (6000s) before reset.
  assert.equal(fiveHExhaust.status, 'exhaust')
  assert.equal(fiveHExhaust.barEndPct, 100)
  assert.equal(fiveHExhaust.exhaustAt, now + 4800)
  assert.equal(fiveHExhaust.earlySec, 6000)
  assert.equal(effectiveWindowTone('', fiveHExhaust), 'warn')
  assert.equal(effectiveWindowTone('danger', fiveHExhaust), 'danger')
  assert.equal(effectiveWindowTone('stale', fiveHExhaust), 'stale')
  assert.match(formatForecastSummary(fiveHExhaust, now, 'zh-CN'), /^按目前速度，约.+用完，比重置早 1 小时 40 分$/)
  assert.match(formatForecastSummary(fiveHExhaust, now, 'en'), /^At this pace, runs out around .+ \(1h 40m before reset\)$/)

  // Exhaust (< 60s before reset): must STILL report exhaust time, not downgrade to approaching!
  const barelyOver = subscriptionWindowForecast('five_hour', 50.1, now + 2.5 * 3600, now, now, false)
  assert.equal(barelyOver.status, 'exhaust', 'projected > 100% must emit exhaust even when earlySec < 60s')
  assert.ok(barelyOver.earlySec > 0 && barelyOver.earlySec < 60)
  assert.match(formatForecastSummary(barelyOver, now, 'zh-CN'), /用完，比重置早不到 1 分钟$/)
  assert.match(formatForecastSummary(barelyOver, now, 'en'), /runs out around .+ \(<1m before reset\)$/)

  // Minute-ceiling formatting: never earlier than nowSec (even with fractional seconds) and never later than resetsAt.
  const baseDay = new Date(2026, 5, 10, 12, 34, 0, 0).getTime() / 1000
  const now123451 = baseDay + 51
  const exh123455 = baseDay + 55
  const reset1300 = baseDay + 26 * 60
  assert.equal(formatForecastExhaustTime(exh123455, now123451, 'zh-CN', reset1300), '12:35', 'must round up to 12:35 instead of past 12:34')
  assert.equal(formatForecastExhaustTime(baseDay + 52, baseDay + 51.7, 'en', reset1300), '12:35', 'fractional nowSec must never round earlier')
  assert.equal(formatForecastExhaustTime(reset1300 - 10, now123451, 'en', reset1300), '13:00', 'ceiling up to minute-aligned reset stays <= reset')
  // When exhaustAt was in the past relative to nowSec (older non-stale snapshot), displayed time is clamped >= nowSec.
  assert.equal(formatForecastExhaustTime(baseDay - 300, now123451, 'en', reset1300), '12:35', 'displayed exhaust time must never be earlier than now')
  // When resetsAt is not minute-aligned (12:35:20), displayed time must not exceed resetsAt (12:35, not 12:36).
  assert.equal(formatForecastExhaustTime(baseDay + 70, now123451, 'en', baseDay + 80), '12:35', 'displayed exhaust time must never exceed resetsAt')

  const dailyExhaust = subscriptionWindowForecast('daily', 50, now + 18 * 3600, now, now, false)
  // 6h elapsed, 50% used -> full in 6h (12h before reset).
  assert.equal(dailyExhaust.status, 'exhaust')
  assert.equal(dailyExhaust.exhaustAt, now + 6 * 3600)
  assert.equal(dailyExhaust.earlySec, 12 * 3600)

  const monthReset = Date.UTC(2026, 4, 1) / 1000
  const monthNow = monthReset - 20 * 86400 // 10d elapsed of 30d default (33.3%)
  const monthExhaust = subscriptionWindowForecast('monthly', 50, monthReset, monthNow, monthNow, false)
  // 10d elapsed, 50% used -> full in 10d, 10d before reset.
  assert.equal(monthExhaust.status, 'exhaust')
  assert.equal(monthExhaust.exhaustAt, monthNow + 10 * 86400)
  assert.equal(monthExhaust.earlySec, 10 * 86400)
  assert.ok(formatForecastExhaustTime(monthExhaust.exhaustAt, monthNow, 'en', monthReset).length > 0)

  // Merge helper: preserves newer updated_at and later next_refresh_at against stale GET responses.
  const merged = mergeSubscriptionItems(
    [
      { provider: 'claude', account_key: 'a', updated_at: 2000, next_refresh_at: 2300, quota: { known: true, five_hour: { used: 65, resets_at: 9999 } } },
      { provider: 'opencode', account_key: 'b', updated_at: 1000, next_refresh_at: 1500, quota: { known: true } },
      { provider: 'devin', account_key: 'c', updated_at: 1000, quota: { known: true } },
    ],
    [
      { provider: 'claude', account_key: 'a', updated_at: 1000, quota: { known: true, five_hour: { used: 40, resets_at: 9999 } } },
      { provider: 'opencode', account_key: 'b', updated_at: 1000, quota: { known: true } },
      { provider: 'devin', account_key: 'c', updated_at: 2500, quota: { known: true, daily: { used: 12, resets_at: 9999 } } },
      { provider: 'agy', account_key: 'd', updated_at: 1800, quota: { known: true } },
    ],
  )
  const byKey = new Map(merged.map((x) => [`${x.provider}:${x.account_key}`, x]))
  assert.equal(byKey.get('claude:a').updated_at, 2000, 'older GET response must not overwrite newer card snapshot')
  assert.equal(byKey.get('claude:a').quota.five_hour.used, 65)
  assert.equal(byKey.get('claude:a').next_refresh_at, 2300)
  assert.equal(byKey.get('opencode:b').next_refresh_at, 1500, 'same updated_at GET must keep later cooldown')
  assert.equal(byKey.get('devin:c').updated_at, 2500, 'newer GET response updates card')
  assert.equal(byKey.get('agy:d').updated_at, 1800, 'new card from GET is included')

  // P1-4 / P1-5 regression: after hiding opencode host:77 and promoting via Undo
  // (applyAuthoritativeHiddenItem replacing host:77 with visible ws:abc), a late
  // pre-promotion GET returning hidden host:77 must NOT drop ws:abc or revert it.
  {
    const hiddenPlaceholder = {
      provider: 'opencode',
      account_key: 'host:77',
      host_id: 77,
      host_name: 'oc-77',
      hosts: [{ host_id: 77, host_name: 'oc-77', seen_at: 90 }],
      quota: { known: false },
      updated_at: 0,
      seen_at: 90,
      can_refresh: true,
      hidden: true,
      hidden_at: 100,
      hidden_updated_at: 100,
    }
    const promotedVisible = {
      provider: 'opencode',
      account_key: 'ws:abc',
      host_id: 77,
      host_name: 'oc-77',
      hosts: [{ host_id: 77, host_name: 'oc-77', seen_at: 150 }],
      quota: { known: true, weekly: { used: 18, resets_at: 9999 } },
      updated_at: 150,
      seen_at: 150,
      can_refresh: true,
      hidden: false,
      hidden_at: 0,
      hidden_updated_at: 200,
      next_refresh_at: 450,
    }
    const afterUndo = applyAuthoritativeHiddenItem([hiddenPlaceholder], 'opencode\0host:77', promotedVisible)
    assert.equal(afterUndo.length, 1)
    assert.equal(afterUndo[0].account_key, 'ws:abc')
    assert.equal(afterUndo[0].hidden, false)

    const afterLateGet = mergeSubscriptionItems(afterUndo, [{ ...hiddenPlaceholder, next_refresh_at: 500 }])
    assert.equal(afterLateGet.length, 1, 'late GET with host:77 must replace placeholder with promoted ws:abc')
    assert.equal(afterLateGet[0].account_key, 'ws:abc', 'must keep promoted ws:abc instead of reverting to host:77')
    assert.equal(afterLateGet[0].hidden, false, 'must keep visible state from newer hidden_updated_at=200')
    assert.equal(afterLateGet[0].hidden_updated_at, 200)
    assert.equal(afterLateGet[0].next_refresh_at, 500, 'must still keep max next_refresh_at cooldown')

    // Multi-host promoted workspace (linked via hosts[]) and Devin placeholder promotion are also preserved.
    const devinPromoted = {
      provider: 'devin',
      account_key: 'user-devin-88',
      host_id: 99,
      host_name: 'dv-99',
      hosts: [
        { host_id: 99, host_name: 'dv-99', seen_at: 200 },
        { host_id: 88, host_name: 'dv-88', seen_at: 180 },
      ],
      quota: { known: true, daily: { used: 22, resets_at: 9999 } },
      updated_at: 200,
      seen_at: 200,
      can_refresh: true,
      hidden: false,
      hidden_at: 0,
      hidden_updated_at: 220,
    }
    const lateDevinPlaceholder = {
      provider: 'devin',
      account_key: 'host:88',
      host_id: 88,
      host_name: 'dv-88',
      hosts: [{ host_id: 88, host_name: 'dv-88', seen_at: 100 }],
      quota: { known: false },
      updated_at: 0,
      seen_at: 100,
      can_refresh: true,
      hidden: true,
      hidden_at: 110,
      hidden_updated_at: 110,
    }
    const mergedDevin = mergeSubscriptionItems([devinPromoted], [lateDevinPlaceholder])
    assert.equal(mergedDevin.length, 1)
    assert.equal(mergedDevin[0].account_key, 'user-devin-88')
    assert.equal(mergedDevin[0].hidden, false)

    // Devin cache snapshot timestamps can predate host:<id> placeholder wall-clock updated_at.
    // Both mergeSubscriptionItems and applyAuthoritativeHiddenItem must preserve promoted org:acme.
    const devinOrgAcme = {
      provider: 'devin',
      account_key: 'org:acme',
      host_id: 5,
      host_name: 'dv-5',
      hosts: [{ host_id: 5, host_name: 'dv-5', seen_at: 1000 }],
      quota: { known: true, weekly: { used: 12, resets_at: 9999 } },
      updated_at: 1000,
      seen_at: 1000,
      can_refresh: true,
      hidden: false,
      hidden_at: 0,
      hidden_updated_at: 0,
    }
    const devinNewerClockPlaceholder = {
      provider: 'devin',
      account_key: 'host:5',
      host_id: 5,
      host_name: 'dv-5',
      hosts: [{ host_id: 5, host_name: 'dv-5', seen_at: 1200 }],
      quota: { known: false },
      updated_at: 1200,
      seen_at: 1200,
      can_refresh: true,
      hidden: false,
      hidden_at: 0,
      hidden_updated_at: 0,
      next_refresh_at: 1500,
    }
    const mergedDevinOlderCache = mergeSubscriptionItems([devinOrgAcme], [devinNewerClockPlaceholder])
    assert.equal(mergedDevinOlderCache.length, 1, 'late host:5 GET with newer updated_at must not drop org:acme')
    assert.equal(mergedDevinOlderCache[0].account_key, 'org:acme')
    assert.equal(mergedDevinOlderCache[0].quota.weekly.used, 12)
    assert.equal(mergedDevinOlderCache[0].updated_at, 1000)
    assert.equal(mergedDevinOlderCache[0].hidden, false)
    assert.equal(mergedDevinOlderCache[0].next_refresh_at, 1500)

    const mergedDevinEqualHiddenRev = mergeSubscriptionItems(
      [devinOrgAcme],
      [{ ...devinNewerClockPlaceholder, hidden: true, hidden_at: 1200, hidden_updated_at: 0 }],
    )
    assert.equal(mergedDevinEqualHiddenRev.length, 1)
    assert.equal(mergedDevinEqualHiddenRev[0].account_key, 'org:acme')
    assert.equal(mergedDevinEqualHiddenRev[0].quota.weekly.used, 12)
    assert.equal(mergedDevinEqualHiddenRev[0].hidden, false, 'promoted cur keeps hidden state on equal hidden_updated_at')

    const appliedDevinOlderCache = applyAuthoritativeHiddenItem(
      [devinNewerClockPlaceholder],
      'devin\0host:5',
      devinOrgAcme,
    )
    assert.equal(appliedDevinOlderCache.length, 1)
    assert.equal(appliedDevinOlderCache[0].account_key, 'org:acme', 'authoritative promotion must not keep host:5 key')
    assert.equal(appliedDevinOlderCache[0].quota.weekly.used, 12, 'authoritative promotion must adopt real quota')
    assert.equal(appliedDevinOlderCache[0].updated_at, 1000)
    assert.equal(appliedDevinOlderCache[0].hidden, false)
    assert.equal(appliedDevinOlderCache[0].next_refresh_at, 1500)
  }

  // Refresh-all summary formatting separates updated, unchanged, skipped (cooldown), and failed.
  assert.deepEqual(formatRefreshAllSummary({ updated: 1, unchanged: 0, skipped: 1, failed: 0 }, 'zh-CN'), {
    text: '已获取 1 个新数据，1 个冷却中已跳过',
    isError: false,
  })
  assert.deepEqual(formatRefreshAllSummary({ updated: 1, unchanged: 0, skipped: 1, failed: 0 }, 'en'), {
    text: '1 updated, 1 skipped (cooldown)',
    isError: false,
  })
  assert.deepEqual(formatRefreshAllSummary({ updated: 0, unchanged: 0, skipped: 2, failed: 0 }, 'zh-CN'), {
    text: '2 个冷却中已跳过',
    isError: false,
  })
  assert.deepEqual(formatRefreshAllSummary({ updated: 1, unchanged: 1, skipped: 1, failed: 1 }, 'zh-CN'), {
    text: '已获取 1 个新数据，1 个仍是上次的数据，1 个冷却中已跳过，1 个获取失败',
    isError: true,
  })
  assert.deepEqual(formatRefreshAllSummary({ updated: 1, unchanged: 1, skipped: 1, failed: 1 }, 'en'), {
    text: '1 updated, 1 unchanged, 1 skipped (cooldown), 1 failed',
    isError: true,
  })
}

// 10. Refresh button lock state helper: disables other cards with reason while one refreshes,
//     preserves per-card cooldown and updating states, and restores immediately when cleared.
{
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'claude',
      refreshing: false,
      otherRefreshing: false,
      isUpdating: false,
      cooldownLeft: 0,
    }),
    {
      disabled: false,
      showCooldown: false,
      blockedByOther: false,
      labelKind: 'refresh',
      tipKey: 'subs.refreshTip',
    },
  )
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'agy',
      refreshing: false,
      otherRefreshing: false,
      isUpdating: false,
      cooldownLeft: 0,
    }).tipKey,
    'subs.refreshTipAgy',
  )
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'devin',
      refreshing: false,
      otherRefreshing: false,
      isUpdating: false,
      cooldownLeft: 0,
    }).tipKey,
    'subs.refreshTipDevin',
  )
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'claude',
      refreshing: true,
      otherRefreshing: false,
      isUpdating: false,
      cooldownLeft: 0,
    }),
    {
      disabled: true,
      showCooldown: false,
      blockedByOther: false,
      labelKind: 'refreshing',
      tipKey: 'subs.refreshTip',
    },
  )
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'opencode',
      refreshing: false,
      otherRefreshing: true,
      isUpdating: false,
      cooldownLeft: 0,
    }),
    {
      disabled: true,
      showCooldown: false,
      blockedByOther: true,
      labelKind: 'refresh',
      tipKey: 'subs.refreshBusyOther',
    },
  )
  // Per-card updating and cooldown messaging must not be overwritten by another card's refresh lock.
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'devin',
      refreshing: false,
      otherRefreshing: true,
      isUpdating: true,
      cooldownLeft: 120,
    }),
    {
      disabled: true,
      showCooldown: false,
      blockedByOther: false,
      labelKind: 'refresh',
      tipKey: 'subs.updating',
    },
  )
  assert.deepEqual(
    subscriptionRefreshButtonState({
      provider: 'agy',
      refreshing: false,
      otherRefreshing: true,
      isUpdating: false,
      cooldownLeft: 120,
    }),
    {
      disabled: true,
      showCooldown: true,
      blockedByOther: false,
      labelKind: 'cooldown',
      tipKey: 'subs.cooldownWait',
    },
  )
}

// 11. SubscriptionsSection & SubscriptionCard UI regression test:
//     disables other cards' Refresh buttons with title + sr-only aria-describedby reason
//     while one card refreshes, keeps per-card cooldown/updating intact, and restores
//     immediately after refresh succeeds or fails.
{
  const readRel = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
  const toModUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

  const loadTsMod = (rel, replacements = {}, jsx = false) => {
    let code = readRel(rel)
    for (const [from, to] of Object.entries(replacements)) {
      code = code.replaceAll(from, to)
    }
    const { outputText: out } = ts.transpileModule(code, {
      compilerOptions: {
        module: ts.ModuleKind.ESNext,
        target: ts.ScriptTarget.ES2022,
        ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
      },
    })
    const preamble = jsx ? 'const React = globalThis.__SUBS_TEST_REACT__\n' : ''
    return toModUrl(preamble + out)
  }

  let testLang = 'zh-CN'
  globalThis.__SUBS_TEST_REACT__ = React
  globalThis.localStorage = {
    getItem: (k) => (k === 'corral.lang' ? testLang : null),
    setItem: (k, v) => {
      if (k === 'corral.lang') testLang = v
    },
    removeItem: () => {},
  }
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'zh-CN' }, hidden: false, addEventListener: () => {}, removeEventListener: () => {} }
  const winListeners = new Map()
  globalThis.window = {
    setInterval: () => 1,
    clearInterval: () => {},
    setTimeout: () => 1,
    clearTimeout: () => {},
    requestAnimationFrame: (fn) => {
      fn()
      return 1
    },
    addEventListener: (type, fn) => {
      let set = winListeners.get(type)
      if (!set) {
        set = new Set()
        winListeners.set(type, set)
      }
      set.add(fn)
    },
    removeEventListener: (type, fn) => {
      winListeners.get(type)?.delete(fn)
    },
    dispatchEvent: (ev) => {
      const set = winListeners.get(ev?.type)
      if (set) for (const fn of [...set]) fn(ev)
      return true
    },
  }

  const i18nUrl = loadTsMod('../src/i18n.ts')
  const i18nMod = await import(i18nUrl)
  const subsHelperUrl = toModUrl(outputText)
  const quotaPlanUrl = loadTsMod('../src/terminal/quotaPlan.ts')
  const quotaPlanMod = await import(quotaPlanUrl)
  const pageTextUrl = loadTsMod('../src/pages/pageText.ts', { "'../i18n'": `'${i18nUrl}'` })

  let apiHandler = async () => {
    throw new Error('unexpected api call')
  }
  const toasts = []
  globalThis.__SUBS_TEST_API__ = (...args) => apiHandler(...args)
  globalThis.__SUBS_TEST_TOAST__ = (msg, err, action) => toasts.push({ msg, err: !!err, action })

  const apiStubUrl = toModUrl(`
    export class ApiError extends Error {
      constructor(status, code, message, extra = {}) {
        super(message || code)
        this.status = status
        this.code = code
        this.extra = extra
      }
    }
    export const api = (...args) => globalThis.__SUBS_TEST_API__(...args)
    export const authGen = () => 0
    export const errorText = (e) => e?.message || String(e)
    export const onAuthChange = () => () => {}
  `)
  const loadRetryStubUrl = toModUrl(`
    export const bindLoadRetryBrowserEvents = (ctl) => () => ctl.cancel()
    export const createLoadRetryController = (opts) => {
      let ac = null
      const run = () => {
        ac?.abort()
        ac = new AbortController()
        Promise.resolve(opts.load(ac.signal)).then(
          (d) => opts.onSuccess(d),
          (e) => opts.onError({ error: e, initial: !opts.hasData(), retrying: false }),
        )
      }
      return {
        trigger: run,
        retryNow: run,
        reload: run,
        onVisibilityChange: () => {},
        onOnline: () => {},
        markLoaded: () => {},
        reset: () => { ac?.abort(); ac = null },
        cancel: () => { ac?.abort(); ac = null },
        nextPollDelay: (ms) => ms,
        isAutoRetrying: () => false,
        isFatalStopped: () => false,
        isInFlight: () => false,
      }
    }
  `)
  const connectStubUrl = toModUrl(`export const useConnect = () => ({ connect: () => {}, busyHost: null, dialogs: null })`)
  const routerStubUrl = toModUrl(`export const navigate = () => {}`)
  const uiStubUrl = toModUrl(`
    const React = globalThis.__SUBS_TEST_REACT__
    export const BackButton = (props) => React.createElement('button', { type: 'button', ...props })
    export const EmptyState = ({ title, body, action }) => React.createElement('div', { className: 'empty' }, title, body, action)
    export const LoadError = ({ text }) => React.createElement('div', { className: 'load-error' }, text)
    export const MenuLayer = () => null
    export const copyText = async () => true
    export const useToast = () => globalThis.__SUBS_TEST_TOAST__
  `)
  const iconsStubUrl = toModUrl(`
    const React = globalThis.__SUBS_TEST_REACT__
    const icon = (name) => (props) => React.createElement('svg', { ...props, 'data-icon': name })
    export const AlertTriangle = icon('AlertTriangle')
    export const ArrowLeftRight = icon('ArrowLeftRight')
    export const ChevronLeft = icon('ChevronLeft')
    export const ChevronRight = icon('ChevronRight')
    export const Copy = icon('Copy')
    export const Eye = icon('Eye')
    export const EyeOff = icon('EyeOff')
    export const Gauge = icon('Gauge')
    export const Info = icon('Info')
    export const RefreshCw = icon('RefreshCw')
  `)
  const agySwitchModalStubUrl = toModUrl(`
    export const AGY_ACCOUNT_SWITCH_COMPLETED = 'corral.agyAccountSwitchCompleted'
    export const openAgyAccountSwitchModal = () => {}
  `)
  const agentIconStubUrl = toModUrl(`
    const React = globalThis.__SUBS_TEST_REACT__
    export const AgentIcon = ({ program }) => React.createElement('span', { 'data-agent-icon': program })
  `)

  // Lightweight stateful hook driver for SubscriptionsSection interaction tests.
  const hookStates = []
  const hookEffects = []
  let sIdx = 0
  let idCounter = 0
  globalThis.__SUBS_HOOKS__ = {
    useState(init) {
      const i = sIdx++
      if (i >= hookStates.length) {
        hookStates.push(typeof init === 'function' ? init() : init)
      }
      return [
        hookStates[i],
        (next) => {
          hookStates[i] = typeof next === 'function' ? next(hookStates[i]) : next
        },
      ]
    },
    useCallback(fn) {
      return fn
    },
    useMemo(fn) {
      return fn()
    },
    useRef(init) {
      const i = sIdx++
      if (i >= hookStates.length) {
        hookStates.push({ current: init })
      }
      return hookStates[i]
    },
    useEffect(fn, deps) {
      hookEffects.push({ fn, deps })
    },
    useId() {
      return `subs-hint-${++idCounter}`
    },
  }

  const sideStateUrl = loadTsMod('../src/terminal/sideState.ts')
  const paletteLogicUrl = loadTsMod('../src/paletteLogic.ts', { "'./terminal/sideState'": `'${sideStateUrl}'` })
  const paletteLogicMod = await import(paletteLogicUrl)

  const pageUrl = loadTsMod(
    '../src/pages/Subscriptions.tsx',
    {
      "import { useCallback, useEffect, useId, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent } from 'react'":
        'const { useCallback, useEffect, useId, useMemo, useRef, useState } = globalThis.__SUBS_HOOKS__',
      "'lucide-react'": `'${iconsStubUrl}'`,
      "'../api'": `'${apiStubUrl}'`,
      "'../loadRetry'": `'${loadRetryStubUrl}'`,
      "'../connect'": `'${connectStubUrl}'`,
      "'../i18n'": `'${i18nUrl}'`,
      "'../router'": `'${routerStubUrl}'`,
      "'../components/ui'": `'${uiStubUrl}'`,
      "'../terminal/agentIcons'": `'${agentIconStubUrl}'`,
      "'../terminal/agyAccountSwitchModal'": `'${agySwitchModalStubUrl}'`,
      "'../terminal/quotaPlan'": `'${quotaPlanUrl}'`,
      "'./pageText'": `'${pageTextUrl}'`,
      "'../paletteLogic'": `'${paletteLogicUrl}'`,
      "'../terminal/subscriptions'": `'${subsHelperUrl}'`,
    },
    true,
  )
  const { SubscriptionsSection, SubscriptionCard } = await import(pageUrl)

  const findAll = (node, pred, out = []) => {
    if (!node || typeof node !== 'object') return out
    if (Array.isArray(node)) {
      for (const child of node) findAll(child, pred, out)
      return out
    }
    if (React.isValidElement(node)) {
      if (pred(node)) out.push(node)
      if (node.props && 'children' in node.props) findAll(node.props.children, pred, out)
    }
    return out
  }
  const textOf = (node) => {
    if (node == null || typeof node === 'boolean') return ''
    if (typeof node === 'string' || typeof node === 'number') return String(node)
    if (Array.isArray(node)) return node.map(textOf).join('')
    if (React.isValidElement(node)) return textOf(node.props?.children)
    return ''
  }

  const curNowSec = Math.floor(Date.now() / 1000)
  const makeItem = (provider, accountKey, extra = {}) => ({
    provider,
    account_key: accountKey,
    account_label: `${accountKey}@example.com`,
    plan: 'pro',
    host_id: 1,
    host_name: 'dev-box',
    hosts: [{ host_id: 1, host_name: 'dev-box', seen_at: curNowSec }],
    quota: { known: true, five_hour: { used: 25, resets_at: curNowSec + 3600 } },
    updated_at: curNowSec - 60,
    seen_at: curNowSec,
    can_refresh: true,
    ...extra,
  })

  const initialItems = [
    makeItem('claude', 'acct-a', { updated_at: curNowSec - 10 }),
    makeItem('opencode', 'acct-b', { updated_at: curNowSec - 20 }),
    makeItem('agy', 'acct-c', { updated_at: curNowSec - 30, next_refresh_at: curNowSec + 300 }),
    makeItem('devin', 'acct-d', { updated_at: curNowSec - 40, refreshing: true }),
  ]

  let resolveRefresh = null
  let rejectRefresh = null
  const refreshCalls = []
  apiHandler = (method, path, body) => {
    if (method === 'GET' && path === '/api/subscriptions') {
      return Promise.resolve({ items: initialItems, server_time: curNowSec, cooldown_seconds: 300 })
    }
    if (method === 'POST' && path === '/api/subscriptions/refresh') {
      refreshCalls.push(body)
      return new Promise((resolve, reject) => {
        resolveRefresh = resolve
        rejectRefresh = reject
      })
    }
    throw new Error(`unexpected api call: ${method} ${path}`)
  }

  const renderCards = () => {
    sIdx = 0
    hookEffects.length = 0
    const sectionTree = SubscriptionsSection({ heading: false })
    const cardEls = findAll(sectionTree, (el) => el.type === SubscriptionCard)
    const cards = new Map()
    for (const cardEl of cardEls) {
      const rendered = SubscriptionCard(cardEl.props)
      const btn = findAll(rendered, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-btn'))[0]
      const srHints = findAll(rendered, (el) => el.type === 'span' && el.props.className === 'sr-only')
      cards.set(cardEl.props.item.account_key, { props: cardEl.props, btn, srHints })
    }
    return cards
  }

  // Mount and trigger initial load effect (index 1 in SubscriptionsSection: 0 is interval, 1 is load).
  renderCards()
  for (const eff of hookEffects) {
    // Only invoke the load effect (the one calling GET /api/subscriptions).
    eff.fn()
  }
  await Promise.resolve()
  await Promise.resolve()

  // Before any manual refresh: acct-a and acct-b are enabled, acct-c is on cooldown, acct-d is updating.
  let cards = renderCards()
  assert.equal(cards.get('acct-a').btn.props.disabled, false)
  assert.equal(cards.get('acct-b').btn.props.disabled, false)
  assert.equal(cards.get('acct-b').btn.props['aria-describedby'], undefined)
  assert.equal(cards.get('acct-b').srHints.length, 0)
  assert.equal(cards.get('acct-c').btn.props.disabled, true)
  assert.equal(cards.get('acct-d').btn.props.disabled, true)

  // Start refreshing acct-a (request stays pending).
  const pA = cards.get('acct-a').btn.props.onClick()
  cards = renderCards()
  assert.equal(refreshCalls.length, 1)
  assert.equal(refreshCalls[0].account_key, 'acct-a')

  // Active card (acct-a): disabled, aria-busy, exposes refreshing aria-label.
  assert.equal(cards.get('acct-a').btn.props.disabled, true)
  assert.equal(cards.get('acct-a').btn.props['aria-busy'], true)
  assert.equal(cards.get('acct-a').btn.props['aria-label'], '刷新中…')
  assert.equal(cards.get('acct-a').btn.props['aria-describedby'], undefined)

  // Other idle card (acct-b): disabled with explicit title and accessible sr-only description.
  const bBtn = cards.get('acct-b').btn
  assert.equal(bBtn.props.disabled, true, 'other card refresh button must be disabled while one refreshes')
  assert.equal(bBtn.props['aria-busy'], undefined)
  assert.equal(bBtn.props.title, '正在刷新另一个账户，完成后可再刷新')
  assert.ok(bBtn.props['aria-describedby'], 'other card refresh button must expose aria-describedby reason')
  assert.equal(cards.get('acct-b').srHints.length, 1)
  assert.equal(cards.get('acct-b').srHints[0].props.id, bBtn.props['aria-describedby'])
  assert.equal(textOf(cards.get('acct-b').srHints[0]), '正在刷新另一个账户，完成后可再刷新')
  assert.equal(bBtn.props['aria-label'], '刷新')

  // Cooldown card (acct-c, agy) and updating card (acct-d) preserve their own status copy.
  assert.equal(cards.get('acct-c').btn.props.disabled, true)
  assert.match(cards.get('acct-c').btn.props.title, /^请等待 .+ 后再刷新（.*15 分钟.*）$/)
  assert.equal(cards.get('acct-c').btn.props['aria-describedby'], undefined)
  assert.equal(cards.get('acct-d').btn.props.disabled, true)
  assert.equal(cards.get('acct-d').btn.props.title, '正在更新…')
  assert.equal(cards.get('acct-d').btn.props['aria-describedby'], undefined)

  // Clicking acct-b while locked is ignored as a double guard.
  await cards.get('acct-b').btn.props.onClick()
  assert.equal(refreshCalls.length, 1)

  // Resolve acct-a refresh with unchanged=true (C49) -> must toast "仍是上次的数据", NOT "已获取新数据".
  toasts.length = 0
  resolveRefresh({
    item: { ...initialItems[0], updated_at: curNowSec - 10 },
    server_time: curNowSec,
    unchanged: true,
  })
  await pA
  assert.equal(toasts.length, 1)
  assert.equal(toasts[0].msg, '仍是上次的数据')
  assert.equal(toasts[0].err, false)
  cards = renderCards()
  assert.equal(cards.get('acct-a').btn.props.disabled, false, 'refreshed card recovers when no cooldown')
  assert.equal(cards.get('acct-b').btn.props.disabled, false, 'other card immediately re-enables after success')
  assert.equal(cards.get('acct-b').btn.props.title, '手动刷新该账户额度（每个账户至少间隔 5 分钟）')
  assert.equal(cards.get('acct-b').btn.props['aria-describedby'], undefined)
  assert.equal(cards.get('acct-b').srHints.length, 0)
  // Cooldown & updating cards stay unchanged.
  assert.equal(cards.get('acct-c').btn.props.disabled, true)
  assert.equal(cards.get('acct-d').btn.props.disabled, true)

  // Start refreshing acct-b, then fail (reject) -> acct-a must disable during flight and recover on failure.
  const pB = cards.get('acct-b').btn.props.onClick()
  cards = renderCards()
  assert.equal(refreshCalls.length, 2)
  assert.equal(cards.get('acct-b').btn.props.disabled, true)
  assert.equal(cards.get('acct-a').btn.props.disabled, true)
  assert.equal(cards.get('acct-a').btn.props.title, '正在刷新另一个账户，完成后可再刷新')
  assert.ok(cards.get('acct-a').btn.props['aria-describedby'])

  rejectRefresh(new Error('network error'))
  await pB
  cards = renderCards()
  assert.equal(cards.get('acct-b').btn.props.disabled, false, 'failed card re-enables after error')
  assert.equal(cards.get('acct-a').btn.props.disabled, false, 'other card immediately re-enables after failure')
  assert.equal(cards.get('acct-a').btn.props.title, '手动刷新该账户额度（每个账户至少间隔 5 分钟）')
  assert.equal(cards.get('acct-a').btn.props['aria-describedby'], undefined)
  assert.equal(cards.get('acct-a').srHints.length, 0)

  // Refresh-all button sequentially refreshes eligible cards (acct-a and acct-b), skipping cooldown (acct-c) and updating (acct-d).
  {
    toasts.length = 0
    const batchCalls = []
    apiHandler = (method, path, body) => {
      if (method === 'POST' && path === '/api/subscriptions/refresh') {
        batchCalls.push(body.account_key)
        const srcItem = initialItems.find((x) => x.account_key === body.account_key)
        return Promise.resolve({
          item: { ...srcItem, updated_at: curNowSec },
          server_time: curNowSec,
          unchanged: body.account_key === 'acct-a',
        })
      }
      throw new Error(`unexpected api call: ${method} ${path}`)
    }
    sIdx = 0
    hookEffects.length = 0
    const sectionTree = SubscriptionsSection({ heading: false })
    const refreshAllBtn = findAll(sectionTree, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-all-btn'))[0]
    assert.ok(refreshAllBtn, 'Refresh all button must render when items exist')
    assert.equal(refreshAllBtn.props.disabled, false)
    await refreshAllBtn.props.onClick()
    assert.deepEqual(batchCalls, ['acct-a', 'acct-b'])
    assert.equal(toasts.length, 1)
    assert.equal(toasts[0].msg, '已获取 1 个新数据，1 个仍是上次的数据')
  }

  // Module-level batch lock across unmount/remount + cooldown skip counted separately from failed.
  {
    toasts.length = 0
    const { ApiError: StubApiError } = await import(apiStubUrl)
    let resolveFirst = null
    const remountCalls = []
    const twoEligible = [
      makeItem('opencode', 'oc-ws-1', { updated_at: curNowSec - 120 }),
      makeItem('opencode', 'oc-ws-2', { updated_at: curNowSec - 120 }),
    ]
    apiHandler = (method, path, body) => {
      if (method === 'GET' && path === '/api/subscriptions') {
        return Promise.resolve({ items: twoEligible, server_time: curNowSec, cooldown_seconds: 300 })
      }
      if (method === 'POST' && path === '/api/subscriptions/refresh') {
        remountCalls.push(body.account_key)
        if (body.account_key === 'oc-ws-1') {
          return new Promise((resolve) => {
            resolveFirst = resolve
          })
        }
        return Promise.reject(
          new StubApiError(429, 'rate_limited', 'host cooldown', {
            retry_after: 300,
            next_refresh_at: curNowSec + 300,
          }),
        )
      }
      throw new Error(`unexpected api call: ${method} ${path}`)
    }

    // Mount instance 1 cleanly.
    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups1 = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups1.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    sIdx = 0
    hookEffects.length = 0
    const tree1 = SubscriptionsSection({ heading: false })
    const btn1 = findAll(tree1, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-all-btn'))[0]
    const batchPromise = btn1.props.onClick()
    assert.deepEqual(remountCalls, ['oc-ws-1'])

    // Close modal (unmount instance 1) and reopen modal (mount fresh instance 2).
    for (const fn of cleanups1) fn()
    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups2 = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups2.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    sIdx = 0
    hookEffects.length = 0
    const tree2 = SubscriptionsSection({ heading: false })
    const btn2 = findAll(tree2, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-all-btn'))[0]
    assert.equal(btn2.props.disabled, true, 'reopened modal must disable Refresh all while batch is running')
    assert.equal(btn2.props['aria-busy'], true, 'reopened modal must mark Refresh all aria-busy')
    assert.equal(textOf(btn2), '刷新中…', 'reopened modal must show in-progress label')

    // Attempting to start a second batch from reopened modal must be ignored.
    await btn2.props.onClick()
    assert.deepEqual(remountCalls, ['oc-ws-1'], 'second batch must not start while first batch is active')

    // Complete first item -> second item hits 429 cooldown and is counted as skipped, not failed.
    resolveFirst({
      item: { ...twoEligible[0], updated_at: curNowSec, next_refresh_at: curNowSec + 300 },
      server_time: curNowSec,
      unchanged: false,
    })
    await batchPromise
    assert.deepEqual(remountCalls, ['oc-ws-1', 'oc-ws-2'])
    assert.equal(toasts.length, 1)
    assert.equal(toasts[0].msg, '已获取 1 个新数据，1 个冷却中已跳过')
    assert.equal(toasts[0].err, false, 'cooldown skip must not be treated as error')

    // Reopened modal recovers button state after batch finishes.
    sIdx = 0
    hookEffects.length = 0
    const tree2Done = SubscriptionsSection({ heading: false })
    const btn2Done = findAll(tree2Done, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-all-btn'))[0]
    assert.equal(btn2Done.props['aria-busy'], undefined)
    assert.equal(textOf(btn2Done), '全部刷新')
    for (const fn of cleanups2) fn()
  }

  // Late/stale GET /api/subscriptions from load() must not overwrite a card that was just refreshed with a newer updated_at.
  {
    let resolveStaleGet = null
    let getCount = 0
    const baseCard = makeItem('claude', 'merge-acct', {
      updated_at: curNowSec - 600,
      quota: { known: true, five_hour: { used: 30, resets_at: curNowSec + 3600 } },
    })
    const freshCard = {
      ...baseCard,
      updated_at: curNowSec,
      next_refresh_at: curNowSec + 300,
      quota: { known: true, five_hour: { used: 68, resets_at: curNowSec + 3600 } },
    }
    apiHandler = (method, path) => {
      if (method === 'GET' && path === '/api/subscriptions') {
        getCount++
        if (getCount === 1) {
          return Promise.resolve({ items: [baseCard], server_time: curNowSec, cooldown_seconds: 300 })
        }
        return new Promise((resolve) => {
          resolveStaleGet = resolve
        })
      }
      if (method === 'POST' && path === '/api/subscriptions/refresh') {
        return Promise.resolve({ item: freshCard, server_time: curNowSec, unchanged: false })
      }
      throw new Error(`unexpected api call: ${method} ${path}`)
    }

    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    // Trigger a second load() that hangs with stale data, then complete a newer manual refresh, then resolve the stale GET.
    sIdx = 0
    hookEffects.length = 0
    const beforeTree = SubscriptionsSection({ heading: false })
    const loadEffect = hookEffects[1]
    loadEffect.fn()
    const cardEl = findAll(beforeTree, (el) => el.type === SubscriptionCard)[0]
    await cardEl.props.onRefresh(cardEl.props.item)

    resolveStaleGet({ items: [baseCard], server_time: curNowSec, cooldown_seconds: 300 })
    await Promise.resolve()
    await Promise.resolve()

    sIdx = 0
    hookEffects.length = 0
    const afterTree = SubscriptionsSection({ heading: false })
    const afterCard = findAll(afterTree, (el) => el.type === SubscriptionCard)[0]
    assert.equal(afterCard.props.item.updated_at, curNowSec, 'stale GET must not regress updated_at')
    assert.equal(afterCard.props.item.quota.five_hour.used, 68, 'stale GET must not overwrite fresher quota usage')
    assert.equal(afterCard.props.item.next_refresh_at, curNowSec + 300, 'stale GET must not erase cooldown')
    for (const fn of cleanups) fn()
  }

  // P1-1: SubscriptionsSection emits direct quota payload sync ONLY for provider='agy' on item.host_id,
  // and emits cache-invalidation signals (never direct quota payload overwrite) for provider='claude'.
  {
    quotaPlanMod.clearLatestSyncedQuota()
    const directSyncs = []
    const claudeInvalidations = []
    const offSync = quotaPlanMod.onSubscriptionQuotaSync((ev) => directSyncs.push(ev))
    const offInv = quotaPlanMod.onSubscriptionQuotaInvalidate((ev) => claudeInvalidations.push(ev))

    const claudeMultiHost = makeItem('claude', 'acct-a', {
      host_id: 202,
      host_name: 'host-2',
      hosts: [
        { host_id: 201, host_name: 'host-1', seen_at: curNowSec - 3600 },
        { host_id: 202, host_name: 'host-2', seen_at: curNowSec },
      ],
      updated_at: curNowSec + 10,
      quota: { known: true, updated_at: curNowSec + 10, five_hour: { used: 95, resets_at: curNowSec + 3600 } },
    })
    const agyHost = makeItem('agy', 'host:301', {
      host_id: 301,
      host_name: 'host-3',
      hosts: [
        { host_id: 301, host_name: 'host-3', seen_at: curNowSec },
        { host_id: 399, host_name: 'stale-host', seen_at: curNowSec - 7200 },
      ],
      updated_at: curNowSec + 15,
      quota: {
        known: true,
        updated_at: curNowSec + 15,
        groups: [{ name: 'Gemini Models', five_hour: { used: 42, resets_at: curNowSec + 3600 } }],
      },
    })
    apiHandler = (method, path) => {
      if (method === 'GET' && path === '/api/subscriptions') {
        return Promise.resolve({ items: [claudeMultiHost, agyHost], server_time: curNowSec + 15, cooldown_seconds: 300 })
      }
      throw new Error(`unexpected api call: ${method} ${path}`)
    }

    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    offSync()
    offInv()
    for (const fn of cleanups) fn()
    quotaPlanMod.clearLatestSyncedQuota()

    assert.deepEqual(
      directSyncs,
      [],
      'Subscriptions must not directly push payload syncs across multi-account claude or agy hosts',
    )
    assert.deepEqual(
      claudeInvalidations.sort((a, b) => a.provider.localeCompare(b.provider) || a.host_id - b.host_id),
      [
        { provider: 'agy', host_id: 301, updated_at: curNowSec + 15 },
        { provider: 'agy', host_id: 399, updated_at: curNowSec + 15 },
        { provider: 'claude', host_id: 201, updated_at: curNowSec + 10 },
        { provider: 'claude', host_id: 202, updated_at: curNowSec + 10 },
      ],
      'both agy and claude snapshots must emit host-scoped cache invalidation signals instead of direct payload overwrite',
    )
  }

  // Relay via banner & literal i18n interpolation ($& must NOT expand to {host}).
  {
    assert.equal(
      i18nMod.t('subs.viaBanner', { host: '$&' }),
      '当前会话的请求经 $& 转发，不计入下面这些订阅。',
      'i18n interpolation must treat $& literally',
    )
    assert.equal(i18nMod.t('convo.via', { host: '$$1' }), '走 $$1', 'i18n interpolation must treat $$ literally')

    sIdx = 0
    hookEffects.length = 0
    const zhViaTree = SubscriptionsSection({ heading: false, via: 'relay.example.com' })
    const zhBanner = findAll(zhViaTree, (el) => el.type === 'div' && el.props.className === 'subs-via-banner')[0]
    assert.ok(zhBanner, 'via banner must render when via is provided')
    assert.equal(textOf(zhBanner), '当前会话的请求经 relay.example.com 转发，不计入下面这些订阅。')

    i18nMod.setLang('en')
    sIdx = 0
    hookEffects.length = 0
    const enViaTree = SubscriptionsSection({ heading: false, via: 'Amazon Bedrock' })
    const enBanner = findAll(enViaTree, (el) => el.type === 'div' && el.props.className === 'subs-via-banner')[0]
    assert.ok(enBanner)
    assert.equal(textOf(enBanner), 'Requests in this session route via Amazon Bedrock and do not count toward the subscriptions below.')
  }

  // English SSR check of SubscriptionCard: busy-other renders disabled + title + aria-describedby + sr-only, and clears when false.
  i18nMod.setLang('en')
  const enLockedHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: initialItems[1],
      nowSec: curNowSec,
      refreshing: false,
      otherRefreshing: true,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.match(enLockedHtml, /<button[^>]*disabled=""[^>]*aria-describedby="subs-hint-\d+"[^>]*title="Refreshing another account; wait until it finishes"/)
  assert.match(enLockedHtml, /<span id="subs-hint-\d+" class="sr-only">Refreshing another account; wait until it finishes<\/span>/)

  const enFreeHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: initialItems[1],
      nowSec: curNowSec,
      refreshing: false,
      otherRefreshing: false,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.doesNotMatch(enFreeHtml, /disabled=""/)
  assert.doesNotMatch(enFreeHtml, /aria-describedby=/)
  assert.doesNotMatch(enFreeHtml, /class="sr-only"/)
  assert.match(enFreeHtml, /title="Manually refresh this account \(at least 5 minutes between refreshes\)"/)

  // SSR checks for forecast rendering (incl. raw used comparison), touch-visible secondary notes,
  // & unfetched/offline-manual-refresh states.
  i18nMod.setLang('zh-CN')
  const forecastCardHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: makeItem('claude', 'fc-card', {
        updated_at: curNowSec,
        quota: {
          known: true,
          five_hour: { used: 3, resets_at: curNowSec + 2 * 3600 }, // <5% -> none
          daily: { used: 10.6, resets_at: curNowSec + 20 * 60 }, // raw 10.6 -> projected ~10.75 > 10.6 (even though round(10.6)=11)
          weekly: { used: 79, resets_at: curNowSec + Math.round(29.5 * 3600) }, // approaching (~96%)
          weekly_scoped: [
            { name: 'Opus', used: 10.6, resets_at: curNowSec + 2 * 3600, allowance_percent_of_weekly: 50 },
          ],
        },
      }),
      nowSec: curNowSec,
      refreshing: false,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.match(forecastCardHtml, /class="subs-bar-proj"/, 'plenty/approaching windows must render striped forecast segment')
  assert.match(forecastCardHtml, /style="left:10\.6%;width:/, 'projected segment must compare and position against raw used %, not rounded 11%')
  assert.match(forecastCardHtml, /按目前速度，重置前约用到 96%/, 'approaching window must render forecast text')
  assert.match(forecastCardHtml, /手动刷新/, 'Claude card must show manual update mode')
  assert.match(
    forecastCardHtml,
    /<div class="subs-win-note">上限为周额度的 50%<\/div>/,
    'scoped weekly allowance share must be visible in card body for touch users',
  )

  // Expired window & expired credits & expired scoped window secondary notes (zh-CN and en).
  const expiredCardZhHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: makeItem('claude', 'exp-card', {
        updated_at: curNowSec - 300,
        quota: {
          known: true,
          five_hour: { used: 42, resets_at: curNowSec - 60 },
          weekly_scoped: [
            { name: 'Sonnet', used: 18, resets_at: curNowSec - 60, allowance_percent_of_weekly: 60 },
          ],
          credits: { used: 12, limit: 50, unit: 'USD', resets_at: curNowSec - 60 },
        },
      }),
      nowSec: curNowSec,
      refreshing: false,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.match(expiredCardZhHtml, /<div class="subs-win-note">上次 42%，等待新数据<\/div>/, 'expired window must show visible secondary note')
  assert.match(
    expiredCardZhHtml,
    /<div class="subs-win-note">上限为周额度的 60% · 上次 18%，等待新数据<\/div>/,
    'expired scoped window must combine cap and last-usage note in one visible line',
  )
  assert.match(expiredCardZhHtml, /<div class="subs-win-note">上次 \$12 \/ \$50，等待新数据<\/div>/, 'expired credits row must show visible secondary note')

  i18nMod.setLang('en')
  const expiredCardEnHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: makeItem('claude', 'exp-card-en', {
        updated_at: curNowSec - 300,
        quota: {
          known: true,
          five_hour: { used: 42, resets_at: curNowSec - 60 },
          weekly_scoped: [
            { name: 'Sonnet', used: 18, resets_at: curNowSec + 3600, allowance_percent_of_weekly: 60 },
          ],
          credits: { used: 12, limit: 50, unit: 'USD', resets_at: curNowSec - 60 },
        },
      }),
      nowSec: curNowSec,
      refreshing: false,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.match(expiredCardEnHtml, /<div class="subs-win-note">Was 42%, waiting for new data<\/div>/)
  assert.match(expiredCardEnHtml, /<div class="subs-win-note">Up to 60% of weekly<\/div>/)
  assert.match(expiredCardEnHtml, /<div class="subs-win-note">Was \$12 \/ \$50, waiting for new data<\/div>/)
  i18nMod.setLang('zh-CN')

  const unfetchedOfflineClaudeHtml = renderToStaticMarkup(
    React.createElement(SubscriptionCard, {
      item: makeItem('claude', 'unfetched-offline', {
        updated_at: 0,
        quota: { known: false },
        can_refresh: false,
        refresh_reason: 'host_offline',
      }),
      nowSec: curNowSec,
      refreshing: false,
      openingHost: false,
      onRefresh: () => {},
      onOpenHost: () => {},
    }),
  )
  assert.match(unfetchedOfflineClaudeHtml, /subs-card is-unfetched/, 'unfetched card must carry muted is-unfetched class')
  assert.match(unfetchedOfflineClaudeHtml, /未获取/, 'unfetched card must render Not fetched badge')
  assert.match(unfetchedOfflineClaudeHtml, /连接 dev-box 后可刷新/, 'offline Claude card must say connect to refresh, not auto-update')

  // Account label deduplication against host names (e.g. OpenCode account_label === "101" on host "101").
  {
    assert.equal(
      dedupedSubscriptionAccountLabel({
        provider: 'opencode',
        account_label: '101',
        host_name: '101',
        hosts: [{ host_id: 1, host_name: '101', seen_at: curNowSec }],
      }),
      '',
      'OpenCode account_label matching host name must be suppressed to avoid duplicate "101 · Auto · 101"',
    )
    assert.equal(
      dedupedSubscriptionAccountLabel({
        provider: 'opencode',
        account_label: '  node-b  ',
        host_name: 'node-a',
        hosts: [
          { host_id: 1, host_name: 'node-a', seen_at: curNowSec },
          { host_id: 2, host_name: 'node-b', seen_at: curNowSec },
        ],
      }),
      '',
      'account_label matching any secondary host name must also be suppressed',
    )
    assert.equal(
      dedupedSubscriptionAccountLabel({
        provider: 'claude',
        account_label: 'alice@example.com',
        host_name: '101',
        hosts: [{ host_id: 1, host_name: '101', seen_at: curNowSec }],
      }),
      'alice@example.com',
      'distinct account_label must be preserved',
    )
    assert.equal(
      dedupedSubscriptionAccountLabel({
        provider: 'devin',
        account_label: 'devin-org',
        host_name: '101',
        hosts: [{ host_id: 1, host_name: '101', seen_at: curNowSec }],
      }),
      '',
      'Devin account_label must remain suppressed',
    )

    // SSR: OpenCode card with account_label="101" on host "101" must show "101" once in card header;
    // Antigravity refreshing card must keep host name and avoid dual RefreshCw icons in subs-head-meta.
    i18nMod.setLang('en')
    const openCodeDupHtml = renderToStaticMarkup(
      React.createElement(SubscriptionCard, {
        item: makeItem('opencode', 'oc-101', {
          plan: 'Go',
          account_label: '101',
          host_name: '101',
          hosts: [{ host_id: 1, host_name: '101', seen_at: curNowSec }],
          updated_at: curNowSec - 120,
        }),
        nowSec: curNowSec,
        refreshing: false,
        openingHost: false,
        onRefresh: () => {},
        onOpenHost: () => {},
      }),
    )
    assert.doesNotMatch(openCodeDupHtml, /class="subs-account"/, 'OpenCode duplicate host label must not render .subs-account')
    assert.match(openCodeDupHtml, /class="subs-host"[^>]*>101<\/span>/, 'OpenCode card must still show host name once')

    const agyUpdatingHtml = renderToStaticMarkup(
      React.createElement(SubscriptionCard, {
        item: makeItem('agy', 'host:1', {
          host_name: '101',
          hosts: [{ host_id: 1, host_name: '101', seen_at: curNowSec }],
          refreshing: true,
          can_refresh: true,
          updated_at: curNowSec - 3600,
        }),
        nowSec: curNowSec,
        refreshing: false,
        openingHost: false,
        onRefresh: () => {},
        onOpenHost: () => {},
      }),
    )
    assert.match(agyUpdatingHtml, /class="subs-host"[^>]*>101<\/span>/, 'updating Antigravity card must keep host name visible')
    assert.match(agyUpdatingHtml, /class="subs-updating-dot"/, 'updating Antigravity status must use pulse dot instead of second RefreshCw')
    assert.doesNotMatch(agyUpdatingHtml, /subs-head-meta subs-updating[\s\S]*?<svg/, 'updating status badge must not duplicate spinner SVG')
    i18nMod.setLang('zh-CN')
  }

  // Helper checks for hidden subscriptions & signed_out error key.
  {
    const vis = makeItem('claude', 'vis-1', { updated_at: curNowSec - 10 })
    const hid = makeItem('opencode', 'hid-1', { updated_at: curNowSec - 10, hidden: true, hidden_at: curNowSec - 5 })
    assert.deepEqual(
      refreshableSubscriptions([vis, hid], curNowSec).map((x) => x.account_key),
      ['vis-1'],
      'refreshableSubscriptions must exclude hidden items',
    )
    const mergedPreserved = mergeSubscriptionItems(
      [makeItem('claude', 'vis-1', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec })],
      [makeItem('claude', 'vis-1', { updated_at: curNowSec - 60 })],
    )
    assert.equal(mergedPreserved[0].hidden, true, 'stale GET must preserve newer local hidden state')
    assert.equal(mergedPreserved[0].hidden_at, curNowSec)
    const mergedUnhidden = mergeSubscriptionItems(
      [makeItem('claude', 'vis-1', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec })],
      [makeItem('claude', 'vis-1', { updated_at: curNowSec })],
    )
    assert.equal(mergedUnhidden[0].hidden, undefined, 'same/newer authoritative GET must clear hidden when unhidden')
    assert.equal(subscriptionRefreshErrorKey('signed_out'), 'subs.errSignedOut')

    // P1-5 pure regression: when updated_at is equal (or even newer on stale GET),
    // a stale GET with an older hidden_updated_at must NOT revert a newly hidden
    // or restored card, and hidden cards must stay excluded from refreshableSubscriptions.
    const sameUpdatedHidden = mergeSubscriptionItems(
      [makeItem('claude', 'p15-a', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec })],
      [makeItem('claude', 'p15-a', { updated_at: curNowSec, hidden_updated_at: 0 })],
    )
    assert.equal(sameUpdatedHidden[0].hidden, true, 'stale GET with same updated_at and older hidden_updated_at must not unhide card')
    assert.equal(sameUpdatedHidden[0].hidden_updated_at, curNowSec)
    assert.deepEqual(refreshableSubscriptions(sameUpdatedHidden, curNowSec), [], 'hidden card must not re-enter refreshableSubscriptions after stale GET')

    const sameUpdatedRestored = mergeSubscriptionItems(
      [makeItem('claude', 'p15-a', { updated_at: curNowSec, hidden: undefined, hidden_at: undefined, hidden_updated_at: curNowSec + 1 })],
      [makeItem('claude', 'p15-a', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec })],
    )
    assert.equal(sameUpdatedRestored[0].hidden, undefined, 'stale GET with older hidden_updated_at must not re-hide a restored card')
    assert.equal(sameUpdatedRestored[0].hidden_updated_at, curNowSec + 1)
    assert.equal(refreshableSubscriptions(sameUpdatedRestored, curNowSec).length, 1, 'restored card remains refreshable after stale GET')

    // Stale GET carrying fresher quota updated_at still preserves newer hidden_updated_at.
    const fresherQuotaStaleHidden = mergeSubscriptionItems(
      [makeItem('claude', 'p15-b', { updated_at: curNowSec - 30, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec + 5 })],
      [makeItem('claude', 'p15-b', { updated_at: curNowSec, hidden: undefined, hidden_updated_at: curNowSec, quota: { known: true, five_hour: { used: 88, resets_at: curNowSec + 3600 } } })],
    )
    assert.equal(fresherQuotaStaleHidden[0].quota.five_hour.used, 88, 'must adopt fresher quota')
    assert.equal(fresherQuotaStaleHidden[0].hidden, true, 'must keep newer hidden state even when quota updated_at is newer')
    assert.equal(fresherQuotaStaleHidden[0].hidden_updated_at, curNowSec + 5)

    // In-flight pendingHiddenKeys lock protects optimistic hidden state against any concurrent GET.
    const pendingKey = 'claude\0p15-c'
    const lockedPending = mergeSubscriptionItems(
      [makeItem('claude', 'p15-c', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec })],
      [makeItem('claude', 'p15-c', { updated_at: curNowSec, hidden: undefined, hidden_updated_at: curNowSec + 10 })],
      new Set([pendingKey]),
    )
    assert.equal(lockedPending[0].hidden, true, 'in-flight pending hidden key must not be overwritten by concurrent GET')

    // P1-4 pure regression: applyAuthoritativeHiddenItem replaces promoted host:<id> with ws:<id> cleanly.
    const promotedApplied = applyAuthoritativeHiddenItem(
      [
        makeItem('opencode', 'host:10', { updated_at: 0, quota: { known: false }, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec }),
        makeItem('claude', 'other', { updated_at: curNowSec }),
      ],
      'opencode\0host:10',
      makeItem('opencode', 'ws:abc123', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec }),
    )
    assert.deepEqual(promotedApplied.map((x) => x.account_key), ['ws:abc123', 'other'])
    assert.equal(promotedApplied[0].hidden, true)
  }

  // Interactive hide / undo / expand hidden / all-hidden / signed_out reload flow.
  {
    i18nMod.setLang('zh-CN')
    toasts.length = 0
    const { ApiError: StubApiError } = await import(apiStubUrl)
    const hiddenCalls = []
    let serverList = [
      makeItem('claude', 'sub-claude', { updated_at: curNowSec - 30 }),
      makeItem('codex', 'sub-codex', { updated_at: curNowSec - 30, can_refresh: false, refresh_reason: 'passive_only' }),
    ]
    apiHandler = (method, path, body) => {
      if (method === 'GET' && path === '/api/subscriptions') {
        return Promise.resolve({ items: serverList, server_time: curNowSec, cooldown_seconds: 300 })
      }
      if (method === 'POST' && path === '/api/subscriptions/hidden') {
        hiddenCalls.push(body)
        serverList = serverList.map((it) => {
          if (it.provider !== body.provider || it.account_key !== body.account_key) return it
          const nextRev = Math.max(curNowSec, (it.hidden_updated_at ?? 0) + 1)
          return {
            ...it,
            hidden: body.hidden || undefined,
            hidden_at: body.hidden ? curNowSec : undefined,
            hidden_updated_at: nextRev,
          }
        })
        const updated = serverList.find((it) => it.provider === body.provider && it.account_key === body.account_key)
        return Promise.resolve({ item: updated, server_time: curNowSec })
      }
      if (method === 'POST' && path === '/api/subscriptions/refresh') {
        serverList = serverList.filter((it) => !(it.provider === body.provider && it.account_key === body.account_key))
        return Promise.reject(new StubApiError(409, 'signed_out', 'signed out on host'))
      }
      throw new Error(`unexpected api call: ${method} ${path}`)
    }

    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    const renderSec = () => {
      sIdx = 0
      hookEffects.length = 0
      return SubscriptionsSection({ heading: false })
    }

    // Both cards visible initially; Refresh all uses redesigned .subs-toolbar-btn.
    let tree = renderSec()
    const initRefreshAll = findAll(tree, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-all-btn'))[0]
    assert.ok(initRefreshAll, 'Refresh all button renders')
    assert.match(String(initRefreshAll.props.className), /\bsubs-toolbar-btn\b/, 'Refresh all must use redesigned .subs-toolbar-btn')
    let cardEls = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cardEls.length, 2)

    // Hide Codex card (even though can_refresh=false, hide button must render).
    const codexCardRendered = SubscriptionCard(cardEls[1].props)
    const hideBtn = findAll(codexCardRendered, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-hide-btn'))[0]
    assert.ok(hideBtn, 'passive Codex card must render hide button')
    await hideBtn.props.onClick()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(hiddenCalls.length, 1)
    assert.deepEqual(hiddenCalls[0], { provider: 'codex', account_key: 'sub-codex', hidden: true })
    assert.equal(toasts.length, 1)
    assert.match(toasts[0].msg, /已隐藏 Codex/)
    assert.equal(toasts[0].action?.label, '撤销', 'hide toast must include Undo action')

    // Now 1 visible card + collapsed disclosure + header Hidden (1) toggle button.
    tree = renderSec()
    cardEls = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cardEls.length, 1)
    assert.equal(cardEls[0].props.item.account_key, 'sub-claude')
    const hiddenToggleBtn = findAll(tree, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-hidden-toggle-btn'))[0]
    assert.ok(hiddenToggleBtn, 'header Hidden (N) button must render when hidden items exist')
    assert.equal(textOf(hiddenToggleBtn), '已隐藏（1）')
    assert.equal(findAll(tree, (el) => el.props?.className === 'subs-hidden-row').length, 0, 'hidden list must be collapsed by default')

    // Expand hidden disclosure -> renders hidden row with Show button.
    hiddenToggleBtn.props.onClick()
    tree = renderSec()
    const hiddenRows = findAll(tree, (el) => el.props?.className === 'subs-hidden-row')
    assert.equal(hiddenRows.length, 1, 'expanding hidden toggle must reveal hidden rows')

    // Hide the last remaining visible card -> renders all-hidden notice instead of EmptyState.
    const claudeCardRendered = SubscriptionCard(cardEls[0].props)
    const hideClaudeBtn = findAll(claudeCardRendered, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-hide-btn'))[0]
    await hideClaudeBtn.props.onClick()
    await Promise.resolve()
    await Promise.resolve()
    tree = renderSec()
    assert.equal(findAll(tree, (el) => el.props?.className === 'subs-all-hidden').length, 1, 'hiding all items must render .subs-all-hidden instead of EmptyState')
    assert.equal(findAll(tree, (el) => el.props?.className === 'empty').length, 0)

    // Click Undo on the second toast -> restores Claude card.
    await toasts[1].action.run()
    await Promise.resolve()
    await Promise.resolve()
    tree = renderSec()
    cardEls = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cardEls.length, 1)
    assert.equal(cardEls[0].props.item.account_key, 'sub-claude')

    // Refresh Claude when server reports 409 signed_out -> toasts subs.errSignedOut and reloads to remove it.
    toasts.length = 0
    const claudeRefreshedRendered = SubscriptionCard(cardEls[0].props)
    const claudeRefreshBtn = findAll(claudeRefreshedRendered, (el) => el.type === 'button' && String(el.props.className || '').includes('subs-refresh-btn'))[0]
    await claudeRefreshBtn.props.onClick()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(toasts.length, 1)
    assert.equal(toasts[0].msg, '该订阅已在主机上退出登录，已从列表移除。')
    tree = renderSec()
    assert.equal(findAll(tree, (el) => el.type === SubscriptionCard).length, 0, 'signed_out card must be removed after reload')

    for (const fn of cleanups) fn()
  }

  // Interactive P1-4 & P1-5 regression:
  // 1. Late GET /api/subscriptions (same updated_at) arriving AFTER hide or AFTER undo
  //    must NOT revert hidden/restored state or re-add hidden card to refreshable count.
  // 2. Late GET arriving WHILE POST /api/subscriptions/hidden is in flight must preserve
  //    optimistic hidden state.
  // 3. OpenCode host:<id> promoted to ws:<id> in POST /api/subscriptions/hidden response
  //    replaces old key cleanly and Undo uses the promoted ws:<id> key without 404.
  {
    i18nMod.setLang('zh-CN')
    toasts.length = 0
    let getSeq = 0
    let resolveLateGetBeforeHide = null
    let resolveLateGetWhileHidden = null
    let resolvePendingHide = null
    const hiddenReqs = []
    const cardA = makeItem('claude', 'race-claude', { updated_at: curNowSec - 30, hidden_updated_at: 0 })
    const cardOC = makeItem('opencode', 'host:77', { updated_at: 0, quota: { known: false }, hidden_updated_at: 0 })
    const promotedOC = makeItem('opencode', 'ws:promoted77', { updated_at: curNowSec, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec })
    let serverHiddenRev = curNowSec

    apiHandler = (method, path, body) => {
      if (method === 'GET' && path === '/api/subscriptions') {
        getSeq++
        if (getSeq === 1) {
          return Promise.resolve({ items: [cardA, cardOC], server_time: curNowSec, cooldown_seconds: 300 })
        }
        if (getSeq === 2) {
          return new Promise((resolve) => {
            resolveLateGetBeforeHide = resolve
          })
        }
        return new Promise((resolve) => {
          resolveLateGetWhileHidden = resolve
        })
      }
      if (method === 'POST' && path === '/api/subscriptions/hidden') {
        hiddenReqs.push(body)
        if (body.provider === 'claude' && body.hidden === true) {
          return new Promise((resolve) => {
            resolvePendingHide = resolve
          })
        }
        if (body.provider === 'claude' && body.hidden === false) {
          serverHiddenRev += 1
          return Promise.resolve({
            item: { ...cardA, hidden: undefined, hidden_at: undefined, hidden_updated_at: serverHiddenRev },
            server_time: curNowSec,
          })
        }
        if (body.provider === 'opencode' && body.account_key === 'host:77' && body.hidden === true) {
          return Promise.resolve({ item: promotedOC, server_time: curNowSec })
        }
        if (body.provider === 'opencode' && body.account_key === 'ws:promoted77' && body.hidden === false) {
          return Promise.resolve({
            item: { ...promotedOC, hidden: undefined, hidden_at: undefined, hidden_updated_at: curNowSec + 1 },
            server_time: curNowSec,
          })
        }
      }
      throw new Error(`unexpected api call: ${method} ${path} ${JSON.stringify(body)}`)
    }

    hookStates.length = 0
    sIdx = 0
    hookEffects.length = 0
    SubscriptionsSection({ heading: false })
    const cleanups = []
    for (const eff of hookEffects) {
      const ret = eff.fn()
      if (typeof ret === 'function') cleanups.push(ret)
    }
    await Promise.resolve()
    await Promise.resolve()

    const renderSec = () => {
      sIdx = 0
      hookEffects.length = 0
      return SubscriptionsSection({ heading: false })
    }

    // Start a GET before hiding (simulating background load/poll), then click Hide on Claude (stays in flight).
    let tree = renderSec()
    const loadEff = hookEffects[1]
    loadEff.fn()
    let cards = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cards.length, 2)
    const claudeHideBtn = findAll(SubscriptionCard(cards[0].props), (el) => el.type === 'button' && String(el.props.className || '').includes('subs-hide-btn'))[0]
    assert.ok(claudeHideBtn, 'claude card must render hide button')
    const hidePromise = claudeHideBtn.props.onClick()
    void hidePromise
    await Promise.resolve()

    // While POST /api/subscriptions/hidden is in flight, resolve the stale pre-hide GET!
    resolveLateGetBeforeHide({ items: [cardA, cardOC], server_time: curNowSec, cooldown_seconds: 300 })
    await Promise.resolve()
    await Promise.resolve()

    // Claude MUST remain optimistically hidden (not overwritten by stale GET) and Refresh All count excludes it.
    tree = renderSec()
    cards = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cards.length, 1, 'stale GET during in-flight hide must not resurface hidden card')
    assert.equal(cards[0].props.item.account_key, 'host:77')
    const countBadge = findAll(tree, (el) => el.type === 'span' && String(el.props.className || '').includes('subs-toolbar-count'))[0]
    assert.equal(textOf(countBadge), '1', 'refreshable count must stay 1 while hidden card is excluded')

    // Now finish the hide POST with server hidden_updated_at = curNowSec, then trigger another GET (returning hidden=true, rev=curNowSec),
    // then click Undo (rev=curNowSec+1), then resolve that stale hidden GET!
    resolvePendingHide({
      item: { ...cardA, hidden: true, hidden_at: curNowSec, hidden_updated_at: serverHiddenRev },
      server_time: curNowSec,
    })
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(toasts.length, 1)

    tree = renderSec()
    hookEffects[1].fn() // starts GET #3 (resolveLateGetWhileHidden)
    await toasts[0].action.run() // Undo -> rev = curNowSec + 1
    await Promise.resolve()
    await Promise.resolve()

    resolveLateGetWhileHidden({
      items: [{ ...cardA, hidden: true, hidden_at: curNowSec, hidden_updated_at: curNowSec }, cardOC],
      server_time: curNowSec,
      cooldown_seconds: 300,
    })
    await Promise.resolve()
    await Promise.resolve()

    tree = renderSec()
    cards = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cards.length, 2, 'stale GET with hidden=true must not re-hide card after Undo')
    assert.equal(cards[0].props.item.account_key, 'race-claude')

    // P1-4 interactive: hide OpenCode host:77 -> server returns promoted ws:promoted77 ->
    // old host:77 is replaced cleanly and Undo calls POST with ws:promoted77!
    const ocHideBtn = findAll(SubscriptionCard(cards[1].props), (el) => el.type === 'button' && String(el.props.className || '').includes('subs-hide-btn'))[0]
    await ocHideBtn.props.onClick()
    await Promise.resolve()
    await Promise.resolve()

    tree = renderSec()
    cards = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cards.length, 1, 'promoted OpenCode card must stay hidden after replacement')
    assert.equal(toasts.length, 2)

    await toasts[1].action.run()
    await Promise.resolve()
    await Promise.resolve()
    assert.deepEqual(
      hiddenReqs[hiddenReqs.length - 1],
      { provider: 'opencode', account_key: 'ws:promoted77', hidden: false },
      'Undo toast after promotion must target promoted ws:promoted77 key',
    )
    tree = renderSec()
    cards = findAll(tree, (el) => el.type === SubscriptionCard)
    assert.equal(cards.length, 2)
    assert.equal(cards[1].props.item.account_key, 'ws:promoted77', 'old host:77 must be replaced by ws:promoted77 without duplicates')

    for (const fn of cleanups) fn()
  }

  // Palette pending subs-refresh-all TTL & StrictMode lifecycle tests:
  // 1) Normal mount within 15s executes refresh-all when initial GET finishes.
  // 2) React StrictMode synthetic mount -> unmount -> remount within 15s preserves entry and executes.
  // 3) Delayed load (> 15s after queue) drops the stale pending refresh-all.
  // 4) Account switch during load drops the pending refresh-all.
  {
    const realDateNow = Date.now
    const prevUid = globalThis.__corralStorageUid
    const runScenario = async ({ strictMode, delayMs, switchUidDuringLoad = false, liveEvent = false }) => {
      winListeners.clear()
      let fakeNow = 1_700_000_000_000
      Date.now = () => fakeNow
      globalThis.__corralStorageUid = 42
      toasts.length = 0
      const refreshCalls = []
      let resolveGet = null
      const card = makeItem('claude', 'ttl-claude', {
        can_refresh: true,
        next_refresh_at: 0,
        updated_at: Math.floor(fakeNow / 1000) - 600,
      })
      apiHandler = (method, path, body) => {
        if (method === 'GET' && path === '/api/subscriptions') {
          return new Promise((resolve) => {
            resolveGet = resolve
          })
        }
        if (method === 'POST' && path === '/api/subscriptions/refresh') {
          refreshCalls.push(body)
          return Promise.resolve({
            item: { ...card, updated_at: Math.floor(fakeNow / 1000) },
            changed: true,
            server_time: Math.floor(fakeNow / 1000),
          })
        }
        throw new Error(`unexpected api call in palette TTL test: ${method} ${path}`)
      }

      paletteLogicMod.clearPendingPaletteAction()
      if (!liveEvent) {
        paletteLogicMod.queuePendingPaletteAction({ type: 'subs-refresh-all' }, fakeNow)
      }

      hookStates.length = 0
      sIdx = 0
      hookEffects.length = 0
      SubscriptionsSection({ heading: false })
      const cleanups = []
      const paletteMountIdx = hookEffects.length - 2
      const subsLoadedIdx = hookEffects.length - 1
      for (let i = 0; i < hookEffects.length; i++) {
        const ret = hookEffects[i].fn()
        if (typeof ret === 'function') cleanups[i] = ret
      }

      if (liveEvent) {
        // Dispatch live PALETTE_ACTION_EVENT while items === null
        paletteLogicMod.dispatchPaletteAction({ type: 'subs-refresh-all' })
      }

      if (strictMode) {
        // Simulate StrictMode synthetic unmount -> remount before data finishes loading
        cleanups[paletteMountIdx]?.()
        const ret2 = hookEffects[paletteMountIdx].fn()
        cleanups[paletteMountIdx] = typeof ret2 === 'function' ? ret2 : undefined
      }

      fakeNow += delayMs
      if (switchUidDuringLoad) globalThis.__corralStorageUid = 99
      assert.ok(resolveGet, 'initial GET /api/subscriptions must be started')
      resolveGet({
        items: [card],
        server_time: Math.floor(fakeNow / 1000),
        cooldown_seconds: 300,
      })
      await Promise.resolve()
      await Promise.resolve()

      // Re-render now that items !== null (subsLoaded flips false -> true) and run subsLoaded effect
      sIdx = 0
      hookEffects.length = 0
      SubscriptionsSection({ heading: false })
      hookEffects[subsLoadedIdx].fn()
      await Promise.resolve()
      await Promise.resolve()
      await Promise.resolve()

      for (const fn of cleanups) fn?.()
      paletteLogicMod.clearPendingPaletteAction()
      return refreshCalls.length
    }

    try {
      assert.equal(await runScenario({ strictMode: false, delayMs: 5_000 }), 1, 'normal mount within 15s must trigger refresh-all')
      assert.equal(await runScenario({ strictMode: true, delayMs: 5_000 }), 1, 'StrictMode remount within 15s must still trigger refresh-all')
      assert.equal(
        await runScenario({ strictMode: false, delayMs: paletteLogicMod.PENDING_PALETTE_ACTION_TTL_MS + 1_000 }),
        0,
        'delayed load > 15s must drop stale pending refresh-all',
      )
      assert.equal(
        await runScenario({ strictMode: true, delayMs: paletteLogicMod.PENDING_PALETTE_ACTION_TTL_MS + 1_000 }),
        0,
        'StrictMode remount with delayed load > 15s must drop stale pending refresh-all',
      )
      assert.equal(
        await runScenario({ strictMode: false, delayMs: 2_000, switchUidDuringLoad: true }),
        0,
        'uid change before load completes must drop pending refresh-all',
      )
      assert.equal(
        await runScenario({ strictMode: false, delayMs: 5_000, liveEvent: true }),
        1,
        'live PALETTE_ACTION_EVENT while loading within 15s must trigger refresh-all',
      )
      assert.equal(
        await runScenario({ strictMode: false, delayMs: paletteLogicMod.PENDING_PALETTE_ACTION_TTL_MS + 1_000, liveEvent: true }),
        0,
        'live PALETTE_ACTION_EVENT while loading > 15s must drop stale refresh-all',
      )
    } finally {
      winListeners.clear()
      Date.now = realDateNow
      if (prevUid === undefined) delete globalThis.__corralStorageUid
      else globalThis.__corralStorageUid = prevUid
      paletteLogicMod.clearPendingPaletteAction()
    }
  }

  // P1-3 regression: window focus / visibilitychange / online must strictly respect
  // HTTP 429 Retry-After: 60 backoff in real LoadRetryController for both
  // hasData()===true (refreshRetrying) and hasData()===false (autoRetrying),
  // re-arming the timer for the remaining window and firing only at the 60s mark.
  {
    const realDateNow = Date.now
    const realSetTimeout = globalThis.setTimeout
    const realClearTimeout = globalThis.clearTimeout
    const realDoc = globalThis.document
    let fakeNow = 1_700_000_000_000
    const scheduledTimers = new Map()
    let nextTimerId = 1
    const docListeners = new Map()

    const bootRetryUrl = loadTsMod('../src/bootRetry.ts')
    const realLoadRetryUrl = loadTsMod('../src/loadRetry.ts', { "'./bootRetry'": `'${bootRetryUrl}'` })
    const realPageUrl = loadTsMod(
      '../src/pages/Subscriptions.tsx',
      {
        "import { useCallback, useEffect, useId, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent } from 'react'":
          'const { useCallback, useEffect, useId, useMemo, useRef, useState } = globalThis.__SUBS_HOOKS__',
        "'lucide-react'": `'${iconsStubUrl}'`,
        "'../api'": `'${apiStubUrl}'`,
        "'../loadRetry'": `'${realLoadRetryUrl}'`,
        "'../connect'": `'${connectStubUrl}'`,
        "'../i18n'": `'${i18nUrl}'`,
        "'../router'": `'${routerStubUrl}'`,
        "'../components/ui'": `'${uiStubUrl}'`,
        "'../terminal/agentIcons'": `'${agentIconStubUrl}'`,
        "'../terminal/agyAccountSwitchModal'": `'${agySwitchModalStubUrl}'`,
        "'../terminal/quotaPlan'": `'${quotaPlanUrl}'`,
        "'./pageText'": `'${pageTextUrl}'`,
        "'../paletteLogic'": `'${paletteLogicUrl}'`,
        "'../terminal/subscriptions'": `'${subsHelperUrl}'`,
      },
      true,
    )
    const { SubscriptionsSection: RealSubscriptionsSection } = await import(realPageUrl)
    const { ApiError: StubApiError } = await import(apiStubUrl)

    Date.now = () => fakeNow
    globalThis.setTimeout = (fn, ms) => {
      const id = nextTimerId++
      scheduledTimers.set(id, { fn, at: fakeNow + ms })
      return id
    }
    globalThis.clearTimeout = (id) => {
      scheduledTimers.delete(id)
    }
    globalThis.document = {
      documentElement: { lang: 'zh-CN' },
      hidden: false,
      addEventListener(type, fn) {
        let set = docListeners.get(type)
        if (!set) {
          set = new Set()
          docListeners.set(type, set)
        }
        set.add(fn)
      },
      removeEventListener(type, fn) {
        docListeners.get(type)?.delete(fn)
      },
      dispatchEvent(ev) {
        const set = docListeners.get(ev?.type)
        if (set) for (const fn of [...set]) fn(ev)
        return true
      },
    }

    const flushMicrotasks = async () => {
      for (let i = 0; i < 8; i++) await Promise.resolve()
    }
    const advanceTimers = async (ms) => {
      const target = fakeNow + ms
      while (true) {
        let nextId = null
        let nextAt = Infinity
        for (const [id, entry] of scheduledTimers) {
          if (entry.at <= target && entry.at < nextAt) {
            nextAt = entry.at
            nextId = id
          }
        }
        if (nextId === null) break
        const entry = scheduledTimers.get(nextId)
        scheduledTimers.delete(nextId)
        fakeNow = entry.at
        entry.fn()
        await flushMicrotasks()
      }
      fakeNow = target
    }

    const cleanups = []
    try {
      // Sub-case A: hasData() === true -> focus triggers 429 Retry-After: 60 ->
      // hide/show visibilitychange, online, and repeated focus at +1s..+59s must NOT
      // fire early; remaining timer fires at exactly +60s.
      winListeners.clear()
      docListeners.clear()
      scheduledTimers.clear()
      globalThis.document.hidden = false
      let getCount = 0
      const card = makeItem('claude', 'p13-claude', { updated_at: Math.floor(fakeNow / 1000) - 60 })
      apiHandler = (method, path) => {
        if (method === 'GET' && path === '/api/subscriptions') {
          getCount++
          if (getCount === 1) {
            return Promise.resolve({ items: [card], server_time: Math.floor(fakeNow / 1000), cooldown_seconds: 300 })
          }
          if (getCount === 2) {
            const err = new StubApiError(429, 'rate_limited', 'too many requests', { retry_after: 60 })
            err.retryAfter = '60'
            return Promise.reject(err)
          }
          return Promise.resolve({ items: [card], server_time: Math.floor(fakeNow / 1000), cooldown_seconds: 300 })
        }
        throw new Error(`unexpected api call in P1-3 test: ${method} ${path}`)
      }

      hookStates.length = 0
      sIdx = 0
      hookEffects.length = 0
      RealSubscriptionsSection({ heading: false })
      for (const eff of hookEffects) {
        const ret = eff.fn()
        if (typeof ret === 'function') cleanups.push(ret)
      }
      await flushMicrotasks()
      assert.equal(getCount, 1, 'initial mount load must succeed once')

      // Advance > 5 minutes (300s): first focus check triggers GET #2 which returns HTTP 429 Retry-After: 60.
      await advanceTimers(300_000)
      window.dispatchEvent({ type: 'focus' })
      await flushMicrotasks()
      assert.equal(getCount, 2, 'focus after 5 minutes must trigger one freshness check')

      // At +1s: hide tab then return visible, and fire online -> must NOT fire early and must re-arm 59s timer.
      await advanceTimers(1000)
      globalThis.document.hidden = true
      document.dispatchEvent({ type: 'visibilitychange' })
      assert.equal(scheduledTimers.size, 0, 'P1-3 (hasData=true): hiding tab must clear retry timer')
      globalThis.document.hidden = false
      document.dispatchEvent({ type: 'visibilitychange' })
      await flushMicrotasks()
      assert.equal(getCount, 2, 'P1-3 (hasData=true): visibilitychange during 60s 429 backoff must not fire early')
      assert.equal(scheduledTimers.size, 1, 'P1-3 (hasData=true): visibilitychange must re-arm remaining 59s timer')

      window.dispatchEvent({ type: 'online' })
      await flushMicrotasks()
      assert.equal(getCount, 2, 'P1-3 (hasData=true): online during 60s 429 backoff must not fire early')

      // Repeated window focuses during remaining backoff up to 59.999s MUST obey the 60s Retry-After backoff.
      for (const deltaMs of [1000, 1000, 1000, 55_999]) {
        await advanceTimers(deltaMs)
        window.dispatchEvent({ type: 'focus' })
        await flushMicrotasks()
        assert.equal(
          getCount,
          2,
          `P1-3 (hasData=true): focus during 60s 429 Retry-After backoff must not fire duplicate GET`,
        )
      }

      // At exactly +60s (1ms later): re-armed retry timer itself fires GET #3!
      await advanceTimers(1)
      assert.equal(getCount, 3, 'P1-3 (hasData=true): re-armed timer must fire at 60s Retry-After boundary')

      for (const fn of cleanups.splice(0)) fn()

      // Sub-case B: hasData() === false -> initial mount GET returns 429 Retry-After: 60 ->
      // hide/show visibilitychange and online at +1s must NOT fire early; re-armed 59s timer fires at +60s.
      winListeners.clear()
      docListeners.clear()
      scheduledTimers.clear()
      globalThis.document.hidden = false
      let initGetCount = 0
      apiHandler = (method, path) => {
        if (method === 'GET' && path === '/api/subscriptions') {
          initGetCount++
          if (initGetCount === 1) {
            const err = new StubApiError(429, 'rate_limited', 'too many requests', { retry_after: 60 })
            err.retryAfter = '60'
            return Promise.reject(err)
          }
          return Promise.resolve({ items: [card], server_time: Math.floor(fakeNow / 1000), cooldown_seconds: 300 })
        }
        throw new Error(`unexpected api call in P1-3 initial test: ${method} ${path}`)
      }

      hookStates.length = 0
      sIdx = 0
      hookEffects.length = 0
      RealSubscriptionsSection({ heading: false })
      for (const eff of hookEffects) {
        const ret = eff.fn()
        if (typeof ret === 'function') cleanups.push(ret)
      }
      await flushMicrotasks()
      assert.equal(initGetCount, 1, 'P1-3 (hasData=false): initial GET runs once and hits 429')

      await advanceTimers(1000)
      globalThis.document.hidden = true
      document.dispatchEvent({ type: 'visibilitychange' })
      assert.equal(scheduledTimers.size, 0, 'P1-3 (hasData=false): hiding tab must clear retry timer')
      globalThis.document.hidden = false
      document.dispatchEvent({ type: 'visibilitychange' })
      await flushMicrotasks()
      assert.equal(initGetCount, 1, 'P1-3 (hasData=false): visibilitychange during 60s 429 backoff must not fire early')
      assert.equal(scheduledTimers.size, 1, 'P1-3 (hasData=false): visibilitychange must re-arm remaining 59s timer')

      window.dispatchEvent({ type: 'online' })
      await flushMicrotasks()
      assert.equal(initGetCount, 1, 'P1-3 (hasData=false): online during 60s 429 backoff must not fire early')

      await advanceTimers(58_999)
      assert.equal(initGetCount, 1, 'P1-3 (hasData=false): must not fire before 60s Retry-After expires')
      await advanceTimers(1)
      assert.equal(initGetCount, 2, 'P1-3 (hasData=false): re-armed timer must fire at 60s Retry-After boundary')
    } finally {
      for (const fn of cleanups) fn()
      winListeners.clear()
      docListeners.clear()
      scheduledTimers.clear()
      Date.now = realDateNow
      globalThis.setTimeout = realSetTimeout
      globalThis.clearTimeout = realClearTimeout
      globalThis.document = realDoc
    }
  }
}

// 12. Subscriptions.tsx, Conversation.tsx, Settings.tsx, and app.tsx wiring checks.
const pageSrc = readFileSync(fileURLToPath(new URL('../src/pages/Subscriptions.tsx', import.meta.url)), 'utf8')
assert.match(pageSrc, /startSubscriptionRefreshPoll\(/, 'Subscriptions.tsx must use startSubscriptionRefreshPoll')
assert.match(pageSrc, /subscriptionRefreshButtonState\(/, 'Subscriptions.tsx must use subscriptionRefreshButtonState')
assert.match(pageSrc, /otherRefreshing=\{refreshingKey !== '' && refreshingKey !== itemKey\}/, 'Subscriptions.tsx must pass otherRefreshing to sibling cards')
assert.match(pageSrc, /t\('subs\.updating'\)/, 'Subscriptions.tsx must display subs.updating indicator')
assert.doesNotMatch(pageSrc, /subs-stale-note/, 'Subscriptions.tsx must not render duplicate stale banner')
assert.doesNotMatch(pageSrc, /subs-passive-note/, 'Subscriptions.tsx must not render duplicate top-right passive source label')
assert.match(pageSrc, /subscriptionWindowDetailMode\(/, 'Subscriptions.tsx must use subscriptionWindowDetailMode for stale countdown handling')
assert.match(pageSrc, /subscriptionWindowForecast\(/, 'Subscriptions.tsx must use subscriptionWindowForecast')
assert.match(pageSrc, /subscriptionUpdateMode\(/, 'Subscriptions.tsx must display per-provider update modes')
assert.match(pageSrc, /useConnect\(/, 'Subscriptions.tsx must reuse useConnect for opening offline hosts')
assert.match(pageSrc, /t\('subs\.offlineAutoUpdate'/, 'Subscriptions.tsx must render offline auto-update guidance')
assert.match(pageSrc, /t\('subs\.offlineManualRefresh'/, 'Subscriptions.tsx must render offline manual-refresh guidance for non-auto providers')
assert.match(pageSrc, /t\('subs\.openHost'\)/, 'Subscriptions.tsx must render open-host button when offline')
assert.match(pageSrc, /\{item\.can_refresh && \(/, 'Subscriptions.tsx must hide refresh button when host is offline')
assert.match(pageSrc, /subscriptionRefreshResultToastKey\(/, 'Subscriptions.tsx must handle unchanged refresh toast')
assert.match(pageSrc, /subscriptionBackgroundErrorKey\(/, 'Subscriptions.tsx must show background refresh error inline')
assert.match(pageSrc, /subs-via-banner/, 'Subscriptions.tsx must render relay banner when opened from a relay session')

assert.match(pageSrc, /mergeSubscriptionItems\(/, 'Subscriptions.tsx must merge load/poll responses per card')

const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
assert.match(convoSrc, /openSettingsModal\('subscriptions',\s*\{\s*via:\s*where\s*\}\)/, 'Conversation.tsx status bar via item must open Subscriptions with via context')
assert.match(convoSrc, /className="wb-via"/, 'Conversation.tsx status bar via item must use clickable wb-via styling')
assert.match(convoSrc, /<button[\s\S]*?className="convo-runs-item convo-runs-via"[\s\S]*?openSettingsModal\('subscriptions',\s*\{\s*via:\s*where\s*\}\)/, 'narrow bottom bar via item must be a clickable button opening Subscriptions with via')
assert.match(convoSrc, /className="convo-runs-via-link"[\s\S]*?openSettingsModal\('subscriptions',\s*\{\s*via:\s*where\s*\}\)/, 'narrow details popover via item must be a clickable button opening Subscriptions with via')
assert.match(convoSrc, /quotaWindowCapturedAt\(/, 'QuotaChip must resolve per-window capture time')
assert.match(convoSrc, /winAt <= 0 \|\| isSubscriptionStale\(winAt, now\)/, 'QuotaChip must suppress forecast when window capture time is missing or stale')
assert.match(convoSrc, /subscriptionWindowForecast\(/, 'QuotaChip must apply forecast rules to status bar tone and tooltip')

const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const settingsModalSrc = readFileSync(fileURLToPath(new URL('../src/pages/settingsModal.ts', import.meta.url)), 'utf8')
assert.match(settingsModalSrc, /\/subscriptions\?via=/, 'openSettingsModal must pass via query param on mobile /subscriptions navigation')
assert.match(settingsSrc, /<SubscriptionsSection via=\{props\.subscriptionsVia\}/, 'Settings.tsx must forward subscriptionsVia to SubscriptionsSection')

// 13. CSS & i18n checks: 2-column grid, forecast bar stripes, touch target ::after, neutral stale badge, bilingual copy.
const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
assert.doesNotMatch(cssSrc, /\.subs-badge\.is-stale\s*\{[^}]*--danger-soft/, 'stale badge must not use pink --danger-soft')
assert.doesNotMatch(cssSrc, /\.subs-stale-note\b/, 'duplicate .subs-stale-note banner CSS must be removed')
assert.match(cssSrc, /@container subs-wrap \(min-width:\s*560px\)/, 'subscriptions list must switch to 2 columns in wide containers')
assert.match(cssSrc, /\.subs-bar-proj\s*\{[^}]*repeating-linear-gradient/, 'forecast segment must use striped gradient')
assert.match(cssSrc, /\.subs-refresh-btn::after\s*\{[^}]*width:\s*44px;[^}]*height:\s*44px/, 'icon refresh button must expand touch hit area to 44px on coarse pointers')
assert.match(cssSrc, /\.subs-head-meta:not\(\.subs-updating\)\s*\{[^}]*display:\s*block;[^}]*text-overflow:\s*ellipsis/, 'non-updating .subs-head-meta must use display: block for clean ellipsis truncation')
assert.match(cssSrc, /\.subs-head-meta\.subs-updating\s*\{[^}]*display:\s*inline-flex;/, 'updating .subs-head-meta must remain inline-flex for spinner alignment')
assert.match(cssSrc, /\.wb-via\s*\{[^}]*text-decoration-style:\s*dashed/, 'clickable status bar via chip must have dashed underline')
assert.doesNotMatch(pageSrc, /emitSubscriptionQuotaSync\(/, 'Subscriptions.tsx must not directly clobber multi-account agy/claude QuotaChip payloads')
assert.match(pageSrc, /emitSubscriptionQuotaInvalidate\(/, 'Subscriptions.tsx must invalidate agy and claude host caches instead of direct payload overwrite')
assert.match(pageSrc, /title=\{t\('subs\.forecastTip'\)\}/, 'Subscriptions.tsx must render pace forecast tooltip')
assert.match(pageSrc, /subs\.cooldownWaitAgy/, 'Subscriptions.tsx must explain 15-minute provider rate limit on agy cooldown')

assert.match(cssSrc, /\.subs-head-actions\s*\{/, 'subscriptions header must define .subs-head-actions toolbar layout')
assert.match(cssSrc, /\.subs-toolbar-btn\s*\{/, 'subscriptions toolbar must define compact .subs-toolbar-btn styling')
assert.match(cssSrc, /\.subs-hide-btn::after\s*\{[^}]*width:\s*44px;[^}]*height:\s*44px/, 'hide icon button must expand touch hit area to 44px on coarse pointers')
assert.match(cssSrc, /\.subs-hidden-disclosure\s*\{/, 'subscriptions must style collapsed hidden disclosure footer')
assert.match(cssSrc, /\.subs-all-hidden\s*\{/, 'subscriptions must style all-hidden state card')
assert.match(pageSrc, /\/api\/subscriptions\/hidden/, 'Subscriptions.tsx must call POST /api/subscriptions/hidden')
assert.match(pageSrc, /err\.code === 'signed_out'/, 'Subscriptions.tsx must reload on signed_out')
assert.match(pageSrc, /subs\.hiddenToast/, 'Subscriptions.tsx must show undoable toast on hide')
assert.match(pageSrc, /const canSwitchAgyInline = canSwitchAgy && !isAccountInactive/, 'Subscriptions.tsx must hide inline switch button on inactive historical AGY cards')
assert.match(pageSrc, /className="subs-switch-btn"\s+aria-label=\{t\('agySwitch\.switchAction'\)\}/, 'inline .subs-switch-btn must expose aria-label for narrow icon-only mode')
assert.match(cssSrc, /@container subs-wrap \(max-width: 420px\)[\s\S]*?\.subs-switch-btn\s*\{\s*width:\s*24px;\s*padding:\s*0;\s*justify-content:\s*center;\s*\}\s*\.subs-switch-btn span\s*\{\s*display:\s*none;\s*\}/, 'narrow mobile subs-wrap must collapse .subs-switch-btn to icon-only')
assert.match(cssSrc, /@container subs-wrap \(min-width: 560px\) and \(max-width: 780px\)[\s\S]*?\.subs-switch-btn\s*\{\s*width:\s*24px;\s*padding:\s*0;\s*justify-content:\s*center;\s*\}\s*\.subs-switch-btn span\s*\{\s*display:\s*none;\s*\}/, 'narrow 2-col settings modal subs-wrap must collapse .subs-switch-btn to icon-only')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'subs.hide',
  'subs.show',
  'subs.showAll',
  'subs.hiddenCount',
  'subs.hiddenToggleTip',
  'subs.hiddenSectionLabel',
  'subs.hiddenSectionLabelOne',
  'subs.hiddenToast',
  'subs.allHiddenTitle',
  'subs.allHiddenTitleOne',
  'subs.allHiddenHint',
  'subs.manageHidden',
  'subs.collapseHidden',
  'subs.errSignedOut',
  'subs.forecastTip',
  'subs.cooldownWaitAgy',
  'subs.windowExpiredNote',
  'subs.creditsExpiredNote',
  'subs.scopedCapNote',
  'subs.viaBanner',
  'subs.unfetchedBadge',
  'subs.modeAuto',
  'subs.modeLocalCache',
  'subs.modeManual',
  'subs.modePassive',
  'subs.refreshAll',
  'subs.unchanged',
  'subs.refreshFailedManual',
  'subs.offlineManualRefresh',
  'subs.windowUsedStale',
  'subs.scopedUsedStale',
  'subs.creditsUsedStale',
  'subs.fromDevinCache',
  'subs.fromCodexLogs',
  'subs.devinUnchanged',
  'subs.refreshTipDevin',
  'subs.refreshBusyOther',
  'subs.offlineAutoUpdate',
  'subs.openHost',
  'subs.refreshFailed',
  'subs.resetsInShort',
  'wb.quotaResetFiveHour',
  'wb.quotaResetWeekly',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
  assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}
assert.doesNotMatch(i18nSrc, /打开本页时会自动更新过期的数据/, 'subs.intro must not claim opening the page auto-updates all agents')
assert.doesNotMatch(i18nSrc, /Out-of-date figures refresh when you open this page/, 'English subs.intro must not claim opening the page auto-updates all agents')

console.log('subscriptions: all tests passed')
