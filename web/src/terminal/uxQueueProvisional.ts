import type { SessionInfo } from '../api'
import type { AgentRow } from './agents'
import {
  findArrivingEntry,
  type ArrivingAgentState,
  type ProvisionalEntryLike,
  type ProvisionalSessionRef,
} from './newAgentPolicy'
import {
  camesAfter,
  matchMergedSent,
  matchesUntimedQueueText,
  pairSent,
  queueRows,
  recentUserEntrySlice,
  sameMessage,
  sameOrTruncatedMessage,
  squeezed,
  type Submission,
  type Waiting,
} from './sentSeen'

// ---------------------------------------------------------------------------
// #7A: Cross-turn queue handoff grace & unified queue visibility policy
// ---------------------------------------------------------------------------

export const QUEUE_HANDOFF_GRACE_MS = 12_000
const QUEUE_TS_FUTURE_SKEW_MS = 60_000

export interface QueueVisibilityInput {
  convoStatus: string
  agentKind?: string | null
  agentStatus?: string | null
  agentExited?: boolean
  queuedCount: number
  queueHandoffActive?: boolean
}

export function isAgyPausedQueueState(
  agentKind?: string | null,
  agentStatus?: string | null,
): boolean {
  return agentKind === 'agy' && (agentStatus === 'idle' || agentStatus === 'done')
}

/**
 * Single source of truth for whether the `<Queue>` strip is rendered (used by
 * both `ConversationView` `showQueue` and `AgentsChat` `queueShown`), ensuring
 * `pairSent` consumption of `convo.queued` and visible `<Queue>` rendering are
 * strictly equivalent so a queued message never disappears into limbo.
 */
export function shouldShowConvoQueue(input: QueueVisibilityInput): boolean {
  if (input.queuedCount <= 0) return false
  const isAgy = input.agentKind === 'agy'
  const isAgyPausedQueue = isAgyPausedQueueState(input.agentKind, input.agentStatus)
  const hasAgyNoLogQueue = isAgy && input.convoStatus === 'none' && input.queuedCount > 0
  if (input.convoStatus !== 'ready' && !hasAgyNoLogQueue) return false
  if (isAgyPausedQueue) return true
  if (input.agentStatus !== 'idle' && input.agentStatus !== 'done') return true
  if (!isAgy && !input.agentExited && input.queueHandoffActive) return true
  return false
}

export interface QueueHandoffItem {
  text: string
  ts?: string
  from?: string
  note?: boolean
}

export interface QueueHandoffState {
  bind: string
  readySeen: boolean
  wasActiveWithQueue: boolean
  until: number
  queuedKeys: readonly string[]
  queuedSig: string
}

export interface QueueHandoffInput {
  bindKey: string
  convoStatus: string
  agentKind?: string | null
  agentStatus?: string | null
  agentExited?: boolean
  queued?: readonly QueueHandoffItem[]
  hasPending: boolean
  interrupted: boolean
  nowMs: number
}

function buildQueueItemKeys(queued?: readonly QueueHandoffItem[]): string[] {
  if (!queued || queued.length === 0) return []
  const seen = new Map<string, number>()
  const out: string[] = []
  for (const q of queued) {
    const base = `${q.ts ?? ''}\0${q.from ?? ''}\0${q.note ? '1' : '0'}\0${q.text}`
    const occ = seen.get(base) ?? 0
    seen.set(base, occ + 1)
    out.push(`${base}\0${occ}`)
  }
  return out
}

/**
 * Pure state machine tracking the 12-second cross-turn handoff grace window
 * for non-`agy` agents:
 * - While the agent is active (`working`/`blocked`) with queued or pending
 *   messages, remembers `wasActiveWithQueue = true` so the 12s countdown starts
 *   precisely when the turn ends (`working`/`blocked` -> `done`/`idle`).
 * - Also starts/refreshes grace when a brand-new queued item appears on an
 *   already-ready bind or carries a fresh timestamp within 12s.
 * - Immediately cancels grace on bind change, `agy`, agent exit, user Stop
 *   (`interrupted`), or when both queue and pending sends are empty.
 */
export function advanceQueueHandoffState(
  prev: QueueHandoffState | null,
  input: QueueHandoffInput,
): QueueHandoffState {
  const queuedKeys = buildQueueItemKeys(input.queued)
  const queuedSig = queuedKeys.join('\x1f')
  const sameBind = !!prev && prev.bind === input.bindKey
  const readySeen = (sameBind ? prev.readySeen : false) || input.convoStatus === 'ready'

  if (!input.bindKey || input.agentKind === 'agy' || input.agentExited || input.interrupted) {
    return {
      bind: input.bindKey,
      readySeen,
      wasActiveWithQueue: false,
      until: 0,
      queuedKeys,
      queuedSig,
    }
  }

  const prevReadySeen = sameBind ? prev.readySeen : false
  const prevWasActive = sameBind ? prev.wasActiveWithQueue : false
  const prevUntil = sameBind ? prev.until : 0
  const isActive = input.agentStatus === 'working' || input.agentStatus === 'blocked'
  const isSettled = input.agentStatus === 'idle' || input.agentStatus === 'done'
  const hasQueueOrPending = queuedKeys.length > 0 || input.hasPending

  if (isActive) {
    return {
      bind: input.bindKey,
      readySeen,
      wasActiveWithQueue: hasQueueOrPending,
      until: 0,
      queuedKeys,
      queuedSig,
    }
  }

  if (!hasQueueOrPending) {
    return {
      bind: input.bindKey,
      readySeen,
      wasActiveWithQueue: false,
      until: 0,
      queuedKeys,
      queuedSig,
    }
  }

  if (!isSettled) {
    // Unknown/transient status: `<Queue>` is already shown directly; preserve
    // `wasActiveWithQueue` so a `working -> unknown -> done` transition still
    // receives the full handoff grace upon reaching `done`.
    return {
      bind: input.bindKey,
      readySeen,
      wasActiveWithQueue: prevWasActive,
      until: prevUntil > input.nowMs ? prevUntil : 0,
      queuedKeys,
      queuedSig,
    }
  }

  let until = prevUntil > input.nowMs ? prevUntil : 0
  if (prevWasActive) {
    until = Math.max(until, input.nowMs + QUEUE_HANDOFF_GRACE_MS)
  }
  if (prevReadySeen && sameBind && prev) {
    const prevKeySet = new Set(prev.queuedKeys)
    if (queuedKeys.some((k) => !prevKeySet.has(k))) {
      until = Math.max(until, input.nowMs + QUEUE_HANDOFF_GRACE_MS)
    }
  }
  if (input.queued && input.queued.length > 0) {
    for (const q of input.queued) {
      if (!q.ts) continue
      const tsMs = Date.parse(q.ts)
      if (
        Number.isFinite(tsMs) &&
        input.nowMs - tsMs < QUEUE_HANDOFF_GRACE_MS &&
        tsMs <= input.nowMs + QUEUE_TS_FUTURE_SKEW_MS
      ) {
        const candidate = Math.min(input.nowMs + QUEUE_HANDOFF_GRACE_MS, tsMs + QUEUE_HANDOFF_GRACE_MS)
        if (candidate > input.nowMs) {
          until = Math.max(until, candidate)
        }
      }
    }
  }

  return {
    bind: input.bindKey,
    readySeen,
    wasActiveWithQueue: false,
    until,
    queuedKeys,
    queuedSig,
  }
}

export function isQueueHandoffActive(
  state: QueueHandoffState | null | undefined,
  input: {
    bindKey: string
    agentKind?: string | null
    agentExited?: boolean
    interrupted: boolean
    nowMs: number
  },
): boolean {
  if (!state || !input.bindKey || state.bind !== input.bindKey) return false
  if (input.agentKind === 'agy' || input.agentExited || input.interrupted) return false
  return state.until > 0 && input.nowMs < state.until
}

// ---------------------------------------------------------------------------
// #7B: Render-time synchronous deduplication & queued-to-entry carry claim
// ---------------------------------------------------------------------------

export const QUEUED_CARRY_MAX = 50
export const QUEUED_CARRY_LEFT_TTL_MS = 15_000

export interface QueuedConsumedCarry {
  id: number
  text: string
  after: number
  afterTs?: string
  at: number
  queueKey: number
  leftQueueAtMs?: number
}

export interface PendingSentLike extends Waiting {
  bind: string
  gen: number
}

export interface ConvoEntryPartLike {
  kind: string
  text?: string
  path?: string
  truncated?: boolean
}

export interface ConvoEntryLike {
  role: string
  seq: number
  ts?: string
  parts: readonly ConvoEntryPartLike[]
}

export interface ReconcilePendingInput<P extends PendingSentLike> {
  convoStatus: string
  convoGen: number
  convoEntries: readonly ConvoEntryLike[]
  convoQueued?: { text: string; ts?: string; from?: string; note?: boolean }[]
  agy: boolean
  queueShown: boolean
  agentStatus?: string | null
  bindKey: string
  zeroKey: string
  sent: readonly P[]
  used?: ReadonlySet<number>
  queuedCarry?: readonly QueuedConsumedCarry[]
  nowMs?: number
}

export function buildUserEntrySubmissions(entries: readonly ConvoEntryLike[]): Submission[] {
  return entries
    .filter((e) => e.role === 'user')
    .map((e) => {
      const imagePaths: string[] = []
      let truncated = false
      const text = e.parts
        .map((x) => {
          if (x.kind === 'text') {
            if (x.truncated) truncated = true
            return x.text ?? ''
          }
          if (x.kind === 'image') {
            if (x.path) {
              imagePaths.push(x.path)
              return /\s/.test(x.path) ? `"${x.path}"` : x.path
            }
            return '[Image #0]'
          }
          return ''
        })
        .join('\n')
      return {
        key: e.seq,
        seq: e.seq,
        ts: e.ts,
        text,
        ...(imagePaths.length > 0 ? { imagePaths } : {}),
        ...(truncated ? { truncated: true } : {}),
      }
    })
}

export function appendQueuedCarry(
  carry: readonly QueuedConsumedCarry[],
  item: QueuedConsumedCarry,
  max = QUEUED_CARRY_MAX,
): QueuedConsumedCarry[] {
  if (carry.some((c) => c.id === item.id)) return [...carry].slice(-max)
  return [...carry, item].slice(-max)
}

export interface ClaimQueuedCarryInput {
  carry: readonly QueuedConsumedCarry[]
  entrySubs: readonly Submission[]
  allQueueSubs: readonly Submission[]
  used: ReadonlySet<number>
  nowMs: number
  agentKind?: string | null
  agentStatus?: string | null
  leftTtlMs?: number
}

export interface ClaimQueuedCarryResult {
  nextCarry: QueuedConsumedCarry[]
  claimedKeys: Set<number>
}

function queueSubMatchesCarry(q: Submission, c: QueuedConsumedCarry): boolean {
  return q.key === c.queueKey || sameMessage(q.text, c.text) || matchesUntimedQueueText(q.text, c.text)
}

/**
 * Claims newly logged user entries (`s.seq !== undefined`) that correspond to
 * previously queue-consumed messages before `pairSent` runs, preventing a
 * dequeued earlier message from falsely consuming a later still-pending send
 * (e.g. one holding a `409 corrald_unknown_result` warning).
 *
 * Pure function: never mutates `carry`, `entrySubs`, `allQueueSubs`, or `used`.
 */
export function claimQueuedCarryEntries(input: ClaimQueuedCarryInput): ClaimQueuedCarryResult {
  const { carry, entrySubs, allQueueSubs, used, nowMs, agentKind, agentStatus } = input
  const leftTtlMs = input.leftTtlMs ?? QUEUED_CARRY_LEFT_TTL_MS
  // Only `agy` in approval-blocked state temporarily hides `convo.queued` on the
  // backend (`convo_agy_input.go`); during normal `working`/`idle`/`done`, a
  // disappeared queue item means it was genuinely cancelled or already dequeued.
  const holdExpiry = agentKind === 'agy' && agentStatus === 'blocked'
  const claimedKeys = new Set<number>()
  if (carry.length === 0) return { nextCarry: [], claimedKeys }

  // Unconditionally drop carries that already expired (`>= leftTtlMs` since
  // leaving `convo.queued` and not currently back in `allQueueSubs`) so an
  // expired item can NEVER resurrect on a later status transition.
  const liveCarry: QueuedConsumedCarry[] = []
  for (const c of carry) {
    if (
      c.leftQueueAtMs !== undefined &&
      nowMs - c.leftQueueAtMs >= leftTtlMs &&
      !allQueueSubs.some((q) => queueSubMatchesCarry(q, c))
    ) {
      continue
    }
    liveCarry.push(c)
  }
  if (liveCarry.length === 0) return { nextCarry: [], claimedKeys }

  const unmatched: QueuedConsumedCarry[] = []
  let i = 0
  while (i < liveCarry.length) {
    const c = liveCarry[i]
    let consumedCount = 0
    for (const s of entrySubs) {
      if (s.seq === undefined || used.has(s.key) || claimedKeys.has(s.key) || !camesAfter(s, c)) continue
      if (sameOrTruncatedMessage(s.text, c.text, s.imagePaths, s.truncated) || matchesUntimedQueueText(c.text, s.text)) {
        claimedKeys.add(s.key)
        consumedCount = 1
        break
      }
      // Support multi-message merges (e.g. Antigravity combining consecutive
      // queued turns into one logged user turn separated by newlines).
      const maxEnd = Math.min(liveCarry.length, i + 16)
      for (let j = i + 1; j < maxEnd; j++) {
        if (!camesAfter(s, liveCarry[j])) break
        const combined = liveCarry
          .slice(i, j + 1)
          .map((x) => x.text)
          .join('\n')
        if (sameOrTruncatedMessage(s.text, combined, s.imagePaths, s.truncated)) {
          claimedKeys.add(s.key)
          consumedCount = j - i + 1
          break
        }
      }
      if (consumedCount > 0) break
    }
    if (consumedCount > 0) {
      i += consumedCount
    } else {
      unmatched.push(c)
      i++
    }
  }

  // Track which unmatched carries are still sitting in `convo.queued` (with
  // multiplicity). While `working`/`blocked` (e.g. agy approval dialog hiding
  // queued items), pause expiry completely; only start the 15s TTL once settled.
  const remainingQueue = [...allQueueSubs]
  const consumeStillInQueue = (c: QueuedConsumedCarry): boolean => {
    let idx = remainingQueue.findIndex((q) => q.key === c.queueKey)
    if (idx < 0) {
      idx = remainingQueue.findIndex((q) => sameMessage(q.text, c.text) || matchesUntimedQueueText(q.text, c.text))
    }
    if (idx < 0) return false
    remainingQueue.splice(idx, 1)
    return true
  }

  const nextCarry: QueuedConsumedCarry[] = []
  for (const c of unmatched) {
    if (consumeStillInQueue(c) || holdExpiry) {
      nextCarry.push(c.leftQueueAtMs !== undefined ? { ...c, leftQueueAtMs: undefined } : c)
      continue
    }
    const leftAt = c.leftQueueAtMs ?? nowMs
    if (nowMs - leftAt < leftTtlMs) {
      nextCarry.push(c.leftQueueAtMs === leftAt ? c : { ...c, leftQueueAtMs: leftAt })
    }
  }

  return { nextCarry: nextCarry.slice(-QUEUED_CARRY_MAX), claimedKeys }
}

/**
 * Pure, side-effect-free counterpart to `AgentsChat`'s `sent` reconciliation
 * effect. Called synchronously during render to exclude pending optimistic
 * sends that are already present in `convo.entries` or visible `convo.queued`,
 * eliminating the 1-frame double-bubble flash and scroll-height jump without
 * mutating `used`, `queuedCarry`, `arrived`, drafts, or React state.
 */
export function computeMatchedPendingIds<P extends PendingSentLike>(
  input: ReconcilePendingInput<P>,
): Set<number> {
  const canReconcileSent =
    input.convoStatus === 'ready' ||
    (input.agy && input.convoStatus === 'none' && (input.convoQueued?.length ?? 0) > 0)
  if (!canReconcileSent) return new Set()

  const ofThis = (bind: string) => bind === input.bindKey || (!!input.zeroKey && bind === input.zeroKey)
  const mineForThis: P[] = []
  for (const p of input.sent) {
    if (!ofThis(p.bind)) continue
    let q = p
    if (q.bind !== input.bindKey) q = { ...q, bind: input.bindKey }
    if (q.gen !== input.convoGen) q = { ...q, gen: input.convoGen, after: -Infinity }
    mineForThis.push(q)
  }
  if (mineForThis.length === 0) return new Set()

  const carry = input.queuedCarry ?? []
  const recentEntries = recentUserEntrySlice(input.convoEntries, carry.length > 0 ? [...mineForThis, ...carry] : mineForThis)
  const entrySubs = buildUserEntrySubmissions(recentEntries)
  const allQueueSubs = queueRows(input.convoQueued)

  // Clone `used` so render-time matching never mutates external state.
  const usedClone = new Set<number>(input.used ?? [])
  if (carry.length > 0) {
    const { claimedKeys } = claimQueuedCarryEntries({
      carry,
      entrySubs,
      allQueueSubs,
      used: usedClone,
      nowMs: input.nowMs ?? Date.now(),
      agentKind: input.agy ? 'agy' : undefined,
      agentStatus: input.agentStatus,
    })
    for (const k of claimedKeys) usedClone.add(k)
  }

  const subs: Submission[] = [...entrySubs, ...(input.queueShown ? allQueueSubs : [])]
  const found = pairSent(mineForThis, subs, usedClone)
  if (found.length === 0) return new Set()

  const gone = new Set<number>(found.map((f) => f.p.id))
  for (const { p, s } of found) {
    if (!p.unqueued) continue
    const whole = squeezed(s.text)
    const group = mineForThis.filter((q) => q.unqueued).sort((a, b) => a.id - b.id)
    const at = group.findIndex((q) => q.id === p.id)
    run: for (let i = 0; i <= at; i++) {
      for (let j = at; j < group.length; j++) {
        if (j === i) continue
        if (squeezed(group.slice(i, j + 1).map((q) => q.text).join('\n')) === whole) {
          for (const q of group.slice(i, j + 1)) gone.add(q.id)
          break run
        }
      }
    }
  }

  const mergedMatches = matchMergedSent(mineForThis, found, gone)
  for (const { p: q } of mergedMatches) {
    gone.add(q.id)
  }

  return gone
}

// ---------------------------------------------------------------------------
// #8: Immediate provisional sidebar/PhoneList entries & tmux key upgrade sync
// ---------------------------------------------------------------------------

export interface ProvisionalDisplayEntry {
  key: string
  s: SessionInfo
  pane?: string
  row?: AgentRow
  provisional?: true
}

/**
 * Merges still-arriving agents into `entries` for display in the sidebar and
 * mobile `PhoneList`:
 * - Skips closed tabs and locally-gone entries.
 * - Immediately skips any arriving item whose real entry already matches via
 *   `findArrivingEntry(entries, item)` (zero 1-frame duplicate rows).
 * - For `tmux`, replaces an un-upgraded bare session row (`!e.pane && e.key === item.key`)
 *   in place so keys remain unique.
 */
export function buildEntriesWithArriving<E extends ProvisionalDisplayEntry>(
  entries: readonly E[],
  arriving: ReadonlyMap<string, ArrivingAgentState<SessionInfo>> | readonly ArrivingAgentState<SessionInfo>[],
  gone: ReadonlySet<string>,
  now = Date.now(),
): E[] {
  const items: readonly ArrivingAgentState<SessionInfo>[] = Array.isArray(arriving)
    ? arriving
    : [...(arriving as ReadonlyMap<string, ArrivingAgentState<SessionInfo>>).values()]
  if (items.length === 0) return entries as E[]

  let out: E[] | null = null
  const addedKeys = new Set<string>()

  for (const item of items) {
    if (item.tabClosed || gone.has(item.key)) continue
    if (findArrivingEntry(entries, item)) continue
    if (addedKeys.has(item.key)) continue

    const curList = out ?? entries
    const bareIdx =
      item.s.persistence === 'tmux'
        ? curList.findIndex((e) => !e.pane && e.key === item.key)
        : -1
    if (bareIdx < 0 && curList.some((e) => e.key === item.key)) continue

    const createdAt = item.startedAt && item.startedAt > 0 ? item.startedAt : now
    const parentPane =
      item.parentKey && item.s.persistence === 'herdr'
        ? entries.find((x) => x.key === item.parentKey && x.s.id === item.s.id)?.pane
        : undefined
    const wsId = item.pane ? item.pane.split(':')[0] || 'arriving' : 'arriving'
    const synthRow: AgentRow = {
      key: item.key,
      s: item.s,
      ws: item.label || '',
      wsId,
      status: 'working',
      a: {
        pane_id: item.pane || '',
        agent: item.kind || 'claude',
        status: 'working',
        title: item.label || '',
        ...(item.label ? { thread_title: item.label } : {}),
        cwd: item.dir || '',
        since: createdAt,
        created_at: createdAt,
        ...(parentPane ? { parent_pane: parentPane } : {}),
      },
    }
    const synthEntry = {
      key: item.key,
      s: item.s,
      pane: item.pane || undefined,
      row: synthRow,
      provisional: true as const,
    } as E

    if (!out) out = [...entries]
    if (bareIdx >= 0) {
      out[bareIdx] = synthEntry
    } else {
      out.push(synthEntry)
    }
    addedKeys.add(item.key)
  }

  return out ?? (entries as E[])
}

/**
 * Maps provisional arriving keys (typically bare `tmuxKey(s)`) to their newly
 * arrived real entry keys (`agentKey(s, pane_id)`) during the render frame
 * before the cleanup effect upgrades workspace tab keys, preventing a 1-frame
 * highlight flicker.
 */
export function buildArrivingKeyUpgradeMap<
  S extends ProvisionalSessionRef,
  E extends ProvisionalEntryLike<S>,
>(
  entries: readonly E[],
  arriving: ReadonlyMap<string, ArrivingAgentState<S>> | readonly ArrivingAgentState<S>[],
): Map<string, string> {
  const upgrades = new Map<string, string>()
  const items: readonly ArrivingAgentState<S>[] = Array.isArray(arriving)
    ? arriving
    : [...(arriving as ReadonlyMap<string, ArrivingAgentState<S>>).values()]
  for (const item of items) {
    if (item.tabClosed) continue
    const real = findArrivingEntry(entries, item)
    if (real && real.key !== item.key) {
      upgrades.set(item.key, real.key)
    }
  }
  return upgrades
}

export function resolveEffectiveDisplayKey(
  key: string | null | undefined,
  upgrades: ReadonlyMap<string, string>,
): string | null {
  if (!key) return null
  return upgrades.get(key) ?? key
}

export function resolveEffectiveSplitKeys(
  splitKeys: ReadonlySet<string> | undefined,
  upgrades: ReadonlyMap<string, string>,
  effectiveCurrentKey: string | null,
): Set<string> | undefined {
  if (!splitKeys || splitKeys.size === 0) return undefined
  const out = new Set<string>()
  for (const k of splitKeys) {
    const mapped = upgrades.get(k) ?? k
    if (mapped && mapped !== effectiveCurrentKey) out.add(mapped)
  }
  return out.size > 0 ? out : undefined
}

/**
 * Only surface top-level arriving banners once an agent exceeds the 30s timeout
 * (`item.late === true`); during normal 1-5s startup the agent appears directly
 * in the sidebar/tab bar without pushing down the main conversation canvas.
 */
export function visibleArrivingBanners<S extends ProvisionalSessionRef>(
  arriving: ReadonlyMap<string, ArrivingAgentState<S>>,
): [string, ArrivingAgentState<S>][] {
  const out: [string, ArrivingAgentState<S>][] = []
  for (const [reqId, item] of arriving.entries()) {
    if (!item.tabClosed && item.late) out.push([reqId, item])
  }
  return out
}
