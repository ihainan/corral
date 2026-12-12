// Pure UI state, validation, and payload helpers for personal Voice Input settings.
// Kept React-free so web/scripts/test-speech-settings.mjs can test directly in Node.
import { t } from '../i18n'

export type SpeechLanguage = 'auto' | 'zh' | 'en'
export type SpeechSource = '' | 'org' | 'user'
export type ActiveSpeechSource = 'org' | 'user' | 'none'

export const SPEECH_TERMS_MAX_CHARS = 400

export interface OrgSpeechInfo {
  configured: boolean
  provider_id: string
  provider_label: string
  model: string
  allow_user: boolean
}

export interface UserSpeechConfig {
  source: SpeechSource
  active_source: ActiveSpeechSource
  active_model: string
  active_provider_id: string
  active_provider_label: string
  base_url: string
  model: string
  has_key: boolean
  language: SpeechLanguage
  terms: string
  max_seconds: number
  daily_quota_seconds: number
  used_today_seconds: number
  org_speech: OrgSpeechInfo
}

export interface SpeechUiState {
  kind: 'user_only' | 'org_available' | 'locked'
  orgConfigured: boolean
  allowUser: boolean
  locked: boolean
  orgModel: string
  orgProviderLabel: string
  activeSource: ActiveSpeechSource
  activeModel: string
  activeProviderLabel: string
  selectedSource: 'org' | 'user'
  showSourceSelector: boolean
  showPersonalForm: boolean
  showOrgModelRow: boolean
  showLockedUnconfigured: boolean
  showOrgUnconfiguredHint: boolean
  activeLabel: string
  badgeText: string
  badgeTone: 'neutral' | 'accent' | 'warn'
}

// Counts Unicode code points (matching Go's utf8.RuneCountInString).
export function countSpeechTermsChars(raw: string): number {
  return [...raw.trim()].length
}

export function validateSpeechTerms(
  raw: string,
): { ok: true; value: string; count: number } | { ok: false; count: number; error: string } {
  const value = raw.trim()
  const count = [...value].length
  if (count > SPEECH_TERMS_MAX_CHARS) {
    return { ok: false, count, error: t('settings.speech.termsTooLong') }
  }
  return { ok: true, value, count }
}

export function initialSpeechSelectedSource(config: UserSpeechConfig | null): 'org' | 'user' {
  if (!config) return 'org'
  const orgConfigured = Boolean(config.org_speech?.configured)
  const allowUser = config.org_speech ? config.org_speech.allow_user : true
  if (!allowUser) return 'org'
  if (orgConfigured) {
    return config.source === 'user' || config.active_source === 'user' ? 'user' : 'org'
  }
  return 'user'
}

export function hasPersonalSpeechConnection(config: UserSpeechConfig | null): boolean {
  return Boolean(config?.base_url?.trim() && config?.model?.trim())
}

export function resolveSpeechUiState(
  config: UserSpeechConfig | null,
  draftSource: 'org' | 'user',
): SpeechUiState {
  const orgConfigured = Boolean(config?.org_speech?.configured)
  const allowUser = config?.org_speech ? config.org_speech.allow_user : true
  const locked = !allowUser
  const orgModel = config?.org_speech?.model ?? ''
  const orgProviderLabel = config?.org_speech?.provider_label ?? ''
  const activeSource: ActiveSpeechSource = config?.active_source ?? 'none'
  const activeModel = config?.active_model ?? ''
  const activeProviderLabel = config?.active_provider_label ?? ''

  const kind: SpeechUiState['kind'] = locked
    ? 'locked'
    : orgConfigured
      ? 'org_available'
      : 'user_only'

  const selectedSource: 'org' | 'user' = locked ? 'org' : orgConfigured ? draftSource : 'user'
  const showSourceSelector = kind === 'org_available'
  const showPersonalForm = !locked && selectedSource === 'user'
  const showOrgModelRow = orgConfigured && (locked || selectedSource === 'org')
  const showLockedUnconfigured = locked && !orgConfigured
  const showOrgUnconfiguredHint = !locked && !orgConfigured

  let activeLabel = ''
  if (activeSource === 'org' && activeModel) {
    activeLabel = t('settings.speech.activeOrg', {
      provider: activeProviderLabel || orgProviderLabel || '-',
      model: activeModel,
    })
  } else if (activeSource === 'user' && activeModel) {
    activeLabel = t('settings.speech.activeUser', {
      provider: activeProviderLabel || '-',
      model: activeModel,
    })
  } else {
    activeLabel = t('settings.speech.activeNone')
  }

  let badgeText = ''
  let badgeTone: 'neutral' | 'accent' | 'warn' = 'neutral'
  if (locked) {
    badgeText = t('settings.speech.badgeLocked')
    badgeTone = orgConfigured ? 'accent' : 'warn'
  } else if (activeSource === 'org') {
    badgeText = t('settings.speech.badgeOrg')
    badgeTone = 'accent'
  } else if (activeSource === 'user') {
    badgeText = t('settings.speech.badgeUser')
    badgeTone = 'neutral'
  } else {
    badgeText = t('settings.speech.badgeUnconfigured')
    badgeTone = 'neutral'
  }

  return {
    kind,
    orgConfigured,
    allowUser,
    locked,
    orgModel,
    orgProviderLabel,
    activeSource,
    activeModel,
    activeProviderLabel,
    selectedSource,
    showSourceSelector,
    showPersonalForm,
    showOrgModelRow,
    showLockedUnconfigured,
    showOrgUnconfiguredHint,
    activeLabel,
    badgeText,
    badgeTone,
  }
}

export function buildUserSpeechConnSavePayload(val: {
  baseUrl: string
  model: string
  apiKey: string
  clearKey?: boolean
}): {
  source: 'user'
  base_url: string
  model: string
  api_key?: string
  clear_key?: boolean
} {
  const payload: {
    source: 'user'
    base_url: string
    model: string
    api_key?: string
    clear_key?: boolean
  } = {
    source: 'user',
    base_url: val.baseUrl.trim(),
    model: val.model.trim(),
  }
  const key = val.apiKey.trim()
  if (key) {
    payload.api_key = key
  } else if (val.clearKey) {
    payload.clear_key = true
  }
  return payload
}

export function buildUserSpeechConnTestPayload(val: {
  baseUrl: string
  model: string
  apiKey: string
  clearKey?: boolean
}): {
  base_url: string
  model: string
  api_key?: string
  clear_key?: boolean
} {
  const payload: {
    base_url: string
    model: string
    api_key?: string
    clear_key?: boolean
  } = {
    base_url: val.baseUrl.trim(),
    model: val.model.trim(),
  }
  const key = val.apiKey.trim()
  if (key) {
    payload.api_key = key
  } else if (val.clearKey) {
    payload.clear_key = true
  }
  return payload
}

export function buildUserSpeechConnModelsPayload(val: {
  baseUrl: string
  apiKey: string
  clearKey?: boolean
}): {
  base_url: string
  api_key?: string
  clear_key?: boolean
} {
  const payload: {
    base_url: string
    api_key?: string
    clear_key?: boolean
  } = {
    base_url: val.baseUrl.trim(),
  }
  const key = val.apiKey.trim()
  if (key) {
    payload.api_key = key
  } else if (val.clearKey) {
    payload.clear_key = true
  }
  return payload
}

export function formatSpeechQuotaSummary(usedSeconds: number, limitSeconds: number): string {
  if (limitSeconds <= 0) {
    return t('settings.speech.orgQuotaUnlimited')
  }
  const usedMin = Math.round((Math.max(0, usedSeconds) / 60) * 10) / 10
  const limitMin = Math.round(limitSeconds / 60)
  return t('settings.speech.orgQuotaHint', { used: usedMin, limit: limitMin })
}

// Accurate post-clear feedback showing which source is active after removing
// the personal speech connection.
export function formatClearPersonalSpeechResult(saved: UserSpeechConfig): string {
  if (saved.active_source === 'org') {
    return t('settings.speech.clearedNowOrg')
  }
  return t('settings.speech.clearedNowUnset')
}

// Merge a connection-only server response (source switch, connection save, or
// personal connection clear) without discarding unsaved glossary/terms edits.
export function mergeSpeechConnectionUpdate(
  prev: { terms: string; termsErr: string; language: SpeechLanguage },
  saved: UserSpeechConfig,
): { draftSource: 'org' | 'user'; terms: string; termsErr: string; language: SpeechLanguage } {
  return {
    draftSource: initialSpeechSelectedSource(saved),
    terms: prev.terms,
    termsErr: prev.termsErr,
    language: prev.language,
  }
}
