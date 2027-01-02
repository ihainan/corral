import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const shotsDir = process.argv.slice(2).find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
if (shotsDir) mkdirSync(shotsDir, { recursive: true })
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit & source invariants for Batch 1
// ============================================================================
{
  console.log('[mwb-b1] stage 1: unit & source invariants')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const sheetSrc = readSrc('../src/terminal/MobileWorkspaceSheet.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')
  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')

  // Extract and unit-test selectRecentPickerRows from Conversation.tsx
  const fnMatch = convoSrc.match(/export function selectRecentPickerRows\([\s\S]*?\n\}/)
  assert.ok(fnMatch, 'Conversation.tsx must export selectRecentPickerRows')
  const stub = `const recentConvoVisitedAt = new Map()\n${fnMatch[0]}`
  const { selectRecentPickerRows } = await import(toDataUrl(transpile(stub)))

  const sampleRows = [
    { key: 'cur', title: 'Current', status: 'working', current: true, since: 5000 },
    { key: 'exited', title: 'Old', status: 'idle', current: false, exited: true, since: 9000 },
    { key: 'p1', title: 'Peer Idle', status: 'idle', current: false, since: 1000 },
    { key: 'p2', title: 'Peer Working', status: 'working', current: false, since: 2000 },
    { key: 'p3', title: 'Peer Blocked', status: 'blocked', current: false, since: 1500 },
    { key: 'p4', title: 'Peer Done', status: 'done', current: false, since: 3000 },
    { key: 'p5', title: 'Peer Older', status: 'idle', current: false, since: 500 },
  ]
  const visited = new Map([['p1', 8000]])
  const picked = selectRecentPickerRows(sampleRows, visited, 4)
  assert.deepEqual(
    picked.map((r) => r.key),
    ['p1', 'p3', 'p2', 'p4'],
    'selectRecentPickerRows must exclude current/exited, honor MRU visitedAt, prioritize blocked > working > done, and cap at 4',
  )

  // P1-1 regression: resolveComposerModeTone for Codex approval policies & other agents
  const modeToneStart = convoSrc.indexOf('export function resolveComposerModeTone(')
  const modeToneEnd = convoSrc.indexOf('\n// Module-level MRU', modeToneStart)
  assert.ok(modeToneStart > 0 && modeToneEnd > modeToneStart, 'Conversation.tsx must export resolveComposerModeTone')
  const { resolveComposerModeTone } = await import(toDataUrl(transpile(convoSrc.slice(modeToneStart, modeToneEnd))))

  assert.deepEqual(
    resolveComposerModeTone({ isCodex: true, collabNow: 'default', policyNow: 'never' }),
    { bypass: true, isDefaultMode: false, isPlanMode: false, isElevatedMode: false, modeToneClass: ' is-bypass' },
    'Codex default+never must surface is-bypass and never collapse to bare shield',
  )
  assert.deepEqual(
    resolveComposerModeTone({ isCodex: true, collabNow: 'plan', policyNow: 'never' }),
    { bypass: true, isDefaultMode: false, isPlanMode: false, isElevatedMode: false, modeToneClass: ' is-bypass' },
    'Codex plan+never must surface is-bypass',
  )
  assert.equal(
    resolveComposerModeTone({ isCodex: true, collabNow: 'default', policyNow: 'untrusted' }).isDefaultMode,
    false,
    'Codex default+untrusted must not collapse to is-default-mode',
  )
  assert.equal(
    resolveComposerModeTone({ isCodex: true, collabNow: 'default', policyNow: 'on-failure' }).isDefaultMode,
    false,
    'Codex default+on-failure must not collapse to is-default-mode',
  )
  assert.equal(
    resolveComposerModeTone({ isCodex: true, collabNow: 'default', policyNow: 'on-request', codexAutoReview: true }).isDefaultMode,
    false,
    'Codex auto-review must not collapse to is-default-mode',
  )
  assert.equal(
    resolveComposerModeTone({ isCodex: true, collabNow: 'default', policyNow: 'on-request', codexAutoReview: false }).modeToneClass,
    ' is-default-mode',
    'Codex default+on-request without auto-review collapses to compact shield pill',
  )
  assert.equal(
    resolveComposerModeTone({ isCodex: true, collabNow: 'plan', policyNow: 'on-request' }).modeToneClass,
    ' is-plan',
    'Codex plan+on-request gets is-plan pill',
  )
  assert.equal(
    resolveComposerModeTone({ policyNow: 'bypassPermissions' }).modeToneClass,
    ' is-bypass',
    'Claude bypassPermissions gets is-bypass',
  )

  // P1-2 regression: filterUncoveredWaitingSubagents & areAllWaitingSubagentsCovered preserve unmatched/in-process waitingSubagents per item
  const waitingSubSrc = readSrc('../src/terminal/waitingSubagents.ts')
  const collectMatch = waitingSubSrc.match(/export function collectWaitingAlertTargets\([\s\S]*?\n\}/)
  const filterMatch = convoSrc.match(/export function filterUncoveredWaitingSubagents[\s\S]*?\n\}/)
  const coveredMatch = convoSrc.match(/export function areAllWaitingSubagentsCovered\([\s\S]*?\n\}/)
  assert.ok(collectMatch && filterMatch && coveredMatch, 'Conversation.tsx must export filterUncoveredWaitingSubagents & areAllWaitingSubagentsCovered')
  const { filterUncoveredWaitingSubagents, areAllWaitingSubagentsCovered } = await import(
    toDataUrl(transpile(`${collectMatch[0]}\n${filterMatch[0]}\n${coveredMatch[0]}`)),
  )

  const coveredChild = [{ key: 'h:1:sess-1:pane-sub-1', alertTargets: ['sess-1\0pane-sub-1'] }]
  const paneSubA = { id: 'sub-a', session_id: 'sess-1', pane: 'pane-sub-1', title: 'Pane A' }
  const inProcSubB = { id: 'sub-b', title: 'In-process B' }
  const unmatchedSubC = { id: 'sub-c', session_id: 'sess-1', pane: 'pane-sub-2', title: 'Pane C' }
  assert.deepEqual(
    filterUncoveredWaitingSubagents([paneSubA], coveredChild),
    [],
    'covered pane waitingSubagent is filtered out on mobile when WaitingSubagentsBar shows it',
  )
  assert.deepEqual(
    filterUncoveredWaitingSubagents([paneSubA, inProcSubB], coveredChild),
    [inProcSubB],
    'per-item filter removes covered paneSubA while keeping in-process inProcSubB visible',
  )
  assert.deepEqual(
    filterUncoveredWaitingSubagents([paneSubA, unmatchedSubC], coveredChild),
    [unmatchedSubC],
    'per-item filter removes covered paneSubA while keeping unmatched pane-sub-2 visible',
  )
  assert.equal(areAllWaitingSubagentsCovered([paneSubA], coveredChild), true)
  assert.equal(areAllWaitingSubagentsCovered([paneSubA, inProcSubB], coveredChild), false)
  assert.equal(areAllWaitingSubagentsCovered([], coveredChild), false)

  // i18n key parity for all Mobile Workbench Batch 1 keys
  const requiredKeys = [
    'mobileWb.title',
    'mobileWb.openSheet',
    'mobileWb.openSheetWithCount',
    'mobileWb.tabChanges',
    'mobileWb.tabFiles',
    'mobileWb.tabInfo',
    'mobileWb.allSubscriptions',
    'mobileWb.recentActive',
    'mobileWb.bgCmdBadge',
    'mobileWb.bgCmdToggle',
  ]
  for (const key of requiredKeys) {
    const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
    assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
  }

  // CSS contracts
  assert.match(
    appCss,
    /html\.kb-open:has\(input:focus,\s*textarea:focus,\s*\[contenteditable="true"\]:focus\)\s*\.tabbar\s*\{\s*display:\s*none !important;\s*\}/,
    'app.css must hide .tabbar under html.kb-open when an input/textarea is focused on phones',
  )
  assert.match(termCss, /@container convo-dock \(max-width:\s*380px\)[\s\S]*?\.composer-env-branch\s*\{[^}]*max-width:\s*112px;/s, 'terminal.css must truncate .composer-env-branch at 380px instead of hiding')
  assert.match(termCss, /@container convo-dock \(max-width:\s*290px\)[\s\S]*?\.composer-env-branch[\s\S]*?display:\s*none;/, 'terminal.css must defer hiding .composer-env-branch down to 290px')
  assert.match(sheetSrc, /mobile-wb-quota-top/, 'MobileWorkspaceSheet must place quota summary at the top above the fold')
  assert.match(sheetSrc, /data-wb-tab="changes"[\s\S]*?data-wb-tab="files"[\s\S]*?data-wb-tab="info"/, 'MobileWorkspaceSheet must expose 3-tab segmented header')
  console.log('[mwb-b1] stage 1 passed')
}

// ============================================================================
// 2. Headless Chromium end-to-end geometry & interaction checks
// ============================================================================
function findChromium() {
  const envBin = process.env.CHROME_BIN || process.env.CHROMIUM_BIN
  if (envBin && existsSync(envBin)) return envBin
  const candidates = ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome', '/usr/bin/google-chrome-stable']
  for (const c of candidates) if (existsSync(c)) return c
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    for (const d of readdirSync(pwCache).sort().reverse()) {
      for (const rel of ['chrome-linux/chrome', 'chrome-linux64/chrome', 'chrome-headless-shell-linux64/chrome-headless-shell']) {
        const p = join(pwCache, d, rel)
        if (existsSync(p)) return p
      }
    }
  }
  return null
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.json': 'application/json; charset=utf-8',
}

async function runBrowserChecks() {
  const bin = findChromium()
  if (!bin) {
    console.warn('[mwb-b1] Chromium not found; skipping browser verification')
    return
  }
  const nowSec = Math.floor(Date.now() / 1000)
  const nowMs = Date.now()

  const bgCmds = Array.from({ length: 5 }, (_, i) => ({
    task: `cmd-${i + 1}`,
    title: `npm run test:suite-${i + 1}`,
    desc: `Run frontend suite #${i + 1}`,
    since: nowMs - (i + 1) * 15000,
    out: `/tmp/cmd-${i + 1}.log`,
  }))

  let mockTheme = 'light'
  let mockScheme = 'corral-light'
  const handleMockApi = (req, res, url) => {
    const sendJson = (obj, status = 200) => {
      res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify(obj))
    }
    const p = url.pathname
    if (p === '/api/_test/theme' && req.method === 'POST') {
      let body = ''
      req.on('data', (c) => { body += c })
      req.on('end', () => {
        try {
          const parsed = JSON.parse(body || '{}')
          if (parsed.theme) mockTheme = parsed.theme
          if (parsed.scheme) mockScheme = parsed.scheme
        } catch {}
        sendJson({ ok: true, theme: mockTheme, scheme: mockScheme })
      })
      return
    }
    if (p === '/api/bootstrap') {
      return sendJson({
        version: 'v0.2.0',
        commit: 'deadbeef',
        setup_needed: false,
        user: { id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true },
        default_language: 'zh-CN',
        upload_max_bytes: 100 << 20,
      })
    }
    if (p === '/api/me') {
      return sendJson({ id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true })
    }
    if (p === '/api/me/settings') {
      return sendJson({ seq: 1, prefs: { lang: 'zh-CN', theme: mockTheme, termTheme: mockScheme, onboardingDismissed: true } })
    }
    if (p === '/api/hosts') {
      return sendJson([{ id: 1, name: 'dev-box', address: '10.0.0.1', port: 22, username: 'dev', auth: 'key', host_key_trusted: true }])
    }
    if (p === '/api/sessions') {
      return sendJson([
        {
          id: 'sess-1',
          host_id: 1,
          host_name: 'dev-box',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'default',
          created_at: nowSec - 600,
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
                label: 'mobile-workbench-refactor',
                number: 1,
                status: 'active',
                focused: true,
                agents: [
                  {
                    pane_id: 'pane-1',
                    agent: 'claude',
                    status: 'working',
                    name: 'Mobile Workbench Refactor Long Title',
                    title: 'Mobile Workbench Refactor Long Title',
                    cwd: '/srv/mobile-workbench-refactor-long-project',
                    since: nowMs - 125000,
                    bg_cmds: 5,
                    bg_cmd_list: bgCmds,
                  },
                  {
                    pane_id: 'pane-sub-1',
                    parent_pane: 'pane-1',
                    lineage_source: 'corral_spawn',
                    agent: 'claude',
                    status: 'blocked',
                    wait_kind: 'approve',
                    name: 'Subagent DB Migration',
                    title: 'Subagent DB Migration',
                    cwd: '/srv/mobile-workbench-refactor-long-project',
                    since: nowMs - 30000,
                  },
                  {
                    pane_id: 'pane-2',
                    agent: 'codex',
                    status: 'working',
                    title: 'API Gateway Auth',
                    cwd: '/srv/gateway',
                    since: nowMs - 45000,
                  },
                  {
                    pane_id: 'pane-3',
                    agent: 'claude',
                    status: 'done',
                    title: 'Docs Sync',
                    cwd: '/srv/docs',
                    since: nowMs - 80000,
                  },
                  {
                    pane_id: 'pane-4',
                    agent: 'agy',
                    status: 'idle',
                    title: 'Telemetry Cleanup',
                    cwd: '/srv/metrics',
                    since: nowMs - 120000,
                  },
                  {
                    pane_id: 'pane-5',
                    agent: 'claude',
                    status: 'idle',
                    title: 'Release Notes',
                    cwd: '/srv/release',
                    since: nowMs - 240000,
                  },
                ],
              },
            ],
          },
        },
      ])
    }
    if (p === '/api/sessions/sess-1') {
      return sendJson({ id: 'sess-1', host_id: 1, host_name: 'dev-box', state: 'running', persistence: 'herdr', mux_session: 'default', created_at: nowSec - 600, viewers: 1, cols: 120, rows: 40, title: 'corral' })
    }
    if (p === '/api/sessions/sess-1/conversation') {
      return sendJson({
        available: true,
        bind: { agent: 'claude', pane: 'pane-1', pid: 4321, start: 100, session: '11111111-1111-1111-1111-111111111111' },
        meta: {
          model: 'claude-sonnet-4-5',
          effort: 'high',
          mode: 'default',
          branch: 'feat/mobile-wb-batch1',
          context: 42000,
          window: 200000,
        },
        agent_status: 'busy',
        running: [
          {
            id: 'run-live-1',
            kind: 'cmd',
            what: 'Running live verification command',
            ts: new Date(nowMs - 10000).toISOString(),
          },
        ],
        queued: [
          {
            id: 'q-1',
            text: 'Run geometry verification after updating CSS tokens',
            ts: new Date(nowMs - 5000).toISOString(),
          },
        ],
        waiting_subagents: [
          {
            id: 'sub-1',
            agent_name: 'Subagent DB Migration',
            title: 'Subagent DB Migration',
            session_id: 'sess-1',
            pane: 'pane-sub-1',
          },
        ],
        entries: [
          {
            seq: 1,
            id: 'u-1',
            role: 'user',
            ts: new Date(nowMs - 140000).toISOString(),
            parts: [{ kind: 'text', text: 'Please inspect the mobile workbench header and composer layout.' }],
          },
          {
            seq: 2,
            id: 'a-1',
            role: 'assistant',
            ts: new Date(nowMs - 120000).toISOString(),
            parts: [
              {
                kind: 'text',
                text: 'Inspecting `.convo-bar`, `MobileWorkspaceSheet`, `WaitingSubagentsBar`, and mobile composer pill geometry.',
              },
            ],
          },
        ],
        gen: 1,
        rev: 2,
        older: false,
      })
    }
    if (p === '/api/sessions/sess-1/git') {
      return sendJson({
        repo: true,
        dir: '/srv/corral',
        root: '/srv/corral',
        branch: 'feat/mobile-wb-batch1',
        upstream: 'origin/feat/mobile-wb-batch1',
        ahead: 1,
        behind: 0,
        status: true,
        changed: 3,
        untracked: 2,
        last: { hash: '8afe1808', time: nowSec - 1800, subject: 'mobile workbench baseline' },
        base: 'main',
        base_ahead: 1,
        diff: { files: 5, add: 120, del: 18 },
      })
    }
    if (p === '/api/sessions/sess-1/git/pr') {
      return sendJson({ gh: false, pr: null })
    }
    if (p === '/api/sessions/sess-1/git/diff') {
      return sendJson({
        against: 'work',
        branch: 'feat/mobile-wb-batch1',
        files: [
          { path: 'web/src/terminal/Conversation.tsx', status: 'M', add: 40, del: 8, hunks: [] },
          { path: 'web/src/terminal/MobileWorkspaceSheet.tsx', status: 'A', add: 80, del: 0, hunks: [] },
        ],
      })
    }
    if (p === '/api/sessions/sess-1/conversation/quota' || p === '/api/sessions/sess-1/quota') {
      return sendJson({
        known: true,
        updated_at: nowSec - 30,
        plan: 'Max',
        five_hour: { used: 42, resets_at: nowSec + 7200 },
        weekly: { used: 68, resets_at: nowSec + 259200 },
      })
    }
    if (p === '/api/sessions/sess-1/files/cwd') {
      return sendJson({ path: '/srv/corral' })
    }
    if (p === '/api/sessions/sess-1/files') {
      return sendJson({
        path: '/srv/corral',
        entries: [
          { name: 'README.md', kind: 'file', size: 128, mtime: nowSec - 100 },
          { name: 'web', kind: 'dir', size: 0, mtime: nowSec - 100 },
        ],
        truncated: false,
      })
    }
    if (p === '/api/corrald/notices') return sendJson({ notices: [], scope_changes: [] })
    if (p === '/api/corrald/hints') return sendJson({ hints: [] })
    if (p === '/api/forwards') return sendJson([])
    if (p === '/api/subscriptions') return sendJson({ items: [] })
    return sendJson({})
  }

  const cacheBase = join(webDir, 'node_modules', '.cache', 'mwb-b1-test')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  const distDir = await appDist()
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
    ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${userDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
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
    ws = new WebSocket((await waitPageTarget(new URL(wsUrl).port)).webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error('WebSocket open timeout')), 15000)
      ws.addEventListener('open', () => { clearTimeout(t); res() }, { once: true })
      ws.addEventListener('error', (e) => { clearTimeout(t); rej(e) }, { once: true })
    })
    let nid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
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
          rej(new Error(`CDP timeout: ${method}`))
        }, timeoutMs)
        pend.set(id, { res, rej, timer })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 25000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 35))
      }
      throw new Error(`Timed out waiting for: ${label}`)
    }
    const setViewport = async (width, height, mobile = true) => {
      await cdp('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile })
      await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: mobile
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
      await waitViewportReady(evalJson, width, height, { mobile })
    }
    const snap = async (name) => {
      if (!shotsDir) return
      const res = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotsDir, `${name}.png`), Buffer.from(res.data, 'base64'))
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')

    // ------------------------------------------------------------------------
    // Scenario 1: 390x844 Phone Active Conversation
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 2: 390x844 phone active conversation')
    await setViewport(390, 844)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-1` })
    await waitFor(`Boolean(document.querySelector('.convo-bar-wbsheet-btn') && document.querySelector('.convo-runs.in-composer .convo-runs-model'))`, 'phone conversation ready')
    await new Promise((r) => setTimeout(r, 300))

    const m390 = await evalJson(`(() => {
      const rect = (sel) => {
        const el = document.querySelector(sel);
        if (!el) return null;
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        return { w: Math.round(r.width), h: Math.round(r.height), top: Math.round(r.top), bottom: Math.round(r.bottom), display: cs.display, radius: cs.borderRadius, border: cs.borderTopWidth, text: (el.textContent || '').trim() };
      };
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        hasViewSeg: Boolean(document.querySelector('.convo-viewseg')),
        hasCardBtn: Boolean(document.querySelector('.convo-card-btn')),
        viewToggle: rect('.convo-bar-viewtoggle'),
        wbSheetBtn: rect('.convo-bar-wbsheet-btn'),
        barName: rect('.convo-bar-name'),
        barBg: rect('.convo-bar-bg'),
        barStatus: rect('.convo-bar-status'),
        subwait: rect('.convo-subwait'),
        hasDupSubagentWaiting: Boolean(document.querySelector('.convo-subagent-waiting')),
        hasDupOtherWaiting: Boolean(document.querySelector('.convo-other-waiting')),
        lineageBar: rect('.convo-lineage-bar'),
        modePill: rect('.convo-runs.in-composer .convo-runs-mode'),
        modeNameDisplay: document.querySelector('.convo-runs.in-composer .convo-runs-mode-name') ? getComputedStyle(document.querySelector('.convo-runs.in-composer .convo-runs-mode-name')).display : null,
        modelPill: rect('.convo-runs.in-composer .convo-runs-model'),
        sendBtn: rect('.composer-send'),
        envBranch: rect('.composer-env-branch'),
      };
    })()`)

    assert.ok(m390.overflowX <= 1, `390px must have 0 horizontal overflow, got ${m390.overflowX}`)
    assert.equal(m390.hasViewSeg, false, '390px phone must replace 2-button .convo-viewseg with single toggle')
    assert.equal(m390.hasCardBtn, false, '390px phone must replace .convo-card-btn with .convo-bar-wbsheet-btn')
    assert.ok(m390.viewToggle && m390.viewToggle.w >= 38 && m390.viewToggle.h >= 38, `single toggle should be ~40x40, got ${JSON.stringify(m390.viewToggle)}`)
    assert.ok(m390.wbSheetBtn && m390.wbSheetBtn.w >= 32, `workspace sheet button must be visible, got ${JSON.stringify(m390.wbSheetBtn)}`)
    assert.ok(m390.barBg && m390.barBg.w > 0, `390px test fixture must render .convo-bar-bg, got ${JSON.stringify(m390.barBg)}`)
    assert.ok(m390.barName && m390.barName.w >= 150, `.convo-bar-name on 390px must be >= 150px, got ${JSON.stringify(m390)}`)
    assert.ok(m390.subwait && m390.subwait.h <= 56, `collapsed WaitingSubagentsBar on phone must stay compact single-row, got ${JSON.stringify(m390.subwait)}`)
    assert.equal(m390.hasDupSubagentWaiting, false, 'phone must suppress duplicate .convo-subagent-waiting when WaitingSubagentsBar covers waiting children')
    assert.equal(m390.hasDupOtherWaiting, false, 'phone must exclude WaitingSubagentsBar children from .convo-other-waiting')
    assert.ok(m390.lineageBar && m390.lineageBar.h <= 42, `lineage bar on phone should stay compact (~36px), got ${JSON.stringify(m390.lineageBar)}`)
    assert.ok(m390.modePill && m390.modePill.w <= 36 && m390.modeNameDisplay === 'none', `default permission mode on phone must collapse to compact shield-only pill, got ${JSON.stringify(m390.modePill)} nameDisplay=${m390.modeNameDisplay}`)
    assert.ok(m390.modelPill && m390.modelPill.border === '1px' && m390.modelPill.w >= 60, `model trigger on phone must be a bordered pill, got ${JSON.stringify(m390.modelPill)}`)
    assert.ok(m390.sendBtn && Math.abs(m390.sendBtn.w - m390.sendBtn.h) <= 1, `send button on phone must be circular, got ${JSON.stringify(m390.sendBtn)}`)
    assert.ok(m390.envBranch && m390.envBranch.display !== 'none' && m390.envBranch.w > 20 && m390.envBranch.text.includes('feat/mobile-wb-batch1'), `git branch must be visible at 390px, got ${JSON.stringify(m390.envBranch)}`)
    console.log(`[mwb-b1] 390px chat: name=${m390.barName.w}px, bg=${m390.barBg.w}px, lineage=${m390.lineageBar.h}px, subwait=${m390.subwait.h}px, branch=${m390.envBranch.w}px`)
    await snap('01_active_chat_390x844_light')

    // Toggle to terminal view via single-icon button (shows .convo-bar-status + .convo-bar-bg + wbsheet + toggle + more simultaneously!)
    const termToggleCheck = await evalJson(`(async () => {
      const btn = document.querySelector('.convo-bar-viewtoggle');
      const ariaBefore = btn?.getAttribute('aria-label') || '';
      btn?.click();
      await new Promise(r => setTimeout(r, 200));
      const ariaAfter = document.querySelector('.convo-bar-viewtoggle')?.getAttribute('aria-label') || '';
      const status = document.querySelector('.convo-bar-status')?.getBoundingClientRect();
      const bg = document.querySelector('.convo-bar-bg')?.getBoundingClientRect();
      const name = document.querySelector('.convo-bar-name')?.getBoundingClientRect();
      const overflowX = document.documentElement.scrollWidth - window.innerWidth;
      document.querySelector('.convo-bar-viewtoggle')?.click();
      await new Promise(r => setTimeout(r, 200));
      return {
        ariaBefore,
        ariaAfter,
        statusW: status ? Math.round(status.width) : 0,
        bgW: bg ? Math.round(bg.width) : 0,
        nameW: name ? Math.round(name.width) : 0,
        overflowX,
      };
    })()`)
    assert.notEqual(termToggleCheck.ariaBefore, termToggleCheck.ariaAfter, 'single-icon toggle must switch aria-label between chat and terminal')
    assert.ok(termToggleCheck.statusW > 0 && termToggleCheck.bgW > 0, `terminal view header must show both status and bg badge: ${JSON.stringify(termToggleCheck)}`)
    assert.ok(termToggleCheck.nameW >= 150, `390px .convo-bar-name must stay >= 150px even when status+bg+wb+toggle+more are ALL present, got ${JSON.stringify(termToggleCheck)}`)
    assert.ok(termToggleCheck.overflowX <= 1, `390px terminal view header must have 0 horizontal overflow, got ${termToggleCheck.overflowX}`)
    console.log(`[mwb-b1] 390px full header (status+bg+wb+toggle+more): name=${termToggleCheck.nameW}px, status=${termToggleCheck.statusW}px, bg=${termToggleCheck.bgW}px`)

    // Verify ⋮ More menu decluttering on phone
    const moreItems = await evalJson(`(async () => {
      document.querySelector('.convo-bar-more')?.click();
      const deadline = performance.now() + 3000;
      while (performance.now() < deadline) {
        if (document.querySelector('[role="menuitem"]')) break;
        await new Promise(r => setTimeout(r, 25));
      }
      const labels = [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent.trim());
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
      await new Promise(r => setTimeout(r, 100));
      return labels;
    })()`)
    for (const removed of ['文件', '改动', '会话信息', '切到终端', '切换到终端']) {
      assert.equal(moreItems.some((s) => s === removed), false, `phone ⋮ menu must omit ${removed}, got ${JSON.stringify(moreItems)}`)
    }

    // ------------------------------------------------------------------------
    // Scenario 2: Mobile Workspace Sheet (Quota above fold, badge count, Changes & Files handoff)
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 3: Mobile Workspace Sheet')
    const sheetCheck = await evalJson(`(async () => {
      document.querySelector('.convo-bar-wbsheet-btn')?.click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.mobile-wb-sheet .mobile-wb-quota-top') && document.querySelector('.mobile-wb-tab-badge')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const tabs = [...document.querySelectorAll('.mobile-wb-sheet [role="tab"]')].map(el => ({
        id: el.getAttribute('data-wb-tab'),
        selected: el.getAttribute('aria-selected'),
        text: el.textContent.trim(),
      }));
      const quotaRect = document.querySelector('.mobile-wb-sheet .mobile-wb-quota-top')?.getBoundingClientRect();
      const subsLink = Boolean(document.querySelector('.mobile-wb-sheet .mobile-wb-subs-link'));
      const badgeText = document.querySelector('.mobile-wb-sheet .mobile-wb-tab-badge')?.textContent?.trim() || '';
      const quotaText = document.querySelector('.mobile-wb-sheet .mobile-wb-quota-top')?.textContent?.trim() || '';
      return {
        tabs,
        quotaTop: quotaRect ? Math.round(quotaRect.top) : -1,
        quotaBottom: quotaRect ? Math.round(quotaRect.bottom) : -1,
        subsLink,
        badgeText,
        quotaText,
      };
    })()`)
    await new Promise((r) => setTimeout(r, 280))
    await new Promise((r) => setTimeout(r, 250))
    await snap('02_workspace_sheet_390x844_light')
    const barBadgeAfter = await evalJson(`(async () => {
      document.querySelector('.mobile-wb-sheet .dlg-close')?.click();
      await new Promise(r => setTimeout(r, 150));
      return document.querySelector('.convo-bar-wbsheet-badge')?.textContent?.trim() || '';
    })()`)
    sheetCheck.barBadgeAfter = barBadgeAfter
    assert.deepEqual(sheetCheck.tabs.map((x) => x.id), ['changes', 'files', 'info'], 'MobileWorkspaceSheet must have 3 tabs in order')
    assert.equal(sheetCheck.tabs[2].selected, 'true', 'Info & Quota tab must be active on open')
    assert.equal(sheetCheck.badgeText, '5', `Changes tab badge must show 5 uncommitted changes, got ${sheetCheck.badgeText}`)
    assert.equal(sheetCheck.barBadgeAfter, '5', `Header workspace button badge must reflect 5 uncommitted changes, got ${sheetCheck.barBadgeAfter}`)
    assert.equal(sheetCheck.subsLink, true, 'MobileWorkspaceSheet must show View all subscription usage link')
    assert.ok(sheetCheck.quotaTop > 0 && sheetCheck.quotaBottom <= 844, `Quota summary must be visible above the fold, got top=${sheetCheck.quotaTop} bottom=${sheetCheck.quotaBottom}`)
    assert.ok(sheetCheck.quotaText.includes('42%') && sheetCheck.quotaText.includes('68%'), `Quota summary must render 5h and weekly usage, got ${sheetCheck.quotaText}`)

    // ------------------------------------------------------------------------
    // Scenario 3: Mobile Fast Conversation Switcher (Recent strip + folded bg shell cmds)
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 4: Mobile Fast Conversation Switcher')
    const pickerCheck = await evalJson(`(async () => {
      document.querySelector('.convo-bar-pick')?.click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.convo-picker .convo-picker-recent')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const recentChips = [...document.querySelectorAll('.convo-picker .convo-picker-recent-chip')].map(el => el.textContent.trim());
      const bgCmdRowsBefore = document.querySelectorAll('.convo-picker .convo-list-row.is-bg-cmd').length;
      const badgeEl = document.querySelector('.convo-picker .convo-list-bgcmd-badge');
      const badgeText = badgeEl?.textContent?.trim() || '';
      return { recentChips, bgCmdRowsBefore, badgeText };
    })()`)
    await new Promise((r) => setTimeout(r, 280))
    await new Promise((r) => setTimeout(r, 250))
    await snap('03_fast_switcher_390x844_light')
    pickerCheck.bgCmdRowsAfter = await evalJson(`(async () => {
      document.querySelector('.convo-picker .convo-list-bgcmd-badge')?.click();
      await new Promise(r => setTimeout(r, 120));
      const after = document.querySelectorAll('.convo-picker .convo-list-row.is-bg-cmd').length;
      document.querySelector('.convo-picker .convo-picker-close')?.click();
      await new Promise(r => setTimeout(r, 100));
      return after;
    })()`)
    // P1-3 regression: persisted parentFolded must NOT block expanding .convo-list-bgcmd-badge
    const foldedExpandCheck = await evalJson(`(async () => {
      document.querySelector('.convo-bar-pick')?.click();
      const deadline = performance.now() + 5000;
      while (performance.now() < deadline) {
        if (document.querySelector('.convo-picker .convo-list-bgcmd-badge')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const parentBtn = document.querySelector('.convo-picker .convo-list-bgcmd-badge')?.closest('.convo-list-row');
      const parentKey = parentBtn?.getAttribute('data-row') || '';
      document.querySelector('.convo-picker .convo-picker-close')?.click();
      await new Promise(r => setTimeout(r, 80));
      if (!parentKey) return { parentKey: '', expandedCount: 0 };
      localStorage.setItem('corral.convo.parentFold', JSON.stringify([parentKey]));
      document.querySelector('.convo-bar-pick')?.click();
      const d2 = performance.now() + 5000;
      while (performance.now() < d2) {
        if (document.querySelector('.convo-picker .convo-list-bgcmd-badge')) break;
        await new Promise(r => setTimeout(r, 30));
      }
      const before = document.querySelectorAll('.convo-picker .convo-list-row.is-bg-cmd').length;
      document.querySelector('.convo-picker .convo-list-bgcmd-badge')?.click();
      await new Promise(r => setTimeout(r, 120));
      const expandedCount = document.querySelectorAll('.convo-picker .convo-list-row.is-bg-cmd').length;
      document.querySelector('.convo-picker .convo-picker-close')?.click();
      localStorage.removeItem('corral.convo.parentFold');
      await new Promise(r => setTimeout(r, 80));
      return { parentKey, before, expandedCount };
    })()`)
    assert.ok(foldedExpandCheck.parentKey, 'must locate parent row key for persisted parentFold test')
    assert.equal(foldedExpandCheck.before, 0, 'bg cmds start folded even when parent is in parentFolded')
    assert.equal(
      foldedExpandCheck.expandedCount,
      6,
      `tapping .convo-list-bgcmd-badge must expand all 6 cmds even when parent is in persisted parentFolded, got ${JSON.stringify(foldedExpandCheck)}`,
    )
    assert.ok(pickerCheck.recentChips.length >= 3 && pickerCheck.recentChips.length <= 4, `Recent strip must show up to 4 peer chips, got ${JSON.stringify(pickerCheck.recentChips)}`)
    assert.equal(pickerCheck.recentChips.some((s) => s.includes('Mobile Workbench Refactor')), false, 'Recent strip must exclude current conversation')
    assert.equal(pickerCheck.bgCmdRowsBefore, 0, `bg shell commands must be folded by default in mobile picker, got ${pickerCheck.bgCmdRowsBefore}`)
    assert.ok(pickerCheck.badgeText.includes('6'), `parent row must display compact 6 bg badge (5 host + 1 live), got ${pickerCheck.badgeText}`)
    assert.equal(pickerCheck.bgCmdRowsAfter, 6, `tapping bg badge must expand all 6 bg commands on demand, got ${pickerCheck.bgCmdRowsAfter}`)

    // ------------------------------------------------------------------------
    // Scenario 4: 360x800 narrow phone geometry (git branch visible, 0 overflow)
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 5: 360x800 narrow phone')
    await setViewport(360, 800, true)
    await new Promise((r) => setTimeout(r, 200))
    await snap('04_active_chat_360x800_light')
    const m360 = await evalJson(`(() => {
      const branch = document.querySelector('.composer-env-branch');
      const br = branch?.getBoundingClientRect();
      const name = document.querySelector('.convo-bar-name')?.getBoundingClientRect();
      const model = document.querySelector('.convo-runs.in-composer .convo-runs-model')?.getBoundingClientRect();
      const send = document.querySelector('.composer-send')?.getBoundingClientRect();
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        branchVisible: Boolean(branch && getComputedStyle(branch).display !== 'none' && br && br.width > 16),
        nameW: name ? Math.round(name.width) : 0,
        modelRight: model ? Math.round(model.right) : 0,
        sendLeft: send ? Math.round(send.left) : 0,
        sendRight: send ? Math.round(send.right) : 0,
      };
    })()`)
    assert.ok(m360.overflowX <= 1, `360px must have 0 horizontal overflow, got ${m360.overflowX}`)
    assert.equal(m360.branchVisible, true, `git branch must remain visible at 360px, got ${JSON.stringify(m360)}`)
    assert.ok(m360.modelRight <= m360.sendLeft + 1 && m360.sendRight <= 360, `360px composer pills and send button must not overlap or clip: ${JSON.stringify(m360)}`)

    // ------------------------------------------------------------------------
    // Scenario 4b: 680x844 (<760px) intermediate phone/small-tablet alignment
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 5b: 680x844 (<760px) JSX & CSS alignment')
    await setViewport(680, 844, false)
    await new Promise((r) => setTimeout(r, 200))
    const m680 = await evalJson(`(() => ({
      overflowX: document.documentElement.scrollWidth - window.innerWidth,
      hasViewToggle: Boolean(document.querySelector('.convo-bar-viewtoggle')),
      hasViewSeg: Boolean(document.querySelector('.convo-viewseg')),
      hasWbBtn: Boolean(document.querySelector('.convo-bar-wbsheet-btn')),
      hasCardBtn: Boolean(document.querySelector('.convo-card-btn')),
    }))()`)
    assert.ok(m680.overflowX <= 1, `680px must have 0 horizontal overflow, got ${m680.overflowX}`)
    assert.equal(m680.hasViewToggle, true, `680px (<760px) must render single .convo-bar-viewtoggle, got ${JSON.stringify(m680)}`)
    assert.equal(m680.hasViewSeg, false, `680px (<760px) must not render desktop .convo-viewseg, got ${JSON.stringify(m680)}`)
    assert.equal(m680.hasWbBtn, true, `680px (<760px) must render .convo-bar-wbsheet-btn, got ${JSON.stringify(m680)}`)
    assert.equal(m680.hasCardBtn, false, `680px (<760px) must not render desktop .convo-card-btn, got ${JSON.stringify(m680)}`)

    // ------------------------------------------------------------------------
    // Scenario 5: 390x460 html.kb-open (soft keyboard open + composer focused)
    // ------------------------------------------------------------------------
    console.log('[mwb-b1] stage 6: 390x460 kb-open viewport budget')
    await setViewport(390, 460)
    await evalJson(`document.documentElement.classList.add('kb-open'); document.querySelector('.composer-input')?.focus()`)
    await new Promise((r) => setTimeout(r, 200))
    const mKb = await evalJson(`(() => {
      const disp = (sel) => {
        const el = document.querySelector(sel);
        return el ? getComputedStyle(el).display : 'missing';
      };
      const scrollWrap = document.querySelector('.convo-scroll-wrap')?.getBoundingClientRect();
      const queue = document.querySelector('.convo-queue')?.getBoundingClientRect();
      const tabbar = document.querySelector('.tabbar, .agents-phone-tabbar');
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        transcriptH: scrollWrap ? Math.round(scrollWrap.height) : 0,
        queueH: queue ? Math.round(queue.height) : 0,
        tabbarDisplay: tabbar ? getComputedStyle(tabbar).display : 'missing',
        lineageDisplay: disp('.convo-lineage-bar'),
        runningDisplay: disp('.convo-running'),
        envFooterDisplay: disp('.composer-env-footer'),
      };
    })()`)
    assert.ok(mKb.overflowX <= 1, `390x460 kb-open must have 0 horizontal overflow, got ${mKb.overflowX}`)
    if (mKb.tabbarDisplay !== 'missing') {
      assert.equal(mKb.tabbarDisplay, 'none', `tabbar must be hidden under kb-open, got ${mKb.tabbarDisplay}`)
    }
    assert.equal(mKb.lineageDisplay, 'none', `lineage bar must be hidden under kb-open, got ${mKb.lineageDisplay}`)
    assert.equal(mKb.runningDisplay, 'none', `running strip must be hidden under kb-open, got ${mKb.runningDisplay}`)
    assert.equal(mKb.envFooterDisplay, 'none', `composer-env-footer must be hidden under kb-open, got ${mKb.envFooterDisplay}`)
    assert.ok(mKb.queueH <= 40, `queue strip under kb-open must stay compact single-line (<= 40px), got ${mKb.queueH}`)
    assert.ok(mKb.transcriptH >= 250, `390x460 kb-open transcript height must be >= 250px (>= 54%), got ${mKb.transcriptH}px (${JSON.stringify(mKb)})`)
    console.log(`[mwb-b1] 390x460 kb-open transcriptH=${mKb.transcriptH}px (${Math.round((mKb.transcriptH / 460) * 100)}%), queueH=${mKb.queueH}px`)
    await snap('05_kb_open_390x460_light')

    // Optional dark + tablet/desktop regression shots when --shots-dir is set
    if (shotsDir) {
      await fetch(`${baseUrl}/api/_test/theme`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ theme: 'dark', scheme: 'catppuccin-mocha' }),
      })
      await evalJson(`document.documentElement.classList.remove('kb-open'); localStorage.clear(); localStorage.setItem('corral.theme', 'dark')`)
      await setViewport(390, 844, true)
      await cdp('Page.reload', { ignoreCache: true })
      await waitFor(`Boolean(document.querySelector('.convo-bar-wbsheet-btn') && document.querySelector('.term-root.dark'))`, 'dark 390px phone ready')
      await new Promise((r) => setTimeout(r, 250))
      await snap('06_active_chat_390x844_dark')

      await evalJson(`document.querySelector('.convo-bar-wbsheet-btn')?.click()`)
      await waitFor(`Boolean(document.querySelector('.mobile-wb-sheet .mobile-wb-quota-top'))`, 'dark workspace sheet ready')
      await new Promise((r) => setTimeout(r, 250))
      await snap('07_workspace_sheet_390x844_dark')
      await evalJson(`document.querySelector('.mobile-wb-sheet .dlg-close')?.click()`)
      await new Promise((r) => setTimeout(r, 120))

      await fetch(`${baseUrl}/api/_test/theme`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ theme: 'light', scheme: 'corral-light' }),
      })
      await evalJson(`localStorage.clear(); localStorage.setItem('corral.theme', 'light')`)
      await setViewport(820, 1180, false)
      await cdp('Page.reload', { ignoreCache: true })
      await waitFor(`Boolean(document.querySelector('.convo-viewseg') && document.querySelector('.term-root.light'))`, 'tablet 820px viewseg intact')
      await new Promise((r) => setTimeout(r, 250))
      await snap('08_tablet_820x1180_light')
      const ov820 = await evalJson(`document.documentElement.scrollWidth - window.innerWidth`)
      assert.ok(ov820 <= 1, `820px tablet must have 0 horizontal overflow, got ${ov820}`)

      await setViewport(1440, 900, false)
      await new Promise((r) => setTimeout(r, 250))
      await snap('09_desktop_1440x900_light')
      const ov1440 = await evalJson(`document.documentElement.scrollWidth - window.innerWidth`)
      assert.ok(ov1440 <= 1, `1440px desktop must have 0 horizontal overflow, got ${ov1440}`)
    }
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(proc)
    await closeHttpServer(srv)
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch {}
  }
}

await runBrowserChecks()
console.log('test-mobile-workbench-batch1: ALL PASSED')
