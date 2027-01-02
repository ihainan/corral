import type { HerdrSummary, SessionInfo, TmuxSummary } from '../api'
import { readsLog } from './agents'

export interface ChatTarget {
  s: string
  pane: string
}

export interface ReturnTarget {
  path: string
  isAgents: boolean
}

type MuxSummary = HerdrSummary | TmuxSummary

function activeMuxSummary(herdr: HerdrSummary | null | undefined, meta: SessionInfo['meta']): MuxSummary | null {
  if (herdr && !herdr.lost) return herdr
  if (meta && (meta.t === 'herdr' || meta.t === 'tmux') && !meta.lost) return meta
  return null
}

function agentRank(status?: string): number {
  if (status === 'blocked' || status === 'waiting') return 0
  if (status === 'working' || status === 'running' || status === 'busy') return 1
  if (status === 'done') return 2
  return 3
}

/**
 * Find the conversation target for any terminal session (herdr or tmux) that has
 * a recognized chat-capable agent. Prefers the currently focused pane when it
 * runs a supported agent; otherwise picks the highest-priority supported agent
 * in the session's workspaces.
 */
export function findTerminalChatTarget(opts: {
  sessionId: string
  ended: boolean
  herdr?: HerdrSummary | null
  meta?: SessionInfo['meta']
}): ChatTarget | null {
  if (opts.ended || !opts.sessionId) return null
  const sum = activeMuxSummary(opts.herdr, opts.meta)
  if (!sum) return null
  if (sum.focused_pane && readsLog(sum.focused_agent)) {
    return { s: opts.sessionId, pane: sum.focused_pane }
  }
  let best: { pane: string; rank: number } | null = null
  for (const w of sum.workspaces ?? []) {
    for (const a of w.agents ?? []) {
      if (!a.pane_id || !readsLog(a.agent)) continue
      const rank = agentRank(a.status)
      if (!best || rank < best.rank) {
        best = { pane: a.pane_id, rank }
      }
    }
  }
  return best ? { s: opts.sessionId, pane: best.pane } : null
}

export function isSafeAgentsReturnPath(path: string | null | undefined): path is string {
  if (!path) return false
  if (path !== '/agents' && !path.startsWith('/agents?') && path !== '/' && !path.startsWith('/?')) return false
  if (path.includes('//') || path.includes('\\') || /[\x00-\x1f\x7f]/.test(path)) return false
  return true
}

export function buildTerminalUrlFromChat(
  sessionId: string,
  opts: { pane?: string; isHerdr?: boolean; isTmux?: boolean; returnTo?: string },
): string {
  const q = new URLSearchParams()
  if (opts.pane && (opts.isHerdr || opts.isTmux || /^%\d+$/.test(opts.pane))) q.set('pane', opts.pane)
  if (isSafeAgentsReturnPath(opts.returnTo)) q.set('from', opts.returnTo)
  const qs = q.toString()
  return `/t/${encodeURIComponent(sessionId)}` + (qs ? `?${qs}` : '')
}

export function parseTerminalReturnTarget(search: string): ReturnTarget {
  const raw = new URLSearchParams(search).get('from')
  if (isSafeAgentsReturnPath(raw)) {
    return { path: raw, isAgents: true }
  }
  return { path: '/', isAgents: false }
}
