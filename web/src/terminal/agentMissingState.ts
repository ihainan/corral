// Pure state classifier for AgentsChat when no active agent entry is currently
// resolved for a tab group (initial load, load failure, host reconnecting,
// gateway restart hold/timeout, confirmed ended on desktop or phone, empty states).

export type MissingAgentViewKind =
  | 'initial_loading'
  | 'initial_failed'
  | 'waiting'
  | 'reconnecting'
  | 'holding'
  | 'not_back_yet'
  | 'ended'
  | 'session_gone'
  | 'empty_tabs'
  | 'empty_sessions'

export interface MissingAgentViewInput {
  sessionsLoaded: boolean
  initialFailed: boolean
  stack: boolean
  screen: 'list' | 'chat'
  isFocused: boolean
  hasEntry: boolean
  hasPick: boolean
  hasFrontTab: boolean
  hadTabs: boolean
  hasAnyEntries: boolean
  pickedSessionState?: string
  pickedSessionSummaryMissing?: boolean
  waiting: boolean
  holding: boolean
  gaveUp: boolean
  closedLocally: boolean
  nonFocusedEnded: boolean
  explicitMissing?: boolean
}

export function classifyMissingAgentView(opts: MissingAgentViewInput): MissingAgentViewKind | null {
  if (opts.hasEntry) return null
  if (!opts.sessionsLoaded) {
    return opts.initialFailed ? 'initial_failed' : 'initial_loading'
  }
  const onPhoneList = opts.stack && opts.screen === 'list'
  if (onPhoneList) {
    return 'empty_sessions'
  }
  const hasTarget = opts.isFocused ? opts.hasPick : opts.hasFrontTab
  if (hasTarget && opts.pickedSessionState === 'reconnecting' && !opts.closedLocally) {
    return 'reconnecting'
  }
  if (!opts.isFocused) {
    return opts.nonFocusedEnded && opts.hasFrontTab ? 'ended' : 'waiting'
  }
  if (opts.waiting) return 'waiting'
  if (opts.holding) return 'holding'
  if (opts.explicitMissing) return 'session_gone'
  const viewingMissingAgent = opts.hasPick && (opts.stack ? opts.screen === 'chat' : opts.hasFrontTab)
  if (viewingMissingAgent) {
    const confirmedEnded =
      opts.closedLocally ||
      (opts.pickedSessionState === 'running' && !opts.pickedSessionSummaryMissing)
    if (confirmedEnded) return 'ended'
    return opts.gaveUp ? 'not_back_yet' : 'ended'
  }
  if (!opts.stack && opts.hasAnyEntries && opts.hadTabs && !opts.hasFrontTab) {
    return 'empty_tabs'
  }
  return 'empty_sessions'
}
