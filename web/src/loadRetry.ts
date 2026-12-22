// Pure, React/DOM-independent retry policy and state machine for initial page
// list / detail GET loads. Reuses bootRetry.ts's error classification and
// Retry-After parsing so transient network / 502 / 503 / 504 / 429 failures
// recover automatically without leaving pages stuck on an error banner.

import {
  BOOT_RETRY_AFTER_MAX_MS,
  BOOT_RETRY_JITTER,
  extractRetryAfterMs,
  isBootAbortError,
  isBootUnauthorizedError,
  isRetryableBootError,
} from './bootRetry'

export { isRetryableBootError }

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
  /** Retry existing-data refresh failures after 30s (default true; false for caller-polled streams or one-shot reloads). */
  selfRetry?: boolean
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

export type LoadTriggerSource = 'poll' | 'push' | 'resume' | 'manual'

export interface LoadRetryController {
  trigger: (opts?: { force?: boolean; queueIfInFlight?: boolean; source?: LoadTriggerSource }) => void
  retryNow: () => void
  /** Invalidate any in-flight request (aborting and ignoring its result) and immediately fetch fresh data without clearing existing content. */
  reload: () => void
  onVisibilityChange: () => void
  onOnline: () => void
  markLoaded: () => void
  reset: () => void
  cancel: () => void
  nextPollDelay: (baseMs: number) => number
  isAutoRetrying: () => boolean
  isFatalStopped: () => boolean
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
  const step = Number.isFinite(attempt) ? Math.max(0, Math.floor(attempt)) : Infinity
  let rawBase: number
  if (!Number.isFinite(step)) {
    rawBase = maxMs
  } else if (step < silentDelays.length) {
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

export function isLoadRetryNoRetryStatus(err: unknown): boolean {
  if (isBootUnauthorizedError(err)) return true
  if (typeof err !== 'object' || err === null) return false
  const st = (err as { status?: unknown }).status
  return st === 403 || st === 404
}

export function createLoadRetryController<T>(opts: LoadRetryControllerOptions<T>): LoadRetryController {
  const globalCfg = readGlobalLoadRetryConfig()
  const silentDelaysMs = opts.silentDelaysMs ?? globalCfg?.silentDelaysMs ?? LOAD_RETRY_SILENT_DELAYS_MS
  const maxDelayMs = opts.maxDelayMs ?? globalCfg?.maxDelayMs ?? LOAD_RETRY_MAX_MS
  const jitter = opts.jitter ?? globalCfg?.jitter ?? LOAD_RETRY_JITTER
  const maxRetryAfterMs = opts.maxRetryAfterMs ?? globalCfg?.maxRetryAfterMs ?? LOAD_RETRY_AFTER_MAX_MS
  const selfRetry = opts.selfRetry ?? true
  const now = opts.now ?? Date.now
  const random = opts.random ?? Math.random
  const setTimer = opts.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = opts.clearTimer ?? ((id) => clearTimeout(id))

  let disposed = false
  let inFlight = false
  let queued = false
  let queuedForce = false
  let seq = 0
  let attempt = 0
  let autoRetrying = false
  let refreshRetrying = false
  let errorRevealed = false
  let fatalStopped = false // true on 401/403/404 (no auto-retry)
  let failStreak = 0
  let pollUntil = 0
  let pushUntil = 0
  let pollWaitMs = 0
  let pushWaitMs = 0
  let retryAfterUntil = 0
  let retryAfterWaitMs = 0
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

  const clearFailureState = () => {
    fatalStopped = false
    failStreak = 0
    pollUntil = 0
    pushUntil = 0
    pollWaitMs = 0
    pushWaitMs = 0
    retryAfterUntil = 0
    retryAfterWaitMs = 0
  }

  // Bound backoff deadlines so a backward wall-clock jump (e.g. NTP step)
  // never stretches a wait beyond the original delay that was asked for.
  const clampBackoff = (t: number) => {
    if (pollUntil > 0 && pollUntil - t > pollWaitMs) pollUntil = t + pollWaitMs
    if (pushUntil > 0 && pushUntil - t > pushWaitMs) pushUntil = t + pushWaitMs
    if (retryAfterUntil > 0 && retryAfterUntil - t > retryAfterWaitMs) retryAfterUntil = t + retryAfterWaitMs
  }

  const cancel = () => {
    if (disposed) return
    disposed = true
    autoRetrying = false
    refreshRetrying = false
    queued = false
    queuedForce = false
    clearFailureState()
    seq++
    clearRetryTimer()
    abortActive()
  }

  const handleFailure = (err: unknown, hadQueued: boolean, hadQueuedForce: boolean) => {
    if (isLoadRetryNoRetryStatus(err)) {
      autoRetrying = false
      refreshRetrying = false
      fatalStopped = true
      errorRevealed = true
      clearRetryTimer()
      opts.onError({ error: err, initial: !opts.hasData(), retrying: false })
      opts.onSettled?.()
      return
    }
    failStreak++
    const t = now()
    const retryable = isRetryableBootError(err)
    const ra = extractRetryAfterMs(err, t, maxRetryAfterMs) ?? 0
    retryAfterWaitMs = ra > 0 ? ra : 0
    retryAfterUntil = retryAfterWaitMs > 0 ? t + retryAfterWaitMs : 0
    if (!retryable) {
      pollWaitMs = maxDelayMs
      pushWaitMs = maxDelayMs
      pollUntil = t + pollWaitMs
      pushUntil = t + pushWaitMs
    } else {
      pollWaitMs = ra > 0 ? ra : 0
      pushWaitMs = Math.max(ra > 0 ? ra : 0, failStreak >= 2 ? maxDelayMs : 0)
      pollUntil = pollWaitMs > 0 ? t + pollWaitMs : 0
      pushUntil = pushWaitMs > 0 ? t + pushWaitMs : 0
    }
    if (opts.hasData()) {
      autoRetrying = false
      attempt = 0
      errorRevealed = false
      clearRetryTimer()
      opts.onError({ error: err, initial: false, retrying: selfRetry })
      opts.onSettled?.()
      const cur = now()
      clampBackoff(cur)
      if (hadQueued && !disposed && (hadQueuedForce || (!opts.isHidden() && cur >= pushUntil))) {
        runAttempt()
        return
      }
      if (selfRetry && !disposed) {
        refreshRetrying = true
        if (!opts.isHidden()) {
          const delay = Math.max(ra, maxDelayMs)
          retryTimer = setTimer(() => {
            retryTimer = null
            if (disposed || opts.isHidden()) return
            runAttempt()
          }, delay)
        }
      }
      return
    }
    if (hadQueued && hadQueuedForce && !disposed) {
      clearRetryTimer()
      opts.onSettled?.()
      runAttempt()
      return
    }
    autoRetrying = true
    const delayOpts: LoadRetryDelayOptions = {
      nowMs: t,
      random,
      silentDelaysMs,
      maxDelayMs,
      jitter,
      maxRetryAfterMs,
    }
    const delay = retryable
      ? computeLoadRetryDelayMs(attempt, err, delayOpts)
      : computeLoadRetryDelayMs(Infinity, undefined, delayOpts)
    const shouldReveal = !retryable || errorRevealed || attempt >= silentDelaysMs.length
    attempt = retryable ? attempt + 1 : Math.max(attempt, silentDelaysMs.length)
    if (shouldReveal) {
      errorRevealed = true
      opts.onError({ error: err, initial: true, retrying: true })
    }
    opts.onSettled?.()
    if (!disposed && !opts.isHidden() && !opts.hasData()) {
      retryTimer = setTimer(() => {
        retryTimer = null
        if (disposed || opts.isHidden()) return
        if (opts.hasData()) {
          autoRetrying = false
          attempt = 0
          errorRevealed = false
          return
        }
        runAttempt()
      }, delay)
    }
  }

  const runAttempt = () => {
    if (disposed || inFlight) return
    if (authChanged()) {
      cancel()
      return
    }
    clearRetryTimer()
    abortActive()
    inFlight = true
    const mySeq = ++seq
    const ctl = new AbortController()
    activeCtl = ctl
    opts.onStart?.()
    opts.load(ctl.signal).then(
      (data) => {
        if (disposed || mySeq !== seq) {
          ctl.abort()
          return
        }
        if (authChanged()) {
          ctl.abort()
          cancel()
          return
        }
        const prevFailStreak = failStreak
        const prevAttempt = attempt
        const prevErrorRevealed = errorRevealed
        inFlight = false
        activeCtl = null
        autoRetrying = false
        refreshRetrying = false
        attempt = 0
        errorRevealed = false
        clearFailureState()
        clearRetryTimer()
        try {
          opts.onSuccess(data)
        } catch (err) {
          failStreak = prevFailStreak
          attempt = prevAttempt
          errorRevealed = prevErrorRevealed
          const hadQueued = queued
          const hadQueuedForce = queuedForce
          queued = false
          queuedForce = false
          handleFailure(err, hadQueued, hadQueuedForce)
          return
        }
        opts.onSettled?.()
        if (queued && !disposed) {
          const wasForce = queuedForce
          queued = false
          queuedForce = false
          if (wasForce || !opts.isHidden()) runAttempt()
        }
      },
      (err) => {
        // Abort the attempt's signal immediately so sibling requests in a
        // Promise.all (e.g. /cast when metadata fails) do not stay in flight.
        ctl.abort()
        if (disposed || mySeq !== seq) return
        if (authChanged()) {
          cancel()
          return
        }
        inFlight = false
        activeCtl = null
        if (isBootAbortError(err)) return
        const hadQueued = queued
        const hadQueuedForce = queuedForce
        queued = false
        queuedForce = false
        handleFailure(err, hadQueued, hadQueuedForce)
      },
    )
  }

  const resumeIfNeeded = () => {
    if (fatalStopped) return
    const cur = now()
    clampBackoff(cur)
    if (opts.hasData()) {
      autoRetrying = false
      attempt = 0
      errorRevealed = false
      clearRetryTimer()
      if (refreshRetrying && !inFlight) {
        if (cur < retryAfterUntil) {
          if (!disposed && !opts.isHidden()) {
            retryTimer = setTimer(() => {
              retryTimer = null
              if (disposed || opts.isHidden()) return
              runAttempt()
            }, retryAfterUntil - cur)
          }
        } else {
          runAttempt()
        }
      }
      return
    }
    if (autoRetrying && !inFlight) {
      clearRetryTimer()
      if (cur < retryAfterUntil) {
        if (!disposed && !opts.isHidden()) {
          retryTimer = setTimer(() => {
            retryTimer = null
            if (disposed || opts.isHidden() || opts.hasData()) return
            runAttempt()
          }, retryAfterUntil - cur)
        }
      } else {
        runAttempt()
      }
    }
  }

  return {
    trigger(triggerOpts) {
      if (disposed) return
      if (authChanged()) {
        cancel()
        return
      }
      const source = triggerOpts?.source
      const force = !!triggerOpts?.force || source === 'manual'
      if (fatalStopped && !force) return
      if (force) clearFailureState()
      // Do not let periodic polls or pushes cut short an active initial backoff schedule.
      if (!opts.hasData() && autoRetrying && !force) return
      if (opts.hasData() && !force) {
        const t = now()
        clampBackoff(t)
        if (source === 'poll' && t < pollUntil) return
        if (source === 'push' && t < pushUntil) return
      }
      if (inFlight) {
        if (triggerOpts?.queueIfInFlight) {
          queued = true
          if (force) queuedForce = true
        }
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
      autoRetrying = false
      refreshRetrying = false
      clearFailureState()
      clearRetryTimer()
      if (!opts.hasData() && errorRevealed) {
        // Keep the error visible if this manual retry also fails, while restarting post-reveal backoff.
        attempt = silentDelaysMs.length
      }
      runAttempt()
    },
    reload() {
      if (disposed) return
      if (authChanged()) {
        cancel()
        return
      }
      seq++
      queued = false
      queuedForce = false
      autoRetrying = false
      refreshRetrying = false
      clearFailureState()
      clearRetryTimer()
      abortActive()
      if (!opts.hasData() && errorRevealed) {
        attempt = silentDelaysMs.length
      } else {
        attempt = 0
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
      resumeIfNeeded()
    },
    onOnline() {
      if (disposed || opts.isHidden()) return
      if (authChanged()) {
        cancel()
        return
      }
      resumeIfNeeded()
    },
    markLoaded() {
      if (disposed) return
      seq++
      queued = false
      queuedForce = false
      attempt = 0
      autoRetrying = false
      refreshRetrying = false
      errorRevealed = false
      clearFailureState()
      clearRetryTimer()
      abortActive()
    },
    reset() {
      if (disposed) return
      seq++
      queued = false
      queuedForce = false
      attempt = 0
      autoRetrying = false
      refreshRetrying = false
      errorRevealed = false
      clearFailureState()
      if (opts.getAuthGen) startGen = opts.getAuthGen()
      clearRetryTimer()
      abortActive()
    },
    cancel,
    nextPollDelay: (baseMs) => {
      const t = now()
      clampBackoff(t)
      return Math.max(baseMs, Math.max(0, pollUntil - t))
    },
    isAutoRetrying: () => autoRetrying,
    isFatalStopped: () => fatalStopped,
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
