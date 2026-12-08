import type { Host, HostChoices } from './api'

export interface SessionListChangedResolution {
  refreshed: boolean
  found: HostChoices
  bannerError: string
}

// Handles 409 session_list_changed from POST /api/sessions.
// When the server omits a refreshed `choose` snapshot, we NEVER auto-retry
// POST /api/sessions with open=null (which could silently open a plain shell
// without confirmation). Instead, we keep/re-open the session picker with stale
// session entries cleared so the user explicitly chooses what to open next.
export function resolveSessionListChanged(
  extra: Record<string, unknown>,
  host: Pick<Host, 'capabilities' | 'corrald_running' | 'experience_level'>,
  prevFound: HostChoices | undefined,
  humanError: string,
  repickError: string,
): SessionListChangedResolution {
  if (extra.choose && typeof extra.choose === 'object') {
    return {
      refreshed: true,
      found: {
        choose: extra.choose as HostChoices['choose'],
        running: Array.isArray(extra.running) ? (extra.running as HostChoices['running']) : [],
        pending: typeof extra.pending === 'string' ? extra.pending : '',
      },
      bannerError: humanError,
    }
  }

  const prevChoose = prevFound?.choose
  const capTmux = host.capabilities?.tmux
  const capHerdr = host.capabilities?.herdr
  const tmux = prevChoose ? prevChoose.tmux : capTmux === 'installed'
  const herdr = prevChoose ? prevChoose.herdr : capHerdr === 'installed'
  const unknown = prevChoose
    ? Boolean(prevChoose.unknown || (!prevChoose.tmux && !prevChoose.herdr))
    : !tmux && !herdr

  return {
    refreshed: false,
    found: {
      choose: {
        tmux,
        tmux_socket: prevChoose?.tmux_socket,
        tmux_sessions: [],
        herdr,
        herdr_sessions: [],
        unknown,
        corrald_running: prevChoose?.corrald_running ?? host.corrald_running,
        experience_level: prevChoose?.experience_level ?? host.experience_level,
      },
      running: prevFound?.running ?? [],
      pending: '',
    },
    bannerError: repickError || humanError,
  }
}
