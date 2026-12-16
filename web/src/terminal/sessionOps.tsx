import { useState, type FormEvent } from 'react'
import { Archive, SquarePlus, TextCursorInput } from 'lucide-react'
import { ApiError, errorText } from '../api'
import { t } from '../i18n'
import { Dialog } from '../components/ui'
import { normalizeSendText } from './sendText'
import { viewRefusal } from './sendView'

// Claude Code's own commands on its session, from the conversation's menu:
// compact it (with what to keep, if said), rename it, start anew (/clear).
// Sent only while it is idle (the gateway checks on the host). A Codex's:
// compact it (/compact, nothing to say with it), start anew (/new).
export type SessionOp = 'compact' | 'rename' | 'clear'

export function SessionOpDialog({ op, name, codex, onSend, onClose, onShowTerminal }: { op: SessionOp; name?: string; codex?: boolean; onSend: (text: string) => Promise<unknown>; onClose: () => void; onShowTerminal: () => void }) {
  const [text, setText] = useState(op === 'rename' ? (name ?? '') : '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // (Typed into its input, not sent: what is there now is for the terminal to see to, not to be typed again.)
  const [left, setLeft] = useState(false)
  const line = normalizeSendText(text).replace(/\s+/g, ' ').trim()
  // (A Codex's: /compact takes nothing more; /rename its thread's name, as Claude Code's.)
  const command = op === 'rename' ? '/rename ' + line : codex ? (op === 'compact' ? '/compact' : '/new') : op === 'compact' ? (line ? '/compact ' + line : '/compact') : '/clear'
  const body = codex && op !== 'rename' ? (op === 'compact' ? t('ops.compact.bodyCodex') : t('ops.clear.bodyCodex')) : t(op === 'rename' && codex ? 'ops.rename.bodyCodex' : `ops.${op}.body`)
  const ready = op !== 'rename' || !!line
  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!ready || busy || left) return
    setBusy(true)
    setError('')
    try {
      await onSend(command)
      onClose()
    } catch (err) {
      // (Refused before anything was typed: tried again at will; else what
      // became of it is for the terminal to tell.)
      const refused = err instanceof ApiError && err.code !== 'typed_not_sent' && err.code !== 'typed_other_view' && err.code !== 'typed_check_failed' && ([400, 403, 404, 409, 429].includes(err.status) || (err.status === 502 && (err.code === 'host_error' || err.code === 'send_failed' || err.code === 'no_screen')))
      if (!refused) {
        setLeft(true)
        setError(
          err instanceof ApiError && err.code === 'typed_other_view'
            ? t('convo.err.typedOtherView')
            : err instanceof ApiError && err.code === 'typed_check_failed'
              ? t(err.extra.stage === 'after_enter' ? 'error.typed_check_failed_after_enter' : 'error.typed_check_failed')
              : t(err instanceof ApiError && err.code === 'typed_not_sent' ? 'ops.typedNotSent' : 'ops.unsure'),
        )
        setBusy(false)
        return
      }
      setError((err instanceof ApiError && err.code === 'box_draft' && t('convo.err.boxDraft', { draft: String(err.extra.draft ?? '') })) || (err instanceof ApiError && viewRefusal(err.code)) || (err instanceof ApiError && err.code === 'agent_busy' ? t('ops.notIdle') : err instanceof ApiError && err.code === 'agent_waiting' ? t('ops.waits') : errorText(err)))
      setBusy(false)
    }
  }
  const close = () => !busy && onClose()
  return (
    <Dialog title={t(`ops.${op}.title`)} onClose={close} busy={busy} icon={op === 'compact' ? <Archive size={18} /> : op === 'rename' ? <TextCursorInput size={18} /> : <SquarePlus size={18} />}>
      <form className="form" onSubmit={submit}>
        <p className="lead">{body}</p>
        {op !== 'clear' && (!codex || op === 'rename') && (
          <input
            className="input"
            value={text}
            maxLength={op === 'rename' ? 80 : 500}
            placeholder={t(`ops.${op}.placeholder`)}
            aria-label={t(`ops.${op}.placeholder`)}
            autoFocus
            autoComplete="off"
            onChange={(e) => setText(e.target.value)}
          />
        )}
        {error && <p className="err">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            {t('common.cancel')}
          </button>
          {left ? (
            <button type="button" className="btn btn-primary" onClick={onShowTerminal}>
              {t('convo.showTerminal')}
            </button>
          ) : (
            <button type="submit" className={'btn ' + (op === 'clear' ? 'btn-danger' : 'btn-primary')} disabled={busy || !ready}>
              {t(`ops.${op}.confirm`)}
            </button>
          )}
        </div>
      </form>
    </Dialog>
  )
}
