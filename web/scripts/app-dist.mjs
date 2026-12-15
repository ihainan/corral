// Shared by the browser test scripts: the built app for the sources as they are now.
// web/dist is never read. It is missing on a clean checkout and silently old after a
// merge, and either one made suites fail, skip or check the wrong code. The build is
// stored under a fingerprint of its inputs, so one test run builds it once.
import react from '@vitejs/plugin-react'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, utimesSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { build as viteBuild } from 'vite'

const self = fileURLToPath(import.meta.url)
const webDir = join(dirname(self), '..')
const cacheBase = join(webDir, 'node_modules', '.cache', 'app-dist')
const KEEP_MS = 2 * 60 * 60 * 1000

function filesUnder(path) {
  if (!statSync(path).isDirectory()) return [path]
  return readdirSync(path)
    .sort()
    .flatMap((n) => filesUnder(join(path, n)))
}

function fingerprint() {
  const h = createHash('sha256')
  for (const input of ['index.html', 'package.json', 'pnpm-lock.yaml', 'public', 'src']) {
    for (const f of filesUnder(join(webDir, input))) {
      const body = readFileSync(f)
      h.update(`${f.slice(webDir.length)}\0${body.length}\0`).update(body)
    }
  }
  return h.update(readFileSync(self)).digest('hex').slice(0, 16)
}

// vite.config.ts reads and writes paths relative to the working directory (dist/),
// so the tests build with the same plugins but without that file.
function speechWorklet() {
  const VIRTUAL = 'virtual:speech-worklet-url'
  const RESOLVED = '\0' + VIRTUAL
  let fileName = ''
  return {
    name: 'speech-worklet-asset-test',
    buildStart() {
      const source = readFileSync(join(webDir, 'src/speech/pcm-worklet.js'), 'utf8')
      fileName = `assets/pcm-worklet-${createHash('sha256').update(source).digest('hex').slice(0, 8)}.js`
      this.emitFile({ type: 'asset', fileName, source })
    },
    resolveId(id) {
      if (id === VIRTUAL) return RESOLVED
    },
    load(id) {
      if (id === RESOLVED) return `export default ${JSON.stringify(`/${fileName}`)}\n`
    },
  }
}

// Builds nobody has used for a while, and leftovers of interrupted ones.
function prune(keep) {
  for (const name of readdirSync(cacheBase)) {
    const dir = join(cacheBase, name)
    try {
      if (dir !== keep && Date.now() - statSync(dir).mtimeMs > KEEP_MS) rmSync(dir, { recursive: true, force: true })
    } catch {
      // Another test process is removing it.
    }
  }
}

/** Directory with the built app. It is shared: serve from it, never write to or delete it. */
export async function appDist() {
  mkdirSync(cacheBase, { recursive: true })
  const dir = join(cacheBase, fingerprint())
  if (!existsSync(join(dir, 'index.html'))) {
    const tmp = mkdtempSync(join(cacheBase, 'tmp-'))
    try {
      await viteBuild({
        root: webDir,
        configFile: false,
        logLevel: 'silent',
        plugins: [react(), speechWorklet()],
        build: { outDir: tmp, emptyOutDir: true, target: 'es2022', minify: false, reportCompressedSize: false, chunkSizeWarningLimit: 900 },
      })
      renameSync(tmp, dir)
    } catch (err) {
      rmSync(tmp, { recursive: true, force: true })
      // A suite started at the same time may have finished the same build first.
      if (!existsSync(join(dir, 'index.html'))) throw err
    }
  }
  utimesSync(dir, new Date(), new Date())
  prune(dir)
  return dir
}
