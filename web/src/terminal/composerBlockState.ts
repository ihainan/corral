import type { I18nKey } from '../i18n'
import { CONVO_NO_SESSION } from './conversationSend'
import { composerUnboundCopyKey, type ConvoNoneAgent } from './convoLocateState'

export type ComposerBlockTone = 'progress' | 'waiting' | 'ended' | 'error'

export const BEGUN_REFRESH_MAX_MS = 8000

export interface BegunRefreshState {
  bind: string
  /**
   * Timestamp (ms) when the visible BEGUN_REFRESH_MAX_MS fallback countdown
   * started, or null while deferred in a hidden tab (countdown begins once the
   * tab becomes visible and the refresh actually runs).
   */
  since: number | null
  id?: number
}

/**
 * Reports whether a post-agent_changed NO_SESSION refresh lock is still active.
 * Unlocks automatically when the refresh settles (state cleared), when the pane
 * changes or binds a real session / becomes ready, or once BEGUN_REFRESH_MAX_MS
 * elapses while visible so a transient agent_changed can never permanently lock
 * the composer.
 */
export function isBegunRefreshActive(
  state: BegunRefreshState | null | undefined,
  bindKey: string,
  convoStatus: string,
  bindSession: string | undefined,
  nowMs: number,
  maxMs = BEGUN_REFRESH_MAX_MS,
): boolean {
  if (!state || !state.bind || state.bind !== bindKey) return false
  if (convoStatus === 'ready') return false
  if (bindSession && bindSession !== CONVO_NO_SESSION) return false
  if (state.since !== null && nowMs - state.since >= maxMs) return false
  return true
}

export type ComposerBlockReasonCode =
  | 'reconnecting'
  | 'other_agent'
  | 'exited'
  | 'lost'
  | 'answered_waiting'
  | 'blocked_card'
  | 'blocked_terminal'
  | 'session_catching_up'
  | 'starting'
  | 'unbound'
  | 'dialog_open'
  | 'blocker'

export interface ComposerBlockInput {
  hostReconnecting: boolean
  otherAgent?: string
  exited?: boolean
  lost?: boolean
  starting?: boolean
  bound: boolean
  convoStatus: string
  convoReason?: string
  bindSession?: string
  rowSession?: string
  begunRefreshing?: boolean
  agent?: Pick<ConvoNoneAgent, 'program' | 'status'> | null
  unboundKey?: I18nKey
  waitKind?: string
  waits: boolean
  answered: boolean
  dialogOpen: boolean
  activeBlockerKey?: I18nKey | null
}

export interface ComposerBlockState {
  disabled: boolean
  key: I18nKey | null
  params?: Record<string, string>
  tone?: ComposerBlockTone
  reasonCode?: ComposerBlockReasonCode
  showTerminalAction?: boolean
}

function toneForUnboundKey(key: I18nKey): ComposerBlockTone {
  switch (key) {
    case 'agents.loadingSend':
    case 'agents.locatingSend':
    case 'agents.cannotSend':
      return 'progress'
    case 'agents.claudeStartingSend':
    case 'agents.startupPromptSend':
      return 'waiting'
    case 'agents.noAgentSend':
      return 'ended'
    default:
      return 'error'
  }
}

/**
 * Determines whether the chat composer must be disabled right now and which
 * live status message/tone to display in the composer area.
 *
 * Covers all five supported agents (Claude Code, Codex, Antigravity, OpenCode,
 * Devin) across startup, session locating / NO_SESSION catch-up, terminal-only
 * or card-based prompts (trust, login, update, approvals), exited/lost states,
 * host reconnection, and open terminal dialogs.
 */
export function resolveComposerBlockState(input: ComposerBlockInput): ComposerBlockState {
  if (input.hostReconnecting) {
    return {
      disabled: true,
      key: 'agents.reconnectingSendBlocked',
      tone: 'progress',
      reasonCode: 'reconnecting',
    }
  }
  if (input.otherAgent) {
    return {
      disabled: true,
      key: 'convo.otherAgent',
      params: { agent: input.otherAgent },
      tone: 'error',
      reasonCode: 'other_agent',
      showTerminalAction: true,
    }
  }
  if (input.exited) {
    return {
      disabled: true,
      key: 'agents.exitedSend',
      tone: 'ended',
      reasonCode: 'exited',
      showTerminalAction: true,
    }
  }
  if (input.lost) {
    return {
      disabled: true,
      key: 'agents.lostSend',
      tone: 'ended',
      reasonCode: 'lost',
      showTerminalAction: true,
    }
  }
  if (input.waits || input.agent?.status === 'blocked') {
    if (input.answered) {
      return {
        disabled: true,
        key: 'agents.waitingAfterAnswer',
        tone: 'progress',
        reasonCode: 'answered_waiting',
      }
    }
    if (input.waits) {
      return {
        disabled: true,
        key: 'agents.answerAbove',
        tone: 'waiting',
        reasonCode: 'blocked_card',
      }
    }
    if (input.waitKind === 'relogin') {
      return {
        disabled: true,
        key: 'agents.reloginSend',
        tone: 'waiting',
        reasonCode: 'blocked_terminal',
        showTerminalAction: true,
      }
    }
    if (input.waitKind === 'confirm') {
      return {
        disabled: true,
        key: 'agents.confirmSend',
        tone: 'waiting',
        reasonCode: 'blocked_terminal',
        showTerminalAction: true,
      }
    }
    return {
      disabled: true,
      key: 'agents.answerFirst',
      tone: 'waiting',
      reasonCode: 'blocked_terminal',
      showTerminalAction: true,
    }
  }

  // Freshly started session (Codex / Antigravity / OpenCode / Claude / Devin)
  // still bound to NO_SESSION while a real session ID is already active on the
  // host or a post-agent_changed refresh is in flight.
  const hasRealRowSession = !!input.rowSession && input.rowSession !== CONVO_NO_SESSION
  if (input.bound && input.bindSession === CONVO_NO_SESSION) {
    if (input.begunRefreshing || hasRealRowSession) {
      return {
        disabled: true,
        key: 'agents.codexBegun',
        tone: 'progress',
        reasonCode: 'session_catching_up',
      }
    }
    if (input.starting && input.agent?.status !== 'idle' && input.agent?.status !== 'done') {
      return {
        disabled: true,
        key: 'agents.startingSend',
        tone: 'progress',
        reasonCode: 'starting',
      }
    }
  }

  if (!input.bound) {
    if (input.starting) {
      return {
        disabled: true,
        key: 'agents.startingSend',
        tone: 'progress',
        reasonCode: 'starting',
      }
    }
    const key = input.unboundKey ?? composerUnboundCopyKey(input.convoStatus, input.convoReason, input.agent)
    const tone = toneForUnboundKey(key)
    const showTerminalAction = key === 'agents.noAgentSend' || key === 'agents.notFoundSend'
    return {
      disabled: true,
      key,
      tone,
      reasonCode: 'unbound',
      ...(showTerminalAction ? { showTerminalAction: true } : {}),
    }
  }

  if (input.dialogOpen) {
    return {
      disabled: true,
      key: 'agents.dialogOpen',
      tone: 'waiting',
      reasonCode: 'dialog_open',
    }
  }
  if (input.activeBlockerKey) {
    return {
      disabled: true,
      key: input.activeBlockerKey,
      tone: 'waiting',
      reasonCode: 'blocker',
    }
  }
  return { disabled: false, key: null }
}
