import { useState } from 'react'
import { TriangleAlert } from 'lucide-react'
import { api, errorText, type SessionInfo } from '../api'
import { Dialog } from '../components/ui'
import { t } from '../i18n'
import { endSessionConfirmInfo, endSessionEndpoint, isNotConnectedEndError } from './endSessionPolicy'

// Confirmation dialog for ending a remote tmux/herdr session.
// If the host connection is down (either known upfront or returned as 409
// `not_connected`), explains that the remote session cannot be ended and offers
// a "Close tab only" fallback instead of pretending the remote session stopped.
export function EndSessionConfirm(props: {
  session: SessionInfo
  all: SessionInfo[]
  onClose: () => void
  onEnded: () => void
}) {
  const { session, all, onClose, onEnded } = props
  const meta = endSessionConfirmInfo(session, all)
  const [busy, setBusy] = useState(false)
  const [disconnected, setDisconnected] = useState(session.state !== 'running')
  const [error, setError] = useState(session.state !== 'running' ? t('error.not_connected') : '')
  const close = () => !busy && onClose()

  const runEnd = async () => {
    setBusy(true)
    setError('')
    try {
      const req = endSessionEndpoint(session.id)
      await api(req.method, req.path)
      onEnded()
      onClose()
    } catch (e: any) {
      if (isNotConnectedEndError(e)) setDisconnected(true)
      setError(typeof e?.human === 'string' ? e.human : errorText(e))
      setBusy(false)
    }
  }

  const runCloseTabOnly = async () => {
    setBusy(true)
    setError('')
    try {
      await api('DELETE', '/api/sessions/' + session.id)
      onEnded()
      onClose()
    } catch (e: any) {
      setError(typeof e?.human === 'string' ? e.human : errorText(e))
      setBusy(false)
    }
  }

  return (
    <Dialog title={t('tabs.endSessionTitle', { name: meta.name })} onClose={close} busy={busy} icon={<TriangleAlert size={18} />} tone="danger">
      <p className="lead">{t(meta.bodyKey, { host: meta.host, kind: meta.kind, name: meta.name, n: meta.agents ?? 0 })}</p>
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
        {disconnected && (
          <button className="btn" onClick={runCloseTabOnly} disabled={busy}>
            {t('tabs.closeTabOnly')}
          </button>
        )}
        <button className="btn btn-danger" onClick={runEnd} disabled={busy || disconnected}>
          {t('tabs.endSessionConfirm')}
        </button>
      </div>
    </Dialog>
  )
}
