// End-to-end headless Chromium regression test verifying that a background
// command promoted to a CLI subagent (e.g. agy/codex/claude/devin/opencode)
// does NOT duplicate across the conversation header "后台 N" badge and the
// composer-above running strip across phone (390x844), tablet (820x1180), and
// desktop (1440x900) viewports in zh-CN / en and light / dark themes.
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import react from '@vitejs/plugin-react'
import { build as viteBuild } from 'vite'
import { waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''

function removeTempDir(dir) {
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

function createSpeechWorkletPlugin(rootDir) {
  const WORKLET_VIRTUAL = 'virtual:speech-worklet-url'
  const WORKLET_RESOLVED = '\0' + WORKLET_VIRTUAL
  const workletSrc = join(rootDir, 'src/speech/pcm-worklet.js')
  let assetFileName = ''
  return {
    name: 'speech-worklet-asset-e2e',
    buildStart() {
      const source = readFileSync(workletSrc, 'utf8')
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

const AGY_SID = '11111111-2222-4333-8444-555555555501'
const AGY_TASK = 'b-agy-1'
const AGY_WHAT = 'Resume Neon with round-5 audit and regression verification'
const AGY_CMD = `agy --conversation ${AGY_SID} -p "Resume Neon with round-5 audit"`
const PLAIN_TASK = 'b-plain-2'
const PLAIN_WHAT = 'Watch unit test suite'
const PLAIN_CMD = 'pnpm --dir web run test --watch'
const ENDED_TASK = 'b-ended-0'
const ENDED_WHAT = 'Confirm round-5 Neon run started'

function createScenarioState() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const startedMs = nowMs - 7 * 60 * 1000 - 15 * 1000
  const startedIso = new Date(startedMs).toISOString()

  let scenario = 'promoted-only'
  let lang = 'zh-CN'
  let theme = 'light'
  let gen = 1
  let rev = 1

  const makeSession = () => {
    const baseAgent = {
      pane_id: 'w1:p1',
      agent: 'claude',
      status: 'idle',
      title: 'Corral Dev',
      since: nowMs - 20_000,
      cwd: '/srv/corral',
      session: 'cc-sess-1',
    }
    if (scenario === 'promoted-only' || scenario === 'promoted-with-ended') {
      baseAgent.bg_agent_list = [
        { id: AGY_SID, what: AGY_WHAT, since: startedMs, agent: 'agy', task: AGY_TASK, cmd: AGY_CMD },
      ]
    } else if (scenario === 'stale-herdr-promoted-convo') {
      // Herdr summary has not upgraded b-agy-1 yet; /conversation already upgraded it.
      baseAgent.bg_cmds = 1
      baseAgent.bg_cmd_list = [
        { task: AGY_TASK, title: AGY_CMD, desc: AGY_WHAT, since: startedMs, out: `/tmp/${AGY_TASK}.output` },
      ]
    } else if (scenario === 'mixed-cli-and-plain' || scenario === 'mixed-with-ended' || scenario === 'mixed-host-only-plain') {
      baseAgent.bg_agent_list = [
        { id: AGY_SID, what: AGY_WHAT, since: startedMs, agent: 'agy', task: AGY_TASK, cmd: AGY_CMD },
      ]
      baseAgent.bg_cmds = 1
      baseAgent.bg_cmd_list = [
        { task: PLAIN_TASK, title: PLAIN_CMD, desc: PLAIN_WHAT, since: startedMs + 30_000, out: `/tmp/${PLAIN_TASK}.output` },
      ]
    } else if (scenario === 'mixed-stale-herdr') {
      // Herdr still lists BOTH b-agy-1 and b-plain-2 as cmds while /conversation upgraded b-agy-1.
      baseAgent.bg_cmds = 2
      baseAgent.bg_cmd_list = [
        { task: AGY_TASK, title: AGY_CMD, desc: AGY_WHAT, since: startedMs, out: `/tmp/${AGY_TASK}.output` },
        { task: PLAIN_TASK, title: PLAIN_CMD, desc: PLAIN_WHAT, since: startedMs + 30_000, out: `/tmp/${PLAIN_TASK}.output` },
      ]
    } else if (scenario === 'ended-only') {
      // 0 live items, only ended inspectable commands in conversation log.
    }
    return [
      {
        id: 'sess-bg',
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
    const promotedItem = {
      id: AGY_SID,
      kind: 'agent',
      what: AGY_WHAT,
      ts: startedIso,
      cmd: AGY_CMD,
      out: `/tmp/${AGY_TASK}.output`,
      agent: 'agy',
      task: AGY_TASK,
    }
    const plainItem = {
      id: PLAIN_TASK,
      kind: 'cmd',
      what: PLAIN_WHAT,
      ts: new Date(startedMs + 30_000).toISOString(),
      cmd: PLAIN_CMD,
      out: `/tmp/${PLAIN_TASK}.output`,
    }
    const running =
      scenario === 'ended-only'
        ? []
        : scenario === 'mixed-cli-and-plain' || scenario === 'mixed-stale-herdr' || scenario === 'mixed-with-ended'
          ? [promotedItem, plainItem]
          : [promotedItem]
    const ended3 = [
      {
        id: ENDED_TASK,
        what: ENDED_WHAT,
        cmd: 'check-neon-round5.sh',
        ts: new Date(startedMs - 180_000).toISOString(),
        ended_at: new Date(startedMs - 150_000).toISOString(),
        status: 'done',
        code: 0,
      },
      {
        id: 'b-ended-1',
        what: 'Verify build artifacts',
        cmd: 'pnpm --dir web run build',
        ts: new Date(startedMs - 140_000).toISOString(),
        ended_at: new Date(startedMs - 110_000).toISOString(),
        status: 'done',
        code: 0,
      },
      {
        id: 'b-ended-2',
        what: 'Run lint gate',
        cmd: 'make lint',
        ts: new Date(startedMs - 100_000).toISOString(),
        ended_at: new Date(startedMs - 70_000).toISOString(),
        status: 'done',
        code: 0,
      },
    ]
    const endedCmds =
      scenario === 'promoted-with-ended' || scenario === 'mixed-with-ended' || scenario === 'mixed-host-only-plain' || scenario === 'ended-only'
        ? ended3
        : undefined
    return {
      available: true,
      bind: { pane: 'w1:p1', pid: 4100, start: 100, session: 'cc-sess-1', agent: 'claude' },
      agent_status: 'idle',
      title: 'Corral Dev',
      gen,
      rev,
      older: false,
      running,
      ...(endedCmds ? { ended_cmds: endedCmds } : {}),
      ...(scenario === 'ended-only'
        ? {}
        : { bg_agent_list: [{ id: AGY_SID, what: AGY_WHAT, since: startedMs, agent: 'agy', task: AGY_TASK, cmd: AGY_CMD }] }),
      entries: [
        {
          seq: 1,
          rev: 1,
          id: 'u-1',
          role: 'user',
          ts: new Date(startedMs - 150_000).toISOString(),
          parts: [{ kind: 'text', text: 'Resume Neon round-5 and report once started.' }],
        },
        {
          seq: 2,
          rev: 1,
          id: 'a-2',
          role: 'assistant',
          ts: new Date(startedMs - 60_000).toISOString(),
          parts: [{ kind: 'text', text: 'Neon round-5 has started and is running in the background.' }],
        },
      ],
    }
  }

  const handler = (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname
    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        if (body.scenario) scenario = body.scenario
        if (body.lang) lang = body.lang
        if (body.theme) theme = body.theme
        gen++
        rev++
        sendJson(res, { ok: true, scenario, lang, theme, gen, rev })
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
    if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSession())
    if (p === '/api/sessions/sess-bg') return sendJson(res, makeSession()[0])
    if (p === '/api/sessions/sess-bg/conversation') return sendJson(res, makeConversation())
    if (p === '/api/sessions/sess-bg/conversation/turns') {
      return sendJson(res, { gen, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
    }
    if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') return sendJson(res, [])
    return sendJson(res, {})
  }

  return { handler }
}

const bin = findChromium()
const requireBrowser = cliArgs.includes('--require-browser')
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-bg-badge-promoted-cli: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const cacheBase = join(webDir, 'node_modules', '.cache', 'bg-badge-e2e')
mkdirSync(cacheBase, { recursive: true })
const buildOutDir = mkdtempSync(join(cacheBase, 'dist-'))
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

await viteBuild({
  root: webDir,
  configFile: false,
  logLevel: 'silent',
  plugins: [react(), createSpeechWorkletPlugin(webDir)],
  build: {
    outDir: buildOutDir,
    emptyOutDir: true,
    target: 'es2022',
    minify: false,
    reportCompressedSize: false,
    chunkSizeWarningLimit: 900,
  },
})

const { handler: apiHandler } = createScenarioState()
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/')) return apiHandler(req, res)
  let filePath = join(buildOutDir, url.pathname === '/' ? 'index.html' : url.pathname)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(buildOutDir, 'index.html')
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
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)

let ws = null
try {
  let chromeStderr = ''
  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 30_000)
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
      pending.set(id, { resolve: resP, reject: rejP })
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
      await new Promise((r) => setTimeout(r, 80))
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  const setState = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true, 'setState must succeed')
  }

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

  const openChat = async ({ scenario, lang, theme, width, height, mobile, expectStrip = true }) => {
    await setState({ scenario, lang, theme })
    await setViewport(width, height, mobile, theme)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-bg&pane=w1%3Ap1` })
    await waitFor(
      expectStrip
        ? `document.querySelector('.convo-bar') && document.querySelector('.convo-running')`
        : `document.querySelector('.convo-bar') && document.querySelector('.convo-bar-bg')`,
      `${scenario} ${lang} ${theme} ${width}x${height}: convo header mounted`,
    )
    await waitViewportReady(evalJson, width, height, { mobile })
  }

  const inspectDom = async () =>
    evalJson(`(() => {
      const bar = document.querySelector('.convo-bar');
      const badge = document.querySelector('.convo-bar-bg');
      const status = document.querySelector('.convo-bar-status');
      const strip = document.querySelector('.convo-running');
      const stripSum = document.querySelector('.convo-running-sum');
      const stripFirst = document.querySelector('.convo-running-first');
      const rectOf = (el) => {
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
      };
      const badgeStyle = badge ? getComputedStyle(badge) : null;
      return {
        viewportW: window.innerWidth,
        docOverflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
        barRect: rectOf(bar),
        badgeCount: document.querySelectorAll('.convo-bar-bg').length,
        badgeText: badge ? (badge.textContent || '').trim() : '',
        badgeMode: badge ? badge.getAttribute('data-bg-mode') : null,
        badgeIsEnded: Boolean(badge && badge.classList.contains('is-ended')),
        badgeHasDot: Boolean(badge && badge.querySelector('.convo-bar-bg-dot')),
        badgeColor: badgeStyle ? badgeStyle.color : null,
        badgeBg: badgeStyle ? badgeStyle.backgroundColor : null,
        badgeRect: rectOf(badge),
        statusText: status ? (status.textContent || '').trim() : '',
        stripVisible: Boolean(strip && strip.getBoundingClientRect().height > 0),
        stripRect: rectOf(strip),
        stripSumText: stripSum ? (stripSum.textContent || '').trim() : '',
        stripFirstText: stripFirst ? (stripFirst.textContent || '').trim() : '',
      };
    })()`)

  const saveShot = async (name) => {
    if (!shotsDirArg) return
    const res = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(res.data, 'base64'))
  }

  const viewports = [
    { label: 'phone-390', width: 390, height: 844, mobile: true },
    { label: 'tablet-820', width: 820, height: 1180, mobile: true },
    { label: 'desktop-1440', width: 1440, height: 900, mobile: false },
  ]

  // 1. Single promoted CLI subagent (both synced herdr AND stale herdr race):
  //    Running strip shows 1 subagent; header "后台 1" badge MUST NOT appear!
  for (const vp of viewports) {
    for (const scenario of ['promoted-only', 'stale-herdr-promoted-convo']) {
      for (const { lang, theme } of [
        { lang: 'zh-CN', theme: 'light' },
        { lang: 'en', theme: 'dark' },
      ]) {
        await openChat({ scenario, lang, theme, ...vp })
        const st = await inspectDom()
        const ctx = `[${vp.label} ${scenario} ${lang} ${theme}]`
        assert.equal(st.stripVisible, true, `${ctx} running strip must be visible`)
        assert.match(
          st.stripSumText,
          lang === 'zh-CN' ? /1 个子智能体运行中/ : /1 subagent running/,
          `${ctx} running strip must display 1 subagent running (got "${st.stripSumText}")`,
        )
        assert.equal(
          st.badgeCount,
          0,
          `${ctx} header bg badge must be hidden when running strip covers the sole promoted CLI (got "${st.badgeText}")`,
        )
        assert.ok(
          !/(后台运行中|Working in the background|子智能体运行中|subagent running)/.test(st.statusText),
          `${ctx} header status must not repeat background text (got "${st.statusText}")`,
        )
        assert.equal(st.docOverflowX, false, `${ctx} page must not horizontally overflow`)
        assert.ok(st.stripRect && st.stripRect.width > 100 && st.stripRect.right <= st.viewportW + 1, `${ctx} running strip fits viewport`)
        if (scenario === 'promoted-only') {
          await saveShot(`${vp.label}-${lang}-${theme}-promoted-only`)
        }
      }
    }
  }

  // 2. Screenshot scenario (Rule 2): 1 promoted agy CLI subagent running + 3 ended background commands.
  //    Across 390x844, 820x1180, 1440x900 in zh-CN & en, light & dark:
  //    Running strip shows "1 个子智能体运行中" / "1 subagent running";
  //    Header shows ONLY the distinct muted ended badge ("已结束 3" / "3 ended", no live dot),
  //    NEVER "后台 1" / "1 in background", and clicking opens the existing background list!
  const endedColorsByTheme = new Map()
  for (const vp of viewports) {
    for (const { lang, theme } of [
      { lang: 'zh-CN', theme: 'light' },
      { lang: 'zh-CN', theme: 'dark' },
      { lang: 'en', theme: 'light' },
      { lang: 'en', theme: 'dark' },
    ]) {
      await openChat({ scenario: 'promoted-with-ended', lang, theme, ...vp })
      const st = await inspectDom()
      const ctx = `[${vp.label} promoted-with-ended ${lang} ${theme}]`
      assert.equal(st.stripVisible, true, `${ctx} running strip must be visible`)
      assert.match(
        st.stripSumText,
        lang === 'zh-CN' ? /1 个子智能体运行中/ : /1 subagent running/,
        `${ctx} running strip must display 1 subagent running (got "${st.stripSumText}")`,
      )
      assert.equal(st.badgeCount, 1, `${ctx} ended badge must be rendered`)
      assert.equal(st.badgeMode, 'ended', `${ctx} badge mode must be "ended"`)
      assert.equal(st.badgeIsEnded, true, `${ctx} ended badge must carry .is-ended styling`)
      assert.equal(st.badgeHasDot, false, `${ctx} ended badge must NOT render running dot`)
      assert.equal(
        st.badgeText,
        lang === 'zh-CN' ? '已结束 3' : '3 ended',
        `${ctx} header must show ended badge instead of live "后台 1" (got "${st.badgeText}")`,
      )
      assert.ok(
        !/(后台运行中|Working in the background|子智能体运行中|subagent running)/.test(st.statusText),
        `${ctx} header status must not repeat running-strip subagent status (got "${st.statusText}")`,
      )
      assert.ok(
        st.badgeRect && st.barRect && st.badgeRect.width > 20 && st.badgeRect.height >= 20 && st.badgeRect.right <= st.barRect.right + 1,
        `${ctx} ended badge must fit cleanly inside header bar`,
      )
      assert.equal(st.docOverflowX, false, `${ctx} page must not horizontally overflow`)
      assert.notEqual(st.badgeColor, st.badgeBg, `${ctx} ended badge text and background must contrast`)
      endedColorsByTheme.set(theme, st.badgeColor)

      if ((lang === 'zh-CN' && theme === 'light') || (lang === 'en' && theme === 'dark')) {
        await saveShot(`${vp.label}-${lang}-${theme}-screenshot-ended`)
      }
      if (vp.label === 'phone-390' && lang === 'zh-CN' && theme === 'light') {
        await evalJson(`document.querySelector('.convo-bar-bg')?.click()`)
        await waitFor(`document.querySelector('.scard-dialog [data-sec="running"]')`, `${ctx} phone bg sheet opened from ended badge`)
        const sheetInfo = await evalJson(`(() => ({
          liveRows: document.querySelectorAll('.scard-dialog .scard-row').length,
          hasEndedFold: Boolean(document.querySelector('.scard-dialog .scard-bg-fold')),
        }))()`)
        assert.equal(sheetInfo.liveRows, 1, `${ctx} bg sheet shows the 1 live promoted CLI`)
        assert.equal(sheetInfo.hasEndedFold, true, `${ctx} bg sheet shows folded ended commands toggle`)
        await saveShot(`${vp.label}-${lang}-${theme}-screenshot-ended-sheet`)
      }
    }
  }

  // 3. Mixed: when BOTH promoted CLI and plain background command are listed in the
  //    visible running strip, neither duplicates into the header live badge (0 badge when
  //    no ended items; muted ended badge when ended items exist). Only an uncovered
  //    host-only plain command (absent from runningItems) produces a live "后台 1" badge!
  for (const vp of viewports) {
    for (const scenario of ['mixed-cli-and-plain', 'mixed-stale-herdr', 'mixed-with-ended', 'mixed-host-only-plain']) {
      for (const { lang, theme } of [
        { lang: 'zh-CN', theme: 'light' },
        { lang: 'en', theme: 'dark' },
      ]) {
        await openChat({ scenario, lang, theme, ...vp })
        const st = await inspectDom()
        const ctx = `[${vp.label} ${scenario} ${lang} ${theme}]`
        assert.equal(st.stripVisible, true, `${ctx} running strip must be visible`)
        assert.equal(st.docOverflowX, false, `${ctx} page must not horizontally overflow`)

        if (scenario === 'mixed-cli-and-plain' || scenario === 'mixed-stale-herdr') {
          assert.equal(st.badgeCount, 0, `${ctx} header bg badge must be hidden when strip lists both CLI and plain cmd (got "${st.badgeText}")`)
          assert.ok(
            !/(后台运行中|Working in the background|子智能体运行中|subagent running)/.test(st.statusText),
            `${ctx} header status must not repeat background text (got "${st.statusText}")`,
          )
        } else if (scenario === 'mixed-with-ended') {
          assert.equal(st.badgeCount, 1, `${ctx} ended badge must remain visible when ended items exist`)
          assert.equal(st.badgeMode, 'ended', `${ctx} all live items covered -> badge mode must be "ended"`)
          assert.equal(st.badgeIsEnded, true, `${ctx} ended badge must carry .is-ended class`)
          assert.equal(st.badgeHasDot, false, `${ctx} ended badge must NOT render running dot`)
          assert.equal(
            st.badgeText,
            lang === 'zh-CN' ? '已结束 3' : '3 ended',
            `${ctx} header must show ended count only when both live items are in running strip (got "${st.badgeText}")`,
          )
        } else {
          // mixed-host-only-plain: plain cmd is absent from runningItems -> uncovered live count = 1
          assert.equal(st.badgeCount, 1, `${ctx} header bg badge must be visible for uncovered host-only plain cmd`)
          assert.equal(st.badgeMode, 'live', `${ctx} uncovered host-only plain cmd badge mode must be "live"`)
          assert.equal(st.badgeIsEnded, false, `${ctx} live badge must not have .is-ended class`)
          assert.equal(st.badgeHasDot, true, `${ctx} live badge must render running dot`)
          assert.equal(
            st.badgeText,
            lang === 'zh-CN' ? '后台 1' : '1 in background',
            `${ctx} live badge must count ONLY the 1 uncovered host-only plain command (got "${st.badgeText}")`,
          )
          assert.notEqual(
            st.badgeColor,
            endedColorsByTheme.get(theme),
            `${ctx} live badge color must visually differ from ended badge color`,
          )
          assert.ok(
            st.badgeRect && st.barRect && st.badgeRect.width > 20 && st.badgeRect.height >= 20 && st.badgeRect.right <= st.barRect.right + 1,
            `${ctx} header bg badge must fit cleanly inside header bar`,
          )
          if (vp.label === 'phone-390' && lang === 'zh-CN' && theme === 'light') {
            await saveShot(`${vp.label}-${lang}-${theme}-mixed`)
            // Click header badge on phone -> opens background tasks bottom sheet with 2 live rows + folded ended toggle
            await evalJson(`document.querySelector('.convo-bar-bg')?.click()`)
            await waitFor(`document.querySelector('.scard-dialog [data-sec="running"]')`, `${ctx} phone bg sheet opened`)
            const sheetInfo = await evalJson(`(() => ({
              liveRows: document.querySelectorAll('.scard-dialog .scard-row').length,
              hasEndedFold: Boolean(document.querySelector('.scard-dialog .scard-bg-fold')),
            }))()`)
            assert.equal(sheetInfo.liveRows, 2, `${ctx} phone bg sheet must show exactly 2 deduplicated live items`)
            assert.equal(sheetInfo.hasEndedFold, true, `${ctx} phone bg sheet must still expose ended items`)
            await saveShot(`${vp.label}-${lang}-${theme}-mixed-sheet`)
          } else if (lang === 'zh-CN' && theme === 'light') {
            await saveShot(`${vp.label}-${lang}-${theme}-mixed`)
          }
        }
      }
    }
  }

  // 4. Ended-only (Rule 2 with 0 live): running strip absent, header shows muted "已结束 3" / "3 ended"
  for (const { lang, theme } of [
    { lang: 'zh-CN', theme: 'light' },
    { lang: 'en', theme: 'dark' },
  ]) {
    await openChat({ scenario: 'ended-only', lang, theme, ...viewports[0], expectStrip: false })
    const st = await inspectDom()
    const ctx = `[phone-390 ended-only ${lang} ${theme}]`
    assert.equal(st.stripVisible, false, `${ctx} running strip must be hidden when 0 live`)
    assert.equal(st.badgeCount, 1, `${ctx} ended badge must be visible`)
    assert.equal(st.badgeMode, 'ended')
    assert.equal(st.badgeHasDot, false)
    assert.equal(st.badgeText, lang === 'zh-CN' ? '已结束 3' : '3 ended')
  }

  console.log('test-bg-badge-promoted-cli: all browser checks passed (390x844, 820x1180, 1440x900; zh-CN/en; light/dark)')
} finally {
  if (ws) ws.close()
  proc.kill('SIGTERM')
  await new Promise((r) => server.close(r))
  removeTempDir(buildOutDir)
  removeTempDir(chromeUserDataDir)
}
