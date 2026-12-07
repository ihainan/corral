// Unit tests for voice dictation (WAV encoding, resampling, state machine,
// insertion rules, terminal control-char cleaning, error mapping, org notice
// persistence, and keyboard shortcut matching).

import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpile(relPath, rewrites = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  let { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  for (const [pattern, replacement] of Object.entries(rewrites)) {
    outputText = outputText.replace(new RegExp(pattern, 'g'), replacement)
  }
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const sendTextURL = transpile('../src/terminal/sendText.ts')
const wavURL = transpile('../src/speech/wav.ts')
const logicURL = transpile('../src/speech/logic.ts', {
  'from [\'\"]\\.\\./terminal/sendText[\'\"]': `from ${JSON.stringify(sendTextURL)}`,
})

const wav = await import(wavURL)
const logic = await import(logicURL)

// 1. WAV encoding ------------------------------------------------------------
{
  const samples = new Int16Array([0, 1000, -1000, 32767, -32768])
  const buf = wav.encodeWav(samples, 16000)
  assert.equal(buf.byteLength, 44 + samples.length * 2, 'WAV byte length must be 44 + 2*N')
  const view = new DataView(buf)
  const ascii = (off, len) => String.fromCharCode(...new Uint8Array(buf, off, len))

  assert.equal(ascii(0, 4), 'RIFF')
  assert.equal(view.getUint32(4, true), 36 + samples.length * 2, 'RIFF chunk size')
  assert.equal(ascii(8, 4), 'WAVE')
  assert.equal(ascii(12, 4), 'fmt ')
  assert.equal(view.getUint32(16, true), 16, 'PCM fmt chunk size')
  assert.equal(view.getUint16(20, true), 1, 'audio format PCM = 1')
  assert.equal(view.getUint16(22, true), 1, 'mono = 1 channel')
  assert.equal(view.getUint32(24, true), 16000, 'sample rate 16 kHz')
  assert.equal(view.getUint32(28, true), 32000, 'byte rate = 16000 * 2')
  assert.equal(view.getUint16(32, true), 2, 'block align = 2 bytes')
  assert.equal(view.getUint16(34, true), 16, 'bits per sample = 16')
  assert.equal(ascii(36, 4), 'data')
  assert.equal(view.getUint32(40, true), samples.length * 2, 'data subchunk byte size')

  for (let i = 0; i < samples.length; i++) {
    assert.equal(view.getInt16(44 + i * 2, true), samples[i], `PCM16 sample[${i}]`)
  }

  // Empty WAV still has valid 44-byte header
  const emptyBuf = wav.encodeWav(new Int16Array(0))
  assert.equal(emptyBuf.byteLength, 44)
  assert.equal(new DataView(emptyBuf).getUint32(4, true), 36)
  assert.equal(new DataView(emptyBuf).getUint32(40, true), 0)
}

// 2. Resampling & mono downmix & PCM16 conversion ----------------------------
{
  // 48 kHz -> 16 kHz (exact 3:1 ratio)
  const sr48 = 48000
  const freq = 440
  const in48 = new Float32Array(sr48) // 1 second
  for (let i = 0; i < sr48; i++) in48[i] = Math.sin((2 * Math.PI * freq * i) / sr48)
  const out16 = wav.resampleLinear(in48, sr48, 16000)
  assert.equal(out16.length, 16000, '1s at 48 kHz resamples to 16000 samples')
  // Verify sine wave frequency preserved (RMS ~ 0.707)
  const rms = wav.computeRms(out16)
  assert.ok(Math.abs(rms - Math.SQRT1_2) < 0.02, `expected ~0.707 RMS, got ${rms}`)

  // 44.1 kHz -> 16 kHz streaming across 128-frame AudioWorklet chunks
  const sr441 = 44100
  const resampler = new wav.LinearResampler(sr441, 16000)
  const chunks = []
  let total = 0
  for (let off = 0; off < sr441; off += 128) {
    const n = Math.min(128, sr441 - off)
    const block = new Float32Array(n)
    for (let i = 0; i < n; i++) block[i] = Math.sin((2 * Math.PI * 500 * (off + i)) / sr441)
    const resampled = resampler.process(block)
    chunks.push(wav.floatToPcm16(resampled))
    total += resampled.length
  }
  assert.ok(Math.abs(total - 16000) <= 2, `1s at 44.1 kHz in 128-frame chunks -> ~16000 samples, got ${total}`)
  const merged = wav.concatInt16(chunks)
  assert.equal(merged.length, total)
  assert.ok(Math.abs(wav.computeRms(merged) - Math.SQRT1_2) < 0.03)

  // 16 kHz passthrough
  const in16 = new Float32Array([0.25, -0.5, 0.75])
  const pass = wav.resampleLinear(in16, 16000, 16000)
  assert.deepEqual([...pass], [...in16])

  // Mono downmix
  const mono = wav.mixToMono([new Float32Array([1, -1, 0.5]), new Float32Array([-1, -1, 0.5])])
  assert.deepEqual([...mono], [0, -1, 0.5])

  // PCM16 clamping & NaN safety
  const pcm = wav.floatToPcm16(new Float32Array([-2, -1, 0, 1, 2, Number.NaN]))
  assert.deepEqual([...pcm], [-32768, -32768, 0, 32767, 32767, 0])

  // concatInt16 maxSamples cap
  const capped = wav.concatInt16([new Int16Array([1, 2, 3]), new Int16Array([4, 5, 6])], 4)
  assert.deepEqual([...capped], [1, 2, 3, 4])
}

// 3. State machine transitions (start/finish/cancel/timeout/limit/retry) -----
{
  const anchor = { draftKey: 'agents a1', snapshot: 'hello ', selectionStart: 6, selectionEnd: 6 }
  const fakeAudio = { blob: new Blob([new Uint8Array(44)], { type: 'audio/wav' }), durationMs: 3200 }

  // Idle -> Notice -> Starting -> Recording -> Tick (near limit) -> Transcribing -> Direct insert
  let s = logic.INITIAL_DICTATION_STATE
  assert.equal(s.phase, 'idle')
  assert.equal(logic.isDictationActive(s), false)

  s = logic.dictationReducer(s, { type: 'SHOW_NOTICE', anchor, providerLabel: '阿里云百炼' })
  assert.equal(s.phase, 'notice')
  assert.equal(s.providerLabel, '阿里云百炼')

  s = logic.dictationReducer(s, { type: 'START_CAPTURE', anchor })
  assert.equal(s.phase, 'starting')
  assert.equal(logic.isDictationActive(s), true)

  s = logic.dictationReducer(s, { type: 'CAPTURE_READY', maxSeconds: 120 })
  assert.equal(s.phase, 'recording')
  assert.equal(s.nearLimit, false)

  // At 105s (15s left): not near limit
  s = logic.dictationReducer(s, { type: 'TICK', elapsedMs: 105_000, rms: 0.2 })
  assert.equal(s.phase, 'recording')
  assert.equal(s.nearLimit, false)

  // At 111s (9s left): near limit!
  s = logic.dictationReducer(s, { type: 'TICK', elapsedMs: 111_000, rms: 0.3 })
  assert.equal(s.nearLimit, true)

  // Finish -> Transcribing
  s = logic.dictationReducer(s, { type: 'START_TRANSCRIBE', audio: fakeAudio })
  assert.equal(s.phase, 'transcribing')
  assert.equal(s.retryCount, 0)
  assert.equal(logic.isDictationActive(s), true)

  // Timeout failure -> Error with retry available (1st time)
  s = logic.dictationReducer(s, {
    type: 'FAIL',
    error: logic.mapSpeechError('speech_timeout'),
    audio: fakeAudio,
  })
  assert.equal(s.phase, 'error')
  assert.equal(logic.canRetryError(s), true, 'first timeout should allow 1 retry')
  assert.ok(s.audio !== null, 'WAV retained in memory for retry')

  // Retry -> Transcribing (retryCount = 1)
  s = logic.dictationReducer(s, { type: 'START_TRANSCRIBE', audio: s.audio, retry: true })
  assert.equal(s.phase, 'transcribing')
  assert.equal(s.retryCount, 1)

  // Fail again -> Retry exhausted, audio dropped!
  s = logic.dictationReducer(s, {
    type: 'FAIL',
    error: logic.mapSpeechError('network'),
    audio: fakeAudio,
  })
  assert.equal(s.phase, 'error')
  assert.equal(logic.canRetryError(s), false, 'retry exhausted after 1 retry')
  assert.equal(s.audio, null, 'audio dropped once retry budget exhausted')

  // Non-retryable error drops audio immediately
  let s2 = logic.dictationReducer(logic.INITIAL_DICTATION_STATE, { type: 'START_CAPTURE', anchor })
  s2 = logic.dictationReducer(s2, { type: 'CAPTURE_READY', maxSeconds: 120 })
  s2 = logic.dictationReducer(s2, { type: 'START_TRANSCRIBE', audio: fakeAudio })
  s2 = logic.dictationReducer(s2, {
    type: 'FAIL',
    error: logic.mapSpeechError('speech_quota_exceeded'),
    audio: fakeAudio,
  })
  assert.equal(s2.phase, 'error')
  assert.equal(logic.canRetryError(s2), false)
  assert.equal(s2.audio, null)

  // Cancel from recording or transcribing returns to idle
  let s3 = logic.dictationReducer(logic.INITIAL_DICTATION_STATE, { type: 'START_CAPTURE', anchor })
  s3 = logic.dictationReducer(s3, { type: 'CAPTURE_READY', maxSeconds: 120 })
  s3 = logic.dictationReducer(s3, { type: 'CANCEL' })
  assert.equal(s3.phase, 'idle')

  // Interrupted flow: recording -> interrupted -> transcribing -> pending
  let s4 = logic.dictationReducer(logic.INITIAL_DICTATION_STATE, { type: 'START_CAPTURE', anchor })
  s4 = logic.dictationReducer(s4, { type: 'CAPTURE_READY', maxSeconds: 120 })
  s4 = logic.dictationReducer(s4, { type: 'INTERRUPTED', audio: fakeAudio })
  assert.equal(s4.phase, 'interrupted')
  s4 = logic.dictationReducer(s4, { type: 'START_TRANSCRIBE', audio: s4.audio })
  assert.equal(s4.phase, 'transcribing')
  s4 = logic.dictationReducer(s4, { type: 'TRANSCRIBE_PENDING', text: '测试文本' })
  assert.equal(s4.phase, 'pending')
  assert.equal(s4.text, '测试文本')
}

// 4. Insertion rules (unchanged -> direct at cursor; changed -> pending) ------
{
  // Unchanged draft: insert at middle cursor position
  const anchor = { draftKey: 'agents s1', snapshot: 'git  main', selectionStart: 4, selectionEnd: 4 }
  const r1 = logic.resolveDictationInsert({
    rawText: '  rebase ',
    target: 'chat',
    anchor,
    currentDraftKey: 'agents s1',
    currentDraft: 'git  main',
  })
  assert.equal(r1.kind, 'direct')
  assert.equal(r1.nextDraft, 'git rebase main')
  assert.equal(r1.nextCursor, 10)

  // Unchanged draft with active selection: replaces selection
  const selAnchor = { draftKey: 'agents s1', snapshot: 'run oldtest now', selectionStart: 4, selectionEnd: 11 }
  const rSel = logic.resolveDictationInsert({
    rawText: 'pytest',
    target: 'chat',
    anchor: selAnchor,
    currentDraftKey: 'agents s1',
    currentDraft: 'run oldtest now',
  })
  assert.equal(rSel.kind, 'direct')
  assert.equal(rSel.nextDraft, 'run pytest now')
  assert.equal(rSel.nextCursor, 10)

  // Draft edited during transcription -> pending!
  const rEdited = logic.resolveDictationInsert({
    rawText: '跑一下测试',
    target: 'chat',
    anchor,
    currentDraftKey: 'agents s1',
    currentDraft: 'git status',
  })
  assert.equal(rEdited.kind, 'pending')
  assert.equal(rEdited.text, '跑一下测试')

  // Switched to another session/pane -> pending!
  const rSwitched = logic.resolveDictationInsert({
    rawText: '查看日志',
    target: 'chat',
    anchor,
    currentDraftKey: 'agents s2',
    currentDraft: 'git  main',
  })
  assert.equal(rSwitched.kind, 'pending')
  assert.equal(rSwitched.text, '查看日志')

  // Empty / whitespace-only result -> empty
  const rEmpty = logic.resolveDictationInsert({
    rawText: '   \u0000\u001b  ',
    target: 'terminal',
    anchor,
    currentDraftKey: 'agents s1',
    currentDraft: 'git  main',
  })
  assert.equal(rEmpty.kind, 'empty')
}

// 5. Terminal control character & invisible character cleaning ----------------
{
  // ESC, bracketed paste end, C0/C1 controls, zero-width, bidi, BOM, newlines & tabs
  const dirty = '\ufeffecho\u200b \x1b[201~hi\x00\x07\x7f\u009b\u202e\nrm -rf /\tnow\u00ad'
  const cleanedTerm = logic.sanitizeTranscript(dirty, 'terminal')
  assert.equal(cleanedTerm.includes('\x1b'), false, 'no ESC in terminal output')
  assert.equal(cleanedTerm.includes('\x00'), false, 'no NUL')
  assert.equal(cleanedTerm.includes('\x07'), false, 'no BEL')
  assert.equal(cleanedTerm.includes('\x7f'), false, 'no DEL')
  assert.equal(cleanedTerm.includes('\u009b'), false, 'no CSI')
  assert.equal(cleanedTerm.includes('\u200b'), false, 'no ZWSP')
  assert.equal(cleanedTerm.includes('\u202e'), false, 'no bidi override')
  assert.equal(cleanedTerm.includes('\ufeff'), false, 'no BOM')
  assert.equal(cleanedTerm.includes('\u00ad'), false, 'no soft hyphen')
  assert.equal(cleanedTerm.includes('\n'), false, 'terminal single-line converts newline to space')
  assert.equal(cleanedTerm.includes('\t'), false, 'terminal converts tab to space')
  assert.equal(cleanedTerm, 'echo [201~hi rm -rf / now')

  // Chat preserves normal newlines & tabs while stripping control chars
  const cleanedChat = logic.sanitizeTranscript('  第一行\x1b[31m\n第二行\t内容  ', 'chat')
  assert.equal(cleanedChat, '第一行[31m\n第二行\t内容')
}

// 6. Error code -> messageKey & retryability mapping (.brief/contract.md) -----
{
  const expected = [
    ['speech_not_configured', 'speech.err.notConfigured', false],
    ['speech_bad_audio', 'speech.err.badAudio', false],
    ['speech_too_long', 'speech.err.tooLong', false],
    ['speech_quota_exceeded', 'speech.err.quotaExceeded', false],
    ['speech_busy', 'speech.err.busy', true],
    ['speech_upstream_error', 'speech.err.upstream', true],
    ['speech_timeout', 'speech.err.timeout', true],
    ['network', 'speech.err.network', true],
    ['speech_mic_denied', 'speech.err.micDenied', false],
    ['speech_mic_not_found', 'speech.err.micNotFound', false],
    ['speech_mic_busy', 'speech.err.micBusy', false],
    ['speech_unsupported', 'speech.err.unsupported', false],
  ]
  for (const [code, key, retryable] of expected) {
    const info = logic.mapSpeechError(code)
    assert.equal(info.messageKey, key, `error ${code} -> ${key}`)
    assert.equal(info.retryable, retryable, `error ${code} retryable=${retryable}`)
  }
}

// 7. First-use org notice persistence & storage failure fallback --------------
{
  const mem = new Map()
  const store = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => void mem.set(k, v),
  }
  const orgCfg = { source: 'org', provider_id: 'bailian', provider_label: '阿里云百炼', model: 'qwen3-asr-flash' }
  const userCfg = { source: 'user', provider_id: 'openai', provider_label: 'OpenAI', model: 'gpt-transcribe' }

  // source=user never prompts
  assert.equal(logic.needsOrgNotice(userCfg, 42, store), false)

  // source=org prompts first time, remembered after accept
  assert.equal(logic.needsOrgNotice(orgCfg, 42, store), true)
  assert.equal(logic.rememberOrgNotice(orgCfg, 42, store), true)
  assert.equal(logic.needsOrgNotice(orgCfg, 42, store), false)

  // Different user on same device still sees prompt
  assert.equal(logic.needsOrgNotice(orgCfg, 99, store), true)

  // Provider changed -> prompts again
  const newOrgCfg = { source: 'org', provider_id: 'groq', provider_label: 'Groq', model: 'whisper-large-v3-turbo' }
  assert.equal(logic.needsOrgNotice(newOrgCfg, 42, store), true)

  // Storage throws (private mode / blocked localStorage) -> always prompts
  const brokenStore = {
    getItem: () => {
      throw new Error('QuotaExceededError')
    },
    setItem: () => {
      throw new Error('QuotaExceededError')
    },
  }
  assert.equal(logic.needsOrgNotice(orgCfg, 42, brokenStore), true)
  assert.equal(logic.rememberOrgNotice(orgCfg, 42, brokenStore), false)
  assert.equal(logic.needsOrgNotice(orgCfg, 42, brokenStore), true)
}

// 8. Shortcut matching (Ctrl+Shift+Space, IME-safe) ---------------------------
{
  assert.equal(logic.isDictationShortcut({ ctrlKey: true, shiftKey: true, metaKey: false, altKey: false, code: 'Space', key: ' ' }), true)
  // Mac Cmd+Shift+Space does NOT trigger (spec: Ctrl on Mac too)
  assert.equal(logic.isDictationShortcut({ ctrlKey: false, shiftKey: true, metaKey: true, altKey: false, code: 'Space', key: ' ' }), false)
  // IME composing must never be interrupted
  assert.equal(logic.isDictationShortcut({ ctrlKey: true, shiftKey: true, metaKey: false, altKey: false, code: 'Space', key: ' ', isComposing: true }), false)
  assert.equal(logic.isDictationShortcut({ ctrlKey: true, shiftKey: true, metaKey: false, altKey: false, code: 'Space', key: ' ', keyCode: 229 }), false)
  // Repeat ignored
  assert.equal(logic.isDictationShortcut({ ctrlKey: true, shiftKey: true, metaKey: false, altKey: false, code: 'Space', key: ' ', repeat: true }), false)
  // Plain Ctrl+Space (IME switch) ignored
  assert.equal(logic.isDictationShortcut({ ctrlKey: true, shiftKey: false, metaKey: false, altKey: false, code: 'Space', key: ' ' }), false)
}

// 9. Time formatting ----------------------------------------------------------
{
  assert.equal(logic.formatSpeechTime(0), '0:00')
  assert.equal(logic.formatSpeechTime(12_900), '0:12')
  assert.equal(logic.formatSpeechTime(120_000), '2:00')
  assert.equal(logic.formatSpeechLimit(120), '2:00')
}

// 10. Capture cancellation during pending Worklet addModule / getUserMedia ----
{
  const dummyWorkletMod = `data:text/javascript;base64,${Buffer.from('export default "/assets/pcm-worklet.js"').toString('base64')}`
  const captureURL = transpile('../src/speech/capture.ts', {
    'from [\'\"]virtual:speech-worklet-url[\'\"]': `from ${JSON.stringify(dummyWorkletMod)}`,
    'from [\'\"]\\./wav[\'\"]': `from ${JSON.stringify(wavURL)}`,
  })
  const capture = await import(captureURL)

  function createDeferred() {
    let resolve, reject
    const promise = new Promise((res, rej) => {
      resolve = res
      reject = rej
    })
    return { promise, resolve, reject }
  }

  function installCaptureMocks({
    streamPromise,
    addModulePromise,
    initialState = 'running',
    resumeImpl,
    workletCtorImpl,
    sourceConnectImpl,
    workletConnectImpl,
    trackCount = 1,
  }) {
    const stats = {
      trackStops: 0,
      ctxCloses: 0,
      sourcesCreated: 0,
      sourcesDisconnected: 0,
      workletsCreated: 0,
      workletsDisconnected: 0,
      gainsDisconnected: 0,
    }
    const makeStream = () => {
      const tracks = Array.from({ length: trackCount }, () => ({
        stop: () => {
          stats.trackStops++
        },
        addEventListener: () => {},
        removeEventListener: () => {},
      }))
      return {
        getTracks: () => tracks,
        getAudioTracks: () => tracks,
      }
    }

    class FakeAudioContext {
      constructor() {
        this.state = initialState
        this.destination = {}
        this.audioWorklet = {
          addModule: () => addModulePromise,
        }
      }
      resume() {
        if (resumeImpl) return resumeImpl(this)
        this.state = 'running'
        return Promise.resolve()
      }
      close() {
        stats.ctxCloses++
        this.state = 'closed'
        return Promise.resolve()
      }
      createMediaStreamSource() {
        stats.sourcesCreated++
        return {
          connect: (dest) => {
            if (sourceConnectImpl) sourceConnectImpl(dest)
          },
          disconnect: () => {
            stats.sourcesDisconnected++
          },
        }
      }
      createGain() {
        return {
          gain: { value: 0 },
          connect: () => {},
          disconnect: () => {
            stats.gainsDisconnected++
          },
        }
      }
      addEventListener() {}
      removeEventListener() {}
    }

    class FakeAudioWorkletNode {
      constructor(ctx, name, opts) {
        if (workletCtorImpl) workletCtorImpl(ctx, name, opts)
        stats.workletsCreated++
        this.port = { postMessage: () => {}, onmessage: null }
      }
      connect(dest) {
        if (workletConnectImpl) workletConnectImpl(dest)
      }
      disconnect() {
        stats.workletsDisconnected++
      }
    }

    globalThis.window = {
      isSecureContext: true,
      AudioContext: FakeAudioContext,
    }
    Object.defineProperty(globalThis, 'navigator', {
      value: {
        mediaDevices: {
          getUserMedia: () => streamPromise,
        },
      },
      configurable: true,
      writable: true,
    })
    globalThis.AudioWorkletNode = FakeAudioWorkletNode
    globalThis.document = {
      visibilityState: 'visible',
      addEventListener: () => {},
      removeEventListener: () => {},
    }
    return { stats, makeStream }
  }

  // Case A: getUserMedia already resolved, addModule is still pending -> cancel MUST
  // immediately stop tracks and close AudioContext without waiting for addModule.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
    })

    let current = true
    const abortCtl = new AbortController()
    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => current,
      signal: abortCtl.signal,
    })

    // Stream resolves while addModule is still pending.
    streamDef.resolve(makeStream())
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(stats.trackStops, 0, 'tracks active before cancel')
    assert.equal(stats.ctxCloses, 0, 'AudioContext open before cancel')

    // User cancels / unmounts while addModule is STILL pending!
    current = false
    abortCtl.abort()

    assert.equal(stats.trackStops, 1, 'tracks must stop immediately on cancel while addModule is pending')
    assert.equal(stats.ctxCloses, 1, 'AudioContext must close immediately on cancel while addModule is pending')

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(caught && caught.code === 'aborted', `expected aborted CaptureError, got ${caught}`)

    // Even when addModule eventually resolves later, no AudioWorkletNode is created.
    modDef.resolve()
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(stats.sourcesCreated, 0, 'must not wire MediaStreamSource after cancel')
    assert.equal(stats.workletsCreated, 0, 'must not create AudioWorkletNode after cancel')
  }

  // Case B: cancel happens BEFORE getUserMedia resolves -> AudioContext closes immediately
  // and late-resolving stream tracks are stopped immediately upon arrival.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
    })

    let current = true
    const abortCtl = new AbortController()
    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => current,
      signal: abortCtl.signal,
    })

    current = false
    abortCtl.abort()
    assert.equal(stats.ctxCloses, 1, 'AudioContext closes immediately on cancel before getUserMedia resolves')

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(caught && caught.code === 'aborted', `expected aborted CaptureError, got ${caught}`)

    // Late stream resolution must still stop its tracks immediately.
    streamDef.resolve(makeStream())
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(stats.trackStops, 1, 'late-resolving stream tracks must be stopped immediately')
  }

  // Case C: without AbortSignal, cancelling via isCurrent() during addModule still cleans up
  // once addModule finishes.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
    })

    let current = true
    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => current,
    })

    streamDef.resolve(makeStream())
    await Promise.resolve()
    current = false
    modDef.resolve()

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(caught && caught.code === 'aborted', `expected aborted CaptureError, got ${caught}`)
    assert.ok(stats.trackStops >= 1, 'tracks stopped when addModule completes after cancel')
    assert.ok(stats.ctxCloses >= 1, 'AudioContext closed when addModule completes after cancel')
    assert.equal(stats.workletsCreated, 0, 'must not create AudioWorkletNode after cancel')
  }

  // Case D: AudioWorkletNode constructor throws after getUserMedia and addModule succeed ->
  // must stop all tracks, close AudioContext, disconnect source, and propagate CaptureError.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
      trackCount: 2,
      workletCtorImpl: () => {
        throw new Error('worklet registration missing')
      },
    })

    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => true,
    })

    streamDef.resolve(makeStream())
    modDef.resolve()

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(caught instanceof capture.CaptureError, `expected CaptureError on AudioWorkletNode ctor throw, got ${caught}`)
    assert.equal(caught.code, 'speech_capture_failed')
    assert.equal(stats.trackStops, 2, 'all tracks must stop when AudioWorkletNode constructor throws')
    assert.equal(stats.ctxCloses, 1, 'AudioContext must close when AudioWorkletNode constructor throws')
    assert.equal(stats.sourcesDisconnected, 1, 'MediaStreamSource must disconnect when AudioWorkletNode constructor throws')
  }

  // Case E: connecting audio graph nodes throws -> must disconnect created nodes,
  // stop all tracks, close AudioContext, and propagate CaptureError.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
      trackCount: 2,
      workletConnectImpl: () => {
        throw new Error('connect failed')
      },
    })

    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => true,
    })

    streamDef.resolve(makeStream())
    modDef.resolve()

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(caught instanceof capture.CaptureError, `expected CaptureError on connect throw, got ${caught}`)
    assert.equal(caught.code, 'speech_capture_failed')
    assert.equal(stats.trackStops, 2, 'all tracks must stop when node connect throws')
    assert.equal(stats.ctxCloses, 1, 'AudioContext must close when node connect throws')
    assert.equal(stats.sourcesDisconnected, 1, 'source must disconnect when connect throws')
    assert.equal(stats.workletsDisconnected, 1, 'worklet must disconnect when connect throws')
  }

  // Case F1: ctx.resume() rejects after getUserMedia and addModule succeed ->
  // must stop all tracks, close AudioContext, and propagate CaptureError.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    let resumeCalls = 0
    const { stats, makeStream } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
      initialState: 'suspended',
      trackCount: 2,
      resumeImpl: () => {
        resumeCalls++
        return Promise.reject(new Error('audio context resume blocked'))
      },
    })

    const p = capture.startCapture({
      maxSamples: 16000 * 10,
      isCurrent: () => true,
    })

    streamDef.resolve(makeStream())
    modDef.resolve()

    let caught = null
    try {
      await p
    } catch (err) {
      caught = err
    }
    assert.ok(resumeCalls >= 2, 'resume should be attempted in startCapture and finishStart')
    assert.ok(caught instanceof capture.CaptureError, `expected CaptureError on resume reject, got ${caught}`)
    assert.equal(caught.code, 'speech_capture_failed')
    assert.equal(stats.trackStops, 2, 'all tracks must stop when resume rejects')
    assert.equal(stats.ctxCloses, 1, 'AudioContext must close when resume rejects')
    assert.equal(stats.workletsCreated, 0, 'must not create AudioWorkletNode when resume rejects')
  }

  // Case F2: ctx.resume() throws synchronously during startCapture ->
  // must close AudioContext and propagate CaptureError.
  {
    const streamDef = createDeferred()
    const modDef = createDeferred()
    const { stats } = installCaptureMocks({
      streamPromise: streamDef.promise,
      addModulePromise: modDef.promise,
      initialState: 'suspended',
      resumeImpl: () => {
        throw new Error('sync resume failure')
      },
    })

    let caught = null
    try {
      await capture.startCapture({
        maxSamples: 16000 * 10,
        isCurrent: () => true,
      })
    } catch (err) {
      caught = err
    }
    assert.ok(caught instanceof capture.CaptureError, `expected CaptureError on sync resume throw, got ${caught}`)
    assert.equal(caught.code, 'speech_capture_failed')
    assert.equal(stats.ctxCloses, 1, 'AudioContext must close when resume throws synchronously')
  }

  // Verify useDictation passes an AbortSignal to startCapture and aborts it on cancel & unmount.
  const useDictationSrc = readFileSync(fileURLToPath(new URL('../src/speech/useDictation.ts', import.meta.url)), 'utf8')
  assert.ok(useDictationSrc.includes('startAbortRef'), 'useDictation must track pending startCapture AbortController')
  assert.ok(useDictationSrc.includes('signal:'), 'useDictation must pass abort signal to startCapture')
}

// 11. Speech config cache refresh, subscription, visibilitychange & wiring ----
{
  const reactStubMod = `data:text/javascript;base64,${Buffer.from(
    `let curState
let stateHistory = []
let cleanups = []
export function __resetHook(){
  for (const fn of cleanups) fn()
  cleanups = []
  curState = undefined
  stateHistory = []
}
export function __getState(){ return curState }
export function __getHistory(){ return stateHistory }
export function useState(init){
  curState = typeof init === "function" ? init() : init
  stateHistory = [curState]
  return [curState, (next) => {
    curState = typeof next === "function" ? next(curState) : next
    stateHistory.push(curState)
  }]
}
export function useEffect(fn){
  const cleanup = fn()
  if (typeof cleanup === "function") cleanups.push(cleanup)
}
`,
  ).toString('base64')}`
  const apiStubMod = `data:text/javascript;base64,${Buffer.from(
    `export class ApiError extends Error { constructor(status, code, message, extra){ super(message || code); this.status = status; this.code = code; this.extra = extra } }
let gen = 1
const authListeners = new Set()
export function authGen(){ return gen }
export function unauthorized(){}
export function mfaRequired(){}
export function onAuthChange(fn){ authListeners.add(fn); return () => authListeners.delete(fn) }
export function __bumpAuth(){ gen++; for (const fn of authListeners) fn() }`,
  ).toString('base64')}`
  const i18nStubMod = `data:text/javascript;base64,${Buffer.from('export function t(k){ return k }').toString('base64')}`

  const speechApiURL = transpile('../src/speech/api.ts', {
    'from [\'\"]react[\'\"]': `from ${JSON.stringify(reactStubMod)}`,
    'from [\'\"]\\.\\./api[\'\"]': `from ${JSON.stringify(apiStubMod)}`,
    'from [\'\"]\\.\\./i18n[\'\"]': `from ${JSON.stringify(i18nStubMod)}`,
  })

  const docListeners = new Map()
  const winListeners = new Map()
  const storageWrites = []
  globalThis.document = {
    visibilityState: 'visible',
    addEventListener: (ev, fn) => {
      if (!docListeners.has(ev)) docListeners.set(ev, new Set())
      docListeners.get(ev).add(fn)
    },
    removeEventListener: (ev, fn) => {
      docListeners.get(ev)?.delete(fn)
    },
  }
  globalThis.window = {
    isSecureContext: true,
    addEventListener: (ev, fn) => {
      if (!winListeners.has(ev)) winListeners.set(ev, new Set())
      winListeners.get(ev).add(fn)
    },
    removeEventListener: (ev, fn) => {
      winListeners.get(ev)?.delete(fn)
    },
  }
  globalThis.localStorage = {
    getItem: () => null,
    setItem: (k, v) => storageWrites.push([k, v]),
    removeItem: () => {},
  }

  let fetchCount = 0
  let fetchHandler = async () => ({
    ok: true,
    status: 200,
    text: async () =>
      JSON.stringify({
        available: false,
        source: 'none',
        provider_id: '',
        provider_label: '',
        model: '',
        max_seconds: 120,
        daily_quota_seconds: 0,
        used_today_seconds: 0,
        language: 'auto',
      }),
  })
  globalThis.fetch = async (url, init) => {
    fetchCount++
    return fetchHandler(url, init)
  }

  const speechApi = await import(speechApiURL)
  const reactStub = await import(reactStubMod)
  assert.equal(typeof speechApi.refreshSpeechConfig, 'function', 'api.ts must export refreshSpeechConfig')
  assert.equal(typeof speechApi.subscribeSpeechConfig, 'function', 'api.ts must export subscribeSpeechConfig')

  // Initial load caches unavailable config.
  const c0 = await speechApi.loadSpeechConfig()
  assert.equal(c0.available, false)
  assert.equal(fetchCount, 1)
  const c0Cached = await speechApi.loadSpeechConfig()
  assert.equal(c0Cached.available, false)
  assert.equal(fetchCount, 1, 'cached load should not refetch')

  // Subscribe (simulating MicButton / useDictation).
  const received = []
  const unsub = speechApi.subscribeSpeechConfig((cfg) => received.push(cfg))

  // Server now has personal speech configured (available=true, language=zh).
  fetchHandler = async () => ({
    ok: true,
    status: 200,
    text: async () =>
      JSON.stringify({
        available: true,
        source: 'user',
        provider_id: 'openai',
        provider_label: 'OpenAI',
        model: 'gpt-transcribe',
        max_seconds: 120,
        daily_quota_seconds: 0,
        used_today_seconds: 0,
        language: 'zh',
      }),
  })

  // Saving settings triggers refreshSpeechConfig({ broadcast: true }).
  const c1 = await speechApi.refreshSpeechConfig({ broadcast: true })
  assert.equal(fetchCount, 2, 'refreshSpeechConfig must refetch from server')
  assert.equal(c1.available, true)
  assert.equal(c1.source, 'user')
  assert.equal(c1.language, 'zh')
  assert.ok(received.length >= 1, 'subscriber must be notified immediately after refresh')
  assert.equal(received[received.length - 1].available, true)
  assert.equal(received[received.length - 1].language, 'zh')
  assert.ok(storageWrites.length >= 1, 'broadcast should notify other tabs via localStorage')

  // Subsequent loadSpeechConfig returns fresh cached config.
  const c1Again = await speechApi.loadSpeechConfig()
  assert.equal(c1Again.language, 'zh')
  assert.equal(fetchCount, 2)

  // Server switches to org connection; page becoming visible triggers re-fetch!
  fetchHandler = async () => ({
    ok: true,
    status: 200,
    text: async () =>
      JSON.stringify({
        available: true,
        source: 'org',
        provider_id: 'bailian',
        provider_label: '阿里云百炼',
        model: 'qwen3-asr-flash',
        max_seconds: 120,
        daily_quota_seconds: 3600,
        used_today_seconds: 0,
        language: 'en',
      }),
  })

  // Hidden should NOT refetch.
  globalThis.document.visibilityState = 'hidden'
  for (const fn of docListeners.get('visibilitychange') ?? []) fn()
  await Promise.resolve()
  assert.equal(fetchCount, 2, 'visibilitychange(hidden) must not refetch')

  // Visible MUST refetch and notify subscribers!
  globalThis.document.visibilityState = 'visible'
  for (const fn of docListeners.get('visibilitychange') ?? []) fn()
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(fetchCount, 3, 'visibilitychange(visible) must refetch config')
  assert.equal(received[received.length - 1].source, 'org')
  assert.equal(received[received.length - 1].language, 'en')

  // Stale in-flight response MUST NOT overwrite a newer refreshSpeechConfig response.
  let resolveSlow
  const slowPromise = new Promise((r) => {
    resolveSlow = r
  })
  let callNum = 0
  fetchHandler = async () => {
    callNum++
    if (callNum === 1) {
      await slowPromise
      return {
        ok: true,
        status: 200,
        text: async () =>
          JSON.stringify({ available: false, source: 'none', language: 'auto', max_seconds: 120 }),
      }
    }
    return {
      ok: true,
      status: 200,
      text: async () =>
        JSON.stringify({ available: true, source: 'user', language: 'zh', max_seconds: 120 }),
    }
  }
  const slowReq = speechApi.loadSpeechConfig(true)
  const fastReq = speechApi.refreshSpeechConfig()
  const fastRes = await fastReq
  assert.equal(fastRes.available, true)
  assert.equal(fastRes.language, 'zh')
  resolveSlow()
  const slowRes = await slowReq
  assert.equal(slowRes.available, true, 'stale loadSpeechConfig promise must not resolve with stale config')
  assert.equal(slowRes.language, 'zh')
  const afterRace = await speechApi.loadSpeechConfig()
  assert.equal(afterRace.available, true, 'stale response must not clobber newer refresh')
  assert.equal(afterRace.language, 'zh')

  // Out-of-order responses with mounted useSpeechConfig:
  // Request 1 started by useSpeechConfig mount returns AFTER Request 2 (refreshSpeechConfig).
  // Component state MUST stay on the new config and never revert to the stale config.
  const prevFetchHandler = fetchHandler
  {
    speechApi.resetSpeechConfigCache()
    reactStub.__resetHook()
    let resolveFirst
    const firstGate = new Promise((r) => {
      resolveFirst = r
    })
    let reqIdx = 0
    fetchHandler = async () => {
      reqIdx++
      if (reqIdx === 1) {
        await firstGate
        return {
          ok: true,
          status: 200,
          text: async () =>
            JSON.stringify({ available: false, source: 'none', language: 'auto', max_seconds: 120 }),
        }
      }
      return {
        ok: true,
        status: 200,
        text: async () =>
          JSON.stringify({
            available: true,
            source: 'org',
            provider_id: 'bailian',
            provider_label: '阿里云百炼',
            model: 'qwen3-asr-flash',
            language: 'zh',
            max_seconds: 120,
          }),
      }
    }

    // Mount hook -> triggers Request 1 (slow, old config).
    speechApi.useSpeechConfig(true)
    assert.equal(reqIdx, 1, 'useSpeechConfig mount must issue initial fetch')

    // Newer refresh completes first -> shared cache & component state update to new config.
    const newer = await speechApi.refreshSpeechConfig()
    assert.equal(newer.available, true)
    assert.equal(newer.source, 'org')
    assert.equal(newer.language, 'zh')
    assert.equal(reactStub.__getState().available, true, 'hook state should reflect newer refresh')
    assert.equal(reactStub.__getState().language, 'zh')

    // Now the earlier Request 1 resolves late with old config -> MUST NOT overwrite hook state!
    resolveFirst()
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(reactStub.__getState().available, true, 'late stale response must not overwrite hook state')
    assert.equal(reactStub.__getState().source, 'org')
    assert.equal(reactStub.__getState().language, 'zh')
    reactStub.__resetHook()
  }

  // Stale Request 1 finishing BEFORE Request 2 completes must not write old config into hook state either.
  {
    speechApi.resetSpeechConfigCache()
    reactStub.__resetHook()
    let resolveFirst, resolveSecond
    const firstGate = new Promise((r) => {
      resolveFirst = r
    })
    const secondGate = new Promise((r) => {
      resolveSecond = r
    })
    let reqIdx = 0
    fetchHandler = async () => {
      reqIdx++
      if (reqIdx === 1) {
        await firstGate
        return {
          ok: true,
          status: 200,
          text: async () =>
            JSON.stringify({ available: true, source: 'user', language: 'en', max_seconds: 120 }),
        }
      }
      await secondGate
      return {
        ok: true,
        status: 200,
        text: async () =>
          JSON.stringify({ available: true, source: 'org', language: 'zh', max_seconds: 120 }),
      }
    }

    speechApi.useSpeechConfig(true)
    const refreshP = speechApi.refreshSpeechConfig()
    assert.equal(reqIdx, 2)

    resolveFirst()
    await new Promise((r) => setTimeout(r, 10))
    assert.notEqual(reactStub.__getState().language, 'en', 'superseded request must not set stale state while newer request is in flight')

    resolveSecond()
    await refreshP
    assert.equal(reactStub.__getState().source, 'org')
    assert.equal(reactStub.__getState().language, 'zh')
    reactStub.__resetHook()
  }
  fetchHandler = prevFetchHandler

  // Unsubscribing detaches visibilitychange listener, while storage event invalidates cache for next mount.
  unsub()
  const countBeforeHiddenVis = fetchCount
  for (const fn of docListeners.get('visibilitychange') ?? []) fn()
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(fetchCount, countBeforeHiddenVis, 'no refetch after all subscribers unmount')

  for (const fn of winListeners.get('storage') ?? []) fn({ key: 'corral.speech_config_ver' })
  await speechApi.loadSpeechConfig()
  assert.equal(fetchCount, countBeforeHiddenVis + 1, 'storage event invalidates cache for next load')

  // Source wiring checks: Settings.tsx and AdminSystemSettings.tsx refresh speech config on save/clear/reset.
  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/AdminSystemSettings.tsx', import.meta.url)), 'utf8')
  assert.ok(settingsSrc.includes('refreshSpeechConfig'), 'Settings.tsx must call refreshSpeechConfig on speech saves')
  assert.ok(adminSrc.includes('refreshSpeechConfig'), 'AdminSystemSettings.tsx must call refreshSpeechConfig on speech saves/resets')
}

console.log('speech: all tests passed')
