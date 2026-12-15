// Real headless Chromium E2E test for:
// 1. RunningStatusBar active step (earliest unfinished tool + queued badge, narrow "+N")
//    and single-place display (collapsed thread work group shows completed summary only,
//    never repeats active step; expanding reveals live step; pure unfinished group hidden).
// 2. Workbench status bar 1px vertical dividers between visible left items (dividers = visible - 1,
//    zero stray lines when items hide, visible under light/dark/custom --wb-* themes,
//    checked on both AgentsChat and Terminal).
// 3. Clear status bar quota phrasing (EN "Claude · 38% used this week · resets in 5d 2h",
//    ZH "Claude · 本周已用 38% · 5 天 2 小时后重置") with progressive omission and full tooltip/aria-label.
// 4. CorraldStatusBarItem hidden when healthy running, shown when updating ("Helper daemon updating")
//    or degraded ("Updates slightly slower" / "状态更新稍慢" in plain color, full SSH-fallback explanation
//    with affected caps and version in title/aria-label); clicking navigates to /hosts/:id/edit?tab=tools#corrald,
//    scrolls #corrald card into viewport, and focuses it while keeping full host tools info intact.
// Optional: pass `--shots-dir=<dir>` to save 390/820/1440 x zh/en x light/dark screenshots.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const requireBrowser = cliArgs.includes('--require-browser')

function removeTempDir(dir) {
  if (!dir) return
  try {
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
  } catch (err) {
    console.warn(`warning: could not remove temp dir ${dir}: ${err.code || err.message}`)
  }
}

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
      // ignore unreadable cache
    }
  }
  return candidates.find((p) => existsSync(p))
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.png': 'image/png',
}

function sendJson(res, data, status = 200) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
  res.end(JSON.stringify(data))
}

function readBody(req) {
  return new Promise((resolveBody) => {
    let raw = ''
    req.on('data', (c) => (raw += c))
    req.on('end', () => resolveBody(raw))
  })
}

function createMockServer() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const turnStartMs = nowMs - 76_000

  let lang = 'zh-CN'
  let theme = 'light'
  let termTheme = 'ui'
  let corraldMode = 'healthy' // 'healthy' | 'degraded' | 'updating'
  let convoMode = 'mixed' // 'mixed' | 'unfinishedOnly' | 'liveSoloDone' | 'liveSoloThenStep2' | 'round3Gallery'
  let agentStatus = 'working' // 'working' | 'blocked'
  let gen = 1
  let rev = 1

  const makeSessions = () => [
    {
      id: 'sess-runbar',
      host_id: 1,
      host_name: 'dev-box',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'main',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'dev-box',
      meta: {
        t: 'herdr',
        session: 'main',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-1',
            label: 'corral',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: agentStatus,
                title: 'Inspect sheet pipeline',
                since: turnStartMs,
                cwd: '/srv/corral',
                session: 'claude-sess-1',
              },
            ],
          },
        ],
      },
    },
  ]

  const makeConversation = () => {
    const entries = [
      {
        seq: 1,
        rev: 1,
        id: 'u-1',
        role: 'user',
        ts: new Date(turnStartMs).toISOString(),
        parts: [{ kind: 'text', text: 'Run verification script and inspect sheet.png.' }],
      },
    ]
    const longOut = Array.from({ length: 24 }, (_, idx) => `chapter-${idx + 1}: rewritten and cross-references updated`).join('\n')
    if (convoMode === 'liveSoloDone' || convoMode === 'liveSoloThenStep2') {
      const parts = [
        {
          kind: 'tool',
          tool: {
            id: 't-rewrite',
            name: 'Bash',
            title: '重写第 2、3 章并更新章节引用（保留旧版备份）',
            detail: 'python3 scripts/rewrite.py --backup',
            done: true,
            result: longOut,
            result_lines: 24,
          },
        },
      ]
      if (convoMode === 'liveSoloThenStep2') {
        parts.push({
          kind: 'tool',
          tool: {
            id: 't-step2',
            name: 'Read',
            detail: '/srv/corral/artifacts/sheet.png',
            done: false,
          },
        })
      }
      entries.push({
        seq: 2,
        rev,
        id: 'a-solo',
        role: 'assistant',
        ts: new Date(turnStartMs + 5_000).toISOString(),
        parts,
      })
    } else if (convoMode === 'round3Gallery') {
      entries.length = 0
      entries.push(
        {
          seq: 1,
          rev: 1,
          id: 'g-u1',
          role: 'user',
          ts: new Date(turnStartMs - 60_000).toISOString(),
          parts: [{ kind: 'text', text: 'Update README and inspect spec.' }],
        },
        {
          seq: 2,
          rev: 1,
          id: 'g-a1',
          role: 'assistant',
          ts: new Date(turnStartMs - 55_000).toISOString(),
          parts: [
            { kind: 'thinking', text: '   \n  ' },
            { kind: 'tool', tool: { id: 'g-edit-solo', name: 'Edit', detail: 'README.md', done: true, add: 12, del: 3, old: 'old line', new: 'new line' } },
          ],
        },
        {
          seq: 3,
          rev: 1,
          id: 'g-a1-txt',
          role: 'assistant',
          ts: new Date(turnStartMs - 52_000).toISOString(),
          parts: [{ kind: 'text', text: 'Updated README.' }],
        },
        {
          seq: 4,
          rev: 1,
          id: 'g-u2',
          role: 'user',
          ts: new Date(turnStartMs - 45_000).toISOString(),
          parts: [{ kind: 'text', text: 'Read spec and run tests.' }],
        },
        {
          seq: 5,
          rev: 1,
          id: 'g-a2',
          role: 'assistant',
          ts: new Date(turnStartMs - 42_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 'g-todo', name: 'TodoWrite', detail: 'update checklist', done: true } },
            { kind: 'tool', tool: { id: 'g-read-solo', name: 'Read', detail: '/srv/corral/docs/spec.md', done: true, result: '# Spec\nOK' } },
          ],
        },
        {
          seq: 6,
          rev: 1,
          id: 'g-a2-txt',
          role: 'assistant',
          ts: new Date(turnStartMs - 40_000).toISOString(),
          parts: [{ kind: 'text', text: 'Spec read.' }],
        },
        {
          seq: 7,
          rev: 1,
          id: 'g-u3',
          role: 'user',
          ts: new Date(turnStartMs - 38_000).toISOString(),
          parts: [{ kind: 'text', text: 'Run unit tests.' }],
        },
        {
          seq: 8,
          rev: 1,
          id: 'g-a3',
          role: 'assistant',
          ts: new Date(turnStartMs - 35_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 'g-fail-solo', name: 'Bash', detail: 'pytest tests/unit.py', done: true, error: true, result: 'Exit code 1\nAssertionError: expected 1', result_lines: 2 } },
          ],
        },
        {
          seq: 9,
          rev: 1,
          id: 'g-a3-txt',
          role: 'assistant',
          ts: new Date(turnStartMs - 30_000).toISOString(),
          parts: [{ kind: 'text', text: 'Test failed.' }],
        },
        {
          seq: 10,
          rev: 1,
          id: 'g-u4',
          role: 'user',
          ts: new Date(turnStartMs - 28_000).toISOString(),
          parts: [{ kind: 'text', text: 'Fix app.ts.' }],
        },
        {
          seq: 11,
          rev: 1,
          id: 'g-a4',
          role: 'assistant',
          ts: new Date(turnStartMs - 25_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 'g-edit-grp', name: 'Edit', detail: 'app.ts', done: true, add: 4, del: 2, old: 'a', new: 'b' } },
            { kind: 'thinking', text: 'Verifying app.ts fix before deploy' },
          ],
        },
        {
          seq: 12,
          rev: 1,
          id: 'g-a4-txt',
          role: 'assistant',
          ts: new Date(turnStartMs - 20_000).toISOString(),
          parts: [{ kind: 'text', text: 'Ready to deploy.' }],
        },
        {
          seq: 13,
          rev,
          id: 'g-u5',
          role: 'user',
          ts: new Date(turnStartMs - 10_000).toISOString(),
          parts: [{ kind: 'text', text: 'Deploy build now.' }],
        },
        {
          seq: 14,
          rev,
          id: 'g-a5',
          role: 'assistant',
          ts: new Date(turnStartMs - 5_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 'g-wait-solo', name: 'Bash', detail: 'rm -rf build && ./deploy.sh', done: false } },
          ],
        },
      )
    } else if (convoMode === 'mixed') {
      entries.push(
        {
          seq: 2,
          rev: 1,
          id: 'a-1',
          role: 'assistant',
          ts: new Date(turnStartMs + 5_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 't-read-1', name: 'Read', detail: '/srv/corral/src/parser.ts', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 't-read-2', name: 'Read', detail: '/srv/corral/src/render.ts', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 't-bash-0', name: 'Bash', detail: 'git status --short', done: true, result: 'M src/render.ts' } },
          ],
        },
        {
          seq: 3,
          rev,
          id: 'a-2',
          role: 'assistant',
          ts: new Date(turnStartMs + 12_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 't-bash-1', name: 'Bash', detail: 'sleep 120 && verify-sheet', done: false } },
            { kind: 'tool', tool: { id: 't-read-3', name: 'Read', detail: '/srv/corral/artifacts/sheet.png', done: false } },
          ],
        },
      )
    } else {
      entries.push({
        seq: 2,
        rev,
        id: 'a-1',
        role: 'assistant',
        ts: new Date(turnStartMs + 4_000).toISOString(),
        parts: [
          { kind: 'tool', tool: { id: 't-bash-1', name: 'Bash', detail: 'sleep 120 && verify-sheet', done: false } },
          { kind: 'tool', tool: { id: 't-read-3', name: 'Read', detail: '/srv/corral/artifacts/sheet.png', done: false } },
        ],
      })
    }
    return {
      available: true,
      bind: { pane: 'w1:p1', pid: 4200, start: 100, session: 'claude-sess-1', agent: 'claude' },
      agent_status: agentStatus === 'blocked' ? 'blocked' : 'busy',
      title: 'Inspect sheet pipeline',
      gen,
      rev,
      older: false,
      meta: {
        model: 'claude-opus-4-6',
        mode: 'default',
        branch: 'feat/runbar-polish',
        context: 42_000,
        window: 200_000,
        turn_out: 21_200,
      },
      running: [],
      entries,
    }
  }

  const makeCorrald = () => {
    if (corraldMode === 'updating') {
      return {
        state: 'updating',
        version: '0.4.2',
        gateway_version: '0.4.3',
        running: { pid: 4321, uptime_s: 7200, rss_kb: 24576 },
        users: { count: 1, others: [] },
        caps: { locate: 'ok', watch: 'ok', convo: 'ok', send: 'ok', answer: 'ok' },
        op: { id: 'op-1', kind: 'update', state: 'running', step: 'upload', steps: ['check', 'upload', 'verify', 'install', 'start'] },
        files: ['~/.local/lib/corral/corrald-0.4.2/corrald'],
        admin_disabled: false,
      }
    }
    const caps =
      corraldMode === 'degraded'
        ? { locate: 'ok', watch: 'failed', convo: 'degraded', send: 'ok', answer: 'ok' }
        : { locate: 'ok', watch: 'ok', convo: 'ok', send: 'ok', answer: 'ok' }
    return {
      state: 'running',
      version: '0.4.2',
      running: { pid: 4321, uptime_s: 7200, rss_kb: 24576 },
      users: { count: 1, others: [] },
      caps,
      files: ['~/.local/lib/corral/corrald-0.4.2/corrald'],
      admin_disabled: false,
    }
  }

  const hostObj = {
    id: 1,
    name: 'dev-box',
    address: '10.0.0.10',
    port: 22,
    username: 'dev',
    auth: 'key',
    credential_id: 1,
    version: 3,
    host_key_trusted: true,
    corrald_running: true,
    last_connected_at: nowSec - 60,
    capabilities: { herdr: 'ok', tmux: 'ok' },
    diagnostics: {
      checked_at: nowSec - 60,
      herdr: { installed: true, version: '0.9.5' },
      tmux: { installed: true, version: '3.4' },
    },
  }

  const handler = (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname
    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        if (body.lang !== undefined) lang = body.lang
        if (body.theme !== undefined) theme = body.theme
        if (body.termTheme !== undefined) termTheme = body.termTheme
        if (body.corraldMode !== undefined) corraldMode = body.corraldMode
        if (body.convoMode !== undefined) convoMode = body.convoMode
        if (body.agentStatus !== undefined) agentStatus = body.agentStatus
        if (!body.keepGen) gen++
        rev++
        sendJson(res, { ok: true, lang, theme, termTheme, corraldMode, convoMode, agentStatus, gen, rev })
      })
      return
    }
    const me = { id: 1, username: 'tester', role: 'admin', must_change_password: false }
    if (p === '/api/bootstrap') {
      return sendJson(res, {
        version: '0.2.0-test',
        commit: 'deadbeef',
        local_login: true,
        oidc_enabled: false,
        default_language: lang,
        herdr_install: true,
        exited_agents: false,
        user: me,
      })
    }
    if (p === '/api/me') return sendJson(res, me)
    if (p === '/api/me/settings') {
      return sendJson(res, { seq: gen, prefs: { lang, theme, termTheme, onboardingDismissed: true } })
    }
    if (p === '/api/hosts') return sendJson(res, [hostObj])
    if (p === '/api/hosts/1') return sendJson(res, hostObj)
    if (p === '/api/hosts/1/corrald') return sendJson(res, makeCorrald())
    if (p === '/api/hosts/1/install-herdr') return sendJson(res, { state: 'idle' })
    if (p === '/api/hosts/1/ask-hook') return sendJson(res, { installed: false })
    if (p === '/api/hosts/1/bell-hook') return sendJson(res, { installed: false })
    if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSessions())
    if (p === '/api/sessions/sess-runbar') return sendJson(res, makeSessions()[0])
    if (p === '/api/sessions/sess-runbar/conversation') return sendJson(res, makeConversation())
    if (p === '/api/sessions/sess-runbar/conversation/quota') {
      const resetInSec = 5 * 86400 + 2 * 3600 + 20
      return sendJson(res, {
        known: true,
        plan: 'pro',
        weekly: { used: 38, resets_at: Math.floor(Date.now() / 1000) + resetInSec, at: Math.floor(Date.now() / 1000) - 30 },
        updated_at: Math.floor(Date.now() / 1000) - 30,
      })
    }
    if (p === '/api/sessions/sess-runbar/conversation/git') {
      return sendJson(res, { upstream: 'origin/main', ahead: 2, behind: 0 })
    }
    if (p === '/api/sessions/sess-runbar/conversation/turns') {
      return sendJson(res, { gen, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
    }
    if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/corrald/notices') return sendJson(res, { notices: [] })
    if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') {
      return sendJson(res, p === '/api/credentials' ? [{ id: 1, name: 'default-key', kind: 'key', fingerprint: 'SHA256:abc' }] : [])
    }
    return sendJson(res, {})
  }

  return { handler }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-runbar-statusbar-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'runbar-statusbar-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const { handler: apiHandler } = createMockServer()
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/')) return apiHandler(req, res)
  let filePath = join(serveDir, url.pathname === '/' ? 'index.html' : url.pathname)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(serveDir, 'index.html')
  const ext = extname(filePath)
  res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
  res.end(readFileSync(filePath))
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const baseUrl = `http://127.0.0.1:${server.address().port}`

const proc = spawn(
  bin,
  [
    '--headless',
    '--disable-gpu',
    '--no-sandbox',
    `--user-data-dir=${chromeUserDataDir}`,
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)

const endBrowser = () => {
  try {
    proc.kill('SIGKILL')
  } catch {}
}
process.once('exit', endBrowser)
for (const [sig, code] of [['SIGTERM', 143], ['SIGINT', 130], ['SIGHUP', 129]]) process.once(sig, () => process.exit(code))

let ws
try {
  const port = await new Promise((resolvePort, rejectPort) => {
    let stderr = ''
    const timer = setTimeout(() => rejectPort(new Error(`chromium CDP timeout: ${stderr}`)), 60_000)
    proc.stderr.on('data', (chunk) => {
      stderr += chunk.toString()
      const m = /DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//.exec(stderr)
      if (m) {
        clearTimeout(timer)
        resolvePort(Number(m[1]))
      }
    })
    proc.on('exit', (code) => {
      clearTimeout(timer)
      rejectPort(new Error(`chromium exited ${code}: ${stderr}`))
    })
  })

  const page = await waitPageTarget(port)
  ws = new WebSocket(page.webSocketDebuggerUrl)
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', rej, { once: true })
  })

  let msgId = 0
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const data = JSON.parse(String(ev.data))
    if (data.id && pending.has(data.id)) {
      const { resolve: r, reject: j } = pending.get(data.id)
      pending.delete(data.id)
      if (data.error) j(new Error(data.error.message || JSON.stringify(data.error)))
      else r(data.result)
    }
  })
  const send = (method, params = {}) =>
    new Promise((resolveCmd, rejectCmd) => {
      const id = ++msgId
      pending.set(id, { resolve: resolveCmd, reject: rejectCmd })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJson = async (expr) => {
    const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || JSON.stringify(r.exceptionDetails))
    return r.result.value
  }
  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    let last = null
    while (Date.now() < deadline) {
      last = await evalJson(expr)
      if (last) return last
      await new Promise((r) => setTimeout(r, 80))
    }
    throw new Error(`timeout waiting for ${label}; last=${JSON.stringify(last)}`)
  }
  const setViewport = async (width, height, mobile = false) => {
    await send('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: 2,
      mobile,
    })
    await waitViewportReady(evalJson, width, height, { mobile })
  }
  const setServerState = async (patch) => {
    await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(patch),
    })
  }
  const openPage = async (urlPath, { width, height, mobile = false, lang, theme, termTheme = 'ui', corraldMode = 'healthy', convoMode = 'mixed', agentStatus = 'working' }) => {
    await setServerState({ lang, theme, termTheme, corraldMode, convoMode, agentStatus })
    await setViewport(width, height, mobile)
    // Navigate to about:blank first so localStorage + SPA state reset cleanly.
    const curHref = await evalJson('location.href')
    if (!String(curHref).startsWith(baseUrl)) {
      await send('Page.navigate', { url: `${baseUrl}/agents` })
      await waitFor('document.readyState === "complete"', 'initial load')
    }
    await evalJson(`(() => {
      window.__outgoing = true;
      localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
      localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
      localStorage.setItem('corral.prefs.last', '1');
      localStorage.setItem('corral.prefs.1', JSON.stringify({ lang: ${JSON.stringify(lang)}, theme: ${JSON.stringify(theme)}, termTheme: ${JSON.stringify(termTheme)}, onboardingDismissed: true }));
    })()`)
    const sep = urlPath.includes('?') ? '&' : '?'
    const [pathAndQ, hash = ''] = urlPath.split('#')
    const bustUrl = `${baseUrl}${pathAndQ}${sep}_r=${Date.now()}${hash ? '#' + hash : ''}`
    await send('Page.navigate', { url: bustUrl })
    await waitFor('!window.__outgoing && document.readyState === "complete"', `load ${urlPath}`)
    await waitViewportReady(evalJson, width, height, { mobile })
  }
  const snap = async (name) => {
    if (!shotsDirArg) return
    await evalJson('new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')
    const { data } = await send('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, name), Buffer.from(data, 'base64'))
  }

  await send('Page.enable')
  await send('Runtime.enable')

  const measureStatusBarExpr = `(() => {
    const left = document.querySelector('.wb-status-left');
    if (!left) return null;
    const isVis = (el) => {
      const cs = getComputedStyle(el);
      return cs.display !== 'none' && cs.visibility !== 'hidden' && !el.hidden && el.getClientRects().length > 0;
    };
    const items = [...left.querySelectorAll('.wb-status-item, .convo-runs.in-status > .convo-runs-item')].filter(isVis);
    const dividers = items.filter((el) => {
      if (!el.hasAttribute('data-wb-sep')) return false;
      const before = getComputedStyle(el, '::before');
      return before.content && before.content !== 'none' && parseFloat(before.width) === 1 && parseFloat(before.height) >= 10 && before.backgroundColor !== 'rgba(0, 0, 0, 0)' && before.backgroundColor !== 'transparent';
    });
    const firstHasSep = items.length > 0 ? items[0].hasAttribute('data-wb-sep') : false;
    const sepInsideSession = !!left.querySelector('.wb-status-session [data-wb-sep]');
    const sepInsideQuota = !!left.querySelector('.wb-quota [data-wb-sep]');
    const dividerBg = dividers.length > 0 ? getComputedStyle(dividers[0], '::before').backgroundColor : '';
    const barBg = getComputedStyle(left.closest('.wb-status')).backgroundColor;
    const corraldEl = left.querySelector('.wb-status-corrald');
    const quotaBtn = left.querySelector('.wb-quota')?.closest('.wb-status-item');
    const quotaUntil = left.querySelector('.wb-quota-until');
    const quotaAgentName = left.querySelector('.wb-quota-agent-name');
    return {
      visibleCount: items.length,
      dividerCount: dividers.length,
      firstHasSep,
      sepInsideSession,
      sepInsideQuota,
      dividerBg,
      barBg,
      corraldText: corraldEl ? corraldEl.innerText.trim() : null,
      corraldTitle: corraldEl ? corraldEl.getAttribute('title') : null,
      corraldAria: corraldEl ? corraldEl.getAttribute('aria-label') : null,
      corraldIsWarn: corraldEl ? corraldEl.classList.contains('is-warn') : false,
      quotaText: quotaBtn ? quotaBtn.innerText.replace(/\\s+/g, ' ').trim() : null,
      quotaTitle: quotaBtn ? quotaBtn.getAttribute('title') : null,
      quotaAria: quotaBtn ? quotaBtn.getAttribute('aria-label') : null,
      quotaUntilVisible: quotaUntil ? getComputedStyle(quotaUntil).display !== 'none' : false,
      quotaAgentNameVisible: quotaAgentName ? getComputedStyle(quotaAgentName).display !== 'none' : false,
    };
  })()`

  // =========================================================================
  // 1. AgentsChat: 1440px zh-CN light (healthy corrald -> hidden, mixed work)
  // =========================================================================
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'light',
    corraldMode: 'healthy',
    convoMode: 'mixed',
  })
  await waitFor('Boolean(document.querySelector(".convo-runbar-desc") && document.querySelector(".wb-quota"))', 'runbar + quota')

  const mixedZh = await evalJson(`(() => {
    const runbar = document.querySelector('.convo-runbar');
    const works = [...document.querySelectorAll('.convo-work')];
    const workText = works.map(w => w.innerText.trim()).join('\\n');
    const bodyText = document.body.innerText;
    const matches = (bodyText.match(/sleep 120 && verify-sheet/g) || []).length;
    const sheetInWorkOrRunbar = ((workText + '\\n' + runbar.innerText).match(/sheet\\.png/g) || []).length;
    const qFull = document.querySelector('.convo-runbar-queued-full');
    const qShort = document.querySelector('.convo-runbar-queued-short');
    return {
      runbarText: runbar.innerText.replace(/\\s+/g, ' ').trim(),
      workCount: works.length,
      workText,
      sleepCount: matches,
      sheetCount: sheetInWorkOrRunbar,
      queuedFullVisible: qFull ? getComputedStyle(qFull).display !== 'none' : false,
      queuedShortVisible: qShort ? getComputedStyle(qShort).display !== 'none' : false,
    };
  })()`)
  assert.equal(mixedZh.sleepCount, 1, `active step must appear exactly once when collapsed, got ${mixedZh.sleepCount} (${mixedZh.workText})`)
  assert.equal(mixedZh.sheetCount, 0, `queued Read sheet.png must not appear in collapsed header or runbar, got ${mixedZh.sheetCount}`)
  assert.ok(mixedZh.runbarText.includes('Bash'), `runbar should show Bash: ${mixedZh.runbarText}`)
  assert.ok(mixedZh.runbarText.includes('sleep 120 && verify-sheet'), `runbar should show Bash command: ${mixedZh.runbarText}`)
  assert.ok(mixedZh.runbarText.includes('另有 1 项等待'), `runbar should show Chinese queued text: ${mixedZh.runbarText}`)
  assert.equal(mixedZh.queuedFullVisible, true)
  assert.equal(mixedZh.queuedShortVisible, false)
  assert.equal(mixedZh.workCount, 1)
  assert.ok(!mixedZh.workText.includes('sleep 120'), `collapsed work header must not repeat active step: ${mixedZh.workText}`)
  assert.ok(!mixedZh.workText.includes('正在'), `collapsed work header must summarize completed steps, not live wording: ${mixedZh.workText}`)

  const sbHealthyZh = await evalJson(measureStatusBarExpr)
  assert.equal(sbHealthyZh.corraldText, null, 'healthy corrald must be hidden from status bar')
  assert.ok(sbHealthyZh.visibleCount >= 3, `expected >= 3 status bar items, got ${sbHealthyZh.visibleCount}`)
  assert.equal(sbHealthyZh.dividerCount, sbHealthyZh.visibleCount - 1, `dividers (${sbHealthyZh.dividerCount}) must equal visibleItems - 1 (${sbHealthyZh.visibleCount - 1})`)
  assert.equal(sbHealthyZh.firstHasSep, false)
  assert.equal(sbHealthyZh.sepInsideSession, false)
  assert.equal(sbHealthyZh.sepInsideQuota, false)
  assert.ok(sbHealthyZh.quotaText.includes('Claude') && sbHealthyZh.quotaText.includes('本周已用 38%') && sbHealthyZh.quotaText.includes('5 天 2 小时后重置'), `unexpected zh quota text: ${sbHealthyZh.quotaText}`)
  assert.ok(sbHealthyZh.quotaAria.includes('Claude') && sbHealthyZh.quotaAria.includes('本周已用 38%') && sbHealthyZh.quotaAria.includes('5 天 2 小时后重置'))
  await snap('agents-1440-zh-light.png')

  // Expand the collapsed work group and confirm active step IS visible inside the expanded body.
  await evalJson('document.querySelector(".convo-work-head").click()')
  const expandedText = await waitFor('document.querySelector(".convo-work-body")?.innerText || ""', 'expanded work body')
  assert.ok(expandedText.includes('sleep 120 && verify-sheet'), 'expanded work body must show active Bash step')
  assert.ok(expandedText.includes('sheet.png'), 'expanded work body must show queued Read step')

  // Pure unfinished work group (0 completed steps) -> suppressed entirely in thread while runbar shown.
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'light',
    corraldMode: 'healthy',
    convoMode: 'unfinishedOnly',
  })
  await waitFor('Boolean(document.querySelector(".convo-runbar-desc"))', 'unfinishedOnly runbar')
  const unfinOnly = await evalJson(`(() => ({
    workCount: document.querySelectorAll('.convo-work').length,
    sleepCount: (document.body.innerText.match(/sleep 120 && verify-sheet/g) || []).length,
  }))()`)
  assert.equal(unfinOnly.workCount, 0, 'pure unfinished work group must not render an inline row while runbar is shown')
  assert.equal(unfinOnly.sleepCount, 1, 'active step appears exactly once in runbar')

  // =========================================================================
  // 2. Full screenshot & geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark
  //    (with degraded corrald so status bar item + dividers + truncation are verified too!)
  // =========================================================================
  const matrix = [
    { width: 1440, height: 900, mobile: false, lang: 'en', theme: 'light' },
    { width: 1440, height: 900, mobile: false, lang: 'zh-CN', theme: 'dark' },
    { width: 1440, height: 900, mobile: false, lang: 'en', theme: 'dark' },
    { width: 820, height: 1000, mobile: false, lang: 'zh-CN', theme: 'light' },
    { width: 820, height: 1000, mobile: false, lang: 'en', theme: 'light' },
    { width: 820, height: 1000, mobile: false, lang: 'zh-CN', theme: 'dark' },
    { width: 820, height: 1000, mobile: false, lang: 'en', theme: 'dark' },
    { width: 390, height: 844, mobile: true, lang: 'zh-CN', theme: 'light' },
    { width: 390, height: 844, mobile: true, lang: 'en', theme: 'light' },
    { width: 390, height: 844, mobile: true, lang: 'zh-CN', theme: 'dark' },
    { width: 390, height: 844, mobile: true, lang: 'en', theme: 'dark' },
  ]

  for (const cfg of matrix) {
    await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
      ...cfg,
      corraldMode: 'degraded',
      convoMode: 'mixed',
    })
    await waitFor('Boolean(document.querySelector(".convo-runbar-desc"))', `runbar ${cfg.width} ${cfg.lang} ${cfg.theme}`)
    if (cfg.width >= 760) {
      await waitFor('Boolean(document.querySelector(".wb-status-corrald") && document.querySelector(".wb-quota"))', `statusbar ${cfg.width}`)
    }
    const check = await evalJson(`(() => {
      const bodyText = document.body.innerText;
      const runbar = document.querySelector('.convo-runbar');
      const qFull = document.querySelector('.convo-runbar-queued-full');
      const qShort = document.querySelector('.convo-runbar-queued-short');
      return {
        sleepCount: (bodyText.match(/sleep 120 && verify-sheet/g) || []).length,
        runbarText: runbar.innerText.replace(/\\s+/g, ' ').trim(),
        queuedFullVisible: qFull ? getComputedStyle(qFull).display !== 'none' : false,
        queuedShortVisible: qShort ? getComputedStyle(qShort).display !== 'none' : false,
      };
    })()`)
    assert.equal(check.sleepCount, 1, `${cfg.width}/${cfg.lang}/${cfg.theme}: active step must appear once`)
    if (cfg.width === 390) {
      assert.equal(check.queuedShortVisible, true, '390px narrow screen must show compact +1 badge')
      assert.equal(check.queuedFullVisible, false, '390px narrow screen must hide full queued text')
    } else {
      assert.equal(check.queuedFullVisible, true, `${cfg.width}px must show full queued text`)
      assert.ok(
        cfg.lang === 'zh-CN' ? check.runbarText.includes('另有 1 项等待') : check.runbarText.includes('+1 queued'),
        `${cfg.width}/${cfg.lang}: unexpected runbar queued text: ${check.runbarText}`,
      )
    }

    if (cfg.width >= 760) {
      const sb = await evalJson(measureStatusBarExpr)
      assert.equal(sb.dividerCount, sb.visibleCount - 1, `${cfg.width}/${cfg.lang}/${cfg.theme}: dividers must equal visibleItems - 1`)
      assert.equal(sb.firstHasSep, false)
      assert.equal(sb.sepInsideSession, false)
      assert.equal(sb.sepInsideQuota, false)
      assert.equal(sb.corraldIsWarn, false, `${cfg.width}/${cfg.lang}/${cfg.theme}: degraded status bar item must use plain color (not warn)`)
      if (cfg.lang === 'zh-CN') {
        assert.equal(sb.corraldText, '状态更新稍慢')
        const expectedTip = '对话增量、状态监听暂时改由 SSH 获取，功能照常，更新稍慢。点击查看辅助进程 0.4.2'
        assert.equal(sb.corraldTitle, expectedTip)
        assert.equal(sb.corraldAria, expectedTip)
      } else {
        assert.equal(sb.corraldText, 'Updates slightly slower')
        const expectedTip = 'Conversation stream, Status watch: using standard SSH for now. Everything works, updates are slightly slower. Open helper daemon 0.4.2'
        assert.equal(sb.corraldTitle, expectedTip)
        assert.equal(sb.corraldAria, expectedTip)
      }
      if (cfg.width === 1440) {
        assert.equal(sb.quotaUntilVisible, true)
        assert.equal(sb.quotaAgentNameVisible, true)
        if (cfg.lang === 'en') {
          assert.ok(sb.quotaText.includes('Claude') && sb.quotaText.includes('38% used this week') && sb.quotaText.includes('resets in 5d 2h'), `unexpected en quota: ${sb.quotaText}`)
        }
      } else if (cfg.width === 820) {
        assert.equal(sb.quotaUntilVisible, false, '820px must omit reset time')
        assert.equal(sb.quotaAgentNameVisible, false, '820px must omit agent name')
        assert.ok(sb.quotaAria.includes('Claude') && (cfg.lang === 'zh-CN' ? sb.quotaAria.includes('后重置') : sb.quotaAria.includes('resets in')), 'aria-label must keep full text at 820px')
      }
    }
    const langTag = cfg.lang === 'zh-CN' ? 'zh' : 'en'
    await snap(`agents-${cfg.width}-${langTag}-${cfg.theme}.png`)
  }

  // =========================================================================
  // 3. Click degraded CorraldStatusBarItem -> lands on /hosts/1/edit?tab=tools#corrald
  //    with tools tab active, #corrald scrolled into viewport and focused!
  // =========================================================================
  for (const [lang, theme, shotName] of [
    ['zh-CN', 'light', 'hostedit-corrald-1440-zh-light.png'],
    ['en', 'dark', 'hostedit-corrald-1440-en-dark.png'],
  ]) {
    await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
      width: 1440,
      height: 900,
      lang,
      theme,
      corraldMode: 'degraded',
      convoMode: 'mixed',
    })
    await waitFor('Boolean(document.querySelector(".wb-status-corrald"))', 'corrald status bar button')
    await evalJson('document.querySelector(".wb-status-corrald").click()')
    await waitFor(
      'location.pathname === "/hosts/1/edit" && document.getElementById("corrald") && document.activeElement?.id === "corrald"',
      `host edit #corrald focus (${lang}/${theme})`,
    )
    const landed = await evalJson(`(() => {
      const el = document.getElementById('corrald');
      const r = el.getBoundingClientRect();
      const activeTab = document.querySelector('[role="tab"][aria-selected="true"], .seg button[aria-pressed="true"]');
      return {
        pathname: location.pathname,
        hash: location.hash,
        activeTabText: activeTab ? activeTab.innerText.trim() : '',
        activeId: document.activeElement?.id || null,
        inViewport: r.top >= 0 && r.bottom <= window.innerHeight && r.height > 40,
        text: el.innerText,
      };
    })()`)
    assert.equal(landed.pathname, '/hosts/1/edit')
    assert.equal(landed.hash, '#corrald')
    assert.ok(
      lang === 'zh-CN' ? landed.activeTabText.includes('能力与工具') : landed.activeTabText.includes('Capabilities'),
      `expected tools tab to be active, got: ${landed.activeTabText}`,
    )
    assert.equal(landed.activeId, 'corrald', '#corrald card must receive focus')
    assert.equal(landed.inViewport, true, '#corrald card must be scrolled into viewport')
    assert.ok(landed.text.includes('0.4.2'), 'HostEdit tools page must retain full version info')
    await snap(shotName)
  }

  // =========================================================================
  // 4. Terminal.tsx status bar dividers (default dark + custom --wb-* Dracula theme)
  // =========================================================================
  await openPage('/t/sess-runbar', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'dark',
    corraldMode: 'degraded',
  })
  await waitFor('Boolean(document.querySelector(".wb-status-left .wb-status-corrald"))', 'terminal statusbar degraded')
  const termDegraded = await evalJson(measureStatusBarExpr)
  assert.ok(termDegraded.visibleCount >= 2)
  assert.equal(termDegraded.dividerCount, termDegraded.visibleCount - 1, 'Terminal.tsx dividers must equal visibleItems - 1')
  assert.equal(termDegraded.firstHasSep, false)
  assert.equal(termDegraded.sepInsideSession, false)
  await snap('terminal-statusbar-1440-dark.png')

  // Custom --wb-* scheme (Dracula): divider remains visible and distinct from chrome bg.
  await openPage('/t/sess-runbar', {
    width: 1440,
    height: 900,
    lang: 'en',
    theme: 'dark',
    termTheme: 'dracula',
    corraldMode: 'updating',
  })
  await waitFor('Boolean(document.querySelector(".wb-status-left .wb-status-corrald"))', 'terminal statusbar dracula')
  const termDracula = await evalJson(measureStatusBarExpr)
  assert.equal(termDracula.dividerCount, termDracula.visibleCount - 1)
  assert.equal(termDracula.corraldText, 'Helper daemon updating')
  assert.notEqual(termDracula.dividerBg, termDracula.barBg, 'custom --wb-* theme divider must contrast with status bar background')
  await snap('terminal-statusbar-dracula-1440.png')

  // =========================================================================
  // 5. Round 3: Live solo completed step (no duplicate header), Step-2 arrival
  //    (collapsed when untouched; preserved expanded + scroll when open),
  //    empty thinking / single edit / read / failed / waiting-approval,
  //    universal expanded-header !== child-row invariant, 44px mobile touch targets.
  // =========================================================================
  const assertExpandedGroupsNeverRepeatRows = async (ctxLabel) => {
    // Expand every collapsible .convo-work-head and verify header text !== any child row text.
    const report = await evalJson(`(() => {
      const visibleText = (el) => {
        const clone = el.cloneNode(true);
        clone.querySelectorAll('.sr-only, .convo-step-ok, .convo-step-running, .convo-failed, .convo-rejected, .convo-diff-stat, .convo-live-time').forEach((n) => n.remove());
        return clone.textContent.replace(/\\s+/g, ' ').trim().toLowerCase();
      };
      const results = [];
      for (const work of document.querySelectorAll('.convo-work')) {
        const head = work.querySelector(':scope > button.convo-work-head');
        if (!head) continue;
        if (head.getAttribute('aria-expanded') === 'false') head.click();
      }
      return results;
    })()`)
    void report
    await evalJson('new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')
    const check = await evalJson(`(() => {
      const visibleText = (el) => {
        const clone = el.cloneNode(true);
        clone.querySelectorAll('.sr-only, .convo-step-ok, .convo-step-running, .convo-failed, .convo-rejected, .convo-diff-stat, .convo-live-time').forEach((n) => n.remove());
        return clone.textContent.replace(/\\s+/g, ' ').trim().toLowerCase();
      };
      const groups = [];
      for (const work of document.querySelectorAll('.convo-work')) {
        const head = work.querySelector(':scope > button.convo-work-head');
        if (!head) continue;
        const headText = visibleText(head);
        const rows = [...work.querySelectorAll(':scope > .convo-work-body > .convo-step > .convo-step-head, :scope > .convo-work-body > .convo-step > .convo-thought-head > .convo-step-head, :scope > .convo-work-body > .convo-note')]
          .map((r) => visibleText(r))
          .filter(Boolean);
        groups.push({ workKey: work.dataset.work || '', headText, rows });
      }
      return groups;
    })()`)
    assert.ok(check.length > 0, `${ctxLabel}: expected at least one collapsible work group to check`)
    for (const g of check) {
      assert.ok(g.rows.length > 0, `${ctxLabel}/${g.workKey}: expanded group must render rows`)
      for (const row of g.rows) {
        assert.notEqual(
          g.headText,
          row,
          `${ctxLabel}/${g.workKey}: expanded header "${g.headText}" must not duplicate child row "${row}"`,
        )
      }
    }
    return check
  }

  // 5a. Live turn with 1 completed Bash step -> renders solo (phrase appears ONCE collapsed & expanded).
  //     Then Step 2 arrives while Step 1 is untouched -> group stays collapsed; expanding shows "1 条命令".
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'light',
    corraldMode: 'healthy',
    convoMode: 'liveSoloDone',
  })
  await waitFor('Boolean(document.querySelector(".convo-work.is-solo [data-tool=\'t-rewrite\']"))', 'live solo step')
  const soloCollapsed = await evalJson(`(() => {
    const phrase = '重写第 2、3 章并更新章节引用（保留旧版备份）';
    const body = document.body.innerText;
    return {
      count: (body.match(new RegExp(phrase.replace(/[.*+?^$|()\\[\\]{}\\\\]/g, '\\\\$&'), 'g')) || []).length,
      hasGroupHead: !!document.querySelector('.convo-work > .convo-work-head'),
      expanded: document.querySelector('[data-tool="t-rewrite"] > .convo-step-head')?.getAttribute('aria-expanded'),
    };
  })()`)
  assert.equal(soloCollapsed.count, 1, `live solo completed step must appear exactly once, got ${soloCollapsed.count}`)
  assert.equal(soloCollapsed.hasGroupHead, false, 'live solo completed step must NOT have a wrapping .convo-work-head')
  assert.equal(soloCollapsed.expanded, 'false')
  await snap('round3-solo-1440-zh-light.png')

  // Step 2 arrives while Step 1 output is NOT expanded -> newly formed group stays collapsed!
  await setServerState({ convoMode: 'liveSoloThenStep2', keepGen: true })
  await evalJson('window.dispatchEvent(new Event("focus"))')
  await waitFor('Boolean(document.querySelector(".convo-work > button.convo-work-head"))', 'solo->group transition (collapsed)')
  const groupCollapsed = await evalJson(`(() => {
    const head = document.querySelector('.convo-work > button.convo-work-head');
    return {
      expanded: head.getAttribute('aria-expanded'),
      headText: head.innerText.trim(),
      bodyPresent: !!document.querySelector('.convo-work-body'),
    };
  })()`)
  assert.equal(groupCollapsed.expanded, 'false', 'untouched solo->group must stay collapsed when Step 2 arrives')
  assert.equal(groupCollapsed.bodyPresent, false)
  assert.equal(groupCollapsed.headText, '重写第 2、3 章并更新章节引用（保留旧版备份）', 'collapsed group header summarizes completed Step 1 only')

  // Expanding the 2-step group switches header to "1 条命令" (no duplicate with Row 1!).
  const twoStepGroups = await assertExpandedGroupsNeverRepeatRows('liveSoloThenStep2-zh')
  assert.equal(twoStepGroups[0].headText, '1 条命令', `expanded 2-step group header should switch to count wording, got "${twoStepGroups[0].headText}"`)

  // 5b. Live solo step whose output IS expanded -> when Step 2 arrives, group auto-expands,
  //     Step 1 output remains open (not collapsed), and scroll position stays preserved!
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 820,
    height: 700,
    lang: 'en',
    theme: 'dark',
    corraldMode: 'healthy',
    convoMode: 'liveSoloDone',
  })
  await waitFor('Boolean(document.querySelector(".convo-work.is-solo [data-tool=\'t-rewrite\']"))', 'solo step 820 en')
  // Expand Step 1 output!
  await evalJson('document.querySelector("[data-tool=\'t-rewrite\'] > .convo-step-head").click()')
  await waitFor('Boolean(document.querySelector("[data-tool=\'t-rewrite\'] .convo-step-body"))', 'expanded solo step body')
  const soloOpenCount = await evalJson(`(() => {
    const phrase = '重写第 2、3 章并更新章节引用（保留旧版备份）';
    return (document.body.innerText.match(new RegExp(phrase.replace(/[.*+?^$|()\\[\\]{}\\\\]/g, '\\\\$&'), 'g')) || []).length;
  })()`)
  assert.equal(soloOpenCount, 1, 'expanded solo step phrase must still appear exactly once')
  await snap('round3-solo-820-en-dark.png')

  // Step 2 arrives while Step 1 output is open!
  await setServerState({ convoMode: 'liveSoloThenStep2', keepGen: true })
  await evalJson('window.dispatchEvent(new Event("focus"))')
  await waitFor('Boolean(document.querySelector(".convo-work > button.convo-work-head"))', 'solo->group transition (expanded)')
  const preserved = await evalJson(`(() => {
    const head = document.querySelector('.convo-work > button.convo-work-head');
    const step1Head = document.querySelector('[data-tool="t-rewrite"] > .convo-step-head');
    const step1Body = document.querySelector('[data-tool="t-rewrite"] .convo-step-body');
    const step2 = document.querySelector('[data-tool="t-step2"]');
    return {
      groupExpanded: head?.getAttribute('aria-expanded'),
      headText: head?.innerText.trim(),
      step1Expanded: step1Head?.getAttribute('aria-expanded'),
      step1BodyVisible: !!step1Body,
      step2Present: !!step2,
    };
  })()`)
  assert.equal(preserved.groupExpanded, 'true', 'group must stay expanded when Step 2 arrives while Step 1 output was open')
  assert.equal(preserved.step1Expanded, 'true', 'Step 1 must remain expanded when Step 2 arrives')
  assert.equal(preserved.step1BodyVisible, true, 'Step 1 output body must stay visible when Step 2 arrives')
  assert.equal(preserved.step2Present, true, 'Step 2 must be rendered inside expanded group')
  assert.equal(preserved.headText, '1 command', `English expanded group header must switch to "1 command", got "${preserved.headText}"`)
  await assertExpandedGroupsNeverRepeatRows('liveSoloThenStep2-en-preserved')

  // 5c. Round 3 Gallery: empty thinking + edit solo, TodoWrite + read solo, failed solo,
  //     single edit + thinking group (collapsed "改了 app.ts"/"edited app.ts" -> expanded "1 处修改"/"1 edit"),
  //     waiting-for-approval solo, universal no-duplicate check, AND 390px >= 44px touch targets!
  for (const cfg of [
    { width: 1440, height: 900, mobile: false, lang: 'zh-CN', theme: 'light', shot: 'round3-gallery-1440-zh-light.png' },
    { width: 1440, height: 900, mobile: false, lang: 'en', theme: 'dark', shot: 'round3-gallery-1440-en-dark.png' },
    { width: 390, height: 844, mobile: true, lang: 'zh-CN', theme: 'light', shot: 'round3-solo-390-zh-light.png' },
    { width: 390, height: 844, mobile: true, lang: 'en', theme: 'dark', shot: 'round3-gallery-390-en-dark.png' },
  ]) {
    await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
      width: cfg.width,
      height: cfg.height,
      mobile: cfg.mobile,
      lang: cfg.lang,
      theme: cfg.theme,
      corraldMode: 'healthy',
      convoMode: 'round3Gallery',
      agentStatus: 'blocked',
    })
    await waitFor('Boolean(document.querySelector("[data-tool=\'g-wait-solo\']"))', `round3Gallery ${cfg.width} ${cfg.lang}`)
    const gallery = await evalJson(`(() => {
      const soloIds = [...document.querySelectorAll('.convo-work.is-solo [data-tool]')].map((el) => el.getAttribute('data-tool'));
      const failStatus = document.querySelector('[data-tool="g-fail-solo"] [data-tool-status]')?.getAttribute('data-tool-status');
      const waitStatus = document.querySelector('[data-tool="g-wait-solo"] [data-tool-status]')?.getAttribute('data-tool-status');
      const waitText = document.querySelector('[data-tool="g-wait-solo"] > .convo-step-head')?.innerText.trim() || '';
      const grpHead = document.querySelector('.convo-work:not(.is-solo) > button.convo-work-head');
      const touchHeights = [...document.querySelectorAll('.convo-work-head, .convo-step-head')].map((el) => Math.round(el.getBoundingClientRect().height));
      return {
        soloIds,
        failStatus,
        waitStatus,
        waitText,
        collapsedGrpText: grpHead ? grpHead.innerText.trim() : null,
        minTouchHeight: touchHeights.length ? Math.min(...touchHeights) : 0,
      };
    })()`)
    assert.deepEqual(
      gallery.soloIds,
      ['g-edit-solo', 'g-read-solo', 'g-fail-solo', 'g-wait-solo'],
      `${cfg.width}/${cfg.lang}: empty-thinking+edit, todo+read, failed, and waiting-approval must all render solo`,
    )
    assert.equal(gallery.failStatus, 'failed', 'solo failed step must show failed status badge')
    assert.equal(gallery.waitStatus, 'waiting', 'solo waiting-for-approval step must show waiting status')
    assert.ok(
      cfg.lang === 'zh-CN' ? gallery.waitText.includes('等你批准') : gallery.waitText.includes('Awaiting approval'),
      `${cfg.width}/${cfg.lang}: waiting solo text mismatch: ${gallery.waitText}`,
    )
    assert.equal(
      gallery.collapsedGrpText,
      cfg.lang === 'zh-CN' ? '改了 app.ts' : 'edited app.ts',
      `${cfg.width}/${cfg.lang}: collapsed edit+thinking group must keep file summary`,
    )
    if (cfg.mobile) {
      assert.ok(
        gallery.minTouchHeight >= 44,
        `${cfg.width}/${cfg.lang}: mobile touch targets must be >= 44px, got ${gallery.minTouchHeight}px`,
      )
    }

    // Expand all groups and check universal no-duplicate invariant + expanded single-edit count wording.
    const expandedGroups = await assertExpandedGroupsNeverRepeatRows(`round3Gallery-${cfg.width}-${cfg.lang}`)
    assert.equal(
      expandedGroups[0].headText,
      cfg.lang === 'zh-CN' ? '1 处修改' : '1 edit',
      `${cfg.width}/${cfg.lang}: expanded single-edit+thinking header must switch to count wording`,
    )
    await snap(cfg.shot)
  }

  console.log('test-runbar-statusbar-e2e: PASS')
} finally {
  try {
    ws?.close()
  } catch {}
  endBrowser()
  server.close()
  removeTempDir(chromeUserDataDir)
}
