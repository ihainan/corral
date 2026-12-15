// Pure, React/DOM-independent retry policy and state machine for initial page
// list / detail GET loads. Reuses bootRetry.ts's error classification and
// Retry-After parsing so transient network / 502 / 503 / 504 / 429 failures
// recover automatically without leaving pages stuck on an error banner.

import {
  BOOT_RETRY_AFTER_MAX_MS,
  BOOT_RETRY_JITTER,
  extractRetryAfterMs,
  isBootAbortError,
  isRetryableBootError,
} from './bootRetry'

export const LOAD_RETRY_SILENT_DELAYS_MS: readonly number[] = [500, 1500, 4000]
export const LOAD_RETRY_MAX_MS = 30_000
export const LOAD_RETRY_JITTER = BOOT_RETRY_JITTER
export const LOAD_RETRY_AFTER_MAX_MS = BOOT_RETRY_AFTER_MAX_MS

export interface LoadRetryTimingOptions {
  silentDelaysMs?: readonly number[]
  maxDelayMs?: number
  jitter?: number
  maxRetryAfterMs?: number
}

export interface LoadRetryDelayOptions extends LoadRetryTimingOptions {
  nowMs?: number
  random?: () => number
}

export interface LoadRetryErrorInfo {
  error: unknown
  /** True when the failure occurred before any content was loaded. */
  initial: boolean
  /** True when automatic backoff retries will continue after this error. */
  retrying: boolean
}

export interface LoadRetryControllerOptions<T> extends LoadRetryTimingOptions {
  load: (signal: AbortSignal) => Promise<T>
  hasData: () => boolean
  isHidden: () => boolean
  getAuthGen?: () => number
  onSuccess: (data: T) => void
  onError: (info: LoadRetryErrorInfo) => void
  onStart?: () => void
  onSettled?: () => void
  now?: () => number
  random?: () => number
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimer?: (id: ReturnType<typeof setTimeout>) => void
}

export interface LoadRetryController {
  trigger: (opts?: { force?: boolean; queueIfInFlight?: boolean }) => void
  retryNow: () => void
  onVisibilityChange: () => void
  onOnline: () => void
  reset: () => void
  cancel: () => void
  isAutoRetrying: () => boolean
  isInFlight: () => boolean
}

export function readGlobalLoadRetryConfig(): LoadRetryTimingOptions | undefined {
  return (globalThis as { __corralLoadRetry?: LoadRetryTimingOptions }).__corralLoadRetry
}

// Computes the delay before retry #attempt (0-based):
// - Honors Retry-After on 429/503 (when > 0), capped at maxRetryAfterMs.
// - Silent retries use silentDelaysMs (default 0.5s, 1.5s, 4s) with jitter.
// - Post-reveal retries double from the last silent step (8s, 16s, 30s...) up to maxDelayMs (30s).
export function computeLoadRetryDelayMs(attempt: number, err?: unknown, opts: LoadRetryDelayOptions = {}): number {
  const nowMs = opts.nowMs ?? Date.now()
  const maxRetryAfterMs = opts.maxRetryAfterMs ?? LOAD_RETRY_AFTER_MAX_MS
  const retryAfterMs = extractRetryAfterMs(err, nowMs, maxRetryAfterMs)
  if (retryAfterMs !== null && retryAfterMs > 0) {
    return retryAfterMs
  }
  const silentDelays = opts.silentDelaysMs ?? LOAD_RETRY_SILENT_DELAYS_MS
  const maxMs = opts.maxDelayMs ?? LOAD_RETRY_MAX_MS
  const jitter = opts.jitter ?? LOAD_RETRY_JITTER
  const random = opts.random ?? Math.random
  const step = Math.max(0, Math.floor(attempt))
  let rawBase: number
  if (step < silentDelays.length) {
    rawBase = silentDelays[step]
  } else {
    const lastSilent = silentDelays.length > 0 ? silentDelays[silentDelays.length - 1] : 500
    const extraStep = step - silentDelays.length + 1
    rawBase = Math.min(lastSilent * Math.pow(2, Math.min(extraStep, 16)), maxMs)
  }
  const r = Math.min(1, Math.max(0, random()))
  const factor = 1 + (r * 2 - 1) * jitter
  return Math.min(maxMs, Math.max(1, Math.round(rawBase * factor)))
}

export function createLoadRetryController<T>(opts: LoadRetryControllerOptions<T>): LoadRetryController {
  const globalCfg = readGlobalLoadRetryConfig()
  const silentDelaysMs = opts.silentDelaysMs ?? globalCfg?.silentDelaysMs ?? LOAD_RETRY_SILENT_DELAYS_MS
  const maxDelayMs = opts.maxDelayMs ?? globalCfg?.maxDelayMs ?? LOAD_RETRY_MAX_MS
  const jitter = opts.jitter ?? globalCfg?.jitter ?? LOAD_RETRY_JITTER
  const maxRetryAfterMs = opts.maxRetryAfterMs ?? globalCfg?.maxRetryAfterMs ?? LOAD_RETRY_AFTER_MAX_MS
  const now = opts.now ?? Date.now
  const random = opts.random ?? Math.random
  const setTimer = opts.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((id) => clearTimeout(id))

  let disposed = false
  let inFlight = false
  let queued = false
  let seq = 0
  let attempt = 0
  let autoRetrying = false
  let errorRevealed = false
  let startGen = opts.getAuthGen ? opts.getAuthGen() : 0
  let retryTimer: ReturnType<typeof setTimeout> | null = null
  let activeCtl: AbortController | null = null

  const authChanged = () => opts.getAuthGen !== undefined && opts.getAuthGen() !== startGen

  const clearRetryTimer = () => {
    if (retryTimer !== null) {
      clearTimer(retryTimer)
      retryTimer = null
    }
  }

  const abortActive = () => {
    if (activeCtl) {
      const ctl = activeCtl
      activeCtl = null
      ctl.abort()
    }
    inFlight = false
  }

  const cancel = () => {
    if (disposed) return
    disposed = true
    autoRetrying = false
    queued = false
    seq++
    clearRetryTimer()
    abortActive()
  }

  const runAttempt = () => {
    if (disposed || inFlight) return
    if (authChanged()) {
      cancel()
      return
    }
    clearRetryTimer()
    inFlight = true
    const mySeq = ++seq
    const ctl = new AbortController()
    activeCtl = ctl
    opts.onStart?.()
    opts.load(ctl.signal).then(
      (data) => {
        if (disposed || mySeq !== seq) return
        if (authChanged()) {
          cancel()
          return
        }
        inFlight = false
        activeCtl = null
        autoRetrying = false
        attempt = 0
        errorRevealed = false
        clearRetryTimer()
        opts.onSuccess(data)
        opts.onSettled?.()
        if (queued && !disposed) {
          queued = false
          runAttempt()
        }
      },
      (err) => {
        if (disposed || mySeq !== seq) return
        if (authChanged()) {
          cancel()
          return
        }
        inFlight = false
        activeCtl = null
        if (isBootAbortError(err)) return
        queued = false
        if (opts.hasData()) {
          // Already have content: preserve existing content and report refresh error immediately.
          autoRetrying = false
          attempt = 0
          errorRevealed = false
          clearRetryTimer()
          opts.onError({ error: err, initial: false, retrying: false })
          opts.onSettled?.()
          return
        }
        if (!isRetryableBootError(err)) {
          // 401/403/404/400/500 etc.: surface immediately and never auto-retry.
          autoRetrying = false
          clearRetryTimer()
          errorRevealed = true
          opts.onError({ error: err, initial: true, retrying: false })
          opts.onSettled?.()
          return
        }
        autoRetrying = true
        const delay = computeLoadRetryDelayMs(attempt, err, {
          nowMs: now(),
          random,
          silentDelaysMs,
          maxDelayMs,
          jitter,
          maxRetryAfterMs,
        })
        const shouldReveal = errorRevealed || attempt >= silentDelaysMs.length
        attempt++
        if (shouldReveal) {
          errorRevealed = true
          opts.onError({ error: err, initial: true, retrying: true })
        }
        opts.onSettled?.()
        if (!disposed && !opts.isHidden() && !opts.hasData()) {
          retryTimer = setTimer(() => {
            retryTimer = null
            if (!disposed && !opts.isHidden() && !opts.hasData()) {
              runAttempt()
            }
          }, delay)
        }
      },
    )
  }

  return {
    trigger(triggerOpts) {
      if (disposed) return
      if (authChanged()) {
        cancel()
        return
      }
      // Do not let periodic polls cut short an active initial backoff schedule.
      if (!opts.hasData() && autoRetrying && !triggerOpts?.force) return
      if (inFlight) {
        if (triggerOpts?.queueIfInFlight) queued = true
        return
      }
      clearRetryTimer()
      runAttempt()
    },
    retryNow() {
      if (disposed || inFlight) return
      if (authChanged()) {
        cancel()
        return
      }
      clearRetryTimer()
      if (!opts.hasData() && errorRevealed) {
        // Keep the error visible if this manual retry also fails, while restarting post-reveal backoff.
        attempt = silentDelaysMs.length
      }
      runAttempt()
    },
    onVisibilityChange() {
      if (disposed) return
      if (authChanged()) {
        cancel()
        return
      }
      if (opts.isHidden()) {
        clearRetryTimer()
        return
      }
      if (autoRetrying && !inFlight && !opts.hasData()) {
        clearRetryTimer()
        runAttempt()
      }
    },
    onOnline() {
      if (disposed || opts.isHidden()) return
      if (authChanged()) {
        cancel()
        return
      }
      if (autoRetrying && !inFlight && !opts.hasData()) {
        clearRetryTimer()
        runAttempt()
      }
    },
    reset() {
      if (disposed) return
      seq++
      queued = false
      attempt = 0
      autoRetrying = false
      errorRevealed = false
      if (opts.getAuthGen) startGen = opts.getAuthGen()
      clearRetryTimer()
      abortActive()
    },
    cancel,
    isAutoRetrying: () => autoRetrying,
    isInFlight: () => inFlight,
  }
}

export function bindLoadRetryBrowserEvents(
  ctl: LoadRetryController,
  onAuthChange?: (fn: () => void) => () => void,
): () => void {
  const onVis = () => ctl.onVisibilityChange()
  const onOnline = () => ctl.onOnline()
  const offAuth = onAuthChange ? onAuthChange(() => ctl.cancel()) : undefined
  if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVis)
  if (typeof window !== 'undefined') window.addEventListener('online', onOnline)
  return () => {
    ctl.cancel()
    offAuth?.()
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVis)
    if (typeof window !== 'undefined') window.removeEventListener('online', onOnline)
  }
}
