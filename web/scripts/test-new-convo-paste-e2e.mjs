// Real headless Chromium E2E test for New Conversation attachments, paste, drag-drop,
// Devin prompt expansion, cross-host attachment guard, inline mkdir, and draft tab close protection:
// 1. 0-session screenshot paste in NewAgentDraftPane -> POST /api/hosts/{id}/upload,
//    .attach-strip .attach-chip.is-pic img.attach-thumb renders immediately,
//    clicking chip opens .picture-dialog preview, pic-only launch succeeds & auto-sends image path.
// 2. Devin prompt attachment expansion: paste PNG + >12-line text block ->
//    .attach-chip.is-paste renders; launch POST body `prompt` contains expanded remote PNG path
//    and expanded multi-line text, NEVER raw [图片 ...]/[Image ...] or [粘贴文本 ...]/[Pasted text ...].
// 3. Drag-and-drop & auto-expand paste:
//    - Desktop .new-agent-draft-pane dragenter/dragover with Files activates .is-dropping + drop overlay.
//    - Mobile 390x844 NewAgentDialog (More options collapsed) dragenter/dragover activates .new-agent.is-dropping;
//      paste PNG on .new-agent auto-expands More options, uploads via /upload, renders .attach-strip img.attach-thumb.
// 4. Cross-host attachment guard: paste PNG on Host 1, switch session to Host 2 ->
//    .attach-chip.is-other renders and launch blocks without calling start-agent.
// 5. Missing folder inline Create folder (mkdir): missing_dir preflight disables launch,
//    clicking inline Create folder calls /files/mkdir, re-runs preflight to ok, clears error, enables launch.
// 6. Single draft tab close protection:
//    - Changing only model/effort shows no .agent-tab-dirty-dot; clicking tab × closes immediately without Confirm.
//    - Typing text shows .agent-tab-dirty-dot; clicking tab × opens discard Confirm; Cancel keeps tab & text;
//      Confirm closes the tab.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const requireBrowser = process.argv.includes('--require-browser')

// Valid 1x1 transparent PNG (67 bytes)
const PNG_BASE64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=='
const PNG_BUF = Buffer.from(PNG_BASE64, 'base64')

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
  '.svg': 'image/svg+xml; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.png': 'image/png',
}

function sendJson(res, data, status = 200) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
  res.end(JSON.stringify(data))
}

function readBodyBuf(req) {
  return new Promise((resolveBody) => {
    const chunks = []
    req.on('data', (c) => chunks.push(c))
    req.on('end', () => resolveBody(Buffer.concat(chunks)))
  })
}

const HOST1_DIR = '/home/dev/projects/corral-work'
const HOST2_DIR = '/srv/beta-service'

function createMockServer(distDir) {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const staticCache = new Map()
  const readStatic = (fp) => {
    if (!staticCache.has(fp)) staticCache.set(fp, readFileSync(fp))
    return staticCache.get(fp)
  }

  const state = {
    lang: 'en',
    theme: 'light',
    zeroSessions: false,
    preflightMode: 'ok', // 'ok' | 'missing_dir'
    seq: 1,
    createdCounter: 0,
    uploadCounter: 0,
  }
  let createdSessions = []
  const requests = []

  const makeHosts = () => [
    {
      id: 1,
      name: 'host-a',
      address: '10.0.0.10',
      port: 22,
      username: 'dev',
      auth: 'key',
      credential_id: 1,
      host_key_trusted: true,
      last_connected_at: nowSec - 30,
      agy_acp_available: true,
      capabilities: {
        os: 'Linux',
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'installed', pi: 'missing' },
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
      last_connected_at: nowSec - 60,
      agy_acp_available: true,
      capabilities: {
        os: 'Linux',
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'missing', agy: 'missing', pi: 'missing' },
        checked_at: nowSec - 10,
      },
    },
  ]

  const baseSessions = () => [
    {
      id: 'sess-a1',
      host_id: 1,
      host_name: 'host-a',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'work',
      display_name: 'Work',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'host-a',
      meta: {
        t: 'herdr',
        session: 'work',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-a1',
            label: 'corral-work',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'Main Work',
                since: nowMs - 20_000,
                cwd: HOST1_DIR,
                session: 'c-a1',
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-b1',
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
                pane_id: 'w2:p1',
                agent: 'codex',
                status: 'idle',
                title: 'Beta Worker',
                since: nowMs - 40_000,
                cwd: HOST2_DIR,
                session: 'c-b1',
              },
            ],
          },
        ],
      },
    },
  ]

  const allSessions = () => (state.zeroSessions ? [...createdSessions] : [...baseSessions(), ...createdSessions])

  const server = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBodyBuf(req).then((buf) => {
        const body = JSON.parse(buf.toString('utf8') || '{}')
        if (body.lang !== undefined) state.lang = body.lang
        if (body.theme !== undefined) state.theme = body.theme
        if (body.zeroSessions !== undefined) state.zeroSessions = body.zeroSessions
        if (body.preflightMode !== undefined) state.preflightMode = body.preflightMode
        if (body.clearCreated) createdSessions = []
        if (body.clearRequests) requests.length = 0
        state.seq++
        sendJson(res, { ok: true, seq: state.seq })
      })
      return
    }
    if (p === '/api/_test/requests' && req.method === 'GET') {
      return sendJson(res, requests)
    }

    if (p.startsWith('/api/')) {
      const me = { id: 1, username: 'tester', display_name: 'Tester', role: 'admin', must_change_password: false }
      if (p === '/api/bootstrap') {
        return sendJson(res, {
          version: '0.2.0-test',
          commit: 'deadbeef',
          local_login: true,
          oidc_enabled: false,
          default_language: state.lang,
          herdr_install: true,
          exited_agents: false,
          user: me,
        })
      }
      if (p === '/api/me') return sendJson(res, me)
      if (p === '/api/me/settings') {
        return sendJson(res, { seq: state.seq, prefs: { lang: state.lang, theme: state.theme, onboardingDismissed: true } })
      }
      if (p === '/api/hosts') return sendJson(res, makeHosts())
      if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, allSessions())
      if (p === '/api/sessions' && req.method === 'POST') {
        void readBodyBuf(req).then((buf) => {
          const body = JSON.parse(buf.toString('utf8') || '{}')
          const id = `sess-created-${++state.createdCounter}`
          const host = makeHosts().find((h) => h.id === body.host_id) || makeHosts()[0]
          const sess = {
            id,
            host_id: host.id,
            host_name: host.name,
            state: 'running',
            persistence: body.persistence || 'herdr',
            mux_session: body.mux_session || 'new-work',
            display_name: body.mux_session || 'new-work',
            created_at: nowSec,
            viewers: 1,
            cols: 120,
            rows: 40,
            title: host.name,
            meta: {
              t: 'herdr',
              session: body.mux_session || 'new-work',
              version: '0.9.5',
              waiting: 0,
              workspaces: [],
            },
          }
          createdSessions.push(sess)
          requests.push({ kind: 'create-session', id, body })
          sendJson(res, sess, 201)
        })
        return
      }
      if (p === '/api/discovered-shells') return sendJson(res, { shells: [] })
      if (p === '/api/me/webhooks' || p === '/api/me/tokens' || p === '/api/credentials' || p === '/api/shared') return sendJson(res, [])
      if (p === '/api/inbox' || p === '/api/inbox/v2' || p === '/api/inbox/deliveries') return sendJson(res, { items: [], unread: 0, urgent: 0 })
      if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
      if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })

      // Host & session uploads
      const hostUpload = /^\/api\/hosts\/(\d+)\/upload$/.exec(p)
      if (hostUpload && req.method === 'POST') {
        void readBodyBuf(req).then((buf) => {
          const hostId = Number(hostUpload[1])
          const n = ++state.uploadCounter
          const remotePath = `/home/dev/.cache/corral/uploads/shot-h${hostId}-${n}.png`
          requests.push({ kind: 'host-upload', hostId, bytes: buf.length, path: remotePath })
          sendJson(res, { path: remotePath, prefix: '' })
        })
        return
      }
      const sessUpload = /^\/api\/sessions\/([^/]+)\/upload$/.exec(p)
      if (sessUpload && req.method === 'POST') {
        void readBodyBuf(req).then((buf) => {
          const sid = sessUpload[1]
          const n = ++state.uploadCounter
          const remotePath = `/home/dev/.cache/corral/uploads/shot-${sid}-${n}.png`
          requests.push({ kind: 'session-upload', sid, bytes: buf.length, path: remotePath })
          sendJson(res, { path: remotePath, prefix: '' })
        })
        return
      }

      // Host & session file view (for picture preview)
      if (/^\/api\/(hosts|sessions)\/[^/]+\/files\/view$/.test(p)) {
        res.writeHead(200, { 'Content-Type': 'image/png', 'Cache-Control': 'no-store' })
        res.end(PNG_BUF)
        return
      }

      // Host & session mkdir
      const mkdirMatch = /^\/api\/(hosts|sessions)\/([^/]+)\/files\/mkdir$/.exec(p)
      if (mkdirMatch && req.method === 'POST') {
        void readBodyBuf(req).then((buf) => {
          const body = JSON.parse(buf.toString('utf8') || '{}')
          requests.push({ kind: 'mkdir', scope: mkdirMatch[1], target: mkdirMatch[2], body })
          state.preflightMode = 'ok'
          sendJson(res, { ok: true })
        })
        return
      }

      // Launch info & preflight
      if (/^\/api\/(hosts|sessions)\/[^/]+\/agent-launch-info$/.test(p)) {
        return sendJson(res, {
          agy_acp_available: true,
          models: {
            claude: { model: 'sonnet', effort: 'medium', source: 'config', effort_source: 'model' },
            codex: { model: 'gpt-6.3-astra', effort: 'medium', source: 'config' },
            devin: { model: 'adaptive', source: 'config' },
            opencode: { model: 'opencode-go/deepseek-r1', source: 'config' },
            agy: { model: 'gemini-2.5-pro-exp', effort: 'high', source: 'config' },
          },
          preflight: {
            dir_ok: state.preflightMode !== 'missing_dir',
            dir_error: state.preflightMode === 'missing_dir' ? 'not_found' : undefined,
            backend: 'herdr',
            backend_ok: true,
            agy_acp_available: true,
            agents: { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'installed', pi: 'missing' },
            checked_at: nowSec,
          },
        })
      }

      // Models
      if (/^\/api\/(hosts|sessions)\/[^/]+\/agent-models$/.test(p)) {
        const kind = url.searchParams.get('kind') || 'claude'
        const effs = [
          { level: 'low', value: 'low' },
          { level: 'medium', value: 'medium' },
          { level: 'high', value: 'high' },
        ]
        const cat = {
          claude: [
            { value: 'sonnet', label: 'Sonnet 5.5', efforts: effs },
            { value: 'opus', label: 'Opus 5.5', efforts: effs },
          ],
          codex: [{ value: 'gpt-6.3-astra', label: 'GPT-6.3-Astra', efforts: effs }],
          devin: [{ value: 'adaptive', label: 'Adaptive' }],
          opencode: [{ value: 'opencode-go/deepseek-r1', label: 'deepseek-r1' }],
          agy: [{ value: 'gemini-2.5-pro-exp', label: 'Gemini 2.5 Pro', default_effort: 'high', efforts: effs }],
        }
        return sendJson(res, { models: cat[kind] || [], source: 'detected', can_refresh: true, cached_at: nowSec, stale: false })
      }

      // Worktrees
      if (/^\/api\/(hosts|sessions)\/[^/]+\/git\/worktrees$/.test(p)) {
        return sendJson(res, { repo: false, dir: HOST1_DIR, worktrees: [] })
      }

      // Session sub-routes
      const sm = /^\/api\/sessions\/([^/]+)(?:\/(.*))?$/.exec(p)
      if (sm) {
        const sid = sm[1]
        const rest = sm[2] || ''
        if ((rest === 'agents' || rest === 'start-agent') && req.method === 'POST') {
          void readBodyBuf(req).then((buf) => {
            const body = JSON.parse(buf.toString('utf8') || '{}')
            const pane = 'w9:p1'
            const sObj = allSessions().find((x) => x.id === sid)
            if (sObj && sObj.meta && Array.isArray(sObj.meta.workspaces)) {
              sObj.meta.workspaces.push({
                id: 'ws-new',
                label: 'launched',
                number: 9,
                status: 'active',
                focused: true,
                agents: [
                  {
                    pane_id: pane,
                    agent: body.kind || 'claude',
                    status: 'idle',
                    title: 'Launched Agent',
                    since: Date.now(),
                    cwd: body.dir || HOST1_DIR,
                    session: `c-${sid}-new`,
                  },
                ],
              })
            }
            requests.push({ kind: 'start-agent', sid, body })
            sendJson(res, {
              pane,
              agent: body.kind || 'claude',
              session_id: sid,
              prompt_sent: body.kind === 'devin' ? true : undefined,
            })
          })
          return
        }
        if ((rest === 'conversation/send' || rest === 'input') && req.method === 'POST') {
          void readBodyBuf(req).then((buf) => {
            const raw = buf.toString('utf8')
            let parsed = raw
            try {
              parsed = JSON.parse(raw)
            } catch {}
            requests.push({ kind: 'send', rest, sid, body: parsed })
            sendJson(res, { ok: true })
          })
          return
        }
        if (rest === 'conversation') {
          const pane = url.searchParams.get('pane') || 'w1:p1'
          const isNew = pane === 'w9:p1'
          return sendJson(res, {
            available: true,
            bind: { pane, pid: isNew ? 5200 : 4100, start: 100, session: isNew ? `c-${sid}-new` : `c-${sid}`, agent: 'claude' },
            agent_status: 'idle',
            title: isNew ? 'Launched Agent' : 'Main Work',
            gen: state.seq,
            rev: state.seq,
            older: false,
            running: [],
            entries: isNew
              ? []
              : [
                  {
                    seq: 1,
                    rev: 1,
                    id: 'u-1',
                    role: 'user',
                    ts: new Date(nowMs - 60_000).toISOString(),
                    parts: [{ kind: 'text', text: 'Ready' }],
                  },
                ],
          })
        }
        if (rest === 'conversation/turns') {
          return sendJson(res, { gen: state.seq, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
        }
        if (rest === 'screen') {
          return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
        }
        const found = allSessions().find((x) => x.id === sid)
        if (found) return sendJson(res, found)
      }

      return sendJson(res, {})
    }

    let fp = join(distDir, p === '/' ? 'index.html' : p)
    if (!existsSync(fp) || extname(fp) === '') fp = join(distDir, 'index.html')
    res.writeHead(200, { 'Content-Type': MIME[extname(fp)] || 'application/octet-stream', 'Cache-Control': 'no-store' })
    res.end(readStatic(fp))
  })
  return { server, requests }
}

const bin = findChromium()
if (!bin) {
  if (requireBrowser) {
    console.error('test-new-convo-paste-e2e: Chromium not found and --require-browser was set')
    process.exit(1)
  }
  console.log('test-new-convo-paste-e2e: skipped (no Chromium binary found)')
  process.exit(0)
}

const distDir = await appDist()
const cacheRoot = join(webDir, 'node_modules', '.cache', 'new-convo-paste-e2e')
mkdirSync(cacheRoot, { recursive: true })
const profileDir = mkdtempSync(join(cacheRoot, 'chrome-'))

const { server } = createMockServer(distDir)
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const baseUrl = `http://127.0.0.1:${server.address().port}`

const proc = spawn(
  bin,
  [
    '--headless=new',
    '--disable-gpu',
    '--no-sandbox',
    '--font-render-hinting=none',
    `--user-data-dir=${profileDir}`,
    ...testBrowserFlags,
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'], detached: true },
)

const pollDelay = (ms) => new Promise((r) => setTimeout(r, ms))
let ws = null

try {
  let stderr = ''
  const wsUrl = await new Promise((resolveUrl, rejectUrl) => {
    const timer = setTimeout(() => rejectUrl(new Error(`CDP timeout: ${stderr}`)), 30_000)
    proc.stderr.on('data', (c) => {
      stderr = (stderr + c.toString()).slice(-4096)
      const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
      if (m) {
        clearTimeout(timer)
        resolveUrl(m[1])
      }
    })
  })
  const target = await waitPageTarget(new URL(wsUrl).port, 15_000)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((r) => ws.addEventListener('open', r, { once: true }))

  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.id && pending.has(msg.id)) {
      const { resolve: resFn, reject: rejFn } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rejFn(new Error(msg.error.message))
      else resFn(msg.result)
    }
  })
  const cdp = (method, params = {}) =>
    new Promise((resolveCmd, rejectCmd) => {
      const id = nextId++
      const timer = setTimeout(() => {
        if (pending.delete(id)) rejectCmd(new Error(`CDP timeout: ${method}`))
      }, 20_000)
      pending.set(id, {
        resolve: (v) => {
          clearTimeout(timer)
          resolveCmd(v)
        },
        reject: (e) => {
          clearTimeout(timer)
          rejectCmd(e)
        },
      })
      ws.send(JSON.stringify({ id, method, params }))
    })

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })

  const evalJson = async (expression) => {
    const r = await cdp('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) {
      throw new Error(`Eval error: ${r.exceptionDetails.text || JSON.stringify(r.exceptionDetails)}`)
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
      href: location.href,
      active: document.activeElement?.tagName + '#' + (document.activeElement?.id || ''),
      text: (document.body?.innerText || '').slice(0, 400),
      chips: document.querySelectorAll('.attach-chip').length,
      dialogs: [...document.querySelectorAll('[role="dialog"]')].map(d => d.className),
    })`).catch(() => ({}))
    const reqs = await getRequests().catch(() => [])
    throw new Error(`Timed out waiting for: ${label} diag=${JSON.stringify(diag)} reqs=${JSON.stringify(reqs.slice(-10))}`)
  }
  const waitForFn = async (fn, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await fn()) return
      await pollDelay(40)
    }
    throw new Error(`Timed out waiting for fn: ${label}`)
  }
  const setState = async (patch) => {
    await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(patch),
    })
  }
  const getRequests = async () => {
    const r = await fetch(`${baseUrl}/api/_test/requests`)
    return r.json()
  }
  const dispatchKey = async ({ key, code, keyCode, modifiers = 0, text }) => {
    const enterText = key === 'Enter' && (!modifiers || modifiers === 8) ? '\r' : text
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
  const setViewport = async (width, height, mobile = false) => {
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
        { name: 'prefers-color-scheme', value: 'light' },
      ],
    })
    await waitViewportReady(evalJson, width, height, { mobile })
  }
  let navSeq = 0
  const openPage = async ({ width = 1440, height = 900, mobile = false, zeroSessions = false, preflightMode = 'ok', route = '/' }) => {
    await setState({ lang: 'en', theme: 'light', zeroSessions, preflightMode, clearCreated: true, clearRequests: true })
    await setViewport(width, height, mobile)
    const seq = ++navSeq
    // Navigate to a lightweight same-origin endpoint first so the previous React app
    // unmounts completely and finishes any pagehide/beforeunload storage writes.
    await cdp('Page.navigate', { url: `${baseUrl}/api/bootstrap?_blank=${seq}` })
    await waitFor(`location.href.includes('_blank=${seq}') && document.readyState === 'complete'`, 'unmounted previous React page')
    await evalJson(`(() => { try { localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
    const sep = route.includes('?') ? '&' : '?'
    await cdp('Page.navigate', { url: `${baseUrl}${route}${sep}_t=${seq}` })
    await waitFor(
      `!location.pathname.startsWith('/api/bootstrap') && !location.href.includes('_blank=') && document.readyState === 'complete' && Boolean(document.querySelector('.term-root, .app-shell, .convo-page, main'))`,
      'page loaded',
    )
    await waitFor(`!document.querySelector('.login-form')`, 'authenticated')
    // Allow initial /api/hosts & /api/sessions fetches to settle
    await pollDelay(250)
  }

  const dispatchPngPaste = async (selector, filename = 'screenshot.png') => {
    const ok = await evalJson(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      const bin = atob(${JSON.stringify(PNG_BASE64)});
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      const file = new File([bytes], ${JSON.stringify(filename)}, { type: 'image/png' });
      const dt = new DataTransfer();
      dt.items.add(file);
      const ev = new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true });
      el.dispatchEvent(ev);
      return true;
    })()`)
    assert.equal(ok, true, `dispatchPngPaste target ${selector} not found`)
  }

  const dispatchTextPaste = async (selector, text) => {
    const ok = await evalJson(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      el.focus();
      const dt = new DataTransfer();
      dt.setData('text/plain', ${JSON.stringify(text)});
      const ev = new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true });
      el.dispatchEvent(ev);
      return true;
    })()`)
    assert.equal(ok, true, `dispatchTextPaste target ${selector} not found`)
  }

  const dispatchDragFiles = async (selector, type) => {
    const ok = await evalJson(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      const bin = atob(${JSON.stringify(PNG_BASE64)});
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      const file = new File([bytes], 'drop.png', { type: 'image/png' });
      const dt = new DataTransfer();
      dt.items.add(file);
      const ev = new DragEvent(${JSON.stringify(type)}, { dataTransfer: dt, bubbles: true, cancelable: true });
      el.dispatchEvent(ev);
      return true;
    })()`)
    assert.equal(ok, true, `dispatchDragFiles(${type}) target ${selector} not found`)
  }

  // =========================================================================
  // TEST 1: 0-Session Screenshot Paste in NewAgentDraftPane + Preview + Pic-Only Launch
  // =========================================================================
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: true, route: '/' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-first-input'))`, '0-session draft pane ready')
  await waitFor(`document.querySelector('.new-agent')?.dataset?.hostsLoaded === '1'`, '0-session hosts loaded')
  await pollDelay(200)

  await dispatchPngPaste('#new-agent-first-input', 'zero-sess-shot.png')
  await waitForFn(
    async () => (await getRequests()).some((r) => r.kind === 'host-upload' && r.hostId === 1),
    'POST /api/hosts/1/upload called for 0-session paste',
  )
  await waitFor(
    `(() => {
      const img = document.querySelector('.attach-strip .attach-chip.is-pic img.attach-thumb');
      return Boolean(img && img.complete && img.naturalWidth > 0);
    })()`,
    '0-session .attach-chip.is-pic img.attach-thumb rendered immediately',
  )
  // Click image chip to open .picture-dialog preview
  await evalJson(`document.querySelector('.attach-strip .attach-chip.is-pic .attach-open')?.click()`)
  await waitFor(`Boolean(document.querySelector('.picture-dialog'))`, '.picture-dialog opens on chip click')
  await waitFor(
    `(() => {
      const img = document.querySelector('.picture-dialog img');
      return Boolean(img && img.complete && img.naturalWidth > 0);
    })()`,
    '.picture-dialog renders loaded image preview',
  )
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.picture-dialog')`, '.picture-dialog closes on Escape')

  // Verify pic-only launch (no extra typed words) succeeds and auto-sends image path
  const firstValBeforeLaunch = await evalJson(`document.getElementById('new-agent-first-input').value`)
  assert.ok(firstValBeforeLaunch.trim().length > 0, 'image label inserted into first input')
  await waitFor(`!document.querySelector('.new-agent-draft-pane button[type="submit"]')?.disabled`, 'pic-only launch button enabled')
  await evalJson(`document.querySelector('.new-agent-draft-pane button[type="submit"]').click()`)
  await waitFor(`!document.querySelector('.new-agent-draft-pane')`, '0-session pic-only launch closes draft pane')
  await waitForFn(
    async () => {
      const reqs = await getRequests()
      return reqs.some((r) => r.kind === 'create-session') && reqs.some((r) => r.kind === 'start-agent')
    },
    '0-session pic-only creates session and calls start-agent',
  )
  // Wait for auto-send to fire with the uploaded image path (or label queued)
  await waitForFn(
    async () => {
      const reqs = await getRequests()
      return reqs.some((r) => r.kind === 'send' && JSON.stringify(r.body).includes('/home/dev/.cache/corral/uploads/shot-h1-'))
    },
    '0-session pic-only auto-sends uploaded image path',
  )
  console.log('PASS 1: 0-session screenshot paste -> host upload, instant thumb, picture preview, pic-only launch & auto-send')

  // =========================================================================
  // TEST 2: Devin Prompt Attachment Expansion (PNG + >12-line text block)
  // =========================================================================
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-model-select'))`, 'Devin test draft pane ready')

  // Select Devin via NewAgentHarnessModelPicker
  await evalJson(`document.getElementById('new-agent-model-select').click()`)
  await waitFor(`Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet'))`, 'HM picker opened')
  await evalJson(`(() => {
    const btn = [...document.querySelectorAll('.new-agent-hm-rail-item')].find((b) => /Devin/i.test(b.textContent || ''));
    if (!btn) throw new Error('Devin harness button not found');
    btn.click();
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.new-agent-hm-model-row')].some((r) => /Adaptive/i.test(r.textContent || ''))`,
    'Devin Adaptive model visible',
  )
  await evalJson(`(() => {
    const row = [...document.querySelectorAll('.new-agent-hm-model-row')].find((r) => /Adaptive/i.test(r.textContent || ''));
    row.click();
  })()`)
  await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'HM picker closed after Devin pick')
  await waitFor(`/Devin/i.test(document.getElementById('new-agent-model-select')?.textContent || '')`, 'Devin selected')

  // Paste PNG + >12-line text block
  await dispatchPngPaste('#new-agent-first-input', 'devin-shot.png')
  await waitFor(`Boolean(document.querySelector('.attach-strip .attach-chip.is-pic img.attach-thumb'))`, 'Devin PNG chip rendered')

  const longLines = Array.from({ length: 16 }, (_, i) => `devin-trace-line-${String(i + 1).padStart(2, '0')}: payload`).join('\n')
  await dispatchTextPaste('#new-agent-first-input', longLines)
  await waitFor(`Boolean(document.querySelector('.attach-strip .attach-chip.is-paste'))`, 'Devin >12-line .attach-chip.is-paste rendered')

  // Launch Devin and verify prompt expansion
  await setState({ clearRequests: true })
  await waitFor(`!document.querySelector('.new-agent-draft-pane button[type="submit"]')?.disabled`, 'Devin launch button enabled')
  await evalJson(`document.querySelector('.new-agent-draft-pane button[type="submit"]').click()`)
  await waitForFn(
    async () => (await getRequests()).some((r) => r.kind === 'start-agent' && r.body?.kind === 'devin'),
    'Devin start-agent POST sent',
  )
  const devinStart = (await getRequests()).find((r) => r.kind === 'start-agent' && r.body?.kind === 'devin')
  const devinPrompt = String(devinStart?.body?.prompt || '')
  assert.ok(devinPrompt.includes('/home/dev/.cache/corral/uploads/'), `Devin prompt must expand uploaded PNG path, got: ${devinPrompt}`)
  assert.ok(devinPrompt.includes('devin-trace-line-01: payload') && devinPrompt.includes('devin-trace-line-16: payload'), `Devin prompt must expand multi-line paste, got: ${devinPrompt}`)
  assert.ok(!/\[(Image|图片|Pasted text|粘贴文本)\b/i.test(devinPrompt), `Devin prompt must NEVER contain raw attachment/paste tags, got: ${devinPrompt}`)
  console.log('PASS 2: Devin prompt attachment expansion (PNG + >12-line paste expanded cleanly)')

  // =========================================================================
  // TEST 3: Drag-and-Drop (Desktop + Mobile) & Auto-Expand Paste in Mobile NewAgentDialog (390x844)
  // =========================================================================
  // 3a: Desktop drag-over on .new-agent-draft-pane
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane'))`, 'Desktop draft pane for drag test')
  await dispatchDragFiles('.new-agent-draft-pane', 'dragenter')
  await dispatchDragFiles('.new-agent-draft-pane', 'dragover')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-draft-composer.is-dropping')) && Boolean(document.querySelector('.new-agent-draft-pane .new-agent-drop-overlay'))`,
    'Desktop .is-dropping visual dropzone activates on dragover',
  )
  await dispatchDragFiles('.new-agent-draft-pane', 'dragleave')
  await waitFor(`!document.querySelector('.new-agent-draft-composer.is-dropping')`, 'Desktop .is-dropping clears on dragleave')

  // 3b: Mobile 390x844 Unified Compact Composer Bottom Sheet drag-over + immediate prompt-first paste
  await openPage({ width: 390, height: 844, mobile: true, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-dialog.is-composer-sheet form.new-agent'))`, 'Mobile composer bottom sheet open')
  await waitFor(
    `(() => {
      const inp = document.getElementById('new-agent-first-input');
      if (!inp) return false;
      const r = inp.getBoundingClientRect();
      return r.width > 100 && r.height >= 44;
    })()`,
    'Mobile composer bottom sheet shows #new-agent-first-input immediately without More options',
  )

  // Drag-over on composer sheet
  await dispatchDragFiles('.new-agent-dialog.is-composer-sheet .new-agent-draft-pane-sheet, .new-agent-dialog.is-composer-sheet form.new-agent', 'dragenter')
  await dispatchDragFiles('.new-agent-dialog.is-composer-sheet .new-agent-draft-pane-sheet, .new-agent-dialog.is-composer-sheet form.new-agent', 'dragover')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-dialog.is-composer-sheet .new-agent-draft-composer.is-dropping')) && Boolean(document.querySelector('.new-agent-dialog.is-composer-sheet .new-agent-drop-overlay'))`,
    'Mobile .new-agent-draft-composer.is-dropping visual dropzone activates on dragover',
  )
  await dispatchDragFiles('.new-agent-dialog.is-composer-sheet .new-agent-draft-pane-sheet, .new-agent-dialog.is-composer-sheet form.new-agent', 'dragleave')
  await waitFor(`!document.querySelector('.new-agent-dialog.is-composer-sheet .new-agent-draft-composer.is-dropping')`, 'Mobile .is-dropping clears on dragleave')

  // Paste PNG directly onto mobile composer sheet -> uploads and renders thumb immediately
  await setState({ clearRequests: true })
  await dispatchPngPaste('.new-agent-dialog.is-composer-sheet #new-agent-first-input', 'mobile-shot.png')
  await waitForFn(
    async () => (await getRequests()).some((r) => r.kind === 'session-upload' || r.kind === 'host-upload'),
    'Mobile paste triggered upload endpoint',
  )
  await waitFor(
    `(() => {
      const img = document.querySelector('.new-agent-dialog.is-composer-sheet .attach-strip img.attach-thumb');
      return Boolean(img && img.complete && img.naturalWidth > 0);
    })()`,
    'Mobile .attach-strip img.attach-thumb rendered inside composer sheet',
  )
  console.log('PASS 3: Desktop & Mobile 390x844 composer sheet drag-and-drop .is-dropping + immediate paste')

  // =========================================================================
  // TEST 4: Cross-Host Attachment Guard
  // =========================================================================
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-first-input'))`, 'Cross-host draft pane ready')
  await dispatchPngPaste('#new-agent-first-input', 'host1-only.png')
  await waitFor(`Boolean(document.querySelector('.attach-strip .attach-chip.is-pic:not(.is-other)'))`, 'Host 1 image chip rendered')

  // Switch session to Host 2 (sess-b1 / beta-host)
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await waitFor(`Boolean(document.querySelector('.listbox-select-pop [role="option"]'))`, 'Session picker opened')
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.listbox-select-pop [role="option"]')].find((o) => /beta-host/i.test(o.textContent || ''));
    if (!opt) throw new Error('beta-host session option not found');
    opt.click();
  })()`)
  await waitFor(`Boolean(document.querySelector('.attach-strip .attach-chip.is-pic.is-other'))`, 'Cross-host .attach-chip.is-other rendered after switching to Host 2')

  await setState({ clearRequests: true })
  await evalJson(`document.querySelector('.new-agent-draft-pane button[type="submit"]').click()`)
  await pollDelay(300)
  const crossHostReqs = await getRequests()
  assert.equal(
    crossHostReqs.filter((r) => r.kind === 'start-agent').length,
    0,
    `Cross-host attachment must block launch without calling start-agent, got: ${JSON.stringify(crossHostReqs)}`,
  )
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-draft-pane'))`), true, 'Draft pane must stay open when cross-host launch is blocked')
  console.log('PASS 4: Cross-host attachment renders .is-other and blocks launch')

  // =========================================================================
  // TEST 5: Missing Folder Inline Create folder (mkdir)
  // =========================================================================
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, preflightMode: 'missing_dir', route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-dir-err-row .new-agent-dir-quick-btn:not(.btn-ghost)'))`, 'missing_dir inline Create folder button rendered')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.new-agent-draft-pane button[type="submit"]')?.disabled)`),
    true,
    'Launch button must be disabled while dir is missing',
  )
  await setState({ clearRequests: true })
  await evalJson(`document.querySelector('.new-agent-dir-err-row .new-agent-dir-quick-btn:not(.btn-ghost)').click()`)
  await waitForFn(
    async () => (await getRequests()).some((r) => r.kind === 'mkdir'),
    '/files/mkdir called on Create folder click',
  )
  await waitFor(`!document.querySelector('.new-agent-dir-err-row')`, 'missing_dir error cleared after mkdir & preflight re-run')
  await waitFor(`!document.querySelector('.new-agent-draft-pane button[type="submit"]')?.disabled`, 'Launch button re-enabled after mkdir')
  console.log('PASS 5: Missing folder inline Create folder calls /files/mkdir, re-runs preflight to ok, enables launch')

  // =========================================================================
  // TEST 6: Single Draft Tab × Close Protection
  // =========================================================================
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await waitFor(`document.querySelectorAll('.term-tab').length === 1 && !document.querySelector('.new-agent-draft-pane')`, 'Initial sess-a1 session tab mounted cleanly')
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-model-select'))`, 'Draft tab 1 opened')

  // 6a: Change ONLY effort inside unified model popover -> no dirty dot, clicking tab × closes immediately with NO confirm dialog
  await waitFor(`document.getElementById('new-agent-model-select')?.textContent?.includes('Sonnet 5.5')`, 'Draft tab 1 launch info loaded')
  await waitFor(`Boolean(document.querySelector('.term-tab[aria-current="page"] .term-tab-x'))`, 'Draft tab 1 active in tab bar')
  await evalJson(`document.getElementById('new-agent-model-select').click()`)
  await waitFor(`document.querySelectorAll('.new-agent-hm-effort-row [role="radio"]').length >= 4`, 'Unified popover effort segmented bar opened')
  await evalJson(`(() => {
    const opts = [...document.querySelectorAll('.new-agent-hm-effort-row [role="radio"]')];
    const target = opts.find((o) => /High/i.test(o.textContent || '')) || opts[opts.length - 1];
    target.click();
  })()`)
  await waitFor(`document.getElementById('new-agent-model-select')?.textContent?.includes('High')`, 'Effort updated to High inside merged pill')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'Unified model popover closed')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.term-tab[aria-current="page"] .agent-tab-dirty-dot'))`),
    false,
    'Model/effort-only edit must NOT show .agent-tab-dirty-dot',
  )
  await evalJson(`document.querySelector('.term-tab[aria-current="page"] .term-tab-x').click()`)
  await waitFor(`!document.querySelector('.new-agent-draft-pane')`, 'Draft tab with only model/effort change closes immediately')
  assert.equal(
    await evalJson(`document.querySelectorAll('[role="dialog"]').length`),
    0,
    'Model/effort-only close must NOT open a confirm dialog',
  )

  // 6b: Open fresh draft tab, type text -> dirty dot appears -> tab × opens Confirm -> Cancel keeps tab -> Confirm closes
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-first-input'))`, 'Draft tab 2 opened')
  await evalJson(`document.getElementById('new-agent-first-input').focus()`)
  await dispatchKey({ key: 'h', code: 'KeyH', keyCode: 72, text: 'h' })
  await dispatchKey({ key: 'i', code: 'KeyI', keyCode: 73, text: 'i' })
  await waitFor(`document.getElementById('new-agent-first-input').value === 'hi'`, 'Typed hi in draft tab 2')
  await waitFor(`Boolean(document.querySelector('.term-tab[aria-current="page"] .agent-tab-dirty-dot'))`, '.agent-tab-dirty-dot appears after typing text')

  // Click tab × -> Confirm opens
  await evalJson(`document.querySelector('.term-tab[aria-current="page"] .term-tab-x').click()`)
  await waitFor(`Boolean(document.querySelector('[role="dialog"] .btn-danger'))`, 'Discard Confirm dialog opens on dirty draft tab close')
  // Click Cancel -> tab & text preserved
  await evalJson(`(() => {
    const dlg = document.querySelector('[role="dialog"]');
    const cancel = [...dlg.querySelectorAll('button')].find((b) => !b.classList.contains('btn-danger') && !b.classList.contains('dlg-x'));
    if (!cancel) throw new Error('Cancel button not found in Confirm');
    cancel.click();
  })()`)
  await waitFor(`!document.querySelector('[role="dialog"]')`, 'Confirm closed on Cancel')
  assert.equal(await evalJson(`document.getElementById('new-agent-first-input')?.value`), 'hi', 'Cancel must preserve draft tab and typed text')

  // Click tab × again -> Confirm -> tab closes
  await evalJson(`document.querySelector('.term-tab[aria-current="page"] .term-tab-x').click()`)
  await waitFor(`Boolean(document.querySelector('[role="dialog"] .btn-danger'))`, 'Discard Confirm re-opens')
  await evalJson(`document.querySelector('[role="dialog"] .btn-danger').click()`)
  await waitFor(`!document.querySelector('[role="dialog"]') && !document.querySelector('.new-agent-draft-pane')`, 'Confirm closes dirty draft tab')
  console.log('PASS 6: Single draft tab close protection (effort-only closes silently; typed draft shows dot + Confirm Cancel/Confirm)')

  // =========================================================================
  // TEST 7: Draft Toolbar Icon Button Geometry & Centering (Desktop 1440x900 + Mobile 390x844)
  // =========================================================================
  const assertToolbarIconsCentered = async (scopeSel, expectedSizes, label) => {
    const metrics = await evalJson(`(() => {
      const root = document.querySelector(${JSON.stringify(scopeSel)});
      if (!root) throw new Error('Toolbar scope not found: ' + ${JSON.stringify(scopeSel)});
      const sels = [
        '.new-agent-attach-btn',
        '.new-agent-perm-trigger.is-default-icon',
        '.new-agent-draft-more-btn',
      ];
      return sels.map((sel) => {
        const btn = root.querySelector(sel);
        if (!btn) throw new Error('Button not found: ' + sel);
        const svg = btn.querySelector('svg');
        if (!svg) throw new Error('SVG not found inside: ' + sel);
        const b = btn.getBoundingClientRect();
        const s = svg.getBoundingClientRect();
        const cs = getComputedStyle(btn);
        const svgCs = getComputedStyle(svg);
        const dx = Math.abs((s.left + s.right) / 2 - (b.left + b.right) / 2);
        const dy = Math.abs((s.top + s.bottom) / 2 - (b.top + b.bottom) / 2);
        return {
          sel,
          id: btn.id || '',
          w: b.width,
          h: b.height,
          svgW: s.width,
          svgH: s.height,
          dx,
          dy,
          radius: cs.borderRadius,
          svgColor: svgCs.color,
          cx: (b.left + b.right) / 2,
          cy: (b.top + b.bottom) / 2,
        };
      });
    })()`)
    const radii = new Set(metrics.map((m) => m.radius))
    assert.equal(radii.size, 1, `${label}: all 3 icon buttons must share border-radius, got ${JSON.stringify(metrics)}`)
    for (const m of metrics) {
      assert.ok(
        Math.abs(m.w - m.h) <= 0.5,
        `${label} ${m.sel}: button must be square (got ${m.w}x${m.h})`,
      )
      assert.ok(
        expectedSizes.some((sz) => Math.abs(m.w - sz) <= 0.5 && Math.abs(m.h - sz) <= 0.5),
        `${label} ${m.sel}: expected size in ${JSON.stringify(expectedSizes)}, got ${m.w}x${m.h}`,
      )
      assert.ok(
        m.dx <= 0.75 && m.dy <= 0.75,
        `${label} ${m.sel}: SVG must be centered within <=0.75px (got dx=${m.dx.toFixed(3)}px, dy=${m.dy.toFixed(3)}px)`,
      )
    }
    return metrics
  }

  const pickAgyHarness = async () => {
    await evalJson(`document.getElementById('new-agent-model-select').click()`)
    await waitFor(`Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet'))`, 'HM picker opened for AGY')
    // On mobile sheet, it may open on the current harness's models view with a back button to harness list
    const needBack = await evalJson(`Boolean(document.querySelector('.new-agent-hm-sheet') && !document.querySelector('.new-agent-hm-sheet-harness-row'))`)
    if (needBack) {
      await evalJson(`(() => {
        const back = document.querySelector('.new-agent-hm-sheet button[aria-label], .new-agent-hm-sheet .new-agent-hm-sheet-back, .new-agent-hm-sheet header button');
        if (!back) throw new Error('Mobile HM sheet back button not found');
        back.click();
      })()`)
      await waitFor(`Boolean(document.querySelector('.new-agent-hm-sheet-harness-row'))`, 'Mobile HM sheet harness list shown')
    }
    await evalJson(`(() => {
      const btn = [...document.querySelectorAll('.new-agent-hm-rail-item, .new-agent-hm-sheet-harness-row')].find((b) => /Antigravity/i.test(b.textContent || ''));
      if (!btn) throw new Error('Antigravity harness button not found');
      btn.click();
    })()`)
    await waitFor(`[...document.querySelectorAll('.new-agent-hm-model-row')].some((r) => /Gemini/i.test(r.textContent || ''))`, 'AGY Gemini model visible')
    await evalJson(`(() => {
      const row = [...document.querySelectorAll('.new-agent-hm-model-row')].find((r) => /Gemini/i.test(r.textContent || ''));
      row.click();
    })()`)
    await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'HM picker closed after AGY pick')
  }

  // 7a: Desktop 1440x900 (switch to AGY so #new-agent-agy-mode-select.is-default-icon renders + hover color check)
  await openPage({ width: 1440, height: 900, mobile: false, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-model-select'))`, 'Desktop draft pane toolbar ready')
  await pickAgyHarness()
  await waitFor(`Boolean(document.querySelector('.new-agent-draft-pane #new-agent-agy-mode-select.is-default-icon'))`, 'Desktop AGY default shield trigger rendered')
  const desktopAgyMetrics = await assertToolbarIconsCentered('.new-agent-draft-pane', [30], 'Desktop 1440x900')

  // Verify hovering the shield button darkens <svg> to --term-fg (matching hovered attach button)
  const shieldDesktop = desktopAgyMetrics.find((m) => m.sel.includes('perm-trigger'))
  const attachDesktop = desktopAgyMetrics.find((m) => m.sel.includes('attach-btn'))
  const restShieldColor = shieldDesktop.svgColor
  await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: attachDesktop.cx, y: attachDesktop.cy })
  await pollDelay(180)
  const attachHoverColor = await evalJson(`getComputedStyle(document.querySelector('.new-agent-draft-pane .new-agent-attach-btn svg')).color`)
  await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: shieldDesktop.cx, y: shieldDesktop.cy })
  await pollDelay(180)
  const shieldHoverColor = await evalJson(`getComputedStyle(document.querySelector('.new-agent-draft-pane .new-agent-perm-trigger.is-default-icon svg')).color`)
  assert.notEqual(shieldHoverColor, restShieldColor, `Desktop hovered shield SVG color must darken from resting ${restShieldColor}`)
  assert.equal(
    shieldHoverColor,
    attachHoverColor,
    `Desktop hovered shield SVG color (${shieldHoverColor}) must match hovered attach SVG color (${attachHoverColor})`,
  )

  // 7b: Mobile 390x844 (.is-composer-sheet, switch to AGY so #new-agent-agy-mode-select.is-default-icon renders)
  await openPage({ width: 390, height: 844, mobile: true, zeroSessions: false, route: '/?s=sess-a1&pane=w1%3Ap1' })
  await waitFor(`Boolean(document.querySelector('.term-root, .app-shell, .convo-page, main')) && !document.querySelector('.new-agent-dialog.is-composer-sheet') && !document.querySelector('.new-agent-draft-pane')`, 'Mobile initial page loaded cleanly')
  await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
  await waitFor(`Boolean(document.querySelector('.new-agent-dialog.is-composer-sheet #new-agent-model-select'))`, 'Mobile composer sheet toolbar ready')
  await pickAgyHarness()
  await waitFor(`Boolean(document.querySelector('.new-agent-dialog.is-composer-sheet #new-agent-agy-mode-select.is-default-icon'))`, 'Mobile AGY default shield trigger rendered')
  const mobileAgyMetrics = await assertToolbarIconsCentered('.new-agent-dialog.is-composer-sheet', [32, 36], 'Mobile 390x844')
  const fmtMetrics = (arr) => arr.map((m) => `${m.sel}:${m.w}x${m.h}(dx=${m.dx.toFixed(2)},dy=${m.dy.toFixed(2)})`).join(' ')
  console.log(`PASS 7: Draft toolbar icon buttons square & centered | desktop=[${fmtMetrics(desktopAgyMetrics)}] | mobile=[${fmtMetrics(mobileAgyMetrics)}]`)

  console.log('test-new-convo-paste-e2e: all tests passed')
} finally {
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  await stopProcessGroup(proc)
  await closeHttpServer(server)
  try {
    rmSync(profileDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  } catch {}
}
