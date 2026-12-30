import type { ConvoAsk, ConvoPermissionOutcome, ConvoPermissionRequest } from './conversation'

// Pure helpers for structured Claude Code PermissionRequest cards (phase 2a).

export interface StructuredAskOption {
  label: string
  description?: string
  preview?: string
}

export interface StructuredAskQuestion {
  header?: string
  question: string
  multiSelect: boolean
  options: StructuredAskOption[]
}

export interface QuestionAnswerDraft {
  selected: string[]
  text: string
}

export type QuestionDrafts = ReadonlyMap<number, QuestionAnswerDraft>

export type PermFieldI18nKey =
  | 'permHook.field.command'
  | 'permHook.field.description'
  | 'permHook.field.timeout'
  | 'permHook.field.run_in_background'
  | 'permHook.field.file_path'
  | 'permHook.field.old_string'
  | 'permHook.field.new_string'
  | 'permHook.field.replace_all'
  | 'permHook.field.content'
  | 'permHook.field.edits'
  | 'permHook.field.notebook_path'
  | 'permHook.field.new_source'
  | 'permHook.field.cell_id'
  | 'permHook.field.edit_mode'
  | 'permHook.field.url'
  | 'permHook.field.prompt'
  | 'permHook.field.query'
  | 'permHook.field.pattern'
  | 'permHook.field.path'
  | 'permHook.field.cwd'
  | 'permHook.field.bypass_sandbox'
  | 'permHook.field.mcp_server'
  | 'permHook.field.mcp_tool'
  | 'permHook.field.arguments'

export type PermApprovalI18nKey = PermFieldI18nKey | 'permHook.yes' | 'permHook.no'
export type PermApprovalTranslate = (key: PermApprovalI18nKey) => string

const DEFAULT_APPROVAL_TEXT: Record<PermApprovalI18nKey, string> = {
  'permHook.yes': 'Yes',
  'permHook.no': 'No',
  'permHook.field.command': 'Command',
  'permHook.field.description': 'Description',
  'permHook.field.timeout': 'Timeout',
  'permHook.field.run_in_background': 'Run in background',
  'permHook.field.file_path': 'File',
  'permHook.field.old_string': 'Old content',
  'permHook.field.new_string': 'New content',
  'permHook.field.replace_all': 'Replace all',
  'permHook.field.content': 'Content',
  'permHook.field.edits': 'Edits',
  'permHook.field.notebook_path': 'Notebook',
  'permHook.field.new_source': 'New content',
  'permHook.field.cell_id': 'Cell',
  'permHook.field.edit_mode': 'Mode',
  'permHook.field.url': 'URL',
  'permHook.field.prompt': 'Prompt',
  'permHook.field.query': 'Query',
  'permHook.field.pattern': 'Pattern',
  'permHook.field.path': 'Path',
  'permHook.field.cwd': 'Working directory',
  'permHook.field.bypass_sandbox': 'Bypass sandbox',
  'permHook.field.mcp_server': 'MCP server',
  'permHook.field.mcp_tool': 'MCP tool',
  'permHook.field.arguments': 'Arguments',
}

const defaultTranslate: PermApprovalTranslate = (key) => DEFAULT_APPROVAL_TEXT[key]

const MULTI_EDIT_SUB_LABELS: Record<'replace_all' | 'old_string' | 'new_string', PermFieldI18nKey> = {
  replace_all: 'permHook.field.replace_all',
  old_string: 'permHook.field.old_string',
  new_string: 'permHook.field.new_string',
}

export interface ToolApprovalField {
  key: string
  label: string
  /** True when label is an untranslated raw input key (or JSON). */
  isRawLabel?: boolean
  /** True when the original field value was a boolean (rendered as Yes/No / 是/否). */
  isBoolean?: boolean
  /** Complete, untruncated text value that will be approved. */
  value: string
  /** Render in a monospace preformatted block. */
  code: boolean
  /** True when the field starts collapsed with an explicit expand control. */
  collapsible: boolean
  /** Preview shown while collapsed (never alters value). */
  preview: string
  totalChars: number
  totalLines: number
}

export interface ToolApprovalView {
  toolName: string
  heading: string
  description?: string
  /** Lossless list of every field Claude Code will act on (or full Raw JSON). */
  fields: ToolApprovalField[]
  /** True when rendered directly as full raw JSON rather than per-field layout. */
  isRawJson: boolean
  /** Complete pretty-printed JSON of tool_input (never truncated). */
  rawJson: string
}

export interface PermissionQuestionAnswerPayload {
  index: number
  question: string
  selected?: string[]
  text?: string
}

export const COLLAPSE_PREVIEW_CHARS = 600
export const COLLAPSE_PREVIEW_LINES = 14
const MAX_STRUCTURED_DEPTH = 3

export function isSubagentPermissionRequest(req: ConvoPermissionRequest | undefined | null): boolean {
  return !!req && typeof req.agent_id === 'string' && req.agent_id.trim() !== ''
}

export function isPermissionRequestHeld(
  req: ConvoPermissionRequest | undefined | null,
  nowMs?: number,
  releasedIds?: ReadonlySet<string>,
): boolean {
  if (!req || !req.id || !req.tool_name) return false
  if (releasedIds?.has(req.id)) return false
  if (
    (isSubagentPermissionRequest(req) || req.agent_kind === 'codex' || req.agent_kind === 'opencode' || req.agent_kind === 'devin') &&
    nowMs !== undefined &&
    (req.web_submit_deadline_ms || req.expires_at_ms > 0)
  ) {
    if (typeof req.remaining_ms === 'number' && Number.isFinite(req.remaining_ms)) {
      return req.remaining_ms > 0
    }
    const deadline = req.agent_kind === 'devin' && req.web_submit_deadline_ms ? req.web_submit_deadline_ms : req.expires_at_ms
    return deadline > nowMs
  }
  return true
}

export function permDeadlineMs(req: ConvoPermissionRequest | undefined | null, nowMs: number): number {
  if (!req || req.expires_at_ms <= 0) return 0
  if (typeof req.remaining_ms === 'number' && Number.isFinite(req.remaining_ms)) {
    return nowMs + Math.max(0, req.remaining_ms)
  }
  return req.expires_at_ms
}

export type PermDisconnectedStatusKey = 'permHook.codex.disconnected' | 'permHook.oc.disconnected'

export interface PermSubmitErrorAction {
  collapse: boolean
  statusKey?:
    | 'permHook.alreadyTerminal'
    | 'permHook.alreadyHere'
    | 'permHook.alreadyElsewhereOrExpired'
    | PermDisconnectedStatusKey
  errorKey?: 'permHook.unavailable'
  doneReason?: string
}

export function classifyPermSubmitError(
  code: string | undefined,
  resolvedBy?: string,
  disconnectedStatusKey: PermDisconnectedStatusKey = 'permHook.codex.disconnected',
): PermSubmitErrorAction {
  if (code === 'already_resolved') {
    if (resolvedBy === 'terminal') {
      return { collapse: true, statusKey: 'permHook.alreadyTerminal', doneReason: 'terminal' }
    }
    if (resolvedBy === 'corral') {
      return { collapse: true, statusKey: 'permHook.alreadyHere', doneReason: 'corral' }
    }
    if (resolvedBy === 'disconnected') {
      return { collapse: true, statusKey: disconnectedStatusKey, doneReason: 'disconnected' }
    }
    return { collapse: true, statusKey: 'permHook.alreadyElsewhereOrExpired', doneReason: resolvedBy || 'closed' }
  }
  if (code === 'not_found' || code === 'session_ended') {
    return { collapse: true, statusKey: 'permHook.alreadyElsewhereOrExpired', doneReason: 'closed' }
  }
  if (code === 'hook_unavailable') {
    return { collapse: false, errorKey: 'permHook.unavailable', doneReason: 'disconnected' }
  }
  return { collapse: false }
}

export function activeHeldPermissionRequests(
  reqs: readonly ConvoPermissionRequest[] | undefined | null,
  nowMs?: number,
  releasedIds?: ReadonlySet<string>,
): ConvoPermissionRequest[] {
  if (!reqs || reqs.length === 0) return []
  return reqs.filter((r) => isPermissionRequestHeld(r, nowMs, releasedIds))
}

export function mergeSubagentPermRequests(
  parentReqs: readonly ConvoPermissionRequest[] | undefined | null,
  subReqs: readonly ConvoPermissionRequest[] | undefined | null,
  agentId: string,
  releasedIds?: ReadonlySet<string>,
): ConvoPermissionRequest[] {
  const id = agentId.trim()
  if (!id) return []
  const seen = new Set<string>()
  const out: ConvoPermissionRequest[] = []
  for (const list of [parentReqs, subReqs]) {
    if (!list) continue
    for (const r of list) {
      if (!r || !r.id || r.agent_id !== id || seen.has(r.id)) continue
      if (!isPermissionRequestHeld(r, undefined, releasedIds)) continue
      seen.add(r.id)
      out.push(r)
    }
  }
  return out
}

// Screen-parsed card is suppressed only while at least one structured
// PermissionRequest hook is actively held (not released or expired).
export function shouldSuppressScreenCard(
  reqOrReqs: ConvoPermissionRequest | readonly ConvoPermissionRequest[] | undefined | null,
  nowMs?: number,
  releasedIds?: ReadonlySet<string>,
): boolean {
  if (!reqOrReqs) return false
  if (Array.isArray(reqOrReqs)) {
    return activeHeldPermissionRequests(reqOrReqs, nowMs, releasedIds).length > 0
  }
  return isPermissionRequestHeld(reqOrReqs as ConvoPermissionRequest, nowMs, releasedIds)
}

export function initialSubagentDeadlineMs(req: ConvoPermissionRequest, nowMs: number): number {
  if (typeof req.remaining_ms === 'number' && Number.isFinite(req.remaining_ms)) {
    return nowMs + Math.max(0, req.remaining_ms)
  }
  return req.expires_at_ms
}

export function remainingSubagentSeconds(deadlineMs: number, nowMs: number): number {
  if (!Number.isFinite(deadlineMs) || deadlineMs <= nowMs) return 0
  return Math.max(0, Math.ceil((deadlineMs - nowMs) / 1000))
}

export type PermHeadingI18nKey =
  | 'permHook.toolApproval'
  | 'permHook.subagentToolApproval'
  | 'permHook.subagentToolApprovalAnon'
  | 'permHook.subagentQuestion'
  | 'permHook.subagentQuestionAnon'

export type PermHeadingTranslate = (key: PermHeadingI18nKey, vars?: Record<string, string | number>) => string

export function formatPermissionCardHeading(
  req: ConvoPermissionRequest,
  toolHeading: string,
  isQuestion: boolean,
  translate: PermHeadingTranslate,
): string {
  if (isSubagentPermissionRequest(req)) {
    const agentType = (req.agent_type ?? '').trim()
    if (isQuestion) {
      return agentType
        ? translate('permHook.subagentQuestion', { agent_type: agentType })
        : translate('permHook.subagentQuestionAnon')
    }
    return agentType
      ? translate('permHook.subagentToolApproval', { agent_type: agentType, tool: toolHeading })
      : translate('permHook.subagentToolApprovalAnon', { tool: toolHeading })
  }
  if (isQuestion) return ''
  return translate('permHook.toolApproval', { tool: toolHeading })
}

// Map a Claude Code terminal prompt head ("Bash command", "Edit file", ...)
// to the tool name used in structured permission headings.
export function promptHeadToolName(head: string): string {
  const clean = head.replace(/:$/, '').trim()
  if (/^Bash command$/i.test(clean)) return 'Bash'
  if (/^Edit file$/i.test(clean)) return 'Edit'
  if (/^(?:Create|Write|Overwrite) file$/i.test(clean)) return 'Write'
  if (/^Read file$/i.test(clean)) return 'Read'
  if (/^Edit notebook$/i.test(clean)) return 'NotebookEdit'
  if (/^(?:Web )?fetch$/i.test(clean)) return 'WebFetch'
  if (/^Web search$/i.test(clean)) return 'WebSearch'
  return clean
}

// Attribution heading for a phase-1 screen card when promptBlock extracted a
// subagent name ("· from the <agent> agent"), using the same wording as the
// structured permission card.
export function formatScreenSubagentHeading(
  block: { head: string; agent?: string } | null | undefined,
  translate: PermHeadingTranslate,
): string {
  const agent = (block?.agent ?? '').trim()
  if (!block || !agent) return ''
  const tool = promptHeadToolName(block.head)
  return translate('permHook.subagentToolApproval', { agent_type: agent, tool })
}

// Parse AskUserQuestion tool_input into structured questions; returns null when
// the request is not a valid AskUserQuestion payload.
export function parseStructuredAskQuestions(req: ConvoPermissionRequest): StructuredAskQuestion[] | null {
  if (req.tool_name !== 'AskUserQuestion') return null
  const input = req.tool_input as { questions?: unknown } | null | undefined
  if (!input || typeof input !== 'object' || !Array.isArray(input.questions) || input.questions.length === 0) {
    return null
  }
  const out: StructuredAskQuestion[] = []
  for (const raw of input.questions) {
    if (!raw || typeof raw !== 'object') return null
    const q = raw as {
      header?: unknown
      question?: unknown
      multiSelect?: unknown
      options?: unknown
    }
    if (typeof q.question !== 'string' || !q.question.trim()) return null
    const opts: StructuredAskOption[] = []
    if (Array.isArray(q.options)) {
      for (const o of q.options) {
        if (!o || typeof o !== 'object') continue
        const item = o as { label?: unknown; description?: unknown; preview?: unknown }
        if (typeof item.label !== 'string' || !item.label.trim()) continue
        opts.push({
          label: item.label,
          ...(typeof item.description === 'string' && item.description ? { description: item.description } : {}),
          ...(typeof item.preview === 'string' && item.preview ? { preview: item.preview } : {}),
        })
      }
    }
    out.push({
      ...(typeof q.header === 'string' && q.header.trim() ? { header: q.header.trim() } : {}),
      question: q.question,
      multiSelect: Boolean(q.multiSelect),
      options: opts,
    })
  }
  return out.length > 0 ? out : null
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === 'object' && !Array.isArray(v)
}

function hasOwn(obj: Record<string, unknown>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(obj, key)
}

function exceedsDepth(v: unknown, maxDepth: number, depth = 0): boolean {
  if (depth > maxDepth) return true
  if (v === null || typeof v !== 'object') return false
  if (Array.isArray(v)) {
    for (const item of v) {
      if (exceedsDepth(item, maxDepth, depth + 1)) return true
    }
    return false
  }
  for (const key of Object.keys(v as Record<string, unknown>)) {
    if (exceedsDepth((v as Record<string, unknown>)[key], maxDepth, depth + 1)) return true
  }
  return false
}

function safeJSON(v: unknown): string {
  if (v === undefined) return ''
  try {
    return JSON.stringify(v, null, 2) ?? ''
  } catch {
    return String(v)
  }
}

function formatFieldValue(v: unknown, tr: PermApprovalTranslate): { text: string; code: boolean; isBoolean: boolean } {
  if (typeof v === 'boolean') {
    return { text: tr(v ? 'permHook.yes' : 'permHook.no'), code: false, isBoolean: true }
  }
  if (typeof v === 'string') {
    return { text: v, code: v.includes('\n'), isBoolean: false }
  }
  if (typeof v === 'number' || v === null) {
    return { text: String(v), code: true, isBoolean: false }
  }
  return { text: safeJSON(v), code: true, isBoolean: false }
}

function buildPreviewText(s: string, maxChars = COLLAPSE_PREVIEW_CHARS, maxLines = COLLAPSE_PREVIEW_LINES): string {
  const lines = s.split('\n')
  let out = lines.length > maxLines ? lines.slice(0, maxLines).join('\n') : s
  if (out.length > maxChars) {
    out = out.slice(0, maxChars)
  }
  return out + '\n…'
}

export function buildApprovalField(
  key: string,
  label: string,
  value: string,
  code = true,
  opts?: { isRawLabel?: boolean; isBoolean?: boolean },
): ToolApprovalField {
  const totalChars = value.length
  const totalLines = value === '' ? 0 : value.split('\n').length
  const collapsible = totalChars > COLLAPSE_PREVIEW_CHARS || totalLines > COLLAPSE_PREVIEW_LINES
  return {
    key,
    label,
    ...(opts?.isRawLabel ? { isRawLabel: true } : {}),
    ...(opts?.isBoolean ? { isBoolean: true } : {}),
    value,
    code,
    collapsible,
    preview: collapsible ? buildPreviewText(value) : value,
    totalChars,
    totalLines,
  }
}

function rawJsonFallback(toolName: string, rawJson: string): ToolApprovalView {
  return {
    toolName,
    heading: toolName,
    fields: rawJson ? [buildApprovalField('raw', 'JSON', rawJson, true, { isRawLabel: true })] : [],
    isRawJson: true,
    rawJson,
  }
}

interface OrderedFieldSpec {
  key: string
  labelKey?: PermFieldI18nKey
  code?: boolean
}

function pushOrderedFields(
  input: Record<string, unknown>,
  order: OrderedFieldSpec[],
  fields: ToolApprovalField[],
  consumed: Set<string>,
  tr: PermApprovalTranslate,
) {
  for (const spec of order) {
    if (!hasOwn(input, spec.key) || consumed.has(spec.key)) continue
    consumed.add(spec.key)
    const fmt = formatFieldValue(input[spec.key], tr)
    const label = spec.labelKey ? tr(spec.labelKey) : spec.key
    const isCode = fmt.isBoolean ? false : (spec.code ?? fmt.code)
    fields.push(
      buildApprovalField(spec.key, label, fmt.text, isCode, {
        isRawLabel: !spec.labelKey,
        isBoolean: fmt.isBoolean,
      }),
    )
  }
}

function pushRemainingFields(
  input: Record<string, unknown>,
  fields: ToolApprovalField[],
  consumed: Set<string>,
  tr: PermApprovalTranslate,
  keyPrefix = '',
  labelPrefix = '',
) {
  for (const key of Object.keys(input)) {
    if (consumed.has(key)) continue
    const fmt = formatFieldValue(input[key], tr)
    const fullKey = keyPrefix ? `${keyPrefix}.${key}` : key
    const label = labelPrefix ? `${labelPrefix} · ${key}` : key
    fields.push(
      buildApprovalField(fullKey, label, fmt.text, fmt.code, {
        isRawLabel: !labelPrefix,
        isBoolean: fmt.isBoolean,
      }),
    )
  }
}

function extractSubtitle(input: Record<string, unknown>, consumed: Set<string>): string | undefined {
  if (!hasOwn(input, 'description') || typeof input.description !== 'string') return undefined
  const desc = input.description
  if (!desc.trim() || desc.length > COLLAPSE_PREVIEW_CHARS || desc.includes('\n')) return undefined
  consumed.add('description')
  return desc
}

function finalizeToolView(
  toolName: string,
  heading: string,
  description: string | undefined,
  fields: ToolApprovalField[],
  rawJson: string,
): ToolApprovalView {
  const deduped = description ? fields.filter((f) => f.isBoolean || f.value !== description) : fields
  return { toolName, heading, description, fields: deduped, isRawJson: false, rawJson }
}

// Build a complete, faithful representation of a tool approval request.
// Every field Claude Code will act on is shown in full (never silently cut);
// long values start collapsed with an expand toggle. Unknown or deeply nested
// inputs fall back to the full collapsible raw JSON.
export function formatToolApprovalView(
  req: Pick<ConvoPermissionRequest, 'tool_name' | 'tool_input'>,
  tr?: PermApprovalTranslate,
): ToolApprovalView
export function formatToolApprovalView(
  toolName: string,
  toolInput: unknown,
  tr?: PermApprovalTranslate,
): ToolApprovalView
export function formatToolApprovalView(
  reqOrName: Pick<ConvoPermissionRequest, 'tool_name' | 'tool_input'> | string,
  inputOrTr?: unknown,
  maybeTr?: PermApprovalTranslate,
): ToolApprovalView {
  const toolName = typeof reqOrName === 'string' ? reqOrName : reqOrName.tool_name
  const toolInput = typeof reqOrName === 'string' ? inputOrTr : reqOrName.tool_input
  const tr: PermApprovalTranslate =
    typeof reqOrName === 'string'
      ? (typeof maybeTr === 'function' ? maybeTr : defaultTranslate)
      : (typeof inputOrTr === 'function' ? (inputOrTr as PermApprovalTranslate) : defaultTranslate)
  const rawJson = safeJSON(toolInput)
  const isAgyMcpWrapper = toolName === 'call_mcp_tool' || (isPlainObject(toolInput) && toolInput._agy_mcp === true)
  const isNativeMcp = !isAgyMcpWrapper && toolName.startsWith('mcp__')
  if ((isAgyMcpWrapper || isNativeMcp) && (isPlainObject(toolInput) || toolInput == null)) {
    const inputObj: Record<string, unknown> = isPlainObject(toolInput) ? toolInput : {}
    let parsedServer = ''
    let parsedTool = ''
    if (toolName.startsWith('mcp__')) {
      const rest = toolName.slice(5)
      const sep = rest.indexOf('__')
      parsedServer = sep > 0 ? rest.slice(0, sep) : ''
      parsedTool = sep > 0 ? rest.slice(sep + 2) : rest
    }
    const mcpFields: ToolApprovalField[] = []
    if (isAgyMcpWrapper) {
      const cleanRawObj: Record<string, unknown> = { ...inputObj }
      delete cleanRawObj._agy_mcp
      const cleanRawJson = safeJSON(cleanRawObj)
      const serverVal =
        typeof inputObj.server_name === 'string' && inputObj.server_name.trim()
          ? inputObj.server_name.trim()
          : parsedServer
      const toolVal =
        typeof inputObj.tool_name === 'string' && inputObj.tool_name.trim()
          ? inputObj.tool_name.trim()
          : parsedTool
      const mcpConsumed = new Set<string>(['_agy_mcp'])
      if (typeof inputObj.server_name === 'string') mcpConsumed.add('server_name')
      if (typeof inputObj.tool_name === 'string') mcpConsumed.add('tool_name')
      const description = extractSubtitle(inputObj, mcpConsumed)
      if (serverVal) mcpFields.push(buildApprovalField('mcp_server', tr('permHook.field.mcp_server'), serverVal, true))
      if (toolVal) mcpFields.push(buildApprovalField('mcp_tool', tr('permHook.field.mcp_tool'), toolVal, true))
      if (hasOwn(inputObj, 'arguments')) {
        mcpConsumed.add('arguments')
        const args = inputObj.arguments
        if (isPlainObject(args)) {
          if (Object.keys(args).length === 0) {
            mcpFields.push(buildApprovalField('arguments', tr('permHook.field.arguments'), '{}', true))
          } else if (!exceedsDepth(args, MAX_STRUCTURED_DEPTH)) {
            pushRemainingFields(args, mcpFields, new Set<string>(), tr)
          } else {
            mcpFields.push(buildApprovalField('arguments', tr('permHook.field.arguments'), safeJSON(args), true))
          }
        } else {
          const fmt = formatFieldValue(args, tr)
          mcpFields.push(
            buildApprovalField('arguments', tr('permHook.field.arguments'), fmt.text, true, {
              isBoolean: fmt.isBoolean,
            }),
          )
        }
        pushRemainingFields(inputObj, mcpFields, mcpConsumed, tr)
      } else {
        const before = mcpFields.length
        pushRemainingFields(inputObj, mcpFields, mcpConsumed, tr)
        if (mcpFields.length === before && Object.keys(cleanRawObj).length === 0) {
          mcpFields.push(buildApprovalField('arguments', tr('permHook.field.arguments'), '{}', true))
        }
      }
      return finalizeToolView(toolName, toolName, description, mcpFields, cleanRawJson)
    }
    // Native mcp__<server>__<tool> (e.g. Claude Code PermissionRequest hook):
    // derive identity strictly from toolName and preserve every business key losslessly.
    if (parsedServer) mcpFields.push(buildApprovalField('mcp_server', tr('permHook.field.mcp_server'), parsedServer, true))
    if (parsedTool) mcpFields.push(buildApprovalField('mcp_tool', tr('permHook.field.mcp_tool'), parsedTool, true))
    const inputKeys = Object.keys(inputObj)
    if (inputKeys.length === 0) {
      mcpFields.push(buildApprovalField('arguments', tr('permHook.field.arguments'), '{}', true))
    } else if (exceedsDepth(inputObj, MAX_STRUCTURED_DEPTH)) {
      mcpFields.push(buildApprovalField('arguments', tr('permHook.field.arguments'), rawJson, true))
    } else {
      pushRemainingFields(inputObj, mcpFields, new Set<string>(), tr)
    }
    return finalizeToolView(toolName, toolName, undefined, mcpFields, rawJson)
  }
  if (!isPlainObject(toolInput)) {
    return rawJsonFallback(toolName, rawJson)
  }
  const input = toolInput
  const keys = Object.keys(input)
  if (keys.length === 0) {
    return rawJsonFallback(toolName, rawJson)
  }

  const fields: ToolApprovalField[] = []
  const consumed = new Set<string>()

  switch (toolName) {
    case 'Bash':
    case 'run_command': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'command', labelKey: 'permHook.field.command', code: true },
          { key: 'cwd', labelKey: 'permHook.field.cwd', code: true },
          { key: 'bypass_sandbox', labelKey: 'permHook.field.bypass_sandbox' },
          { key: 'description', labelKey: 'permHook.field.description', code: false },
          { key: 'timeout', labelKey: 'permHook.field.timeout', code: true },
          { key: 'run_in_background', labelKey: 'permHook.field.run_in_background' },
          { key: 'dangerouslyDisableSandbox', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, toolName, description, fields, rawJson)
    }

    case 'exec': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'command', labelKey: 'permHook.field.command', code: true },
          { key: 'cwd', labelKey: 'permHook.field.cwd', code: true },
          { key: 'bypass_sandbox', labelKey: 'permHook.field.bypass_sandbox' },
          { key: 'description', labelKey: 'permHook.field.description', code: false },
          { key: 'timeout', labelKey: 'permHook.field.timeout', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'exec', description, fields, rawJson)
    }

    case 'Edit':
    case 'edit_file': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'file_path', labelKey: 'permHook.field.file_path', code: true },
          { key: 'edit_mode', labelKey: 'permHook.field.edit_mode', code: true },
          { key: 'replace_all', labelKey: 'permHook.field.replace_all' },
          { key: 'old_string', labelKey: 'permHook.field.old_string', code: true },
          { key: 'new_string', labelKey: 'permHook.field.new_string', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, toolName, description, fields, rawJson)
    }

    case 'Write':
    case 'write_file': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'file_path', labelKey: 'permHook.field.file_path', code: true },
          { key: 'edit_mode', labelKey: 'permHook.field.edit_mode', code: true },
          { key: 'content', labelKey: 'permHook.field.content', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, toolName, description, fields, rawJson)
    }

    case 'MultiEdit':
    case 'multi_edit': {
      if (hasOwn(input, 'edits') && !Array.isArray(input.edits)) {
        return rawJsonFallback(toolName, rawJson)
      }
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'file_path', labelKey: 'permHook.field.file_path', code: true },
          { key: 'edit_mode', labelKey: 'permHook.field.edit_mode', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      if (hasOwn(input, 'edits') && Array.isArray(input.edits)) {
        consumed.add('edits')
        const edits = input.edits
        const editsLabel = tr('permHook.field.edits')
        if (edits.length === 0) {
          fields.push(buildApprovalField('edits', editsLabel, '[]', true))
        } else {
          for (let i = 0; i < edits.length; i++) {
            const item = edits[i]
            const prefix = `edits[${i + 1}]`
            const labelPrefix = `${editsLabel} #${i + 1}`
            if (!isPlainObject(item)) {
              fields.push(buildApprovalField(prefix, labelPrefix, safeJSON(item), true))
              continue
            }
            const itemConsumed = new Set<string>()
            for (const subKey of ['replace_all', 'old_string', 'new_string'] as const) {
              if (!hasOwn(item, subKey)) continue
              itemConsumed.add(subKey)
              const fmt = formatFieldValue(item[subKey], tr)
              const subLabel = tr(MULTI_EDIT_SUB_LABELS[subKey])
              fields.push(
                buildApprovalField(`${prefix}.${subKey}`, `${labelPrefix} · ${subLabel}`, fmt.text, !fmt.isBoolean, {
                  isBoolean: fmt.isBoolean,
                }),
              )
            }
            pushRemainingFields(item, fields, itemConsumed, tr, prefix, labelPrefix)
          }
        }
      }
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, toolName, description, fields, rawJson)
    }

    case 'NotebookEdit': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'notebook_path', labelKey: 'permHook.field.notebook_path', code: true },
          { key: 'file_path', labelKey: 'permHook.field.file_path', code: true },
          { key: 'cell_id', labelKey: 'permHook.field.cell_id', code: true },
          { key: 'cell_number', code: true },
          { key: 'cell_type', code: true },
          { key: 'edit_mode', labelKey: 'permHook.field.edit_mode', code: true },
          { key: 'new_source', labelKey: 'permHook.field.new_source', code: true },
          { key: 'old_string', labelKey: 'permHook.field.old_string', code: true },
          { key: 'new_string', labelKey: 'permHook.field.new_string', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'NotebookEdit', description, fields, rawJson)
    }

    case 'Read': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'file_path', labelKey: 'permHook.field.file_path', code: true },
          { key: 'offset', code: true },
          { key: 'limit', code: true },
          { key: 'pages', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'Read', description, fields, rawJson)
    }

    case 'WebFetch': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'url', labelKey: 'permHook.field.url', code: true },
          { key: 'prompt', labelKey: 'permHook.field.prompt', code: false },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'WebFetch', description, fields, rawJson)
    }

    case 'WebSearch': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'query', labelKey: 'permHook.field.query', code: false },
          { key: 'allowed_domains', code: true },
          { key: 'blocked_domains', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'WebSearch', description, fields, rawJson)
    }

    case 'Glob': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'pattern', labelKey: 'permHook.field.pattern', code: true },
          { key: 'path', labelKey: 'permHook.field.path', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'Glob', description, fields, rawJson)
    }

    case 'Grep': {
      const description = extractSubtitle(input, consumed)
      pushOrderedFields(
        input,
        [
          { key: 'pattern', labelKey: 'permHook.field.pattern', code: true },
          { key: 'path', labelKey: 'permHook.field.path', code: true },
        ],
        fields,
        consumed,
        tr,
      )
      pushRemainingFields(input, fields, consumed, tr)
      return finalizeToolView(toolName, 'Grep', description, fields, rawJson)
    }

    default: {
      // Unknown tools (including huge or deeply nested inputs): show full
      // collapsible raw JSON rather than summarizing.
      if (exceedsDepth(input, MAX_STRUCTURED_DEPTH) || keys.length > 0) {
        return rawJsonFallback(toolName, rawJson)
      }
      return rawJsonFallback(toolName, rawJson)
    }
  }
}

export interface AgyActiveAskResult {
  ask: ConvoAsk
  index: number
  total: number
}

const AGY_OPTION_START_RE = /^[ \t│┃║|]*(?:(?:[>❯›●◉][ \t]*)?\d+[.)][ \t]|Your answer:)/i
const AGY_QUESTION_HDR_RE = /^[ \t│┃║|]*(?:─+[ \t]+)?Question[ \t]+(\d+)\s*\/\s*(\d+)(?:[ \t]+─+|[ \t]*:(?:[ \t].*)?)?[ \t│┃║|]*$/i

// Resolve the active question from AGY log_asks strictly from structural
// Question N/M header lines above numbered options in activePromptLines (never
// full scrollback or option labels) and/or server-verified question index.
// Fails closed (returns null) when multi-question log_asks cannot be matched
// unambiguously to the active prompt on screen.
export function resolveAgyActiveAsk(
  screen: {
    text?: string
    log_asks?: ConvoAsk[]
    log_question_cur?: number
    log_question_total?: number
  } | null | undefined,
  activePromptLines: readonly string[],
): AgyActiveAskResult | null {
  const asks = screen?.log_asks
  if (!Array.isArray(asks) || asks.length === 0) return null

  let parsedCur = 0
  let parsedTotal = 0
  for (const line of activePromptLines) {
    if (AGY_OPTION_START_RE.test(line)) break
    const m = AGY_QUESTION_HDR_RE.exec(line)
    if (m) {
      const c = Number(m[1])
      const tot = Number(m[2])
      if (Number.isInteger(c) && Number.isInteger(tot) && c > 0 && tot > 0) {
        parsedCur = c
        parsedTotal = tot
      }
    }
  }

  const hasBackend =
    typeof screen?.log_question_cur === 'number' &&
    Number.isInteger(screen.log_question_cur) &&
    screen.log_question_cur > 0 &&
    typeof screen?.log_question_total === 'number' &&
    Number.isInteger(screen.log_question_total) &&
    screen.log_question_total > 0

  const cur = hasBackend ? screen!.log_question_cur! : parsedCur
  const total = hasBackend ? screen!.log_question_total! : parsedTotal

  if (asks.length === 1) {
    if (total > 1 || cur > 1) return null
    return { ask: asks[0], index: 0, total: 1 }
  }

  if (total !== asks.length || cur < 1 || cur > asks.length) return null
  if (hasBackend && parsedTotal > 0 && (parsedTotal !== total || parsedCur !== cur)) return null
  return { ask: asks[cur - 1], index: cur - 1, total: asks.length }
}

const AGY_FILE_TOOLS =
  /^(?:Write|Edit|MultiEdit|Read|NotebookEdit|write_file|edit_file|multi_edit|read_file|replace_file_content|multi_replace_file_content)$/i
const AGY_NON_TARGET_KEYS = new Set([
  'cwd',
  'description',
  'bypass_sandbox',
  'run_in_background',
  'edit_mode',
  'mcp_server',
  'mcp_tool',
])

export function hasAgyPrimaryTargetField(view: ToolApprovalView | null | undefined): boolean {
  return Boolean(view && view.fields.some((f) => !AGY_NON_TARGET_KEYS.has(f.key)))
}

export function enrichAgyAskOptions<T extends { label: string; desc?: string }>(
  activeOpts: T[],
  agyAskInfo: AgyActiveAskResult | null,
): T[] {
  const askOpts = agyAskInfo?.ask.options
  if (!askOpts?.length) return activeOpts
  const stripOpt = (s: string) => s.replace(/^\[[ ✔✓xX]\]\s+/, '').trim()
  const matchOpt = (optLabel: string, askOptLabel: string) => {
    const a = stripOpt(optLabel).toLowerCase()
    const b = askOptLabel.trim().toLowerCase()
    if (!a || !b) return false
    if (a === b) return true
    const p = a.replace(/(?:\.\.\.|…)+$/, '').trim()
    return p.length >= 2 && (a.endsWith('…') || a.endsWith('...')) && b.startsWith(p)
  }
  return activeOpts.map((o, i) => {
    const atI = askOpts[i]
    const matched = (atI && matchOpt(o.label, atI.label) ? atI : null) ?? askOpts.find((c) => matchOpt(o.label, c.label))
    if (!matched?.description) return o
    if (!o.desc || o.desc.endsWith('…') || o.desc.endsWith('...') || matched.description.length > o.desc.length) {
      return { ...o, desc: matched.description }
    }
    return o
  })
}

export function resolveAgyStructuredState(
  agent: string | undefined,
  screen: {
    text?: string
    instance_id?: string
    log_tool_name?: string
    log_command?: string
    log_command_kind?: string
    log_cwd?: string
    log_bypass_sandbox?: boolean
    log_tool_input?: Record<string, unknown>
    log_tool_input_truncated?: boolean
    log_asks?: ConvoAsk[]
    log_question_cur?: number
    log_question_total?: number
  } | null | undefined,
  promptLines: readonly string[],
  hasBlockLines: boolean,
  tr: PermApprovalTranslate,
) {
  const agyBound = agent === 'agy' && Boolean(screen?.instance_id)
  const agyLogAsks = agyBound && Array.isArray(screen?.log_asks) && screen.log_asks.length > 0 ? screen.log_asks : null
  const agyAskInfo = agyLogAsks && screen ? resolveAgyActiveAsk(screen, promptLines) : null
  const agyHasToolPayload =
    agyBound &&
    !agyLogAsks &&
    (isPlainObject(screen?.log_tool_input) || screen?.log_tool_input_truncated === true)
  const agyToolInput = agyHasToolPayload && screen ? resolveEffectiveAgyToolInput(screen) : null
  const agyToolView = agyToolInput ? formatToolApprovalView(screen?.log_tool_name || 'tool', agyToolInput, tr) : null
  const agyVisibleFields = agyToolView
    ? agyToolView.fields.filter((f) => !(screen?.log_bypass_sandbox && f.key === 'bypass_sandbox'))
    : []
  const agyTruncatedTargetless =
    agyBound &&
    !agyLogAsks &&
    screen?.log_tool_input_truncated === true &&
    !hasAgyPrimaryTargetField(agyToolView) &&
    !hasBlockLines
  return {
    agyAskInfo,
    agyHasToolPayload,
    agyToolView,
    agyVisibleFields,
    agyTruncatedTargetless,
    hasAgyStructured: Boolean(agyHasToolPayload || agyAskInfo),
  }
}

// Resolve effective structured tool input for an AGY prompt: merges top-level
// log_cwd into log_tool_input, backfills missing command/file_path from
// log_command on compact/truncated payloads, and synthesizes target fields when
// log_tool_input was omitted due to >64 KiB truncation.
export function resolveEffectiveAgyToolInput(
  screen: {
    log_tool_name?: string
    log_command?: string
    log_command_kind?: string
    log_cwd?: string
    log_tool_input?: Record<string, unknown>
    log_tool_input_truncated?: boolean
  } | null | undefined,
): Record<string, unknown> | null {
  if (!screen) return null
  const cwd = typeof screen.log_cwd === 'string' && screen.log_cwd.trim() ? screen.log_cwd.trim() : ''
  const cmd = typeof screen.log_command === 'string' ? screen.log_command.trim() : ''
  const toolName = typeof screen.log_tool_name === 'string' ? screen.log_tool_name.trim() : ''
  const isMcp = toolName === 'call_mcp_tool' || toolName.startsWith('mcp__')
  const isFile =
    screen.log_command_kind === 'file' ||
    screen.log_command_kind === 'edit' ||
    screen.log_command_kind === 'write' ||
    (!!toolName && AGY_FILE_TOOLS.test(toolName))

  if (isPlainObject(screen.log_tool_input)) {
    const merged: Record<string, unknown> = { ...screen.log_tool_input }
    if (cwd && !hasOwn(merged, 'cwd')) merged.cwd = cwd
    if (cmd && !isMcp) {
      if (isFile) {
        if (!hasOwn(merged, 'file_path') || typeof merged.file_path !== 'string' || !merged.file_path.trim()) {
          merged.file_path = cmd
        }
      } else if (
        (screen.log_command_kind === 'command' ||
          screen.log_tool_input_truncated === true ||
          /^(?:Bash|run_command|exec)$/i.test(toolName)) &&
        (!hasOwn(merged, 'command') || typeof merged.command !== 'string' || !merged.command.trim())
      ) {
        merged.command = cmd
      }
    }
    return merged
  }
  if (screen.log_tool_input_truncated === true) {
    const synthesized: Record<string, unknown> = {}
    if (cmd && !isMcp) {
      if (isFile) synthesized.file_path = cmd
      else synthesized.command = cmd
    }
    if (cwd) synthesized.cwd = cwd
    if (Object.keys(synthesized).length > 0) return synthesized
  }
  return null
}

export function createQuestionDrafts(): Map<number, QuestionAnswerDraft> {
  return new Map<number, QuestionAnswerDraft>()
}

export function getQuestionDraft(drafts: QuestionDrafts, index: number): QuestionAnswerDraft {
  const existing = drafts.get(index)
  if (!existing || !Array.isArray(existing.selected) || typeof existing.text !== 'string') {
    return { selected: [], text: '' }
  }
  return existing
}

export function setQuestionDraft(
  drafts: QuestionDrafts,
  index: number,
  next: QuestionAnswerDraft,
): Map<number, QuestionAnswerDraft> {
  const copy = new Map<number, QuestionAnswerDraft>(drafts)
  copy.set(index, next)
  return copy
}

// Live-sync edits in a custom answer box back into question drafts so modifying
// a previously confirmed custom answer never submits stale text on tab switch or submit.
export function updateQuestionCustomDraft(
  drafts: QuestionDrafts,
  index: number,
  rawText: string,
  multiSelect: boolean,
): Map<number, QuestionAnswerDraft> {
  const cur = getQuestionDraft(drafts, index)
  const trimmed = rawText.trim()
  if (multiSelect) {
    return setQuestionDraft(drafts, index, { ...cur, text: rawText })
  }
  if (trimmed) {
    return setQuestionDraft(drafts, index, { selected: [], text: rawText })
  }
  return setQuestionDraft(drafts, index, { selected: cur.selected, text: '' })
}

export const MAX_OWN_ANSWER_RUNES = 1000
export const MAX_SECRET_ANSWER_RUNES = 4000

export interface QuestionDraftValidationError {
  index: number
  reason: 'too_long'
}

// Validate every question's custom input against the same rune-length cap
// enforced by the single-question button (OwnBox: 1000 runes; Codex secret
// password input: 4000 runes) before total submission.
export function findInvalidQuestionCustomDraft(
  questions: readonly { question?: string; header?: string; isSecret?: boolean }[],
  drafts: QuestionDrafts,
): QuestionDraftValidationError | null {
  for (let i = 0; i < questions.length; i++) {
    const text = getQuestionDraft(drafts, i).text
    if (!text.trim()) continue
    const maxRunes = questions[i]?.isSecret ? MAX_SECRET_ANSWER_RUNES : MAX_OWN_ANSWER_RUNES
    if ([...text].length > maxRunes) {
      return { index: i, reason: 'too_long' }
    }
  }
  return null
}

export function isQuestionAnswered(q: StructuredAskQuestion, draft: QuestionAnswerDraft | undefined): boolean {
  if (!draft || typeof draft.text !== 'string' || !Array.isArray(draft.selected)) return false
  const text = draft.text.trim()
  if (q.multiSelect) {
    return draft.selected.length > 0 || text.length > 0
  }
  return draft.selected.length === 1 || text.length > 0
}

export function areAllQuestionsAnswered(
  questions: StructuredAskQuestion[],
  drafts: QuestionDrafts,
): boolean {
  return questions.length > 0 && questions.every((q, i) => isQuestionAnswered(q, drafts.get(i)))
}

export type AskGuidanceI18nKey =
  | 'ask.nth'
  | 'ask.nextQuestion'
  | 'ask.progressRemaining'
  | 'ask.progressDone'
  | 'ask.listSep'
  | 'ask.pickAtLeastOne'
  | 'ask.goOn'
  | 'permHook.submitAnswers'

export type AskGuidanceTranslate = (key: AskGuidanceI18nKey, vars?: Record<string, string | number>) => string

export interface QuestionLike {
  header?: string
  multiSelect?: boolean
}

export interface MultiQuestionProgress {
  answeredCount: number
  total: number
  unansweredIndices: number[]
  /** Next unanswered question other than currentIndex (searching forward, then wrapping around from 0); -1 if none. */
  nextUnansweredIndex: number
  allReady: boolean
}

export interface QuestionActionView {
  /** 'next' jumps to targetIndex; 'submit' submits answers. */
  kind: 'next' | 'submit'
  /** Tab index to jump to when kind === 'next', else -1. */
  targetIndex: number
  label: string
  /** True when the button should be disabled (aside from busy/expired). */
  disabledWhenIdle: boolean
  /** Progress or hint text shown next to the action buttons (empty when none). */
  hint: string
  /** True when all questions are answered. */
  complete: boolean
}

export function questionTabLabel(
  q: Pick<QuestionLike, 'header'>,
  index: number,
  translate: (key: 'ask.nth', vars?: Record<string, string | number>) => string,
): string {
  const header = q.header?.trim()
  return header || translate('ask.nth', { n: index + 1 })
}

export function findNextUnansweredQuestion(
  total: number,
  currentIndex: number,
  isAnswered: (index: number) => boolean,
): number {
  if (total <= 0) return -1
  const start = Math.max(0, Math.min(currentIndex, total - 1))
  for (let i = start + 1; i < total; i++) {
    if (!isAnswered(i)) return i
  }
  for (let i = 0; i < start; i++) {
    if (!isAnswered(i)) return i
  }
  return -1
}

export function computeQuestionProgress(
  questions: readonly QuestionLike[],
  currentIndex: number,
  isAnswered: (index: number) => boolean,
): MultiQuestionProgress {
  const total = questions.length
  const unansweredIndices: number[] = []
  for (let i = 0; i < total; i++) {
    if (!isAnswered(i)) unansweredIndices.push(i)
  }
  const answeredCount = total - unansweredIndices.length
  const nextUnansweredIndex = findNextUnansweredQuestion(total, currentIndex, isAnswered)
  return {
    answeredCount,
    total,
    unansweredIndices,
    nextUnansweredIndex,
    allReady: total > 0 && unansweredIndices.length === 0,
  }
}

export function buildQuestionActionView(
  questions: readonly QuestionLike[],
  currentIndex: number,
  isAnswered: (index: number) => boolean,
  translate: AskGuidanceTranslate,
): QuestionActionView {
  const multiQuestion = questions.length > 1
  const safeIdx = Math.max(0, Math.min(currentIndex, Math.max(0, questions.length - 1)))
  const progress = computeQuestionProgress(questions, safeIdx, isAnswered)

  if (!multiQuestion) {
    const ready = progress.allReady
    const curMulti = Boolean(questions[0]?.multiSelect)
    return {
      kind: 'submit',
      targetIndex: -1,
      label: curMulti ? translate('ask.goOn') : translate('permHook.submitAnswers'),
      disabledWhenIdle: !ready,
      hint: curMulti && !ready ? translate('ask.pickAtLeastOne') : '',
      complete: ready,
    }
  }

  const sep = translate('ask.listSep')
  const hint = progress.allReady
    ? translate('ask.progressDone', { total: progress.total })
    : translate('ask.progressRemaining', {
        done: progress.answeredCount,
        total: progress.total,
        missing: progress.unansweredIndices.map((i) => questionTabLabel(questions[i], i, translate)).join(sep),
      })

  if (progress.allReady) {
    return {
      kind: 'submit',
      targetIndex: -1,
      label: translate('permHook.submitAnswers'),
      disabledWhenIdle: false,
      hint,
      complete: true,
    }
  }

  if (progress.nextUnansweredIndex >= 0) {
    const nextHeader = questionTabLabel(questions[progress.nextUnansweredIndex], progress.nextUnansweredIndex, translate)
    return {
      kind: 'next',
      targetIndex: progress.nextUnansweredIndex,
      label: translate('ask.nextQuestion', { header: nextHeader }),
      disabledWhenIdle: false,
      hint,
      complete: false,
    }
  }

  return {
    kind: 'submit',
    targetIndex: -1,
    label: translate('permHook.submitAnswers'),
    disabledWhenIdle: true,
    hint,
    complete: false,
  }
}

export function buildQuestionAnswersPayload(
  questions: StructuredAskQuestion[],
  drafts: QuestionDrafts,
): PermissionQuestionAnswerPayload[] {
  return questions.map((q, i) => {
    const d = getQuestionDraft(drafts, i)
    const text = d.text.trim()
    if (q.multiSelect) {
      return {
        index: i,
        question: q.question,
        ...(d.selected.length > 0 ? { selected: d.selected } : {}),
        ...(text ? { text } : {}),
      }
    }
    if (text) {
      return { index: i, question: q.question, text }
    }
    return {
      index: i,
      question: q.question,
      selected: d.selected.slice(0, 1),
    }
  })
}

export type PermissionOutcomeDisplayKind =
  | 'answered_here'
  | 'answered_terminal'
  | 'moved_to_terminal'
  | 'fallback_timeout'
  | 'fallback_released'
  | 'fallback_disconnected'

export function classifyPermissionOutcome(outcome: ConvoPermissionOutcome | undefined | null): PermissionOutcomeDisplayKind | null {
  if (!outcome || !outcome.reason) return null
  switch (outcome.reason) {
    case 'corral':
      return 'answered_here'
    case 'terminal':
      return 'answered_terminal'
    case 'to_terminal':
      return 'moved_to_terminal'
    case 'timeout':
      return 'fallback_timeout'
    case 'disconnected':
      return 'fallback_disconnected'
    case 'closed':
    case 'shutdown':
      return 'fallback_released'
    default:
      return 'fallback_released'
  }
}

export function isFallbackOutcome(outcome: ConvoPermissionOutcome | undefined | null): boolean {
  const kind = classifyPermissionOutcome(outcome)
  return kind === 'moved_to_terminal' || kind === 'fallback_timeout' || kind === 'fallback_released' || kind === 'fallback_disconnected'
}

export const PERM_OUTCOME_TTL_MS = 25_000

export interface StructuredCardCtx {
  sessionId: string
  pane?: string
  agentSession?: string
  requestId: string
}

export function sameStructuredSessionCtx(
  a: { sessionId: string; pane?: string; agentSession?: string },
  b: { sessionId: string; pane?: string; agentSession?: string },
): boolean {
  return (
    a.sessionId === b.sessionId &&
    (a.pane ?? '') === (b.pane ?? '') &&
    (a.agentSession ?? '') === (b.agentSession ?? '')
  )
}

export function sameStructuredCardCtx(a: StructuredCardCtx, b: StructuredCardCtx): boolean {
  return sameStructuredSessionCtx(a, b) && a.requestId === b.requestId
}

export function latestConvoEntryMs(entries: readonly { ts?: string; gone?: boolean }[] | undefined): number {
  if (!entries || entries.length === 0) return 0
  let maxMs = 0
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (!e || e.gone || !e.ts) continue
    const ms = Date.parse(e.ts)
    if (Number.isFinite(ms) && ms > maxMs) {
      maxMs = ms
    }
  }
  return maxMs
}

export interface OutcomeFreshnessOpts {
  nowMs: number
  latestEntryMs?: number
  agentRunning?: boolean
  ttlMs?: number
}

export function isPermissionOutcomeActive(
  outcome: ConvoPermissionOutcome | undefined | null,
  opts: OutcomeFreshnessOpts,
): boolean {
  if (!outcome || !outcome.reason) return false
  const ttl = opts.ttlMs ?? PERM_OUTCOME_TTL_MS
  if (outcome.at_ms > 0) {
    if (opts.nowMs - outcome.at_ms >= ttl) return false
    if ((opts.latestEntryMs ?? 0) > outcome.at_ms) return false
  }
  if (opts.agentRunning) return false
  return true
}

const MAX_DISMISSED_OUTCOME_SCOPES = 256
const MAX_DISMISSED_OUTCOMES_PER_SCOPE = 64
const MAX_SETTLED_PERM_DEADLINES = 256
const dismissedOutcomesByScope = new Map<string, Set<string>>()
const activePermSubmitCounts = new Map<string, number>()
const activePermSubmitListeners = new Map<string, Set<() => void>>()
const settledPermDeadlines = new Set<string>()

export function structuredPermSubmitKey(sessionId: string, requestId: string): string {
  if (!requestId) return ''
  return `${sessionId || ''}\0${requestId}`
}

function notifyPermSubmitKey(key: string): void {
  const listeners = activePermSubmitListeners.get(key)
  if (!listeners || listeners.size === 0) return
  for (const fn of [...listeners]) {
    try {
      fn()
    } catch {
      // ignore subscriber errors
    }
  }
}

export function isStructuredPermSubmitting(key: string): boolean {
  if (!key) return false
  return (activePermSubmitCounts.get(key) ?? 0) > 0
}

export function beginStructuredPermSubmit(key: string): () => void {
  if (!key) return () => {}
  let released = false
  const prev = activePermSubmitCounts.get(key) ?? 0
  activePermSubmitCounts.set(key, prev + 1)
  if (prev === 0) notifyPermSubmitKey(key)
  return () => {
    if (released) return
    released = true
    const cur = activePermSubmitCounts.get(key) ?? 0
    if (cur <= 1) {
      activePermSubmitCounts.delete(key)
      if (cur > 0) notifyPermSubmitKey(key)
    } else {
      activePermSubmitCounts.set(key, cur - 1)
    }
  }
}

export function subscribeStructuredPermSubmitting(key: string, listener: () => void): () => void {
  if (!key) return () => {}
  let set = activePermSubmitListeners.get(key)
  if (!set) {
    set = new Set()
    activePermSubmitListeners.set(key, set)
  }
  set.add(listener)
  return () => {
    const cur = activePermSubmitListeners.get(key)
    if (!cur) return
    cur.delete(listener)
    if (cur.size === 0) activePermSubmitListeners.delete(key)
  }
}

export function clearStructuredPermSubmitting(): void {
  settledPermDeadlines.clear()
  if (activePermSubmitCounts.size === 0) return
  const keys = [...activePermSubmitCounts.keys()]
  activePermSubmitCounts.clear()
  for (const key of keys) notifyPermSubmitKey(key)
}

function deadlineSettleKey(submitKey: string, deadlineMs: number): string {
  if (!submitKey || deadlineMs <= 0) return ''
  return `${submitKey}\0${deadlineMs}`
}

export function settleStructuredPermDeadline(submitKey: string, deadlineMs: number): void {
  const dk = deadlineSettleKey(submitKey, deadlineMs)
  if (!dk) return
  settledPermDeadlines.add(dk)
  if (settledPermDeadlines.size > MAX_SETTLED_PERM_DEADLINES) {
    const oldest = settledPermDeadlines.values().next().value
    if (oldest !== undefined) settledPermDeadlines.delete(oldest)
  }
}

export function claimStructuredPermTimeout(submitKey: string, deadlineMs: number): boolean {
  const dk = deadlineSettleKey(submitKey, deadlineMs)
  if (!dk) return true
  if (settledPermDeadlines.has(dk)) return false
  settleStructuredPermDeadline(submitKey, deadlineMs)
  return true
}

function scopeDismissedSet(scopeKey: string): Set<string> {
  const existing = dismissedOutcomesByScope.get(scopeKey)
  if (existing) {
    // Refresh insertion order for bounded LRU eviction.
    dismissedOutcomesByScope.delete(scopeKey)
    dismissedOutcomesByScope.set(scopeKey, existing)
    return existing
  }
  const created = new Set<string>()
  dismissedOutcomesByScope.set(scopeKey, created)
  if (dismissedOutcomesByScope.size > MAX_DISMISSED_OUTCOME_SCOPES) {
    const oldestScope = dismissedOutcomesByScope.keys().next().value
    if (oldestScope !== undefined) dismissedOutcomesByScope.delete(oldestScope)
  }
  return created
}

export function clearDismissedPermissionOutcomes(): void {
  dismissedOutcomesByScope.clear()
  clearStructuredPermSubmitting()
}

export function carryDismissedPermissionOutcomes(fromScope: string, toScope: string): void {
  if (!fromScope || !toScope || fromScope === toScope) return
  const src = dismissedOutcomesByScope.get(fromScope)
  if (!src || src.size === 0) return
  const dst = scopeDismissedSet(toScope)
  if (dst.size >= MAX_DISMISSED_OUTCOMES_PER_SCOPE) return
  const existing = [...dst]
  const missingFromSrc: string[] = []
  for (const key of src) {
    if (!dst.has(key)) missingFromSrc.push(key)
  }
  if (missingFromSrc.length === 0) return
  const keepFromSrc = Math.max(0, MAX_DISMISSED_OUTCOMES_PER_SCOPE - existing.length)
  const carried = keepFromSrc > 0 ? missingFromSrc.slice(-keepFromSrc) : []
  dst.clear()
  for (const key of carried) dst.add(key)
  for (const key of existing) dst.add(key)
}

export function permissionOutcomeKey(
  outcome: Pick<ConvoPermissionOutcome, 'id' | 'at_ms'> | undefined | null,
): string {
  if (!outcome || !outcome.id) return ''
  return `${outcome.id}:${outcome.at_ms || 0}`
}

export function resolveActivePermissionOutcome(
  prev: ConvoPermissionOutcome | undefined,
  incoming: ConvoPermissionOutcome | undefined,
  opts: OutcomeFreshnessOpts,
  dismissedOrScope?: Set<string> | string,
): ConvoPermissionOutcome | undefined {
  if (!incoming) return undefined
  const dismissed =
    typeof dismissedOrScope === 'string'
      ? dismissedOrScope
        ? scopeDismissedSet(dismissedOrScope)
        : undefined
      : dismissedOrScope
  const key = permissionOutcomeKey(incoming)
  if (key && dismissed?.has(key)) return undefined
  if (!isPermissionOutcomeActive(incoming, opts)) {
    if (key && dismissed) {
      dismissed.add(key)
      if (dismissed.size > MAX_DISMISSED_OUTCOMES_PER_SCOPE) {
        const oldest = dismissed.values().next().value
        if (oldest !== undefined) dismissed.delete(oldest)
      }
    }
    return undefined
  }
  if (prev && prev.id === incoming.id && prev.reason === incoming.reason && prev.at_ms === incoming.at_ms) {
    return prev
  }
  return incoming
}

export function isLocalResolvedStatusActive(resolvedAtMs: number, opts: OutcomeFreshnessOpts): boolean {
  if (resolvedAtMs <= 0) return false
  const ttl = opts.ttlMs ?? PERM_OUTCOME_TTL_MS
  if (opts.nowMs - resolvedAtMs >= ttl) return false
  if ((opts.latestEntryMs ?? 0) > resolvedAtMs) return false
  if (opts.agentRunning) return false
  return true
}
