// Pure UI state and payload helpers for user thinking-translation settings
// (three states: org unconfigured / org default available / locked by admin).
// Kept React-free so web/scripts/test-translate-settings.mjs can test directly in Node.
import { t } from '../i18n'
import type {
  ActiveAuxSource,
  AuxSource,
  TranslateConfig,
  TranslateConfigPatch,
  TranslateMode,
} from '../terminal/thoughtTranslate'

export type TranslateUiKind = 'user_only' | 'org_available' | 'locked'

export const isLocalTranslateUrl = (url: string): boolean =>
  /^https?:\/\/(localhost|127\.0\.0\.1|\[::1\])(?::\d+)?\b/i.test(url.trim())

export function initialSelectedSource(config: TranslateConfig | null): 'org' | 'user' {
  if (!config) return 'user'
  const orgConfigured = Boolean(config.org_aux?.configured)
  const allowUser = config.org_aux ? config.org_aux.allow_user : true
  if (!allowUser) return 'org'
  if (orgConfigured) {
    return config.active_source === 'user' ? 'user' : 'org'
  }
  return 'user'
}

export function needsPersonalApiKey(config: TranslateConfig | null, draftBaseUrl?: string): boolean {
  if (!config || !config.enabled) return false
  if (config.active_source !== 'user') return false
  if (config.has_key) return false
  const u = draftBaseUrl !== undefined ? draftBaseUrl : config.base_url
  return !isLocalTranslateUrl(u || '')
}

export interface TranslateUiState {
  kind: TranslateUiKind
  orgConfigured: boolean
  allowUser: boolean
  locked: boolean
  orgModel: string
  activeSource: ActiveAuxSource
  activeModel: string
  selectedSource: 'org' | 'user'
  showSourceSelector: boolean
  showPersonalForm: boolean
  showOrgModelRow: boolean
  showLockedUnconfigured: boolean
  activeLabel: string
  badgeText: string
  badgeTone: 'neutral' | 'accent' | 'warn'
}

export function resolveTranslateUiState(
  config: TranslateConfig | null,
  draftSource: 'org' | 'user',
  draftBaseUrl?: string,
): TranslateUiState {
  const orgConfigured = Boolean(config?.org_aux?.configured)
  const allowUser = config?.org_aux ? config.org_aux.allow_user : true
  const locked = !allowUser
  const orgModel = config?.org_aux?.model ?? ''
  const activeSource: ActiveAuxSource = config?.active_source
    ? config.active_source
    : locked
      ? orgConfigured
        ? 'org'
        : 'none'
      : orgConfigured
        ? 'org'
        : 'user'
  const activeModel = config?.active_model || (activeSource === 'org' ? orgModel : config?.model || '')

  const kind: TranslateUiKind = locked
    ? 'locked'
    : orgConfigured
      ? 'org_available'
      : 'user_only'

  const selectedSource: 'org' | 'user' = locked ? 'org' : orgConfigured ? draftSource : 'user'
  const showSourceSelector = kind === 'org_available'
  const showPersonalForm = !locked && selectedSource === 'user'
  const showOrgModelRow = orgConfigured && (locked || selectedSource === 'org')
  const showLockedUnconfigured = locked && !orgConfigured

  let activeLabel = ''
  if (activeSource === 'org' && activeModel) {
    activeLabel = t('settings.translateActiveOrg', { model: activeModel })
  } else if (activeSource === 'user' && activeModel) {
    activeLabel = t('settings.translateActiveUser', { model: activeModel })
  } else if (activeSource === 'none') {
    activeLabel = t('settings.translateActiveNone')
  }

  let badgeText = ''
  let badgeTone: 'neutral' | 'accent' | 'warn' = 'neutral'
  if (locked) {
    badgeText = t('settings.translateLockedBadge')
    badgeTone = orgConfigured ? 'accent' : 'warn'
  } else if (needsPersonalApiKey(config, draftBaseUrl)) {
    badgeText = t('settings.translateKeyMissing')
    badgeTone = 'warn'
  } else if (orgConfigured) {
    badgeText = activeSource === 'org' ? t('settings.translateOrgBadge') : t('settings.translateUserBadge')
    badgeTone = activeSource === 'org' ? 'accent' : 'neutral'
  }

  return {
    kind,
    orgConfigured,
    allowUser,
    locked,
    orgModel,
    activeSource,
    activeModel,
    selectedSource,
    showSourceSelector,
    showPersonalForm,
    showOrgModelRow,
    showLockedUnconfigured,
    activeLabel,
    badgeText,
    badgeTone,
  }
}

// Concise right-side summary shown on the Chat settings entry row.
// Returns undefined while config has not loaded yet so no stale or error text flashes.
export function formatTranslateEntrySummary(config: TranslateConfig | null): string | undefined {
  if (!config) return undefined
  const ui = resolveTranslateUiState(config, initialSelectedSource(config))
  if (ui.badgeTone === 'warn') {
    return ui.showLockedUnconfigured
      ? t('settings.status.unconfigured')
      : ui.badgeText || t('settings.status.unconfigured')
  }
  if (!config.enabled) return t('settings.status.off')
  return config.mode === 'summarize'
    ? t('settings.translateModeSummarize')
    : t('settings.translateModeTranslate')
}

export function isTranslateFormDirty(
  config: TranslateConfig | null,
  draft: {
    mode: TranslateMode
    targetLang: string
    source: 'org' | 'user'
    baseUrl: string
    model: string
    apiKey: string
  },
): boolean {
  if (!config) return false
  const savedMode: TranslateMode = config.mode === 'summarize' ? 'summarize' : 'translate'
  if (draft.mode !== savedMode || draft.targetLang !== config.target_lang) return true

  const ui = resolveTranslateUiState(config, draft.source, draft.baseUrl)
  if (ui.locked) return false
  if (ui.orgConfigured) {
    const savedSource = initialSelectedSource(config)
    if (ui.selectedSource !== savedSource) return true
  }
  if (ui.showPersonalForm) {
    if (
      draft.baseUrl.trim() !== (config.base_url || '') ||
      draft.model.trim() !== (config.model || '') ||
      draft.apiKey.trim() !== ''
    ) {
      return true
    }
  }
  return false
}

export function canSubmitTranslateForm(
  config: TranslateConfig | null,
  draft: { source: 'org' | 'user'; baseUrl: string; model: string },
): { canSave: boolean; canTest: boolean } {
  const ui = resolveTranslateUiState(config, draft.source, draft.baseUrl)
  if (ui.locked) {
    return { canSave: true, canTest: ui.orgConfigured }
  }
  if (ui.showPersonalForm) {
    const ok = Boolean(draft.baseUrl.trim() && draft.model.trim())
    return { canSave: ok, canTest: ok }
  }
  return { canSave: true, canTest: ui.orgConfigured }
}

export function buildUserTranslateSavePatch(
  config: TranslateConfig | null,
  draft: {
    mode: TranslateMode
    targetLang: string
    source: 'org' | 'user'
    baseUrl: string
    model: string
    apiKey: string
  },
): TranslateConfigPatch {
  const ui = resolveTranslateUiState(config, draft.source, draft.baseUrl)
  const patch: TranslateConfigPatch = {
    mode: draft.mode,
    target_lang: draft.targetLang,
  }
  if (ui.locked) {
    return patch
  }
  if (ui.showPersonalForm) {
    // Always record aux_source='user' when saving a personal connection, even if
    // no organization model is configured yet, so configuring an organization model
    // later never silently redirects the user's explicit personal setup.
    patch.aux_source = 'user'
    patch.base_url = draft.baseUrl.trim()
    patch.model = draft.model.trim()
    if (draft.apiKey.trim()) {
      patch.api_key = draft.apiKey.trim()
    }
  } else if (ui.orgConfigured) {
    patch.aux_source = ui.selectedSource as AuxSource
  }
  return patch
}

export function buildUserTranslateTestPayload(
  config: TranslateConfig | null,
  draft: {
    mode: TranslateMode
    targetLang: string
    source: 'org' | 'user'
    baseUrl: string
    model: string
    apiKey: string
  },
): {
  aux_source?: AuxSource
  mode: TranslateMode
  target_lang: string
  base_url?: string
  model?: string
  api_key?: string
} {
  const ui = resolveTranslateUiState(config, draft.source, draft.baseUrl)
  if (ui.locked || !ui.showPersonalForm) {
    return {
      aux_source: 'org',
      mode: draft.mode,
      target_lang: draft.targetLang,
    }
  }
  return {
    aux_source: 'user',
    mode: draft.mode,
    target_lang: draft.targetLang,
    base_url: draft.baseUrl.trim(),
    model: draft.model.trim(),
    ...(draft.apiKey.trim() ? { api_key: draft.apiKey.trim() } : {}),
  }
}

export function hasPersonalConnectionConfigured(config: TranslateConfig | null): boolean {
  return Boolean(config?.base_url?.trim() && config?.model?.trim())
}

// Whether the currently selected source has a usable connection (org configured,
// or personal connection with URL + model + either API key or local endpoint).
export function hasUsableTranslateConnection(
  config: TranslateConfig | null,
  draftSource: 'org' | 'user',
): boolean {
  if (!config) return false
  const ui = resolveTranslateUiState(config, draftSource)
  if (ui.locked || ui.selectedSource === 'org') {
    return ui.orgConfigured
  }
  return hasPersonalConnectionConfigured(config) && (Boolean(config.has_key) || isLocalTranslateUrl(config.base_url || ''))
}

export function buildUserConnectionSavePatch(val: {
  baseUrl: string
  model: string
  apiKey: string
  clearKey?: boolean
}): TranslateConfigPatch {
  const patch: TranslateConfigPatch = {
    aux_source: 'user',
    base_url: val.baseUrl.trim(),
    model: val.model.trim(),
  }
  const trimmedKey = val.apiKey.trim()
  if (trimmedKey) {
    patch.api_key = trimmedKey
  } else if (val.clearKey) {
    patch.clear_key = true
  }
  return patch
}

export interface ImmediatePatchQueueMeta<TPatch extends Record<string, unknown>> {
  idle: boolean
  pendingPatch: TPatch | null
}

export interface ImmediatePatchQueueErrorMeta<TPatch extends Record<string, unknown>> {
  failedPatch: TPatch
  droppedPatch: TPatch | null
}

export interface ImmediatePatchQueue<TPatch extends Record<string, unknown>> {
  enqueue: (patch: TPatch) => Promise<void>
  isBusy: () => boolean
  reset: () => void
}

// Coalescing serial queue for immediate settings updates: changes made while a
// request is in flight are merged and flushed right after the active request
// completes so the server always converges to the latest UI state.
export function createImmediatePatchQueue<
  TPatch extends Record<string, unknown>,
  TResult,
>(opts: {
  send: (patch: TPatch) => Promise<TResult>
  onSuccess?: (res: TResult, patch: TPatch, meta: ImmediatePatchQueueMeta<TPatch>) => void
  onError?: (err: unknown, meta: ImmediatePatchQueueErrorMeta<TPatch>) => void
  onBusyChange?: (busy: boolean) => void
}): ImmediatePatchQueue<TPatch> {
  let inFlight = false
  let pending: TPatch | null = null
  let drainPromise: Promise<void> | null = null
  let gen = 0

  const peekPending = (): TPatch | null => pending
  const setBusy = (next: boolean) => {
    opts.onBusyChange?.(next)
  }

  const drain = async (runGen: number): Promise<void> => {
    inFlight = true
    setBusy(true)
    try {
      while (peekPending() !== null && runGen === gen) {
        const batch = peekPending()!
        pending = null
        let res: TResult
        try {
          res = await opts.send(batch)
        } catch (err) {
          if (runGen !== gen) return
          const dropped = peekPending()
          pending = null
          inFlight = false
          setBusy(false)
          opts.onError?.(err, { failedPatch: batch, droppedPatch: dropped })
          return
        }
        if (runGen !== gen) return
        const nextPending = peekPending()
        if (nextPending === null) {
          inFlight = false
          setBusy(false)
          opts.onSuccess?.(res, batch, { idle: true, pendingPatch: null })
          return
        }
        opts.onSuccess?.(res, batch, { idle: false, pendingPatch: { ...nextPending } })
      }
    } finally {
      if (runGen === gen && inFlight) {
        inFlight = false
        setBusy(false)
      }
    }
  }

  return {
    enqueue(patch: TPatch): Promise<void> {
      pending = pending ? { ...pending, ...patch } : { ...patch }
      if (!inFlight) {
        const runGen = gen
        drainPromise = drain(runGen).finally(() => {
          if (runGen === gen) drainPromise = null
        })
      }
      return drainPromise ?? Promise.resolve()
    },
    isBusy(): boolean {
      return inFlight || pending !== null
    },
    reset(): void {
      gen += 1
      inFlight = false
      pending = null
      drainPromise = null
      setBusy(false)
    },
  }
}

export function buildUserConnectionTestPayload(
  config: TranslateConfig | null,
  val: { baseUrl: string; model: string; apiKey: string; clearKey?: boolean },
): {
  aux_source: AuxSource
  mode: TranslateMode
  target_lang: string
  base_url: string
  model: string
  api_key?: string
  clear_key?: boolean
} {
  const key = val.apiKey.trim()
  return {
    aux_source: 'user',
    mode: config?.mode === 'summarize' ? 'summarize' : 'translate',
    target_lang: config?.target_lang || 'zh-CN',
    base_url: val.baseUrl.trim(),
    model: val.model.trim(),
    ...(key ? { api_key: key } : val.clearKey ? { clear_key: true } : {}),
  }
}

export function buildUserConnectionModelsPayload(val: {
  baseUrl: string
  apiKey: string
  clearKey?: boolean
}): {
  base_url: string
  api_key?: string
  clear_key?: boolean
} {
  const key = val.apiKey.trim()
  return {
    base_url: val.baseUrl.trim(),
    ...(key ? { api_key: key } : val.clearKey ? { clear_key: true } : {}),
  }
}
