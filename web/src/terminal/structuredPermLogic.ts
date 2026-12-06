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

export interface ToolApprovalView {
  toolName: string
  heading: string
  description?: string
  body: string
}

export interface PermissionQuestionAnswerPayload {
  question: string
  selected?: string[]
  text?: string
}

const MAX_DISPLAY_CHARS = 4000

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

function clipDisplay(s: string, max = MAX_DISPLAY_CHARS): string {
  if (s.length <= max) return s
  return s.slice(0, max) + '\n…'
}

// Extract a human-readable summary of an ordinary tool approval request from
// its structured tool_input.
export function formatToolApprovalView(req: ConvoPermissionRequest): ToolApprovalView {
  const input = (req.tool_input && typeof req.tool_input === 'object' ? req.tool_input : {}) as Record<string, unknown>
  const str = (k: string) => (typeof input[k] === 'string' ? (input[k] as string) : '')

  if (req.tool_name === 'Bash') {
    const cmd = str('command')
    const desc = str('description')
    return {
      toolName: req.tool_name,
      heading: 'Bash',
      description: desc || undefined,
      body: clipDisplay(cmd || safeJSON(req.tool_input)),
    }
  }
  if (req.tool_name === 'Edit' || req.tool_name === 'MultiEdit' || req.tool_name === 'NotebookEdit') {
    const fp = str('file_path') || str('notebook_path')
    const oldS = str('old_string')
    const newS = str('new_string')
    const parts: string[] = []
    if (fp) parts.push(fp)
    if (oldS || newS) {
      if (oldS) parts.push('- ' + oldS.split('\n').join('\n- '))
      if (newS) parts.push('+ ' + newS.split('\n').join('\n+ '))
    }
    return {
      toolName: req.tool_name,
      heading: req.tool_name,
      description: fp || undefined,
      body: clipDisplay(parts.length > 0 ? parts.join('\n') : safeJSON(req.tool_input)),
    }
  }
  if (req.tool_name === 'Write') {
    const fp = str('file_path')
    const content = str('content')
    return {
      toolName: req.tool_name,
      heading: 'Write',
      description: fp || undefined,
      body: clipDisplay(content || fp || safeJSON(req.tool_input)),
    }
  }
  if (req.tool_name === 'Read') {
    const fp = str('file_path')
    return {
      toolName: req.tool_name,
      heading: 'Read',
      body: clipDisplay(fp || safeJSON(req.tool_input)),
    }
  }
  if (req.tool_name === 'WebFetch') {
    const url = str('url')
    const prompt = str('prompt')
    return {
      toolName: req.tool_name,
      heading: 'WebFetch',
      description: prompt || undefined,
      body: clipDisplay(url || safeJSON(req.tool_input)),
    }
  }
  if (req.tool_name === 'WebSearch') {
    const query = str('query')
    return {
      toolName: req.tool_name,
      heading: 'WebSearch',
      body: clipDisplay(query || safeJSON(req.tool_input)),
    }
  }
  return {
    toolName: req.tool_name,
    heading: req.tool_name,
    body: clipDisplay(safeJSON(req.tool_input)),
  }
}

function safeJSON(v: unknown): string {
  if (v === undefined || v === null) return ''
  try {
    return JSON.stringify(v, null, 2)
  } catch {
    return String(v)
  }
}

export function isQuestionAnswered(q: StructuredAskQuestion, draft: QuestionAnswerDraft | undefined): boolean {
  if (!draft) return false
  const text = draft.text.trim()
  if (q.multiSelect) {
    return draft.selected.length > 0 || text.length > 0
  }
  return draft.selected.length === 1 || text.length > 0
}

export function areAllQuestionsAnswered(
  questions: StructuredAskQuestion[],
  drafts: Record<string, QuestionAnswerDraft>,
): boolean {
  return questions.length > 0 && questions.every((q) => isQuestionAnswered(q, drafts[q.question]))
}

export function buildQuestionAnswersPayload(
  questions: StructuredAskQuestion[],
  drafts: Record<string, QuestionAnswerDraft>,
): PermissionQuestionAnswerPayload[] {
  return questions.map((q) => {
    const d = drafts[q.question] ?? { selected: [], text: '' }
    const text = d.text.trim()
    if (q.multiSelect) {
      return {
        question: q.question,
        ...(d.selected.length > 0 ? { selected: d.selected } : {}),
        ...(text ? { text } : {}),
      }
    }
    if (text) {
      return { question: q.question, text }
    }
    return {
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
