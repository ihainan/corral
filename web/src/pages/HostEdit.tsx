import { useCallback, useEffect, useRef, useState, type DragEvent, type FormEvent } from 'react'
import { CheckCircle2, ChevronRight, Import, KeyRound, PlugZap, TriangleAlert, Upload } from 'lucide-react'
import { api, ApiError, authGen, errorText, isActiveSessionState, onAuthChange, type Host, type HostCapabilities, type HostDiagnostics, type KeyCred, type SessionInfo } from '../api'
import { registerDraftCheck } from '../leaveGuard'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { useConnect } from '../connect'
import { useSession } from '../app'
import { formatList, hasKey, relTime, t } from '../i18n'
import { navigate, onNavigate } from '../router'
import { getPrefs } from '../prefs'
import { resolveHostEditReturnPath } from '../routePolicy'
import { BackButton, CopyButton, Dialog, DialogHead, Field, LoadError, useToast } from '../components/ui'
import { AppLink } from '../components/AppLink'
import { checkText, clearFieldErrors, formatKeyOptionLabel, hasUnsavedHostConnectionChanges, hasUnsavedHostFormChanges, hostFormErrors, parseHostAddressInput, probeStatusText, addressSplitToastKey, type HostCheck, type SavedHostConnSnapshot } from './pageText'
import { hasDuplicateHostName, hostDisambiguationText, mergeHostKeys, rememberJustAddedHost, rememberJustAddedHostKeyNotPinned, sessionHasAgents } from './hostsLogic'
import { makeInstallKeyOperationId, type PasswordFlowMode } from './m1HostAccessLogic'
import { sessionAgents, setScopedLocationTitle } from '../terminal/agents'
import { ASK_AUTH_MISSING_KEYS, generatedKeyName, installHintSyncSeq, isCorraldEffectivelyRunning, syncHostInstallHintMuted } from '../terminal/accessHint'
import { AskHookRow, BellHookRow } from '../terminal/askHook'
import { DevinHookRow } from '../terminal/devinHook'
import { HostCapabilitiesSection } from '../components/AccessTierBadge'
import { CorraldOnboardingDialog } from '../components/CorraldOnboardingDialog'
import { HostKeyConfirmBody, HostKeyDialog } from '../components/HostKeyDialog'
import { getHostCorrald, publishHostCorrald, readCachedCorrald, subscribeHostCorrald, type CorraldStatus } from '../corraldApi'
import { shouldPromptCorraldOnboarding, shouldShowHostEditCorraldBanner } from '../corraldLogic'
import { ImportDialog } from './Keys'
import { useDeskPages } from '../workbench'

type Auth = Host['auth']

export const HOST_USERNAME_PRESETS = ['root', 'ubuntu', 'ec2-user', 'debian'] as const

function normalizeSshPaste(raw: string): string {
  const s = raw.trim()
  if (!/^ssh\s+/i.test(s)) return raw
  const tokens = s.split(/\s+/).slice(1)
  let port = ''
  let user = ''
  let target = ''
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i]
    if (tok === '-p' && i + 1 < tokens.length && /^\d+$/.test(tokens[i + 1])) {
      port = tokens[++i]
    } else if (/^-p\d+$/.test(tok)) {
      port = tok.slice(2)
    } else if (tok === '-l' && i + 1 < tokens.length && !tokens[i + 1].startsWith('-')) {
      user = tokens[++i]
    } else if (/^-l.+$/.test(tok)) {
      user = tok.slice(2)
    } else if (tok.startsWith('-')) {
      if (/^-[iJoFbBcDEeILmOQRSwW]$/.test(tok) && i + 1 < tokens.length) i++
    } else {
      target = tok
      break
    }
  }
  if (!target) return raw
  let out = target
  if (user && !out.includes('@')) out = `${user}@${out}`
  if (port && !/:\d+$/.test(out)) out = `${out}:${port}`
  return out
}

export function HostEditPage({ id }: { id?: number }) {
  const desk = useDeskPages()
  const { boot } = useSession()
  const forbidSavedPassword = !!boot?.forbid_saved_password
  const toast = useToast()
  const editing = id !== undefined
  const [loaded, setLoaded] = useState(!editing)
  const [hostLoadError, setHostLoadError] = useState('')
  const loadedRef = useRef(!editing)
  loadedRef.current = loaded
  const [name, setName] = useState('')
  const [address, setAddress] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('')
  const [auth, setAuth] = useState<Auth>('key')
  const [passwordMode, setPasswordMode] = useState<PasswordFlowMode>('auto_key')
  const [password, setPassword] = useState('')
  const [hadPassword, setHadPassword] = useState(false)
  const [autoDiscoverAgents, setAutoDiscoverAgents] = useState(true)
  const initialNewKeyParam = (): number | null => {
    if (editing || typeof window === 'undefined') return null
    const keyParam = new URLSearchParams(window.location.search).get('key')
    const parsedKey = keyParam ? Number(keyParam) : NaN
    return Number.isInteger(parsedKey) && parsedKey > 0 ? parsedKey : null
  }
  const [initialCredentialId, setInitialCredentialId] = useState<number | null>(initialNewKeyParam)
  const [credentialId, setCredentialId] = useState<number | null>(initialNewKeyParam)
  const [keys, setKeys] = useState<KeyCred[]>([])
  const [keysFailed, setKeysFailed] = useState(false)
  const [jumpId, setJumpId] = useState<number | null>(null)
  const [tmuxSocket, setTmuxSocket] = useState('')
  const [hosts, setHosts] = useState<Host[] | null>(null) // null until loaded
  const [hostsFailed, setHostsFailed] = useState(false)
  const [hasActiveSession, setHasActiveSession] = useState(false)
  const [hasRunningAgents, setHasRunningAgents] = useState(false)
  const [savedHost, setSavedHost] = useState<Host | null>(null)
  const hostConnect = useConnect((s) => navigate('/t/' + s.id))
  const [tab, setTab] = useState<'connection' | 'tools'>(() => {
    if (!editing || typeof window === 'undefined') return 'connection'
    const p = new URLSearchParams(window.location.search)
    return p.get('tab') === 'tools' || p.get('check') === '1' || window.location.hash === '#corrald' ? 'tools' : 'connection'
  })
  useEffect(() => {
    if (!editing || typeof window === 'undefined') return
    return onNavigate(() => {
      const p = new URLSearchParams(window.location.search)
      if (p.get('tab') === 'tools' || p.get('check') === '1' || window.location.hash === '#corrald') {
        setTab('tools')
      } else if (p.get('tab') === 'connection') {
        setTab('connection')
      }
    })
  }, [editing])
  const hostEditTitle = editing
    ? `${(savedHost?.name || name || t('host.editTitle')).trim()} · ${tab === 'tools' ? t('host.tab.tools') : t('host.tab.connection')}`
    : null
  useEffect(() => {
    if (!editing) return
    setScopedLocationTitle('hosts', hostEditTitle)
  }, [editing, hostEditTitle])
  useEffect(() => () => setScopedLocationTitle('hosts', null), [])
  const [generatedKeyIds, setGeneratedKeyIds] = useState<number[]>([])
  const [installedKeyTargets, setInstalledKeyTargets] = useState<Record<number, string>>({})
  const [leavePrompt, setLeavePrompt] = useState(false)
  const [leaveDeleteError, setLeaveDeleteError] = useState('')
  const [leavingBusy, setLeavingBusy] = useState(false)
  const [busy, setBusy] = useState(false)
  // Each field at fault with its message (several at once: ux1101 PG-01);
  // '' for one that belongs to no field.
  const [errors, setErrors] = useState<Record<string, string>>({})
  const clearErr = useCallback((...fields: string[]) => {
    setErrors((prev) => clearFieldErrors(prev, [...fields, '']))
  }, [])
  // The host's version the form shows; an edit is refused if it was saved
  // elsewhere since (stale), and the form can then be opened again.
  const [version, setVersion] = useState<number | undefined>(undefined)
  const [sharedAccount, setSharedAccount] = useState(false)
  const [credentialUnreadable, setCredentialUnreadable] = useState(false)
  const [capabilities, setCapabilities] = useState<HostCapabilities | null>(null)
  const [diagnostics, setDiagnostics] = useState<HostDiagnostics | null>(null)
  const [corraldRunning, setCorraldRunning] = useState(false)
  const [corraldStatus, setCorraldStatus] = useState<CorraldStatus | null>(() =>
    id !== undefined ? (readCachedCorrald(id)?.status ?? null) : null,
  )
  const [corraldOnboarding, setCorraldOnboarding] = useState<{
    host: Host
    status?: CorraldStatus | null
    returnPath?: string
    submitGen: number
  } | null>(null)
  const [installHintsMuted, setInstallHintsMuted] = useState(false)
  const [stale, setStale] = useState(false)
  // The connection as it was loaded: Save checks it first where it is new or
  // any of it changed (address, port, user, how it signs in, its key or
  // password, its jump host).
  const orig = useRef<SavedHostConnSnapshot | null>(null)
  // The last check: running ('checking'), what it found, and whether it was
  // Save's (then "Save anyway" is offered where it did not get through).
  const [checking, setChecking] = useState(false)
  // (body: the form it was of — a field changed since, it is no more.)
  const [check, setCheck] = useState<{ c: HostCheck; forSave: boolean; body: Record<string, unknown> } | null>(null)
  // Verified fingerprint & server-issued token from Test / Install-key for the
  // current connection fields so Save pins the exact key the user confirmed.
  const [trustedHostKey, setTrustedHostKey] = useState<{ fingerprint: string; token: string } | null>(null)
  const [hostKeyPrompt, setHostKeyPrompt] = useState<
    | {
        kind: 'host'
        mode: 'first' | 'changed'
        fingerprint: string
        expected?: string
        corraldEnabled?: boolean
        forSave: boolean
        body: ReturnType<typeof formBody>
        submitGen: number
      }
    | {
        kind: 'auto_key'
        mode: 'first' | 'changed'
        fingerprint: string
        expected?: string
        corraldEnabled?: boolean
        body: ReturnType<typeof formBody>
        submitGen: number
      }
    | {
        kind: 'jump'
        jumpHost: Host
        mode: 'first' | 'changed'
        fingerprint: string
        expected?: string
        corraldEnabled?: boolean
      }
    | null
  >(null)
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  const [trustingJump, setTrustingJump] = useState(false)
  const autoKeyOpRef = useRef<{ opId: string; password: string } | null>(null)
  // (Counted on at each change of the connection's fields, however made — a
  // key generated or imported meanwhile too: a check's answer of an older
  // count is of another form, dropped, and nothing saved on it.)
  const formRev = useRef(0)

  const keysLoadedRef = useRef(false)
  const localAddedKeysRef = useRef<KeyCred[]>([])
  const credentialIdRef = useRef<number | null>(null)
  credentialIdRef.current = credentialId
  const hostsRef = useRef<Host[] | null>(null)
  hostsRef.current = hosts
  const keysCtlRef = useRef<LoadRetryController | null>(null)
  const hostsCtlRef = useRef<LoadRetryController | null>(null)
  const hostCtlRef = useRef<LoadRetryController | null>(null)

  // The user's hosts, for the jump host choice.
  const loadHosts = useCallback(() => {
    setHostsFailed(false)
    hostsCtlRef.current?.retryNow()
  }, [])

  const fill = useCallback((h: Host, hintSeq?: number) => {
    setName(h.name)
    setAddress(h.address)
    setPort(String(h.port))
    setUsername(h.username)
    setAuth(h.auth)
    setPasswordMode(h.auth === 'password' && !forbidSavedPassword ? 'save_password' : 'auto_key')
    setPassword('')
    setHadPassword(h.auth === 'password' && !h.credential_unreadable)
    setAutoDiscoverAgents(h.auto_discover_agents ?? true)
    setCredentialId(h.auth === 'key' ? h.credential_id : null)
    setJumpId(h.jump_host_id ?? null)
    setTmuxSocket(h.tmux_socket ?? '')
    if (h.jump_host_id || h.tmux_socket) setAdvOpen(true)
    setVersion(h.version)
    setSharedAccount(!!h.shared_account)
    setCredentialUnreadable(!!h.credential_unreadable)
    setCapabilities(h.capabilities ?? null)
    setDiagnostics(h.diagnostics ?? null)
    setCorraldRunning(!!h.corrald_running)
    const muted = syncHostInstallHintMuted(h.id, !!h.install_hints_muted, hintSeq)
    setInstallHintsMuted(muted)
    setSavedHost(h)
    orig.current = { address: h.address, port: String(h.port), username: h.username, auth: h.auth, credentialId: h.auth === 'key' ? h.credential_id : null, jumpId: h.jump_host_id ?? null, tmuxSocket: h.tmux_socket ?? '' }
    loadedRef.current = true
    setHostLoadError('')
    setLoaded(true)
  }, [])

  const loadKeys = useCallback(() => {
    setKeysFailed(false)
    keysCtlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    const cleanups: (() => void)[] = []
    keysLoadedRef.current = false
    const keysCtl = createLoadRetryController<KeyCred[]>({
      load: (signal) => api<KeyCred[]>('GET', '/api/credentials', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => keysLoadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid keys payload')
        keysLoadedRef.current = true
        setKeys((prev) => mergeHostKeys(list, prev, localAddedKeysRef.current, credentialIdRef.current))
        setKeysFailed(false)
      },
      onError: () => {
        setKeysFailed(true)
      },
    })
    keysCtlRef.current = keysCtl
    cleanups.push(bindLoadRetryBrowserEvents(keysCtl, onAuthChange))
    keysCtl.trigger()

    const hostsCtl = createLoadRetryController<Host[]>({
      load: (signal) => api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => hostsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid hosts payload')
        hostsRef.current = list
        setHosts(list)
        setHostsFailed(false)
      },
      onError: () => {
        setHostsFailed(true)
      },
    })
    hostsCtlRef.current = hostsCtl
    cleanups.push(bindLoadRetryBrowserEvents(hostsCtl, onAuthChange))
    hostsCtl.trigger()

    if (!editing) {
      let initKey: number | null = null
      if (typeof window !== 'undefined') {
        const keyParam = new URLSearchParams(window.location.search).get('key')
        const parsedKey = keyParam ? Number(keyParam) : NaN
        if (Number.isInteger(parsedKey) && parsedKey > 0) {
          initKey = parsedKey
          setAuth('key')
          setCredentialId(parsedKey)
        }
      }
      setInitialCredentialId(initKey)
      return () => {
        for (const fn of cleanups) fn()
        if (keysCtlRef.current === keysCtl) keysCtlRef.current = null
        if (hostsCtlRef.current === hostsCtl) hostsCtlRef.current = null
      }
    }

    loadedRef.current = false
    setLoaded(false)
    setHostLoadError('')
    let hintSeq = installHintSyncSeq()
    const hostCtl = createLoadRetryController<Host>({
      load: (signal) => {
        hintSeq = installHintSyncSeq()
        return api<Host>('GET', '/api/hosts/' + id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true })
      },
      hasData: () => loadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (h) => {
        if (!h || typeof h !== 'object' || typeof h.id !== 'number') throw new Error('invalid host payload')
        fill(h, hintSeq)
      },
      onError: ({ error: e }) => {
        setHostLoadError(errorText(e))
      },
    })
    hostCtlRef.current = hostCtl
    cleanups.push(bindLoadRetryBrowserEvents(hostCtl, onAuthChange))
    hostCtl.trigger()

    let sessLoaded = false
    const sessCtl = createLoadRetryController<SessionInfo[]>({
      load: (signal) => api<SessionInfo[]>('GET', '/api/sessions', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => sessLoaded,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid sessions payload')
        sessLoaded = true
        const running = list.filter((s) => s.host_id === id && isActiveSessionState(s.state))
        setHasActiveSession(running.length > 0)
        setHasRunningAgents(running.some((s) => sessionHasAgents(s, sessionAgents(s))))
      },
      onError: () => {},
    })
    cleanups.push(bindLoadRetryBrowserEvents(sessCtl, onAuthChange))
    sessCtl.trigger()

    return () => {
      for (const fn of cleanups) fn()
      if (keysCtlRef.current === keysCtl) keysCtlRef.current = null
      if (hostsCtlRef.current === hostsCtl) hostsCtlRef.current = null
      if (hostCtlRef.current === hostCtl) hostCtlRef.current = null
    }
  }, [editing, id, fill])

  const reopen = async () => {
    if (busy) return
    setBusy(true)
    try {
      const hintSeq = installHintSyncSeq()
      fill(await api<Host>('GET', '/api/hosts/' + id), hintSeq)
      hostCtlRef.current?.markLoaded()
      setErrors({})
      setStale(false)
    } catch (e) {
      toast(errorText(e), true)
    } finally {
      setBusy(false)
    }
  }

  const [generating, setGenerating] = useState(false)
  const generateKey = async () => {
    if (generating) return
    setGenerating(true)
    try {
      const k = await api<KeyCred>('POST', '/api/credentials', { name: generatedKeyName(name), mode: 'generate' })
      localAddedKeysRef.current = [...localAddedKeysRef.current.filter((x) => x.id !== k.id), k]
      keysCtlRef.current?.reload()
      setKeys((ks) => [...ks.filter((x) => x.id !== k.id), k])
      setGeneratedKeyIds((ids) => (ids.includes(k.id) ? ids : [...ids, k.id]))
      formRev.current++ // (now, not after the render: a check answering meanwhile is of the key before)
      setCredentialId(k.id)
      clearErr('credential_id')
    } catch (e) {
      toast(errorText(e), true)
    } finally {
      setGenerating(false)
    }
  }

  // A key there is no need to leave the form for (pages-1105 2.1): imported
  // here, and chosen. (Its dialog is outside the form: its own submit is not
  // the form's.)
  const [importing, setImporting] = useState(false)
  const [importInitialFile, setImportInitialFile] = useState<File | null>(null)
  const [keyDropOver, setKeyDropOver] = useState(false)

  // "alice@10.0.0.5:2222", "ssh://alice@10.0.0.5:2222", or "ssh -p 2222 alice@10.0.0.5"
  // pasted into the address fills user name and port too. Runs on blur and again on submit,
  // since Enter submits without a blur.
  // (forCheck: split as a check of it starts — the split values are the form it is of, not a change after it.)
  const splitAddress = (forCheck = false) => {
    const normalized = normalizeSshPaste(address)
    const parsed = parseHostAddressInput(normalized)
    if (!parsed.changed && normalized === address) return { address, username, port }
    const out = {
      address: parsed.changed ? parsed.address : normalized,
      username: parsed.username ?? username,
      port: parsed.port ?? port,
    }
    setAddress(out.address)
    setUsername(out.username)
    setPort(out.port)
    clearErr('address', 'username', 'port')
    if (forCheck) checkedOf.current = JSON.stringify([out.address, out.port, out.username, auth, password, credentialId, jumpId])
    const toastKey = addressSplitToastKey(parsed)
    if (toastKey) toast(t(toastKey))
    return out
  }
  const [advOpen, setAdvOpen] = useState(false)

  // Focus to a field by its name as the server says it (one with no list
  // to choose from, a key: the button beside its message).
  const focusField = (f: string) => {
    if (f === 'jump_host_id' || f === 'tmux_socket') setAdvOpen(true)
    const id: Record<string, string> = { name: 'h-name', address: 'h-addr', port: 'h-port', username: 'h-user', password: 'h-pass', credential_id: 'h-key', jump_host_id: 'h-jump', tmux_socket: 'h-tmux-socket' }
    const el = (id[f] && document.getElementById(id[f])) || (f === 'credential_id' ? document.getElementById('h-key-new') : f === 'auth' ? document.querySelector<HTMLElement>('[aria-labelledby="auth-label"] button') : null)
    el?.focus()
  }

  // The form as it is sent: to save, to check, or to put the key on the host with.
  const formBody = (a: { address: string; username: string; port: string }) => ({
    name,
    address: a.address,
    port: a.port === '' ? 22 : Number(a.port), // (left empty: the usual SSH port)
    username: a.username,
    auth,
    password: auth === 'password' ? password : '',
    credential_id: auth === 'key' ? credentialId : null,
    jump_host_id: jumpId,
    tmux_socket: tmuxSocket.trim(),
    auto_discover_agents: autoDiscoverAgents,
  })
  // Checked here as the server would first, every field at fault marked at
  // once, the focus on the first; false where any is.
  const checkFields = (a: { address: string; username: string; port: string }) => {
    const found = hostFormErrors({ name, address: a.address, port: a.port, username: a.username, auth, credentialId, password, hadPassword, tmuxSocket })
    if (found.length === 0) return true
    setErrors(Object.fromEntries(found.map(([f, k]) => [f, t(k)])))
    focusField(found[0][0])
    return false
  }
  // What the server refused of the form (a field, the host changed, …): shown as Save shows it.
  const showRefusal = (err: unknown) => {
    const field = err instanceof ApiError ? err.field : undefined
    setStale(err instanceof ApiError && err.code === 'host_changed')
    setErrors({ [field ?? '']: err instanceof ApiError && err.code === 'invalid_field' ? fieldMessage(field, err.message) : errorText(err) })
    if (field) requestAnimationFrame(() => focusField(field))
  }
  // A check's finding on the form: its reason on the field it belongs to;
  // all of it in the box by the buttons.
  const showCheck = (c: HostCheck, forSave: boolean, body: ReturnType<typeof formBody>, submitGen?: number) => {
    setCheck({ c, forSave, body })
    if (c.ok && c.capabilities) {
      setCapabilities(c.capabilities)
    }
    if (c.ok && c.diagnostics) {
      setDiagnostics(c.diagnostics)
    }
    if (c.ok && c.shared_account) {
      setSharedAccount(true)
    }
    if (c.ok && c.fingerprint && c.host_key_token) {
      setTrustedHostKey({ fingerprint: c.fingerprint, token: c.host_key_token })
    }
    if (!c.ok && c.stage === 'hostkey' && (c.reason === 'unknown' || c.reason === 'changed') && c.fingerprint) {
      setKeepCorrald(null)
      setHostKeyPrompt({
        kind: 'host',
        mode: c.reason === 'unknown' ? 'first' : 'changed',
        fingerprint: c.fingerprint,
        expected: c.expected,
        corraldEnabled: c.corrald_enabled,
        forSave,
        body,
        submitGen: submitGen ?? authGen(),
      })
    }
    if (!c.ok && c.field) {
      setErrors({ [c.field]: checkText(c, auth, false) })
      if (tab === 'connection') requestAnimationFrame(() => focusField(c.field!))
    }
  }
  // (null: the form changed while it ran — its answer is not of this form.)
  const runCheck = async (
    body: ReturnType<typeof formBody>,
    opts?: { acceptFingerprint?: string; keepCorrald?: boolean },
  ) => {
    setChecking(true)
    const rev = formRev.current
    const acceptFP = opts?.acceptFingerprint ?? trustedHostKey?.fingerprint
    try {
      const c = await api<HostCheck>(
        'POST',
        '/api/hosts/test',
        {
          ...body,
          id: editing ? id : 0,
          verify_first_use: true,
          ...(acceptFP ? { accept_fingerprint: acceptFP } : {}),
          ...(opts?.keepCorrald !== undefined ? { keep_corrald: opts.keepCorrald } : {}),
        },
        { timeoutMs: 60000 },
      )
      return rev === formRev.current ? c : null
    } finally {
      setChecking(false)
    }
  }
  const connChanged = (body: ReturnType<typeof formBody>) => {
    const o = orig.current
    if (!editing || !o) return true
    return o.address !== body.address || o.port !== String(body.port) || o.username !== body.username || o.auth !== body.auth || o.credentialId !== body.credential_id || o.jumpId !== body.jump_host_id || (auth === 'password' && password !== '')
  }

  const save = async (
    body: ReturnType<typeof formBody>,
    opts?: { hostKeyToken?: string; skipAutoProbe?: boolean; successToast?: string; submitGen?: number },
  ) => {
    const startGen = opts?.submitGen ?? authGen()
    if (authGen() !== startGen) return
    setBusy(true)
    const tok = opts?.hostKeyToken ?? trustedHostKey?.token
    const payload = tok ? { ...body, host_key_token: tok } : body
    try {
      const returnPath = resolveHostEditReturnPath(typeof location !== 'undefined' ? location.search : '', getPrefs().defaultHome, { saved: true })
      if (editing) {
        const updated = await api<Host>('PUT', '/api/hosts/' + id, { ...payload, version })
        if (authGen() !== startGen) {
          setBusy(false)
          return
        }
        const displayName = name.trim() || String(body.address)
        toast(
          opts?.successToast ??
            t(tok && !updated.host_key_trusted ? 'hosts.savedHostKeyNotPinnedToast' : 'hosts.savedToast', { name: displayName }),
        )
        setPassword('')
        setGeneratedKeyIds([])
        setInstalledKeyTargets({})
        navigate(returnPath)
        return
      }
      const created = await api<Host>('POST', '/api/hosts', payload)
      if (authGen() !== startGen) {
        setBusy(false)
        return
      }
      rememberJustAddedHost(created)
      if (tok && !created.host_key_trusted) rememberJustAddedHostKeyNotPinned()
      if (opts?.successToast) {
        toast(opts.successToast)
      } else if (body.auth === 'key') {
        toast(t('host.savedExistingKeyToast'))
      }
      if (!created.capabilities && created.auth !== 'ask' && !opts?.skipAutoProbe) {
        void api('POST', `/api/hosts/${created.id}/probe`, undefined, { timeoutMs: 30000 }).catch(() => {})
      }
      setPassword('')
      setGeneratedKeyIds([])
      setInstalledKeyTargets({})
      if (!opts?.skipAutoProbe && !boot?.corrald_admin_disabled && created.auth !== 'ask') {
        try {
          const st = await getHostCorrald(created.id)
          if (authGen() !== startGen) {
            setBusy(false)
            return
          }
          if (shouldPromptCorraldOnboarding(st, { adminDisabled: boot?.corrald_admin_disabled, auth: created.auth })) {
            setBusy(false)
            setCorraldOnboarding({ host: created, status: st, returnPath, submitGen: startGen })
            return
          }
        } catch {
          if (authGen() !== startGen) {
            setBusy(false)
            return
          }
          // Non-fatal: continue directly when corrald status endpoint is unavailable.
        }
      }
      if (authGen() !== startGen) {
        setBusy(false)
        return
      }
      navigate(returnPath)
    } catch (err) {
      if (authGen() !== startGen) {
        setBusy(false)
        return
      }
      showRefusal(err)
      setBusy(false)
    }
  }

  const runAutoKeyProvision = async (
    body: ReturnType<typeof formBody>,
    opId: string,
    installPw: string,
    opts?: { acceptFingerprint?: string; keepCorrald?: boolean; submitGen?: number },
  ) => {
    const startGen = opts?.submitGen ?? authGen()
    setChecking(true)
    setErrors({})
    setCheck(null)
    try {
      const r = await api<HostCheck & { switched?: boolean; host?: Host; credential?: KeyCred }>(
        'POST',
        '/api/hosts/install-key',
        {
          ...body,
          id: editing ? id : 0,
          auth: 'key',
          password: '',
          credential_id: null,
          generate_key_name: generatedKeyName(name.trim() || body.address),
          save_generated_key: true,
          switch_to_key: editing,
          ...(editing && version !== undefined ? { version } : {}),
          operation_id: opId,
          install_password: installPw,
          verify_first_use: true,
          ...(opts?.acceptFingerprint ? { accept_fingerprint: opts.acceptFingerprint } : {}),
          ...(opts?.keepCorrald !== undefined ? { keep_corrald: opts.keepCorrald } : {}),
        },
        { timeoutMs: 90000 },
      )
      if (authGen() !== startGen) {
        autoKeyOpRef.current = null
        return
      }
      if (!r.ok && r.stage === 'hostkey' && (r.reason === 'unknown' || r.reason === 'changed') && r.fingerprint) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'auto_key',
          mode: r.reason === 'unknown' ? 'first' : 'changed',
          fingerprint: r.fingerprint,
          expected: r.expected,
          corraldEnabled: r.corrald_enabled,
          body,
          submitGen: startGen,
        })
        return
      }
      autoKeyOpRef.current = null
      if (!r.ok) {
        showCheck(r, false, body, startGen)
        return
      }
      setPassword('')
      if (editing && r.switched) {
        toast(t('host.savedAutoKeyToast'))
        navigate(resolveHostEditReturnPath(typeof location !== 'undefined' ? location.search : '', getPrefs().defaultHome, { saved: true }))
        return
      }
      const createdCredId = r.created_credential_id ?? r.credential?.id ?? null
      if (!editing && createdCredId) {
        const keyBody = { ...body, auth: 'key' as Auth, password: '', credential_id: createdCredId }
        await save(keyBody, {
          hostKeyToken: r.host_key_token,
          successToast: t('host.savedAutoKeyToast'),
          submitGen: startGen,
        })
      }
    } catch (err) {
      autoKeyOpRef.current = null
      if (authGen() !== startGen) return
      showRefusal(err)
    } finally {
      setChecking(false)
    }
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || checking || generating) return
    const submitGen = authGen()
    const a = splitAddress(true)
    if (auth === 'password' && passwordMode === 'auto_key') {
      const found = hostFormErrors({
        name,
        address: a.address,
        port: a.port,
        username: a.username,
        auth: 'password',
        credentialId: null,
        password,
        hadPassword: false,
        tmuxSocket,
      })
      if (found.length > 0) {
        setErrors(Object.fromEntries(found.map(([f, k]) => [f, t(k)])))
        focusField(found[0][0])
        return
      }
      const body = formBody(a)
      const pwOnce = password
      const opId = makeInstallKeyOperationId()
      setPassword('')
      autoKeyOpRef.current = { opId, password: pwOnce }
      await runAutoKeyProvision(body, opId, pwOnce, { submitGen })
      return
    }
    if (!checkFields(a)) return
    setErrors({})
    const body = formBody(a)
    // If the user already ran a passing Test for these exact connection fields,
    // save directly using the verified host_key_token from that Test.
    if (check?.c.ok) {
      await save(body, { hostKeyToken: check.c.host_key_token || trustedHostKey?.token, submitGen })
      return
    }
    setCheck(null)
    // (A new host, or its connection changed: connected to first. Only the name or its own settings: saved.)
    if (connChanged(body)) {
      let c: HostCheck | null
      try {
        c = await runCheck(body)
      } catch (err) {
        if (authGen() !== submitGen) return
        showRefusal(err)
        return
      }
      if (authGen() !== submitGen) return
      if (!c) return // (changed meanwhile: neither said nor saved — Save again checks what it is now)
      if (!c.ok) return showCheck(c, true, body, submitGen)
      await save(body, { hostKeyToken: c.host_key_token || trustedHostKey?.token, submitGen })
      return
    }
    await save(body, { submitGen })
  }

  const testOnly = async () => {
    if (busy || checking || generating) return
    const a = splitAddress(true)
    if (!checkFields(a)) return
    setErrors({})
    setCheck(null)
    const body = formBody(a)
    try {
      const c = await runCheck(body)
      if (c) showCheck(c, false, body)
    } catch (err) {
      showRefusal(err)
    }
  }
  // Verify and pin an untrusted jump host directly without leaving the form (B17).
  const verifyJumpHost = async (jh: Host, opts?: { acceptFingerprint?: string; keepCorrald?: boolean }) => {
    if (trustingJump) return
    setTrustingJump(true)
    try {
      const r = await api<HostCheck>(
        'POST',
        '/api/hosts/test',
        {
          id: jh.id,
          name: jh.name,
          address: jh.address,
          port: jh.port,
          username: jh.username,
          auth: jh.auth,
          credential_id: jh.auth === 'key' ? jh.credential_id : null,
          jump_host_id: jh.jump_host_id,
          tmux_socket: jh.tmux_socket ?? '',
          verify_first_use: true,
          ...(opts?.acceptFingerprint ? { accept_fingerprint: opts.acceptFingerprint, pin_host_key: true } : {}),
          ...(opts?.keepCorrald !== undefined ? { keep_corrald: opts.keepCorrald } : {}),
        },
        { timeoutMs: 60000 },
      )
      if (!r.ok && r.stage === 'hostkey' && (r.reason === 'unknown' || r.reason === 'changed') && r.fingerprint) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'jump',
          jumpHost: jh,
          mode: r.reason === 'unknown' ? 'first' : 'changed',
          fingerprint: r.fingerprint,
          expected: r.expected,
          corraldEnabled: r.corrald_enabled,
        })
        return
      }
      setHostKeyPrompt(null)
      if (r.ok) {
        setHosts((prev) => prev?.map((x) => (x.id === jh.id ? { ...x, host_key_trusted: true } : x)) ?? prev)
        setCheck(null)
        clearErr('jump_host_id')
        toast(t('host.check.jump.trustedToast', { name: jh.name }))
      } else {
        toast(checkText(r, jh.auth), true)
      }
    } catch (err) {
      setHostKeyPrompt(null)
      toast(errorText(err), true)
    } finally {
      setTrustingJump(false)
    }
  }
  const probeSavedHost = async () => {
    if (!editing || id === undefined || busy || checking || generating) return
    setChecking(true)
    setErrors({})
    setCheck(null)
    try {
      const r = await api<HostCheck & { host?: Host }>('POST', `/api/hosts/${id}/probe`, undefined, { timeoutMs: 60000 })
      if (r.host) {
        setSavedHost(r.host)
        if (r.host.capabilities) setCapabilities(r.host.capabilities)
        if (r.host.diagnostics) setDiagnostics(r.host.diagnostics)
      }
      showCheck(r, false, formBody({ address, username, port }))
    } catch (err) {
      showRefusal(err)
    } finally {
      setChecking(false)
    }
  }
  const hasUnsavedConnChanges =
    editing &&
    hasUnsavedHostConnectionChanges(orig.current, {
      address,
      port,
      username,
      auth,
      credentialId,
      jumpId,
      tmuxSocket,
      password,
    })
  const hasUnsavedForm = hasUnsavedHostFormChanges({
    editing,
    loaded,
    savedName: savedHost?.name,
    savedConn: orig.current,
    initialCredentialId,
    name,
    address,
    port,
    username,
    auth,
    credentialId,
    jumpId,
    tmuxSocket,
    password,
    generatedKeyIds,
  })
  const hasUnsavedFormRef = useRef(hasUnsavedForm)
  hasUnsavedFormRef.current = !(corraldOnboarding && corraldOnboarding.returnPath) && hasUnsavedForm
  useEffect(() => registerDraftCheck(() => hasUnsavedFormRef.current, { alwaysConfirm: true }), [])
  const corraldFetchedHostIdRef = useRef<number | null>(null)
  useEffect(() => {
    if (!editing || id === undefined) return
    setCorraldStatus(readCachedCorrald(id)?.status ?? null)
    corraldFetchedHostIdRef.current = null
    return subscribeHostCorrald(id, (s) => {
      setCorraldStatus(s)
      if (s) setCorraldRunning(isCorraldEffectivelyRunning(s))
    })
  }, [editing, id])
  useEffect(() => {
    if (
      !editing ||
      !savedHost ||
      savedHost.corrald_running ||
      savedHost.auth === 'ask' ||
      boot?.corrald_admin_disabled ||
      tab !== 'connection' ||
      corraldStatus !== null ||
      corraldFetchedHostIdRef.current === savedHost.id
    ) {
      return
    }
    corraldFetchedHostIdRef.current = savedHost.id
    const ctl = new AbortController()
    const fetchGen = authGen()
    void getHostCorrald(savedHost.id, ctl.signal)
      .then((s) => {
        if (ctl.signal.aborted || authGen() !== fetchGen) return
        setCorraldStatus(s)
        if (s) setCorraldRunning(isCorraldEffectivelyRunning(s))
        publishHostCorrald(savedHost.id, s, s === null)
      })
      .catch(() => {
        // Non-fatal: keep banner hidden when corrald status cannot be confirmed.
      })
    return () => ctl.abort()
  }, [editing, savedHost, boot?.corrald_admin_disabled, tab, corraldStatus])
  const savedTarget = savedHost
    ? `${savedHost.username}@${savedHost.address}${savedHost.port && savedHost.port !== 22 ? ':' + savedHost.port : ''}`
    : orig.current
      ? `${orig.current.username}@${orig.current.address}${orig.current.port && orig.current.port !== '22' ? ':' + orig.current.port : ''}`
      : username && address
        ? `${username}@${address}`
        : undefined
  const savedAuth = savedHost?.auth ?? orig.current?.auth ?? auth
  const showCorraldBanner = shouldShowHostEditCorraldBanner({
    editing,
    loaded,
    corraldRunning,
    corraldStatus,
    adminDisabled: boot?.corrald_admin_disabled,
    savedAuth,
    hasUnsavedConnChanges,
  })
  // Auto-run capability check (?check=1) or open the switch-to-key dialog (?switchKey=1) once on load.
  const autoChecked = useRef(false)
  const testOnlyRef = useRef(testOnly)
  testOnlyRef.current = testOnly
  const openSwitchToKeyRef = useRef<() => void>(() => {})
  useEffect(() => {
    if (!editing || !loaded || autoChecked.current) return
    const params = new URLSearchParams(window.location.search)
    const wantCheck = params.get('check') === '1'
    const wantSwitchKey = params.get('switchKey') === '1'
    const wantTab = params.get('tab')
    if (!wantCheck && !wantSwitchKey && !wantTab) return
    autoChecked.current = true
    params.delete('check')
    params.delete('switchKey')
    params.delete('tab')
    const qs = params.toString()
    window.history.replaceState(null, '', window.location.pathname + (qs ? '?' + qs : '') + window.location.hash)
    if (wantSwitchKey) {
      setTab('connection')
      openSwitchToKeyRef.current()
    } else if (wantCheck && auth !== 'ask' && !credentialUnreadable) {
      setTab('tools')
      void testOnlyRef.current()
    } else if (wantTab === 'tools') {
      setTab('tools')
    }
  }, [editing, loaded, auth, credentialUnreadable])
  // Use the current form values (including name and tmux_socket edited after
  // the failed check) rather than a stale snapshot from check time (B03).
  const saveAnyway = () => {
    if (busy || checking || !check) return
    const a = splitAddress()
    if (!checkFields(a)) return
    const body = formBody(a)
    setCheck(null)
    setErrors({})
    void save(body, { skipAutoProbe: true })
  }
  // A field of the connection changed after a check: what it found is not of this.
  const checkedOf = useRef('')
  useEffect(() => {
    const now = JSON.stringify([address, port, username, auth, password, credentialId, jumpId])
    if (checkedOf.current && now !== checkedOf.current) {
      setCheck(null)
      setTrustedHostKey(null)
      formRev.current++
    }
    checkedOf.current = now
  }, [address, port, username, auth, password, credentialId, jumpId])

  // The key put on the host with a password typed once (its own dialog).
  const [installing, setInstalling] = useState(false)
  const [switchingKey, setSwitchingKey] = useState(false)

  const openSwitchToKey = () => {
    if (busy || checking || generating) return
    const a = splitAddress(true)
    const found = hostFormErrors({ name, address: a.address, port: a.port, username: a.username, auth: 'ask', credentialId: null })
    if (found.length > 0) {
      setErrors(Object.fromEntries(found.map(([f, k]) => [f, t(k)])))
      focusField(found[0][0])
      return
    }
    setErrors({})
    setSwitchingKey(true)
  }
  openSwitchToKeyRef.current = openSwitchToKey

  const fe = (f: string) => errors[f] || undefined
  const portLong = !!check && !check.c.ok && check.c.field === 'port' && !!fe('port')
  // Hosts this one can go through: the user's others that are reached
  // directly and have a saved credential (and the one chosen, whatever it is now).
  const jumpChoices = (hosts ?? []).filter((h) => h.id === jumpId || (h.id !== id && !h.jump_host_id && h.auth !== 'ask'))
  // The chosen one, when it is not (yet) among them: still shown as chosen.
  const jumpMissing = jumpId !== null && !jumpChoices.some((h) => h.id === jumpId)
  const selectedJump = jumpId !== null ? jumpChoices.find((h) => h.id === jumpId) : undefined
  const selectedKey = keys.find((k) => k.id === credentialId)
  const duplicateName = hasDuplicateHostName(name, address, hosts, id)
  const unusedGeneratedKeys = keys.filter(
    (k) => generatedKeyIds.includes(k.id) && k.id !== orig.current?.credentialId,
  )
  const installedUnusedKeys = unusedGeneratedKeys.filter((k) => !!installedKeyTargets[k.id])
  const installedUnusedTargets = [...new Set(installedUnusedKeys.map((k) => installedKeyTargets[k.id]))]
  const requestLeave = () => {
    if (unusedGeneratedKeys.length > 0) {
      setLeaveDeleteError('')
      setLeavePrompt(true)
      return
    }
    navigate(resolveHostEditReturnPath(typeof location !== 'undefined' ? location.search : '', getPrefs().defaultHome, { saved: false }))
  }
  const deleteUnusedAndLeave = async () => {
    if (leavingBusy) return
    setLeavingBusy(true)
    setLeaveDeleteError('')
    const results = await Promise.allSettled(unusedGeneratedKeys.map((k) => api('DELETE', '/api/credentials/' + k.id)))
    const failed: { key: KeyCred; reason: string }[] = []
    const succeededIds = new Set<number>()
    results.forEach((res, i) => {
      const k = unusedGeneratedKeys[i]
      if (res.status === 'fulfilled') {
        succeededIds.add(k.id)
      } else {
        failed.push({ key: k, reason: errorText(res.reason) })
      }
    })
    if (succeededIds.size > 0) {
      localAddedKeysRef.current = localAddedKeysRef.current.filter((k) => !succeededIds.has(k.id))
      setKeys((ks) => ks.filter((k) => !succeededIds.has(k.id)))
      setGeneratedKeyIds((ids) => ids.filter((kid) => !succeededIds.has(kid)))
    }
    setLeavingBusy(false)
    if (failed.length > 0) {
      const msg = t('host.unusedKeyDeleteFailed', {
        names: formatList(failed.map((f) => f.key.name)),
        reason: failed[0].reason,
      })
      setLeaveDeleteError(msg)
      toast(msg, true)
      return
    }
    setGeneratedKeyIds([])
    setInstalledKeyTargets({})
    setLeavePrompt(false)
    navigate(resolveHostEditReturnPath(typeof location !== 'undefined' ? location.search : '', getPrefs().defaultHome, { saved: false }))
  }
  if (!loaded) {
    return (
      <main className={'page page-form host-edit-page' + (desk ? ' is-desk' : '')}>
        {desk ? (
          <header className="desk-bar host-form-bar">
            <div className="page-head host-form-bar-head">
              <BackButton onClick={requestLeave} />
              <h1>{t('host.editTitle')}</h1>
            </div>
          </header>
        ) : (
          <div className="page-head">
            <BackButton onClick={requestLeave} />
            <h1>{t('host.editTitle')}</h1>
          </div>
        )}
        <div className="host-form-canvas">
          {hostLoadError ? (
            <LoadError text={hostLoadError} onRetry={() => hostCtlRef.current?.retryNow()} />
          ) : (
            <p className="loading">{t('common.loading')}</p>
          )}
        </div>
      </main>
    )
  }

  return (
    <main className={'page page-form host-edit-page' + (desk ? ' is-desk' : '')}>
      {desk ? (
        <header className="desk-bar host-form-bar">
          <div className="page-head host-form-bar-head">
            <BackButton onClick={requestLeave} />
            <h1>{editing ? t('host.editTitle') : t('host.newTitle')}</h1>
          </div>
          {editing && (
            <div className="seg host-edit-tabs is-bar" role="tablist" aria-label={t('host.editTitle')}>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'connection'}
                aria-pressed={tab === 'connection'}
                onClick={() => setTab('connection')}
              >
                {t('host.tab.connection')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'tools'}
                aria-pressed={tab === 'tools'}
                onClick={() => setTab('tools')}
              >
                {t('host.tab.tools')}
              </button>
            </div>
          )}
        </header>
      ) : (
        <>
          <div className="page-head">
            <BackButton onClick={requestLeave} />
            <h1>{editing ? t('host.editTitle') : t('host.newTitle')}</h1>
          </div>
          {editing && (
            <div className="seg host-edit-tabs" role="tablist" aria-label={t('host.editTitle')}>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'connection'}
                aria-pressed={tab === 'connection'}
                onClick={() => setTab('connection')}
              >
                {t('host.tab.connection')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'tools'}
                aria-pressed={tab === 'tools'}
                onClick={() => setTab('tools')}
              >
                {t('host.tab.tools')}
              </button>
            </div>
          )}
        </>
      )}
      <div className="host-form-canvas">
      {(!editing || tab === 'connection') && (
      <form className="form host-edit-form" onSubmit={submit} noValidate>
        {!editing && <p className="hint">{t('host.newIntro')}</p>}
        {/* (Held while a check runs: what is saved after it is what was checked.) */}
        <fieldset className="form-hold" disabled={checking}>
        <div className="row2 host-row-addr">
          <Field label={t('host.address')} htmlFor="h-addr" error={fe('address')}>
            <input id="h-addr" className="input" value={address} onChange={(e) => { setAddress(e.target.value); clearErr('address') }} onBlur={() => splitAddress()} placeholder={t('host.addressPlaceholder')}
              autoCapitalize="none" autoCorrect="off" spellCheck={false} inputMode="url" required aria-invalid={!!fe('address')} />
          </Field>
          {/* (A Field as the others, its error under it: ux1101 PG-19.) */}
          <div className="port">
            <Field label={t('host.port')} htmlFor="h-port" error={portLong ? undefined : fe('port')}>
              <input id="h-port" className="input" value={port} onChange={(e) => { setPort(e.target.value.replace(/\D/g, '')); clearErr('port') }} inputMode="numeric" placeholder="22" aria-invalid={!!fe('port')} aria-describedby={portLong ? 'h-port-err' : undefined} />
            </Field>
          </div>
        </div>
        {/* (A connection's reason on the port, longer than its narrow box: under the row, its width.) */}
        {portLong && (
          <p className="err" id="h-port-err" role="alert">
            {fe('port')}
          </p>
        )}
        <div className="host-row-2col">
          <Field
            label={t('host.username')}
            htmlFor="h-user"
            error={fe('username')}
            hint={sharedAccount ? t('host.sharedAccountNotice') : !editing ? t('host.usernameSharedHint') : undefined}
          >
            <input
              id="h-user"
              className="input"
              value={username}
              onChange={(e) => { setUsername(e.target.value); clearErr('username') }}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              required
              aria-invalid={!!fe('username')}
              aria-describedby={fe('username') || sharedAccount || !editing ? 'h-user-desc' : undefined}
            />
            <div className="host-preset-chips" role="group" aria-label={t('host.usernamePresets')}>
              {HOST_USERNAME_PRESETS.map((u) => {
                const active = username === u
                return (
                  <button
                    key={u}
                    type="button"
                    className={'preset-chip' + (active ? ' is-active' : '')}
                    aria-pressed={active}
                    onClick={() => { setUsername(u); clearErr('username') }}
                  >
                    {u}
                  </button>
                )
              })}
            </div>
          </Field>
          {/* (Optional: left empty, the host is called by its address — said in the box as it will be.) */}
          <Field
            label={t('host.name')}
            htmlFor="h-name"
            error={fe('name')}
            hint={duplicateName ? t('host.duplicateNameWarn', { name: duplicateName }) : undefined}
            optional
          >
            <input id="h-name" className="input" value={name} onChange={(e) => { setName(e.target.value); clearErr('name') }} placeholder={address.trim() ? t('host.nameDefault', { addr: address.trim() }) : t('host.namePlaceholder')} aria-invalid={!!fe('name')} />
          </Field>
        </div>

        <div className="field field-group-start">
          <span className="field-label" id="auth-label">{t('host.auth')}</span>
          <div className="seg host-auth-seg" role="group" aria-labelledby="auth-label">
            {(['key', 'password'] as const).map((a) => (
              <button
                type="button"
                key={a}
                aria-pressed={auth === a}
                onClick={() => {
                  setAuth(a)
                  if (a !== 'key') {
                    setImporting(false)
                    setImportInitialFile(null)
                  }
                  if (a === 'password' && forbidSavedPassword) setPasswordMode('auto_key')
                  clearErr('auth', 'password', 'credential_id')
                }}
              >
                {a === 'password' ? t('host.authPassword') : t('host.authKey')}
              </button>
            ))}
          </div>
          {fe('auth') && (
            <p className="err" role="alert">
              {fe('auth')}
            </p>
          )}
        </div>

        {editing && credentialUnreadable && auth !== 'ask' && (
          <div className="host-check is-bad" role="alert">
            <TriangleAlert size={18} aria-hidden="true" />
            <div className="host-check-text">
              <p>{t('host.credentialUnreadable')}</p>
              <p className="hint">{t('host.credentialUnreadableHint')}</p>
            </div>
          </div>
        )}

        {auth === 'password' && (
          <>
            <Field label={t('host.password')} htmlFor="h-pass" error={fe('password')} hint={hadPassword && passwordMode === 'save_password' ? t('host.passwordStored') : undefined}>
              <input id="h-pass" className="input" type="password" autoComplete="new-password" value={password} onChange={(e) => { setPassword(e.target.value); clearErr('password') }}
                placeholder={hadPassword && passwordMode === 'save_password' ? t('host.passwordKeep') : ''} aria-invalid={!!fe('password')} />
            </Field>
            <div className="host-pw-mode" role="radiogroup" aria-label={t('host.passwordMode.title')}>
              <span className="field-label">{t('host.passwordMode.title')}</span>
              <div className="host-pw-mode-grid">
              <label className={'host-pw-mode-card' + (passwordMode === 'auto_key' ? ' is-selected' : '')}>
                <input
                  type="radio"
                  name="host-pw-mode"
                  value="auto_key"
                  checked={passwordMode === 'auto_key'}
                  onChange={() => {
                    setPasswordMode('auto_key')
                    clearErr('auth', 'password')
                  }}
                />
                <span className="host-pw-mode-text">
                  <strong>{t('host.passwordMode.autoKey')}</strong>
                  <small>{t('host.passwordMode.autoKeyHint')}</small>
                </span>
              </label>
              <label
                className={
                  'host-pw-mode-card' +
                  (passwordMode === 'save_password' ? ' is-selected' : '') +
                  (forbidSavedPassword ? ' is-disabled' : '')
                }
              >
                <input
                  type="radio"
                  name="host-pw-mode"
                  value="save_password"
                  checked={passwordMode === 'save_password'}
                  disabled={forbidSavedPassword}
                  onChange={() => {
                    setPasswordMode('save_password')
                    clearErr('auth', 'password')
                  }}
                />
                <span className="host-pw-mode-text">
                  <strong>{t('host.passwordMode.savePassword')}</strong>
                  <small>{forbidSavedPassword ? t('host.passwordMode.savePasswordDisabled') : t('host.passwordMode.savePasswordHint')}</small>
                </span>
              </label>
              </div>
            </div>
          </>
        )}
        {auth === 'ask' && (
          <div className="host-ask-note">
            <p className="host-ask-lead">{t('host.legacyAskNotice')}</p>
            <p className="host-ask-title">{t('host.askMissingTitle')}</p>
            <ul className="host-ask-list">
              {ASK_AUTH_MISSING_KEYS.map((k) => (
                <li key={k}>{t(k)}</li>
              ))}
            </ul>
            <div className="host-key-guide-acts">
              <button type="button" id="h-switch-key-btn" className="btn btn-primary" onClick={openSwitchToKey} disabled={busy || checking || generating}>
                <Upload size={16} />
                {t('host.switchKeyBtn')}
              </button>
            </div>
          </div>
        )}
        {auth === 'key' && (
          <div
            className={'field host-key-panel' + (keyDropOver ? ' is-drop' : '')}
            onDragOver={(e: DragEvent) => {
              if (![...e.dataTransfer.types].includes('Files')) return
              e.preventDefault()
              setKeyDropOver(true)
            }}
            onDragLeave={() => setKeyDropOver(false)}
            onDrop={(e: DragEvent) => {
              setKeyDropOver(false)
              if (!e.dataTransfer.files.length) return
              e.preventDefault()
              setImportInitialFile(e.dataTransfer.files[0])
              setImporting(true)
            }}
          >
            <label htmlFor="h-key">{t('host.key')}</label>
            {keys.length > 0 ? (
              <select id="h-key" className="select" value={credentialId ?? ''} onChange={(e) => { setCredentialId(e.target.value ? Number(e.target.value) : null); clearErr('credential_id') }} aria-invalid={!!fe('credential_id')}>
                <option value="">—</option>
                {keys.map((k) => (
                  <option key={k.id} value={k.id}>{formatKeyOptionLabel(k, keys)}</option>
                ))}
              </select>
            ) : keysFailed ? (
              <LoadError text={t('host.keysFailed')} onRetry={loadKeys} />
            ) : (
              <p className="hint">{t('host.keyNone')}</p>
            )}
            {fe('credential_id') && <p className="err" role="alert">{fe('credential_id')}</p>}
            <div className="key-acts">
              {!selectedKey && (
                <button type="button" id="h-switch-key-btn" className="btn" onClick={openSwitchToKey} disabled={busy || checking || generating}>
                  <Upload size={15} />
                  {keys.length === 0 ? t('host.installKeyNewRecommended') : t('host.installKeyNew')}
                </button>
              )}
              <button type="button" id="h-key-new" className="btn" onClick={generateKey} disabled={generating}>
                <KeyRound size={15} />
                {t('host.keyGenerateNew')}
              </button>
              <button
                type="button"
                className="btn"
                onClick={() => {
                  setImportInitialFile(null)
                  setImporting(true)
                }}
              >
                <Import size={15} />
                {t('keys.import')}
              </button>
            </div>
            {selectedKey && (
              <div className={generatedKeyIds.includes(selectedKey.id) ? 'host-generated-key-card' : 'host-selected-key-card'}>
                <p className="hint">
                  {generatedKeyIds.includes(selectedKey.id) ? t('host.keyGeneratedHint') : t('host.keyHint')}
                </p>
                <div className="pubkey">
                  <code>{selectedKey.public_key}</code>
                  <CopyButton text={selectedKey.public_key} label={t('host.copyPubKey')} />
                </div>
                <div className="key-acts">
                  <button type="button" id="h-key-install" className="btn" onClick={() => setInstalling(true)} disabled={busy || checking}>
                    <Upload size={15} />
                    {t('host.installKey')}
                  </button>
                </div>
              </div>
            )}
          </div>
        )}

        <label className="host-discover-check">
          <input
            type="checkbox"
            checked={autoDiscoverAgents}
            onChange={(e) => setAutoDiscoverAgents(e.target.checked)}
          />
          <span className="host-discover-text">
            <strong>{t('host.autoDiscover')}</strong>
            <small>{t('host.autoDiscoverHint')}</small>
          </span>
        </label>

        <details className="adv" open={advOpen} onToggle={(e) => setAdvOpen(e.currentTarget.open)}>
          <summary>
            <ChevronRight size={16} />
            {t('host.advanced')}
          </summary>
          <div className="form">
            <Field label={t('host.jump')} htmlFor="h-jump" hint={t('host.jumpHint')} error={fe('jump_host_id')}>
              <select
                id="h-jump"
                className="select"
                value={jumpId ?? ''}
                onChange={(e) => { setJumpId(e.target.value ? Number(e.target.value) : null); clearErr('jump_host_id') }}
                aria-invalid={!!fe('jump_host_id')}
                aria-describedby="h-jump-desc"
              >
                <option value="">{t('host.jumpNone')}</option>
                {jumpMissing && <option value={jumpId!}>{hostsFailed ? t('host.jumpUnknown') : hosts === null ? t('common.loading') : t('host.jumpGone')}</option>}
                {jumpChoices.map((h) => {
                  const disambig = hostDisambiguationText(h, jumpChoices, {
                    relTime,
                    lastConnectedLabel: (when) => t('hosts.lastConnected', { when }),
                    neverConnectedLabel: t('hosts.neverConnected'),
                  })
                  const target = `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`
                  const parts = [target]
                  if (disambig) parts.push(disambig)
                  if (!h.host_key_trusted) parts.push(t('host.jumpUntrustedTag'))
                  return (
                    <option key={h.id} value={h.id}>
                      {t('host.jumpOption', { name: h.name, target: parts.join(' · ') })}
                    </option>
                  )
                })}
              </select>
              {selectedJump && !selectedJump.host_key_trusted && (
                <div className="host-check-acts">
                  <span className="hint">{t('host.jumpUntrustedHint')}</span>
                  <button
                    type="button"
                    className="btn"
                    disabled={trustingJump || busy || checking}
                    onClick={() => void verifyJumpHost(selectedJump)}
                  >
                    {trustingJump ? t('host.connecting') : t('host.check.jump.trustBtn', { name: selectedJump.name })}
                  </button>
                </div>
              )}
              {hostsFailed && (
                <p className="err" role="alert">
                  {t('host.jumpLoadFailed')}{' '}
                  <button type="button" className="btn btn-ghost" onClick={loadHosts}>
                    {t('common.retry')}
                  </button>
                </p>
              )}
            </Field>
            <Field label={t('host.tmuxSocket')} htmlFor="h-tmux-socket" hint={t('host.tmuxSocketHint')} error={fe('tmux_socket')}>
              <input
                id="h-tmux-socket"
                className="input"
                type="text"
                maxLength={100}
                autoComplete="off"
                spellCheck={false}
                placeholder={t('host.tmuxSocketPlaceholder')}
                value={tmuxSocket}
                onChange={(e) => {
                  setTmuxSocket(e.target.value)
                  clearErr('tmux_socket')
                }}
                aria-invalid={!!fe('tmux_socket')}
                aria-describedby="h-tmux-socket-desc"
              />
            </Field>
          </div>
        </details>
        </fieldset>

        {errors[''] && <p className="err" role="alert">{errors['']}</p>}
        {check && (
          <CheckNote
            c={check.c}
            auth={auth}
            onSaveAnyway={check.forSave && !check.c.ok && check.c.stage !== 'hostkey' ? saveAnyway : undefined}
            onReviewHostKey={
              !check.c.ok && check.c.stage === 'hostkey' && (check.c.reason === 'unknown' || check.c.reason === 'changed') && check.c.fingerprint
                ? () => {
                    setKeepCorrald(null)
                    setHostKeyPrompt({
                      kind: 'host',
                      mode: check.c.reason === 'unknown' ? 'first' : 'changed',
                      fingerprint: check.c.fingerprint!,
                      expected: check.c.expected,
                      corraldEnabled: check.c.corrald_enabled,
                      forSave: check.forSave,
                      body: check.body as ReturnType<typeof formBody>,
                      submitGen: authGen(),
                    })
                  }
                : undefined
            }
            onTrustJumpHost={
              !check.c.ok && check.c.stage === 'jump' && check.c.reason === 'jump_not_trusted' && check.c.jump_host_id
                ? () => {
                    const jh = (hosts ?? []).find((x) => x.id === check.c.jump_host_id)
                    if (jh) void verifyJumpHost(jh)
                  }
                : undefined
            }
            trustingJump={trustingJump}
            busy={busy}
          />
        )}
        {stale && (
          <div>
            <button type="button" className="btn" onClick={reopen} disabled={busy}>{t('host.reopen')}</button>
          </div>
        )}
        {showCorraldBanner && savedHost && (
          <div className="corrald-onboard-banner" role="region" aria-label={t('corrald.title')}>
            <img
              src="/icons/corrald-mascot-hero.png"
              width={76}
              height={42}
              alt=""
              className="corrald-onboard-banner-img"
            />
            <p className="corrald-onboard-banner-text">{t('corrald.onboard.bannerText')}</p>
            <button
              type="button"
              className="btn btn-sm corrald-onboard-banner-btn"
              disabled={busy || checking}
              onClick={() =>
                setCorraldOnboarding({
                  host: savedHost,
                  status: readCachedCorrald(savedHost.id)?.status ?? corraldStatus,
                  submitGen: authGen(),
                })
              }
            >
              {t('corrald.onboard.bannerBtn')}
            </button>
          </div>
        )}
        <div className="form-actions">
          <button type="button" className="btn" onClick={requestLeave} disabled={busy || checking}>
            {t('common.cancel')}
          </button>
          {!(auth === 'password' && passwordMode === 'auto_key') && (
            <button type="button" className="btn" onClick={testOnly} disabled={busy || checking || generating}>
              <PlugZap size={16} />
              {t('host.test')}
            </button>
          )}
          <button className="btn btn-primary" disabled={busy || checking || generating} aria-busy={checking || busy}>
            {checking
              ? t('host.connecting')
              : busy
                ? t('common.saving')
                : auth === 'password' && passwordMode === 'auto_key'
                  ? t('host.passwordMode.autoKeySubmit')
                  : auth === 'password' && passwordMode === 'save_password'
                    ? t('host.passwordMode.savePasswordSubmit')
                    : t('common.save')}
          </button>
        </div>
      </form>
      )}
      {importing && (
        <ImportDialog
          initialFile={importInitialFile}
          onClose={() => {
            setImporting(false)
            setImportInitialFile(null)
          }}
          onDone={(k) => {
            localAddedKeysRef.current = [...localAddedKeysRef.current.filter((x) => x.id !== k.id), k]
            setKeys((ks) => [...ks.filter((x) => x.id !== k.id), k])
            keysCtlRef.current?.reload()
            formRev.current++
            setCredentialId(k.id)
            clearErr('credential_id')
          }}
        />
      )}
      {installing && selectedKey && (
        <InstallKeyDialog
          body={() => ({ ...formBody({ address, username, port }), id: editing ? id : 0 })}
          hostName={name.trim() || address.trim()}
          user={username}
          address={address}
          onClose={() => setInstalling(false)}
          onDone={(r) => {
            setCheck(null)
            setErrors({})
            if (r.fingerprint && r.host_key_token) {
              setTrustedHostKey({ fingerprint: r.fingerprint, token: r.host_key_token })
            }
            const target = `${username}@${address}`
            setInstalledKeyTargets((prev) => ({ ...prev, [selectedKey.id]: target }))
          }}
        />
      )}
      {switchingKey && (
        <SwitchToKeyDialog
          hostName={name.trim() || address}
          user={username}
          address={address}
          keys={keys}
          editing={editing}
          initialPassword={password}
          body={(keyId) => ({
            ...formBody({ address, username, port }),
            auth: 'key',
            password: '',
            credential_id: keyId,
            id: editing ? id : 0,
            switch_to_key: editing,
            ...(editing && version !== undefined ? { version } : {}),
          })}
          onKeyCreated={(k) => {
            localAddedKeysRef.current = [...localAddedKeysRef.current.filter((x) => x.id !== k.id), k]
            setKeys((ks) => [...ks.filter((x) => x.id !== k.id), k])
            keysCtlRef.current?.reload()
            setGeneratedKeyIds((ids) => (ids.includes(k.id) ? ids : [...ids, k.id]))
          }}
          onSwitched={(keyId, r) => {
            setSwitchingKey(false)
            setCheck(null)
            setErrors({})
            setStale(false)
            formRev.current++
            if (r.fingerprint && r.host_key_token) {
              setTrustedHostKey({ fingerprint: r.fingerprint, token: r.host_key_token })
            }
            setInstalledKeyTargets((prev) => ({ ...prev, [keyId]: `${username}@${address}` }))
            if (editing && r.switched && r.host) {
              const boundId = r.host.credential_id
              setGeneratedKeyIds((ids) => ids.filter((kid) => kid !== keyId && kid !== boundId))
              fill(r.host)
              hostCtlRef.current?.markLoaded()
              toast(t(r.installed === 'present' ? 'host.switchKey.donePresent' : 'host.switchKey.doneAdded'))
            } else {
              setAuth('key')
              setCredentialId(keyId)
              setPassword('')
              setHadPassword(false)
              toast(t(r.installed === 'present' ? 'host.switchKey.doneNewPresent' : 'host.switchKey.doneNewAdded'))
            }
          }}
          onStale={() => {
            setSwitchingKey(false)
            setStale(true)
            setErrors({ '': t('error.host_changed') })
          }}
          onClose={() => setSwitchingKey(false)}
        />
      )}
      {((editing && tab === 'tools' && loaded) || (!editing && capabilities !== null)) && (
        <div className="host-tools-panel">
          {editing && <p className="hint host-tools-note">{t('host.toolsImmediateHint')}</p>}
          {hasUnsavedConnChanges && (
            <div className="host-check is-bad" role="alert">
              <TriangleAlert size={18} aria-hidden="true" />
              <div className="host-check-text">
                <p>{t('host.toolsUnsavedWarning', { target: savedTarget ?? '' })}</p>
                <div className="host-check-acts">
                  <button type="button" className="btn btn-primary" onClick={() => setTab('connection')}>
                    {t('host.toolsGoSave')}
                  </button>
                </div>
              </div>
            </div>
          )}
          {editing && check && (!check.c.ok || !!probeStatusText(check.c)) && (
            <CheckNote
              c={check.c}
              auth={savedAuth}
              busy={busy}
              inlineReason
              onFixField={
                check.c.field
                  ? () => {
                      const f = check.c.field!
                      setTab('connection')
                      requestAnimationFrame(() => focusField(f))
                    }
                  : undefined
              }
            />
          )}
          <HostCapabilitiesSection
            hostId={id}
            hostName={savedHost?.name || name}
            hostTarget={savedTarget}
            savedHostVersion={version}
            unsavedConnChanges={hasUnsavedConnChanges}
            editing={editing}
            auth={savedAuth}
            credentialUnreadable={credentialUnreadable}
            caps={capabilities}
            diagnostics={diagnostics}
            corraldRunning={corraldRunning}
            onCorraldRunningChange={setCorraldRunning}
            installHintsMuted={installHintsMuted}
            onInstallHintsMutedChange={setInstallHintsMuted}
            checking={checking}
            hasActiveSession={hasActiveSession}
            hasRunningAgents={hasRunningAgents}
            onRecheck={() => void (savedAuth === 'ask' ? probeSavedHost() : testOnly())}
            onOpenTerminal={savedHost ? () => hostConnect.connect(savedHost) : undefined}
            onOpenHerdr={savedHost ? () => hostConnect.connect(savedHost, { kind: 'herdr_new' }) : undefined}
            onSwitchToKey={openSwitchToKey}
            onCapsChange={(nextCaps, nextHost) => {
              setCapabilities(nextCaps)
              if (nextHost) {
                setSavedHost(nextHost)
                if (nextHost.diagnostics) setDiagnostics(nextHost.diagnostics)
                setCorraldRunning(!!nextHost.corrald_running)
              }
            }}
          />
          {editing && loaded && !hasUnsavedConnChanges && <AskHookRow hostId={id} hostName={savedHost?.name || name} />}
          {editing && loaded && !hasUnsavedConnChanges && <BellHookRow hostId={id} hostName={savedHost?.name || name} />}
          {editing && loaded && !hasUnsavedConnChanges && (
            <DevinHookRow hostId={id} hostName={savedHost?.name || name} hostUser={savedHost?.username || username} />
          )}
        </div>
      )}
      {hostKeyPrompt && (
        <HostKeyDialog
          mode={hostKeyPrompt.mode}
          hostName={
            hostKeyPrompt.kind === 'jump'
              ? hostKeyPrompt.jumpHost.name
              : name.trim() || hostKeyPrompt.body.address || address.trim()
          }
          expected={hostKeyPrompt.expected}
          got={hostKeyPrompt.fingerprint}
          corraldEnabled={hostKeyPrompt.corraldEnabled}
          keepCorrald={keepCorrald}
          onKeepCorraldChange={setKeepCorrald}
          busy={checking || trustingJump}
          confirmLabel={
            hostKeyPrompt.kind === 'jump'
              ? t(hostKeyPrompt.mode === 'first' ? 'hostkey.firstTrustJump' : 'hostkey.trustTest')
              : hostKeyPrompt.kind === 'auto_key'
                ? t(hostKeyPrompt.mode === 'first' ? 'hostkey.firstTrustSave' : 'hostkey.trustSave')
                : hostKeyPrompt.mode === 'first'
                  ? t(hostKeyPrompt.forSave ? 'hostkey.firstTrustSave' : 'hostkey.firstTrustContinue')
                  : t(hostKeyPrompt.forSave ? 'hostkey.trustSave' : 'hostkey.trustTest')
          }
          onCancel={() => {
            if (hostKeyPrompt.kind === 'auto_key') autoKeyOpRef.current = null
            setHostKeyPrompt(null)
          }}
          onConfirm={() => {
            const p = hostKeyPrompt
            if (p.kind === 'jump') {
              void verifyJumpHost(p.jumpHost, {
                acceptFingerprint: p.fingerprint,
                keepCorrald: p.corraldEnabled ? (keepCorrald ?? false) : undefined,
              })
              return
            }
            if (p.kind === 'auto_key') {
              const savedOp = autoKeyOpRef.current
              setHostKeyPrompt(null)
              if (authGen() !== p.submitGen) {
                autoKeyOpRef.current = null
                return
              }
              if (savedOp) {
                void runAutoKeyProvision(p.body, savedOp.opId, savedOp.password, {
                  acceptFingerprint: p.fingerprint,
                  keepCorrald: p.corraldEnabled ? (keepCorrald ?? false) : undefined,
                  submitGen: p.submitGen,
                })
              }
              return
            }
            setHostKeyPrompt(null)
            if (authGen() !== p.submitGen) return
            void (async () => {
              setErrors({})
              setCheck(null)
              try {
                const c = await runCheck(p.body, {
                  acceptFingerprint: p.fingerprint,
                  keepCorrald: p.corraldEnabled ? (keepCorrald ?? false) : undefined,
                })
                if (authGen() !== p.submitGen) return
                if (!c) return
                if (!c.ok) {
                  showCheck(c, p.forSave, p.body, p.submitGen)
                  return
                }
                if (c.fingerprint && c.host_key_token) {
                  setTrustedHostKey({ fingerprint: c.fingerprint, token: c.host_key_token })
                }
                if (p.forSave) {
                  await save(p.body, { hostKeyToken: c.host_key_token, submitGen: p.submitGen })
                } else {
                  showCheck(c, false, p.body, p.submitGen)
                }
              } catch (err) {
                if (authGen() !== p.submitGen) return
                showRefusal(err)
              }
            })()
          }}
        />
      )}
      {hostConnect.dialogs}
      {corraldOnboarding && (
        <CorraldOnboardingDialog
          host={corraldOnboarding.host}
          initialStatus={corraldOnboarding.status}
          onDone={(installed) => {
            const target = corraldOnboarding.returnPath
            const gen = corraldOnboarding.submitGen
            setCorraldOnboarding(null)
            if (authGen() !== gen) return
            if (target) {
              navigate(target)
            } else if (installed) {
              setCorraldRunning(true)
            }
          }}
        />
      )}
      {leavePrompt && (
        <Dialog
          title={installedUnusedKeys.length > 0 ? t('host.unusedKeyInstalledTitle') : t('host.unusedKeyTitle')}
          onClose={() => !leavingBusy && setLeavePrompt(false)}
          busy={leavingBusy}
          icon={<KeyRound size={18} />}
        >
          <p className="lead">
            {installedUnusedKeys.length > 0
              ? t('host.unusedKeyInstalledBody', {
                  names: formatList(unusedGeneratedKeys.map((k) => k.name)),
                  targets: formatList(installedUnusedTargets),
                })
              : t('host.unusedKeyBody', { names: formatList(unusedGeneratedKeys.map((k) => k.name)) })}
          </p>
          {leaveDeleteError && <p className="err" role="alert">{leaveDeleteError}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={() => setLeavePrompt(false)} disabled={leavingBusy}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn"
              disabled={leavingBusy}
              onClick={() => {
                setLeavePrompt(false)
                navigate(resolveHostEditReturnPath(typeof location !== 'undefined' ? location.search : '', getPrefs().defaultHome, { saved: false }))
              }}
            >
              {t('host.unusedKeyKeep')}
            </button>
            <button
              type="button"
              className="btn btn-danger"
              disabled={leavingBusy}
              onClick={() => void deleteUnusedAndLeave()}
            >
              {t('host.unusedKeyDelete')}
            </button>
          </div>
        </Dialog>
      )}
      </div>
    </main>
  )
}

// What a check found, by the buttons: got through (and how far — a host
// asked for its password each time is reached, not signed in to), or why
// not; Save's failed, "Save anyway" beside it (a machine may only be off).
function CheckNote({
  c,
  auth,
  onSaveAnyway,
  onReviewHostKey,
  onTrustJumpHost,
  trustingJump,
  onFixField,
  inlineReason = false,
  busy,
}: {
  c: HostCheck
  auth: Auth
  onSaveAnyway?: () => void
  onReviewHostKey?: () => void
  onTrustJumpHost?: () => void
  trustingJump?: boolean
  onFixField?: () => void
  inlineReason?: boolean
  busy: boolean
}) {
  const probeWarn = probeStatusText(c)
  const isBad = !c.ok || !!probeWarn
  return (
    <div className={'host-check' + (isBad ? ' is-bad' : ' is-ok')} role={isBad ? 'alert' : 'status'}>
      {isBad ? <TriangleAlert size={18} aria-hidden="true" /> : <CheckCircle2 size={18} aria-hidden="true" />}
      <div className="host-check-text">
        {/* (A reason on a field: shown inline on Tools tab where connection fields are hidden; on Connection tab, point to the field.) */}
        <p>{c.ok || !c.field || inlineReason ? checkText(c, auth) : t('host.check.seeField')}</p>
        {probeWarn && <p className="hint">{probeWarn}</p>}
        {!c.ok && c.field && !inlineReason && c.stage === 'hostkey' && c.expected && <p className="host-check-fp">{t('host.check.hostkeyDetail', { expected: c.expected, got: c.fingerprint ?? '' })}</p>}
        {!c.ok && c.stage === 'hostkey' && onReviewHostKey && (
          <div className="host-check-acts">
            <button type="button" className="btn" onClick={onReviewHostKey} disabled={busy}>
              {t('hostkey.reviewBtn')}
            </button>
          </div>
        )}
        {!c.ok && inlineReason && onFixField && (
          <div className="host-check-acts">
            <button type="button" className="btn" onClick={onFixField} disabled={busy}>
              {t('host.check.goToConnection')}
            </button>
          </div>
        )}
        {!c.ok && c.stage === 'jump' && c.reason === 'credential_unreadable' && c.jump_host_id && (
          <div className="host-check-acts">
            <AppLink className="btn" href={`/hosts/${c.jump_host_id}/edit`}>
              {t('host.check.jump.editBtn', { name: c.jump_host_name || `#${c.jump_host_id}` })}
            </AppLink>
          </div>
        )}
        {!c.ok && c.stage === 'jump' && c.reason === 'jump_not_trusted' && onTrustJumpHost && (
          <div className="host-check-acts">
            <button type="button" className="btn" onClick={onTrustJumpHost} disabled={busy || trustingJump}>
              {trustingJump
                ? t('host.connecting')
                : t('host.check.jump.trustBtn', { name: c.jump_host_name || `#${c.jump_host_id}` })}
            </button>
          </div>
        )}
        {c.ok && c.fingerprint && <p className="host-check-fp">{t('host.check.fingerprint', { fp: c.fingerprint })}</p>}
        {onSaveAnyway && (
          <div className="host-check-acts">
            {/* (Only where it may be: not reached at all.) */}
            {c.stage === 'connect' && <span className="hint">{t('host.check.saveAnywayHint')}</span>}
            <button type="button" className="btn" onClick={onSaveAnyway} disabled={busy}>
              {t('host.check.saveAnyway')}
            </button>
          </div>
        )}
      </div>
    </div>
  )
}

// The form's key put on the host: signed in with the password typed here,
// this once (not kept, nor sent anywhere else), the key added to its
// ~/.ssh/authorized_keys, then signed in with the key to see it take.
function InstallKeyDialog({
  body,
  hostName,
  user,
  address,
  onClose,
  onDone,
}: {
  body: () => Record<string, unknown>
  hostName: string
  user: string
  address: string
  onClose: () => void
  onDone: (r: HostCheck) => void
}) {
  const [pw, setPw] = useState('')
  const [going, setGoing] = useState(false)
  const [res, setRes] = useState<HostCheck | null>(null)
  const [err, setErr] = useState('')
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  const opIdRef = useRef<string>(makeInstallKeyOperationId())
  const run = async (acceptFingerprint?: string, keepCorraldOpt?: boolean) => {
    if (going || !pw) return
    setGoing(true)
    setErr('')
    setRes(null)
    try {
      const r = await api<HostCheck>(
        'POST',
        '/api/hosts/install-key',
        {
          ...body(),
          operation_id: opIdRef.current,
          install_password: pw,
          verify_first_use: true,
          ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}),
          ...(keepCorraldOpt !== undefined ? { keep_corrald: keepCorraldOpt } : {}),
        },
        { timeoutMs: 90000 },
      )
      if (r.stage === 'hostkey' && r.reason === 'changed') setKeepCorrald(null)
      setRes(r)
      if (r.ok) {
        setPw('')
        onDone(r)
      }
    } catch (x) {
      setErr(x instanceof ApiError && x.code === 'invalid_field' ? fieldMessage(x.field, x.message) : errorText(x))
    } finally {
      setGoing(false)
    }
  }
  const go = async (e: FormEvent) => {
    e.preventDefault()
    await run()
  }
  const hostKeyPrompt = res && !res.ok && res.stage === 'hostkey' && (res.reason === 'unknown' || res.reason === 'changed') && res.fingerprint
  return (
    <Dialog
      title={hostKeyPrompt ? t(res.reason === 'unknown' ? 'hostkey.firstTitle' : 'hostkey.title') : t('host.install.title')}
      onClose={onClose}
      busy={going}
      icon={<Upload size={18} />}
      sub={hostKeyPrompt ? undefined : t('host.install.sub', { target: (user || '?') + '@' + (address || '?') })}
    >
      {hostKeyPrompt ? (
        <HostKeyConfirmBody
          mode={res.reason === 'unknown' ? 'first' : 'changed'}
          hostName={hostName || address || '?'}
          expected={res.expected}
          got={res.fingerprint!}
          corraldEnabled={res.corrald_enabled}
          keepCorrald={keepCorrald}
          onKeepCorraldChange={setKeepCorrald}
          busy={going}
          confirmLabel={t(res.reason === 'unknown' ? 'hostkey.firstTrustContinue' : 'hostkey.trustTest')}
          onCancel={() => setRes(null)}
          onConfirm={() => void run(res.fingerprint, res.corrald_enabled ? (keepCorrald ?? false) : undefined)}
        />
      ) : (
        <form className="form" onSubmit={go} noValidate>
          {!res?.ok && (
            <Field label={t('host.install.password')} htmlFor="h-install-pass" hint={t('host.install.passwordHint')} error={res && !res.ok && res.field === 'install_password' ? checkText(res, 'key') : undefined}>
              <input id="h-install-pass" className="input" type="password" autoComplete="off" value={pw} onChange={(e) => setPw(e.target.value)} disabled={going} />
            </Field>
          )}
          {res && (res.ok || res.field !== 'install_password') && (
            <div className={'host-check' + (res.ok ? ' is-ok' : ' is-bad')} role={res.ok ? 'status' : 'alert'}>
              {res.ok ? <CheckCircle2 size={18} aria-hidden="true" /> : <TriangleAlert size={18} aria-hidden="true" />}
              <div className="host-check-text">
                <p>{checkText(res, 'key')}</p>
              </div>
            </div>
          )}
          {err && <p className="err" role="alert">{err}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={going}>
              {t(res?.ok || res?.reason === 'present_but_refused' ? 'common.close' : 'common.cancel')}
            </button>
            {/* (There already, its sign-in refused: trying again does the same — the line is to be seen to on the host.) */}
            {!res?.ok && res?.reason !== 'present_but_refused' && (
              <button className="btn btn-primary" disabled={going || !pw} aria-busy={going}>
                {going ? t('host.connecting') : t('host.install.go')}
              </button>
            )}
          </div>
        </form>
      )}
    </Dialog>
  )
}

type SwitchKeyCheck = HostCheck & { switched?: boolean; host?: Host; credential?: KeyCred }

// One-step guided flow from "Saved password" to "Key": uses the password once
// (never saved or logged), confirms host fingerprint before generating a new
// Corral key (or uses a picked key), appends its public key to
// ~/.ssh/authorized_keys, verifies key login, and automatically switches.
// On cancel or failure, no orphan key is left behind and the original login
// method is left untouched.
function SwitchToKeyDialog({
  hostName,
  user,
  address,
  keys,
  editing,
  initialPassword,
  body,
  onKeyCreated,
  onSwitched,
  onStale,
  onClose,
}: {
  hostName: string
  user: string
  address: string
  keys: KeyCred[]
  editing: boolean
  initialPassword: string
  body: (keyId: number | null) => Record<string, unknown>
  onKeyCreated: (k: KeyCred) => void
  onSwitched: (keyId: number, res: SwitchKeyCheck) => void
  onStale: () => void
  onClose: () => void
}) {
  const [choice, setChoice] = useState<string>('new')
  const [pw, setPw] = useState(initialPassword)
  const [going, setGoing] = useState(false)
  const [res, setRes] = useState<SwitchKeyCheck | null>(null)
  const [err, setErr] = useState('')
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  const opIdRef = useRef<string>(makeInstallKeyOperationId())

  const run = async (acceptFingerprint?: string, keepCorraldOpt?: boolean) => {
    if (going || !pw) return
    setGoing(true)
    setErr('')
    setRes(null)
    try {
      const generateNew = choice === 'new'
      const useKeyId = generateNew ? null : Number(choice)
      const r = await api<SwitchKeyCheck>(
        'POST',
        '/api/hosts/install-key',
        {
          ...body(useKeyId),
          ...(generateNew ? { generate_key_name: generatedKeyName(hostName), save_generated_key: true } : {}),
          operation_id: opIdRef.current,
          install_password: pw,
          verify_first_use: true,
          ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}),
          ...(keepCorraldOpt !== undefined ? { keep_corrald: keepCorraldOpt } : {}),
        },
        { timeoutMs: 90000 },
      )
      if (generateNew && r.credential) {
        onKeyCreated(r.credential)
      }
      if (r.ok) {
        setPw('')
        const finalKeyId = generateNew ? (r.created_credential_id ?? r.credential?.id) : useKeyId
        if (finalKeyId != null) {
          onSwitched(finalKeyId, r)
          return
        }
      }
      if (r.stage === 'hostkey' && r.reason === 'changed') setKeepCorrald(null)
      setRes(r)
    } catch (x) {
      if (editing && x instanceof ApiError && x.code === 'host_changed') {
        onStale()
        return
      }
      setErr(x instanceof ApiError && x.code === 'invalid_field' ? fieldMessage(x.field, x.message) : errorText(x))
    } finally {
      setGoing(false)
    }
  }

  const go = async (e: FormEvent) => {
    e.preventDefault()
    await run()
  }

  const hostKeyPrompt = res && !res.ok && res.stage === 'hostkey' && (res.reason === 'unknown' || res.reason === 'changed') && res.fingerprint

  return (
    <Dialog title={t('host.switchKey.title')} onClose={onClose} busy={going} hideTitle className="dlg switch-key-dialog">
      <DialogHead
        title={hostKeyPrompt ? t(res.reason === 'unknown' ? 'hostkey.firstTitle' : 'hostkey.title') : t('host.switchKey.title')}
        sub={hostKeyPrompt ? undefined : t('host.switchKey.sub', { target: (user || '?') + '@' + (address || '?') })}
        icon={<KeyRound size={18} />}
        tile
        onClose={() => {
          if (!going) onClose()
        }}
      />
      {hostKeyPrompt ? (
        <div className="dlg-body">
          <HostKeyConfirmBody
            mode={res.reason === 'unknown' ? 'first' : 'changed'}
            hostName={hostName.trim() || address || '?'}
            expected={res.expected}
            got={res.fingerprint!}
            corraldEnabled={res.corrald_enabled}
            keepCorrald={keepCorrald}
            onKeepCorraldChange={setKeepCorrald}
            busy={going}
            confirmLabel={t(res.reason === 'unknown' ? 'hostkey.firstTrustContinue' : 'hostkey.trustTest')}
            onCancel={() => setRes(null)}
            onConfirm={() => void run(res.fingerprint, res.corrald_enabled ? (keepCorrald ?? false) : undefined)}
          />
        </div>
      ) : (
        <form className="dlg-form" onSubmit={go} noValidate>
          <div className="dlg-body">
            {keys.length > 0 ? (
              <Field label={t('host.key')} htmlFor="h-switch-key">
                <select id="h-switch-key" className="select" value={choice} onChange={(e) => setChoice(e.target.value)} disabled={going}>
                  <option value="new">{t('host.switchKey.newKey')}</option>
                  {keys.map((k) => (
                    <option key={k.id} value={String(k.id)}>{formatKeyOptionLabel(k, keys)}</option>
                  ))}
                </select>
              </Field>
            ) : (
              <p className="hint switch-key-hint">{t('host.switchKey.autoGenHint')}</p>
            )}
            <Field
              label={t('host.install.password')}
              htmlFor="h-switch-pass"
              hint={t('host.install.passwordHint')}
              error={res && !res.ok && res.field === 'install_password' ? checkText(res, 'key') : undefined}
            >
              <input id="h-switch-pass" className="input" type="password" autoComplete="off" value={pw} onChange={(e) => setPw(e.target.value)} disabled={going} />
            </Field>
            {res && !res.ok && res.field !== 'install_password' && (
              <div className="host-check is-bad" role="alert">
                <TriangleAlert size={18} aria-hidden="true" />
                <div className="host-check-text">
                  <p>{checkText(res, 'key')}</p>
                </div>
              </div>
            )}
            {err && <p className="err" role="alert">{err}</p>}
          </div>
          <div className="dlg-foot">
            <button type="button" className="btn" onClick={onClose} disabled={going}>
              {t('common.cancel')}
            </button>
            <button className="btn btn-primary" disabled={going || !pw} aria-busy={going}>
              {going ? t('host.switchKey.going') : t('host.switchKey.go')}
            </button>
          </div>
        </form>
      )}
    </Dialog>
  )
}

// Server field messages are English; the common ones have a translation.
const fieldMessages: Record<string, Parameters<typeof t>[0]> = {
  'a host cannot be reached through itself': 'hostField.jumpSelf',
  'the address changed: enter the password to check it': 'hostField.passwordMoved',
  'choose one of your hosts': 'hostField.jumpChoose',
  'that host is itself reached through another one': 'hostField.jumpChained',
  'that host needs a saved password or key to be a jump host': 'hostField.jumpNoCred',
  'other hosts are reached through this one, so it cannot use a jump host itself': 'hostField.jumpHasDependents',
  'other hosts are reached through this one: it needs a saved password or key': 'hostField.authJumpNeeds',
  'absolute socket path must be at most 100 bytes (Unix domain socket sun_path limit)': 'hostField.tmux_socket_too_long',
  "socket path cannot contain '\\' or ','": 'hostField.tmux_socket_chars',
}

function fieldMessage(field: string | undefined, fallback: string): string {
  const byMessage = fieldMessages[fallback]
  if (byMessage) return t(byMessage)
  const key = field === 'herdr_session' ? 'hostField.tmux_session' : 'hostField.' + field
  return hasKey(key) ? t(key) : fallback
}
