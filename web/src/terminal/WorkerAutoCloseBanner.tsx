import { Clock, Loader2 } from 'lucide-react'
import { t } from '../i18n'
import { formatWorkerSplitCountdown } from './workerSplitAutoClose'

export interface WorkerAutoCloseBannerProps {
  mode: 'running' | 'countdown' | 'suspended'
  remainingMs?: number | null
  onKeepOpen: () => void
  onCloseNow?: () => void
  className?: string
}

// Compact 28px desktop (>=40px touch) secondary split banner showing auto-close
// intent while a subagent worker is running, and a live countdown once settled.
export function WorkerAutoCloseBanner({
  mode,
  remainingMs,
  onKeepOpen,
  onCloseNow,
  className,
}: WorkerAutoCloseBannerProps) {
  if (mode === 'suspended') return null

  const isCountdown = mode === 'countdown'
  const countdownText = isCountdown ? formatWorkerSplitCountdown(remainingMs ?? 0) : ''

  return (
    <div
      className={
        'worker-autoclose-banner' +
        (isCountdown ? ' is-countdown' : ' is-running') +
        (className ? ' ' + className : '')
      }
      role="status"
      aria-label={t('workerSplit.region')}
      data-worker-autoclose={mode}
    >
      <span className="worker-autoclose-lead">
        {isCountdown ? (
          <Clock size={13} className="worker-autoclose-ic" aria-hidden="true" />
        ) : (
          <Loader2 size={13} className="worker-autoclose-spin" aria-hidden="true" />
        )}
        <span className="worker-autoclose-text">
          {isCountdown
            ? t('workerSplit.countdownHint', { time: countdownText })
            : t('workerSplit.runningHint')}
        </span>
      </span>
      <div className="worker-autoclose-acts">
        <button type="button" className="worker-autoclose-btn is-keep" onClick={onKeepOpen}>
          {t('workerSplit.keepOpen')}
        </button>
        {isCountdown && onCloseNow && (
          <button type="button" className="worker-autoclose-btn is-close" onClick={onCloseNow}>
            {t('workerSplit.closeNow')}
          </button>
        )}
      </div>
    </div>
  )
}
