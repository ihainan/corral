import { useEffect, useState } from 'react'
import { RotateCw } from 'lucide-react'
import { t } from '../i18n'
import type { InputRejectedReason } from './connection'
import { appendUnsent, reconnectBannerModel } from './reconnectBanner'

export { appendUnsent }

export function formatUnsentPreview(raw?: string): string {
  if (!raw) return ''
  // Strip ANSI escape sequences and non-printable control chars, collapse whitespace.
  const cleaned = raw
    .replace(/\x1b\[[\x20-\x3f]*[\x40-\x7e]|\x1b./g, '')
    .replace(/[\r\n\t]+/g, ' ')
    .replace(/[\x00-\x1f\x7f]/g, '')
    .replace(/\s+/g, ' ')
    .trim()
  if (!cleaned) return ''
  const chars = Array.from(cleaned)
  if (chars.length <= 80) return cleaned
  return chars.slice(0, 80).join('') + '…'
}

export interface InputRejectedNoticeProps {
  reason?: InputRejectedReason
  unsent?: string
  unsentBytes?: number
  onDismiss: () => void
}

export function InputRejectedNotice({ reason, unsent, unsentBytes, onDismiss }: InputRejectedNoticeProps) {
  const preview = formatUnsentPreview(unsent)
  const generic = reason === 'unknown'
  const paneChanged = reason === 'pane_changed'
  const text = preview
    ? t(
        paneChanged
          ? 'term.inputNotSentPaneChangedPreview'
          : generic
            ? 'term.inputNotSentGenericPreview'
            : 'term.inputNotSentPreview',
        { preview },
      )
    : unsentBytes && unsentBytes > 0
      ? t(
          paneChanged
            ? 'term.inputNotSentPaneChangedBytes'
            : generic
              ? 'term.inputNotSentGenericBytes'
              : 'term.inputNotSentBytes',
          { bytes: unsentBytes },
        )
      : t(
          paneChanged
            ? 'term.inputNotSentPaneChanged'
            : generic
              ? 'term.inputNotSentGeneric'
              : 'term.inputNotSent',
        )
  return (
    <div className="host-input-rejected-banner" role="alert">
      <span className="host-input-rejected-msg">{text}</span>
      <button
        type="button"
        className="btn btn-ghost host-reconnect-btn host-input-rejected-close"
        onClick={onDismiss}
      >
        {t('common.close')}
      </button>
    </div>
  )
}

export interface ReconnectBannerProps {
  attempt: number
  nextRetryAt: number
  watch?: boolean
  inputNotSent?: boolean
  onRetryNow?: () => void | Promise<void>
  onEndSession?: () => void | Promise<void>
  nowMs?: number // optional override for deterministic tests
}

export function ReconnectBanner({ attempt, nextRetryAt, watch = false, inputNotSent = false, onRetryNow, onEndSession, nowMs }: ReconnectBannerProps) {
  const [tick, setTick] = useState(() => nowMs ?? Date.now())
  const [retrying, setRetrying] = useState(false)
  const [ending, setEnding] = useState(false)

  useEffect(() => {
    if (nowMs !== undefined) return
    setTick(Date.now())
    if (!nextRetryAt || nextRetryAt <= Date.now()) return
    const tm = window.setInterval(() => {
      const cur = Date.now()
      setTick(cur)
      if (cur >= nextRetryAt) window.clearInterval(tm)
    }, 500)
    return () => window.clearInterval(tm)
  }, [nextRetryAt, nowMs])

  const model = reconnectBannerModel({ attempt, nextRetryAt, nowMs: nowMs ?? tick })

  const handleRetry = async () => {
    if (!onRetryNow || retrying || ending) return
    setRetrying(true)
    try {
      await onRetryNow()
    } finally {
      setRetrying(false)
    }
  }

  const handleEnd = async () => {
    if (!onEndSession || ending) return
    setEnding(true)
    try {
      await onEndSession()
    } finally {
      setEnding(false)
    }
  }

  return (
    <div className="host-reconnect-banner" role="status" aria-live="polite">
      <span className="host-reconnect-msg">
        <RotateCw size={14} className="host-reconnect-icon" aria-hidden="true" />
        <span>{t(model.textKey, model.textParams)}</span>
      </span>
      {!watch && (onRetryNow || onEndSession) && (
        <span className="host-reconnect-actions">
          {onRetryNow && (
            <button
              type="button"
              className="btn btn-primary host-reconnect-btn"
              disabled={retrying || ending}
              onClick={() => void handleRetry()}
            >
              {t('term.retryNow')}
            </button>
          )}
          {onEndSession && (
            <button
              type="button"
              className="btn btn-ghost host-reconnect-btn"
              title={t('term.disconnectSessionHint')}
              disabled={ending}
              onClick={() => void handleEnd()}
            >
              {t('term.endSessionAction')}
            </button>
          )}
        </span>
      )}
      {inputNotSent && (
        <div className="host-reconnect-note" role="alert">
          {t('term.hostReconnectInputNotSent')}
        </div>
      )}
    </div>
  )
}
