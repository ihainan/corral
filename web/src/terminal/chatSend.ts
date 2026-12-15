import type { SessionInfo } from '../api'
import { setChromeColor } from '../prefs'

// A tmux session's agent, whichever of the gateway's sessions shows it.
// Scoped by tmux server identity (socket_path / tmux_socket + server_pid) when
// known so two tmux servers with the same session name on one host never collide.
export const tmuxKey = (s: SessionInfo) => {
  const meta = s.meta?.t === 'tmux' ? s.meta : undefined
  const spid = meta?.server_pid ?? ''
  const sock = meta?.socket_path || s.tmux_socket || ''
  const srv = sock && spid ? `${sock}#${spid}` : spid || sock
  return srv ? `${s.host_id}|tmux|${srv}|${s.mux_session ?? ''}` : `${s.host_id}|tmux|${s.mux_session ?? ''}`
}

// The terminal's look on the whole page (no page scroll, toasts under the
// bar) while any page that holds it is mounted. When the last holder leaves,
// clear both `term-dark`/`term-mode` and any terminal chrome-colour override.
let held = 0
export function holdTermMode(): () => void {
  held++
  document.documentElement.classList.add('term-mode')
  let released = false
  return () => {
    if (released) return
    released = true
    held = Math.max(0, held - 1)
    if (held > 0) return
    document.documentElement.classList.remove('term-dark', 'term-mode')
    setChromeColor(null)
  }
}
