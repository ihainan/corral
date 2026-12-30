// In-place host helper daemon (corrald) Consent / Install / Update / Scope-Change
// controller launched directly from Antigravity ACP entry points so users never hit
// a dead-end "Enable corrald first" message. Lazy-loaded to keep the main bundle lean.
import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, errorText } from '../api'
import { CorraldConsentAlert, CorraldScopeAlert, corraldStepLabel } from '../components/CorraldDialogs'
import { Alert, useToast } from '../components/ui'
import {
  cancelHostCorrald,
  getHostCorrald,
  installHostCorrald,
  publishHostCorrald,
  resumeHostCorrald,
  retryHostCorrald,
  triggerCorraldNoticesCheck,
  updateHostCorrald,
  type CorraldStatus,
} from '../corraldApi'
import { corraldSectionModel, detectCorraldTransition, shouldPollCorrald } from '../corraldLogic'
import { t } from '../i18n'

export interface AgyCorraldSetupRequest {
  hostId: number
  hostName: string
  reason: string
}

export function AgyCorraldSetupDialog({
  request,
  onReady,
  onClose,
}: {
  request: AgyCorraldSetupRequest
  onReady: (hostId: number) => void
  onClose: () => void
}) {
  const toast = useToast()
  const [status, setStatus] = useState<CorraldStatus | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [installFailed, setInstallFailed] = useState<{
    code: string
    detail?: string
    message?: string
    os?: string
    machineId?: string
  } | null>(null)
  const prevStatusRef = useRef<CorraldStatus | null>(null)
  const startedActionRef = useRef(false)
  const completedRef = useRef(false)
  const onReadyRef = useRef(onReady)
  onReadyRef.current = onReady
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  const finishReady = useCallback(
    (hostId: number) => {
      if (completedRef.current) return
      completedRef.current = true
      onReadyRef.current(hostId)
    },
    [],
  )

  const applyStatus = useCallback(
    (next: CorraldStatus | null) => {
      const { hostId, hostName } = request
      if (next === null) {
        publishHostCorrald(hostId, null, true)
        toast(t('corrald.unavailableForHost', { host: hostName }), true)
        onCloseRef.current()
        return
      }
      if (next.admin_disabled) {
        publishHostCorrald(hostId, next, false)
        toast(t('corrald.adminDisabled'), true)
        onCloseRef.current()
        return
      }
      const prev = prevStatusRef.current
      prevStatusRef.current = next
      setStatus(next)
      publishHostCorrald(hostId, next, false)

      const tr = detectCorraldTransition(prev, next)
      if (tr?.type === 'install_failed') {
        setInstallFailed({
          code: tr.code,
          detail: tr.detail,
          message: next.error?.message,
          os: next.error?.os,
          machineId: next.machine_id ?? next.error?.machine_id,
        })
        return
      }
      if (tr?.type === 'install_cancelled') {
        toast(t('corrald.cancelled'))
        onCloseRef.current()
        return
      }

      const model = corraldSectionModel(next)
      const opFailed = next.op?.state === 'failed'
      if (model.updateFailure || (startedActionRef.current && opFailed)) {
        setInstallFailed({
          code: next.error?.code || next.op?.error_code || 'update_failed',
          detail: next.error?.detail ?? next.op?.detail,
          message: next.error?.message,
          os: next.error?.os,
          machineId: next.machine_id ?? next.error?.machine_id,
        })
        return
      }

      const opReady = !next.op || next.op.state === 'done'
      const scopeClear = !next.scope_change || next.scope_change.added.length === 0
      if (
        next.state === 'running' &&
        scopeClear &&
        !model.updateFailure &&
        opReady &&
        (tr?.type === 'enabled' || startedActionRef.current || request.reason !== 'corrald_outdated')
      ) {
        toast(t('corrald.acpSetupReady', { host: hostName }))
        finishReady(hostId)
      }
    },
    [request, toast, finishReady],
  )

  const refreshStatus = useCallback(
    async (signal?: AbortSignal) => {
      try {
        const s = await getHostCorrald(request.hostId, signal)
        if (signal?.aborted) return null
        applyStatus(s)
        return s
      } catch (e) {
        if (e instanceof ApiError && e.code === 'aborted') return null
        throw e
      }
    },
    [request.hostId, applyStatus],
  )

  // Initial fetch & automatic handling for paused or no-scope-change outdated updates.
  useEffect(() => {
    let alive = true
    const ctl = new AbortController()
    completedRef.current = false
    startedActionRef.current = false
    prevStatusRef.current = null
    setLoading(true)
    setInstallFailed(null)
    setStatus(null)

    void (async () => {
      try {
        const s = await getHostCorrald(request.hostId, ctl.signal)
        if (!alive || ctl.signal.aborted) return
        if (s === null) {
          applyStatus(null)
          return
        }
        if (s.admin_disabled) {
          applyStatus(s)
          return
        }
        if (s.state === 'paused') {
          startedActionRef.current = true
          prevStatusRef.current = s
          setStatus(s)
          setLoading(false)
          await resumeHostCorrald(request.hostId)
          if (!alive) return
          await refreshStatus(ctl.signal)
          return
        }
        if (s.state === 'lost' || s.state === 'incompatible') {
          startedActionRef.current = true
          prevStatusRef.current = s
          setStatus(s)
          setLoading(false)
          const op = await retryHostCorrald(request.hostId)
          if (!alive) return
          if (op) {
            applyStatus({ ...s, state: 'installing', op, error: null })
          }
          await refreshStatus(ctl.signal)
          return
        }
        const hasScope = Boolean(s.scope_change && s.scope_change.added && s.scope_change.added.length > 0)
        if (s.state === 'stopped' && !hasScope) {
          startedActionRef.current = true
          prevStatusRef.current = s
          setStatus(s)
          setLoading(false)
          const op = await updateHostCorrald(request.hostId, {
            ...(s.manifest_hash ? { manifest_hash: s.manifest_hash } : {}),
          })
          if (!alive) return
          if (op) {
            applyStatus({ ...s, state: 'updating', op, error: null })
          }
          await refreshStatus(ctl.signal)
          return
        }
        if (request.reason === 'corrald_outdated' && s.state === 'running' && !hasScope) {
          startedActionRef.current = true
          prevStatusRef.current = s
          setStatus(s)
          setLoading(false)
          const op = await updateHostCorrald(request.hostId, {
            ...(s.manifest_hash ? { manifest_hash: s.manifest_hash } : {}),
          })
          if (!alive) return
          if (op) {
            applyStatus({ ...s, state: 'updating', op, error: null })
          }
          await refreshStatus(ctl.signal)
          return
        }
        setLoading(false)
        applyStatus(s)
      } catch (e) {
        if (!alive || (e instanceof ApiError && e.code === 'aborted')) return
        toast(errorText(e), true)
        onCloseRef.current()
      } finally {
        if (alive) setLoading(false)
      }
    })()

    return () => {
      alive = false
      ctl.abort()
    }
  }, [request.hostId, request.hostName, request.reason, applyStatus, refreshStatus, toast])

  // Poll every 1s while install/update/resume is in progress.
  const polling = status !== null && shouldPollCorrald(status)
  useEffect(() => {
    if (!polling) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let ctl: AbortController | null = null

    const tick = () => {
      if (stopped || document.visibilityState !== 'visible') return
      ctl = new AbortController()
      void refreshStatus(ctl.signal)
        .catch(() => {})
        .finally(() => {
          if (!stopped) {
            timer = setTimeout(tick, 1000)
          }
        })
    }

    timer = setTimeout(tick, 1000)
    const onVis = () => {
      if (document.visibilityState === 'visible') {
        clearTimeout(timer)
        ctl?.abort()
        tick()
      } else {
        clearTimeout(timer)
        ctl?.abort()
      }
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      stopped = true
      clearTimeout(timer)
      ctl?.abort()
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [polling, refreshStatus])

  const doInstall = async () => {
    if (!status || busy) return
    setBusy(true)
    setInstallFailed(null)
    startedActionRef.current = true
    try {
      if (status.state === 'lost' || status.state === 'incompatible' || (status.state === 'error' && Boolean(status.version))) {
        const op = await retryHostCorrald(request.hostId)
        if (op) {
          applyStatus({ ...status, state: 'installing', op, error: null })
        }
      } else if (status.state === 'stopped') {
        const op = await updateHostCorrald(request.hostId, {
          ...(status.manifest_hash ? { manifest_hash: status.manifest_hash } : {}),
        })
        if (op) {
          applyStatus({ ...status, state: 'updating', op, error: null })
        }
      } else {
        const op = await installHostCorrald(request.hostId, {
          ...(status.manifest_hash ? { manifest_hash: status.manifest_hash } : {}),
          ...(status.state === 'rebind' ? { rebind: true } : {}),
        })
        if (op) {
          applyStatus({ ...status, state: 'installing', op, error: null })
        }
      }
      await refreshStatus()
    } catch (e) {
      const code = e instanceof ApiError ? e.code : 'other'
      setInstallFailed({ code, message: errorText(e) })
    } finally {
      setBusy(false)
    }
  }

  const doCancel = async () => {
    if (cancelling) return
    setCancelling(true)
    try {
      await cancelHostCorrald(request.hostId)
      await refreshStatus()
    } catch (e) {
      toast(errorText(e), true)
    } finally {
      setCancelling(false)
    }
  }

  const doAgreeScope = async () => {
    if (!status || busy) return
    const sc = status.scope_change
    const manifestHash = sc?.manifest_hash ?? status.manifest_hash
    const baseManifestHash = sc?.base_manifest_hash
    setBusy(true)
    startedActionRef.current = true
    try {
      const body: { manifest_hash?: string; base_manifest_hash?: string } = {}
      if (manifestHash) body.manifest_hash = manifestHash
      if (baseManifestHash) body.base_manifest_hash = baseManifestHash
      const op = await updateHostCorrald(request.hostId, body)
      if (op) {
        applyStatus({ ...status, state: 'updating', op, scope_change: null, error: null })
      }
      triggerCorraldNoticesCheck()
      await refreshStatus()
    } catch (e) {
      if (e instanceof ApiError && e.code === 'manifest_changed') {
        await refreshStatus().catch(() => {})
        triggerCorraldNoticesCheck()
      }
      toast(errorText(e), true)
    } finally {
      setBusy(false)
    }
  }

  if (loading || !status) {
    return (
      <Alert
        title={t('corrald.consentTitle', { host: request.hostName })}
        onClose={onClose}
        actions={[{ label: t('common.cancel'), onClick: onClose }]}
      >
        <p className="alert-body">{t('common.loading')}</p>
      </Alert>
    )
  }

  const model = corraldSectionModel(status)

  if (status.scope_change && status.scope_change.added && status.scope_change.added.length > 0) {
    return (
      <CorraldScopeAlert
        hostName={request.hostName}
        targetVersion={status.scope_change.target_version ?? status.gateway_version ?? ''}
        added={status.scope_change.added}
        summary={status.scope_change.summary}
        busy={busy}
        onAgree={() => void doAgreeScope()}
        onDismiss={onClose}
        onClose={onClose}
      />
    )
  }

  if (model.mode === 'updating' && model.progress) {
    const stepText = t('corrald.stepCounter', {
      step: corraldStepLabel(model.progress.step),
      i: model.progress.current,
      n: model.progress.total,
    })
    return (
      <Alert
        title={t('corrald.updatingTitle', { host: request.hostName })}
        viewKey="updating"
        onClose={onClose}
        live={stepText}
        actions={[{ label: t('common.close'), onClick: onClose }]}
      >
        <div
          className="alert-bar"
          role="progressbar"
          aria-valuenow={model.progress.percent}
          aria-valuemin={0}
          aria-valuemax={100}
        >
          <span className="alert-bar-fill" style={{ width: `${model.progress.percent}%` }} />
        </div>
        <p className="alert-sec">{stepText}</p>
      </Alert>
    )
  }

  return (
    <CorraldConsentAlert
      hostName={request.hostName}
      status={status}
      progress={model.mode === 'installing' ? model.progress : null}
      rebind={status.state === 'rebind'}
      busy={busy}
      cancelling={cancelling}
      failedError={installFailed}
      onConfirm={() => void doInstall()}
      onCancelInstall={() => void doCancel()}
      onClose={onClose}
    />
  )
}
