import type { SessionInfo } from '../api'
import { t } from '../i18n'

// Which session of its host a session is, as tabs and lists name it:
// tmux's or herdr's own name; a plain shell is numbered among the host's
// plain shells (of `all`) only when there are several.
export function sessionWhich(s: SessionInfo, all: SessionInfo[]): string {
  if (s.display_name) return s.display_name
  if (s.persistence === 'tmux') return s.mux_session || 'tmux'
  if (s.persistence === 'herdr') return s.mux_session && s.mux_session !== 'default' ? 'herdr ' + s.mux_session : 'herdr'
  // (Numbered as they were opened, not by where their tabs are: a tab moved
  // keeps its name. Opened in one second, by their ids: in some order that stays.)
  const shells = all.filter((x) => x.host_id === s.host_id && x.persistence !== 'tmux' && x.persistence !== 'herdr').sort((a, b) => a.created_at - b.created_at || a.id.localeCompare(b.id))
  return shells.length > 1 ? t('tabs.shellN', { n: shells.indexOf(s) + 1 }) : t('tabs.shell')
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
