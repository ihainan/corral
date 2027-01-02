// Pure state persistence helpers for the right-hand session context dock panel.
// Kept free of React/DOM imports so Node test scripts can test storage
// persistence and tab normalization directly.

export type DockTab = 'changes' | 'files' | 'terminal' | 'info'
export const DOCK_TABS: readonly DockTab[] = ['changes', 'files', 'terminal', 'info']

export const DOCK_W = { min: 320, max: 720, at: 420 } as const

export type DockKept = {
  open: boolean
  tab: DockTab
  width: number
  big: boolean
}

const KEY = 'corral.dock'

export function normalizeDockTab(tab: unknown): DockTab {
  return typeof tab === 'string' && (DOCK_TABS as readonly string[]).includes(tab) ? (tab as DockTab) : 'changes'
}

export function parseDockKept(raw: string | null): DockKept {
  try {
    const v = JSON.parse(raw ?? 'null') as Partial<Record<keyof DockKept, unknown>> | null
    return {
      open: v?.open === true,
      tab: normalizeDockTab(v?.tab),
      width: typeof v?.width === 'number' && Number.isFinite(v.width) ? Math.min(DOCK_W.max, Math.max(DOCK_W.min, v.width)) : DOCK_W.at,
      big: v?.big === true,
    }
  } catch {
    return { open: false, tab: 'changes', width: DOCK_W.at, big: false }
  }
}

export function dockKept(storage?: Pick<Storage, 'getItem'>): DockKept {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    return parseDockKept(st ? st.getItem(KEY) : null)
  } catch {
    return { open: false, tab: 'changes', width: DOCK_W.at, big: false }
  }
}

export function keepDock(k: Partial<DockKept>, storage?: Pick<Storage, 'getItem' | 'setItem'>) {
  try {
    const st = storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
    if (!st) return
    const cur = dockKept(st)
    const next: DockKept = {
      ...cur,
      ...k,
      tab: normalizeDockTab(k.tab !== undefined ? k.tab : cur.tab),
    }
    st.setItem(KEY, JSON.stringify(next))
  } catch {
    /* (not kept: as it is now, this page) */
  }
}

// Closing the conversation side dock unmounts FilesBrowser and aborts active or
// queued uploads, so confirm before closing whenever any upload is still running.
export function shouldConfirmDockClose(runningUploads: number): boolean {
  return runningUploads > 0
}
