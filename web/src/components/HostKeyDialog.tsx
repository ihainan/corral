import type { ReactNode } from 'react'
import { ShieldAlert, ShieldCheck } from 'lucide-react'
import { t } from '../i18n'
import { Dialog } from './ui'

export interface HostKeyConfirmProps {
  mode: 'first' | 'changed'
  hostName: string
  expected?: string
  got: string
  corraldEnabled?: boolean
  keepCorrald?: boolean
  onKeepCorraldChange?: (keep: boolean) => void
  busy?: boolean
  confirmDisabled?: boolean
  confirmLabel: string
  extra?: ReactNode
  onCancel: () => void
  onConfirm: () => void
  submitType?: 'button' | 'submit'
}

// Shared body for host fingerprint confirmation (first-use verification and
// changed-key rotation) across Connect, HostEdit Test/Save, and Herdr Install.
export function HostKeyConfirmBody({
  mode,
  hostName,
  expected,
  got,
  corraldEnabled,
  keepCorrald = true,
  onKeepCorraldChange,
  busy,
  confirmDisabled,
  confirmLabel,
  extra,
  onCancel,
  onConfirm,
  submitType = 'button',
}: HostKeyConfirmProps) {
  const isFirst = mode === 'first'
  return (
    <>
      <p className="lead">{t(isFirst ? 'hostkey.firstBody' : 'hostkey.body', { name: hostName })}</p>
      <dl className="hostkey-compare">
        {!isFirst && expected && (
          <>
            <dt>{t('hostkey.expected')}</dt>
            <dd className="mono">{expected}</dd>
          </>
        )}
        <dt>{t(isFirst ? 'hostkey.firstFingerprint' : 'hostkey.got')}</dt>
        <dd className="mono">{got}</dd>
      </dl>
      {!isFirst && corraldEnabled && onKeepCorraldChange && (
        <div className="alert-checks">
          <label>
            <input
              type="checkbox"
              checked={keepCorrald}
              disabled={busy}
              onChange={(e) => onKeepCorraldChange(e.target.checked)}
            />
            <span>
              {t('hostkey.keepCorrald')}
              <small>{t('hostkey.keepCorraldHint')}</small>
            </span>
          </label>
        </div>
      )}
      {extra}
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onCancel} disabled={busy}>
          {t('common.cancel')}
        </button>
        <button
          type={submitType}
          className={isFirst ? 'btn btn-primary' : 'btn btn-danger'}
          disabled={busy || confirmDisabled}
          onClick={submitType === 'button' ? onConfirm : undefined}
        >
          {confirmLabel}
        </button>
      </div>
    </>
  )
}

export function HostKeyDialog(props: HostKeyConfirmProps) {
  const isFirst = props.mode === 'first'
  return (
    <Dialog
      title={t(isFirst ? 'hostkey.firstTitle' : 'hostkey.title')}
      onClose={props.onCancel}
      busy={props.busy}
      icon={isFirst ? <ShieldCheck size={18} /> : <ShieldAlert size={18} />}
      tone={isFirst ? undefined : 'warn'}
    >
      <HostKeyConfirmBody {...props} submitType="button" />
    </Dialog>
  )
}
