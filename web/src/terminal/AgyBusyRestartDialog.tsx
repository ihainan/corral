import { TriangleAlert } from 'lucide-react'
import { Dialog } from '../components/ui'
import { t } from '../i18n'
import type { RestartBusyConfirmExtra } from './quotaPlan'

export interface AgyBusyRestartDialogProps {
  extra: RestartBusyConfirmExtra
  targetAccount: string
  restartSharedServer: boolean
  restarting: boolean
  onToggleRestartShared: (checked: boolean) => void
  onWaitIdle: () => void
  onForceRestart: () => void
  onClose: () => void
}

export function AgyBusyRestartDialog({
  extra,
  restartSharedServer,
  restarting,
  onToggleRestartShared,
  onWaitIdle,
  onForceRestart,
  onClose,
}: AgyBusyRestartDialogProps) {
  const hasActiveLocalWork = Boolean(
    extra.turn_active || (extra.active_subagents ?? 0) > 0 || (extra.bg_cmds ?? 0) > 0,
  )
  const sharedTurns = extra.shared_server_active_turns ?? 0
  return (
    <Dialog
      title={t('convo.agyAcct.busyTitle')}
      icon={<TriangleAlert size={16} />}
      tone="warn"
      compact
      busy={restarting}
      className="agy-busy-guard-dialog"
      onClose={onClose}
    >
      <p className="hint">{t('convo.agyAcct.busyIntro')}</p>
      <ul className="agy-busy-guard-list">
        {extra.turn_active && <li>{t('convo.agyAcct.busyTurn')}</li>}
        {(extra.active_subagents ?? 0) > 0 && (
          <li>{t('convo.agyAcct.busySubagents', { n: extra.active_subagents! })}</li>
        )}
        {(extra.bg_cmds ?? 0) > 0 && <li>{t('convo.agyAcct.busyBgCmds', { n: extra.bg_cmds! })}</li>}
        {extra.shared_server && <li>{t('convo.agyAcct.busySharedServer')}</li>}
        {extra.shared_server && sharedTurns > 0 && (
          <li>{t('convo.agyAcct.busySharedServerTurns', { n: sharedTurns })}</li>
        )}
      </ul>
      {extra.shared_server && (
        <div className="agy-busy-guard-shared">
          <label className="agy-busy-guard-check">
            <input
              type="checkbox"
              checked={restartSharedServer}
              disabled={restarting}
              onChange={(e) => onToggleRestartShared(e.target.checked)}
            />
            <span>{t('convo.agyAcct.restartSharedCheck')}</span>
          </label>
          {sharedTurns > 0 && (
            <p className="agy-busy-guard-warn">{t('convo.agyAcct.restartSharedWarn', { n: sharedTurns })}</p>
          )}
        </div>
      )}
      <div className="dialog-actions">
        <button type="button" className="btn" disabled={restarting} onClick={onClose}>
          {t('common.cancel')}
        </button>
        {hasActiveLocalWork && (
          <button type="button" className="btn btn-primary" disabled={restarting} onClick={onWaitIdle}>
            {t('convo.agyAcct.waitIdleBtn')}
          </button>
        )}
        <button
          type="button"
          className="btn btn-danger"
          disabled={restarting}
          aria-busy={restarting || undefined}
          onClick={onForceRestart}
        >
          {restarting ? t('convo.agyAcct.restarting') : t('convo.agyAcct.forceRestartBtn')}
        </button>
      </div>
    </Dialog>
  )
}
