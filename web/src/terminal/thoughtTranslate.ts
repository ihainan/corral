import { useEffect, useSyncExternalStore } from 'react'
import { ApiError, api, onAuthChange } from '../api'
import { local, onClearUserStorage, storageUser } from '../storage'

export type TranslateMode = 'translate' | 'summarize'
export type AuxSource = '' | 'org' | 'user'
export type ActiveAuxSource = 'org' | 'user' | 'none'

export interface OrgAuxInfo {
  configured: boolean
  model?: string
  host?: string
  allow_user: boolean
}

export interface TranslateConfig {
  enabled: boolean
  default_enabled?: boolean
  mode: TranslateMode
  target_lang: string
  aux_source: AuxSource
  active_source: ActiveAuxSource
  active_model: string
  active_host?: string
  conn_version?: string
  org_aux: OrgAuxInfo
  base_url: string
  model: string
  has_key: boolean
  daily_char_limit?: number
  used_today_chars?: number
  rate_limit_rpm?: number
}

export interface TranslateConfigPatch {
  enabled?: boolean
  mode?: TranslateMode
  target_lang?: string
  aux_source?: AuxSource
  base_url?: string
  model?: string
  api_key?: string
  clear_key?: boolean
}

export interface TranslateTestResult {
  ok: boolean
  source?: string
  model?: string
  mode?: TranslateMode
  original?: string
  sample: string
  latency_ms: number
}

export interface ThoughtTranslationState {
  enabled: boolean
  mode: TranslateMode
  status: 'idle' | 'consent' | 'loading' | 'done' | 'skipped' | 'error'
  pending?: boolean
  text?: string
  error?: string
  errorCode?: string
  showDefaultNotice?: boolean
  needsDefaultConsent?: boolean
  consentModel?: string
  disclosureHost?: string
}

export const TRANSLATE_LANGS = [
  { code: 'zh-CN', label: '简体中文' },
  { code: 'zh-TW', label: '繁體中文' },
  { code: 'en', label: 'English' },
  { code: 'ja', label: '日本語' },
  { code: 'ko', label: '한국어' },
  { code: 'fr', label: 'Français' },
  { code: 'de', label: 'Deutsch' },
  { code: 'es', label: 'Español' },
] as const

interface CacheEntry {
  status: 'loading' | 'done' | 'skipped' | 'error'
  text?: string
  error?: string
  errorCode?: string
}

const MAX_CACHE = 500
const BATCH_MAX = 8
const MAX_INFLIGHT = 2
const BATCH_DELAY_MS = 80
export const MAX_THOUGHT_CHARS = 8000

const DEFAULT_NOTICE_STORAGE_KEY = 'corral.thought_translate_default_notice_dismissed'
const TRANSLATE_HINT_STORAGE_KEY = 'corral.thought_translate_hint'

interface TranslateHint {
  enabled: boolean
  mode: TranslateMode
  target_lang: string
}

function readTranslateHint(): TranslateHint | null {
  try {
    const raw = local.get(TRANSLATE_HINT_STORAGE_KEY)
    if (!raw) return null
    const parsed = JSON.parse(raw) as Partial<TranslateHint>
    if (typeof parsed.enabled !== 'boolean') return null
    return {
      enabled: parsed.enabled,
      mode: parsed.mode === 'summarize' ? 'summarize' : 'translate',
      target_lang: typeof parsed.target_lang === 'string' && parsed.target_lang ? parsed.target_lang : 'zh-CN',
    }
  } catch {
    return null
  }
}

function writeTranslateHint(c: TranslateConfig) {
  try {
    local.set(
      TRANSLATE_HINT_STORAGE_KEY,
      JSON.stringify({
        enabled: !!c.enabled && !needsDefaultTranslateConsent(c),
        mode: c.mode === 'summarize' ? 'summarize' : 'translate',
        target_lang: c.target_lang || 'zh-CN',
      }),
    )
  } catch {
    // Ignore storage quota / privacy mode failures.
  }
}

function readDefaultNoticeDismissed(): boolean {
  return local.get(DEFAULT_NOTICE_STORAGE_KEY) === '1'
}

// Per-user notice dismissal cache: invalidated whenever the signed-in user
// changes or user storage is cleared so one account never inherits another's flag.
let defaultNoticeDismissed: boolean | null = null
let defaultNoticeDismissedUid: number | null | undefined = undefined
// In-memory one-session opt-in for organization-default thinking translation.
// Always cleared on sign-out / account switch; never set without explicit user action.
let defaultConsentApproved = false
const activeConsentCounts = new Map<string, number>()

export function isDefaultTranslateNoticeDismissed(): boolean {
  const uid = storageUser()
  if (defaultNoticeDismissed === null || defaultNoticeDismissedUid !== uid) {
    defaultNoticeDismissed = readDefaultNoticeDismissed()
    defaultNoticeDismissedUid = uid
  }
  return defaultNoticeDismissed
}

export function needsDefaultTranslateConsent(cfg: TranslateConfig | null): boolean {
  return !!cfg?.enabled && !!cfg?.default_enabled && !defaultConsentApproved
}

export function translateConsentModel(cfg: TranslateConfig | null): string {
  if (!cfg) return ''
  return cfg.active_model || cfg.org_aux?.model || cfg.model || ''
}

export function extractHostFromUrl(raw?: string | null): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  try {
    return new URL(s).hostname
  } catch {
    return ''
  }
}

export function translateDisclosureHost(cfg: TranslateConfig | null, selectedSource?: 'org' | 'user'): string {
  if (!cfg) return ''
  const src = selectedSource ?? (cfg.active_source === 'org' || cfg.active_source === 'user' ? cfg.active_source : undefined)
  if (src === 'org') {
    return cfg.org_aux?.host || cfg.active_host || ''
  }
  if (src === 'user') {
    return extractHostFromUrl(cfg.base_url) || (cfg.active_source === 'user' ? cfg.active_host || '' : '')
  }
  return cfg.active_host || cfg.org_aux?.host || extractHostFromUrl(cfg.base_url) || ''
}

export function dismissDefaultTranslateNotice() {
  defaultNoticeDismissed = true
  defaultNoticeDismissedUid = storageUser()
  local.set(DEFAULT_NOTICE_STORAGE_KEY, '1')
  notify()
}

export function resetDefaultTranslateNoticeForTest() {
  defaultNoticeDismissed = null
  defaultNoticeDismissedUid = undefined
  defaultConsentApproved = false
  activeConsentCounts.clear()
}

export async function approveDefaultTranslate(opts?: { remember?: boolean }): Promise<void> {
  const g = storeGen
  if (opts?.remember) {
    await saveTranslateConfig({ enabled: true })
    if (g !== storeGen) return
    defaultConsentApproved = true
    activeConsentCounts.clear()
    dismissDefaultTranslateNotice()
    return
  }
  defaultConsentApproved = true
  activeConsentCounts.clear()
  notify()
}

export async function declineDefaultTranslate(): Promise<void> {
  const g = storeGen
  await saveTranslateConfig({ enabled: false })
  if (g !== storeGen) return
  defaultConsentApproved = false
  activeConsentCounts.clear()
  dismissDefaultTranslateNotice()
}

let config: TranslateConfig | null = null
let configLoaded = false
let configStale = false
let configPromise: Promise<TranslateConfig | null> | null = null
let configReqSeq = 0
let latestAppliedSeq = 0
let storeVer = 0
// (Which account's the store is: an answer asked for another, before a sign-out, is taken for nothing — review 6.)
let storeGen = 0
// Monotonic connection generation: bumped whenever the active connection version
// changes so in-flight responses from a previous connection never write back.
let connGen = 0

const CONFIG_SYNC_STORAGE_KEY = 'corral.aux_translate_config_ver'

function broadcastTranslateConfigChange() {
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(CONFIG_SYNC_STORAGE_KEY, `${Date.now()}:${Math.random().toString(36).slice(2)}`)
    }
  } catch {
    // Ignore storage quota / privacy mode failures.
  }
}

// Mark cached translate config as stale so already-open terminals lazily
// re-fetch /api/me/translate before their next use (without eager polling).
export function markTranslateConfigStale(opts?: { broadcast?: boolean }) {
  latestAppliedSeq = ++configReqSeq
  configPromise = null
  configStale = true
  if (opts?.broadcast) {
    broadcastTranslateConfigChange()
  }
}

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('storage', (ev) => {
    if (ev.key === CONFIG_SYNC_STORAGE_KEY) {
      markTranslateConfigStale()
    }
  })
}

const cache = new Map<string, CacheEntry>()
const listeners = new Set<() => void>()
const queue: { key: string; connTag: string; mode: TranslateMode; lang: string; text: string }[] = []
const queuedKeys = new Set<string>()
const activeWaiters = new Map<string, number>()
let flushTimer: ReturnType<typeof setTimeout> | null = null
let inFlight = 0

function clearPendingQueue() {
  for (const item of queue) {
    queuedKeys.delete(item.key)
    if (cache.get(item.key)?.status === 'loading') cache.delete(item.key)
  }
  queue.length = 0
  if (flushTimer) {
    clearTimeout(flushTimer)
    flushTimer = null
  }
}

function connTagOf(c: TranslateConfig | null): string {
  if (!c) return ''
  if (c.conn_version) return c.conn_version
  return (c.active_source || 'user') + '\0' + (c.active_model || c.model || '')
}

function invalidateConnectionCache() {
  connGen++
  cache.clear()
  queue.length = 0
  queuedKeys.clear()
  activeWaiters.clear()
  if (flushTimer) {
    clearTimeout(flushTimer)
    flushTimer = null
  }
}

function notify() {
  storeVer++
  for (const fn of listeners) fn()
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

function resetStore() {
  storeGen++
  connGen++
  configReqSeq = 0
  latestAppliedSeq = 0
  config = null
  configLoaded = false
  configStale = false
  configPromise = null
  defaultNoticeDismissed = null
  defaultNoticeDismissedUid = undefined
  defaultConsentApproved = false
  activeConsentCounts.clear()
  cache.clear()
  queue.length = 0
  queuedKeys.clear()
  activeWaiters.clear()
  if (flushTimer) {
    clearTimeout(flushTimer)
    flushTimer = null
  }
  notify()
}

onAuthChange(resetStore)
onClearUserStorage(() => {
  defaultNoticeDismissed = null
  defaultNoticeDismissedUid = undefined
  defaultConsentApproved = false
  activeConsentCounts.clear()
  notify()
})

export interface TranslateFetchToken {
  gen: number
  seq: number
}

// Acquire a monotonic fetch token at request start so a response that resolves
// after a newer PUT (saveTranslateConfig) or invalidation is discarded.
export function beginTranslateConfigFetch(): TranslateFetchToken {
  return { gen: storeGen, seq: ++configReqSeq }
}

export function applyTranslateConfig(c: TranslateConfig, token?: TranslateFetchToken): boolean {
  if (token) {
    if (token.gen !== storeGen || token.seq < latestAppliedSeq) return false
    latestAppliedSeq = token.seq
  } else {
    latestAppliedSeq = ++configReqSeq
  }
  if (config && connTagOf(config) !== connTagOf(c)) {
    invalidateConnectionCache()
  }
  config = c
  configLoaded = true
  configStale = false
  writeTranslateHint(c)
  notify()
  return true
}

export function ensureTranslateConfig(force = false): Promise<TranslateConfig | null> {
  if (!force && configLoaded && !configStale) return Promise.resolve(config)
  if (configPromise) return configPromise
  const g = storeGen
  const seq = ++configReqSeq
  const p = api<TranslateConfig>('GET', '/api/me/translate')
    .then((c) => {
      // Discard GET responses initiated before a newer PUT or invalidation landed.
      if (g !== storeGen || seq < latestAppliedSeq) return config
      latestAppliedSeq = seq
      if (config && connTagOf(config) !== connTagOf(c)) {
        invalidateConnectionCache()
      }
      config = c
      configLoaded = true
      configStale = false
      writeTranslateHint(c)
      notify()
      return c
    })
    .catch(() => {
      if (g !== storeGen || seq < latestAppliedSeq) return config
      configLoaded = true
      notify()
      return config
    })
    .finally(() => {
      if (configPromise === p) configPromise = null
    })
  configPromise = p
  return p
}

// Stable reference so components putting refresh in useEffect deps only fetch once on mount.
export function refreshTranslateConfig(): Promise<TranslateConfig | null> {
  return ensureTranslateConfig(true)
}

export async function saveTranslateConfig(patch: TranslateConfigPatch): Promise<TranslateConfig> {
  const g = storeGen
  const next = await api<TranslateConfig>('PUT', '/api/me/translate', patch)
  if (g !== storeGen) return next
  const prevLang = config?.target_lang
  const prevMode = config?.mode
  const prevConn = connTagOf(config)
  // Advance sequence so any GET initiated before this save completed is discarded.
  latestAppliedSeq = ++configReqSeq
  configPromise = null
  configStale = false
  const nextConn = connTagOf(next)
  config = next
  configLoaded = true
  writeTranslateHint(next)
  if (prevConn && prevConn !== nextConn) {
    // Bump connGen and discard pending queue + cache so any in-flight request
    // for the previous connection cannot write stale results into the new cache.
    invalidateConnectionCache()
  } else {
    if ((prevLang && prevLang !== next.target_lang) || (prevMode && prevMode !== next.mode) || !next.enabled) {
      clearPendingQueue()
    }
    // Clear cached errors (e.g. user just fixed API key or URL) and refetch if target language or mode changed.
    for (const [k, v] of cache) {
      if (
        v.status === 'error' ||
        (prevLang && prevLang !== next.target_lang) ||
        (prevMode && prevMode !== next.mode)
      ) {
        cache.delete(k)
      }
    }
  }
  broadcastTranslateConfigChange()
  notify()
  return next
}

export async function testTranslateConfig(draft?: {
  aux_source?: AuxSource
  mode?: TranslateMode
  target_lang?: string
  base_url?: string
  model?: string
  api_key?: string
  clear_key?: boolean
}): Promise<TranslateTestResult> {
  return api<TranslateTestResult>('POST', '/api/me/translate/test', draft ?? {})
}

export async function fetchUserTranslateModels(
  draft: {
    base_url?: string
    api_key?: string
    clear_key?: boolean
  },
  signal?: AbortSignal,
): Promise<string[]> {
  const res = await api<{ models: { id: string }[] }>('POST', '/api/me/translate/models', draft, { signal })
  return (res.models ?? []).map((m) => m.id)
}

// Fast client-side script check mirroring internal/web/translate.go needsThoughtTranslation.
// Strips code blocks, inline code, URLs, and Unix paths so code-heavy reasoning
// is classified purely by its natural-language prose.
export function clientNeedsTranslation(raw: string, targetLang: string): boolean {
  let s = raw.trim()
  if (!s) return false
  s = s.replace(/```[\s\S]*?```/g, ' ')
  s = s.replace(/`[^`]*`/g, ' ')
  s = s.replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
  s = s.replace(/https?:\/\/\S+/g, ' ')
  s = s.replace(/(?:~|\.{1,2})?\/(?:[A-Za-z0-9._-]+\/)+[A-Za-z0-9._-]*/g, ' ')

  let latin = 0
  let han = 0
  let kana = 0
  let hangul = 0
  let other = 0
  for (const ch of s) {
    const cp = ch.codePointAt(0)!
    if ((cp >= 0x41 && cp <= 0x5a) || (cp >= 0x61 && cp <= 0x7a) || (cp >= 0xc0 && cp <= 0x24f)) {
      latin++
    } else if ((cp >= 0x4e00 && cp <= 0x9fff) || (cp >= 0x3400 && cp <= 0x4dbf) || (cp >= 0x20000 && cp <= 0x2a6df)) {
      han++
    } else if ((cp >= 0x3040 && cp <= 0x30ff) || (cp >= 0x31f0 && cp <= 0x31ff)) {
      kana++
    } else if ((cp >= 0xac00 && cp <= 0xd7af) || (cp >= 0x1100 && cp <= 0x11ff)) {
      hangul++
    } else if (cp > 0x7f && /\p{L}/u.test(ch)) {
      other++
    }
  }
  const total = latin + han + kana + hangul + other
  if (total < 8) return false

  switch (targetLang) {
    case 'zh-CN':
    case 'zh-TW':
      return han * 4 < total
    case 'ja':
      return (kana + han) * 4 < total || kana === 0
    case 'ko':
      return hangul * 4 < total
    case 'en':
      return latin * 4 < total * 3
    case 'fr':
    case 'de':
    case 'es':
      return true
    default:
      return true
  }
}

function clientNeedsProcessing(raw: string, targetLang: string, mode: TranslateMode): boolean {
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > MAX_THOUGHT_CHARS) return false
  if (clientNeedsTranslation(trimmed, targetLang)) return true
  if (mode === 'summarize' && Array.from(trimmed).length >= 90) return true
  return false
}

function activeConnTag(): string {
  return connTagOf(config)
}

function cacheKey(mode: TranslateMode, lang: string, text: string): string {
  return activeConnTag() + '\0' + mode + '\0' + lang + '\0' + text
}

function setCache(key: string, entry: CacheEntry) {
  if (cache.size >= MAX_CACHE && !cache.has(key)) {
    const oldest = cache.keys().next().value
    if (oldest !== undefined) cache.delete(oldest)
  }
  cache.set(key, entry)
}

function enqueue(mode: TranslateMode, lang: string, text: string, priority: boolean) {
  if (configStale) {
    void ensureTranslateConfig()
    return
  }
  const connTag = activeConnTag()
  const key = cacheKey(mode, lang, text)
  if (cache.has(key) || queuedKeys.has(key)) return
  setCache(key, { status: 'loading' })
  queuedKeys.add(key)
  if (priority) {
    queue.unshift({ key, connTag, mode, lang, text })
  } else {
    queue.push({ key, connTag, mode, lang, text })
  }
  notify()
  if (priority) {
    if (flushTimer) {
      clearTimeout(flushTimer)
      flushTimer = null
    }
    pump()
  } else if (!flushTimer) {
    flushTimer = setTimeout(() => {
      flushTimer = null
      pump()
    }, BATCH_DELAY_MS)
  }
}

function pump() {
  while (inFlight < MAX_INFLIGHT && queue.length > 0) {
    let headIdx = -1
    for (let i = 0; i < queue.length; ) {
      if ((activeWaiters.get(queue[i].key) ?? 0) <= 0) {
        const dropped = queue.splice(i, 1)[0]
        queuedKeys.delete(dropped.key)
        if (cache.get(dropped.key)?.status === 'loading') cache.delete(dropped.key)
      } else {
        headIdx = i
        break
      }
    }
    if (headIdx < 0) break
    const firstMode = queue[headIdx].mode
    const firstLang = queue[headIdx].lang
    const firstConn = queue[headIdx].connTag
    const batch: { key: string; connTag: string; mode: TranslateMode; lang: string; text: string }[] = []
    for (let i = headIdx; i < queue.length && batch.length < BATCH_MAX; ) {
      if ((activeWaiters.get(queue[i].key) ?? 0) <= 0) {
        const dropped = queue.splice(i, 1)[0]
        queuedKeys.delete(dropped.key)
        if (cache.get(dropped.key)?.status === 'loading') cache.delete(dropped.key)
        continue
      }
      if (queue[i].mode === firstMode && queue[i].lang === firstLang && queue[i].connTag === firstConn) {
        batch.push(queue.splice(i, 1)[0])
      } else {
        i++
      }
    }
    if (batch.length === 0) break
    inFlight++
    void sendBatch(firstMode, firstLang, firstConn, batch).finally(() => {
      inFlight--
      if (queue.length > 0) pump()
    })
  }
}

async function sendBatch(
  mode: TranslateMode,
  lang: string,
  batchConn: string,
  batch: { key: string; connTag: string; mode: TranslateMode; lang: string; text: string }[],
) {
  const g = storeGen
  const cg = connGen
  const confirmDefault = !!config?.default_enabled && defaultConsentApproved
  try {
    const res = await api<{
      target_lang: string
      conn_version?: string
      results: { hash: string; status: 'ok' | 'skipped' | 'error'; text?: string; cached?: boolean; error?: string }[]
    }>('POST', '/api/translate/thoughts', {
      mode,
      target_lang: lang,
      ...(confirmDefault ? { confirm_default: true } : {}),
      items: batch.map((b) => ({ text: b.text })),
    })
    // Drop stale responses if user signed out or switched auxiliary model connection while in flight.
    if (g !== storeGen || cg !== connGen || batchConn !== activeConnTag()) return
    // If the server reports a different conn_version (e.g. admin rotated org model/key
    // or locked personal overrides), invalidate the old cache and mark stale so the
    // terminal lazily refreshes /api/me/translate before its next use.
    if (res.conn_version && config?.conn_version && res.conn_version !== config.conn_version) {
      invalidateConnectionCache()
      config = { ...config, conn_version: res.conn_version }
      markTranslateConfigStale()
      const results = res.results ?? []
      for (let i = 0; i < batch.length; i++) {
        const b = batch[i]
        queuedKeys.delete(b.key)
        const newKey = cacheKey(b.mode, b.lang, b.text)
        const r = results[i]
        if (!r) {
          setCache(newKey, { status: 'error', error: 'missing result' })
        } else if (r.status === 'ok' && r.text) {
          setCache(newKey, { status: 'done', text: r.text })
        } else if (r.status === 'skipped') {
          setCache(newKey, { status: 'skipped' })
        } else {
          setCache(newKey, { status: 'error', error: r.error || 'translation failed' })
        }
      }
      notify()
      return
    }
    const results = res.results ?? []
    for (let i = 0; i < batch.length; i++) {
      const b = batch[i]
      queuedKeys.delete(b.key)
      const r = results[i]
      if (!r) {
        setCache(b.key, { status: 'error', error: 'missing result' })
      } else if (r.status === 'ok' && r.text) {
        setCache(b.key, { status: 'done', text: r.text })
      } else if (r.status === 'skipped') {
        setCache(b.key, { status: 'skipped' })
      } else {
        setCache(b.key, { status: 'error', error: r.error || 'translation failed' })
      }
    }
  } catch (err) {
    if (g !== storeGen || cg !== connGen || batchConn !== activeConnTag()) return
    if (
      err instanceof ApiError &&
      (err.code === 'translate_disabled' ||
        err.code === 'aux_llm_not_configured' ||
        err.code === 'translate_consent_required')
    ) {
      if (err.code === 'translate_disabled' && config) {
        config = { ...config, enabled: false }
        writeTranslateHint(config)
      }
      if (err.code === 'translate_consent_required') {
        defaultConsentApproved = false
        if (config) config = { ...config, default_enabled: true }
      }
      markTranslateConfigStale()
      for (const b of batch) {
        queuedKeys.delete(b.key)
        cache.delete(b.key)
      }
    } else {
      const code = err instanceof ApiError ? err.code : undefined
      const msg = err instanceof Error ? err.message : 'translation failed'
      for (const b of batch) {
        queuedKeys.delete(b.key)
        setCache(b.key, { status: 'error', error: msg, errorCode: code })
      }
      if (code === 'translate_quota_exceeded') {
        while (queue.length > 0) {
          const item = queue.shift()!
          queuedKeys.delete(item.key)
          setCache(item.key, { status: 'error', error: msg, errorCode: code })
        }
        if (flushTimer) {
          clearTimeout(flushTimer)
          flushTimer = null
        }
      }
    }
  }
  notify()
}

export function useTranslateConfig(opts?: { autoFetch?: boolean }): { config: TranslateConfig | null; loaded: boolean; refresh: () => Promise<TranslateConfig | null> } {
  useSyncExternalStore(subscribe, () => storeVer)
  const autoFetch = opts?.autoFetch !== false
  useEffect(() => {
    if (autoFetch) void ensureTranslateConfig()
  }, [autoFetch])
  return { config, loaded: configLoaded, refresh: refreshTranslateConfig }
}

export function useThoughtTranslation(text: string, opts: { active: boolean; priority?: boolean }): ThoughtTranslationState {
  useSyncExternalStore(subscribe, () => storeVer)
  const trimmed = text.trim()
  const hint = !configLoaded ? readTranslateHint() : null
  const enabled = config ? !!config.enabled : !!hint?.enabled
  const mode: TranslateMode = (config ? config.mode : hint?.mode) === 'summarize' ? 'summarize' : 'translate'
  const lang = (config ? config.target_lang : hint?.target_lang) || 'zh-CN'

  useEffect(() => {
    if (opts.active) void ensureTranslateConfig()
  }, [opts.active, trimmed])

  const needs = enabled && !!trimmed && clientNeedsProcessing(trimmed, lang, mode)
  const awaitingConsent = !!config && needs && needsDefaultTranslateConsent(config)
  const key = config && needs ? cacheKey(mode, lang, trimmed) : ''
  const entry = key ? cache.get(key) : undefined

  useEffect(() => {
    if (!opts.active || !awaitingConsent || !key) return
    const prev = activeConsentCounts.get(key) ?? 0
    activeConsentCounts.set(key, prev + 1)
    if (prev === 0 && activeConsentCounts.size === 1) notify()
    return () => {
      const cur = activeConsentCounts.get(key) ?? 0
      if (cur <= 1) {
        const wasOwner = activeConsentCounts.keys().next().value === key
        activeConsentCounts.delete(key)
        if (wasOwner) notify()
      } else {
        activeConsentCounts.set(key, cur - 1)
      }
    }
  }, [opts.active, awaitingConsent, key])

  const shouldDemand = Boolean(
    opts.active &&
      config &&
      needs &&
      !awaitingConsent &&
      !configStale &&
      key &&
      entry?.status !== 'done' &&
      entry?.status !== 'skipped' &&
      entry?.status !== 'error',
  )
  useEffect(() => {
    if (!shouldDemand) return
    activeWaiters.set(key, (activeWaiters.get(key) ?? 0) + 1)
    enqueue(mode, lang, trimmed, !!opts.priority)
    return () => {
      const cur = activeWaiters.get(key) ?? 0
      if (cur <= 1) {
        activeWaiters.delete(key)
        if (queuedKeys.has(key)) {
          const idx = queue.findIndex((item) => item.key === key)
          if (idx >= 0) {
            queue.splice(idx, 1)
            queuedKeys.delete(key)
            if (cache.get(key)?.status === 'loading') cache.delete(key)
            if (queue.length === 0 && flushTimer) {
              clearTimeout(flushTimer)
              flushTimer = null
            }
          }
        }
      } else {
        activeWaiters.set(key, cur - 1)
      }
    }
  }, [shouldDemand, key, mode, lang, trimmed, opts.priority])

  const pending = enabled && needs && !awaitingConsent && !entry && !configStale
  if (!enabled || !trimmed) return { enabled, mode, status: 'idle' }
  if (!needs) return { enabled, mode, status: 'skipped' }
  if (!configLoaded) return { enabled, mode, status: opts.active ? 'loading' : 'idle', pending }
  if (awaitingConsent) {
    const ownerKey = activeConsentCounts.keys().next().value
    const showConsent = opts.active && (ownerKey === key || !!opts.priority)
    return {
      enabled,
      mode,
      status: 'consent',
      showDefaultNotice: showConsent,
      needsDefaultConsent: showConsent,
      consentModel: showConsent ? translateConsentModel(config) : undefined,
      disclosureHost: showConsent ? translateDisclosureHost(config) : undefined,
    }
  }
  if (!entry) return { enabled, mode, status: opts.active ? 'loading' : 'idle', pending }
  return {
    enabled,
    mode,
    status: entry.status,
    text: entry.text,
    error: entry.error,
    errorCode: entry.errorCode,
    showDefaultNotice: false,
    needsDefaultConsent: false,
  }
}
