import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import crypto from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import { homedir } from 'node:os'
import path, { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { appDist } from './app-dist.mjs'
import { testBrowserFlags, waitPageTarget } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(here, '..', '..')

function transpileDataUrl(relPath, replacements = {}) {
  let src = readFileSync(join(repoRoot, relPath), 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(from, to)
  }
  const js = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

const screenDecorUrl = transpileDataUrl('web/src/terminal/screenDecor.ts')
const menuUrl = transpileDataUrl('web/src/terminal/menu.ts', {
  "'./screenDecor'": `'${screenDecorUrl}'`,
})

const { checkDialogReady, choices, menuPromptSame } = await import(menuUrl)

const ocPermPlain = [
  '  ┃',
  '  ┃  △ Permission required',
  '  ┃',
  '  ┃  $ touch perm-probe',
  '  ┃',
  '  ┃   Allow once   Always allow   Reject        ctrl+f fullscreen  ⇆ select  enter confirm',
  '  ┃                                                  ~/proj',
].join('\n')

const ocPermAnsi = ocPermPlain.replace('Allow once', '\x1b[7mAllow once\x1b[0m')

const ocAskScreen = [
  '  ┃  Which color should we pick?',
  '  ┃  ❯ 1. Red',
  '  ┃    2. Blue',
  '  ┃    3. Type your own answer',
  '  ┃',
  '  ┃  ↑↓ select  enter submit  esc dismiss',
  '  ┃                                   ~/proj',
].join('\n')

// 1. P1-04: OpenCode horizontal ANSI choices parse from ansi_text, while plain text returns [].
{
  const plainOpts = choices(ocPermPlain, 'opencode')
  assert.equal(plainOpts.length, 0, 'plain OpenCode horizontal screen without ANSI SGR must yield 0 choices')

  const ansiOpts = choices(ocPermAnsi, 'opencode')
  assert.equal(ansiOpts.length, 3, 'ANSI OpenCode horizontal screen must yield 3 choices')
  assert.deepEqual(
    ansiOpts.map((c) => c.label),
    ['Allow once', 'Always allow', 'Reject'],
  )
  assert.deepEqual(ansiOpts[0].keys, ['enter'])
  assert.deepEqual(ansiOpts[1].keys, ['right', 'enter'])
  assert.deepEqual(ansiOpts[2].keys, ['right', 'right', 'enter'])

  const rd = checkDialogReady('opencode', ocPermAnsi)
  assert.equal(rd.ready, true, 'checkDialogReady(opencode, ANSI perm) must be ready')
  assert.equal(rd.selected, 0)
}

// 2. P1-03, P1-05 & R3-08: Go <-> TS parity for OpenCode ┃-framed numbered question menu,
//    missing-footer rejection, trailing new-card "┃" boundary rejection, dangling empty "┃",
//    extra non-path line below footer ("┃  ───────────"), and duplicate footer ("┃  enter confirm").
{
  const rdAsk = checkDialogReady('opencode', ocAskScreen)
  assert.equal(rdAsk.ready, true, 'checkDialogReady(opencode, ┃ numbered question) must be ready')
  assert.equal(rdAsk.selected, 0)
  assert.equal(rdAsk.choices.length, 3)
  assert.deepEqual(
    rdAsk.choices.map((c) => c.label),
    ['Red', 'Blue', 'Type your own answer'],
  )
  assert.equal(rdAsk.subject, 'Which color should we pick?')

  const askOpts = choices(ocAskScreen, 'opencode')
  assert.equal(askOpts.length, 3, 'choices(opencode, ┃ numbered question) must return 3 choices')
  assert.equal(menuPromptSame(ocAskScreen, ocAskScreen, 'opencode'), true, 'menuPromptSame must match identical ┃ question screens')

  const negativeCases = [
    [
      'missing footer',
      ['  ┃  Which color should we pick?', '  ┃  ❯ 1. Red', '  ┃    2. Blue'].join('\n'),
    ],
    ['trailing new-card ┃', ocAskScreen + '\n\n  ┃\n'],
    [
      'dangling empty ┃ without path footer',
      [
        '  ┃  Which color should we pick?',
        '  ┃  ❯ 1. Red',
        '  ┃    2. Blue',
        '  ┃  ↑↓ select  enter submit  esc dismiss',
        '  ┃',
      ].join('\n'),
    ],
    [
      'extra decorative rule below footer',
      [
        '  ┃  Which color should we pick?',
        '  ┃  ❯ 1. Red',
        '  ┃    2. Blue',
        '  ┃',
        '  ┃  ↑↓ select  enter submit  esc dismiss',
        '  ┃  ───────────',
      ].join('\n'),
    ],
    [
      'duplicate footer stacked below footer',
      [
        '  ┃  Which color should we pick?',
        '  ┃  ❯ 1. Red',
        '  ┃    2. Blue',
        '  ┃',
        '  ┃  ↑↓ select  enter submit  esc dismiss',
        '  ┃  enter confirm',
      ].join('\n'),
    ],
    [
      'stacked footer -> rule -> footer',
      [
        '  ┃  Which color should we pick?',
        '  ┃  ❯ 1. Red',
        '  ┃    2. Blue',
        '  ┃  ↑↓ select  enter submit  esc dismiss',
        '  ┃  ───────────',
        '  ┃  enter confirm',
      ].join('\n'),
    ],
  ]
  for (const [label, scr] of negativeCases) {
    assert.equal(checkDialogReady('opencode', scr).ready, false, `${label} must fail readiness`)
    assert.equal(choices(scr, 'opencode').length, 0, `${label} must yield 0 choices`)
  }
}

// 3. P1-04 & R3-02: Verify ReplyDialog.tsx wires screen.ansi_text || screen.text,
//    ocLiveOnly, and ocV2BoundReady excluding bound OpenCode menus from shownLive/PanelWindow.
{
  const replySrc = readFileSync(join(repoRoot, 'web', 'src', 'terminal', 'ReplyDialog.tsx'), 'utf8')
  assert.ok(
    replySrc.includes('choices(screen.ansi_text || screen.text, target.agent)'),
    'ReplyDialog.tsx useReply must pass screen.ansi_text || screen.text into choices()',
  )
  assert.ok(
    replySrc.includes("const ocLiveOnly = target.agent === 'opencode' && !!target.live && !screen?.instance_id"),
    'ReplyDialog.tsx InlineReply must gate ocLiveOnly by !screen?.instance_id',
  )
  assert.ok(
    replySrc.includes("const ocV2BoundReady = target.agent === 'opencode' && Boolean(screen?.instance_id) && opts.length > 0"),
    'ReplyDialog.tsx InlineReply must define ocV2BoundReady so bound OpenCode menus are not swallowed into PanelWindow',
  )
}

// 4. R3-02 Real headless Chromium DOM E2E test against built appDist():
//    Mount /agents for an OpenCode v25 tmux session (target.live active!) and
//    verify InlineReply renders 3 clickable .convo-ask-opt buttons (and NEVER
//    .convo-ask-live / PanelWindow) for both horizontal ANSI permission and
//    ┃-framed numbered question, and clicking an option POSTs
//    /api/sessions/{id}/conversation/reply with instance_id.
function findChromeBin() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = path.join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p)) || null
}

function openCdpSocket(wsUrl) {
  const u = new URL(wsUrl)
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64')
    const socket = net.connect(Number(u.port), u.hostname)
    let handshakeDone = false
    let buf = Buffer.alloc(0)
    const listeners = []
    let fragChunks = []

    const writeFrame = (opcode, payload) => {
      const len = payload.length
      const mask = crypto.randomBytes(4)
      let header
      if (len < 126) {
        header = Buffer.alloc(6)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | len
        mask.copy(header, 2)
      } else if (len < 65536) {
        header = Buffer.alloc(8)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 126
        header.writeUInt16BE(len, 2)
        mask.copy(header, 4)
      } else {
        header = Buffer.alloc(14)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 127
        header.writeBigUInt64BE(BigInt(len), 2)
        mask.copy(header, 10)
      }
      const masked = Buffer.allocUnsafe(len)
      for (let i = 0; i < len; i++) masked[i] = payload[i] ^ mask[i & 3]
      socket.write(Buffer.concat([header, masked]))
    }

    socket.on('connect', () => {
      socket.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\nHost: ${u.host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: ${key}\r\nSec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    socket.on('error', (err) => {
      if (!handshakeDone) reject(err)
    })
    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!handshakeDone) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        buf = buf.subarray(end + 4)
        handshakeDone = true
        resolve({
          send: (text) => writeFrame(0x1, Buffer.from(text, 'utf8')),
          onMessage: (fn) => listeners.push(fn),
          close: () => socket.destroy(),
        })
      }
      while (buf.length >= 2) {
        const fin = (buf[0] & 0x80) !== 0
        const opcode = buf[0] & 0x0f
        const masked = (buf[1] & 0x80) !== 0
        let len = buf[1] & 0x7f
        let offset = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          offset = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          offset = 10
        }
        if (masked) offset += 4
        if (buf.length < offset + len) return
        const data = buf.subarray(offset, offset + len)
        buf = buf.subarray(offset + len)
        if (opcode === 0x9) writeFrame(0xa, data)
        else if (opcode === 0x8) socket.end()
        else if (opcode === 0x1 || opcode === 0x0) {
          fragChunks.push(data)
          if (fin) {
            const text = Buffer.concat(fragChunks).toString('utf8')
            fragChunks = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    })
  })
}

async function openCdp(wsUrl) {
  const ws = await openCdpSocket(wsUrl)
  let nextId = 1
  const pending = new Map()
  ws.onMessage((raw) => {
    const msg = JSON.parse(raw)
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) p.reject(new Error(msg.error.message || JSON.stringify(msg.error)))
      else p.resolve(msg.result)
    }
  })
  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = nextId++
      pending.set(id, { resolve, reject })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJs = async (expression) => {
    const out = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
    if (out.exceptionDetails) {
      throw new Error(out.exceptionDetails.exception?.description || out.exceptionDetails.text)
    }
    return out.result?.value
  }
  return { send, evalJs, close: () => ws.close() }
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.json': 'application/json; charset=utf-8',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
}

async function runRealDomOpenCodeInlineReplyTest() {
  const chromeBin = findChromeBin()
  if (!chromeBin) {
    throw new Error('Chromium binary not found for real DOM OpenCode InlineReply test')
  }
  const distDir = await appDist()
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)

  let mode = 'perm' // 'perm' (horizontal ANSI) | 'ask' (┃ numbered question)
  const replyPosts = []

  const server = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = decodeURIComponent(u.pathname)

    const readBody = () =>
      new Promise((resolve) => {
        const chunks = []
        req.on('data', (c) => chunks.push(c))
        req.on('end', () => {
          try {
            resolve(JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}'))
          } catch {
            resolve({})
          }
        })
      })

    if (p === '/api/bootstrap') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify({
          instance: 'inst-p5',
          setup: false,
          user: { id: 7, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true },
          oidc: { enabled: false, button: '' },
          allow_password: true,
          require_totp: false,
          version: 'v0.2.0',
        }),
      )
      return
    }
    if (p === '/api/hosts') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify([{ id: 1, name: 'dev-host', address: '10.0.0.10', port: 22, username: 'dev', auth: 'key', status: 'online' }]))
      return
    }
    if (p === '/api/sessions') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify([
          {
            id: 'sess-p5',
            host_id: 1,
            host_name: 'dev-host',
            state: 'running',
            persistence: 'tmux',
            mux_session: 'oc-dev',
            created_at: nowSec - 120,
            viewers: 1,
            cols: 120,
            rows: 40,
            title: 'OC | Phase5',
          },
        ]),
      )
      return
    }
    if (p === '/api/sessions/sess-p5/conversation') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify({
          available: true,
          bind: { pane: '%0', pid: 4100, start: 100, session: 'ses_p5dom001', agent: 'opencode' },
          agent_status: 'waiting',
          waiting_for: 'permission prompt',
          title: 'Phase5',
          gen: 1,
          rev: 1,
          older: false,
          running: [],
          entries: [
            {
              seq: 1,
              rev: 1,
              id: 'u-1',
              role: 'user',
              ts: new Date(nowMs - 10_000).toISOString(),
              parts: [{ kind: 'text', text: 'Run perm probe' }],
            },
          ],
        }),
      )
      return
    }
    if (p === '/api/sessions/sess-p5/conversation/screen') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      if (mode === 'perm') {
        res.end(
          JSON.stringify({
            text: ocPermPlain,
            ansi_text: ocPermAnsi,
            digest: 'a'.repeat(64),
            cut: false,
            instance_id: 'call_dom_oc_perm',
            instance_status: 'ok',
            focused_choice: 'Allow once',
          }),
        )
      } else {
        res.end(
          JSON.stringify({
            text: ocAskScreen,
            digest: 'b'.repeat(64),
            cut: false,
            instance_id: 'call_dom_oc_ask',
            instance_status: 'ok',
          }),
        )
      }
      return
    }
    if (p === '/api/sessions/sess-p5/conversation/reply') {
      void readBody().then((body) => {
        replyPosts.push(body)
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end(JSON.stringify({ ok: true }))
      })
      return
    }
    if (p === '/api/sessions/sess-p5/approval-receipts' || p === '/api/shared' || p === '/api/credentials') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('[]')
      return
    }
    if (p === '/api/corrald/notices') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ notices: [], scope_changes: [] }))
      return
    }
    if (p.startsWith('/api/')) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{}')
      return
    }
    const fp = path.join(distDir, p === '/' ? 'index.html' : p.replace(/^\/+/, ''))
    try {
      const data = readFileSync(fp)
      res.writeHead(200, { 'Content-Type': MIME[path.extname(fp)] || 'application/octet-stream' })
      res.end(data)
    } catch {
      const idx = readFileSync(path.join(distDir, 'index.html'))
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(idx)
    }
  })

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  const port = server.address().port
  const cacheRoot = path.resolve(here, '../node_modules/.cache')
  mkdirSync(cacheRoot, { recursive: true })
  const userDataDir = mkdtempSync(path.join(cacheRoot, 'p5-chrome-'))
  const debugPort = await new Promise((resolve, reject) => {
    const s = net.createServer()
    s.listen(0, '127.0.0.1', () => {
      const p = s.address().port
      s.close(() => resolve(p))
    })
    s.on('error', reject)
  })

  const chrome = spawn(
    chromeBin,
    [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      `--remote-debugging-port=${debugPort}`,
      `--user-data-dir=${userDataDir}`,
      '--window-size=1280,900',
      `http://127.0.0.1:${port}/agents?s=sess-p5`,
    ],
    { stdio: 'ignore' },
  )
  const chromeClosed = new Promise((resolve) => chrome.once('exit', resolve))

  let cdp = null
  try {
    const target = await waitPageTarget(debugPort, 15_000)
    cdp = await openCdp(target.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')

    // Case A: Horizontal ANSI permission menu must render 3 .convo-ask-opt buttons
    // inside .convo-ask (NEVER .convo-ask-live / PanelWindow!), and clicking Reject
    // must POST /conversation/reply with instance_id === "call_dom_oc_perm".
    const waitButtons = async (wantCount, labelMatch) => {
      const deadline = Date.now() + 10_000
      let last = null
      while (Date.now() < deadline) {
        try {
          last = await cdp.evalJs(`(() => {
            const ask = document.querySelector('.convo-ask');
            const live = document.querySelector('.convo-ask-live');
            const opts = [...document.querySelectorAll('.convo-ask .convo-ask-opt')].map((b) => (b.textContent || '').trim());
            return { hasAsk: !!ask, hasLive: !!live, count: opts.length, opts };
          })()`)
        } catch (err) {
          if (/navigated|context was destroyed|Cannot find context/i.test(String(err))) {
            await new Promise((r) => setTimeout(r, 150))
            continue
          }
          throw err
        }
        if (last.hasAsk && !last.hasLive && last.count === wantCount && last.opts.some((t) => labelMatch.test(t))) {
          return last
        }
        await new Promise((r) => setTimeout(r, 150))
      }
      throw new Error(`timed out waiting for ${wantCount} .convo-ask-opt buttons matching ${labelMatch}: ${JSON.stringify(last)}`)
    }

    const permDom = await waitButtons(3, /Reject|拒绝/i)
    assert.equal(permDom.hasLive, false, 'bound OpenCode horizontal permission must NOT render .convo-ask-live / PanelWindow')
    assert.equal(permDom.count, 3, `expected 3 .convo-ask-opt buttons, got ${JSON.stringify(permDom)}`)

    // Click the 3rd option (Reject) and assert POST /conversation/reply carries instance_id.
    await cdp.evalJs(`(() => {
      const btns = [...document.querySelectorAll('.convo-ask .convo-ask-opt')];
      btns[2].click();
    })()`)
    const postDeadlineA = Date.now() + 5000
    while (Date.now() < postDeadlineA && replyPosts.length < 1) {
      await new Promise((r) => setTimeout(r, 100))
    }
    assert.equal(replyPosts.length, 1, 'clicking Reject must send POST /conversation/reply')
    assert.equal(replyPosts[0].instance_id, 'call_dom_oc_perm', `reply POST must carry instance_id, got ${JSON.stringify(replyPosts[0])}`)
    assert.equal(replyPosts[0].choice, 'Reject', `reply POST choice mismatch: ${JSON.stringify(replyPosts[0])}`)

    // Case B: ┃-framed numbered question menu must ALSO render 3 .convo-ask-opt buttons
    // (NOT swallowed into .convo-ask-live / PanelWindow!) and clicking Blue must POST
    // /conversation/reply with instance_id === "call_dom_oc_ask".
    mode = 'ask'
    await cdp.send('Page.reload', { ignoreCache: true })
    const askDom = await waitButtons(3, /Blue/)
    assert.equal(askDom.hasLive, false, 'bound OpenCode ┃ numbered question must NOT render .convo-ask-live / PanelWindow')
    assert.equal(askDom.count, 3, `expected 3 question .convo-ask-opt buttons, got ${JSON.stringify(askDom)}`)

    await cdp.evalJs(`(() => {
      const btns = [...document.querySelectorAll('.convo-ask .convo-ask-opt')];
      btns[1].click();
    })()`)
    const postDeadlineB = Date.now() + 5000
    while (Date.now() < postDeadlineB && replyPosts.length < 2) {
      await new Promise((r) => setTimeout(r, 100))
    }
    assert.equal(replyPosts.length, 2, 'clicking Blue must send POST /conversation/reply')
    assert.equal(replyPosts[1].instance_id, 'call_dom_oc_ask', `question reply POST must carry instance_id, got ${JSON.stringify(replyPosts[1])}`)
  } finally {
    if (cdp) cdp.close()
    try {
      chrome.kill('SIGKILL')
    } catch {
      // ignore
    }
    await chromeClosed
    server.close()
    try {
      rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
    } catch {
      // ignore race with Chromium helper processes
    }
  }
}

await runRealDomOpenCodeInlineReplyTest()
console.log('test-screenmatch-phase5: PASS (unit + real DOM headless Chromium)')
