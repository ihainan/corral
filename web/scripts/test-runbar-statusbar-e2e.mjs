// Real headless Chromium E2E test for:
// 1. RunningStatusBar active step (earliest unfinished tool + queued badge, narrow "+N")
//    and single-place display (collapsed thread work group shows completed summary only,
//    never repeats active step; expanding reveals live step; pure unfinished group hidden).
// 2. Workbench status bar 1px vertical dividers between visible left items (dividers = visible - 1,
//    zero stray lines when items hide, visible under light/dark/custom --wb-* themes,
//    checked on both AgentsChat and Terminal).
// 3. Clear status bar quota phrasing (EN "Claude · 38% used this week · resets in 5d 2h",
//    ZH "Claude · 本周已用 38% · 5 天 2 小时后重置") with progressive omission and full tooltip/aria-label.
// 4. CorraldStatusBarItem hidden when healthy running, shown when updating ("Helper daemon updating")
//    or degraded ("Updates slightly slower" / "状态更新稍慢" in plain color, full SSH-fallback explanation
//    with affected caps and version in title/aria-label); clicking navigates to /hosts/:id/edit?tab=tools#corrald,
//    scrolls #corrald card into viewport, and focuses it while keeping full host tools info intact.
// Optional: pass `--shots-dir=<dir>` to save 390/820/1440 x zh/en x light/dark screenshots.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitPageTarget, waitViewportReady } from './cdp-target.mjs'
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

function createMockServer() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)
  const turnStartMs = nowMs - 76_000

  let lang = 'zh-CN'
  let theme = 'light'
  let termTheme = 'ui'
  let corraldMode = 'healthy' // 'healthy' | 'degraded' | 'updating'
  let convoMode = 'mixed' // 'mixed' (completed + 2 unfinished) | 'unfinishedOnly' (2 unfinished only)
  let gen = 1
  let rev = 1

  const makeSessions = () => [
    {
      id: 'sess-runbar',
      host_id: 1,
      host_name: 'dev-box',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'main',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'dev-box',
      meta: {
        t: 'herdr',
        session: 'main',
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
                status: 'working',
                title: 'Inspect sheet pipeline',
                since: turnStartMs,
                cwd: '/srv/corral',
                session: 'claude-sess-1',
              },
            ],
          },
        ],
      },
    },
  ]

  const makeConversation = () => {
    const entries = [
      {
        seq: 1,
        rev: 1,
        id: 'u-1',
        role: 'user',
        ts: new Date(turnStartMs).toISOString(),
        parts: [{ kind: 'text', text: 'Run verification script and inspect sheet.png.' }],
      },
    ]
    if (convoMode === 'mixed') {
      entries.push(
        {
          seq: 2,
          rev: 1,
          id: 'a-1',
          role: 'assistant',
          ts: new Date(turnStartMs + 5_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 't-read-1', name: 'Read', detail: '/srv/corral/src/parser.ts', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 't-read-2', name: 'Read', detail: '/srv/corral/src/render.ts', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 't-bash-0', name: 'Bash', detail: 'git status --short', done: true, result: 'M src/render.ts' } },
          ],
        },
        {
          seq: 3,
          rev,
          id: 'a-2',
          role: 'assistant',
          ts: new Date(turnStartMs + 12_000).toISOString(),
          parts: [
            { kind: 'tool', tool: { id: 't-bash-1', name: 'Bash', detail: 'sleep 120 && verify-sheet', done: false } },
            { kind: 'tool', tool: { id: 't-read-3', name: 'Read', detail: '/srv/corral/artifacts/sheet.png', done: false } },
          ],
        },
      )
    } else {
      entries.push({
        seq: 2,
        rev,
        id: 'a-1',
        role: 'assistant',
        ts: new Date(turnStartMs + 4_000).toISOString(),
        parts: [
          { kind: 'tool', tool: { id: 't-bash-1', name: 'Bash', detail: 'sleep 120 && verify-sheet', done: false } },
          { kind: 'tool', tool: { id: 't-read-3', name: 'Read', detail: '/srv/corral/artifacts/sheet.png', done: false } },
        ],
      })
    }
    return {
      available: true,
      bind: { pane: 'w1:p1', pid: 4200, start: 100, session: 'claude-sess-1', agent: 'claude' },
      agent_status: 'busy',
      title: 'Inspect sheet pipeline',
      gen,
      rev,
      older: false,
      meta: {
        model: 'claude-opus-4-6',
        mode: 'default',
        branch: 'feat/runbar-polish',
        context: 42_000,
        window: 200_000,
        turn_out: 21_200,
      },
      running: [],
      entries,
    }
  }

  const makeCorrald = () => {
    if (corraldMode === 'updating') {
      return {
        state: 'updating',
        version: '0.4.2',
        gateway_version: '0.4.3',
        running: { pid: 4321, uptime_s: 7200, rss_kb: 24576 },
        users: { count: 1, others: [] },
        caps: { locate: 'ok', watch: 'ok', convo: 'ok', send: 'ok', answer: 'ok' },
        op: { id: 'op-1', kind: 'update', state: 'running', step: 'upload', steps: ['check', 'upload', 'verify', 'install', 'start'] },
        files: ['~/.local/lib/corral/corrald-0.4.2/corrald'],
        admin_disabled: false,
      }
    }
    const caps =
      corraldMode === 'degraded'
        ? { locate: 'ok', watch: 'failed', convo: 'degraded', send: 'ok', answer: 'ok' }
        : { locate: 'ok', watch: 'ok', convo: 'ok', send: 'ok', answer: 'ok' }
    return {
      state: 'running',
      version: '0.4.2',
      running: { pid: 4321, uptime_s: 7200, rss_kb: 24576 },
      users: { count: 1, others: [] },
      caps,
      files: ['~/.local/lib/corral/corrald-0.4.2/corrald'],
      admin_disabled: false,
    }
  }

  const hostObj = {
    id: 1,
    name: 'dev-box',
    address: '10.0.0.10',
    port: 22,
    username: 'dev',
    auth: 'key',
    credential_id: 1,
    version: 3,
    host_key_trusted: true,
    corrald_running: true,
    last_connected_at: nowSec - 60,
    capabilities: { herdr: 'ok', tmux: 'ok' },
    diagnostics: {
      checked_at: nowSec - 60,
      herdr: { installed: true, version: '0.9.5' },
      tmux: { installed: true, version: '3.4' },
    },
  }

  const handler = (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname
    if (p === '/api/_test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        if (body.lang !== undefined) lang = body.lang
        if (body.theme !== undefined) theme = body.theme
        if (body.termTheme !== undefined) termTheme = body.termTheme
        if (body.corraldMode !== undefined) corraldMode = body.corraldMode
        if (body.convoMode !== undefined) convoMode = body.convoMode
        gen++
        rev++
        sendJson(res, { ok: true, lang, theme, termTheme, corraldMode, convoMode, gen, rev })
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
      return sendJson(res, { seq: gen, prefs: { lang, theme, termTheme, onboardingDismissed: true } })
    }
    if (p === '/api/hosts') return sendJson(res, [hostObj])
    if (p === '/api/hosts/1') return sendJson(res, hostObj)
    if (p === '/api/hosts/1/corrald') return sendJson(res, makeCorrald())
    if (p === '/api/hosts/1/install-herdr') return sendJson(res, { state: 'idle' })
    if (p === '/api/hosts/1/ask-hook') return sendJson(res, { installed: false })
    if (p === '/api/hosts/1/bell-hook') return sendJson(res, { installed: false })
    if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSessions())
    if (p === '/api/sessions/sess-runbar') return sendJson(res, makeSessions()[0])
    if (p === '/api/sessions/sess-runbar/conversation') return sendJson(res, makeConversation())
    if (p === '/api/sessions/sess-runbar/conversation/quota') {
      const resetInSec = 5 * 86400 + 2 * 3600 + 20
      return sendJson(res, {
        known: true,
        plan: 'pro',
        weekly: { used: 38, resets_at: Math.floor(Date.now() / 1000) + resetInSec, at: Math.floor(Date.now() / 1000) - 30 },
        updated_at: Math.floor(Date.now() / 1000) - 30,
      })
    }
    if (p === '/api/sessions/sess-runbar/conversation/git') {
      return sendJson(res, { upstream: 'origin/main', ahead: 2, behind: 0 })
    }
    if (p === '/api/sessions/sess-runbar/conversation/turns') {
      return sendJson(res, { gen, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
    }
    if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p === '/api/corrald/notices') return sendJson(res, { notices: [] })
    if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
    if (p === '/api/shared' || p === '/api/me/tokens' || p === '/api/credentials') {
      return sendJson(res, p === '/api/credentials' ? [{ id: 1, name: 'default-key', kind: 'key', fingerprint: 'SHA256:abc' }] : [])
    }
    return sendJson(res, {})
  }

  return { handler }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-runbar-statusbar-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'runbar-statusbar-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const { handler: apiHandler } = createMockServer()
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
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)

const endBrowser = () => {
  try {
    proc.kill('SIGKILL')
  } catch {}
}
process.once('exit', endBrowser)
for (const [sig, code] of [['SIGTERM', 143], ['SIGINT', 130], ['SIGHUP', 129]]) process.once(sig, () => process.exit(code))

let ws
try {
  const port = await new Promise((resolvePort, rejectPort) => {
    let stderr = ''
    const timer = setTimeout(() => rejectPort(new Error(`chromium CDP timeout: ${stderr}`)), 60_000)
    proc.stderr.on('data', (chunk) => {
      stderr += chunk.toString()
      const m = /DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//.exec(stderr)
      if (m) {
        clearTimeout(timer)
        resolvePort(Number(m[1]))
      }
    })
    proc.on('exit', (code) => {
      clearTimeout(timer)
      rejectPort(new Error(`chromium exited ${code}: ${stderr}`))
    })
  })

  const page = await waitPageTarget(port)
  ws = new WebSocket(page.webSocketDebuggerUrl)
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', rej, { once: true })
  })

  let msgId = 0
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const data = JSON.parse(String(ev.data))
    if (data.id && pending.has(data.id)) {
      const { resolve: r, reject: j } = pending.get(data.id)
      pending.delete(data.id)
      if (data.error) j(new Error(data.error.message || JSON.stringify(data.error)))
      else r(data.result)
    }
  })
  const send = (method, params = {}) =>
    new Promise((resolveCmd, rejectCmd) => {
      const id = ++msgId
      pending.set(id, { resolve: resolveCmd, reject: rejectCmd })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJson = async (expr) => {
    const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || JSON.stringify(r.exceptionDetails))
    return r.result.value
  }
  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    let last = null
    while (Date.now() < deadline) {
      last = await evalJson(expr)
      if (last) return last
      await new Promise((r) => setTimeout(r, 80))
    }
    throw new Error(`timeout waiting for ${label}; last=${JSON.stringify(last)}`)
  }
  const setViewport = async (width, height, mobile = false) => {
    await send('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: 2,
      mobile,
    })
    await waitViewportReady(evalJson, width, height, { mobile })
  }
  const setServerState = async (patch) => {
    await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(patch),
    })
  }
  const openPage = async (urlPath, { width, height, mobile = false, lang, theme, termTheme = 'ui', corraldMode = 'healthy', convoMode = 'mixed' }) => {
    await setServerState({ lang, theme, termTheme, corraldMode, convoMode })
    await setViewport(width, height, mobile)
    // Navigate to about:blank first so localStorage + SPA state reset cleanly.
    const curHref = await evalJson('location.href')
    if (!String(curHref).startsWith(baseUrl)) {
      await send('Page.navigate', { url: `${baseUrl}/agents` })
      await waitFor('document.readyState === "complete"', 'initial load')
    }
    await evalJson(`(() => {
      window.__outgoing = true;
      localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
      localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
      localStorage.setItem('corral.prefs.last', '1');
      localStorage.setItem('corral.prefs.1', JSON.stringify({ lang: ${JSON.stringify(lang)}, theme: ${JSON.stringify(theme)}, termTheme: ${JSON.stringify(termTheme)}, onboardingDismissed: true }));
    })()`)
    const sep = urlPath.includes('?') ? '&' : '?'
    const [pathAndQ, hash = ''] = urlPath.split('#')
    const bustUrl = `${baseUrl}${pathAndQ}${sep}_r=${Date.now()}${hash ? '#' + hash : ''}`
    await send('Page.navigate', { url: bustUrl })
    await waitFor('!window.__outgoing && document.readyState === "complete"', `load ${urlPath}`)
    await waitViewportReady(evalJson, width, height, { mobile })
  }
  const snap = async (name) => {
    if (!shotsDirArg) return
    await evalJson('new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))')
    const { data } = await send('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, name), Buffer.from(data, 'base64'))
  }

  await send('Page.enable')
  await send('Runtime.enable')

  const measureStatusBarExpr = `(() => {
    const left = document.querySelector('.wb-status-left');
    if (!left) return null;
    const isVis = (el) => {
      const cs = getComputedStyle(el);
      return cs.display !== 'none' && cs.visibility !== 'hidden' && !el.hidden && el.getClientRects().length > 0;
    };
    const items = [...left.querySelectorAll('.wb-status-item, .convo-runs.in-status > .convo-runs-item')].filter(isVis);
    const dividers = items.filter((el) => {
      if (!el.hasAttribute('data-wb-sep')) return false;
      const before = getComputedStyle(el, '::before');
      return before.content && before.content !== 'none' && parseFloat(before.width) === 1 && parseFloat(before.height) >= 10 && before.backgroundColor !== 'rgba(0, 0, 0, 0)' && before.backgroundColor !== 'transparent';
    });
    const firstHasSep = items.length > 0 ? items[0].hasAttribute('data-wb-sep') : false;
    const sepInsideSession = !!left.querySelector('.wb-status-session [data-wb-sep]');
    const sepInsideQuota = !!left.querySelector('.wb-quota [data-wb-sep]');
    const dividerBg = dividers.length > 0 ? getComputedStyle(dividers[0], '::before').backgroundColor : '';
    const barBg = getComputedStyle(left.closest('.wb-status')).backgroundColor;
    const corraldEl = left.querySelector('.wb-status-corrald');
    const quotaBtn = left.querySelector('.wb-quota')?.closest('.wb-status-item');
    const quotaUntil = left.querySelector('.wb-quota-until');
    const quotaAgentName = left.querySelector('.wb-quota-agent-name');
    return {
      visibleCount: items.length,
      dividerCount: dividers.length,
      firstHasSep,
      sepInsideSession,
      sepInsideQuota,
      dividerBg,
      barBg,
      corraldText: corraldEl ? corraldEl.innerText.trim() : null,
      corraldTitle: corraldEl ? corraldEl.getAttribute('title') : null,
      corraldAria: corraldEl ? corraldEl.getAttribute('aria-label') : null,
      corraldIsWarn: corraldEl ? corraldEl.classList.contains('is-warn') : false,
      quotaText: quotaBtn ? quotaBtn.innerText.replace(/\\s+/g, ' ').trim() : null,
      quotaTitle: quotaBtn ? quotaBtn.getAttribute('title') : null,
      quotaAria: quotaBtn ? quotaBtn.getAttribute('aria-label') : null,
      quotaUntilVisible: quotaUntil ? getComputedStyle(quotaUntil).display !== 'none' : false,
      quotaAgentNameVisible: quotaAgentName ? getComputedStyle(quotaAgentName).display !== 'none' : false,
    };
  })()`

  // =========================================================================
  // 1. AgentsChat: 1440px zh-CN light (healthy corrald -> hidden, mixed work)
  // =========================================================================
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'light',
    corraldMode: 'healthy',
    convoMode: 'mixed',
  })
  await waitFor('Boolean(document.querySelector(".convo-runbar-desc") && document.querySelector(".wb-quota"))', 'runbar + quota')

  const mixedZh = await evalJson(`(() => {
    const runbar = document.querySelector('.convo-runbar');
    const works = [...document.querySelectorAll('.convo-work')];
    const workText = works.map(w => w.innerText.trim()).join('\\n');
    const bodyText = document.body.innerText;
    const matches = (bodyText.match(/sleep 120 && verify-sheet/g) || []).length;
    const sheetInWorkOrRunbar = ((workText + '\\n' + runbar.innerText).match(/sheet\\.png/g) || []).length;
    const qFull = document.querySelector('.convo-runbar-queued-full');
    const qShort = document.querySelector('.convo-runbar-queued-short');
    return {
      runbarText: runbar.innerText.replace(/\\s+/g, ' ').trim(),
      workCount: works.length,
      workText,
      sleepCount: matches,
      sheetCount: sheetInWorkOrRunbar,
      queuedFullVisible: qFull ? getComputedStyle(qFull).display !== 'none' : false,
      queuedShortVisible: qShort ? getComputedStyle(qShort).display !== 'none' : false,
    };
  })()`)
  assert.equal(mixedZh.sleepCount, 1, `active step must appear exactly once when collapsed, got ${mixedZh.sleepCount} (${mixedZh.workText})`)
  assert.equal(mixedZh.sheetCount, 0, `queued Read sheet.png must not appear in collapsed header or runbar, got ${mixedZh.sheetCount}`)
  assert.ok(mixedZh.runbarText.includes('Bash'), `runbar should show Bash: ${mixedZh.runbarText}`)
  assert.ok(mixedZh.runbarText.includes('sleep 120 && verify-sheet'), `runbar should show Bash command: ${mixedZh.runbarText}`)
  assert.ok(mixedZh.runbarText.includes('另有 1 项等待'), `runbar should show Chinese queued text: ${mixedZh.runbarText}`)
  assert.equal(mixedZh.queuedFullVisible, true)
  assert.equal(mixedZh.queuedShortVisible, false)
  assert.equal(mixedZh.workCount, 1)
  assert.ok(!mixedZh.workText.includes('sleep 120'), `collapsed work header must not repeat active step: ${mixedZh.workText}`)
  assert.ok(!mixedZh.workText.includes('正在'), `collapsed work header must summarize completed steps, not live wording: ${mixedZh.workText}`)

  const sbHealthyZh = await evalJson(measureStatusBarExpr)
  assert.equal(sbHealthyZh.corraldText, null, 'healthy corrald must be hidden from status bar')
  assert.ok(sbHealthyZh.visibleCount >= 3, `expected >= 3 status bar items, got ${sbHealthyZh.visibleCount}`)
  assert.equal(sbHealthyZh.dividerCount, sbHealthyZh.visibleCount - 1, `dividers (${sbHealthyZh.dividerCount}) must equal visibleItems - 1 (${sbHealthyZh.visibleCount - 1})`)
  assert.equal(sbHealthyZh.firstHasSep, false)
  assert.equal(sbHealthyZh.sepInsideSession, false)
  assert.equal(sbHealthyZh.sepInsideQuota, false)
  assert.ok(sbHealthyZh.quotaText.includes('Claude') && sbHealthyZh.quotaText.includes('本周已用 38%') && sbHealthyZh.quotaText.includes('5 天 2 小时后重置'), `unexpected zh quota text: ${sbHealthyZh.quotaText}`)
  assert.ok(sbHealthyZh.quotaAria.includes('Claude') && sbHealthyZh.quotaAria.includes('本周已用 38%') && sbHealthyZh.quotaAria.includes('5 天 2 小时后重置'))
  await snap('agents-1440-zh-light.png')

  // Expand the collapsed work group and confirm active step IS visible inside the expanded body.
  await evalJson('document.querySelector(".convo-work-head").click()')
  const expandedText = await waitFor('document.querySelector(".convo-work-body")?.innerText || ""', 'expanded work body')
  assert.ok(expandedText.includes('sleep 120 && verify-sheet'), 'expanded work body must show active Bash step')
  assert.ok(expandedText.includes('sheet.png'), 'expanded work body must show queued Read step')

  // Pure unfinished work group (0 completed steps) -> suppressed entirely in thread while runbar shown.
  await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'light',
    corraldMode: 'healthy',
    convoMode: 'unfinishedOnly',
  })
  await waitFor('Boolean(document.querySelector(".convo-runbar-desc"))', 'unfinishedOnly runbar')
  const unfinOnly = await evalJson(`(() => ({
    workCount: document.querySelectorAll('.convo-work').length,
    sleepCount: (document.body.innerText.match(/sleep 120 && verify-sheet/g) || []).length,
  }))()`)
  assert.equal(unfinOnly.workCount, 0, 'pure unfinished work group must not render an inline row while runbar is shown')
  assert.equal(unfinOnly.sleepCount, 1, 'active step appears exactly once in runbar')

  // =========================================================================
  // 2. Full screenshot & geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark
  //    (with degraded corrald so status bar item + dividers + truncation are verified too!)
  // =========================================================================
  const matrix = [
    { width: 1440, height: 900, mobile: false, lang: 'en', theme: 'light' },
    { width: 1440, height: 900, mobile: false, lang: 'zh-CN', theme: 'dark' },
    { width: 1440, height: 900, mobile: false, lang: 'en', theme: 'dark' },
    { width: 820, height: 1000, mobile: false, lang: 'zh-CN', theme: 'light' },
    { width: 820, height: 1000, mobile: false, lang: 'en', theme: 'light' },
    { width: 820, height: 1000, mobile: false, lang: 'zh-CN', theme: 'dark' },
    { width: 820, height: 1000, mobile: false, lang: 'en', theme: 'dark' },
    { width: 390, height: 844, mobile: true, lang: 'zh-CN', theme: 'light' },
    { width: 390, height: 844, mobile: true, lang: 'en', theme: 'light' },
    { width: 390, height: 844, mobile: true, lang: 'zh-CN', theme: 'dark' },
    { width: 390, height: 844, mobile: true, lang: 'en', theme: 'dark' },
  ]

  for (const cfg of matrix) {
    await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
      ...cfg,
      corraldMode: 'degraded',
      convoMode: 'mixed',
    })
    await waitFor('Boolean(document.querySelector(".convo-runbar-desc"))', `runbar ${cfg.width} ${cfg.lang} ${cfg.theme}`)
    if (cfg.width >= 760) {
      await waitFor('Boolean(document.querySelector(".wb-status-corrald") && document.querySelector(".wb-quota"))', `statusbar ${cfg.width}`)
    }
    const check = await evalJson(`(() => {
      const bodyText = document.body.innerText;
      const runbar = document.querySelector('.convo-runbar');
      const qFull = document.querySelector('.convo-runbar-queued-full');
      const qShort = document.querySelector('.convo-runbar-queued-short');
      return {
        sleepCount: (bodyText.match(/sleep 120 && verify-sheet/g) || []).length,
        runbarText: runbar.innerText.replace(/\\s+/g, ' ').trim(),
        queuedFullVisible: qFull ? getComputedStyle(qFull).display !== 'none' : false,
        queuedShortVisible: qShort ? getComputedStyle(qShort).display !== 'none' : false,
      };
    })()`)
    assert.equal(check.sleepCount, 1, `${cfg.width}/${cfg.lang}/${cfg.theme}: active step must appear once`)
    if (cfg.width === 390) {
      assert.equal(check.queuedShortVisible, true, '390px narrow screen must show compact +1 badge')
      assert.equal(check.queuedFullVisible, false, '390px narrow screen must hide full queued text')
    } else {
      assert.equal(check.queuedFullVisible, true, `${cfg.width}px must show full queued text`)
      assert.ok(
        cfg.lang === 'zh-CN' ? check.runbarText.includes('另有 1 项等待') : check.runbarText.includes('+1 queued'),
        `${cfg.width}/${cfg.lang}: unexpected runbar queued text: ${check.runbarText}`,
      )
    }

    if (cfg.width >= 760) {
      const sb = await evalJson(measureStatusBarExpr)
      assert.equal(sb.dividerCount, sb.visibleCount - 1, `${cfg.width}/${cfg.lang}/${cfg.theme}: dividers must equal visibleItems - 1`)
      assert.equal(sb.firstHasSep, false)
      assert.equal(sb.sepInsideSession, false)
      assert.equal(sb.sepInsideQuota, false)
      assert.equal(sb.corraldIsWarn, false, `${cfg.width}/${cfg.lang}/${cfg.theme}: degraded status bar item must use plain color (not warn)`)
      if (cfg.lang === 'zh-CN') {
        assert.equal(sb.corraldText, '状态更新稍慢')
        const expectedTip = '对话增量、状态监听暂时改由 SSH 获取，功能照常，更新稍慢。点击查看辅助进程 0.4.2'
        assert.equal(sb.corraldTitle, expectedTip)
        assert.equal(sb.corraldAria, expectedTip)
      } else {
        assert.equal(sb.corraldText, 'Updates slightly slower')
        const expectedTip = 'Conversation stream, Status watch: using standard SSH for now. Everything works, updates are slightly slower. Open helper daemon 0.4.2'
        assert.equal(sb.corraldTitle, expectedTip)
        assert.equal(sb.corraldAria, expectedTip)
      }
      if (cfg.width === 1440) {
        assert.equal(sb.quotaUntilVisible, true)
        assert.equal(sb.quotaAgentNameVisible, true)
        if (cfg.lang === 'en') {
          assert.ok(sb.quotaText.includes('Claude') && sb.quotaText.includes('38% used this week') && sb.quotaText.includes('resets in 5d 2h'), `unexpected en quota: ${sb.quotaText}`)
        }
      } else if (cfg.width === 820) {
        assert.equal(sb.quotaUntilVisible, false, '820px must omit reset time')
        assert.equal(sb.quotaAgentNameVisible, false, '820px must omit agent name')
        assert.ok(sb.quotaAria.includes('Claude') && (cfg.lang === 'zh-CN' ? sb.quotaAria.includes('后重置') : sb.quotaAria.includes('resets in')), 'aria-label must keep full text at 820px')
      }
    }
    const langTag = cfg.lang === 'zh-CN' ? 'zh' : 'en'
    await snap(`agents-${cfg.width}-${langTag}-${cfg.theme}.png`)
  }

  // =========================================================================
  // 3. Click degraded CorraldStatusBarItem -> lands on /hosts/1/edit?tab=tools#corrald
  //    with tools tab active, #corrald scrolled into viewport and focused!
  // =========================================================================
  for (const [lang, theme, shotName] of [
    ['zh-CN', 'light', 'hostedit-corrald-1440-zh-light.png'],
    ['en', 'dark', 'hostedit-corrald-1440-en-dark.png'],
  ]) {
    await openPage('/agents?s=sess-runbar&pane=w1%3Ap1', {
      width: 1440,
      height: 900,
      lang,
      theme,
      corraldMode: 'degraded',
      convoMode: 'mixed',
    })
    await waitFor('Boolean(document.querySelector(".wb-status-corrald"))', 'corrald status bar button')
    await evalJson('document.querySelector(".wb-status-corrald").click()')
    await waitFor(
      'location.pathname === "/hosts/1/edit" && document.getElementById("corrald") && document.activeElement?.id === "corrald"',
      `host edit #corrald focus (${lang}/${theme})`,
    )
    const landed = await evalJson(`(() => {
      const el = document.getElementById('corrald');
      const r = el.getBoundingClientRect();
      const activeTab = document.querySelector('[role="tab"][aria-selected="true"], .seg button[aria-pressed="true"]');
      return {
        pathname: location.pathname,
        hash: location.hash,
        activeTabText: activeTab ? activeTab.innerText.trim() : '',
        activeId: document.activeElement?.id || null,
        inViewport: r.top >= 0 && r.bottom <= window.innerHeight && r.height > 40,
        text: el.innerText,
      };
    })()`)
    assert.equal(landed.pathname, '/hosts/1/edit')
    assert.equal(landed.hash, '#corrald')
    assert.ok(
      lang === 'zh-CN' ? landed.activeTabText.includes('能力与工具') : landed.activeTabText.includes('Capabilities'),
      `expected tools tab to be active, got: ${landed.activeTabText}`,
    )
    assert.equal(landed.activeId, 'corrald', '#corrald card must receive focus')
    assert.equal(landed.inViewport, true, '#corrald card must be scrolled into viewport')
    assert.ok(landed.text.includes('0.4.2'), 'HostEdit tools page must retain full version info')
    await snap(shotName)
  }

  // =========================================================================
  // 4. Terminal.tsx status bar dividers (default dark + custom --wb-* Dracula theme)
  // =========================================================================
  await openPage('/t/sess-runbar', {
    width: 1440,
    height: 900,
    lang: 'zh-CN',
    theme: 'dark',
    corraldMode: 'degraded',
  })
  await waitFor('Boolean(document.querySelector(".wb-status-left .wb-status-corrald"))', 'terminal statusbar degraded')
  const termDegraded = await evalJson(measureStatusBarExpr)
  assert.ok(termDegraded.visibleCount >= 2)
  assert.equal(termDegraded.dividerCount, termDegraded.visibleCount - 1, 'Terminal.tsx dividers must equal visibleItems - 1')
  assert.equal(termDegraded.firstHasSep, false)
  assert.equal(termDegraded.sepInsideSession, false)
  await snap('terminal-statusbar-1440-dark.png')

  // Custom --wb-* scheme (Dracula): divider remains visible and distinct from chrome bg.
  await openPage('/t/sess-runbar', {
    width: 1440,
    height: 900,
    lang: 'en',
    theme: 'dark',
    termTheme: 'dracula',
    corraldMode: 'updating',
  })
  await waitFor('Boolean(document.querySelector(".wb-status-left .wb-status-corrald"))', 'terminal statusbar dracula')
  const termDracula = await evalJson(measureStatusBarExpr)
  assert.equal(termDracula.dividerCount, termDracula.visibleCount - 1)
  assert.equal(termDracula.corraldText, 'Helper daemon updating')
  assert.notEqual(termDracula.dividerBg, termDracula.barBg, 'custom --wb-* theme divider must contrast with status bar background')
  await snap('terminal-statusbar-dracula-1440.png')

  console.log('test-runbar-statusbar-e2e: PASS')
} finally {
  try {
    ws?.close()
  } catch {}
  endBrowser()
  server.close()
  removeTempDir(chromeUserDataDir)
}
