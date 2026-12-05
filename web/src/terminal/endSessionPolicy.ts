import type { SessionInfo } from '../api'
import { sessionWhich } from './sessionName'

// Only persistent multiplexer sessions (tmux / herdr) keep running on the host
// after a Corral tab is closed. Plain SSH sessions already end on tab close.
export function canEndRemoteSession(s: Pick<SessionInfo, 'persistence'> | null | undefined): boolean {
  return s?.persistence === 'tmux' || s?.persistence === 'herdr'
}

// True when a herdr session uses the host account's default herdr server
// (`herdr server stop` stops all workspaces and agents on that account).
export function isDefaultHerdrSession(s: Pick<SessionInfo, 'persistence' | 'mux_session'> | null | undefined): boolean {
  return s?.persistence === 'herdr' && (!s.mux_session || s.mux_session === 'default')
}

export function isNotConnectedEndError(err: unknown): boolean {
  return typeof err === 'object' && err !== null && (err as { code?: unknown }).code === 'not_connected'
}

// Known count of agents running inside a session (deduplicated by pane_id).
// Returns null when Corral does not have live agent metadata (e.g. tmux or lost herdr).
export function knownRunningAgents(s: Pick<SessionInfo, 'meta'>): number | null {
  if ((s.meta?.t !== 'herdr' && s.meta?.t !== 'tmux') || s.meta.lost) return null
  const panes = new Set<string>()
  for (const w of s.meta.workspaces) {
    for (const a of w.agents) {
      if (a.pane_id) panes.add(a.pane_id)
    }
  }
  return panes.size
}

export function endSessionEndpoint(id: string): { method: 'POST'; path: string } {
  return { method: 'POST', path: `/api/sessions/${encodeURIComponent(id)}/end` }
}

export type EndSessionBodyKey =
  | 'tabs.endSessionBodyAgents'
  | 'tabs.endSessionBodyNone'
  | 'tabs.endSessionBodyUnknown'
  | 'tabs.endSessionBodyHerdrDefaultAgents'
  | 'tabs.endSessionBodyHerdrDefaultNone'
  | 'tabs.endSessionBodyHerdrDefaultUnknown'

export interface EndSessionConfirmInfo {
  host: string
  name: string
  kind: 'tmux' | 'herdr'
  isDefaultHerdr: boolean
  agents: number | null
  bodyKey: EndSessionBodyKey
}

export function endSessionConfirmInfo(s: SessionInfo, all: SessionInfo[]): EndSessionConfirmInfo {
  const kind: 'tmux' | 'herdr' = s.persistence === 'tmux' ? 'tmux' : 'herdr'
  const isDefaultHerdr = isDefaultHerdrSession(s)
  const shown = sessionWhich(s, all)
  const mux = isDefaultHerdr ? '' : (s.mux_session ?? '')
  const name = mux && shown !== mux && !shown.includes(mux) ? `${shown} (${mux})` : shown
  const agents = knownRunningAgents(s)
  const bodyKey: EndSessionBodyKey = isDefaultHerdr
    ? agents === null
      ? 'tabs.endSessionBodyHerdrDefaultUnknown'
      : agents > 0
        ? 'tabs.endSessionBodyHerdrDefaultAgents'
        : 'tabs.endSessionBodyHerdrDefaultNone'
    : agents === null
      ? 'tabs.endSessionBodyUnknown'
      : agents > 0
        ? 'tabs.endSessionBodyAgents'
        : 'tabs.endSessionBodyNone'
  return {
    host: s.host_name ?? '',
    name,
    kind,
    isDefaultHerdr,
    agents,
    bodyKey,
  }
}
