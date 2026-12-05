import { useState } from 'react'
import { TriangleAlert } from 'lucide-react'
import { api, errorText, type SessionInfo } from '../api'
import { Dialog, useToast } from '../components/ui'
import { t } from '../i18n'
import { endRemoteSessionKeys, endSessionConfirmInfo, endSessionEndpoint, isNotConnectedEndError } from './endSessionPolicy'

// Confirmation dialog for ending a remote tmux/herdr session.
// If the host connection is down (either known upfront or returned as 409
// `not_connected`), explains that the remote session cannot be ended and offers
// a "Disconnect only" fallback instead of pretending the remote session stopped.
export function EndSessionConfirm(props: {
  session: SessionInfo
  all: SessionInfo[]
  onClose: () => void
  onEnded: () => void
}) {
  const { session, all, onClose, onEnded } = props
  const toast = useToast()
  const meta = endSessionConfirmInfo(session, all)
  const keys = endRemoteSessionKeys(meta.kind)
  const [busy, setBusy] = useState<'end' | 'disconnect' | null>(null)
  const [disconnected, setDisconnected] = useState(session.state !== 'running')
  const [error, setError] = useState(session.state !== 'running' ? t('error.not_connected') : '')
  const close = () => !busy && onClose()

  const runEnd = async () => {
    setBusy('end')
    setError('')
    try {
      const req = endSessionEndpoint(session.id)
      const res = await api<{ ok?: boolean; status?: string }>(req.method, req.path)
      toast(t(res?.status === 'dispatched' ? keys.dispatchedKey : keys.doneKey))
      onEnded()
      onClose()
    } catch (e: any) {
      if (isNotConnectedEndError(e)) setDisconnected(true)
      setError(typeof e?.human === 'string' ? e.human : errorText(e))
      setBusy(null)
    }
  }

  const runCloseTabOnly = async () => {
    setBusy('disconnect')
    setError('')
    try {
      await api('DELETE', '/api/sessions/' + session.id)
      onEnded()
      onClose()
    } catch (e: any) {
      setError(typeof e?.human === 'string' ? e.human : errorText(e))
      setBusy(null)
    }
  }

  return (
    <Dialog
      title={t(keys.titleKey, { name: meta.name })}
      sub={meta.host || undefined}
      onClose={close}
      busy={busy !== null}
      icon={<TriangleAlert size={18} />}
      tone="danger"
    >
      <p className="lead">{t(meta.bodyKey, { host: meta.host, kind: meta.kind, name: meta.name, n: meta.agents ?? 0 })}</p>
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button className="btn" onClick={close} disabled={busy !== null}>{t('common.cancel')}</button>
        {disconnected && (
          <button className="btn" onClick={runCloseTabOnly} disabled={busy !== null}>
            {t('tabs.closeTabOnly')}
          </button>
        )}
        <button className="btn btn-danger" onClick={runEnd} disabled={busy !== null || disconnected}>
          {busy === 'end' ? t('tabs.stoppingSession') : t(keys.confirmKey)}
        </button>
      </div>
    </Dialog>
  )
}
