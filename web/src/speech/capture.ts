// Browser microphone capture via AudioWorklet -> 16 kHz mono PCM16 WAV.
//
// iOS Safari / PWA requirements honored here:
// - Both AudioContext construction/resume() and navigator.mediaDevices.getUserMedia()
//   are initiated synchronously in the caller's click/keydown turn before any await.
// - The AudioWorklet script is loaded from a same-origin hashed build asset
//   (no blob: or data: URL, compatible with CSP script-src 'self').
// - All MediaStream tracks are stopped and the AudioContext is closed immediately
//   upon stop, freeze, cancel, interruption, or error so the OS mic indicator turns off.

import speechWorkletUrl from 'virtual:speech-worklet-url'
import {
  concatInt16,
  encodeWav,
  samplesToDurationMs,
  SILENCE_RMS_THRESHOLD,
  TARGET_SAMPLE_RATE,
} from './wav'

const FLUSH_TIMEOUT_MS = 300

export type CaptureErrorCode =
  | 'speech_unsupported'
  | 'speech_mic_denied'
  | 'speech_mic_not_found'
  | 'speech_mic_busy'
  | 'speech_capture_failed'
  | 'aborted'

export class CaptureError extends Error {
  readonly code: CaptureErrorCode
  constructor(code: CaptureErrorCode, message?: string) {
    super(message ?? code)
    this.name = 'CaptureError'
    this.code = code
  }
}

export interface CapturedAudio {
  blob: Blob
  samples: number
  durationMs: number
  peakRms: number
  isSilent: boolean
}

export interface CaptureHandle {
  /** Register callback receiving normalized RMS amplitude [0..1] every ~50 ms. */
  onLevel: (cb: (rms: number) => void) => void
  /** Register callback invoked when capture is interrupted (background, track ended, AudioContext interrupted). */
  onInterrupted: (cb: (frozen: CapturedAudio) => void) => void
  /** Register callback invoked once when captured samples reach maxSamples. */
  onLimitReached: (cb: () => void) => void
  /** Total 16 kHz PCM samples received so far (for accurate sample-based elapsed timing). */
  samples: () => number
  /** Flush remaining samples from the Worklet (up to 300 ms), release mic, and encode WAV. */
  stop: () => Promise<CapturedAudio>
  /** Immediately release mic and encode already-received samples as WAV without waiting for flush. */
  freeze: () => CapturedAudio
  /** Discard buffered audio and immediately release mic & AudioContext. */
  cancel: () => void
}

export interface StartCaptureOptions {
  maxSamples: number
  /** Returns false if the user cancelled/re-triggered/unmounted while permission/setup was pending. */
  isCurrent: () => boolean
  /** Optional abort signal fired immediately on cancel/re-trigger/unmount during initialization. */
  signal?: AbortSignal
  workletUrl?: string
}

type AudioContextCtor = typeof AudioContext

function getAudioContextCtor(): AudioContextCtor | null {
  if (typeof window === 'undefined') return null
  const w = window as unknown as { AudioContext?: AudioContextCtor; webkitAudioContext?: AudioContextCtor }
  return w.AudioContext ?? w.webkitAudioContext ?? null
}

/** Whether this browser & page context can record audio via AudioWorklet. */
export function isSpeechCaptureSupported(): boolean {
  if (typeof window === 'undefined' || typeof navigator === 'undefined') return false
  if (!window.isSecureContext) return false
  if (!navigator.mediaDevices || typeof navigator.mediaDevices.getUserMedia !== 'function') return false
  if (!getAudioContextCtor()) return false
  if (typeof AudioWorkletNode === 'undefined') return false
  return true
}

export function classifyCaptureError(err: unknown): CaptureErrorCode {
  if (err instanceof CaptureError) return err.code
  const name = typeof err === 'object' && err !== null && 'name' in err ? String((err as { name: unknown }).name) : ''
  if (name === 'NotAllowedError' || name === 'PermissionDeniedError') return 'speech_mic_denied'
  if (name === 'NotFoundError' || name === 'DevicesNotFoundError' || name === 'OverconstrainedError') return 'speech_mic_not_found'
  if (name === 'NotReadableError' || name === 'TrackStartError' || name === 'AbortError') return 'speech_mic_busy'
  if (name === 'SecurityError' || name === 'TypeError') return 'speech_unsupported'
  return 'speech_capture_failed'
}

function stopStream(stream: MediaStream | null | undefined) {
  if (!stream) return
  for (const track of stream.getTracks()) {
    try {
      track.stop()
    } catch {
      /* ignore */
    }
  }
}

function closeContext(ctx: AudioContext | null | undefined) {
  if (!ctx || ctx.state === 'closed') return
  try {
    void ctx.close().catch(() => {})
  } catch {
    /* ignore */
  }
}

/**
 * Start microphone capture.
 * MUST be called synchronously inside a user click/key gesture so AudioContext
 * creation/resume and getUserMedia happen within the iOS activation window.
 */
export function startCapture(opts: StartCaptureOptions): Promise<CaptureHandle> {
  if (opts.signal?.aborted || !opts.isCurrent()) {
    return Promise.reject(new CaptureError('aborted'))
  }
  if (!isSpeechCaptureSupported()) {
    return Promise.reject(new CaptureError('speech_unsupported'))
  }

  const AudioCtx = getAudioContextCtor()!
  let ctx: AudioContext | null = null
  let streamPromise: Promise<MediaStream>

  // Synchronously initiate BOTH AudioContext and getUserMedia before any await.
  try {
    ctx = new AudioCtx()
    if (ctx.state === 'suspended') {
      void ctx.resume().catch(() => {})
    }
    streamPromise = navigator.mediaDevices.getUserMedia({
      audio: {
        channelCount: { ideal: 1 },
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
      video: false,
    })
  } catch (err) {
    closeContext(ctx)
    return Promise.reject(new CaptureError(classifyCaptureError(err)))
  }

  const workletUrl = opts.workletUrl ?? speechWorkletUrl
  const maxSamples = Math.max(TARGET_SAMPLE_RATE, Math.floor(opts.maxSamples))

  return finishStart(ctx, streamPromise, workletUrl, maxSamples, opts.isCurrent, opts.signal)
}

async function finishStart(
  ctx: AudioContext,
  streamPromise: Promise<MediaStream>,
  workletUrl: string,
  maxSamples: number,
  isCurrent: () => boolean,
  signal?: AbortSignal,
): Promise<CaptureHandle> {
  let stream: MediaStream | null = null
  let source: MediaStreamAudioSourceNode | null = null
  let worklet: AudioWorkletNode | null = null
  let silence: GainNode | null = null
  let detachListeners: () => void = () => {}
  let abortedOrFailed = false
  let streamStopped = false
  let ctxClosed = false

  const abortCleanup = () => {
    abortedOrFailed = true
    detachListeners()
    detachListeners = () => {}
    if (worklet) {
      try {
        worklet.port.postMessage({ type: 'stop' })
      } catch {
        /* ignore */
      }
      worklet.port.onmessage = null
    }
    try {
      source?.disconnect()
    } catch {
      /* ignore */
    }
    try {
      worklet?.disconnect()
    } catch {
      /* ignore */
    }
    try {
      silence?.disconnect()
    } catch {
      /* ignore */
    }
    source = null
    worklet = null
    silence = null
    if (stream && !streamStopped) {
      streamStopped = true
      stopStream(stream)
    }
    if (!ctxClosed) {
      ctxClosed = true
      closeContext(ctx)
    }
  }

  const chunks: Int16Array[] = []
  let totalSamples = 0
  let peakRms = 0
  let closed = false
  let limitNotified = false
  let levelCb: ((rms: number) => void) | null = null
  let interruptedCb: ((frozen: CapturedAudio) => void) | null = null
  let limitCb: (() => void) | null = null
  let flushResolve: (() => void) | null = null

  const buildAudio = (): CapturedAudio => {
    const pcm = concatInt16(chunks, maxSamples)
    const wav = encodeWav(pcm, TARGET_SAMPLE_RATE)
    return {
      blob: new Blob([wav], { type: 'audio/wav' }),
      samples: pcm.length,
      durationMs: samplesToDurationMs(pcm.length, TARGET_SAMPLE_RATE),
      peakRms,
      isSilent: peakRms < SILENCE_RMS_THRESHOLD,
    }
  }

  const releaseResources = () => {
    if (closed) return
    closed = true
    abortCleanup()
  }

  const triggerInterrupt = () => {
    if (closed) return
    releaseResources()
    const frozen = buildAudio()
    chunks.length = 0
    interruptedCb?.(frozen)
  }

  const onVisChange = () => {
    if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
      triggerInterrupt()
    }
  }
  const onTrackEnded = () => triggerInterrupt()
  const onCtxStateChange = () => {
    const state = ctx.state as string
    if (state === 'interrupted' || state === 'closed') {
      triggerInterrupt()
    }
  }

  const acceptChunk = (pcm: Int16Array | undefined, rms: number | undefined) => {
    if (pcm && pcm.length > 0 && totalSamples < maxSamples) {
      const remaining = maxSamples - totalSamples
      const slice = pcm.length <= remaining ? pcm : pcm.subarray(0, remaining)
      chunks.push(slice)
      totalSamples += slice.length
    }
    if (typeof rms === 'number' && Number.isFinite(rms)) {
      if (rms > peakRms) peakRms = rms
      levelCb?.(rms)
    }
    if (totalSamples >= maxSamples && !limitNotified) {
      limitNotified = true
      limitCb?.()
    }
  }

  let rejectAbort: ((err: CaptureError) => void) | null = null
  const abortPromise = new Promise<never>((_, reject) => {
    rejectAbort = reject
  })
  // Prevent unhandled rejection when initialization finishes before abort.
  abortPromise.catch(() => {})

  const onAbort = () => {
    abortCleanup()
    rejectAbort?.(new CaptureError('aborted'))
  }
  if (signal) {
    if (signal.aborted) {
      onAbort()
    } else {
      signal.addEventListener('abort', onAbort, { once: true })
    }
  }

  // Ensure any late-resolving MediaStream is immediately stopped if setup fails or is cancelled.
  const trackedStream = streamPromise.then((s) => {
    stream = s
    if (abortedOrFailed || signal?.aborted || !isCurrent()) {
      abortCleanup()
    }
    return s
  })
  trackedStream.catch(() => {})

  let activeWorklet: AudioWorkletNode
  try {
    if (abortedOrFailed || signal?.aborted || !isCurrent()) {
      abortCleanup()
      throw new CaptureError('aborted')
    }
    // Load worklet module concurrently with getUserMedia if audioWorklet exists.
    if (!ctx.audioWorklet) {
      throw new CaptureError('speech_unsupported')
    }
    const modulePromise = ctx.audioWorklet.addModule(workletUrl)
    modulePromise.catch(() => {})

    const [resolvedStream] = await Promise.race([
      Promise.all([trackedStream, modulePromise]),
      abortPromise,
    ])
    stream = resolvedStream

    if (abortedOrFailed || signal?.aborted || !isCurrent()) {
      abortCleanup()
      throw new CaptureError('aborted')
    }

    if (ctx.state === 'suspended') {
      await Promise.race([ctx.resume(), abortPromise])
    }
    if (abortedOrFailed || signal?.aborted || !isCurrent()) {
      abortCleanup()
      throw new CaptureError('aborted')
    }

    source = ctx.createMediaStreamSource(stream)
    worklet = new AudioWorkletNode(ctx, 'corral-pcm-capture', {
      numberOfInputs: 1,
      numberOfOutputs: 1,
      channelCount: 1,
    })
    // Connect through a zero-gain node to destination so Chrome/Safari pull audio frames
    // without playing microphone audio back to speakers.
    silence = ctx.createGain()
    silence.gain.value = 0

    source.connect(worklet)
    worklet.connect(silence)
    silence.connect(ctx.destination)

    const tracks = stream.getAudioTracks()
    detachListeners = () => {
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVisChange)
      }
      for (const tr of tracks) {
        tr.removeEventListener('ended', onTrackEnded)
      }
      ctx.removeEventListener('statechange', onCtxStateChange)
    }

    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisChange)
    }
    for (const tr of tracks) {
      tr.addEventListener('ended', onTrackEnded)
    }
    ctx.addEventListener('statechange', onCtxStateChange)

    worklet.port.onmessage = (e: MessageEvent) => {
      const msg = e.data
      if (!msg || typeof msg !== 'object') return
      if (msg.type === 'chunk') {
        acceptChunk(msg.pcm, msg.rms)
      } else if (msg.type === 'flushed') {
        acceptChunk(msg.pcm, msg.rms)
        if (flushResolve) {
          const resolve = flushResolve
          flushResolve = null
          resolve()
        }
      }
    }
    activeWorklet = worklet
  } catch (err) {
    abortCleanup()
    if (err instanceof CaptureError) throw err
    throw new CaptureError(classifyCaptureError(err))
  } finally {
    signal?.removeEventListener('abort', onAbort)
  }

  return {
    onLevel: (cb) => {
      levelCb = cb
    },
    onInterrupted: (cb) => {
      interruptedCb = cb
    },
    onLimitReached: (cb) => {
      limitCb = cb
    },
    samples: () => totalSamples,
    stop: async () => {
      if (closed) {
        return buildAudio()
      }
      await new Promise<void>((resolve) => {
        let done = false
        const finish = () => {
          if (done) return
          done = true
          clearTimeout(timer)
          flushResolve = null
          resolve()
        }
        flushResolve = finish
        const timer = setTimeout(finish, FLUSH_TIMEOUT_MS)
        try {
          activeWorklet.port.postMessage({ type: 'flush' })
        } catch {
          finish()
        }
      })
      releaseResources()
      const audio = buildAudio()
      chunks.length = 0
      return audio
    },
    freeze: () => {
      releaseResources()
      const audio = buildAudio()
      chunks.length = 0
      return audio
    },
    cancel: () => {
      releaseResources()
      chunks.length = 0
      totalSamples = 0
    },
  }
}
