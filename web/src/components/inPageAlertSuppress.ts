// Coordinates suppression between active parent conversations' waiting-subagent
// banners and the global InPageAlerts floating card stack so the user never sees
// duplicate alerts for the same waiting sub-agent while looking at its parent.

const suppressedByOwner = new Map<string, Set<string>>()
const listeners = new Set<() => void>()

export function agentAlertTargetKey(url: string): string | null {
  if (!url) return null
  try {
    const u = new URL(url, 'https://corral.local')
    if (u.pathname !== '/agents' && u.pathname !== '/') return null
    const s = u.searchParams.get('s')
    const pane = u.searchParams.get('pane')
    if (!s || !pane) return null
    return `${s}\0${pane}`
  } catch {
    return null
  }
}

export function formatAgentTargetKey(sessionId: string, pane: string): string {
  return `${sessionId}\0${pane}`
}

function sameSet(a: Set<string> | undefined, b: Set<string>): boolean {
  if (!a) return b.size === 0
  if (a.size !== b.size) return false
  for (const x of b) if (!a.has(x)) return false
  return true
}

export function setSuppressedAlertTargets(ownerId: string, targets: Iterable<string>): void {
  const next = new Set<string>()
  for (const t of targets) {
    if (t) next.add(t)
  }
  const prev = suppressedByOwner.get(ownerId)
  if (sameSet(prev, next)) return
  if (next.size === 0) suppressedByOwner.delete(ownerId)
  else suppressedByOwner.set(ownerId, next)
  for (const fn of listeners) fn()
}

export function isAlertTargetSuppressed(url: string): boolean {
  const key = agentAlertTargetKey(url)
  if (!key) return false
  for (const set of suppressedByOwner.values()) {
    if (set.has(key)) return true
  }
  return false
}

export function onSuppressedAlertTargetsChange(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}
