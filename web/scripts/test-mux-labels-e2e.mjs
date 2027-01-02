// Real headless Chromium E2E test against built appDist() verifying:
// 1. Mixed herdr + tmux agent list (including pinned, waiting, child subagent + bg cmd, and tmux rows)
//    across phone (390x844 touch), tablet portrait (820x1180 touch), tablet landscape (1180x820 touch &
//    1366x1024 touch), and desktop (1440x900 non-touch):
//    - Zero [data-mux] / .mux-badge inside .convo-list-row (and child sub-rows), both unfiltered and
//      after filtering by "tmux".
//    - Session group headers (.convo-list-gmux[data-mux]) still render herdr & tmux badges.
//    - Status bar (.wb-status-session-kind[data-mux]) still shows the active agent's session type on width >= 760.
//    - Hover card (.convo-row-tip .convo-list-mux) appears on non-touch desktop (1440x900) and does NOT
//      appear on touch iPad viewports (1180x820, 1366x1024).
// 2. BroadcastDialog rows render zero [data-mux] badges while filtering by "tmux" still finds tmux targets.
// 3. Quick Switcher (palette.tsx) searches agents by "tmux" and "herdr" with zero [data-mux] badges.
// 4. New Agent History "Import into" target menu shows herdr/tmux only as a trailing MuxBadge (no duplicate text).
// 5. UpdateNotice stale-page behavior:
//    - Dismissing the sticky update toast re-prompts on next visibilitychange return.
//    - Returning after >= 30 min in background with an unsent draft or open dialog does NOT reload and prompts.
//    - Returning after >= 30 min in background with no draft and no open dialog auto-reloads and logs both
//      before/after versions to the browser console.

import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const requireBrowser = cliArgs.includes('--require-browser')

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
      /* ignore */
    }
  }
  return candidates.find((p) => existsSync(p))
}

function encodeWsFrame(opcode, payloadBuf) {
  const len = payloadBuf.length
  let header
  if (len < 126) {
    header = Buffer.from([0x80 | opcode, len])
  } else if (len < 65536) {
    header = Buffer.alloc(4)
    header[0] = 0x80 | opcode
    header[1] = 126
    header.writeUInt16BE(len, 2)
  } else {
    header = Buffer.alloc(10)
    header[0] = 0x80 | opcode
    header[1] = 127
    header.writeBigUInt64BE(BigInt(len), 2)
  }
  return Buffer.concat([header, payloadBuf])
}

function acceptWs(req, socket, onMessage) {
  const key = req.headers['sec-websocket-key']
  const accept = createHash('sha1')
    .update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11')
    .digest('base64')
  socket.write(
    'HTTP/1.1 101 Switching Protocols\r\n' +
      'Upgrade: websocket\r\n' +
      'Connection: Upgrade\r\n' +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`,
  )
  const writable = () => !socket.destroyed && !socket.writableEnded
  const safeWrite = (frame) => {
    if (writable()) socket.write(frame)
  }
  socket.on('error', () => {})
  const sendText = (obj) => safeWrite(encodeWsFrame(0x1, Buffer.from(JSON.stringify(obj), 'utf8')))
  let buf = Buffer.alloc(0)
  socket.on('data', (chunk) => {
    if (!writable()) return
    buf = Buffer.concat([buf, chunk])
    while (buf.length >= 2) {
      const opcode = buf[0] & 0x0f
      const masked = (buf[1] & 0x80) !== 0
      let len = buf[1] & 0x7f
      let off = 2
      if (len === 126) {
        if (buf.length < 4) return
        len = buf.readUInt16BE(2)
        off = 4
      } else if (len === 127) {
        if (buf.length < 10) return
        len = Number(buf.readBigUInt64BE(2))
        off = 10
      }
      const need = off + (masked ? 4 : 0) + len
      if (buf.length < need) return
      const payload = Buffer.alloc(len)
      if (masked) {
        const mask = buf.subarray(off, off + 4)
        for (let i = 0; i < len; i++) payload[i] = buf[off + 4 + i] ^ mask[i & 3]
      } else {
        buf.copy(payload, 0, off, off + len)
      }
      buf = buf.subarray(need)
      if (opcode === 0x8) {
        socket.end()
        return
      }
      if (opcode === 0x9) {
        safeWrite(encodeWsFrame(0xa, payload))
      } else if (opcode === 0x1) {
        try {
          const msg = JSON.parse(payload.toString('utf8'))
          if (msg.t === 'ping') sendText({ t: 'pong', ts: msg.ts })
          else onMessage?.(msg, sendText)
        } catch {
          /* ignore */
        }
      }
    }
  })
  return {
    socket,
    sendText,
    close: () => {
      try {
        socket.destroy()
      } catch {
        /* ignore */
      }
    },
  }
}

class CDPClient {
  constructor(wsUrl) {
    this.wsUrl = wsUrl
    this.ws = null
    this.nextId = 1
    this.pending = new Map()
    this.events = new Map()
  }
  on(method, fn) {
    if (!this.events.has(method)) this.events.set(method, new Set())
    this.events.get(method).add(fn)
  }
  async connect() {
    await new Promise((resolveConn, rejectConn) => {
      const ws = new WebSocket(this.wsUrl)
      this.ws = ws
      ws.addEventListener('open', () => resolveConn())
      ws.addEventListener('error', (e) => rejectConn(e))
      ws.addEventListener('message', (ev) => {
        const msg = JSON.parse(String(ev.data))
        if (msg.id && this.pending.has(msg.id)) {
          const { resolve: res, reject: rej } = this.pending.get(msg.id)
          this.pending.delete(msg.id)
          if (msg.error) rej(new Error(msg.error.message || JSON.stringify(msg.error)))
          else res(msg.result)
        } else if (msg.method && this.events.has(msg.method)) {
          for (const fn of this.events.get(msg.method)) fn(msg.params)
        }
      })
    })
  }
  send(method, params = {}) {
    const id = this.nextId++
    return new Promise((res, rej) => {
      this.pending.set(id, { resolve: res, reject: rej })
      this.ws.send(JSON.stringify({ id, method, params }))
    })
  }
  async evalJson(expr) {
    const r = await this.send('Runtime.evaluate', {
      expression: expr,
      awaitPromise: true,
      returnByValue: true,
    })
    if (r.exceptionDetails) {
      throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text || 'Runtime.evaluate exception')
    }
    return r.result?.value
  }
  close() {
    try {
      this.ws?.close()
    } catch {
      /* ignore */
    }
  }
}

async function waitFor(fn, label, timeoutMs = 12000, stepMs = 50) {
  const deadline = Date.now() + timeoutMs
  let last
  while (Date.now() < deadline) {
    last = await fn()
    if (last) return last
    await new Promise((r) => setTimeout(r, stepMs))
  }
  throw new Error(`Timed out waiting for ${label} after ${timeoutMs}ms (last=${JSON.stringify(last)})`)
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

function readBody(req) {
  return new Promise((resolveBody) => {
    let raw = ''
    req.on('data', (c) => (raw += c))
    req.on('end', () => resolveBody(raw))
  })
}

async function run() {
  const chromeBin = findChromium()
  if (!chromeBin || typeof WebSocket !== 'function') {
    const msg = 'skipped (requires headless Chromium + Node 22+ WebSocket)'
    if (requireBrowser) throw new Error(`test-mux-labels-e2e: ${msg}`)
    console.log(`test-mux-labels-e2e: ${msg}`)
    return
  }
  const distDir = await appDist()
  const nowSec = Math.floor(Date.now() / 1000)
  const nowMs = Date.now()

  const hosts = [
    {
      id: 1,
      name: 'alpha-node',
      address: '10.0.0.11',
      port: 22,
      username: 'operator',
      auth: 'key',
      corrald_state: 'running',
      capabilities: {
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed' },
      },
    },
    {
      id: 2,
      name: 'beta-node',
      address: '10.0.0.12',
      port: 22,
      username: 'operator',
      auth: 'key',
      corrald_state: 'running',
      capabilities: {
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed' },
      },
    },
  ]

  const sessions = [
    {
      id: 'aaaa0000000000000000000000000001',
      host_id: 1,
      host_name: 'alpha-node',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'api-gateway',
      display_name: 'api-gateway',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 36,
      title: '',
      meta: {
        t: 'herdr',
        session: 'api-gateway',
        version: '0.9.5',
        waiting: 0,
        focused_pane: 'ws-api:p1',
        workspaces: [
          {
            id: 'ws-api',
            label: 'api-gateway',
            number: 1,
            status: 'working',
            focused: true,
            agents: [
              {
                pane_id: 'ws-api:p1',
                agent: 'claude',
                status: 'working',
                title: 'Review request routing policy',
                cwd: '/srv/projects/api-gateway',
                since: nowMs - 180_000,
                bg: 'running',
                bg_n: 1,
                bg_agent_list: [
                  {
                    id: 'sub-worker-1',
                    agent: 'codex',
                    task: 'Verify upstream retry backoff',
                    since: nowMs - 60_000,
                  },
                ],
                bg_cmds: 1,
                bg_cmd_list: [
                  {
                    task: 'bg-cmd-1',
                    title: 'Run integration probe',
                    desc: 'go test ./internal/proxy',
                    since: nowMs - 45_000,
                  },
                ],
              },
            ],
          },
        ],
      },
    },
    {
      id: 'aaaa0000000000000000000000000002',
      host_id: 1,
      host_name: 'alpha-node',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'deploy-ops',
      display_name: 'deploy-ops',
      created_at: nowSec - 800,
      viewers: 1,
      cols: 120,
      rows: 36,
      title: '',
      meta: {
        t: 'herdr',
        session: 'deploy-ops',
        version: '0.9.5',
        waiting: 1,
        focused_pane: 'ws-dep:p1',
        workspaces: [
          {
            id: 'ws-dep',
            label: 'deploy-ops',
            number: 1,
            status: 'blocked',
            focused: true,
            agents: [
              {
                pane_id: 'ws-dep:p1',
                agent: 'claude',
                status: 'blocked',
                wait_kind: 'approve',
                title: 'Check container health probes',
                cwd: '/srv/projects/deploy-ops',
                since: nowMs - 90_000,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'aaaa0000000000000000000000000003',
      host_id: 2,
      host_name: 'beta-node',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'ops-worker',
      tmux_session_id: '$1',
      tmux_socket: '',
      created_at: nowSec - 700,
      viewers: 1,
      cols: 120,
      rows: 36,
      title: '',
      meta: {
        t: 'tmux',
        session: 'ops-worker',
        session_id: '$1',
        server_pid: '4201',
        socket_path: '/tmp/tmux-1000/default',
        waiting: 0,
        focused_pane: '%1',
        workspaces: [
          {
            id: '@1',
            label: 'queue-check',
            number: 1,
            status: 'idle',
            focused: true,
            agents: [
              {
                pane_id: '%1',
                pane_index: 0,
                agent: 'codex',
                status: 'idle',
                title: 'Inspect queue backlog worker',
                cwd: '/srv/projects/queue-worker',
                since: nowMs - 120_000,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'aaaa0000000000000000000000000004',
      host_id: 2,
      host_name: 'beta-node',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'docs-sync',
      display_name: 'docs-sync',
      created_at: nowSec - 600,
      viewers: 1,
      cols: 120,
      rows: 36,
      title: '',
      meta: {
        t: 'herdr',
        session: 'docs-sync',
        version: '0.9.5',
        waiting: 0,
        focused_pane: 'ws-doc:p1',
        workspaces: [
          {
            id: 'ws-doc',
            label: 'docs-sync',
            number: 1,
            status: 'done',
            focused: true,
            agents: [
              {
                pane_id: 'ws-doc:p1',
                agent: 'claude',
                status: 'done',
                title: 'Verify changelog links',
                cwd: '/srv/projects/docs-sync',
                since: nowMs - 60_000,
              },
            ],
          },
          {
            id: 'ws-doc-2',
            label: 'docs-lint',
            number: 2,
            status: 'idle',
            focused: false,
            agents: [
              {
                pane_id: 'ws-doc:p2',
                agent: 'codex',
                status: 'idle',
                title: 'Check markdown references',
                cwd: '/srv/projects/docs-sync',
                since: nowMs - 55_000,
              },
            ],
          },
          {
            id: 'ws-doc-3',
            label: 'docs-build',
            number: 3,
            status: 'idle',
            focused: false,
            agents: [
              {
                pane_id: 'ws-doc:p3',
                agent: 'claude',
                status: 'idle',
                title: 'Build release archive',
                cwd: '/srv/projects/docs-sync',
                since: nowMs - 50_000,
              },
            ],
          },
          {
            id: 'ws-doc-4',
            label: 'docs-check',
            number: 4,
            status: 'idle',
            focused: false,
            agents: [
              {
                pane_id: 'ws-doc:p4',
                agent: 'codex',
                status: 'idle',
                title: 'Validate sitemap index',
                cwd: '/srv/projects/docs-sync',
                since: nowMs - 45_000,
              },
            ],
          },
        ],
      },
    },
  ]

  let gatewayVersion = '0.3.1'
  let bootstrapCount = 0
  let docLoadCount = 0
  let prefs = {
    lang: 'en',
    onboardingDismissed: true,
    pinnedAgents: ['1|api-gateway|ws-api:p1'],
    sidebarGroup: 'status',
    sidebarSort: 'recent',
  }
  const instance = 'mux-e2e-inst-1'
  let gwNowUs = Date.now() * 1000

  const server = http.createServer(async (req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = u.pathname
    const json = (code, body) => {
      gwNowUs = Math.max(gwNowUs + 1000, Date.now() * 1000)
      res.writeHead(code, {
        'Content-Type': 'application/json; charset=utf-8',
        'X-Corral-Instance': instance,
        'X-Corral-Now': String(gwNowUs),
        'X-Corral-Version': gatewayVersion,
      })
      res.end(JSON.stringify(body))
    }

    if (p === '/api/bootstrap') {
      bootstrapCount++
      return json(200, {
        setup_needed: false,
        default_language: 'en',
        instance,
        version: gatewayVersion,
        forwarding: false,
        code: false,
        upload_max_bytes: 10_000_000,
        recording: false,
        exited_agents: false,
        user: { id: 1, username: 'operator', display_name: 'Operator', role: 'admin', must_change_password: false },
      })
    }
    if (p === '/api/me') {
      return json(200, { id: 1, username: 'operator', display_name: 'Operator', role: 'admin' })
    }
    if (p === '/api/me/settings' && req.method === 'GET') {
      return json(200, prefs)
    }
    if (p === '/api/me/settings' && (req.method === 'PUT' || req.method === 'PATCH')) {
      const body = JSON.parse((await readBody(req)) || '{}')
      prefs = { ...prefs, ...(body.set ?? body) }
      return json(200, prefs)
    }
    if (p === '/api/hosts' && req.method === 'GET') {
      return json(200, hosts)
    }
    if (p === '/api/sessions' && req.method === 'GET') {
      return json(200, sessions)
    }
    if (p === '/api/shared' || p === '/api/alerts') return json(200, [])
    if (p === '/api/corrald/status') return json(200, { hosts: [] })
    if (/^\/api\/sessions\/[^/]+\/agent-sessions$/.test(p)) {
      return json(200, {
        sessions: [
          {
            id: 'hist-1',
            kind: 'claude',
            title: 'Previous audit task',
            dir: '/srv/projects/api-gateway',
            repo: '/srv/projects/api-gateway',
            modified: nowMs - 300_000,
            first: 'Audit gateway routes',
            last: 'Completed verification',
          },
        ],
        projects: [{ path: '/srv/projects/api-gateway', name: 'api-gateway', last_modified: nowMs - 300_000 }],
        more: false,
        checked: 1,
        oldest: nowMs - 300_000,
      })
    }
    const convoM = /^\/api\/sessions\/([^/]+)\/conversation$/.exec(p)
    if (convoM) {
      const sid = convoM[1]
      const sess = sessions.find((s) => s.id === sid)
      const ag = sess?.meta?.workspaces?.[0]?.agents?.[0]
      return json(200, {
        available: true,
        bind: {
          agent: ag?.agent || 'claude',
          session: `log-${sid}`,
          cwd: ag?.cwd || '/srv/projects/app',
          pid: 4100,
          start: 100,
          pane: ag?.pane_id || 'ws-api:p1',
          title: ag?.title || 'Task',
        },
        entries: [
          { id: 'u-1', seq: 1, role: 'user', ts: new Date(nowMs - 60_000).toISOString(), parts: [{ kind: 'text', text: 'Inspect service status' }] },
          { id: 'a-2', seq: 2, role: 'assistant', ts: new Date(nowMs - 30_000).toISOString(), parts: [{ kind: 'text', text: ag?.title || 'Ready' }] },
        ],
        gen: 1,
        rev: 1,
        older: false,
      })
    }
    if (/^\/api\/sessions\/[^/]+\/(?:herdr\/panes\/[^/]+\/screen|conversation\/screen)$/.test(p)) {
      return json(200, { text: 'Ready.\n', digest: 'dig-1' })
    }
    if (p.startsWith('/api/')) return json(200, {})

    let rel = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
    let fp = join(distDir, rel)
    if (!existsSync(fp) || statSync(fp).isDirectory()) fp = join(distDir, 'index.html')
    if (fp.endsWith('index.html')) docLoadCount++
    res.writeHead(200, { 'Content-Type': MIME[extname(fp)] || 'application/octet-stream' })
    res.end(readFileSync(fp))
  })

  server.on('upgrade', (req, socket) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    if (u.pathname === '/api/events/ws') {
      acceptWs(req, socket, (msg, sendText) => {
        if (msg.t === 'watch') sendText({ t: 'cover', hosts: [1, 2] })
      })
      return
    }
    socket.destroy()
  })

  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const profileDir = mkdtempSync(join(webDir, 'node_modules', '.cache', 'mux-labels-e2e-'))
  const chrome = spawn(
    chromeBin,
    [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      `--user-data-dir=${profileDir}`,
      '--remote-debugging-port=0',
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  let cdpPort = 0
  await new Promise((resolveStart, rejectStart) => {
    const onData = (buf) => {
      const m = /DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//.exec(String(buf))
      if (m) {
        cdpPort = Number(m[1])
        resolveStart()
      }
    }
    chrome.stderr.on('data', onData)
    chrome.stdout.on('data', onData)
    chrome.on('exit', (code) => rejectStart(new Error(`Chromium exited early with code ${code}`)))
    setTimeout(() => rejectStart(new Error('Timed out waiting for Chromium DevTools port')), 15000)
  })

  let cdp = null
  const consoleLogs = []
  try {
    const page = await waitPageTarget(cdpPort)
    cdp = new CDPClient(page.webSocketDebuggerUrl)
    await cdp.connect()
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')
    cdp.on('Runtime.consoleAPICalled', (params) => {
      const text = (params.args || []).map((a) => (a.value !== undefined ? String(a.value) : a.description || '')).join(' ')
      consoleLogs.push(text)
    })

    const setInputValue = async (selector, val) => {
      await cdp.evalJson(`(() => {
        const el = document.querySelector(${JSON.stringify(selector)});
        if (!el) throw new Error('missing input: ' + ${JSON.stringify(selector)});
        const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
        const setter = Object.getOwnPropertyDescriptor(proto, 'value').set;
        setter.call(el, ${JSON.stringify(val)});
        el.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
    }

    const openListOnViewport = async ({ width, height, touch, label, group = 'status' }) => {
      prefs = { ...prefs, sidebarGroup: group, sidebarSort: 'recent' }
      await cdp.evalJson(`try { localStorage.removeItem('corral.prefs.1'); } catch {}`).catch(() => {})
      await cdp.send('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp.send('Emulation.setEmulatedMedia', {
        features: [
          { name: 'pointer', value: touch ? 'coarse' : 'fine' },
          { name: 'hover', value: touch ? 'none' : 'hover' },
        ],
      })
      await cdp.send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 1,
        mobile: touch,
      })
      await cdp.send('Page.navigate', { url: `${baseUrl}/agents` })
      await waitViewportReady((e) => cdp.evalJson(e), width, height, { mobile: touch })
      // Wait for app to render /agents; on tablet portrait (820) open the switcher if sidebar is folded.
      await waitFor(
        () =>
          cdp.evalJson(`(() => {
            const visibleRows = [...document.querySelectorAll('.wb-tree-session, button.convo-list-row[data-row]')].filter((el) => el.getBoundingClientRect().width > 0);
            if (visibleRows.length >= 4) return true;
            const pick = document.querySelector('.convo-side-btn, .convo-bar-pick');
            if (pick) { pick.click(); return false; }
            return false;
          })()`),
        `${label}: >= 4 visible agent rows`,
      )
      // Verify pointer media query matches expected touch vs desktop mode.
      const coarse = await cdp.evalJson(`window.matchMedia('(pointer: coarse)').matches`)
      assert.equal(coarse, touch, `${label}: expected (pointer: coarse) === ${touch}`)
    }

    const ensureSearchOpen = async () => {
      await cdp.evalJson(`(() => {
        if (!document.querySelector('.wb-tree-search, .list-search input')) {
          const btn = document.querySelector('.list-search-btn');
          if (btn) btn.click();
        }
      })()`)
      await waitFor(() => cdp.evalJson(`!!document.querySelector('.wb-tree-search, .list-search input')`), 'list search input')
    }

    const verifyViewport = async (vp) => {
      // A. Default view with pinned + waiting + child subagent/bg cmd + tmux mixed rows
      await openListOnViewport({ ...vp, group: 'status' })
      const base = await cdp.evalJson(`(() => {
        const rows = [...document.querySelectorAll('.wb-tree-session, .convo-list-row')].filter((el) => el.getBoundingClientRect().width > 0);
        const subRows = [...document.querySelectorAll('.wb-tree-session.is-child, .convo-list-row.is-child')].filter((el) => el.getBoundingClientRect().width > 0);
        const rowTexts = rows.map((el) => (el.innerText || '').trim());
        return {
          hasLegacyList: document.querySelectorAll('button.convo-list-row[data-row]').length > 0,
          rowCount: rows.length,
          subRowCount: subRows.length,
          hasHerdr: rowTexts.some((t) => t.includes('Review request routing policy')),
          hasWaiting: rowTexts.some((t) => t.includes('Check container health probes')),
          hasTmux: rowTexts.some((t) => t.includes('Inspect queue backlog worker')),
          rowDataMux: document.querySelectorAll('.wb-tree-session [data-mux], .convo-list-row [data-mux]').length,
          rowMuxBadge: document.querySelectorAll('.wb-tree-session .mux-badge, .convo-list-row .mux-badge').length,
          subDataMux: document.querySelectorAll('.wb-tree-session.is-child [data-mux], .convo-list-row.is-child [data-mux]').length,
          subMuxBadge: document.querySelectorAll('.wb-tree-session.is-child .mux-badge, .convo-list-row.is-child .mux-badge').length,
        };
      })()`)
      assert.ok(base.rowCount >= 7, `${vp.label}: expected >= 7 mixed rows, got ${base.rowCount}`)
      if (base.hasLegacyList) {
        assert.ok(base.subRowCount > 0, `${vp.label}: expected rendered .is-child sub-rows > 0, got ${base.subRowCount}`)
      }
      assert.ok(base.hasHerdr && base.hasWaiting && base.hasTmux, `${vp.label}: missing mixed herdr/waiting/tmux rows: ${JSON.stringify(base)}`)
      assert.equal(base.rowDataMux, 0, `${vp.label}: sidebar row [data-mux] must be 0`)
      assert.equal(base.rowMuxBadge, 0, `${vp.label}: sidebar row .mux-badge must be 0`)
      assert.equal(base.subDataMux, 0, `${vp.label}: child row [data-mux] must be 0`)
      assert.equal(base.subMuxBadge, 0, `${vp.label}: child row .mux-badge must be 0`)

      // B. Filter by "tmux" -> only tmux agent remains, still 0 [data-mux] in rows
      await ensureSearchOpen()
      await setInputValue('.wb-tree-search, .list-search input', 'tmux')
      await waitFor(
        () =>
          cdp.evalJson(`(() => {
            const rows = [...document.querySelectorAll('.wb-tree-session, button.convo-list-row[data-row]')].filter((el) => el.getBoundingClientRect().width > 0);
            return rows.length === 1 && (rows[0].innerText || '').includes('Inspect queue backlog worker');
          })()`),
        `${vp.label}: tmux filter result`,
      )
      const filtered = await cdp.evalJson(`({
        rowDataMux: document.querySelectorAll('.wb-tree-session [data-mux], .convo-list-row [data-mux]').length,
        rowMuxBadge: document.querySelectorAll('.wb-tree-session .mux-badge, .convo-list-row .mux-badge').length,
      })`)
      assert.equal(filtered.rowDataMux, 0, `${vp.label}: filtered tmux row [data-mux] must be 0`)
      assert.equal(filtered.rowMuxBadge, 0, `${vp.label}: filtered tmux row .mux-badge must be 0`)
      await setInputValue('.wb-tree-search, .list-search input', '')

      // C. Hover card check (when legacy AgentList is rendered)
      const hasLegacyList = await cdp.evalJson(`document.querySelectorAll('button.convo-list-row[data-row]').length > 0`)
      if (hasLegacyList && !vp.touch) {
        const rect = await cdp.evalJson(`(() => {
          const row = [...document.querySelectorAll('button.convo-list-row[data-row]')].find((el) => (el.innerText || '').includes('Inspect queue backlog worker'));
          const r = row.getBoundingClientRect();
          return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
        })()`)
        await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: rect.x, y: rect.y })
        await waitFor(
          () => cdp.evalJson(`!!document.querySelector('.convo-row-tip .convo-list-mux[data-mux="tmux"]')`),
          `${vp.label}: desktop hover card shows tmux MuxBadge`,
        )
        await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 2, y: 2 })
      } else if (hasLegacyList && vp.width >= 1024) {
        const rect = await cdp.evalJson(`(() => {
          const row = [...document.querySelectorAll('button.convo-list-row[data-row]')].find((el) => (el.innerText || '').includes('Inspect queue backlog worker'));
          const r = row.getBoundingClientRect();
          return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
        })()`)
        await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: rect.x, y: rect.y })
        await new Promise((r) => setTimeout(r, 450))
        const tipCount = await cdp.evalJson(`document.querySelectorAll('.convo-row-tip').length`)
        assert.equal(tipCount, 0, `${vp.label}: touch tablet must NOT render hover card`)
      }

      // D. Status bar check on width >= 760: shows active agent's session type (herdr vs tmux)
      if (vp.width >= 760) {
        // Click tmux row -> status bar shows tmux
        await cdp.evalJson(`(() => {
          const row = [...document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]')].find((el) => (el.innerText || '').includes('Inspect queue backlog worker'));
          row.click();
        })()`)
        await waitFor(
          () => cdp.evalJson(`!!document.querySelector('.wb-status-session-kind[data-mux="tmux"]')`),
          `${vp.label}: status bar shows tmux badge for active tmux agent`,
        )
        // Re-open list if tablet picker closed after picking, then click herdr row -> status bar shows herdr
        await waitFor(
          () =>
            cdp.evalJson(`(() => {
              const row = [...document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]')].find((el) => el.getBoundingClientRect().width > 0 && (el.innerText || '').includes('Review request routing policy'));
              if (row) { row.click(); return true; }
              const pick = document.querySelector('.convo-side-btn, .convo-bar-pick');
              if (pick) pick.click();
              return false;
            })()`),
          `${vp.label}: pick herdr agent`,
        )
        await waitFor(
          () => cdp.evalJson(`!!document.querySelector('.wb-status-session-kind[data-mux="herdr"]')`),
          `${vp.label}: status bar shows herdr badge for active herdr agent`,
        )
      }

      // E. Session grouping check (when legacy AgentList is rendered)
      if (hasLegacyList) {
        await openListOnViewport({ ...vp, group: 'session' })
        await waitFor(
          () =>
            cdp.evalJson(`document.querySelectorAll('.convo-list-gmux[data-mux="herdr"]').length >= 1 && document.querySelectorAll('.convo-list-gmux[data-mux="tmux"]').length >= 1`),
          `${vp.label}: session group headers render herdr and tmux MuxBadge`,
        )
        const grouped = await cdp.evalJson(`({
          herdrHeaders: document.querySelectorAll('.convo-list-gmux[data-mux="herdr"]').length,
          tmuxHeaders: document.querySelectorAll('.convo-list-gmux[data-mux="tmux"]').length,
          rowDataMux: document.querySelectorAll('.convo-list-row [data-mux]').length,
          rowMuxBadge: document.querySelectorAll('.convo-list-row .mux-badge').length,
        })`)
        assert.ok(grouped.herdrHeaders >= 1, `${vp.label}: session group header must keep herdr MuxBadge`)
        assert.ok(grouped.tmuxHeaders >= 1, `${vp.label}: session group header must keep tmux MuxBadge`)
        assert.equal(grouped.rowDataMux, 0, `${vp.label}: grouped view .convo-list-row [data-mux] must be 0`)
        assert.equal(grouped.rowMuxBadge, 0, `${vp.label}: grouped view .convo-list-row .mux-badge must be 0`)
      }

      console.log(`PASS: viewport ${vp.label} (${vp.width}x${vp.height}, touch=${vp.touch})`)
    }

    const viewports = [
      { width: 390, height: 844, touch: true, label: 'phone-390x844' },
      { width: 820, height: 1180, touch: true, label: 'ipad-portrait-820x1180' },
      { width: 1180, height: 820, touch: true, label: 'ipad-landscape-1180x820' },
      { width: 1366, height: 1024, touch: true, label: 'ipad-pro-landscape-1366x1024' },
      { width: 1440, height: 900, touch: false, label: 'desktop-1440x900' },
    ]
    for (const vp of viewports) {
      await verifyViewport(vp)
    }

    // --- 2. BroadcastDialog real render & tmux filter check (desktop 1440x900) ---
    await openListOnViewport({ width: 1440, height: 900, touch: false, label: 'desktop-dialogs', group: 'status' })
    await cdp.evalJson(`(() => { const btn = document.querySelector('.list-broadcast-btn'); if (btn) btn.click(); else window.dispatchEvent(new Event('corral:broadcast-agents')); })()`)
    await waitFor(
      () => cdp.evalJson(`document.querySelectorAll('.broadcast-row').length >= 7 && !!document.querySelector('.broadcast-search')`),
      'BroadcastDialog rows (> 6) and search box',
    )
    const bcCheck = await cdp.evalJson(`({
      rows: document.querySelectorAll('.broadcast-row').length,
      hasSearch: !!document.querySelector('.broadcast-search'),
      rowMux: document.querySelectorAll('.broadcast-row [data-mux]').length,
      rowBadge: document.querySelectorAll('.broadcast-row .mux-badge').length,
    })`)
    assert.ok(bcCheck.rows >= 7, `expected >= 7 BroadcastDialog rows, got ${bcCheck.rows}`)
    assert.equal(bcCheck.hasSearch, true, 'BroadcastDialog must render .broadcast-search when targets > 6')
    assert.equal(bcCheck.rowMux, 0, 'BroadcastDialog rows must have 0 [data-mux]')
    assert.equal(bcCheck.rowBadge, 0, 'BroadcastDialog rows must have 0 .mux-badge')
    await setInputValue('.broadcast-search', 'tmux')
    await waitFor(
      () =>
        cdp.evalJson(`(() => {
          const rows = [...document.querySelectorAll('.broadcast-row')];
          return rows.length === 1 && (rows[0].innerText || '').includes('Inspect queue backlog worker');
        })()`),
      'BroadcastDialog tmux filter narrows to only tmux target',
    )
    const bcFiltered = await cdp.evalJson(`({
      rows: document.querySelectorAll('.broadcast-row').length,
      rowMux: document.querySelectorAll('.broadcast-row [data-mux]').length,
      rowBadge: document.querySelectorAll('.broadcast-row .mux-badge').length,
    })`)
    assert.equal(bcFiltered.rows, 1, 'BroadcastDialog tmux filter must leave only tmux target')
    assert.equal(bcFiltered.rowMux, 0, 'BroadcastDialog filtered rows must have 0 [data-mux]')
    assert.equal(bcFiltered.rowBadge, 0, 'BroadcastDialog filtered rows must have 0 .mux-badge')
    // Close BroadcastDialog via Escape
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(() => cdp.evalJson(`!document.querySelector('.broadcast-row')`), 'BroadcastDialog closed')
    console.log('PASS: BroadcastDialog rows (> 6) & tmux filter have 0 mux badges')

    // --- 3. Quick Switcher (palette.tsx) search by tmux and herdr ---
    await cdp.evalJson(`window.dispatchEvent(new Event('corral:open-palette'))`)
    await waitFor(() => cdp.evalJson(`!!document.querySelector('.dialog.palette input[role="combobox"]')`), 'palette input')
    await setInputValue('.dialog.palette input[role="combobox"]', 'tmux')
    await waitFor(
      () =>
        cdp.evalJson(`(() => {
          const items = [...document.querySelectorAll('.dialog.palette [role="option"]')].map((el) => (el.innerText || '').trim());
          return items.some((t) => t.includes('Inspect queue backlog worker')) && !items.some((t) => t.includes('Review request routing policy'));
        })()`),
      'palette tmux search matches only tmux agent',
    )
    assert.equal(await cdp.evalJson(`document.querySelectorAll('.dialog.palette [role="option"] [data-mux]').length`), 0, 'palette items must have 0 [data-mux]')

    await setInputValue('.dialog.palette input[role="combobox"]', 'herdr')
    await waitFor(
      () =>
        cdp.evalJson(`(() => {
          const items = [...document.querySelectorAll('.dialog.palette [role="option"]')].map((el) => (el.innerText || '').trim());
          return items.some((t) => t.includes('api-gateway')) && !items.some((t) => t.includes('Inspect queue backlog worker'));
        })()`),
      'palette herdr search matches only herdr agents',
    )
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(() => cdp.evalJson(`!document.querySelector('.dialog.palette input[role="combobox"]')`), 'palette closed')
    console.log('PASS: Quick Switcher searches by tmux and herdr with 0 badges')

    // --- 4. New Agent History "Import into" target menu deduplication ---
    await cdp.evalJson(`document.querySelector('.wb-tree-new-btn, .list-new-btn').click()`)
    await waitFor(() => cdp.evalJson(`!!document.querySelector('#new-agent-history-btn, .new-agent [role="tab"]')`), 'NewAgent dialog tabs or history trigger')
    await cdp.evalJson(`(() => {
      const histBtn = document.querySelector('#new-agent-history-btn');
      if (histBtn) { histBtn.click(); return; }
      const tabs = [...document.querySelectorAll('.new-agent [role="tab"]')];
      const histTab = tabs.find((el) => /History|历史/.test(el.textContent || ''));
      if (!histTab) throw new Error('missing History tab');
      histTab.click();
    })()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.hist-row').length >= 1 && !!document.querySelector('.hist-target-btn')`), 'hist-target-btn and history rows rendered')
    await cdp.evalJson(`document.querySelector('.hist-target-btn').click()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`), 'Import into menu open')
    const menuItems = await cdp.evalJson(`(() => {
      return [...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((el) => {
        const label = (el.querySelector('.menu-item-label')?.textContent || '').trim();
        const ariaLabel = (el.getAttribute('aria-label') || '').trim();
        const badges = [...el.querySelectorAll('[data-mux]')].map((b) => b.getAttribute('data-mux'));
        const inTrail = el.querySelectorAll('.menu-trail [data-mux]').length;
        return { label, ariaLabel, badges, inTrail };
      });
    })()`)
    assert.ok(menuItems.length >= 2, `expected >= 2 target sessions, got ${menuItems.length}`)
    for (const it of menuItems) {
      assert.equal(it.badges.length, 1, `Import-into menu item must have exactly 1 MuxBadge: ${JSON.stringify(it)}`)
      assert.equal(it.inTrail, 1, `Import-into MuxBadge must be in trailing slot: ${JSON.stringify(it)}`)
      assert.ok(!/\b(?:herdr|tmux)\b/i.test(it.label), `Import-into label must not repeat herdr/tmux: ${JSON.stringify(it)}`)
      assert.ok(it.ariaLabel.toLowerCase().includes(it.badges[0]), `Import-into aria-label must include mux kind: ${JSON.stringify(it)}`)
    }
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await new Promise((r) => setTimeout(r, 80))
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(() => cdp.evalJson(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`), 'NewAgent dialog closed')
    console.log('PASS: History "Import into" menu deduplicated (single trailing MuxBadge, no text repetition)')

    // --- 5. UpdateNotice stale-page re-prompt, draft/dialog guard, and >= 30min auto-reload ---
    // Install controllable clock & visibilityState on a clean navigation to /agents.
    await cdp.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `(() => {
        let fakeNow = Date.now();
        let fakeVis = 'visible';
        Object.defineProperty(document, 'visibilityState', {
          configurable: true,
          get: () => fakeVis,
        });
        window.__testUpdateCtl = {
          setVis(v) {
            fakeVis = v;
            document.dispatchEvent(new Event('visibilitychange'));
          },
          advance(ms) {
            fakeNow += ms;
          },
        };
        window.__corralUpdateNotice = {
          now: () => fakeNow,
        };
      })()`,
    })
    consoleLogs.length = 0
    gatewayVersion = '0.3.1'
    await cdp.send('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(
      () => cdp.evalJson(`document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]').length >= 4`),
      'clean /agents load for UpdateNotice E2E',
    )

    // 5a. Trigger version change 0.3.1 -> 0.3.2 -> sticky toast shows & logs prompt with both versions.
    gatewayVersion = '0.3.2'
    await cdp.evalJson(`window.dispatchEvent(new CustomEvent('corral.gatewayVersion', { detail: '0.3.2' }))`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.toasts .toast.is-sticky').length === 1`), 'initial update toast')
    assert.ok(
      consoleLogs.some((l) => l.includes('[corral-update] prompt') && l.includes('from=0.3.1') && l.includes('to=0.3.2')),
      `expected prompt log with both versions, got: ${JSON.stringify(consoleLogs)}`,
    )

    // 5b. Dismiss toast -> stay visible -> no re-prompt; hide 2 min & return -> re-prompts!
    await cdp.evalJson(`document.querySelector('.toasts .toast.is-sticky .toast-close').click()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.toasts .toast.is-sticky').length === 0`), 'update toast dismissed')
    await cdp.evalJson(`(() => {
      window.__testUpdateCtl.setVis('hidden');
      window.__testUpdateCtl.advance(2 * 60 * 1000);
      window.__testUpdateCtl.setVis('visible');
    })()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.toasts .toast.is-sticky').length === 1`), 'update toast re-prompted after visibilitychange')
    assert.ok(
      consoleLogs.some((l) => l.includes('[corral-update] reprompt') && l.includes('from=0.3.1') && l.includes('to=0.3.2')),
      `expected reprompt log with both versions, got: ${JSON.stringify(consoleLogs)}`,
    )

    // 5c. With unsent composer draft: >= 30 min background does NOT reload, logs defer-draft & keeps prompt.
    await cdp.evalJson(`document.querySelector('.toasts .toast.is-sticky .toast-close').click()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.toasts .toast.is-sticky').length === 0`), 'toast dismissed before draft check')
    await waitFor(() => cdp.evalJson(`!!document.querySelector('.composer textarea')`), 'composer textarea present')
    await setInputValue('.composer textarea', 'unsent message draft')
    const docBeforeDraft = docLoadCount
    await cdp.evalJson(`(() => {
      window.__testUpdateCtl.setVis('hidden');
      window.__testUpdateCtl.advance(35 * 60 * 1000);
      window.__testUpdateCtl.setVis('visible');
    })()`)
    await waitFor(() => cdp.evalJson(`document.querySelectorAll('.toasts .toast.is-sticky').length === 1`), 'draft defers reload and prompts')
    await new Promise((r) => setTimeout(r, 200))
    assert.equal(docLoadCount, docBeforeDraft, 'must NOT reload when unsent draft is present')
    assert.ok(
      consoleLogs.some((l) => l.includes('[corral-update] defer-draft') && l.includes('from=0.3.1') && l.includes('to=0.3.2')),
      `expected defer-draft log, got: ${JSON.stringify(consoleLogs)}`,
    )

    // 5d. Clear draft, open a dialog (palette): >= 30 min background does NOT reload, logs defer-dialog.
    await setInputValue('.composer textarea', '')
    await cdp.evalJson(`document.querySelector('.toasts .toast.is-sticky .toast-close').click()`)
    await cdp.evalJson(`window.dispatchEvent(new Event('corral:open-palette'))`)
    await waitFor(() => cdp.evalJson(`!!document.querySelector('.dialog.palette input[role="combobox"]')`), 'palette open for dialog guard')
    const docBeforeDialog = docLoadCount
    await cdp.evalJson(`(() => {
      window.__testUpdateCtl.setVis('hidden');
      window.__testUpdateCtl.advance(35 * 60 * 1000);
      window.__testUpdateCtl.setVis('visible');
    })()`)
    await waitFor(
      () => consoleLogs.some((l) => l.includes('[corral-update] defer-dialog') && l.includes('from=0.3.1') && l.includes('to=0.3.2')),
      'defer-dialog log',
    )
    await new Promise((r) => setTimeout(r, 200))
    assert.equal(docLoadCount, docBeforeDialog, 'must NOT reload when a dialog is open')
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(() => cdp.evalJson(`!document.querySelector('.dialog.palette input[role="combobox"]')`), 'palette closed before auto-reload')

    // 5e. No draft, no dialog, >= 30 min background -> auto-reloads and logs both pre- and post-reload versions!
    const docBeforeAuto = docLoadCount
    const bootBeforeAuto = bootstrapCount
    await cdp.evalJson(`(() => {
      window.__testUpdateCtl.setVis('hidden');
      window.__testUpdateCtl.advance(35 * 60 * 1000);
      window.__testUpdateCtl.setVis('visible');
    })()`)
    await waitFor(() => docLoadCount > docBeforeAuto && bootstrapCount > bootBeforeAuto, 'page auto-reloaded after >=30m hidden')
    await waitFor(
      () =>
        consoleLogs.some((l) => l.includes('[corral-update] auto-reloaded ') && l.includes('from=0.3.1') && l.includes('to=0.3.2')),
      'post-reload console log with before and after versions',
    )
    const preReloadIdx = consoleLogs.findIndex(
      (l) => l.includes('[corral-update] auto-reload ') && l.includes('from=0.3.1') && l.includes('to=0.3.2'),
    )
    const postReloadIdx = consoleLogs.findIndex(
      (l) => l.includes('[corral-update] auto-reloaded ') && l.includes('from=0.3.1') && l.includes('to=0.3.2'),
    )
    assert.ok(preReloadIdx >= 0, `expected pre-reload "[corral-update] auto-reload " log, got: ${JSON.stringify(consoleLogs)}`)
    assert.ok(postReloadIdx >= 0, `expected post-reload "[corral-update] auto-reloaded " log, got: ${JSON.stringify(consoleLogs)}`)
    assert.ok(preReloadIdx < postReloadIdx, `expected auto-reload (${preReloadIdx}) before auto-reloaded (${postReloadIdx})`)
    console.log('PASS: UpdateNotice re-prompt, draft/dialog guard, auto-reload, and version logging verified')

    console.log('test-mux-labels-e2e: ALL PASS')
  } finally {
    cdp?.close()
    try {
      chrome.kill('SIGTERM')
    } catch {
      /* ignore */
    }
    server.close()
    try {
      rmSync(profileDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 150 })
    } catch {
      /* ignore */
    }
  }
}

run().catch((err) => {
  console.error(err)
  process.exit(1)
})
