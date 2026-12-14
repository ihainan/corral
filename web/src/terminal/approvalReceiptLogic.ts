import type { I18nKey } from '../i18n'
import type { PushApprovalReceipt } from './pushEventsLogic'

// Maximum lines shown inline on an approval card command/diff block before
// folding with a "Show all (N lines)" toggle (C3).
export const COMMAND_FOLD_LINES = 12

// How long Corral re-reads the terminal screen after sending an approval key
// before concluding the terminal did not respond and reverting the card to
// selectable state with an error + "Open terminal" button (C1/C2).
export const RECEIPT_CONFIRM_TIMEOUT_MS = 5000
export const RECEIPT_POLL_DELAYS_MS = [200, 350, 500, 700, 900, 1100, 1250] as const

export interface FoldedLines {
  visible: string[]
  total: number
  folded: boolean
  canCollapse: boolean
}

export function foldCommandLines(
  lines: readonly string[],
  expanded: boolean,
  limit = COMMAND_FOLD_LINES,
): FoldedLines {
  const total = lines.length
  if (total <= limit) {
    return { visible: [...lines], total, folded: false, canCollapse: false }
  }
  if (expanded) {
    return { visible: [...lines], total, folded: false, canCollapse: true }
  }
  return { visible: lines.slice(0, limit), total, folded: true, canCollapse: false }
}

const SPACES_AND_BOX = /[\s│┃|]+/g

export interface AuthoritativeCommandInput {
  screenLogCommand?: string
  screenLogDesc?: string
  pending?: { name: string; detail?: string; title?: string }
  screenText: string
}

export interface AuthoritativeCommand {
  lines: string[]
  desc?: string
  fromLog: boolean
}

// Prefers the full command/path from the agent's session log (backend-verified
// screen.log_command or matching pending log tool call) over wrapped/clipped
// terminal screen text (C3 / report 5.2).
export function resolveAuthoritativeCommand(input: AuthoritativeCommandInput): AuthoritativeCommand | null {
  const logCmd = input.screenLogCommand?.replace(/\r\n/g, '\n')
  if (logCmd && logCmd.trim()) {
    return {
      lines: logCmd.split('\n'),
      desc: input.screenLogDesc?.trim() || undefined,
      fromLog: true,
    }
  }
  const p = input.pending
  if (p?.detail) {
    const isRun = p.name === 'Bash' || p.name === 'run_command' || p.name === 'shell'
    const isEdit = /^(?:Edit|MultiEdit|Write|NotebookEdit)$/.test(p.name)
    if (isRun || isEdit) {
      const normalizedScreen = input.screenText.replace(SPACES_AND_BOX, '')
      const normalizedDetail = p.detail.replace(SPACES_AND_BOX, '')
      const tail = normalizedDetail.slice(-24)
      const head = normalizedDetail.slice(0, 24)
      if ((tail.length >= 4 && normalizedScreen.includes(tail)) || (head.length >= 4 && normalizedScreen.includes(head))) {
        return {
          lines: p.detail.replace(/\r\n/g, '\n').split('\n'),
          desc: isRun && p.title ? p.title : undefined,
          fromLog: true,
        }
      }
    }
  }
  return null
}

export interface ScreenSnapshotLike {
  text: string
  digest: string
  instance_id?: string
}

export interface ChoiceLike {
  key: string
  label: string
}

// Determines whether a subsequent screen read confirms that the previously
// displayed approval prompt has disappeared (C1/C2).
export function isPromptDismissed(
  sent: ScreenSnapshotLike,
  fresh: ScreenSnapshotLike,
  sentChoices: readonly ChoiceLike[],
  freshChoices: readonly ChoiceLike[],
): boolean {
  if (fresh.digest === sent.digest) return false
  if (sent.instance_id && fresh.instance_id && sent.instance_id === fresh.instance_id) {
    return false
  }
  if (sent.instance_id && !fresh.instance_id) {
    // Only trust cleared instance_id if choices also changed or vanished.
    if (freshChoices.length === 0) return true
  }
  if (sent.instance_id && fresh.instance_id && sent.instance_id !== fresh.instance_id) {
    return true
  }
  if (sentChoices.length > 0 && freshChoices.length === 0) {
    return true
  }
  if (sentChoices.length > 0 && freshChoices.length > 0) {
    const sameMenu =
      sentChoices.length === freshChoices.length &&
      sentChoices.every((o, i) => o.key === freshChoices[i].key && o.label === freshChoices[i].label)
    if (!sameMenu) return true
    // Same choices still on screen -> prompt is still waiting unless the
    // prompt text above the menu changed completely (e.g. a brand new command).
    const norm = (s: string) => s.replace(/\s+/g, ' ').trim()
    return norm(sent.text) !== norm(fresh.text) && !sameScreenBody(sent.text, fresh.text)
  }
  // Free-form prompt without numbered choices: any digest change counts as response.
  return fresh.digest !== sent.digest
}

function sameScreenBody(a: string, b: string): boolean {
  // Ignore subtle countdown/spinner ticks while the same prompt box stays up.
  const stripTicks = (s: string) =>
    s
      .replace(/automatically (?:deny|block) this request in [^\n.]+/gi, 'countdown')
      .replace(/[\u2800-\u28ff]/g, '')
      .replace(/\s+/g, ' ')
      .trim()
  return stripTicks(a) === stripTicks(b)
}

export function formatReceiptWhen(
  createdAt: number,
  now: number,
  tr: (key: I18nKey, params?: Record<string, string | number>) => string,
  relTimeFn?: (ts: number, now: number) => string,
): string {
  const ageMs = Math.max(0, now - createdAt)
  if (ageMs < 45_000) return tr('reply.receiptJustNow')
  if (relTimeFn) return relTimeFn(createdAt, now)
  const mins = Math.max(1, Math.floor(ageMs / 60_000))
  if (mins < 60) return tr('convo.short.m', { n: mins })
  const hrs = Math.floor(mins / 60)
  if (hrs < 48) return tr('convo.short.h', { n: hrs })
  return tr('convo.short.d', { n: Math.floor(hrs / 24) })
}

export function formatReceiptText(
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'username' | 'created_at'>,
  now: number,
  tr: (key: I18nKey, params?: Record<string, string | number>) => string,
  translateChoice?: (label: string) => { text: string },
  relTimeFn?: (ts: number, now: number) => string,
): string {
  const rawChoice = receipt.choice_label.trim()
  const choice = translateChoice ? translateChoice(rawChoice).text : rawChoice
  const when = formatReceiptWhen(receipt.created_at, now, tr, relTimeFn)
  const user = receipt.username.trim()
  if (user) {
    return tr('reply.receiptLine', { choice, when, user })
  }
  return tr('reply.receiptLineNoUser', { choice, when })
}

export function mergeApprovalReceipts(
  existing: readonly PushApprovalReceipt[],
  incoming: PushApprovalReceipt,
  maxKeep = 30,
): PushApprovalReceipt[] {
  const next = existing.filter((r) => {
    if (incoming.id > 0 && r.id === incoming.id) return false
    if (incoming.instance_id && r.instance_id && r.instance_id === incoming.instance_id && (r.pane ?? '') === (incoming.pane ?? '')) {
      return false
    }
    return true
  })
  next.push(incoming)
  next.sort((a, b) => a.created_at - b.created_at || a.id - b.id)
  if (next.length > maxKeep) return next.slice(-maxKeep)
  return next
}

export function receiptMatchesConversation(
  receipt: PushApprovalReceipt,
  ctx: { sessionId: string; pane?: string; agentSession?: string },
): boolean {
  const wantPane = ctx.pane ?? ''
  const gotPane = receipt.pane ?? ''
  if (wantPane && gotPane && wantPane !== gotPane) return false
  if (receipt.session_id === ctx.sessionId) return true
  // Cross-user receipt on a different Corral session attached to the same
  // underlying remote server pane (server already filtered recipients by serverKey).
  if (ctx.agentSession && receipt.agent_session) {
    return ctx.agentSession === receipt.agent_session
  }
  return !!wantPane && wantPane === gotPane
}
