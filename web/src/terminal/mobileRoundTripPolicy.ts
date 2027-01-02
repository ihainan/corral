// Pure policy helpers for Mobile (< 700px) single-hand round-trip navigation,
// bottom navigation visibility, floating new-agent FAB gating, and strictly
// per-session isolated [Chat | Terminal] view state.
// Zero runtime imports so pure-Node tests can exercise every rule directly.

export type MobileConvoViewMode = 'chat' | 'terminal'
export type MobileConvoViewMap = Readonly<Record<string, MobileConvoViewMode>>

export function shouldShowMobileBottomNav(opts: {
  path: string
  inMobileDetail: boolean
  isPhone: boolean
}): boolean {
  if (!opts.isPhone) return false
  if (opts.inMobileDetail) return false
  if (/^\/(?:t|w)\/[^/]+/.test(opts.path)) return false
  return true
}

export function shouldShowMobileNewAgentFab(opts: {
  isPhone: boolean
  screen: 'list' | 'chat'
  isColdStart: boolean
  mobileView?: 'inbox' | 'tree'
}): boolean {
  return opts.isPhone && opts.screen === 'list' && !opts.isColdStart && opts.mobileView !== 'inbox'
}

export type MobileAgentsView = 'inbox' | 'tree'

export function shouldRenderMobilePhoneList(opts: {
  stack: boolean
  screen: 'list' | 'chat'
  sessionsLoaded: boolean
  entryCount: number
  coldStartOnboardingHold: boolean
  mobileView: MobileAgentsView
}): boolean {
  return (
    opts.stack &&
    opts.screen === 'list' &&
    !opts.coldStartOnboardingHold &&
    ((opts.sessionsLoaded && opts.entryCount > 0) || opts.mobileView === 'inbox')
  )
}

export function shouldShowMobileEmptyInboxSwitcher(opts: {
  stack: boolean
  screen: 'list' | 'chat'
  coldStartMode: boolean
  pendingTotal: number
  deliveriesCount: number
}): boolean {
  return opts.stack && opts.screen === 'list' && !opts.coldStartMode && (opts.pendingTotal > 0 || opts.deliveriesCount > 0)
}

export function mobileAgentsViewStorageKey(userId: number | null | undefined): string {
  const uid = typeof userId === 'number' && Number.isFinite(userId) && userId > 0 ? userId : 0
  return `corral.u${uid}.mobileAgentsView`
}

export function readMobileAgentsView(userId: number | null | undefined): MobileAgentsView {
  try {
    if (typeof sessionStorage === 'undefined') return 'tree'
    const raw = sessionStorage.getItem(mobileAgentsViewStorageKey(userId))
    return raw === 'inbox' ? 'inbox' : 'tree'
  } catch {
    return 'tree'
  }
}

export function writeMobileAgentsView(userId: number | null | undefined, view: MobileAgentsView): void {
  try {
    if (typeof sessionStorage === 'undefined') return
    sessionStorage.setItem(mobileAgentsViewStorageKey(userId), view)
  } catch {
    /* ignore storage errors */
  }
}

export function canShowInlineTerminalToggle(opts: {
  canDockTerminal: boolean
  hasViewOf: boolean
  hasConvoOf: boolean
  splitShown: boolean
}): boolean {
  return !opts.splitShown && opts.canDockTerminal && opts.hasViewOf && opts.hasConvoOf
}

export function createMobileViewState(): MobileConvoViewMap {
  return {}
}

export function getMobileConvoView(map: MobileConvoViewMap, entryKey: string | null | undefined): MobileConvoViewMode {
  if (!entryKey) return 'chat'
  return map[entryKey] === 'terminal' ? 'terminal' : 'chat'
}

export function setMobileConvoView(
  map: MobileConvoViewMap,
  entryKey: string,
  mode: MobileConvoViewMode,
): MobileConvoViewMap {
  if (!entryKey) return map
  if ((map[entryKey] ?? 'chat') === mode) return map
  if (mode === 'chat') {
    const next: Record<string, MobileConvoViewMode> = { ...map }
    delete next[entryKey]
    return next
  }
  return { ...map, [entryKey]: mode }
}

export function clearMobileConvoView(map: MobileConvoViewMap, entryKey: string): MobileConvoViewMap {
  if (!entryKey || !(entryKey in map)) return map
  const next: Record<string, MobileConvoViewMode> = { ...map }
  delete next[entryKey]
  return next
}

export interface MobileSessionRoundTripState {
  views: MobileConvoViewMap
  drafts: Readonly<Record<string, string>>
  scrolls: Readonly<Record<string, { top: number; pinned: boolean }>>
}

export function createMobileRoundTripState(): MobileSessionRoundTripState {
  return { views: {}, drafts: {}, scrolls: {} }
}

export function switchMobileSessionView(
  state: MobileSessionRoundTripState,
  entryKey: string,
  nextView: MobileConvoViewMode,
  scrollSnapshot?: { top: number; pinned: boolean },
): MobileSessionRoundTripState {
  const views = setMobileConvoView(state.views, entryKey, nextView)
  const scrolls =
    nextView === 'terminal' && scrollSnapshot
      ? { ...state.scrolls, [entryKey]: scrollSnapshot }
      : state.scrolls
  return { ...state, views, scrolls }
}

export function setMobileSessionDraft(
  state: MobileSessionRoundTripState,
  entryKey: string,
  draft: string,
): MobileSessionRoundTripState {
  if (!entryKey) return state
  if ((state.drafts[entryKey] ?? '') === draft) return state
  return { ...state, drafts: { ...state.drafts, [entryKey]: draft } }
}

export function getMobileSessionDraft(state: MobileSessionRoundTripState, entryKey: string): string {
  return state.drafts[entryKey] ?? ''
}
