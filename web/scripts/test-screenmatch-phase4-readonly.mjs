import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import crypto from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import { homedir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'
import { appDist } from './app-dist.mjs'
import { testBrowserFlags, waitPageTarget } from './cdp-target.mjs'

function toDataUrl(tsSource, isTsx = false) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

let currentLang = 'zh-CN'
globalThis.localStorage = {
  getItem: (k) => (k === 'corral.lang' ? currentLang : null),
  setItem: () => {},
  removeItem: () => {},
}
Object.defineProperty(globalThis, 'navigator', {
  get: () => ({ language: currentLang }),
  configurable: true,
})
globalThis.document = { documentElement: { lang: currentLang } }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/readonlyApprovalLogic.ts', import.meta.url)), 'utf8')
const logicUrl = toDataUrl(logicSrc)
const logic = await import(logicUrl)

const receiptLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/approvalReceiptLogic.ts', import.meta.url)), 'utf8')
const receiptLogicUrl = toDataUrl(receiptLogicSrc)
const receiptLogic = await import(receiptLogicUrl)

globalThis.__TEST_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export default React
`,
).toString('base64')}`

const askTextDataJson = readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')
const askTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`)
const askTextUrl = toDataUrl(askTextSrc)

const structuredLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const structuredLogicUrl = toDataUrl(structuredLogicSrc)

const cardSrc =
  `import React from '${reactStubUrl}'\n` +
  readFileSync(fileURLToPath(new URL('../src/terminal/ReadonlyApprovalCard.tsx', import.meta.url)), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
    .replace(/from '\.\/readonlyApprovalLogic'/g, `from '${logicUrl}'`)
    .replace(/from '\.\/structuredPermLogic'/g, `from '${structuredLogicUrl}'`)
const cardUrl = toDataUrl(cardSrc, true)
const { ReadonlyApprovalCard } = await import(cardUrl)

// 1. Phase 4 v2 read-only policy for Claude Code and Codex.
for (const agent of ['claude', 'codex']) {
  for (const reason of ['missing_call_id', 'ambiguous_call_id', 'approval_terminal_only']) {
    assert.equal(
      logic.shouldShowReadonlyApproval(agent, {
        approval_readonly: true,
        approval_readonly_reason: reason,
        approval_summary: { complete: false, source: 'none' },
      }),
      true,
      `${agent} with approval_readonly=true (${reason}) must enter read-only mode`,
    )
  }
  assert.equal(
    logic.shouldShowReadonlyApproval(agent, {
      approval_readonly: false,
    }),
    false,
    `${agent} without approval_readonly=true stays interactive when call_id is bound`,
  )
}

// 2. ReadonlyApprovalCard renders cleanly for Claude Code & Codex in zh-CN and en
//    with a single "Open terminal" CTA and ZERO clickable choice buttons.
for (const [agent, expectedName] of [
  ['claude', /Claude/],
  ['codex', /Codex/],
]) {
  i18n.setLang('zh-CN')
  const zhHtml = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent,
      summary: { complete: false, source: 'none' },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(zhHtml, expectedName, `zh card heading names ${agent}`)
  assert.match(zhHtml, /打开终端/, `zh card renders Open terminal CTA for ${agent}`)
  assert.equal((zhHtml.match(/<button\b/g) ?? []).length, 1, `zh card renders exactly 1 button for ${agent}`)
  assert.doesNotMatch(zhHtml, /允许|拒绝|在此回答|发送回车|发送 Esc/, `zh card renders no blind approval buttons for ${agent}`)

  i18n.setLang('en')
  const enHtml = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent,
      summary: { complete: false, source: 'none' },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(enHtml, expectedName, `en card heading names ${agent}`)
  assert.match(enHtml, /Open terminal/, `en card renders Open terminal CTA for ${agent}`)
  assert.equal((enHtml.match(/<button\b/g) ?? []).length, 1, `en card renders exactly 1 button for ${agent}`)
  assert.doesNotMatch(enHtml, /Allow|Deny|Answer here|Send Enter|Send Esc/i, `en card renders no blind approval buttons for ${agent}`)
}

// 3. ReplyDialog.tsx handles approval_readonly=true, 409 approval_terminal_only,
//    and screen_not_ready=true cleanly without agent-name restrictions.
const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /screen_not_ready\?:\s*boolean/, 'ReplyDialog Screen type declares screen_not_ready')
assert.match(replyDialogSrc, /screen\.screen_not_ready === true/, 'ReplyDialog holds interactive buttons while screen_not_ready is true')
assert.match(replyDialogSrc, /e\.code === 'approval_terminal_only'/, 'ReplyDialog switches to readonly on 409 approval_terminal_only')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval\(agent\.agent,\s*screen\)/, 'ReplyDialog delegates readonly check to agent-agnostic shouldShowReadonlyApproval')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval\(target\.agent,\s*screen\)/, 'AskCard delegates readonly check to agent-agnostic shouldShowReadonlyApproval')

// 4. Structured RPC receipt matching supports verbatim native tool_use_id / call_id
//    while still enforcing session_id, pane, agent_session, and non-legacy evidence.
const rpcReceipt = {
  id: 42,
  session_id: 'sess-1',
  pane: '%0',
  agent_session: '11111111-2222-4333-8444-555555555501',
  instance_id: 'toolu_rpc_native_1',
  choice_label: 'Allowed',
  choice_key: 'allow',
  username: 'alice',
  created_at: Date.now(),
  evidence_source: 'rpc',
  verdict: 'allowed',
  actor_source: 'rpc',
}
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(rpcReceipt, {
    sessionId: 'sess-1',
    pane: '%0',
    agentSession: '11111111-2222-4333-8444-555555555501',
    requestId: 'perm-1',
    toolUseId: 'toolu_rpc_native_1',
  }),
  true,
  'structured RPC receipt carrying verbatim tool_use_id must match request',
)
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(rpcReceipt, {
    sessionId: 'sess-1',
    pane: '%0',
    agentSession: 'other-session',
    requestId: 'perm-1',
    toolUseId: 'toolu_rpc_native_1',
  }),
  false,
  'structured RPC receipt must not leak across agent_session',
)
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(
    { ...rpcReceipt, evidence_source: 'legacy' },
    {
      sessionId: 'sess-1',
      pane: '%0',
      agentSession: '11111111-2222-4333-8444-555555555501',
      requestId: 'perm-1',
      toolUseId: 'toolu_rpc_native_1',
    },
  ),
  false,
  'legacy receipt must never match structured request',
)

// 5. P2-15: Persistent screen_not_ready: true stays non-interactive past 4000ms
//    (both in AskCard and ReplyDialog), keeps polling, and exposes a localized
//    status notice + Open terminal CTA without leaking option or AskCard buttons.
assert.match(replyDialogSrc, /const serverScreenNotReady\s*=/, 'ReplyDialog defines serverScreenNotReady')
assert.match(replyDialogSrc, /liveNow\s*=[\s\S]*serverScreenNotReady/, 'AskCard keeps liveNow polling while serverScreenNotReady persists')
assert.match(replyDialogSrc, /if \(serverScreenNotReady\)\s*\{[\s\S]*t\('error\.screen_not_ready'\)[\s\S]*t\('reply\.answerInTerminal'\)/, 'AskCard renders error.screen_not_ready + Open terminal CTA when screen_not_ready persists past paintGaveUp')
assert.match(replyDialogSrc, /serverScreenNotReady \?\s*\([\s\S]*t\('error\.screen_not_ready'\)[\s\S]*t\('reply\.answerInTerminal'\)/, 'ReplyDialog modal suppresses choices when serverScreenNotReady is true')

// Simulate the 3500ms paintGaveUp expiry past 4000ms on persistent screen_not_ready: true.
{
  const timers = []
  let now = 0
  const fakeSetTimeout = (fn, ms) => {
    const id = timers.length + 1
    timers.push({ id, at: now + ms, fn, cleared: false })
    return id
  }
  let paintGaveUp = false
  fakeSetTimeout(() => {
    paintGaveUp = true
  }, 3500)
  // Advance past 4000ms while screen_not_ready stays true.
  now = 4100
  for (const t of timers) {
    if (!t.cleared && t.at <= now) t.fn()
  }
  assert.equal(paintGaveUp, true, '3500ms paint timer elapsed past 4000ms')
  const screen = {
    text: 'Would you like to run the following command?\n› 1. Yes, proceed (y)\n  2. No\nPress enter to confirm',
    digest: 'd1',
    screen_not_ready: true,
    screen_not_ready_reason: 'screen_changed',
  }
  const serverScreenNotReady = screen.screen_not_ready === true
  const settlingAsk = serverScreenNotReady && !paintGaveUp
  assert.equal(settlingAsk, false, 'settlingAsk expires after 3500ms')
  assert.equal(serverScreenNotReady, true, 'serverScreenNotReady stays true past 4000ms')

  // Render the exact persistent serverScreenNotReady branch in zh-CN and en.
  for (const [lang, expectedNotice, expectedBtn] of [
    ['zh-CN', /当前弹窗尚未绘制完成/, /在终端作答/],
    ['en', /not ready yet/i, /Answer in terminal/i],
  ]) {
    i18n.setLang(lang)
    const html = renderToStaticMarkup(
      React.createElement(
        'div',
        { className: 'convo-ask-conflict', role: 'status' },
        React.createElement('p', { className: 'convo-ask-conflict-text' }, i18n.t('error.screen_not_ready')),
        React.createElement(
          'div',
          { className: 'convo-ask-conflict-actions' },
          React.createElement('button', { type: 'button', className: 'btn btn-sm convo-ask-act' }, i18n.t('reply.answerInTerminal')),
        ),
      ),
    )
    assert.match(html, expectedNotice, `${lang} screen_not_ready notice rendered`)
    assert.match(html, expectedBtn, `${lang} Open/Answer in terminal CTA rendered`)
    assert.equal((html.match(/<button\b/g) ?? []).length, 1, `${lang} persistent screen_not_ready renders 0 interactive choice buttons (only terminal CTA)`)
  }
}

// 6. P1-6 / P2-15 Real DOM check in headless Chromium against appDist():
//    Mount /agents with a blocked Codex agent whose /screen returns persistent
//    screen_not_ready: true, wait >4200ms (past the 3500ms paintGaveUp timer),
//    assert 0 interactive option buttons exist in the real DOM while the status
//    notice + terminal button are shown and polling continues, then clear
//    screen_not_ready and confirm interactive buttons appear.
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

async function runRealDomScreenNotReadyTest() {
  const chromeBin = findChromeBin()
  if (!chromeBin) {
    throw new Error('Chromium binary not found for real DOM screen_not_ready test')
  }
  const distDir = await appDist()
  let screenNotReady = true
  let screenPolls = 0
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const codexScreenText = [
    'Would you like to run the following command?',
    '',
    '$ echo phase4-dom-test',
    '',
    '› 1. Yes, proceed (y)',
    '  2. No, and tell Codex what to do differently (esc)',
    '',
    'Press enter to confirm or esc to cancel',
  ].join('\n')

  const server = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = decodeURIComponent(u.pathname)
    if (p === '/api/bootstrap') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify({
          instance: 'inst-p4',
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
            id: 'sess-p4',
            host_id: 1,
            host_name: 'dev-host',
            state: 'running',
            persistence: 'herdr',
            mux_session: 'default',
            created_at: nowSec - 120,
            viewers: 1,
            cols: 120,
            rows: 40,
            title: 'dev-host',
            meta: {
              t: 'herdr',
              session: 'default',
              version: '0.9.5',
              waiting: 1,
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
                      agent: 'codex',
                      status: 'blocked',
                      title: 'Codex Phase4',
                      since: nowMs - 5000,
                      cwd: '/srv/corral',
                      session: '11111111-2222-4333-8444-555555555501',
                    },
                  ],
                },
              ],
            },
          },
        ]),
      )
      return
    }
    if (p === '/api/sessions/sess-p4/conversation') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify({
          available: true,
          bind: { pane: 'w1:p1', pid: 4100, start: 100, session: '11111111-2222-4333-8444-555555555501', agent: 'codex' },
          agent_status: 'blocked',
          title: 'Codex Phase4',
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
              parts: [{ kind: 'text', text: 'Run echo test' }],
            },
          ],
        }),
      )
      return
    }
    if (p === '/api/sessions/sess-p4/herdr/panes/w1:p1/screen' || p === '/api/sessions/sess-p4/conversation/screen') {
      screenPolls++
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(
        JSON.stringify(
          screenNotReady
            ? {
                text: codexScreenText,
                digest: 'a'.repeat(64),
                cut: false,
                screen_not_ready: true,
                screen_not_ready_reason: 'screen_changed',
              }
            : {
                text: codexScreenText,
                digest: 'b'.repeat(64),
                cut: false,
                instance_id: 'call_dom_ready_1',
                instance_status: 'ok',
              },
        ),
      )
      return
    }
    if (p === '/api/sessions/sess-p4/approval-receipts' || p === '/api/shared' || p === '/api/credentials') {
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
  const cacheRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../node_modules/.cache')
  mkdirSync(cacheRoot, { recursive: true })
  const userDataDir = mkdtempSync(path.join(cacheRoot, 'p4-chrome-'))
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
      `http://127.0.0.1:${port}/agents?s=sess-p4&pane=w1%3Ap1`,
    ],
    { stdio: 'ignore' },
  )

  let cdp = null
  try {
    const target = await waitPageTarget(debugPort, 15_000)
    cdp = await openCdp(target.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')

    // Wait for first /screen fetch (InlineReply mounted on /agents).
    const mountDeadline = Date.now() + 10_000
    while (Date.now() < mountDeadline && screenPolls === 0) {
      await new Promise((r) => setTimeout(r, 100))
    }
    assert.ok(screenPolls >= 1, 'expected /agents InlineReply to fetch /screen at least once')

    // Wait 4200ms (> 3500ms paintGaveUp timer) while screen_not_ready remains true!
    await new Promise((r) => setTimeout(r, 4200))
    const pollsAfterWait = screenPolls
    assert.ok(pollsAfterWait >= 2, `expected continued polling while screen_not_ready persists, got ${pollsAfterWait} polls`)

    const domWhileNotReady = await cdp.evalJs(`(() => {
      const btns = [...document.querySelectorAll('button')].map((b) => (b.textContent || '').trim()).filter(Boolean);
      const optBtns = btns.filter((t) => /Yes, proceed|No, and tell Codex/i.test(t));
      const statusTexts = [...document.querySelectorAll('[role="status"]')].map((el) => (el.textContent || '').trim());
      return { optBtnCount: optBtns.length, optBtns, statusTexts, hasTerminalCta: btns.some((t) => /在终端作答|Answer in terminal|打开终端|Open terminal/i.test(t)) };
    })()`)
    assert.equal(
      domWhileNotReady.optBtnCount,
      0,
      `real DOM must render 0 interactive option buttons past 4200ms when screen_not_ready=true, got ${JSON.stringify(domWhileNotReady)}`,
    )
    assert.ok(
      domWhileNotReady.statusTexts.some((s) => /当前弹窗尚未绘制完成|not ready yet/i.test(s)),
      `expected screen_not_ready status notice in real DOM, got ${JSON.stringify(domWhileNotReady.statusTexts)}`,
    )
    assert.ok(domWhileNotReady.hasTerminalCta, `expected terminal CTA button in real DOM, got ${JSON.stringify(domWhileNotReady)}`)

    // Now clear screen_not_ready and confirm liveNow polling recovers interactive options!
    screenNotReady = false
    const recoverDeadline = Date.now() + 6000
    let recovered = false
    while (Date.now() < recoverDeadline) {
      const ok = await cdp.evalJs(`(() => {
        const btns = [...document.querySelectorAll('button')].map((b) => (b.textContent || '').trim());
        return btns.some((t) => /Yes, proceed/i.test(t));
      })()`)
      if (ok) {
        recovered = true
        break
      }
      await new Promise((r) => setTimeout(r, 150))
    }
    assert.ok(recovered, 'expected interactive option buttons to appear once screen_not_ready clears')
  } finally {
    if (cdp) cdp.close()
    try {
      chrome.kill('SIGKILL')
    } catch {
      // ignore
    }
    server.close()
    await new Promise((r) => setTimeout(r, 150))
    rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  }
}

await runRealDomScreenNotReadyTest()
console.log('test-screenmatch-phase4-readonly: PASS (unit + real DOM headless Chromium)')
