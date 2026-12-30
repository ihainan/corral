// Pure, zero-runtime-import helpers for M2 HostObserver incremental summary
// deltas (`host_agents_delta`), observed-session filtering/deduplication, and
// local-only Git landed badges. Kept free of React/DOM imports so Node
// transpileModule data: URL tests can exercise every rule directly.

import type { GitLandedInfo, SessionInfo } from '../api'

export interface HostAgentsDeltaMsg {
  t: 'host_agents_delta'
  host: number
  upserts?: SessionInfo[]
  removed?: string[]
  shell_count?: number
}

export function isObservedSession(s: Pick<SessionInfo, 'id' | 'observed'> | null | undefined): boolean {
  if (!s) return false
  return s.observed === true || s.id.startsWith('obs_')
}

// Filters out observed-only sessions so /t Terminal tabs only display real
// attached PTY sessions.
export function filterAttachedTerminalSessions(sessions: readonly SessionInfo[]): SessionInfo[] {
  return sessions.filter((s) => !isObservedSession(s) && s.persistence !== 'acp')
}

function normalizeHerdrName(name?: string): string {
  const n = (name ?? '').trim()
  return !n || n === 'default' ? 'default' : n
}

function observedCoveredByReal(obs: SessionInfo, real: SessionInfo): boolean {
  if (obs.host_id !== real.host_id) return false
  if (obs.persistence !== real.persistence) return false
  if (obs.persistence === 'tmux') {
    const obsSid = obs.tmux_session_id || obs.identity_tuple?.session_id || (obs.meta?.t === 'tmux' ? obs.meta.session_id : '')
    const realSid = real.tmux_session_id || (real.meta?.t === 'tmux' ? real.meta.session_id : '')
    const obsSock = obs.identity_tuple?.socket_path || obs.tmux_socket || ''
    const realSock = (real.meta?.t === 'tmux' ? real.meta.socket_path : '') || real.tmux_socket || ''
    if (obsSid && realSid) {
      if (obsSid !== realSid) return false
      if (obsSock && realSock && obsSock !== realSock) return false
      return true
    }
    return !!obs.mux_session && obs.mux_session === real.mux_session && obsSock === realSock
  }
  if (obs.persistence === 'herdr') {
    return normalizeHerdrName(obs.mux_session) === normalizeHerdrName(real.mux_session)
  }
  return false
}

// Patches the in-memory session list with an incremental `host_agents_delta`
// frame without refetching GET /api/sessions. Real attached sessions are never
// overwritten by observed sessions, and any observed session covered by a real
// attached session on the same host is deduplicated automatically.
export function applyHostAgentsDelta(current: readonly SessionInfo[], msg: HostAgentsDeltaMsg): SessionInfo[] {
  const removed = new Set(msg.removed ?? [])
  const next: SessionInfo[] = []
  const byId = new Map<string, number>()

  for (const s of current) {
    if (removed.has(s.id) && isObservedSession(s)) continue
    byId.set(s.id, next.length)
    next.push(s)
  }

  for (const u of msg.upserts ?? []) {
    if (!u || typeof u.id !== 'string' || !u.id) continue
    const idx = byId.get(u.id)
    if (idx !== undefined) {
      next[idx] = u
    } else {
      byId.set(u.id, next.length)
      next.push(u)
    }
  }

  const reals = next.filter((s) => !isObservedSession(s))
  if (reals.length === 0) return next
  return next.filter((s) => {
    if (!isObservedSession(s)) return true
    return !reals.some((r) => observedCoveredByReal(s, r))
  })
}

// Readable source label for an observed session (e.g. "herdr:default", "tmux:main").
export function observedSourceLabel(
  s: Pick<SessionInfo, 'observed' | 'source_label' | 'persistence' | 'mux_session' | 'identity_tuple'>,
): string {
  if (s.source_label) return s.source_label
  if (s.persistence === 'herdr') {
    return `herdr:${normalizeHerdrName(s.mux_session)}`
  }
  if (s.persistence === 'tmux') {
    const name = (s.mux_session || s.identity_tuple?.session_name || '').trim()
    return name ? `tmux:${name}` : 'tmux'
  }
  if (s.persistence === 'acp') {
    return 'acp'
  }
  return ''
}

export interface GitLandedBadge {
  state: 'dirty' | 'ahead' | 'landed'
  baseBranch: string
  ahead: number
  dirtyCount: number
}

export function formatGitLandedBadge(info?: GitLandedInfo | null): GitLandedBadge | null {
  if (!info || info.state === 'unknown') return null
  if (info.state === 'dirty' || info.state === 'ahead' || info.state === 'landed') {
    return {
      state: info.state,
      baseBranch: info.base_branch || 'main',
      ahead: info.ahead ?? 0,
      dirtyCount: info.dirty_count ?? 0,
    }
  }
  return null
}
