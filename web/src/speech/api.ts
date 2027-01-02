// Speech API client aligned with .brief/contract.md.
// Reuses Corral's auth generation tracking so 401/MFA handling stays consistent with api.ts.

import { useEffect, useState } from 'react'
import { ApiError, authGen, mfaRequired, onAuthChange, unauthorized } from '../api'
import { t } from '../i18n'

export interface SpeechConfig {
  available: boolean
  source: 'org' | 'user' | 'none'
  provider_id: string
  provider_label: string
  model: string
  max_seconds: number
  daily_quota_seconds: number
  used_today_seconds: number
  language: string
}

export interface TranscribeResult {
  text: string
  duration_ms: number
}

export const DEFAULT_UNAVAILABLE_CONFIG: SpeechConfig = {
  available: false,
  source: 'none',
  provider_id: '',
  provider_label: '',
  model: '',
  max_seconds: 120,
  daily_quota_seconds: 0,
  used_today_seconds: 0,
  language: 'auto',
}

function normalizeConfig(raw: unknown): SpeechConfig {
  if (!raw || typeof raw !== 'object') return DEFAULT_UNAVAILABLE_CONFIG
  const d = raw as Record<string, unknown>
  const available = d.available === true
  const source = d.source === 'org' || d.source === 'user' ? d.source : 'none'
  const maxSec = typeof d.max_seconds === 'number' && Number.isFinite(d.max_seconds) && d.max_seconds > 0
    ? Math.floor(d.max_seconds)
    : 120
  return {
    available,
    source: available ? source : 'none',
    provider_id: typeof d.provider_id === 'string' ? d.provider_id : '',
    provider_label: typeof d.provider_label === 'string' ? d.provider_label : '',
    model: typeof d.model === 'string' ? d.model : '',
    max_seconds: maxSec,
    daily_quota_seconds: typeof d.daily_quota_seconds === 'number' && Number.isFinite(d.daily_quota_seconds) ? d.daily_quota_seconds : 0,
    used_today_seconds: typeof d.used_today_seconds === 'number' && Number.isFinite(d.used_today_seconds) ? d.used_today_seconds : 0,
    language: typeof d.language === 'string' && d.language ? d.language : 'auto',
  }
}

export async function fetchSpeechConfig(signal?: AbortSignal): Promise<SpeechConfig> {
  const sentAt = (authGen.req ?? authGen)()
  const ctl = new AbortController()
  const onAbort = () => ctl.abort()
  if (signal?.aborted) ctl.abort()
  signal?.addEventListener('abort', onAbort)
  const timer = setTimeout(() => ctl.abort(), 15_000)
  try {
    const res = await fetch('/api/speech/config', {
      method: 'GET',
      credentials: 'same-origin',
      signal: ctl.signal,
    })
    const text = await res.text()
    let data: unknown = null
    try {
      data = text ? JSON.parse(text) : null
    } catch {
      /* ignore non-JSON */
    }
    if (!res.ok) {
      if (res.status === 401) unauthorized(sentAt)
      if (res.status === 403 && (data as { error?: string } | null)?.error === 'mfa_required') mfaRequired(sentAt)
      return DEFAULT_UNAVAILABLE_CONFIG
    }
    return normalizeConfig(data)
  } catch {
    return DEFAULT_UNAVAILABLE_CONFIG
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', onAbort)
  }
}

export interface TranscribeOptions {
  lang?: string
  signal?: AbortSignal
  timeoutMs?: number
}

/**
 * Upload raw 16 kHz mono PCM16 WAV bytes to POST /api/speech/transcribe.
 * Content-Type is strictly audio/wav (never multipart).
 * Parses both contract.md's `{"code","message"}` and Corral's `{"error","message","extra"}`.
 */
export async function transcribeAudio(wav: Blob, opts: TranscribeOptions = {}): Promise<TranscribeResult> {
  const sentAt = (authGen.req ?? authGen)()
  const ctl = new AbortController()
  let timedOut = false
  const onAbort = () => ctl.abort()
  if (opts.signal?.aborted) {
    throw new ApiError(0, 'aborted', '')
  }
  opts.signal?.addEventListener('abort', onAbort)
  const timeoutMs = opts.timeoutMs ?? 75_000
  const timer = timeoutMs > 0
    ? setTimeout(() => {
        timedOut = true
        ctl.abort()
      }, timeoutMs)
    : undefined

  const query = opts.lang && opts.lang !== 'auto' ? `?lang=${encodeURIComponent(opts.lang)}` : ''
  const path = `/api/speech/transcribe${query}`
  let res: Response
  let data: Record<string, unknown> | null = null
  try {
    res = await fetch(path, {
      method: 'POST',
      credentials: 'same-origin',
      signal: ctl.signal,
      headers: { 'Content-Type': 'audio/wav' },
      body: wav,
    })
    const text = await res.text()
    try {
      data = text ? (JSON.parse(text) as Record<string, unknown>) : null
    } catch {
      data = null
    }
  } catch {
    if (opts.signal?.aborted) throw new ApiError(0, 'aborted', '')
    if (timedOut) throw new ApiError(504, 'speech_timeout', '')
    throw new ApiError(0, 'network', t('error.network'))
  } finally {
    clearTimeout(timer)
    opts.signal?.removeEventListener('abort', onAbort)
  }

  if (!res.ok) {
    if (res.status === 401) unauthorized(sentAt)
    const errCode = typeof data?.code === 'string' && data.code
      ? data.code
      : typeof data?.error === 'string' && data.error
        ? data.error
        : res.status === 504
          ? 'speech_timeout'
          : res.status === 413
            ? 'speech_too_long'
            : res.status === 409
              ? 'speech_not_configured'
              : res.status === 429
                ? 'speech_busy'
                : res.status >= 500
                  ? 'speech_upstream_error'
                  : 'internal'
    if (res.status === 403 && errCode === 'mfa_required') mfaRequired(sentAt)
    const msg = typeof data?.message === 'string' ? data.message : ''
    const extra = data?.extra && typeof data.extra === 'object' ? (data.extra as Record<string, unknown>) : undefined
    throw new ApiError(res.status, errCode, msg, extra)
  }

  const text = typeof data?.text === 'string' ? data.text : ''
  const duration_ms = typeof data?.duration_ms === 'number' && Number.isFinite(data.duration_ms)
    ? data.duration_ms
    : typeof data?.audio_ms === 'number' && Number.isFinite(data.audio_ms)
      ? data.audio_ms
      : 0
  return { text, duration_ms }
}

// Shared per-auth-session config cache so Chat and Terminal do not refetch redundantly,
// while immediately propagating settings saves and visibility refreshes.
const SPEECH_CONFIG_SYNC_KEY = 'corral.speech_config_ver'

let cachedGen = -1
let cachedConfig: SpeechConfig | null = null
let inflight: Promise<SpeechConfig> | null = null
let reqSeq = 0
const listeners = new Set<(cfg: SpeechConfig) => void>()
let envListenersAttached = false

function currentCachedOrDefault(): SpeechConfig {
  return cachedConfig && cachedGen === authGen() ? cachedConfig : DEFAULT_UNAVAILABLE_CONFIG
}

function notify() {
  const cur = currentCachedOrDefault()
  for (const fn of listeners) fn(cur)
}

function broadcastSpeechConfigChange() {
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(SPEECH_CONFIG_SYNC_KEY, `${Date.now()}:${Math.random().toString(36).slice(2)}`)
    }
  } catch {
    // Ignore storage quota / privacy mode failures.
  }
}

function onVisibilityChange() {
  if (typeof document !== 'undefined' && document.visibilityState === 'visible' && listeners.size > 0) {
    void loadSpeechConfig(true)
  }
}

function onStorageChange(ev: StorageEvent) {
  if (ev.key !== SPEECH_CONFIG_SYNC_KEY) return
  if (listeners.size > 0) {
    void loadSpeechConfig(true)
  } else {
    cachedConfig = null
    inflight = null
    reqSeq++
  }
}

function attachEnvListeners() {
  if (envListenersAttached) return
  envListenersAttached = true
  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('visibilitychange', onVisibilityChange)
  }
}

function detachEnvListeners() {
  if (!envListenersAttached) return
  envListenersAttached = false
  if (typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
    document.removeEventListener('visibilitychange', onVisibilityChange)
  }
}

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('storage', onStorageChange)
}

onAuthChange(() => {
  cachedGen = -1
  cachedConfig = null
  inflight = null
  reqSeq++
  notify()
})

export function resetSpeechConfigCache() {
  cachedGen = -1
  cachedConfig = null
  inflight = null
  reqSeq++
  notify()
}

export function subscribeSpeechConfig(fn: (cfg: SpeechConfig) => void): () => void {
  if (listeners.size === 0) {
    attachEnvListeners()
  }
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
    if (listeners.size === 0) {
      detachEnvListeners()
    }
  }
}

export function loadSpeechConfig(force = false): Promise<SpeechConfig> {
  const gen = authGen()
  if (!force && cachedConfig && cachedGen === gen) {
    return Promise.resolve(cachedConfig)
  }
  if (!force && inflight && cachedGen === gen) {
    return inflight
  }
  cachedGen = gen
  const seq = ++reqSeq
  const p = fetchSpeechConfig().then((cfg) => {
    if (inflight === p) inflight = null
    if (cachedGen === gen && seq === reqSeq) {
      cachedConfig = cfg
      notify()
      return cfg
    }
    return currentCachedOrDefault()
  })
  inflight = p
  return p
}

export function refreshSpeechConfig(opts?: { broadcast?: boolean }): Promise<SpeechConfig> {
  if (opts?.broadcast) {
    broadcastSpeechConfigChange()
  }
  return loadSpeechConfig(true)
}

export function useSpeechConfig(enabled = true): SpeechConfig {
  const [cfg, setCfg] = useState<SpeechConfig>(() => currentCachedOrDefault())

  useEffect(() => {
    if (!enabled) return
    let cancelled = false
    const syncFromCache = () => {
      if (!cancelled) setCfg(currentCachedOrDefault())
    }
    const unsub = subscribeSpeechConfig((next) => {
      if (!cancelled) setCfg(next)
    })
    if (cachedConfig && cachedGen === authGen()) {
      syncFromCache()
    }
    void loadSpeechConfig().then(() => {
      syncFromCache()
    })
    return () => {
      cancelled = true
      unsub()
    }
  }, [enabled])

  return enabled ? cfg : DEFAULT_UNAVAILABLE_CONFIG
}
