import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { Copy, Download, ShieldCheck } from 'lucide-react'
import { encode } from 'uqr'
import { api, ApiError, authGen, errorText, onAuthChange, type Me } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { t } from '../i18n'
import { useSession } from '../app'
import { Dialog, Field, LoadError, copyText, isCoarse, useToast } from '../components/ui'
import { saveFile } from '../saveFile'
import { syncPrefsFromServer } from '../prefs'
import { registerDraftCheck } from '../leaveGuard'
import { AuthFrame } from './Auth'

type Status = { on: boolean; recovery_left: number; required?: boolean }

// A pasted one-time code may come with spaces ("123 456"); recovery codes
// are passed on as typed (the server ignores case, spaces and dashes).
const normCode = (c: string) => (/^[\d\s]+$/.test(c) ? c.replace(/\s+/g, '') : c.trim())

// useStepFocus moves focus to the start of each step of a dialog, so a
// keyboard or screen reader user lands on what changed.
function useStepFocus(step: unknown) {
  const ref = useRef<HTMLParagraphElement>(null)
  const first = useRef(true)
  useEffect(() => {
    if (first.current) {
      first.current = false
      return
    }
    ref.current?.focus()
  }, [step])
  return ref
}

// Two-step sign-in, a row of the settings' account group: turn it on with
// an authenticator app, replace the recovery codes, or turn it off.
export function TwoStepSetting() {
  const { me, setMe } = useSession()
  const [status, setStatus] = useState<Status | null>(null)
  const statusRef = useRef<Status | null>(null)
  const [failed, setFailed] = useState(false)
  const [dialog, setDialog] = useState<'enrol' | 'recovery' | 'disable' | null>(null)
  const ctlRef = useRef<LoadRetryController | null>(null)
  const load = () => {
    setFailed(false)
    ctlRef.current?.retryNow()
  }
  const reload = () => {
    setFailed(false)
    ctlRef.current?.reload()
  }
  useEffect(() => {
    const ctl = createLoadRetryController<Status>({
      load: (signal) => api<Status>('GET', '/api/me/totp', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => statusRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (s) => {
        if (!s || typeof s !== 'object' || typeof s.on !== 'boolean') throw new Error('invalid totp payload')
        statusRef.current = s
        setStatus(s)
        setFailed(false)
      },
      onError: () => setFailed(true),
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [])
  const changed = (on: boolean, recoveryLeft?: number) => {
    if (me) setMe({ ...me, totp: on })
    const prev = statusRef.current
    const optimistic: Status = {
      on,
      recovery_left: on ? (typeof recoveryLeft === 'number' ? recoveryLeft : (prev?.recovery_left || 10)) : 0,
      required: prev?.required,
    }
    statusRef.current = optimistic
    setStatus(optimistic)
    reload()
  }
  // (No password: single sign-on its only way in, the provider's own second step its second step.)
  if (me?.has_password === false && !status?.on) {
    return (
      <div className="setting" data-setting-item="twoStep">
        <div className="setting-head">
          <span className="setting-row-ic" aria-hidden="true"><ShieldCheck size={15} strokeWidth={1.75} /></span>
          <div className="setting-label">
            <span>{t('totp.title')}</span>
            <span className="hint">{t('totp.bySSO')}</span>
          </div>
        </div>
      </div>
    )
  }
  return (
    // (Off, one button at the right as the password row's; on, two that go
    // under the words on a narrow screen — ux1101 PG-24.)
    <div className={'setting' + (status?.on ? ' setting-wide' : '')} data-setting-item="twoStep">
      <div className="setting-head">
        <span className="setting-row-ic" aria-hidden="true"><ShieldCheck size={15} strokeWidth={1.75} /></span>
        <div className="setting-label">
          <span>{t('totp.title')}</span>
          {failed && status === null ? (
            <LoadError onRetry={load} />
          ) : status === null ? (
            <span className="hint">{t('common.loading')}</span>
          ) : status.on ? (
            <span className="hint">
              {t('totp.onLead')}
              {status.recovery_left <= 3 ? <span className="warn-text">{t('totp.fewLeft', { n: status.recovery_left })}</span> : t('totp.left', { n: status.recovery_left })}
              {status.required ? ' ' + t('totp.requiredByAdmin') : ''}
            </span>
          ) : (
            <span className="hint">{t('totp.offLead')}</span>
          )}
          {failed && status !== null && <LoadError onRetry={load} />}
        </div>
      </div>
      {status && (
        <div className="setting-control">
          {status.on ? (
            <>
              <button className="btn" onClick={() => setDialog('recovery')}>{t('totp.newCodes')}</button>
              <button
                className="btn btn-ghost danger-text"
                aria-label={t('totp.turnOff')}
                disabled={!!status.required}
                title={status.required ? t('totp.requiredByAdmin') : undefined}
                onClick={() => setDialog('disable')}
              >
                {t('totp.off')}
              </button>
            </>
          ) : (
            <button className="btn" aria-label={t('totp.turnOn')} onClick={() => setDialog('enrol')}>{t('totp.on')}</button>
          )}
        </div>
      )}
      {dialog === 'enrol' && <EnrolDialog onClose={() => setDialog(null)} onDone={(n) => changed(true, n)} />}
      {dialog === 'recovery' && <ConfirmDialog kind="recovery" onClose={() => setDialog(null)} onDone={(n) => changed(true, n)} />}
      {dialog === 'disable' && <ConfirmDialog kind="disable" onClose={() => setDialog(null)} onDone={() => changed(false, 0)} />}
    </div>
  )
}

function QRCode({ text, label }: { text: string; label: string }) {
  const path = useMemo(() => {
    const qr = encode(text, { ecc: 'M', border: 2 })
    let d = ''
    qr.data.forEach((row, y) => row.forEach((on, x) => on && (d += `M${x} ${y}h1v1h-1z`)))
    return { d, size: qr.size }
  }, [text])
  return (
    <svg className="qr" viewBox={`0 0 ${path.size} ${path.size}`} role="img" aria-label={label} shapeRendering="crispEdges">
      <rect width={path.size} height={path.size} fill="#fff" />
      <path d={path.d} fill="#000" />
    </svg>
  )
}

function RecoveryCodes({ codes, leadRef }: { codes: string[]; leadRef?: React.Ref<HTMLParagraphElement> }) {
  const toast = useToast()
  const text = codes.join('\n')
  const download = async () => {
    const name = 'corral-recovery-codes.txt'
    const saved = await saveFile(name, new Blob([t('totp.fileHeader') + '\n\n' + text + '\n'], { type: 'text/plain' }))
    if (saved.how === 'saved') toast(t('file.saved', { name: saved.as }))
    else if (saved.how === 'started') toast(t('totp.started', { name }))
    else if (saved.how === 'failed') toast(t('totp.saveFailed'), true)
  }
  return (
    <>
      <p className="lead" ref={leadRef} tabIndex={-1} role="status">{t('totp.codesLead')}</p>
      <ol className="recovery-codes mono">{codes.map((c) => <li key={c}>{c}</li>)}</ol>
      <div className="btn-row">
        <button
          type="button"
          className="btn"
          onClick={async () => {
            if (await copyText(text)) toast(t('common.copied'))
          }}
        >
          <Copy size={16} />
          {t('common.copy')}
        </button>
        <button type="button" className="btn" onClick={download}>
          <Download size={16} />
          {t('totp.download')}
        </button>
      </div>
    </>
  )
}

// Turning on: the password, then the QR code and a first code, then the
// recovery codes.
function EnrolDialog({ onClose, onDone }: { onClose: () => void; onDone: (recoveryLeft?: number) => void }) {
  const toast = useToast()
  // Not closed while a request runs: its answer (the recovery codes) is
  // shown only once.
  const busyRef = useRef(false)
  const close = () => !busyRef.current && onClose()
  const [password, setPassword] = useState('')
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (f: () => Promise<void>) => {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError('')
    try {
      await f()
    } catch (err) {
      // The set-up timed out (or used up its tries): back to the start.
      // (The key added to the app with it is no good now: said, as a new one
      // comes with the next start — pages-1105 2.8.)
      if (err instanceof ApiError && err.code === 'no_enrolment') {
        setSetup(null)
        setCode('')
        setError(t('totp.expired'))
        return
      }
      setError(errorText(err))
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }
  const begin = (e: FormEvent) => {
    e.preventDefault()
    void run(async () => {
      setSetup(await api<{ secret: string; uri: string }>('POST', '/api/me/totp/begin', { password }))
      setPassword('')
    })
  }
  const enable = (e: FormEvent) => {
    e.preventDefault()
    void run(async () => {
      const r = await api<{ recovery_codes: string[] }>('POST', '/api/me/totp/enable', { code: normCode(code) })
      setCodes(r.recovery_codes)
      onDone(Array.isArray(r.recovery_codes) ? r.recovery_codes.length : undefined)
    })
  }
  const stepRef = useStepFocus(codes ? 2 : setup ? 1 : 0)
  // Grouped in fours, as apps show it.
  const spaced = setup?.secret.replace(/(.{4})/g, '$1 ').trim() ?? ''
  return (
    // The recovery codes are shown once: only "I have saved them" leaves
    // (ux1101 PG-04); a password typed, or a request under way, is not lost to a stray press.
    <Dialog title={t('totp.turnOn')} onClose={close} busy={busy} guard={!!codes || !!setup || !!password} icon={<ShieldCheck size={18} />}>
      {codes ? (
        <>
          <RecoveryCodes codes={codes} leadRef={stepRef} />
          <div className="dialog-actions">
            <button className="btn btn-primary" onClick={onClose}>{t('totp.saved')}</button>
          </div>
        </>
      ) : setup ? (
        <form className="form" onSubmit={enable}>
          <p className="lead" ref={stepRef} tabIndex={-1}>{t('totp.scanLead')}</p>
          {/* (A phone cannot scan its own screen: the way round it, first — pages-1105 2.8.) */}
          {isCoarse() && (
            <div className="totp-phone">
              <p>{t('totp.samePhone')}</p>
              <button
                type="button"
                className="btn"
                onClick={async () => {
                  if (await copyText(setup.secret)) toast(t('common.copied'))
                }}
              >
                <Copy size={15} /> {t('totp.copyKey')}
              </button>
            </div>
          )}
          <div className="qr-wrap">
            <QRCode text={setup.uri} label={t('totp.qrLabel')} />
          </div>
          <div className="totp-secret">
            <span className="hint">{t('totp.manual')}</span>
            <button
              type="button"
              className="link-btn mono"
              onClick={async () => {
                if (await copyText(setup.secret)) toast(t('common.copied'))
              }}
            >
              {spaced}
            </button>
          </div>
          <Field label={t('login.code')} htmlFor="totp-code">
            <input id="totp-code" className="input mono code-input" inputMode="numeric" autoComplete="one-time-code" value={code}
              onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))} required data-touch-nofocus />
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
            <button className="btn btn-primary" disabled={busy || code.length !== 6}>{t('totp.confirm')}</button>
          </div>
        </form>
      ) : (
        <form className="form" onSubmit={begin}>
          <p className="lead" ref={stepRef} tabIndex={-1}>{t('totp.passwordLead')}</p>
          <Field label={t('login.password')} htmlFor="totp-pass">
            <input id="totp-pass" className="input" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
            <button className="btn btn-primary" disabled={busy || !password}>{t('totp.next')}</button>
          </div>
        </form>
      )}
    </Dialog>
  )
}

// Replacing the recovery codes or turning off: the password and a code.
function ConfirmDialog({ kind, onClose, onDone }: { kind: 'recovery' | 'disable'; onClose: () => void; onDone: (recoveryLeft?: number) => void }) {
  const toast = useToast()
  const busyRef = useRef(false) // see EnrolDialog
  const close = () => !busyRef.current && onClose()
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError('')
    try {
      if (kind === 'recovery') {
        const r = await api<{ recovery_codes: string[] }>('POST', '/api/me/totp/recovery', { password, code: normCode(code) })
        setCodes(r.recovery_codes)
        onDone(Array.isArray(r.recovery_codes) ? r.recovery_codes.length : undefined)
      } else {
        await api('POST', '/api/me/totp/disable', { password, code: normCode(code) })
        toast(t('totp.offDone'))
        onDone()
        busyRef.current = false
        onClose()
        return
      }
    } catch (err) {
      setError(errorText(err))
    }
    busyRef.current = false
    setBusy(false)
  }
  const stepRef = useStepFocus(!!codes)
  const title = kind === 'recovery' ? t('totp.newCodes') : t('totp.turnOff')
  return (
    <Dialog title={title} onClose={close} busy={busy} guard={!!codes || !!password || !!code} icon={<ShieldCheck size={18} />}>
      {codes ? (
        <>
          <RecoveryCodes codes={codes} leadRef={stepRef} />
          <div className="dialog-actions">
            <button className="btn btn-primary" onClick={onClose}>{t('totp.saved')}</button>
          </div>
        </>
      ) : (
        <form className="form" onSubmit={submit}>
          <p className="lead">{kind === 'recovery' ? t('totp.newCodesLead') : t('totp.offConfirmLead')}</p>
          <Field label={t('login.password')} htmlFor="totp-pass">
            <input id="totp-pass" className="input" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
          </Field>
          <Field label={t('totp.codeOrRecovery')} htmlFor="totp-code">
            <input id="totp-code" className="input mono" autoComplete="one-time-code" autoCapitalize="none" autoCorrect="off" spellCheck={false} value={code}
              onChange={(e) => setCode(e.target.value)} required />
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
            <button className={'btn ' + (kind === 'disable' ? 'btn-danger' : 'btn-primary')} disabled={busy || !password || !code.trim()}>{title}</button>
          </div>
        </form>
      )}
    </Dialog>
  )
}

// Mandatory two-step setup page shown when the administrator's require_totp
// security policy is enabled for password-logged-in users who have not yet
// enabled two-step sign-in. Works across phone (390px), tablet (820/1180px),
// and desktop (1440px) widths.
export function RequireTwoStepPage() {
  const { me, setMe } = useSession()
  const toast = useToast()
  const busyRef = useRef(false)
  const [password, setPassword] = useState('')
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const hasUnsavedTwoStepRef = useRef(false)
  hasUnsavedTwoStepRef.current = !!(password || code.trim() || setup || codes)
  useEffect(() => registerDraftCheck(() => hasUnsavedTwoStepRef.current, { alwaysConfirm: true }), [])

  const run = async (f: () => Promise<void>) => {
    if (busyRef.current) return
    busyRef.current = true
    setBusy(true)
    setError('')
    try {
      await f()
    } catch (err) {
      if (err instanceof ApiError && err.code === 'no_enrolment') {
        setSetup(null)
        setCode('')
        setError(t('totp.expired'))
        return
      }
      setError(errorText(err))
    } finally {
      busyRef.current = false
      setBusy(false)
    }
  }

  const begin = (e: FormEvent) => {
    e.preventDefault()
    void run(async () => {
      setSetup(await api<{ secret: string; uri: string }>('POST', '/api/me/totp/begin', { password }))
      setPassword('')
    })
  }

  const enable = (e: FormEvent) => {
    e.preventDefault()
    void run(async () => {
      const r = await api<{ recovery_codes: string[] }>('POST', '/api/me/totp/enable', { code: normCode(code) })
      setCodes(r.recovery_codes)
    })
  }

  const finish = () => {
    void run(async () => {
      const u = await api<Me>('GET', '/api/me')
      setMe(u)
      syncPrefsFromServer(u.id)
    })
  }

  const signOut = async () => {
    if (busyRef.current) return
    try {
      await api('POST', '/api/logout')
      setMe(null)
      toast(t('nav.signedOut'))
    } catch (err) {
      setError(errorText(err))
    }
  }

  const stepRef = useStepFocus(codes ? 2 : setup ? 1 : 0)
  const spaced = setup?.secret.replace(/(.{4})/g, '$1 ').trim() ?? ''

  return (
    <AuthFrame
      title={t('totp.requiredTitle')}
      intro={codes ? undefined : t('totp.requiredIntro', { name: me?.display_name || me?.username || '' })}
    >
      {codes ? (
        <div className="form">
          <RecoveryCodes codes={codes} leadRef={stepRef} />
          {error && <p className="err" role="alert">{error}</p>}
          <button type="button" className="btn btn-primary btn-block" disabled={busy} onClick={finish}>
            {t('totp.continueApp')}
          </button>
        </div>
      ) : setup ? (
        <form className="form" onSubmit={enable}>
          <p className="lead" ref={stepRef} tabIndex={-1}>{t('totp.scanLead')}</p>
          {isCoarse() && (
            <div className="totp-phone">
              <p>{t('totp.samePhone')}</p>
              <button
                type="button"
                className="btn"
                onClick={async () => {
                  if (await copyText(setup.secret)) toast(t('common.copied'))
                }}
              >
                <Copy size={15} /> {t('totp.copyKey')}
              </button>
            </div>
          )}
          <div className="qr-wrap">
            <QRCode text={setup.uri} label={t('totp.qrLabel')} />
          </div>
          <div className="totp-secret">
            <span className="hint">{t('totp.manual')}</span>
            <button
              type="button"
              className="link-btn mono"
              onClick={async () => {
                if (await copyText(setup.secret)) toast(t('common.copied'))
              }}
            >
              {spaced}
            </button>
          </div>
          <Field label={t('login.code')} htmlFor="req-totp-code">
            <input
              id="req-totp-code"
              className="input mono code-input"
              inputMode="numeric"
              autoComplete="one-time-code"
              value={code}
              onChange={(e) => setCode(e.target.value.replace(/\D/g, '').slice(0, 6))}
              required
              data-touch-nofocus
            />
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <button className="btn btn-primary btn-block" disabled={busy || code.length !== 6}>
            {t('totp.confirm')}
          </button>
          <button type="button" className="btn btn-ghost btn-block" disabled={busy} onClick={() => void signOut()}>
            {t('newpw.signOut')}
          </button>
        </form>
      ) : (
        <form className="form" onSubmit={begin}>
          <p className="lead" ref={stepRef} tabIndex={-1}>{t('totp.passwordLead')}</p>
          <Field label={t('login.password')} htmlFor="req-totp-pass">
            <input
              id="req-totp-pass"
              className="input"
              type="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              required
            />
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <button className="btn btn-primary btn-block" disabled={busy || !password}>
            {t('totp.next')}
          </button>
          <button type="button" className="btn btn-ghost btn-block" disabled={busy} onClick={() => void signOut()}>
            {t('newpw.signOut')}
          </button>
        </form>
      )}
    </AuthFrame>
  )
}
