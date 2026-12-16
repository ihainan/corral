import type { ConvoPermissionRequest } from './conversation'
import type { PermSubmitErrorAction, QuestionDrafts } from './structuredPermLogic'
import { classifyPermSubmitError, getQuestionDraft, permDeadlineMs } from './structuredPermLogic'

// Pure helpers for Codex app-server structured approval and question cards (phase 3b).

export type CodexDecisionBehavior = 'allow' | 'allow_session' | 'deny' | 'cancel'

export type CodexDecisionLabelKey =
  | 'permHook.allow'
  | 'permHook.allowForSession'
  | 'permHook.deny'
  | 'permHook.cancelTurn'

export interface CodexDecisionOption {
  behavior: CodexDecisionBehavior
  labelKey: CodexDecisionLabelKey
}

export interface CodexCommandView {
  kind: string
  command: string
  cwd: string
  reason: string
  networkHost?: string
  decisions: CodexDecisionOption[]
  fallbackOnly: boolean
}

export interface CodexFileChangeItem {
  path: string
  kind: 'add' | 'delete' | 'update'
  movePath?: string
  diff?: string
}

export interface CodexFileChangeView {
  files: CodexFileChangeItem[]
  reason: string
  grantRoot: string
  diffOmitted: boolean
  originalBytes?: number
  decisions: CodexDecisionOption[]
}

export interface CodexQuestionOption {
  label: string
  description?: string
}

export interface CodexStructuredQuestion {
  id: string
  header?: string
  question: string
  isOther: boolean
  isSecret: boolean
  options: CodexQuestionOption[]
}

export interface CodexQuestionAnswerPayload {
  question_id: string
  index: number
  question: string
  selected?: string[]
  text?: string
}

export interface CodexPermissionsView {
  cwd: string
  reason: string
  networkEnabled?: boolean
  readPaths: string[]
  writePaths: string[]
  otherEntries: string[]
  decisions: CodexDecisionOption[]
}

export interface CodexElicitationOption {
  value: string
  label: string
}

export interface CodexElicitationField {
  name: string
  title?: string
  description?: string
  type: 'string' | 'number' | 'integer' | 'boolean' | 'enum'
  format?: string
  required: boolean
  defaultValue?: unknown
  minimum?: number
  maximum?: number
  options?: CodexElicitationOption[]
}

export interface CodexElicitationView {
  serverName: string
  mode: string
  message: string
  url?: string
  simple: boolean
  complex: boolean
  fields: CodexElicitationField[]
}

export const CODEX_ALL_DECISIONS: readonly CodexDecisionOption[] = [
  { behavior: 'allow', labelKey: 'permHook.allow' },
  { behavior: 'allow_session', labelKey: 'permHook.allowForSession' },
  { behavior: 'deny', labelKey: 'permHook.deny' },
  { behavior: 'cancel', labelKey: 'permHook.cancelTurn' },
]

// Session-wide approvals last beyond this single request and require a second
// tap to confirm (matching Claude's structured plan card).
export function codexDecisionNeedsConfirm(behavior: CodexDecisionBehavior): boolean {
  return behavior === 'allow_session'
}

export function codexDecisionHintKey(
  behavior: CodexDecisionBehavior,
  armed: boolean,
): 'convo.askDangerConfirm' | 'permHook.allowForSessionHint' | undefined {
  if (!codexDecisionNeedsConfirm(behavior)) return undefined
  return armed ? 'convo.askDangerConfirm' : 'permHook.allowForSessionHint'
}

const WIRE_TO_OPTION: Record<string, CodexDecisionOption> = {
  accept: { behavior: 'allow', labelKey: 'permHook.allow' },
  acceptForSession: { behavior: 'allow_session', labelKey: 'permHook.allowForSession' },
  decline: { behavior: 'deny', labelKey: 'permHook.deny' },
  cancel: { behavior: 'cancel', labelKey: 'permHook.cancelTurn' },
}

export function isCodexPermissionRequest(req: ConvoPermissionRequest | undefined | null): boolean {
  return !!req && req.agent_kind === 'codex'
}

function asObj(v: unknown): Record<string, unknown> | null {
  return v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null
}

function asStr(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

const CODEX_FALLBACK_DECISIONS: readonly CodexDecisionOption[] = [
  { behavior: 'cancel', labelKey: 'permHook.cancelTurn' },
]

export function codexPermDeadlineMs(req: ConvoPermissionRequest | undefined | null, nowMs: number): number {
  return permDeadlineMs(req, nowMs)
}

export type CodexPermSubmitErrorAction = PermSubmitErrorAction

export function classifyCodexPermSubmitError(code: string | undefined, resolvedBy?: string): CodexPermSubmitErrorAction {
  return classifyPermSubmitError(code, resolvedBy, 'permHook.codex.disconnected')
}

export function codexQuestionDraftKey(requestId: string, questionId: string, index: number): string {
  return `codex:${requestId}:${questionId}:${index}`
}

function parseDecisions(raw: unknown): { decisions: CodexDecisionOption[]; fallbackOnly: boolean } {
  if (!Array.isArray(raw) || raw.length === 0) {
    return { decisions: [...CODEX_FALLBACK_DECISIONS], fallbackOnly: true }
  }
  const out: CodexDecisionOption[] = []
  const seen = new Set<string>()
  for (const item of raw) {
    if (typeof item !== 'string') continue
    const opt = Object.hasOwn(WIRE_TO_OPTION, item) ? WIRE_TO_OPTION[item] : undefined
    if (opt && !seen.has(opt.behavior)) {
      seen.add(opt.behavior)
      out.push(opt)
    }
  }
  if (out.length === 0) {
    return { decisions: [...CODEX_FALLBACK_DECISIONS], fallbackOnly: true }
  }
  return { decisions: out, fallbackOnly: false }
}

export function parseCodexCommandRequest(req: ConvoPermissionRequest): CodexCommandView | null {
  if (!isCodexPermissionRequest(req) || req.tool_name !== 'codex.command') return null
  const input = asObj(req.tool_input)
  if (!input) return null
  const netCtx = asObj(input.network_approval_context)
  const networkHost = netCtx ? [asStr(netCtx.protocol), asStr(netCtx.host)].filter(Boolean).join('://') : undefined
  const parsedDec = parseDecisions(input.available_decisions)
  return {
    kind: asStr(input.kind) || 'command',
    command: asStr(input.command),
    cwd: asStr(input.cwd),
    reason: asStr(input.reason),
    ...(networkHost ? { networkHost } : {}),
    decisions: parsedDec.decisions,
    fallbackOnly: parsedDec.fallbackOnly,
  }
}

export function hasEdgeWhitespace(raw: string): boolean {
  return raw.length > 0 && raw !== raw.trim()
}

// formatCodexFilePath preserves raw paths verbatim (never trimming) and makes
// leading/trailing whitespace or control characters unmistakable by quoting.
export function formatCodexFilePath(raw: string): string {
  if (!raw) return raw
  if (hasEdgeWhitespace(raw) || /[\r\n\t]/.test(raw)) {
    return JSON.stringify(raw)
  }
  return raw
}

export function codexFileChangeAllowsQuickApprove(view: CodexFileChangeView | undefined | null): boolean {
  return !!view && !view.diffOmitted
}

export function parseCodexFileChangeRequest(req: ConvoPermissionRequest): CodexFileChangeView | null {
  if (!isCodexPermissionRequest(req) || req.tool_name !== 'codex.file_change') return null
  const input = asObj(req.tool_input)
  if (!input) return null
  const files: CodexFileChangeItem[] = []
  if (Array.isArray(input.files)) {
    for (const raw of input.files) {
      const f = asObj(raw)
      if (!f) continue
      // Preserve exact path including leading/trailing whitespace so the card
      // never displays a different path than what approval will modify.
      const p = asStr(f.path)
      if (p.length === 0) continue
      const rawKind = asStr(f.kind).toLowerCase()
      const kind: 'add' | 'delete' | 'update' =
        rawKind === 'add' ? 'add' : rawKind === 'delete' ? 'delete' : 'update'
      const movePath = asStr(f.move_path)
      const diff = asStr(f.diff)
      files.push({
        path: p,
        kind,
        ...(movePath.length > 0 ? { movePath } : {}),
        ...(diff ? { diff } : {}),
      })
    }
  }
  const diffOmitted = Boolean(input.diff_omitted)
  const originalBytes =
    typeof input.original_bytes === 'number' && Number.isFinite(input.original_bytes) && input.original_bytes > 0
      ? input.original_bytes
      : undefined
  const decisions = diffOmitted
    ? CODEX_ALL_DECISIONS.filter((d) => d.behavior !== 'allow' && d.behavior !== 'allow_session')
    : [...CODEX_ALL_DECISIONS]
  return {
    files,
    reason: asStr(input.reason),
    grantRoot: asStr(input.grant_root),
    diffOmitted,
    ...(originalBytes !== undefined ? { originalBytes } : {}),
    decisions,
  }
}

export function parseCodexQuestions(req: ConvoPermissionRequest): CodexStructuredQuestion[] | null {
  if (!isCodexPermissionRequest(req) || req.tool_name !== 'codex.question') return null
  const input = asObj(req.tool_input)
  if (!input || !Array.isArray(input.questions) || input.questions.length === 0) return null
  const out: CodexStructuredQuestion[] = []
  for (let i = 0; i < input.questions.length; i++) {
    const q = asObj(input.questions[i])
    if (!q) return null
    const question = asStr(q.question).trim()
    if (!question) return null
    const id = asStr(q.id).trim() || `q${i + 1}`
    const header = asStr(q.header).trim()
    const options: CodexQuestionOption[] = []
    if (Array.isArray(q.options)) {
      for (const rawOpt of q.options) {
        const o = asObj(rawOpt)
        if (!o) continue
        const rawLabel = asStr(o.label)
        if (!rawLabel.trim()) continue
        const description = asStr(o.description).trim()
        options.push({
          label: rawLabel,
          ...(description ? { description } : {}),
        })
      }
    }
    out.push({
      id,
      ...(header ? { header } : {}),
      question,
      isOther: Boolean(q.is_other),
      isSecret: Boolean(q.is_secret),
      options,
    })
  }
  return out.length > 0 ? out : null
}

export function isCodexQuestionAnswered(draft: { selected: string[]; text: string } | undefined): boolean {
  if (!draft) return false
  return draft.selected.length > 0 || draft.text.trim().length > 0
}

export function areAllCodexQuestionsAnswered(questions: readonly CodexStructuredQuestion[], drafts: QuestionDrafts): boolean {
  return questions.length > 0 && questions.every((_, i) => isCodexQuestionAnswered(drafts.get(i)))
}

export function buildCodexQuestionAnswersPayload(
  questions: readonly CodexStructuredQuestion[],
  drafts: QuestionDrafts,
): CodexQuestionAnswerPayload[] {
  return questions.map((q, i) => {
    const d = getQuestionDraft(drafts, i)
    const text = d.text.trim()
    if (text) {
      return { question_id: q.id, index: i, question: q.question, text }
    }
    return {
      question_id: q.id,
      index: i,
      question: q.question,
      selected: d.selected.slice(0, 1),
    }
  })
}

function stringList(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v.filter((x): x is string => typeof x === 'string' && x.trim() !== '')
}

function formatSandboxEntry(entry: unknown): string {
  const obj = asObj(entry)
  if (!obj) return ''
  const access = asStr(obj.access)
  const p = asObj(obj.path)
  if (!p) return access
  const pType = asStr(p.type)
  let target = ''
  if (pType === 'path') target = asStr(p.path)
  else if (pType === 'glob_pattern') target = asStr(p.pattern)
  else if (pType === 'special') {
    const sv = asObj(p.value)
    target = sv ? [asStr(sv.kind), asStr(sv.path), asStr(sv.subpath)].filter(Boolean).join(':') : ''
  }
  return [access, target].filter(Boolean).join(' ')
}

export function parseCodexPermissionsRequest(req: ConvoPermissionRequest): CodexPermissionsView | null {
  if (!isCodexPermissionRequest(req) || req.tool_name !== 'codex.permissions') return null
  const input = asObj(req.tool_input)
  if (!input) return null
  const perms = asObj(input.permissions)
  const net = perms ? asObj(perms.network) : null
  const fs = perms ? asObj(perms.fileSystem) : null
  const readPaths = fs ? stringList(fs.read) : []
  const writePaths = fs ? stringList(fs.write) : []
  const otherEntries: string[] = []
  if (fs && Array.isArray(fs.entries) && readPaths.length === 0 && writePaths.length === 0) {
    for (const e of fs.entries) {
      const formatted = formatSandboxEntry(e)
      if (formatted) otherEntries.push(formatted)
    }
  }
  return {
    cwd: asStr(input.cwd),
    reason: asStr(input.reason),
    ...(net && typeof net.enabled === 'boolean' ? { networkEnabled: net.enabled } : {}),
    readPaths,
    writePaths,
    otherEntries,
    decisions: [
      { behavior: 'allow', labelKey: 'permHook.allow' },
      { behavior: 'allow_session', labelKey: 'permHook.allowForSession' },
      { behavior: 'deny', labelKey: 'permHook.deny' },
    ],
  }
}

export function parseCodexElicitationRequest(req: ConvoPermissionRequest): CodexElicitationView | null {
  if (!isCodexPermissionRequest(req) || req.tool_name !== 'codex.elicitation') return null
  const input = asObj(req.tool_input)
  if (!input) return null
  const simple = input.simple === true && input.complex !== true
  const fields: CodexElicitationField[] = []
  if (simple && Array.isArray(input.fields)) {
    for (const raw of input.fields) {
      const f = asObj(raw)
      if (!f) continue
      const name = asStr(f.name).trim()
      const fType = asStr(f.type)
      if (!name || !['string', 'number', 'integer', 'boolean', 'enum'].includes(fType)) {
        return {
          serverName: asStr(input.server_name),
          mode: asStr(input.mode),
          message: asStr(input.message),
          ...(asStr(input.url) ? { url: asStr(input.url) } : {}),
          simple: false,
          complex: true,
          fields: [],
        }
      }
      const opts: CodexElicitationOption[] = []
      if (Array.isArray(f.options)) {
        for (const rawO of f.options) {
          const o = asObj(rawO)
          if (!o) continue
          const val = asStr(o.value)
          const label = asStr(o.label) || val
          opts.push({ value: val, label })
        }
      }
      fields.push({
        name,
        ...(asStr(f.title) ? { title: asStr(f.title) } : {}),
        ...(asStr(f.description) ? { description: asStr(f.description) } : {}),
        type: fType as CodexElicitationField['type'],
        ...(asStr(f.format) ? { format: asStr(f.format) } : {}),
        required: Boolean(f.required),
        ...(f.default !== undefined ? { defaultValue: f.default } : {}),
        ...(typeof f.minimum === 'number' ? { minimum: f.minimum } : {}),
        ...(typeof f.maximum === 'number' ? { maximum: f.maximum } : {}),
        ...(opts.length > 0 ? { options: opts } : {}),
      })
    }
  }
  return {
    serverName: asStr(input.server_name),
    mode: asStr(input.mode),
    message: asStr(input.message),
    ...(asStr(input.url) ? { url: asStr(input.url) } : {}),
    simple,
    complex: !simple,
    fields,
  }
}

export function initialElicitationFormValues(fields: readonly CodexElicitationField[]): Record<string, string | boolean> {
  const out: Record<string, string | boolean> = {}
  for (const f of fields) {
    if (f.type === 'boolean') {
      out[f.name] = typeof f.defaultValue === 'boolean' ? f.defaultValue : false
    } else if (f.type === 'enum') {
      if (typeof f.defaultValue === 'string' && (f.options?.some((o) => o.value === f.defaultValue) ?? false)) {
        out[f.name] = f.defaultValue
      }
    } else if (f.defaultValue !== undefined && f.defaultValue !== null) {
      out[f.name] = String(f.defaultValue)
    } else {
      out[f.name] = ''
    }
  }
  return out
}

export function buildElicitationFormPayload(
  fields: readonly CodexElicitationField[],
  rawValues: Readonly<Record<string, string | boolean | undefined>>,
): { valid: boolean; payload: Record<string, unknown> } {
  const payload: Record<string, unknown> = {}
  for (const f of fields) {
    const raw = rawValues[f.name]
    if (f.type === 'boolean') {
      payload[f.name] = Boolean(raw)
      continue
    }
    if (f.type === 'enum') {
      if (typeof raw !== 'string') {
        if (f.required) return { valid: false, payload: {} }
        continue
      }
      // Never trim enum values: preserve exact option string (including whitespace or "").
      const ok = f.options?.some((o) => o.value === raw) ?? false
      if (!ok) {
        if (raw === '' && !f.required) continue
        return { valid: false, payload: {} }
      }
      payload[f.name] = raw
      continue
    }
    const text = typeof raw === 'string' ? raw.trim() : ''
    if (!text) {
      if (f.required) return { valid: false, payload: {} }
      continue
    }
    if (f.type === 'string') {
      payload[f.name] = typeof raw === 'string' ? raw : text
    } else if (f.type === 'number' || f.type === 'integer') {
      const num = Number(text)
      if (!Number.isFinite(num)) return { valid: false, payload: {} }
      if (f.type === 'integer' && (!Number.isInteger(num) || !Number.isSafeInteger(num))) return { valid: false, payload: {} }
      if (f.minimum !== undefined && num < f.minimum) return { valid: false, payload: {} }
      if (f.maximum !== undefined && num > f.maximum) return { valid: false, payload: {} }
      payload[f.name] = num
    }
  }
  return { valid: true, payload }
}

export function invalidElicitationFieldLabels(
  fields: readonly CodexElicitationField[],
  rawValues: Readonly<Record<string, string | boolean | undefined>>,
): string[] {
  const bad: string[] = []
  for (const f of fields) {
    const label = f.title || f.name
    const raw = rawValues[f.name]
    if (f.type === 'boolean') continue
    if (f.type === 'enum') {
      if (typeof raw !== 'string') {
        if (f.required) bad.push(label)
        continue
      }
      const ok = f.options?.some((o) => o.value === raw) ?? false
      if (!ok && !(raw === '' && !f.required)) bad.push(label)
      continue
    }
    const text = typeof raw === 'string' ? raw.trim() : ''
    if (!text) {
      if (f.required) bad.push(label)
      continue
    }
    if (f.type === 'number' || f.type === 'integer') {
      const num = Number(text)
      if (
        !Number.isFinite(num) ||
        (f.type === 'integer' && (!Number.isInteger(num) || !Number.isSafeInteger(num))) ||
        (f.minimum !== undefined && num < f.minimum) ||
        (f.maximum !== undefined && num > f.maximum)
      ) {
        bad.push(label)
      }
    }
  }
  return bad
}
