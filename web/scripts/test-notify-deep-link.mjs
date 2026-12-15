import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import react from '@vitejs/plugin-react'
import ts from 'typescript-api'
import { build as viteBuild } from 'vite'
import { waitPageTarget } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

const readSrc = (rel) => readFileSync(resolve(here, rel), 'utf8')

// ---------------------------------------------------------------------------
// 1. Unit tests for stable identity parsing/matching, missing-state classifier,
//    alert title fallback, and peerHref.
// ---------------------------------------------------------------------------
async function runUnitChecks() {
  const i18nStub = toDataUrl(`export const t = (k) => k\n`)
  const sessionNameUrl = toDataUrl(
    transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nStub}'`),
  )
  const missingStateUrl = toDataUrl(transpile(readSrc('../src/terminal/agentMissingState.ts')))
  const peerSenderUrl = toDataUrl(transpile(readSrc('../src/terminal/peerSender.ts')))

  const sn = await import(sessionNameUrl)
  const ms = await import(missingStateUrl)
  const ps = await import(peerSenderUrl)

  // buildAgentAddress / parseStableSessionIdentity / sessionMatchesStableIdentity
  const herdrDefUrl = sn.buildAgentAddress({
    s: 'aaaa1111aaaa1111aaaa1111aaaa1111',
    pane: 'w1:p2',
    session: { host_id: 7, persistence: 'herdr', mux_session: '' },
  })
  assert.equal(herdrDefUrl, '/agents?s=aaaa1111aaaa1111aaaa1111aaaa1111&pane=w1%3Ap2&host=7&mux=herdr&mux_session=default')
  const parsedHerdrDef = sn.parseStableSessionIdentity(new URL(herdrDefUrl, 'https://corral.local').searchParams)
  assert.deepEqual(parsedHerdrDef, { host: 7, mux: 'herdr', muxSession: 'default' })
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 7, persistence: 'herdr', mux_session: '' }, parsedHerdrDef), true)
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 7, persistence: 'herdr', mux_session: 'default' }, parsedHerdrDef), true)
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 7, persistence: 'herdr', mux_session: 'other' }, parsedHerdrDef), false)
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 8, persistence: 'herdr', mux_session: 'default' }, parsedHerdrDef), false)
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 7, persistence: 'tmux', mux_session: 'default' }, parsedHerdrDef), false)

  const tmuxUrl = sn.buildAgentAddress({
    s: 'bbbb2222bbbb2222bbbb2222bbbb2222',
    pane: '%3',
    session: { host_id: 12, persistence: 'tmux', mux_session: 'dev' },
  })
  assert.equal(tmuxUrl, '/agents?s=bbbb2222bbbb2222bbbb2222bbbb2222&pane=%253&host=12&mux=tmux&mux_session=dev')
  const parsedTmux = sn.parseStableSessionIdentity(new URL(tmuxUrl, 'https://corral.local').searchParams)
  assert.deepEqual(parsedTmux, { host: 12, mux: 'tmux', muxSession: 'dev' })
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 12, persistence: 'tmux', mux_session: 'dev' }, parsedTmux), true)
  assert.equal(sn.sessionMatchesStableIdentity({ host_id: 12, persistence: 'tmux', mux_session: 'ops' }, parsedTmux), false)

  // Missing host or empty tmux session name is rejected as incomplete identity.
  assert.equal(sn.parseStableSessionIdentity(new URLSearchParams('mux=herdr&mux_session=default')), undefined)
  assert.equal(sn.parseStableSessionIdentity(new URLSearchParams('host=12&mux=tmux&mux_session=')), undefined)

  // peerHref includes stable identity when hostId + persistence are provided.
  assert.equal(
    ps.peerHref('sess-1', 'w1:p2', { hostId: 5, persistence: 'herdr', muxSession: '' }),
    '/agents?s=sess-1&pane=w1%3Ap2&host=5&mux=herdr&mux_session=default',
  )
  assert.equal(ps.peerHref('sess-1', 'w1:p2'), '/agents?s=sess-1&pane=w1%3Ap2')

  // classifyMissingAgentView returns 'session_gone' for explicitMissing across desktop/tablet/phone.
  const baseMissing = {
    sessionsLoaded: true,
    initialFailed: false,
    stack: false,
    screen: 'chat',
    isFocused: true,
    hasEntry: false,
    hasPick: true,
    hasFrontTab: true,
    hadTabs: true,
    hasAnyEntries: true,
    waiting: false,
    holding: false,
    gaveUp: false,
    closedLocally: false,
    nonFocusedEnded: false,
  }
  assert.equal(ms.classifyMissingAgentView({ ...baseMissing, explicitMissing: true }), 'session_gone')
  assert.equal(ms.classifyMissingAgentView({ ...baseMissing, stack: true, hasFrontTab: false, hadTabs: false, explicitMissing: true }), 'session_gone')
  assert.equal(
    ms.classifyMissingAgentView({ ...baseMissing, pickedSessionState: 'reconnecting', explicitMissing: true }),
    'reconnecting',
  )
  assert.equal(ms.classifyMissingAgentView({ ...baseMissing, waiting: true, explicitMissing: true }), 'waiting')
  assert.equal(ms.classifyMissingAgentView({ ...baseMissing, explicitMissing: false }), 'ended')

  // resolveAlertAgentTitle falls back to stable identity when s is stale.
  const apiStub = toDataUrl(`export const api = async () => []\n`)
  const prefsStub = toDataUrl(`export const getPrefs = () => ({ notifySubagents: 'needs' }); export const usePrefs = getPrefs\n`)
  const pushStub = toDataUrl(
    `export const isPushConnected = () => false; export const isPushHostCovered = () => false; export const onPushAgents = () => () => {}; export const onPushStateChange = () => () => {}; export const watchPushHosts = () => () => {}\n`,
  )
  const pushLogicStub = toDataUrl(
    `export const agentsNextPollDelay = () => 3000; export const allVisibleHostsCovered = () => false; export const createAgentsHintCoalescer = () => ({ bump: () => {}, clear: () => {} })\n`,
  )
  const askScreenStub = toDataUrl(`export const readAskScreen = () => null\n`)
  const menuStub = toDataUrl(`export const asksQuestion = () => false; export const choices = () => []; export const codexAsk = () => null; export const devinAsk = () => null; export const promptBlock = () => null; export const question = () => ''\n`)
  const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
  const tmuxRowUrl = toDataUrl(
    transpile(readSrc('../src/terminal/tmuxRow.ts'))
      .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenStub}'`)
      .replace(/from\s+['"]\.\/menu['"]/, `from '${menuStub}'`),
  )
  const agentsUrl = toDataUrl(
    transpile(readSrc('../src/terminal/agents.ts'))
      .replace(/from\s+['"]react['"]/, `from '${toDataUrl('export const useEffect = () => {}; export const useState = (x) => [typeof x === "function" ? x() : x, () => {}]\n')}'`)
      .replace(/from\s+['"]\.\.\/api['"]/, `from '${apiStub}'`)
      .replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`)
      .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushStub}'`)
      .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushLogicStub}'`)
      .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
      .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
      .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`),
  )
  const ag = await import(agentsUrl)
  ag.noteSessions([
    {
      id: 'bbbb2222bbbb2222bbbb2222bbbb2222',
      host_id: 2,
      host_name: 'gpu-01',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'model',
      created_at: 1000,
      viewers: 0,
      cols: 120,
      rows: 40,
      title: 'model',
      meta: {
        t: 'herdr',
        workspaces: [
          {
            id: 'w2',
            label: 'Hainanese Model',
            agents: [
              { pane_id: 'w2:p1', agent: 'claude', status: 'blocked', title: 'Hainanese Model', cwd: '/work/model', since: 1000 },
            ],
          },
        ],
      },
    },
  ])
  assert.equal(
    ag.resolveAlertAgentTitle('/agents?s=deadbeefdeadbeefdeadbeefdeadbeef&pane=w2%3Ap1&host=2&mux=herdr&mux_session=model'),
    'Hainanese Model',
  )
  assert.equal(
    ag.resolveAlertAgentTitle('/agents?s=deadbeefdeadbeefdeadbeefdeadbeef&pane=w2%3Ap1&host=9&mux=herdr&mux_session=gone'),
    undefined,
  )
  console.log('notify-deep-link unit checks: ok')
}

// ---------------------------------------------------------------------------
// 2. Real browser tests (390 phone, 820 tablet, 1440 desktop) covering:
//    - Direct URL with stale session ID + stable identity -> opens right agent
//    - Direct URL with deleted/nonexistent session -> shows explicit message & back-to-list
//    - Service Worker message path ({ t: 'open', url }) for BOTH cases
//    - Normal /agents entry without s -> restores last opened agent (or phone list)
// ---------------------------------------------------------------------------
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

async function runBrowserChecks() {
  if (typeof WebSocket !== 'function') {
    if (process.env.SCREENSHOT_DIR) {
      throw new Error('WebSocket global is required when SCREENSHOT_DIR is set (use Node 22+ or --experimental-websocket)')
    }
    console.log('notify-deep-link browser checks: skipped (no WebSocket global on this Node runtime)')
    return
  }
  const bin = findChromium()
  if (!bin) {
    console.log('notify-deep-link browser checks: skipped (no Chromium found)')
    return
  }

  const screenshotDir = process.env.SCREENSHOT_DIR ? resolve(process.env.SCREENSHOT_DIR) : ''
  if (screenshotDir) mkdirSync(screenshotDir, { recursive: true })

  const cacheBase = join(webDir, 'node_modules', '.cache', 'notify-deep-link-test')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  let tempDistDir = ''
  let distDir = resolve(webDir, 'dist')
  if (!existsSync(join(distDir, 'index.html'))) {
    tempDistDir = mkdtempSync(join(cacheBase, 'dist-'))
    await viteBuild({
      root: webDir,
      configFile: false,
      logLevel: 'silent',
      plugins: [react(), createSpeechWorkletPlugin(webDir)],
      build: {
        outDir: tempDistDir,
        emptyOutDir: true,
        target: 'es2022',
        minify: false,
        reportCompressedSize: false,
        chunkSizeWarningLimit: 900,
      },
    })
    distDir = tempDistDir
  }

  const nowSec = Math.floor(Date.now() / 1000)
  const sessCorral = 'aaaa1111aaaa1111aaaa1111aaaa1111'
  const sessModel = 'bbbb2222bbbb2222bbbb2222bbbb2222'
  const staleSid = 'deadbeefdeadbeefdeadbeefdeadbeef'
  const deletedSid = '99999999999999999999999999999999'

  const sessionsPayload = [
    {
      id: sessCorral,
      host_id: 1,
      host_name: 'mac-mini',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'default',
      created_at: nowSec - 120,
      viewers: 0,
      cols: 120,
      rows: 40,
      title: 'Corral Dev',
      meta: {
        t: 'herdr',
        focused_pane: 'w1:p1',
        workspaces: [
          {
            id: 'w1',
            label: 'Corral Dev',
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'Corral Dev',
                cwd: '/home/ihainan/corral',
                session: 'sid-corral',
                since: (nowSec - 60) * 1000,
                round: 1,
              },
            ],
          },
        ],
      },
    },
    {
      id: sessModel,
      host_id: 2,
      host_name: 'gpu-01',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'model',
      created_at: nowSec - 110,
      viewers: 0,
      cols: 120,
      rows: 40,
      title: 'Hainanese Model',
      meta: {
        t: 'herdr',
        focused_pane: 'w2:p1',
        workspaces: [
          {
            id: 'w2',
            label: 'Hainanese Model',
            agents: [
              {
                pane_id: 'w2:p1',
                agent: 'claude',
                status: 'blocked',
                title: 'Hainanese Model',
                cwd: '/home/ihainan/hainanese-model',
                session: 'sid-model',
                since: (nowSec - 30) * 1000,
                round: 2,
              },
            ],
          },
        ],
      },
    },
  ]

  let currentLang = 'zh-CN'
  let currentTheme = 'light'

  const sendJson = (res, obj, status = 200) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', Connection: 'close' })
    res.end(JSON.stringify(obj))
  }

  let appServer = null
  let proc = null
  let ws = null
  try {
    const indexHtml = readFileSync(join(distDir, 'index.html'))
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      if (p.startsWith('/api/')) {
        if (p === '/api/bootstrap') {
          return sendJson(res, {
            version: 'v0.2.0-test',
            commit: 'test',
            setup_needed: false,
            exited_agents: false,
            user: { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false },
            recordings: false,
            local_login: 'all',
            default_language: currentLang,
          })
        }
        if (p === '/api/me') {
          return sendJson(res, { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true, totp: false, must_change_password: false, mfa_required: false })
        }
        if (p === '/api/prefs') return sendJson(res, { theme: currentTheme })
        if (p === '/api/hosts') {
          return sendJson(res, [
            { id: 1, name: 'mac-mini', address: '127.0.0.1', port: 22, username: 'alice', auth: 'key', host_key_trusted: true },
            { id: 2, name: 'gpu-01', address: '127.0.0.2', port: 22, username: 'alice', auth: 'key', host_key_trusted: true },
          ])
        }
        if (p === '/api/sessions') return sendJson(res, sessionsPayload)
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
        if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
        if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
        const convoM = /^\/api\/sessions\/([^/]+)\/conversation$/.exec(p)
        if (convoM) {
          const sid = convoM[1]
          const isModel = sid === sessModel
          const label = isModel ? 'Hainanese Model response ready' : 'Corral Dev workspace active'
          return sendJson(res, {
            available: true,
            bind: {
              agent: 'claude',
              session: isModel ? 'sid-model' : 'sid-corral',
              cwd: isModel ? '/home/ihainan/hainanese-model' : '/home/ihainan/corral',
              pid: isModel ? 5200 : 4100,
              start: 100,
              pane: isModel ? 'w2:p1' : 'w1:p1',
              title: isModel ? 'Hainanese Model' : 'Corral Dev',
            },
            entries: [
              { id: 'u-1', seq: 1, role: 'user', ts: '2026-12-15T07:00:00Z', parts: [{ kind: 'text', text: isModel ? 'Run Hainanese Model evaluation' : 'Check Corral Dev build' }] },
              { id: 'a-2', seq: 2, role: 'assistant', ts: '2026-12-15T07:00:05Z', parts: [{ kind: 'text', text: label }] },
            ],
            gen: 1,
            rev: 1,
            older: false,
          })
        }
        if (/^\/api\/sessions\/[^/]+\/(?:herdr\/panes\/[^/]+\/screen|conversation\/screen)$/.test(p)) {
          return sendJson(res, { text: 'Proceed with model evaluation?\n❯ 1. Yes\n  2. No', digest: 'dig-model-1' })
        }
        return sendJson(res, {})
      }
      const rel = p === '/' ? 'index.html' : decodeURIComponent(p).replace(/^\/+/, '')
      const abs = resolve(distDir, rel)
      if (abs.startsWith(distDir + '/') && existsSync(abs) && statSync(abs).isFile()) {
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
      ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${chromeUserDataDir}`, '--remote-debugging-port=0', 'about:blank'],
      { stdio: ['ignore', 'pipe', 'pipe'] },
    )
    let stderr = ''
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timeout: ${stderr}`)), 30000)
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
    const pageErrors = []
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data))
      if (msg.method === 'Runtime.exceptionThrown') {
        pageErrors.push(msg.params?.exceptionDetails?.exception?.description || msg.params?.exceptionDetails?.text || JSON.stringify(msg.params))
      }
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
    const evalJS = async (expression) => {
      const r = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || JSON.stringify(r.exceptionDetails))
      return r.result?.value
    }
    const waitFor = async (fnExpr, label, timeoutMs = 10000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        const val = await evalJS(fnExpr)
        if (val) return val
        await new Promise((r) => setTimeout(r, 80))
      }
      const diag = await evalJS(`({ href: location.href, text: document.body?.innerText?.slice(0, 600) || '', html: document.body?.innerHTML?.slice(0, 600) || '' })`)
      throw new Error(`Timed out waiting for ${label}; diag=${JSON.stringify(diag)}; errors=${JSON.stringify(pageErrors)}`)
    }
    const saveShot = async (name) => {
      if (!screenshotDir) return
      const { data } = await send('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(screenshotDir, `${name}.png`), Buffer.from(data, 'base64'))
    }
    const setViewport = async (width, height, mobile) => {
      await send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 2,
        mobile,
        screenWidth: width,
        screenHeight: height,
      })
    }
    const navigateTo = async (url) => {
      await send('Page.navigate', { url })
      await new Promise((r) => setTimeout(r, 250))
    }

    await send('Page.enable')
    await send('Runtime.enable')
    // Seed origin first so we can configure localStorage cleanly.
    await setViewport(1440, 900, false)
    await navigateTo(`${baseUrl}/agents`)
    await waitFor(`document.body && document.body.innerText.length > 0`, 'initial boot')

    const viewports = [
      { name: 'phone-390', width: 390, height: 844, mobile: true },
      { name: 'tablet-820', width: 820, height: 1180, mobile: false },
      { name: 'desktop-1440', width: 1440, height: 900, mobile: false },
    ]

    for (const vp of viewports) {
      currentLang = 'zh-CN'
      currentTheme = 'light'
      await setViewport(vp.width, vp.height, vp.mobile)
      await evalJS(`(() => {
        localStorage.clear();
        sessionStorage.clear();
        localStorage.setItem('corral.lang', 'zh-CN');
        localStorage.setItem('corral.theme', 'light');
        // Seed Corral Dev as last opened so a silent fallback would be caught immediately.
        localStorage.setItem('corral.u.1.agentsPick', JSON.stringify({
          s: ${JSON.stringify(sessCorral)},
          pane: 'w1:p1',
          key: '1||w1:p1',
        }));
      })()`)

      // --- Path 1: Direct URL with stale session ID + stable identity -> opens Hainanese Model ---
      const staleModelUrl = `${baseUrl}/agents?s=${staleSid}&pane=w2%3Ap1&host=2&mux=herdr&mux_session=model`
      await navigateTo(staleModelUrl)
      await waitFor(`document.body.innerText.includes('Hainanese Model response ready')`, `${vp.name} direct stale->model`)
      const afterStaleUrl = await evalJS(`location.search`)
      assert.ok(afterStaleUrl.includes(`s=${sessModel}`), `${vp.name}: URL should update to live session id, got ${afterStaleUrl}`)
      assert.ok(afterStaleUrl.includes('host=2') && afterStaleUrl.includes('mux=herdr') && afterStaleUrl.includes('mux_session=model'), `${vp.name}: URL should retain stable identity, got ${afterStaleUrl}`)
      assert.equal(await evalJS(`document.body.innerText.includes('Corral Dev workspace active')`), false, `${vp.name}: must not open Corral Dev`)
      await saveShot(`${vp.name}-direct-recovered`)

      // --- Path 2: Service Worker message path ({ t: 'open', url }) ---
      // First switch to Corral Dev via direct URL, then deliver SW message with stale ID + stable identity for Hainanese Model.
      await navigateTo(`${baseUrl}/agents?s=${sessCorral}&pane=w1%3Ap1&host=1&mux=herdr&mux_session=default`)
      await waitFor(`document.body.innerText.includes('Corral Dev workspace active')`, `${vp.name} switch to Corral Dev`)
      await evalJS(`(() => {
        navigator.serviceWorker.dispatchEvent(new MessageEvent('message', {
          data: { t: 'open', url: ${JSON.stringify(staleModelUrl)} },
        }))
      })()`)
      await waitFor(`document.body.innerText.includes('Hainanese Model response ready')`, `${vp.name} SW stale->model`)
      const afterSwRecoverUrl = await evalJS(`location.search`)
      assert.ok(afterSwRecoverUrl.includes(`s=${sessModel}`), `${vp.name}: SW recover should update URL to live session id, got ${afterSwRecoverUrl}`)

      // --- Path 3: Service Worker message path for deleted session -> shows explicit session-gone message ---
      const deletedUrl = `${baseUrl}/agents?s=${deletedSid}&pane=w9%3Ap1&host=9&mux=herdr&mux_session=deleted`
      await evalJS(`(() => {
        navigator.serviceWorker.dispatchEvent(new MessageEvent('message', {
          data: { t: 'open', url: ${JSON.stringify(deletedUrl)} },
        }))
      })()`)
      await waitFor(`!!document.querySelector('[data-missing="session-gone"]')`, `${vp.name} SW deleted->session_gone`)
      const swGoneCheck = await evalJS(`(() => {
        const box = document.querySelector('[data-missing="session-gone"]');
        const btn = box?.querySelector('button');
        const boxRect = box?.getBoundingClientRect();
        const btnRect = btn?.getBoundingClientRect();
        return {
          text: box?.innerText || '',
          btnText: btn?.innerText || '',
          boxVisible: !!boxRect && boxRect.width > 0 && boxRect.height > 0,
          btnVisible: !!btnRect && btnRect.width > 0 && btnRect.height > 0,
          hasActiveTab: !!document.querySelector('.term-tabs [aria-selected="true"], .agent-tabs [aria-selected="true"], .term-tab.is-front'),
          hasCorralConvo: document.body.innerText.includes('Corral Dev workspace active'),
          hasModelConvo: document.body.innerText.includes('Hainanese Model response ready'),
        };
      })()`)
      assert.ok(swGoneCheck.boxVisible && swGoneCheck.btnVisible, `${vp.name}: session_gone box & button must be visible`)
      assert.equal(swGoneCheck.hasActiveTab, false, `${vp.name}: no unrelated agent tab should appear active while session-gone is shown`)
      assert.ok(swGoneCheck.text.includes('这个智能体所在的会话已不存在'), `${vp.name}: expected zh-CN missing session message, got ${swGoneCheck.text}`)
      assert.ok(swGoneCheck.btnText.includes('返回列表'), `${vp.name}: expected back-to-list button, got ${swGoneCheck.btnText}`)
      assert.equal(swGoneCheck.hasCorralConvo, false, `${vp.name}: must not silently show Corral Dev`)
      assert.equal(swGoneCheck.hasModelConvo, false, `${vp.name}: must not keep showing Hainanese Model`)
      await saveShot(`${vp.name}-sw-gone-zh-light`)

      // --- Path 4: Direct URL for nonexistent session (?s=nonexistent) + click "Back to list" ---
      await navigateTo(`${baseUrl}/agents?s=nonexistent-session-id`)
      await waitFor(`!!document.querySelector('[data-missing="session-gone"]')`, `${vp.name} direct nonexistent->session_gone`)
      const directGoneText = await evalJS(`document.querySelector('[data-missing="session-gone"]')?.innerText || ''`)
      assert.ok(directGoneText.includes('这个智能体所在的会话已不存在'), `${vp.name}: direct nonexistent must show missing message`)

      // Click "返回列表" button and verify we leave session_gone cleanly.
      await evalJS(`document.querySelector('[data-missing="session-gone"] button')?.click()`)
      await waitFor(`!document.querySelector('[data-missing="session-gone"]')`, `${vp.name} leave session_gone on back-to-list`)
      if (vp.mobile) {
        // On phone, back-to-list returns to the full agents list showing both agents.
        await waitFor(`document.body.innerText.includes('Hainanese Model') && document.body.innerText.includes('Corral Dev')`, `${vp.name} phone list visible`)
      }

      // --- Path 5: Normal /agents entry (no s param) preserves "restore last opened" (desktop/tablet) or list (phone) ---
      await navigateTo(`${baseUrl}/agents`)
      if (vp.mobile) {
        await waitFor(`document.body.innerText.includes('Hainanese Model') && document.body.innerText.includes('Corral Dev')`, `${vp.name} normal /agents phone list`)
      } else {
        await waitFor(`document.body.innerText.includes('Hainanese Model response ready') || document.body.innerText.includes('Corral Dev workspace active')`, `${vp.name} normal /agents restores last opened`)
      }

      // Also verify English + dark theme for session-gone state at each viewport.
      currentLang = 'en'
      currentTheme = 'dark'
      await evalJS(`(() => {
        localStorage.setItem('corral.lang', 'en');
        localStorage.setItem('corral.theme', 'dark');
      })()`)
      await navigateTo(deletedUrl)
      await waitFor(`!!document.querySelector('[data-missing="session-gone"]')`, `${vp.name} en dark session_gone`)
      const enText = await evalJS(`document.querySelector('[data-missing="session-gone"]')?.innerText || ''`)
      assert.ok(enText.includes('The session for this agent no longer exists'), `${vp.name}: expected English missing message, got ${enText}`)
      assert.ok(enText.includes('Back to the list'), `${vp.name}: expected English back-to-list button, got ${enText}`)
      await saveShot(`${vp.name}-direct-gone-en-dark`)

      console.log(`browser check ${vp.name}: ok`)
    }
  } finally {
    try {
      ws?.close()
    } catch {}
    if (proc && proc.exitCode === null) {
      await new Promise((done) => {
        proc.once('exit', done)
        try {
          proc.kill('SIGKILL')
        } catch {
          done()
        }
        setTimeout(done, 1500)
      })
    }
    if (appServer) {
      await new Promise((r) => appServer.close(r))
    }
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true })
    } catch {}
    if (tempDistDir) {
      try {
        rmSync(tempDistDir, { recursive: true, force: true })
      } catch {}
    }
  }
}

await runUnitChecks()
await runBrowserChecks()
console.log('test-notify-deep-link: all passed')
