import { useCallback, useEffect, useRef, useState, type FormEvent, type SyntheticEvent } from 'react'
import { Check, CheckCircle2, Copy, Download, Loader2, ShieldAlert, ShieldCheck, TriangleAlert } from 'lucide-react'
import { api, ApiError, errorText, type HerdrInstallStatus } from '../api'
import { t } from '../i18n'
import { copyText, Dialog, Field } from './ui'
import { HostKeyConfirmBody } from './HostKeyDialog'
import { HERDR_INSTALL_CMD } from '../terminal/accessHint'
import {
  classifyHerdrInstallView,
  formatHerdrPlatform,
  HERDR_MIN_VERSION,
  herdrErrorKey,
  herdrStepIndex,
  herdrStepLabelKey,
  shouldShowHerdrPollWarning,
  submitHerdrInstallRequest,
} from '../terminal/herdrInstallLogic'

export interface HerdrInstallDialogProps {
  hostId: number
  hostName: string
  auth?: 'password' | 'key' | 'ask'
  hostTarget?: string
  expectedVersion?: number
  onInstalled?: (status: HerdrInstallStatus) => void
  onOpenHerdr?: () => void
  onClose: () => void
}

const stopPortalEvent = (e: SyntheticEvent) => {
  e.stopPropagation()
}

export function HerdrInstallDialog({
  hostId,
  hostName,
  auth,
  hostTarget,
  expectedVersion,
  onInstalled,
  onOpenHerdr,
  onClose,
}: HerdrInstallDialogProps) {
  const [status, setStatus] = useState<HerdrInstallStatus | null>(null)
  const [loadErr, setLoadErr] = useState('')
  const [pollFailCount, setPollFailCount] = useState(0)
  const [reloadingStatus, setReloadingStatus] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [forceConfirm, setForceConfirm] = useState(false)
  const [needPassword, setNeedPassword] = useState(auth === 'ask')
  const [password, setPassword] = useState('')
  const [passwordErr, setPasswordErr] = useState('')
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  const [copiedManual, setCopiedManual] = useState(false)

  const mountedRef = useRef(true)
  const notifiedOpRef = useRef<string>('')
  const onInstalledRef = useRef(onInstalled)
  onInstalledRef.current = onInstalled

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    if (auth === 'ask') setNeedPassword(true)
  }, [auth])

  const notifyIfSucceeded = useCallback((next: HerdrInstallStatus) => {
    if (next.state !== 'succeeded') return
    const key = next.op_id || String(next.updated_at || 'done')
    if (notifiedOpRef.current === key) return
    notifiedOpRef.current = key
    onInstalledRef.current?.(next)
  }, [])

  const fetchStatus = useCallback(
    async (opts?: { manual?: boolean }) => {
      if (opts?.manual) setReloadingStatus(true)
      try {
        const st = await api<HerdrInstallStatus>('GET', `/api/hosts/${hostId}/install-herdr`)
        if (!mountedRef.current) return
        setLoadErr('')
        setPollFailCount(0)
        setStatus(st)
        notifyIfSucceeded(st)
      } catch (e) {
        if (!mountedRef.current) return
        setLoadErr(errorText(e))
        setPollFailCount((n) => n + 1)
      } finally {
        if (opts?.manual && mountedRef.current) setReloadingStatus(false)
      }
    },
    [hostId, notifyIfSucceeded],
  )

  // Load current status on mount so returning mid-install or after completion
  // immediately displays live progress or the final result.
  useEffect(() => {
    notifiedOpRef.current = ''
    setStatus(null)
    setLoadErr('')
    setPollFailCount(0)
    setForceConfirm(false)
    setPassword('')
    setPasswordErr('')
    void fetchStatus()
  }, [fetchStatus])

  // Poll while installation is running in the background on the gateway.
  useEffect(() => {
    if (status?.state !== 'running') return
    const timer = window.setInterval(() => {
      void fetchStatus()
    }, 500)
    return () => window.clearInterval(timer)
  }, [status?.state, fetchStatus])

  const startInstall = async (opts?: { replace?: boolean; acceptFingerprint?: string; keepCorrald?: boolean; pw?: string }) => {
    if (submitting) return
    const usePassword = opts?.pw !== undefined ? opts.pw : password
    if (needPassword && !usePassword) {
      setPasswordErr(t('herdrInstall.askPasswordHint'))
      return
    }
    setSubmitting(true)
    setPasswordErr('')
    setLoadErr('')
    setForceConfirm(false)
    try {
      const effectiveVersion = expectedVersion ?? status?.version
      const next = await submitHerdrInstallRequest({
        password: usePassword,
        replace: opts?.replace,
        acceptFingerprint: opts?.acceptFingerprint,
        verifyFirstUse: true,
        keepCorrald: opts?.keepCorrald,
        clearPassword: () => setPassword(''),
        post: (body) =>
          api<HerdrInstallStatus>('POST', `/api/hosts/${hostId}/install-herdr`, {
            ...body,
            ...(effectiveVersion !== undefined ? { expected_version: effectiveVersion } : {}),
          }),
      })
      if (!mountedRef.current) return
      if (next.error === 'host_key_changed') setKeepCorrald(null)
      setStatus(next)
      notifyIfSucceeded(next)
    } catch (e) {
      if (!mountedRef.current) return
      if (e instanceof ApiError) {
        if (e.code === 'password_required') {
          setNeedPassword(true)
          setPasswordErr('')
          setForceConfirm(true)
          setSubmitting(false)
          return
        }
        if (e.code === 'install_in_progress') {
          void fetchStatus()
          setSubmitting(false)
          return
        }
        setStatus((prev) => ({
          available: e.code !== 'herdr_unavailable' && (prev?.available ?? true),
          bundled_version: prev?.bundled_version,
          target: prev?.target,
          version: prev?.version,
          state: 'failed',
          error: e.code,
          detail: e.human,
        }))
      } else {
        setLoadErr(errorText(e))
      }
    } finally {
      if (mountedRef.current) setSubmitting(false)
    }
  }

  const copyManual = async () => {
    if (await copyText(HERDR_INSTALL_CMD)) {
      setCopiedManual(true)
      window.setTimeout(() => setCopiedManual(false), 1500)
    }
  }

  const effectiveTarget = status?.target || hostTarget
  const view = classifyHerdrInstallView(status, { forceConfirm, loadFailed: !!loadErr })
  const showPollWarn = view === 'running' && shouldShowHerdrPollWarning(pollFailCount)
  const bundledVersion = status?.bundled_version || HERDR_MIN_VERSION
  const stepInfo = herdrStepIndex(status?.step)
  const stepText = t('herdrInstall.stepCounter', {
    step: t(herdrStepLabelKey(status?.step)),
    i: stepInfo.current,
    n: stepInfo.total,
  })
  const platformText = formatHerdrPlatform(status)

  const isFirstHostKey = view === 'hostkey' && status?.error === 'host_key_unknown'

  const title =
    view === 'running'
      ? t('herdrInstall.installing')
      : view === 'succeeded'
        ? t('herdrInstall.doneTitle')
        : view === 'conflict'
          ? t('herdrInstall.conflictTitle')
          : view === 'unsupported'
            ? t('herdrInstall.unsupportedTitle')
            : view === 'unavailable'
              ? t('herdrInstall.unavailableTitle')
              : view === 'hostkey'
                ? t(isFirstHostKey ? 'hostkey.firstTitle' : 'hostkey.title')
                : view === 'error' || view === 'load_error'
                  ? t('herdrInstall.failedTitle')
                  : t('herdrInstall.title')

  const icon =
    view === 'succeeded' ? (
      <CheckCircle2 size={18} />
    ) : isFirstHostKey ? (
      <ShieldCheck size={18} />
    ) : view === 'conflict' || view === 'hostkey' ? (
      <ShieldAlert size={18} />
    ) : view === 'error' || view === 'load_error' || view === 'unsupported' || view === 'unavailable' ? (
      <TriangleAlert size={18} />
    ) : view === 'running' ? (
      <Loader2 size={18} className="herdr-install-spin" />
    ) : (
      <Download size={18} />
    )

  const tone =
    view === 'conflict' || (view === 'hostkey' && !isFirstHostKey) || view === 'unsupported' || view === 'unavailable'
      ? 'warn'
      : view === 'error' || view === 'load_error'
        ? 'danger'
        : undefined

  const passwordSection = needPassword ? (
    <div className="herdr-install-pw">
      <p className="hint">
        {effectiveTarget
          ? t('connect.passwordBody', { target: effectiveTarget })
          : t('herdrInstall.askPasswordHint')}
      </p>
      <Field label={t('host.password')} htmlFor="herdr-install-pw" error={passwordErr}>
        <input
          id="herdr-install-pw"
          className="input"
          type="password"
          autoComplete="off"
          value={password}
          disabled={submitting}
          onChange={(e) => {
            setPassword(e.target.value)
            if (passwordErr) setPasswordErr('')
          }}
          required
        />
      </Field>
    </div>
  ) : null

  const manualBox = (
    <div className="access-tier-cmd">
      <span className="access-tier-cmd-label">{t('herdrInstall.manualLabel')}</span>
      <div className="access-tier-cmd-box">
        <code>{HERDR_INSTALL_CMD}</code>
        <button
          type="button"
          className="btn access-tier-copy"
          aria-label={copiedManual ? t('common.copied') : t('common.copy')}
          title={copiedManual ? t('common.copied') : t('common.copy')}
          onClick={() => void copyManual()}
        >
          {copiedManual ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
        </button>
      </div>
    </div>
  )

  const submitForm = (e: FormEvent, opts?: { replace?: boolean; acceptFingerprint?: string; keepCorrald?: boolean }) => {
    e.preventDefault()
    void startInstall(opts)
  }

  return (
    <span
      className="access-tier-portal-stop"
      onClick={stopPortalEvent}
      onDoubleClick={stopPortalEvent}
      onPointerDown={stopPortalEvent}
      onPointerUp={stopPortalEvent}
      onMouseDown={stopPortalEvent}
      onKeyDown={stopPortalEvent}
    >
      <Dialog
        title={title}
        sub={effectiveTarget ? `${hostName} (${effectiveTarget})` : hostName}
        icon={icon}
        tone={tone}
        onClose={onClose}
        className="herdr-install-dialog"
      >
        {view === 'loading' && <p className="loading">{t('common.loading')}</p>}

        {view === 'load_error' && (
          <>
            <p className="lead herdr-install-err-body" role="alert">
              {loadErr || t('herdrInstall.loadStatusFailed')}
            </p>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose} disabled={reloadingStatus}>
                {t('common.close')}
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={reloadingStatus}
                onClick={() => void fetchStatus({ manual: true })}
              >
                {reloadingStatus ? t('common.loading') : t('herdrInstall.reloadStatus')}
              </button>
            </div>
          </>
        )}

        {view === 'unavailable' && (
          <>
            <p className="lead">{t('herdrInstall.unavailableBody')}</p>
            {manualBox}
            <div className="dialog-actions">
              <button type="button" className="btn btn-primary" onClick={onClose}>
                {t('common.close')}
              </button>
            </div>
          </>
        )}

        {view === 'confirm' && (
          <form className="herdr-install-form" onSubmit={(e) => submitForm(e)}>
            <p className="lead">{t('herdrInstall.lead')}</p>
            <ul className="herdr-install-facts">
              <li>{t('herdrInstall.factPath')}</li>
              <li>{t('herdrInstall.factNoRoot')}</li>
              <li>{t('herdrInstall.factOffline')}</li>
              <li>{t('herdrInstall.factVersion', { version: bundledVersion })}</li>
            </ul>
            {passwordSection}
            <p className="hint">{t('herdrInstall.uninstallHint')}</p>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose} disabled={submitting}>
                {t('common.cancel')}
              </button>
              <button
                type="submit"
                className="btn btn-primary"
                disabled={submitting || (needPassword && !password)}
              >
                {submitting ? t('herdrInstall.starting') : t('herdrInstall.confirm')}
              </button>
            </div>
          </form>
        )}

        {view === 'running' && (
          <>
            <div className="herdr-install-progress" role="status" aria-live="polite">
              <div className="herdr-install-step-row">
                <span className="herdr-install-step-text">{stepText}</span>
              </div>
              <div className="herdr-install-bar" aria-hidden="true">
                <span
                  className="herdr-install-bar-fill"
                  style={{ width: `${Math.round((stepInfo.current / stepInfo.total) * 100)}%` }}
                />
              </div>
              {showPollWarn && (
                <p className="herdr-install-err-body" role="alert">
                  {t('herdrInstall.pollFailed')}
                </p>
              )}
              <p className="hint">{t('herdrInstall.backgroundNote')}</p>
            </div>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose}>
                {t('herdrInstall.hideBackground')}
              </button>
            </div>
          </>
        )}

        {view === 'conflict' && (
          <form className="herdr-install-form" onSubmit={(e) => submitForm(e, { replace: true })}>
            <p className="lead">
              {t('herdrInstall.conflictBody', {
                ver: status?.existing_version
                  ? t('herdrInstall.conflictVer', { version: status.existing_version })
                  : '',
              })}
            </p>
            {passwordSection}
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose} disabled={submitting}>
                {t('common.cancel')}
              </button>
              <button
                type="submit"
                className="btn btn-primary"
                disabled={submitting || (needPassword && !password)}
              >
                {submitting
                  ? t('herdrInstall.starting')
                  : t('herdrInstall.replaceBtn', { version: bundledVersion })}
              </button>
            </div>
          </form>
        )}

        {view === 'unsupported' && (
          <>
            <p className="lead">
              {status?.error === 'unknown_platform'
                ? t('herdrInstall.unknownPlatformBody')
                : !platformText
                  ? t('herdrInstall.unsupportedOtherBody')
                  : t('herdrInstall.unsupportedBody', { platform: platformText })}
            </p>
            {manualBox}
            <div className="dialog-actions">
              <button type="button" className="btn btn-primary" onClick={onClose}>
                {t('common.close')}
              </button>
            </div>
          </>
        )}

        {view === 'hostkey' && (
          <form
            className="herdr-install-form"
            onSubmit={(e) =>
              submitForm(e, {
                acceptFingerprint: status?.got,
                keepCorrald: !isFirstHostKey && status?.corrald_enabled ? (keepCorrald ?? false) : undefined,
              })
            }
          >
            <HostKeyConfirmBody
              mode={isFirstHostKey ? 'first' : 'changed'}
              hostName={hostName}
              expected={status?.expected}
              got={status?.got ?? ''}
              corraldEnabled={status?.corrald_enabled}
              keepCorrald={keepCorrald}
              onKeepCorraldChange={setKeepCorrald}
              busy={submitting}
              confirmDisabled={needPassword && !password}
              confirmLabel={t(isFirstHostKey ? 'hostkey.firstTrustInstall' : 'hostkey.trustInstall')}
              extra={passwordSection}
              onCancel={onClose}
              onConfirm={() => {}}
              submitType="submit"
            />
          </form>
        )}

        {view === 'error' && (
          <form className="herdr-install-form" onSubmit={(e) => submitForm(e)}>
            <p className="lead herdr-install-err-body" role="alert">
              {loadErr || t(herdrErrorKey(status?.error))}
            </p>
            {status?.detail && status.detail !== loadErr && (
              <p className="herdr-install-detail">{status.detail}</p>
            )}
            {passwordSection}
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose} disabled={submitting}>
                {t('common.close')}
              </button>
              <button
                type="submit"
                className="btn btn-primary"
                disabled={submitting || (needPassword && !password)}
              >
                {submitting ? t('herdrInstall.starting') : t('herdrInstall.retry')}
              </button>
            </div>
          </form>
        )}

        {view === 'succeeded' && (
          <>
            <p className="lead" role="status">
              {t('herdrInstall.doneBody', {
                version: status?.installed_version || bundledVersion,
                path: status?.installed_path || '~/.local/bin/herdr',
              })}
            </p>
            <p className="hint">{t('herdrInstall.uninstallHint')}</p>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={onClose}>
                {t('common.close')}
              </button>
              {onOpenHerdr && (
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => {
                    onClose()
                    onOpenHerdr()
                  }}
                >
                  {t('herdrInstall.openHerdr')}
                </button>
              )}
            </div>
          </>
        )}
      </Dialog>
    </span>
  )
}
