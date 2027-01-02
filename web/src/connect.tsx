import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Lock } from 'lucide-react'
import { api, ApiError, authGen, choiceOf, errorText, type Host, type HostChoices, type OpenChoice, type SessionInfo } from './api'
import { hasKey, t } from './i18n'
import { navigate } from './router'
import { Dialog, Field, useToast } from './components/ui'
import { HostKeyDialog } from './components/HostKeyDialog'
import { OpenPicker, rememberChoice } from './pages/OpenPicker'
import { resolveHostKeyConfirmResult, resolveSessionListChanged, type OpenAttemptResult, type PasswordPromptState } from './connectLogic'
import { installHintSyncSeq } from './terminal/accessHint'

// Rough terminal size for the first frame, before xterm measures the real one.
export function estimateSize() {
  const cols = Math.max(40, Math.min(240, Math.floor(window.innerWidth / 8.4)))
  const rows = Math.max(12, Math.min(90, Math.floor((window.innerHeight - 100) / 17)))
  return { cols, rows }
}

// Opens a brand-new herdr or tmux session on a host via POST /api/sessions
// using the exact same contract as OpenPicker / useConnect.
export async function createMuxSession(opts: {
  hostId: number
  kind: 'herdr_new' | 'tmux_new'
  name?: string
  listedSocket?: string
}): Promise<SessionInfo> {
  const choice: OpenChoice =
    opts.kind === 'tmux_new'
      ? {
          kind: 'tmux_new',
          ...(opts.name ? { name: opts.name } : {}),
          ...(opts.listedSocket !== undefined ? { listed_socket: opts.listedSocket } : {}),
        }
      : {
          kind: 'herdr_new',
          ...(opts.name ? { name: opts.name } : {}),
        }
  const startAuthGen = authGen()
  const s = await api<(SessionInfo & { reused?: boolean }) | HostChoices>('POST', '/api/sessions', {
    host_id: opts.hostId,
    ...estimateSize(),
    verify_first_use: true,
    open: choice,
  })
  if ('choose' in s) {
    throw new ApiError(0, 'start_failed', 'unexpected session picker response')
  }
  if (authGen() === startAuthGen) {
    const opened = choiceOf(s) ?? choice
    if (opened) rememberChoice(opts.hostId, opened)
  }
  return s
}

// choice: what is being opened (none yet: the host is asked what it has).
type Pending =
  | PasswordPromptState
  | { kind: 'hostkey_first'; host: Host; got: string; password?: string; choice?: OpenChoice }
  | { kind: 'hostkey'; host: Host; expected: string; got: string; corraldEnabled?: boolean; password?: string; choice?: OpenChoice }
  | { kind: 'choose'; host: Host; found: HostChoices; hintSeq: number; error?: string; bannerError?: string }
  | null

type OpenResult = OpenAttemptResult

// useConnect opens a session to a host and resolves the interactive cases
// (password prompt, first-use/changed host key) with dialogs.
export function useConnect(onOpen: (s: SessionInfo) => void): {
  // With a choice, it is opened; without, the host is asked what it has.
  connect: (h: Host, choice?: OpenChoice, returnFocus?: () => HTMLElement | null) => void
  cancel: () => void // drops an attempt under way and its dialogs
  busyHost: number | null
  dialogs: ReactNode
} {
  const toast = useToast()
  const [busyHost, setBusyHost] = useState<number | null>(null)
  const [pending, setPending] = useState<Pending>(null)
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  // Each attempt gets a number; cancelling bumps it so a late success is undone
  // instead of navigating the user somewhere they backed out of.
  const attempt = useRef(0)
  const inflight = useRef(false)
  const busyInfo = useRef<{ id: number; name: string } | null>(null)
  const returnFocusRef = useRef<(() => HTMLElement | null) | undefined>(undefined)
  // Leaving the page counts as cancelling; do not abort the POST /api/sessions
  // request so a late response carrying a newly opened session ID still triggers
  // the DELETE cleanup below instead of stranding a running session.
  useEffect(() => () => {
    attempt.current++
  }, [])

  const cancel = () => {
    attempt.current++
    inflight.current = false
    busyInfo.current = null
    returnFocusRef.current = undefined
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
    returnFocus?: () => HTMLElement | null,
  ): Promise<OpenResult> => {
    if (inflight.current) {
      if (busyInfo.current && busyInfo.current.id !== h.id) {
        toast(t('connect.busyOther', { current: busyInfo.current.name }), false, {
          label: t('connect.switchTo', { next: h.name }),
          run: () => {
            cancel()
            void open(h, password, accept, choice, token, keepCorraldOpt, returnFocus)
          },
        })
      }
      return 'done'
    }
    inflight.current = true
    busyInfo.current = { id: h.id, name: h.name }
    if (token === undefined && returnFocus !== undefined) {
      returnFocusRef.current = returnFocus
    } else if (token === undefined && password === undefined && accept === undefined) {
      returnFocusRef.current = returnFocus
    }
    const startAuthGen = authGen()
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
        verify_first_use: true,
        ...(keepCorraldOpt !== undefined ? { keep_corrald: keepCorraldOpt } : {}),
        open: choice ?? null,
        pending: token,
      })
      if (authGen() !== startAuthGen) {
        return 'done'
      }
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
      if (mine !== attempt.current || authGen() !== startAuthGen) return 'done'
      if (e instanceof ApiError) {
        if (e.code === 'password_required') {
          setPending({ kind: 'password', host: h, accept, keepCorrald: keepCorraldOpt, choice })
          return 'done'
        }
        if (e.code === 'host_key_unknown') {
          setPending({
            kind: 'hostkey_first',
            host: h,
            got: String(e.extra.got ?? ''),
            password,
            choice,
          })
          return 'done'
        }
        if (e.code === 'host_key_changed') {
          setKeepCorrald(null)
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
        if (e.code === 'auth_not_offered') {
          if (h.auth === 'ask' && password !== undefined) {
            return { fatal: e.human, openSettings: true }
          }
          toast(e.human, true, {
            label: t('connect.openHostSettings'),
            run: () => navigate(`/hosts/${h.id}/edit`),
          })
          setPending(null)
          return 'done'
        }
        if (e.code === 'auth_interactive_required') {
          if (h.auth === 'ask' && password !== undefined) {
            return { fatal: e.human }
          }
          toast(e.human, true)
          setPending(null)
          return 'done'
        }
        if (e.code === 'auth_failed' && h.auth === 'ask') {
          return 'retry-password'
        }
        if (e.code === 'jump_not_trusted' && typeof e.extra.jump_host_id === 'number' && e.extra.jump_host_id > 0) {
          const jid = e.extra.jump_host_id
          toast(e.human, true, {
            label: t('connect.editJumpHost'),
            run: () => navigate(`/hosts/${jid}/edit`),
          })
          setPending(null)
          return 'done'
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
          setPending((cur) => {
            const prevFound = cur?.kind === 'choose' && cur.host.id === h.id ? cur.found : undefined
            const resolved = resolveSessionListChanged(
              e.extra,
              h,
              prevFound,
              e.human,
              t('connect.sessionListChangedRepick'),
            )
            return {
              kind: 'choose',
              host: h,
              found: resolved.found,
              hintSeq,
              bannerError: resolved.bannerError,
            }
          })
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
        busyInfo.current = null
        setBusyHost(null)
      }
    }
  }

  const confirmHostKey = async (
    host: Host,
    got: string,
    password: string | undefined,
    choice: OpenChoice | undefined,
    keepOpt?: boolean,
  ) => {
    if (host.auth === 'ask' && !password) {
      setPending({ kind: 'password', host, accept: got, keepCorrald: keepOpt, choice })
      return
    }
    const r = await open(host, password, got, choice, undefined, keepOpt)
    const next = resolveHostKeyConfirmResult(r, {
      host,
      accept: got,
      keepCorrald: keepOpt,
      choice,
      passwordFailedText: t('connect.passwordFailed', { user: host.username }),
    })
    if (next) setPending(next)
  }

  let dialogs: ReactNode = null
  if (pending?.kind === 'password') {
    const p = pending
    dialogs = (
      <PasswordDialog
        host={p.host}
        initialError={p.initialError}
        initialFatal={p.initialFatal}
        onClose={cancel}
        onSubmit={(pw) => open(p.host, pw, p.accept, p.choice, undefined, p.keepCorrald)}
      />
    )
  } else if (pending?.kind === 'hostkey_first') {
    const p = pending
    dialogs = (
      <HostKeyDialog
        mode="first"
        hostName={p.host.name}
        got={p.got}
        busy={busyHost === p.host.id}
        confirmLabel={t('hostkey.firstTrustConnect')}
        onCancel={cancel}
        onConfirm={() => void confirmHostKey(p.host, p.got, p.password, p.choice)}
      />
    )
  } else if (pending?.kind === 'hostkey') {
    const p = pending
    dialogs = (
      <HostKeyDialog
        mode="changed"
        hostName={p.host.name}
        expected={p.expected}
        got={p.got}
        corraldEnabled={p.corraldEnabled}
        keepCorrald={keepCorrald}
        onKeepCorraldChange={setKeepCorrald}
        busy={busyHost === p.host.id}
        confirmLabel={t('hostkey.trust')}
        onCancel={cancel}
        onConfirm={() => {
          // Retry with the exact fingerprint shown above: the gateway re-pins
          // only if the host presents that very key.
          const keepOpt = p.corraldEnabled ? (keepCorrald ?? false) : undefined
          void confirmHostKey(p.host, p.got, p.password, p.choice, keepOpt)
        }}
      />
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
        returnFocus={returnFocusRef.current}
        onClose={cancel}
        onPick={(choice) => void open(p.host, undefined, undefined, choice, p.found.pending || undefined)}
      />
    )
  }

  return {
    connect: (h, choice, returnFocus) => void open(h, undefined, undefined, choice, undefined, undefined, returnFocus),
    cancel,
    busyHost,
    dialogs,
  }
}

function PasswordDialog(props: {
  host: Host
  initialError?: string
  initialFatal?: { message: string; openSettings?: boolean }
  onClose: () => void
  onSubmit: (pw: string) => Promise<OpenResult>
}) {
  const [pw, setPw] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(props.initialError ?? '')
  const [fatal, setFatal] = useState<{ message: string; openSettings?: boolean } | null>(props.initialFatal ?? null)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || fatal) return
    setBusy(true)
    setError('')
    const r = await props.onSubmit(pw)
    if (r === 'retry-password') {
      setError(t('connect.passwordFailed', { user: props.host.username }))
      setBusy(false)
      setPw('')
    } else if (typeof r === 'object' && 'fatal' in r) {
      setFatal({ message: r.fatal, openSettings: r.openSettings })
      setBusy(false)
      setPw('')
    }
  }
  const target = `${props.host.username}@${props.host.address}`
  const openHostSettings = () => {
    props.onClose()
    navigate(`/hosts/${props.host.id}/edit`)
  }
  if (fatal) {
    return (
      <Dialog title={t('connect.passwordTitle')} onClose={props.onClose} icon={<Lock size={18} />}>
        <p className="lead" role="alert">{fatal.message}</p>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={props.onClose}>{t('common.close')}</button>
          {fatal.openSettings && (
            <button type="button" className="btn btn-primary" onClick={openHostSettings}>
              {t('connect.openHostSettings')}
            </button>
          )}
        </div>
      </Dialog>
    )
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
