// Stale-page update notice controller:
// 1. Re-prompts when the user returns to the foreground (visibilitychange) after
//    dismissing the "Corral has been updated" toast.
// 2. Auto-reloads when returning from >= 30 minutes in the background if there are
//    no unsent drafts and no open dialogs; otherwise keeps the user's state and prompts.
// 3. Logs both old (from) and new (to) versions on every transition (and persists a
//    one-shot sessionStorage record across auto-reload so post-reload logs also show
//    both versions).

export const AUTO_RELOAD_HIDDEN_MS = 30 * 60 * 1000
export const AUTO_RELOAD_RETURN_WINDOW_MS = 10 * 1000
export const AUTO_RELOAD_LOG_KEY = 'corral.updateAutoReload'

export type UpdateReloadBlocker = 'plain-terminal' | 'transfer' | 'dictation'

export type UpdateLogAction =
  | 'prompt'
  | 'reprompt'
  | 'defer-draft'
  | 'defer-dialog'
  | 'defer-plain-terminal'
  | 'defer-transfer'
  | 'defer-dictation'
  | 'auto-reload'
  | 'auto-reloaded'
  | 'manual-reload'

export interface UpdateLogEntry {
  action: UpdateLogAction
  from: string
  to: string
  hiddenMs?: number
  expectedTo?: string
}

export interface AutoReloadRecord {
  from: string
  to: string
  hiddenMs: number
  at: number
}

export interface UpdateNoticeDeps {
  loaded: string
  autoReloadHiddenMs?: number
  autoReloadReturnWindowMs?: number
  now?: () => number
  isHidden: () => boolean
  hasDrafts: () => boolean
  hasOpenDialog: () => boolean
  activeBlocker?: () => UpdateReloadBlocker | null
  isReloadConfirmOpen?: () => boolean
  fetchVersion: (signal?: AbortSignal) => Promise<string | null | undefined>
  showToast: () => void
  hideToast?: () => void
  reload: () => void
  log?: (entry: UpdateLogEntry) => void
  saveReloadRecord?: (record: AutoReloadRecord) => void
  consumeReloadRecord?: () => AutoReloadRecord | null
}

export interface UpdateNoticeController {
  onVersion: (raw: string | null | undefined) => void
  onVisibilityChange: () => void
  onOnline: () => void
  onUserInteraction: () => void
  onToastDismiss: () => void
  onToastsCleared: () => void
  onReloadConfirmCancel: () => void
  onManualReload: () => void
  dispose: () => void
}

export function defaultUpdateLog(entry: UpdateLogEntry): void {
  if (typeof console === 'undefined' || typeof console.info !== 'function') return
  const parts = [`[corral-update] ${entry.action}`, `from=${entry.from}`, `to=${entry.to}`]
  if (entry.expectedTo && entry.expectedTo !== entry.to) parts.push(`expectedTo=${entry.expectedTo}`)
  if (typeof entry.hiddenMs === 'number' && entry.hiddenMs > 0) parts.push(`hiddenMs=${Math.round(entry.hiddenMs)}`)
  console.info(parts.join(' '))
}

export function saveAutoReloadRecord(record: AutoReloadRecord): void {
  try {
    if (typeof sessionStorage !== 'undefined') {
      sessionStorage.setItem(AUTO_RELOAD_LOG_KEY, JSON.stringify(record))
    }
  } catch {
    /* ignore storage unavailable */
  }
}

export function consumeAutoReloadRecord(): AutoReloadRecord | null {
  try {
    if (typeof sessionStorage === 'undefined') return null
    const raw = sessionStorage.getItem(AUTO_RELOAD_LOG_KEY)
    if (!raw) return null
    sessionStorage.removeItem(AUTO_RELOAD_LOG_KEY)
    const parsed = JSON.parse(raw) as Partial<AutoReloadRecord> | null
    if (
      parsed &&
      typeof parsed.from === 'string' &&
      parsed.from &&
      typeof parsed.to === 'string' &&
      parsed.to &&
      typeof parsed.hiddenMs === 'number' &&
      Number.isFinite(parsed.hiddenMs)
    ) {
      return {
        from: parsed.from,
        to: parsed.to,
        hiddenMs: parsed.hiddenMs,
        at: typeof parsed.at === 'number' && Number.isFinite(parsed.at) ? parsed.at : 0,
      }
    }
  } catch {
    /* ignore malformed or unavailable storage */
  }
  return null
}

export function createUpdateNoticeController(deps: UpdateNoticeDeps): UpdateNoticeController {
  const loaded = deps.loaded.trim()
  const threshold = deps.autoReloadHiddenMs ?? AUTO_RELOAD_HIDDEN_MS
  const returnWindowMs = deps.autoReloadReturnWindowMs ?? AUTO_RELOAD_RETURN_WINDOW_MS
  const now = deps.now ?? (() => Date.now())
  const log = deps.log ?? defaultUpdateLog

  const prevReload = deps.consumeReloadRecord ? deps.consumeReloadRecord() : null
  if (prevReload) {
    log({
      action: 'auto-reloaded',
      from: prevReload.from,
      to: loaded || prevReload.to,
      expectedTo: prevReload.to,
      hiddenMs: prevReload.hiddenMs,
    })
  }

  let latestVersion = ''
  let toastVisible = false
  let dismissed = false
  let hiddenSince: number | null = deps.isHidden() ? now() : null
  let pendingReturnCheck: {
    token: number
    mode: 'return' | 'event'
    hiddenMs: number
    expiresAt: number
    autoReloadEligible: boolean
    fallbackVersion: string
    rolledBackDuringCheck: boolean
    dismissedDuringCheck: boolean
    dismissedVersion: string
  } | null = null
  let activeAbort: AbortController | null = null
  let checkSeq = 0
  let reloading = false
  let disposed = false

  const abortActiveCheck = () => {
    if (activeAbort) {
      activeAbort.abort()
      activeAbort = null
    }
  }

  const clearStaleVersion = () => {
    const hadUpdate = !!latestVersion || toastVisible || !!deps.isReloadConfirmOpen?.()
    latestVersion = ''
    dismissed = false
    toastVisible = false
    if (hadUpdate) deps.hideToast?.()
  }

  const canAutoReloadFor = (
    pending: { hiddenMs: number; expiresAt: number; autoReloadEligible: boolean } | null,
  ): boolean => {
    if (!pending) return false
    return pending.autoReloadEligible && pending.hiddenMs >= threshold && now() <= pending.expiresAt
  }

  const tryHandleUpdate = (mode: 'event' | 'return', hiddenMs: number, allowAutoReload: boolean) => {
    if (disposed || reloading || !loaded || !latestVersion || latestVersion === loaded) return
    if (deps.isHidden()) return

    if (mode === 'return' && allowAutoReload && hiddenMs >= threshold) {
      const blocker = deps.activeBlocker?.() ?? null
      const draft = deps.hasDrafts()
      const dialog = deps.hasOpenDialog()
      if (!blocker && !draft && !dialog) {
        reloading = true
        log({ action: 'auto-reload', from: loaded, to: latestVersion, hiddenMs })
        deps.saveReloadRecord?.({ from: loaded, to: latestVersion, hiddenMs, at: now() })
        deps.reload()
        return
      }
      const deferAction: UpdateLogAction = blocker
        ? (`defer-${blocker}` as UpdateLogAction)
        : draft
          ? 'defer-draft'
          : 'defer-dialog'
      log({ action: deferAction, from: loaded, to: latestVersion, hiddenMs })
      if (!toastVisible && !deps.isReloadConfirmOpen?.()) {
        toastVisible = true
        dismissed = false
        deps.showToast()
      }
      return
    }

    if (toastVisible || deps.isReloadConfirmOpen?.()) return
    if (mode === 'event' && dismissed) return

    const action: UpdateLogAction = dismissed ? 'reprompt' : 'prompt'
    toastVisible = true
    dismissed = false
    log({ action, from: loaded, to: latestVersion, ...(hiddenMs > 0 ? { hiddenMs } : {}) })
    deps.showToast()
  }

  const handleCheckResult = (raw: string | null | undefined, checkToken: number) => {
    if (disposed || !loaded) return
    if (checkToken !== checkSeq) return
    const pending = pendingReturnCheck && pendingReturnCheck.token === checkToken ? pendingReturnCheck : null
    pendingReturnCheck = null
    activeAbort = null

    const v = (raw ?? '').trim()
    if (!v) return
    if (v === loaded) {
      clearStaleVersion()
      return
    }
    if (pending?.rolledBackDuringCheck) return
    if (pending?.dismissedDuringCheck && (!pending.dismissedVersion || pending.dismissedVersion === v)) {
      latestVersion = v
      return
    }
    latestVersion = v
    const allowAutoReload = canAutoReloadFor(pending)
    tryHandleUpdate(pending?.mode ?? 'return', pending?.hiddenMs ?? 0, allowAutoReload)
  }

  const handleEventVersion = (raw: string | null | undefined) => {
    if (disposed || !loaded) return
    const v = (raw ?? '').trim()
    if (!v) return
    if (v === loaded) {
      if (pendingReturnCheck) {
        pendingReturnCheck.autoReloadEligible = false
        pendingReturnCheck.rolledBackDuringCheck = true
        pendingReturnCheck.fallbackVersion = ''
      }
      clearStaleVersion()
      return
    }
    if (pendingReturnCheck) {
      if (now() <= pendingReturnCheck.expiresAt) {
        // A fresh foreground check is still within its short return window:
        // never let a passive API version event trigger auto-reload or flash a
        // toast before the fresh check confirms the live gateway version.
        pendingReturnCheck.fallbackVersion = v
        return
      }
      // Return check hung past its short validity window: revoke auto-reload
      // eligibility permanently for this return and fall back to prompt only.
      pendingReturnCheck.autoReloadEligible = false
    }
    latestVersion = v
    tryHandleUpdate('event', 0, false)
  }

  const startCheck = (mode: 'return' | 'event', hiddenMs: number, autoReloadEligible: boolean) => {
    const token = ++checkSeq
    abortActiveCheck()
    const ctl = typeof AbortController === 'function' ? new AbortController() : null
    activeAbort = ctl
    pendingReturnCheck = {
      token,
      mode,
      hiddenMs,
      expiresAt: now() + returnWindowMs,
      autoReloadEligible,
      fallbackVersion: '',
      rolledBackDuringCheck: false,
      dismissedDuringCheck: false,
      dismissedVersion: '',
    }
    void deps.fetchVersion(ctl?.signal).then(
      (v) => {
        handleCheckResult(v, token)
      },
      () => {
        if (disposed || token !== checkSeq) return
        const pending = pendingReturnCheck && pendingReturnCheck.token === token ? pendingReturnCheck : null
        pendingReturnCheck = null
        activeAbort = null
        if (pending?.rolledBackDuringCheck) return
        const known =
          (pending?.fallbackVersion && pending.fallbackVersion !== loaded ? pending.fallbackVersion : '') ||
          (latestVersion && latestVersion !== loaded ? latestVersion : '')
        if (known) {
          latestVersion = known
          if (pending?.dismissedDuringCheck && (!pending.dismissedVersion || pending.dismissedVersion === known)) {
            return
          }
          // Never auto-reload when the fresh version check failed; prompt only.
          tryHandleUpdate(pending?.mode ?? 'return', pending?.hiddenMs ?? 0, false)
        }
      },
    )
  }

  const onVisibilityChange = () => {
    if (disposed || !loaded) return
    if (deps.isHidden()) {
      if (hiddenSince === null) hiddenSince = now()
      checkSeq++
      abortActiveCheck()
      pendingReturnCheck = null
      return
    }
    const hiddenMs = hiddenSince !== null ? Math.max(0, now() - hiddenSince) : 0
    hiddenSince = null

    startCheck('return', hiddenMs, hiddenMs >= threshold)
  }

  const onOnline = () => {
    if (disposed || reloading || !loaded || deps.isHidden() || activeAbort || pendingReturnCheck) return
    startCheck('event', 0, false)
  }

  return {
    onVersion: (raw) => handleEventVersion(raw),
    onVisibilityChange,
    onOnline,
    onUserInteraction: () => {
      if (disposed || !pendingReturnCheck) return
      pendingReturnCheck.autoReloadEligible = false
    },
    onToastDismiss: () => {
      toastVisible = false
      dismissed = true
      if (pendingReturnCheck) {
        pendingReturnCheck.autoReloadEligible = false
        pendingReturnCheck.dismissedDuringCheck = true
        pendingReturnCheck.dismissedVersion = latestVersion
      }
    },
    onToastsCleared: () => {
      toastVisible = false
    },
    onReloadConfirmCancel: () => {
      if (disposed || reloading || toastVisible || !loaded || !latestVersion || latestVersion === loaded) return
      toastVisible = true
      dismissed = false
      deps.showToast()
    },
    onManualReload: () => {
      reloading = true
      if (loaded && latestVersion && latestVersion !== loaded) {
        log({ action: 'manual-reload', from: loaded, to: latestVersion })
      }
    },
    dispose: () => {
      disposed = true
      checkSeq++
      abortActiveCheck()
      pendingReturnCheck = null
    },
  }
}
