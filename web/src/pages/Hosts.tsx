import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import {
  BookOpen,
  Bot,
  Check,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  CircleStop,
  Code2,
  Command,
  Eye,
  FolderOpen,
  Import,
  KeyRound,
  MoreHorizontal,
  Pencil,
  Plus,
  Search,
  Server,
  SquareTerminal,
  Stethoscope,
  Trash2,
  TriangleAlert,
  X,
} from 'lucide-react'
import { api, authGen, errorText, isActiveSessionState, onAuthChange, type Host, type HostDiagnostics, type OpenChoice, type SessionInfo, type SharedSession } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { joinClause, joinLabel, relTime, t } from '../i18n'
import { navigate, onNavigate } from '../router'
import { Confirm, Field, LoadError, Menu, MenuLayer, copyText, useMedia, useToast, type MenuItem } from '../components/ui'
import { AppLink } from '../components/AppLink'
import { AccessTierBadge, type AccessTierContext } from '../components/AccessTierBadge'
import { DeleteHostAlert } from '../components/CorraldDialogs'
import { GettingStartedCard } from '../components/GettingStartedCard'
import { HerdrInstallDialog } from '../components/HerdrInstallDialog'
import { KeysPage } from './Keys'
import { HostDiagnosticsPanel } from './HostDiagnostics'
import { checkText, type HostCheck } from './pageText'
import { computeHostAccessBadge, type HostAccessBadgeModel } from './m1HostAccessLogic'
import { hostExperienceLevel, installHintSyncSeq, syncHostInstallHintMuted } from '../terminal/accessHint'
import {
  computeOnboardingChecklist,
  isOnboardingPushDone,
  sessionListHasAgents,
  type OnboardingPushInfo,
} from '../terminal/onboardingLogic'
import { PUSH_SUBSCRIPTION_CHANGE_EVENT, pushState } from '../push'
import { isDesktopSettings, openSettingsModal } from './settingsModal'
import { useConnect } from '../connect'
import { useFlip } from '../flip'
import { useSession } from '../app'
import { useCode } from '../terminal/CodeDialog'
import { beginSessionsFetch, noteCachedHosts, noteSessions, noteVisibleHosts, readAt, sessionAgents, sessionsUpdateSeq, waitingAgents } from '../terminal/agents'
import { onPushAgents, onPushSessionState, watchPushHosts } from '../terminal/pushEvents'
import { createAgentsHintCoalescer } from '../terminal/pushEventsLogic'
import { removeSessionById } from '../terminal/uxStaleTransitions'
import { sessionMuxKind, sessionWhich } from '../terminal/sessionName'
import { MuxBadge } from '../terminal/muxIcons'
import { sessionClosePolicy } from '../terminal/endSessionPolicy'
import { local } from '../storage'
import { setPrefs, usePrefs, usePrefsConfirmed } from '../prefs'
import { deskRowKey, useCoarse, useDeskPages } from '../workbench'
import {
  buildCloseSessionConfirmSub,
  buildCloseSessionConfirmTitle,
  buildHostRowMeta,
  buildSessionRowModel,
  consumeJustAddedHost,
  consumeJustAddedHostKeyNotPinned,
  filterHostsList,
  filterRunningSessions,
  filterSharedSessions,
  formatHostSubtitle,
  formatNewSessionHostMenuHint,
  hostDisambiguationText,
  newSessionChoiceForHost,
  newSessionLabelKey,
  pickSessionForHostFiles,
  shouldLockHorizontalSwipe,
  shouldShowEmptyRunningSection,
  shouldShowHostsSearch,
  shouldShowHostsSort,
  sortRunningSessions,
} from './hostsLogic'

const HOST_ORDER = 'corral.hostOrder'
const SWIPE_ACTION_W = 88
const LONG_PRESS_MS = 450
const MOVE_CANCEL_PX = 8
const LONG_PRESS_CLICK_SUPPRESS_MS = 500
const MORE_BTN_QUERY = '(pointer: fine), ((min-width: 760px) and (min-height: 500px))'

type RowMenuState = {
  anchor: DOMRect
  at: 'below' | 'point'
  sheet: boolean
}

export function HostsPage({ initialTab }: { initialTab?: 'hosts' | 'keys' } = {}) {
  const prefs = usePrefs()
  const prefsSynced = usePrefsConfirmed()
  const [hosts, setHosts] = useState<Host[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [sessions, setSessions] = useState<SessionInfo[]>([])
  const [sessLoaded, setSessLoaded] = useState(false)
  const [shared, setShared] = useState<SharedSession[]>([]) // others' sessions this user may watch
  const [sharedFailed, setSharedFailed] = useState(false)
  const [sessFailed, setSessFailed] = useState(false)
  const [confirm, setConfirm] = useState<React.ReactNode>(null)
  const [openSwipeId, setOpenSwipeId] = useState<string | null>(null)
  const [draggingSwipeId, setDraggingSwipeId] = useState<string | null>(null)
  const [pushEnabled, setPushEnabled] = useState(false)
  const [guideForceOpen, setGuideForceOpen] = useState(
    () => typeof location !== 'undefined' && new URLSearchParams(location.search).get('guide') === '1',
  )
  const [onboardingInstallHost, setOnboardingInstallHost] = useState<Host | null>(null)
  const [deskCtxMenu, setDeskCtxMenu] = useState<
    | { kind: 'host'; host: Host; anchor: DOMRect; trigger: HTMLElement | null }
    | { kind: 'session'; session: SessionInfo; label: string; confirmLabel: string; anchor: DOMRect; trigger: HTMLElement | null }
    | null
  >(null)
  const [sectionTab, setSectionTab] = useState<'hosts' | 'keys'>(() => {
    if (initialTab === 'keys') return 'keys'
    if (typeof location !== 'undefined' && (location.pathname === '/keys' || new URLSearchParams(location.search).get('tab') === 'keys')) {
      return 'keys'
    }
    return 'hosts'
  })
  useEffect(() => {
    const syncTab = () => {
      const next =
        location.pathname === '/keys' || new URLSearchParams(location.search).get('tab') === 'keys' ? 'keys' : 'hosts'
      setSectionTab(next)
    }
    return onNavigate(syncTab)
  }, [])
  useEffect(() => {
    if (initialTab === 'keys') setSectionTab('keys')
  }, [initialTab])
  const switchSectionTab = (next: 'hosts' | 'keys') => {
    setSectionTab(next)
    if (typeof window !== 'undefined') {
      if (location.pathname === '/keys' && next === 'hosts') {
        navigate('/hosts')
        return
      }
      const u = new URL(location.href)
      if (next === 'keys') u.searchParams.set('tab', 'keys')
      else u.searchParams.delete('tab')
      history.replaceState(history.state, '', u.pathname + u.search + u.hash)
    }
  }

  // (An answer that comes after the page was left, or after another account
  // signed in, is not this list's — nor the navigation's: review b006ffd.)
  const hostsRef = useRef<Host[] | null>(null)
  hostsRef.current = hosts
  const sessLoadedRef = useRef(false)
  const sharedLoadedRef = useRef(false)
  const hostsCtlRef = useRef<LoadRetryController | null>(null)
  const sessionsCtlRef = useRef<LoadRetryController | null>(null)
  const sharedCtlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    hostsCtlRef.current?.trigger({ force: true, queueIfInFlight: true })
    sessionsCtlRef.current?.trigger({ force: true, queueIfInFlight: true })
    sharedCtlRef.current?.trigger({ force: true, queueIfInFlight: true })
  }, [])
  const retryHosts = useCallback(() => {
    hostsCtlRef.current?.retryNow()
  }, [])
  const retrySessions = useCallback(() => {
    sessionsCtlRef.current?.retryNow()
    sharedCtlRef.current?.retryNow()
  }, [])
  const markHostMuted = useCallback(
    (hostId: number) => {
      setHosts((list) => list?.map((x) => (x.id === hostId ? { ...x, install_hints_muted: true } : x)) ?? null)
      load()
    },
    [load],
  )

  useEffect(() => {
    let hintSeq = installHintSyncSeq()
    const hostsCtl = createLoadRetryController<Host[]>({
      load: (signal) => {
        hintSeq = installHintSyncSeq()
        return api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true })
      },
      hasData: () => hostsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (h) => {
        if (!Array.isArray(h)) throw new Error('invalid hosts payload')
        const synced = h.map((item) => ({
          ...item,
          install_hints_muted: syncHostInstallHintMuted(item.id, !!item.install_hints_muted, hintSeq),
        }))
        hostsRef.current = synced
        setHosts(synced)
        setFailed(false)
        noteCachedHosts(synced)
        noteVisibleHosts(synced.map((x) => x.id))
      },
      onError: () => {
        setFailed(true)
      },
    })
    let sessAt = 0
    let sessFetchedAt = 0
    let sessInst: string | null = null
    let sessAuthGen = 0
    let sessReqId = 0
    let sessReqSeq = 0
    const sessionsCtl = createLoadRetryController<SessionInfo[]>({
      load: (signal) => {
        sessAt = 0
        sessReqId = beginSessionsFetch()
        sessFetchedAt = Date.now()
        sessInst = null
        sessAuthGen = authGen()
        sessReqSeq = sessionsUpdateSeq()
        return api<SessionInfo[]>('GET', '/api/sessions', undefined, {
          timeoutMs: 15000,
          signal,
          noEarlyRetry: true,
          onResponse: (r) => {
            sessAt = readAt(r)
            sessInst = r.headers.get('X-Corral-Instance')
          },
        })
      },
      hasData: () => sessLoadedRef.current,
      isHidden: () => document.hidden,
      selfRetry: false,
      getAuthGen: authGen,
      onSuccess: (x) => {
        if (!Array.isArray(x)) throw new Error('invalid sessions payload')
        if (noteSessions(x, sessAt, { reqId: sessReqId, fetchedAt: sessFetchedAt, instance: sessInst, signedIn: sessAuthGen }) || !sessLoadedRef.current) {
          sessLoadedRef.current = true
          setSessions(x)
          setSessLoaded(true)
          setSessFailed(false)
        }
      },
      onError: () => {
        if (noteSessions(null, 0, sessReqSeq) || !sessLoadedRef.current) setSessFailed(true)
      },
    })
    const sharedCtl = createLoadRetryController<SharedSession[]>({
      load: (signal) => api<SharedSession[]>('GET', '/api/shared', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => sharedLoadedRef.current,
      isHidden: () => document.hidden,
      selfRetry: false,
      getAuthGen: authGen,
      onSuccess: (l) => {
        if (!Array.isArray(l)) throw new Error('invalid shared payload')
        sharedLoadedRef.current = true
        setShared(l)
        setSharedFailed(false)
      },
      onError: () => {
        setSharedFailed(true)
      },
    })
    hostsCtlRef.current = hostsCtl
    sessionsCtlRef.current = sessionsCtl
    sharedCtlRef.current = sharedCtl
    const unbindHosts = bindLoadRetryBrowserEvents(hostsCtl, onAuthChange)
    const unbindSessions = bindLoadRetryBrowserEvents(sessionsCtl, onAuthChange)
    const unbindShared = bindLoadRetryBrowserEvents(sharedCtl, onAuthChange)

    hostsCtl.trigger()
    sessionsCtl.trigger()
    sharedCtl.trigger()

    const onResume = () => {
      if (document.hidden) return
      if (hostsRef.current !== null) hostsCtl.trigger({ source: 'resume' })
      if (sessLoadedRef.current) sessionsCtl.trigger({ source: 'resume' })
      if (sharedLoadedRef.current) sharedCtl.trigger({ source: 'resume' })
    }
    document.addEventListener('visibilitychange', onResume)
    window.addEventListener('online', onResume)
    const timer = setInterval(() => {
      if (document.visibilityState !== 'visible') return
      sessionsCtl.trigger({ source: 'poll' })
      sharedCtl.trigger({ source: 'poll' })
    }, 10000)
    const coalescer = createAgentsHintCoalescer({
      isHidden: () => document.hidden,
      onFlush: () => {
        sessionsCtl.trigger({ source: 'push', queueIfInFlight: true })
        sharedCtl.trigger({ source: 'push', queueIfInFlight: true })
      },
    })
    const offAgents = onPushAgents(() => coalescer.trigger())
    const offSessionState = onPushSessionState(() => coalescer.trigger())
    return () => {
      document.removeEventListener('visibilitychange', onResume)
      window.removeEventListener('online', onResume)
      clearInterval(timer)
      offAgents()
      offSessionState()
      coalescer.cancel()
      unbindHosts()
      unbindSessions()
      unbindShared()
      if (hostsCtlRef.current === hostsCtl) hostsCtlRef.current = null
      if (sessionsCtlRef.current === sessionsCtl) sessionsCtlRef.current = null
      if (sharedCtlRef.current === sharedCtl) sharedCtlRef.current = null
    }
  }, [])

  useEffect(() => {
    if (!hosts?.length) return
    const src = Symbol('hosts-page')
    return watchPushHosts(src, hosts.map((h) => h.id))
  }, [hosts])

  // Close any open or mid-drag swipe row when tapping outside it or scrolling.
  const activeSwipeOwner = draggingSwipeId ?? openSwipeId
  useEffect(() => {
    if (!activeSwipeOwner) return
    const onOutside = (e: Event) => {
      const target = e.target as Element | null
      if (target?.closest(`[data-swipe-id="${CSS.escape(activeSwipeOwner)}"]`)) return
      setOpenSwipeId(null)
      setDraggingSwipeId(null)
    }
    const onScroll = () => {
      setOpenSwipeId(null)
      setDraggingSwipeId(null)
    }
    document.addEventListener('touchstart', onOutside, { passive: true, capture: true })
    document.addEventListener('pointerdown', onOutside, { capture: true })
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => {
      document.removeEventListener('touchstart', onOutside, true)
      document.removeEventListener('pointerdown', onOutside, true)
      window.removeEventListener('scroll', onScroll)
    }
  }, [activeSwipeOwner])

  const handleSwipeDrag = useCallback((id: string | null) => {
    setDraggingSwipeId(id)
    if (id !== null) {
      setOpenSwipeId((cur) => (cur && cur !== id ? null : cur))
    }
  }, [])

  const handleSwipeOpen = useCallback((id: string | null) => {
    setDraggingSwipeId(null)
    setOpenSwipeId(id)
  }, [])

  const pendingFilesHostId = useRef<number | null>(null)
  const { connect: rawConnect, busyHost, dialogs } = useConnect((s) => {
    const openFiles = pendingFilesHostId.current === s.host_id
    pendingFilesHostId.current = null
    navigate(openFiles ? `/t/${s.id}?files=1` : '/t/' + s.id)
  })
  const connect = useCallback(
    (h: Host, choice?: OpenChoice, returnFocus?: () => HTMLElement | null) => {
      pendingFilesHostId.current = null
      rawConnect(h, choice, returnFocus)
    },
    [rawConnect],
  )
  const toast = useToast()
  const [highlightedHostId, setHighlightedHostId] = useState<number | null>(null)
  const connectRef = useRef(connect)
  connectRef.current = connect

  useEffect(() => {
    const syncGuideParam = () => {
      if (new URLSearchParams(location.search).get('guide') === '1') {
        setGuideForceOpen(true)
      }
    }
    syncGuideParam()
    return onNavigate(syncGuideParam)
  }, [])
  useEffect(() => {
    const added = consumeJustAddedHost()
    const hostKeyNotPinned = consumeJustAddedHostKeyNotPinned()
    if (!added) return
    setHighlightedHostId(added.id)
    toast(t(hostKeyNotPinned ? 'hosts.addedHostKeyNotPinnedToast' : 'hosts.addedToast', { name: added.name }), false, {
      label: t('hosts.connect'),
      run: () => connectRef.current(added),
    })
    const timer = window.setTimeout(() => setHighlightedHostId((cur) => (cur === added.id ? null : cur)), 3200)
    return () => window.clearTimeout(timer)
  }, [toast])
  useEffect(() => {
    if (highlightedHostId === null || !hosts?.some((h) => h.id === highlightedHostId)) return
    const el = pageEl.current?.querySelector<HTMLElement>(`li[data-host="${highlightedHostId}"]`)
    const reduced = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
    el?.scrollIntoView?.({ block: 'nearest', behavior: reduced ? 'auto' : 'smooth' })
  }, [highlightedHostId, hosts])
  const { boot } = useSession()
  const code = useCode()
  const refreshCode = code.refresh
  useEffect(() => {
    if (boot.code && hosts) refreshCode(hosts.filter((h) => h.auth !== 'ask').map((h) => h.id))
  }, [boot.code, hosts, refreshCode])

  const pageEl = useRef<HTMLElement>(null)
  const newSessionBtnRef = useRef<HTMLButtonElement>(null)
  const getNewSessionBtn = useCallback(() => newSessionBtnRef.current, [])

  const resolveReturnFocus = useCallback((primary?: () => HTMLElement | null) => {
    return () => {
      const target = primary?.() ?? null
      if (target && target.isConnected) return target
      return (
        pageEl.current?.querySelector<HTMLElement>('.hosts-row-hit') ??
        pageEl.current?.querySelector<HTMLElement>('.hosts-add-btn') ??
        null
      )
    }
  }, [])

  const waitingIn = (s: SessionInfo) => {
    const a = sessionAgents(s)
    return a && !a.lost && !sessFailed ? a.waiting : 0
  }
  const running = sortRunningSessions(
    sessions.filter((s) => isActiveSessionState(s.state)),
    waitingIn,
  )

  const closeSession = (s: SessionInfo, label: string, returnFocus?: () => HTMLElement | null) => {
    const pol = sessionClosePolicy(s)
    const tr = (k: string, p?: Record<string, string | number>) => t(k as Parameters<typeof t>[0], p)
    setConfirm(
      <Confirm
        title={buildCloseSessionConfirmTitle({
          label,
          disconnectOnly: pol.disconnectOnly,
          tr,
        })}
        sub={buildCloseSessionConfirmSub({
          hostName: s.host_name,
          startedWhen: relTime(s.created_at),
          tr,
        })}
        body={t(pol.bodyKey)}
        confirm={t(pol.actionKey)}
        danger={pol.danger}
        returnFocus={resolveReturnFocus(returnFocus)}
        onClose={() => setConfirm(null)}
        onConfirm={async () => {
          await api('DELETE', '/api/sessions/' + s.id)
          setSessions((prev) => removeSessionById(prev, s.id) ?? [])
          void load()
        }}
      />,
    )
  }
  const deleteHost = (h: Host, returnFocus?: () => HTMLElement | null) =>
    setConfirm(
      <DeleteHostAlert
        host={h}
        codeEnabled={boot.code}
        forwardingEnabled={boot.forwarding}
        sessions={running.filter((x) => x.host_id === h.id)}
        returnFocus={resolveReturnFocus(returnFocus)}
        onDeleted={load}
        onClose={() => setConfirm(null)}
      />,
    )

  const empty = hosts !== null && hosts.length === 0
  const [q, setQ] = useState('')
  const [order, setOrder] = useState<'recent' | 'name'>(() => (local.get(HOST_ORDER) === 'recent' ? 'recent' : 'name'))
  const findable = shouldShowHostsSearch(hosts?.length ?? 0, running.length, q, shared.length)
  const shownRunning = filterRunningSessions(running, (s) => sessionWhich(s, running), q)
  const shownShared = filterSharedSessions(shared, q)
  const orderedHosts = useMemo(() => filterHostsList(hosts ?? [], '', order), [hosts, order])
  const shownHosts = filterHostsList(hosts ?? [], q, order)
  const hasSearch = q.trim() !== ''
  const noSearchMatch =
    hasSearch && shownRunning.length === 0 && shownShared.length === 0 && shownHosts.length === 0

  useFlip(pageEl, q.trim().toLowerCase() + '|' + order)

  const coarse = useCoarse()
  const desk = useDeskPages()
  const isMobilePhone = useMedia('(max-width: 759.98px)')
  const overlayInspector = useMedia('(max-width: 1119.98px)')
  const showMoreBtn = useMedia(MORE_BTN_QUERY)
  const showSort = shouldShowHostsSort(hosts?.length ?? 0, !showMoreBtn)
  const [selectedHostId, setSelectedHostId] = useState<number | null>(null)
  const [inspectorTab, setInspectorTab] = useState<'overview' | 'edit' | 'diagnostics'>('overview')
  const [keysCount, setKeysCount] = useState<number | null>(null)
  const keysActionSeqRef = useRef(0)
  const [keysActionTrigger, setKeysActionTrigger] = useState<{ kind: 'generate' | 'import'; seq: number } | null>(null)
  const triggerKeysAction = (kind: 'generate' | 'import') =>
    setKeysActionTrigger({ kind, seq: ++keysActionSeqRef.current })
  const clearKeysActionTrigger = useCallback(() => setKeysActionTrigger(null), [])
  const inspectorCloseRef = useRef<HTMLButtonElement>(null)
  const focusInspectorOnOpenRef = useRef(false)

  const selectedHost = useMemo(
    () => (selectedHostId !== null ? (hosts ?? []).find((x) => x.id === selectedHostId) ?? null : null),
    [hosts, selectedHostId],
  )
  const closeInspector = useCallback(
    (restoreFocus?: boolean) => {
      const prevId = selectedHostId
      focusInspectorOnOpenRef.current = false
      setSelectedHostId(null)
      if (restoreFocus && overlayInspector && prevId !== null) {
        requestAnimationFrame(() => {
          pageEl.current?.querySelector<HTMLElement>(`tr[data-host="${prevId}"]`)?.focus()
        })
      }
    },
    [selectedHostId, overlayInspector],
  )
  useEffect(() => {
    if (selectedHostId !== null && hosts && !hosts.some((h) => h.id === selectedHostId)) {
      setSelectedHostId(null)
    }
  }, [hosts, selectedHostId])
  useEffect(() => {
    if (!desk || !overlayInspector || selectedHostId === null || sectionTab !== 'hosts') return
    if (!focusInspectorOnOpenRef.current) return
    focusInspectorOnOpenRef.current = false
    requestAnimationFrame(() => {
      inspectorCloseRef.current?.focus()
    })
  }, [desk, overlayInspector, selectedHostId, sectionTab])
  useEffect(() => {
    if (!desk || selectedHostId === null || sectionTab !== 'hosts') return
    const onEsc = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      if (document.documentElement.classList.contains('modal-open')) return
      e.preventDefault()
      closeInspector(true)
    }
    window.addEventListener('keydown', onEsc)
    return () => window.removeEventListener('keydown', onEsc)
  }, [desk, selectedHostId, sectionTab, closeInspector])

  const browseFiles = useCallback(
    (h: Host) => {
      const existing = pickSessionForHostFiles(h.id, running)
      if (existing) {
        navigate(`/t/${existing.id}?files=1`)
        return
      }
      pendingFilesHostId.current = h.id
      rawConnect(h)
    },
    [running, rawConnect],
  )

  const hostMenuItems = (h: Host, returnFocus?: () => HTMLElement | null): MenuItem[] => {
    const newChoice = newSessionChoiceForHost(h)
    const items: (MenuItem | null)[] = [
      { label: t('hosts.openMenu'), icon: <SquareTerminal size={16} />, onSelect: () => connect(h) },
      { label: t(newSessionLabelKey(newChoice)), icon: <Plus size={16} />, onSelect: () => connect(h, newChoice) },
      { label: t('hosts.browseFiles'), icon: <FolderOpen size={16} />, onSelect: () => browseFiles(h) },
      {
        label: t('hosts.readinessCheck'),
        icon: <Stethoscope size={16} />,
        href: `/hosts/${h.id}/diagnostics`,
        onSelect: () => navigate(`/hosts/${h.id}/diagnostics`),
      },
      {
        label: t('common.edit'),
        icon: <Pencil size={16} />,
        href: `/hosts/${h.id}/edit`,
        onSelect: () => navigate(`/hosts/${h.id}/edit`),
      },
      boot.code && h.auth !== 'ask'
        ? { label: t('code.open'), icon: <Code2 size={16} />, onSelect: () => code.open(h.id, h.name) }
        : null,
      boot.code && code.running[h.id]
        ? { label: t('code.stop'), icon: <CircleStop size={16} />, onSelect: () => code.stop(h.id) }
        : null,
      {
        label: t('host.delete'),
        icon: <Trash2 size={16} />,
        danger: true,
        separator: true,
        onSelect: () => deleteHost(h, returnFocus),
      },
    ]
    return items.filter(Boolean) as MenuItem[]
  }

  const onboardingModel = useMemo(
    () =>
      computeOnboardingChecklist({
        hosts,
        sessions: running,
        hasAgents: sessionListHasAgents(running),
        pushEnabled,
        dismissed: prefs.onboardingDismissed,
        prefsReady: prefsSynced,
        forceShow: guideForceOpen,
        gatewayHerdrAvailable: boot.herdr_install !== false,
      }),
    [hosts, running, pushEnabled, prefs.onboardingDismissed, prefsSynced, guideForceOpen, boot.herdr_install],
  )

  useEffect(() => {
    if (!onboardingModel.visible) return
    let active = true
    const checkPush = () => {
      const gen = authGen()
      void Promise.all([
        pushState().catch(() => 'unsupported' as const),
        api<OnboardingPushInfo>('GET', '/api/push').catch(() => null),
      ]).then(([st, info]) => {
        if (!active || gen !== authGen()) return
        setPushEnabled(isOnboardingPushDone(st, info))
      })
    }
    checkPush()
    window.addEventListener(PUSH_SUBSCRIPTION_CHANGE_EVENT, checkPush)
    return () => {
      active = false
      window.removeEventListener(PUSH_SUBSCRIPTION_CHANGE_EVENT, checkPush)
    }
  }, [onboardingModel.visible])

  const hideOnboarding = useCallback(() => {
    setGuideForceOpen(false)
    setPrefs({ onboardingDismissed: true })
    if (typeof location !== 'undefined' && new URLSearchParams(location.search).get('guide') === '1') {
      const u = new URL(location.href)
      u.searchParams.delete('guide')
      history.replaceState(history.state, '', u.pathname + u.search + u.hash)
    }
  }, [])

  const reopenOnboarding = useCallback(() => {
    setGuideForceOpen(true)
    if (prefs.onboardingDismissed) setPrefs({ onboardingDismissed: false })
  }, [prefs.onboardingDismissed])

  const openHelpTarget = useCallback((cat: 'general', sub: 'shortcuts' | 'about') => {
    if (isDesktopSettings()) openSettingsModal(cat, sub)
    else navigate(`/settings/${cat}/${sub}`)
  }, [])

  const helpMenuItems = useCallback(
    (): MenuItem[] => [
      {
        label: t('onboarding.reopen'),
        icon: <BookOpen size={16} />,
        onSelect: reopenOnboarding,
      },
      {
        label: t('settings.sub.shortcuts'),
        icon: <Command size={16} />,
        onSelect: () => openHelpTarget('general', 'shortcuts'),
      },
      {
        label: t('settings.about.docs'),
        icon: <CircleHelp size={16} />,
        onSelect: () => openHelpTarget('general', 'about'),
      },
    ],
    [reopenOnboarding, openHelpTarget],
  )

  const hostTierCtx = (h: Host): AccessTierContext => ({
    hostId: h.id,
    hostName: h.name,
    hostTarget: `${h.username}@${h.address}`,
    hostVersion: h.version,
    level: hostExperienceLevel(h),
    auth: h.auth,
    credentialUnreadable: h.credential_unreadable,
    tmux: h.capabilities?.tmux,
    tmuxVersion: h.capabilities?.tmux_version,
    herdr: h.capabilities?.herdr,
    herdrVersion: h.capabilities?.herdr_version,
    os: h.capabilities?.os,
    procStat: h.capabilities?.proc_stat,
    distro: h.capabilities?.distro,
    corraldRunning: h.corrald_running,
    corraldAdminDisabled: !!boot.corrald_admin_disabled,
    installHintsMuted: h.install_hints_muted,
  })
  const applyHostUpdate = (hostId: number, updated?: Host) => {
    if (updated) {
      setHosts((cur) => cur?.map((x) => (x.id === hostId ? updated : x)) ?? cur)
    } else {
      void load()
    }
  }

  const showEmptyRunning = shouldShowEmptyRunningSection({
    runningCount: shownRunning.length,
    hostCount: hosts ? hosts.length : null,
    sessionsLoaded: sessLoaded,
    sessionsFailed: sessFailed,
    hasSearch,
    onboardingVisible: onboardingModel.visible,
  })
  const showRunningSection = shownRunning.length > 0 || showEmptyRunning

  const showSharedSection = shownShared.length > 0 || sharedFailed
  const sharedSection = (
    <section className="hosts-section" aria-labelledby="hosts-shared-title" data-flip="shared">
      <div className="hosts-sec-head">
        <h2 id="hosts-shared-title">
          {t('watch.sharedTitle')}
          {shownShared.length > 0 && <span className="hosts-sec-count">{shownShared.length}</span>}
        </h2>
      </div>
      {sharedFailed && <LoadError text={t('watch.sharedFailed')} onRetry={retrySessions} />}
      {shownShared.length > 0 && (
        <ul className="hosts-group">
          {shownShared.map((s) => (
            <li className="hosts-item" key={s.id}>
              <div className="hosts-row-shell">
                <AppLink
                  className="hosts-row-hit"
                  href={'/w/' + s.id}
                  aria-label={joinClause(`${s.host_name}${s.title ? ' · ' + s.title : ''}`, t('watch.sharedBy', { owner: s.owner_name }))}
                  aria-describedby={'sh-' + s.id}
                />
                <span className="hosts-row-icon" aria-hidden="true">
                  <Eye size={19} strokeWidth={1.75} />
                </span>
                <span className="hosts-row-body">
                  <span className="hosts-row-title">
                    {s.host_name}
                    {s.title ? ' · ' + s.title : ''}
                  </span>
                  <span className="hosts-row-sub" id={'sh-' + s.id}>
                    {t('watch.sharedBy', { owner: s.owner_name })} · {relTime(s.created_at)}
                  </span>
                </span>
                <span className="hosts-row-trail" aria-hidden="true">
                  <ChevronRight className="hosts-row-chev" size={16} strokeWidth={1.75} />
                </span>
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  )

  if (desk) {
    const selAt = selectedHost ? shownHosts.findIndex((h) => h.id === selectedHost.id) : -1
    const moveSel = (idx: number) => {
      const target = shownHosts[Math.max(0, Math.min(shownHosts.length - 1, idx))]
      if (!target) return
      setSelectedHostId(target.id)
      pageEl.current?.querySelector<HTMLElement>(`tr[data-host="${target.id}"]`)?.focus()
    }
    const selectedBadge = selectedHost && hosts ? computeHostAccessBadge(selectedHost, hosts) : null
    const selectedSessions = selectedHost ? running.filter((s) => s.host_id === selectedHost.id) : []
    return (
      <>
        <main className="page page-desk hosts-page hosts-desk-page" ref={pageEl}>
          <header className="desk-bar hosts-head hosts-desk-bar">
            <h1>{t('hosts.title')}</h1>
            <div className="seg hosts-tab-seg" role="tablist" aria-label={t('hosts.title')}>
              <button
                type="button"
                role="tab"
                aria-selected={sectionTab === 'hosts'}
                aria-pressed={sectionTab === 'hosts'}
                onClick={() => switchSectionTab('hosts')}
              >
                {t('hosts.tab.hosts')}
                {hosts !== null && <span className="hosts-tab-n tnum">{hosts.length}</span>}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={sectionTab === 'keys'}
                aria-pressed={sectionTab === 'keys'}
                onClick={() => switchSectionTab('keys')}
              >
                {t('hosts.tab.keys')}
                {keysCount !== null && <span className="hosts-tab-n tnum">{keysCount}</span>}
              </button>
            </div>
            <div className="spacer" />
            <label className="page-search desk-search hosts-search">
              <Search size={14} aria-hidden="true" />
              <input
                type="search"
                value={q}
                onChange={(e) => setQ(e.target.value)}
                placeholder={t('hosts.searchAll')}
                aria-label={t('hosts.searchAll')}
              />
              {q !== '' && (
                <button
                  type="button"
                  className="hosts-search-clear"
                  aria-label={t('common.clearSearch')}
                  onClick={() => setQ('')}
                >
                  <X size={13} aria-hidden="true" />
                </button>
              )}
            </label>
            {sectionTab === 'hosts' ? (
              <>
                <Menu
                  label={t('hosts.helpMenu')}
                  items={helpMenuItems}
                  button={(open, toggle) => (
                    <button
                      type="button"
                      className="icon-btn hosts-help-btn hosts-desk-help"
                      aria-label={t('hosts.helpMenu')}
                      title={t('hosts.helpMenu')}
                      aria-expanded={open}
                      aria-haspopup="menu"
                      onClick={toggle}
                    >
                      <CircleHelp size={16} strokeWidth={1.75} aria-hidden="true" />
                    </button>
                  )}
                />
                <AppLink className="btn btn-primary desk-btn" href="/hosts/new">
                  <Plus size={14} strokeWidth={2} aria-hidden="true" />
                  <span>{t('hosts.add')}</span>
                </AppLink>
              </>
            ) : (
              <>
                <button type="button" className="btn desk-btn" onClick={() => triggerKeysAction('import')}>
                  <Import size={14} aria-hidden="true" />
                  <span>{t('keys.import')}</span>
                </button>
                <button type="button" className="btn btn-primary desk-btn" onClick={() => triggerKeysAction('generate')}>
                  <Plus size={14} strokeWidth={2} aria-hidden="true" />
                  <span>{t('keys.generate')}</span>
                </button>
              </>
            )}
          </header>

          {sectionTab === 'keys' ? (
            <KeysPage
              embedded
              searchQuery={q}
              actionTrigger={keysActionTrigger}
              onActionConsumed={clearKeysActionTrigger}
              onCountChange={setKeysCount}
            />
          ) : (
            <>
              {showRunningSection && (
                <section className="hosts-section hosts-desk-live-sec" aria-labelledby="hosts-live-title">
                  <div className="hosts-sec-head">
                    <h2 id="hosts-live-title">
                      {t('hosts.sessions')}
                      {shownRunning.length > 0 && <span className="hosts-sec-count">{shownRunning.length}</span>}
                    </h2>
                    {orderedHosts.length === 1 && (
                      <button
                        ref={newSessionBtnRef}
                        type="button"
                        className="hosts-new-btn"
                        onClick={() => connect(orderedHosts[0], undefined, getNewSessionBtn)}
                      >
                        <Plus size={14} strokeWidth={2} aria-hidden="true" />
                        <span>{t('hosts.newSession')}</span>
                      </button>
                    )}
                    {orderedHosts.length > 1 && (
                      <Menu
                        label={t('hosts.newSession')}
                        heading={t('hosts.newSession')}
                        items={() =>
                          orderedHosts.map((h) => ({
                            label: h.name,
                            labelClassName: 'hosts-new-menu-label',
                            icon: <Server size={16} />,
                            hint: formatNewSessionHostMenuHint(h, orderedHosts, {
                              viaLabel: (name) => t('host.via', { name }),
                              relTime,
                              lastConnectedLabel: (when) => t('hosts.lastConnected', { when }),
                              neverConnectedLabel: t('hosts.neverConnected'),
                            }),
                            onSelect: () => {
                              newSessionBtnRef.current?.focus()
                              connect(h, undefined, getNewSessionBtn)
                            },
                          }))
                        }
                        button={(open, toggle) => (
                          <button
                            ref={newSessionBtnRef}
                            type="button"
                            className="hosts-new-btn"
                            aria-expanded={open}
                            aria-haspopup="menu"
                            onClick={toggle}
                          >
                            <Plus size={14} strokeWidth={2} aria-hidden="true" />
                            <span>{t('hosts.newSession')}</span>
                          </button>
                        )}
                      />
                    )}
                  </div>
                  {shownRunning.length > 0 ? (
                    <ul className="desk-strip-list hosts-desk-live-list">
                      {shownRunning.map((s) => {
                        const which = sessionWhich(s, running)
                        const mux = sessionMuxKind(s)
                        const ag = sessionAgents(s)
                        const model = buildSessionRowModel({
                          session: s,
                          which,
                          agents: ag,
                          stale: sessFailed,
                          relCreated: relTime(s.created_at),
                          tr: (k, p) => t(k as Parameters<typeof t>[0], p),
                        })
                        const waiting = waitingIn(s)
                        return (
                          <li
                            key={s.id}
                            className="hosts-item hosts-desk-live-item"
                            onContextMenu={(e) => {
                              if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                              e.preventDefault()
                              setDeskCtxMenu({
                                kind: 'session',
                                session: s,
                                label: model.menuLabel,
                                confirmLabel: model.confirmLabel,
                                anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                                trigger: e.currentTarget.querySelector<HTMLElement>('.hosts-desk-pill') ?? e.currentTarget,
                              })
                            }}
                          >
                            <AppLink className="hosts-desk-pill" href={'/t/' + s.id} title={model.subtitle}>
                              <span
                                className={'hosts-desk-dot' + (waiting > 0 ? ' is-warn' : ' is-ok')}
                                aria-hidden="true"
                              />
                              <span className="hosts-row-title-wrap">
                                <span className="hosts-row-title mux-name">{model.title}</span>
                                {mux && <MuxBadge kind={mux} size={12} />}
                              </span>
                              <span className="hosts-desk-pill-sub">{s.host_name}</span>
                            </AppLink>
                          </li>
                        )
                      })}
                    </ul>
                  ) : (
                    <p className="hosts-live-empty">{t('hosts.sessionsEmpty')}</p>
                  )}
                </section>
              )}

              {shownShared.length > 0 && (
                <div className="desk-strip hosts-desk-strip">
                  <span className="desk-strip-label">{t('watch.sharedTitle')}</span>
                  <ul className="desk-strip-list">
                    {shownShared.map((s) => (
                      <li key={s.id}>
                        <AppLink className="hosts-desk-pill" href={'/w/' + s.id}>
                          <Eye size={13} aria-hidden="true" />
                          <span className="hosts-desk-pill-title">{s.host_name}</span>
                          <span className="hosts-desk-pill-sub">{s.owner_name}</span>
                        </AppLink>
                      </li>
                    ))}
                  </ul>
                </div>
              )}

              <div className="desk-body">
                {sessFailed && (
                  <div className="hosts-stale-bar">
                    <button type="button" className="link-btn quiet-note" onClick={retrySessions}>
                      {t('hosts.sessionsStale')}
                    </button>
                  </div>
                )}
                {failed && <LoadError onRetry={retryHosts} text={t('hosts.loadFailed')} />}
                {hosts === null && !failed && <p className="loading">{t('common.loading')}</p>}
                {noSearchMatch && (
                  <p className="page-none">
                    {t('hosts.noMatchAll')}{' '}
                    <button type="button" className="link-btn" onClick={() => setQ('')}>
                      {t('common.clearSearch')}
                    </button>
                  </p>
                )}
                {onboardingModel.visible && !hasSearch && (
                  <GettingStartedCard
                    model={onboardingModel}
                    busy={busyHost !== null}
                    onOpenSession={(hostId, sessionKind) => {
                      const target = hosts?.find((h) => h.id === hostId)
                      if (!target) return
                      if (sessionKind === 'herdr') connect(target, { kind: 'herdr_new' })
                      else if (sessionKind === 'tmux') connect(target, { kind: 'tmux_new' })
                      else connect(target)
                    }}
                    onInstallHerdr={(hostId) => {
                      const target = hosts?.find((h) => h.id === hostId)
                      if (target) setOnboardingInstallHost(target)
                    }}
                    onHide={hideOnboarding}
                  />
                )}
                {empty && !onboardingModel.visible && (
                  <section className="hosts-empty" aria-labelledby="hosts-empty-title">
                    <div className="hosts-empty-card">
                      <Server className="hosts-empty-icon" size={22} strokeWidth={1.75} aria-hidden="true" />
                      <h2 id="hosts-empty-title">{t('hosts.empty.title')}</h2>
                      <p>{t('hosts.empty.short')}</p>
                      <AppLink className="btn btn-primary" href="/hosts/new">
                        <Plus size={16} aria-hidden="true" />
                        {t('hosts.addFirst')}
                      </AppLink>
                      <button type="button" className="link-btn onboarding-reopen-link" onClick={reopenOnboarding}>
                        {t('onboarding.reopen')}
                      </button>
                    </div>
                  </section>
                )}
              </div>

              {hosts && hosts.length > 0 && shownHosts.length > 0 && (
                <div className="desk-split hosts-desk-split">
                  <div className="desk-split-main">
                    <table className="desk-table hosts-desk-table" aria-label={t('hosts.title')}>
                      <thead>
                        <tr>
                          <th className="hosts-col-host">
                            <button
                              type="button"
                              className="desk-sort"
                              aria-pressed={order === 'name'}
                              onClick={() => {
                                const next = order === 'name' ? 'recent' : 'name'
                                setOrder(next)
                                local.set(HOST_ORDER, next)
                              }}
                            >
                              {t('hosts.col.host')}
                            </button>
                          </th>
                          <th className="hosts-col-address">{t('hosts.col.address')}</th>
                          <th className="hosts-col-auth">{t('hosts.col.auth')}</th>
                          <th className="hosts-col-actions">{t('hosts.col.actions')}</th>
                        </tr>
                      </thead>
                      <tbody
                        onKeyDown={(e) => {
                          const hit = deskRowKey(e)
                          if (!hit) return
                          const rowHostId = Number((e.target as HTMLElement).closest('tr')?.dataset.host)
                          if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                            e.preventDefault()
                            const from =
                              selAt >= 0
                                ? selAt
                                : shownHosts.findIndex((h) => h.id === rowHostId)
                            moveSel(from < 0 ? 0 : from + (e.key === 'ArrowDown' ? 1 : -1))
                          } else if (hit === 'row' && (e.key === 'Enter' || e.key === ' ')) {
                            e.preventDefault()
                            if (Number.isFinite(rowHostId) && rowHostId > 0) {
                              if (overlayInspector) {
                                if (selectedHostId === rowHostId) {
                                  inspectorCloseRef.current?.focus()
                                } else {
                                  focusInspectorOnOpenRef.current = true
                                }
                              }
                              setSelectedHostId(rowHostId)
                            }
                          } else if (e.key === 'Escape' && selectedHostId !== null) {
                            e.preventDefault()
                            closeInspector(true)
                          }
                        }}
                      >
                        {shownHosts.map((h, idx) => {
                          const mine = running.filter((x) => x.host_id === h.id)
                          const waitingCount = sessFailed ? 0 : waitingAgents(mine)
                          const accessBadge = computeHostAccessBadge(h, hosts)
                          const isSel = selectedHostId === h.id
                          const dotClass = accessBadge.needsRepair
                            ? 'is-warn'
                            : mine.length > 0
                              ? waitingCount > 0
                                ? 'is-warn'
                                : 'is-ok'
                              : h.corrald_running
                                ? 'is-ok'
                                : 'is-idle'
                          const endpoint = `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`
                          const authLabel =
                            h.auth === 'key'
                              ? t('host.authKey')
                              : h.auth === 'password'
                                ? t('host.authPassword')
                                : t('hosts.access.legacyAsk')
                          return (
                            <tr
                              key={h.id}
                              data-host={h.id}
                              className={(isSel ? 'is-sel' : '') + (highlightedHostId === h.id ? ' is-just-added' : '')}
                              aria-selected={isSel}
                              tabIndex={isSel || (selAt < 0 && idx === 0) ? 0 : -1}
                              onClick={() => setSelectedHostId(h.id)}
                              onDoubleClick={() => {
                                if (!coarse && busyHost !== h.id) connect(h)
                              }}
                              onContextMenu={(e) => {
                                if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                                e.preventDefault()
                                setSelectedHostId(h.id)
                                setDeskCtxMenu({
                                  kind: 'host',
                                  host: h,
                                  anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                                  trigger: e.currentTarget,
                                })
                              }}
                            >
                              <td className="hosts-col-host">
                                <span className="desk-name">
                                  <span className={'hosts-desk-dot ' + dotClass} aria-hidden="true" />
                                  <span className="desk-ellipsis hosts-row-title">{h.name}</span>
                                  {mine.length > 0 && (
                                    <span className="hosts-desk-sess-n tnum">
                                      {mine.length === 1
                                        ? t('hosts.sessionCountOne')
                                        : t('hosts.sessionCount', { n: mine.length })}
                                    </span>
                                  )}
                                </span>
                              </td>
                              <td className="desk-mono hosts-col-address">
                                <span className="desk-ellipsis" title={endpoint}>
                                  {endpoint}
                                </span>
                              </td>
                              <td
                                className="hosts-col-auth"
                                onClick={(e) => e.stopPropagation()}
                                onDoubleClick={(e) => e.stopPropagation()}
                              >
                                <span className="hosts-desk-auth-cell">
                                  {accessBadge.needsRepair ? (
                                    <span className="hosts-access-pill">
                                      <TriangleAlert size={12} aria-hidden="true" />
                                      <span>
                                        {accessBadge.state === 'credential_unreadable'
                                          ? t('hosts.access.unreadablePreserved')
                                          : accessBadge.state === 'jump_unavailable'
                                            ? t('hosts.access.jumpUnavailable')
                                            : accessBadge.state === 'legacy_ask'
                                              ? t('hosts.access.legacyAsk')
                                              : t('hosts.access.needsCredential')}
                                      </span>
                                    </span>
                                  ) : (
                                    <span className="hosts-desk-auth-tag">{authLabel}</span>
                                  )}
                                  <AccessTierBadge
                                    ctx={hostTierCtx(h)}
                                    onHerdrInstalled={(st) => applyHostUpdate(h.id, st.host)}
                                    onReopen={(kind) => connect(h, kind === 'herdr' ? { kind: 'herdr_new' } : undefined)}
                                    onMuted={() => markHostMuted(h.id)}
                                  />
                                </span>
                              </td>
                              <td
                                className="hosts-col-actions"
                                onClick={(e) => e.stopPropagation()}
                                onDoubleClick={(e) => e.stopPropagation()}
                              >
                                <span className="desk-row-acts">
                                  <button
                                    type="button"
                                    className="btn hosts-row-act-btn"
                                    disabled={busyHost === h.id}
                                    onClick={() => connect(h)}
                                  >
                                    <SquareTerminal size={13} aria-hidden="true" />
                                    <span>{t('hosts.openMenu')}</span>
                                  </button>
                                  <button
                                    type="button"
                                    className="btn btn-ghost hosts-row-act-btn"
                                    onClick={() => {
                                      setSelectedHostId(h.id)
                                      setInspectorTab('edit')
                                    }}
                                  >
                                    {t('common.edit')}
                                  </button>
                                  <Menu
                                    label={h.name}
                                    heading={h.name}
                                    button={(o, toggle) => (
                                      <button
                                        type="button"
                                        className="icon-btn hosts-row-more"
                                        aria-label={joinLabel(t('common.more'), h.name)}
                                        aria-expanded={o}
                                        onClick={(e) => {
                                          e.stopPropagation()
                                          toggle(e)
                                        }}
                                      >
                                        <MoreHorizontal size={15} />
                                      </button>
                                    )}
                                    items={() => hostMenuItems(h)}
                                  />
                                </span>
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>

                  {selectedHost && selectedBadge && (
                    <aside className="desk-aside hosts-inspector" aria-label={selectedHost.name}>
                      <div className="hosts-inspector-head">
                        <div className="hosts-inspector-title">
                          <h2>{selectedHost.name}</h2>
                          <span className="hosts-inspector-sub mono">
                            {selectedHost.username}@{selectedHost.address}
                            {selectedHost.port !== 22 ? ':' + selectedHost.port : ''}
                          </span>
                        </div>
                        <button
                          ref={inspectorCloseRef}
                          type="button"
                          className="icon-btn hosts-inspector-close"
                          aria-label={t('common.close')}
                          title={t('common.close')}
                          onClick={() => closeInspector(true)}
                        >
                          <X size={15} />
                        </button>
                      </div>
                      <div className="hosts-inspector-subbar">
                        <div className="seg hosts-inspector-seg" role="tablist" aria-label={selectedHost.name}>
                          {(['overview', 'edit', 'diagnostics'] as const).map((tabId) => (
                            <button
                              key={tabId}
                              type="button"
                              role="tab"
                              aria-selected={inspectorTab === tabId}
                              aria-pressed={inspectorTab === tabId}
                              onClick={() => setInspectorTab(tabId)}
                            >
                              {t(`hosts.inspector.${tabId}` as const)}
                            </button>
                          ))}
                        </div>
                      </div>
                      <div className="hosts-inspector-body">
                        {inspectorTab === 'overview' && (
                          <HostInspectorOverview
                            host={selectedHost}
                            allHosts={hosts}
                            accessBadge={selectedBadge}
                            sessions={selectedSessions}
                            busy={busyHost === selectedHost.id}
                            onConnect={() => connect(selectedHost)}
                          />
                        )}
                        {inspectorTab === 'edit' && (
                          <HostInspectorQuickEdit
                            key={selectedHost.id + ':' + selectedHost.version}
                            host={selectedHost}
                            onSaved={(updated) => applyHostUpdate(selectedHost.id, updated)}
                          />
                        )}
                        {inspectorTab === 'diagnostics' && (
                          <HostInspectorDiagnostics
                            key={selectedHost.id}
                            host={selectedHost}
                            onHostUpdated={(updated) => applyHostUpdate(selectedHost.id, updated)}
                          />
                        )}
                      </div>
                    </aside>
                  )}
                </div>
              )}
            </>
          )}
        </main>
        {deskCtxMenu && (
          <MenuLayer
            label={deskCtxMenu.kind === 'host' ? deskCtxMenu.host.name : deskCtxMenu.label}
            heading={deskCtxMenu.kind === 'host' ? deskCtxMenu.host.name : deskCtxMenu.label}
            anchor={deskCtxMenu.anchor}
            at="point"
            sheet={false}
            trigger={() => deskCtxMenu.trigger}
            items={
              deskCtxMenu.kind === 'host'
                ? hostMenuItems(deskCtxMenu.host, () => deskCtxMenu.trigger)
                : (() => {
                    const closePol = sessionClosePolicy(deskCtxMenu.session)
                    return [
                      {
                        label: t('hosts.open'),
                        icon: <SquareTerminal size={16} />,
                        href: '/t/' + deskCtxMenu.session.id,
                        onSelect: () => navigate('/t/' + deskCtxMenu.session.id),
                      },
                      {
                        label: t(closePol.actionKey),
                        icon: closePol.disconnectOnly ? <X size={16} /> : <Trash2 size={16} />,
                        danger: closePol.danger,
                        separator: true,
                        onSelect: () =>
                          closeSession(deskCtxMenu.session, deskCtxMenu.confirmLabel, () => deskCtxMenu.trigger),
                      },
                    ]
                  })()
            }
            onClose={() => setDeskCtxMenu(null)}
          />
        )}
        {confirm}
        {dialogs}
        {code.dialog}
        {onboardingInstallHost && (
          <HerdrInstallDialog
            hostId={onboardingInstallHost.id}
            hostName={onboardingInstallHost.name}
            auth={onboardingInstallHost.auth}
            hostTarget={`${onboardingInstallHost.username}@${onboardingInstallHost.address}`}
            onInstalled={(st) => applyHostUpdate(onboardingInstallHost.id, st.host)}
            onOpenHerdr={() => {
              const target = onboardingInstallHost
              setOnboardingInstallHost(null)
              connect(target, { kind: 'herdr_new' })
            }}
            onClose={() => setOnboardingInstallHost(null)}
          />
        )}
      </>
    )
  }

  return (
    <>
      <main className="hosts-page" ref={pageEl}>
        <header className="hosts-head">
          <div className="page-head hosts-head-inner">
            <h1>{t('hosts.title')}</h1>
            <div className="seg hosts-tab-seg" role="tablist" aria-label={t('hosts.title')}>
              <button
                type="button"
                role="tab"
                aria-selected={sectionTab === 'hosts'}
                aria-pressed={sectionTab === 'hosts'}
                onClick={() => switchSectionTab('hosts')}
              >
                {t('hosts.tab.hosts')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={sectionTab === 'keys'}
                aria-pressed={sectionTab === 'keys'}
                onClick={() => switchSectionTab('keys')}
              >
                {t('hosts.tab.keys')}
              </button>
            </div>
            <div className="spacer" />
            <div className="hosts-head-acts">
              <Menu
                label={t('hosts.helpMenu')}
                items={helpMenuItems}
                button={(open, toggle) => (
                  <button
                    type="button"
                    className="hosts-help-btn"
                    aria-label={t('hosts.helpMenu')}
                    title={t('hosts.helpMenu')}
                    aria-expanded={open}
                    aria-haspopup="menu"
                    onClick={toggle}
                  >
                    <CircleHelp size={20} strokeWidth={1.75} aria-hidden="true" />
                  </button>
                )}
              />
              <AppLink className="hosts-add-btn" href="/hosts/new" aria-label={t('hosts.add')} title={t('hosts.add')}>
                <Plus size={22} strokeWidth={1.75} aria-hidden="true" />
              </AppLink>
            </div>
          </div>
        </header>

        {sectionTab === 'keys' ? (
          <KeysPage embedded />
        ) : (
        <div className="hosts-wrap">
          {sessFailed && (
            <div className="hosts-stale-bar">
              <button type="button" className="link-btn quiet-note" onClick={retrySessions}>
                {t('hosts.sessionsStale')}
              </button>
            </div>
          )}

          {findable && (
            <div className="hosts-search-wrap">
              <label className="hosts-search">
                <Search size={16} aria-hidden="true" />
                <input
                  type="search"
                  value={q}
                  onChange={(e) => setQ(e.target.value)}
                  placeholder={t('hosts.searchAll')}
                  aria-label={t('hosts.searchAll')}
                />
                {q !== '' && (
                  <button
                    type="button"
                    className="hosts-search-clear"
                    aria-label={t('common.clearSearch')}
                    onClick={() => setQ('')}
                  >
                    <X size={15} aria-hidden="true" />
                  </button>
                )}
              </label>
            </div>
          )}

          {failed && <LoadError onRetry={retryHosts} text={t('hosts.loadFailed')} />}
          {hosts === null && !failed && <p className="loading">{t('common.loading')}</p>}

          {noSearchMatch && (
            <p className="hosts-no-match">
              {t('hosts.noMatchAll')}{' '}
              <button type="button" className="link-btn" onClick={() => setQ('')}>
                {t('common.clearSearch')}
              </button>
            </p>
          )}

          {showRunningSection && (
            <section className="hosts-section" aria-labelledby="hosts-live-title">
              <div className="hosts-sec-head" data-flip="live" data-flip-in="">
                <h2 id="hosts-live-title">
                  {t('hosts.sessions')}
                  {shownRunning.length > 0 && <span className="hosts-sec-count">{shownRunning.length}</span>}
                </h2>
                {orderedHosts.length === 1 && (
                  <button
                    ref={newSessionBtnRef}
                    type="button"
                    className="hosts-new-btn"
                    onClick={() => connect(orderedHosts[0], undefined, getNewSessionBtn)}
                  >
                    <Plus size={14} strokeWidth={2} aria-hidden="true" />
                    <span>{t('hosts.newSession')}</span>
                  </button>
                )}
                {orderedHosts.length > 1 && (
                  <Menu
                    label={t('hosts.newSession')}
                    heading={t('hosts.newSession')}
                    items={() =>
                      orderedHosts.map((h) => ({
                        label: h.name,
                        labelClassName: 'hosts-new-menu-label',
                        icon: <Server size={16} />,
                        hint: formatNewSessionHostMenuHint(h, orderedHosts, {
                          viaLabel: (name) => t('host.via', { name }),
                          relTime,
                          lastConnectedLabel: (when) => t('hosts.lastConnected', { when }),
                          neverConnectedLabel: t('hosts.neverConnected'),
                        }),
                        onSelect: () => {
                          newSessionBtnRef.current?.focus()
                          connect(h, undefined, getNewSessionBtn)
                        },
                      }))
                    }
                    button={(open, toggle) => (
                      <button
                        ref={newSessionBtnRef}
                        type="button"
                        className="hosts-new-btn"
                        aria-expanded={open}
                        aria-haspopup="menu"
                        onClick={toggle}
                      >
                        <Plus size={14} strokeWidth={2} aria-hidden="true" />
                        <span>{t('hosts.newSession')}</span>
                      </button>
                    )}
                  />
                )}
              </div>
              {shownRunning.length > 0 ? (
                <ul className="hosts-group">
                  {shownRunning.map((s) => (
                    <SessionRow
                      key={s.id}
                      s={s}
                      all={running}
                      stale={sessFailed}
                      coarse={coarse}
                      showMoreBtn={showMoreBtn}
                      swipeOpen={openSwipeId === s.id}
                      swipeDragging={draggingSwipeId === s.id}
                      onSwipeDrag={handleSwipeDrag}
                      onSwipeOpen={handleSwipeOpen}
                      onClose={(label, returnFocus) => closeSession(s, label, returnFocus)}
                    />
                  ))}
                </ul>
              ) : (
                <p className="hosts-live-empty">{t('hosts.sessionsEmpty')}</p>
              )}
            </section>
          )}

          {empty && showSharedSection && sharedSection}

          {onboardingModel.visible && !hasSearch && (
            <GettingStartedCard
              model={onboardingModel}
              busy={busyHost !== null}
              defaultCollapsed={isMobilePhone && !guideForceOpen && (hosts?.length ?? 0) > 0 && running.length > 0}
              onOpenSession={(hostId, sessionKind) => {
                const target = hosts?.find((h) => h.id === hostId)
                if (!target) return
                if (sessionKind === 'herdr') connect(target, { kind: 'herdr_new' })
                else if (sessionKind === 'tmux') connect(target, { kind: 'tmux_new' })
                else connect(target)
              }}
              onInstallHerdr={(hostId) => {
                const target = hosts?.find((h) => h.id === hostId)
                if (target) setOnboardingInstallHost(target)
              }}
              onHide={hideOnboarding}
            />
          )}

          {empty && !onboardingModel.visible && (
            <section className="hosts-empty" aria-labelledby="hosts-empty-title">
              <div className="hosts-empty-card">
                <Server className="hosts-empty-icon" size={22} strokeWidth={1.75} aria-hidden="true" />
                <h2 id="hosts-empty-title">{t('hosts.empty.title')}</h2>
                <p>{t('hosts.empty.short')}</p>
                <AppLink className="btn btn-primary" href="/hosts/new">
                  <Plus size={16} aria-hidden="true" />
                  {t('hosts.addFirst')}
                </AppLink>
                <button type="button" className="link-btn onboarding-reopen-link" onClick={reopenOnboarding}>
                  {t('onboarding.reopen')}
                </button>
              </div>
            </section>
          )}

          {!empty && showSharedSection && sharedSection}

          {hosts && hosts.length > 0 && shownHosts.length > 0 && (
            <section className="hosts-section" aria-labelledby="hosts-list-title" data-flip="hosts">
              <div className="hosts-sec-head">
                <h2 id="hosts-list-title">
                  {t('hosts.title')}
                  <span className="hosts-sec-count">{shownHosts.length}</span>
                </h2>
                {showSort && (
                  <Menu
                    label={t('hosts.order')}
                    items={() =>
                      (['name', 'recent'] as const).map((o) => ({
                        label: t(o === 'name' ? 'hosts.orderName' : 'hosts.orderRecent'),
                        checked: order === o,
                        icon: order === o ? <Check size={16} /> : <span className="menu-icon-space" />,
                        onSelect: () => {
                          setOrder(o)
                          local.set(HOST_ORDER, o)
                        },
                      }))
                    }
                    button={(open, toggle) => (
                      <button
                        type="button"
                        className="hosts-sort-btn"
                        aria-expanded={open}
                        aria-haspopup="menu"
                        onClick={toggle}
                      >
                        {t(order === 'name' ? 'hosts.orderName' : 'hosts.orderRecent')}
                        <ChevronDown size={14} aria-hidden="true" />
                      </button>
                    )}
                  />
                )}
              </div>
              <ul className="hosts-group">
                {shownHosts.map((h) => {
                  const mine = running.filter((x) => x.host_id === h.id)
                  const waitingCount = sessFailed ? 0 : waitingAgents(mine)
                  const meta = buildHostRowMeta({
                    host: h,
                    runningCount: mine.length,
                    waitingCount,
                    busy: busyHost === h.id,
                    relLastConnected: h.last_connected_at ? relTime(h.last_connected_at) : '',
                    tr: (k, p) => t(k as Parameters<typeof t>[0], p),
                  })
                  const disambig = hostDisambiguationText(h, hosts, {
                    relTime,
                    lastConnectedLabel: (when) => t('hosts.lastConnected', { when }),
                    neverConnectedLabel: t('hosts.neverConnected'),
                  })
                  const subtitle = formatHostSubtitle(h, hosts, (name) => t('host.via', { name }), disambig)
                  const accessBadge = computeHostAccessBadge(h, hosts)
                  return (
                    <HostRow
                      key={h.id}
                      host={h}
                      subtitle={subtitle}
                      meta={meta}
                      accessBadge={accessBadge}
                      busy={busyHost === h.id}
                      highlighted={highlightedHostId === h.id}
                      coarse={coarse}
                      tierCtx={hostTierCtx(h)}
                      menuItems={(returnFocus) => hostMenuItems(h, returnFocus)}
                      onConnect={() => connect(h)}
                      onHerdrInstalled={(st) => applyHostUpdate(h.id, st.host)}
                      onReopen={(kind) => connect(h, kind === 'herdr' ? { kind: 'herdr_new' } : undefined)}
                      onMuted={() => markHostMuted(h.id)}
                    />
                  )
                })}
              </ul>
            </section>
          )}
        </div>
        )}
      </main>
      {confirm}
      {dialogs}
      {code.dialog}
      {onboardingInstallHost && (
        <HerdrInstallDialog
          hostId={onboardingInstallHost.id}
          hostName={onboardingInstallHost.name}
          auth={onboardingInstallHost.auth}
          hostTarget={`${onboardingInstallHost.username}@${onboardingInstallHost.address}`}
          onInstalled={(st) => applyHostUpdate(onboardingInstallHost.id, st.host)}
          onOpenHerdr={() => {
            const target = onboardingInstallHost
            setOnboardingInstallHost(null)
            connect(target, { kind: 'herdr_new' })
          }}
          onClose={() => setOnboardingInstallHost(null)}
        />
      )}
    </>
  )
}

function SessionRow(props: {
  s: SessionInfo
  all: SessionInfo[]
  stale: boolean
  coarse: boolean
  showMoreBtn: boolean
  swipeOpen: boolean
  swipeDragging: boolean
  onSwipeDrag: (id: string | null) => void
  onSwipeOpen: (id: string | null) => void
  onClose: (label: string, returnFocus?: () => HTMLElement | null) => void
}) {
  const { s, all, stale, coarse, showMoreBtn, swipeOpen, swipeDragging, onSwipeDrag, onSwipeOpen, onClose } = props
  const which = sessionWhich(s, all)
  const mux = sessionMuxKind(s)
  const ag = sessionAgents(s)
  const model = buildSessionRowModel({
    session: s,
    which,
    agents: ag,
    stale,
    relCreated: relTime(s.created_at),
    tr: (k, p) => t(k as Parameters<typeof t>[0], p),
  })

  const frontRef = useRef<HTMLDivElement>(null)
  const moreBtnRef = useRef<HTMLButtonElement>(null)
  const lastTriggerRef = useRef<HTMLElement | null>(null)
  const getHit = useCallback(() => frontRef.current?.querySelector<HTMLElement>('.hosts-row-hit') ?? null, [])
  const suppressClickUntil = useRef(0)
  const swipeOpenRef = useRef(swipeOpen)
  swipeOpenRef.current = swipeOpen
  const onSwipeDragRef = useRef(onSwipeDrag)
  onSwipeDragRef.current = onSwipeDrag
  const onSwipeOpenRef = useRef(onSwipeOpen)
  onSwipeOpenRef.current = onSwipeOpen
  const touchModeRef = useRef<'idle' | 'pending' | 'swipe' | 'scroll'>('idle')

  const [dragOffset, setDragOffset] = useState<number | null>(null)
  const [dragging, setDragging] = useState(false)
  const [menuState, setMenuState] = useState<RowMenuState | null>(null)

  const getTrigger = useCallback(() => {
    const prev = lastTriggerRef.current
    if (prev && prev.isConnected) return prev
    return moreBtnRef.current ?? getHit() ?? frontRef.current
  }, [getHit])
  const closeMenu = useCallback(() => setMenuState(null), [])

  const openSheetMenu = useCallback(() => {
    lastTriggerRef.current = moreBtnRef.current ?? getHit()
    const rect = frontRef.current?.getBoundingClientRect() ?? new DOMRect(0, 0, 0, 0)
    setMenuState({ anchor: rect, at: 'below', sheet: true })
  }, [getHit])

  const openKeyboardMenu = useCallback(() => {
    const active = document.activeElement instanceof HTMLElement ? document.activeElement : null
    lastTriggerRef.current =
      active && frontRef.current?.contains(active) ? active : moreBtnRef.current ?? getHit()
    const anchorEl = moreBtnRef.current ?? frontRef.current
    const rect = anchorEl?.getBoundingClientRect() ?? new DOMRect(0, 0, 0, 0)
    setMenuState((cur) => cur ?? { anchor: rect, at: 'below', sheet: coarse })
  }, [coarse, getHit])

  // If external click/scroll or another row's swipe revoked drag ownership, clear local drag state.
  useEffect(() => {
    if (!swipeDragging && (dragging || dragOffset !== null)) {
      touchModeRef.current = 'idle'
      setDragging(false)
      setDragOffset(null)
    }
  }, [swipeDragging, dragging, dragOffset])

  useEffect(() => {
    const el = frontRef.current
    if (!el) return
    let x0 = 0
    let y0 = 0
    let lastDx = 0
    let lastOffset = 0
    let wasOpen = false
    let longPressed = false
    let longTimer: number | undefined

    const clearLong = () => {
      if (longTimer !== undefined) {
        window.clearTimeout(longTimer)
        longTimer = undefined
      }
    }

    const abortSwipe = (closeOpen: boolean) => {
      clearLong()
      const wasSwiping = touchModeRef.current === 'swipe'
      touchModeRef.current = 'idle'
      setDragging(false)
      setDragOffset(null)
      onSwipeDragRef.current(null)
      if (wasSwiping) {
        suppressClickUntil.current = Date.now() + 400
      }
      if (closeOpen) {
        onSwipeOpenRef.current(null)
      }
    }

    const onTouchStart = (e: TouchEvent) => {
      if (e.touches.length !== 1) {
        if (longPressed) {
          longPressed = false
          suppressClickUntil.current = Date.now() + LONG_PRESS_CLICK_SUPPRESS_MS
        }
        abortSwipe(touchModeRef.current === 'swipe')
        return
      }
      const target = e.target as Element | null
      if (target?.closest('.hosts-row-more')) return
      x0 = e.touches[0].clientX
      y0 = e.touches[0].clientY
      lastDx = 0
      longPressed = false
      wasOpen = swipeOpenRef.current
      lastOffset = wasOpen ? -SWIPE_ACTION_W : 0
      touchModeRef.current = 'pending'
      clearLong()
      longTimer = window.setTimeout(() => {
        longTimer = undefined
        if (touchModeRef.current !== 'pending') return
        touchModeRef.current = 'idle'
        longPressed = true
        suppressClickUntil.current = Infinity
        onSwipeOpenRef.current(null)
        openSheetMenu()
      }, LONG_PRESS_MS)
    }

    const onTouchMove = (e: TouchEvent) => {
      if (e.touches.length !== 1) {
        if (touchModeRef.current === 'swipe' || touchModeRef.current === 'pending') {
          abortSwipe(touchModeRef.current === 'swipe')
        }
        return
      }
      const mode = touchModeRef.current
      if (mode === 'idle' || mode === 'scroll') return
      const dx = e.touches[0].clientX - x0
      const dy = e.touches[0].clientY - y0
      lastDx = dx
      if (Math.hypot(dx, dy) > MOVE_CANCEL_PX) clearLong()
      if (mode === 'pending') {
        if (Math.abs(dx) < MOVE_CANCEL_PX && Math.abs(dy) < MOVE_CANCEL_PX) return
        if (shouldLockHorizontalSwipe({ dx, dy, startX: x0, wasOpen })) {
          touchModeRef.current = 'swipe'
          setDragging(true)
          onSwipeDragRef.current(s.id)
        } else {
          touchModeRef.current = 'scroll'
          return
        }
      }
      if (touchModeRef.current === 'swipe') {
        e.preventDefault()
        const base = wasOpen ? -SWIPE_ACTION_W : 0
        const raw = base + dx
        const next = raw > 0 ? 0 : raw < -SWIPE_ACTION_W ? -SWIPE_ACTION_W + (raw + SWIPE_ACTION_W) * 0.25 : raw
        lastOffset = next
        setDragOffset(next)
      }
    }

    const finishSwipe = (cancelled: boolean) => {
      clearLong()
      if (longPressed) {
        longPressed = false
        suppressClickUntil.current = Date.now() + LONG_PRESS_CLICK_SUPPRESS_MS
      }
      if (touchModeRef.current === 'swipe') {
        setDragging(false)
        setDragOffset(null)
        onSwipeDragRef.current(null)
        suppressClickUntil.current = Date.now() + 400
        const shouldOpen = !cancelled && (lastOffset < -SWIPE_ACTION_W * 0.45 || (!wasOpen && lastDx < -32))
        onSwipeOpenRef.current(shouldOpen ? s.id : null)
      } else if (cancelled) {
        setDragging(false)
        setDragOffset(null)
        onSwipeDragRef.current(null)
      }
      touchModeRef.current = 'idle'
    }

    const onTouchEnd = () => finishSwipe(false)
    const onTouchCancel = () => finishSwipe(true)

    el.addEventListener('touchstart', onTouchStart, { passive: true })
    el.addEventListener('touchmove', onTouchMove, { passive: false })
    el.addEventListener('touchend', onTouchEnd)
    el.addEventListener('touchcancel', onTouchCancel)
    return () => {
      clearLong()
      el.removeEventListener('touchstart', onTouchStart)
      el.removeEventListener('touchmove', onTouchMove)
      el.removeEventListener('touchend', onTouchEnd)
      el.removeEventListener('touchcancel', onTouchCancel)
    }
  }, [s.id, openSheetMenu])

  const isDraggingActive = dragging && swipeDragging && dragOffset !== null
  const effectiveOffset = isDraggingActive ? dragOffset : swipeOpen ? -SWIPE_ACTION_W : 0

  const closePol = sessionClosePolicy(s)
  const sessionMenuItems: MenuItem[] = [
    {
      label: t('hosts.open'),
      icon: <SquareTerminal size={16} />,
      href: '/t/' + s.id,
      onSelect: () => navigate('/t/' + s.id),
    },
    {
      label: t(closePol.actionKey),
      icon: closePol.disconnectOnly ? <X size={16} /> : <Trash2 size={16} />,
      danger: closePol.danger,
      separator: true,
      onSelect: () => onClose(model.confirmLabel, getTrigger),
    },
  ]

  return (
    <li
      className={
        'hosts-item hosts-swipe-item' +
        (swipeOpen ? ' is-swipe-open' : '') +
        (isDraggingActive ? ' is-swiping' : '')
      }
      data-swipe-id={s.id}
      data-flip={'l:' + s.id}
      data-flip-in=""
    >
      <div className="hosts-swipe-actions" aria-hidden={!swipeOpen || undefined}>
        <button
          type="button"
          className={closePol.disconnectOnly ? 'hosts-swipe-end hosts-swipe-disconnect' : 'hosts-swipe-end'}
          tabIndex={swipeOpen ? 0 : -1}
          aria-label={t(closePol.disconnectOnly ? 'hosts.disconnectNamed' : 'hosts.closeNamed', {
            name: joinLabel(s.host_name, model.confirmLabel),
          })}
          onClick={() => {
            onSwipeOpen(null)
            onClose(model.confirmLabel, () => getHit() ?? moreBtnRef.current)
          }}
        >
          {t(closePol.actionKey)}
        </button>
      </div>
      <div
        ref={frontRef}
        className={'hosts-row-shell hosts-swipe-front' + (isDraggingActive ? ' is-dragging' : '')}
        style={effectiveOffset ? { transform: `translateX(${effectiveOffset}px)` } : undefined}
        onKeyDown={(e) => {
          if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
            e.preventDefault()
            e.stopPropagation()
            openKeyboardMenu()
          }
        }}
        onContextMenu={(e) => {
          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
          e.preventDefault()
          const pt = (e.nativeEvent as PointerEvent).pointerType
          const fromKey = e.clientX === 0 && e.clientY === 0 && pt !== 'touch'
          if (fromKey) {
            openKeyboardMenu()
          } else if (!coarse) {
            lastTriggerRef.current = moreBtnRef.current ?? getHit()
            setMenuState({ anchor: new DOMRect(e.clientX, e.clientY, 0, 0), at: 'point', sheet: false })
          }
        }}
      >
        <AppLink
          className="hosts-row-hit"
          href={'/t/' + s.id}
          aria-label={joinLabel(s.host_name, model.confirmLabel)}
          aria-describedby={'sd-' + s.id}
          title={s.title || undefined}
          onClick={(e) => {
            if (Date.now() < suppressClickUntil.current) {
              e.preventDefault()
              e.stopPropagation()
              return
            }
            if (swipeOpen) {
              e.preventDefault()
              e.stopPropagation()
              onSwipeOpen(null)
            }
          }}
        />
        <span className="hosts-row-icon" aria-hidden="true">
          {/* (The session type is said once, by the badge after the title.) */}
          {model.iconKind === 'agent' ? <Bot size={19} strokeWidth={1.75} /> : <SquareTerminal size={19} strokeWidth={1.75} />}
        </span>
        <span className="hosts-row-body">
          <span className="hosts-row-title-wrap">
            <span className="hosts-row-title mux-name">{model.title}</span>
            {mux && <MuxBadge kind={mux} size={12} />}
          </span>
          <span className="hosts-row-sub mux-name" id={'sd-' + s.id}>
            {model.subtitle}
          </span>
        </span>
        <span className="hosts-row-trail">
          <button
            type="button"
            ref={moreBtnRef}
            className={'icon-btn hosts-row-more' + (showMoreBtn ? '' : ' is-sr-focus')}
            aria-label={joinLabel(t('common.more'), model.menuLabel)}
            aria-haspopup="menu"
            aria-expanded={!!menuState}
            onClick={(e) => {
              e.preventDefault()
              e.stopPropagation()
              lastTriggerRef.current = e.currentTarget
              const rect = e.currentTarget.getBoundingClientRect()
              setMenuState((cur) => (cur ? null : { anchor: rect, at: 'below', sheet: coarse }))
            }}
          >
            <MoreHorizontal size={16} />
          </button>
          <span className="hosts-row-end-slot">
            {model.needsAttention ? (
              <span className="hosts-attn-dot" role="img" aria-label={t('hosts.needsAttention')} />
            ) : (
              <ChevronRight className="hosts-row-chev" size={16} strokeWidth={1.75} aria-hidden="true" />
            )}
          </span>
        </span>
      </div>
      {menuState && (
        <MenuLayer
          label={model.menuLabel}
          heading={model.menuLabel}
          anchor={menuState.anchor}
          at={menuState.at}
          sheet={menuState.sheet}
          trigger={getTrigger}
          items={sessionMenuItems}
          onClose={closeMenu}
        />
      )}
    </li>
  )
}

function HostRow(props: {
  host: Host
  subtitle: string
  meta: { text: string; needsAttention: boolean; isCount: boolean }
  accessBadge: HostAccessBadgeModel
  busy: boolean
  highlighted?: boolean
  coarse: boolean
  tierCtx: AccessTierContext
  menuItems: (returnFocus?: () => HTMLElement | null) => MenuItem[]
  onConnect: () => void
  onHerdrInstalled: (st: { host?: Host }) => void
  onReopen: (kind: 'herdr' | 'mux') => void
  onMuted: () => void
}) {
  const {
    host: h,
    subtitle,
    meta,
    accessBadge,
    busy,
    highlighted,
    coarse,
    tierCtx,
    menuItems,
    onConnect,
    onHerdrInstalled,
    onReopen,
    onMuted,
  } = props

  const rowRef = useRef<HTMLDivElement>(null)
  const hitRef = useRef<HTMLButtonElement>(null)
  const moreBtnRef = useRef<HTMLButtonElement>(null)
  const lastTriggerRef = useRef<HTMLElement | null>(null)
  const suppressClickUntil = useRef(0)
  const [menuState, setMenuState] = useState<RowMenuState | null>(null)

  const getTrigger = useCallback(() => {
    const prev = lastTriggerRef.current
    if (prev && prev.isConnected) return prev
    return moreBtnRef.current ?? hitRef.current ?? rowRef.current
  }, [])
  const closeMenu = useCallback(() => setMenuState(null), [])

  const openSheetMenu = useCallback(() => {
    lastTriggerRef.current = moreBtnRef.current ?? hitRef.current
    const rect = rowRef.current?.getBoundingClientRect() ?? new DOMRect(0, 0, 0, 0)
    setMenuState({ anchor: rect, at: 'below', sheet: true })
  }, [])

  const openKeyboardMenu = useCallback(() => {
    const active = document.activeElement instanceof HTMLElement ? document.activeElement : null
    lastTriggerRef.current =
      active && rowRef.current?.contains(active) ? active : moreBtnRef.current ?? hitRef.current
    const anchorEl = moreBtnRef.current ?? rowRef.current
    const rect = anchorEl?.getBoundingClientRect() ?? new DOMRect(0, 0, 0, 0)
    setMenuState((cur) => cur ?? { anchor: rect, at: 'below', sheet: coarse })
  }, [coarse])

  useEffect(() => {
    const el = rowRef.current
    if (!el) return
    let active = false
    let longPressed = false
    let x0 = 0
    let y0 = 0
    let timer: number | undefined

    const cancel = () => {
      active = false
      if (timer !== undefined) {
        window.clearTimeout(timer)
        timer = undefined
      }
    }

    const onTouchStart = (e: TouchEvent) => {
      if (e.touches.length !== 1) {
        if (longPressed) {
          longPressed = false
          suppressClickUntil.current = Date.now() + LONG_PRESS_CLICK_SUPPRESS_MS
        }
        return cancel()
      }
      const target = e.target as Element | null
      if (target?.closest('.hosts-row-more, .access-tier-badge, .hosts-row-warn')) return
      active = true
      longPressed = false
      x0 = e.touches[0].clientX
      y0 = e.touches[0].clientY
      timer = window.setTimeout(() => {
        timer = undefined
        if (!active) return
        active = false
        longPressed = true
        suppressClickUntil.current = Infinity
        openSheetMenu()
      }, LONG_PRESS_MS)
    }

    const onTouchMove = (e: TouchEvent) => {
      if (!active || e.touches.length !== 1) return
      const dx = e.touches[0].clientX - x0
      const dy = e.touches[0].clientY - y0
      if (Math.hypot(dx, dy) > MOVE_CANCEL_PX) cancel()
    }

    const onTouchFinish = () => {
      cancel()
      if (longPressed) {
        longPressed = false
        suppressClickUntil.current = Date.now() + LONG_PRESS_CLICK_SUPPRESS_MS
      }
    }

    el.addEventListener('touchstart', onTouchStart, { passive: true })
    el.addEventListener('touchmove', onTouchMove, { passive: true })
    el.addEventListener('touchend', onTouchFinish)
    el.addEventListener('touchcancel', onTouchFinish)
    return () => {
      cancel()
      el.removeEventListener('touchstart', onTouchStart)
      el.removeEventListener('touchmove', onTouchMove)
      el.removeEventListener('touchend', onTouchFinish)
      el.removeEventListener('touchcancel', onTouchFinish)
    }
  }, [openSheetMenu])

  return (
    <li className={'hosts-item' + (highlighted ? ' is-just-added' : '')} data-host={h.id}>
      <div
        ref={rowRef}
        className="hosts-row-shell"
        onKeyDown={(e) => {
          if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
            e.preventDefault()
            e.stopPropagation()
            openKeyboardMenu()
          }
        }}
        onContextMenu={(e) => {
          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
          e.preventDefault()
          const pt = (e.nativeEvent as PointerEvent).pointerType
          const fromKey = e.clientX === 0 && e.clientY === 0 && pt !== 'touch'
          if (fromKey) {
            openKeyboardMenu()
          } else if (!coarse) {
            lastTriggerRef.current = moreBtnRef.current ?? hitRef.current
            setMenuState({ anchor: new DOMRect(e.clientX, e.clientY, 0, 0), at: 'point', sheet: false })
          }
        }}
      >
        <button
          ref={hitRef}
          type="button"
          className="hosts-row-hit"
          disabled={busy}
          aria-label={`${t('hosts.connect')} ${h.name}`}
          aria-describedby={'hd-' + h.id}
          onClick={(e) => {
            if (Date.now() < suppressClickUntil.current) {
              e.preventDefault()
              e.stopPropagation()
              return
            }
            onConnect()
          }}
        />
        <span className="hosts-row-icon" aria-hidden="true">
          <Server size={19} strokeWidth={1.75} />
        </span>
        <span className="hosts-row-body">
          <span className="hosts-row-title-wrap">
            <span className="hosts-row-title">{h.name}</span>
            <span className="hosts-row-badge">
              <AccessTierBadge
                ctx={tierCtx}
                onHerdrInstalled={onHerdrInstalled}
                onReopen={onReopen}
                onMuted={onMuted}
              />
            </span>
          </span>
          <span className="hosts-row-sub" id={'hd-' + h.id}>
            {subtitle}
          </span>
          {meta.text && (
            <span className="hosts-row-meta-sub">
              {meta.needsAttention && (
                <span className="hosts-attn-dot" role="img" aria-label={t('hosts.needsAttention')} />
              )}
              <span>{meta.text}</span>
            </span>
          )}
          {accessBadge.needsRepair && (
            <div className="hosts-access-row" onClick={(e) => e.stopPropagation()}>
              <span className="hosts-access-pill">
                <TriangleAlert size={13} aria-hidden="true" />
                <span>
                  {accessBadge.state === 'credential_unreadable'
                    ? t('hosts.access.unreadablePreserved')
                    : accessBadge.state === 'jump_unavailable'
                      ? t('hosts.access.jumpUnavailable')
                      : accessBadge.state === 'legacy_ask'
                        ? t('hosts.access.legacyAsk')
                        : h.access_reason === 'password_policy'
                          ? t('hosts.access.needsCredentialPolicy')
                          : t('hosts.access.needsCredential')}
                </span>
              </span>
              {accessBadge.downstreamCount > 0 && (
                <span className="hosts-access-impact">
                  {t('hosts.access.downstreamImpact', { n: accessBadge.downstreamCount })}
                </span>
              )}
              <span className="hosts-access-acts">
                {accessBadge.repairKind === 'repair_jump' && accessBadge.jumpHostId ? (
                  <AppLink className="hosts-row-warn" href={`/hosts/${accessBadge.jumpHostId}/edit?switchKey=1`}>
                    {t('hosts.access.repairJumpBtn')}
                  </AppLink>
                ) : (
                  <>
                    <AppLink className="hosts-row-warn" href={`/hosts/${h.id}/edit?switchKey=1`}>
                      {t('hosts.access.repairKeyBtn')}
                    </AppLink>
                    <AppLink className="hosts-row-warn" href={`/hosts/${h.id}/edit`}>
                      {t('hosts.access.repairBindBtn')}
                    </AppLink>
                  </>
                )}
              </span>
            </div>
          )}
        </span>
        <span className="hosts-row-trail">
          {meta.text && (
            <span className="hosts-row-meta">
              {meta.needsAttention && (
                <span className="hosts-attn-dot" role="img" aria-label={t('hosts.needsAttention')} />
              )}
              <span>{meta.text}</span>
            </span>
          )}
          <button
            type="button"
            ref={moreBtnRef}
            className="icon-btn hosts-row-more"
            aria-label={joinLabel(t('common.more'), h.name)}
            aria-haspopup="menu"
            aria-expanded={!!menuState}
            onClick={(e) => {
              e.preventDefault()
              e.stopPropagation()
              lastTriggerRef.current = e.currentTarget
              const rect = e.currentTarget.getBoundingClientRect()
              setMenuState((cur) => (cur ? null : { anchor: rect, at: 'below', sheet: coarse }))
            }}
          >
            <MoreHorizontal size={16} />
          </button>
          <ChevronRight className="hosts-row-chev" size={16} strokeWidth={1.75} aria-hidden="true" />
        </span>
      </div>
      {menuState && (
        <MenuLayer
          label={h.name}
          heading={h.name}
          anchor={menuState.anchor}
          at={menuState.at}
          sheet={menuState.sheet}
          trigger={getTrigger}
          items={menuItems(getTrigger)}
          onClose={closeMenu}
        />
      )}
    </li>
  )
}

function HostInspectorOverview({
  host: h,
  allHosts,
  accessBadge,
  sessions,
  busy,
  onConnect,
}: {
  host: Host
  allHosts: Host[]
  accessBadge: HostAccessBadgeModel
  sessions: SessionInfo[]
  busy: boolean
  onConnect: () => void
}) {
  const endpoint = `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`
  const jumpName = h.jump_host_id ? allHosts.find((x) => x.id === h.jump_host_id)?.name ?? `#${h.jump_host_id}` : null
  const authText =
    h.auth === 'key'
      ? t('host.authKey')
      : h.auth === 'password'
        ? t('host.authPassword')
        : t('hosts.access.legacyAsk')
  const caps = h.capabilities
  const capSummary: string[] = []
  if (caps?.herdr === 'installed') capSummary.push(caps.herdr_version ? `herdr ${caps.herdr_version}` : 'herdr')
  if (caps?.tmux === 'installed') capSummary.push(caps.tmux_version ? `tmux ${caps.tmux_version}` : 'tmux')
  if (h.corrald_running) capSummary.push('corrald')
  const showUpgrade = accessBadge.needsRepair || h.auth === 'password' || h.auth === 'ask'

  return (
    <div className="hosts-insp-overview">
      {showUpgrade && (
        <div className="hosts-insp-card is-warn">
          <div className="hosts-insp-card-head">
            <KeyRound size={14} aria-hidden="true" />
            <span>
              {accessBadge.state === 'credential_unreadable'
                ? t('hosts.access.unreadablePreserved')
                : accessBadge.state === 'jump_unavailable'
                  ? t('hosts.access.jumpUnavailable')
                  : accessBadge.state === 'legacy_ask'
                    ? t('hosts.access.legacyAsk')
                    : h.auth === 'password'
                      ? t('host.passwordMode.autoKey')
                      : t('hosts.access.needsCredential')}
            </span>
          </div>
          {accessBadge.downstreamCount > 0 && (
            <p className="hosts-insp-card-sub">
              {t('hosts.access.downstreamImpact', { n: accessBadge.downstreamCount })}
            </p>
          )}
          <div className="hosts-insp-card-acts">
            {accessBadge.repairKind === 'repair_jump' && accessBadge.jumpHostId ? (
              <AppLink className="btn" href={`/hosts/${accessBadge.jumpHostId}/edit?switchKey=1`}>
                {t('hosts.access.repairJumpBtn')}
              </AppLink>
            ) : (
              <AppLink className="btn" href={`/hosts/${h.id}/edit?switchKey=1`}>
                {t('hosts.access.repairKeyBtn')}
              </AppLink>
            )}
          </div>
        </div>
      )}

      <dl className="hosts-insp-kv">
        <div className="hosts-insp-kv-row">
          <dt>{t('hosts.col.address')}</dt>
          <dd className="mono">{endpoint}</dd>
        </div>
        <div className="hosts-insp-kv-row">
          <dt>{t('hosts.col.auth')}</dt>
          <dd>{authText}</dd>
        </div>
        {jumpName && (
          <div className="hosts-insp-kv-row">
            <dt>{t('host.jump')}</dt>
            <dd>{jumpName}</dd>
          </div>
        )}
        <div className="hosts-insp-kv-row">
          <dt>{t('hostDiag.envTitle')}</dt>
          <dd className="mono">{capSummary.length > 0 ? capSummary.join(' · ') : t('hostDiag.status.unknown')}</dd>
        </div>
        <div className="hosts-insp-kv-row">
          <dt>{t('hosts.col.recent')}</dt>
          <dd>{h.last_connected_at ? relTime(h.last_connected_at) : t('hosts.neverConnected')}</dd>
        </div>
      </dl>

      {sessions.length > 0 && (
        <div className="hosts-insp-sessions">
          <span className="hosts-insp-sec-label">{t('hosts.col.sessions')}</span>
          <ul className="hosts-insp-sess-list">
            {sessions.map((s) => (
              <li key={s.id}>
                <AppLink className="hosts-insp-sess-link" href={'/t/' + s.id}>
                  <SquareTerminal size={13} aria-hidden="true" />
                  <span className="desk-ellipsis">{sessionWhich(s, sessions)}</span>
                  <ChevronRight size={13} aria-hidden="true" />
                </AppLink>
              </li>
            ))}
          </ul>
        </div>
      )}

      <div className="hosts-insp-actions">
        <AppLink className="btn" href={`/hosts/${h.id}/edit`}>
          {t('hosts.inspector.fullEdit')}
        </AppLink>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={onConnect}>
          <SquareTerminal size={14} aria-hidden="true" />
          <span>{busy ? t('hosts.connecting') : t('hosts.connect')}</span>
        </button>
      </div>
    </div>
  )
}

function HostInspectorQuickEdit({
  host: h,
  onSaved,
}: {
  host: Host
  onSaved: (updated: Host) => void
}) {
  const toast = useToast()
  const [name, setName] = useState(h.name)
  const [autoDiscover, setAutoDiscover] = useState(h.auto_discover_agents ?? true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const endpoint = `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`
  const authText =
    h.auth === 'key'
      ? t('host.authKey')
      : h.auth === 'password'
        ? t('host.authPassword')
        : t('hosts.access.legacyAsk')

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      // Only update non-connection metadata inline so host fingerprint,
      // capability cache, and active port forwards are never wiped without
      // running the full connection test & host key verification flow.
      const updated = await api<Host>('PUT', `/api/hosts/${h.id}`, {
        name: name.trim() || h.address,
        address: h.address,
        port: h.port || 22,
        username: h.username,
        auth: h.auth,
        password: '',
        credential_id: h.auth === 'key' ? h.credential_id : null,
        jump_host_id: h.jump_host_id,
        tmux_socket: h.tmux_socket ?? '',
        auto_discover_agents: autoDiscover,
        version: h.version,
      })
      onSaved(updated)
      toast(t('hosts.savedToast', { name: updated.name }))
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="form hosts-insp-edit-form" onSubmit={(e) => void submit(e)} noValidate>
      <Field label={t('host.name')} htmlFor="insp-h-name" optional>
        <input
          id="insp-h-name"
          className="input"
          value={name}
          placeholder={h.address}
          onChange={(e) => setName(e.target.value)}
          disabled={busy}
        />
      </Field>
      <label className="host-discover-check">
        <input
          type="checkbox"
          checked={autoDiscover}
          disabled={busy}
          onChange={(e) => setAutoDiscover(e.target.checked)}
        />
        <span className="host-discover-text">
          <strong>{t('host.autoDiscover')}</strong>
          <small>{t('host.autoDiscoverHint')}</small>
        </span>
      </label>
      <div className="hosts-insp-readonly">
        <dl className="hosts-insp-kv">
          <div className="hosts-insp-kv-row">
            <dt>{t('hosts.col.address')}</dt>
            <dd className="mono">{endpoint}</dd>
          </div>
          <div className="hosts-insp-kv-row">
            <dt>{t('hosts.col.auth')}</dt>
            <dd>{authText}</dd>
          </div>
        </dl>
      </div>
      {error && (
        <p className="err" role="alert">
          {error}
        </p>
      )}
      <div className="hosts-insp-actions is-split">
        <AppLink className="btn" href={`/hosts/${h.id}/edit`}>
          {t('hosts.inspector.fullEdit')}
        </AppLink>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? t('common.saving') : t('common.save')}
        </button>
      </div>
    </form>
  )
}

function HostInspectorDiagnostics({
  host: initialHost,
  onHostUpdated,
}: {
  host: Host
  onHostUpdated: (updated: Host) => void
}) {
  const [host, setHost] = useState<Host>(initialHost)
  const [loading, setLoading] = useState(!initialHost.diagnostics)
  const [probing, setProbing] = useState(false)
  const [probeError, setProbeError] = useState('')
  const [copiedCmd, setCopiedCmd] = useState<string | null>(null)

  useEffect(() => {
    setHost(initialHost)
  }, [initialHost])

  useEffect(() => {
    let live = true
    setLoading(!initialHost.diagnostics)
    api<Host>('GET', `/api/hosts/${initialHost.id}`, undefined, { timeoutMs: 15000 })
      .then((fresh) => {
        if (!live) return
        setHost(fresh)
        setLoading(false)
      })
      .catch(() => {
        if (live) setLoading(false)
      })
    return () => {
      live = false
    }
  }, [initialHost.id])

  const recheck = async () => {
    if (probing) return
    setProbing(true)
    setProbeError('')
    try {
      const res = await api<HostCheck & { host?: Host; diagnostics?: HostDiagnostics }>(
        'POST',
        `/api/hosts/${host.id}/probe`,
        undefined,
        { timeoutMs: 60000 },
      )
      if (res.host) {
        setHost(res.host)
        onHostUpdated(res.host)
      } else if (res.diagnostics || res.capabilities) {
        const next = {
          ...host,
          capabilities: res.capabilities ?? host.capabilities,
          diagnostics: res.diagnostics ?? host.diagnostics,
        }
        setHost(next)
        onHostUpdated(next)
      }
      if (!res.ok) setProbeError(checkText(res, host.auth))
    } catch (e) {
      setProbeError(errorText(e))
    } finally {
      setProbing(false)
    }
  }

  const onCopyCommand = async (cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedCmd(cmd)
      window.setTimeout(() => setCopiedCmd((cur) => (cur === cmd ? null : cur)), 1500)
    }
  }

  if (loading && !host.diagnostics) {
    return <p className="loading">{t('common.loading')}</p>
  }
  return (
    <div className="hosts-insp-diag">
      <HostDiagnosticsPanel
        host={host}
        diagnostics={host.diagnostics ?? { corrald_state: 'not_installed', items: [] }}
        probing={probing}
        probeError={probeError}
        copiedCmd={copiedCmd}
        onRecheck={() => void recheck()}
        onCopyCommand={(cmd) => void onCopyCommand(cmd)}
      />
    </div>
  )
}
