// Pure logic for voice dictation:
// - State machine transitions (idle / notice / starting / recording / interrupted / transcribing / pending / error)
// - Draft insertion rules (unchanged -> insert at original cursor; changed -> pending bar)
// - Chat & terminal transcript sanitization (strips control chars and invisible format chars)
// - Error code -> i18n key & retryability mapping (aligned with .brief/contract.md)
// - First-use org notice persistence in localStorage (graceful fallback on storage failure)
// - Shortcut matching (Ctrl+Shift+Space on all desktops, respecting IME composition)

import { normalizeInlineText, normalizeSendText } from '../terminal/sendText'

export type DictationTarget = 'chat' | 'terminal'

export interface DraftAnchor {
  draftKey: string
  snapshot: string
  selectionStart: number
  selectionEnd: number
}

export interface SpeechErrorInfo {
  code: string
  messageKey: string
  /** Optional server-provided safe detail, only used when code is unknown. */
  serverMessage?: string
  retryable: boolean
}

export interface InsertedFeedback {
  draftKey: string
  before: string
  after: string
  insertedText: string
  charCount: number
}

export interface DictationAudioPayload {
  blob: Blob
  durationMs: number
}

export type DictationState =
  | { phase: 'idle'; inserted?: InsertedFeedback | null; hintKey?: string | null }
  | { phase: 'notice'; anchor: DraftAnchor; providerLabel: string }
  | { phase: 'starting'; anchor: DraftAnchor }
  | { phase: 'recording'; anchor: DraftAnchor; elapsedMs: number; maxSeconds: number; rms: number; nearLimit: boolean }
  | { phase: 'interrupted'; anchor: DraftAnchor; audio: DictationAudioPayload }
  | { phase: 'transcribing'; anchor: DraftAnchor; audio: DictationAudioPayload; retryCount: number }
  | { phase: 'pending'; text: string }
  | { phase: 'error'; anchor: DraftAnchor; error: SpeechErrorInfo; audio: DictationAudioPayload | null; retryCount: number; maxRetries: number }

export const DEFAULT_MAX_RETRIES = 1
export const NEAR_LIMIT_SECONDS = 10

export const INITIAL_DICTATION_STATE: DictationState = { phase: 'idle', inserted: null, hintKey: null }

export function isDictationActive(state: DictationState): boolean {
  return state.phase === 'starting' || state.phase === 'recording' || state.phase === 'transcribing'
}

export type MicToggleAction = 'finish' | 'cancel' | 'dismiss_notice' | 'noop' | 'confirm_replace' | 'start'

// What pressing the mic button or shortcut should do in each phase:
// - recording -> finish capture and transcribe
// - starting -> cancel mic startup
// - transcribing -> noop (never silently discard audio on clicking the spinner; cancel uses the bar with confirmation)
// - notice -> dismiss notice
// - interrupted / pending / retryable error with audio -> prompt before discarding the unhandled recording/result
// - idle / non-retryable error -> start a new recording
export function decideMicToggleAction(state: DictationState): MicToggleAction {
  switch (state.phase) {
    case 'recording':
      return 'finish'
    case 'starting':
      return 'cancel'
    case 'transcribing':
      return 'noop'
    case 'notice':
      return 'dismiss_notice'
    case 'interrupted':
    case 'pending':
      return 'confirm_replace'
    case 'error':
      return canRetryError(state) ? 'confirm_replace' : 'start'
    case 'idle':
    default:
      return 'start'
  }
}

export function hasUnhandledDictation(state: DictationState): boolean {
  return state.phase === 'interrupted' || state.phase === 'pending' || (state.phase === 'error' && canRetryError(state))
}

export type DictationEscapeAction = 'none' | 'cancel' | 'dismiss_notice' | 'confirm_discard'

// What pressing Escape should do in each phase:
// - starting / recording -> cancel capture immediately
// - notice -> dismiss notice
// - transcribing / interrupted / pending / retryable error with audio -> open two-step confirmation in DictationBar
// - idle / non-retryable error -> do not intercept Escape
export function decideDictationEscapeAction(state: DictationState): DictationEscapeAction {
  switch (state.phase) {
    case 'starting':
    case 'recording':
      return 'cancel'
    case 'notice':
      return 'dismiss_notice'
    case 'transcribing':
    case 'interrupted':
    case 'pending':
      return 'confirm_discard'
    case 'error':
      return canRetryError(state) ? 'confirm_discard' : 'none'
    case 'idle':
    default:
      return 'none'
  }
}

// Whether dictation currently holds unsaved audio or an uninserted transcript
// that should trigger the leave guard and view-unmount confirmation.
export function hasUnsavedDictation(state: DictationState): boolean {
  return (
    state.phase === 'recording' ||
    state.phase === 'transcribing' ||
    state.phase === 'interrupted' ||
    state.phase === 'pending' ||
    (state.phase === 'error' && canRetryError(state))
  )
}

export function isNearLimit(elapsedMs: number, maxSeconds: number): boolean {
  if (maxSeconds <= 0) return false
  const remainingSec = maxSeconds - elapsedMs / 1000
  return remainingSec <= NEAR_LIMIT_SECONDS
}

export function formatSpeechTime(ms: number): string {
  const totalSec = Math.max(0, Math.floor(ms / 1000))
  const m = Math.floor(totalSec / 60)
  const s = totalSec % 60
  return `${m}:${s < 10 ? '0' : ''}${s}`
}

export function formatSpeechLimit(seconds: number): string {
  return formatSpeechTime(Math.max(0, seconds) * 1000)
}

// --- Transcript sanitization -------------------------------------------------

// Invisible format characters (zero-width spaces, directional marks/overrides,
// word joiner, soft hyphen, BOM) that should never sneak into terminal commands.
const INVISIBLE_FORMAT_RE = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u206f\ufeff]/g

/**
 * Clean a transcript before inserting into chat or terminal.
 * - Chat: strips C0/C1 control characters (keeping \n and \t), trims ends.
 * - Terminal: strips C0/C1 control characters AND invisible format characters,
 *   converts line breaks and tabs to spaces (single-line safe), trims ends.
 */
export function sanitizeTranscript(raw: string, target: DictationTarget): string {
  if (!raw) return ''
  if (target === 'terminal') {
    const cleaned = normalizeInlineText(raw).replace(INVISIBLE_FORMAT_RE, '')
    return cleaned.trim()
  }
  return normalizeSendText(raw).trim()
}

// --- Draft insertion rules ---------------------------------------------------

export type InsertResolution =
  | { kind: 'empty' }
  | { kind: 'direct'; nextDraft: string; nextCursor: number; text: string; charCount: number }
  | { kind: 'pending'; text: string }

/**
 * Decide whether a transcript can be inserted directly at the original cursor
 * or must be staged in the pending bar because the draft or active target changed.
 */
export function resolveDictationInsert(params: {
  rawText: string
  target: DictationTarget
  anchor: DraftAnchor
  currentDraftKey: string
  currentDraft: string
}): InsertResolution {
  const text = sanitizeTranscript(params.rawText, params.target)
  if (!text) return { kind: 'empty' }

  const sameKey = params.currentDraftKey === params.anchor.draftKey
  const sameDraft = params.currentDraft === params.anchor.snapshot
  if (!sameKey || !sameDraft) {
    return { kind: 'pending', text }
  }

  const len = params.anchor.snapshot.length
  const start = Math.max(0, Math.min(len, params.anchor.selectionStart))
  const end = Math.max(start, Math.min(len, params.anchor.selectionEnd))
  const nextDraft = params.anchor.snapshot.slice(0, start) + text + params.anchor.snapshot.slice(end)
  return {
    kind: 'direct',
    nextDraft,
    nextCursor: start + text.length,
    text,
    charCount: countVisibleChars(text),
  }
}

/** Insert pending text at the current cursor (or end of draft). */
export function insertAtCursor(draft: string, text: string, selectionStart: number, selectionEnd: number): { nextDraft: string; nextCursor: number } {
  const len = draft.length
  const start = Math.max(0, Math.min(len, selectionStart))
  const end = Math.max(start, Math.min(len, selectionEnd))
  return {
    nextDraft: draft.slice(0, start) + text + draft.slice(end),
    nextCursor: start + text.length,
  }
}

export function countVisibleChars(text: string): number {
  return [...text.trim()].length
}

// --- Error code mapping (.brief/contract.md + browser capture) ---------------

const ERROR_TABLE: Record<string, { messageKey: string; retryable: boolean }> = {
  // contract.md error codes
  speech_not_configured: { messageKey: 'speech.err.notConfigured', retryable: false },
  speech_bad_audio: { messageKey: 'speech.err.badAudio', retryable: false },
  speech_too_long: { messageKey: 'speech.err.tooLong', retryable: false },
  speech_quota_exceeded: { messageKey: 'speech.err.quotaExceeded', retryable: false },
  speech_busy: { messageKey: 'speech.err.busy', retryable: true },
  speech_upstream_error: { messageKey: 'speech.err.upstream', retryable: true },
  speech_timeout: { messageKey: 'speech.err.timeout', retryable: true },

  // design.txt / legacy fallback codes
  speech_disabled: { messageKey: 'speech.err.notConfigured', retryable: false },
  speech_too_large: { messageKey: 'speech.err.tooLong', retryable: false },
  speech_unavailable: { messageKey: 'speech.err.busy', retryable: true },
  speech_provider_auth: { messageKey: 'speech.err.providerAuth', retryable: false },
  speech_provider_quota: { messageKey: 'speech.err.providerAuth', retryable: false },
  speech_provider_busy: { messageKey: 'speech.err.busy', retryable: true },
  speech_provider_unavailable: { messageKey: 'speech.err.upstream', retryable: true },

  // browser / client errors
  network: { messageKey: 'speech.err.network', retryable: true },
  speech_mic_denied: { messageKey: 'speech.err.micDenied', retryable: false },
  speech_mic_not_found: { messageKey: 'speech.err.micNotFound', retryable: false },
  speech_mic_busy: { messageKey: 'speech.err.micBusy', retryable: false },
  speech_unsupported: { messageKey: 'speech.err.unsupported', retryable: false },
  speech_capture_failed: { messageKey: 'speech.err.captureFailed', retryable: false },
}

export function mapSpeechError(code: string, serverMessage?: string): SpeechErrorInfo {
  const known = ERROR_TABLE[code]
  if (known) {
    return { code, messageKey: known.messageKey, serverMessage: serverMessage || undefined, retryable: known.retryable }
  }
  return {
    code: code || 'internal',
    messageKey: 'speech.err.upstream',
    serverMessage: serverMessage || undefined,
    retryable: true,
  }
}

export function canRetryError(state: DictationState): boolean {
  return state.phase === 'error' && state.error.retryable && state.audio !== null && state.retryCount < state.maxRetries
}

// --- Pure state machine reducer ----------------------------------------------

export type DictationEvent =
  | { type: 'SHOW_NOTICE'; anchor: DraftAnchor; providerLabel: string }
  | { type: 'START_CAPTURE'; anchor: DraftAnchor }
  | { type: 'CAPTURE_READY'; maxSeconds: number }
  | { type: 'TICK'; elapsedMs: number; rms: number }
  | { type: 'INTERRUPTED'; audio: DictationAudioPayload }
  | { type: 'START_TRANSCRIBE'; audio: DictationAudioPayload; retry?: boolean }
  | { type: 'TRANSCRIBE_DIRECT'; inserted: InsertedFeedback }
  | { type: 'TRANSCRIBE_PENDING'; text: string }
  | { type: 'TRANSCRIBE_EMPTY'; hintKey?: string }
  | { type: 'FAIL'; error: SpeechErrorInfo; audio?: DictationAudioPayload | null; maxRetries?: number }
  | { type: 'CANCEL' }
  | { type: 'DISMISS' }
  | { type: 'CLEAR_HINT' }

export function dictationReducer(state: DictationState, ev: DictationEvent): DictationState {
  switch (ev.type) {
    case 'SHOW_NOTICE':
      return { phase: 'notice', anchor: ev.anchor, providerLabel: ev.providerLabel }

    case 'START_CAPTURE':
      return { phase: 'starting', anchor: ev.anchor }

    case 'CAPTURE_READY':
      if (state.phase !== 'starting') return state
      return {
        phase: 'recording',
        anchor: state.anchor,
        elapsedMs: 0,
        maxSeconds: ev.maxSeconds,
        rms: 0,
        nearLimit: isNearLimit(0, ev.maxSeconds),
      }

    case 'TICK':
      if (state.phase !== 'recording') return state
      return {
        ...state,
        elapsedMs: ev.elapsedMs,
        rms: ev.rms,
        nearLimit: isNearLimit(ev.elapsedMs, state.maxSeconds),
      }

    case 'INTERRUPTED':
      if (state.phase !== 'recording' && state.phase !== 'starting') return state
      return { phase: 'interrupted', anchor: state.anchor, audio: ev.audio }

    case 'START_TRANSCRIBE': {
      const anchor = 'anchor' in state ? state.anchor : { draftKey: '', snapshot: '', selectionStart: 0, selectionEnd: 0 }
      const retryCount = ev.retry && state.phase === 'error' ? state.retryCount + 1 : 0
      return { phase: 'transcribing', anchor, audio: ev.audio, retryCount }
    }

    case 'TRANSCRIBE_DIRECT':
      if (state.phase !== 'transcribing') return state
      return { phase: 'idle', inserted: ev.inserted, hintKey: null }

    case 'TRANSCRIBE_PENDING':
      if (state.phase !== 'transcribing') return state
      return { phase: 'pending', text: ev.text }

    case 'TRANSCRIBE_EMPTY':
      return { phase: 'idle', inserted: null, hintKey: ev.hintKey ?? 'speech.empty' }

    case 'FAIL': {
      const anchor = 'anchor' in state ? state.anchor : { draftKey: '', snapshot: '', selectionStart: 0, selectionEnd: 0 }
      const prevRetries = state.phase === 'transcribing' ? state.retryCount : state.phase === 'error' ? state.retryCount : 0
      const maxRetries = ev.maxRetries ?? DEFAULT_MAX_RETRIES
      const keepAudio = ev.error.retryable && prevRetries < maxRetries ? (ev.audio ?? null) : null
      return {
        phase: 'error',
        anchor,
        error: ev.error,
        audio: keepAudio,
        retryCount: prevRetries,
        maxRetries,
      }
    }

    case 'CANCEL':
    case 'DISMISS':
      return INITIAL_DICTATION_STATE

    case 'CLEAR_HINT':
      if (state.phase !== 'idle') return state
      return { phase: 'idle', inserted: null, hintKey: null }
  }
}

// --- Org first-use notice storage -------------------------------------------

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
}

export interface OrgNoticeConfig {
  source: 'org' | 'user' | 'none'
  provider_id: string
  provider_label: string
  model: string
}

export function orgNoticeStorageKey(userId: number | string | null | undefined): string {
  const id = userId !== null && userId !== undefined && String(userId) !== '' ? String(userId) : 'anon'
  return `corral.speech.orgNotice.${id}`
}

export function orgNoticeFingerprint(cfg: Pick<OrgNoticeConfig, 'provider_id' | 'provider_label' | 'model'>): string {
  return `${cfg.provider_id}|${cfg.provider_label}|${cfg.model}`
}

/**
 * Returns true if the org first-use notice must be displayed before recording.
 * Only applies when source === 'org'. If storage throws or is unavailable,
 * conservatively returns true so the notice is shown every time.
 */
export function needsOrgNotice(
  cfg: OrgNoticeConfig,
  userId: number | string | null | undefined,
  storage: StorageLike | null | undefined = defaultStorage(),
): boolean {
  if (cfg.source !== 'org') return false
  if (!storage) return true
  try {
    const saved = storage.getItem(orgNoticeStorageKey(userId))
    return saved !== orgNoticeFingerprint(cfg)
  } catch {
    return true
  }
}

/** Persist org notice acceptance; returns false if storage failed (caller still proceeds). */
export function rememberOrgNotice(
  cfg: OrgNoticeConfig,
  userId: number | string | null | undefined,
  storage: StorageLike | null | undefined = defaultStorage(),
): boolean {
  if (cfg.source !== 'org') return true
  if (!storage) return false
  try {
    storage.setItem(orgNoticeStorageKey(userId), orgNoticeFingerprint(cfg))
    return true
  } catch {
    return false
  }
}

function defaultStorage(): StorageLike | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null
  } catch {
    return null
  }
}

// --- Keyboard shortcut (Ctrl+Shift+Space on all desktops, IME-safe) ----------

export interface ShortcutKeyEvent {
  ctrlKey: boolean
  shiftKey: boolean
  metaKey: boolean
  altKey: boolean
  code?: string
  key: string
  repeat?: boolean
  isComposing?: boolean
  keyCode?: number
}

/**
 * Matches Ctrl+Shift+Space (Ctrl on macOS too, per task spec).
 * Never triggers while IME composition is active (isComposing or keyCode === 229).
 */
export function isDictationShortcut(e: ShortcutKeyEvent): boolean {
  if (e.isComposing || e.keyCode === 229) return false
  if (e.repeat) return false
  if (!e.ctrlKey || !e.shiftKey || e.metaKey || e.altKey) return false
  return e.code === 'Space' || e.key === ' ' || e.key === 'Spacebar'
}
