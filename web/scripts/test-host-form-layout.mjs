import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import react from '@vitejs/plugin-react'
import { build as viteBuild } from 'vite'
import { waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const shotsDir = shotsDirArg ? resolve(process.cwd(), shotsDirArg) : ''

function removeDirSafe(dir) {
  try {
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
  } catch (err) {
    console.warn(`warning: could not remove ${dir}: ${err.code || err.message}`)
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
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p))
}

function createSpeechWorkletPlugin(rootDir) {
  const WORKLET_VIRTUAL = 'virtual:speech-worklet-url'
  const WORKLET_RESOLVED = '\0' + WORKLET_VIRTUAL
  const workletPath = join(rootDir, 'src/speech/pcm-worklet.js')
  let assetFileName = ''
  return {
    name: 'speech-worklet-asset',
    buildStart() {
      const source = readFileSync(workletPath, 'utf8')
      const hash = createHash('sha256').update(source).digest('hex').slice(0, 8)
      assetFileName = `assets/pcm-worklet-${hash}.js`
      this.emitFile({ type: 'asset', fileName: assetFileName, source })
    },
    resolveId(id) {
      if (id === WORKLET_VIRTUAL) return WORKLET_RESOLVED
    },
    load(id) {
      if (id !== WORKLET_RESOLVED) return
      return `export default ${JSON.stringify(`/${assetFileName}`)}\n`
    },
  }
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.ico': 'image/x-icon',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
  '.txt': 'text/plain; charset=utf-8',
  '.map': 'application/json; charset=utf-8',
}

function createMockApiHandler() {
  const nowSec = Math.floor(Date.now() / 1000)
  const me = {
    id: 1,
    username: 'admin',
    display_name: 'Admin User',
    role: 'admin',
    has_password: true,
    totp: true,
    must_change_password: false,
    mfa_required: false,
  }
  const hosts = [
    {
      id: 1,
      name: 'prod-gpu-01',
      address: '10.0.0.12',
      port: 22,
      username: 'ubuntu',
      auth: 'key',
      credential_id: 1,
      host_key_trusted: true,
      version: 3,
      last_connected_at: nowSec - 300,
      capabilities: {
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed', opencode: 'missing', agy: 'missing', devin: 'missing' },
      },
    },
    {
      id: 2,
      name: 'dev-box',
      address: 'dev.example.com',
      port: 2222,
      username: 'root',
      auth: 'key',
      credential_id: 1,
      host_key_trusted: true,
      version: 1,
      last_connected_at: nowSec - 1800,
    },
  ]
  const sysSettings = {
    settings: [
      { key: 'recording_days', env: 'CORRAL_RECORDING_DAYS', group: 'storage', type: 'int', unit: 'days', value: 30, default_value: 30, min: 1, max: 3650, source: 'default', locked: false },
      { key: 'recording_max_mb', env: 'CORRAL_RECORDING_MAX_MB', group: 'storage', type: 'int', unit: 'mb', value: 500, default_value: 500, min: 10, max: 102400, source: 'default', locked: false },
      { key: 'upload_max_mb', env: 'CORRAL_UPLOAD_MAX_MB', group: 'storage', type: 'int', unit: 'mb', value: 100, default_value: 100, min: 1, max: 10240, source: 'default', locked: false },
      { key: 'max_sessions_per_user', env: 'CORRAL_MAX_SESSIONS_PER_USER', group: 'sessions', type: 'int', value: 20, default_value: 20, min: 1, max: 1000, source: 'default', locked: false },
      { key: 'webhook_prefixes', env: 'CORRAL_WEBHOOK_PREFIXES', group: 'features', type: 'string', value: 'https://api.day.app/', default_value: '', source: 'db', locked: false },
      { key: 'default_language', env: 'CORRAL_DEFAULT_LANGUAGE', group: 'features', type: 'enum', options: ['zh-CN', 'en'], value: 'zh-CN', default_value: 'zh-CN', source: 'default', locked: false },
    ],
    status: {
      version: 'v0.2.0-test',
      commit: 'abc12345',
      uptime_seconds: 3600,
      data_dir_bytes: 120 * 1024 * 1024,
      recordings_dir_bytes: 80 * 1024 * 1024,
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
  let currentLang = 'zh-CN'
  let currentTheme = 'light'

  const sendJson = (res, data, status = 200) => {
    res.statusCode = status
    res.setHeader('Content-Type', 'application/json; charset=utf-8')
    res.end(JSON.stringify(data))
  }
  const readBody = (req) =>
    new Promise((resolveBody) => {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => resolveBody(Buffer.concat(chunks).toString('utf8')))
      req.on('error', () => resolveBody(''))
    })

  return (req, res, url) => {
    const p = url.pathname
    if (p === '/api/_test/state') {
      void readBody(req).then((raw) => {
        try {
          const b = JSON.parse(raw || '{}')
          if (b.lang === 'zh-CN' || b.lang === 'en') currentLang = b.lang
          if (b.theme === 'light' || b.theme === 'dark') currentTheme = b.theme
        } catch {
          // ignore
        }
        sendJson(res, { lang: currentLang, theme: currentTheme })
      })
      return
    }
    if (p === '/api/bootstrap') {
      return sendJson(res, {
        version: 'v0.2.0-test',
        commit: 'abc12345',
        setup_needed: false,
        user: me,
        recordings: true,
        local_login: 'all',
        default_language: currentLang,
      })
    }
    if (p === '/api/me/prefs' || p === '/api/user/prefs') {
      return sendJson(res, {
        seq: 1,
        prefs: { lang: currentLang, theme: currentTheme, onboardingDismissed: true },
      })
    }
    if (p === '/api/me/tokens') return sendJson(res, [])
    if (p === '/api/hosts') return sendJson(res, hosts)
    if (p === '/api/hosts/1') return sendJson(res, hosts[0])
    if (p === '/api/hosts/2') return sendJson(res, hosts[1])
    if (p === '/api/shared') return sendJson(res, [])
    if (p === '/api/sessions') return sendJson(res, [])
    if (p === '/api/credentials') {
      return sendJson(res, [
        {
          id: 1,
          name: 'ops-ed25519',
          public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestHostFormKey',
          fingerprint: 'SHA256:abcdef123456',
          created_at: nowSec - 7200,
        },
      ])
    }
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/admin/settings') return sendJson(res, sysSettings)
    if (p === '/api/admin/security-policy') return sendJson(res, securityPolicy)
    if (p === '/api/admin/users') return sendJson(res, [])
    if (p === '/api/admin/sessions') return sendJson(res, [])
    if (p === '/api/admin/invites') return sendJson(res, [])
    if (p === '/api/admin/tokens') return sendJson(res, [])
    if (p === '/api/admin/audit') return sendJson(res, [])
    if (p === '/api/admin/reply-refusals') return sendJson(res, { records: [], total: 0, dropped: 0, max_records: 1000, retention_days: 14 })
    if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
    if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
    if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
    if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
    if (p === '/api/webhooks') return sendJson(res, { endpoints: [], allowed_prefixes: ['https://api.day.app/'], deliveries: [] })
    return sendJson(res, {})
  }
}

function createStaticAppServer(distDir, handleMockApi) {
  const resolvedDist = resolve(distDir)
  const indexHtml = readFileSync(join(resolvedDist, 'index.html'))
  const srv = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname
    if (p.startsWith('/api/')) {
      handleMockApi(req, res, url)
      return
    }
    let decoded = p
    try {
      decoded = decodeURIComponent(p)
    } catch {
      res.writeHead(400)
      res.end('Bad Request')
      return
    }
    const rel = decoded === '/' ? 'index.html' : decoded.replace(/^\/+/, '')
    const abs = resolve(resolvedDist, rel)
    if (abs.startsWith(resolvedDist + '/') && existsSync(abs) && statSync(abs).isFile()) {
      const mime = STATIC_MIME[extname(abs).toLowerCase()] || 'application/octet-stream'
      res.writeHead(200, {
        'Content-Type': mime,
        'Cache-Control': p.startsWith('/assets/') ? 'public, max-age=3600' : 'no-store',
      })
      res.end(readFileSync(abs))
      return
    }
    if (p.startsWith('/assets/')) {
      res.writeHead(404)
      res.end('Not Found')
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(indexHtml)
  })
  srv.on('upgrade', (_req, socket) => socket.destroy())
  return srv
}

const bin = findChromium()
if (!bin) {
  console.log('host-form-layout: skipped (Chromium not found)')
  process.exit(0)
}

const cacheBase = join(webDir, 'node_modules', '.cache', 'hostform-build')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
let tempBuildDir = ''
let distDir = join(webDir, 'dist')
if (!existsSync(join(distDir, 'index.html'))) {
  tempBuildDir = mkdtempSync(join(cacheBase, 'dist-'))
  await viteBuild({
    root: webDir,
    configFile: false,
    logLevel: 'silent',
    plugins: [react(), createSpeechWorkletPlugin(webDir)],
    build: {
      outDir: tempBuildDir,
      emptyOutDir: true,
      target: 'es2022',
      minify: false,
      reportCompressedSize: false,
      chunkSizeWarningLimit: 900,
    },
  })
  distDir = tempBuildDir
}

if (shotsDir) mkdirSync(shotsDir, { recursive: true })

const appServer = createStaticAppServer(distDir, createMockApiHandler())
await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
const appBaseUrl = `http://127.0.0.1:${appServer.address().port}`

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
  { stdio: ['ignore', 'pipe', 'pipe'] },
)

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

let ws = null
const savedShots = []
try {
  const cdpPort = new URL(wsUrl).port
  const pageTarget = await waitPageTarget(cdpPort)
  ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', (ev) => rej(new Error(`CDP WS error: ${ev?.message ?? 'error'}`)), { once: true })
  })
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(ev.data)
    if (msg.id && pending.has(msg.id)) {
      const { res, rej } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rej(new Error(msg.error.message))
      else res(msg.result)
    }
  })
  const cdp = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = nextId++
      pending.set(id, { res, rej })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJson = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
    if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
    return r.result.value
  }
  await cdp('Page.enable')
  // A headless window without focus fires no focus/blur events at all; a person's window has focus.
  await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
  await cdp('Runtime.enable')

  const setViewport = async (width, height, touch, theme = 'light') => {
    await cdp('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: touch ? 2 : 1,
      mobile: touch,
    })
    await cdp('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    await cdp('Emulation.setEmulatedMedia', {
      features: [
        ...(touch
          ? [
              { name: 'pointer', value: 'coarse' },
              { name: 'any-pointer', value: 'coarse' },
              { name: 'hover', value: 'none' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
            ]),
        { name: 'prefers-color-scheme', value: theme },
      ],
    })
    await waitViewportReady(evalJson, width, height, { mobile: touch })
  }

  const waitFor = async (cond, label, timeoutMs = 20000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      try {
        if (await evalJson(`Boolean(${cond})`)) return
      } catch {
        // transient
      }
      await new Promise((r) => setTimeout(r, 40))
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  const navigate = async (path, waitCond, label) => {
    await cdp('Page.navigate', { url: `${appBaseUrl}${path}` })
    await waitFor(waitCond, label)
    await new Promise((r) => setTimeout(r, 80))
  }

  const setAppState = async (theme, lang) => {
    await fetch(`${appBaseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ theme, lang }),
    })
    // Ensure localStorage prefs match theme/lang & dismiss onboarding before navigation
    if (await evalJson(`location.origin === ${JSON.stringify(appBaseUrl)}`).catch(() => false)) {
      await evalJson(`(() => {
        const p = { lang: ${JSON.stringify(lang)}, onboardingDismissed: true };
        localStorage.setItem('corral.prefs.1', JSON.stringify(p));
        localStorage.setItem('corral.prefs.last', JSON.stringify(p));
        localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
        localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
        document.documentElement.dataset.theme = ${JSON.stringify(theme)};
        document.documentElement.lang = ${JSON.stringify(lang)};
      })()`)
    }
  }

  const snap = async (filename) => {
    if (!shotsDir) return
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    const outPath = join(shotsDir, filename)
    writeFileSync(outPath, Buffer.from(data, 'base64'))
    savedShots.push(filename)
  }

  // Helper expression to measure chip visual & hit geometry
  const chipMeasureFn = `((el) => {
    const r = el.getBoundingClientRect();
    const after = getComputedStyle(el, '::after');
    const hasAfter = after.content && after.content !== 'none';
    const topExt = hasAfter ? -(parseFloat(after.top) || 0) : 0;
    const botExt = hasAfter ? -(parseFloat(after.bottom) || 0) : 0;
    const leftExt = hasAfter ? -(parseFloat(after.left) || 0) : 0;
    const rightExt = hasAfter ? -(parseFloat(after.right) || 0) : 0;
    const hitTop = r.top - topExt;
    const hitBottom = r.bottom + botExt;
    const hitLeft = r.left - leftExt;
    const hitRight = r.right + rightExt;
    return {
      text: (el.textContent || '').trim(),
      top: r.top,
      bottom: r.bottom,
      left: r.left,
      right: r.right,
      w: r.width,
      h: r.height,
      hitW: hitRight - hitLeft,
      hitH: hitBottom - hitTop,
      hitTop,
      hitBottom,
      hitLeft,
      hitRight,
      fontSize: parseFloat(getComputedStyle(el).fontSize),
    };
  })`

  const assertNoChipHitOverlap = (chips, ctx) => {
    for (let i = 0; i < chips.length; i++) {
      for (let j = i + 1; j < chips.length; j++) {
        const a = chips[i]
        const b = chips[j]
        const overlapX = Math.min(a.hitRight, b.hitRight) - Math.max(a.hitLeft, b.hitLeft)
        const overlapY = Math.min(a.hitBottom, b.hitBottom) - Math.max(a.hitTop, b.hitTop)
        assert.ok(
          overlapX <= 1 || overlapY <= 1,
          `${ctx}: chips "${a.text}" and "${b.text}" touch hit boxes overlap (${overlapX.toFixed(1)}x${overlapY.toFixed(1)})`,
        )
      }
    }
  }

  // Prime origin localStorage once
  await setViewport(390, 844, true)
  await setAppState('light', 'zh-CN')
  await navigate('/', `Boolean(document.querySelector('.hosts-head h1'))`, 'initial prime')
  await setAppState('light', 'zh-CN')

  const viewports = [
    { name: '390', width: 390, height: 844, touch: true },
    { name: '820', width: 820, height: 1180, touch: true },
    { name: '1440', width: 1440, height: 900, touch: false },
  ]

  for (const theme of ['light', 'dark']) {
    for (const vp of viewports) {
      const ctx = `[${theme} ${vp.name}]`
      await setViewport(vp.width, vp.height, vp.touch, theme)
      await setAppState(theme, 'zh-CN')

      // 1. Measure Hosts main page h1 top offset as baseline
      await navigate('/', `Boolean(document.querySelector('.hosts-head h1'))`, `${ctx} hosts main`)
      const hostsBaseline = await waitGeometryStable(
        evalJson,
        `(() => {
          const h1 = document.querySelector('.hosts-head h1');
          if (!h1) return null;
          return { h1Top: Math.round(h1.getBoundingClientRect().top) };
        })()`,
        `${ctx} hosts baseline`,
      )

      // 2. Add Host (/hosts/new)
      await navigate('/hosts/new', `Boolean(document.getElementById('h-addr') && document.getElementById('h-port'))`, `${ctx} add host`)
      const addHost = await waitGeometryStable(
        evalJson,
        `(() => {
          const h1 = document.querySelector('.page-head h1');
          const addr = document.getElementById('h-addr');
          const port = document.getElementById('h-port');
          const user = document.getElementById('h-user');
          const hint = document.getElementById('h-user-desc');
          if (!h1 || !addr || !port || !user || !hint) return null;
          const addrR = addr.getBoundingClientRect();
          const portR = port.getBoundingClientRect();
          const userR = user.getBoundingClientRect();
          const hintR = hint.getBoundingClientRect();
          const portField = port.closest('.field');
          const portChips = portField ? portField.querySelectorAll('.preset-chip').length : -1;
          const measureChip = ${chipMeasureFn};
          const userChips = [...document.querySelectorAll('.host-preset-chips > .preset-chip')].map(measureChip);
          const allControls = [...document.querySelectorAll('main input, main button, main select, main .preset-chip')];
          const maxRight = Math.max(...allControls.map((el) => el.getBoundingClientRect().right), 0);
          const addrCs = getComputedStyle(addr);
          const canvas = document.createElement('canvas');
          const c2d = canvas.getContext('2d');
          c2d.font = addrCs.font || (addrCs.fontSize + ' ' + addrCs.fontFamily);
          const placeholderW = c2d.measureText(addr.placeholder).width;
          const addrInnerW = addrR.width - parseFloat(addrCs.paddingLeft) - parseFloat(addrCs.paddingRight) - parseFloat(addrCs.borderLeftWidth) - parseFloat(addrCs.borderRightWidth);
          return {
            bodyBg: getComputedStyle(document.body).backgroundColor,
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            maxRight,
            h1Top: Math.round(h1.getBoundingClientRect().top),
            addrTop: addrR.top,
            addrBottom: addrR.bottom,
            portTop: portR.top,
            portBottom: portR.bottom,
            portValue: port.value,
            portChips,
            addrPlaceholder: addr.placeholder,
            placeholderW,
            addrInnerW,
            userInputH: userR.height,
            userFontSize: parseFloat(getComputedStyle(user).fontSize),
            userDescribedBy: user.getAttribute('aria-describedby'),
            hintTop: hintR.top,
            userChips,
          };
        })()`,
        `${ctx} add host geometry`,
      )

      const expectedBg = theme === 'dark' ? 'rgb(15, 17, 21)' : 'rgb(255, 255, 255)'
      assert.equal(addHost.bodyBg, expectedBg, `${ctx} theme actually applied (${addHost.bodyBg} vs ${expectedBg})`)
      assert.ok(addHost.placeholderW <= addHost.addrInnerW + 1, `${ctx} add-host address placeholder fits without clipping (${addHost.placeholderW.toFixed(1)} <= ${addHost.addrInnerW.toFixed(1)})`)

      assert.ok(addHost.scrollWidth <= addHost.innerWidth + 1, `${ctx} add-host no horizontal overflow (${addHost.scrollWidth} > ${addHost.innerWidth})`)
      assert.ok(addHost.maxRight <= addHost.innerWidth + 1, `${ctx} add-host no element past viewport right (${addHost.maxRight} > ${addHost.innerWidth})`)
      assert.ok(Math.abs(addHost.addrTop - addHost.portTop) <= 1, `${ctx} add-host addr/port top aligned (${addHost.addrTop} vs ${addHost.portTop})`)
      assert.ok(Math.abs(addHost.addrBottom - addHost.portBottom) <= 1, `${ctx} add-host addr/port bottom aligned (${addHost.addrBottom} vs ${addHost.portBottom})`)
      assert.equal(addHost.portValue, '22', `${ctx} add-host port defaults to 22`)
      assert.equal(addHost.portChips, 0, `${ctx} add-host port has no preset chips`)
      assert.doesNotMatch(addHost.addrPlaceholder, /@|:22/, `${ctx} add-host address placeholder is host-only`)
      assert.equal(addHost.userChips.length, 4, `${ctx} add-host renders 4 username chips`)
      assert.equal(addHost.userDescribedBy, 'h-user-desc', `${ctx} add-host username input aria-describedby points to hint`)
      for (const ch of addHost.userChips) {
        assert.ok(ch.h <= addHost.userInputH - 8, `${ctx} add-host chip "${ch.text}" height (${ch.h}) visibly shorter than input (${addHost.userInputH})`)
        assert.ok(ch.fontSize < addHost.userFontSize, `${ctx} add-host chip font (${ch.fontSize}) smaller than input (${addHost.userFontSize})`)
        if (vp.touch) {
          assert.ok(ch.hitH >= 32 && ch.hitW >= 32, `${ctx} add-host chip "${ch.text}" touch target >= 32px (${ch.hitW}x${ch.hitH})`)
        }
        assert.ok(ch.right <= addHost.innerWidth + 1, `${ctx} add-host chip "${ch.text}" stays inside viewport`)
        assert.ok(addHost.hintTop >= ch.bottom - 1, `${ctx} add-host username hint sits below suggestion chips`)
      }
      assertNoChipHitOverlap(addHost.userChips, `${ctx} add-host username chips`)
      assert.ok(
        addHost.h1Top <= hostsBaseline.h1Top + 1,
        `${ctx} add-host title top (${addHost.h1Top}) must not exceed Hosts main page title top (${hostsBaseline.h1Top})`,
      )

      await snap(`host-add-${vp.name}-${theme}.png`)

      // Verify paste user@host:port auto-split still works on 390 light
      if (theme === 'light' && vp.name === '390') {
        // As a person does it: focus the field, put the text in, leave with Tab.
        await evalJson(`(() => { const a = document.getElementById('h-addr'); a.focus(); a.select(); return document.activeElement === a })()`)
        await cdp('Input.insertText', { text: 'alice@dev.example.com:2222' })
        const key = { key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 }
        await cdp('Input.dispatchKeyEvent', { type: 'rawKeyDown', ...key })
        await cdp('Input.dispatchKeyEvent', { type: 'keyUp', ...key })
        const readSplit = () => evalJson(`({
          address: document.getElementById('h-addr').value,
          username: document.getElementById('h-user').value,
          port: document.getElementById('h-port').value,
        })`)
        let splitRes = await readSplit()
        for (const until = Date.now() + 5000; splitRes.username !== 'alice' && Date.now() < until; ) {
          await new Promise((r) => setTimeout(r, 50))
          splitRes = await readSplit()
        }
        assert.deepEqual(splitRes, { address: 'dev.example.com', username: 'alice', port: '2222' }, 'splitAddress still splits user@host:port on blur')
      }

      // 3. Edit Host (/hosts/1/edit)
      await navigate('/hosts/1/edit', `Boolean(document.getElementById('h-addr') && document.getElementById('h-addr').value === '10.0.0.12')`, `${ctx} edit host`)
      const editHost = await waitGeometryStable(
        evalJson,
        `(() => {
          const h1 = document.querySelector('.page-head h1');
          const addr = document.getElementById('h-addr');
          const port = document.getElementById('h-port');
          const user = document.getElementById('h-user');
          if (!h1 || !addr || !port || !user) return null;
          const addrR = addr.getBoundingClientRect();
          const portR = port.getBoundingClientRect();
          const userR = user.getBoundingClientRect();
          const portField = port.closest('.field');
          const portChips = portField ? portField.querySelectorAll('.preset-chip').length : -1;
          const measureChip = ${chipMeasureFn};
          const userChips = [...document.querySelectorAll('.host-preset-chips > .preset-chip')].map(measureChip);
          return {
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            h1Top: Math.round(h1.getBoundingClientRect().top),
            addrTop: addrR.top,
            addrBottom: addrR.bottom,
            portTop: portR.top,
            portBottom: portR.bottom,
            portChips,
            userInputH: userR.height,
            userChips,
          };
        })()`,
        `${ctx} edit host geometry`,
      )
      assert.ok(editHost.scrollWidth <= editHost.innerWidth + 1, `${ctx} edit-host no horizontal overflow`)
      assert.ok(Math.abs(editHost.addrTop - editHost.portTop) <= 1, `${ctx} edit-host addr/port top aligned`)
      assert.ok(Math.abs(editHost.addrBottom - editHost.portBottom) <= 1, `${ctx} edit-host addr/port bottom aligned`)
      assert.equal(editHost.portChips, 0, `${ctx} edit-host port has no preset chips`)
      assert.ok(editHost.h1Top <= hostsBaseline.h1Top + 1, `${ctx} edit-host title top (${editHost.h1Top}) <= Hosts (${hostsBaseline.h1Top})`)
      for (const ch of editHost.userChips) {
        assert.ok(ch.h <= editHost.userInputH - 8, `${ctx} edit-host chip shorter than input`)
      }
      await snap(`host-edit-${vp.name}-${theme}.png`)

      // 4. Settings -> Terminal (font-preset-chip + subpage header top check on phone)
      await navigate('/settings/terminal', `Boolean(document.querySelector('.font-preset-chip'))`, `${ctx} settings terminal`)
      const settingsTerm = await waitGeometryStable(
        evalJson,
        `(() => {
          const chips = [...document.querySelectorAll('.font-preset-chip')].map(${chipMeasureFn});
          const stepperBtn = document.querySelector('.stepper .icon-btn');
          const h1 = document.querySelector('.settings-mobile-head h1');
          const mobileHead = document.querySelector('.settings-mobile-head');
          if (!chips.length || !stepperBtn) return null;
          return {
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            stepperH: stepperBtn.getBoundingClientRect().height,
            mobileHeadTop: mobileHead ? Math.round(mobileHead.getBoundingClientRect().top) : null,
            h1Top: h1 ? Math.round(h1.getBoundingClientRect().top) : null,
            chips,
          };
        })()`,
        `${ctx} settings terminal geometry`,
      )
      assert.ok(settingsTerm.scrollWidth <= settingsTerm.innerWidth + 1, `${ctx} settings-terminal no horizontal overflow`)
      if (vp.name === '390' && settingsTerm.mobileHeadTop !== null) {
        assert.ok(settingsTerm.mobileHeadTop <= 10, `${ctx} settings-mobile-head starts near top (${settingsTerm.mobileHeadTop})`)
      }
      for (const ch of settingsTerm.chips) {
        assert.ok(ch.h < settingsTerm.stepperH, `${ctx} font-preset-chip (${ch.h}) shorter than stepper button (${settingsTerm.stepperH})`)
        if (vp.touch) assert.ok(ch.hitH >= 32 && ch.hitW >= 32, `${ctx} font-preset-chip touch target >= 32px`)
        assert.ok(ch.right <= settingsTerm.innerWidth + 1, `${ctx} font-preset-chip inside viewport`)
      }
      assertNoChipHitOverlap(settingsTerm.chips, `${ctx} settings font-preset-chips`)
      await snap(`settings-terminal-${vp.name}-${theme}.png`)

      // 5. AdminSystemSettings -> Storage (numeric .preset-chip)
      await navigate('/settings/sysconf/storage', `Boolean(document.querySelector('.admin-sys-presets > .preset-chip'))`, `${ctx} admin storage`)
      const adminStorage = await waitGeometryStable(
        evalJson,
        `(() => {
          const groups = [...document.querySelectorAll('.admin-sys-presets')];
          if (!groups.length) return null;
          const measureChip = ${chipMeasureFn};
          return {
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            groups: groups.map((g) => ({
              wrap: g.getBoundingClientRect(),
              chips: [...g.querySelectorAll(':scope > .preset-chip')].map(measureChip),
            })),
          };
        })()`,
        `${ctx} admin storage geometry`,
      )
      assert.ok(adminStorage.scrollWidth <= adminStorage.innerWidth + 1, `${ctx} admin-storage no horizontal overflow`)
      const expectedInputH = vp.touch ? 44 : 36
      for (const grp of adminStorage.groups) {
        assert.ok(grp.chips.length >= 2, `${ctx} admin-storage preset group has chips`)
        for (const ch of grp.chips) {
          assert.ok(ch.h <= expectedInputH - 8, `${ctx} admin-storage chip "${ch.text}" (${ch.h}) shorter than input (${expectedInputH})`)
          if (vp.touch) assert.ok(ch.hitH >= 32 && ch.hitW >= 32, `${ctx} admin-storage chip touch target >= 32px`)
          assert.ok(ch.right <= adminStorage.innerWidth + 1, `${ctx} admin-storage chip inside viewport`)
        }
        assertNoChipHitOverlap(grp.chips, `${ctx} admin-storage chips`)
      }
      await snap(`admin-storage-${vp.name}-${theme}.png`)

      // 6. AdminSystemSettings -> Features (webhook quick-add .admin-sys-presets.is-wrap > .preset-chip)
      await navigate('/settings/sysconf/features', `Boolean(document.querySelector('.admin-sys-presets.is-wrap > .preset-chip'))`, `${ctx} admin features`)
      const adminFeatures = await waitGeometryStable(
        evalJson,
        `(() => {
          const wrap = document.querySelector('.admin-sys-presets.is-wrap');
          const ta = document.querySelector('.admin-sys-prefixes-input');
          if (!wrap || !ta) return null;
          const chips = [...wrap.querySelectorAll(':scope > .preset-chip')].map(${chipMeasureFn});
          return {
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            wrapRight: wrap.getBoundingClientRect().right,
            chips,
          };
        })()`,
        `${ctx} admin features geometry`,
      )
      assert.ok(adminFeatures.scrollWidth <= adminFeatures.innerWidth + 1, `${ctx} admin-features no horizontal overflow`)
      assert.ok(adminFeatures.chips.length >= 4, `${ctx} admin-features renders webhook preset chips`)
      for (const ch of adminFeatures.chips) {
        assert.ok(ch.h <= expectedInputH - 8, `${ctx} admin-features webhook chip "${ch.text}" (${ch.h}) shorter than input (${expectedInputH})`)
        assert.equal(Math.round(ch.h), Math.round(adminFeatures.chips[0].h), `${ctx} admin-features webhook chips have uniform height`)
        if (vp.touch) assert.ok(ch.hitH >= 32 && ch.hitW >= 32, `${ctx} admin-features webhook chip touch target >= 32px`)
        assert.ok(ch.right <= adminFeatures.wrapRight + 1, `${ctx} admin-features webhook chip stays inside wrap`)
      }
      assertNoChipHitOverlap(adminFeatures.chips, `${ctx} admin-features webhook chips`)
      await snap(`admin-features-${vp.name}-${theme}.png`)

      // 7. CustomKeys dialog (.ck-preset-chip)
      await navigate('/settings/touch/keybar', `Boolean(document.querySelector('.kl-add-actions > button.btn:not(.kl-builtin-btn)'))`, `${ctx} custom keys page`)
      await evalJson(`document.querySelector('.kl-add-actions > button.btn:not(.kl-builtin-btn)').click()`)
      await waitFor(`Boolean(document.querySelector('.ck-preset-chip') && document.getElementById('ck-label'))`, `${ctx} custom keys dialog`)
      const customKeys = await waitGeometryStable(
        evalJson,
        `(() => {
          const dlg = document.querySelector('.ck-dialog');
          const inp = document.getElementById('ck-label');
          const chips = [...document.querySelectorAll('.ck-preset-chip')].map(${chipMeasureFn});
          if (!dlg || !inp || !chips.length) return null;
          const dlgR = dlg.getBoundingClientRect();
          return {
            innerWidth: window.innerWidth,
            scrollWidth: document.documentElement.scrollWidth,
            dlgRight: dlgR.right,
            inputH: inp.getBoundingClientRect().height,
            chips,
          };
        })()`,
        `${ctx} custom keys dialog geometry`,
      )
      assert.ok(customKeys.scrollWidth <= customKeys.innerWidth + 1, `${ctx} custom-keys no horizontal overflow`)
      for (const ch of customKeys.chips) {
        assert.ok(ch.h <= customKeys.inputH - 8, `${ctx} ck-preset-chip "${ch.text}" (${ch.h}) shorter than input (${customKeys.inputH})`)
        if (vp.touch) assert.ok(ch.hitH >= 32 && ch.hitW >= 32, `${ctx} ck-preset-chip touch target >= 32px`)
        assert.ok(ch.right <= customKeys.dlgRight + 1, `${ctx} ck-preset-chip stays inside dialog`)
      }
      assertNoChipHitOverlap(customKeys.chips, `${ctx} custom-keys preset chips`)
      await snap(`custom-keys-${vp.name}-${theme}.png`)
    }
  }

  // Also check English locale on 390 light Add Host to verify English placeholder & layout
  await setViewport(390, 844, true)
  await setAppState('light', 'en')
  await navigate('/hosts/new', `Boolean(document.getElementById('h-addr'))`, 'en 390 add host')
  const enCheck = await waitGeometryStable(
    evalJson,
    `(() => {
      const addr = document.getElementById('h-addr');
      const port = document.getElementById('h-port');
      if (!addr || !port) return null;
      return {
        lang: document.documentElement.lang,
        placeholder: addr.placeholder,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
        topDelta: Math.abs(addr.getBoundingClientRect().top - port.getBoundingClientRect().top),
      };
    })()`,
    'en 390 add host geometry',
  )
  assert.match(enCheck.placeholder, /dev\.example\.com/, `en placeholder uses host example (got "${enCheck.placeholder}")`)
  assert.doesNotMatch(enCheck.placeholder, /@|:22/, `en placeholder has no user/port (got "${enCheck.placeholder}")`)
  assert.ok(enCheck.scrollWidth <= enCheck.innerWidth + 1, 'en 390 add-host no horizontal overflow')
  assert.ok(enCheck.topDelta <= 1, 'en 390 add-host addr/port aligned')

  console.log(`host-form-layout: all geometry checks passed (390/820/1440 x light/dark + en 390${savedShots.length ? `, ${savedShots.length} screenshots saved` : ''})`)
} finally {
  if (ws && ws.readyState === WebSocket.OPEN) ws.close()
  proc.kill('SIGKILL')
  await new Promise((r) => appServer.close(r))
  removeDirSafe(chromeUserDataDir)
  if (tempBuildDir) removeDirSafe(tempBuildDir)
}
