import type { ConvoPermissionOutcome, ConvoPermissionRequest } from './conversation'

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

export interface ToolApprovalField {
  key: string
  label: string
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

// Screen-parsed card is suppressed whenever a structured PermissionRequest hook
// is pending for the conversation.
export function shouldSuppressScreenCard(req: ConvoPermissionRequest | undefined | null): boolean {
  return !!req && !!req.id && !!req.tool_name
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

function formatFieldValue(v: unknown): { text: string; code: boolean } {
  if (typeof v === 'string') {
    return { text: v, code: v.includes('\n') }
  }
  if (typeof v === 'boolean' || typeof v === 'number' || v === null) {
    return { text: String(v), code: true }
  }
  return { text: safeJSON(v), code: true }
}

function buildPreviewText(s: string, maxChars = COLLAPSE_PREVIEW_CHARS, maxLines = COLLAPSE_PREVIEW_LINES): string {
  const lines = s.split('\n')
  let out = lines.length > maxLines ? lines.slice(0, maxLines).join('\n') : s
  if (out.length > maxChars) {
    out = out.slice(0, maxChars)
  }
  return out + '\n…'
}

export function buildApprovalField(key: string, label: string, value: string, code = true): ToolApprovalField {
  const totalChars = value.length
  const totalLines = value === '' ? 0 : value.split('\n').length
  const collapsible = totalChars > COLLAPSE_PREVIEW_CHARS || totalLines > COLLAPSE_PREVIEW_LINES
  return {
    key,
    label,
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
    fields: rawJson ? [buildApprovalField('raw', 'JSON', rawJson, true)] : [],
    isRawJson: true,
    rawJson,
  }
}

function pushOrderedFields(
  input: Record<string, unknown>,
  order: Array<{ key: string; label?: string; code?: boolean }>,
  fields: ToolApprovalField[],
  consumed: Set<string>,
) {
  for (const spec of order) {
    if (!hasOwn(input, spec.key)) continue
    consumed.add(spec.key)
    const fmt = formatFieldValue(input[spec.key])
    fields.push(buildApprovalField(spec.key, spec.label ?? spec.key, fmt.text, spec.code ?? fmt.code))
  }
}

function pushRemainingFields(input: Record<string, unknown>, fields: ToolApprovalField[], consumed: Set<string>, keyPrefix = '') {
  for (const key of Object.keys(input)) {
    if (consumed.has(key)) continue
    const fmt = formatFieldValue(input[key])
    const fullKey = keyPrefix ? `${keyPrefix}.${key}` : key
    fields.push(buildApprovalField(fullKey, fullKey, fmt.text, fmt.code))
  }
}

// Build a complete, faithful representation of a tool approval request.
// Every field Claude Code will act on is shown in full (never silently cut);
// long values start collapsed with an expand toggle. Unknown or deeply nested
// inputs fall back to the full collapsible raw JSON.
export function formatToolApprovalView(req: ConvoPermissionRequest): ToolApprovalView {
  const rawJson = safeJSON(req.tool_input)
  if (!isPlainObject(req.tool_input)) {
    return rawJsonFallback(req.tool_name, rawJson)
  }
  const input = req.tool_input
  const keys = Object.keys(input)
  if (keys.length === 0) {
    return rawJsonFallback(req.tool_name, rawJson)
  }

  const fields: ToolApprovalField[] = []
  const consumed = new Set<string>()
  let description: string | undefined

  switch (req.tool_name) {
    case 'Bash': {
      if (hasOwn(input, 'description') && typeof input.description === 'string') {
        const desc = input.description
        if (desc && desc.length <= COLLAPSE_PREVIEW_CHARS && !desc.includes('\n')) {
          description = desc
          consumed.add('description')
        }
      }
      pushOrderedFields(
        input,
        [
          { key: 'command', label: 'command', code: true },
          { key: 'description', label: 'description', code: false },
          { key: 'timeout', label: 'timeout', code: true },
          { key: 'run_in_background', label: 'run_in_background', code: true },
          { key: 'dangerouslyDisableSandbox', label: 'dangerouslyDisableSandbox', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'Bash', description, fields, isRawJson: false, rawJson }
    }

    case 'Edit': {
      pushOrderedFields(
        input,
        [
          { key: 'file_path', label: 'file_path', code: true },
          { key: 'replace_all', label: 'replace_all', code: true },
          { key: 'old_string', label: 'old_string', code: true },
          { key: 'new_string', label: 'new_string', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'Edit', fields, isRawJson: false, rawJson }
    }

    case 'Write': {
      pushOrderedFields(
        input,
        [
          { key: 'file_path', label: 'file_path', code: true },
          { key: 'content', label: 'content', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'Write', fields, isRawJson: false, rawJson }
    }

    case 'MultiEdit': {
      if (hasOwn(input, 'edits') && !Array.isArray(input.edits)) {
        return rawJsonFallback(req.tool_name, rawJson)
      }
      pushOrderedFields(input, [{ key: 'file_path', label: 'file_path', code: true }], fields, consumed)
      if (hasOwn(input, 'edits') && Array.isArray(input.edits)) {
        consumed.add('edits')
        const edits = input.edits
        if (edits.length === 0) {
          fields.push(buildApprovalField('edits', 'edits', '[]', true))
        } else {
          for (let i = 0; i < edits.length; i++) {
            const item = edits[i]
            const prefix = `edits[${i + 1}]`
            if (!isPlainObject(item)) {
              fields.push(buildApprovalField(prefix, prefix, safeJSON(item), true))
              continue
            }
            const itemConsumed = new Set<string>()
            for (const subKey of ['replace_all', 'old_string', 'new_string']) {
              if (!hasOwn(item, subKey)) continue
              itemConsumed.add(subKey)
              const fmt = formatFieldValue(item[subKey])
              fields.push(buildApprovalField(`${prefix}.${subKey}`, `${prefix}.${subKey}`, fmt.text, true))
            }
            pushRemainingFields(item, fields, itemConsumed, prefix)
          }
        }
      }
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'MultiEdit', fields, isRawJson: false, rawJson }
    }

    case 'NotebookEdit': {
      pushOrderedFields(
        input,
        [
          { key: 'notebook_path', label: 'notebook_path', code: true },
          { key: 'file_path', label: 'file_path', code: true },
          { key: 'cell_id', label: 'cell_id', code: true },
          { key: 'cell_number', label: 'cell_number', code: true },
          { key: 'cell_type', label: 'cell_type', code: true },
          { key: 'edit_mode', label: 'edit_mode', code: true },
          { key: 'new_source', label: 'new_source', code: true },
          { key: 'old_string', label: 'old_string', code: true },
          { key: 'new_string', label: 'new_string', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'NotebookEdit', fields, isRawJson: false, rawJson }
    }

    case 'Read': {
      pushOrderedFields(
        input,
        [
          { key: 'file_path', label: 'file_path', code: true },
          { key: 'offset', label: 'offset', code: true },
          { key: 'limit', label: 'limit', code: true },
          { key: 'pages', label: 'pages', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'Read', fields, isRawJson: false, rawJson }
    }

    case 'WebFetch': {
      pushOrderedFields(
        input,
        [
          { key: 'url', label: 'url', code: true },
          { key: 'prompt', label: 'prompt', code: false },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'WebFetch', fields, isRawJson: false, rawJson }
    }

    case 'WebSearch': {
      pushOrderedFields(
        input,
        [
          { key: 'query', label: 'query', code: false },
          { key: 'allowed_domains', label: 'allowed_domains', code: true },
          { key: 'blocked_domains', label: 'blocked_domains', code: true },
        ],
        fields,
        consumed,
      )
      pushRemainingFields(input, fields, consumed)
      return { toolName: req.tool_name, heading: 'WebSearch', fields, isRawJson: false, rawJson }
    }

    default: {
      // Unknown tools (including huge or deeply nested inputs): show full
      // collapsible raw JSON rather than summarizing.
      if (exceedsDepth(input, MAX_STRUCTURED_DEPTH) || keys.length > 0) {
        return rawJsonFallback(req.tool_name, rawJson)
      }
      return rawJsonFallback(req.tool_name, rawJson)
    }
  }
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

export type PermissionOutcomeDisplayKind = 'answered_here' | 'answered_terminal' | 'fallback_timeout' | 'fallback_released' | 'fallback_disconnected'

export function classifyPermissionOutcome(outcome: ConvoPermissionOutcome | undefined | null): PermissionOutcomeDisplayKind | null {
  if (!outcome || !outcome.reason) return null
  switch (outcome.reason) {
    case 'corral':
      return 'answered_here'
    case 'terminal':
      return 'answered_terminal'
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
  return kind === 'fallback_timeout' || kind === 'fallback_released' || kind === 'fallback_disconnected'
}
