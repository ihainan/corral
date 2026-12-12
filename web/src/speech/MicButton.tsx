import { Loader2, Mic, Square } from 'lucide-react'
import { t } from '../i18n'
import type { DictationController } from './useDictation'

export interface MicButtonProps {
  dictation: DictationController
  isTouch?: boolean
  disabled?: boolean
}

export function MicButton({ dictation, isTouch, disabled }: MicButtonProps) {
  if (!dictation.visible) return null

  const { state, config } = dictation
  const recording = state.phase === 'recording'
  const starting = state.phase === 'starting'
  const transcribing = state.phase === 'transcribing'
  const notice = state.phase === 'notice'

  const provider = config.provider_label || config.model
  const baseLabel = recording
    ? t('speech.stop')
    : transcribing
      ? t('speech.transcribing')
      : starting
        ? t('speech.starting')
        : t('speech.mic')

  const shortcutHint = !isTouch && !recording && !transcribing && !starting
    ? t('speech.micTip', { shortcut: 'Ctrl+Shift+Space' })
    : baseLabel
  const tooltip = provider && !recording && !transcribing && !starting
    ? `${shortcutHint}\n${t('speech.micTipProvider', { provider })}`
    : shortcutHint

  const cls =
    'speech-mic-btn' +
    (recording ? ' is-recording' : '') +
    (starting || transcribing ? ' is-busy' : '') +
    (notice ? ' is-notice' : '')

  return (
    <button
      type="button"
      className={cls}
      data-speech-mic=""
      data-speech-phase={state.phase}
      disabled={disabled || transcribing}
      aria-label={baseLabel}
      aria-pressed={recording || notice}
      aria-busy={starting || transcribing}
      title={tooltip}
      // Prevent focus loss so the textarea preserves cursor selection when initiating dictation.
      onMouseDown={(e) => e.preventDefault()}
      onClick={() => dictation.toggle()}
    >
      <span className="speech-mic-face" aria-hidden="true">
        {transcribing || starting ? (
          <Loader2 size={16} className="speech-spin" />
        ) : recording ? (
          <Square size={12} fill="currentColor" strokeWidth={0} />
        ) : (
          <Mic size={17} strokeWidth={1.9} />
        )}
      </span>
    </button>
  )
}
