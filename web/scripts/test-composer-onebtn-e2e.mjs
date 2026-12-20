// Real headless Chromium E2E test for:
// 1. Single primary composer button across all agents (claude, agy, codex, opencode) x
//    (idle / working) x (empty / draft), asserting exactly 1 visible .composer-send button.
// 2. Secondary action menu opened by desktop right-click, touch long-press (no tooltip bubble,
//    releasing finger never sends, >10px drift cancels), and keyboard Shift+F10 / ContextMenu,
//    verifying every menu item dispatches its real backend action.
// 3. Header ⋮ menu Stop item while working with draft.
// 4. 250ms post-switch pointer-click guard (blocks immediate pointer click, never blocks keyboard).
// 5. Preserved Ctrl+Enter (interrupt and send) and empty-draft Esc (stop) shortcuts.
// 6. Single-place background command display (RunningWork lists the command and opens details;
//    header badge stays hidden and does not repeat "Working in the background").
// Optional: pass `--shots-dir=<dir>` to capture 390/820/1440 x light/dark x zh-CN/en screenshots.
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
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const startedMs = nowMs - 90_000
  const startedIso = new Date(startedMs).toISOString()

  let agent = 'claude' // 'claude' | 'agy' | 'codex' | 'opencode'
  let working = false
  let withBgCmd = false
  let lang = 'zh-CN'
  let theme = 'light'
  let gen = 1
  let rev = 1
  const requests = []

  const makeSessions = () => {
    const baseAgent = {
      pane_id: 'w1:p1',
      agent,
      status: working ? 'working' : 'idle',
      title: 'Corral Workspace',
      since: nowMs - 15_000,
      cwd: '/srv/corral',
      session: `sess-${agent}-1`,
    }
    if (withBgCmd) {
      baseAgent.bg_cmds = 1
      baseAgent.bg_cmd_list = [
        {
          task: 'b-watch-1',
          title: 'pnpm --dir web run test --watch',
          desc: 'Watch frontend tests',
          since: startedMs,
          out: '/tmp/b-watch-1.output',
        },
      ]
    }
    return [
      {
        id: 'sess-onebtn',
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
              agents: [baseAgent],
            },
          ],
        },
      },
    ]
  }

  const makeConversation = () => {
    const running = withBgCmd
      ? [
          {
            id: 'b-watch-1',
            kind: 'cmd',
            what: 'Watch frontend tests',
            ts: startedIso,
            cmd: 'pnpm --dir web run test --watch',
            cwd: '/srv/corral',
            out: '/tmp/b-watch-1.output',
            output: 'PASS web/scripts/test-composer-send-tip.mjs\nWatching for file changes...\n',
          },
        ]
      : []
    const entries = [
      {
        seq: 1,
        rev: 1,
        id: 'u-1',
        role: 'user',
        ts: new Date(startedMs - 30_000).toISOString(),
        parts: [{ kind: 'text', text: 'Audit the composer action button and background command badge.' }],
      },
      {
        seq: 2,
        rev: 1,
        id: 'a-2',
        role: 'assistant',
        ts: new Date(startedMs - 10_000).toISOString(),
        parts: working
          ? [
              { kind: 'text', text: 'Checking the composer toolbar and background strip state now.' },
              { kind: 'tool', tool: { id: 't-1', name: 'Bash', detail: 'pnpm --dir web run test', done: false } },
            ]
          : [{ kind: 'text', text: 'Ready for your next instruction.' }],
      },
    ]
    return {
      available: true,
      bind: { pane: 'w1:p1', pid: 4100, start: 100, session: `sess-${agent}-1`, agent },
      agent_status: working ? 'busy' : 'idle',
      title: 'Corral Workspace',
      gen,
      rev,
      older: false,
      running,
      entries,
    }
  }

  const handler = (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname
    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        if (body.agent !== undefined) agent = body.agent
        if (body.working !== undefined) working = Boolean(body.working)
        if (body.withBgCmd !== undefined) withBgCmd = Boolean(body.withBgCmd)
        if (body.lang !== undefined) lang = body.lang
        if (body.theme !== undefined) theme = body.theme
        if (body.clearRequests) requests.length = 0
        gen++
        rev++
        sendJson(res, { ok: true, agent, working, withBgCmd, lang, theme, gen, rev })
      })
      return
    }
    if (p === '/api/_test/requests' && req.method === 'GET') {
      return sendJson(res, requests)
    }
    if (p === '/api/sessions/sess-onebtn/conversation/send' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        requests.push({ kind: 'send', body })
        sendJson(res, { ok: true, queued: Boolean(body.queue) })
      })
      return
    }
    if (p === '/api/sessions/sess-onebtn/conversation/send-now' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        requests.push({ kind: 'send-now', body })
        sendJson(res, { ok: true })
      })
      return
    }
    if (p === '/api/sessions/sess-onebtn/conversation/interrupt' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        requests.push({ kind: 'stop', body })
        sendJson(res, { ok: true })
      })
      return
    }
    if (p === '/api/sessions/sess-onebtn/conversation/bg-out') {
      return sendJson(res, {
        text: 'PASS web/scripts/test-composer-send-tip.mjs\nWatching for file changes...\n',
        eof: false,
      })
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
      return sendJson(res, { seq: gen, prefs: { lang, theme, onboardingDismissed: true } })
    }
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
    if (p === '/api/sessions/sess-onebtn') return sendJson(res, makeSessions()[0])
    if (p === '/api/sessions/sess-onebtn/conversation') return sendJson(res, makeConversation())
    if (p === '/api/sessions/sess-onebtn/conversation/turns') {
      return sendJson(res, { gen, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
    }
    if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') return sendJson(res, [])
    return sendJson(res, {})
  }

  return { handler, requests }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-composer-onebtn-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()

const cacheBase = join(webDir, 'node_modules', '.cache', 'onebtn-e2e')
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
    ...testBrowserFlags,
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

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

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
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Page.javascriptDialogOpening') {
      ws.send(JSON.stringify({ id: nextId++, method: 'Page.handleJavaScriptDialog', params: { accept: true } }))
      return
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
      await sleep(60)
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

  const clearRequests = async () => setState({ clearRequests: true })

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

  const openChat = async ({ agent, working, withBgCmd = false, lang = 'zh-CN', theme = 'light', width = 1440, height = 900, mobile = false }) => {
    await setState({ agent, working, withBgCmd, lang, theme, clearRequests: true })
    await setViewport(width, height, mobile, theme)
    // Mark the outgoing document, so its button cannot satisfy the wait below.
    await evalJson(`(() => { window.__outgoing = true; try { localStorage.clear(); } catch {} })()`)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-onebtn&pane=w1%3Ap1` })
    await waitFor(
      // Until the conversation has loaded the composer is disabled and, with an
      // empty draft, hides its tool row (and the button in it).
      `!window.__outgoing && document.querySelector('.composer:not(.is-disabled) .composer-send')?.getBoundingClientRect().width > 0`,
      `${agent} working=${working} ${width}x${height}: composer ready`,
    )
    // Clear any persisted draft from previous run cleanly
    await setDraft('')
    await waitViewportReady(evalJson, width, height, { mobile })
  }

  const setDraft = async (text) => {
    await evalJson(`(() => {
      const ta = document.querySelector('.composer-input');
      if (!ta) throw new Error('missing .composer-input');
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
      setter.call(ta, ${JSON.stringify(text)});
      ta.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await sleep(40)
  }

  const inspectComposerButtons = async () =>
    evalJson(`(() => {
      const btns = [...document.querySelectorAll('.composer-send')].filter((el) => {
        const r = el.getBoundingClientRect();
        const cs = getComputedStyle(el);
        return r.width > 0 && r.height > 0 && cs.display !== 'none' && cs.visibility !== 'hidden';
      });
      const first = btns[0] || null;
      const r = first ? first.getBoundingClientRect() : null;
      const tools = document.querySelector('.composer-tools');
      return {
        count: btns.length,
        isStop: Boolean(first && first.classList.contains('is-stop')),
        isLabeled: Boolean(first && first.classList.contains('is-labeled')),
        disabled: Boolean(first && first.disabled),
        text: first ? (first.textContent || '').trim() : '',
        ariaLabel: first ? first.getAttribute('aria-label') : null,
        ariaHaspopup: first ? first.getAttribute('aria-haspopup') : null,
        rect: r ? { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height } : null,
        toolsOverflow: tools ? tools.scrollWidth > tools.clientWidth + 1 : false,
        docOverflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
      };
    })()`)

  const mouseClickCenter = async (rect, button = 'left') => {
    const x = Math.round(rect.left + rect.width / 2)
    const y = Math.round(rect.top + rect.height / 2)
    await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y, button: 'none' })
    await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button, clickCount: 1 })
    await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button, clickCount: 1 })
  }

  // Switch the button by changing the draft, then click it with the mouse. The
  // round trips can outlast the 250ms guard on a loaded machine, so a click that
  // landed too late proves nothing and the switch is tried again.
  const switchAndClickEarly = async (from, to) => {
    for (let attempt = 0; attempt < 8; attempt++) {
      await setDraft(from)
      await sleep(300) // settle past the guard of this first switch
      await clearRequests()
      await evalJson(`(() => {
        window.__clickAt = null;
        document.addEventListener('click', () => { window.__clickAt = performance.now() }, { capture: true, once: true });
        window.__switchAt = performance.now();
      })()`)
      await setDraft(to)
      const st = await inspectComposerButtons()
      await mouseClickCenter(st.rect, 'left')
      const took = await evalJson('window.__clickAt === null ? null : window.__clickAt - window.__switchAt')
      assert.notEqual(took, null, 'the click must reach the page')
      if (took < 240) return st
      await sleep(300)
    }
    throw new Error('this machine never clicked within 250ms of the switch')
  }

  const pressKey = async (key, code, vk, modifiers = 0, text) => {
    const base = { key, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, modifiers, ...(text ? { text, unmodifiedText: text } : {}) }
    await cdp('Input.dispatchKeyEvent', { type: text ? 'keyDown' : 'rawKeyDown', ...base })
    await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: vk, nativeVirtualKeyCode: vk, modifiers })
  }

  const saveShot = async (name) => {
    if (!shotsDirArg) return
    await sleep(80)
    const res = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(res.data, 'base64'))
  }

  // =========================================================================
  // 1. Matrix check: every agent x (idle / working) x (empty / draft) ->
  //    ALWAYS exactly 1 visible .composer-send button!
  // =========================================================================
  for (const agent of ['claude', 'agy', 'codex', 'opencode']) {
    for (const working of [false, true]) {
      await openChat({ agent, working, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })

      // Empty draft
      const emptySt = await inspectComposerButtons()
      const ctxEmpty = `[${agent} working=${working} empty]`
      assert.equal(emptySt.count, 1, `${ctxEmpty} must render exactly 1 .composer-send button`)
      assert.equal(emptySt.docOverflowX, false, `${ctxEmpty} must not overflow viewport`)
      assert.equal(emptySt.toolsOverflow, false, `${ctxEmpty} toolbar must not overflow`)
      if (!working) {
        assert.equal(emptySt.isStop, false, `${ctxEmpty} idle shows Send`)
        assert.equal(emptySt.disabled, true, `${ctxEmpty} idle empty Send is disabled`)
        assert.equal(emptySt.ariaHaspopup, null, `${ctxEmpty} idle Send has no menu`)
      } else {
        assert.equal(emptySt.isStop, true, `${ctxEmpty} working empty shows Stop`)
        assert.equal(emptySt.disabled, false, `${ctxEmpty} working empty Stop is enabled`)
        assert.equal(emptySt.ariaHaspopup, null, `${ctxEmpty} Stop has no menu`)
      }

      // With draft
      await setDraft('Follow-up instruction for this agent')
      const draftSt = await inspectComposerButtons()
      const ctxDraft = `[${agent} working=${working} draft]`
      assert.equal(draftSt.count, 1, `${ctxDraft} must render exactly 1 .composer-send button`)
      assert.equal(draftSt.isStop, false, `${ctxDraft} with draft must not show Stop`)
      assert.equal(draftSt.disabled, false, `${ctxDraft} with draft primary button is enabled`)
      if (working) {
        assert.equal(draftSt.ariaHaspopup, 'menu', `${ctxDraft} working primary button exposes secondary menu`)
        if (agent === 'claude' || agent === 'agy') {
          assert.equal(draftSt.text, '', `${ctxDraft} primary button must omit Queue text label`)
          assert.equal(draftSt.isLabeled, false, `${ctxDraft} primary button must not use pill .is-labeled class`)
          assert.equal(draftSt.ariaLabel, '排队', `${ctxDraft} primary aria-label must stay 排队`)
        } else if (agent === 'codex') {
          assert.equal(draftSt.text, '插话', `${ctxDraft} primary label must be 插话`)
        } else {
          assert.equal(draftSt.text, '', `${ctxDraft} other agent uses icon-only Send`)
        }
        // Clearing draft immediately flips back to Stop!
        await setDraft('')
        const backSt = await inspectComposerButtons()
        assert.equal(backSt.count, 1, `${ctxDraft} cleared draft must keep exactly 1 button`)
        assert.equal(backSt.isStop, true, `${ctxDraft} cleared draft must immediately return to Stop`)
      }
    }
  }

  // =========================================================================
  // 2. Desktop hover tooltip shows action + shortcut (+ alt shortcut for Claude/Agy)
  // =========================================================================
  await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
  await setDraft('Check hover tip')
  {
    const st = await inspectComposerButtons()
    const x = Math.round(st.rect.left + st.rect.width / 2)
    const y = Math.round(st.rect.top + st.rect.height / 2)
    await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y, button: 'none' })
    await waitFor(`document.querySelector('.composer-tip')`, 'desktop hover tooltip visible')
    const tipText = await evalJson(`(document.querySelector('.composer-tip')?.textContent || '').trim()`)
    assert.match(tipText, /排队/, `desktop tooltip should name primary action (got "${tipText}")`)
    assert.match(tipText, /Enter|Return/, `desktop tooltip should include send shortcut (got "${tipText}")`)
    assert.match(tipText, /打断并发送/, `claude desktop tooltip should append alt action (got "${tipText}")`)
    assert.match(tipText, /Ctrl\+Enter|⌘Return/, `claude desktop tooltip should include alt shortcut (got "${tipText}")`)
  }

  // =========================================================================
  // 3. Secondary action menu: Desktop right-click for Claude, Antigravity, Codex
  // =========================================================================
  // 3a. Claude: right-click -> "打断并发送" (with shortcut) fires send + send-now; "中断" fires stop
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Interrupt Claude now')
    const st = await inspectComposerButtons()
    await mouseClickCenter(st.rect, 'right')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'claude right-click menu opened')
    const menuInfo = await evalJson(`(() => {
      const items = [...document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')];
      return items.map((el) => ({
        text: (el.querySelector('.menu-item-label')?.textContent || el.textContent || '').trim(),
        keys: [...el.querySelectorAll('.menu-keys kbd')].map((k) => k.textContent.trim()),
      }));
    })()`)
    assert.equal(menuInfo.length, 2, 'claude secondary menu must have 2 items (alt + stop)')
    assert.equal(menuInfo[0].text, '打断并发送')
    assert.ok(menuInfo[0].keys.length === 1 && /Ctrl\+Enter|⌘Return/.test(menuInfo[0].keys[0]), `expected shortcut on alt item, got ${JSON.stringify(menuInfo[0].keys)}`)
    assert.equal(menuInfo[1].text, '中断')
    assert.equal(menuInfo[1].keys.length, 0, 'stop item with draft must not show Esc shortcut')

    await clearRequests()
    await evalJson(`document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')[0].click()`)
    await waitFor(`!document.querySelector('.menu[role="menu"]')`, 'menu closed after selecting alt')
    await sleep(120)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send' && r.body.text === 'Interrupt Claude now'), true, 'claude alt must send message')
    assert.equal(reqs.some((r) => r.kind === 'send-now'), true, 'claude alt must call /conversation/send-now')

    // Now test Stop from right-click menu
    await setDraft('Stop via menu')
    await clearRequests()
    const st2 = await inspectComposerButtons()
    await mouseClickCenter(st2.rect, 'right')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'claude menu reopened for stop')
    await evalJson(`document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')[1].click()`)
    await sleep(120)
    const stopReqs = await getRequests()
    assert.equal(stopReqs.some((r) => r.kind === 'stop'), true, 'stop menu item must call /conversation/interrupt')
  }

  // 3b. Antigravity: right-click -> "插入本轮" (with shortcut) fires send(immediate: true)
  {
    await openChat({ agent: 'agy', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Steer agy now')
    const st = await inspectComposerButtons()
    await mouseClickCenter(st.rect, 'right')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'agy right-click menu opened')
    const labels = await evalJson(`[...document.querySelectorAll('.menu[role="menu"] [role="menuitem"] .menu-item-label')].map((e) => e.textContent.trim())`)
    assert.deepEqual(labels, ['插入本轮', '中断'])
    await clearRequests()
    await evalJson(`document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')[0].click()`)
    await sleep(120)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send' && r.body.immediate === true && r.body.text === 'Steer agy now'), true, 'agy alt must send immediate: true')
  }

  // 3c. Codex: right-click -> "这一轮之后发" (no shortcut) fires send(queue: true)
  {
    await openChat({ agent: 'codex', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Queue codex after turn')
    const st = await inspectComposerButtons()
    await mouseClickCenter(st.rect, 'right')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'codex right-click menu opened')
    const items = await evalJson(`[...document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')].map((e) => ({ text: e.querySelector('.menu-item-label').textContent.trim(), keys: e.querySelectorAll('.menu-keys kbd').length }))`)
    assert.deepEqual(items, [
      { text: '这一轮之后发', keys: 0 },
      { text: '中断', keys: 0 },
    ])
    await clearRequests()
    await evalJson(`document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')[0].click()`)
    await sleep(120)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send' && r.body.queue === true && r.body.text === 'Queue codex after turn'), true, 'codex alt must send queue: true')
  }

  // =========================================================================
  // 4. Keyboard Shift+F10 and ContextMenu open secondary menu on focused button
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Keyboard menu trigger')
    await evalJson(`document.querySelector('.composer-send').focus()`)
    await pressKey('F10', 'F10', 121, 8)
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'Shift+F10 opens menu')
    await clearRequests()
    // First item is auto-focused -> Enter triggers alt action
    await pressKey('Enter', 'Enter', 13, 0, '\r')
    await sleep(150)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send-now'), true, `Shift+F10 + Enter must trigger alt action (got ${JSON.stringify(reqs)})`)

    // ContextMenu key -> ArrowDown -> Enter triggers Stop
    await setDraft('ContextMenu key stop')
    await clearRequests()
    await evalJson(`document.querySelector('.composer-send').focus()`)
    await pressKey('ContextMenu', 'ContextMenu', 93, 0)
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'ContextMenu key opens menu')
    await pressKey('ArrowDown', 'ArrowDown', 40, 0)
    await pressKey('Enter', 'Enter', 13, 0, '\r')
    await sleep(150)
    const stopReqs = await getRequests()
    assert.equal(stopReqs.some((r) => r.kind === 'stop'), true, `ContextMenu + ArrowDown + Enter must trigger stop (got ${JSON.stringify(stopReqs)})`)
  }

  // =========================================================================
  // 5. Touch long-press on phone (390x844): opens bottom sheet menu, no tooltip bubble,
  //    releasing finger NEVER sends, and >10px drift cancels long-press & never sends!
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 390, height: 844, mobile: true })
    await setDraft('Touch long press test')
    await sleep(300) // past 250ms switch guard
    await clearRequests()
    const st = await inspectComposerButtons()
    assert.equal(st.count, 1, 'phone working+draft must show exactly 1 .composer-send button')
    const cx = Math.round(st.rect.left + st.rect.width / 2)
    const cy = Math.round(st.rect.top + st.rect.height / 2)

    // 5a. Drift (> 10px) cancels pending long-press and does NOT send on release
    await cdp('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: cx, y: cy, id: 1 }] })
    await sleep(120)
    await cdp('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: cx - 24, y: cy, id: 1 }] })
    await sleep(350)
    await cdp('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
    await sleep(150)
    assert.equal(await evalJson(`Boolean(document.querySelector('[role="menu"]'))`), false, 'drifted touch must not open menu')
    assert.equal((await getRequests()).length, 0, 'drifted touch release must not send')

    // 5b. Steady long-press (>= 380ms) opens sheet menu, no tooltip bubble, release does NOT send
    await cdp('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: cx, y: cy, id: 2 }] })
    await sleep(460)
    await waitFor(`document.querySelector('.sheet-list[role="menu"]')`, 'touch long-press opens bottom sheet menu')
    assert.equal(await evalJson(`Boolean(document.querySelector('.composer-tip'))`), false, 'touch long-press must NOT show tooltip bubble')
    await cdp('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
    await sleep(180)
    assert.equal((await getRequests()).length, 0, 'releasing finger after long-press must NOT trigger send')
    assert.equal(await evalJson(`Boolean(document.querySelector('.sheet-list[role="menu"]'))`), true, 'sheet menu stays open after finger release')

    // Selecting alt item in bottom sheet sends interrupt-and-send
    await evalJson(`document.querySelectorAll('.sheet-list[role="menu"] [role="menuitem"]')[0].click()`)
    await sleep(150)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send-now'), true, 'tapping alt item in touch sheet must fire send-now')
  }

  // =========================================================================
  // 6. Header ⋮ menu always exposes Stop while working (even with draft)
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Draft hides composer stop, header menu still has it')
    await clearRequests()
    await evalJson(`document.querySelector('.convo-bar-more').click()`)
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'header ⋮ menu opened')
    const clickedStop = await evalJson(`(() => {
      const items = [...document.querySelectorAll('.menu[role="menu"] [role="menuitem"]')];
      const hit = items.find((el) => (el.querySelector('.menu-item-label')?.textContent || '').trim() === '中断');
      if (!hit) return false;
      hit.click();
      return true;
    })()`)
    assert.equal(clickedStop, true, 'header ⋮ menu must contain 中断 item while working with draft')
    await sleep(120)
    assert.equal((await getRequests()).some((r) => r.kind === 'stop'), true, 'header ⋮ menu Stop must call /conversation/stop')
  }

  // =========================================================================
  // 7. 250ms mode-switch guard: immediate pointer click ignored; after 250ms works;
  //    keyboard Enter works immediately without waiting 250ms!
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    // Switch Queue -> Stop by clearing draft, then immediately mouse-click Stop (< 250ms)
    const stStop = await switchAndClickEarly('About to clear draft', '')
    assert.equal(stStop.isStop, true, 'must be Stop immediately after clearing draft')
    await sleep(80)
    assert.equal((await getRequests()).length, 0, 'pointer click within 250ms after Queue->Stop switch must be ignored')

    // Wait past 250ms and mouse-click Stop again -> must fire!
    await sleep(220)
    await mouseClickCenter(stStop.rect, 'left')
    await sleep(120)
    assert.equal((await getRequests()).some((r) => r.kind === 'stop'), true, 'pointer click after 250ms must trigger stop')

    // Reverse direction: Stop -> Queue, immediate pointer click ignored, after 250ms sends
    const stQueue = await switchAndClickEarly('', 'Quick switch to queue')
    assert.equal(stQueue.isStop, false, 'must be Queue immediately after typing draft')
    await sleep(80)
    assert.equal((await getRequests()).length, 0, 'pointer click within 250ms after Stop->Queue switch must be ignored')
    await sleep(220)
    await mouseClickCenter(stQueue.rect, 'left')
    await sleep(120)
    assert.equal((await getRequests()).some((r) => r.kind === 'send'), true, 'pointer click after 250ms must send')

    // Keyboard activation is NOT blocked during the 250ms window!
    await setDraft('Switch then keyboard stop')
    await sleep(300)
    await clearRequests()
    await setDraft('') // flips to Stop right now
    await evalJson(`document.querySelector('.composer-send.is-stop').focus()`)
    await pressKey('Enter', 'Enter', 13, 0, '\r')
    await sleep(150)
    assert.equal((await getRequests()).some((r) => r.kind === 'stop'), true, 'keyboard Enter on Stop within 250ms must NOT be blocked')
  }

  // =========================================================================
  // 8. Existing shortcuts preserved: Ctrl+Enter (interrupt and send) & Esc (empty stop)
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await setDraft('Ctrl+Enter interrupt')
    await clearRequests()
    await evalJson(`document.querySelector('.composer-input').focus()`)
    // modifiers: 2 = Ctrl
    await pressKey('Enter', 'Enter', 13, 2, '\r')
    await sleep(150)
    const reqs = await getRequests()
    assert.equal(reqs.some((r) => r.kind === 'send' && r.body.text === 'Ctrl+Enter interrupt'), true, 'Ctrl+Enter must send draft')
    assert.equal(reqs.some((r) => r.kind === 'send-now'), true, 'Ctrl+Enter must interrupt and send')

    // Reload clean empty working state (outside post-send sentAt window) -> bare Esc stops
    await openChat({ agent: 'claude', working: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await clearRequests()
    await evalJson(`document.querySelector('.composer-input').focus()`)
    await pressKey('Escape', 'Escape', 27, 0)
    await sleep(150)
    assert.equal((await getRequests()).some((r) => r.kind === 'stop'), true, 'empty-draft Esc must call /conversation/stop')
  }

  // =========================================================================
  // 9. Background command shown in ONLY ONE place (RunningWork strip, NO header badge,
  //    NO redundant "Working in the background" text, clicking strip opens command details)
  // =========================================================================
  {
    await openChat({ agent: 'claude', working: false, withBgCmd: true, lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
    await waitFor(`document.querySelector('.convo-running')`, 'running strip visible for bg cmd')
    const bgInfo = await evalJson(`(() => ({
      stripVisible: Boolean(document.querySelector('.convo-running')),
      stripText: (document.querySelector('.convo-running')?.textContent || '').trim(),
      badgeCount: document.querySelectorAll('.convo-bar-bg').length,
      statusText: (document.querySelector('.convo-bar-status')?.textContent || '').trim(),
    }))()`)
    assert.equal(bgInfo.stripVisible, true, 'running strip must display background command')
    assert.match(bgInfo.stripText, /Watch frontend tests/, 'running strip must list command title')
    assert.equal(bgInfo.badgeCount, 0, 'header bg badge must be hidden when running strip already shows the command')
    assert.ok(!/(后台运行中|Working in the background)/.test(bgInfo.statusText), `header status must not repeat bg text (got "${bgInfo.statusText}")`)

    // Clicking the command in RunningWork opens command details
    await evalJson(`document.querySelector('.convo-running-what').click()`)
    await waitFor(`(document.body.textContent || '').includes('pnpm --dir web run test --watch')`, 'command details opened from running strip')
  }

  // =========================================================================
  // 10. Optional screenshot sweep: 390 / 820 / 1440 x light / dark x zh-CN / en
  //     covering: idle, working-empty, working-draft, menu-open, bg-cmd
  // =========================================================================
  if (shotsDirArg) {
    await evalJson(`try { sessionStorage.clear(); localStorage.clear(); } catch {}`)
    const viewports = [
      { label: '390', width: 390, height: 844, mobile: true },
      { label: '820', width: 820, height: 1180, mobile: true },
      { label: '1440', width: 1440, height: 900, mobile: false },
    ]
    for (const vp of viewports) {
      for (const theme of ['light', 'dark']) {
        for (const lang of ['zh-CN', 'en']) {
          const prefix = `${vp.label}-${theme}-${lang}`
          // 1) idle
          await openChat({ agent: 'claude', working: false, withBgCmd: false, lang, theme, ...vp })
          await saveShot(`${prefix}-idle`)
          // 2) working-empty (only Stop)
          await openChat({ agent: 'claude', working: true, withBgCmd: false, lang, theme, ...vp })
          await saveShot(`${prefix}-working-empty`)
          // 3) working-draft (only Queue primary)
          await setDraft(lang === 'zh-CN' ? '请继续检查边界条件并补齐回归测试' : 'Please check edge cases and add regression tests')
          await saveShot(`${prefix}-working-draft`)
          // 4) menu-open (secondary action menu)
          const st = await inspectComposerButtons()
          if (vp.mobile) {
            const cx = Math.round(st.rect.left + st.rect.width / 2)
            const cy = Math.round(st.rect.top + st.rect.height / 2)
            await cdp('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: cx, y: cy, id: 10 }] })
            await sleep(460)
            await waitFor(`document.querySelector('.sheet-list[role="menu"]')`, `${prefix} sheet menu`)
            await cdp('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
          } else {
            await mouseClickCenter(st.rect, 'right')
            await waitFor(`document.querySelector('.menu[role="menu"]')`, `${prefix} desktop menu`)
          }
          await saveShot(`${prefix}-menu-open`)
          // 5) bg-cmd (background command shown only in RunningWork strip)
          await openChat({ agent: 'claude', working: false, withBgCmd: true, lang, theme, ...vp })
          await waitFor(`document.querySelector('.convo-running')`, `${prefix} bg-cmd strip`)
          await saveShot(`${prefix}-bg-cmd`)
        }
      }
    }
    console.log(`saved screenshots to ${shotsDirArg}`)
  }

  console.log('test-composer-onebtn-e2e: all browser behavior checks passed')
} finally {
  if (ws) ws.close()
  proc.kill('SIGTERM')
  server.closeAllConnections?.()
  await new Promise((r) => server.close(r))
  removeTempDir(chromeUserDataDir)
}
