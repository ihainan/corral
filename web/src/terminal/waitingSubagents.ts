// Pure selection & suppression-target helpers for the parent conversation's
// waiting-subagent banner. Copy comes strictly from the shared askTextData.json
// table (via askText.ts), never duplicated here.

export const CONFIRMED_LINEAGE_SOURCES = new Set<string>([
  'corral_spawn',
  'metadata',
  'tool_log',
  'manual',
])

export function isConfirmedLineageSource(source?: string): boolean {
  return typeof source === 'string' && CONFIRMED_LINEAGE_SOURCES.has(source)
}

export interface WaitingChildCandidate {
  key: string
  title: string
  status: string
  lost?: boolean
  lineageSource?: string
  waitKind?: string
  role?: string
  detail?: string
  alertTargets?: string[]
  onPick: () => void
}

export type WaitingSubagentItem = WaitingChildCandidate

// selectWaitingConfirmedChildren returns only live child panes whose parent-child
// relationship is confirmed by Corral's herdr lineage tracker and whose live
// status is currently 'blocked' (waiting for the user).
export function selectWaitingConfirmedChildren<T extends WaitingChildCandidate>(children: readonly T[]): T[] {
  return children.filter((c) => !c.lost && c.status === 'blocked' && isConfirmedLineageSource(c.lineageSource))
}

// selectRunningConfirmedChildren applies the exact same confirmed parent-child
// lineage filter as selectWaitingConfirmedChildren, selecting live child panes
// whose status is currently 'working'.
export function selectRunningConfirmedChildren<T extends WaitingChildCandidate>(children: readonly T[]): T[] {
  return children.filter((c) => !c.lost && c.status === 'working' && isConfirmedLineageSource(c.lineageSource))
}

// collectWaitingAlertTargets gathers all (sessionId\0paneId) alert target keys
// covered by the currently-displayed waiting-subagent banner so InPageAlerts
// does not show duplicate floating cards while the user views the parent.
export function collectWaitingAlertTargets(children: readonly { alertTargets?: string[] }[]): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  for (const c of children) {
    if (!c.alertTargets) continue
    for (const k of c.alertTargets) {
      if (k && !seen.has(k)) {
        seen.add(k)
        out.push(k)
      }
    }
  }
  return out
}
