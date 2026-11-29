// Visibility- and activity-aware polling controller for QuotaPart.
// Ensures docked or background-mounted quota views never run timers or hit
// /conversation/quota while inactive or when the page is hidden, and reuse
// cached readings according to the existing QUOTA_EVERY / QUOTA_BAR_EVERY rules.

export interface QuotaCached {
  at: number
  q: unknown
}

export interface QuotaPollingOptions<T extends QuotaCached> {
  active: boolean
  freshMs: number
  intervalMs: number
  readCached: () => T | undefined
  onCached: (v: T) => void
  fetchQuota: () => Promise<T>
  onFetched: (v: T) => void
  isHidden?: () => boolean
  addVisibilityListener?: (fn: () => void) => () => void
  now?: () => number
  setIntervalFn?: (fn: () => void, ms: number) => ReturnType<typeof setInterval>
  clearIntervalFn?: (id: ReturnType<typeof setInterval>) => void
}

export function attachQuotaPolling<T extends QuotaCached>(opts: QuotaPollingOptions<T>): () => void {
  if (!opts.active) return () => {}
  const isHidden = opts.isHidden ?? (() => typeof document !== 'undefined' && document.hidden)
  const addVis =
    opts.addVisibilityListener ??
    ((fn) => {
      if (typeof document === 'undefined') return () => {}
      document.addEventListener('visibilitychange', fn)
      return () => document.removeEventListener('visibilitychange', fn)
    })
  const now = opts.now ?? (() => Date.now())
  const startTimer = opts.setIntervalFn ?? ((fn, ms) => setInterval(fn, ms))
  const stopTimerFn = opts.clearIntervalFn ?? ((id) => clearInterval(id))

  let live = true
  let timer: ReturnType<typeof setInterval> | undefined

  const stopTimer = () => {
    if (timer !== undefined) {
      stopTimerFn(timer)
      timer = undefined
    }
  }

  const look = (opened: boolean) => {
    if (!live || isHidden()) return
    const was = opts.readCached()
    const age = was ? now() - was.at : Infinity
    // On open or returning to visibility: reuse a non-failed cache within freshMs (QUOTA_EVERY).
    if (opened && was && was.q !== 'failed' && age < opts.freshMs) {
      opts.onCached(was)
      return
    }
    // Periodic refresh for long-lived panels (e.g. Dock Info sharing QuotaChip's 5-min window):
    // if another view already refreshed within intervalMs, reuse it rather than double-polling.
    if (!opened && opts.intervalMs > opts.freshMs && was && age < opts.intervalMs) {
      opts.onCached(was)
      return
    }
    void opts.fetchQuota().then((v) => {
      if (live) opts.onFetched(v)
    })
  }

  const sync = () => {
    if (!live) return
    if (isHidden()) {
      stopTimer()
      return
    }
    look(true)
    if (timer === undefined) timer = startTimer(() => look(false), opts.intervalMs)
  }

  sync()
  const removeVis = addVis(sync)

  return () => {
    live = false
    stopTimer()
    removeVis()
  }
}
