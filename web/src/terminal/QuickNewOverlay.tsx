import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import { AlertTriangle, Check, ChevronLeft, ChevronRight, Copy, SlidersHorizontal, SquareTerminal, X } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, type Host, type SessionInfo } from '../api'
import { createMuxSession, estimateSize } from '../connect'
import { t, type I18nKey } from '../i18n'
import { navigate, usePath } from '../router'
import { copyText, Dialog, keysInUse, useMedia, useToast } from '../components/ui'
import { getPrefs } from '../prefs'
import { modalShown } from '../shown'
import { local } from '../storage'
import { AgentGlyph } from './agentIcons'
import { useRunningSessions } from './agents'
import { onMac, takenFromTerminal } from './pageKeys'
import { resolveHostNewMuxOptions } from './openPickerLogic'
import {
  isBadFolderFormatError,
  isReadyHerdrMeta,
  isUncertainNewAgentError,
  isValidAgentDir,
  readLastKindForHost,
  reconcileUncertainNewAgent,
  shouldPreserveNewAgentKey,
  writeLastKindForHost,
  writeRecentDirForHost,
  type NewAgentCheckResult,
  type NewAgentStartMeta,
  type StartableAgentKind,
  type UncertainNewAgentRef,
} from './newAgentPolicy'
import {
  buildQuickNewItems,
  buildQuickNewTargets,
  classifyLaunchDirError,
  decideQuickNewKey,
  formatQuickNewModel,
  formatShortQuickDir,
  isQuickNewDirBlocked,
  isQuickNewRowBlocked,
  pickInitialQuickNewItem,
  quickNewAriaKeyshortcuts,
  quickNewShortcutLabel,
  recordQuickNewTarget,
  resolveTerminalNoMuxPlan,
  stepQuickNewItem,
  stepQuickNewTarget,
  type LaunchDirErrorKind,
  type QuickNewItemId,
  type QuickNewItemRow,
  type QuickNewModelInfo,
} from './quickNewPolicy'

export const OPEN_QUICK_NEW = 'corral:open-quick-new'
export const QUICK_NEW_OPENED = 'corral:quick-new-opened'
export const QUICK_NEW_STARTED = 'corral:quick-new-started'
export const QUICK_NEW_OPEN_FULL = 'corral:quick-new-open-full'

export const QUICK_NEW_IS_MAC = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
export const QUICK_NEW_KEY = quickNewShortcutLabel(QUICK_NEW_IS_MAC)
export const QUICK_NEW_ARIA_KEY = quickNewAriaKeyshortcuts()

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

export interface QuickNewContext {
  hostId: number
  hostName?: string
  dir?: string
  sessionId?: string
}

let currentQuickNewCtx: QuickNewContext | null = null
export function setQuickNewContext(ctx: QuickNewContext | null) {
  currentQuickNewCtx = ctx ? { ...ctx } : null
}
export function getQuickNewContext(): QuickNewContext | null {
  return currentQuickNewCtx
}

export interface QuickNewOpenOpts {
  hostId?: number
  hostName?: string
}

let pendingOpenOpts: QuickNewOpenOpts | null = null
export function openQuickNew(opts?: QuickNewOpenOpts) {
  pendingOpenOpts = opts ? { ...opts } : {}
  window.dispatchEvent(new Event(OPEN_QUICK_NEW))
}

export interface QuickNewStartedPayload {
  s: SessionInfo
  pane: string
  first: string
  meta?: NewAgentStartMeta
}

let pendingStarted: QuickNewStartedPayload | null = null
export function dispatchQuickNewStarted(payload: QuickNewStartedPayload) {
  pendingStarted = payload
  window.dispatchEvent(new Event(QUICK_NEW_STARTED))
}
export function takeQuickNewStarted(): QuickNewStartedPayload | null {
  const v = pendingStarted
  pendingStarted = null
  return v
}

export interface QuickNewFullDialogOpts {
  hostId?: number
  hostName?: string
  sessionId?: string
  dir?: string
  kind?: StartableAgentKind
  lockHost?: boolean
  launchInfo?: AgentLaunchInfoResponse | null
  dirError?: LaunchDirErrorKind | 'bad_format'
}

let pendingFullOpts: QuickNewFullDialogOpts | null = null
export function requestFullNewAgentDialog(opts?: QuickNewFullDialogOpts) {
  pendingFullOpts = opts ? { ...opts } : {}
  window.dispatchEvent(new Event(QUICK_NEW_OPEN_FULL))
}
export function takeFullNewAgentDialogRequest(): QuickNewFullDialogOpts | null {
  const v = pendingFullOpts
  pendingFullOpts = null
  return v
}

export function clearQuickNewMemory() {
  currentQuickNewCtx = null
  pendingOpenOpts = null
  pendingFullOpts = null
  pendingStarted = null
}

export interface AgentLaunchInfoResponse {
  models?: Record<string, QuickNewModelInfo>
  preflight?: {
    dir_ok: boolean
    dir_error?: string
    agents?: Record<string, 'installed' | 'missing' | 'broken' | 'unknown'>
    backend?: string
    backend_ok: boolean
    backend_error?: string
    preflight_failed?: boolean
    checked_at?: number
  }
  inferred_from_config?: boolean
}

function formatEffortText(effort: string): string {
  const key = `convo.effort.${effort}` as I18nKey
  const translated = t(key)
  return translated === key ? effort : translated
}

function formatDirErrorText(kind: LaunchDirErrorKind | string | undefined, dir: string): string {
  const shortD = formatShortQuickDir(dir)
  if (kind === 'not_found') return t('newAgent.preflightDirNotFound', { dir: shortD })
  if (kind === 'not_dir') return t('newAgent.preflightDirNotDir', { dir: shortD })
  if (kind === 'not_accessible') return t('newAgent.preflightDirNotAccessible', { dir: shortD })
  return t('worktree.err.badFolder')
}

function preflightMessage(
  preflight: NonNullable<AgentLaunchInfoResponse['preflight']> | undefined,
  dir: string,
  selectedId: QuickNewItemId,
): string {
  if (!preflight || preflight.preflight_failed) return ''
  if (!preflight.dir_ok) {
    return formatDirErrorText(preflight.dir_error, dir)
  }
  if (!preflight.backend_ok && selectedId !== 'terminal') {
    if (preflight.backend_error === 'no_mux') return t('quickNew.noMuxHint')
    if (preflight.backend_error === 'tmux_unavailable') return t('newAgent.preflightTmuxUnavailable')
    return t('newAgent.preflightHerdrUnavailable')
  }
  return ''
}

export function QuickNewHost() {
  const [openOpts, setOpenOpts] = useState<QuickNewOpenOpts | null>(null)
  const openRef = useRef(false)
  openRef.current = openOpts !== null
  const toast = useToast()

  useEffect(() => {
    const onOpen = () => {
      const opts = pendingOpenOpts ?? {}
      pendingOpenOpts = null
      setOpenOpts(opts)
    }
    const onKey = (e: KeyboardEvent) => {
      const decision = decideQuickNewKey(e, {
        modalOpen: openRef.current || modalShown(),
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
      setOpenOpts({})
    }
    const offAuth = onAuthChange(() => {
      currentQuickNewCtx = null
      clearQuickNewMemory()
      setOpenOpts(null)
    })
    window.addEventListener(OPEN_QUICK_NEW, onOpen)
    window.addEventListener('keydown', onKey, true)
    return () => {
      offAuth()
      window.removeEventListener(OPEN_QUICK_NEW, onOpen)
      window.removeEventListener('keydown', onKey, true)
    }
  }, [toast])

  if (!openOpts) return null
  return (
    <QuickNewOverlay
      preferredHostId={openOpts.hostId}
      preferredHostName={openOpts.hostName}
      onClose={() => setOpenOpts(null)}
    />
  )
}

export function QuickNewOverlay({
  preferredHostId,
  preferredHostName,
  onClose,
}: {
  preferredHostId?: number
  preferredHostName?: string
  onClose: () => void
}) {
  const path = usePath()
  const phoneSheet = useMedia('(max-width: 599.98px)')
  const coarse = useMedia('(pointer: coarse)')
  const showHints = !coarse || keysInUse()
  const [kbdNav, setKbdNav] = useState(() => !coarse || keysInUse())
  const { sessions } = useRunningSessions(true, 10000)
  const [hosts, setHosts] = useState<Host[] | null>(null)
  const hostsPromiseRef = useRef<Promise<Host[]> | null>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const mountedRef = useRef(true)
  const submittingRef = useRef(false)

  useEffect(() => {
    mountedRef.current = true
    window.dispatchEvent(new Event(QUICK_NEW_OPENED))
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    let alive = true
    const p = api<Host[]>('GET', '/api/hosts')
      .then((list) => {
        if (alive) setHosts(list)
        return list
      })
      .catch(() => {
        if (alive) setHosts([])
        return [] as Host[]
      })
    hostsPromiseRef.current = p
    return () => {
      alive = false
    }
  }, [])

  const currentCtx = useMemo(() => getQuickNewContext(), [])
  const targets = useMemo(
    () =>
      buildQuickNewTargets({
        current: currentCtx,
        preferredHostId,
        preferredHostName,
        hosts: hosts ?? [],
        sessions: sessions ?? [],
        store: local,
      }),
    [currentCtx, preferredHostId, preferredHostName, hosts, sessions],
  )

  const [selectedTargetKey, setSelectedTargetKey] = useState<string>('')
  const activeTarget = useMemo(() => {
    if (!targets.length) return null
    if (selectedTargetKey) {
      const hit = targets.find((x) => x.key === selectedTargetKey)
      if (hit) return hit
    }
    return targets[0]
  }, [targets, selectedTargetKey])

  const activeHost = useMemo(
    () => (activeTarget && hosts ? hosts.find((h) => h.id === activeTarget.hostId) ?? null : null),
    [activeTarget, hosts],
  )
  const activeSession = useMemo(() => {
    if (!activeTarget || !sessions) return null
    const isRunningCapable = (s: SessionInfo) =>
      s.state === 'running' && (isReadyHerdrMeta(s) || s.persistence === 'tmux')
    if (activeTarget.sessionId) {
      const exact = sessions.find((s) => s.id === activeTarget.sessionId)
      if (exact && isRunningCapable(exact)) return exact
    }
    return (
      sessions.find((s) => s.host_id === activeTarget.hostId && s.state === 'running' && isReadyHerdrMeta(s)) ??
      sessions.find((s) => s.host_id === activeTarget.hostId && s.state === 'running' && s.persistence === 'tmux') ??
      null
    )
  }, [activeTarget, sessions])

  const [launchInfo, setLaunchInfo] = useState<AgentLaunchInfoResponse | null>(null)
  const launchInfoSeq = useRef(0)

  useEffect(() => {
    const seq = ++launchInfoSeq.current
    setLaunchInfo(null)
    if (!activeSession || !activeTarget) return
    let alive = true
    const qs = new URLSearchParams({ dir: activeTarget.dir }).toString()
    void api<AgentLaunchInfoResponse>('GET', `/api/sessions/${activeSession.id}/agent-launch-info?${qs}`, undefined, {
      timeoutMs: 4000,
    })
      .then((res) => {
        if (!alive || !mountedRef.current || seq !== launchInfoSeq.current) return
        setLaunchInfo(res)
      })
      .catch(() => {
        // Silent degradation: mark preflight as failed so stale cached host
        // capabilities (>5m) never block launch when the preflight request fails.
        if (!alive || !mountedRef.current || seq !== launchInfoSeq.current) return
        setLaunchInfo({
          preflight: { dir_ok: true, backend_ok: true, preflight_failed: true },
          inferred_from_config: true,
        })
      })
    return () => {
      alive = false
    }
  }, [activeSession?.id, activeTarget?.key])

  const items = useMemo(
    () =>
      buildQuickNewItems({
        hostAgents: activeHost?.capabilities?.agents,
        hostCapsCheckedAt: activeHost?.capabilities?.checked_at,
        preflightAgents: launchInfo?.preflight?.agents,
        preflightFailed: !!launchInfo?.preflight?.preflight_failed,
        models: launchInfo?.models,
      }),
    [
      activeHost?.capabilities?.agents,
      activeHost?.capabilities?.checked_at,
      launchInfo?.preflight?.agents,
      launchInfo?.preflight?.preflight_failed,
      launchInfo?.models,
    ],
  )

  const [selectedId, setSelectedId] = useState<QuickNewItemId>(() =>
    pickInitialQuickNewItem(items, readLastKindForHost(local, activeTarget?.hostId)),
  )
  const userPickedItemRef = useRef(false)
  const prevTargetKeyRef = useRef('')

  useEffect(() => {
    const tk = activeTarget?.key ?? ''
    if (tk !== prevTargetKeyRef.current) {
      prevTargetKeyRef.current = tk
      userPickedItemRef.current = false
      setExpandedInstallId(null)
      setError('')
      setBackendDirError(null)
      setUncertainRec(null)
      pendingLaunchRef.current = null
      pendingTmuxAttachRef.current = null
      if (createdMuxRef.current && createdMuxRef.current.hostId !== activeTarget?.hostId) {
        createdMuxRef.current = null
      }
      setSelectedId(pickInitialQuickNewItem(items, readLastKindForHost(local, activeTarget?.hostId)))
      return
    }
    if (!userPickedItemRef.current) {
      const curItem = items.find((x) => x.id === selectedId)
      if (!curItem || !curItem.installed) {
        setSelectedId(pickInitialQuickNewItem(items, readLastKindForHost(local, activeTarget?.hostId)))
      }
    }
  }, [activeTarget?.key, activeTarget?.hostId, items, selectedId])

  const [expandedInstallId, setExpandedInstallId] = useState<StartableAgentKind | null>(null)
  const [copiedKind, setCopiedKind] = useState<string | null>(null)
  const [busyItem, setBusyItem] = useState<QuickNewItemId | null>(null)
  const [checkingUncertain, setCheckingUncertain] = useState(false)
  const [uncertainRec, setUncertainRec] = useState<
    (UncertainNewAgentRef & { session: SessionInfo; hostName: string; targetKey: string }) | null
  >(null)
  const [error, setError] = useState('')
  const [backendDirError, setBackendDirError] = useState<LaunchDirErrorKind | 'bad_format' | null>(null)
  const backendDirBlocked = backendDirError !== null
  const pendingLaunchRef = useRef<{
    attemptSig: string
    targetSess: SessionInfo
    inSession: boolean
    dir: string
    itemId: QuickNewItemId
    key: string
  } | null>(null)
  const createdMuxRef = useRef<{ hostId: number; sess: SessionInfo; createdNewTmux: boolean } | null>(null)
  const pendingTmuxAttachRef = useRef<{
    sig: string
    r: { pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; in_session?: boolean; terminal?: boolean }
    targetSess: SessionInfo
    dir: string
    itemId: QuickNewItemId
    hostName: string
  } | null>(null)

  // Keep initial focus on the listbox across desktop, tablet, and phone so
  // Dialog's default focus trap never lands on the "<" target-switch button.
  const focusedListRef = useRef(false)
  useEffect(() => {
    if (focusedListRef.current || !listRef.current) return
    focusedListRef.current = true
    if (document.activeElement !== listRef.current) {
      listRef.current.focus({ preventScroll: true })
    }
  }, [hosts, sessions, targets.length])

  const preflightErr = useMemo(
    () => (activeTarget ? preflightMessage(launchInfo?.preflight, activeTarget.dir, selectedId) : ''),
    [launchInfo?.preflight, activeTarget, selectedId],
  )
  const dirBlocked = isQuickNewDirBlocked(launchInfo?.preflight) || backendDirBlocked
  const hasAnyModel = useMemo(() => items.some((x) => !!formatQuickNewModel(x.model, x.effort)), [items])

  const switchTarget = useCallback(
    (delta: -1 | 1) => {
      if (busyItem || targets.length <= 1 || !activeTarget) return
      const next = stepQuickNewTarget(targets, activeTarget.key, delta)
      if (next) setSelectedTargetKey(next.key)
    },
    [busyItem, targets, activeTarget],
  )

  const openMoreOptions = useCallback(() => {
    if (busyItem) return
    const selectedAgent = selectedId !== 'terminal' ? selectedId : undefined
    const handoffLaunchInfo: AgentLaunchInfoResponse | null = backendDirError
      ? {
          ...(launchInfo ?? { inferred_from_config: true }),
          preflight: {
            ...(launchInfo?.preflight ?? { dir_ok: false, backend_ok: true }),
            dir_ok: false,
            dir_error: backendDirError,
            preflight_failed: false,
          },
        }
      : launchInfo
    const opts: QuickNewFullDialogOpts = {
      ...(activeTarget
        ? {
            hostId: activeTarget.hostId,
            hostName: activeTarget.hostName,
            sessionId: activeSession?.id ?? activeTarget.sessionId,
            dir: activeTarget.dir,
          }
        : {}),
      ...(selectedAgent ? { kind: selectedAgent } : {}),
      lockHost: !!preferredHostId,
      launchInfo: handoffLaunchInfo,
      ...(backendDirError ? { dirError: backendDirError } : {}),
    }
    onClose()
    requestFullNewAgentDialog(opts)
    if (path !== '/agents') navigate('/agents')
  }, [busyItem, selectedId, activeTarget, activeSession?.id, preferredHostId, launchInfo, backendDirError, onClose, path])

  const finishAgentLaunch = useCallback(
    async (
      r: { pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; in_session?: boolean; terminal?: boolean },
      targetSess: SessionInfo,
      dir: string,
      itemId: QuickNewItemId,
      hostName: string,
      startAuthGen: number,
    ) => {
      const isStale = () => !mountedRef.current || authGen() !== startAuthGen
      if (isStale()) return
      const recordSuccess = () => {
        recordQuickNewTarget(local, { hostId: targetSess.host_id, hostName, dir })
        writeRecentDirForHost(local, targetSess.host_id, dir)
        if (itemId !== 'terminal') {
          writeLastKindForHost(local, targetSess.host_id, itemId)
        }
      }
      if (itemId === 'terminal' || r.terminal) {
        if (r.tmux && !r.in_session) {
          const opened = await api<SessionInfo>('POST', '/api/sessions', {
            host_id: targetSess.host_id,
            ...estimateSize(),
            open: {
              kind: 'tmux',
              name: r.tmux,
              ...(r.tmux_session_id ? { session_id: r.tmux_session_id } : {}),
              ...(r.tmux_socket !== undefined ? { tmux_socket: r.tmux_socket } : {}),
            },
          })
          if (isStale()) return
          recordSuccess()
          pendingLaunchRef.current = null
          pendingTmuxAttachRef.current = null
          createdMuxRef.current = null
          submittingRef.current = false
          onClose()
          navigate('/t/' + opened.id)
          return
        }
        recordSuccess()
        pendingLaunchRef.current = null
        pendingTmuxAttachRef.current = null
        createdMuxRef.current = null
        submittingRef.current = false
        onClose()
        navigate('/t/' + targetSess.id)
        return
      }
      if (r.tmux && !r.in_session) {
        const opened = await api<SessionInfo>('POST', '/api/sessions', {
          host_id: targetSess.host_id,
          cols: 160,
          rows: 50,
          open: {
            kind: 'tmux',
            name: r.tmux,
            ...(r.tmux_session_id ? { session_id: r.tmux_session_id } : {}),
            ...(r.tmux_socket !== undefined ? { tmux_socket: r.tmux_socket } : {}),
          },
        })
        if (isStale()) return
        recordSuccess()
        pendingLaunchRef.current = null
        pendingTmuxAttachRef.current = null
        createdMuxRef.current = null
        submittingRef.current = false
        onClose()
        dispatchQuickNewStarted({ s: opened, pane: '', first: '', meta: { kind: itemId, dir } })
        if (path !== '/agents') navigate('/agents')
        return
      }
      recordSuccess()
      pendingLaunchRef.current = null
      pendingTmuxAttachRef.current = null
      createdMuxRef.current = null
      submittingRef.current = false
      onClose()
      dispatchQuickNewStarted({ s: targetSess, pane: r.pane ?? '', first: '', meta: { kind: itemId, dir } })
      if (path !== '/agents') navigate('/agents')
    },
    [onClose, path],
  )

  const launchItem = useCallback(
    async (item: QuickNewItemRow) => {
      if (submittingRef.current || busyItem || !activeTarget) return
      setSelectedId(item.id)
      userPickedItemRef.current = true

      if (!item.installed && item.isAgent) {
        const k = item.id as StartableAgentKind
        setExpandedInstallId((cur) => (cur === k ? null : k))
        setError('')
        return
      }

      // Block launch cleanly when preflight or a prior launch confirmed the
      // target directory is missing/invalid or the agent backend is unavailable.
      if (isQuickNewRowBlocked(item, launchInfo?.preflight, backendDirBlocked)) {
        return
      }

      if (!isValidAgentDir(activeTarget.dir)) {
        setBackendDirError('bad_format')
        setError(t('worktree.err.badFolder'))
        return
      }

      const startAuthGen = authGen()
      const isStale = () => !mountedRef.current || authGen() !== startAuthGen
      submittingRef.current = true
      setBusyItem(item.id)
      setError('')
      setUncertainRec(null)

      try {
        const attachSig = `${activeTarget.key}\n${item.id}`
        if (pendingTmuxAttachRef.current && pendingTmuxAttachRef.current.sig === attachSig) {
          const pending = pendingTmuxAttachRef.current
          await finishAgentLaunch(
            pending.r,
            pending.targetSess,
            pending.dir,
            pending.itemId,
            pending.hostName,
            startAuthGen,
          )
          return
        }

        // Replay the exact bundle (targetSess, inSession, key) of an in-flight
        // or uncertain attempt even if the session list refreshed in the meantime.
        const replay =
          pendingLaunchRef.current && pendingLaunchRef.current.attemptSig === attachSig
            ? pendingLaunchRef.current
            : null
        let targetSess = replay ? replay.targetSess : activeSession
        let createdNewTmux = replay ? replay.inSession : false
        if (!targetSess && createdMuxRef.current && createdMuxRef.current.hostId === activeTarget.hostId) {
          targetSess = createdMuxRef.current.sess
          createdNewTmux = createdMuxRef.current.createdNewTmux
        }

        // Wait for in-flight /api/hosts before deciding mux vs plain shell so a
        // slow hosts response never causes Terminal to drop the target directory.
        let resolvedHost = activeHost
        if (!targetSess && hosts === null && hostsPromiseRef.current) {
          const list = await hostsPromiseRef.current
          if (isStale()) return
          resolvedHost = list.find((h) => h.id === activeTarget.hostId) ?? null
        }

        // Terminal when no mux session is running on the target host:
        // create a mux session first when herdr/tmux is available so the chosen
        // working directory is respected; otherwise fall back to a plain SSH
        // shell and record '~/' rather than an ignored non-home directory.
        if (item.id === 'terminal' && !targetSess) {
          const muxOpts = resolvedHost ? resolveHostNewMuxOptions(resolvedHost, sessions ?? []) : []
          const plan = resolveTerminalNoMuxPlan({ dir: activeTarget.dir, hasMuxOption: muxOpts.length > 0 })
          if (plan.mode === 'plain_shell') {
            const opened = await api<SessionInfo>('POST', '/api/sessions', {
              host_id: activeTarget.hostId,
              ...estimateSize(),
              verify_first_use: true,
              open: { kind: 'shell' },
            })
            if (isStale()) return
            recordQuickNewTarget(local, {
              hostId: activeTarget.hostId,
              hostName: activeTarget.hostName,
              dir: plan.recordDir,
            })
            submittingRef.current = false
            onClose()
            navigate('/t/' + opened.id)
            return
          }
        }

        // Agent (or terminal on a mux-capable host) with no running mux session: create herdr/tmux session first.
        if (!targetSess) {
          if (!resolvedHost) {
            setError(t('quickNew.noMuxHint'))
            setBusyItem(null)
            submittingRef.current = false
            return
          }
          const muxOpts = resolveHostNewMuxOptions(resolvedHost, sessions ?? [])
          if (muxOpts.length === 0) {
            setError(t('quickNew.noMuxHint'))
            setBusyItem(null)
            submittingRef.current = false
            return
          }
          const pick = muxOpts[0]
          const created = await createMuxSession({
            hostId: resolvedHost.id,
            kind: pick.kind,
            listedSocket: pick.kind === 'tmux_new' ? (resolvedHost.tmux_socket ?? '') : undefined,
          })
          if (isStale()) return
          const expected = pick.kind === 'herdr_new' ? 'herdr' : 'tmux'
          if (created.persistence !== expected) {
            void api('DELETE', '/api/sessions/' + created.id).catch(() => {})
            setError(
              t(expected === 'herdr' ? 'newAgent.createHerdrFallback' : 'newAgent.createTmuxFallback', {
                name: resolvedHost.name,
              }),
            )
            setBusyItem(null)
            submittingRef.current = false
            return
          }
          targetSess = created
          createdNewTmux = expected === 'tmux'
          createdMuxRef.current = { hostId: resolvedHost.id, sess: created, createdNewTmux }
        }

        const reqKey = replay ? replay.key : crypto.randomUUID()
        pendingLaunchRef.current = {
          attemptSig: attachSig,
          targetSess,
          inSession: createdNewTmux,
          dir: activeTarget.dir,
          itemId: item.id,
          key: reqKey,
        }
        const body = {
          dir: activeTarget.dir,
          kind: item.id,
          ...(createdNewTmux ? { in_session: true } : {}),
        }

        let createdResp: {
          pane?: string
          tmux?: string
          tmux_session_id?: string
          tmux_socket?: string
          in_session?: boolean
          terminal?: boolean
        } | null = null

        try {
          createdResp = await api<{
            pane?: string
            tmux?: string
            tmux_session_id?: string
            tmux_socket?: string
            in_session?: boolean
            terminal?: boolean
          }>('POST', `/api/sessions/${targetSess.id}/agents`, { ...body, key: reqKey }, { timeoutMs: 90000 })
          if (isStale()) return
        } catch (err) {
          if (isStale()) return
          const errCode = err instanceof ApiError ? err.code : undefined
          const uncertain = isUncertainNewAgentError(errCode)
          if (!shouldPreserveNewAgentKey(err instanceof ApiError ? err : undefined)) {
            pendingLaunchRef.current = null
          }
          if (!uncertain && err instanceof ApiError) {
            const dirErrKind = classifyLaunchDirError(err)
            if (dirErrKind) {
              const resolvedDirErr = isBadFolderFormatError(activeTarget.dir, err) ? 'bad_format' : dirErrKind
              setBackendDirError(resolvedDirErr)
              setError(
                resolvedDirErr === 'bad_format'
                  ? t('worktree.err.badFolder')
                  : formatDirErrorText(dirErrKind, activeTarget.dir),
              )
            } else if (err.code === 'herdr_unavailable') {
              setError(t('newAgent.preflightHerdrUnavailable'))
            } else if (err.code === 'start_failed') {
              const why = err.message || t('error.start_failed')
              setError(t('newAgent.failed', { why }))
            } else {
              setError(errorText(err))
            }
            setBusyItem(null)
            submittingRef.current = false
            return
          }

          // Reconcile uncertain outcome using the exact existing /agents/check contract.
          if (item.id !== 'terminal') {
            setCheckingUncertain(true)
            const reconciled = await reconcileUncertainNewAgent({
              maxAttempts: 4,
              delayMs: 1200,
              isAlive: () => !isStale(),
              check: () =>
                api<NewAgentCheckResult>(
                  'POST',
                  `/api/sessions/${targetSess!.id}/agents/check`,
                  { key: reqKey },
                  { timeoutMs: 12000 },
                ),
            })
            if (isStale()) return
            setCheckingUncertain(false)
            if (reconciled.outcome === 'found') {
              createdResp = reconciled.result
            } else if (reconciled.outcome === 'failed') {
              if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
                pendingLaunchRef.current = null
              }
              setError(reconciled.message || t('error.start_failed'))
              setBusyItem(null)
              submittingRef.current = false
              return
            } else if (reconciled.outcome === 'gone') {
              pendingLaunchRef.current = null
              setError(t('newAgent.paneGone'))
              setBusyItem(null)
              submittingRef.current = false
              return
            } else {
              setUncertainRec({
                sessionId: targetSess.id,
                session: targetSess,
                hostName: activeTarget.hostName,
                targetKey: activeTarget.key,
                dir: activeTarget.dir,
                kind: item.id,
                key: reqKey,
              })
              setError(t('newAgent.unknown'))
              setBusyItem(null)
              submittingRef.current = false
              return
            }
          } else {
            setError(errorText(err))
            setBusyItem(null)
            submittingRef.current = false
            return
          }
        }

        if (createdResp) {
          // Once POST /agents created a tmux session, remember the attach target
          // before POST /api/sessions so a transient attach error (e.g. 429 busy)
          // retries attaching instead of creating a duplicate tmux session.
          if (createdResp.tmux && !createdResp.in_session) {
            pendingTmuxAttachRef.current = {
              sig: attachSig,
              r: createdResp,
              targetSess,
              dir: activeTarget.dir,
              itemId: item.id,
              hostName: activeTarget.hostName,
            }
          }
          await finishAgentLaunch(createdResp, targetSess, activeTarget.dir, item.id, activeTarget.hostName, startAuthGen)
        }
      } catch (err) {
        if (isStale()) return
        setError(errorText(err))
        setBusyItem(null)
        submittingRef.current = false
      }
    },
    [busyItem, activeTarget, launchInfo?.preflight, backendDirBlocked, activeSession, activeHost, hosts, sessions, finishAgentLaunch, onClose],
  )

  const recheckUncertain = async () => {
    if (!uncertainRec || busyItem) return
    const startAuthGen = authGen()
    const isStale = () => !mountedRef.current || authGen() !== startAuthGen
    const rec = uncertainRec
    const recSess = rec.session
    submittingRef.current = true
    setBusyItem(rec.kind)
    setCheckingUncertain(true)
    setError('')
    try {
      const res = await reconcileUncertainNewAgent({
        maxAttempts: 2,
        delayMs: 800,
        isAlive: () => !isStale(),
        check: () =>
          api<NewAgentCheckResult>(
            'POST',
            `/api/sessions/${rec.sessionId}/agents/check`,
            { key: rec.key },
            { timeoutMs: 12000 },
          ),
      })
      if (isStale()) return
      if (res.outcome === 'found') {
        if (res.result.tmux && !res.result.in_session) {
          pendingTmuxAttachRef.current = {
            sig: `${rec.targetKey}\n${rec.kind}`,
            r: res.result,
            targetSess: recSess,
            dir: rec.dir,
            itemId: rec.kind,
            hostName: rec.hostName,
          }
        }
        try {
          await finishAgentLaunch(res.result, recSess, rec.dir, rec.kind, rec.hostName, startAuthGen)
        } catch (attachErr) {
          if (!isStale()) setError(errorText(attachErr))
        }
        return
      }
      if (res.outcome === 'gone') {
        pendingLaunchRef.current = null
        setUncertainRec(null)
        setError(t('newAgent.paneGone'))
      } else if (res.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: res.error, extra: res.extra })) {
          pendingLaunchRef.current = null
        }
        setUncertainRec(null)
        setError(res.message || t('error.start_failed'))
      } else {
        setError(t('newAgent.unknown'))
      }
    } finally {
      if (!isStale()) {
        setCheckingUncertain(false)
        setBusyItem(null)
        submittingRef.current = false
      }
    }
  }

  const copyInstallCmd = async (kind: string, cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedKind(kind)
      window.setTimeout(() => setCopiedKind((cur) => (cur === kind ? null : cur)), 1500)
    }
  }

  const onOverlayKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return
    if (busyItem) return
    if (!kbdNav && (e.key === 'ArrowDown' || e.key === 'ArrowUp' || e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'Tab')) {
      setKbdNav(true)
    }

    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const next = stepQuickNewItem(items, selectedId, e.key === 'ArrowDown' ? 1 : -1)
      userPickedItemRef.current = true
      setSelectedId(next)
      listRef.current?.focus()
      return
    }
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      if (targets.length > 1) {
        e.preventDefault()
        switchTarget(e.key === 'ArrowRight' ? 1 : -1)
      }
      return
    }
    if (!e.ctrlKey && !e.metaKey && !e.altKey && /^[1-9]$/.test(e.key)) {
      const digit = Number(e.key)
      const hit = items.find((x) => x.digit === digit)
      if (hit) {
        e.preventDefault()
        void launchItem(hit)
      }
      return
    }
    if (e.key === 'Enter') {
      const target = e.target as HTMLElement | null
      if (target && target.closest('button') && !target.closest('.quick-new-row')) {
        return
      }
      const hit = items.find((x) => x.id === selectedId)
      if (hit) {
        e.preventDefault()
        void launchItem(hit)
      }
    }
  }

  const loadingHosts = hosts === null && sessions === null
  const noHosts = !loadingHosts && targets.length === 0

  return (
    <Dialog
      title={t('quickNew.title')}
      onClose={onClose}
      busy={!!busyItem}
      sheet={phoneSheet}
      hideTitle
      initialFocus='[role="listbox"]'
      className="quick-new"
    >
      <div className="quick-new-shell" onKeyDown={onOverlayKeyDown}>
        <div className="quick-new-head">
          <h2 className="quick-new-title">{t('quickNew.title')}</h2>
          {activeTarget && (
            <div className="quick-new-target" role="group" aria-label={t('quickNew.targetList')}>
              {targets.length > 1 && (
                <button
                  type="button"
                  className="quick-new-nav"
                  aria-label={t('quickNew.prevTarget')}
                  title={t('quickNew.prevTarget')}
                  disabled={!!busyItem}
                  onClick={() => switchTarget(-1)}
                >
                  <ChevronLeft size={14} aria-hidden="true" />
                </button>
              )}
              <span
                className="quick-new-target-label"
                title={`${activeTarget.hostName} · ${activeTarget.dir}`}
              >
                <span className="quick-new-target-host">{activeTarget.hostName}</span>
                <span className="quick-new-target-sep" aria-hidden="true"> · </span>
                <span className="quick-new-target-dir">{formatShortQuickDir(activeTarget.dir)}</span>
              </span>
              {targets.length > 1 && (
                <button
                  type="button"
                  className="quick-new-nav"
                  aria-label={t('quickNew.nextTarget')}
                  title={t('quickNew.nextTarget')}
                  disabled={!!busyItem}
                  onClick={() => switchTarget(1)}
                >
                  <ChevronRight size={14} aria-hidden="true" />
                </button>
              )}
            </div>
          )}
          {phoneSheet && (
            <button
              type="button"
              className="quick-new-close"
              aria-label={t('common.close')}
              disabled={!!busyItem}
              onClick={onClose}
            >
              <X size={18} aria-hidden="true" />
            </button>
          )}
        </div>

        {(preflightErr || error) && (
          <div className="quick-new-alert" role="alert">
            <AlertTriangle size={15} className="quick-new-alert-ic" aria-hidden="true" />
            <div className="quick-new-alert-body">
              <p>{error || preflightErr}</p>
              {dirBlocked && (
                <p className="quick-new-alert-hint">
                  {t(targets.length > 1 ? 'quickNew.dirBlockedHintSwitch' : 'quickNew.dirBlockedHintMore')}
                </p>
              )}
              {uncertainRec && (
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={!!busyItem}
                  onClick={() => void recheckUncertain()}
                >
                  {t('newAgent.checkAgain')}
                </button>
              )}
            </div>
          </div>
        )}

        {loadingHosts ? (
          <div className="quick-new-empty">
            <p>{t('common.loading')}</p>
          </div>
        ) : noHosts ? (
          <div className="quick-new-empty">
            <p>{t('quickNew.noHosts')}</p>
          </div>
        ) : (
          <div
            ref={listRef}
            className={'quick-new-list' + (kbdNav ? ' is-kbd' : '')}
            role="listbox"
            tabIndex={0}
            aria-label={t('quickNew.agentList')}
            aria-activedescendant={'qn-opt-' + selectedId}
          >
            {items.map((item) => {
              const selected = selectedId === item.id
              const launching = busyItem === item.id
              const rowBlocked = isQuickNewRowBlocked(item, launchInfo?.preflight, backendDirBlocked)
              const label = item.id === 'terminal' ? t('quickNew.terminal') : t(`newAgent.kind.${item.id}`)
              const modelText = item.installed ? formatQuickNewModel(item.model, item.effort, formatEffortText) : ''
              const isExpanded = !item.installed && item.isAgent && expandedInstallId === item.id
              return (
                <div key={item.id} className="quick-new-item-wrap">
                  <button
                    id={'qn-opt-' + item.id}
                    type="button"
                    role="option"
                    tabIndex={-1}
                    aria-selected={selected}
                    aria-disabled={!item.installed || rowBlocked || undefined}
                    aria-expanded={!item.installed && item.isAgent ? isExpanded : undefined}
                    disabled={!!busyItem && !launching}
                    className={
                      'quick-new-row' +
                      (selected ? ' is-selected' : '') +
                      (!item.installed ? ' is-uninstalled' : '') +
                      (rowBlocked ? ' is-blocked' : '') +
                      (launching ? ' is-busy' : '')
                    }
                    onMouseEnter={() => {
                      if (!busyItem) {
                        userPickedItemRef.current = true
                        setSelectedId(item.id)
                      }
                    }}
                    onClick={() => void launchItem(item)}
                  >
                    <span className="quick-new-ic" aria-hidden="true">
                      {item.id === 'terminal' ? (
                        <SquareTerminal size={18} strokeWidth={1.8} />
                      ) : (
                        <AgentGlyph program={item.id} size={18} />
                      )}
                    </span>
                    <span className="quick-new-name">{label}</span>
                    <span className="quick-new-meta">
                      {launching ? (
                        <span className="quick-new-status">
                          {checkingUncertain ? t('newAgent.checking') : t('quickNew.starting', { name: label })}
                        </span>
                      ) : !item.installed ? (
                        <span className="quick-new-uninstalled">{t('quickNew.notInstalled')}</span>
                      ) : modelText ? (
                        <span
                          className="quick-new-model"
                          title={
                            item.modelSource === 'env'
                              ? modelText
                              : `${modelText} · ${t('newAgent.modelInferredHint')}`
                          }
                        >
                          {modelText}
                        </span>
                      ) : null}
                    </span>
                    <kbd className="quick-new-digit" aria-hidden="true">
                      {item.digit}
                    </kbd>
                  </button>
                  {isExpanded && item.installCmd && (
                    <div className="quick-new-install" role="region" aria-label={label}>
                      <p className="quick-new-install-msg">
                        {t('quickNew.installMissing', { cmd: item.id })}
                      </p>
                      <div className="quick-new-install-cmd">
                        <code>{item.installCmd}</code>
                        <button
                          type="button"
                          className="btn btn-sm quick-new-copy"
                          aria-label={copiedKind === item.id ? t('common.copied') : t('common.copy')}
                          onClick={() => void copyInstallCmd(item.id, item.installCmd!)}
                        >
                          {copiedKind === item.id ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                        </button>
                      </div>
                      <p className="quick-new-install-note">{t('quickNew.installNoAuto')}</p>
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}

        <div className="quick-new-foot">
          <div className="quick-new-hints">
            {showHints && (
              <>
                <span className="quick-new-hint">
                  <kbd>↑↓</kbd> {t('quickNew.hintSelect')}
                </span>
                {targets.length > 1 && (
                  <span className="quick-new-hint">
                    <kbd>←→</kbd> {t('quickNew.hintTarget')}
                  </span>
                )}
                <span className="quick-new-hint">
                  <kbd>↵</kbd> {t('quickNew.hintStart')}
                </span>
                <span className="quick-new-hint">
                  <kbd>Esc</kbd> {t('quickNew.hintClose')}
                </span>
              </>
            )}
            {hasAnyModel && (
              <span className="quick-new-inferred" title={t('newAgent.modelInferredHint')}>
                {t('quickNew.inferredNote')}
              </span>
            )}
          </div>
          <button
            type="button"
            className="quick-new-more"
            disabled={!!busyItem}
            onClick={openMoreOptions}
          >
            <SlidersHorizontal size={13} aria-hidden="true" />
            <span>{t('quickNew.moreOptions')}</span>
          </button>
        </div>
      </div>
    </Dialog>
  )
}
