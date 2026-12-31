// Pure display helpers for subscription tier labels in the quota popover and
// status bar tooltip: normalize provider plan names, omit unknown/placeholder
// strings so the UI never displays "Unknown" / "未知", and compose the heading
// tooltip text.

const PLACEHOLDER_PLANS = new Set(['unknown', 'none', 'null', 'n/a', 'unspecified', '未知'])

export function quotaPlanLabel(plan?: string | null): string | undefined {
  if (typeof plan !== 'string') return undefined
  if (/[\u0000-\u001f\u007f]/.test(plan)) return undefined
  const clean = plan.trim().replace(/\s+/g, ' ')
  if (!clean || clean.length > 80) return undefined
  if (PLACEHOLDER_PLANS.has(clean.toLowerCase())) return undefined
  return clean
}

export function pickQuotaPlan(shown?: { plan?: string } | null, fallback?: string | null): string | undefined {
  return quotaPlanLabel(shown?.plan) ?? quotaPlanLabel(fallback)
}

export function quotaTitleText(title: string, plan?: string | null): string {
  const tier = quotaPlanLabel(plan)
  return tier ? `${title} · ${tier}` : title
}

export interface QuotaWindowLike {
  used: number
  resets_at: number
  at?: number
}

export interface SyncedQuotaGroup {
  name: string
  five_hour?: QuotaWindowLike
  weekly?: QuotaWindowLike
}

export interface SyncedQuota {
  known: boolean
  updated_at?: number
  plan?: string
  account?: string
  remaining_credits?: number
  five_hour?: QuotaWindowLike
  weekly?: QuotaWindowLike
  groups?: SyncedQuotaGroup[]
}

export const AGY_WATCHED_LIVE_EVERY_MS = 15 * 60_000

function isQuotaWindowExpiredSinceCapture(w: QuotaWindowLike | undefined, fallbackUpdatedAt: number, nowSec: number): boolean {
  if (!w || !Number.isFinite(w.resets_at) || w.resets_at <= 0 || w.resets_at > nowSec) return false
  const capturedAt = typeof w.at === 'number' && Number.isFinite(w.at) && w.at > 0 ? w.at : fallbackUpdatedAt
  return capturedAt < w.resets_at
}

export function isAgyQuotaSnapshotStaleForWatchedRefresh(
  q: SyncedQuota | undefined,
  nowSec: number,
  maxAgeSec = 15 * 60,
): boolean {
  if (!q || !q.known) return true
  const updatedAt = typeof q.updated_at === 'number' && Number.isFinite(q.updated_at) && q.updated_at > 0 ? q.updated_at : 0
  if (updatedAt <= 0 || nowSec - updatedAt >= maxAgeSec) return true
  if (isQuotaWindowExpiredSinceCapture(q.five_hour, updatedAt, nowSec)) return true
  if (isQuotaWindowExpiredSinceCapture(q.weekly, updatedAt, nowSec)) return true
  if (Array.isArray(q.groups)) {
    for (const g of q.groups) {
      if (isQuotaWindowExpiredSinceCapture(g.five_hour, updatedAt, nowSec)) return true
      if (isQuotaWindowExpiredSinceCapture(g.weekly, updatedAt, nowSec)) return true
    }
  }
  return false
}

export function shouldTriggerWatchedAgyLiveRefresh(opts: {
  visible: boolean
  focused: boolean
  nowMs: number
  lastLiveAskedAtMs: number
  q?: SyncedQuota
  minIntervalMs?: number
}): boolean {
  if (!opts.visible || !opts.focused) return false
  const minIntervalMs = opts.minIntervalMs ?? AGY_WATCHED_LIVE_EVERY_MS
  if (opts.lastLiveAskedAtMs > 0 && opts.nowMs - opts.lastLiveAskedAtMs < minIntervalMs) {
    return false
  }
  return isAgyQuotaSnapshotStaleForWatchedRefresh(opts.q, opts.nowMs / 1000, minIntervalMs / 1000)
}

// Decides whether QuotaChip should re-check the gateway cache (`?cached=1`) for
// an Antigravity session. Uses the later of `was.at` and `lastCacheCheckedAtMs`
// so that when `mergeQuotaSeen` preserves an active probe's `cachedOnly: false`
// entry (refusing to overwrite `was.at` on equal `updated_at`), subsequent
// 1-minute ticks and focus events still honor the 5-minute cache check throttle.
export function shouldFetchAgyChipCache(
  was: { at: number } | undefined,
  lastCacheCheckedAtMs: number | undefined,
  nowMs: number,
  intervalMs: number,
): boolean {
  if (!was) return true
  const lastCacheCheckAt = Math.max(was.at, lastCacheCheckedAtMs ?? 0)
  return nowMs - lastCacheCheckAt >= intervalMs
}

export type SyncQuotaProvider = 'agy' | 'claude'

export interface SubscriptionQuotaSyncEvent {
  provider: 'agy'
  host_id: number
  updated_at: number
  quota: SyncedQuota
}

export interface SubscriptionQuotaInvalidateEvent {
  provider: SyncQuotaProvider
  host_id: number
  updated_at: number
  source_key?: string
}

export interface QuotaSyncStateLike {
  known?: boolean
  updated_at?: number
  read_failed?: boolean
  account?: string
  account_state?: 'confirmed' | 'unknown'
  pre_login?: boolean
  host_account?: string
  host_signed_out?: boolean
  account_mismatch?: boolean
  shared_server?: boolean
  account_count?: number
}

export interface QuotaSeenLike<Q extends QuotaSyncStateLike = QuotaSyncStateLike> {
  at: number
  q: Q | 'failed'
  last?: Q
  lastAt?: number
  n: number
  cachedOnly?: boolean
}

function effectiveQuotaUpdatedAt(entry: QuotaSeenLike | undefined): {
  known: boolean
  healthy: boolean
  updatedAt: number
} {
  if (!entry) return { known: false, healthy: false, updatedAt: 0 }
  const qObj = entry.q !== 'failed' ? entry.q : undefined
  const qKnown = !!qObj?.known
  const qHealthy = qKnown && !qObj?.read_failed
  const effective = qKnown ? qObj : entry.last?.known ? entry.last : undefined
  const updatedAt =
    effective && typeof effective.updated_at === 'number' && Number.isFinite(effective.updated_at) && effective.updated_at > 0
      ? effective.updated_at
      : 0
  return { known: !!effective, healthy: qHealthy, updatedAt }
}

// Unified monotonicity guard shared by both `askQuota` responses and
// subscription-to-status-bar sync:
// - When `enforceTimestampMonotonicity` is true (default, used for host-scoped `agy`),
//   both incoming `q` and existing `was.q` (or `was.last`) are `known` with positive
//   `updated_at` timestamps:
//   - Never allow a strictly older `incoming.updated_at < existing.updated_at` to overwrite `existing`.
//   - Always allow a strictly newer `incoming.updated_at > existing.updated_at` to win even if `n < was.n`
//     (bumping stored `n = Math.max(was.n, n)`).
//   - When timestamps are equal, healthy reads beat failed/read_failed entries and
//     active reads upgrade `cachedOnly` entries without downgrading active entries.
// - When `enforceTimestampMonotonicity` is false (multi-account `claude`, where switching
//   accounts on the same host can legitimately return a snapshot with an earlier `updated_at`),
//   ordering falls through directly to request sequence `n` and the `cachedOnly` guard.
export function mergeQuotaSeen<Q extends QuotaSyncStateLike>(
  was: QuotaSeenLike<Q> | undefined,
  incoming: Omit<QuotaSeenLike<Q>, 'n'>,
  n: number,
  opts?: { enforceTimestampMonotonicity?: boolean },
): { entry: QuotaSeenLike<Q>; changed: boolean } {
  if (!was) {
    return { entry: { ...incoming, n }, changed: true }
  }
  const enforceMonotonic = opts?.enforceTimestampMonotonicity !== false
  const inPrimaryKnown = incoming.q !== 'failed' && !!incoming.q.known
  const inPrimaryHealthy = inPrimaryKnown && !(incoming.q as QuotaSyncStateLike).read_failed
  const inPrimaryAt =
    inPrimaryKnown &&
    typeof (incoming.q as QuotaSyncStateLike).updated_at === 'number' &&
    Number.isFinite((incoming.q as QuotaSyncStateLike).updated_at) &&
    ((incoming.q as QuotaSyncStateLike).updated_at ?? 0) > 0
      ? ((incoming.q as QuotaSyncStateLike).updated_at as number)
      : 0
  const wasInfo = effectiveQuotaUpdatedAt(was)
  const wasEffective = was.q !== 'failed' ? was.q : was.last
  const inObj = incoming.q !== 'failed' ? incoming.q : undefined
  const normAcct = (v?: string) => (v ?? '').trim().toLowerCase()
  const accountStateChanged =
    !!inObj &&
    (normAcct(wasEffective?.account) !== normAcct(inObj.account) ||
      (wasEffective?.account_state ?? '') !== (inObj.account_state ?? '') ||
      Boolean(wasEffective?.pre_login) !== Boolean(inObj.pre_login) ||
      inObj.account_state === 'unknown' ||
      Boolean(wasEffective?.account_mismatch) !== Boolean(inObj.account_mismatch) ||
      normAcct(wasEffective?.host_account) !== normAcct(inObj.host_account) ||
      Boolean(wasEffective?.host_signed_out) !== Boolean(inObj.host_signed_out))

  if (enforceMonotonic && !accountStateChanged && inPrimaryKnown && inPrimaryAt > 0 && wasInfo.known && wasInfo.updatedAt > 0) {
    if (inPrimaryAt < wasInfo.updatedAt) {
      return { entry: was, changed: false }
    }
    if (inPrimaryAt > wasInfo.updatedAt) {
      return { entry: { ...incoming, n: Math.max(was.n, n) }, changed: true }
    }
    if (!wasInfo.healthy && inPrimaryHealthy) {
      return { entry: { ...incoming, n: Math.max(was.n, n) }, changed: true }
    }
    if (wasInfo.healthy && !was.cachedOnly && incoming.cachedOnly) {
      return { entry: was, changed: false }
    }
    if (inPrimaryHealthy && !incoming.cachedOnly && was.cachedOnly) {
      return { entry: { ...incoming, n: Math.max(was.n, n) }, changed: true }
    }
    if (was.n < n) {
      return { entry: { ...incoming, n }, changed: true }
    }
    return { entry: was, changed: false }
  }

  if (was.n < n) {
    if (
      incoming.cachedOnly &&
      !was.cachedOnly &&
      !accountStateChanged &&
      incoming.q !== 'failed' &&
      !incoming.q.known &&
      incoming.q.account_state !== 'unknown'
    ) {
      return { entry: was, changed: false }
    }
    return { entry: { ...incoming, n }, changed: true }
  }
  return { entry: was, changed: false }
}

// Builds a `QuotaSeen` candidate from a host-scoped subscription snapshot while
// preserving its real capture age (`lastAt` / `at`) and keeping `cachedOnly: true`
// so `QuotaPart` never treats a historical snapshot as an active probe.
export function buildSyncedQuotaEntry<Q extends SyncedQuota>(
  cur: QuotaSeenLike<Q> | undefined,
  ev: SubscriptionQuotaSyncEvent,
  nowMs: number,
): Omit<QuotaSeenLike<Q>, 'n'> {
  const capturedMs = ev.updated_at > 0 ? Math.min(ev.updated_at * 1000, nowMs) : nowMs
  const q = {
    known: true,
    updated_at: ev.updated_at,
    plan: ev.quota.plan,
    account: ev.quota.account,
    remaining_credits: ev.quota.remaining_credits,
    five_hour: ev.quota.five_hour,
    weekly: ev.quota.weekly,
    groups: ev.quota.groups,
  } as Q
  const curHealthyAndNotOlder =
    !!cur &&
    cur.q !== 'failed' &&
    !!cur.q.known &&
    !(cur.q as QuotaSyncStateLike).read_failed &&
    (cur.q.updated_at ?? 0) >= ev.updated_at
  return {
    at: curHealthyAndNotOlder ? Math.max(cur.at, capturedMs) : capturedMs,
    q,
    last: q,
    lastAt: capturedMs,
    cachedOnly: true,
  }
}

// Monotonic guard for host-scoped subscription -> status bar quota sync:
// never allow an older snapshot to overwrite a newer updated_at.
export function shouldApplyQuotaSync(
  current: QuotaSyncStateLike | 'failed' | undefined,
  currentLast: QuotaSyncStateLike | undefined,
  incomingUpdatedAt: number,
): boolean {
  if (!Number.isFinite(incomingUpdatedAt) || incomingUpdatedAt <= 0) return false
  const curKnown = current && current !== 'failed' && current.known && !current.read_failed
  const effectiveCur = current === 'failed' ? currentLast : current?.known ? current : currentLast
  const curAt =
    effectiveCur && typeof effectiveCur.updated_at === 'number' && Number.isFinite(effectiveCur.updated_at)
      ? effectiveCur.updated_at
      : 0
  if (incomingUpdatedAt < curAt) return false
  if (incomingUpdatedAt > curAt) return true
  return !curKnown
}

const latestSyncedByHost = new Map<string, SubscriptionQuotaSyncEvent>()
const latestInvalidatedByHost = new Map<string, number>()
const quotaSyncListeners = new Set<(ev: SubscriptionQuotaSyncEvent) => void>()
const quotaInvalidateListeners = new Set<(ev: SubscriptionQuotaInvalidateEvent) => void>()

function syncedHostKey(provider: SyncQuotaProvider, hostId: number): string {
  return `${provider}\0${hostId}`
}

export function emitSubscriptionQuotaSync(ev: SubscriptionQuotaSyncEvent): void {
  if (!ev || ev.provider !== 'agy' || !ev.quota?.known || !Number.isFinite(ev.host_id) || ev.host_id <= 0) return
  if (!Number.isFinite(ev.updated_at) || ev.updated_at <= 0) return
  const key = syncedHostKey(ev.provider, ev.host_id)
  const prev = latestSyncedByHost.get(key)
  if (prev && prev.updated_at > ev.updated_at) return
  latestSyncedByHost.set(key, ev)
  if (latestSyncedByHost.size > 64) {
    const oldest = latestSyncedByHost.keys().next().value
    if (oldest !== undefined) latestSyncedByHost.delete(oldest)
  }
  for (const fn of quotaSyncListeners) fn(ev)
}

export function onSubscriptionQuotaSync(fn: (ev: SubscriptionQuotaSyncEvent) => void): () => void {
  quotaSyncListeners.add(fn)
  return () => {
    quotaSyncListeners.delete(fn)
  }
}

export function emitSubscriptionQuotaInvalidate(ev: SubscriptionQuotaInvalidateEvent): void {
  if (!ev || (ev.provider !== 'claude' && ev.provider !== 'agy') || !Number.isFinite(ev.host_id) || ev.host_id <= 0) return
  if (!Number.isFinite(ev.updated_at) || ev.updated_at <= 0) return
  const key = syncedHostKey(ev.provider, ev.host_id)
  const prev = latestInvalidatedByHost.get(key)
  if (prev !== undefined && prev >= ev.updated_at) return
  latestInvalidatedByHost.set(key, ev.updated_at)
  if (latestInvalidatedByHost.size > 64) {
    const oldest = latestInvalidatedByHost.keys().next().value
    if (oldest !== undefined) latestInvalidatedByHost.delete(oldest)
  }
  for (const fn of quotaInvalidateListeners) fn(ev)
}

export function onSubscriptionQuotaInvalidate(fn: (ev: SubscriptionQuotaInvalidateEvent) => void): () => void {
  quotaInvalidateListeners.add(fn)
  return () => {
    quotaInvalidateListeners.delete(fn)
  }
}

export function getLatestSyncedQuota(provider: 'agy', hostId: number): SubscriptionQuotaSyncEvent | undefined {
  if (provider !== 'agy' || !Number.isFinite(hostId) || hostId <= 0) return undefined
  return latestSyncedByHost.get(syncedHostKey(provider, hostId))
}

export function clearLatestSyncedQuota(): void {
  latestSyncedByHost.clear()
  latestInvalidatedByHost.clear()
}

// Picks the quota window (and its owning group name) to display from multiple
// model-family groups:
// 1. Highest effective usage (expired windows count as 0%).
// 2. Still-active windows (resets_at > now) always beat already-expired ones so
//    an active 0% window keeps its live reset countdown instead of flipping to "reset".
// 3. Deterministic tie-break: among active windows, soonest resets_at first;
//    among expired windows, most recently reset first; then fresher capture `at`.
export function pickMostUsedQuotaWindowWithGroup<G extends { name?: string }, W extends QuotaWindowLike>(
  groups: readonly G[] | undefined,
  pick: (g: G) => W | undefined,
  now: number,
): { groupName?: string; window: W } | undefined {
  if (!groups || groups.length === 0) return undefined
  const entries: Array<{ groupName?: string; window: W }> = []
  for (const g of groups) {
    const w = pick(g)
    if (w) entries.push({ groupName: g.name, window: w })
  }
  if (entries.length === 0) return undefined
  entries.sort((ea, eb) => {
    const a = ea.window
    const b = eb.window
    const aValid = a.resets_at > now
    const bValid = b.resets_at > now
    const aUsed = aValid ? a.used : 0
    const bUsed = bValid ? b.used : 0
    if (bUsed !== aUsed) return bUsed - aUsed
    if (aValid !== bValid) return aValid ? -1 : 1
    if (a.resets_at !== b.resets_at) return aValid ? a.resets_at - b.resets_at : b.resets_at - a.resets_at
    return (b.at ?? 0) - (a.at ?? 0)
  })
  return entries[0]
}

export function pickMostUsedQuotaWindow<G, W extends QuotaWindowLike>(
  groups: readonly G[] | undefined,
  pick: (g: G) => W | undefined,
  now: number,
): W | undefined {
  return pickMostUsedQuotaWindowWithGroup(groups as readonly (G & { name?: string })[] | undefined, pick, now)?.window
}

// Extracts a compact account prefix for the Antigravity status-bar chip
// (e.g. "fujigao20@gmail.com" -> "fujigao20"), capped cleanly at maxLen chars.
export function formatShortAccountPrefix(account?: string | null, maxLen = 14): string {
  const clean = (account ?? '').trim()
  if (!clean || /^host:\d+$/.test(clean)) return ''
  const atIdx = clean.indexOf('@')
  const base = atIdx > 0 ? clean.slice(0, atIdx) : clean
  if (!base) return ''
  const chars = Array.from(base)
  if (chars.length <= maxLen) return base
  return chars.slice(0, Math.max(1, maxLen - 1)).join('') + '…'
}

// Only display the short account prefix on the Antigravity status-bar chip when
// the user has >= 2 Antigravity accounts OR the current session has an account mismatch.
export function shouldShowAgyChipAccountPrefix(
  q?: Pick<QuotaSyncStateLike, 'account' | 'account_mismatch' | 'account_count'>,
): boolean {
  if (!q) return false
  if (!formatShortAccountPrefix(q.account)) return false
  return (q.account_count ?? 0) >= 2 || q.account_mismatch === true
}

// Render the Antigravity QuotaChip even when no quota windows exist if there is
// an account mismatch or an unbound pre-tracking / pre-login session.
export function shouldRenderAgyChipWithoutWindows(
  q?: Pick<QuotaSyncStateLike, 'account_mismatch' | 'account_state' | 'pre_login' | 'host_account' | 'host_signed_out'>,
): boolean {
  if (!q) return false
  if (q.account_mismatch === true) return true
  if (
    q.account_state === 'unknown' &&
    (Boolean(q.pre_login) || Boolean(q.host_account?.trim()) || Boolean(q.host_signed_out))
  ) {
    return true
  }
  return false
}

export function agyMismatchDismissKey(
  session: string,
  account?: string | null,
  hostAccount?: string | null,
  hostSignedOut?: boolean,
  preLogin?: boolean,
): string {
  const s = (session ?? '').trim()
  const a = (account ?? '').trim().toLowerCase() || (preLogin ? 'pre_login' : '')
  const h = hostSignedOut ? 'signed_out' : (hostAccount ?? '').trim().toLowerCase()
  return `${s}\0${a}\0${h}`
}

export interface RestartBusyConfirmExtra {
  turn_active?: boolean
  active_subagents?: number
  bg_cmds?: number
  shared_server?: boolean
  shared_server_active_turns?: number
}

export const AGY_UNKNOWN_PROBE_COOLDOWN_MS = 60_000
export const AGY_PRELOGIN_PROBE_COOLDOWN_MS = 15_000

// Allows one non-cached /proc binding probe per session tab (with 60s cooldown,
// or 15s for pre_login sessions waiting for passive `/usage` detection),
// independent of the host-wide 15-minute quota live-refresh throttle.
export function shouldProbeUnknownAgyBinding(
  q: Pick<QuotaSyncStateLike, 'account_state' | 'pre_login'> | 'failed' | undefined,
  lastProbedAtMs: number | undefined,
  nowMs: number,
  cooldownMs?: number,
): boolean {
  if (!q || q === 'failed' || q.account_state !== 'unknown') return false
  const effectiveCooldown =
    cooldownMs ?? (q.pre_login ? AGY_PRELOGIN_PROBE_COOLDOWN_MS : AGY_UNKNOWN_PROBE_COOLDOWN_MS)
  if (lastProbedAtMs && nowMs - lastProbedAtMs < effectiveCooldown) return false
  return true
}

// Never retain Account A's cached quota snapshot (`last`) when a response arrives
// with `known: false` for a different (unfetched) Account B or `account_state: 'unknown'`.
export function shouldPreserveQuotaLast(
  prevLast: Pick<QuotaSyncStateLike, 'account'> | undefined,
  incoming: Pick<QuotaSyncStateLike, 'known' | 'account' | 'account_state'>,
  cachedOnly: boolean,
): boolean {
  if (!cachedOnly) return false
  if (incoming.account_state === 'unknown') return false
  const inAcct = (incoming.account ?? '').trim().toLowerCase()
  const prevAcct = (prevLast?.account ?? '').trim().toLowerCase()
  if (inAcct && inAcct !== prevAcct) return false
  return true
}

// Verifies before firing a queued "wait until idle to restart" action that the
// host is still signed in to the same expected account the user confirmed.
export function shouldProceedPendingAutoRestart(opts: {
  expectedHostAccount?: string | null
  currentHostAccount?: string | null
  hostSignedOut?: boolean
  mismatch?: boolean
}): boolean {
  if (!opts.mismatch || opts.hostSignedOut) return false
  const expected = (opts.expectedHostAccount ?? '').trim().toLowerCase()
  const current = (opts.currentHostAccount ?? '').trim().toLowerCase()
  if (!current) return false
  if (expected && current !== expected) return false
  return true
}

export function parseRestartBusyConfirmExtra(extra: unknown): RestartBusyConfirmExtra {
  if (!extra || typeof extra !== 'object') return {}
  const o = extra as Record<string, unknown>
  const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0)
  return {
    turn_active: o.turn_active === true,
    active_subagents: num(o.active_subagents),
    bg_cmds: num(o.bg_cmds),
    shared_server: o.shared_server === true,
    shared_server_active_turns: num(o.shared_server_active_turns),
  }
}
