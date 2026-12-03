// Layout helpers for the status strip stack directly above the conversation composer.
//
// Priority order (highest priority stays closest to the composer):
//   1. Urgent waiting-for-user strips (WaitingSubagentsBar, convo-waiting) — pinned
//      outside the scrollable stack so they are always visible above the composer.
//   2. Queued messages (Queue) — bottom of the stack (immediately above urgent strips).
//   3. Background work & task list (RunningWork, Tasks) — upper part of the stack.

export const COMPACT_DOCK_HEIGHT_THRESHOLD = 780
export const COMPACT_DOCK_PHONE_WIDTH = 600
export const COMPACT_DOCK_PHONE_OVERHEAD = 100

// A task list only occupies space in the dock when at least one task is unfinished.
export function hasVisibleTasks(tasks?: readonly { status: string }[] | null): boolean {
  return !!tasks && tasks.length > 0 && tasks.some((x) => x.status !== 'completed')
}

// Compute a snapped max-height (px) for the scrollable strip stack so that at rest
// whole strips are shown without slicing any strip's text in half.
// - When an expanded child index is provided and the stack overflows `maxPx`, snap
//   exclusively to that expanded child (bounded by `maxPx`) so its header + action
//   buttons stay visible at the top and no sibling peeks in sliced.
// - Otherwise pack whole strips from the bottom (highest priority) upward within `maxPx`.
// - Returns `null` when all strips already fit within `maxPx` (no scrolling needed).
export function computeSnappedStripsMaxHeight(
  childHeights: readonly number[],
  gapPx: number,
  maxPx: number,
  expandedIndex = -1,
): number | null {
  if (!childHeights.length || !Number.isFinite(maxPx) || maxPx <= 0) return null
  const g = Math.max(0, Number.isFinite(gapPx) ? gapPx : 0)
  const total =
    childHeights.reduce((acc, h) => acc + Math.max(0, h), 0) +
    g * Math.max(0, childHeights.length - 1)
  if (total <= maxPx + 0.5) return null

  if (expandedIndex >= 0 && expandedIndex < childHeights.length) {
    const h = Math.ceil(Math.max(0, childHeights[expandedIndex]))
    return Math.min(Math.floor(maxPx), h)
  }

  let sum = 0
  let count = 0
  for (let i = childHeights.length - 1; i >= 0; i--) {
    const h = Math.ceil(Math.max(0, childHeights[i]))
    const next = count === 0 ? h : sum + g + h
    if (next <= maxPx) {
      sum = next
      count++
    } else {
      break
    }
  }
  return count > 0 ? sum : Math.floor(maxPx)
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
