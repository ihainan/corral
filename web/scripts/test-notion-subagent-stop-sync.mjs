// End-to-end 5-width (390/820/1280/1440/2560 x light/dark) headless Chromium
// regression test covering:
// - Notion #16: Scrolled-out live native AGY subagent (agent: undefined in
//   bg_agent_list, absent from convo.running) renders the RunningWork strip
//   above the right pane's composer, omits redundant uncovered "1 in background"
//   header badge, opens SubPanel on click, and clears immediately from BOTH
//   sidebar and right strip as soon as a task completion event arrives in
//   convo.entries (even while herdr's bg_agent_list is still stale).
// - Notion #17: Interrupted AGY session transitions cleanly in Chat Mode from
//   Running + Stop button to Interrupted + Send button (no stuck running bar or
//   pending output placeholder), and clicking Stop when already stopped (200 OK
//   {ok: true, already_stopped: true}) succeeds cleanly with zero "picker or
//   dialog is open" error.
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

const PARENT_SID_16 = '11111111-2222-4333-8444-555555555516'
const SUB_ID_16 = '5357029e-1fae-4207-8283-91c35bcf3e50'
const SUB_TITLE_16 = 'Multi-Protocol Core & Migration'

const PARENT_SID_17 = '11111111-2222-4333-8444-555555555517'
const TITLE_17 = 'Model-Hub-Service'

function createScenarioState() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const subStartedMs = nowMs - 27 * 60 * 1000
  const subEndedMs = nowMs - 5 * 1000

  let scenario = 'n16-scrolled-live'
  let lang = 'en'
  let theme = 'light'
  let gen = 1
  let rev = 1
  let stopClicks = 0

  const makeSession = () => {
    const agent16 = {
      pane_id: 'w1:p1',
      agent: 'agy',
      status: 'idle',
      title: 'Core Gateway',
      since: nowMs - 60_000,
      cwd: '/srv/demo-gateway',
      session: PARENT_SID_16,
      // Keep stale bg_agent_list on BOTH n16-scrolled-live AND n16-completed-in-log
      // so we prove frontend clears immediately on transcript completion without
      // waiting up to 60s for the next host scan!
      ...(scenario === 'n16-scrolled-live' || scenario === 'n16-completed-in-log'
        ? {
            bg: 'running',
            bg_n: 1,
            bg_since: subStartedMs,
            bg_agent_list: [
              { id: SUB_ID_16, what: SUB_TITLE_16, since: subStartedMs },
            ],
          }
        : {}),
    }

    const agent17 = {
      pane_id: 'w1:p2',
      agent: 'agy',
      status: 'idle',
      interrupted: scenario === 'n17-interrupted',
      title: TITLE_17,
      since: nowMs - 30_000,
      cwd: '/srv/demo-hub',
      session: PARENT_SID_17,
    }

    return [
      {
        id: 'sess-1617',
        host_id: 1,
        host_name: 'dev-host',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'default',
        created_at: nowSec - 1800,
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
              label: 'workspace',
              number: 1,
              status: 'active',
              focused: true,
              agents: [agent16, agent17],
            },
          ],
        },
      },
    ]
  }

  const makeConvo16 = () => {
    const entries = [
      {
        seq: 1,
        rev: 1,
        id: 'step-100',
        role: 'user',
        ts: new Date(subStartedMs - 60_000).toISOString(),
        parts: [{ kind: 'text', text: 'Coordinate the protocol migration in parallel.' }],
      },
      {
        seq: 2,
        rev: 1,
        id: 'step-101',
        role: 'assistant',
        ts: new Date(subStartedMs + 10_000).toISOString(),
        parts: [{ kind: 'text', text: 'Dispatched worker subagent; transcript has scrolled past the invoke_subagent step.' }],
      },
    ]
    if (scenario === 'n16-completed-in-log') {
      entries.push({
        seq: 3,
        rev,
        id: 'step-102',
        role: 'note',
        ts: new Date(subEndedMs).toISOString(),
        parts: [
          {
            kind: 'event',
            event: {
              kind: 'task',
              task: 'agent',
              task_id: SUB_ID_16,
              status: 'completed',
              text: SUB_TITLE_16,
            },
          },
        ],
      })
    }
    return {
      available: true,
      bind: { pane: 'w1:p1', pid: 4100, start: 100, session: PARENT_SID_16, agent: 'agy' },
      agent_status: 'idle',
      title: 'Core Gateway',
      gen,
      rev,
      older: true,
      running: [], // Scrolled out of tail window!
      entries,
    }
  }

  const makeConvo17 = () => {
    if (scenario === 'n17-stuck-busy') {
      return {
        available: true,
        bind: { pane: 'w1:p2', pid: 4200, start: 200, session: PARENT_SID_17, agent: 'agy' },
        agent_status: 'busy',
        title: TITLE_17,
        gen,
        rev,
        older: false,
        running: [],
        entries: [
          {
            seq: 1,
            rev: 1,
            id: 'step-1',
            role: 'user',
            ts: new Date(nowMs - 45_000).toISOString(),
            parts: [{ kind: 'text', text: 'Run integration checks on Model-Hub-Service.' }],
          },
          {
            seq: 2,
            rev: 1,
            id: 'step-2',
            role: 'assistant',
            ts: new Date(nowMs - 40_000).toISOString(),
            parts: [
              {
                kind: 'tool',
                tool: {
                  id: 'step-2-0',
                  name: 'Bash',
                  title: 'Run integration suite',
                  detail: 'go test ./...',
                  done: false,
                },
              },
            ],
          },
        ],
      }
    }
    return {
      available: true,
      bind: { pane: 'w1:p2', pid: 4200, start: 200, session: PARENT_SID_17, agent: 'agy' },
      agent_status: 'idle',
      title: TITLE_17,
      gen,
      rev,
      older: false,
      running: [],
      entries: [
        {
          seq: 1,
          rev: 1,
          id: 'step-1',
          role: 'user',
          ts: new Date(nowMs - 45_000).toISOString(),
          parts: [{ kind: 'text', text: 'Run integration checks on Model-Hub-Service.' }],
        },
        {
          seq: 2,
          rev,
          id: 'step-2',
          role: 'assistant',
          ts: new Date(nowMs - 40_000).toISOString(),
          parts: [
            {
              kind: 'tool',
              tool: {
                id: 'step-2-0',
                name: 'Bash',
                title: 'Run integration suite',
                detail: 'go test ./...',
                done: true,
                rejected: true,
              },
            },
          ],
        },
        {
          seq: 3,
          rev,
          id: 'step-2-int',
          role: 'note',
          ts: new Date(nowMs - 5_000).toISOString(),
          parts: [{ kind: 'text', text: '[Request interrupted by user]' }],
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
        if (body.bumpGen !== false) gen++
        rev++
        sendJson(res, { ok: true, scenario, lang, theme, gen, rev, stopClicks })
      })
      return
    }
    if (p === '/api/_test/stats') {
      return sendJson(res, { stopClicks, scenario })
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
      return sendJson(res, [{ id: 1, name: 'dev-host', address: '10.0.0.1', port: 22, username: 'dev' }])
    }
    if (p === '/api/sessions') return sendJson(res, makeSession())
    if (p === '/api/sessions/sess-1617/conversation') {
      const pane = url.searchParams.get('pane') || 'w1:p1'
      return sendJson(res, pane === 'w1:p2' ? makeConvo17() : makeConvo16())
    }
    if (p === '/api/sessions/sess-1617/conversation/subagents') {
      return sendJson(res, {
        agents:
          scenario === 'n16-scrolled-live'
            ? [
                {
                  id: SUB_ID_16,
                  title: SUB_TITLE_16,
                  model: 'gemini-4-neon-high',
                  tokens: 18400,
                  steps: 12,
                  now: 'Running protocol tests',
                  ts: new Date(subStartedMs).toISOString(),
                },
              ]
            : [],
      })
    }
    if (p.startsWith('/api/sessions/sess-1617/conversation/subagent/')) {
      return sendJson(res, {
        available: true,
        gen: 1,
        rev: 1,
        title: SUB_TITLE_16,
        agent_status: 'busy',
        entries: [
          {
            seq: 1,
            rev: 1,
            id: 'sub-1',
            role: 'user',
            ts: new Date(subStartedMs).toISOString(),
            parts: [{ kind: 'text', text: 'Implement multi-protocol migration and run tests.' }],
          },
          {
            seq: 2,
            rev: 1,
            id: 'sub-2',
            role: 'assistant',
            ts: new Date(nowMs - 10_000).toISOString(),
            parts: [{ kind: 'text', text: 'Running protocol tests across adapters.' }],
          },
        ],
      })
    }
    if (p === '/api/sessions/sess-1617/conversation/interrupt' && req.method === 'POST') {
      void readBody(req).then(() => {
        stopClicks++
        scenario = 'n17-interrupted'
        rev++
        sendJson(res, { ok: true, already_stopped: true })
      })
      return
    }
    if (p === '/api/sessions/sess-1617/conversation/seen' && req.method === 'POST') {
      return sendJson(res, { ok: true })
    }
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') return sendJson(res, [])
    return sendJson(res, {})
  }

  return { handler }
}

const bin = findChromium()
const requireBrowser = cliArgs.includes('--require-browser')
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-notion-subagent-stop-sync: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const cacheBase = join(webDir, 'node_modules', '.cache', 'notion-1617-e2e')
mkdirSync(cacheBase, { recursive: true })
const buildOutDir = await appDist()
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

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
const origin = `http://127.0.0.1:${server.address().port}`

const proc = spawn(
  bin,
  [
    '--headless',
    '--disable-gpu',
    '--no-sandbox',
    '--disable-extensions',
    `--user-data-dir=${chromeUserDataDir}`,
    ...testBrowserFlags,
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)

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
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', rej, { once: true })
  })

  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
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

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('DOM.enable')

  const evalJson = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || 'JS eval error')
    return r.result?.value
  }

  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const start = Date.now()
    while (Date.now() - start < timeoutMs) {
      const v = await evalJson(expr)
      if (v) return v
      await new Promise((r) => setTimeout(r, 80))
    }
    throw new Error(`timeout waiting for: ${label}`)
  }

  const setBackendState = async (body) => {
    const res = await fetch(`${origin}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    assert.equal(res.status, 200)
    return res.json()
  }

  const openPane = async ({ scenario, pane, theme, width, height, mobile, lang = 'en' }) => {
    await setBackendState({ scenario, theme, lang })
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
    const url = `${origin}/agents?s=sess-1617&pane=${encodeURIComponent(pane)}`
    await cdp('Page.navigate', { url })
    await waitFor(`Boolean(document.querySelector('.convo-bar'))`, `convo bar ready (${scenario} ${width} ${theme})`)
    await new Promise((r) => setTimeout(r, 250))
  }

  const geometryAudit = async (ctx) => {
    const g = await evalJson(`(() => {
      const vw = window.innerWidth;
      const docOverflowX = document.documentElement.scrollWidth > vw + 1;
      const bar = document.querySelector('.convo-bar');
      const barRect = bar ? bar.getBoundingClientRect() : null;
      const strip = document.querySelector('.convo-running');
      const stripRect = strip ? strip.getBoundingClientRect() : null;
      const comp = document.querySelector('.composer');
      const compRect = comp ? comp.getBoundingClientRect() : null;
      const stripOverlapsComp = Boolean(stripRect && compRect && stripRect.height > 0 && compRect.height > 0 && stripRect.bottom > compRect.top + 1);
      const barOverflows = Boolean(barRect && barRect.right > vw + 1);
      const stripOverflows = Boolean(stripRect && stripRect.height > 0 && stripRect.right > vw + 1);
      return { vw, docOverflowX, barOverflows, stripOverflows, stripOverlapsComp };
    })()`)
    assert.equal(g.docOverflowX, false, `${ctx}: horizontal document overflow`)
    assert.equal(g.barOverflows, false, `${ctx}: header bar overflows viewport`)
    assert.equal(g.stripOverflows, false, `${ctx}: running strip overflows viewport`)
    assert.equal(g.stripOverlapsComp, false, `${ctx}: running strip overlaps composer`)
  }

  const viewports = [
    { label: 'phone-390', width: 390, height: 844, mobile: true },
    { label: 'tablet-820', width: 820, height: 1180, mobile: true },
    { label: 'laptop-1280', width: 1280, height: 800, mobile: false },
    { label: 'desktop-1440', width: 1440, height: 900, mobile: false },
    { label: 'wide-2560', width: 2560, height: 1440, mobile: false },
  ]

  // PART A — Notion #16 across all 5 widths x light/dark
  for (const vp of viewports) {
    for (const theme of ['light', 'dark']) {
      const ctx = `[#16 ${vp.label} ${theme}]`
      await openPane({ scenario: 'n16-scrolled-live', pane: 'w1:p1', theme, ...vp })
      await waitFor(`Boolean(document.querySelector('.convo-running'))`, `${ctx} RunningWork strip visible`)

      const stLive = await evalJson(`(() => {
        const strip = document.querySelector('.convo-running');
        const what = document.querySelector('.convo-running-what');
        const badge = document.querySelector('.convo-bar-bg');
        const sidebarTasks = [...document.querySelectorAll('.convo-list-tasks, .convo-list-task, .convo-list-bg')].map((el) => (el.textContent || '').trim()).join(' ');
        return {
          stripVisible: Boolean(strip && strip.getBoundingClientRect().height > 0),
          stripText: (strip?.textContent || '').trim(),
          whatTag: what?.tagName || '',
          whatText: (what?.textContent || '').trim(),
          badgeCount: document.querySelectorAll('.convo-bar-bg').length,
          badgeText: (badge?.textContent || '').trim(),
          sidebarText: sidebarTasks,
        };
      })()`)

      assert.equal(stLive.stripVisible, true, `${ctx}: RunningWork strip must be visible for scrolled-out native subagent`)
      assert.ok(stLive.stripText.includes(SUB_TITLE_16), `${ctx}: RunningWork must show "${SUB_TITLE_16}", got "${stLive.stripText}"`)
      assert.equal(stLive.whatTag, 'BUTTON', `${ctx}: subagent item must be clickable button`)
      assert.equal(stLive.badgeCount, 0, `${ctx}: redundant header "1 in background" badge must be omitted (got "${stLive.badgeText}")`)
      await geometryAudit(ctx)

      // Click RunningWork item -> opens SubPanel!
      await evalJson(`document.querySelector('button.convo-running-what')?.click()`)
      await waitFor(`Boolean(document.querySelector('.convo-panel.convo-sub'))`, `${ctx} SubPanel opened`)
      const subTitle = await evalJson(`(document.querySelector('.convo-panel.convo-sub .convo-sub-title')?.textContent || '').trim()`)
      assert.ok(subTitle.includes(SUB_TITLE_16), `${ctx}: SubPanel title must include "${SUB_TITLE_16}", got "${subTitle}"`)

      // Close SubPanel via Escape before testing immediate completion clearing
      await evalJson(`document.querySelector('.convo-panel.convo-sub .convo-panel-close, .convo-panel.convo-sub button[aria-label*="Close"], .convo-panel.convo-sub button[aria-label*="关闭"]')?.click()`)
      await new Promise((r) => setTimeout(r, 150))

      // Transition backend: task completion event arrives in convo.entries while
      // herdr's bg_agent_list, bg='running', and bg_n=1 are STILL stale (same herdrGen!).
      await setBackendState({ scenario: 'n16-completed-in-log', bumpGen: false })
      await waitFor(
        `!document.querySelector('.convo-running') && !/background/i.test(document.querySelector('.convo-bar-status')?.textContent || '') && !document.querySelector('.convo-bar-bg')`,
        `${ctx} RunningWork strip & header bg state clear immediately on transcript completion`,
        8000,
      )
      const clearedHeader = await evalJson(`(() => {
        const stEl = document.querySelector('.convo-bar-status');
        return {
          statusText: (stEl?.textContent || '').trim(),
          statusClass: stEl?.className || '',
          badgeCount: document.querySelectorAll('.convo-bar-bg').length,
        };
      })()`)
      assert.equal(clearedHeader.badgeCount, 0, `${ctx}: header bg badge must stay absent after completion`)
      assert.doesNotMatch(clearedHeader.statusText, /background/i, `${ctx}: header status must leave background state (got "${clearedHeader.statusText}")`)
      assert.doesNotMatch(clearedHeader.statusClass, /\bis-bg\b/, `${ctx}: header status class must leave is-bg (got "${clearedHeader.statusClass}")`)
      if (!vp.mobile) {
        await waitFor(
          `(() => {
            const list = document.querySelector('.convo-list');
            const curRow = document.querySelector('.convo-side .convo-list-row[aria-current="true"]');
            const hasSubText = (list?.textContent || '').includes('${SUB_TITLE_16}');
            const hasBgChip = Boolean(curRow?.querySelector('.convo-list-bg'));
            const stEl = curRow?.querySelector('.convo-list-status');
            const hasBgClass = Boolean(curRow?.classList.contains('is-bg') || stEl?.classList.contains('is-bg'));
            return !hasSubText && !hasBgChip && !hasBgClass;
          })()`,
          `${ctx} sidebar parent row leaves bg state and clears stale native subagent immediately`,
          8000,
        )
      }
      await geometryAudit(`${ctx}-cleared`)
    }
  }

  // PART B — Notion #17 across all 5 widths x light/dark
  for (const vp of viewports) {
    for (const theme of ['light', 'dark']) {
      const ctx = `[#17 ${vp.label} ${theme}]`
      await openPane({ scenario: 'n17-stuck-busy', pane: 'w1:p2', theme, ...vp })

      // Initially stuck busy: Stop button (.composer-send.is-stop or .convo-stop) is shown.
      await waitFor(
        `Boolean(document.querySelector('.composer-send.is-stop, .convo-stop'))`,
        `${ctx} Stop button visible while busy`,
      )
      await geometryAudit(`${ctx}-busy`)

      // Click Stop -> backend returns 200 OK {ok: true, already_stopped: true}
      // and subsequent conversation poll delivers idle + [Request interrupted by user].
      await evalJson(`(document.querySelector('.convo-stop') || document.querySelector('.composer-send.is-stop'))?.click()`)

      await waitFor(
        `!document.querySelector('.convo-runbar') && !document.querySelector('.composer-send.is-stop') && Boolean(document.querySelector('.composer-send')) && /Interrupted/i.test(document.querySelector('.convo-bar-status')?.textContent || '')`,
        `${ctx} transitions cleanly from Running+Stop to Interrupted+Send`,
        10000,
      )

      const stStopped = await evalJson(`(() => {
        const status = (document.querySelector('.convo-bar-status')?.textContent || '').trim();
        const errBanner = (document.querySelector('.convo-send-err-banner')?.textContent || '').trim();
        const bodyText = (document.body.textContent || '');
        return {
          status,
          errBanner,
          hasRunningBar: Boolean(document.querySelector('.convo-runbar')),
          hasStopBtn: Boolean(document.querySelector('.composer-send.is-stop, .convo-stop')),
          hasSendBtn: Boolean(document.querySelector('.composer-send')),
          hasDialogErr: /picker or dialog is open/i.test(bodyText),
          hasPendingPlaceholder: /Output appears here once a step completes/i.test(bodyText),
        };
      })()`)

      assert.equal(stStopped.hasRunningBar, false, `${ctx}: Running bar must be gone after stop sync`)
      assert.equal(stStopped.hasStopBtn, false, `${ctx}: Stop button must switch back to Send button`)
      assert.equal(stStopped.hasSendBtn, true, `${ctx}: Send button must be visible`)
      assert.equal(stStopped.hasDialogErr, false, `${ctx}: must NEVER show "picker or dialog is open" error`)
      assert.equal(stStopped.errBanner, '', `${ctx}: no error banner expected (got "${stStopped.errBanner}")`)
      assert.equal(stStopped.hasPendingPlaceholder, false, `${ctx}: no stuck "Output appears here once a step completes."`)
      assert.match(stStopped.status, /Interrupted/i, `${ctx}: header status must show Interrupted (got "${stStopped.status}")`)
      await geometryAudit(`${ctx}-interrupted`)
    }
  }

  console.log('test-notion-subagent-stop-sync: all 5-width x light/dark Chromium checks passed (#16 & #17)')
} finally {
  if (ws) ws.close()
  proc.kill('SIGTERM')
  await new Promise((r) => server.close(r))
  removeTempDir(chromeUserDataDir)
}
