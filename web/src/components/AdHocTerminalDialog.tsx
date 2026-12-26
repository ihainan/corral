import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError, errorText, type KeyCred, type SessionInfo } from '../api'
import { estimateSize } from '../connect'
import { t } from '../i18n'
import { navigate } from '../router'
import { Dialog, Field } from './ui'
import { HostKeyDialog } from './HostKeyDialog'
import { formatKeyOptionLabel, hostFormErrors, parseHostAddressInput } from '../pages/pageText'

export const OPEN_ADHOC_TERMINAL = 'corral:open-adhoc-terminal'

export function openAdHocTerminalDialog() {
  window.dispatchEvent(new Event(OPEN_ADHOC_TERMINAL))
}

export function AdHocTerminalHost() {
  const [open, setOpen] = useState(false)
  useEffect(() => {
    const onOpen = () => setOpen(true)
    window.addEventListener(OPEN_ADHOC_TERMINAL, onOpen)
    return () => window.removeEventListener(OPEN_ADHOC_TERMINAL, onOpen)
  }, [])
  if (!open) return null
  return <AdHocTerminalDialog onClose={() => setOpen(false)} />
}

export function AdHocTerminalDialog({ onClose }: { onClose: () => void }) {
  const [address, setAddress] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('')
  const [auth, setAuth] = useState<'password' | 'key'>('password')
  const [password, setPassword] = useState('')
  const [credentialId, setCredentialId] = useState<number | null>(null)
  const [keys, setKeys] = useState<KeyCred[]>([])
  const [busy, setBusy] = useState(false)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [hostKeyPrompt, setHostKeyPrompt] = useState<{
    mode: 'first' | 'changed'
    fingerprint: string
    expected?: string
    payload: Record<string, unknown>
  } | null>(null)

  useEffect(() => {
    let live = true
    api<KeyCred[]>('GET', '/api/credentials')
      .then((list) => {
        if (!live || !Array.isArray(list)) return
        setKeys(list)
        if (list.length > 0) setCredentialId((cur) => cur ?? list[0].id)
      })
      .catch(() => {})
    return () => {
      live = false
    }
  }, [])

  const submitAdhoc = async (acceptFingerprint?: string, existingPayload?: Record<string, unknown>) => {
    if (busy) return
    let payload = existingPayload
    if (!payload) {
      const parsed = parseHostAddressInput(address)
      const addr = parsed.address.trim()
      const effPort = parsed.port || port.trim() || '22'
      const effUser = parsed.username || username.trim()
      const found = hostFormErrors({
        name: addr,
        address: addr,
        port: effPort,
        username: effUser,
        auth,
        credentialId: auth === 'key' ? credentialId : null,
        password: auth === 'password' ? password : '',
        hadPassword: false,
        tmuxSocket: '',
      })
      if (found.length > 0) {
        setErrors(Object.fromEntries(found.map(([f, k]) => [f, t(k)])))
        return
      }
      payload = {
        address: addr,
        port: Number(effPort) || 22,
        username: effUser,
        auth,
        ...(auth === 'password' ? { password } : { credential_id: credentialId }),
        ...estimateSize(),
      }
    }
    setBusy(true)
    setErrors({})
    try {
      const res = await api<SessionInfo | { hostkey: { fingerprint: string } }>(
        'POST',
        '/api/adhoc/sessions',
        { ...payload, ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}) },
        { timeoutMs: 30000 },
      )
      if ('hostkey' in res && res.hostkey?.fingerprint) {
        setHostKeyPrompt({ mode: 'first', fingerprint: res.hostkey.fingerprint, payload })
        return
      }
      if ('id' in res && res.id) {
        setPassword('')
        onClose()
        navigate('/t/' + res.id)
      }
    } catch (err) {
      if (err instanceof ApiError && (err.code === 'host_key_unknown' || err.code === 'host_key_changed')) {
        const fp =
          typeof err.extra?.got === 'string'
            ? err.extra.got
            : typeof err.extra?.fingerprint === 'string'
              ? err.extra.fingerprint
              : ''
        const expected = typeof err.extra?.expected === 'string' ? err.extra.expected : undefined
        if (fp) {
          setHostKeyPrompt({
            mode: err.code === 'host_key_changed' ? 'changed' : 'first',
            fingerprint: fp,
            expected,
            payload,
          })
          return
        }
      }
      setErrors({ '': errorText(err) })
    } finally {
      setBusy(false)
    }
  }

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    void submitAdhoc()
  }

  return (
    <>
      <Dialog title={t('host.adhocTitle')} onClose={onClose} busy={busy}>
        <p className="hint">{t('host.adhocSub')}</p>
        <form className="form" onSubmit={onSubmit} noValidate>
          <Field label={t('host.address')} error={errors.address}>
            <input
              className="input"
              value={address}
              onChange={(e) => setAddress(e.target.value)}
              placeholder="10.0.0.10"
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              disabled={busy}
            />
          </Field>
          <div className="form-row">
            <Field label={t('host.username')} error={errors.username}>
              <input
                className="input"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="ubuntu"
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                disabled={busy}
              />
            </Field>
            <Field label={t('host.port')} error={errors.port}>
              <input
                className="input"
                value={port}
                onChange={(e) => setPort(e.target.value)}
                inputMode="numeric"
                disabled={busy}
              />
            </Field>
          </div>
          <Field label={t('host.auth')}>
            <div className="seg" role="radiogroup" aria-label={t('host.auth')}>
              <button
                type="button"
                role="radio"
                aria-checked={auth === 'password'}
                className={auth === 'password' ? 'is-on' : ''}
                onClick={() => setAuth('password')}
                disabled={busy}
              >
                {t('host.password')}
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={auth === 'key'}
                className={auth === 'key' ? 'is-on' : ''}
                onClick={() => setAuth('key')}
                disabled={busy || keys.length === 0}
              >
                {t('host.authKey')}
              </button>
            </div>
          </Field>
          {auth === 'password' ? (
            <Field label={t('host.password')} error={errors.password}>
              <input
                className="input"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="off"
                disabled={busy}
              />
            </Field>
          ) : (
            <Field label={t('host.authKey')} error={errors.credential_id}>
              <select
                className="select"
                value={credentialId ?? ''}
                onChange={(e) => setCredentialId(e.target.value ? Number(e.target.value) : null)}
                disabled={busy}
              >
                {keys.map((k) => (
                  <option key={k.id} value={k.id}>
                    {formatKeyOptionLabel(k)}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {errors[''] && <p className="field-err" role="alert">{errors['']}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>
              {t('common.cancel')}
            </button>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? t('common.loading') : t('host.adhocConnect')}
            </button>
          </div>
        </form>
      </Dialog>
      {hostKeyPrompt && (
        <HostKeyDialog
          mode={hostKeyPrompt.mode}
          hostName={String(hostKeyPrompt.payload.address ?? '')}
          got={hostKeyPrompt.fingerprint}
          expected={hostKeyPrompt.expected}
          confirmLabel={t('host.adhocConnect')}
          busy={busy}
          onCancel={() => setHostKeyPrompt(null)}
          onConfirm={() => {
            const p = hostKeyPrompt
            setHostKeyPrompt(null)
            void submitAdhoc(p.fingerprint, p.payload)
          }}
        />
      )}
    </>
  )
}
