export type RevivableAgentKind = 'claude' | 'codex' | 'agy' | 'opencode' | 'devin'

export interface ReviveMuxSessionLike {
  id: string
  host_id: number
  persistence?: string
  mux_session?: string
  state: string
  standalone_exited?: unknown
  meta?: { t?: string; lost?: boolean } | null
}

export interface ResolveExitedReviveInput {
  exited?: boolean
  standaloneExited?: boolean
  rawAgent?: string | null
  boundAgent?: string | null
  rowSession?: string | null
  boundSession?: string | null
  cwd?: string | null
  wsLabel?: string | null
  paneLabel?: string | null
  tabLabel?: string | null
  noSessionSentinel?: string
}

export interface ExitedRevivePlan {
  kind: RevivableAgentKind
  resumeId: string
  dir: string
  label: string
  canDirectLaunch: boolean
}

export function normalizeRevivableKind(raw?: string | null): RevivableAgentKind | null {
  const s = (raw ?? '').trim().toLowerCase()
  if (!s) return null
  if (s === 'terminal' || /^pi(?:[-_\s]|$)/.test(s) || /^gemini(?:[-_\s]|$)/.test(s)) return null
  if (s === 'claude' || /claude/.test(s)) return 'claude'
  if (s === 'codex' || /codex/.test(s)) return 'codex'
  if (s === 'agy' || s === 'antigravity' || /^(?:agy|antigravity)(?:[-_\s]|$)/.test(s)) return 'agy'
  if (s === 'opencode' || /opencode/.test(s)) return 'opencode'
  if (s === 'devin' || /^devin(?:[-_\s]|$)/.test(s)) return 'devin'
  return null
}

function isLiveMux<S extends ReviveMuxSessionLike>(s: S): boolean {
  return (
    !s.standalone_exited &&
    (s.persistence === 'herdr' || s.persistence === 'tmux') &&
    s.state === 'running' &&
    !(s.meta && (s.meta.t === 'herdr' || s.meta.t === 'tmux') && s.meta.lost)
  )
}

function normMuxSession(name?: string): string {
  const v = (name ?? '').trim()
  return v || 'default'
}

export function pickLiveMuxSessionForRevive<S extends ReviveMuxSessionLike>(
  entrySession: S,
  allSessions: readonly S[],
): S | null {
  if (isLiveMux(entrySession)) return entrySession
  const sameHostLive = allSessions.filter((s) => s.host_id === entrySession.host_id && isLiveMux(s))
  if (sameHostLive.length === 0) return null
  const wantMux = normMuxSession(entrySession.mux_session)
  const exact = sameHostLive.find(
    (s) => s.persistence === entrySession.persistence && normMuxSession(s.mux_session) === wantMux,
  )
  if (exact) return exact
  const anyHerdr = sameHostLive.find((s) => s.persistence === 'herdr')
  if (anyHerdr) return anyHerdr
  const anyTmux = sameHostLive.find((s) => s.persistence === 'tmux')
  if (anyTmux) return anyTmux
  return null
}

export function resolveExitedRevivePlan(input: ResolveExitedReviveInput): ExitedRevivePlan | null {
  if (!input.exited && !input.standaloneExited) return null
  const kind = normalizeRevivableKind(input.boundAgent) ?? normalizeRevivableKind(input.rawAgent)
  if (!kind) return null
  const sentinel = input.noSessionSentinel ?? ''
  const cleanSession = (v?: string | null): string => {
    const trimmed = (v ?? '').trim()
    if (!trimmed || (sentinel && trimmed === sentinel)) return ''
    return trimmed
  }
  const resumeId = cleanSession(input.boundSession) || cleanSession(input.rowSession)
  const dir = (input.cwd ?? '').trim()
  if (!resumeId && !dir) return null
  const ws = (input.wsLabel ?? '').trim()
  const pane = (input.paneLabel ?? '').trim()
  const tab = (input.tabLabel ?? '').trim()
  const label = ((ws && ws !== '~' ? ws : '') || pane || tab || '').trim().slice(0, 80)
  return {
    kind,
    resumeId,
    dir,
    label,
    canDirectLaunch: Boolean(resumeId && dir),
  }
}

export interface ResolveLiveRestartInput {
  persistence?: string
  pane?: string | null
  lost?: boolean
  reconnecting?: boolean
  exited?: boolean
  standaloneExited?: boolean
  rawAgent?: string | null
  boundAgent?: string | null
  rowSession?: string | null
  boundSession?: string | null
  noSessionSentinel?: string
}

export type LiveRestartPlan =
  | { visible: false }
  | { visible: true; enabled: false; kind: RevivableAgentKind; pane: string; disabledReasonKey: 'agent.restartNoSessionHint' }
  | { visible: true; enabled: true; kind: RevivableAgentKind; pane: string; session: string }

// Determine whether a live herdr/tmux agent pane can be restarted in-place via
// POST /api/sessions/:id/agents/restart. Resumable agents without a bound/row
// session ID remain visible but disabled with an explanatory 1-line hint.
export function resolveLiveRestartPlan(input: ResolveLiveRestartInput): LiveRestartPlan {
  if (input.persistence !== 'herdr' && input.persistence !== 'tmux') {
    return { visible: false }
  }
  if (input.lost || input.reconnecting || input.exited || input.standaloneExited) {
    return { visible: false }
  }
  const pane = (input.pane ?? '').trim()
  if (!pane) return { visible: false }
  const kind = normalizeRevivableKind(input.boundAgent) ?? normalizeRevivableKind(input.rawAgent)
  if (!kind) return { visible: false }
  const sentinel = input.noSessionSentinel ?? ''
  const cleanSession = (v?: string | null): string => {
    const trimmed = (v ?? '').trim()
    if (!trimmed || (sentinel && trimmed === sentinel)) return ''
    return trimmed
  }
  const session = cleanSession(input.boundSession) || cleanSession(input.rowSession)
  if (!session) {
    return {
      visible: true,
      enabled: false,
      kind,
      pane,
      disabledReasonKey: 'agent.restartNoSessionHint',
    }
  }
  return {
    visible: true,
    enabled: true,
    kind,
    pane,
    session,
  }
}
