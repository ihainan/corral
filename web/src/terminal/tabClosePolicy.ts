// Pure tab-closing policies for TerminalTabs (items 003, 051, 074):
// - Item 074: closing a background tab keeps the active tab and its focus.
// - Item 051: batch close removes only succeeded tabs and reports failures for retry.
// - Item 003: batch close wording & danger styling match whether plain terminals are affected.

import type { SessionInfo } from '../api'
import { canEndRemoteSession } from './endSessionPolicy'

// Returns the route to navigate to after closing a single tab, or null when
// the closed tab is not the currently active tab (so the user stays put).
// When liveTabs is provided, only neighbours still present in liveTabs are
// considered (preserving the order captured at close-click time).
export function nextRouteAfterClosingTab(
  tabs: ReadonlyArray<Pick<SessionInfo, 'id' | 'host_id'>>,
  closedId: string,
  currentId: string,
  liveTabs?: ReadonlyArray<Pick<SessionInfo, 'id' | 'host_id'>>,
): string | null {
  if (closedId !== currentId) return null
  const liveIds = liveTabs ? new Set(liveTabs.filter((s) => s.host_id !== 0).map((s) => s.id)) : null
  const base = liveIds ? tabs.filter((s) => s.id === closedId || liveIds.has(s.id)) : tabs
  const i = base.findIndex((s) => s.id === closedId)
  const rest = base.filter((s) => s.id !== closedId && s.host_id !== 0)
  const next = rest[Math.min(Math.max(i, 0), rest.length - 1)]
  return next ? '/t/' + next.id : '/t'
}

// Returns the route to navigate to after a batch close, or null if the active
// tab was not among the successfully closed tabs.
export function nextRouteAfterBatchClose(
  tabs: ReadonlyArray<Pick<SessionInfo, 'id' | 'host_id'>>,
  succeededIds: ReadonlySet<string>,
  keepId: string,
  currentId: string,
): string | null {
  if (!succeededIds.has(currentId)) return null
  if (keepId && !succeededIds.has(keepId)) return '/t/' + keepId
  const remaining = tabs.filter((s) => !succeededIds.has(s.id) && s.host_id !== 0)
  return remaining[0] ? '/t/' + remaining[0].id : '/t'
}

export interface BatchCloseFailure<T> {
  item: T
  reason: string
}

export function partitionBatchCloseResults<T>(
  list: ReadonlyArray<T>,
  results: ReadonlyArray<PromiseSettledResult<unknown>>,
  formatError: (err: unknown) => string,
): { succeeded: T[]; failed: BatchCloseFailure<T>[] } {
  const succeeded: T[] = []
  const failed: BatchCloseFailure<T>[] = []
  for (let i = 0; i < list.length; i++) {
    const item = list[i]
    const res = results[i]
    if (res && res.status === 'fulfilled') {
      succeeded.push(item)
    } else {
      const err = res?.status === 'rejected' ? res.reason : undefined
      const human =
        typeof err === 'object' && err !== null && typeof (err as { human?: unknown }).human === 'string'
          ? (err as { human: string }).human
          : ''
      failed.push({ item, reason: human || formatError(err) })
    }
  }
  return { succeeded, failed }
}

export interface BatchClosePolicy {
  kind: 'disconnect' | 'plain' | 'mixed'
  danger: boolean
  titleKey: 'tabs.disconnectMany' | 'tabs.closeManyPlain' | 'tabs.closeMany'
  bodyKey: 'tabs.disconnectManyConfirm' | 'tabs.closeManyPlainConfirm' | 'tabs.closeManyMixedConfirm'
  confirmKey: 'tabs.disconnectMany' | 'tabs.closeManyPlain' | 'tabs.closeMany'
}

export function batchClosePolicy(
  list: ReadonlyArray<Pick<SessionInfo, 'persistence'>>,
): BatchClosePolicy {
  let persistent = 0
  let plain = 0
  for (const s of list) {
    if (canEndRemoteSession(s)) persistent++
    else plain++
  }
  if (plain === 0) {
    return {
      kind: 'disconnect',
      danger: false,
      titleKey: 'tabs.disconnectMany',
      bodyKey: 'tabs.disconnectManyConfirm',
      confirmKey: 'tabs.disconnectMany',
    }
  }
  if (persistent === 0) {
    return {
      kind: 'plain',
      danger: true,
      titleKey: 'tabs.closeManyPlain',
      bodyKey: 'tabs.closeManyPlainConfirm',
      confirmKey: 'tabs.closeManyPlain',
    }
  }
  return {
    kind: 'mixed',
    danger: true,
    titleKey: 'tabs.closeMany',
    bodyKey: 'tabs.closeManyMixedConfirm',
    confirmKey: 'tabs.closeMany',
  }
}
