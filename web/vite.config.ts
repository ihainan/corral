import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import ts from 'typescript-api'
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

// Keep web/src/i18n.ts intact on disk (for tsc exhaustiveness checks and 112+
// Node test scripts), while splitting the bulk English dictionary (~370 KiB)
// into a separate async chunk (`assets/i18n-en-*.js`) at build time. Essential
// boot/auth/nav/error English strings remain inline so English cold boots and
// offline error screens render in English on the very first frame.
const I18N_EN_VIRTUAL = 'virtual:corral-i18n-en'
const I18N_EN_RESOLVED = '\0i18n-en.js'
const I18N_EN_SYNC_PREFIXES = [
  'app.',
  'boot.',
  'common.',
  'error.',
  'reason.',
  'login.',
  'setup.',
  'invite.',
  'newpw.',
  'sso.',
  'totp.',
  'nav.',
  'toast.',
]
// Exact cross-prefix keys used on auth / 2FA / LoadFailed confirm screens so
// cold English boots and offline reload prompts never fall back to Chinese.
const I18N_EN_SYNC_KEYS = new Set([
  'settings.newPassword',
  'file.saved',
  'settings.unsavedTitle',
  'settings.unsavedBody',
])
const I18N_LOADER_MARKER_RE = /let enFullLoaded = true\r?\nlet enLoader: LocaleTableLoader \| null = null/
const I18N_LOADER_BUILD =
  `let enFullLoaded = false\n` +
  `let enLoader: LocaleTableLoader | null = () => import(${JSON.stringify(I18N_EN_VIRTUAL)}) as Promise<{ default: Partial<Record<Key, string>> }>`

function splitI18nEn(): Plugin {
  let isBuild = false
  let enAsyncJson = '{}'
  return {
    name: 'split-i18n-en',
    enforce: 'pre',
    configResolved(cfg) {
      isBuild = cfg.command === 'build'
    },
    resolveId(id) {
      if (id === I18N_EN_VIRTUAL) return I18N_EN_RESOLVED
    },
    load(id) {
      if (id !== I18N_EN_RESOLVED) return
      return `export default ${enAsyncJson}\n`
    },
    transform(code, id) {
      if (!isBuild) return
      const cleanId = id.split('?')[0].replace(/\\/g, '/')
      if (!cleanId.endsWith('/src/i18n.ts')) return

      const sf = ts.createSourceFile(cleanId, code, ts.ScriptTarget.ES2022, true)
      let enStmt: ts.VariableStatement | null = null
      let enObj: ts.ObjectLiteralExpression | null = null
      for (const st of sf.statements) {
        if (!ts.isVariableStatement(st)) continue
        for (const d of st.declarationList.declarations) {
          if (ts.isIdentifier(d.name) && d.name.text === 'en' && d.initializer && ts.isObjectLiteralExpression(d.initializer)) {
            enStmt = st
            enObj = d.initializer
            break
          }
        }
        if (enObj) break
      }
      if (!enStmt || !enObj) {
        this.error('split-i18n-en: failed to locate `const en = { ... }` in src/i18n.ts')
      }

      const enSync: Record<string, string> = {}
      const enAsync: Record<string, string> = {}
      for (const prop of enObj.properties) {
        if (
          !ts.isPropertyAssignment(prop) ||
          (!ts.isStringLiteral(prop.name) && !ts.isNoSubstitutionTemplateLiteral(prop.name) && !ts.isIdentifier(prop.name)) ||
          (!ts.isStringLiteral(prop.initializer) && !ts.isNoSubstitutionTemplateLiteral(prop.initializer))
        ) {
          this.error('split-i18n-en: unexpected non-literal property in `en` table')
        }
        const k = prop.name.text
        const v = prop.initializer.text
        if (I18N_EN_SYNC_KEYS.has(k) || I18N_EN_SYNC_PREFIXES.some((p) => k.startsWith(p))) enSync[k] = v
        else enAsync[k] = v
      }
      enAsyncJson = JSON.stringify(enAsync)

      const start = enStmt.getStart(sf)
      const end = enStmt.getEnd()
      const replaced = code.slice(0, start) + `const en: Partial<Record<Key, string>> = ${JSON.stringify(enSync)}` + code.slice(end)
      if (!I18N_LOADER_MARKER_RE.test(replaced)) {
        this.error('split-i18n-en: failed to locate async loader hook marker in src/i18n.ts')
      }
      return {
        code: replaced.replace(I18N_LOADER_MARKER_RE, I18N_LOADER_BUILD),
        map: null,
      }
    },
  }
}

// The Go binary embeds web/dist; keep the placeholder so `go build` works on a clean checkout.
function keepPlaceholder(): Plugin {
  let outDir = 'dist'
  return {
    name: 'keep-gitkeep',
    configResolved(cfg) {
      outDir = cfg.build.outDir
    },
    closeBundle() {
      writeFileSync(join(outDir, '.gitkeep'), '')
    },
  }
}

// Each text file of the build stored compressed beside it too (.br, .gz),
// which the gateway sends to a browser that takes it (internal/web/static.go):
// compressed once here, not on every request. Only where it is smaller.
const COMPRESSED = /\.(js|css|html|svg|json|webmanifest|txt)$/
function precompress(): Plugin {
  let outDir = 'dist'
  return {
    name: 'precompress',
    configResolved(cfg) {
      outDir = cfg.build.outDir
    },
    closeBundle() {
      const walk = (dir: string): string[] => readdirSync(dir).flatMap((n) => (statSync(join(dir, n)).isDirectory() ? walk(join(dir, n)) : [join(dir, n)]))
      for (const f of walk(outDir)) {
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
}

export default defineConfig({
  plugins: [splitI18nEn(), react(), speechWorkletAsset(), keepPlaceholder(), precompress()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2022',
    chunkSizeWarningLimit: 900,
    rolldownOptions: {
      output: {
        chunkFileNames(chunkInfo) {
          if (chunkInfo.facadeModuleId === I18N_EN_RESOLVED) return 'assets/i18n-en-[hash].js'
          return 'assets/[name]-[hash].js'
        },
      },
    },
  },
})
