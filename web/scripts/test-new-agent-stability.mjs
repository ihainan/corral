// Real headless Chromium E2E test for Part B (New Agent dialog layout stability)
// and Part A (default model display without host config):
// 1. At 390, 820, and 1440 px in zh-CN and en, with stale (>5m) cached host
//    capabilities (2 installed, 3 missing) and /agent-launch-info delayed 600 ms:
//    samples .new-agent-dir-browse, .new-agent-dir-box, #new-agent-model-select,
//    #new-agent-effort-select, and .new-agent-kinds[data-count] on every animation
//    frame from opening until 1 s after the answer, proving ZERO movement when the
//    answer confirms the cached state (must fail on pre-Part-B code).
// 2. Also checks the "differs" case (newly installed agents arrive after 600 ms)
//    and the "fail" case (/agent-launch-info returns 500 -> stale missing opens up).
// 3. Verifies Part A display for Claude Code with no model configured (Opus 5.5 +
//    "Claude Code 默认"/"Claude Code default", High + "来自主机配置"/"From host config")
//    and no clipped text; optionally saves screenshots (--shots-dir=<dir>) of closed
//    field and open list at 390 and 1440 px in both languages.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir, tmpdir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const distDirArg = cliArgs.find((a) => a.startsWith('--dist-dir='))?.slice('--dist-dir='.length) ?? ''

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

function createMockServer(distDir) {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const staleAt = nowSec - 600 // 10 minutes old (> 5 minute freshness TTL)
  let lang = 'zh-CN'
  let mode = 'confirm' // 'confirm' | 'confirm_none' | 'differs' | 'fail' | 'empty200'
  let launchInfoDelayMs = 600
  let hostsCalls = 0
  let launchInfoResolvedCount = 0
  let lastLaunchInfoResolvedAt = 0

  const defaultCachedAgents = {
    claude: 'installed',
    codex: 'installed',
    devin: 'missing',
    opencode: 'missing',
    agy: 'missing',
    pi: 'missing',
  }
  let cachedAgents = { ...defaultCachedAgents }

  const hosts = [
    {
      id: 1,
      name: 'dev-node-1',
      address: '10.0.0.101',
      port: 22,
      username: 'dev',
      auth: 'key',
      credential_id: 1,
      host_key_trusted: true,
      last_connected_at: nowSec - 60,
      capabilities: {
        herdr: 'installed',
        tmux: 'installed',
        agents: cachedAgents,
        checked_at: staleAt,
      },
    },
  ]

  const sessions = [
    {
      id: 'sess-main',
      host_id: 1,
      host_name: 'dev-node-1',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'work',
      display_name: 'Work',
      created_at: nowSec - 3600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'dev-node-1',
      meta: {
        t: 'herdr',
        session: 'work',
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
                title: 'Inspect model defaults',
                since: nowMs - 60_000,
                cwd: '/home/dev/projects/corral',
                session: 'c-w1-p1',
              },
            ],
          },
        ],
      },
    },
  ]

  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://127.0.0.1')
    const p = u.pathname

    const me = { id: 1, username: 'dev', display_name: 'Dev User', role: 'admin', must_change_password: false }
    if (p === '/api/bootstrap') {
      return sendJson(res, {
        version: '0.9.5-test',
        commit: 'deadbeef',
        local_login: true,
        oidc_enabled: false,
        default_language: lang,
        herdr_install: true,
        exited_agents: false,
        user: me,
      })
    }
    if (p === '/api/me') {
      return sendJson(res, me)
    }
    if (p === '/api/me/settings') {
      return sendJson(res, { seq: 1, prefs: { lang, theme: 'light', onboardingDismissed: true } })
    }
    if (p === '/api/sessions') {
      return sendJson(res, sessions)
    }
    if (p === '/api/hosts') {
      hostsCalls++
      return sendJson(res, hosts)
    }
    if (p === '/api/shared') {
      return sendJson(res, [])
    }
    if (p === '/api/exited-agents') {
      return sendJson(res, { items: [] })
    }
    if (p === '/api/corrald/updates') {
      return sendJson(res, { updates: [] })
    }
    if (p === '/api/subscriptions') {
      return sendJson(res, { providers: [] })
    }
    if (p.includes('/herdr/panes/') && p.endsWith('/conversation')) {
      return sendJson(res, {
        status: 'ready',
        items: [{ id: 'm1', kind: 'user', text: 'hello' }],
        meta: { agent: 'claude', model: 'claude-opus-5-5', effort: 'high' },
      })
    }
    if (p.endsWith('/agent-launch-info')) {
      setTimeout(() => {
        if (mode === 'fail') {
          launchInfoResolvedCount++
          lastLaunchInfoResolvedAt = Date.now()
          return sendJson(res, { error: 'timeout', message: 'host check failed' }, 500)
        }
        if (mode === 'empty200') {
          launchInfoResolvedCount++
          lastLaunchInfoResolvedAt = Date.now()
          res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8' })
          res.end('')
          return
        }
        const liveAgents =
          mode === 'differs'
            ? { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'missing', pi: 'missing' }
            : { ...cachedAgents }
        const modelsPayload =
          mode === 'confirm_none'
            ? {}
            : {
                claude: {
                  model: 'claude-opus-5-5',
                  effort: 'high',
                  source: 'default',
                  effort_source: 'config',
                  top_effort: 'high',
                  model_efforts: { 'claude-opus-5-5': 'high' },
                },
                codex: {
                  model: 'gpt-6.3-astra',
                  effort: 'medium',
                  source: 'default',
                  effort_source: 'model',
                },
              }
        launchInfoResolvedCount++
        lastLaunchInfoResolvedAt = Date.now()
        return sendJson(res, {
          inferred_from_config: true,
          models: modelsPayload,
          preflight: {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            agents: liveAgents,
            checked_at: Math.floor(Date.now() / 1000),
          },
        })
      }, launchInfoDelayMs)
      return
    }
    if (p.endsWith('/agent-models')) {
      const kind = u.searchParams.get('kind') || 'claude'
      if (kind === 'claude') {
        return sendJson(res, {
          models: [
            { value: 'opus', label: 'Opus 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
            { value: 'sonnet', label: 'Sonnet 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
            { value: 'fable', label: 'Fable 5.2', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
            { value: 'haiku', label: 'Haiku 5.5' },
          ],
          source: 'detected',
          can_refresh: false,
        })
      }
      return sendJson(res, { models: [], source: 'detected', can_refresh: false })
    }
    if (p.startsWith('/api/')) {
      return sendJson(res, {})
    }

    let filePath = join(distDir, p === '/' ? 'index.html' : p)
    if (!existsSync(filePath) || p === '/agents' || !extname(filePath)) {
      filePath = join(distDir, 'index.html')
    }
    const ext = extname(filePath)
    res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
    res.end(readFileSync(filePath))
  })

  return {
    server,
    setLang(l) {
      lang = l
    },
    setMode(m) {
      mode = m
    },
    setDelay(ms) {
      launchInfoDelayMs = ms
    },
    setCachedAgents(nextAgents, checkedAt = staleAt) {
      cachedAgents = { ...nextAgents }
      hosts[0].capabilities.agents = cachedAgents
      hosts[0].capabilities.checked_at = checkedAt
    },
    resetCachedAgents() {
      cachedAgents = { ...defaultCachedAgents }
      hosts[0].capabilities.agents = cachedAgents
      hosts[0].capabilities.checked_at = staleAt
    },
    getHostsCalls() {
      return hostsCalls
    },
    getLaunchInfoState() {
      return { count: launchInfoResolvedCount, at: lastLaunchInfoResolvedAt }
    },
    resetLaunchInfoState() {
      launchInfoResolvedCount = 0
      lastLaunchInfoResolvedAt = 0
    },
  }
}

const requireBrowser = cliArgs.includes('--require-browser')

const chromeBin = findChromium()
if (!chromeBin || typeof WebSocket !== 'function') {
  const msg = 'new-agent-stability: skipped browser checks (requires headless Chromium + WebSocket)'
  if (requireBrowser) throw new Error(msg)
  console.log(msg)
  process.exit(0)
}

const distDir = distDirArg ? resolve(distDirArg) : await appDist()
const mock = createMockServer(distDir)
await new Promise((r) => mock.server.listen(0, '127.0.0.1', r))
const port = mock.server.address().port
const baseUrl = `http://127.0.0.1:${port}`

const userDataDir = mkdtempSync(join(tmpdir(), 'corral-stab-chrome-'))
const chrome = spawn(
  chromeBin,
  [
    ...testBrowserFlags,
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--remote-debugging-port=0',
    `--user-data-dir=${userDataDir}`,
    'about:blank',
  ],
  { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
)

const cdpPort = await new Promise((resolvePort, rejectPort) => {
  let stderr = ''
  const onData = (chunk) => {
    stderr += chunk.toString('utf8')
    const m = stderr.match(/DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//)
    if (m) {
      chrome.stderr.off('data', onData)
      resolvePort(Number(m[1]))
    }
  }
  chrome.stderr.on('data', onData)
  chrome.once('exit', (code) => rejectPort(new Error(`chrome exited early (${code}): ${stderr}`)))
})

let ws = null
let cdpId = 0
const pending = new Map()
const send = (method, params = {}) =>
  new Promise((resolveCmd, rejectCmd) => {
    const id = ++cdpId
    pending.set(id, { resolve: resolveCmd, reject: rejectCmd })
    ws.send(JSON.stringify({ id, method, params }))
  })
const evalJson = async (expr) => {
  const res = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
  if (res.exceptionDetails) {
    throw new Error(`JS error: ${res.exceptionDetails.text} ${JSON.stringify(res.exceptionDetails.exception)}`)
  }
  return res.result?.value
}
const waitFor = async (expr, label, timeoutMs = 10000) => {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const v = await evalJson(expr)
    if (v) return v
    if (Date.now() > deadline) throw new Error(`timeout waiting for: ${label}`)
    await new Promise((r) => setTimeout(r, 30))
  }
}

if (shotsDirArg) {
  mkdirSync(shotsDirArg, { recursive: true })
}
const captureShot = async (name) => {
  if (!shotsDirArg) return
  const { data } = await send('Page.captureScreenshot', { format: 'png' })
  writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
}

try {
  const target = await waitPageTarget(cdpPort)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((r, j) => {
    ws.addEventListener('open', r, { once: true })
    ws.addEventListener('error', j, { once: true })
  })
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(ev.data.toString())
    if (msg.id && pending.has(msg.id)) {
      const { resolve: resFn, reject: rejFn } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rejFn(new Error(msg.error.message))
      else resFn(msg.result)
    }
  })

  await send('Page.enable')
  await send('Runtime.enable')
  await send('Emulation.setEmulatedMedia', {
    features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
  })

  const setViewport = async (w, h) => {
    await send('Emulation.setDeviceMetricsOverride', {
      width: w,
      height: h,
      deviceScaleFactor: 2,
      mobile: w <= 520,
    })
    await waitViewportReady(evalJson, w, h, { mobile: w <= 520 })
  }

  const gotoAgents = async (lang, vw, vh) => {
    mock.setLang(lang)
    await setViewport(vw, vh)
    const prevHosts = mock.getHostsCalls()
    await send('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(`document.documentElement?.lang === ${JSON.stringify(lang)} && Boolean(document.querySelector('.agents-chat'))`, `agents page (${lang} ${vw})`)
    // Wait until initial /api/hosts cache has landed in the page (simulating a user already on /agents).
    const deadline = Date.now() + 5000
    while (mock.getHostsCalls() === prevHosts && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 25))
    }
    await new Promise((r) => setTimeout(r, 80))
  }

  const openDialog = async () => {
    const btnPos = await evalJson(`(() => {
      const el = document.querySelector('.wb-tree-new-btn, .list-new-btn');
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return r.width > 0 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null;
    })()`)
    if (btnPos) {
      await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: btnPos.x, y: btnPos.y, button: 'left', clickCount: 1 })
      await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: btnPos.x, y: btnPos.y, button: 'left', clickCount: 1 })
    } else {
      await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1, windowsVirtualKeyCode: 78 })
      await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'n', code: 'KeyN', modifiers: 1, windowsVirtualKeyCode: 78 })
    }
  }

  const closeDialog = async () => {
    await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
    await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'dialog closed')
  }

  // --------------------------------------------------------------------------
  // 1. Confirm case: 390, 820, 1440 px x zh-CN, en — sample folder button EVERY
  //    animation frame from opening until 1 s after the 600 ms delayed answer.
  // --------------------------------------------------------------------------
  const viewports = [
    [390, 844],
    [820, 1180],
    [1440, 900],
  ]
  for (const lang of ['zh-CN', 'en']) {
    for (const [vw, vh] of viewports) {
      const tag = `${lang}@${vw}x${vh}`
      mock.setMode('confirm')
      mock.resetLaunchInfoState()
      await gotoAgents(lang, vw, vh)

      // Install RAF sampler BEFORE opening dialog so we capture frame 1!
      await evalJson(`(() => {
        window.__stabSamples = [];
        window.__stabDone = false;
        const step = () => {
          const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
          const browse = dlg ? dlg.querySelector('.new-agent-dir-browse') : null;
          const dirBox = dlg ? dlg.querySelector('.new-agent-dir-box, .new-agent-draft-folder-chip') : null;
          const modelBtn = dlg ? dlg.querySelector('#new-agent-model-select') : null;
          const effBtn = dlg ? (dlg.querySelector('#new-agent-effort-select') || modelBtn) : null;
          const kinds = dlg ? dlg.querySelector('.new-agent-kinds') : null;
          if (browse) {
            const br = browse.getBoundingClientRect();
            const dr = dirBox ? dirBox.getBoundingClientRect() : null;
            const mr = modelBtn ? modelBtn.getBoundingClientRect() : null;
            const er = effBtn ? effBtn.getBoundingClientRect() : null;
            window.__stabSamples.push({
              t: performance.now(),
              browseTop: br.top,
              browseLeft: br.left,
              browseH: br.height,
              dirH: dr ? dr.height : null,
              modelH: mr ? mr.height : null,
              effortH: er ? er.height : null,
              count: kinds ? kinds.getAttribute('data-count') : (modelBtn ? modelBtn.getAttribute('data-installed-count') : null),
              modelText: modelBtn ? modelBtn.textContent.trim() : '',
            });
          }
          if (!window.__stabDone) requestAnimationFrame(step);
        };
        requestAnimationFrame(step);
      })()`)

      await openDialog()
      await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, `${tag}: dialog open`)

      // Wait until the 600ms delayed /agent-launch-info answer has actually returned
      const deadline = Date.now() + 5000
      while (mock.getLaunchInfoState().count === 0 && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25))
      }
      assert.ok(mock.getLaunchInfoState().count >= 1, `${tag}: /agent-launch-info never fired`)

      // Keep sampling every frame for a full 1000 ms AFTER the answer arrived!
      await new Promise((r) => setTimeout(r, 1050))
      const samples = await evalJson(`(() => { window.__stabDone = true; return window.__stabSamples; })()`)
      assert.ok(samples.length >= 20, `${tag}: expected >= 20 sampled frames, got ${samples.length}`)

      const tops = samples.map((s) => s.browseTop)
      const minTop = Math.min(...tops)
      const maxTop = Math.max(...tops)
      const topDelta = maxTop - minTop
      const counts = [...new Set(samples.map((s) => s.count))]
      const dirHs = samples.map((s) => s.dirH).filter((x) => x !== null)
      const modelHs = samples.map((s) => s.modelH).filter((x) => x !== null)
      const effortHs = samples.map((s) => s.effortH).filter((x) => x !== null)

      assert.ok(
        topDelta <= 0.5,
        `${tag}: folder button moved by ${topDelta.toFixed(2)}px (min=${minTop.toFixed(1)}, max=${maxTop.toFixed(1)}, counts=${JSON.stringify(counts)}, frames=${samples.length})`,
      )
      assert.deepEqual(counts, ['2'], `${tag}: agent card count must stay at 2 throughout, saw ${JSON.stringify(counts)}`)
      assert.ok(Math.max(...dirHs) - Math.min(...dirHs) <= 0.5, `${tag}: folder line height changed: ${JSON.stringify([Math.min(...dirHs), Math.max(...dirHs)])}`)
      assert.ok(Math.max(...modelHs) - Math.min(...modelHs) <= 0.5, `${tag}: model line height changed: ${JSON.stringify([Math.min(...modelHs), Math.max(...modelHs)])}`)
      assert.ok(Math.max(...effortHs) - Math.min(...effortHs) <= 0.5, `${tag}: effort line height changed: ${JSON.stringify([Math.min(...effortHs), Math.max(...effortHs)])}`)

      // Verify Part A rendered values & zero cut text in closed field
      const closedCheck = await evalJson(`(() => {
        const isDraft = Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet'));
        const modelBtn = document.querySelector('#new-agent-model-select');
        const effBtn = document.querySelector('#new-agent-effort-select') || (isDraft ? modelBtn : null);
        const checkCut = (sel) => [...document.querySelectorAll(sel)].filter((el) => {
          const cs = getComputedStyle(el);
          return cs.display !== 'none' && el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 1;
        }).map((el) => ({ cls: el.className, txt: el.textContent, sw: el.scrollWidth, cw: el.clientWidth }));
        return {
          isDraft,
          modelText: modelBtn ? modelBtn.textContent.trim() : '',
          effortText: effBtn ? effBtn.textContent.trim() : '',
          cuts: checkCut('.new-agent-model-val-text, .new-agent-model-origin, .new-agent-hm-harness, .new-agent-hm-model'),
        };
      })()`)
      assert.ok(closedCheck.modelText.includes('Opus 5.5'), `${tag}: expected Opus 5.5 in closed model field, got ${JSON.stringify(closedCheck.modelText)}`)
      if (closedCheck.isDraft) {
        assert.ok(closedCheck.modelText.includes('Claude Code'), `${tag}: expected Claude Code in closed split-chamber pill, got ${JSON.stringify(closedCheck.modelText)}`)
      } else if (vw >= 820) {
        const wantOrigin = lang === 'zh-CN' ? 'Claude Code 默认' : 'Claude Code default'
        assert.ok(closedCheck.modelText.includes(wantOrigin), `${tag}: expected ${wantOrigin} in closed model field, got ${JSON.stringify(closedCheck.modelText)}`)
      }
      const wantEff = lang === 'zh-CN' ? '高' : 'High'
      assert.ok(closedCheck.effortText.includes(wantEff), `${tag}: expected ${wantEff} in closed effort field, got ${JSON.stringify(closedCheck.effortText)}`)
      assert.deepEqual(closedCheck.cuts, [], `${tag}: closed field text was cut: ${JSON.stringify(closedCheck.cuts)}`)

      if (vw === 390 || vw === 1440) {
        await captureShot(`new-agent-closed-${lang}-${vw}`)
      }

      // Open the model list and verify first row + no cut text (+ screenshot at 390 and 1440)
      const modelPos = await evalJson(`(() => {
        const r = document.querySelector('#new-agent-model-select').getBoundingClientRect();
        return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
      })()`)
      await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: modelPos.x, y: modelPos.y, button: 'left', clickCount: 1 })
      await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: modelPos.x, y: modelPos.y, button: 'left', clickCount: 1 })
      await waitFor(`Boolean(document.querySelector('[role="listbox"] [role="option"], .new-agent-hm-pop .new-agent-hm-model-row, .new-agent-hm-sheet .new-agent-hm-model-row'))`, `${tag}: model list opened`)
      await new Promise((r) => setTimeout(r, 80))

      const openCheck = await evalJson(`(() => {
        const isHm = Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet'));
        const firstOpt = document.querySelector(isHm ? '.new-agent-hm-model-row' : '[role="listbox"] [role="option"]');
        const cuts = [...document.querySelectorAll(isHm ? '.new-agent-hm-model-row-name, .new-agent-hm-model-sub' : '.new-agent-picker-name, .new-agent-picker-meta')].filter((el) => {
          const cs = getComputedStyle(el);
          return cs.display !== 'none' && el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 1;
        }).map((el) => ({ cls: el.className, txt: el.textContent, sw: el.scrollWidth, cw: el.clientWidth }));
        return { isHm, firstText: firstOpt ? firstOpt.textContent.trim() : '', cuts };
      })()`)
      if (openCheck.isHm) {
        const wantFollow = lang === 'zh-CN' ? '跟随主机默认配置' : 'Follow host configuration'
        assert.ok(openCheck.firstText.includes('Opus 5.5') && openCheck.firstText.includes(wantFollow), `${tag}: first HM option mismatch: ${JSON.stringify(openCheck.firstText)}`)
      } else {
        const wantOrigin = lang === 'zh-CN' ? 'Claude Code 默认' : 'Claude Code default'
        assert.ok(openCheck.firstText.includes('Opus 5.5') && openCheck.firstText.includes(wantOrigin), `${tag}: first option mismatch: ${JSON.stringify(openCheck.firstText)}`)
      }
      assert.deepEqual(openCheck.cuts, [], `${tag}: open model list text was cut: ${JSON.stringify(openCheck.cuts)}`)

      if (vw === 390 || vw === 1440) {
        await captureShot(`new-agent-open-${lang}-${vw}`)
      }

      // Close model list then dialog
      await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await new Promise((r) => setTimeout(r, 60))
      await closeDialog()
      console.log(`PASS confirm stability: ${tag} (${samples.length} frames, delta=${topDelta.toFixed(2)}px)`)
    }
  }

  // --------------------------------------------------------------------------
  // 1b. All five agents with NONE configured at 390, 820, 1440 px x zh-CN, en:
  //     - Opening (cached all 5 installed, stale) -> live answer equal to cache -> 0 px
  //     - Also HTTP 500 and empty HTTP 200 -> 0 px and selected agent unchanged
  // --------------------------------------------------------------------------
  const allFiveAgents = {
    claude: 'installed',
    codex: 'installed',
    devin: 'installed',
    opencode: 'installed',
    agy: 'installed',
    pi: 'missing',
  }
  const allKinds = ['claude', 'codex', 'devin', 'opencode', 'agy']
  const kindDisplay = {
    claude: 'Claude Code',
    codex: 'Codex',
    devin: 'Devin',
    opencode: 'OpenCode',
    agy: 'Antigravity',
  }
  mock.setDelay(250)
  for (const lang of ['zh-CN', 'en']) {
    for (const [vw, vh] of viewports) {
      mock.setCachedAgents(allFiveAgents)
      await gotoAgents(lang, vw, vh)
      for (const targetKind of allKinds) {
        const modesToCheck = targetKind === 'agy' ? ['confirm_none', 'fail', 'empty200'] : ['confirm_none']
        for (const runMode of modesToCheck) {
          const tag = `${targetKind}/${runMode}@${lang}@${vw}x${vh}`
          mock.setMode(runMode)
          mock.resetLaunchInfoState()
          await evalJson(`localStorage.setItem('corral.u.1.newAgentKindByHost', JSON.stringify({ '1': ${JSON.stringify(targetKind)} }))`)
          await evalJson(`(() => {
            window.__stabSamples = [];
            window.__stabDone = false;
            const step = () => {
              const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
              const browse = dlg ? dlg.querySelector('.new-agent-dir-browse') : null;
              const modelBtn = dlg ? dlg.querySelector('#new-agent-model-select') : null;
              const effBtn = dlg ? dlg.querySelector('#new-agent-effort-select') : null;
              const checked = dlg ? dlg.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"], #new-agent-model-select .new-agent-hm-harness') : null;
              if (browse) {
                const br = browse.getBoundingClientRect();
                const mr = modelBtn ? modelBtn.getBoundingClientRect() : null;
                const er = effBtn ? effBtn.getBoundingClientRect() : null;
                window.__stabSamples.push({
                  browseTop: br.top,
                  modelH: mr ? mr.height : null,
                  effortH: er ? er.height : null,
                  checkedText: checked ? checked.textContent.trim() : '',
                });
              }
              if (!window.__stabDone) requestAnimationFrame(step);
            };
            requestAnimationFrame(step);
          })()`)

          await openDialog()
          await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, `${tag}: dialog open`)
          const deadline = Date.now() + 5000
          while (mock.getLaunchInfoState().count === 0 && Date.now() < deadline) {
            await new Promise((r) => setTimeout(r, 20))
          }
          assert.ok(mock.getLaunchInfoState().count >= 1, `${tag}: /agent-launch-info never fired`)
          await new Promise((r) => setTimeout(r, 300))
          const samples = await evalJson(`(() => { window.__stabDone = true; return window.__stabSamples; })()`)
          assert.ok(samples.length >= 10, `${tag}: expected >= 10 sampled frames, got ${samples.length}`)
          const tops = samples.map((s) => s.browseTop)
          const topDelta = Math.max(...tops) - Math.min(...tops)
          assert.ok(
            topDelta <= 0.5,
            `${tag}: folder button moved by ${topDelta.toFixed(2)}px (min=${Math.min(...tops).toFixed(1)}, max=${Math.max(...tops).toFixed(1)})`,
          )
          const checkedSet = [...new Set(samples.map((s) => s.checkedText).filter(Boolean))]
          assert.deepEqual(checkedSet, [kindDisplay[targetKind]], `${tag}: selected agent must stay ${kindDisplay[targetKind]}, saw ${JSON.stringify(checkedSet)}`)

          if (targetKind === 'devin') {
            const effCheck = await evalJson(`(() => {
              const isDraft = Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet'));
              const modelBtn = document.querySelector('#new-agent-model-select');
              const effBtn = document.querySelector('#new-agent-effort-select');
              const hintP = document.querySelector('p#new-agent-effort-hint');
              const hintSr = document.querySelector('span#new-agent-effort-hint.sr-only');
              return {
                isDraft,
                disabled: effBtn ? effBtn.disabled : (modelBtn?.getAttribute('data-effort-disabled') === '1'),
                text: effBtn ? effBtn.textContent.trim() : '',
                hasVisibleP: Boolean(hintP),
                hasSr: Boolean(hintSr && hintSr.textContent.trim().length > 0),
                describedBy: effBtn ? effBtn.getAttribute('aria-describedby') : null,
              };
            })()`)
            assert.equal(effCheck.disabled, true, `${tag}: effort must be disabled for Devin without model`)
            assert.equal(effCheck.hasVisibleP, false, `${tag}: must NOT render visible <p id="new-agent-effort-hint">`)
            if (!effCheck.isDraft) {
              const wantPick = lang === 'zh-CN' ? '先选模型' : 'Pick a model first'
              assert.equal(effCheck.text, wantPick, `${tag}: disabled effort text mismatch: ${JSON.stringify(effCheck)}`)
              assert.equal(effCheck.hasSr, true, `${tag}: must keep sr-only effort hint`)
              assert.equal(effCheck.describedBy, 'new-agent-effort-hint', `${tag}: must keep aria-describedby`)
            }
          } else if (targetKind === 'agy') {
            const effCheck = await evalJson(`(() => {
              const isDraft = Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet'));
              const modelBtn = document.querySelector('#new-agent-model-select');
              const effBtn = document.querySelector('#new-agent-effort-select');
              const hintP = document.querySelector('p#new-agent-effort-hint');
              return {
                exists: Boolean(effBtn || (isDraft && modelBtn?.getAttribute('data-effort-visible') === '1')),
                disabled: effBtn ? effBtn.disabled : (modelBtn?.getAttribute('data-effort-disabled') === '1'),
                hasVisibleP: Boolean(hintP),
              };
            })()`)
            assert.equal(effCheck.exists, true, `${tag}: effort control must exist for agy`)
            assert.equal(effCheck.disabled, false, `${tag}: agy effort must be enabled without picking a model`)
            assert.equal(effCheck.hasVisibleP, false, `${tag}: must NOT render visible <p id="new-agent-effort-hint">`)
          }
          await closeDialog()
        }
      }
      console.log(`PASS all-5-agents + HTTP 500 + empty 200 stability: ${lang}@${vw}x${vh} (0.00px)`)
    }
  }
  mock.resetCachedAgents()
  mock.setDelay(600)

  // --------------------------------------------------------------------------
  // 2. Differs case at 390 px: stale cache has 2 installed, live answer returns 4
  // --------------------------------------------------------------------------
  {
    mock.setMode('differs')
    mock.resetLaunchInfoState()
    await gotoAgents('zh-CN', 390, 844)
    await openDialog()
    await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, 'differs: dialog open')

    const initialCount = await evalJson(`document.querySelector('.new-agent-kinds')?.getAttribute('data-count') ?? document.querySelector('#new-agent-model-select')?.getAttribute('data-installed-count')`)
    assert.equal(initialCount, '2', `differs: while pending must keep cached count 2, got ${initialCount}`)

    await waitFor(`(document.querySelector('.new-agent-kinds')?.getAttribute('data-count') ?? document.querySelector('#new-agent-model-select')?.getAttribute('data-installed-count')) === '4'`, 'differs: updated to 4 agents', 4000)
    await closeDialog()
    console.log('PASS differs case: 390px updated cleanly from cached 2 to live 4 after 600ms answer')
  }

  // --------------------------------------------------------------------------
  // 3. Failure cases at 390 px (HTTP 500 and empty HTTP 200):
  //    stale cache has claude=missing, codex=installed while lastKind=claude ->
  //    opens up to all 5 agents AND selected choice stays Codex (never flips back to Claude).
  // --------------------------------------------------------------------------
  for (const failMode of ['fail', 'empty200']) {
    mock.setCachedAgents({
      claude: 'missing',
      codex: 'installed',
      devin: 'missing',
      opencode: 'missing',
      agy: 'missing',
      pi: 'missing',
    })
    mock.setMode(failMode)
    mock.resetLaunchInfoState()
    await gotoAgents('en', 390, 844)
    await evalJson(`localStorage.setItem('corral.u.1.newAgentKindByHost', JSON.stringify({ '1': 'claude' }))`)
    await openDialog()
    await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, `${failMode}: dialog open`)

    const initialCount = await evalJson(`document.querySelector('.new-agent-kinds')?.getAttribute('data-count') ?? document.querySelector('#new-agent-model-select')?.getAttribute('data-installed-count')`)
    assert.equal(initialCount, '1', `${failMode}: while pending must keep cached count 1, got ${initialCount}`)
    const initialChecked = await evalJson(`(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.trim()`)
    assert.equal(initialChecked, 'Codex', `${failMode}: initial choice must be Codex, got ${initialChecked}`)

    await waitFor(`(document.querySelector('.new-agent-kinds')?.getAttribute('data-count') ?? document.querySelector('#new-agent-model-select')?.getAttribute('data-installed-count')) === '5'`, `${failMode}: opened up to all 5 agents`, 4000)
    const afterChecked = await evalJson(`(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.trim()`)
    assert.equal(afterChecked, 'Codex', `${failMode}: choice must stay Codex after failure, got ${afterChecked}`)
    await closeDialog()
    console.log(`PASS ${failMode} case: 390px reopened all 5 agents while keeping Codex selected`)
  }
  mock.resetCachedAgents()

  console.log('new-agent stability browser tests: all passed')
} finally {
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  await stopProcessGroup(chrome)
  await closeHttpServer(mock.server)
  try {
    rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  } catch {}
}
