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
  keepCorrald?: boolean | null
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
  keepCorrald = null,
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
  const needCorraldChoice = !isFirst && !!corraldEnabled && !!onKeepCorraldChange
  const choiceMissing = needCorraldChoice && keepCorrald === null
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
      {needCorraldChoice && (
        <div className="hostkey-corrald-choice" role="radiogroup" aria-label={t('hostkey.corraldChoiceTitle')}>
          <p className="hostkey-corrald-title">{t('hostkey.corraldChoiceTitle')}</p>
          <label className={'hostkey-radio-card' + (keepCorrald === false ? ' is-selected' : '')}>
            <input
              type="radio"
              name="hostkey-corrald-policy"
              value="freeze"
              checked={keepCorrald === false}
              disabled={busy}
              onChange={() => onKeepCorraldChange(false)}
            />
            <span className="hostkey-radio-text">
              <strong>{t('hostkey.freezeCorrald')}</strong>
              <small>{t('hostkey.freezeCorraldHint')}</small>
            </span>
          </label>
          <label className={'hostkey-radio-card' + (keepCorrald === true ? ' is-selected' : '')}>
            <input
              type="radio"
              name="hostkey-corrald-policy"
              value="rebind"
              checked={keepCorrald === true}
              disabled={busy}
              onChange={() => onKeepCorraldChange(true)}
            />
            <span className="hostkey-radio-text">
              <strong>{t('hostkey.rebindCorrald')}</strong>
              <small>{t('hostkey.rebindCorraldHint')}</small>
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
          disabled={busy || confirmDisabled || choiceMissing}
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
