import type { ConvoPermissionRequest } from './conversation'
import type { PermSubmitErrorAction } from './structuredPermLogic'
import { classifyPermSubmitError, permDeadlineMs } from './structuredPermLogic'

// Pure helpers for OpenCode 2.x structured permission and form cards (phase 3a).

export type OpenCodeFormValue = string | number | boolean | string[]

export interface OpenCodeFormOption {
  value: string
  label: string
  description?: string
}

export interface OpenCodeFormWhen {
  key: string
  op: 'eq' | 'neq'
  value: string | number | boolean
}

export interface OpenCodeFormBaseField {
  key: string
  title?: string
  description?: string
  required?: boolean
  hidden?: boolean
  when?: OpenCodeFormWhen[]
}

export interface OpenCodeStringField extends OpenCodeFormBaseField {
  type: 'string'
  format?: string
  minLength?: number
  maxLength?: number
  pattern?: string
  placeholder?: string
  default?: string
  options?: OpenCodeFormOption[]
  custom?: boolean
}

export interface OpenCodeNumberField extends OpenCodeFormBaseField {
  type: 'number' | 'integer'
  minimum?: number
  maximum?: number
  default?: number
}

export interface OpenCodeBooleanField extends OpenCodeFormBaseField {
  type: 'boolean'
  default?: boolean
}

export interface OpenCodeMultiselectField extends OpenCodeFormBaseField {
  type: 'multiselect'
  options: OpenCodeFormOption[]
  minItems?: number
  maxItems?: number
  custom?: boolean
  default?: string[]
}

export interface OpenCodeExternalField {
  key: string
  type: 'external'
  url: string
  title?: string
  description?: string
}

export type OpenCodeFormField =
  | OpenCodeStringField
  | OpenCodeNumberField
  | OpenCodeBooleanField
  | OpenCodeMultiselectField
  | OpenCodeExternalField

export interface OpenCodePermissionData {
  requestId: string
  action: string
  resources: string[]
  save: string[]
  message?: string
}

export interface OpenCodeFormData {
  formId: string
  title: string
  fields: OpenCodeFormField[]
}

export interface OpenCodeFormDraft {
  values: Record<string, OpenCodeFormValue | undefined>
  rawNumbers: Record<string, string>
  customText: Record<string, string>
}

export function isOpenCodePermissionRequest(req: ConvoPermissionRequest | undefined | null): boolean {
  return !!req && req.agent_kind === 'opencode'
}

export function openCodePermDeadlineMs(req: ConvoPermissionRequest | undefined | null, nowMs: number): number {
  return permDeadlineMs(req, nowMs)
}

export function classifyOpenCodePermSubmitError(
  code: string | undefined,
  resolvedBy?: string,
): PermSubmitErrorAction {
  return classifyPermSubmitError(code, resolvedBy, 'permHook.oc.disconnected')
}

export function openCodeFieldDraftKey(requestId: string, fieldKey: string): string {
  return `opencode:${requestId}:${fieldKey}`
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === 'object' && !Array.isArray(v)
}

function stringList(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v.filter((x): x is string => typeof x === 'string')
}

export function parseOpenCodePermission(req: ConvoPermissionRequest | undefined | null): OpenCodePermissionData | null {
  if (!isOpenCodePermissionRequest(req) || !req) return null
  if (req.kind && req.kind !== 'permission') return null
  const input = isRecord(req.tool_input) ? req.tool_input : null
  const action = typeof input?.action === 'string' && input.action.trim() ? input.action.trim() : ''
  const requestId =
    typeof input?.request_id === 'string' && input.request_id.trim()
      ? input.request_id.trim()
      : req.id
  const resources = stringList(input?.resources)
  const save = stringList(input?.save).filter((s) => s.trim() !== '')
  const message = typeof input?.message === 'string' && input.message.trim() ? input.message.trim() : undefined
  return {
    requestId,
    action,
    resources,
    save,
    ...(message ? { message } : {}),
  }
}

export function openCodePermissionCanAlways(perm: OpenCodePermissionData | undefined | null): boolean {
  return !!perm && perm.save.length > 0
}

function parseFormOptions(raw: unknown): OpenCodeFormOption[] {
  if (!Array.isArray(raw)) return []
  const out: OpenCodeFormOption[] = []
  for (const item of raw) {
    if (!isRecord(item)) continue
    if (typeof item.value !== 'string') continue
    const label = typeof item.label === 'string' && item.label.trim() ? item.label : item.value
    const desc = typeof item.description === 'string' && item.description.trim() ? item.description : undefined
    out.push({
      value: item.value,
      label,
      ...(desc ? { description: desc } : {}),
    })
  }
  return out
}

function parseFormWhen(raw: unknown): OpenCodeFormWhen[] | undefined {
  if (!Array.isArray(raw) || raw.length === 0) return undefined
  const out: OpenCodeFormWhen[] = []
  for (const item of raw) {
    if (!isRecord(item)) continue
    if (typeof item.key !== 'string' || !item.key) continue
    if (item.op !== 'eq' && item.op !== 'neq') continue
    if (typeof item.value !== 'string' && typeof item.value !== 'number' && typeof item.value !== 'boolean') continue
    out.push({ key: item.key, op: item.op, value: item.value })
  }
  return out.length > 0 ? out : undefined
}

function optNumber(v: unknown): number | undefined {
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined
}

export function parseOpenCodeForm(req: ConvoPermissionRequest | undefined | null): OpenCodeFormData | null {
  if (!isOpenCodePermissionRequest(req) || !req || req.kind !== 'form') return null
  if (!isRecord(req.tool_input) || !Array.isArray(req.tool_input.fields)) return null
  const fields: OpenCodeFormField[] = []
  for (const raw of req.tool_input.fields) {
    if (!isRecord(raw) || typeof raw.key !== 'string' || !raw.key || typeof raw.type !== 'string') continue
    const title = typeof raw.title === 'string' && raw.title.trim() ? raw.title.trim() : undefined
    const description = typeof raw.description === 'string' && raw.description.trim() ? raw.description.trim() : undefined
    if (raw.type === 'external') {
      fields.push({
        key: raw.key,
        type: 'external',
        url: typeof raw.url === 'string' ? raw.url : '',
        ...(title ? { title } : {}),
        ...(description ? { description } : {}),
      })
      continue
    }
    const base: OpenCodeFormBaseField = {
      key: raw.key,
      ...(title ? { title } : {}),
      ...(description ? { description } : {}),
      ...(raw.required === true ? { required: true } : {}),
      ...(raw.hidden === true ? { hidden: true } : {}),
      ...(parseFormWhen(raw.when) ? { when: parseFormWhen(raw.when) } : {}),
    }
    switch (raw.type) {
      case 'string': {
        const opts = Array.isArray(raw.options) ? parseFormOptions(raw.options) : undefined
        fields.push({
          ...base,
          type: 'string',
          ...(typeof raw.format === 'string' && raw.format ? { format: raw.format } : {}),
          ...(optNumber(raw.minLength) !== undefined ? { minLength: optNumber(raw.minLength) } : {}),
          ...(optNumber(raw.maxLength) !== undefined ? { maxLength: optNumber(raw.maxLength) } : {}),
          ...(typeof raw.pattern === 'string' && raw.pattern ? { pattern: raw.pattern } : {}),
          ...(typeof raw.placeholder === 'string' && raw.placeholder ? { placeholder: raw.placeholder } : {}),
          ...(typeof raw.default === 'string' ? { default: raw.default } : {}),
          ...(opts && opts.length > 0 ? { options: opts } : {}),
          ...(raw.custom === true ? { custom: true } : {}),
        })
        break
      }
      case 'number':
      case 'integer': {
        fields.push({
          ...base,
          type: raw.type,
          ...(optNumber(raw.minimum) !== undefined ? { minimum: optNumber(raw.minimum) } : {}),
          ...(optNumber(raw.maximum) !== undefined ? { maximum: optNumber(raw.maximum) } : {}),
          ...(optNumber(raw.default) !== undefined ? { default: optNumber(raw.default) } : {}),
        })
        break
      }
      case 'boolean': {
        fields.push({
          ...base,
          type: 'boolean',
          ...(typeof raw.default === 'boolean' ? { default: raw.default } : {}),
        })
        break
      }
      case 'multiselect': {
        fields.push({
          ...base,
          type: 'multiselect',
          options: parseFormOptions(raw.options),
          ...(optNumber(raw.minItems) !== undefined ? { minItems: optNumber(raw.minItems) } : {}),
          ...(optNumber(raw.maxItems) !== undefined ? { maxItems: optNumber(raw.maxItems) } : {}),
          ...(raw.custom === true ? { custom: true } : {}),
          ...(Array.isArray(raw.default) ? { default: stringList(raw.default) } : {}),
        })
        break
      }
    }
  }
  if (fields.length === 0) return null
  const formId =
    typeof req.tool_input.form_id === 'string' && req.tool_input.form_id.trim()
      ? req.tool_input.form_id.trim()
      : req.id
  const title = typeof req.tool_input.title === 'string' ? req.tool_input.title.trim() : ''
  return { formId, title, fields }
}

export function createOpenCodeFormDraft(fields: readonly OpenCodeFormField[]): OpenCodeFormDraft {
  const values: Record<string, OpenCodeFormValue | undefined> = {}
  const rawNumbers: Record<string, string> = {}
  const customText: Record<string, string> = {}
  for (const field of fields) {
    if (field.type === 'external') continue
    if (field.type === 'string' && field.default !== undefined) {
      values[field.key] = field.default
    } else if ((field.type === 'number' || field.type === 'integer') && field.default !== undefined) {
      values[field.key] = field.default
      rawNumbers[field.key] = String(field.default)
    } else if (field.type === 'boolean' && field.default !== undefined) {
      values[field.key] = field.default
    } else if (field.type === 'multiselect' && field.default !== undefined) {
      values[field.key] = [...field.default]
    }
  }
  return { values, rawNumbers, customText }
}

export function isOpenCodeFieldActive(
  field: OpenCodeFormField,
  values: Readonly<Record<string, OpenCodeFormValue | undefined>>,
): boolean {
  if (field.type === 'external' || !field.when || field.when.length === 0) return true
  return field.when.every((w) => {
    const cur = values[w.key]
    if (cur === undefined) return false
    const hit = Array.isArray(cur) ? cur.some((item) => item === w.value) : cur === w.value
    return w.op === 'eq' ? hit : !hit
  })
}

export function visibleOpenCodeFormFields(
  fields: readonly OpenCodeFormField[],
  values: Readonly<Record<string, OpenCodeFormValue | undefined>>,
): OpenCodeFormField[] {
  return fields.filter((f) => {
    if (f.type === 'external') return true
    if (f.hidden) return false
    return isOpenCodeFieldActive(f, values)
  })
}

export function formHasExternalField(fields: readonly OpenCodeFormField[]): boolean {
  return fields.some((f) => f.type === 'external')
}

export function isSinglePickOpenCodeForm(visible: readonly OpenCodeFormField[]): boolean {
  if (visible.length !== 1) return false
  const f = visible[0]
  if (f.type === 'boolean') return true
  if (f.type === 'string' && !!f.options && f.options.length > 0 && !f.custom) return true
  return false
}

export function shouldAutoSubmitOpenCodePick(
  fields: readonly OpenCodeFormField[],
  prevVisible: readonly OpenCodeFormField[],
  nextValues: Readonly<Record<string, OpenCodeFormValue | undefined>>,
  pickedKey: string,
): boolean {
  if (formHasExternalField(fields) || !isSinglePickOpenCodeForm(prevVisible)) return false
  const nextVisible = visibleOpenCodeFormFields(fields, nextValues)
  return isSinglePickOpenCodeForm(nextVisible) && nextVisible.length === 1 && nextVisible[0].key === pickedKey
}

export function toggleOpenCodeMultiselect(
  current: OpenCodeFormValue | undefined,
  optionValue: string,
): string[] {
  const arr = Array.isArray(current) ? [...current] : []
  const idx = arr.indexOf(optionValue)
  if (idx >= 0) {
    arr.splice(idx, 1)
  } else {
    arr.push(optionValue)
  }
  return arr
}

export function setOpenCodeMultiselectCustom(
  current: OpenCodeFormValue | undefined,
  previousCustom: string | undefined,
  nextCustom: string,
): string[] {
  const prev = (previousCustom ?? '').trim()
  const next = nextCustom.trim()
  const arr = (Array.isArray(current) ? current : []).filter((item) => item !== prev)
  if (next && !arr.includes(next)) {
    arr.push(next)
  }
  return arr
}

export type OpenCodeFieldErrorCode =
  | 'external'
  | 'required'
  | 'invalid_number'
  | 'invalid_integer'
  | 'too_small'
  | 'too_large'
  | 'too_short'
  | 'too_long'
  | 'invalid_pattern'
  | 'invalid_format'
  | 'invalid_option'
  | 'too_few_items'
  | 'too_many_items'

export interface OpenCodeFieldValidationError {
  key: string
  code: OpenCodeFieldErrorCode
}

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/

export function validateOpenCodeFieldValue(
  field: OpenCodeFormField,
  value: OpenCodeFormValue | undefined,
  rawNumberText?: string,
): OpenCodeFieldErrorCode | null {
  if (field.type === 'external') return 'external'
  if (field.type === 'number' || field.type === 'integer') {
    const raw = (rawNumberText ?? '').trim()
    if (value === undefined) {
      if (raw !== '') {
        return field.type === 'integer' ? 'invalid_integer' : 'invalid_number'
      }
      return field.required ? 'required' : null
    }
    if (typeof value !== 'number' || !Number.isFinite(value)) {
      return field.type === 'integer' ? 'invalid_integer' : 'invalid_number'
    }
    if (field.type === 'integer' && !Number.isSafeInteger(value)) {
      return 'invalid_integer'
    }
    if (field.minimum !== undefined && value < field.minimum) return 'too_small'
    if (field.maximum !== undefined && value > field.maximum) return 'too_large'
    return null
  }
  if (field.type === 'boolean') {
    if (value === undefined) return field.required ? 'required' : null
    return typeof value === 'boolean' ? null : 'required'
  }
  if (field.type === 'string') {
    if (value === undefined || value === '') {
      return field.required ? 'required' : null
    }
    if (typeof value !== 'string') return 'required'
    if (field.minLength !== undefined && value.length < field.minLength) return 'too_short'
    if (field.maxLength !== undefined && value.length > field.maxLength) return 'too_long'
    if (field.pattern) {
      try {
        if (!new RegExp(field.pattern).test(value)) return 'invalid_pattern'
      } catch {
        return 'invalid_pattern'
      }
    }
    if (field.format === 'email' && !EMAIL_RE.test(value)) return 'invalid_format'
    if (field.format === 'uri') {
      try {
        new URL(value)
      } catch {
        return 'invalid_format'
      }
    }
    if (field.format === 'date') {
      if (!DATE_RE.test(value)) return 'invalid_format'
      const d = new Date(`${value}T00:00:00.000Z`)
      if (Number.isNaN(d.getTime()) || d.toISOString().slice(0, 10) !== value) return 'invalid_format'
    }
    if (field.format === 'date-time' && Number.isNaN(new Date(value).getTime())) return 'invalid_format'
    if (field.options && field.options.length > 0 && !field.custom && !field.options.some((o) => o.value === value)) {
      return 'invalid_option'
    }
    return null
  }
  if (field.type === 'multiselect') {
    const arr = Array.isArray(value) ? value : []
    if (arr.length === 0) {
      if (field.required) return 'required'
      if (field.minItems !== undefined && field.minItems > 0 && value !== undefined) return 'too_few_items'
      return null
    }
    if (field.minItems !== undefined && arr.length < field.minItems) return 'too_few_items'
    if (field.maxItems !== undefined && arr.length > field.maxItems) return 'too_many_items'
    if (!field.custom && arr.some((item) => !field.options.some((o) => o.value === item))) {
      return 'invalid_option'
    }
    return null
  }
  return null
}

export function buildOpenCodeFormAnswer(
  fields: readonly OpenCodeFormField[],
  draft: OpenCodeFormDraft,
): { answer: Record<string, OpenCodeFormValue>; errors: OpenCodeFieldValidationError[] } {
  const answer: Record<string, OpenCodeFormValue> = {}
  const errors: OpenCodeFieldValidationError[] = []

  for (const field of fields) {
    if (field.type === 'external') {
      errors.push({ key: field.key, code: 'external' })
      continue
    }
    if (!isOpenCodeFieldActive(field, answer)) {
      continue
    }
    let val = draft.values[field.key]
    if (field.type === 'string' && typeof val === 'string' && val === '' && !field.required) {
      val = undefined
    }
    if (field.type === 'multiselect' && Array.isArray(val) && val.length === 0 && !field.required) {
      val = undefined
    }
    const err = validateOpenCodeFieldValue(field, val, draft.rawNumbers[field.key])
    if (err) {
      errors.push({ key: field.key, code: err })
      continue
    }
    if (val !== undefined) {
      answer[field.key] = val
    }
  }
  return { answer, errors }
}

const STRICT_INT_RE = /^[+-]?\d+$/

export function parseNumberInput(raw: string, integer: boolean): number | undefined {
  const trimmed = raw.trim()
  if (trimmed === '') return undefined
  if (integer) {
    if (!STRICT_INT_RE.test(trimmed)) return undefined
    try {
      const bi = BigInt(trimmed)
      if (bi < BigInt(Number.MIN_SAFE_INTEGER) || bi > BigInt(Number.MAX_SAFE_INTEGER)) {
        return undefined
      }
      return Number(bi)
    } catch {
      return undefined
    }
  }
  const num = Number(trimmed)
  if (!Number.isFinite(num)) return undefined
  return num
}
