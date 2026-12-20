import type { I18nKey } from '../i18n'
import type { PushApprovalReceipt } from './pushEventsLogic'

export function isDevinReceipt(
  receipt: Pick<PushApprovalReceipt, 'evidence_source' | 'verdict' | 'choice_label' | 'choice_key'> | null | undefined,
): boolean {
  if (!receipt) return false
  if (receipt.evidence_source === 'devin_hook') return true
  const v = (receipt.verdict ?? '').trim()
  const l = (receipt.choice_label ?? '').trim()
  const k = (receipt.choice_key ?? '').trim()
  return (
    v === 'input_mismatch' ||
    l === 'input_mismatch' ||
    k === 'input_mismatch' ||
    v === 'rejected_web' ||
    v === 'deny_delivered' ||
    v === 'allow_delivered' ||
    v === 'delivery_failed' ||
    v === 'delivery_unknown'
  )
}

export function devinReceiptLifecycleRank(
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'choice_key' | 'verdict'> | null | undefined,
): number {
  if (!receipt) return 0
  const verdict = (receipt.verdict ?? '').trim()
  const label = (receipt.choice_label ?? '').trim()
  const key = (receipt.choice_key ?? '').trim()
  if (verdict === 'input_mismatch' || label === 'input_mismatch' || key === 'input_mismatch') return 9
  if (verdict === 'rejected_web' || label === 'rejected_web') return 7
  if (
    label === 'allow_delivered:background' ||
    label === 'allow_delivered:completed' ||
    label === 'allow_delivered:failed' ||
    label.startsWith('allow_delivered:failed:') ||
    key === 'background' ||
    key === 'completed' ||
    key === 'failed'
  ) {
    return 6
  }
  if (label === 'allow_delivered:unknown' || key === 'unknown') return 5
  if (verdict === 'allow_delivered' || verdict === 'deny_delivered' || label === 'allow_delivered' || label === 'deny_delivered') {
    return 4
  }
  if (verdict === 'delivery_failed' || label === 'delivery_failed') return 3
  if (verdict === 'delivery_unknown' || label === 'delivery_unknown') return 1
  return 0
}

export function formatDevinReceiptText(
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'choice_key' | 'username' | 'created_at' | 'verdict'>,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
): string {
  const verdict = (receipt.verdict ?? '').trim()
  const label = (receipt.choice_label ?? '').trim()
  const user = (receipt.username ?? '').trim()

  // P2-09: input_mismatch ALWAYS has the highest display priority so it can
  // never be masked by delivery_unknown, delivery_failed, or deny branches.
  if (verdict === 'input_mismatch' || label === 'input_mismatch' || receipt.choice_key === 'input_mismatch') {
    return tr('permHook.devin.inputMismatch')
  }
  if (verdict === 'delivery_failed' || label === 'delivery_failed') {
    return tr('permHook.devin.deliveryFailed')
  }
  if (verdict === 'delivery_unknown' || label === 'delivery_unknown') {
    return tr('permHook.devin.deliveryUnknown')
  }
  if (verdict === 'rejected_web' || label === 'rejected_web') {
    if (user) {
      return tr('permHook.devin.rejectedWebBy', { user })
    }
    return tr('permHook.devin.rejectedWeb')
  }
  if (verdict === 'deny_delivered' || label === 'deny_delivered') {
    return tr('permHook.devin.denyDelivered')
  }
  if (verdict === 'allow_delivered' || label.startsWith('allow_delivered')) {
    const base = tr('permHook.devin.allowDelivered')
    if (label === 'allow_delivered:background' || receipt.choice_key === 'background') {
      return `${base} · ${tr('permHook.devin.execBackground')}`
    }
    if (label === 'allow_delivered:completed' || receipt.choice_key === 'completed') {
      return `${base} · ${tr('permHook.devin.execCompleted')}`
    }
    if (label.startsWith('allow_delivered:failed:')) {
      const code = label.slice('allow_delivered:failed:'.length)
      return `${base} · ${tr('permHook.devin.execFailedCode', { code })}`
    }
    if (label === 'allow_delivered:failed' || receipt.choice_key === 'failed') {
      return `${base} · ${tr('permHook.devin.execFailed')}`
    }
    if (label === 'allow_delivered:unknown' || receipt.choice_key === 'unknown') {
      return `${base} · ${tr('permHook.devin.execUnknown')}`
    }
    return base
  }
  return tr('permHook.devin.deliveryUnknown')
}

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

const FILE_EDIT_TOOLS = /^(?:Edit|MultiEdit|Write|NotebookEdit|edit_file|write_file|replace_file_content|multi_replace_file_content)$/i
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
    // (either kind === 'run' / 'command' or Codex log_command where kind is omitted).
    if (!input.screenLogCommandKind || input.screenLogCommandKind === 'run' || input.screenLogCommandKind === 'command') {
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
// instance_id matching either requestId or the native toolUseId / call_id.
export function receiptMatchesStructuredRequest(
  receipt: PushApprovalReceipt | null | undefined,
  ctx: { sessionId: string; pane?: string; agentSession?: string; requestId: string; toolUseId?: string },
): boolean {
  if (!receipt || !ctx.requestId || receipt.evidence_source === 'legacy') return false
  if (!receiptMatchesConversation(receipt, ctx)) return false
  const got = receipt.instance_id ?? ''
  if (got === ctx.requestId) return true
  if (ctx.toolUseId && got === ctx.toolUseId) return true
  return false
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
  receipt: Pick<PushApprovalReceipt, 'choice_label' | 'choice_key' | 'username' | 'created_at' | 'verdict' | 'evidence_source'>,
  nowMs: number,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
  translateChoice?: (label: string) => { text: string },
  rel?: (ms: number) => string,
): string {
  if (isDevinReceipt(receipt)) {
    return formatDevinReceiptText(receipt, tr)
  }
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

function shouldReplaceReceipt(existing: PushApprovalReceipt, incoming: PushApprovalReceipt): boolean {
  const prevVer = typeof existing.receipt_version === 'number' && Number.isFinite(existing.receipt_version) ? existing.receipt_version : 0
  const nextVer = typeof incoming.receipt_version === 'number' && Number.isFinite(incoming.receipt_version) ? incoming.receipt_version : 0
  if (prevVer > 0 || nextVer > 0) {
    // Round 3 §17: DB-backed monotonic revision is authoritative; equal or older
    // revision (e.g. stale snapshot or duplicate replay) must NOT overwrite existing.
    return nextVer > prevVer
  }
  if (isDevinReceipt(existing) || isDevinReceipt(incoming)) {
    const prevRank = devinReceiptLifecycleRank(existing)
    const nextRank = devinReceiptLifecycleRank(incoming)
    return nextRank > prevRank
  }
  return true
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
  if (idx >= 0 && !shouldReplaceReceipt(prev[idx], incoming)) {
    return prev
  }
  const next = idx >= 0 ? [...prev.slice(0, idx), incoming, ...prev.slice(idx + 1)] : [...prev, incoming]
  next.sort((a, b) => a.created_at - b.created_at || a.id - b.id)
  return next.length > maxItems ? next.slice(next.length - maxItems) : next
}

// Monotonically merges a batch of receipts (e.g. historical GET response) into
// existing state so older snapshots never overwrite newer WS receipts (P2-09).
export function mergeApprovalReceiptList(
  prev: PushApprovalReceipt[],
  incomingList: PushApprovalReceipt[],
  maxItems: number = 30,
): PushApprovalReceipt[] {
  let acc = prev
  for (const item of incomingList) {
    acc = mergeApprovalReceipts(acc, item, maxItems)
  }
  return acc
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
