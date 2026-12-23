// React hook managing the end-to-end voice dictation lifecycle for a composer
// (shared by AgentsChat and Terminal).

import { useCallback, useEffect, useReducer, useRef, useState } from 'react'
import { ApiError } from '../api'
import { registerDraftCheck, registerReloadBlocker } from '../leaveGuard'
import { useWhenGone } from '../shown'
import { useSpeechConfig, transcribeAudio, type SpeechConfig } from './api'
import {
  CaptureError,
  classifyCaptureError,
  isSpeechCaptureSupported,
  startCapture,
  type CapturedAudio,
  type CaptureHandle,
} from './capture'
import {
  canRetryError,
  decideDictationEscapeAction,
  decideMicToggleAction,
  dictationReducer,
  hasUnhandledDictation,
  hasUnsavedDictation,
  INITIAL_DICTATION_STATE,
  insertAtCursor,
  isDictationActive,
  mapSpeechError,
  needsOrgNotice,
  rememberOrgNotice,
  resolveDictationInsert,
  type DictationState,
  type DictationTarget,
  type DraftAnchor,
} from './logic'
import { MIN_DURATION_MS, samplesToDurationMs, TARGET_SAMPLE_RATE } from './wav'

const unsavedDictationChecks = new Set<() => boolean>()

export function hasActiveUnsavedDictation(): boolean {
  for (const check of unsavedDictationChecks) if (check()) return true
  return false
}

export interface UseDictationOptions {
  target: DictationTarget
  enabled?: boolean
  /** When false (e.g. composer hidden under inline terminal or inactive tab), skip document-level Escape interception. */
  shortcutsEnabled?: boolean
  userId: number | null | undefined
  draftKey: string
  draft: string
  /** Optional synchronous reader for the live draft (used when <Activity mode="hidden"> defers React re-renders). */
  readLiveDraft?: () => string
  setDraft: (next: string) => void
  fieldRef: React.RefObject<HTMLTextAreaElement | null>
  onBeforeInsert?: () => void
  onToast?: (msg: string, err?: boolean) => void
  /** Called synchronously when dictation enters or leaves an eviction-protected state (active or unsaved result). */
  onProtectedChange?: (protectedNow: boolean) => void
}

export interface DictationController {
  config: SpeechConfig
  /** True when the mic button should be rendered (config.available && secure context + AudioWorklet). */
  visible: boolean
  /** True when backend says available=true, even if browser/HTTP does not support capture. */
  supported: boolean
  state: DictationState
  /** True while starting, recording, or transcribing (used to block send/Enter/history). */
  busy: boolean
  /** Toggle start/finish from mic button or Ctrl+Shift+Space (must run synchronously inside gesture). */
  toggle: () => void
  /** Confirm org first-use notice and immediately begin capture (must run synchronously inside click). */
  confirmNotice: () => void
  /** Dismiss org notice without starting. */
  cancelNotice: () => void
  /** Finish recording and send WAV for transcription. */
  finish: () => void
  /** Cancel active recording or in-flight transcription (drops audio/result). */
  cancel: () => void
  /** Transcribe frozen audio after an interruption. */
  transcribeInterrupted: () => void
  /** Retry a retryable transcription failure using the in-memory WAV. */
  retry: () => void
  /** Insert pending transcript at current cursor in active composer. */
  insertPending: () => void
  /** Copy pending transcript to clipboard. */
  copyPending: () => Promise<boolean>
  /** Undo the most recent direct insertion if the draft hasn't been edited further. */
  undoInsert: () => void
  /** Focus the textarea (for "Continue editing" on touch devices inside a tap gesture). */
  focusComposer: () => void
  /** True when user tapped mic while an interrupted recording or pending transcript is still unhandled. */
  replacePrompt: boolean
  /** Explicitly discard the unhandled recording/transcript and start a new recording synchronously. */
  replaceAndRecord: () => void
  /** True when the dictation bar is showing two-step discard/cancel confirmation. */
  confirmDiscard: boolean
  /** Open the two-step discard/cancel confirmation in DictationBar. */
  requestDiscard: () => void
  /** Close the two-step discard/cancel confirmation without discarding. */
  cancelDiscard: () => void
  /** Handle Escape according to current phase; returns true when Escape was consumed. */
  handleEscape: () => boolean
  /** Dismiss pending, interrupted, error, or inserted banner. */
  dismiss: () => void
}

export function useDictation(opts: UseDictationOptions): DictationController {
  const {
    target,
    enabled = true,
    shortcutsEnabled = true,
    userId,
    draftKey,
    draft,
    readLiveDraft,
    setDraft,
    fieldRef,
    onBeforeInsert,
    onToast,
    onProtectedChange,
  } = opts
  const config = useSpeechConfig(enabled)
  const supported = isSpeechCaptureSupported()
  // Visible when backend says available=true. Design: HTTP/unsupported hides button unless needed;
  // we hide on insecure HTTP contexts per design.txt ("以 HTTP 访问的部署不显示麦克风按钮"),
  // while still handling unsupported AudioWorklet cleanly if somehow triggered.
  const visible = enabled && config.available && (typeof window === 'undefined' ? false : window.isSecureContext)

  const [state, dispatchRaw] = useReducer(dictationReducer, INITIAL_DICTATION_STATE)
  const [replacePrompt, setReplacePrompt] = useState(false)
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const stateRef = useRef(state)
  stateRef.current = state
  const protectedNowRef = useRef(false)
  // Always read latest props from async callbacks without stale closures.
  const latest = useRef({ config, userId, draftKey, draft, readLiveDraft, setDraft, onBeforeInsert, onToast, onProtectedChange })
  latest.current = { config, userId, draftKey, draft, readLiveDraft, setDraft, onBeforeInsert, onToast, onProtectedChange }

  const dispatch = useCallback((action: Parameters<typeof dictationReducer>[1]) => {
    const next = dictationReducer(stateRef.current, action)
    stateRef.current = next
    const held = isDictationActive(next) || hasUnsavedDictation(next)
    if (held !== protectedNowRef.current) {
      protectedNowRef.current = held
      latest.current.onProtectedChange?.(held)
    }
    dispatchRaw(action)
  }, [])

  useEffect(() => {
    if (!hasUnhandledDictation(state)) setReplacePrompt(false)
    setConfirmDiscard(false)
  }, [state.phase, state.phase === 'pending' ? state.text : ''])

  // Track unsaved dictation in the currently visible composer for single-tab
  // close confirmation. Cleared on React <Activity mode="hidden"> cleanup so a
  // hidden tab's dictation never blocks closing an unrelated visible tab.
  useEffect(() => {
    const check = () => hasUnsavedDictation(stateRef.current)
    unsavedDictationChecks.add(check)
    return () => {
      unsavedDictationChecks.delete(check)
    }
  }, [])

  // Register page-level unsaved dictation guard (beforeunload) and automatic
  // stale-page reload blocker with useWhenGone() so hiding an agent tab under
  // React <Activity mode="hidden"> keeps page-wide protection active until the
  // tab is truly disposed.
  const kept = useWhenGone()
  const offGuardRef = useRef<(() => void) | null>(null)
  useEffect(() => {
    kept.back()
    if (!offGuardRef.current) {
      const offDraft = registerDraftCheck(() => hasUnsavedDictation(stateRef.current))
      const offReload = registerReloadBlocker(
        'dictation',
        () => isDictationActive(stateRef.current) || hasUnsavedDictation(stateRef.current),
      )
      offGuardRef.current = () => {
        offDraft()
        offReload()
      }
    }
    return () =>
      kept.gone(() => {
        offGuardRef.current?.()
        offGuardRef.current = null
      })
  }, [kept])

  const genRef = useRef(0)
  const aliveRef = useRef(true)
  const captureRef = useRef<CaptureHandle | null>(null)
  const startAbortRef = useRef<AbortController | null>(null)
  const abortRef = useRef<AbortController | null>(null)
  const hintTimerRef = useRef<number | null>(null)
  const tickTimerRef = useRef<number | null>(null)
  const latestRmsRef = useRef(0)

  const clearTickTimer = () => {
    if (tickTimerRef.current !== null) {
      window.clearInterval(tickTimerRef.current)
      tickTimerRef.current = null
    }
  }

  const clearHintTimer = () => {
    if (hintTimerRef.current !== null) {
      window.clearTimeout(hintTimerRef.current)
      hintTimerRef.current = null
    }
  }

  const scheduleHintClear = useCallback((ms = 6000) => {
    clearHintTimer()
    hintTimerRef.current = window.setTimeout(() => {
      hintTimerRef.current = null
      dispatch({ type: 'CLEAR_HINT' })
    }, ms)
  }, [])

  const captureAnchor = useCallback((): DraftAnchor => {
    const cur = latest.current
    const curDraft = cur.readLiveDraft ? cur.readLiveDraft() : cur.draft
    const el = fieldRef.current
    const len = curDraft.length
    const start = el && typeof el.selectionStart === 'number' ? Math.min(el.selectionStart, len) : len
    const end = el && typeof el.selectionEnd === 'number' ? Math.min(Math.max(el.selectionEnd, start), len) : start
    return {
      draftKey: cur.draftKey,
      snapshot: curDraft,
      selectionStart: start,
      selectionEnd: end,
    }
  }, [fieldRef])

  const sendForTranscription = useCallback(
    (audio: { blob: Blob; durationMs: number }, anchor: DraftAnchor, isRetry = false) => {
      const myGen = ++genRef.current
      abortRef.current?.abort()
      const ctl = new AbortController()
      abortRef.current = ctl
      clearHintTimer()

      dispatch({ type: 'START_TRANSCRIBE', audio, retry: isRetry })

      const timeoutMs = Math.max(30_000, Math.min(90_000, 20_000 + audio.durationMs))
      const cfg = latest.current.config
      const lang = cfg.language && cfg.language !== 'auto' ? cfg.language : undefined

      transcribeAudio(audio.blob, { lang, signal: ctl.signal, timeoutMs }).then(
        (res) => {
          if (!aliveRef.current || genRef.current !== myGen) return
          abortRef.current = null
          const cur = latest.current
          const liveDraft = cur.readLiveDraft ? cur.readLiveDraft() : cur.draft
          const resolution = resolveDictationInsert({
            rawText: res.text,
            target,
            anchor,
            currentDraftKey: cur.draftKey,
            currentDraft: liveDraft,
          })
          if (resolution.kind === 'empty') {
            dispatch({ type: 'TRANSCRIBE_EMPTY', hintKey: 'speech.empty' })
            scheduleHintClear(4000)
            return
          }
          if (resolution.kind === 'direct') {
            cur.onBeforeInsert?.()
            cur.setDraft(resolution.nextDraft)
            dispatch({
              type: 'TRANSCRIBE_DIRECT',
              inserted: {
                draftKey: anchor.draftKey,
                before: anchor.snapshot,
                after: resolution.nextDraft,
                insertedText: resolution.text,
                charCount: resolution.charCount,
              },
            })
            scheduleHintClear(8000)
            // Update selection range without forcing keyboard pop-up on touch devices.
            requestAnimationFrame(() => {
              const el = fieldRef.current
              if (!el || !el.isConnected) return
              try {
                if (document.activeElement === el) {
                  el.setSelectionRange(resolution.nextCursor, resolution.nextCursor)
                }
              } catch {
                /* ignore */
              }
            })
            return
          }
          dispatch({ type: 'TRANSCRIBE_PENDING', text: resolution.text })
        },
        (err) => {
          if (!aliveRef.current || genRef.current !== myGen) return
          abortRef.current = null
          if (err instanceof ApiError && err.code === 'aborted') {
            dispatch({ type: 'CANCEL' })
            return
          }
          const code = err instanceof ApiError ? err.code : 'network'
          const msg = err instanceof ApiError ? err.message : undefined
          const mapped = mapSpeechError(code, msg)
          dispatch({ type: 'FAIL', error: mapped, audio })
        },
      )
    },
    [fieldRef, scheduleHintClear, target],
  )

  const finishCaptureNow = useCallback(() => {
    const handle = captureRef.current
    const curState = stateRef.current
    if (!handle || curState.phase !== 'recording') return
    captureRef.current = null
    clearTickTimer()
    const anchor = curState.anchor
    const myGen = genRef.current

    void handle.stop().then(
      (captured: CapturedAudio) => {
        if (!aliveRef.current || genRef.current !== myGen) return
        if (captured.durationMs < MIN_DURATION_MS) {
          dispatch({ type: 'TRANSCRIBE_EMPTY', hintKey: 'speech.tooShort' })
          scheduleHintClear(3500)
          return
        }
        if (captured.isSilent) {
          dispatch({ type: 'TRANSCRIBE_EMPTY', hintKey: 'speech.silent' })
          scheduleHintClear(4000)
          return
        }
        sendForTranscription({ blob: captured.blob, durationMs: captured.durationMs }, anchor, false)
      },
      (err) => {
        if (!aliveRef.current || genRef.current !== myGen) return
        const mapped = mapSpeechError(classifyCaptureError(err))
        dispatch({ type: 'FAIL', error: mapped, audio: null })
      },
    )
  }, [scheduleHintClear, sendForTranscription])

  const finishCaptureRef = useRef(finishCaptureNow)
  finishCaptureRef.current = finishCaptureNow

  // Synchronously starts AudioContext + getUserMedia inside user gesture.
  const beginCaptureSync = useCallback(
    (anchor: DraftAnchor) => {
      clearHintTimer()
      clearTickTimer()
      startAbortRef.current?.abort()
      startAbortRef.current = null
      captureRef.current?.cancel()
      captureRef.current = null
      abortRef.current?.abort()
      abortRef.current = null

      if (!isSpeechCaptureSupported()) {
        dispatch({ type: 'FAIL', error: mapSpeechError('speech_unsupported'), audio: null })
        return
      }

      const cfg = latest.current.config
      const maxSeconds = cfg.max_seconds > 0 ? cfg.max_seconds : 120
      const maxSamples = maxSeconds * TARGET_SAMPLE_RATE
      const myGen = ++genRef.current
      latestRmsRef.current = 0
      dispatch({ type: 'START_CAPTURE', anchor })

      const isCurrent = () => aliveRef.current && genRef.current === myGen
      const startCtl = new AbortController()
      startAbortRef.current = startCtl

      // Called synchronously here so getUserMedia & AudioContext fire inside the user click/keydown!
      startCapture({ maxSamples, isCurrent, signal: startCtl.signal }).then(
        (handle) => {
          if (startAbortRef.current === startCtl) startAbortRef.current = null
          if (!isCurrent()) {
            handle.cancel()
            return
          }
          captureRef.current = handle
          dispatch({ type: 'CAPTURE_READY', maxSeconds })

          handle.onLevel((rms) => {
            if (!isCurrent()) return
            latestRmsRef.current = rms
            dispatch({
              type: 'TICK',
              elapsedMs: samplesToDurationMs(handle.samples(), TARGET_SAMPLE_RATE),
              rms,
            })
          })

          // Fallback interval in case AudioWorklet reports slowly; keeps timer smooth.
          tickTimerRef.current = window.setInterval(() => {
            if (!isCurrent() || captureRef.current !== handle) return
            const elapsedMs = samplesToDurationMs(handle.samples(), TARGET_SAMPLE_RATE)
            dispatch({ type: 'TICK', elapsedMs, rms: latestRmsRef.current })
          }, 200)

          handle.onLimitReached(() => {
            if (!isCurrent()) return
            finishCaptureRef.current()
          })

          handle.onInterrupted((frozen) => {
            if (!isCurrent()) return
            captureRef.current = null
            clearTickTimer()
            if (frozen.durationMs < MIN_DURATION_MS) {
              dispatch({ type: 'TRANSCRIBE_EMPTY', hintKey: 'speech.interruptedShort' })
              scheduleHintClear(4000)
              return
            }
            dispatch({
              type: 'INTERRUPTED',
              audio: { blob: frozen.blob, durationMs: frozen.durationMs },
            })
          })
        },
        (err) => {
          if (startAbortRef.current === startCtl) startAbortRef.current = null
          if (!aliveRef.current || genRef.current !== myGen) return
          clearTickTimer()
          if (err instanceof CaptureError && err.code === 'aborted') {
            dispatch({ type: 'CANCEL' })
            return
          }
          const code = err instanceof CaptureError ? err.code : classifyCaptureError(err)
          dispatch({ type: 'FAIL', error: mapSpeechError(code), audio: null })
        },
      )
    },
    [scheduleHintClear],
  )

  const cancel = useCallback(() => {
    genRef.current++
    clearTickTimer()
    clearHintTimer()
    startAbortRef.current?.abort()
    startAbortRef.current = null
    captureRef.current?.cancel()
    captureRef.current = null
    abortRef.current?.abort()
    abortRef.current = null
    dispatch({ type: 'CANCEL' })
  }, [])

  const startNewCapture = useCallback(() => {
    setReplacePrompt(false)
    const cfg = latest.current.config
    if (!cfg.available) {
      dispatch({ type: 'FAIL', error: mapSpeechError('speech_not_configured'), audio: null })
      return
    }

    const anchor = captureAnchor()
    if (needsOrgNotice(cfg, latest.current.userId)) {
      dispatch({ type: 'SHOW_NOTICE', anchor, providerLabel: cfg.provider_label || cfg.model || 'speech service' })
      return
    }

    // Synchronous call inside click/keydown!
    beginCaptureSync(anchor)
  }, [beginCaptureSync, captureAnchor])

  const toggle = useCallback(() => {
    const cur = stateRef.current
    const action = decideMicToggleAction(cur)
    if (action === 'finish') {
      finishCaptureNow()
      return
    }
    if (action === 'cancel') {
      cancel()
      return
    }
    if (action === 'dismiss_notice') {
      dispatch({ type: 'DISMISS' })
      return
    }
    if (action === 'noop') {
      return
    }
    if (action === 'confirm_replace') {
      setReplacePrompt(true)
      return
    }
    startNewCapture()
  }, [cancel, finishCaptureNow, startNewCapture])

  const replaceAndRecord = useCallback(() => {
    startNewCapture()
  }, [startNewCapture])

  const confirmNotice = useCallback(() => {
    const cur = stateRef.current
    const cfg = latest.current.config
    rememberOrgNotice(cfg, latest.current.userId)
    const anchor = cur.phase === 'notice' ? cur.anchor : captureAnchor()
    // Synchronous inside the "Start recording" button click!
    beginCaptureSync(anchor)
  }, [beginCaptureSync, captureAnchor])

  const cancelNotice = useCallback(() => {
    if (stateRef.current.phase === 'notice') {
      dispatch({ type: 'DISMISS' })
    }
  }, [])

  const transcribeInterrupted = useCallback(() => {
    const cur = stateRef.current
    if (cur.phase !== 'interrupted') return
    sendForTranscription(cur.audio, cur.anchor, false)
  }, [sendForTranscription])

  const retry = useCallback(() => {
    const cur = stateRef.current
    if (!canRetryError(cur) || cur.phase !== 'error' || !cur.audio) return
    sendForTranscription(cur.audio, cur.anchor, true)
  }, [sendForTranscription])

  const insertPending = useCallback(() => {
    const cur = stateRef.current
    if (cur.phase !== 'pending') return
    const { draft: curDraft, setDraft: applyDraft, onBeforeInsert: before } = latest.current
    const el = fieldRef.current
    const len = curDraft.length
    const start = el && typeof el.selectionStart === 'number' ? Math.min(el.selectionStart, len) : len
    const end = el && typeof el.selectionEnd === 'number' ? Math.min(Math.max(el.selectionEnd, start), len) : start
    const { nextDraft, nextCursor } = insertAtCursor(curDraft, cur.text, start, end)
    before?.()
    applyDraft(nextDraft)
    dispatch({ type: 'DISMISS' })
    requestAnimationFrame(() => {
      const f = fieldRef.current
      if (!f || !f.isConnected) return
      try {
        if (document.activeElement === f) f.setSelectionRange(nextCursor, nextCursor)
      } catch {
        /* ignore */
      }
    })
  }, [fieldRef])

  const copyPending = useCallback(async (): Promise<boolean> => {
    const cur = stateRef.current
    if (cur.phase !== 'pending') return false
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(cur.text)
        return true
      }
    } catch {
      /* fallback below */
    }
    try {
      const ta = document.createElement('textarea')
      ta.value = cur.text
      ta.style.position = 'fixed'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(ta)
      return ok
    } catch {
      return false
    }
  }, [])

  const undoInsert = useCallback(() => {
    const cur = stateRef.current
    if (cur.phase !== 'idle' || !cur.inserted) return
    const { draftKey: key, draft: curDraft, setDraft: applyDraft } = latest.current
    if (key === cur.inserted.draftKey && curDraft === cur.inserted.after) {
      applyDraft(cur.inserted.before)
    }
    clearHintTimer()
    dispatch({ type: 'CLEAR_HINT' })
  }, [])

  const focusComposer = useCallback(() => {
    const el = fieldRef.current
    if (!el) return
    el.focus()
    const end = el.value.length
    try {
      el.setSelectionRange(end, end)
    } catch {
      /* ignore */
    }
    clearHintTimer()
    dispatch({ type: 'CLEAR_HINT' })
  }, [fieldRef])

  const dismiss = useCallback(() => {
    clearHintTimer()
    setConfirmDiscard(false)
    dispatch({ type: 'DISMISS' })
  }, [])

  const requestDiscard = useCallback(() => {
    setConfirmDiscard(true)
  }, [])

  const cancelDiscard = useCallback(() => {
    setConfirmDiscard(false)
  }, [])

  const handleEscape = useCallback((): boolean => {
    const action = decideDictationEscapeAction(stateRef.current)
    if (action === 'none') return false
    if (action === 'cancel') {
      cancel()
      return true
    }
    if (action === 'dismiss_notice') {
      dismiss()
      return true
    }
    setConfirmDiscard((open) => !open)
    return true
  }, [cancel, dismiss])

  // Handle Escape according to dictation phase: starting/recording cancels
  // immediately; transcribing/interrupted/pending/retryable-error opens two-step
  // confirmation in DictationBar so audio/transcripts are never silently dropped.
  // Disabled while the composer is hidden (e.g. inline terminal or background tab)
  // so Escape reaches the active terminal without cancelling background recording.
  useEffect(() => {
    if (!shortcutsEnabled || decideDictationEscapeAction(state) === 'none') return
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return
      if (e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return
      if (!handleEscape()) return
      e.preventDefault()
      e.stopPropagation()
    }
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [shortcutsEnabled, state, handleEscape])

  // Cleanup on real unmount or KeptBox disposal only: hiding an agent tab under
  // React <Activity mode="hidden"> keeps active capture / in-flight transcription
  // intact instead of cancelling handles behind a stale 'recording' reducer state.
  const keptAudio = useWhenGone()
  useEffect(() => {
    aliveRef.current = true
    keptAudio.back()
    return () =>
      keptAudio.gone(() => {
        aliveRef.current = false
        genRef.current++
        clearTickTimer()
        clearHintTimer()
        startAbortRef.current?.abort()
        startAbortRef.current = null
        captureRef.current?.cancel()
        captureRef.current = null
        abortRef.current?.abort()
        abortRef.current = null
        dispatch({ type: 'CANCEL' })
      })
  }, [keptAudio])

  return {
    config,
    visible,
    supported,
    state,
    busy: isDictationActive(state),
    toggle,
    confirmNotice,
    cancelNotice,
    finish: finishCaptureNow,
    cancel,
    transcribeInterrupted,
    retry,
    insertPending,
    copyPending,
    undoInsert,
    focusComposer,
    replacePrompt,
    replaceAndRecord,
    confirmDiscard,
    requestDiscard,
    cancelDiscard,
    handleEscape,
    dismiss,
  }
}
