// Real headless Chromium E2E test for Claude Code rewind with images:
// 1. Rewinding a message with 2 host images restores both image attachment chips
//    in original order alongside the message text in the composer.
// 2. Image-only user messages expose the Rewind action; when original images are
//    missing from the host, a clear toast notifies the user.
// 3. target_mismatch in RewindDialog displays the manual terminal fallback hint
//    (press Esc twice and select this message).
// Optional: pass `--shots-dir=<dir>` to capture 390/820/1440 x zh-CN/en screenshots.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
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
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const requireBrowser = cliArgs.includes('--require-browser')

// Tiny valid 8x8 colored PNGs for thumbnail rendering.
const PNG_A = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR4nGNQSLiAFTEMLQkApqhUAUiRg/kAAAAASUVORK5CYII=',
  'base64',
)
const PNG_B = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAFElEQVR4nGP4z8DAwMDAxIAVwKkAAM8AAv8/3d0AAAAASUVORK5CYII=',
  'base64',
)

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
    } catch {}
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

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-rewind-images-e2e: skipped (requires headless Chromium + WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'rewind-img-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const nowMs = Date.now()
const nowSec = Math.floor(nowMs / 1000)
const startedMs = nowMs - 90_000
const SID = 'sess-rwimg'
const SID_TMUX = 'sess-rwtmux'
const CLAUDE_SID = 'a21a6716-72a7-485b-bd4d-1c437a7dac97'
const CLAUDE_SID_B = 'b32b7827-83b8-496c-ce5e-2d548b8ebd08'
const MSG_WITH_IMGS = '293f3b69-9366-4849-8888-ca521683e0db'
const MSG_IMG_ONLY = '3b080653-8e02-4583-9bfe-5500bf662fe3'
const MSG_NO_REWIND = '7c22d4e1-1111-4222-8333-000000000099'

let lang = 'zh-CN'
let theme = 'light'
let gen = 1
let rev = 1
let tmuxPane = '%1'
let rewindMode = 'ok-images' // 'ok-images' | 'missing-images' | 'target-mismatch' | 'delayed-ok'
let uploadDelayMs = 0
let rewindDelayMs = 0
const rewindReqs = []

const makeSessions = () => [
  {
    id: SID,
    host_id: 1,
    host_name: 'dev-host',
    state: 'running',
    persistence: 'herdr',
    mux_session: 'default',
    created_at: nowSec - 600,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'dev-host',
    meta: {
      t: 'herdr',
      session: 'default',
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
              status: 'idle',
              title: 'Rewind Image Test',
              since: nowMs - 15_000,
              cwd: '/workspace/proj',
              session: CLAUDE_SID,
            },
          ],
        },
      ],
    },
  },
  {
    id: SID_TMUX,
    host_id: 1,
    host_name: 'dev-host',
    state: 'running',
    persistence: 'tmux',
    mux_session: 'work',
    created_at: nowSec - 500,
    viewers: 1,
    cols: 120,
    rows: 40,
    title: 'dev-host tmux',
    meta: {
      t: 'tmux',
      session: 'work',
      waiting: 0,
      focused_pane: tmuxPane,
      workspaces: [],
    },
  },
]

const makeTmuxConversation = () =>
  tmuxPane === '%1'
    ? {
        available: true,
        bind: { pane: '%1', pid: 5100, start: 100, session: CLAUDE_SID, agent: 'claude' },
        agent_status: 'idle',
        title: 'Pane A',
        gen,
        rev,
        older: false,
        running: [],
        entries: [
          {
            seq: 1,
            rev: 1,
            id: MSG_WITH_IMGS,
            role: 'user',
            ts: new Date(startedMs - 60_000).toISOString(),
            parts: [
              { kind: 'text', text: '正常环境这个提示是什么意思。' },
              { kind: 'image', path: '/workspace/uploads/first-shot.png' },
              { kind: 'image', path: '/workspace/uploads/second-shot.png' },
            ],
          },
          {
            seq: 2,
            rev: 1,
            id: 'a-tmux-1',
            role: 'assistant',
            ts: new Date(startedMs - 50_000).toISOString(),
            parts: [{ kind: 'text', text: 'A 窗格回复内容。' }],
          },
        ],
      }
    : {
        available: true,
        bind: { pane: '%2', pid: 5200, start: 200, session: CLAUDE_SID_B, agent: 'claude' },
        agent_status: 'idle',
        title: 'Pane B',
        gen,
        rev,
        older: false,
        running: [],
        entries: [
          {
            seq: 1,
            rev: 1,
            id: '4c191764-9f13-4694-9cfe-6611cf773ff4',
            role: 'user',
            ts: new Date(startedMs - 40_000).toISOString(),
            parts: [{ kind: 'text', text: 'B 窗格对话内容' }],
          },
          {
            seq: 2,
            rev: 1,
            id: 'a-tmux-2',
            role: 'assistant',
            ts: new Date(startedMs - 30_000).toISOString(),
            parts: [{ kind: 'text', text: 'B 窗格回复内容。' }],
          },
        ],
      }

const makeConversation = () => ({
  available: true,
  bind: { pane: 'w1:p1', pid: 4100, start: 100, session: CLAUDE_SID, agent: 'claude' },
  agent_status: 'idle',
  title: 'Rewind Image Test',
  gen,
  rev,
  older: false,
  running: [],
  entries: [
    {
      seq: 1,
      rev: 1,
      id: MSG_WITH_IMGS,
      role: 'user',
      ts: new Date(startedMs - 60_000).toISOString(),
      parts: [
        { kind: 'text', text: '正常环境这个提示是什么意思。' },
        { kind: 'image', path: '/workspace/uploads/first-shot.png' },
        { kind: 'image', path: '/workspace/uploads/second-shot.png' },
      ],
    },
    {
      seq: 2,
      rev: 1,
      id: 'a-1',
      role: 'assistant',
      ts: new Date(startedMs - 50_000).toISOString(),
      parts: [{ kind: 'text', text: '这是正常环境的告警提示，说明需要检查配置。' }],
    },
    {
      seq: 3,
      rev: 1,
      id: MSG_IMG_ONLY,
      role: 'user',
      ts: new Date(startedMs - 30_000).toISOString(),
      parts: [{ kind: 'image', path: '/workspace/uploads/deleted-shot.png' }],
    },
    {
      seq: 4,
      rev: 1,
      id: 'a-2',
      role: 'assistant',
      ts: new Date(startedMs - 10_000).toISOString(),
      parts: [{ kind: 'text', text: '收到图片，已记录。' }],
    },
    {
      seq: 5,
      rev: 1,
      id: MSG_NO_REWIND,
      role: 'user',
      ts: new Date(startedMs - 5_000).toISOString(),
      no_rewind: true,
      parts: [{ kind: 'image', from: `${MSG_NO_REWIND}.0` }],
    },
  ],
})

const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  const p = url.pathname
  if (p === '/api/_test/state' && req.method === 'POST') {
    void readBody(req).then((raw) => {
      const b = JSON.parse(raw || '{}')
      if (b.lang !== undefined) lang = b.lang
      if (b.theme !== undefined) theme = b.theme
      if (b.tmuxPane !== undefined) tmuxPane = b.tmuxPane
      if (b.rewindMode !== undefined) rewindMode = b.rewindMode
      if (b.uploadDelayMs !== undefined) uploadDelayMs = b.uploadDelayMs
      if (b.rewindDelayMs !== undefined) rewindDelayMs = b.rewindDelayMs
      gen++
      rev++
      sendJson(res, { ok: true })
    })
    return
  }
  if (p === `/api/sessions/${SID}/upload` && req.method === 'POST') {
    void readBody(req).then(() => {
      const finish = () => sendJson(res, { path: '/workspace/uploads/concurrent-upload.png' })
      if (uploadDelayMs > 0) setTimeout(finish, uploadDelayMs)
      else finish()
    })
    return
  }
  if (p === `/api/sessions/${SID}/conversation/send` && req.method === 'POST') {
    void readBody(req).then(() => {
      sendJson(res, { error: 'unknown', message: 'gateway lost host' }, 502)
    })
    return
  }
  if (p === `/api/sessions/${SID}/conversation/sent-missing` && req.method === 'POST') {
    void readBody(req).then(() => {
      sendJson(res, { waiting: false, known: true, went: { agent: 'sub-1', description: 'worker' } })
    })
    return
  }
  if (p === `/api/sessions/${SID}/files/view` || p === `/api/sessions/${SID_TMUX}/files/view`) {
    const fp = url.searchParams.get('path') || ''
    if (fp.includes('first-shot.png') || fp.includes('concurrent-upload.png')) {
      res.writeHead(200, { 'Content-Type': 'image/png' })
      res.end(PNG_A)
      return
    }
    if (fp.includes('second-shot.png')) {
      res.writeHead(200, { 'Content-Type': 'image/png' })
      res.end(PNG_B)
      return
    }
    sendJson(res, { error: 'not_found', message: 'not found' }, 404)
    return
  }
  if ((p === `/api/sessions/${SID}/conversation/rewind` || p === `/api/sessions/${SID_TMUX}/conversation/rewind`) && req.method === 'POST') {
    void readBody(req).then((raw) => {
      const b = JSON.parse(raw || '{}')
      rewindReqs.push(b)
      const respond = () => {
        if (rewindMode === 'target-mismatch') {
          sendJson(res, { error: 'target_mismatch', message: 'selected message in rewind list does not match target' }, 409)
          return
        }
        if (rewindMode === 'missing-images' || b.message_id === MSG_IMG_ONLY) {
          sendJson(res, { ok: true, text: '', images: [], missing_images: 1 })
          return
        }
        sendJson(res, {
          ok: true,
          text: '正常环境这个提示是什么意思。',
          images: ['/workspace/uploads/first-shot.png', '/workspace/uploads/second-shot.png'],
        })
      }
      if (rewindDelayMs > 0) setTimeout(respond, rewindDelayMs)
      else respond()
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
  if (p === '/api/me/settings') return sendJson(res, { seq: gen, prefs: { lang, theme, onboardingDismissed: true } })
  if (p === '/api/hosts') {
    return sendJson(res, [
      {
        id: 1,
        name: 'dev-host',
        address: '10.0.0.1',
        port: 22,
        username: 'dev',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 60,
        capabilities: { herdr: 'ok', tmux: 'ok' },
      },
    ])
  }
  if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSessions())
  if (p === `/api/sessions/${SID}`) return sendJson(res, makeSessions()[0])
  if (p === `/api/sessions/${SID_TMUX}`) return sendJson(res, makeSessions()[1])
  if (p === `/api/sessions/${SID}/conversation`) return sendJson(res, makeConversation())
  if (p === `/api/sessions/${SID_TMUX}/conversation`) return sendJson(res, makeTmuxConversation())
  if (p === `/api/sessions/${SID}/conversation/turns` || p === `/api/sessions/${SID_TMUX}/conversation/turns`) {
    return sendJson(res, { gen, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
  }
  if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
  if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
  if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
  if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') return sendJson(res, [])
  if (p.startsWith('/api/')) return sendJson(res, {})

  let filePath = join(serveDir, p === '/' ? 'index.html' : p)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(serveDir, 'index.html')
  res.writeHead(200, { 'Content-Type': MIME[extname(filePath)] || 'application/octet-stream' })
  res.end(readFileSync(filePath))
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const baseUrl = `http://127.0.0.1:${server.address().port}`

const proc = spawn(
  bin,
  ['--headless', '--disable-gpu', '--no-sandbox', ...testBrowserFlags, `--user-data-dir=${chromeUserDataDir}`, '--remote-debugging-port=0', 'about:blank'],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)
const endBrowser = () => {
  try {
    proc.kill('SIGKILL')
  } catch {}
}
process.once('exit', endBrowser)
for (const [sig, code] of [['SIGTERM', 143], ['SIGINT', 130], ['SIGHUP', 129]]) process.once(sig, () => process.exit(code))

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
let ws = null
try {
  let chromeStderr = ''
  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60_000)
    proc.stderr.on('data', (chunk) => {
      chromeStderr = (chromeStderr + chunk.toString()).slice(-4096)
      const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(chromeStderr)
      if (m) {
        clearTimeout(timer)
        resolveWs(m[1])
      }
    })
  })
  const target = await waitPageTarget(new URL(wsUrl).port, 20_000)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolveOpen, rejectOpen) => {
    ws.addEventListener('open', resolveOpen, { once: true })
    ws.addEventListener('error', rejectOpen, { once: true })
  })
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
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
        if (pending.delete(id)) rejP(new Error(`CDP timeout: ${method}`))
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

  const evalJson = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) throw new Error(`Page eval error: ${r.exceptionDetails.text || JSON.stringify(r.exceptionDetails)}`)
    return r.result?.value
  }
  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await evalJson(`Boolean(${expr})`)) return
      await sleep(60)
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }
  const setState = async (payload) => {
    const r = await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(r.ok, true)
  }
  const setViewport = async (w, h, mobile) => {
    await cdp('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: 1, mobile })
    await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    await cdp('Emulation.setEmulatedMedia', {
      features: [
        { name: 'pointer', value: mobile ? 'coarse' : 'fine' },
        { name: 'hover', value: mobile ? 'none' : 'hover' },
        { name: 'prefers-color-scheme', value: 'light' },
      ],
    })
    await waitViewportReady(evalJson, w, h, { mobile })
  }
  const shot = async (name) => {
    if (!shotsDirArg) return
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  // Run full functional checks in both zh-CN and en across 1440, 820, 390 widths!
  for (const curLang of ['zh-CN', 'en']) {
    await setState({ lang: curLang, theme: 'light', rewindMode: 'ok-images' })
    await setViewport(1440, 900, false)
    await evalJson(`(() => { window.__outgoing = true; try { localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=${SID}&pane=w1%3Ap1` })
    await waitFor(`!window.__outgoing && document.querySelectorAll('.convo-user').length >= 2`, `user turns (${curLang})`)
    await waitFor(`!window.__outgoing && document.querySelector('.composer:not(.is-disabled) .composer-input')`, `composer (${curLang})`)

    // Verify text+2-images and real image-only turns have enabled Rewind buttons,
    // while image-block-only (no_rewind: true) hides the Rewind button (Round 2 item 8).
    const rewindBtns = await evalJson(`
      Array.from(document.querySelectorAll('.convo-user')).map((u) => {
        const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) =>
          b.textContent.includes('回到这里') || b.textContent.includes('Rewind here')
        )
        return Boolean(btn && btn.getAttribute('aria-disabled') !== 'true')
      })
    `)
    assert.deepEqual(rewindBtns, [true, true, false], `text+image & image-only enabled, no_rewind hidden (${curLang})`)

    // 1) Trigger rewind on message 1 (text + 2 existing host images)
    await evalJson(`
      (() => {
        const u = document.querySelectorAll('.convo-user')[0]
        const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) =>
          b.textContent.includes('回到这里') || b.textContent.includes('Rewind here')
        )
        btn.click()
      })()
    `)
    await waitFor(`document.querySelector('[role="dialog"] button[type="submit"]')`, `rewind dialog (${curLang})`)
    await evalJson(`document.querySelector('[role="dialog"] button[type="submit"]').click()`)
    await waitFor(`document.querySelectorAll('.attach-strip .attach-chip.is-pic').length === 2`, `2 restored image chips (${curLang})`)

    const restored = await evalJson(`
      ({
        chips: Array.from(document.querySelectorAll('.attach-strip .attach-chip.is-pic')).map((c) => c.getAttribute('title')),
        draft: document.querySelector('.composer-input')?.value || '',
      })
    `)
    assert.deepEqual(
      restored.chips,
      ['/workspace/uploads/first-shot.png', '/workspace/uploads/second-shot.png'],
      `restored image chips order (${curLang})`,
    )
    assert.ok(restored.draft.includes('正常环境这个提示是什么意思。'), `restored draft text (${curLang}): ${restored.draft}`)

    // Capture restored-images composer screenshots at 1440, 820, 390
    await sleep(200)
    await shot(`rewind-images-${curLang}-1440`)
    await setViewport(820, 900, false)
    await sleep(150)
    await shot(`rewind-images-${curLang}-820`)
    await setViewport(390, 844, true)
    await sleep(150)
    await shot(`rewind-images-${curLang}-390`)

    // Verify no horizontal overflow on composer at 390
    const overflow390 = await evalJson(`document.documentElement.scrollWidth <= document.documentElement.clientWidth + 2`)
    assert.equal(overflow390, true, `no horizontal overflow at 390 (${curLang})`)

    // 2) Switch back to 1440 and test image-only turn with missing host image -> toast notice!
    await setViewport(1440, 900, false)
    await setState({ rewindMode: 'missing-images' })
    await evalJson(`
      (() => {
        const u = document.querySelectorAll('.convo-user')[1]
        const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) =>
          b.textContent.includes('回到这里') || b.textContent.includes('Rewind here')
        )
        btn.click()
      })()
    `)
    await waitFor(`document.querySelector('[role="dialog"] button[type="submit"]')`, `image-only rewind dialog (${curLang})`)
    await evalJson(`document.querySelector('[role="dialog"] button[type="submit"]').click()`)
    const wantMissingToast =
      curLang === 'zh-CN'
        ? '原消息的 1 张图片已不在主机上或已被替换，没有放回。'
        : '1 image from the original message is no longer on the host or has been replaced, so it was not restored.'
    await waitFor(
      `document.body.innerText.includes(${JSON.stringify(wantMissingToast)})`,
      `missing-images toast (${curLang})`,
    )
    await sleep(150)
    await shot(`rewind-missing-${curLang}-1440`)

    // 3) Test target_mismatch dialog guidance (press Esc twice)
    await setState({ rewindMode: 'target-mismatch' })
    await evalJson(`
      (() => {
        const u = document.querySelectorAll('.convo-user')[0]
        const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) =>
          b.textContent.includes('回到这里') || b.textContent.includes('Rewind here')
        )
        btn.click()
      })()
    `)
    await waitFor(`document.querySelector('[role="dialog"] button[type="submit"]')`, `mismatch dialog (${curLang})`)
    await evalJson(`document.querySelector('[role="dialog"] button[type="submit"]').click()`)
    const wantHint = curLang === 'zh-CN' ? '按两次 Esc' : 'press Esc twice'
    await waitFor(
      `(document.querySelector('[role="dialog"] [role="alert"]')?.textContent || '').includes(${JSON.stringify(wantHint)})`,
      `target_mismatch hint (${curLang})`,
    )
    await sleep(150)
    await shot(`rewind-mismatch-${curLang}-1440`)
    // Close mismatch dialog before Round 2 E2E checks
    await evalJson(`document.querySelector('[role="dialog"] button[type="button"]')?.click()`)
    await waitFor(`!document.querySelector('[role="dialog"]')`, `dialog closed (${curLang})`)
  }

  // 4) Round 2 Item 9: Concurrent upload finishes while rewind is in flight ->
  //    rewind reads live current draft, stashes the newly uploaded attachment, and
  //    "Restore draft" restores it intact!
  await setState({ lang: 'zh-CN', theme: 'light', rewindMode: 'ok-images', uploadDelayMs: 250, rewindDelayMs: 700 })
  await setViewport(1440, 900, false)
  await evalJson(`(() => { window.__outgoing = true; try { localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
  await cdp('Page.navigate', { url: `${baseUrl}/agents?s=${SID}&pane=w1%3Ap1` })
  await waitFor(`!window.__outgoing && document.querySelectorAll('.convo-user').length >= 3`, 'concurrent race page')
  await waitFor(`!window.__outgoing && document.querySelector('.composer:not(.is-disabled) .composer-input')`, 'concurrent race composer')

  // Ensure composer is empty, start file upload via real <input type="file">, then immediately open & submit rewind!
  await evalJson(`
    (() => {
      const inp = document.querySelector('.composer input[type="file"]')
      if (!inp) throw new Error('missing file input')
      const dt = new DataTransfer()
      dt.items.add(new File([new Uint8Array([137, 80, 78, 71])], 'concurrent-upload.png', { type: 'image/png' }))
      inp.files = dt.files
      inp.dispatchEvent(new Event('change', { bubbles: true }))
      const u = document.querySelectorAll('.convo-user')[0]
      const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) => b.textContent.includes('回到这里'))
      btn.click()
    })()
  `)
  await waitFor(`document.querySelector('[role="dialog"] button[type="submit"]')`, 'concurrent race dialog')
  await evalJson(`document.querySelector('[role="dialog"] button[type="submit"]').click()`)
  // Wait for rewind to complete (2 restored chips appear) AND "恢复原草稿" toast button to appear!
  await waitFor(`document.querySelectorAll('.attach-strip .attach-chip.is-pic').length === 2`, 'concurrent rewind chips')
  await waitFor(
    `Array.from(document.querySelectorAll('button')).some((b) => b.textContent.includes('恢复原草稿'))`,
    'restore draft toast button after concurrent upload',
  )
  // Click "恢复原草稿" and verify the newly uploaded image is restored!
  await evalJson(`Array.from(document.querySelectorAll('button')).find((b) => b.textContent.includes('恢复原草稿')).click()`)
  await waitFor(
    `Array.from(document.querySelectorAll('.attach-strip .attach-chip.is-pic')).some((c) => c.getAttribute('title') === '/workspace/uploads/concurrent-upload.png')`,
    'uploaded image restored via Restore draft',
  )

  // 5) Round 2 Item 10: onResend does NOT duplicate content already restored by auto-putBack!
  await setState({ uploadDelayMs: 0, rewindDelayMs: 0 })
  await evalJson(`
    (() => {
      const ta = document.querySelector('.composer-input')
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
      setter.call(ta, ta.value + ' 看文件')
      ta.dispatchEvent(new Event('input', { bubbles: true }))
    })()
  `)
  await sleep(100)
  const draftBeforeSend = await evalJson(`document.querySelector('.composer-input').value`)
  // Click primary send button -> /conversation/send returns 502 'unknown' -> putBack restores draft ->
  // after LOOK_AFTER_MS (4s), /conversation/sent-missing returns 'went' -> click onResend button!
  await evalJson(`document.querySelector('.composer button[type="submit"]')?.click() || document.querySelector('.composer .composer-send')?.click()`)
  await waitFor(`document.querySelector('.convo-missing-enter')`, 'onResend button after sent-missing went', 12_000)
  const draftAfterPutBack = await evalJson(`document.querySelector('.composer-input').value`)
  assert.equal(draftAfterPutBack, draftBeforeSend, 'auto-putBack should have restored original draft')
  await evalJson(`document.querySelector('.convo-missing-enter').click()`)
  await sleep(150)
  const afterResend = await evalJson(`
    ({
      draft: document.querySelector('.composer-input').value,
      chips: document.querySelectorAll('.attach-strip .attach-chip.is-pic').length,
    })
  `)
  assert.equal(afterResend.draft, draftBeforeSend, 'onResend must not append a duplicate copy of already-restored draft')
  assert.equal(afterResend.chips, 1, 'onResend must keep exactly 1 attachment chip')

  // 6) Round 3 Item 5: Tmux active pane switches A (%1) -> B (%2) while A's rewind is in flight.
  //    B's draft MUST stay untouched; switching back to A MUST show A's rewound text & restored images.
  await setState({ lang: 'zh-CN', theme: 'light', tmuxPane: '%1', rewindMode: 'ok-images', uploadDelayMs: 0, rewindDelayMs: 1400 })
  await evalJson(`(() => { window.__outgoing = true; try { localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
  await cdp('Page.navigate', { url: `${baseUrl}/agents?s=${SID_TMUX}` })
  await waitFor(`!window.__outgoing && (document.body?.innerText || '').includes('A 窗格回复内容')`, 'tmux pane A loaded')
  await waitFor(`!window.__outgoing && document.querySelector('.composer:not(.is-disabled) .composer-input')`, 'tmux pane A composer')

  // Initiate rewind on pane A (takes 1400ms to resolve).
  await evalJson(`
    (() => {
      const u = document.querySelectorAll('.convo-user')[0]
      const btn = Array.from(u.querySelectorAll('.convo-meta-acts button')).find((b) => b.textContent.includes('回到这里'))
      btn.click()
    })()
  `)
  await waitFor(`document.querySelector('[role="dialog"] button[type="submit"]')`, 'tmux pane A rewind dialog')
  await evalJson(`document.querySelector('[role="dialog"] button[type="submit"]').click()`)

  // Switch active tmux pane to B while A's rewind is still in flight!
  await setState({ tmuxPane: '%2' })
  // Wait for conversation polling to switch binding to pane B.
  await waitFor(`(document.body?.innerText || '').includes('B 窗格对话内容')`, 'tmux switched to pane B', 10_000)
  // Type an unsent draft into pane B's composer before A's rewind completes.
  await evalJson(`
    (() => {
      const ta = document.querySelector('.composer-input')
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set
      setter.call(ta, 'B 窗格未发送草稿')
      ta.dispatchEvent(new Event('input', { bubbles: true }))
    })()
  `)
  // Wait for A's rewind dialog to close (meaning A's rewind response arrived and onDone ran!).
  await waitFor(`!document.querySelector('[role="dialog"]')`, 'pane A rewind finished while viewing pane B', 10_000)
  await sleep(150)

  // Assert pane B's draft was NOT overwritten and has 0 image chips!
  const paneBState = await evalJson(`
    ({
      draft: document.querySelector('.composer-input')?.value || '',
      chips: document.querySelectorAll('.attach-strip .attach-chip.is-pic').length,
    })
  `)
  assert.equal(paneBState.draft, 'B 窗格未发送草稿', 'pane B draft must remain untouched when pane A rewind completes')
  assert.equal(paneBState.chips, 0, 'pane B must not receive pane A restored image chips')

  // Switch active tmux pane back to A and verify A received its rewound text & both restored image chips!
  await setState({ tmuxPane: '%1' })
  await waitFor(`(document.body?.innerText || '').includes('A 窗格回复内容')`, 'tmux switched back to pane A', 10_000)
  await waitFor(`document.querySelectorAll('.attach-strip .attach-chip.is-pic').length === 2`, 'pane A restored 2 image chips')
  const paneAState = await evalJson(`
    ({
      draft: document.querySelector('.composer-input')?.value || '',
      chips: Array.from(document.querySelectorAll('.attach-strip .attach-chip.is-pic')).map((c) => c.getAttribute('title')),
    })
  `)
  assert.ok(paneAState.draft.includes('正常环境这个提示是什么意思。'), `pane A draft missing rewound text: ${paneAState.draft}`)
  assert.deepEqual(
    paneAState.chips,
    ['/workspace/uploads/first-shot.png', '/workspace/uploads/second-shot.png'],
    'pane A must receive both restored image chips in order',
  )

  console.log('test-rewind-images-e2e: all assertions passed')
} finally {
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  endBrowser()
  server.close()
  try {
    rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  } catch {}
}
