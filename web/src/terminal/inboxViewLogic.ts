import {
  inboxDeliveryConversationKey,
  normalizeOutcomeKind,
  type InboxDeliveryItem,
  type InboxDeliveryOutcomeKind,
  type InboxDeliveryRecord,
  type InboxDeliveryState,
  type InboxQueueItem,
  type InboxTabKind,
} from './inboxPolicy'

// Pure `/inbox` workspace & detail view helpers.
// Kept separate from `inboxPolicy.ts` so eager callers (`workbench.tsx`, `inboxStore.ts`,
// `AgentsChat.tsx`) do not pull `/inbox`-only view logic into the main `index-*.js` chunk.

export const SHIFT_GUARD_MS = 500
export const MAX_DELIVERY_SNOOZE_MS = 7 * 24 * 60 * 60 * 1000 // 7d
export const INBOX_UNDO_TTL_MS = 5000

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
  const targetKey = itemKey || conversationKey
  if (!targetKey) return prev
  const staleConvKey = conversationKey && conversationKey !== targetKey ? conversationKey : ''
  if (!text) {
    const hasTarget = prev.has(targetKey)
    const hasConv = Boolean(staleConvKey && prev.has(staleConvKey))
    if (!hasTarget && !hasConv) return prev
    const next = new Map(prev)
    next.delete(targetKey)
    if (staleConvKey) next.delete(staleConvKey)
    return next
  }
  const hasStaleConv = Boolean(staleConvKey && prev.has(staleConvKey))
  if (prev.get(targetKey) === text && !hasStaleConv) return prev
  const next = new Map(prev)
  next.set(targetKey, text)
  if (staleConvKey) next.delete(staleConvKey)
  return next
}

export function inboxItemConversationKey(item: InboxQueueItem): string {
  if (item.kind === 'ask') return item.itemKey
  return inboxDeliveryConversationKey(item)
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
// Snooze Presets, Resizable Split Clamp & Keyboard Guard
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
// InboxReturnBar Verification & Auto-Archive Transition Helpers
// ---------------------------------------------------------------------------

export interface InboxReturnExpectedItemLike {
  id: number
  initialVersion: number
  initialReadAt: number
  outcomeKind: InboxDeliveryOutcomeKind
  agentSession: string
}

export interface InboxReturnOriginLike {
  targetKey: string
  agentSession: string
  expectedItems: readonly InboxReturnExpectedItemLike[]
  nextItemKey: string | null
}

export interface InboxReturnDeliveryLike {
  id: number
  version: number
  state: InboxDeliveryState
  outcomeKind: InboxDeliveryOutcomeKind
  agentSession: string
  readAt: number
  pinnedCompleted?: boolean
}

export type InboxReturnBarAction = 'done_and_next' | 'next_item' | 'none'

export function normalizeReturnDeliveryRecord(
  d: Pick<InboxDeliveryRecord, 'id' | 'version' | 'state' | 'outcome_kind' | 'agent_session' | 'read_at'>,
): InboxReturnDeliveryLike {
  return {
    id: d.id,
    version: d.version,
    state: d.state,
    outcomeKind: normalizeOutcomeKind(d.outcome_kind),
    agentSession: d.agent_session,
    readAt: d.read_at,
  }
}

export function resolveVerifiedReturnItems(
  origin: InboxReturnOriginLike,
  sessionMatches: boolean,
  pendingDeliveries: readonly InboxReturnDeliveryLike[],
): { id: number; expected_version: number }[] {
  if (!sessionMatches || origin.expectedItems.length === 0) return []
  const pendingById = new Map<number, InboxReturnDeliveryLike>()
  for (const d of pendingDeliveries) {
    if (!d.pinnedCompleted && d.state === 'pending' && d.id > 0) {
      pendingById.set(d.id, d)
    }
  }
  const verified: { id: number; expected_version: number }[] = []
  for (const exp of origin.expectedItems) {
    const live = pendingById.get(exp.id)
    if (!live) return []
    if (live.outcomeKind !== exp.outcomeKind) return []
    if (live.agentSession !== exp.agentSession) return []
    // Only tolerate a single unread->read (+1) version bump; reject reopen/other mutations.
    if (live.version !== exp.initialVersion) {
      if (!(exp.initialReadAt === 0 && live.readAt > 0 && live.version === exp.initialVersion + 1)) {
        return []
      }
    }
    verified.push({ id: live.id, expected_version: live.version })
  }
  return verified
}

export function areExpectedReturnItemsArchived(
  origin: InboxReturnOriginLike,
  sessionMatches: boolean,
  deliveries: readonly InboxReturnDeliveryLike[],
): boolean {
  if (!sessionMatches || origin.expectedItems.length === 0) return false
  const doneById = new Map<number, InboxReturnDeliveryLike>()
  for (const d of deliveries) {
    if (d.state === 'done' && d.id > 0) {
      doneById.set(d.id, d)
    }
  }
  for (const exp of origin.expectedItems) {
    const rec = doneById.get(exp.id)
    if (!rec) return false
    if (rec.outcomeKind !== exp.outcomeKind) return false
    if (rec.agentSession !== exp.agentSession) return false
  }
  return true
}

export function resolveInboxReturnBarAction(opts: {
  origin: InboxReturnOriginLike
  matchesCurrent: boolean
  pendingDeliveries: readonly InboxReturnDeliveryLike[]
  recentDeliveries: readonly InboxReturnDeliveryLike[]
  pendingTotal: number
}): {
  action: InboxReturnBarAction
  verifiedItems: { id: number; expected_version: number }[]
  allExpectedAlreadyArchived: boolean
} {
  const verifiedItems = resolveVerifiedReturnItems(opts.origin, opts.matchesCurrent, opts.pendingDeliveries)
  if (opts.matchesCurrent && verifiedItems.length > 0) {
    return { action: 'done_and_next', verifiedItems, allExpectedAlreadyArchived: false }
  }
  const allExpectedAlreadyArchived = areExpectedReturnItemsArchived(
    opts.origin,
    opts.matchesCurrent,
    opts.recentDeliveries,
  )
  if (
    opts.matchesCurrent &&
    allExpectedAlreadyArchived &&
    (opts.origin.nextItemKey !== null || opts.pendingTotal > 0)
  ) {
    return { action: 'next_item', verifiedItems: [], allExpectedAlreadyArchived: true }
  }
  return { action: 'none', verifiedItems: [], allExpectedAlreadyArchived }
}
