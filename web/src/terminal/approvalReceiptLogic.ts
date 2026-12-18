import type { I18nKey } from '../i18n'
import type { PushApprovalReceipt } from './pushEventsLogic'

// Maximum lines shown inline on an approval card command/diff block before
// folding with a "Show all (N lines)" toggle (C3).
export const COMMAND_FOLD_LINES = 12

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

// Checks whether a server-confirmed receipt (backed by hard session-log result
// or structured corrald RPC evidence) belongs strictly to the active prompt on
// screen (requires verbatim non-empty instance_id match, and when agentSession
// is supplied also requires a matching non-empty agent_session; never matches
// by time window).
export function receiptMatchesActivePrompt(
  receipt: Pick<PushApprovalReceipt, 'instance_id' | 'agent_session' | 'evidence_source'> | null | undefined,
  screenInstanceId?: string,
  agentSession?: string,
): boolean {
  if (!receipt || receipt.evidence_source === 'legacy') return false
  const recInst = receipt.instance_id ?? ''
  const scrInst = screenInstanceId ?? ''
  if (!recInst || !scrInst || recInst !== scrInst) return false
  if (agentSession !== undefined) {
    const wantSess = agentSession.trim()
    const gotSess = (receipt.agent_session ?? '').trim()
    if (!wantSess || gotSess !== wantSess) return false
  }
  return true
}

// Strict boundary for structured RPC approval cards: requires exact session_id,
// non-empty pane, non-empty agent_session, non-legacy evidence, and verbatim
// instance_id === requestId.
export function receiptMatchesStructuredRequest(
  receipt: PushApprovalReceipt | null | undefined,
  ctx: { sessionId: string; pane?: string; agentSession?: string; requestId: string },
): boolean {
  if (!receipt || !ctx.requestId || receipt.evidence_source === 'legacy') return false
  if (!receiptMatchesConversation(receipt, ctx)) return false
  return (receipt.instance_id ?? '') === ctx.requestId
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
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'username' | 'created_at' | 'verdict'>,
  nowMs: number,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
  translateChoice?: (label: string) => { text: string },
  rel?: (ms: number) => string,
): string {
  const verdict = receipt.verdict?.trim().toLowerCase() ?? ''
  const raw = receipt.choice_label.trim()
  let label = raw
  if (verdict === 'allowed' || raw === 'Allowed') {
    label = tr('reply.allowedChoice')
  } else if (verdict === 'denied' || raw === 'Denied') {
    label = tr('reply.deniedChoice')
  } else if (verdict === 'answered' || raw === 'Answered') {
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
    if (
      incoming.instance_id &&
      r.instance_id === incoming.instance_id &&
      (r.pane ?? '') === (incoming.pane ?? '') &&
      (r.agent_session ?? '') === (incoming.agent_session ?? '') &&
      r.session_id === incoming.session_id
    ) {
      return true
    }
    return false
  })
  const next = idx >= 0 ? [...prev.slice(0, idx), incoming, ...prev.slice(idx + 1)] : [...prev, incoming]
  next.sort((a, b) => a.created_at - b.created_at || a.id - b.id)
  return next.length > maxItems ? next.slice(next.length - maxItems) : next
}

// Strict Corral session + pane + agent_session boundary: a receipt only matches
// the exact session_id, non-empty pane, and known non-empty agent_session, and
// excludes legacy receipts — never leaks across panes or agent sessions.
export function receiptMatchesConversation(
  receipt: PushApprovalReceipt,
  ctx: { sessionId: string; pane?: string; agentSession?: string },
): boolean {
  if (!receipt || receipt.evidence_source === 'legacy') return false
  if (!ctx.sessionId || receipt.session_id !== ctx.sessionId) return false
  const wantPane = (ctx.pane ?? '').trim()
  const gotPane = (receipt.pane ?? '').trim()
  if (!wantPane || !gotPane || wantPane !== gotPane) return false
  const wantAgentSess = (ctx.agentSession ?? '').trim()
  const gotAgentSess = (receipt.agent_session ?? '').trim()
  if (!wantAgentSess || gotAgentSess !== wantAgentSess) {
    return false
  }
  return true
}

// Applies an asynchronously confirmed receipt ONLY if it still matches the
// live conversation context at arrival time (prevents session A's slow RPC
// response from leaking into session B after switching sessions/panes).
export function applyConfirmedReceiptForLiveContext(
  prev: PushApprovalReceipt[],
  incoming: PushApprovalReceipt,
  liveCtx: { sessionId: string; pane?: string; agentSession?: string },
  maxItems: number = 30,
): { accepted: boolean; next: PushApprovalReceipt[] } {
  if (!receiptMatchesConversation(incoming, liveCtx)) {
    return { accepted: false, next: prev }
  }
  return { accepted: true, next: mergeApprovalReceipts(prev, incoming, maxItems) }
}
