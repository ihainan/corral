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
  subscriptionRefreshButtonState,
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
  globalThis.window = { setInterval: () => 1, clearInterval: () => {}, setTimeout: () => 1, clearTimeout: () => {} }

  const i18nUrl = loadTsMod('../src/i18n.ts')
  const i18nMod = await import(i18nUrl)
  const subsHelperUrl = toModUrl(outputText)
  const quotaPlanUrl = loadTsMod('../src/terminal/quotaPlan.ts')
  const pageTextUrl = loadTsMod('../src/pages/pageText.ts', { "'../i18n'": `'${i18nUrl}'` })

  let apiHandler = async () => {
    throw new Error('unexpected api call')
  }
  const toasts = []
  globalThis.__SUBS_TEST_API__ = (...args) => apiHandler(...args)
  globalThis.__SUBS_TEST_TOAST__ = (msg, err) => toasts.push({ msg, err: !!err })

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
    export const errorText = (e) => e?.message || String(e)
  `)
  const connectStubUrl = toModUrl(`export const useConnect = () => ({ connect: () => {}, busyHost: null, dialogs: null })`)
  const routerStubUrl = toModUrl(`export const navigate = () => {}`)
  const uiStubUrl = toModUrl(`
    const React = globalThis.__SUBS_TEST_REACT__
    export const LoadError = ({ text }) => React.createElement('div', { className: 'load-error' }, text)
    export const useToast = () => globalThis.__SUBS_TEST_TOAST__
  `)
  const iconsStubUrl = toModUrl(`
    const React = globalThis.__SUBS_TEST_REACT__
    const icon = (name) => (props) => React.createElement('svg', { ...props, 'data-icon': name })
    export const AlertTriangle = icon('AlertTriangle')
    export const ChevronLeft = icon('ChevronLeft')
    export const RefreshCw = icon('RefreshCw')
    export const Server = icon('Server')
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
    useEffect(fn, deps) {
      hookEffects.push({ fn, deps })
    },
    useId() {
      return `subs-hint-${++idCounter}`
    },
  }

  const pageUrl = loadTsMod(
    '../src/pages/Subscriptions.tsx',
    {
      "import { useCallback, useEffect, useId, useMemo, useState } from 'react'":
        'const { useCallback, useEffect, useId, useMemo, useState } = globalThis.__SUBS_HOOKS__',
      "'lucide-react'": `'${iconsStubUrl}'`,
      "'../api'": `'${apiStubUrl}'`,
      "'../connect'": `'${connectStubUrl}'`,
      "'../i18n'": `'${i18nUrl}'`,
      "'../router'": `'${routerStubUrl}'`,
      "'../components/ui'": `'${uiStubUrl}'`,
      "'../terminal/agentIcons'": `'${agentIconStubUrl}'`,
      "'../terminal/quotaPlan'": `'${quotaPlanUrl}'`,
      "'./pageText'": `'${pageTextUrl}'`,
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

  // Active card (acct-a): disabled, aria-busy, shows refreshing label.
  assert.equal(cards.get('acct-a').btn.props.disabled, true)
  assert.equal(cards.get('acct-a').btn.props['aria-busy'], true)
  assert.equal(textOf(cards.get('acct-a').btn), '刷新中…')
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
  assert.equal(textOf(bBtn), '刷新')

  // Cooldown card (acct-c) and updating card (acct-d) preserve their own status copy.
  assert.equal(cards.get('acct-c').btn.props.disabled, true)
  assert.match(cards.get('acct-c').btn.props.title, /^请等待 .+ 后再刷新该账户$/)
  assert.equal(cards.get('acct-c').btn.props['aria-describedby'], undefined)
  assert.equal(cards.get('acct-d').btn.props.disabled, true)
  assert.equal(cards.get('acct-d').btn.props.title, '正在更新…')
  assert.equal(cards.get('acct-d').btn.props['aria-describedby'], undefined)

  // Clicking acct-b while locked is ignored as a double guard.
  await cards.get('acct-b').btn.props.onClick()
  assert.equal(refreshCalls.length, 1)

  // Resolve acct-a refresh (success, without cooldown so acct-a also recovers to test failure path next).
  resolveRefresh({
    item: { ...initialItems[0], updated_at: curNowSec },
    server_time: curNowSec,
  })
  await pA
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
}

// 12. Subscriptions.tsx UI wiring: polling, stale deduplication, offline open-host flow, Devin refresh toast, refresh lock.
const pageSrc = readFileSync(fileURLToPath(new URL('../src/pages/Subscriptions.tsx', import.meta.url)), 'utf8')
assert.match(pageSrc, /startSubscriptionRefreshPoll\(/, 'Subscriptions.tsx must use startSubscriptionRefreshPoll')
assert.match(pageSrc, /subscriptionRefreshButtonState\(/, 'Subscriptions.tsx must use subscriptionRefreshButtonState')
assert.match(pageSrc, /otherRefreshing=\{refreshingKey !== '' && refreshingKey !== itemKey\}/, 'Subscriptions.tsx must pass otherRefreshing to sibling cards')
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

// 13. CSS & i18n checks: neutral/soft stale badge (no pink danger-soft), bilingual copy without emojis.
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
  'subs.refreshBusyOther',
  'subs.offlineAutoUpdate',
  'subs.openHost',
  'subs.refreshFailed',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
  assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}

console.log('subscriptions: all tests passed')
