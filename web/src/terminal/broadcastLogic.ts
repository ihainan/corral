// Pure eligibility evaluation and delivery summary helpers for multi-agent
// broadcast (tested in web/scripts/test-review-broadcast.mjs).

export type BroadcastIneligibleReason =
  | 'reconnecting'
  | 'offline'
  | 'read_only'
  | 'waiting_card'
  | 'dialog_open'
  | 'no_input'
  | 'terminal_draft'
  | 'no_agent'
  | 'unsupported'
  | 'sending'

export type BroadcastDeliveryStatus = 'pending' | 'sending' | 'sent' | 'queued' | 'skipped' | 'uncertain' | 'rejected'

export interface BroadcastTargetIdentity {
  pane?: string
  terminalId?: string
  pid?: number
  start?: number
  session?: string
  agent?: string
}

export interface BroadcastBindLike {
  pane: string
  terminal_id?: string
  pid: number
  start: number
  session: string
  agent?: string
}

export interface BroadcastTargetInput {
  sessionState?: string
  persistence?: string
  lost?: boolean
  reconnecting?: boolean
  program?: string
  status?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  liveStatus?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  hasRow?: boolean
  hasBind?: boolean
  convoAvailable?: boolean
  convoReason?: string
  agentStatus?: 'busy' | 'idle' | 'waiting'
  waitingFor?: string
  asking?: boolean
  hasHeldPerm?: boolean
  blockerReason?: string | null
  sending?: boolean
}

export type BroadcastEligibility =
  | { eligible: true; busy: boolean }
  | { eligible: false; reason: BroadcastIneligibleReason }

export interface BroadcastTargetResult {
  key: string
  title: string
  where?: string
  program?: string
  mux?: 'herdr' | 'tmux' | 'acp'
  status: BroadcastDeliveryStatus
  reason?: string
}

export interface BroadcastSummary {
  total: number
  sent: number
  queued: number
  skipped: number
  uncertain: number
  rejected: number
  pending: number
  done: number
  allSucceeded: boolean
  hasRejected: boolean
  hasUncertain: boolean
}

const ANSWERABLE_WAIT = new Set(['permission prompt', 'input needed', 'sandbox request', 'worker request'])
const NO_INPUT_BLOCKERS = new Set(['no_input', 'subagent_view', 'subagent_detail', 'transcript_view', 'other_view', 'no_screen', 'cannot_verify'])
const DIALOG_BLOCKERS = new Set(['dialog_open', 'picker', 'opencode_picker_open', 'proactive_feedback'])
const DRAFT_BLOCKERS = new Set(['draft', 'box_draft'])

export function isAnswerableWaitingFor(waitingFor?: string): boolean {
  return !!waitingFor && ANSWERABLE_WAIT.has(waitingFor)
}

export function evaluateBroadcastTarget(input: BroadcastTargetInput): BroadcastEligibility {
  if (input.reconnecting || input.sessionState === 'reconnecting') {
    return { eligible: false, reason: 'reconnecting' }
  }
  if (input.lost || (input.sessionState && input.sessionState !== 'running')) {
    return { eligible: false, reason: 'offline' }
  }
  if (input.persistence && input.persistence !== 'herdr' && input.persistence !== 'tmux') {
    return { eligible: false, reason: 'unsupported' }
  }
  if (input.program === 'pi') {
    return { eligible: false, reason: 'read_only' }
  }
  if (
    input.hasHeldPerm ||
    input.asking ||
    input.liveStatus === 'blocked' ||
    input.status === 'blocked' ||
    (input.agentStatus === 'waiting' && isAnswerableWaitingFor(input.waitingFor)) ||
    input.blockerReason === 'agent_waiting'
  ) {
    return { eligible: false, reason: 'waiting_card' }
  }
  if (
    (input.agentStatus === 'waiting' && !isAnswerableWaitingFor(input.waitingFor)) ||
    (input.blockerReason && DIALOG_BLOCKERS.has(input.blockerReason))
  ) {
    return { eligible: false, reason: 'dialog_open' }
  }
  if (input.blockerReason && DRAFT_BLOCKERS.has(input.blockerReason)) {
    return { eligible: false, reason: 'terminal_draft' }
  }
  if (input.blockerReason && NO_INPUT_BLOCKERS.has(input.blockerReason)) {
    return { eligible: false, reason: 'no_input' }
  }
  if (input.convoAvailable === false && !input.hasBind) {
    return { eligible: false, reason: input.convoReason === 'no_agent' ? 'no_agent' : 'no_input' }
  }
  if (!input.hasRow && !input.hasBind) {
    return { eligible: false, reason: 'no_agent' }
  }
  if (input.sending) {
    return { eligible: false, reason: 'sending' }
  }
  const effectiveStatus = input.liveStatus ?? input.status
  const busy = effectiveStatus === 'working' || input.agentStatus === 'busy'
  return { eligible: true, busy }
}

export function broadcastIneligibleI18nKey(reason: BroadcastIneligibleReason): string {
  switch (reason) {
    case 'reconnecting':
      return 'broadcast.reason.reconnecting'
    case 'offline':
      return 'broadcast.reason.offline'
    case 'read_only':
      return 'broadcast.reason.readOnly'
    case 'waiting_card':
      return 'broadcast.reason.waitingCard'
    case 'dialog_open':
      return 'broadcast.reason.dialogOpen'
    case 'no_input':
      return 'broadcast.reason.noInput'
    case 'terminal_draft':
      return 'broadcast.reason.terminalDraft'
    case 'no_agent':
      return 'broadcast.reason.noAgent'
    case 'unsupported':
      return 'broadcast.reason.unsupported'
    case 'sending':
      return 'broadcast.reason.sending'
  }
}

export function filterEligibleSelectedKeys(
  selected: ReadonlySet<string>,
  targets: readonly { key: string; eligible: boolean }[],
): Set<string> {
  const eligibleKeys = new Set(targets.filter((t) => t.eligible).map((t) => t.key))
  const next = new Set<string>()
  for (const key of selected) {
    if (eligibleKeys.has(key)) next.add(key)
  }
  return next
}

export function broadcastIdentityFromBind(
  bind?: Partial<BroadcastBindLike> | null,
  fallback?: BroadcastTargetIdentity,
): BroadcastTargetIdentity | undefined {
  const pane = bind?.pane || fallback?.pane
  const terminalId = bind?.terminal_id || fallback?.terminalId
  const pid = typeof bind?.pid === 'number' && bind.pid > 0 ? bind.pid : fallback?.pid
  const start = typeof bind?.start === 'number' && bind.start > 0 ? bind.start : fallback?.start
  const session = bind?.session || fallback?.session
  const agent = bind?.agent || fallback?.agent
  if (!pane && !terminalId && !pid && !start && !session && !agent) return undefined
  return { pane, terminalId, pid, start, session, agent }
}

export function broadcastIdentityHasProcess(id?: BroadcastTargetIdentity | null): boolean {
  return Boolean(
    id &&
      typeof id.pid === 'number' &&
      id.pid > 0 &&
      typeof id.start === 'number' &&
      id.start > 0 &&
      typeof id.session === 'string' &&
      id.session.length > 0,
  )
}

export function broadcastIdentityMatches(
  pinned: BroadcastTargetIdentity | undefined,
  current: BroadcastTargetIdentity | undefined,
): boolean {
  if (!pinned) return true
  if (!current) return false
  if (pinned.pane && current.pane && pinned.pane !== current.pane) return false
  if (pinned.terminalId && current.terminalId && pinned.terminalId !== current.terminalId) return false
  if (pinned.agent && current.agent && pinned.agent !== current.agent) return false
  if (typeof pinned.pid === 'number' && pinned.pid > 0 && current.pid !== pinned.pid) return false
  if (typeof pinned.start === 'number' && pinned.start > 0 && current.start !== pinned.start) return false
  if (pinned.session && current.session !== pinned.session) return false
  return true
}

export function pinBroadcastBind<T extends BroadcastBindLike>(
  pinned: BroadcastTargetIdentity | undefined,
  live: T | null | undefined,
  extraCurrent?: { terminalId?: string },
): T | null {
  if (!live) return null
  const current = broadcastIdentityFromBind(live, { terminalId: extraCurrent?.terminalId })
  if (!broadcastIdentityMatches(pinned, current)) return null
  if (!pinned) return live
  return {
    ...live,
    pane: pinned.pane || live.pane,
    pid: typeof pinned.pid === 'number' && pinned.pid > 0 ? pinned.pid : live.pid,
    start: typeof pinned.start === 'number' && pinned.start > 0 ? pinned.start : live.start,
    session: pinned.session || live.session,
    ...(pinned.agent ? { agent: pinned.agent } : {}),
  }
}

export function summarizeBroadcastResults(results: readonly BroadcastTargetResult[]): BroadcastSummary {
  let sent = 0
  let queued = 0
  let skipped = 0
  let uncertain = 0
  let rejected = 0
  let pending = 0
  for (const r of results) {
    if (r.status === 'sent') sent++
    else if (r.status === 'queued') queued++
    else if (r.status === 'skipped') skipped++
    else if (r.status === 'uncertain') uncertain++
    else if (r.status === 'rejected') rejected++
    else pending++
  }
  const total = results.length
  const done = sent + queued + skipped + uncertain + rejected
  return {
    total,
    sent,
    queued,
    skipped,
    uncertain,
    rejected,
    pending,
    done,
    allSucceeded: total > 0 && pending === 0 && rejected === 0 && skipped === 0 && uncertain === 0,
    hasRejected: rejected > 0,
    hasUncertain: uncertain > 0,
  }
}

export function failedBroadcastKeys(results: readonly BroadcastTargetResult[]): string[] {
  return results.filter((r) => r.status === 'rejected').map((r) => r.key)
}
