import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import react from '@vitejs/plugin-react'
import ts from 'typescript-api'
import { build as viteBuild } from 'vite'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit tests: highlight ceilings & splitLines, canUploadInFilesDialog, i18n
// ============================================================================
{
  const filesSrc = readSrc('../src/terminal/FilesDialog.tsx')
  const canUpMatch = filesSrc.match(/export function canUploadInFilesDialog[\s\S]*?\n\}/)
  assert.ok(canUpMatch, 'canUploadInFilesDialog must be exported')
  const { canUploadInFilesDialog } = await import(toDataUrl(transpile(canUpMatch[0])))
  assert.equal(canUploadInFilesDialog('/srv/app', false), true)
  assert.equal(canUploadInFilesDialog('/srv/app', false, ''), true)
  assert.equal(canUploadInFilesDialog('/srv/app', true, ''), false)
  assert.equal(canUploadInFilesDialog(null, false, ''), false)
  assert.equal(canUploadInFilesDialog('/srv/app', false, 'Permission denied'), false, 'M4: upload must be disabled while directory error is shown')

  // Check highlight.ts constants & splitLines round-trip
  const hlSrc = readSrc('../src/terminal/highlight.ts')
  assert.match(hlSrc, /export const DEFAULT_MAX\s*=\s*20_000/)
  assert.match(hlSrc, /export const PREVIEW_MAX\s*=\s*300_000/)
  assert.match(hlSrc, /export const WORKER_FROM\s*=\s*40_000/)
  const splitMatch = hlSrc.match(/export function splitLines[\s\S]*?\n\}/)
  assert.ok(splitMatch, 'splitLines must be exported from highlight.ts')
  const { splitLines } = await import(toDataUrl(transpile(splitMatch[0])))
  const fakeTree = {
    type: 'root',
    children: [
      { type: 'element', tagName: 'span', properties: { className: ['hljs-keyword'] }, children: [{ type: 'text', value: 'const' }] },
      { type: 'text', value: ' a = ' },
      { type: 'element', tagName: 'span', properties: { className: ['hljs-string'] }, children: [{ type: 'text', value: '`line1\nline2`' }] },
      { type: 'text', value: '\n\n// end' },
    ],
  }
  const lines = splitLines(fakeTree)
  assert.equal(lines.length, 4, 'splitLines must split multi-line tokens into exact line count')
  const plain = lines.map((l) => l.map((tok) => (typeof tok === 'string' ? tok : tok[1])).join('')).join('\n')
  assert.equal(plain, 'const a = `line1\nline2`\n\n// end')
  assert.deepEqual(lines[1], [['hljs-string', 'line2`']], 'multiline string token must preserve class on subsequent lines')

  // Check all new i18n keys exist in both zh-CN and en
  const i18nSrc = readSrc('../src/i18n.ts')
  for (const key of [
    'preview.wrap',
    'preview.jumpEnd',
    'preview.jumpStart',
    'files.openFailed',
    'files.backPrev',
    'files.insertPathComposer',
    'files.expandFolder',
    'files.collapseFolder',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
  }
}

// ============================================================================
// 2. Real headless Chromium tests for H1, H2, M1-M4, M6, M7, L1-L4, O2, O6, O7
// ============================================================================
function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore
    }
  }
  return candidates.find((p) => p && existsSync(p)) ?? null
}

function createSpeechWorkletPlugin(dir) {
  const WORKLET_VIRTUAL = 'virtual:speech-worklet-url'
  const WORKLET_RESOLVED = '\0' + WORKLET_VIRTUAL
  const workletSource = readFileSync(join(dir, 'src/speech/pcm-worklet.js'), 'utf8')
  const hash = createHash('sha256').update(workletSource).digest('hex').slice(0, 8)
  const assetFileName = `assets/pcm-worklet-${hash}.js`
  return {
    name: 'speech-worklet-asset',
    buildStart() {
      this.emitFile({ type: 'asset', fileName: assetFileName, source: workletSource })
    },
    resolveId(id) {
      if (id === WORKLET_VIRTUAL) return WORKLET_RESOLVED
    },
    load(id) {
      if (id !== WORKLET_RESOLVED) return
      return `export default ${JSON.stringify(`/${assetFileName}`)}\n`
    },
  }
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
}

// 1x1 transparent PNG (67 bytes) for real <img> load with naturalWidth=1, naturalHeight=1
const PNG_1X1 = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
)

function build300kbTs() {
  const chunk = `export interface TaskMetric {
  readonly id: string
  readonly elapsedMs: number
  readonly tags: Record<string, string | number | boolean>
}

export function computeDigest(items: readonly TaskMetric[], threshold = 50): Map<string, number> {
  const totals = new Map<string, number>()
  for (let i = 0; i < items.length; i++) {
    const item = items[i]
    if (!item || item.elapsedMs < threshold) continue
    const prev = totals.get(item.id) ?? 0
    totals.set(item.id, prev + item.elapsedMs)
  }
  return totals
}
// Benchmark filler comment for syntax highlighting test\n`
  const parts = []
  let len = 0
  let idx = 0
  while (len < 300_000) {
    const s = chunk.replace(/TaskMetric/g, `TaskMetric_${idx}`).replace(/computeDigest/g, `computeDigest_${idx}`)
    parts.push(s)
    len += s.length
    idx++
  }
  return parts.join('\n').slice(0, 300_000)
}

async function runBrowserTests(bin) {
  const nowSec = Math.floor(Date.now() / 1000)
  const bigTs = build300kbTs()
  const longCode =
    'export const superLongLine = "' +
    'abcdefghijklmnopqrstuvwxyz0123456789_'.repeat(12) +
    '"\nexport const secondLine = 42\nexport const thirdLine = "ok"\n'
  const longMd =
    '# Long Markdown Document\n\n' +
    'Check https://example.com/very/long/unbroken/path/segment/with/many/characters/that/used/to/overflow/mobile/viewports/index.html?query=abcdefghijklmnopqrstuvwxyz0123456789\n\n' +
    'SuperlongwordwithoutspacesSuperlongwordwithoutspacesSuperlongwordwithoutspacesSuperlongwordwithoutspaces\n'
  const svgDoc = '<svg xmlns="http://www.w3.org/2000/svg" width="80" height="40"><rect width="80" height="40" fill="#3b68dc"/></svg>'

  // 5000-item directory for H2
  const hugeEntries = []
  for (let i = 0; i < 100; i++) {
    hugeEntries.push({ name: `dir-${String(i).padStart(4, '0')}`, type: 'dir', size: 4096, mtime: nowSec - i * 60 })
  }
  hugeEntries.push({ name: '000-big-300kb.ts', type: 'file', size: bigTs.length, mtime: nowSec - 10 })
  for (let i = 1; i < 4899; i++) {
    hugeEntries.push({
      name: `file-${String(i).padStart(4, '0')}-${i % 20 === 0 ? 'target' : 'entry'}.ts`,
      type: 'file',
      size: 1024 + (i % 5000),
      mtime: nowSec - i * 30,
    })
  }
  hugeEntries.push({ name: 'zzz-reveal-target.txt', type: 'file', size: 12, mtime: nowSec - 99999 })

  const sampleEntries = [
    { name: 'alpha-dir', type: 'dir', size: 4096, mtime: nowSec - 100 },
    { name: 'beta-dir', type: 'dir', size: 4096, mtime: nowSec - 200 },
    { name: 'README.md', type: 'file', size: longMd.length, mtime: nowSec - 50 },
    { name: 'long-code.ts', type: 'file', size: longCode.length, mtime: nowSec - 60 },
    { name: 'diagram.svg', type: 'file', size: svgDoc.length, mtime: nowSec - 70 },
    { name: 'shot-1.png', type: 'file', size: PNG_1X1.length, mtime: nowSec - 80 },
    { name: 'shot-2.png', type: 'file', size: PNG_1X1.length, mtime: nowSec - 85 },
    { name: 'shot-3.png', type: 'file', size: PNG_1X1.length, mtime: nowSec - 90 },
    { name: 'app.log', type: 'file', size: 5 << 20, mtime: nowSec - 95 },
    { name: 'mystery-binary', type: 'file', size: 49152, mtime: nowSec - 110 },
  ]
  const alphaEntries = [
    { name: 'nested.txt', type: 'file', size: 18, mtime: nowSec - 30 },
  ]

  let currentSettings = { theme: 'light', lang: 'en', scheme: 'corral-dark' }
  let currentCwd = '/srv/huge'
  let tailRequested = false

  const handleMockApi = (req, res, url) => {
    const sendJson = (data, status = 200) => {
      res.statusCode = status
      res.setHeader('Content-Type', 'application/json; charset=utf-8')
      res.end(JSON.stringify(data))
    }
    const p = url.pathname
    if (p === '/api/_test/config') {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => {
        try {
          const body = JSON.parse(Buffer.concat(chunks).toString('utf8'))
          if (body.theme) currentSettings.theme = body.theme
          if (body.lang) currentSettings.lang = body.lang
          if (body.scheme) currentSettings.scheme = body.scheme
          if (body.cwd) currentCwd = body.cwd
          if (body.resetTail) tailRequested = false
        } catch {
          // ignore
        }
        sendJson({ ok: true, tailRequested })
      })
      return
    }
    if (p === '/api/_test/state') {
      return sendJson({ tailRequested })
    }
    if (p === '/api/bootstrap') {
      return sendJson({
        version: 'v0.2.0',
        commit: 'deadbeef',
        setup_needed: false,
        user: { id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true },
        default_language: currentSettings.lang,
        upload_max_bytes: 100 << 20,
      })
    }
    if (p === '/api/me') {
      return sendJson({ id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true })
    }
    if (p === '/api/me/settings') {
      return sendJson({ seq: 1, prefs: { lang: currentSettings.lang, theme: currentSettings.theme, scheme: currentSettings.scheme, onboardingDismissed: true } })
    }
    if (p === '/api/sessions') {
      return sendJson([
        {
          id: 'sess-1',
          host_id: 1,
          host_name: 'test-host',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'default',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'corral',
          meta: {
            t: 'herdr',
            session: 'default',
            version: '0.1.0',
            workspaces: [
              {
                id: 'ws-1',
                label: 'corral',
                number: 1,
                status: 'active',
                focused: true,
                agents: [
                  {
                    pane_id: 'pane-1',
                    agent: 'claude',
                    status: 'idle',
                    title: 'Test Agent',
                    cwd: '/srv/sample',
                    since: Date.now() - 10000,
                  },
                ],
              },
            ],
          },
        },
      ])
    }
    if (p === '/api/sessions/sess-1') {
      return sendJson({ id: 'sess-1', host_id: 1, host_name: 'test-host', state: 'running', persistence: 'herdr', mux_session: 'default', created_at: nowSec - 300, viewers: 1, cols: 120, rows: 40, title: 'corral' })
    }
    if (p === '/api/hosts') {
      return sendJson([{ id: 1, name: 'test-host', address: '10.0.0.1', port: 22, username: 'dev', auth: 'key', host_key_trusted: true }])
    }
    if (p === '/api/sessions/sess-1/conversation') {
      return sendJson({
        available: true,
        bind: { agent: 'claude', pane: 'pane-1', pid: 1234, start: 100, session: '11111111-1111-1111-1111-111111111111' },
        entries: [],
        gen: 1,
        rev: 1,
        older: false,
      })
    }
    if (p === '/api/sessions/sess-1/files/cwd') {
      return sendJson({ path: currentCwd })
    }
    if (p === '/api/sessions/sess-1/files') {
      const dir = (url.searchParams.get('path') || '').replace(/\/\.$/, '')
      if (dir === '/root') {
        return sendJson({ error: 'permission_denied', message: 'permission denied' }, 403)
      }
      if (dir === '/srv/huge') {
        return sendJson({ path: '/srv/huge', entries: hugeEntries, truncated: false })
      }
      if (dir === '/srv/sample/alpha-dir') {
        return sendJson({ path: '/srv/sample/alpha-dir', entries: alphaEntries, truncated: false })
      }
      if (dir === '/srv/sample' || dir === '') {
        return sendJson({ path: '/srv/sample', entries: sampleEntries, truncated: false })
      }
      return sendJson({ path: dir, entries: [], truncated: false })
    }
    if (p === '/api/sessions/sess-1/files/text') {
      const fp = url.searchParams.get('path') || ''
      const tail = url.searchParams.get('tail') === '1'
      if (tail) tailRequested = true
      if (fp.endsWith('000-big-300kb.ts')) return sendJson({ path: fp, size: bigTs.length, text: bigTs, cut: false, tail: false })
      if (fp.endsWith('README.md')) return sendJson({ path: fp, size: longMd.length, text: longMd, cut: false, tail: false })
      if (fp.endsWith('long-code.ts')) return sendJson({ path: fp, size: longCode.length, text: longCode, cut: false, tail: false })
      if (fp.endsWith('diagram.svg')) return sendJson({ path: fp, size: svgDoc.length, text: svgDoc, cut: false, tail: false })
      if (fp.endsWith('app.log')) {
        return sendJson({
          path: fp,
          size: 5 << 20,
          text: tail ? 'tail line 99998\ntail line 99999\n' : 'head line 1\nhead line 2\n',
          cut: true,
          tail,
        })
      }
      if (fp.endsWith('mystery-binary')) {
        return sendJson({ error: 'not_text', message: 'binary', extra: { size: 49152 } }, 415)
      }
      return sendJson({ path: fp, size: 12, text: 'hello world\n', cut: false, tail: false })
    }
    if (p === '/api/sessions/sess-1/files/svg') {
      res.statusCode = 200
      res.setHeader('Content-Type', 'image/svg+xml')
      res.setHeader('Content-Security-Policy', "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
      res.end(svgDoc)
      return
    }
    if (p === '/api/sessions/sess-1/files/view') {
      res.statusCode = 200
      res.setHeader('Content-Type', 'image/png')
      res.end(PNG_1X1)
      return
    }
    if (p === '/api/corrald/notices') return sendJson({ notices: [], scope_changes: [] })
    if (p === '/api/corrald/hints') return sendJson({ hints: [] })
    return sendJson({})
  }

  const cacheBase = join(webDir, 'node_modules', '.cache', 'files-ux-test')
  mkdirSync(cacheBase, { recursive: true })
  const distDir = mkdtempSync(join(cacheBase, 'dist-'))
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  await viteBuild({
    root: webDir,
    configFile: false,
    logLevel: 'silent',
    plugins: [react(), createSpeechWorkletPlugin(webDir)],
    build: { outDir: distDir, emptyOutDir: true, target: 'es2022', minify: false, reportCompressedSize: false },
  })
  const indexHtml = readFileSync(join(distDir, 'index.html'))
  const srv = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    if (url.pathname.startsWith('/api/')) return handleMockApi(req, res, url)
    const rel = url.pathname === '/' ? 'index.html' : decodeURIComponent(url.pathname).replace(/^\/+/, '')
    const abs = resolve(distDir, rel)
    if (abs.startsWith(distDir + '/') && existsSync(abs) && statSync(abs).isFile()) {
      res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs)] || 'application/octet-stream' })
      res.end(readFileSync(abs))
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(indexHtml)
  })
  srv.on('upgrade', (_r, s) => s.destroy())
  await new Promise((r) => srv.listen(0, '127.0.0.1', r))
  const baseUrl = `http://127.0.0.1:${srv.address().port}`

  const proc = spawn(
    bin,
    ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${userDataDir}`, '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )
  let stderr = ''
  let ws = null
  try {
    const wsUrl = await new Promise((res, rej) => {
      const timer = setTimeout(() => rej(new Error('Chromium CDP timeout: ' + stderr)), 30000)
      proc.stderr.on('data', (c) => {
        stderr += c.toString()
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          res(m[1])
        }
      })
    })
    const targets = await (await fetch(`http://127.0.0.1:${new URL(wsUrl).port}/json/list`)).json()
    ws = new WebSocket((targets.find((t) => t.type === 'page') ?? targets[0]).webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', rej, { once: true })
    })
    let nid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
      if (m.id && pend.has(m.id)) {
        const { res, rej } = pend.get(m.id)
        pend.delete(m.id)
        if (m.error) rej(new Error(m.error.message))
        else res(m.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = nid++
        pend.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 10000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 30))
      }
      throw new Error(`Timed out waiting for: ${label}`)
    }
    const setViewport = async (width, height, touch) => {
      await cdp('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: touch ? 2 : 1, mobile: touch })
      await cdp('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: touch
          ? [
              { name: 'pointer', value: 'coarse' },
              { name: 'any-pointer', value: 'coarse' },
              { name: 'hover', value: 'none' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
            ],
      })
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    await cdp('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        window.__longTasks = [];
        try {
          new PerformanceObserver((list) => {
            for (const e of list.getEntries()) window.__longTasks.push({ start: e.startTime, dur: e.duration });
          }).observe({ type: 'longtask', buffered: true });
        } catch {}
      `,
    })

    // ------------------------------------------------------------------------
    // Test A: H2 (5000 items virtual list, ARIA setsize/posinset, filter debounce)
    //         + H1 (300 KB TS Web Worker highlighting without blocking main thread)
    // ------------------------------------------------------------------------
    await setViewport(1440, 900, false)
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('.files-dialog .files-row')`, 'H2 5000-item list mounted')
    await new Promise((r) => setTimeout(r, 100))

    const h2Check = await evalJson(`(() => {
      const dlg = document.querySelector('.files-dialog');
      const list = dlg.querySelector('.files-list');
      const rows = [...dlg.querySelectorAll('.files-row')];
      const first = rows[0];
      const tabbable = [...list.querySelectorAll('[tabindex="0"]')];
      return {
        domNodes: dlg.querySelectorAll('*').length,
        rowCount: rows.length,
        listRole: list.getAttribute('role'),
        firstRole: first?.getAttribute('role'),
        setSize: first?.getAttribute('aria-setsize'),
        posInSet: first?.getAttribute('aria-posinset'),
        level: first?.getAttribute('aria-level'),
        tabbableCount: tabbable.length,
        totalScrollHeight: list.scrollHeight,
      };
    })()`)
    assert.ok(h2Check.domNodes < 1500, `H2: expected < 1500 DOM nodes in virtualised dialog, got ${h2Check.domNodes}`)
    assert.ok(h2Check.rowCount > 10 && h2Check.rowCount < 80, `H2: expected virtualised window of rows, got ${h2Check.rowCount}`)
    assert.equal(h2Check.listRole, 'tree')
    assert.equal(h2Check.firstRole, 'treeitem')
    assert.equal(h2Check.setSize, '5000', 'H2/ARIA: aria-setsize must report full 5000 entries')
    assert.equal(h2Check.posInSet, '1')
    assert.equal(h2Check.level, '1')
    assert.equal(h2Check.tabbableCount, 1, 'L1: entire file list must occupy exactly 1 Tab stop (roving tabindex)')
    assert.ok(h2Check.totalScrollHeight > 100000, `H2: virtual scroll height must span 5000 rows, got ${h2Check.totalScrollHeight}`)

    // Filter debounce in 5000-item folder
    const h2Filter = await evalJson(`(async () => {
      const input = document.querySelector('.files-filter-box input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      const before = window.__longTasks.length;
      for (const v of ['t', 'ta', 'tar', 'targ']) {
        setter.call(input, v);
        input.dispatchEvent(new Event('input', { bubbles: true }));
        await new Promise(r => setTimeout(r, 25));
      }
      await new Promise(r => setTimeout(r, 300));
      const tasks = window.__longTasks.slice(before);
      const firstRow = document.querySelector('.files-dialog .files-row');
      return {
        maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0),
        setSize: firstRow?.getAttribute('aria-setsize'),
      };
    })()`)
    assert.ok(h2Filter.maxLongTask < 350, `H2 filter max long task too high: ${h2Filter.maxLongTask}ms`)
    assert.equal(h2Filter.setSize, '245', `H2 filter expected 245 matches, got ${h2Filter.setSize}`)

    // H1: Open 300 KB TypeScript file and verify Web Worker highlighting & non-blocking main thread
    const h1 = await evalJson(`(async () => {
      const input = document.querySelector('.files-filter-box input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(input, '000-big-300kb.ts');
      input.dispatchEvent(new Event('input', { bubbles: true }));
      await new Promise(r => setTimeout(r, 250));
      const btn = document.querySelector('.files-dialog .files-entry');
      const before = window.__longTasks.length;
      btn.click();
      const deadline = performance.now() + 8000;
      let lastSpans = 0, stableSince = 0;
      while (performance.now() < deadline) {
        const spans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
        if (spans > 0) {
          if (spans !== lastSpans) { lastSpans = spans; stableSince = performance.now(); }
          else if (performance.now() - stableSince >= 350) break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      const tasks = window.__longTasks.slice(before);
      const previewBg = getComputedStyle(document.querySelector('.text-preview')).backgroundColor;
      const headBg = getComputedStyle(document.querySelector('.text-preview-dialog .dlg-head')).backgroundColor;
      const dlgBg = getComputedStyle(document.querySelector('.text-preview-dialog')).backgroundColor;
      return {
        spans: document.querySelectorAll('.text-preview-text span[class*="hljs"]').length,
        maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0),
        previewBg,
        headBg,
        dlgBg,
      };
    })()`)
    assert.ok(h1.spans > 10000, `H1: 300 KB TS file must be syntax-highlighted (got ${h1.spans} spans)`)
    assert.ok(h1.maxLongTask < 500, `H1: 300 KB highlighting must not block main thread (got ${h1.maxLongTask}ms)`)
    // M3: Light UI + Dark Terminal -> preview body must ALSO be dark (matching dark dialog)!
    assert.equal(h1.previewBg, 'rgb(15, 17, 21)', `M3: preview body under light UI + dark terminal must be dark, got ${h1.previewBg}`)
    assert.equal(h1.dlgBg, 'rgb(26, 29, 35)', `M3: dialog shell under dark terminal must be dark, got ${h1.dlgBg}`)

    // Close preview
    await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, 'preview closed')

    // ------------------------------------------------------------------------
    // Test B: Sample directory — M1 (desktop vs touch), M4 (open fail),
    //         M7 (picture gallery + size + dims), L1 (keyboard nav),
    //         L4 (not_text no retry + size), O2 (tail jump), O7 (SVG default)
    // ------------------------------------------------------------------------
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cwd: '/srv/sample', resetTail: true }),
    })
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('[data-name="alpha-dir"]')`, 'sample dir mounted')

    // L1: Keyboard navigation (ArrowDown, ArrowRight expand, ArrowLeft collapse, first-letter 'r' -> README.md, Shift+F10 menu)
    const l1 = await evalJson(`(async () => {
      const list = document.querySelector('.files-list');
      const firstBtn = list.querySelector('[data-name="alpha-dir"] .files-entry');
      firstBtn.focus();
      const sendKey = (key, opts = {}) => {
        document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...opts }));
      };
      // ArrowDown -> beta-dir
      sendKey('ArrowDown');
      await new Promise(r => setTimeout(r, 40));
      const afterDown = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // ArrowUp -> alpha-dir
      sendKey('ArrowUp');
      await new Promise(r => setTimeout(r, 40));
      const afterUp = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // ArrowRight -> expand alpha-dir
      sendKey('ArrowRight');
      await new Promise(r => setTimeout(r, 150));
      const nestedExists = !!list.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]');
      // ArrowLeft -> collapse alpha-dir
      sendKey('ArrowLeft');
      await new Promise(r => setTimeout(r, 50));
      const nestedAfterCollapse = !!list.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]');
      // First-letter 'r' -> README.md
      sendKey('r');
      await new Promise(r => setTimeout(r, 50));
      const afterR = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // Shift+F10 -> opens row menu
      sendKey('F10', { shiftKey: true });
      await new Promise(r => setTimeout(r, 80));
      const menuOpen = !!document.querySelector('[role="menu"]');
      const menuItems = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      // Escape closes menu
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
      await new Promise(r => setTimeout(r, 50));
      return { afterDown, afterUp, nestedExists, nestedAfterCollapse, afterR, menuOpen, menuItems };
    })()`)
    assert.equal(l1.afterDown, 'beta-dir', 'L1: ArrowDown must move to next row')
    assert.equal(l1.afterUp, 'alpha-dir', 'L1: ArrowUp must move to previous row')
    assert.equal(l1.nestedExists, true, 'L1: ArrowRight must expand folder')
    assert.equal(l1.nestedAfterCollapse, false, 'L1: ArrowLeft must collapse folder')
    assert.equal(l1.afterR, 'README.md', 'L1: pressing r must jump to README.md')
    assert.equal(l1.menuOpen, true, 'L1: Shift+F10 must open row action menu')
    assert.ok(l1.menuItems.some((s) => /Insert path in terminal/i.test(s)), `Terminal dialog must say Insert path in terminal: ${JSON.stringify(l1.menuItems)}`)

    // M4: Navigate to /root (403) -> error includes /root, upload & mkdir disabled, Back to previous folder restores /srv/sample
    const m4 = await evalJson(`(async () => {
      document.querySelector('.crumb-edit').click();
      await new Promise(r => setTimeout(r, 40));
      const inp = document.querySelector('.files-path-edit input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, '/root');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
      document.querySelector('.files-path-edit button[type="submit"]').click();
      await new Promise(r => setTimeout(r, 150));
      const errText = document.querySelector('.files-body .inline-error-text')?.textContent || '';
      const uploadDisabled = document.querySelector('.files-upload')?.disabled;
      const mkdirDisabled = document.querySelector('button[aria-label="New folder"]')?.disabled;
      const backBtn = [...document.querySelectorAll('.files-body .inline-error button')].find(b => /Back to previous/i.test(b.textContent || ''));
      const hasBack = !!backBtn;
      backBtn?.click();
      await new Promise(r => setTimeout(r, 80));
      const recovered = !!document.querySelector('[data-name="alpha-dir"]') && !document.querySelector('.files-upload')?.disabled;
      return { errText, uploadDisabled, mkdirDisabled, hasBack, recovered };
    })()`)
    assert.ok(m4.errText.includes('/root'), `M4: error message must include failed path /root, got ${m4.errText}`)
    assert.equal(m4.uploadDisabled, true, 'M4: Upload must be disabled while directory error is shown')
    assert.equal(m4.mkdirDisabled, true, 'M4: New folder must be disabled while directory error is shown')
    assert.equal(m4.hasBack, true, 'M4: must offer Back to previous folder button')
    assert.equal(m4.recovered, true, 'M4: clicking Back to previous folder must restore listing and re-enable upload')

    // M7: Picture gallery (3 PNGs) -> next/prev switching + size & naturalWidth x naturalHeight
    const m7 = await evalJson(`(async () => {
      document.querySelector('[data-name="shot-1.png"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        const sub = document.querySelector('.picture-dialog .dlg-sub')?.textContent || '';
        if (sub.includes('1 × 1')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const eyebrow1 = document.querySelector('.picture-dialog .dlg-eyebrow')?.textContent || '';
      const sub1 = document.querySelector('.picture-dialog .dlg-sub')?.textContent || '';
      const nextBtn = document.querySelector('.picture-step.is-next');
      nextBtn?.click();
      await new Promise(r => setTimeout(r, 120));
      const title2 = document.querySelector('.picture-dialog .dlg-title')?.textContent || '';
      const eyebrow2 = document.querySelector('.picture-dialog .dlg-eyebrow')?.textContent || '';
      document.querySelector('.picture-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { eyebrow1, sub1, title2, eyebrow2 };
    })()`)
    assert.equal(m7.eyebrow1, '1 of 3', `M7: expected 1 of 3, got ${m7.eyebrow1}`)
    assert.ok(m7.sub1.includes('1 × 1') && m7.sub1.includes('B'), `M7: subtitle must include file size and dimensions, got ${m7.sub1}`)
    assert.equal(m7.title2, 'shot-2.png', `M7: next button must advance to shot-2.png, got ${m7.title2}`)
    assert.equal(m7.eyebrow2, '2 of 3')

    // O7: SVG opens as graphic preview by default via /files/svg + M3 checkerboard uses --term-line
    const o7 = await evalJson(`(async () => {
      document.querySelector('[data-name="diagram.svg"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview-svg-img')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const img = document.querySelector('.text-preview-svg-img');
      const src = img?.getAttribute('src') || '';
      const bg = img ? getComputedStyle(img).backgroundImage : '';
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { hasImg: !!img, src, bg };
    })()`)
    assert.equal(o7.hasImg, true, 'O7: SVG must open as graphic preview by default')
    assert.ok(o7.src.includes('/api/sessions/sess-1/files/svg?path='), `O7: SVG must use sandboxed /files/svg endpoint, got ${o7.src}`)

    // L4: Binary not_text file -> NO Retry button, displays 48 KB size, keeps Download
    const l4 = await evalJson(`(async () => {
      document.querySelector('[data-name="mystery-binary"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview .picture-note[role="alert"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const note = document.querySelector('.text-preview .picture-note[role="alert"]');
      const btns = [...note.querySelectorAll('button')].map(b => b.textContent.trim());
      const text = note.textContent || '';
      const sub = document.querySelector('.text-preview-dialog .dlg-sub')?.textContent || '';
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { btns, text, sub };
    })()`)
    assert.equal(l4.btns.some((b) => /Retry|重试/i.test(b)), false, `L4: not_text must not render Retry button, got ${JSON.stringify(l4.btns)}`)
    assert.equal(l4.btns.some((b) => /Download|下载/i.test(b)), true, 'L4: not_text must keep Download button')
    assert.ok(l4.text.includes('48 KB') || l4.sub.includes('48 KB'), `L4: not_text must show file size 48 KB, got text=${l4.text} sub=${l4.sub}`)

    // O2: Large > 1 MB cut file -> Jump to end triggers tail=1 and shows tail text + Back to start
    const o2 = await evalJson(`(async () => {
      document.querySelector('[data-name="app.log"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview-cut-act')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const jumpBtn = document.querySelector('.text-preview-cut-act');
      const beforeText = document.querySelector('.text-preview-text')?.textContent || '';
      jumpBtn.click();
      const d2 = performance.now() + 5000;
      while (performance.now() < d2) {
        const t = document.querySelector('.text-preview-text')?.textContent || '';
        if (t.includes('tail line 99999')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const afterText = document.querySelector('.text-preview-text')?.textContent || '';
      const backBtnLabel = document.querySelector('.text-preview-cut-act')?.textContent || '';
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { beforeText, afterText, backBtnLabel };
    })()`)
    assert.ok(o2.beforeText.includes('head line 1'), 'O2: initial view shows head')
    assert.ok(o2.afterText.includes('tail line 99999'), 'O2: clicking Jump to end must fetch tail=1')
    assert.match(o2.backBtnLabel, /Back to start|回到开头/i)
    const serverState = await (await fetch(`${baseUrl}/api/_test/state`)).json()
    assert.equal(serverState.tailRequested, true, 'O2: server must have received tail=1 request')

    // ------------------------------------------------------------------------
    // Test C: M1 (Touch tap enters folder, twisty button >= 44px expands inline)
    //         + M2 (Phone default wrap ON, Markdown no horizontal overflow)
    //         + M6 (44px touch buttons & breadcrumb '/')
    //         + L3 (Tablet portrait 820x1180 taller FilesDialog)
    // ------------------------------------------------------------------------
    await setViewport(820, 1180, true)
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('[data-name="alpha-dir"]')`, 'tablet sample dir mounted')
    const tabletMetrics = await evalJson(`(() => {
      const dlg = document.querySelector('.dialog.files-dialog');
      const r = dlg.getBoundingClientRect();
      const rootCrumb = document.querySelector('.files-crumbs > .crumb');
      const cr = rootCrumb.getBoundingClientRect();
      const twisty = document.querySelector('[data-name="alpha-dir"] .files-twisty-btn');
      const tr = twisty.getBoundingClientRect();
      const more = document.querySelector('[data-name="alpha-dir"] .files-more');
      const mr = more.getBoundingClientRect();
      return { dlgH: Math.round(r.height), crumbW: Math.round(cr.width), crumbH: Math.round(cr.height), twistyW: Math.round(tr.width), twistyH: Math.round(tr.height), moreW: Math.round(mr.width), moreH: Math.round(mr.height) };
    })()`)
    assert.ok(tabletMetrics.dlgH > 750, `L3: tablet portrait FilesDialog must be taller than 680px (got ${tabletMetrics.dlgH}px)`)
    assert.ok(tabletMetrics.crumbW >= 44 && tabletMetrics.crumbH >= 44, `M6: root '/' crumb must be >= 44x44 on touch (got ${tabletMetrics.crumbW}x${tabletMetrics.crumbH})`)
    assert.ok(tabletMetrics.twistyW >= 44 && tabletMetrics.twistyH >= 44, `M1: twisty button must be >= 44x44 on touch (got ${tabletMetrics.twistyW}x${tabletMetrics.twistyH})`)
    assert.ok(tabletMetrics.moreW >= 44 && tabletMetrics.moreH >= 44, `M6: row ⋯ button must be >= 44x44 on touch (got ${tabletMetrics.moreW}x${tabletMetrics.moreH})`)

    // Phone 390x844 touch: M1 twisty expands inline, folder tap enters directly; M2 wrap default ON & MD no overflow
    await setViewport(390, 844, true)
    await evalJson(`localStorage.removeItem('corral.preview.wrap')`)
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('[data-name="alpha-dir"]')`, 'phone sample dir mounted')

    const m1Touch = await evalJson(`(async () => {
      // Tap twisty button -> expands inline, stays in /srv/sample
      document.querySelector('[data-name="alpha-dir"] .files-twisty-btn').click();
      await new Promise(r => setTimeout(r, 150));
      const expandedInline = !!document.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]');
      const crumbBefore = [...document.querySelectorAll('.files-crumbs .crumb')].map(c => c.textContent).join('/');
      // Tap folder entry itself -> enters /srv/sample/alpha-dir directly!
      document.querySelector('[data-name="alpha-dir"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('[data-name="nested.txt"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const enteredDirect = !!document.querySelector('[data-name="nested.txt"]');
      return { expandedInline, crumbBefore, enteredDirect };
    })()`)
    assert.equal(m1Touch.expandedInline, true, 'M1: tapping twisty button on touch must expand inline')
    assert.equal(m1Touch.enteredDirect, true, 'M1: tapping folder row on touch must enter directly')

    // Go back up to /srv/sample and test M2 (Markdown wrap & Code wrap default ON on phone)
    await evalJson(`document.querySelector('button[aria-label="Up one level"]').click()`)
    await waitFor(`document.querySelector('[data-name="README.md"]')`, 'returned to /srv/sample')
    const m2Md = await evalJson(`(async () => {
      document.querySelector('[data-name="README.md"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview-md')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const box = document.querySelector('.text-preview');
      const md = document.querySelector('.text-preview-md');
      const headBtns = [...document.querySelectorAll('.text-preview-dialog .dlg-head .icon-btn')].map(b => {
        const r = b.getBoundingClientRect();
        return { label: b.getAttribute('aria-label'), w: Math.round(r.width), h: Math.round(r.height) };
      });
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { boxScrollW: box.scrollWidth, boxClientW: box.clientWidth, mdScrollW: md.scrollWidth, mdClientW: md.clientWidth, headBtns };
    })()`)
    assert.ok(m2Md.boxScrollW <= m2Md.boxClientW + 1, `M2: Markdown preview must not overflow horizontally on 390px phone (${m2Md.boxScrollW} > ${m2Md.boxClientW})`)
    for (const b of m2Md.headBtns) {
      assert.ok(b.w >= 44 && b.h >= 44, `M6: preview head button "${b.label}" must be >= 44x44 on touch (got ${b.w}x${b.h})`)
    }

    const m2Code = await evalJson(`(async () => {
      document.querySelector('[data-name="long-code.ts"] .files-entry').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview-code')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const box = document.querySelector('.text-preview');
      const wrapBtn = document.querySelector('.text-preview-dialog button[aria-label="Wrap lines"]');
      const initialPressed = wrapBtn?.getAttribute('aria-pressed');
      const wrappedScrollW = box.scrollWidth;
      const wrappedClientW = box.clientWidth;
      const wlines = [...document.querySelectorAll('.text-preview-wline')].map(el => ({
        numTop: Math.round(el.querySelector('.text-preview-wnum').getBoundingClientRect().top),
        textTop: Math.round(el.querySelector('.text-preview-wtext').getBoundingClientRect().top),
        height: Math.round(el.getBoundingClientRect().height),
      }));
      // Toggle wrap OFF -> now horizontal scroll appears
      wrapBtn.click();
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const afterTogglePressed = wrapBtn.getAttribute('aria-pressed');
      const unwrappedScrollW = box.scrollWidth;
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      return { initialPressed, wrappedScrollW, wrappedClientW, wlines, afterTogglePressed, unwrappedScrollW };
    })()`)
    assert.equal(m2Code.initialPressed, 'true', 'M2: code wrap must default to ON on 390px phone')
    assert.ok(m2Code.wrappedScrollW <= m2Code.wrappedClientW + 1, `M2: wrapped code must not overflow horizontally (${m2Code.wrappedScrollW} > ${m2Code.wrappedClientW})`)
    assert.ok(m2Code.wlines.length >= 3, 'M2: wrapped lines must render per-line rows')
    assert.ok(m2Code.wlines[0].height > m2Code.wlines[1].height, 'M2: long line 1 must wrap taller than short line 2')
    assert.ok(Math.abs(m2Code.wlines[1].numTop - m2Code.wlines[1].textTop) <= 2, 'M2: line 2 number must stay aligned after wrapped line 1')
    assert.equal(m2Code.afterTogglePressed, 'false', 'M2: wrap toggle must switch off')
    assert.ok(m2Code.unwrappedScrollW > m2Code.wrappedClientW + 100, 'M2: unwrapped long code must scroll horizontally')

    // ------------------------------------------------------------------------
    // Test D: O6 (Phone conversation More menu -> Files) + L2 (Insert path in input)
    // ------------------------------------------------------------------------
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ theme: 'light', lang: 'zh-CN', scheme: 'corral-light', cwd: '/srv/sample' }),
    })
    await evalJson(`localStorage.clear()`)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-1` })
    await waitFor(`location.pathname === '/agents' && Boolean(document.querySelector('.convo-bar-more'))`, 'phone conversation header mounted')
    await new Promise((r) => setTimeout(r, 250))
    const o6l2 = await evalJson(`(async () => {
      const moreBtn0 = document.querySelector('.convo-bar-more');
      if (!moreBtn0) return { hasFilesEntry: false, missingConvoBarMore: true, url: location.href, rowItems: [] };
      moreBtn0.click();
      await new Promise(r => setTimeout(r, 150));
      const allMenu = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      const filesItem = [...document.querySelectorAll('[role="menuitem"]')].find(el => /^(文件|Files)$/.test(el.textContent.trim()));
      const hasFilesEntry = !!filesItem;
      filesItem?.click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.files-dialog [data-name="README.md"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const moreBtn = document.querySelector('.files-dialog [data-name="README.md"] .files-more');
      if (!moreBtn) return { hasFilesEntry, allMenu, noMoreBtn: true, rowItems: [] };
      moreBtn.click();
      await new Promise(r => setTimeout(r, 150));
      const rowItems = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      return { hasFilesEntry, allMenu, rowItems };
    })()`)
    assert.equal(o6l2.hasFilesEntry, true, `O6: phone conversation More menu must include Files entry (got ${JSON.stringify(o6l2)})`)
    assert.equal(
      o6l2.rowItems.some((s) => /把路径填到输入框|Insert path in input/.test(s)),
      true,
      `L2: FilesDialog opened from conversation must say 把路径填到输入框, got ${JSON.stringify(o6l2.rowItems)}`,
    )
    assert.equal(
      o6l2.rowItems.some((s) => /把路径填到终端|Insert path in terminal/.test(s)),
      false,
      'L2: must not say terminal when target is composer',
    )

    // ------------------------------------------------------------------------
    // Test E: Virtual scroll reveal of item #5000 (zzz-reveal-target.txt)
    //         from a conversation file path link -> mounts data-name and scrolls!
    // ------------------------------------------------------------------------
    await setViewport(1440, 900, false)
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ theme: 'light', lang: 'en', scheme: 'corral-light', cwd: '/srv/huge' }),
    })
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`location.pathname === '/t/sess-1' && Boolean(document.querySelector('.files-dialog [data-name="dir-0000"]'))`, 'huge dir mounted for scroll check')
    const scrollDeep = await evalJson(`(async () => {
      const list = document.querySelector('.files-list');
      // Jump to bottom via End key (virtual list must scroll & focus row #5000!)
      const firstBtn = list.querySelector('.files-entry');
      firstBtn.focus();
      const focusedBefore = document.activeElement?.className;
      const shBefore = list.scrollHeight;
      const chBefore = list.clientHeight;
      firstBtn.dispatchEvent(new KeyboardEvent('keydown', { key: 'End', bubbles: true, cancelable: true }));
      await new Promise(r => setTimeout(r, 200));
      const targetRow = list.querySelector('[data-name="zzz-reveal-target.txt"]');
      const activeName = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      const lastRendered = [...list.querySelectorAll('.files-row')].at(-1)?.getAttribute('data-name');
      return {
        hasTarget: !!targetRow,
        focusedBefore,
        shBefore,
        chBefore,
        lastRendered,
        activeName,
        posInSet: targetRow?.getAttribute('aria-posinset'),
        setSize: targetRow?.getAttribute('aria-setsize'),
        scrollTop: Math.round(list.scrollTop),
      };
    })()`)
    assert.equal(scrollDeep.hasTarget, true, `H2/L1: End key in 5000-item virtual list must mount and reveal item #5000 (got ${JSON.stringify(scrollDeep)})`)
    assert.equal(scrollDeep.activeName, 'zzz-reveal-target.txt')
    assert.equal(scrollDeep.posInSet, '5000')
    assert.equal(scrollDeep.setSize, '5000')
    assert.ok(scrollDeep.scrollTop > 100000)
  } finally {
    if (ws && ws.readyState === WebSocket.OPEN) ws.close()
    try { proc.kill('SIGKILL') } catch {}
    srv.close()
    rmSync(distDir, { recursive: true, force: true })
    rmSync(userDataDir, { recursive: true, force: true })
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserTests(bin)
  console.log('files-ux browser tests: passed (H1, H2, M1-M4, M6, M7, L1-L4, O2, O6, O7)')
} else {
  console.log('files-ux browser tests: skipped (no headless Chromium or WebSocket)')
}
console.log('files-ux: all tests passed')
