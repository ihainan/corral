import type { GitLandedInfo } from '../api'
import { sanitizeDisplaySnippet } from './displaySanitizer'
import type { MuxKind } from './sessionName'

// Pure Focus Inbox policy module (zero runtime imports; `import type` only).
// Implements parent-only admission, child-Worker hard-ask aggregation, 2000ms
// exit settle grace, auto-wake focus preservation, 500ms non-voluntary
// displacement ShiftGuard, Git landed badges, and bottom statusbar sync.

export const SETTLE_GRACE_MS = 2000
export const SHIFT_GUARD_MS = 500
export const DEFAULT_SNOOZE_MS = 2 * 60 * 60 * 1000 // 2h

export type InboxSection = 'ask' | 'outcome' | 'running_shelf' | 'excluded'

export interface InboxPersistedState {
  hostId: number
  server: string
  pane: string
  session?: string
  seenAt?: number
  mark?: string
  unread?: boolean
  version?: number
  snoozedUntil?: number
  readCursor?: string
}

export interface InboxTurnStats {
  files?: number
  added?: number
  removed?: number
}

export interface InboxWorktreeInfo {
  isLinked: boolean
  branch?: string
  mainDir?: string
  label?: string
}

export interface InboxAskTarget {
  key: string
  role: 'parent' | 'child'
  title: string
  summary: string
  waitKind?: string
  pane: string
  sessionId: string
}

export interface InboxAgentInput {
  key: string
  hostId: number
  hostName: string
  server: string
  pane: string
  sessionId: string
  agentSession?: string
  sourceLabel?: string
  cwd?: string
  title: string
  where: string
  program?: string
  mux?: MuxKind
  status: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  liveStatus?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  waitKind?: string
  now?: string
  failed?: string
  exited?: boolean
  exitAbnormal?: boolean
  interrupted?: boolean
  lost?: boolean
  reconnecting?: boolean
  parentKey?: string
  since?: number
  waitingSince?: number
  createdAt?: number
  mark?: string
  round?: number
  bg?: 'running' | 'stale'
  bgN?: number
  cmdsCount?: number
  bgCmdCount?: number
  bgNote?: string
  worktreeInfo?: InboxWorktreeInfo
  gitLanded?: GitLandedInfo
  turnStats?: InboxTurnStats
}

export interface AggregatedChildAsk {
  key: string
  title: string
  pane: string
  sessionId: string
  commandOrQuestionSummary: string
  waitKind?: string
  count: number
}

export interface GitLandedBadge {
  kind: 'dirty' | 'ahead' | 'landed'
  tone: 'warn' | 'muted'
  baseBranch: string
  count: number
}

export interface InboxCard {
  key: string
  hostId: number
  hostName: string
  server: string
  pane: string
  sessionId: string
  agentSession: string
  sourceLabel: string
  cwd: string
  title: string
  where: string
  program?: string
  mux?: MuxKind
  section: Exclude<InboxSection, 'excluded'>
  canSnooze: boolean
  snoozedUntil: number
  isSnoozed: boolean
  aggregatedChild?: AggregatedChildAsk
  askTargets?: readonly InboxAskTarget[]
  askSummary: string
  waitKind?: string
  worktreeInfo?: InboxWorktreeInfo
  gitLanded?: GitLandedInfo
  gitLandedBadge: GitLandedBadge | null
  readCursor: string
  mark: string
  round: number
  since?: number
  waitingSince?: number
  turnStats?: InboxTurnStats
  exited?: boolean
  exitAbnormal?: boolean
  failed?: string
}

export interface InboxProjection {
  asks: InboxCard[]
  outcomes: InboxCard[]
  runningActive: InboxCard[]
  runningSnoozed: InboxCard[]
  badgeCount: number
  hasUrgentAsks: boolean
  nextSnoozeWakeMs: number | null
}

export interface InboxServerKeySessionLike {
  id: string
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  mux_session?: string
  tmux_session_id?: string
  tmux_socket?: string
  inbox_server_key?: string
  identity_tuple?: {
    mux_kind?: string
    socket_path?: string
    server_id?: string
    session_id?: string
    session_name?: string
  }
}

// Collision-free canonical server key for Focus Inbox persisted state.
// Prefers backend-provided `inbox_server_key`; otherwise includes socket path
// and immutable session id so distinct custom tmux sockets sharing session name
// "main" NEVER collide under the UI display label "tmux:main".
export function canonicalInboxServerKey(session: InboxServerKeySessionLike | null | undefined): string {
  if (!session) return ''
  if (session.inbox_server_key && session.inbox_server_key.trim()) {
    return session.inbox_server_key.trim()
  }
  const persistence = session.persistence || session.identity_tuple?.mux_kind || ''
  if (persistence === 'herdr' || persistence === 'tmux') {
    const sock = (session.identity_tuple?.socket_path || session.tmux_socket || '').trim()
    const sessIdent = (
      session.identity_tuple?.session_id ||
      session.tmux_session_id ||
      session.identity_tuple?.session_name ||
      session.mux_session ||
      session.id ||
      ''
    ).trim()
    return `${persistence}:${sock}:${sessIdent}`
  }
  if (persistence === 'acp') {
    return `acp:${session.id}`
  }
  return session.id || ''
}

export function inboxStateLookupKey(hostId: number, server: string, pane: string): string {
  return `${hostId}\0${server}\0${pane}`
}

export function inboxStatePaneFallbackKey(hostId: number, pane: string): string {
  return `${hostId}\0\0${pane}`
}

export function lookupInboxPersistedState(
  map: ReadonlyMap<string, InboxPersistedState> | undefined,
  hostId: number,
  server: string,
  pane: string,
): InboxPersistedState | undefined {
  if (!map || !pane) return undefined
  const normServer = (server ?? '').trim()
  if (normServer) {
    return map.get(inboxStateLookupKey(hostId, normServer, pane))
  }
  return map.get(inboxStatePaneFallbackKey(hostId, pane))
}

export function effectiveInboxStatus(item: Pick<InboxAgentInput, 'status' | 'liveStatus'>): InboxAgentInput['status'] {
  return item.liveStatus ?? item.status
}

export function isHardAskInput(item: InboxAgentInput): boolean {
  if (item.lost) return false
  const st = effectiveInboxStatus(item)
  if (st === 'blocked') return true
  if (item.exitAbnormal) return true
  if (item.failed && item.failed.trim().length > 0) return true
  return false
}

export function isChildWorkerInput(item: Pick<InboxAgentInput, 'parentKey'>): boolean {
  return typeof item.parentKey === 'string' && item.parentKey.length > 0
}

export function computeOutcomeReadCursor(item: Pick<InboxAgentInput, 'agentSession' | 'pane' | 'mark' | 'round' | 'since'>): string {
  const sid = (item.agentSession || item.pane || '').trim()
  if (item.mark && item.mark.trim()) return `${sid}:${item.mark.trim()}`
  if (item.round && item.round > 0) return `${sid}:r${item.round}`
  if (item.since && item.since > 0) return `${sid}:t${item.since}`
  return `${sid}:0`
}

export function formatGitLandedBadge(info?: GitLandedInfo | null): GitLandedBadge | null {
  if (!info || info.state === 'unknown') return null
  const baseBranch = info.base_branch && info.base_branch.trim() ? info.base_branch.trim() : 'main'
  switch (info.state) {
    case 'dirty':
      return { kind: 'dirty', tone: 'warn', baseBranch, count: info.dirty_count ?? 0 }
    case 'ahead':
      return { kind: 'ahead', tone: 'warn', baseBranch, count: info.ahead ?? 1 }
    case 'landed':
      return { kind: 'landed', tone: 'muted', baseBranch, count: 0 }
    default:
      return null
  }
}

export function nextSnoozeExpiryDelayMs(cards: readonly Pick<InboxCard, 'snoozedUntil'>[], nowMs: number): number | null {
  let earliest = Infinity
  for (const c of cards) {
    if (c.snoozedUntil > nowMs && c.snoozedUntil < earliest) {
      earliest = c.snoozedUntil
    }
  }
  if (!Number.isFinite(earliest)) return null
  return Math.max(1, earliest - nowMs)
}

function resolveRootParentKey(
  item: InboxAgentInput,
  byKey: ReadonlyMap<string, InboxAgentInput>,
): string | null {
  let cur = item.parentKey
  let lastValid: string | null = null
  for (let depth = 0; depth < 8 && cur; depth++) {
    const parent = byKey.get(cur)
    if (!parent) break
    lastValid = parent.key
    if (!parent.parentKey || parent.parentKey === parent.key) return parent.key
    cur = parent.parentKey
  }
  return lastValid
}

function defaultSourceLabel(item: InboxAgentInput): string {
  if (item.sourceLabel && item.sourceLabel.trim()) return item.sourceLabel.trim()
  if (item.server && item.server.trim()) return item.server.trim()
  if (item.mux) return `${item.mux}`
  return ''
}

// Map internal failure/exit reason codes to localized i18n keys so raw enum
// strings ('abnormal_exit', 'exit_unknown', 'rate_limit', etc.) are never
// displayed directly to users in Focus Inbox cards.
export const INBOX_REASON_CODE_KEYS: Readonly<Record<string, string>> = {
  abnormal_exit: 'inbox.reason.abnormalExit',
  exit_unknown: 'convo.failed.exit_unknown',
  rate_limit: 'convo.failed.rate_limit',
  authentication_failed: 'convo.failed.authentication_failed',
  billing_error: 'convo.failed.billing_error',
  server_error: 'convo.failed.server_error',
  invalid_request: 'convo.failed.invalid_request',
  compact_failed: 'convo.failed.compact_failed',
  launch_failed: 'convo.failed.launch_failed',
  crash: 'convo.failed.crash',
  unknown: 'convo.failed.unknown',
}

export function resolveInboxReasonI18nKey(raw: string | undefined): string | null {
  const code = (raw ?? '').trim().toLowerCase()
  if (!code) return null
  return INBOX_REASON_CODE_KEYS[code] ?? null
}

// Format an Inbox ask/failure summary for display: maps known internal reason
// codes through the caller's i18n lookup and sanitizes any free-text summary.
export function formatInboxAskSummary(
  raw: string | undefined,
  translate: (key: string) => string,
): string {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return ''
  const key = resolveInboxReasonI18nKey(trimmed)
  if (key) return translate(key)
  return sanitizeDisplaySnippet(trimmed)
}

function buildAskSummary(item: InboxAgentInput): string {
  if (item.now && item.now.trim()) return sanitizeDisplaySnippet(item.now) || item.now.trim()
  if (item.failed && item.failed.trim()) return item.failed.trim()
  if (item.exitAbnormal) return 'abnormal_exit'
  return ''
}

export function buildInboxProjection(
  items: readonly InboxAgentInput[],
  persistedByKey: ReadonlyMap<string, InboxPersistedState> | undefined,
  nowMs: number,
): InboxProjection {
  const byKey = new Map<string, InboxAgentInput>()
  for (const it of items) {
    byKey.set(it.key, it)
  }

  // Group hard-ask child Workers onto their root parent Agent, and track
  // child Workers actively running a main AI turn so the running shelf counts
  // only real model turns (not idle parents keeping a dev server alive).
  // Internal child Workers NEVER occupy standalone top-level rows in Focus Inbox.
  const childAsksByParent = new Map<string, InboxAgentInput[]>()
  const childWorkingByParent = new Set<string>()
  for (const it of items) {
    if (!isChildWorkerInput(it)) continue
    const rootKey = resolveRootParentKey(it, byKey)
    if (!rootKey) continue
    if (isHardAskInput(it)) {
      let list = childAsksByParent.get(rootKey)
      if (!list) {
        list = []
        childAsksByParent.set(rootKey, list)
      }
      list.push(it)
    } else if (!it.lost && !it.exited && effectiveInboxStatus(it) === 'working') {
      childWorkingByParent.add(rootKey)
    }
  }

  const asks: InboxCard[] = []
  const outcomes: InboxCard[] = []
  const runningActive: InboxCard[] = []
  const runningSnoozed: InboxCard[] = []

  for (const it of items) {
    if (isChildWorkerInput(it)) continue
    const persisted = lookupInboxPersistedState(persistedByKey, it.hostId, it.server, it.pane)
    const st = effectiveInboxStatus(it)
    const childAsks = childAsksByParent.get(it.key) ?? []
    const parentHardAsk = isHardAskInput(it)
    const hasChildAsk = childAsks.length > 0
    const cursor = computeOutcomeReadCursor(it)

    if (parentHardAsk || hasChildAsk) {
      const sortedChildren = hasChildAsk
        ? [...childAsks].sort((a, b) => {
            const wa = a.waitingSince ?? a.since ?? 0
            const wb = b.waitingSince ?? b.since ?? 0
            if (wa !== wb) return wb - wa
            return a.key.localeCompare(b.key)
          })
        : []
      let aggregatedChild: AggregatedChildAsk | undefined
      if (sortedChildren.length > 0) {
        const lead = sortedChildren[0]
        aggregatedChild = {
          key: lead.key,
          title: lead.title,
          pane: lead.pane,
          sessionId: lead.sessionId,
          commandOrQuestionSummary: buildAskSummary(lead) || lead.title,
          waitKind: lead.waitKind,
          count: sortedChildren.length,
        }
      }
      const askTargets: InboxAskTarget[] = []
      if (parentHardAsk) {
        askTargets.push({
          key: it.key,
          role: 'parent',
          title: it.title,
          summary: buildAskSummary(it) || it.title,
          waitKind: it.waitKind,
          pane: it.pane,
          sessionId: it.sessionId,
        })
      }
      for (const child of sortedChildren) {
        askTargets.push({
          key: child.key,
          role: 'child',
          title: child.title,
          summary: buildAskSummary(child) || child.title,
          waitKind: child.waitKind,
          pane: child.pane,
          sessionId: child.sessionId,
        })
      }
      const askSummary = parentHardAsk
        ? buildAskSummary(it)
        : aggregatedChild?.commandOrQuestionSummary ?? ''
      const effectiveWaitSince = parentHardAsk
        ? it.waitingSince ?? it.since
        : childAsks.reduce<number | undefined>((max, c) => {
            const t = c.waitingSince ?? c.since
            if (!t) return max
            return max === undefined || t > max ? t : max
          }, it.waitingSince ?? it.since)
      asks.push({
        key: it.key,
        hostId: it.hostId,
        hostName: it.hostName,
        server: it.server,
        pane: it.pane,
        sessionId: it.sessionId,
        agentSession: it.agentSession ?? '',
        sourceLabel: defaultSourceLabel(it),
        cwd: it.cwd ?? '',
        title: it.title,
        where: it.where,
        program: it.program,
        mux: it.mux,
        section: 'ask',
        canSnooze: false, // STRICT: never allow snooze on hard asks or child-blocked parents
        snoozedUntil: 0,
        isSnoozed: false,
        aggregatedChild,
        askTargets,
        askSummary,
        waitKind: parentHardAsk ? it.waitKind : aggregatedChild?.waitKind,
        worktreeInfo: it.worktreeInfo,
        gitLanded: it.gitLanded,
        gitLandedBadge: formatGitLandedBadge(it.gitLanded),
        readCursor: cursor,
        mark: it.mark ?? '',
        round: it.round ?? 0,
        since: it.since,
        waitingSince: effectiveWaitSince,
        turnStats: it.turnStats,
        exited: it.exited,
        exitAbnormal: it.exitAbnormal,
        failed: it.failed,
      })
      continue
    }

    const explicitlyUnread = !!persisted?.unread && (st === 'idle' || st === 'done')
    const isFinishedDone = st === 'done' && !it.interrupted && !it.exited && !it.lost
    const cursorAlreadyRead =
      !explicitlyUnread &&
      !!persisted?.readCursor &&
      persisted.readCursor === cursor

    if ((isFinishedDone || explicitlyUnread) && !cursorAlreadyRead) {
      outcomes.push({
        key: it.key,
        hostId: it.hostId,
        hostName: it.hostName,
        server: it.server,
        pane: it.pane,
        sessionId: it.sessionId,
        agentSession: it.agentSession ?? '',
        sourceLabel: defaultSourceLabel(it),
        cwd: it.cwd ?? '',
        title: it.title,
        where: it.where,
        program: it.program,
        mux: it.mux,
        section: 'outcome',
        canSnooze: false,
        snoozedUntil: 0,
        isSnoozed: false,
        askSummary: '',
        worktreeInfo: it.worktreeInfo,
        gitLanded: it.gitLanded,
        gitLandedBadge: formatGitLandedBadge(it.gitLanded),
        readCursor: cursor,
        mark: it.mark ?? '',
        round: it.round ?? 0,
        since: it.since,
        turnStats: it.turnStats,
      })
      continue
    }

    const isRunning = !it.lost && !it.exited && (st === 'working' || childWorkingByParent.has(it.key))

    if (isRunning) {
      const snoozedUntil = persisted?.snoozedUntil && persisted.snoozedUntil > nowMs ? persisted.snoozedUntil : 0
      const isSnoozed = snoozedUntil > nowMs
      const card: InboxCard = {
        key: it.key,
        hostId: it.hostId,
        hostName: it.hostName,
        server: it.server,
        pane: it.pane,
        sessionId: it.sessionId,
        agentSession: it.agentSession ?? '',
        sourceLabel: defaultSourceLabel(it),
        cwd: it.cwd ?? '',
        title: it.title,
        where: it.where,
        program: it.program,
        mux: it.mux,
        section: 'running_shelf',
        canSnooze: true,
        snoozedUntil,
        isSnoozed,
        askSummary: '',
        worktreeInfo: it.worktreeInfo,
        gitLanded: it.gitLanded,
        gitLandedBadge: formatGitLandedBadge(it.gitLanded),
        readCursor: cursor,
        mark: it.mark ?? '',
        round: it.round ?? 0,
        since: it.since,
        turnStats: it.turnStats,
      }
      if (isSnoozed) runningSnoozed.push(card)
      else runningActive.push(card)
    }
  }

  // Deterministic ordering:
  // - asks: newest hard-ask / auto-wake at top so newly arrived urgent asks surface immediately
  // - outcomes: newest delivery at top
  // - running shelf: stable host -> cwd -> key
  asks.sort((a, b) => {
    const ta = a.waitingSince ?? a.since ?? 0
    const tb = b.waitingSince ?? b.since ?? 0
    if (ta !== tb) return tb - ta
    return a.key.localeCompare(b.key)
  })
  outcomes.sort((a, b) => {
    const ta = a.since ?? 0
    const tb = b.since ?? 0
    if (ta !== tb) return tb - ta
    return a.key.localeCompare(b.key)
  })
  const sortStable = (a: InboxCard, b: InboxCard) =>
    a.hostName.localeCompare(b.hostName) || a.cwd.localeCompare(b.cwd) || a.key.localeCompare(b.key)
  runningActive.sort(sortStable)
  runningSnoozed.sort(sortStable)

  return {
    asks,
    outcomes,
    runningActive,
    runningSnoozed,
    badgeCount: asks.length + outcomes.length,
    hasUrgentAsks: asks.length > 0,
    nextSnoozeWakeMs: nextSnoozeExpiryDelayMs(runningSnoozed, nowMs),
  }
}

// ---------------------------------------------------------------------------
// 2000ms Exit Settle Grace Reducer
// ---------------------------------------------------------------------------

export interface InboxSettleEntry {
  card: InboxCard
  section: Exclude<InboxSection, 'excluded'>
  pendingSection?: InboxSection
  pendingSinceMs?: number
}

export type InboxSettleState = Record<string, InboxSettleEntry>

export function applyInboxSettleGrace(
  prevState: InboxSettleState,
  raw: InboxProjection,
  nowMs: number,
  opts?: { bypassKeys?: ReadonlySet<string>; graceMs?: number },
): { state: InboxSettleState; projection: InboxProjection; nextCheckDelayMs: number | null } {
  const graceMs = opts?.graceMs ?? SETTLE_GRACE_MS
  const bypass = opts?.bypassKeys

  const rawByKey = new Map<string, InboxCard>()
  for (const c of raw.asks) rawByKey.set(c.key, c)
  for (const c of raw.outcomes) rawByKey.set(c.key, c)
  for (const c of raw.runningActive) rawByKey.set(c.key, c)
  for (const c of raw.runningSnoozed) rawByKey.set(c.key, c)

  const nextState: InboxSettleState = {}
  const finalByKey = new Map<string, InboxCard>()
  let nextCheckDelayMs: number | null = null
  const noteDelay = (ms: number) => {
    const d = Math.max(1, ms)
    nextCheckDelayMs = nextCheckDelayMs === null ? d : Math.min(nextCheckDelayMs, d)
  }

  const allKeys = new Set<string>([...Object.keys(prevState), ...rawByKey.keys()])
  for (const key of allKeys) {
    const prev = prevState[key]
    const nextCard = rawByKey.get(key)
    const nextSection: InboxSection = nextCard ? nextCard.section : 'excluded'
    const isBypassed = !!bypass?.has(key)

    // First appearance, urgent transition into 'ask', or explicit user action: immediate.
    if (!prev || nextSection === 'ask' || isBypassed) {
      if (nextCard) {
        nextState[key] = { card: nextCard, section: nextCard.section }
        finalByKey.set(key, nextCard)
      }
      continue
    }

    // Same section: refresh card metadata and clear any cancelled pending flicker.
    if (prev.section === nextSection && nextCard) {
      nextState[key] = { card: nextCard, section: nextCard.section }
      finalByKey.set(key, nextCard)
      continue
    }

    // Leaving 'ask' (e.g. approval resolved externally) or moving from 'outcome' -> 'running_shelf':
    // commit immediately (settle grace is specifically for working <-> transient idle/done flicker).
    const needsGrace =
      (prev.section === 'running_shelf' && (nextSection === 'outcome' || nextSection === 'excluded')) ||
      (prev.section === 'outcome' && nextSection === 'excluded')

    if (!needsGrace || graceMs <= 0) {
      if (nextCard) {
        nextState[key] = { card: nextCard, section: nextCard.section }
        finalByKey.set(key, nextCard)
      }
      continue
    }

    // Hold in previous section until graceMs elapses.
    const startedAt =
      prev.pendingSection === nextSection && prev.pendingSinceMs !== undefined
        ? prev.pendingSinceMs
        : nowMs
    const elapsed = nowMs - startedAt
    if (elapsed >= graceMs) {
      if (nextCard) {
        nextState[key] = { card: nextCard, section: nextCard.section }
        finalByKey.set(key, nextCard)
      }
      continue
    }

    // Still within grace window: preserve previous section and schedule wake-up.
    const heldCard: InboxCard = nextCard
      ? { ...nextCard, section: prev.section, canSnooze: prev.section === 'running_shelf' }
      : prev.card
    nextState[key] = {
      card: heldCard,
      section: prev.section,
      pendingSection: nextSection,
      pendingSinceMs: startedAt,
    }
    finalByKey.set(key, heldCard)
    noteDelay(graceMs - elapsed)
  }

  const asks: InboxCard[] = []
  const outcomes: InboxCard[] = []
  const runningActive: InboxCard[] = []
  const runningSnoozed: InboxCard[] = []
  for (const c of finalByKey.values()) {
    if (c.section === 'ask') asks.push(c)
    else if (c.section === 'outcome') outcomes.push(c)
    else if (c.isSnoozed) runningSnoozed.push(c)
    else runningActive.push(c)
  }

  asks.sort((a, b) => {
    const ta = a.waitingSince ?? a.since ?? 0
    const tb = b.waitingSince ?? b.since ?? 0
    if (ta !== tb) return tb - ta
    return a.key.localeCompare(b.key)
  })
  outcomes.sort((a, b) => {
    const ta = a.since ?? 0
    const tb = b.since ?? 0
    if (ta !== tb) return tb - ta
    return a.key.localeCompare(b.key)
  })
  const sortStable = (a: InboxCard, b: InboxCard) =>
    a.hostName.localeCompare(b.hostName) || a.cwd.localeCompare(b.cwd) || a.key.localeCompare(b.key)
  runningActive.sort(sortStable)
  runningSnoozed.sort(sortStable)

  return {
    state: nextState,
    projection: {
      asks,
      outcomes,
      runningActive,
      runningSnoozed,
      badgeCount: asks.length + outcomes.length,
      hasUrgentAsks: asks.length > 0,
      nextSnoozeWakeMs: nextSnoozeExpiryDelayMs(runningSnoozed, nowMs),
    },
    nextCheckDelayMs,
  }
}

// ---------------------------------------------------------------------------
// Auto-Wake Focus Preservation & User-Resolve Auto-Advance
// ---------------------------------------------------------------------------

export type InboxSelectionReason = 'external_wake' | 'user_resolved_current' | 'manual_select' | 'sync'

export function resolveInboxActiveSelection(
  prevFocusedKey: string | null,
  asks: readonly Pick<InboxCard, 'key' | 'askTargets'>[],
  outcomes: readonly Pick<InboxCard, 'key'>[],
  reason: InboxSelectionReason,
  explicitKey?: string | null,
): string | null {
  const firstTargetKey = (card?: Pick<InboxCard, 'key' | 'askTargets'>): string | null =>
    card ? card.askTargets?.[0]?.key ?? card.key : null

  if (reason === 'manual_select') {
    return explicitKey ?? null
  }
  if (reason === 'external_wake') {
    // Never hijack the user's current right-pane review focus when an external
    // background or snoozed parent wakes into 'ask' at the top of the queue.
    if (prevFocusedKey !== null) return prevFocusedKey
    return firstTargetKey(asks[0]) ?? outcomes[0]?.key ?? null
  }
  if (reason === 'user_resolved_current') {
    // If the resolved key belongs to a parent ask card that still has another
    // pending target in the same group (e.g. parent + blocked child or multiple
    // blocked children), advance directly to that next sibling target first.
    if (prevFocusedKey) {
      const currentCard = asks.find(
        (c) => c.key === prevFocusedKey || c.askTargets?.some((t) => t.key === prevFocusedKey),
      )
      if (currentCard?.askTargets && currentCard.askTargets.length > 0) {
        const nextSibling = currentCard.askTargets.find((t) => t.key !== prevFocusedKey)
        if (nextSibling) return nextSibling.key
      }
      const nextAsk = asks.find(
        (c) =>
          c.key !== prevFocusedKey &&
          c.key !== currentCard?.key &&
          !c.askTargets?.every((t) => t.key === prevFocusedKey),
      )
      if (nextAsk) {
        const nextAskTarget = nextAsk.askTargets?.find((t) => t.key !== prevFocusedKey)
        return nextAskTarget?.key ?? nextAsk.key
      }
    } else if (asks[0]) {
      return firstTargetKey(asks[0])
    }
    const nextOutcome = outcomes.find((c) => c.key !== prevFocusedKey)
    if (nextOutcome) return nextOutcome.key
    return null
  }
  // 'sync': keep current selection if still in inbox; clear when inbox is empty.
  if (asks.length === 0 && outcomes.length === 0) return null
  if (
    prevFocusedKey &&
    (asks.some((c) => c.key === prevFocusedKey || c.askTargets?.some((t) => t.key === prevFocusedKey)) ||
      outcomes.some((c) => c.key === prevFocusedKey))
  ) {
    return prevFocusedKey
  }
  return firstTargetKey(asks[0]) ?? outcomes[0]?.key ?? null
}

// ---------------------------------------------------------------------------
// 500ms Non-Voluntary Displacement ShiftGuard
// ---------------------------------------------------------------------------

export interface ShiftGuardRowSnapshot {
  key: string
  index: number
  section: 'ask' | 'outcome'
  top?: number
}

export interface ShiftGuardState {
  positions: Record<string, ShiftGuardRowSnapshot>
  blockedUntil: Record<string, number>
}

export function createShiftGuardState(): ShiftGuardState {
  return { positions: {}, blockedUntil: {} }
}

export function recordRowPositions(
  prev: ShiftGuardState,
  rows: readonly ShiftGuardRowSnapshot[],
  nowMs: number,
  opts?: { voluntary?: boolean; guardMs?: number },
): ShiftGuardState {
  const guardMs = opts?.guardMs ?? SHIFT_GUARD_MS
  const nextPositions: Record<string, ShiftGuardRowSnapshot> = {}
  const nextBlocked: Record<string, number> = {}

  // Retain unexpired guards on rows still present.
  for (const r of rows) {
    nextPositions[r.key] = { key: r.key, index: r.index, section: r.section, top: r.top }
    const existing = prev.blockedUntil[r.key]
    if (existing && existing > nowMs) {
      nextBlocked[r.key] = existing
    }
  }

  if (!opts?.voluntary && guardMs > 0) {
    const prevKeys = Object.keys(prev.positions)
    const rowSetChanged =
      prevKeys.length !== rows.length || rows.some((r) => prev.positions[r.key] === undefined)
    for (const r of rows) {
      const before = prev.positions[r.key]
      if (!before) continue
      const indexMoved = before.index !== r.index
      const sectionMoved = before.section !== r.section
      const topMoved =
        rowSetChanged &&
        before.top !== undefined &&
        r.top !== undefined &&
        Math.abs(before.top - r.top) >= 12
      if (indexMoved || sectionMoved || topMoved) {
        nextBlocked[r.key] = Math.max(nextBlocked[r.key] ?? 0, nowMs + guardMs)
      }
    }
  }

  return { positions: nextPositions, blockedUntil: nextBlocked }
}

export function shouldBlockShiftedClick(
  state: ShiftGuardState,
  key: string,
  nowMs: number,
): boolean {
  const until = state.blockedUntil[key]
  return until !== undefined && until > nowMs
}

// ---------------------------------------------------------------------------
// Bottom Statusbar Synchronization
// ---------------------------------------------------------------------------

export interface TreeStatusBarRowInput {
  key: string
  hostName?: string
  sessionLabel?: string
  sourceLabel?: string
  title?: string
}

export interface WorkbenchStatusBarSummary {
  isGlobalReady: boolean
  hostName: string
  sessionLabel: string
  sourceLabel: string
  agentTitle: string
  aggregatedChildTitle?: string
  aggregatedChildCount?: number
  pendingAsks: number
  pendingOutcomes: number
  runningCount: number
}

export function resolveWorkbenchStatusBarSummary(opts: {
  sidebarView: 'inbox' | 'tree'
  inboxProjection: InboxProjection
  activeInboxKey: string | null
  activeTreeRow?: TreeStatusBarRowInput | null
}): WorkbenchStatusBarSummary {
  const { sidebarView, inboxProjection, activeInboxKey, activeTreeRow } = opts
  const pendingAsks = inboxProjection.asks.length
  const pendingOutcomes = inboxProjection.outcomes.length
  const runningCount = inboxProjection.runningActive.length + inboxProjection.runningSnoozed.length

  if (sidebarView === 'inbox') {
    if (pendingAsks === 0 && pendingOutcomes === 0) {
      return {
        isGlobalReady: true,
        hostName: '',
        sessionLabel: '',
        sourceLabel: '',
        agentTitle: '',
        pendingAsks: 0,
        pendingOutcomes: 0,
        runningCount,
      }
    }
    const card =
      (activeInboxKey
        ? inboxProjection.asks.find(
            (c) =>
              c.key === activeInboxKey ||
              c.aggregatedChild?.key === activeInboxKey ||
              c.askTargets?.some((t) => t.key === activeInboxKey),
          ) ?? inboxProjection.outcomes.find((c) => c.key === activeInboxKey)
        : undefined) ??
      inboxProjection.asks[0] ??
      inboxProjection.outcomes[0]
    if (!card) {
      return {
        isGlobalReady: true,
        hostName: '',
        sessionLabel: '',
        sourceLabel: '',
        agentTitle: '',
        pendingAsks,
        pendingOutcomes,
        runningCount,
      }
    }
    const activeTarget = activeInboxKey ? card.askTargets?.find((t) => t.key === activeInboxKey) : undefined
    const activeChildTitle =
      activeTarget?.role === 'child'
        ? activeTarget.title
        : activeTarget?.role === 'parent'
          ? undefined
          : card.aggregatedChild?.title
    return {
      isGlobalReady: false,
      hostName: card.hostName,
      sessionLabel: card.sourceLabel || card.sessionId,
      sourceLabel: card.sourceLabel,
      agentTitle: card.title,
      aggregatedChildTitle: activeChildTitle,
      aggregatedChildCount: card.aggregatedChild?.count,
      pendingAsks,
      pendingOutcomes,
      runningCount,
    }
  }

  if (!activeTreeRow) {
    return {
      isGlobalReady: true,
      hostName: '',
      sessionLabel: '',
      sourceLabel: '',
      agentTitle: '',
      pendingAsks,
      pendingOutcomes,
      runningCount,
    }
  }

  return {
    isGlobalReady: false,
    hostName: activeTreeRow.hostName ?? '',
    sessionLabel: activeTreeRow.sessionLabel || activeTreeRow.sourceLabel || '',
    sourceLabel: activeTreeRow.sourceLabel ?? '',
    agentTitle: activeTreeRow.title ?? '',
    pendingAsks,
    pendingOutcomes,
    runningCount,
  }
}
