import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

const srcPath = fileURLToPath(new URL('../src/terminal/subscriptions.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  SUBSCRIPTION_STALE_SEC,
  SUBSCRIPTION_POLL_EVERY_MS,
  SUBSCRIPTION_POLL_MAX_MS,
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
  subscriptionWindowDetailMode,
  subscriptionWindowState,
  providerDisplayName,
  providerIconProgram,
  subscriptionHostsSummary,
  subscriptionPrimaryHost,
  subscriptionSourceCopy,
  subscriptionRefreshResultToastKey,
  subscriptionRefreshErrorKey,
  subscriptionBackgroundErrorKey,
  sortSubscriptions,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

const now = 1800000000

// Staleness threshold: < 24h fresh, >= 24h stale.
assert.equal(isSubscriptionStale(now - 3600, now), false)
assert.equal(isSubscriptionStale(now - SUBSCRIPTION_STALE_SEC + 1, now), false)
assert.equal(isSubscriptionStale(now - SUBSCRIPTION_STALE_SEC, now), true)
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

// Unfetched refresh-only placeholder detection & sorting order (fresh -> unfetched -> stale).
assert.equal(isSubscriptionUnfetched({ updated_at: 0, quota: { known: false } }), true)
assert.equal(isSubscriptionUnfetched({ updated_at: now - 60, quota: { known: true } }), false)
assert.equal(isSubscriptionUnfetched({ updated_at: 0 }), false)

const sortedWithUnfetched = sortSubscriptions(
  [
    { provider: 'claude', account_key: 'stale', updated_at: now - SUBSCRIPTION_STALE_SEC - 10, quota: { known: true } },
    { provider: 'opencode', account_key: 'host:1', updated_at: 0, quota: { known: false } },
    { provider: 'devin', account_key: 'fresh', updated_at: now - 60, quota: { known: true } },
  ],
  now,
)
assert.deepEqual(
  sortedWithUnfetched.map((x) => x.account_key),
  ['fresh', 'host:1', 'stale'],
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

// Sorting: fresh before stale, newest first within each group.
const sorted = sortSubscriptions(
  [
    { provider: 'claude', account_key: 'stale-new', updated_at: now - SUBSCRIPTION_STALE_SEC - 10 },
    { provider: 'codex', account_key: 'fresh-old', updated_at: now - 600 },
    { provider: 'agy', account_key: 'fresh-new', updated_at: now - 60 },
    { provider: 'claude', account_key: 'stale-old', updated_at: now - SUBSCRIPTION_STALE_SEC * 3 },
  ],
  now,
)
assert.deepEqual(
  sorted.map((x) => x.account_key),
  ['fresh-new', 'fresh-old', 'stale-new', 'stale-old'],
)

// Manual refresh error code mapping.
assert.equal(subscriptionRefreshErrorKey('account_changed'), 'subs.accountChanged')
assert.equal(subscriptionRefreshErrorKey('host_offline'), 'subs.hostOfflineHint')
assert.equal(subscriptionRefreshErrorKey('opencode_not_running'), 'subs.opencodeNotRunning')
assert.equal(subscriptionRefreshErrorKey('opencode_unsupported'), 'subs.opencodeUnsupported')
assert.equal(subscriptionRefreshErrorKey('refresh_failed'), null)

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

// 9. Devin manual refresh toast & background error inline status mapping.
assert.equal(subscriptionRefreshResultToastKey('devin', true), 'subs.devinUnchanged')
assert.equal(subscriptionRefreshResultToastKey('devin', false), 'subs.refreshed')
assert.equal(subscriptionRefreshResultToastKey('opencode', true), 'subs.refreshed')
assert.equal(subscriptionBackgroundErrorKey(undefined), null)
assert.equal(subscriptionBackgroundErrorKey(''), null)
assert.equal(subscriptionBackgroundErrorKey('opencode_not_running'), 'subs.opencodeNotRunning')
assert.equal(subscriptionBackgroundErrorKey('account_changed'), 'subs.accountChanged')
assert.equal(subscriptionBackgroundErrorKey('refresh_failed'), 'subs.refreshFailed')
assert.equal(subscriptionBackgroundErrorKey('unknown_err'), 'subs.refreshFailed')

// 10. Subscriptions.tsx UI wiring: polling, stale deduplication, offline open-host flow, Devin refresh toast.
const pageSrc = readFileSync(fileURLToPath(new URL('../src/pages/Subscriptions.tsx', import.meta.url)), 'utf8')
assert.match(pageSrc, /startSubscriptionRefreshPoll\(/, 'Subscriptions.tsx must use startSubscriptionRefreshPoll')
assert.match(pageSrc, /t\('subs\.updating'\)/, 'Subscriptions.tsx must display subs.updating indicator')
assert.doesNotMatch(pageSrc, /subs-stale-note/, 'Subscriptions.tsx must not render duplicate stale banner')
assert.doesNotMatch(pageSrc, /subs-passive-note/, 'Subscriptions.tsx must not render duplicate top-right passive source label')
assert.match(pageSrc, /subscriptionWindowDetailMode\(/, 'Subscriptions.tsx must use subscriptionWindowDetailMode for stale countdown handling')
assert.match(pageSrc, /useConnect\(/, 'Subscriptions.tsx must reuse useConnect for opening offline hosts')
assert.match(pageSrc, /t\('subs\.offlineAutoUpdate'/, 'Subscriptions.tsx must render offline auto-update guidance')
assert.match(pageSrc, /t\('subs\.openHost'\)/, 'Subscriptions.tsx must render open-host button when offline')
assert.match(pageSrc, /\{item\.can_refresh && \(/, 'Subscriptions.tsx must hide refresh button when host is offline')
assert.match(pageSrc, /subscriptionRefreshResultToastKey\(/, 'Subscriptions.tsx must handle Devin unchanged toast')
assert.match(pageSrc, /subscriptionBackgroundErrorKey\(/, 'Subscriptions.tsx must show background refresh error inline')

// 11. CSS & i18n checks: neutral/soft stale badge (no pink danger-soft), bilingual copy without emojis.
const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
assert.doesNotMatch(cssSrc, /\.subs-badge\.is-stale\s*\{[^}]*--danger-soft/, 'stale badge must not use pink --danger-soft')
assert.doesNotMatch(cssSrc, /\.subs-stale-note\b/, 'duplicate .subs-stale-note banner CSS must be removed')

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
for (const key of [
  'subs.windowUsedStale',
  'subs.scopedUsedStale',
  'subs.creditsUsedStale',
  'subs.fromDevinCache',
  'subs.fromCodexLogs',
  'subs.devinUnchanged',
  'subs.refreshTipDevin',
  'subs.offlineAutoUpdate',
  'subs.openHost',
  'subs.refreshFailed',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
  assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}

console.log('subscriptions: all tests passed')
