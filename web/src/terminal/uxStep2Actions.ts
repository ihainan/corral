import type { ConvoBind } from './conversation'
import { CONVO_NO_SESSION } from './conversationSend'

export type WithdrawDraftResult = 'ok' | 'modified' | 'gone' | 'failed'

// Mirrors internal/web/convo_sent.go sentMark = 6 (minimum non-whitespace runes
// required by Claude Code and Codex sent_enter whole-text verification).
export const SENT_ENTER_MIN_RUNES = 6

export function isNoSessionId(session?: string | null): boolean {
  return !session || session === CONVO_NO_SESSION || session === 'NO_SESSION'
}

export interface HydrateInitialSessionInput {
  active: boolean
  switching?: boolean
  rowSession?: string | null
  rowPane?: string | null
  rowPid?: number | null
  rowStart?: number | null
  curPane?: string | null
  bind?: Pick<ConvoBind, 'pane' | 'pid' | 'start' | 'session'> | null
}

/**
 * UX-2 preemptive hydration check: returns true when the sidebar/snapshot row
 * already reports a real session ID while the open conversation bind is still
 * empty or NO_SESSION for the same pane (and matching pid/start when both
 * sides carry them), so the page can silently trigger a debounced refresh
 * before the user hits Send.
 */
export function shouldHydrateInitialSessionBind(input: HydrateInitialSessionInput): boolean {
  if (!input.active || input.switching) return false
  if (isNoSessionId(input.rowSession)) return false
  if (!isNoSessionId(input.bind?.session)) return false
  if (input.curPane && input.rowPane && input.rowPane !== input.curPane) return false
  if (input.bind?.pane && input.rowPane && input.bind.pane !== input.rowPane) return false
  if (input.bind?.pane && input.curPane && input.bind.pane !== input.curPane) return false
  if (input.rowPid && input.bind?.pid && input.rowPid !== input.bind.pid) return false
  if (input.rowStart && input.bind?.start && input.rowStart !== input.bind.start) return false
  return true
}

export interface AutoContinueInitialSessionInput {
  code?: string
  extraReason?: unknown
  extraVerifiedSession?: unknown
  isBroadcast: boolean
  isSlashCommand: boolean
  isImmediate: boolean
  alreadyAutoContinued: boolean
  origBind?: Pick<ConvoBind, 'pane' | 'pid' | 'start' | 'session'> | null
}

/**
 * UX-2 controlled single auto-continue gate: only allows one automatic resend
 * when the backend explicitly proved `409 agent_changed` was caused by the
 * same process initializing its first 0-turn session (`initial_session_created`)
 * AND returned the exact `verified_session` ID, and the send is a regular
 * single-target chat message (not broadcast, not slash command, not immediate,
 * not already retried).
 */
export function canAutoContinueInitialSession(input: AutoContinueInitialSessionInput): boolean {
  if (input.code !== 'agent_changed' || input.extraReason !== 'initial_session_created') return false
  if (typeof input.extraVerifiedSession !== 'string' || isNoSessionId(input.extraVerifiedSession)) return false
  if (input.isBroadcast || input.isSlashCommand || input.isImmediate || input.alreadyAutoContinued) return false
  const b = input.origBind
  if (!b || !b.pane || !(b.pid > 0) || !(b.start > 0)) return false
  return isNoSessionId(b.session)
}

export interface ValidateInitialSessionRebindInput {
  alive: boolean
  accountMatched: boolean
  origSessionId: string
  curSessionId: string
  origHostId: number
  curHostId: number
  origTerminalId?: string
  curTerminalId?: string
  expectedVerifiedSession: string
  origBind: Pick<ConvoBind, 'pane' | 'pid' | 'start' | 'session'>
  nextBind?: Pick<ConvoBind, 'pane' | 'pid' | 'start' | 'session'> | null
  entries?: ReadonlyArray<{ role?: string }>
  queued?: ReadonlyArray<unknown>
}

/**
 * Verifies after `convo.refresh()` that the view is still mounted on the exact
 * same account, session, host, terminal, pane, and OS process `(pid, start)`,
 * that `bind.session` matches the exact backend-verified `verified_session`,
 * and that the refreshed conversation has 0 user/assistant/summary entries and
 * 0 queued messages.
 */
export function validateInitialSessionRebind(input: ValidateInitialSessionRebindInput): boolean {
  if (!input.alive || !input.accountMatched) return false
  if (!input.origSessionId || input.curSessionId !== input.origSessionId) return false
  if (input.curHostId !== input.origHostId) return false
  if (input.origTerminalId && input.curTerminalId !== input.origTerminalId) return false
  if (isNoSessionId(input.expectedVerifiedSession)) return false
  const orig = input.origBind
  const next = input.nextBind
  if (!next || !orig.pane || !(orig.pid > 0) || !(orig.start > 0)) return false
  if (next.pane !== orig.pane || next.pid !== orig.pid || next.start !== orig.start) return false
  if (next.session !== input.expectedVerifiedSession) return false
  if (input.queued && input.queued.length > 0) return false
  if (input.entries) {
    for (const e of input.entries) {
      if (e.role === 'user' || e.role === 'assistant' || e.role === 'summary') return false
    }
  }
  return true
}

/**
 * UX-5: `typed_not_sent` and `enter_not_taken` prove the text is already
 * sitting unsent in the terminal input box, so the pending bubble transitions
 * straight to `stuck` with in-page Submit / Withdraw actions instead of
 * duplicating the draft back into the composer box.
 */
export function isStuckSendErrorCode(code?: string): boolean {
  return code === 'typed_not_sent' || code === 'enter_not_taken'
}

/**
 * P2-2: Reports whether backend `/conversation/sent-enter` can verify and
 * submit this stuck draft: excludes opencode/pi, requires >= 6 non-whitespace
 * runes for Claude/Codex/Devin (matching backend `sentMark`), and single-line
 * non-empty text without trailing spaces for Antigravity.
 */
export function canSubmitStuckDraft(agent?: string, text?: string): boolean {
  const kind = agent ?? 'claude'
  const raw = text ?? ''
  if (kind === 'claude' || kind === 'codex' || kind === 'devin') {
    const compact = raw.replace(/\s+/gu, '')
    return [...compact].length >= SENT_ENTER_MIN_RUNES
  }
  if (kind === 'agy') {
    const norm = raw.replace(/\r\n?/g, '\n').replace(/\n+$/g, '')
    if (!norm || norm.includes('\n')) return false
    return norm === norm.replace(/[ \t]+$/g, '')
  }
  return false
}

/**
 * UX-5: Withdraw-to-input-box requires backend `expected_text` verification
 * and safe atomic clear, supported for Claude Code, Codex, and Antigravity
 * single stuck drafts (never for multi-message merged `unqueued` batches).
 */
export function canWithdrawStuckDraft(
  agent?: string,
  pending?: { unqueued?: boolean } | null,
  unqueuedCount?: number,
): boolean {
  const kind = agent ?? 'claude'
  if (kind !== 'claude' && kind !== 'codex' && kind !== 'agy') return false
  if (pending?.unqueued && (unqueuedCount ?? 0) > 1) return false
  return true
}

export function classifyWithdrawDraftErrorCode(code?: string): Exclude<WithdrawDraftResult, 'ok'> {
  if (code === 'draft_modified' || code === 'screen_changed') return 'modified'
  if (code === 'draft_gone') return 'gone'
  return 'failed'
}
