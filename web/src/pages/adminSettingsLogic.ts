// Pure helpers for the admin System Settings page (validation, duration
// conversion, formatting, and dirty-state computation). Kept React-free so
// web/scripts/test-admin-settings.mjs can test every rule directly in Node.
import { hasKey, t, type I18nKey } from '../i18n'
import type { AdminSettingItem, AdminSystemSettingsResponse, AdminSystemStatus } from '../api'
import { formatPolicyDuration } from './pageText'

export const DISK_POLL_INTERVAL_MS = 2000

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

export const SETTING_GROUP_ORDER = ['recording', 'files', 'sessions', 'auth', 'general', 'features'] as const
export type SettingGroupKey = (typeof SETTING_GROUP_ORDER)[number]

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
  return String(item.value ?? '')
}

export function draftFromSettings(items: AdminSettingItem[]): SettingDraftMap {
  const out: SettingDraftMap = {}
  for (const item of items) {
    out[item.key] = draftValueFromItem(item)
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
  const out: SettingDraftMap = { ...prevDraft }
  for (const item of nextItems) {
    if (item.key === resetKey || item.locked || !(item.key in out)) {
      out[item.key] = draftValueFromItem(item)
    }
  }
  return out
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

export function isSettingControlDisabled(item: AdminSettingItem, busy: boolean): boolean {
  return busy || item.locked
}

export function canResetSetting(item: AdminSettingItem, busy: boolean): boolean {
  return !busy && !item.locked && item.source === 'db'
}

export function settingLockText(item: AdminSettingItem): string {
  if (!item.locked) return ''
  if (item.lock_reason === 'env') {
    return t('admin.sysSettings.lockedByEnv', { env: item.env })
  }
  if (item.lock_reason === 'restart_required') {
    return t('admin.sysSettings.lockedRestart')
  }
  return t('admin.sysSettings.lockedGeneric')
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

export function formatSettingValue(item: AdminSettingItem, rawVal: unknown = item.value): string {
  if (item.type === 'bool') {
    return rawVal ? t('admin.sysSettings.on') : t('admin.sysSettings.off')
  }
  if (item.type === 'duration') {
    return formatPolicyDuration(Number(rawVal) || 0)
  }
  if (item.type === 'enum' && item.key === 'default_language') {
    const s = String(rawVal ?? '')
    if (s === 'zh-CN') return t('admin.sysSettings.lang.zhCN')
    if (s === 'en') return t('admin.sysSettings.lang.en')
    return t('admin.sysSettings.lang.auto')
  }
  const num = String(rawVal ?? '')
  if (item.unit === 'days') return t('admin.sysSettings.unitVal.days', { n: num })
  if (item.unit === 'mb') return t('admin.sysSettings.unitVal.mb', { n: num })
  if (item.unit === 'sessions') return t('admin.sysSettings.unitVal.sessions', { n: num })
  return num
}

export function formatSettingRange(item: AdminSettingItem): string {
  if (item.type === 'int' && item.min !== undefined && item.max !== undefined) {
    if (item.unit === 'days') return t('admin.sysSettings.range.days', { min: item.min, max: item.max })
    if (item.unit === 'mb') return t('admin.sysSettings.range.mb', { min: item.min, max: item.max })
    if (item.unit === 'sessions') return t('admin.sysSettings.range.sessions', { min: item.min, max: item.max })
    return t('admin.sysSettings.range.int', { min: item.min, max: item.max })
  }
  if (item.type === 'duration' && item.min !== undefined && item.max !== undefined) {
    return t('admin.sysSettings.range.duration', {
      min: formatPolicyDuration(item.min),
      max: formatPolicyDuration(item.max),
    })
  }
  if (item.type === 'bool') {
    return t('admin.sysSettings.range.bool')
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
  return { ok: true, value: item.value }
}

export function collectSettingsChanges(
  items: AdminSettingItem[],
  draft: SettingDraftMap,
): {
  values: Record<string, boolean | number | string>
  errors: Record<string, string>
  dirtyKeys: string[]
} {
  const values: Record<string, boolean | number | string> = {}
  const errors: Record<string, string> = {}
  const dirtyKeys: string[] = []
  for (const item of items) {
    if (item.locked) continue
    const res = validateSettingDraft(item, draft[item.key])
    if (!res.ok) {
      errors[item.key] = res.error
      dirtyKeys.push(item.key)
      continue
    }
    if (res.value !== item.value) {
      values[item.key] = res.value
      dirtyKeys.push(item.key)
    }
  }
  return { values, errors, dirtyKeys }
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
    const list = byGroup.get(item.group) ?? []
    list.push(item)
    byGroup.set(item.group, list)
  }
  const out: { group: string; items: AdminSettingItem[] }[] = []
  for (const g of SETTING_GROUP_ORDER) {
    const list = byGroup.get(g)
    if (list && list.length > 0) {
      out.push({ group: g, items: list })
      byGroup.delete(g)
    }
  }
  for (const [g, list] of byGroup) {
    if (list.length > 0) out.push({ group: g, items: list })
  }
  return out
}
