import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { ChevronRight, Download, KeyRound, KeySquare, LogOut, MoreHorizontal, Plus, RotateCw, ScrollText, Search, Send, Shield, Smartphone, Trash2, Unlink, UserCheck, UserPlus, UserX, X } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, unauthorized, type AdminInvite, type AdminPersonalAccessToken, type AdminReplyRefusalsResponse, type AdminScreenFallbacksResponse, type AdminSession, type AdminUser, type AdminUserDetail, type AuditEntry, type ReplyRefusalRecord, type ScreenFallbackDetail, type ScreenFallbackSummary } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { filterAdminTokens, tokenScopeLabelKey, tokenStatusLabelKey } from './tokensLogic'
import { getAdminCorraldPolicy, type CorraldAdminPolicy } from '../corraldApi'
import { formatDateTime, formatParen, hasKey, joinLabel, t } from '../i18n'
import { AdminBack, useSession } from '../app'
import { resetPrefsSession } from '../prefs'
import { navigate, onNavigate } from '../router'
import { onOpenRequest } from '../notifyopen'
import { beginActiveDownload, saveFile } from '../saveFile'
import { clearUserStorage, local, setStorageUser } from '../storage'
import { adminEndSessionCopy, adminSessionModeText, auditAction, auditDetail, auditExportFilename, auditRawText, auditTarget, auditUserLabel, byDay, clockText, dateRangeBounds, inviteCountBadgeText, INVITES_PAGE_SIZE, isDisplayNameTooLong, sessionHosts, shortDateTime, sliceInvites, sliceUsers, USERS_PAGE_SIZE, userPasswordAllowed, userSignInSummary, whenText } from './pageText'
import { Confirm, CopyButton, Dialog, EmptyState, Field, LoadError, Menu, useMedia, useToast } from '../components/ui'
import { deskRowKey, useDeskPages } from '../workbench'
import { Avatar } from '../components/Avatar'
import { AppLink } from '../components/AppLink'
import { isPlainPrimaryClick } from '../linkPolicy'
import { isDesktopSettings, openSettingsModal } from './settingsModal'
import { AdminUserDetailPage, DeleteUserDialog, UserDetailAside } from './AdminPhase2'
import { AdminSystemSettingsPage, SYSCONF_SAVED_EVENT } from './AdminSystemSettings'
import { adminEndSessionToastKey } from '../terminal/endSessionPolicy'
import { MuxIcon } from '../terminal/muxIcons'
import { sessionMuxKind } from '../terminal/sessionName'
import { setScopedLocationTitle } from '../terminal/agents'

export { AdminUserDetailPage, AdminSystemSettingsPage }

function isPendingSSO(u: Pick<AdminUser, 'disabled' | 'has_password' | 'last_seen_at' | 'sso'>): boolean {
  return u.disabled && !u.has_password && !u.last_seen_at && !!u.sso?.length && u.sso.every((i) => !i.last_login_at)
}

type UserFilter = 'all' | 'admin' | 'disabled' | 'no2fa'
const USER_FILTERS: UserFilter[] = ['all', 'admin', 'disabled', 'no2fa']
const USER_SEARCH_FROM = 8 // (users: more than this, and the search shows)
type AdminUsersTab = 'users' | 'sessions' | 'invites' | 'tokens'

const DISMISS_CORRALD_NOTICE_KEY = 'corral.admin.dismissCorraldNotice'
const DISMISS_SECURITY_NOTICE_KEY = 'corral.admin.dismissSecurityNotice'

function readNoticeDismissed(key: string): boolean {
  return local.get(key) === '1'
}

function writeNoticeDismissed(key: string): void {
  local.set(key, '1')
}

function initialAdminUsersTab(): AdminUsersTab {
  try {
    const raw = new URLSearchParams(location.search).get('tab')
    if (raw === 'sessions' || raw === 'invites' || raw === 'tokens' || raw === 'users') return raw
  } catch {
    // ignore
  }
  return 'users'
}

function CorraldPolicyStatus({ compact }: { compact?: boolean }) {
  const [policy, setPolicy] = useState<CorraldAdminPolicy | null>(null)
  const [dismissed, setDismissed] = useState(() => readNoticeDismissed(DISMISS_CORRALD_NOTICE_KEY))

  useEffect(() => {
    if (dismissed) return
    let ctl: AbortController | null = null
    const fetchPolicy = () => {
      ctl?.abort()
      ctl = new AbortController()
      getAdminCorraldPolicy(ctl.signal)
        .then((p) => setPolicy(p))
        .catch(() => {})
    }
    fetchPolicy()
    const onSaved = () => fetchPolicy()
    window.addEventListener(SYSCONF_SAVED_EVENT, onSaved)
    return () => {
      window.removeEventListener(SYSCONF_SAVED_EVENT, onSaved)
      ctl?.abort()
    }
  }, [dismissed])

  if (dismissed || !policy) return null

  const stateText = policy.allowed
    ? t('admin.sysSettings.status.corraldEnabled')
    : t('admin.sysSettings.status.corraldDisabled')

  return (
    <section
      className={'admin-policy admin-policy-readonly' + (compact ? ' is-desk' : '')}
      aria-labelledby="admin-corrald-policy-title"
    >
      <div className="admin-policy-main">
        <div className="admin-policy-text">
          <div className="admin-policy-head-line">
            <h2 id="admin-corrald-policy-title">{t('admin.corrald.title')}</h2>
            <span className="admin-sys-badge">{stateText}</span>
            {policy.locked_by_env && (
              <span className="admin-sys-badge is-locked" title={t('admin.sysSettings.lockedByEnvShort')}>
                {t('admin.sysSettings.lockedBadge')}
              </span>
            )}
          </div>
          <p className="admin-policy-sub">
            {policy.locked_by_env ? t('admin.corrald.envLocked') : t('admin.corrald.readonlyHint')}
          </p>
        </div>
        <div className="admin-policy-actions">
          <AppLink
            className="btn admin-policy-jump"
            href="/admin/settings#features"
            onClick={(e) => {
              if (isPlainPrimaryClick(e) && isDesktopSettings()) {
                e.preventDefault()
                openSettingsModal('sysconf', 'features')
              }
            }}
          >
            <span>{t('admin.corrald.openSettings')}</span>
            <ChevronRight size={15} aria-hidden="true" />
          </AppLink>
          <button
            type="button"
            className="icon-btn admin-notice-close"
            aria-label={t('admin.notice.dismiss')}
            title={t('admin.notice.dismiss')}
            onClick={() => {
              writeNoticeDismissed(DISMISS_CORRALD_NOTICE_KEY)
              setDismissed(true)
            }}
          >
            <X size={15} aria-hidden="true" />
          </button>
        </div>
      </div>
    </section>
  )
}

function SecurityPolicyMovedLink({ desk }: { desk?: boolean }) {
  const [dismissed, setDismissed] = useState(() => readNoticeDismissed(DISMISS_SECURITY_NOTICE_KEY))
  if (dismissed) return null
  return (
    <section
      className={desk ? 'admin-desk-section admin-policy-moved-sec' : 'section admin-section admin-policy-moved-sec'}
      aria-label={t('admin.security.title')}
    >
      <div className="admin-policy-moved-row">
        <AppLink
          className="admin-policy-moved-link"
          href="/admin/settings#security"
          onClick={(e) => {
            if (isPlainPrimaryClick(e) && isDesktopSettings()) {
              e.preventDefault()
              openSettingsModal('sysconf', 'security')
            }
          }}
        >
          <Shield size={16} aria-hidden="true" />
          <span className="admin-policy-moved-text">{t('admin.security.movedNotice')}</span>
          <ChevronRight size={15} className="chev" aria-hidden="true" />
        </AppLink>
        <button
          type="button"
          className="icon-btn admin-notice-close"
          aria-label={t('admin.notice.dismiss')}
          title={t('admin.notice.dismiss')}
          onClick={() => {
            writeNoticeDismissed(DISMISS_SECURITY_NOTICE_KEY)
            setDismissed(true)
          }}
        >
          <X size={15} aria-hidden="true" />
        </button>
      </div>
    </section>
  )
}

export function AdminUsersPage() {
  const { me, boot, setMe } = useSession()
  const toast = useToast()
  const narrowHead = useMedia('(max-width: 599.98px)')
  const [users, setUsers] = useState<AdminUser[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [sessions, setSessions] = useState<AdminSession[] | null>(null)
  const [sessionsFailed, setSessionsFailed] = useState(false)
  const [invites, setInvites] = useState<AdminInvite[] | null>(null)
  const [invitesFailed, setInvitesFailed] = useState(false)
  const [invitesShowAll, setInvitesShowAll] = useState(false)
  const [invitesVisible, setInvitesVisible] = useState(INVITES_PAGE_SIZE)
  const [unusedInviteCount, setUnusedInviteCount] = useState<number | null>(null)
  const invitesGen = useRef(0)
  const [adminTokens, setAdminTokens] = useState<AdminPersonalAccessToken[] | null>(null)
  const [tokensFailed, setTokensFailed] = useState(false)
  const [tokensShowAll, setTokensShowAll] = useState(false)
  const [dialog, setDialog] = useState<React.ReactNode>(null)
  const [detailRefreshKey, setDetailRefreshKey] = useState(0)
  const bumpDetail = () => setDetailRefreshKey((n) => n + 1)
  const usersRef = useRef<AdminUser[] | null>(null)
  const sessionsRef = useRef<AdminSession[] | null>(null)
  const invitesRef = useRef<AdminInvite[] | null>(null)
  const invitesShowAllRef = useRef(false)
  const adminTokensRef = useRef<AdminPersonalAccessToken[] | null>(null)
  const usersCtlRef = useRef<LoadRetryController | null>(null)
  const sessionsCtlRef = useRef<LoadRetryController | null>(null)
  const invitesCtlRef = useRef<LoadRetryController | null>(null)
  const tokensCtlRef = useRef<LoadRetryController | null>(null)

  const load = () => {
    setFailed(false)
    usersCtlRef.current?.reload()
  }
  const retryUsers = () => {
    setFailed(false)
    usersCtlRef.current?.retryNow()
  }
  const loadSessions = () => {
    setSessionsFailed(false)
    sessionsCtlRef.current?.reload()
  }
  const loadInvites = (all = invitesShowAllRef.current) => {
    invitesShowAllRef.current = all
    setInvitesFailed(false)
    invitesCtlRef.current?.reload()
  }
  const toggleInvitesShowAll = () => {
    const next = !invitesShowAll
    invitesShowAllRef.current = next
    invitesRef.current = null
    setInvitesShowAll(next)
    setInvitesVisible(INVITES_PAGE_SIZE)
    setInvites(null)
    setInvitesFailed(false)
    loadInvites(next)
  }
  const loadTokens = () => {
    setTokensFailed(false)
    tokensCtlRef.current?.reload()
  }
  const confirmRevokeToken = (tok: AdminPersonalAccessToken) =>
    setDialog(
      <Confirm
        title={t('admin.tokens.revokeTitle')}
        body={t('admin.tokens.revokeBody', {
          user: tok.user_display_name || tok.username,
          name: tok.name,
        })}
        confirm={t('tokens.revoke')}
        danger
        onClose={() => setDialog(null)}
        onConfirm={async () => {
          await api('POST', '/api/admin/tokens/' + tok.id + '/revoke')
          toast(t('admin.tokens.revokeDone'))
          loadTokens()
        }}
      />,
    )
  useEffect(() => {
    const usersCtl = createLoadRetryController<AdminUser[]>({
      load: (signal) => api<AdminUser[]>('GET', '/api/admin/users', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => usersRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (u) => {
        if (!Array.isArray(u)) throw new Error('invalid users payload')
        usersRef.current = u
        setUsers(u)
        setFailed(false)
        bumpDetail()
      },
      onError: () => setFailed(true),
    })
    const sessionsCtl = createLoadRetryController<AdminSession[]>({
      load: (signal) => api<AdminSession[]>('GET', '/api/admin/sessions', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => sessionsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (l) => {
        if (!Array.isArray(l)) throw new Error('invalid sessions payload')
        sessionsRef.current = l
        setSessions(l)
        setSessionsFailed(false)
      },
      onError: () => setSessionsFailed(true),
    })
    let invitesReqAll = false
    let invitesReqGen = 0
    const invitesCtl = createLoadRetryController<AdminInvite[]>({
      load: (signal) => {
        invitesReqAll = invitesShowAllRef.current
        invitesReqGen = ++invitesGen.current
        const path = invitesReqAll ? '/api/admin/invites' : '/api/admin/invites?status=unused'
        return api<AdminInvite[]>('GET', path, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true })
      },
      hasData: () => invitesRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (l) => {
        if (!Array.isArray(l)) throw new Error('invalid invites payload')
        if (invitesReqGen !== invitesGen.current) return
        invitesRef.current = l
        setInvites(l)
        setInvitesFailed(false)
        if (!invitesReqAll) setUnusedInviteCount(l.length)
        else if (l.length < 500) setUnusedInviteCount(l.filter((x) => x.status === 'unused').length)
        if (invitesReqAll) {
          const mine = invitesReqGen
          void api<AdminInvite[]>('GET', '/api/admin/invites?status=unused')
            .then((u) => {
              if (mine === invitesGen.current) setUnusedInviteCount(u.length)
            })
            .catch(() => {})
        }
      },
      onError: () => {
        if (invitesReqGen === invitesGen.current) setInvitesFailed(true)
      },
    })
    const tokensCtl = createLoadRetryController<AdminPersonalAccessToken[]>({
      load: (signal) => api<AdminPersonalAccessToken[]>('GET', '/api/admin/tokens', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => adminTokensRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (l) => {
        if (!Array.isArray(l)) throw new Error('invalid tokens payload')
        adminTokensRef.current = l
        setAdminTokens(l)
        setTokensFailed(false)
      },
      onError: () => setTokensFailed(true),
    })
    usersCtlRef.current = usersCtl
    sessionsCtlRef.current = sessionsCtl
    invitesCtlRef.current = invitesCtl
    tokensCtlRef.current = tokensCtl
    const cleanups = [
      bindLoadRetryBrowserEvents(usersCtl, onAuthChange),
      bindLoadRetryBrowserEvents(sessionsCtl, onAuthChange),
      bindLoadRetryBrowserEvents(invitesCtl, onAuthChange),
      bindLoadRetryBrowserEvents(tokensCtl, onAuthChange),
    ]
    usersCtl.trigger()
    sessionsCtl.trigger()
    invitesCtl.trigger()
    tokensCtl.trigger()
    return () => {
      for (const fn of cleanups) fn()
      if (usersCtlRef.current === usersCtl) usersCtlRef.current = null
      if (sessionsCtlRef.current === sessionsCtl) sessionsCtlRef.current = null
      if (invitesCtlRef.current === invitesCtl) invitesCtlRef.current = null
      if (tokensCtlRef.current === tokensCtl) tokensCtlRef.current = null
    }
  }, [])

  // Finding one among many (pages-1105 2.7): a search past a few, and who is
  // an admin, turned off, without two-step sign-in — the choice stays (with
  // the count it leaves) when a change takes the row out of it.
  const [q, setQ] = useState('')
  const [only, setOnly] = useState<UserFilter>('all')
  const [activeTab, setActiveTab] = useState<AdminUsersTab>(initialAdminUsersTab)
  const usersTabTitle =
    activeTab === 'sessions'
      ? t('admin.tabs.sessions')
      : activeTab === 'invites'
        ? t('admin.tabs.invites')
        : activeTab === 'tokens'
          ? t('admin.tabs.tokens')
          : t('admin.users')
  useEffect(() => {
    setScopedLocationTitle('admin', usersTabTitle)
  }, [usersTabTitle])
  useEffect(() => () => setScopedLocationTitle('admin', null), [])
  const [usersVisible, setUsersVisible] = useState(USERS_PAGE_SIZE)
  useEffect(() => {
    setUsersVisible(USERS_PAGE_SIZE)
  }, [q, only])
  const needle = q.trim().toLowerCase()
  const shownUsers = (users ?? []).filter(
    (u) =>
      (!needle || u.username.toLowerCase().includes(needle) || u.display_name.toLowerCase().includes(needle)) &&
      (only === 'all' || (only === 'admin' ? u.role === 'admin' : only === 'disabled' ? u.disabled : !u.totp)),
  )
  const pagedUsers = sliceUsers(shownUsers, usersVisible)
  const visibleUsers = pagedUsers.items
  const filtering = needle !== '' || only !== 'all'
  const findable = (users?.length ?? 0) > USER_SEARCH_FROM || filtering

  // (Shown changed at once — a user enabled from the menu stayed as it was
  // until the list was read again, nothing to show it was under way: 11-14 —
  // and back as it was if refused.)
  const update = async (u: AdminUser, patch: Partial<Pick<AdminUser, 'role' | 'disabled'>>) => {
    setUsers((l) => l && l.map((x) => (x.id === u.id ? { ...x, ...patch } : x)))
    try {
      await api('PUT', '/api/admin/users/' + u.id, patch)
    } catch (e) {
      toast(errorText(e), true)
    }
    load()
  }

  const openDeleteUser = (u: AdminUser, initialDetail?: AdminUserDetail | null) =>
    setDialog(
      <DeleteUserDialog
        user={u}
        initialDetail={initialDetail}
        onClose={() => setDialog(null)}
        onDeleted={() => {
          setSel((cur) => (cur === u.id ? null : cur))
          load()
          loadSessions()
          void loadInvites()
          loadTokens()
        }}
      />,
    )

  const userMenu = (u: AdminUser) => [
    // One's own role and account are not one's own to take
    // away here: off, saying why (the server would allow it —
    // ux1101 PG-08). Another's role, once confirmed.
    u.id === me?.id
      ? { label: u.role === 'admin' ? t('admin.makeMember') : t('admin.makeAdmin'), icon: <Shield size={16} />, disabled: true, hint: t('admin.selfRoleHint') }
      : {
          label: u.role === 'admin' ? t('admin.makeMember') : t('admin.makeAdmin'),
          icon: <Shield size={16} />,
          onSelect: () =>
            setDialog(
              <Confirm
                title={u.role === 'admin' ? t('admin.makeMember') : t('admin.makeAdmin')}
                body={t(u.role === 'admin' ? 'admin.roleToMemberBody' : 'admin.roleToAdminBody', { name: u.display_name || u.username })}
                confirm={u.role === 'admin' ? t('admin.makeMember') : t('admin.makeAdmin')}
                onClose={() => setDialog(null)}
                onConfirm={async () => {
                  await api('PUT', '/api/admin/users/' + u.id, { role: u.role === 'admin' ? 'member' : 'admin' })
                  load()
                  loadSessions()
                }}
              />,
            ),
        },
    {
      label: t('admin.resetPassword'),
      icon: <KeySquare size={16} />,
      onSelect: () =>
        setDialog(
          <ResetDialog
            user={u}
            fallbackTokens={adminTokens ? adminTokens.filter((x) => x.user_id === u.id && x.status === 'active').length : undefined}
            onClose={() => setDialog(null)}
            onDone={() => {
              load()
              loadSessions()
              loadTokens()
            }}
          />,
        ),
    },
    u.totp
      ? {
          label: t('admin.resetTwoStep'),
          icon: <Smartphone size={16} />,
          onSelect: () =>
            setDialog(
              <Confirm
                title={t('admin.resetTwoStep')}
                body={t(boot?.require_totp ? 'admin.resetTwoStepBodyRequired' : 'admin.resetTwoStepBody', { name: u.display_name || u.username })}
                confirm={t('admin.resetTwoStep')}
                onClose={() => setDialog(null)}
                onConfirm={async () => {
                  await api('POST', '/api/admin/users/' + u.id + '/totp/reset')
                  load()
                }}
              />,
            ),
        }
      : null,
    u.sso?.length
      ? u.has_password && (boot?.local_login !== 'off' && (boot?.local_login !== 'admins' || u.role === 'admin'))
        ? {
            label: t('admin.ssoUnlink'),
            icon: <Unlink size={16} />,
            onSelect: () =>
              setDialog(
                <Confirm
                  title={t('admin.ssoUnlink')}
                  body={t('admin.ssoUnlinkBody', { name: u.display_name || u.username })}
                  confirm={t('admin.ssoUnlink')}
                  danger
                  onClose={() => setDialog(null)}
                  onConfirm={async () => {
                    await api('DELETE', '/api/admin/users/' + u.id + '/oidc')
                    load()
                    loadSessions()
                  }}
                />,
              ),
          }
        : {
            label: t('admin.ssoUnlink'),
            icon: <Unlink size={16} />,
            disabled: true,
            // (What it would take, as the server rules: a password, and one it may use.)
            hint: t(
              boot?.local_login === 'off'
                ? 'admin.ssoHintOff'
                : boot?.local_login === 'admins' && u.role !== 'admin'
                  ? 'admin.ssoHintAdminsOnly'
                  : 'admin.ssoOnlyHint',
            ),
          }
      : null,
    {
      label: t('admin.logoutAll'),
      icon: <LogOut size={16} />,
      onSelect: () =>
        setDialog(
          <Confirm
            title={t('admin.logoutAll')}
            body={u.id === me?.id ? t('admin.logoutAllSelfBody') : t('admin.logoutAllBody', { name: u.display_name || u.username })}
            confirm={t('admin.logoutAll')}
            danger
            onClose={() => setDialog(null)}
            onConfirm={async () => {
              await api('POST', '/api/admin/users/' + u.id + '/logout')
              if (u.id === me?.id) {
                resetPrefsSession()
                void clearUserStorage(u.id)
                setStorageUser(null)
                setMe(null)
                navigate('/login', true)
                return
              }
              toast(t('admin.logoutAllDone', { name: u.display_name || u.username }))
              load()
              loadSessions()
            }}
          />,
        ),
    },
    u.disabled
      ? { label: t('admin.enable'), icon: <UserCheck size={16} />, separator: true, onSelect: () => update(u, { disabled: false }) }
      : u.id === me?.id
      ? { label: t('admin.disable'), icon: <UserX size={16} />, separator: true, disabled: true, hint: t('admin.selfDisableHint') }
      : {
          label: t('admin.disable'),
          icon: <UserX size={16} />,
          danger: true,
          separator: true,
          onSelect: () =>
            setDialog(
              <DisableUserDialog
                user={u}
                fallbackTokens={adminTokens ? adminTokens.filter((x) => x.user_id === u.id && x.status === 'active').length : undefined}
                onClose={() => setDialog(null)}
                onDone={() => {
                  load()
                  loadSessions()
                  loadTokens()
                }}
              />,
            ),
        },
    u.disabled && u.id !== me?.id
      ? {
          label: t('admin.delete'),
          icon: <Trash2 size={16} />,
          danger: true,
          onSelect: () => openDeleteUser(u),
        }
      : null,
  ]
  const create = () => setDialog(<CreateUserDialog onClose={() => setDialog(null)} onCreated={load} />)
  const invite = () => setDialog(<InviteDialog onClose={() => setDialog(null)} onCreated={() => void loadInvites()} />)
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
          loadSessions()
          load()
        }}
      />,
    )
  }
  const confirmRevokeInvite = (inv: AdminInvite) =>
    setDialog(
      <Confirm
        title={t('admin.invites.revokeConfirmTitle')}
        body={t('admin.invites.revokeConfirmBody')}
        confirm={t('admin.invites.revoke')}
        danger
        onClose={() => setDialog(null)}
        onConfirm={async () => {
          await api('POST', '/api/admin/invites/' + encodeURIComponent(inv.id) + '/revoke')
          toast(t('admin.invites.revokeDone'))
          loadInvites()
        }}
      />,
    )

  // A desktop's (UI 12): the search, the filter, creating and inviting in the toolbar; the users a table — user name,
  // display name, role, status, sign-in method, open sessions, active, created —; a row chosen by a click or ↑↓, its menu at its ⋯
  // or by a right click.
  const desk = useDeskPages()
  const [sel, setSel] = useState<number | null>(null)
  const pageEl = useRef<HTMLElement>(null)
  // (The one chosen gone from what is shown — enabled under 「已停用」, say — its menu with it and the keys on nothing:
  // the row now in its place chosen, the keys on it. Review of UI 12.)
  const selAt = useRef(-1)
  useEffect(() => {
    if (!desk || sel === null || activeTab !== 'users') return
    const i = visibleUsers.findIndex((u) => u.id === sel)
    if (i >= 0) return void (selAt.current = i)
    if (document.activeElement && document.activeElement !== document.body) return
    const u = visibleUsers[Math.min(selAt.current, visibleUsers.length - 1)]
    if (!u) return
    setSel(u.id)
    pageEl.current?.querySelector<HTMLElement>(`tr[data-user="${u.id}"]`)?.focus()
  })

  const activeTokenCount = adminTokens ? adminTokens.filter((x) => x.status === 'active').length : null
  const tabItems: { id: AdminUsersTab; label: string; count: number | null }[] = [
    { id: 'users', label: t('admin.tabs.users'), count: users ? users.length : null },
    { id: 'sessions', label: t('admin.tabs.sessions'), count: sessions ? sessions.length : null },
    { id: 'invites', label: t('admin.tabs.invites'), count: unusedInviteCount },
    { id: 'tokens', label: t('admin.tabs.tokens'), count: activeTokenCount },
  ]

  const renderTabs = (isDesk: boolean) => (
    <div
      className={isDesk ? 'admin-users-tabs is-desk' : 'admin-users-tabs'}
      role="tablist"
      aria-label={t('admin.tabs.label')}
    >
      {tabItems.map((tab) => {
        const active = activeTab === tab.id
        return (
          <button
            key={tab.id}
            type="button"
            role="tab"
            id={`admin-tab-${tab.id}`}
            aria-selected={active}
            aria-controls={`admin-panel-${tab.id}`}
            className={'admin-users-tab' + (active ? ' is-active' : '')}
            onClick={() => setActiveTab(tab.id)}
          >
            <span>{tab.label}</span>
            {tab.count !== null && <span className="admin-users-tab-n tnum">{tab.count}</span>}
          </button>
        )
      })}
    </div>
  )

  if (desk) {
    const at = visibleUsers.findIndex((u) => u.id === sel)
    const go = (i: number) => {
      const u = visibleUsers[Math.max(0, Math.min(visibleUsers.length - 1, i))]
      if (!u) return
      setSel(u.id)
      pageEl.current?.querySelector<HTMLElement>(`tr[data-user="${u.id}"]`)?.focus()
    }
    const cols = ['user', 'role', 'state', 'signIn', 'sessions', 'active', 'created'] as const
    const chosen = activeTab === 'users' && at >= 0 ? visibleUsers[at] : null
    const closeAside = () => {
      if (chosen) pageEl.current?.querySelector<HTMLElement>(`tr[data-user="${chosen.id}"]`)?.focus()
      setSel(null)
    }
    return (
      <main className="page page-desk" ref={pageEl}>
        <div className="desk-bar">
          <AdminBack size={16} />
          <h1>{t('admin.users')}</h1>
          {activeTab === 'users' && users && (
            <span className="desk-n">{filtering ? t('admin.shownOfShort', { n: shownUsers.length, all: users.length }) : users.length}</span>
          )}
          <div className="spacer" />
          {activeTab === 'users' && users && users.length > 0 && (
            <>
              <label className="page-search desk-search">
                <Search size={15} aria-hidden="true" />
                <input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('admin.searchUsers')} aria-label={t('admin.searchUsers')} />
              </label>
              <div className="desk-filters">
                <select className="select" value={only} onChange={(e) => setOnly(e.target.value as UserFilter)} aria-label={t('admin.filterUsers')}>
                  {USER_FILTERS.map((f) => <option key={f} value={f}>{t(f === 'all' ? 'admin.allUsers' : (`admin.only.${f}` as const))}</option>)}
                </select>
              </div>
            </>
          )}
          <button
            type="button"
            className="btn desk-btn"
            onClick={() => {
              load()
              loadSessions()
              void loadInvites()
              loadTokens()
            }}
          >
            <RotateCw size={15} />
            {t('admin.sessions.refresh')}
          </button>
          <button className="btn desk-btn" onClick={create}>
            <UserPlus size={15} />
            {t('admin.create')}
          </button>
          <button className="btn desk-btn" onClick={invite}>
            <Send size={15} />
            {t('admin.invite')}
          </button>
        </div>
        {renderTabs(true)}
        {activeTab === 'users' && (
          <div id="admin-panel-users" role="tabpanel" aria-labelledby="admin-tab-users">
            <div className="desk-body">
              <CorraldPolicyStatus compact />
              {failed && <LoadError onRetry={retryUsers} />}
              {users === null && !failed && <p className="loading">{t('common.loading')}</p>}
              {users && users.length > 0 && shownUsers.length === 0 && (
                <p className="page-none">
                  {t('admin.noMatch')}{' '}
                  <button type="button" className="link-btn" onClick={() => (setQ(''), setOnly('all'))}>{t('common.clearSearch')}</button>
                </p>
              )}
            </div>
            {visibleUsers.length > 0 && (
              <div className="desk-split">
              <div className="desk-split-main">
              <table className="desk-table desk-users" aria-label={t('admin.users')}>
                <thead>
                  <tr>
                    {cols.map((c) => <th key={c} className={'desk-col-' + c}>{t(`admin.col.${c}` as const)}</th>)}
                    <th className="desk-col-menu"><span className="sr-only">{t('common.more')}</span></th>
                  </tr>
                </thead>
                <tbody
                  onKeyDown={(e) => {
                    if (!deskRowKey(e)) return
                    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      // (None chosen — Escape, the aside closed — the row in focus still the place to move from, as the audit list. Review b6-3.)
                      const from = at >= 0 ? at : visibleUsers.findIndex((u) => String(u.id) === (e.target as HTMLElement).closest('tr')?.dataset.user)
                      go(from < 0 ? 0 : from + (e.key === 'ArrowDown' ? 1 : -1))
                    } else if (e.key === 'Home' || e.key === 'End') {
                      e.preventDefault()
                      go(e.key === 'Home' ? 0 : visibleUsers.length - 1)
                    } else if (e.key === 'Escape' && deskRowKey(e) === 'row' && sel !== null) {
                      e.preventDefault()
                      setSel(null)
                    }
                  }}
                >
                  {visibleUsers.map((u, i) => {
                    const on = u.id === sel
                    const named = !!u.display_name && u.display_name !== u.username
                    const signInText = userSignInSummary(u, boot?.local_login)
                    return (
                      <tr
                        key={u.id}
                        data-user={u.id}
                        className={on ? 'is-sel' : undefined}
                        aria-selected={on}
                        tabIndex={on || (at < 0 && i === 0) ? 0 : -1}
                        onClick={() => setSel(u.id)}
                        onFocus={() => setSel(u.id)}
                        onContextMenu={(e) => {
                          e.preventDefault()
                          setSel(u.id)
                          e.currentTarget.querySelector<HTMLElement>('.desk-col-menu .icon-btn')?.click()
                        }}
                      >
                        {/* (Who, at a glance: their picture, the name they go by, then the one they sign in with — doc UI item 25.) */}
                        <td className="desk-col-user">
                          <span className="desk-name">
                            <Avatar id={u.id} at={u.avatar_at} name={u.display_name || u.username} className="desk-avatar" />
                            <span className="desk-ellipsis">
                              {named && <span className="desk-user-name">{u.display_name}</span>}
                              <span className={'desk-mono' + (named ? ' desk-user-login' : '')}>{u.username}</span>
                            </span>
                            {u.id === me?.id && <span className="you">{t('admin.you')}</span>}
                          </span>
                        </td>
                        <td className={u.role === 'admin' ? undefined : 'desk-dim'}>{u.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}</td>
                        <td>
                          {u.disabled ? (
                            isPendingSSO(u) ? (
                              <span>
                                <span className="state-danger">{t('admin.detail.statusPending')}</span>
                                {' · '}
                                <button
                                  type="button"
                                  className="link-btn"
                                  onClick={(e) => {
                                    e.stopPropagation()
                                    void update(u, { disabled: false })
                                  }}
                                >
                                  {t('admin.enable')}
                                </button>
                              </span>
                            ) : (
                              <span className="state-danger">{t('admin.detail.statusDisabled')}</span>
                            )
                          ) : (
                            <span className="desk-dim">{t('admin.detail.statusEnabled')}</span>
                          )}
                        </td>
                        <td>
                          <span className="desk-ellipsis desk-dim" title={u.sso?.map((x) => x.username_hint || x.email || x.subject).join(', ') || signInText}>
                            {signInText}
                          </span>
                        </td>
                        <td className="tnum desk-dim">{u.open_sessions > 0 ? u.open_sessions : '—'}</td>
                        <td className="desk-dim" title={u.last_seen_at ? formatDateTime(u.last_seen_at * 1000) : undefined}>{u.last_seen_at ? whenText(u.last_seen_at) : '—'}</td>
                        <td className="desk-dim" title={formatDateTime(u.created_at * 1000)}>{whenText(u.created_at)}</td>
                        <td className="desk-col-menu">
                          <Menu
                            label={u.display_name || u.username}
                            button={(open, toggle) => (
                              <button className="icon-btn" tabIndex={-1} aria-label={joinLabel(t('common.more'), u.username)} aria-expanded={open} onClick={toggle}>
                                <MoreHorizontal size={16} />
                              </button>
                            )}
                            items={() => userMenu(u)}
                          />
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
              {pagedUsers.hasMore && (
                <div className="desk-more admin-users-more">
                  <span className="hint tnum">{t('admin.users.showingOf', { shown: visibleUsers.length, total: pagedUsers.total })}</span>
                  <div className="admin-users-more-acts">
                    <button type="button" className="btn desk-btn" onClick={() => setUsersVisible((n) => n + USERS_PAGE_SIZE)}>
                      {t('admin.users.showMore')}
                    </button>
                    <button type="button" className="btn desk-btn" onClick={() => setUsersVisible(pagedUsers.total)}>
                      {t('admin.users.showAll')}
                    </button>
                  </div>
                </div>
              )}
              </div>
              {chosen && (
                <UserDetailAside
                  user={chosen}
                  onClose={closeAside}
                  onEndSession={confirmEndSession}
                  canDelete={chosen.disabled && chosen.id !== me?.id}
                  onDelete={(d) => openDeleteUser(chosen, d)}
                  refreshKey={detailRefreshKey}
                />
              )}
              </div>
            )}
            <SecurityPolicyMovedLink desk />
          </div>
        )}
        {activeTab === 'sessions' && (
          <div id="admin-panel-sessions" role="tabpanel" aria-labelledby="admin-tab-sessions">
            <OnlineSessionsPanel
              desk
              sessions={sessions}
              failed={sessionsFailed}
              onRetry={loadSessions}
              onEnd={confirmEndSession}
            />
          </div>
        )}
        {activeTab === 'invites' && (
          <div id="admin-panel-invites" role="tabpanel" aria-labelledby="admin-tab-invites">
            <InvitesPanel
              desk
              invites={invites}
              unusedCount={unusedInviteCount}
              showAll={invitesShowAll}
              visibleCount={invitesVisible}
              failed={invitesFailed}
              onRetry={() => void loadInvites()}
              onToggleShowAll={toggleInvitesShowAll}
              onShowMore={() => setInvitesVisible((n) => n + INVITES_PAGE_SIZE)}
              onCreate={invite}
              onRevoke={confirmRevokeInvite}
            />
          </div>
        )}
        {activeTab === 'tokens' && (
          <div id="admin-panel-tokens" role="tabpanel" aria-labelledby="admin-tab-tokens">
            <TokensPanel
              desk
              tokens={adminTokens}
              showAll={tokensShowAll}
              failed={tokensFailed}
              onRetry={loadTokens}
              onToggleShowAll={() => setTokensShowAll((v) => !v)}
              onRevoke={confirmRevokeToken}
            />
          </div>
        )}
        {dialog}
      </main>
    )
  }
  return (
    <main className="page">
      <div className="page-head">
        <AdminBack />
        <h1>{t('admin.users')}</h1>
        <div className="spacer" />
        <button
          type="button"
          className="icon-btn"
          aria-label={t('admin.sessions.refresh')}
          title={t('admin.sessions.refresh')}
          onClick={() => {
            load()
            loadSessions()
            void loadInvites()
            loadTokens()
          }}
        >
          <RotateCw size={16} />
        </button>
        {narrowHead ? (
          <Menu
            label={t('admin.users')}
            button={(open, toggle) => (
              <button
                type="button"
                className="hosts-add-btn"
                aria-label={t('admin.create')}
                title={t('admin.create')}
                aria-expanded={open}
                aria-haspopup="menu"
                onClick={toggle}
              >
                <Plus size={20} strokeWidth={1.75} aria-hidden="true" />
              </button>
            )}
            items={() => [
              { label: t('admin.create'), icon: <UserPlus size={16} />, onSelect: create },
              { label: t('admin.invite'), icon: <Send size={16} />, onSelect: invite },
            ]}
          />
        ) : (
          <>
            <button className="btn" onClick={create}>
              <UserPlus size={16} />
              {t('admin.create')}
            </button>
            <button className="btn" onClick={invite}>
              <Send size={16} />
              {t('admin.invite')}
            </button>
          </>
        )}
      </div>
      {renderTabs(false)}
      {activeTab === 'users' && (
        <div id="admin-panel-users" role="tabpanel" aria-labelledby="admin-tab-users">
          <CorraldPolicyStatus />
          {failed && <LoadError onRetry={retryUsers} />}
          {users === null ? (
            !failed && <p className="loading">{t('common.loading')}</p>
          ) : (
            <>
            {findable && (
              <div className="page-tools">
                <label className="page-search">
                  <Search size={16} aria-hidden="true" />
                  <input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('admin.searchUsers')} aria-label={t('admin.searchUsers')} />
                </label>
                <div className="seg page-order" role="group" aria-label={t('admin.filterUsers')}>
                  {USER_FILTERS.map((f) => (
                    <button key={f} type="button" aria-pressed={only === f} onClick={() => setOnly(f)}>
                      {t(`admin.only.${f}` as const)}
                    </button>
                  ))}
                </div>
              </div>
            )}
            {filtering && (
              <p className="page-count" role="status">
                {t('admin.shownOf', { n: shownUsers.length, all: users.length })}{' '}
                <button type="button" className="link-btn" onClick={() => (setQ(''), setOnly('all'))}>{t('common.clearSearch')}</button>
              </p>
            )}
            <ul className="rows">
              {visibleUsers.map((u) => (
                <li className="row" key={u.id}>
                  <AppLink className="row-main has-avatar admin-user-row-link" href={`/admin/users/${u.id}`}>
                    <Avatar id={u.id} at={u.avatar_at} name={u.display_name || u.username} className="desk-avatar row-avatar" />
                    <span className="row-title">
                      {u.display_name || u.username}
                      {u.id === me?.id && <span className="you">{t('admin.you')}</span>}
                      {/* (Linked to single sign-on: a tag by the name; who at the provider, in the line under it.) */}
                      {u.sso?.length ? <span className="sso-badge" title={u.sso.map((i) => i.issuer).join(', ')}>SSO</span> : null}
                    </span>
                    {u.role === 'admin' && <span className="row-meta">{t('admin.roleAdmin')}</span>}
                    {(() => {
                      // The user name again only when the title is another name;
                      // every row with a second line, so rows are one height (ux1101 PG-38).
                      const parts: React.ReactNode[] = []
                      if (u.display_name && u.display_name !== u.username) parts.push(u.username)
                      if (u.disabled) parts.push(<span key="d" className="state-danger">{t(isPendingSSO(u) ? 'admin.detail.statusPending' : 'admin.detail.statusDisabled')}</span>)
                      if (u.open_sessions > 0) parts.push(t('admin.openSessions', { n: u.open_sessions }))
                      if (u.totp) parts.push(t('admin.twoStep'))
                      // (Single sign-on: as whom at the provider; consider active local_login policy.)
                      const pwAllowed = userPasswordAllowed(u, boot?.local_login)
                      if (u.sso?.length) {
                        const i = u.sso[0]
                        parts.push(t(pwAllowed ? 'admin.ssoLinked' : 'admin.ssoOnly', { who: i.username_hint || i.email || i.subject }))
                      } else if (!pwAllowed) {
                        parts.push(<span key="pw-off" className="state-danger">{t('admin.state.passwordDisabled')}</span>)
                      }
                      parts.push(t('admin.createdAt', { when: whenText(u.created_at) }))
                      return <span className="row-sub">{parts.flatMap((x, i) => (i ? [' · ', x] : [x]))}</span>
                    })()}
                  </AppLink>
                  <div className="row-actions">
                    {isPendingSSO(u) && (
                      <button type="button" className="btn" onClick={() => void update(u, { disabled: false })}>
                        {t('admin.enable')}
                      </button>
                    )}
                    <Menu
                      label={u.display_name || u.username}
                      button={(open, toggle) => (
                        <button className="icon-btn" aria-label={joinLabel(t('common.more'), u.username)} aria-expanded={open} onClick={toggle}>
                          <MoreHorizontal size={18} />
                        </button>
                      )}
                      items={() => userMenu(u)}
                    />
                  </div>
                </li>
              ))}
            </ul>
            {pagedUsers.hasMore && (
              <div className="admin-more admin-users-more">
                <span className="hint tnum">{t('admin.users.showingOf', { shown: visibleUsers.length, total: pagedUsers.total })}</span>
                <div className="admin-users-more-acts">
                  <button type="button" className="btn" onClick={() => setUsersVisible((n) => n + USERS_PAGE_SIZE)}>
                    {t('admin.users.showMore')}
                  </button>
                  <button type="button" className="btn" onClick={() => setUsersVisible(pagedUsers.total)}>
                    {t('admin.users.showAll')}
                  </button>
                </div>
              </div>
            )}
            </>
          )}
          <SecurityPolicyMovedLink />
        </div>
      )}
      {activeTab === 'sessions' && (
        <div id="admin-panel-sessions" role="tabpanel" aria-labelledby="admin-tab-sessions">
          <OnlineSessionsPanel
            sessions={sessions}
            failed={sessionsFailed}
            onRetry={loadSessions}
            onEnd={confirmEndSession}
          />
        </div>
      )}
      {activeTab === 'invites' && (
        <div id="admin-panel-invites" role="tabpanel" aria-labelledby="admin-tab-invites">
          <InvitesPanel
            invites={invites}
            unusedCount={unusedInviteCount}
            showAll={invitesShowAll}
            visibleCount={invitesVisible}
            failed={invitesFailed}
            onRetry={() => void loadInvites()}
            onToggleShowAll={toggleInvitesShowAll}
            onShowMore={() => setInvitesVisible((n) => n + INVITES_PAGE_SIZE)}
            onCreate={invite}
            onRevoke={confirmRevokeInvite}
          />
        </div>
      )}
      {activeTab === 'tokens' && (
        <div id="admin-panel-tokens" role="tabpanel" aria-labelledby="admin-tab-tokens">
          <TokensPanel
            tokens={adminTokens}
            showAll={tokensShowAll}
            failed={tokensFailed}
            onRetry={loadTokens}
            onToggleShowAll={() => setTokensShowAll((v) => !v)}
            onRevoke={confirmRevokeToken}
          />
        </div>
      )}
      {dialog}
    </main>
  )
}

function OnlineSessionsPanel({
  desk,
  sessions,
  failed,
  onRetry,
  onEnd,
}: {
  desk?: boolean
  sessions: AdminSession[] | null
  failed: boolean
  onRetry: () => void
  onEnd: (s: AdminSession) => void
}) {
  const modeLabel = (s: AdminSession) => adminSessionModeText(s)
  const renderMode = (s: AdminSession, extra?: string) => {
    const mux = sessionMuxKind(s)
    const text = extra ? `${modeLabel(s)} · ${extra}` : modeLabel(s)
    return (
      <span className="admin-sess-mode">
        {mux && <MuxIcon kind={mux} size={13} />}
        <span className="desk-ellipsis" title={text}>{text}</span>
      </span>
    )
  }
  return (
    <section className={desk ? 'admin-desk-section is-tab-panel' : 'section admin-section is-tab-panel'} aria-labelledby="admin-sessions-title">
      <div className="admin-section-head">
        <h2 id="admin-sessions-title">{t('admin.sessions.title')}</h2>
        {sessions && <span className="desk-n">{sessions.length}</span>}
        <div className="spacer" />
        <button type="button" className={desk ? 'btn desk-btn' : 'btn'} onClick={onRetry}>
          <RotateCw size={15} />
          {t('admin.sessions.refresh')}
        </button>
      </div>
      {failed && sessions !== null && (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      )}
      {failed && sessions === null ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      ) : sessions === null ? (
        <p className={desk ? 'loading admin-desk-body' : 'loading'}>{t('common.loading')}</p>
      ) : sessions.length === 0 ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <EmptyState icon={<KeySquare size={20} strokeWidth={1.75} />} title={t('admin.sessions.empty')} />
        </div>
      ) : desk ? (
        <table className="desk-table admin-desk-table admin-sessions-table" aria-label={t('admin.sessions.title')}>
          <thead>
            <tr>
              <th className="admin-col-user">{t('admin.sessions.col.user')}</th>
              <th className="admin-col-host">{t('admin.sessions.col.host')}</th>
              <th className="admin-col-mode">{t('admin.sessions.col.mode')}</th>
              <th className="admin-col-when">{t('admin.sessions.col.started')}</th>
              <th className="admin-col-when">{t('admin.sessions.col.activity')}</th>
              <th className="admin-col-action">{t('admin.sessions.col.action')}</th>
            </tr>
          </thead>
          <tbody>
            {sessions.map((s) => {
              const named = !!s.user_display_name && s.user_display_name !== s.username
              return (
                <tr key={s.id}>
                  <td>
                    <span className="desk-name">
                      <Avatar id={s.user_id} at={s.user_avatar_at} name={s.user_display_name || s.username} className="desk-avatar" />
                      <span className="desk-ellipsis">
                        {named && <span className="desk-user-name">{s.user_display_name}</span>}
                        <span className={'desk-mono' + (named ? ' desk-user-login' : '')}>{s.username}</span>
                      </span>
                    </span>
                  </td>
                  <td><span className="desk-ellipsis" title={s.host_name}>{s.host_name}</span></td>
                  <td className="desk-dim">
                    {renderMode(s)}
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
                    <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onEnd(s)}>
                      {t('admin.sessions.end')}
                    </button>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      ) : (
        <>
          <table className="admin-table admin-sessions-table" aria-label={t('admin.sessions.title')}>
            <thead>
              <tr>
                <th className="admin-col-user">{t('admin.sessions.col.user')}</th>
                <th className="admin-col-host">{t('admin.sessions.col.host')}</th>
                <th className="admin-col-mode">{t('admin.sessions.col.mode')}</th>
                <th className="admin-col-when">{t('admin.sessions.col.started')}</th>
                <th className="admin-col-when">{t('admin.sessions.col.activity')}</th>
                <th className="admin-col-action">{t('admin.sessions.col.action')}</th>
              </tr>
            </thead>
            <tbody>
              {sessions.map((s) => (
                <tr key={s.id}>
                  <td title={s.username}>{s.user_display_name || s.username}</td>
                  <td title={s.host_name}>{s.host_name}</td>
                  <td className="desk-dim" title={modeLabel(s)}>
                    {renderMode(s)}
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
                    <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onEnd(s)}>
                      {t('admin.sessions.end')}
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <ul className="admin-cards" aria-label={t('admin.sessions.title')}>
            {sessions.map((s) => (
              <li className="admin-card" key={s.id}>
                <div className="admin-card-top">
                  <span className="admin-card-title">{s.host_name}</span>
                  <span className="admin-badge">
                    {renderMode(s, s.state === 'reconnecting' ? t('admin.sessions.state.reconnecting') : undefined)}
                  </span>
                </div>
                <dl className="admin-card-meta">
                  <div>
                    <dt>{t('admin.sessions.col.user')}</dt>
                    <dd>{s.user_display_name && s.user_display_name !== s.username ? `${s.user_display_name} (${s.username})` : s.username}</dd>
                  </div>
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
                  <button type="button" className="btn btn-danger-ghost" onClick={() => onEnd(s)}>
                    {t('admin.sessions.end')}
                  </button>
                </div>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  )
}

function InvitesPanel({
  desk,
  invites,
  unusedCount,
  showAll,
  visibleCount,
  failed,
  onRetry,
  onToggleShowAll,
  onShowMore,
  onCreate,
  onRevoke,
}: {
  desk?: boolean
  invites: AdminInvite[] | null
  unusedCount: number | null
  showAll: boolean
  visibleCount: number
  failed: boolean
  onRetry: () => void
  onToggleShowAll: () => void
  onShowMore: () => void
  onCreate: () => void
  onRevoke: (inv: AdminInvite) => void
}) {
  const creatorOf = (inv: AdminInvite) => inv.created_by_display_name || inv.created_by_username || '—'
  const usedSummary = (inv: AdminInvite) => {
    if (inv.status !== 'used' || (!inv.used_by_username && !inv.used_at)) return null
    if (inv.used_by_username && inv.used_at) return `${inv.used_by_username} · ${whenText(inv.used_at)}`
    return inv.used_by_username || whenText(inv.used_at ?? 0)
  }
  const usedTitle = (inv: AdminInvite) => {
    if (inv.status !== 'used' || (!inv.used_by_username && !inv.used_at)) return undefined
    const parts: string[] = []
    if (inv.used_by_username) parts.push(inv.used_by_username)
    if (inv.used_at) parts.push(formatDateTime(inv.used_at * 1000))
    return parts.join(' · ')
  }
  const statusLabel = (st: AdminInvite['status']) => t(`admin.invites.status.${st}` as const)
  const sliced = invites ? sliceInvites(invites, showAll, visibleCount) : null
  const shown = sliced?.items ?? []
  const hasMore = sliced?.hasMore ?? false
  const activeCount = unusedCount ?? sliced?.unusedCount ?? null
  const countBadge = inviteCountBadgeText(showAll, invites?.length ?? null, activeCount)
  return (
    <section className={desk ? 'admin-desk-section is-tab-panel' : 'section admin-section is-tab-panel'} aria-labelledby="admin-invites-title">
      <div className="admin-section-head">
        <h2 id="admin-invites-title">{t('admin.invites.title')}</h2>
        {countBadge && <span className="desk-n">{countBadge}</span>}
        <div className="spacer" />
        <button type="button" className={desk ? 'btn desk-btn' : 'btn'} onClick={onRetry}>
          <RotateCw size={15} />
          {t('admin.sessions.refresh')}
        </button>
        <button
          type="button"
          className={desk ? 'btn desk-btn' : 'btn'}
          aria-pressed={showAll}
          onClick={onToggleShowAll}
        >
          {showAll ? t('admin.invites.showUnused') : t('admin.invites.showAll')}
        </button>
        <button type="button" className={desk ? 'btn desk-btn' : 'btn'} onClick={onCreate}>
          <Send size={15} />
          {t('admin.invite')}
        </button>
      </div>
      {failed && invites !== null && (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      )}
      {failed && invites === null ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      ) : invites === null ? (
        <p className={desk ? 'loading admin-desk-body' : 'loading'}>{t('common.loading')}</p>
      ) : shown.length === 0 ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <EmptyState
            icon={<Send size={20} strokeWidth={1.75} />}
            title={showAll ? t('admin.invites.empty') : t('admin.invites.emptyUnused')}
          />
        </div>
      ) : desk ? (
        <>
          <table className="desk-table admin-desk-table admin-invites-table" aria-label={t('admin.invites.title')}>
            <thead>
              <tr>
                <th className="admin-col-note">{t('admin.invites.col.note')}</th>
                <th className="admin-col-role">{t('admin.invites.col.role')}</th>
                <th className="admin-col-creator">{t('admin.invites.col.creator')}</th>
                <th className="admin-col-when">{t('admin.invites.col.created')}</th>
                <th className="admin-col-when">{t('admin.invites.col.expires')}</th>
                <th className="admin-col-status">{t('admin.invites.col.status')}</th>
                {showAll && <th className="admin-col-used">{t('admin.invites.col.usedBy')}</th>}
                <th className="admin-col-action">{t('admin.invites.col.action')}</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((inv) => {
                const used = usedSummary(inv)
                return (
                <tr key={inv.id}>
                  <td>
                    <span className={'desk-ellipsis' + (inv.note ? '' : ' desk-dim')} title={inv.note || undefined}>
                      {inv.note || t('admin.invites.noNote')}
                    </span>
                  </td>
                  <td className={inv.role === 'admin' ? undefined : 'desk-dim'}>
                    {inv.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}
                  </td>
                  <td><span className="desk-ellipsis" title={inv.created_by_username}>{creatorOf(inv)}</span></td>
                  <td className="tnum desk-dim" title={formatDateTime(inv.created_at * 1000)}>{whenText(inv.created_at)}</td>
                  <td className="tnum desk-dim" title={formatDateTime(inv.expires_at * 1000)}>{shortDateTime(inv.expires_at)}</td>
                  <td><span className={`admin-invite-status is-${inv.status}`}>{statusLabel(inv.status)}</span></td>
                  {showAll && (
                    <td className={used ? undefined : 'desk-dim'}>
                      {used ? (
                        <span className="desk-ellipsis" title={usedTitle(inv)}>{used}</span>
                      ) : (
                        '—'
                      )}
                    </td>
                  )}
                  <td className="admin-col-action">
                    {inv.status === 'unused' ? (
                      <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onRevoke(inv)}>
                        {t('admin.invites.revoke')}
                      </button>
                    ) : (
                      <span className="desk-dim">—</span>
                    )}
                  </td>
                </tr>
                )
              })}
            </tbody>
          </table>
          {hasMore && (
            <div className="desk-more">
              <button type="button" className="btn desk-btn" onClick={onShowMore}>
                {t('admin.invites.showMore')}
              </button>
            </div>
          )}
        </>
      ) : (
        <>
          <table className="admin-table admin-invites-table" aria-label={t('admin.invites.title')}>
            <thead>
              <tr>
                <th className="admin-col-note">{t('admin.invites.col.note')}</th>
                <th className="admin-col-role">{t('admin.invites.col.role')}</th>
                <th className="admin-col-creator">{t('admin.invites.col.creator')}</th>
                <th className="admin-col-when">{t('admin.invites.col.created')}</th>
                <th className="admin-col-when">{t('admin.invites.col.expires')}</th>
                <th className="admin-col-status">{t('admin.invites.col.status')}</th>
                {showAll && <th className="admin-col-used">{t('admin.invites.col.usedBy')}</th>}
                <th className="admin-col-action">{t('admin.invites.col.action')}</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((inv) => {
                const used = usedSummary(inv)
                return (
                <tr key={inv.id}>
                  <td className={inv.note ? undefined : 'desk-dim'} title={inv.note || undefined}>
                    {inv.note || t('admin.invites.noNote')}
                  </td>
                  <td className={inv.role === 'admin' ? undefined : 'desk-dim'}>
                    {inv.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}
                  </td>
                  <td title={inv.created_by_username}>{creatorOf(inv)}</td>
                  <td className="tnum desk-dim" title={formatDateTime(inv.created_at * 1000)}>{whenText(inv.created_at)}</td>
                  <td className="tnum desk-dim" title={formatDateTime(inv.expires_at * 1000)}>{shortDateTime(inv.expires_at)}</td>
                  <td><span className={`admin-invite-status is-${inv.status}`}>{statusLabel(inv.status)}</span></td>
                  {showAll && (
                    <td className={used ? undefined : 'desk-dim'} title={usedTitle(inv)}>
                      {used || '—'}
                    </td>
                  )}
                  <td className="admin-col-action">
                    {inv.status === 'unused' ? (
                      <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onRevoke(inv)}>
                        {t('admin.invites.revoke')}
                      </button>
                    ) : (
                      <span className="desk-dim">—</span>
                    )}
                  </td>
                </tr>
                )
              })}
            </tbody>
          </table>
          <ul className="admin-cards" aria-label={t('admin.invites.title')}>
            {shown.map((inv) => {
              const used = usedSummary(inv)
              return (
              <li className="admin-card" key={inv.id}>
                <div className="admin-card-top">
                  <span className={'admin-card-title' + (inv.note ? '' : ' desk-dim')}>{inv.note || t('admin.invites.noNote')}</span>
                  <span className={`admin-invite-status is-${inv.status}`}>{statusLabel(inv.status)}</span>
                </div>
                <dl className="admin-card-meta">
                  <div>
                    <dt>{t('admin.invites.col.role')}</dt>
                    <dd>{inv.role === 'admin' ? t('admin.roleAdmin') : t('admin.roleMember')}</dd>
                  </div>
                  <div>
                    <dt>{t('admin.invites.col.creator')}</dt>
                    <dd>{creatorOf(inv)}</dd>
                  </div>
                  <div>
                    <dt>{t('admin.invites.col.created')}</dt>
                    <dd className="tnum">{whenText(inv.created_at)}</dd>
                  </div>
                  <div>
                    <dt>{t('admin.invites.col.expires')}</dt>
                    <dd className="tnum">{shortDateTime(inv.expires_at)}</dd>
                  </div>
                  {used && (
                    <div>
                      <dt>{t('admin.invites.col.usedBy')}</dt>
                      <dd title={usedTitle(inv)}>{used}</dd>
                    </div>
                  )}
                </dl>
                {inv.status === 'unused' && (
                  <div className="admin-card-actions">
                    <button type="button" className="btn btn-danger-ghost" onClick={() => onRevoke(inv)}>
                      {t('admin.invites.revoke')}
                    </button>
                  </div>
                )}
              </li>
              )
            })}
          </ul>
          {hasMore && (
            <div className="admin-more">
              <button type="button" className="btn" onClick={onShowMore}>
                {t('admin.invites.showMore')}
              </button>
            </div>
          )}
        </>
      )}
    </section>
  )
}

function TokensPanel({
  desk,
  tokens,
  showAll,
  failed,
  onRetry,
  onToggleShowAll,
  onRevoke,
}: {
  desk?: boolean
  tokens: AdminPersonalAccessToken[] | null
  showAll: boolean
  failed: boolean
  onRetry: () => void
  onToggleShowAll: () => void
  onRevoke: (tok: AdminPersonalAccessToken) => void
}) {
  const shown = tokens ? filterAdminTokens(tokens, showAll) : []
  const userLabel = (tok: AdminPersonalAccessToken) => tok.user_display_name || tok.username || '—'
  return (
    <section className={desk ? 'admin-desk-section is-tab-panel' : 'section admin-section is-tab-panel'} aria-labelledby="admin-tokens-title">
      <div className="admin-section-head">
        <h2 id="admin-tokens-title">{t('admin.tokens.title')}</h2>
        {tokens && <span className="desk-n tnum">{shown.length}</span>}
        <div className="spacer" />
        <button type="button" className={desk ? 'btn desk-btn' : 'btn'} onClick={onRetry}>
          <RotateCw size={15} />
          {t('admin.sessions.refresh')}
        </button>
        <button
          type="button"
          className={desk ? 'btn desk-btn' : 'btn'}
          aria-pressed={showAll}
          onClick={onToggleShowAll}
        >
          {showAll ? t('admin.tokens.showActive') : t('admin.tokens.showAll')}
        </button>
      </div>
      {failed && tokens !== null && (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      )}
      {failed && tokens === null ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <LoadError onRetry={onRetry} />
        </div>
      ) : tokens === null ? (
        <p className={desk ? 'loading admin-desk-body' : 'loading'}>{t('common.loading')}</p>
      ) : shown.length === 0 ? (
        <div className={desk ? 'admin-desk-body' : undefined}>
          <EmptyState
            icon={<KeyRound size={20} strokeWidth={1.75} />}
            title={showAll ? t('admin.tokens.empty') : t('admin.tokens.emptyActive')}
          />
        </div>
      ) : desk ? (
        <table className="desk-table admin-desk-table admin-tokens-table" aria-label={t('admin.tokens.title')}>
          <thead>
            <tr>
              <th>{t('tokens.col.name')}</th>
              <th>{t('admin.tokens.col.user')}</th>
              <th>{t('tokens.col.prefix')}</th>
              <th>{t('tokens.col.scope')}</th>
              <th>{t('tokens.col.lastUsed')}</th>
              <th>{t('tokens.col.expires')}</th>
              <th>{t('tokens.col.status')}</th>
              <th className="admin-col-action">{t('tokens.col.action')}</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((tok) => (
              <tr key={tok.id}>
                <td><span className="desk-ellipsis" title={tok.name}>{tok.name}</span></td>
                <td><span className="desk-ellipsis" title={tok.username}>{userLabel(tok)}</span></td>
                <td className="mono desk-dim">{tok.prefix}…</td>
                <td>{t(tokenScopeLabelKey(tok.scope))}</td>
                <td className="tnum desk-dim" title={tok.last_used_at ? formatDateTime(tok.last_used_at * 1000) : undefined}>
                  {tok.last_used_at ? whenText(tok.last_used_at) : t('tokens.neverUsed')}
                </td>
                <td className="tnum desk-dim" title={tok.expires_at ? formatDateTime(tok.expires_at * 1000) : undefined}>
                  {tok.expires_at ? shortDateTime(tok.expires_at) : t('tokens.neverExpires')}
                </td>
                <td><span className={`tokens-status is-${tok.status}`}>{t(tokenStatusLabelKey(tok.status))}</span></td>
                <td className="admin-col-action">
                  {tok.status === 'active' ? (
                    <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onRevoke(tok)}>
                      {t('tokens.revoke')}
                    </button>
                  ) : (
                    <span className="desk-dim">—</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <>
          <table className="admin-table admin-tokens-table" aria-label={t('admin.tokens.title')}>
            <thead>
              <tr>
                <th>{t('tokens.col.name')}</th>
                <th>{t('admin.tokens.col.user')}</th>
                <th>{t('tokens.col.prefix')}</th>
                <th>{t('tokens.col.scope')}</th>
                <th>{t('tokens.col.expires')}</th>
                <th>{t('tokens.col.status')}</th>
                <th className="admin-col-action">{t('tokens.col.action')}</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((tok) => (
                <tr key={tok.id}>
                  <td>{tok.name}</td>
                  <td title={tok.username}>{userLabel(tok)}</td>
                  <td className="mono desk-dim">{tok.prefix}…</td>
                  <td>{t(tokenScopeLabelKey(tok.scope))}</td>
                  <td className="tnum desk-dim">
                    {tok.expires_at ? shortDateTime(tok.expires_at) : t('tokens.neverExpires')}
                  </td>
                  <td><span className={`tokens-status is-${tok.status}`}>{t(tokenStatusLabelKey(tok.status))}</span></td>
                  <td className="admin-col-action">
                    {tok.status === 'active' ? (
                      <button type="button" className="btn btn-danger-ghost admin-row-btn" onClick={() => onRevoke(tok)}>
                        {t('tokens.revoke')}
                      </button>
                    ) : (
                      <span className="desk-dim">—</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <ul className="admin-cards" aria-label={t('admin.tokens.title')}>
            {shown.map((tok) => (
              <li className="admin-card" key={tok.id}>
                <div className="admin-card-top">
                  <span className="admin-card-title">{tok.name}</span>
                  <span className={`tokens-status is-${tok.status}`}>{t(tokenStatusLabelKey(tok.status))}</span>
                </div>
                <dl className="admin-card-meta">
                  <div>
                    <dt>{t('admin.tokens.col.user')}</dt>
                    <dd>{userLabel(tok)}</dd>
                  </div>
                  <div>
                    <dt>{t('tokens.col.prefix')}</dt>
                    <dd className="mono">{tok.prefix}…</dd>
                  </div>
                  <div>
                    <dt>{t('tokens.col.scope')}</dt>
                    <dd>{t(tokenScopeLabelKey(tok.scope))}</dd>
                  </div>
                  <div>
                    <dt>{t('tokens.col.lastUsed')}</dt>
                    <dd className="tnum">{tok.last_used_at ? whenText(tok.last_used_at) : t('tokens.neverUsed')}</dd>
                  </div>
                  <div>
                    <dt>{t('tokens.col.expires')}</dt>
                    <dd className="tnum">{tok.expires_at ? shortDateTime(tok.expires_at) : t('tokens.neverExpires')}</dd>
                  </div>
                </dl>
                {tok.status === 'active' && (
                  <div className="admin-card-actions">
                    <button type="button" className="btn btn-danger-ghost" onClick={() => onRevoke(tok)}>
                      {t('tokens.revoke')}
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  )
}

function InviteDialog({ onClose, onCreated }: { onClose: () => void; onCreated?: () => void }) {
  const { boot } = useSession()
  const localLogin = boot?.local_login ?? 'all'
  const localOff = localLogin === 'off'
  const adminsOnly = localLogin === 'admins'
  const [role, setRole] = useState<'member' | 'admin'>(adminsOnly ? 'admin' : 'member')
  const [note, setNote] = useState('')
  const [ttl, setTtl] = useState(72)
  const [link, setLink] = useState<{ url: string; expires_at: number } | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || localOff) return
    setBusy(true)
    setError('')
    try {
      setLink(await api('POST', '/api/admin/invites', { role, note, ttl_hours: ttl }))
      onCreated?.()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    // (A note typed or the link being made is not lost to a stray press; the
    // link, shown once, leaves by its button — ux1101 PG-03.)
    <Dialog title={t('admin.invite')} onClose={onClose} busy={busy} guard={!!note.trim() || !!link} icon={<Send size={18} />}>
      {link ? (
        <>
          <p className="lead">{t('admin.inviteLink', { when: formatDateTime(link.expires_at * 1000) })}</p>
          <div className="pubkey"><code>{link.url}</code><CopyButton text={link.url} /></div>
          <div className="dialog-actions"><button className="btn btn-primary" onClick={onClose}>{t('common.close')}</button></div>
        </>
      ) : (
        <form className="form" onSubmit={submit}>
          {localOff && <p className="hint" role="note">{t('admin.localLoginOffHint')}</p>}
          <div className="field">
            <span className="field-label" id="inv-role">{t('admin.inviteRole')}</span>
            <div className="seg" role="group" aria-labelledby="inv-role">
              <button type="button" aria-pressed={role === 'member'} disabled={localOff || adminsOnly} onClick={() => setRole('member')}>{t('admin.roleMember')}</button>
              <button type="button" aria-pressed={role === 'admin'} disabled={localOff} onClick={() => setRole('admin')}>{t('admin.roleAdmin')}</button>
            </div>
            {adminsOnly && <span className="hint">{t('admin.localLoginAdminsHint')}</span>}
          </div>
          <Field label={t('admin.inviteNote')} htmlFor="inv-note" optional hint={t('admin.inviteNoteHint')}>
            <input id="inv-note" className="input" maxLength={120} disabled={localOff} value={note} onChange={(e) => setNote(e.target.value)} />
          </Field>
          <Field label={t('admin.inviteTtl')} htmlFor="inv-ttl">
            <select id="inv-ttl" className="select" disabled={localOff} value={ttl} onChange={(e) => setTtl(Number(e.target.value))}>
              <option value={24}>{t('admin.inviteHours', { n: 24 })}</option>
              <option value={72}>{t('admin.inviteDays', { n: 3 })}</option>
              <option value={168}>{t('admin.inviteDays', { n: 7 })}</option>
            </select>
          </Field>
          {error && <p className="err" role="alert">{error}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
            <button className="btn btn-primary" disabled={busy || localOff}>{t('admin.inviteCreate')}</button>
          </div>
        </form>
      )}
    </Dialog>
  )
}

// A first password for an account made here, from an alphabet without look-alikes.
function newPassword(): string {
  const abc = 'abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789'
  return Array.from(crypto.getRandomValues(new Uint32Array(14)), (n) => abc[n % abc.length]).join('')
}

// An account made by the administrator, without an invite: its user name, a
// first password (shown once afterwards, to hand over) which the user
// replaces at the first sign-in unless that is turned off.
function CreateUserDialog({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const { boot } = useSession()
  const localLogin = boot?.local_login ?? 'all'
  const localOff = localLogin === 'off'
  const adminsOnly = localLogin === 'admins'
  const [username, setUsername] = useState('')
  const [name, setName] = useState('')
  const [role, setRole] = useState<'member' | 'admin'>(adminsOnly ? 'admin' : 'member')
  const [pw, setPw] = useState(newPassword)
  const [mustChange, setMustChange] = useState(true)
  const [done, setDone] = useState<{ username: string; password: string } | null>(null)
  const [error, setError] = useState<{ field?: string; text: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const nameTooLong = isDisplayNameTooLong(name)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || localOff || nameTooLong) return
    setBusy(true)
    setError(null)
    try {
      await api('POST', '/api/admin/users', { username: username.trim(), display_name: name.trim(), password: pw, role, must_change: mustChange })
      setDone({ username: username.trim(), password: pw })
      onCreated()
    } catch (err) {
      const code = err instanceof ApiError ? err.code : ''
      setError({
        field:
          code === 'bad_username' || code === 'username_taken'
            ? 'username'
            : code === 'display_name_too_long'
              ? 'display_name'
              : code === 'weak_password'
                ? 'password'
                : undefined,
        text: errorText(err),
      })
      setBusy(false)
    }
  }
  const fe = (f: string) => (error?.field === f ? error.text : undefined)
  if (done) {
    const text = t('admin.createdText', { username: done.username, password: done.password })
    return (
      // (The first password is shown this once: only its button leaves, as the recovery codes — ux1101 PG-04.)
      <Dialog title={t('admin.create')} onClose={onClose} guard icon={<UserPlus size={18} />}>
        <p className="lead">{mustChange ? t('admin.createdBody') : t('admin.createdBodyKeep')}</p>
        <div className="pubkey"><code className="pre-line">{text}</code><CopyButton text={text} /></div>
        <div className="dialog-actions"><button className="btn btn-primary" onClick={onClose}>{t('common.close')}</button></div>
      </Dialog>
    )
  }
  return (
    <Dialog title={t('admin.create')} onClose={onClose} busy={busy} guard={!!username.trim() || !!name.trim()} icon={<UserPlus size={18} />}>
      <form className="form" onSubmit={submit} noValidate>
        <p className="lead">{t('admin.createLead')}</p>
        {localOff && <p className="hint" role="note">{t('admin.localLoginOffHint')}</p>}
        <Field label={t('login.username')} htmlFor="cu-user" hint={t('admin.usernameHint')} error={fe('username')}>
          <input id="cu-user" className="input" disabled={localOff} value={username} onChange={(e) => setUsername(e.target.value)} autoCapitalize="none" autoCorrect="off" spellCheck={false} autoComplete="off" required aria-invalid={!!fe('username')} />
        </Field>
        <Field label={t('setup.displayName')} htmlFor="cu-name" optional error={nameTooLong ? t('error.display_name_too_long') : fe('display_name')}>
          <input id="cu-name" className="input" disabled={localOff} value={name} aria-invalid={nameTooLong || !!fe('display_name') || undefined} onChange={(e) => setName(e.target.value)} />
        </Field>
        <div className="field">
          <span className="field-label" id="cu-role">{t('admin.inviteRole')}</span>
          <div className="seg" role="group" aria-labelledby="cu-role">
            <button type="button" aria-pressed={role === 'member'} disabled={localOff || adminsOnly} onClick={() => setRole('member')}>{t('admin.roleMember')}</button>
            <button type="button" aria-pressed={role === 'admin'} disabled={localOff} onClick={() => setRole('admin')}>{t('admin.roleAdmin')}</button>
          </div>
          {adminsOnly && <span className="hint">{t('admin.localLoginAdminsHint')}</span>}
        </div>
        <Field label={t('admin.firstPassword')} htmlFor="cu-pw" hint={t('admin.firstPasswordHint')} error={fe('password')}>
          <div className="input-row">
            <input id="cu-pw" className="input mono" disabled={localOff} value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="off" autoCapitalize="none" autoCorrect="off" spellCheck={false} required aria-invalid={!!fe('password')} />
            <button type="button" className="btn" disabled={localOff} onClick={() => setPw(newPassword())}>{t('admin.generate')}</button>
          </div>
        </Field>
        <label className="check">
          <input type="checkbox" disabled={localOff} checked={mustChange} onChange={(e) => setMustChange(e.target.checked)} />
          <span>{t('admin.mustChange')}</span>
        </label>
        {error && !error.field && <p className="err" role="alert">{error.text}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy || localOff || !username.trim() || !pw || nameTooLong}>{t('admin.createSubmit')}</button>
        </div>
      </form>
    </Dialog>
  )
}

function UserAccessImpactList({ user, fallbackTokens }: { user: AdminUser; fallbackTokens?: number }) {
  const [detail, setDetail] = useState<AdminUserDetail | null>(null)
  useEffect(() => {
    let alive = true
    api<AdminUserDetail>('GET', '/api/admin/users/' + user.id)
      .then((d) => {
        if (alive) setDetail(d)
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [user.id])

  const sessionsN = detail?.open_sessions ?? user.open_sessions
  const tokensN = detail?.active_tokens ?? fallbackTokens
  const loginsN = detail?.active_logins
  const forwardsN = detail?.open_forwards
  const codeN = detail?.open_code

  return (
    <ul className="admin-impact-list">
      <li>{loginsN !== undefined ? t('admin.impact.loginsCount', { n: loginsN }) : t('admin.impact.logins')}</li>
      <li>{t('admin.impact.sessionsCount', { n: sessionsN })}</li>
      <li>
        {forwardsN !== undefined || codeN !== undefined
          ? t('admin.impact.forwardsCodeCount', { forwards: forwardsN ?? 0, code: codeN ?? 0 })
          : t('admin.impact.forwardsCode')}
      </li>
      <li>{tokensN !== undefined ? t('admin.impact.tokensCount', { n: tokensN }) : t('admin.impact.tokens')}</li>
    </ul>
  )
}

function DisableUserDialog({
  user,
  fallbackTokens,
  onClose,
  onDone,
}: {
  user: AdminUser
  fallbackTokens?: number
  onClose: () => void
  onDone: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api('PUT', '/api/admin/users/' + user.id, { disabled: true })
      onDone()
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={t('admin.disable')} onClose={() => !busy && onClose()} busy={busy} icon={<UserX size={18} />} tone="danger">
      <p className="lead">{t('admin.disableConfirm', { name: user.display_name || user.username })}</p>
      <UserAccessImpactList user={user} fallbackTokens={fallbackTokens} />
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
        <button type="button" className="btn btn-danger" disabled={busy} onClick={() => void submit()}>
          {busy ? t('common.processing') : t('admin.disable')}
        </button>
      </div>
    </Dialog>
  )
}

function ResetDialog({
  user,
  fallbackTokens,
  onClose,
  onDone,
}: {
  user: AdminUser
  fallbackTokens?: number
  onClose: () => void
  onDone?: () => void
}) {
  const toast = useToast()
  const [pw, setPw] = useState('')
  const [mustChange, setMustChange] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    try {
      await api('POST', `/api/admin/users/${user.id}/password`, { password: pw, must_change: mustChange })
      toast(t('settings.saved'))
      onDone?.() // (the row as it is now: a password where there was none)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={t('admin.resetPassword')} onClose={onClose} busy={busy} guard={!!pw} icon={<KeyRound size={18} />}>
      <form className="form" onSubmit={submit}>
        <p className="lead">{t('admin.resetPasswordBody', { name: user.display_name || user.username })}</p>
        <UserAccessImpactList user={user} fallbackTokens={fallbackTokens} />
        <Field label={t('settings.newPassword')} htmlFor="rp-pw" hint={t('setup.passwordHint')} error={error}>
          <input id="rp-pw" className="input" type="password" autoComplete="new-password" minLength={8} value={pw} onChange={(e) => setPw(e.target.value)} required />
        </Field>
        <label className="check">
          <input type="checkbox" checked={mustChange} onChange={(e) => setMustChange(e.target.checked)} />
          <span>{t('admin.mustChange')}</span>
        </label>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy}>{t('admin.resetPassword')}</button>
        </div>
      </form>
    </Dialog>
  )
}

type AuditKind = '' | 'account' | 'hosts' | 'sessions' | 'agents' | 'settings' | 'other'
const AUDIT_KINDS: AuditKind[] = ['', 'account', 'hosts', 'sessions', 'agents', 'settings', 'other']
type AuditFilter = { user: number; kind: AuditKind; fromDate: string; toDate: string }
const EMPTY_AUDIT_FILTER: AuditFilter = { user: 0, kind: '', fromDate: '', toDate: '' }

function auditQueryParams(f: AuditFilter, before?: number): URLSearchParams {
  const q = new URLSearchParams()
  if (before) q.set('before', String(before))
  if (f.user) q.set('user', String(f.user))
  if (f.kind) q.set('kind', f.kind)
  const { from, to } = dateRangeBounds(f.fromDate, f.toDate)
  if (from) q.set('from', String(from))
  if (to) q.set('to', String(to))
  return q
}

type AdminAuditTab = 'audit' | 'refusals' | 'fallbacks'

function initialAdminAuditTab(): AdminAuditTab {
  try {
    const tab = new URLSearchParams(location.search).get('tab')
    if (tab === 'refusals') return 'refusals'
    if (tab === 'fallbacks') return 'fallbacks'
  } catch {
    // ignore
  }
  return 'audit'
}

interface FallbackFilter {
  agent: string
  rule: string
}

const EMPTY_FALLBACK_FILTER: FallbackFilter = { agent: '', rule: '' }

function fallbackQueryParams(f: FallbackFilter): URLSearchParams {
  const q = new URLSearchParams()
  if (f.agent) q.set('agent', f.agent)
  if (f.rule) q.set('rule', f.rule)
  return q
}

function fallbackRuleLabel(rule: string): string {
  const key = `admin.fallbacks.rule.${rule}`
  if (hasKey(key)) return t(key as Parameters<typeof t>[0])
  return t('admin.fallbacks.rule.other')
}

export function formatDiagnosticAgentName(agent?: string): string {
  const raw = (agent ?? '').trim()
  if (!raw) return '—'
  switch (raw.toLowerCase()) {
    case 'claude':
    case 'claude-code':
    case 'claude_code':
      return 'Claude Code'
    case 'codex':
      return 'Codex'
    case 'agy':
    case 'antigravity':
      return 'Antigravity'
    case 'devin':
      return 'Devin'
    case 'opencode':
      return 'OpenCode'
    case 'gemini':
      return 'Gemini'
    case 'pi':
      return 'pi'
    default:
      return raw
  }
}

function formatFallbackAgent(r: Pick<ScreenFallbackSummary, 'agent' | 'agent_version'>, includeVersion = true): string {
  if (!r.agent) return '—'
  const name = formatDiagnosticAgentName(r.agent)
  return includeVersion && r.agent_version ? `${name} ${r.agent_version}` : name
}

function formatDiagnosticTime(iso?: string): string {
  if (!iso) return '—'
  const ms = Date.parse(iso)
  if (!Number.isFinite(ms)) return '—'
  return shortDateTime(Math.floor(ms / 1000))
}

const REFUSAL_REASON_ALIAS: Record<string, string> = {
  missing_instance_id: 'missing_call_id',
  instance_ambiguous: 'ambiguous_call_id',
  multiple_candidates: 'ambiguous_call_id',
  pane_not_in_session: 'pane_moved',
  pane_gone: 'pane_moved',
  no_claude_process: 'agent_changed',
  not_in_front: 'agent_changed',
  occupant_changed: 'agent_changed',
  session_changed: 'agent_changed',
  not_claude: 'agent_changed',
  no_dialog: 'not_waiting',
  alert_gone: 'not_waiting',
  typed_check_failed: 'typed_not_sent',
  herdr_busy: 'busy',
  ssh_channels_busy: 'busy',
  agent_busy: 'busy',
  restarting: 'busy',
  herdr_error: 'herdr_unavailable',
  not_allowed: 'approval_terminal_only',
  check_failed: 'cannot_verify',
  prompt_unverifiable: 'cannot_verify',
  log_unavailable: 'log_unreadable',
  log_rotated: 'log_unreadable',
  too_many_logs: 'log_unreadable',
  instance_not_found: 'log_unreadable',
  subagent_instance_not_found: 'log_unreadable',
  semantic_unavailable: 'agent_unverified',
  locate_unreadable: 'agent_unverified',
  not_located: 'agent_unverified',
  enter_not_taken: 'send_failed',
  host_error: 'send_failed',
  dialog_open: 'terminal_state_busy',
  draft: 'terminal_state_busy',
  box_draft: 'terminal_state_busy',
  agent_waiting: 'terminal_state_busy',
  own_draft_corrald_outdated: 'terminal_state_busy',
  refused: 'unsupported',
}

function canonicalRefusalReason(reason?: string): string {
  const raw = (reason ?? '').trim().toLowerCase()
  if (!raw) return ''
  return REFUSAL_REASON_ALIAS[raw] ?? raw
}

function humanizeUnknownCode(code: string): string {
  const words = code.trim().replace(/[_-]+/g, ' ').replace(/\s+/g, ' ')
  if (!words) return ''
  return words.charAt(0).toUpperCase() + words.slice(1)
}

export function refusalReasonLabel(reason?: string): string {
  const canonical = canonicalRefusalReason(reason)
  if (!canonical) return t('admin.refusals.reason.other')
  const key = `admin.refusals.reason.${canonical}`
  if (hasKey(key)) return t(key as Parameters<typeof t>[0])
  const humanized = humanizeUnknownCode(reason ?? '')
  return humanized ? t('admin.refusals.reason.unknown', { label: humanized }) : t('admin.refusals.reason.other')
}

export function buildRefusalReasonDisplayMap(reasons: string[]): Record<string, string> {
  const labels = new Map<string, string>()
  const counts = new Map<string, number>()
  for (const r of reasons) {
    if (labels.has(r)) continue
    const lbl = refusalReasonLabel(r)
    labels.set(r, lbl)
    counts.set(lbl, (counts.get(lbl) ?? 0) + 1)
  }
  const out: Record<string, string> = {}
  for (const [r, lbl] of labels) {
    out[r] = (counts.get(lbl) ?? 0) > 1 ? `${lbl} (${r})` : lbl
  }
  return out
}

export function refusalReasonDesc(reason?: string): string {
  const canonical = canonicalRefusalReason(reason)
  if (canonical) {
    const key = `admin.refusals.reasonDesc.${canonical}`
    if (hasKey(key)) return t(key as Parameters<typeof t>[0])
  }
  return t('admin.refusals.reasonDesc.other')
}

export function formatRefusalKeysSent(keysSent?: number, reason?: string): string {
  const n = keysSent ?? 0
  if (n <= 0 && canonicalRefusalReason(reason) === 'corrald_unknown_result') {
    return t('admin.refusals.keysSentUnknown')
  }
  if (n <= 0) return t('admin.refusals.keysSentZero')
  return t('admin.refusals.keysSentPartial', { n })
}

export function formatRefusalKeysCell(keysSent?: number, reason?: string): string {
  const n = keysSent ?? 0
  if (n <= 0 && canonicalRefusalReason(reason) === 'corrald_unknown_result') return '?'
  return String(n)
}

function sortFallbackCounts(counts: Record<string, number> | undefined): [string, number][] {
  return Object.entries(counts ?? {}).sort((x, y) => y[1] - x[1] || x[0].localeCompare(y[0]))
}

function formatRefusalStage(r: ReplyRefusalRecord): string {
  switch (r.stage) {
    case 'before_key':
      return t('admin.refusals.stage.before_key', { n: r.key_index || 1 })
    case 'after_key':
      return t('admin.refusals.stage.after_key', { n: r.key_index || 1 })
    case 'before_enter':
      return t('admin.refusals.stage.before_enter')
    case 'before_text':
      return t('admin.refusals.stage.before_text')
    default:
      return t('admin.refusals.stage.pre_submit')
  }
}

interface RefusalFilter {
  reason: string
  host: string
  agent: string
}

const EMPTY_REFUSAL_FILTER: RefusalFilter = { reason: '', host: '', agent: '' }

function refusalQueryParams(f: RefusalFilter): URLSearchParams {
  const q = new URLSearchParams()
  if (f.reason) q.set('reason', f.reason)
  if (f.host) q.set('host', f.host)
  if (f.agent) q.set('agent', f.agent)
  return q
}

function formatRefusalAgent(r: ReplyRefusalRecord, includeVersion = true): string {
  if (!r.agent) return '—'
  const name = formatDiagnosticAgentName(r.agent)
  return includeVersion && r.agent_version ? `${name} ${r.agent_version}` : name
}

function formatRefusalSize(r: ReplyRefusalRecord): string {
  const cols = r.cols ?? 0
  const rows = r.rows ?? 0
  if (cols <= 0 && rows <= 0) return '—'
  return `${cols} × ${rows}`
}

export function AdminAuditPage() {
  const toast = useToast()
  const [auditTab, setAuditTab] = useState<AdminAuditTab>(initialAdminAuditTab)
  const auditTabTitle =
    auditTab === 'refusals'
      ? t('admin.auditTabRefusals')
      : auditTab === 'fallbacks'
        ? t('admin.auditTabFallbacks')
        : t('admin.audit')
  useEffect(() => {
    setScopedLocationTitle('admin', auditTabTitle)
  }, [auditTabTitle])
  useEffect(() => () => setScopedLocationTitle('admin', null), [])
  const lastUrlTabRef = useRef<AdminAuditTab>(initialAdminAuditTab())
  const switchAuditTab = (next: AdminAuditTab) => {
    setAuditTab(next)
    lastUrlTabRef.current = next
    const q = new URLSearchParams(location.search)
    if (next === 'audit') q.delete('tab')
    else q.set('tab', next)
    const qs = q.toString()
    const target = location.pathname + (qs ? '?' + qs : '') + location.hash
    if (target !== location.pathname + location.search + location.hash) {
      navigate(target, true, history.state ?? null)
    }
  }
  useEffect(() => {
    const syncTabFromUrl = () => {
      const next = initialAdminAuditTab()
      if (next !== lastUrlTabRef.current) {
        lastUrlTabRef.current = next
        setAuditTab(next)
      }
    }
    const offNav = onNavigate(syncTabFromUrl)
    const offOpen = onOpenRequest(syncTabFromUrl)
    return () => {
      offNav()
      offOpen()
    }
  }, [])
  const [refusals, setRefusals] = useState<AdminReplyRefusalsResponse | null>(null)
  const [refusalsFailed, setRefusalsFailed] = useState(false)
  const [refusalsLoading, setRefusalsLoading] = useState(false)
  const [selRefusal, setSelRefusal] = useState<number | null>(null)
  const [refusalFilter, setRefusalFilter] = useState<RefusalFilter>(EMPTY_REFUSAL_FILTER)
  const [refusalFilterMeta, setRefusalFilterMeta] = useState<{ hosts: string[]; agents: string[]; by_reason: Record<string, number> }>({
    hosts: [],
    agents: [],
    by_reason: {},
  })
  const [confirmClearRefusals, setConfirmClearRefusals] = useState(false)
  const [exportingRefusalId, setExportingRefusalId] = useState<number | null>(null)
  const refusalGen = useRef(0)
  const refusalsRef = useRef<AdminReplyRefusalsResponse | null>(null)
  const refusalFilterRef = useRef<RefusalFilter>(EMPTY_REFUSAL_FILTER)
  refusalFilterRef.current = refusalFilter
  const refusalsCtlRef = useRef<LoadRetryController | null>(null)
  const loadRefusals = (f = refusalFilterRef.current) => {
    refusalFilterRef.current = f
    setRefusalsFailed(false)
    refusalsCtlRef.current?.reload()
  }
  const retryRefusals = () => {
    setRefusalsFailed(false)
    refusalsCtlRef.current?.retryNow()
  }
  const narrowRefusals = (next: RefusalFilter) => {
    refusalFilterRef.current = next
    refusalsRef.current = null
    setSelRefusal(null)
    setRefusalFilter(next)
    setRefusals(null)
    setRefusalsFailed(false)
    loadRefusals(next)
  }
  const clearAllRefusals = async () => {
    await api('DELETE', '/api/admin/reply-refusals')
    setSelRefusal(null)
    setConfirmClearRefusals(false)
    setRefusalFilterMeta({ hosts: [], agents: [], by_reason: {} })
    refusalsRef.current = null
    setRefusals(null)
    setRefusalsFailed(false)
    refusalFilterRef.current = EMPTY_REFUSAL_FILTER
    setRefusalFilter(EMPTY_REFUSAL_FILTER)
    toast(t('admin.refusals.cleared'))
    loadRefusals(EMPTY_REFUSAL_FILTER)
  }
  const downloadRefusalFixture = async (r: ReplyRefusalRecord) => {
    if (exportingRefusalId !== null) return
    setExportingRefusalId(r.id)
    const sentAt = authGen()
    const endDownload = beginActiveDownload()
    try {
      const res = await fetch(`/api/admin/reply-refusals/${r.id}/export`, { credentials: 'same-origin' })
      if (!res.ok) {
        if (res.status === 401) unauthorized(sentAt)
        toast(t('admin.refusals.downloadFailed'), true)
        return
      }
      const disp = res.headers.get('Content-Disposition') ?? ''
      const m = /filename="([^"]+)"/.exec(disp)
      const name = m ? m[1] : `refusal-${r.id}-${r.reason || 'case'}-input.json`
      const blob = await res.blob()
      const saved = await saveFile(name, blob)
      if (saved.how === 'cancelled') return
      if (saved.how === 'failed') {
        toast(t('admin.refusals.downloadFailed'), true)
        return
      }
      toast(t('admin.refusals.downloadDone', { name: saved.how === 'saved' ? saved.as : name }))
    } catch {
      toast(t('admin.refusals.downloadFailed'), true)
    } finally {
      endDownload()
      setExportingRefusalId(null)
    }
  }
  useEffect(() => {
    if (auditTab !== 'refusals') return
    let mine = 0
    const ctl = createLoadRetryController<AdminReplyRefusalsResponse>({
      load: (signal) => {
        mine = ++refusalGen.current
        setRefusalsLoading(true)
        const q = refusalQueryParams(refusalFilterRef.current)
        return api<AdminReplyRefusalsResponse>('GET', '/api/admin/reply-refusals' + (q.toString() ? '?' + q : ''), undefined, {
          timeoutMs: 15000,
          signal,
          noEarlyRetry: true,
        })
      },
      hasData: () => refusalsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (mine !== refusalGen.current) return
        if (!res || typeof res !== 'object' || !Array.isArray(res.records)) throw new Error('invalid refusals payload')
        refusalsRef.current = res
        setRefusals(res)
        setRefusalFilterMeta({ hosts: res.hosts ?? [], agents: res.agents ?? [], by_reason: res.by_reason ?? {} })
        setRefusalsFailed(false)
      },
      onError: () => {
        if (mine === refusalGen.current) setRefusalsFailed(true)
      },
      onSettled: () => {
        if (mine === refusalGen.current) setRefusalsLoading(false)
      },
    })
    refusalsCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (refusalsCtlRef.current === ctl) refusalsCtlRef.current = null
    }
  }, [auditTab])
  const [fallbacks, setFallbacks] = useState<AdminScreenFallbacksResponse | null>(null)
  const [fallbacksFailed, setFallbacksFailed] = useState(false)
  const [fallbacksLoading, setFallbacksLoading] = useState(false)
  const [selFallback, setSelFallback] = useState<string | null>(null)
  const selFallbackRef = useRef<string | null>(null)
  const setSelFallbackSync = (hash: string | null) => {
    selFallbackRef.current = hash
    setSelFallback(hash)
  }
  const [openFallbacks, setOpenFallbacks] = useState<string[]>([])
  const openFallbacksRef = useRef<string[]>([])
  const [fallbackFilter, setFallbackFilter] = useState<FallbackFilter>(EMPTY_FALLBACK_FILTER)
  const [fallbackFilterMeta, setFallbackFilterMeta] = useState<{ agents: string[]; by_rule: Record<string, number> }>({ agents: [], by_rule: {} })
  const [fallbackDetailsMap, setFallbackDetailsMap] = useState<Record<string, ScreenFallbackDetail>>({})
  const fallbackDetailsMapRef = useRef<Record<string, ScreenFallbackDetail>>({})
  const prevFallbackSummaryRef = useRef<Map<string, { last_seen_at: string; hit_count: number }>>(new Map())
  const fallbackRuleSelectRef = useRef<HTMLSelectElement>(null)
  const lastFocusedRuleChipRef = useRef<string | null>(null)
  const [fallbackDetailLoading, setFallbackDetailLoading] = useState<Record<string, boolean>>({})
  const [fallbackDetailFailed, setFallbackDetailFailed] = useState<Record<string, boolean>>({})
  const [confirmClearFallbacks, setConfirmClearFallbacks] = useState(false)
  const [exportingFallbackHash, setExportingFallbackHash] = useState<string | null>(null)
  const fallbackGen = useRef(0)
  const fallbackDetailEpoch = useRef(0)
  const fallbackDetailGen = useRef<Record<string, number>>({})
  const loadFallbackDetail = async (hash: string, force = false) => {
    if (!hash) return
    if (!force && fallbackDetailsMapRef.current[hash] && !fallbackDetailFailed[hash]) return
    const epoch = fallbackDetailEpoch.current
    const mine = (fallbackDetailGen.current[hash] ?? 0) + 1
    fallbackDetailGen.current[hash] = mine
    setFallbackDetailLoading((prev) => ({ ...prev, [hash]: true }))
    setFallbackDetailFailed((prev) => ({ ...prev, [hash]: false }))
    try {
      const det = await api<ScreenFallbackDetail>('GET', `/api/admin/screen-fallbacks/${encodeURIComponent(hash)}`)
      if (fallbackDetailEpoch.current !== epoch || fallbackDetailGen.current[hash] !== mine) return
      fallbackDetailsMapRef.current = { ...fallbackDetailsMapRef.current, [hash]: det }
      setFallbackDetailsMap((prev) => ({ ...prev, [hash]: det }))
      setFallbackDetailFailed((prev) => ({ ...prev, [hash]: false }))
    } catch {
      if (fallbackDetailEpoch.current !== epoch || fallbackDetailGen.current[hash] !== mine) return
      setFallbackDetailFailed((prev) => ({ ...prev, [hash]: true }))
    } finally {
      if (fallbackDetailEpoch.current === epoch && fallbackDetailGen.current[hash] === mine) {
        setFallbackDetailLoading((prev) => ({ ...prev, [hash]: false }))
      }
    }
  }
  const fallbacksRef = useRef<AdminScreenFallbacksResponse | null>(null)
  const fallbackFilterRef = useRef<FallbackFilter>(EMPTY_FALLBACK_FILTER)
  fallbackFilterRef.current = fallbackFilter
  const fallbackRefreshDetailsRef = useRef(false)
  const fallbacksCtlRef = useRef<LoadRetryController | null>(null)
  const applyFallbacksResponse = (res: AdminScreenFallbacksResponse, refreshDetails: boolean) => {
      fallbacksRef.current = res
      setFallbacks(res)
      setFallbackFilterMeta({ agents: res.agents ?? [], by_rule: res.by_rule ?? {} })
      setFallbacksFailed(false)

      // Always bump the detail epoch on list replacement so stale in-flight
      // detail responses from an older list version are discarded.
      fallbackDetailEpoch.current += 1
      const presentByHash = new Map(res.records.map((x) => [x.shape_hash, x]))
      const latestSel = selFallbackRef.current && presentByHash.has(selFallbackRef.current) ? selFallbackRef.current : null
      if (selFallbackRef.current !== latestSel) setSelFallbackSync(latestSel)
      const keptOpen = openFallbacksRef.current.filter((h) => presentByHash.has(h))
      if (keptOpen.length !== openFallbacksRef.current.length) {
        openFallbacksRef.current = keptOpen
        setOpenFallbacks(keptOpen)
      }

      const staleHashes = new Set<string>()
      const nextDetails: Record<string, ScreenFallbackDetail> = refreshDetails ? {} : { ...fallbackDetailsMapRef.current }
      for (const rec of res.records) {
        const cached = nextDetails[rec.shape_hash]
        const prevSum = prevFallbackSummaryRef.current.get(rec.shape_hash)
        const changed =
          refreshDetails ||
          (cached !== undefined && (cached.last_seen_at !== rec.last_seen_at || cached.hit_count !== rec.hit_count)) ||
          (prevSum !== undefined && (prevSum.last_seen_at !== rec.last_seen_at || prevSum.hit_count !== rec.hit_count))
        if (changed) {
          staleHashes.add(rec.shape_hash)
          delete nextDetails[rec.shape_hash]
        }
        prevFallbackSummaryRef.current.set(rec.shape_hash, {
          last_seen_at: rec.last_seen_at,
          hit_count: rec.hit_count,
        })
      }
      fallbackDetailsMapRef.current = nextDetails
      setFallbackDetailsMap(nextDetails)
      setFallbackDetailLoading({})
      if (refreshDetails) {
        setFallbackDetailFailed({})
      } else if (staleHashes.size > 0) {
        setFallbackDetailFailed((prev) => {
          const next = { ...prev }
          for (const h of staleHashes) delete next[h]
          return next
        })
      }

      const visible = new Set<string>(keptOpen)
      if (latestSel) visible.add(latestSel)
      for (const h of visible) {
        if (refreshDetails || staleHashes.has(h) || !nextDetails[h]) {
          void loadFallbackDetail(h, true)
        }
      }
  }
  const applyFallbacksResponseRef = useRef(applyFallbacksResponse)
  applyFallbacksResponseRef.current = applyFallbacksResponse
  const loadFallbacks = (f = fallbackFilterRef.current, refreshDetails = false) => {
    fallbackFilterRef.current = f
    fallbackRefreshDetailsRef.current = refreshDetails
    setFallbacksFailed(false)
    fallbacksCtlRef.current?.reload()
  }
  const retryFallbacks = (refreshDetails = false) => {
    fallbackRefreshDetailsRef.current = refreshDetails
    setFallbacksFailed(false)
    fallbacksCtlRef.current?.retryNow()
  }
  const narrowFallbacks = (next: FallbackFilter) => {
    fallbackFilterRef.current = next
    fallbacksRef.current = null
    setFallbackFilter(next)
    setFallbacks(null)
    setFallbacksFailed(false)
    loadFallbacks(next)
  }
  const selectFallback = (hash: string | null) => {
    setSelFallbackSync(hash)
    if (hash) void loadFallbackDetail(hash)
  }
  const toggleFallbackOpen = (hash: string, isOpen: boolean) => {
    const cur = openFallbacksRef.current
    const has = cur.includes(hash)
    if (isOpen !== has) {
      const next = isOpen ? [...cur, hash] : cur.filter((x) => x !== hash)
      openFallbacksRef.current = next
      setOpenFallbacks(next)
    }
    if (isOpen) void loadFallbackDetail(hash)
  }
  const clearAllFallbacks = async () => {
    await api('DELETE', '/api/admin/screen-fallbacks')
    fallbackDetailEpoch.current += 1
    setSelFallbackSync(null)
    openFallbacksRef.current = []
    setOpenFallbacks([])
    fallbackDetailsMapRef.current = {}
    prevFallbackSummaryRef.current.clear()
    setFallbackDetailsMap({})
    setFallbackDetailFailed({})
    setFallbackDetailLoading({})
    setFallbackFilterMeta({ agents: [], by_rule: {} })
    fallbacksRef.current = null
    setFallbacks(null)
    setFallbacksFailed(false)
    setConfirmClearFallbacks(false)
    fallbackFilterRef.current = EMPTY_FALLBACK_FILTER
    setFallbackFilter(EMPTY_FALLBACK_FILTER)
    toast(t('admin.fallbacks.cleared'))
    loadFallbacks(EMPTY_FALLBACK_FILTER, true)
  }
  const exportFallbackJson = async (r: ScreenFallbackSummary) => {
    if (exportingFallbackHash !== null) return
    setExportingFallbackHash(r.shape_hash)
    const sentAt = authGen()
    const endDownload = beginActiveDownload()
    try {
      const res = await fetch(`/api/admin/screen-fallbacks/${encodeURIComponent(r.shape_hash)}/export`, { credentials: 'same-origin' })
      if (!res.ok) {
        if (res.status === 401) unauthorized(sentAt)
        toast(t('admin.fallbacks.exportFailed'), true)
        return
      }
      const disp = res.headers.get('Content-Disposition') ?? ''
      const m = /filename="([^"]+)"/.exec(disp)
      const name = m ? m[1] : `screen-fallback-${r.agent || 'unknown'}-${r.rule || 'other'}-${r.shape_hash}.json`
      const blob = await res.blob()
      const saved = await saveFile(name, blob)
      if (saved.how === 'cancelled') return
      if (saved.how === 'failed') {
        toast(t('admin.fallbacks.exportFailed'), true)
        return
      }
      toast(t('admin.fallbacks.exportDone', { name: saved.how === 'saved' ? saved.as : name }))
    } catch {
      toast(t('admin.fallbacks.exportFailed'), true)
    } finally {
      endDownload()
      setExportingFallbackHash(null)
    }
  }
  useEffect(() => {
    if (auditTab !== 'fallbacks') return
    let mine = 0
    let reqRefreshDetails = false
    const ctl = createLoadRetryController<AdminScreenFallbacksResponse>({
      load: (signal) => {
        mine = ++fallbackGen.current
        reqRefreshDetails = fallbackRefreshDetailsRef.current
        fallbackRefreshDetailsRef.current = false
        setFallbacksLoading(true)
        const q = fallbackQueryParams(fallbackFilterRef.current)
        return api<AdminScreenFallbacksResponse>('GET', '/api/admin/screen-fallbacks' + (q.toString() ? '?' + q : ''), undefined, {
          timeoutMs: 15000,
          signal,
          noEarlyRetry: true,
        })
      },
      hasData: () => fallbacksRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (mine !== fallbackGen.current) return
        if (!res || typeof res !== 'object' || !Array.isArray(res.records)) throw new Error('invalid fallbacks payload')
        applyFallbacksResponseRef.current(res, reqRefreshDetails)
      },
      onError: () => {
        if (mine === fallbackGen.current) setFallbacksFailed(true)
      },
      onSettled: () => {
        if (mine === fallbackGen.current) setFallbacksLoading(false)
      },
    })
    fallbacksCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (fallbacksCtlRef.current === ctl) fallbacksCtlRef.current = null
    }
  }, [auditTab])
  const [entries, setEntries] = useState<AuditEntry[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [more, setMore] = useState(true)
  const [loading, setLoading] = useState(false)
  const [exporting, setExporting] = useState(false)
  // Narrowed (pages-1105 3.2) by who did it, the kind of action, and the date
  // range; the gateway narrows the whole log. A new choice starts the list
  // again: what an older one was still reading is dropped when it comes.
  const [filter, setFilter] = useState<AuditFilter>(() => {
    const rawUser = Number(new URLSearchParams(location.search).get('user') || '0')
    return { ...EMPTY_AUDIT_FILTER, user: Number.isInteger(rawUser) && rawUser > 0 ? rawUser : 0 }
  })
  const [users, setUsers] = useState<AdminUser[]>([])
  const auditUsersLoadedRef = useRef(false)
  useEffect(() => {
    const ctl = createLoadRetryController<AdminUser[]>({
      load: (signal) => api<AdminUser[]>('GET', '/api/admin/users', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => auditUsersLoadedRef.current,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (list) => {
        if (!Array.isArray(list)) throw new Error('invalid users payload')
        auditUsersLoadedRef.current = true
        setUsers(list)
      },
      onError: () => {},
    })
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => unbind()
  }, [])
  const busy = useRef(false)
  const gen = useRef(0)
  const entriesRef = useRef<AuditEntry[] | null>(null)
  const filterRef = useRef<AuditFilter>(filter)
  filterRef.current = filter
  const auditCtlRef = useRef<LoadRetryController | null>(null)
  const load = async (before?: number, f = filterRef.current) => {
    if (!before) {
      filterRef.current = f
      setFailed(false)
      auditCtlRef.current?.reload()
      return
    }
    if (busy.current) return
    busy.current = true
    setLoading(true)
    const mine = ++gen.current
    try {
      const q = auditQueryParams(f, before)
      const rows = await api<AuditEntry[]>('GET', '/api/admin/audit' + (q.toString() ? '?' + q : ''))
      if (mine !== gen.current) return
      setEntries((prev) => {
        const next = !prev ? rows : [...prev, ...rows.filter((e) => !new Set(prev.map((x) => x.id)).has(e.id))]
        entriesRef.current = next
        return next
      })
      setMore(rows.length === 100)
      setFailed(false)
    } catch (e) {
      if (mine !== gen.current) return
      toast(errorText(e), true)
    } finally {
      if (mine === gen.current) {
        busy.current = false
        setLoading(false)
      }
    }
  }
  const narrow = (f: AuditFilter) => {
    filterRef.current = f
    entriesRef.current = null
    setFilter(f)
    setEntries(null)
    setFailed(false)
    void load(undefined, f)
  }
  const filtered = filter.user !== 0 || filter.kind !== '' || filter.fromDate !== '' || filter.toDate !== ''
  const exportCsv = async () => {
    if (exporting) return
    setExporting(true)
    const sentAt = authGen()
    const endDownload = beginActiveDownload()
    try {
      const q = auditQueryParams(filter)
      const res = await fetch('/api/admin/audit/export' + (q.toString() ? '?' + q : ''), { credentials: 'same-origin' })
      if (!res.ok) {
        if (res.status === 401) unauthorized(sentAt)
        const body = await res.json().catch(() => null) as { error?: string } | null
        if (body?.error === 'export_busy') {
          toast(t('error.export_busy'), true)
        } else {
          toast(t('audit.exportFailed'), true)
        }
        return
      }
      const truncated = res.headers.get('X-Corral-Audit-Truncated') === 'true'
      const limit = Number(res.headers.get('X-Corral-Audit-Limit') || '100000')
      const blob = await res.blob()
      const name = auditExportFilename(filter.fromDate, filter.toDate)
      const saved = await saveFile(name, blob)
      if (saved.how === 'cancelled') return
      if (saved.how === 'failed') {
        toast(t('audit.exportFailed'), true)
        return
      }
      if (truncated) {
        toast(t('audit.exportTruncated', { limit }), true)
      } else if (saved.how === 'saved') {
        toast(t('file.saved', { name: saved.as }))
      } else if (saved.how === 'shared') {
        toast(t('audit.exportShared', { name }))
      } else {
        toast(t('audit.exportStarted', { name }))
      }
    } catch {
      toast(t('audit.exportFailed'), true)
    } finally {
      endDownload()
      setExporting(false)
    }
  }
  useEffect(() => {
    let mine = 0
    const ctl = createLoadRetryController<AuditEntry[]>({
      load: (signal) => {
        mine = ++gen.current
        busy.current = true
        setLoading(true)
        const q = auditQueryParams(filterRef.current)
        return api<AuditEntry[]>('GET', '/api/admin/audit' + (q.toString() ? '?' + q : ''), undefined, {
          timeoutMs: 15000,
          signal,
          noEarlyRetry: true,
        })
      },
      hasData: () => entriesRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (rows) => {
        if (mine !== gen.current) return
        if (!Array.isArray(rows)) throw new Error('invalid audit payload')
        entriesRef.current = rows
        setEntries(rows)
        setMore(rows.length === 100)
        setFailed(false)
      },
      onError: () => {
        if (mine === gen.current) setFailed(true)
      },
      onSettled: () => {
        if (mine === gen.current) {
          busy.current = false
          setLoading(false)
        }
      },
    })
    auditCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (auditCtlRef.current === ctl) auditCtlRef.current = null
    }
  }, [])
  const hosts = useMemo(() => sessionHosts(entries ?? []), [entries])
  const desk = useDeskPages()
  const [sel, setSel] = useState<number | null>(null)
  const pageEl = useRef<HTMLElement>(null)
  const activeTabRef = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    activeTabRef.current?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  }, [auditTab, fallbacks?.total, refusals?.total])
  const auditTabsBar = (isDesk: boolean) => (
    <div className={isDesk ? 'admin-users-tabs is-desk' : 'admin-users-tabs'} role="tablist" aria-label={t('admin.audit')}>
      <button
        ref={auditTab === 'audit' ? activeTabRef : undefined}
        type="button"
        role="tab"
        aria-selected={auditTab === 'audit'}
        className={'admin-users-tab' + (auditTab === 'audit' ? ' is-active' : '')}
        onClick={() => switchAuditTab('audit')}
      >
        <span>{t('admin.auditTabLog')}</span>
      </button>
      <button
        ref={auditTab === 'refusals' ? activeTabRef : undefined}
        type="button"
        role="tab"
        aria-selected={auditTab === 'refusals'}
        className={'admin-users-tab' + (auditTab === 'refusals' ? ' is-active' : '')}
        onClick={() => switchAuditTab('refusals')}
      >
        <span>{t('admin.auditTabRefusals')}</span>
        {refusals && <span className="admin-users-tab-n tnum">{refusals.total ?? refusals.records.length}</span>}
      </button>
      <button
        ref={auditTab === 'fallbacks' ? activeTabRef : undefined}
        type="button"
        role="tab"
        aria-selected={auditTab === 'fallbacks'}
        className={'admin-users-tab' + (auditTab === 'fallbacks' ? ' is-active' : '')}
        onClick={() => switchAuditTab('fallbacks')}
      >
        <span>{t('admin.auditTabFallbacks')}</span>
        {fallbacks && <span className="admin-users-tab-n tnum">{fallbacks.total ?? fallbacks.records.length}</span>}
      </button>
    </div>
  )
  const refusalFiltered = refusalFilter.reason !== '' || refusalFilter.host !== '' || refusalFilter.agent !== ''
  const refusalUserLabel = (r: ReplyRefusalRecord): string => {
    if (!r.user_id) return '—'
    const u = users.find((x) => x.id === r.user_id)
    return u ? formatParen(`#${r.user_id}`, u.username) : `#${r.user_id}`
  }
  const refusalErrorLabel = (r: ReplyRefusalRecord): string => {
    if (r.error_code && r.error_message) return `${r.error_code} (${r.error_message})`
    return r.error_code || r.error_message || '—'
  }
  const refusalMetaList = (r: ReplyRefusalRecord): [string, string][] => {
    const items: [string, string][] = [
      [t('audit.time'), formatDateTime(Date.parse(r.at))],
      [t('admin.refusals.agent'), formatRefusalAgent(r, true)],
      [t('admin.refusals.host'), r.host_name || (r.host_id ? `#${r.host_id}` : '—')],
      [t('admin.refusals.user'), refusalUserLabel(r)],
      [t('admin.refusals.stage'), formatRefusalStage(r)],
      [t('admin.refusals.keysSent'), formatRefusalKeysSent(r.keys_sent, r.reason)],
    ]
    if (r.screen_source === 'gateway_cache') {
      items.push([t('admin.refusals.screenSource'), t('admin.refusals.screenFromCache')])
    }
    return items
  }
  const refusalTechMetaList = (r: ReplyRefusalRecord): [string, string, boolean?][] => [
    [t('admin.refusals.reasonCode'), r.reason || '—', true],
    [t('admin.refusals.errorResponse'), refusalErrorLabel(r), true],
    [t('admin.refusals.pane'), r.pane || '—', true],
    [t('admin.refusals.gate'), r.gate_type || '—', true],
    [t('admin.refusals.terminalSize'), formatRefusalSize(r), false],
    [t('admin.refusals.parserVersion'), `v${r.parser_version || 1}`, true],
  ]
  const refusalSummaryBox = (r: ReplyRefusalRecord) => (
    <div className="refusal-summary-box">
      <p className="refusal-summary-title">{refusalReasonLabel(r.reason)}</p>
      <p className="refusal-summary-desc">{refusalReasonDesc(r.reason)}</p>
    </div>
  )
  const refusalDetails = (r: ReplyRefusalRecord) => (
    <>
      <div className="refusal-actions">
        <button
          type="button"
          className="btn btn-sm"
          disabled={exportingRefusalId !== null}
          onClick={() => void downloadRefusalFixture(r)}
        >
          <Download size={14} />
          {exportingRefusalId === r.id ? t('admin.refusals.downloading') : t('admin.refusals.downloadFixture')}
        </button>
      </div>
      <details className="audit-raw refusal-tech">
        <summary>{t('admin.refusals.techDetails')}</summary>
        <dl className="refusal-tech-dl">
          {refusalTechMetaList(r).map(([k, v, isMono]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd className={isMono ? 'mono' : undefined}>{v}</dd>
            </div>
          ))}
        </dl>
      </details>
      {r.screen_text && (
        <details className="audit-raw">
          <summary>{t('admin.refusals.screenText')}</summary>
          <pre className="mono refusal-screen-pre">{r.screen_text}</pre>
        </details>
      )}
      {r.log_expected && (
        <details className="audit-raw">
          <summary>{t('admin.refusals.logExpected')}</summary>
          <pre className="mono">{JSON.stringify(r.log_expected, null, 2)}</pre>
        </details>
      )}
      {r.prompt_region && (
        <details className="audit-raw">
          <summary>{t('admin.refusals.promptRegion')}</summary>
          <pre className="mono">{r.prompt_region}</pre>
        </details>
      )}
      {r.prompt_struct && (
        <details className="audit-raw">
          <summary>{t('admin.refusals.promptStruct')}</summary>
          <pre className="mono">{JSON.stringify(r.prompt_struct, null, 2)}</pre>
        </details>
      )}
    </>
  )
  const refusalReasons = useMemo(
    () =>
      Object.entries(refusals?.by_reason ?? refusalFilterMeta.by_reason)
        .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
        .map(([k]) => k),
    [refusals, refusalFilterMeta],
  )
  const refusalReasonDisplay = useMemo(() => buildRefusalReasonDisplayMap(refusalReasons), [refusalReasons])
  const refusalFilterControls = (
    <>
      <select
        className="select"
        value={refusalFilter.reason}
        onChange={(e) => narrowRefusals({ ...refusalFilter, reason: e.target.value })}
        aria-label={t('admin.refusals.filterReason')}
      >
        <option value="">{t('admin.refusals.allReasons')}</option>
        {refusalReasons.map((k) => (
          <option key={k} value={k}>
            {refusalReasonDisplay[k] ?? refusalReasonLabel(k)}
          </option>
        ))}
      </select>
      <select
        className="select"
        value={refusalFilter.host}
        onChange={(e) => narrowRefusals({ ...refusalFilter, host: e.target.value })}
        aria-label={t('admin.refusals.filterHost')}
      >
        <option value="">{t('admin.refusals.allHosts')}</option>
        {(refusals?.hosts ?? refusalFilterMeta.hosts).map((h) => (
          <option key={h} value={h}>
            {h}
          </option>
        ))}
      </select>
      <select
        className="select"
        value={refusalFilter.agent}
        onChange={(e) => narrowRefusals({ ...refusalFilter, agent: e.target.value })}
        aria-label={t('admin.refusals.filterAgent')}
      >
        <option value="">{t('admin.refusals.allAgents')}</option>
        {(refusals?.agents ?? refusalFilterMeta.agents).map((a) => (
          <option key={a} value={a}>
            {formatDiagnosticAgentName(a)}
          </option>
        ))}
      </select>
    </>
  )
  const refusalByReason = refusals?.by_reason ?? refusalFilterMeta.by_reason
  const refusalReasonChips = Object.keys(refusalByReason).length > 0 && (
    <div className="page-tools refusal-chips">
      {Object.entries(refusalByReason)
        .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
        .map(([k, n]) => {
          const active = refusalFilter.reason === k
          const label = refusalReasonDisplay[k] ?? refusalReasonLabel(k)
          return (
            <button
              key={k}
              type="button"
              data-reason={k}
              className={'admin-sys-badge tnum refusal-chip fallback-chip' + (active ? ' is-active' : '')}
              aria-pressed={active}
              title={`${refusalReasonLabel(k)} (${k})`}
              onClick={() => narrowRefusals({ ...refusalFilter, reason: active ? '' : k })}
            >
              {label} · {n}
            </button>
          )
        })}
    </div>
  )
  const clearRefusalsDialog = confirmClearRefusals ? (
    <Confirm
      title={t('admin.refusals.clearTitle')}
      body={t('admin.refusals.clearBody')}
      confirm={t('admin.refusals.clear')}
      danger
      onClose={() => setConfirmClearRefusals(false)}
      onConfirm={clearAllRefusals}
    />
  ) : null
  const fallbackFiltered = fallbackFilter.agent !== '' || fallbackFilter.rule !== ''
  const fallbackRuleEntries = useMemo(
    () => sortFallbackCounts(fallbacks?.by_rule ?? fallbackFilterMeta.by_rule),
    [fallbacks, fallbackFilterMeta],
  )
  useEffect(() => {
    const focused = lastFocusedRuleChipRef.current
    if (!focused) return
    if (!fallbackRuleEntries.some(([k]) => k === focused)) {
      lastFocusedRuleChipRef.current = null
      if (!document.activeElement || document.activeElement === document.body) {
        fallbackRuleSelectRef.current?.focus()
      }
    }
  }, [fallbackRuleEntries])
  const fallbackAgentOptions = useMemo(() => {
    const base = fallbacks?.agents ?? fallbackFilterMeta.agents
    if (fallbackFilter.agent && !base.includes(fallbackFilter.agent)) {
      return [...base, fallbackFilter.agent]
    }
    return base
  }, [fallbacks, fallbackFilterMeta, fallbackFilter.agent])
  const fallbackUserLabel = (r: ScreenFallbackSummary): string => {
    if (!r.last_user_id) return '—'
    const u = users.find((x) => x.id === r.last_user_id)
    return u ? formatParen(`#${r.last_user_id}`, u.username) : `#${r.last_user_id}`
  }
  const fallbackMetaList = (r: ScreenFallbackSummary): [string, string, boolean?, boolean?][] => [
    [t('admin.fallbacks.agent'), formatFallbackAgent(r, true)],
    [t('admin.fallbacks.hits'), String(r.hit_count)],
    [t('admin.fallbacks.users'), r.user_count > 0 ? String(r.user_count) : '—'],
    [t('admin.fallbacks.lastUser'), fallbackUserLabel(r), false, true],
    [t('admin.fallbacks.lastHost'), r.last_host_name || (r.last_host_id ? `#${r.last_host_id}` : '—'), false, true],
    [t('admin.fallbacks.firstSeen'), formatDateTime(Date.parse(r.first_seen_at)), false, true],
    [t('admin.fallbacks.lastSeen'), formatDateTime(Date.parse(r.last_seen_at)), false, true],
  ]
  const fallbackTechMetaList = (r: ScreenFallbackSummary): [string, string, boolean?][] => [
    [t('admin.fallbacks.ruleCode'), r.rule || '—', true],
    [t('admin.fallbacks.shapeHash'), r.shape_hash, true],
    [t('admin.fallbacks.lines'), r.lines > 0 ? String(r.lines) : '—', false],
    [t('admin.fallbacks.failLine'), r.fail_line >= 0 ? `#${r.fail_line + 1}` : '—', false],
  ]
  const fallbackTechDetails = (r: ScreenFallbackSummary) => (
    <details className="audit-raw refusal-tech">
      <summary>{t('admin.refusals.techDetails')}</summary>
      <dl className="refusal-tech-dl">
        {fallbackTechMetaList(r).map(([k, v, isMono]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd className={isMono ? 'mono' : undefined}>{v}</dd>
          </div>
        ))}
      </dl>
    </details>
  )
  const fallbackDetailSections = (summary: ScreenFallbackSummary) => {
    const hash = summary.shape_hash
    const det = fallbackDetailsMap[hash]
    const isDetLoading = !!fallbackDetailLoading[hash]
    const isDetFailed = !!fallbackDetailFailed[hash]
    const shapes = det?.shapes ?? []
    const rawFailIdx = det ? det.fail_index : summary.fail_index
    const failIdx = typeof rawFailIdx === 'number' && Number.isInteger(rawFailIdx) && rawFailIdx >= 0 && rawFailIdx < shapes.length ? rawFailIdx : -1
    const daily = det?.daily ?? []
    const maxDaily = daily.reduce((m, d) => (d.count > m ? d.count : m), 0)
    const activeDays = daily.filter((d) => d.count > 0)
    return (
      <>
        <div className="refusal-actions">
          <button
            type="button"
            className="btn btn-sm"
            disabled={exportingFallbackHash !== null}
            onClick={() => void exportFallbackJson(summary)}
          >
            <Download size={14} />
            {exportingFallbackHash === hash ? t('admin.fallbacks.exporting') : t('admin.fallbacks.exportJson')}
          </button>
        </div>
        {isDetFailed && !det ? (
          <div className="fallback-section">
            <LoadError onRetry={() => void loadFallbackDetail(hash, true)} />
          </div>
        ) : isDetLoading && !det ? (
          <p className="loading fallback-section">{t('common.loading')}</p>
        ) : det ? (
          <>
            <section className="fallback-section">
              <h3 className="fallback-section-title">{t('admin.fallbacks.failShape')}</h3>
              <pre className="mono fallback-fail-pre" tabIndex={0} role="region" aria-label={t('admin.fallbacks.failShape')}>
                {det.fail_shape || '—'}
              </pre>
            </section>
            <section className="fallback-section">
              <div className="fallback-section-head">
                <h3 className="fallback-section-title">{t('admin.fallbacks.screenShape')}</h3>
                {failIdx >= 0 && (
                  <span className="fallback-fail-tag tnum">
                    {t('admin.fallbacks.failBadge')} #{failIdx + 1}
                  </span>
                )}
              </div>
              {shapes.length > 0 ? (
                <div className="fallback-screen-box" tabIndex={0} role="region" aria-label={t('admin.fallbacks.screenShape')}>
                  <div className="fallback-screen-lines">
                    {shapes.map((line, i) => {
                      const isFail = i === failIdx
                      return (
                        <div
                          key={`${hash}-line-${i}`}
                          className={'fallback-screen-line' + (isFail ? ' is-fail' : '')}
                          data-fail-line={isFail ? 'true' : undefined}
                        >
                          <span className="fallback-screen-num tnum">{i + 1}</span>
                          <span className="fallback-screen-text mono">{line || ' '}</span>
                        </div>
                      )
                    })}
                  </div>
                </div>
              ) : (
                <p className="hint">—</p>
              )}
            </section>
            <section className="fallback-section">
              <h3 className="fallback-section-title">{t('admin.fallbacks.dailyTitle')}</h3>
              <div className="fallback-daily-chart" role="img" aria-label={t('admin.fallbacks.dailyTitle')}>
                {daily.map((d) => {
                  const pct = maxDaily > 0 && d.count > 0 ? Math.max(12, Math.round((d.count / maxDaily) * 100)) : 0
                  return (
                    <div key={d.day} className="fallback-daily-col" title={`${d.day}: ${d.count}`}>
                      <div className="fallback-daily-track">
                        {pct > 0 && <div className="fallback-daily-bar" style={{ height: `${pct}%` }} />}
                      </div>
                    </div>
                  )
                })}
              </div>
              {daily.length > 0 && (
                <div className="fallback-daily-axis tnum">
                  <span>{daily[0].day.slice(5)}</span>
                  <span>{daily[daily.length - 1].day.slice(5)}</span>
                </div>
              )}
              {activeDays.length > 0 ? (
                <ul className="fallback-daily-list">
                  {[...activeDays].reverse().map((d) => (
                    <li key={d.day}>
                      <span className="tnum">{d.day}</span>
                      <span className="tnum fallback-daily-count">{d.count}</span>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="hint">{t('admin.fallbacks.dailyEmpty')}</p>
              )}
            </section>
          </>
        ) : null}
      </>
    )
  }
  const fallbackFilterControls = (
    <>
      <select
        className="select"
        value={fallbackFilter.agent}
        onChange={(e) => narrowFallbacks({ ...fallbackFilter, agent: e.target.value })}
        aria-label={t('admin.fallbacks.filterAgent')}
      >
        <option value="">{t('admin.fallbacks.allAgents')}</option>
        {fallbackAgentOptions.map((a) => (
          <option key={a} value={a}>
            {formatDiagnosticAgentName(a)}
          </option>
        ))}
      </select>
      <select
        ref={fallbackRuleSelectRef}
        className="select"
        value={fallbackFilter.rule}
        onChange={(e) => narrowFallbacks({ ...fallbackFilter, rule: e.target.value })}
        aria-label={t('admin.fallbacks.filterReason')}
      >
        <option value="">{t('admin.fallbacks.allReasons')}</option>
        {fallbackRuleEntries.map(([k]) => (
          <option key={k} value={k}>
            {fallbackRuleLabel(k)}
          </option>
        ))}
      </select>
    </>
  )
  const fallbackRuleChips = fallbackRuleEntries.length > 0 && (
    <div className="page-tools refusal-chips">
      {fallbackRuleEntries.map(([k, n]) => {
        const active = fallbackFilter.rule === k
        const label = fallbackRuleLabel(k)
        return (
          <button
            key={k}
            type="button"
            className={'admin-sys-badge tnum refusal-chip fallback-chip' + (active ? ' is-active' : '')}
            aria-pressed={active}
            title={`${label} (${k})`}
            onFocus={() => {
              lastFocusedRuleChipRef.current = k
            }}
            onBlur={(e) => {
              if (e.relatedTarget) lastFocusedRuleChipRef.current = null
            }}
            onClick={() => narrowFallbacks({ ...fallbackFilter, rule: active ? '' : k })}
          >
            {label} · {n}
          </button>
        )
      })}
    </div>
  )
  const clearFallbacksDialog = confirmClearFallbacks ? (
    <Confirm
      title={t('admin.fallbacks.clearTitle')}
      body={t('admin.fallbacks.clearBody')}
      confirm={t('admin.fallbacks.clear')}
      danger
      onClose={() => setConfirmClearFallbacks(false)}
      onConfirm={clearAllFallbacks}
    />
  ) : null
  const filters = (
    <>
        <select className="select" value={filter.user} onChange={(e) => narrow({ ...filter, user: Number(e.target.value) })} aria-label={t('audit.byUser')}>
          <option value={0}>{t('audit.allUsers')}</option>
          {users.map((u) => <option key={u.id} value={u.id}>{u.display_name && u.display_name !== u.username ? formatParen(u.display_name, u.username) : u.username}</option>)}
        </select>
        <select className="select" value={filter.kind} onChange={(e) => narrow({ ...filter, kind: e.target.value as AuditKind })} aria-label={t('audit.byKind')}>
          {AUDIT_KINDS.map((k) => <option key={k} value={k}>{t(`audit.kind.${k || 'all'}` as const)}</option>)}
        </select>
        <div className="audit-date-range">
          <input
            type="date"
            className="input audit-date"
            value={filter.fromDate}
            max={filter.toDate || undefined}
            onChange={(e) => narrow({ ...filter, fromDate: e.target.value })}
            aria-label={t('audit.fromDate')}
          />
          <span className="audit-date-sep" aria-hidden="true">–</span>
          <input
            type="date"
            className="input audit-date"
            value={filter.toDate}
            min={filter.fromDate || undefined}
            onChange={(e) => narrow({ ...filter, toDate: e.target.value })}
            aria-label={t('audit.toDate')}
          />
        </div>
    </>
  )
  // A desktop's (UI 12): the filters in the toolbar, one line an entry — its details a column of their own, cut
  // short, all of it beside the table for the one chosen (a click, ↑↓); the header and each day's row kept in sight.
  if (desk) {
    if (auditTab === 'refusals') {
      const recs = refusals?.records ?? []
      const atRef = recs.findIndex((x) => x.id === selRefusal)
      const chosenRef = atRef >= 0 ? recs[atRef] : null
      const days = refusals?.retention_days ?? Math.max(1, Math.round((refusals?.retention_hours ?? 336) / 24))
      const goRef = (i: number) => {
        const rec = recs[Math.max(0, Math.min(recs.length - 1, i))]
        if (!rec) return
        setSelRefusal(rec.id)
        pageEl.current?.querySelector<HTMLElement>(`tr[data-refusal="${rec.id}"]`)?.focus()
      }
      return (
        <main className="page page-desk" ref={pageEl}>
          <div className="desk-bar audit-desk-bar">
            <AdminBack size={16} />
            <h1>{t('admin.auditTabRefusals')}</h1>
            <div className="spacer" />
            <div className="desk-filters">{refusalFilterControls}</div>
            <button type="button" className="btn desk-btn" disabled={refusalsLoading} onClick={() => void loadRefusals()}>
              <RotateCw size={15} />
              {t('admin.refusals.refresh')}
            </button>
            <button
              type="button"
              className="btn desk-btn"
              disabled={refusalsLoading || !refusals || (refusals.total ?? recs.length) === 0}
              onClick={() => setConfirmClearRefusals(true)}
            >
              <Trash2 size={15} />
              {t('admin.refusals.clear')}
            </button>
          </div>
          {auditTabsBar(true)}
          <div className="desk-body">
            <p className="refusal-intro">{t('admin.refusals.purpose')}</p>
            {refusals && (
              <p className="hint">
                {t('admin.refusals.hint', { max: refusals.max_records, days })}
                {(refusals.dropped ?? 0) > 0 && ` ${t('admin.refusals.dropped', { n: refusals.dropped ?? 0 })}`}
              </p>
            )}
            {refusalReasonChips}
            {refusals === null && refusalsFailed ? (
              <LoadError onRetry={retryRefusals} />
            ) : refusals === null ? (
              <p className="loading">{t('common.loading')}</p>
            ) : recs.length === 0 && refusalFiltered ? (
              <p className="page-none">
                {t('audit.noMatch')}{' '}
                <button type="button" className="link-btn" onClick={() => narrowRefusals(EMPTY_REFUSAL_FILTER)}>
                  {t('common.clearFilters')}
                </button>
              </p>
            ) : recs.length === 0 ? (
              <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.refusals.empty')} body={t('admin.refusals.emptyBody')} />
            ) : null}
          </div>
          {recs.length > 0 && (
            <div className="desk-split">
              <div className="desk-split-main">
                <table className="desk-table desk-audit desk-refusals">
                  <thead>
                    <tr>
                      <th className="desk-col-ref-time">{t('audit.time')}</th>
                      <th className="desk-col-ref-host">{t('admin.refusals.host')}</th>
                      <th className="desk-col-ref-agent">{t('admin.refusals.agent')}</th>
                      <th className="desk-col-ref-stage">{t('admin.refusals.stage')}</th>
                      <th className="desk-col-ref-reason">{t('admin.refusals.reason')}</th>
                      <th className="desk-col-ref-keys">{t('admin.refusals.keysSent')}</th>
                    </tr>
                  </thead>
                  <tbody
                    onKeyDown={(ev) => {
                      if ((ev.target as HTMLElement).tagName !== 'TR') return
                      if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
                        ev.preventDefault()
                        const from = atRef >= 0 ? atRef : recs.findIndex((x) => String(x.id) === (ev.target as HTMLElement).closest('tr')?.dataset.refusal)
                        goRef(from < 0 ? 0 : from + (ev.key === 'ArrowDown' ? 1 : -1))
                      } else if (ev.key === 'Escape' && selRefusal !== null) {
                        ev.preventDefault()
                        setSelRefusal(null)
                      }
                    }}
                  >
                    {recs.map((r) => {
                      const on = r.id === selRefusal
                      const hostText = r.host_name || `#${r.host_id}`
                      const agentShort = formatRefusalAgent(r, false)
                      const agentFull = formatRefusalAgent(r, true)
                      const stageText = formatRefusalStage(r)
                      const reasonText = refusalReasonLabel(r.reason)
                      const fullTime = formatDateTime(Date.parse(r.at))
                      const compactTime = formatDiagnosticTime(r.at)
                      return (
                        <tr
                          key={r.id}
                          data-refusal={r.id}
                          className={on ? 'is-sel' : undefined}
                          aria-selected={on}
                          tabIndex={on || (atRef < 0 && r.id === recs[0].id) ? 0 : -1}
                          onClick={() => setSelRefusal(r.id)}
                          onKeyDown={(ev) => {
                            if (ev.key === 'Enter' || ev.key === ' ') {
                              ev.preventDefault()
                              setSelRefusal(r.id)
                            }
                          }}
                        >
                          <td className="tnum desk-dim">
                            <span className="desk-ellipsis" title={fullTime}>
                              {compactTime}
                            </span>
                          </td>
                          <td>
                            <span className="desk-ellipsis" title={hostText}>
                              {hostText}
                            </span>
                          </td>
                          <td>
                            <span className="desk-ellipsis" title={agentFull}>
                              {agentShort}
                            </span>
                          </td>
                          <td>
                            <span className="desk-ellipsis" title={stageText}>
                              {stageText}
                            </span>
                          </td>
                          <td>
                            <span className="desk-ellipsis" title={r.reason ? `${reasonText} (${r.reason})` : reasonText}>
                              {reasonText}
                            </span>
                          </td>
                          <td className="tnum desk-col-ref-keys" title={formatRefusalKeysSent(r.keys_sent, r.reason)}>
                            {formatRefusalKeysCell(r.keys_sent, r.reason)}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
              {chosenRef && (
                <aside className="desk-aside refusal-aside" aria-label={t('admin.refusals.entry')}>
                  <div className="desk-aside-head">
                    <h2 title={refusalReasonLabel(chosenRef.reason)}>{refusalReasonLabel(chosenRef.reason)}</h2>
                    <button
                      type="button"
                      className="icon-btn"
                      onClick={() => {
                        pageEl.current?.querySelector<HTMLElement>(`tr[data-refusal="${chosenRef.id}"]`)?.focus()
                        setSelRefusal(null)
                      }}
                      aria-label={t('common.close')}
                      title={t('common.close')}
                    >
                      <X size={16} />
                    </button>
                  </div>
                  {refusalSummaryBox(chosenRef)}
                  <dl className="desk-aside-list">
                    {refusalMetaList(chosenRef).map(([k, v]) => (
                      <div key={k}>
                        <dt>{k}</dt>
                        <dd>{v}</dd>
                      </div>
                    ))}
                  </dl>
                  {refusalDetails(chosenRef)}
                </aside>
              )}
            </div>
          )}
          {clearRefusalsDialog}
        </main>
      )
    }
    if (auditTab === 'fallbacks') {
      const recs = fallbacks?.records ?? []
      const atFb = recs.findIndex((x) => x.shape_hash === selFallback)
      const chosenFb = atFb >= 0 ? recs[atFb] : null
      const days = fallbacks?.retention_days ?? 90
      const goFb = (i: number) => {
        const rec = recs[Math.max(0, Math.min(recs.length - 1, i))]
        if (!rec) return
        selectFallback(rec.shape_hash)
        pageEl.current?.querySelector<HTMLElement>(`tr[data-shape="${rec.shape_hash}"]`)?.focus()
      }
      return (
        <main className="page page-desk" ref={pageEl}>
          <div className="desk-bar audit-desk-bar">
            <AdminBack size={16} />
            <h1>{t('admin.auditTabFallbacks')}</h1>
            <div className="spacer" />
            <div className="desk-filters">{fallbackFilterControls}</div>
            <button type="button" className="btn desk-btn" disabled={fallbacksLoading} onClick={() => void loadFallbacks(fallbackFilter, true)}>
              <RotateCw size={15} />
              {t('admin.fallbacks.refresh')}
            </button>
            <button
              type="button"
              className="btn desk-btn"
              disabled={fallbacksLoading || !fallbacks || (fallbacks.total ?? recs.length) === 0}
              onClick={() => setConfirmClearFallbacks(true)}
            >
              <Trash2 size={15} />
              {t('admin.fallbacks.clear')}
            </button>
          </div>
          {auditTabsBar(true)}
          <div className="desk-body">
            <p className="refusal-intro">{t('admin.fallbacks.purpose')}</p>
            {fallbacks && (
              <p className="hint">
                {t('admin.fallbacks.hint', { max: fallbacks.max_records, days })}
              </p>
            )}
            {fallbackRuleChips}
            {fallbacksFailed && fallbacks !== null && (
              <LoadError onRetry={() => retryFallbacks(true)} />
            )}
            {fallbacks === null && fallbacksFailed ? (
              <LoadError onRetry={() => retryFallbacks(false)} />
            ) : fallbacks === null ? (
              <p className="loading">{t('common.loading')}</p>
            ) : recs.length === 0 && fallbackFiltered ? (
              <p className="page-none">
                {t('audit.noMatch')}{' '}
                <button type="button" className="link-btn" onClick={() => narrowFallbacks(EMPTY_FALLBACK_FILTER)}>
                  {t('common.clearFilters')}
                </button>
              </p>
            ) : recs.length === 0 ? (
              <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.fallbacks.empty')} body={t('admin.fallbacks.emptyBody')} />
            ) : null}
          </div>
          {recs.length > 0 && (
            <div className="desk-split">
              <div className="desk-split-main">
                <table className="desk-table desk-audit desk-fallbacks">
                  <thead>
                    <tr>
                      <th className="desk-col-fb-agent">{t('admin.fallbacks.agent')}</th>
                      <th className="desk-col-fb-reason">{t('admin.fallbacks.reason')}</th>
                      <th className="desk-col-fb-hits">{t('admin.fallbacks.hits')}</th>
                      <th className="desk-col-fb-time">{t('admin.fallbacks.firstSeen')}</th>
                      <th className="desk-col-fb-time">{t('admin.fallbacks.lastSeen')}</th>
                    </tr>
                  </thead>
                  <tbody
                    onKeyDown={(ev) => {
                      if ((ev.target as HTMLElement).tagName !== 'TR') return
                      if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
                        ev.preventDefault()
                        const from = atFb >= 0 ? atFb : recs.findIndex((x) => x.shape_hash === (ev.target as HTMLElement).closest('tr')?.dataset.shape)
                        goFb(from < 0 ? 0 : from + (ev.key === 'ArrowDown' ? 1 : -1))
                      } else if (ev.key === 'Escape' && selFallback !== null) {
                        ev.preventDefault()
                        setSelFallbackSync(null)
                      }
                    }}
                  >
                    {recs.map((r) => {
                      const on = r.shape_hash === selFallback
                      const agentFull = formatFallbackAgent(r, true)
                      const reasonText = fallbackRuleLabel(r.rule)
                      const firstFull = formatDateTime(Date.parse(r.first_seen_at))
                      const lastFull = formatDateTime(Date.parse(r.last_seen_at))
                      const firstShort = formatDiagnosticTime(r.first_seen_at)
                      const lastShort = formatDiagnosticTime(r.last_seen_at)
                      return (
                        <tr
                          key={r.shape_hash}
                          data-shape={r.shape_hash}
                          className={on ? 'is-sel' : undefined}
                          aria-selected={on}
                          tabIndex={on || (atFb < 0 && r.shape_hash === recs[0].shape_hash) ? 0 : -1}
                          onClick={() => selectFallback(r.shape_hash)}
                          onKeyDown={(ev) => {
                            if (ev.key === 'Enter' || ev.key === ' ') {
                              ev.preventDefault()
                              selectFallback(r.shape_hash)
                            }
                          }}
                        >
                          <td className="fallback-agent-cell">
                            <span className="desk-ellipsis" title={agentFull}>
                              {formatDiagnosticAgentName(r.agent)}
                            </span>
                            {r.agent_version && (
                              <span className="fallback-agent-ver mono" title={r.agent_version}>
                                {r.agent_version}
                              </span>
                            )}
                          </td>
                          <td>
                            <span className="desk-ellipsis" title={`${reasonText} (${r.rule})`}>
                              {reasonText}
                            </span>
                          </td>
                          <td className="tnum desk-col-fb-hits">{r.hit_count}</td>
                          <td className="tnum desk-dim">
                            <span className="desk-ellipsis" title={firstFull}>
                              {firstShort}
                            </span>
                          </td>
                          <td className="tnum desk-dim">
                            <span className="desk-ellipsis" title={lastFull}>
                              {lastShort}
                            </span>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
              {chosenFb && (
                <aside className="desk-aside fallback-aside" aria-label={t('admin.fallbacks.entry')}>
                  <div className="desk-aside-head">
                    <h2 title={fallbackRuleLabel(chosenFb.rule)}>{fallbackRuleLabel(chosenFb.rule)}</h2>
                    <button
                      type="button"
                      className="icon-btn"
                      onClick={() => {
                        pageEl.current?.querySelector<HTMLElement>(`tr[data-shape="${chosenFb.shape_hash}"]`)?.focus()
                        setSelFallbackSync(null)
                      }}
                      aria-label={t('common.close')}
                      title={t('common.close')}
                    >
                      <X size={16} />
                    </button>
                  </div>
                  {fallbackDetailSections(chosenFb)}
                  <dl className="desk-aside-list fallback-meta-grid">
                    {fallbackMetaList(chosenFb).map(([k, v, isMono, isWide]) => (
                      <div key={k} className={isWide ? 'is-wide' : undefined}>
                        <dt>{k}</dt>
                        <dd className={isMono ? 'mono' : undefined}>{v}</dd>
                      </div>
                    ))}
                  </dl>
                  {fallbackTechDetails(chosenFb)}
                </aside>
              )}
            </div>
          )}
          {clearFallbacksDialog}
        </main>
      )
    }
    const flat = entries ?? []
    const at = flat.findIndex((e) => e.id === sel)
    const chosen = at >= 0 ? flat[at] : null
    const go = (i: number) => {
      const e = flat[Math.max(0, Math.min(flat.length - 1, i))]
      if (!e) return
      setSel(e.id)
      pageEl.current?.querySelector<HTMLElement>(`tr[data-entry="${e.id}"]`)?.focus()
    }
    const full = (e: AuditEntry): [label: string, value: string, title?: string][] => {
      const target = auditTarget(e.target, hosts)
      return [
        [t('audit.time'), formatDateTime(e.ts * 1000)],
        [t('audit.user'), auditUserLabel(e)],
        [t('audit.action'), auditAction(e.action), e.action],
        [t('audit.target'), target || '—', target && target !== e.target ? e.target : undefined],
        [t('audit.detail'), auditDetail(e.detail, true).join('\n') || '—'],
        [t('audit.ip'), e.ip || '—'],
      ]
    }
    return (
      <main className="page page-desk" ref={pageEl}>
        <div className="desk-bar audit-desk-bar">
          <AdminBack size={16} />
          <h1>{t('admin.audit')}</h1>
          <div className="spacer" />
          <div className="desk-filters">{filters}</div>
          <button type="button" className="btn desk-btn" disabled={exporting} onClick={() => void exportCsv()}>
            <Download size={15} />
            {exporting ? t('audit.exporting') : t('audit.export')}
          </button>
        </div>
        {auditTabsBar(true)}
        <div className="desk-body">
          {entries === null && failed ? (
            <LoadError onRetry={() => load()} />
          ) : entries === null ? (
            <p className="loading">{t('common.loading')}</p>
          ) : entries.length === 0 && filtered ? (
            <p className="page-none">
              {t('audit.noMatch')}{' '}
              <button type="button" className="link-btn" onClick={() => narrow(EMPTY_AUDIT_FILTER)}>{t('common.clearFilters')}</button>
            </p>
          ) : entries.length === 0 ? (
            <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.auditEmpty')} />
          ) : null}
        </div>
        {entries && entries.length > 0 && (
          <div className="desk-split">
            <div className="desk-split-main">
              <table className="desk-table desk-audit">
                <thead>
                  <tr>
                    <th className="desk-col-time">{t('audit.time')}</th>
                    <th className="desk-col-user">{t('audit.user')}</th>
                    <th className="desk-col-act">{t('audit.action')}</th>
                    <th className="desk-col-target">{t('audit.target')}</th>
                    <th>{t('audit.detail')}</th>
                    <th className="desk-col-ip">{t('audit.ip')}</th>
                  </tr>
                </thead>
                {byDay(entries, (e) => e.ts).map((g) => (
                  <tbody
                    key={g.key}
                    onKeyDown={(ev) => {
                      if ((ev.target as HTMLElement).tagName !== 'TR') return
                      if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
                        ev.preventDefault()
                        // (None chosen — Escape — the row in focus still the place to move from.)
                        const from = at >= 0 ? at : flat.findIndex((x) => String(x.id) === (ev.target as HTMLElement).closest('tr')?.dataset.entry)
                        go(from < 0 ? 0 : from + (ev.key === 'ArrowDown' ? 1 : -1))
                      } else if (ev.key === 'Escape' && sel !== null) {
                        ev.preventDefault()
                        setSel(null)
                      }
                    }}
                  >
                    <tr className="desk-group">
                      <th colSpan={6} scope="colgroup">{g.heading}</th>
                    </tr>
                    {g.items.map((e) => {
                      const detail = auditDetail(e.detail)
                      const target = auditTarget(e.target, hosts)
                      const on = e.id === sel
                      return (
                        <tr key={e.id} data-entry={e.id} className={on ? 'is-sel' : undefined} aria-selected={on} tabIndex={on || (at < 0 && e.id === flat[0].id) ? 0 : -1} onClick={() => setSel(e.id)} onFocus={() => setSel(e.id)}>
                          <td className="tnum desk-dim" title={formatDateTime(e.ts * 1000)}>{clockText(e.ts)}</td>
                          <td><span className="desk-ellipsis" title={auditUserLabel(e)}>{auditUserLabel(e)}</span></td>
                          <td><span className="desk-ellipsis" title={e.action}>{auditAction(e.action)}</span></td>
                          <td><span className="desk-ellipsis" title={e.target}>{target || '—'}</span></td>
                          <td className="desk-dim"><span className="desk-ellipsis" title={auditDetail(e.detail, true).join('\n') || undefined}>{detail.join(' · ')}</span></td>
                          <td className="tnum desk-dim"><span className="desk-ellipsis" title={e.ip}>{e.ip}</span></td>
                        </tr>
                      )
                    })}
                  </tbody>
                ))}
              </table>
              {more && (
                <div className="desk-more">
                  <button className="btn desk-btn" disabled={loading} onClick={() => load(entries[entries.length - 1].id)}>{t('admin.loadMore')}</button>
                </div>
              )}
            </div>
            {chosen && (
              <aside className="desk-aside" aria-label={t('audit.entry')}>
                <div className="desk-aside-head">
                  <h2>{auditAction(chosen.action)}</h2>
                  <button type="button" className="icon-btn" onClick={() => (pageEl.current?.querySelector<HTMLElement>(`tr[data-entry="${chosen.id}"]`)?.focus(), setSel(null))} aria-label={t('common.close')} title={t('common.close')}>
                    <X size={16} />
                  </button>
                </div>
                <dl className="desk-aside-list">
                  {full(chosen).map(([k, v, tip]) => (
                    <div key={k}>
                      <dt>{k}</dt>
                      <dd title={tip}>{v}</dd>
                    </div>
                  ))}
                </dl>
                <details className="audit-raw" key={chosen.id}>
                  <summary>{t('audit.showRaw')}</summary>
                  <pre className="mono">{auditRawText(chosen)}</pre>
                </details>
              </aside>
            )}
          </div>
        )}
      </main>
    )
  }
  if (auditTab === 'refusals') {
    const recs = refusals?.records ?? []
    const days = refusals?.retention_days ?? Math.max(1, Math.round((refusals?.retention_hours ?? 336) / 24))
    return (
      <main className="page">
        <div className="page-head">
          <AdminBack />
          <h1>{t('admin.auditTabRefusals')}</h1>
          <div className="spacer" />
          <div className="refusal-head-actions">
            <button
              type="button"
              className="btn btn-sm refusal-head-btn"
              disabled={refusalsLoading}
              aria-label={t('admin.refusals.refresh')}
              title={t('admin.refusals.refresh')}
              onClick={() => void loadRefusals()}
            >
              <RotateCw size={15} />
              <span className="refusal-head-label">{t('admin.refusals.refresh')}</span>
            </button>
            <button
              type="button"
              className="btn btn-sm refusal-head-btn"
              disabled={refusalsLoading || !refusals || (refusals.total ?? recs.length) === 0}
              aria-label={t('admin.refusals.clear')}
              title={t('admin.refusals.clear')}
              onClick={() => setConfirmClearRefusals(true)}
            >
              <Trash2 size={15} />
              <span className="refusal-head-label">{t('admin.refusals.clear')}</span>
            </button>
          </div>
        </div>
        {auditTabsBar(false)}
        <div className="page-tools audit-tools">{refusalFilterControls}</div>
        <p className="refusal-intro">{t('admin.refusals.purpose')}</p>
        {refusals && (
          <p className="hint">
            {t('admin.refusals.hint', { max: refusals.max_records, days })}
            {(refusals.dropped ?? 0) > 0 && ` ${t('admin.refusals.dropped', { n: refusals.dropped ?? 0 })}`}
          </p>
        )}
        {refusalReasonChips}
        {refusals === null && refusalsFailed ? (
          <LoadError onRetry={retryRefusals} />
        ) : refusals === null ? (
          <p className="loading">{t('common.loading')}</p>
        ) : recs.length === 0 && refusalFiltered ? (
          <p className="page-none">
            {t('audit.noMatch')}{' '}
            <button type="button" className="link-btn" onClick={() => narrowRefusals(EMPTY_REFUSAL_FILTER)}>
              {t('common.clearFilters')}
            </button>
          </p>
        ) : recs.length === 0 ? (
          <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.refusals.empty')} body={t('admin.refusals.emptyBody')} />
        ) : (
          <div className="audit-list refusal-list">
            {recs.map((r) => (
              <details className="audit-item refusal-item" key={r.id} data-refusal={r.id}>
                <summary>
                  <span className="top">
                    <span className="action">{refusalReasonLabel(r.reason)}</span>
                    <span className="row-meta tnum">{formatDiagnosticTime(r.at)}</span>
                    <ChevronRight className="audit-chev" size={16} aria-hidden="true" />
                  </span>
                  <span className="hint">
                    {(r.host_name || `#${r.host_id}`) + ' · ' + formatRefusalAgent(r, false) + ' · ' + formatRefusalStage(r)}
                  </span>
                </summary>
                <div className="audit-item-body">
                  {refusalSummaryBox(r)}
                  <dl className="audit-mobile-dl">
                    {refusalMetaList(r).map(([k, v]) => (
                      <div key={k}>
                        <dt>{k}</dt>
                        <dd>{v}</dd>
                      </div>
                    ))}
                  </dl>
                  {refusalDetails(r)}
                </div>
              </details>
            ))}
          </div>
        )}
        {clearRefusalsDialog}
      </main>
    )
  }
  if (auditTab === 'fallbacks') {
    const recs = fallbacks?.records ?? []
    const days = fallbacks?.retention_days ?? 90
    return (
      <main className="page">
        <div className="page-head">
          <AdminBack />
          <h1>{t('admin.auditTabFallbacks')}</h1>
          <div className="spacer" />
          <div className="refusal-head-actions">
            <button
              type="button"
              className="btn btn-sm refusal-head-btn"
              disabled={fallbacksLoading}
              aria-label={t('admin.fallbacks.refresh')}
              title={t('admin.fallbacks.refresh')}
              onClick={() => void loadFallbacks(fallbackFilter, true)}
            >
              <RotateCw size={15} />
              <span className="refusal-head-label">{t('admin.fallbacks.refresh')}</span>
            </button>
            <button
              type="button"
              className="btn btn-sm refusal-head-btn"
              disabled={fallbacksLoading || !fallbacks || (fallbacks.total ?? recs.length) === 0}
              aria-label={t('admin.fallbacks.clear')}
              title={t('admin.fallbacks.clear')}
              onClick={() => setConfirmClearFallbacks(true)}
            >
              <Trash2 size={15} />
              <span className="refusal-head-label">{t('admin.fallbacks.clear')}</span>
            </button>
          </div>
        </div>
        {auditTabsBar(false)}
        <div className="page-tools audit-tools">{fallbackFilterControls}</div>
        <p className="refusal-intro">{t('admin.fallbacks.purpose')}</p>
        {fallbacks && (
          <p className="hint">
            {t('admin.fallbacks.hint', { max: fallbacks.max_records, days })}
          </p>
        )}
        {fallbackRuleChips}
        {fallbacksFailed && fallbacks !== null && (
          <LoadError onRetry={() => retryFallbacks(true)} />
        )}
        {fallbacks === null && fallbacksFailed ? (
          <LoadError onRetry={() => retryFallbacks(false)} />
        ) : fallbacks === null ? (
          <p className="loading">{t('common.loading')}</p>
        ) : recs.length === 0 && fallbackFiltered ? (
          <p className="page-none">
            {t('audit.noMatch')}{' '}
            <button type="button" className="link-btn" onClick={() => narrowFallbacks(EMPTY_FALLBACK_FILTER)}>
              {t('common.clearFilters')}
            </button>
          </p>
        ) : recs.length === 0 ? (
          <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.fallbacks.empty')} body={t('admin.fallbacks.emptyBody')} />
        ) : (
          <div className="audit-list refusal-list fallback-list">
            {recs.map((r) => (
              <details
                className="audit-item fallback-item"
                key={r.shape_hash}
                data-shape={r.shape_hash}
                open={openFallbacks.includes(r.shape_hash)}
                onToggle={(e) => {
                  toggleFallbackOpen(r.shape_hash, e.currentTarget.open)
                }}
              >
                <summary>
                  <span className="top">
                    <span className="action">{fallbackRuleLabel(r.rule)}</span>
                    <span className="row-meta tnum fallback-hit-meta">{r.hit_count}</span>
                    <ChevronRight className="audit-chev" size={16} aria-hidden="true" />
                  </span>
                  <span className="hint">
                    {formatFallbackAgent(r) + ' · ' + formatDateTime(Date.parse(r.first_seen_at)) + ' → ' + formatDateTime(Date.parse(r.last_seen_at))}
                  </span>
                </summary>
                <div className="audit-item-body">
                  {fallbackDetailSections(r)}
                  <dl className="audit-mobile-dl fallback-meta-grid">
                    {fallbackMetaList(r).map(([k, v, isMono, isWide]) => (
                      <div key={k} className={isWide ? 'is-wide' : undefined}>
                        <dt>{k}</dt>
                        <dd className={isMono ? 'mono' : undefined}>{v}</dd>
                      </div>
                    ))}
                  </dl>
                  {fallbackTechDetails(r)}
                </div>
              </details>
            ))}
          </div>
        )}
        {clearFallbacksDialog}
      </main>
    )
  }
  return (
    <main className="page">
      <div className="page-head">
        <AdminBack />
        <h1>{t('admin.audit')}</h1>
        <div className="spacer" />
        <button type="button" className="btn" disabled={exporting} onClick={() => void exportCsv()}>
          <Download size={16} />
          {exporting ? t('audit.exporting') : t('audit.export')}
        </button>
      </div>
      {auditTabsBar(false)}
      <div className="page-tools audit-tools">{filters}</div>
      {entries === null && failed ? (
        <LoadError onRetry={() => load()} />
      ) : entries === null ? (
        <p className="loading">{t('common.loading')}</p>
      ) : entries.length === 0 && filtered ? (
        <p className="page-none">
          {t('audit.noMatch')}{' '}
          <button type="button" className="link-btn" onClick={() => narrow(EMPTY_AUDIT_FILTER)}>{t('common.clearFilters')}</button>
        </p>
      ) : entries.length === 0 ? (
        <EmptyState icon={<ScrollText size={20} strokeWidth={1.75} />} title={t('admin.auditEmpty')} />
      ) : (
        <>
          {/* Actions in words, details as "key: value", a session by its
              host where this page knows it, dates past a day (ux1101 PG-06/09/10). */}
          <table className="audit-table">
            <colgroup>
              {/* (A time of day: the day is the heading above — pages-1105 3.2.) */}
              <col style={{ width: '5em' }} />
              <col style={{ width: '12%' }} />
              <col style={{ width: '20%' }} />
              <col />
              <col style={{ width: '140px' }} />
            </colgroup>
            <thead>
              <tr>
                <th>{t('audit.time')}</th>
                <th>{t('audit.user')}</th>
                <th>{t('audit.action')}</th>
                <th>{t('audit.target')}</th>
                <th>{t('audit.ip')}</th>
              </tr>
            </thead>
            {byDay(entries, (e) => e.ts).map((g) => (
            <tbody key={g.key}>
              <tr className="audit-day">
                <th colSpan={5} scope="colgroup">{g.heading}</th>
              </tr>
              {g.items.map((e) => {
                const detail = auditDetail(e.detail)
                const target = auditTarget(e.target, hosts)
                return (
                  <tr key={e.id}>
                    <td className="tnum" title={formatDateTime(e.ts * 1000)}>{clockText(e.ts)}</td>
                    <td title={auditUserLabel(e)}>{auditUserLabel(e)}</td>
                    <td title={e.action}>{auditAction(e.action)}</td>
                    <td title={[e.target, ...auditDetail(e.detail, true)].filter(Boolean).join('\n')}>
                      {target || '—'}
                      {detail.length > 0 && <span className="detail">{detail.join(' · ')}</span>}
                    </td>
                    <td className="code" title={e.ip}>{e.ip}</td>
                  </tr>
                )
              })}
            </tbody>
            ))}
          </table>
          <div className="audit-list">
            {byDay(entries, (e) => e.ts).map((g) => (
            <section className="day-group" key={g.key} aria-label={g.heading}>
            <h2 className="day-head">{g.heading}</h2>
            {g.items.map((e) => {
              const target = auditTarget(e.target, hosts)
              const det = auditDetail(e.detail, true)
              return (
                <details className="audit-item" key={e.id}>
                  <summary>
                    <span className="top">
                      <span className="action" title={e.action}>{auditAction(e.action)}</span>
                      <span className="row-meta tnum">{clockText(e.ts)}</span>
                      <ChevronRight className="audit-chev" size={16} aria-hidden="true" />
                    </span>
                    <span className="hint">
                      {auditUserLabel(e)}
                      {target ? ' · ' + target : ''}
                    </span>
                  </summary>
                  <div className="audit-item-body">
                    <dl className="audit-mobile-dl">
                      <div>
                        <dt>{t('audit.time')}</dt>
                        <dd className="tnum">{formatDateTime(e.ts * 1000)}</dd>
                      </div>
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
                        <div>
                          <dt>{t('audit.detail')}</dt>
                          <dd>{det.join('\n')}</dd>
                        </div>
                      )}
                    </dl>
                    <details className="audit-raw">
                      <summary>{t('audit.showRaw')}</summary>
                      <pre className="mono">{auditRawText(e)}</pre>
                    </details>
                  </div>
                </details>
              )
            })}
            </section>
            ))}
          </div>
          {more && (
            <div>
              <button className="btn" disabled={loading} onClick={() => load(entries[entries.length - 1].id)}>{t('admin.loadMore')}</button>
            </div>
          )}
        </>
      )}
    </main>
  )
}
