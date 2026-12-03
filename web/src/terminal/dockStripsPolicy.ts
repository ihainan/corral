// Layout helpers for the status strip stack directly above the conversation composer.
//
// Priority order (highest priority stays closest to the composer):
//   1. Urgent waiting-for-user strips (WaitingSubagentsBar, convo-waiting) — pinned
//      outside the scrollable stack so they are always visible above the composer.
//   2. Queued messages (Queue) — bottom of the stack (immediately above urgent strips).
//   3. Background work & task list (RunningWork, Tasks) — upper part of the stack.

// Compute a snapped max-height (px) for the scrollable strip stack so that at rest
// whole strips are shown without slicing any strip's text in half. Strips are packed
// from the bottom (highest priority) upward within `maxPx`.
// Returns `null` when all strips already fit within `maxPx` (no scrolling needed).
export function computeSnappedStripsMaxHeight(
  childHeights: readonly number[],
  gapPx: number,
  maxPx: number,
): number | null {
  if (!childHeights.length || !Number.isFinite(maxPx) || maxPx <= 0) return null
  const g = Math.max(0, Number.isFinite(gapPx) ? gapPx : 0)
  const total =
    childHeights.reduce((acc, h) => acc + Math.max(0, h), 0) +
    g * Math.max(0, childHeights.length - 1)
  if (total <= maxPx + 0.5) return null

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

// Decide whether stacked strips should start in compact single-line summary mode
// (e.g. Queue collapsed to one line, tight composer hint suppressed).
export function shouldCompactDockStrips(stripCount: number): boolean {
  return stripCount >= 2
}
