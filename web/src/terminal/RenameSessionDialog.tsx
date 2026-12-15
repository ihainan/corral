import { useState, type FormEvent } from 'react'
import { TextCursorInput } from 'lucide-react'
import { api, ApiError, choiceOf, errorText, type SessionInfo } from '../api'
import { t } from '../i18n'
import { local } from '../storage'
import { Dialog, Field, useToast } from '../components/ui'
import { notifySessionRenamed, tmuxNormalizedPreview, validateDisplaySessionName, validateTmuxSessionName } from './sessionRenamePolicy'

function initialNameOf(s: SessionInfo): string {
  if (s.persistence === 'tmux') return s.mux_session ?? ''
  if (s.display_name) return s.display_name
  if (s.persistence === 'herdr') return s.mux_session && s.mux_session !== 'default' ? s.mux_session : ''
  return ''
}

export function RenameSessionDialog({
  session,
  onRenamed,
  onClose,
}: {
  session: SessionInfo
  onRenamed?: (updated: SessionInfo) => void
  onClose: () => void
}) {
  const toast = useToast()
  const isTmux = session.persistence === 'tmux'
  const isHerdr = session.persistence === 'herdr'
  const [name, setName] = useState(() => initialNameOf(session))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const validate = (raw: string): string => {
    const err = isTmux ? validateTmuxSessionName(raw) : validateDisplaySessionName(raw)
    if (!err) return ''
    if (err === 'empty') return t('sessionRename.empty')
    if (err === 'too_long') return t(isTmux ? 'sessionRename.tooLongTmux' : 'sessionRename.tooLong')
    if (err === 'has_hash') return t('sessionRename.tmuxNoHash')
    if (err === 'trailing_semicolon') return t('sessionRename.tmuxNoTrailingSemicolon')
    return t(isTmux ? 'sessionRename.invalidTmux' : 'sessionRename.invalidDisplay')
  }
  const savePreview = isTmux && !error ? tmuxNormalizedPreview(name) : null

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    const value = isTmux ? name : name.trim()
    const bad = validate(value)
    if (bad) {
      setError(bad)
      return
    }
    setBusy(true)
    setError('')
    try {
      const updated = await api<SessionInfo>('PUT', `/api/sessions/${encodeURIComponent(session.id)}/name`, { name: value })
      const c = choiceOf(updated)
      if (c) local.set('corral.sessOpen.' + updated.id, JSON.stringify(c))
      const tmuxSocket = updated.tmux_socket ?? session.tmux_socket
      const tmuxSessionId =
        updated.tmux_session_id ||
        (updated.meta?.t === 'tmux' ? updated.meta.session_id : '') ||
        session.tmux_session_id ||
        (session.meta?.t === 'tmux' ? session.meta.session_id : '') ||
        ''
      // Update OpenPicker's remembered choice if it pointed at the old tmux session.
      if (isTmux && session.mux_session && updated.mux_session && session.mux_session !== updated.mux_session) {
        const lastKey = 'corral.lastOpen.' + session.host_id
        try {
          const prev = JSON.parse(local.get(lastKey) ?? 'null') as { kind?: string; name?: string; tmux_socket?: string } | null
          if (
            prev?.kind === 'tmux' &&
            prev.name === session.mux_session &&
            (prev.tmux_socket === undefined || prev.tmux_socket === (tmuxSocket ?? ''))
          ) {
            local.set(lastKey, JSON.stringify({ kind: 'tmux', name: updated.mux_session }))
          }
        } catch {
          /* ignore */
        }
      }
      const tmuxSocketPath =
        (updated.meta?.t === 'tmux' ? updated.meta.socket_path : '') ||
        (session.meta?.t === 'tmux' ? session.meta.socket_path : '') ||
        ''
      const tmuxServerPid =
        (updated.meta?.t === 'tmux' ? updated.meta.server_pid : '') ||
        (session.meta?.t === 'tmux' ? session.meta.server_pid : '') ||
        ''
      notifySessionRenamed({
        id: updated.id,
        host_id: updated.host_id,
        persistence: updated.persistence,
        ...(tmuxSocket !== undefined ? { tmuxSocket } : {}),
        ...(tmuxSocketPath ? { tmuxSocketPath } : {}),
        ...(tmuxServerPid ? { tmuxServerPid } : {}),
        ...(tmuxSessionId ? { tmuxSessionId } : {}),
        oldMuxSession: session.mux_session ?? '',
        newMuxSession: updated.mux_session ?? '',
        oldDisplayName: session.display_name ?? '',
        newDisplayName: updated.display_name ?? '',
      })
      onRenamed?.(updated)
      toast(t('sessionRename.done'))
      onClose()
    } catch (err) {
      if (err instanceof ApiError && err.code === 'session_name_taken') setError(t('error.session_name_taken'))
      else if (err instanceof ApiError && err.code === 'invalid_session_name') {
        if (err.extra.reason === 'tmux_hash') setError(t('sessionRename.tmuxNoHash'))
        else if (err.extra.reason === 'tmux_trailing_semicolon') setError(t('sessionRename.tmuxNoTrailingSemicolon'))
        else setError(t(isTmux ? 'sessionRename.invalidTmux' : 'sessionRename.invalidDisplay'))
      } else if (err instanceof ApiError && err.code === 'session_not_found') setError(t('error.session_not_found'))
      else setError(errorText(err))
      setBusy(false)
    }
  }

  return (
    <Dialog title={t('sessionRename.title')} onClose={() => !busy && onClose()} icon={<TextCursorInput size={18} />}>
      <form className="form" onSubmit={submit}>
        {isHerdr && <p className="hint">{t('sessionRename.herdrNote')}</p>}
        <Field
          label={t('sessionRename.label')}
          htmlFor="session-rename-input"
          hint={savePreview ? t('sessionRename.willSaveAs', { name: savePreview }) : isTmux ? t('sessionRename.tmuxHint') : undefined}
          error={error}
        >
          <input
            id="session-rename-input"
            className="input"
            type="text"
            maxLength={isTmux ? 256 : 64}
            autoComplete="off"
            spellCheck={false}
            autoFocus
            value={name}
            disabled={busy}
            placeholder={t('sessionRename.placeholder')}
            onChange={(e) => {
              setName(e.target.value)
              if (error) setError('')
            }}
          />
        </Field>
        <div className="dialog-actions">
          <button type="button" className="btn" disabled={busy} onClick={onClose}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || !name.trim()}>
            {t(busy ? 'common.saving' : 'common.save')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
