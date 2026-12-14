import type { SessionInfo } from '../api'
import { t } from '../i18n'

export type MuxKind = 'herdr' | 'tmux'

export type SessionLabelInput = Pick<SessionInfo, 'host_name' | 'persistence' | 'mux_session' | 'display_name'> & {
  title?: string
}

export interface SessionOptionParts {
  mux?: MuxKind
  host: string
  name: string
  fullText: string
}

// Which multiplexer runs the session, if any.
export function sessionMuxKind(s: Pick<SessionInfo, 'persistence'> | null | undefined): MuxKind | undefined {
  if (s?.persistence === 'herdr' || s?.persistence === 'tmux') return s.persistence
  return undefined
}

// The session's own name without host or multiplexer prefix: Corral display
// alias if set, else the remote mux session name (localized for herdr's
// default/numbered sessions only; tmux always keeps its real remote name),
// else the plain-shell fallback.
export function sessionShortName(s: Pick<SessionInfo, 'persistence' | 'mux_session' | 'display_name'>): string {
  if (s.display_name) return s.display_name
  const raw = (s.mux_session ?? '').trim()
  if (s.persistence === 'herdr') {
    if (!raw || raw === 'default') return t('newAgent.sessionDefault')
    return /^\d+$/.test(raw) ? t('newAgent.sessionNumbered', { n: raw }) : raw
  }
  if (s.persistence === 'tmux') {
    return raw
  }
  return t('tabs.shell')
}

// Structured parts + plain-text label for session pickers, group headers, and
// tooltips. Always retains the multiplexer type ("herdr" / "tmux") even when
// the session has a custom display_name.
export function sessionOptionParts(
  s: SessionLabelInput,
  opts?: { hostOnly?: boolean },
): SessionOptionParts {
  const mux = sessionMuxKind(s)
  const host = s.host_name
  const name = opts?.hostOnly ? '' : sessionShortName(s)
  const fullText = [host, name, mux].filter(Boolean).join(' · ')
  return { mux, host, name, fullText }
}

export function sessionOptionLabel(s: SessionLabelInput, opts?: { hostOnly?: boolean }): string {
  return sessionOptionParts(s, opts).fullText
}

// Canonical grouping identity for a session (independent of display_name or
// localized label formatting, so distinct sessions that format to identical
// display text never merge into one sidebar group).
export function sessionGroupKey(
  s: Pick<SessionInfo, 'id' | 'host_id' | 'persistence' | 'mux_session' | 'tmux_session_id' | 'tmux_socket' | 'meta'>,
): string {
  if (s.persistence === 'tmux') {
    const meta = s.meta?.t === 'tmux' ? s.meta : undefined
    const sid = s.tmux_session_id || meta?.session_id || ''
    const spid = meta?.server_pid ?? ''
    const sock = meta?.socket_path || s.tmux_socket || ''
    const srv = sock && spid ? `${sock}#${spid}` : spid || sock
    if (sid) return `${s.host_id}|tmux|${srv}|${sid}`
    return `${s.host_id}|tmux|${srv}|name:${s.mux_session ?? ''}`
  }
  if (s.persistence === 'herdr') {
    const name = !s.mux_session || s.mux_session === 'default' ? '' : s.mux_session
    return `${s.host_id}|herdr|${name}`
  }
  return `${s.host_id}|shell|${s.id}`
}

// Own name (without trailing mux type) for a running session entry in
// HostChoices (OpenPicker). Reuses sessionShortName so herdr default/numbered
// sessions match Hosts and dropdowns while tmux keeps its real remote name.
export function runningChoiceName(r: {
  kind: 'shell' | 'tmux' | 'herdr'
  name: string
  display_name?: string
}): string {
  if (r.kind === 'shell') return r.display_name || t('picker.shell')
  return sessionShortName({ persistence: r.kind, mux_session: r.name, display_name: r.display_name })
}

// Plain-text label for a running session entry in HostChoices (OpenPicker),
// always keeping the multiplexer type visible even when display_name is set.
export function runningChoiceLabel(r: {
  kind: 'shell' | 'tmux' | 'herdr'
  name: string
  display_name?: string
}): string {
  const name = runningChoiceName(r)
  if (r.kind === 'shell') return name
  return name ? `${name} · ${r.kind}` : r.kind
}

// Which session of its host a session is, as tabs and lists name it:
// reuses sessionShortName for herdr/tmux (so display_name, default/numbered
// herdr labels, and verbatim tmux names are consistent everywhere); a plain
// shell is numbered among the host's plain shells (of `all`) only when there
// are several.
export function sessionWhich(s: SessionInfo, all: SessionInfo[]): string {
  if (s.persistence === 'herdr') return sessionShortName(s)
  if (s.persistence === 'tmux') return sessionShortName(s) || 'tmux'
  if (s.display_name) return s.display_name
  // (Numbered as they were opened, not by where their tabs are: a tab moved
  // keeps its name. Opened in one second, by their ids: in some order that stays.)
  const shells = all.filter((x) => x.host_id === s.host_id && x.persistence !== 'tmux' && x.persistence !== 'herdr').sort((a, b) => a.created_at - b.created_at || a.id.localeCompare(b.id))
  return shells.length > 1 ? t('tabs.shellN', { n: shells.indexOf(s) + 1 }) : t('tabs.shell')
}

// Pre-muxicon legacy session label ("herdr" / "herdr <name>") kept solely for
// migrating previously persisted sidebar group fold IDs.
export function legacySessionWhich(s: SessionInfo, all: SessionInfo[]): string {
  if (s.display_name) return s.display_name
  if (s.persistence === 'tmux') return s.mux_session || 'tmux'
  if (s.persistence === 'herdr') return s.mux_session && s.mux_session !== 'default' ? 'herdr ' + s.mux_session : 'herdr'
  return sessionWhich(s, all)
}

// One agent of one herdr or tmux session on a host, whichever of the gateway's
// sessions (tabs) shows it. For tmux, keyed by server identity (socket_path +
// server_pid) + immutable session_id + pane_id so external session/window
// renames keep tabs, pins and drafts stable while tmux server restarts that
// reuse $N/%N never collide with stale UI state.
export function agentKey(s: SessionInfo, pane: string): string {
  if (s.persistence === 'tmux') {
    const meta = s.meta?.t === 'tmux' ? s.meta : undefined
    const sid = meta?.session_id ?? ''
    const spid = meta?.server_pid ?? ''
    const sock = meta?.socket_path ?? ''
    const srv = sock && spid ? `${sock}#${spid}` : spid || sock
    if (sid) return `${s.host_id}|tmux|${srv}|${sid}|${pane}`
    return `${s.host_id}|tmux|${srv}|name:${s.mux_session ?? ''}|${pane}`
  }
  const name = !s.mux_session || s.mux_session === 'default' ? '' : s.mux_session
  return `${s.host_id}|${name}|${pane}`
}
