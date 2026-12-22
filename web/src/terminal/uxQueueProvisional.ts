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
  isCommand,
  matchMergedSent,
  matchesLineSeparatedMergedGroup,
  matchesUntimedQueueText,
  pairSent,
  picturesIn,
  queueRows,
  recentUserEntrySlice,
  sameMessage,
  sameOrTruncatedMessage,
  type ImageConflictShadow,
  type PairMatch,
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

export const QUEUED_CARRY_MAX = 64
export const QUEUED_CARRY_LEFT_TTL_MS = 15_000
export const EXPIRED_IMAGE_SHADOW_MAX = 64
export const AMBIGUOUS_IMAGE_SUBS_MAX = 200

export type { ImageConflictShadow }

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
  state?: string
  was?: string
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
  convoQueued?: readonly {
    text: string
    ts?: string
    from?: string
    note?: boolean
    image_count?: number
    imageCount?: number
  }[]
  agy: boolean
  queueShown: boolean
  agentStatus?: string | null
  bindKey: string
  zeroKey: string
  sent: readonly P[]
  used?: ReadonlySet<number>
  queuedCarry?: readonly QueuedConsumedCarry[]
  ambiguousImageSubs?: ReadonlyMap<number, number>
  expiredImageShadows?: readonly ImageConflictShadow[]
  nowMs?: number
}

export function buildUserEntrySubmissions(entries: readonly ConvoEntryLike[]): Submission[] {
  return entries
    .filter((e) => e.role === 'user')
    .map((e) => {
      const orderedPics: string[] = []
      let hasStructuredImagePath = false
      let truncated = false
      const text = e.parts
        .map((x) => {
          if (x.kind === 'text') {
            if (x.truncated) truncated = true
            const body = x.text ?? ''
            if (body) {
              for (const p of picturesIn(body)) orderedPics.push(p)
            }
            return body
          }
          if (x.kind === 'image') {
            if (x.path) {
              hasStructuredImagePath = true
              orderedPics.push(x.path)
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
        ...(hasStructuredImagePath ? { imagePaths: orderedPics } : {}),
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
  // leaving `convo.queued`) so an expired item can NEVER resurrect on a later
  // status transition or when a new same-text message enters `allQueueSubs`.
  const liveCarry: QueuedConsumedCarry[] = []
  for (const c of carry) {
    if (c.leftQueueAtMs !== undefined && nowMs - c.leftQueueAtMs >= leftTtlMs) {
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
      const maxEnd = Math.min(liveCarry.length, i + 64)
      for (let j = i + 1; j < maxEnd; j++) {
        if (!camesAfter(s, liveCarry[j])) break
        if (matchesLineSeparatedMergedGroup(s, liveCarry.slice(i, j + 1))) {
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
      idx = remainingQueue.findIndex(
        (q) => sameMessage(q.text, c.text) || matchesUntimedQueueText(q.text, c.text, q.imageCount),
      )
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

export interface PendingMatchResult {
  strongGone: Set<number>
  weakSuppressed: Set<number>
  allHidden: Set<number>
}

/**
 * Pure, side-effect-free counterpart to `AgentsChat`'s `sent` reconciliation
 * effect, splitting strong delivery matches (logged turns or exact timestamped
 * queue rows) from weak untimed screen-scraped queue matches.
 *
 * Weak untimed matches are ONLY eligible to suppress the duplicate pending
 * bubble during render while `<Queue>` is visible (`queueShown === true`), and
 * NEVER suppress `unknownResult`, `stuck`, or uncertain-draft (`was`) items.
 */
export function computePendingMatches<P extends PendingSentLike>(
  input: ReconcilePendingInput<P>,
): PendingMatchResult {
  const empty: PendingMatchResult = {
    strongGone: new Set(),
    weakSuppressed: new Set(),
    allHidden: new Set(),
  }
  const canReconcileSent =
    input.convoStatus === 'ready' ||
    (input.agy && input.convoStatus === 'none' && (input.convoQueued?.length ?? 0) > 0)
  if (!canReconcileSent) return empty

  const ofThis = (bind: string) => bind === input.bindKey || (!!input.zeroKey && bind === input.zeroKey)
  const mineForThis: P[] = []
  for (const p of input.sent) {
    if (!ofThis(p.bind)) continue
    let q = p
    if (q.bind !== input.bindKey) q = { ...q, bind: input.bindKey }
    if (q.gen !== input.convoGen) q = { ...q, gen: input.convoGen, after: -Infinity }
    mineForThis.push(q)
  }
  if (mineForThis.length === 0) return empty

  const carry = input.queuedCarry ?? []
  const recentEntries = recentUserEntrySlice(input.convoEntries, carry.length > 0 ? [...mineForThis, ...carry] : mineForThis)
  const entrySubs = buildUserEntrySubmissions(recentEntries)
  const allQueueSubs = queueRows(input.convoQueued)

  const res = reconcileStrongSent({
    mineForThis,
    entrySubs,
    allQueueSubs,
    queueShown: input.queueShown,
    used: input.used ?? new Set<number>(),
    existingCarry: carry,
    ambiguousImageSubs: input.ambiguousImageSubs,
    expiredImageShadows: input.expiredImageShadows,
    nowMs: input.nowMs ?? Date.now(),
    agentKind: input.agy ? 'agy' : undefined,
    agentStatus: input.agentStatus,
  })

  const strongGone = res.goneIds
  const weakSuppressed = new Set<number>()
  if (input.queueShown) {
    for (const { p } of res.weakFound) {
      if (strongGone.has(p.id)) continue
      if (p.unknownResult || p.state === 'stuck' || p.was !== undefined) continue
      weakSuppressed.add(p.id)
    }
  }

  const allHidden = new Set<number>(strongGone)
  for (const id of weakSuppressed) allHidden.add(id)
  return { strongGone, weakSuppressed, allHidden }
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
  outWeakSuppressed?: Set<number>,
): Set<number> {
  const res = computePendingMatches(input)
  if (outWeakSuppressed) {
    for (const id of res.weakSuppressed) outWeakSuppressed.add(id)
  }
  return res.allHidden
}

export interface ReconcileCommitResult<P extends PendingSentLike> {
  strongFound: PairMatch<P>[]
  weakFound: PairMatch<P>[]
  goneIds: Set<number>
  arrivedIds: Set<number>
  clearDraftIds: Set<number>
  claimedUsedKeys: Set<number>
  nextCarry: QueuedConsumedCarry[]
  nextAmbiguousImageSubs: Map<number, number>
  nextExpiredImageShadows: ImageConflictShadow[]
  anyArrived: boolean
}

type UnifiedCandidate<P extends PendingSentLike> =
  | (QueuedConsumedCarry & { _kind: 'carry'; _carry: QueuedConsumedCarry })
  | (P & { _kind: 'sent'; _sent: P })

function appendExpiredImageShadow(
  shadows: ImageConflictShadow[],
  c: QueuedConsumedCarry,
): void {
  if (picturesIn(c.text).length === 0) return
  if (shadows.some((s) => s.text === c.text && s.at === c.at && s.after === c.after)) return
  shadows.push({
    text: c.text,
    at: c.at,
    after: c.after,
    ...(c.afterTs !== undefined ? { afterTs: c.afterTs } : {}),
  })
}

/**
 * Single source of truth for commit-time and render-time reconciliation,
 * enforcing strong/weak evidence separation and unified `carry + sent`
 * 3-phase matching:
 * - Step 1: Drop already-expired carries (`leftQueueAtMs >= QUEUED_CARRY_LEFT_TTL_MS`)
 *   so expired items never resurrect or steal new sends, while recording
 *   expired image-bearing carries into `nextExpiredImageShadows` so late bare
 *   `[Image #N]` logs still detect conflicts.
 * - Step 2: Run ONE unified 3-phase `pairSent` pass on `entrySubs` against
 *   `[...liveCarry, ...mineForThis]` sorted in original send order (`id`, `at`),
 *   persisting sticky `ambiguousImageSubs` latches whenever a bare `[Image #N]`
 *   submission triggers a conflict until concrete `imagePaths` arrive.
 * - Step 3: Update remaining unconsumed carry TTLs (`leftQueueAtMs`) against
 *   `allQueueSubs` (respecting `agy` approval-blocked `holdExpiry`).
 * - Step 4: Match remaining unmatched `mineForThis` against visible queue rows
 *   (`allQueueSubs` when `queueShown`): exact timestamped queue rows are strong
 *   (appended to `nextCarry`), while untimed screen-scraped queue rows are
 *   strictly weak (NEVER delete `Sent`, NEVER clear `was`, NEVER record
 *   `arrived`, NEVER claim `used`).
 */
export function reconcileStrongSent<P extends PendingSentLike>(input: {
  mineForThis: P[]
  entrySubs: readonly Submission[]
  allQueueSubs: readonly Submission[]
  queueShown: boolean
  used: ReadonlySet<number>
  existingCarry: readonly QueuedConsumedCarry[]
  ambiguousImageSubs?: ReadonlyMap<number, number>
  expiredImageShadows?: readonly ImageConflictShadow[]
  nowMs: number
  agentKind?: string | null
  agentStatus?: string | null
  leftTtlMs?: number
  isSameMessage?: (s: Submission, p: P) => boolean
  resolveMerged?: (
    waiting: P[],
    paired: { p: P; s: Submission; mergedGroup?: P[] }[],
    alreadyGone: Set<number>,
  ) => { p: P; s: Submission }[]
}): ReconcileCommitResult<P> {
  const checkSame = input.isSameMessage ?? ((s: Submission, p: P) => sameMessage(s.text, p.text, s.imagePaths))
  const resolveMerged = input.resolveMerged ?? matchMergedSent
  const leftTtlMs = input.leftTtlMs ?? QUEUED_CARRY_LEFT_TTL_MS
  const holdExpiry = input.agentKind === 'agy' && input.agentStatus === 'blocked'

  const claimedUsedKeys = new Set<number>()
  const workingUsed = new Set<number>(input.used)
  const nextAmbiguousImageSubs = new Map<number, number>(input.ambiguousImageSubs ?? [])
  const nextExpiredImageShadows: ImageConflictShadow[] = [...(input.expiredImageShadows ?? [])]

  const recordAmbiguousSub = (subKey: number, imagePathCount: number) => {
    const prev = nextAmbiguousImageSubs.get(subKey)
    if (prev === undefined || imagePathCount > prev) {
      nextAmbiguousImageSubs.set(subKey, imagePathCount)
    }
  }

  // Step 1: Unconditionally drop already-expired carries; record image-bearing
  // carries into `nextExpiredImageShadows` so late bare `[Image #N]` logs
  // cannot falsely clear a different-image failed draft.
  const liveCarry: QueuedConsumedCarry[] = []
  for (const c of input.existingCarry) {
    if (c.leftQueueAtMs !== undefined && input.nowMs - c.leftQueueAtMs >= leftTtlMs) {
      appendExpiredImageShadow(nextExpiredImageShadows, c)
      continue
    }
    liveCarry.push(c)
  }

  const strongFound: PairMatch<P>[] = []
  const weakFound: PairMatch<P>[] = []
  const goneIds = new Set<number>()
  const arrivedIds = new Set<number>()
  const clearDraftIds = new Set<number>()
  let anyArrived = false

  const consumedCarryIds = new Set<number>()

  // Step 2: Single unified 3-phase pass for logged user turns (`entrySubs`)
  // across BOTH `liveCarry` and `mineForThis`, preserving original send order.
  if (input.entrySubs.length > 0 && (liveCarry.length > 0 || input.mineForThis.length > 0)) {
    const rawUnified: UnifiedCandidate<P>[] = [
      ...liveCarry.map((c) => ({ ...c, _kind: 'carry' as const, _carry: c })),
      ...input.mineForThis.map((p) => ({ ...p, _kind: 'sent' as const, _sent: p })),
    ]
    rawUnified.sort((a, b) => (a.id !== b.id ? a.id - b.id : a.at - b.at))
    const unified: UnifiedCandidate<P>[] = []
    const seenIds = new Set<number>()
    for (const item of rawUnified) {
      if (seenIds.has(item.id)) continue
      seenIds.add(item.id)
      unified.push(item)
    }

    const entryMatches = pairSent(unified, [...input.entrySubs], workingUsed, {
      ambiguousImageSubs: nextAmbiguousImageSubs,
      onAmbiguousImageSub: recordAmbiguousSub,
      expiredImageShadows: nextExpiredImageShadows,
    })
    for (const m of entryMatches) {
      if (m.strength !== 'strong') continue
      const members = m.mergedGroup && m.mergedGroup.length >= 2 ? m.mergedGroup : [m.p]
      const sentMembers: P[] = []
      const carryMembers: QueuedConsumedCarry[] = []
      for (const item of members) {
        if (item._kind === 'carry') carryMembers.push(item._carry)
        else sentMembers.push(item._sent)
      }
      if (carryMembers.length === 0 && sentMembers.length === 0) continue

      claimedUsedKeys.add(m.s.key)
      workingUsed.add(m.s.key)
      nextAmbiguousImageSubs.delete(m.s.key)
      for (const c of carryMembers) consumedCarryIds.add(c.id)

      if (sentMembers.length === 0) continue

      const headSent = sentMembers[0]
      const pairEntry: PairMatch<P> = {
        p: headSent,
        s: m.s,
        strength: 'strong',
        ...(sentMembers.length >= 2 ? { mergedGroup: sentMembers } : {}),
      }
      strongFound.push(pairEntry)

      const isMerged = members.length >= 2
      const resolvedSent =
        carryMembers.length === 0 && sentMembers.length >= 2
          ? resolveMerged(input.mineForThis, [pairEntry], goneIds).map((r) => r.p)
          : sentMembers
      for (const q of resolvedSent) {
        goneIds.add(q.id)
        if (
          isMerged ||
          checkSame(m.s, q) ||
          sameOrTruncatedMessage(m.s.text, q.text, m.s.imagePaths, m.s.truncated)
        ) {
          arrivedIds.add(q.id)
          anyArrived = true
          if (q.was !== undefined) {
            clearDraftIds.add(q.id)
          }
        }
      }
    }
  }

  // Step 3: Update remaining carry TTLs against `allQueueSubs`.
  const remainingQueue = [...input.allQueueSubs]
  const consumeStillInQueue = (c: QueuedConsumedCarry): boolean => {
    let idx = remainingQueue.findIndex((q) => q.key === c.queueKey)
    if (idx < 0) {
      idx = remainingQueue.findIndex(
        (q) => sameMessage(q.text, c.text) || matchesUntimedQueueText(q.text, c.text, q.imageCount),
      )
    }
    if (idx < 0) return false
    remainingQueue.splice(idx, 1)
    return true
  }

  let nextCarry: QueuedConsumedCarry[] = []
  for (const c of liveCarry) {
    if (consumedCarryIds.has(c.id)) continue
    if (consumeStillInQueue(c) || holdExpiry) {
      nextCarry.push(c.leftQueueAtMs !== undefined ? { ...c, leftQueueAtMs: undefined } : c)
      continue
    }
    const leftAt = c.leftQueueAtMs ?? input.nowMs
    if (input.nowMs - leftAt < leftTtlMs) {
      nextCarry.push(c.leftQueueAtMs === leftAt ? c : { ...c, leftQueueAtMs: leftAt })
    } else {
      appendExpiredImageShadow(nextExpiredImageShadows, c)
    }
  }

  // Step 4: Visible queue rows (`allQueueSubs`) against still-unmatched `mineForThis`.
  const remainingSent = input.mineForThis.filter((p) => !goneIds.has(p.id))
  if (input.queueShown && input.allQueueSubs.length > 0 && remainingSent.length > 0) {
    const queueMatches = pairSent(remainingSent, [...input.allQueueSubs], workingUsed, {
      ambiguousImageSubs: nextAmbiguousImageSubs,
      onAmbiguousImageSub: recordAmbiguousSub,
      expiredImageShadows: nextExpiredImageShadows,
    })
    for (const m of queueMatches) {
      if (m.strength === 'weak') {
        weakFound.push(m)
        continue
      }
      strongFound.push(m)
      claimedUsedKeys.add(m.s.key)
      workingUsed.add(m.s.key)
      nextAmbiguousImageSubs.delete(m.s.key)
      goneIds.add(m.p.id)
      nextCarry = appendQueuedCarry(nextCarry, {
        id: m.p.id,
        text: m.p.text,
        after: m.p.after,
        afterTs: m.p.afterTs,
        at: m.p.at,
        queueKey: m.s.key,
      })
      if (
        checkSame(m.s, m.p) ||
        sameOrTruncatedMessage(m.s.text, m.p.text, m.s.imagePaths, m.s.truncated)
      ) {
        arrivedIds.add(m.p.id)
        anyArrived = true
        if (m.p.was !== undefined) {
          clearDraftIds.add(m.p.id)
        }
      }
    }
  }

  if (nextAmbiguousImageSubs.size > AMBIGUOUS_IMAGE_SUBS_MAX) {
    const excess = nextAmbiguousImageSubs.size - AMBIGUOUS_IMAGE_SUBS_MAX
    let dropped = 0
    for (const k of nextAmbiguousImageSubs.keys()) {
      nextAmbiguousImageSubs.delete(k)
      if (++dropped >= excess) break
    }
  }

  return {
    strongFound,
    weakFound,
    goneIds,
    arrivedIds,
    clearDraftIds,
    claimedUsedKeys,
    nextCarry: nextCarry.slice(-QUEUED_CARRY_MAX),
    nextAmbiguousImageSubs,
    nextExpiredImageShadows: nextExpiredImageShadows.slice(-EXPIRED_IMAGE_SHADOW_MAX),
    anyArrived,
  }
}

// ---------------------------------------------------------------------------
// Step 1: Protected pending cap, P0-1 sent-missing safety, P1-1 idle timer
// ---------------------------------------------------------------------------

export const PENDING_NORMAL_MAX = 64
export const PENDING_PROTECTED_MAX = 64

/**
 * Removes a pending item only when it is NOT currently in flight (`sending`),
 * ensuring an in-flight request that later resolves to `409 corrald_unknown_result`
 * can still attach its warning to the pending item.
 */
export function dismissPendingSent<P extends { id: number; state: string }>(
  list: readonly P[],
  id: number,
): P[] {
  return list.filter((p) => p.id !== id || p.state === 'sending')
}

/**
 * Appends a pending sent item while protecting unresolved anomaly items
 * (`unknownResult` or `state === 'stuck'`) from being silently evicted by
 * the 5-item cap for normal `sending`/`waiting` items. Chronological order is
 * preserved.
 */
export function appendPendingSent<P extends { state: string; unknownResult?: boolean }>(
  list: readonly P[],
  item: P,
  maxNormal = PENDING_NORMAL_MAX,
  maxProtected = PENDING_PROTECTED_MAX,
): P[] {
  const combined = [...list, item]
  const isProtected = (p: P) => Boolean(p.unknownResult || p.state === 'stuck')
  let normCount = 0
  let protCount = 0
  const keep = new Array<boolean>(combined.length).fill(false)
  for (let i = combined.length - 1; i >= 0; i--) {
    if (isProtected(combined[i])) {
      if (protCount < maxProtected) {
        keep[i] = true
        protCount++
      }
    } else {
      if (normCount < maxNormal) {
        keep[i] = true
        normCount++
      }
    }
  }
  return combined.filter((_, i) => keep[i])
}

export interface SentMissingResultLike {
  waiting: boolean
  known: boolean
  view?: string
  went?: { agent: string; type?: string; description?: string } | null
}

/**
 * Applies a `POST /conversation/sent-missing` response to a waiting `Sent`
 * record. Enforces P0-1 strictly: `r.known && !r.waiting` ONLY records
 * `notInInput: true` and clears `look`, NEVER deletes the item, NEVER clears
 * `was`, and NEVER overwrites `unknownResult`.
 */
export function applySentMissingResult<
  P extends {
    state: 'sending' | 'waiting' | 'stuck'
    queued?: boolean
    unqueued?: boolean
    unknownResult?: boolean
    notInInput?: boolean
    look?: { went: { agent: string; type?: string; description?: string } } | 'looking'
  },
>(q: P, r: SentMissingResultLike): P {
  if (r.went) {
    return { ...q, look: { went: r.went } }
  }
  if (r.known && r.waiting && (!r.view || r.view === 'main')) {
    return {
      ...q,
      look: undefined,
      notInInput: false,
      state: 'stuck',
      queued: false,
      ...(q.queued ? { unqueued: true } : {}),
    }
  }
  if (r.known && !r.waiting) {
    return { ...q, look: undefined, notInInput: true }
  }
  return { ...q, look: undefined }
}

export interface PendingTimerItem {
  id: number
  bind: string
  text: string
  at: number
  state: 'sending' | 'waiting' | 'stuck'
  unknownResult?: boolean
  looked?: boolean
  quiet?: boolean
  idleSinceMs?: number
  look?: { went: { agent: string; type?: string; description?: string } } | 'looking'
}

/**
 * Keeps each waiting item's `idleSinceMs` anchor synchronized with the agent's
 * busy state:
 * - While `isBusyNow` (`working || agent?.status === 'working'`) or suppressed
 *   by a visible untimed queue (`weakHiddenIds`), clears `idleSinceMs` so the
 *   30s sync-delay timer is paused.
 * - When transitioning to non-working (`!isBusyNow`), stamps `idleSinceMs` to
 *   `nowMs` if unset (preserving `p.at` when the message was sent while already
 *   idle).
 */
export function syncPendingIdleAnchors<P extends PendingTimerItem>(
  sent: readonly P[],
  opts: {
    ofThis: (bind: string) => boolean
    isBusyNow: boolean
    nowMs: number
    weakHiddenIds?: ReadonlySet<number>
  },
): P[] | null {
  let changed = false
  const next = sent.map((p) => {
    if (p.state !== 'waiting' || p.unknownResult || !opts.ofThis(p.bind) || isCommand(p.text)) {
      return p
    }
    const paused = opts.isBusyNow || Boolean(opts.weakHiddenIds?.has(p.id))
    if (paused) {
      if (p.idleSinceMs !== undefined || (opts.isBusyNow && p.quiet)) {
        changed = true
        return { ...p, idleSinceMs: undefined, ...(opts.isBusyNow && p.quiet ? { quiet: false } : {}) }
      }
      return p
    }
    if (!p.quiet && p.idleSinceMs === undefined) {
      changed = true
      return { ...p, idleSinceMs: opts.nowMs }
    }
    return p
  })
  return changed ? next : null
}

/**
 * Computes upcoming timer deadlines for waiting pending items. While
 * `isBusyNow` is true, `quietAfterMs` (30s) is paused and NOT scheduled,
 * preventing both false-positive sync warnings during long turns and expired
 * timer spin loops.
 */
export function computePendingTimerDues<P extends PendingTimerItem>(
  open: readonly P[],
  opts: {
    panelOpen: boolean
    isBusyNow: boolean
    weakHiddenIds?: ReadonlySet<number>
    commandNoteMs: number
    lookAfterMs: number
    quietAfterMs: number
  },
): number[] {
  const dues: number[] = []
  for (const p of open) {
    if (p.state !== 'waiting' || p.unknownResult) continue
    if (opts.weakHiddenIds?.has(p.id)) continue
    if (isCommand(p.text)) {
      if (!opts.panelOpen) dues.push(p.at + opts.commandNoteMs)
      continue
    }
    if (!p.looked) dues.push(p.at + opts.lookAfterMs)
    if (!p.quiet && !opts.isBusyNow) {
      const idleBase = p.idleSinceMs ?? p.at
      dues.push(idleBase + opts.quietAfterMs)
    }
  }
  return dues
}

/**
 * Advances pending timer states at `nowMs` for items belonging to the active
 * conversation. Returns `null` when nothing changed so callers avoid redundant
 * React state updates.
 */
export function advancePendingTimers<P extends PendingTimerItem>(
  sent: readonly P[],
  opts: {
    ofThis: (bind: string) => boolean
    panelOpenNow: boolean
    isBusyNow: boolean
    nowMs: number
    weakHiddenIds?: ReadonlySet<number>
    commandNoteMs: number
    lookAfterMs: number
    lookWithinMs: number
    quietAfterMs: number
  },
): P[] | null {
  const next = sent.flatMap((p) => {
    if (p.state !== 'waiting' || p.unknownResult || !opts.ofThis(p.bind)) return [p]
    if (opts.weakHiddenIds?.has(p.id)) return [p]
    if (isCommand(p.text)) {
      return opts.nowMs - p.at >= opts.commandNoteMs && !opts.panelOpenNow ? [] : [p]
    }
    let q = p
    if (!q.looked && opts.nowMs - q.at >= opts.lookAfterMs) {
      q = {
        ...q,
        looked: true,
        ...(opts.nowMs - q.at < opts.lookWithinMs ? { look: 'looking' as const } : {}),
      }
    }
    if (!q.quiet && !opts.isBusyNow) {
      const idleBase = q.idleSinceMs ?? q.at
      if (opts.nowMs - idleBase >= opts.quietAfterMs) {
        q = { ...q, quiet: true }
      }
    }
    return [q]
  })
  const unchanged = next.length === sent.length && next.every((p, i) => p === sent[i])
  return unchanged ? null : next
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
