// Pure formatting and state helpers for the host-reconnecting banner shared by
// the terminal view and the agent conversation view.

export interface ReconnectBannerInput {
  attempt: number
  nextRetryAt: number // unix ms (0 while an attempt is currently in flight)
  nowMs?: number
}

export interface ReconnectBannerModel {
  textKey: 'term.hostReconnecting' | 'term.hostReconnectingNow'
  textParams: { n: number; m?: number }
  secondsLeft: number
  attempt: number
}

export function reconnectSecondsLeft(nextRetryAt: number, nowMs = Date.now()): number {
  if (!Number.isFinite(nextRetryAt) || nextRetryAt <= 0) return 0
  return Math.max(0, Math.ceil((nextRetryAt - nowMs) / 1000))
}

export function reconnectBannerModel(input: ReconnectBannerInput): ReconnectBannerModel {
  const attempt = Math.max(1, Math.floor(input.attempt || 1))
  const secondsLeft = reconnectSecondsLeft(input.nextRetryAt, input.nowMs ?? Date.now())
  if (secondsLeft > 0) {
    return {
      textKey: 'term.hostReconnecting',
      textParams: { n: attempt, m: secondsLeft },
      secondsLeft,
      attempt,
    }
  }
  return {
    textKey: 'term.hostReconnectingNow',
    textParams: { n: attempt },
    secondsLeft: 0,
    attempt,
  }
}

// Concatenate consecutive rejected input pieces (one input stream, often one
// keystroke per message) with no separator, keeping the last `maxChars`
// Unicode characters intact.
export function appendUnsent(prev: string, next: string, maxChars = 512): string {
  const combined = next ? prev + next : prev
  if (combined.length <= maxChars) return combined
  const chars = Array.from(combined)
  if (chars.length <= maxChars) return combined
  return chars.slice(-maxChars).join('')
}
