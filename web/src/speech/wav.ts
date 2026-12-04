// Pure audio DSP and WAV encoding helpers for browser voice dictation.
// Output format matches .brief/contract.md: 16 kHz, mono, signed 16-bit PCM WAV.

export const TARGET_SAMPLE_RATE = 16000
export const MIN_DURATION_MS = 500
export const SILENCE_RMS_THRESHOLD = 0.002
export const WAV_HEADER_BYTES = 44

/** Mix one or more planar Float32 channels into a single mono Float32Array. */
export function mixToMono(channels: readonly Float32Array[]): Float32Array {
  if (channels.length === 0) return new Float32Array(0)
  const len = channels[0].length
  if (channels.length === 1) return channels[0]
  const out = new Float32Array(len)
  const inv = 1 / channels.length
  for (let i = 0; i < len; i++) {
    let sum = 0
    for (let c = 0; c < channels.length; c++) {
      sum += channels[c][i] ?? 0
    }
    out[i] = sum * inv
  }
  return out
}

/**
 * Stateful linear resampler that preserves fractional phase across consecutive
 * audio render quanta (e.g., 128-frame AudioWorklet chunks from 44.1 / 48 kHz
 * down to 16 kHz) without clicks or drift.
 */
export class LinearResampler {
  readonly fromRate: number
  readonly toRate: number
  private readonly ratio: number
  private pos = 0
  private prevSample = 0
  private hasPrev = false

  constructor(fromRate: number, toRate = TARGET_SAMPLE_RATE) {
    if (!Number.isFinite(fromRate) || fromRate <= 0) throw new RangeError('fromRate must be > 0')
    if (!Number.isFinite(toRate) || toRate <= 0) throw new RangeError('toRate must be > 0')
    this.fromRate = fromRate
    this.toRate = toRate
    this.ratio = fromRate / toRate
  }

  process(input: Float32Array): Float32Array {
    if (input.length === 0) return new Float32Array(0)
    if (this.fromRate === this.toRate) {
      this.prevSample = input[input.length - 1]
      this.hasPrev = true
      return input.slice()
    }
    const len = input.length
    const maxOut = Math.ceil((len - this.pos) / this.ratio) + 1
    const out = new Float32Array(Math.max(0, maxOut))
    let outIdx = 0
    let pos = this.pos
    const ratio = this.ratio

    while (pos < len) {
      const idx = Math.floor(pos)
      const frac = pos - idx
      let s0: number
      let s1: number
      if (idx < 0) {
        s0 = this.hasPrev ? this.prevSample : input[0]
        s1 = input[0]
      } else {
        s0 = input[idx]
        s1 = idx + 1 < len ? input[idx + 1] : s0
      }
      out[outIdx++] = s0 + (s1 - s0) * frac
      pos += ratio
    }

    this.pos = pos - len
    this.prevSample = input[len - 1]
    this.hasPrev = true
    return outIdx === out.length ? out : out.subarray(0, outIdx)
  }

  reset() {
    this.pos = 0
    this.prevSample = 0
    this.hasPrev = false
  }
}

/** One-shot linear resample of a mono Float32 buffer to `toRate` (default 16 kHz). */
export function resampleLinear(input: Float32Array, fromRate: number, toRate = TARGET_SAMPLE_RATE): Float32Array {
  return new LinearResampler(fromRate, toRate).process(input)
}

/** Convert normalized Float32 [-1, 1] samples into signed 16-bit little-endian PCM. */
export function floatToPcm16(samples: Float32Array): Int16Array {
  const out = new Int16Array(samples.length)
  for (let i = 0; i < samples.length; i++) {
    const raw = samples[i]
    const clamped = Number.isFinite(raw) ? (raw < -1 ? -1 : raw > 1 ? 1 : raw) : 0
    out[i] = clamped < 0 ? Math.round(clamped * 0x8000) : Math.round(clamped * 0x7fff)
  }
  return out
}

/** Compute normalized RMS amplitude in [0, 1] for Float32 or Int16 audio. */
export function computeRms(samples: Float32Array | Int16Array): number {
  if (samples.length === 0) return 0
  let sum = 0
  if (samples instanceof Int16Array) {
    for (let i = 0; i < samples.length; i++) {
      const n = samples[i] / 0x8000
      sum += n * n
    }
  } else {
    for (let i = 0; i < samples.length; i++) {
      const n = samples[i]
      sum += n * n
    }
  }
  return Math.sqrt(sum / samples.length)
}

/** Concatenate Int16 chunks into a single contiguous array, optionally capped at `maxSamples`. */
export function concatInt16(chunks: readonly Int16Array[], maxSamples?: number): Int16Array {
  let total = 0
  for (const c of chunks) total += c.length
  const limit = maxSamples !== undefined && maxSamples >= 0 ? Math.min(total, maxSamples) : total
  const out = new Int16Array(limit)
  let offset = 0
  for (const c of chunks) {
    if (offset >= limit) break
    const take = Math.min(c.length, limit - offset)
    out.set(take === c.length ? c : c.subarray(0, take), offset)
    offset += take
  }
  return out
}

/**
 * Encode mono signed 16-bit PCM samples into a standard 44-byte RIFF/WAVE buffer.
 * Always writes little-endian fields regardless of host endianness.
 */
export function encodeWav(pcm16: Int16Array, sampleRate = TARGET_SAMPLE_RATE): ArrayBuffer {
  const numChannels = 1
  const bitsPerSample = 16
  const bytesPerSample = bitsPerSample / 8
  const blockAlign = numChannels * bytesPerSample
  const byteRate = sampleRate * blockAlign
  const dataBytes = pcm16.length * bytesPerSample
  const buf = new ArrayBuffer(WAV_HEADER_BYTES + dataBytes)
  const view = new DataView(buf)

  // RIFF chunk descriptor
  writeAscii(view, 0, 'RIFF')
  view.setUint32(4, 36 + dataBytes, true)
  writeAscii(view, 8, 'WAVE')

  // fmt sub-chunk (PCM = 1)
  writeAscii(view, 12, 'fmt ')
  view.setUint32(16, 16, true) // sub-chunk size
  view.setUint16(20, 1, true) // audio format: PCM
  view.setUint16(22, numChannels, true)
  view.setUint32(24, sampleRate, true)
  view.setUint32(28, byteRate, true)
  view.setUint16(32, blockAlign, true)
  view.setUint16(34, bitsPerSample, true)

  // data sub-chunk
  writeAscii(view, 36, 'data')
  view.setUint32(40, dataBytes, true)

  // PCM16 samples (explicit little-endian write)
  let off = WAV_HEADER_BYTES
  for (let i = 0; i < pcm16.length; i++, off += 2) {
    view.setInt16(off, pcm16[i], true)
  }

  return buf
}

export function samplesToDurationMs(samples: number, sampleRate = TARGET_SAMPLE_RATE): number {
  if (samples <= 0 || sampleRate <= 0) return 0
  return Math.round((samples / sampleRate) * 1000)
}

function writeAscii(view: DataView, offset: number, str: string) {
  for (let i = 0; i < str.length; i++) {
    view.setUint8(offset + i, str.charCodeAt(i))
  }
}
