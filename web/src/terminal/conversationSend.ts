import { api, ApiError, errorText } from '../api'
import { isCorraldUnknownResult } from '../corraldLogic'
import { t, type I18nKey } from '../i18n'
import { ATTACH_LABEL } from './attach'
import { isPaneOwnershipErrorCode } from './busyCode'
import type { ConvoBind } from './conversation'
import { expandForClaudeNormalized, expandPastesNormalized, unsendable } from './drafts'
import { MAX_SEND_TEXT, normalizeSendText } from './sendText'
import { viewRefusal } from './sendView'

// Shared conversation send path used by the composer, diff review comment
// submission, and multi-agent broadcast so normalization, agent-specific label
// expansion, 100 KiB UTF-8 byte caps, POST /api/sessions/{id}/conversation/send
// payload construction, and refusal classification remain strictly identical.

export const CONVO_SEND_TIMEOUT_MS = 45000
export const CONVO_NO_SESSION = '00000000-0000-0000-0000-000000000000'

export type PreparedSendText =
  | { ok: true; text: string; shown: string }
  | { ok: false; message: string; key: I18nKey }

export type ConversationSendOutcome =
  | { ok: true; status: 'sent' | 'queued'; inBox?: boolean }
  | { ok: false; status: 'rejected' | 'skipped'; error: string; errorCode?: string; uncertain?: boolean; initialRebound?: boolean; reboundSession?: string }

export function prepareConversationSendText(opts: {
  rawText: string
  hostId: number
  agent?: string
}): PreparedSendText {
  const bad = unsendable(opts.rawText, opts.hostId, ATTACH_LABEL, MAX_SEND_TEXT, true)
  if (bad) {
    if (bad.other) {
      return { ok: false, key: 'attach.wrongHost', message: t('attach.wrongHost', { name: bad.other.name }) }
    }
    return { ok: false, key: 'attach.lost', message: t('attach.lost', { label: bad.lost! }) }
  }
  // Claude Code takes a path for a picture only alone on its line.
  const text =
    (opts.agent ?? 'claude') === 'claude'
      ? expandForClaudeNormalized(opts.rawText, MAX_SEND_TEXT)
      : expandPastesNormalized(opts.rawText, MAX_SEND_TEXT)
  if (text === null) {
    return { ok: false, key: 'convo.err.textTooLong', message: t('convo.err.textTooLong') }
  }
  if (!text.trim()) {
    return { ok: false, key: 'convo.err.textInvalid', message: t('convo.err.textInvalid') }
  }
  return { ok: true, text, shown: normalizeSendText(opts.rawText) }
}

export function buildConversationSendBody(
  bind: ConvoBind,
  text: string,
  queue?: boolean,
  queueIfBusy?: boolean,
  requireInitialSession?: boolean,
) {
  return {
    pane: bind.pane,
    pid: bind.pid,
    start: bind.start,
    session: bind.session,
    text,
    ...(queue && bind.agent === 'codex' ? { queue: true } : {}),
    ...(!queue && queueIfBusy && bind.agent === 'codex' ? { queue_if_busy: true } : {}),
    ...(queue && bind.agent === 'agy' ? { immediate: true } : {}),
    ...(requireInitialSession ? { require_initial_session: true } : {}),
  }
}

export function postConversationSend(opts: {
  sessionId: string
  bind: ConvoBind
  text: string
  queue?: boolean
  queueIfBusy?: boolean
  requireInitialSession?: boolean
  timeoutMs?: number
}): Promise<{ in_box?: boolean; queued?: boolean }> {
  return api<{ in_box?: boolean; queued?: boolean }>(
    'POST',
    `/api/sessions/${opts.sessionId}/conversation/send`,
    buildConversationSendBody(opts.bind, opts.text, opts.queue, opts.queueIfBusy, opts.requireInitialSession),
    { timeoutMs: opts.timeoutMs ?? CONVO_SEND_TIMEOUT_MS },
  )
}

export function describeConversationRefusal(
  e: unknown,
  opts?: { agent?: string; hasDialog?: boolean; forModel?: boolean },
): string {
  if (!(e instanceof ApiError)) return errorText(e)
  const v = viewRefusal(e.code)
  if (v) return v
  if (isPaneOwnershipErrorCode(e.code)) return errorText(e)
  if (e.code === 'session_reconnecting') return t('agents.reconnectingSendBlocked')
  if (e.code === 'agent_changed') return t(opts?.forModel ? 'convo.err.modelAgentChanged' : 'convo.stopChanged')
  if (e.code === 'check_failed') return t(opts?.forModel ? 'convo.err.modelCheckFailed' : 'error.check_failed')
  if (e.code === 'typed_check_failed') return t(e.extra.stage === 'after_enter' ? 'error.typed_check_failed_after_enter' : 'error.typed_check_failed')
  if (e.code === 'not_in_front') return t('convo.notFront')
  if (e.code === 'agent_waiting' && opts?.hasDialog) return t('agents.dialogOpen')
  if (e.code === 'refused') return t('convo.err.refused')
  if (e.code === 'picker') {
    if (!opts?.forModel) return t('convo.err.pickerOpenSend')
    const a = opts?.agent
    return t(
      a === 'codex'
        ? 'convo.err.codexPicker'
        : a === 'opencode'
          ? 'convo.err.opencodePicker'
          : a === 'devin'
            ? 'convo.err.devinPicker'
            : a === 'agy'
              ? 'convo.err.agyPicker'
              : 'convo.err.picker',
    )
  }
  if (e.code === 'opencode_picker_open') return t('convo.err.opencodePickerOpen')
  if (e.code === 'dialog_open') return t('convo.err.dialogOpen')
  if (e.code === 'no_effort') return t('convo.err.noEffort')
  if (e.code === 'no_model') return t('convo.err.noModel')
  if (e.code === 'not_taken') return t('convo.err.notTaken')
  if (e.code === 'cannot_verify') return t('convo.err.noInput')
  if (e.code === 'no_screen') return t('convo.err.noScreen')
  if (e.code === 'timeout' && opts?.agent === 'devin') return t('convo.err.devinModelTimeout')
  if (e.code === 'devin_check_terminal') return t('convo.err.devinCheckTerminal')
  if (e.code === 'devin_confirm_uncertain') return t('convo.err.devinConfirmUncertain')
  if (e.code === 'default_changed') return t('convo.err.defaultChanged')
  if (e.code === 'default_settling') return t('convo.err.defaultSettling')
  if (e.code === 'default_pending') return t('convo.err.defaultPending')
  if (e.code === 'model_elsewhere') {
    const a = opts?.agent
    if (a && a !== 'claude') {
      const label =
        a === 'agy'
          ? 'Antigravity'
          : a === 'codex'
            ? 'Codex'
            : a === 'opencode'
              ? 'OpenCode'
              : a === 'devin'
                ? 'Devin'
                : a
      return t('convo.err.modelElsewhereAgent', { agent: label })
    }
    return t('convo.err.modelElsewhere')
  }
  if (e.code === 'draft') return t('convo.err.draft')
  if (e.code === 'box_draft') return t('convo.err.boxDraft', { draft: String(e.extra.draft ?? '') })
  if (e.code === 'screen_changed') return t('convo.err.screenChanged')
  if (e.code === 'working') return t('convo.err.working')
  if (e.code === 'unknown') return t('convo.err.unknown')
  if (e.code === 'text_invalid') return t('convo.err.textInvalid')
  if (e.code === 'text_too_long') return t('convo.err.textTooLong')
  if (e.code === 'bad_request') return t('convo.err.badRequest')
  if (e.code === 'unsupported') return t('convo.err.unsupported')
  if (e.code === 'host_error') return t('convo.err.other')
  return errorText(e)
}

export function classifyConversationSendError(
  e: unknown,
  opts?: { agent?: string; session?: string; hasDialog?: boolean },
): { message: string; uncertain: boolean } {
  if (e instanceof ApiError && (e.code === 'typed_not_sent' || e.code === 'typed_other_view' || e.code === 'typed_check_failed' || e.code === 'enter_not_taken')) {
    const message =
      e.code === 'typed_not_sent'
        ? t('agents.typedNotSent')
        : e.code === 'enter_not_taken'
          ? t('agents.enterNotTaken')
          : e.code === 'typed_check_failed'
            ? t(e.extra.stage === 'after_enter' ? 'error.typed_check_failed_after_enter' : 'error.typed_check_failed')
            : t('convo.err.typedOtherView')
    return { message, uncertain: true }
  }
  if (isCorraldUnknownResult(e)) {
    return { message: t('corrald.unknownResult'), uncertain: true }
  }
  if (e instanceof ApiError && (e.code === 'unknown' || e.code === 'network')) {
    return { message: t('agents.sendUnknown'), uncertain: true }
  }
  if (e instanceof ApiError && e.code === 'agent_changed' && (opts?.agent === 'codex' || opts?.agent === 'agy') && opts?.session === CONVO_NO_SESSION) {
    return { message: t('agents.codexBegun'), uncertain: false }
  }
  if (e instanceof ApiError && e.code === 'draft' && (opts?.agent === 'codex' || opts?.agent === 'agy' || opts?.agent === 'devin')) {
    return { message: t('agents.codexDraft'), uncertain: false }
  }
  if (e instanceof ApiError && e.code === 'agent_changed') {
    return { message: t('agents.changedRefresh'), uncertain: false }
  }
  if (e instanceof ApiError && e.code === 'check_failed') {
    return { message: t('error.check_failed'), uncertain: false }
  }
  return { message: describeConversationRefusal(e, opts), uncertain: false }
}
