import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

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
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p))
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
}

async function runFlagOffBrowserChecks(bin) {
  const cacheBase = join(webDir, 'node_modules', '.cache', 'exited-flag-off-test')
  mkdirSync(cacheBase, { recursive: true })
  const buildOutDir = await appDist()
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const nowSec = Math.floor(Date.now() / 1000)
  const exitedRequests = []
  const convoRequests = []
  const seenPayloads = []
  const unreadPayloads = []

  const sessFirst = '1111111111111111'
  const sessExited = '2222222222222222'
  const sessInst = '3333333333333333'
  const sessTmuxA = 'aaaa1111aaaa1111'
  const sessTmuxB = 'bbbb2222bbbb2222'

  let paneExitedStatus = 'done'
  let sessionsMode = 'default'

  const makeSessions = () => {
    if (sessionsMode === 'n2_step1') {
      return [
        {
          id: sessTmuxA,
          host_id: 1,
          host_name: 'dev-host',
          state: 'running',
          persistence: 'tmux',
          mux_session: 'dev',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'dev',
        },
      ]
    }
    if (sessionsMode === 'n2_step2') {
      return [
        {
          id: sessTmuxA,
          host_id: 1,
          host_name: 'dev-host',
          state: 'running',
          persistence: 'tmux',
          mux_session: 'renamed',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'renamed',
        },
        {
          id: sessTmuxB,
          host_id: 1,
          host_name: 'dev-host',
          state: 'running',
          persistence: 'tmux',
          mux_session: 'dev',
          created_at: nowSec - 10,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'dev',
        },
      ]
    }
    return [
    {
      id: sessFirst,
      host_id: 1,
      host_name: 'dev-host',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'default',
      created_at: nowSec - 600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'default',
      meta: {
        t: 'herdr',
        session: 'default',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'w1',
            label: 'main-ws',
            number: 1,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'First Default Agent',
                cwd: '/repo/main',
                session: 'sid-first-1',
                since: (nowSec - 100) * 1000,
                round: 1,
              },
            ],
          },
        ],
      },
    },
    {
      id: sessExited,
      host_id: 1,
      host_name: 'dev-host',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'exited',
      created_at: nowSec - 500,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'exited',
      meta: {
        t: 'herdr',
        session: 'exited',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'w1',
            label: 'exited-ws',
            number: 1,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: paneExitedStatus,
                title: 'Live Agent In Session Named Exited',
                cwd: '/repo/exited',
                session: 'sid-exited-live',
                since: (nowSec - 50) * 1000,
                round: 4,
              },
            ],
          },
        ],
      },
    },
    {
      id: sessInst,
      host_id: 1,
      host_name: 'dev-host',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'inst',
      created_at: nowSec - 400,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'inst',
      meta: {
        t: 'herdr',
        session: 'inst',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'w1',
            label: 'inst-ws',
            number: 1,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'codex',
                status: 'idle',
                title: 'Live Agent In Session Named Inst',
                cwd: '/repo/inst',
                session: 'sid-inst-live',
                since: (nowSec - 40) * 1000,
                round: 2,
              },
            ],
          },
        ],
      },
    },
  ]
  }

  const readBody = (req) =>
    new Promise((resolveBody) => {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => resolveBody(Buffer.concat(chunks).toString('utf8')))
    })

  const sendJson = (res, obj, status = 200) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', Connection: 'close' })
    res.end(JSON.stringify(obj))
  }

  let appServer = null
  let proc = null
  let ws = null
  try {
    const resolvedDist = resolve(buildOutDir)
    const indexHtml = readFileSync(join(resolvedDist, 'index.html'))
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      if (p === '/__test_blank') {
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end('<!doctype html><meta charset="utf-8"><title>blank</title>')
        return
      }
      if (p.startsWith('/api/')) {
        if (p.startsWith('/api/exited-agents')) {
          exitedRequests.push(`${req.method} ${p}`)
          return sendJson(res, { error: 'not_found' }, 404)
        }
        if (p === '/api/bootstrap') {
          return sendJson(res, {
            version: 'v0.2.0-test',
            commit: 'test',
            setup_needed: false,
            exited_agents: false,
            user: { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false },
            recordings: false,
            local_login: 'all',
            default_language: 'en',
          })
        }
        if (p === '/api/me') {
          return sendJson(res, { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false })
        }
        if (p === '/api/prefs') return sendJson(res, {})
        if (p === '/api/hosts') {
          return sendJson(res, [{ id: 1, name: 'dev-host', address: '127.0.0.1', port: 22, username: 'alice', auth: 'key', host_key_trusted: true }])
        }
        if (p === '/api/sessions') return sendJson(res, makeSessions())
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
        if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
        if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
        const convoM = /^\/api\/sessions\/([^/]+)\/conversation$/.exec(p)
        if (convoM) {
          const sid = convoM[1]
          convoRequests.push({ sid, pane: url.searchParams.get('pane') || '' })
          const label =
            sid === sessExited
              ? 'Hello from session exited'
              : sid === sessInst
                ? 'Hello from session inst'
                : sid === sessTmuxA
                  ? 'Hello from tmux session A'
                  : sid === sessTmuxB
                    ? 'Hello from tmux session B'
                    : 'Hello from default'
          return sendJson(res, {
            available: true,
            bind: { agent: 'claude', session: `sid-${sid}`, cwd: '/repo', pid: 4100, start: 100, pane: 'w1:p1', title: label },
            entries: [
              { id: 'u-1', seq: 1, role: 'user', ts: '2026-12-15T07:00:00Z', parts: [{ kind: 'text', text: `Prompt in ${sid}` }] },
              { id: 'a-2', seq: 2, role: 'assistant', ts: '2026-12-15T07:00:05Z', parts: [{ kind: 'text', text: label }] },
            ],
            gen: 1,
            rev: 1,
            older: false,
          })
        }
        const seenM = /^\/api\/sessions\/([^/]+)\/herdr\/panes\/([^/]+)\/seen$/.exec(p)
        if (seenM && req.method === 'POST') {
          void readBody(req).then((raw) => {
            const body = JSON.parse(raw || '{}')
            seenPayloads.push({ sid: seenM[1], pane: decodeURIComponent(seenM[2]), body })
            if (seenM[1] === sessExited) paneExitedStatus = 'idle'
            sendJson(res, { seen: true })
          })
          return
        }
        const unreadM = /^\/api\/sessions\/([^/]+)\/herdr\/panes\/([^/]+)\/unread$/.exec(p)
        if (unreadM && req.method === 'POST') {
          void readBody(req).then((raw) => {
            const body = JSON.parse(raw || '{}')
            unreadPayloads.push({ sid: unreadM[1], pane: decodeURIComponent(unreadM[2]), body })
            if (unreadM[1] === sessExited) paneExitedStatus = 'done'
            sendJson(res, { unread: true })
          })
          return
        }
        return sendJson(res, {})
      }
      const rel = p === '/' ? 'index.html' : decodeURIComponent(p).replace(/^\/+/, '')
      const abs = resolve(resolvedDist, rel)
      if (abs.startsWith(resolvedDist + '/') && existsSync(abs) && statSync(abs).isFile()) {
        res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs).toLowerCase()] || 'application/octet-stream' })
        res.end(readFileSync(abs))
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(indexHtml)
    })
    await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
    const baseUrl = `http://127.0.0.1:${appServer.address().port}`

    proc = spawn(
      bin,
      ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${chromeUserDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
      { stdio: ['ignore', 'pipe', 'pipe'] },
    )
    let stderr = ''
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timeout: ${stderr}`)), 60000)
      proc.stderr.on('data', (d) => {
        stderr = (stderr + d.toString()).slice(-4096)
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          resolveWs(m[1])
        }
      })
      proc.on('exit', (code, sig) => {
        clearTimeout(timer)
        rejectWs(new Error(`Chromium exited early (${code}/${sig}): ${stderr}`))
      })
    })
    const cdpPort = new URL(wsUrl).port
    const target = await waitPageTarget(cdpPort)
    ws = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (e) => rej(new Error(`CDP open error: ${e?.message}`)), { once: true })
    })
    let cid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data))
      if (msg.id && pend.has(msg.id)) {
        const { res, rej } = pend.get(msg.id)
        pend.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message || JSON.stringify(msg.error)))
        else res(msg.result)
      }
    })
    const send = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = cid++
        pend.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expr) => {
      const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) throw new Error(`eval error: ${JSON.stringify(r.exceptionDetails)}`)
      return r.result?.value
    }
    const waitFor = async (expr, label, timeoutMs = 15000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 80))
      }
      const diag = await evalJson(`JSON.stringify({ href: location.href, text: (document.body?.innerText || '').slice(0, 400), ready: document.readyState, age: Math.round(performance.now()), root: (document.getElementById('root')?.innerHTML || '').slice(0, 600) })`)
      throw new Error(`Timed out waiting for ${label}: ${diag}\n${pageLog.slice(-120).join('\n')}`)
    }
    // The requests and page errors so far, printed only when a wait times out: a
    // page left blank says nothing of what it was waiting for.
    const pageLog = []
    const at = Date.now()
    ws.addEventListener('message', (ev) => {
      const { method, params: q = {} } = JSON.parse(String(ev.data))
      if (method === 'Network.requestWillBeSent') pageLog.push(`${Date.now() - at} ${q.requestId} ${q.request.method} ${q.request.url}`)
      else if (method === 'Network.loadingFinished') pageLog.push(`${Date.now() - at} ${q.requestId} done`)
      else if (method === 'Network.loadingFailed') pageLog.push(`${Date.now() - at} ${q.requestId} failed ${q.errorText}`)
      else if (method === 'Runtime.exceptionThrown') pageLog.push(`${Date.now() - at} error ${JSON.stringify(q.exceptionDetails).slice(0, 400)}`)
    })
    await send('Network.enable')
    await send('Page.enable')
    await send('Runtime.enable')
    await send('Emulation.setFocusEmulationEnabled', { enabled: true })

    // Verify across phone (390), tablet (820), desktop (1440) that live herdr sessions
    // named "exited" and "inst" open cleanly without &inst= pollution, without showing
    // "This agent has ended.", and with exact main /seen & /unread payloads when flag is OFF.
    for (const [vw, vh, label] of [
      [390, 844, 'phone-390'],
      [820, 1180, 'tablet-820'],
      [1440, 900, 'desktop-1440'],
    ]) {
      await send('Emulation.setDeviceMetricsOverride', { width: vw, height: vh, deviceScaleFactor: 1, mobile: vw <= 500 })
      // Cold-start on origin, clear storage, reset mock state, then open session 'exited'.
      await send('Page.navigate', { url: 'about:blank' })
      await new Promise((r) => setTimeout(r, 80))
      paneExitedStatus = 'done'
      await send('Page.navigate', { url: `${baseUrl}/__test_blank` })
      await waitFor(`document.readyState === 'complete'`, `${label} origin load`)
      await evalJson(`localStorage.clear(); sessionStorage.clear()`)
      convoRequests.length = 0
      seenPayloads.length = 0
      paneExitedStatus = 'done'

      await send('Page.navigate', { url: `${baseUrl}/agents?s=${sessExited}&pane=w1%3Ap1` })
      await waitFor(`(document.body?.innerText || '').includes('Hello from session exited')`, `${label} exited session conversation`)
      // Touch page so someoneHere() is true and auto-/seen fires
      await evalJson(`window.dispatchEvent(new Event('pointerdown'))`)
      const seenDeadline = Date.now() + 4000
      while (seenPayloads.length === 0 && Date.now() < seenDeadline) {
        await new Promise((r) => setTimeout(r, 80))
      }

      const stExited = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
      assert.ok(!stExited.href.includes('inst='), `[${label}] F1: session named 'exited' must NOT append inst= to URL (got ${stExited.href})`)
      assert.ok(!stExited.text.includes('This agent has ended'), `[${label}] F1: live session named 'exited' must NOT show ended banner`)
      assert.ok(convoRequests.some((r) => r.sid === sessExited), `[${label}] F1: must fetch conversation for session 'exited'`)
      assert.ok(!convoRequests.some((r) => r.sid === sessFirst), `[${label}] F1: must NOT jump to first session (${JSON.stringify(convoRequests)})`)

      // Reopen resulting URL in clean storage to confirm no wrong-session redirect.
      const resultingUrl = stExited.href
      await evalJson(`localStorage.clear(); sessionStorage.clear()`)
      convoRequests.length = 0
      await send('Page.navigate', { url: resultingUrl })
      await waitFor(`(document.body?.innerText || '').includes('Hello from session exited')`, `${label} reload exited session URL`)
      assert.ok(!convoRequests.some((r) => r.sid === sessFirst), `[${label}] F1 reload: must stay on session 'exited'`)

      // Verify /seen body under Flag-OFF has ONLY {round, session} (no instance_id).
      assert.ok(seenPayloads.length > 0, `[${label}] F7: expected auto-/seen POST to fire`)
      assert.deepEqual(
        Object.keys(seenPayloads[0].body).sort(),
        ['round', 'session'],
        `[${label}] F7: Flag-OFF /seen body must match main keys, got ${JSON.stringify(seenPayloads[0].body)}`,
      )

      // Also verify session named "inst" opens cleanly.
      convoRequests.length = 0
      await send('Page.navigate', { url: `${baseUrl}/agents?s=${sessInst}&pane=w1%3Ap1` })
      await waitFor(`(document.body?.innerText || '').includes('Hello from session inst')`, `${label} inst session conversation`)
      const stInst = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
      assert.ok(!stInst.href.includes('inst='), `[${label}] F1: session named 'inst' must NOT append inst= to URL (got ${stInst.href})`)
      assert.ok(!stInst.text.includes('This agent has ended'), `[${label}] F1: live session named 'inst' must NOT show ended banner`)
    }

    // Trigger /unread on desktop via row action menu and verify body is strictly { session } (no instance_id, no round).
    paneExitedStatus = 'idle'
    unreadPayloads.length = 0
    await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
    await send('Page.navigate', { url: `${baseUrl}/agents?s=${sessExited}&pane=w1%3Ap1` })
    await waitFor(`(document.body?.innerText || '').includes('Hello from session exited')`, 'desktop unread setup')
    const clickedUnread = await evalJson(`(async () => {
      const btns = [...document.querySelectorAll('button[aria-haspopup="menu"]')];
      for (const b of btns) {
        b.click();
        await new Promise((r) => setTimeout(r, 120));
        const item = [...document.querySelectorAll('[role="menuitem"]')].find((el) => /Mark as unread|标为未读/.test(el.textContent || ''));
        if (item) {
          item.click();
          await new Promise((r) => setTimeout(r, 300));
          return true;
        }
        document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
        await new Promise((r) => setTimeout(r, 60));
      }
      return false;
    })()`)
    assert.equal(clickedUnread, true, 'F7: expected to find and click Mark as unread menu item')
    assert.ok(unreadPayloads.length > 0, 'F7: expected POST /unread request after clicking Mark as unread')
    assert.deepEqual(
      Object.keys(unreadPayloads[0].body).sort(),
      ['session'],
      `F7: Flag-OFF /unread body must strictly be {session}, got ${JSON.stringify(unreadPayloads[0].body)}`,
    )

    // Round 6 N2 (P2): Restoring a saved tmux tab whose session A (originally named 'dev',
    // saved key '1|tmux|dev') was renamed to 'renamed' while session B reused 'dev' MUST still
    // select session A (by stable Corral session ID) when exited_agents is off, NOT session B.
    sessionsMode = 'n2_step1'
    await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
    await send('Page.navigate', { url: 'about:blank' })
    await new Promise((r) => setTimeout(r, 80))
    await send('Page.navigate', { url: `${baseUrl}/__test_blank` })
    await waitFor(`document.readyState === 'complete'`, 'N2 origin load')
    await evalJson(`localStorage.clear(); sessionStorage.clear()`)
    convoRequests.length = 0
    await send('Page.navigate', { url: `${baseUrl}/agents?s=${sessTmuxA}` })
    await waitFor(`(document.body?.innerText || '').includes('Hello from tmux session A')`, 'N2 step 1 open tmux session A (dev)')
    await new Promise((r) => setTimeout(r, 200))

    // Simulate external rename: A becomes 'renamed', new session B reuses 'dev'.
    sessionsMode = 'n2_step2'
    convoRequests.length = 0
    await send('Page.navigate', { url: 'about:blank' })
    await new Promise((r) => setTimeout(r, 80))
    await send('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(
      `(document.body?.innerText || '').includes('Hello from tmux session A') || (document.body?.innerText || '').includes('Hello from tmux session B')`,
      'N2 step 2 restore saved tmux tab',
    )
    // The text can appear from the locally cached conversation before the page has
    // requested the conversation from the gateway (seen on the loaded build server:
    // text matched, convoRequests=[]). Wait for the request before judging which
    // session was selected.
    {
      const deadline = Date.now() + 15000
      while (convoRequests.length === 0 && Date.now() < deadline) await new Promise((r) => setTimeout(r, 80))
    }
    const n2State = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
    assert.ok(
      n2State.text.includes('Hello from tmux session A') &&
        convoRequests.some((r) => r.sid === sessTmuxA) &&
        !convoRequests.some((r) => r.sid === sessTmuxB),
      `N2: restoring renamed tmux session A must select A (${sessTmuxA}), NOT B (${sessTmuxB}); href=${n2State.href} convoRequests=${JSON.stringify(convoRequests)}`,
    )
    sessionsMode = 'default'

    assert.equal(exitedRequests.length, 0, `Flag-OFF must make ZERO requests to /api/exited-agents*, got ${JSON.stringify(exitedRequests)}`)
    console.log('alma2 exited flag-off browser checks: passed (phone-390 / tablet-820 / desktop-1440 + N2)')
  } finally {
    try {
      ws?.close()
    } catch {
      // ignore
    }
    // Wait for Chrome to exit before removing its profile: removing it while
    // Chrome (or a child it left behind) still writes failed the build-server
    // gate with ENOTEMPTY. Cleanup failures must not fail the test.
    const exitDone = new Promise((resolveExit) => {
      if (!proc || proc.exitCode !== null) return resolveExit()
      proc.once('exit', resolveExit)
      setTimeout(resolveExit, 2000)
    })
    try {
      proc?.kill('SIGKILL')
    } catch {
      // ignore
    }
    await exitDone
    if (appServer) {
      await new Promise((r) => appServer.close(() => r()))
    }
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
    } catch {
      // ignore
    }
  }
}

async function runR38BrowserChecks(bin) {
  const cacheBase = join(webDir, 'node_modules', '.cache', 'exited-r38-test')
  mkdirSync(cacheBase, { recursive: true })
  const buildOutDir = await appDist()
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const nowSec = Math.floor(Date.now() / 1000)
  const sessDefault = '5555555555555555'
  const sessPane = '4444444444444444'
  const exitedInstSole = 'inst_exited_r38'
  const exitedInstStandalone = 'inst_standalone_r38'

  let mode = 'r38_sole_exited'
  let exitedDelayMs = 0
  const convoRequests = []

  const makeSessions = () => {
    if (mode === 'r38_sole_exited') {
      return [
        {
          id: sessPane,
          host_id: 1,
          host_name: 'devbox',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'work',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'work',
          meta: {
            t: 'herdr',
            session: 'work',
            version: '0.9.5',
            waiting: 0,
            workspaces: [
              {
                id: 'w1',
                label: 'work-ws',
                number: 1,
                agents: [
                  {
                    pane_id: 'w1:p1',
                    instance_id: exitedInstSole,
                    agent: 'claude',
                    status: 'idle',
                    title: 'Old Crashed Run',
                    cwd: '/home/dev/sample-project',
                    session: 'sid-old',
                    since: (nowSec - 60) * 1000,
                    round: 1,
                    exited: true,
                    exit_code: 1,
                    exit_abnormal: true,
                    failed: 'exit_code:1',
                  },
                ],
              },
            ],
          },
        },
      ]
    }
    if (mode === 'r38_live_plus_exited') {
      return [
        {
          id: sessPane,
          host_id: 1,
          host_name: 'devbox',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'work',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'work',
          meta: {
            t: 'herdr',
            session: 'work',
            version: '0.9.5',
            waiting: 0,
            workspaces: [
              {
                id: 'w1',
                label: 'work-ws',
                number: 1,
                agents: [
                  {
                    pane_id: 'w1:p1',
                    instance_id: 'inst_live_r38',
                    agent: 'claude',
                    status: 'idle',
                    title: 'Fresh Live Replacement',
                    cwd: '/home/dev/sample-project',
                    session: 'sid-new',
                    since: (nowSec - 5) * 1000,
                    round: 1,
                  },
                  {
                    pane_id: 'w1:p1',
                    instance_id: exitedInstSole,
                    agent: 'claude',
                    status: 'idle',
                    title: 'Old Crashed Run',
                    cwd: '/home/dev/sample-project',
                    session: 'sid-old',
                    since: (nowSec - 60) * 1000,
                    round: 1,
                    exited: true,
                    exit_code: 1,
                    exit_abnormal: true,
                    failed: 'exit_code:1',
                  },
                ],
              },
            ],
          },
        },
      ]
    }
    if (mode === 'r17_split_before' || mode === 'r17_split_after') {
      const paneAgents =
        mode === 'r17_split_before'
          ? [
              {
                pane_id: 'w1:p1',
                instance_id: exitedInstSole,
                agent: 'claude',
                status: 'idle',
                title: 'Old Crashed Run',
                cwd: '/home/dev/sample-project',
                session: 'sid-old',
                since: (nowSec - 60) * 1000,
                round: 1,
                exited: true,
                exit_code: 1,
                exit_abnormal: true,
                failed: 'exit_code:1',
              },
            ]
          : [
              {
                pane_id: 'w1:p1',
                instance_id: 'inst_live_r17',
                agent: 'claude',
                status: 'idle',
                title: 'Fresh Live Replacement',
                cwd: '/home/dev/sample-project',
                session: 'sid-new-b',
                since: (nowSec - 5) * 1000,
                round: 1,
              },
            ]
      return [
        {
          id: sessDefault,
          host_id: 1,
          host_name: 'devbox',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'default',
          created_at: nowSec - 400,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'default',
          meta: {
            t: 'herdr',
            session: 'default',
            version: '0.9.5',
            waiting: 0,
            workspaces: [
              {
                id: 'w1',
                label: 'main-ws',
                number: 1,
                agents: [
                  {
                    pane_id: 'w1:p1',
                    agent: 'claude',
                    status: 'idle',
                    title: 'First Default Agent',
                    cwd: '/home/dev/sample-project',
                    session: 'sid-first-1',
                    since: (nowSec - 100) * 1000,
                    round: 1,
                  },
                ],
              },
            ],
          },
        },
        {
          id: sessPane,
          host_id: 1,
          host_name: 'devbox',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'work',
          created_at: nowSec - 300,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'work',
          meta: {
            t: 'herdr',
            session: 'work',
            version: '0.9.5',
            waiting: 0,
            workspaces: [
              {
                id: 'w1',
                label: 'work-ws',
                number: 1,
                agents: paneAgents,
              },
            ],
          },
        },
      ]
    }
    return [
      {
        id: sessDefault,
        host_id: 1,
        host_name: 'devbox',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'default',
        created_at: nowSec - 400,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'default',
        meta: {
          t: 'herdr',
          session: 'default',
          version: '0.9.5',
          waiting: 0,
          workspaces: [
            {
              id: 'w1',
              label: 'main-ws',
              number: 1,
              agents: [
                {
                  pane_id: 'w1:p1',
                  agent: 'claude',
                  status: 'idle',
                  title: 'First Default Agent',
                  cwd: '/home/dev/sample-project',
                  session: 'sid-first-1',
                  since: (nowSec - 100) * 1000,
                  round: 1,
                },
              ],
            },
          ],
        },
      },
    ]
  }

  const makeExitedAgents = () => {
    if (mode !== 'r38_slow_standalone') return { enabled: true, agents: [] }
    return {
      enabled: true,
      agents: [
        {
          host_id: 1,
          host_name: 'devbox',
          backend: 'tmux',
          mux_session: 'dev',
          session_id: '$1',
          workspace_id: '@1',
          workspace_label: 'main',
          agent: {
            pane_id: '%9',
            instance_id: exitedInstStandalone,
            agent: 'codex',
            status: 'idle',
            title: 'Delayed Standalone Crash',
            cwd: '/home/dev/sample-project',
            session: 'cx-r38',
            since: (nowSec - 30) * 1000,
            round: 1,
            exited: true,
            exit_code: 2,
            exit_abnormal: true,
            failed: 'exit_code:2',
          },
        },
      ],
    }
  }

  const sendJson = (res, obj, status = 200) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', Connection: 'close' })
    res.end(JSON.stringify(obj))
  }

  let appServer = null
  let proc = null
  let ws = null
  try {
    const resolvedDist = resolve(buildOutDir)
    const indexHtml = readFileSync(join(resolvedDist, 'index.html'))
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      if (p === '/__test_blank') {
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
        res.end('<!doctype html><meta charset="utf-8"><title>blank</title>')
        return
      }
      if (p.startsWith('/api/')) {
        if (p === '/api/exited-agents') {
          const payload = makeExitedAgents()
          if (exitedDelayMs > 0) {
            setTimeout(() => sendJson(res, payload), exitedDelayMs)
            return
          }
          return sendJson(res, payload)
        }
        if (p === '/api/exited-agents/seen' || p === '/api/exited-agents/unread') {
          return sendJson(res, { seen: true, unread: true })
        }
        if (p === '/api/bootstrap') {
          return sendJson(res, {
            version: 'v0.2.0-test',
            commit: 'test',
            setup_needed: false,
            exited_agents: true,
            user: { id: 1, username: 'dev', display_name: 'Dev', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false },
            recordings: false,
            local_login: 'all',
            default_language: 'en',
          })
        }
        if (p === '/api/me') {
          return sendJson(res, { id: 1, username: 'dev', display_name: 'Dev', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false })
        }
        if (p === '/api/prefs') return sendJson(res, {})
        if (p === '/api/hosts') {
          return sendJson(res, [{ id: 1, name: 'devbox', address: '127.0.0.1', port: 22, username: 'dev', auth: 'key', host_key_trusted: true }])
        }
        if (p === '/api/sessions') return sendJson(res, makeSessions())
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
        if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
        if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
        const convoM = /^\/api\/sessions\/([^/]+)\/conversation$/.exec(p)
        if (convoM) {
          const sid = convoM[1]
          convoRequests.push({ sid, pane: url.searchParams.get('pane') || '' })
          const label = sid === sessPane ? 'Hello from fresh live replacement' : 'Hello from default'
          return sendJson(res, {
            available: true,
            bind: { agent: 'claude', session: `sid-${sid}`, cwd: '/home/dev/sample-project', pid: 4100, start: 100, pane: 'w1:p1', title: label },
            entries: [
              { id: 'u-1', seq: 1, role: 'user', ts: '2026-12-15T07:00:00Z', parts: [{ kind: 'text', text: `Prompt in ${sid}` }] },
              { id: 'a-2', seq: 2, role: 'assistant', ts: '2026-12-15T07:00:05Z', parts: [{ kind: 'text', text: label }] },
            ],
            gen: 1,
            rev: 1,
            older: false,
          })
        }
        return sendJson(res, {})
      }
      const rel = p === '/' ? 'index.html' : decodeURIComponent(p).replace(/^\/+/, '')
      const abs = resolve(resolvedDist, rel)
      if (abs.startsWith(resolvedDist + '/') && existsSync(abs) && statSync(abs).isFile()) {
        res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs).toLowerCase()] || 'application/octet-stream' })
        res.end(readFileSync(abs))
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(indexHtml)
    })
    await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
    const baseUrl = `http://127.0.0.1:${appServer.address().port}`

    proc = spawn(
      bin,
      ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${chromeUserDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
      { stdio: ['ignore', 'pipe', 'pipe'] },
    )
    let stderr = ''
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timeout: ${stderr}`)), 60000)
      proc.stderr.on('data', (d) => {
        stderr = (stderr + d.toString()).slice(-4096)
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          resolveWs(m[1])
        }
      })
      proc.on('exit', (code, sig) => {
        clearTimeout(timer)
        rejectWs(new Error(`Chromium exited early (${code}/${sig}): ${stderr}`))
      })
    })
    const cdpPort = new URL(wsUrl).port
    const target = await waitPageTarget(cdpPort)
    ws = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (e) => rej(new Error(`CDP open error: ${e?.message}`)), { once: true })
    })
    let cid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data))
      if (msg.id && pend.has(msg.id)) {
        const { res, rej } = pend.get(msg.id)
        pend.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message || JSON.stringify(msg.error)))
        else res(msg.result)
      }
    })
    const send = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = cid++
        pend.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expr) => {
      const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) throw new Error(`eval error: ${JSON.stringify(r.exceptionDetails)}`)
      return r.result?.value
    }
    const waitFor = async (expr, label, timeoutMs = 15000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 80))
      }
      const diag = await evalJson(`JSON.stringify({ href: location.href, text: (document.body?.innerText || '').slice(0, 600) })`)
      throw new Error(`Timed out waiting for ${label}: ${diag}`)
    }
    await send('Network.enable')
    await send('Page.enable')
    await send('Runtime.enable')
    await send('Emulation.setFocusEmulationEnabled', { enabled: true })

    // R3-8a (tablet-820 & desktop-1440): selecting a sole exited record in pane w1:p1
    // MUST NOT be hijacked when a new live agent starts in the same pane w1:p1!
    for (const [vw, vh, label] of [
      [820, 1180, 'tablet-820'],
      [1440, 900, 'desktop-1440'],
    ]) {
      mode = 'r38_sole_exited'
      exitedDelayMs = 0
      convoRequests.length = 0
      await send('Emulation.setDeviceMetricsOverride', { width: vw, height: vh, deviceScaleFactor: 1, mobile: false })
      await send('Page.navigate', { url: 'about:blank' })
      await new Promise((r) => setTimeout(r, 80))
      await send('Page.navigate', { url: `${baseUrl}/__test_blank` })
      await waitFor(`document.readyState === 'complete'`, `${label} r38a origin`)
      await evalJson(`localStorage.clear(); sessionStorage.clear()`)

      await send('Page.navigate', { url: `${baseUrl}/agents` })
      await waitFor(
        `!!document.querySelector('[data-group="convo.group.exited"]') || (document.body?.innerText || '').includes('Old Crashed Run') || !!document.querySelector('[aria-label="Open the list"]') || [...document.querySelectorAll('button')].some((b) => (b.textContent || '').includes('Open the list'))`,
        `${label} r38a agents booted`,
      )
      await evalJson(`(() => {
        if (!document.querySelector('[data-group="convo.group.exited"]') && !(document.body?.innerText || '').includes('Old Crashed Run')) {
          const btn = document.querySelector('[aria-label="Open the list"]') || [...document.querySelectorAll('button')].find((b) => (b.textContent || '').includes('Open the list'));
          if (btn) btn.click();
          else window.dispatchEvent(new CustomEvent('corral:wb-side-drawer'));
        }
      })()`)
      await waitFor(
        `(document.body?.innerText || '').includes('Old Crashed Run') || !!document.querySelector('[data-group="convo.group.exited"]')`,
        `${label} r38a sole exited loaded`,
      )
      // Exited group is collapsed by default; expand it if needed before clicking the sole exited row.
      await evalJson(`(() => {
        if (!(document.body?.innerText || '').includes('Old Crashed Run')) {
          const head = document.querySelector('[data-group="convo.group.exited"] .convo-list-head.is-collapsed');
          if (head) head.click();
        }
      })()`)
      await waitFor(`(document.body?.innerText || '').includes('Old Crashed Run')`, `${label} r38a sole exited visible`)
      // Click the sole exited row in the sidebar to open it as a tab, then verify it shows the exited view.
      await evalJson(`(() => {
        const el = [...document.querySelectorAll('button, [role="button"], li, a')].find((n) => !n.closest('.term-tabs') && (n.textContent || '').includes('Old Crashed Run'));
        if (el) el.click();
      })()`)
      await waitFor(
        `location.href.includes('inst=' + ${JSON.stringify(exitedInstSole)}) && ((document.body?.innerText || '').includes('Exited abnormally (code 1)') || (document.body?.innerText || '').includes('This agent has exited'))`,
        `${label} r38a exited view shown`,
      )

      // Now a new live agent starts in the EXACT same pane w1:p1!
      mode = 'r38_live_plus_exited'
      convoRequests.length = 0
      // Nudge the shared sessions poller via window focus + open drawer if sidebar is undocked so the new live row renders.
      await evalJson(`(() => {
        window.dispatchEvent(new Event('focus'));
        if (!document.querySelector('.convo-side')) {
          window.dispatchEvent(new CustomEvent('corral:wb-side-drawer'));
        }
      })()`)
      await waitFor(`(document.body?.innerText || '').includes('Fresh Live Replacement')`, `${label} r38a new live agent polled`)
      await new Promise((r) => setTimeout(r, 400))

      const stAfter = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
      assert.ok(
        !stAfter.text.includes('Hello from fresh live replacement'),
        `[${label}] R3-8a: selection of sole exited row was overwritten by new live agent in same pane! href=${stAfter.href}`,
      )
      assert.equal(
        convoRequests.filter((r) => r.sid === sessPane).length,
        0,
        `[${label}] R3-8a: must NOT fetch live conversation when exited record is selected; convoRequests=${JSON.stringify(convoRequests)}`,
      )
      assert.ok(
        stAfter.href.includes(`inst=${exitedInstSole}`),
        `[${label}] R3-8a: URL must retain inst=${exitedInstSole}, got ${stAfter.href}`,
      )
    }

    // R3-8b (phone-390, tablet-820, desktop-1440): direct link to a standalone exited
    // record when /api/exited-agents resolves slower than /api/sessions MUST wait for
    // /api/exited-agents instead of falling back to entries[0] (First Default Agent).
    for (const [vw, vh, label] of [
      [390, 844, 'phone-390'],
      [820, 1180, 'tablet-820'],
      [1440, 900, 'desktop-1440'],
    ]) {
      mode = 'r38_slow_standalone'
      exitedDelayMs = 900
      convoRequests.length = 0
      await send('Emulation.setDeviceMetricsOverride', { width: vw, height: vh, deviceScaleFactor: 1, mobile: vw <= 500 })
      await send('Page.navigate', { url: 'about:blank' })
      await new Promise((r) => setTimeout(r, 80))
      await send('Page.navigate', { url: `${baseUrl}/__test_blank` })
      await waitFor(`document.readyState === 'complete'`, `${label} r38b origin`)
      await evalJson(`localStorage.clear(); sessionStorage.clear()`)

      const targetUrl = `${baseUrl}/agents?s=${encodeURIComponent(`exited:1:${exitedInstStandalone}`)}&inst=${encodeURIComponent(exitedInstStandalone)}`
      await send('Page.navigate', { url: targetUrl })
      await waitFor(
        `(document.body?.innerText || '').includes('Delayed Standalone Crash') || (document.body?.innerText || '').includes('Hello from default')`,
        `${label} r38b direct exited link resolved`,
      )
      const stDirect = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
      assert.ok(
        stDirect.text.includes('Delayed Standalone Crash') && !stDirect.text.includes('Hello from default'),
        `[${label}] R3-8b: direct link to standalone exited record fell back to default live agent while /api/exited-agents was slow! href=${stDirect.href} text=${stDirect.text.slice(0, 300)}`,
      )
      assert.equal(
        convoRequests.filter((r) => r.sid === sessDefault).length,
        0,
        `[${label}] R3-8b: must NOT fetch default live session conversation while waiting for /api/exited-agents! convoRequests=${JSON.stringify(convoRequests)}`,
      )
    }

    // Review #17 (desktop-1440): non-focused split group showing exited instance A
    // MUST NOT hijack to live instance B in the same pane when A is evicted/expired
    // while focus remains in group 1; group 2 must show the ended state instead.
    {
      mode = 'r17_split_before'
      exitedDelayMs = 0
      convoRequests.length = 0
      await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
      await send('Page.navigate', { url: 'about:blank' })
      await new Promise((r) => setTimeout(r, 80))
      await send('Page.navigate', { url: `${baseUrl}/__test_blank` })
      await waitFor(`document.readyState === 'complete'`, 'r17 origin')
      await evalJson(`(() => {
        localStorage.clear();
        sessionStorage.clear();
        const ws = {
          v: 2,
          user: 1,
          groups: [
            {
              id: 'g-1',
              front: 't-1',
              tabs: [{ id: 't-1', key: '1|default|w1:p1', s: '${sessDefault}', pane: 'w1:p1', title: 'First Default Agent' }],
            },
            {
              id: 'g-2',
              front: 't-2',
              tabs: [{ id: 't-2', key: 'exited-row|1|work|w1:p1|${exitedInstSole}', s: '${sessPane}', pane: 'w1:p1', title: 'Old Crashed Run' }],
            },
          ],
          focusedGroupId: 'g-1',
          direction: 'row',
          ratioRow: 50,
          ratioCol: 50,
        };
        localStorage.setItem('corral.u.1.agentTabs', JSON.stringify(ws));
      })()`)
      await send('Page.navigate', { url: `${baseUrl}/agents` })
      await waitFor(
        `(document.body?.innerText || '').includes('Hello from default') && ((document.body?.innerText || '').includes('Exited abnormally (code 1)') || (document.body?.innerText || '').includes('This agent has exited'))`,
        'r17 split groups loaded with group 1 live and group 2 exited A',
      )

      // Now exited instance A is evicted and live instance B starts in the exact same pane w1:p1.
      mode = 'r17_split_after'
      convoRequests.length = 0
      await evalJson(`window.dispatchEvent(new Event('focus'))`)
      await waitFor(`(document.body?.innerText || '').includes('Fresh Live Replacement')`, 'r17 live B appeared in sidebar')
      await new Promise((r) => setTimeout(r, 500))

      const stR17 = await evalJson(`({ href: location.href, text: document.body?.innerText || '' })`)
      assert.equal(
        convoRequests.filter((r) => r.sid === sessPane).length,
        0,
        `Review #17: non-focused split group 2 must NOT request conversation for replacement live instance B! convoRequests=${JSON.stringify(convoRequests)}`,
      )
      assert.ok(
        !stR17.text.includes('Hello from fresh live replacement'),
        `Review #17: non-focused split group 2 displayed live instance B content after exited instance A was evicted! text=${stR17.text.slice(0, 600)}`,
      )
      assert.ok(
        stR17.text.includes('The agent in this tab has ended.') || stR17.text.includes('This agent has ended') || stR17.text.includes('已结束'),
        `Review #17: non-focused split group 2 must show ended state after exited instance A disappeared! text=${stR17.text.slice(0, 600)}`,
      )
    }

    console.log('alma2 exited R3-8 + R17 browser checks: passed (phone-390 / tablet-820 / desktop-1440)')
  } finally {
    try {
      ws?.close()
    } catch {
      // ignore
    }
    const exitDone = new Promise((resolveExit) => {
      if (!proc || proc.exitCode !== null) return resolveExit()
      proc.once('exit', resolveExit)
      setTimeout(resolveExit, 2000)
    })
    try {
      proc?.kill('SIGKILL')
    } catch {
      // ignore
    }
    await exitDone
    if (appServer) {
      await new Promise((r) => appServer.close(() => r()))
    }
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
    } catch {
      // ignore
    }
  }
}

function transpile(relPath, stubs = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  let out = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return 'data:text/javascript;base64,' + Buffer.from(out).toString('base64')
}

async function main() {
  const interruptMod = await import(transpile('../src/terminal/interruptDraft.ts'))
  const sideStateMod = await import(transpile('../src/terminal/sideState.ts'))
  const agentOrderMod = await import(transpile('../src/terminal/agentOrder.ts'))

  const { classifyConvoExit, isExitedTurn } = interruptMod
  const { reconcileAgentStatus } = sideStateMod
  const { todoReasonOf, buildAgentGroups } = agentOrderMod

  // 1. classifyConvoExit: normal exit (/exit, Goodbye!) vs abnormal exit (exit code, signal, crash).
  assert.deepEqual(
    classifyConvoExit([{ seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: '/exit' }] }]),
    { exited: true, abnormal: false, at: Date.parse('2026-12-14T10:00:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 2, role: 'note', ts: '2026-12-14T10:01:00Z', parts: [{ kind: 'text', text: 'Goodbye!' }] }]),
    { exited: true, abnormal: false, at: Date.parse('2026-12-14T10:01:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 3, role: 'note', ts: '2026-12-14T10:02:00Z', parts: [{ kind: 'text', text: 'Process exited with code 137' }] }]),
    { exited: true, abnormal: true, reason: 'exit_code:137', at: Date.parse('2026-12-14T10:02:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 4, role: 'note', ts: '2026-12-14T10:03:00Z', parts: [{ kind: 'text', text: 'Killed by signal SIGKILL' }] }]),
    { exited: true, abnormal: true, reason: 'exit_signal:SIGKILL', at: Date.parse('2026-12-14T10:03:00Z') },
  )
  assert.equal(isExitedTurn([{ seq: 5, role: 'assistant', parts: [{ kind: 'text', text: 'All done' }] }]), false)

  // 2. reconcileAgentStatus: normal exit leaves Needs you immediately; explicitly marked-unread
  //    normal exit re-enters Needs you; abnormal exit stays in Needs you until seen.
  const normalRec = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 1000,
    herdrExited: true,
    herdrExitAbnormal: false,
  })
  assert.equal(normalRec.sideStatus, 'idle')
  assert.equal(normalRec.exited, true)
  assert.equal(normalRec.exitAbnormal, false)

  const normalUnreadRec = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 1000,
    herdrExited: true,
    herdrExitAbnormal: false,
  })
  assert.equal(normalUnreadRec.sideStatus, 'done')
  assert.equal(normalUnreadRec.exited, true)
  assert.equal(normalUnreadRec.exitAbnormal, false)

  const abnUnseen = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 2000,
    herdrExited: true,
    herdrExitAbnormal: true,
  })
  assert.equal(abnUnseen.sideStatus, 'done')
  assert.equal(abnUnseen.exited, true)
  assert.equal(abnUnseen.exitAbnormal, true)

  const abnSeen = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 2000,
    herdrExited: true,
    herdrExitAbnormal: true,
  })
  assert.equal(abnSeen.sideStatus, 'idle')
  assert.equal(abnSeen.exited, true)
  assert.equal(abnSeen.exitAbnormal, true)

  // 3. todoReasonOf & buildAgentGroups:
  //    - normal exited agent -> dedicated default-collapsed exited group (NOT in Needs you or idle)
  //    - unseen abnormal exited agent -> Needs you (todo) with Error tag
  //    - seen abnormal exited agent -> dedicated default-collapsed exited group (leaves Needs you)
  const normalRow = {
    key: 's1:p1', title: 'Normal exit', where: 'proj', status: 'idle', liveStatus: 'idle',
    exited: true, exitAbnormal: false, since: 1000, current: false, onPick: () => {},
  }
  const abnUnseenRow = {
    key: 's1:p2', title: 'Crashed agent', where: 'proj', status: 'done', liveStatus: 'done',
    exited: true, exitAbnormal: true, failed: 'exit_code:1', since: 2000, current: false, onPick: () => {},
  }
  const abnSeenRow = {
    key: 's1:p3', title: 'Viewed crash', where: 'proj', status: 'idle', liveStatus: 'idle',
    exited: true, exitAbnormal: true, since: 3000, current: false, onPick: () => {},
  }

  assert.deepEqual(todoReasonOf(abnUnseenRow), { key: 'convo.reason.error', tone: 'failed' })
  assert.equal(todoReasonOf(normalRow), null)
  assert.equal(todoReasonOf(abnSeenRow), null)

  const groups = buildAgentGroups([normalRow, abnUnseenRow, abnSeenRow], { group: 'status', sort: 'recent' })
  const todo = groups.find((g) => g.kind === 'todo')
  const idle = groups.find((g) => g.kind === 'idle')
  const exited = groups.find((g) => g.kind === 'exited')
  assert.deepEqual(todo?.rows.map((r) => r.key), ['s1:p2'])
  assert.equal(idle, undefined)
  assert.equal(exited?.id, 'convo.group.exited')
  assert.equal(exited?.defaultCollapsed, true)
  assert.deepEqual(exited?.rows.map((r) => r.key).sort(), ['s1:p1', 's1:p3'])

  // 4. Review #3: Opening a backend abnormal exit MUST keep viewStatus='done'
  //    until POST .../seen transitions backend status to 'idle', so /seen is
  //    actually sent and Error does not reappear upon switching away.
  const abnViewingBeforeSeen = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrExited: true,
    herdrExitAbnormal: true,
    abnormalExitSeen: false,
    convoLive: false,
  })
  assert.equal(abnViewingBeforeSeen.viewStatus, 'done')
  assert.equal(abnViewingBeforeSeen.sideStatus, 'done')

  const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
  assert.match(
    agentsChatSrc,
    /const exitedAgentsOn = !!sessionCtx\.boot\?\.exited_agents/,
    'AgentsChat must gate exited-agent list behavior behind boot.exited_agents',
  )
  assert.match(
    agentsChatSrc,
    /exited:\s*exitedAgentsOn\s*\?\s*\(rec\.exited \|\| undefined\)\s*:\s*undefined/,
    'AgentsChat must omit exited row badges when boot.exited_agents is off',
  )
  assert.match(
    agentsChatSrc,
    /abnormalExitSeen:\s*exitedAgentsOn\s*\?\s*\(!row\.a\.exited\s*\?\s*true\s*:\s*row\.a\.status === 'idle'\)\s*:\s*undefined/,
    'AgentsChat must gate abnormalExitSeen behind exitedAgentsOn and not flip viewStatus before /seen fires',
  )
  assert.match(
    agentsChatSrc,
    /const exitedAbnormalDone = exitedAgentsOn && !!\(row\?\.a\.exited && row\.a\.exit_abnormal && row\.a\.status === 'done'\)/,
    'AgentsChat must gate exitedAbnormalDone behind exitedAgentsOn',
  )
  assert.match(
    agentsChatSrc,
    /instance_id:\s*instanceId/,
    'AgentsChat must send instance_id with /seen requests',
  )
  assert.match(
    agentsChatSrc,
    /\/api\/exited-agents\/seen/,
    'AgentsChat must support /api/exited-agents/seen for standalone exited rows',
  )
  assert.match(
    agentsChatSrc,
    /\/api\/exited-agents\/unread/,
    'AgentsChat must support /api/exited-agents/unread for standalone exited rows',
  )

  // Review #3: agents.ts must deduplicate by composite (host_id, instance_id), not bare instance_id.
  const agentsSrc = readFileSync(new URL('../src/terminal/agents.ts', import.meta.url), 'utf8')
  assert.match(
    agentsSrc,
    /seenInstances\.add\(`\$\{s\.host_id\}\|\$\{a\.instance_id\}`\)/,
    'agents.ts must key seenInstances by host_id|instance_id (#3)',
  )
  assert.match(
    agentsSrc,
    /const dedupKey = `\$\{item\.host_id\}\|\$\{instId\}`/,
    'agents.ts must deduplicate standaloneExited by host_id|instance_id (#3)',
  )

  // Review #6: /unread requests must carry round so server can validate and advance round.
  assert.match(
    agentsChatSrc,
    /round:\s*r\.a\.round\s*\?\?\s*0/,
    'AgentsChat must send round with /unread requests (#6)',
  )

  // Review #23 & Round 6 N2: when exitedAgentsOn is true, picked resolution matches exact pick.key
  // and pick.inst before falling back to session+pane; when exitedAgentsOn is false, it restores the
  // baseline lookup order (Corral session ID first, so renamed tmux sessions aren't hijacked by name reuse).
  assert.match(
    agentsChatSrc,
    /const picked = pick\s*\?\s*\(exitedAgentsOn && pick\.key \? entries\.find\(\(e\) => e\.key === pick\.key\) : undefined\)/,
    'AgentsChat must gate pick.key-first resolution behind exitedAgentsOn (#23, N2)',
  )
  const i18nStubUrl = 'data:text/javascript;base64,' + Buffer.from('export const t = (k) => k\n').toString('base64')
  const sessionNameMod = await import(transpile('../src/terminal/sessionName.ts', { '../i18n': i18nStubUrl }))
  const agentsChatAst = ts.createSourceFile('AgentsChat.tsx', agentsChatSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
  const topDecl = (name) => {
    for (const st of agentsChatAst.statements) {
      if (ts.isFunctionDeclaration(st) && st.name?.text === name) return st.getText(agentsChatAst)
      if (ts.isVariableStatement(st)) {
        for (const d of st.declarationList.declarations) {
          if (ts.isIdentifier(d.name) && d.name.text === name) return `const ${name} = ${d.initializer.getText(agentsChatAst)}`
        }
      }
    }
    throw new Error(`missing top-level declaration ${name} in AgentsChat.tsx`)
  }
  const urlHelpersJs = ts.transpileModule(
    [topDecl('instFromKey'), topDecl('entryInst'), topDecl('chatAddress'), topDecl('readPick')].join('\n'),
    { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
  ).outputText
  const makeUrlHelpers = (search) =>
    new Function('env', `with (env) {\n${urlHelpersJs}\nreturn { instFromKey, entryInst, chatAddress, readPick }\n}`)({
      ...sessionNameMod,
      isExitedAgentsEnabled: () => true,
      location: { search },
      LAST: 'corral.last',
      local: { get: () => null },
    })
  const { chatAddress: realChatAddress, readPick: realReadPick } = makeUrlHelpers('?s=exited%3A1%3Ainst_abc&inst=inst_abc')
  const exitedUrl = realChatAddress({ s: 'exited:1:inst_abc', key: 'exited-inst|1|inst_abc' }, true)
  assert.equal(new URL(exitedUrl, 'https://corral.local').searchParams.get('inst'), 'inst_abc', 'AgentsChat chatAddress must include inst query param for exited rows (#23)')
  const exitedUrlOff = realChatAddress({ s: 'exited:1:inst_abc', key: 'exited-inst|1|inst_abc' }, false)
  assert.equal(new URL(exitedUrlOff, 'https://corral.local').searchParams.get('inst'), null, 'AgentsChat chatAddress must omit inst when exitedAgentsOn is false (#23)')
  const parsedExitedPick = realReadPick('last', true)
  assert.equal(parsedExitedPick?.s, 'exited:1:inst_abc', 'AgentsChat readPick must accept standalone exited session IDs across refresh (#23)')
  assert.equal(parsedExitedPick?.inst, 'inst_abc', 'AgentsChat readPick must preserve inst for exited rows when enabled (#23)')
  const parsedExitedPickOff = realReadPick('last', false)
  assert.equal(parsedExitedPickOff?.inst, undefined, 'AgentsChat readPick must strip inst when exited_agents is disabled (#23)')
  assert.match(
    agentsChatSrc,
    /const isExitedRow = isStandaloneExited \|\| \(exitedAgentsOn && !!cur\.row\?\.a\.exited\)/,
    'AgentsChat must treat both standalone and historical exited rows as exited (#23)',
  )
  assert.match(
    agentsChatSrc,
    /if \(e\.s\.standalone_exited \|\| e\.row\?\.a\.exited\) return null/,
    'AgentsChat forkOf must return null for exited rows (#23)',
  )
  assert.match(
    agentsChatSrc,
    /!isExitedRow && convo\.bind\?\.agent === 'claude' && convo\.bind\.session/,
    'AgentsChat must disable onRewindAt for exited rows (#23)',
  )

  // Review #24: all exited rows must disable useConversation, clear stale entries/bind,
  // skip keptConvoState overlay, and skip mobile prefetch.
  assert.match(
    agentsChatSrc,
    /useConversation\(isExitedRow \? '' : sid, active && !isExitedRow, isExitedRow \? undefined : cur\.pane/,
    'AgentsChat must disable useConversation for all exited rows (#23/#24)',
  )
  assert.match(
    agentsChatSrc,
    /status: 'none' as const, failing: false, entries: \[\], bind: undefined/,
    'AgentsChat must clear stale entries and bind when viewing an exited row (#24)',
  )
  assert.match(
    agentsChatSrc,
    /!r\.lost && !r\.a\.exited && !e\.s\.standalone_exited && \(r\.status === 'blocked' \|\| r\.status === 'done'\)/,
    'AgentsChat mobile prefetch must skip exited and standalone exited rows (#24)',
  )
  assert.match(
    agentsChatSrc,
    /\(exitedAbnormalDone \|\| exitedRowDone\) && !convo\.failing && \(convo\.status === 'none' \|\| convo\.status === 'ready'\)/,
    'AgentsChat must not auto-mark live exited rows seen when conversation fetch failed (#24)',
  )

  // Review N15: /api/exited-agents must be decoupled from /api/sessions (no Promise.all)
  // and skipped when CORRAL_EXITED_AGENTS is off.
  assert.doesNotMatch(
    agentsSrc,
    /Promise\.all\(\[\s*api<SessionInfo\[\]>\('GET', '\/api\/sessions'/,
    'agents.ts must not couple /api/sessions with /api/exited-agents via Promise.all (N15)',
  )
  assert.match(
    agentsSrc,
    /if \(!exitedAgentsEnabledFlag\) return/,
    'agents.ts must skip /api/exited-agents when disabled via bootstrap (N15)',
  )
  const appSrc = readFileSync(new URL('../src/app.tsx', import.meta.url), 'utf8')
  assert.match(
    appSrc,
    /setExitedAgentsEnabled\(!!b\.exited_agents\)/,
    'app.tsx must propagate bootstrap exited_agents flag to agents.ts (N15)',
  )

  // Round 5 F1: historical exited keys use collision-free prefixes (exited-row| / exited-inst|)
  // and instFromKey is gated by exitedAgentsOn, never misparsing normal sessions named 'exited' or 'inst'.
  assert.match(agentsSrc, /key = `exited-row\|\$\{baseKey\}\|/, 'agents.ts must prefix co-located exited keys with exited-row| (F1)')
  assert.match(agentsSrc, /const key = `exited-inst\|\$\{item\.host_id\}\|\$\{instId\}`/, 'agents.ts must prefix standalone exited keys with exited-inst| (F1)')
  assert.match(agentsChatSrc, /const instFromKey = \(key\?: string, enabled = isExitedAgentsEnabled\(\)\): string \| undefined => \{\s*if \(!enabled \|\| !key\) return undefined\s*const m1 = \/\^exited-row\\\|\.\+\\\|\(\[\^\|\]\+\)\$\/\.exec\(key\)/, 'AgentsChat instFromKey must be flag-gated and match only exited-row|/exited-inst| prefixes (F1)')
  const testInstFromKey = (key, enabled) => {
    if (!enabled || !key) return undefined
    const m1 = /^exited-row\|.+\|([^|]+)$/.exec(key)
    if (m1) return m1[1]
    const m2 = /^exited-inst\|\d+\|([^|]+)$/.exec(key)
    if (m2) return m2[1]
    return undefined
  }
  for (const liveKey of ['1|exited|w1:p1', '1|inst|w1:p1', '1|exited-row|w1:p1', '1|exited-inst|w1:p1', '1||w1:p1']) {
    assert.equal(testInstFromKey(liveKey, false), undefined, `F1 OFF must not parse live key ${liveKey}`)
    assert.equal(testInstFromKey(liveKey, true), undefined, `F1 ON must not parse live key ${liveKey}`)
  }
  assert.equal(testInstFromKey('exited-row|1|exited|w1:p1|inst_abc', false), undefined, 'F1 OFF must ignore exited-row key')
  assert.equal(testInstFromKey('exited-row|1|exited|w1:p1|inst_abc', true), 'inst_abc', 'F1 ON must parse exited-row key')
  assert.equal(testInstFromKey('exited-inst|1|inst_xyz', false), undefined, 'F1 OFF must ignore exited-inst key')
  assert.equal(testInstFromKey('exited-inst|1|inst_xyz', true), 'inst_xyz', 'F1 ON must parse exited-inst key')

  // Round 5 F7: /seen and /unread payloads must omit instance_id and round when flag is OFF.
  assert.match(
    agentsChatSrc,
    /exitedAgentsOn \? \{ round, session, instance_id: instanceId \} : \{ round, session \}/,
    'AgentsChat /seen must omit instance_id when exited_agents is off (F7)',
  )
  assert.match(
    agentsChatSrc,
    /exitedAgentsOn \? \{ session: r\.a\.session \|\| '', instance_id: r\.a\.instance_id \|\| '', round: r\.a\.round \?\? 0 \} : \{ session: r\.a\.session \|\| '' \}/,
    'AgentsChat /unread must omit instance_id and round when exited_agents is off (F7)',
  )

  // v9 wrapper UI: 128+N signal hint, explicit launch_failed display, and non-abnormal unknown exit.
  const convoSrc = readFileSync(new URL('../src/terminal/Conversation.tsx', import.meta.url), 'utf8')
  const i18nSrc = readFileSync(new URL('../src/i18n.ts', import.meta.url), 'utf8')
  assert.match(convoSrc, /EXIT_CODE_SIGNAL_NAMES/, 'Conversation.tsx must map 128+N exit codes to signal hints')
  assert.match(convoSrc, /convo\.failed\.exit_code_sig/, 'Conversation.tsx must render 128+N signal hint i18n key')
  assert.match(convoSrc, /kind === 'launch_failed'/, 'Conversation.tsx must render explicit launch_failed')
  assert.match(convoSrc, /kind\.startsWith\('launch_failed:'\)/, 'Conversation.tsx must render launch_failed detail')
  assert.match(convoSrc, /convo\.status\.exitedUnknown/, 'Conversation.tsx must render non-abnormal exit code unknown status')
  for (const key of [
    'convo.failed.exit_code_sig',
    'convo.failed.launch_failed',
    'convo.failed.launch_failed_detail',
    'convo.status.exitedUnknown',
    'agents.exitedUnknownSend',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []
    assert.equal(matches.length, 2, `i18n.ts must define both ZH and EN entries for ${key}`)
  }

  const chromeBin = findChromium()
  if (chromeBin && typeof WebSocket === 'function') {
    await runFlagOffBrowserChecks(chromeBin)
    await runR38BrowserChecks(chromeBin)
  } else {
    console.log('alma2 exited flag-off browser checks: skipped (no headless Chromium or global WebSocket)')
  }

  console.log('alma2 exited agents tests: all passed')
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
