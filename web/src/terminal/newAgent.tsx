import { useEffect, useMemo, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { Bot, Check, ChevronDown, Copy, Download, Folder, GitFork, History, RefreshCw, RotateCw, Search, X } from 'lucide-react'
import { api, ApiError, errorText, type Host, type SessionInfo } from '../api'
import { formatShortDate, t } from '../i18n'
import { Confirm, copyText, Dialog, Menu, useToast, type MenuItem } from '../components/ui'
import { HerdrInstallDialog } from '../components/HerdrInstallDialog'
import { ListboxSelect } from '../components/ListboxSelect'
import { LlmProviderIcon } from '../components/LlmProviderIcon'
import { inferModelProvider, resolveModelProvider } from '../lib/llmProviders'
import { local } from '../storage'
import { AgentGlyph } from './agentIcons'
import { paneName } from './agents'
import { SessionOptionRow } from './muxIcons'
import { sessionOptionLabel } from './sessionName'
import { RemoteDirPickerDialog } from './RemoteDirPickerDialog'
import { WorktreePickerDialog } from './WorktreePickerDialog'
import { fetchHostWorktrees, recordCreatedWorktree } from './worktreeCache'
import { computeScopeDirs, type RunningAgentRef } from './worktreeLogic'
import {
  AGENT_INSTALL_GUIDES,
  agentModelFlightKey,
  AgentModelFlightTracker,
  agentSupportsStartupModel,
  classifyNewAgentSessions,
  collectRunningAgentSessions,
  collectRunningOpenCodeDirs,
  computeHostDefaultDir,
  computeHostDirs,
  isBadFolderFormatError,
  isReadyHerdrMeta,
  isUncertainNewAgentError,
  isValidAgentDir,
  isValidStartupModel,
  matchRunningAgentSession,
  modelRefreshErrorKey,
  pickDefaultAgentKind,
  readLastKindForHost,
  reconcileUncertainNewAgent,
  resolveHostAgentKinds,
  resolveNewAgentDraft,
  shouldAutoFetchAgentModels,
  shouldPreserveNewAgentKey,
  STARTABLE_AGENT_KINDS,
  writeLastKindForHost,
  writeRecentDirForHost,
  type NewAgentCheckResult,
  type NewAgentStartMeta,
  type StartableAgentKind,
  type UncertainNewAgentRef,
} from './newAgentPolicy'
import { pickInstallHerdrTarget } from './accessHint'
import { normalizeSendText } from './sendText'
import { resolveInitialAgentSession } from '../paletteLogic'

// A new agent from the conversation page: from a herdr session, a workspace
// of its own in a folder, the agent started there; from a tmux session, a
// tmux session of its own, a terminal opened on it here (or a conversation
// of before searched across all folders and resumed, or copied); its first
// message, if one is written, waits in its composer. See the gateway's apiNewAgent.

export const NEW_AGENT = 'corral:new-agent' // (asked from the list: the page opens this)
// Asked from elsewhere (the command palette), the agents' page perhaps not
// there yet: kept until it is, and takes it as it comes.
export type NewAgentAsk = { hostId?: number; hostName?: string }
let newAgentAsked: NewAgentAsk | null = null
export function askNewAgent(opts?: NewAgentAsk) {
  newAgentAsked = opts ? { ...opts } : {}
  window.dispatchEvent(new Event(NEW_AGENT))
}
export function takeNewAgentAsk(): NewAgentAsk | null {
  const v = newAgentAsked
  newAgentAsked = null
  return v
}

export interface NewSubagentParent {
  sessionId: string
  pane: string
  title: string
  dir: string
  ws?: string
}

type Kind = StartableAgentKind
type SearchKind = Kind | 'pi'
type Placement = 'split' | 'workspace'
type TabMode = 'new' | 'resume'
type OldSession = { id: string; kind: SearchKind; dir: string; modified: number; title?: string; first?: string }
type CachedModelChoice = { value: string; label: string; desc?: string; provider?: string }
type ModelListSource = 'detected' | 'fallback' | 'none'
type AgentModelsResponse = {
  models?: CachedModelChoice[]
  source?: ModelListSource
  can_refresh?: boolean
  refreshed?: boolean
  refresh_error?: string
}
const CUSTOM_MODEL = '__custom__'
const agentModelFlights = new AgentModelFlightTracker<AgentModelsResponse>()

// pi is read-only in phase 1: a searched pi session can only be opened if it is
// already running; closed pi sessions cannot be resumed from this dialog.
export function canResumeOldSession(kind: string, isRunning: boolean): boolean {
  return kind !== 'pi' || isRunning
}

const LAST_SESSION = 'corral.newAgentLastSession'
const readLastSession = (): string | undefined => {
  try {
    return local.get(LAST_SESSION) || undefined
  } catch {
    return undefined
  }
}
const keepLastSession = (id: string) => {
  try {
    if (id) local.set(LAST_SESSION, id)
  } catch {
    /* not kept */
  }
}

const SUB_PLACEMENT = 'corral.subagentPlacement'
const lastPlacement = (): Placement => (local.get(SUB_PLACEMENT) === 'workspace' ? 'workspace' : 'split')

const herdrOf = (s: SessionInfo) => (isReadyHerdrMeta(s) && s.meta?.t === 'herdr' ? s.meta : null)

function shortDir(p: string): string {
  const s = p.replace(/^\/(?:home|Users)\/[^/]+/, '~').replace(/\/+$/, '') || '/'
  if (s.length <= 38) return s
  const parts = s.split('/').filter(Boolean)
  return parts.length >= 2 ? '…/' + parts.slice(-2).join('/') : s
}

function relativeTime(ms: number): string {
  if (!ms) return ''
  const diff = Math.max(0, Date.now() - ms)
  const mins = Math.floor(diff / 60000)
  if (mins < 1) return t('newAgent.justNow')
  if (mins < 60) return t('newAgent.minsAgo', { n: mins })
  const hrs = Math.floor(mins / 60)
  if (hrs < 24) return t('newAgent.hoursAgo', { n: hrs })
  const days = Math.floor(hrs / 24)
  if (days < 7) return t('newAgent.daysAgo', { n: days })
  return formatShortDate(ms)
}

function matchSessionTokens(s: OldSession, q: string): boolean {
  const toks = q.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (!toks.length) return true
  const hay = `${s.kind} ${s.dir} ${s.title ?? ''} ${s.first ?? ''} ${s.id}`.toLowerCase()
  return toks.every((tok) => hay.includes(tok))
}

export function NewAgentDialog({
  sessions,
  parent,
  currentSessionId,
  initialHostId,
  initialHostName,
  onDone,
  onOpen,
  onViewList,
  onInstallHerdr,
  onClose,
}: {
  sessions: SessionInfo[]
  parent?: NewSubagentParent
  currentSessionId?: string
  initialHostId?: number
  initialHostName?: string
  onDone: (s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) => void
  onOpen: (s: SessionInfo, pane: string) => void
  onViewList?: () => void
  onInstallHerdr?: (host: Host) => void
  onClose: () => void
}) {
  // (Where one may be started: herdr's sessions, and tmux's — locked to parent's herdr session for subagents.)
  const { ready: herdrs, pendingState: sessionPendingState } = classifyNewAgentSessions(sessions, {
    parentSessionId: parent?.sessionId,
  })
  const [availHosts, setAvailHosts] = useState<Host[]>([])
  const [installHostId, setInstallHostId] = useState<number>(0)
  const [inlineInstallHost, setInlineInstallHost] = useState<Host | null>(null)
  useEffect(() => {
    let alive = true
    void api<Host[]>('GET', '/api/hosts')
      .then((list) => {
        if (!alive) return
        setAvailHosts(list)
        if (herdrs.length === 0 && !parent) {
          const preferred = pickInstallHerdrTarget(list, sessions)
          if (preferred) setInstallHostId(preferred.id)
        }
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [herdrs.length, parent, sessions])
  const [hostLock, setHostLock] = useState<number | undefined>(parent ? undefined : initialHostId)
  const hostLockCheck = !parent && hostLock ? classifyNewAgentSessions(sessions, { hostLock }) : null
  const [sid, setSid] = useState(
    () =>
      resolveInitialAgentSession({
        herdrs,
        parentSessionId: parent?.sessionId,
        initialHostId,
        currentSessionId,
        lastUsedSessionId: readLastSession(),
      }).sid,
  )
  const sess = herdrs.find((s) => s.id === sid)
  const formRef = useRef<HTMLFormElement>(null)
  const staticSessionRef = useRef<HTMLDivElement>(null)
  const recoverSessionFocusRef = useRef(false)
  const sessionFieldHadFocusRef = useRef(false)
  const prevShowStaticSessionRef = useRef(!parent && herdrs.length === 1 && !!sess)
  const showStaticSession = !parent && herdrs.length === 1 && !!sess
  useEffect(() => {
    const prev = prevShowStaticSessionRef.current
    prevShowStaticSessionRef.current = showStaticSession
    if (!showStaticSession) return
    const active = typeof document !== 'undefined' ? document.activeElement : null
    const focusDropped =
      !active ||
      active === document.body ||
      active === document.documentElement ||
      !active.isConnected
    const hadPickerFocus = sessionFieldHadFocusRef.current
    sessionFieldHadFocusRef.current = false
    const explicitRecover = recoverSessionFocusRef.current
    recoverSessionFocusRef.current = false
    if (explicitRecover || (!prev && hadPickerFocus && focusDropped)) {
      staticSessionRef.current?.focus?.()
    }
  }, [showStaticSession])
  const currentHost = useMemo(() => (sess ? availHosts.find((h) => h.id === sess.host_id) ?? null : null), [availHosts, sess])
  const { kinds: visibleKinds, known: kindsKnown, unknownKinds, piInstalled } = useMemo(
    () => resolveHostAgentKinds(currentHost?.capabilities?.agents),
    [currentHost?.capabilities?.agents],
  )
  const unknownKindSet = useMemo(() => new Set(unknownKinds), [unknownKinds])
  const noneInstalled = kindsKnown && visibleKinds.length === 0
  const [recheckingAgents, setRecheckingAgents] = useState(false)
  const [recheckErr, setRecheckErr] = useState('')
  const [copiedGuide, setCopiedGuide] = useState<string | null>(null)
  const recheckHostAgents = async () => {
    if (!sess || recheckingAgents) return
    setRecheckingAgents(true)
    setRecheckErr('')
    try {
      const r = await api<{ ok: boolean; host?: Host }>('POST', `/api/hosts/${sess.host_id}/probe`, undefined, { timeoutMs: 60000 })
      if (r.host) {
        setAvailHosts((prev) => prev.map((h) => (h.id === r.host!.id ? r.host! : h)))
      } else {
        const fresh = await api<Host>('GET', `/api/hosts/${sess.host_id}`)
        setAvailHosts((prev) => prev.map((h) => (h.id === fresh.id ? fresh : h)))
      }
    } catch (e) {
      setRecheckErr(errorText(e))
    } finally {
      setRecheckingAgents(false)
    }
  }
  const copyGuideCmd = async (kindKey: string, cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedGuide(kindKey)
      window.setTimeout(() => setCopiedGuide((cur) => (cur === kindKey ? null : cur)), 1500)
    }
  }
  const requestedHostMissing = !parent && !!hostLock && !herdrs.some((s) => s.host_id === hostLock)
  const sessionGone = !parent && !sess && herdrs.length > 0 && !requestedHostMissing
  // (Folders the agents on this host work in, then the ones started on this host lately.)
  const dirs = useMemo(() => computeHostDirs(sess, local, parent?.dir), [sess, parent?.dir])

  const [tab, setTab] = useState<TabMode>('new')
  const [defaultDir, setDefaultDir] = useState(() => computeHostDefaultDir(sess, local, parent?.dir))
  const [dir, setDir] = useState(() => defaultDir)
  const lastDirHostId = useRef<number | null>(sess?.host_id ?? null)
  useEffect(() => {
    if (parent) return
    const hostId = sess?.host_id ?? null
    if (hostId === null || hostId <= 0) return
    if (lastDirHostId.current !== null && lastDirHostId.current !== hostId) {
      const nextDefault = computeHostDefaultDir(sess, local)
      setDefaultDir(nextDefault)
      setDir(nextDefault)
      setScopeDirCount(1)
      setFork(false)
      setWorktree(false)
      setWorktreeBranch('')
      setPicked(null)
      setPool(null)
      setPoolError(null)
      setPoolWarnings([])
      setError('')
    } else if (lastDirHostId.current === null && dir === '~/') {
      const nextDefault = computeHostDefaultDir(sess, local)
      setDefaultDir(nextDefault)
      setDir(nextDefault)
    }
    lastDirHostId.current = hostId
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sess?.host_id, parent])
  const [kind, setKind] = useState<Kind>(
    () => pickDefaultAgentKind(STARTABLE_AGENT_KINDS, readLastKindForHost(local, sess?.host_id)) ?? 'claude',
  )
  const manualKindHost = useRef<number | null>(null)
  useEffect(() => {
    const hostId = sess?.host_id ?? 0
    if (visibleKinds.length === 0) return
    const manualHere = manualKindHost.current === hostId && visibleKinds.includes(kind)
    if (manualHere) return
    const next = pickDefaultAgentKind(visibleKinds, readLastKindForHost(local, hostId), unknownKinds)
    if (next && next !== kind) setKind(next)
  }, [sess?.host_id, visibleKinds, unknownKinds, kind])
  const [modelChoice, setModelChoice] = useState<string>('')
  const [customModel, setCustomModel] = useState<string>('')
  const [cachedModels, setCachedModels] = useState<CachedModelChoice[]>([])
  const [modelSource, setModelSource] = useState<ModelListSource>('none')
  const [canRefreshModels, setCanRefreshModels] = useState(false)
  const [modelLoadFailed, setModelLoadFailed] = useState(false)
  const [modelRetryTick, setModelRetryTick] = useState(0)
  const [fetchingModels, setFetchingModels] = useState(false)
  const [refreshingModels, setRefreshingModels] = useState(false)
  const [refreshNotice, setRefreshNotice] = useState('')
  const [dirPickerOpen, setDirPickerOpen] = useState(false)
  const [wtPickerOpen, setWtPickerOpen] = useState(false)
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const browseDirBtn = useRef<HTMLButtonElement>(null)
  const wtPickerBtn = useRef<HTMLButtonElement>(null)
  const customModelInput = useRef<HTMLInputElement>(null)
  const modelReqSeq = useRef(0)
  const prevModelTargetRef = useRef('')
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])
  const sessId = sess?.id ?? ''
  const sessHostId = sess?.host_id ?? 0
  useEffect(() => {
    const seq = ++modelReqSeq.current
    const targetKey = `${sessId}|${sessHostId}|${kind}`
    if (prevModelTargetRef.current !== targetKey) {
      prevModelTargetRef.current = targetKey
      setModelChoice('')
      setCustomModel('')
    }
    setCachedModels([])
    setModelSource('none')
    setCanRefreshModels(false)
    setModelLoadFailed(false)
    setFetchingModels(false)
    setRefreshingModels(false)
    setRefreshNotice('')
    if (!sessId || noneInstalled || !agentSupportsStartupModel(kind)) {
      return
    }
    let alive = true
    const reqKind = kind
    const flightKey = agentModelFlightKey(sessHostId, sessId, reqKind)
    const isCurrent = () => alive && mountedRef.current && seq === modelReqSeq.current

    const applyRefreshResult = (rr: AgentModelsResponse) => {
      if (!isCurrent()) return
      const nextList = Array.isArray(rr.models) ? rr.models : []
      setCachedModels(nextList)
      setModelSource(rr.source ?? (nextList.length > 0 ? 'detected' : 'none'))
      setCanRefreshModels(!!rr.can_refresh)
      setModelLoadFailed(false)
      if (rr.refreshed === false) {
        setRefreshNotice(t(modelRefreshErrorKey(reqKind, rr.refresh_error)))
      }
    }

    const attachRefresh = (p: Promise<AgentModelsResponse>, restoreCacheOnError = false) => {
      setFetchingModels(true)
      setRefreshingModels(true)
      setRefreshNotice('')
      void p
        .then(applyRefreshResult)
        .catch((err) => {
          if (!isCurrent()) return
          const code = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted') ? 'timeout' : undefined
          setRefreshNotice(t(modelRefreshErrorKey(reqKind, code)))
          if (restoreCacheOnError) {
            void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}`)
              .then((r) => {
                if (!isCurrent()) return
                const list = Array.isArray(r.models) ? r.models : []
                setCachedModels(list)
                setModelSource(r.source ?? (list.length > 0 ? 'detected' : 'none'))
                setCanRefreshModels(!!r.can_refresh)
              })
              .catch(() => {})
          }
        })
        .finally(() => {
          if (!isCurrent()) return
          setFetchingModels(false)
          setRefreshingModels(false)
        })
    }

    const existingFlight = agentModelFlights.get(flightKey)
    if (existingFlight) {
      setCachedModels([])
      setModelSource('none')
      setCanRefreshModels(true)
      attachRefresh(existingFlight, true)
      return () => {
        alive = false
      }
    }

    setFetchingModels(true)
    void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}`)
      .then((r) => {
        if (!isCurrent()) return
        const list = Array.isArray(r.models) ? r.models : []
        const src: ModelListSource = r.source ?? (list.length > 0 ? 'detected' : 'none')
        const canRef = !!r.can_refresh
        setCachedModels(list)
        setModelSource(src)
        setCanRefreshModels(canRef)
        setModelLoadFailed(false)
        if (shouldAutoFetchAgentModels(reqKind) && canRef && list.length === 0 && src === 'none') {
          const p = agentModelFlights.run(flightKey, () =>
            api<AgentModelsResponse>(
              'GET',
              `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}&refresh=1`,
            ),
          )
          attachRefresh(p)
        } else {
          setFetchingModels(false)
        }
      })
      .catch((err) => {
        if (!isCurrent()) return
        setCachedModels([])
        setModelSource('none')
        setCanRefreshModels(false)
        setModelLoadFailed(true)
        setFetchingModels(false)
        const isTimeout = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted')
        const isBusy = err instanceof ApiError && err.code === 'ssh_channels_busy'
        setRefreshNotice(t(isTimeout ? 'newAgent.modelLoadTimeout' : isBusy ? 'newAgent.modelRefreshBusy' : 'newAgent.modelLoadFailed'))
      })
    return () => {
      alive = false
    }
  }, [sessId, sessHostId, kind, noneInstalled, modelRetryTick])
  const [placement, setPlacement] = useState<Placement>(lastPlacement)
  // In a git worktree of its own: Herdr sessions support native worktree.create
  // for all 4 agent kinds (with optional custom branch), while tmux supports
  // Claude Code (-w) and Codex (--worktree).
  const [worktree, setWorktree] = useState(false)
  const [worktreeBranch, setWorktreeBranch] = useState('')
  const [label, setLabel] = useState('')
  const [first, setFirst] = useState('')
  const [moreOpen, setMoreOpen] = useState(false)

  // Search & resume closed conversations state (all folders & all agent kinds).
  const [searchQ, setSearchQ] = useState('')
  const [kindFilter, setKindFilter] = useState<'all' | SearchKind>('all')
  const [scope, setScope] = useState<'all' | 'folder'>('all')
  const [scopeDirCount, setScopeDirCount] = useState(1)
  const [closedOnly, setClosedOnly] = useState(true)
  const [pool, setPool] = useState<OldSession[] | null>(null)
  const [poolWarnings, setPoolWarnings] = useState<{ kind: string; code: string }[]>([])
  const [poolError, setPoolError] = useState<{ kind: 'no_python3' | 'failed'; text: string } | null>(null)
  const [poolRetryTick, setPoolRetryTick] = useState(0)
  const [poolBusy, setPoolBusy] = useState(false)
  const [picked, setPicked] = useState<OldSession | null>(null)
  const [fork, setFork] = useState(false)
  const asked = useRef(0)
  const searchInput = useRef<HTMLInputElement>(null)
  const kindRefs = useRef<(HTMLButtonElement | null)[]>([])

  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const [checkingUncertain, setCheckingUncertain] = useState(false)
  const [uncertainRec, setUncertainRec] = useState<UncertainNewAgentRef | null>(null)
  const [dupConfirmRec, setDupConfirmRec] = useState<UncertainNewAgentRef | null>(null)
  const [error, setError] = useState('')
  const errRef = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (error) errRef.current?.scrollIntoView({ block: 'nearest' })
  }, [error])
  useEffect(() => {
    setDupConfirmRec(null)
    setUncertainRec(null)
  }, [sessId, dir, kind, tab])

  const keyFor = useState(() => ({ sig: '', key: '' }))[0]
  const keyOf = (sig: string) => {
    if (keyFor.sig !== sig) {
      keyFor.sig = sig
      keyFor.key = crypto.randomUUID()
    }
    return keyFor.key
  }

  // All currently running agent session IDs across all open herdr and tmux sessions
  // on the target host (so "closed only" accurately hides sessions already open
  // anywhere, and selecting a running session jumps straight to its pane).
  const running = useMemo(
    () => collectRunningAgentSessions(sessions, sess?.host_id),
    [sessions, sess?.host_id],
  )
  // Running OpenCode panes whose active conversation ID is empty/all-zeros
  // (typical for tmux panes), indexed by normalized working directory so
  // same-folder OpenCode history is flagged as possibly running.
  const runningOpenCodeDirs = useMemo(
    () => collectRunningOpenCodeDirs(sessions, sess?.host_id),
    [sessions, sess?.host_id],
  )

  // Running agents on the selected host from already-loaded session summaries
  // (no extra host calls), used to annotate active worktrees in the picker.
  const hostRunningAgents = useMemo<RunningAgentRef[]>(() => {
    if (!sess) return []
    const out: RunningAgentRef[] = []
    for (const s of sessions) {
      if (s.host_id !== sess.host_id) continue
      const meta = s.meta
      if (!meta || (meta.t !== 'herdr' && meta.t !== 'tmux') || meta.lost) continue
      const hostShort = meta.t === 'tmux' ? meta.host_short : undefined
      for (const w of meta.workspaces ?? []) {
        for (const a of w.agents ?? []) {
          if (!a.cwd) continue
          const name = a.thread_title || paneName(a, hostShort) || a.label || a.agent || ''
          if (name) out.push({ cwd: a.cwd, name })
        }
      }
    }
    return out
  }, [sessions, sess])

  // Load / search closed sessions whenever the Resume tab is open or filters change.
  useEffect(() => {
    if (tab !== 'resume' || !sessId) return
    const n = ++asked.current
    const delay = searchQ.trim() ? 240 : 0
    const timer = window.setTimeout(async () => {
      setPoolBusy(true)
      setPoolError(null)
      setError('')
      try {
        const params = new URLSearchParams()
        if (searchQ.trim()) params.set('q', searchQ.trim())
        if (kindFilter !== 'all') params.set('kind', kindFilter)
        if (scope === 'folder' && dir.trim()) {
          if (!isValidAgentDir(dir.trim())) {
            setScopeDirCount(1)
            setPoolError({ kind: 'failed', text: t('worktree.err.badFolder') })
            return
          }
          const wtRes = await fetchHostWorktrees(sessId, sessHostId, dir.trim()).catch(() => null)
          if (n !== asked.current) return
          const scopeDirs = computeScopeDirs(dir.trim(), wtRes)
          setScopeDirCount(scopeDirs.length)
          for (const d of scopeDirs) {
            params.append('dir', d)
          }
        } else {
          setScopeDirCount(1)
        }
        const qs = params.toString()
        const r = await api<{ sessions: OldSession[]; warnings?: { kind: string; code: string }[] }>(
          'GET',
          `/api/sessions/${sessId}/agent-sessions${qs ? '?' + qs : ''}`,
        )
        if (n === asked.current) {
          setPool(r.sessions ?? [])
          setPoolWarnings(Array.isArray(r.warnings) ? r.warnings : [])
        }
      } catch (e) {
        if (n === asked.current) {
          if (e instanceof ApiError && e.code === 'no_python3') {
            setPoolError({ kind: 'no_python3', text: t('newAgent.searchNoPython3') })
          } else if (e instanceof ApiError && e.code === 'bad_folder') {
            setPoolError({ kind: 'failed', text: t('worktree.err.badFolder') })
          } else if (e instanceof ApiError && e.code === 'parse_failed') {
            setPoolError({ kind: 'failed', text: t('newAgent.searchParseFailed') })
          } else {
            setPoolError({ kind: 'failed', text: t('newAgent.searchFailed', { why: errorText(e) }) })
          }
        }
      } finally {
        if (n === asked.current) setPoolBusy(false)
      }
    }, delay)
    return () => window.clearTimeout(timer)
  }, [tab, sessId, sessHostId, searchQ, kindFilter, scope, dir, poolRetryTick])

  useEffect(() => {
    if (tab === 'resume') {
      requestAnimationFrame(() => searchInput.current?.focus())
    }
  }, [tab])

  const visibleOlds = useMemo(() => {
    if (!pool) return []
    return pool.filter((o) => {
      if (kindFilter !== 'all' && o.kind !== kindFilter) return false
      if (closedOnly && running.has(o.id)) return false
      return matchSessionTokens(o, searchQ)
    })
  }, [pool, kindFilter, closedOnly, running, searchQ])

  // Clear `picked` if filtered out, but never auto-select a historical
  // conversation before the user explicitly chooses one.
  useEffect(() => {
    if (tab !== 'resume') return
    if (picked && !visibleOlds.some((o) => o.id === picked.id && o.kind === picked.kind)) {
      setPicked(null)
    }
  }, [tab, visibleOlds, picked])

  const activeKind: SearchKind = tab === 'resume' && picked ? picked.kind : kind
  const activeDir = tab === 'resume' && picked ? picked.dir : dir.trim()
  const activeResume = tab === 'resume' && picked ? picked.id : ''
  const canFork = activeKind === 'claude' || activeKind === 'codex'
  const copying = fork && canFork && !!activeResume
  const isHerdrSess = !!sess && !!herdrOf(sess)
  const canWorktree = tab === 'new' && !(parent && placement === 'split') && (isHerdrSess || (kind !== 'opencode' && kind !== 'agy' && kind !== 'devin'))
  const inWorktree = worktree && canWorktree
  const moreParts: string[] = []
  if (label.trim()) moreParts.push(t('newAgent.summaryNamed', { name: label.trim() }))
  if (inWorktree) {
    const branch = isHerdrSess ? worktreeBranch.trim() : ''
    moreParts.push(branch ? t('newAgent.summaryWorktreeBranch', { branch }) : t('newAgent.summaryWorktree'))
  }
  if (first.trim()) moreParts.push(t('newAgent.summaryFirst'))
  const moreSummary = moreParts.join(' · ')

  const hasUnsavedInput = !!(
    first.trim() ||
    label.trim() ||
    worktree ||
    worktreeBranch.trim() ||
    fork ||
    dir.trim() !== defaultDir.trim() ||
    (modelChoice !== '' && (modelChoice !== CUSTOM_MODEL || customModel.trim() !== ''))
  )
  const close = () => {
    if (busy) return
    if (hasUnsavedInput) {
      setConfirmDiscard(true)
      return
    }
    onClose()
  }
  const discardConfirmNode = confirmDiscard ? (
    <Confirm
      title={t('newAgent.discardTitle')}
      body={t('newAgent.discardBody')}
      confirm={t('newAgent.discardConfirm')}
      danger
      onConfirm={() => {
        setConfirmDiscard(false)
        onClose()
      }}
      onClose={() => setConfirmDiscard(false)}
    />
  ) : null

  if (requestedHostMissing && !sess) {
    const hostPending = hostLockCheck?.pendingState ?? 'none'
    return (
      <>
        <Dialog title={t('newAgent.title')} onClose={close} guard={hasUnsavedInput} onGuardedClose={close} icon={<Bot size={18} />}>
          <p className="lead">
            {hostPending === 'loading'
              ? t('newAgent.loadingSessions')
              : hostPending === 'reconnecting'
                ? t('newAgent.herdrReconnecting')
                : t('newAgent.hostNoSession', { name: initialHostName || String(hostLock) })}
          </p>
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={close}>
              {t('common.close')}
            </button>
            {herdrs.length > 0 && (
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => {
                  setHostLock(undefined)
                  setSid(herdrs[0]?.id ?? '')
                  setFork(false)
                  setWorktree(false)
                  setWorktreeBranch('')
                  setPicked(null)
                  setPool(null)
                  setPoolError(null)
                  setPoolWarnings([])
                  setError('')
                }}
              >
                {t('newAgent.chooseOtherHost')}
              </button>
            )}
          </div>
        </Dialog>
        {discardConfirmNode}
      </>
    )
  }

  if (!herdrs.length) {
    if (sessionPendingState !== 'none') {
      return (
        <>
          <Dialog
            title={t(parent ? 'newAgent.subagentTitle' : 'newAgent.title')}
            onClose={close}
            guard={hasUnsavedInput}
            onGuardedClose={close}
            icon={parent ? <GitFork size={18} /> : <Bot size={18} />}
          >
            <p className="lead">
              {t(sessionPendingState === 'loading' ? 'newAgent.loadingSessions' : 'newAgent.herdrReconnecting')}
            </p>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={close}>
                {t('common.close')}
              </button>
            </div>
          </Dialog>
          {discardConfirmNode}
        </>
      )
    }
    if (inlineInstallHost) {
      return (
        <HerdrInstallDialog
          hostId={inlineInstallHost.id}
          hostName={inlineInstallHost.name}
          auth={inlineInstallHost.auth}
          hostTarget={`${inlineInstallHost.username}@${inlineInstallHost.address}`}
          expectedVersion={inlineInstallHost.version}
          onClose={() => {
            setInlineInstallHost(null)
            onClose()
          }}
        />
      )
    }
    const installableHosts = availHosts.filter((h) => h.capabilities?.herdr !== 'installed')
    const chosenHost = installableHosts.find((h) => h.id === installHostId) ?? installableHosts[0] ?? null
    return (
      <>
        <Dialog
          title={t(parent ? 'newAgent.subagentTitle' : 'newAgent.title')}
          onClose={close}
          guard={hasUnsavedInput}
          onGuardedClose={close}
          icon={parent ? <GitFork size={18} /> : <Bot size={18} />}
        >
          <p className="lead">{t(parent ? 'newAgent.parentSessionGone' : 'newAgent.noHerdr')}</p>
          {!parent && installableHosts.length > 0 && (
            <div className="new-agent-herdr-box">
              <p className="hint">{t('newAgent.installHerdrLead')}</p>
              {installableHosts.length > 1 && (
                <label className="field">
                  <span>{t('herdrInstall.selectHost')}</span>
                  <select
                    className="select"
                    value={chosenHost?.id ?? ''}
                    onChange={(e) => setInstallHostId(Number(e.target.value))}
                  >
                    {installableHosts.map((h) => (
                      <option key={h.id} value={h.id}>
                        {h.name} ({h.username}@{h.address})
                      </option>
                    ))}
                  </select>
                </label>
              )}
            </div>
          )}
          <div className="dialog-actions">
            <button type="button" className="btn" onClick={close}>
              {t('common.close')}
            </button>
            {!parent && chosenHost && (
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => {
                  if (onInstallHerdr) {
                    onInstallHerdr(chosenHost)
                  } else {
                    setInlineInstallHost(chosenHost)
                  }
                }}
              >
                <Download size={15} aria-hidden="true" />
                {t('herdrInstall.btn')}
              </button>
            )}
          </div>
        </Dialog>
        {discardConfirmNode}
      </>
    )
  }

  const applyDefiniteError = (err: { code: string; message: string; extra: Record<string, unknown> }, useDir: string) => {
    if (err.code === 'bad_folder') {
      setError(t(isBadFolderFormatError(useDir, err) ? 'worktree.err.badFolder' : 'newAgent.badFolder'))
    } else if (err.code === 'sftp_unavailable') {
      setError(t('newAgent.sftpUnavailable'))
    } else if (err.code === 'invalid_model') setError(t('newAgent.invalidModel'))
    else if (err.code === 'read_only_agent') setError(t('newAgent.piReadOnly'))
    else if (err.code === 'no_session') setError(t('fork.noSession'))
    else if (err.code === 'ssh_channels_busy' || err.code === 'herdr_busy') setError(t('newAgent.sshBusy'))
    else if (err.code === 'start_failed') {
      if (typeof err.extra.closed === 'boolean') keyFor.sig = ''
      const notClosedKey = parent && placement === 'split' ? 'newAgent.notClosedPane' : 'newAgent.notClosed'
      const why = err.message || t('error.start_failed')
      const suffix =
        err.extra.closed === false
          ? ' ' + t(notClosedKey)
          : err.extra.closed !== true
            ? ' ' + t('newAgent.checkStarted')
            : ''
      setError((/not an available shell/i.test(why) ? t('newAgent.shellNotReady') : t('newAgent.failed', { why })) + suffix)
    } else if (err.code === 'busy' || err.code === 'in_progress') {
      setError(t('newAgent.busy'))
    } else if (err.code === 'gone') {
      setError(t('newAgent.paneGone'))
    } else if (err.code === 'unknown' || err.code === 'uncertain') {
      setError(t('newAgent.unknown') + (typeof err.extra.workspace === 'string' && err.extra.workspace ? ' ' + t('newAgent.which', { w: err.extra.workspace }) : ''))
    } else {
      setError(errorText(new ApiError(0, err.code, err.message, err.extra)))
    }
  }

  const finishLaunch = async (
    r: { pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; prompt_sent?: boolean; prompt?: string; worktree_path?: string; worktree_branch?: string },
    targetSess: SessionInfo,
    useDir: string,
    useKind: Kind,
    useResume: string,
    useFork: boolean,
    opts?: { fromCheck?: boolean; fromDupCheck?: boolean },
  ) => {
    setUncertainRec(null)
    setDupConfirmRec(null)
    if (r.worktree_path) {
      recordCreatedWorktree(targetSess.host_id, r.worktree_path, useDir, r.worktree_branch)
    }
    writeRecentDirForHost(local, targetSess.host_id, useDir)
    keepLastSession(targetSess.id)
    writeLastKindForHost(local, targetSess.host_id, useKind)
    if (parent) local.set(SUB_PLACEMENT, placement)
    // (Devin's initial prompt is delivered by the gateway via gated pane paste
    // after startup, never CLI args; if delivery did not complete, keep the
    // server-returned original prompt in the composer draft and notify the user.)
    const said = resolveNewAgentDraft({
      kind: useKind,
      resume: useResume,
      fork: useFork,
      dialogFirst: first,
      promptSent: r.prompt_sent,
      returnedPrompt: r.prompt,
      fromCheck: opts?.fromCheck,
      fromDupCheck: opts?.fromDupCheck,
    })
    if (useKind === 'devin' && r.prompt_sent === false) {
      toast(t(said ? 'newAgent.devinPromptDraft' : 'newAgent.devinPromptManual'))
    }
    if (r.tmux) {
      let opened: SessionInfo
      try {
        opened = await api<SessionInfo>('POST', '/api/sessions', {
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
      } catch (e) {
        setError(t('newAgent.tmuxNotOpened', { name: r.tmux, why: errorText(e) }))
        setBusy(false)
        setCheckingUncertain(false)
        return
      }
      onDone(opened, '', said, parent, { kind: useKind, label: label.trim() || undefined, dir: useDir || undefined })
      return
    }
    onDone(targetSess, r.pane ?? '', said, parent, { kind: useKind, label: label.trim() || undefined, dir: useDir || undefined })
  }

  const recheckUncertain = async (rec: UncertainNewAgentRef, fromDup = false) => {
    if (!sess || busy || !rec.key) return
    setBusy(true)
    setCheckingUncertain(true)
    setError('')
    try {
      const reconciled = await reconcileUncertainNewAgent({
        maxAttempts: 2,
        delayMs: 800,
        isAlive: () => mountedRef.current,
        check: () =>
          api<NewAgentCheckResult>(
            'POST',
            `/api/sessions/${rec.sessionId}/agents/check`,
            { key: rec.key },
            { timeoutMs: 12000 },
          ),
      })
      if (!mountedRef.current) return
      if (reconciled.outcome === 'found') {
        await finishLaunch(reconciled.result, sess, rec.dir, rec.kind, '', false, { fromCheck: true, fromDupCheck: fromDup })
        return
      }
      if (reconciled.outcome === 'gone') {
        keyFor.sig = ''
        setUncertainRec(null)
        setDupConfirmRec(null)
        setError(t('newAgent.paneGone'))
        return
      }
      if (reconciled.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
          keyFor.sig = ''
        }
        setUncertainRec(null)
        setDupConfirmRec(null)
        applyDefiniteError({ code: reconciled.error, message: reconciled.message, extra: reconciled.extra ?? {} }, rec.dir)
      } else if (fromDup) {
        setDupConfirmRec(rec)
        setUncertainRec(null)
        setError(t('newAgent.unknown') + (rec.workspace ? ' ' + t('newAgent.which', { w: rec.workspace }) : ''))
      } else {
        setDupConfirmRec(null)
        setUncertainRec(rec)
        setError(t('newAgent.unknown') + (rec.workspace ? ' ' + t('newAgent.which', { w: rec.workspace }) : ''))
      }
    } finally {
      if (mountedRef.current) {
        setCheckingUncertain(false)
        setBusy(false)
      }
    }
  }

  const startSession = async (override?: OldSession, opts?: { confirmDuplicate?: boolean }) => {
    if (!sess || busy) return
    const target = override ?? (tab === 'resume' ? picked : null)
    if (tab === 'resume' && !target) return
    if (tab === 'new' && noneInstalled) return
    if (target) {
      const open = matchRunningAgentSession(target, running, runningOpenCodeDirs)
      if (open && !(fork && (target.kind === 'claude' || target.kind === 'codex'))) {
        onOpen(open.s, open.pane)
        return
      }
      if (target.kind === 'pi') return
    }
    const useDir = target ? target.dir : dir.trim()
    if (target && target.kind === 'pi') return
    const useKind: Kind = target && target.kind !== 'pi' ? target.kind : kind
    const useResume = target ? target.id : ''
    const useFork = !!(target && fork && (useKind === 'claude' || useKind === 'codex'))
    const useModel = !useResume && agentSupportsStartupModel(useKind) ? (modelChoice === CUSTOM_MODEL ? customModel.trim() : modelChoice.trim()) : ''
    if (!useDir) return
    if (!isValidAgentDir(useDir)) {
      setError(t('worktree.err.badFolder'))
      return
    }
    if (useModel && !isValidStartupModel(useModel)) {
      setError(t('newAgent.invalidModel'))
      return
    }

    if (opts?.confirmDuplicate) {
      keyFor.sig = ''
    }

    setDupConfirmRec(null)
    setUncertainRec(null)
    setBusy(true)
    setError('')
    const body = {
      dir: useDir,
      kind: useKind,
      label: label.trim(),
      resume: useResume,
      fork: useFork,
      worktree: !useResume && inWorktree,
      ...(!useResume && inWorktree && isHerdrSess && worktreeBranch.trim() ? { worktree_branch: worktreeBranch.trim() } : {}),
      ...(parent ? { parent_pane: parent.pane, placement } : {}),
      ...(useModel ? { model: useModel } : {}),
      ...(useKind === 'devin' && !useResume && first.trim() ? { prompt: first.trim() } : {}),
      ...(opts?.confirmDuplicate ? { confirm_duplicate: true } : {}),
    }
    const reqKey = keyOf(sess.id + '\n' + JSON.stringify(body))
    try {
      const r = await api<{ pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; prompt_sent?: boolean; prompt?: string; worktree_path?: string; worktree_branch?: string }>('POST', `/api/sessions/${sess.id}/agents`, { ...body, key: reqKey }, { timeoutMs: 90000 })
      await finishLaunch(r, sess, useDir, useKind, useResume, useFork)
    } catch (err) {
      if (err instanceof ApiError && err.code === 'recent_uncertain') {
        keyFor.sig = ''
        const prevKey = typeof err.extra.key === 'string' ? err.extra.key : ''
        const prevWorkspace = typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
        const prevPane = typeof err.extra.pane === 'string' ? err.extra.pane : ''
        setDupConfirmRec({
          sessionId: sess.id,
          dir: useDir,
          kind: useKind,
          key: prevKey,
          workspace: prevWorkspace || undefined,
          pane: prevPane || undefined,
        })
        setError('')
        setBusy(false)
        return
      }
      const errCode = err instanceof ApiError ? err.code : undefined
      const uncertain = isUncertainNewAgentError(errCode)
      if (!shouldPreserveNewAgentKey(err instanceof ApiError ? err : undefined)) {
        keyFor.sig = ''
      }
      if (!uncertain && err instanceof ApiError) {
        applyDefiniteError(err, useDir)
        setBusy(false)
        return
      }

      // Uncertain outcome: ask the gateway to reconcile strictly by the
      // server-recorded launch idempotency key.
      const errWorkspace = err instanceof ApiError && typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
      const errPane = err instanceof ApiError && typeof err.extra.pane === 'string' ? err.extra.pane : ''
      setCheckingUncertain(true)
      const reconciled = await reconcileUncertainNewAgent({
        maxAttempts: 4,
        delayMs: 1200,
        isAlive: () => mountedRef.current,
        check: () =>
          api<NewAgentCheckResult>(
            'POST',
            `/api/sessions/${sess.id}/agents/check`,
            { key: reqKey },
            { timeoutMs: 12000 },
          ),
      })
      if (!mountedRef.current) return
      setCheckingUncertain(false)

      if (reconciled.outcome === 'found') {
        await finishLaunch(reconciled.result, sess, useDir, useKind, useResume, useFork, { fromCheck: true })
        return
      }
      if (reconciled.outcome === 'gone') {
        keyFor.sig = ''
        setUncertainRec(null)
        setDupConfirmRec(null)
        setError(t('newAgent.paneGone'))
        setBusy(false)
        return
      }
      if (reconciled.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
          keyFor.sig = ''
        }
        applyDefiniteError({ code: reconciled.error, message: reconciled.message, extra: reconciled.extra ?? {} }, useDir)
        setBusy(false)
        return
      }

      // Preserve keyFor.sig / reqKey while the outcome is still uncertain so
      // clicking Start again sends the same idempotency key and replays the
      // server's original result instead of launching a duplicate.
      setUncertainRec({
        sessionId: sess.id,
        dir: useDir,
        kind: useKind,
        key: reqKey,
        workspace: errWorkspace || undefined,
        pane: errPane || undefined,
      })
      if (err instanceof ApiError && err.code === 'unknown' && /herdr/i.test(err.message)) {
        setError(t('newAgent.herdrNoAnswer') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
      } else {
        setError(t('newAgent.unknown') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
      }
      setBusy(false)
    }
  }

  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    void startSession()
  }

  const onSearchKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (!visibleOlds.length) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const idx = picked ? visibleOlds.findIndex((o) => o.id === picked.id && o.kind === picked.kind) : -1
      const next = e.key === 'ArrowDown' ? (idx + 1) % visibleOlds.length : (idx <= 0 ? visibleOlds.length - 1 : idx - 1)
      setPicked(visibleOlds[next])
    } else if (e.key === 'Enter' && picked) {
      e.preventDefault()
      if (canResumeOldSession(picked.kind, !!matchRunningAgentSession(picked, running, runningOpenCodeDirs))) void startSession(picked)
    }
  }

  const pickedRunning = picked ? matchRunningAgentSession(picked, running, runningOpenCodeDirs) : undefined
  const pickedPiReadOnly = tab === 'resume' && !!picked && !canResumeOldSession(picked.kind, !!pickedRunning)

  const dirField = (
    <div className="field">
      <label htmlFor="new-agent-dir-input">{t('newAgent.dir')}</label>
      <div className="new-agent-dir-row">
        <input
          id="new-agent-dir-input"
          className="input"
          value={dir}
          list="new-agent-dirs"
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          onChange={(e) => setDir(e.target.value)}
        />
        <div className="new-agent-dir-btns">
          <button
            ref={browseDirBtn}
            type="button"
            className="btn new-agent-dir-browse"
            disabled={!sess || busy}
            onClick={() => setDirPickerOpen(true)}
          >
            <Folder size={15} aria-hidden="true" />
            <span>{t('newAgent.dirBrowse')}</span>
          </button>
          <button
            ref={wtPickerBtn}
            type="button"
            className="btn new-agent-dir-browse"
            disabled={!sess || busy}
            onClick={() => setWtPickerOpen(true)}
          >
            <GitFork size={15} aria-hidden="true" />
            <span>{t('newAgent.dirWorktree')}</span>
          </button>
        </div>
      </div>
      <datalist id="new-agent-dirs">
        {dirs.map((d) => (
          <option key={d} value={d} />
        ))}
      </datalist>
    </div>
  )
  const selectKind = (k: Kind) => {
    manualKindHost.current = sess?.host_id ?? null
    setKind(k)
  }
  const onKindKey = (e: KeyboardEvent<HTMLButtonElement>, idx: number) => {
    if (!visibleKinds.length) return
    let next = -1
    if (e.key === 'ArrowRight' || e.key === 'ArrowDown') next = (idx + 1) % visibleKinds.length
    else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') next = (idx - 1 + visibleKinds.length) % visibleKinds.length
    else if (e.key === 'Home') next = 0
    else if (e.key === 'End') next = visibleKinds.length - 1
    if (next < 0) return
    e.preventDefault()
    selectKind(visibleKinds[next])
    kindRefs.current[next]?.focus()
  }
  const activeKindIdx = visibleKinds.indexOf(kind)
  const kindField = (
    <div className="field">
      <span>{t('newAgent.kind')}</span>
      {noneInstalled ? (
        <div className="new-agent-none-box" role="status">
          <p>{t(piInstalled ? 'newAgent.piOnlyInstalled' : 'newAgent.noneInstalled')}</p>
          <p className="hint">{t('newAgent.installOnServerHint')}</p>
          <div className="access-tier-cmds">
            {AGENT_INSTALL_GUIDES.map((g) => (
              <div key={g.kind} className="access-tier-cmd">
                <span className="access-tier-cmd-label">{t(`newAgent.kind.${g.kind}`)}</span>
                <div className="access-tier-cmd-box">
                  <code>{g.cmd}</code>
                  <button
                    type="button"
                    className="btn access-tier-copy"
                    aria-label={copiedGuide === g.kind ? t('common.copied') : t('common.copy')}
                    onClick={() => void copyGuideCmd(g.kind, g.cmd)}
                  >
                    {copiedGuide === g.kind ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                  </button>
                </div>
              </div>
            ))}
          </div>
          {recheckErr && (
            <p className="err" role="alert">
              {recheckErr}
            </p>
          )}
          <div className="access-tier-acts">
            <button
              type="button"
              className="btn"
              disabled={recheckingAgents || !sess}
              onClick={() => void recheckHostAgents()}
            >
              <RefreshCw size={14} className={recheckingAgents ? 'herdr-install-spin' : undefined} aria-hidden="true" />
              {recheckingAgents ? t('hostCaps.checking') : t('newAgent.recheck')}
            </button>
          </div>
        </div>
      ) : (
        <div
          className="new-agent-kinds"
          data-count={visibleKinds.length}
          role="radiogroup"
          aria-label={t('newAgent.kind')}
        >
          {visibleKinds.map((k, idx) => {
            const checked = kind === k
            const unchecked = unknownKindSet.has(k)
            const tabbable = checked || (activeKindIdx < 0 && idx === 0)
            return (
              <button
                key={k}
                ref={(el) => {
                  kindRefs.current[idx] = el
                }}
                type="button"
                role="radio"
                aria-checked={checked}
                tabIndex={tabbable ? 0 : -1}
                title={t(`newAgent.kind.${k}`)}
                onClick={() => selectKind(k)}
                onKeyDown={(e) => onKindKey(e, idx)}
              >
                <AgentGlyph program={k} size={20} />
                <span className="new-agent-kind-name">{t(`newAgent.kind.${k}`)}</span>
                {unchecked && <span className="new-agent-kind-unchecked">{t('newAgent.kindUnchecked')}</span>}
                {checked && (
                  <span className="new-agent-kind-check" aria-hidden="true">
                    <Check size={12} strokeWidth={2.5} />
                  </span>
                )}
              </button>
            )
          })}
        </div>
      )}
    </div>
  )
  const refreshModelList = async () => {
    if (!sessId || refreshingModels || !canRefreshModels) return
    const reqKind = kind
    const flightKey = agentModelFlightKey(sessHostId, sessId, reqKind)
    if (agentModelFlights.has(flightKey)) return
    const seq = ++modelReqSeq.current
    setRefreshingModels(true)
    if (cachedModels.length === 0) setFetchingModels(true)
    setRefreshNotice('')
    try {
      const r = await agentModelFlights.run(flightKey, () =>
        api<AgentModelsResponse>(
          'GET',
          `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}&refresh=1`,
        ),
      )
      if (!mountedRef.current || seq !== modelReqSeq.current) return
      const list = Array.isArray(r.models) ? r.models : []
      setCachedModels(list)
      setModelSource(r.source ?? (list.length > 0 ? 'detected' : 'none'))
      setCanRefreshModels(!!r.can_refresh)
      if (r.refreshed === false) {
        setRefreshNotice(t(modelRefreshErrorKey(reqKind, r.refresh_error)))
      }
    } catch (err) {
      if (!mountedRef.current || seq !== modelReqSeq.current) return
      const code = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted') ? 'timeout' : undefined
      setRefreshNotice(t(modelRefreshErrorKey(reqKind, code)))
    } finally {
      if (mountedRef.current && seq === modelReqSeq.current) {
        setRefreshingModels(false)
        setFetchingModels(false)
      }
    }
  }

  const customModelInvalid = modelChoice === CUSTOM_MODEL && customModel.trim() !== '' && !isValidStartupModel(customModel)
  const selectedModelItem = modelChoice && modelChoice !== CUSTOM_MODEL ? cachedModels.find((m) => m.value === modelChoice) ?? null : null
  const selectedModelProvider =
    modelChoice === CUSTOM_MODEL
      ? inferModelProvider(customModel)
      : selectedModelItem
        ? resolveModelProvider(selectedModelItem)
        : null
  const hasAnyModelIcon = cachedModels.some((m) => resolveModelProvider(m) !== null)
  const selectModelValue = (v: string) => {
    setModelChoice(v)
    if (v === CUSTOM_MODEL) {
      requestAnimationFrame(() => customModelInput.current?.focus())
    } else {
      setCustomModel('')
    }
  }
  const buildModelMenuItems = (): MenuItem[] => {
    const gap = hasAnyModelIcon ? <span className="menu-ic-gap" aria-hidden="true" /> : undefined
    const items: MenuItem[] = [
      {
        label: t('newAgent.modelDefault'),
        icon: gap,
        trail: modelChoice === '' ? <Check size={15} /> : undefined,
        onSelect: () => selectModelValue(''),
      },
    ]
    if (cachedModels.length > 0) {
      const groupTitle = modelSource === 'detected' ? t('newAgent.modelSourceDetected') : t('newAgent.modelSourceFallback')
      cachedModels.forEach((m, idx) => {
        const prov = resolveModelProvider(m)
        items.push({
          separator: idx === 0,
          group: idx === 0 ? groupTitle : undefined,
          label: m.label || m.value,
          hint: m.label && m.label !== m.value ? m.value : undefined,
          icon: prov ? <LlmProviderIcon provider={prov} size={16} /> : gap,
          trail: modelChoice === m.value ? <Check size={15} /> : undefined,
          onSelect: () => selectModelValue(m.value),
        })
      })
    }
    items.push({
      separator: true,
      label: t('newAgent.modelCustom'),
      icon: gap,
      trail: modelChoice === CUSTOM_MODEL ? <Check size={15} /> : undefined,
      onSelect: () => selectModelValue(CUSTOM_MODEL),
    })
    return items
  }
  const modelTriggerText =
    fetchingModels && modelChoice === ''
      ? t('newAgent.modelFetching')
      : modelChoice === ''
        ? t('newAgent.modelDefault')
        : modelChoice === CUSTOM_MODEL
          ? customModel.trim() || t('newAgent.modelCustom')
          : selectedModelItem?.label || modelChoice
  const modelTriggerSub =
    selectedModelItem && selectedModelItem.label && selectedModelItem.label !== selectedModelItem.value
      ? selectedModelItem.value
      : ''
  const modelField = !noneInstalled ? (
    agentSupportsStartupModel(kind) ? (
      <div className="field new-agent-model">
        <div className="new-agent-model-head">
          <div className="new-agent-model-title">
            <span id="new-agent-model-label">{t('newAgent.model')}</span>
            {modelSource !== 'none' && (
              <span className={'new-agent-model-source' + (modelSource === 'detected' ? ' is-detected' : '')}>
                {t(modelSource === 'detected' ? 'newAgent.modelSourceDetected' : 'newAgent.modelSourceFallback')}
              </span>
            )}
          </div>
          {(canRefreshModels || modelLoadFailed) && (
            <button
              type="button"
              className="new-agent-model-refresh"
              disabled={refreshingModels || fetchingModels || busy}
              onClick={() => {
                if (modelLoadFailed) {
                  setModelRetryTick((n) => n + 1)
                } else {
                  void refreshModelList()
                }
              }}
            >
              <RotateCw size={13} className={refreshingModels || fetchingModels ? 'spin' : undefined} aria-hidden="true" />
              <span>
                {t(
                  refreshingModels || fetchingModels
                    ? 'newAgent.modelRefreshing'
                    : modelLoadFailed
                      ? 'newAgent.modelRetry'
                      : 'newAgent.modelRefresh',
                )}
              </span>
            </button>
          )}
        </div>
        <Menu
          label={t('newAgent.model')}
          heading={t('newAgent.model')}
          items={buildModelMenuItems}
          button={(open, toggle) => (
            <button
              id="new-agent-model-select"
              type="button"
              className="input new-agent-model-trigger"
              aria-labelledby="new-agent-model-label new-agent-model-select"
              aria-haspopup="menu"
              aria-expanded={open}
              disabled={busy}
              onClick={toggle}
            >
              <span className="new-agent-model-val">
                {selectedModelProvider && <LlmProviderIcon provider={selectedModelProvider} size={16} />}
                <span className="new-agent-model-val-text">{modelTriggerText}</span>
                {modelTriggerSub && <span className="new-agent-model-val-sub">{modelTriggerSub}</span>}
              </span>
              <ChevronDown size={15} className="new-agent-model-caret" aria-hidden="true" />
            </button>
          )}
        />
        {modelChoice === CUSTOM_MODEL && (
          <>
            <input
              ref={customModelInput}
              className="input new-agent-model-custom"
              type="text"
              value={customModel}
              maxLength={128}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              aria-invalid={customModelInvalid || undefined}
              aria-describedby={customModelInvalid ? 'new-agent-model-error' : undefined}
              placeholder={t('newAgent.modelInputPlaceholder')}
              onChange={(e) => setCustomModel(e.target.value)}
            />
            {customModelInvalid && (
              <p id="new-agent-model-error" className="err new-agent-field-err" role="alert">
                {t('newAgent.invalidModelHint')}
              </p>
            )}
          </>
        )}
        {refreshNotice ? (
          <p className="hint" role="status">{refreshNotice}</p>
        ) : fetchingModels || modelLoadFailed ? null : modelChoice !== CUSTOM_MODEL && modelSource === 'fallback' ? (
          <p className="hint">{t('newAgent.modelHintFallback')}</p>
        ) : modelChoice !== CUSTOM_MODEL && modelSource === 'none' ? (
          <p className="hint">
            {t(
              canRefreshModels
                ? shouldAutoFetchAgentModels(kind)
                  ? 'newAgent.modelHintNoCacheCommand'
                  : 'newAgent.modelHintNoCacheRefresh'
                : 'newAgent.modelHintNoCache',
            )}
          </p>
        ) : null}
      </div>
    ) : (
      <div className="field new-agent-model">
        <span>{t('newAgent.model')}</span>
        <p className="hint">{t('newAgent.modelUnsupported')}</p>
      </div>
    )
  ) : null
  const labelField = (
    <label className="field">
      <span>{t('newAgent.label')}</span>
      <input className="input" value={label} maxLength={40} placeholder={t(parent && placement === 'split' ? 'newAgent.labelHintSplit' : 'newAgent.labelHint')} onChange={(e) => setLabel(e.target.value)} />
    </label>
  )
  const worktreeField = (hintWhenChecked: boolean) =>
    canWorktree ? (
      <div className="field">
        <label className="check">
          <input type="checkbox" checked={worktree} onChange={(e) => setWorktree(e.target.checked)} />
          <span>{t('newAgent.worktree')}</span>
        </label>
        {(!hintWhenChecked || worktree) && <p className="hint">{t(isHerdrSess && (kind === 'agy' || kind === 'opencode' || kind === 'devin' || !!worktreeBranch.trim()) ? 'newAgent.worktreeHintHerdr' : 'newAgent.worktreeHint', { agent: t(`newAgent.kind.${kind}`) })}</p>}
        {inWorktree && isHerdrSess && (
          <label className="field new-agent-wt-branch">
            <span>{t('newAgent.worktreeBranch')}</span>
            <input
              className="input"
              value={worktreeBranch}
              maxLength={120}
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              placeholder={t('newAgent.worktreeBranchHint')}
              onChange={(e) => setWorktreeBranch(e.target.value)}
            />
          </label>
        )}
      </div>
    ) : null
  const isDevinNew = kind === 'devin' && tab === 'new'
  const firstField = (
    <label className="field">
      <span>{t('newAgent.first')}</span>
      <textarea
        className="input"
        rows={3}
        value={first}
        placeholder={t(isDevinNew ? 'newAgent.firstPlaceholderDevin' : 'newAgent.firstHint')}
        onChange={(e) => setFirst(normalizeSendText(e.target.value))}
      />
      {isDevinNew && <p className="hint">{t('newAgent.firstHintDevin')}</p>}
    </label>
  )

  const searchErrorBox = poolError ? (
    <div className={'new-agent-search-err' + (visibleOlds.length > 0 ? ' is-banner' : '')} role="alert">
      <p>{poolError.text}</p>
      {poolError.kind === 'no_python3' && (
        <code className="new-agent-install-cmd">sudo apt install python3 / sudo dnf install python3 / brew install python3</code>
      )}
      <button type="button" className="btn btn-sm" onClick={() => setPoolRetryTick((x) => x + 1)}>
        {t('common.retry')}
      </button>
    </div>
  ) : null

  return (
    <>
      <Dialog title={t(parent ? 'newAgent.subagentTitle' : 'newAgent.title')} onClose={close} busy={busy} className="new-agent-dialog" guard={hasUnsavedInput} onGuardedClose={close} icon={parent ? <GitFork size={18} /> : tab === 'resume' ? <History size={18} /> : <Bot size={18} />}>
      <form ref={formRef} className="new-agent" onSubmit={submit}>
        {parent && (
          <p className="new-agent-parent">
            <GitFork size={14} aria-hidden="true" />
            <span>{t('newAgent.subagentUnder', { name: parent.title })}</span>
          </p>
        )}
        {!parent && (
          <div className="seg" role="tablist" aria-label={t('newAgent.title')}>
            <button type="button" role="tab" aria-selected={tab === 'new'} aria-pressed={tab === 'new'} onClick={() => setTab('new')}>
              {t('newAgent.tab.new')}
            </button>
            <button type="button" role="tab" aria-selected={tab === 'resume'} aria-pressed={tab === 'resume'} onClick={() => setTab('resume')}>
              {t('newAgent.tab.resume')}
            </button>
          </div>
        )}
        {!parent && (sess || sessionGone) && (
          herdrs.length === 1 && sess && !sessionGone ? (
            <div className="field">
              <span>{t(sess.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')}</span>
              <div ref={staticSessionRef} tabIndex={-1} className="new-agent-session-static">
                <SessionOptionRow session={sess} hostOnly={sess.persistence === 'tmux'} />
              </div>
            </div>
          ) : (
            <div
              className="field"
              onFocus={() => {
                sessionFieldHadFocusRef.current = true
              }}
              onBlur={(e) => {
                if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
                  sessionFieldHadFocusRef.current = false
                }
              }}
            >
              <span id="new-agent-session-label">{t(sess?.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')}</span>
              <ListboxSelect
                id="new-agent-session-select"
                label={t(sess?.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')}
                labelledBy="new-agent-session-label"
                value={sess ? sid : ''}
                placeholder={t('newAgent.selectSession')}
                invalid={sessionGone}
                fallbackFocus={() =>
                  staticSessionRef.current ??
                  formRef.current?.querySelector<HTMLElement>(
                    'button:not(:disabled), input:not(:disabled), textarea:not(:disabled)',
                  ) ??
                  null
                }
                options={herdrs.map((s) => ({
                  value: s.id,
                  text: sessionOptionLabel(s),
                  render: <SessionOptionRow session={s} />,
                }))}
                onChange={(nextId) => {
                  if (herdrs.length === 1) recoverSessionFocusRef.current = true
                  asked.current++
                  const nextSess = herdrs.find((s) => s.id === nextId)
                  setSid(nextId)
                  setPool(null)
                  setPoolError(null)
                  setPoolWarnings([])
                  setPicked(null)
                  setError('')
                  if (nextSess && sess && nextSess.host_id !== sess.host_id) {
                    setFork(false)
                    setWorktree(false)
                    setWorktreeBranch('')
                  }
                }}
              />
              {sessionGone && (
                <p className="err new-agent-field-err" role="alert">
                  {t('newAgent.sessionGone')}
                </p>
              )}
            </div>
          )
        )}
        {parent && (
          <div className="field">
            <span>{t('newAgent.placement')}</span>
            <div className="seg" role="radiogroup" aria-label={t('newAgent.placement')}>
              {(['split', 'workspace'] as const).map((p) => (
                <button key={p} type="button" role="radio" aria-checked={placement === p} aria-pressed={placement === p} onClick={() => setPlacement(p)}>
                  {t(`newAgent.placement.${p}`)}
                </button>
              ))}
            </div>
            <p className="hint">{t(`newAgent.placementHint.${placement}`)}</p>
          </div>
        )}

        {tab === 'new' ? (
          parent ? (
            <>
              {dirField}
              {kindField}
              {modelField}
              {worktreeField(false)}
              {labelField}
              {firstField}
            </>
          ) : (
            <>
              {kindField}
              {dirField}
              {modelField}
              <div className="new-agent-more">
                <div className="new-agent-more-head">
                  <button type="button" className="new-agent-more-toggle" aria-expanded={moreOpen} aria-controls="new-agent-more-panel" onClick={() => setMoreOpen((v) => !v)}>
                    <ChevronDown size={14} className="new-agent-more-caret" aria-hidden="true" />
                    <span>{t('newAgent.more')}</span>
                  </button>
                  {!moreOpen && moreSummary && (
                    <span className="new-agent-more-summary" title={moreSummary}>
                      {moreSummary}
                    </span>
                  )}
                </div>
                <div className="new-agent-more-body" id="new-agent-more-panel" hidden={!moreOpen}>
                  {labelField}
                  {worktreeField(true)}
                  {firstField}
                </div>
              </div>
            </>
          )
        ) : (
          <div className="new-agent-resume">
            <div className="new-agent-search">
              <Search size={15} className="new-agent-search-ic" aria-hidden="true" />
              <input
                ref={searchInput}
                type="text"
                value={searchQ}
                placeholder={t('newAgent.searchPlaceholder')}
                autoCapitalize="none"
                autoCorrect="off"
                spellCheck={false}
                onChange={(e) => setSearchQ(e.target.value)}
                onKeyDown={onSearchKey}
              />
              {searchQ && (
                <button type="button" className="icon-btn new-agent-search-clear" onClick={() => setSearchQ('')} aria-label={t('common.close')}>
                  <X size={14} />
                </button>
              )}
            </div>
            <div className="new-agent-filters">
              <div className="new-agent-chips" role="group" aria-label={t('newAgent.kind')}>
                {(['all', 'claude', 'codex', 'opencode', 'agy', 'devin', 'pi'] as const).map((k) => (
                  <button key={k} type="button" className={'new-agent-chip' + (kindFilter === k ? ' is-on' : '')} onClick={() => setKindFilter(k)}>
                    {k !== 'all' && <AgentGlyph program={k} />}
                    <span>{k === 'all' ? t('newAgent.filterAll') : t(`newAgent.kind.${k}`)}</span>
                  </button>
                ))}
              </div>
              <div className="new-agent-subfilters">
                <button
                  type="button"
                  className={'new-agent-chip' + (scope === 'all' ? ' is-on' : '')}
                  onClick={() => setScope(scope === 'all' ? 'folder' : 'all')}
                  title={scope === 'folder' ? (scopeDirCount > 1 ? t('newAgent.scopeRepoTitle', { n: scopeDirCount, dir }) : dir) : undefined}
                >
                  <Folder size={12} aria-hidden="true" />
                  <span>{t(scope === 'all' ? 'newAgent.scopeAll' : scopeDirCount > 1 ? 'newAgent.scopeRepo' : 'newAgent.scopeFolder')}</span>
                </button>
                <label className="new-agent-closed-check">
                  <input type="checkbox" checked={closedOnly} onChange={(e) => setClosedOnly(e.target.checked)} />
                  <span>{t('newAgent.closedOnly')}</span>
                </label>
              </div>
            </div>
            {poolWarnings.length > 0 && (
              <div className="new-agent-warn-box" role="status">
                {poolWarnings.map((w) => (
                  <p key={`${w.kind}:${w.code}`}>
                    {t(w.code === 'sqlite3_missing' ? 'newAgent.searchWarnSqlite3' : 'newAgent.searchWarnDb', {
                      agent: t(`newAgent.kind.${w.kind}` as 'newAgent.kind.codex'),
                    })}
                  </p>
                ))}
              </div>
            )}
            {poolError && visibleOlds.length > 0 && searchErrorBox}
            <div className="new-agent-olds is-search" role="listbox" aria-label={t('newAgent.tab.resume')}>
              {poolBusy && pool === null ? (
                <p className="hint new-agent-empty">{t('common.loading')}</p>
              ) : visibleOlds.length === 0 && poolError ? (
                searchErrorBox
              ) : visibleOlds.length === 0 ? (
                <p className="hint new-agent-empty">
                  {t(searchQ.trim() ? 'newAgent.noMatch' : poolWarnings.length > 0 ? 'newAgent.searchNoClosedWithWarn' : 'newAgent.noClosed')}
                </p>
              ) : (
                visibleOlds.map((o) => {
                  const open = matchRunningAgentSession(o, running, runningOpenCodeDirs)
                  const selected = picked?.id === o.id && picked?.kind === o.kind
                  const title = o.title || o.first || o.id.slice(0, 8)
                  const snippet = o.title && o.first && o.first !== o.title ? o.first : ''
                  return (
                    <button
                      key={o.kind + ':' + o.id}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      className={'new-agent-resrow' + (selected ? ' on' : '')}
                      onClick={() => setPicked(o)}
                      onDoubleClick={() => {
                        if (canResumeOldSession(o.kind, !!open)) void startSession(o)
                      }}
                    >
                      <span className="new-agent-res-ic">
                        <AgentGlyph program={o.kind} />
                      </span>
                      <span className="new-agent-res-body">
                        <span className="new-agent-res-top">
                          <span className="new-agent-oldtitle">{title}</span>
                          <span className="new-agent-oldwhen">
                            {open
                              ? open.match === 'possible'
                                ? t('newAgent.maybeRunning')
                                : t(fork && (o.kind === 'claude' || o.kind === 'codex') ? 'newAgent.running' : 'newAgent.open')
                              : relativeTime(o.modified)}
                          </span>
                        </span>
                        {/* (Its second line: how it began, its folder at the end — doc UI item 17, 11-26.) */}
                        <span className="new-agent-res-sub">
                          <span className="new-agent-res-snip">{snippet}</span>
                          <span className="new-agent-res-dir" title={o.dir}>
                            {shortDir(o.dir)}
                          </span>
                        </span>
                      </span>
                    </button>
                  )
                })
              )}
            </div>
            {pickedRunning?.match === 'possible' && (
              <p className="hint" role="status">
                {t('newAgent.maybeRunningHint')}
              </p>
            )}
            {pickedPiReadOnly && <p className="hint">{t('newAgent.piReadOnly')}</p>}
            {picked && canFork && (
              <div className="field">
                <label className="check">
                  <input type="checkbox" checked={fork} onChange={(e) => setFork(e.target.checked)} />
                  <span>{t('newAgent.fork')}</span>
                </label>
                {fork && <p className="hint">{t('fork.shared')}</p>}
              </div>
            )}
            {picked && copying && (
              <label className="field">
                <span>{t('newAgent.first')}</span>
                <textarea className="input" rows={2} value={first} placeholder={t('newAgent.firstHint')} onChange={(e) => setFirst(normalizeSendText(e.target.value))} />
              </label>
            )}
          </div>
        )}

        {dupConfirmRec && (
          <div className="new-agent-uncertain-box" role="alert">
            <p ref={errRef}>{error || t('newAgent.dupWarn')}</p>
            <div className="new-agent-uncertain-acts">
              {dupConfirmRec.key && (
                <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void recheckUncertain(dupConfirmRec, true)}>
                  {t('newAgent.checkAgain')}
                </button>
              )}
              <button
                type="button"
                className="btn btn-sm"
                disabled={busy}
                onClick={() => {
                  setDupConfirmRec(null)
                  if (onViewList) onViewList()
                  else onClose()
                }}
              >
                {t('newAgent.viewList')}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busy}
                onClick={() => void startSession(undefined, { confirmDuplicate: true })}
              >
                {t('newAgent.startAnyway')}
              </button>
            </div>
          </div>
        )}
        {error && !dupConfirmRec && (
          uncertainRec ? (
            <div className="new-agent-uncertain-box" role="alert">
              <p ref={errRef}>{error}</p>
              <div className="new-agent-uncertain-acts">
                <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void recheckUncertain(uncertainRec)}>
                  {t('newAgent.checkAgain')}
                </button>
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={busy}
                  onClick={() => {
                    if (onViewList) onViewList()
                    else onClose()
                  }}
                >
                  {t('newAgent.viewList')}
                </button>
              </div>
            </div>
          ) : (
            <p ref={errRef} className="err new-agent-err" role="alert">
              {error}
            </p>
          )
        )}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            {t(pickedPiReadOnly ? 'common.close' : 'common.cancel')}
          </button>
          {!pickedPiReadOnly && (
            <button type="submit" className="btn btn-primary" disabled={busy || !sess || !activeDir || (tab === 'new' && (noneInstalled || customModelInvalid)) || (tab === 'resume' && !picked)}>
              {t(
                checkingUncertain
                  ? 'newAgent.checking'
                  : busy
                    ? 'newAgent.starting'
                    : tab === 'resume' && pickedRunning && !copying
                      ? 'newAgent.openRunning'
                      : copying
                        ? 'newAgent.forkGo'
                        : tab === 'resume' || activeResume
                          ? 'newAgent.resume'
                          : 'newAgent.start',
              )}
            </button>
          )}
        </div>
      </form>
    </Dialog>
      {dirPickerOpen && sess && (
        <RemoteDirPickerDialog
          sessionId={sess.id}
          initialPath={dir}
          onSelect={(pickedDir) => setDir(pickedDir)}
          onClose={() => setDirPickerOpen(false)}
          returnFocus={() => browseDirBtn.current}
        />
      )}
      {wtPickerOpen && sess && (
        <WorktreePickerDialog
          sessionId={sess.id}
          hostId={sess.host_id}
          initialDir={dir}
          runningAgents={hostRunningAgents}
          onSelect={(pickedDir) => setDir(pickedDir)}
          onClose={() => setWtPickerOpen(false)}
          returnFocus={() => wtPickerBtn.current}
        />
      )}
      {discardConfirmNode}
    </>
  )
}
