import type { Host, HostChoices, OpenChoice } from './api'

export type OpenAttemptResult = 'done' | 'retry-password' | { fatal: string; openSettings?: boolean }

export interface PasswordPromptState {
  kind: 'password'
  host: Host
  accept?: string
  keepCorrald?: boolean
  choice?: OpenChoice
  initialError?: string
  initialFatal?: { message: string; openSettings?: boolean }
}

// Translates the return value of re-dialing after a first-use or changed host
// key confirmation into the next dialog state so auth=ask password rejections,
// auth_not_offered, and auth_interactive_required are never silently dropped.
export function resolveHostKeyConfirmResult(
  result: OpenAttemptResult,
  ctx: {
    host: Host
    accept: string
    keepCorrald?: boolean
    choice?: OpenChoice
    passwordFailedText: string
  },
): PasswordPromptState | null {
  if (result === 'retry-password') {
    return {
      kind: 'password',
      host: ctx.host,
      accept: ctx.accept,
      keepCorrald: ctx.keepCorrald,
      choice: ctx.choice,
      initialError: ctx.passwordFailedText,
    }
  }
  if (typeof result === 'object' && 'fatal' in result) {
    return {
      kind: 'password',
      host: ctx.host,
      accept: ctx.accept,
      keepCorrald: ctx.keepCorrald,
      choice: ctx.choice,
      initialFatal: { message: result.fatal, openSettings: result.openSettings },
    }
  }
  return null
}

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
