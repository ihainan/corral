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
  five_hour?: QuotaWindowLike
  weekly?: QuotaWindowLike
  groups?: SyncedQuotaGroup[]
}

export type SyncQuotaProvider = 'agy' | 'claude'

export interface SubscriptionQuotaSyncEvent {
  provider: SyncQuotaProvider
  host_id: number
  updated_at: number
  quota: SyncedQuota
}

export interface QuotaSyncStateLike {
  known?: boolean
  updated_at?: number
  read_failed?: boolean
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
const quotaSyncListeners = new Set<(ev: SubscriptionQuotaSyncEvent) => void>()

function syncedHostKey(provider: SyncQuotaProvider, hostId: number): string {
  return `${provider}\0${hostId}`
}

export function emitSubscriptionQuotaSync(ev: SubscriptionQuotaSyncEvent): void {
  if (!ev || !ev.quota?.known || !Number.isFinite(ev.host_id) || ev.host_id <= 0) return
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

export function getLatestSyncedQuota(provider: SyncQuotaProvider, hostId: number): SubscriptionQuotaSyncEvent | undefined {
  if (!Number.isFinite(hostId) || hostId <= 0) return undefined
  return latestSyncedByHost.get(syncedHostKey(provider, hostId))
}

export function clearLatestSyncedQuota(): void {
  latestSyncedByHost.clear()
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
