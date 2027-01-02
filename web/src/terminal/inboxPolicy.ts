import type { GitLandedInfo } from '../api'
import {
  cleanNonCommandTitle,
  extractProjectDirName,
  isAutoWorkspaceSlugTitle,
  sanitizeAgentDisplayTitle,
  sanitizeDisplaySnippet,
} from './displaySanitizer'
import type { MuxKind } from './sessionName'

// Pure Inbox v2 policy module (zero runtime imports other than displaySanitizer;
// `import type` only for external types so pure-Node transpileModule tests run directly).

export const SETTLE_GRACE_MS = 2000
export const SHIFT_GUARD_MS = 500
export const DEFAULT_SNOOZE_MS = 2 * 60 * 60 * 1000 // 2h
export const MAX_DELIVERY_SNOOZE_MS = 7 * 24 * 60 * 60 * 1000 // 7d
export const INBOX_UPDATE_CHUNK_SIZE = 200
export const MAX_INBOX_ATOMIC_BATCH = 256
export const INBOX_UNDO_TTL_MS = 5000

export type InboxSection = 'ask' | 'outcome' | 'running_shelf' | 'excluded'
export type InboxDeliveryOutcomeKind = 'done' | 'failed' | 'rate_limit' | 'abnormal_exit'
export type InboxDeliveryState = 'pending' | 'snoozed' | 'done'
export type InboxDeliveryUpdateAction =
  | 'mark_read'
  | 'mark_unread'
  | 'mark_done'
  | 'reopen'
  | 'snooze'
  | 'unsnooze'
  | 'restore'
export type InboxTabKind = 'pending' | 'recent'
export type InboxFilterKind = 'all' | 'asks' | 'deliveries'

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

export interface InboxDeliveryRecord {
  id: number
  host_id: number
  host_name: string
  server: string
  pane: string
  event_key: string
  turn_mark: string
  agent_session: string
  instance_id: string
  agent_kind: string
  source_label: string
  title: string
  cwd: string
  branch: string
  summary: string
  outcome_kind: InboxDeliveryOutcomeKind | string
  files_changed: number | null
  lines_added: number | null
  lines_removed: number | null
  created_at: number
  read_at: number
  state: InboxDeliveryState
  snoozed_until: number
  done_at: number
  version: number
}

export interface InboxCounts {
  pending_deliveries: number
  snoozed_deliveries: number
  recent_done: number
}

export interface InboxDeliveryUpdateItem {
  id: number
  expected_version: number
  restore_state?: InboxDeliveryState
  restore_snoozed_until?: number
  restore_read_at?: number
}

export interface InboxDeliveryUpdatedEntry {
  id: number
  prev_state: InboxDeliveryState
  prev_snoozed_until: number
  prev_read_at: number
  version: number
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
  instanceId?: string
  sourceLabel?: string
  cwd?: string
  branch?: string
  title: string
  where: string
  program?: string
  mux?: MuxKind
  status: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  liveStatus?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  waitKind?: string
  now?: string
  waitSummary?: string
  lastSummary?: string
  liveGlance?: string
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
  isOrphanChild?: boolean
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

export type DeliveryLiveMatchReason =
  | 'live'
  | 'next_turn_working'
  | 'next_turn_changed'
  | 'session_changed'
  | 'exited'
  | 'missing'

export interface DeliveryLiveMatch {
  isLive: boolean
  reason: DeliveryLiveMatchReason
  liveKey: string | null
  liveSessionId: string
  livePane: string
  isBlockedNow: boolean
  liveInput: InboxAgentInput | null
}

export interface InboxAskItem {
  kind: 'ask'
  itemKey: string // 'ask:' + key
  key: string
  hostId: number
  hostName: string
  server: string
  pane: string
  sessionId: string
  agentSession: string
  sourceLabel: string
  cwd: string
  branch: string
  title: string
  where: string
  program?: string
  mux?: MuxKind
  isOrphanChild: boolean
  aggregatedChild?: AggregatedChildAsk
  askTargets: readonly InboxAskTarget[]
  summary: string
  waitKind?: string
  worktreeInfo?: InboxWorktreeInfo
  gitLanded?: GitLandedInfo
  gitLandedBadge: GitLandedBadge | null
  since: number
  waitingSince: number
  hasMultiSourceOnHost: boolean
}

export interface InboxDeliveryItem {
  kind: 'delivery'
  itemKey: string // 'deliv:' + id (or 'deliv-local:' + liveKey)
  id: number
  version: number
  isLocalTransient: boolean
  pinnedCompleted: boolean
  hostId: number
  hostName: string
  server: string
  pane: string
  sessionId: string
  eventKey: string
  turnMark: string
  agentSession: string
  instanceId: string
  program?: string
  sourceLabel: string
  title: string
  cwd: string
  branch: string
  summary: string
  outcomeKind: InboxDeliveryOutcomeKind
  filesChanged: number | null
  linesAdded: number | null
  linesRemoved: number | null
  createdAt: number
  readAt: number
  unread: boolean
  state: InboxDeliveryState
  snoozedUntil: number
  doneAt: number
  liveMatch: DeliveryLiveMatch
  canSnooze: boolean
  worktreeInfo?: InboxWorktreeInfo
  gitLanded?: GitLandedInfo
  gitLandedBadge: GitLandedBadge | null
  hasMultiSourceOnHost: boolean
  // Legacy fallback fields for transient local-only mark-done compatibility
  readCursor: string
  round: number
  mark: string
}

export type InboxQueueItem = InboxAskItem | InboxDeliveryItem

export interface InboxV2Projection {
  asks: InboxAskItem[]
  pendingDeliveries: InboxDeliveryItem[]
  snoozedDeliveries: InboxDeliveryItem[]
  recentDeliveries: InboxDeliveryItem[]
  askCount: number
  pendingDeliveryCount: number
  snoozedCount: number
  recentCount: number
  pendingTotal: number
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

// Strict Inbox v2 rule: ONLY live hard-blocked agents belong in `asks`.
// `failed === 'rate_limit'`, other errors, and `exitAbnormal` are routed to
// `deliveries` so they are never double-counted and can be snoozed/archived.
export function isHardAskInput(item: InboxAgentInput): boolean {
  if (item.lost) return false
  return effectiveInboxStatus(item) === 'blocked'
}

export function isChildWorkerInput(item: Pick<InboxAgentInput, 'parentKey'>): boolean {
  return typeof item.parentKey === 'string' && item.parentKey.length > 0
}

export function computeOutcomeReadCursor(
  item: Pick<InboxAgentInput, 'agentSession' | 'pane' | 'mark' | 'round' | 'since'>,
): string {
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

export function nextSnoozeExpiryDelayMs(
  cards: readonly { snoozedUntil: number }[],
  nowMs: number,
): number | null {
  let earliest = Infinity
  for (const c of cards) {
    if (c.snoozedUntil > nowMs && c.snoozedUntil < earliest) {
      earliest = c.snoozedUntil
    }
  }
  if (!Number.isFinite(earliest)) return null
  return Math.max(1, earliest - nowMs)
}

export function resolveRootParentKey(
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

function defaultSourceLabel(item: Pick<InboxAgentInput, 'sourceLabel' | 'server' | 'mux'>): string {
  if (item.sourceLabel && item.sourceLabel.trim()) return item.sourceLabel.trim()
  if (item.server && item.server.trim()) return item.server.trim()
  if (item.mux) return `${item.mux}`
  return ''
}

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

const DEFAULT_WAIT_FALLBACK: Readonly<Record<string, { key: string; text: string }>> = {
  approve: { key: 'inbox.waitFallback.approve', text: '等待批准执行命令' },
  question: { key: 'inbox.waitFallback.question', text: '等待回答问题' },
  plan: { key: 'inbox.waitFallback.plan', text: '等待确认计划' },
  relogin: { key: 'inbox.waitFallback.relogin', text: '需要重新登录' },
  confirm: { key: 'inbox.waitFallback.confirm', text: '等待输入确认' },
  waiting: { key: 'inbox.waitFallback.default', text: '等待输入确认' },
}

const DEFAULT_OUTCOME_FALLBACK: Readonly<Record<InboxDeliveryOutcomeKind, { key: string; text: string }>> = {
  done: { key: 'inbox.outcomeFallback.done', text: '本轮已完成，待验收' },
  rate_limit: { key: 'inbox.outcomeFallback.rateLimit', text: '触发限流或额度用尽，可稍后重试' },
  failed: { key: 'inbox.outcomeFallback.failed', text: '执行报错，需要查看' },
  abnormal_exit: { key: 'inbox.outcomeFallback.abnormalExit', text: '进程异常退出，需要查看' },
}

function translateOrFallback(
  key: string,
  fallback: string,
  translate?: (k: string) => string,
): string {
  if (!translate) return fallback
  const out = translate(key)
  if (!out || out === key) return fallback
  return out
}

export function resolveWaitFallbackSummary(
  waitKind: string | undefined,
  translate?: (key: string) => string,
): string {
  const norm = (waitKind ?? '').trim().toLowerCase()
  const entry = DEFAULT_WAIT_FALLBACK[norm] ?? DEFAULT_WAIT_FALLBACK.waiting
  return translateOrFallback(entry.key, entry.text, translate)
}

export function resolveOutcomeFallbackSummary(
  outcomeKind: InboxDeliveryOutcomeKind,
  translate?: (key: string) => string,
): string {
  const entry = DEFAULT_OUTCOME_FALLBACK[outcomeKind] ?? DEFAULT_OUTCOME_FALLBACK.done
  return translateOrFallback(entry.key, entry.text, translate)
}

export function normalizeOutcomeKind(raw: string | undefined): InboxDeliveryOutcomeKind {
  switch ((raw ?? '').trim().toLowerCase()) {
    case 'rate_limit':
      return 'rate_limit'
    case 'failed':
      return 'failed'
    case 'abnormal_exit':
      return 'abnormal_exit'
    default:
      return 'done'
  }
}

export function resolveAskDisplaySummary(
  item: Pick<InboxAgentInput, 'now' | 'liveGlance' | 'waitSummary' | 'waitKind'>,
  translate?: (key: string) => string,
): string {
  const candidates = [item.now, item.liveGlance, item.waitSummary]
  for (const raw of candidates) {
    if (!raw || !raw.trim()) continue
    const clean = sanitizeDisplaySnippet(raw) || raw.trim()
    if (clean) return clean
  }
  return resolveWaitFallbackSummary(item.waitKind, translate)
}

export function formatInboxCardSourceLabel(sourceLabel: string | undefined): string {
  const clean = (sourceLabel ?? '').trim()
  if (!clean || clean === 'herdr:default') return ''
  if (clean.startsWith('herdr:')) return clean.slice('herdr:'.length)
  return clean
}

const QUICK_REPLY_NO_SESSION_SENTINELS = new Set([
  '00000000-0000-0000-0000-000000000000',
  '__none__',
])

function normalizeQuickReplySession(raw: string | undefined): string {
  const s = (raw ?? '').trim()
  if (!s || QUICK_REPLY_NO_SESSION_SENTINELS.has(s)) return ''
  return s
}

export function isInboxQuickReplySessionMismatch(
  deliveryAgentSession: string | undefined,
  bindSession: string | undefined,
  liveRowSession?: string | undefined,
): boolean {
  const dSess = normalizeQuickReplySession(deliveryAgentSession)
  const bSess = normalizeQuickReplySession(bindSession)
  const rSess = normalizeQuickReplySession(liveRowSession)
  if (dSess && bSess && dSess !== bSess) return true
  if (rSess && bSess && rSess !== bSess) return true
  if (dSess && rSess && dSess !== rSess) return true
  return false
}

export function readInboxQuickReplyDraft(
  drafts: ReadonlyMap<string, string>,
  itemKey: string,
  conversationKey?: string,
): string {
  if (itemKey && drafts.has(itemKey)) return drafts.get(itemKey) ?? ''
  if (conversationKey && conversationKey !== itemKey && drafts.has(conversationKey)) {
    return drafts.get(conversationKey) ?? ''
  }
  return ''
}

export function writeInboxQuickReplyDraft(
  prev: ReadonlyMap<string, string>,
  itemKey: string,
  conversationKey: string,
  text: string,
): ReadonlyMap<string, string> {
  if (!itemKey && !conversationKey) return prev
  if (!text) {
    const hasItem = Boolean(itemKey && prev.has(itemKey))
    const hasConv = Boolean(conversationKey && prev.has(conversationKey))
    if (!hasItem && !hasConv) return prev
    const next = new Map(prev)
    if (itemKey) next.delete(itemKey)
    if (conversationKey) next.delete(conversationKey)
    return next
  }
  const sameItem = !itemKey || prev.get(itemKey) === text
  const sameConv = !conversationKey || conversationKey === itemKey || prev.get(conversationKey) === text
  if (sameItem && sameConv) return prev
  const next = new Map(prev)
  if (itemKey) next.set(itemKey, text)
  if (conversationKey && conversationKey !== itemKey) next.set(conversationKey, text)
  return next
}

export function inboxDeliveryConversationKey(
  d: Pick<
    InboxDeliveryItem,
    'itemKey' | 'hostId' | 'server' | 'pane' | 'agentSession' | 'instanceId' | 'outcomeKind' | 'eventKey' | 'pinnedCompleted'
  >,
): string {
  if (d.pinnedCompleted) return `pinned:${d.itemKey}`
  if (d.outcomeKind === 'abnormal_exit' || (d.eventKey ?? '').startsWith('exit:')) {
    return `exit:${d.itemKey}`
  }
  const pane = (d.pane ?? '').trim()
  const agentSession = (d.agentSession ?? '').trim()
  const instanceId = (d.instanceId ?? '').trim()
  if (!pane && !agentSession && !instanceId) {
    return `single:${d.itemKey}`
  }
  const ident = agentSession ? `s:${agentSession}` : `p:${instanceId}`
  return `${d.hostId}\0${normalizeServerKey(d.server)}\0${pane}\0${ident}`
}

export function inboxItemConversationKey(item: InboxQueueItem): string {
  if (item.kind === 'ask') return item.itemKey
  return inboxDeliveryConversationKey(item)
}

function isNewerDelivery(candidate: InboxDeliveryItem, existing: InboxDeliveryItem): boolean {
  if (candidate.createdAt !== existing.createdAt) return candidate.createdAt > existing.createdAt
  // Prefer persisted server record over local transient on timestamp tie.
  if (candidate.isLocalTransient !== existing.isLocalTransient) return !candidate.isLocalTransient
  if (candidate.id !== existing.id) return candidate.id > existing.id
  return candidate.itemKey.localeCompare(existing.itemKey) > 0
}

function dedupeDeliveriesByConversation(items: readonly InboxDeliveryItem[]): InboxDeliveryItem[] {
  const bestByKey = new Map<string, InboxDeliveryItem>()
  const order: string[] = []
  for (const item of items) {
    const convKey = inboxDeliveryConversationKey(item)
    const prev = bestByKey.get(convKey)
    if (!prev) {
      bestByKey.set(convKey, item)
      order.push(convKey)
    } else if (isNewerDelivery(item, prev)) {
      bestByKey.set(convKey, item)
    }
  }
  return order.map((k) => bestByKey.get(k)!)
}

export function resolveDeliveryDisplaySummary(
  opts: {
    outcomeKind: InboxDeliveryOutcomeKind
    sameTurnLiveGlance?: string
    deliverySummary?: string
    liveLastSummary?: string
    failedCode?: string
  },
  translate?: (key: string) => string,
): string {
  const candidates = [opts.sameTurnLiveGlance, opts.deliverySummary, opts.liveLastSummary]
  for (const raw of candidates) {
    if (!raw || !raw.trim()) continue
    const reasonKey = resolveInboxReasonI18nKey(raw)
    if (reasonKey && translate) {
      const loc = translate(reasonKey)
      if (loc && loc !== reasonKey) return loc
    }
    const clean = sanitizeDisplaySnippet(raw) || raw.trim()
    if (clean) return clean
  }
  if (opts.failedCode) {
    const reasonKey = resolveInboxReasonI18nKey(opts.failedCode)
    if (reasonKey && translate) {
      const loc = translate(reasonKey)
      if (loc && loc !== reasonKey) return loc
    }
  }
  if (opts.outcomeKind === 'done') return ''
  return resolveOutcomeFallbackSummary(opts.outcomeKind, translate)
}

function buildAskSummary(item: InboxAgentInput, translate?: (key: string) => string): string {
  return resolveAskDisplaySummary(item, translate)
}

export function normalizeServerKey(s: string | undefined): string {
  return (s ?? '').trim()
}

function deliveryMatchesLivePane(
  d: Pick<InboxDeliveryRecord, 'host_id' | 'server' | 'pane' | 'instance_id'>,
  live: Pick<InboxAgentInput, 'hostId' | 'server' | 'pane' | 'instanceId'>,
): boolean {
  if (d.instance_id && live.instanceId && d.instance_id === live.instanceId) return true
  if (d.host_id !== live.hostId) return false
  if (!d.pane || d.pane !== live.pane) return false
  const ds = normalizeServerKey(d.server)
  const ls = normalizeServerKey(live.server)
  if (ds && ls) return ds === ls
  return !ds || !ls
}

function turnMarkRoundNumber(turnMark: string): number | null {
  const m = /(?:^|:)r(\d+)$/.exec((turnMark ?? '').trim())
  if (!m) return null
  const n = Number(m[1])
  return Number.isFinite(n) && n > 0 ? n : null
}

// Fail-Closed determination of whether a delivery can safely render live
// read-only conversation stream (exact same turn & session, NOT working, NOT
// blocked, and deterministic turn identity verified), or MUST render an
// immutable historical delivery snapshot.
export function evaluateDeliveryLiveMatch(
  delivery: Pick<
    InboxDeliveryRecord,
    'host_id' | 'server' | 'pane' | 'turn_mark' | 'agent_session' | 'instance_id' | 'outcome_kind'
  > & { event_key?: string; round?: number },
  liveItems: readonly InboxAgentInput[],
): DeliveryLiveMatch {
  const live = liveItems.find((it) => deliveryMatchesLivePane(delivery, it)) ?? null
  if (!live || live.lost) {
    return {
      isLive: false,
      reason: 'missing',
      liveKey: live?.key ?? null,
      liveSessionId: live?.sessionId ?? '',
      livePane: live?.pane ?? delivery.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }
  const hasBlockedChild = liveItems.some(
    (c) =>
      isChildWorkerInput(c) &&
      !c.lost &&
      effectiveInboxStatus(c) === 'blocked' &&
      c.parentKey === live.key,
  )
  const st = effectiveInboxStatus(live)
  const isBlockedNow = st === 'blocked' || hasBlockedChild

  if (live.exited) {
    return {
      isLive: false,
      reason: 'exited',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow,
      liveInput: live,
    }
  }
  if (st === 'working') {
    return {
      isLive: false,
      reason: 'next_turn_working',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow,
      liveInput: live,
    }
  }
  // Fail-Closed: a completed/failed delivery must NEVER render live when the
  // pane (or its child) is currently blocked awaiting approval/input.
  if (isBlockedNow) {
    return {
      isLive: false,
      reason: 'next_turn_changed',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: true,
      liveInput: live,
    }
  }
  if (
    delivery.agent_session &&
    live.agentSession &&
    delivery.agent_session.trim() !== live.agentSession.trim()
  ) {
    return {
      isLive: false,
      reason: 'session_changed',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }
  if (
    delivery.instance_id &&
    live.instanceId &&
    delivery.instance_id.trim() !== live.instanceId.trim()
  ) {
    return {
      isLive: false,
      reason: 'session_changed',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }

  const dMark = (delivery.turn_mark ?? '').trim()
  const lMark = (live.mark ?? '').trim()

  // Fail-Closed turn identity verification:
  // - If delivery carries a turn_mark, live MUST also carry the exact same non-empty turn_mark.
  // - If both turn_marks are empty, require explicit equal positive integer rounds on both sides.
  // - Otherwise degrade safely to historical snapshot.
  if (dMark) {
    if (!lMark || dMark !== lMark) {
      return {
        isLive: false,
        reason: 'next_turn_changed',
        liveKey: live.key,
        liveSessionId: live.sessionId,
        livePane: live.pane,
        isBlockedNow: false,
        liveInput: live,
      }
    }
    return {
      isLive: true,
      reason: 'live',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }

  if (lMark) {
    return {
      isLive: false,
      reason: 'next_turn_changed',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }

  const dRound =
    typeof delivery.round === 'number' && Number.isInteger(delivery.round) && delivery.round > 0
      ? delivery.round
      : turnMarkRoundNumber(delivery.event_key ?? '')
  const lRound =
    typeof live.round === 'number' && Number.isInteger(live.round) && live.round > 0 ? live.round : null
  if (dRound !== null && lRound !== null && dRound === lRound) {
    return {
      isLive: true,
      reason: 'live',
      liveKey: live.key,
      liveSessionId: live.sessionId,
      livePane: live.pane,
      isBlockedNow: false,
      liveInput: live,
    }
  }

  return {
    isLive: false,
    reason: 'next_turn_changed',
    liveKey: live.key,
    liveSessionId: live.sessionId,
    livePane: live.pane,
    isBlockedNow: false,
    liveInput: live,
  }
}

function classifyLocalOutcomeKind(item: InboxAgentInput): InboxDeliveryOutcomeKind | null {
  if (item.lost) return null
  const st = effectiveInboxStatus(item)
  if (st === 'blocked') return null // strictly ask, never delivery
  if (item.exitAbnormal) return 'abnormal_exit'
  const failed = (item.failed ?? '').trim().toLowerCase()
  if (failed === 'rate_limit') return 'rate_limit'
  if (failed.length > 0) return 'failed'
  if (st === 'done' && !item.interrupted && !item.exited) return 'done'
  return null
}

function serverDeliveryCoversLive(
  live: InboxAgentInput,
  serverDeliveries: readonly InboxDeliveryRecord[],
  persisted: InboxPersistedState | undefined,
): boolean {
  const cursor = computeOutcomeReadCursor(live)
  if (
    !persisted?.unread &&
    persisted?.readCursor &&
    persisted.readCursor === cursor &&
    effectiveInboxStatus(live) === 'done' &&
    !live.failed &&
    !live.exitAbnormal
  ) {
    return true
  }
  const lMark = (live.mark ?? '').trim()
  for (const d of serverDeliveries) {
    if (!deliveryMatchesLivePane(d, live)) continue
    if (d.instance_id && live.instanceId && d.instance_id === live.instanceId) return true
    if (d.turn_mark && lMark && d.turn_mark === lMark) return true
    const dRound = turnMarkRoundNumber(d.turn_mark)
    if (dRound !== null && live.round && live.round === dRound) return true
    // Same pane already has an active pending/snoozed record for the same session.
    if (d.state === 'pending' || d.state === 'snoozed') {
      if (!d.agent_session || !live.agentSession || d.agent_session === live.agentSession) {
        return true
      }
    }
    // Same pane & session already archived on server at/after this turn started.
    if (d.state === 'done') {
      const sameSess = !d.agent_session || !live.agentSession || d.agent_session === live.agentSession
      const liveSince = live.since ?? 0
      if (sameSess && (!liveSince || d.created_at >= liveSince - 5000 || d.done_at >= liveSince - 2000)) {
        return true
      }
    }
  }
  return false
}

export function buildInboxV2Projection(
  liveItems: readonly InboxAgentInput[],
  serverDeliveries: readonly InboxDeliveryRecord[],
  nowMs: number,
  opts?: {
    persistedByKey?: ReadonlyMap<string, InboxPersistedState>
    openedItemKey?: string | null
    translate?: (key: string) => string
  },
): InboxV2Projection {
  const translate = opts?.translate
  const openedItemKey = opts?.openedItemKey ?? null
  const byKey = new Map<string, InboxAgentInput>()
  const sourcesByHost = new Map<number, Set<string>>()
  const noteSource = (hostId: number, src: string) => {
    const clean = src.trim()
    if (!hostId || !clean) return
    let set = sourcesByHost.get(hostId)
    if (!set) {
      set = new Set()
      sourcesByHost.set(hostId, set)
    }
    set.add(clean)
  }

  for (const it of liveItems) {
    byKey.set(it.key, it)
    noteSource(it.hostId, defaultSourceLabel(it))
  }
  for (const d of serverDeliveries) {
    noteSource(d.host_id, d.source_label || d.server)
  }

  // 1. Collect asks: strict live blocked items only.
  //    Blocked child workers aggregate onto their root parent IF the root parent
  //    exists; if resolveRootParentKey returns null (orphaned child), promote it
  //    as a standalone top-level ask so it is NEVER silently dropped!
  const childAsksByParent = new Map<string, InboxAgentInput[]>()
  const orphanChildAsks: InboxAgentInput[] = []
  for (const it of liveItems) {
    if (!isChildWorkerInput(it)) continue
    if (!isHardAskInput(it)) continue
    const rootKey = resolveRootParentKey(it, byKey)
    if (!rootKey) {
      orphanChildAsks.push(it)
      continue
    }
    let list = childAsksByParent.get(rootKey)
    if (!list) {
      list = []
      childAsksByParent.set(rootKey, list)
    }
    list.push(it)
  }

  const asks: InboxAskItem[] = []
  const pushAskFromParent = (it: InboxAgentInput, childAsks: InboxAgentInput[], isOrphanChild: boolean) => {
    const parentHardAsk = isHardAskInput(it)
    const sortedChildren =
      childAsks.length > 0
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
        title: sanitizeAgentDisplayTitle(lead.title, lead.cwd) || lead.pane || '',
        pane: lead.pane,
        sessionId: lead.sessionId,
        commandOrQuestionSummary: buildAskSummary(lead, translate),
        waitKind: lead.waitKind,
        count: sortedChildren.length,
      }
    }
    const cleanTitle = sanitizeAgentDisplayTitle(it.title, it.cwd) || it.pane || ''
    const askTargets: InboxAskTarget[] = []
    if (parentHardAsk) {
      askTargets.push({
        key: it.key,
        role: isOrphanChild ? 'child' : 'parent',
        title: cleanTitle,
        summary: buildAskSummary(it, translate),
        waitKind: it.waitKind,
        pane: it.pane,
        sessionId: it.sessionId,
      })
    }
    for (const child of sortedChildren) {
      askTargets.push({
        key: child.key,
        role: 'child',
        title: sanitizeAgentDisplayTitle(child.title, child.cwd) || child.pane || '',
        summary: buildAskSummary(child, translate),
        waitKind: child.waitKind,
        pane: child.pane,
        sessionId: child.sessionId,
      })
    }
    const summary = parentHardAsk
      ? buildAskSummary(it, translate)
      : aggregatedChild?.commandOrQuestionSummary || resolveWaitFallbackSummary(it.waitKind, translate)
    const effectiveWaitSince = parentHardAsk
      ? it.waitingSince ?? it.since ?? 0
      : sortedChildren.reduce<number>((max, c) => {
          const ts = c.waitingSince ?? c.since ?? 0
          return ts > max ? ts : max
        }, it.waitingSince ?? it.since ?? 0)
    const branch = (it.worktreeInfo?.branch || it.gitLanded?.branch || it.branch || '').trim()
    asks.push({
      kind: 'ask',
      itemKey: `ask:${it.key}`,
      key: it.key,
      hostId: it.hostId,
      hostName: it.hostName,
      server: it.server,
      pane: it.pane,
      sessionId: it.sessionId,
      agentSession: it.agentSession ?? '',
      sourceLabel: defaultSourceLabel(it),
      cwd: it.cwd ?? '',
      branch,
      title: cleanTitle,
      where: it.where,
      program: it.program,
      mux: it.mux,
      isOrphanChild,
      aggregatedChild,
      askTargets,
      summary,
      waitKind: parentHardAsk ? it.waitKind : aggregatedChild?.waitKind,
      worktreeInfo: it.worktreeInfo,
      gitLanded: it.gitLanded,
      gitLandedBadge: formatGitLandedBadge(it.gitLanded),
      since: it.since ?? effectiveWaitSince,
      waitingSince: effectiveWaitSince,
      hasMultiSourceOnHost: (sourcesByHost.get(it.hostId)?.size ?? 0) > 1,
    })
  }

  for (const it of liveItems) {
    if (isChildWorkerInput(it)) continue
    const childAsks = childAsksByParent.get(it.key) ?? []
    if (!isHardAskInput(it) && childAsks.length === 0) continue
    pushAskFromParent(it, childAsks, false)
  }
  for (const orphan of orphanChildAsks) {
    pushAskFromParent(orphan, [], true)
  }

  asks.sort((a, b) => {
    const ta = a.waitingSince || a.since || 0
    const tb = b.waitingSince || b.since || 0
    if (ta !== tb) return tb - ta
    return a.key.localeCompare(b.key)
  })

  // 2. Partition server deliveries into pending / snoozed / recent, plus
  //    openedItemKey pinning (if the currently open item in Pending was
  //    completed externally, keep it in place with pinnedCompleted = true).
  const pendingDeliveries: InboxDeliveryItem[] = []
  const snoozedDeliveries: InboxDeliveryItem[] = []
  const recentDeliveries: InboxDeliveryItem[] = []

  const toDeliveryItem = (d: InboxDeliveryRecord, pinnedCompleted: boolean): InboxDeliveryItem => {
    const liveMatch = evaluateDeliveryLiveMatch(d, liveItems)
    const live = liveMatch.liveInput
    const outcomeKind = normalizeOutcomeKind(d.outcome_kind)
    const effectiveState: InboxDeliveryState =
      d.state === 'snoozed' && d.snoozed_until <= nowMs ? 'pending' : d.state
    const sameTurnGlance = liveMatch.isLive ? live?.liveGlance : undefined
    const summary = resolveDeliveryDisplaySummary(
      {
        outcomeKind,
        sameTurnLiveGlance: sameTurnGlance,
        deliverySummary: d.summary,
        liveLastSummary: liveMatch.isLive ? live?.lastSummary : undefined,
        failedCode: liveMatch.isLive ? live?.failed : undefined,
      },
      translate,
    )
    const branch = (d.branch || live?.worktreeInfo?.branch || live?.gitLanded?.branch || live?.branch || '').trim()
    const src = (d.source_label || (live ? defaultSourceLabel(live) : '') || d.server || '').trim()
    const gitLanded = liveMatch.isLive ? live?.gitLanded : undefined
    const effCwd = d.cwd || live?.cwd || ''
    const dTitle = cleanNonCommandTitle(d.title)
    const lTitle = cleanNonCommandTitle(live?.title)
    const cleanTitle =
      (dTitle && !isAutoWorkspaceSlugTitle(dTitle, effCwd) ? dTitle : '') ||
      (lTitle && !isAutoWorkspaceSlugTitle(lTitle, effCwd) ? lTitle : '') ||
      extractProjectDirName(effCwd) ||
      dTitle ||
      lTitle ||
      d.pane
    return {
      kind: 'delivery',
      itemKey: `deliv:${d.id}`,
      id: d.id,
      version: d.version,
      isLocalTransient: false,
      pinnedCompleted,
      hostId: d.host_id,
      hostName: d.host_name || live?.hostName || '',
      server: d.server,
      pane: d.pane,
      sessionId: liveMatch.liveSessionId,
      eventKey: d.event_key,
      turnMark: d.turn_mark,
      agentSession: d.agent_session,
      instanceId: d.instance_id,
      program: d.agent_kind || live?.program,
      sourceLabel: src,
      title: cleanTitle,
      cwd: effCwd,
      branch,
      summary,
      outcomeKind,
      filesChanged: typeof d.files_changed === 'number' ? d.files_changed : null,
      linesAdded: typeof d.lines_added === 'number' ? d.lines_added : null,
      linesRemoved: typeof d.lines_removed === 'number' ? d.lines_removed : null,
      createdAt: d.created_at,
      readAt: d.read_at,
      unread: d.read_at === 0 && effectiveState !== 'done',
      state: effectiveState,
      snoozedUntil: effectiveState === 'snoozed' ? d.snoozed_until : 0,
      doneAt: d.done_at,
      liveMatch,
      canSnooze: !liveMatch.isBlockedNow && effectiveState !== 'done',
      worktreeInfo: liveMatch.isLive ? live?.worktreeInfo : undefined,
      gitLanded,
      gitLandedBadge: formatGitLandedBadge(gitLanded),
      hasMultiSourceOnHost: (sourcesByHost.get(d.host_id)?.size ?? 0) > 1,
      readCursor: live ? computeOutcomeReadCursor(live) : `${d.agent_session || d.pane}:${d.turn_mark || d.id}`,
      round: live?.round ?? 0,
      mark: d.turn_mark || live?.mark || '',
    }
  }

  for (const d of serverDeliveries) {
    const effectiveState: InboxDeliveryState =
      d.state === 'snoozed' && d.snoozed_until <= nowMs ? 'pending' : d.state
    if (effectiveState === 'pending') {
      pendingDeliveries.push(toDeliveryItem(d, false))
    } else if (effectiveState === 'snoozed') {
      snoozedDeliveries.push(toDeliveryItem(d, false))
    } else if (effectiveState === 'done') {
      const doneItem = toDeliveryItem(d, false)
      recentDeliveries.push(doneItem)
      if (openedItemKey && openedItemKey === `deliv:${d.id}`) {
        pendingDeliveries.push(toDeliveryItem(d, true))
      }
    }
  }

  // 3. Transient local fallback: smoothly surface live completed/failed/rate_limit/abnormal_exit
  //    items before the backend WS push arrives, deduplicated strictly against server deliveries.
  for (const it of liveItems) {
    const outcomeKind = classifyLocalOutcomeKind(it)
    if (!outcomeKind) continue
    if (isChildWorkerInput(it)) {
      const rootKey = resolveRootParentKey(it, byKey)
      // Child worker normal 'done' with a live parent does not produce a top-level delivery;
      // orphan children or failed/abnormal children without parent takeover may surface.
      if (rootKey && outcomeKind === 'done') continue
    }
    const persisted = lookupInboxPersistedState(opts?.persistedByKey, it.hostId, it.server, it.pane)
    if (serverDeliveryCoversLive(it, serverDeliveries, persisted)) continue
    const summary = resolveDeliveryDisplaySummary(
      {
        outcomeKind,
        sameTurnLiveGlance: it.liveGlance,
        liveLastSummary: it.lastSummary,
        failedCode: it.failed,
      },
      translate,
    )
    const branch = (it.worktreeInfo?.branch || it.gitLanded?.branch || it.branch || '').trim()
    const src = defaultSourceLabel(it)
    const liveMatch: DeliveryLiveMatch = {
      isLive: !it.exited && !it.lost && effectiveInboxStatus(it) !== 'working',
      reason: it.exited ? 'exited' : 'live',
      liveKey: it.key,
      liveSessionId: it.sessionId,
      livePane: it.pane,
      isBlockedNow: false,
      liveInput: it,
    }
    pendingDeliveries.push({
      kind: 'delivery',
      itemKey: `deliv-local:${it.key}`,
      id: 0,
      version: 0,
      isLocalTransient: true,
      pinnedCompleted: false,
      hostId: it.hostId,
      hostName: it.hostName,
      server: it.server,
      pane: it.pane,
      sessionId: it.sessionId,
      eventKey: '',
      turnMark: it.mark ?? '',
      agentSession: it.agentSession ?? '',
      instanceId: it.instanceId ?? '',
      program: it.program,
      sourceLabel: src,
      title: sanitizeAgentDisplayTitle(it.title, it.cwd) || it.pane || '',
      cwd: it.cwd ?? '',
      branch,
      summary,
      outcomeKind,
      filesChanged: typeof it.turnStats?.files === 'number' ? it.turnStats.files : null,
      linesAdded: typeof it.turnStats?.added === 'number' ? it.turnStats.added : null,
      linesRemoved: typeof it.turnStats?.removed === 'number' ? it.turnStats.removed : null,
      createdAt: it.since ?? it.createdAt ?? nowMs,
      readAt: 0,
      unread: true,
      state: 'pending',
      snoozedUntil: 0,
      doneAt: 0,
      liveMatch,
      canSnooze: false, // transient items without server ID wait for server sync to snooze
      worktreeInfo: it.worktreeInfo,
      gitLanded: it.gitLanded,
      gitLandedBadge: formatGitLandedBadge(it.gitLanded),
      hasMultiSourceOnHost: (sourcesByHost.get(it.hostId)?.size ?? 0) > 1,
      readCursor: computeOutcomeReadCursor(it),
      round: it.round ?? 0,
      mark: it.mark ?? '',
    })
  }

  const dedupedPending = dedupeDeliveriesByConversation(pendingDeliveries)
  const activePendingConvKeys = new Set<string>()
  for (const d of dedupedPending) {
    if (!d.pinnedCompleted) activePendingConvKeys.add(inboxDeliveryConversationKey(d))
  }
  const dedupedSnoozed = dedupeDeliveriesByConversation(snoozedDeliveries).filter(
    (d) => !activePendingConvKeys.has(inboxDeliveryConversationKey(d)),
  )

  dedupedPending.sort((a, b) => {
    const ra = a.outcomeKind === 'done' ? 1 : 0
    const rb = b.outcomeKind === 'done' ? 1 : 0
    if (ra !== rb) return ra - rb
    if (a.createdAt !== b.createdAt) return b.createdAt - a.createdAt
    if (a.id !== b.id) return b.id - a.id
    return a.itemKey.localeCompare(b.itemKey)
  })
  dedupedSnoozed.sort((a, b) => {
    if (a.snoozedUntil !== b.snoozedUntil) return a.snoozedUntil - b.snoozedUntil
    if (a.createdAt !== b.createdAt) return b.createdAt - a.createdAt
    return b.id - a.id
  })
  recentDeliveries.sort((a, b) => {
    if (a.doneAt !== b.doneAt) return b.doneAt - a.doneAt
    return b.id - a.id
  })

  const pendingDeliveryCount = dedupedPending.filter((d) => !d.pinnedCompleted).length
  const askCount = asks.length

  return {
    asks,
    pendingDeliveries: dedupedPending,
    snoozedDeliveries: dedupedSnoozed,
    recentDeliveries,
    askCount,
    pendingDeliveryCount,
    snoozedCount: dedupedSnoozed.length,
    recentCount: recentDeliveries.length,
    pendingTotal: askCount + pendingDeliveryCount,
    hasUrgentAsks: askCount > 0,
    nextSnoozeWakeMs: nextSnoozeExpiryDelayMs(dedupedSnoozed, nowMs),
  }
}

// Legacy projection kept updated to Inbox v2 rules:
// - No running_shelf in Inbox (runningActive & runningSnoozed always empty)
// - Strict live blocked only in `asks` (failed / rate_limit / exitAbnormal in `outcomes`)
// - Orphan blocked child workers promoted to standalone top-level `asks`
export function buildInboxProjection(
  items: readonly InboxAgentInput[],
  persistedByKey: ReadonlyMap<string, InboxPersistedState> | undefined,
  _nowMs: number,
): InboxProjection {
  const byKey = new Map<string, InboxAgentInput>()
  for (const it of items) byKey.set(it.key, it)

  const childAsksByParent = new Map<string, InboxAgentInput[]>()
  const orphanChildAsks: InboxAgentInput[] = []
  for (const it of items) {
    if (!isChildWorkerInput(it)) continue
    if (!isHardAskInput(it)) continue
    const rootKey = resolveRootParentKey(it, byKey)
    if (!rootKey) {
      orphanChildAsks.push(it)
      continue
    }
    let list = childAsksByParent.get(rootKey)
    if (!list) {
      list = []
      childAsksByParent.set(rootKey, list)
    }
    list.push(it)
  }

  const asks: InboxCard[] = []
  const outcomes: InboxCard[] = []

  const pushAskCard = (it: InboxAgentInput, childAsks: InboxAgentInput[], isOrphanChild: boolean) => {
    const parentHardAsk = isHardAskInput(it)
    const sortedChildren =
      childAsks.length > 0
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
      const leadCleanTitle = sanitizeAgentDisplayTitle(lead.title, lead.cwd) || lead.pane || ''
      aggregatedChild = {
        key: lead.key,
        title: leadCleanTitle,
        pane: lead.pane,
        sessionId: lead.sessionId,
        commandOrQuestionSummary: buildAskSummary(lead) || leadCleanTitle,
        waitKind: lead.waitKind,
        count: sortedChildren.length,
      }
    }
    const cleanTitle = sanitizeAgentDisplayTitle(it.title, it.cwd) || it.pane || ''
    const askTargets: InboxAskTarget[] = []
    if (parentHardAsk) {
      askTargets.push({
        key: it.key,
        role: isOrphanChild ? 'child' : 'parent',
        title: cleanTitle,
        summary: buildAskSummary(it) || cleanTitle,
        waitKind: it.waitKind,
        pane: it.pane,
        sessionId: it.sessionId,
      })
    }
    for (const child of sortedChildren) {
      const childTitle = sanitizeAgentDisplayTitle(child.title, child.cwd) || child.pane || ''
      askTargets.push({
        key: child.key,
        role: 'child',
        title: childTitle,
        summary: buildAskSummary(child) || childTitle,
        waitKind: child.waitKind,
        pane: child.pane,
        sessionId: child.sessionId,
      })
    }
    const askSummary = parentHardAsk
      ? buildAskSummary(it)
      : aggregatedChild?.commandOrQuestionSummary ?? resolveWaitFallbackSummary(it.waitKind)
    const effectiveWaitSince = parentHardAsk
      ? it.waitingSince ?? it.since
      : childAsks.reduce<number | undefined>((max, c) => {
          const ts = c.waitingSince ?? c.since
          if (!ts) return max
          return max === undefined || ts > max ? ts : max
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
      title: cleanTitle,
      where: it.where,
      program: it.program,
      mux: it.mux,
      section: 'ask',
      canSnooze: false,
      snoozedUntil: 0,
      isSnoozed: false,
      isOrphanChild,
      aggregatedChild,
      askTargets,
      askSummary,
      waitKind: parentHardAsk ? it.waitKind : aggregatedChild?.waitKind,
      worktreeInfo: it.worktreeInfo,
      gitLanded: it.gitLanded,
      gitLandedBadge: formatGitLandedBadge(it.gitLanded),
      readCursor: computeOutcomeReadCursor(it),
      mark: it.mark ?? '',
      round: it.round ?? 0,
      since: it.since,
      waitingSince: effectiveWaitSince,
      turnStats: it.turnStats,
      exited: it.exited,
      exitAbnormal: it.exitAbnormal,
      failed: it.failed,
    })
  }

  for (const it of items) {
    if (isChildWorkerInput(it)) continue
    const persisted = lookupInboxPersistedState(persistedByKey, it.hostId, it.server, it.pane)
    const st = effectiveInboxStatus(it)
    const childAsks = childAsksByParent.get(it.key) ?? []
    const parentHardAsk = isHardAskInput(it)
    const hasChildAsk = childAsks.length > 0
    const cursor = computeOutcomeReadCursor(it)

    if (parentHardAsk || hasChildAsk) {
      pushAskCard(it, childAsks, false)
      continue
    }

    const explicitlyUnread = !!persisted?.unread && (st === 'idle' || st === 'done')
    const outcomeKind = classifyLocalOutcomeKind(it)
    const cursorAlreadyRead = !explicitlyUnread && !!persisted?.readCursor && persisted.readCursor === cursor

    if ((outcomeKind !== null || explicitlyUnread) && !cursorAlreadyRead) {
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
        title: sanitizeAgentDisplayTitle(it.title, it.cwd) || it.pane || '',
        where: it.where,
        program: it.program,
        mux: it.mux,
        section: 'outcome',
        canSnooze: true,
        snoozedUntil: 0,
        isSnoozed: false,
        askSummary: resolveDeliveryDisplaySummary({
          outcomeKind: outcomeKind ?? 'done',
          sameTurnLiveGlance: it.liveGlance,
          liveLastSummary: it.lastSummary,
          failedCode: it.failed,
        }),
        worktreeInfo: it.worktreeInfo,
        gitLanded: it.gitLanded,
        gitLandedBadge: formatGitLandedBadge(it.gitLanded),
        readCursor: cursor,
        mark: it.mark ?? '',
        round: it.round ?? 0,
        since: it.since,
        turnStats: it.turnStats,
        exited: it.exited,
        exitAbnormal: it.exitAbnormal,
        failed: it.failed,
      })
    }
  }

  for (const orphan of orphanChildAsks) {
    pushAskCard(orphan, [], true)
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

  return {
    asks,
    outcomes,
    runningActive: [],
    runningSnoozed: [],
    badgeCount: asks.length + outcomes.length,
    hasUrgentAsks: asks.length > 0,
    nextSnoozeWakeMs: null,
  }
}

export interface InboxDeliverySessionGroup {
  groupKey: string
  lead: InboxDeliveryItem
  olderTurns: InboxDeliveryItem[]
  allTurns: InboxDeliveryItem[]
  actionableTurns: InboxDeliveryItem[]
  hasError: boolean
}

export function groupPendingDeliveriesBySession(
  items: readonly InboxDeliveryItem[],
): InboxDeliverySessionGroup[] {
  const buckets = new Map<string, InboxDeliveryItem[]>()
  const order: string[] = []
  for (const d of items) {
    let key: string
    if (d.pinnedCompleted) {
      key = `pinned:${d.itemKey}`
    } else if (!d.pane && !d.agentSession && !d.instanceId) {
      key = `single:${d.itemKey}`
    } else {
      key = `${d.hostId}\0${d.server}\0${d.pane}\0${d.agentSession || d.instanceId || ''}`
    }
    let list = buckets.get(key)
    if (!list) {
      list = []
      buckets.set(key, list)
      order.push(key)
    }
    list.push(d)
  }

  const out: InboxDeliverySessionGroup[] = []
  for (const groupKey of order) {
    const list = buckets.get(groupKey)!
    // Pure chronological order inside each session group so groupTurns[0] / lead
    // is ALWAYS the genuinely newest turn, never an older failed turn mislabeled as latest.
    const sortedTurns = [...list].sort((a, b) => {
      if (a.createdAt !== b.createdAt) return b.createdAt - a.createdAt
      if (a.id !== b.id) return b.id - a.id
      return a.itemKey.localeCompare(b.itemKey)
    })
    const lead = sortedTurns[0]
    const olderTurns = sortedTurns.slice(1)
    const allTurns = sortedTurns
    const actionableTurns = allTurns.filter((t) => !t.pinnedCompleted && t.state === 'pending')
    const hasError = allTurns.some((t) => t.outcomeKind !== 'done')
    out.push({
      groupKey,
      lead,
      olderTurns,
      allTurns,
      actionableTurns,
      hasError,
    })
  }
  out.sort((a, b) => {
    const ra = a.hasError ? 0 : 1
    const rb = b.hasError ? 0 : 1
    if (ra !== rb) return ra - rb
    if (a.lead.createdAt !== b.lead.createdAt) return b.lead.createdAt - a.lead.createdAt
    if (a.lead.id !== b.lead.id) return b.lead.id - a.lead.id
    return a.groupKey.localeCompare(b.groupKey)
  })
  return out
}

export function resolveVisibleInboxSelection(opts: {
  openedItemKey: string | null
  navigableKeys: readonly string[]
  isSplitLayout: boolean
  openedConversationKey?: string | null
  navigableConversationKeys?: ReadonlyMap<string, string>
}): { nextKey: string | null; closeDrill: boolean } {
  const { openedItemKey, navigableKeys, isSplitLayout, openedConversationKey, navigableConversationKeys } = opts
  if (openedItemKey && navigableKeys.includes(openedItemKey)) {
    return { nextKey: openedItemKey, closeDrill: false }
  }
  if (openedConversationKey && navigableConversationKeys) {
    for (const key of navigableKeys) {
      if (navigableConversationKeys.get(key) === openedConversationKey) {
        return { nextKey: key, closeDrill: false }
      }
    }
  }
  if (isSplitLayout) {
    return { nextKey: navigableKeys[0] ?? null, closeDrill: false }
  }
  return { nextKey: null, closeDrill: true }
}

// ---------------------------------------------------------------------------
// Snooze Presets, Resizable Split Clamp, Keyboard Guard & Deep-Link Matrix
// ---------------------------------------------------------------------------

export interface InboxSnoozePreset {
  id: 'quota_reset' | '30m' | '2h' | 'tomorrow_9am'
  untilMs: number
  durationMs: number
  timeLabel?: string
}

export function formatLocalHHMM(ms: number): string {
  const d = new Date(ms)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

export function formatSnoozeUntil(
  untilMs: number,
  nowMs = Date.now(),
  lang = 'zh',
): string {
  if (!untilMs || !Number.isFinite(untilMs)) return ''
  const u = new Date(untilMs)
  const n = new Date(nowMs)
  const hhmm = formatLocalHHMM(untilMs)
  if (
    u.getFullYear() === n.getFullYear() &&
    u.getMonth() === n.getMonth() &&
    u.getDate() === n.getDate()
  ) {
    return hhmm
  }
  const tomorrow = new Date(n.getFullYear(), n.getMonth(), n.getDate() + 1)
  if (
    u.getFullYear() === tomorrow.getFullYear() &&
    u.getMonth() === tomorrow.getMonth() &&
    u.getDate() === tomorrow.getDate()
  ) {
    return lang.toLowerCase().startsWith('zh') ? `明天 ${hhmm}` : `Tomorrow ${hhmm}`
  }
  const mm = String(u.getMonth() + 1).padStart(2, '0')
  const dd = String(u.getDate()).padStart(2, '0')
  return `${mm}-${dd} ${hhmm}`
}

export function formatInboxShortAgo(
  ts: number | undefined,
  nowMs: number,
  lang = 'zh',
): string {
  if (!ts || ts <= 0 || !Number.isFinite(ts)) return ''
  const ms = ts < 1e11 ? ts * 1000 : ts
  const diff = Math.max(0, nowMs - ms)
  const isZh = lang.toLowerCase().startsWith('zh')
  if (diff < 60_000) return isZh ? '刚刚' : 'now'
  if (diff < 3_600_000) {
    const m = Math.floor(diff / 60_000)
    return isZh ? `${m} 分钟` : `${m}m`
  }
  if (diff < 86_400_000) {
    const h = Math.floor(diff / 3_600_000)
    return isZh ? `${h} 小时` : `${h}h`
  }
  if (diff < 30 * 86_400_000) {
    const d = Math.floor(diff / 86_400_000)
    return isZh ? `${d} 天` : `${d}d`
  }
  const mo = Math.floor(diff / (30 * 86_400_000))
  return isZh ? `${mo} 个月` : `${mo}mo`
}

export function computeSnoozePresets(
  nowMs: number,
  opts?: { quotaResetMs?: number | null },
): InboxSnoozePreset[] {
  const presets: InboxSnoozePreset[] = []
  const maxUntil = nowMs + MAX_DELIVERY_SNOOZE_MS
  const quotaMs = opts?.quotaResetMs
  if (typeof quotaMs === 'number' && Number.isFinite(quotaMs) && quotaMs > nowMs + 60_000) {
    const clamped = Math.min(quotaMs, maxUntil)
    presets.push({
      id: 'quota_reset',
      untilMs: clamped,
      durationMs: clamped - nowMs,
      timeLabel: formatLocalHHMM(clamped),
    })
  }
  const d30 = 30 * 60_000
  presets.push({ id: '30m', untilMs: nowMs + d30, durationMs: d30 })
  const d2h = 2 * 3600_000
  presets.push({ id: '2h', untilMs: nowMs + d2h, durationMs: d2h })

  const tomorrow = new Date(nowMs)
  tomorrow.setDate(tomorrow.getDate() + 1)
  tomorrow.setHours(9, 0, 0, 0)
  const tomorrowMs = Math.min(tomorrow.getTime(), maxUntil)
  if (tomorrowMs > nowMs) {
    presets.push({
      id: 'tomorrow_9am',
      untilMs: tomorrowMs,
      durationMs: tomorrowMs - nowMs,
      timeLabel: '09:00',
    })
  }
  return presets
}

// Dynamic desktop split-pane clamp:
// list width in [300, Math.min(500, Math.max(300, containerWidth - 445))],
// guaranteeing the right detail pane always keeps >= 440px (+ 5px grip) at >= 860px.
export function clampInboxListWidth(desired: number, containerWidth: number): number {
  const maxWidth = Math.min(500, Math.max(300, Math.floor(containerWidth) - 445))
  const safeDesired = Number.isFinite(desired) ? desired : 360
  return Math.max(300, Math.min(maxWidth, Math.round(safeDesired)))
}

export interface InboxShortcutEventLike {
  key: string
  code?: string
  ctrlKey?: boolean
  metaKey?: boolean
  altKey?: boolean
  shiftKey?: boolean
  repeat?: boolean
  isComposing?: boolean
  keyCode?: number
}

export interface InboxShortcutContext {
  active: boolean
  modalOpen: boolean
  menuOpen: boolean
  inInput: boolean
  inTerminal: boolean
  inApprovalForm: boolean
  tab: InboxTabKind
  selectedKind: 'ask' | 'delivery' | null
  selectedPinnedCompleted?: boolean
  selectedCanSnooze?: boolean
  canOpenDetail?: boolean
  canUndo: boolean
}

export type InboxShortcutAction =
  | { action: 'ignore' }
  | { action: 'move'; delta: 1 | -1 }
  | { action: 'mark_done' }
  | { action: 'focus_reply' }
  | { action: 'toggle_read' }
  | { action: 'open_snooze' }
  | { action: 'reopen' }
  | { action: 'open_workbench' }
  | { action: 'open_detail' }
  | { action: 'focus_search' }
  | { action: 'escape' }
  | { action: 'undo' }

export function resolveInboxShortcut(
  e: InboxShortcutEventLike,
  ctx: InboxShortcutContext,
): InboxShortcutAction {
  if (!ctx.active || ctx.modalOpen || ctx.menuOpen) return { action: 'ignore' }
  if (e.isComposing || e.keyCode === 229 || e.repeat) return { action: 'ignore' }
  if (ctx.inTerminal) return { action: 'ignore' }

  const k = e.key
  const low = k.toLowerCase()

  // Escape works even from the inbox search input (caller clears search / returns focus to list).
  if (k === 'Escape' && !e.ctrlKey && !e.metaKey && !e.altKey) {
    return { action: 'escape' }
  }

  if (ctx.inInput || ctx.inApprovalForm) return { action: 'ignore' }

  // Cmd/Ctrl+Z for 5s Undo (without Shift or Alt).
  if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && low === 'z') {
    return ctx.canUndo ? { action: 'undo' } : { action: 'ignore' }
  }

  // Never hijack any other Ctrl/Meta/Alt shortcuts (e.g. Ctrl+Shift+I, Ctrl+F).
  if (e.ctrlKey || e.metaKey || e.altKey) return { action: 'ignore' }

  // Single-column list drill-down on Enter (only when explicitly enabled by caller).
  if (k === 'Enter') {
    return ctx.canOpenDetail && ctx.selectedKind ? { action: 'open_detail' } : { action: 'ignore' }
  }

  // Explicitly forbidden keys: Backspace, digits 0-9.
  if (k === 'Backspace' || /^[0-9]$/.test(k)) {
    return { action: 'ignore' }
  }

  if (low === 'j' || k === 'ArrowDown') return { action: 'move', delta: 1 }
  if (low === 'k' || k === 'ArrowUp') return { action: 'move', delta: -1 }
  if (k === '/') return { action: 'focus_search' }
  if (low === 'o') {
    return ctx.selectedKind ? { action: 'open_workbench' } : { action: 'ignore' }
  }
  if (low === 'e') {
    return ctx.tab === 'pending' && ctx.selectedKind === 'delivery' && !ctx.selectedPinnedCompleted
      ? { action: 'mark_done' }
      : { action: 'ignore' }
  }
  if (low === 'u') {
    return ctx.selectedKind === 'delivery' && !ctx.selectedPinnedCompleted
      ? { action: 'toggle_read' }
      : { action: 'ignore' }
  }
  if (low === 'h') {
    return ctx.tab === 'pending' && ctx.selectedKind === 'delivery' && ctx.selectedCanSnooze
      ? { action: 'open_snooze' }
      : { action: 'ignore' }
  }
  if (low === 'r') {
    if (ctx.tab === 'recent' && ctx.selectedKind === 'delivery') {
      return { action: 'reopen' }
    }
    if (ctx.tab === 'pending' && ctx.selectedKind === 'delivery' && !ctx.selectedPinnedCompleted) {
      return { action: 'focus_reply' }
    }
    return { action: 'ignore' }
  }
  return { action: 'ignore' }
}

// Deep-link compatibility matrix:
// concrete session (s/pane/inst/host+mux) > alert_tag > group=needs > /inbox > default
export type InboxDeepLinkDecision =
  | { action: 'none' }
  | { action: 'desktop_inbox'; replace: boolean }
  | { action: 'mobile_inbox_segment'; replacePath?: string }

export function resolveInboxDeepLink(opts: {
  pathname: string
  search: string
  isPhone: boolean
  defaultHome?: string | null
}): InboxDeepLinkDecision {
  const path = (opts.pathname || '/').split('?')[0].split('#')[0] || '/'
  const q = new URLSearchParams(opts.search.startsWith('?') ? opts.search.slice(1) : opts.search)
  const hasConcrete =
    Boolean(q.get('s')?.trim()) ||
    Boolean(q.get('pane')?.trim()) ||
    Boolean(q.get('inst')?.trim()) ||
    (Boolean(q.get('host')?.trim()) && Boolean(q.get('mux')?.trim()))
  if (hasConcrete) return { action: 'none' }
  if (q.get('alert_tag')?.trim()) return { action: 'none' }

  if (path === '/inbox') {
    if (opts.isPhone) {
      return { action: 'mobile_inbox_segment', replacePath: '/agents' }
    }
    return { action: 'none' }
  }

  const isAgentsPath = path === '/agents' || (path === '/' && opts.defaultHome !== 'hosts')
  if (isAgentsPath && q.get('group') === 'needs') {
    if (opts.isPhone) {
      return { action: 'mobile_inbox_segment', replacePath: path === '/' ? '/' : '/agents' }
    }
    return { action: 'desktop_inbox', replace: true }
  }

  return { action: 'none' }
}

// ---------------------------------------------------------------------------
// 2000ms Exit Settle Grace Reducer (retained for compatibility)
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

    if (!prev || nextSection === 'ask' || isBypassed) {
      if (nextCard) {
        nextState[key] = { card: nextCard, section: nextCard.section }
        finalByKey.set(key, nextCard)
      }
      continue
    }

    if (prev.section === nextSection && nextCard) {
      nextState[key] = { card: nextCard, section: nextCard.section }
      finalByKey.set(key, nextCard)
      continue
    }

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
    if (prevFocusedKey !== null) return prevFocusedKey
    return firstTargetKey(asks[0]) ?? outcomes[0]?.key ?? null
  }
  if (reason === 'user_resolved_current') {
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
