import type { I18nKey } from '../i18n'
import type { PushApprovalReceipt } from './pushEventsLogic'

// Maximum lines shown inline on an approval card command/diff block before
// folding with a "Show all (N lines)" toggle (C3).
export const COMMAND_FOLD_LINES = 12

// Client safety fallback timeout (slightly above the server's 5s verification
// window) so the card never stays stuck in "Sending..." if the WS drops.
export const RECEIPT_CONFIRM_TIMEOUT_MS = 6500

export interface FoldedLines {
  visible: string[]
  total: number
  folded: boolean
  canCollapse: boolean
}

export function foldCommandLines(
  lines: string[],
  expanded: boolean,
  maxLines: number = COMMAND_FOLD_LINES,
): FoldedLines {
  const total = lines.length
  if (total <= maxLines) {
    return { visible: lines, total, folded: false, canCollapse: false }
  }
  if (expanded) {
    return { visible: lines, total, folded: false, canCollapse: true }
  }
  return { visible: lines.slice(0, maxLines), total, folded: true, canCollapse: false }
}

export interface AuthoritativeCommandInput {
  screenLogCommand?: string
  screenLogCommandKind?: string
  screenLogToolName?: string
  screenLogDescription?: string
  screenInstanceId?: string
  contentMismatch?: boolean
  pending?: { id?: string; name: string; title?: string; detail?: string }
}

export interface AuthoritativeCommandResult {
  // Non-null ONLY when the server has explicitly verified a run-command text
  // bound to the current prompt (never replaces file-edit diffs with a path
  // and never guesses via substring matching).
  lines: string[] | null
  // For file-edit/write approvals (Edit/MultiEdit/Write/NotebookEdit), carries
  // the verified file path for the card header while leaving the full screen
  // diff intact.
  filePathTitle?: string
  desc?: string
  fromLog: boolean
}

const FILE_EDIT_TOOLS = /^(?:Edit|MultiEdit|Write|NotebookEdit)$/i
const RUN_COMMAND_TOOLS = /^(?:Bash|exec|exec_command|run_command|shell)$/i

function isFileEditApproval(kind?: string, toolName?: string): boolean {
  if (kind && (kind === 'edit' || kind === 'write')) return true
  if (toolName && FILE_EDIT_TOOLS.test(toolName.trim())) return true
  return false
}

// Selects authoritative command text strictly from server-verified log bindings
// (instance_id / verified screen.log_command). Never performs fuzzy head/tail
// substring matching, never overrides when content_mismatch is flagged, and
// never replaces file-edit diffs with a bare file path.
export function resolveAuthoritativeCommand(input: AuthoritativeCommandInput): AuthoritativeCommandResult {
  if (input.contentMismatch) {
    return { lines: null, fromLog: false }
  }
  const serverCmd = input.screenLogCommand?.replace(/\r\n/g, '\n')
  if (serverCmd && serverCmd.trim()) {
    if (isFileEditApproval(input.screenLogCommandKind, input.screenLogToolName)) {
      return {
        lines: null,
        filePathTitle: serverCmd.trim(),
        desc: input.screenLogDescription || undefined,
        fromLog: false,
      }
    }
    // Only replace the body when the server bound a command execution payload
    // (either kind === 'run' or Codex log_command where kind is omitted).
    if (!input.screenLogCommandKind || input.screenLogCommandKind === 'run') {
      return {
        lines: serverCmd.split('\n'),
        desc: input.screenLogDescription || undefined,
        fromLog: true,
      }
    }
  }
  // Exact instance-ID match against pending log tool call (never fuzzy substring).
  const p = input.pending
  if (p?.detail?.trim() && input.screenInstanceId && p.id && p.id === input.screenInstanceId) {
    if (FILE_EDIT_TOOLS.test(p.name)) {
      return { lines: null, filePathTitle: p.detail.trim(), fromLog: false }
    }
    if (RUN_COMMAND_TOOLS.test(p.name)) {
      return {
        lines: p.detail.replace(/\r\n/g, '\n').split('\n'),
        desc: p.title || undefined,
        fromLog: true,
      }
    }
  }
  return { lines: null, fromLog: false }
}

// Reports whether freshScreen shows a different prompt than prevScreen (e.g.
// prompt B appeared after prompt A), so the card immediately clears A's receipt
// and never lets A's receipt hide B's buttons.
export function isDifferentPromptScreen(
  prev: { digest: string; instance_id?: string; text?: string } | null | undefined,
  fresh: { digest: string; instance_id?: string; text?: string } | null | undefined,
): boolean {
  if (!prev || !fresh) return false
  if (prev.instance_id && fresh.instance_id) return prev.instance_id !== fresh.instance_id
  if (!prev.instance_id && fresh.instance_id) return true
  if (prev.instance_id && !fresh.instance_id && prev.digest !== fresh.digest) return true
  if (prev.digest === fresh.digest) return false
  return (prev.text ?? '').trim() !== (fresh.text ?? '').trim()
}

// Checks whether a server receipt belongs strictly to the active prompt on screen
// (requires matching non-empty instance_id; never matches by time window).
export function receiptMatchesActivePrompt(
  receipt: Pick<PushApprovalReceipt, 'instance_id'> | null | undefined,
  screenInstanceId?: string,
): boolean {
  if (!receipt) return false
  const recInst = receipt.instance_id?.trim() ?? ''
  const scrInst = screenInstanceId?.trim() ?? ''
  if (!recInst || !scrInst) return false
  return recInst === scrInst
}

export function externalReceiptKey(receipt: Pick<PushApprovalReceipt, 'id' | 'instance_id' | 'created_at'> | null | undefined): string {
  if (!receipt) return ''
  return `${receipt.id}:${receipt.instance_id ?? ''}:${receipt.created_at}`
}

// Evaluates whether a bystander tab may display externalReceipt AFTER re-reading
// the live screen. Never trusts stale pre-receipt cached screen; missing
// instance_id on either side is always treated as a non-match so a receipt can
// never block buttons on a newer or unidentified prompt.
export function shouldShowExternalReceiptAfterReread(
  receipt: Pick<PushApprovalReceipt, 'instance_id'> | null | undefined,
  prevScreenInstanceId: string | undefined,
  freshScreen: { instance_id?: string; hasChoices?: boolean } | null | undefined,
): boolean {
  if (!receipt || !freshScreen) return false
  const recInst = receipt.instance_id?.trim() ?? ''
  if (!recInst) return false
  const freshInst = freshScreen.instance_id?.trim() ?? ''
  if (freshInst) {
    return freshInst === recInst
  }
  if (freshScreen.hasChoices) return false
  return (prevScreenInstanceId?.trim() ?? '') === recInst
}

export function formatReceiptWhen(
  createdAtMs: number,
  nowMs: number,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
  rel?: (ms: number) => string,
): string {
  const diff = Math.max(0, nowMs - createdAtMs)
  if (diff < 45_000) return tr('reply.receiptJustNow')
  if (rel) return rel(createdAtMs)
  const mins = Math.floor(diff / 60_000)
  if (mins < 60) return `${mins}m`
  const hrs = Math.floor(mins / 60)
  return `${hrs}h`
}

export function formatReceiptText(
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'username' | 'created_at'>,
  nowMs: number,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
  translateChoice?: (label: string) => { text: string },
  rel?: (ms: number) => string,
): string {
  const raw = receipt.choice_label.trim()
  let label = raw
  if (raw === 'Answered') {
    label = tr('reply.answeredChoice')
  } else if (translateChoice) {
    label = translateChoice(raw).text
  }
  const when = formatReceiptWhen(receipt.created_at, nowMs, tr, rel)
  const user = receipt.username.trim()
  if (user) {
    return tr('reply.receiptLine', { choice: label, when, user })
  }
  return tr('reply.receiptLineNoUser', { choice: label, when })
}

export function mergeApprovalReceipts(
  prev: PushApprovalReceipt[],
  incoming: PushApprovalReceipt,
  maxItems: number = 30,
): PushApprovalReceipt[] {
  const idx = prev.findIndex((r) => {
    if (incoming.id > 0 && r.id === incoming.id) return true
    if (incoming.instance_id && r.instance_id === incoming.instance_id && (r.pane ?? '') === (incoming.pane ?? '') && r.session_id === incoming.session_id) {
      return true
    }
    return false
  })
  const next = idx >= 0 ? [...prev.slice(0, idx), incoming, ...prev.slice(idx + 1)] : [...prev, incoming]
  next.sort((a, b) => a.created_at - b.created_at || a.id - b.id)
  return next.length > maxItems ? next.slice(next.length - maxItems) : next
}

// Strict Corral session boundary: a receipt only matches the exact session_id
// (and pane when present) that issued it — never cross-session by shared pane.
export function receiptMatchesConversation(
  receipt: PushApprovalReceipt,
  ctx: { sessionId: string; pane?: string; agentSession?: string },
): boolean {
  if (!ctx.sessionId || receipt.session_id !== ctx.sessionId) return false
  const wantPane = ctx.pane ?? ''
  const gotPane = receipt.pane ?? ''
  if (wantPane && gotPane && wantPane !== gotPane) return false
  if (ctx.agentSession && (receipt.agent_session ?? '') !== ctx.agentSession) {
    return false
  }
  return true
}
