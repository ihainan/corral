import { useEffect, useState } from 'react'
import { AlertCircle, Check, Copy, Loader2, RotateCcw, X } from 'lucide-react'
import { t, type I18nKey } from '../i18n'
import { canRetryError, formatSpeechLimit, formatSpeechTime } from './logic'
import type { DictationController } from './useDictation'

const BAR_WEIGHTS = [0.45, 0.78, 1.0, 0.72, 0.42]

function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
      : false,
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = () => setReduced(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return reduced
}

export interface DictationBarProps {
  dictation: DictationController
  isTouch?: boolean
  /** Render a single-line floating desktop capsule during normal recording/transcribing (default true when !isTouch). */
  floatingDesktop?: boolean
}

export function DictationBar({ dictation, isTouch, floatingDesktop }: DictationBarProps) {
  const { state } = dictation
  const reducedMotion = useReducedMotion()
  const [copied, setCopied] = useState(false)
  const confirmCancelTranscribe = state.phase === 'transcribing' && dictation.confirmDiscard

  useEffect(() => {
    setCopied(false)
  }, [state.phase, state.phase === 'pending' ? state.text : ''])

  const liveAnnouncement = (() => {
    switch (state.phase) {
      case 'starting':
        return t('speech.starting')
      case 'recording':
        return t('speech.recording')
      case 'transcribing':
        return t('speech.transcribing')
      case 'interrupted':
        return t('speech.interrupted', { time: formatSpeechTime(state.audio.durationMs) })
      case 'pending':
        return t('speech.pendingPrefix') + ' ' + state.text
      case 'error':
        return t(state.error.messageKey as I18nKey)
      case 'idle':
        if (state.inserted) return t('speech.inserted', { n: state.inserted.charCount })
        if (state.hintKey) return t(state.hintKey as I18nKey)
        return ''
      default:
        return ''
    }
  })()

  const showBar =
    state.phase === 'starting' ||
    state.phase === 'recording' ||
    state.phase === 'transcribing' ||
    state.phase === 'interrupted' ||
    state.phase === 'pending' ||
    state.phase === 'error' ||
    (state.phase === 'idle' && (!!state.inserted || !!state.hintKey))

  if (!showBar) {
    return <span className="sr-only" aria-live="polite">{liveAnnouncement}</span>
  }

  // Normalize RMS into a perceptual [0..1] display level.
  const normLevel = state.phase === 'recording'
    ? Math.max(0, Math.min(1, Math.pow(state.rms * 4.5, 0.72)))
    : 0
  const levelPct = Math.round(normLevel * 100)

  const useFloating = (floatingDesktop ?? true) && !isTouch
  const isFloatingCapsule =
    useFloating &&
    !dictation.replacePrompt &&
    (state.phase === 'starting' ||
      state.phase === 'recording' ||
      (state.phase === 'transcribing' && !confirmCancelTranscribe))
  const isFloatingExpanded = useFloating && !isFloatingCapsule

  return (
    <>
      <span className="sr-only" aria-live="polite">{liveAnnouncement}</span>
      <div
        className={
          'speech-bar' +
          (state.phase === 'recording' ? ' is-recording' : '') +
          (state.phase === 'error' ? ' is-error' : '') +
          (state.phase === 'pending' ? ' is-pending' : '') +
          (isFloatingCapsule ? ' is-floating-capsule' : '') +
          (isFloatingExpanded ? ' is-floating-expanded' : '')
        }
        role="region"
        aria-label={t('speech.mic')}
        data-speech-bar={state.phase}
        data-speech-layout={isFloatingCapsule ? 'capsule' : isFloatingExpanded ? 'expanded' : 'inline'}
      >
        {state.phase === 'starting' &&
          (isFloatingCapsule ? (
            <div className="speech-row speech-capsule-row">
              <button type="button" className="speech-act is-ghost speech-capsule-cancel" onClick={dictation.cancel}>
                <X size={14} aria-hidden="true" />
                <span>{t('speech.cancel')}</span>
              </button>
              <span className="speech-status speech-capsule-body">
                <Loader2 size={14} className="speech-spin" aria-hidden="true" />
                <span className="speech-label">{t('speech.starting')}</span>
              </span>
            </div>
          ) : (
            <div className="speech-row">
              <span className="speech-status">
                <Loader2 size={15} className="speech-spin" aria-hidden="true" />
                <span className="speech-label">{t('speech.starting')}</span>
              </span>
              <div className="speech-actions">
                <button type="button" className="speech-act is-ghost" onClick={dictation.cancel}>
                  {t('speech.cancel')}
                </button>
              </div>
            </div>
          ))}

        {state.phase === 'recording' && (() => {
          const remainSec = Math.max(0, Math.ceil(state.maxSeconds - state.elapsedMs / 1000))
          const meter = reducedMotion ? (
            <span className="speech-meter-text">{t('speech.levelPct', { n: levelPct })}</span>
          ) : (
            <span className="speech-meter" aria-hidden="true">
              {BAR_WEIGHTS.map((w, i) => {
                const scale = Math.max(0.22, Math.min(1, 0.22 + normLevel * 0.78 * w))
                return <span key={i} className="speech-meter-col" style={{ transform: `scaleY(${scale.toFixed(2)})` }} />
              })}
            </span>
          )
          if (isFloatingCapsule) {
            return (
              <div className="speech-row speech-capsule-row">
                <button type="button" className="speech-act is-ghost speech-capsule-cancel" onClick={dictation.cancel}>
                  <X size={14} aria-hidden="true" />
                  <span>{t('speech.cancel')}</span>
                </button>
                <span className="speech-status speech-capsule-body">
                  <span className="speech-dot" aria-hidden="true" />
                  {meter}
                  <span className="speech-capsule-status">{t('speech.listening')}</span>
                  <span className={'speech-timer' + (state.nearLimit ? ' is-warn' : '')}>
                    {formatSpeechTime(state.elapsedMs)}
                  </span>
                  {state.nearLimit && (
                    <span className="speech-near-limit">{t('speech.nearLimit', { s: remainSec })}</span>
                  )}
                </span>
                <button type="button" className="speech-act is-primary speech-capsule-done" onClick={dictation.finish}>
                  <Check size={14} aria-hidden="true" />
                  <span>{t('speech.done')}</span>
                </button>
              </div>
            )
          }
          return (
            <div className="speech-row">
              <span className="speech-status">
                <span className="speech-dot" aria-hidden="true" />
                {meter}
                <span className={'speech-timer' + (state.nearLimit ? ' is-warn' : '')}>
                  {formatSpeechTime(state.elapsedMs)} / {formatSpeechLimit(state.maxSeconds)}
                </span>
                {state.nearLimit && (
                  <span className="speech-near-limit">{t('speech.nearLimit', { s: remainSec })}</span>
                )}
              </span>
              <div className="speech-actions">
                <button type="button" className="speech-act is-ghost" onClick={dictation.cancel}>
                  {t('speech.cancel')}
                </button>
                <button type="button" className="speech-act is-primary" onClick={dictation.finish}>
                  {t('speech.done')}
                </button>
              </div>
            </div>
          )
        })()}

        {state.phase === 'transcribing' &&
          (isFloatingCapsule ? (
            <div className="speech-row speech-capsule-row">
              <button
                type="button"
                className="speech-act is-ghost speech-capsule-cancel"
                onClick={dictation.requestDiscard}
              >
                <X size={14} aria-hidden="true" />
                <span>{t('speech.cancel')}</span>
              </button>
              <span className="speech-status speech-capsule-body">
                <Loader2 size={14} className="speech-spin" aria-hidden="true" />
                <span className="speech-label">{t('speech.transcribing')}</span>
              </span>
            </div>
          ) : (
            <div className="speech-row is-wrap">
              <span className="speech-status">
                <Loader2 size={15} className="speech-spin" aria-hidden="true" />
                <span className="speech-label">
                  {confirmCancelTranscribe ? t('speech.cancelTranscribeWarn') : t('speech.transcribing')}
                </span>
              </span>
              <div className="speech-actions">
                {confirmCancelTranscribe ? (
                  <>
                    <button
                      type="button"
                      className="speech-act is-ghost"
                      onClick={dictation.cancelDiscard}
                    >
                      {t('speech.keepTranscribing')}
                    </button>
                    <button
                      type="button"
                      className="speech-act is-primary"
                      onClick={() => {
                        dictation.cancelDiscard()
                        dictation.cancel()
                      }}
                    >
                      {t('speech.confirmCancelTranscribe')}
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    className="speech-act is-ghost"
                    onClick={dictation.requestDiscard}
                  >
                    {t('speech.cancel')}
                  </button>
                )}
              </div>
            </div>
          ))}

        {state.phase === 'interrupted' && (
          <div className="speech-row is-wrap">
            <span className="speech-status">
              <AlertCircle size={15} className="speech-ic-warn" aria-hidden="true" />
              <span className="speech-label">
                {dictation.confirmDiscard ? t('speech.discardConfirmWarn') : t('speech.interrupted', { time: formatSpeechTime(state.audio.durationMs) })}
              </span>
            </span>
            <div className="speech-actions">
              {dictation.confirmDiscard ? (
                <>
                  <button type="button" className="speech-act is-ghost" onClick={dictation.cancelDiscard}>
                    {t('speech.keepRecording')}
                  </button>
                  <button type="button" className="speech-act is-primary" onClick={dictation.dismiss}>
                    {t('speech.confirmCancelTranscribe')}
                  </button>
                </>
              ) : (
                <>
                  <button type="button" className="speech-act is-ghost" onClick={dictation.requestDiscard}>
                    {t('speech.discard')}
                  </button>
                  <button type="button" className="speech-act is-primary" onClick={dictation.transcribeInterrupted}>
                    {t('speech.transcribe')}
                  </button>
                </>
              )}
            </div>
          </div>
        )}

        {state.phase === 'pending' && (
          <div className="speech-pending">
            <div className={'speech-pending-text' + (isFloatingExpanded ? ' is-fade-scroll' : '')} title={state.text}>
              <span className="speech-pending-prefix">{t('speech.pendingPrefix')}</span>
              <span>{state.text}</span>
            </div>
            {dictation.confirmDiscard ? (
              <div className="speech-row is-wrap" role="alert" data-speech-discard-warn="">
                <span className="speech-status is-multiline">
                  <AlertCircle size={15} className="speech-ic-warn" aria-hidden="true" />
                  <span className="speech-label">{t('speech.discardPendingWarn')}</span>
                </span>
                <div className="speech-actions">
                  <button type="button" className="speech-act is-ghost" onClick={dictation.cancelDiscard}>
                    {t('speech.keepTranscript')}
                  </button>
                  <button type="button" className="speech-act is-primary" onClick={dictation.dismiss}>
                    {t('speech.confirmCancelTranscribe')}
                  </button>
                </div>
              </div>
            ) : (
              <div className="speech-actions">
                <button type="button" className="speech-act is-primary" onClick={dictation.insertPending}>
                  {t('speech.insert')}
                </button>
                <button
                  type="button"
                  className="speech-act is-ghost"
                  onClick={() => {
                    void dictation.copyPending().then((ok) => {
                      if (ok) setCopied(true)
                    })
                  }}
                >
                  {copied ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                  <span>{copied ? t('speech.copied') : t('speech.copy')}</span>
                </button>
                <button type="button" className="speech-act is-ghost" onClick={dictation.requestDiscard}>
                  {t('speech.discard')}
                </button>
              </div>
            )}
          </div>
        )}

        {state.phase === 'error' && (
          <div className="speech-row is-wrap">
            <span className="speech-status is-multiline">
              <AlertCircle size={15} className="speech-ic-err" aria-hidden="true" />
              <span className="speech-err-text">
                {dictation.confirmDiscard && canRetryError(state) ? t('speech.discardConfirmWarn') : t(state.error.messageKey as I18nKey)}
              </span>
            </span>
            <div className="speech-actions">
              {dictation.confirmDiscard && canRetryError(state) ? (
                <>
                  <button type="button" className="speech-act is-ghost" onClick={dictation.cancelDiscard}>
                    {t('speech.keepRecording')}
                  </button>
                  <button type="button" className="speech-act is-primary" onClick={dictation.dismiss}>
                    {t('speech.confirmCancelTranscribe')}
                  </button>
                </>
              ) : (
                <>
                  {canRetryError(state) && (
                    <button type="button" className="speech-act is-primary" onClick={dictation.retry}>
                      <RotateCcw size={14} aria-hidden="true" />
                      <span>{t('speech.retry')}</span>
                    </button>
                  )}
                  <button
                    type="button"
                    className="speech-act is-ghost"
                    onClick={canRetryError(state) ? dictation.requestDiscard : dictation.dismiss}
                  >
                    {t('common.close')}
                  </button>
                </>
              )}
            </div>
          </div>
        )}

        {dictation.replacePrompt && (state.phase === 'interrupted' || state.phase === 'pending' || (state.phase === 'error' && canRetryError(state))) && (
          <div className="speech-row is-wrap" role="alert" data-speech-replace-warn="">
            <span className="speech-status is-multiline">
              <AlertCircle size={15} className="speech-ic-warn" aria-hidden="true" />
              <span className="speech-label">{t('speech.replaceWarn')}</span>
            </span>
            <div className="speech-actions">
              <button type="button" className="speech-act is-ghost" onClick={dictation.replaceAndRecord}>
                {t('speech.replaceRecord')}
              </button>
            </div>
          </div>
        )}

        {state.phase === 'idle' && state.inserted && (
          <div className="speech-row is-wrap">
            <span className="speech-status">
              <Check size={15} className="speech-ic-ok" aria-hidden="true" />
              <span className="speech-label">{t('speech.inserted', { n: state.inserted.charCount })}</span>
            </span>
            <div className="speech-actions">
              <button type="button" className="speech-act is-ghost" onClick={dictation.undoInsert}>
                {t('speech.undoInsert')}
              </button>
              {isTouch && (
                <button type="button" className="speech-act is-ghost" onClick={dictation.focusComposer}>
                  {t('speech.continueEditing')}
                </button>
              )}
              <button type="button" className="speech-act is-icon" onClick={dictation.dismiss} aria-label={t('common.close')}>
                <X size={15} aria-hidden="true" />
              </button>
            </div>
          </div>
        )}

        {state.phase === 'idle' && !state.inserted && state.hintKey && (
          <div className="speech-row">
            <span className="speech-status">
              <span className="speech-label">{t(state.hintKey as I18nKey)}</span>
            </span>
            <div className="speech-actions">
              <button type="button" className="speech-act is-icon" onClick={dictation.dismiss} aria-label={t('common.close')}>
                <X size={15} aria-hidden="true" />
              </button>
            </div>
          </div>
        )}
      </div>
    </>
  )
}
