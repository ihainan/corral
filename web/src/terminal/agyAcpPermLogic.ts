// Pure logic for Antigravity ACP structured permission & elicitation cards
// (`agent_kind === 'agy_acp'`). Zero runtime React/DOM imports so pure-Node
// tests can verify every parser, option localizer, and form validator directly.

import type { ConvoPermissionRequest } from './conversation'

export interface AgyAcpOption {
  option_id: string
  name: string
  kind?: string
}

export interface AgyAcpPermissionView {
  toolCallId?: string
  toolName: string
  title: string
  kind?: string
  command?: string
  filePath?: string
  cwd?: string
  diff?: string
  locations: string[]
  rawInput?: Record<string, unknown>
  truncated: boolean
  sandboxBypass: boolean
  allowDisabled: boolean
  options: AgyAcpOption[]
}

export interface AgyAcpFormChoice {
  value: string
  label: string
  description?: string
}

export type AgyAcpFormFieldKind =
  | 'single_select'
  | 'multi_select'
  | 'boolean'
  | 'number'
  | 'integer'
  | 'string'

export interface AgyAcpFormField {
  key: string
  title: string
  description?: string
  required: boolean
  fieldKind: AgyAcpFormFieldKind
  choices?: AgyAcpFormChoice[]
  defaultValue?: unknown
  minItems?: number
  maxItems?: number
  minimum?: number
  maximum?: number
}

export interface AgyAcpFormView {
  elicitationId?: string
  toolCallId?: string
  message: string
  fields: AgyAcpFormField[]
}

export function isAgyAcpPermissionRequest(req: Pick<ConvoPermissionRequest, 'agent_kind'> | null | undefined): boolean {
  return req?.agent_kind === 'agy_acp'
}

export function isAgyAcpFormRequest(req: Pick<ConvoPermissionRequest, 'agent_kind' | 'kind'> | null | undefined): boolean {
  return req?.agent_kind === 'agy_acp' && req?.kind === 'form'
}

function asRecord(v: unknown): Record<string, unknown> | null {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null
}

function asNonEmptyString(v: unknown): string | undefined {
  return typeof v === 'string' && v.trim() ? v : undefined
}

export function isAgyAcpAllowOption(opt: Pick<AgyAcpOption, 'kind' | 'option_id' | 'name'>): boolean {
  const k = (opt.kind ?? '').toLowerCase()
  if (k === 'allow_once' || k === 'allow_always' || k.startsWith('allow')) return true
  return false
}

export function isAgyAcpRejectOption(opt: Pick<AgyAcpOption, 'kind' | 'option_id' | 'name'>): boolean {
  const k = (opt.kind ?? '').toLowerCase()
  if (k === 'reject_once' || k === 'reject_always' || k.startsWith('reject') || k.startsWith('deny')) return true
  return false
}

export function localizeAgyAcpOptionLabel(
  opt: AgyAcpOption,
  tr: (key: string) => string,
  formatChoice?: (raw: string) => { text: string },
): string {
  const k = (opt.kind ?? '').trim().toLowerCase()
  if (k === 'allow_once') return tr('permHook.agyAcp.allowOnce')
  if (k === 'allow_always') return tr('permHook.agyAcp.allowAlways')
  if (k === 'reject_once') return tr('permHook.agyAcp.rejectOnce')
  if (k === 'reject_always') return tr('permHook.agyAcp.rejectAlways')
  if (opt.name) {
    const localized = formatChoice ? formatChoice(opt.name).text : opt.name
    if (localized.trim()) return localized.trim()
  }
  return opt.option_id
}

export function parseAgyAcpPermissionView(req: ConvoPermissionRequest): AgyAcpPermissionView {
  const inp = asRecord(req.tool_input) ?? {}
  const toolName = asNonEmptyString(inp.name) ?? asNonEmptyString(req.tool_name) ?? 'Antigravity'
  const title = asNonEmptyString(inp.title) ?? toolName
  const command = asNonEmptyString(inp.command)
  const filePath = asNonEmptyString(inp.file_path)
  const cwd = asNonEmptyString(inp.cwd)
  const diff = typeof inp.diff === 'string' && inp.diff.length > 0 ? inp.diff : undefined
  const locations = Array.isArray(inp.locations)
    ? inp.locations.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
    : []
  const rawInput = asRecord(inp.raw_input) ?? undefined
  const truncated = Boolean(inp.truncated || req.plan_truncated)
  const sandboxBypass = Boolean(inp.sandbox_bypass)
  const allowDisabled = Boolean(req.allow_disabled || truncated)

  const rawOpts = Array.isArray(req.permission_suggestions) ? req.permission_suggestions : []
  const options: AgyAcpOption[] = []
  const seen = new Set<string>()
  for (const item of rawOpts) {
    const rec = asRecord(item)
    if (!rec) continue
    const optionId = asNonEmptyString(rec.option_id)
    if (!optionId || seen.has(optionId)) continue
    seen.add(optionId)
    options.push({
      option_id: optionId,
      name: asNonEmptyString(rec.name) ?? optionId,
      kind: asNonEmptyString(rec.kind),
    })
  }

  return {
    toolCallId: asNonEmptyString(inp.tool_call_id),
    toolName,
    title,
    kind: asNonEmptyString(inp.kind),
    command,
    filePath,
    cwd,
    diff,
    locations,
    rawInput,
    truncated,
    sandboxBypass,
    allowDisabled,
    options,
  }
}

function extractChoicesFromSchemaNode(node: Record<string, unknown>): AgyAcpFormChoice[] {
  const out: AgyAcpFormChoice[] = []
  const seen = new Set<string>()
  const push = (value: string, label?: string, description?: string) => {
    if (seen.has(value)) return
    seen.add(value)
    out.push({ value, label: label || value, ...(description ? { description } : {}) })
  }

  if (Array.isArray(node.enum)) {
    const enumNames = Array.isArray(node.enumNames) ? node.enumNames : undefined
    node.enum.forEach((v, idx) => {
      if (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean') {
        const strVal = String(v)
        const name = enumNames && typeof enumNames[idx] === 'string' ? enumNames[idx] : strVal
        push(strVal, name)
      }
    })
    return out
  }

  const variants = Array.isArray(node.oneOf)
    ? node.oneOf
    : Array.isArray(node.anyOf)
      ? node.anyOf
      : []
  for (const v of variants) {
    const rec = asRecord(v)
    if (!rec) continue
    if (rec.const !== undefined && (typeof rec.const === 'string' || typeof rec.const === 'number' || typeof rec.const === 'boolean')) {
      push(String(rec.const), asNonEmptyString(rec.title) ?? String(rec.const), asNonEmptyString(rec.description))
    } else if (Array.isArray(rec.enum) && rec.enum.length === 1) {
      const ev = rec.enum[0]
      if (typeof ev === 'string' || typeof ev === 'number' || typeof ev === 'boolean') {
        push(String(ev), asNonEmptyString(rec.title) ?? String(ev), asNonEmptyString(rec.description))
      }
    }
  }
  return out
}

export function parseAgyAcpFormView(req: ConvoPermissionRequest): AgyAcpFormView | null {
  if (!isAgyAcpFormRequest(req)) return null
  const inp = asRecord(req.tool_input) ?? {}
  const schema = asRecord(inp.requested_schema) ?? {}
  const props = asRecord(schema.properties) ?? {}
  const requiredSet = new Set(
    Array.isArray(schema.required) ? schema.required.filter((x): x is string => typeof x === 'string') : [],
  )
  const fields: AgyAcpFormField[] = []
  for (const [key, rawDef] of Object.entries(props)) {
    const def = asRecord(rawDef)
    if (!def) continue
    const title = asNonEmptyString(def.title) ?? key
    const description = asNonEmptyString(def.description)
    const required = requiredSet.has(key)
    const rawType = typeof def.type === 'string' ? def.type.toLowerCase() : ''

    if (rawType === 'array') {
      const itemsNode = asRecord(def.items) ?? {}
      const choices = extractChoicesFromSchemaNode(itemsNode)
      fields.push({
        key,
        title,
        description,
        required,
        fieldKind: choices.length > 0 ? 'multi_select' : 'string',
        choices: choices.length > 0 ? choices : undefined,
        defaultValue: def.default,
        minItems: typeof def.minItems === 'number' && Number.isFinite(def.minItems) ? def.minItems : undefined,
        maxItems: typeof def.maxItems === 'number' && Number.isFinite(def.maxItems) ? def.maxItems : undefined,
      })
      continue
    }

    const singleChoices = extractChoicesFromSchemaNode(def)
    if (singleChoices.length > 0) {
      fields.push({
        key,
        title,
        description,
        required,
        fieldKind: 'single_select',
        choices: singleChoices,
        defaultValue: def.default,
      })
      continue
    }

    if (rawType === 'boolean') {
      fields.push({
        key,
        title,
        description,
        required,
        fieldKind: 'boolean',
        defaultValue: def.default,
      })
      continue
    }

    if (rawType === 'integer' || rawType === 'number') {
      fields.push({
        key,
        title,
        description,
        required,
        fieldKind: rawType,
        defaultValue: def.default,
        minimum: typeof def.minimum === 'number' && Number.isFinite(def.minimum) ? def.minimum : undefined,
        maximum: typeof def.maximum === 'number' && Number.isFinite(def.maximum) ? def.maximum : undefined,
      })
      continue
    }

    fields.push({
      key,
      title,
      description,
      required,
      fieldKind: 'string',
      defaultValue: def.default,
    })
  }

  return {
    elicitationId: asNonEmptyString(inp.elicitation_id),
    toolCallId: asNonEmptyString(inp.tool_call_id),
    message: asNonEmptyString(inp.message) ?? asNonEmptyString(req.tool_name) ?? '',
    fields,
  }
}

export function initialAgyAcpFormValues(fields: readonly AgyAcpFormField[]): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const f of fields) {
    if (f.fieldKind === 'multi_select') {
      out[f.key] = Array.isArray(f.defaultValue)
        ? f.defaultValue.filter((x): x is string => typeof x === 'string')
        : []
    } else if (f.fieldKind === 'boolean') {
      out[f.key] = typeof f.defaultValue === 'boolean' ? f.defaultValue : false
    } else if (f.fieldKind === 'number' || f.fieldKind === 'integer') {
      out[f.key] = typeof f.defaultValue === 'number' && Number.isFinite(f.defaultValue) ? String(f.defaultValue) : ''
    } else if (f.fieldKind === 'single_select') {
      out[f.key] = typeof f.defaultValue === 'string' ? f.defaultValue : ''
    } else {
      out[f.key] = typeof f.defaultValue === 'string' ? f.defaultValue : ''
    }
  }
  return out
}

export function validateAgyAcpFormValues(
  fields: readonly AgyAcpFormField[],
  values: Readonly<Record<string, unknown>>,
): { valid: boolean; missingKeys: string[]; invalidKeys: string[] } {
  const missingKeys: string[] = []
  const invalidKeys: string[] = []

  for (const f of fields) {
    const raw = values[f.key]
    if (f.fieldKind === 'multi_select') {
      const arr = Array.isArray(raw) ? raw.filter((x): x is string => typeof x === 'string') : []
      if (f.required && arr.length === 0) {
        missingKeys.push(f.key)
        continue
      }
      if (f.minItems !== undefined && arr.length < f.minItems && (f.required || arr.length > 0)) {
        invalidKeys.push(f.key)
      } else if (f.maxItems !== undefined && arr.length > f.maxItems) {
        invalidKeys.push(f.key)
      }
      continue
    }
    if (f.fieldKind === 'boolean') {
      continue
    }
    if (f.fieldKind === 'number' || f.fieldKind === 'integer') {
      const s = typeof raw === 'number' ? String(raw) : typeof raw === 'string' ? raw.trim() : ''
      if (!s) {
        if (f.required) missingKeys.push(f.key)
        continue
      }
      const n = Number(s)
      if (!Number.isFinite(n) || (f.fieldKind === 'integer' && !Number.isInteger(n))) {
        invalidKeys.push(f.key)
        continue
      }
      if (f.minimum !== undefined && n < f.minimum) invalidKeys.push(f.key)
      else if (f.maximum !== undefined && n > f.maximum) invalidKeys.push(f.key)
      continue
    }
    const s = typeof raw === 'string' ? raw.trim() : ''
    if (f.required && !s) {
      missingKeys.push(f.key)
    }
  }

  return {
    valid: missingKeys.length === 0 && invalidKeys.length === 0,
    missingKeys,
    invalidKeys,
  }
}

export function buildAgyAcpAnswersMap(
  fields: readonly AgyAcpFormField[],
  values: Readonly<Record<string, unknown>>,
): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const f of fields) {
    const raw = values[f.key]
    if (f.fieldKind === 'multi_select') {
      const arr = Array.isArray(raw) ? raw.filter((x): x is string => typeof x === 'string') : []
      if (arr.length > 0 || f.required) out[f.key] = arr
    } else if (f.fieldKind === 'boolean') {
      out[f.key] = Boolean(raw)
    } else if (f.fieldKind === 'number' || f.fieldKind === 'integer') {
      const s = typeof raw === 'number' ? String(raw) : typeof raw === 'string' ? raw.trim() : ''
      if (s) {
        const n = Number(s)
        if (Number.isFinite(n)) out[f.key] = n
      }
    } else {
      const s = typeof raw === 'string' ? raw.trim() : ''
      if (s || f.required) out[f.key] = s
    }
  }
  return out
}
