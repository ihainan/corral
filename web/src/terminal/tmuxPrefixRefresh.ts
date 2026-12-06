// Pure controller for refreshing a tmux session's effective prefix key on
// shortcut-panel open (always) and terminal focus regain (at most once per 30s).
// On failure or empty response, the previous prefix value is preserved.

export const TMUX_PREFIX_FOCUS_THROTTLE_MS = 30_000

export type TmuxPrefixRefreshReason = 'panel' | 'focus'

export interface TmuxPrefixResponse {
  tmux_prefix?: string
  refreshed?: boolean
}

export interface TmuxPrefixRefresher {
  trigger: (reason: TmuxPrefixRefreshReason) => Promise<boolean>
  dispose: () => void
  lastAt: () => number
}

export function createTmuxPrefixRefresher(opts: {
  fetchPrefix: () => Promise<TmuxPrefixResponse | null | undefined>
  onPrefix: (prefix: string) => void
  now?: () => number
  throttleMs?: number
}): TmuxPrefixRefresher {
  const now = opts.now ?? (() => Date.now())
  const throttleMs = opts.throttleMs ?? TMUX_PREFIX_FOCUS_THROTTLE_MS
  let lastAttemptAt = 0
  let inFlight: Promise<boolean> | null = null
  let disposed = false

  const trigger = (reason: TmuxPrefixRefreshReason): Promise<boolean> => {
    if (disposed) return Promise.resolve(false)
    if (inFlight) return inFlight
    const t = now()
    if (reason === 'focus' && lastAttemptAt > 0 && t - lastAttemptAt < throttleMs) {
      return Promise.resolve(false)
    }
    lastAttemptAt = t
    inFlight = (async () => {
      try {
        const res = await opts.fetchPrefix()
        if (disposed) return false
        const next = typeof res?.tmux_prefix === 'string' ? res.tmux_prefix.trim() : ''
        if (next) {
          opts.onPrefix(next)
          return true
        }
        return false
      } catch {
        // Keep the previously known prefix when refreshing fails.
        return false
      } finally {
        inFlight = null
      }
    })()
    return inFlight
  }

  return {
    trigger,
    dispose: () => {
      disposed = true
    },
    lastAt: () => lastAttemptAt,
  }
}
