// Real headless Chromium E2E test for Hosts page "+ New session" entry and
// redesigned OpenPicker ("New" section first, concise copy, collapsible name input).
//
// Covers:
// 1. Single host: clicking "+ New session" opens OpenPicker directly (no menu) and
//    closing restores focus to "+ New session".
// 2. Multiple hosts: clicking "+ New session" opens Menu (popover on desktop, bottom
//    sheet on mobile) in the exact host-list order, unaffected by page search, with
//    duplicate-name disambiguation, scrollable when many hosts exist, and selecting
//    a host sends POST /api/sessions with the right host_id; closing Menu or OpenPicker
//    restores focus to "+ New session".
// 3. Empty running section: shown with "+ New session" and one secondary line when
//    hosts exist and sessions loaded empty; NOT shown while sessions loading, when
//    sessions failed, while searching, when no hosts exist, or when GettingStartedCard
//    is visible. Transitioning 0 <-> N sessions keeps the section header & button
//    mounted without losing focus.
// 4. OpenPicker: "New" section is first (before Running / herdr / tmux); row titles
//    omit redundant "New" while accessible names still convey creation; "Best for agents"
//    badge preserved; "Set a name" hidden when only plain shell is available; toggle
//    expands + focuses input (aria-expanded), collapsing clears text + error and never
//    sends a hidden name; server session_name_taken error keeps/forces input visible
//    with error; initial focus respects remembered choice without scrolling "New" out
//    of view unless the focused row itself is below the fold (tested on desktop & phone);
//    >100 tmux sessions still paginate & search cleanly.
// 5. Geometry matrix (390 / 820 / 1440 x zh-CN / en x light / dark):
//    zero horizontal overflow, touch hit targets >= 44px, header height matches
//    pre-change 24px, all 3 "New" rows visible on open, and all 3 description lines
//    occupy a single line with scrollWidth <= clientWidth.
// Optional: pass `--shots-dir=<dir>` to capture screenshots into `.brief/shots`.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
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

function createMockServerState() {
  const nowSec = Math.floor(Date.now() / 1000)

  let lang = 'zh-CN'
  let theme = 'light'
  let onboardingDismissed = true
  let hostsMode = 'multi' // 'single' | 'multi' | 'dups' | 'many' | 'empty' | 'plain'
  let sessionsMode = 'running' // 'running' | 'empty' | 'fail'
  let pickerMode = 'standard' // 'standard' | 'plain' | 'manyTmux' | 'conflict'
  let seq = 1
  const requests = []

  const gates = {
    hosts: { held: false, arrivals: 0, waiters: [] },
    sessions: { held: false, arrivals: 0, waiters: [] },
  }
  const passGate = (name, run) => {
    const g = gates[name]
    g.arrivals++
    if (!g.held) {
      run()
      return
    }
    g.waiters.push(run)
  }
  const releaseGate = (name, keepHeld = false) => {
    const g = gates[name]
    g.held = keepHeld
    const list = g.waiters.splice(0, g.waiters.length)
    for (const fn of list) fn()
  }
  const resetAllGates = () => {
    for (const k of Object.keys(gates)) {
      releaseGate(k, false)
      gates[k].arrivals = 0
    }
  }

  const baseHost = (id, name, address, extra = {}) => ({
    id,
    name,
    address,
    port: 22,
    username: 'ihainan',
    auth: 'key',
    credential_id: 1,
    host_key_trusted: true,
    corrald_running: true,
    last_connected_at: nowSec - id * 1800,
    capabilities: {
      herdr: 'installed',
      tmux: 'installed',
      os: 'linux',
      checked_at: nowSec - 30,
    },
    ...extra,
  })

  const makeHosts = () => {
    if (hostsMode === 'empty') return []
    if (hostsMode === 'single') {
      return [baseHost(101, '101', '192.168.100.101')]
    }
    if (hostsMode === 'plain') {
      return [
        baseHost(301, 'plain-edge', '10.0.0.99', {
          corrald_running: false,
          capabilities: { herdr: 'missing', tmux: 'missing', os: 'linux', checked_at: nowSec - 30 },
        }),
      ]
    }
    if (hostsMode === 'dups') {
      return [
        baseHost(1, 'prod', '10.0.1.10', { last_connected_at: nowSec - 600 }),
        baseHost(2, 'prod', '10.0.1.20', { last_connected_at: nowSec - 1200 }),
        baseHost(3, 'dev-box', '10.0.1.30', { last_connected_at: nowSec - 1800 }),
      ]
    }
    if (hostsMode === 'many') {
      return Array.from({ length: 24 }, (_, i) =>
        baseHost(10 + i, `node-${String(i + 1).padStart(2, '0')}`, `10.0.2.${10 + i}`, {
          last_connected_at: nowSec - (i + 1) * 300,
        }),
      )
    }
    // 'multi' (matches mock look closely)
    return [
      baseHost(101, '101', '192.168.100.101', { last_connected_at: nowSec - 120 }),
      baseHost(230, 'dev-230', '192.168.100.230', { last_connected_at: nowSec - 86400 * 10 }),
      baseHost(129, 'Home Services', '192.168.100.129', { last_connected_at: nowSec - 2400 }),
    ]
  }

  const makeSessions = () => {
    if (sessionsMode !== 'running') return []
    const nowMs = Date.now()
    const mkWs = (id, agent, status, title) => [
      {
        id: `ws-${id}`,
        label: 'main',
        number: 1,
        status: 'active',
        focused: true,
        agents: [
          {
            pane_id: 'w1:p1',
            agent,
            status,
            title,
            since: nowMs - 60_000,
            cwd: '/home/ihainan/work',
            session: `c-${id}`,
          },
        ],
      },
    ]
    if (hostsMode === 'single') {
      return [
        {
          id: 'sess-single-1',
          host_id: 101,
          host_name: '101',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'default',
          display_name: '',
          created_at: nowSec - 2520,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: '101',
          meta: {
            t: 'herdr',
            session: 'default',
            version: '0.9.5',
            waiting: 0,
            workspaces: mkWs('s1', 'claude', 'working', 'Refactor'),
          },
        },
      ]
    }
    return [
      {
        id: 'sess-home-1',
        host_id: 129,
        host_name: 'Home Services',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'default',
        display_name: '',
        created_at: nowSec - 2520,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '',
        meta: {
          t: 'herdr',
          session: 'default',
          version: '0.9.5',
          waiting: 0,
          workspaces: mkWs('h1', 'claude', 'idle', 'Home'),
        },
      },
      {
        id: 'sess-101-1',
        host_id: 101,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'zgcai',
        display_name: 'ZGCAI Services',
        created_at: nowSec - 2520,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '',
        meta: {
          t: 'herdr',
          session: 'zgcai',
          version: '0.9.5',
          waiting: 0,
          workspaces: mkWs('101-1', 'codex', 'working', 'ZGCAI'),
        },
      },
      {
        id: 'sess-101-2',
        host_id: 101,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'default',
        display_name: '',
        created_at: nowSec - 2500,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '',
        meta: {
          t: 'herdr',
          session: 'default',
          version: '0.9.5',
          waiting: 0,
          workspaces: mkWs('101-2', 'claude', 'working', 'Default'),
        },
      },
      {
        id: 'sess-101-3',
        host_id: 101,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'corral-ihainan-3',
        display_name: 'corral-ihainan-3',
        created_at: nowSec - 2480,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '',
        meta: {
          t: 'herdr',
          session: 'corral-ihainan-3',
          version: '0.9.5',
          waiting: 0,
          workspaces: mkWs('101-3', 'codex', 'working', 'Corral'),
        },
      },
    ]
  }

  const makePickerChoices = (hostId) => {
    const runningForHost =
      hostId === 101
        ? [
            { id: 'sess-101-1', kind: 'herdr', name: 'zgcai', display_name: 'ZGCAI Services', title: '', created_at: nowSec - 2520 },
            { id: 'sess-101-2', kind: 'herdr', name: 'default', display_name: '', title: '', created_at: nowSec - 2500 },
            { id: 'sess-101-3', kind: 'herdr', name: 'corral-ihainan-3', display_name: 'corral-ihainan-3', title: '', created_at: nowSec - 2480 },
          ]
        : []

    if (pickerMode === 'plain' || hostsMode === 'plain') {
      return {
        pending: 'pend-plain-1',
        running: [],
        choose: {
          tmux: false,
          herdr: false,
          unknown: false,
          tmux_sessions: [],
          herdr_sessions: [],
        },
      }
    }

    if (pickerMode === 'manyTmux') {
      const tmuxSessions = Array.from({ length: 125 }, (_, i) => ({
        id: `$${i + 1}`,
        name: `tmux-job-${String(i + 1).padStart(3, '0')}`,
        windows: (i % 3) + 1,
        attached: i === 0,
      }))
      return {
        pending: 'pend-many-1',
        running: runningForHost,
        choose: {
          tmux: true,
          herdr: true,
          unknown: false,
          tmux_socket: '',
          tmux_sessions: tmuxSessions,
          herdr_sessions: [
            { name: 'corral-ihainan', running: true, default: false },
            { name: 'from-ld', running: true, default: false },
          ],
        },
      }
    }

    return {
      pending: 'pend-std-1',
      running: runningForHost,
      choose: {
        tmux: true,
        herdr: true,
        unknown: false,
        tmux_socket: '',
        tmux_sessions: [
          { id: '$1', name: 'ops-shell', windows: 2, attached: false },
          { id: '$2', name: 'build-watch', windows: 1, attached: true },
        ],
        herdr_sessions: [
          { name: 'corral-ihainan', running: true, default: false },
          { name: 'from-ld', running: true, default: false },
          { name: '2', display_name: 'Life', running: false, default: false },
          { name: 'ccpaste1115', running: false, default: false },
          { name: 'corral-ihainan-2', running: false, default: false },
          { name: 'corraltest', running: false, default: false },
        ],
      },
    }
  }

  const handler = (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        if (body.lang !== undefined) lang = body.lang
        if (body.theme !== undefined) theme = body.theme
        if (body.onboardingDismissed !== undefined) onboardingDismissed = body.onboardingDismissed
        if (body.hostsMode !== undefined) hostsMode = body.hostsMode
        if (body.sessionsMode !== undefined) sessionsMode = body.sessionsMode
        if (body.pickerMode !== undefined) pickerMode = body.pickerMode
        if (body.resetGates) resetAllGates()
        if (body.clearRequests) requests.length = 0
        seq++
        sendJson(res, { ok: true })
      })
      return
    }
    if (p === '/api/_test/gate' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        const g = gates[body.name]
        if (!g) return sendJson(res, { error: 'unknown gate' }, 400)
        if (body.resetArrivals) g.arrivals = 0
        if (body.hold === true) g.held = true
        else if (body.hold === false) releaseGate(body.name, false)
        else if (body.release) releaseGate(body.name, g.held)
        sendJson(res, { ok: true, held: g.held, arrivals: g.arrivals, pending: g.waiters.length })
      })
      return
    }
    if (p === '/api/_test/gate' && req.method === 'GET') {
      const out = {}
      for (const [k, g] of Object.entries(gates)) {
        out[k] = { held: g.held, arrivals: g.arrivals, pending: g.waiters.length }
      }
      return sendJson(res, out)
    }
    if (p === '/api/_test/requests' && req.method === 'GET') {
      return sendJson(res, requests)
    }

    const me = { id: 1, username: 'ihainan', display_name: 'ihainan', role: 'admin', must_change_password: false }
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
      return sendJson(res, { onboardingDismissed })
    }
    if (p === '/api/me/webhooks' || p === '/api/me/tokens' || p === '/api/credentials' || p === '/api/shared') {
      return sendJson(res, [])
    }
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })

    if (p === '/api/hosts' && req.method === 'GET') {
      passGate('hosts', () => sendJson(res, makeHosts()))
      return
    }
    if (p === '/api/sessions' && req.method === 'GET') {
      passGate('sessions', () => {
        if (sessionsMode === 'fail') {
          sendJson(res, { error: 'internal', message: 'sessions store unavailable' }, 500)
          return
        }
        sendJson(res, makeSessions())
      })
      return
    }
    if (p === '/api/sessions' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        requests.push({ kind: 'post-sessions', body })
        const hostId = Number(body.host_id || 101)
        const hostObj = makeHosts().find((h) => h.id === hostId) || makeHosts()[0] || baseHost(hostId, `host-${hostId}`, '10.0.0.1')
        if (!body.open) {
          sendJson(res, makePickerChoices(hostId))
          return
        }
        if (
          pickerMode === 'conflict' &&
          (body.open.kind === 'herdr_new' || body.open.kind === 'tmux_new') &&
          body.open.name
        ) {
          sendJson(
            res,
            {
              error: 'session_name_taken',
              message:
                lang === 'zh-CN'
                  ? '已有同名会话，请换一个名称。'
                  : 'A session with that name already exists.',
              extra: { pending: 'pend-retry-2' },
            },
            409,
          )
          return
        }
        const isTmux = body.open.kind === 'tmux_new' || body.open.kind === 'tmux'
        const isShell = body.open.kind === 'shell'
        const muxName = body.open.name || (isTmux ? 'tmux-auto' : isShell ? '' : 'herdr-auto')
        sendJson(res, {
          id: `sess-opened-${requests.length}`,
          host_id: hostObj.id,
          host_name: hostObj.name,
          state: 'running',
          persistence: isShell ? 'none' : isTmux ? 'tmux' : 'herdr',
          mux_session: muxName,
          display_name: muxName,
          created_at: nowSec,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: hostObj.name,
          meta: isShell ? undefined : { t: isTmux ? 'tmux' : 'herdr', session: muxName, version: '0.9.5', waiting: 0, workspaces: [] },
        })
      })
      return
    }
    const sessMatch = /^\/api\/sessions\/([^/]+)$/.exec(p)
    if (sessMatch && req.method === 'GET') {
      const s = makeSessions().find((x) => x.id === sessMatch[1])
      return sendJson(res, s || { id: sessMatch[1], host_id: 101, host_name: '101', state: 'running', persistence: 'herdr', created_at: nowSec, viewers: 1, cols: 120, rows: 40, title: '101' })
    }
    return sendJson(res, {})
  }

  return { handler, requests }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-hosts-new-session-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'hosts-new-session-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const staticCache = new Map()
const readStaticCached = (filePath) => {
  let buf = staticCache.get(filePath)
  if (!buf) {
    buf = readFileSync(filePath)
    staticCache.set(filePath, buf)
  }
  return buf
}

const { handler: apiHandler } = createMockServerState()
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/')) return apiHandler(req, res)
  let filePath = join(serveDir, url.pathname === '/' ? 'index.html' : url.pathname)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(serveDir, 'index.html')
  const ext = extname(filePath)
  const isHashedAsset = url.pathname.startsWith('/assets/')
  res.writeHead(200, {
    'Content-Type': MIME[ext] || 'application/octet-stream',
    'Cache-Control': isHashedAsset ? 'public, max-age=31536000, immutable' : 'no-store',
  })
  res.end(readStaticCached(filePath))
})
server.keepAliveTimeout = 120_000
server.headersTimeout = 125_000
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

const pollDelay = (ms) => new Promise((r) => setTimeout(r, ms))

let ws = null
try {
  let chromeStderr = ''
  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60000)
    proc.stderr.on('data', (chunk) => {
      chromeStderr = (chromeStderr + chunk.toString()).slice(-4096)
      const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(chromeStderr)
      if (m) {
        clearTimeout(timer)
        resolveWs(m[1])
      }
    })
    proc.on('exit', (code, sig) => {
      clearTimeout(timer)
      rejectWs(new Error(`Chromium exited early (code=${code} sig=${sig}): ${chromeStderr}`))
    })
  })

  const cdpPort = new URL(wsUrl).port
  const target = await waitPageTarget(cdpPort, 20_000)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolveOpen, rejectOpen) => {
    ws.addEventListener('open', resolveOpen, { once: true })
    ws.addEventListener('error', rejectOpen, { once: true })
  })

  const pageTrouble = []
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Runtime.exceptionThrown') {
      pageTrouble.push(msg.params.exceptionDetails?.exception?.description || msg.params.exceptionDetails?.text)
    } else if (msg.method === 'Runtime.consoleAPICalled' && msg.params.type === 'error') {
      pageTrouble.push(msg.params.args?.map((a) => a.value ?? a.description).join(' '))
    }
    if (msg.id && pending.has(msg.id)) {
      const { resolve: resP, reject: rejP } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rejP(new Error(msg.error.message))
      else resP(msg.result)
    }
  })

  const cdp = (method, params = {}) =>
    new Promise((resP, rejP) => {
      const id = nextId++
      const timer = setTimeout(() => {
        if (pending.delete(id)) rejP(new Error(`CDP timeout: ${method} ${JSON.stringify(params)}`))
      }, 15_000)
      pending.set(id, {
        resolve: (v) => {
          clearTimeout(timer)
          resP(v)
        },
        reject: (e) => {
          clearTimeout(timer)
          rejP(e)
        },
      })
      ws.send(JSON.stringify({ id, method, params }))
    })

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('DOM.enable')
  await cdp('Network.enable')

  const evalJson = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) {
      throw new Error(`Page eval error: ${r.exceptionDetails.text || JSON.stringify(r.exceptionDetails)}`)
    }
    return r.result?.value
  }

  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await evalJson(`Boolean(${expr})`)) return
      await pollDelay(30)
    }
    const diag = await evalJson(`({
      path: location.pathname,
      ready: document.readyState,
      text: document.body?.innerText?.slice(0, 400),
      active: document.activeElement ? document.activeElement.tagName + '#' + document.activeElement.id + '.' + document.activeElement.className : null,
    })`).catch(() => null)
    throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)} trouble=${JSON.stringify(pageTrouble.slice(-6))})`)
  }

  const setState = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true)
  }

  const setGate = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/gate`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true)
    return res.json()
  }

  const getGates = async () => {
    const res = await fetch(`${baseUrl}/api/_test/gate`)
    return res.json()
  }

  const getRequests = async () => {
    const res = await fetch(`${baseUrl}/api/_test/requests`)
    return res.json()
  }

  const dispatchKey = async ({ key, code, keyCode, modifiers = 0, text }) => {
    const enterText = key === 'Enter' && !modifiers ? '\r' : text
    await cdp('Input.dispatchKeyEvent', {
      type: enterText ? 'keyDown' : 'rawKeyDown',
      key,
      code,
      windowsVirtualKeyCode: keyCode,
      nativeVirtualKeyCode: keyCode,
      modifiers,
      ...(enterText ? { text: enterText, unmodifiedText: enterText } : {}),
    })
    await cdp('Input.dispatchKeyEvent', {
      type: 'keyUp',
      key,
      code,
      windowsVirtualKeyCode: keyCode,
      nativeVirtualKeyCode: keyCode,
      modifiers,
    })
  }

  const setViewport = async (width, height, mobile, theme = 'light') => {
    await cdp('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: mobile ? 2 : 1,
      mobile,
    })
    await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    await cdp('Emulation.setEmulatedMedia', {
      features: [
        { name: 'pointer', value: mobile ? 'coarse' : 'fine' },
        { name: 'hover', value: mobile ? 'none' : 'hover' },
        { name: 'prefers-color-scheme', value: theme },
      ],
    })
    await waitViewportReady(evalJson, width, height, { mobile })
  }

  let originBooted = false
  let navSeq = 0
  const openHostsPage = async ({
    lang = 'zh-CN',
    theme = 'light',
    width = 1440,
    height = 900,
    mobile = false,
    hostsMode = 'multi',
    sessionsMode = 'running',
    pickerMode = 'standard',
    onboardingDismissed = true,
    seedStorage = {},
    resetGates = true,
    waitReady = true,
  } = {}) => {
    pageTrouble.length = 0
    await setState({
      lang,
      theme,
      hostsMode,
      sessionsMode,
      pickerMode,
      onboardingDismissed,
      resetGates,
      clearRequests: true,
    })
    await setViewport(width, height, mobile, theme)
    if (!originBooted) {
      await cdp('Page.navigate', { url: `${baseUrl}/?init=1` })
      await waitFor('document.readyState === "complete"', 'origin bootstrapped')
      originBooted = true
    }
    await evalJson(`(() => {
      window.__outgoing = true
      localStorage.clear()
      localStorage.setItem('corral.theme', ${JSON.stringify(theme)})
      localStorage.setItem('corral.lang', ${JSON.stringify(lang)})
      const seed = ${JSON.stringify(seedStorage || {})}
      for (const [k, v] of Object.entries(seed)) localStorage.setItem(k, v)
    })()`)
    await cdp('Page.navigate', { url: `${baseUrl}/?t=${++navSeq}` })
    await waitFor('!window.__outgoing && document.readyState === "complete" && !!document.querySelector(".hosts-page")', 'hosts page mounted')
    await waitFor(
      `document.documentElement.lang === ${JSON.stringify(lang)} && document.documentElement.dataset.theme === ${JSON.stringify(theme)}`,
      `lang=${lang} theme=${theme} applied`,
    )
    if (waitReady) {
      await waitFor('!document.querySelector(".loading")', 'hosts loaded')
    }
  }

  const saveShot = async (name) => {
    if (!shotsDirArg) return
    await waitGeometryStable(
      evalJson,
      `(() => {
        const p = document.querySelector('.dialog.picker') || document.querySelector('.menu') || document.querySelector('.dialog') || document.querySelector('.hosts-page')
        if (!p) return null
        const r = p.getBoundingClientRect()
        return { w: Math.round(r.width), h: Math.round(r.height), top: Math.round(r.top), left: Math.round(r.left) }
      })()`,
      `shot ${name}`,
    )
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  // ==========================================================================
  // 1. Single host: "+ New session" opens OpenPicker directly & restores focus
  // ==========================================================================
  await openHostsPage({ hostsMode: 'single', sessionsMode: 'running', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-new-btn")', 'single host new-session button visible')
  const singleAttrs = await evalJson(`(() => {
    const btn = document.querySelector('.hosts-new-btn')
    return {
      text: btn.textContent.trim(),
      hasPopup: btn.getAttribute('aria-haspopup'),
      expanded: btn.getAttribute('aria-expanded'),
    }
  })()`)
  assert.equal(singleAttrs.text, '新建会话')
  assert.equal(singleAttrs.hasPopup, null, 'single-host button must not declare aria-haspopup=menu')

  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".dialog.picker")', 'single host opens OpenPicker directly')
  assert.equal(await evalJson('!!document.querySelector(".menu")'), false, 'single host must not open host menu')
  const reqs1 = await getRequests()
  assert.equal(reqs1.filter((r) => r.kind === 'post-sessions').length, 1)
  assert.equal(reqs1.find((r) => r.kind === 'post-sessions').body.host_id, 101)

  // Close OpenPicker via Escape -> focus returns to "+ New session" button
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor('!document.querySelector(".dialog.picker")', 'OpenPicker closed via Escape')
  await waitFor('document.activeElement === document.querySelector(".hosts-new-btn")', 'focus returned to single-host new-session button')
  console.log('PASS: 1. Single host opens OpenPicker directly and restores focus on close')

  // ==========================================================================
  // 2. Multiple hosts: menu order, search independence, duplicate disambiguation,
  //    scrollable long list, selecting host sends right host_id, focus restore
  // ==========================================================================
  await openHostsPage({ hostsMode: 'multi', sessionsMode: 'running', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-new-btn[aria-haspopup=menu]")', 'multi-host menu button visible')
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".menu [role=menuitem]")', 'host menu opened')
  const menuLabels = await evalJson(`({
    menu: [...document.querySelectorAll('.menu [role=menuitem] .menu-item-label')].map((el) => el.textContent),
    page: [...document.querySelectorAll('li[data-host] .hosts-row-title')].map((el) => el.textContent),
  })`)
  assert.deepEqual(menuLabels.menu, menuLabels.page, 'menu host order must match host list order')

  // Escape closes menu and returns focus to "+ New session"
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor('!document.querySelector(".menu")', 'host menu closed via Escape')
  await waitFor('document.activeElement === document.querySelector(".hosts-new-btn")', 'focus returned after closing host menu')

  // Reopen menu, pick second host (dev-230, host_id=230), verify POST /api/sessions host_id
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".menu [role=menuitem]")', 'host menu reopened')
  await evalJson(`document.querySelectorAll('.menu [role=menuitem]')[1].click()`)
  await waitFor('!!document.querySelector(".dialog.picker")', 'OpenPicker opened for chosen host')
  const reqs2 = await getRequests()
  const post2 = reqs2.filter((r) => r.kind === 'post-sessions').at(-1)
  assert.equal(post2.body.host_id, 230, 'selecting dev-230 from menu must request host_id=230')
  const pickerTitle2 = await evalJson(`document.querySelector('.pick-head h2')?.textContent`)
  assert.match(pickerTitle2, /dev-230/)
  // Close OpenPicker -> focus returns to "+ New session" button
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor('!document.querySelector(".dialog.picker")', 'OpenPicker closed after multi-host pick')
  await waitFor('document.activeElement === document.querySelector(".hosts-new-btn")', 'focus returned to "+ New session" after closing multi-host OpenPicker')

  // Duplicate host names show disambiguating subtitles
  await openHostsPage({ hostsMode: 'dups', sessionsMode: 'empty', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-new-btn")', 'dup hosts new-session button visible')
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('document.querySelectorAll(".menu [role=menuitem]").length === 3', 'dup host menu rendered')
  const dupItems = await evalJson(`[...document.querySelectorAll('.menu [role=menuitem]')].map((el) => ({
    label: el.querySelector('.menu-item-label')?.textContent ?? '',
    hint: el.querySelector('.menu-hint')?.textContent ?? null,
  }))`)
  assert.deepEqual(dupItems, [
    { label: 'dev-box', hint: null },
    { label: 'prod', hint: 'ihainan@10.0.1.10' },
    { label: 'prod', hint: 'ihainan@10.0.1.20' },
  ])

  // Many hosts (24): menu scrolls inside viewport and is unaffected by page search filter
  await openHostsPage({ hostsMode: 'many', sessionsMode: 'running', width: 1440, height: 600, seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-search input")', 'search box visible for 24 hosts')
  await evalJson(`(() => {
    const inp = document.querySelector('.hosts-search input')
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(inp, '101')
    inp.dispatchEvent(new Event('input', { bubbles: true }))
  })()`)
  await waitFor('document.querySelectorAll("li[data-host]").length === 0 && document.querySelectorAll("[aria-labelledby=hosts-live-title] .hosts-item").length > 0', 'search filtered hosts while keeping running session match')
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('document.querySelectorAll(".menu [role=menuitem]").length === 24', 'menu still lists all 24 hosts despite page search')
  const manyGeom = await evalJson(`(() => {
    const m = document.querySelector('.menu')
    const r = m.getBoundingClientRect()
    return {
      top: r.top,
      bottom: r.bottom,
      vh: window.innerHeight,
      scrollH: m.scrollHeight,
      clientH: m.clientHeight,
      overflowY: getComputedStyle(m).overflowY,
    }
  })()`)
  assert.ok(manyGeom.top >= 0 && manyGeom.bottom <= manyGeom.vh + 1, `menu must stay within viewport: ${JSON.stringify(manyGeom)}`)
  assert.ok(manyGeom.scrollH > manyGeom.clientH, '24-host menu must scroll vertically')
  assert.ok(manyGeom.overflowY === 'auto' || manyGeom.overflowY === 'scroll')
  console.log('PASS: 2. Multi-host menu order, disambiguation, scrollability, search independence, and focus restore')

  // ==========================================================================
  // 3. Empty running section visibility conditions + no remount / focus loss
  // ==========================================================================
  // 3a. Empty sessions with hosts -> shown with one secondary line
  await openHostsPage({ hostsMode: 'multi', sessionsMode: 'empty', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-live-empty")', 'empty running line shown')
  assert.equal(await evalJson(`document.querySelector('.hosts-live-empty').textContent.trim()`), '没有正在运行的会话。')
  assert.equal(await evalJson('!!document.querySelector(".hosts-new-btn")'), true)
  assert.equal(await evalJson('!!document.querySelector("#hosts-live-title .hosts-sec-count")'), false, 'count hidden when 0 running')

  // 3b. Transition 0 -> N -> 0 keeps heading & button DOM nodes identical and preserves focus
  await evalJson(`(() => {
    window.__liveHeadEl = document.querySelector('#hosts-live-title')
    window.__liveBtnEl = document.querySelector('.hosts-new-btn')
    window.__liveBtnEl.focus()
  })()`)
  assert.equal(await evalJson('document.activeElement === window.__liveBtnEl'), true)
  await setState({ sessionsMode: 'running' })
  // Trigger refresh via visibilitychange
  await evalJson(`(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  })()`)
  await waitFor('document.querySelectorAll("[aria-labelledby=hosts-live-title] .hosts-item").length === 4', 'transitioned 0 -> 4 running sessions')
  const kept0ToN = await evalJson(`({
    sameHead: document.querySelector('#hosts-live-title') === window.__liveHeadEl,
    sameBtn: document.querySelector('.hosts-new-btn') === window.__liveBtnEl,
    stillFocused: document.activeElement === window.__liveBtnEl,
  })`)
  assert.deepEqual(kept0ToN, { sameHead: true, sameBtn: true, stillFocused: true }, '0 -> N must not remount header/button or lose focus')

  await setState({ sessionsMode: 'empty' })
  await evalJson(`document.dispatchEvent(new Event('visibilitychange'))`)
  await waitFor('!!document.querySelector(".hosts-live-empty")', 'transitioned 4 -> 0 running sessions')
  const keptNTo0 = await evalJson(`({
    sameHead: document.querySelector('#hosts-live-title') === window.__liveHeadEl,
    sameBtn: document.querySelector('.hosts-new-btn') === window.__liveBtnEl,
    stillFocused: document.activeElement === window.__liveBtnEl,
  })`)
  assert.deepEqual(keptNTo0, { sameHead: true, sameBtn: true, stillFocused: true }, 'N -> 0 must not remount header/button or lose focus')

  // 3c. Sessions loading (held at gate) -> must NOT show "No running sessions"
  await setState({ hostsMode: 'multi', sessionsMode: 'empty', resetGates: true })
  await setGate({ name: 'sessions', hold: true })
  await openHostsPage({ hostsMode: 'multi', sessionsMode: 'empty', resetGates: false, seedStorage: null })
  await waitFor('document.querySelectorAll("li[data-host]").length === 3', 'hosts loaded while sessions still in flight')
  const gateState = await getGates()
  assert.ok(gateState.sessions.pending >= 1, 'sessions request is held in flight')
  assert.equal(await evalJson('!!document.querySelector(".hosts-live-empty")'), false, 'must not show empty running while sessions loading')
  assert.equal(await evalJson('!!document.querySelector("#hosts-live-title")'), false, 'must not show running section while sessions loading')
  await setGate({ name: 'sessions', hold: false })
  await waitFor('!!document.querySelector(".hosts-live-empty")', 'empty running appears once sessions finishes loading empty')

  // 3d. Sessions failed -> must NOT show "No running sessions"
  await openHostsPage({ hostsMode: 'multi', sessionsMode: 'fail', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-stale-bar")', 'stale bar visible on sessions failure')
  assert.equal(await evalJson('!!document.querySelector(".hosts-live-empty")'), false, 'must not show empty running on sessions failure')

  // 3e. Searching -> must NOT show "No running sessions"
  await openHostsPage({ hostsMode: 'many', sessionsMode: 'empty', seedStorage: {} })
  await waitFor('!!document.querySelector(".hosts-live-empty")', 'empty running visible before search')
  await evalJson(`(() => {
    const inp = document.querySelector('.hosts-search input')
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(inp, 'node-01')
    inp.dispatchEvent(new Event('input', { bubbles: true }))
  })()`)
  await waitFor('!document.querySelector(".hosts-live-empty")', 'empty running hidden while searching')

  // 3f. No hosts -> must NOT show empty running section
  await openHostsPage({ hostsMode: 'empty', sessionsMode: 'empty', seedStorage: {} })
  await waitFor('!!document.querySelector("#hosts-empty-title")', 'no-hosts empty card visible')
  assert.equal(await evalJson('!!document.querySelector(".hosts-live-empty")'), false)

  // 3g. GettingStartedCard visible -> must NOT show empty running section
  await openHostsPage({ hostsMode: 'multi', sessionsMode: 'empty', onboardingDismissed: false, seedStorage: {} })
  await waitFor('!!document.querySelector(".onboarding-card")', 'GettingStartedCard visible')
  assert.equal(await evalJson('!!document.querySelector(".hosts-live-empty")'), false, 'must not show empty running while GettingStartedCard is visible')
  console.log('PASS: 3. Empty running section visibility conditions & zero-remount focus stability')

  // ==========================================================================
  // 4. OpenPicker: order, copy/a11y, Set a name toggle/clear/conflict,
  //    plain-only hides Set a name, initial focus + scrollTop, >100 tmux
  // ==========================================================================
  await openHostsPage({ hostsMode: 'single', sessionsMode: 'running', pickerMode: 'conflict', seedStorage: {} })
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".dialog.picker")', 'OpenPicker opened')

  // Section order: New -> Running -> herdr -> tmux
  const sectionIds = await evalJson(`[...document.querySelectorAll('.dialog.picker section.pick-group')].map((s) => s.getAttribute('aria-labelledby'))`)
  assert.deepEqual(sectionIds, ['pick-new', 'pick-running', 'pick-herdr', 'pick-tmux'])

  // Row titles + accessible names + recommendation badge
  const newRows = await evalJson(`[...document.querySelectorAll('[aria-labelledby=pick-new] .pick-item')].map((btn) => ({
    visibleTitle: btn.querySelector('.pick-title')?.textContent,
    srTitle: btn.querySelector('.sr-only')?.textContent,
    badge: btn.querySelector('.pick-rec-badge')?.textContent ?? null,
    sub: btn.querySelector('.pick-sub')?.textContent,
  }))`)
  assert.deepEqual(newRows, [
    {
      visibleTitle: 'herdr 会话',
      srTitle: '新建 herdr 会话',
      badge: '推荐跑智能体',
      sub: '多标签、可并排，关闭浏览器后继续运行',
    },
    {
      visibleTitle: 'tmux 会话',
      srTitle: '新建 tmux 会话',
      badge: null,
      sub: '关闭浏览器后继续运行',
    },
    {
      visibleTitle: '普通终端',
      srTitle: '新建普通终端',
      badge: null,
      sub: '断线后程序会结束，不显示在智能体页',
    },
  ])

  // Name input collapsed by default, aria-expanded="false"
  assert.equal(await evalJson(`document.querySelector('.pick-name-toggle')?.getAttribute('aria-expanded')`), 'false')
  assert.equal(await evalJson('!!document.querySelector("#pick-new-name-input")'), false)

  // Click "Set a name" -> expands and focuses input
  await evalJson(`document.querySelector('.pick-name-toggle').click()`)
  await waitFor('!!document.querySelector("#pick-new-name-input")', 'name input expanded')
  assert.equal(await evalJson(`document.querySelector('.pick-name-toggle')?.getAttribute('aria-expanded')`), 'true')
  assert.equal(await evalJson('document.activeElement === document.querySelector("#pick-new-name-input")'), true, 'clicking Set a name must focus the input')

  // Enter a name that triggers server conflict (session_name_taken)
  await evalJson(`(() => {
    const inp = document.querySelector('#pick-new-name-input')
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(inp, 'taken-name')
    inp.dispatchEvent(new Event('input', { bubbles: true }))
  })()`)
  await evalJson(`document.querySelectorAll('[aria-labelledby=pick-new] .pick-item')[0].click()`)
  await waitFor('!!document.querySelector(".pick-new-name .err")', 'server conflict error rendered')
  assert.equal(await evalJson('!!document.querySelector("#pick-new-name-input")'), true, 'input stays visible on name conflict error')
  assert.match(await evalJson(`document.querySelector('.pick-new-name .err').textContent`), /已有同名会话/)

  // Click "Set a name" again -> collapses, clears name + error; submitting sends NO name
  await evalJson(`document.querySelector('.pick-name-toggle').click()`)
  await waitFor('!document.querySelector("#pick-new-name-input")', 'name input collapsed')
  assert.equal(await evalJson(`document.querySelector('.pick-name-toggle')?.getAttribute('aria-expanded')`), 'false')
  await evalJson(`document.querySelectorAll('[aria-labelledby=pick-new] .pick-item')[0].click()`)
  await waitFor('location.pathname.startsWith("/t/")', 'submitted unnamed herdr_new after collapse')
  const postAfterCollapse = (await getRequests()).filter((r) => r.kind === 'post-sessions' && r.body.open).at(-1)
  assert.equal(postAfterCollapse.body.open.kind, 'herdr_new')
  assert.equal(postAfterCollapse.body.open.name, undefined, 'collapsed name input must never send previously typed name')

  // Plain-shell-only host hides "Set a name"
  await openHostsPage({ hostsMode: 'plain', sessionsMode: 'empty', pickerMode: 'plain', seedStorage: {} })
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".dialog.picker")', 'plain-only OpenPicker opened')
  assert.equal(await evalJson('!!document.querySelector(".pick-name-toggle")'), false, 'plain-only host must not show Set a name')
  assert.equal(await evalJson('document.querySelectorAll("[aria-labelledby=pick-new] .pick-item").length'), 1)

  // Initial focus + scrollTop behavior (desktop AND phone):
  // Case A: Remembered choice is in a lower section ("herdr:corral-ihainan") that is VISIBLE at scrollTop=0 ->
  // focus moves to it AND scrollTop stays 0 so "New" is never scrolled out of view.
  for (const vp of [
    { label: 'desktop-1440', width: 1440, height: 900, mobile: false },
    { label: 'phone-390', width: 390, height: 844, mobile: true },
  ]) {
    await openHostsPage({
      hostsMode: 'single',
      sessionsMode: 'running',
      pickerMode: 'standard',
      width: vp.width,
      height: vp.height,
      mobile: vp.mobile,
      seedStorage: { 'corral.u.1.lastOpen.101': JSON.stringify({ kind: 'herdr', name: 'corral-ihainan' }) },
    })
    await evalJson(`document.querySelector('.hosts-new-btn').click()`)
    await waitFor('!!document.querySelector(".dialog.picker")', `${vp.label} picker opened`)
    await waitFor('document.activeElement?.classList?.contains("last")', `${vp.label} initial focus moved to remembered choice`)
    const scrollInfo = await evalJson(`(() => {
      const dlg = document.querySelector('.dialog.picker')
      const dRect = dlg.getBoundingClientRect()
      const newSec = dlg.querySelector('[aria-labelledby=pick-new]')
      const nRect = newSec.getBoundingClientRect()
      const active = document.activeElement
      const aRect = active.getBoundingClientRect()
      return {
        scrollTop: dlg.scrollTop,
        newTopInView: nRect.top >= dRect.top - 1,
        newBottomInView: nRect.bottom <= dRect.bottom + 1,
        activeInView: aRect.top >= dRect.top - 1 && aRect.bottom <= dRect.bottom + 1,
      }
    })()`)
    assert.equal(scrollInfo.scrollTop, 0, `${vp.label}: scrollTop must remain 0 when remembered row is already visible (${JSON.stringify(scrollInfo)})`)
    assert.equal(scrollInfo.newTopInView && scrollInfo.newBottomInView, true, `${vp.label}: New section must stay fully visible`)
    assert.equal(scrollInfo.activeInView, true, `${vp.label}: remembered row must be in view`)
  }

  // Case A2: Remembered choice IS below the fold -> dialog scrolls just enough to keep focused row visible
  await openHostsPage({
    hostsMode: 'single',
    sessionsMode: 'running',
    pickerMode: 'manyTmux',
    width: 390,
    height: 700,
    mobile: true,
    seedStorage: { 'corral.u.1.lastOpen.101': JSON.stringify({ kind: 'tmux', name: 'tmux-job-060' }) },
  })
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".dialog.picker")', 'below-fold picker opened')
  await waitFor('document.activeElement?.classList?.contains("last")', 'below-fold remembered choice focused')
  const belowFoldInfo = await evalJson(`(() => {
    const dlg = document.querySelector('.dialog.picker')
    const dRect = dlg.getBoundingClientRect()
    const aRect = document.activeElement.getBoundingClientRect()
    return {
      scrollTop: dlg.scrollTop,
      activeInView: aRect.top >= dRect.top - 1 && aRect.bottom <= dRect.bottom + 1,
    }
  })()`)
  assert.ok(belowFoldInfo.scrollTop > 0 && belowFoldInfo.activeInView, `below-fold remembered row must scroll into view: ${JSON.stringify(belowFoldInfo)}`)

  // Case B: >100 tmux sessions -> pagination ("Show more") and search work, and
  // opening picker does NOT jump scroll down to .pick-search-input!
  await openHostsPage({ hostsMode: 'single', sessionsMode: 'running', pickerMode: 'manyTmux', width: 390, height: 700, mobile: true, seedStorage: {} })
  await evalJson(`document.querySelector('.hosts-new-btn').click()`)
  await waitFor('!!document.querySelector(".dialog.picker .pick-more")', 'many-tmux OpenPicker opened with Show more')
  await waitFor('document.activeElement === document.querySelector("[aria-labelledby=pick-new] .pick-item")', 'initial focus stays on first New item, not tmux search input')
  const manyTmuxState = await evalJson(`(() => {
    const dlg = document.querySelector('.dialog.picker')
    const countBefore = dlg.querySelectorAll('[aria-labelledby=pick-tmux] .pick-item').length
    return { scrollTop: dlg.scrollTop, countBefore }
  })()`)
  assert.equal(manyTmuxState.scrollTop, 0, 'opening >100 tmux picker must stay at top (New visible)')
  assert.equal(manyTmuxState.countBefore, 100)
  await evalJson(`document.querySelector('.pick-more').click()`)
  await waitFor('document.querySelectorAll("[aria-labelledby=pick-tmux] .pick-item").length === 125', 'Show more expands all 125 tmux sessions')
  await evalJson(`(() => {
    const inp = document.querySelector('.pick-search-input')
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    setter.call(inp, 'tmux-job-120')
    inp.dispatchEvent(new Event('input', { bubbles: true }))
  })()`)
  await waitFor('document.querySelectorAll("[aria-labelledby=pick-tmux] .pick-item").length === 1', 'tmux search filters to matching item')
  console.log('PASS: 4. OpenPicker order, copy/a11y, Set a name toggle/conflict, initial focus/scroll, >100 tmux')

  // ==========================================================================
  // 5. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark
  //    + Screenshot capture when --shots-dir is passed
  // ==========================================================================
  const viewports = [
    { width: 390, height: 844, mobile: true },
    { width: 820, height: 1180, mobile: true },
    { width: 1440, height: 900, mobile: false },
  ]
  for (const lang of ['zh-CN', 'en']) {
    for (const theme of ['light', 'dark']) {
      const langTag = lang === 'zh-CN' ? 'zh' : 'en'
      for (const vp of viewports) {
        const ctx = `[${vp.width} ${lang} ${theme}]`
        const takeShots =
          !!shotsDirArg &&
          ((lang === 'zh-CN' && theme === 'light') ||
            (lang === 'en' && theme === 'dark' && (vp.width === 390 || vp.width === 1440)))

        // 5a. Hosts page (with running sessions)
        await openHostsPage({
          lang,
          theme,
          width: vp.width,
          height: vp.height,
          mobile: vp.mobile,
          hostsMode: 'multi',
          sessionsMode: 'running',
          pickerMode: 'conflict',
          seedStorage: {},
        })
        await waitFor('!!document.querySelector(".hosts-new-btn")', `${ctx} hosts running ready`)
        const hostsGeom = await evalJson(`(() => {
          const doc = document.documentElement
          const head = document.querySelector('[aria-labelledby=hosts-live-title] .hosts-sec-head')
          const btn = document.querySelector('.hosts-new-btn')
          const hRect = head.getBoundingClientRect()
          const bRect = btn.getBoundingClientRect()
          return {
            overflowX: doc.scrollWidth - doc.clientWidth,
            headHeight: Math.round(hRect.height),
            btnHeight: Math.round(bRect.height),
            btnScrollW: btn.scrollWidth,
            btnClientW: btn.clientWidth,
          }
        })()`)
        assert.ok(hostsGeom.overflowX <= 1, `${ctx} hosts page horizontal overflow: ${JSON.stringify(hostsGeom)}`)
        assert.equal(hostsGeom.headHeight, 24, `${ctx} running section header height must stay 24px (got ${hostsGeom.headHeight})`)
        if (vp.mobile) {
          assert.ok(hostsGeom.btnHeight >= 44, `${ctx} touch "+ New session" height must be >= 44 (got ${hostsGeom.btnHeight})`)
        }
        assert.ok(hostsGeom.btnScrollW <= hostsGeom.btnClientW + 1, `${ctx} "+ New session" text must not clip`)
        if (takeShots) await saveShot(`hosts-running-${vp.width}-${langTag}-${theme}`)

        // 5b. Hosts menu open (multi-host)
        await evalJson(`document.querySelector('.hosts-new-btn').click()`)
        await waitFor('!!document.querySelector(".menu, .sheet-list")', `${ctx} host menu open`)
        const menuOverflow = await evalJson(`document.documentElement.scrollWidth - document.documentElement.clientWidth`)
        assert.ok(menuOverflow <= 1, `${ctx} host menu caused horizontal overflow (${menuOverflow})`)
        if (takeShots) await saveShot(`hosts-menu-${vp.width}-${langTag}-${theme}`)

        // Pick host 101 from menu -> opens OpenPicker
        await evalJson(`document.querySelectorAll('.menu [role=menuitem], .sheet-list [role=menuitem]')[0].click()`)
        await waitFor('!!document.querySelector(".dialog.picker")', `${ctx} OpenPicker opened`)
        await waitFor('document.activeElement?.classList?.contains("pick-item")', `${ctx} OpenPicker initial focus settled`)

        const pickerGeom = await evalJson(`(() => {
          const doc = document.documentElement
          const dlg = document.querySelector('.dialog.picker')
          const dRect = dlg.getBoundingClientRect()
          const newItems = [...dlg.querySelectorAll('[aria-labelledby=pick-new] .pick-item')]
          const toggle = dlg.querySelector('.pick-name-toggle')
          const tRect = toggle.getBoundingClientRect()
          const items = newItems.map((btn) => {
            const r = btn.getBoundingClientRect()
            const sub = btn.querySelector('.pick-sub')
            const sRect = sub.getBoundingClientRect()
            const lh = parseFloat(getComputedStyle(sub).lineHeight)
            return {
              title: btn.querySelector('.pick-title')?.textContent,
              subText: sub.textContent,
              inDialog: r.top >= dRect.top - 1 && r.bottom <= dRect.bottom + 1,
              inViewport: r.top >= 0 && r.bottom <= window.innerHeight + 1,
              subHeight: sRect.height,
              subLineHeight: lh,
              subScrollW: sub.scrollWidth,
              subClientW: sub.clientWidth,
            }
          })
          return {
            overflowX: doc.scrollWidth - doc.clientWidth,
            dlgScrollTop: dlg.scrollTop,
            toggleHeight: Math.round(tRect.height),
            itemCount: items.length,
            items,
          }
        })()`)
        assert.ok(pickerGeom.overflowX <= 1, `${ctx} picker horizontal overflow: ${pickerGeom.overflowX}`)
        assert.equal(pickerGeom.itemCount, 3, `${ctx} expected 3 new-session items`)
        if (vp.mobile) {
          assert.ok(pickerGeom.toggleHeight >= 44, `${ctx} touch "Set a name" height must be >= 44 (got ${pickerGeom.toggleHeight})`)
        }
        for (const it of pickerGeom.items) {
          assert.equal(it.inDialog && it.inViewport, true, `${ctx} new item "${it.title}" must be fully visible: ${JSON.stringify(it)}`)
          assert.ok(
            it.subHeight <= it.subLineHeight * 1.35,
            `${ctx} sub "${it.subText}" wrapped onto multiple lines: height=${it.subHeight} lh=${it.subLineHeight}`,
          )
          assert.ok(
            it.subScrollW <= it.subClientW + 1,
            `${ctx} sub "${it.subText}" clipped horizontally: scrollW=${it.subScrollW} clientW=${it.subClientW}`,
          )
        }
        if (takeShots) await saveShot(`picker-default-${vp.width}-${langTag}-${theme}`)

        // 5c. OpenPicker with name input expanded + conflict error screenshots
        if (takeShots) {
          await evalJson(`document.querySelector('.pick-name-toggle').click()`)
          await waitFor('!!document.querySelector("#pick-new-name-input")', `${ctx} name input open for shot`)
          await saveShot(`picker-name-open-${vp.width}-${langTag}-${theme}`)

          await evalJson(`(() => {
            const inp = document.querySelector('#pick-new-name-input')
            const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
            setter.call(inp, 'my-session')
            inp.dispatchEvent(new Event('input', { bubbles: true }))
          })()`)
          await evalJson(`document.querySelectorAll('[aria-labelledby=pick-new] .pick-item')[0].click()`)
          await waitFor('!!document.querySelector(".pick-new-name .err")', `${ctx} conflict error for shot`)
          await saveShot(`picker-name-error-${vp.width}-${langTag}-${theme}`)
        }

        // 5d. Hosts page (empty running sessions)
        if (takeShots) {
          await openHostsPage({
            lang,
            theme,
            width: vp.width,
            height: vp.height,
            mobile: vp.mobile,
            hostsMode: 'multi',
            sessionsMode: 'empty',
            seedStorage: {},
          })
          await waitFor('!!document.querySelector(".hosts-live-empty")', `${ctx} empty running ready`)
          await saveShot(`hosts-empty-${vp.width}-${langTag}-${theme}`)
        }
      }
    }
  }
  console.log('PASS: 5. Geometry matrix (390/820/1440 x zh-CN/en x light/dark)' + (shotsDirArg ? ` + shots saved to ${shotsDirArg}` : ''))
  console.log('test-hosts-new-session-e2e: all tests passed')
} finally {
  try {
    ws?.close()
  } catch {}
  try {
    proc.kill('SIGTERM')
  } catch {}
  await new Promise((r) => server.close(r))
  removeTempDir(chromeUserDataDir)
}
