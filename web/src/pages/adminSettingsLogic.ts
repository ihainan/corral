// Pure helpers for the admin System Settings page (validation, duration
// conversion, formatting, and dirty-state computation). Kept React-free so
// web/scripts/test-admin-settings.mjs can test every rule directly in Node.
import { hasKey, t, type I18nKey } from '../i18n'
import type { AdminSettingItem, AdminSystemSettingsResponse, AdminSystemStatus } from '../api'
import { formatPolicyDuration } from './pageText'

export const DISK_POLL_INTERVAL_MS = 2000

export const AUX_CONN_KEYS = ['aux_llm_base_url', 'aux_llm_model', 'aux_llm_api_key'] as const
export type AuxConnKey = (typeof AUX_CONN_KEYS)[number]

export function isAuxConnectionKey(key: string): key is AuxConnKey {
  return key === 'aux_llm_base_url' || key === 'aux_llm_model' || key === 'aux_llm_api_key'
}

export const SPEECH_CONN_KEYS = ['speech_base_url', 'speech_model', 'speech_api_key'] as const
export type SpeechConnKey = (typeof SPEECH_CONN_KEYS)[number]

export function isSpeechConnectionKey(key: string): key is SpeechConnKey {
  return key === 'speech_base_url' || key === 'speech_model' || key === 'speech_api_key'
}

export const AUX_THOUGHT_DEFAULT_KEYS = [
  'aux_llm_thought_default_enabled',
  'aux_llm_thought_default_mode',
  'aux_llm_thought_default_lang',
] as const
export type AuxThoughtDefaultKey = (typeof AUX_THOUGHT_DEFAULT_KEYS)[number]

export function isAuxThoughtDefaultKey(key: string): key is AuxThoughtDefaultKey {
  return (
    key === 'aux_llm_thought_default_enabled' ||
    key === 'aux_llm_thought_default_mode' ||
    key === 'aux_llm_thought_default_lang'
  )
}

export function shouldPollDiskStatus(status: AdminSystemStatus | null | undefined): boolean {
  return Boolean(status?.disk_usage_calculating)
}

// mergeStatusOnly replaces only the status section (used while polling async
// disk usage) so unsaved setting edits and field errors are never overwritten.
export function mergeStatusOnly(
  prev: AdminSystemSettingsResponse | null,
  nextStatus: AdminSystemStatus,
): AdminSystemSettingsResponse | null {
  if (!prev) return prev
  return { ...prev, status: nextStatus }
}

export type DurationUnit = 's' | 'm' | 'h' | 'd'

export interface DurationDraft {
  amount: string
  unit: DurationUnit
}

export type SettingDraftValue = boolean | string | DurationDraft
export type SettingDraftMap = Record<string, SettingDraftValue>

export const SETTING_GROUP_ORDER = ['aux_llm', 'speech', 'storage', 'sessions', 'security', 'features'] as const
export type SettingGroupKey = (typeof SETTING_GROUP_ORDER)[number]

export function isSystemSettingGroup(v: string | null | undefined): v is SettingGroupKey {
  return Boolean(v && (SETTING_GROUP_ORDER as readonly string[]).includes(v))
}

const GROUP_ITEM_ORDER: Record<SettingGroupKey, readonly string[]> = {
  aux_llm: [
    'aux_llm_base_url',
    'aux_llm_model',
    'aux_llm_api_key',
    'aux_llm_allow_user',
    'aux_llm_thought_default_enabled',
    'aux_llm_thought_default_mode',
    'aux_llm_thought_default_lang',
    'aux_llm_rate_limit_rpm',
    'aux_llm_daily_chars',
  ],
  speech: [
    'speech_base_url',
    'speech_model',
    'speech_api_key',
    'speech_allow_user',
    'speech_daily_minutes',
  ],
  storage: ['recording', 'recording_days', 'recording_max_mb', 'upload_max_mb'],
  sessions: ['max_sessions_per_user', 'ssh_max_sessions', 'detach_timeout'],
  security: ['login_idle_timeout', 'login_max_age', 'personal_access_tokens'],
  features: ['code_server', 'corrald_enabled', 'default_language', 'webhook_prefixes', 'reply_refusal_notify'],
}

export function normalizeSettingGroup(item: Pick<AdminSettingItem, 'group' | 'key'>): SettingGroupKey | string {
  switch (item.group) {
    case 'aux_llm':
      return 'aux_llm'
    case 'speech':
      return 'speech'
    case 'recording':
    case 'files':
    case 'storage':
      return 'storage'
    case 'sessions':
      return 'sessions'
    case 'auth':
    case 'security':
      return 'security'
    case 'features':
    case 'general':
      return 'features'
    default:
      return item.group
  }
}

// Common quick-select presets for numeric and duration system settings.
// All values match the backend's exact storage units (int days/MB/sessions,
// or seconds for durations) and stay strictly within backend validation bounds.
export const SETTING_PRESETS: Record<string, readonly number[]> = {
  aux_llm_rate_limit_rpm: [0, 15, 30, 60],
  aux_llm_daily_chars: [0, 200000, 500000, 1000000],
  speech_daily_minutes: [0, 30, 60, 120],
  recording_days: [7, 30, 90, 180, 365],
  recording_max_mb: [50, 200, 500, 1024],
  upload_max_mb: [10, 50, 100, 500, 1024],
  max_sessions_per_user: [5, 10, 20, 50],
  ssh_max_sessions: [9, 20, 50],
  detach_timeout: [3600, 28800, 86400, 259200, 604800], // 1h, 8h, 24h, 3d, 7d
  login_idle_timeout: [86400, 604800, 1209600, 2592000], // 1d, 7d, 14d, 30d
  login_max_age: [604800, 2592000, 7776000, 15552000], // 7d, 30d, 90d, 180d
}

export function getSettingPresets(key: string): readonly number[] | null {
  return SETTING_PRESETS[key] ?? null
}

export function formatPresetChipLabel(
  item: Pick<AdminSettingItem, 'key' | 'type' | 'unit'>,
  value: number,
): string {
  if (item.type === 'duration') {
    if (item.key === 'detach_timeout' && value === 86400) {
      return t('dur.h', { h: 24 })
    }
    return formatPolicyDuration(value)
  }
  if (item.key === 'speech_daily_minutes') {
    if (value === 0) return t('admin.sysSettings.speechDailyUnlimited')
    return t('admin.sysSettings.unitVal.minutes', { n: value })
  }
  if (item.key === 'aux_llm_rate_limit_rpm') {
    if (value === 0) return t('admin.sysSettings.speechDailyUnlimited')
    return t('admin.sysSettings.unitVal.rpm', { n: value })
  }
  if (item.key === 'aux_llm_daily_chars') {
    if (value === 0) return t('admin.sysSettings.speechDailyUnlimited')
    return t('admin.sysSettings.unitVal.chars', { n: value })
  }
  if (item.unit === 'days') return t('admin.sysSettings.unitVal.days', { n: value })
  if (item.unit === 'mb') return t('admin.sysSettings.unitVal.mb', { n: value })
  if (item.unit === 'minutes') return t('admin.sysSettings.unitVal.minutes', { n: value })
  if (item.unit === 'rpm') return t('admin.sysSettings.unitVal.rpm', { n: value })
  if (item.unit === 'chars') return t('admin.sysSettings.unitVal.chars', { n: value })
  return String(value)
}

export function draftValueForPreset(
  item: Pick<AdminSettingItem, 'key' | 'type'>,
  value: number,
): SettingDraftValue {
  if (item.type === 'duration') {
    if (item.key === 'detach_timeout' && value === 86400) {
      return { amount: '24', unit: 'h' }
    }
    return decomposeDuration(value)
  }
  return String(value)
}

export function matchesSettingPreset(
  item: Pick<AdminSettingItem, 'key' | 'type'>,
  draftVal: SettingDraftValue | undefined,
): number | null {
  const presets = getSettingPresets(item.key)
  if (!presets) return null
  if (item.type === 'duration') {
    if (typeof draftVal !== 'object' || draftVal === null) return null
    const secs = composeDurationSeconds(draftVal)
    if (secs === null) return null
    return presets.includes(secs) ? secs : null
  }
  if (item.type === 'int') {
    const raw = typeof draftVal === 'string' ? draftVal.trim() : ''
    if (!/^-?\d+$/.test(raw)) return null
    const n = Number(raw)
    if (!Number.isSafeInteger(n)) return null
    return presets.includes(n) ? n : null
  }
  return null
}

export function isCustomInputVisible(
  item: Pick<AdminSettingItem, 'key' | 'type'>,
  draftVal: SettingDraftValue | undefined,
  customExpanded: boolean,
): boolean {
  if (!getSettingPresets(item.key)) return true
  if (customExpanded) return true
  return matchesSettingPreset(item, draftVal) === null
}

/**
 * Computes which preset-backed settings should start with the custom input
 * expanded (because their initial value is not one of the preset options).
 * Once expanded, the custom input stays open across typing until the user
 * explicitly selects a preset chip or resets/discards.
 */
export function initialCustomExpandedFromSettings(
  items: AdminSettingItem[],
  draft: SettingDraftMap = draftFromSettings(items),
): Record<string, boolean> {
  const out: Record<string, boolean> = {}
  for (const item of items) {
    if (getSettingPresets(item.key) && matchesSettingPreset(item, draft[item.key]) === null) {
      out[item.key] = true
    }
  }
  return out
}

export function syncCustomExpandedOnReset(
  prev: Record<string, boolean>,
  nextItems: AdminSettingItem[],
  resetKey: string,
): Record<string, boolean> {
  const item = nextItems.find((x) => x.key === resetKey)
  const next = { ...prev }
  if (item && getSettingPresets(item.key) && matchesSettingPreset(item, draftValueFromItem(item)) === null) {
    next[resetKey] = true
  } else {
    delete next[resetKey]
  }
  return next
}

export function syncCustomExpandedOnDefault(
  prev: Record<string, boolean>,
  item: AdminSettingItem,
): Record<string, boolean> {
  const next = { ...prev }
  if (getSettingPresets(item.key) && matchesSettingPreset(item, draftValueFromDefault(item)) === null) {
    next[item.key] = true
  } else {
    delete next[item.key]
  }
  return next
}

/**
 * Computes chip active state and custom input visibility for a preset-backed
 * setting. While the custom input is open, typing a value that happens to equal
 * a preset highlights only that preset chip WITHOUT collapsing the input.
 */
export function presetChipStates(
  item: Pick<AdminSettingItem, 'key' | 'type'>,
  draftVal: SettingDraftValue | undefined,
  customExpanded: boolean,
): {
  matchedPreset: number | null
  showCustomInput: boolean
  customChipActive: boolean
} {
  const matchedPreset = matchesSettingPreset(item, draftVal)
  const showCustomInput = isCustomInputVisible(item, draftVal, customExpanded)
  return {
    matchedPreset,
    showCustomInput,
    customChipActive: showCustomInput && matchedPreset === null,
  }
}

const THOUGHT_LANG_LABELS: Record<string, string> = {
  'zh-CN': '简体中文',
  'zh-TW': '繁體中文',
  en: 'English',
  ja: '日本語',
  ko: '한국어',
  fr: 'Français',
  de: 'Deutsch',
  es: 'Español',
}

const UNIT_SECONDS: Record<DurationUnit, number> = {
  s: 1,
  m: 60,
  h: 3600,
  d: 86400,
}

export function decomposeDuration(seconds: number): DurationDraft {
  const s = Math.max(0, Math.round(seconds))
  if (s > 0 && s % 86400 === 0) return { amount: String(s / 86400), unit: 'd' }
  if (s > 0 && s % 3600 === 0) return { amount: String(s / 3600), unit: 'h' }
  if (s > 0 && s % 60 === 0) return { amount: String(s / 60), unit: 'm' }
  return { amount: String(s), unit: 's' }
}

export function composeDurationSeconds(draft: DurationDraft): number | null {
  const raw = draft.amount.trim()
  if (!/^\d+$/.test(raw)) return null
  const n = Number(raw)
  if (!Number.isSafeInteger(n) || n <= 0) return null
  const secs = n * UNIT_SECONDS[draft.unit]
  return Number.isSafeInteger(secs) ? secs : null
}

export function draftValueFromItem(item: AdminSettingItem): SettingDraftValue {
  if (item.type === 'bool') return Boolean(item.value)
  if (item.type === 'duration') return decomposeDuration(Number(item.value) || 0)
  if (item.type === 'secret') return ''
  return String(item.value ?? '')
}

export function draftValueFromDefault(item: AdminSettingItem): SettingDraftValue {
  if (item.type === 'bool') return Boolean(item.default_value)
  if (item.type === 'duration') return decomposeDuration(Number(item.default_value) || 0)
  if (item.type === 'secret') return ''
  return String(item.default_value ?? '')
}

export function draftFromSettings(items: AdminSettingItem[]): SettingDraftMap {
  const out: SettingDraftMap = {}
  for (const item of items) {
    out[item.key] = draftValueFromItem(item)
  }
  return out
}

// mergeKeysIntoDraft updates only the named keys (and any locked items) from
// nextItems while preserving unsaved edits on all other settings.
export function mergeKeysIntoDraft(
  prevDraft: SettingDraftMap,
  nextItems: AdminSettingItem[],
  keys: readonly string[],
): SettingDraftMap {
  const target = new Set(keys)
  const out: SettingDraftMap = { ...prevDraft }
  for (const item of nextItems) {
    if (target.has(item.key) || item.locked || !(item.key in out)) {
      out[item.key] = draftValueFromItem(item)
    }
  }
  return out
}

// mergeResetIntoDraft updates only the reset key (and any locked items) from
// nextItems while preserving unsaved edits on all other settings.
export function mergeResetIntoDraft(
  prevDraft: SettingDraftMap,
  nextItems: AdminSettingItem[],
  resetKey: string,
): SettingDraftMap {
  return mergeKeysIntoDraft(prevDraft, nextItems, [resetKey])
}

export function clearFieldError(
  prevErrors: Record<string, string>,
  key: string,
): Record<string, string> {
  if (!(key in prevErrors)) return prevErrors
  const next = { ...prevErrors }
  delete next[key]
  return next
}

export function isWebhookPrefixesKey(key: string): boolean {
  return key === 'webhook_prefixes'
}

export function splitWebhookPrefixes(raw: string): string[] {
  return raw
    .split(/[\r\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function validateWebhookPrefixesDraft(raw: string): ValidationResult {
  if (raw.length > 16384) {
    return { ok: false, error: t('admin.sysSettings.err.tooLong') }
  }
  const items = splitWebhookPrefixes(raw)
  if (items.length === 0) {
    return { ok: true, value: '' }
  }
  if (items.length > 64) {
    return { ok: false, error: t('admin.sysSettings.err.webhookPrefixesTooMany') }
  }
  const seen = new Set<string>()
  const normalized: string[] = []
  for (const p of items) {
    if (p.includes('?') || p.includes('#') || /\s/.test(p)) {
      return { ok: false, error: t('admin.sysSettings.err.webhookPrefixInvalid', { prefix: p }) }
    }
    const schemeEnd = p.indexOf('://')
    const rawPath = schemeEnd >= 0 ? p.slice(schemeEnd + 3).replace(/^[^/]*/, '') : ''
    if (rawPath.split('/').some((seg) => seg === '.' || seg === '..')) {
      return { ok: false, error: t('admin.sysSettings.err.webhookPrefixInvalid', { prefix: p }) }
    }
    try {
      const u = new URL(p)
      if ((u.protocol !== 'https:' && u.protocol !== 'http:') || !u.hostname || u.username || u.password) {
        return { ok: false, error: t('admin.sysSettings.err.webhookPrefixInvalid', { prefix: p }) }
      }
      const segs = u.pathname.split('/')
      if (segs.some((seg) => seg === '.' || seg === '..')) {
        return { ok: false, error: t('admin.sysSettings.err.webhookPrefixInvalid', { prefix: p }) }
      }
      let path = u.pathname || '/'
      if (!path.endsWith('/')) path += '/'
      const canonical = `${u.protocol}//${u.host.toLowerCase()}${path}`
      if (!seen.has(canonical)) {
        seen.add(canonical)
        normalized.push(canonical)
      }
    } catch {
      return { ok: false, error: t('admin.sysSettings.err.webhookPrefixInvalid', { prefix: p }) }
    }
  }
  return { ok: true, value: normalized.join('\n') }
}

export function appendWebhookPrefix(raw: string, prefix: string): string {
  const existing = splitWebhookPrefixes(raw)
  const target = prefix.trim()
  if (!target) return raw
  const res = validateWebhookPrefixesDraft(target)
  const canonical = res.ok && typeof res.value === 'string' ? res.value : target
  const existingNorm = new Set(
    existing.map((e) => {
      const r = validateWebhookPrefixesDraft(e)
      return r.ok && typeof r.value === 'string' ? r.value : e
    }),
  )
  if (existingNorm.has(canonical)) return existing.join('\n')
  return [...existing, target].join('\n')
}

export const WEBHOOK_PREFIX_PRESETS: readonly { id: string; labelKey: I18nKey; prefix: string }[] = [
  { id: 'bark', labelKey: 'push.channel.bark', prefix: 'https://api.day.app/' },
  { id: 'dingtalk', labelKey: 'push.channel.dingtalk', prefix: 'https://oapi.dingtalk.com/robot/send/' },
  { id: 'wecom', labelKey: 'push.channel.wecom', prefix: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send/' },
  { id: 'feishu', labelKey: 'push.channel.feishu', prefix: 'https://open.feishu.cn/open-apis/bot/v2/hook/' },
  { id: 'telegram', labelKey: 'push.channel.telegram', prefix: 'https://api.telegram.org/' },
  { id: 'ntfy', labelKey: 'push.channel.ntfy', prefix: 'https://ntfy.sh/' },
  { id: 'slack', labelKey: 'push.channel.slack', prefix: 'https://hooks.slack.com/services/' },
  { id: 'discord', labelKey: 'push.channel.discord', prefix: 'https://discord.com/api/webhooks/' },
]

export function isSettingControlDisabled(item: AdminSettingItem, busy: boolean): boolean {
  return busy || item.locked
}

export function canResetSetting(item: AdminSettingItem, busy: boolean): boolean {
  return !busy && !item.locked && item.source === 'db'
}

export function isDifferentFromDefault(item: Pick<AdminSettingItem, 'type' | 'value' | 'default_value'>): boolean {
  if (item.type === 'secret') {
    return Boolean(item.value) !== Boolean(item.default_value)
  }
  return item.value !== item.default_value
}

function pairedKeyEnvForURL(key: string): string {
  if (key === 'aux_llm_base_url') return 'CORRAL_AUX_LLM_API_KEY'
  if (key === 'speech_base_url') return 'CORRAL_SPEECH_API_KEY'
  return ''
}

export function settingLockText(item: AdminSettingItem): string {
  if (!item.locked) return ''
  if (item.lock_reason === 'env') {
    return t('admin.sysSettings.lockedByEnvShort')
  }
  if (item.lock_reason === 'key_env_override') {
    const keyEnv = pairedKeyEnvForURL(item.key)
    return t('admin.sysSettings.lockedByKeyEnvShort', { keyEnv, urlEnv: item.env })
  }
  if (item.lock_reason === 'restart_required') {
    return t('admin.sysSettings.lockedRestartShort')
  }
  return t('admin.sysSettings.lockedGeneric')
}

export function settingLockTooltip(item: AdminSettingItem): string {
  if (!item.locked) return ''
  if (item.lock_reason === 'env' && item.env) {
    return t('admin.sysSettings.lockedByEnv', { env: item.env })
  }
  if (item.lock_reason === 'key_env_override') {
    const keyEnv = pairedKeyEnvForURL(item.key)
    return t('admin.sysSettings.lockedByKeyEnv', { keyEnv, urlEnv: item.env })
  }
  if (item.lock_reason === 'restart_required') {
    return t('admin.sysSettings.lockedRestart')
  }
  return settingLockText(item)
}

export function settingInfoDetails(item: AdminSettingItem): string[] {
  const lines: string[] = []
  const range = formatSettingRange(item)
  if (range) lines.push(range)
  if (item.locked && item.lock_reason === 'env' && item.env) {
    lines.push(t('admin.sysSettings.envVarInfo', { env: item.env }))
  } else if (item.locked && item.lock_reason === 'key_env_override') {
    const keyEnv = pairedKeyEnvForURL(item.key)
    lines.push(t('admin.sysSettings.lockedByKeyEnv', { keyEnv, urlEnv: item.env }))
  } else if (item.locked && item.lock_reason === 'restart_required') {
    lines.push(t('admin.sysSettings.lockedRestart'))
  } else if (!item.locked && isDifferentFromDefault(item)) {
    lines.push(t('admin.sysSettings.defaultInfo', { value: formatSettingValue(item, item.default_value) }))
  }
  return lines
}

export function settingSourceLabel(source: AdminSettingItem['source']): string {
  if (source === 'env') return t('admin.sysSettings.source.env')
  if (source === 'db') return t('admin.sysSettings.source.db')
  return t('admin.sysSettings.source.default')
}

export function formatBytes(bytes: number): string {
  const n = Math.max(0, Number.isFinite(bytes) ? bytes : 0)
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  if (i === 0) return `${Math.round(v)} B`
  return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`
}

export function formatUptime(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  if (s < 60) return t('dur.s', { s })
  return formatPolicyDuration(s)
}

export function enumOptionLabel(item: AdminSettingItem, opt: string): string {
  if (item.key === 'default_language') {
    if (opt === 'zh-CN') return t('admin.sysSettings.lang.zhCN')
    if (opt === 'en') return t('admin.sysSettings.lang.en')
    return t('admin.sysSettings.lang.auto')
  }
  if (item.key === 'aux_llm_thought_default_mode') {
    return opt === 'summarize' ? t('settings.translateModeSummarize') : t('settings.translateModeTranslate')
  }
  if (item.key === 'aux_llm_thought_default_lang') {
    return THOUGHT_LANG_LABELS[opt] ?? opt
  }
  return opt
}

export function formatSettingValue(item: AdminSettingItem, rawVal: unknown = item.value): string {
  if (item.type === 'secret') {
    if (rawVal) {
      if (rawVal === item.value && item.secret_hint) {
        return t('admin.sysSettings.secretSetHint', { hint: item.secret_hint })
      }
      return t('admin.sysSettings.secretSet')
    }
    return t('admin.sysSettings.secretUnset')
  }
  if (item.type === 'bool') {
    return rawVal ? t('admin.sysSettings.on') : t('admin.sysSettings.off')
  }
  if (item.type === 'duration') {
    return formatPolicyDuration(Number(rawVal) || 0)
  }
  if (item.type === 'enum') {
    return enumOptionLabel(item, String(rawVal ?? ''))
  }
  if (item.type === 'string') {
    const s = String(rawVal ?? '').trim()
    return s || t('admin.sysSettings.unset')
  }
  const num = String(rawVal ?? '')
  if (
    (item.key === 'speech_daily_minutes' || item.key === 'aux_llm_rate_limit_rpm' || item.key === 'aux_llm_daily_chars') &&
    Number(rawVal) === 0
  ) {
    return t('admin.sysSettings.speechDailyUnlimited')
  }
  if (item.unit === 'days') return t('admin.sysSettings.unitVal.days', { n: num })
  if (item.unit === 'mb') return t('admin.sysSettings.unitVal.mb', { n: num })
  if (item.unit === 'minutes') return t('admin.sysSettings.unitVal.minutes', { n: num })
  if (item.unit === 'sessions') return t('admin.sysSettings.unitVal.sessions', { n: num })
  if (item.unit === 'rpm') return t('admin.sysSettings.unitVal.rpm', { n: num })
  if (item.unit === 'chars') return t('admin.sysSettings.unitVal.chars', { n: num })
  return num
}

export function formatSettingRange(item: AdminSettingItem): string {
  if (item.type === 'int' && item.min !== undefined && item.max !== undefined) {
    if (item.unit === 'days') return t('admin.sysSettings.range.days', { min: item.min, max: item.max })
    if (item.unit === 'mb') return t('admin.sysSettings.range.mb', { min: item.min, max: item.max })
    if (item.unit === 'minutes') return t('admin.sysSettings.range.minutes', { min: item.min, max: item.max })
    if (item.unit === 'sessions') return t('admin.sysSettings.range.sessions', { min: item.min, max: item.max })
    if (item.unit === 'rpm') return t('admin.sysSettings.range.rpm', { min: item.min, max: item.max })
    if (item.unit === 'chars') return t('admin.sysSettings.range.chars', { min: item.min, max: item.max })
    return t('admin.sysSettings.range.int', { min: item.min, max: item.max })
  }
  if (item.type === 'duration' && item.min !== undefined && item.max !== undefined) {
    return t('admin.sysSettings.range.duration', {
      min: formatPolicyDuration(item.min),
      max: formatPolicyDuration(item.max),
    })
  }
  if (item.type === 'bool') {
    return ''
  }
  if (item.type === 'enum' && item.key === 'default_language') {
    return t('admin.sysSettings.range.language')
  }
  return ''
}

export type ValidationResult =
  | { ok: true; value: boolean | number | string }
  | { ok: false; error: string }

export function validateSettingDraft(item: AdminSettingItem, draftVal: SettingDraftValue | undefined): ValidationResult {
  if (item.locked) {
    return { ok: true, value: item.value }
  }
  if (item.type === 'bool') {
    return { ok: true, value: Boolean(draftVal) }
  }
  if (item.type === 'int') {
    const raw = typeof draftVal === 'string' ? draftVal.trim() : ''
    if (!/^-?\d+$/.test(raw)) {
      return { ok: false, error: t('admin.sysSettings.err.integer') }
    }
    const n = Number(raw)
    if (!Number.isSafeInteger(n)) {
      return { ok: false, error: t('admin.sysSettings.err.integer') }
    }
    if ((item.min !== undefined && n < item.min) || (item.max !== undefined && n > item.max)) {
      return {
        ok: false,
        error: t('admin.sysSettings.err.range', { range: formatSettingRange(item) }),
      }
    }
    return { ok: true, value: n }
  }
  if (item.type === 'duration') {
    const d = typeof draftVal === 'object' && draftVal !== null ? draftVal : decomposeDuration(Number(item.value) || 0)
    const secs = composeDurationSeconds(d)
    if (secs === null) {
      return { ok: false, error: t('admin.sysSettings.err.duration') }
    }
    if ((item.min !== undefined && secs < item.min) || (item.max !== undefined && secs > item.max)) {
      return {
        ok: false,
        error: t('admin.sysSettings.err.range', { range: formatSettingRange(item) }),
      }
    }
    return { ok: true, value: secs }
  }
  if (item.type === 'enum') {
    const s = typeof draftVal === 'string' ? draftVal : ''
    if (item.options && !item.options.includes(s)) {
      return { ok: false, error: t('admin.sysSettings.err.option') }
    }
    return { ok: true, value: s }
  }
  if (item.type === 'string') {
    const s = typeof draftVal === 'string' ? draftVal.trim() : ''
    if (item.key === 'aux_llm_base_url' || item.key === 'speech_base_url') {
      if (s === '') return { ok: true, value: '' }
      if (s.length > 512) return { ok: false, error: t('admin.sysSettings.err.tooLong') }
      if (s.includes('?') || s.includes('#')) return { ok: false, error: t('admin.sysSettings.err.url') }
      try {
        const u = new URL(s)
        if (
          (u.protocol !== 'http:' && u.protocol !== 'https:') ||
          !u.hostname ||
          u.hostname.includes('%') ||
          u.username ||
          u.password ||
          u.search !== '' ||
          u.hash !== ''
        ) {
          return { ok: false, error: t('admin.sysSettings.err.url') }
        }
      } catch {
        return { ok: false, error: t('admin.sysSettings.err.url') }
      }
      return { ok: true, value: s.replace(/\/+$/, '') }
    }
    if ((item.key === 'aux_llm_model' || item.key === 'speech_model') && s.length > 128) {
      return { ok: false, error: t('admin.sysSettings.err.tooLong') }
    }
    if (item.key === 'webhook_prefixes') {
      return validateWebhookPrefixesDraft(s)
    }
    return { ok: true, value: s }
  }
  if (item.type === 'secret') {
    const s = typeof draftVal === 'string' ? draftVal.trim() : ''
    if (s.length > 4096) {
      return { ok: false, error: t('admin.sysSettings.err.tooLong') }
    }
    return { ok: true, value: s }
  }
  return { ok: true, value: item.value }
}

export function collectSettingsChanges(
  items: AdminSettingItem[],
  draft: SettingDraftMap,
  pendingResets?: ReadonlySet<string>,
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
  dirtyKeys: string[]
  resetKeys: string[]
} {
  const values: Record<string, boolean | number | string> = {}
  const errors: Record<string, string> = {}
  const dirtyKeys: string[] = []
  const resetKeys: string[] = []
  for (const item of items) {
    if (item.locked) continue
    if (pendingResets?.has(item.key) && item.source === 'db') {
      resetKeys.push(item.key)
      dirtyKeys.push(item.key)
      continue
    }
    const res = validateSettingDraft(item, draft[item.key])
    if (!res.ok) {
      errors[item.key] = res.error
      dirtyKeys.push(item.key)
      continue
    }
    if (item.type === 'secret') {
      if (typeof res.value === 'string' && res.value !== '') {
        values[item.key] = res.value
        dirtyKeys.push(item.key)
      }
      continue
    }
    if (res.value !== item.value) {
      values[item.key] = res.value
      dirtyKeys.push(item.key)
    }
  }
  return { values, errors, dirtyKeys, resetKeys }
}

// collectPageSettingsChanges collects dirty changes for inline page settings
// (excluding keys edited in dedicated modal dialogs: auxiliary model connection
// and new-user thinking defaults).
export function collectPageSettingsChanges(
  items: AdminSettingItem[],
  draft: SettingDraftMap,
  pendingResets?: ReadonlySet<string>,
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
  dirtyKeys: string[]
  resetKeys: string[]
} {
  return collectSettingsChanges(
    items.filter(
      (x) =>
        !isAuxConnectionKey(x.key) &&
        !isAuxThoughtDefaultKey(x.key) &&
        !isSpeechConnectionKey(x.key),
    ),
    draft,
    pendingResets,
  )
}

export function collectGroupSettingsChanges(
  items: AdminSettingItem[],
  group: SettingGroupKey,
  draft: SettingDraftMap,
  pendingResets?: ReadonlySet<string>,
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
  dirtyKeys: string[]
  resetKeys: string[]
} {
  return collectPageSettingsChanges(
    items.filter((x) => normalizeSettingGroup(x) === group),
    draft,
    pendingResets,
  )
}

export function formatSystemGroupSummary(opts: {
  group: SettingGroupKey
  items: AdminSettingItem[]
  securityPolicy?: { require_totp?: boolean; forbid_saved_password?: boolean } | null
  speechProvider?: string
}): string {
  const byKey = new Map(opts.items.map((x) => [x.key, x]))
  switch (opts.group) {
    case 'aux_llm': {
      const baseUrl = String(byKey.get('aux_llm_base_url')?.value ?? '').trim()
      const model = String(byKey.get('aux_llm_model')?.value ?? '').trim()
      if (!baseUrl || !model) return t('admin.sysSettings.summary.unconfigured')
      return `${t('admin.sysSettings.summary.connected')} · ${model}`
    }
    case 'speech': {
      const baseUrl = String(byKey.get('speech_base_url')?.value ?? '').trim()
      const model = String(byKey.get('speech_model')?.value ?? '').trim()
      if (!baseUrl || !model) return t('admin.sysSettings.summary.unconfigured')
      if (opts.speechProvider) return `${opts.speechProvider} · ${t('admin.sysSettings.summary.enabled')}`
      return `${t('admin.sysSettings.summary.connected')} · ${model}`
    }
    case 'storage': {
      const recOn = Boolean(byKey.get('recording')?.value)
      if (!recOn) return t('admin.sysSettings.summary.recordingOff')
      const days = Number(byKey.get('recording_days')?.value ?? 30)
      return t('admin.sysSettings.summary.recordingDays', { days })
    }
    case 'sessions': {
      const maxItem = byKey.get('max_sessions_per_user')
      if (!maxItem) return ''
      return t('admin.sysSettings.summary.maxSessions', { n: Number(maxItem.value) })
    }
    case 'security': {
      const parts: string[] = []
      if (opts.securityPolicy?.require_totp) parts.push(t('admin.sysSettings.summary.requireTotp'))
      if (opts.securityPolicy?.forbid_saved_password) parts.push(t('admin.sysSettings.summary.forbidPw'))
      return parts.join(' · ')
    }
    case 'features': {
      const parts: string[] = []
      if (Boolean(byKey.get('code_server')?.value)) parts.push(t('admin.sysSettings.summary.codeServer'))
      if (Boolean(byKey.get('corrald_enabled')?.value)) parts.push(t('admin.sysSettings.summary.corrald'))
      return parts.join(' · ')
    }
  }
}

export interface PendingSettingChangeSummary {
  key: string
  label: string
  summary: string
  isReset: boolean
}

export function describePendingSettingChange(
  item: AdminSettingItem,
  draftVal: SettingDraftValue | undefined,
  resetPending: boolean,
): PendingSettingChangeSummary {
  const label = settingLabel(item.key)
  if (resetPending) {
    return {
      key: item.key,
      label,
      summary: t('admin.sysSettings.changeResetTo', { value: formatSettingValue(item, item.default_value) }),
      isReset: true,
    }
  }
  const res = validateSettingDraft(item, draftVal)
  if (!res.ok) {
    return { key: item.key, label, summary: res.error, isReset: false }
  }
  return {
    key: item.key,
    label,
    summary: t('admin.sysSettings.changeArrow', {
      old: formatSettingValue(item, item.value),
      next: formatSettingValue(item, res.value),
    }),
    isReset: false,
  }
}

export interface AuxThoughtDefaultsDraft {
  enabled: boolean
  mode: string
  lang: string
}

/**
 * Unconditionally resets the given key in the "Defaults for new users" dialog
 * draft to the server-returned item value after DELETE /api/admin/settings/:key
 * succeeds (even when the deleted DB override had the same value as the default).
 */
export function applyResetToAuxDefaultsDraft(
  prev: AuxThoughtDefaultsDraft,
  updatedItem: Pick<AdminSettingItem, 'key' | 'value'>,
): AuxThoughtDefaultsDraft {
  if (updatedItem.key === 'aux_llm_thought_default_enabled') {
    return { ...prev, enabled: Boolean(updatedItem.value) }
  }
  if (updatedItem.key === 'aux_llm_thought_default_mode') {
    return { ...prev, mode: String(updatedItem.value ?? 'translate') }
  }
  if (updatedItem.key === 'aux_llm_thought_default_lang') {
    return { ...prev, lang: String(updatedItem.value ?? 'zh-CN') }
  }
  return prev
}

export function buildAuxThoughtDefaultsSavePayload(
  items: AdminSettingItem[],
  val: AuxThoughtDefaultsDraft,
  pendingResets?: ReadonlySet<string>,
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
  resetKeys: string[]
} {
  const targetItems = items.filter((x) => isAuxThoughtDefaultKey(x.key))
  const subDraft: SettingDraftMap = {
    aux_llm_thought_default_enabled: val.enabled,
    aux_llm_thought_default_mode: val.mode,
    aux_llm_thought_default_lang: val.lang,
  }
  const { values, errors, resetKeys } = collectSettingsChanges(targetItems, subDraft, pendingResets)
  return { values, errors, resetKeys }
}

export function formatAuxThoughtDefaultsSummary(items: AdminSettingItem[]): string {
  const byKey = new Map(items.map((x) => [x.key, x]))
  const enItem = byKey.get('aux_llm_thought_default_enabled')
  const modeItem = byKey.get('aux_llm_thought_default_mode')
  const langItem = byKey.get('aux_llm_thought_default_lang')
  const parts: string[] = []
  if (enItem) {
    parts.push(t(enItem.value ? 'admin.sysSettings.auxDefaults.summaryOn' : 'admin.sysSettings.auxDefaults.summaryOff'))
  }
  if (modeItem) {
    parts.push(enumOptionLabel(modeItem, String(modeItem.value ?? 'translate')))
  }
  if (langItem) {
    parts.push(enumOptionLabel(langItem, String(langItem.value ?? 'zh-CN')))
  }
  return parts.join(' · ')
}

// buildAuxConnSavePayload validates and collects ONLY the three auxiliary model
// connection keys (base_url, model, api_key) for atomic PUT /api/admin/settings.
// Leaving apiKey empty omits aux_llm_api_key so the server preserves the stored key,
// unless clearKey is explicitly set (in which case aux_llm_api_key is sent as '' to
// clear the stored key atomically on save).
export function buildAuxConnSavePayload(
  items: AdminSettingItem[],
  val: { baseUrl: string; model: string; apiKey: string; clearKey?: boolean },
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
} {
  const connItems = items.filter((x) => isAuxConnectionKey(x.key))
  const connDraft: SettingDraftMap = {
    aux_llm_base_url: val.baseUrl,
    aux_llm_model: val.model,
    aux_llm_api_key: val.apiKey,
  }
  const { values, errors } = collectSettingsChanges(connItems, connDraft)
  if (val.clearKey && !val.apiKey.trim()) {
    const keyItem = connItems.find((x) => x.key === 'aux_llm_api_key')
    if (keyItem && !keyItem.locked && Boolean(keyItem.value)) {
      values.aux_llm_api_key = ''
    }
  }
  return { values, errors }
}

export function buildSpeechConnSavePayload(
  items: AdminSettingItem[],
  val: { baseUrl: string; model: string; apiKey: string; clearKey?: boolean },
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
} {
  const connItems = items.filter((x) => isSpeechConnectionKey(x.key))
  const connDraft: SettingDraftMap = {
    speech_base_url: val.baseUrl,
    speech_model: val.model,
    speech_api_key: val.apiKey,
  }
  const { values, errors } = collectSettingsChanges(connItems, connDraft)
  if (val.clearKey && !val.apiKey.trim()) {
    const keyItem = connItems.find((x) => x.key === 'speech_api_key')
    if (keyItem && !keyItem.locked && Boolean(keyItem.value)) {
      values.speech_api_key = ''
    }
  }
  return { values, errors }
}

export interface SpeechTestPayload {
  base_url?: string
  model?: string
  api_key?: string
  clear_key?: boolean
}

export function buildSpeechConnTestPayload(
  items: AdminSettingItem[],
  val: { baseUrl: string; model: string; apiKey: string; clearKey?: boolean },
): { canTest: boolean; payload: SpeechTestPayload } {
  const byKey = new Map(items.map((x) => [x.key, x]))
  const urlItem = byKey.get('speech_base_url')
  const modelItem = byKey.get('speech_model')
  const keyItem = byKey.get('speech_api_key')

  const urlRes = urlItem ? validateSettingDraft(urlItem, val.baseUrl) : { ok: true as const, value: val.baseUrl.trim() }
  const modelRes = modelItem ? validateSettingDraft(modelItem, val.model) : { ok: true as const, value: val.model.trim() }
  const keyRes = keyItem ? validateSettingDraft(keyItem, val.apiKey) : { ok: true as const, value: val.apiKey.trim() }

  const effectiveURL = urlRes.ok ? String(urlRes.value ?? '').trim() : ''
  const effectiveModel = modelRes.ok ? String(modelRes.value ?? '').trim() : ''
  const canTest = Boolean(urlRes.ok && modelRes.ok && keyRes.ok && effectiveURL && effectiveModel)

  const payload: SpeechTestPayload = {}
  if (!urlItem?.locked && effectiveURL) payload.base_url = effectiveURL
  if (!modelItem?.locked && effectiveModel) payload.model = effectiveModel
  if (!keyItem?.locked && keyRes.ok && typeof keyRes.value === 'string' && keyRes.value !== '') {
    payload.api_key = keyRes.value
  } else if (!keyItem?.locked && val.clearKey) {
    payload.clear_key = true
  }
  return { canTest, payload }
}

export function buildAuxConnTestPayload(
  items: AdminSettingItem[],
  draft: SettingDraftMap,
  val: { baseUrl: string; model: string; apiKey: string; clearKey?: boolean },
): { canTest: boolean; payload: AuxLLMTestPayload } {
  return buildAuxLLMTestState(
    items,
    {
      ...draft,
      aux_llm_base_url: val.baseUrl,
      aux_llm_model: val.model,
      aux_llm_api_key: val.apiKey,
    },
    val.clearKey,
  )
}

export interface AuxLLMTestPayload {
  base_url?: string
  model?: string
  api_key?: string
  clear_key?: boolean
  mode?: string
  target_lang?: string
}

export function buildAuxLLMTestState(
  items: AdminSettingItem[],
  draft: SettingDraftMap,
  clearKey?: boolean,
): { canTest: boolean; payload: AuxLLMTestPayload } {
  const byKey = new Map(items.map((x) => [x.key, x]))
  const urlItem = byKey.get('aux_llm_base_url')
  const modelItem = byKey.get('aux_llm_model')
  const keyItem = byKey.get('aux_llm_api_key')
  const modeItem = byKey.get('aux_llm_thought_default_mode')
  const langItem = byKey.get('aux_llm_thought_default_lang')

  const urlRes = urlItem ? validateSettingDraft(urlItem, draft[urlItem.key]) : { ok: true as const, value: '' }
  const modelRes = modelItem ? validateSettingDraft(modelItem, draft[modelItem.key]) : { ok: true as const, value: '' }
  const keyRes = keyItem ? validateSettingDraft(keyItem, draft[keyItem.key]) : { ok: true as const, value: '' }

  const effectiveURL = urlRes.ok ? String(urlRes.value ?? '').trim() : ''
  const effectiveModel = modelRes.ok ? String(modelRes.value ?? '').trim() : ''
  const canTest = Boolean(urlRes.ok && modelRes.ok && keyRes.ok && effectiveURL && effectiveModel)

  const payload: AuxLLMTestPayload = {}
  if (urlItem && !urlItem.locked && effectiveURL) payload.base_url = effectiveURL
  if (modelItem && !modelItem.locked && effectiveModel) payload.model = effectiveModel
  if (keyItem && !keyItem.locked && keyRes.ok && typeof keyRes.value === 'string' && keyRes.value !== '') {
    payload.api_key = keyRes.value
  } else if (keyItem && !keyItem.locked && clearKey) {
    payload.clear_key = true
  }
  if (modeItem) {
    const m = modeItem.locked ? String(modeItem.value ?? '') : String(draft[modeItem.key] ?? modeItem.value ?? '')
    if (m) payload.mode = m
  }
  if (langItem) {
    const l = langItem.locked ? String(langItem.value ?? '') : String(draft[langItem.key] ?? langItem.value ?? '')
    if (l) payload.target_lang = l
  }
  return { canTest, payload }
}

export function settingLabel(key: string): string {
  const k = `admin.sysSettings.item.${key}.label`
  return hasKey(k) ? t(k as I18nKey) : key
}

export function settingDesc(key: string): string {
  const k = `admin.sysSettings.item.${key}.desc`
  return hasKey(k) ? t(k as I18nKey) : ''
}

export function settingGroupTitle(group: string): string {
  const k = `admin.sysSettings.group.${group}`
  return hasKey(k) ? t(k as I18nKey) : group
}

export function groupSettings(items: AdminSettingItem[]): { group: string; items: AdminSettingItem[] }[] {
  const byGroup = new Map<string, AdminSettingItem[]>()
  for (const item of items) {
    const g = normalizeSettingGroup(item)
    const list = byGroup.get(g) ?? []
    list.push(item)
    byGroup.set(g, list)
  }
  const sortGroupItems = (group: string, list: AdminSettingItem[]) => {
    const order = GROUP_ITEM_ORDER[group as SettingGroupKey]
    if (!order) return list
    const rank = new Map(order.map((k, idx) => [k, idx]))
    return [...list].sort((a, b) => (rank.get(a.key) ?? 999) - (rank.get(b.key) ?? 999) || a.key.localeCompare(b.key))
  }
  const out: { group: string; items: AdminSettingItem[] }[] = []
  for (const g of SETTING_GROUP_ORDER) {
    const list = byGroup.get(g)
    if (list && list.length > 0) {
      out.push({ group: g, items: sortGroupItems(g, list) })
      byGroup.delete(g)
    }
  }
  for (const [g, list] of byGroup) {
    if (list.length > 0) out.push({ group: g, items: list })
  }
  return out
}
