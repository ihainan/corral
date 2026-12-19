// Real headless Chromium E2E regression tests for router.ts & SettingsModalHost
// history stack integrity across BOTH:
//   1. Native Navigation API mode (window.navigation enabled)
//   2. Fallback mode (window.navigation undefined via Page.addScriptToEvaluateOnNewDocument)
//
// Cases verified in both modes:
//   Case 1: Forward from dirty /settings -> /agents (and multi-step history.go(2) -> /keys)
//           - Cancel stays on /settings, preserves dirty draft and forward history
//           - Confirm lands on /agents, and pressing Forward again is a no-op (never loops back)
//   Case 2: /admin/settings#storage modal -> dirty edit -> Back/Forward
//           - 2A: stamped entry (/admin/settings#storage -> /admin/users -> Back -> dirty Forward)
//           - 2B: unmarked pushState + popstate from / -> dirty Back -> Confirm closes modal on /
//                 -> pressing Forward re-enters /admin/settings#storage and reopens modal
//   Case 3: Multi-step history.go(2) across #security, #features, unmarked #storage + dirty Back
//           - Confirm dialog blocks UI switch to #features while open
//           - Cancel keeps URL & UI at #storage with dirty edit intact
//           - Confirm lands cleanly on #features inside open modal
//   Case 4: #security (#base) -> unmarked #features (#old) -> #storage (#draft) dirty Back
//           - Zero history.go(-1)/go(1) ping-pong oscillation; leave guard fires once
//           - Cancel keeps #storage; Confirm lands cleanly on #features

import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { appDist } from './app-dist.mjs'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const CHROMIUM_STARTUP_TIMEOUT_MS = 60000
const WAIT_TIMEOUT_MS = 15000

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

class CDPClient {
  constructor(wsUrl) {
    this.wsUrl = wsUrl
    this.ws = null
    this.nextId = 1
    this.pending = new Map()
    this.errors = []
  }
  async connect() {
    await new Promise((resolveConn, rejectConn) => {
      const ws = new WebSocket(this.wsUrl)
      this.ws = ws
      ws.addEventListener('open', () => resolveConn())
      ws.addEventListener('error', (e) => rejectConn(e))
      ws.addEventListener('message', (ev) => {
        const msg = JSON.parse(String(ev.data))
        if (msg.method === 'Runtime.exceptionThrown') {
          const desc =
            msg.params?.exceptionDetails?.exception?.description ||
            msg.params?.exceptionDetails?.text ||
            'Runtime.exceptionThrown'
          this.errors.push(desc)
          return
        }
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

function sendJson(res, body, status = 200) {
  res.statusCode = status
  res.setHeader('Content-Type', 'application/json; charset=utf-8')
  res.end(JSON.stringify(body))
}

function startAppServer(distDir) {
  const nowSec = Math.floor(Date.now() / 1000)
  const adminMe = {
    id: 1,
    username: 'admin',
    display_name: 'Admin User',
    role: 'admin',
    must_change_password: false,
    mfa_enabled: false,
    mfa_required: false,
  }
  const sysSettings = {
    settings: [
      {
        key: 'recording_days',
        env: 'CORRAL_RECORDING_DAYS',
        group: 'storage',
        type: 'int',
        value: 30,
        default_value: 30,
        min: 1,
        max: 3650,
        source: 'default',
        locked: false,
      },
      {
        key: 'max_sessions_per_user',
        env: 'CORRAL_MAX_SESSIONS_PER_USER',
        group: 'sessions',
        type: 'int',
        value: 20,
        default_value: 20,
        min: 1,
        max: 1000,
        source: 'default',
        locked: false,
      },
    ],
    status: {
      version: '0.9.9-test',
      commit: 'abc1234',
      uptime_seconds: 1440,
      data_dir_bytes: 380 * 1024 * 1024,
      recordings_dir_bytes: 369 * 1024 * 1024,
      online_sessions: 1,
      corrald_enabled: true,
      corrald_available: true,
    },
  }
  const securityPolicy = {
    require_totp: false,
    forbid_saved_password: false,
    current_admin_can_require_totp: true,
    users_without_totp: 0,
    login_idle_timeout_seconds: 86400,
    login_max_age_seconds: 604800,
  }
  const hosts = [
    { id: 1, name: 'dev-box', address: '10.0.0.10', port: 22, username: 'ops', auth: 'key', corrald_state: 'off' },
  ]

  const server = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/bootstrap') {
      return sendJson(res, {
        version: '0.9.9-test',
        setup_needed: false,
        default_language: 'zh-CN',
        forwarding: false,
        code: false,
        upload_max_bytes: 10 * 1024 * 1024,
        recording: true,
        recordings: true,
        exited_agents: false,
        user: adminMe,
      })
    }
    if (p === '/api/me') return sendJson(res, adminMe)
    if (p === '/api/prefs') return sendJson(res, { theme: 'light', lang: 'zh-CN', rev: 1 })
    if (p === '/api/hosts') return sendJson(res, hosts)
    if (p === '/api/sessions') return sendJson(res, [])
    if (p === '/api/sessions/exited') return sendJson(res, [])
    if (p === '/api/credentials') return sendJson(res, [])
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
    if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
    if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
    if (p === '/api/corrald/notices') return sendJson(res, { notices: [] })
    if (p === '/api/update') return sendJson(res, { available: false })
    if (p === '/api/admin/settings') return sendJson(res, sysSettings)
    if (p === '/api/admin/security-policy') return sendJson(res, securityPolicy)
    if (p === '/api/admin/users') return sendJson(res, [{ id: 1, username: 'admin', display_name: 'Admin User', role: 'admin', created_at: nowSec - 86400 }])
    if (p === '/api/admin/sessions') return sendJson(res, [])
    if (p === '/api/admin/invites') return sendJson(res, [])
    if (p === '/api/admin/tokens') return sendJson(res, [])
    if (p === '/api/admin/audit') return sendJson(res, [])
    if (p === '/api/admin/reply-refusals') return sendJson(res, { records: [], total: 0, dropped: 0, max_records: 1000, retention_days: 14 })
    if (p.startsWith('/api/')) return sendJson(res, {})

    // Static assets & SPA fallback
    const rel = p === '/' ? '/index.html' : p
    let filePath = join(distDir, rel)
    if (!existsSync(filePath) || statSync(filePath).isDirectory()) {
      filePath = join(distDir, 'index.html')
    }
    const ext = extname(filePath)
    res.statusCode = 200
    res.setHeader('Content-Type', MIME[ext] || 'application/octet-stream')
    res.end(readFileSync(filePath))
  })

  return new Promise((resolveServer) => {
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address()
      resolveServer({ server, baseUrl: `http://127.0.0.1:${addr.port}` })
    })
  })
}

async function launchChromium(chromeBin, userDataDir) {
  const args = [
    ...testBrowserFlags,
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--no-first-run',
    '--no-default-browser-check',
    '--remote-debugging-port=0',
    `--user-data-dir=${userDataDir}`,
    'about:blank',
  ]
  const proc = spawn(chromeBin, args, {
    detached: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  })

  const port = await new Promise((resolvePort, rejectPort) => {
    let stderr = ''
    const timer = setTimeout(() => {
      rejectPort(new Error(`Chromium CDP startup timeout after ${CHROMIUM_STARTUP_TIMEOUT_MS}ms; stderr=${stderr.slice(-500)}`))
    }, CHROMIUM_STARTUP_TIMEOUT_MS)
    const onData = (chunk) => {
      stderr += String(chunk)
      const m = stderr.match(/DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//)
      if (m) {
        clearTimeout(timer)
        proc.stderr.off('data', onData)
        resolvePort(Number(m[1]))
      }
    }
    proc.stderr.on('data', onData)
    proc.once('exit', (code, sig) => {
      clearTimeout(timer)
      rejectPort(new Error(`Chromium exited early (code=${code}, sig=${sig}); stderr=${stderr.slice(-500)}`))
    })
  })

  const pageTarget = await waitPageTarget(port, CHROMIUM_STARTUP_TIMEOUT_MS)
  const cdp = new CDPClient(pageTarget.webSocketDebuggerUrl)
  await cdp.connect()
  await cdp.send('Page.enable')
  await cdp.send('Runtime.enable')
  await cdp.send('Emulation.setFocusEmulationEnabled', { enabled: true })
  return { proc, cdp }
}

async function runSuiteForMode(chromeBin, baseUrl, mode) {
  const hideNavigationApi = mode === 'no-navigation-api'
  const cacheBase = join(webDir, 'node_modules', '.cache')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, `router-e2e-${mode}-`))
  let proc = null
  let cdp = null

  try {
    const launched = await launchChromium(chromeBin, userDataDir)
    proc = launched.proc
    cdp = launched.cdp

    if (hideNavigationApi) {
      await cdp.send('Page.addScriptToEvaluateOnNewDocument', {
        source: `
          try {
            Object.defineProperty(window, 'navigation', {
              value: undefined,
              configurable: true,
              writable: true,
            });
          } catch {
            try { delete window.navigation; } catch {}
          }
        `,
      })
    }

    await cdp.send('Emulation.setDeviceMetricsOverride', {
      width: 1440,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    })

    const evalJson = (expr) => cdp.evalJson(expr)

    const waitFor = async (expr, label, timeoutMs = WAIT_TIMEOUT_MS) => {
      const deadline = Date.now() + timeoutMs
      let last = null
      while (Date.now() < deadline) {
        try {
          last = await evalJson(expr)
          if (last) return last
        } catch (err) {
          last = { error: err?.message || String(err) }
        }
        await new Promise((r) => setTimeout(r, 40))
      }
      const diag = await evalJson(`({
        href: location.href,
        pathname: location.pathname,
        hash: location.hash,
        hasSettingsModal: Boolean(document.querySelector('.dialog.settings-modal')),
        modalHead: document.querySelector('.dialog.settings-modal .sm-head')?.textContent?.trim() || null,
        hasConfirm: Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger')),
        hasNav: typeof window.navigation,
      })`).catch(() => null)
      throw new Error(`[${mode}] Timed out waiting for ${label} (last=${JSON.stringify(last)}, diag=${JSON.stringify(diag)}, errors=${JSON.stringify(cdp.errors.slice(-5))})`)
    }

    const loadPath = async (path) => {
      // Navigate through about:blank first so consecutive cases sharing /admin/settings#<hash>
      // always perform a fresh document load rather than a same-document hash jump.
      await cdp.send('Page.navigate', { url: 'about:blank' })
      await waitFor(`location.href === 'about:blank'`, 'reset to about:blank')
      await cdp.send('Page.navigate', { url: `${baseUrl}${path}` })
      await waitFor(`Boolean(document.querySelector('#root') && document.querySelector('#root').childElementCount > 0)`, `app mount (${path})`)
      await waitViewportReady(evalJson, 1440, 900, { mobile: false })
      const navType = await evalJson(`typeof window.navigation`)
      if (hideNavigationApi) {
        assert.equal(navType, 'undefined', `[${mode}] window.navigation must be hidden`)
      } else {
        assert.equal(navType, 'object', `[${mode}] window.navigation must be present in default Chromium`)
      }
    }

    const editRetentionDays = async (selectorPrefix, val) => {
      await waitFor(`Boolean(document.querySelector('${selectorPrefix} .preset-chip[aria-expanded]'))`, `${selectorPrefix} retention chip ready`)
      const expanded = await evalJson(`document.querySelector('${selectorPrefix} .preset-chip[aria-expanded]')?.getAttribute('aria-expanded')`)
      if (expanded !== 'true') {
        await evalJson(`document.querySelector('${selectorPrefix} .preset-chip[aria-expanded]').click()`)
      }
      await waitFor(`Boolean(document.querySelector('${selectorPrefix} input[type="number"]'))`, `${selectorPrefix} retention input visible`)
      await evalJson(`(() => {
        const inp = document.querySelector('${selectorPrefix} input[type="number"]');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, ${JSON.stringify(String(val))});
        inp.dispatchEvent(new Event('input', { bubbles: true }));
        inp.dispatchEvent(new Event('change', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelector('${selectorPrefix} input[type="number"]')?.value === ${JSON.stringify(String(val))}`, `${selectorPrefix} retention set to ${val}`)
    }

    const clickCancelInConfirm = async () => {
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'confirm dialog open for cancel')
      await evalJson(`(() => {
        const dlg = document.querySelector('.dialog:not(.settings-modal)');
        const keepBtn = [...dlg.querySelectorAll('button')].find((b) => !b.classList.contains('btn-danger') && !b.classList.contains('icon-btn'));
        keepBtn.click();
      })()`)
      await waitFor(`!document.querySelector('.dialog:not(.settings-modal)')`, 'confirm dialog closed after cancel')
    }

    const clickDiscardInConfirm = async () => {
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'confirm dialog open for discard')
      await evalJson(`document.querySelector('.dialog:not(.settings-modal) .btn-danger').click()`)
      await waitFor(`!document.querySelector('.dialog:not(.settings-modal)')`, 'confirm dialog closed after discard')
    }

    // -------------------------------------------------------------------------
    // Case 1: Forward from dirty /settings/sysconf/storage -> /agents
    //         + Multi-step history.go(2) from dirty /settings -> /keys
    // -------------------------------------------------------------------------
    {
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 1 settings storage page loaded')

      // Navigate /settings/sysconf/storage -> /agents via real app link
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 1 navigated to /agents')

      // Back to /settings/sysconf/storage (clean)
      await evalJson(`history.back()`)
      await waitFor(`location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 1 Back to /settings/sysconf/storage')

      // Make unsaved edit
      await editRetentionDays('.sm-shell.is-page', '42')

      // Forward to /agents -> blocked -> Cancel -> stays on /settings & preserves /agents in forward history
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 1 Forward opened discard confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 1 URL reverted to /settings/sysconf/storage while confirm open')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 1 Cancel keeps /settings/sysconf/storage`)
      assert.equal(await evalJson(`document.querySelector('.sm-shell.is-page input[type="number"]')?.value`), '42', `[${mode}] Case 1 Cancel preserves dirty value 42`)

      // Forward again -> proves /agents is STILL in Forward history! -> Confirm Discard -> lands on /agents
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 1 second Forward opened discard confirm (forward history preserved)')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, 'Case 1 Confirm landed on /agents')

      // Pressing Forward AGAIN must be a no-op (MUST NOT loop back to /settings/sysconf/storage!)
      await evalJson(`history.forward()`)
      await new Promise((r) => setTimeout(r, 250))
      assert.equal(await evalJson(`location.pathname`), '/agents', `[${mode}] Case 1 Forward after Discard must stay on /agents (no duplicate /settings loop)`)

      // And Back returns cleanly to /settings/sysconf/storage
      await evalJson(`history.back()`)
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 1 Back after Discard returns to /settings/sysconf/storage')

      // Case 1b: Multi-step history.go(2) from dirty /settings/sysconf/storage -> /agents -> /keys
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 1b loaded storage')
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 1b navigated to /agents')
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 1b navigated to /keys')
      await evalJson(`history.go(-2)`)
      await waitFor(`location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 1b go(-2) back to storage')
      await editRetentionDays('.sm-shell.is-page', '55')
      await evalJson(`history.go(2)`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 1b go(2) opened discard confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 1b URL reverted to storage during go(2) confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/keys'`, 'Case 1b Confirm replayed full +2 delta to /keys')
      await evalJson(`history.forward()`)
      await new Promise((r) => setTimeout(r, 200))
      assert.equal(await evalJson(`location.pathname`), '/keys', `[${mode}] Case 1b Forward after go(2) Discard stays on /keys`)
    }

    // -------------------------------------------------------------------------
    // Case 2: /admin/settings#storage modal -> dirty edit -> Back/Forward
    //         2A: stamped navigate() entry (/admin/settings#storage <-> /admin/users)
    //         2B: unmarked history.pushState + PopStateEvent from / -> dirty Back -> Forward
    // -------------------------------------------------------------------------
    {
      // 2A: stamped router navigation from /admin/settings#storage -> /admin/users -> Back -> dirty Forward -> Back
      await loadPath('/admin/settings#storage')
      await waitFor(
        `document.querySelector('.dialog.settings-modal') && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 2A /admin/settings#storage modal open',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 2A navigated to /admin/users and closed modal')
      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 2A Back reopened /admin/settings#storage modal',
      )
      await editRetentionDays('.dialog.settings-modal', '42')
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 2A dirty Forward opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 2A Confirm closed modal and landed on /admin/users')
      await new Promise((r) => setTimeout(r, 150))
      assert.equal(await evalJson(`location.pathname`), '/admin/users', `[${mode}] Case 2A must not clobber /admin/users with /`)
      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 2A Back returns cleanly to /admin/settings#storage and reopens modal',
      )

      // 2B: unmarked history.pushState(null, '', '/admin/settings#storage') + PopStateEvent('popstate') from /
      await loadPath('/')
      await waitFor(`location.pathname === '/' && !document.querySelector('.dialog.settings-modal')`, 'Case 2B loaded /')
      await evalJson(`(() => {
        window.history.pushState(null, '', '/admin/settings#storage');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal')) && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 2B unmarked pushState+popstate opened /admin/settings#storage modal',
      )
      await editRetentionDays('.dialog.settings-modal', '42')

      // Back -> Cancel -> stays on /admin/settings#storage with modal open and edit intact
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 2B dirty Back opened confirm')
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`, 'Case 2B URL reverted to /admin/settings#storage while confirm open')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 2B Cancel stays on /admin/settings#storage`)
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', `[${mode}] Case 2B Cancel keeps dirty value 42`)

      // Back -> Confirm Discard -> lands on / AND closes modal WITHOUT overwriting Forward history!
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 2B second dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/' && location.hash === '' && !document.querySelector('.dialog.settings-modal')`,
        'Case 2B Confirm closed modal and landed cleanly on /',
      )
      await new Promise((r) => setTimeout(r, 150))
      assert.equal(await evalJson(`location.pathname + location.hash`), '/', `[${mode}] Case 2B remains on / after discard`)
      assert.equal(await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`), false, `[${mode}] Case 2B modal stays closed on /`)

      // Forward MUST return to /admin/settings#storage and reopen the modal (NOT /)
      await evalJson(`history.forward()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal')) && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 2B Forward returned to /admin/settings#storage and reopened modal',
      )

      // 2C: Modal ALREADY open on / (via Ctrl+,) before unmarked pushState+popstate to /admin/settings#storage
      //     -> dirty edit -> Back to / -> Confirm Discard closes modal AND Forward reopens /admin/settings#storage
      await loadPath('/')
      await waitFor(`location.pathname === '/' && !document.querySelector('.dialog.settings-modal')`, 'Case 2C loaded /')
      await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', ctrlKey: true, bubbles: true }))`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal'))`, 'Case 2C opened modal on /')
      await evalJson(`(() => {
        window.history.pushState(null, '', '/admin/settings#storage');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 2C retargeted already-open modal to /admin/settings#storage',
      )
      await editRetentionDays('.dialog.settings-modal', '42')
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 2C dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/' && location.hash === '' && !document.querySelector('.dialog.settings-modal')`,
        'Case 2C Confirm closed modal on / even when modal had been open prior to /admin/settings',
      )
      await evalJson(`history.forward()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 2C Forward returned to /admin/settings#storage and reopened modal',
      )
    }

    // -------------------------------------------------------------------------
    // Case 3 (leftover-review3b #7): Multi-step history.go(2) across #security,
    //        #features, unmarked #storage + dirty Back
    // -------------------------------------------------------------------------
    {
      await loadPath('/admin/settings#security')
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 loaded #security',
      )
      await evalJson(`location.hash = '#features'`)
      await waitFor(
        `location.hash === '#features' && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 moved to #features',
      )
      await evalJson(`location.hash = '#storage'`)
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 moved to unmarked #storage',
      )

      // Jump back 2 steps to #security, then forward 2 steps directly to unmarked #storage
      await evalJson(`history.go(-2)`)
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 go(-2) landed on #security',
      )
      await evalJson(`history.go(2)`)
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 go(2) landed on unmarked #storage',
      )

      // Make dirty edit on #storage, then press Back to #features
      await editRetentionDays('.dialog.settings-modal', '42')
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 3 dirty Back opened confirm dialog')
      await new Promise((r) => setTimeout(r, 150))

      // CRITICAL: While confirm dialog is open, UI MUST stay on #storage (NOT mutated to #features!)
      const whileOpen = await evalJson(`({
        url: location.pathname + location.hash,
        head: document.querySelector('.dialog.settings-modal .sm-head')?.textContent?.trim() || '',
        val: document.querySelector('.dialog.settings-modal input[type="number"]')?.value ?? null,
      })`)
      assert.equal(whileOpen.url, '/admin/settings#storage', `[${mode}] Case 3 URL stays #storage while confirm open`)
      assert.match(whileOpen.head, /Storage|存储与录像/, `[${mode}] Case 3 UI must NOT switch to #features while confirm open (got ${whileOpen.head})`)
      assert.equal(whileOpen.val, '42', `[${mode}] Case 3 dirty value 42 kept while confirm open`)

      // Cancel keeps URL & UI at #storage
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 3 Cancel keeps #storage`)
      assert.match(
        await evalJson(`document.querySelector('.dialog.settings-modal .sm-head')?.textContent?.trim() || ''`),
        /Storage|存储与录像/,
        `[${mode}] Case 3 Cancel keeps Storage UI`,
      )

      // Back + Confirm lands cleanly on #features
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 3 second dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && Boolean(document.querySelector('.dialog.settings-modal')) && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 3 Confirm landed cleanly on #features',
      )
    }

    // -------------------------------------------------------------------------
    // Case 4 (leftover-review3b #8): #security (#base) -> unmarked #features (#old)
    //        -> #storage (#draft) dirty Back: zero go(-1)/go(1) ping-pong,
    //        leave guard fires once
    // -------------------------------------------------------------------------
    {
      await loadPath('/admin/settings#security')
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 4 loaded #security (#base)',
      )
      // Unmarked #old entry via native hash navigation
      await evalJson(`location.hash = '#features'`)
      await waitFor(
        `location.hash === '#features' && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 4 moved to unmarked #features (#old)',
      )
      // #draft entry via native hash navigation
      await evalJson(`location.hash = '#storage'`)
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 4 moved to #storage (#draft)',
      )

      await editRetentionDays('.dialog.settings-modal', '42')

      // Instrument exact registerNavGuard invocations, history.go/back/forward, and popstate
      await evalJson(`(() => {
        window.__routerProbe = { goCalls: [], popstates: 0, confirmOpens: 0, guardCalls: [] };
        window.__corralNavGuardHook = (info) => {
          window.__routerProbe.guardCalls.push(info);
        };
        const origGo = history.go.bind(history);
        const origBack = history.back.bind(history);
        const origFwd = history.forward.bind(history);
        history.go = function(delta) {
          window.__routerProbe.goCalls.push({ fn: 'go', delta });
          return origGo(delta);
        };
        history.back = function() {
          window.__routerProbe.goCalls.push({ fn: 'back', delta: -1 });
          return origBack();
        };
        history.forward = function() {
          window.__routerProbe.goCalls.push({ fn: 'forward', delta: 1 });
          return origFwd();
        };
        window.addEventListener('popstate', () => {
          window.__routerProbe.popstates++;
        });
        let prevConfirm = false;
        const obs = new MutationObserver(() => {
          const cur = Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'));
          if (cur && !prevConfirm) window.__routerProbe.confirmOpens++;
          prevConfirm = cur;
        });
        obs.observe(document.body, { childList: true, subtree: true });
      })()`)

      // Trigger dirty Back from #storage (#draft) onto unmarked #features (#old)
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 4 dirty Back opened confirm')
      await new Promise((r) => setTimeout(r, 350))

      const probe = await evalJson(`({
        probe: window.__routerProbe,
        url: location.pathname + location.hash,
        head: document.querySelector('.dialog.settings-modal .sm-head')?.textContent?.trim() || '',
        val: document.querySelector('.dialog.settings-modal input[type="number"]')?.value ?? null,
      })`)
      assert.equal(probe.url, '/admin/settings#storage', `[${mode}] Case 4 stays at #storage during confirm`)
      assert.match(probe.head, /Storage|存储与录像/, `[${mode}] Case 4 UI stays on Storage during confirm`)
      assert.equal(probe.val, '42', `[${mode}] Case 4 preserves dirty value 42`)
      // At most 1 test history.back() + at most 1 router revert history.go(+1); zero negative bounce or ping-pong!
      assert.ok(
        probe.probe.goCalls.length <= 2,
        `[${mode}] Case 4 must have zero history.go ping-pong calls (got ${JSON.stringify(probe.probe)})`,
      )
      assert.equal(
        probe.probe.goCalls.filter((c) => c.fn === 'go' && c.delta < 0).length,
        0,
        `[${mode}] Case 4 router must never issue a backwards go(-1) bounce (got ${JSON.stringify(probe.probe)})`,
      )
      assert.ok(
        probe.probe.popstates <= 2,
        `[${mode}] Case 4 must not oscillate popstate (got ${JSON.stringify(probe.probe)})`,
      )
      assert.equal(
        probe.probe.guardCalls.length,
        1,
        `[${mode}] Case 4 registerNavGuard must be invoked exactly once (got ${JSON.stringify(probe.probe)})`,
      )
      assert.equal(
        probe.probe.confirmOpens,
        1,
        `[${mode}] Case 4 leave guard confirm must open exactly once (got ${JSON.stringify(probe.probe)})`,
      )

      // Cancel stays on #storage; subsequent Back + Confirm lands cleanly on #features
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 4 Cancel stays on #storage`)
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 4 second dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && Boolean(document.querySelector('.dialog.settings-modal')) && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 4 Confirm landed cleanly on #features',
      )
      if (hideNavigationApi) {
        assert.equal(
          await evalJson(`history.state`),
          null,
          `[${mode}] Case 4 router must NEVER stamp/overwrite history.state on unmarked #features entry`,
        )
      }
    }

    // -------------------------------------------------------------------------
    // Case 5 (P1 #1): Rapid double-Back while dirty revert is in flight
    //        Stack: / -> /agents -> /admin/settings#storage (dirty)
    //        Two Back presses before revert settles must NOT bypass the leave guard
    //        and must invoke the guard only once; Cancel stays on #storage,
    //        Confirm lands on / and closes the modal.
    // -------------------------------------------------------------------------
    {
      await loadPath('/')
      await waitFor(`location.pathname === '/'`, 'Case 5 loaded /')
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 5 navigated to /agents')
      await evalJson(`(() => {
        window.history.pushState(null, '', '/admin/settings#storage');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal')) && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 5 opened /admin/settings#storage',
      )
      await editRetentionDays('.dialog.settings-modal', '42')

      await evalJson(`(() => {
        window.__case5Guards = [];
        window.__corralNavGuardHook = (info) => window.__case5Guards.push(info);
        history.back();
        history.back();
      })()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 5 rapid double-Back opened confirm')
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 5 rapid double-Back snapped back to /admin/settings#storage',
      )
      await new Promise((r) => setTimeout(r, 250))

      const afterDoubleBack = await evalJson(`({
        url: location.pathname + location.hash,
        hasModal: Boolean(document.querySelector('.dialog.settings-modal')),
        val: document.querySelector('.dialog.settings-modal input[type="number"]')?.value ?? null,
        guards: window.__case5Guards,
      })`)
      assert.equal(afterDoubleBack.url, '/admin/settings#storage', `[${mode}] Case 5 rapid double-Back must not bypass guard`)
      assert.equal(afterDoubleBack.hasModal, true, `[${mode}] Case 5 settings modal must remain open`)
      assert.equal(afterDoubleBack.val, '42', `[${mode}] Case 5 dirty draft 42 must be preserved`)
      assert.equal(afterDoubleBack.guards.length, 1, `[${mode}] Case 5 rapid double-Back must invoke guard only once (got ${JSON.stringify(afterDoubleBack.guards)})`)

      // Cancel keeps user on /admin/settings#storage with draft intact
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 5 Cancel keeps /admin/settings#storage`)
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', `[${mode}] Case 5 Cancel keeps draft 42`)

      // Rapid double-Back again -> Confirm Discard -> lands on latest target / and closes modal
      await evalJson(`(() => {
        window.__case5Guards = [];
        history.back();
        history.back();
      })()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 5 second rapid double-Back opened confirm')
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#storage'`, 'Case 5 second rapid double-Back reverted to #storage')
      assert.equal(await evalJson(`window.__case5Guards.length`), 1, `[${mode}] Case 5 second rapid double-Back invoked guard only once`)
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/' && location.hash === '' && !document.querySelector('.dialog.settings-modal')`,
        'Case 5 Confirm landed on / and closed modal',
      )
    }

    // -------------------------------------------------------------------------
    // Case 6 (P1 #2): Unmarked pushState(null, '', '/agents') with /keys ahead
    //        Stack: /settings/sysconf/storage -> unmarked /agents -> /keys
    //        Back twice -> dirty -> Forward to /agents:
    //        Cancel preserves /agents & /keys in Forward history;
    //        Confirm lands on /agents, and one more Forward lands on /keys!
    // -------------------------------------------------------------------------
    {
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 6 loaded storage')
      await evalJson(`(() => {
        window.history.pushState(null, '', '/agents');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 6 unmarked pushState to /agents')
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 6 navigated to /keys')

      await evalJson(`history.go(-2)`)
      await waitFor(
        `location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`,
        'Case 6 go(-2) returned to /settings/sysconf/storage',
      )
      await editRetentionDays('.sm-shell.is-page', '42')

      // Forward to unmarked /agents -> Cancel -> must preserve /agents and /keys ahead!
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 6 Forward to unmarked /agents opened confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 6 URL reverted cleanly to /settings/sysconf/storage')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 6 Cancel stays on /settings/sysconf/storage`)
      assert.equal(await evalJson(`document.querySelector('.sm-shell.is-page input[type="number"]')?.value`), '42', `[${mode}] Case 6 Cancel preserves draft 42`)

      // Forward again -> Confirm Discard -> lands on /agents (still unmarked!)
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 6 second Forward opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, 'Case 6 Confirm landed on /agents')
      if (hideNavigationApi) {
        assert.equal(await evalJson(`history.state`), null, `[${mode}] Case 6 unmarked /agents history.state remains null`)
      }

      // One more Forward MUST land on /keys (NOT truncated and NOT looping to duplicate /settings!)
      await evalJson(`history.forward()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 6 Forward after /agents landed on /keys (forward history preserved)')
    }

    // -------------------------------------------------------------------------
    // Case 7 (P1 #3): Cloned history.state subpanel (Conversation.tsx pattern)
    //        Stack: / (0) -> /agents (1) -> /agents corralSub (2) -> /keys (3, dirty modal)
    //        history.go(-2) targets index 1 (/agents, !corralSub):
    //        Cancel returns cleanly to /keys (3); Confirm lands on /agents (1, !corralSub)
    // -------------------------------------------------------------------------
    {
      await loadPath('/')
      await waitFor(`location.pathname === '/'`, 'Case 7 loaded /')
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 7 navigated to /agents (index 1)')
      // Simulate Conversation.tsx:1122 cloning history.state onto a subpanel entry
      await evalJson(`history.pushState({ ...(history.state ?? {}), corralSub: true }, '')`)
      assert.equal(await evalJson(`Boolean(history.state?.corralSub)`), true, `[${mode}] Case 7 subpanel entry pushed`)
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 7 navigated to /keys (index 3)')

      // Open Settings modal on /keys via Ctrl+, switch to Storage, edit dirty draft
      await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', ctrlKey: true, bubbles: true }))`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal'))`, 'Case 7 opened settings modal on /keys')
      await evalJson(`(() => {
        const nav = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item, .dialog.settings-modal button')];
        const sysBtn = nav.find((el) => /System settings|系统设置/.test(el.textContent || ''));
        sysBtn?.click();
      })()`)
      await waitFor(
        `[...document.querySelectorAll('.dialog.settings-modal button')].some((el) => /Storage|存储与录像/.test(el.textContent || ''))`,
        'Case 7 sysconf storage button visible',
      )
      await evalJson(`(() => {
        const btns = [...document.querySelectorAll('.dialog.settings-modal button')];
        const storageBtn = btns.find((el) => /Storage|存储与录像/.test(el.textContent || ''));
        storageBtn?.click();
      })()`)
      await editRetentionDays('.dialog.settings-modal', '42')

      // history.go(-2) from index 3 (/keys) -> index 1 (/agents, NOT index 2 corralSub!)
      await evalJson(`history.go(-2)`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 7 go(-2) opened discard confirm')
      await waitFor(`location.pathname === '/keys'`, 'Case 7 go(-2) reverted cleanly to /keys (index 3)')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/keys', `[${mode}] Case 7 Cancel stays on /keys`)
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', `[${mode}] Case 7 Cancel preserves draft 42`)

      // go(-2) again -> Confirm Discard -> lands on index 1 (/agents, !corralSub)
      await evalJson(`history.go(-2)`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 7 second go(-2) opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents' && !document.querySelector('.dialog.settings-modal')`, 'Case 7 Confirm landed on /agents and closed modal')
      assert.equal(
        await evalJson(`Boolean(history.state?.corralSub)`),
        false,
        `[${mode}] Case 7 Confirm must land on index 1 (/agents), not index 2 corralSub subpanel`,
      )
    }

    // -------------------------------------------------------------------------
    // Case 8 (P1 #4): Rapid Back + Confirm from non-admin modal on /admin/users
    //        onto /admin/settings#storage must NOT overwrite /admin/settings with /
    // -------------------------------------------------------------------------
    {
      await loadPath('/admin/settings#storage')
      await waitFor(
        `document.querySelector('.dialog.settings-modal') && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 8 loaded /admin/settings#storage',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 8 navigated to /admin/users')

      // Open regular Settings modal on /admin/users via Ctrl+, (fromAdminSettings === false)
      await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', ctrlKey: true, bubbles: true }))`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal'))`, 'Case 8 opened non-admin settings modal on /admin/users')
      await waitFor(
        `[...document.querySelectorAll('.dialog.settings-modal button')].some((el) => /Storage|存储与录像/.test(el.textContent || ''))`,
        'Case 8 storage subpage button visible',
      )
      await evalJson(`(() => {
        const btns = [...document.querySelectorAll('.dialog.settings-modal button')];
        const storageBtn = btns.find((el) => /Storage|存储与录像/.test(el.textContent || ''));
        storageBtn?.click();
      })()`)
      await editRetentionDays('.dialog.settings-modal', '42')

      // Trigger Back to /admin/settings#storage and click Confirm IMMEDIATELY (before revert finishes!)
      await evalJson(`(() => {
        const clickOnce = () => {
          const btn = document.querySelector('.dialog:not(.settings-modal) .btn-danger');
          if (!btn) return false;
          btn.click();
          return true;
        };
        const obs = new MutationObserver(() => {
          if (clickOnce()) obs.disconnect();
        });
        obs.observe(document.body, { childList: true, subtree: true });
        history.back();
      })()`)

      await waitFor(
        `!document.querySelector('.dialog:not(.settings-modal)') && location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 8 rapid Back + Confirm landed on /admin/settings#storage with modal open',
      )
      await new Promise((r) => setTimeout(r, 250))
      assert.equal(
        await evalJson(`location.pathname + location.hash`),
        '/admin/settings#storage',
        `[${mode}] Case 8 rapid Back + Confirm must NOT overwrite /admin/settings#storage with /`,
      )
      assert.equal(
        await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`),
        true,
        `[${mode}] Case 8 /admin/settings#storage modal stays open`,
      )
    }

    // -------------------------------------------------------------------------
    // Case 9 (P1-1): go(-2) followed immediately by history.forward() while revert
    //        is in flight -> zero ping-pong oscillation (goCalls.length <= 4),
    //        settles cleanly on /admin/settings#storage with dirty draft intact.
    // -------------------------------------------------------------------------
    {
      await loadPath('/')
      await waitFor(`location.pathname === '/'`, 'Case 9 loaded /')
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, 'Case 9 navigated to /agents (1)')
      await evalJson(`(() => {
        window.history.pushState(null, '', '/admin/settings#storage');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal')) && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 9 opened /admin/settings#storage (2)',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 9 navigated to /admin/users (3)')

      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 9 returned to /admin/settings#storage (2)',
      )
      await editRetentionDays('.dialog.settings-modal', '42')

      await evalJson(`(() => {
        window.__p11Probe = { goCalls: [], guards: [] };
        window.__corralNavGuardHook = (info) => window.__p11Probe.guards.push(info);
        const origGo = history.go.bind(history);
        const origBack = history.back.bind(history);
        const origFwd = history.forward.bind(history);
        history.go = function(delta) {
          window.__p11Probe.goCalls.push({ fn: 'go', delta });
          return origGo(delta);
        };
        history.back = function() {
          window.__p11Probe.goCalls.push({ fn: 'back', delta: -1 });
          return origBack();
        };
        history.forward = function() {
          window.__p11Probe.goCalls.push({ fn: 'forward', delta: 1 });
          return origFwd();
        };
        history.go(-2);
        history.forward();
      })()`)

      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 9 go(-2)+forward opened confirm')
      await new Promise((r) => setTimeout(r, 500))
      const p11 = await evalJson(`({
        url: location.pathname + location.hash,
        hasModal: Boolean(document.querySelector('.dialog.settings-modal')),
        val: document.querySelector('.dialog.settings-modal input[type="number"]')?.value ?? null,
        probe: window.__p11Probe,
      })`)
      assert.equal(p11.url, '/admin/settings#storage', `[${mode}] Case 9 must settle cleanly on /admin/settings#storage (got ${JSON.stringify(p11)})`)
      assert.equal(p11.hasModal, true, `[${mode}] Case 9 modal must remain open`)
      assert.equal(p11.val, '42', `[${mode}] Case 9 dirty draft 42 must be intact`)
      assert.ok(p11.probe.goCalls.length <= 4, `[${mode}] Case 9 must not oscillate history.go (got ${JSON.stringify(p11.probe)})`)
      assert.equal(p11.probe.guards.length, 1, `[${mode}] Case 9 guard must fire once (got ${JSON.stringify(p11.probe)})`)
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 9 Cancel stays on /admin/settings#storage`)
    }

    // -------------------------------------------------------------------------
    // Case 10 (P1-2): Dirty /settings/sysconf/storage + external pushState(null, '', '/agents')
    //         + PopStateEvent('popstate') must invoke navGuards and block on /settings
    // -------------------------------------------------------------------------
    {
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 10 loaded storage page')
      await editRetentionDays('.sm-shell.is-page', '42')

      await evalJson(`(() => {
        window.__p12Guards = [];
        window.__corralNavGuardHook = (info) => window.__p12Guards.push(info);
        window.history.pushState(null, '', '/agents');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)

      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 10 external pushState+popstate opened confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 10 reverted cleanly to /settings/sysconf/storage')
      const p12Guards = await evalJson(`window.__p12Guards`)
      assert.equal(p12Guards.length, 1, `[${mode}] Case 10 navGuard must be called once (got ${JSON.stringify(p12Guards)})`)
      assert.equal(p12Guards[0].blocked, true, `[${mode}] Case 10 navGuard must block`)
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 10 Cancel keeps /settings/sysconf/storage`)
      assert.equal(await evalJson(`document.querySelector('.sm-shell.is-page input[type="number"]')?.value`), '42', `[${mode}] Case 10 Cancel keeps draft 42`)

      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 10 Forward opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, 'Case 10 Confirm landed on /agents')
    }

    // -------------------------------------------------------------------------
    // Case 11 (P1-3B): AgentsChat unmarked object pushState({ agentsFromList: true }, '', '/agents?s=17')
    //         + Conversation subpanel clone pushState({ ...history.state, corralSub: true }, '')
    //         + /keys dirty modal + history.go(-2) -> Confirm lands on index 1 (agentsFromList: true, !corralSub)
    // -------------------------------------------------------------------------
    {
      await loadPath('/')
      await waitFor(`location.pathname === '/'`, 'Case 11 loaded /')
      await evalJson(`(() => {
        history.replaceState(null, '', '/agents');
        history.pushState({ agentsFromList: true }, '', '/agents?s=17');
        history.pushState({ ...(history.state ?? {}), corralSub: true }, '');
      })()`)
      assert.equal(await evalJson(`Boolean(history.state?.agentsFromList && history.state?.corralSub)`), true, `[${mode}] Case 11 subpanel cloned state`)
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 11 navigated to /keys (index 3)')

      await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', ctrlKey: true, bubbles: true }))`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal'))`, 'Case 11 opened settings modal on /keys')
      await evalJson(`(() => {
        const nav = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item, .dialog.settings-modal button')];
        const sysBtn = nav.find((el) => /System settings|系统设置/.test(el.textContent || ''));
        sysBtn?.click();
      })()`)
      await waitFor(
        `[...document.querySelectorAll('.dialog.settings-modal button')].some((el) => /Storage|存储与录像/.test(el.textContent || ''))`,
        'Case 11 storage subpage button visible',
      )
      await evalJson(`(() => {
        const btns = [...document.querySelectorAll('.dialog.settings-modal button')];
        const storageBtn = btns.find((el) => /Storage|存储与录像/.test(el.textContent || ''));
        storageBtn?.click();
      })()`)
      await editRetentionDays('.dialog.settings-modal', '42')

      await evalJson(`history.go(-2)`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 11 go(-2) opened confirm')
      await waitFor(`location.pathname === '/keys'`, 'Case 11 go(-2) reverted cleanly to /keys')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/keys', `[${mode}] Case 11 Cancel stays on /keys`)

      await evalJson(`history.go(-2)`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 11 second go(-2) opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents' && location.search === '?s=17' && !document.querySelector('.dialog.settings-modal')`, 'Case 11 Confirm landed on /agents?s=17')
      const landedState = await evalJson(`({ agentsFromList: Boolean(history.state?.agentsFromList), corralSub: Boolean(history.state?.corralSub) })`)
      assert.deepEqual(
        landedState,
        { agentsFromList: true, corralSub: false },
        `[${mode}] Case 11 Confirm must land on index 1 (agentsFromList=true, corralSub=false), got ${JSON.stringify(landedState)}`,
      )
    }

    // -------------------------------------------------------------------------
    // Case 12 (P1-4): Native <a href="#features"> -> <a href="#storage"> -> /admin/users
    //         Back to #storage -> dirty edit -> Back to #features:
    //         Cancel & Confirm preserve /admin/users in Forward history (no pushState truncation)
    // -------------------------------------------------------------------------
    {
      await loadPath('/admin/settings#security')
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 12 loaded /admin/settings#security',
      )
      // Trigger real native fragment navigation via <a href="#features"> and <a href="#storage">
      await evalJson(`(() => {
        const a = document.createElement('a');
        a.href = '#features';
        a.id = 'test-native-hash-feat';
        document.body.appendChild(a);
        a.click();
        a.remove();
      })()`)
      await waitFor(
        `location.hash === '#features' && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 12 native <a href="#features"> landed on #features',
      )
      await evalJson(`(() => {
        const a = document.createElement('a');
        a.href = '#storage';
        a.id = 'test-native-hash-stor';
        document.body.appendChild(a);
        a.click();
        a.remove();
      })()`)
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 12 native <a href="#storage"> landed on #storage',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 12 navigated to /admin/users')

      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 12 Back returned to #storage',
      )
      await editRetentionDays('.dialog.settings-modal', '42')

      // Dirty Back to #features -> Cancel -> stays on #storage & preserves /admin/users ahead
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 12 dirty Back opened confirm')
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#storage'`, 'Case 12 reverted to #storage during confirm')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 12 Cancel stays on #storage`)
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', `[${mode}] Case 12 Cancel keeps draft 42`)

      // Dirty Back to #features -> Confirm -> lands on #features -> Forward -> #storage -> Forward -> /admin/users!
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 12 second dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && Boolean(document.querySelector('.dialog.settings-modal')) && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 12 Confirm landed on #features',
      )
      await evalJson(`history.forward()`)
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#storage'`, 'Case 12 Forward returned to #storage')
      await evalJson(`history.forward()`)
      await waitFor(
        `location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`,
        'Case 12 second Forward reached /admin/users (forward history preserved)',
      )

      // Also verify revisiting a duplicate hash (#features -> #storage -> #features -> #storage)
      // in the same document via native anchor clicks does not confuse shadowEntries!
      await evalJson(`history.go(-2)`)
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#features'`, 'Case 12b back to #features')
      await evalJson(`(() => {
        const a = document.createElement('a');
        a.href = '#storage';
        document.body.appendChild(a);
        a.click();
        a.remove();
      })()`)
      await waitFor(`location.hash === '#storage'`, 'Case 12b revisited #storage via native anchor')
      await editRetentionDays('.dialog.settings-modal', '44')
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 12b dirty Back opened confirm')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 12b Confirm after revisited duplicate hash landed cleanly on #features',
      )
    }

    // -------------------------------------------------------------------------
    // Case 13 (Round 5 Fix 1): External history.replaceState(history.state, '', '/agents')
    //         while dirty on /settings/sysconf/storage + Back #1 + Cancel + Back #2
    //         MUST NOT bypass navGuards!
    // -------------------------------------------------------------------------
    {
      await loadPath('/agents')
      await waitFor(`location.pathname === '/agents'`, 'Case 13 loaded /agents (0)')
      await evalJson(`(() => {
        window.history.pushState({ case13: true }, '', '/settings/sysconf/storage');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(
        `location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`,
        'Case 13 entered /settings/sysconf/storage (1)',
      )
      await editRetentionDays('.sm-shell.is-page', '42')

      // External replaceState passing history.state (same object containing __corralRouter) to '/agents'
      await evalJson(`(() => {
        window.__case13Guards = [];
        window.__corralNavGuardHook = (info) => window.__case13Guards.push(info);
        history.replaceState(history.state, '', '/agents');
      })()`)

      // Back #1 -> must open confirm and restore /settings/sysconf/storage (NOT stay on /agents silently!)
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 13 Back #1 opened confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 13 Back #1 restored /settings/sysconf/storage')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 13 Cancel keeps /settings/sysconf/storage`)
      assert.equal(await evalJson(`document.querySelector('.sm-shell.is-page input[type="number"]')?.value`), '42', `[${mode}] Case 13 Cancel preserves draft 42`)

      // Back #2 -> MUST still invoke navGuards (never bypassed!)
      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 13 Back #2 opened confirm (guard not bypassed)')
      assert.equal(await evalJson(`window.__case13Guards.length`), 2, `[${mode}] Case 13 both Back #1 and Back #2 must invoke navGuards`)
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, 'Case 13 Confirm landed cleanly on /agents')
    }

    // -------------------------------------------------------------------------
    // Case 14 (Round 5 Fix 2): External in-place replaceState(null, '', '/agents')
    //         + PopStateEvent('popstate') while dirty on /settings/sysconf/storage
    //         with /keys ahead must restore in-place and preserve /keys in Forward!
    // -------------------------------------------------------------------------
    {
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 14 loaded storage (0)')
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 14 navigated to /keys (1)')
      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`,
        'Case 14 Back to storage (0)',
      )
      await editRetentionDays('.sm-shell.is-page', '42')

      // In-place replaceState + synthetic popstate -> Cancel -> must stay on /settings & preserve /keys ahead!
      await evalJson(`(() => {
        history.replaceState(null, '', '/agents');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 14 in-place replaceState+popstate opened confirm')
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, 'Case 14 restored /settings/sysconf/storage in-place')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 14 Cancel stays on /settings/sysconf/storage`)
      assert.equal(await evalJson(`document.querySelector('.sm-shell.is-page input[type="number"]')?.value`), '42', `[${mode}] Case 14 Cancel keeps draft 42`)

      // Forward MUST still reach /keys (not truncated by pushState!)
      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 14 Forward to /keys opened confirm (forward history intact)')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/keys'`, 'Case 14 Confirm Forward landed on /keys')

      // Also verify in-place replaceState + Confirm lands on /agents while keeping /keys in Forward!
      await evalJson(`history.back()`)
      await waitFor(`location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, 'Case 14b Back to storage')
      await editRetentionDays('.sm-shell.is-page', '48')
      await evalJson(`(() => {
        history.replaceState(null, '', '/agents');
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, 'Case 14b in-place replaceState+popstate opened confirm')
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, 'Case 14b Confirm landed on /agents in-place')
      await evalJson(`history.forward()`)
      await waitFor(`location.pathname === '/keys'`, 'Case 14b Forward after in-place Confirm still lands on /keys')
    }

    // -------------------------------------------------------------------------
    // Case 15 (Round 5 Fix 3): Empty object {} and nested object/array state via
    //         replaceState on /settings before /agents -> /keys -> dirty Forward
    //         Cancel preserves /keys in Forward history.
    // -------------------------------------------------------------------------
    for (const [label, stateExpr] of [
      ['empty-object', '{}'],
      ['nested-object', "{ draft: { id: 1, tags: ['a', 'b'] } }"],
    ]) {
      await loadPath('/settings/sysconf/storage')
      await waitFor(`Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`, `Case 15 (${label}) loaded storage`)
      await evalJson(`history.replaceState(${stateExpr}, '')`)
      await evalJson(`document.querySelector('a[href="/agents"]').click()`)
      await waitFor(`location.pathname === '/agents'`, `Case 15 (${label}) navigated to /agents`)
      await evalJson(`document.querySelector('a[href="/keys"]').click()`)
      await waitFor(`location.pathname === '/keys'`, `Case 15 (${label}) navigated to /keys`)

      await evalJson(`history.go(-2)`)
      await waitFor(
        `location.pathname === '/settings/sysconf/storage' && Boolean(document.querySelector('.sm-shell.is-page .preset-chip[aria-expanded]'))`,
        `Case 15 (${label}) go(-2) returned to storage`,
      )
      if (label === 'nested-object') {
        assert.deepEqual(
          await evalJson(`history.state?.draft`),
          { id: 1, tags: ['a', 'b'] },
          `[${mode}] Case 15 nested object state preserved`,
        )
      }
      await editRetentionDays('.sm-shell.is-page', '42')

      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, `Case 15 (${label}) Forward opened confirm`)
      await waitFor(`location.pathname === '/settings/sysconf/storage'`, `Case 15 (${label}) reverted to storage`)
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname`), '/settings/sysconf/storage', `[${mode}] Case 15 (${label}) Cancel stays on storage`)

      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog .btn-danger'))`, `Case 15 (${label}) second Forward opened confirm`)
      await clickDiscardInConfirm()
      await waitFor(`location.pathname === '/agents'`, `Case 15 (${label}) Confirm landed on /agents`)
      await evalJson(`history.forward()`)
      await waitFor(`location.pathname === '/keys'`, `Case 15 (${label}) Forward after /agents landed on /keys`)
    }

    // -------------------------------------------------------------------------
    // Case 16 (Round 5 Fix 4): Revisiting earlier hash via native <a href="#storage">
    //         while Forward entry exists (history.length does NOT grow!):
    //         #security -> #storage -> #features -> /admin/users -> Back to #features
    //         -> native <a href="#storage"> -> /admin/users -> Back to #storage -> dirty
    //         -> Back to #features -> Cancel -> Forward still lands on /admin/users!
    // -------------------------------------------------------------------------
    {
      await loadPath('/admin/settings#security')
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 16 loaded #security (0)',
      )
      const clickNativeHash = async (hash) => {
        await evalJson(`(() => {
          const a = document.createElement('a');
          a.href = ${JSON.stringify(hash)};
          document.body.appendChild(a);
          a.click();
          a.remove();
        })()`)
      }
      await clickNativeHash('#storage')
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 16 native #storage (1)',
      )
      await clickNativeHash('#features')
      await waitFor(
        `location.hash === '#features' && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 16 native #features (2)',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 16 navigated to /admin/users (3)')

      // Back to #features (2) while /admin/users (3) is ahead in Forward history (history.length stays constant!)
      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && /Features|功能与默认[值项]/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 16 Back to #features (2)',
      )

      // Native <a href="#storage"> truncates slot 3 and pushes #storage at slot 3 (history.length unchanged!)
      await clickNativeHash('#storage')
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'Case 16 native <a href="#storage"> pushed new slot 3',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`, 'Case 16 navigated to /admin/users (4)')

      // Back to #storage (3) -> dirty edit -> Back to #features (2) -> Cancel -> Forward still lands on /admin/users (4)!
      await evalJson(`history.back()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal'))`,
        'Case 16 Back to #storage (3)',
      )
      await editRetentionDays('.dialog.settings-modal', '42')

      await evalJson(`history.back()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 16 dirty Back to #features opened confirm')
      await waitFor(`location.pathname === '/admin/settings' && location.hash === '#storage'`, 'Case 16 reverted cleanly to #storage (3)')
      await clickCancelInConfirm()
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', `[${mode}] Case 16 Cancel stays on #storage`)
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', `[${mode}] Case 16 Cancel keeps draft 42`)

      await evalJson(`history.forward()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'Case 16 Forward to /admin/users opened confirm (forward history preserved)')
      await clickDiscardInConfirm()
      await waitFor(
        `location.pathname === '/admin/users' && !document.querySelector('.dialog.settings-modal')`,
        'Case 16 Confirm Forward landed cleanly on /admin/users',
      )
    }

    assert.deepEqual(cdp.errors, [], `[${mode}] zero uncaught page exceptions`)
    console.log(`[router-history-e2e] ${mode}: all 16 cases passed`)
  } finally {
    cdp?.close()
    await stopProcessGroup(proc)
    try {
      rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
    } catch (err) {
      console.warn(`warning: could not remove Chromium profile ${userDataDir}: ${err.code || err.message}`)
    }
  }
}

async function main() {
  const chromeBin = findChromium()
  if (!chromeBin) {
    throw new Error('Chromium binary not found; router history E2E test must not be skipped')
  }
  const distDir = await appDist()
  const { server, baseUrl } = await startAppServer(distDir)
  try {
    await runSuiteForMode(chromeBin, baseUrl, 'navigation-api')
    await runSuiteForMode(chromeBin, baseUrl, 'no-navigation-api')
    console.log('router-history-e2e: ok')
  } finally {
    await closeHttpServer(server)
  }
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
