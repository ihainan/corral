import { useCallback, useEffect, useRef, useState } from 'react'
import {
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronRight,
  Copy,
  FolderCheck,
  ShieldCheck,
  Trash2,
  TriangleAlert,
} from 'lucide-react'
import { ApiError, errorText, type Host } from '../api'
import {
  cancelHostCorrald,
  getHostCorrald,
  installHostCorrald,
  publishHostCorrald,
  readCachedCorrald,
  triggerCorraldNoticesCheck,
  type CorraldStatus,
} from '../corraldApi'
import {
  buildCorraldOnboardingInstallPayload,
  buildDiagnostics,
  canStartCorraldOnboardingInstall,
  classifyCorraldOnboardingPoll,
  corraldFailureKind,
  corraldSectionModel,
  formatCorraldHostTarget,
  isOpActive,
} from '../corraldLogic'
import { t } from '../i18n'
import { copyText, Dialog, DialogHead, useToast } from './ui'
import { CorraldReadmeDialog, corraldFailureText, corraldStepLabel, formatScopeItem } from './CorraldDialogs'

export interface CorraldOnboardingDialogProps {
  host: Host
  initialStatus?: CorraldStatus | null
  inline?: boolean
  onDone: (installed: boolean, nextStatus?: CorraldStatus) => void
}

interface InstallErrorState {
  code: string
  detail?: string
  message?: string
  os?: string
  machineId?: string
}

const POLL_INTERVAL_MS = 600

function makeFallbackStatus(base?: CorraldStatus | null): CorraldStatus {
  if (base) return base
  return {
    state: 'off',
    running: null,
    users: null,
    consent: null,
    op: null,
    caps: null,
    scope_change: null,
    error: null,
    admin_disabled: false,
    files: [],
  }
}

export function CorraldOnboardingDialog({
  host,
  initialStatus,
  inline = false,
  onDone,
}: CorraldOnboardingDialogProps) {
  const toast = useToast()
  const [status, setStatus] = useState<CorraldStatus | null>(() => {
    const cached = readCachedCorrald(host.id)
    if (
      cached &&
      !cached.unavailable &&
      cached.status &&
      (cached.status.state === 'installing' || isOpActive(cached.status.op))
    ) {
      return cached.status
    }
    if (initialStatus !== undefined && initialStatus !== null) return initialStatus
    return cached && !cached.unavailable ? cached.status : null
  })
  const [loadingInitial, setLoadingInitial] = useState(
    () => (initialStatus === undefined || initialStatus === null) && !readCachedCorrald(host.id)?.status,
  )
  const [installing, setInstalling] = useState(() => {
    const cached = readCachedCorrald(host.id)
    if (cached && !cached.unavailable && cached.status && (cached.status.state === 'installing' || isOpActive(cached.status.op))) {
      return true
    }
    return initialStatus?.state === 'installing' || isOpActive(initialStatus?.op)
  })
  const [busy, setBusy] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [installError, setInstallError] = useState<InstallErrorState | null>(null)
  const [showReadme, setShowReadme] = useState(false)
  const [copiedDiag, setCopiedDiag] = useState(false)

  const aliveRef = useRef(true)
  const completedRef = useRef(false)
  const reconcileCtlRef = useRef<AbortController | null>(null)
  const reconcileSeqRef = useRef(0)
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone

  const hostDisplayName = (host.name || host.address || `#${host.id}`).trim()
  const hostTarget = formatCorraldHostTarget(host) || hostDisplayName

  useEffect(() => {
    aliveRef.current = true
    return () => {
      aliveRef.current = false
    }
  }, [])

  const finishDone = useCallback((installed: boolean, nextStatus?: CorraldStatus) => {
    if (completedRef.current) return
    completedRef.current = true
    onDoneRef.current(installed, nextStatus)
  }, [])

  const handlePolledStatus = useCallback(
    (next: CorraldStatus | null): boolean => {
      if (!aliveRef.current) return true
      const outcome = classifyCorraldOnboardingPoll(next)
      if (next !== null) {
        setStatus(next)
        publishHostCorrald(host.id, next, false)
      }

      switch (outcome.kind) {
        case 'continue':
          return false
        case 'unavailable':
          setInstalling(false)
          setInstallError({
            code: 'other',
            message: t('corrald.unavailableForHost', { host: hostDisplayName }),
          })
          return true
        case 'admin_disabled':
          setInstalling(false)
          toast(t('corrald.adminDisabled'), true)
          finishDone(false, next!)
          return true
        case 'running':
          setInstalling(false)
          triggerCorraldNoticesCheck()
          toast.notice({
            title: t('corrald.note.enabledTitle'),
            body:
              typeof next!.agents_count === 'number'
                ? t('corrald.note.enabledBody', { host: hostDisplayName, n: next!.agents_count })
                : t('corrald.note.enabledBodySimple', { host: hostDisplayName }),
          })
          finishDone(true, next!)
          return true
        case 'cancelled':
          setInstalling(false)
          toast(t('corrald.cancelled'))
          return true
        case 'off':
          setInstalling(false)
          return true
        case 'failed':
          setInstalling(false)
          setInstallError({
            code: outcome.code,
            detail: outcome.detail,
            message:
              next?.state === 'rebind'
                ? t('corrald.rebindBody')
                : outcome.message || t('corrald.installFailedTitle'),
            os: outcome.os,
            machineId: outcome.machineId,
          })
          return true
      }
    },
    [finishDone, host.id, hostDisplayName, toast],
  )

  // Fetch latest status on mount when opened without an explicit initialStatus
  // (e.g. HostEdit banner), or silently reconcile when mounted with initialStatus='off'
  // (e.g. after a responsive 720px remount mid-install or after terminal transition).
  useEffect(() => {
    const hasInitial = initialStatus !== undefined && initialStatus !== null
    if (hasInitial && initialStatus.state !== 'off') return
    const seq = ++reconcileSeqRef.current
    const ctl = new AbortController()
    reconcileCtlRef.current = ctl
    if (!hasInitial) setLoadingInitial(true)
    void getHostCorrald(host.id, ctl.signal)
      .then((s) => {
        if (!aliveRef.current || ctl.signal.aborted || seq !== reconcileSeqRef.current) return
        if (!hasInitial) setLoadingInitial(false)
        if (s === null) {
          if (!hasInitial) {
            setInstallError({
              code: 'other',
              message: t('corrald.unavailableForHost', { host: hostDisplayName }),
            })
          }
          return
        }
        setStatus(s)
        publishHostCorrald(host.id, s, false)
        const outcome = classifyCorraldOnboardingPoll(s)
        switch (outcome.kind) {
          case 'admin_disabled':
            toast(t('corrald.adminDisabled'), true)
            finishDone(false, s)
            return
          case 'running':
            triggerCorraldNoticesCheck()
            finishDone(true, s)
            return
          case 'continue':
            setInstalling(true)
            return
          case 'failed':
            setInstalling(false)
            setInstallError({
              code: outcome.code,
              detail: outcome.detail,
              message:
                s.state === 'rebind'
                  ? t('corrald.rebindBody')
                  : outcome.message || t('corrald.installFailedTitle'),
              os: outcome.os,
              machineId: outcome.machineId,
            })
            return
          case 'cancelled':
          case 'off':
          case 'unavailable':
            return
        }
      })
      .catch((e) => {
        if (!aliveRef.current || seq !== reconcileSeqRef.current || (e instanceof ApiError && e.code === 'aborted')) return
        if (!hasInitial) {
          setLoadingInitial(false)
          setInstallError({
            code: e instanceof ApiError ? e.code : 'other',
            message: errorText(e),
          })
        }
      })
      .finally(() => {
        if (reconcileCtlRef.current === ctl) reconcileCtlRef.current = null
      })
    return () => {
      ctl.abort()
      if (reconcileCtlRef.current === ctl) reconcileCtlRef.current = null
    }
  }, [finishDone, host.id, hostDisplayName, initialStatus, toast])

  // Poll every 600ms while installing.
  useEffect(() => {
    if (!installing) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let ctl: AbortController | null = null
    let consecutiveErrors = 0

    const pollOnce = () => {
      if (stopped) return
      ctl = new AbortController()
      void getHostCorrald(host.id, ctl.signal)
        .then((next) => {
          if (stopped || ctl?.signal.aborted) return
          consecutiveErrors = 0
          const done = handlePolledStatus(next)
          if (!done && !stopped) {
            timer = setTimeout(pollOnce, POLL_INTERVAL_MS)
          }
        })
        .catch((e) => {
          if (stopped || (e instanceof ApiError && e.code === 'aborted')) return
          consecutiveErrors++
          if (consecutiveErrors >= 3) {
            setInstalling(false)
            setInstallError({
              code: e instanceof ApiError ? e.code : 'other',
              message: errorText(e),
            })
            return
          }
          timer = setTimeout(pollOnce, POLL_INTERVAL_MS)
        })
    }

    timer = setTimeout(pollOnce, POLL_INTERVAL_MS)
    return () => {
      stopped = true
      clearTimeout(timer)
      ctl?.abort()
    }
  }, [handlePolledStatus, host.id, installing])

  const startInstall = async () => {
    if (busy || installing) return
    reconcileSeqRef.current++
    reconcileCtlRef.current?.abort()
    reconcileCtlRef.current = null
    setLoadingInitial(false)
    setBusy(true)
    setInstallError(null)
    setCancelling(false)
    try {
      const current = await getHostCorrald(host.id)
      if (!aliveRef.current) return
      if (!current) {
        setInstallError({
          code: 'other',
          message: t('corrald.unavailableForHost', { host: hostDisplayName }),
        })
        return
      }
      setStatus(current)
      publishHostCorrald(host.id, current, false)
      if (current.admin_disabled) {
        toast(t('corrald.adminDisabled'), true)
        finishDone(false, current)
        return
      }
      if (current.state === 'running') {
        triggerCorraldNoticesCheck()
        finishDone(true, current)
        return
      }
      if (current.state === 'installing' || isOpActive(current.op)) {
        setInstalling(true)
        return
      }
      if (!canStartCorraldOnboardingInstall(current)) {
        setInstallError({
          code: current.error?.code || current.state || 'other',
          detail: current.error?.detail,
          message:
            current.state === 'rebind'
              ? t('corrald.rebindBody')
              : current.error?.message || t('corrald.installFailedTitle'),
          os: current.error?.os,
          machineId: current.machine_id ?? current.error?.machine_id,
        })
        return
      }
      const payload = buildCorraldOnboardingInstallPayload(current)
      const op = await installHostCorrald(host.id, payload)
      if (!aliveRef.current) return
      const nextStatus: CorraldStatus = {
        ...makeFallbackStatus(current),
        state: 'installing',
        op,
        error: null,
      }
      setStatus(nextStatus)
      publishHostCorrald(host.id, nextStatus, false)
      setInstalling(true)
    } catch (e) {
      if (!aliveRef.current) return
      const code = e instanceof ApiError ? e.code : 'other'
      setInstallError({ code, message: errorText(e) })
    } finally {
      if (aliveRef.current) setBusy(false)
    }
  }

  const cancelInstall = async () => {
    if (cancelling) return
    setCancelling(true)
    try {
      await cancelHostCorrald(host.id)
      const next = await getHostCorrald(host.id)
      if (!aliveRef.current) return
      handlePolledStatus(next)
    } catch (e) {
      if (!aliveRef.current) return
      toast(errorText(e), true)
    } finally {
      if (aliveRef.current) setCancelling(false)
    }
  }

  const model = status ? corraldSectionModel(status) : null
  const activeProgress = installing
    ? model?.progress ?? {
        kind: 'install' as const,
        step: status?.op?.step || 'check',
        current: 1,
        total: 5,
        percent: 20,
        cancellable: Boolean(status?.op?.cancellable),
      }
    : null
  const stepText = activeProgress
    ? t('corrald.stepCounter', {
        step: corraldStepLabel(activeProgress.step),
        i: activeProgress.current,
        n: activeProgress.total,
      })
    : ''

  const errorInfo = installError
    ? corraldFailureText(corraldFailureKind(installError.code), {
        os: installError.os,
        machineId: installError.machineId ?? status?.machine_id,
        message: installError.message,
      })
    : null

  const copyDiag = async () => {
    const diagStatus: CorraldStatus = {
      ...makeFallbackStatus(status),
      error:
        status?.error ??
        (installError
          ? {
              code: installError.code,
              detail: installError.detail,
              message: installError.message,
              os: installError.os,
              machine_id: installError.machineId,
            }
          : null),
    }
    if (await copyText(buildDiagnostics(diagStatus, hostDisplayName))) {
      setCopiedDiag(true)
      setTimeout(() => {
        if (aliveRef.current) setCopiedDiag(false)
      }, 1500)
    }
  }

  const sizeMb = status?.estimated_size_mb ?? 10
  const title = t('corrald.onboard.title', { host: hostDisplayName })
  const extraScopeItems = status?.scope_change?.added?.filter(Boolean) ?? []
  const lockClose = busy || (installing && !activeProgress?.cancellable)

  const handleClose = () => {
    if (lockClose) return
    finishDone(false)
  }

  const eyebrow = (
    <span className="corrald-onboard-eyebrow">
      <span className="corrald-onboard-badge">
        <CheckCircle2 size={13} aria-hidden="true" />
        <span>{t('corrald.onboard.connectedBadge')}</span>
      </span>
      <span className="corrald-onboard-target" title={hostTarget}>
        {hostTarget}
      </span>
    </span>
  )

  const content = (
    <>
      <p className="corrald-onboard-sub">{t('corrald.onboard.subtitle')}</p>

      <div className="corrald-onboard-hero">
        <div className="corrald-onboard-hero-frame">
          <img
            src="/icons/corrald-mascot-hero.png"
            width={380}
            height={208}
            alt=""
            className="corrald-onboard-hero-img"
          />
        </div>
        <div className="corrald-onboard-hero-steps" aria-hidden="false">
          <span className="corrald-onboard-hero-step">{t('corrald.onboard.step1')}</span>
          <ArrowRight size={14} className="corrald-onboard-hero-arrow" aria-hidden="true" />
          <span className="corrald-onboard-hero-step is-highlight">{t('corrald.onboard.step2')}</span>
          <ArrowRight size={14} className="corrald-onboard-hero-arrow" aria-hidden="true" />
          <span className="corrald-onboard-hero-step">{t('corrald.onboard.step3')}</span>
        </div>
      </div>

      <div className="corrald-onboard-compare">
        <div className="corrald-onboard-card">
          <div className="corrald-onboard-card-head">
            <strong className="corrald-onboard-card-title">{t('corrald.onboard.comparePlainTitle')}</strong>
          </div>
          <p className="corrald-onboard-card-desc">{t('corrald.onboard.comparePlainDesc')}</p>
        </div>
        <div className="corrald-onboard-card is-recommended">
          <div className="corrald-onboard-card-head">
            <strong className="corrald-onboard-card-title">{t('corrald.onboard.compareCorraldTitle')}</strong>
            <span className="corrald-onboard-rec-badge">{t('corrald.onboard.compareRecommended')}</span>
          </div>
          <p className="corrald-onboard-card-desc">{t('corrald.onboard.compareCorraldDesc')}</p>
        </div>
      </div>

      <ul className="corrald-onboard-promises">
        <li className="corrald-onboard-promise">
          <span className="corrald-onboard-promise-ic" aria-hidden="true">
            <FolderCheck size={16} />
          </span>
          <div className="corrald-onboard-promise-copy">
            <strong>{t('corrald.onboard.promiseRootlessTitle')}</strong>
            <p>{t('corrald.onboard.promiseRootlessDesc', { size: sizeMb })}</p>
          </div>
        </li>
        <li className="corrald-onboard-promise">
          <span className="corrald-onboard-promise-ic" aria-hidden="true">
            <ShieldCheck size={16} />
          </span>
          <div className="corrald-onboard-promise-copy">
            <strong>{t('corrald.onboard.promiseNoPortTitle')}</strong>
            <p>{t('corrald.onboard.promiseNoPortDesc')}</p>
          </div>
        </li>
        <li className="corrald-onboard-promise">
          <span className="corrald-onboard-promise-ic" aria-hidden="true">
            <Trash2 size={16} />
          </span>
          <div className="corrald-onboard-promise-copy">
            <strong>{t('corrald.onboard.promiseUninstallTitle')}</strong>
            <p>{t('corrald.onboard.promiseUninstallDesc')}</p>
          </div>
        </li>
      </ul>

      <details className="corrald-onboard-details">
        <summary className="corrald-onboard-details-summary">
          <ChevronRight size={15} className="corrald-onboard-details-chev" aria-hidden="true" />
          <span>{t('corrald.onboard.detailsSummary')}</span>
        </summary>
        <div className="corrald-onboard-details-body">
          <p className="corrald-onboard-details-note">{t('corrald.consentNote', { size: sizeMb })}</p>
          <ul className="corrald-onboard-scope-list">
            <li>{t('corrald.onboard.scopeRead')}</li>
            <li>{t('corrald.onboard.scopeWrite')}</li>
            <li>{t('corrald.onboard.scopeNet')}</li>
            {extraScopeItems.map((item) => (
              <li key={item}>{formatScopeItem(item)}</li>
            ))}
          </ul>
          <div className="corrald-onboard-details-foot">
            <button type="button" className="btn btn-sm" onClick={() => setShowReadme(true)}>
              {t('corrald.onboard.openReadme')}
            </button>
          </div>
        </div>
      </details>

      {installing && activeProgress && (
        <div className="corrald-onboard-progress" role="status" aria-live="polite">
          <div className="corrald-onboard-progress-head">
            <strong>{t('corrald.installingTitle')}</strong>
            <span>{stepText}</span>
          </div>
          <div
            className="alert-bar"
            role="progressbar"
            aria-valuenow={activeProgress.percent}
            aria-valuemin={0}
            aria-valuemax={100}
          >
            <span className="alert-bar-fill" style={{ width: `${activeProgress.percent}%` }} />
          </div>
        </div>
      )}

      {errorInfo && !installing && (
        <div className="corrald-onboard-error" role="alert">
          <span className="corrald-onboard-error-ic" aria-hidden="true">
            <TriangleAlert size={16} />
          </span>
          <div className="corrald-onboard-error-copy">
            <strong>{t('corrald.installFailedTitle')}</strong>
            <p>{errorInfo.body}</p>
            {errorInfo.residue && <p className="corrald-onboard-error-residue">{errorInfo.residue}</p>}
            <div className="corrald-onboard-error-acts">
              <button type="button" className="btn btn-sm" onClick={() => void copyDiag()}>
                {copiedDiag ? <Check size={13} aria-hidden="true" /> : <Copy size={13} aria-hidden="true" />}
                <span>{copiedDiag ? t('common.copied') : t('corrald.copyDiag')}</span>
              </button>
            </div>
          </div>
        </div>
      )}
    </>
  )

  const footerActions = installing ? (
    <>
      {activeProgress?.cancellable ? (
        <button
          type="button"
          className="btn"
          disabled={cancelling}
          onClick={() => void cancelInstall()}
        >
          {cancelling ? t('corrald.onboard.cancelingBtn') : t('corrald.onboard.cancelInstallBtn')}
        </button>
      ) : (
        <button type="button" className="btn" onClick={() => finishDone(false)}>
          {t('corrald.onboard.continuePlainBtn')}
        </button>
      )}
    </>
  ) : errorInfo ? (
    <>
      <button type="button" className="btn" onClick={() => finishDone(false)}>
        {t('corrald.onboard.continuePlainBtn')}
      </button>
      {canStartCorraldOnboardingInstall(status) && (
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy}
          aria-busy={busy || undefined}
          onClick={() => void startInstall()}
        >
          {t('corrald.onboard.retryBtn')}
        </button>
      )}
    </>
  ) : (
    <>
      <button type="button" className="btn" disabled={busy} onClick={() => finishDone(false)}>
        {t('corrald.onboard.skipBtn')}
      </button>
      <button
        type="button"
        className="btn btn-primary"
        disabled={busy || loadingInitial}
        aria-busy={busy || loadingInitial || undefined}
        onClick={() => void startInstall()}
      >
        {t('corrald.onboard.installBtn')}
      </button>
    </>
  )

  if (inline) {
    return (
      <div className="corrald-onboard-inline">
        <div className="corrald-onboard-inline-head">
          {eyebrow}
          <h2 className="corrald-onboard-inline-title">{title}</h2>
        </div>
        <div className="corrald-onboard-body">{content}</div>
        <div className="corrald-onboard-foot">{footerActions}</div>
        {showReadme && <CorraldReadmeDialog onClose={() => setShowReadme(false)} />}
      </div>
    )
  }

  if (showReadme) {
    return <CorraldReadmeDialog onBack={() => setShowReadme(false)} onClose={() => setShowReadme(false)} />
  }

  return (
    <Dialog
      title={title}
      onClose={handleClose}
      busy={lockClose}
      hideTitle
      wide
      className="dlg corrald-onboard-dialog"
    >
      <DialogHead eyebrow={eyebrow} title={title} onClose={handleClose} />
      <div className="dlg-body corrald-onboard-body">{content}</div>
      <div className="dlg-foot corrald-onboard-foot">{footerActions}</div>
    </Dialog>
  )
}
