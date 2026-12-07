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

export type SessionCloseActionKey = 'term.disconnect' | 'term.closeSession'
export type SessionCloseTitleKey = 'term.disconnectNamed' | 'hosts.closeSessionOf'
export type SessionCloseBodyKey =
  | 'term.disconnectConfirmTmux'
  | 'term.disconnectConfirmHerdr'
  | 'term.closePlainConfirm'

export interface SessionClosePolicy {
  disconnectOnly: boolean
  danger: boolean
  actionKey: SessionCloseActionKey
  titleKey: SessionCloseTitleKey
  bodyKey: SessionCloseBodyKey
}

// Single source of truth for closing/disconnecting a gateway session across
// Hosts, TerminalTabs, and Terminal menus:
// - tmux / herdr: only disconnects Corral (programs keep running on the host),
//   never styled as a red destructive action.
// - plain SSH: actually ends the terminal and its programs, stays destructive.
export function sessionClosePolicy(
  s: Pick<SessionInfo, 'persistence'> | null | undefined,
): SessionClosePolicy {
  if (s?.persistence === 'tmux') {
    return {
      disconnectOnly: true,
      danger: false,
      actionKey: 'term.disconnect',
      titleKey: 'term.disconnectNamed',
      bodyKey: 'term.disconnectConfirmTmux',
    }
  }
  if (s?.persistence === 'herdr') {
    return {
      disconnectOnly: true,
      danger: false,
      actionKey: 'term.disconnect',
      titleKey: 'term.disconnectNamed',
      bodyKey: 'term.disconnectConfirmHerdr',
    }
  }
  return {
    disconnectOnly: false,
    danger: true,
    actionKey: 'term.closeSession',
    titleKey: 'hosts.closeSessionOf',
    bodyKey: 'term.closePlainConfirm',
  }
}

export interface EndRemoteSessionKeys {
  menuKey: 'tabs.menu.endTmux' | 'tabs.menu.stopHerdr'
  titleKey: 'tabs.endTmuxTitle' | 'tabs.stopHerdrTitle'
  confirmKey: 'tabs.menu.endTmux' | 'tabs.menu.stopHerdr'
  doneKey: 'tabs.endedTmux' | 'tabs.stoppedHerdr'
  dispatchedKey: 'tabs.endDispatchedTmux' | 'tabs.stopDispatchedHerdr'
}

export function endRemoteSessionKeys(
  persistence: SessionInfo['persistence'] | 'tmux' | 'herdr',
): EndRemoteSessionKeys {
  if (persistence === 'tmux') {
    return {
      menuKey: 'tabs.menu.endTmux',
      titleKey: 'tabs.endTmuxTitle',
      confirmKey: 'tabs.menu.endTmux',
      doneKey: 'tabs.endedTmux',
      dispatchedKey: 'tabs.endDispatchedTmux',
    }
  }
  return {
    menuKey: 'tabs.menu.stopHerdr',
    titleKey: 'tabs.stopHerdrTitle',
    confirmKey: 'tabs.menu.stopHerdr',
    doneKey: 'tabs.stoppedHerdr',
    dispatchedKey: 'tabs.stopDispatchedHerdr',
  }
}

export type AdminEndToastKey =
  | 'admin.sessions.endDone'
  | 'admin.sessions.endDispatched'
  | 'admin.sessions.endLocalClosed'
  | 'admin.sessions.endLocalClosedTmux'
  | 'admin.sessions.endLocalClosedHerdr'

export function adminEndSessionToastKey(status?: string, persistence?: string): AdminEndToastKey {
  if (status === 'dispatched') return 'admin.sessions.endDispatched'
  if (status === 'local_closed') {
    if (persistence === 'tmux') return 'admin.sessions.endLocalClosedTmux'
    if (persistence === 'herdr') return 'admin.sessions.endLocalClosedHerdr'
    return 'admin.sessions.endLocalClosed'
  }
  return 'admin.sessions.endDone'
}

export function endSessionEndpoint(id: string): { method: 'POST'; path: string } {
  return { method: 'POST', path: `/api/sessions/${encodeURIComponent(id)}/end` }
}

export type EndSessionBodyKey =
  | 'tabs.endSessionBodyAgentsOne'
  | 'tabs.endSessionBodyAgents'
  | 'tabs.endSessionBodyNone'
  | 'tabs.endSessionBodyUnknown'
  | 'tabs.endSessionBodyHerdrDefaultAgentsOne'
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
      : agents === 1
        ? 'tabs.endSessionBodyHerdrDefaultAgentsOne'
        : agents > 0
          ? 'tabs.endSessionBodyHerdrDefaultAgents'
          : 'tabs.endSessionBodyHerdrDefaultNone'
    : agents === null
      ? 'tabs.endSessionBodyUnknown'
      : agents === 1
        ? 'tabs.endSessionBodyAgentsOne'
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
