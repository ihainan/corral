import type { ComposerBlockState } from './composerBlockState'

export interface SendErrorSnapshot {
  bind: string
  endSeq: number
  entryCount: number
  blockerBacked?: boolean
  code?: string
  stage?: string
}

export interface ModelSwitchErrorSnapshot {
  bind: string
  model: string
  effort: string
  endSeq?: number
  entryCount?: number
  blockerBacked?: boolean
}

export interface PostAnswerGraceSnapshot {
  bind: string
  atMs: number
  endSeq: number
  waitSince?: number
  waitingCallId?: string
}

export const POST_ANSWER_GRACE_MS = 10_000

/**
 * #1.1: When a fresh `no_log` conversation has at least one optimistic pending
 * user message (and is neither exited nor read-only), collapse the empty-state
 * card + terminal shortcut immediately and render the normal message stream.
 */
export function shouldRenderPendingStreamForConvoNone(input: {
  exited?: boolean
  reason?: string
  isReadOnly?: boolean
  pendingCount: number
}): boolean {
  return !input.exited && input.reason === 'no_log' && !input.isReadOnly && input.pendingCount > 0
}

/**
 * #1.2: Keep the main canvas aligned with the disabled composer during startup
 * and NO_SESSION catch-up so the canvas never tells the user to "type your first
 * message below" while the composer is locked in starting/catching-up state.
 */
export function shouldShowStartingCanvas(input: {
  starting: boolean
  hasRow: boolean
  hasBind: boolean
  composerBlock: Pick<ComposerBlockState, 'disabled' | 'reasonCode'>
  entryCount: number
  pendingCount: number
  pendingAutoSendActive?: boolean
}): boolean {
  if (input.starting && !input.hasRow && !input.hasBind) return true
  if (input.pendingAutoSendActive && input.entryCount === 0 && input.pendingCount === 0) return true
  if (
    input.composerBlock.disabled &&
    (input.composerBlock.reasonCode === 'starting' || input.composerBlock.reasonCode === 'session_catching_up') &&
    input.entryCount === 0 &&
    input.pendingCount === 0
  ) {
    return true
  }
  return false
}

/**
 * #1.3: Show the top-bar full-terminal button whenever the inline Chat/Terminal
 * segmented toggle is hidden (narrow viewport, non-herdr, or desktop split view).
 */
export function shouldShowToolbarTerminalButton(input: {
  canTermView: boolean
  splitShown: boolean
  hasOnFull: boolean
}): boolean {
  return (!input.canTermView || input.splitShown) && input.hasOnFull
}

/**
 * Returns true for pre-submit typed send errors whose draft can be recovered
 * directly by the inline SentNote recovery card ("Submit now" / "Withdraw").
 * Post-submit `typed_check_failed` (`stage === 'after_enter'`) is excluded
 * because the message may already have been submitted.
 */
export function isPreSubmitTypedSendError(code?: string, stage?: string): boolean {
  if (code === 'typed_not_sent' || code === 'enter_not_taken') return true
  if (code === 'typed_check_failed' && stage !== 'after_enter') return true
  return false
}

/**
 * Returns true when at least one pending bubble for the active binding is
 * actively rendering the inline unsent-draft recovery card (SentNote stuck /
 * confirmed in-input state, excluding unknownResult and subagent-routed went).
 */
export function hasActiveInlineRecoveryCard(
  pending: readonly { state: string; unknownResult?: boolean; look?: unknown }[],
): boolean {
  return pending.some((p) => {
    if (p.unknownResult) return false
    const lookObj = p.look && typeof p.look === 'object' ? (p.look as { went?: unknown; inInput?: boolean }) : null
    if (lookObj?.went) return false
    return p.state === 'stuck' || Boolean(lookObj?.inInput)
  })
}

/**
 * #2.1: Automatically clear a sticky send error once the conversation changes
 * binding, advances past the snapshot captured when the error happened, clears
 * its backing terminal blocker, or hands off a pre-submit typed error to an
 * active inline recovery card.
 */
export function shouldClearSendError(
  err: SendErrorSnapshot | null | undefined,
  current: {
    bindKey: string
    endSeq: number
    entryCount: number
    hasActiveBlocker?: boolean
    sawBlockerClear?: boolean
    hasInlineRecoveryCard?: boolean
  },
): boolean {
  if (!err) return false
  if (err.bind !== current.bindKey) return true
  if (current.endSeq > err.endSeq || current.entryCount > err.entryCount) return true
  if (err.blockerBacked && current.hasActiveBlocker === false && current.sawBlockerClear === true) return true
  if (current.hasInlineRecoveryCard && isPreSubmitTypedSendError(err.code, err.stage)) return true
  return false
}

/**
 * #2.2: Automatically clear a sticky model/effort switch error once the
 * conversation changes binding, advances past the error turn, clears its
 * backing terminal blocker, or reports a different non-empty model or effort.
 */
export function shouldClearModelSwitchError(
  err: ModelSwitchErrorSnapshot | null | undefined,
  current: {
    bindKey: string
    model?: string
    effort?: string
    endSeq?: number
    entryCount?: number
    hasActiveBlocker?: boolean
    sawBlockerClear?: boolean
  },
): boolean {
  if (!err) return false
  if (err.bind !== current.bindKey) return true
  const curModel = current.model ?? ''
  const curEffort = current.effort ?? ''
  if (curModel && curModel !== err.model) return true
  if (curEffort && curEffort !== err.effort) return true
  if (err.endSeq !== undefined && current.endSeq !== undefined && current.endSeq > err.endSeq) return true
  if (err.entryCount !== undefined && current.entryCount !== undefined && current.entryCount > err.entryCount) return true
  if (err.blockerBacked && current.hasActiveBlocker === false && current.sawBlockerClear === true) return true
  return false
}

/**
 * #3: Extend PaneTerminal settle scheduling to cover single-key approval and
 * confirmation inputs commonly used inside agent menus (`1`-`9`, `y`/`Y`,
 * `n`/`N`, space) alongside Enter/Esc/Ctrl+C/Backspace/Ctrl+X Ctrl+S.
 */
export function shouldScheduleTerminalSettle(input: string): boolean {
  if (!input) return false
  if (
    input.includes('\r') ||
    input.includes('\x1b') ||
    input.includes('\x03') ||
    input.includes('\x7f') ||
    input.includes('\x18\x13')
  ) {
    return true
  }
  return input.length === 1 && /^[1-9yYnN ]$/.test(input)
}

/**
 * #3: Detect returning from built-in Terminal view back to Chat view on the
 * same active conversation (ignoring agent switches where `convo.of` changes).
 */
export function shouldTriggerReturnFromTerminal(input: {
  prevShown: boolean
  nextShown: boolean
  prevOf?: string | null
  nextOf?: string | null
  active: boolean
}): boolean {
  return input.prevShown && !input.nextShown && !!input.prevOf && input.prevOf === input.nextOf && input.active
}

/**
 * #4: Short post-answer grace window for InlineReply so polling `/screen` after
 * answering the current prompt does not bounce back to a raw terminal fallback
 * panel before herdr/conversation polling settles. Immediately ends when a new
 * waiting entry/call/waitSince appears, when switching bindings, or after 10s.
 */
export function isPostAnswerGraceActive(
  grace: PostAnswerGraceSnapshot | null | undefined,
  current: {
    bindKey: string
    nowMs: number
    waitingEntrySeq: number
    waitingCallId?: string
    waitSince?: number
  },
  graceMs = POST_ANSWER_GRACE_MS,
): boolean {
  if (!grace || !grace.bind || grace.bind !== current.bindKey) return false
  if (current.nowMs - grace.atMs >= graceMs) return false
  if (current.waitSince !== undefined && current.waitSince !== grace.waitSince) return false
  if (current.waitingEntrySeq > grace.endSeq) return false
  const nextCallId = current.waitingCallId ?? ''
  if (nextCallId && nextCallId !== (grace.waitingCallId ?? '')) return false
  return true
}

/**
 * #5.1: Suppress end-of-turn suggestion restoration while a send is in flight
 * or any optimistic pending user message is waiting to land in the log.
 */
export function shouldBuildSuggestionAskKey(input: {
  bound: boolean
  notClaude: boolean
  active: boolean
  agentStatus?: string
  otherAgent?: string
  sending: boolean
  pendingCount: number
}): boolean {
  return (
    input.bound &&
    !input.notClaude &&
    input.active &&
    (input.agentStatus === 'idle' || input.agentStatus === 'done') &&
    !input.otherAgent &&
    !input.sending &&
    input.pendingCount === 0
  )
}

/**
 * #5.2: Hide/clear stale end-of-turn Claude CardNotice as soon as the user
 * submits a new message or the agent starts working.
 */
export function shouldHideClaudeCard(input: {
  sending: boolean
  pendingCount: number
  agentStatus?: string
}): boolean {
  return input.sending || input.pendingCount > 0 || input.agentStatus === 'working'
}

/**
 * #6.4: Optimistically remove a closed session from Hosts page state before the
 * background reload finishes.
 */
export function removeSessionById<T extends { id: string }>(sessions: T[] | null, targetId: string): T[] | null {
  if (!sessions) return sessions
  return sessions.filter((s) => s.id !== targetId)
}
