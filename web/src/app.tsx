import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { forgetConversations } from './terminal/conversation'
import { appBadge, applyHostAgentsDeltaPush, applySessionStatePush, forgetSessions, knownSession, setExitedAgentsEnabled, setPageLocationTitle, setRouteLocationTitle, useWaitingCount, useWaitingTitle } from './terminal/agents'
import { clearPlainHintMemory } from './terminal/accessHint'
import { AUTH_EVENT, clearTabUserSessionStorage, clearUserStorage, readLastStoredUserId, setStorageUser, storageUser } from './storage'
import { onPushHostAgentsDelta, onPushSessionState, setPushEventsActive } from './terminal/pushEvents'
import { forgetColours } from './terminal/Code'
import { forgetCorraldCache } from './corraldApi'
import { corralChangelogUrl } from './lib/docLinks'
import { Bot, Film, LogOut, Server, Settings, SquareTerminal } from 'lucide-react'
import { api, ApiError, authGen, bumpAuthGen, bumpSameUserAuthGen, clearEarly, errorText, hasActiveUploads, onAuthChange, setMFARequiredHandler, setUnauthorizedHandler, syncGatewayVersion, VERSION_EVENT, type Bootstrap, type Me } from './api'
import { BOOT_TIMEOUT_MS, createBootRetryRunner, type BootErrorState } from './bootRetry'
import { applyDefaultLanguage, getLang, joinClause, subscribeLang, t } from './i18n'
import { activeReloadBlocker, allowLeave, hasTrackedDrafts, installLeaveGuard, reloadPage } from './leaveGuard'
import { hasActiveDownloads } from './saveFile'
import { freezePrefs, getPrefs, resetPrefsSession, sendPendingPrefs, setPrefsErrorHandler, syncPrefsFromServer, usePrefs } from './prefs'
import { isAgentsWorkbenchPath, isHostsListPath, primaryNavHref, resolveRootTarget, type DefaultHome } from './routePolicy'
import { isRouterTraversalPending, isServerRoute, match, navigate, onNavigate, safeNextPath, useHash, usePath } from './router'
import { BackButton, BrandMark, clearAllToasts, Confirm, Dialog, onClearToasts, ToastProvider, useToast } from './components/ui'
import { LazyDialogSlot, lazyRetry } from './components/lazyDialog'
import { OPEN_AGY_ACCOUNT_SWITCH, type AgyAccountSwitchRequest } from './terminal/agyAccountSwitchModal'
const CorraldUpdateNotices = lazyRetry(() =>
  import('./components/CorraldUpdateNotices').then((m) => ({ default: m.CorraldUpdateNotices })),
)
import { APP_CHANGELOG_OPEN_EVENT, ChangelogDialog, openAppChangelog, type AppChangelogOpenDetail } from './components/ChangelogDialog'
import { InPageAlerts } from './components/InPageAlerts'
import { AppLink, openInNewTab } from './components/AppLink'
import { isPlainPrimaryClick } from './linkPolicy'
import { disablePush, syncPush } from './push'
import { AgentsChat } from './pages/AgentsChat'
import { AgentsChatGate } from './pages/agentTabs'
import { ensureAgentWindowOwnership, releaseAgentWindowOwnership } from './terminal/agentWindow'
import { isDesktopSettings, OPEN_SETTINGS, openSettingsModal, type SettingsCatId, type SettingsSubId } from './pages/settingsModal'
import { buildSettingsPath, parseLegacyAdminSettingsTarget } from './pages/settingsNav'
import {
  AdminAuditPage,
  AdminUserDetailPage,
  AdminUsersPage,
  HostDiagnosticsPage,
  HostEditPage,
  HostsPage,
  InvitePage,
  LoginPage,
  MobileTerminalsPage,
  NewPasswordPage,
  preloadHosts,
  preloadSettings,
  preloadTerminal,
  RecordingPlayerPage,
  RecordingsPage,
  RequireTwoStepPage,
  SettingsDialog,
  SettingsPage,
  SetupPage,
  SubscriptionsPage,
  TerminalPage,
} from './pages/lazyPages'
import { preloadPaneTerminal } from './terminal/PanelWindow'
import { INBOX, TERMINALS, TerminalTabs, useTabsMode } from './pages/TerminalTabs'
import { writeMobileAgentsView } from './terminal/mobileRoundTripPolicy'
import { draftsFor } from './terminal/drafts'
import { Rail, SkipToMain, StatusBar, useWorkbench } from './workbench'
import { PaletteHost } from './palette'
import { clearPendingPaletteAction } from './paletteLogic'
import { modalShown } from './shown'
import { onMac, SUBS_OPEN_KEY, subsOpenKey, takenFromTerminal, terminalHasKeys } from './terminal/pageKeys'
import { buildTerminalNewAgentAsk, decideNewAgentKey } from './terminal/newAgentPolicy'
import { askNewAgent, clearNewAgentAsk } from './terminal/newAgentIntent'
import { AUTO_RELOAD_RETURN_WINDOW_MS, consumeAutoReloadRecord, createUpdateNoticeController, saveAutoReloadRecord, type UpdateNoticeController } from './updateNotice'

interface Session {
  boot: Bootstrap
  patchBoot: (p: Partial<Bootstrap>) => void
  me: Me | null
  setMe: (m: Me | null) => void
  // patchMe: some fields of the signed-in account, over what is known of it now — an answer
  // to one change (its picture, its name) does not undo another made meanwhile (review of 11-24).
  patchMe: (p: Partial<Me>) => void
}

const SessionCtx = createContext<Session>(null!)
export const useSession = () => useContext(SessionCtx)

// The service worker keeps alerts (their text) to put them in order: it is
// told which account is signed in (null: none), and drops them for any other;
// told again when another worker takes over (an upgrade: the one before may
// not have understood).
let alertsAccount: number | null | undefined // (undefined: not known yet)
function alertsFor(userId: number | null) {
  alertsAccount = userId
  navigator.serviceWorker?.ready
    .then((r) => r.active?.postMessage({ t: 'account', id: userId }))
    .catch(() => {})
}
navigator.serviceWorker?.addEventListener('controllerchange', () => alertsAccount !== undefined && alertsFor(alertsAccount))

export function App() {
  const [boot, setBoot] = useState<Bootstrap | null>(null)
  const [me, setMeState] = useState<Me | null>(null)
  // Every sign-in, sign-out or account switch: requests sent before it can no
  // longer sign this page out, and other tabs reload into the new state.
  // (Learning who is signed in at startup is not a change and tells no one.)
  const meRef = useRef<Me | null>(null)
  const booted = useRef(false)
  const loadedVersion = useRef('') // the gateway's version when this page loaded
  const setMe = useCallback((m: Me | null) => {
    const prevId = meRef.current?.id ?? null
    const nextId = m?.id ?? null
    if (nextId !== prevId) {
      bumpAuthGen(!booted.current)
      clearPendingPaletteAction()
      if (prevId !== null) {
        clearAllToasts()
        void clearUserStorage(prevId)
        clearPlainHintMemory()
        clearNewAgentAsk()
      }
      setStorageUser(nextId)
      draftsFor(nextId) // (the account's composer drafts end with it, a lapsed sign-in too; this tab keeps the user's own)
      alertsFor(nextId)
      try {
        if (booted.current) localStorage.setItem(AUTH_EVENT, nextId !== null ? `${Date.now()}:${nextId}` : String(Date.now()))
      } catch {
        /* ignore */
      }
    } else if (prevId !== null && (m?.must_change_password || m?.mfa_required)) {
      clearAllToasts()
    }
    meRef.current = m
    setMeState(m)
  }, [])
  const patchMe = useCallback(
    (p: Partial<Me>) => {
      if (meRef.current) setMe({ ...meRef.current, ...p })
    },
    [setMe],
  )
  const [, setLangTick] = useState(0)
  useEffect(() => subscribeLang(() => setLangTick((n) => n + 1)), [])
  const patchBoot = useCallback((p: Partial<Bootstrap>) => {
    if (p.default_language !== undefined) applyDefaultLanguage(p.default_language)
    if (p.exited_agents !== undefined) setExitedAgentsEnabled(!!p.exited_agents)
    setBoot((prev) => (prev ? { ...prev, ...p } : prev))
  }, [])
  useEffect(() => {
    const onStorage = (e: StorageEvent) => {
      if (e.key === AUTH_EVENT) {
        const raw = e.newValue ?? ''
        const colon = raw.indexOf(':')
        const authUid = colon >= 0 ? Number(raw.slice(colon + 1)) : NaN
        const curUid = storageUser()
        if (Number.isInteger(authUid) && authUid > 0 && curUid !== null && authUid === curUid) {
          bumpSameUserAuthGen()
          return
        }
        bumpAuthGen()
        releaseAgentWindowOwnership()
        clearTabUserSessionStorage()
        draftsFor(null)
        setStorageUser(null)
        reloadPage()
      }
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])
  useEffect(() => installLeaveGuard(() => getPrefs().confirmLeave), [])
  const [bootError, setBootError] = useState<BootErrorState | null>(null)
  const bootRetryRef = useRef<(() => void) | null>(null)
  const path = usePath()
  const tabs = useTabsMode()
  const prefs = usePrefs()
  const bootUser = useRef('') // (who the start-up answer was for: not asked again for them)

  useEffect(() => {
    setUnauthorizedHandler(() => {
      const prevUid = meRef.current?.id ?? storageUser()
      resetPrefsSession()
      void clearUserStorage(prevUid)
      clearPlainHintMemory()
      clearNewAgentAsk()
      setStorageUser(null)
      setMe(null)
      if (!location.pathname.startsWith('/login')) navigate('/login?next=' + encodeURIComponent(location.pathname + location.search + location.hash), true)
    })
    setMFARequiredHandler(() => {
      patchMe({ mfa_required: true })
    })
    const cfg = (
      globalThis as {
        __corralBootRetry?: {
          timeoutMs?: number
          revealErrorMs?: number
          staleInFlightMs?: number
          baseMs?: number
          maxMs?: number
          jitter?: number
          maxRetryAfterMs?: number
          onBootSuccess?: () => void
        }
      }
    ).__corralBootRetry
    const runner = createBootRetryRunner<Bootstrap>({
      fetchBootstrap: async (signal) => {
        const sentGen = authGen()
        const b = await api<Bootstrap>('GET', '/api/bootstrap', undefined, {
          timeoutMs: cfg?.timeoutMs ?? BOOT_TIMEOUT_MS,
          signal,
          noEarlyRetry: true,
        })
        if (authGen() !== sentGen) throw new ApiError(0, 'aborted', '')
        if (!b || typeof b !== 'object') throw new ApiError(0, 'network', t('error.network'))
        return b
      },
      isHidden: () => document.hidden,
      revealErrorMs: cfg?.revealErrorMs,
      staleInFlightMs: cfg?.staleInFlightMs,
      baseMs: cfg?.baseMs,
      maxMs: cfg?.maxMs,
      jitter: cfg?.jitter,
      maxRetryAfterMs: cfg?.maxRetryAfterMs,
      onFailure: () => {
        clearEarly()
      },
      onAbortStale: () => {
        clearEarly()
      },
      onErrorStateChange: (state) => {
        setBootError(state)
      },
      onUnauthorized: () => {
        clearEarly()
        setBootError(null)
        if (!booted.current) {
          booted.current = true
          setBoot({
            version: '',
            setup_needed: false,
            default_language: '',
            forwarding: false,
            code: false,
            upload_max_bytes: 0,
            recording: false,
            user: null,
          })
        }
      },
      onSuccess: (b) => {
        if (booted.current) return
        applyDefaultLanguage(b.default_language)
        setExitedAgentsEnabled(!!b.exited_agents)
        loadedVersion.current = b.version
        if (b.user) {
          const lastUid = readLastStoredUserId()
          if (lastUid !== null && lastUid !== b.user.id) {
            void clearUserStorage(lastUid)
          }
          setStorageUser(b.user.id)
        } else {
          // Signed out, session expired, or account disabled while tab was closed:
          // purge any lingering user data left in browser storage.
          resetPrefsSession()
          void clearUserStorage(null)
          clearPlainHintMemory()
          clearNewAgentAsk()
          setStorageUser(null)
        }
        setBootError(null)
        setBoot(b)
        setMe(b.user)
        alertsFor(b.user?.id ?? null) // (also signed out while no page was open)
        booted.current = true
        // (Terminal, inline PTY, and common secondary views loaded beside once
        // the page is up: opening them later comes up at once.)
        if (b.user) {
          const preloadIdle = () => {
            void preloadTerminal().catch(() => {})
            void preloadPaneTerminal().catch(() => {})
            void preloadHosts().catch(() => {})
            void preloadSettings().catch(() => {})
          }
          const idle = (window as { requestIdleCallback?: (f: () => void, o?: { timeout: number }) => void }).requestIdleCallback
          if (idle) idle(preloadIdle, { timeout: 3000 })
          else setTimeout(preloadIdle, 1500)
        }
        bootUser.current = b.user ? `${b.user.id} ${!!b.user.must_change_password} ${!!b.user.mfa_required}` : ''
        if (b.user && !b.user.must_change_password && !b.user.mfa_required) syncPrefsFromServer(b.user.id, getLang())
        cfg?.onBootSuccess?.()
      },
    })
    const onVis = () => runner.onVisibilityChange()
    const onOnline = () => runner.onOnline()
    const onPageShow = (e: PageTransitionEvent) => runner.onPageShow(e.persisted)
    const offAuth = onAuthChange(() => runner.cancel())
    bootRetryRef.current = () => runner.retryNow()
    document.addEventListener('visibilitychange', onVis)
    window.addEventListener('online', onOnline)
    window.addEventListener('pageshow', onPageShow)
    runner.start()
    return () => {
      runner.cancel()
      bootRetryRef.current = null
      offAuth()
      document.removeEventListener('visibilitychange', onVis)
      window.removeEventListener('online', onOnline)
      window.removeEventListener('pageshow', onPageShow)
    }
  }, [])

  // What was kept of one account's sessions and conversations (to switch
  // without a flash) goes when another signs in, or none is.
  const wasMe = useRef(me?.id)
  useEffect(() => {
    forgetConversations()
    forgetSessions()
    forgetColours()
    forgetCorraldCache()
    // (The app icon's number was another's: gone. Not when the page starts
    // and learns who is signed in: that one's stays.)
    if (wasMe.current !== undefined && wasMe.current !== me?.id) appBadge(0)
    wasMe.current = me?.id
  }, [me?.id])

  // Per-tab /api/events/ws hint push channel: active only while signed in.
  useEffect(() => {
    const on = !!(me && !me.must_change_password && !me.mfa_required)
    if (!on) {
      setPushEventsActive(false)
      return
    }
    void ensureAgentWindowOwnership(me.id, authGen())
    setPushEventsActive(false)
    setPushEventsActive(true)
    const offSessionState = onPushSessionState(applySessionStatePush)
    const offHostAgentsDelta = onPushHostAgentsDelta(applyHostAgentsDeltaPush)
    return () => {
      offHostAgentsDelta()
      offSessionState()
      setPushEventsActive(false)
    }
  }, [me?.id, me?.must_change_password, me?.mfa_required])

  // What the start-up answer says about the user (such as whether there are
  // recordings to see) is learnt again after signing in.
  useEffect(() => {
    if (!booted.current || !me) return
    // (The user the start-up answer came with: known already, once.)
    const who = `${me.id} ${!!me.must_change_password} ${!!me.mfa_required}`
    if (who === bootUser.current) return void (bootUser.current = '')
    bootUser.current = ''
    api<Bootstrap>('GET', '/api/bootstrap')
      .then((b) => {
        setBoot((prev) => (prev ? { ...b, user: prev.user } : b))
        window.dispatchEvent(new CustomEvent(VERSION_EVENT, { detail: b.version }))
      })
      .catch(() => {})
  }, [me?.id, me?.must_change_password, me?.mfa_required]) // (also once a required password change or two-step setup is done)

  if (!boot && bootError) {
    const title = bootError.retrying ? t('boot.unreachableTitle') : t('boot.failedTitle')
    const note = bootError.retrying ? t('boot.retryingNote') : errorText(bootError.error)
    return (
      <div className="auth-wrap">
        <main className="auth">
          <div className="auth-brand">
            <div className="brand">
              <BrandMark />
              {t('app.name')}
            </div>
          </div>
          <div className="form">
            <h1>{title}</h1>
            <p className="lead" role="status" aria-live="polite">{note}</p>
            <button type="button" className="btn btn-block" onClick={() => bootRetryRef.current?.()}>{t('common.retry')}</button>
          </div>
        </main>
      </div>
    )
  }
  if (!boot) return <Booting />

  const activeUserId = me && !me.must_change_password && !me.mfa_required ? me.id : undefined

  return (
    <SessionCtx.Provider value={{ boot, patchBoot, me, setMe, patchMe }}>
      <ToastProvider>
        <PrefsErrorNotices />
        <PushSync userId={activeUserId} />
        {activeUserId && (
          <LazyDialogSlot reset={CorraldUpdateNotices.reset} fallback={null}>
            <CorraldUpdateNotices userId={activeUserId} />
          </LazyDialogSlot>
        )}
        <InPageAlerts userId={activeUserId} />
        <UpdateNotice loaded={loadedVersion.current} signedIn={Boolean(activeUserId)} />
        <PageTitleSync path={path} signedIn={Boolean(activeUserId)} />
        {activeUserId && <WaitingTitleSync />}
        {activeUserId && <SettingsModalHost />}
        {activeUserId && <AgyAccountSwitchHost />}
        {activeUserId && <PaletteHost />}
        {activeUserId && <NewAgentShortcutHost />}
        {route(path, boot, me, tabs, prefs.defaultHome)}
      </ToastProvider>
    </SessionCtx.Provider>
  )
}

function PrefsErrorNotices() {
  const toast = useToast()
  useEffect(() => {
    setPrefsErrorHandler((err) => {
      const detail = err.status === 409
        ? t('settings.saveConflict')
        : errorText(new ApiError(err.status, err.code, err.message))
      toast(t('settings.saveRejected', { reason: detail }), true)
    })
    return () => setPrefsErrorHandler(null)
  }, [toast])
  return null
}

function WaitingTitleSync() {
  useWaitingTitle()
  return null
}

export function resolveRouteTitle(
  pathname: string,
  search: string,
  signedIn: boolean,
  tr: (k: Parameters<typeof t>[0]) => string = t,
  defaultHome: DefaultHome = 'agents',
): { scope: string | null; title: string | null } {
  if (!signedIn) return { scope: null, title: null }
  const home = defaultHome
  if (pathname === '/inbox') return { scope: 'inbox', title: tr('nav.inbox') }
  if (isAgentsWorkbenchPath(pathname, home)) return { scope: 'agents', title: tr('nav.agents') }
  if (pathname === '/t' || match('/t/:id', pathname) || match('/w/:id', pathname)) {
    return { scope: 'terminal', title: tr('nav.terminals') }
  }
  if (isHostsListPath(pathname, home) || match('/hosts/:id/edit', pathname) || match('/hosts/:id/diagnostics', pathname)) {
    return { scope: 'hosts', title: tr('nav.hosts') }
  }
  if (pathname === '/hosts/new') return { scope: 'hosts', title: tr('hosts.add') }
  if (pathname === '/keys') return { scope: 'keys', title: tr('nav.keys') }
  if (pathname === '/recordings' || match('/recordings/:id', pathname)) {
    return { scope: 'recordings', title: tr('nav.recordings') }
  }
  if (
    pathname === '/settings' ||
    match('/settings/:cat', pathname) ||
    match('/settings/:cat/:sub', pathname) ||
    pathname === '/admin/settings'
  ) {
    return { scope: 'settings', title: tr('nav.settings') }
  }
  if (pathname === '/subscriptions') return { scope: 'subscriptions', title: tr('nav.subscriptions') }
  if (pathname === '/admin/users' || match('/admin/users/:id', pathname)) {
    return { scope: 'admin', title: tr('admin.users') }
  }
  if (pathname === '/admin/audit') {
    let tab = ''
    try {
      tab = new URLSearchParams(search).get('tab') ?? ''
    } catch {
      tab = ''
    }
    if (tab === 'refusals') return { scope: 'admin', title: tr('admin.auditTabRefusals') }
    if (tab === 'fallbacks') return { scope: 'admin', title: tr('admin.auditTabFallbacks') }
    return { scope: 'admin', title: tr('admin.audit') }
  }
  return { scope: null, title: null }
}

function PageTitleSync({ path, signedIn }: { path: string; signedIn: boolean }) {
  const prefs = usePrefs()
  const [search, setSearch] = useState(() => (typeof location !== 'undefined' ? location.search : ''))
  const [langTick, setLangTick] = useState(0)
  useEffect(() => {
    const syncSearch = () => {
      const next = typeof location !== 'undefined' ? location.search : ''
      setSearch((prev) => (prev === next ? prev : next))
    }
    syncSearch()
    const offNav = onNavigate(syncSearch)
    const offLang = subscribeLang(() => setLangTick((n) => n + 1))
    return () => {
      offNav()
      offLang()
    }
  }, [path])
  useEffect(() => {
    if (!signedIn) {
      setPageLocationTitle(null)
      return
    }
    const { scope, title } = resolveRouteTitle(path, search, true, t, prefs.defaultHome)
    setRouteLocationTitle(scope, title)
  }, [path, search, signedIn, langTick, prefs.defaultHome])
  return null
}

const isStandalonePWA = () =>
  typeof window !== 'undefined' &&
  (window.matchMedia('(display-mode: standalone)').matches || (navigator as { standalone?: boolean }).standalone === true)

const isTextFieldTarget = (target: EventTarget | null) =>
  target instanceof HTMLElement &&
  !target.classList.contains('xterm-helper-textarea') &&
  (target.isContentEditable ||
    target.tagName === 'TEXTAREA' ||
    (target.tagName === 'INPUT' &&
      !['checkbox', 'radio', 'button', 'submit', 'range', 'color', 'file'].includes((target as HTMLInputElement).type)))

const isTerminalTarget = (target: EventTarget | null) => target instanceof Element && !!target.closest('.xterm')

function NewAgentShortcutHost() {
  const path = usePath()
  const pathRef = useRef(path)
  pathRef.current = path
  const toast = useToast()

  useEffect(() => {
    if (!isAgentsWorkbenchPath(path, getPrefs().defaultHome)) clearNewAgentAsk()
  }, [path])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (subsOpenKey(e)) {
        if (modalShown() || e.defaultPrevented || e.repeat) return
        const inTerm = isTerminalTarget(e.target)
        if (inTerm && terminalHasKeys(e, getPrefs().keysFirst)) return
        const el = e.target instanceof Element ? e.target : null
        if (onMac() && isTextFieldTarget(e.target) && !inTerm && !el?.closest('.composer-input')) return
        e.preventDefault()
        e.stopPropagation()
        if (inTerm) takenFromTerminal(e, SUBS_OPEN_KEY, (m) => toast(m), (key) => t('keys.taken', { key }))
        openSettingsModal('subscriptions')
        return
      }
      const draftPane = document.querySelector('.new-agent-draft-pane')
      const draftPaneVisible = Boolean(draftPane && draftPane.getBoundingClientRect().width > 0)
      const decision = decideNewAgentKey(e, {
        modalOpen: modalShown() || draftPaneVisible,
        mac: onMac(),
        standalone: isStandalonePWA(),
        inTextField: isTextFieldTarget(e.target),
        inTerminal: isTerminalTarget(e.target),
        keysFirst: getPrefs().keysFirst,
      })
      if (decision.action !== 'open') return
      e.preventDefault()
      e.stopPropagation()
      if (decision.notifyTakenFromTerminal) {
        takenFromTerminal(e, decision.shortcutLabel, (m) => toast(m), (key) => t('keys.taken', { key }))
      }
      const curPath = pathRef.current
      const home = getPrefs().defaultHome
      if (isAgentsWorkbenchPath(curPath, home)) {
        askNewAgent()
        return
      }
      const termMatch = match('/t/:id', curPath)
      const termAsk = termMatch ? buildTerminalNewAgentAsk(knownSession(termMatch.id), termMatch.id) : undefined
      navigate(primaryNavHref('agents', home), false, null, false, () => askNewAgent(termAsk))
    }
    const offAuth = onAuthChange(() => {
      clearNewAgentAsk()
    })
    const offNav = onNavigate(() => {
      if (!isAgentsWorkbenchPath(location.pathname, getPrefs().defaultHome)) clearNewAgentAsk()
    })
    window.addEventListener('keydown', onKey, true)
    return () => {
      offAuth()
      offNav()
      window.removeEventListener('keydown', onKey, true)
    }
  }, [toast])

  return null
}

const LazyAgyAccountSwitchDialog = lazyRetry(() =>
  import('./terminal/AgyAccountSwitchDialog').then((m) => ({ default: m.AgyAccountSwitchDialog })),
)

function AgyAccountSwitchHost() {
  const [req, setReq] = useState<(AgyAccountSwitchRequest & { nonce: number }) | null>(null)
  useEffect(() => {
    const onOpen = (e: Event) => {
      const detail = (e as CustomEvent<AgyAccountSwitchRequest>).detail
      if (!detail || !Number.isFinite(detail.hostId) || detail.hostId <= 0) return
      setReq((prev) => ({ ...detail, nonce: (prev?.nonce ?? 0) + 1 }))
    }
    const offAuth = onAuthChange(() => setReq(null))
    window.addEventListener(OPEN_AGY_ACCOUNT_SWITCH, onOpen)
    return () => {
      window.removeEventListener(OPEN_AGY_ACCOUNT_SWITCH, onOpen)
      offAuth()
    }
  }, [])
  if (!req) return null
  return (
    <LazyDialogSlot
      key={req.nonce}
      reset={LazyAgyAccountSwitchDialog.reset}
      onError={() => setReq(null)}
      fallback={
        <Dialog title={t('agySwitch.title')} onClose={() => setReq(null)}>
          <p className="loading">{t('common.loading')}</p>
        </Dialog>
      }
    >
      <LazyAgyAccountSwitchDialog request={req} onClose={() => setReq(null)} />
    </LazyDialogSlot>
  )
}

function SettingsModalHost() {
  const [openTarget, setOpenTarget] = useState<{
    cat: SettingsCatId
    sub: SettingsSubId | null
    focusItem: string | null
    via?: string
    fromAdminSettings?: boolean
    nonce: number
  } | null>(null)
  const [closeReqNonce, setCloseReqNonce] = useState(0)
  const path = usePath()
  const pathRef = useRef(path)
  pathRef.current = path
  const openRef = useRef(false)
  openRef.current = openTarget !== null
  const defaultCatForPath = (): SettingsCatId => {
    const curPath = location.pathname || pathRef.current
    return curPath === '/inbox' || isAgentsWorkbenchPath(curPath, getPrefs().defaultHome)
      ? 'chat'
      : curPath.startsWith('/t/') || curPath === '/t'
        ? 'terminal'
        : curPath === '/admin' || curPath.startsWith('/admin/')
          ? 'sysconf'
          : 'general'
  }
  useEffect(() => {
    const onOpen = (e: Event) => {
      if (!isDesktopSettings()) return
      if (pathRef.current === '/settings' || pathRef.current.startsWith('/settings/')) return
      const detail = (e as CustomEvent<{ cat?: SettingsCatId; sub?: SettingsSubId | null; focusItem?: string | null; via?: string }>).detail
      const isNowAdminSettings = location.pathname === '/admin/settings' || pathRef.current === '/admin/settings'
      setOpenTarget((prev) => ({
        cat: detail?.cat ?? defaultCatForPath(),
        sub: detail?.sub ?? null,
        focusItem: detail?.focusItem ?? null,
        via: detail?.via,
        fromAdminSettings: isNowAdminSettings,
        nonce: (prev?.nonce ?? 0) + 1,
      }))
    }
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key === ',') {
        if (pathRef.current === '/settings' || pathRef.current.startsWith('/settings/')) return
        e.preventDefault()
        if (openRef.current) {
          setCloseReqNonce((n) => n + 1)
        } else if (isDesktopSettings()) {
          const isNowAdminSettings = location.pathname === '/admin/settings' || pathRef.current === '/admin/settings'
          setOpenTarget((prev) => ({
            cat: defaultCatForPath(),
            sub: null,
            focusItem: null,
            via: undefined,
            fromAdminSettings: isNowAdminSettings,
            nonce: (prev?.nonce ?? 0) + 1,
          }))
        } else {
          const cat =
            isAgentsWorkbenchPath(pathRef.current, getPrefs().defaultHome)
              ? 'chat'
              : pathRef.current.startsWith('/t/') || pathRef.current === '/t'
                ? 'terminal'
                : undefined
          navigate(cat ? buildSettingsPath(cat, null) : '/settings')
        }
      }
    }
    window.addEventListener(OPEN_SETTINGS, onOpen)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener(OPEN_SETTINGS, onOpen)
      window.removeEventListener('keydown', onKey)
    }
  }, [])
  useEffect(() => {
    if (path === '/settings' || path.startsWith('/settings/')) {
      setOpenTarget(null)
    } else if (openTarget?.fromAdminSettings && path !== '/admin/settings') {
      setOpenTarget(null)
    }
  }, [path, openTarget?.fromAdminSettings])
  if (!openTarget) return null
  return (
    <SettingsDialog
      initialCat={openTarget.cat}
      initialSub={openTarget.sub}
      initialFocusItem={openTarget.focusItem}
      subscriptionsVia={openTarget.via}
      targetNonce={openTarget.nonce}
      closeRequestNonce={closeReqNonce}
      onClose={() => {
        const wasFromAdminSettings = openTarget.fromAdminSettings === true
        setOpenTarget(null)
        if (wasFromAdminSettings) {
          queueMicrotask(() => {
            if (location.pathname === '/admin/settings' && !isRouterTraversalPending()) {
              navigate('/', true)
            }
          })
        }
      }}
    />
  )
}

function AdminSettingsRedirect() {
  const hash = useHash()
  const [desktop] = useState(isDesktopSettings)
  useEffect(() => {
    const target = parseLegacyAdminSettingsTarget(hash)
    if (isDesktopSettings()) {
      openSettingsModal('sysconf', target.sub, target.focusItem)
    } else {
      const base = buildSettingsPath('sysconf', target.sub)
      const dest = target.focusItem ? base + '?focus=' + encodeURIComponent(target.focusItem) : base
      navigate(dest, true)
    }
  }, [hash])
  return desktop ? <Shell active="settings"><HostsPage /></Shell> : null
}

// Whoever signs in on this device takes over its notifications. A failure
// is said out loud: otherwise alerts silently stop arriving.
function PushSync({ userId }: { userId?: number }) {
  const toast = useToast()
  useEffect(() => {
    if (!userId) return
    void syncPush().then((ok) => ok || toast(t('push.syncFailed'), true, undefined, { background: true }))
  }, [userId, toast])
  return null
}

// Before the start-up answer: nothing for a moment (it is usually there at
// once), then a word that the app is loading.
function Booting() {
  const [slow, setSlow] = useState(false)
  useEffect(() => {
    const tm = window.setTimeout(() => setSlow(true), 800)
    return () => clearTimeout(tm)
  }, [])
  return slow ? (
    <div className="auth-wrap">
      <div className="auth">
        <p className="hint">{t('common.loading')}</p>
      </div>
    </div>
  ) : null
}

function MobileInboxRedirect({ userId }: { userId: number }) {
  useEffect(() => {
    writeMobileAgentsView(userId, 'inbox')
    navigate('/agents', true)
  }, [userId])
  return null
}

function Redirect({ to }: { to: string }) {
  useEffect(() => {
    if (isServerRoute(to)) {
      allowLeave()
      location.replace(to)
    } else {
      navigate(to, true)
    }
  }, [to])
  return null
}

function route(path: string, boot: Bootstrap, me: Me | null, tabs: boolean, defaultHome: DefaultHome): ReactNode {
  if (path === '/setup') return boot.setup_needed ? <SetupPage /> : <Redirect to="/login" />
  // A password an administrator set: the user's own first, wherever they were going.
  if (me?.must_change_password) return <NewPasswordPage />
  // Security policy requires two-step sign-in on password logins before continuing.
  if (me?.mfa_required) return <RequireTwoStepPage />
  let m = match('/invite/:token', path)
  if (m) return <InvitePage token={m.token} />
  if (path === '/login') return me ? <Redirect to={safeNextPath()} /> : <LoginPage />
  if (!me) return <Redirect to={boot.setup_needed ? '/setup' : '/login?next=' + encodeURIComponent(path + location.search + location.hash)} />
  // Server-handled routes (such as /fwd/{id} after completing password/2FA gates)
  // need a full-page navigation so the gateway can issue a forwarding ticket.
  if (isServerRoute(path)) return <Redirect to={path + location.search} />

  if ((m = match('/t/:id', path))) return tabs ? <TerminalTabs current={m.id} /> : <TerminalPage key={m.id} id={m.id} />
  // Desktop/tablet uses TerminalTabs; narrow phones get the dedicated MobileTerminalsPage list.
  if (path === '/t') return tabs ? <TerminalTabs current={TERMINALS} /> : <Shell active="terminals"><MobileTerminalsPage /></Shell>
  if ((m = match('/w/:id', path))) return <TerminalPage key={'w' + m.id} id={m.id} watch />
  if ((m = match('/recordings/:id', path))) return <RecordingPlayerPage key={m.id} id={m.id} />
  if (path === '/recordings') return <Shell active="recordings"><RecordingsPage /></Shell>
  // (With tabs, in the frame the terminals' page has too: they stay open behind it.)
  if (path === '/inbox') return tabs ? <TerminalTabs current={INBOX} /> : <MobileInboxRedirect userId={me.id} />
  if (path === '/agents') return tabs ? <TerminalTabs current="agents" /> : <AgentsChatGate userId={me.id}><AgentsChat /></AgentsChatGate>
  if (path === '/') {
    if (resolveRootTarget(defaultHome) === 'hosts') return <Shell active="hosts"><HostsPage /></Shell>
    return tabs ? <TerminalTabs current="agents" /> : <AgentsChatGate userId={me.id}><AgentsChat /></AgentsChatGate>
  }
  if (path === '/hosts') return <Shell active="hosts"><HostsPage /></Shell>
  if (path === '/hosts/new') return <Shell active="hosts"><HostEditPage /></Shell>
  if ((m = match('/hosts/:id/edit', path))) return <Shell active="hosts"><HostEditPage id={Number(m.id)} /></Shell>
  if ((m = match('/hosts/:id/diagnostics', path))) return <Shell active="hosts"><HostDiagnosticsPage id={Number(m.id)} /></Shell>
  if (path === '/keys') return <Shell active="hosts"><HostsPage initialTab="keys" /></Shell>
  if (path === '/settings' || match('/settings/:cat', path) || match('/settings/:cat/:sub', path)) return <Shell active="settings"><SettingsPage /></Shell>
  if (path === '/subscriptions') return <Shell active="settings"><SubscriptionsPage /></Shell>
  if (me.role === 'admin') {
    if (path === '/admin/users') return <Shell active="settings"><AdminUsersPage /></Shell>
    if ((m = match('/admin/users/:id', path))) return <Shell active="settings"><AdminUserDetailPage id={Number(m.id)} /></Shell>
    if (path === '/admin/audit') return <Shell active="settings"><AdminAuditPage /></Shell>
    if (path === '/admin/settings') return <AdminSettingsRedirect />
  }
  return <Redirect to="/" />
}

type NavKey = 'hosts' | 'agents' | 'inbox' | 'terminals' | 'keys' | 'settings' | 'recordings'

// signOut ends the browser session. The push subscription of this device is
// removed first, so the next person signing in here does not get the previous
// account's alerts.
// One sign-out at a time: a second tap joins the first instead of starting
// another flow that could unfreeze settings while the first is still running.
let signingOut: Promise<void> | null = null
export function signOut(setMe: (m: Me | null) => void, toast: (m: string, e?: boolean) => void): Promise<void> {
  signingOut ??= signOutOnce(setMe, toast).finally(() => (signingOut = null))
  return signingOut
}

async function signOutOnce(setMe: (m: Me | null) => void, toast: (m: string, e?: boolean) => void) {
  // Settings changed just before signing out still belong to this account.
  freezePrefs(true)
  await sendPendingPrefs(3000)
  await disablePush().catch(() => {})
  let next = ''
  try {
    const r = await api<{ redirect?: string }>('POST', '/api/logout')
    next = r?.redirect ?? ''
  } catch (e) {
    // A 401 means we were already signed out; anything else did not sign us out.
    if (!(e instanceof ApiError && e.status === 401)) {
      toast(t('nav.signOutFailed'), true)
      freezePrefs(false)
      return
    }
  }
  const prevUid = storageUser() ?? readLastStoredUserId()
  resetPrefsSession()
  freezePrefs(false)
  clearPlainHintMemory()
  clearNewAgentAsk()
  const storageCleared = clearUserStorage(prevUid)
  clearAllToasts()
  setStorageUser(null)
  setMe(null)
  // (A login single sign-on made: signed out at the provider too, where so set; back to /login after.)
  if (next) {
    await storageCleared
    location.assign(next)
    return
  }
  toast(t('nav.signedOut'))
  navigate('/login', true)
}

function Shell({ active, children }: { active: NavKey; children: ReactNode }) {
  const { me, setMe, boot } = useSession()
  const toast = useToast()
  const prefs = usePrefs()
  const agentsHref = primaryNavHref('agents', prefs.defaultHome)
  const main: { key: NavKey; href: string; label: string; icon: ReactNode }[] = [
    { key: 'agents', href: agentsHref, label: t('nav.agents'), icon: <Bot size={17} strokeWidth={1.75} /> },
    { key: 'terminals', href: '/t', label: t('nav.terminals'), icon: <SquareTerminal size={17} strokeWidth={1.75} /> },
    { key: 'hosts', href: '/hosts', label: t('nav.hosts'), icon: <Server size={17} strokeWidth={1.75} /> },
    { key: 'settings', href: '/settings', label: t('nav.settings'), icon: <Settings size={17} strokeWidth={1.75} /> },
  ]
  const side: typeof main = main
  // Recordings: only where sessions are recorded; on phones under Settings.
  const extra: typeof main = boot.recordings
    ? [{ key: 'recordings', href: '/recordings', label: t('nav.recordings'), icon: <Film size={17} strokeWidth={1.75} /> }]
    : []
  // Agents waiting for the user, on the way to them: wherever one is in the
  // app, not only on the hosts page and in a terminal (pages-1105 1.1). The
  // hosts list reads it itself: no second poll there (its forms do not).
  const path = usePath()
  const isAdminPath = path === '/admin' || path.startsWith('/admin/')
  const waiting = useWaitingCount(!isHostsListPath(path, prefs.defaultHome))
  const badge = (key: NavKey, cls: string) =>
    key === 'agents' && waiting.n ? (
      <span className={cls + (waiting.stale ? ' is-stale' : '')} title={waiting.stale ? t('nav.waitingStale') : undefined} aria-hidden="true">
        {waiting.n > 99 ? '99+' : waiting.n}
      </span>
    ) : null
  const named = (i: (typeof main)[number]) =>
    i.key === 'agents' && waiting.n ? joinClause(i.label, t(waiting.stale ? 'nav.waitingStaleN' : 'nav.waitingN', { n: waiting.n })) : undefined
  const item = (i: (typeof main)[number]) => (
    <AppLink
      key={i.key}
      className="nav-item"
      href={i.href}
      onClick={(e) => {
        const onSettingsPage = path === '/settings' || path.startsWith('/settings/')
        if (i.key === 'settings' && isPlainPrimaryClick(e) && isDesktopSettings() && !onSettingsPage) {
          e.preventDefault()
          openSettingsModal(isAdminPath ? 'sysconf' : undefined)
        }
      }}
      aria-current={i.key === (isAdminPath ? 'settings' : active) ? 'page' : undefined}
      title={i.label}
      aria-label={named(i)}
    >
      {i.icon}
      <span className="label">{i.label}</span>
      {badge(i.key, 'nav-badge')}
    </AppLink>
  )
  // On phones the recordings and admin pages sit under Settings in the tab bar.
  const tabActive: NavKey = active === 'recordings' || isAdminPath ? 'settings' : active
  const wb = useWorkbench()
  if (wb)
    return (
      <div className="shell wb-shell">
        <SkipToMain targetId="main-content" />
        <Rail active={active} />
        <div className="content" id="main-content" tabIndex={-1}>{children}</div>
        <StatusBar />
      </div>
    )
  return (
    <div className="shell">
      <SkipToMain targetId="main-content" />
      <nav className="sidebar" aria-label={t('nav.main')}>
        <AppLink className="brand" href="/" aria-label={t('app.name')}>
          <BrandMark />
          <span className="label">{t('app.name')}</span>
        </AppLink>
        {side.map(item)}
        {extra.map(item)}
        <div className="sidebar-foot">
          <span className="sidebar-user">{me?.display_name || me?.username}</span>
          <button className="icon-btn" onClick={() => signOut(setMe, toast)} aria-label={t('nav.signOut')} title={t('nav.signOut')}>
            <LogOut size={16} strokeWidth={1.75} />
          </button>
        </div>
      </nav>
      <div className="content" id="main-content" tabIndex={-1}>{children}</div>
      <nav className="tabbar" aria-label={t('nav.main')}>
        {side.map((i) => (
          <AppLink
            key={i.key}
            className="tab"
            href={i.href}
            onClick={(e) => {
              const onSettingsPage = path === '/settings' || path.startsWith('/settings/')
              if (i.key === 'settings' && isPlainPrimaryClick(e) && isDesktopSettings() && !onSettingsPage) {
                e.preventDefault()
                openSettingsModal()
              }
            }}
            aria-current={i.key === tabActive ? 'page' : undefined}
            aria-label={named(i)}
          >
            <span className="tab-icon">
              {i.icon}
              {badge(i.key, 'tab-badge')}
            </span>
            <span>{i.label}</span>
          </AppLink>
        ))}
      </nav>
    </div>
  )
}

// Reusable mobile bottom tabbar so peer top-level pages that render outside
// <Shell> (such as the phone Agents list) keep the exact same bottom navigation.
export function PhoneTabBar({ active }: { active: NavKey }) {
  const waiting = useWaitingCount(false)
  const prefs = usePrefs()
  const items: { key: NavKey; href: string; label: string; icon: ReactNode }[] = [
    { key: 'agents', href: primaryNavHref('agents', prefs.defaultHome), label: t('nav.agents'), icon: <Bot size={17} strokeWidth={1.75} /> },
    { key: 'terminals', href: '/t', label: t('nav.terminals'), icon: <SquareTerminal size={17} strokeWidth={1.75} /> },
    { key: 'hosts', href: '/hosts', label: t('nav.hosts'), icon: <Server size={17} strokeWidth={1.75} /> },
    { key: 'settings', href: '/settings', label: t('nav.settings'), icon: <Settings size={17} strokeWidth={1.75} /> },
  ]
  const path = usePath()
  const isAdminPath = path === '/admin' || path.startsWith('/admin/')
  const tabActive: NavKey = active === 'recordings' || isAdminPath ? 'settings' : active
  return (
    <nav className="tabbar agents-phone-tabbar" aria-label={t('nav.main')}>
      {items.map((i) => {
        const label =
          i.key === 'agents' && waiting.n
            ? joinClause(i.label, t(waiting.stale ? 'nav.waitingStaleN' : 'nav.waitingN', { n: waiting.n }))
            : undefined
        return (
          <AppLink key={i.key} className="tab" href={i.href} aria-current={i.key === tabActive ? 'page' : undefined} aria-label={label}>
            <span className="tab-icon">
              {i.icon}
              {i.key === 'agents' && waiting.n ? (
                <span className={'tab-badge' + (waiting.stale ? ' is-stale' : '')} title={waiting.stale ? t('nav.waitingStale') : undefined} aria-hidden="true">
                  {waiting.n > 99 ? '99+' : waiting.n}
                </span>
              ) : null}
            </span>
            <span>{i.label}</span>
          </AppLink>
        )
      })}
    </nav>
  )
}

// On phones the recordings and admin pages are reached from Settings (no
// sidebar there): a way back to it, to where it was scrolled (ux1101 PG-07).
const SETTINGS_Y = 'corral.settingsY'
export function rememberSettingsScroll() {
  try {
    sessionStorage.setItem(SETTINGS_Y, String(window.scrollY))
  } catch {
    /* storage unavailable */
  }
}
export function takeSettingsScroll(): number | null {
  try {
    const v = sessionStorage.getItem(SETTINGS_Y)
    sessionStorage.removeItem(SETTINGS_Y)
    return v === null ? null : Number(v) || 0
  } catch {
    return null
  }
}
export function PhoneBack() {
  return <BackButton className="phone-back" href="/settings" />
}

// Back button on standalone admin pages (/admin/users, /admin/audit): returns
// to the Settings modal's Administration section on desktop/tablet, or the
// full-page Settings home on phones.
export function AdminBack({ size }: { size?: number }) {
  const label = t('admin.backToSettings')
  return (
    <BackButton
      className="admin-back"
      href="/settings"
      label={label}
      title={label}
      size={size}
      onClick={(e) => {
        if (isPlainPrimaryClick(e) && isDesktopSettings()) {
          e.preventDefault()
          openSettingsModal('sysconf')
        }
      }}
    />
  )
}

// A home-screen app or long-lived tab comes back from the background without
// reloading, so after a deploy it keeps running old code. When a newer gateway
// version is detected (via VERSION_EVENT or visibilitychange /api/bootstrap):
// - dismissing the sticky prompt re-prompts on the next return to foreground;
// - returning after >= 30 minutes in the background auto-reloads when no unsent
//   drafts and no dialogs are open (otherwise prompts instead);
// - both old and new versions are logged to the console for verification.
function UpdateNotice({ loaded, signedIn = false }: { loaded: string; signedIn?: boolean }) {
  const toast = useToast()
  const [reloadAsk, setReloadAsk] = useState(false)
  const [updatePending, setUpdatePending] = useState(false)
  const [changelogOpen, setChangelogOpen] = useState<{ fromUpdateNotice: boolean } | null>(null)
  const reloadAskRef = useRef(false)
  reloadAskRef.current = reloadAsk
  const signedInRef = useRef(signedIn)
  signedInRef.current = signedIn
  const updatePendingRef = useRef(false)
  updatePendingRef.current = updatePending
  const isChangelogOpen = changelogOpen !== null
  const changelogOpenRef = useRef(false)
  changelogOpenRef.current = isChangelogOpen
  const confirmedReloadRef = useRef(false)
  const ctlRef = useRef<UpdateNoticeController | null>(null)
  const closeUpdateToastRef = useRef<(() => void) | null>(null)
  const suppressToastDismissRef = useRef(false)
  const toastActiveRef = useRef(false)
  const mountUpdateToastRef = useRef<(() => void) | null>(null)
  const dismissUpdateToastSilentlyRef = useRef<(() => void) | null>(null)
  useEffect(() => {
    if (!signedIn) {
      setChangelogOpen(null)
      setUpdatePending(false)
      updatePendingRef.current = false
      toastActiveRef.current = false
      return
    }
    const onOpen = (e: Event) => {
      const detail = (e as CustomEvent<AppChangelogOpenDetail | undefined>).detail
      setChangelogOpen({ fromUpdateNotice: Boolean(detail?.fromUpdateNotice) })
    }
    window.addEventListener(APP_CHANGELOG_OPEN_EVENT, onOpen)
    return () => window.removeEventListener(APP_CHANGELOG_OPEN_EVENT, onOpen)
  }, [signedIn])
  useEffect(() => {
    const cfg = (
      globalThis as {
        __corralUpdateNotice?: {
          autoReloadHiddenMs?: number
          autoReloadReturnWindowMs?: number
          now?: () => number
        }
      }
    ).__corralUpdateNotice
    const returnWindowMs = cfg?.autoReloadReturnWindowMs ?? AUTO_RELOAD_RETURN_WINDOW_MS
    const dismissUpdateToastSilently = () => {
      const close = closeUpdateToastRef.current
      if (!close) return
      closeUpdateToastRef.current = null
      suppressToastDismissRef.current = true
      try {
        close()
      } finally {
        suppressToastDismissRef.current = false
      }
    }
    const mountUpdateToast = () => {
      dismissUpdateToastSilently()
      closeUpdateToastRef.current = toast(
        t('app.updated'),
        false,
        {
          label: t('app.reload'),
          run: () => {
            if (hasTrackedDrafts()) {
              confirmedReloadRef.current = false
              setReloadAsk(true)
              return
            }
            confirmedReloadRef.current = true
            ctlRef.current?.onManualReload()
            reloadPage()
          },
        },
        {
          sticky: true,
          link: {
            label: () => t('app.changelog'),
            href: () => corralChangelogUrl(getLang()),
            onClick: () => {
              if (signedInRef.current) {
                openAppChangelog({ fromUpdateNotice: true })
              } else {
                openInNewTab(corralChangelogUrl(getLang()))
              }
            },
          },
          onDismiss: () => {
            if (suppressToastDismissRef.current) return
            closeUpdateToastRef.current = null
            toastActiveRef.current = false
            ctlRef.current?.onToastDismiss()
          },
        },
      )
    }
    mountUpdateToastRef.current = mountUpdateToast
    dismissUpdateToastSilentlyRef.current = dismissUpdateToastSilently
    const hideUpdateToast = () => {
      dismissUpdateToastSilently()
      toastActiveRef.current = false
      confirmedReloadRef.current = false
      updatePendingRef.current = false
      setUpdatePending(false)
      setReloadAsk(false)
    }
    const showUpdateToast = () => {
      updatePendingRef.current = true
      setUpdatePending(true)
      toastActiveRef.current = true
      if (changelogOpenRef.current) {
        dismissUpdateToastSilently()
        return
      }
      mountUpdateToast()
    }
    const ctl = createUpdateNoticeController({
      loaded,
      autoReloadHiddenMs: cfg?.autoReloadHiddenMs,
      autoReloadReturnWindowMs: returnWindowMs,
      now: cfg?.now,
      isHidden: () => document.visibilityState !== 'visible',
      hasDrafts: () => hasTrackedDrafts(),
      hasOpenDialog: () => modalShown('[aria-modal="true"], [role="dialog"]') || document.documentElement.classList.contains('modal-open'),
      activeBlocker: () => activeReloadBlocker() ?? (hasActiveUploads() || hasActiveDownloads() ? 'transfer' : null),
      isReloadConfirmOpen: () => reloadAskRef.current,
      fetchVersion: (signal) =>
        api<Bootstrap>('GET', '/api/bootstrap', undefined, {
          timeoutMs: returnWindowMs,
          signal,
          noEarlyRetry: true,
        }).then((b) => {
          if (b?.version) syncGatewayVersion(b.version)
          return b?.version
        }),
      showToast: showUpdateToast,
      hideToast: hideUpdateToast,
      reload: () => reloadPage(),
      saveReloadRecord: saveAutoReloadRecord,
      consumeReloadRecord: consumeAutoReloadRecord,
    })
    ctlRef.current = ctl
    const onVersion = (e: Event) => ctl.onVersion((e as CustomEvent<string>).detail)
    const onVisible = () => ctl.onVisibilityChange()
    const onOnline = () => ctl.onOnline()
    const onInteract = () => ctl.onUserInteraction()
    const offClear = onClearToasts(() => {
      closeUpdateToastRef.current = null
      toastActiveRef.current = false
      ctl.onToastsCleared()
    })
    window.addEventListener(VERSION_EVENT, onVersion)
    document.addEventListener('visibilitychange', onVisible)
    window.addEventListener('online', onOnline)
    window.addEventListener('pointerdown', onInteract, { capture: true, passive: true })
    window.addEventListener('keydown', onInteract, { capture: true, passive: true })
    window.addEventListener('wheel', onInteract, { capture: true, passive: true })
    return () => {
      ctl.dispose()
      ctlRef.current = null
      mountUpdateToastRef.current = null
      dismissUpdateToastSilentlyRef.current = null
      closeUpdateToastRef.current = null
      toastActiveRef.current = false
      offClear()
      window.removeEventListener(VERSION_EVENT, onVersion)
      document.removeEventListener('visibilitychange', onVisible)
      window.removeEventListener('online', onOnline)
      window.removeEventListener('pointerdown', onInteract, true)
      window.removeEventListener('keydown', onInteract, true)
      window.removeEventListener('wheel', onInteract, true)
    }
  }, [loaded, toast])
  useLayoutEffect(() => {
    if (isChangelogOpen) {
      dismissUpdateToastSilentlyRef.current?.()
      return
    }
    if (
      !reloadAsk &&
      signedIn &&
      updatePendingRef.current &&
      toastActiveRef.current &&
      !confirmedReloadRef.current &&
      !closeUpdateToastRef.current
    ) {
      mountUpdateToastRef.current?.()
    }
  }, [isChangelogOpen, reloadAsk, signedIn])
  const showReload = Boolean(changelogOpen?.fromUpdateNotice || updatePending)
  const requestReloadFromChangelog = () => {
    setChangelogOpen(null)
    if (hasTrackedDrafts()) {
      confirmedReloadRef.current = false
      setReloadAsk(true)
      return
    }
    confirmedReloadRef.current = true
    ctlRef.current?.onManualReload()
    reloadPage()
  }
  if (!changelogOpen && !reloadAsk) return null
  return (
    <>
      {changelogOpen && (
        <ChangelogDialog
          fromUpdateNotice={showReload}
          onReload={showReload ? requestReloadFromChangelog : undefined}
          onClose={() => setChangelogOpen(null)}
        />
      )}
      {reloadAsk && (
        <Confirm
          title={t('settings.unsavedTitle')}
          body={t('settings.unsavedBody')}
          confirm={t('app.reload')}
          danger
          onClose={() => {
            setReloadAsk(false)
            if (!confirmedReloadRef.current) ctlRef.current?.onReloadConfirmCancel()
            confirmedReloadRef.current = false
          }}
          onConfirm={() => {
            confirmedReloadRef.current = true
            setReloadAsk(false)
            ctlRef.current?.onManualReload()
            reloadPage()
          }}
        />
      )}
    </>
  )
}
