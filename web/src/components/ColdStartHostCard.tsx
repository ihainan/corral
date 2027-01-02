import { useEffect, useRef, useState, type ClipboardEvent, type DragEvent, type FormEvent } from 'react'
import { Check, Copy, Eye, EyeOff, FileUp, KeyRound, Plus, Server, Upload, Wrench, X } from 'lucide-react'
import { api, ApiError, authGen, errorText, type Host, type KeyCred } from '../api'
import { t } from '../i18n'
import { getPrefs } from '../prefs'
import { isAgentsWorkbenchPath } from '../routePolicy'
import { navigate } from '../router'
import { useSession } from '../app'
import { copyText, Field, useToast } from './ui'
import { CorralMascot, type MascotMood } from './CorralMascot'
import { CorraldOnboardingDialog } from './CorraldOnboardingDialog'
import { HostKeyDialog } from './HostKeyDialog'
import { getHostCorrald, type CorraldStatus } from '../corraldApi'
import { shouldPromptCorraldOnboarding } from '../corraldLogic'
import { checkText, formatKeyOptionLabel, hostFormErrors, parseHostAddressInput, type HostCheck } from '../pages/pageText'
import { makeInstallKeyOperationId, type PasswordFlowMode } from '../pages/m1HostAccessLogic'
import { generatedKeyName } from '../terminal/accessHint'
import { coldStartErrorField } from '../terminal/onboardingLogic'

const PRESET_USERS = ['root', 'ubuntu', 'ec2-user', 'debian'] as const
const KEY_FILE_MAX = 64 << 10

type ColdAuthMethod = 'auto_key' | 'key' | 'save_password'

function parseSmartSshInput(raw: string): { changed: boolean; address: string; username?: string; port?: string } {
  const trimmed = raw.trim()
  if (/^ssh\s+/i.test(trimmed)) {
    const tokens = trimmed.replace(/^ssh\s+/i, '').trim().split(/\s+/)
    let port: string | undefined
    let user: string | undefined
    let target = ''
    for (let i = 0; i < tokens.length; i++) {
      const tok = tokens[i]
      if (tok === '--') {
        if (i + 1 < tokens.length) target = tokens[i + 1]
        break
      }
      if (tok === '-p' && i + 1 < tokens.length && /^\d{1,5}$/.test(tokens[i + 1])) {
        port = tokens[++i]
      } else if (/^-p\d{1,5}$/.test(tok)) {
        port = tok.slice(2)
      } else if (tok === '-l' && i + 1 < tokens.length) {
        user = tokens[++i]
      } else if (/^-l.+$/.test(tok)) {
        user = tok.slice(2)
      } else if (tok.startsWith('-')) {
        if (['-i', '-o', '-J', '-F', '-b', '-c', '-D', '-L', '-R', '-W', '-E', '-I', '-m', '-O', '-Q', '-S', '-w'].includes(tok) && i + 1 < tokens.length) {
          i++
        }
      } else {
        target = tok
        break
      }
    }
    if (target) {
      const inner = parseHostAddressInput(target)
      return {
        changed: true,
        address: inner.address.replace(/^\[|\]$/g, ''),
        username: inner.username || user,
        port: inner.port || port,
      }
    }
  }
  const parsed = parseHostAddressInput(trimmed)
  return {
    changed: parsed.changed,
    address: parsed.address,
    username: parsed.username,
    port: parsed.port,
  }
}

export function ColdStartHostCard({
  mode,
  unreadyHosts,
  onConnected,
  corraldStep: corraldStepProp,
  onCorraldStepChange,
  onOnboardingHoldChange,
}: {
  mode: 'no_hosts' | 'needs_host_repair'
  unreadyHosts?: Host[]
  onConnected: (host: Host) => void
  corraldStep?: { host: Host; status: CorraldStatus } | null
  onCorraldStepChange?: (step: { host: Host; status: CorraldStatus } | null) => void
  onOnboardingHoldChange?: (active: boolean) => void
}) {
  const { boot } = useSession()
  const forbidSavedPassword = !!boot?.forbid_saved_password
  const toast = useToast()
  const [address, setAddress] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('')
  const [method, setMethod] = useState<ColdAuthMethod>('auto_key')
  const [password, setPassword] = useState('')
  const [showPassword, setShowPassword] = useState(false)
  const [passFocused, setPassFocused] = useState(false)
  const [credentialId, setCredentialId] = useState<number | null>(null)
  const [keys, setKeys] = useState<KeyCred[]>([])

  // Inline local private key import & Ed25519 generation state
  const [importName, setImportName] = useState('')
  const [importFileName, setImportFileName] = useState('')
  const [importPem, setImportPem] = useState('')
  const [importPassphrase, setImportPassphrase] = useState('')
  const [showImportPass, setShowImportPass] = useState(false)
  const [importPassFocused, setImportPassFocused] = useState(false)
  const [importErr, setImportErr] = useState('')
  const [importOver, setImportOver] = useState(false)
  const [readingKeyFile, setReadingKeyFile] = useState(false)
  const [generatingKey, setGeneratingKey] = useState(false)
  const [generatedKey, setGeneratedKey] = useState<KeyCred | null>(null)
  const [copiedPubKey, setCopiedPubKey] = useState(false)

  const [busy, setBusy] = useState(false)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [internalCorraldStep, setInternalCorraldStep] = useState<{ host: Host; status: CorraldStatus } | null>(null)
  const activeCorraldStep = corraldStepProp !== undefined ? corraldStepProp : internalCorraldStep
  const updateCorraldStep = (next: { host: Host; status: CorraldStatus } | null) => {
    setInternalCorraldStep(next)
    onCorraldStepChange?.(next)
  }
  const [hostKeyPrompt, setHostKeyPrompt] = useState<{
    kind: 'auto_key' | 'check_save'
    mode: 'first' | 'changed'
    fingerprint: string
    expected?: string
    corraldEnabled?: boolean
    body: Record<string, unknown>
    submitGen: number
  } | null>(null)
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)

  const autoKeyOpRef = useRef<{ opId: string; password: string } | null>(null)
  const keyFileInputRef = useRef<HTMLInputElement>(null)
  const importNameInputRef = useRef<HTMLInputElement>(null)
  const retryImportBtnRef = useRef<HTMLButtonElement>(null)
  const importNameEditedRef = useRef(false)
  const keyReadSeqRef = useRef(0)
  const activeReaderRef = useRef<FileReader | null>(null)

  const auth: 'key' | 'password' = method === 'key' ? 'key' : 'password'
  const passwordMode: PasswordFlowMode = method === 'save_password' && !forbidSavedPassword ? 'save_password' : 'auto_key'

  const clearImportState = () => {
    keyReadSeqRef.current++
    if (activeReaderRef.current) {
      try {
        activeReaderRef.current.abort()
      } catch {
        /* ignore */
      }
      activeReaderRef.current = null
    }
    importNameEditedRef.current = false
    setReadingKeyFile(false)
    setImportPem('')
    setImportName('')
    setImportFileName('')
    setImportPassphrase('')
    setShowImportPass(false)
    setImportPassFocused(false)
    setImportErr('')
    setImportOver(false)
  }

  useEffect(() => {
    if (forbidSavedPassword && method === 'save_password') {
      setMethod('auto_key')
      setShowPassword(false)
    }
  }, [forbidSavedPassword, method])

  useEffect(() => {
    if (auth !== 'password') setPassFocused(false)
  }, [auth])

  useEffect(() => {
    if (!(auth === 'key' && importPem)) setImportPassFocused(false)
  }, [auth, importPem])

  useEffect(() => {
    if (busy) {
      setPassFocused(false)
      setImportPassFocused(false)
    }
  }, [busy])

  // Wipe ephemeral secret material and abort any active FileReader on unmount.
  useEffect(() => {
    return () => {
      keyReadSeqRef.current++
      if (activeReaderRef.current) {
        try {
          activeReaderRef.current.abort()
        } catch {
          /* ignore */
        }
        activeReaderRef.current = null
      }
      autoKeyOpRef.current = null
      setImportPem('')
      setImportPassphrase('')
      setPassword('')
    }
  }, [])

  useEffect(() => {
    if (mode !== 'no_hosts') return
    let alive = true
    void api<KeyCred[]>('GET', '/api/credentials')
      .then((list) => {
        if (!alive || !Array.isArray(list)) return
        setKeys((prev) => {
          const seen = new Set(prev.map((k) => k.id))
          const merged = [...prev]
          for (const k of list) {
            if (!seen.has(k.id)) {
              seen.add(k.id)
              merged.push(k)
            }
          }
          return merged
        })
        if (list.length > 0) {
          setCredentialId((cur) => cur ?? list[0].id)
        }
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [mode])

  if (activeCorraldStep) {
    const stepGen = authGen()
    return (
      <div className="cold-start-stage is-corrald-onboard">
        <section
          className="cold-start-card"
          aria-label={t('corrald.onboard.title', { host: activeCorraldStep.host.name || activeCorraldStep.host.address })}
        >
          <CorraldOnboardingDialog
            inline
            host={activeCorraldStep.host}
            initialStatus={activeCorraldStep.status}
            onDone={(installed) => {
              if (authGen() !== stepGen) return
              const host = activeCorraldStep.host
              updateCorraldStep(null)
              onConnected({ ...host, corrald_running: installed || host.corrald_running })
            }}
          />
        </section>
      </div>
    )
  }

  if (mode === 'needs_host_repair' && unreadyHosts && unreadyHosts.length > 0) {
    return (
      <section className="cold-start-card is-repair" aria-label={t('workbench.coldStart.repairTitle')}>
        <div className="cold-start-head">
          <Wrench size={18} aria-hidden="true" />
          <h2>{t('workbench.coldStart.repairTitle')}</h2>
        </div>
        <p className="hint">{t('workbench.coldStart.repairSub')}</p>
        <ul className="cold-start-repair-list">
          {unreadyHosts.slice(0, 6).map((h) => (
            <li key={h.id} className="cold-start-repair-row">
              <div className="cold-start-repair-meta">
                <span className="cold-start-repair-name">{h.name}</span>
                <span className="cold-start-repair-target">{h.username}@{h.address}:{h.port}</span>
              </div>
              <button
                type="button"
                className="btn btn-primary btn-sm"
                onClick={() => navigate(`/hosts/${h.id}/edit?from=workbench`)}
              >
                {t('workbench.coldStart.repairBtn')}
              </button>
            </li>
          ))}
        </ul>
        <div className="cold-start-foot-acts">
          <button type="button" className="btn btn-ghost" onClick={() => navigate('/hosts/new?from=workbench')}>
            <Plus size={15} aria-hidden="true" />
            {t('workbench.coldStart.addAnother')}
          </button>
          <button type="button" className="btn btn-ghost" onClick={() => navigate('/hosts')}>
            <Server size={15} aria-hidden="true" />
            {t('agents.toHosts')}
          </button>
        </div>
      </section>
    )
  }

  const applySmartParse = (raw: string) => {
    const parsed = parseSmartSshInput(raw)
    const a = parsed.changed ? parsed.address : raw.trim()
    const p = (parsed.port ?? port.trim()) || '22'
    const u = parsed.username ?? username.trim()
    if (parsed.changed) {
      setAddress(a)
      if (parsed.port) setPort(p)
      if (parsed.username) setUsername(u)
      setErrors((prev) => ({ ...prev, address: '', port: '', username: '', '': '' }))
    }
    return { address: a, port: p, username: u }
  }

  const handleAddressPaste = (e: ClipboardEvent<HTMLInputElement>) => {
    const text = e.clipboardData?.getData('text') ?? ''
    if (!text) return
    const parsed = parseSmartSshInput(text)
    if (parsed.changed) {
      e.preventDefault()
      setAddress(parsed.address)
      if (parsed.port) setPort(parsed.port)
      if (parsed.username) setUsername(parsed.username)
      setErrors((prev) => ({ ...prev, address: '', port: '', username: '', '': '' }))
    }
  }

  const readPrivateKeyFile = (file: File | undefined) => {
    if (!file || busy || generatingKey) return
    if (activeReaderRef.current) {
      try {
        activeReaderRef.current.abort()
      } catch {
        /* ignore */
      }
      activeReaderRef.current = null
    }
    const focusRetryImport = () => {
      window.requestAnimationFrame(() => retryImportBtnRef.current?.focus())
    }
    const seq = ++keyReadSeqRef.current
    setImportErr('')
    setImportPem('')
    setImportFileName('')
    setImportPassphrase('')
    setShowImportPass(false)
    if (/\.pub$/i.test(file.name)) {
      setReadingKeyFile(false)
      setImportErr(t('host.keyPubRejected'))
      focusRetryImport()
      return
    }
    if (file.size > KEY_FILE_MAX) {
      setReadingKeyFile(false)
      setImportErr(t('keys.fileTooBig'))
      focusRetryImport()
      return
    }
    setReadingKeyFile(true)
    const reader = new FileReader()
    activeReaderRef.current = reader
    reader.onabort = () => {
      if (seq !== keyReadSeqRef.current) return
      activeReaderRef.current = null
      setReadingKeyFile(false)
    }
    reader.onerror = () => {
      if (seq !== keyReadSeqRef.current) return
      activeReaderRef.current = null
      setReadingKeyFile(false)
      setImportPem('')
      setImportFileName('')
      setImportErr(t('host.keyFileReadErr'))
      focusRetryImport()
    }
    reader.onload = () => {
      if (seq !== keyReadSeqRef.current) return
      activeReaderRef.current = null
      setReadingKeyFile(false)
      const text = typeof reader.result === 'string' ? reader.result : ''
      if (!text.trim()) {
        setImportPem('')
        setImportFileName('')
        setImportErr(t('host.keyFileReadErr'))
        focusRetryImport()
        return
      }
      if (/^(ssh-|ecdsa-|sk-)[A-Za-z0-9@.-]+ [A-Za-z0-9+/=]+/.test(text.trim())) {
        setImportPem('')
        setImportFileName('')
        setImportErr(t('host.keyPubRejected'))
        focusRetryImport()
        return
      }
      const nextStem = file.name.replace(/\.(pem|key|ppk)$/i, '')
      setImportErr('')
      setImportPem(text)
      setImportFileName(file.name)
      setImportName((cur) => (importNameEditedRef.current && cur.trim() ? cur : nextStem))
      setErrors((prev) => ({ ...prev, credential_id: '', '': '' }))
      window.requestAnimationFrame(() => importNameInputRef.current?.focus())
    }
    reader.readAsText(file)
  }

  const handleDropKey = (e: DragEvent<HTMLDivElement>) => {
    setImportOver(false)
    if (!e.dataTransfer.files.length) return
    e.preventDefault()
    if (busy || generatingKey) return
    readPrivateKeyFile(e.dataTransfer.files[0])
  }

  const handleGenerateKey = async () => {
    if (busy || generatingKey) return
    clearImportState()
    setGeneratingKey(true)
    setErrors((prev) => ({ ...prev, credential_id: '', '': '' }))
    try {
      const name = generatedKeyName(address.trim() || 'corral')
      const created = await api<KeyCred>('POST', '/api/credentials', { name, mode: 'generate' })
      setKeys((prev) => [created, ...prev.filter((k) => k.id !== created.id)])
      setCredentialId(created.id)
      setGeneratedKey(created)
    } catch (err) {
      setErrors({ '': errorText(err) })
    } finally {
      setGeneratingKey(false)
    }
  }

  const buildBody = (
    a: { address: string; port: string; username: string },
    override?: { auth?: 'key' | 'password'; credential_id?: number | null; password?: string },
  ) => ({
    name: a.address,
    address: a.address,
    port: Number(a.port) || 22,
    username: a.username,
    auth: override?.auth ?? auth,
    password: override?.password !== undefined ? override.password : auth === 'password' ? password : '',
    credential_id: override?.credential_id !== undefined ? override.credential_id : auth === 'key' ? credentialId : null,
    auto_discover_agents: true,
  })

  const saveHost = async (
    body: Record<string, unknown>,
    opts?: { hostKeyToken?: string; successToast?: string; submitGen?: number },
  ) => {
    const payload = opts?.hostKeyToken ? { ...body, host_key_token: opts.hostKeyToken } : body
    const startGen = opts?.submitGen ?? authGen()
    if (authGen() !== startGen) return
    onOnboardingHoldChange?.(true)
    try {
      const created = await api<Host>('POST', '/api/hosts', payload)
      if (authGen() !== startGen) return
      if (opts?.successToast) toast(opts.successToast)
      else toast(t('host.savedExistingKeyToast'))
      void api('POST', `/api/hosts/${created.id}/probe`, undefined, { timeoutMs: 30000 }).catch(() => {})
      setPassword('')
      setImportPem('')
      setImportPassphrase('')
      if (!boot?.corrald_admin_disabled && created.auth !== 'ask') {
        try {
          const st = await getHostCorrald(created.id)
          if (authGen() !== startGen) return
          if (shouldPromptCorraldOnboarding(st, { adminDisabled: boot?.corrald_admin_disabled, auth: created.auth })) {
            if (typeof window !== 'undefined' && !isAgentsWorkbenchPath(window.location.pathname, getPrefs().defaultHome)) {
              return
            }
            updateCorraldStep({ host: created, status: st! })
            return
          }
        } catch {
          if (authGen() !== startGen) return
          // Non-fatal: continue directly when corrald status endpoint is unavailable.
        }
      }
      if (authGen() !== startGen) return
      onConnected(created)
    } finally {
      onOnboardingHoldChange?.(false)
    }
  }

  const runAutoKey = async (
    body: Record<string, unknown>,
    opId: string,
    installPw: string,
    opts?: { acceptFingerprint?: string; keepCorrald?: boolean; submitGen?: number },
  ) => {
    const startGen = opts?.submitGen ?? authGen()
    setBusy(true)
    setErrors({})
    try {
      const r = await api<HostCheck & { host?: Host; credential?: KeyCred }>(
        'POST',
        '/api/hosts/install-key',
        {
          ...body,
          id: 0,
          auth: 'key',
          password: '',
          credential_id: null,
          generate_key_name: generatedKeyName(String(body.address || 'host')),
          save_generated_key: true,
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
        const field = coldStartErrorField(r.field, auth)
        setErrors({ [field]: checkText(r, 'password') })
        return
      }
      const createdCredId = r.created_credential_id ?? r.credential?.id ?? null
      if (!createdCredId) {
        setErrors({ '': t('error.internal') })
        return
      }
      await saveHost(
        { ...body, auth: 'key', password: '', credential_id: createdCredId },
        { hostKeyToken: r.host_key_token, successToast: t('host.savedAutoKeyToast'), submitGen: startGen },
      )
    } catch (err) {
      autoKeyOpRef.current = null
      if (authGen() !== startGen) return
      const field = coldStartErrorField(err instanceof ApiError ? err.field : undefined, auth)
      setErrors({ [field]: errorText(err) })
    } finally {
      setBusy(false)
    }
  }

  const runCheckAndSave = async (body: Record<string, unknown>, acceptFingerprint?: string, submitGen?: number) => {
    const startGen = submitGen ?? authGen()
    setBusy(true)
    setErrors({})
    try {
      const c = await api<HostCheck>(
        'POST',
        '/api/hosts/test',
        { ...body, verify_first_use: true, ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}) },
        { timeoutMs: 30000 },
      )
      if (authGen() !== startGen) return
      if (!c.ok && c.stage === 'hostkey' && (c.reason === 'unknown' || c.reason === 'changed') && c.fingerprint) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'check_save',
          mode: c.reason === 'unknown' ? 'first' : 'changed',
          fingerprint: c.fingerprint,
          expected: c.expected,
          corraldEnabled: c.corrald_enabled,
          body,
          submitGen: startGen,
        })
        return
      }
      if (!c.ok) {
        const field = coldStartErrorField(c.field, auth)
        setErrors({ [field]: checkText(c, auth) })
        return
      }
      await saveHost(body, { hostKeyToken: c.host_key_token, submitGen: startGen })
    } catch (err) {
      if (authGen() !== startGen) return
      if (err instanceof ApiError && typeof err.extra?.got === 'string' && err.extra.got) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'check_save',
          mode: typeof err.extra?.expected === 'string' && err.extra.expected ? 'changed' : 'first',
          fingerprint: err.extra.got,
          expected: typeof err.extra?.expected === 'string' ? err.extra.expected : undefined,
          body,
          submitGen: startGen,
        })
        return
      }
      const field = coldStartErrorField(err instanceof ApiError ? err.field : undefined, auth)
      setErrors({ [field]: errorText(err) })
    } finally {
      setBusy(false)
    }
  }

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || generatingKey || readingKeyFile) return
    if (auth === 'key' && importErr && !importPem.trim()) {
      retryImportBtnRef.current?.focus()
      return
    }
    const submitGen = authGen()
    const a = applySmartParse(address)
    const hasPendingImport = auth === 'key' && !readingKeyFile && importPem.trim().length > 0
    const found = hostFormErrors({
      name: a.address,
      address: a.address,
      port: a.port,
      username: a.username,
      auth,
      credentialId: auth === 'key' ? (hasPendingImport ? 1 : credentialId) : null,
      password: auth === 'password' ? password : '',
      hadPassword: false,
      tmuxSocket: '',
    })
    if (found.length > 0) {
      setErrors(Object.fromEntries(found.map(([f, k]) => [f, t(k)])))
      return
    }

    let resolvedCredId = credentialId
    if (hasPendingImport) {
      setBusy(true)
      setErrors({})
      setImportErr('')
      try {
        const keyLabel =
          importName.trim() ||
          importFileName.replace(/\.(pem|key|ppk)$/i, '') ||
          generatedKeyName(a.address || 'imported')
        const created = await api<KeyCred>('POST', '/api/credentials', {
          name: keyLabel,
          mode: 'import',
          private_key: importPem,
          passphrase: importPassphrase,
        })
        if (authGen() !== submitGen) {
          setBusy(false)
          return
        }
        resolvedCredId = created.id
        setKeys((prev) => [created, ...prev.filter((k) => k.id !== created.id)])
        setCredentialId(created.id)
        clearImportState()
      } catch (err) {
        setBusy(false)
        if (authGen() !== submitGen) return
        setImportErr(errorText(err))
        return
      }
    }

    const body = buildBody(a, auth === 'key' ? { auth: 'key', credential_id: resolvedCredId, password: '' } : undefined)
    if (auth === 'password' && passwordMode === 'auto_key') {
      const pwOnce = password
      const opId = makeInstallKeyOperationId()
      setPassword('')
      autoKeyOpRef.current = { opId, password: pwOnce }
      await runAutoKey(body, opId, pwOnce, { submitGen })
      return
    }
    await runCheckAndSave(body, undefined, submitGen)
  }

  const hasPendingImportFile = auth === 'key' && Boolean(readingKeyFile || importPem || importErr)

  const coldMascotMood: MascotMood =
    auth === 'password' && passFocused
      ? showPassword
        ? 'peek'
        : 'cover'
      : auth === 'key' && importPem && importPassFocused
        ? showImportPass
          ? 'peek'
          : 'cover'
        : 'alert'

  return (
    <div className="cold-start-stage">
      <div className="cold-start-perch" aria-hidden="true">
        <CorralMascot variant="perch" mood={coldMascotMood} height={54} />
      </div>
      <section className="cold-start-card" aria-label={t('workbench.coldStart.title')}>
        <div className="cold-start-main">
          <div className="cold-start-head">
            <div className="cold-start-head-icon">
              <Server size={16} aria-hidden="true" />
            </div>
            <div className="cold-start-head-copy">
              <h2>{t('workbench.coldStart.title')}</h2>
              <p className="hint cold-start-sub">{t('workbench.coldStart.sub')}</p>
            </div>
          </div>

          <form className="form cold-start-form" onSubmit={handleSubmit} noValidate>
            <div className="cold-start-addr-row">
              <div className="cold-start-col-addr">
                <Field label={t('host.address')} htmlFor="cs-addr" error={errors.address} hint={!errors.address ? t('host.addressSmartHint') : undefined}>
                  <input
                    id="cs-addr"
                    className="input"
                    value={address}
                    onPaste={handleAddressPaste}
                    onBlur={() => {
                      if (address.trim()) applySmartParse(address)
                    }}
                    onChange={(e) => {
                      setAddress(e.target.value)
                      setErrors((prev) => ({ ...prev, address: '', '': '' }))
                    }}
                    placeholder={t('host.addressPlaceholder')}
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    disabled={busy}
                  />
                </Field>
              </div>
              <div className="cold-start-col-port">
                <Field label={t('host.port')} htmlFor="cs-port" error={errors.port}>
                  <input
                    id="cs-port"
                    className="input"
                    value={port}
                    onChange={(e) => {
                      setPort(e.target.value.replace(/\D/g, ''))
                      setErrors((prev) => ({ ...prev, port: '', '': '' }))
                    }}
                    inputMode="numeric"
                    placeholder="22"
                    disabled={busy}
                  />
                </Field>
              </div>
            </div>

            <Field label={t('host.username')} htmlFor="cs-user" error={errors.username}>
              <div className="cold-start-user-row">
                <input
                  id="cs-user"
                  className="input cold-start-user-input"
                  value={username}
                  onChange={(e) => {
                    setUsername(e.target.value)
                    setErrors((prev) => ({ ...prev, username: '', '': '' }))
                  }}
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  disabled={busy}
                />
                <div className="cold-start-preset-chips" role="group" aria-label={t('host.usernamePresets')}>
                  {PRESET_USERS.map((u) => (
                    <button
                      key={u}
                      type="button"
                      className={'cold-start-preset-chip' + (username === u ? ' is-active' : '')}
                      aria-pressed={username === u}
                      disabled={busy}
                      onClick={() => {
                        setUsername(u)
                        setErrors((prev) => ({ ...prev, username: '', '': '' }))
                      }}
                    >
                      {u}
                    </button>
                  ))}
                </div>
              </div>
            </Field>

            <div className="field">
              <span className="field-label">{t('host.auth')}</span>
              <div className="cold-start-auth-seg" role="radiogroup" aria-label={t('host.auth')}>
                <button
                  type="button"
                  role="radio"
                  aria-checked={method === 'auto_key'}
                  className={'cold-start-auth-btn' + (method === 'auto_key' ? ' is-on' : '')}
                  title={t('host.passwordMode.autoKey')}
                  disabled={busy}
                  onClick={() => {
                    setMethod('auto_key')
                    setShowPassword(false)
                    clearImportState()
                    setErrors({})
                  }}
                >
                  {t('workbench.coldStart.authAutoKey')}
                </button>
                <button
                  type="button"
                  role="radio"
                  aria-checked={method === 'key'}
                  className={'cold-start-auth-btn' + (method === 'key' ? ' is-on' : '')}
                  disabled={busy}
                  onClick={() => {
                    setMethod('key')
                    setShowPassword(false)
                    setErrors({})
                  }}
                >
                  {t('host.authKey')}
                </button>
                <button
                  type="button"
                  role="radio"
                  aria-checked={method === 'save_password'}
                  className={'cold-start-auth-btn' + (method === 'save_password' ? ' is-on' : '')}
                  disabled={busy || forbidSavedPassword}
                  title={forbidSavedPassword ? t('host.passwordMode.savePasswordDisabled') : t('host.passwordMode.savePassword')}
                  onClick={() => {
                    setMethod('save_password')
                    setShowPassword(false)
                    clearImportState()
                    setErrors({})
                  }}
                >
                  {t('workbench.coldStart.authSavePassword')}
                </button>
              </div>
            </div>

            {auth === 'password' ? (
              <Field
                label={t('host.password')}
                htmlFor="cs-pass"
                error={errors.password}
                hint={
                  method === 'auto_key'
                    ? t('host.passwordMode.autoKeyHint')
                    : forbidSavedPassword
                      ? t('host.passwordMode.savePasswordDisabled')
                      : t('host.passwordMode.savePasswordHint')
                }
              >
                <div className="cold-start-pass-wrap">
                  <input
                    id="cs-pass"
                    className="input cold-start-pass-input"
                    type={showPassword ? 'text' : 'password'}
                    autoComplete="new-password"
                    value={password}
                    onFocus={() => setPassFocused(true)}
                    onBlur={() => setPassFocused(false)}
                    onChange={(e) => {
                      setPassword(e.target.value)
                      setErrors((prev) => ({ ...prev, password: '', '': '' }))
                    }}
                    disabled={busy}
                  />
                  <button
                    type="button"
                    className="icon-btn cold-start-pass-eye"
                    aria-label={showPassword ? t('common.close') : t('host.password')}
                    aria-pressed={showPassword}
                    disabled={busy}
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={() => setShowPassword((v) => !v)}
                  >
                    {showPassword ? <EyeOff size={15} aria-hidden="true" /> : <Eye size={15} aria-hidden="true" />}
                  </button>
                </div>
              </Field>
            ) : (
              <div
                className={'field cold-start-key-block' + (importOver ? ' is-over' : '')}
                onDragOver={(e) => {
                  if (![...e.dataTransfer.types].includes('Files')) return
                  e.preventDefault()
                  if (busy || generatingKey) return
                  setImportOver(true)
                }}
                onDragLeave={(e) => {
                  if (e.currentTarget.contains(e.relatedTarget as Node | null)) return
                  setImportOver(false)
                }}
                onDrop={handleDropKey}
              >
                <input
                  ref={keyFileInputRef}
                  type="file"
                  hidden
                  onChange={(e) => {
                    readPrivateKeyFile(e.target.files?.[0])
                    e.target.value = ''
                  }}
                />

                {keys.length === 0 && !hasPendingImportFile ? (
                  <>
                    <span className="field-label">{t('host.key')}</span>
                    <div className={'cold-start-import-box' + (importOver ? ' is-over' : '')}>
                      <div className="cold-start-import-actions">
                        <button
                          key="import-file"
                          type="button"
                          className="btn btn-sm"
                          disabled={busy || generatingKey}
                          onClick={() => keyFileInputRef.current?.click()}
                        >
                          <Upload size={13} aria-hidden="true" />
                          <span>{t('host.keyImportFile')}</span>
                        </button>
                        <button
                          key="generate-key"
                          type="button"
                          className="btn btn-sm"
                          disabled={busy || generatingKey}
                          onClick={() => void handleGenerateKey()}
                        >
                          <KeyRound size={13} aria-hidden="true" />
                          <span>{t('host.keyGenerateNew')}</span>
                        </button>
                      </div>
                      <span className="cold-start-import-hint">{t('host.keyDropHint')}</span>
                    </div>
                  </>
                ) : !hasPendingImportFile ? (
                  <>
                    <div className="cold-start-key-head">
                      <label htmlFor="cs-key">{t('host.key')}</label>
                      <div className="cold-start-key-acts">
                        <button
                          key="import-file"
                          type="button"
                          className="btn btn-sm"
                          disabled={busy || generatingKey}
                          onClick={() => keyFileInputRef.current?.click()}
                        >
                          <Upload size={13} aria-hidden="true" />
                          <span>{t('host.keyImportFile')}</span>
                        </button>
                        <button
                          key="generate-key"
                          type="button"
                          className="btn btn-sm"
                          disabled={busy || generatingKey}
                          onClick={() => void handleGenerateKey()}
                        >
                          <KeyRound size={13} aria-hidden="true" />
                          <span>{t('host.keyGenerateNew')}</span>
                        </button>
                      </div>
                    </div>

                    <select
                      id="cs-key"
                      className="select"
                      value={credentialId ?? ''}
                      disabled={busy}
                      onChange={(e) => {
                        const nextId = e.target.value ? Number(e.target.value) : null
                        setCredentialId(nextId)
                        setErrors((prev) => ({ ...prev, credential_id: '', '': '' }))
                      }}
                    >
                      <option value="">—</option>
                      {keys.map((k) => (
                        <option key={k.id} value={k.id}>
                          {formatKeyOptionLabel(k, keys)}
                        </option>
                      ))}
                    </select>

                    {generatedKey && generatedKey.id === credentialId && (
                      <div className="cold-start-pubkey-box" role="status">
                        <div className="cold-start-pubkey-top">
                          <span>{t('host.keyGeneratedHint')}</span>
                          <button
                            key="copy-pubkey"
                            type="button"
                            className="btn btn-sm"
                            onClick={() => {
                              void copyText(generatedKey.public_key).then((ok) => {
                                if (ok) {
                                  setCopiedPubKey(true)
                                  toast(t('common.copied'))
                                  window.setTimeout(() => setCopiedPubKey(false), 1600)
                                }
                              })
                            }}
                          >
                            {copiedPubKey ? <Check size={13} aria-hidden="true" /> : <Copy size={13} aria-hidden="true" />}
                            <span>{t('host.copyPubKey')}</span>
                          </button>
                        </div>
                        <code className="cold-start-pubkey-code">{generatedKey.public_key}</code>
                      </div>
                    )}
                  </>
                ) : (
                  <>
                    <div className="cold-start-key-head">
                      <span className="field-label">{t('host.key')}</span>
                      <div className="cold-start-key-acts">
                        <button
                          key="generate-key"
                          type="button"
                          className="btn btn-sm"
                          disabled={busy || generatingKey}
                          onClick={() => void handleGenerateKey()}
                        >
                          <KeyRound size={13} aria-hidden="true" />
                          <span>{t('host.keyGenerateNew')}</span>
                        </button>
                      </div>
                    </div>

                    <div className={'cold-start-import-box' + (importOver ? ' is-over' : '')}>
                      {importPem ? (
                        <>
                          <div className="cold-start-import-row">
                            <div className="cold-start-file-meta">
                              <FileUp size={14} aria-hidden="true" />
                              <span className="cold-start-file-name" title={importFileName}>{importFileName}</span>
                            </div>
                            <button
                              key="replace-file"
                              type="button"
                              className="btn btn-sm"
                              disabled={busy}
                              onClick={() => keyFileInputRef.current?.click()}
                            >
                              {t('keys.replaceFile')}
                            </button>
                            <button
                              key="clear-import"
                              type="button"
                              className="icon-btn cold-start-import-clear"
                              aria-label={t('common.close')}
                              disabled={busy}
                              onClick={clearImportState}
                            >
                              <X size={13} aria-hidden="true" />
                            </button>
                          </div>
                          <div className="cold-start-import-fields">
                            <input
                              ref={importNameInputRef}
                              type="text"
                              className="input"
                              value={importName}
                              placeholder={t('keys.namePlaceholder')}
                              disabled={busy}
                              onChange={(e) => {
                                importNameEditedRef.current = true
                                setImportName(e.target.value)
                              }}
                            />
                            <div className="cold-start-pass-wrap">
                              <input
                                id="cs-key-pass"
                                type={showImportPass ? 'text' : 'password'}
                                className="input cold-start-pass-input"
                                autoComplete="off"
                                value={importPassphrase}
                                placeholder={t('keys.passphrase')}
                                disabled={busy}
                                onFocus={() => setImportPassFocused(true)}
                                onBlur={() => setImportPassFocused(false)}
                                onChange={(e) => setImportPassphrase(e.target.value)}
                              />
                              <button
                                key="toggle-import-pass"
                                type="button"
                                className="icon-btn cold-start-pass-eye"
                                aria-label={t('keys.passphrase')}
                                aria-pressed={showImportPass}
                                disabled={busy}
                                onMouseDown={(e) => e.preventDefault()}
                                onClick={() => setShowImportPass((v) => !v)}
                              >
                                {showImportPass ? <EyeOff size={14} aria-hidden="true" /> : <Eye size={14} aria-hidden="true" />}
                              </button>
                            </div>
                          </div>
                        </>
                      ) : (
                        <div className="cold-start-import-row">
                          <button
                            key="retry-import-file"
                            ref={retryImportBtnRef}
                            type="button"
                            className="btn btn-sm"
                            disabled={busy || readingKeyFile}
                            onClick={() => keyFileInputRef.current?.click()}
                          >
                            <FileUp size={13} aria-hidden="true" />
                            <span>{t('host.keyImportFile')}</span>
                          </button>
                          <span className="cold-start-import-hint">
                            {readingKeyFile ? t('common.loading') : t('host.keyDropHint')}
                          </span>
                          <button
                            key="clear-import"
                            type="button"
                            className="icon-btn cold-start-import-clear"
                            aria-label={t('common.close')}
                            disabled={busy}
                            onClick={clearImportState}
                          >
                            <X size={13} aria-hidden="true" />
                          </button>
                        </div>
                      )}
                      {importErr && <p className="err" role="alert">{importErr}</p>}
                    </div>
                  </>
                )}

                {errors.credential_id && <p className="err" role="alert">{errors.credential_id}</p>}
              </div>
            )}

            {errors[''] && <p className="err" role="alert">{errors['']}</p>}

            <div className="cold-start-actions">
              <button type="submit" className="btn btn-primary" disabled={busy || generatingKey || readingKeyFile}>
                {busy ? t('workbench.coldStart.connecting') : t('workbench.coldStart.connectBtn')}
              </button>
            </div>
          </form>
        </div>

      {hostKeyPrompt && (
        <HostKeyDialog
          mode={hostKeyPrompt.mode}
          hostName={`${username.trim()}@${address.trim()}`}
          got={hostKeyPrompt.fingerprint}
          expected={hostKeyPrompt.expected}
          corraldEnabled={hostKeyPrompt.corraldEnabled}
          keepCorrald={keepCorrald}
          onKeepCorraldChange={setKeepCorrald}
          busy={busy}
          confirmLabel={t(hostKeyPrompt.mode === 'first' ? 'hostkey.firstTrustContinue' : 'hostkey.trustTest')}
          onCancel={() => {
            setHostKeyPrompt(null)
            autoKeyOpRef.current = null
          }}
          onConfirm={() => {
            const p = hostKeyPrompt
            setHostKeyPrompt(null)
            if (authGen() !== p.submitGen) {
              autoKeyOpRef.current = null
              return
            }
            if (p.kind === 'auto_key' && autoKeyOpRef.current) {
              const { opId, password: pw } = autoKeyOpRef.current
              void runAutoKey(p.body, opId, pw, {
                acceptFingerprint: p.fingerprint,
                keepCorrald: p.corraldEnabled ? (keepCorrald ?? false) : undefined,
                submitGen: p.submitGen,
              })
            } else if (p.kind === 'check_save') {
              void runCheckAndSave(p.body, p.fingerprint, p.submitGen)
            }
          }}
        />
      )}
      </section>
    </div>
  )
}
