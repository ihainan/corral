// AudioWorkletProcessor served as a same-origin build asset (CSP: script-src 'self').
// Downmixes input channels to mono, linearly resamples from AudioContext sampleRate
// to 16 kHz, converts to PCM16, and posts chunks + RMS level every ~50 ms.

const TARGET_RATE = 16000
const CHUNK_SAMPLES = 800 // 50 ms at 16 kHz

class CorralPcmProcessor extends AudioWorkletProcessor {
  constructor() {
    super()
    this._ratio = sampleRate / TARGET_RATE
    this._pos = 0
    this._prev = 0
    this._hasPrev = false
    this._buf = new Int16Array(CHUNK_SAMPLES)
    this._bufLen = 0
    this._energySum = 0
    this._energyCount = 0
    this._stopped = false

    this.port.onmessage = (e) => {
      const msg = e.data
      if (!msg || typeof msg !== 'object') return
      if (msg.type === 'flush') {
        this._stopped = true
        this._emit('flushed')
      } else if (msg.type === 'stop') {
        this._stopped = true
        this._bufLen = 0
        this._energySum = 0
        this._energyCount = 0
      }
    }
  }

  _emit(type) {
    const pcm = this._bufLen > 0 ? this._buf.slice(0, this._bufLen) : new Int16Array(0)
    const rms = this._energyCount > 0 ? Math.sqrt(this._energySum / this._energyCount) : 0
    this._bufLen = 0
    this._energySum = 0
    this._energyCount = 0
    this.port.postMessage({ type, pcm, rms }, [pcm.buffer])
  }

  process(inputs) {
    if (this._stopped) return false
    const input = inputs[0]
    if (!input || input.length === 0 || !input[0] || input[0].length === 0) {
      return true
    }

    const chCount = input.length
    const frameCount = input[0].length
    const mono = chCount === 1 ? input[0] : new Float32Array(frameCount)
    if (chCount > 1) {
      const inv = 1 / chCount
      for (let i = 0; i < frameCount; i++) {
        let sum = 0
        for (let c = 0; c < chCount; c++) {
          sum += input[c][i] || 0
        }
        mono[i] = sum * inv
      }
    }

    const ratio = this._ratio
    if (ratio === 1) {
      for (let i = 0; i < frameCount; i++) {
        this._pushSample(mono[i])
      }
    } else {
      let pos = this._pos
      while (pos < frameCount) {
        const idx = Math.floor(pos)
        const frac = pos - idx
        let s0
        let s1
        if (idx < 0) {
          s0 = this._hasPrev ? this._prev : mono[0]
          s1 = mono[0]
        } else {
          s0 = mono[idx]
          s1 = idx + 1 < frameCount ? mono[idx + 1] : s0
        }
        this._pushSample(s0 + (s1 - s0) * frac)
        pos += ratio
      }
      this._pos = pos - frameCount
    }

    this._prev = mono[frameCount - 1]
    this._hasPrev = true
    return true
  }

  _pushSample(raw) {
    const s = Number.isFinite(raw) ? (raw < -1 ? -1 : raw > 1 ? 1 : raw) : 0
    this._energySum += s * s
    this._energyCount++
    this._buf[this._bufLen++] = s < 0 ? Math.round(s * 0x8000) : Math.round(s * 0x7fff)
    if (this._bufLen >= CHUNK_SAMPLES) {
      this._emit('chunk')
    }
  }
}

registerProcessor('corral-pcm-capture', CorralPcmProcessor)
