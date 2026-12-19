import { useEffect, useState } from 'react'
import { ShieldCheck } from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { t, type I18nKey } from '../i18n'
import { Dialog, useToast } from '../components/ui'
import { deriveDevinHookRowModel, type DevinHookInfo } from './devinHookLogic'

export function DevinHookRow({
  hostId,
  hostName,
  hostUser,
}: {
  hostId: number
  hostName: string
  hostUser?: string
}) {
  const toast = useToast()
  const [info, setInfo] = useState<DevinHookInfo | null>(null)
  const [failed, setFailed] = useState<string>('')
  const [busy, setBusy] = useState(false)
  const [consentOpen, setConsentOpen] = useState(false)
  const [removeOpen, setRemoveOpen] = useState(false)
  const [dialogErr, setDialogErr] = useState('')

  useEffect(() => {
    let live = true
    setInfo(null)
    setFailed('')
    api<DevinHookInfo>('GET', `/api/hosts/${hostId}/devin-hook`)
      .then((res) => {
        if (live) setInfo(res)
      })
      .catch((e) => {
        if (live) setFailed(errorText(e))
      })
    return () => {
      live = false
    }
  }, [hostId])

  const model = deriveDevinHookRowModel(info)
  const file = info?.file || '~/.config/devin/config.json'
  const osUser = info?.os_user || hostUser || 'dev'

  const submitToggle = async (wantOn: boolean) => {
    if (!info || busy) return
    setBusy(true)
    setDialogErr('')
    try {
      const next = await api<DevinHookInfo>('POST', `/api/hosts/${hostId}/devin-hook`, {
        on: wantOn,
        confirmed: wantOn,
        seen: info.seen,
      })
      setInfo(next)
      setConsentOpen(false)
      setRemoveOpen(false)
      toast(t(wantOn ? 'devinHook.enabledToast' : 'devinHook.disabledToast'))
    } catch (e) {
      if (e instanceof ApiError) {
        const extraInfo = e.extra?.info as DevinHookInfo | undefined
        if (extraInfo) setInfo(extraInfo)
        if (e.code === 'invalid_config') {
          setDialogErr(t('devinHook.errInvalidConfig', { file }))
        } else if (e.code === 'no_connection') {
          setDialogErr(t('devinHook.errNoConnection'))
        } else if (e.code === 'corrald_required') {
          setDialogErr(t('devinHook.errCorraldRequired'))
        } else {
          setDialogErr(errorText(e))
        }
      } else {
        setDialogErr(errorText(e))
      }
    } finally {
      setBusy(false)
    }
  }

  const resetBreaker = async () => {
    if (busy) return
    setBusy(true)
    try {
      const next = await api<DevinHookInfo>('POST', `/api/hosts/${hostId}/devin-hook`, {
        reset_breaker: true,
        ...(typeof info?.circuit_gen === 'number' ? { expected_gen: info.circuit_gen } : {}),
      })
      setInfo(next)
      toast(t('devinHook.breakerResetToast'))
    } catch (e) {
      if (e instanceof ApiError) {
        const extraInfo = e.extra?.info as DevinHookInfo | undefined
        if (extraInfo) setInfo(extraInfo)
      }
      toast(errorText(e), true)
    } finally {
      setBusy(false)
    }
  }

  let statusText: string
  if (failed) {
    statusText = failed
  } else {
    switch (model.statusKind) {
      case 'loading':
        statusText = t('common.loading')
        break
      case 'on':
        statusText = t('devinHook.state.on')
        break
      case 'on_allow_disabled':
        statusText = t('devinHook.state.onAllowDisabled')
        break
      case 'partial':
        statusText = t('devinHook.state.partial')
        break
      case 'invalid_config':
        statusText = t('devinHook.state.invalid', { file })
        break
      case 'circuit_broken':
        statusText = t('devinHook.state.circuitBroken')
        break
      case 'version_unsupported':
        statusText = t('devinHook.state.versionUnsupported', {
          version: info?.devin_version || '-',
        })
        break
      case 'capability_degraded':
        statusText = t('devinHook.state.capabilityDegraded')
        break
      case 'corrald_required':
        statusText = t('devinHook.state.corraldRequired')
        break
      case 'cannot':
        statusText = t(('askHook.cannot.' + (info?.cannot || 'invalid')) as I18nKey)
        break
      case 'off':
      default:
        statusText = t('devinHook.state.off')
        break
    }
  }

  return (
    <section className="ask-hook-row" aria-labelledby="devin-hook-title">
      <div className="ask-hook-head">
        <h3 id="devin-hook-title">{t('devinHook.rowTitle')}</h3>
      </div>
      <p className="hint">{t('devinHook.rowHint', { file, user: osUser })}</p>
      <p className="ask-hook-state" role="status">
        {statusText}
        {info?.devin_version ? ` · Devin ${info.devin_version}` : ''}
      </p>
      {info?.has_other_permission_hooks && (
        <p className="hint">{t('devinHook.otherHooksNotice')}</p>
      )}
      <div className="host-check-acts">
        {model.canToggleOn && (
          <button
            type="button"
            className="btn"
            disabled={busy}
            onClick={() => {
              setDialogErr('')
              setConsentOpen(true)
            }}
          >
            {t('devinHook.turnOn')}
          </button>
        )}
        {model.canToggleOff && (
          <button
            type="button"
            className="btn"
            disabled={busy}
            onClick={() => {
              setDialogErr('')
              setRemoveOpen(true)
            }}
          >
            {t('devinHook.turnOff')}
          </button>
        )}
        {model.canResetBreaker && (
          <button
            type="button"
            className="btn"
            disabled={busy}
            onClick={() => void resetBreaker()}
          >
            {t('devinHook.resetBreaker')}
          </button>
        )}
      </div>

      {consentOpen && info && (
        <Dialog
          title={t('devinHook.consentTitle', { host: hostName })}
          onClose={() => {
            if (!busy) setConsentOpen(false)
          }}
          busy={busy}
          icon={<ShieldCheck size={18} />}
        >
          <p className="lead">{t('devinHook.consentLead', { file, user: osUser })}</p>
          <ul className="hint">
            <li>{t('devinHook.consentFile', { file, user: osUser })}</li>
            <li>{t('devinHook.consentWhat')}</li>
            <li>{t('devinHook.consentRemove', { file })}</li>
          </ul>
          {info.snippet && <pre className="ask-hook-snippet">{info.snippet}</pre>}
          {dialogErr && (
            <p className="err" role="alert">
              {dialogErr}
            </p>
          )}
          <div className="dialog-actions">
            <button
              type="button"
              className="btn"
              disabled={busy}
              onClick={() => setConsentOpen(false)}
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy}
              onClick={() => void submitToggle(true)}
            >
              {t('devinHook.consentConfirm')}
            </button>
          </div>
        </Dialog>
      )}

      {removeOpen && info && (
        <Dialog
          title={t('devinHook.removeTitle', { host: hostName })}
          onClose={() => {
            if (!busy) setRemoveOpen(false)
          }}
          busy={busy}
          icon={<ShieldCheck size={18} />}
        >
          <p className="lead">{t('devinHook.removeBody', { file, user: osUser })}</p>
          {dialogErr && (
            <p className="err" role="alert">
              {dialogErr}
            </p>
          )}
          <div className="dialog-actions">
            <button
              type="button"
              className="btn"
              disabled={busy}
              onClick={() => setRemoveOpen(false)}
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-danger"
              disabled={busy}
              onClick={() => void submitToggle(false)}
            >
              {t('devinHook.removeConfirm')}
            </button>
          </div>
        </Dialog>
      )}
    </section>
  )
}
