import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Lock, ShieldAlert } from 'lucide-react'
import { api, ApiError, choiceOf, errorText, type Host, type HostChoices, type OpenChoice, type SessionInfo } from './api'
import { hasKey, t } from './i18n'
import { navigate } from './router'
import { Dialog, Field, useToast } from './components/ui'
import { OpenPicker, rememberChoice } from './pages/OpenPicker'
import { installHintSyncSeq } from './terminal/accessHint'

// Rough terminal size for the first frame, before xterm measures the real one.
export function estimateSize() {
  const cols = Math.max(40, Math.min(240, Math.floor(window.innerWidth / 8.4)))
  const rows = Math.max(12, Math.min(90, Math.floor((window.innerHeight - 100) / 17)))
  return { cols, rows }
}

// choice: what is being opened (none yet: the host is asked what it has).
type Pending =
  | { kind: 'password'; host: Host; accept?: string; keepCorrald?: boolean; choice?: OpenChoice }
  | { kind: 'hostkey'; host: Host; expected: string; got: string; corraldEnabled?: boolean; password?: string; choice?: OpenChoice }
  | { kind: 'choose'; host: Host; found: HostChoices; hintSeq: number; error?: string; bannerError?: string }
  | null

// useConnect opens a session to a host and resolves the interactive cases
// (password prompt, changed host key) with dialogs.
export function useConnect(onOpen: (s: SessionInfo) => void): {
  // With a choice, it is opened; without, the host is asked what it has.
  connect: (h: Host, choice?: OpenChoice) => void
  cancel: () => void // drops an attempt under way and its dialogs
  busyHost: number | null
  dialogs: ReactNode
} {
  const toast = useToast()
  const [busyHost, setBusyHost] = useState<number | null>(null)
  const [pending, setPending] = useState<Pending>(null)
  const [keepCorrald, setKeepCorrald] = useState(true)
  // Each attempt gets a number; cancelling bumps it so a late success is undone
  // instead of navigating the user somewhere they backed out of.
  const attempt = useRef(0)
  const inflight = useRef(false)
  // Leaving the page counts as cancelling.
  useEffect(() => () => {
    attempt.current++
  }, [])

  const cancel = () => {
    attempt.current++
    inflight.current = false
    setPending(null)
    setBusyHost(null)
  }

  const open = async (
    h: Host,
    password?: string,
    accept?: string,
    choice?: OpenChoice,
    token?: string,
    keepCorraldOpt?: boolean,
  ): Promise<'done' | 'retry-password'> => {
    if (inflight.current) return 'done' // a second tap while connecting does nothing
    inflight.current = true
    const mine = ++attempt.current
    const hintSeq = installHintSyncSeq()
    setBusyHost(h.id)
    try {
      // reused: an already running tmux/herdr session was returned, which
      // other devices may be using.
      const s = await api<(SessionInfo & { reused?: boolean }) | HostChoices>('POST', '/api/sessions', {
        host_id: h.id,
        ...estimateSize(),
        password,
        accept_fingerprint: accept,
        ...(keepCorraldOpt !== undefined ? { keep_corrald: keepCorraldOpt } : {}),
        open: choice ?? null,
        pending: token,
      })
      if ('choose' in s) {
        // The host was asked what it has: the user picks (the connection is
        // kept a minute for it). Gone back meanwhile, it simply expires.
        if (mine === attempt.current) setPending({ kind: 'choose', host: h, found: s, hintSeq })
        return 'done'
      }
      if (mine !== attempt.current) {
        // Cancelled while connecting: close what was opened for this (never a
        // reused session). If that fails the session simply shows up in the
        // running list.
        if (!s.reused) void api('DELETE', '/api/sessions/' + s.id).catch(() => {})
        return 'done'
      }
      // Remembered as what was opened (a new tmux session by its name).
      const opened = choiceOf(s) ?? choice
      if (opened) rememberChoice(h.id, opened)
      setPending(null)
      onOpen(s)
      return 'done'
    } catch (e) {
      if (mine !== attempt.current) return 'done'
      if (e instanceof ApiError) {
        if (e.code === 'password_required') {
          setPending({ kind: 'password', host: h, accept, keepCorrald: keepCorraldOpt, choice })
          return 'done'
        }
        if (e.code === 'host_key_changed') {
          setKeepCorrald(true)
          setPending({
            kind: 'hostkey',
            host: h,
            expected: String(e.extra.expected),
            got: String(e.extra.got),
            corraldEnabled: Boolean(e.extra.corrald_enabled),
            password,
            choice,
          })
          return 'done'
        }
        if (e.code === 'auth_failed' && h.auth === 'ask') {
          return 'retry-password'
        }
        if (e.code === 'session_name_taken' || e.code === 'invalid_session_name') {
          const nextPending = typeof e.extra.pending === 'string' && e.extra.pending ? e.extra.pending : undefined
          setPending((cur) =>
            cur?.kind === 'choose'
              ? { ...cur, found: nextPending ? { ...cur.found, pending: nextPending } : cur.found, error: e.human, bannerError: undefined }
              : null,
          )
          return 'done'
        }
        if (e.code === 'session_list_changed') {
          if (e.extra.choose && typeof e.extra.choose === 'object') {
            const refreshed: HostChoices = {
              choose: e.extra.choose as HostChoices['choose'],
              running: Array.isArray(e.extra.running) ? (e.extra.running as HostChoices['running']) : [],
              pending: typeof e.extra.pending === 'string' ? e.extra.pending : '',
            }
            setPending({ kind: 'choose', host: h, found: refreshed, hintSeq, bannerError: e.human })
            return 'done'
          }
          toast(e.human, true)
          if (h.auth === 'ask') {
            setPending({ kind: 'password', host: h, accept, keepCorrald: keepCorraldOpt })
          } else {
            inflight.current = false
            void open(h, password, accept, undefined, undefined, keepCorraldOpt)
          }
          return 'done'
        }
        const key = 'connect.reason.' + String(e.extra.reason ?? '')
        toast(hasKey(key) ? e.human + ' ' + t(key) : e.human, true)
      } else toast(errorText(e), true)
      setPending(null)
      return 'done'
    } finally {
      // Only the current attempt holds the lock; a cancelled one already released it.
      if (mine === attempt.current) {
        inflight.current = false
        setBusyHost(null)
      }
    }
  }

  let dialogs: ReactNode = null
  if (pending?.kind === 'password') {
    const p = pending
    dialogs = (
      <PasswordDialog
        host={p.host}
        onClose={cancel}
        onSubmit={(pw) => open(p.host, pw, p.accept, p.choice, undefined, p.keepCorrald)}
      />
    )
  } else if (pending?.kind === 'hostkey') {
    const p = pending
    dialogs = (
      <Dialog title={t('hostkey.title')} onClose={cancel} icon={<ShieldAlert size={18} />} tone="warn">
        <p className="lead">{t('hostkey.body', { name: p.host.name })}</p>
        {/* The two fingerprints one above the other, in the same columns, so
            they are compared character by character (ux1101 T51). */}
        <dl className="hostkey-compare">
          <dt>{t('hostkey.expected')}</dt>
          <dd className="mono">{p.expected}</dd>
          <dt>{t('hostkey.got')}</dt>
          <dd className="mono">{p.got}</dd>
        </dl>
        {p.corraldEnabled && (
          <div className="alert-checks">
            <label>
              <input
                type="checkbox"
                checked={keepCorrald}
                disabled={busyHost === p.host.id}
                onChange={(e) => setKeepCorrald(e.target.checked)}
              />
              <span>
                {t('hostkey.keepCorrald')}
                <small>{t('hostkey.keepCorraldHint')}</small>
              </span>
            </label>
          </div>
        )}
        <div className="dialog-actions">
          <button className="btn" onClick={cancel}>{t('common.cancel')}</button>
          <button
            className="btn btn-danger"
            disabled={busyHost === p.host.id}
            onClick={() => {
              // Retry with the exact fingerprint shown above: the gateway re-pins
              // only if the host presents that very key.
              const keepOpt = p.corraldEnabled ? keepCorrald : undefined
              if (p.host.auth === 'ask' && !p.password) {
                setPending({ kind: 'password', host: p.host, accept: p.got, keepCorrald: keepOpt, choice: p.choice })
              } else {
                void open(p.host, p.password, p.got, p.choice, undefined, keepOpt)
              }
            }}
          >
            {t('hostkey.trust')}
          </button>
        </div>
      </Dialog>
    )
  } else if (pending?.kind === 'choose') {
    const p = pending
    dialogs = (
      <OpenPicker
        host={p.host}
        found={p.found}
        syncSeq={p.hintSeq}
        busy={busyHost === p.host.id}
        error={p.error}
        bannerError={p.bannerError}
        onClearError={() =>
          setPending((cur) => (cur?.kind === 'choose' && (cur.error || cur.bannerError) ? { ...cur, error: undefined, bannerError: undefined } : cur))
        }
        onHerdrInstalled={(st) => {
          const updatedHost = st.host ?? p.host
          // Update picker choices immediately so herdr appears even before re-probing.
          setPending((cur) =>
            cur?.kind === 'choose'
              ? {
                  ...cur,
                  host: updatedHost,
                  found: {
                    ...cur.found,
                    pending: '',
                    choose: {
                      ...cur.found.choose,
                      herdr: true,
                      unknown: false,
                      experience_level: updatedHost.experience_level ?? cur.found.choose.experience_level,
                    },
                  },
                }
              : cur,
          )
        }}
        onOpenHerdr={() => void open(p.host, undefined, undefined, { kind: 'herdr_new' })}
        onClose={cancel}
        onPick={(choice) => void open(p.host, undefined, undefined, choice, p.found.pending || undefined)}
      />
    )
  }

  return { connect: (h, choice) => void open(h, undefined, undefined, choice), cancel, busyHost, dialogs }
}

function PasswordDialog(props: { host: Host; onClose: () => void; onSubmit: (pw: string) => Promise<'done' | 'retry-password'> }) {
  const [pw, setPw] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    const r = await props.onSubmit(pw)
    if (r === 'retry-password') {
      setError(t('connect.passwordFailed', { user: props.host.username }))
      setBusy(false)
      setPw('')
    }
  }
  const target = `${props.host.username}@${props.host.address}`
  const openHostSettings = () => {
    props.onClose()
    navigate(`/hosts/${props.host.id}/edit`)
  }
  return (
    <Dialog title={t('connect.passwordTitle')} onClose={props.onClose} icon={<Lock size={18} />}>
      <form className="form" onSubmit={submit}>
        <p className="lead">{t('connect.passwordBody', { target })}</p>
        <Field label={t('host.password')} htmlFor="connect-pw" error={error}>
          <input
            id="connect-pw"
            className="input"
            type="password"
            autoComplete="off"
            value={pw}
            onChange={(e) => {
              setPw(e.target.value)
              if (error) setError('')
            }}
            required
          />
        </Field>
        {error && (
          <div className="connect-pw-help">
            <button type="button" className="link-btn" onClick={openHostSettings}>
              {t('access.act.hostSettings')}
            </button>
          </div>
        )}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={props.onClose}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy || !pw}>{busy ? t('hosts.connecting') : t('connect.submit')}</button>
        </div>
      </form>
    </Dialog>
  )
}
