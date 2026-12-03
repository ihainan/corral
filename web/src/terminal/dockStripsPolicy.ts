// Layout helpers for the status strip stack directly above the conversation composer.
//
// Priority order (highest priority stays closest to the composer):
//   1. Urgent waiting-for-user strips (WaitingSubagentsBar, convo-waiting) — pinned
//      outside the scrollable stack so they are always visible above the composer.
//   2. Queued messages (Queue) — bottom of the stack (immediately above urgent strips).
//   3. Background work & task list (RunningWork, Tasks) — upper part of the stack.

export const COMPACT_DOCK_HEIGHT_THRESHOLD = 780
export const COMPACT_DOCK_PHONE_WIDTH = 480
export const COMPACT_DOCK_PHONE_OVERHEAD = 100

// A task list only occupies space in the dock when at least one task is unfinished.
export function hasVisibleTasks(tasks?: readonly { status: string }[] | null): boolean {
  return !!tasks && tasks.length > 0 && tasks.some((x) => x.status !== 'completed')
}

export type CompactStripsBudget = {
  maxHeight: number
  bodyMaxHeight: number
}

// Compute the live vertical budget for the compact scrollable strip stack and its
// expanded card body list from the measured `.convo-body` height and sibling dock heights.
// In non-compact mode (desktop / tall portrait tablet) this helper is not used at all.
export function computeCompactStripsBudget(params: {
  availableHeight: number
  siblingDockHeight: number
  minThreadHeight: number
  hasExpanded: boolean
  isSplitCol?: boolean
}): CompactStripsBudget {
  const { availableHeight, siblingDockHeight, minThreadHeight, hasExpanded, isSplitCol = false } = params
  if (!Number.isFinite(availableHeight) || availableHeight <= 0) {
    return { maxHeight: 220, bodyMaxHeight: 116 }
  }
  const free = Math.floor(
    availableHeight - Math.max(0, siblingDockHeight) - Math.max(0, minThreadHeight),
  )
  const shareCap = isSplitCol
    ? hasExpanded
      ? Math.floor(availableHeight * 0.65)
      : Math.max(48, Math.floor(availableHeight * 0.22))
    : Math.floor(availableHeight * 0.42)
  const maxHeight = Math.max(32, Math.min(Math.max(free, 32), Math.max(shareCap, 32)))
  const bodyMaxHeight = Math.max(24, Math.min(180, maxHeight - 48))
  return { maxHeight, bodyMaxHeight }
}

// Enable compact single-line strip folding only when vertical space is actually tight
// (e.g. phone, landscape tablet, short window, or vertical split pane). Desktop 1440x900
// and tall portrait tablets keep normal expanded cards untouched.
export function shouldCompactDockStrips(
  stripCount: number,
  availableHeight: number,
  availableWidth = 1024,
): boolean {
  if (stripCount < 2) return false
  if (!Number.isFinite(availableHeight) || availableHeight <= 0) return false
  const effectiveHeight =
    Number.isFinite(availableWidth) && availableWidth > 0 && availableWidth < COMPACT_DOCK_PHONE_WIDTH
      ? availableHeight - COMPACT_DOCK_PHONE_OVERHEAD
      : availableHeight
  return effectiveHeight < COMPACT_DOCK_HEIGHT_THRESHOLD
}
