// Real headless Chromium E2E test for the unified NewAgentDialog:
// 1. Entry points (+, command palette, Alt+N, cross-page Alt+N, host-targeted palette)
//    all open the same .new-agent-dialog; .quick-new never exists.
// 2. Smart defaults match the currently viewed conversation (session + dir);
//    host-targeted open never leaks another host's directory;
//    opening and pressing Enter launches with the expected session, dir, and agent,
//    and rapid double-Enter sends only 1 POST /api/sessions/:id/agents request.
// 3. Keyboard rules: initial focus on checked agent card (no soft keyboard on touch),
//    digits 1-5 select only in card group without launching, canonical card order,
//    Enter on Session/Model opens dropdown without launching, Enter in Folder submits
//    form when valid, Enter in Textarea inserts newline, Ctrl+Enter submits from anywhere,
//    IME composition Enter never submits, preflight failure disables submit & blocks Enter
//    and displays the reason under the corresponding field.
// 4. Folder controls: home path displays as ~/..., unfocused long path keeps tail visible
//    without overlapping inline buttons, recent-folders <Menu> selects a dir (and hides
//    arrow when empty), Browse opens RemoteDirPickerDialog and returns focus on close,
//    Choose a worktree opens WorktreePickerDialog and returns focus on close.
// 5. Loading launch-info / models causes zero height jump on the Model field.
// 6. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3 agents:
//    equal card heights, 3+2 / 2x2 / 1-row phone grid, every text scrollWidth <= clientWidth
//    (excluding dir box, separately checked for tail visibility & non-overlap), zero horizontal
//    overflow, touch hit targets >= 44px on coarse pointer viewports.
// Optional: pass `--shots-dir=<dir>` to capture screenshots into `.brief/shots`.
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

const LONG_DIR_PATH = '/home/ihainan/shared/projects/corral-monorepo-workspace/packages/web/src/components/terminal'
const CUR_CONVO_DIR = '/home/ihainan/shared/projects/corral-work'
const BETA_DIR = '/srv/beta-service'

function createMockServerState() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)

  let lang = 'zh-CN'
  let theme = 'light'
  let agentCount = 5 // 5 | 4 | 3
  let preflightMode = 'ok' // 'ok' | 'missing_dir' | 'missing_agent' | 'no_mux'
  let launchInfoDelayMs = 0
  let modelsDelayMs = 0
  let startDelayMs = 0
  let host1RecentDirs = [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH]
  let seq = 1
  const requests = []

  const agentsMapForCount = (count) => {
    if (count === 3) {
      return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'missing', agy: 'missing', pi: 'missing' }
    }
    if (count === 4) {
      return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'missing', pi: 'missing' }
    }
    return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'installed', pi: 'missing' }
  }

  const makeHosts = () => {
    const aMap = agentsMapForCount(agentCount)
    return [
      {
        id: 1,
        name: '101',
        address: '10.0.0.101',
        port: 22,
        username: 'ihainan',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 30,
        capabilities: {
          herdr: preflightMode === 'no_mux' ? 'missing' : 'installed',
          tmux: preflightMode === 'no_mux' ? 'missing' : 'installed',
          agents: aMap,
          checked_at: nowSec - 10,
        },
      },
      {
        id: 2,
        name: 'beta-host',
        address: '10.0.0.102',
        port: 22,
        username: 'deploy',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 120,
        capabilities: {
          herdr: 'installed',
          tmux: 'installed',
          agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
          checked_at: nowSec - 10,
        },
      },
    ]
  }

  const makeSessions = () => [
    {
      id: 'sess-a1',
      host_id: 1,
      host_name: '101',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'main',
      display_name: 'Main',
      created_at: nowSec - 1800,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: '101',
      meta: {
        t: 'herdr',
        session: 'main',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-a1',
            label: 'corral-api',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'API Cleanup',
                since: nowMs - 60_000,
                cwd: host1RecentDirs[1] ?? '/home/ihainan/shared/projects/corral-api',
                session: 'c-a1',
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-a2',
      host_id: 1,
      host_name: '101',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'work',
      display_name: 'Work',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: '101',
      meta: {
        t: 'herdr',
        session: 'work',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-a2',
            label: 'corral-work',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w2:p1',
                agent: 'claude',
                status: 'idle',
                title: 'Dialog Redesign',
                since: nowMs - 20_000,
                cwd: host1RecentDirs[0] ?? CUR_CONVO_DIR,
                session: 'c-a2',
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-b',
      host_id: 2,
      host_name: 'beta-host',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'beta',
      display_name: 'Beta',
      created_at: nowSec - 600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'beta-host',
      meta: {
        t: 'herdr',
        session: 'beta',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-b1',
            label: 'beta-service',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w3:p1',
                agent: 'codex',
                status: 'idle',
                title: 'Beta Worker',
                since: nowMs - 40_000,
                cwd: BETA_DIR,
                session: 'c-b1',
              },
            ],
          },
        ],
      },
    },
  ]

  const makeConversation = (sid, pane) => {
    const isB = sid === 'sess-b'
    const cwd = isB ? BETA_DIR : sid === 'sess-a1' ? '/home/ihainan/shared/projects/corral-api' : CUR_CONVO_DIR
    return {
      available: true,
      bind: { pane: pane || 'w2:p1', pid: 4100, start: 100, session: `c-${sid}`, agent: isB ? 'codex' : 'claude' },
      agent_status: 'idle',
      title: isB ? 'Beta Worker' : 'Dialog Redesign',
      gen: seq,
      rev: seq,
      older: false,
      running: [],
      entries: [
        {
          seq: 1,
          rev: 1,
          id: 'u-1',
          role: 'user',
          ts: new Date(nowMs - 60_000).toISOString(),
          parts: [{ kind: 'text', text: `Working in ${cwd}` }],
        },
        {
          seq: 2,
          rev: 1,
          id: 'a-1',
          role: 'assistant',
          ts: new Date(nowMs - 30_000).toISOString(),
          parts: [{ kind: 'text', text: 'Ready for the next task.' }],
        },
      ],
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
        if (body.agentCount !== undefined) agentCount = body.agentCount
        if (body.preflightMode !== undefined) preflightMode = body.preflightMode
        if (body.launchInfoDelayMs !== undefined) launchInfoDelayMs = body.launchInfoDelayMs
        if (body.modelsDelayMs !== undefined) modelsDelayMs = body.modelsDelayMs
        if (body.startDelayMs !== undefined) startDelayMs = body.startDelayMs
        if (body.host1RecentDirs !== undefined) host1RecentDirs = body.host1RecentDirs
        if (body.clearRequests) requests.length = 0
        seq++
        sendJson(res, { ok: true, seq })
      })
      return
    }
    if (p === '/api/_test/requests' && req.method === 'GET') {
      return sendJson(res, requests)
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
      return sendJson(res, { seq, prefs: { lang, theme, onboardingDismissed: true } })
    }
    if (p === '/api/hosts') return sendJson(res, makeHosts())
    if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSessions())

    const sessMatch = /^\/api\/sessions\/([^/]+)(?:\/(.*))?$/.exec(p)
    if (sessMatch) {
      const sid = sessMatch[1]
      const rest = sessMatch[2] || ''
      const s = makeSessions().find((x) => x.id === sid)
      if (!rest) return sendJson(res, s || makeSessions()[0])
      if (rest === 'conversation') return sendJson(res, makeConversation(sid, url.searchParams.get('pane') || 'w2:p1'))
      if (rest === 'conversation/turns') {
        return sendJson(res, { gen: seq, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
      }
      if (rest === 'screen') return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })

      if (rest === 'agent-launch-info') {
        const respond = () => {
          const aMap = agentsMapForCount(agentCount)
          const preflight = {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            agents: { ...aMap },
            checked_at: Math.floor(Date.now() / 1000),
          }
          if (preflightMode === 'missing_dir') {
            preflight.dir_ok = false
            preflight.dir_error = 'not_found'
          } else if (preflightMode === 'missing_agent') {
            preflight.agents = { ...aMap, claude: 'missing' }
          } else if (preflightMode === 'all_missing') {
            preflight.agents = { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' }
          } else if (preflightMode === 'no_mux') {
            preflight.backend_ok = false
            preflight.backend_error = 'no_mux'
          }
          sendJson(res, {
            models: {
              claude: { model: 'sonnet', effort: 'high', source: 'settings' },
              codex: { model: 'gpt-5.3-codex', effort: 'high', source: 'config' },
              devin: { model: 'swe-2', source: 'config' },
              opencode: { model: 'deepseek-v4-pro', source: 'config' },
              agy: { model: 'gemini-4-neon', effort: 'high', source: 'config' },
            },
            preflight,
          })
        }
        if (launchInfoDelayMs > 0) setTimeout(respond, launchInfoDelayMs)
        else respond()
        return
      }

      if (rest === 'agent-models') {
        const kind = url.searchParams.get('kind') || 'claude'
        const respond = () => {
          const catalog = {
            claude: [
              { value: 'sonnet', label: 'Sonnet 4.6', desc: 'Balanced' },
              { value: 'opus', label: 'Opus 4.6', desc: 'Deep reasoning' },
              { value: 'haiku', label: 'Haiku 4.5', desc: 'Fast' },
            ],
            codex: [
              { value: 'gpt-5.3-codex', label: 'gpt-5.3-codex', desc: 'Default coding' },
              { value: 'o4-mini', label: 'o4-mini', desc: 'Fast reasoning' },
            ],
            devin: [{ value: 'swe-2', label: 'swe-2' }],
            opencode: [{ value: 'deepseek-v4-pro', label: 'deepseek-v4-pro' }],
            agy: [{ value: 'gemini-4-neon', label: 'gemini-4-neon' }],
          }
          sendJson(res, {
            models: catalog[kind] || [],
            source: 'detected',
            can_refresh: true,
          })
        }
        if (modelsDelayMs > 0) setTimeout(respond, modelsDelayMs)
        else respond()
        return
      }

      if (rest === 'agent-sessions') {
        return sendJson(res, {
          sessions: [
            {
              id: 'claude-sess-001',
              kind: 'claude',
              dir: CUR_CONVO_DIR,
              modified: nowMs - 15 * 60_000,
              title: 'Merge Quick-New overlay into NewAgentDialog',
              first: 'Merge the Quick-New overlay into a single NewAgentDialog with clean layout',
            },
            {
              id: 'codex-sess-002',
              kind: 'codex',
              dir: '/home/ihainan/shared/projects/corral-api',
              modified: nowMs - 2 * 3600_000,
              title: 'Verify preflight agent-launch-info contract',
              first: 'Check preflight directory and agent checks on remote host',
            },
            {
              id: 'devin-sess-003',
              kind: 'devin',
              dir: LONG_DIR_PATH,
              modified: nowMs - 26 * 3600_000,
              title: 'Audit mobile touch target dimensions',
              first: 'Check all interactive controls are at least 44px on mobile',
            },
          ],
          warnings: [],
        })
      }

      if (rest === 'files') {
        const reqPath = url.searchParams.get('path') || '/home/ihainan'
        return sendJson(res, {
          path: reqPath,
          entries: [
            { name: 'projects', dir: true, size: 0, mtime: nowSec - 300 },
            { name: 'corral-work', dir: true, size: 0, mtime: nowSec - 100 },
            { name: 'README.md', dir: false, size: 1200, mtime: nowSec - 500 },
          ],
          truncated: false,
        })
      }

      if (rest === 'git/worktrees') {
        return sendJson(res, {
          repo: true,
          dir: CUR_CONVO_DIR,
          main_path: CUR_CONVO_DIR,
          current_path: CUR_CONVO_DIR,
          worktrees: [
            { path: CUR_CONVO_DIR, branch: 'main', main: true },
            { path: '/home/ihainan/shared/projects/corral-wt-dialog', branch: 'feat/new-agent-dialog' },
          ],
        })
      }

      if (rest === 'agents' && req.method === 'POST') {
        void readBody(req).then((raw) => {
          const body = JSON.parse(raw || '{}')
          requests.push({ kind: 'start-agent', sid, body })
          const reply = () => sendJson(res, { pane: `w9:p${requests.length}`, prompt_sent: false })
          if (startDelayMs > 0) setTimeout(reply, startDelayMs)
          else reply()
        })
        return
      }
    }

    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') return sendJson(res, [])
    return sendJson(res, {})
  }

  return { handler, requests }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-new-agent-dialog-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'new-agent-dialog-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const { handler: apiHandler } = createMockServerState()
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

// A test stopped from outside (a time limit, Ctrl+C) never reaches its finally: the browser goes with it.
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

  // What the page said and what it is still waiting for, told when a wait runs out.
  const pageTrouble = []
  const openRequests = new Map()
  const notePageEvent = ({ method, params }) => {
    if (method === 'Runtime.exceptionThrown') pageTrouble.push(params.exceptionDetails?.exception?.description || params.exceptionDetails?.text)
    else if (method === 'Runtime.consoleAPICalled' && params.type === 'error') pageTrouble.push(params.args?.map((a) => a.value ?? a.description).join(' '))
    else if (method === 'Network.requestWillBeSent') openRequests.set(params.requestId, params.request.url)
    else if (method === 'Network.loadingFinished') openRequests.delete(params.requestId)
    else if (method === 'Network.loadingFailed') {
      pageTrouble.push(`${params.errorText} ${openRequests.get(params.requestId) ?? ''}`)
      openRequests.delete(params.requestId)
    }
  }
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Page.javascriptDialogOpening') {
      ws.send(JSON.stringify({ id: nextId++, method: 'Page.handleJavaScriptDialog', params: { accept: true } }))
      return
    }
    notePageEvent(msg)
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
      await pollDelay(40)
    }
    const diag = await evalJson(`({
      path: location.pathname + location.search,
      ready: document.readyState,
      text: document.body?.innerText?.slice(0, 300),
      active: document.activeElement ? document.activeElement.tagName + '#' + document.activeElement.id + '.' + document.activeElement.className : null,
      submitDisabled: document.querySelector('.new-agent-dialog button[type="submit"]')?.disabled,
      err: document.querySelector('.new-agent-err')?.textContent,
      fieldErr: [...document.querySelectorAll('.new-agent-field-err')].map((e) => e.textContent),
      modelText: document.querySelector('.new-agent-model-trigger')?.textContent,
    })`).catch(() => null)
    const reqs = await getRequests().catch(() => null)
    throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)} reqs=${JSON.stringify(reqs)} trouble=${JSON.stringify(pageTrouble.slice(-8))} open=${JSON.stringify([...openRequests.values()].slice(-12))})`)
  }

  const waitForFn = async (fn, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await fn()) return
      await pollDelay(40)
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  const setState = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true)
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

  let navSeq = 0
  const openAgentsPage = async ({
    lang = 'zh-CN',
    theme = 'light',
    width = 1440,
    height = 900,
    mobile = false,
    agentCount = 5,
    preflightMode = 'ok',
    launchInfoDelayMs = 0,
    modelsDelayMs = 0,
    startDelayMs = 0,
    host1RecentDirs = [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH],
    route = '/agents?s=sess-a2&pane=w2%3Ap1',
    seedStorage = null,
  } = {}) => {
    await setState({
      lang,
      theme,
      agentCount,
      preflightMode,
      launchInfoDelayMs,
      modelsDelayMs,
      startDelayMs,
      host1RecentDirs,
      clearRequests: true,
    })
    await setViewport(width, height, mobile, theme)
    await evalJson(`(() => {
      window.__outgoing = true;
      try {
        localStorage.clear();
        const seed = ${JSON.stringify(seedStorage)};
        if (seed) for (const [k, v] of Object.entries(seed)) localStorage.setItem(k, v);
      } catch {}
    })()`)
    const sep = route.includes('?') ? '&' : '?'
    await cdp('Page.navigate', { url: `${baseUrl}${route}${sep}_r=${++navSeq}` })
    await waitFor(
      `!window.__outgoing && Boolean(document.querySelector('.convo-side, .agents-list, .composer, .term-bar, .hosts-page'))`,
      `route ${route} loaded (${width}x${height} ${lang} ${theme})`,
    )
    if (route.startsWith('/agents')) {
      if (!mobile) {
        await waitFor(
          `Boolean(document.querySelector('.list-new-btn'))`,
          `agents list + button ready (${width}x${height})`,
        )
      }
      if (route.includes('s=sess-a2')) {
        await waitFor(
          `Boolean(document.querySelector('.composer') || document.querySelector('.term-bar'))`,
          `active conversation sess-a2 loaded`,
        )
      }
    }
    await waitViewportReady(evalJson, width, height, { mobile })
  }

  const assertNoQuickNew = async (ctx) => {
    const hasQuick = await evalJson(`Boolean(document.querySelector('.quick-new, .dialog.quick-new'))`)
    assert.equal(hasQuick, false, `${ctx}: .quick-new must never exist`)
  }

  const waitForDialogOpen = async (ctx) => {
    await waitFor(
      `Boolean(document.querySelector('.new-agent-dialog')) && Boolean(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]'))`,
      `${ctx}: NewAgentDialog open with checked radio`,
    )
    await assertNoQuickNew(ctx)
  }

  const closeDialogViaEsc = async (ctx) => {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-dialog')`, `${ctx}: dialog closed`)
  }

  const shot = async (name) => {
    if (!shotsDirArg) return
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  // =========================================================================
  // 1. Entry points: +, command palette, Alt+N, cross-page Alt+N, host-target
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false })
  await cdp('Page.bringToFront')

  // 1a. Click '+' button in sidebar
  await evalJson(`document.querySelector('.list-new-btn').click()`)
  await waitForDialogOpen('sidebar + button')
  await closeDialogViaEsc('sidebar + button')

  // 1b. Command palette (Ctrl+Shift+K on Linux) -> "New agent"
  await dispatchKey({ key: 'K', code: 'KeyK', keyCode: 75, modifiers: 2 | 8 })
  await waitFor(`Boolean(document.querySelector('.palette [role="combobox"]'))`, 'command palette opened')
  await evalJson(`(() => {
    const inp = document.querySelector('.palette [role="combobox"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'New agent');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.palette [role="option"]')].some((el) => el.textContent.includes('New agent'))`,
    'palette shows New agent option',
  )
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.palette [role="option"]')].find((el) => el.textContent.trim().startsWith('New agent') && !el.textContent.includes(' on '));
    if (!opt) throw new Error('New agent palette option not found');
    opt.click();
  })()`)
  await waitForDialogOpen('command palette New agent')
  await closeDialogViaEsc('command palette New agent')

  // 1c. Command palette -> host-targeted ("New agent on beta-host") must NOT leak host 1's dir
  await dispatchKey({ key: 'K', code: 'KeyK', keyCode: 75, modifiers: 2 | 8 })
  await waitFor(`Boolean(document.querySelector('.palette [role="combobox"]'))`, 'command palette opened for host target')
  await evalJson(`(() => {
    const inp = document.querySelector('.palette [role="combobox"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'beta-host');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.palette [role="option"]')].some((el) => el.textContent.includes('beta-host') && el.textContent.toLowerCase().includes('new agent'))`,
    'palette shows New agent on beta-host option',
  )
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.palette [role="option"]')].find((el) => el.textContent.includes('beta-host') && el.textContent.toLowerCase().includes('new agent'));
    opt.click();
  })()`)
  await waitForDialogOpen('command palette host-targeted')
  const betaState = await evalJson(`({
    sessionText: document.getElementById('new-agent-session-select')?.textContent || document.querySelector('.new-agent-session-static')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
    dirTitle: document.getElementById('new-agent-dir-input')?.title || '',
  })`)
  assert.ok(betaState.sessionText.includes('beta-host'), `host-targeted open must select beta-host (${JSON.stringify(betaState)})`)
  assert.ok(!betaState.dirTitle.includes('corral-work'), `host-targeted open must not leak host 1 dir (${JSON.stringify(betaState)})`)
  assert.equal(betaState.dirTitle, BETA_DIR, `host-targeted open should pick host 2 dir (${JSON.stringify(betaState)})`)
  await closeDialogViaEsc('command palette host-targeted')

  // 1d. Global Alt+N on /agents
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Alt+N on /agents')
  // Alt+N while dialog already open must be ignored (still exactly 1 dialog)
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  const dialogCount = await evalJson(`document.querySelectorAll('.new-agent-dialog').length`)
  assert.equal(dialogCount, 1, 'Alt+N while dialog is open must not open a second dialog')
  await closeDialogViaEsc('Alt+N on /agents')

  // 1e. Global Alt+N from another route (/hosts) navigates to /agents and opens NewAgentDialog
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/hosts' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Alt+N from /hosts')
  const pathAfterAltN = await evalJson(`location.pathname`)
  assert.equal(pathAfterAltN, '/agents', 'Alt+N outside /agents must navigate to /agents')

  // =========================================================================
  // 2. Smart defaults + Open -> Enter launches once (rapid double-Enter dedup)
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    startDelayMs: 180,
    seedStorage: {
      'corral.u.1.newAgentKindByHost': JSON.stringify({ '1': 'codex' }),
    },
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('open -> Enter launch')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('gpt-5.3-codex')`,
    'launch-info loaded for default agent codex',
  )
  const preLaunch = await evalJson(`({
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
    dirTitle: document.getElementById('new-agent-dir-input')?.title || '',
    activeRole: document.activeElement?.getAttribute('role'),
    activeLabel: document.activeElement?.textContent?.trim(),
    checkedLabel: document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim(),
    cardOrder: [...document.querySelectorAll('.new-agent-kinds [role="radio"] .new-agent-kind-name')].map((el) => el.textContent.trim()),
    startKbdVisible: (() => {
      const k = document.querySelector('.new-agent-start-kbd');
      return Boolean(k && getComputedStyle(k).display !== 'none');
    })(),
  })`)
  assert.ok(preLaunch.sessionText.includes('Work'), `default session must match current conversation sess-a2 (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirVal, '~/shared/projects/corral-work', `home path must display as ~/... (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirTitle, CUR_CONVO_DIR, 'dir title must contain full path')
  assert.equal(preLaunch.activeRole, 'radio', `initial focus must be on selected agent radio card (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.activeLabel, 'Codex', `last-used agent on host 1 (Codex) must be focused (${JSON.stringify(preLaunch)})`)
  assert.deepEqual(preLaunch.cardOrder, ['Claude Code', 'Codex', 'Devin', 'OpenCode', 'Antigravity'], 'canonical agent order must match spec')
  assert.equal(preLaunch.startKbdVisible, true, 'desktop fine pointer Start button must show ↵ indicator')

  // Rapid double-Enter: backend must receive strictly 1 launch request with exact session, dir, and agent
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'dialog closed after Enter launch')
  const startReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(startReqs.length, 1, `rapid double-Enter must send strictly 1 launch request, got ${startReqs.length}`)
  assert.equal(startReqs[0].sid, 'sess-a2')
  assert.equal(startReqs[0].body.dir, CUR_CONVO_DIR)
  assert.equal(startReqs[0].body.kind, 'codex')

  // =========================================================================
  // 3. Keyboard rules: digits 1-5, Folder Enter, Session/Model Enter, Textarea
  //    Enter vs Ctrl+Enter, IME composing Enter, Preflight error Enter
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('keyboard rules')
  await waitFor(`!document.querySelector('button[type="submit"]').disabled`, 'submit enabled after preflight')

  // 3a. Digits 1-5 in card group select corresponding card only (no launch!)
  const expectedByDigit = [
    ['2', 'Codex'],
    ['3', 'Devin'],
    ['4', 'OpenCode'],
    ['5', 'Antigravity'],
    ['1', 'Claude Code'],
  ]
  for (const [d, name] of expectedByDigit) {
    await dispatchKey({ key: d, code: `Digit${d}`, keyCode: 48 + Number(d), text: d })
    await waitFor(
      `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim() === ${JSON.stringify(name)}`,
      `digit ${d} selects ${name}`,
    )
  }
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'digit keys 1-5 must never launch')

  // 3b. Session trigger Enter opens listbox without launching
  await evalJson(`document.getElementById('new-agent-session-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-session-select'`, 'session select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.listbox-select-pop'))`, 'Enter on Session opens listbox')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Enter on Session must not launch')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.listbox-select-pop')`, 'Session listbox closed')

  // 3c. Model trigger Enter opens menu without launching
  await evalJson(`document.getElementById('new-agent-model-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-model-select'`, 'model select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('[role="menu"]'))`, 'Enter on Model opens menu')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Enter on Model must not launch')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('[role="menu"]')`, 'Model menu closed')

  // 3d. Folder input: typing '2' edits text without switching card; IME composing Enter does NOT submit
  await evalJson(`document.getElementById('new-agent-dir-input').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-dir-input'`, 'dir input focused')
  await dispatchKey({ key: '2', code: 'Digit2', keyCode: 50, text: '2' })
  await waitFor(`document.getElementById('new-agent-dir-input').value.endsWith('2')`, 'typing 2 edits dir input')
  const checkedAfterDirDigit = await evalJson(
    `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim()`,
  )
  assert.equal(checkedAfterDirDigit, 'Claude Code', 'digit typed inside dir input must not switch agent card')
  // Restore valid dir
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-dir-input');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, ${JSON.stringify(CUR_CONVO_DIR)});
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(`!document.querySelector('button[type="submit"]').disabled`, 'submit ready before IME test')

  // Dispatch IME-composing Enter (keyCode 229 / isComposing: true) on both dir input and agent card -> must NOT submit
  const imePrevented = await evalJson(`(() => {
    const ev1 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    document.getElementById('new-agent-dir-input').dispatchEvent(ev1);
    const radio = document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]');
    radio.focus();
    const ev2 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    radio.dispatchEvent(ev2);
    return { dirDefaultPrevented: ev1.defaultPrevented, radioDefaultPrevented: ev2.defaultPrevented };
  })()`)
  assert.equal(imePrevented.dirDefaultPrevented, true, 'IME composing Enter in dir input must be prevented')
  assert.equal(imePrevented.radioDefaultPrevented, true, 'IME composing Enter on agent card must be prevented')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'IME composing Enter must never launch')

  // 3e. Folder input native Enter submits the form cleanly
  await evalJson(`document.getElementById('new-agent-dir-input').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-dir-input'`, 'dir input focused for Enter')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Enter in dir input submits form')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Enter in dir input launches once')

  // 3f. Textarea (More options -> Initial message): Enter inserts newline; Ctrl+Enter submits from anywhere
  await setState({ clearRequests: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('More options textarea Ctrl+Enter')
  await evalJson(`document.querySelector('.new-agent-more-toggle').click()`)
  await waitFor(`Boolean(document.querySelector('.new-agent-dialog textarea.input'))`, 'More options expanded')
  await evalJson(`document.querySelector('.new-agent-dialog textarea.input').focus()`)
  await waitFor(`document.activeElement?.tagName === 'TEXTAREA'`, 'textarea focused')
  await dispatchKey({ key: 'a', code: 'KeyA', keyCode: 65, text: 'a' })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'b', code: 'KeyB', keyCode: 66, text: 'b' })
  await waitFor(`document.querySelector('.new-agent-dialog textarea.input').value.includes('\\n')`, 'Enter in textarea inserts newline')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'plain Enter in textarea must not launch')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Ctrl+Enter in textarea submits form')
  const ctrlEnterReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(ctrlEnterReqs.length, 1, 'Ctrl+Enter must submit once')

  // 3g. Preflight failure (missing dir): blocks Enter, disables Submit, shows reason under Folder field
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_dir' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight missing_dir')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
    'preflight missing_dir error visible and submit disabled',
  )
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), true, 'dialog stays open on preflight failure')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'preflight failure must block Enter & Ctrl+Enter')

  // 3h. Preflight removes focused missing agent -> focus recovers to next agent card (never drops to body)
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_agent' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight missing_agent focus recovery')
  await waitFor(
    `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim() === 'Codex'`,
    'preflight missing_agent auto-switches to installed Codex',
  )
  await waitFor(
    `document.activeElement?.getAttribute('role') === 'radio' && document.activeElement?.textContent?.trim() === 'Codex'`,
    'focus recovers to Codex radio card instead of dropping to body',
  )

  // 3i. Preflight failure (no_mux backend unavailable & all_missing agents): blocks Enter & disables submit
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'no_mux' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight no_mux')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
    'preflight no_mux error visible under Session and submit disabled',
  )
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'no_mux must block Enter')

  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'all_missing' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-none-box')) && document.querySelector('button[type="submit"]').disabled`,
    'preflight all_missing shows noneInstalled box and disables submit',
  )
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'all_missing must block Ctrl+Enter')

  // =========================================================================
  // 4. Recent folders dropdown, Browse & Worktree pickers (focus return),
  //    hidden chevron when no recent dirs, and zero model-field height jump
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    launchInfoDelayMs: 220,
    modelsDelayMs: 220,
    seedStorage: {
      'corral.u.1.newAgentDirsByHost': JSON.stringify({
        '1': [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH],
      }),
    },
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('loading height stability & pickers')
  const modelRectWhileLoading = await evalJson(`(() => {
    const m = document.querySelector('.new-agent-model');
    const t = document.getElementById('new-agent-model-select');
    return {
      fieldH: Math.round(m.getBoundingClientRect().height),
      triggerH: Math.round(t.getBoundingClientRect().height),
    };
  })()`)
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
    'model info finished loading',
  )
  const modelRectAfterLoading = await evalJson(`(() => {
    const m = document.querySelector('.new-agent-model');
    const t = document.getElementById('new-agent-model-select');
    return {
      fieldH: Math.round(m.getBoundingClientRect().height),
      triggerH: Math.round(t.getBoundingClientRect().height),
    };
  })()`)
  assert.equal(
    modelRectWhileLoading.fieldH,
    modelRectAfterLoading.fieldH,
    `model field height must not jump while loading (${JSON.stringify(modelRectWhileLoading)} vs ${JSON.stringify(modelRectAfterLoading)})`,
  )
  assert.equal(
    modelRectWhileLoading.triggerH,
    modelRectAfterLoading.triggerH,
    `model trigger height must not jump while loading (${JSON.stringify(modelRectWhileLoading)} vs ${JSON.stringify(modelRectAfterLoading)})`,
  )

  // 4a. Recent folders <Menu> dropdown selects a dir
  await evalJson(`document.querySelector('.new-agent-dir-recent').click()`)
  await waitFor(`Boolean(document.querySelector('[role="menu"] [role="menuitem"]'))`, 'recent dirs menu opened')
  await evalJson(`(() => {
    const items = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    const target = items.find((el) => el.textContent.includes('corral-api'));
    if (!target) throw new Error('corral-api recent dir item not found');
    target.click();
  })()`)
  await waitFor(
    `document.getElementById('new-agent-dir-input')?.title === '/home/ihainan/shared/projects/corral-api'`,
    'recent dir menu updated folder value',
  )

  // 4b. Folder browse button opens RemoteDirPickerDialog; closing returns focus to browse button
  await evalJson(`document.querySelector('.new-agent-dir-browse').click()`)
  await waitFor(`Boolean(document.querySelector('.dir-picker-dialog'))`, 'RemoteDirPickerDialog opened')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.dir-picker-dialog')`, 'RemoteDirPickerDialog closed')
  await waitFor(
    `document.activeElement?.classList?.contains('new-agent-dir-browse')`,
    'focus returned to folder browse button after closing dir picker',
  )

  // 4c. Worktree link button opens WorktreePickerDialog; closing returns focus to worktree button
  await evalJson(`document.querySelector('.new-agent-label-link').click()`)
  await waitFor(`Boolean(document.querySelector('.wt-picker-dialog'))`, 'WorktreePickerDialog opened')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.wt-picker-dialog')`, 'WorktreePickerDialog closed')
  await waitFor(
    `document.activeElement?.classList?.contains('new-agent-label-link')`,
    'focus returned to worktree button after closing worktree picker',
  )

  // 4d. When a host has NO recent dirs (sessions have no cwd and storage empty), chevron is hidden
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    host1RecentDirs: ['', ''],
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('no recent dirs hides chevron')
  const hasRecentChevron = await evalJson(`Boolean(document.querySelector('.new-agent-dir-recent'))`)
  assert.equal(hasRecentChevron, false, 'recent dirs chevron must be hidden when no recent dirs exist')

  // =========================================================================
  // 5. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3
  // =========================================================================
  const checkDialogGeometry = async ({ width, lang, theme, agentCount, mobile }) => {
    const tag = `${width} ${lang} ${theme} agents=${agentCount}`
    const m = await evalJson(`(() => {
      const dlg = document.querySelector('.new-agent-dialog');
      if (!dlg) throw new Error('dialog missing');
      const dlgRect = dlg.getBoundingClientRect();
      const cards = [...dlg.querySelectorAll('.new-agent-kinds [role="radio"]')];
      const cardRects = cards.map((c) => {
        const r = c.getBoundingClientRect();
        return {
          name: c.querySelector('.new-agent-kind-name')?.textContent?.trim() || '',
          top: Math.round(r.top),
          left: Math.round(r.left),
          width: Math.round(r.width),
          height: Math.round(r.height),
        };
      });
      const rowTops = [...new Set(cardRects.map((c) => c.top))].sort((a, b) => a - b);
      const rowCounts = rowTops.map((t) => cardRects.filter((c) => Math.abs(c.top - t) <= 2).length);

      // Check every visible text-bearing element inside the dialog for truncation (excluding dir box)
      const dirBox = dlg.querySelector('.new-agent-dir-box');
      const textOverflows = [];
      for (const el of dlg.querySelectorAll('label, span, button, p, h1, h2, h3, strong, em')) {
        if (dirBox && dirBox.contains(el)) continue;
        if (el.closest('.sr-only') || el.classList.contains('sr-only')) continue;
        const cs = getComputedStyle(el);
        if (cs.display === 'none' || cs.visibility === 'hidden' || cs.opacity === '0') continue;
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        // Check leaf/inline text elements (avoid containers with nested children that wrap or flex)
        const hasDirectText = [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim().length > 0);
        if (!hasDirectText) continue;
        if (el.scrollWidth > el.clientWidth + 1) {
          textOverflows.push({
            cls: el.className,
            text: el.textContent.trim().slice(0, 60),
            sw: el.scrollWidth,
            cw: el.clientWidth,
          });
        }
      }

      // Check dir box: unfocused display text stays strictly left of inline buttons, tail visible
      const dirField = dlg.querySelector('.new-agent-dir-field');
      const dirDisplay = dlg.querySelector('.new-agent-dir-display-text');
      const dirBtns = [...dlg.querySelectorAll('.new-agent-dir-icon')];
      const dirFieldRect = dirField.getBoundingClientRect();
      const firstBtnLeft = dirBtns.length ? Math.min(...dirBtns.map((b) => b.getBoundingClientRect().left)) : dirBox.getBoundingClientRect().right;
      const dirOverlap = dirFieldRect.right > firstBtnLeft + 1;
      const dirDirection = dirDisplay ? getComputedStyle(dirDisplay).direction : '';
      const dirEllipsis = dirDisplay ? getComputedStyle(dirDisplay).textOverflow : '';
      const dirTailVisible = dirDisplay
        ? dirDisplay.textContent.trim().endsWith('/terminal') && dirDirection === 'rtl' && dirEllipsis === 'ellipsis'
        : false;

      // Check touch targets (>= 44px effective hit height including ::after expander)
      const touchIssues = [];
      const interactive = [
        ...dlg.querySelectorAll('.seg [role="tab"]'),
        dlg.querySelector('#new-agent-session-select'),
        dlg.querySelector('.new-agent-dir-box'),
        dlg.querySelector('.new-agent-label-link'),
        ...dlg.querySelectorAll('.new-agent-dir-icon'),
        ...cards,
        dlg.querySelector('#new-agent-model-select'),
        dlg.querySelector('.new-agent-model-refresh'),
        dlg.querySelector('.new-agent-more-toggle'),
        ...dlg.querySelectorAll('.dialog-actions > button'),
      ].filter(Boolean);
      for (const el of interactive) {
        const r = el.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) continue;
        const afterCs = getComputedStyle(el, '::after');
        let effH = r.height;
        if (afterCs && afterCs.content && afterCs.content !== 'none') {
          const minH = parseFloat(afterCs.minHeight) || 0;
          const topPx = parseFloat(afterCs.top);
          const botPx = parseFloat(afterCs.bottom);
          const insetH = (Number.isFinite(topPx) && topPx < 0 ? -topPx : 0) + (Number.isFinite(botPx) && botPx < 0 ? -botPx : 0);
          effH = Math.max(effH, minH, r.height + insetH);
        }
        if (effH < 43.5) {
          touchIssues.push({ cls: el.className, id: el.id, h: Math.round(r.height), effH: Math.round(effH) });
        }
      }

      const activeTag = document.activeElement?.tagName || '';
      const activeRole = document.activeElement?.getAttribute('role') || '';
      const docOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
      const dlgOverflow = dlg.scrollWidth > dlg.clientWidth + 1;

      return {
        dlgW: Math.round(dlgRect.width),
        cardRects,
        rowCounts,
        textOverflows,
        dirOverlap,
        dirTailVisible,
        dirDisplayText: dirDisplay?.textContent?.trim() || '',
        touchIssues,
        activeTag,
        activeRole,
        docOverflow,
        dlgOverflow,
      };
    })()`)

    // Equal card heights
    assert.equal(m.cardRects.length, agentCount, `[${tag}] expected ${agentCount} agent cards`)
    const heights = new Set(m.cardRects.map((c) => c.height))
    assert.equal(heights.size, 1, `[${tag}] all agent cards must be equal height (${JSON.stringify(m.cardRects)})`)

    // Row layout: phone (390) => 5:[3,2], 4:[2,2], 3:[3]; wider (820, 1440) => single row
    if (width <= 460) {
      const expectedRows = agentCount === 5 ? [3, 2] : agentCount === 4 ? [2, 2] : [3]
      assert.deepEqual(m.rowCounts, expectedRows, `[${tag}] phone agent grid rows mismatch (${JSON.stringify(m.rowCounts)})`)
    } else {
      assert.deepEqual(m.rowCounts, [agentCount], `[${tag}] wide agent grid must be single row (${JSON.stringify(m.rowCounts)})`)
    }

    // No text truncation anywhere except dir box
    assert.deepEqual(m.textOverflows, [], `[${tag}] unexpected text overflow: ${JSON.stringify(m.textOverflows)}`)

    // Dir box tail visible & no overlap with inline buttons
    assert.equal(m.dirOverlap, false, `[${tag}] dir input field overlaps inline buttons`)
    assert.equal(m.dirTailVisible, true, `[${tag}] long dir must keep tail visible with start-ellipsis (${m.dirDisplayText})`)

    // No horizontal overflow
    assert.equal(m.docOverflow, false, `[${tag}] document horizontal overflow`)
    assert.equal(m.dlgOverflow, false, `[${tag}] dialog horizontal overflow`)

    // Touch targets >= 44px and no soft keyboard (not focused on <input>/<textarea>) on mobile/tablet
    if (mobile) {
      assert.deepEqual(m.touchIssues, [], `[${tag}] touch controls < 44px: ${JSON.stringify(m.touchIssues)}`)
      assert.notEqual(m.activeTag, 'INPUT', `[${tag}] opening on touch device must not focus <input>`)
      assert.notEqual(m.activeTag, 'TEXTAREA', `[${tag}] opening on touch device must not focus <textarea>`)
    }
  }

  // Test full matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3 agents
  const viewports = [
    { width: 390, height: 844, mobile: true },
    { width: 820, height: 1024, mobile: true },
    { width: 1440, height: 900, mobile: false },
  ]
  for (const vp of viewports) {
    for (const lang of ['zh-CN', 'en']) {
      for (const theme of ['light', 'dark']) {
        for (const agentCount of [5, 4, 3]) {
          await openAgentsPage({
            lang,
            theme,
            width: vp.width,
            height: vp.height,
            mobile: vp.mobile,
            agentCount,
            // Seed current convo dir with LONG_DIR_PATH to verify start-ellipsis & non-overlap everywhere
            host1RecentDirs: [LONG_DIR_PATH, CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api'],
          })
          await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
          await waitForDialogOpen(`geometry ${vp.width} ${lang} ${theme} ${agentCount}`)
          await waitFor(
            `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
            `geometry model loaded ${vp.width} ${lang} ${theme} ${agentCount}`,
          )
          await checkDialogGeometry({ width: vp.width, lang, theme, agentCount, mobile: vp.mobile })
        }
      }
    }
  }

  // =========================================================================
  // 6. Optional screenshot capture (.brief/shots) when --shots-dir is passed
  // =========================================================================
  if (shotsDirArg) {
    const captureSet = async (lang, theme, widths) => {
      for (const vp of widths) {
        // 6a. New dialog + More options expanded + Resume tab
        await openAgentsPage({
          lang,
          theme,
          width: vp.width,
          height: vp.height,
          mobile: vp.mobile,
          agentCount: 5,
          preflightMode: 'ok',
        })
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitForDialogOpen(`shot new ${vp.width} ${lang} ${theme}`)
        await waitFor(
          `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
          `shot model loaded ${vp.width} ${lang} ${theme}`,
        )
        await shot(`${lang}-${theme}-${vp.width}-new`)

        // Expand More options
        await evalJson(`document.querySelector('.new-agent-more-toggle').click()`)
        await waitFor(`Boolean(document.querySelector('.new-agent-dialog textarea.input'))`, `shot more ${vp.width}`)
        await shot(`${lang}-${theme}-${vp.width}-more`)

        // Switch to Resume tab
        await evalJson(`document.querySelectorAll('.new-agent .seg [role="tab"]')[1].click()`)
        await waitFor(`document.querySelectorAll('.new-agent-olds [role="option"]').length >= 1`, `shot resume ${vp.width}`)
        await shot(`${lang}-${theme}-${vp.width}-resume`)

        // 6b. Preflight error
        await openAgentsPage({
          lang,
          theme,
          width: vp.width,
          height: vp.height,
          mobile: vp.mobile,
          agentCount: 5,
          preflightMode: 'missing_dir',
        })
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitForDialogOpen(`shot preflight ${vp.width} ${lang} ${theme}`)
        await waitFor(
          `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
          `shot preflight err ${vp.width}`,
        )
        await shot(`${lang}-${theme}-${vp.width}-preflight`)
      }
    }

    // Full light zh-CN set across 390 / 820 / 1440
    await captureSet('zh-CN', 'light', viewports)
    // Dark en across 390 & 1440
    await captureSet('en', 'dark', [viewports[0], viewports[2]])
    // Extra comparison shots matching .brief/mock/ (d-en-light, d-zh-dark, p-en-light)
    for (const extra of [
      { lang: 'en', theme: 'light', vp: viewports[2], name: 'en-light-1440-new' },
      { lang: 'en', theme: 'light', vp: viewports[0], name: 'en-light-390-new' },
      { lang: 'zh-CN', theme: 'dark', vp: viewports[2], name: 'zh-CN-dark-1440-new' },
    ]) {
      await openAgentsPage({
        lang: extra.lang,
        theme: extra.theme,
        width: extra.vp.width,
        height: extra.vp.height,
        mobile: extra.vp.mobile,
        agentCount: 5,
        preflightMode: 'ok',
      })
      await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
      await waitForDialogOpen(`shot ${extra.name}`)
      await waitFor(
        `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
        `shot model loaded ${extra.name}`,
      )
      await shot(extra.name)
    }
  }

  console.log('test-new-agent-dialog-e2e: all tests passed')
} finally {
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  try {
    proc.kill('SIGKILL')
  } catch {}
  server.close()
  removeTempDir(chromeUserDataDir)
}
