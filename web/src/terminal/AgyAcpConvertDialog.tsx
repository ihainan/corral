import { TriangleAlert } from 'lucide-react'
import { Dialog } from '../components/ui'
import { t } from '../i18n'

export interface AgyConvertBusyDetails {
  targetMode: 'acp' | 'terminal'
  confirmBusyToken: string
  turnActive?: boolean
  pendingPermissions?: number
  activeSubagents?: number
  bgCmds?: number
}

export function AgyAcpConvertDialog({
  details,
  busy,
  error,
  onConfirm,
  onClose,
}: {
  details: AgyConvertBusyDetails
  busy: boolean
  error?: string
  onConfirm: () => void
  onClose: () => void
}) {
  const title = t(
    details.targetMode === 'terminal' ? 'convo.acp.convertToTerminalTitle' : 'convo.acp.convertToAcpTitle',
  )
  const extras: string[] = []
  if (details.turnActive) {
    extras.push(t('convo.acp.busyTurnActive'))
  }
  if (details.activeSubagents && details.activeSubagents > 0) {
    extras.push(t('convo.acp.busySubagents', { n: details.activeSubagents }))
  }
  if (details.bgCmds && details.bgCmds > 0) {
    extras.push(t('convo.acp.busyBgCmds', { n: details.bgCmds }))
  }
  if (details.pendingPermissions && details.pendingPermissions > 0) {
    extras.push(t('convo.acp.busyPermissions', { n: details.pendingPermissions }))
  }

  return (
    <Dialog title={title} onClose={() => !busy && onClose()} busy={busy} dialogProps={{ role: 'alertdialog' }}>
      <div className="acp-convert-warn">
        <TriangleAlert size={18} aria-hidden="true" className="acp-convert-warn-ic" />
        <div className="acp-convert-warn-body">
          <p>{t('convo.acp.busyConvertWarning')}</p>
          {extras.length > 0 && <p className="hint">{extras.join(' · ')}</p>}
        </div>
      </div>
      {error && (
        <p className="err" role="alert">
          {error}
        </p>
      )}
      <div className="dialog-actions">
        <button type="button" className="btn btn-ghost" disabled={busy} onClick={onClose}>
          {t('common.cancel')}
        </button>
        <button
          type="button"
          className="btn btn-danger"
          disabled={busy}
          aria-busy={busy || undefined}
          onClick={onConfirm}
        >
          {busy ? t('convo.acp.converting') : t('convo.acp.confirmBusyConvert')}
        </button>
      </div>
    </Dialog>
  )
}
