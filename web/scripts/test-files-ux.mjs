import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit tests: highlight ceilings, packLines, indexLines, buildWrapBlocks,
//    createHighlightScheduler (#6, #9), isCurrentDirReady (#4), i18n
// ============================================================================
{
  console.log('[files-ux] stage 1: unit tests')
  const filesSrc = readSrc('../src/terminal/FilesDialog.tsx')
  const canUpMatch = filesSrc.match(/export function canUploadInFilesDialog[\s\S]*?\n\}/)
  assert.ok(canUpMatch, 'canUploadInFilesDialog must be exported')
  const { canUploadInFilesDialog } = await import(toDataUrl(transpile(canUpMatch[0])))
  assert.equal(canUploadInFilesDialog('/srv/app', false), true)
  assert.equal(canUploadInFilesDialog('/srv/app', false, ''), true)
  assert.equal(canUploadInFilesDialog('/srv/app', true, ''), false)
  assert.equal(canUploadInFilesDialog(null, false, ''), false)
  assert.equal(canUploadInFilesDialog('/srv/app', false, 'Permission denied'), false, 'M4: upload must be disabled while directory error is shown')

  const dirReadyMatch = filesSrc.match(/export function isCurrentDirReady[\s\S]*?\n\}/)
  assert.ok(dirReadyMatch, 'isCurrentDirReady must be exported')
  const { isCurrentDirReady } = await import(toDataUrl(transpile(dirReadyMatch[0])))
  assert.equal(isCurrentDirReady('/srv/app', false, ''), true)
  assert.equal(isCurrentDirReady('/srv/app', true, ''), false, '#4: dir ops must be disabled while loading/retrying')
  assert.equal(isCurrentDirReady('/srv/app', false, 'Permission denied'), false, '#4: dir ops must be disabled while errored')
  assert.equal(isCurrentDirReady(null, false, ''), false)

  // Check highlight.ts constants, splitLines, and packLines (#1, #2)
  const hlSrc = readSrc('../src/terminal/highlight.ts')
  assert.match(hlSrc, /export const DEFAULT_MAX\s*=\s*20_000/)
  assert.match(hlSrc, /export const PREVIEW_MAX\s*=\s*300_000/)
  assert.match(hlSrc, /export const WORKER_FROM\s*=\s*40_000/)
  const splitMatch = hlSrc.match(/export function splitLines[\s\S]*?\n\}/)
  const packMatch = hlSrc.match(/export function packLines[\s\S]*?\n\}/)
  assert.ok(splitMatch && packMatch, 'splitLines and packLines must be exported from highlight.ts')
  const { splitLines, packLines } = await import(toDataUrl(transpile(`${splitMatch[0]}\n${packMatch[0]}`)))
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

  const packed = packLines(fakeTree)
  assert.equal(packed.lineOffsets.length, 5, '4 lines + 1 end sentinel')
  assert.equal(packed.classes.includes('hljs-keyword'), true)
  assert.equal(packed.classes.includes('hljs-string'), true)
  assert.equal(packed.lineTokStart[1] - packed.lineTokStart[0], 2, 'line 0 has 2 styled tokens')
  assert.equal(packed.lineTokStart[2] - packed.lineTokStart[1], 1, 'line 1 has 1 continuation string token')

  // Check Code.tsx indexLines, buildWrapBlocks (#1, #2) and createHighlightScheduler (#6, #9)
  const codeSrc = readSrc('../src/terminal/Code.tsx')
  const codeAst = ts.createSourceFile('Code.tsx', codeSrc, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const extractCodeDecls = (names) =>
    names
      .map((name) => {
        const node = codeAst.statements.find(
          (s) =>
            (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
            (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
        )
        assert.ok(node, `expected declaration ${name} in Code.tsx`)
        return node.getText(codeAst)
      })
      .join('\n')
  const codeHelpersMod = await import(
    toDataUrl(
      transpile(
        extractCodeDecls([
          'WORKER_TIMEOUT_MS',
          'WORKER_BACKOFF_BASE_MS',
          'WORKER_BACKOFF_MAX_MS',
          'WRAP_BLOCK_LINES',
          'WRAP_BLOCK_CHARS',
          'WRAP_LONG_SEG_CHARS',
          'KEEP_PACKED',
          'donePacked',
          'createHighlightScheduler',
          'indexLines',
          'buildWrapBlocks',
        ]),
      ),
    ),
  )

  // #1/#2 unit: indexLines + buildWrapBlocks
  const eightyFiveK = Array.from({ length: 85_000 }, (_, i) => `L${String(i + 1).padStart(6, '0')} ok`).join('\n') + '\n'
  const idx85k = codeHelpersMod.indexLines(eightyFiveK)
  assert.equal(idx85k.count, 85_000, '#1: indexLines must count 85,000 lines without trailing empty line')
  const blocks85k = codeHelpersMod.buildWrapBlocks(idx85k.starts, idx85k.ends, idx85k.count)
  assert.ok(blocks85k.length >= 1000 && blocks85k.every((b) => b.kind === 'lines' && b.lineCount <= 80), '#1: wrap blocks must stay bounded')

  const tenKLine = 'let a=1;'.repeat(1250) // 10,000 chars on 1 line
  const idxSingle = codeHelpersMod.indexLines(tenKLine)
  assert.equal(idxSingle.count, 1)
  const blocksSingle = codeHelpersMod.buildWrapBlocks(idxSingle.starts, idxSingle.ends, idxSingle.count)
  assert.equal(blocksSingle.length, 5, '#2: 10,000-char single line must split into 5 x 2,000-char wrap segments')
  assert.equal(blocksSingle[0].isFirst, true)
  assert.equal(blocksSingle[1].isFirst, false)

  // #6 & #9 unit: createHighlightScheduler (failure backoff + no cache, timeout + terminate, cancel + terminate)
  {
    let clock = 10_000
    let timers = []
    let nextTimerId = 1
    const setTimer = (fn, ms) => {
      const t = { id: nextTimerId++, fn, at: clock + ms, cleared: false }
      timers.push(t)
      return t
    }
    const clearTimer = (t) => {
      if (t) t.cleared = true
    }
    const advance = (ms) => {
      clock += ms
      for (const t of [...timers]) {
        if (!t.cleared && t.at <= clock) {
          t.cleared = true
          t.fn()
        }
      }
      timers = timers.filter((t) => !t.cleared)
    }

    const fakePacked = { classes: ['hljs-keyword'], lineOffsets: new Uint32Array([0]), lineTokStart: new Uint32Array([0, 1]), tokens: new Uint32Array([0, 3, 0]) }
    const createdWorkers = []
    let workerMode = 'error' // 'error' | 'hang' | 'ok'
    const cache = new Map()
    const sched = codeHelpersMod.createHighlightScheduler({
      createWorker: () => {
        const w = {
          terminated: false,
          onmessage: null,
          onerror: null,
          postMessage(req) {
            if (workerMode === 'error') {
              queueMicrotask(() => w.onerror?.(new Event('error')))
            } else if (workerMode === 'ok') {
              queueMicrotask(() => w.onmessage?.({ data: { id: req.id, ok: true, packed: fakePacked } }))
            }
            // 'hang' -> never replies
          },
          terminate() {
            this.terminated = true
          },
        }
        createdWorkers.push(w)
        return w
      },
      timeoutMs: 500,
      backoffBaseMs: 1000,
      backoffMaxMs: 8000,
      now: () => clock,
      setTimer,
      clearTimer,
      cache,
    })

    // (#6) Worker load failure -> fails without caching, enters backoff, recovers after backoff
    const failRes = await new Promise((res) => sched.enqueue('k1', 'code1', 'js', 300_000, res))
    assert.equal(failRes.ok, false, '#6: failed worker job must return ok=false')
    assert.equal(cache.has('k1'), false, '#6: failed highlight must NOT be cached')
    assert.equal(createdWorkers[0].terminated, true, '#6: failed worker must be terminated')
    assert.equal(sched.getState().failCount, 1)

    // During backoff -> immediately returns ok=false without spawning another broken Worker
    const duringBackoff = await new Promise((res) => sched.enqueue('k1', 'code1', 'js', 300_000, res))
    assert.equal(duringBackoff.ok, false)
    assert.equal(createdWorkers.length, 1, '#6: must not spawn new worker during backoff window')

    // After backoff expires -> spawns fresh worker and succeeds for the SAME key k1!
    advance(1001)
    workerMode = 'ok'
    const recoveredRes = await new Promise((res) => sched.enqueue('k1', 'code1', 'js', 300_000, res))
    assert.equal(recoveredRes.ok, true, '#6: worker must recover after backoff expires')
    assert.equal(cache.has('k1'), true, '#6: successful highlight is cached')
    assert.equal(sched.getState().failCount, 0, '#6: backoff resets on success')

    // (#9) Hung job -> times out, terminates stuck worker, next job succeeds on a fresh worker
    workerMode = 'hang'
    let hungResult = null
    sched.enqueue('k-hang', 'hung', 'js', 300_000, (r) => {
      hungResult = r
    })
    const hungWorker = createdWorkers.at(-1)
    let afterHungResult = null
    const afterHungPromise = new Promise((res) => {
      sched.enqueue('k-next', 'next', 'js', 300_000, (r) => {
        afterHungResult = r
        res(r)
      })
    })
    // Switch mode before firing timeout so queued k-next runs on fresh healthy worker!
    workerMode = 'ok'
    advance(501)
    await afterHungPromise
    assert.deepEqual(hungResult, { ok: false, packed: null }, '#9: hung job must time out cleanly')
    assert.equal(cache.has('k-hang'), false, '#9: timed-out job must NOT be cached')
    assert.equal(hungWorker.terminated, true, '#9: timed-out worker must be terminated')
    assert.equal(afterHungResult?.ok, true, '#9: queued next file must succeed on recreated worker')

    // (#9) Cancel active job on file switch -> terminates busy worker immediately, no backoff, next file runs immediately
    workerMode = 'hang'
    const cancelSlow = sched.enqueue('k-slow', 'slow', 'js', 300_000, () => {})
    const busyWorker = createdWorkers.at(-1)
    cancelSlow()
    assert.equal(busyWorker.terminated, true, '#9: cancelling active job must terminate busy worker')
    assert.equal(sched.getState().failCount, 0, '#9: cancelling on file switch must NOT trigger error backoff')
    workerMode = 'ok'
    const fastRes = await new Promise((res) => sched.enqueue('k-fast', 'fast', 'js', 300_000, res))
    assert.equal(fastRes.ok, true, '#9: file opened right after cancel must highlight immediately')
  }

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
  console.log('[files-ux] stage 1: unit tests passed')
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
  const workerFailTs = '// worker-recovery-file\n' + bigTs.slice(0, 80_000)
  const minifiedJs = 'let a=1;'.repeat(37_500) // 300 KB single-line JS (#2)
  const big85kLog = Array.from({ length: 85_000 }, (_, i) => `L${String(i + 1).padStart(6, '0')} ok`).join('\n') + '\n' // ~1 MB, 85,000 lines (#1)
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
  hugeEntries.push({ name: '001-minified-300kb.js', type: 'file', size: minifiedJs.length, mtime: nowSec - 11 })
  hugeEntries.push({ name: '002-worker-fail.ts', type: 'file', size: workerFailTs.length, mtime: nowSec - 12 })
  for (let i = 3; i < 4899; i++) {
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
    { name: 'forbidden-dir', type: 'dir', size: 4096, mtime: nowSec - 210 },
    { name: 'hidden-only-dir', type: 'dir', size: 4096, mtime: nowSec - 220 },
    { name: 'README.md', type: 'file', size: longMd.length, mtime: nowSec - 50 },
    { name: 'long-code.ts', type: 'file', size: longCode.length, mtime: nowSec - 60 },
    { name: 'big-85k.log', type: 'file', size: big85kLog.length, mtime: nowSec - 65 },
    { name: 'minified-300kb.js', type: 'file', size: minifiedJs.length, mtime: nowSec - 66 },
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
  const hiddenOnlyEntries = [
    { name: '.secret', type: 'file', size: 6, mtime: nowSec - 25 },
  ]

  let currentSettings = { theme: 'light', lang: 'en', scheme: 'corral-dark' }
  let currentCwd = '/srv/huge'
  let tailRequested = false
  let rootDelayMs = 0
  let tailDelayMs = 0
  let failWorker = false
  let forbiddenHits = 0
  let mkdirPaths = []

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
          if (typeof body.rootDelayMs === 'number') rootDelayMs = body.rootDelayMs
          if (typeof body.tailDelayMs === 'number') tailDelayMs = body.tailDelayMs
          if (typeof body.failWorker === 'boolean') failWorker = body.failWorker
          if (body.resetCounters) {
            forbiddenHits = 0
            mkdirPaths = []
          }
        } catch {
          // ignore
        }
        sendJson({ ok: true, tailRequested, forbiddenHits, mkdirPaths })
      })
      return
    }
    if (p === '/api/_test/state') {
      return sendJson({ tailRequested, forbiddenHits, mkdirPaths })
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
    if (p === '/api/sessions/sess-1/files/mkdir') {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => {
        try {
          const body = JSON.parse(Buffer.concat(chunks).toString('utf8'))
          mkdirPaths.push(body.path)
        } catch {
          // ignore
        }
        sendJson({ ok: true })
      })
      return
    }
    if (p === '/api/sessions/sess-1/files') {
      const dir = (url.searchParams.get('path') || '').replace(/\/\.$/, '')
      if (dir === '/root') {
        const respond = () => sendJson({ error: 'permission_denied', message: 'permission denied' }, 403)
        if (rootDelayMs > 0) setTimeout(respond, rootDelayMs)
        else respond()
        return
      }
      if (dir === '/srv/sample/forbidden-dir') {
        forbiddenHits++
        return sendJson({ error: 'permission_denied', message: 'permission denied' }, 403)
      }
      if (dir === '/srv/sample/hidden-only-dir') {
        return sendJson({ path: '/srv/sample/hidden-only-dir', entries: hiddenOnlyEntries, truncated: false })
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
      if (fp.endsWith('002-worker-fail.ts')) return sendJson({ path: fp, size: workerFailTs.length, text: workerFailTs, cut: false, tail: false })
      if (fp.endsWith('minified-300kb.js')) return sendJson({ path: fp, size: minifiedJs.length, text: minifiedJs, cut: false, tail: false })
      if (fp.endsWith('big-85k.log')) return sendJson({ path: fp, size: big85kLog.length, text: big85kLog, cut: false, tail: false })
      if (fp.endsWith('README.md')) return sendJson({ path: fp, size: longMd.length, text: longMd, cut: false, tail: false })
      if (fp.endsWith('long-code.ts')) return sendJson({ path: fp, size: longCode.length, text: longCode, cut: false, tail: false })
      if (fp.endsWith('diagram.svg')) return sendJson({ path: fp, size: svgDoc.length, text: svgDoc, cut: false, tail: false })
      if (fp.endsWith('app.log')) {
        const respond = () =>
          sendJson({
            path: fp,
            size: 5 << 20,
            text: tail ? 'tail line 99998\ntail line 99999\n' : 'head line 1\nhead line 2\n',
            cut: true,
            tail,
          })
        if (tail && tailDelayMs > 0) setTimeout(respond, tailDelayMs)
        else respond()
        return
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
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  console.log('[files-ux] stage 2: building web bundle for Chromium')
  const distDir = await appDist()
  console.log('[files-ux] stage 2: web bundle built')
  const indexHtml = readFileSync(join(distDir, 'index.html'))
  const srv = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    if (url.pathname.startsWith('/api/')) return handleMockApi(req, res, url)
    if (failWorker && /\/assets\/highlight\.worker-[^/]+\.js$/.test(url.pathname)) {
      res.writeHead(503, { 'Content-Type': 'text/plain; charset=utf-8' })
      res.end('worker unavailable')
      return
    }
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
    ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${userDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )
  let stderr = ''
  let ws = null
  try {
    const wsUrl = await new Promise((res, rej) => {
      const timer = setTimeout(() => rej(new Error('Chromium CDP timeout: ' + stderr)), 60000)
      proc.stderr.on('data', (c) => {
        stderr += c.toString()
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          res(m[1])
        }
      })
    })
    console.log('[files-ux] stage 3: connecting to Chromium CDP')
    ws = new WebSocket((await waitPageTarget(new URL(wsUrl).port)).webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error('WebSocket open timeout')), 15000)
      ws.addEventListener('open', () => { clearTimeout(t); res() }, { once: true })
      ws.addEventListener('error', (e) => { clearTimeout(t); rej(e) }, { once: true })
    })
    let nid = 1
    let currentStage = 'init'
    const stage = (name) => {
      currentStage = name
      console.log(`[files-ux] stage: ${name}`)
    }
    const pend = new Map()
    const rejectAllPending = (reason) => {
      for (const [id, entry] of pend) {
        clearTimeout(entry.timer)
        pend.delete(id)
        entry.rej(new Error(`CDP aborted (${reason}) during stage "${currentStage}"`))
      }
    }
    ws.addEventListener('close', () => rejectAllPending('ws closed'))
    ws.addEventListener('error', () => rejectAllPending('ws error'))
    proc.once('exit', (code, sig) => rejectAllPending(`chromium exited code=${code} sig=${sig}`))
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
      if (m.method === 'Runtime.exceptionThrown') {
        console.error(`[files-ux] browser exception (${currentStage}):`, JSON.stringify(m.params?.exceptionDetails))
      }
      if (m.method === 'Page.javascriptDialogOpening') {
        // Trusted CDP input (e.g. Input.dispatchKeyEvent in #5) activates user gesture,
        // so leaving /t/sess-1 triggers leaveGuard's beforeunload prompt; accept it so
        // subsequent test navigations never stall waiting on a headless modal dialog.
        ws.send(JSON.stringify({ id: nid++, method: 'Page.handleJavaScriptDialog', params: { accept: true } }))
      }
      if (m.id && pend.has(m.id)) {
        const { res, rej, timer } = pend.get(m.id)
        clearTimeout(timer)
        pend.delete(m.id)
        if (m.error) rej(new Error(m.error.message))
        else res(m.result)
      }
    })
    const cdp = (method, params = {}, timeoutMs = 20000) =>
      new Promise((res, rej) => {
        const id = nid++
        const timer = setTimeout(() => {
          pend.delete(id)
          rej(new Error(`CDP timeout after ${timeoutMs}ms: ${method} (stage="${currentStage}")`))
        }, timeoutMs)
        pend.set(id, { res, rej, timer })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expression, timeoutMs = 20000) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true }, timeoutMs)
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    // Upper bound only (returns as soon as expr is truthy); page loads on a loaded
    // machine (load ~28) took over 10 s and failed otherwise-passing runs.
    const waitFor = async (expr, label, timeoutMs = 30000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await evalJson(`Boolean(${expr})`, Math.min(timeoutMs, 10000))) return
        await new Promise((r) => setTimeout(r, 30))
      }
      throw new Error(`Timed out waiting for: ${label} (stage="${currentStage}")`)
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
      await waitViewportReady(evalJson, width, height, { mobile: touch })
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    const cpuThrottle = Number(process.env.CORRAL_TEST_CPU_THROTTLE || '0')
    const longTaskScale = Number.isFinite(cpuThrottle) && cpuThrottle > 1 ? cpuThrottle : 1
    if (Number.isFinite(cpuThrottle) && cpuThrottle > 1) {
      await cdp('Emulation.setCPUThrottlingRate', { rate: cpuThrottle })
    }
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

    const assertAllButtons44 = async (selector, label) => {
      const bad = await evalJson(`(() => {
        const root = document.querySelector(${JSON.stringify(selector)});
        if (!root) return [{ error: 'missing root' }];
        const out = [];
        for (const b of root.querySelectorAll('button')) {
          const r = b.getBoundingClientRect();
          if (r.width === 0 && r.height === 0) continue;
          const style = getComputedStyle(b);
          if (style.visibility === 'hidden' || style.display === 'none') continue;
          if (Math.round(r.width) < 44 || Math.round(r.height) < 44) {
            out.push({
              cls: b.className,
              label: b.getAttribute('aria-label') || b.textContent?.trim() || '',
              w: Math.round(r.width),
              h: Math.round(r.height),
            });
          }
        }
        return out;
      })()`)
      assert.deepEqual(bad, [], `#8 touch 44px sweep failed for ${label} (${selector}): ${JSON.stringify(bad)}`)
    }

    const sendCdpEnter = async () => {
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13, text: '\r' })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 })
    }

    // ------------------------------------------------------------------------
    // Test A: H2 (5000 items virtual list, ARIA setsize/posinset, filter debounce)
    //         + #3 (roving tabindex preserved across virtual scroll)
    //         + H1 / #2 (300 KB TS + 300 KB single-line JS Web Worker highlighting)
    //         + #6 (Worker load failure -> no cache, no main-thread fallback, recovers)
    // ------------------------------------------------------------------------
    stage('Test A: H2 5000-item virtual list')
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

    stage('Test A: #3 roving tabindex scroll-out/scroll-back')
    // #3: Scroll 5000-item list past focused row 0 -> focus must NOT drop to BODY (stays on
    // list container), visible window retains tabIndex=0, and scrolling back into view lets
    // arrow keys continue seamlessly from row 0.
    const r3Scroll = await evalJson(`(async () => {
      const list = document.querySelector('.files-list');
      list.querySelector('.files-entry').focus();
      list.scrollTop = 10000;
      list.dispatchEvent(new Event('scroll'));
      await new Promise(r => setTimeout(r, 120));
      const activeTag = document.activeElement?.tagName;
      const activeInList = list.contains(document.activeElement);
      const tabbableAfterFocusScroll = list.querySelectorAll('[tabindex="0"]').length;

      // Scroll back to top -> parked focus restores onto row 0 and ArrowDown moves to dir-0001!
      list.scrollTop = 0;
      list.dispatchEvent(new Event('scroll'));
      await new Promise(r => setTimeout(r, 120));
      const restoredName = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      document.activeElement?.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
      await new Promise(r => setTimeout(r, 60));
      const afterArrowDown = document.activeElement?.closest('.files-row')?.getAttribute('data-name');

      // Move focus to filter input and scroll again: must keep a visible tabIndex=0 WITHOUT stealing focus!
      const input = document.querySelector('.files-filter-box input');
      input.focus();
      list.scrollTop = 25000;
      list.dispatchEvent(new Event('scroll'));
      await new Promise(r => setTimeout(r, 120));
      const stillOnInput = document.activeElement === input;
      const tabbableAfterBgScroll = list.querySelectorAll('[tabindex="0"]').length;
      list.scrollTop = 0;
      list.dispatchEvent(new Event('scroll'));
      await new Promise(r => setTimeout(r, 80));
      const stillOnInputAfterReturn = document.activeElement === input;
      return {
        activeTag,
        activeInList,
        tabbableAfterFocusScroll,
        restoredName,
        afterArrowDown,
        stillOnInput,
        stillOnInputAfterReturn,
        tabbableAfterBgScroll,
      };
    })()`)
    assert.equal(r3Scroll.activeInList, true, `#3: scrolling focused row out of virtual window must not drop focus to ${r3Scroll.activeTag}`)
    assert.equal(r3Scroll.tabbableAfterFocusScroll, 1, '#3: scrolled virtual window must keep 1 visible tabIndex=0')
    assert.equal(r3Scroll.restoredName, 'dir-0000', `#3: scrolling back to top must restore focus to dir-0000 (got ${r3Scroll.restoredName})`)
    assert.equal(r3Scroll.afterArrowDown, 'dir-0001', `#3: ArrowDown after scrolling back must move to dir-0001 (got ${r3Scroll.afterArrowDown})`)
    assert.equal(r3Scroll.stillOnInput, true, '#3: background scroll must NOT steal focus from filter input')
    assert.equal(r3Scroll.stillOnInputAfterReturn, true, '#3: returning scroll must NOT steal focus from filter input')
    assert.equal(r3Scroll.tabbableAfterBgScroll, 1, '#3: virtual window must keep 1 visible tabIndex=0 even while focus is elsewhere')

    stage('Test A: H2 filter debounce')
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
      const filterDeadline = performance.now() + 5000;
      while (performance.now() < filterDeadline) {
        const curSize = document.querySelector('.files-dialog .files-row')?.getAttribute('aria-setsize');
        if (curSize && curSize !== '5000') break;
        await new Promise(r => setTimeout(r, 25));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const tasks = window.__longTasks.slice(before);
      const firstRow = document.querySelector('.files-dialog .files-row');
      return {
        maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0),
        setSize: firstRow?.getAttribute('aria-setsize'),
      };
    })()`)
    assert.ok(h2Filter.maxLongTask < 350 * longTaskScale, `H2 filter max long task too high: ${h2Filter.maxLongTask}ms`)
    assert.equal(h2Filter.setSize, '245', `H2 filter expected 245 matches, got ${h2Filter.setSize}`)

    stage('Test A: H1 300KB TS Worker highlight')
    // H1: Open 300 KB TypeScript file and verify virtualised Web Worker highlighting & non-blocking main thread
    const h1 = await evalJson(`(async () => {
      const waitFrames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const input = document.querySelector('.files-filter-box input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(input, '000-big-300kb.ts');
      input.dispatchEvent(new Event('input', { bubbles: true }));
      const filterDeadline = performance.now() + 8000;
      let btn = null;
      while (performance.now() < filterDeadline) {
        btn = document.querySelector('.files-dialog [data-name="000-big-300kb.ts"] .files-entry');
        if (btn) break;
        await new Promise(r => setTimeout(r, 25));
      }
      if (!btn) return { missingEntry: true };
      const before = window.__longTasks.length;
      btn.click();
      const deadline = performance.now() + 12000;
      let highlightState = null;
      while (performance.now() < deadline) {
        const pre = document.querySelector('.text-preview-text');
        const st = pre?.getAttribute('data-highlight-state');
        if (st && st !== 'pending') {
          highlightState = st;
          break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const tasks = window.__longTasks.slice(before);
      const box = document.querySelector('.text-preview');
      const topSpans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      const beforeFirstNum = (document.querySelector('.text-preview-nums')?.textContent || '').trim().split('\\n')[0];
      box.scrollTop = 30000;
      box.dispatchEvent(new Event('scroll'));
      const scrollDeadline = performance.now() + 5000;
      while (performance.now() < scrollDeadline) {
        const curFirstNum = (document.querySelector('.text-preview-nums')?.textContent || '').trim().split('\\n')[0];
        if (curFirstNum && curFirstNum !== beforeFirstNum) break;
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const deepSpans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      const previewBg = getComputedStyle(box).backgroundColor;
      const headBg = getComputedStyle(document.querySelector('.text-preview-dialog .dlg-head')).backgroundColor;
      const dlgBg = getComputedStyle(document.querySelector('.text-preview-dialog')).backgroundColor;
      return {
        highlightState,
        spans: topSpans,
        deepSpans,
        maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0),
        previewBg,
        headBg,
        dlgBg,
      };
    })()`)
    assert.equal(h1.highlightState, 'ready', `H1: 300 KB TS highlight must reach ready state (got ${JSON.stringify(h1)})`)
    assert.ok(h1.spans > 200 && h1.spans < 5000, `H1: 300 KB TS visible chunk must be highlighted and bounded (got ${h1.spans} spans)`)
    assert.ok(h1.deepSpans > 200, `H1: scrolling down 300 KB TS must highlight deeper chunks (got ${h1.deepSpans} spans)`)
    assert.ok(h1.maxLongTask < 500 * longTaskScale, `H1: 300 KB highlighting must not block main thread (got ${h1.maxLongTask}ms)`)
    // M3: Light UI + Dark Terminal -> preview body must ALSO be dark (matching dark dialog)!
    assert.equal(h1.previewBg, 'rgb(15, 17, 21)', `M3: preview body under light UI + dark terminal must be dark, got ${h1.previewBg}`)
    assert.equal(h1.dlgBg, 'rgb(26, 29, 35)', `M3: dialog shell under dark terminal must be dark, got ${h1.dlgBg}`)

    // Close preview
    await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, 'preview closed')

    stage('Test A: #2 300KB single-line JS desktop')
    // #2: 300 KB single-line minified JS (desktop unwrapped) -> horizontal token windowing, < 100ms long task
    const r2SingleDesktop = await evalJson(`(async () => {
      const waitFrames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const input = document.querySelector('.files-filter-box input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(input, '001-minified-300kb.js');
      input.dispatchEvent(new Event('input', { bubbles: true }));
      const filterDeadline = performance.now() + 8000;
      let btn = null;
      while (performance.now() < filterDeadline) {
        btn = document.querySelector('.files-dialog [data-name="001-minified-300kb.js"] .files-entry');
        if (btn) break;
        await new Promise(r => setTimeout(r, 25));
      }
      if (!btn) return { missingEntry: true };
      const before = window.__longTasks.length;
      btn.click();
      const deadline = performance.now() + 12000;
      let highlightState = null;
      while (performance.now() < deadline) {
        const pre = document.querySelector('.text-preview-text');
        const st = pre?.getAttribute('data-highlight-state');
        if (st && st !== 'pending') {
          highlightState = st;
          break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const spans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      const box = document.querySelector('.text-preview');
      box.scrollLeft = 40000;
      box.dispatchEvent(new Event('scroll'));
      const scrollDeadline = performance.now() + 5000;
      while (performance.now() < scrollDeadline) {
        const firstChild = document.querySelector('.text-preview-chunk')?.firstElementChild;
        if (firstChild && firstChild.classList.contains('text-preview-hspacer')) break;
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const spansAfterScroll = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      const tasks = window.__longTasks.slice(before);
      document.querySelector('.text-preview-dialog .dlg-close').click();
      return { highlightState, spans, spansAfterScroll, maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0) };
    })()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, '#2 desktop preview closed')
    assert.equal(r2SingleDesktop.highlightState, 'ready', `#2: 300 KB single-line JS highlight must reach ready state (got ${JSON.stringify(r2SingleDesktop)})`)
    assert.ok(r2SingleDesktop.spans > 50 && r2SingleDesktop.spans < 5000, `#2: 300 KB single-line JS must window highlighted spans (got ${r2SingleDesktop.spans})`)
    assert.ok(r2SingleDesktop.spansAfterScroll > 50 && r2SingleDesktop.spansAfterScroll < 5000, `#2: scrolling horizontally must keep bounded highlights (got ${r2SingleDesktop.spansAfterScroll})`)
    assert.ok(r2SingleDesktop.maxLongTask < 100 * longTaskScale, `#2: 300 KB single-line JS max long task must be < ${100 * longTaskScale}ms (got ${r2SingleDesktop.maxLongTask}ms)`)

    stage('Test A: #6 Worker HTTP 503 failure and backoff recovery')
    // #6: Worker script HTTP 503 failure -> stays plain text (no main-thread fallback, not cached),
    // recovers cleanly after backoff once Worker asset becomes available again.
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ failWorker: true }),
    })
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('.files-dialog .files-row')`, '#6 fresh page for worker failure test')
    const r6Fail = await evalJson(`(async () => {
      const waitFrames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const input = document.querySelector('.files-filter-box input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(input, '002-worker-fail.ts');
      input.dispatchEvent(new Event('input', { bubbles: true }));
      const filterDeadline = performance.now() + 8000;
      let btn = null;
      while (performance.now() < filterDeadline) {
        btn = document.querySelector('.files-dialog [data-name="002-worker-fail.ts"] .files-entry');
        if (btn) break;
        await new Promise(r => setTimeout(r, 25));
      }
      if (!btn) return { missingEntry: true };
      const before = window.__longTasks.length;
      btn.click();
      const deadline = performance.now() + 8000;
      let highlightState = null;
      while (performance.now() < deadline) {
        const pre = document.querySelector('.text-preview-text');
        const st = pre?.getAttribute('data-highlight-state');
        if (st && st !== 'pending') {
          highlightState = st;
          break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const spans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      const tasks = window.__longTasks.slice(before);
      document.querySelector('.text-preview-dialog .dlg-close').click();
      return { highlightState, spans, maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0) };
    })()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, '#6 fail preview closed')
    assert.equal(r6Fail.highlightState, 'failed', `#6: failed Worker highlight must report failed state (got ${JSON.stringify(r6Fail)})`)
    assert.equal(r6Fail.spans, 0, '#6: large file must stay plain text (no main-thread fallback) when Worker fails to load')
    assert.ok(r6Fail.maxLongTask < 100 * longTaskScale, `#6: failed Worker load must not freeze main thread (got ${r6Fail.maxLongTask}ms)`)

    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ failWorker: false }),
    })
    await new Promise((r) => setTimeout(r, 1700)) // wait past 1500ms initial backoff
    const r6Recover = await evalJson(`(async () => {
      const waitFrames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      document.querySelector('.files-dialog [data-name="002-worker-fail.ts"] .files-entry').click();
      const deadline = performance.now() + 12000;
      let highlightState = null;
      while (performance.now() < deadline) {
        const pre = document.querySelector('.text-preview-text');
        const st = pre?.getAttribute('data-highlight-state');
        if (st && st !== 'pending') {
          highlightState = st;
          break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const spans = document.querySelectorAll('.text-preview-text span[class*="hljs"]').length;
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      return { highlightState, spans };
    })()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, '#6 recover preview closed')
    assert.equal(r6Recover.highlightState, 'ready', `#6: recovered Worker highlight must reach ready state (got ${JSON.stringify(r6Recover)})`)
    assert.ok(r6Recover.spans > 200, `#6: Worker must recover after backoff and highlight the previously failed file (got ${r6Recover.spans} spans)`)

    // ------------------------------------------------------------------------
    // Test B: Sample directory — M1 (desktop vs touch), M4 (open fail),
    //         M7 (picture gallery + size + dims), L1 (keyboard nav),
    //         L4 (not_text no retry + size), O2 (tail jump), O7 (SVG default)
    // ------------------------------------------------------------------------
    stage('Test B: L1 keyboard nav + #3 Enter folder focus')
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
      const waitCond = async (fn, ms = 5000) => {
        const end = performance.now() + ms;
        while (performance.now() < end) {
          if (fn()) return true;
          await new Promise(r => setTimeout(r, 25));
        }
        return Boolean(fn());
      };
      // ArrowDown -> beta-dir
      sendKey('ArrowDown');
      await waitCond(() => document.activeElement?.closest('.files-row')?.getAttribute('data-name') === 'beta-dir');
      const afterDown = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // ArrowUp -> alpha-dir
      sendKey('ArrowUp');
      await waitCond(() => document.activeElement?.closest('.files-row')?.getAttribute('data-name') === 'alpha-dir');
      const afterUp = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // ArrowRight -> expand alpha-dir
      sendKey('ArrowRight');
      const nestedExists = await waitCond(() => !!list.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]'));
      // ArrowLeft -> collapse alpha-dir
      sendKey('ArrowLeft');
      await waitCond(() => !list.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]'));
      const nestedAfterCollapse = !!list.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]');
      // First-letter 'r' -> README.md
      sendKey('r');
      await waitCond(() => document.activeElement?.closest('.files-row')?.getAttribute('data-name') === 'README.md');
      const afterR = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      // Shift+F10 -> opens row menu
      sendKey('F10', { shiftKey: true });
      const menuOpen = await waitCond(() => !!document.querySelector('[role="menu"]'));
      const menuItems = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      // Escape closes menu
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
      await waitCond(() => !document.querySelector('[role="menu"]'));
      return { afterDown, afterUp, nestedExists, nestedAfterCollapse, afterR, menuOpen, menuItems };
    })()`)
    assert.equal(l1.afterDown, 'beta-dir', 'L1: ArrowDown must move to next row')
    assert.equal(l1.afterUp, 'alpha-dir', 'L1: ArrowUp must move to previous row')
    assert.equal(l1.nestedExists, true, 'L1: ArrowRight must expand folder')
    assert.equal(l1.nestedAfterCollapse, false, 'L1: ArrowLeft must collapse folder')
    assert.equal(l1.afterR, 'README.md', 'L1: pressing r must jump to README.md')
    assert.equal(l1.menuOpen, true, 'L1: Shift+F10 must open row action menu')
    assert.ok(l1.menuItems.some((s) => /Insert path in terminal/i.test(s)), `Terminal dialog must say Insert path in terminal: ${JSON.stringify(l1.menuItems)}`)

    // #3: Pressing Enter on a folder moves focus into the new directory's first row (NOT BODY)
    const r3Enter = await evalJson(`(async () => {
      const btn = document.querySelector('[data-name="alpha-dir"] .files-entry');
      btn.focus();
      btn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('[data-name="nested.txt"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      await new Promise(r => setTimeout(r, 80));
      const activeTag = document.activeElement?.tagName;
      const activeRowName = document.activeElement?.closest('.files-row')?.getAttribute('data-name');
      document.querySelector('button[aria-label="Up one level"]').click();
      while (performance.now() < deadline) {
        if (document.querySelector('[data-name="alpha-dir"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      return { activeTag, activeRowName };
    })()`)
    assert.equal(r3Enter.activeRowName, 'nested.txt', `#3: Enter into folder must focus first entry nested.txt (got tag=${r3Enter.activeTag} row=${r3Enter.activeRowName})`)

    stage('Test B: #5 inline note button Enter')
    // #5: Inline note buttons ("Retry" on failed subfolder, "Show hidden") must handle Enter normally
    // without the list keyboard handler intercepting them.
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ resetCounters: true }),
    })
    await waitFor(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn')`, 'forbidden-dir expand button')
    await evalJson(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn').click()`)
    await waitFor(`document.querySelector('.files-tree-note .link-btn')`, '#5 forbidden-dir inline Retry button')
    const hitsBeforeRetry = (await (await fetch(`${baseUrl}/api/_test/state`)).json()).forbiddenHits
    await evalJson(`document.querySelector('.files-tree-note .link-btn').focus()`)
    await sendCdpEnter()
    let hitsAfterRetry = hitsBeforeRetry
    for (const retryDeadline = Date.now() + 5000; Date.now() < retryDeadline; ) {
      hitsAfterRetry = (await (await fetch(`${baseUrl}/api/_test/state`)).json()).forbiddenHits
      if (hitsAfterRetry > hitsBeforeRetry) break
      await new Promise((r) => setTimeout(r, 30))
    }
    const stayedInSample = await evalJson(`Boolean(document.querySelector('[data-name="alpha-dir"]'))`)
    assert.ok(hitsAfterRetry > hitsBeforeRetry, `#5: pressing Enter on inline Retry button must trigger subfolder retry (${hitsBeforeRetry} -> ${hitsAfterRetry})`)
    assert.equal(stayedInSample, true, '#5: Enter on inline Retry button must not navigate into another folder')
    await waitFor(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn')`, 'forbidden-dir expand button')
    await evalJson(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn').click()`)

    await evalJson(`document.querySelector('[data-name="hidden-only-dir"] .files-twisty-btn').click()`)
    await waitFor(`document.querySelector('.files-tree-note .link-btn')`, '#5 hidden-only-dir Show hidden button')
    await evalJson(`document.querySelector('.files-tree-note .link-btn').focus()`)
    await sendCdpEnter()
    await waitFor(`document.querySelector('[data-row-key="/srv/sample/hidden-only-dir/.secret"]')`, '#5 Enter on inline Show hidden reveals .secret')
    // Turn hidden back off and collapse
    await evalJson(`document.querySelector('button[aria-label="Show hidden files"]').click()`)
    await evalJson(`document.querySelector('[data-name="hidden-only-dir"] .files-twisty-btn').click()`)
    await new Promise((r) => setTimeout(r, 60))

    stage('Test B: M4 + #4 directory error & retry disables path ops')
    // M4 + #4: Navigate to /root (delayed 403) -> error includes /root, upload & mkdir disabled;
    // clicking Retry keeps mkdir/upload/refresh disabled AND hides stale /srv/sample rows during retry!
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ rootDelayMs: 350, resetCounters: true }),
    })
    const m4 = await evalJson(`(async () => {
      document.querySelector('.crumb-edit').click();
      await new Promise(r => setTimeout(r, 40));
      const inp = document.querySelector('.files-path-edit input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, '/root');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
      document.querySelector('.files-path-edit button[type="submit"]').click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.files-body .inline-error-text')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const errText = document.querySelector('.files-body .inline-error-text')?.textContent || '';
      const uploadDisabled = document.querySelector('.files-upload')?.disabled;
      const mkdirDisabled = document.querySelector('button[aria-label="New folder"]')?.disabled;
      const retryBtn = [...document.querySelectorAll('.files-body .inline-error button')].find(b => /Retry/i.test(b.textContent || ''));
      retryBtn?.click();
      await new Promise(r => setTimeout(r, 80));
      const retryState = {
        uploadDisabled: document.querySelector('.files-upload')?.disabled,
        mkdirDisabled: document.querySelector('button[aria-label="New folder"]')?.disabled,
        refreshDisabled: document.querySelector('button[aria-label="Refresh"]')?.disabled,
        staleRowVisible: !!document.querySelector('[data-name="alpha-dir"]'),
      };
      // Wait for retry 403 to settle
      while (performance.now() < deadline) {
        if (document.querySelector('.files-body .inline-error-text')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const backBtn = [...document.querySelectorAll('.files-body .inline-error button')].find(b => /Back to previous/i.test(b.textContent || ''));
      const hasBack = !!backBtn;
      backBtn?.click();
      await new Promise(r => setTimeout(r, 80));
      const recovered = !!document.querySelector('[data-name="alpha-dir"]') && !document.querySelector('.files-upload')?.disabled;
      return { errText, uploadDisabled, mkdirDisabled, retryState, hasBack, recovered };
    })()`)
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ rootDelayMs: 0 }),
    })
    assert.ok(m4.errText.includes('/root'), `M4: error message must include failed path /root, got ${m4.errText}`)
    assert.equal(m4.uploadDisabled, true, 'M4: Upload must be disabled while directory error is shown')
    assert.equal(m4.mkdirDisabled, true, 'M4: New folder must be disabled while directory error is shown')
    assert.equal(m4.retryState.uploadDisabled, true, '#4: Upload must remain disabled during error retry')
    assert.equal(m4.retryState.mkdirDisabled, true, '#4: New folder must remain disabled during error retry')
    assert.equal(m4.retryState.refreshDisabled, true, '#4: Refresh must remain disabled during error retry')
    assert.equal(m4.retryState.staleRowVisible, false, '#4: stale previous directory listing must NOT flash during retry')
    assert.equal(m4.hasBack, true, 'M4: must offer Back to previous folder button')
    assert.equal(m4.recovered, true, 'M4: clicking Back to previous folder must restore listing and re-enable upload')

    stage('Test B: M7 picture gallery, O7 SVG, L4 binary, O2+#7 tail switch')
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
      const nextDeadline = performance.now() + 5000;
      while (performance.now() < nextDeadline) {
        if (document.querySelector('.picture-dialog .dlg-title')?.textContent === 'shot-2.png') break;
        await new Promise(r => setTimeout(r, 25));
      }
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

    // O2 + #7: Large > 1 MB cut file -> Jump to end keeps head banner + loading button until tail=1
    // returns, then switches banner AND body atomically!
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ tailDelayMs: 350 }),
    })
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
      await new Promise(r => setTimeout(r, 80));
      // Mid-flight snapshot (#7): body is still head, banner MUST still be bottom head banner with disabled Loading button!
      const inflight = {
        text: document.querySelector('.text-preview-text')?.textContent || '',
        hasEndBanner: !!document.querySelector('.text-preview-cut.is-end'),
        hasTopBanner: !!document.querySelector('.text-preview-cut:not(.is-end)'),
        btnDisabled: !!document.querySelector('.text-preview-cut-act')?.disabled,
        btnBusy: document.querySelector('.text-preview-cut-act')?.getAttribute('aria-busy'),
        btnText: document.querySelector('.text-preview-cut-act')?.textContent || '',
      };
      const d2 = performance.now() + 5000;
      while (performance.now() < d2) {
        const t = document.querySelector('.text-preview-text')?.textContent || '';
        if (t.includes('tail line 99999')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const afterText = document.querySelector('.text-preview-text')?.textContent || '';
      const hasTopAfter = !!document.querySelector('.text-preview-cut:not(.is-end)');
      const backBtnLabel = document.querySelector('.text-preview-cut-act')?.textContent || '';
      const backBtnDisabled = !!document.querySelector('.text-preview-cut-act')?.disabled;
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 50));
      return { beforeText, inflight, afterText, hasTopAfter, backBtnLabel, backBtnDisabled };
    })()`)
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ tailDelayMs: 0 }),
    })
    assert.ok(o2.beforeText.includes('head line 1'), 'O2: initial view shows head')
    assert.ok(o2.inflight.text.includes('head line 1'), '#7: head text must remain visible while tail=1 is in flight')
    assert.equal(o2.inflight.hasEndBanner, true, '#7: bottom head banner must stay visible while tail=1 is in flight')
    assert.equal(o2.inflight.hasTopBanner, false, '#7: top tail banner must NOT appear before tail=1 responds')
    assert.equal(o2.inflight.btnDisabled, true, '#7: toggle button must be disabled while tail=1 is in flight')
    assert.equal(o2.inflight.btnBusy, 'true', '#7: toggle button must set aria-busy while tail=1 is in flight')
    assert.match(o2.inflight.btnText, /Loading|加载/i, '#7: toggle button must show loading state while in flight')
    assert.ok(o2.afterText.includes('tail line 99999'), 'O2: clicking Jump to end must fetch tail=1')
    assert.equal(o2.hasTopAfter, true, '#7: top tail banner appears once tail=1 resolves')
    assert.equal(o2.backBtnDisabled, false)
    assert.match(o2.backBtnLabel, /Back to start|回到开头/i)
    const serverState = await (await fetch(`${baseUrl}/api/_test/state`)).json()
    assert.equal(serverState.tailRequested, true, 'O2: server must have received tail=1 request')

    // ------------------------------------------------------------------------
    // Test C: M1 (Touch tap enters folder, twisty button >= 44px expands inline)
    //         + M2 (Phone default wrap ON, Markdown no horizontal overflow)
    //         + M6 (44px touch buttons & breadcrumb '/')
    //         + L3 (Tablet portrait 820x1180 taller FilesDialog)
    // ------------------------------------------------------------------------
    stage('Test C: Tablet 820 touch + #8 44px sweep')
    await setViewport(820, 1180, true)
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('[data-name="alpha-dir"]')`, 'tablet sample dir mounted')
    await waitViewportReady(evalJson, 820, 1180, { mobile: true })
    const tabletMetrics = await waitGeometryStable(
      evalJson,
      `(() => {
        const dlg = document.querySelector('.dialog.files-dialog');
        const rootCrumb = document.querySelector('.files-crumbs > .crumb');
        const twisty = document.querySelector('[data-name="alpha-dir"] .files-twisty-btn');
        const more = document.querySelector('[data-name="alpha-dir"] .files-more');
        if (!dlg || !rootCrumb || !twisty || !more) return null;
        const r = dlg.getBoundingClientRect();
        const cr = rootCrumb.getBoundingClientRect();
        const tr = twisty.getBoundingClientRect();
        const mr = more.getBoundingClientRect();
        return { dlgTop: Math.round(r.top), dlgH: Math.round(r.height), crumbW: Math.round(cr.width), crumbH: Math.round(cr.height), twistyW: Math.round(tr.width), twistyH: Math.round(tr.height), moreW: Math.round(mr.width), moreH: Math.round(mr.height) };
      })()`,
      'tablet 820 FilesDialog geometry',
    )
    assert.ok(tabletMetrics.dlgH > 750, `L3: tablet portrait FilesDialog must be taller than 680px (got ${tabletMetrics.dlgH}px)`)
    assert.ok(tabletMetrics.crumbW >= 44 && tabletMetrics.crumbH >= 44, `M6: root '/' crumb must be >= 44x44 on touch (got ${tabletMetrics.crumbW}x${tabletMetrics.crumbH})`)
    assert.ok(tabletMetrics.twistyW >= 44 && tabletMetrics.twistyH >= 44, `M1: twisty button must be >= 44x44 on touch (got ${tabletMetrics.twistyW}x${tabletMetrics.twistyH})`)
    assert.ok(tabletMetrics.moreW >= 44 && tabletMetrics.moreH >= 44, `M6: row ⋯ button must be >= 44x44 on touch (got ${tabletMetrics.moreW}x${tabletMetrics.moreH})`)
    await assertAllButtons44('.files-dialog', 'tablet-820 files-dialog')

    // #8: Picture dialog prev/next arrows and ALL visible buttons >= 44x44 on touch (tablet + phone)
    await evalJson(`document.querySelector('[data-name="shot-2.png"] .files-entry').click()`)
    await waitFor(`document.querySelector('.picture-step.is-prev') && document.querySelector('.picture-step.is-next')`, '#8 tablet picture dialog prev+next')
    await assertAllButtons44('.picture-dialog', 'tablet-820 picture-dialog')
    await evalJson(`document.querySelector('.picture-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.picture-dialog')`, 'tablet picture closed')

    stage('Test C: Phone 390 touch + #8 44px sweep + #1 85k log + #2 single-line wrap + M1/M2')
    // Phone 390x844 touch: M1 twisty expands inline, folder tap enters directly; M2 wrap default ON & MD no overflow
    await setViewport(390, 844, true)
    await evalJson(`localStorage.removeItem('corral.preview.wrap')`)
    await cdp('Page.navigate', { url: `${baseUrl}/t/sess-1?files=1` })
    await waitFor(`document.querySelector('[data-name="alpha-dir"]')`, 'phone sample dir mounted')
    await waitViewportReady(evalJson, 390, 844, { mobile: true })
    await waitGeometryStable(
      evalJson,
      `(() => {
        const dlg = document.querySelector('.dialog.files-dialog');
        if (!dlg) return null;
        const r = dlg.getBoundingClientRect();
        return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) };
      })()`,
      'phone 390 FilesDialog geometry',
    )
    await assertAllButtons44('.files-dialog', 'phone-390 files-dialog')

    // #8: Check picture prev/next + expanded inline Retry + cut banner + binary error buttons on 390px touch!
    await evalJson(`document.querySelector('[data-name="shot-2.png"] .files-entry').click()`)
    await waitFor(`document.querySelector('.picture-step.is-prev') && document.querySelector('.picture-step.is-next')`, '#8 phone picture dialog prev+next')
    await assertAllButtons44('.picture-dialog', 'phone-390 picture-dialog')
    await evalJson(`document.querySelector('.picture-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.picture-dialog')`, 'phone picture closed')

    await waitFor(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn')`, 'forbidden-dir expand button')
    await evalJson(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn').click()`)
    await waitFor(`document.querySelector('.files-tree-note .link-btn')`, '#8 phone inline Retry note')
    await assertAllButtons44('.files-dialog', 'phone-390 files-dialog with inline error note')
    await waitFor(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn')`, 'forbidden-dir expand button')
    await evalJson(`document.querySelector('[data-name="forbidden-dir"] .files-twisty-btn').click()`)

    await evalJson(`document.querySelector('[data-name="app.log"] .files-entry').click()`)
    await waitFor(`document.querySelector('.text-preview-cut-act')`, '#8 phone cut banner')
    await assertAllButtons44('.text-preview-dialog', 'phone-390 text-preview-dialog with cut banner')
    await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, 'phone app.log closed')

    await evalJson(`document.querySelector('[data-name="mystery-binary"] .files-entry').click()`)
    await waitFor(`document.querySelector('.text-preview .picture-note[role="alert"]')`, '#8 phone binary alert')
    await assertAllButtons44('.text-preview-dialog', 'phone-390 text-preview-dialog binary alert')
    await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, 'phone binary closed')

    // #1: 85,000-line ~1 MB log on 390px phone (wrap ON) -> virtualised DOM, < 100ms longest task!
    const r1PhoneLog = await evalJson(`(async () => {
      const before = window.__longTasks.length;
      document.querySelector('[data-name="big-85k.log"] .files-entry').click();
      const deadline = performance.now() + 8000;
      while (performance.now() < deadline) {
        if (document.querySelector('.text-preview-wline')) break;
        await new Promise(r => setTimeout(r, 25));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const dlg = document.querySelector('.text-preview-dialog');
      const box = document.querySelector('.text-preview');
      const domNodes = dlg.querySelectorAll('*').length;
      const wlines = dlg.querySelectorAll('.text-preview-wline').length;
      const tasks = window.__longTasks.slice(before);
      // Scroll halfway down and confirm deep lines (> 10000) mount smoothly!
      box.scrollTop = Math.floor(box.scrollHeight / 2);
      box.dispatchEvent(new Event('scroll'));
      const deepDeadline = performance.now() + 5000;
      while (performance.now() < deepDeadline) {
        const firstNum = Number(dlg.querySelector('.text-preview-wnum')?.textContent);
        if (Number.isFinite(firstNum) && firstNum > 100) break;
        await new Promise(r => setTimeout(r, 25));
      }
      await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const nums = [...dlg.querySelectorAll('.text-preview-wnum')].map(el => Number(el.textContent));
      const maxNum = nums.reduce((m, n) => Math.max(m, Number.isFinite(n) ? n : 0), 0);
      dlg.querySelector('.dlg-close')?.click();
      return { domNodes, wlines, maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0), maxNum };
    })()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, '#1 phone log preview closed')
    assert.ok(r1PhoneLog.domNodes < 3000, `#1: 85k-line log on phone must virtualise DOM (got ${r1PhoneLog.domNodes} nodes)`)
    assert.ok(r1PhoneLog.wlines > 20 && r1PhoneLog.wlines < 500, `#1: 85k-line log must mount bounded wrapped lines (got ${r1PhoneLog.wlines})`)
    assert.ok(r1PhoneLog.maxLongTask < 100 * longTaskScale, `#1: 85k-line log on phone max long task must be < ${100 * longTaskScale}ms (got ${r1PhoneLog.maxLongTask}ms)`)
    assert.ok(r1PhoneLog.maxNum > 10000, `#1: scrolling 85k-line log must render deep lines (max line num=${r1PhoneLog.maxNum})`)

    // #2 (phone wrap ON): 300 KB single-line minified JS splits into 2000-char virtual segments, < 100ms long task!
    const r2SinglePhone = await evalJson(`(async () => {
      const waitFrames = () => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
      const before = window.__longTasks.length;
      document.querySelector('[data-name="minified-300kb.js"] .files-entry').click();
      const deadline = performance.now() + 12000;
      let highlightState = null;
      while (performance.now() < deadline) {
        const chunk = document.querySelector('.text-preview-wchunk');
        const st = chunk?.getAttribute('data-highlight-state');
        if (st && st !== 'pending') {
          highlightState = st;
          break;
        }
        await new Promise(r => setTimeout(r, 25));
      }
      await waitFrames();
      const wlines = document.querySelectorAll('.text-preview-wline').length;
      const spans = document.querySelectorAll('.text-preview-wtext span[class*="hljs"]').length;
      const tasks = window.__longTasks.slice(before);
      document.querySelector('.text-preview-dialog .dlg-close')?.click();
      return { highlightState, wlines, spans, maxLongTask: tasks.reduce((m, x) => Math.max(m, x.dur), 0) };
    })()`)
    await waitFor(`!document.querySelector('.text-preview-dialog')`, '#2 phone wrap preview closed')
    assert.equal(r2SinglePhone.highlightState, 'ready', `#2 phone wrap: highlight must reach ready state (got ${JSON.stringify(r2SinglePhone)})`)
    assert.ok(r2SinglePhone.wlines > 0 && r2SinglePhone.wlines < 50, `#2 phone wrap: single-line 300 KB JS must mount bounded segments (got ${r2SinglePhone.wlines})`)
    assert.ok(r2SinglePhone.spans > 50 && r2SinglePhone.spans < 5000, `#2 phone wrap: single-line 300 KB JS must highlight bounded spans (got ${r2SinglePhone.spans})`)
    assert.ok(r2SinglePhone.maxLongTask < 100 * longTaskScale, `#2 phone wrap: max long task must be < ${100 * longTaskScale}ms (got ${r2SinglePhone.maxLongTask}ms)`)

    const m1Touch = await evalJson(`(async () => {
      // Tap twisty button -> expands inline, stays in /srv/sample
      document.querySelector('[data-name="alpha-dir"] .files-twisty-btn').click();
      const expandDeadline = performance.now() + 5000;
      while (performance.now() < expandDeadline) {
        if (document.querySelector('[data-row-key="/srv/sample/alpha-dir/nested.txt"]')) break;
        await new Promise(r => setTimeout(r, 25));
      }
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
    // Test D: O6 (Phone Mobile Workspace Sheet -> Files) + L2 (Insert path in input)
    // ------------------------------------------------------------------------
    stage('Test D: O6 phone conversation Workspace Sheet->Files + L2 composer label')
    await fetch(`${baseUrl}/api/_test/config`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ theme: 'light', lang: 'zh-CN', scheme: 'corral-light', cwd: '/srv/sample' }),
    })
    await evalJson(`localStorage.clear()`)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-1` })
    await waitFor(`location.pathname === '/agents' && Boolean(document.querySelector('.convo-bar-wbsheet-btn'))`, 'phone conversation workspace sheet button mounted')
    await new Promise((r) => setTimeout(r, 250))
    const o6l2 = await evalJson(`(async () => {
      const moreBtn0 = document.querySelector('.convo-bar-more');
      let moreMenuHasFiles = false;
      if (moreBtn0) {
        moreBtn0.click();
        const menu1Deadline = performance.now() + 3000;
        while (performance.now() < menu1Deadline) {
          if (document.querySelector('[role="menuitem"]')) break;
          await new Promise(r => setTimeout(r, 25));
        }
        const allMoreMenu = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
        moreMenuHasFiles = allMoreMenu.some(s => /^(文件|Files)$/.test(s));
        document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
        await new Promise(r => setTimeout(r, 100));
      }
      const wbBtn = document.querySelector('.convo-bar-wbsheet-btn');
      if (!wbBtn) return { hasFilesEntry: false, missingWbSheetBtn: true, moreMenuHasFiles, url: location.href, rowItems: [] };
      wbBtn.click();
      const sheetDeadline = performance.now() + 5000;
      while (performance.now() < sheetDeadline) {
        if (document.querySelector('.mobile-wb-sheet [data-wb-tab="files"]')) break;
        await new Promise(r => setTimeout(r, 25));
      }
      const filesTab = document.querySelector('.mobile-wb-sheet [data-wb-tab="files"]');
      const hasFilesEntry = !!filesTab && !filesTab.disabled;
      filesTab?.click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.files-dialog [data-name="README.md"]')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const sheetStillOpen = Boolean(document.querySelector('.mobile-wb-sheet'));
      const moreBtn = document.querySelector('.files-dialog [data-name="README.md"] .files-more');
      if (!moreBtn) return { hasFilesEntry, moreMenuHasFiles, sheetStillOpen, noMoreBtn: true, rowItems: [] };
      moreBtn.click();
      const menu2Deadline = performance.now() + 5000;
      while (performance.now() < menu2Deadline) {
        if (document.querySelector('[role="menuitem"]')) break;
        await new Promise(r => setTimeout(r, 25));
      }
      const rowItems = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      return { hasFilesEntry, moreMenuHasFiles, sheetStillOpen, rowItems };
    })()`)
    assert.equal(o6l2.moreMenuHasFiles, false, `O6: phone More menu must not duplicate Files once Workspace Sheet is present (got ${JSON.stringify(o6l2)})`)
    assert.equal(o6l2.hasFilesEntry, true, `O6: phone Mobile Workspace Sheet must expose Files tab (got ${JSON.stringify(o6l2)})`)
    assert.equal(o6l2.sheetStillOpen, false, `O6: Mobile Workspace Sheet must close cleanly when handing off to FilesDialog`)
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
    stage('Test E: End key virtual scroll to item #5000')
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
    await new Promise((r) => {
      if (proc.exitCode !== null || proc.killed) {
        setTimeout(r, 100)
        return
      }
      proc.once('exit', () => setTimeout(r, 50))
      setTimeout(r, 500)
    })
    srv.closeAllConnections?.()
    srv.close()
    try { rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 50 }) } catch {}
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
