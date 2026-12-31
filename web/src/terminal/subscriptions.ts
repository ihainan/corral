// Pure helpers for the Subscriptions overview: staleness checks, reset
// countdown math, refresh cooldown formatting, window state classification,
// host deduplication, and deterministic sorting.

export interface SubQuotaWindow {
  used: number
  resets_at: number
  limited?: boolean
  at?: number
  starts_at?: number
  duration_sec?: number
}

export interface SubQuotaScopedLimit {
  name: string
  used: number
  resets_at: number
  is_active?: boolean
  allowance_percent_of_weekly?: number
}

export interface SubQuotaCredits {
  used: number
  limit: number
  unit: string
  resets_at?: number
}

export interface SubQuotaGroup {
  name: string
  five_hour?: SubQuotaWindow
  weekly?: SubQuotaWindow
}

export interface SubQuota {
  known: boolean
  updated_at?: number
  plan?: string
  account?: string
  remaining_credits?: number
  five_hour?: SubQuotaWindow
  daily?: SubQuotaWindow
  weekly?: SubQuotaWindow
  monthly?: SubQuotaWindow
  weekly_scoped?: SubQuotaScopedLimit[]
  groups?: SubQuotaGroup[]
  credits?: SubQuotaCredits
}

export interface SubHost {
  host_id: number
  host_name: string
  seen_at: number
}

export interface SubscriptionItem {
  provider: string
  account_key: string
  account_label?: string
  plan?: string
  host_id: number
  host_name: string
  hosts: SubHost[]
  quota: SubQuota
  updated_at: number
  seen_at: number
  can_refresh: boolean
  refresh_reason?: string
  refresh_error?: string
  active_on_host?: boolean
  next_refresh_at?: number
  refreshing?: boolean
  hidden?: boolean
  hidden_at?: number
  hidden_updated_at?: number
}

export interface SubscriptionHiddenResponse {
  item: SubscriptionItem
  server_time: number
}

export interface SubscriptionsListResponse {
  items: SubscriptionItem[]
  server_time: number
  cooldown_seconds: number
  refreshing?: boolean
}

export interface SubscriptionRefreshResponse {
  item: SubscriptionItem
  server_time: number
  cooldown_seconds?: number
  unchanged?: boolean
}

export const SUBSCRIPTION_POLL_EVERY_MS = 3000
export const SUBSCRIPTION_POLL_MAX_MS = 40000

export function hasRefreshingSubscriptions(
  res: Pick<SubscriptionsListResponse, 'refreshing' | 'items'> | null | undefined,
): boolean {
  if (!res) return false
  if (res.refreshing) return true
  return (res.items ?? []).some((x) => !!x.refreshing)
}

export interface SubscriptionPollOpts {
  active: boolean
  intervalMs?: number
  maxMs?: number
  onPoll: () => Promise<boolean> // resolves true to continue polling, false to stop
  onStop?: () => void
  isHidden?: () => boolean
  addVisibilityListener?: (fn: () => void) => () => void
  setTimer?: (fn: () => void, ms: number) => unknown
  clearTimer?: (id: unknown) => void
  now?: () => number
}

// Polls GET /api/subscriptions every 3s while active and visible, stopping
// once no items are refreshing, after maxMs (40s) elapsed, when hidden, or on
// unmount. No requests run while hidden; if the tab returns before maxMs,
// polling resumes for the remaining window.
export function startSubscriptionRefreshPoll(opts: SubscriptionPollOpts): () => void {
  if (!opts.active) return () => {}
  const intervalMs = opts.intervalMs ?? SUBSCRIPTION_POLL_EVERY_MS
  const maxMs = opts.maxMs ?? SUBSCRIPTION_POLL_MAX_MS
  const isHidden = opts.isHidden ?? (() => typeof document !== 'undefined' && document.hidden)
  const addVis =
    opts.addVisibilityListener ??
    ((fn) => {
      if (typeof document === 'undefined') return () => {}
      document.addEventListener('visibilitychange', fn)
      return () => document.removeEventListener('visibilitychange', fn)
    })
  const setTimer = opts.setTimer ?? ((fn, ms) => window.setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((id) => window.clearTimeout(id as number))
  const now = opts.now ?? (() => Date.now())

  const startedAt = now()
  let stopped = false
  let inFlight = false
  let timerId: unknown = null

  const clearScheduled = () => {
    if (timerId !== null) {
      clearTimer(timerId)
      timerId = null
    }
  }

  const stop = (notify = false) => {
    if (stopped) return
    stopped = true
    clearScheduled()
    removeVis()
    if (notify) opts.onStop?.()
  }

  const schedule = () => {
    if (stopped || inFlight || isHidden()) return
    const elapsed = now() - startedAt
    if (elapsed >= maxMs) {
      stop(true)
      return
    }
    const wait = Math.min(intervalMs, maxMs - elapsed)
    clearScheduled()
    timerId = setTimer(() => {
      timerId = null
      if (stopped || isHidden()) return
      if (now() - startedAt >= maxMs) {
        stop(true)
        return
      }
      inFlight = true
      void opts.onPoll().then(
        (keepGoing) => {
          inFlight = false
          if (stopped) return
          if (!keepGoing || now() - startedAt >= maxMs) {
            stop(true)
          } else {
            schedule()
          }
        },
        (err) => {
          inFlight = false
          if (stopped) return
          const st = typeof err === 'object' && err !== null ? (err as { status?: unknown }).status : undefined
          if (st === 401 || st === 403 || st === 404 || now() - startedAt >= maxMs) {
            stop(true)
          } else {
            schedule()
          }
        },
      )
    }, wait)
  }

  const onVis = () => {
    if (stopped) return
    if (isHidden()) {
      clearScheduled()
    } else if (now() - startedAt >= maxMs) {
      stop(true)
    } else {
      schedule()
    }
  }

  const removeVis = addVis(onVis)
  if (!isHidden()) {
    schedule()
  }

  return () => stop(false)
}

// Snapshots older than 24 hours are flagged as stale so historical figures are
// never mistaken for current usage.
export const SUBSCRIPTION_STALE_SEC = 24 * 60 * 60

export function isSubscriptionStale(updatedAt: number, nowSec: number, thresholdSec = SUBSCRIPTION_STALE_SEC): boolean {
  if (!updatedAt || updatedAt <= 0) return true
  return nowSec - updatedAt > thresholdSec
}

export function isSubscriptionUnfetched(item: Pick<SubscriptionItem, 'updated_at'> & { quota?: Pick<SubQuota, 'known'> }): boolean {
  return item.quota !== undefined && !item.quota.known && (!item.updated_at || item.updated_at <= 0)
}

export function validWeeklyScoped(list?: SubQuotaScopedLimit[]): SubQuotaScopedLimit[] {
  if (!Array.isArray(list)) return []
  return list.filter(
    (x) =>
      !!x &&
      typeof x.name === 'string' &&
      x.name.trim().length > 0 &&
      typeof x.used === 'number' &&
      Number.isFinite(x.used) &&
      x.used >= 0 &&
      x.used <= 100,
  )
}

export function scopedAllowancePct(entry: Pick<SubQuotaScopedLimit, 'allowance_percent_of_weekly'>): number | undefined {
  const v = entry.allowance_percent_of_weekly
  if (typeof v !== 'number' || !Number.isFinite(v) || v <= 0 || v > 100) return undefined
  return Math.round(v)
}

function formatCreditNum(n: number): string {
  const rounded = Math.round(n * 100) / 100
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(2).replace(/0+$/, '').replace(/\.$/, '')
}

export function formatCreditsAmount(c: Pick<SubQuotaCredits, 'used' | 'limit' | 'unit'>): string {
  const u = formatCreditNum(Math.max(0, c.used))
  const lim = formatCreditNum(Math.max(0, c.limit))
  if (c.unit === 'USD') return `$${u} / $${lim}`
  return `${u} / ${lim} ${c.unit}`
}

export function subscriptionCreditsState(
  c: SubQuotaCredits,
  nowSec: number,
  stale: boolean,
): { usedPct: number; expired: boolean; tone: WindowTone } {
  const pct = c.limit > 0 && Number.isFinite(c.used) ? (c.used / c.limit) * 100 : 0
  return subscriptionWindowState({ used: pct, resets_at: c.resets_at ?? 0 }, nowSec, stale)
}

export function refreshCooldownRemaining(nextRefreshAt: number | undefined, nowSec: number): number {
  if (!nextRefreshAt || nextRefreshAt <= nowSec) return 0
  return Math.ceil(nextRefreshAt - nowSec)
}

export function formatCooldownShort(sec: number, lang: string): string {
  const s = Math.max(0, Math.ceil(sec))
  const m = Math.floor(s / 60)
  const r = s % 60
  if (lang === 'zh-CN') {
    if (m > 0 && r > 0) return `${m} 分 ${r} 秒`
    if (m > 0) return `${m} 分钟`
    return `${r} 秒`
  }
  if (m > 0 && r > 0) return `${m}m ${r}s`
  if (m > 0) return `${m}m`
  return `${r}s`
}

// Formats the disabled Refresh button label while a cooldown is active so users
// see explicitly how much wait remains before the next refresh is allowed.
export function formatRefreshWaitButton(sec: number, lang: string): string {
  if (!Number.isFinite(sec) || sec <= 0) return ''
  const d = formatCooldownShort(sec, lang)
  if (lang === 'zh-CN') return `${d}后可刷新`
  return `Wait ${d}`
}

// Minimum manual refresh interval in minutes per provider.
export function subscriptionRefreshCooldownMinutes(provider: string): number {
  return provider === 'agy' ? 15 : 5
}

export function formatResetCountdown(resetsAt: number, nowSec: number, lang: string): string {
  const diff = Math.max(0, Math.floor(resetsAt - nowSec))
  if (diff < 60) return lang === 'zh-CN' ? '不到 1 分钟' : '<1m'
  const days = Math.floor(diff / 86400)
  const hours = Math.floor((diff % 86400) / 3600)
  const mins = Math.floor((diff % 3600) / 60)
  if (lang === 'zh-CN') {
    if (days > 0) return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`
    if (hours > 0) return mins > 0 ? `${hours} 小时 ${mins} 分` : `${hours} 小时`
    return `${mins} 分钟`
  }
  if (days > 0) return hours > 0 ? `${days}d ${hours}h` : `${days}d`
  if (hours > 0) return mins > 0 ? `${hours}h ${mins}m` : `${hours}h`
  return `${mins}m`
}

export type WindowTone = '' | 'warn' | 'danger' | 'stale'

export type ForecastWindowKind = 'five_hour' | 'daily' | 'weekly' | 'monthly'

export type ForecastStatus = 'none' | 'plenty' | 'approaching' | 'exhaust'

export interface WindowForecast {
  status: ForecastStatus
  projectedPct?: number
  barEndPct?: number
  exhaustAt?: number
  resetsAt?: number
  earlySec?: number
}

export interface ForecastWindowBounds {
  startsAt?: number
  durationSec?: number
}

export const FORECAST_MIN_ELAPSED_FRAC = 0.15
export const FORECAST_MIN_USED_PCT = 5
export const FORECAST_WARN_PCT = 80
export const FORECAST_EXHAUST_PCT = 100

// Returns the collection timestamp for a quota window, preferring the window's
// own `at` timestamp over the snapshot-level `updated_at`. Returns 0 when absent.
export function quotaWindowCapturedAt(winAt?: number, fallbackUpdatedAt?: number): number {
  if (typeof winAt === 'number' && Number.isFinite(winAt) && winAt > 0) return winAt
  if (typeof fallbackUpdatedAt === 'number' && Number.isFinite(fallbackUpdatedAt) && fallbackUpdatedAt > 0) {
    return fallbackUpdatedAt
  }
  return 0
}

// Returns the nominal window length in seconds. For monthly windows, uses the
// backend-provided duration or (resetsAt - startsAt) when valid, otherwise
// falls back to 30 days without inferring a calendar month backward from resetsAt.
export function forecastWindowDurationSec(
  kind: ForecastWindowKind,
  resetsAt?: number,
  bounds?: ForecastWindowBounds,
): number {
  switch (kind) {
    case 'five_hour':
      return 5 * 3600
    case 'daily':
      return 24 * 3600
    case 'weekly':
      return 7 * 24 * 3600
    case 'monthly': {
      if (bounds?.durationSec !== undefined && Number.isFinite(bounds.durationSec) && bounds.durationSec > 0) {
        return bounds.durationSec
      }
      if (
        bounds?.startsAt !== undefined &&
        Number.isFinite(bounds.startsAt) &&
        bounds.startsAt > 0 &&
        resetsAt !== undefined &&
        Number.isFinite(resetsAt) &&
        resetsAt > bounds.startsAt
      ) {
        return resetsAt - bounds.startsAt
      }
      return 30 * 86400
    }
  }
}

// Extrapolates average usage velocity from the snapshot's capture timestamp
// (capturedAtSec) across the current window to its reset time so the forecast
// for a given snapshot never drifts as wall-clock time advances. Suppresses
// predictions when data is stale (>24h between nowSec and capturedAtSec),
// capture time is missing, the window was <15% elapsed at capture, usage is
// <5%, or usage has already reached 100%.
export function subscriptionWindowForecast(
  kind: ForecastWindowKind,
  used: number,
  resetsAt: number,
  capturedAtSec: number | undefined,
  nowSec: number,
  stale: boolean,
  bounds?: ForecastWindowBounds,
): WindowForecast {
  if (stale) return { status: 'none' }
  if (capturedAtSec === undefined || !Number.isFinite(capturedAtSec) || capturedAtSec <= 0) {
    return { status: 'none' }
  }
  if (isSubscriptionStale(capturedAtSec, nowSec)) {
    return { status: 'none' }
  }
  if (!Number.isFinite(used) || used < FORECAST_MIN_USED_PCT || used >= FORECAST_EXHAUST_PCT) {
    return { status: 'none' }
  }
  if (!Number.isFinite(resetsAt) || resetsAt <= nowSec || resetsAt <= capturedAtSec) {
    return { status: 'none' }
  }
  const durationSec = forecastWindowDurationSec(kind, resetsAt, bounds)
  const remainingAtCapture = resetsAt - capturedAtSec
  if (remainingAtCapture >= durationSec) {
    return { status: 'none' }
  }
  const elapsedSec = durationSec - remainingAtCapture
  const elapsedFrac = elapsedSec / durationSec
  if (elapsedFrac < FORECAST_MIN_ELAPSED_FRAC) {
    return { status: 'none' }
  }
  const rawProjected = used / elapsedFrac
  const projectedPct = Math.round(rawProjected)
  if (rawProjected <= FORECAST_WARN_PCT) {
    return {
      status: 'plenty',
      projectedPct,
      barEndPct: Math.min(100, Math.max(used, rawProjected)),
    }
  }
  if (rawProjected <= FORECAST_EXHAUST_PCT) {
    return {
      status: 'approaching',
      projectedPct: Math.min(100, projectedPct),
      barEndPct: Math.min(100, Math.max(used, rawProjected)),
    }
  }
  const secToFull = elapsedSec * ((100 - used) / used)
  const rawExhaustAt = capturedAtSec + secToFull
  const exhaustAt = Math.min(resetsAt, Math.max(capturedAtSec, Math.ceil(rawExhaustAt)))
  const earlySec = Math.max(0, resetsAt - exhaustAt)
  return {
    status: 'exhaust',
    projectedPct,
    barEndPct: 100,
    exhaustAt,
    resetsAt,
    earlySec,
  }
}

export function effectiveWindowTone(baseTone: WindowTone, fc: WindowForecast): WindowTone {
  if (baseTone === 'stale' || baseTone === 'danger') return baseTone
  if (fc.status === 'approaching' || fc.status === 'exhaust') return 'warn'
  return baseTone
}

export function formatForecastExhaustTime(
  exhaustAtSec: number,
  nowSec: number,
  lang: string,
  resetsAtSec?: number,
): string {
  const baseSec = Math.max(exhaustAtSec, nowSec)
  let displaySec = Math.ceil(baseSec / 60) * 60
  if (resetsAtSec !== undefined && Number.isFinite(resetsAtSec) && resetsAtSec > 0 && displaySec > resetsAtSec) {
    displaySec = resetsAtSec
  }
  const d = new Date(displaySec * 1000)
  const now = new Date(nowSec * 1000)
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const time = `${hh}:${mm}`
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return time
  }
  const locale = lang === 'zh-CN' ? 'zh-CN' : 'en'
  if (displaySec - nowSec < 7 * 86400) {
    const week = d.toLocaleDateString(locale, { weekday: 'short' })
    return `${week} ${time}`
  }
  const date = d.toLocaleDateString(locale, { month: 'short', day: 'numeric' })
  return `${date} ${time}`
}

export function formatForecastSummary(fc: WindowForecast, nowSec: number, lang: string): string | null {
  if (fc.status === 'approaching' && fc.projectedPct !== undefined) {
    return lang === 'zh-CN'
      ? `按目前速度，重置前约用到 ${fc.projectedPct}%`
      : `At this pace, about ${fc.projectedPct}% used before reset`
  }
  if (fc.status === 'exhaust' && fc.exhaustAt !== undefined && fc.earlySec !== undefined) {
    const effectiveExhaust =
      fc.resetsAt !== undefined
        ? Math.min(fc.resetsAt, Math.max(fc.exhaustAt, nowSec))
        : Math.max(fc.exhaustAt, nowSec)
    const at = formatForecastExhaustTime(fc.exhaustAt, nowSec, lang, fc.resetsAt)
    const earlySec = fc.resetsAt !== undefined ? Math.max(0, fc.resetsAt - effectiveExhaust) : fc.earlySec
    const early = formatResetCountdown(effectiveExhaust + earlySec, effectiveExhaust, lang)
    if (lang === 'zh-CN') {
      const sep = /^[0-9]/.test(at) ? ' ' : ''
      const earlySep = /^[0-9]/.test(early) ? ' ' : ''
      return `按目前速度，约${sep}${at} 用完，比重置早${earlySep}${early}`
    }
    return `At this pace, runs out around ${at} (${early} before reset)`
  }
  return null
}

export type WindowDetailMode = 'expired' | 'stale' | 'countdown' | 'no_reset'

// Determines how a quota row should display its usage and reset state:
// - expired: recorded reset time has passed -> "Reset; waiting for new data"
// - stale: snapshot is >24h old and reset time hasn't passed -> omit live
//   countdown so old timestamps are never mistaken for live telemetry
// - countdown: fresh snapshot with future reset time -> show countdown
// - no_reset: fresh snapshot without reset timestamp -> usage only
export function subscriptionWindowDetailMode(resetsAt: number, nowSec: number, stale: boolean): WindowDetailMode {
  if (resetsAt > 0 && resetsAt <= nowSec) return 'expired'
  if (stale) return 'stale'
  if (resetsAt > 0) return 'countdown'
  return 'no_reset'
}

export function subscriptionWindowState(
  w: SubQuotaWindow,
  nowSec: number,
  stale: boolean,
): { usedPct: number; expired: boolean; tone: WindowTone } {
  const usedPct = Math.max(0, Math.min(100, Math.round(w.used)))
  const expired = w.resets_at > 0 && w.resets_at <= nowSec
  if (stale || expired) {
    return { usedPct, expired, tone: 'stale' }
  }
  const tone: WindowTone = w.limited || usedPct >= 95 ? 'danger' : usedPct >= 80 ? 'warn' : ''
  return { usedPct, expired: false, tone }
}

export function providerDisplayName(provider: string): string {
  switch (provider) {
    case 'claude':
      return 'Claude Code'
    case 'codex':
      return 'Codex'
    case 'agy':
      return 'Antigravity'
    case 'devin':
      return 'Devin'
    case 'opencode':
      return 'OpenCode'
    default:
      return provider
  }
}

export function providerIconProgram(provider: string): string {
  switch (provider) {
    case 'claude':
      return 'claude'
    case 'codex':
      return 'codex'
    case 'agy':
      return 'antigravity'
    case 'devin':
      return 'devin'
    case 'opencode':
      return 'opencode'
    default:
      return provider
  }
}

// Returns distinct host names for an account with the primary reporting host first.
export function subscriptionHostsSummary(item: Pick<SubscriptionItem, 'host_name' | 'hosts'>): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  const push = (name: string) => {
    const clean = name.trim()
    if (!clean || seen.has(clean)) return
    seen.add(clean)
    out.push(clean)
  }
  if (item.host_name) push(item.host_name)
  for (const h of item.hosts ?? []) {
    push(h.host_name)
  }
  return out
}

// Returns the account label for card subtitle rendering, omitting Devin labels
// and suppressing duplicates that already match any host name shown on the card.
export function dedupedSubscriptionAccountLabel(
  item: Pick<SubscriptionItem, 'provider' | 'account_label' | 'host_name' | 'hosts'>,
  hosts?: readonly string[],
): string {
  if (item.provider === 'devin') return ''
  const clean = (item.account_label ?? '').trim()
  if (!clean) return ''
  const hostNames = hosts ?? subscriptionHostsSummary(item)
  if (hostNames.some((h) => h.trim() === clean)) return ''
  if (item.host_name && item.host_name.trim() === clean) return ''
  return clean
}

// Returns the primary host target (ID + display name) for opening an offline
// host directly from a subscription card.
export function subscriptionPrimaryHost(
  item: Pick<SubscriptionItem, 'host_id' | 'host_name' | 'hosts'>,
): { hostId: number; hostName: string } | null {
  const primaryName = (item.host_name ?? '').trim()
  if (item.host_id > 0 && primaryName) {
    return { hostId: item.host_id, hostName: primaryName }
  }
  for (const h of item.hosts ?? []) {
    const name = (h.host_name ?? '').trim()
    if (h.host_id > 0 && name) {
      return { hostId: h.host_id, hostName: name }
    }
  }
  if (primaryName) {
    return { hostId: item.host_id > 0 ? item.host_id : 0, hostName: primaryName }
  }
  for (const h of item.hosts ?? []) {
    const name = (h.host_name ?? '').trim()
    if (name) {
      return { hostId: h.host_id > 0 ? h.host_id : 0, hostName: name }
    }
  }
  return null
}

export type SubscriptionSourceKey =
  | 'subs.fromHost'
  | 'subs.fromDevinCache'
  | 'subs.fromDevinCacheGeneric'
  | 'subs.fromCodexLogs'
  | 'subs.fromCodexLogsGeneric'

// Builds a single merged footer source description combining provider source
// semantics (e.g., Devin local cache or Codex session logs) with host names.
export function subscriptionSourceCopy(
  provider: string,
  hosts: readonly string[],
): { key: SubscriptionSourceKey; host?: string } | null {
  const joined = hosts.join(' · ')
  if (provider === 'devin') {
    return joined ? { key: 'subs.fromDevinCache', host: joined } : { key: 'subs.fromDevinCacheGeneric' }
  }
  if (provider === 'codex') {
    return joined ? { key: 'subs.fromCodexLogs', host: joined } : { key: 'subs.fromCodexLogsGeneric' }
  }
  return joined ? { key: 'subs.fromHost', host: joined } : null
}

export type SubscriptionUpdateModeKey =
  | 'subs.modeAuto'
  | 'subs.modeLocalCache'
  | 'subs.modeManual'
  | 'subs.modePassive'

export type SubscriptionUpdateModeTipKey =
  | 'subs.modeAutoTip'
  | 'subs.modeAutoAgyTip'
  | 'subs.modeLocalCacheTip'
  | 'subs.modeManualTip'
  | 'subs.modePassiveTip'

export function subscriptionUpdateMode(provider: string): {
  labelKey: SubscriptionUpdateModeKey
  tipKey: SubscriptionUpdateModeTipKey
  autoOnOpen: boolean
} {
  switch (provider) {
    case 'agy':
      return { labelKey: 'subs.modeAuto', tipKey: 'subs.modeAutoAgyTip', autoOnOpen: true }
    case 'opencode':
      return { labelKey: 'subs.modeAuto', tipKey: 'subs.modeAutoTip', autoOnOpen: true }
    case 'devin':
      return { labelKey: 'subs.modeLocalCache', tipKey: 'subs.modeLocalCacheTip', autoOnOpen: true }
    case 'claude':
      return { labelKey: 'subs.modeManual', tipKey: 'subs.modeManualTip', autoOnOpen: false }
    case 'codex':
    default:
      return { labelKey: 'subs.modePassive', tipKey: 'subs.modePassiveTip', autoOnOpen: false }
  }
}

export type SubscriptionRefreshResultKey = 'subs.devinUnchanged' | 'subs.unchanged' | 'subs.refreshed'

export function subscriptionRefreshResultToastKey(provider: string, unchanged?: boolean): SubscriptionRefreshResultKey {
  if (unchanged) {
    return provider === 'devin' ? 'subs.devinUnchanged' : 'subs.unchanged'
  }
  return 'subs.refreshed'
}

export type SubscriptionRefreshTipKey =
  | 'subs.updating'
  | 'subs.cooldownWait'
  | 'subs.refreshBusyOther'
  | 'subs.refreshTipAgy'
  | 'subs.refreshTipDevin'
  | 'subs.refreshTip'

export interface SubscriptionRefreshButtonState {
  disabled: boolean
  showCooldown: boolean
  blockedByOther: boolean
  labelKind: 'refreshing' | 'cooldown' | 'refresh'
  tipKey: SubscriptionRefreshTipKey
}

// Computes the disabled state, label mode, and tooltip/accessible reason key
// for a subscription card's Refresh button. Per-card updating and cooldown
// states keep their own messaging; otherwise an active manual refresh on
// another card disables this button with an explicit reason until it finishes.
export function subscriptionRefreshButtonState(opts: {
  provider: string
  refreshing: boolean
  otherRefreshing: boolean
  isUpdating: boolean
  cooldownLeft: number
}): SubscriptionRefreshButtonState {
  const { provider, refreshing, otherRefreshing, isUpdating, cooldownLeft } = opts
  const showCooldown = !isUpdating && cooldownLeft > 0
  const blockedByOther = otherRefreshing && !refreshing && !isUpdating && !showCooldown
  const disabled = refreshing || otherRefreshing || isUpdating || cooldownLeft > 0
  const labelKind = refreshing ? 'refreshing' : showCooldown ? 'cooldown' : 'refresh'
  const tipKey: SubscriptionRefreshTipKey = isUpdating
    ? 'subs.updating'
    : showCooldown
      ? 'subs.cooldownWait'
      : blockedByOther
        ? 'subs.refreshBusyOther'
        : provider === 'agy'
          ? 'subs.refreshTipAgy'
          : provider === 'devin'
            ? 'subs.refreshTipDevin'
            : 'subs.refreshTip'
  return { disabled, showCooldown, blockedByOther, labelKind, tipKey }
}

export const SUBSCRIPTION_PROVIDER_ORDER = ['claude', 'codex', 'opencode', 'devin', 'agy'] as const

function providerSortRank(provider: string): number {
  const idx = SUBSCRIPTION_PROVIDER_ORDER.indexOf(provider as (typeof SUBSCRIPTION_PROVIDER_ORDER)[number])
  return idx >= 0 ? idx : SUBSCRIPTION_PROVIDER_ORDER.length
}

// Fixed deterministic order: first by agent (Claude Code, Codex, OpenCode,
// Devin, Antigravity), then strictly by account_key so display label updates,
// refreshes, or becoming stale/unfetched never change card position.
export function sortSubscriptions(items: readonly SubscriptionItem[], _nowSec?: number): SubscriptionItem[] {
  return [...items].sort((a, b) => {
    const pa = providerSortRank(a.provider)
    const pb = providerSortRank(b.provider)
    if (pa !== pb) return pa - pb
    if (a.provider !== b.provider) return a.provider < b.provider ? -1 : 1
    return a.account_key < b.account_key ? -1 : a.account_key > b.account_key ? 1 : 0
  })
}

export function subscriptionItemKey(item: Pick<SubscriptionItem, 'provider' | 'account_key'>): string {
  return `${item.provider}\0${item.account_key}`
}

export function subscriptionDisplayName(
  item: Pick<SubscriptionItem, 'provider' | 'account_label' | 'host_name'>,
): string {
  const provider = providerDisplayName(item.provider)
  const detail = item.provider !== 'devin' && item.account_label?.trim()
    ? item.account_label.trim()
    : item.host_name?.trim() || ''
  return detail ? `${provider} · ${detail}` : provider
}

// Merges an incoming subscription list (from load() or polling) with the
// current list per card, keeping whichever snapshot has the newer updated_at,
// preserving the later cooldown timestamp, and merging hidden state strictly by
// monotonic hidden_updated_at (and in-flight pendingHiddenKeys) so stale GET
// responses never overwrite a card that was just refreshed, hidden, restored,
// or promoted from a host:<id> placeholder to a workspace/account key.
export function mergeSubscriptionItems(
  current: readonly SubscriptionItem[] | null,
  incoming: readonly SubscriptionItem[],
  pendingHiddenKeys?: ReadonlySet<string>,
): SubscriptionItem[] {
  if (!current || current.length === 0) return [...incoming]
  const curByKey = new Map<string, SubscriptionItem>()
  for (const item of current) {
    curByKey.set(subscriptionItemKey(item), item)
  }
  const incomingKeys = new Set<string>()
  for (const inc of incoming) {
    incomingKeys.add(subscriptionItemKey(inc))
  }

  const mergePair = (
    cur: SubscriptionItem,
    inc: SubscriptionItem,
    pendingKey: string,
    preferCurBase: boolean,
  ): SubscriptionItem => {
    const maxCooldown = Math.max(cur.next_refresh_at ?? 0, inc.next_refresh_at ?? 0)
    const nextRefreshAt = maxCooldown > 0 ? maxCooldown : undefined

    const curKey = subscriptionItemKey(cur)
    const isPendingHidden =
      (pendingHiddenKeys?.has(curKey) ?? false) || (pendingHiddenKeys?.has(pendingKey) ?? false)
    const curHiddenRev = cur.hidden_updated_at ?? 0
    const incHiddenRev = inc.hidden_updated_at ?? 0
    let keepCurHidden: boolean
    if (isPendingHidden) {
      keepCurHidden = true
    } else if (curHiddenRev !== incHiddenRev) {
      keepCurHidden = curHiddenRev > incHiddenRev
    } else if (preferCurBase) {
      keepCurHidden = true
    } else if (cur.updated_at > inc.updated_at) {
      keepCurHidden = (cur.hidden_at ?? 0) >= (inc.hidden_at ?? 0)
    } else {
      keepCurHidden = false
    }

    const base = preferCurBase || cur.updated_at > inc.updated_at ? cur : inc
    const nextHidden = keepCurHidden ? cur.hidden : inc.hidden
    const nextHiddenAt = keepCurHidden ? cur.hidden_at : inc.hidden_at
    const nextHiddenUpdatedAt = keepCurHidden ? cur.hidden_updated_at : inc.hidden_updated_at

    if (
      nextRefreshAt === base.next_refresh_at &&
      nextHidden === base.hidden &&
      nextHiddenAt === base.hidden_at &&
      nextHiddenUpdatedAt === base.hidden_updated_at
    ) {
      return base
    }
    return {
      ...base,
      ...(nextRefreshAt !== undefined ? { next_refresh_at: nextRefreshAt } : {}),
      hidden: nextHidden,
      hidden_at: nextHiddenAt,
      hidden_updated_at: nextHiddenUpdatedAt,
    }
  }

  const out: SubscriptionItem[] = []
  const emittedKeys = new Set<string>()
  for (const inc of incoming) {
    const key = subscriptionItemKey(inc)
    const cur = curByKey.get(key)
    if (cur) {
      out.push(mergePair(cur, inc, key, false))
      emittedKeys.add(key)
      continue
    }
    if (
      (inc.provider === 'opencode' || inc.provider === 'devin') &&
      inc.host_id > 0 &&
      inc.account_key === `host:${inc.host_id}`
    ) {
      const promoted = current.filter(
        (c) =>
          c.provider === inc.provider &&
          !c.account_key.startsWith('host:') &&
          (c.host_id === inc.host_id || (c.hosts?.some((h) => h.host_id === inc.host_id) ?? false)) &&
          !incomingKeys.has(subscriptionItemKey(c)),
      )
      if (promoted.length > 0) {
        for (const promotedCur of promoted) {
          const pKey = subscriptionItemKey(promotedCur)
          if (emittedKeys.has(pKey)) continue
          out.push(mergePair(promotedCur, inc, key, true))
          emittedKeys.add(pKey)
        }
        continue
      }
    }
    out.push(inc)
    emittedKeys.add(key)
  }
  return out
}

// Applies an authoritative POST /api/subscriptions/hidden response to the local
// list, adopting the server's hidden/hidden_at/hidden_updated_at directly and
// replacing any superseded host:<id> placeholder key when promoted to ws:<id>.
export function applyAuthoritativeHiddenItem(
  prev: readonly SubscriptionItem[] | null,
  oldKey: string,
  authItem: SubscriptionItem,
): SubscriptionItem[] | null {
  if (!prev) return prev
  const newKey = subscriptionItemKey(authItem)
  const mergeWithAuth = (cur: SubscriptionItem): SubscriptionItem => {
    const maxCooldown = Math.max(cur.next_refresh_at ?? 0, authItem.next_refresh_at ?? 0)
    const nextRefreshAt = maxCooldown > 0 ? maxCooldown : undefined
    const promotedFromPlaceholder =
      cur.account_key.startsWith('host:') && !authItem.account_key.startsWith('host:')
    const base = promotedFromPlaceholder || authItem.updated_at >= cur.updated_at ? authItem : cur
    return {
      ...base,
      ...(nextRefreshAt !== undefined ? { next_refresh_at: nextRefreshAt } : {}),
      hidden: authItem.hidden,
      hidden_at: authItem.hidden_at,
      hidden_updated_at: authItem.hidden_updated_at,
    }
  }
  const hasNewKey = prev.some((cur) => subscriptionItemKey(cur) === newKey)
  const next: SubscriptionItem[] = []
  let placed = false
  for (const cur of prev) {
    const curKey = subscriptionItemKey(cur)
    if (curKey === newKey) {
      if (!placed) {
        next.push(mergeWithAuth(cur))
        placed = true
      }
      continue
    }
    if (newKey !== oldKey && curKey === oldKey) {
      if (!hasNewKey && !placed) {
        next.push(mergeWithAuth(cur))
        placed = true
      }
      continue
    }
    next.push(cur)
  }
  if (!placed) {
    next.push(authItem)
  }
  return next
}

export interface RefreshAllSummaryCounts {
  updated: number
  unchanged: number
  skipped: number
  failed: number
}

export function formatRefreshAllSummary(
  counts: RefreshAllSummaryCounts,
  lang: string,
): { text: string; isError: boolean } {
  const { updated, unchanged, skipped, failed } = counts
  const isZh = lang === 'zh-CN'
  const isError = failed > 0
  const nonZero = [updated > 0, unchanged > 0, skipped > 0, failed > 0].filter(Boolean).length
  if (nonZero === 1) {
    if (updated > 0) {
      if (isZh) {
        return { text: updated === 1 ? '已获取 1 个订阅的新数据' : `已获取 ${updated} 个订阅的新数据`, isError: false }
      }
      return { text: updated === 1 ? 'Updated 1 subscription' : `Updated ${updated} subscriptions`, isError: false }
    }
    if (unchanged > 0) {
      return {
        text: isZh ? '全部仍是上次的数据' : 'All subscriptions are still showing previous data',
        isError: false,
      }
    }
    if (skipped > 0) {
      return {
        text: isZh
          ? `${skipped} 个冷却中已跳过`
          : skipped === 1
            ? '1 skipped (in cooldown)'
            : `${skipped} skipped (in cooldown)`,
        isError: false,
      }
    }
    return {
      text: isZh ? '获取订阅用量失败，请稍后重试' : 'Could not refresh subscription usage; try again later',
      isError: true,
    }
  }
  const parts: string[] = []
  if (updated > 0) parts.push(isZh ? `已获取 ${updated} 个新数据` : `${updated} updated`)
  if (unchanged > 0) parts.push(isZh ? `${unchanged} 个仍是上次的数据` : `${unchanged} unchanged`)
  if (skipped > 0) parts.push(isZh ? `${skipped} 个冷却中已跳过` : `${skipped} skipped (cooldown)`)
  if (failed > 0) parts.push(isZh ? `${failed} 个获取失败` : `${failed} failed`)
  return { text: parts.join(isZh ? '，' : ', '), isError }
}

export function refreshableSubscriptions(items: readonly SubscriptionItem[], nowSec: number): SubscriptionItem[] {
  return items.filter(
    (item) =>
      !item.hidden &&
      item.can_refresh &&
      !item.refreshing &&
      refreshCooldownRemaining(item.next_refresh_at, nowSec) === 0,
  )
}

export function isSubscriptionAccountInactive(
  item: Pick<SubscriptionItem, 'provider' | 'account_key' | 'refresh_reason' | 'active_on_host'>,
): boolean {
  if (item.refresh_reason === 'account_inactive') return true
  return item.provider === 'agy' && item.active_on_host === false && item.account_key.startsWith('acct:')
}

export type SubscriptionRefreshErrorKey =
  | 'subs.hostOfflineHint'
  | 'subs.accountChanged'
  | 'subs.accountInactive'
  | 'subs.errSignedOut'
  | 'subs.opencodeNotRunning'
  | 'subs.opencodeUnsupported'
  | 'subs.refreshFailedManual'

// Maps subscription-specific manual refresh error codes to dedicated i18n keys.
export function subscriptionRefreshErrorKey(code?: string): SubscriptionRefreshErrorKey | null {
  switch (code) {
    case 'host_offline':
      return 'subs.hostOfflineHint'
    case 'account_changed':
      return 'subs.accountChanged'
    case 'account_inactive':
      return 'subs.accountInactive'
    case 'signed_out':
      return 'subs.errSignedOut'
    case 'opencode_not_running':
      return 'subs.opencodeNotRunning'
    case 'opencode_unsupported':
      return 'subs.opencodeUnsupported'
    case 'refresh_failed':
      return 'subs.refreshFailedManual'
    default:
      return null
  }
}

export type SubscriptionBackgroundErrorKey = SubscriptionRefreshErrorKey | 'subs.refreshFailed'

// Maps background refresh error codes recorded on an item to inline status copy.
export function subscriptionBackgroundErrorKey(code?: string): SubscriptionBackgroundErrorKey | null {
  if (!code) return null
  if (code === 'refresh_failed') return 'subs.refreshFailed'
  return subscriptionRefreshErrorKey(code) ?? 'subs.refreshFailed'
}
