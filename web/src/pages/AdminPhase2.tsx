import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { ExternalLink, Lock, ShieldAlert, Trash2, TriangleAlert, X } from 'lucide-react'
import {
  api,
  authGen,
  errorText,
  onAuthChange,
  type AdminSecurityPolicy,
  type AdminSession,
  type AdminUser,
  type AdminUserDetail,
  type SavedPasswordImpact,
} from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { formatDateTime, formatList, t } from '../i18n'
import { useSession } from '../app'
import { navigate } from '../router'
import { AppLink } from '../components/AppLink'
import { isPlainPrimaryClick } from '../linkPolicy'
import { isDesktopSettings, openSettingsModal } from './settingsModal'
import { Avatar } from '../components/Avatar'
import { BackButton, Confirm, Dialog, Field, LoadError, useToast } from '../components/ui'
import { Switch } from '../components/SettingsControls'
import { adminEndSessionToastKey } from '../terminal/endSessionPolicy'
import { MuxIcon } from '../terminal/muxIcons'
import { sessionMuxKind } from '../terminal/sessionName'
import {
  adminEndSessionCopy,
  adminSessionModeText,
  auditAction,
  auditDetail,
  auditTarget,
  formatPolicyDuration,
  sessionHosts,
  shortDateTime,
  userAuthMethodsText,
  whenText,
} from './pageText'

function formatUserAuditAction(action: string): string {
  if (/^host[_.-]?observer\b/i.test(action.trim())) return t('admin.audit.hostObserver')
  return auditAction(action)
}

// F. Delete user confirmation dialog (requires typing exact username).

export function DeleteUserDialog({
  user,
  initialDetail,
  onClose,
  onDeleted,
}: {
  user: Pick<AdminUser, 'id' | 'username' | 'display_name'>
  initialDetail?: AdminUserDetail | null
  onClose: () => void
  onDeleted: () => void
}) {
  const toast = useToast()
  const [detail, setDetail] = useState<AdminUserDetail | null>(initialDetail ?? null)
  const [loading, setLoading] = useState(!initialDetail)
  const [loadFailed, setLoadFailed] = useState(false)
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const detailRef = useRef<AdminUserDetail | null>(initialDetail ?? null)
  const ctlRef = useRef<LoadRetryController | null>(null)

  const fetchDetail = useCallback(() => {
    setLoading(true)
    setLoadFailed(false)
    ctlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    if (initialDetail) {
      detailRef.current = initialDetail
      return
    }
    detailRef.current = null
    setLoading(true)
    setLoadFailed(false)
    const ctl = createLoadRetryController<AdminUserDetail>({
      load: (signal) => api<AdminUserDetail>('GET', '/api/admin/users/' + user.id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => detailRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (d) => {
        if (!d || typeof d !== 'object' || typeof d.id !== 'number') throw new Error('invalid user detail payload')
        detailRef.current = d
        setDetail(d)
        setLoadFailed(false)
        setLoading(false)
      },
      onError: () => {
        setLoadFailed(true)
        setLoading(false)
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [initialDetail, user.id])

  const name = user.display_name || user.username
  const matched = typed.trim() === user.username

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || !matched) return
    setBusy(true)
    setError('')
    try {
      const res = await api<{
        recordings_failed?: number
        connections_disconnected?: number
      }>('DELETE', '/api/admin/users/' + user.id)
      const recFailed = res?.recordings_failed ?? 0
      if (recFailed > 0) {
        toast(t(recFailed === 1 ? 'admin.deleteDoneRecordingsFailedOne' : 'admin.deleteDoneRecordingsFailed', { name, n: recFailed }), true)
      } else {
        toast(t('admin.deleteDone', { name }))
      }
      onDeleted()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }

  const hostCount = detail?.host_count ?? 0
  const recCount = detail?.recording_count ?? 0

  return (
    <Dialog
      title={t('admin.deleteTitle', { name })}
      onClose={onClose}
      busy={busy}
      guard={!!typed || busy}
      icon={<Trash2 size={18} />}
      tone="danger"
      className="admin-delete-dialog"
    >
      <form className="form" onSubmit={submit}>
        <p className="lead">{t('admin.deleteLead')}</p>
        {loading ? (
          <p className="hint">{t('common.loading')}</p>
        ) : loadFailed && detail === null ? (
          <LoadError onRetry={fetchDetail} />
        ) : (
          <ul className="admin-impact-list">
            <li>{t('admin.deleteItemHosts', { n: hostCount })}</li>
            <li>{t('admin.deleteItemRecordings', { n: recCount })}</li>
            <li>{t('admin.deleteItemAccount')}</li>
          </ul>
        )}
        <p className="hint">{t('admin.deleteRemoteSessionsNote')}</p>
        <p className="hint">{t('admin.deleteAuditKeep', { username: user.username })}</p>
        <Field label={t('admin.deleteTypeLabel', { username: user.username })} htmlFor="del-user-confirm" error={error || undefined}>
          <input
            id="del-user-confirm"
            className="input mono"
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest' })}
            placeholder={t('admin.deleteTypePlaceholder', { username: user.username })}
            autoComplete="off"
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            disabled={busy}
          />
        </Field>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button className="btn btn-danger" disabled={busy || loading || loadFailed || !matched}>
            {t('admin.deleteConfirm')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

// G. Security policy panel (require two-step sign-in, forbid saved passwords,
// read-only login timeout display).

export function ForbidPasswordConfirmDialog({
  impact,
  onClose,
  onConfirm,
}: {
  impact: SavedPasswordImpact
  onClose: () => void
  onConfirm: (disconnectActiveSessions: boolean) => Promise<void>
}) {
  const [busy, setBusy] = useState(false)
  const [disconnectActive, setDisconnectActive] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await onConfirm(disconnectActive)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  const downstreamCount = impact.downstream_blocked_count ?? 0
  const activeSessions = impact.active_session_count ?? 0
  return (
    <Dialog
      title={t('admin.security.forbidPwConfirmTitle')}
      onClose={onClose}
      busy={busy}
      guard={busy}
      icon={<ShieldAlert size={18} />}
      tone="warn"
      className="admin-policy-dialog"
    >
      {impact.total_hosts === 0 ? (
        <p className="lead">{t('admin.security.forbidPwConfirmEmpty')}</p>
      ) : (
        <>
          <p className="lead">{t('admin.security.forbidPwConfirmLead', { n: impact.total_hosts })}</p>
          <ul className="admin-impact-list">
            {impact.by_user.map((u) => (
              <li key={u.user_id}>
                {t('admin.security.forbidPwUserRow', {
                  name: u.display_name && u.display_name !== u.username ? `${u.display_name} (${u.username})` : u.username,
                  n: u.count,
                })}
              </li>
            ))}
          </ul>
          {impact.jump_hosts.length > 0 && (
            <div className="admin-jump-warn" role="alert">
              <div className="admin-jump-warn-head">
                <TriangleAlert size={16} aria-hidden="true" />
                <span>{t('admin.security.forbidPwJumpTitle')}</span>
              </div>
              <ul className="admin-impact-list">
                {impact.jump_hosts.map((j) => (
                  <li key={j.host_id}>
                    {t('admin.security.forbidPwJumpRow', {
                      owner: j.owner_display_name || j.owner_username,
                      host: j.host_name,
                      n: j.dependent_count,
                      deps: formatList(j.dependent_names),
                    })}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {downstreamCount > 0 && (
            <p className="hint">{t('admin.security.forbidPwDownstream', { n: downstreamCount })}</p>
          )}
          {activeSessions > 0 && (
            <p className="hint">{t('admin.security.forbidPwActiveSessions', { n: activeSessions })}</p>
          )}
          <div className="alert-checks">
            <label>
              <input
                type="checkbox"
                checked={disconnectActive}
                disabled={busy}
                onChange={(e) => setDisconnectActive(e.target.checked)}
              />
              <span>
                {t('admin.security.forbidPwDisconnectActive')}
                <small>{t('admin.security.forbidPwDisconnectActiveHint')}</small>
              </span>
            </label>
          </div>
        </>
      )}
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          {t('common.cancel')}
        </button>
        <button type="button" className="btn btn-danger" onClick={() => void submit()} disabled={busy}>
          {t('admin.security.forbidPwConfirmBtn')}
        </button>
      </div>
    </Dialog>
  )
}

// Security policy rows embedded inside Admin System Settings -> Security & sign-in.
// Keeps calling the existing GET/PUT /api/admin/security-policy endpoints and
// preserves the saved-password impact confirmation dialog.
export function SecurityPolicyRows({
  onDialog,
  onOpenAccount,
  onPolicyChange,
  policy: managedPolicy,
  failed: managedFailed,
  onRetry: managedRetry,
}: {
  onDialog: (node: React.ReactNode) => void
  onOpenAccount?: () => void
  onPolicyChange?: (policy: AdminSecurityPolicy) => void
  policy?: AdminSecurityPolicy | null
  failed?: boolean
  onRetry?: () => void
}) {
  const { patchBoot } = useSession()
  const toast = useToast()
  const isManaged = managedRetry !== undefined
  const [localPolicy, setLocalPolicy] = useState<AdminSecurityPolicy | null>(null)
  const [localFailed, setLocalFailed] = useState(false)
  const [busy, setBusy] = useState(false)
  const mountedRef = useRef(true)

  const policy = isManaged ? (managedPolicy ?? null) : localPolicy
  const failed = isManaged ? Boolean(managedFailed) : localFailed

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      onDialog(null)
    }
  }, [onDialog])

  const policyRef = useRef<AdminSecurityPolicy | null>(null)
  policyRef.current = policy
  const onPolicyChangeRef = useRef(onPolicyChange)
  onPolicyChangeRef.current = onPolicyChange
  const ctlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    if (managedRetry) {
      managedRetry()
      return
    }
    setLocalFailed(false)
    ctlRef.current?.retryNow()
  }, [managedRetry])

  useEffect(() => {
    if (isManaged) return
    const ctl = createLoadRetryController<AdminSecurityPolicy>({
      load: (signal) => api<AdminSecurityPolicy>('GET', '/api/admin/security-policy', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => policyRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (p) => {
        if (!mountedRef.current) return
        if (!p || typeof p !== 'object') throw new Error('invalid security policy payload')
        policyRef.current = p
        setLocalPolicy(p)
        setLocalFailed(false)
        onPolicyChangeRef.current?.(p)
      },
      onError: () => {
        if (mountedRef.current) setLocalFailed(true)
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [isManaged])

  const commitPolicy = (next: AdminSecurityPolicy) => {
    policyRef.current = next
    if (mountedRef.current && !isManaged) {
      setLocalPolicy(next)
      setLocalFailed(false)
      ctlRef.current?.markLoaded()
    }
    onPolicyChangeRef.current?.(next)
  }

  const setRequireTotp = async (next: boolean) => {
    if (!policy || busy || policy.require_totp === next) return
    if (next && !policy.current_admin_can_require_totp) {
      toast(t('error.admin_totp_required'), true)
      return
    }
    setBusy(true)
    try {
      const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', { require_totp: next })
      commitPolicy(updated)
      patchBoot({ require_totp: updated.require_totp })
      if (mountedRef.current) toast(t('settings.saved'))
    } catch (e) {
      if (mountedRef.current) toast(errorText(e), true)
    } finally {
      if (mountedRef.current) setBusy(false)
    }
  }

  const toggleForbidPassword = async (next: boolean) => {
    if (!policy || busy || policy.forbid_saved_password === next) return
    if (!next) {
      setBusy(true)
      try {
        const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', { forbid_saved_password: false })
        commitPolicy(updated)
        patchBoot({ forbid_saved_password: false })
        if (mountedRef.current) toast(t('settings.saved'))
      } catch (e) {
        if (mountedRef.current) toast(errorText(e), true)
      } finally {
        if (mountedRef.current) setBusy(false)
      }
      return
    }
    setBusy(true)
    const fresh = await api<AdminSecurityPolicy>('GET', '/api/admin/security-policy').catch(() => null)
    if (!mountedRef.current) return
    setBusy(false)
    if (!fresh) {
      toast(t('common.loadFailed'), true)
      return
    }
    commitPolicy(fresh)
    const impact: SavedPasswordImpact = fresh.saved_password_impact ?? { total_hosts: 0, by_user: [], jump_hosts: [] }
    onDialog(
      <ForbidPasswordConfirmDialog
        impact={impact}
        onClose={() => onDialog(null)}
        onConfirm={async (disconnectActive) => {
          const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', {
            forbid_saved_password: true,
            disconnect_active_sessions: disconnectActive,
          })
          commitPolicy(updated)
          patchBoot({ forbid_saved_password: true })
          if (mountedRef.current) {
            const clearedN = updated.cleared?.hosts_cleared ?? 0
            const discN = updated.cleared?.disconnected_sessions ?? 0
            if (clearedN > 0 && discN > 0) {
              toast(t('admin.security.forbidPwClearedDisconnected', { n: clearedN, s: discN }))
            } else {
              toast(clearedN > 0 ? t('admin.security.forbidPwClearedDone', { n: clearedN }) : t('admin.security.forbidPwDone'))
            }
          }
        }}
      />,
    )
  }

  if (failed && policy === null) {
    return (
      <div className="admin-sys-item admin-sys-sec-state">
        <LoadError onRetry={() => void load()} />
      </div>
    )
  }
  if (!policy) {
    return (
      <div className="admin-sys-item admin-sys-sec-state">
        <p className="loading">{t('common.loading')}</p>
      </div>
    )
  }

  return (
    <>
      <Switch
        className="admin-sys-switch"
        itemId="security_require_totp"
        label={t('admin.security.requireTotp')}
        hint={t('admin.security.requireTotpDesc')}
        checked={policy.require_totp}
        disabled={busy || (!policy.require_totp && !policy.current_admin_can_require_totp)}
        onChange={(next) => void setRequireTotp(next)}
        footer={
          <>
            <span className="admin-sys-default-note">
              {policy.users_without_totp > 0
                ? t('admin.security.requireTotpUnsetCount', { n: policy.users_without_totp })
                : t('admin.security.requireTotpAllSet')}
            </span>
            {!policy.require_totp && !policy.current_admin_can_require_totp && (
              <span className="admin-security-warn" role="status">
                <span>{t('admin.security.requireTotpSelfNeed')}</span>{' '}
                <AppLink
                  className="link-btn admin-security-link"
                  href="/settings/account"
                  onClick={
                    onOpenAccount
                      ? (e) => {
                          if (!e.defaultPrevented && e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) {
                            e.preventDefault()
                            onOpenAccount()
                          }
                        }
                      : undefined
                  }
                >
                  {t('admin.security.requireTotpOpenSettings')}
                </AppLink>
              </span>
            )}
          </>
        }
      />
      <Switch
        className="admin-sys-switch"
        itemId="security_forbid_saved_password"
        label={t('admin.security.forbidPw')}
        hint={t('admin.security.forbidPwDesc')}
        checked={policy.forbid_saved_password}
        disabled={busy}
        onChange={(next) => void toggleForbidPassword(next)}
      />
    </>
  )
}

export function SecurityPolicyPanel({
  desk,
  onDialog,
  onPolicyChange,
}: {
  desk?: boolean
  onDialog: (node: React.ReactNode) => void
  onPolicyChange?: (policy: AdminSecurityPolicy) => void
}) {
  const { patchBoot } = useSession()
  const toast = useToast()
  const [policy, setPolicy] = useState<AdminSecurityPolicy | null>(null)
  const [failed, setFailed] = useState(false)
  const [busy, setBusy] = useState(false)

  const policyRef = useRef<AdminSecurityPolicy | null>(null)
  const ctlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    ctlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<AdminSecurityPolicy>({
      load: (signal) => api<AdminSecurityPolicy>('GET', '/api/admin/security-policy', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => policyRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (p) => {
        if (!p || typeof p !== 'object') throw new Error('invalid security policy payload')
        policyRef.current = p
        setPolicy(p)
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

  const setRequireTotp = async (next: boolean) => {
    if (!policy || busy || policy.require_totp === next) return
    if (next && !policy.current_admin_can_require_totp) {
      toast(t('error.admin_totp_required'), true)
      return
    }
    setBusy(true)
    try {
      const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', { require_totp: next })
      policyRef.current = updated
      setPolicy(updated)
      setFailed(false)
      ctlRef.current?.markLoaded()
      onPolicyChange?.(updated)
      patchBoot({ require_totp: updated.require_totp })
      toast(t('settings.saved'))
    } catch (e) {
      toast(errorText(e), true)
    } finally {
      setBusy(false)
    }
  }

  const toggleForbidPassword = async (next: boolean) => {
    if (!policy || busy || policy.forbid_saved_password === next) return
    if (!next) {
      setBusy(true)
      try {
        const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', { forbid_saved_password: false })
        policyRef.current = updated
        setPolicy(updated)
        setFailed(false)
        ctlRef.current?.markLoaded()
        onPolicyChange?.(updated)
        patchBoot({ forbid_saved_password: false })
        toast(t('settings.saved'))
      } catch (e) {
        toast(errorText(e), true)
      } finally {
        setBusy(false)
      }
      return
    }
    // Fetch fresh impact numbers right before opening the confirmation dialog.
    setBusy(true)
    const fresh = await api<AdminSecurityPolicy>('GET', '/api/admin/security-policy').catch(() => null)
    setBusy(false)
    if (!fresh) {
      toast(t('common.loadFailed'), true)
      return
    }
    policyRef.current = fresh
    setPolicy(fresh)
    const impact: SavedPasswordImpact = fresh.saved_password_impact ?? { total_hosts: 0, by_user: [], jump_hosts: [] }
    onDialog(
      <ForbidPasswordConfirmDialog
        impact={impact}
        onClose={() => onDialog(null)}
        onConfirm={async (disconnectActive) => {
          const updated = await api<AdminSecurityPolicy>('PUT', '/api/admin/security-policy', {
            forbid_saved_password: true,
            disconnect_active_sessions: disconnectActive,
          })
          policyRef.current = updated
          setPolicy(updated)
          setFailed(false)
          ctlRef.current?.markLoaded()
          onPolicyChange?.(updated)
          patchBoot({ forbid_saved_password: true })
          const clearedN = updated.cleared?.hosts_cleared ?? 0
          const discN = updated.cleared?.disconnected_sessions ?? 0
          if (clearedN > 0 && discN > 0) {
            toast(t('admin.security.forbidPwClearedDisconnected', { n: clearedN, s: discN }))
          } else {
            toast(clearedN > 0 ? t('admin.security.forbidPwClearedDone', { n: clearedN }) : t('admin.security.forbidPwDone'))
          }
        }}
      />,
    )
  }

  return (
    <section className={desk ? 'admin-desk-section admin-security-section' : 'section admin-section admin-security-section'} aria-labelledby="admin-security-title">
      <div className="admin-section-head">
        <Lock size={16} aria-hidden="true" />
        <h2 id="admin-security-title">{t('admin.security.title')}</h2>
      </div>
      {failed && !policy ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={() => void load()} />
        </div>
      ) : !policy ? (
        <p className={desk ? 'loading admin-desk-body' : 'loading'}>{t('common.loading')}</p>
      ) : (
        <div className={desk ? 'admin-security-list is-desk' : 'admin-security-list'}>
          <div className="admin-security-item">
            <div className="admin-security-text">
              <h3 id="sec-req-totp">{t('admin.security.requireTotp')}</h3>
              <p className="admin-security-desc">{t('admin.security.requireTotpDesc')}</p>
              <p className="admin-security-meta">
                {policy.users_without_totp > 0
                  ? t('admin.security.requireTotpUnsetCount', { n: policy.users_without_totp })
                  : t('admin.security.requireTotpAllSet')}
              </p>
              {!policy.require_totp && !policy.current_admin_can_require_totp && (
                <p className="admin-security-warn" role="status">
                  <span>{t('admin.security.requireTotpSelfNeed')}</span>{' '}
                  <AppLink
                    className="link-btn admin-security-link"
                    href="/settings/account"
                    onClick={(e) => {
                      if (isPlainPrimaryClick(e) && isDesktopSettings()) {
                        e.preventDefault()
                        openSettingsModal('account')
                      }
                    }}
                  >
                    {t('admin.security.requireTotpOpenSettings')}
                  </AppLink>
                </p>
              )}
            </div>
            <div className="seg admin-security-seg" role="group" aria-labelledby="sec-req-totp">
              <button
                type="button"
                aria-pressed={policy.require_totp}
                disabled={busy || (!policy.require_totp && !policy.current_admin_can_require_totp)}
                onClick={() => void setRequireTotp(true)}
              >
                {t('admin.security.turnOn')}
              </button>
              <button
                type="button"
                aria-pressed={!policy.require_totp}
                disabled={busy}
                onClick={() => void setRequireTotp(false)}
              >
                {t('admin.security.turnOff')}
              </button>
            </div>
          </div>

          <div className="admin-security-item">
            <div className="admin-security-text">
              <h3 id="sec-forbid-pw">{t('admin.security.forbidPw')}</h3>
              <p className="admin-security-desc">{t('admin.security.forbidPwDesc')}</p>
            </div>
            <div className="seg admin-security-seg" role="group" aria-labelledby="sec-forbid-pw">
              <button
                type="button"
                aria-pressed={policy.forbid_saved_password}
                disabled={busy}
                onClick={() => void toggleForbidPassword(true)}
              >
                {t('admin.security.turnOn')}
              </button>
              <button
                type="button"
                aria-pressed={!policy.forbid_saved_password}
                disabled={busy}
                onClick={() => void toggleForbidPassword(false)}
              >
                {t('admin.security.turnOff')}
              </button>
            </div>
          </div>

          <div className="admin-security-item admin-security-readonly">
            <div className="admin-security-text">
              <h3>{t('admin.security.timeoutsTitle')}</h3>
              <p className="admin-security-desc">
                {policy.login_idle_timeout_locked && policy.login_max_age_locked
                  ? t('admin.security.timeoutsLocked')
                  : policy.login_idle_timeout_locked || policy.login_max_age_locked
                    ? t('admin.security.timeoutsPartialLocked')
                    : t('admin.security.timeoutsManaged')}
              </p>
              {!(policy.login_idle_timeout_locked && policy.login_max_age_locked) && (
                <p className="admin-security-meta">
                  <AppLink
                    className="link-btn admin-security-link"
                    href="/admin/settings"
                    onClick={(e) => {
                      if (isPlainPrimaryClick(e) && isDesktopSettings()) {
                        e.preventDefault()
                        openSettingsModal('sysconf', 'security')
                      }
                    }}
                  >
                    {t('admin.security.timeoutsOpenSettings')}
                  </AppLink>
                </p>
              )}
            </div>
            <dl className="admin-security-kv">
              <div>
                <dt>{t('admin.security.idleTimeout')}</dt>
                <dd className="tnum">{formatPolicyDuration(policy.login_idle_timeout_seconds)}</dd>
              </div>
              <div>
                <dt>{t('admin.security.maxAge')}</dt>
                <dd className="tnum">{formatPolicyDuration(policy.login_max_age_seconds)}</dd>
              </div>
            </dl>
          </div>
        </div>
      )}
    </section>
  )
}

// E. User detail drawer (desktop / tablet landscape right-side aside).

function isPendingSSOUser(u: Pick<AdminUser, 'disabled' | 'has_password' | 'last_seen_at' | 'sso'>): boolean {
  return u.disabled && !u.has_password && !u.last_seen_at && !!u.sso?.length && u.sso.every((i) => !i.last_login_at)
}

function userStatusText(u: Pick<AdminUser, 'disabled' | 'has_password' | 'last_seen_at' | 'sso'>): string {
  if (!u.disabled) return t('admin.detail.statusEnabled')
  return t(isPendingSSOUser(u) ? 'admin.detail.statusPending' : 'admin.detail.statusDisabled')
}

export function UserDetailAside({
  user,
  onClose,
  onEndSession,
  onDelete,
  canDelete,
  refreshKey,
}: {
  user: AdminUser
  onClose: () => void
  onEndSession: (s: AdminSession) => void
  onDelete?: (detail: AdminUserDetail | null) => void
  canDelete?: boolean
  refreshKey: number
}) {
  const { boot } = useSession()
  const [detail, setDetail] = useState<AdminUserDetail | null>(null)
  const detailRef = useRef<AdminUserDetail | null>(null)
  const [failed, setFailed] = useState(false)
  const ctlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    ctlRef.current?.retryNow()
  }, [])
  const prevRefreshKeyRef = useRef(refreshKey)

  useEffect(() => {
    detailRef.current = null
    setDetail(null)
    setFailed(false)
    prevRefreshKeyRef.current = refreshKey
    const ctl = createLoadRetryController<AdminUserDetail>({
      load: (signal) => api<AdminUserDetail>('GET', '/api/admin/users/' + user.id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => detailRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (d) => {
        if (!d || typeof d !== 'object' || typeof d.id !== 'number') throw new Error('invalid user detail payload')
        detailRef.current = d
        setDetail(d)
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
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [user.id])

  useEffect(() => {
    if (prevRefreshKeyRef.current === refreshKey) return
    prevRefreshKeyRef.current = refreshKey
    setFailed(false)
    ctlRef.current?.reload()
  }, [refreshKey])

  const hostsMap = sessionHosts(detail?.recent_audit ?? [])
  const displayName = detail?.display_name || user.display_name || user.username
  const d = detail

  return (
    <aside className="desk-aside admin-user-aside" aria-label={displayName}>
      <div className="desk-aside-head">
        <h2>{displayName}</h2>
        <AppLink
          className="icon-btn"
          href={`/admin/users/${user.id}`}
          aria-label={t('admin.detail.openFull')}
          title={t('admin.detail.openFull')}
        >
          <ExternalLink size={15} />
        </AppLink>
        <button type="button" className="icon-btn" onClick={onClose} aria-label={t('common.close')} title={t('common.close')}>
          <X size={16} />
        </button>
      </div>
      <div className="desk-aside-who">
        <Avatar id={user.id} at={user.avatar_at} name={displayName} className="desk-avatar is-large" />
        <div className="desk-aside-who-t">
          <span className="desk-mono">{user.username}</span>
          <span className="desk-dim">
            {user.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}
            {' · '}
            {user.disabled ? <span className="state-danger">{userStatusText(user)}</span> : t('admin.detail.statusEnabled')}
          </span>
        </div>
      </div>

      {failed && detail !== null && (
        <div className="admin-aside-pad">
          <LoadError onRetry={load} />
        </div>
      )}
      {failed && detail === null ? (
        <div className="admin-aside-pad">
          <LoadError onRetry={load} />
        </div>
      ) : !d ? (
        <p className="loading admin-aside-pad">{t('common.loading')}</p>
      ) : (
        <>
          <dl className="desk-aside-list">
            <div>
              <dt>{t('admin.detail.loginMethods')}</dt>
              <dd>{userAuthMethodsText(d, boot?.local_login)}</dd>
            </div>
            {!!d.sso?.length && (
              <div>
                <dt>{t('admin.aside.sso')}</dt>
                <dd>
                  <ul className="desk-aside-links">
                    {d.sso.map((x) => (
                      <li key={x.subject}>{[x.name, x.email || x.username_hint].filter(Boolean).join(' · ') || x.subject}</li>
                    ))}
                  </ul>
                </dd>
              </div>
            )}
            <div>
              <dt>{t('admin.detail.twoStep')}</dt>
              <dd>{d.totp ? t('admin.detail.twoStepOn') : t('admin.detail.twoStepOff')}</dd>
            </div>
            <div>
              <dt>{t('admin.detail.lastLogin')}</dt>
              <dd>
                {d.last_login_at ? (
                  <>
                    <span className="tnum">{formatDateTime(d.last_login_at * 1000)}</span>
                    {d.last_login_ip ? <span className="admin-aside-ip mono">{d.last_login_ip}</span> : null}
                  </>
                ) : (
                  t('admin.detail.lastLoginNever')
                )}
              </dd>
            </div>
            <div>
              <dt>{t('admin.detail.hosts')}</dt>
              <dd className="tnum">{t('admin.detail.hostsCount', { n: d.host_count })}</dd>
            </div>
            <div>
              <dt>{t('admin.col.created')}</dt>
              <dd className="tnum">{formatDateTime(d.created_at * 1000)}</dd>
            </div>
          </dl>

          <div className="admin-aside-block">
            <div className="admin-aside-subhead">
              <h3>{t('admin.detail.onlineSessions')}</h3>
              <span className="desk-n">{d.sessions.length}</span>
            </div>
            {d.sessions.length === 0 ? (
              <p className="hint">{t('admin.detail.noSessions')}</p>
            ) : (
              <ul className="admin-aside-cards">
                {d.sessions.map((s) => (
                  <li className="admin-card" key={s.id}>
                    <div className="admin-card-top">
                      <span className="admin-card-title">{s.host_name}</span>
                      <span className="admin-badge">
                        <span className="admin-sess-mode">
                          {sessionMuxKind(s) && <MuxIcon kind={sessionMuxKind(s)!} size={13} />}
                          <span>
                            {s.state === 'reconnecting'
                              ? `${adminSessionModeText(s)} · ${t('admin.sessions.state.reconnecting')}`
                              : adminSessionModeText(s)}
                          </span>
                        </span>
                      </span>
                    </div>
                    <dl className="admin-card-meta">
                      <div>
                        <dt>{t('admin.sessions.col.started')}</dt>
                        <dd className="tnum">{whenText(s.created_at)}</dd>
                      </div>
                      <div>
                        <dt>{t('admin.sessions.col.activity')}</dt>
                        <dd className="tnum">{whenText(s.last_activity_at)}</dd>
                      </div>
                    </dl>
                    <div className="admin-card-actions">
                      <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onEndSession(s)}>
                        {t('admin.sessions.end')}
                      </button>
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div className="admin-aside-block">
            <div className="admin-aside-subhead">
              <h3>{t('admin.detail.recentAudit')}</h3>
              <AppLink className="link-btn" href={`/admin/audit?user=${d.id}`}>
                {t('admin.detail.viewAllAudit')}
              </AppLink>
            </div>
            {d.recent_audit.length === 0 ? (
              <p className="hint">{t('admin.detail.noAudit')}</p>
            ) : (
              <ul className="admin-aside-audit">
                {d.recent_audit.map((e) => {
                  const target = auditTarget(e.target, hostsMap)
                  const det = auditDetail(e.detail)
                  return (
                    <li key={e.id} className="admin-aside-audit-item">
                      <div className="admin-aside-audit-top">
                        <span className="admin-aside-audit-act">{formatUserAuditAction(e.action)}</span>
                        <span className="tnum desk-dim" title={formatDateTime(e.ts * 1000)}>
                          {whenText(e.ts)}
                        </span>
                      </div>
                      {(target || e.ip || det.length > 0) && (
                        <div className="admin-aside-audit-sub">
                          {[target, det.join(' · '), e.ip].filter(Boolean).join(' · ')}
                        </div>
                      )}
                    </li>
                  )
                })}
              </ul>
            )}
          </div>

          {canDelete && onDelete && (
            <div className="admin-aside-block">
              <button type="button" className="btn btn-danger-ghost btn-block" onClick={() => onDelete(d)}>
                <Trash2 size={15} />
                {t('admin.delete')}
              </button>
            </div>
          )}
        </>
      )}
    </aside>
  )
}

// E. User detail standalone / full-screen page (/admin/users/:id).
// Used directly on phone (390px) & tablet portrait (820px), and reachable
// from desktop/tablet landscape via the aside's "Full page" button.

export function AdminUserDetailPage({ id }: { id: number }) {
  const { me, boot } = useSession()
  const toast = useToast()
  const [detail, setDetail] = useState<AdminUserDetail | null>(null)
  const detailRef = useRef<AdminUserDetail | null>(null)
  const [notFound, setNotFound] = useState(false)
  const [failed, setFailed] = useState(false)
  const [dialog, setDialog] = useState<React.ReactNode>(null)
  const ctlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    setNotFound(false)
    ctlRef.current?.retryNow()
  }, [])
  const reload = useCallback(() => {
    setFailed(false)
    setNotFound(false)
    ctlRef.current?.reload()
  }, [])

  useEffect(() => {
    detailRef.current = null
    setDetail(null)
    setFailed(false)
    setNotFound(false)
    const ctl = createLoadRetryController<AdminUserDetail>({
      load: (signal) => api<AdminUserDetail>('GET', '/api/admin/users/' + id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => detailRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (d) => {
        if (!d || typeof d !== 'object' || typeof d.id !== 'number') throw new Error('invalid user detail payload')
        detailRef.current = d
        setDetail(d)
        setFailed(false)
        setNotFound(false)
      },
      onError: ({ error: err }) => {
        if (err && typeof err === 'object' && 'status' in err && (err as { status: number }).status === 404) {
          setNotFound(true)
        } else {
          setFailed(true)
        }
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [id])

  const confirmEndSession = (s: AdminSession) => {
    const copy = adminEndSessionCopy(s)
    setDialog(
      <Confirm
        title={copy.title}
        body={copy.body}
        confirm={copy.confirmLabel}
        danger
        onClose={() => setDialog(null)}
        onConfirm={async () => {
          const res = await api<{ ok?: boolean; status?: string; persistence?: string }>('POST', '/api/admin/sessions/' + encodeURIComponent(s.id) + '/end')
          toast(t(adminEndSessionToastKey(res?.status, res?.persistence ?? s.persistence)))
          reload()
        }}
      />,
    )
  }

  const openDelete = () => {
    if (!detail) return
    setDialog(
      <DeleteUserDialog
        user={detail}
        initialDetail={detail}
        onClose={() => setDialog(null)}
        onDeleted={() => navigate('/admin/users', true)}
      />,
    )
  }

  const hostsMap = sessionHosts(detail?.recent_audit ?? [])
  const canDelete = !!(detail && detail.disabled && detail.id !== me?.id)

  return (
    <main className="page admin-detail-page">
      <div className="page-head">
        <BackButton href="/admin/users" label={t('admin.detail.back')} title={t('admin.detail.back')} />
        <h1>{detail ? detail.display_name || detail.username : t('admin.detail.title')}</h1>
        {canDelete && (
          <button type="button" className="btn btn-danger-ghost" onClick={openDelete}>
            <Trash2 size={16} />
            {t('admin.delete')}
          </button>
        )}
      </div>

      {failed && detail !== null && !notFound && <LoadError onRetry={load} />}
      {notFound ? (
        <p className="hint">{t('admin.detail.notFound')}</p>
      ) : failed && detail === null ? (
        <LoadError onRetry={load} />
      ) : !detail ? (
        <p className="loading">{t('common.loading')}</p>
      ) : (
        <>
          <section className="admin-detail-summary" aria-label={t('admin.detail.title')}>
            <div className="admin-detail-who">
              <Avatar id={detail.id} at={detail.avatar_at} name={detail.display_name || detail.username} className="desk-avatar is-large" />
              <div className="admin-detail-who-text">
                <div className="admin-detail-name">
                  <span>{detail.display_name || detail.username}</span>
                  {detail.id === me?.id && <span className="you">{t('admin.you')}</span>}
                </div>
                <div className="admin-detail-sub">
                  <span className="mono">{detail.username}</span>
                  {' · '}
                  <span>{detail.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}</span>
                  {' · '}
                  <span className={detail.disabled ? 'state-danger' : undefined}>
                    {userStatusText(detail)}
                  </span>
                </div>
              </div>
            </div>

            <dl className="admin-detail-grid">
              <div>
                <dt>{t('admin.detail.status')}</dt>
                <dd className={detail.disabled ? 'state-danger' : undefined}>
                  {userStatusText(detail)}
                </dd>
              </div>
              <div>
                <dt>{t('admin.detail.loginMethods')}</dt>
                <dd>{userAuthMethodsText(detail, boot?.local_login)}</dd>
              </div>
              <div>
                <dt>{t('admin.detail.twoStep')}</dt>
                <dd>{detail.totp ? t('admin.detail.twoStepOn') : t('admin.detail.twoStepOff')}</dd>
              </div>
              <div>
                <dt>{t('admin.detail.hosts')}</dt>
                <dd className="tnum">{t('admin.detail.hostsCount', { n: detail.host_count })}</dd>
              </div>
              <div>
                <dt>{t('admin.detail.lastLogin')}</dt>
                <dd className="tnum">
                  {detail.last_login_at ? formatDateTime(detail.last_login_at * 1000) : t('admin.detail.lastLoginNever')}
                </dd>
              </div>
              <div>
                <dt>{t('admin.detail.lastLoginIP')}</dt>
                <dd className="mono">{detail.last_login_ip || '—'}</dd>
              </div>
              <div>
                <dt>{t('admin.col.created')}</dt>
                <dd className="tnum">{formatDateTime(detail.created_at * 1000)}</dd>
              </div>
              {!!detail.sso?.length && (
                <div>
                  <dt>{t('admin.aside.sso')}</dt>
                  <dd>{detail.sso.map((x) => [x.name, x.email || x.username_hint].filter(Boolean).join(' · ') || x.subject).join('; ')}</dd>
                </div>
              )}
            </dl>
          </section>

          <section className="section admin-section" aria-labelledby="detail-sessions-title">
            <div className="admin-section-head">
              <h2 id="detail-sessions-title">{t('admin.detail.onlineSessions')}</h2>
              <span className="desk-n">{detail.sessions.length}</span>
            </div>
            {detail.sessions.length === 0 ? (
              <p className="hint">{t('admin.detail.noSessions')}</p>
            ) : (
              <>
                <table className="admin-table admin-detail-sessions-table" aria-label={t('admin.detail.onlineSessions')}>
                  <thead>
                    <tr>
                      <th className="admin-col-host">{t('admin.sessions.col.host')}</th>
                      <th className="admin-col-mode">{t('admin.sessions.col.mode')}</th>
                      <th className="admin-col-when">{t('admin.sessions.col.started')}</th>
                      <th className="admin-col-when">{t('admin.sessions.col.activity')}</th>
                      <th className="admin-col-action">{t('admin.sessions.col.action')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {detail.sessions.map((s) => (
                      <tr key={s.id}>
                        <td title={s.host_name}>{s.host_name}</td>
                        <td className="desk-dim" title={adminSessionModeText(s)}>
                          <span className="admin-sess-mode">
                            {sessionMuxKind(s) && <MuxIcon kind={sessionMuxKind(s)!} size={13} />}
                            <span>{adminSessionModeText(s)}</span>
                          </span>
                          {s.state === 'reconnecting' && (
                            <>
                              {' '}
                              <span className="admin-badge">{t('admin.sessions.state.reconnecting')}</span>
                            </>
                          )}
                        </td>
                        <td className="tnum desk-dim" title={formatDateTime(s.created_at * 1000)}>{whenText(s.created_at)}</td>
                        <td className="tnum desk-dim" title={formatDateTime(s.last_activity_at * 1000)}>{whenText(s.last_activity_at)}</td>
                        <td className="admin-col-action">
                          <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => confirmEndSession(s)}>
                            {t('admin.sessions.end')}
                          </button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
                <ul className="admin-cards" aria-label={t('admin.detail.onlineSessions')}>
                  {detail.sessions.map((s) => (
                    <li className="admin-card" key={s.id}>
                      <div className="admin-card-top">
                        <span className="admin-card-title">{s.host_name}</span>
                        <span className="admin-badge">
                          <span className="admin-sess-mode">
                            {sessionMuxKind(s) && <MuxIcon kind={sessionMuxKind(s)!} size={13} />}
                            <span>
                              {s.state === 'reconnecting'
                                ? `${adminSessionModeText(s)} · ${t('admin.sessions.state.reconnecting')}`
                                : adminSessionModeText(s)}
                            </span>
                          </span>
                        </span>
                      </div>
                      <dl className="admin-card-meta">
                        <div>
                          <dt>{t('admin.sessions.col.started')}</dt>
                          <dd className="tnum">{whenText(s.created_at)}</dd>
                        </div>
                        <div>
                          <dt>{t('admin.sessions.col.activity')}</dt>
                          <dd className="tnum">{whenText(s.last_activity_at)}</dd>
                        </div>
                      </dl>
                      <div className="admin-card-actions">
                        <button type="button" className="btn btn-danger-ghost" onClick={() => confirmEndSession(s)}>
                          {t('admin.sessions.end')}
                        </button>
                      </div>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </section>

          <section className="section admin-section" aria-labelledby="detail-audit-title">
            <div className="admin-section-head">
              <h2 id="detail-audit-title">{t('admin.detail.recentAudit')}</h2>
              <div className="spacer" />
              <AppLink className="btn" href={`/admin/audit?user=${detail.id}`}>
                {t('admin.detail.viewAllAudit')}
              </AppLink>
            </div>
            {detail.recent_audit.length === 0 ? (
              <p className="hint">{t('admin.detail.noAudit')}</p>
            ) : (
              <>
                <table className="admin-table admin-detail-audit-table" aria-label={t('admin.detail.recentAudit')}>
                  <thead>
                    <tr>
                      <th className="admin-col-when">{t('audit.time')}</th>
                      <th className="admin-col-act">{t('audit.action')}</th>
                      <th className="admin-col-target">{t('audit.target')}</th>
                      <th className="admin-col-ip">{t('audit.ip')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {detail.recent_audit.map((e) => {
                      const target = auditTarget(e.target, hostsMap)
                      const det = auditDetail(e.detail)
                      return (
                        <tr key={e.id}>
                          <td className="tnum desk-dim" title={formatDateTime(e.ts * 1000)}>{shortDateTime(e.ts)}</td>
                          <td title={`${formatUserAuditAction(e.action)} (${e.action})`}>{formatUserAuditAction(e.action)}</td>
                          <td title={[e.target, ...auditDetail(e.detail, true)].filter(Boolean).join('\n')}>
                            {[target, det.join(' · ')].filter(Boolean).join(' · ') || '—'}
                          </td>
                          <td className="mono desk-dim" title={e.ip}>{e.ip || '—'}</td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
                <ul className="admin-cards" aria-label={t('admin.detail.recentAudit')}>
                  {detail.recent_audit.map((e) => {
                    const target = auditTarget(e.target, hostsMap)
                    const det = auditDetail(e.detail)
                    return (
                      <li className="admin-card" key={e.id}>
                        <div className="admin-card-top">
                          <span className="admin-card-title">{formatUserAuditAction(e.action)}</span>
                          <span className="tnum desk-dim">{shortDateTime(e.ts)}</span>
                        </div>
                        <dl className="admin-card-meta">
                          {target && (
                            <div>
                              <dt>{t('audit.target')}</dt>
                              <dd>{target}</dd>
                            </div>
                          )}
                          {e.ip && (
                            <div>
                              <dt>{t('audit.ip')}</dt>
                              <dd className="mono">{e.ip}</dd>
                            </div>
                          )}
                          {det.length > 0 && (
                            <div className="admin-card-span">
                              <dt>{t('audit.detail')}</dt>
                              <dd>{det.join(' · ')}</dd>
                            </div>
                          )}
                        </dl>
                      </li>
                    )
                  })}
                </ul>
              </>
            )}
          </section>
        </>
      )}
      {dialog}
    </main>
  )
}
