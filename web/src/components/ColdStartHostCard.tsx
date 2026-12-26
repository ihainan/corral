import { useEffect, useRef, useState, type FormEvent } from 'react'
import { KeyRound, Plus, Server, SquareTerminal, Wrench } from 'lucide-react'
import { api, ApiError, errorText, type Host, type KeyCred, type SessionInfo } from '../api'
import { estimateSize } from '../connect'
import { t } from '../i18n'
import { navigate } from '../router'
import { useSession } from '../app'
import { Field, useToast } from './ui'
import { HostKeyDialog } from './HostKeyDialog'
import { checkText, formatKeyOptionLabel, hostFormErrors, parseHostAddressInput, type HostCheck } from '../pages/pageText'
import { makeInstallKeyOperationId, type PasswordFlowMode } from '../pages/m1HostAccessLogic'
import { generatedKeyName } from '../terminal/accessHint'

const PRESET_USERS = ['root', 'ubuntu', 'ec2-user', 'debian'] as const

export function ColdStartHostCard({
  mode,
  unreadyHosts,
  onConnected,
}: {
  mode: 'no_hosts' | 'needs_host_repair'
  unreadyHosts?: Host[]
  onConnected: (host: Host) => void
}) {
  const { boot } = useSession()
  const forbidSavedPassword = !!boot?.forbid_saved_password
  const toast = useToast()
  const [address, setAddress] = useState('')
  const [port, setPort] = useState('22')
  const [username, setUsername] = useState('')
  const [auth, setAuth] = useState<'key' | 'password'>('password')
  const [passwordMode, setPasswordMode] = useState<PasswordFlowMode>('auto_key')
  const [password, setPassword] = useState('')
  const [credentialId, setCredentialId] = useState<number | null>(null)
  const [keys, setKeys] = useState<KeyCred[]>([])
  const [busy, setBusy] = useState(false)
  const [adhocBusy, setAdhocBusy] = useState(false)
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [hostKeyPrompt, setHostKeyPrompt] = useState<
    | {
        kind: 'auto_key' | 'check_save'
        mode: 'first' | 'changed'
        fingerprint: string
        expected?: string
        corraldEnabled?: boolean
        body: Record<string, unknown>
      }
    | {
        kind: 'adhoc'
        mode: 'first' | 'changed'
        fingerprint: string
        expected?: string
        payload: Record<string, unknown>
      }
    | null
  >(null)
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)
  const autoKeyOpRef = useRef<{ opId: string; password: string } | null>(null)

  useEffect(() => {
    if (mode !== 'no_hosts') return
    let alive = true
    void api<KeyCred[]>('GET', '/api/credentials')
      .then((list) => {
        if (!alive || !Array.isArray(list)) return
        setKeys(list)
        if (list.length > 0) {
          setCredentialId((cur) => cur ?? list[0].id)
        }
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [mode])

  if (mode === 'needs_host_repair' && unreadyHosts && unreadyHosts.length > 0) {
    return (
      <section className="cold-start-card" aria-label={t('workbench.coldStart.repairTitle')}>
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

  const parsedFields = () => {
    const parsed = parseHostAddressInput(address)
    const a = parsed ? parsed.address : address.trim()
    const p = (parsed?.port ?? port.trim()) || '22'
    const u = parsed?.username ?? username.trim()
    if (parsed) {
      setAddress(a)
      setPort(p)
      setUsername(u)
    }
    return { address: a, port: p, username: u }
  }

  const buildBody = (a: { address: string; port: string; username: string }, override?: { auth?: 'key' | 'password'; credential_id?: number | null; password?: string }) => ({
    name: a.address,
    address: a.address,
    port: Number(a.port) || 22,
    username: a.username,
    auth: override?.auth ?? auth,
    password: override?.password !== undefined ? override.password : auth === 'password' ? password : '',
    credential_id: override?.credential_id !== undefined ? override.credential_id : auth === 'key' ? credentialId : null,
    auto_discover_agents: true,
  })

  const saveHost = async (body: Record<string, unknown>, opts?: { hostKeyToken?: string; successToast?: string }) => {
    const payload = opts?.hostKeyToken ? { ...body, host_key_token: opts.hostKeyToken } : body
    const created = await api<Host>('POST', '/api/hosts', payload)
    if (opts?.successToast) toast(opts.successToast)
    else toast(t('host.savedExistingKeyToast'))
    void api('POST', `/api/hosts/${created.id}/probe`, undefined, { timeoutMs: 30000 }).catch(() => {})
    setPassword('')
    onConnected(created)
  }

  const runAutoKey = async (
    body: Record<string, unknown>,
    opId: string,
    installPw: string,
    opts?: { acceptFingerprint?: string; keepCorrald?: boolean },
  ) => {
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
      if (!r.ok && r.stage === 'hostkey' && (r.reason === 'unknown' || r.reason === 'changed') && r.fingerprint) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'auto_key',
          mode: r.reason === 'unknown' ? 'first' : 'changed',
          fingerprint: r.fingerprint,
          expected: r.expected,
          corraldEnabled: r.corrald_enabled,
          body,
        })
        return
      }
      autoKeyOpRef.current = null
      if (!r.ok) {
        setErrors({ '': checkText(r, 'password') })
        return
      }
      const createdCredId = r.created_credential_id ?? r.credential?.id ?? null
      if (!createdCredId) {
        setErrors({ '': t('error.internal') })
        return
      }
      await saveHost(
        { ...body, auth: 'key', password: '', credential_id: createdCredId },
        { hostKeyToken: r.host_key_token, successToast: t('host.savedAutoKeyToast') },
      )
    } catch (err) {
      autoKeyOpRef.current = null
      setErrors({ '': errorText(err) })
    } finally {
      setBusy(false)
    }
  }

  const runCheckAndSave = async (body: Record<string, unknown>, acceptFingerprint?: string) => {
    setBusy(true)
    setErrors({})
    try {
      const c = await api<HostCheck>(
        'POST',
        '/api/hosts/test',
        { ...body, verify_first_use: true, ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}) },
        { timeoutMs: 30000 },
      )
      if (!c.ok && c.stage === 'hostkey' && (c.reason === 'unknown' || c.reason === 'changed') && c.fingerprint) {
        setKeepCorrald(null)
        setHostKeyPrompt({
          kind: 'check_save',
          mode: c.reason === 'unknown' ? 'first' : 'changed',
          fingerprint: c.fingerprint,
          expected: c.expected,
          corraldEnabled: c.corrald_enabled,
          body,
        })
        return
      }
      if (!c.ok) {
        setErrors({ '': checkText(c, auth) })
        return
      }
      await saveHost(body, { hostKeyToken: c.host_key_token })
    } catch (err) {
      setErrors({ '': errorText(err) })
    } finally {
      setBusy(false)
    }
  }

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || adhocBusy) return
    const a = parsedFields()
    const found = hostFormErrors({
      name: a.address,
      address: a.address,
      port: a.port,
      username: a.username,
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
    const body = buildBody(a)
    if (auth === 'password' && passwordMode === 'auto_key') {
      const pwOnce = password
      const opId = makeInstallKeyOperationId()
      setPassword('')
      autoKeyOpRef.current = { opId, password: pwOnce }
      await runAutoKey(body, opId, pwOnce)
      return
    }
    await runCheckAndSave(body)
  }

  const openAdhoc = async (acceptFingerprint?: string, existingPayload?: Record<string, unknown>) => {
    if (busy || adhocBusy) return
    let payload = existingPayload
    if (!payload) {
      const a = parsedFields()
      const found = hostFormErrors({
        name: a.address,
        address: a.address,
        port: a.port,
        username: a.username,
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
        address: a.address,
        port: Number(a.port) || 22,
        username: a.username,
        auth,
        ...(auth === 'password' ? { password } : { credential_id: credentialId }),
        ...estimateSize(),
      }
    }
    setAdhocBusy(true)
    setErrors({})
    try {
      const res = await api<SessionInfo | { hostkey: { fingerprint: string } }>(
        'POST',
        '/api/adhoc/sessions',
        { ...payload, ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}) },
        { timeoutMs: 30000 },
      )
      if ('hostkey' in res && res.hostkey?.fingerprint) {
        setHostKeyPrompt({ kind: 'adhoc', mode: 'first', fingerprint: res.hostkey.fingerprint, payload })
        return
      }
      if ('id' in res && res.id) {
        setPassword('')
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
            kind: 'adhoc',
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
      setAdhocBusy(false)
    }
  }

  return (
    <section className="cold-start-card" aria-label={t('workbench.coldStart.title')}>
      <div className="cold-start-head">
        <Server size={18} aria-hidden="true" />
        <h2>{t('workbench.coldStart.title')}</h2>
      </div>
      <p className="hint">{t('workbench.coldStart.sub')}</p>
      <form className="form cold-start-form" onSubmit={handleSubmit} noValidate>
        <div className="row2">
          <Field label={t('host.address')} htmlFor="cs-addr" error={errors.address}>
            <input
              id="cs-addr"
              className="input"
              value={address}
              onChange={(e) => {
                setAddress(e.target.value)
                setErrors((prev) => ({ ...prev, address: '', '': '' }))
              }}
              placeholder={t('host.addressPlaceholder')}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              disabled={busy || adhocBusy}
            />
          </Field>
          <div className="port">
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
                disabled={busy || adhocBusy}
              />
            </Field>
          </div>
        </div>
        <Field label={t('host.username')} htmlFor="cs-user" error={errors.username}>
          <input
            id="cs-user"
            className="input"
            value={username}
            onChange={(e) => {
              setUsername(e.target.value)
              setErrors((prev) => ({ ...prev, username: '', '': '' }))
            }}
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            disabled={busy || adhocBusy}
          />
          <div className="host-preset-chips" role="group" aria-label={t('host.usernamePresets')}>
            {PRESET_USERS.map((u) => (
              <button
                key={u}
                type="button"
                className={'preset-chip' + (username === u ? ' is-active' : '')}
                aria-pressed={username === u}
                disabled={busy || adhocBusy}
                onClick={() => {
                  setUsername(u)
                  setErrors((prev) => ({ ...prev, username: '', '': '' }))
                }}
              >
                {u}
              </button>
            ))}
          </div>
        </Field>
        <div className="field">
          <span className="field-label">{t('host.auth')}</span>
          <div className="seg" role="group" aria-label={t('host.auth')}>
            <button
              type="button"
              aria-pressed={auth === 'key'}
              disabled={busy || adhocBusy}
              onClick={() => {
                setAuth('key')
                setErrors({})
              }}
            >
              {t('host.authKey')}
            </button>
            <button
              type="button"
              aria-pressed={auth === 'password'}
              disabled={busy || adhocBusy}
              onClick={() => {
                setAuth('password')
                if (forbidSavedPassword) setPasswordMode('auto_key')
                setErrors({})
              }}
            >
              {t('host.authPassword')}
            </button>
          </div>
        </div>
        {auth === 'password' ? (
          <>
            <Field label={t('host.password')} htmlFor="cs-pass" error={errors.password}>
              <input
                id="cs-pass"
                className="input"
                type="password"
                autoComplete="new-password"
                value={password}
                onChange={(e) => {
                  setPassword(e.target.value)
                  setErrors((prev) => ({ ...prev, password: '', '': '' }))
                }}
                disabled={busy || adhocBusy}
              />
            </Field>
            <div className="host-pw-mode" role="radiogroup" aria-label={t('host.passwordMode.title')}>
              <label className={'host-pw-mode-card' + (passwordMode === 'auto_key' ? ' is-selected' : '')}>
                <input
                  type="radio"
                  name="cs-pw-mode"
                  value="auto_key"
                  checked={passwordMode === 'auto_key'}
                  disabled={busy || adhocBusy}
                  onChange={() => setPasswordMode('auto_key')}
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
                  name="cs-pw-mode"
                  value="save_password"
                  checked={passwordMode === 'save_password'}
                  disabled={forbidSavedPassword || busy || adhocBusy}
                  onChange={() => setPasswordMode('save_password')}
                />
                <span className="host-pw-mode-text">
                  <strong>{t('host.passwordMode.savePassword')}</strong>
                  <small>{forbidSavedPassword ? t('host.passwordMode.savePasswordDisabled') : t('host.passwordMode.savePasswordHint')}</small>
                </span>
              </label>
            </div>
          </>
        ) : (
          <div className="field">
            <label htmlFor="cs-key">{t('host.key')}</label>
            {keys.length > 0 ? (
              <select
                id="cs-key"
                className="select"
                value={credentialId ?? ''}
                disabled={busy || adhocBusy}
                onChange={(e) => {
                  setCredentialId(e.target.value ? Number(e.target.value) : null)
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
            ) : (
              <p className="hint">{t('host.keyNone')}</p>
            )}
            {errors.credential_id && <p className="err" role="alert">{errors.credential_id}</p>}
            <div className="cold-start-key-acts">
              <button
                type="button"
                className="btn btn-sm"
                disabled={busy || adhocBusy}
                onClick={() => navigate('/hosts/new?from=workbench')}
              >
                <KeyRound size={14} aria-hidden="true" />
                {t('hosts.add')}
              </button>
            </div>
          </div>
        )}
        {errors[''] && <p className="err" role="alert">{errors['']}</p>}
        <div className="cold-start-actions">
          <button type="submit" className="btn btn-primary" disabled={busy || adhocBusy}>
            {busy ? t('workbench.coldStart.connecting') : t('workbench.coldStart.connectBtn')}
          </button>
          <button
            type="button"
            className="btn btn-ghost"
            disabled={busy || adhocBusy}
            onClick={() => void openAdhoc()}
          >
            <SquareTerminal size={15} aria-hidden="true" />
            {t('workbench.coldStart.adhocLink')}
          </button>
        </div>
      </form>
      {hostKeyPrompt && (
        <HostKeyDialog
          mode={hostKeyPrompt.mode}
          hostName={`${username.trim()}@${address.trim()}`}
          got={hostKeyPrompt.fingerprint}
          expected={hostKeyPrompt.expected}
          corraldEnabled={hostKeyPrompt.kind !== 'adhoc' ? hostKeyPrompt.corraldEnabled : undefined}
          keepCorrald={keepCorrald}
          onKeepCorraldChange={setKeepCorrald}
          busy={busy || adhocBusy}
          confirmLabel={t(hostKeyPrompt.mode === 'first' ? 'hostkey.firstTrustContinue' : 'hostkey.trustTest')}
          onCancel={() => {
            setHostKeyPrompt(null)
            autoKeyOpRef.current = null
          }}
          onConfirm={() => {
            const p = hostKeyPrompt
            setHostKeyPrompt(null)
            if (p.kind === 'adhoc') {
              void openAdhoc(p.fingerprint, p.payload)
            } else if (p.kind === 'auto_key' && autoKeyOpRef.current) {
              const { opId, password: pw } = autoKeyOpRef.current
              void runAutoKey(p.body, opId, pw, {
                acceptFingerprint: p.fingerprint,
                keepCorrald: p.corraldEnabled ? (keepCorrald ?? false) : undefined,
              })
            } else if (p.kind === 'check_save') {
              void runCheckAndSave(p.body, p.fingerprint)
            }
          }}
        />
      )}
    </section>
  )
}
