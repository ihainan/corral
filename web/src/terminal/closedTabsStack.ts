// Bounded MRU closed tab stack & split/pin restoration policy (P1).
// Pure helpers so Node tests can import directly via transpileModule.

import { isDraftTabKey } from './draftTabPolicy'

export const MAX_CLOSED_TABS = 20
export const CLOSED_TAB_MISSING_GRACE_MS = 15_000

export interface ClosedTabLike {
  id: string
  key: string
  s: string
  pane?: string
  title?: string
  program?: string
  preview?: boolean
  pinned?: boolean
}

export interface ClosedTabEntry<T extends ClosedTabLike = ClosedTabLike> {
  tab: T
  groupId: string
  index: number
  wasPinned: boolean
  wasPreview?: boolean
  closedAt: number
}

export interface TabGroupRestoreSnapshot {
  id: string
  tabs: readonly { key: string; pinned?: boolean; preview?: boolean }[]
}

export type ValidSessionKeysFilter<T extends ClosedTabLike = ClosedTabLike> =
  | ReadonlySet<string>
  | ((entry: ClosedTabEntry<T>) => boolean)

export type ClosedTabStatus = 'valid' | 'confirmed_gone' | 'uncertain'

export interface PopReopenableOptions<T extends ClosedTabLike = ClosedTabLike> {
  validSessionKeys?: ValidSessionKeysFilter<T>
  /** Fine-grained entry classifier: 'uncertain' entries are skipped for this pop but preserved in nextStack (P1-7). */
  classifyEntry?: (entry: ClosedTabEntry<T>) => ClosedTabStatus
  /** Fine-grained key classifier: 'uncertain' keys are skipped for this pop but preserved in nextStack (P1-7). */
  classifyKey?: (key: string) => ClosedTabStatus
  groups?: readonly TabGroupRestoreSnapshot[]
  activeGroupId?: string | null
  /** Identifies tabs belonging to the leading pinned-tab run in a group. Defaults to `Boolean(tab.pinned)`. */
  isPinnedTab?: (tab: { key: string; pinned?: boolean; preview?: boolean }) => boolean
}

export interface RestoreTarget {
  targetGroupId: string | null
  insertIndex: number
  fellBackToActiveGroup: boolean
}

export interface PopReopenableResult<T extends ClosedTabLike = ClosedTabLike> extends RestoreTarget {
  entry: ClosedTabEntry<T> | null
  nextStack: ClosedTabEntry<T>[]
}

const defaultIsPinnedTab = (tab: { pinned?: boolean }): boolean => Boolean(tab.pinned)

function clampInt(n: number, min: number, max: number): number {
  const v = Number.isFinite(n) ? Math.trunc(n) : min
  return Math.max(min, Math.min(max, v))
}

function isValidEntry<T extends ClosedTabLike>(
  entry: ClosedTabEntry<T>,
  validSessionKeys?: ValidSessionKeysFilter<T>,
): boolean {
  if (!validSessionKeys) return true
  if (typeof validSessionKeys === 'function') return validSessionKeys(entry)
  if (entry.tab.key && validSessionKeys.has(entry.tab.key)) return true
  if (entry.tab.s && validSessionKeys.has(entry.tab.s)) return true
  return false
}

// Compute the exact restore group and clamped insertion index while preserving
// the leading pinned-tab run boundary:
// - Unpinned tabs NEVER insert inside the leading pinned run [0, pinnedCount - 1].
// - Pinned tabs ALWAYS stay inside the leading pinned run [0, pinnedCount].
export function computeRestoreTarget(
  entry: Pick<ClosedTabEntry, 'groupId' | 'index' | 'wasPinned'>,
  groups?: readonly TabGroupRestoreSnapshot[],
  activeGroupId?: string | null,
  isPinnedTab: (tab: { key: string; pinned?: boolean; preview?: boolean }) => boolean = defaultIsPinnedTab,
): RestoreTarget {
  if (!groups || groups.length === 0) {
    return {
      targetGroupId: entry.groupId || activeGroupId || null,
      insertIndex: Math.max(0, Number.isFinite(entry.index) ? Math.trunc(entry.index) : 0),
      fellBackToActiveGroup: false,
    }
  }

  const origGroup = groups.find((g) => g.id === entry.groupId)
  const targetGroup =
    origGroup ??
    (activeGroupId ? groups.find((g) => g.id === activeGroupId) : undefined) ??
    groups[0]
  const fellBackToActiveGroup = !origGroup

  let pinnedCount = 0
  while (pinnedCount < targetGroup.tabs.length && isPinnedTab(targetGroup.tabs[pinnedCount])) {
    pinnedCount++
  }

  const insertIndex = entry.wasPinned
    ? clampInt(entry.index, 0, pinnedCount)
    : clampInt(entry.index, pinnedCount, targetGroup.tabs.length)

  return {
    targetGroupId: targetGroup.id,
    insertIndex,
    fellBackToActiveGroup,
  }
}

// Push one or more closed tabs onto the bounded MRU stack (index 0 = most recent).
// Skips draft tabs (isDraftTabKey), deduplicates by tab.key, and caps at maxSize.
export function pushClosedTabs<T extends ClosedTabLike>(
  stack: readonly ClosedTabEntry<T>[],
  closedEntries: readonly ClosedTabEntry<T>[],
  maxSize = MAX_CLOSED_TABS,
): ClosedTabEntry<T>[] {
  const limit = Math.max(0, Math.trunc(maxSize))
  if (limit === 0) return []

  const next: ClosedTabEntry<T>[] = []
  const seen = new Set<string>()

  // Later items in closedEntries are more recently closed -> iterate from end.
  for (let i = closedEntries.length - 1; i >= 0; i--) {
    const item = closedEntries[i]
    if (!item?.tab?.key || isDraftTabKey(item.tab.key)) continue
    if (seen.has(item.tab.key)) continue
    seen.add(item.tab.key)
    next.push({
      tab: item.tab,
      groupId: item.groupId,
      index: Math.max(0, Number.isFinite(item.index) ? Math.trunc(item.index) : 0),
      wasPinned: Boolean(item.wasPinned),
      ...(item.wasPreview !== undefined ? { wasPreview: Boolean(item.wasPreview) } : {}),
      closedAt: item.closedAt,
    })
    if (next.length >= limit) return next
  }

  for (const item of stack) {
    if (!item?.tab?.key || isDraftTabKey(item.tab.key)) continue
    if (seen.has(item.tab.key)) continue
    seen.add(item.tab.key)
    next.push(item)
    if (next.length >= limit) break
  }

  return next
}

function isOptionsObject<T extends ClosedTabLike>(
  val: ValidSessionKeysFilter<T> | PopReopenableOptions<T> | undefined,
): val is PopReopenableOptions<T> {
  return !!val && typeof val === 'object' && !(val instanceof Set)
}

// Atomically pop the most recent closed tab not already open in openTabKeys
// (and accepted by optional classifyEntry / classifyKey / validSessionKeys),
// preserving 'uncertain' entries in nextStack so temporary host reconnects
// or partial session lists never wipe closed tab history (P1-7).
export function popReopenableTab<T extends ClosedTabLike>(
  stack: readonly ClosedTabEntry<T>[],
  openTabKeys: ReadonlySet<string> | readonly string[],
  validSessionKeysOrOpts?: ValidSessionKeysFilter<T> | PopReopenableOptions<T>,
): PopReopenableResult<T> {
  const openSet = openTabKeys instanceof Set ? openTabKeys : new Set(openTabKeys)
  const opts: PopReopenableOptions<T> = isOptionsObject(validSessionKeysOrOpts)
    ? validSessionKeysOrOpts
    : { validSessionKeys: validSessionKeysOrOpts }

  const keptUncertain: ClosedTabEntry<T>[] = []
  for (let i = 0; i < stack.length; i++) {
    const candidate = stack[i]
    if (!candidate?.tab?.key || isDraftTabKey(candidate.tab.key)) continue
    if (openSet.has(candidate.tab.key)) continue

    const verdict: ClosedTabStatus = opts.classifyEntry
      ? opts.classifyEntry(candidate)
      : opts.classifyKey
        ? opts.classifyKey(candidate.tab.key)
        : isValidEntry(candidate, opts.validSessionKeys)
          ? 'valid'
          : 'confirmed_gone'

    if (verdict === 'confirmed_gone') continue
    if (verdict === 'uncertain') {
      keptUncertain.push(candidate)
      continue
    }

    const target = computeRestoreTarget(candidate, opts.groups, opts.activeGroupId, opts.isPinnedTab)
    return {
      entry: candidate,
      nextStack: [...keptUncertain, ...stack.slice(i + 1)],
      ...target,
    }
  }

  return {
    entry: null,
    nextStack: keptUncertain,
    targetGroupId: null,
    insertIndex: 0,
    fellBackToActiveGroup: false,
  }
}

export interface ClassifyClosedTabParams {
  key: string
  goneKeys: ReadonlySet<string>
  liveKeys: ReadonlySet<string>
  summariesMissing: boolean
  entriesEmpty: boolean
  sessionReconnecting?: boolean
  sessionSummaryMissing?: boolean
  firstObservedMissingAt?: number
  nowMs: number
  graceMs?: number
}

// Track first-observed absence timestamp for closed tabs on ready, non-empty
// session lists (resetting whenever summaries are unavailable, empty during a
// gateway restart, or while the closed tab's session is reconnecting). Never
// falls back to entry.closedAt (Round 3/4 fix).
export function syncClosedMissingSince(
  closedKeys: readonly string[],
  liveKeys: ReadonlySet<string>,
  ready: boolean,
  missingMap: Map<string, number>,
  nowMs: number,
  reconnectingKeys?: ReadonlySet<string>,
): void {
  if (!ready || liveKeys.size === 0) {
    missingMap.clear()
    return
  }
  const closedSet = new Set(closedKeys)
  for (const k of [...missingMap.keys()]) {
    if (!closedSet.has(k) || liveKeys.has(k) || reconnectingKeys?.has(k)) missingMap.delete(k)
  }
  for (const k of closedSet) {
    if (!liveKeys.has(k) && !reconnectingKeys?.has(k) && !missingMap.has(k)) {
      missingMap.set(k, nowMs)
    }
  }
}

// Classify a closed tab's availability for reopen without discarding older
// closed tabs on a brief partial list during gateway restart.
export function classifyClosedTabAvailability(params: ClassifyClosedTabParams): ClosedTabStatus {
  const {
    key,
    goneKeys,
    liveKeys,
    summariesMissing,
    entriesEmpty,
    sessionReconnecting = false,
    sessionSummaryMissing = false,
    firstObservedMissingAt,
    nowMs,
    graceMs = CLOSED_TAB_MISSING_GRACE_MS,
  } = params
  if (goneKeys.has(key)) return 'confirmed_gone'
  if (liveKeys.has(key)) return 'valid'
  if (summariesMissing || entriesEmpty) return 'uncertain'
  if (sessionReconnecting || sessionSummaryMissing) return 'uncertain'
  if (firstObservedMissingAt !== undefined && nowMs - firstObservedMissingAt >= graceMs) {
    return 'confirmed_gone'
  }
  return 'uncertain'
}
