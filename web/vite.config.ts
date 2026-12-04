import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import { createHash } from 'node:crypto'
import { readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { brotliCompressSync, constants, gzipSync } from 'node:zlib'

// Emit the AudioWorklet script as a same-origin hashed file under /assets/
// (never inlined as data: or blob:, compatible with CSP script-src 'self'
// and cached automatically by public/sw.js).
const WORKLET_VIRTUAL = 'virtual:speech-worklet-url'
const WORKLET_RESOLVED = '\0' + WORKLET_VIRTUAL
const WORKLET_SRC = 'src/speech/pcm-worklet.js'
function speechWorkletAsset(): Plugin {
  let isBuild = false
  let assetFileName = ''
  return {
    name: 'speech-worklet-asset',
    configResolved(cfg) {
      isBuild = cfg.command === 'build'
    },
    buildStart() {
      if (!isBuild) return
      const source = readFileSync(WORKLET_SRC, 'utf8')
      const hash = createHash('sha256').update(source).digest('hex').slice(0, 8)
      assetFileName = `assets/pcm-worklet-${hash}.js`
      this.emitFile({ type: 'asset', fileName: assetFileName, source })
    },
    resolveId(id) {
      if (id === WORKLET_VIRTUAL) return WORKLET_RESOLVED
    },
    load(id) {
      if (id !== WORKLET_RESOLVED) return
      const url = isBuild ? `/${assetFileName}` : `/${WORKLET_SRC}`
      return `export default ${JSON.stringify(url)}\n`
    },
  }
}

// The Go binary embeds web/dist; keep the placeholder so `go build` works on a clean checkout.
const keepPlaceholder = {
  name: 'keep-gitkeep',
  closeBundle() {
    writeFileSync('dist/.gitkeep', '')
  },
}

// Each text file of the build stored compressed beside it too (.br, .gz),
// which the gateway sends to a browser that takes it (internal/web/static.go):
// compressed once here, not on every request. Only where it is smaller.
const COMPRESSED = /\.(js|css|html|svg|json|webmanifest|txt)$/
const precompress = {
  name: 'precompress',
  closeBundle() {
    const walk = (dir: string): string[] => readdirSync(dir).flatMap((n) => (statSync(join(dir, n)).isDirectory() ? walk(join(dir, n)) : [join(dir, n)]))
    for (const f of walk('dist')) {
      if (!COMPRESSED.test(f)) continue
      const raw = readFileSync(f)
      if (raw.length < 1024) continue
      const br = brotliCompressSync(raw, { params: { [constants.BROTLI_PARAM_QUALITY]: 11, [constants.BROTLI_PARAM_SIZE_HINT]: raw.length } })
      const gz = gzipSync(raw, { level: 9 })
      if (br.length < raw.length) writeFileSync(f + '.br', br)
      if (gz.length < raw.length) writeFileSync(f + '.gz', gz)
    }
  },
}

export default defineConfig({
  plugins: [react(), speechWorkletAsset(), keepPlaceholder, precompress],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2022',
    chunkSizeWarningLimit: 900,
  },
})
