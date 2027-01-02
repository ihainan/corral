import { useCallback, useEffect, useMemo, useRef, useState, type ClipboardEvent, type DragEvent, type FormEvent, type HTMLAttributes, type KeyboardEvent } from 'react'
import { createPortal } from 'react-dom'
import { ArrowLeft, Bot, Check, ChevronDown, Copy, Download, Folder, FolderPlus, Gauge, GitBranch, GitFork, History, Loader2, Monitor, MoreHorizontal, Paperclip, Plus, RefreshCw, RotateCw, Search, Shield, Square, X } from 'lucide-react'
import { api, ApiError, authGen, errorText, type DiscoveredShell, type Host, type HostChoices, type SessionInfo } from '../api'
import { createMuxSession } from '../connect'

function localRandomUUID(): string {
  const c = globalThis.crypto
  if (typeof c?.randomUUID === 'function') return c.randomUUID()
  if (typeof c?.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    c.getRandomValues(bytes)
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (ch) => {
    const r = (Math.random() * 16) | 0
    return (ch === 'x' ? r : (r & 0x3) | 0x8).toString(16)
  })
}
import { effortName, formatShortDate, t, type I18nKey } from '../i18n'
import { Confirm, copyText, Dialog, isCoarse, Menu, MenuLayer, useToast, type MenuItem } from '../components/ui'
import { CorralMascot } from '../components/CorralMascot'
import { HerdrInstallDialog } from '../components/HerdrInstallDialog'
import { ListboxSelect, type ListboxOption } from '../components/ListboxSelect'
import { local, storageUser } from '../storage'
import { isDark, usePrefs } from '../prefs'
import { AgentGlyph, ModelGlyph } from './agentIcons'
import { NewAgentHarnessModelPicker, type HarnessModelCatalogEntry } from './NewAgentHarnessModelPicker'
import { SafeMarkdown } from './markdown'
import { paneName } from './agents'
import { MuxBadge, MuxIcon, SessionOptionRow } from './muxIcons'
import { sessionOptionLabel, sessionOptionParts } from './sessionName'
import { hostMuxAvailability, resolveHostNewMuxOptions } from './openPickerLogic'
import { isDuplicateMuxName, newSessionNameErrorKey, tmuxNormalizedPreview } from './sessionRenamePolicy'
import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'

const RemoteDirPickerDialog = lazyRetry(() =>
  import('./RemoteDirPickerDialog').then((m) => ({ default: m.RemoteDirPickerDialog })),
)
const WorktreePickerDialog = lazyRetry(() =>
  import('./WorktreePickerDialog').then((m) => ({ default: m.WorktreePickerDialog })),
)
const AgyCorraldSetupDialog = lazyRetry(() =>
  import('./AgyCorraldSetupDialog').then((m) => ({ default: m.AgyCorraldSetupDialog })),
)
const PictureDialog = lazyRetry(() =>
  import('./picture').then((m) => ({ default: m.PictureDialog })),
)
import { ATTACH_LABEL, AttachStrip, takeOut } from './attach'
import { useComposerFit } from './autosize'
import { prepareConversationSendText } from './conversationSend'
import { attachedIn, keepPaste, unsendable } from './drafts'
import { CORRAL_FILE_DRAG_MIME, decodeCorralFileDrag, hasCorralFileDrag } from './fileDragPayload'
import { geminiPath, shellPath } from './paths'
import { DRAFT_PASTE_CHARS, DRAFT_PASTE_LINES, extractClipboardFiles, resolveDraftUploadTarget, useDraftUploads } from './useComposerUploads'
import { DictationBar } from '../speech/DictationBar'
import { hasUnsavedDictation, isDictationShortcut } from '../speech/logic'
import { MicButton } from '../speech/MicButton'
import { SpeechNoticeDialog } from '../speech/NoticeDialog'
import { useDictation } from '../speech/useDictation'
import {
  fetchHostWorktrees,
  getCachedWorktreeForDir,
  getWorktreeCacheVersion,
  peekCachedWorktrees,
  recordCreatedWorktree,
  subscribeWorktreeCache,
} from './worktreeCache'
import { type GitWorktreesResponse, type RunningAgentRef } from './worktreeLogic'
import {
  AGENT_INSTALL_GUIDES,
  agentModelFlightKey,
  AgentModelFlightTracker,
  agentSupportsStartupModel,
  agyAcpReasonI18nKey,
  agyCorraldSetupActionForReason,
  agyCorraldSetupCtaI18nKey,
  buildDiscoveredShellOpenChoice,
  canForkHistoryKind,
  classifyNewAgentSessions,
  collectRunningAgentSessions,
  collectRunningOpenCodeDirs,
  computeHostDefaultDir,
  computeHostDirs,
  computeHistoryTimeBounds,
  decideHistoryEnterAction,
  dedupeHostDirs,
  discoveredShellOptionValue,
  extractRepoBasename,
  filterAttachableDiscoveredShells,
  findCrossHostMatchingDirs,
  findExistingSessionForDiscoveredShell,
  findMatchingDiscoveredShellForName,
  formatClaudeModelDisplay,
  formatDisplayDir,
  formatShortDir,
  historyRowKey,
  isAgentModelCacheStale,
  isBadFolderFormatError,
  isDiscoveredShellChoice,
  isHostAcpEntryEligible,
  isInteractiveEnterTarget,
  isPrePaneCreateStage,
  isPrePaneUnknownNewAgentError,
  isReadyHerdrMeta,
  isUncertainNewAgentError,
  isValidAgentDir,
  isValidStartupEffort,
  isValidStartupModel,
  localDayKey,
  matchRunningAgentSession,
  mergePreflightAgents,
  modelRefreshErrorKey,
  newAgentRequestSig,
  normalizeComparableTmuxSocket,
  normalizeLaunchDir,
  normalizeLaunchInfoResponse,
  openCodeDisplayModelName,
  openCodeGroupInfo,
  pickDefaultAgentKind,
  readLastKindForHost,
  reconcileUncertainNewAgent,
  resolveAgyAcpAvailability,
  resolveClaudeAliasModel,
  resolveEffortState,
  resolveHistorySearchRow,
  resolveHistorySelection,
  resolveHostAgentKinds,
  resolveHostOptionDirHint,
  resolveNewAgentBrowseTarget,
  resolveNewAgentDraft,
  resolveNewAgentLaunchParams,
  resolveNewAgentLaunchStages,
  shouldAutoFetchAgentModels,
  shouldPreserveNewAgentKey,
  splitHighlightSegments,
  STARTABLE_AGENT_KINDS,
  writeLastKindForHost,
  writeRecentDirForHost,
  type AgentLaunchInfoResponse,
  type AgentModelChoice,
  type AgyStartupMode,
  type AgyTransportMode,
  type HistoryBodyHit,
  type HistoryPreviewData,
  type HistoryProjectOption,
  type HistorySessionItem,
  type HistoryTimePreset,
  type NewAgentCheckResult,
  type NewAgentLaunchPhase,
  type NewAgentStartMeta,
  type StartableAgentKind,
  type UncertainNewAgentRef,
} from './newAgentPolicy'
import { pickInstallHerdrTarget } from './accessHint'
import { MAX_SEND_TEXT, needsPasteNormalize, normalizeSendText } from './sendText'
import { resolveInitialAgentSession } from '../paletteLogic'
import {
  decideDraftComposerEnterAction,
  getCliDraftCapabilities,
  resetHighRiskPermissionOnContextChange,
  resolveLaunchButtonCopyKey,
  resolveLaunchIntentRecoveryUi,
  type DraftPermissionMode,
  type DraftTabSnapshot,
  hasSubstantialDraftInput,
  type LaunchIntentRecoveryUi,
  type LaunchIntentStatusResponse,
} from './draftTabPolicy'

// A new agent from the conversation page: from a herdr session, a workspace
// of its own in a folder, the agent started there; from a tmux session, a
// tmux session of its own, a terminal opened on it here (or a conversation
// of before searched across all folders and resumed, or copied); its first
// message, if one is written, waits in its composer. See the gateway's apiNewAgent.

// Re-export lightweight intent bus from newAgentIntent.ts for backward
// compatibility with existing tests importing from ./newAgent.
export {
  NEW_AGENT,
  askNewAgent,
  takeNewAgentAsk,
  hasPendingNewAgentAsk,
  clearNewAgentAsk,
  type NewAgentAsk,
  type NewSubagentParent,
} from './newAgentIntent'
import type { NewSubagentParent } from './newAgentIntent'

type Kind = StartableAgentKind
type Placement = 'split' | 'workspace'
type TabMode = 'new' | 'resume'
type OldSession = HistorySessionItem
type HistoryListResponse = {
  sessions?: HistorySessionItem[]
  next?: string
  more?: boolean
  checked?: number
  oldest?: number
  auto_count?: number
  projects?: HistoryProjectOption[]
  warnings?: { kind: string; code: string }[]
}
type HistoryBodyResponse = {
  hits?: HistoryBodyHit[]
  next?: string
  more?: boolean
  checked?: number
  oldest?: number
  bytes_read?: number
  skipped_long?: boolean
  warnings?: { kind: string; code: string }[]
}
type CachedModelChoice = AgentModelChoice
type ModelListSource = 'detected' | 'fallback' | 'none'
type AgentModelsResponse = {
  models?: CachedModelChoice[]
  source?: ModelListSource
  can_refresh?: boolean
  cached_at?: number
  stale?: boolean
  refreshed?: boolean
  refresh_error?: string
}
const CUSTOM_MODEL = '__custom__'
export const NEW_HERDR_SESSION_VALUE = '__corral_new_herdr__'
export const NEW_TMUX_SESSION_VALUE = '__corral_new_tmux__'
const isNewSessionChoice = (v: string): boolean => v === NEW_HERDR_SESSION_VALUE || v === NEW_TMUX_SESSION_VALUE
const newSessionKindOf = (v: string): 'herdr_new' | 'tmux_new' | null =>
  v === NEW_HERDR_SESSION_VALUE ? 'herdr_new' : v === NEW_TMUX_SESSION_VALUE ? 'tmux_new' : null
const agentModelFlights = new AgentModelFlightTracker<AgentModelsResponse>()
const agentModelAutoRefreshed = new Map<string, number>()
const AGENT_MODEL_AUTO_COOLDOWN_MS = 10 * 60 * 1000
// How long a search through the text of past conversations goes on by itself while it finds nothing.
const BODY_SEARCH_AUTO_MS = 25_000
const wasModelAutoRefreshed = (key: string): boolean => {
  const at = agentModelAutoRefreshed.get(key)
  return at !== undefined && Date.now() - at < AGENT_MODEL_AUTO_COOLDOWN_MS
}
const markModelAutoRefreshed = (key: string) => {
  agentModelAutoRefreshed.set(key, Date.now())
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

function historyLocale(): string {
  if (typeof document !== 'undefined') {
    const lang = (document.documentElement?.lang || '').toLowerCase()
    if (lang.startsWith('en')) return 'en-US'
    if (lang.startsWith('zh')) return 'zh-CN'
  }
  return 'zh-CN'
}

function formatHistoryHHMM(ms: number): string {
  if (!ms) return ''
  const d = new Date(ms)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

function formatHistoryExactTime(ms: number): string {
  if (!ms) return ''
  try {
    const d = new Date(ms)
    const loc = historyLocale()
    const now = new Date()
    const todayKey = localDayKey(now.getTime())
    const yestKey = localDayKey(now.getTime() - 86400 * 1000)
    const dk = localDayKey(ms)
    const hhmm = formatHistoryHHMM(ms)
    if (dk === todayKey) return `${t('newAgent.history.today')} ${hhmm}`
    if (dk === yestKey) return `${t('newAgent.history.yesterday')} ${hhmm}`
    const opts: Intl.DateTimeFormatOptions =
      d.getFullYear() === now.getFullYear()
        ? { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }
        : { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }
    return new Intl.DateTimeFormat(loc, opts).format(d)
  } catch {
    return formatShortDate(ms)
  }
}

function formatHistoryFullTooltipTime(ms: number): string {
  if (!ms) return ''
  const d = new Date(ms)
  const y = d.getFullYear()
  const mo = String(d.getMonth() + 1).padStart(2, '0')
  const da = String(d.getDate()).padStart(2, '0')
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  const ss = String(d.getSeconds()).padStart(2, '0')
  return `${y}-${mo}-${da} ${hh}:${mm}:${ss}`
}

function formatHistoryDayLabel(dayKey: string, ms: number): string {
  const nowMs = Date.now()
  if (dayKey === localDayKey(nowMs)) return t('newAgent.history.today')
  if (dayKey === localDayKey(nowMs - 86400 * 1000)) return t('newAgent.history.yesterday')
  if (!ms) return dayKey
  try {
    const d = new Date(ms)
    const now = new Date(nowMs)
    const loc = historyLocale()
    if (loc.startsWith('zh')) {
      const wd = new Intl.DateTimeFormat('zh-CN', { weekday: 'long' }).format(d)
      const yr = d.getFullYear() === now.getFullYear() ? '' : `${d.getFullYear()} 年 `
      return `${yr}${d.getMonth() + 1} 月 ${d.getDate()} 日 ${wd}`
    }
    const opts: Intl.DateTimeFormatOptions =
      d.getFullYear() === now.getFullYear()
        ? { weekday: 'short', month: 'short', day: 'numeric' }
        : { year: 'numeric', month: 'short', day: 'numeric' }
    return new Intl.DateTimeFormat(loc, opts).format(d)
  } catch {
    return formatShortDate(ms)
  }
}

function formatHistoryRowTime(ms: number, searchMode: boolean): string {
  if (!ms) return ''
  if (!searchMode) return formatHistoryHHMM(ms)
  const nowMs = Date.now()
  const dk = localDayKey(ms)
  if (dk === localDayKey(nowMs)) return formatHistoryHHMM(ms)
  if (dk === localDayKey(nowMs - 86400 * 1000)) return `${t('newAgent.history.yesterday')} ${formatHistoryHHMM(ms)}`
  return formatHistorySinceDate(ms)
}

function formatHistorySinceDate(ms: number): string {
  if (!ms) return ''
  try {
    const d = new Date(ms)
    const now = new Date()
    const loc = historyLocale()
    if (loc.startsWith('zh')) {
      const yr = d.getFullYear() === now.getFullYear() ? '' : `${d.getFullYear()} 年 `
      return `${yr}${d.getMonth() + 1} 月 ${d.getDate()} 日`
    }
    return new Intl.DateTimeFormat(loc, d.getFullYear() === now.getFullYear() ? { month: 'short', day: 'numeric' } : { year: 'numeric', month: 'short', day: 'numeric' }).format(d)
  } catch {
    return formatShortDate(ms)
  }
}

function renderHighlighted(text: string, query: string) {
  const segs = splitHighlightSegments(text, query)
  if (segs.length <= 1 && !segs[0]?.hit) return text
  return segs.map((seg, i) => (seg.hit ? <mark key={i} className="hist-mark">{seg.text}</mark> : <span key={i}>{seg.text}</span>))
}

export function NewAgentDialog({
  mode = 'dialog',
  composerSheet = false,
  initialDraft,
  onDraftChange,
  sessions,
  sessionsLoaded = true,
  initialHosts,
  onHostsLoaded,
  parent,
  currentSessionId,
  currentDir,
  initialHostId,
  initialHostName,
  initialSessionId,
  terminalSessionId,
  initialDir,
  initialKind,
  initialTab,
  initialResumeQuery,
  initialFirst,
  initialAgyTransport,
  lockHost,
  onDone,
  onOpen,
  onSessionCreated,
  onViewList,
  onInstallHerdr,
  onClose,
}: {
  mode?: 'dialog' | 'tab'
  composerSheet?: boolean
  initialDraft?: DraftTabSnapshot
  onDraftChange?: (snap: DraftTabSnapshot) => void
  sessions: SessionInfo[]
  sessionsLoaded?: boolean
  initialHosts?: Host[]
  onHostsLoaded?: (hosts: Host[]) => void
  parent?: NewSubagentParent
  currentSessionId?: string
  currentDir?: string
  initialHostId?: number
  initialHostName?: string
  initialSessionId?: string
  terminalSessionId?: string
  initialDir?: string
  initialKind?: StartableAgentKind
  initialTab?: 'new' | 'resume'
  initialResumeQuery?: string
  initialFirst?: string
  initialAgyTransport?: AgyTransportMode
  lockHost?: boolean
  onDone: (s: SessionInfo, pane: string, first: string, parent?: NewSubagentParent, meta?: NewAgentStartMeta) => void
  onOpen: (s: SessionInfo, pane: string) => void
  onSessionCreated?: (s: SessionInfo) => void
  onViewList?: () => void
  onInstallHerdr?: (host: Host) => void
  onClose: () => void
}) {
  const isComposerSheet = Boolean(composerSheet) && mode !== 'tab' && !parent
  const isDraftComposer = (mode === 'tab' || isComposerSheet) && !parent
  const [createdSessions, setCreatedSessions] = useState<SessionInfo[]>(() =>
    initialDraft?.createdSessions ? [...initialDraft.createdSessions] : [],
  )
  const allSessions = useMemo(() => {
    if (!createdSessions.length) return sessions
    const ids = new Set(sessions.map((s) => s.id))
    return [...sessions, ...createdSessions.filter((s) => !ids.has(s.id))]
  }, [sessions, createdSessions])
  const allSessionsRef = useRef(allSessions)
  allSessionsRef.current = allSessions
  const hasDraftSessionOverride = Boolean(
    initialDraft?.userPickedSession ||
      (initialDraft?.sessionId && initialDraft.sessionId !== initialSessionId) ||
      initialDraft?.discoveredShellTarget,
  )
  const draftHostId = hasDraftSessionOverride
    ? (initialDraft?.hostId ?? initialHostId)
    : (initialHostId ?? initialDraft?.hostId)
  const draftSessionId = initialDraft?.sessionId || initialSessionId
  const draftKind = initialDraft?.kind ?? initialKind
  // (Where one may be started: herdr's sessions, and tmux's — locked to parent's herdr session for subagents.)
  const { ready: classifiedHerdrs, pendingState: sessionPendingState } = classifyNewAgentSessions(allSessions, {
    parentSessionId: parent?.sessionId,
  })
  // Include sessions just created from this dialog even before watchHerdr publishes initial meta.
  const herdrs = useMemo(() => {
    if (parent || !createdSessions.length) return classifiedHerdrs
    const ids = new Set(classifiedHerdrs.map((s) => s.id))
    const extra = createdSessions.filter(
      (s) => !ids.has(s.id) && (s.persistence === 'herdr' || s.persistence === 'tmux'),
    )
    return extra.length ? [...classifiedHerdrs, ...extra] : classifiedHerdrs
  }, [classifiedHerdrs, createdSessions, parent])
  const [availHosts, setAvailHosts] = useState<Host[]>(() => (initialHosts && initialHosts.length > 0 ? initialHosts : []))
  const availHostsRef = useRef<Host[]>(availHosts)
  availHostsRef.current = availHosts
  const [hostsLoaded, setHostsLoaded] = useState(false)
  const [discoveredShells, setDiscoveredShells] = useState<DiscoveredShell[]>([])
  const [discoveredShellsLoaded, setDiscoveredShellsLoaded] = useState(false)
  const [savedDiscoveredTarget, setSavedDiscoveredTarget] = useState<DiscoveredShell | null>(() => {
    const t = initialDraft?.discoveredShellTarget
    return t ? { ...t, panes: 0 } : null
  })
  const [inSessionTargetIds, setInSessionTargetIds] = useState<string[]>(() => {
    const base = initialDraft?.inSessionTargetIds ? [...initialDraft.inSessionTargetIds] : []
    const matched = !parent
      ? findExistingSessionForDiscoveredShell(herdrs, initialDraft?.discoveredShellTarget)
      : undefined
    if (matched && matched.persistence === 'tmux' && !base.includes(matched.id)) {
      base.push(matched.id)
    }
    return base
  })
  const markInSessionTarget = (s: SessionInfo) => {
    if (s.persistence !== 'tmux') return
    setInSessionTargetIds((prev) => (prev.includes(s.id) ? prev : [...prev, s.id]))
  }
  const [attachingShell, setAttachingShell] = useState(false)
  const attachShellSeqRef = useRef(0)
  const attachShellInFlightRef = useRef<{ key: string; promise: Promise<SessionInfo>; notified: boolean } | null>(null)
  const attachedShellByOptRef = useRef(new Map<string, SessionInfo>())
  const [waitingPreflight, setWaitingPreflight] = useState(false)
  const waitingPreflightRef = useRef<number | null>(null)
  const preflightWaitSeqRef = useRef(0)
  const [preflightBlockedKind, setPreflightBlockedKind] = useState<Kind | null>(null)
  const [terminalUserPicked, setTerminalUserPicked] = useState(() => hasDraftSessionOverride)
  const [installHostId, setInstallHostId] = useState<number>(0)
  const [inlineInstallHost, setInlineInstallHost] = useState<Host | null>(null)
  const refreshDiscoveredShells = () => {
    if (parent) return
    const startAuthGen = authGen()
    void api<{ shells?: DiscoveredShell[] }>('GET', '/api/discovered-shells', undefined, { timeoutMs: 12000 })
      .then((res) => {
        if (!mountedRef.current || authGen() !== startAuthGen) return
        if (Array.isArray(res?.shells)) {
          setDiscoveredShells(res.shells)
          setDiscoveredShellsLoaded(true)
        }
      })
      .catch(() => {})
  }
  useEffect(() => {
    if (parent) return
    let alive = true
    const startAuthGen = authGen()
    void api<{ shells?: DiscoveredShell[] }>('GET', '/api/discovered-shells', undefined, { timeoutMs: 12000 })
      .then((res) => {
        if (!alive || authGen() !== startAuthGen) return
        if (Array.isArray(res?.shells)) {
          setDiscoveredShells(res.shells)
          setDiscoveredShellsLoaded(true)
        }
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [parent])
  useEffect(() => {
    let alive = true
    const startAuthGen = authGen()
    void api<Host[]>('GET', '/api/hosts')
      .then((list) => {
        if (!alive || authGen() !== startAuthGen) return
        setAvailHosts(list)
        onHostsLoaded?.(list)
        if (herdrs.length === 0 && !parent) {
          const preferred = pickInstallHerdrTarget(list, allSessions)
          if (preferred) setInstallHostId(preferred.id)
        }
      })
      .catch(() => {})
      .finally(() => {
        if (alive) setHostsLoaded(true)
      })
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [herdrs.length === 0, parent])
  const [hostLock, setHostLock] = useState<number | undefined>(
    parent || lockHost === false ? undefined : initialHostId,
  )
  const hostLockCheck = !parent && hostLock ? classifyNewAgentSessions(allSessions, { hostLock }) : null
  const matchedTerminalSess = useMemo(
    () => (!parent && terminalSessionId ? allSessions.find((s) => s.id === terminalSessionId) ?? null : null),
    [parent, terminalSessionId, allSessions],
  )
  const resolvedTerminalHostId =
    !parent && !hostLock
      ? initialHostId && initialHostId > 0
        ? initialHostId
        : matchedTerminalSess && matchedTerminalSess.host_id > 0
          ? matchedTerminalSess.host_id
          : undefined
      : undefined
  const resolvedTerminalHostName =
    !parent && !hostLock ? initialHostName || matchedTerminalSess?.host_name || undefined : undefined
  const resolvedTerminalSessionId =
    !parent && !hostLock
      ? initialSessionId ||
        (matchedTerminalSess && (matchedTerminalSess.persistence === 'herdr' || matchedTerminalSess.persistence === 'tmux')
          ? matchedTerminalSess.id
          : undefined)
      : undefined
  const isTerminalTarget = !parent && !hostLock && (!!terminalSessionId || (lockHost === false && !!initialHostId))
  const resolvingTerminalSession =
    isTerminalTarget && !!terminalSessionId && !resolvedTerminalHostId && !sessionsLoaded && !terminalUserPicked
  // (That terminal is gone: the session is the user's to pick, never another host's on its own.)
  const terminalSessionNotFound =
    isTerminalTarget && !!terminalSessionId && !resolvedTerminalHostId && sessionsLoaded && !terminalUserPicked
  const terminalHostCheck =
    isTerminalTarget && resolvedTerminalHostId
      ? classifyNewAgentSessions(allSessions, { hostLock: resolvedTerminalHostId })
      : null
  const terminalHostHasReadyMux =
    isTerminalTarget && !!resolvedTerminalHostId && herdrs.some((s) => s.host_id === resolvedTerminalHostId)
  const terminalTargetHostObj = useMemo(
    () => (resolvedTerminalHostId ? availHosts.find((h) => h.id === resolvedTerminalHostId) ?? null : null),
    [resolvedTerminalHostId, availHosts],
  )
  const terminalTargetNewMuxOptions = useMemo(
    () => (terminalTargetHostObj ? resolveHostNewMuxOptions(terminalTargetHostObj, allSessions) : []),
    [terminalTargetHostObj, allSessions],
  )
  const [sid, setSid] = useState(() => {
    if (!hasDraftSessionOverride && (resolvingTerminalSession || terminalSessionNotFound)) return ''
    if (!parent && initialDraft?.discoveredShellTarget) {
      const matched = findExistingSessionForDiscoveredShell(herdrs, initialDraft.discoveredShellTarget)
      if (matched) return matched.id
    }
    if (!parent && hasDraftSessionOverride && initialDraft?.sessionId) {
      return initialDraft.sessionId
    }
    const res = resolveInitialAgentSession({
      herdrs,
      parentSessionId: parent?.sessionId,
      initialHostId: hasDraftSessionOverride ? draftHostId : (resolvedTerminalHostId ?? draftHostId),
      initialSessionId: hasDraftSessionOverride ? draftSessionId : (resolvedTerminalSessionId ?? draftSessionId),
      currentSessionId,
      lastUsedSessionId: readLastSession(),
    })
    return res.sid
  })
  const [newHostId, setNewHostId] = useState<number>(() =>
    hasDraftSessionOverride ? (draftHostId ?? 0) : (resolvedTerminalHostId ?? draftHostId ?? 0),
  )
  const [newSessionName, setNewSessionName] = useState(() => initialDraft?.newSessionName ?? '')
  const [newSessionNameErr, setNewSessionNameErr] = useState('')
  const [creatingSession, setCreatingSession] = useState(false)
  const submittingRef = useRef(false)
  const sidRef = useRef(sid)
  sidRef.current = sid

  const createKind = parent ? null : newSessionKindOf(sid)
  const termSess = createKind || isDiscoveredShellChoice(sid) ? undefined : herdrs.find((s) => s.id === sid)
  const effectiveDiscoveredShells = useMemo(() => {
    if (parent) return []
    if (!savedDiscoveredTarget || discoveredShellsLoaded) return discoveredShells
    return [...discoveredShells, savedDiscoveredTarget]
  }, [parent, discoveredShells, discoveredShellsLoaded, savedDiscoveredTarget])
  const attachableDiscoveredShells = useMemo(() => {
    if (parent) return []
    const eligibleIds = hostsLoaded && availHosts.length > 0 ? new Set(availHosts.map((h) => h.id)) : undefined
    return filterAttachableDiscoveredShells(effectiveDiscoveredShells, herdrs, {
      hostLock,
      eligibleHostIds: eligibleIds,
    })
  }, [parent, effectiveDiscoveredShells, herdrs, hostLock, hostsLoaded, availHosts])
  const selectedDiscoveredShell = useMemo(
    () =>
      !parent && isDiscoveredShellChoice(sid)
        ? attachableDiscoveredShells.find((sh) => discoveredShellOptionValue(sh) === sid) ?? null
        : null,
    [parent, sid, attachableDiscoveredShells],
  )
  // Reconcile a restored pending discovered-shell target across tab switches:
  // - If it was attached meanwhile and appears in `herdrs`, promote `sid` to
  //   the attached session ID and preserve tmux `in_session` intent.
  // - Once `/api/discovered-shells` has loaded, clear the saved placeholder if
  //   it neither attached into `herdrs` nor still exists on the host.
  useEffect(() => {
    if (parent || !savedDiscoveredTarget) return
    const savedKey = discoveredShellOptionValue(savedDiscoveredTarget)
    if (sid !== savedKey) {
      setSavedDiscoveredTarget(null)
      return
    }
    const matched = findExistingSessionForDiscoveredShell(herdrs, savedDiscoveredTarget)
    if (matched) {
      markInSessionTarget(matched)
      setSid(matched.id)
      setSavedDiscoveredTarget(null)
      return
    }
    if (discoveredShellsLoaded) {
      const stillListed = attachableDiscoveredShells.some((sh) => discoveredShellOptionValue(sh) === savedKey)
      if (!stillListed) {
        setSavedDiscoveredTarget(null)
      }
    }
  }, [parent, savedDiscoveredTarget, sid, herdrs, discoveredShellsLoaded, attachableDiscoveredShells])
  const discoveredShellLabelInput = (sh: DiscoveredShell) => ({
    host_name: sh.host_name || availHosts.find((h) => h.id === sh.host_id)?.name || `#${sh.host_id}`,
    persistence: sh.mux_kind,
    mux_session: sh.mux_kind === 'herdr' && sh.session_name === 'default' ? '' : sh.session_name,
  })
  const attachDiscoveredShellSession = (sh: DiscoveredShell): Promise<SessionInfo> => {
    const optVal = discoveredShellOptionValue(sh)
    const cachedAttached = attachedShellByOptRef.current.get(optVal)
    if (cachedAttached) {
      return Promise.resolve(cachedAttached)
    }
    const alreadyLive = findExistingSessionForDiscoveredShell(allSessionsRef.current, sh)
    if (alreadyLive) {
      attachedShellByOptRef.current.set(optVal, alreadyLive)
      return Promise.resolve(alreadyLive)
    }
    const existingFlight = attachShellInFlightRef.current
    if (existingFlight && existingFlight.key === optVal) {
      return existingFlight.promise
    }
    const flight: { key: string; promise: Promise<SessionInfo>; notified: boolean } = {
      key: optVal,
      notified: false,
      promise: Promise.resolve(null as unknown as SessionInfo),
    }
    const p = api<(SessionInfo & { reused?: boolean }) | HostChoices>('POST', '/api/sessions', {
      host_id: sh.host_id,
      cols: 120,
      rows: 36,
      open: buildDiscoveredShellOpenChoice(sh),
    }).then((res) => {
      if ('choose' in res) {
        throw new ApiError(0, 'start_failed', 'unexpected session picker response')
      }
      attachedShellByOptRef.current.set(optVal, res)
      if (!flight.notified) {
        flight.notified = true
        onSessionCreated?.(res)
      }
      return res
    })
    flight.promise = p
    attachShellInFlightRef.current = flight
    void p.finally(() => {
      if (attachShellInFlightRef.current?.promise === p) {
        attachShellInFlightRef.current = null
      }
    })
    return p
  }
  const waitingTerminalHost =
    isTerminalTarget &&
    !terminalUserPicked &&
    !!resolvedTerminalHostId &&
    !termSess &&
    !createKind &&
    (!sessionsLoaded || (terminalHostCheck?.pendingState ?? 'none') !== 'none' || (!terminalHostHasReadyMux && !hostsLoaded))
  const terminalPending = resolvingTerminalSession || waitingTerminalHost
  // (A host that dropped its connection may take minutes to come back: another
  // session can be picked meanwhile.)
  const terminalHostReconnecting = waitingTerminalHost && terminalHostCheck?.pendingState === 'reconnecting'
  const terminalHostUnavailable =
    isTerminalTarget &&
    !terminalUserPicked &&
    !!resolvedTerminalHostId &&
    !terminalPending &&
    !termSess &&
    !createKind &&
    !terminalHostHasReadyMux &&
    terminalTargetNewMuxOptions.length === 0
  const eligibleNewHosts = useMemo(
    () => (parent ? [] : availHosts.filter((h) => resolveHostNewMuxOptions(h, allSessions).length > 0)),
    [parent, availHosts, allSessions],
  )
  const lockedHost = useMemo(
    () => (!parent && hostLock ? availHosts.find((h) => h.id === hostLock) ?? null : null),
    [parent, hostLock, availHosts],
  )
  const selectedNewHost = useMemo(() => {
    if (parent) return null
    if (hostLock) return lockedHost
    if (termSess) return availHosts.find((h) => h.id === termSess.host_id) ?? null
    if (newHostId > 0) {
      const hit = availHosts.find((h) => h.id === newHostId)
      if (hit) return hit
    }
    if (isTerminalTarget && !terminalUserPicked && resolvedTerminalHostId) {
      return availHosts.find((h) => h.id === resolvedTerminalHostId) ?? null
    }
    if (resolvingTerminalSession) return null
    return (
      eligibleNewHosts.find((h) => hostMuxAvailability(h, allSessions).herdr) ??
      eligibleNewHosts[0] ??
      availHosts[0] ??
      null
    )
  }, [
    parent,
    hostLock,
    lockedHost,
    termSess,
    newHostId,
    isTerminalTarget,
    terminalUserPicked,
    resolvedTerminalHostId,
    resolvingTerminalSession,
    availHosts,
    eligibleNewHosts,
    allSessions,
  ])
  const newMuxOptions = useMemo(
    () => (parent || !selectedNewHost ? [] : resolveHostNewMuxOptions(selectedNewHost, allSessions)),
    [parent, selectedNewHost, allSessions],
  )
  const hostScopedExisting = useMemo(() => {
    if (parent) return herdrs
    if (hostLock) return herdrs.filter((s) => s.host_id === hostLock)
    return herdrs
  }, [parent, hostLock, herdrs])
  const requestedHostHasSessions = !parent && !!hostLock && herdrs.some((s) => s.host_id === hostLock)
  const requestedHostHasDiscovered = !parent && !!hostLock && attachableDiscoveredShells.some((sh) => sh.host_id === hostLock)
  const requestedHostMissing = !parent && !!hostLock && !requestedHostHasSessions && !requestedHostHasDiscovered
  const canCreateForLockedHost = requestedHostMissing && (hostLockCheck?.pendingState ?? 'none') === 'none' && newMuxOptions.length > 0
  const canCreateForUnlockedInitialHost =
    !parent &&
    !hostLock &&
    !terminalUserPicked &&
    !!resolvedTerminalHostId &&
    !terminalHostHasReadyMux &&
    (terminalHostCheck?.pendingState ?? 'none') === 'none' &&
    !termSess &&
    !createKind &&
    selectedNewHost?.id === resolvedTerminalHostId &&
    newMuxOptions.length > 0
  const canCreateWithoutSessions =
    !parent &&
    !hostLock &&
    !terminalPending &&
    !terminalHostUnavailable &&
    herdrs.length === 0 &&
    sessionPendingState === 'none' &&
    newMuxOptions.length > 0

  // Resolve terminal targets once /api/sessions arrives, auto-select the
  // recommended new-session option when the target host has no running sessions,
  // and keep createKind compatible if the user switches target hosts. Never
  // silently fall back to another host when a terminal target host is known.
  useEffect(() => {
    if (parent || waitingPreflight || waitingPreflightRef.current !== null) return
    if (isTerminalTarget && !terminalUserPicked && resolvedTerminalHostId && !termSess && !createKind) {
      if (newHostId !== resolvedTerminalHostId) setNewHostId(resolvedTerminalHostId)
      if (terminalHostHasReadyMux) {
        const pickedTerm = resolveInitialAgentSession({
          herdrs,
          initialHostId: resolvedTerminalHostId,
          initialSessionId: resolvedTerminalSessionId,
        }).sid
        if (pickedTerm) {
          setSid(pickedTerm)
          return
        }
      }
    }
    if (canCreateForLockedHost || canCreateForUnlockedInitialHost || canCreateWithoutSessions) {
      if (!isNewSessionChoice(sid) && !isDiscoveredShellChoice(sid)) {
        const nextChoice = newMuxOptions[0].kind === 'herdr_new' ? NEW_HERDR_SESSION_VALUE : NEW_TMUX_SESSION_VALUE
        setSid(nextChoice)
        if (selectedNewHost && newHostId !== selectedNewHost.id) setNewHostId(selectedNewHost.id)
      }
    } else if (
      !hostLock &&
      !terminalPending &&
      !terminalHostUnavailable &&
      !terminalSessionNotFound &&
      !(isTerminalTarget && !terminalUserPicked && resolvedTerminalHostId) &&
      hostsLoaded &&
      !sid &&
      herdrs.length > 0
    ) {
      const fb = resolveInitialAgentSession({
        herdrs,
        currentSessionId,
        lastUsedSessionId: readLastSession(),
      }).sid
      if (fb) setSid(fb)
    }
    if (createKind && newMuxOptions.length > 0 && !newMuxOptions.some((o) => o.kind === createKind)) {
      setSid(newMuxOptions[0].kind === 'herdr_new' ? NEW_HERDR_SESSION_VALUE : NEW_TMUX_SESSION_VALUE)
      setNewSessionNameErr('')
    }
  }, [
    parent,
    waitingPreflight,
    hostLock,
    isTerminalTarget,
    terminalUserPicked,
    resolvedTerminalHostId,
    resolvedTerminalSessionId,
    terminalHostHasReadyMux,
    terminalPending,
    terminalHostUnavailable,
    terminalSessionNotFound,
    hostsLoaded,
    herdrs,
    currentSessionId,
    canCreateForLockedHost,
    canCreateForUnlockedInitialHost,
    canCreateWithoutSessions,
    sid,
    termSess,
    createKind,
    newMuxOptions,
    selectedNewHost,
    newHostId,
  ])

  const formRef = useRef<HTMLFormElement>(null)
  const staticSessionRef = useRef<HTMLDivElement>(null)
  const recoverSessionFocusRef = useRef(false)
  const sessionFieldHadFocusRef = useRef(false)
  const terminalPickable = waitingTerminalHost && sessionsLoaded && (hostScopedExisting.length > 0 || attachableDiscoveredShells.length > 0)
  const showStaticSession = !parent && hostScopedExisting.length === 1 && attachableDiscoveredShells.length === 0 && newMuxOptions.length === 0 && !!termSess
  const prevShowStaticSessionRef = useRef(showStaticSession)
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
  const terminalCurrentHost = useMemo(
    () =>
      termSess
        ? availHosts.find((h) => h.id === termSess.host_id) ?? null
        : selectedDiscoveredShell
          ? availHosts.find((h) => h.id === selectedDiscoveredShell.host_id) ?? selectedNewHost
          : selectedNewHost,
    [availHosts, termSess, selectedDiscoveredShell, selectedNewHost],
  )
  const terminalActiveHostId =
    termSess?.host_id ??
    selectedDiscoveredShell?.host_id ??
    terminalCurrentHost?.id ??
    (isTerminalTarget && !terminalUserPicked && resolvedTerminalHostId ? resolvedTerminalHostId : 0)
  const inSession = Boolean(parent || terminalSessionId)
  const [tab, setTab] = useState<TabMode>(() => (parent ? 'new' : initialDraft?.tabMode ?? initialTab ?? 'new'))
  const [agyTransport, setAgyTransport] = useState<AgyTransportMode>(() =>
    !parent && !inSession && (initialDraft?.agyTransport ?? initialAgyTransport) === 'acp' ? 'acp' : 'terminal',
  )
  const [agySandbox, setAgySandbox] = useState<boolean>(() => initialDraft?.agySandbox ?? false)
  const [agyAcpSandbox, setAgyAcpSandbox] = useState<boolean>(() => initialDraft?.agyAcpSandbox ?? true)
  const [agyRunModePopOpen, setAgyRunModePopOpen] = useState(false)
  const [corraldSetup, setCorraldSetup] = useState<{ hostId: number; hostName: string; reason: string } | null>(null)
  const agyRunModeTriggerRef = useRef<HTMLButtonElement>(null)
  const agyRunModePopRef = useRef<HTMLDivElement>(null)
  const [agyRunModePopPos, setAgyRunModePopPos] = useState<{ left: number; top?: number; bottom?: number; width: number; maxHeight: number } | null>(null)
  const [acpHostId, setAcpHostId] = useState<number>(() => {
    const seed = hostLock ?? draftHostId ?? initialHostId ?? 0
    return seed > 0 ? seed : 0
  })
  const acpHostPickedRef = useRef(false)
  const acpHostRestoredRef = useRef(Boolean(initialDraft?.agyTransport === 'acp' && initialDraft.hostId && initialDraft.hostId > 0))
  const acpEligibleHosts = useMemo(
    () => (hostLock ? availHosts.filter((h) => h.id === hostLock) : availHosts),
    [availHosts, hostLock],
  )
  const acpHostMissing =
    hostsLoaded &&
    acpHostId > 0 &&
    (acpHostRestoredRef.current || acpHostPickedRef.current) &&
    !acpEligibleHosts.some((h) => h.id === acpHostId)
  const acpHost = useMemo(() => {
    if (acpHostMissing) return null
    if (acpHostId > 0) {
      const exact = acpEligibleHosts.find((h) => h.id === acpHostId)
      if (exact) return exact
    }
    if (terminalCurrentHost && acpEligibleHosts.some((h) => h.id === terminalCurrentHost.id)) {
      return terminalCurrentHost
    }
    return acpEligibleHosts[0] ?? null
  }, [acpHostMissing, acpEligibleHosts, acpHostId, terminalCurrentHost])
  const hasAcpEligibleHost = useMemo(
    () => !parent && !inSession && acpEligibleHosts.some((h) => isHostAcpEntryEligible(h)),
    [parent, inSession, acpEligibleHosts],
  )
  const [kind, setKind] = useState<Kind>(() => {
    if (draftKind) return draftKind
    const seedHost = agyTransport === 'acp' && !parent && !inSession ? acpHost : terminalCurrentHost
    const seedHostId = agyTransport === 'acp' && !parent && !inSession ? (acpHost?.id ?? 0) : terminalActiveHostId
    const initResolved = resolveHostAgentKinds(seedHost?.capabilities?.agents)
    return pickDefaultAgentKind(initResolved.kinds, readLastKindForHost(local, seedHostId || undefined), initResolved.unknownKinds) ?? 'claude'
  })
  const effectiveAgyTransport: 'terminal' | 'acp' = !parent && !inSession && agyTransport === 'acp' ? 'acp' : 'terminal'
  const isAgyAcpLaunch = tab === 'new' && kind === 'agy' && effectiveAgyTransport === 'acp'
  const sess = isAgyAcpLaunch ? undefined : termSess
  const effectiveAgySandbox = isAgyAcpLaunch ? agyAcpSandbox : agySandbox
  const pickerAgySandbox = effectiveAgyTransport === 'acp' ? agyAcpSandbox : agySandbox
  const currentHost = isAgyAcpLaunch ? acpHost : terminalCurrentHost
  const activeHostId = isAgyAcpLaunch
    ? (acpHost?.id ?? (acpHostMissing ? 0 : acpHostId > 0 ? acpHostId : 0))
    : terminalActiveHostId
  const otherHostHasAcp = useMemo(
    () =>
      !hostLock &&
      acpEligibleHosts.some(
        (h) => h.id !== activeHostId && resolveAgyAcpAvailability({ host: h }).available,
      ),
    [hostLock, acpEligibleHosts, activeHostId],
  )
  useEffect(() => {
    if (!isAgyAcpLaunch && !acpHostPickedRef.current && terminalActiveHostId > 0 && acpHostId !== terminalActiveHostId) {
      setAcpHostId(terminalActiveHostId)
    }
  }, [isAgyAcpLaunch, terminalActiveHostId, acpHostId])
  useEffect(() => {
    if (agyRunModePopOpen && (tab !== 'new' || kind !== 'agy' || parent || inSession)) {
      setAgyRunModePopOpen(false)
    }
  }, [agyRunModePopOpen, tab, kind, parent, inSession])
  useEffect(() => {
    if (!agyRunModePopOpen) {
      setAgyRunModePopPos(null)
      return
    }
    const updatePos = () => {
      const trig = agyRunModeTriggerRef.current
      if (!trig) return
      const rect = trig.getBoundingClientRect()
      const vv = window.visualViewport
      const vl = vv && Number.isFinite(vv.offsetLeft) ? vv.offsetLeft : 0
      const vt = vv && Number.isFinite(vv.offsetTop) ? vv.offsetTop : 0
      const vw = vv && Number.isFinite(vv.width) && vv.width > 0 ? vv.width : window.innerWidth
      const vh = vv && Number.isFinite(vv.height) && vv.height > 0 ? vv.height : window.innerHeight
      const vr = vl + vw
      const vb = Math.min(vt + vh, window.innerHeight - 16)
      const paneEl = trig.closest('.new-agent-draft-pane') as HTMLElement | null
      const paneRect = paneEl ? paneEl.getBoundingClientRect() : null
      const boundLeft = paneRect ? Math.max(vl, paneRect.left) : vl
      const boundRight = paneRect ? Math.min(vr, paneRect.right) : vr
      const boundW = Math.max(240, boundRight - boundLeft)
      const width = Math.min(360, Math.max(240, boundW - 24))
      const left = Math.max(boundLeft + 12, Math.min(rect.left, boundRight - width - 12))
      const spaceAbove = Math.max(0, rect.top - vt - 16)
      const spaceBelow = Math.max(0, vb - rect.bottom - 16)
      if (spaceAbove >= 280 || spaceAbove >= spaceBelow) {
        const maxHeight = Math.max(120, Math.min(420, spaceAbove - 6))
        setAgyRunModePopPos({ left, bottom: Math.max(window.innerHeight - vb + 12, window.innerHeight - rect.top + 6), width, maxHeight })
      } else {
        const maxHeight = Math.max(120, Math.min(420, spaceBelow - 6))
        setAgyRunModePopPos({ left, top: Math.max(vt + 12, Math.min(vb - Math.min(maxHeight, 120) - 12, rect.bottom + 6)), width, maxHeight })
      }
    }
    updatePos()
    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target as Node | null
      if (!target) return
      if (agyRunModeTriggerRef.current?.contains(target)) return
      if (agyRunModePopRef.current?.contains(target)) return
      setAgyRunModePopOpen(false)
    }
    const onKeyDown = (ev: globalThis.KeyboardEvent) => {
      if (ev.key === 'Escape') {
        ev.preventDefault()
        ev.stopPropagation()
        setAgyRunModePopOpen(false)
        agyRunModeTriggerRef.current?.focus()
      }
    }
    const scrollParents: HTMLElement[] = []
    let curEl: HTMLElement | null = agyRunModeTriggerRef.current?.parentElement ?? null
    while (curEl) {
      scrollParents.push(curEl)
      curEl = curEl.parentElement
    }
    window.addEventListener('resize', updatePos)
    window.addEventListener('scroll', updatePos)
    for (const sp of scrollParents) sp.addEventListener('scroll', updatePos, { passive: true })
    document.addEventListener('pointerdown', onPointerDown, true)
    window.addEventListener('keydown', onKeyDown, true)
    return () => {
      window.removeEventListener('resize', updatePos)
      window.removeEventListener('scroll', updatePos)
      for (const sp of scrollParents) sp.removeEventListener('scroll', updatePos)
      document.removeEventListener('pointerdown', onPointerDown, true)
      window.removeEventListener('keydown', onKeyDown, true)
    }
  }, [agyRunModePopOpen])
  // Any existing ready session on the same host (used for directory browse /
  // model cache / resume search when creating a new session on a host that
  // already has another session open).
  const hostHelperSess = useMemo(
    () =>
      isAgyAcpLaunch
        ? activeHostId > 0
          ? herdrs.find((s) => s.host_id === activeHostId)
          : undefined
        : sess ?? (activeHostId > 0 ? herdrs.find((s) => s.host_id === activeHostId) : undefined),
    [isAgyAcpLaunch, sess, activeHostId, herdrs],
  )
  // Allow remote directory & worktree browsing on both warm hosts (active session)
  // and 0-session cold hosts (using /api/hosts/{id}/files & /git/worktrees when
  // the host is not legacy interactive-ask-only).
  const canBrowseRemote = Boolean(hostHelperSess || (activeHostId > 0 && currentHost?.auth !== 'ask'))
  // Align picker/worktree browsing 1-to-1 with the actual launch target (P1-1):
  // explicitly chosen existing session -> session API; new session or ACP on host -> host API.
  const browseTarget = resolveNewAgentBrowseTarget({
    chosenSessionId: isAgyAcpLaunch ? undefined : sess?.id,
    chosenSessionHostId: isAgyAcpLaunch ? undefined : sess?.host_id,
    activeHostId,
    hostAuth: currentHost?.auth,
    helperSessionId: hostHelperSess?.id,
    helperSessionHostId: hostHelperSess?.host_id,
  })
  const preferHostBrowseApi = browseTarget.preferHostApi
  const browseSessionId = browseTarget.sessionId
  const browseHostId = browseTarget.hostId
  // (Kept with the host it was asked for: for one render after a host switch it is
  // still the other host's answer, and must not decide what this host offers.)
  const [launchInfoRec, setLaunchInfoRec] = useState<{ hostId: number; data: AgentLaunchInfoResponse } | null>(null)
  type HostCapsRecord = { agents: NonNullable<Host['capabilities']>['agents']; checkedAt: number }
  const [hostCapsById, setHostCapsById] = useState<Record<number, HostCapsRecord>>({})
  const hostCapsByIdRef = useRef<Record<number, HostCapsRecord>>({})
  const launchInfoSeq = useRef(0)
  const lastAppliedSeqByHostRef = useRef<Record<number, number>>({})
  const launchInfoTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const launchInfoInFlightRef = useRef<{ sig: string; authGen: number; promise: Promise<AgentLaunchInfoResponse> } | null>(null)
  const launchInfoLoadedRef = useRef<{ sig: string; data: AgentLaunchInfoResponse } | null>(null)
  const recheckAgentsBtnRef = useRef<HTMLButtonElement>(null)
  const noneBoxRef = useRef<HTMLDivElement>(null)
  const [launchInfoRefreshTick, setLaunchInfoRefreshTick] = useState(0)
  const [recheckingAgents, setRecheckingAgents] = useState(false)
  const recheckingAgentsRef = useRef(false)
  const [recheckErr, setRecheckErr] = useState('')
  const [copiedGuide, setCopiedGuide] = useState<string | null>(null)
  const updateHostCapsRecord = (
    hostId: number,
    agents: NonNullable<Host['capabilities']>['agents'] | null | undefined,
    checkedAt: number | undefined,
  ) => {
    if (hostId <= 0 || !agents || Object.keys(agents).length === 0) return
    const nextCheckedAt = typeof checkedAt === 'number' && Number.isFinite(checkedAt) && checkedAt > 0 ? checkedAt : 0
    if (nextCheckedAt <= 0) return
    const cur = hostCapsByIdRef.current[hostId]
    if (cur && nextCheckedAt <= cur.checkedAt) return
    hostCapsByIdRef.current = { ...hostCapsByIdRef.current, [hostId]: { agents, checkedAt: nextCheckedAt } }
    setHostCapsById(hostCapsByIdRef.current)
  }
  // The newest check of a host: the host list's, or one made since in this window.
  const newestHostCaps = (
    records: Record<number, HostCapsRecord>,
    hostId: number,
    listed?: Host['capabilities'] | null,
  ): { agents?: NonNullable<Host['capabilities']>['agents'] | null; checkedAt?: number } => {
    const rec = hostId > 0 ? records[hostId] : undefined
    const listedAt = typeof listed?.checked_at === 'number' && listed.checked_at > 0 ? listed.checked_at : 0
    return rec && (rec.checkedAt > listedAt || !listed?.agents)
      ? rec
      : { agents: listed?.agents, checkedAt: listed?.checked_at }
  }
  const recheckHostAgents = async () => {
    if (!activeHostId || recheckingAgents || recheckingAgentsRef.current) return
    cancelPendingStart()
    recheckingAgentsRef.current = true
    const startAuthGen = authGen()
    setRecheckingAgents(true)
    setRecheckErr('')
    try {
      const r = await api<{ ok: boolean; host?: Host }>('POST', `/api/hosts/${activeHostId}/probe`, undefined, { timeoutMs: 60000 })
      if (!mountedRef.current || authGen() !== startAuthGen) return
      const updated = r.host ?? (await api<Host>('GET', `/api/hosts/${activeHostId}`))
      if (!mountedRef.current || authGen() !== startAuthGen) return
      const nextHosts = availHostsRef.current.map((h) => (h.id === updated.id ? updated : h))
      setAvailHosts(nextHosts)
      onHostsLoaded?.(nextHosts)
      updateHostCapsRecord(updated.id, updated.capabilities?.agents, updated.capabilities?.checked_at)
      // Clear stale preflight and force a fresh /agent-launch-info lookup so
      // previously cached missing CLI entries do not override the fresh probe.
      setLaunchInfoRec(null)
      setLaunchInfoRefreshTick((n) => n + 1)
    } catch (e) {
      if (!mountedRef.current || authGen() !== startAuthGen) return
      setRecheckErr(errorText(e))
    } finally {
      recheckingAgentsRef.current = false
      if (mountedRef.current && authGen() === startAuthGen) setRecheckingAgents(false)
    }
  }
  const copyGuideCmd = async (kindKey: string, cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedGuide(kindKey)
      window.setTimeout(() => setCopiedGuide((cur) => (cur === kindKey ? null : cur)), 1500)
    }
  }
  const sessionGone = !isAgyAcpLaunch && !parent && !sess && !createKind && !selectedDiscoveredShell && !attachingShell && herdrs.length > 0 && !requestedHostMissing && !terminalPending && !terminalHostUnavailable
  const dirHostRef = useMemo(
    () =>
      isAgyAcpLaunch
        ? activeHostId > 0
          ? { id: '', host_id: activeHostId }
          : undefined
        : hostHelperSess ?? (activeHostId > 0 ? { id: '', host_id: activeHostId } : initialHostId && initialHostId > 0 ? { id: '', host_id: initialHostId } : undefined),
    [isAgyAcpLaunch, hostHelperSess, activeHostId, initialHostId],
  )
  // (Folders started on this host lately, then folders running agents work in.)
  const dirs = useMemo(
    () => dedupeHostDirs(computeHostDirs(dirHostRef, local, parent?.dir)),
    [dirHostRef, parent?.dir],
  )

  const currentSessObj = currentSessionId ? herdrs.find((s) => s.id === currentSessionId) : undefined
  const initialDirMatchesHost = !initialHostId || activeHostId === initialHostId || activeHostId === 0
  const canUseCurrentDir =
    !parent &&
    !initialSessionId &&
    !!currentDir?.trim() &&
    !!currentSessObj &&
    sid === currentSessObj.id &&
    (!initialHostId || currentSessObj.host_id === initialHostId)
  const [defaultDir, setDefaultDir] = useState(
    () =>
      initialDraft?.defaultDir !== undefined
        ? initialDraft.defaultDir.trim()
        : (initialDirMatchesHost ? initialDir?.trim() : '') ||
          (canUseCurrentDir ? currentDir!.trim() : '') ||
          computeHostDefaultDir(dirHostRef, local, parent?.dir),
  )
  const [dir, setDir] = useState(() => initialDraft?.dir || defaultDir)
  const [dirFocused, setDirFocused] = useState(false)
  const [crossHostDirSuggest, setCrossHostDirSuggest] = useState<{ repoName: string; candidates: string[] } | null>(null)
  const [launchPhase, setLaunchPhase] = useState<NewAgentLaunchPhase>('idle')
  const launchPhaseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const clearLaunchPhaseTimer = () => {
    if (launchPhaseTimerRef.current !== null) {
      clearTimeout(launchPhaseTimerRef.current)
      launchPhaseTimerRef.current = null
    }
  }
  useEffect(() => () => clearLaunchPhaseTimer(), [])
  const lastDirHostId = useRef<number | null>(
    activeHostId > 0
      ? activeHostId
      : initialDraft?.hostId && initialDraft.hostId > 0
        ? initialDraft.hostId
        : initialHostId && initialHostId > 0
          ? initialHostId
          : null,
  )
  const hostPickedRef = useRef(false) // (the next host change comes from the user)
  const dirTouchedRef = useRef(
    Boolean(
      initialDraft?.dir?.trim() &&
        initialDraft?.defaultDir !== undefined &&
        initialDraft.dir.trim() !== initialDraft.defaultDir.trim(),
    ),
  ) // (a folder the user chose, "~/" too, is not replaced by the host's default)
  const pickDir = (d: string) => {
    cancelPendingStart()
    dirTouchedRef.current = true
    setCrossHostDirSuggest(null)
    setDir(d)
  }
  useEffect(() => {
    if (parent || waitingPreflight || waitingPreflightRef.current !== null) return
    const hostId = activeHostId > 0 ? activeHostId : null
    if (hostId === null || hostId <= 0) return
    if (lastDirHostId.current !== null && lastDirHostId.current !== hostId) {
      const prevDir = dir
      const nextDefault = computeHostDefaultDir(dirHostRef, local)
      setDefaultDir(nextDefault)
      // (The window opens on the hosts known from before; the fresh list can then settle on
      // another host by itself. Only a host the user picked replaces a folder already typed.)
      const userPicked = hostPickedRef.current
      hostPickedRef.current = false
      if (!dirTouchedRef.current || userPicked) setDir(nextDefault)
      if (userPicked) {
        const targetDirs = dedupeHostDirs(computeHostDirs(dirHostRef, local))
        const matches = findCrossHostMatchingDirs(prevDir, targetDirs, nextDefault)
        if (matches.length > 0) {
          setCrossHostDirSuggest({ repoName: extractRepoBasename(prevDir), candidates: matches })
        } else {
          setCrossHostDirSuggest(null)
        }
      } else {
        setCrossHostDirSuggest(null)
      }
      setFork(false)
      setWorktree(false)
      setWorktreeBranch('')
      setPickedKey(null)
      setPickedHitLoc('')
      setProjectFilter('')
      setProjects([])
      setPool(null)
      setPoolError(null)
      setPoolWarnings([])
      setError('')
    } else if (lastDirHostId.current === null && !dirTouchedRef.current && dir === '~/') {
      const nextDefault = computeHostDefaultDir(dirHostRef, local)
      setDefaultDir(nextDefault)
      setDir(nextDefault)
    }
    lastDirHostId.current = hostId
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeHostId, parent, waitingPreflight])
  const [pinnedInitialKind, setPinnedInitialKind] = useState<Kind | null>(() => initialKind ?? null)
  const [manualKindByHost, setManualKindByHost] = useState<Record<number, Kind>>({})
  const pinnedInitialKindRef = useRef<boolean>(!!initialKind)
  const manualKindByHostRef = useRef<Record<number, Kind>>({})
  const lastKindAutoHostRef = useRef<number>(initialDraft?.hostId ?? activeHostId)
  const sessId = sess?.id ?? hostHelperSess?.id ?? ''
  const sessHostId = sess?.host_id ?? activeHostId
  const launchInfo = launchInfoRec && launchInfoRec.hostId === sessHostId ? launchInfoRec.data : null
  const preflightPending = !!sessId && tab === 'new' && launchInfo === null && isValidAgentDir(dir.trim() || '~/')
  const keepKinds = useMemo<StartableAgentKind[]>(() => {
    const out: StartableAgentKind[] = []
    if (pinnedInitialKind) out.push(pinnedInitialKind)
    const manualK = (activeHostId > 0 ? manualKindByHost[activeHostId] : undefined) ?? manualKindByHost[-1]
    if (manualK && !out.includes(manualK)) {
      out.push(manualK)
    }
    return out
  }, [pinnedInitialKind, manualKindByHost, activeHostId])
  const { agents: baseHostAgents, checkedAt: baseHostCheckedAt } = newestHostCaps(
    hostCapsById,
    activeHostId,
    currentHost?.capabilities,
  )
  const effectiveHostAgents = useMemo(
    () =>
      mergePreflightAgents(
        baseHostAgents,
        launchInfo?.preflight,
        baseHostCheckedAt,
        undefined,
        { preflightPending, keepKinds },
      ),
    [baseHostAgents, baseHostCheckedAt, launchInfo?.preflight, preflightPending, keepKinds],
  )
  const { kinds: visibleKinds, known: kindsKnown, unknownKinds, piInstalled } = useMemo(
    () => resolveHostAgentKinds(effectiveHostAgents),
    [effectiveHostAgents],
  )
  const unknownKindSet = useMemo(() => new Set(unknownKinds), [unknownKinds])
  const noneInstalled = kindsKnown && visibleKinds.length === 0
  useEffect(() => {
    if (waitingPreflight || waitingPreflightRef.current !== null) return
    const hostId = activeHostId
    // P1-13: Never auto-switch kind away from Antigravity while the user is
    // explicitly in Antigravity ACP mode and browsing/switching ACP target hosts.
    if (isAgyAcpLaunch) {
      if (hostId > 0) lastKindAutoHostRef.current = hostId
      return
    }
    const prevHostId = lastKindAutoHostRef.current
    const hostChanged = hostId > 0 && prevHostId !== hostId
    const switchedRealHost = hostChanged && prevHostId > 0
    if (hostId > 0) lastKindAutoHostRef.current = hostId
    if (switchedRealHost && pinnedInitialKindRef.current) {
      pinnedInitialKindRef.current = false
      setPinnedInitialKind(null)
    }
    if (visibleKinds.length === 0) return
    // An explicit initialKind passed when opening the dialog is never overwritten
    // on the initial host; only an explicit user click or switching host clears it.
    if (pinnedInitialKindRef.current) return
    if (hostId > 0 && manualKindByHostRef.current[-1] && !manualKindByHostRef.current[hostId]) {
      manualKindByHostRef.current[hostId] = manualKindByHostRef.current[-1]
      delete manualKindByHostRef.current[-1]
    }
    const manualForHost = (hostId > 0 ? manualKindByHostRef.current[hostId] : undefined) ?? manualKindByHostRef.current[-1]
    const pickFallback = () =>
      (manualForHost && visibleKinds.includes(manualForHost) ? manualForHost : null) ??
      pickDefaultAgentKind(visibleKinds, readLastKindForHost(local, hostId), unknownKinds)
    if (hostChanged) {
      const next = pickFallback()
      if (next && next !== kind) setKind(next)
      return
    }
    // Once this host's check is done, the selected kind is always one that is shown.
    // While still pending, switch away only if the selected kind is confirmed missing
    // and wasn't picked by hand for this host.
    if (!visibleKinds.includes(kind)) {
      const kindConfirmedGone =
        effectiveHostAgents?.[kind] === 'missing' || effectiveHostAgents?.[kind] === 'broken'
      if (!preflightPending || (kindConfirmedGone && manualForHost !== kind)) {
        const next = pickFallback()
        if (next && next !== kind) setKind(next)
      }
    }
  }, [activeHostId, isAgyAcpLaunch, visibleKinds, unknownKinds, kind, effectiveHostAgents, waitingPreflight, preflightPending])
  const [modelChoice, setModelChoice] = useState<string>(() => initialDraft?.modelChoice ?? '')
  const [customModel, setCustomModel] = useState<string>(() => initialDraft?.customModel ?? '')
  const [effortChoice, setEffortChoice] = useState<string>(() => initialDraft?.effortChoice ?? '')
  const [cachedModels, setCachedModels] = useState<CachedModelChoice[]>([])
  const [modelSource, setModelSource] = useState<ModelListSource>('none')
  const [canRefreshModels, setCanRefreshModels] = useState(false)
  const [modelLoadFailed, setModelLoadFailed] = useState(false)
  const [modelRetryTick, setModelRetryTick] = useState(0)
  const [fetchingModels, setFetchingModels] = useState(false)
  const [refreshingModels, setRefreshingModels] = useState(false)
  const [refreshNotice, setRefreshNotice] = useState('')
  const [hmPickerOpen, setHmPickerOpen] = useState(false)
  const [draftPromptFocused, setDraftPromptFocused] = useState(false)
  const [draftMascotPetted, setDraftMascotPetted] = useState(false)
  const draftMascotPettedRef = useRef(false)
  const draftMascotPetTimerRef = useRef<number | null>(null)
  const draftMascotPetRafRef = useRef<number | null>(null)
  useEffect(() => {
    return () => {
      if (draftMascotPetTimerRef.current !== null) window.clearTimeout(draftMascotPetTimerRef.current)
      if (draftMascotPetRafRef.current !== null) cancelAnimationFrame(draftMascotPetRafRef.current)
    }
  }, [])
  const handlePetDraftMascot = () => {
    if (draftMascotPetTimerRef.current !== null) {
      window.clearTimeout(draftMascotPetTimerRef.current)
      draftMascotPetTimerRef.current = null
    }
    if (draftMascotPetRafRef.current !== null) {
      cancelAnimationFrame(draftMascotPetRafRef.current)
      draftMascotPetRafRef.current = null
    }
    const armReset = () => {
      draftMascotPetTimerRef.current = window.setTimeout(() => {
        draftMascotPettedRef.current = false
        setDraftMascotPetted(false)
        draftMascotPetTimerRef.current = null
      }, 1250)
    }
    if (draftMascotPettedRef.current) {
      draftMascotPettedRef.current = false
      setDraftMascotPetted(false)
      draftMascotPetRafRef.current = requestAnimationFrame(() => {
        draftMascotPetRafRef.current = null
        draftMascotPettedRef.current = true
        setDraftMascotPetted(true)
        armReset()
      })
      return
    }
    draftMascotPettedRef.current = true
    setDraftMascotPetted(true)
    armReset()
  }
  const [hmCatalogs, setHmCatalogs] = useState<Record<string, HarnessModelCatalogEntry>>({})
  const hmCatalogsRef = useRef<Record<string, HarnessModelCatalogEntry>>({})
  const preserveModelOnKindCommitRef = useRef<{ hostId: number; sessId: string; kind: Kind } | null>(null)
  const [dirPickerOpen, setDirPickerOpen] = useState(false)
  const [wtPickerOpen, setWtPickerOpen] = useState(false)
  const [wtMenuOpen, setWtMenuOpen] = useState(false)
  const [wtPopPos, setWtPopPos] = useState<{ left: number; top?: number; bottom?: number; width: number; maxHeight: number } | null>(null)
  const [wtPopRec, setWtPopRec] = useState<{ key: string; data: GitWorktreesResponse } | null>(null)
  const [wtPopLoadingKey, setWtPopLoadingKey] = useState('')
  const [wtPopErrRec, setWtPopErrRec] = useState<{ key: string; err: string } | null>(null)
  const [wtCacheVer, setWtCacheVer] = useState(getWorktreeCacheVersion)
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const browseDirBtn = useRef<HTMLButtonElement>(null)
  const wtPickerBtn = useRef<HTMLButtonElement>(null)
  const wtTriggerRef = useRef<HTMLButtonElement>(null)
  const wtPopRef = useRef<HTMLDivElement>(null)
  const wtBranchInputRef = useRef<HTMLInputElement>(null)
  const wtPopReqSeqRef = useRef(0)
  const customModelInput = useRef<HTMLInputElement>(null)
  const modelReqSeq = useRef(0)
  const prevModelTargetRef = useRef('')
  const mountedRef = useRef(true)
  const wtScope =
    preferHostBrowseApi || !browseSessionId
      ? `host:${browseHostId ?? activeHostId}`
      : `sess:${browseSessionId}`
  const wtTargetKey = `${wtScope}\0${normalizeLaunchDir(dir.trim() || '~/').replace(/\/+/g, '/').replace(/^~\/$/, '~') || '~'}`
  const activeWtPopData = wtPopRec?.key === wtTargetKey ? wtPopRec.data : null
  const activeWtPopErr = wtPopErrRec?.key === wtTargetKey ? wtPopErrRec.err : ''
  const activeWtPopLoading = wtPopLoadingKey === wtTargetKey
  useEffect(() => subscribeWorktreeCache(() => setWtCacheVer(getWorktreeCacheVersion())), [])
  useEffect(() => {
    setWtMenuOpen(false)
    setWtPopRec(null)
    setWtPopErrRec(null)
    setWtPopLoadingKey('')
  }, [wtScope, tab])
  useEffect(() => {
    if (!wtMenuOpen) return
    const checkDir = dir.trim() || '~/'
    const reqKey = wtTargetKey
    const cached = activeHostId > 0 ? peekCachedWorktrees(activeHostId, checkDir, browseSessionId) : null
    if (cached) {
      setWtPopRec({ key: reqKey, data: cached })
      setWtPopErrRec(null)
      setWtPopLoadingKey('')
      return
    }
    if (!canBrowseRemote || activeHostId <= 0 || !isValidAgentDir(checkDir)) {
      setWtPopRec(null)
      setWtPopLoadingKey('')
      setWtPopErrRec(null)
      return
    }
    const seq = ++wtPopReqSeqRef.current
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    setWtPopLoadingKey(reqKey)
    setWtPopErrRec(null)
    void fetchHostWorktrees(browseSessionId, activeHostId, checkDir, ctl ? { signal: ctl.signal } : undefined)
      .then((res) => {
        if (!mountedRef.current || wtPopReqSeqRef.current !== seq) return
        setWtPopRec({ key: reqKey, data: res })
        setWtPopErrRec(null)
      })
      .catch((err) => {
        if (!mountedRef.current || wtPopReqSeqRef.current !== seq) return
        if (err instanceof ApiError && err.code === 'aborted') return
        setWtPopErrRec({ key: reqKey, err: errorText(err) })
      })
      .finally(() => {
        if (mountedRef.current && wtPopReqSeqRef.current === seq) {
          setWtPopLoadingKey((cur) => (cur === reqKey ? '' : cur))
        }
      })
    return () => {
      ctl?.abort()
    }
  }, [wtMenuOpen, canBrowseRemote, browseSessionId, activeHostId, dir, wtTargetKey])
  useEffect(() => {
    if (!isDraftComposer || tab !== 'new' || wtMenuOpen) return
    const checkDir = dir.trim() || '~/'
    if (!canBrowseRemote || activeHostId <= 0 || !isValidAgentDir(checkDir)) return
    if (peekCachedWorktrees(activeHostId, checkDir, browseSessionId)) return
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    const timer = window.setTimeout(() => {
      void fetchHostWorktrees(browseSessionId, activeHostId, checkDir, ctl ? { signal: ctl.signal } : undefined).catch(() => {})
    }, 250)
    return () => {
      window.clearTimeout(timer)
      ctl?.abort()
    }
  }, [mode, parent, tab, wtMenuOpen, canBrowseRemote, browseSessionId, activeHostId, dir])
  useEffect(() => {
    if (!wtMenuOpen) return
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setWtMenuOpen(false)
        wtTriggerRef.current?.focus()
      }
    }
    const onDown = (e: MouseEvent | PointerEvent) => {
      const targetNode = e.target instanceof Node ? e.target : null
      if (targetNode && (wtPopRef.current?.contains(targetNode) || wtTriggerRef.current?.contains(targetNode))) return
      setWtMenuOpen(false)
    }
    window.addEventListener('keydown', onKey, true)
    document.addEventListener('pointerdown', onDown, true)
    document.addEventListener('mousedown', onDown, true)
    return () => {
      window.removeEventListener('keydown', onKey, true)
      document.removeEventListener('pointerdown', onDown, true)
      document.removeEventListener('mousedown', onDown, true)
    }
  }, [wtMenuOpen])
  useEffect(() => {
    if (!isDraftComposer || !wtMenuOpen) {
      setWtPopPos(null)
      return
    }
    const updatePos = () => {
      const trig = wtTriggerRef.current
      if (!trig) return
      const rect = trig.getBoundingClientRect()
      const vw = window.innerWidth
      const vh = window.innerHeight
      const width = Math.min(340, Math.max(240, vw - 24))
      const left = Math.max(12, Math.min(rect.left, vw - width - 12))
      const spaceBelow = vh - rect.bottom - 12
      const spaceAbove = rect.top - 12
      if (spaceBelow >= 220 || spaceBelow >= spaceAbove) {
        setWtPopPos({ left, top: Math.min(vh - 80, rect.bottom + 6), width, maxHeight: Math.max(120, spaceBelow - 6) })
      } else {
        setWtPopPos({ left, bottom: Math.max(12, vh - rect.top + 6), width, maxHeight: Math.max(120, spaceAbove - 6) })
      }
    }
    updatePos()
    const scrollParents: HTMLElement[] = []
    let curEl: HTMLElement | null = wtTriggerRef.current?.parentElement ?? null
    while (curEl) {
      scrollParents.push(curEl)
      curEl = curEl.parentElement
    }
    window.addEventListener('resize', updatePos)
    window.addEventListener('scroll', updatePos)
    for (const sp of scrollParents) sp.addEventListener('scroll', updatePos, { passive: true })
    return () => {
      window.removeEventListener('resize', updatePos)
      window.removeEventListener('scroll', updatePos)
      for (const sp of scrollParents) sp.removeEventListener('scroll', updatePos)
    }
  }, [mode, parent, wtMenuOpen])
  const linkedWtInfo = useMemo(
    () => (activeHostId > 0 ? getCachedWorktreeForDir(activeHostId, dir, browseSessionId) : null),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [activeHostId, dir, browseSessionId, wtCacheVer],
  )
  const cachedWtList = useMemo(
    () => (activeHostId > 0 ? peekCachedWorktrees(activeHostId, dir, browseSessionId) : null),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [activeHostId, dir, browseSessionId, wtCacheVer],
  )
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      preflightWaitSeqRef.current++
      waitingPreflightRef.current = null
    }
  }, [])
  const cancelPreflightWait = () => {
    if (waitingPreflightRef.current !== null) {
      preflightWaitSeqRef.current++
      waitingPreflightRef.current = null
      setWaitingPreflight(false)
    }
  }
  const cancelPendingStart = () => {
    cancelPreflightWait()
    clearLaunchPhaseTimer()
    setLaunchPhase('idle')
    setPreflightBlockedKind((prev) => (prev === null ? prev : null))
  }
  const launchSigFor = (targetSessId: string, checkDir: string, refreshTick: number) =>
    `${targetSessId}\n${checkDir}\n${refreshTick}`
  const applyLaunchInfoResult = (
    sig: string,
    data: AgentLaunchInfoResponse,
    seq: number,
    startAuthGen: number,
    targetHostId: number,
  ) => {
    if (!mountedRef.current || authGen() !== startAuthGen) return
    if (targetHostId > 0) {
      const lastSeq = lastAppliedSeqByHostRef.current[targetHostId] ?? 0
      if (seq < lastSeq) return
      lastAppliedSeqByHostRef.current[targetHostId] = seq
    }
    const pre = data.preflight
    if (pre && !pre.preflight_failed) {
      updateHostCapsRecord(targetHostId, pre.agents, pre.checked_at)
    }
    if (seq === launchInfoSeq.current) {
      launchInfoLoadedRef.current = { sig, data }
      setLaunchInfoRec({ hostId: targetHostId, data })
    }
  }
  const runLaunchInfoFetch = (
    targetSessId: string,
    targetHostId: number,
    checkDir: string,
    refreshTick: number,
    seq: number,
    startAuthGen: number,
  ): Promise<AgentLaunchInfoResponse> => {
    const sig = launchSigFor(targetSessId, checkDir, refreshTick)
    let rawPromise: Promise<AgentLaunchInfoResponse>
    if (launchInfoInFlightRef.current?.sig === sig && launchInfoInFlightRef.current.authGen === startAuthGen) {
      rawPromise = launchInfoInFlightRef.current.promise
    } else {
      const params = new URLSearchParams({ dir: checkDir })
      if (refreshTick > 0) params.set('refresh', '1')
      const fetched = api<AgentLaunchInfoResponse>('GET', `/api/sessions/${targetSessId}/agent-launch-info?${params.toString()}`, undefined, {
        timeoutMs: 4000,
      })
        .then((res) => normalizeLaunchInfoResponse(res))
        .catch(() => normalizeLaunchInfoResponse(null))
        .finally(() => {
          if (launchInfoInFlightRef.current?.promise === fetched) {
            launchInfoInFlightRef.current = null
          }
        })
      launchInfoInFlightRef.current = { sig, authGen: startAuthGen, promise: fetched }
      rawPromise = fetched
    }
    return rawPromise.then((res) => {
      applyLaunchInfoResult(sig, res, seq, startAuthGen, targetHostId)
      return res
    })
  }
  useEffect(() => {
    const seq = ++launchInfoSeq.current
    const checkDir = dir.trim() || '~/'
    setLaunchInfoRec(null)
    launchInfoLoadedRef.current = null
    if (launchInfoTimerRef.current !== null) {
      clearTimeout(launchInfoTimerRef.current)
      launchInfoTimerRef.current = null
    }
    if (!sessId || tab !== 'new') {
      return
    }
    if (!isValidAgentDir(checkDir)) {
      return
    }
    const startAuthGen = authGen()
    const targetHostId = sessHostId
    let alive = true
    const timer = setTimeout(() => {
      launchInfoTimerRef.current = null
      if (!alive) return
      void runLaunchInfoFetch(sessId, targetHostId, checkDir, launchInfoRefreshTick, seq, startAuthGen)
    }, 180)
    launchInfoTimerRef.current = timer
    return () => {
      alive = false
      clearTimeout(timer)
      if (launchInfoTimerRef.current === timer) launchInfoTimerRef.current = null
    }
  }, [sessId, sessHostId, dir, tab, launchInfoRefreshTick])
  const hostLaunchModel = launchInfo?.models?.[kind]
  const hostConfigModelRaw = (hostLaunchModel?.model ?? '').trim()
  const hostConfigEffortRaw = (hostLaunchModel?.effort ?? '').trim()
  const preflightDirWarn = (() => {
    const shortD = formatShortDir(dir.trim() || '~/')
    const pre = launchInfo?.preflight
    const dirErr = pre && !pre.preflight_failed && !pre.dir_ok ? pre.dir_error : null
    if (!dirErr) return ''
    if (dirErr === 'not_found') return t('newAgent.preflightDirNotFound', { dir: shortD })
    if (dirErr === 'not_dir') return t('newAgent.preflightDirNotDir', { dir: shortD })
    if (dirErr === 'not_accessible') return t('newAgent.preflightDirNotAccessible', { dir: shortD })
    if (dirErr === 'bad_format') return t('worktree.err.badFolder')
    return ''
  })()
  const preflightBackendWarn = (() => {
    if (createKind || isAgyAcpLaunch) return ''
    const pre = launchInfo?.preflight
    if (!pre || pre.preflight_failed || pre.backend_ok) return ''
    if (pre.backend_error === 'no_mux') return t('newAgent.preflightNoMux')
    if (pre.backend_error === 'tmux_unavailable') return t('newAgent.preflightTmuxUnavailable')
    return t('newAgent.preflightHerdrUnavailable')
  })()
  // Validate the selected kind against the merged effective agent states (which
  // already apply fresh-probe / live-preflight precedence and treat expired >5m
  // cache as unknown) so a missing kind can never be submitted during a forced
  // preflight refresh right after Recheck.
  // (Never the folder's own answer directly: it can be older than that.)
  const preflightKindMissing =
    effectiveHostAgents?.[kind] === 'missing' || effectiveHostAgents?.[kind] === 'broken'
  const preflightBlocksSubmit =
    tab === 'new' && (!!preflightDirWarn || !!preflightBackendWarn || preflightKindMissing)
  const updateHmCatalog = (key: string, patch: Partial<HarnessModelCatalogEntry>) => {
    const prev = hmCatalogsRef.current[key] ?? {
      models: [],
      source: 'none' as const,
      canRefresh: false,
      loading: false,
      refreshing: false,
      failed: false,
      notice: '',
    }
    const next = { ...prev, ...patch }
    hmCatalogsRef.current = { ...hmCatalogsRef.current, [key]: next }
    setHmCatalogs(hmCatalogsRef.current)
  }
  useEffect(() => {
    const seq = ++modelReqSeq.current
    const targetKey = `${sessId}|${sessHostId}|${kind}`
    const pendingCommit = preserveModelOnKindCommitRef.current
    const preserveCommit =
      pendingCommit !== null &&
      pendingCommit.kind === kind &&
      (pendingCommit.hostId > 0 && sessHostId > 0 ? pendingCommit.hostId === sessHostId : pendingCommit.sessId === sessId)
    if (pendingCommit !== null) preserveModelOnKindCommitRef.current = null
    if (prevModelTargetRef.current !== targetKey) {
      const [prevSess, prevHost, prevKind] = prevModelTargetRef.current.split('|')
      const loadedOnly = !prevSess && !!sessId && prevKind === kind && (!(Number(prevHost) > 0) || Number(prevHost) === sessHostId)
      prevModelTargetRef.current = targetKey
      // (A model/effort chosen while the session list was loading stays, or committed atomically via Two-Level Picker.)
      if (!loadedOnly && !preserveCommit) {
        setModelChoice('')
        setCustomModel('')
        setEffortChoice('')
      }
    }
    const fallbackCommitKey =
      preserveCommit && pendingCommit ? `${pendingCommit.sessId}|${pendingCommit.hostId}|${kind}` : ''
    const preseeded =
      hmCatalogsRef.current[targetKey] ?? (fallbackCommitKey ? hmCatalogsRef.current[fallbackCommitKey] : undefined)
    if (preserveCommit && preseeded && !hmCatalogsRef.current[targetKey]) {
      updateHmCatalog(targetKey, preseeded)
    }
    if (preserveCommit && preseeded && preseeded.models.length > 0) {
      setCachedModels(preseeded.models)
      setModelSource(preseeded.source)
      setCanRefreshModels(preseeded.canRefresh)
      setModelLoadFailed(preseeded.failed)
      setFetchingModels(false)
      setRefreshingModels(preseeded.refreshing)
      setRefreshNotice(preseeded.notice)
    } else {
      setCachedModels([])
      setModelSource('none')
      setCanRefreshModels(false)
      setModelLoadFailed(false)
      setFetchingModels(false)
      setRefreshingModels(false)
      setRefreshNotice('')
    }
    if (!sessId || noneInstalled || !agentSupportsStartupModel(kind)) {
      return
    }
    let alive = true
    const reqKind = kind
    const startAuthGen = authGen()
    const flightKey = agentModelFlightKey(sessHostId, sessId, reqKind)
    const isStillMounted = () => mountedRef.current && authGen() === startAuthGen
    const isCurrent = () => alive && isStillMounted() && seq === modelReqSeq.current

    const applyRefreshResult = (rr: AgentModelsResponse, preserveExistingOnFail = false) => {
      if (!isStillMounted()) return
      const nextList = Array.isArray(rr.models) ? rr.models : []
      if (rr.refreshed === false) {
        const noticeText = t(modelRefreshErrorKey(reqKind, rr.refresh_error))
        if (!preserveExistingOnFail) {
          const nextSrc = rr.source ?? (nextList.length > 0 ? 'detected' : 'none')
          updateHmCatalog(targetKey, { models: nextList, source: nextSrc, canRefresh: !!rr.can_refresh || true, failed: false, notice: noticeText })
          if (isCurrent()) {
            setCachedModels(nextList)
            setModelSource(nextSrc)
          }
        } else {
          updateHmCatalog(targetKey, { canRefresh: !!rr.can_refresh || true, failed: false, notice: noticeText })
        }
        if (isCurrent()) {
          setCanRefreshModels(!!rr.can_refresh || true)
          setModelLoadFailed(false)
          setRefreshNotice(noticeText)
        }
        return
      }
      const nextSrc = rr.source ?? (nextList.length > 0 ? 'detected' : 'none')
      if (!preserveExistingOnFail || nextList.length > 0) {
        updateHmCatalog(targetKey, { models: nextList, source: nextSrc, canRefresh: !!rr.can_refresh, failed: false, notice: '' })
        if (isCurrent()) {
          setCachedModels(nextList)
          setModelSource(nextSrc)
        }
      } else {
        updateHmCatalog(targetKey, { canRefresh: !!rr.can_refresh, failed: false, notice: '' })
      }
      if (isCurrent()) {
        setCanRefreshModels(!!rr.can_refresh)
        setModelLoadFailed(false)
      }
    }

    const attachRefresh = (
      p: Promise<AgentModelsResponse>,
      opts?: { restoreCacheOnError?: boolean; background?: boolean },
    ) => {
      const background = !!opts?.background
      if (!background) setFetchingModels(true)
      setRefreshingModels(true)
      setRefreshNotice('')
      updateHmCatalog(targetKey, { loading: !background, refreshing: true, notice: '' })
      void p
        .then((rr) => applyRefreshResult(rr, background))
        .catch((err) => {
          if (!isStillMounted()) return
          const code = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted') ? 'timeout' : undefined
          const noticeText = t(modelRefreshErrorKey(reqKind, code))
          updateHmCatalog(targetKey, { notice: noticeText })
          if (isCurrent()) setRefreshNotice(noticeText)
          if (opts?.restoreCacheOnError) {
            void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}`)
              .then((r) => {
                if (!isStillMounted()) return
                const list = Array.isArray(r.models) ? r.models : []
                const nextSrc = r.source ?? (list.length > 0 ? 'detected' : 'none')
                updateHmCatalog(targetKey, { models: list, source: nextSrc, canRefresh: !!r.can_refresh })
                if (isCurrent()) {
                  setCachedModels(list)
                  setModelSource(nextSrc)
                  setCanRefreshModels(!!r.can_refresh)
                }
              })
              .catch(() => {})
          }
        })
        .finally(() => {
          if (isStillMounted()) {
            updateHmCatalog(targetKey, { loading: false, refreshing: false })
          }
          if (!isCurrent()) return
          setFetchingModels(false)
          setRefreshingModels(false)
        })
    }

    const existingFlight = agentModelFlights.get(flightKey)
    if (existingFlight) {
      setCanRefreshModels(true)
      // Read existing cache immediately so a background refresh never causes a blank flicker.
      void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}`)
        .then((r) => {
          if (!isStillMounted()) return
          const list = Array.isArray(r.models) ? r.models : []
          if (list.length > 0) {
            const nextSrc = r.source ?? 'detected'
            updateHmCatalog(targetKey, { models: list, source: nextSrc, loading: false })
            if (isCurrent()) {
              setCachedModels(list)
              setModelSource(nextSrc)
              setFetchingModels(false)
            }
          }
        })
        .catch(() => {})
      attachRefresh(existingFlight, { restoreCacheOnError: true, background: false })
      return () => {
        alive = false
      }
    }

    if (!(preserveCommit && preseeded && preseeded.models.length > 0)) {
      setFetchingModels(true)
      updateHmCatalog(targetKey, { loading: true, failed: false, notice: '' })
    }
    void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}`)
      .then((r) => {
        if (!isStillMounted()) return
        const list = Array.isArray(r.models) ? r.models : []
        const src: ModelListSource = r.source ?? (list.length > 0 ? 'detected' : 'none')
        const canRef = !!r.can_refresh
        if (!isCurrent()) {
          updateHmCatalog(targetKey, { models: list, source: src, canRefresh: canRef, failed: false, loading: false, refreshing: false, notice: '' })
          return
        }
        setCachedModels(list)
        setModelSource(src)
        setCanRefreshModels(canRef)
        setModelLoadFailed(false)
        updateHmCatalog(targetKey, { models: list, source: src, canRefresh: canRef, failed: false, notice: '' })
        const needInitial = shouldAutoFetchAgentModels(reqKind) && canRef && (src === 'none' || src === 'fallback')
        const needStale =
          shouldAutoFetchAgentModels(reqKind) &&
          canRef &&
          src === 'detected' &&
          isAgentModelCacheStale(r) &&
          !wasModelAutoRefreshed(flightKey)
        if (needInitial || needStale) {
          const runBackground = list.length > 0
          if (runBackground) setFetchingModels(false)
          if (needStale) markModelAutoRefreshed(flightKey)
          const p = agentModelFlights.run(flightKey, () =>
            api<AgentModelsResponse>(
              'GET',
              `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(reqKind)}&refresh=1`,
            ),
          )
          attachRefresh(p, { background: runBackground })
        } else {
          setFetchingModels(false)
          updateHmCatalog(targetKey, { loading: false })
        }
      })
      .catch((err) => {
        if (!isStillMounted()) return
        const isTimeout = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted')
        const isBusy = err instanceof ApiError && err.code === 'ssh_channels_busy'
        const noticeText = t(isTimeout ? 'newAgent.modelLoadTimeout' : isBusy ? 'newAgent.modelRefreshBusy' : 'newAgent.modelLoadFailed')
        updateHmCatalog(targetKey, { models: [], source: 'none', canRefresh: false, failed: true, loading: false, refreshing: false, notice: noticeText })
        if (!isCurrent()) return
        setCachedModels([])
        setModelSource('none')
        setCanRefreshModels(false)
        setModelLoadFailed(true)
        setFetchingModels(false)
        setRefreshNotice(noticeText)
      })
    return () => {
      alive = false
    }
  }, [sessId, sessHostId, kind, noneInstalled, modelRetryTick])
  const effortState = resolveEffortState({
    kind,
    modelChoice,
    isCustom: modelChoice === CUSTOM_MODEL,
    cachedModels,
    hostModelRaw: hostConfigModelRaw,
    hostEffortRaw: hostConfigEffortRaw,
    hostLaunchInfo: hostLaunchModel,
    customModelRaw: customModel,
  })
  const effortChoiceInvalid =
    effortChoice !== '' &&
    (!effortState.visible ||
      effortState.disabled ||
      (effortState.efforts.length > 0 && !effortState.efforts.some((e) => e.level === effortChoice)))
  useEffect(() => {
    if (effortChoice === '' || fetchingModels || !hostsLoaded) return
    if (modelChoice !== '' && modelChoice !== CUSTOM_MODEL && cachedModels.length === 0 && !modelLoadFailed) return
    if (effortChoiceInvalid) {
      setEffortChoice('')
    }
  }, [effortChoice, effortChoiceInvalid, fetchingModels, hostsLoaded, modelChoice, cachedModels.length, modelLoadFailed])
  const [placement, setPlacement] = useState<Placement>(lastPlacement)
  // In a git worktree of its own: Herdr sessions support native worktree.create
  // for all 4 agent kinds (with optional custom branch), while tmux supports
  // Claude Code (-w) and Codex (--worktree).
  const [worktree, setWorktree] = useState<boolean>(() => initialDraft?.worktree ?? false)
  const [worktreeBranch, setWorktreeBranch] = useState<string>(() => initialDraft?.worktreeBranch ?? '')
  const [permissionMode, setPermissionMode] = useState<DraftPermissionMode>(() => initialDraft?.permissionMode ?? 'default')
  const [permissionResetNotice, setPermissionResetNotice] = useState(false)
  const [agyMode, setAgyMode] = useState<AgyStartupMode>(() =>
    initialDraft?.kind === 'agy' && initialDraft.permissionMode && initialDraft.permissionMode !== 'default'
      ? (initialDraft.permissionMode as AgyStartupMode)
      : '',
  )
  const acpAvailability = useMemo(
    () => resolveAgyAcpAvailability({ launchInfo, host: isAgyAcpLaunch ? acpHost : currentHost }),
    [launchInfo, isAgyAcpLaunch, acpHost, currentHost],
  )
  const [label, setLabel] = useState<string>(() => initialDraft?.label ?? '')
  const [first, setFirst] = useState<string>(() => initialDraft?.first ?? initialFirst ?? '')
  const firstRef = useRef(first)
  firstRef.current = first
  const draftInputRef = useRef<HTMLTextAreaElement>(null)
  const attachFileRef = useRef<HTMLInputElement>(null)
  const [moreOpen, setMoreOpen] = useState(false)
  const [dialogFirstFocused, setDialogFirstFocused] = useState(false)
  const [viewingPic, setViewingPic] = useState<string | null>(null)
  const [isFileDropping, setIsFileDropping] = useState(false)
  const dragDepthRef = useRef(0)
  const [creatingDir, setCreatingDir] = useState(false)
  const [expandedGuides, setExpandedGuides] = useState<Record<string, boolean>>({})
  const [historyHostScope, setHistoryHostScope] = useState<'current' | 'all'>(() => initialDraft?.historyHostScope ?? 'current')
  const [activeIntentId, setActiveIntentId] = useState<string>(() => initialDraft?.activeIntentId ?? '')
  const [pendingReqKey, setPendingReqKey] = useState<string>(() => initialDraft?.pendingReqKey ?? '')
  const [pendingReqSig, setPendingReqSig] = useState<string>(() => initialDraft?.pendingReqSig ?? '')
  const [launchRecovery, setLaunchRecovery] = useState<LaunchIntentRecoveryUi | null>(() => initialDraft?.launchRecovery ?? null)
  const [intentLockMsg, setIntentLockMsg] = useState<string>(() =>
    initialDraft?.launchRecovery?.showReconcilingBanner && initialDraft.launchRecovery.bannerKey
      ? t(initialDraft.launchRecovery.bannerKey)
      : '',
  )
  const [intentLockResend, setIntentLockResend] = useState<boolean>(() =>
    Boolean(initialDraft?.launchRecovery ? initialDraft.launchRecovery.lockResend : initialDraft?.activeIntentId?.trim()),
  )

  // Mandatory High-Risk Auto-Approve Reset Guard:
  // Any change to Host, Directory, Worktree, or Agent CLI tool automatically
  // resets high-risk auto-approve permission modes back to safe default.
  // Seeded from initialDraft when remounting a draft tab so any host/dir/kind
  // fallback across remount immediately clears stale high-risk permissions.
  const prevPermCtxRef = useRef({
    hostId: initialDraft?.hostId ?? activeHostId,
    dir: initialDraft?.dir ?? dir,
    worktree: initialDraft?.worktree ?? worktree,
    kind: initialDraft?.kind ?? kind,
  })
  useEffect(() => {
    const prev = prevPermCtxRef.current
    const res = resetHighRiskPermissionOnContextChange(
      { ...prev, permissionMode },
      { hostId: activeHostId, dir, worktree, kind },
    )
    prevPermCtxRef.current = { hostId: activeHostId, dir, worktree, kind }
    if (res.permissionMode !== permissionMode) {
      setPermissionMode(res.permissionMode)
      if (res.permissionMode === 'default') {
        setAgyMode('')
      } else if (kind === 'agy') {
        setAgyMode(res.permissionMode as AgyStartupMode)
      }
      if (res.didResetHighRisk) {
        setPermissionResetNotice(true)
      }
    } else if (kind !== 'agy' && agyMode !== '') {
      setAgyMode('')
    }
  }, [activeHostId, dir, worktree, kind, permissionMode, agyMode])

  // On remount of a draft tab that has an unresolved pending launch intent,
  // reconcile its status via GET /api/launch-intents/{id} to restore lock_resend
  // and reconciliation banners accurately across draft tab switches.
  useEffect(() => {
    const intentIdToCheck = initialDraft?.activeIntentId?.trim()
    if (!intentIdToCheck) return
    let alive = true
    const startAuthGen = authGen()
    void api<LaunchIntentStatusResponse>('GET', `/api/launch-intents/${encodeURIComponent(intentIdToCheck)}`, undefined, {
      timeoutMs: 8000,
    })
      .then((intentSnap) => {
        if (!alive || !mountedRef.current || authGen() !== startAuthGen) return
        const recUi = resolveLaunchIntentRecoveryUi(intentSnap)
        const pendingFirst = first
        if (intentSnap.status === 'succeeded') {
          setFirst('')
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
          setIntentLockMsg('')
          setIntentLockResend(false)
          if (intentSnap.session_id) {
            const targetSess =
              allSessionsRef.current.find((s) => s.id === intentSnap.session_id) ??
              (agyTransport === 'acp' && activeHostId > 0
                ? ({
                    id: intentSnap.session_id,
                    host_id: activeHostId,
                    host_name: currentHost?.name || `#${activeHostId}`,
                    state: 'running',
                    created_at: Math.floor(Date.now() / 1000),
                    viewers: 0,
                    cols: 0,
                    rows: 0,
                    title: label.trim() || 'Antigravity',
                    persistence: 'acp',
                    mux_session: 'acp',
                    observed: true,
                  } as SessionInfo)
                : undefined)
            if (targetSess) {
              const targetPane = intentSnap.pane_id ?? (targetSess.persistence === 'acp' ? 'acp' : '')
              if (pendingFirst.trim() && (targetSess.persistence === 'acp' || agyTransport === 'acp')) {
                onDone(targetSess, targetPane, pendingFirst, parent, {
                  kind,
                  label: label.trim() || undefined,
                  dir: dir.trim() || undefined,
                  initialPromptSent: true,
                  autoSendFirst: true,
                })
                return
              }
              onOpen(targetSess, targetPane)
              return
            }
          }
          if (mode === 'tab') onClose()
          return
        }
        setLaunchRecovery(recUi)
        if (recUi.showReconcilingBanner && recUi.bannerKey) {
          setIntentLockMsg(t(recUi.bannerKey))
          setIntentLockResend(recUi.lockResend)
        } else {
          setIntentLockMsg('')
          setIntentLockResend(false)
          if (intentSnap.status === 'failed_retryable' && recUi.canAutoRetry) {
            setActiveIntentId('')
            setPendingReqKey('')
            setPendingReqSig('')
            setLaunchRecovery(null)
          }
        }
      })
      .catch((err) => {
        if (!alive || !mountedRef.current || authGen() !== startAuthGen) return
        if (err instanceof ApiError && err.status === 404) {
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
          setIntentLockMsg('')
          setIntentLockResend(false)
        }
        // Keep existing persisted launchRecovery UI on transient network error.
      })
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Historical conversations browser state (paginated, filterable, full-text body search, preview).
  const [searchQ, setSearchQ] = useState(() => (parent ? '' : initialResumeQuery ?? ''))
  const [kindFilters, setKindFilters] = useState<Kind[]>([])
  const [projectFilter, setProjectFilter] = useState('')
  const [timePreset, setTimePreset] = useState<HistoryTimePreset>('all')
  const [customFrom, setCustomFrom] = useState('')
  const [customTo, setCustomTo] = useState('')
  const [pool, setPool] = useState<OldSession[] | null>(null)
  const [poolSyncedSig, setPoolSyncedSig] = useState('')
  const [poolSyncedSid, setPoolSyncedSid] = useState('')
  const [listNext, setListNext] = useState('')
  const [listMore, setListMore] = useState(false)
  const [listChecked, setListChecked] = useState(0)
  const [listOldest, setListOldest] = useState(0)
  const [autoCount, setAutoCount] = useState(0)
  const [projects, setProjects] = useState<HistoryProjectOption[]>([])
  const [poolWarnings, setPoolWarnings] = useState<{ kind: string; code: string }[]>([])
  const [bodyWarnings, setBodyWarnings] = useState<{ kind: string; code: string }[]>([])
  const [poolError, setPoolError] = useState<{ kind: 'no_python3' | 'failed'; text: string } | null>(null)
  const [poolRetryTick, setPoolRetryTick] = useState(0)
  const lastRetryTickRef = useRef(0)
  const [poolBusy, setPoolBusy] = useState(false)
  const [loadingMore, setLoadingMore] = useState(false)

  // Automated script conversations (auto=1, lazy-loaded when expanded).
  const [autoExpanded, setAutoExpanded] = useState(false)
  const [autoItems, setAutoItems] = useState<OldSession[]>([])
  const [autoNext, setAutoNext] = useState('')
  const [autoMore, setAutoMore] = useState(false)
  const [autoBusy, setAutoBusy] = useState(false)

  // Explicit full-text body search (only runs on button click or Enter in search input).
  const [bodySearchSig, setBodySearchSig] = useState('')
  const [bodyStatus, setBodyStatus] = useState<'idle' | 'running' | 'done' | 'stopped' | 'error'>('idle')
  const [bodySkippedLong, setBodySkippedLong] = useState(false)
  const [bodyHits, setBodyHits] = useState<HistoryBodyHit[]>([])
  const [bodyNext, setBodyNext] = useState('')
  const [bodyMore, setBodyMore] = useState(false)
  const [bodyChecked, setBodyChecked] = useState(0)
  const [bodyOldest, setBodyOldest] = useState(0)
  const [bodyBusy, setBodyBusy] = useState(false)
  const [bodyError, setBodyError] = useState('')

  // Selection (by stable `kind:id` key), inline maybe-running confirm, & conversation preview.
  const [pickedKey, setPickedKey] = useState<string | null>(null)
  const [pickedHitLoc, setPickedHitLoc] = useState('')
  const [histCtxMenu, setHistCtxMenu] = useState<{
    item: OldSession & { snippet?: string; hit_loc?: string }
    anchor: DOMRect
    el: HTMLElement | null
  } | null>(null)
  const [maybeConfirmKey, setMaybeConfirmKey] = useState<string | null>(null)
  const [preview, setPreview] = useState<HistoryPreviewData | null>(null)
  const [previewBusy, setPreviewBusy] = useState(false)
  const [previewErr, setPreviewErr] = useState(false)
  const [dirCopied, setDirCopied] = useState(false)
  const [fork, setFork] = useState(false)
  const [historyView, setHistoryView] = useState<'list' | 'preview'>('list')
  const [isNarrow, setIsNarrow] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 900px)').matches
      : false,
  )
  const [isPhone, setIsPhone] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(max-width: 520px)').matches
      : false,
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mqNarrow = window.matchMedia('(max-width: 900px)')
    const mqPhone = window.matchMedia('(max-width: 520px)')
    const onChange = () => {
      setIsNarrow(mqNarrow.matches)
      setIsPhone(mqPhone.matches)
      if (!mqNarrow.matches) setHistoryView('list')
    }
    onChange()
    mqNarrow.addEventListener('change', onChange)
    mqPhone.addEventListener('change', onChange)
    return () => {
      mqNarrow.removeEventListener('change', onChange)
      mqPhone.removeEventListener('change', onChange)
    }
  }, [])

  // Unified epoch counter for switching host/session/filters/tab, plus independent
  // request sequence counters so retrying the list never discards an in-flight body search.
  const historyGenRef = useRef(0)
  const listReqSeqRef = useRef(0)
  const bodyReqSeqRef = useRef(0)
  const previewGenRef = useRef(0)
  const listAbortRef = useRef<AbortController | null>(null)
  const moreAbortRef = useRef<AbortController | null>(null)
  const autoAbortRef = useRef<AbortController | null>(null)
  const bodyAbortRef = useRef<AbortController | null>(null)
  const bodyActiveSessRef = useRef('')
  const previewAbortRef = useRef<AbortController | null>(null)
  const previewCacheRef = useRef<Map<string, HistoryPreviewData>>(new Map())
  const flushListTimerRef = useRef<(() => void) | null>(null)
  const searchInput = useRef<HTMLInputElement>(null)
  const listScrollRef = useRef<HTMLDivElement>(null)
  const savedListScrollTopRef = useRef(0)
  const rowRefs = useRef<Map<string, HTMLButtonElement>>(new Map())
  const forkMsgRef = useRef<HTMLTextAreaElement>(null)
  const kindRefs = useRef<(HTMLButtonElement | null)[]>([])

  const toast = useToast()
  const { composerEnter } = usePrefs()
  const isCoarsePointer = isCoarse()
  const isMacPlatform = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
  const insertIntoFirst = useCallback((inserted: string) => {
    cancelPendingStart()
    const el = draftInputRef.current
    const cur = firstRef.current
    const focused = Boolean(el && document.activeElement === el)
    const start = focused && el ? el.selectionStart : cur.length
    const end = focused && el ? el.selectionEnd : start
    const next = cur.slice(0, start) + inserted + cur.slice(end)
    firstRef.current = next
    setFirst(next)
    requestAnimationFrame(() => {
      const f = draftInputRef.current
      if (!f) return
      const at = document.activeElement
      if (at && at !== document.body && !f.closest('.new-agent')?.contains(at)) return
      f.focus()
      const caret = start + inserted.length
      f.setSelectionRange(caret, caret)
    })
  }, [])
  const draftUploadTarget = useMemo(
    () => resolveDraftUploadTarget({ sess, activeHostId, hostVersion: currentHost?.version }),
    [sess, activeHostId, currentHost?.version],
  )
  const draftUploads = useDraftUploads({
    target: draftUploadTarget,
    kind,
    agyTransport,
    onAttached: insertIntoFirst,
    onToast: toast,
  })
  const hasActiveUploadsRef = useRef(false)
  hasActiveUploadsRef.current = draftUploads.hasInFlight
  const retryDraftUpload = useCallback(
    (id: number) => {
      cancelPendingStart()
      draftUploads.retry(id)
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [draftUploads.retry],
  )
  const dictationDraftKeyRef = useRef('')
  if (!dictationDraftKeyRef.current) {
    dictationDraftKeyRef.current = 'new-agent:' + localRandomUUID()
  }
  const dictation = useDictation({
    target: 'chat',
    enabled: tab === 'new' && !noneInstalled,
    shortcutsEnabled: tab === 'new' && !noneInstalled && !dirPickerOpen && !wtPickerOpen && !wtMenuOpen && !hmPickerOpen && !agyRunModePopOpen && !confirmDiscard && !inlineInstallHost && !viewingPic,
    userId: storageUser(),
    draftKey: dictationDraftKeyRef.current,
    draft: first,
    readLiveDraft: () => firstRef.current,
    setDraft: (next) => {
      cancelPendingStart()
      firstRef.current = next
      setFirst(next)
    },
    fieldRef: draftInputRef,
    onToast: toast,
  })
  const dictationBusyRef = useRef(false)
  dictationBusyRef.current = dictation.busy
  const micDictation = {
    ...dictation,
    toggle: () => {
      cancelPendingStart()
      dictation.toggle()
    },
  }
  useEffect(() => {
    if (dictation.busy || dictation.state.phase === 'notice') cancelPendingStart()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dictation.busy, dictation.state.phase])
  useEffect(() => {
    setViewingPic(null)
  }, [activeHostId])
  const firstPlaceholderText = t(kind === 'devin' && tab === 'new' ? 'newAgent.firstPlaceholderDevin' : 'newAgent.firstHint')
  const firstInputVisible = tab === 'new' && !noneInstalled && (isDraftComposer || moreOpen || Boolean(parent))
  useComposerFit(draftInputRef, first, firstPlaceholderText, firstInputVisible)

  // Keep draft snapshot synced upward in tab mode so switching away to copy
  // logs and switching back preserves every field, in-flight uploads, and any
  // pending launch intent with zero remote overhead.
  useEffect(() => {
    if (mode !== 'tab' || !onDraftChange) return
    const pendingShell = selectedDiscoveredShell ?? (isDiscoveredShellChoice(sid) ? savedDiscoveredTarget : null)
    const draftSavedHostId =
      agyTransport === 'acp' && !parent && !inSession && acpHostId > 0
        ? acpHostId
        : activeHostId > 0
          ? activeHostId
          : undefined
    onDraftChange({
      tabMode: tab,
      hostId: draftSavedHostId,
      sessionId: sid || undefined,
      newSessionName: newSessionName || undefined,
      userPickedSession: terminalUserPicked || undefined,
      discoveredShellTarget: pendingShell
        ? {
            host_id: pendingShell.host_id,
            host_name: pendingShell.host_name,
            mux_kind: pendingShell.mux_kind,
            session_name: pendingShell.session_name,
            ...(pendingShell.session_id ? { session_id: pendingShell.session_id } : {}),
            ...(pendingShell.socket_path ? { socket_path: pendingShell.socket_path } : {}),
          }
        : null,
      inSessionTargetIds: inSessionTargetIds.length > 0 ? inSessionTargetIds : undefined,
      createdSessions: createdSessions.length > 0 ? createdSessions : undefined,
      dir,
      defaultDir,
      kind,
      modelChoice,
      customModel,
      effortChoice,
      permissionMode,
      worktree,
      worktreeBranch,
      agyTransport,
      agySandbox,
      agyAcpSandbox,
      label,
      first,
      uploadingCount: draftUploads.inFlightCount || undefined,
      historyHostScope,
      activeIntentId: activeIntentId || undefined,
      pendingReqKey: pendingReqKey || undefined,
      pendingReqSig: pendingReqSig || undefined,
      launchRecovery,
    })
  }, [
    mode,
    onDraftChange,
    tab,
    activeHostId,
    acpHostId,
    parent,
    inSession,
    sid,
    newSessionName,
    terminalUserPicked,
    selectedDiscoveredShell,
    savedDiscoveredTarget,
    inSessionTargetIds,
    createdSessions,
    dir,
    defaultDir,
    kind,
    modelChoice,
    customModel,
    effortChoice,
    permissionMode,
    worktree,
    worktreeBranch,
    agyTransport,
    agySandbox,
    agyAcpSandbox,
    label,
    first,
    draftUploads.inFlightCount,
    historyHostScope,
    activeIntentId,
    pendingReqKey,
    pendingReqSig,
    launchRecovery,
  ])
  const [busy, setBusy] = useState(false)
  const [checkingUncertain, setCheckingUncertain] = useState(false)
  useEffect(() => {
    if (!busy && !waitingPreflight && !checkingUncertain) {
      clearLaunchPhaseTimer()
      setLaunchPhase('idle')
    }
  }, [busy, waitingPreflight, checkingUncertain])
  const [uncertainRec, setUncertainRec] = useState<UncertainNewAgentRef | null>(null)
  const [dupConfirmRec, setDupConfirmRec] = useState<UncertainNewAgentRef | null>(null)
  const [error, setError] = useState('')
  const errRef = useRef<HTMLParagraphElement>(null)
  useEffect(() => {
    if (error) errRef.current?.scrollIntoView({ block: 'center' })
  }, [error])
  useEffect(() => {
    setDupConfirmRec(null)
    setUncertainRec(null)
  }, [sessId, dir, kind, tab])

  const keyFor = useState(() => ({
    sig: initialDraft?.pendingReqSig ?? '',
    key: initialDraft?.pendingReqKey ?? '',
  }))[0]
  const keyOf = (sig: string) => {
    if (keyFor.sig !== sig) {
      keyFor.sig = sig
      keyFor.key = localRandomUUID()
    }
    return keyFor.key
  }

  const running = useMemo(
    () => collectRunningAgentSessions(sessions, sess?.host_id),
    [sessions, sess?.host_id],
  )
  const runningOpenCodeDirs = useMemo(
    () => collectRunningOpenCodeDirs(sessions, sess?.host_id),
    [sessions, sess?.host_id],
  )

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

  const timeBounds = useMemo(
    () => computeHistoryTimeBounds(timePreset, customFrom, customTo),
    [timePreset, customFrom, customTo],
  )
  const historyFilterSig = useMemo(
    () =>
      JSON.stringify([
        sessId,
        searchQ.trim(),
        [...kindFilters].sort(),
        projectFilter,
        timePreset,
        timePreset === 'custom' ? customFrom : '',
        timePreset === 'custom' ? customTo : '',
      ]),
    [sessId, searchQ, kindFilters, projectFilter, timePreset, customFrom, customTo],
  )

  const buildHistoryParams = (opts?: { cursor?: string; auto?: boolean }) => {
    const params = new URLSearchParams()
    const q = searchQ.trim()
    if (q) params.set('q', q)
    for (const k of kindFilters) params.append('kind', k)
    if (projectFilter) params.set('project', projectFilter)
    if (timeBounds.since > 0) params.set('since', String(timeBounds.since))
    if (timeBounds.until > 0) params.set('until', String(timeBounds.until))
    if (opts?.auto) params.set('auto', '1')
    if (opts?.cursor) params.set('cursor', opts.cursor)
    return params
  }

  const cancelBodySearch = (notifyHost = true, markStopped = false) => {
    if (bodyAbortRef.current) {
      bodyAbortRef.current.abort()
      bodyAbortRef.current = null
    }
    const activeSid = bodyActiveSessRef.current
    bodyActiveSessRef.current = ''
    if (mountedRef.current) {
      setBodyBusy(false)
      if (markStopped) {
        setBodyStatus('stopped')
      }
    }
    if (notifyHost && activeSid) {
      void api('POST', `/api/sessions/${activeSid}/agent-sessions/search/cancel`).catch(() => {})
    }
  }

  // Single unified epoch invalidator for switching host/session/filters/tab or unmounting:
  // aborts ALL in-flight history requests (list, load-more, auto, body, preview) at once
  // and clears transient busy flags so stale responses can never land or wedge pagination.
  const invalidateHistoryEpoch = (notifyHost = true) => {
    historyGenRef.current++
    listReqSeqRef.current++
    bodyReqSeqRef.current++
    previewGenRef.current++
    listAbortRef.current?.abort()
    listAbortRef.current = null
    moreAbortRef.current?.abort()
    moreAbortRef.current = null
    autoAbortRef.current?.abort()
    autoAbortRef.current = null
    previewAbortRef.current?.abort()
    previewAbortRef.current = null
    cancelBodySearch(notifyHost, false)
    if (mountedRef.current) {
      setPoolBusy(false)
      setLoadingMore(false)
      setAutoBusy(false)
      setPreviewBusy(false)
    }
  }

  // Stop any in-flight host requests when filters or session change.
  useEffect(() => {
    invalidateHistoryEpoch(true)
    setListNext('')
    setListMore(false)
    setListChecked(0)
    setListOldest(0)
    setBodyHits([])
    setBodyNext('')
    setBodyMore(false)
    setBodyChecked(0)
    setBodyOldest(0)
    setBodyError('')
    setBodyWarnings([])
    setBodySkippedLong(false)
    setBodyStatus('idle')
    setBodySearchSig('')
    setAutoExpanded(false)
    setAutoItems([])
    setAutoNext('')
    setAutoMore(false)
    setMaybeConfirmKey(null)
  }, [historyFilterSig])

  useEffect(() => {
    if (tab !== 'resume') {
      invalidateHistoryEpoch(true)
      setMaybeConfirmKey(null)
    }
  }, [tab])

  useEffect(() => {
    return () => {
      invalidateHistoryEpoch(true)
    }
  }, [])

  // Load paginated historical sessions whenever the History tab is open or filters change.
  // Never clears previous `pool` while loading so typing never flashes "no match".
  // Uses its own listReqSeqRef so retrying a failed list never cancels or discards an in-flight body search.
  useEffect(() => {
    if (tab !== 'resume' || !sessId) return
    const gen = historyGenRef.current
    const listSeq = ++listReqSeqRef.current
    const reqSid = sessId
    const reqSig = historyFilterSig
    moreAbortRef.current?.abort()
    moreAbortRef.current = null
    setLoadingMore(false)
    // Busy from here, not from the delayed request: "load earlier" pressed in between
    // would fetch a page that the new list then overwrites.
    setPoolBusy(true)
    let started = false
    const runFetch = async () => {
      if (started || gen !== historyGenRef.current || listSeq !== listReqSeqRef.current) return
      started = true
      listAbortRef.current?.abort()
      const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
      listAbortRef.current = ctl
      setPoolError(null)
      setError('')
      try {
        const qs = buildHistoryParams().toString()
        const r = await api<HistoryListResponse>(
          'GET',
          `/api/sessions/${reqSid}/agent-sessions${qs ? '?' + qs : ''}`,
          undefined,
          ctl ? { signal: ctl.signal } : {},
        )
        if (gen !== historyGenRef.current || listSeq !== listReqSeqRef.current) return
        setPool(r.sessions ?? [])
        setPoolSyncedSid(reqSid)
        setPoolSyncedSig(reqSig)
        setListNext(r.next ?? '')
        setListMore(!!r.more)
        setListChecked(r.checked ?? 0)
        setListOldest(r.oldest ?? 0)
        setAutoCount(r.auto_count ?? 0)
        if (Array.isArray(r.projects) && r.projects.length > 0) {
          setProjects((prev) => {
            const byPath = new Map<string, HistoryProjectOption>()
            for (const p of prev) byPath.set(p.path, p)
            for (const p of r.projects ?? []) {
              const cur = byPath.get(p.path)
              if (!cur || p.last_modified > cur.last_modified) byPath.set(p.path, p)
            }
            return [...byPath.values()].sort((a, b) => b.last_modified - a.last_modified || a.path.localeCompare(b.path))
          })
        }
        setPoolWarnings(Array.isArray(r.warnings) ? r.warnings : [])
      } catch (e) {
        if (gen !== historyGenRef.current || listSeq !== listReqSeqRef.current) return
        if (e instanceof ApiError && e.code === 'aborted') return
        if (poolSyncedSig !== reqSig || poolSyncedSid !== reqSid) {
          setPool([])
          setListNext('')
          setListMore(false)
          setListChecked(0)
          setListOldest(0)
          setAutoCount(0)
        }
        if (e instanceof ApiError && e.code === 'no_python3') {
          setPoolError({ kind: 'no_python3', text: t('newAgent.searchNoPython3') })
        } else if (e instanceof ApiError && e.code === 'bad_folder') {
          setPoolError({ kind: 'failed', text: t('worktree.err.badFolder') })
        } else if (e instanceof ApiError && e.code === 'parse_failed') {
          setPoolError({ kind: 'failed', text: t('newAgent.searchParseFailed') })
        } else {
          setPoolError({ kind: 'failed', text: t('newAgent.searchFailed', { why: errorText(e) }) })
        }
      } finally {
        if (gen === historyGenRef.current && listSeq === listReqSeqRef.current) {
          listAbortRef.current = null
          setPoolBusy(false)
        }
      }
    }
    const isManualRetry = poolRetryTick !== lastRetryTickRef.current
    lastRetryTickRef.current = poolRetryTick
    const delay = searchQ.trim() && !isManualRetry ? 220 : 0
    const timer = window.setTimeout(() => {
      flushListTimerRef.current = null
      void runFetch()
    }, delay)
    flushListTimerRef.current = () => {
      window.clearTimeout(timer)
      flushListTimerRef.current = null
      void runFetch()
    }
    return () => {
      window.clearTimeout(timer)
      flushListTimerRef.current = null
    }
  }, [tab, sessId, historyFilterSig, poolRetryTick])

  const loadMoreList = async () => {
    if (tab !== 'resume' || !sessId || !historyListSynced || !listMore || !listNext || loadingMore || poolBusy) return
    const gen = historyGenRef.current
    const listSeq = listReqSeqRef.current
    const reqSid = sessId
    moreAbortRef.current?.abort()
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    moreAbortRef.current = ctl
    setLoadingMore(true)
    try {
      const qs = buildHistoryParams({ cursor: listNext }).toString()
      const r = await api<HistoryListResponse>(
        'GET',
        `/api/sessions/${reqSid}/agent-sessions?${qs}`,
        undefined,
        ctl ? { signal: ctl.signal } : {},
      )
      if (gen !== historyGenRef.current || listSeq !== listReqSeqRef.current) return
      setPool((prev) => {
        const base = prev ?? []
        const seen = new Set(base.map(historyRowKey))
        const added = (r.sessions ?? []).filter((item) => !seen.has(historyRowKey(item)))
        return [...base, ...added]
      })
      setListNext(r.next ?? '')
      setListMore(!!r.more)
      if (typeof r.checked === 'number') setListChecked(r.checked)
      if (typeof r.oldest === 'number' && r.oldest > 0) setListOldest(r.oldest)
      if (typeof r.auto_count === 'number') setAutoCount(r.auto_count)
      setPoolWarnings(Array.isArray(r.warnings) ? r.warnings : [])
    } catch (e) {
      if (gen === historyGenRef.current && listSeq === listReqSeqRef.current && !(e instanceof ApiError && e.code === 'aborted')) {
        setPoolError({ kind: 'failed', text: t('newAgent.searchFailed', { why: errorText(e) }) })
      }
    } finally {
      if (gen === historyGenRef.current && listSeq === listReqSeqRef.current) {
        moreAbortRef.current = null
        setLoadingMore(false)
      }
    }
  }

  const loadAutoPage = async (append: boolean) => {
    if (tab !== 'resume' || !sessId || autoBusy) return
    if (append && (!autoMore || !autoNext)) return
    const gen = historyGenRef.current
    const reqSid = sessId
    autoAbortRef.current?.abort()
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    autoAbortRef.current = ctl
    setAutoBusy(true)
    try {
      const qs = buildHistoryParams({ auto: true, cursor: append ? autoNext : undefined }).toString()
      const r = await api<HistoryListResponse>(
        'GET',
        `/api/sessions/${reqSid}/agent-sessions?${qs}`,
        undefined,
        ctl ? { signal: ctl.signal } : {},
      )
      if (gen !== historyGenRef.current) return
      setAutoItems((prev) => {
        if (!append) return r.sessions ?? []
        const seen = new Set(prev.map(historyRowKey))
        const added = (r.sessions ?? []).filter((item) => !seen.has(historyRowKey(item)))
        return [...prev, ...added]
      })
      setAutoNext(r.next ?? '')
      setAutoMore(!!r.more)
    } catch {
      /* non-fatal */
    } finally {
      if (gen === historyGenRef.current) {
        autoAbortRef.current = null
        setAutoBusy(false)
      }
    }
  }

  const runBodySearch = async (append: boolean) => {
    const q = searchQ.trim()
    if (tab !== 'resume' || !sessId || !q) return
    if (append && (!bodyMore || !bodyNext || bodyBusy)) return
    const gen = historyGenRef.current
    const bodySeq = ++bodyReqSeqRef.current
    const reqSid = sessId
    const reqSig = historyFilterSig
    if (!append) {
      cancelBodySearch(true, false)
      setBodyHits([])
      setBodyNext('')
      setBodyMore(false)
      setBodyChecked(0)
      setBodyOldest(0)
      setBodyError('')
      setBodyWarnings([])
      setBodySkippedLong(false)
    }
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    bodyAbortRef.current = ctl
    bodyActiveSessRef.current = reqSid
    setBodyBusy(true)
    setBodyStatus('running')
    setBodyError('')
    try {
      // A host searches a few seconds at a time. As long as that finds nothing, go on to
      // earlier conversations by itself; after BODY_SEARCH_AUTO_MS it is up to the user.
      const startedAt = Date.now()
      let cursor = append ? bodyNext : undefined
      for (;;) {
        const qs = buildHistoryParams({ cursor }).toString()
        const r = await api<HistoryBodyResponse>(
          'GET',
          `/api/sessions/${reqSid}/agent-sessions/search?${qs}`,
          undefined,
          ctl ? { signal: ctl.signal } : {},
        )
        if (gen !== historyGenRef.current || bodySeq !== bodyReqSeqRef.current || bodyAbortRef.current !== ctl) return
        setBodyHits((prev) => {
          const seen = new Set(prev.map(historyRowKey))
          return [...prev, ...(r.hits ?? []).filter((h) => !seen.has(historyRowKey(h)))]
        })
        setBodyNext(r.next ?? '')
        setBodyMore(!!r.more)
        setBodyChecked(r.checked ?? 0)
        setBodyOldest(r.oldest ?? 0)
        if (r.skipped_long) setBodySkippedLong(true)
        setBodySearchSig(reqSig)
        setBodyWarnings(Array.isArray(r.warnings) ? r.warnings : [])
        const goOn = !r.hits?.length && r.more && r.next && r.next !== cursor
        if (!goOn || Date.now() - startedAt > BODY_SEARCH_AUTO_MS) break
        cursor = r.next
      }
      setBodyStatus('done')
    } catch (e) {
      if (gen !== historyGenRef.current || bodySeq !== bodyReqSeqRef.current || bodyAbortRef.current !== ctl) return
      if (e instanceof ApiError && e.code === 'aborted') return
      setBodyStatus('error')
      if (e instanceof ApiError && e.code === 'busy') {
        setBodyError(t('newAgent.history.bodySearchBusy'))
      } else {
        setBodyError(t('newAgent.history.bodySearchFailed', { why: errorText(e) }))
      }
    } finally {
      if (gen === historyGenRef.current && bodySeq === bodyReqSeqRef.current && bodyAbortRef.current === ctl) {
        bodyAbortRef.current = null
        bodyActiveSessRef.current = ''
        setBodyBusy(false)
      }
    }
  }

  useEffect(() => {
    if (tab === 'resume') {
      const isTouch = typeof window !== 'undefined' && Boolean(window.matchMedia?.('(pointer: coarse)')?.matches)
      if (!isTouch) requestAnimationFrame(() => searchInput.current?.focus())
    }
  }, [tab])

  // On mobile (< 760px), when the virtual keyboard shrinks visualViewport, keep
  // the currently focused input/textarea smoothly scrolled into view above the
  // sticky .dialog-actions footer without trapping focus.
  useEffect(() => {
    if (mode === 'tab' || typeof window === 'undefined') return
    const form = formRef.current
    if (!form) return
    const scrollFocusedIntoView = () => {
      if (window.innerWidth >= 760) return
      const active = document.activeElement as HTMLElement | null
      if (!active || !form.contains(active)) return
      if (!active.matches('input, textarea, select, [contenteditable="true"]')) return
      requestAnimationFrame(() => {
        if (document.activeElement === active && typeof active.scrollIntoView === 'function') {
          active.scrollIntoView({ block: 'nearest' })
        }
      })
    }
    const onFocusIn = (e: FocusEvent) => {
      const tgt = e.target as HTMLElement | null
      if (!tgt || !tgt.matches('input, textarea, select, [contenteditable="true"]')) return
      scrollFocusedIntoView()
    }
    form.addEventListener('focusin', onFocusIn)
    const vv = window.visualViewport
    vv?.addEventListener('resize', scrollFocusedIntoView)
    return () => {
      form.removeEventListener('focusin', onFocusIn)
      vv?.removeEventListener('resize', scrollFocusedIntoView)
    }
  }, [mode])

  const focusedInitialKindRef = useRef(false)
  const showingMainForm =
    !(requestedHostMissing && !sess && !canCreateForLockedHost) &&
    !(
      !herdrs.length &&
      !attachableDiscoveredShells.length &&
      !canCreateWithoutSessions &&
      !canCreateForLockedHost &&
      !terminalPending &&
      !(terminalHostUnavailable && eligibleNewHosts.length > 0)
    )
  useEffect(() => {
    if (!showingMainForm || tab !== 'new') return
    if (dirPickerOpen || wtPickerOpen || wtMenuOpen || hmPickerOpen || confirmDiscard || inlineInstallHost) return
    const active = typeof document !== 'undefined' ? document.activeElement : null
    const droppedToBody =
      typeof document !== 'undefined' &&
      (!active || active === document.body || active === document.documentElement || !active.isConnected)
    if (focusedInitialKindRef.current && !droppedToBody) return
    if (noneInstalled) {
      const target =
        (recheckAgentsBtnRef.current && !recheckAgentsBtnRef.current.disabled ? recheckAgentsBtnRef.current : null) ??
        noneBoxRef.current?.querySelector<HTMLElement>('button:not(:disabled):not(.access-tier-copy)') ??
        formRef.current?.querySelector<HTMLElement>('.dialog-actions button:not(:disabled)') ??
        null
      if (!target) return
      focusedInitialKindRef.current = true
      if (!formRef.current || !active || !formRef.current.contains(active)) {
        target.focus({ preventScroll: true })
      }
      return
    }
    if (isDraftComposer) {
      const isTouch = typeof window !== 'undefined' && Boolean(window.matchMedia?.('(pointer: coarse)')?.matches)
      if (isTouch || isComposerSheet) {
        focusedInitialKindRef.current = true
        return
      }
      const target = draftInputRef.current
      if (!target) return
      focusedInitialKindRef.current = true
      if (!formRef.current || !active || !formRef.current.contains(active)) {
        target.focus({ preventScroll: true })
      }
      return
    }
    if (visibleKinds.length === 0) return
    focusedInitialKindRef.current = true
    const idx = visibleKinds.indexOf(kind)
    const target = kindRefs.current[idx >= 0 ? idx : 0]
    if (!target) return
    if (!formRef.current || !active || !formRef.current.contains(active)) {
      target.focus({ preventScroll: true })
    }
  }, [showingMainForm, tab, mode, parent, noneInstalled, visibleKinds, kind, dirPickerOpen, wtPickerOpen, wtMenuOpen, hmPickerOpen, confirmDiscard, inlineInstallHost, recheckingAgents, activeHostId])

  const isSearchMode = searchQ.trim().length > 0
  const bodySearchDirty = isSearchMode && (bodyStatus !== 'done' || bodySearchSig !== historyFilterSig)
  const historyListSynced = tab !== 'resume' || (poolSyncedSid === sessId && poolSyncedSig === historyFilterSig && !poolBusy)
  const activeWarnings = useMemo(() => {
    if (bodyWarnings.length === 0) return poolWarnings
    if (poolWarnings.length === 0) return bodyWarnings
    const out = [...poolWarnings]
    for (const w of bodyWarnings) {
      if (!out.some((x) => x.kind === w.kind && x.code === w.code)) out.push(w)
    }
    return out
  }, [poolWarnings, bodyWarnings])
  const visibleOlds = useMemo(() => pool ?? [], [pool])
  const dayGroups = useMemo(() => {
    if (isSearchMode) return []
    const groups: { dayKey: string; label: string; items: OldSession[] }[] = []
    const byDay = new Map<string, { dayKey: string; label: string; items: OldSession[] }>()
    for (const item of visibleOlds) {
      const dk = localDayKey(item.modified)
      let g = byDay.get(dk)
      if (!g) {
        g = { dayKey: dk, label: formatHistoryDayLabel(dk, item.modified), items: [] }
        byDay.set(dk, g)
        groups.push(g)
      }
      g.items.push(item)
    }
    return groups
  }, [isSearchMode, visibleOlds])
  const dedupedBodyHits = useMemo(() => {
    if (!isSearchMode || bodyHits.length === 0) return []
    const metaKeys = new Set(visibleOlds.map(historyRowKey))
    return bodyHits.filter((h) => !metaKeys.has(historyRowKey(h)))
  }, [isSearchMode, bodyHits, visibleOlds])

  // Flat list of selectable rows in display order (for keyboard nav & stable selection).
  const selectableHistoryItems = useMemo<(OldSession & { hit_loc?: string; snippet?: string })[]>(() => {
    if (isSearchMode) {
      return [...visibleOlds, ...dedupedBodyHits]
    }
    return autoExpanded ? [...visibleOlds, ...autoItems] : visibleOlds
  }, [isSearchMode, visibleOlds, dedupedBodyHits, autoExpanded, autoItems])

  const picked = useMemo(
    () => resolveHistorySelection(selectableHistoryItems, pickedKey, !isNarrow),
    [selectableHistoryItems, pickedKey, isNarrow],
  )
  const resolvedPickedKey = picked ? historyRowKey(picked) : null

  // Sync pickedKey when desktop auto-picks first item or selected item disappears.
  useEffect(() => {
    if (tab !== 'resume') return
    if (resolvedPickedKey !== pickedKey) {
      setPickedKey(resolvedPickedKey)
      setPickedHitLoc((picked as { hit_loc?: string } | null)?.hit_loc ?? '')
      setFork(false)
    }
  }, [tab, resolvedPickedKey, pickedKey, picked])

  // Fetch conversation preview for the currently selected item (with per-session+modified cache).
  // Always cancels any in-flight preview and bumps previewGenRef — even on cache hit (#10).
  useEffect(() => {
    const pGen = ++previewGenRef.current
    const hGen = historyGenRef.current
    previewAbortRef.current?.abort()
    previewAbortRef.current = null
    if (tab !== 'resume' || !sessId || !picked) {
      setPreview(null)
      setPreviewBusy(false)
      setPreviewErr(false)
      return
    }
    if (isNarrow && historyView !== 'preview') return
    const cacheKey = `${sessId}:${picked.kind}:${picked.id}:${picked.modified}:${pickedHitLoc}`
    const cached = previewCacheRef.current.get(cacheKey)
    if (cached) {
      setPreview(cached)
      setPreviewBusy(false)
      setPreviewErr(false)
      return
    }
    const ctl = typeof AbortController !== 'undefined' ? new AbortController() : null
    previewAbortRef.current = ctl
    setPreview(null)
    setPreviewBusy(true)
    setPreviewErr(false)
    const params = new URLSearchParams({ kind: picked.kind, session: picked.id, dir: picked.dir })
    if (pickedHitLoc) params.set('hit_loc', pickedHitLoc)
    void api<HistoryPreviewData>(
      'GET',
      `/api/sessions/${sessId}/agent-sessions/preview?${params.toString()}`,
      undefined,
      ctl ? { signal: ctl.signal } : {},
    )
      .then((res) => {
        if (pGen !== previewGenRef.current || hGen !== historyGenRef.current) return
        if (previewCacheRef.current.size > 64) {
          const oldestKey = previewCacheRef.current.keys().next().value
          if (oldestKey) previewCacheRef.current.delete(oldestKey)
        }
        previewCacheRef.current.set(cacheKey, res)
        setPreview(res)
        setPreviewBusy(false)
      })
      .catch((e) => {
        if (pGen !== previewGenRef.current || hGen !== historyGenRef.current) return
        if (e instanceof ApiError && e.code === 'aborted') return
        setPreviewBusy(false)
        setPreviewErr(true)
      })
  }, [tab, sessId, picked?.kind, picked?.id, picked?.dir, picked?.modified, pickedHitLoc, isNarrow, historyView, historyFilterSig, poolRetryTick])

  const selectHistoryItem = (item: OldSession & { hit_loc?: string }, openPreviewOnNarrow = false) => {
    const k = historyRowKey(item)
    setPickedKey(k)
    setPickedHitLoc(item.hit_loc ?? '')
    setMaybeConfirmKey((prev) => (prev === k ? prev : null))
    setFork(false)
    setDirCopied(false)
    setError('')
    if (openPreviewOnNarrow && isNarrow) {
      savedListScrollTopRef.current = listScrollRef.current?.scrollTop ?? 0
      setHistoryView('preview')
    }
  }

  const returnToHistoryList = () => {
    setHistoryView('list')
    setFork(false)
    requestAnimationFrame(() => {
      if (listScrollRef.current) {
        listScrollRef.current.scrollTop = savedListScrollTopRef.current
      }
      const btn = resolvedPickedKey ? rowRefs.current.get(resolvedPickedKey) : null
      if (btn) btn.focus({ preventScroll: true })
      else searchInput.current?.focus({ preventScroll: true })
    })
  }

  const activeKind: Kind = tab === 'resume' && picked ? picked.kind : kind
  const activeDir = tab === 'resume' && picked ? picked.dir : dir.trim()
  const canFork = canForkHistoryKind(activeKind)
  const isHerdrSess = (!!sess && !!herdrOf(sess)) || createKind === 'herdr_new'
  const canWorktree = tab === 'new' && !(parent && placement === 'split') && (isHerdrSess || (kind !== 'opencode' && kind !== 'devin'))
  const canCustomWorktreeBranch = isHerdrSess || kind === 'agy'
  const inWorktree = worktree && canWorktree
  const moreParts: string[] = []
  if (label.trim()) moreParts.push(t('newAgent.summaryNamed', { name: label.trim() }))
  if (inWorktree) {
    const branch = canCustomWorktreeBranch ? worktreeBranch.trim() : ''
    moreParts.push(branch ? t('newAgent.summaryWorktreeBranch', { branch }) : t('newAgent.summaryWorktree'))
  }
  if (kind === 'agy' && agyMode) {
    moreParts.push(agyMode)
  }
  if (kind === 'agy' && effectiveAgySandbox) {
    moreParts.push('sandbox')
  }
  if (first.trim()) moreParts.push(t('newAgent.summaryFirst'))
  const moreSummary = moreParts.join(' · ')

  const liveNewNameErrKey = createKind && newSessionName ? newSessionNameErrorKey(createKind, newSessionName) : ''
  const existingNamesOnTargetHost = useMemo(() => {
    if (!createKind || !selectedNewHost) return []
    const targetKind = createKind === 'tmux_new' ? 'tmux' : 'herdr'
    const targetSock = normalizeComparableTmuxSocket(selectedNewHost.tmux_socket)
    const fromSessions = allSessions
      .filter(
        (s) =>
          s.host_id === selectedNewHost.id &&
          s.persistence === targetKind &&
          (targetKind !== 'tmux' ||
            normalizeComparableTmuxSocket(
              (s.meta?.t === 'tmux' ? s.meta.socket_path : undefined) || s.tmux_socket,
            ) === targetSock),
      )
      .map((s) => s.mux_session ?? '')
    const fromDiscovered = attachableDiscoveredShells
      .filter(
        (sh) =>
          sh.host_id === selectedNewHost.id &&
          sh.mux_kind === targetKind &&
          (targetKind !== 'tmux' || normalizeComparableTmuxSocket(sh.socket_path) === targetSock),
      )
      .map((sh) => sh.session_name ?? '')
    return [...fromSessions, ...fromDiscovered]
  }, [createKind, selectedNewHost, allSessions, attachableDiscoveredShells])
  const matchedTakenDiscoveredShell = useMemo(() => {
    if (!createKind || !selectedNewHost || !newSessionName.trim()) return undefined
    return findMatchingDiscoveredShellForName(attachableDiscoveredShells, {
      hostId: selectedNewHost.id,
      createKind,
      name: newSessionName,
      listedSocket: createKind === 'tmux_new' ? (selectedNewHost.tmux_socket ?? '') : undefined,
    })
  }, [createKind, selectedNewHost, newSessionName, attachableDiscoveredShells])
  const dupNewNameErr =
    createKind && newSessionName && !liveNewNameErrKey && isDuplicateMuxName(createKind === 'tmux_new' ? 'tmux' : 'herdr', newSessionName, existingNamesOnTargetHost)
      ? t('error.session_name_taken')
      : ''
  const effectiveNewNameErr = newSessionNameErr || (liveNewNameErrKey ? t(liveNewNameErrKey) : '') || dupNewNameErr
  const tmuxNewNamePreview =
    createKind === 'tmux_new' && !effectiveNewNameErr ? tmuxNormalizedPreview(newSessionName) : null

  const hasActiveOrUnsavedDictation = dictation.busy || hasUnsavedDictation(dictation.state)
  const hasSubstantialSheetInput = hasSubstantialDraftInput({
    first,
    label,
    newSessionName,
    worktreeBranch,
    uploadingCount: draftUploads.inFlightCount || undefined,
    activeIntentId: activeIntentId || undefined,
    pendingReqKey: pendingReqKey || undefined,
    launchRecovery,
  })
  const hasUnsavedInput = isComposerSheet
    ? hasSubstantialSheetInput || hasActiveOrUnsavedDictation
    : !!(
        first.trim() ||
        draftUploads.hasInFlight ||
        hasActiveOrUnsavedDictation ||
        label.trim() ||
        newSessionName.trim() ||
        worktree ||
        worktreeBranch.trim() ||
        fork ||
        dir.trim() !== defaultDir.trim() ||
    (modelChoice !== '' && (modelChoice !== CUSTOM_MODEL || customModel.trim() !== '')) ||
    effortChoice !== '' ||
    (kind === 'agy' && (agyMode !== '' || agySandbox || agyTransport === 'acp' || !agyAcpSandbox))
  )
  const close = () => {
    cancelPendingStart()
    if (busy) return
    if (hasUnsavedInput) {
      setConfirmDiscard(true)
      return
    }
    cancelBodySearch(true)
    onClose()
  }
  const handleDialogDismiss = () => {
    if (tab === 'resume' && maybeConfirmKey) {
      setMaybeConfirmKey(null)
      return
    }
    if (tab === 'resume' && fork) {
      setFork(false)
      return
    }
    if (tab === 'resume' && isNarrow && historyView === 'preview') {
      returnToHistoryList()
      return
    }
    close()
  }
  const tabDismissRef = useRef<() => void>(() => {})
  tabDismissRef.current = () => {
    if (dirPickerOpen || wtPickerOpen || wtMenuOpen || hmPickerOpen || confirmDiscard || !!inlineInstallHost) return
    const form = formRef.current
    if (form?.querySelector('[aria-haspopup][aria-expanded="true"]')) return
    if (typeof document !== 'undefined' && document.querySelector('[aria-modal="true"], [role="dialog"], .menu[role="menu"], .listbox-select-pop, .new-agent-hm-pop, .new-agent-hm-sheet')) return
    handleDialogDismiss()
  }
  const tabAutoFocusedRef = useRef(false)
  useEffect(() => {
    if (mode !== 'tab' || tabAutoFocusedRef.current) return
    if (typeof window === 'undefined' || typeof document === 'undefined') return
    const isTouch = Boolean(window.matchMedia?.('(pointer: coarse)')?.matches)
    if (isTouch) {
      tabAutoFocusedRef.current = true
      return
    }
    const form = formRef.current
    if (!form) return
    const ae = document.activeElement
    if (ae && form.contains(ae)) {
      tabAutoFocusedRef.current = true
      return
    }
    const target = !parent && tab === 'new'
      ? (noneInstalled ? recheckAgentsBtnRef.current : draftInputRef.current)
      : form.querySelector<HTMLElement>('.new-agent-kinds [role="radio"][aria-checked="true"]')
    if (target) {
      target.focus()
      tabAutoFocusedRef.current = true
    }
  })
  useEffect(() => {
    if (mode !== 'tab') return
    if (typeof window === 'undefined' || typeof document === 'undefined') return
    const onWinKeyDown = (e: globalThis.KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return
      if (e.key !== 'Escape') return
      const form = formRef.current
      if (form && form.querySelector('[aria-haspopup][aria-expanded="true"]')) return
      if (document.querySelector('[aria-modal="true"], [role="dialog"], .menu[role="menu"], .listbox-select-pop, .new-agent-hm-pop, .new-agent-hm-sheet')) return
      e.preventDefault()
      tabDismissRef.current()
    }
    window.addEventListener('keydown', onWinKeyDown)
    return () => window.removeEventListener('keydown', onWinKeyDown)
  }, [mode])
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

  const wrapEarlyShell = (title: string, icon: React.ReactNode, body: React.ReactNode) =>
    mode === 'tab' ? (
      <div className="new-agent-draft-pane">
        <div className="new-agent-draft-notice">{body}</div>
      </div>
    ) : (
      <Dialog title={title} onClose={close} guard={hasUnsavedInput} onGuardedClose={close} icon={icon}>
        {body}
      </Dialog>
    )

  if (requestedHostMissing && !sess && !canCreateForLockedHost && !hasAcpEligibleHost) {
    const hostPending = hostLockCheck?.pendingState ?? 'none'
    const waitingForHost = hostPending === 'none' && !hostsLoaded
    return (
      <>
        {wrapEarlyShell(
          t('newAgent.title'),
          <Bot size={18} />,
          <>
            <p className="lead">
              {waitingForHost || hostPending === 'loading'
                ? t('newAgent.loadingSessions')
                : hostPending === 'reconnecting'
                  ? t('newAgent.herdrReconnecting')
                  : t('newAgent.hostNoSession', { name: initialHostName || lockedHost?.name || String(hostLock) })}
            </p>
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={close}>
                {t('common.close')}
              </button>
              {!waitingForHost && hostPending === 'none' && lockedHost && lockedHost.capabilities?.herdr !== 'installed' && lockedHost.capabilities?.tmux !== 'installed' && (
                <button
                  type="button"
                  className="btn"
                  onClick={() => {
                    if (onInstallHerdr) onInstallHerdr(lockedHost)
                    else setInlineInstallHost(lockedHost)
                  }}
                >
                  <Download size={15} aria-hidden="true" />
                  {t('herdrInstall.btn')}
                </button>
              )}
              {(herdrs.length > 0 || eligibleNewHosts.length > 0) && (
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => {
                    cancelPendingStart()
                    invalidateHistoryEpoch(true)
                    setHostLock(undefined)
                    setSid(herdrs[0]?.id ?? '')
                    setNewSessionName('')
                    setNewSessionNameErr('')
                    setFork(false)
                    setWorktree(false)
                    setWorktreeBranch('')
                    setPickedKey(null)
                    setPickedHitLoc('')
                    setProjectFilter('')
                    setProjects([])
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
          </>,
        )}
        {discardConfirmNode}
      </>
    )
  }

  if (
    !herdrs.length &&
    !attachableDiscoveredShells.length &&
    !canCreateWithoutSessions &&
    !canCreateForLockedHost &&
    !hasAcpEligibleHost &&
    !terminalPending &&
    !(terminalHostUnavailable && eligibleNewHosts.length > 0)
  ) {
    if (sessionPendingState !== 'none' || (!parent && !hostsLoaded)) {
      return (
        <>
          {wrapEarlyShell(
            t(parent ? 'newAgent.subagentTitle' : 'newAgent.title'),
            parent ? <GitFork size={18} /> : <Bot size={18} />,
            <>
              <p className="lead">
                {t(!parent && !hostsLoaded ? 'newAgent.loadingSessions' : sessionPendingState === 'loading' ? 'newAgent.loadingSessions' : 'newAgent.herdrReconnecting')}
              </p>
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={close}>
                  {t('common.close')}
                </button>
              </div>
            </>,
          )}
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
    const installableHosts = availHosts.filter(
      (h) => h.capabilities?.herdr !== 'installed' && h.capabilities?.tmux !== 'installed',
    )
    const chosenHost = installableHosts.find((h) => h.id === installHostId) ?? installableHosts[0] ?? null
    return (
      <>
        {wrapEarlyShell(
          t(parent ? 'newAgent.subagentTitle' : 'newAgent.title'),
          parent ? <GitFork size={18} /> : <Bot size={18} />,
          <>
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
          </>,
        )}
        {discardConfirmNode}
      </>
    )
  }

  const applyDefiniteError = (err: { code: string; message: string; extra: Record<string, unknown> }, useDir: string) => {
    if (err.code === 'bad_folder') {
      if (isBadFolderFormatError(useDir, err)) {
        setError(t('worktree.err.badFolder'))
      } else if (err.extra?.reason === 'not_dir') {
        setError(t('newAgent.preflightDirNotDir', { dir: formatShortDir(useDir) }))
      } else {
        setError(useDir ? t('newAgent.preflightDirNotFound', { dir: formatShortDir(useDir) }) : t('newAgent.badFolder'))
      }
    } else if (err.code === 'sftp_unavailable') {
      setError(t('newAgent.sftpUnavailable'))
    } else if (err.code === 'invalid_model') setError(t('newAgent.invalidModel'))
    else if (err.code === 'invalid_effort') setError(t('newAgent.invalidEffort'))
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
    } else if (err.code === 'agy_auth_required') {
      setError(t('newAgent.agyAuthRequired'))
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
    r: {
      session_id?: string
      pane?: string
      workspace?: string
      acp_sid?: string
      transport?: 'acp' | 'terminal'
      tmux?: string
      tmux_session_id?: string
      tmux_socket?: string
      in_session?: boolean
      prompt_sent?: boolean
      prompt_unknown?: boolean
      prompt?: string
      worktree_path?: string
      worktree_branch?: string
      exited?: boolean
      exit_unknown?: boolean
      exit_abnormal?: boolean
      exit_code?: number
      instance_id?: string
      unconfirmed?: boolean
    },
    targetSess: SessionInfo,
    useDir: string,
    useKind: Kind,
    useResume: string,
    useFork: boolean,
    opts?: { fromCheck?: boolean; fromDupCheck?: boolean; startAuthGen?: number; label?: string; first?: string; placement?: Placement; reqKey?: string },
  ) => {
    const isStale = () =>
      !mountedRef.current || (opts?.startAuthGen !== undefined && authGen() !== opts.startAuthGen)
    if (isStale()) return
    const launchLabel = opts?.label !== undefined ? opts.label : label.trim()
    const launchFirst = opts?.first !== undefined ? opts.first : first
    const launchPlacement = opts?.placement !== undefined ? opts.placement : placement
    // P2-新1: When gateway reports unconfirmed (e.g. slow shell / PID changed /
    // incomplete identity), preserve the uncertain check UX & duplicate guard
    // rather than clearing uncertainRec and opening an unverified pane.
    if (r.unconfirmed) {
      if (opts?.reqKey) {
        setUncertainRec({
          sessionId: targetSess.id,
          dir: useDir,
          kind: useKind,
          key: opts.reqKey,
          workspace: r.tmux || undefined,
          pane: r.pane || undefined,
        })
      }
      setError(t('newAgent.unknown') + (r.tmux ? ' ' + t('newAgent.which', { w: r.tmux }) : ''))
      clearLaunchPhaseTimer()
      setLaunchPhase('idle')
      setBusy(false)
      setCheckingUncertain(false)
      submittingRef.current = false
      return
    }
    setUncertainRec(null)
    setDupConfirmRec(null)
    setActiveIntentId('')
    setPendingReqKey('')
    setPendingReqSig('')
    setLaunchRecovery(null)
    setIntentLockMsg('')
    setIntentLockResend(false)
    if (r.worktree_path) {
      recordCreatedWorktree(targetSess.host_id, r.worktree_path, useDir, r.worktree_branch, targetSess.id)
    }
    writeRecentDirForHost(local, targetSess.host_id, useDir)
    keepLastSession(targetSess.id)
    writeLastKindForHost(local, targetSess.host_id, useKind)
    if (parent) local.set(SUB_PLACEMENT, launchPlacement)
    // P2-新1: When the agent already exited during startup (Path Q or fast Path R),
    // do not try to open a vanished standalone tmux session; toast and close back to the list.
    if (r.exited) {
      keyFor.sig = ''
      setBusy(false)
      setCheckingUncertain(false)
      submittingRef.current = false
      if (r.exit_abnormal && typeof r.exit_code === 'number') {
        toast(t('newAgent.exitedAbnormal', { code: r.exit_code }))
      } else {
        toast(t('newAgent.exitedFast'))
      }
      onClose()
      return
    }
    // (Devin's initial prompt is delivered by the gateway via gated pane paste
    // after startup, never CLI args; if delivery did not complete, keep the
    // server-returned original prompt in the composer draft and notify the user.)
    const said = resolveNewAgentDraft({
      kind: useKind,
      resume: useResume,
      fork: useFork,
      dialogFirst: launchFirst,
      promptSent: r.prompt_sent,
      promptUnknown: r.prompt_unknown,
      returnedPrompt: r.prompt,
      fromCheck: opts?.fromCheck,
      fromDupCheck: opts?.fromDupCheck,
    })
    if (useKind === 'devin' && (r.prompt_sent === false || r.prompt_unknown === true)) {
      toast(t(r.prompt_unknown ? 'newAgent.devinPromptUnknown' : said ? 'newAgent.devinPromptDraft' : 'newAgent.devinPromptManual'))
    }
    const isNewWithPrompt = !useResume && !useFork && Boolean(launchFirst.trim())
    const autoSendFirst =
      useKind !== 'devin' &&
      isNewWithPrompt &&
      !opts?.fromDupCheck &&
      said.trim().length > 0
    const initialPromptSent =
      useKind === 'devin'
        ? Boolean(launchFirst.trim()) && r.prompt_sent === true
        : autoSendFirst
    const doneMeta: NewAgentStartMeta = {
      kind: useKind,
      label: launchLabel || undefined,
      dir: useDir || undefined,
      initialPromptSent,
      autoSendFirst,
    }
    if (r.transport === 'acp' && r.session_id) {
      const existingAcp = allSessionsRef.current.find((x) => x.id === r.session_id)
      const acpSess: SessionInfo = existingAcp ?? {
        id: r.session_id,
        host_id: targetSess.host_id,
        host_name: targetSess.host_name,
        state: 'running',
        created_at: Math.floor(Date.now() / 1000),
        viewers: 0,
        cols: 0,
        rows: 0,
        title: launchLabel || 'Antigravity',
        persistence: 'acp',
        mux_session: 'acp',
        observed: true,
        source_label: r.acp_sid ? `acp:${r.acp_sid.slice(0, 8)}` : 'acp',
        ...(r.acp_sid ? { inbox_server_key: `acp:${r.acp_sid}` } : {}),
      }
      submittingRef.current = false
      onDone(acpSess, r.pane || 'acp', said, parent, doneMeta)
      return
    }
    if (r.tmux) {
      if (r.in_session) {
        submittingRef.current = false
        onDone(targetSess, r.pane ?? '', said, parent, doneMeta)
        return
      }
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
        if (isStale()) return
        setError(t('newAgent.tmuxNotOpened', { name: r.tmux, why: errorText(e) }))
        setBusy(false)
        setCheckingUncertain(false)
        submittingRef.current = false
        return
      }
      if (isStale()) return
      submittingRef.current = false
      onDone(opened, '', said, parent, doneMeta)
      return
    }
    submittingRef.current = false
    onDone(targetSess, r.pane ?? '', said, parent, doneMeta)
  }

  const recheckUncertain = async (rec: UncertainNewAgentRef, fromDup = false) => {
    const originSess = allSessions.find((s) => s.id === rec.sessionId) ?? sess
    if (!originSess || busy || !rec.key) return
    const startAuthGen = authGen()
    const isStale = () => !mountedRef.current || authGen() !== startAuthGen
    setBusy(true)
    setCheckingUncertain(true)
    setError('')
    try {
      const reconciled = await reconcileUncertainNewAgent({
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
      if (reconciled.outcome === 'found') {
        await finishLaunch(reconciled.result, originSess, rec.dir, rec.kind, '', false, {
          fromCheck: true,
          fromDupCheck: fromDup,
          startAuthGen,
        })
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
      if (!isStale()) {
        setCheckingUncertain(false)
        setBusy(false)
      }
    }
  }

  const hasAcpHostTarget = isAgyAcpLaunch && activeHostId > 0 && acpAvailability.available
  const hasLaunchTarget = Boolean(sess || selectedDiscoveredShell || (createKind && selectedNewHost) || hasAcpHostTarget)
  const acpTargetBlocked = isAgyAcpLaunch && !hasAcpHostTarget

  const startSession = async (
    override?: OldSession,
    opts?: { confirmDuplicate?: boolean; retrySameKey?: boolean; forceFork?: boolean; confirmMaybeRunning?: boolean },
  ) => {
    if (intentLockResend) return
    if (submittingRef.current || busy || waitingPreflightRef.current !== null) return
    if (dictationBusyRef.current || hasActiveUploadsRef.current) return
    if (!isAgyAcpLaunch && (terminalPending || terminalHostUnavailable)) return
    if (!hasLaunchTarget) return
    if (acpTargetBlocked) return
    const target = override ?? (tab === 'resume' ? picked : null)
    const isFreshBodyHit = (item: OldSession | null): boolean =>
      !!item &&
      isSearchMode &&
      bodySearchSig === historyFilterSig &&
      dedupedBodyHits.some((h) => historyRowKey(h) === historyRowKey(item))
    if (tab === 'resume') {
      if (!target) return
      const targetKey = historyRowKey(target)
      const stillVisible = selectableHistoryItems.some((item) => historyRowKey(item) === targetKey)
      if (!stillVisible) return
      // Only launch a conversation that is visibly in the current host's fresh list or
      // fresh body-search results for the active filter (#1/#2/#9).
      if (!isFreshBodyHit(target) && (!historyListSynced || flushListTimerRef.current !== null)) return
    }
    if (tab === 'new' && (noneInstalled || preflightBlocksSubmit || draftUploads.hasInFlight)) return
    const wantFork = opts?.forceFork !== undefined ? opts.forceFork : fork
    if (target) {
      const open = matchRunningAgentSession(target, running, runningOpenCodeDirs)
      // Exact running match jumps straight to the pane (unless copying).
      if (open && open.match === 'exact' && !(wantFork && canForkHistoryKind(target.kind))) {
        onOpen(open.s, open.pane)
        return
      }
      // Uncertain OpenCode same-dir match ("可能运行中"): ask inline confirmation first (#18).
      if (open && open.match === 'possible' && !(wantFork && canForkHistoryKind(target.kind)) && !opts?.confirmMaybeRunning) {
        setMaybeConfirmKey(historyRowKey(target))
        return
      }
      setMaybeConfirmKey(null)
      if (
        preview &&
        preview.found &&
        preview.id === target.id &&
        preview.kind === target.kind &&
        !preview.dir_exists
      ) {
        return
      }
    }
    const useDir = target ? target.dir : dir.trim()
    const useKind: Kind = target ? target.kind : kind
    const useResume = target ? target.id : ''
    const useFork = !!(target && wantFork && canForkHistoryKind(useKind))
    const launchModelEffort = !useResume
      ? resolveNewAgentLaunchParams({
          kind: useKind,
          modelChoice,
          customModel,
          effortChoice: effortChoiceInvalid ? '' : effortChoice,
          isCustom: modelChoice === CUSTOM_MODEL,
          cachedModels,
          hostModelRaw: launchInfo?.models?.[useKind]?.model,
        })
      : { model: '', effort: '' }
    const useModel = launchModelEffort.model
    const useEffort = launchModelEffort.effort
    if (!useDir) return
    if (!isValidAgentDir(useDir)) {
      setError(t('worktree.err.badFolder'))
      return
    }
    if (useModel && !isValidStartupModel(useModel)) {
      setError(t('newAgent.invalidModel'))
      return
    }
    if (useEffort && !isValidStartupEffort(useKind, useEffort)) {
      setError(t('newAgent.invalidEffort'))
      return
    }
    if (createKind && !isAgyAcpLaunch) {
      if (effectiveNewNameErr) {
        setNewSessionNameErr(effectiveNewNameErr)
        return
      }
    }

    const useAgyAcp = !useResume && !parent && !inSession && useKind === 'agy' && agyTransport === 'acp'

    // Freeze the exact launch target & options at the moment the user initiates
    // Start so background refreshes (/api/hosts, /api/sessions, model list)
    // cannot mutate or silently cancel the submission.
    const snap = {
      sess: useAgyAcp ? undefined : sess,
      selectedDiscoveredShell: useAgyAcp ? undefined : selectedDiscoveredShell,
      createKind: useAgyAcp ? null : createKind,
      selectedNewHost: useAgyAcp ? null : selectedNewHost,
      newSessionName: useAgyAcp ? '' : newSessionName,
      preflightSessId: sessId,
      useDir,
      useKind,
      useModel,
      useEffort,
      useMode: !useResume && useKind === 'agy' && (agyMode === 'accept-edits' || agyMode === 'auto' || agyMode === 'plan') ? agyMode : '',
      useTransport: useAgyAcp ? ('acp' as const) : undefined,
      useSandbox: !useResume && useKind === 'agy' && (useAgyAcp ? agyAcpSandbox : agySandbox),
      useLabel: label.trim(),
      useWorktree: !useResume && inWorktree,
      useWorktreeBranch: worktreeBranch.trim(),
      useFirst: first,
      usePlacement: placement,
      useResume,
      useFork,
      refreshTick: launchInfoRefreshTick,
      hostId: useAgyAcp
        ? activeHostId
        : (sess?.host_id ?? selectedDiscoveredShell?.host_id ?? selectedNewHost?.id ?? activeHostId),
      hostName: useAgyAcp
        ? (acpHost?.name ?? currentHost?.name ?? initialHostName ?? '')
        : (sess?.host_name ?? selectedDiscoveredShell?.host_name ?? selectedNewHost?.name ?? currentHost?.name ?? initialHostName ?? ''),
    }

    setPreflightBlockedKind(null)
    const startAuthGen = authGen()
    const isStale = () => !mountedRef.current || authGen() !== startAuthGen

    // If preflight for the exact (session, folder) being sent has not settled
    // yet (dialog just opened or folder debounce still ticking), wait for it up
    // to 2.5 s while showing busy on the Start button. Escape/Cancel or any
    // explicit user edit cancels the pending start; timeout or preflight failure
    // falls through so the server remains authoritative.
    if (tab === 'new' && !target && snap.preflightSessId) {
      const expectedSig = launchSigFor(snap.preflightSessId, snap.useDir, snap.refreshTick)
      if (launchInfoLoadedRef.current?.sig !== expectedSig) {
        const waitToken = ++preflightWaitSeqRef.current
        waitingPreflightRef.current = waitToken
        setWaitingPreflight(true)
        setLaunchPhase('preflight')
        if (launchInfoTimerRef.current !== null) {
          clearTimeout(launchInfoTimerRef.current)
          launchInfoTimerRef.current = null
        }
        const preflightPromise = runLaunchInfoFetch(
          snap.preflightSessId,
          snap.hostId,
          snap.useDir,
          snap.refreshTick,
          launchInfoSeq.current,
          startAuthGen,
        )
        let timeoutId: ReturnType<typeof setTimeout> | null = null
        const raced = await Promise.race([
          preflightPromise.then((data) => ({ kind: 'ok' as const, data })),
          new Promise<{ kind: 'timeout' }>((resolve) => {
            timeoutId = setTimeout(() => resolve({ kind: 'timeout' }), 2500)
          }),
        ])
        if (timeoutId !== null) clearTimeout(timeoutId)
        if (isStale() || preflightWaitSeqRef.current !== waitToken) {
          return
        }
        waitingPreflightRef.current = null
        setWaitingPreflight(false)
        if (hasActiveUploadsRef.current || dictationBusyRef.current) {
          return
        }
        if (raced.kind === 'ok') {
          const pre = raced.data?.preflight
          if (pre && !pre.preflight_failed) {
            const dirBlocked = !pre.dir_ok
            const backendBlocked = !snap.createKind && !snap.useTransport && !pre.backend_ok
            const latest = newestHostCaps(
              hostCapsByIdRef.current,
              snap.hostId,
              availHostsRef.current.find((h) => h.id === snap.hostId)?.capabilities,
            )
            const merged = mergePreflightAgents(latest.agents ?? undefined, pre, latest.checkedAt)
            const kindBlocked = merged?.[snap.useKind] === 'missing' || merged?.[snap.useKind] === 'broken'
            if (dirBlocked || backendBlocked || kindBlocked) {
              // Guarantee the blocking preflight result is rendered in the UI
              // even if an older in-flight promise was reused or seq changed.
              launchInfoLoadedRef.current = { sig: expectedSig, data: raced.data }
              setLaunchInfoRec({ hostId: snap.hostId, data: raced.data })
              if (!dirBlocked && !backendBlocked && kindBlocked) {
                setPreflightBlockedKind(snap.useKind)
              }
              return
            }
          }
        }
      }
    }

    const confirmDuplicate = Boolean(
      opts?.confirmDuplicate ||
        (!opts?.retrySameKey &&
          !useAgyAcp &&
          uncertainRec?.noPane &&
          uncertainRec.sessionId === (snap.sess?.id ?? '') &&
          uncertainRec.kind === snap.useKind &&
          normalizeLaunchDir(uncertainRec.dir) === normalizeLaunchDir(snap.useDir)),
    )

    if (confirmDuplicate) {
      keyFor.sig = ''
    }

    submittingRef.current = true
    setWtMenuOpen(false)
    setDupConfirmRec(null)
    setUncertainRec(null)
    clearLaunchPhaseTimer()
    setLaunchPhase('preflight')
    setBusy(true)
    setError('')
    setNewSessionNameErr('')

    const intentHostId = snap.sess?.host_id ?? snap.selectedDiscoveredShell?.host_id ?? snap.selectedNewHost?.id ?? snap.hostId
    // Cross-host / lost attachment guard & Devin prompt expansion before launch.
    let devinExpandedPrompt = ''
    if (!snap.useResume && snap.useFirst.trim()) {
      const badAttach = unsendable(snap.useFirst, intentHostId, ATTACH_LABEL, MAX_SEND_TEXT, true)
      if (badAttach) {
        const msg = badAttach.other
          ? t('attach.wrongHost', { name: badAttach.other.name })
          : t('attach.lost', { label: badAttach.lost! })
        setError(msg)
        toast(msg, true)
        setBusy(false)
        submittingRef.current = false
        return
      }
      if (snap.useKind === 'devin') {
        const prep = prepareConversationSendText({ rawText: snap.useFirst, hostId: intentHostId, agent: 'devin' })
        if (!prep.ok) {
          setError(prep.message)
          toast(prep.message, true)
          setBusy(false)
          submittingRef.current = false
          return
        }
        devinExpandedPrompt = prep.text
      }
    }
    const intentMuxKind: '' | 'herdr' | 'tmux' = snap.sess
      ? snap.sess.persistence === 'herdr' || snap.sess.persistence === 'tmux'
        ? snap.sess.persistence
        : ''
      : snap.selectedDiscoveredShell
        ? snap.selectedDiscoveredShell.mux_kind
        : snap.createKind === 'herdr_new'
          ? 'herdr'
          : snap.createKind === 'tmux_new'
            ? 'tmux'
            : ''
    const intentMuxSession = snap.sess
      ? snap.sess.mux_session ?? ''
      : snap.selectedDiscoveredShell
        ? snap.selectedDiscoveredShell.mux_kind === 'herdr' && snap.selectedDiscoveredShell.session_name === 'default'
          ? ''
          : snap.selectedDiscoveredShell.session_name
        : snap.createKind
          ? snap.newSessionName.trim()
          : ''
    const preBodySig = {
      dir: snap.useDir,
      kind: snap.useKind,
      label: snap.useLabel,
      resume: snap.useResume,
      fork: snap.useFork,
      worktree: snap.useWorktree,
      worktree_branch: snap.useWorktreeBranch,
      model: snap.useModel,
      effort: snap.useEffort,
      mode: snap.useMode,
      agy_transport: snap.useTransport ?? '',
      sandbox: snap.useSandbox,
      prompt: snap.useKind === 'devin' && !snap.useResume ? devinExpandedPrompt : '',
      create_kind: snap.createKind ?? '',
      new_session_name: snap.createKind ? snap.newSessionName.trim() : '',
    }
    const targetSigId =
      snap.useTransport === 'acp'
        ? `acp:${intentHostId}`
        : (snap.sess?.id ??
          (snap.selectedDiscoveredShell ? discoveredShellOptionValue(snap.selectedDiscoveredShell) : `${snap.createKind ?? 'none'}:${intentHostId}:${intentMuxSession}`))
    const reqSig = newAgentRequestSig(preBodySig, targetSigId)
    const reqKey = keyOf(reqSig)
    const intentId = 'li_' + reqKey.replace(/[^A-Za-z0-9_-]/g, '').slice(0, 56)
    const hasDevinFirstTurn = Boolean(snap.useKind === 'devin' && !snap.useResume && snap.useFirst.trim())
    const creatingMux = !snap.useTransport && !snap.sess && Boolean(snap.selectedDiscoveredShell || (snap.createKind && snap.selectedNewHost))
    setIntentLockMsg('')
    setIntentLockResend(false)
    setLaunchRecovery(null)

    if (intentHostId > 0) {
      setActiveIntentId(intentId)
      setPendingReqKey(reqKey)
      setPendingReqSig(reqSig)
      // Write-ahead zero-secret launch_intent MUST complete BEFORE calling
      // createMuxSession() or any remote host mutation. Never sends prompt plaintext.
      try {
        const reg = await api<LaunchIntentStatusResponse>(
          'POST',
          '/api/launch-intents',
          {
            intent_id: intentId,
            host_id: intentHostId,
            agent_kind: snap.useKind,
            cwd: snap.useDir,
            mux_kind: intentMuxKind,
            mux_session: intentMuxSession,
            session_id: snap.sess?.id ?? '',
            ...(creatingMux ? { mux_step: 'in_flight' } : {}),
            has_first_turn: hasDevinFirstTurn,
          },
          { timeoutMs: 8000 },
        )
        if (isStale()) return
        const pendingFirst = snap.useFirst
        if (reg && reg.status === 'succeeded') {
          setFirst('')
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
          setIntentLockMsg('')
          setIntentLockResend(false)
          setBusy(false)
          submittingRef.current = false
          if (reg.session_id) {
            const existingSess =
              allSessionsRef.current.find((s) => s.id === reg.session_id) ??
              (snap.useTransport === 'acp' && snap.hostId > 0
                ? ({
                    id: reg.session_id,
                    host_id: snap.hostId,
                    host_name: snap.hostName || `#${snap.hostId}`,
                    state: 'running',
                    created_at: Math.floor(Date.now() / 1000),
                    viewers: 0,
                    cols: 0,
                    rows: 0,
                    title: snap.useLabel || 'Antigravity',
                    persistence: 'acp',
                    mux_session: 'acp',
                    observed: true,
                  } as SessionInfo)
                : undefined)
            if (existingSess) {
              const targetPane = reg.pane_id ?? (existingSess.persistence === 'acp' ? 'acp' : '')
              if (pendingFirst.trim() && (existingSess.persistence === 'acp' || snap.useTransport === 'acp')) {
                onDone(existingSess, targetPane, pendingFirst, parent, {
                  kind: snap.useKind,
                  label: snap.useLabel || undefined,
                  dir: snap.useDir || undefined,
                  initialPromptSent: true,
                  autoSendFirst: true,
                })
                return
              }
              onOpen(existingSess, targetPane)
              return
            }
          }
          if (mode === 'tab') onClose()
          return
        }
        if (reg && reg.status === 'reconciling' && (reg.cli_step === 'in_flight' || reg.cli_step === 'unknown')) {
          const recUi = resolveLaunchIntentRecoveryUi({ ...reg, lock_resend: true })
          setLaunchRecovery(recUi)
          if (recUi.bannerKey) setIntentLockMsg(t(recUi.bannerKey))
          setIntentLockResend(true)
          setBusy(false)
          submittingRef.current = false
          return
        }
      } catch (err) {
        if (isStale()) return
        if (!(err instanceof ApiError && err.status === 409 && err.code !== 'read_only_agent')) {
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
          setError(errorText(err))
          setBusy(false)
          submittingRef.current = false
          return
        }
      }
    }

    let targetSess: SessionInfo | undefined = snap.sess
    let launchedInNewTmux = false
    if (!targetSess && !snap.useTransport && snap.selectedDiscoveredShell) {
      setCreatingSession(true)
      try {
        const attached = await attachDiscoveredShellSession(snap.selectedDiscoveredShell)
        if (isStale()) return
        targetSess = attached
        launchedInNewTmux = attached.persistence === 'tmux'
        const optVal = discoveredShellOptionValue(snap.selectedDiscoveredShell)
        setCreatedSessions((prev) => (prev.some((x) => x.id === attached.id) ? prev : [...prev, attached]))
        markInSessionTarget(attached)
        setSavedDiscoveredTarget(null)
        setDiscoveredShells((prev) => prev.filter((x) => discoveredShellOptionValue(x) !== optVal))
        setSid(attached.id)
        if (intentHostId > 0) {
          await api<LaunchIntentStatusResponse>(
            'POST',
            '/api/launch-intents',
            {
              intent_id: intentId,
              host_id: intentHostId,
              agent_kind: snap.useKind,
              cwd: snap.useDir,
              mux_kind: attached.persistence === 'herdr' || attached.persistence === 'tmux' ? attached.persistence : intentMuxKind,
              mux_session: attached.mux_session ?? '',
              session_id: attached.id,
              mux_step: 'succeeded',
              has_first_turn: hasDevinFirstTurn,
            },
            { timeoutMs: 8000 },
          ).catch(() => {})
          if (isStale()) return
        }
      } catch (err) {
        if (isStale()) return
        if (err instanceof ApiError && !isUncertainNewAgentError(err.code)) {
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
        }
        setError(t('newAgent.createSessionFailed', { why: errorText(err) }))
        setCreatingSession(false)
        setBusy(false)
        submittingRef.current = false
        return
      } finally {
        if (!isStale()) setCreatingSession(false)
      }
    }
    if (!targetSess && !snap.useTransport && snap.createKind && snap.selectedNewHost) {
      setCreatingSession(true)
      try {
        const created = await createMuxSession({
          hostId: snap.selectedNewHost.id,
          kind: snap.createKind,
          name: snap.newSessionName || undefined,
          listedSocket: snap.createKind === 'tmux_new' ? (snap.selectedNewHost.tmux_socket ?? '') : undefined,
        })
        if (isStale()) return
        const expectedPersistence = snap.createKind === 'herdr_new' ? 'herdr' : 'tmux'
        if (created.persistence !== expectedPersistence) {
          void api('DELETE', '/api/sessions/' + created.id).catch(() => {})
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
          setError(
            t(expectedPersistence === 'herdr' ? 'newAgent.createHerdrFallback' : 'newAgent.createTmuxFallback', {
              name: snap.selectedNewHost.name,
            }),
          )
          setCreatingSession(false)
          setBusy(false)
          submittingRef.current = false
          return
        }
        targetSess = created
        launchedInNewTmux = expectedPersistence === 'tmux'
        setCreatedSessions((prev) => (prev.some((x) => x.id === created.id) ? prev : [...prev, created]))
        markInSessionTarget(created)
        setSid(created.id)
        onSessionCreated?.(created)
        if (intentHostId > 0) {
          await api<LaunchIntentStatusResponse>(
            'POST',
            '/api/launch-intents',
            {
              intent_id: intentId,
              host_id: intentHostId,
              agent_kind: snap.useKind,
              cwd: snap.useDir,
              mux_kind: created.persistence === 'herdr' || created.persistence === 'tmux' ? created.persistence : intentMuxKind,
              mux_session: created.mux_session ?? '',
              session_id: created.id,
              mux_step: 'succeeded',
              has_first_turn: hasDevinFirstTurn,
            },
            { timeoutMs: 8000 },
          ).catch(() => {})
          if (isStale()) return
        }
      } catch (err) {
        if (isStale()) return
        if (err instanceof ApiError && !isUncertainNewAgentError(err.code)) {
          setActiveIntentId('')
          setPendingReqKey('')
          setPendingReqSig('')
          setLaunchRecovery(null)
        }
        if (err instanceof ApiError) {
          if (err.code === 'session_name_taken' || err.code === 'invalid_session_name') {
            if (err.code === 'session_name_taken') refreshDiscoveredShells()
            setNewSessionNameErr(err.human)
            setError(t('newAgent.createSessionFailed', { why: err.human }))
          } else if (err.code === 'password_required') {
            setError(t('newAgent.createSessionPasswordRequired', { name: snap.selectedNewHost.name }))
          } else if (err.code === 'host_key_unknown' || err.code === 'host_key_changed') {
            setError(t('newAgent.createSessionHostKey', { name: snap.selectedNewHost.name }))
          } else {
            setError(t('newAgent.createSessionFailed', { why: err.human }))
          }
        } else {
          setError(t('newAgent.createSessionFailed', { why: errorText(err) }))
        }
        setCreatingSession(false)
        setBusy(false)
        submittingRef.current = false
        return
      } finally {
        if (!isStale()) setCreatingSession(false)
      }
    }

    const acpDirectHost = snap.useTransport === 'acp' && !targetSess && snap.hostId > 0
    if (!targetSess && !acpDirectHost) {
      setActiveIntentId('')
      setPendingReqKey('')
      setPendingReqSig('')
      setLaunchRecovery(null)
      setBusy(false)
      submittingRef.current = false
      return
    }
    if (!targetSess) {
      targetSess = {
        id: `host_${snap.hostId}`,
        host_id: snap.hostId,
        host_name: snap.hostName || `#${snap.hostId}`,
        state: 'running',
        created_at: Math.floor(Date.now() / 1000),
        viewers: 0,
        cols: 0,
        rows: 0,
        title: snap.useLabel || 'Antigravity',
        persistence: 'acp',
        mux_session: 'acp',
        observed: true,
      }
    }

    const useInSession =
      !acpDirectHost &&
      (launchedInNewTmux ||
        (targetSess.persistence === 'tmux' &&
          (createdSessions.some((x) => x.id === targetSess!.id) || inSessionTargetIds.includes(targetSess.id))))
    const targetIsHerdr = targetSess.persistence === 'herdr'
    const body = {
      dir: snap.useDir,
      kind: snap.useKind,
      label: snap.useLabel,
      resume: snap.useResume,
      fork: snap.useFork,
      worktree: snap.useWorktree,
      ...(snap.useWorktree && (targetIsHerdr || snap.useKind === 'agy') && snap.useWorktreeBranch ? { worktree_branch: snap.useWorktreeBranch } : {}),
      ...(parent ? { parent_pane: parent.pane, placement: snap.usePlacement } : {}),
      ...(snap.useModel ? { model: snap.useModel } : {}),
      ...(snap.useEffort ? { effort: snap.useEffort } : {}),
      ...(snap.useMode ? { mode: snap.useMode } : {}),
      ...(snap.useTransport === 'acp'
        ? { agy_transport: 'acp' as const, sandbox: snap.useSandbox }
        : snap.useSandbox
          ? { sandbox: true }
          : {}),
      ...(snap.useKind === 'devin' && !snap.useResume && devinExpandedPrompt ? { prompt: devinExpandedPrompt } : {}),
      ...(useInSession ? { in_session: true } : {}),
      ...(confirmDuplicate ? { confirm_duplicate: true } : {}),
    }
    clearLaunchPhaseTimer()
    if (snap.useWorktree) {
      setLaunchPhase('worktree')
      launchPhaseTimerRef.current = setTimeout(() => {
        if (!isStale()) setLaunchPhase('launch')
      }, 1800)
    } else {
      setLaunchPhase('launch')
    }
    const launchEndpoint = acpDirectHost
      ? `/api/hosts/${snap.hostId}/agents`
      : `/api/sessions/${targetSess.id}/agents`
    try {
      const r = await api<{
        session_id?: string
        pane?: string
        workspace?: string
        acp_sid?: string
        transport?: 'acp' | 'terminal'
        tmux?: string
        tmux_session_id?: string
        tmux_socket?: string
        in_session?: boolean
        prompt_sent?: boolean
        prompt?: string
        worktree_path?: string
        worktree_branch?: string
        exited?: boolean
        exit_unknown?: boolean
        exit_abnormal?: boolean
        exit_code?: number
        instance_id?: string
        unconfirmed?: boolean
      }>('POST', launchEndpoint, { ...body, key: reqKey, intent_id: intentId }, { timeoutMs: 90000 })
      if (isStale()) return
      await finishLaunch(r, targetSess, snap.useDir, snap.useKind, snap.useResume, snap.useFork, {
        startAuthGen,
        label: snap.useLabel,
        first: snap.useFirst,
        placement: snap.usePlacement,
        reqKey,
      })
    } catch (err) {
      if (isStale()) return
      if (err instanceof ApiError && err.code === 'recent_uncertain') {
        keyFor.sig = ''
        const prevKey = typeof err.extra.key === 'string' ? err.extra.key : ''
        const prevWorkspace = typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
        const prevPane = typeof err.extra.pane === 'string' ? err.extra.pane.trim() : ''
        const prevStage = typeof err.extra.stage === 'string' ? err.extra.stage : ''
        setDupConfirmRec({
          sessionId: targetSess.id,
          dir: snap.useDir,
          kind: snap.useKind,
          key: prevKey,
          workspace: prevWorkspace || undefined,
          pane: prevPane || undefined,
          stage: prevStage || undefined,
          noPane: !prevPane && isPrePaneCreateStage(prevStage),
        })
        setError('')
        setBusy(false)
        submittingRef.current = false
        return
      }
      const errCode = err instanceof ApiError ? err.code : undefined
      const uncertain = isUncertainNewAgentError(errCode)
      if (!shouldPreserveNewAgentKey(err instanceof ApiError ? err : undefined)) {
        keyFor.sig = ''
      }
      if (!uncertain && err instanceof ApiError) {
        setActiveIntentId('')
        setPendingReqKey('')
        setPendingReqSig('')
        setLaunchRecovery(null)
        applyDefiniteError(err, snap.useDir)
        setBusy(false)
        submittingRef.current = false
        return
      }

      // Uncertain outcome: ask the gateway to reconcile strictly by the
      // server-recorded launch idempotency key — unless herdr timed out before
      // returning a pane ID, in which case /agents/check cannot match a pane.
      const errWorkspace = err instanceof ApiError && typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
      const errPane = err instanceof ApiError && typeof err.extra.pane === 'string' ? err.extra.pane.trim() : ''
      const errStage = err instanceof ApiError && typeof err.extra.stage === 'string' ? err.extra.stage : ''
      if (acpDirectHost || isPrePaneUnknownNewAgentError(err instanceof ApiError ? err : undefined)) {
        setUncertainRec({
          sessionId: targetSess.id,
          dir: snap.useDir,
          kind: snap.useKind,
          key: reqKey,
          workspace: errWorkspace || undefined,
          stage: errStage || undefined,
          noPane: true,
        })
        setError(t('newAgent.herdrCreateTimeout') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
        setBusy(false)
        submittingRef.current = false
        return
      }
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
        await finishLaunch(reconciled.result, targetSess, snap.useDir, snap.useKind, snap.useResume, snap.useFork, {
          fromCheck: true,
          startAuthGen,
          label: snap.useLabel,
          first: snap.useFirst,
          placement: snap.usePlacement,
        })
        return
      }
      if (reconciled.outcome === 'gone') {
        keyFor.sig = ''
        setUncertainRec(null)
        setDupConfirmRec(null)
        setActiveIntentId('')
        setPendingReqKey('')
        setPendingReqSig('')
        setLaunchRecovery(null)
        setError(t('newAgent.paneGone'))
        setBusy(false)
        submittingRef.current = false
        return
      }
      if (reconciled.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
          keyFor.sig = ''
        }
        setActiveIntentId('')
        setPendingReqKey('')
        setPendingReqSig('')
        setLaunchRecovery(null)
        applyDefiniteError({ code: reconciled.error, message: reconciled.message, extra: reconciled.extra ?? {} }, snap.useDir)
        setBusy(false)
        submittingRef.current = false
        return
      }

      // Preserve keyFor.sig / reqKey while the outcome is still uncertain so
      // clicking Start again sends the same idempotency key and replays the
      // server's original result instead of launching a duplicate.
      try {
        const intentSnap = await api<LaunchIntentStatusResponse>('GET', `/api/launch-intents/${encodeURIComponent(intentId)}`, undefined, {
          timeoutMs: 8000,
        })
        if (!isStale()) {
          const recUi = resolveLaunchIntentRecoveryUi(intentSnap)
          setLaunchRecovery(recUi)
          if (recUi.showReconcilingBanner && recUi.bannerKey) {
            setIntentLockMsg(t(recUi.bannerKey))
            setIntentLockResend(recUi.lockResend)
          }
        }
      } catch {
        // fallback to existing uncertain UI below
      }
      if (isStale()) return
      setUncertainRec({
        sessionId: targetSess.id,
        dir: snap.useDir,
        kind: snap.useKind,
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
      submittingRef.current = false
    }
  }

  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    void startSession()
  }

  const moveHistorySelection = (delta: number, moveDomFocus = false) => {
    if (!selectableHistoryItems.length) return
    const idx = resolvedPickedKey
      ? selectableHistoryItems.findIndex((o) => historyRowKey(o) === resolvedPickedKey)
      : -1
    const nextIdx =
      delta > 0
        ? idx < 0
          ? 0
          : Math.min(selectableHistoryItems.length - 1, idx + 1)
        : idx <= 0
          ? 0
          : idx - 1
    const nextItem = selectableHistoryItems[nextIdx]
    if (!nextItem) return
    selectHistoryItem(nextItem, false)
    const nextKey = historyRowKey(nextItem)
    requestAnimationFrame(() => {
      const el = rowRefs.current.get(nextKey)
      el?.scrollIntoView?.({ block: 'nearest' })
      if (moveDomFocus) el?.focus?.()
    })
  }

  const onSearchKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent?.isComposing || e.keyCode === 229) return
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      moveHistorySelection(1, false)
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      moveHistorySelection(-1, false)
    } else if (e.key === 'Enter') {
      if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) {
        e.preventDefault()
        return
      }
      e.preventDefault()
      const act = decideHistoryEnterAction({
        inSearchInput: true,
        query: searchQ,
        bodySearchDirty,
        hasSelected: !!picked,
        narrowListMode: isNarrow && historyView === 'list',
      })
      if (act === 'body_search') {
        flushListTimerRef.current?.()
        void runBodySearch(false)
      }
    }
  }

  const pickedRunning = picked ? matchRunningAgentSession(picked, running, runningOpenCodeDirs) : undefined
  const pickedDirMissing = !!(
    tab === 'resume' &&
    picked &&
    preview &&
    preview.found &&
    preview.id === picked.id &&
    preview.kind === picked.kind &&
    !preview.dir_exists
  )
  const pickedExactRunning = pickedRunning?.match === 'exact'
  const customModelInvalid = modelChoice === CUSTOM_MODEL && customModel.trim() !== '' && !isValidStartupModel(customModel)
  const pickedIsFreshBody =
    !!picked &&
    isSearchMode &&
    bodySearchSig === historyFilterSig &&
    dedupedBodyHits.some((h) => historyRowKey(h) === historyRowKey(picked))
  const pickedCanLaunch = !!picked && (historyListSynced || pickedIsFreshBody)
  const submitDisabled =
    intentLockResend ||
    busy ||
    waitingPreflight ||
    draftUploads.hasInFlight ||
    dictation.busy ||
    (!isAgyAcpLaunch && (terminalPending || terminalHostUnavailable)) ||
    !hasLaunchTarget ||
    acpTargetBlocked ||
    (!isAgyAcpLaunch && !!createKind && !!effectiveNewNameErr) ||
    (tab === 'new' && (!activeDir || noneInstalled || customModelInvalid || preflightBlocksSubmit)) ||
    (tab === 'resume' && (!picked || !activeDir || !pickedCanLaunch || (pickedDirMissing && !pickedExactRunning)))

  const hasOpenFormPopup = (): boolean => {
    const form = formRef.current
    if (!form) return false
    if (form.querySelector('[aria-haspopup][aria-expanded="true"]')) return true
    if (dirPickerOpen || wtPickerOpen || wtMenuOpen || hmPickerOpen || agyRunModePopOpen || !!corraldSetup || confirmDiscard || !!inlineInstallHost || !!histCtxMenu || !!viewingPic) return true
    return false
  }

  const onFormKeyDown = (e: KeyboardEvent<HTMLFormElement>) => {
    if (e.nativeEvent?.isComposing || e.keyCode === 229) {
      if (e.key === 'Enter') e.preventDefault()
      return
    }
    if (e.defaultPrevented) return
    const form = formRef.current
    const target = e.target instanceof Node ? e.target : null
    if (form && target && !form.contains(target)) return
    if (tab === 'resume' && !hasOpenFormPopup()) {
      const targetEl = target instanceof Element ? target : target?.parentElement ?? null
      const inTextControl = Boolean(
        targetEl?.closest?.('input, textarea, select, [contenteditable]:not([contenteditable="false"])'),
      )
      const rowBtn = targetEl?.closest?.('button.hist-row') as HTMLButtonElement | null
      if (!inTextControl && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
        if (!isNarrow || historyView === 'list') {
          e.preventDefault()
          moveHistorySelection(e.key === 'ArrowDown' ? 1 : -1, !!rowBtn)
          return
        }
      }
      if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey) {
        if (rowBtn || !isInteractiveEnterTarget(targetEl)) {
          const focusedKey = rowBtn ? rowBtn.getAttribute('data-row-key') : null
          const targetItem =
            (focusedKey ? selectableHistoryItems.find((item) => historyRowKey(item) === focusedKey) : null) ?? picked
          if (targetItem && !submitDisabled) {
            e.preventDefault()
            if (isNarrow && historyView === 'list') selectHistoryItem(targetItem, true)
            else void startSession(targetItem)
            return
          }
        } else if (targetEl?.closest?.('input')) {
          e.preventDefault()
          return
        }
      }
    }
    if (e.key !== 'Enter') return
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey) {
      if (tab !== 'new') return
      if (hasOpenFormPopup()) return
      const targetEl = target instanceof Element ? target : target?.parentElement ?? null
      if (targetEl?.closest?.('a[href], area[href], summary, [role="link"], [role="button"], [role="tab"]')) return
      e.preventDefault()
      if (!submitDisabled) void startSession()
    }
  }

  const displayDir = formatDisplayDir(dir, currentHost?.username)
  const buildRecentDirMenuItems = (): MenuItem[] => {
    const curNorm = normalizeLaunchDir(dir)
    const displayCounts = new Map<string, number>()
    for (const d of dirs) {
      const shown = formatDisplayDir(d, currentHost?.username)
      displayCounts.set(shown, (displayCounts.get(shown) ?? 0) + 1)
    }
    return dirs.map((d) => {
      const shortened = formatDisplayDir(d, currentHost?.username)
      // If two distinct paths shorten to the same display text (e.g. ~/repo and
      // /home/alice/repo when real $HOME is unknown), show the real path so they
      // stay distinguishable.
      const label = (displayCounts.get(shortened) ?? 0) > 1 ? d : shortened
      const isCurrent = normalizeLaunchDir(d) === curNorm
      return {
        label,
        icon: <Folder size={15} aria-hidden="true" />,
        trail: isCurrent ? <Check size={15} /> : undefined,
        onSelect: () => {
          setWtMenuOpen(false)
          pickDir(d)
        },
      }
    })
  }
  const hasAttachStrip = Boolean(
    draftUploads.items.length > 0 || attachedIn(first).length > 0 || (first.includes('[') && /\[(?:粘贴|Pasted) /.test(first)),
  )
  const canCreateMissingDir = Boolean(
    launchInfo?.preflight &&
      !launchInfo.preflight.preflight_failed &&
      !launchInfo.preflight.dir_ok &&
      launchInfo.preflight.dir_error === 'not_found' &&
      canBrowseRemote &&
      (() => {
        const cleaned = dir.trim().replace(/\/+$/, '')
        if (!cleaned || cleaned === '/' || cleaned === '~') return false
        const base = cleaned.slice(cleaned.lastIndexOf('/') + 1)
        return Boolean(base && base !== '.' && base !== '..')
      })(),
  )
  const handleCreateMissingDir = async () => {
    if (creatingDir || !canCreateMissingDir) return
    let cleaned = dir.trim().replace(/\/+$/, '')
    const needsHomeLookup = cleaned === '~' || cleaned.startsWith('~/')
    if (!needsHomeLookup && !cleaned.startsWith('/')) {
      cancelPendingStart()
      setDirPickerOpen(true)
      return
    }
    const targetHostId = browseHostId ?? activeHostId
    const useHostFilesApi = (preferHostBrowseApi && targetHostId > 0) || (!browseSessionId && targetHostId > 0)
    if (!useHostFilesApi && !browseSessionId) {
      cancelPendingStart()
      setDirPickerOpen(true)
      return
    }
    const sessionFilesId = browseSessionId ?? ''
    setCreatingDir(true)
    const startAuthGen = authGen()
    try {
      if (needsHomeLookup) {
        const preHome = (launchInfo?.preflight as { home?: string } | undefined)?.home?.trim()
        let remoteHome = preHome && preHome.startsWith('/') ? preHome.replace(/\/+$/, '') || '/' : ''
        if (!remoteHome) {
          const filesPath = useHostFilesApi
            ? `/api/hosts/${encodeURIComponent(String(targetHostId))}/files`
            : `/api/sessions/${encodeURIComponent(sessionFilesId)}/files`
          const res = await api<{ path?: string; dir?: string }>('GET', filesPath, undefined, { timeoutMs: 20000 })
          if (!mountedRef.current || authGen() !== startAuthGen) return
          const fetchedHome = (res?.path || res?.dir || '').trim()
          if (fetchedHome.startsWith('/')) {
            remoteHome = fetchedHome.replace(/\/+$/, '') || '/'
          }
        }
        if (!remoteHome) {
          cancelPendingStart()
          setDirPickerOpen(true)
          return
        }
        cleaned = cleaned === '~' ? remoteHome : `${remoteHome}/${cleaned.slice(2)}`.replace(/\/+/g, '/')
      }
      if (!cleaned.startsWith('/')) {
        cancelPendingStart()
        setDirPickerOpen(true)
        return
      }
      const slashIdx = cleaned.lastIndexOf('/')
      const parentDir = slashIdx <= 0 ? '/' : cleaned.slice(0, slashIdx)
      const baseName = cleaned.slice(slashIdx + 1)
      if (!baseName || baseName === '.' || baseName === '..') return
      const mkdirPath = useHostFilesApi
        ? `/api/hosts/${encodeURIComponent(String(targetHostId))}/files/mkdir`
        : `/api/sessions/${encodeURIComponent(sessionFilesId)}/files/mkdir`
      await api('POST', mkdirPath, { dir: parentDir, name: baseName }, { timeoutMs: 20000 })
      if (!mountedRef.current || authGen() !== startAuthGen) return
      setLaunchInfoRefreshTick((n) => n + 1)
    } catch (err) {
      if (!mountedRef.current || authGen() !== startAuthGen) return
      toast(t('newAgent.createDirFailed', { why: errorText(err) }), true)
    } finally {
      if (mountedRef.current) setCreatingDir(false)
    }
  }
  const handleFirstChange = (raw: string) => {
    cancelPendingStart()
    const next = needsPasteNormalize(raw) || raw.includes('\r') ? normalizeSendText(raw) : raw
    firstRef.current = next
    setFirst(next)
  }
  const handleFirstPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const files = extractClipboardFiles(e.clipboardData)
    if (files.length > 0) {
      e.preventDefault()
      cancelPendingStart()
      draftUploads.enqueue(files)
      return
    }
    const raw = e.clipboardData?.getData('text/plain') ?? ''
    if (!raw) return
    const text = normalizeSendText(raw)
    const fold =
      (text.split('\n').length > DRAFT_PASTE_LINES || text.length > DRAFT_PASTE_CHARS) && !attachedIn(text).length
    if (!fold && !needsPasteNormalize(raw)) return
    e.preventDefault()
    cancelPendingStart()
    const el = e.currentTarget
    const inserted = fold ? keepPaste(text, (n) => t('term.pasteLabel', { n, lines: text.split('\n').length })) : text
    const s = el.selectionStart
    const next = firstRef.current.slice(0, s) + inserted + firstRef.current.slice(el.selectionEnd)
    firstRef.current = next
    setFirst(next)
    requestAnimationFrame(() => {
      draftInputRef.current?.setSelectionRange(s + inserted.length, s + inserted.length)
    })
  }
  const handleFormPaste = (e: ClipboardEvent<HTMLFormElement>) => {
    if (tab !== 'new' || noneInstalled || busy) return
    const targetEl = e.target instanceof Element ? e.target : null
    if (targetEl?.closest?.('input, textarea, [contenteditable]:not([contenteditable="false"])')) return
    const files = extractClipboardFiles(e.clipboardData)
    if (files.length === 0) return
    e.preventDefault()
    cancelPendingStart()
    if (!isDraftComposer && !moreOpen) setMoreOpen(true)
    draftUploads.enqueue(files)
    requestAnimationFrame(() => draftInputRef.current?.focus())
  }
  const handleFirstKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent?.isComposing || e.keyCode === 229) return
    if (dictation.visible && isDictationShortcut(e)) {
      e.preventDefault()
      dictation.toggle()
      return
    }
    if (e.key === 'Escape' && dictation.handleEscape()) {
      e.preventDefault()
      e.stopPropagation()
      return
    }
    const act = decideDraftComposerEnterAction({
      isDraftComposer,
      isCoarsePointer,
      composerEnter,
      key: e.key,
      ctrlKey: e.ctrlKey,
      metaKey: e.metaKey,
      shiftKey: e.shiftKey,
      altKey: e.altKey,
      isComposing: Boolean(e.nativeEvent?.isComposing || e.keyCode === 229),
      dictationBusy: dictation.busy,
      hasText: first.trim().length > 0,
      submitDisabled: submitDisabled || intentLockResend,
    })
    if (act === 'submit') {
      e.preventDefault()
      e.stopPropagation()
      void startSession()
    } else if (act === 'block') {
      e.preventDefault()
      e.stopPropagation()
    }
  }
  const acceptsDrop = (dt: DataTransfer | null | undefined): boolean => {
    if (!dt || tab !== 'new' || noneInstalled || busy) return false
    if (hasCorralFileDrag(dt)) return true
    return Array.from(dt.types ?? []).includes('Files')
  }
  const handleDropDragEnter = (e: DragEvent<HTMLElement>) => {
    if (!acceptsDrop(e.dataTransfer)) return
    e.preventDefault()
    dragDepthRef.current++
    setIsFileDropping(true)
  }
  const handleDropDragOver = (e: DragEvent<HTMLElement>) => {
    if (!acceptsDrop(e.dataTransfer)) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'copy'
    if (!isFileDropping) setIsFileDropping(true)
  }
  const handleDropDragLeave = (e: DragEvent<HTMLElement>) => {
    if (dragDepthRef.current <= 0) return
    if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
      dragDepthRef.current = 0
      setIsFileDropping(false)
    } else {
      dragDepthRef.current = Math.max(0, dragDepthRef.current - 1)
      if (dragDepthRef.current === 0) setIsFileDropping(false)
    }
  }
  const handleDropFiles = (e: DragEvent<HTMLElement>) => {
    const dt = e.dataTransfer
    dragDepthRef.current = 0
    setIsFileDropping(false)
    if (!acceptsDrop(dt)) return
    e.preventDefault()
    e.stopPropagation()
    if (hasCorralFileDrag(dt)) {
      const payload = decodeCorralFileDrag(dt.getData(CORRAL_FILE_DRAG_MIME))
      if (!payload) return
      if (
        (payload.hostId !== undefined && activeHostId > 0 && payload.hostId !== activeHostId) ||
        (payload.hostId === undefined && sess?.id && payload.sessionId !== sess.id)
      ) {
        toast(t('files.dragCrossHostErr'), true)
        return
      }
      const cleanCwd = dir.trim().replace(/\/+$/, '')
      const relOrFull =
        cleanCwd && payload.fullPath.startsWith(cleanCwd + '/')
          ? payload.fullPath.slice(cleanCwd.length + 1)
          : payload.fullPath
      const quoted = kind === 'agy' && agyTransport !== 'acp' ? geminiPath(relOrFull) : shellPath(relOrFull)
      if (quoted) {
        cancelPendingStart()
        if (!isDraftComposer && !moreOpen) setMoreOpen(true)
        insertIntoFirst(quoted + ' ')
      }
      return
    }
    const files = [...(dt.files ?? [])]
    if (files.length > 0) {
      cancelPendingStart()
      if (!isDraftComposer && !moreOpen) setMoreOpen(true)
      draftUploads.enqueue(files)
    }
  }
  const handleOpenAttachment = (a: { path: string; image: boolean }) => {
    if (a.image) {
      setViewingPic(a.path)
    } else {
      void copyText(a.path).then((ok) => {
        if (ok) toast(t('convo.copiedPath'))
      })
    }
  }
  const renderPreflightDirWarn = () =>
    preflightDirWarn ? (
      <div className="new-agent-dir-err-row" role="status">
        <p className="err new-agent-field-err">{preflightDirWarn}</p>
        {canCreateMissingDir && (
          <span className="new-agent-dir-err-acts">
            <button
              type="button"
              className="btn btn-sm new-agent-dir-quick-btn"
              disabled={creatingDir || busy}
              onClick={() => void handleCreateMissingDir()}
            >
              <FolderPlus size={13} aria-hidden="true" />
              <span>{t(creatingDir ? 'newAgent.creatingDir' : 'newAgent.createDir')}</span>
            </button>
            <button
              type="button"
              className="btn btn-sm btn-ghost new-agent-dir-quick-btn"
              disabled={busy}
              onClick={() => {
                cancelPendingStart()
                setDirPickerOpen(true)
              }}
            >
              <span>{t('newAgent.browseDirShort')}</span>
            </button>
          </span>
        )}
      </div>
    ) : null
  const renderNoneInstalledBox = () => {
    const primaryGuide = AGENT_INSTALL_GUIDES[0]
    const secondaryGuides = AGENT_INSTALL_GUIDES.slice(1)
    return (
      <div ref={noneBoxRef} className="new-agent-none-box" role="status">
        <div className="new-agent-none-head">
          <div className="new-agent-none-lead">
            <p>{t(piInstalled ? 'newAgent.piOnlyInstalled' : 'newAgent.noneInstalled')}</p>
            <p className="hint">{t('newAgent.installOnServerHint')}</p>
          </div>
          <button
            ref={recheckAgentsBtnRef}
            type="button"
            className="btn btn-sm new-agent-none-recheck"
            disabled={!activeHostId}
            aria-disabled={recheckingAgents || !activeHostId || undefined}
            aria-busy={recheckingAgents || undefined}
            onClick={() => {
              if (recheckingAgents || !activeHostId) return
              void recheckHostAgents()
            }}
          >
            <RefreshCw size={13.5} className={recheckingAgents ? 'herdr-install-spin' : undefined} aria-hidden="true" />
            <span>{recheckingAgents ? t('hostCaps.checking') : t('newAgent.recheck')}</span>
          </button>
        </div>
        {recheckErr && (
          <p className="err" role="alert">
            {recheckErr}
          </p>
        )}
        <div className="access-tier-cmds">
          {primaryGuide && (
            <div className="access-tier-cmd">
              <span className="access-tier-cmd-label">{t(`newAgent.kind.${primaryGuide.kind}`)}</span>
              <div className="access-tier-cmd-box">
                <code>{primaryGuide.cmd}</code>
                <button
                  type="button"
                  className="btn access-tier-copy"
                  aria-label={copiedGuide === primaryGuide.kind ? t('common.copied') : t('common.copy')}
                  onClick={() => void copyGuideCmd(primaryGuide.kind, primaryGuide.cmd)}
                >
                  {copiedGuide === primaryGuide.kind ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                </button>
              </div>
            </div>
          )}
          {secondaryGuides.length > 0 && (
            <div className="new-agent-none-more-list">
              {secondaryGuides.map((g) => {
                const isExp = Boolean(expandedGuides[g.kind])
                return (
                  <div key={g.kind} className="new-agent-none-guide-item">
                    <button
                      type="button"
                      className="new-agent-none-guide-toggle"
                      aria-expanded={isExp}
                      onClick={() => setExpandedGuides((prev) => ({ ...prev, [g.kind]: !prev[g.kind] }))}
                    >
                      <ChevronDown size={13} className={'new-agent-none-guide-chev' + (isExp ? ' is-open' : '')} aria-hidden="true" />
                      <AgentGlyph program={g.kind} size={14} />
                      <span>{t(`newAgent.kind.${g.kind}`)}</span>
                    </button>
                    {isExp && (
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
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    )
  }
  const wtResolvedData = activeWtPopData ?? cachedWtList
  const wtExplicitNoRepo = Boolean(
    wtResolvedData && !wtResolvedData.repo && wtResolvedData.reason !== 'timeout' && wtResolvedData.reason !== 'oldgit',
  )
  const effectiveLinkedWtInfo = wtExplicitNoRepo ? null : linkedWtInfo
  const wtListSource = wtResolvedData?.repo ? wtResolvedData : null
  const mainWtEntry = wtListSource?.worktrees?.find((w) => w.main)
  const mainCheckoutPath = wtExplicitNoRepo
    ? ''
    : (wtListSource?.main_path || effectiveLinkedWtInfo?.mainPath || mainWtEntry?.path || '').trim()
  const isLinkedWt = !inWorktree && effectiveLinkedWtInfo?.worktree === true
  const isWtActive = inWorktree || isLinkedWt
  const wtTriggerLabel = inWorktree
    ? worktreeBranch.trim()
      ? `+ ${worktreeBranch.trim()}`
      : `+ ${t(isDraftComposer ? 'newAgent.wtInline.newWorktreeShort' : 'newAgent.wtInline.newShort')}`
    : isLinkedWt
      ? effectiveLinkedWtInfo?.branch?.trim() || formatShortDir(effectiveLinkedWtInfo?.path || dir)
      : mainWtEntry?.branch?.trim() || t(isDraftComposer ? 'newAgent.wtInline.mainCheckoutShort' : 'newAgent.wtInline.localShort')
  const showDraftBranchChip = (canWorktree || canBrowseRemote) && !(wtExplicitNoRepo && !inWorktree)
  const linkedWorktrees = activeWtPopData?.repo
    ? (activeWtPopData.worktrees ?? []).filter((w) => !w.main && !w.bare && !w.prunable)
    : []
  const curDirNorm = normalizeLaunchDir(dir)
  const wtPopNode = isDraftComposer && wtMenuOpen && wtPopPos && typeof document !== 'undefined' ? createPortal(
    <div
      ref={wtPopRef}
      className={'new-agent-wt-pop is-portaled term-vars ' + (isDark() ? 'dark' : 'light')}
      role="menu"
      aria-label={t('worktree.picker.title')}
      style={{
        left: wtPopPos.left,
        width: wtPopPos.width,
        maxHeight: wtPopPos.maxHeight,
        ...(wtPopPos.top !== undefined ? { top: wtPopPos.top } : {}),
        ...(wtPopPos.bottom !== undefined ? { bottom: wtPopPos.bottom } : {}),
      }}
    >
      <div className="new-agent-wt-pop-sec">
        <button
          id="new-agent-wt-opt-local"
          type="button"
          role="menuitemradio"
          aria-checked={!inWorktree && !isLinkedWt}
          className={'new-agent-wt-opt' + (!inWorktree && !isLinkedWt ? ' is-selected' : '')}
          onClick={() => {
            cancelPendingStart()
            setWorktree(false)
            setWorktreeBranch('')
            if (effectiveLinkedWtInfo?.worktree && mainCheckoutPath) {
              pickDir(mainCheckoutPath)
            }
            setWtMenuOpen(false)
          }}
        >
          <GitBranch size={14} className="new-agent-wt-opt-ic" aria-hidden="true" />
          <span className="new-agent-wt-opt-body">
            <span className="new-agent-wt-opt-title">{t('newAgent.wtInline.currentFolder')}</span>
            <span className="new-agent-wt-opt-sub">
              {mainWtEntry?.branch?.trim() || formatShortDir(mainCheckoutPath || dir)}
            </span>
          </span>
          {!inWorktree && !isLinkedWt && <Check size={14} className="new-agent-wt-opt-chk" aria-hidden="true" />}
        </button>
        {canWorktree && (
          <button
            id="new-agent-wt-opt-new"
            type="button"
            role="menuitemradio"
            aria-checked={inWorktree}
            className={'new-agent-wt-opt' + (inWorktree ? ' is-selected' : '')}
            onClick={() => {
              cancelPendingStart()
              setWorktree(true)
              if (effectiveLinkedWtInfo?.worktree && mainCheckoutPath) {
                pickDir(mainCheckoutPath)
              }
              if (!canCustomWorktreeBranch) {
                setWtMenuOpen(false)
              } else {
                requestAnimationFrame(() => wtBranchInputRef.current?.focus())
              }
            }}
          >
            <Plus size={14} className="new-agent-wt-opt-ic" aria-hidden="true" />
            <span className="new-agent-wt-opt-body">
              <span className="new-agent-wt-opt-title">{t('newAgent.worktreeShort')}</span>
            </span>
            {inWorktree && <Check size={14} className="new-agent-wt-opt-chk" aria-hidden="true" />}
          </button>
        )}
        {inWorktree && (
          <div className="new-agent-wt-pop-newcfg">
            <p className="hint">
              {t(
                isHerdrSess && (kind === 'agy' || kind === 'opencode' || kind === 'devin' || !!worktreeBranch.trim())
                  ? 'newAgent.worktreeHintHerdr'
                  : 'newAgent.worktreeHint',
                { agent: t(`newAgent.kind.${kind}`) },
              )}
            </p>
            {canCustomWorktreeBranch && (
              <label className="field new-agent-wt-branch">
                <span>{t('newAgent.worktreeBranch')}</span>
                <input
                  ref={wtBranchInputRef}
                  id="new-agent-wt-branch-input"
                  className="input"
                  value={worktreeBranch}
                  maxLength={120}
                  autoCapitalize="none"
                  autoCorrect="off"
                  spellCheck={false}
                  placeholder={t('newAgent.worktreeBranchHint')}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      e.preventDefault()
                      e.stopPropagation()
                      setWtMenuOpen(false)
                    }
                  }}
                  onChange={(e) => {
                    cancelPendingStart()
                    setWorktreeBranch(e.target.value)
                  }}
                />
              </label>
            )}
          </div>
        )}
      </div>

      {activeWtPopLoading ? (
        <div className="new-agent-wt-pop-sec new-agent-wt-pop-sep">
          <p className="new-agent-wt-pop-note">{t('common.loading')}</p>
        </div>
      ) : activeWtPopErr ? (
        <div className="new-agent-wt-pop-sec new-agent-wt-pop-sep">
          <p className="new-agent-wt-pop-note">{activeWtPopErr}</p>
        </div>
      ) : activeWtPopData && !activeWtPopData.repo ? (
        <div className="new-agent-wt-pop-sec new-agent-wt-pop-sep">
          <p className="new-agent-wt-pop-note">{t('worktree.err.norepo')}</p>
        </div>
      ) : linkedWorktrees.length > 0 ? (
        <div className="new-agent-wt-pop-sec new-agent-wt-pop-sep">
          <div className="new-agent-wt-pop-head">{t('newAgent.wtInline.existingHeading')}</div>
          <div className="new-agent-wt-pop-list">
            {linkedWorktrees.map((w) => {
              const selected = !inWorktree && normalizeLaunchDir(w.path) === curDirNorm
              const wTitle =
                w.branch?.trim() ||
                (w.detached && w.head ? t('worktree.detachedHead', { head: w.head.slice(0, 7) }) : formatShortDir(w.path))
              const wPath = formatDisplayDir(w.path, currentHost?.username)
              return (
                <button
                  key={w.path}
                  type="button"
                  role="menuitemradio"
                  aria-checked={selected}
                  className={'new-agent-wt-opt' + (selected ? ' is-selected' : '')}
                  title={w.path}
                  onClick={() => {
                    cancelPendingStart()
                    setWorktree(false)
                    setWorktreeBranch('')
                    pickDir(w.path)
                    setWtMenuOpen(false)
                  }}
                >
                  <GitFork size={13} className="new-agent-wt-opt-ic" aria-hidden="true" />
                  <span className="new-agent-wt-opt-body">
                    <span className="new-agent-wt-opt-title">{wTitle}</span>
                    <span className="new-agent-wt-opt-sub">{wPath}</span>
                  </span>
                  {selected && <Check size={14} className="new-agent-wt-opt-chk" aria-hidden="true" />}
                </button>
              )
            })}
          </div>
        </div>
      ) : null}

      <div className="new-agent-wt-pop-foot">
        <button
          id="new-agent-wt-manage-btn"
          type="button"
          className="new-agent-wt-manage"
          disabled={!canBrowseRemote || busy}
          onClick={() => {
            cancelPendingStart()
            setWtMenuOpen(false)
            setWtPickerOpen(true)
          }}
        >
          <GitFork size={13} aria-hidden="true" />
          <span>{t('newAgent.wtInline.manage')}</span>
        </button>
      </div>
    </div>,
    document.body,
  ) : null
  const crossHostDirSuggestNode = crossHostDirSuggest && crossHostDirSuggest.candidates.length > 0 && !busy ? (
    <div className="new-agent-dir-suggest" role="status">
      <span className="new-agent-dir-suggest-label">
        <Folder size={13} aria-hidden="true" />
        <span>{t('newAgent.dirSuggest.label')}</span>
      </span>
      {crossHostDirSuggest.candidates.length === 1 ? (
        <>
          <code className="new-agent-dir-suggest-path" title={crossHostDirSuggest.candidates[0]}>
            <bdi dir="ltr">{formatShortDir(crossHostDirSuggest.candidates[0])}</bdi>
          </code>
          <span className="new-agent-dir-suggest-acts">
            <button
              type="button"
              className="btn new-agent-dir-suggest-btn is-adopt"
              onClick={() => pickDir(crossHostDirSuggest.candidates[0])}
            >
              {t('newAgent.dirSuggest.adopt')}
            </button>
            <button
              type="button"
              className="btn btn-ghost new-agent-dir-suggest-btn"
              onClick={() => setCrossHostDirSuggest(null)}
            >
              {t('newAgent.dirSuggest.dismiss')}
            </button>
          </span>
        </>
      ) : (
        <div className="new-agent-dir-suggest-chips">
          {crossHostDirSuggest.candidates.map((cand) => (
            <button
              key={cand}
              type="button"
              className="new-agent-dir-suggest-chip"
              title={cand}
              onClick={() => pickDir(cand)}
            >
              <bdi dir="ltr">{formatShortDir(cand)}</bdi>
            </button>
          ))}
          <button
            type="button"
            className="btn btn-ghost new-agent-dir-suggest-btn"
            onClick={() => setCrossHostDirSuggest(null)}
          >
            {t('newAgent.dirSuggest.dismiss')}
          </button>
        </div>
      )}
    </div>
  ) : null
  const draftFolderChip = (
    <>
      <label htmlFor="new-agent-dir-input" className="sr-only">{t('newAgent.dir')}</label>
      <div className={'new-agent-draft-folder-chip' + (dirFocused ? ' is-focused' : '') + (preflightDirWarn ? ' is-invalid' : '')}>
        <button
          ref={browseDirBtn}
          type="button"
          className="new-agent-dir-browse"
          aria-label={t('newAgent.dirBrowse')}
          title={t('newAgent.dirBrowse')}
          disabled={!canBrowseRemote || busy}
          onClick={() => {
            cancelPendingStart()
            setDirPickerOpen(true)
          }}
        >
          <Folder size={13.5} aria-hidden="true" />
        </button>
        <div className="new-agent-dir-field">
          <input
            id="new-agent-dir-input"
            className={'input new-agent-dir-input' + (!dirFocused && displayDir ? ' is-masked' : '')}
            value={dir}
            title={dir.trim() || displayDir}
            aria-label={t('newAgent.dir')}
            data-touch-nofocus=""
            autoCapitalize="none"
            autoCorrect="off"
            spellCheck={false}
            disabled={busy}
            onFocus={() => setDirFocused(true)}
            onBlur={() => setDirFocused(false)}
            onChange={(e) => {
              setWtMenuOpen(false)
              pickDir(e.target.value)
            }}
          />
          {displayDir && (
            <span className={'new-agent-dir-display' + (dirFocused ? ' is-hidden' : '')} aria-hidden="true">
              <span className="new-agent-dir-display-text">
                <bdi dir="ltr">{displayDir}</bdi>
              </span>
            </span>
          )}
        </div>
        {dirs.length > 0 && (
          <Menu
            label={t('newAgent.dirRecent')}
            heading={t('newAgent.dirRecent')}
            items={buildRecentDirMenuItems}
            button={(open, toggle) => (
              <button
                type="button"
                className="new-agent-dir-recent"
                aria-label={t('newAgent.dirRecent')}
                title={t('newAgent.dirRecent')}
                aria-haspopup="menu"
                aria-expanded={open}
                disabled={busy}
                onClick={toggle}
              >
                <ChevronDown size={12.5} aria-hidden="true" />
              </button>
            )}
          />
        )}
      </div>
    </>
  )
  const draftWtChip = showDraftBranchChip ? (
    <div className="new-agent-draft-wt-wrap">
      <button
        ref={wtTriggerRef}
        id="new-agent-worktree-trigger"
        type="button"
        className={'new-agent-ghost-chip new-agent-dir-wt-trigger' + (isWtActive ? ' is-active' : '') + (wtMenuOpen ? ' is-open' : '')}
        aria-haspopup="menu"
        aria-expanded={wtMenuOpen}
        title={wtTriggerLabel}
        disabled={busy}
        onClick={() => setWtMenuOpen((v) => !v)}
      >
        {isLinkedWt ? (
          <GitFork size={13} aria-hidden="true" />
        ) : (
          <GitBranch size={13} aria-hidden="true" />
        )}
        <span className="new-agent-dir-wt-label">{wtTriggerLabel}</span>
        <ChevronDown size={12} aria-hidden="true" />
      </button>
      {wtPopNode}
    </div>
  ) : null
  const dirField = (
    <div className="field">
      <div className="new-agent-field-head">
        <label htmlFor="new-agent-dir-input">{t('newAgent.dir')}</label>
        {!isDraftComposer && (
          <button
            ref={wtPickerBtn}
            type="button"
            className="new-agent-label-link"
            disabled={!canBrowseRemote || busy}
            aria-label={t('worktree.picker.title')}
            title={t('worktree.picker.title')}
            onClick={() => {
              cancelPendingStart()
              setWtPickerOpen(true)
            }}
          >
            <GitFork size={13} aria-hidden="true" />
            <span>{t('newAgent.dirWorktree')}</span>
          </button>
        )}
      </div>
      <div className="new-agent-dir-wrap">
        <div className={'new-agent-dir-box' + (preflightDirWarn ? ' is-invalid' : '')}>
          <div className="new-agent-dir-field">
            <input
              id="new-agent-dir-input"
              className={'input new-agent-dir-input' + (!dirFocused && displayDir ? ' is-masked' : '')}
              value={dir}
              title={dir.trim() || displayDir}
              data-touch-nofocus=""
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              disabled={busy}
              onFocus={() => setDirFocused(true)}
              onBlur={() => setDirFocused(false)}
              onChange={(e) => {
                setWtMenuOpen(false)
                pickDir(e.target.value)
              }}
            />
            {!dirFocused && displayDir && (
              <span className="new-agent-dir-display" aria-hidden="true">
                <span className="new-agent-dir-display-text">
                  <bdi dir="ltr">{displayDir}</bdi>
                </span>
              </span>
            )}
          </div>
          {dirs.length > 0 && (
            <Menu
              label={t('newAgent.dirRecent')}
              heading={t('newAgent.dirRecent')}
              items={buildRecentDirMenuItems}
              button={(open, toggle) => (
                <button
                  type="button"
                  className="new-agent-dir-recent"
                  aria-label={t('newAgent.dirRecent')}
                  title={t('newAgent.dirRecent')}
                  aria-haspopup="menu"
                  aria-expanded={open}
                  disabled={busy}
                  onClick={toggle}
                >
                  <ChevronDown size={15} aria-hidden="true" />
                </button>
              )}
            />
          )}
          <button
            ref={browseDirBtn}
            type="button"
            className="new-agent-dir-browse"
            aria-label={t('newAgent.dirBrowse')}
            title={t('newAgent.dirBrowse')}
            disabled={!canBrowseRemote || busy}
            onClick={() => {
              cancelPendingStart()
              setDirPickerOpen(true)
            }}
          >
            <Folder size={16} aria-hidden="true" />
          </button>
        </div>
      </div>
      {crossHostDirSuggestNode}
      {renderPreflightDirWarn()}
      {parent && !preflightDirWarn && preflightBackendWarn && (
        <p className="err new-agent-field-err" role="status">
          {preflightBackendWarn}
        </p>
      )}
    </div>
  )
  const markKindPickedManually = (k: Kind) => {
    pinnedInitialKindRef.current = false
    setPinnedInitialKind(null)
    const targetHostId = activeHostId || -1
    manualKindByHostRef.current[targetHostId] = k
    setManualKindByHost((prev) => (prev[targetHostId] === k ? prev : { ...prev, [targetHostId]: k }))
  }
  const selectKind = (k: Kind) => {
    cancelPendingStart()
    markKindPickedManually(k)
    setKind(k)
  }
  const onKindKey = (e: KeyboardEvent<HTMLButtonElement>, idx: number) => {
    if (!visibleKinds.length) return
    if (e.nativeEvent?.isComposing || e.keyCode === 229) return
    if (e.key === 'Enter' && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey) {
      e.preventDefault()
      if (!submitDisabled) void startSession()
      return
    }
    if (!e.ctrlKey && !e.metaKey && !e.altKey && /^[1-5]$/.test(e.key)) {
      const digitIdx = Number(e.key) - 1
      if (digitIdx < visibleKinds.length) {
        e.preventDefault()
        selectKind(visibleKinds[digitIdx])
        kindRefs.current[digitIdx]?.focus()
      }
      return
    }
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
      <span className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.kind')}</span>
      {noneInstalled ? (
        renderNoneInstalledBox()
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
            const kindLabel = t(`newAgent.kind.${k}`)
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
                title={unchecked ? `${kindLabel} · ${t('newAgent.kindUnchecked')}` : kindLabel}
                onClick={() => selectKind(k)}
                onKeyDown={(e) => onKindKey(e, idx)}
              >
                <AgentGlyph program={k} size={20} />
                <span className="new-agent-kind-name">{kindLabel}</span>
                {unchecked && (
                  <>
                    <span className="new-agent-kind-unchecked" aria-hidden="true">?</span>
                    <span className="sr-only"> ({t('newAgent.kindUnchecked')})</span>
                  </>
                )}
              </button>
            )
          })}
        </div>
      )}
      {!noneInstalled && (preflightKindMissing || preflightBlockedKind) && (
        <p className="err new-agent-field-err" role="status">
          {t('newAgent.kindNotInstalled', { agent: t(`newAgent.kind.${preflightKindMissing ? kind : preflightBlockedKind!}`) })}
        </p>
      )}
    </div>
  )
  const refreshModelList = async () => {
    if (!sessId || refreshingModels || !canRefreshModels) return
    const reqKind = kind
    const flightKey = agentModelFlightKey(sessHostId, sessId, reqKind)
    if (agentModelFlights.has(flightKey)) return
    const seq = ++modelReqSeq.current
    const hadList = cachedModels.length > 0
    setRefreshingModels(true)
    if (!hadList) setFetchingModels(true)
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
      if (r.refreshed === false) {
        if (!hadList) {
          setCachedModels(list)
          setModelSource(r.source ?? (list.length > 0 ? 'detected' : 'none'))
        }
        setCanRefreshModels(!!r.can_refresh || true)
        setRefreshNotice(t(modelRefreshErrorKey(reqKind, r.refresh_error)))
      } else {
        if (list.length > 0 || !hadList) {
          setCachedModels(list)
          setModelSource(r.source ?? (list.length > 0 ? 'detected' : 'none'))
        }
        setCanRefreshModels(!!r.can_refresh)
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

  const loadHarnessCatalog = (targetKind: Kind, opts?: { forceRefresh?: boolean }) => {
    if (!sessId || !agentSupportsStartupModel(targetKind)) return
    const key = `${sessId}|${sessHostId}|${targetKind}`
    const existing = hmCatalogsRef.current[key]
    if (!opts?.forceRefresh && existing && (existing.loading || existing.refreshing || existing.models.length > 0 || existing.source !== 'none')) {
      return
    }
    if (targetKind === kind && opts?.forceRefresh) {
      if (modelLoadFailed) setModelRetryTick((n) => n + 1)
      else void refreshModelList()
      return
    }
    const flightKey = agentModelFlightKey(sessHostId, sessId, targetKind)
    const startAuthGen = authGen()
    const isFresh = () => mountedRef.current && authGen() === startAuthGen

    if (opts?.forceRefresh) {
      if (agentModelFlights.has(flightKey)) return
      const hadList = (existing?.models.length ?? 0) > 0
      updateHmCatalog(key, { refreshing: true, loading: !hadList, failed: false, notice: '' })
      const p = agentModelFlights.run(flightKey, () =>
        api<AgentModelsResponse>(
          'GET',
          `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(targetKind)}&refresh=1`,
        ),
      )
      void p
        .then((r) => {
          if (!isFresh()) return
          const list = Array.isArray(r.models) ? r.models : []
          const src: ModelListSource = r.source ?? (list.length > 0 ? 'detected' : 'none')
          if (r.refreshed === false) {
            const notice = t(modelRefreshErrorKey(targetKind, r.refresh_error))
            updateHmCatalog(key, {
              ...(hadList ? {} : { models: list, source: src }),
              canRefresh: !!r.can_refresh || true,
              failed: false,
              notice,
            })
          } else {
            updateHmCatalog(key, {
              ...(list.length > 0 || !hadList ? { models: list, source: src } : {}),
              canRefresh: !!r.can_refresh,
              failed: false,
              notice: '',
            })
          }
        })
        .catch((err) => {
          if (!isFresh()) return
          const code = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted') ? 'timeout' : undefined
          updateHmCatalog(key, { notice: t(modelRefreshErrorKey(targetKind, code)) })
        })
        .finally(() => {
          if (!isFresh()) return
          updateHmCatalog(key, { loading: false, refreshing: false })
        })
      return
    }

    updateHmCatalog(key, { loading: true, failed: false, notice: '' })
    void api<AgentModelsResponse>('GET', `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(targetKind)}`)
      .then((r) => {
        if (!isFresh()) return
        const list = Array.isArray(r.models) ? r.models : []
        const src: ModelListSource = r.source ?? (list.length > 0 ? 'detected' : 'none')
        const canRef = !!r.can_refresh
        updateHmCatalog(key, { models: list, source: src, canRefresh: canRef, failed: false, notice: '', loading: false })
        const needInitial = shouldAutoFetchAgentModels(targetKind) && canRef && (src === 'none' || src === 'fallback')
        const needStale =
          shouldAutoFetchAgentModels(targetKind) &&
          canRef &&
          src === 'detected' &&
          isAgentModelCacheStale(r) &&
          !wasModelAutoRefreshed(flightKey)
        if (needInitial || needStale) {
          if (needStale) markModelAutoRefreshed(flightKey)
          const runBg = list.length > 0
          updateHmCatalog(key, { refreshing: true, loading: !runBg })
          const p = agentModelFlights.run(flightKey, () =>
            api<AgentModelsResponse>(
              'GET',
              `/api/sessions/${sessId}/agent-models?kind=${encodeURIComponent(targetKind)}&refresh=1`,
            ),
          )
          void p
            .then((rr) => {
              if (!isFresh()) return
              const nl = Array.isArray(rr.models) ? rr.models : []
              const ns: ModelListSource = rr.source ?? (nl.length > 0 ? 'detected' : 'none')
              if (rr.refreshed === false) {
                updateHmCatalog(key, {
                  ...(!runBg ? { models: nl, source: ns } : {}),
                  canRefresh: !!rr.can_refresh || true,
                  notice: t(modelRefreshErrorKey(targetKind, rr.refresh_error)),
                })
              } else {
                updateHmCatalog(key, {
                  ...(!runBg || nl.length > 0 ? { models: nl, source: ns } : {}),
                  canRefresh: !!rr.can_refresh,
                  notice: '',
                })
              }
            })
            .catch(() => {})
            .finally(() => {
              if (isFresh()) updateHmCatalog(key, { loading: false, refreshing: false })
            })
        }
      })
      .catch((err) => {
        if (!isFresh()) return
        const isTimeout = err instanceof ApiError && (err.code === 'timeout' || err.code === 'aborted')
        const isBusy = err instanceof ApiError && err.code === 'ssh_channels_busy'
        updateHmCatalog(key, {
          models: [],
          source: 'none',
          canRefresh: false,
          failed: true,
          loading: false,
          refreshing: false,
          notice: t(isTimeout ? 'newAgent.modelLoadTimeout' : isBusy ? 'newAgent.modelRefreshBusy' : 'newAgent.modelLoadFailed'),
        })
      })
  }

  const hmCatalogsByKind: Partial<Record<Kind, HarnessModelCatalogEntry>> = {}
  for (const k of STARTABLE_AGENT_KINDS) {
    if (k === kind) {
      hmCatalogsByKind[k] = {
        models: cachedModels,
        source: modelSource,
        canRefresh: canRefreshModels,
        loading: fetchingModels,
        refreshing: refreshingModels,
        failed: modelLoadFailed,
        notice: refreshNotice,
      }
    } else {
      const entry = hmCatalogs[`${sessId}|${sessHostId}|${k}`]
      if (entry) hmCatalogsByKind[k] = entry
    }
  }

  const handlePickerCommit = (next: { kind: Kind; modelChoice: string; customModel?: string }) => {
    cancelPendingStart()
    const nextKind = next.kind
    const nextModel = next.modelChoice
    const nextCustom = nextModel === CUSTOM_MODEL ? (next.customModel ?? customModel) : ''
    markKindPickedManually(nextKind)
    const nextTargetKey = `${sessId}|${sessHostId}|${nextKind}`
    const nextEntry = hmCatalogsRef.current[nextTargetKey]
    const nextModels = nextKind === kind ? cachedModels : (nextEntry?.models ?? [])
    const nextHostLaunchModel = launchInfo?.models?.[nextKind]
    if (nextKind !== kind) {
      preserveModelOnKindCommitRef.current = { hostId: sessHostId, sessId, kind: nextKind }
      setKind(nextKind)
      if (nextEntry && nextEntry.models.length > 0) {
        setCachedModels(nextEntry.models)
        setModelSource(nextEntry.source)
        setCanRefreshModels(nextEntry.canRefresh)
        setModelLoadFailed(nextEntry.failed)
        setRefreshNotice(nextEntry.notice)
      }
    }
    setModelChoice(nextModel)
    setCustomModel(nextCustom)
    const nextEffState = resolveEffortState({
      kind: nextKind,
      modelChoice: nextModel,
      isCustom: nextModel === CUSTOM_MODEL,
      cachedModels: nextModels,
      hostModelRaw: (nextHostLaunchModel?.model ?? '').trim(),
      hostEffortRaw: (nextHostLaunchModel?.effort ?? '').trim(),
      hostLaunchInfo: nextHostLaunchModel,
      customModelRaw: nextCustom,
    })
    if (
      effortChoice !== '' &&
      (nextEffState.disabled || !nextEffState.visible || !nextEffState.efforts.some((e) => e.level === effortChoice))
    ) {
      setEffortChoice('')
    }
  }

  const selectedModelItem =
    modelChoice && modelChoice !== CUSTOM_MODEL ? cachedModels.find((m) => m.value === modelChoice) ?? null : null
  const matchedHostChoice = effortState.matchedHost?.choice ?? null
  const hostModelIsValid =
    !!hostConfigModelRaw &&
    hostConfigModelRaw.toLowerCase() !== 'default' &&
    hostConfigModelRaw.toLowerCase() !== 'auto'
  const hostModelDisplay =
    kind === 'claude'
      ? hostModelIsValid
        ? (() => {
            const fmt = formatClaudeModelDisplay(hostConfigModelRaw)
            if (fmt !== hostConfigModelRaw) return fmt
            return matchedHostChoice ? matchedHostChoice.label || matchedHostChoice.value : hostConfigModelRaw
          })()
        : ''
      : matchedHostChoice
        ? kind === 'opencode'
          ? openCodeDisplayModelName(matchedHostChoice)
          : matchedHostChoice.label || matchedHostChoice.value
        : hostModelIsValid
          ? hostConfigModelRaw
          : ''
  const hostModelIconArg =
    kind === 'claude'
      ? hostConfigModelRaw
      : matchedHostChoice
        ? matchedHostChoice.value
        : hostConfigModelRaw
  const hostModelFromEnv = hostLaunchModel?.source === 'env' || (kind === 'claude' && !!hostLaunchModel?.model_env)
  const hostModelOriginLabel = !hostModelDisplay
    ? ''
    : hostModelFromEnv
      ? t('newAgent.fromEnvVar')
      : hostLaunchModel?.source === 'default'
        ? t('newAgent.fromAgentDefault', { agent: t(`newAgent.kind.${kind}`) })
        : hostLaunchModel?.source === 'recent'
          ? t('newAgent.fromLastUsed')
          : t('newAgent.fromHostConfig')
  const hostModelTooltip = (() => {
    if (!hostModelDisplay) return undefined
    const rawSuffix = hostConfigModelRaw && hostConfigModelRaw !== hostModelDisplay ? ` (${hostConfigModelRaw})` : ''
    if (kind === 'claude' && hostLaunchModel?.model_env) {
      return `${hostModelDisplay}${rawSuffix} — ${t('newAgent.fromEnvVarNamed', { name: hostLaunchModel.model_env })}`
    }
    return `${hostModelDisplay}${rawSuffix} — ${hostModelOriginLabel}`
  })()
  const selectedModelDisplay = selectedModelItem
    ? kind === 'opencode'
      ? openCodeDisplayModelName(selectedModelItem)
      : selectedModelItem.label || selectedModelItem.value
    : modelChoice
  const selectedAliasMap =
    kind === 'claude' && modelChoice !== '' && modelChoice !== CUSTOM_MODEL
      ? resolveClaudeAliasModel(modelChoice, hostLaunchModel?.alias_models, hostLaunchModel?.alias_targets)
      : null
  const selectedAliasMapped = !!selectedAliasMap?.mappedByEnv
  const selectedAliasActualDisplay = selectedAliasMapped ? formatClaudeModelDisplay(selectedAliasMap!.actualModel) : ''
  const selectedAliasRunsLabel = selectedAliasMapped
    ? t('newAgent.modelRunsActual', { model: selectedAliasActualDisplay })
    : ''
  const selectedModelIconArg = selectedAliasMapped
    ? selectedAliasMap!.actualModel
    : selectedModelItem
      ? selectedModelItem.value
      : modelChoice
  const selectedModelIconDesc = selectedAliasMapped ? selectedAliasActualDisplay : selectedModelDisplay

  const selectModelValue = (v: string) => {
    cancelPendingStart()
    if (v !== '') markKindPickedManually(kind)
    setModelChoice(v)
    if (v === CUSTOM_MODEL) {
      requestAnimationFrame(() => customModelInput.current?.focus())
    } else {
      setCustomModel('')
    }
    const nextEffState = resolveEffortState({
      kind,
      modelChoice: v,
      isCustom: v === CUSTOM_MODEL,
      cachedModels,
      hostModelRaw: hostConfigModelRaw,
      hostEffortRaw: hostConfigEffortRaw,
      hostLaunchInfo: hostLaunchModel,
      customModelRaw: v === CUSTOM_MODEL ? customModel : '',
    })
    if (effortChoice !== '' && (nextEffState.disabled || !nextEffState.visible || !nextEffState.efforts.some((e) => e.level === effortChoice))) {
      setEffortChoice('')
    }
  }

  const modelListboxOptions: ListboxOption<string>[] = (() => {
    const opts: ListboxOption<string>[] = [
      {
        value: '',
        text: hostModelDisplay ? `${hostModelDisplay} ${hostModelOriginLabel}` : t('newAgent.modelDefault'),
        title: hostModelTooltip,
        searchText: `${hostConfigModelRaw} ${hostModelDisplay} ${hostLaunchModel?.model_env ?? ''} ${t('newAgent.modelDefault')} ${hostModelOriginLabel}`,
        render: (
          <span className="new-agent-picker-row">
            <ModelGlyph model={hostModelDisplay ? hostModelIconArg : undefined} desc={hostModelDisplay || undefined} size={15} />
            <span className="new-agent-picker-name">{hostModelDisplay || t('newAgent.modelDefault')}</span>
            {hostModelDisplay && hostModelOriginLabel && <span className="new-agent-picker-meta">{hostModelOriginLabel}</span>}
          </span>
        ),
      },
    ]

    if (cachedModels.length > 0) {
      if (kind === 'opencode') {
        const grouped: { key: string; title: string; items: CachedModelChoice[] }[] = []
        const byKey = new Map<string, { key: string; title: string; items: CachedModelChoice[] }>()
        const ungrouped: CachedModelChoice[] = []
        for (const m of cachedModels) {
          const info = openCodeGroupInfo(m.value)
          if (!info) {
            ungrouped.push(m)
            continue
          }
          let g = byKey.get(info.key)
          if (!g) {
            g = { key: info.key, title: info.title, items: [] }
            byKey.set(info.key, g)
            grouped.push(g)
          }
          g.items.push(m)
        }
        let firstGroup = true
        for (const g of grouped) {
          g.items.forEach((m, idx) => {
            const display = openCodeDisplayModelName(m)
            opts.push({
              value: m.value,
              text: display,
              title: m.value,
              searchText: `${m.value} ${m.desc ?? ''} ${g.title} ${g.key}`,
              group: g.title,
              groupKey: g.key,
              separator: firstGroup && idx === 0,
              render: (
                <span className="new-agent-picker-row">
                  <ModelGlyph model={m.value} desc={display} size={15} />
                  <span className="new-agent-picker-name">{display}</span>
                </span>
              ),
            })
          })
          firstGroup = false
        }
        ungrouped.forEach((m, idx) => {
          const display = m.label || m.value
          opts.push({
            value: m.value,
            text: display,
            title: m.value,
            searchText: `${m.value} ${m.desc ?? ''}`,
            separator: firstGroup && idx === 0,
            render: (
              <span className="new-agent-picker-row">
                <ModelGlyph model={m.value} desc={display} size={15} />
                <span className="new-agent-picker-name">{display}</span>
              </span>
            ),
          })
        })
      } else {
        const fallbackGroup = modelSource === 'fallback' ? t('newAgent.modelSourceFallback') : undefined
        cachedModels.forEach((m, idx) => {
          const display = m.label || m.value
          const autoNote = kind === 'devin' && m.value.toLowerCase() === 'adaptive' ? t('newAgent.modelAutoSelect') : ''
          const aliasMap = kind === 'claude' ? resolveClaudeAliasModel(m.value, hostLaunchModel?.alias_models, hostLaunchModel?.alias_targets) : null
          const isMapped = !!aliasMap?.mappedByEnv
          const actualDisp = isMapped ? formatClaudeModelDisplay(aliasMap!.actualModel) : ''
          const runsNote = isMapped ? t('newAgent.modelRunsActual', { model: actualDisp }) : ''
          const metaNote = runsNote || autoNote
          const optTitle = isMapped
            ? `${display} — ${t('newAgent.modelRunsActual', { model: aliasMap!.actualModel })} (${aliasMap!.envVar})`
            : m.label && m.label !== m.value
              ? `${m.label} (${m.value})`
              : display
          opts.push({
            value: m.value,
            text: isMapped ? `${display} ${runsNote}` : display,
            title: optTitle,
            searchText: `${m.value} ${m.desc ?? ''} ${(m.aliases ?? []).join(' ')}${isMapped ? ` ${aliasMap!.actualModel} ${actualDisp} ${aliasMap!.envVar ?? ''}` : ''}`,
            group: fallbackGroup,
            groupKey: fallbackGroup ? 'fallback' : undefined,
            separator: idx === 0,
            render: (
              <span className={'new-agent-picker-row' + (isMapped ? ' has-alias-map' : '')}>
                <ModelGlyph
                  model={isMapped ? aliasMap!.actualModel : display}
                  desc={isMapped ? actualDisp : m.value}
                  size={15}
                />
                <span className="new-agent-picker-name">{display}</span>
                {metaNote && <span className="new-agent-picker-meta">{metaNote}</span>}
              </span>
            ),
          })
        })
      }
    }

    opts.push({
      value: CUSTOM_MODEL,
      text: t('newAgent.modelCustom'),
      separator: true,
      render: (
        <span className="new-agent-picker-row">
          <ModelGlyph size={15} />
          <span className="new-agent-picker-name">{t('newAgent.modelCustom')}</span>
        </span>
      ),
    })
    return opts
  })()

  const effortDefaultOriginLabel =
    effortState.defaultOrigin === 'env'
      ? t('newAgent.fromEnvVar')
      : effortState.defaultOrigin === 'host'
        ? t('newAgent.fromHostConfig')
        : effortState.defaultOrigin === 'model'
          ? t('newAgent.effortModelDefault')
          : effortState.defaultOrigin === 'default'
            ? t('newAgent.fromAgentDefault', { agent: t(`newAgent.kind.${kind}`) })
            : effortState.defaultOrigin === 'recent'
              ? t('newAgent.fromLastUsed')
              : ''
  const effortDefaultDisplay = effortState.defaultEffort
    ? effortName(effortState.defaultEffort)
    : t(modelChoice === '' || effortState.followHostFallback ? 'newAgent.modelDefault' : 'newAgent.effortModelDefault')
  const effortDefaultTooltip = (() => {
    if (effortState.defaultOrigin === 'env' && effortState.defaultEnvVar) {
      return `${effortDefaultDisplay} — ${t('newAgent.fromEnvVarNamed', { name: effortState.defaultEnvVar })}`
    }
    if (effortDefaultOriginLabel) {
      return `${effortDefaultDisplay} — ${effortDefaultOriginLabel}`
    }
    return undefined
  })()

  const effortListboxOptions: ListboxOption<string>[] = (() => {
    const opts: ListboxOption<string>[] = [
      {
        value: '',
        text: effortDefaultOriginLabel ? `${effortDefaultDisplay} ${effortDefaultOriginLabel}` : effortDefaultDisplay,
        title: effortDefaultTooltip,
        render: (
          <span className="new-agent-picker-row is-effort">
            <span className="new-agent-picker-name">{effortDefaultDisplay}</span>
            {effortDefaultOriginLabel && <span className="new-agent-picker-meta">{effortDefaultOriginLabel}</span>}
          </span>
        ),
      },
    ]
    effortState.efforts.forEach((e, idx) => {
      const lbl = effortName(e.level)
      opts.push({
        value: e.level,
        text: lbl,
        separator: idx === 0,
        render: (
          <span className="new-agent-picker-row is-effort">
            <span className="new-agent-picker-name">{lbl}</span>
          </span>
        ),
      })
    })
    return opts
  })()

  const effortDisabledReasonText =
    effortState.disabledReason === 'unmatched_host'
      ? t('newAgent.effortUnmatchedHost')
      : effortState.disabledReason === 'needs_model'
        ? t('newAgent.effortNeedsModel')
        : ''

  const modelTriggerTitle =
    modelChoice === ''
      ? hostModelTooltip
      : modelChoice === CUSTOM_MODEL
        ? customModel.trim() || undefined
        : selectedAliasMapped
          ? `${selectedModelDisplay} — ${t('newAgent.modelRunsActual', { model: selectedAliasMap!.actualModel })} (${selectedAliasMap!.envVar})`
          : selectedModelItem && selectedModelItem.label && selectedModelItem.label !== selectedModelItem.value
            ? `${selectedModelDisplay} (${selectedModelItem.value})`
            : selectedModelDisplay || undefined

  const effortTriggerTitle =
    effortDisabledReasonText ||
    (effortChoice !== '' ? effortName(effortChoice) : effortDefaultTooltip)

  const modelTriggerContent =
    fetchingModels && modelChoice === '' && cachedModels.length === 0 ? (
      <span className="new-agent-model-val">
        <RotateCw size={14} className="spin new-agent-model-spin" aria-hidden="true" />
        <span className="new-agent-model-val-text">{t('newAgent.modelFetching')}</span>
      </span>
    ) : modelChoice === '' ? (
      <span className="new-agent-model-val">
        {isDraftComposer ? (
          <ModelGlyph model={hostModelIconArg} desc={hostModelDisplay} size={15} />
        ) : (
          hostModelDisplay && <ModelGlyph model={hostModelIconArg} desc={hostModelDisplay} size={16} />
        )}
        <span className="new-agent-model-val-text">
          {hostModelDisplay || t(isDraftComposer ? 'newAgent.draftModelDefault' : 'newAgent.modelDefault')}
        </span>
        {hostModelDisplay && hostModelOriginLabel && <span className="new-agent-model-origin">{hostModelOriginLabel}</span>}
      </span>
    ) : modelChoice === CUSTOM_MODEL ? (
      <span className="new-agent-model-val">
        <ModelGlyph model={customModel.trim() || undefined} size={16} />
        <span className="new-agent-model-val-text">{customModel.trim() || t('newAgent.modelCustom')}</span>
      </span>
    ) : (
      <span className={'new-agent-model-val' + (selectedAliasMapped ? ' is-alias-mapped' : '')}>
        <ModelGlyph model={selectedModelIconArg} desc={selectedModelIconDesc} size={16} />
        <span className="new-agent-model-val-text">{selectedModelDisplay}</span>
        {selectedAliasRunsLabel && <span className="new-agent-model-alias-target">{selectedAliasRunsLabel}</span>}
      </span>
    )

  const effortTriggerContent = effortState.disabled ? (
    <span className="new-agent-effort-val">
      {isDraftComposer && <Gauge size={13} className="new-agent-trigger-ic" aria-hidden="true" />}
      <span className="new-agent-model-val-text">
        {effortState.disabledReason === 'unsupported'
          ? t('newAgent.effortUnsupported')
          : t('newAgent.effortPickModelFirst')}
      </span>
    </span>
  ) : effortChoice !== '' ? (
    <span className="new-agent-effort-val">
      {isDraftComposer && <Gauge size={13} className="new-agent-trigger-ic" aria-hidden="true" />}
      <span className="new-agent-model-val-text">{effortName(effortChoice)}</span>
    </span>
  ) : (
    <span className="new-agent-effort-val">
      {isDraftComposer && <Gauge size={13} className="new-agent-trigger-ic" aria-hidden="true" />}
      <span className="new-agent-model-val-text">
        {isDraftComposer && !effortState.defaultEffort ? t('newAgent.draftEffortDefault') : effortDefaultDisplay}
      </span>
      {effortDefaultOriginLabel && <span className="new-agent-model-origin">{effortDefaultOriginLabel}</span>}
    </span>
  )

  const modelRefreshLabel = t(
    refreshingModels || fetchingModels
      ? 'newAgent.modelRefreshing'
      : modelLoadFailed
        ? 'newAgent.modelRetry'
        : 'newAgent.modelRefresh',
  )
  const triggerModelRetryOrRefresh = () => {
    if (modelLoadFailed) {
      setModelRetryTick((n) => n + 1)
    } else {
      void refreshModelList()
    }
  }
  const cliDraftCaps = getCliDraftCapabilities(kind)
  const showEffortStatic = !isDraftComposer && cliDraftCaps.effortDisplay === 'tool_default'
  const modelRefreshBtn = (canRefreshModels || modelLoadFailed) ? (
    <button
      type="button"
      className="new-agent-model-refresh"
      aria-label={modelRefreshLabel}
      title={modelRefreshLabel}
      disabled={refreshingModels || fetchingModels || busy}
      onClick={triggerModelRetryOrRefresh}
    >
      <RotateCw size={13} className={refreshingModels || fetchingModels ? 'spin' : undefined} aria-hidden="true" />
    </button>
  ) : null
  const modelRefreshNoticeNode = refreshNotice ? (
    <p className="hint new-agent-model-notice" role="status">
      <span>{refreshNotice}</span>
      {(canRefreshModels || modelLoadFailed) && !refreshingModels && !fetchingModels && !busy && (
        <button
          type="button"
          className="new-agent-model-retry-link"
          onClick={triggerModelRetryOrRefresh}
        >
          {t('newAgent.modelRetry')}
        </button>
      )}
    </p>
  ) : null
  const modelField = !noneInstalled ? (
    agentSupportsStartupModel(kind) ? (
      <div className="field new-agent-model">
        <div className={'new-agent-model-row' + (effortState.visible || showEffortStatic ? ' has-effort' : '')}>
          <div className="new-agent-model-col">
            <div className="new-agent-field-head">
              <span id="new-agent-model-label" className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.model')}</span>
              {!isDraftComposer && modelRefreshBtn}
            </div>
            <ListboxSelect
              id="new-agent-model-select"
              label={t('newAgent.model')}
              labelledBy="new-agent-model-label"
              title={modelTriggerTitle}
              value={modelChoice}
              options={modelListboxOptions}
              triggerContent={modelTriggerContent}
              disabled={busy}
              className="new-agent-model-trigger"
              popClassName="new-agent-model-pop"
              popMinWidth={340}
              searchable={cachedModels.length > 10}
              searchPlaceholder={t('convo.modelSearch')}
              emptyText={t('newAgent.modelNoMatch')}
              onChange={selectModelValue}
            />
            {isDraftComposer && modelRefreshBtn}
          </div>
          {effortState.visible ? (
            <div className="new-agent-effort-col">
              <div className="new-agent-field-head">
                <span id="new-agent-effort-label" className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.effort')}</span>
              </div>
              <ListboxSelect
                id="new-agent-effort-select"
                label={t('newAgent.effort')}
                labelledBy="new-agent-effort-label"
                describedBy={effortDisabledReasonText ? 'new-agent-effort-hint' : undefined}
                title={effortTriggerTitle}
                value={effortChoice}
                options={effortListboxOptions}
                triggerContent={effortTriggerContent}
                disabled={busy || effortState.disabled}
                className="new-agent-effort-trigger"
                popClassName="new-agent-effort-pop"
                popMinWidth={280}
                onChange={(v) => {
                  cancelPendingStart()
                  if (v !== '') markKindPickedManually(kind)
                  setEffortChoice(v)
                }}
              />
            </div>
          ) : showEffortStatic ? (
            <div className="new-agent-effort-col">
              <div className="new-agent-field-head">
                <span className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.effort')}</span>
              </div>
              <div className="new-agent-effort-static" aria-label={t('newAgent.effortToolDefault')}>
                {t('newAgent.effortToolDefault')}
              </div>
            </div>
          ) : null}
        </div>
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
              onChange={(e) => {
                cancelPendingStart()
                if (e.target.value.trim()) markKindPickedManually(kind)
                setCustomModel(e.target.value)
              }}
            />
            {customModelInvalid && (
              <p id="new-agent-model-error" className="err new-agent-field-err" role="alert">
                {t('newAgent.invalidModelHint')}
              </p>
            )}
          </>
        )}
        {effortDisabledReasonText && (
          <span id="new-agent-effort-hint" className="sr-only">{effortDisabledReasonText}</span>
        )}
        {!isDraftComposer && modelRefreshNoticeNode}
      </div>
    ) : (
      <div className="field new-agent-model">
        <span className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.model')}</span>
        <p className="hint">{t('newAgent.modelUnsupported')}</p>
      </div>
    )
  ) : null
  const labelField = (
    <label className="field">
      <span>{t('newAgent.label')}</span>
      <input
        id="new-agent-label-input"
        className="input"
        value={label}
        maxLength={40}
        placeholder={t(parent && placement === 'split' ? 'newAgent.labelHintSplit' : 'newAgent.labelHint')}
        onChange={(e) => {
          cancelPendingStart()
          setLabel(e.target.value)
        }}
      />
    </label>
  )
  const worktreeField = (hintWhenChecked: boolean) =>
    canWorktree ? (
      <div className="field">
        <label className="check">
          <input
            id="new-agent-worktree-check"
            type="checkbox"
            checked={worktree}
            onChange={(e) => {
              cancelPendingStart()
              setWorktree(e.target.checked)
            }}
          />
          <span>{t('newAgent.worktree')}</span>
        </label>
        {(!hintWhenChecked || worktree) && <p className="hint">{t(isHerdrSess && (kind === 'agy' || kind === 'opencode' || kind === 'devin' || !!worktreeBranch.trim()) ? 'newAgent.worktreeHintHerdr' : 'newAgent.worktreeHint', { agent: t(`newAgent.kind.${kind}`) })}</p>}
        {inWorktree && canCustomWorktreeBranch && (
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
              onChange={(e) => {
                cancelPendingStart()
                setWorktreeBranch(e.target.value)
              }}
            />
          </label>
        )}
      </div>
    ) : null
  const agyModes = ['accept-edits', 'auto', 'plan'] as const
  const agyModeOptions: ListboxOption[] = [
    { value: '', text: t('newAgent.agyModeDefault') },
    ...agyModes.map((m) => ({
      value: m,
      text:
        m === 'accept-edits'
          ? t('convo.mode.acceptEdits')
          : m === 'auto'
            ? t('convo.mode.auto')
            : t('convo.mode.plan'),
      title: `--mode ${m}`,
    })),
  ]
  const openCorraldSetup = (host: Host | null, reason: string) => {
    if (!host || !agyCorraldSetupActionForReason(reason)) return
    cancelPendingStart()
    setAgyRunModePopOpen(false)
    setCorraldSetup({ hostId: host.id, hostName: host.name || `#${host.id}`, reason })
  }
  const handleCorraldSetupReady = async (readyHostId: number) => {
    setCorraldSetup(null)
    acpHostPickedRef.current = true
    acpHostRestoredRef.current = false
    setAcpHostId(readyHostId)
    setAgyTransport('acp')
    setLaunchInfoRec(null)
    setLaunchInfoRefreshTick((n) => n + 1)
    const startAuthGen = authGen()
    try {
      const list = await api<Host[]>('GET', '/api/hosts')
      if (!mountedRef.current || authGen() !== startAuthGen) return
      setAvailHosts(list)
      onHostsLoaded?.(list)
      setLaunchInfoRefreshTick((n) => n + 1)
    } catch {
      /* keep current host list if refresh fails */
    }
  }
  const selectAgyTransport = (nextMode: AgyTransportMode) => {
    if (nextMode === agyTransport) return
    cancelPendingStart()
    if (nextMode === 'acp') {
      if (terminalActiveHostId > 0 && !acpHostPickedRef.current) {
        setAcpHostId(terminalActiveHostId)
      } else if (acpHostPickedRef.current && acpHost && acpHost.id !== terminalActiveHostId) {
        // Switching back to a previously chosen ACP host on a different machine resets dir cleanly.
        hostPickedRef.current = true
      }
      setAgyTransport('acp')
    } else {
      let switchedHost = false
      if (acpHost && (!termSess || termSess.host_id !== acpHost.id)) {
        const matchSess = herdrs.find((s) => s.host_id === acpHost.id)
        if (matchSess) {
          setSid(matchSess.id)
        } else if (terminalActiveHostId !== acpHost.id) {
          // P1-14: Switching ACP -> Terminal onto a different host must reset manually typed dir.
          switchedHost = true
        }
      }
      if (switchedHost) {
        hostPickedRef.current = true
      }
      setAgyTransport('terminal')
    }
  }
  const acpSetupHost = isAgyAcpLaunch ? acpHost : currentHost
  const acpSetupAction = !acpAvailability.available ? agyCorraldSetupActionForReason(acpAvailability.reason) : null
  const agyRunModeRadios = (inPopover: boolean) => {
    const canActionableSetup = Boolean(acpSetupAction && acpSetupHost)
    const acpRowClickable = acpAvailability.available || canActionableSetup || otherHostHasAcp
    const onRadioKeyDown = (ev: KeyboardEvent<HTMLButtonElement>, curVal: AgyTransportMode) => {
      if (ev.key !== 'ArrowDown' && ev.key !== 'ArrowUp') return
      ev.preventDefault()
      const nextVal: AgyTransportMode = curVal === 'terminal' ? 'acp' : 'terminal'
      if (nextVal === 'acp' && !acpAvailability.available && !otherHostHasAcp) return
      selectAgyTransport(nextVal)
      const parentGroup = ev.currentTarget.closest('[role="radiogroup"]')
      const nextBtn = parentGroup?.querySelector<HTMLButtonElement>(`[data-agy-mode="${nextVal}"]`)
      nextBtn?.focus()
    }
    return (
      <div className="new-agent-acp-radios" role="radiogroup" aria-label={t('newAgent.agyRunModeHeading')}>
        <button
          type="button"
          role="radio"
          data-agy-mode="terminal"
          aria-checked={agyTransport === 'terminal'}
          className={'new-agent-acp-opt' + (agyTransport === 'terminal' ? ' is-selected' : '')}
          disabled={busy}
          onKeyDown={(e) => onRadioKeyDown(e, 'terminal')}
          onClick={() => {
            selectAgyTransport('terminal')
            if (inPopover) {
              setAgyRunModePopOpen(false)
              agyRunModeTriggerRef.current?.focus()
            }
          }}
        >
          <span className="new-agent-acp-opt-ic" aria-hidden="true">
            <MuxIcon kind={termSess?.persistence === 'tmux' ? 'tmux' : 'herdr'} size={14} />
          </span>
          <span className="new-agent-acp-opt-body">
            <span className="new-agent-acp-opt-head">
              <span className="new-agent-acp-opt-title">{t('newAgent.agyTransport.terminal')}</span>
              <span className="new-agent-acp-default-tag">{t('newAgent.agyRunModeDefaultTag')}</span>
            </span>
            <span className="new-agent-acp-opt-desc">{t('newAgent.agyRunModeDesc.terminal')}</span>
          </span>
          {agyTransport === 'terminal' && <Check size={14} className="new-agent-acp-opt-chk" aria-hidden="true" />}
        </button>
        <div className={'new-agent-acp-opt-item' + (!acpAvailability.available ? ' is-unavail' : '')}>
          <button
            type="button"
            role="radio"
            data-agy-mode="acp"
            aria-checked={agyTransport === 'acp'}
            className={'new-agent-acp-opt' + (agyTransport === 'acp' ? ' is-selected' : '') + (!acpAvailability.available ? ' is-unavail' : '')}
            disabled={busy || !acpRowClickable}
            onKeyDown={(e) => onRadioKeyDown(e, 'acp')}
            onClick={() => {
              if (acpAvailability.available) {
                selectAgyTransport('acp')
                if (inPopover) {
                  setAgyRunModePopOpen(false)
                  agyRunModeTriggerRef.current?.focus()
                }
                return
              }
              if (canActionableSetup && !otherHostHasAcp) {
                openCorraldSetup(acpSetupHost, acpAvailability.reason)
                return
              }
              if (otherHostHasAcp) {
                selectAgyTransport('acp')
                if (inPopover) {
                  setAgyRunModePopOpen(false)
                  agyRunModeTriggerRef.current?.focus()
                }
              }
            }}
          >
            <span className="new-agent-acp-opt-ic" aria-hidden="true">
              <MuxIcon kind="acp" size={14} />
            </span>
            <span className="new-agent-acp-opt-body">
              <span className="new-agent-acp-opt-head">
                <span className="new-agent-acp-opt-title">{t('newAgent.agyTransport.acp')}</span>
              </span>
              <span className="new-agent-acp-opt-desc">{t('newAgent.agyRunModeDesc.acp')}</span>
              {!acpAvailability.available && (
                <span className="new-agent-acp-opt-warn">
                  {t(agyAcpReasonI18nKey(acpAvailability.reason) as I18nKey)}
                </span>
              )}
              {!acpAvailability.available && otherHostHasAcp && (
                <span className="new-agent-acp-opt-hint">{t('newAgent.agyAcpOtherHostsHint')}</span>
              )}
            </span>
            {agyTransport === 'acp' && <Check size={14} className="new-agent-acp-opt-chk" aria-hidden="true" />}
          </button>
          {canActionableSetup && (
            <div className="new-agent-acp-opt-cta-row">
              <button
                type="button"
                className="btn btn-sm btn-primary new-agent-acp-setup-btn"
                disabled={busy}
                onClick={() => openCorraldSetup(acpSetupHost, acpAvailability.reason)}
              >
                {t(agyCorraldSetupCtaI18nKey(acpSetupAction!) as I18nKey)}
              </button>
            </div>
          )}
        </div>
      </div>
    )
  }
  const agyAcpUnavailableNotice =
    isAgyAcpLaunch && !acpAvailability.available && !acpHostMissing ? (
      <div className="new-agent-acp-unavail-bar" role="status">
        <span className="new-agent-acp-unavail-text">
          {t(agyAcpReasonI18nKey(acpAvailability.reason) as I18nKey)}
        </span>
        <span className="new-agent-acp-unavail-acts">
          {acpSetupAction && acpHost && (
            <button
              type="button"
              className="btn btn-sm new-agent-acp-setup-btn"
              disabled={busy}
              onClick={() => openCorraldSetup(acpHost, acpAvailability.reason)}
            >
              {t(agyCorraldSetupCtaI18nKey(acpSetupAction) as I18nKey)}
            </button>
          )}
          <button
            type="button"
            className="btn btn-sm btn-primary new-agent-acp-switch-btn"
            disabled={busy}
            onClick={() => selectAgyTransport('terminal')}
          >
            {t('newAgent.agySwitchToTerminal')}
          </button>
        </span>
      </div>
    ) : null
  const agyModalRunModeField =
    !isDraftComposer && tab === 'new' && kind === 'agy' && !parent && !inSession ? (
      <div className="field new-agent-agy-transport">
        <span>{t('newAgent.agyRunModeHeading')}</span>
        {agyRunModeRadios(false)}
        {agyAcpUnavailableNotice}
      </div>
    ) : null
  const agyOptionsField =
    tab === 'new' && kind === 'agy' ? (
      <div className="field new-agent-agy-opts">
        {agyModalRunModeField}
        <div className="field">
          <span id="new-agent-agy-mode-label">{t('newAgent.agyMode')}</span>
          <ListboxSelect
            id="new-agent-agy-mode-select"
            label={t('newAgent.agyMode')}
            labelledBy="new-agent-agy-mode-label"
            value={agyMode}
            options={agyModeOptions}
            disabled={busy}
            onChange={(v) => {
              cancelPendingStart()
              const nextMode = (v === 'accept-edits' || v === 'auto' || v === 'plan' ? v : '') as AgyStartupMode
              setAgyMode(nextMode)
              setPermissionMode((nextMode || 'default') as DraftPermissionMode)
              setPermissionResetNotice(false)
            }}
          />
        </div>
        <label className="check">
          <input
            type="checkbox"
            checked={effectiveAgySandbox}
            disabled={busy}
            onChange={(e) => {
              cancelPendingStart()
              if (isAgyAcpLaunch) setAgyAcpSandbox(e.target.checked)
              else setAgySandbox(e.target.checked)
            }}
          />
          <span>{t(isAgyAcpLaunch ? 'newAgent.agyAcpSandbox' : 'newAgent.agySandbox')}</span>
        </label>
      </div>
    ) : null
  const permissionModeField =
    tab === 'new' && mode === 'tab' && kind !== 'agy' ? (
      cliDraftCaps.permissionModes.length > 1 ? (
        <div className="field new-agent-perm-field">
          <span id="new-agent-perm-mode-label" className={isDraftComposer ? 'sr-only' : undefined}>{t('newAgent.permissionMode')}</span>
          <ListboxSelect
            id="new-agent-perm-mode-select"
            label={t('newAgent.permissionMode')}
            labelledBy="new-agent-perm-mode-label"
            value={permissionMode}
            disabled={busy}
            options={cliDraftCaps.permissionModes.map((pm) => ({
              value: pm,
              text: t(`newAgent.permission.${pm}` as 'newAgent.permission.default'),
            }))}
            onChange={(v) => {
              cancelPendingStart()
              setPermissionMode(v as DraftPermissionMode)
              setPermissionResetNotice(false)
            }}
          />
        </div>
      ) : isDraftComposer ? null : (
        <span className="new-agent-perm-inline" aria-label={t('newAgent.permissionPostLaunch')}>
          {t('newAgent.permissionPostLaunch')}
        </span>
      )
    ) : null
  const permissionResetBanner = permissionResetNotice ? (
    <p className="hint new-agent-perm-reset" role="status">
      {t('newAgent.permissionAutoReset')}
    </p>
  ) : null
  const isDevinNew = kind === 'devin' && tab === 'new'
  const firstField = (
    <div className="field new-agent-first-field">
      <label htmlFor="new-agent-first-input">{t('newAgent.first')}</label>
      <div className="new-agent-speech-anchor">
        <DictationBar dictation={dictation} isTouch={isCoarsePointer} floatingDesktop={!isCoarsePointer} />
      </div>
      <SpeechNoticeDialog dictation={dictation} />
      <div className={'new-agent-first-box' + (isFileDropping ? ' is-dropping' : '') + (hasAttachStrip ? ' has-attach' : '')}>
        <AttachStrip
          draft={first}
          sid={sess?.id ?? ''}
          host={activeHostId}
          onRemove={(l) => {
            cancelPendingStart()
            const next = takeOut(firstRef.current, l)
            firstRef.current = next
            setFirst(next)
          }}
          onOpen={handleOpenAttachment}
          going={draftUploads.items}
          onRetry={retryDraftUpload}
          onCancel={draftUploads.cancel}
        />
        <textarea
          ref={draftInputRef}
          id="new-agent-first-input"
          className="input new-agent-first-textarea"
          rows={3}
          value={first}
          readOnly={busy}
          placeholder={firstPlaceholderText}
          onFocus={() => setDialogFirstFocused(true)}
          onBlur={() => setDialogFirstFocused(false)}
          onChange={(e) => handleFirstChange(e.target.value)}
          onPaste={handleFirstPaste}
          onKeyDown={handleFirstKeyDown}
        />
        <div className="new-agent-first-tools">
          <button
            type="button"
            className="icon-btn new-agent-attach-btn"
            disabled={busy || !draftUploadTarget}
            aria-label={t('newAgent.attachFiles')}
            title={t('newAgent.attachFiles')}
            onClick={() => attachFileRef.current?.click()}
          >
            <Paperclip size={15} aria-hidden="true" />
          </button>
          <MicButton dictation={micDictation} isTouch={isCoarsePointer} disabled={busy} />
        </div>
        {isFileDropping && (
          <div className="new-agent-drop-overlay" aria-hidden="true">
            {t('newAgent.dropToAttach')}
          </div>
        )}
      </div>
      {isDevinNew && <p className="hint">{t('newAgent.firstHintDevin')}</p>}
    </div>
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

  const isHistoryTab = !parent && tab === 'resume'
  const showNarrowPreview = isHistoryTab && isNarrow && historyView === 'preview'

  const switchTargetSession = (nextId: string) => {
    if (nextId === sid) return
    cancelPendingStart()
    setTerminalUserPicked(true)
    hostPickedRef.current = true
    if (hostScopedExisting.length === 1 && attachableDiscoveredShells.length === 0 && newMuxOptions.length === 0) recoverSessionFocusRef.current = true
    invalidateHistoryEpoch(true)
    const nextCreate = newSessionKindOf(nextId)
    const nextDiscovered = isDiscoveredShellChoice(nextId)
      ? attachableDiscoveredShells.find((sh) => discoveredShellOptionValue(sh) === nextId)
      : undefined
    const nextSess = nextCreate || nextDiscovered ? undefined : herdrs.find((s) => s.id === nextId)
    if (nextCreate) {
      const fallbackNewHost = terminalHostUnavailable && newMuxOptions.length === 0 ? eligibleNewHosts[0] ?? null : null
      const nextHost = newMuxOptions.length > 0 ? selectedNewHost : fallbackNewHost
      if (nextHost && newHostId !== nextHost.id) {
        setNewHostId(nextHost.id)
      }
    } else if (nextDiscovered && newHostId !== nextDiscovered.host_id) {
      setNewHostId(nextDiscovered.host_id)
    }
    setSavedDiscoveredTarget(nextDiscovered ?? null)
    setSid(nextId)
    setNewSessionNameErr('')
    setPool(null)
    setPoolSyncedSid('')
    setPoolSyncedSig('')
    setListNext('')
    setListMore(false)
    setPoolError(null)
    setPoolWarnings([])
    setPickedKey(null)
    setPickedHitLoc('')
    setMaybeConfirmKey(null)
    setProjects([])
    setProjectFilter('')
    setAutoExpanded(false)
    setAutoItems([])
    setAutoNext('')
    setAutoMore(false)
    setBodyHits([])
    setBodyNext('')
    setBodyMore(false)
    setBodyChecked(0)
    setBodyOldest(0)
    setBodyError('')
    setBodySkippedLong(false)
    setBodyStatus('idle')
    setBodySearchSig('')
    setError('')
    if (isNarrow) setHistoryView('list')
    const prevHostId = sess?.host_id ?? selectedDiscoveredShell?.host_id
    const nextHostIdVal = nextSess?.host_id ?? nextDiscovered?.host_id
    if (nextHostIdVal && prevHostId && nextHostIdVal !== prevHostId) {
      setFork(false)
      setWorktree(false)
      setWorktreeBranch('')
    }
    if (nextDiscovered) {
      const seq = ++attachShellSeqRef.current
      const startAuthGen = authGen()
      setAttachingShell(true)
      void attachDiscoveredShellSession(nextDiscovered)
        .then((attached) => {
          if (!mountedRef.current || authGen() !== startAuthGen) return
          setCreatedSessions((prev) => (prev.some((x) => x.id === attached.id) ? prev : [...prev, attached]))
          markInSessionTarget(attached)
          setDiscoveredShells((prev) => prev.filter((x) => discoveredShellOptionValue(x) !== nextId))
          if (sidRef.current === nextId) {
            setSavedDiscoveredTarget(null)
            setSid(attached.id)
          }
        })
        .catch((err) => {
          if (!mountedRef.current || authGen() !== startAuthGen) return
          if (sidRef.current === nextId) {
            setError(t('newAgent.createSessionFailed', { why: errorText(err) }))
          }
        })
        .finally(() => {
          if (mountedRef.current && attachShellSeqRef.current === seq) {
            setAttachingShell(false)
          }
        })
    }
  }

  const renderHistoryRow = (o: OldSession & { snippet?: string; hit_loc?: string }, fromBody = false) => {
    const rowKey = historyRowKey(o)
    const open = matchRunningAgentSession(o, running, runningOpenCodeDirs)
    const selected = resolvedPickedKey === rowKey && !(isNarrow && historyView === 'list')
    const rawTitle = o.title === '(first message too long)' ? '' : (o.title || '')
    const title = rawTitle || o.first || (o.long_first ? t('newAgent.history.longFirstTitle') : o.id.slice(0, 8))
    const rowMatch = resolveHistorySearchRow({
      title,
      first: o.first,
      last: o.last,
      dir: o.dir,
      repo: o.repo,
      worktree: o.worktree,
      id: o.id,
      snippet: o.snippet,
      query: isSearchMode ? searchQ : '',
    })
    const exactTip = formatHistoryFullTooltipTime(o.modified)
    return (
      <button
        key={fromBody ? `body:${rowKey}` : rowKey}
        ref={(el) => {
          if (el) rowRefs.current.set(rowKey, el)
          else rowRefs.current.delete(rowKey)
        }}
        type="button"
        role="option"
        data-row-key={rowKey}
        aria-selected={resolvedPickedKey === rowKey}
        className={'hist-row' + (selected ? ' on' : '')}
        onFocus={() => {
          if (resolvedPickedKey !== rowKey || pickedHitLoc !== (o.hit_loc ?? '')) {
            selectHistoryItem(o, false)
          }
        }}
        onClick={() => selectHistoryItem(o, isNarrow)}
        onContextMenu={(e) => {
          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
          e.preventDefault()
          selectHistoryItem(o, false)
          setHistCtxMenu({
            item: o,
            anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
            el: e.currentTarget,
          })
        }}
      >
        <span className="hist-row-ic">
          <AgentGlyph program={o.kind} />
        </span>
        <span className="hist-row-bd">
          <span className="hist-row-t1">
            <span className="hist-row-tt" title={title}>
              {isSearchMode && rowMatch.titleText !== title ? (
                <>
                  <span aria-hidden="true">{renderHighlighted(rowMatch.titleText, searchQ)}</span>
                  <span className="sr-only">{title}</span>
                </>
              ) : isSearchMode ? (
                renderHighlighted(rowMatch.titleText, searchQ)
              ) : (
                title
              )}
            </span>
            <span className="hist-row-meta">
              {open && (
                <span className={'hist-run-pill' + (open.match === 'possible' ? ' is-maybe' : '')}>
                  {t(open.match === 'possible' ? 'newAgent.maybeRunning' : 'newAgent.history.runningPill')}
                </span>
              )}
              <span className="hist-row-wh" title={exactTip}>
                {formatHistoryRowTime(o.modified, isSearchMode)}
              </span>
            </span>
          </span>
          {rowMatch.secondLineText && (
            <span className="hist-row-t2">
              {o.snippet ? (
                renderHighlighted(rowMatch.secondLineText, searchQ)
              ) : isSearchMode ? (
                <>
                  {rowMatch.secondLineIsFirst && (
                    <span className="hist-row-k hist-row-k-first">{t('newAgent.history.firstPrefix')}</span>
                  )}
                  {renderHighlighted(rowMatch.secondLineText, searchQ)}
                </>
              ) : (
                <>
                  <span className="hist-row-k">{t('newAgent.history.lastPrefix')}</span>
                  {rowMatch.secondLineText}
                </>
              )}
            </span>
          )}
          <span className="hist-row-t3" title={o.dir}>
            <Folder size={12} aria-hidden="true" />
            <span className={'hist-row-proj' + (isSearchMode && rowMatch.dirPathSnippet && rowMatch.dirShowProj ? ' is-dual' : '')}>
              {isSearchMode && rowMatch.dirPathSnippet && !rowMatch.dirShowProj ? (
                <span className="hist-row-repo">{renderHighlighted(rowMatch.dirPathSnippet, searchQ)}</span>
              ) : (
                <>
                  {isSearchMode && rowMatch.dirPathSnippet && (
                    <>
                      <span className="hist-row-dir-hit">{renderHighlighted(rowMatch.dirPathSnippet, searchQ)}</span>
                      <span className="hist-row-sep" aria-hidden="true">·</span>
                    </>
                  )}
                  {rowMatch.repoText && (
                    <span className="hist-row-repo">
                      {isSearchMode ? renderHighlighted(rowMatch.repoText, searchQ) : rowMatch.repoText}
                    </span>
                  )}
                  {rowMatch.worktreeText && (
                    <>
                      {rowMatch.repoText && <span className="hist-row-sep" aria-hidden="true">/</span>}
                      <span className="hist-row-wt">
                        {isSearchMode ? renderHighlighted(rowMatch.worktreeText, searchQ) : rowMatch.worktreeText}
                      </span>
                    </>
                  )}
                </>
              )}
            </span>
            {isSearchMode && rowMatch.matchedIdText && (
              <span className="hist-row-id" title={o.id}>
                <span className="hist-row-sep" aria-hidden="true">·</span>
                <span className="hist-row-id-txt">{renderHighlighted(rowMatch.matchedIdText, searchQ)}</span>
              </span>
            )}
          </span>
        </span>
      </button>
    )
  }

  const agentFilterLabel =
    kindFilters.length === 0
      ? t('newAgent.history.allAgents')
      : kindFilters.length === 1
        ? t(`newAgent.kind.${kindFilters[0]}`)
        : t('newAgent.history.agentsCount', { n: kindFilters.length })

  const selectedProjectObj = projectFilter ? projects.find((p) => p.path === projectFilter) : undefined
  const projectFilterLabel = projectFilter
    ? selectedProjectObj?.name || projectFilter.split('/').filter(Boolean).pop() || projectFilter
    : t('newAgent.history.allProjects')

  const timeFilterLabel =
    timePreset === 'today'
      ? t('newAgent.history.today')
      : timePreset === '7d'
        ? t('newAgent.history.last7d')
        : timePreset === '30d'
          ? t('newAgent.history.last30d')
          : timePreset === 'custom'
            ? (customFrom || customTo ? `${customFrom || '…'} ~ ${customTo || '…'}` : t('newAgent.history.customTime'))
            : t('newAgent.history.allTime')

  const buildHistoryTargetMenuItems = (): MenuItem[] => {
    const items: MenuItem[] = hostScopedExisting.map((s) => {
      const parts = sessionOptionParts(s)
      const mux = parts.mux ?? (s.persistence === 'tmux' ? 'tmux' : 'herdr')
      return {
        label: [parts.host, parts.name].filter(Boolean).join(' · '),
        labelClassName: 'mux-name',
        ariaLabel: parts.fullText,
        title: parts.fullText,
        trail: (
          <span className="term-switcher-trail">
            <MuxBadge kind={mux} size={12} />
            {s.id === sid && <Check size={14} />}
          </span>
        ),
        onSelect: () => switchTargetSession(s.id),
      }
    })
    for (const sh of attachableDiscoveredShells) {
      const val = discoveredShellOptionValue(sh)
      const parts = sessionOptionParts(discoveredShellLabelInput(sh))
      items.push({
        label: [parts.host, parts.name].filter(Boolean).join(' · '),
        labelClassName: 'mux-name',
        ariaLabel: parts.fullText,
        title: parts.fullText,
        trail: (
          <span className="term-switcher-trail">
            <MuxBadge kind={sh.mux_kind} size={12} />
            {val === sid && <Check size={14} />}
          </span>
        ),
        onSelect: () => switchTargetSession(val),
      })
    }
    return items
  }

  const targetSessionLabel = sess
    ? [sess.host_name, sess.display_name || sess.mux_session].filter(Boolean).join(' · ')
    : selectedDiscoveredShell
      ? [selectedDiscoveredShell.host_name, selectedDiscoveredShell.session_name].filter(Boolean).join(' · ')
      : selectedNewHost
        ? selectedNewHost.name
        : t('newAgent.selectSession')

  // How far the search has come. The titles and the text are searched separately, so the
  // date and the number must come from the same one: the one that is not finished.
  const bodySearched = bodySearchSig === historyFilterSig && (bodyStatus === 'done' || bodyBusy) && bodyChecked > 0
  const activeSearchChecked = !bodySearched ? listChecked : bodyMore ? bodyChecked : listMore ? listChecked : Math.max(listChecked, bodyChecked)
  const activeSearchOldest = !bodySearched
    ? listOldest
    : bodyMore
      ? bodyOldest
      : listMore || bodyOldest <= 0
        ? listOldest
        : listOldest > 0
          ? Math.min(listOldest, bodyOldest)
          : bodyOldest
  const activeSearchMore = listMore || (bodySearchSig === historyFilterSig && bodyStatus === 'done' && bodyMore)

  const handleContinueSearch = () => {
    if (listMore && listNext && !loadingMore && !poolBusy) {
      void loadMoreList()
    }
    if (bodySearchSig === historyFilterSig && bodyStatus === 'done' && bodyMore && bodyNext && !bodyBusy) {
      void runBodySearch(true)
    }
  }

  const renderPreviewPane = () => {
    if (!picked) {
      return (
        <div className="hist-pv hist-pv-empty">
          <p className="hint">{t('newAgent.history.selectHint')}</p>
        </div>
      )
    }
    const pv = preview && preview.id === picked.id && preview.kind === picked.kind ? preview : null
    const rawPvTitle =
      (pv?.title === '(first message too long)' ? '' : pv?.title) ||
      (picked.title === '(first message too long)' ? '' : picked.title) ||
      ''
    const pvTitle = rawPvTitle || picked.first || (picked.long_first ? t('newAgent.history.longFirstTitle') : picked.id.slice(0, 8))
    const pvDir = pv?.dir || picked.dir
    const pvDisplayDir = formatDisplayDir(pvDir, currentHost?.username)
    const pvTime = formatHistoryExactTime(pv?.modified || picked.modified)
    const pvFullTime = formatHistoryFullTooltipTime(pv?.modified || picked.modified)
    const pvTurns = pv?.turns && pv.turns > 0 ? t('newAgent.history.turns', { n: pv.turns }) : ''
    const pvMeta = [t(`newAgent.kind.${picked.kind}`), pvTime, pvTurns].filter(Boolean).join(' · ')
    const hitCtx = pv?.hit_context ?? []
    const tailMsgs = pv?.tail ?? []
    const pvThemeCls = isDark() ? 'dark' : 'light'
    const pvHighlight = isSearchMode ? (text: string) => renderHighlighted(text, searchQ) : undefined
    const renderPreviewMsg = (
      m: { role: 'user' | 'assistant'; text: string; is_hit?: boolean; truncated?: boolean },
      key: string,
    ) => {
      const hitCls = m.is_hit ? ' is-hit' : ''
      if (m.role === 'assistant') {
        return (
          <div key={key} className={`hist-pv-a convo-md term-vars ${pvThemeCls}${hitCls}`}>
            <SafeMarkdown
              text={m.text}
              highlight={pvHighlight}
              highlightQuery={isSearchMode ? searchQ : undefined}
              truncated={!!m.truncated}
              onCopyCode={(c) => void copyText(c)}
              copyLabel={t('common.copy')}
            />
          </div>
        )
      }
      return (
        <div key={key} className={`hist-pv-u${hitCls}`}>
          {pvHighlight ? pvHighlight(m.text) : m.text}
        </div>
      )
    }

    return (
      <div className="hist-pv">
        <div className="hist-pv-head">
          <div className="hist-pv-title">{pvTitle}</div>
          <div className="hist-pv-meta" title={pvFullTime}>{pvMeta}</div>
          <div className="hist-pv-dir-row">
            <span className="hist-pv-dir" title={pvDir}>{pvDisplayDir || pvDir}</span>
            <button
              type="button"
              className="icon-btn hist-pv-copy"
              aria-label={t('newAgent.history.copyDir')}
              title={t('newAgent.history.copyDir')}
              onClick={() => {
                void copyText(pvDir).then((ok) => {
                  if (ok) {
                    setDirCopied(true)
                    toast(t('newAgent.history.dirCopied'))
                    window.setTimeout(() => setDirCopied(false), 1600)
                  }
                })
              }}
            >
              {dirCopied ? <Check size={14} /> : <Copy size={14} />}
            </button>
          </div>
        </div>

        {pickedDirMissing && (
          <div className="hist-pv-notice is-warn" role="status">
            {t('newAgent.history.dirMissing')}
          </div>
        )}
        {pickedExactRunning && (
          <div className="hist-pv-notice" role="status">
            {t('newAgent.history.runningNotice')}
          </div>
        )}
        {pickedRunning?.match === 'possible' &&
          (maybeConfirmKey === resolvedPickedKey ? (
            <div className="hist-maybe-confirm" role="alert">
              <p>{t('newAgent.history.maybeConfirmBody')}</p>
              <div className="hist-maybe-confirm-acts">
                {pickedRunning.s && pickedRunning.pane && (
                  <button
                    type="button"
                    className="btn btn-sm"
                    disabled={busy}
                    onClick={() => onOpen(pickedRunning.s, pickedRunning.pane)}
                  >
                    {t('newAgent.history.openRunningPane')}
                  </button>
                )}
                <button
                  type="button"
                  className="btn btn-sm btn-primary"
                  disabled={busy}
                  onClick={() => void startSession(picked, { confirmMaybeRunning: true })}
                >
                  {t('newAgent.history.continueAnyway')}
                </button>
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busy}
                  onClick={() => setMaybeConfirmKey(null)}
                >
                  {t('common.cancel')}
                </button>
              </div>
            </div>
          ) : (
            <div className="hist-pv-notice is-warn" role="status">
              {t('newAgent.maybeRunningHint')}
            </div>
          ))}

        <div className="hist-pv-msgs">
          {hitCtx.length > 0 && (
            <div className="hist-pv-hit-box">
              <div className="hist-pv-lb">{t('newAgent.history.hitSection')}</div>
              {hitCtx.map((m, i) => renderPreviewMsg(m, `hit-${i}`))}
            </div>
          )}

          {previewBusy && !pv ? (
            <>
              {picked.first && (
                <>
                  <div className="hist-pv-lb">{t('newAgent.history.opening')}</div>
                  <div className="hist-pv-u">{picked.first}</div>
                </>
              )}
              <p className="hint hist-pv-loading">{t('newAgent.history.previewLoading')}</p>
            </>
          ) : previewErr && !pv ? (
            <>
              {picked.first && (
                <>
                  <div className="hist-pv-lb">{t('newAgent.history.opening')}</div>
                  <div className="hist-pv-u">{picked.first}</div>
                </>
              )}
              <p className="hint">{t('newAgent.history.previewFailed')}</p>
            </>
          ) : pv ? (
            <>
              {pv.first && (
                <>
                  <div className="hist-pv-lb">{t('newAgent.history.opening')}</div>
                  {renderPreviewMsg(pv.first, 'first')}
                </>
              )}
              {pv.omitted_turns && pv.omitted_turns > 0 ? (
                <div className="hist-pv-gap">{t('newAgent.history.omittedTurns', { n: pv.omitted_turns })}</div>
              ) : pv.has_gap ? (
                <div className="hist-pv-gap">{t('newAgent.history.omittedSome')}</div>
              ) : null}
              {tailMsgs.map((m, i) => renderPreviewMsg(m, `tail-${i}`))}
              {pv.tail_only_tools && tailMsgs.length === 0 ? (
                <p className="hint">{t('newAgent.history.tailOnlyTools')}</p>
              ) : !pv.first && tailMsgs.length === 0 && hitCtx.length === 0 ? (
                <p className="hint">{t('newAgent.history.emptyPreview')}</p>
              ) : null}
            </>
          ) : null}
        </div>

        {fork && canFork && !pickedDirMissing && (
          <div className="hist-fork-box">
            <label className="field">
              <span>{t('newAgent.history.copyMsgLabel')}</span>
              <textarea
                ref={forkMsgRef}
                className="input"
                rows={2}
                value={first}
                placeholder={t('newAgent.history.copyMsgPlaceholder')}
                onChange={(e) => setFirst(normalizeSendText(e.target.value))}
              />
            </label>
            <p className="hint">{t('fork.shared')}</p>
          </div>
        )}
      </div>
    )
  }

  const launchActionKey = resolveLaunchButtonCopyKey({
    kind,
    hasFirstMessage: first.trim().length > 0,
    tabMode: tab,
    isFork: fork && canFork,
    isRunningHistory: pickedExactRunning,
  })
  const draftLaunchLabel = t(
    checkingUncertain
      ? 'newAgent.checking'
      : creatingSession
        ? 'newAgent.creatingSession'
        : busy || waitingPreflight
          ? 'newAgent.starting'
          : launchActionKey,
  )
  const launchStages = resolveNewAgentLaunchStages({
    busy,
    waitingPreflight,
    checkingUncertain,
    worktree: inWorktree,
    phase: launchPhase,
  })
  const launchStageBarNode =
    launchStages.length > 0 ? (
      <div className="new-agent-stage-bar" role="status" aria-live="polite" aria-label={t('newAgent.stage.aria')}>
        <ol className="new-agent-stage-list">
          {launchStages.map((st, idx) => (
            <li key={st.id} className={'new-agent-stage-step is-' + st.state}>
              <span className="new-agent-stage-ind" aria-hidden="true">
                {st.state === 'done' ? <Check size={11} /> : <span>{idx + 1}</span>}
              </span>
              <span className="new-agent-stage-text">{t(st.labelKey)}</span>
            </li>
          ))}
        </ol>
      </div>
    ) : null
  const switchAcpHost = (rawHostId: string) => {
    const nextId = Number(rawHostId)
    if (!Number.isFinite(nextId) || nextId <= 0 || nextId === acpHost?.id) return
    cancelPendingStart()
    hostPickedRef.current = true
    acpHostPickedRef.current = true
    acpHostRestoredRef.current = false
    setAcpHostId(nextId)
    setWorktree(false)
    setWorktreeBranch('')
    setError('')
  }
  const sessionTargetField = isAgyAcpLaunch ? (
    <div className="field">
      <span id="new-agent-session-label">{t('newAgent.targetHost')}</span>
      <ListboxSelect
        id="new-agent-session-select"
        label={t('newAgent.targetHost')}
        labelledBy="new-agent-session-label"
        value={acpHost ? String(acpHost.id) : ''}
        placeholder={t('newAgent.selectSession')}
        disabled={busy}
        invalid={acpHostMissing || !acpAvailability.available}
        popMinWidth={360}
        triggerContent={
          acpHost ? (
            <span className="session-opt" data-mux="acp">
              <span className="session-opt-main mux-name" title={`${acpHost.name} · ACP`}>
                <span className="session-opt-host">{acpHost.name}</span>
              </span>
              <span className="sr-only">, </span>
              <MuxBadge kind="acp" size={12} className="session-opt-kind" />
            </span>
          ) : undefined
        }
        options={acpEligibleHosts.map((h) => {
          const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: h.id }, local))
          const hDef = computeHostDefaultDir({ id: '', host_id: h.id }, local)
          const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
          const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
          const hAvail = resolveAgyAcpAvailability({ host: h })
          return {
            value: String(h.id),
            text: `${h.name} · ${h.username}@${h.address} · ACP`,
            title: !hAvail.available ? t(agyAcpReasonI18nKey(hAvail.reason) as I18nKey) : `${h.name} (${h.username}@${h.address})`,
            render: (
              <span className="session-opt" data-mux="acp">
                <span className="session-opt-main mux-name">
                  <span className="session-opt-host">{h.name}</span>
                  <span className="session-opt-sep" aria-hidden="true"> · </span>
                  <span className="sr-only">, </span>
                  <span className="session-opt-name">{`${h.username}@${h.address}`}</span>
                </span>
                {hintText && (
                  <span className={'session-opt-dir' + (hint.matched ? ' is-match' : '')} title={hintText} aria-hidden="true">
                    <bdi dir="ltr">{hintText}</bdi>
                  </span>
                )}
                <span className="sr-only">, </span>
                <MuxBadge kind="acp" size={12} className="session-opt-kind" />
              </span>
            ),
          }
        })}
        onChange={switchAcpHost}
      />
      {acpHostMissing && (
        <p className="err new-agent-field-err" role="alert">
          {t('newAgent.acpHostDeleted')}
        </p>
      )}
    </div>
  ) : (
    <>
      {!parent && !isHistoryTab && terminalPending && !terminalPickable && (
        <div className="field">
          <span>{t('newAgent.where')}</span>
          <div className="new-agent-session-static" role="status" aria-busy="true">
            {t(terminalHostReconnecting ? 'newAgent.herdrReconnecting' : 'newAgent.loadingSessions')}
          </div>
        </div>
      )}
      {!parent && !isHistoryTab && (!terminalPending || terminalPickable) && (terminalPickable || sess || createKind || selectedDiscoveredShell || attachableDiscoveredShells.length > 0 || sessionGone || terminalHostUnavailable) && (
        showStaticSession && sess && !sessionGone && !terminalHostUnavailable ? (
          <div className="field">
            <span>{t(sess.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')}</span>
            <div ref={staticSessionRef} tabIndex={-1} className="new-agent-session-static">
              <SessionOptionRow session={sess} hostOnly={sess.persistence === 'tmux'} />
            </div>
            {preflightBackendWarn && (
              <p className="err new-agent-field-err" role="status">
                {preflightBackendWarn}
              </p>
            )}
          </div>
        ) : (() => {
          const existingOptions: ListboxOption<string>[] = [
            ...hostScopedExisting.map((s) => {
              const hDirs = dedupeHostDirs(computeHostDirs(s, local))
              const hDef = computeHostDefaultDir(s, local)
              const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
              const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
              return {
                value: s.id,
                text: sessionOptionLabel(s),
                render: <SessionOptionRow session={s} dirHint={hintText} dirHintMatched={hint.matched} />,
              }
            }),
            ...attachableDiscoveredShells.map((sh) => {
              const labelInput = discoveredShellLabelInput(sh)
              const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: sh.host_id }, local))
              const hDef = computeHostDefaultDir({ id: '', host_id: sh.host_id }, local)
              const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
              const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
              return {
                value: discoveredShellOptionValue(sh),
                text: sessionOptionLabel(labelInput),
                render: <SessionOptionRow session={labelInput} dirHint={hintText} dirHintMatched={hint.matched} />,
              }
            }),
          ]
          const fallbackNewHost = terminalHostUnavailable && newMuxOptions.length === 0 ? eligibleNewHosts[0] ?? null : null
          const displayedNewMuxOptions =
            newMuxOptions.length > 0
              ? newMuxOptions
              : fallbackNewHost
                ? resolveHostNewMuxOptions(fallbackNewHost, allSessions)
                : []
          const newOptions: ListboxOption<string>[] = displayedNewMuxOptions.map((opt, idx) => {
            const muxKind = opt.kind === 'herdr_new' ? 'herdr' : 'tmux'
            const actionLabel = t(opt.kind === 'herdr_new' ? 'picker.herdrNew' : 'picker.tmuxNew')
            return {
              value: opt.kind === 'herdr_new' ? NEW_HERDR_SESSION_VALUE : NEW_TMUX_SESSION_VALUE,
              text: `${actionLabel} · ${muxKind}`,
              separator: existingOptions.length > 0 && idx === 0,
              render: (
                <span className="session-opt is-new-action" data-mux={muxKind}>
                  <Plus size={15} className="session-opt-ic" aria-hidden="true" />
                  <span className="session-opt-main">
                    <span className="session-opt-name">{actionLabel}</span>
                  </span>
                  <span className="sr-only">, </span>
                  <MuxBadge kind={muxKind} size={12} className="session-opt-kind" />
                </span>
              ),
            }
          })
          const sessionSelectOptions = [...existingOptions, ...newOptions]
          const sessionLabelText = t(sess?.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')
          const sessionTriggerContent = sess ? (
            <SessionOptionRow session={sess} />
          ) : selectedDiscoveredShell ? (
            <SessionOptionRow session={discoveredShellLabelInput(selectedDiscoveredShell)} />
          ) : undefined
          return (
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
              <span id="new-agent-session-label">{sessionLabelText}</span>
              <ListboxSelect
                id="new-agent-session-select"
                label={sessionLabelText}
                labelledBy="new-agent-session-label"
                value={sess || createKind || selectedDiscoveredShell ? sid : ''}
                placeholder={t(terminalPickable && !terminalHostReconnecting ? 'newAgent.loadingSessions' : 'newAgent.selectSession')}
                triggerContent={sessionTriggerContent}
                popMinWidth={360}
                disabled={busy}
                invalid={sessionGone || terminalHostUnavailable}
                fallbackFocus={() =>
                  staticSessionRef.current ??
                  formRef.current?.querySelector<HTMLElement>(
                    'button:not(:disabled), input:not(:disabled), textarea:not(:disabled)',
                  ) ??
                  null
                }
                options={sessionSelectOptions}
                onChange={switchTargetSession}
              />
              {terminalHostReconnecting && (
                <p className="hint" role="status">
                  {t('newAgent.terminalHostReconnecting', {
                    name: resolvedTerminalHostName || terminalTargetHostObj?.name || String(resolvedTerminalHostId ?? ''),
                  })}
                </p>
              )}
              {terminalHostUnavailable && (
                <p className="err new-agent-field-err" role="alert">
                  {t('newAgent.hostNoSession', {
                    name: resolvedTerminalHostName || terminalTargetHostObj?.name || String(resolvedTerminalHostId ?? ''),
                  })}
                </p>
              )}
              {!terminalHostUnavailable && sessionGone && (
                <p className="err new-agent-field-err" role="alert">
                  {t('newAgent.sessionGone')}
                </p>
              )}
              {!terminalHostUnavailable && !sessionGone && preflightBackendWarn && (
                <p className="err new-agent-field-err" role="status">
                  {preflightBackendWarn}
                </p>
              )}
              {createKind && selectedNewHost && (
                <div className="new-agent-new-session">
                  {(canCreateForLockedHost || canCreateForUnlockedInitialHost || canCreateWithoutSessions) && (
                    <p className="hint">
                      {canCreateForLockedHost || canCreateForUnlockedInitialHost
                        ? t('newAgent.hostNoSessionCreateHint', { name: selectedNewHost.name })
                        : t('newAgent.noSessionsCreateHint')}
                    </p>
                  )}
                  {!hostLock && eligibleNewHosts.length > 1 && (
                    <div className="field">
                      <span id="new-agent-new-host-label">{t('newAgent.newSessionHost')}</span>
                      <ListboxSelect
                        id="new-agent-new-host-select"
                        label={t('newAgent.newSessionHost')}
                        labelledBy="new-agent-new-host-label"
                        value={String(selectedNewHost.id)}
                        disabled={busy}
                        options={eligibleNewHosts.map((h) => {
                          const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: h.id }, local))
                          const hDef = computeHostDefaultDir({ id: '', host_id: h.id }, local)
                          const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
                          const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
                          return {
                            value: String(h.id),
                            text: `${h.name} (${h.username}@${h.address})`,
                            render: (
                              <span className="session-opt">
                                <span className="session-opt-main mux-name">
                                  <span className="session-opt-host">{h.name}</span>
                                  <span className="session-opt-sep" aria-hidden="true"> · </span>
                                  <span className="sr-only">, </span>
                                  <span className="session-opt-name">{h.username}@{h.address}</span>
                                </span>
                                {hintText && (
                                  <span
                                    className={'session-opt-dir' + (hint.matched ? ' is-match' : '')}
                                    title={hint.path}
                                  >
                                    <bdi dir="ltr">{hintText}</bdi>
                                  </span>
                                )}
                              </span>
                            ),
                          }
                        })}
                        onChange={(val) => {
                          cancelPendingStart()
                          setTerminalUserPicked(true)
                          hostPickedRef.current = true
                          const nextHostId = Number(val)
                          if (nextHostId > 0) {
                            setNewHostId(nextHostId)
                            setNewSessionNameErr('')
                            setError('')
                          }
                        }}
                      />
                    </div>
                  )}
                  <label className="field" htmlFor="new-agent-new-session-name">
                    <span>{t('picker.newName')}</span>
                    <input
                      id="new-agent-new-session-name"
                      className="input"
                      type="text"
                      maxLength={256}
                      autoComplete="off"
                      spellCheck={false}
                      disabled={busy}
                      value={newSessionName}
                      placeholder={t('newAgent.newSessionNamePlaceholder')}
                      aria-invalid={!!effectiveNewNameErr || undefined}
                      aria-describedby={effectiveNewNameErr ? 'new-agent-new-session-err' : undefined}
                      onChange={(e) => {
                        cancelPendingStart()
                        setNewSessionName(e.target.value)
                        if (newSessionNameErr) setNewSessionNameErr('')
                      }}
                    />
                  </label>
                  {effectiveNewNameErr && (
                    <div id="new-agent-new-session-err" className="err" role="alert">
                      <span>{effectiveNewNameErr}</span>
                      {matchedTakenDiscoveredShell && (
                        <>
                          {' '}
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={busy}
                            onClick={() => switchTargetSession(discoveredShellOptionValue(matchedTakenDiscoveredShell))}
                          >
                            {t('newAgent.useExistingSession')}
                          </button>
                        </>
                      )}
                    </div>
                  )}
                  {tmuxNewNamePreview && (
                    <p className="hint">{t('sessionRename.willSaveAs', { name: tmuxNewNamePreview })}</p>
                  )}
                  {!effectiveNewNameErr && !tmuxNewNamePreview && (
                    <p className="hint">
                      {t(createKind === 'herdr_new' ? 'picker.nameRule.herdrOnly' : 'picker.nameRule.tmuxOnly')}
                    </p>
                  )}
                </div>
              )}
            </div>
          )
        })()
      )}
    </>
  )
  const draftSessionChipAndExtra = (() => {
    if (!isDraftComposer || isHistoryTab) return { chip: null as React.ReactNode, extra: null as React.ReactNode }
    if (isAgyAcpLaunch) {
      const chip = (
        <div className="new-agent-draft-host-chip">
          <span id="new-agent-session-label" className="sr-only">{t('newAgent.targetHost')}</span>
          <ListboxSelect
            id="new-agent-session-select"
            label={t('newAgent.targetHost')}
            labelledBy="new-agent-session-label"
            value={acpHost ? String(acpHost.id) : ''}
            placeholder={t('newAgent.selectSession')}
            disabled={busy}
            invalid={acpHostMissing || !acpAvailability.available}
            className="new-agent-ghost-chip new-agent-host-trigger"
            popMinWidth={360}
            triggerContent={
              acpHost ? (
                <span className="new-agent-host-chip-inner">
                  <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
                  <span className="new-agent-host-name">{acpHost.name}</span>
                </span>
              ) : (
                <span className="new-agent-host-chip-inner">
                  <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
                  <span>{t('newAgent.selectSession')}</span>
                </span>
              )
            }
            options={acpEligibleHosts.map((h) => {
              const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: h.id }, local))
              const hDef = computeHostDefaultDir({ id: '', host_id: h.id }, local)
              const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
              const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
              const hAvail = resolveAgyAcpAvailability({ host: h })
              return {
                value: String(h.id),
                text: `${h.name} · ${h.username}@${h.address} · ACP`,
                title: !hAvail.available ? t(agyAcpReasonI18nKey(hAvail.reason) as I18nKey) : `${h.name} (${h.username}@${h.address})`,
                render: (
                  <span className="session-opt" data-mux="acp">
                    <span className="session-opt-main mux-name">
                      <span className="session-opt-host">{h.name}</span>
                      <span className="session-opt-sep" aria-hidden="true"> · </span>
                      <span className="sr-only">, </span>
                      <span className="session-opt-name">{`${h.username}@${h.address}`}</span>
                    </span>
                    {hintText && (
                      <span className={'session-opt-dir' + (hint.matched ? ' is-match' : '')} title={hintText} aria-hidden="true">
                        <bdi dir="ltr">{hintText}</bdi>
                      </span>
                    )}
                    <span className="sr-only">, </span>
                    <MuxBadge kind="acp" size={12} className="session-opt-kind" />
                  </span>
                ),
              }
            })}
            onChange={switchAcpHost}
          />
        </div>
      )
      const extra = acpHostMissing ? (
        <p className="err new-agent-field-err" role="alert">
          {t('newAgent.acpHostDeleted')}
        </p>
      ) : null
      return { chip, extra }
    }
    if (terminalPending && !terminalPickable) {
      return {
        chip: (
          <div className="new-agent-draft-host-chip">
            <span className="sr-only">{t('newAgent.where')}</span>
            <div className="new-agent-session-static new-agent-ghost-chip" role="status" aria-busy="true">
              <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
              <span>{t(terminalHostReconnecting ? 'newAgent.herdrReconnecting' : 'newAgent.loadingSessions')}</span>
            </div>
          </div>
        ),
        extra: null,
      }
    }
    if (
      !(
        terminalPickable ||
        sess ||
        createKind ||
        selectedDiscoveredShell ||
        attachableDiscoveredShells.length > 0 ||
        sessionGone ||
        terminalHostUnavailable
      )
    ) {
      return { chip: null, extra: null }
    }
    if (showStaticSession && sess && !sessionGone && !terminalHostUnavailable) {
      return {
        chip: (
          <div className="new-agent-draft-host-chip">
            <span className="sr-only">{t(sess.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')}</span>
            <div ref={staticSessionRef} tabIndex={-1} className="new-agent-session-static new-agent-ghost-chip">
              <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
              <SessionOptionRow session={sess} hostOnly={sess.persistence === 'tmux'} />
            </div>
          </div>
        ),
        extra: preflightBackendWarn ? (
          <p className="err new-agent-field-err" role="status">
            {preflightBackendWarn}
          </p>
        ) : null,
      }
    }
    const existingOptions: ListboxOption<string>[] = [
      ...hostScopedExisting.map((s) => {
        const hDirs = dedupeHostDirs(computeHostDirs(s, local))
        const hDef = computeHostDefaultDir(s, local)
        const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
        const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
        return {
          value: s.id,
          text: sessionOptionLabel(s),
          render: <SessionOptionRow session={s} dirHint={hintText} dirHintMatched={hint.matched} />,
        }
      }),
      ...attachableDiscoveredShells.map((sh) => {
        const labelInput = discoveredShellLabelInput(sh)
        const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: sh.host_id }, local))
        const hDef = computeHostDefaultDir({ id: '', host_id: sh.host_id }, local)
        const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
        const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
        return {
          value: discoveredShellOptionValue(sh),
          text: sessionOptionLabel(labelInput),
          render: <SessionOptionRow session={labelInput} dirHint={hintText} dirHintMatched={hint.matched} />,
        }
      }),
    ]
    const fallbackNewHost = terminalHostUnavailable && newMuxOptions.length === 0 ? eligibleNewHosts[0] ?? null : null
    const displayedNewMuxOptions =
      newMuxOptions.length > 0
        ? newMuxOptions
        : fallbackNewHost
          ? resolveHostNewMuxOptions(fallbackNewHost, allSessions)
          : []
    const newOptions: ListboxOption<string>[] = displayedNewMuxOptions.map((opt, idx) => {
      const muxKind = opt.kind === 'herdr_new' ? 'herdr' : 'tmux'
      const actionLabel = t(opt.kind === 'herdr_new' ? 'picker.herdrNew' : 'picker.tmuxNew')
      return {
        value: opt.kind === 'herdr_new' ? NEW_HERDR_SESSION_VALUE : NEW_TMUX_SESSION_VALUE,
        text: `${actionLabel} · ${muxKind}`,
        separator: existingOptions.length > 0 && idx === 0,
        render: (
          <span className="session-opt is-new-action" data-mux={muxKind}>
            <Plus size={15} className="session-opt-ic" aria-hidden="true" />
            <span className="session-opt-main">
              <span className="session-opt-name">{actionLabel}</span>
            </span>
            <span className="sr-only">, </span>
            <MuxBadge kind={muxKind} size={12} className="session-opt-kind" />
          </span>
        ),
      }
    })
    const sessionSelectOptions = [...existingOptions, ...newOptions]
    const sessionLabelText = t(sess?.persistence === 'tmux' ? 'newAgent.whereTmux' : 'newAgent.where')
    const sessionTriggerContent = sess ? (
      <span className="new-agent-host-chip-inner">
        <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
        <SessionOptionRow session={sess} />
      </span>
    ) : selectedDiscoveredShell ? (
      <span className="new-agent-host-chip-inner">
        <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
        <SessionOptionRow session={discoveredShellLabelInput(selectedDiscoveredShell)} />
      </span>
    ) : createKind ? (
      <span className="new-agent-host-chip-inner">
        <Monitor size={14} className="new-agent-top-ic" aria-hidden="true" />
        <span>{t(createKind === 'herdr_new' ? 'picker.herdrNew' : 'picker.tmuxNew')}</span>
      </span>
    ) : undefined
    const chip = (
      <div
        className="new-agent-draft-host-chip"
        onFocus={() => {
          sessionFieldHadFocusRef.current = true
        }}
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
            sessionFieldHadFocusRef.current = false
          }
        }}
      >
        <span id="new-agent-session-label" className="sr-only">{sessionLabelText}</span>
        <ListboxSelect
          id="new-agent-session-select"
          label={sessionLabelText}
          labelledBy="new-agent-session-label"
          value={sess || createKind || selectedDiscoveredShell ? sid : ''}
          placeholder={t(terminalPickable && !terminalHostReconnecting ? 'newAgent.loadingSessions' : 'newAgent.selectSession')}
          triggerContent={sessionTriggerContent}
          className="new-agent-ghost-chip new-agent-host-trigger"
          popMinWidth={360}
          disabled={busy}
          invalid={sessionGone || terminalHostUnavailable}
          fallbackFocus={() =>
            staticSessionRef.current ??
            formRef.current?.querySelector<HTMLElement>(
              'button:not(:disabled), input:not(:disabled), textarea:not(:disabled)',
            ) ??
            null
          }
          options={sessionSelectOptions}
          onChange={switchTargetSession}
        />
      </div>
    )
    const hasExtra =
      terminalHostReconnecting ||
      terminalHostUnavailable ||
      sessionGone ||
      !!preflightBackendWarn ||
      Boolean(createKind && selectedNewHost)
    const extra = hasExtra ? (
      <div className="new-agent-draft-top-extra">
        {terminalHostReconnecting && (
          <p className="hint" role="status">
            {t('newAgent.terminalHostReconnecting', {
              name: resolvedTerminalHostName || terminalTargetHostObj?.name || String(resolvedTerminalHostId ?? ''),
            })}
          </p>
        )}
        {terminalHostUnavailable && (
          <p className="err new-agent-field-err" role="alert">
            {t('newAgent.hostNoSession', {
              name: resolvedTerminalHostName || terminalTargetHostObj?.name || String(resolvedTerminalHostId ?? ''),
            })}
          </p>
        )}
        {!terminalHostUnavailable && sessionGone && (
          <p className="err new-agent-field-err" role="alert">
            {t('newAgent.sessionGone')}
          </p>
        )}
        {!terminalHostUnavailable && !sessionGone && preflightBackendWarn && (
          <p className="err new-agent-field-err" role="status">
            {preflightBackendWarn}
          </p>
        )}
        {createKind && selectedNewHost && (
          <div className="new-agent-new-session">
            {(canCreateForLockedHost || canCreateForUnlockedInitialHost || canCreateWithoutSessions) && (
              <p className="hint">
                {canCreateForLockedHost || canCreateForUnlockedInitialHost
                  ? t('newAgent.hostNoSessionCreateHint', { name: selectedNewHost.name })
                  : t('newAgent.noSessionsCreateHint')}
              </p>
            )}
            {!hostLock && eligibleNewHosts.length > 1 && (
              <div className="field">
                <span id="new-agent-new-host-label">{t('newAgent.newSessionHost')}</span>
                <ListboxSelect
                  id="new-agent-new-host-select"
                  label={t('newAgent.newSessionHost')}
                  labelledBy="new-agent-new-host-label"
                  value={String(selectedNewHost.id)}
                  disabled={busy}
                  options={eligibleNewHosts.map((h) => {
                    const hDirs = dedupeHostDirs(computeHostDirs({ id: '', host_id: h.id }, local))
                    const hDef = computeHostDefaultDir({ id: '', host_id: h.id }, local)
                    const hint = resolveHostOptionDirHint(dir, hDirs, hDef)
                    const hintText = hint.path && hint.path !== '~/' ? formatShortDir(hint.path) : undefined
                    return {
                      value: String(h.id),
                      text: `${h.name} (${h.username}@${h.address})`,
                      render: (
                        <span className="session-opt">
                          <span className="session-opt-main mux-name">
                            <span className="session-opt-host">{h.name}</span>
                            <span className="session-opt-sep" aria-hidden="true"> · </span>
                            <span className="sr-only">, </span>
                            <span className="session-opt-name">{h.username}@{h.address}</span>
                          </span>
                          {hintText && (
                            <span
                              className={'session-opt-dir' + (hint.matched ? ' is-match' : '')}
                              title={hint.path}
                            >
                              <bdi dir="ltr">{hintText}</bdi>
                            </span>
                          )}
                        </span>
                      ),
                    }
                  })}
                  onChange={(val) => {
                    cancelPendingStart()
                    setTerminalUserPicked(true)
                    hostPickedRef.current = true
                    const nextHostId = Number(val)
                    if (nextHostId > 0) {
                      setNewHostId(nextHostId)
                      setNewSessionNameErr('')
                      setError('')
                    }
                  }}
                />
              </div>
            )}
            <label className="field" htmlFor="new-agent-new-session-name">
              <span>{t('picker.newName')}</span>
              <input
                id="new-agent-new-session-name"
                className="input"
                type="text"
                maxLength={256}
                autoComplete="off"
                spellCheck={false}
                disabled={busy}
                value={newSessionName}
                placeholder={t('newAgent.newSessionNamePlaceholder')}
                aria-invalid={!!effectiveNewNameErr || undefined}
                aria-describedby={effectiveNewNameErr ? 'new-agent-new-session-err' : undefined}
                onChange={(e) => {
                  cancelPendingStart()
                  setNewSessionName(e.target.value)
                  if (newSessionNameErr) setNewSessionNameErr('')
                }}
              />
            </label>
            {effectiveNewNameErr && (
              <div id="new-agent-new-session-err" className="err" role="alert">
                <span>{effectiveNewNameErr}</span>
                {matchedTakenDiscoveredShell && (
                  <>
                    {' '}
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busy}
                      onClick={() => switchTargetSession(discoveredShellOptionValue(matchedTakenDiscoveredShell))}
                    >
                      {t('newAgent.useExistingSession')}
                    </button>
                  </>
                )}
              </div>
            )}
            {tmuxNewNamePreview && (
              <p className="hint">{t('sessionRename.willSaveAs', { name: tmuxNewNamePreview })}</p>
            )}
            {!effectiveNewNameErr && !tmuxNewNamePreview && (
              <p className="hint">
                {t(createKind === 'herdr_new' ? 'picker.nameRule.herdrOnly' : 'picker.nameRule.tmuxOnly')}
              </p>
            )}
          </div>
        )}
      </div>
    ) : null
    return { chip, extra }
  })()
  const closedDraftModelText =
    modelChoice === ''
      ? hostModelDisplay || t('newAgent.hmDefaultShort')
      : modelChoice === CUSTOM_MODEL
        ? customModel.trim() || t('newAgent.modelCustom')
        : selectedAliasMapped
          ? `${selectedModelDisplay} · ${selectedAliasRunsLabel}`
          : selectedModelDisplay
  const closedDraftIconModelStr =
    modelChoice === ''
      ? hostModelDisplay ? hostModelIconArg : undefined
      : modelChoice === CUSTOM_MODEL
        ? customModel.trim() || undefined
        : selectedModelIconArg
  const closedDraftIconDescStr =
    modelChoice === ''
      ? hostModelDisplay || undefined
      : modelChoice === CUSTOM_MODEL
        ? undefined
        : selectedModelIconDesc
  const closedDraftEffortText =
    !effortState.visible || effortState.disabled
      ? ''
      : effortChoice !== ''
        ? effortName(effortChoice)
        : effortState.defaultEffort
          ? effortName(effortState.defaultEffort)
          : ''
  const draftEffortSegOptions = effortState.visible
    ? [
        { value: '', label: t('newAgent.hmDefaultTag') },
        ...effortState.efforts.map((e) => ({ value: e.level, label: effortName(e.level) })),
      ]
    : []
  const draftModelTriggerTitle = [
    `${t(`newAgent.kind.${kind}`)} · ${closedDraftModelText}${closedDraftEffortText ? ` · ${closedDraftEffortText}` : ''}`,
    modelTriggerTitle && modelTriggerTitle !== closedDraftModelText ? modelTriggerTitle : '',
  ]
    .filter(Boolean)
    .join(' — ')
  const draftSendHintText =
    composerEnter === 'send' && first.trim().length > 0
      ? '↵'
      : isMacPlatform
        ? '⌘↵'
        : 'Ctrl+↵'
  const canCancelWaitingPreflight = waitingPreflight && !busy && !creatingSession
  const draftLaunchBtnTitle = draftUploads.hasInFlight
    ? t('newAgent.uploadingAttachments')
    : canCancelWaitingPreflight
      ? t('newAgent.cancelLaunch')
      : !busy && !terminalPending && !checkingUncertain && !creatingSession
        ? composerEnter === 'send' && first.trim().length > 0
          ? t('newAgent.launchWithEnter', { label: draftLaunchLabel })
          : t('newAgent.launchWithModEnter', { label: draftLaunchLabel, mod: isMacPlatform ? '⌘' : 'Ctrl+' })
        : draftLaunchLabel
  const formNode = (
      <form
        ref={formRef}
        className={
          'new-agent' +
          (isHistoryTab ? ' is-history' : '') +
          (isDraftComposer ? ' is-draft-tab' : '') +
          (isComposerSheet ? ' is-composer-sheet-form' : '') +
          (mode !== 'tab' && isFileDropping ? ' is-dropping' : '')
        }
        data-hosts-loaded={hostsLoaded ? '1' : '0'}
        onSubmit={submit}
        onKeyDown={onFormKeyDown}
        onPaste={handleFormPaste}
        onDragEnter={mode !== 'tab' ? handleDropDragEnter : undefined}
        onDragOver={mode !== 'tab' ? handleDropDragOver : undefined}
        onDragLeave={mode !== 'tab' ? handleDropDragLeave : undefined}
        onDrop={mode !== 'tab' ? handleDropFiles : undefined}
      >
        <input
          ref={attachFileRef}
          type="file"
          multiple
          className="sr-only"
          tabIndex={-1}
          onChange={(e) => {
            const list = [...(e.currentTarget.files ?? [])]
            e.currentTarget.value = ''
            if (list.length > 0) {
              cancelPendingStart()
              draftUploads.enqueue(list)
            }
          }}
        />
        {parent && (
          <p className="new-agent-parent">
            <GitFork size={14} aria-hidden="true" />
            <span>{t('newAgent.subagentUnder', { name: parent.title })}</span>
          </p>
        )}
        {isDraftComposer ? (
          isHistoryTab ? (
            <div className="new-agent-draft-subbar">
              {showNarrowPreview ? (
                <div className="new-agent-draft-back-row">
                  <button
                    type="button"
                    className="icon-btn hist-back"
                    onClick={returnToHistoryList}
                    aria-label={t('newAgent.history.backToList')}
                  >
                    <ChevronDown size={18} className="hist-ic-left" aria-hidden="true" />
                  </button>
                  <span className="new-agent-draft-back-title">{t('newAgent.history.previewTitle')}</span>
                </div>
              ) : (
                <div className="new-agent-draft-back-row">
                  <button
                    id="new-agent-back-to-new-btn"
                    type="button"
                    className="new-agent-ghost-chip new-agent-draft-back-btn"
                    onClick={() => {
                      cancelPendingStart()
                      setTab('new')
                    }}
                  >
                    <ArrowLeft size={14} aria-hidden="true" />
                    <span>{t('newAgent.hmBackToNew')}</span>
                  </button>
                  <span className="new-agent-dot-sep" aria-hidden="true">·</span>
                  <span className="new-agent-draft-back-title">{t('newAgent.tab.resume')}</span>
                </div>
              )}
              {isComposerSheet && (
                <button
                  type="button"
                  className="icon-btn dialog-x new-agent-sheet-close"
                  onClick={close}
                  disabled={busy}
                  aria-label={t('common.close')}
                  title={t('common.close')}
                >
                  <X size={18} aria-hidden="true" />
                </button>
              )}
            </div>
          ) : isComposerSheet ? (
            <div className="new-agent-sheet-head">
              <h2 className="new-agent-sheet-title">
                <Bot size={16} aria-hidden="true" />
                <span>{t('newAgent.draftTabTitle')}</span>
              </h2>
              <div className="new-agent-sheet-head-acts">
                <button
                  id="new-agent-history-btn"
                  type="button"
                  className="new-agent-ghost-chip new-agent-history-btn"
                  aria-label={t('newAgent.tab.resume')}
                  title={t('newAgent.tab.resume')}
                  disabled={busy}
                  onClick={() => {
                    cancelPendingStart()
                    setTab('resume')
                  }}
                >
                  <History size={14} aria-hidden="true" />
                  <span>{t('newAgent.tab.resume')}</span>
                </button>
                <button
                  type="button"
                  className="icon-btn dialog-x new-agent-sheet-close"
                  onClick={close}
                  disabled={busy}
                  aria-label={t('common.close')}
                  title={t('common.close')}
                >
                  <X size={18} aria-hidden="true" />
                </button>
              </div>
            </div>
          ) : null
        ) : isHistoryTab ? (
          <div className={'hist-head' + (showNarrowPreview ? ' is-preview' : '')}>
            {showNarrowPreview ? (
              <>
                <button
                  type="button"
                  className="icon-btn hist-back"
                  onClick={returnToHistoryList}
                  aria-label={t('newAgent.history.backToList')}
                >
                  <ChevronDown size={18} className="hist-ic-left" aria-hidden="true" />
                </button>
                <h2>{t('newAgent.history.previewTitle')}</h2>
              </>
            ) : (
              <>
                <h2>{t('newAgent.title')}</h2>
                <div className="seg hist-seg" role="tablist" aria-label={t('newAgent.title')}>
                  <button
                    type="button"
                    role="tab"
                    aria-selected={false}
                    aria-pressed={false}
                    onClick={() => {
                      cancelPendingStart()
                      setTab('new')
                    }}
                  >
                    {t('newAgent.tab.new')}
                  </button>
                  <button
                    type="button"
                    role="tab"
                    aria-selected={true}
                    aria-pressed={true}
                    onClick={() => {
                      cancelPendingStart()
                      setTab('resume')
                    }}
                  >
                    {t('newAgent.tab.resume')}
                  </button>
                </div>
              </>
            )}
            <button
              type="button"
              className="icon-btn dialog-x hist-close"
              onClick={close}
              disabled={busy}
              aria-label={t('common.close')}
              title={t('common.close')}
            >
              <X size={18} />
            </button>
          </div>
        ) : !parent ? (
          <div className="seg" role="tablist" aria-label={t('newAgent.title')}>
            <button
              type="button"
              role="tab"
              aria-selected={tab === 'new'}
              aria-pressed={tab === 'new'}
              onClick={() => {
                cancelPendingStart()
                setTab('new')
              }}
            >
              {t('newAgent.tab.new')}
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={tab === 'resume'}
              aria-pressed={tab === 'resume'}
              onClick={() => {
                cancelPendingStart()
                setTab('resume')
              }}
            >
              {t('newAgent.tab.resume')}
            </button>
          </div>
        ) : null}
        {!isDraftComposer && sessionTargetField}
        {parent && (
          <div className="field">
            <span>{t('newAgent.placement')}</span>
            <div className="seg" role="radiogroup" aria-label={t('newAgent.placement')}>
              {(['split', 'workspace'] as const).map((p) => (
                <button
                  key={p}
                  type="button"
                  role="radio"
                  aria-checked={placement === p}
                  aria-pressed={placement === p}
                  onClick={() => {
                    cancelPendingStart()
                    setPlacement(p)
                  }}
                >
                  {t(`newAgent.placement.${p}`)}
                </button>
              ))}
            </div>
            <p className="hint">{t(`newAgent.placementHint.${placement}`)}</p>
          </div>
        )}

        {tab === 'new' ? (
          isDraftComposer ? (
            <div className="new-agent-draft-body">
              <div className="new-agent-draft-center" data-none-installed={noneInstalled ? '1' : undefined}>
                {mode === 'tab' && !noneInstalled && (
                  <div className="new-agent-draft-mascot-row">
                    <span
                      className={
                        'new-agent-draft-mascot-stage' +
                        (busy || waitingPreflight
                          ? ' is-launching'
                          : dictation.busy || (draftPromptFocused && first.length > 0) || hmPickerOpen || agyRunModePopOpen
                            ? ' is-listening'
                            : '') +
                        (dictation.busy ? ' is-dictating' : '') +
                        (first.trim().length > 0 ? ' has-prompt' : '')
                      }
                      title={t('settings.about.petHint')}
                      onClick={handlePetDraftMascot}
                    >
                      <span className="new-agent-draft-mascot-posture">
                        <CorralMascot
                          variant="chibi"
                          mood={draftMascotPetted || busy || waitingPreflight ? 'petted' : 'alert'}
                          height={72}
                        />
                      </span>
                      <span className="new-agent-draft-mascot-shadow" aria-hidden="true" />
                    </span>
                  </div>
                )}
                {/* Zone 1: Borderless Top Execution Context Row */}
                <div className="new-agent-draft-top">
                  <div className="new-agent-draft-top-left">
                    {draftSessionChipAndExtra.chip}
                    {!noneInstalled && draftFolderChip}
                    {!noneInstalled && draftWtChip}
                  </div>
                  {!isComposerSheet && (
                    <div className="new-agent-draft-top-right">
                      <button
                        id="new-agent-history-btn"
                        type="button"
                        className="new-agent-ghost-chip new-agent-history-btn"
                        aria-label={t('newAgent.tab.resume')}
                        title={t('newAgent.tab.resume')}
                        disabled={busy}
                        onClick={() => {
                          cancelPendingStart()
                          setTab('resume')
                        }}
                      >
                        <History size={13.5} aria-hidden="true" />
                        <span>{t('newAgent.tab.resume')}</span>
                      </button>
                    </div>
                  )}
                </div>
                {draftSessionChipAndExtra.extra}

                {/* Zone 2: Center Hero Composer Card (sole bordered surface) */}
                {noneInstalled ? (
                  renderNoneInstalledBox()
                ) : (
                  <>
                    <div className="new-agent-speech-anchor">
                      <DictationBar dictation={dictation} isTouch={isCoarsePointer} floatingDesktop={!isCoarsePointer} />
                    </div>
                    <SpeechNoticeDialog dictation={dictation} />
                    <div
                      className={
                        'new-agent-draft-composer' +
                        (isFileDropping ? ' is-dropping' : '') +
                        (busy || waitingPreflight ? ' is-busy' : '') +
                        (hasAttachStrip ? ' has-attach' : '')
                      }
                    >
                      <AttachStrip
                        draft={first}
                        sid={sess?.id ?? ''}
                        host={activeHostId}
                        onRemove={(l) => {
                          cancelPendingStart()
                          const next = takeOut(firstRef.current, l)
                          firstRef.current = next
                          setFirst(next)
                        }}
                        onOpen={handleOpenAttachment}
                        going={draftUploads.items}
                        onRetry={retryDraftUpload}
                        onCancel={draftUploads.cancel}
                      />
                      <textarea
                        ref={draftInputRef}
                        id="new-agent-first-input"
                        className="new-agent-draft-input"
                        rows={1}
                        value={first}
                        readOnly={busy}
                        aria-label={t('newAgent.first')}
                        placeholder={firstPlaceholderText}
                        onFocus={() => setDraftPromptFocused(true)}
                        onBlur={() => setDraftPromptFocused(false)}
                        onChange={(e) => handleFirstChange(e.target.value)}
                        onPaste={handleFirstPaste}
                        onKeyDown={handleFirstKeyDown}
                      />
                      <div className="new-agent-draft-toolbar">
                        <div className="new-agent-draft-triggers">
                          <button
                            type="button"
                            className="new-agent-attach-btn"
                            disabled={busy || !draftUploadTarget}
                            aria-label={t('newAgent.attachFiles')}
                            title={t('newAgent.attachFiles')}
                            onClick={() => attachFileRef.current?.click()}
                          >
                            <Paperclip size={15} aria-hidden="true" />
                          </button>
                          <NewAgentHarnessModelPicker
                            kind={kind}
                            installedCount={visibleKinds.length}
                            modelChoice={modelChoice}
                            customModel={customModel}
                            disabled={busy}
                            inSession={inSession}
                            parent={Boolean(parent)}
                            effectiveHostAgents={effectiveHostAgents}
                            unknownKindSet={unknownKindSet}
                            launchInfo={launchInfo}
                            catalogs={hmCatalogsByKind}
                            agyTransport={effectiveAgyTransport}
                            acpAvailability={acpAvailability}
                            otherHostHasAcp={otherHostHasAcp}
                            acpSetupAction={acpSetupAction}
                            canOpenCorraldSetup={Boolean(acpSetupHost)}
                            recheckingAgents={recheckingAgents}
                            recheckErr={recheckErr}
                            activeHostId={activeHostId}
                            copiedGuide={copiedGuide}
                            triggerTitle={draftModelTriggerTitle}
                            closedModelText={closedDraftModelText}
                            closedEffortText={closedDraftEffortText}
                            effortVisible={effortState.visible}
                            effortDisabled={effortState.disabled}
                            effortDisabledReason={effortDisabledReasonText}
                            effortChoice={effortChoice}
                            effortOptions={draftEffortSegOptions}
                            onSelectEffort={(v) => {
                              cancelPendingStart()
                              if (v !== '') markKindPickedManually(kind)
                              setEffortChoice(v)
                            }}
                            agySandbox={pickerAgySandbox}
                            onToggleAgySandbox={(next) => {
                              cancelPendingStart()
                              if (effectiveAgyTransport === 'acp') setAgyAcpSandbox(next)
                              else setAgySandbox(next)
                            }}
                            acpUnavailableText={
                              !acpAvailability.available
                                ? t(agyAcpReasonI18nKey(acpAvailability.reason) as I18nKey)
                                : undefined
                            }
                            acpSetupBtnLabel={
                              acpSetupAction ? t(agyCorraldSetupCtaI18nKey(acpSetupAction) as I18nKey) : undefined
                            }
                            iconModelStr={closedDraftIconModelStr}
                            iconDescStr={closedDraftIconDescStr}
                            fetchingCurrentModels={fetchingModels && modelChoice === '' && cachedModels.length === 0}
                            onCopyGuide={(k, cmd) => void copyGuideCmd(k, cmd)}
                            onRecheckAgents={() => void recheckHostAgents()}
                            onPreviewKind={(k) => loadHarnessCatalog(k)}
                            onSearchAllHarnesses={() => {
                              for (const k of STARTABLE_AGENT_KINDS) loadHarnessCatalog(k)
                            }}
                            onRefreshKind={(k) => loadHarnessCatalog(k, { forceRefresh: true })}
                            onSelectAgyTransport={selectAgyTransport}
                            onOpenCorraldSetup={() => openCorraldSetup(acpSetupHost, acpAvailability.reason)}
                            onCommit={handlePickerCommit}
                            onOpenChange={setHmPickerOpen}
                          />
                          {kind === 'agy' ? (
                            <div className="field new-agent-perm-field">
                              <span id="new-agent-agy-mode-label" className="sr-only">{t('newAgent.agyMode')}</span>
                              <ListboxSelect
                                id="new-agent-agy-mode-select"
                                label={t('newAgent.agyMode')}
                                labelledBy="new-agent-agy-mode-label"
                                title={t(`newAgent.permission.${agyMode || 'default'}` as 'newAgent.permission.default')}
                                className={
                                  'new-agent-perm-trigger' +
                                  (!agyMode ? ' is-default-icon' : agyMode === 'plan' ? ' is-plan' : ' is-elevated')
                                }
                                value={agyMode}
                                options={agyModeOptions}
                                triggerContent={
                                  !agyMode ? (
                                    <span className="new-agent-agy-mode-val is-icon-only">
                                      <Shield size={15} className="new-agent-trigger-ic" aria-hidden="true" />
                                    </span>
                                  ) : (
                                    <span className="new-agent-agy-mode-val">
                                      <Shield size={13.5} className="new-agent-trigger-ic" aria-hidden="true" />
                                      <span className="new-agent-chip-val">
                                        {t(`newAgent.permPill.${agyMode}` as I18nKey)}
                                      </span>
                                    </span>
                                  )
                                }
                                disabled={busy}
                                onChange={(v) => {
                                  cancelPendingStart()
                                  const nextMode = (v === 'accept-edits' || v === 'auto' || v === 'plan' ? v : '') as AgyStartupMode
                                  setAgyMode(nextMode)
                                  setPermissionMode((nextMode || 'default') as DraftPermissionMode)
                                  setPermissionResetNotice(false)
                                }}
                              />
                            </div>
                          ) : cliDraftCaps.permissionModes.length > 1 ? (
                            <div className="field new-agent-perm-field">
                              <span id="new-agent-perm-mode-label" className="sr-only">{t('newAgent.permissionMode')}</span>
                              <ListboxSelect
                                id="new-agent-perm-mode-select"
                                label={t('newAgent.permissionMode')}
                                labelledBy="new-agent-perm-mode-label"
                                title={t(`newAgent.permission.${permissionMode || 'default'}` as 'newAgent.permission.default')}
                                className={
                                  'new-agent-perm-trigger' +
                                  (!permissionMode || permissionMode === 'default'
                                    ? ' is-default-icon'
                                    : permissionMode === 'plan'
                                      ? ' is-plan'
                                      : ' is-elevated')
                                }
                                value={permissionMode}
                                disabled={busy}
                                triggerContent={
                                  !permissionMode || permissionMode === 'default' ? (
                                    <span className="new-agent-agy-mode-val is-icon-only">
                                      <Shield size={15} className="new-agent-trigger-ic" aria-hidden="true" />
                                    </span>
                                  ) : (
                                    <span className="new-agent-agy-mode-val">
                                      <Shield size={13.5} className="new-agent-trigger-ic" aria-hidden="true" />
                                      <span className="new-agent-chip-val">
                                        {t(`newAgent.permPill.${permissionMode}` as I18nKey)}
                                      </span>
                                    </span>
                                  )
                                }
                                options={cliDraftCaps.permissionModes.map((pm) => ({
                                  value: pm,
                                  text: t(`newAgent.permission.${pm}` as 'newAgent.permission.default'),
                                }))}
                                onChange={(v) => {
                                  cancelPendingStart()
                                  setPermissionMode(v as DraftPermissionMode)
                                  setPermissionResetNotice(false)
                                }}
                              />
                            </div>
                          ) : null}
                          <button
                            type="button"
                            className={'new-agent-more-toggle new-agent-draft-more-btn' + (label.trim() ? ' has-value' : '')}
                            title={t('newAgent.more')}
                            aria-label={t('newAgent.more')}
                            aria-expanded={moreOpen}
                            aria-controls="new-agent-more-panel"
                            onClick={() => setMoreOpen((v) => !v)}
                          >
                            <MoreHorizontal size={15} aria-hidden="true" />
                            {label.trim() && <span className="new-agent-more-dot" aria-hidden="true" />}
                          </button>
                        </div>
                        <div className="new-agent-draft-actions dialog-actions">
                          <MicButton dictation={micDictation} isTouch={isCoarsePointer} disabled={busy} />
                          <span className="new-agent-send-hint" aria-hidden="true">
                            {draftSendHintText}
                          </span>
                          <button
                            type="submit"
                            className={
                              'new-agent-launch-circle' +
                              (busy || waitingPreflight ? ' is-busy' : '') +
                              (canCancelWaitingPreflight ? ' is-cancelable' : '')
                            }
                            title={draftLaunchBtnTitle}
                            aria-label={canCancelWaitingPreflight ? t('newAgent.cancelLaunch') : draftLaunchLabel}
                            aria-busy={busy || waitingPreflight || undefined}
                            disabled={busy || creatingSession || (!canCancelWaitingPreflight && submitDisabled) || intentLockResend}
                            onClick={
                              canCancelWaitingPreflight
                                ? (e) => {
                                    e.preventDefault()
                                    cancelPendingStart()
                                  }
                                : undefined
                            }
                          >
                            {canCancelWaitingPreflight ? (
                              <span className="new-agent-launch-busy" aria-hidden="true">
                                <Loader2 size={16} className="spin new-agent-launch-spin" />
                                <Square size={7} fill="currentColor" strokeWidth={0} className="new-agent-launch-stop" />
                              </span>
                            ) : busy || creatingSession ? (
                              <Loader2 size={16} className="spin" aria-hidden="true" />
                            ) : (
                              <svg
                                width="16"
                                height="16"
                                viewBox="0 0 20 20"
                                fill="none"
                                stroke="currentColor"
                                strokeWidth="2.1"
                                strokeLinecap="round"
                                strokeLinejoin="round"
                                aria-hidden="true"
                              >
                                <path d="M10 15V5M5.8 9.2L10 5l4.2 4.2" />
                              </svg>
                            )}
                            <span className="sr-only">{canCancelWaitingPreflight ? t('newAgent.cancelLaunch') : draftLaunchLabel}</span>
                          </button>
                        </div>
                      </div>
                      <div className="new-agent-draft-more-panel" id="new-agent-more-panel" hidden={!moreOpen}>
                        {labelField}
                        {isComposerSheet && worktreeField(true)}
                        {kind === 'agy' && (Boolean(parent) || inSession) && (
                          <label className="check">
                            <input
                              type="checkbox"
                              checked={effectiveAgySandbox}
                              disabled={busy}
                              onChange={(e) => {
                                cancelPendingStart()
                                if (isAgyAcpLaunch) setAgyAcpSandbox(e.target.checked)
                                else setAgySandbox(e.target.checked)
                              }}
                            />
                            <span>{t(isAgyAcpLaunch ? 'newAgent.agyAcpSandbox' : 'newAgent.agySandbox')}</span>
                          </label>
                        )}
                        {kind !== 'agy' && cliDraftCaps.permissionModes.length <= 1 && (
                          <p className="hint new-agent-more-perm-note">{t('newAgent.permissionPostLaunch')}</p>
                        )}
                      </div>
                      {isFileDropping && (
                        <div className="new-agent-drop-overlay" aria-hidden="true">
                          {t('newAgent.dropToAttach')}
                        </div>
                      )}
                    </div>
                  </>
                )}

                {/* Conditional feedback strip below card (only mounted when feedback is active) */}
                {Boolean(
                  crossHostDirSuggestNode ||
                    preflightDirWarn ||
                    (!noneInstalled && (preflightKindMissing || preflightBlockedKind)) ||
                    agyAcpUnavailableNotice ||
                    launchStageBarNode ||
                    (!noneInstalled && agentSupportsStartupModel(kind) && modelRefreshNoticeNode) ||
                    isDevinNew ||
                    permissionResetBanner,
                ) && (
                  <div className="new-agent-draft-bottom">
                    {crossHostDirSuggestNode}
                    {renderPreflightDirWarn()}
                    {!noneInstalled && (preflightKindMissing || preflightBlockedKind) && (
                      <p className="err new-agent-field-err" role="status">
                        {t('newAgent.kindNotInstalled', { agent: t(`newAgent.kind.${preflightKindMissing ? kind : preflightBlockedKind!}`) })}
                      </p>
                    )}
                    {agyAcpUnavailableNotice}
                    {launchStageBarNode}
                    {!noneInstalled && agentSupportsStartupModel(kind) && modelRefreshNoticeNode}
                    {isDevinNew && <p className="hint">{t('newAgent.firstHintDevin')}</p>}
                    {permissionResetBanner}
                  </div>
                )}
              </div>
            </div>
          ) : parent ? (
            <>
              {dirField}
              {worktreeField(false)}
              {kindField}
              {modelField}
              {permissionModeField}
              {agyOptionsField}
              {permissionResetBanner}
              {labelField}
              {firstField}
            </>
          ) : (
            <>
              {dirField}
              {kindField}
              {modelField}
              {agyOptionsField}
              {permissionResetBanner}
              <div className="new-agent-more">
                <div className="new-agent-more-head">
                  <button type="button" className="new-agent-more-toggle" aria-expanded={moreOpen} aria-controls="new-agent-more-panel" onClick={() => setMoreOpen((v) => !v)}>
                    <ChevronDown size={14} className="new-agent-more-caret" aria-hidden="true" />
                    <span>{t('newAgent.more')}</span>
                  </button>
                  {!moreOpen && (
                    <span
                      className="new-agent-more-summary"
                      title={moreSummary || t('newAgent.morePlaceholder')}
                    >
                      {moreSummary || t('newAgent.morePlaceholder')}
                    </span>
                  )}
                </div>
                {!moreOpen && (
                  <p className="hint new-agent-more-paste-hint">{t('newAgent.morePasteHint')}</p>
                )}
                <div className="new-agent-more-body" id="new-agent-more-panel" hidden={!moreOpen}>
                  {labelField}
                  {worktreeField(true)}
                  {firstField}
                </div>
              </div>
              {isFileDropping && !moreOpen && (
                <div className="new-agent-drop-overlay" aria-hidden="true">
                  {t('newAgent.dropToAttach')}
                </div>
              )}
            </>
          )
        ) : (
          <div className="hist-body">
            {!showNarrowPreview && (
              <div className="hist-bar">
                <div className="hist-search">
                  <Search size={15} className="hist-search-ic" aria-hidden="true" />
                  <input
                    ref={searchInput}
                    type="text"
                    value={searchQ}
                    placeholder={t('newAgent.searchPlaceholder')}
                    aria-label={t('newAgent.searchPlaceholder')}
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    onChange={(e) => setSearchQ(e.target.value)}
                    onKeyDown={onSearchKey}
                  />
                  {searchQ && (
                    <button
                      type="button"
                      className="icon-btn hist-search-clear"
                      onClick={() => {
                        setSearchQ('')
                        searchInput.current?.focus()
                      }}
                      aria-label={t('common.close')}
                    >
                      <X size={14} />
                    </button>
                  )}
                </div>
                <div className="hist-dds">
                  {hostScopedExisting.length > 1 && (
                    <button
                      type="button"
                      className={'hist-scope-btn' + (historyHostScope === 'all' ? ' is-on' : '')}
                      aria-pressed={historyHostScope === 'all'}
                      onClick={() => setHistoryHostScope((s) => (s === 'all' ? 'current' : 'all'))}
                    >
                      <span className="hist-dd-txt">
                        {t(historyHostScope === 'all' ? 'newAgent.history.allHosts' : 'newAgent.history.currentHost')}
                      </span>
                    </button>
                  )}
                  <Menu
                    label={t('newAgent.kind')}
                    heading={t('newAgent.kind')}
                    button={(open, toggle) => (
                      <button
                        type="button"
                        className={'hist-dd' + (kindFilters.length > 0 ? ' is-on' : '')}
                        aria-haspopup="menu"
                        aria-expanded={open}
                        onClick={toggle}
                      >
                        <span className="hist-dd-txt">{agentFilterLabel}</span>
                        <ChevronDown size={14} aria-hidden="true" />
                      </button>
                    )}
                    items={() => [
                      {
                        label: t('newAgent.history.allAgents'),
                        trail: kindFilters.length === 0 ? <Check size={14} /> : undefined,
                        onSelect: () => setKindFilters([]),
                      },
                      ...STARTABLE_AGENT_KINDS.map((k, idx) => {
                        const on = kindFilters.includes(k)
                        return {
                          label: t(`newAgent.kind.${k}`),
                          icon: <AgentGlyph program={k} />,
                          trail: on ? <Check size={14} /> : undefined,
                          sep: idx === 0,
                          keepOpen: true,
                          onSelect: () => {
                            setKindFilters((prev) => (prev.includes(k) ? prev.filter((x) => x !== k) : [...prev, k]))
                          },
                        }
                      }),
                    ]}
                  />
                  <Menu
                    label={t('newAgent.history.allProjects')}
                    heading={t('newAgent.history.allProjects')}
                    button={(open, toggle) => (
                      <button
                        type="button"
                        className={'hist-dd' + (projectFilter ? ' is-on' : '')}
                        aria-haspopup="menu"
                        aria-expanded={open}
                        onClick={toggle}
                      >
                        <span className="hist-dd-txt">{projectFilterLabel}</span>
                        <ChevronDown size={14} aria-hidden="true" />
                      </button>
                    )}
                    items={() => [
                      {
                        label: t('newAgent.history.allProjects'),
                        trail: !projectFilter ? <Check size={14} /> : undefined,
                        onSelect: () => setProjectFilter(''),
                      },
                      ...(projects.length > 0
                        ? projects.map((p, idx) => ({
                            label: p.name,
                            icon: <Folder size={14} aria-hidden="true" />,
                            trail: projectFilter === p.path ? <Check size={14} /> : undefined,
                            sep: idx === 0,
                            onSelect: () => setProjectFilter(p.path),
                          }))
                        : [
                            {
                              label: t('newAgent.history.noProjects'),
                              disabled: true,
                              sep: true,
                              onSelect: () => {},
                            },
                          ]),
                    ]}
                  />
                  <Menu
                    label={t('newAgent.history.allTime')}
                    heading={t('newAgent.history.allTime')}
                    button={(open, toggle) => (
                      <button
                        type="button"
                        className={'hist-dd' + (timePreset !== 'all' ? ' is-on' : '')}
                        aria-haspopup="menu"
                        aria-expanded={open}
                        onClick={toggle}
                      >
                        <span className="hist-dd-txt">{timeFilterLabel}</span>
                        <ChevronDown size={14} aria-hidden="true" />
                      </button>
                    )}
                    items={() => [
                      { label: t('newAgent.history.allTime'), trail: timePreset === 'all' ? <Check size={14} /> : undefined, onSelect: () => setTimePreset('all') },
                      { label: t('newAgent.history.today'), trail: timePreset === 'today' ? <Check size={14} /> : undefined, onSelect: () => setTimePreset('today') },
                      { label: t('newAgent.history.last7d'), trail: timePreset === '7d' ? <Check size={14} /> : undefined, onSelect: () => setTimePreset('7d') },
                      { label: t('newAgent.history.last30d'), trail: timePreset === '30d' ? <Check size={14} /> : undefined, onSelect: () => setTimePreset('30d') },
                      { label: t('newAgent.history.customTime'), sep: true, trail: timePreset === 'custom' ? <Check size={14} /> : undefined, onSelect: () => setTimePreset('custom') },
                    ]}
                  />
                </div>
              </div>
            )}
            {!showNarrowPreview && timePreset === 'custom' && (
              <div className="hist-dates">
                <label className="hist-date-fld">
                  <span>{t('newAgent.history.dateFrom')}</span>
                  <input type="date" className="input" value={customFrom} onChange={(e) => setCustomFrom(e.target.value)} />
                </label>
                <label className="hist-date-fld">
                  <span>{t('newAgent.history.dateTo')}</span>
                  <input type="date" className="input" value={customTo} onChange={(e) => setCustomTo(e.target.value)} />
                </label>
                {(customFrom || customTo) && (
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => {
                      setCustomFrom('')
                      setCustomTo('')
                    }}
                  >
                    {t('newAgent.history.clearDates')}
                  </button>
                )}
              </div>
            )}

            <div className={'hist-main' + (isNarrow ? (showNarrowPreview ? ' is-preview' : ' is-list') : '')}>
              <div
                ref={listScrollRef}
                className="hist-list"
                role="listbox"
                aria-label={t('newAgent.tab.resume')}
                onScroll={(e) => {
                  const el = e.currentTarget
                  if (!isSearchMode && listMore && !loadingMore && !poolBusy && el.scrollHeight - el.scrollTop - el.clientHeight < 120) {
                    void loadMoreList()
                  }
                }}
              >
                {activeWarnings.length > 0 && (
                  <div className="new-agent-warn-box hist-warn" role="status">
                    <div className="hist-warn-body">
                      {activeWarnings.map((w) => (
                        <p key={`${w.kind}:${w.code}`}>
                          {t(w.code === 'sqlite3_missing' ? 'newAgent.searchWarnSqlite3' : 'newAgent.searchWarnDb', {
                            agent: t(`newAgent.kind.${w.kind}` as 'newAgent.kind.codex'),
                          })}
                        </p>
                      ))}
                    </div>
                    <button
                      type="button"
                      className="btn btn-sm hist-warn-reload"
                      disabled={poolBusy || bodyBusy}
                      onClick={() => {
                        setListNext('')
                        setListMore(false)
                        setPoolRetryTick((x) => x + 1)
                        if (isSearchMode) {
                          void runBodySearch(false)
                        }
                      }}
                    >
                      {t('newAgent.history.reloadWarn')}
                    </button>
                  </div>
                )}
                {poolError && (visibleOlds.length > 0 || isSearchMode) && searchErrorBox}
                {!sessId ? (
                  <p className="hint hist-empty">{t('newAgent.resumeNeedsSession')}</p>
                ) : poolBusy && pool === null ? (
                  <p className="hint hist-empty">{t('common.loading')}</p>
                ) : !isSearchMode && visibleOlds.length === 0 && dedupedBodyHits.length === 0 && poolError ? (
                  searchErrorBox
                ) : isSearchMode ? (
                  <>
                    <div className="hist-day">{t('newAgent.history.metaHits', { n: visibleOlds.length })}</div>
                    {visibleOlds.map((o) => renderHistoryRow(o, false))}
                    {visibleOlds.length === 0 &&
                      !poolBusy &&
                      !listMore &&
                      bodyStatus === 'done' &&
                      bodySearchSig === historyFilterSig &&
                      dedupedBodyHits.length === 0 &&
                      !bodyBusy &&
                      !bodyMore && (
                        <p className="hint hist-empty">{t('newAgent.noMatch')}</p>
                      )}
                    {/* Not searched yet: no heading, as its "0" would read as "nothing found". The button below starts or repeats the search. */}
                    {(bodyBusy || !bodySearchDirty || dedupedBodyHits.length > 0 || bodyStatus === 'stopped' || bodyStatus === 'error') && (
                      <div className="hist-day hist-day-body">
                        <span>{t('newAgent.history.bodyHits', { n: dedupedBodyHits.length })}</span>
                        {bodyBusy && (
                          <button type="button" className="hist-lnk" onClick={() => cancelBodySearch(true, true)}>
                            {t('newAgent.history.stopSearch')}
                          </button>
                        )}
                      </div>
                    )}
                    {bodyBusy && dedupedBodyHits.length === 0 && (
                      <p className="hint hist-status">{t('newAgent.history.searchingBody')}</p>
                    )}
                    {bodyStatus === 'stopped' && !bodyBusy && (
                      <p className="hint hist-status" role="status">{t('newAgent.history.stoppedStatus')}</p>
                    )}
                    {bodyError && (
                      <p className="err hist-status" role="alert">{bodyError}</p>
                    )}
                    {bodySkippedLong && (
                      <p className="hint hist-status" role="status">{t('newAgent.history.skippedLongNotice')}</p>
                    )}
                    {dedupedBodyHits.map((h) => renderHistoryRow(h, true))}
                    {bodySearchDirty && !bodyBusy && (
                      <button type="button" className="hist-body-cta" onClick={() => void runBodySearch(false)}>
                        <Search size={14} aria-hidden="true" />
                        <span>
                          {t(
                            bodyStatus === 'stopped' || bodyStatus === 'error'
                              ? 'newAgent.history.retrySearch'
                              : 'newAgent.history.searchBodyBtn',
                          )}
                        </span>
                      </button>
                    )}
                    <div className="hist-foot-info" role="status">
                      {poolBusy || loadingMore || bodyBusy ? (
                        <>
                          <span>{t(bodyBusy ? 'newAgent.history.searchingBody' : 'newAgent.history.loadingMore')}</span>
                          {bodyBusy && bodySearched && bodyMore && activeSearchOldest > 0 && (
                            <span>
                              {t('newAgent.history.checkedMore', { since: formatHistorySinceDate(activeSearchOldest), n: activeSearchChecked })}
                            </span>
                          )}
                        </>
                      ) : activeSearchMore ? (
                        <>
                          {(activeSearchChecked > 0 || activeSearchOldest > 0) && (
                            <span>
                              {activeSearchChecked > 0
                                ? activeSearchOldest > 0
                                  ? t('newAgent.history.checkedMore', { since: formatHistorySinceDate(activeSearchOldest), n: activeSearchChecked })
                                  : t('newAgent.history.checkedMoreNoDate', { n: activeSearchChecked })
                                : t('newAgent.history.checkedMoreDateOnly', { since: formatHistorySinceDate(activeSearchOldest) })}
                            </span>
                          )}
                          <button type="button" className="hist-lnk" onClick={handleContinueSearch}>
                            {t('newAgent.history.continueSearch')}
                          </button>
                        </>
                      ) : bodyStatus === 'stopped' || bodyStatus === 'error' ? null : activeSearchChecked > 0 ? (
                        <span>
                          {activeSearchOldest > 0
                            ? t('newAgent.history.checkedAll', { since: formatHistorySinceDate(activeSearchOldest), n: activeSearchChecked })
                            : t('newAgent.history.checkedAllNoDate', { n: activeSearchChecked })}
                        </span>
                      ) : activeSearchOldest > 0 ? (
                        <span>
                          {t('newAgent.history.checkedAllDateOnly', { since: formatHistorySinceDate(activeSearchOldest) })}
                        </span>
                      ) : null}
                    </div>
                  </>
                ) : visibleOlds.length === 0 && autoCount === 0 && !poolBusy && !listMore ? (
                  <p className="hint hist-empty">
                    {t(activeWarnings.length > 0 ? 'newAgent.searchNoClosedWithWarn' : 'newAgent.noClosed')}
                  </p>
                ) : (
                  <>
                    {dayGroups.map((g) => (
                      <div key={g.dayKey} className="hist-group">
                        <div className="hist-day">{g.label}</div>
                        {g.items.map((o) => renderHistoryRow(o, false))}
                      </div>
                    ))}
                    {autoCount > 0 && (
                      <div className="hist-auto-wrap">
                        <button
                          type="button"
                          className="hist-auto-btn"
                          aria-expanded={autoExpanded}
                          onClick={() => {
                            const next = !autoExpanded
                            setAutoExpanded(next)
                            if (next && autoItems.length === 0 && !autoBusy) {
                              void loadAutoPage(false)
                            }
                          }}
                        >
                          <ChevronDown size={14} className={'hist-auto-caret' + (autoExpanded ? ' is-open' : '')} aria-hidden="true" />
                          <span>{t('newAgent.history.autoToggle')}</span>
                          <span className="hist-auto-n">{autoCount}</span>
                        </button>
                        {autoExpanded && (
                          <div className="hist-auto-list">
                            {autoBusy && autoItems.length === 0 && (
                              <p className="hint hist-status">{t('common.loading')}</p>
                            )}
                            {autoItems.map((o) => renderHistoryRow(o, false))}
                            {autoMore && (
                              <button
                                type="button"
                                className="hist-more-btn"
                                disabled={autoBusy}
                                onClick={() => void loadAutoPage(true)}
                              >
                                {t(autoBusy ? 'newAgent.history.loadingMore' : 'newAgent.history.loadMoreAuto')}
                              </button>
                            )}
                          </div>
                        )}
                      </div>
                    )}
                    {listMore && (
                      <button
                        type="button"
                        className="hist-more-btn"
                        disabled={loadingMore || poolBusy}
                        onClick={() => void loadMoreList()}
                      >
                        {t(loadingMore ? 'newAgent.history.loadingMore' : 'newAgent.history.loadMore')}
                      </button>
                    )}
                  </>
                )}
              </div>
              <div className="hist-pvw">{renderPreviewPane()}</div>
            </div>
          </div>
        )}

        {intentLockMsg && (
          <div className="new-agent-uncertain-box" role="status">
            <p>{intentLockMsg}</p>
          </div>
        )}
        {dupConfirmRec && (
          <div className="new-agent-uncertain-box" role="alert">
            <p ref={errRef}>{error || t('newAgent.dupWarn')}</p>
            <div className="new-agent-uncertain-acts">
              {dupConfirmRec.key && !dupConfirmRec.noPane && (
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
                {uncertainRec.noPane ? (
                  <>
                    <button
                      type="button"
                      className="btn btn-sm btn-primary"
                      disabled={busy}
                      onClick={() => void startSession(undefined, { retrySameKey: true })}
                    >
                      {t('common.retry')}
                    </button>
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busy}
                      onClick={() => {
                        if (onViewList) onViewList()
                        else onClose()
                      }}
                    >
                      {t('newAgent.viewList')}
                    </button>
                  </>
                ) : (
                  <>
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
                  </>
                )}
              </div>
            </div>
          ) : (
            <p ref={errRef} className="err new-agent-err" role="alert">
              {error}
            </p>
          )
        )}

        {isHistoryTab ? (
          (!isNarrow || showNarrowPreview) && (
            <div className="hist-foot">
              <div className="hist-foot-target">
                {hostScopedExisting.length > 1 ? (
                  <Menu
                    label={t('newAgent.history.changeTarget')}
                    heading={t('newAgent.where')}
                    button={(open, toggle) => (
                      <button
                        type="button"
                        className="hist-target-btn"
                        aria-haspopup="menu"
                        aria-expanded={open}
                        disabled={busy}
                        onClick={toggle}
                      >
                        <span className="hist-target-txt">{t('newAgent.history.targetIn', { target: targetSessionLabel })}</span>
                        <ChevronDown size={13} aria-hidden="true" />
                      </button>
                    )}
                    items={buildHistoryTargetMenuItems}
                  />
                ) : (
                  <span className="hist-target-static">{t('newAgent.history.targetIn', { target: targetSessionLabel })}</span>
                )}
              </div>
              <div className="hist-foot-acts">
                {!isPhone && mode !== 'tab' && (
                  <button
                    type="button"
                    className="btn"
                    onClick={() => {
                      if (fork) setFork(false)
                      else close()
                    }}
                    disabled={busy}
                  >
                    {t('common.cancel')}
                  </button>
                )}
                {fork && mode === 'tab' && (
                  <button type="button" className="btn" disabled={busy} onClick={() => setFork(false)}>
                    {t('common.cancel')}
                  </button>
                )}
                {picked && canFork && !pickedDirMissing && !fork && (
                  <button
                    type="button"
                    className="btn"
                    disabled={busy}
                    onClick={() => {
                      setFork(true)
                      requestAnimationFrame(() => forkMsgRef.current?.focus())
                    }}
                  >
                    {t('newAgent.history.copyResume')}
                  </button>
                )}
                {fork && isPhone && (
                  <button type="button" className="btn" disabled={busy} onClick={() => setFork(false)}>
                    {t('common.cancel')}
                  </button>
                )}
                <button
                  type="submit"
                  className="btn btn-primary"
                  aria-busy={busy || waitingPreflight || undefined}
                  disabled={submitDisabled}
                >
                  {t(
                    checkingUncertain
                      ? 'newAgent.checking'
                      : creatingSession
                        ? 'newAgent.creatingSession'
                        : busy || waitingPreflight
                          ? 'newAgent.starting'
                          : fork && canFork
                            ? 'newAgent.history.copyStart'
                            : pickedExactRunning
                              ? 'newAgent.openRunning'
                              : 'newAgent.resume',
                  )}
                </button>
              </div>
            </div>
          )
        ) : !isDraftComposer ? (
          <>
            {launchStageBarNode}
            <div className="dialog-actions">
            {mode !== 'tab' && (
              <button type="button" className="btn" onClick={close} disabled={busy}>
                {t('common.cancel')}
              </button>
            )}
            <button
              type="submit"
              className="btn btn-primary"
              title={draftUploads.hasInFlight ? t('newAgent.uploadingAttachments') : undefined}
              aria-busy={busy || waitingPreflight || undefined}
              disabled={submitDisabled || intentLockResend}
            >
              {draftLaunchLabel}
              {tab === 'new' && !busy && !waitingPreflight && !terminalPending && !checkingUncertain && !creatingSession && (
                <kbd className="new-agent-start-kbd" aria-hidden="true">
                  {dialogFirstFocused ? (isMacPlatform ? '⌘↵' : 'Ctrl+↵') : '↵'}
                </kbd>
              )}
            </button>
          </div>
          </>
        ) : null}
      </form>
  )

  return (
    <>
      {mode === 'tab' ? (
        <div
          className={'new-agent-draft-pane' + (isHistoryTab ? ' is-history' : '')}
          onDragEnter={handleDropDragEnter}
          onDragOver={handleDropDragOver}
          onDragLeave={handleDropDragLeave}
          onDrop={handleDropFiles}
        >
          {formNode}
        </div>
      ) : isComposerSheet ? (
        <Dialog
          title={t('newAgent.draftTabTitle')}
          onClose={handleDialogDismiss}
          busy={busy}
          hideTitle
          className={'new-agent-dialog is-composer-sheet term-vars ' + (isDark() ? 'dark' : 'light') + (isHistoryTab ? ' is-history' : '')}
          guard={hasUnsavedInput}
          onGuardedClose={handleDialogDismiss}
          initialFocus="#new-agent-model-select"
          dialogProps={{ 'data-touch-nofocus': '' } as HTMLAttributes<HTMLDivElement>}
          icon={<Bot size={18} />}
        >
          {formNode}
        </Dialog>
      ) : (
        <Dialog
          title={t(parent ? 'newAgent.subagentTitle' : 'newAgent.title')}
          onClose={handleDialogDismiss}
          busy={busy}
          hideTitle={isHistoryTab}
          className={'new-agent-dialog' + ' term-vars ' + (isDark() ? 'dark' : 'light') + (isHistoryTab ? ' is-history' : '')}
          guard={hasUnsavedInput}
          onGuardedClose={handleDialogDismiss}
          initialFocus='.new-agent-kinds [role="radio"][aria-checked="true"]'
          dialogProps={{ 'data-touch-nofocus': '' } as HTMLAttributes<HTMLDivElement>}
          icon={parent ? <GitFork size={18} /> : tab === 'resume' ? <History size={18} /> : <Bot size={18} />}
        >
          {formNode}
        </Dialog>
      )}
      {viewingPic && (
        <LazyDialogSlot
          reset={PictureDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setViewingPic(null)
          }}
        >
          <PictureDialog
            sid={sess?.id ?? ''}
            hostId={activeHostId}
            path={viewingPic}
            group={attachedIn(first).filter((x) => x.image && x.host === activeHostId).map((x) => x.path)}
            onGo={setViewingPic}
            onClose={() => setViewingPic(null)}
          />
        </LazyDialogSlot>
      )}
      {dirPickerOpen && canBrowseRemote && (
        <LazyDialogSlot
          reset={RemoteDirPickerDialog.reset}
          onError={() => {
            setDirPickerOpen(false)
            toast(t('app.partFailed'), true)
          }}
        >
          <RemoteDirPickerDialog
            sessionId={browseSessionId}
            hostId={browseHostId}
            preferHostApi={preferHostBrowseApi}
            initialPath={dir}
            onSelect={(pickedDir) => {
              setWtMenuOpen(false)
              pickDir(pickedDir)
            }}
            onClose={() => setDirPickerOpen(false)}
            returnFocus={() => browseDirBtn.current}
          />
        </LazyDialogSlot>
      )}
      {wtPickerOpen && canBrowseRemote && (browseHostId ?? 0) > 0 && (
        <LazyDialogSlot
          reset={WorktreePickerDialog.reset}
          onError={() => {
            setWtPickerOpen(false)
            toast(t('app.partFailed'), true)
          }}
        >
          <WorktreePickerDialog
            sessionId={browseSessionId}
            hostId={browseHostId ?? activeHostId}
            preferHostApi={preferHostBrowseApi}
            initialDir={dir}
            runningAgents={hostRunningAgents}
            onSelect={(pickedDir) => {
              setWtMenuOpen(false)
              setWorktree(false)
              setWorktreeBranch('')
              pickDir(pickedDir)
            }}
            onClose={() => setWtPickerOpen(false)}
            returnFocus={() => wtPickerBtn.current ?? wtTriggerRef.current}
          />
        </LazyDialogSlot>
      )}
      {discardConfirmNode}
      {histCtxMenu && tab === 'resume' && (() => {
        const item = histCtxMenu.item
        const itemRunning = matchRunningAgentSession(item, running, runningOpenCodeDirs)
        const itemExactRunning = itemRunning?.match === 'exact'
        const itemDirMissing = Boolean(
          preview &&
            preview.found &&
            preview.id === item.id &&
            preview.kind === item.kind &&
            !preview.dir_exists,
        )
        const canResumeItem =
          !intentLockResend &&
          !busy &&
          !waitingPreflight &&
          !terminalPending &&
          !terminalHostUnavailable &&
          hasLaunchTarget &&
          Boolean(item.dir) &&
          !(itemDirMissing && !itemExactRunning)
        const ctxItems: MenuItem[] = [
          {
            label: t(itemExactRunning ? 'newAgent.openRunning' : 'newAgent.resume'),
            icon: <History size={15} />,
            disabled: !canResumeItem,
            onSelect: () => {
              void startSession(item, { forceFork: false })
            },
          },
        ]
        if (canForkHistoryKind(item.kind) && !itemDirMissing) {
          ctxItems.push({
            label: t('newAgent.history.copyResume'),
            icon: <GitFork size={15} />,
            disabled: busy,
            onSelect: () => {
              selectHistoryItem(item, false)
              setFork(true)
              requestAnimationFrame(() => forkMsgRef.current?.focus())
            },
          })
        }
        ctxItems.push({
          label: t('convo.copySession'),
          icon: <Copy size={15} />,
          separator: true,
          onSelect: () => {
            void copyText(item.id).then((ok) => {
              if (ok) toast(t('common.copied'))
            })
          },
        })
        if (item.dir) {
          const itemDir = item.dir
          ctxItems.push({
            label: t('convo.path.copy'),
            icon: <Folder size={15} />,
            onSelect: () => {
              void copyText(itemDir).then((ok) => {
                if (ok) toast(t('convo.copiedPath'))
              })
            },
          })
        }
        return (
          <MenuLayer
            label={t('common.more')}
            anchor={histCtxMenu.anchor}
            at="point"
            sheet={false}
            trigger={() => histCtxMenu.el}
            items={ctxItems}
            onClose={() => setHistCtxMenu(null)}
          />
        )
      })()}
      {corraldSetup && (
        <LazyDialogSlot
          reset={AgyCorraldSetupDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setCorraldSetup(null)
          }}
        >
          <AgyCorraldSetupDialog
            request={corraldSetup}
            onReady={(readyHostId) => void handleCorraldSetupReady(readyHostId)}
            onClose={() => setCorraldSetup(null)}
          />
        </LazyDialogSlot>
      )}
      {agyRunModePopOpen &&
        agyRunModePopPos &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            ref={agyRunModePopRef}
            className={'new-agent-acp-pop term-vars ' + (isDark() ? 'dark' : 'light')}
            role="dialog"
            aria-label={t('newAgent.agyRunModeHeading')}
            style={{
              left: agyRunModePopPos.left,
              width: agyRunModePopPos.width,
              maxHeight: agyRunModePopPos.maxHeight,
              ...(agyRunModePopPos.top !== undefined ? { top: agyRunModePopPos.top } : {}),
              ...(agyRunModePopPos.bottom !== undefined ? { bottom: agyRunModePopPos.bottom } : {}),
            }}
          >
            <div className="new-agent-acp-pop-head">{t('newAgent.agyRunModeHeading')}</div>
            <div className="new-agent-acp-pop-sec">{agyRunModeRadios(true)}</div>
            <div className="new-agent-acp-pop-sep" />
            <div className="new-agent-acp-pop-sec">
              <label className="check new-agent-acp-sb-row">
                <input
                  type="checkbox"
                  checked={effectiveAgySandbox}
                  disabled={busy}
                  onChange={(e) => {
                    cancelPendingStart()
                    if (isAgyAcpLaunch) setAgyAcpSandbox(e.target.checked)
                    else setAgySandbox(e.target.checked)
                  }}
                />
                <span className="new-agent-acp-sb-text">
                  <span className="new-agent-acp-sb-title">{t('newAgent.agyAcpSandbox')}</span>
                  <span className="new-agent-acp-sb-sub">{t('newAgent.agySandboxSub')}</span>
                </span>
              </label>
            </div>
            <div className="new-agent-acp-pop-foot">{t('newAgent.agyRunModeFoot')}</div>
          </div>,
          document.body,
        )}
    </>
  )
}

export function NewAgentDraftPane(props: Omit<Parameters<typeof NewAgentDialog>[0], 'mode'>) {
  return <NewAgentDialog {...props} mode="tab" />
}
