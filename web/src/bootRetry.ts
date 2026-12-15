// Pure, React/DOM-independent retry policy and state machine for startup
// GET /api/bootstrap requests. Reuses ApiError's status & code classification
// (from web/src/api.ts) without importing DOM or React globals so Node test
// scripts can exercise every timing and state transition directly.

export const BOOT_TIMEOUT_MS = 20_000
export const BOOT_ERROR_REVEAL_MS = 3_000
export const BOOT_STALE_INFLIGHT_MS = 3_000
export const BOOT_RETRY_BASE_MS = 500
export const BOOT_RETRY_MAX_MS = 12_000
export const BOOT_RETRY_JITTER = 0.15
export const BOOT_RETRY_AFTER_MAX_MS = 60_000

export interface BootErrorLike {
  status: number
  code: string
  retryAfter?: string
  extra?: Record<string, unknown>
}

export interface BootErrorState {
  retrying: boolean
  error: unknown
}

export interface BootRetryDelayOptions {
  nowMs?: number
  random?: () => number
  baseMs?: number
  maxMs?: number
  jitter?: number
  maxRetryAfterMs?: number
}

function isBootErrorLike(err: unknown): err is BootErrorLike {
  return (
    typeof err === 'object' &&
    err !== null &&
    typeof (err as BootErrorLike).status === 'number' &&
    typeof (err as BootErrorLike).code === 'string'
  )
}

export function isBootAbortError(err: unknown): boolean {
  return isBootErrorLike(err) && err.status === 0 && err.code === 'aborted'
}

export function isBootUnauthorizedError(err: unknown): boolean {
  return isBootErrorLike(err) && err.status === 401
}

// Reuses ApiError's existing classification:
// - status 0 + code 'network': network error or timeoutMs abort in api()
// - status 502/503/504: gateway/proxy transient errors
// - status 429: rate limit (obeys Retry-After with cap)
// Other 4xx (including 401) and 500/other 5xx are not auto-retried.
export function isRetryableBootError(err: unknown): boolean {
  if (!isBootErrorLike(err)) return false
  if (err.status === 0) return err.code === 'network'
  return err.status === 429 || err.status === 502 || err.status === 503 || err.status === 504
}

// Parses an HTTP Retry-After header (delta-seconds or HTTP-date) into ms,
// clamped to [0, maxMs]. Returns null when absent or invalid.
export function parseRetryAfterMs(
  header: string | null | undefined,
  nowMs: number = Date.now(),
  maxMs: number = BOOT_RETRY_AFTER_MAX_MS,
): number | null {
  if (typeof header !== 'string') return null
  const trimmed = header.trim()
  if (!trimmed) return null
  if (/^\d+$/.test(trimmed)) {
    const secs = Number(trimmed)
    if (!Number.isFinite(secs)) return null
    return Math.min(secs * 1000, maxMs)
  }
  if (/^[+-]?\d/.test(trimmed)) return null
  const dateMs = Date.parse(trimmed)
  if (!Number.isFinite(dateMs)) return null
  return Math.min(Math.max(0, dateMs - nowMs), maxMs)
}

export function extractRetryAfterMs(err: unknown, nowMs: number, maxMs: number): number | null {
  if (!isBootErrorLike(err)) return null
  if (err.status !== 429 && err.status !== 503) return null
  const fromHeader = parseRetryAfterMs(err.retryAfter, nowMs, maxMs)
  if (fromHeader !== null) return fromHeader
  const rawExtra = err.extra?.retry_after
  if (typeof rawExtra === 'number' && Number.isFinite(rawExtra) && rawExtra >= 0) {
    return Math.min(Math.round(rawExtra * 1000), maxMs)
  }
  if (typeof rawExtra === 'string') {
    return parseRetryAfterMs(rawExtra, nowMs, maxMs)
  }
  return null
}

// Computes the delay before retry #attempt (0-based):
// - Honors Retry-After on 429/503 (when > 0), capped at maxRetryAfterMs.
// - Otherwise grows exponentially (0.5s, 1s, 2s, 4s, 8s, capped at 12s) with
//   symmetric random jitter (+/-15%, keeping capped retries inside 10-15s).
export function computeBootRetryDelayMs(attempt: number, err?: unknown, opts: BootRetryDelayOptions = {}): number {
  const nowMs = opts.nowMs ?? Date.now()
  const maxRetryAfterMs = opts.maxRetryAfterMs ?? BOOT_RETRY_AFTER_MAX_MS
  const retryAfterMs = extractRetryAfterMs(err, nowMs, maxRetryAfterMs)
  if (retryAfterMs !== null && retryAfterMs > 0) {
    return retryAfterMs
  }
  const baseMs = opts.baseMs ?? BOOT_RETRY_BASE_MS
  const maxMs = opts.maxMs ?? BOOT_RETRY_MAX_MS
  const jitter = opts.jitter ?? BOOT_RETRY_JITTER
  const random = opts.random ?? Math.random
  const step = Math.max(0, Math.floor(attempt))
  const rawBase = Math.min(baseMs * Math.pow(2, Math.min(step, 16)), maxMs)
  const r = Math.min(1, Math.max(0, random()))
  const factor = 1 + (r * 2 - 1) * jitter
  return Math.max(1, Math.round(rawBase * factor))
}

export interface BootRetryRunnerOptions<T> {
  fetchBootstrap: (signal: AbortSignal) => Promise<T>
  isHidden: () => boolean
  onSuccess: (data: T) => void
  onErrorStateChange: (state: BootErrorState | null) => void
  onUnauthorized?: (err: unknown) => void
  onFailure?: (err: unknown) => void
  onAbortStale?: () => void
  revealErrorMs?: number
  staleInFlightMs?: number
  baseMs?: number
  maxMs?: number
  jitter?: number
  maxRetryAfterMs?: number
  now?: () => number
  random?: () => number
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimer?: (id: ReturnType<typeof setTimeout>) => void
}

export interface BootRetryRunner {
  start: () => void
  retryNow: () => void
  onVisibilityChange: () => void
  onOnline: () => void
  onPageShow: (persisted: boolean) => void
  cancel: () => void
}

export function createBootRetryRunner<T>(opts: BootRetryRunnerOptions<T>): BootRetryRunner {
  const revealErrorMs = opts.revealErrorMs ?? BOOT_ERROR_REVEAL_MS
  const staleInFlightMs = opts.staleInFlightMs ?? BOOT_STALE_INFLIGHT_MS
  const now = opts.now ?? Date.now
  const random = opts.random ?? Math.random
  const setTimer = opts.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((id) => clearTimeout(id))

  let disposed = false
  let done = false
  let inFlight = false
  let seq = 0
  let attempt = 0
  let autoRetrying = false
  let startedAt = 0
  let attemptStartedAt = 0
  let lastErrorState: BootErrorState | null = null
  let retryTimer: ReturnType<typeof setTimeout> | null = null
  let revealTimer: ReturnType<typeof setTimeout> | null = null
  let activeCtl: AbortController | null = null

  const clearRetryTimer = () => {
    if (retryTimer !== null) {
      clearTimer(retryTimer)
      retryTimer = null
    }
  }

  const clearRevealTimer = () => {
    if (revealTimer !== null) {
      clearTimer(revealTimer)
      revealTimer = null
    }
  }

  const emitError = (next: BootErrorState | null) => {
    if (next === null) {
      if (lastErrorState !== null) {
        lastErrorState = null
        opts.onErrorStateChange(null)
      }
      return
    }
    // Keep the status notice stable across consecutive retries so polite
    // screen-reader live regions do not re-announce on every attempt.
    if (next.retrying && lastErrorState?.retrying) return
    lastErrorState = next
    opts.onErrorStateChange(next)
  }

  const runAttempt = () => {
    if (disposed || done || inFlight) return
    clearRetryTimer()
    inFlight = true
    attemptStartedAt = now()
    const mySeq = ++seq
    const ctl = new AbortController()
    activeCtl = ctl
    opts.fetchBootstrap(ctl.signal).then(
      (data) => {
        if (disposed || done || mySeq !== seq) return
        inFlight = false
        activeCtl = null
        done = true
        autoRetrying = false
        clearRetryTimer()
        clearRevealTimer()
        emitError(null)
        opts.onSuccess(data)
      },
      (err) => {
        if (disposed || done || mySeq !== seq) return
        inFlight = false
        activeCtl = null
        if (isBootAbortError(err)) return
        if (isBootUnauthorizedError(err)) {
          done = true
          autoRetrying = false
          clearRetryTimer()
          clearRevealTimer()
          emitError(null)
          opts.onUnauthorized?.(err)
          return
        }
        opts.onFailure?.(err)
        if (!isRetryableBootError(err)) {
          autoRetrying = false
          clearRetryTimer()
          clearRevealTimer()
          emitError({ retrying: false, error: err })
          return
        }
        autoRetrying = true
        const elapsed = now() - startedAt
        if (elapsed >= revealErrorMs || lastErrorState !== null) {
          clearRevealTimer()
          emitError({ retrying: true, error: err })
        } else if (revealTimer === null) {
          const wait = Math.max(0, revealErrorMs - elapsed)
          revealTimer = setTimer(() => {
            revealTimer = null
            if (!disposed && !done && autoRetrying) {
              emitError({ retrying: true, error: err })
            }
          }, wait)
        }
        const delay = computeBootRetryDelayMs(attempt, err, {
          nowMs: now(),
          random,
          baseMs: opts.baseMs,
          maxMs: opts.maxMs,
          jitter: opts.jitter,
          maxRetryAfterMs: opts.maxRetryAfterMs,
        })
        attempt++
        if (!opts.isHidden()) {
          retryTimer = setTimer(() => {
            retryTimer = null
            if (!disposed && !done && !opts.isHidden()) {
              runAttempt()
            }
          }, delay)
        }
      },
    )
  }

  const triggerImmediate = (manual: boolean) => {
    if (disposed || done) return
    if (!manual && opts.isHidden()) return
    if (inFlight) {
      if (now() - attemptStartedAt < staleInFlightMs) return
      // Request has been hanging past staleInFlightMs: abort it without
      // counting it as a failure and immediately issue a fresh attempt.
      seq++
      const oldCtl = activeCtl
      activeCtl = null
      inFlight = false
      opts.onAbortStale?.()
      oldCtl?.abort()
      attempt = 0
      runAttempt()
      return
    }
    if (!manual && !autoRetrying) return
    attempt = 0
    runAttempt()
  }

  return {
    start() {
      if (disposed || done || seq > 0) return
      startedAt = now()
      runAttempt()
    },
    retryNow() {
      triggerImmediate(true)
    },
    onVisibilityChange() {
      if (disposed || done) return
      if (opts.isHidden()) {
        clearRetryTimer()
        return
      }
      triggerImmediate(false)
    },
    onOnline() {
      if (disposed || done || opts.isHidden()) return
      triggerImmediate(false)
    },
    onPageShow(persisted: boolean) {
      if (!persisted || disposed || done || opts.isHidden()) return
      triggerImmediate(false)
    },
    cancel() {
      if (disposed) return
      disposed = true
      autoRetrying = false
      clearRetryTimer()
      clearRevealTimer()
      if (activeCtl) {
        activeCtl.abort()
        activeCtl = null
      }
      inFlight = false
    },
  }
}
