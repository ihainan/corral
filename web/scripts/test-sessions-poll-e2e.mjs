// Real headless Chromium E2E test for:
// 1. Three-step polling: 10s with 1 covered host + 2 idle uncovered hosts, and 60s when all visible hosts are covered.
// 2. Unified single poller across AgentsChat & TerminalTabs (zero extra polls in 60s mode; 2-3 polls in 30s for 10s mode).
// 3. Real UI session open & close via clicks on /hosts -> OpenPicker -> TerminalTabs.
// 4. Second real browser window opens a session on an uncovered host -> appears in Window 1 (/agents)
//    within 3 seconds via gateway session_state push (even while Window 1 is slowed down).
// 5. Network/WS disconnect switches back to fast polling (~3s), and reconnect triggers catch-up read.
// 6. Responsive list geometry checks at 390 (phone), 820 (tablet), and 1440 (desktop).
// Optional CLI flags:
//   --measure-30s        Observe 30s real wall-clock windows on /agents desktop for both 10s and 60s cases (default 7s).
//   --shots-dir=<dir>    Save PNG screenshots for visual inspection (390/820/1440, light/dark).

import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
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
const measure30s = cliArgs.includes('--measure-30s')
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''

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
          // ignore malformed frames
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
        // ignore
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
      // ignore
    }
  }
}

async function waitFor(fn, label, timeoutMs = 10000, stepMs = 50) {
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
  if (!chromeBin) {
    throw new Error('Chromium binary not found; browser E2E test must not be skipped')
  }
  const distDir = await appDist()
  if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

  const nowSec = Math.floor(Date.now() / 1000)
  const hosts = [
    { id: 1, name: 'alpha-box', address: '10.0.0.11', port: 22, username: 'operator', auth: 'key', corrald_state: 'running' },
    { id: 2, name: 'idle-east', address: '10.0.0.12', port: 22, username: 'operator', auth: 'key', corrald_state: 'off' },
    { id: 3, name: 'idle-west', address: '10.0.0.13', port: 22, username: 'operator', auth: 'key', corrald_state: 'off' },
  ]
  let coveredHostIds = [1]

  const makeHerdrSession = (id, hostId, muxSession, agentTitle, status = 'working') => {
    const h = hosts.find((x) => x.id === hostId) || hosts[0]
    return {
      id,
      host_id: hostId,
      host_name: h.name,
      state: 'running',
      persistence: 'herdr',
      mux_session: muxSession,
      display_name: muxSession,
      created_at: nowSec - 600,
      viewers: 1,
      cols: 120,
      rows: 36,
      title: '',
      recording: false,
      meta: {
        t: 'herdr',
        session: muxSession,
        version: '0.9.5',
        waiting: status === 'blocked' ? 1 : 0,
        workspaces: [
          {
            id: `ws-${id}`,
            label: muxSession,
            number: 1,
            status,
            focused: true,
            agents: [
              {
                pane_id: `ws-${id}:p1`,
                agent: 'claude',
                status,
                title: agentTitle,
                cwd: `/srv/projects/${muxSession}`,
                since: Date.now() - 120_000,
              },
            ],
          },
        ],
      },
    }
  }

  let sessions = [
    makeHerdrSession('aaaa0000000000000000000000000001', 1, 'api-gateway', 'Review request routing and timeout policy', 'working'),
    makeHerdrSession('aaaa0000000000000000000000000002', 1, 'billing-svc', 'Update invoice export pagination layout', 'idle'),
    makeHerdrSession('aaaa0000000000000000000000000003', 1, 'search-index', 'Benchmark incremental document indexing', 'working'),
    makeHerdrSession('aaaa0000000000000000000000000004', 1, 'docs-portal', 'Verify bilingual changelog synchronization', 'done'),
    makeHerdrSession('aaaa0000000000000000000000000005', 1, 'deploy-tools', 'Check container health probe thresholds', 'blocked'),
  ]

  let lang = 'zh-CN'
  let theme = 'light'
  let wsAllowed = true
  let nextNewSeq = 1
  let nextNewTitle = 'Manual Session Agent'
  let lastPostAt = 0
  let lastCreatedId = ''
  const sessionGetTimes = []
  const postCalls = []
  const deleteCalls = []
  const eventsClients = new Set()
  let coverSentCount = 0

  const broadcastEvents = (msg) => {
    for (const c of eventsClients) c.sendText(msg)
  }

  const instance = 'e2e-inst-1'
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
      })
      res.end(JSON.stringify(body))
    }

    if (p === '/api/bootstrap') {
      return json(200, {
        setup: false,
        instance,
        version: '0.3.1',
        user: { id: 1, username: 'operator', role: 'admin', is_admin: true, must_change_password: false },
        features: { agents: true, exited_agents: false },
        prefs: { lang, theme, onboardingDismissed: true },
      })
    }
    if (p === '/api/me') {
      return json(200, { id: 1, username: 'operator', role: 'admin', is_admin: true })
    }
    if (p === '/api/me/prefs' && req.method === 'GET') {
      return json(200, { lang, theme, onboardingDismissed: true })
    }
    if (p === '/api/me/prefs' && (req.method === 'PUT' || req.method === 'PATCH')) {
      const body = JSON.parse((await readBody(req)) || '{}')
      if (body.lang) lang = body.lang
      if (body.theme) theme = body.theme
      return json(200, { lang, theme, onboardingDismissed: true })
    }
    if (p === '/api/hosts' && req.method === 'GET') {
      return json(200, hosts)
    }
    if (/^\/api\/hosts\/\d+$/.test(p) && req.method === 'GET') {
      const id = Number(p.split('/').pop())
      const h = hosts.find((x) => x.id === id)
      return h ? json(200, h) : json(404, { error: 'not_found' })
    }
    if (/^\/api\/hosts\/\d+\/open$/.test(p) && req.method === 'GET') {
      return json(200, {
        herdr: true,
        herdr_sessions: [],
        tmux: true,
        tmux_sessions: [],
        running: sessions.filter((s) => s.host_id === Number(p.split('/')[3])),
      })
    }
    if (p === '/api/sessions' && req.method === 'GET') {
      sessionGetTimes.push(Date.now())
      return json(200, sessions)
    }
    if (p === '/api/sessions' && req.method === 'POST') {
      const body = JSON.parse((await readBody(req)) || '{}')
      const hid = Number(body.host_id || 2)
      if (!body.open) {
        return json(200, {
          pending: `pend-${nextNewSeq}`,
          running: sessions.filter((s) => s.host_id === hid),
          choose: {
            tmux: true,
            herdr: true,
            unknown: false,
            tmux_socket: '',
            tmux_sessions: [],
            herdr_sessions: [],
          },
        })
      }
      postCalls.push(body)
      const id = `bbbb000000000000000000000000000${nextNewSeq++}`
      const muxName = body.open?.name || `work-${nextNewSeq - 1}`
      const created = makeHerdrSession(id, hid, muxName, nextNewTitle, 'working')
      sessions = [...sessions, created]
      lastPostAt = Date.now()
      lastCreatedId = id
      // Gateway broadcasts session_state on open even when host has no corrald push!
      broadcastEvents({ t: 'session_state', session: created.id, host: created.host_id, state: 'running' })
      return json(200, created)
    }
    if (/^\/api\/sessions\/[0-9a-f]+$/.test(p) && req.method === 'GET') {
      const id = p.split('/').pop()
      const hit = sessions.find((s) => s.id === id)
      return hit ? json(200, hit) : json(404, { error: 'not_found' })
    }
    if (/^\/api\/sessions\/[0-9a-f]+$/.test(p) && req.method === 'DELETE') {
      const id = p.split('/').pop()
      deleteCalls.push(id)
      const hit = sessions.find((s) => s.id === id)
      sessions = sessions.filter((s) => s.id !== id)
      if (hit) {
        broadcastEvents({ t: 'session_state', session: hit.id, host: hit.host_id, state: 'closed' })
      }
      return json(200, { ok: true })
    }
    if (p === '/api/shared') return json(200, [])
    if (p === '/api/alerts') return json(200, [])
    if (p === '/api/corrald/status') return json(200, { hosts: [] })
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
          pane: ag?.pane_id || 'ws-1:p1',
          title: ag?.title || 'Task',
        },
        entries: [
          { id: 'u-1', seq: 1, role: 'user', ts: new Date(Date.now() - 60_000).toISOString(), parts: [{ kind: 'text', text: 'Inspect service status' }] },
          { id: 'a-2', seq: 2, role: 'assistant', ts: new Date(Date.now() - 30_000).toISOString(), parts: [{ kind: 'text', text: ag?.title || 'Ready' }] },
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
    res.writeHead(200, { 'Content-Type': MIME[extname(fp)] || 'application/octet-stream' })
    res.end(readFileSync(fp))
  })

  server.on('upgrade', (req, socket) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    if (u.pathname === '/api/events/ws') {
      if (!wsAllowed) {
        socket.write('HTTP/1.1 503 Service Unavailable\r\nConnection: close\r\n\r\n')
        socket.destroy()
        return
      }
      const client = acceptWs(req, socket, (msg, sendText) => {
        if (msg.t === 'watch') {
          coverSentCount++
          sendText({ t: 'cover', hosts: coveredHostIds })
        }
      })
      eventsClients.add(client)
      socket.on('close', () => eventsClients.delete(client))
      return
    }
    if (/^\/api\/sessions\/[0-9a-f]+\/ws$/.test(u.pathname)) {
      const client = acceptWs(req, socket)
      client.sendText({ t: 'hello', epoch: 'e2e-epoch-1', cols: 120, rows: 36 })
      return
    }
    socket.destroy()
  })

  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const profileDir = mkdtempSync(join(webDir, 'node_modules', '.cache', 'poll-e2e-'))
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

  let cdp1 = null
  let cdp2 = null
  try {
    const page1 = await waitPageTarget(cdpPort)
    cdp1 = new CDPClient(page1.webSocketDebuggerUrl)
    await cdp1.connect()
    await cdp1.send('Page.enable')
    await cdp1.send('Runtime.enable')
    await cdp1.send('Emulation.setDeviceMetricsOverride', {
      width: 1440,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    })
    await waitViewportReady((e) => cdp1.evalJson(e), 1440, 900)

    // --- Scenario 1a (10s step): Open /agents on desktop with 1 covered host (5 sessions) + 2 uncovered idle hosts ---
    await cdp1.send('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(
      () =>
        cdp1.evalJson(`(() => {
          const txt = document.body?.innerText || '';
          return txt.includes('Review request routing') && txt.includes('Check container health probe');
        })()`),
      'initial 5 agents on /agents',
    )
    await waitFor(() => coverSentCount > 0 && eventsClients.size > 0, 'events WS cover handshake')

    // Let initial load settle briefly, then measure GET /api/sessions over observeMs.
    await new Promise((r) => setTimeout(r, 400))
    const initialTotalReqs = sessionGetTimes.length
    assert.ok(
      initialTotalReqs >= 1 && initialTotalReqs <= 3,
      `expected 1-3 initial GET /api/sessions on /agents boot, got ${initialTotalReqs}`,
    )

    const observeMs = measure30s ? 30_000 : 7_000
    const countBefore10s = sessionGetTimes.length
    await new Promise((r) => setTimeout(r, observeMs))
    const extra10s = sessionGetTimes.length - countBefore10s
    if (measure30s) {
      assert.ok(
        extra10s >= 2 && extra10s <= 4,
        `10s step (1 covered + 2 idle uncovered) over 30s should send 2-4 extra GET /api/sessions, got ${extra10s}`,
      )
    } else {
      assert.equal(
        extra10s,
        0,
        `10s step (1 covered + 2 idle uncovered) must NOT trigger fast 3s/5s polling over ${observeMs}ms (got ${extra10s} extra GET /api/sessions)`,
      )
    }
    console.log(
      `PASS: Scenario 1a (10s step — 1 covered host + 2 idle uncovered hosts): initial=${initialTotalReqs}, extra in ${observeMs / 1000}s=${extra10s} (total=${sessionGetTimes.length})`,
    )

    // --- Scenario 1b (60s step): Cover all 3 visible hosts -> 0 extra GET /api/sessions over observeMs ---
    coveredHostIds = [1, 2, 3]
    for (const c of eventsClients) c.sendText({ t: 'cover', hosts: coveredHostIds })
    await new Promise((r) => setTimeout(r, 200))
    const countBefore60s = sessionGetTimes.length
    await new Promise((r) => setTimeout(r, observeMs))
    const extra60s = sessionGetTimes.length - countBefore60s
    assert.equal(
      extra60s,
      0,
      `60s step (all 3 visible hosts covered) must send 0 extra GET /api/sessions over ${observeMs}ms, got ${extra60s}`,
    )
    console.log(
      `PASS: Scenario 1b (60s step — all 3 visible hosts covered): extra in ${observeMs / 1000}s=${extra60s} (total=${sessionGetTimes.length})`,
    )

    // Restore 1 covered host + 2 idle uncovered hosts for Scenarios 2-5.
    coveredHostIds = [1]
    for (const c of eventsClients) c.sendText({ t: 'cover', hosts: coveredHostIds })
    await new Promise((r) => setTimeout(r, 100))

    // --- Scenario 2: Responsive geometry checks at 1440, 820, 390 (+ optional screenshots) ---
    const checkViewport = async (width, height, mobile, label, shotTheme = 'light') => {
      await cdp1.evalJson(`(() => {
        document.documentElement.dataset.theme = ${JSON.stringify(shotTheme)};
      })()`)
      await cdp1.send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 1,
        mobile,
      })
      await waitViewportReady((e) => cdp1.evalJson(e), width, height, { mobile })
      await new Promise((r) => setTimeout(r, 250))

      // On phone, navigate to /agents so the full list is shown; on tablet, open the switcher drawer if sidebar is folded.
      if (mobile) {
        await cdp1.send('Page.navigate', { url: `${baseUrl}/agents` })
        await waitFor(
          () => cdp1.evalJson(`document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]').length >= 5`),
          `${label}: phone agent list rows`,
        )
      } else if (width <= 820) {
        const hasVisibleRows = await cdp1.evalJson(`Array.from(document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]')).filter((el) => el.getBoundingClientRect().width > 0).length >= 5`)
        if (!hasVisibleRows) {
          await cdp1.evalJson(`(() => {
            const btn = document.querySelector('.convo-side-btn, .convo-bar-pick');
            if (btn) btn.click();
          })()`)
          await waitFor(
            () => cdp1.evalJson(`Array.from(document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]')).filter((el) => el.getBoundingClientRect().width > 0).length >= 5`),
            `${label}: tablet switcher list rows`,
          )
        }
      }

      const geom = await cdp1.evalJson(`(() => {
        const overflow = document.documentElement.scrollWidth - window.innerWidth;
        const rows = Array.from(document.querySelectorAll('button.wb-tree-session-main, button.convo-list-row[data-row]')).filter((el) => {
          const r = el.getBoundingClientRect();
          return r.width > 0 && r.height > 0;
        });
        const sample = rows.slice(0, 5).map((el) => {
          const r = el.getBoundingClientRect();
          const textEl = el.querySelector('.wb-tree-session-text, .convo-list-text');
          const tr = textEl ? textEl.getBoundingClientRect() : r;
          return { w: Math.round(r.width), h: Math.round(r.height), tw: Math.round(tr.width), th: Math.round(tr.height), text: (el.innerText || '').trim().slice(0, 60) };
        });
        const bodyText = document.body?.innerText || '';
        const hasFirst = bodyText.includes('Review request routing');
        return { overflow, rowCount: rows.length, sample, hasFirst, innerWidth: window.innerWidth, href: location.href, bodySnippet: bodyText.slice(0, 300) };
      })()`)
      assert.ok(geom.overflow <= 1, `${label}: horizontal overflow ${geom.overflow}px`)
      assert.ok(geom.hasFirst, `${label}: expected agent list text visible (href=${geom.href}, body=${JSON.stringify(geom.bodySnippet)})`)
      assert.ok(geom.rowCount >= 5, `${label}: expected >= 5 visible agent rows, got ${geom.rowCount}`)
      for (const s of geom.sample) {
        assert.ok(s.w >= 180, `${label}: row width too narrow (${s.w}px): ${s.text}`)
        assert.ok(s.tw >= 120, `${label}: text container squeezed (${s.tw}px): ${s.text}`)
        assert.ok(s.h >= 24 && s.h <= 180, `${label}: row height abnormal (${s.h}px): ${s.text}`)
      }
      if (shotsDirArg) {
        const shot = await cdp1.send('Page.captureScreenshot', { format: 'png' })
        writeFileSync(join(shotsDirArg, `agents-${label}-${shotTheme}.png`), Buffer.from(shot.data, 'base64'))
      }
    }

    await checkViewport(1440, 900, false, 'desktop-1440', 'light')
    if (shotsDirArg) await checkViewport(1440, 900, false, 'desktop-1440', 'dark')
    await checkViewport(820, 1024, false, 'tablet-820', 'light')
    if (shotsDirArg) await checkViewport(820, 1024, false, 'tablet-820', 'dark')
    await checkViewport(390, 844, true, 'phone-390', 'light')
    if (shotsDirArg) await checkViewport(390, 844, true, 'phone-390', 'dark')
    console.log('PASS: Scenario 2 (responsive list geometry at 1440 / 820 / 390)')

    // Restore desktop 1440 light for interactive flows.
    await cdp1.evalJson(`document.documentElement.dataset.theme = 'light'`)
    await cdp1.send('Emulation.setDeviceMetricsOverride', {
      width: 1440,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    })
    await waitViewportReady((e) => cdp1.evalJson(e), 1440, 900)

    // Helper to open a herdr session on idle-east (Host 2) via real clicks on /hosts.
    const openSessionOnHost2 = async (client, label) => {
      await client.send('Page.navigate', { url: `${baseUrl}/hosts` })
      await waitFor(
        () =>
          client.evalJson(`(() => {
            const btns = Array.from(document.querySelectorAll('button'));
            return btns.some((b) => /新建会话|New session/.test(b.textContent || ''));
          })()`),
        `${label}: + New session button on /hosts`,
      )
      await client.evalJson(`(() => {
        const btn = Array.from(document.querySelectorAll('button')).find((b) => /新建会话|New session/.test(b.textContent || ''));
        btn.click();
      })()`)
      // Pick idle-east in the host menu.
      await waitFor(
        () =>
          client.evalJson(`(() => {
            const items = Array.from(document.querySelectorAll('[role="menuitem"], .menu-item, button'));
            return items.some((b) => (b.textContent || '').includes('idle-east') && b.closest('[role="menu"], .menu, .popover, .sheet'));
          })()`),
        `${label}: idle-east menu item`,
      )
      await client.evalJson(`(() => {
        const item = Array.from(document.querySelectorAll('[role="menuitem"], .menu-item, button')).find(
          (b) => (b.textContent || '').includes('idle-east') && b.closest('[role="menu"], .menu, .popover, .sheet'),
        );
        item.click();
      })()`)
      // Wait for OpenPicker dialog and click the herdr option.
      await waitFor(
        () =>
          client.evalJson(`(() => {
            const dlg = document.querySelector('[role="dialog"], .modal');
            if (!dlg) return false;
            return Array.from(dlg.querySelectorAll('button')).some((b) => /herdr/i.test(b.textContent || ''));
          })()`),
        `${label}: herdr option in OpenPicker`,
      )
      await client.evalJson(`(() => {
        const dlg = document.querySelector('[role="dialog"], .modal');
        const btn = Array.from(dlg.querySelectorAll('button')).find((b) => /herdr/i.test(b.textContent || ''));
        btn.click();
      })()`)
    }

    // --- Scenario 3: Open session + Close session via real UI clicks in Window 1 ---
    const postsBefore = postCalls.length
    nextNewTitle = 'Window 1 Opened Session'
    await openSessionOnHost2(cdp1, 'Window 1 open')
    await waitFor(() => postCalls.length === postsBefore + 1, 'POST /api/sessions from Window 1')
    const openedId = lastCreatedId
    await waitFor(
      () =>
        cdp1.evalJson(`(() => {
          return location.pathname === '/t/${openedId}' && !!document.querySelector('[data-tab="${openedId}"] .term-tab-x');
        })()`),
      'Window 1 navigated to new terminal tab',
    )

    // Now close the newly opened session via its tab close button + confirm dialog.
    const deletesBefore = deleteCalls.length
    await cdp1.evalJson(`document.querySelector('[data-tab="${openedId}"] .term-tab-x').click()`)
    await waitFor(
      () =>
        cdp1.evalJson(`(() => {
          const dlg = document.querySelector('[role="dialog"], .modal');
          if (!dlg) return false;
          return Array.from(dlg.querySelectorAll('button')).some((b) => /断开|关闭|Disconnect|Close/.test(b.textContent || '') && !/取消|Cancel/.test(b.textContent || ''));
        })()`),
      'close tab confirmation dialog',
    )
    await cdp1.evalJson(`(() => {
      const dlg = document.querySelector('[role="dialog"], .modal');
      const btn = Array.from(dlg.querySelectorAll('button')).find(
        (b) => /断开|关闭|Disconnect|Close/.test(b.textContent || '') && !/取消|Cancel/.test(b.textContent || ''),
      );
      btn.click();
    })()`)
    await waitFor(() => deleteCalls.length === deletesBefore + 1 && deleteCalls.includes(openedId), 'DELETE /api/sessions on close')
    await waitFor(
      () => cdp1.evalJson(`!document.querySelector('[data-tab="${openedId}"]')`),
      'closed tab removed from TerminalTabs',
    )
    console.log('PASS: Scenario 3 (real UI open session and close session in Window 1)')

    // --- Scenario 4: Second browser window opens session on uncovered Host 2 -> appears in Window 1 within 3s ---
    await cdp1.send('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(
      () => cdp1.evalJson(`(document.body?.innerText || '').includes('Review request routing')`),
      'Window 1 back on /agents',
    )
    // Wait briefly so Window 1 settles in 60s slow-poll mode (only covered Host 1 has sessions).
    await new Promise((r) => setTimeout(r, 500))

    // Open a real second browser window/tab via CDP Target.createTarget.
    // (A window of its own: a second tab in the same window puts the first in the background, where a page asks for nothing.)
    const { targetId: target2Id } = await cdp1.send('Target.createTarget', { url: `${baseUrl}/hosts`, newWindow: true })
    assert.ok(target2Id, 'expected second browser tab target')
    cdp2 = new CDPClient(`ws://127.0.0.1:${cdpPort}/devtools/page/${target2Id}`)
    await cdp2.connect()
    await cdp2.send('Page.enable')
    await cdp2.send('Runtime.enable')
    await cdp2.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false })

    nextNewTitle = 'Cross-Window Synced Agent'
    const postsBeforeW2 = postCalls.length
    await openSessionOnHost2(cdp2, 'Window 2 open')
    await waitFor(() => postCalls.length === postsBeforeW2 + 1, 'POST /api/sessions from Window 2')
    const createdAt = lastPostAt
    const crossId = lastCreatedId

    await waitFor(
      () => cdp1.evalJson(`(document.body?.innerText || '').includes('Cross-Window Synced Agent')`),
      'Window 1 shows Window 2 session',
      3000,
      40,
    )
    const elapsedMs = Date.now() - createdAt
    assert.ok(elapsedMs < 3000, `cross-window session took ${elapsedMs}ms (>= 3000ms)`)
    console.log(`PASS: Scenario 4 (second browser window open appeared in Window 1 in ${elapsedMs}ms < 3000ms)`)

    cdp2.close()
    cdp2 = null
    await cdp1.send('Target.closeTarget', { targetId: target2Id })

    // --- Scenario 5: Disconnect -> fast polling (~3s), Reconnect -> catch-up read ---
    // Remove the Host 2 session first so Window 1 returns to Host 1 only (60s slow poll when connected).
    sessions = sessions.filter((s) => s.id !== crossId)
    broadcastEvents({ t: 'session_state', session: crossId, host: 2, state: 'closed' })
    await waitFor(
      () => cdp1.evalJson(`!(document.body?.innerText || '').includes('Cross-Window Synced Agent')`),
      'Window 1 removes closed Host 2 session',
    )
    await new Promise((r) => setTimeout(r, 400))

    // Drop /api/events/ws and block reconnects -> Window 1 must switch to 3s fast polling.
    wsAllowed = false
    for (const c of [...eventsClients]) c.close()
    await new Promise((r) => setTimeout(r, 300))
    const reqsAtDisc = sessionGetTimes.length
    await new Promise((r) => setTimeout(r, 6_800))
    const reqsWhileDisc = sessionGetTimes.length - reqsAtDisc
    assert.ok(
      reqsWhileDisc >= 2,
      `expected >= 2 fast-poll GET /api/sessions during 6.8s disconnect, got ${reqsWhileDisc}`,
    )

    // Add a new session on server, then restore /api/events/ws -> reconnect catch-up read shows it!
    sessions = [
      ...sessions,
      makeHerdrSession('aaaa0000000000000000000000000006', 1, 'recovery-check', 'Recovered After Reconnect', 'working'),
    ]
    wsAllowed = true
    await waitFor(
      () => cdp1.evalJson(`(document.body?.innerText || '').includes('Recovered After Reconnect')`),
      'Window 1 catches up after WS reconnect',
      10_000,
      80,
    )
    console.log(
      `PASS: Scenario 5 (disconnect fast polls=${reqsWhileDisc} in 6.8s; reconnect catch-up rendered new agent)`,
    )
    console.log('test-sessions-poll-e2e: ALL PASS')
  } finally {
    cdp2?.close()
    cdp1?.close()
    try {
      chrome.kill('SIGTERM')
    } catch {
      // ignore
    }
    server.close()
    try {
      rmSync(profileDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 150 })
    } catch {
      // ignore
    }
  }
}

run().catch((err) => {
  console.error(err)
  process.exit(1)
})
