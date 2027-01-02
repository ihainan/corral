import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { api, ApiError, errorText, type Me } from '../api'
import { hasKey, t } from '../i18n'
import { allowLeave, registerDraftCheck } from '../leaveGuard'
import { isPlainPrimaryClick } from '../linkPolicy'
import { isServerRoute, navigate, safeNextPath } from '../router'
import { syncPrefsFromServer } from '../prefs'
import { useSession } from '../app'
import { Eye, EyeOff, KeyRound } from 'lucide-react'
import { CorralMascot, type MascotMood } from '../components/CorralMascot'
import { BrandMark, Field, isCoarse, useToast } from '../components/ui'

type SecretInputState = { focused: boolean; shown: boolean }

function usePasswordMascotMood(): [MascotMood, (key: string, state: SecretInputState) => void] {
  const [states, setStates] = useState<Record<string, SecretInputState>>({})
  const update = useCallback((key: string, state: SecretInputState) => {
    setStates((prev) => {
      const cur = prev[key]
      if (cur && cur.focused === state.focused && cur.shown === state.shown) return prev
      return { ...prev, [key]: state }
    })
  }, [])
  const active = Object.values(states).find((s) => s.focused)
  const mood: MascotMood = active ? (active.shown ? 'peek' : 'cover') : 'alert'
  return [mood, update]
}

export function AuthFrame({
  title,
  titleHidden,
  intro,
  mascotMood = 'alert',
  children,
}: {
  title: string
  titleHidden?: boolean
  intro?: string
  mascotMood?: MascotMood
  children: React.ReactNode
}) {
  return (
    <div className="auth-wrap">
      <main className="auth">
        <div className="auth-perch" aria-hidden="true">
          <CorralMascot variant="perch" mood={mascotMood} height={54} />
        </div>
        <div className="auth-brand">
          <div className="brand">
            <BrandMark className="brand-mark auth-mobile-mark" />
            {t('app.name')}
          </div>
          {/* (What it is, once, where one comes in — 11-05: the only place it says so.) */}
          <p className="auth-tagline">{t('app.tagline')}</p>
        </div>
        <div className="form">
          {/* (Where the button below says the same: for a screen reader only.) */}
          <h1 className={titleHidden ? 'sr-only' : undefined}>{title}</h1>
          {intro && <p className="lead">{intro}</p>}
          {children}
        </div>
      </main>
    </div>
  )
}

// A password field whose words can be looked at without losing typed value or focus.
function PasswordInput({
  onSecretStateChange,
  onFocus,
  onBlur,
  ...field
}: React.InputHTMLAttributes<HTMLInputElement> & {
  onSecretStateChange?: (state: SecretInputState) => void
}) {
  const [shown, setShown] = useState(false)
  const [focused, setFocused] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  const secretCbRef = useRef(onSecretStateChange)
  secretCbRef.current = onSecretStateChange

  useEffect(() => {
    secretCbRef.current?.({ focused, shown })
  }, [focused, shown])

  useEffect(() => {
    return () => {
      secretCbRef.current?.({ focused: false, shown: false })
    }
  }, [])

  const label = t(shown ? 'login.hidePassword' : 'login.showPassword')
  const toggleShown = () => {
    const el = inputRef.current
    const hadFocus = el !== null && document.activeElement === el
    const start = el?.selectionStart ?? null
    const end = el?.selectionEnd ?? null
    setShown((prev) => !prev)
    if (hadFocus && el) {
      requestAnimationFrame(() => {
        if (!el.isConnected) return
        el.focus({ preventScroll: true })
        if (start !== null && end !== null) {
          try {
            el.setSelectionRange(start, end)
          } catch {
            // ignore non-selectable input state
          }
        }
      })
    }
  }
  return (
    <span className="input-eye">
      <input
        ref={inputRef}
        {...field}
        type={shown ? 'text' : 'password'}
        onFocus={(e) => {
          setFocused(true)
          onFocus?.(e)
        }}
        onBlur={(e) => {
          setFocused(false)
          onBlur?.(e)
        }}
      />
      <button
        type="button"
        className="input-eye-btn"
        aria-label={label}
        aria-pressed={shown}
        title={label}
        onMouseDown={(e) => e.preventDefault()}
        onClick={toggleShown}
      >
        {shown ? <EyeOff size={16} aria-hidden="true" /> : <Eye size={16} aria-hidden="true" />}
      </button>
    </span>
  )
}

function nextPath() {
  return safeNextPath()
}

// What single sign-on sent the browser back to sign in with: why it did not
// get in (the gateway's ?sso_error=), in the page's words.
export function ssoErrorText(code: string): string {
  const k = 'sso.error.' + code
  return hasKey(k) ? t(k as Parameters<typeof t>[0]) : t('sso.error.other')
}

export function LoginPage() {
  const { setMe, boot } = useSession()
  const sso = boot?.oidc?.enabled ? boot.oidc : null
  const localOff = !!sso && boot?.local_login === 'off'
  const ssoError = new URLSearchParams(location.search).get('sso_error') ?? ''
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // Empty fields, said under them in the page's own words, not the
  // browser's bubble (ux1101 PG-50).
  const [missing, setMissing] = useState<{ user?: boolean; pass?: boolean }>({})
  const [challenge, setChallenge] = useState('') // set once the password was right and a code is due
  const [mascotMood, onSecretState] = usePasswordMascotMood()
  const loginDirtyRef = useRef(false)
  loginDirtyRef.current = !!(username.trim() || password)
  useEffect(() => registerDraftCheck(() => loginDirtyRef.current, { alwaysConfirm: true }), [])
  const signedIn = (user: Me) => {
    setMe(user)
    const dest = nextPath()
    if (!user.must_change_password && !user.mfa_required) {
      syncPrefsFromServer(user.id)
      if (isServerRoute(dest)) {
        allowLeave()
        location.replace(dest)
        return
      }
    }
    navigate(dest, true)
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    const m = { user: !username.trim(), pass: !password }
    setMissing(m)
    if (m.user || m.pass) {
      document.getElementById(m.user ? 'login-user' : 'login-pass')?.focus()
      return
    }
    setBusy(true)
    setError('')
    try {
      const r = await api<{ user?: Me; code_required?: boolean; token?: string }>('POST', '/api/login', { username, password })
      if (r.code_required && r.token) {
        setPassword('')
        setChallenge(r.token)
        setBusy(false)
        return
      }
      signedIn(r.user!)
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  if (challenge) {
    return (
      <CodeStep
        token={challenge}
        onSignedIn={signedIn}
        onRestart={(why) => {
          setChallenge('')
          setError(why)
        }}
      />
    )
  }
  // (Off to the provider, by a plain link: it is a page of its own, and back to the callback.)
  const ssoButton = sso && (
    <a
      className={'btn btn-block auth-sso' + (localOff ? ' btn-primary' : '')}
      href={'/api/auth/oidc/start?next=' + encodeURIComponent(nextPath())}
      onClick={(e) => {
        if (isPlainPrimaryClick(e)) allowLeave()
      }}
    >
      <KeyRound size={16} aria-hidden="true" />
      {sso.button || t('sso.button')}
    </a>
  )
  return (
    <AuthFrame title={t('login.title')} titleHidden mascotMood={mascotMood}>
      {ssoError && (
        <p className="err auth-sso-err" role="alert">
          {ssoErrorText(ssoError)}
        </p>
      )}
      {localOff ? (
        <div className="form">{ssoButton}</div>
      ) : (
      <form className="form" onSubmit={submit} noValidate>
        {/* (Focus starts in the first field where a keyboard is at hand, not
            on a touch screen, where it would pop the keyboard up — ux1101 PG-49.) */}
        <Field label={t('login.username')} htmlFor="login-user" error={missing.user ? t('login.fillUsername') : undefined}>
          <input id="login-user" className="input" autoComplete="username" autoCapitalize="none" autoCorrect="off" spellCheck={false} autoFocus={!isCoarse()}
            value={username} onChange={(e) => (setUsername(e.target.value), missing.user && setMissing({ ...missing, user: false }))} required aria-invalid={!!missing.user} />
        </Field>
        <Field label={t('login.password')} htmlFor="login-pass" error={missing.pass ? t('login.fillPassword') : undefined}>
          <PasswordInput id="login-pass" className="input" autoComplete="current-password" value={password}
            onSecretStateChange={(s) => onSecretState('login', s)}
            onChange={(e) => (setPassword(e.target.value), missing.pass && setMissing({ ...missing, pass: false }))} required aria-invalid={!!missing.pass} />
        </Field>
        {error && <p className="err" role="alert">{error}</p>}
        <button className="btn btn-primary btn-block" disabled={busy}>
          {busy ? t('login.submitting') : t('login.submit')}
        </button>
        <p className="hint auth-help">{t('login.forgotHint')}</p>
        {ssoButton && (
          <>
            <p className="auth-or" aria-hidden="true">
              <span>{t('sso.or')}</span>
            </p>
            {ssoButton}
          </>
        )}
      </form>
      )}
    </AuthFrame>
  )
}

// The second step of signing in: a code from the authenticator app, or a
// recovery code.
function CodeStep({ token, onSignedIn, onRestart }: { token: string; onSignedIn: (u: Me) => void; onRestart: (why: string) => void }) {
  // An answer that arrives after going back (this step is gone) is ignored.
  const live = useRef(true)
  useEffect(() => {
    live.current = true
    return () => void (live.current = false)
  }, [])
  const [code, setCode] = useState('')
  const [recovery, setRecovery] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => registerDraftCheck(() => true, { alwaysConfirm: true }), [])
  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const r = await api<{ user: Me }>('POST', '/api/login/code', { token, code: recovery ? code : code.replace(/\s+/g, '') })
      if (live.current) onSignedIn(r.user)
    } catch (err) {
      if (!live.current) return
      if (err instanceof ApiError && (err.code === 'mfa_expired' || err.code === 'locked')) return onRestart(errorText(err))
      setError(errorText(err))
      setCode('')
      setBusy(false)
    }
  }
  return (
    <AuthFrame title={t('login.codeTitle')} intro={recovery ? t('login.recoveryIntro') : t('login.codeIntro')}>
      <form className="form" onSubmit={submit}>
        {recovery ? (
          <Field label={t('login.recoveryCode')} htmlFor="login-code">
            <input id="login-code" key="recovery" className="input mono" autoComplete="off" autoCapitalize="none" autoCorrect="off" spellCheck={false}
              value={code} onChange={(e) => setCode(e.target.value)} required autoFocus />
          </Field>
        ) : (
          <Field label={t('login.code')} htmlFor="login-code">
            <input id="login-code" key="totp" className="input mono code-input" inputMode="numeric" autoComplete="one-time-code" pattern="[0-9 ]*"
              value={code} required autoFocus
              onChange={(e) => {
                const v = e.target.value.replace(/\D/g, '').slice(0, 6)
                setCode(v)
              }} />
          </Field>
        )}
        {error && <p className="err" role="alert">{error}</p>}
        <button className="btn btn-primary btn-block" disabled={busy || (!recovery && code.length !== 6) || !code}>
          {busy ? t('login.submitting') : t('login.verify')}
        </button>
        <div className="auth-links">
          <button type="button" className="link-btn" disabled={busy} onClick={() => { setRecovery(!recovery); setCode(''); setError('') }}>
            {recovery ? t('login.useApp') : t('login.useRecovery')}
          </button>
          <button type="button" className="link-btn" disabled={busy} onClick={() => onRestart('')}>{t('login.back')}</button>
        </div>
      </form>
    </AuthFrame>
  )
}

function AccountForm(props: {
  submitLabel: string
  onSubmit: (v: { username: string; display_name: string; password: string }) => Promise<void>
  onMascotMoodChange?: (mood: MascotMood) => void
}) {
  const [username, setUsername] = useState('')
  const [display, setDisplay] = useState('')
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [field, setField] = useState('')
  const [mascotMood, onSecretState] = usePasswordMascotMood()
  const moodCbRef = useRef(props.onMascotMoodChange)
  moodCbRef.current = props.onMascotMoodChange
  useEffect(() => {
    moodCbRef.current?.(mascotMood)
  }, [mascotMood])
  useEffect(() => () => moodCbRef.current?.('alert'), [])
  const accountDirtyRef = useRef(false)
  accountDirtyRef.current = !!(username.trim() || display.trim() || password || again)
  useEffect(() => registerDraftCheck(() => accountDirtyRef.current, { alwaysConfirm: true }), [])
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (password !== again) {
      setField('mismatch')
      setError(t('newpw.mismatch'))
      document.getElementById('acct-pass-again')?.focus()
      return
    }
    setBusy(true)
    setError('')
    setField('')
    try {
      await props.onSubmit({ username, display_name: display, password })
    } catch (err) {
      setError(errorText(err))
      setField(err instanceof ApiError ? err.code : '')
      setBusy(false)
    }
  }
  return (
    <form className="form" onSubmit={submit}>
      <Field label={t('login.username')} htmlFor="acct-user" hint={t('setup.usernameHint')} error={field === 'bad_username' || field === 'username_taken' ? error : undefined}>
        <input id="acct-user" className="input" autoComplete="username" autoCapitalize="none" autoCorrect="off" spellCheck={false}
          value={username} onChange={(e) => setUsername(e.target.value)} required aria-invalid={field === 'bad_username' || field === 'username_taken'} />
      </Field>
      <Field label={t('setup.displayName')} htmlFor="acct-display" optional>
        <input id="acct-display" className="input" autoComplete="name" value={display} onChange={(e) => setDisplay(e.target.value)} />
      </Field>
      <Field label={t('login.password')} htmlFor="acct-pass" hint={t('setup.passwordHint')} error={field === 'weak_password' ? error : undefined}>
        <PasswordInput id="acct-pass" className="input" autoComplete="new-password" minLength={8} value={password}
          onSecretStateChange={(s) => onSecretState('pass', s)}
          onChange={(e) => {
            setPassword(e.target.value)
            if (field === 'mismatch' || field === 'weak_password') {
              setField('')
              setError('')
            }
          }} required aria-invalid={field === 'weak_password'} />
      </Field>
      <Field label={t('setup.passwordAgain')} htmlFor="acct-pass-again" error={field === 'mismatch' ? error : undefined}>
        <PasswordInput id="acct-pass-again" className="input" autoComplete="new-password" minLength={8} value={again}
          onSecretStateChange={(s) => onSecretState('again', s)}
          onChange={(e) => {
            setAgain(e.target.value)
            if (field === 'mismatch') {
              setField('')
              setError('')
            }
          }} required aria-invalid={field === 'mismatch'} />
      </Field>
      {error && !['bad_username', 'username_taken', 'weak_password', 'mismatch'].includes(field) && <p className="err" role="alert">{error}</p>}
      <button className="btn btn-primary btn-block" disabled={busy}>{props.submitLabel}</button>
    </form>
  )
}

export function SetupPage() {
  const { setMe, boot } = useSession()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [mascotMood, setMascotMood] = useState<MascotMood>('alert')
  const ssoError = new URLSearchParams(location.search).get('sso_error') ?? ''
  // The token travels in the URL fragment so it never reaches proxies or access logs.
  const token = location.hash.slice(1)
  if (!token) {
    return (
      <AuthFrame title={t('setup.title')} intro={t('setup.noToken')}>
        {ssoError && <p className="err auth-sso-err" role="alert">{ssoErrorText(ssoError)}</p>}
      </AuthFrame>
    )
  }
  const sso = boot?.oidc?.enabled ? boot.oidc : null
  if (boot?.local_login === 'off' && sso) {
    const startSSO = async () => {
      if (busy) return
      setBusy(true)
      setError('')
      try {
        const r = await api<{ url: string }>('POST', '/api/setup/oidc', { token })
        history.replaceState(null, '', '/setup')
        allowLeave()
        location.assign(r.url)
      } catch (err) {
        setError(errorText(err))
        setBusy(false)
      }
    }
    return (
      <AuthFrame title={t('setup.title')} intro={t('setup.ssoIntro')}>
        {ssoError && <p className="err auth-sso-err" role="alert">{ssoErrorText(ssoError)}</p>}
        {error && <p className="err" role="alert">{error}</p>}
        <button type="button" className="btn btn-primary btn-block auth-sso" disabled={busy} onClick={() => void startSSO()}>
          <KeyRound size={16} aria-hidden="true" />
          {busy ? t('login.submitting') : t('setup.ssoSubmit', { provider: sso.button || t('sso.button') })}
        </button>
      </AuthFrame>
    )
  }
  return (
    <AuthFrame title={t('setup.title')} intro={t('setup.intro')} mascotMood={mascotMood}>
      {ssoError && <p className="err auth-sso-err" role="alert">{ssoErrorText(ssoError)}</p>}
      <AccountForm
        submitLabel={t('setup.submit')}
        onMascotMoodChange={setMascotMood}
        onSubmit={async (v) => {
          const r = await api<{ user: Me }>('POST', '/api/setup', { token, ...v })
          setMe(r.user)
          history.replaceState(null, '', '/setup')
          allowLeave()
          location.replace('/')
        }}
      />
    </AuthFrame>
  )
}

export function InvitePage({ token }: { token: string }) {
  const { setMe } = useSession()
  // failed: not answered (the link may be fine), unlike bad.
  const [state, setState] = useState<'checking' | 'ok' | 'bad' | 'local_off' | 'failed'>('checking')
  const [role, setRole] = useState('')
  const [tries, setTries] = useState(0)
  const [mascotMood, setMascotMood] = useState<MascotMood>('alert')
  useEffect(() => {
    setState('checking')
    api<{ role: string }>('GET', '/api/invites/' + encodeURIComponent(token), undefined, { timeoutMs: 20000 })
      .then((r) => {
        setRole(r.role)
        setState('ok')
      })
      .catch((e) => {
        if (e instanceof ApiError && e.code === 'bad_invite') setState('bad')
        else if (e instanceof ApiError && e.code === 'local_login_off') setState('local_off')
        else setState('failed')
      })
  }, [token, tries])
  if (state === 'checking') return <AuthFrame title={t('invite.title')} intro={t('invite.checking')}>{null}</AuthFrame>
  if (state === 'bad') return <AuthFrame title={t('invite.title')} intro={t('error.bad_invite')}>{null}</AuthFrame>
  if (state === 'local_off')
    return (
      <AuthFrame title={t('invite.title')} intro={t('invite.localLoginOff')}>
        <a className="btn btn-primary btn-block" href="/login">{t('invite.goToLogin')}</a>
      </AuthFrame>
    )
  if (state === 'failed')
    return (
      <AuthFrame title={t('invite.title')} intro={t('error.network')}>
        <button className="btn" onClick={() => setTries((n) => n + 1)}>{t('common.retry')}</button>
      </AuthFrame>
    )
  return (
    <AuthFrame title={t('invite.title')} intro={t('invite.intro') + (role === 'admin' ? ' ' + t('invite.roleAdmin') : '')} mascotMood={mascotMood}>
      <AccountForm
        submitLabel={t('invite.submit')}
        onMascotMoodChange={setMascotMood}
        onSubmit={async (v) => {
          const r = await api<{ user: Me }>('POST', '/api/invites/' + encodeURIComponent(token) + '/redeem', v)
          setMe(r.user)
          if (!r.user.must_change_password && !r.user.mfa_required) syncPrefsFromServer(r.user.id)
          navigate('/', true)
        }}
      />
    </AuthFrame>
  )
}

// An account whose password an administrator set (made directly, or reset):
// nothing else until the user chooses their own.
export function NewPasswordPage() {
  const { me, setMe } = useSession()
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [again, setAgain] = useState('')
  const [error, setError] = useState<{ field?: string; text: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const [mascotMood, onSecretState] = usePasswordMascotMood()
  const pwDirtyRef = useRef(false)
  pwDirtyRef.current = !!(current || next || again)
  useEffect(() => registerDraftCheck(() => pwDirtyRef.current, { alwaysConfirm: true }), [])
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    if (next !== again) return setError({ field: 'again', text: t('newpw.mismatch') })
    setBusy(true)
    setError(null)
    try {
      await api('POST', '/api/me/password', { current, next })
      const u = await api<Me>('GET', '/api/me')
      setMe(u)
      if (!u.must_change_password && !u.mfa_required) syncPrefsFromServer(u.id)
    } catch (err) {
      const code = err instanceof ApiError ? err.code : ''
      setError({ field: code === 'wrong_password' ? 'current' : code === 'weak_password' || code === 'same_password' ? 'next' : undefined, text: errorText(err) })
      setBusy(false)
    }
  }
  // (Signed out only once the gateway says so.)
  const toast = useToast()
  const signOut = async () => {
    try {
      await api('POST', '/api/logout')
      setMe(null)
      toast(t('nav.signedOut'))
    } catch (err) {
      setError({ text: errorText(err) })
    }
  }
  const fe = (f: string) => (error?.field === f ? error.text : undefined)
  return (
    <AuthFrame title={t('newpw.title')} intro={t('newpw.intro', { name: me?.display_name || me?.username || '' })} mascotMood={mascotMood}>
      <form className="form" onSubmit={submit} noValidate>
        <Field label={t('newpw.current')} htmlFor="np-cur" error={fe('current')}>
          <PasswordInput id="np-cur" className="input" autoComplete="current-password" value={current} onSecretStateChange={(s) => onSecretState('cur', s)} onChange={(e) => setCurrent(e.target.value)} required aria-invalid={!!fe('current')} />
        </Field>
        <Field label={t('settings.newPassword')} htmlFor="np-new" hint={t('setup.passwordHint')} error={fe('next')}>
          <PasswordInput id="np-new" className="input" autoComplete="new-password" value={next} onSecretStateChange={(s) => onSecretState('next', s)} onChange={(e) => setNext(e.target.value)} required aria-invalid={!!fe('next')} />
        </Field>
        <Field label={t('newpw.again')} htmlFor="np-again" error={fe('again')}>
          <PasswordInput id="np-again" className="input" autoComplete="new-password" value={again} onSecretStateChange={(s) => onSecretState('again', s)} onChange={(e) => setAgain(e.target.value)} required aria-invalid={!!fe('again')} />
        </Field>
        {error && !error.field && <p className="err" role="alert">{error.text}</p>}
        <button className="btn btn-primary btn-block" disabled={busy || !current || !next || !again}>{t('newpw.submit')}</button>
        <button type="button" className="btn btn-ghost btn-block" onClick={() => void signOut()}>{t('newpw.signOut')}</button>
      </form>
    </AuthFrame>
  )
}
