import { Mic } from 'lucide-react'
import { Dialog } from '../components/ui'
import { t } from '../i18n'
import type { DictationController } from './useDictation'

export interface NoticeDialogProps {
  dictation: DictationController
}

export function SpeechNoticeDialog({ dictation }: NoticeDialogProps) {
  if (dictation.state.phase !== 'notice') return null
  const provider = dictation.state.providerLabel

  return (
    <Dialog
      title={t('speech.noticeTitle')}
      icon={<Mic size={18} />}
      onClose={dictation.cancelNotice}
      className="speech-notice-dialog"
    >
      <p className="speech-notice-body">{t('speech.noticeBody', { provider })}</p>
      <div className="dialog-actions speech-notice-actions">
        <button type="button" className="btn btn-ghost speech-notice-btn" onClick={dictation.cancelNotice}>
          {t('speech.noticeCancel')}
        </button>
        <button type="button" className="btn btn-primary speech-notice-btn" onClick={dictation.confirmNotice}>
          {t('speech.noticeStart')}
        </button>
      </div>
    </Dialog>
  )
}
