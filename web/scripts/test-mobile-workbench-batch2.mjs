import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const shotsDir = process.argv.slice(2).find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
if (shotsDir) mkdirSync(shotsDir, { recursive: true })
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit & source invariants for Batch 2
// ============================================================================
{
  console.log('[mwb-b2] stage 1: unit & source invariants')
  const agentsSrc = readSrc('../src/pages/AgentsChat.tsx')
  const quotaSrc = readSrc('../src/terminal/MobileQuotaSheet.tsx')
  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  const treeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  const policySrc = readSrc('../src/terminal/mobileRoundTripPolicy.ts')
  const i18nSrc = readSrc('../src/i18n.ts')
  const appCss = readSrc('../src/styles/app.css')
  const termCss = readSrc('../src/styles/terminal.css')

  // Unit-test summarizeMobileQuota extracted from MobileQuotaSheet.tsx
  const subsHelperUrl = toDataUrl(transpile(readSrc('../src/terminal/subscriptions.ts')))
  const fnMatch = quotaSrc.match(/export function summarizeMobileQuota\([\s\S]*?\n\}/)
  assert.ok(fnMatch, 'MobileQuotaSheet.tsx must export summarizeMobileQuota')
  const stub = `import { isSubscriptionStale, providerDisplayName, subscriptionWindowState } from ${JSON.stringify(subsHelperUrl)}\n${fnMatch[0]}`
  const { summarizeMobileQuota } = await import(toDataUrl(transpile(stub)))

  const now = 1_800_000_000
  assert.deepEqual(summarizeMobileQuota([], now), {
    hasData: false,
    maxPct: 0,
    tone: '',
    worstProviderLabel: '',
    providerCount: 0,
  })

  const normalSummary = summarizeMobileQuota(
    [
      {
        provider: 'claude',
        account_key: 'a',
        updated_at: now - 60,
        quota: { known: true, five_hour: { used: 42, resets_at: now + 3600 } },
      },
      {
        provider: 'codex',
        account_key: 'b',
        hidden: true,
        updated_at: now - 60,
        quota: { known: true, five_hour: { used: 99, resets_at: now + 3600 } },
      },
    ],
    now,
  )
  assert.equal(normalSummary.hasData, true)
  assert.equal(normalSummary.maxPct, 42)
  assert.equal(normalSummary.tone, '')
  assert.equal(normalSummary.providerCount, 1)

  const warnSummary = summarizeMobileQuota(
    [
      {
        provider: 'claude',
        account_key: 'a',
        updated_at: now - 60,
        quota: { known: true, five_hour: { used: 85, resets_at: now + 3600 } },
      },
      {
        provider: 'agy',
        account_key: 'c',
        updated_at: now - 60,
        quota: {
          known: true,
          groups: [{ name: 'Pro', five_hour: { used: 62, resets_at: now + 3600 } }],
        },
      },
    ],
    now,
  )
  assert.equal(warnSummary.maxPct, 85)
  assert.equal(warnSummary.tone, 'warn')
  assert.equal(warnSummary.worstProviderLabel, 'Claude Code')
  assert.equal(warnSummary.providerCount, 2)

  const dangerSummary = summarizeMobileQuota(
    [
      {
        provider: 'codex',
        account_key: 'b',
        updated_at: now - 60,
        quota: { known: true, weekly: { used: 97, resets_at: now + 7200 } },
      },
    ],
    now,
  )
  assert.equal(dangerSummary.maxPct, 97)
  assert.equal(dangerSummary.tone, 'danger')

  // Expired window ignored
  const expiredSummary = summarizeMobileQuota(
    [
      {
        provider: 'claude',
        account_key: 'a',
        updated_at: now - 60,
        quota: { known: true, five_hour: { used: 98, resets_at: now - 10 } },
      },
    ],
    now,
  )
  assert.equal(expiredSummary.hasData, false)

  // i18n key parity for all Mobile Workbench Batch 2 keys
  const requiredKeys = [
    'mobileWb.quotaBtnAria',
    'mobileWb.quotaBtnAriaPct',
    'mobileWb.quotaBtnTitle',
    'mobileWb.quotaBtnTitlePct',
    'mobileWb.openFullSubscriptions',
    'settings.mobile.reloadApp',
    'settings.mobile.versionTapHint',
    'settings.about.reloadAppHint',
    'app.reloadConfirmTitle',
    'app.reloadConfirmBody',
    'app.reloadAnyway',
  ]
  for (const key of requiredKeys) {
    const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
    assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
  }

  // Neutral copy cleanup for settings.defaultHomeHint (no desktop-only "左侧栏" / "navigation rail")
  assert.doesNotMatch(i18nSrc, /'settings\.defaultHomeHint':[^\n]*左侧栏/, 'zh settings.defaultHomeHint must not mention 左侧栏')
  assert.doesNotMatch(i18nSrc, /'settings\.defaultHomeHint':[^\n]*navigation rail/, 'en settings.defaultHomeHint must not mention navigation rail')

  // Source invariants
  assert.match(policySrc, /export function shouldShowMobileNewAgentFab\(/, 'mobileRoundTripPolicy.ts must keep shouldShowMobileNewAgentFab exported')
  assert.match(agentsSrc, /className="term-bar agents-phone-list-bar"/, 'AgentsChat.tsx must keep literal agents-phone-list-bar className')
  assert.match(agentsSrc, /mwb-home-new-btn/, 'AgentsChat.tsx must render unified + new conversation button')
  assert.match(agentsSrc, /!hasMobileHomeTabs && shouldShowMobileNewAgentFab/, 'AgentsChat.tsx must suppress floating FAB when unified home header is active')
  assert.match(agentsSrc, /searchRowTrailing=\{stack \? phonePaletteBtn : undefined\}/, 'AgentsChat.tsx must pass phonePaletteBtn to HostProjectTree searchRowTrailing on phones')
  assert.match(treeSrc, /searchRowTrailing\?: ReactNode/, 'HostProjectTree must accept searchRowTrailing')
  assert.match(settingsSrc, /settings-mobile-pwa-foot/, 'Settings.tsx must render mobile PWA version/reload footer')
  assert.match(settingsSrc, /function manualReloadGuardReason\(/, 'Settings.tsx must centralize manual reload guard checks')
  assert.match(settingsSrc, /hasTrackedDrafts\(\)/, 'Settings.tsx must guard manual reload with hasTrackedDrafts()')
  assert.match(settingsSrc, /activeReloadBlocker\(\)/, 'Settings.tsx must guard manual reload with activeReloadBlocker()')
  assert.match(settingsSrc, /hasActiveUploads\(\)/, 'Settings.tsx must guard manual reload with hasActiveUploads()')
  assert.match(settingsSrc, /hasActiveDownloads\(\)/, 'Settings.tsx must guard manual reload with hasActiveDownloads()')
  assert.match(settingsSrc, /triggerAboutReload[\s\S]*?manualReloadGuardReason\(/, 'About reload handler must use manualReloadGuardReason')
  assert.match(settingsSrc, /handleMobileReload[\s\S]*?manualReloadGuardReason\(hasDirty\)/, 'Mobile footer reload handler must use manualReloadGuardReason(hasDirty)')
  assert.match(settingsSrc, /settings-about-reload-btn/, 'Settings.tsx must expose manual reload button in About subpage')
  assert.match(termCss, /\/\* === Mobile Workbench Batch 2 \(< 760px\) === \*\//, 'terminal.css must include Batch 2 section')
  assert.match(appCss, /\/\* === Mobile Workbench Batch 2 \(< 760px\) === \*\//, 'app.css must include Batch 2 section')

  console.log('[mwb-b2] stage 1 passed')
}

// ============================================================================
// 2. Headless Chromium end-to-end geometry & visual verification
// ============================================================================
function findChromium() {
  const envBin = process.env.CHROME_BIN || process.env.CHROMIUM_BIN
  if (envBin && existsSync(envBin)) return envBin
  const candidates = ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome', '/usr/bin/google-chrome-stable']
  for (const c of candidates) if (existsSync(c)) return c
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    for (const d of readdirSync(pwCache).sort().reverse()) {
      for (const rel of ['chrome-linux/chrome', 'chrome-linux64/chrome', 'chrome-headless-shell-linux64/chrome-headless-shell']) {
        const p = join(pwCache, d, rel)
        if (existsSync(p)) return p
      }
    }
  }
  return null
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.json': 'application/json; charset=utf-8',
}

async function runBrowserChecks() {
  const bin = findChromium()
  if (!bin) {
    console.warn('[mwb-b2] Chromium not found; skipping browser verification')
    return
  }
  const nowSec = Math.floor(Date.now() / 1000)
  const nowMs = Date.now()

  let mockTheme = 'light'
  let mockScheme = 'corral-light'

  const mockSubscriptions = {
    items: [
      {
        provider: 'claude',
        account_key: 'claude-pro-1',
        account_label: 'alice@example.com',
        plan: 'Max',
        host_id: 1,
        host_name: 'dev-box',
        hosts: [{ host_id: 1, host_name: 'dev-box' }],
        can_refresh: true,
        updated_at: nowSec - 90,
        quota: {
          known: true,
          updated_at: nowSec - 90,
          plan: 'Max',
          five_hour: { used: 85, resets_at: nowSec + 5400 },
          weekly: { used: 62, resets_at: nowSec + 259200 },
        },
      },
      {
        provider: 'agy',
        account_key: 'agy-1',
        account_label: 'dev-agy@example.com',
        plan: 'Pro',
        host_id: 1,
        host_name: 'dev-box',
        hosts: [{ host_id: 1, host_name: 'dev-box' }],
        active_on_host: true,
        can_refresh: true,
        updated_at: nowSec - 120,
        quota: {
          known: true,
          updated_at: nowSec - 120,
          plan: 'Pro',
          five_hour: { used: 48, resets_at: nowSec + 7200 },
          weekly: { used: 31, resets_at: nowSec + 432000 },
        },
      },
      {
        provider: 'codex',
        account_key: 'codex-1',
        account_label: 'codex-team',
        plan: 'Plus',
        host_id: 2,
        host_name: 'gpu-node-02',
        hosts: [{ host_id: 2, host_name: 'gpu-node-02' }],
        can_refresh: true,
        updated_at: nowSec - 180,
        quota: {
          known: true,
          updated_at: nowSec - 180,
          plan: 'Plus',
          five_hour: { used: 18, resets_at: nowSec + 9000 },
          weekly: { used: 29, resets_at: nowSec + 360000 },
        },
      },
    ],
  }

  const handleMockApi = (req, res, url) => {
    const sendJson = (obj, status = 200) => {
      res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify(obj))
    }
    const p = url.pathname
    if (p === '/api/_test/theme' && req.method === 'POST') {
      let body = ''
      req.on('data', (c) => { body += c })
      req.on('end', () => {
        try {
          const parsed = JSON.parse(body || '{}')
          if (parsed.theme) mockTheme = parsed.theme
          if (parsed.scheme) mockScheme = parsed.scheme
        } catch {}
        sendJson({ ok: true, theme: mockTheme, scheme: mockScheme })
      })
      return
    }
    if (p === '/api/bootstrap') {
      return sendJson({
        version: 'v0.2.0',
        commit: 'deadbeef1234',
        setup_needed: false,
        user: { id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true },
        default_language: 'zh-CN',
        upload_max_bytes: 100 << 20,
      })
    }
    if (p === '/api/me') {
      return sendJson({ id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true })
    }
    if (p === '/api/me/settings') {
      return sendJson({ seq: 1, prefs: { lang: 'zh-CN', theme: mockTheme, termTheme: mockScheme, onboardingDismissed: true } })
    }
    if (p === '/api/hosts') {
      return sendJson([
        { id: 1, name: 'dev-box', address: '10.0.0.1', port: 22, username: 'dev', auth: 'key', host_key_trusted: true },
        { id: 2, name: 'gpu-node-02', address: '10.0.0.2', port: 22, username: 'dev', auth: 'key', host_key_trusted: true },
      ])
    }
    if (p === '/api/sessions') {
      return sendJson([
        {
          id: 'sess-1',
          host_id: 1,
          host_name: 'dev-box',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'default',
          created_at: nowSec - 900,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'corral',
          meta: {
            t: 'herdr',
            session: 'default',
            version: '0.1.0',
            workspaces: [
              {
                id: 'ws-1',
                label: 'corral',
                number: 1,
                status: 'active',
                focused: true,
                agents: [
                  {
                    pane_id: 'pane-1',
                    agent: 'claude',
                    status: 'working',
                    name: 'Mobile Workbench Batch 2',
                    title: 'Mobile Workbench Batch 2',
                    cwd: '/srv/corral',
                    since: nowMs - 65000,
                  },
                  {
                    pane_id: 'pane-sub-1',
                    parent_pane: 'pane-1',
                    lineage_source: 'corral_spawn',
                    agent: 'claude',
                    status: 'blocked',
                    wait_kind: 'approve',
                    name: 'Verify Touch Targets',
                    title: 'Verify Touch Targets',
                    cwd: '/srv/corral',
                    since: nowMs - 25000,
                  },
                  {
                    pane_id: 'pane-2',
                    agent: 'codex',
                    status: 'done',
                    title: 'Header Layout Pass',
                    cwd: '/srv/corral',
                    since: nowMs - 140000,
                  },
                ],
              },
            ],
          },
        },
        {
          id: 'sess-2',
          host_id: 2,
          host_name: 'gpu-node-02',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'gpu',
          created_at: nowSec - 1200,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: 'inference',
          meta: {
            t: 'herdr',
            session: 'gpu',
            version: '0.1.0',
            workspaces: [
              {
                id: 'ws-2',
                label: 'inference',
                number: 1,
                status: 'active',
                agents: [
                  {
                    pane_id: 'pane-g1',
                    agent: 'agy',
                    status: 'blocked',
                    wait_kind: 'question',
                    title: 'CUDA Kernel Profiling',
                    cwd: '/srv/inference',
                    since: nowMs - 40000,
                  },
                  {
                    pane_id: 'pane-g2',
                    agent: 'claude',
                    status: 'blocked',
                    wait_kind: 'approve',
                    title: 'Eval Benchmark Runner',
                    cwd: '/srv/inference',
                    since: nowMs - 90000,
                  },
                ],
              },
            ],
          },
        },
      ])
    }
    if (p === '/api/subscriptions') {
      return sendJson(mockSubscriptions)
    }
    if (p === '/api/changelog') {
      return sendJson({
        current_version: 'v0.2.0',
        current_commit: 'deadbeef1234',
        entries: [
          {
            id: 'v0.2.0',
            title_zh: 'v0.2.0 移动端工作台体验升级',
            title_en: 'v0.2.0 Mobile Workbench Redesign',
            latest: true,
            zh: ['合并手机端智能体顶栏，新增一键额度查看与新建对话按钮。'],
            en: ['Unified mobile Agents home header with 1-tap quota sheet and new conversation action.'],
          },
        ],
      })
    }
    if (p === '/api/sessions/sess-1') {
      return sendJson({ id: 'sess-1', host_id: 1, host_name: 'dev-box', state: 'running', persistence: 'herdr', mux_session: 'default', created_at: nowSec - 900, viewers: 1, cols: 120, rows: 40, title: 'corral' })
    }
    if (p === '/api/sessions/sess-1/conversation') {
      return sendJson({
        available: true,
        bind: { agent: 'claude', pane: 'pane-1', pid: 4321, start: 100, session: '11111111-1111-1111-1111-111111111111' },
        meta: { model: 'claude-sonnet-4-5', effort: 'high', mode: 'default', branch: 'feat/mobile-wb-batch2', context: 12000, window: 200000 },
        agent_status: 'idle',
        entries: [{ seq: 1, id: 'u-1', role: 'user', ts: new Date(nowMs - 60000).toISOString(), parts: [{ kind: 'text', text: 'Check mobile batch 2.' }] }],
        gen: 1,
        rev: 1,
        older: false,
      })
    }
    if (p === '/api/inbox/deliveries') {
      return sendJson({ items: [], seq: 1 })
    }
    if (p === '/api/inbox/state') {
      return sendJson({ items: [], seq: 1 })
    }
    if (p === '/api/corrald/notices') return sendJson({ notices: [], scope_changes: [] })
    if (p === '/api/corrald/hints') return sendJson({ hints: [] })
    if (p === '/api/forwards') return sendJson([])
    if (p === '/api/push/info') return sendJson({ enabled: false })
    if (p === '/api/me/translate') return sendJson({ enabled: false })
    return sendJson({})
  }

  const cacheBase = join(webDir, 'node_modules', '.cache', 'mwb-b2-test')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  const distDir = await appDist()
  const indexHtml = readFileSync(join(distDir, 'index.html'))

  const srv = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    if (url.pathname.startsWith('/api/')) return handleMockApi(req, res, url)
    const rel = url.pathname === '/' ? 'index.html' : decodeURIComponent(url.pathname).replace(/^\/+/, '')
    const abs = resolve(distDir, rel)
    if (abs.startsWith(distDir + '/') && existsSync(abs) && statSync(abs).isFile()) {
      res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs)] || 'application/octet-stream' })
      res.end(readFileSync(abs))
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(indexHtml)
  })
  srv.on('upgrade', (_r, s) => s.destroy())
  await new Promise((r) => srv.listen(0, '127.0.0.1', r))
  const baseUrl = `http://127.0.0.1:${srv.address().port}`

  const proc = spawn(
    bin,
    ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${userDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
  )
  let stderr = ''
  let ws = null
  try {
    const wsUrl = await new Promise((res, rej) => {
      const timer = setTimeout(() => rej(new Error('Chromium CDP timeout: ' + stderr)), 60000)
      proc.stderr.on('data', (c) => {
        stderr += c.toString()
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          res(m[1])
        }
      })
    })
    ws = new WebSocket((await waitPageTarget(new URL(wsUrl).port)).webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error('WebSocket open timeout')), 15000)
      ws.addEventListener('open', () => { clearTimeout(t); res() }, { once: true })
      ws.addEventListener('error', (e) => { clearTimeout(t); rej(e) }, { once: true })
    })
    let nid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
      if (m.id && pend.has(m.id)) {
        const { res, rej, timer } = pend.get(m.id)
        clearTimeout(timer)
        pend.delete(m.id)
        if (m.error) rej(new Error(m.error.message))
        else res(m.result)
      }
    })
    const cdp = (method, params = {}, timeoutMs = 20000) =>
      new Promise((res, rej) => {
        const id = nid++
        const timer = setTimeout(() => {
          pend.delete(id)
          rej(new Error(`CDP timeout: ${method}`))
        }, timeoutMs)
        pend.set(id, { res, rej, timer })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 25000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 35))
      }
      throw new Error(`Timed out waiting for: ${label}`)
    }
    const setViewport = async (width, height, mobile = true) => {
      await cdp('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile })
      await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: mobile
          ? [
              { name: 'pointer', value: 'coarse' },
              { name: 'any-pointer', value: 'coarse' },
              { name: 'hover', value: 'none' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
            ],
      })
      await waitViewportReady(evalJson, width, height, { mobile })
    }
    const setTheme = async (theme) => {
      const scheme = theme === 'dark' ? 'catppuccin-mocha' : 'corral-light'
      await fetch(`${baseUrl}/api/_test/theme`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ theme, scheme }),
      })
      await evalJson(`localStorage.setItem('corral.theme', ${JSON.stringify(theme)})`)
    }
    const snap = async (name) => {
      if (!shotsDir) return
      const res = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotsDir, `${name}.png`), Buffer.from(res.data, 'base64'))
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })

    // ------------------------------------------------------------------------
    // Scenario 1: 390x844 Mobile Agents Home (Inbox + 1-tap Quota Sheet + Projects)
    // ------------------------------------------------------------------------
    console.log('[mwb-b2] stage 2: 390x844 Mobile Agents Home (Inbox + Quota Sheet + Projects)')
    await setViewport(390, 844, true)
    await cdp('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(
      `Boolean(document.querySelector('.agents-phone-list-bar[data-mwb-home="1"]') && document.querySelector('.mwb-home-quota-btn.has-pct'))`,
      'unified mobile Agents home bar with quota pill',
    )
    await evalJson(`document.querySelectorAll('.agents-phone-list-bar .wb-view-switch-btn')[0]?.click()`)
    await waitFor(
      `document.querySelectorAll('.agents-phone-list-bar .wb-view-switch-btn')[0]?.getAttribute('aria-selected') === 'true'`,
      'Inbox tab active',
    )
    await new Promise((r) => setTimeout(r, 250))

    const homeInbox = await evalJson(`(() => {
      const rect = (sel) => {
        const el = document.querySelector(sel);
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top), bottom: Math.round(r.bottom), text: (el.textContent || '').trim() };
      };
      const qBtn = document.querySelector('.mwb-home-quota-btn');
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        headerBar: rect('.agents-phone-list-bar[data-mwb-home="1"]'),
        hasOldSecondRow: Boolean(document.querySelector('.wb-side-top')),
        hasFloatingFab: Boolean(document.querySelector('.agents-phone-fab')),
        quotaBtn: rect('.mwb-home-quota-btn'),
        quotaTone: qBtn?.getAttribute('data-quota-tone') || '',
        viewSwitch: rect('.agents-phone-list-bar .wb-view-switch'),
        newBtn: rect('.mwb-home-new-btn'),
        listPaddingTop: getComputedStyle(document.querySelector('.agents-list.agents-phone')).paddingTop,
      };
    })()`)

    assert.ok(homeInbox.overflowX <= 1, `390px Inbox home overflowX=${homeInbox.overflowX}`)
    assert.ok(homeInbox.headerBar && homeInbox.headerBar.h <= 52, `single-row mobile header must be <= 52px, got ${JSON.stringify(homeInbox.headerBar)}`)
    assert.equal(homeInbox.hasOldSecondRow, false, 'duplicate .wb-side-top must be suppressed when unified header is active')
    assert.equal(homeInbox.hasFloatingFab, false, 'floating .agents-phone-fab must not render on unified home')
    assert.ok(homeInbox.quotaBtn && homeInbox.quotaBtn.w >= 44 && homeInbox.quotaBtn.h >= 44, `quota pill button must be >= 44x44, got ${JSON.stringify(homeInbox.quotaBtn)}`)
    assert.equal(homeInbox.quotaTone, 'warn', `85% Claude usage must trigger warn tone, got ${homeInbox.quotaTone}`)
    assert.ok(homeInbox.quotaBtn.text.includes('85%'), `quota pill must display 85%, got ${homeInbox.quotaBtn.text}`)
    assert.ok(homeInbox.newBtn && homeInbox.newBtn.w >= 44 && homeInbox.newBtn.h >= 44, `unified + button must be >= 44x44, got ${JSON.stringify(homeInbox.newBtn)}`)
    assert.ok(homeInbox.viewSwitch && homeInbox.quotaBtn.right <= homeInbox.viewSwitch.left + 1 && homeInbox.viewSwitch.right <= homeInbox.newBtn.left + 1, `header slots must not overlap: ${JSON.stringify(homeInbox)}`)
    assert.equal(homeInbox.listPaddingTop, '0px', `flush phone list must have 0px top padding, got ${homeInbox.listPaddingTop}`)
    console.log(`[mwb-b2] 390px unified header: h=${homeInbox.headerBar.h}px, quota=${homeInbox.quotaBtn.w}x${homeInbox.quotaBtn.h} (${homeInbox.quotaBtn.text}), newBtn=${homeInbox.newBtn.w}x${homeInbox.newBtn.h}`)
    await snap('01_home_inbox_390x844_light')

    // 1-tap Quota Sheet
    await evalJson(`document.querySelector('.mwb-home-quota-btn')?.click()`)
    await waitFor(`Boolean(document.querySelector('.mwb-quota-sheet .subs-card'))`, 'mobile quota sheet cards loaded')
    await new Promise((r) => setTimeout(r, 250))
    const sheetMetrics = await evalJson(`(() => {
      const sheet = document.querySelector('.mwb-quota-sheet');
      const cards = document.querySelectorAll('.mwb-quota-sheet .subs-card').length;
      const footBtn = document.querySelector('.mwb-quota-settings-btn')?.getBoundingClientRect();
      return {
        open: Boolean(sheet),
        cards,
        footBtnH: footBtn ? Math.round(footBtn.height) : 0,
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
      };
    })()`)
    assert.equal(sheetMetrics.open, true, 'tapping quota pill must open MobileQuotaSheet')
    assert.equal(sheetMetrics.cards, 3, `MobileQuotaSheet must render all 3 subscription cards, got ${sheetMetrics.cards}`)
    assert.ok(sheetMetrics.footBtnH >= 44, `footer settings link must be >= 44px tall, got ${sheetMetrics.footBtnH}`)
    assert.ok(sheetMetrics.overflowX <= 1, `MobileQuotaSheet must have 0 horizontal overflow, got ${sheetMetrics.overflowX}`)
    await snap('02_quota_sheet_390x844_light')
    await evalJson(`document.querySelector('.mwb-quota-sheet .dlg-close')?.click()`)
    await waitFor(`!document.querySelector('.mwb-quota-sheet')`, 'quota sheet closed')

    // Switch to Projects tab and verify HostProjectTree touch targets & relocated palette button
    await evalJson(`document.querySelectorAll('.agents-phone-list-bar .wb-view-switch-btn')[1]?.click()`)
    await waitFor(`Boolean(document.querySelector('[data-testid="host-project-tree"] .wb-tree-expand'))`, 'HostProjectTree rendered with parent expand button')
    await new Promise((r) => setTimeout(r, 250))

    const treeMetrics = await evalJson(`(() => {
      const rOf = (el) => {
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top), bottom: Math.round(r.bottom) };
      };
      const controls = document.querySelector('.wb-tree-controls');
      const search = document.querySelector('input.wb-tree-search');
      const filterBtn = document.querySelector('.wb-tree-filter-trigger');
      const paletteBtn = document.querySelector('.wb-tree-search-row .agents-phone-palette-btn');
      const expandBtns = [...document.querySelectorAll('.wb-tree-expand')].map(rOf);
      const dirNewBtns = [...document.querySelectorAll('.wb-tree-dir-new')].map(rOf);
      const menuBtns = [...document.querySelectorAll('.wb-tree-menu-btn')].map(rOf);
      const rows = [...document.querySelectorAll('.wb-tree-row')].map(rOf);
      const ctrlR = controls ? rOf(controls) : null;
      const palR = paletteBtn ? rOf(paletteBtn) : null;
      const srchR = search ? rOf(search) : null;
      const filtR = filterBtn ? rOf(filterBtn) : null;
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        hasFloatingFab: Boolean(document.querySelector('.agents-phone-fab')),
        hasUnifiedNew: Boolean(document.querySelector('.mwb-home-new-btn')),
        controls: ctrlR,
        search: srchR,
        filterBtn: filtR,
        paletteBtn: palR,
        expandBtns,
        dirNewBtns,
        menuBtns,
        minRowH: rows.length ? Math.min(...rows.map((x) => x.h)) : 0,
        searchClipped: Boolean(ctrlR && srchR && (srchR.top < ctrlR.top - 1 || srchR.bottom > ctrlR.bottom + 1)),
      };
    })()`)

    assert.ok(treeMetrics.overflowX <= 1, `390px Projects tree overflowX=${treeMetrics.overflowX}`)
    assert.equal(treeMetrics.hasFloatingFab, false, 'Projects tab must NOT render overlapping .agents-phone-fab')
    assert.equal(treeMetrics.hasUnifiedNew, true, 'Projects tab must keep unified + button in header')
    assert.equal(treeMetrics.searchClipped, false, `search input must not clip vertically inside .wb-tree-controls: ${JSON.stringify(treeMetrics)}`)
    assert.ok(treeMetrics.search && treeMetrics.search.h >= 44, `search input must be >= 44px tall, got ${JSON.stringify(treeMetrics.search)}`)
    assert.ok(treeMetrics.filterBtn && treeMetrics.filterBtn.w >= 44 && treeMetrics.filterBtn.h >= 44, `filter trigger must be >= 44x44, got ${JSON.stringify(treeMetrics.filterBtn)}`)
    assert.ok(treeMetrics.paletteBtn && treeMetrics.paletteBtn.w >= 44 && treeMetrics.paletteBtn.h >= 44, `relocated palette button must be >= 44x44, got ${JSON.stringify(treeMetrics.paletteBtn)}`)
    assert.ok(treeMetrics.expandBtns.length >= 1 && treeMetrics.expandBtns.every((b) => b.w >= 44 && b.h >= 44), `all .wb-tree-expand buttons must be >= 44x44, got ${JSON.stringify(treeMetrics.expandBtns)}`)
    assert.ok(treeMetrics.dirNewBtns.length >= 1 && treeMetrics.dirNewBtns.every((b) => b.w >= 44 && b.h >= 44), `all .wb-tree-dir-new buttons must be >= 44x44, got ${JSON.stringify(treeMetrics.dirNewBtns)}`)
    assert.ok(treeMetrics.menuBtns.length >= 1 && treeMetrics.menuBtns.every((b) => b.w >= 44 && b.h >= 44), `all .wb-tree-menu-btn buttons must be >= 44x44, got ${JSON.stringify(treeMetrics.menuBtns)}`)
    assert.ok(treeMetrics.minRowH >= 44, `all tree rows must be >= 44px tall, got ${treeMetrics.minRowH}`)
    console.log(`[mwb-b2] 390px HostProjectTree: palette=${treeMetrics.paletteBtn.w}x${treeMetrics.paletteBtn.h}, expand=${treeMetrics.expandBtns[0].w}x${treeMetrics.expandBtns[0].h}, dirNew=${treeMetrics.dirNewBtns[0].w}x${treeMetrics.dirNewBtns[0].h}, menu=${treeMetrics.menuBtns[0].w}x${treeMetrics.menuBtns[0].h}`)
    await snap('03_home_projects_390x844_light')

    // Verify relocated palette button opens Command Palette
    await evalJson(`document.querySelector('.wb-tree-search-row .agents-phone-palette-btn')?.click()`)
    await waitFor(`Boolean(document.querySelector('.palette'))`, 'Command Palette opened from relocated button')
    await evalJson(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
    await waitFor(`!document.querySelector('.palette')`, 'Command Palette closed')

    // ------------------------------------------------------------------------
    // Scenario 2: 390x844 Mobile Settings Home Footer & Subscriptions 44x44 sweep
    // ------------------------------------------------------------------------
    console.log('[mwb-b2] stage 3: 390x844 Mobile Settings Home PWA Footer & Subscriptions')
    await cdp('Page.navigate', { url: `${baseUrl}/settings` })
    await waitFor(`Boolean(document.querySelector('.settings-mobile-pwa-foot'))`, 'mobile settings PWA footer rendered')
    await evalJson(`window.scrollTo(0, Math.max(document.body.scrollHeight, document.documentElement.scrollHeight))`)
    await new Promise((r) => setTimeout(r, 200))

    const settingsFoot = await evalJson(`(() => {
      const foot = document.querySelector('.settings-mobile-pwa-foot');
      const footR = foot?.getBoundingClientRect();
      const ver = document.querySelector('.settings-mobile-pwa-name')?.textContent?.trim() || '';
      const clBtn = document.querySelector('[data-settings-action="open-changelog"]')?.getBoundingClientRect();
      const relBtn = document.querySelector('[data-settings-action="reload-app"]')?.getBoundingClientRect();
      const tabbar = document.querySelector('.tabbar')?.getBoundingClientRect();
      return {
        exists: Boolean(foot),
        ver,
        clH: clBtn ? Math.round(clBtn.height) : 0,
        clBottom: clBtn ? Math.round(clBtn.bottom) : 0,
        relH: relBtn ? Math.round(relBtn.height) : 0,
        relBottom: relBtn ? Math.round(relBtn.bottom) : 0,
        footBottom: footR ? Math.round(footR.bottom) : 0,
        tabbarTop: tabbar ? Math.round(tabbar.top) : 844,
        overlap: Boolean(clBtn && relBtn && clBtn.right > relBtn.left + 1),
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
      };
    })()`)

    assert.equal(settingsFoot.exists, true, 'Mobile Settings Home must render .settings-mobile-pwa-foot')
    assert.ok(settingsFoot.ver.includes('Corral') && settingsFoot.ver.includes('v0.2.0'), `PWA footer must display Corral version, got ${settingsFoot.ver}`)
    assert.ok(settingsFoot.clH >= 44, `Changelog button must be >= 44px tall, got ${settingsFoot.clH}`)
    assert.ok(settingsFoot.relH >= 44, `Reload app button must be >= 44px tall, got ${settingsFoot.relH}`)
    assert.ok(settingsFoot.clBottom <= settingsFoot.tabbarTop - 8, `Changelog button must sit >= 8px above fixed .tabbar (bottom=${settingsFoot.clBottom}, tabbarTop=${settingsFoot.tabbarTop})`)
    assert.ok(settingsFoot.relBottom <= settingsFoot.tabbarTop - 8, `Reload app button must sit >= 8px above fixed .tabbar (bottom=${settingsFoot.relBottom}, tabbarTop=${settingsFoot.tabbarTop})`)
    assert.ok(settingsFoot.footBottom <= settingsFoot.tabbarTop - 8, `PWA footer card must sit >= 8px above fixed .tabbar (bottom=${settingsFoot.footBottom}, tabbarTop=${settingsFoot.tabbarTop})`)
    assert.equal(settingsFoot.overlap, false, 'Changelog and Reload app buttons must not overlap')
    assert.ok(settingsFoot.overflowX <= 1, `Settings Home overflowX=${settingsFoot.overflowX}`)
    console.log(`[mwb-b2] 390px Settings Home light footer: relBottom=${settingsFoot.relBottom}px, footBottom=${settingsFoot.footBottom}px, tabbarTop=${settingsFoot.tabbarTop}px (clearance=${settingsFoot.tabbarTop - settingsFoot.relBottom}px)`)
    await snap('04_settings_home_footer_390x844_light')

    // Tap Changelog button to verify ChangelogDialog opens
    await evalJson(`document.querySelector('[data-settings-action="open-changelog"]')?.click()`)
    await waitFor(`Boolean(document.querySelector('.changelog-dialog, [role="dialog"]'))`, 'ChangelogDialog opened from footer')
    await evalJson(`document.querySelector('[role="dialog"] .dlg-close')?.click()`)
    await waitFor(`!document.querySelector('[role="dialog"]')`, 'ChangelogDialog closed')

    // Verify About subpage has Reload app button
    await cdp('Page.navigate', { url: `${baseUrl}/settings/general/about` })
    await waitFor(`Boolean(document.querySelector('.settings-about-reload-btn'))`, 'About subpage Reload app button rendered')
    const aboutReloadRect = await evalJson(`(() => {
      const r = document.querySelector('.settings-about-reload-btn').getBoundingClientRect();
      return { w: Math.round(r.width), h: Math.round(r.height), text: document.querySelector('.settings-about-reload-btn').textContent.trim() };
    })()`)
    assert.ok(aboutReloadRect.h >= 44, `About subpage Reload app button must be >= 44px on mobile, got ${JSON.stringify(aboutReloadRect)}`)

    // End-to-end draft guard: type an unsent draft in a conversation, SPA-navigate to Settings Home,
    // click "刷新应用" and assert Confirm guard dialog appears instead of reloading.
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-1` })
    await waitFor(`Boolean(document.querySelector('.composer-input'))`, 'conversation composer ready for draft guard test')
    await evalJson(`(() => {
      const ta = document.querySelector('.composer-input');
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
      setter.call(ta, 'unsent mobile draft text');
      ta.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await new Promise((r) => setTimeout(r, 150))
    await evalJson(`document.querySelector('.agents-chat-back')?.click()`)
    await waitFor(`Boolean(document.querySelector('.tabbar a[href="/settings"], .agents-phone-tabbar a[href="/settings"]'))`, 'returned to agents list with tabbar')
    await evalJson(`document.querySelector('.tabbar a[href="/settings"], .agents-phone-tabbar a[href="/settings"]')?.click()`)
    await waitFor(`Boolean(document.querySelector('[data-settings-action="reload-app"]'))`, 'SPA-navigated to settings home')
    await evalJson(`document.querySelector('[data-settings-action="reload-app"]')?.click()`)
    await waitFor(`Boolean(document.querySelector('[role="alertdialog"], [role="dialog"]'))`, 'draft guard Confirm dialog opened on reload click')
    const draftConfirmText = await evalJson(`document.querySelector('[role="alertdialog"], [role="dialog"]')?.textContent?.trim() || ''`)
    assert.ok(draftConfirmText.includes('有未保存的草稿') && draftConfirmText.includes('仍要刷新'), `expected draft guard Confirm dialog, got ${draftConfirmText}`)
    await evalJson(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
    await waitFor(`!document.querySelector('[role="alertdialog"], [role="dialog"]')`, 'draft guard Confirm closed')

    // Verify Subscriptions subpage on 390x844
    await cdp('Page.navigate', { url: `${baseUrl}/settings/subscriptions` })
    await waitFor(`Boolean(document.querySelector('.subs-card') && document.querySelector('.settings-mobile-crumb .sm-crumb-btn'))`, 'Subscriptions subpage rendered')
    await new Promise((r) => setTimeout(r, 250))

    const subs390 = await evalJson(`(() => {
      const rOf = (el) => {
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), left: Math.round(r.left), right: Math.round(r.right) };
      };
      const crumb = rOf(document.querySelector('.settings-mobile-crumb .sm-crumb-btn'));
      const back = rOf(document.querySelector('.settings-back-btn'));
      const refreshBtns = [...document.querySelectorAll('.subs-refresh-btn')].map(rOf);
      const hideBtns = [...document.querySelectorAll('.subs-hide-btn')].map(rOf);
      const switchBtns = [...document.querySelectorAll('.subs-switch-btn')].map(rOf);
      const toolbarBtns = [...document.querySelectorAll('.subs-toolbar-btn')].map(rOf);
      let cardOverlap = false;
      for (const card of document.querySelectorAll('.subs-card')) {
        const btns = [...card.querySelectorAll('.subs-card-right button')].map(rOf).sort((a, b) => a.left - b.left);
        for (let i = 1; i < btns.length; i++) {
          if (btns[i - 1].right > btns[i].left + 1) cardOverlap = true;
        }
      }
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        crumb,
        back,
        refreshBtns,
        hideBtns,
        switchBtns,
        toolbarBtns,
        cardOverlap,
      };
    })()`)

    assert.ok(subs390.overflowX <= 1, `390px Subscriptions overflowX=${subs390.overflowX}`)
    assert.ok(subs390.back.w >= 44 && subs390.back.h >= 44, `Settings back button must be >= 44x44, got ${JSON.stringify(subs390.back)}`)
    assert.ok(subs390.crumb.w >= 44 && subs390.crumb.h >= 44, `Settings breadcrumb button must be >= 44x44, got ${JSON.stringify(subs390.crumb)}`)
    assert.ok(subs390.refreshBtns.length >= 3 && subs390.refreshBtns.every((b) => b.w >= 44 && b.h >= 44), `refresh buttons must be >= 44x44, got ${JSON.stringify(subs390.refreshBtns)}`)
    assert.ok(subs390.hideBtns.length >= 3 && subs390.hideBtns.every((b) => b.w >= 44 && b.h >= 44), `hide buttons must be >= 44x44, got ${JSON.stringify(subs390.hideBtns)}`)
    assert.ok(subs390.switchBtns.length >= 1 && subs390.switchBtns.every((b) => b.w >= 44 && b.h >= 44), `switch account button must be >= 44x44, got ${JSON.stringify(subs390.switchBtns)}`)
    assert.ok(subs390.toolbarBtns.length >= 1 && subs390.toolbarBtns.every((b) => b.h >= 44), `toolbar buttons must be >= 44px tall, got ${JSON.stringify(subs390.toolbarBtns)}`)
    assert.equal(subs390.cardOverlap, false, 'Subscriptions card action buttons must not overlap')
    console.log(`[mwb-b2] 390px Subscriptions: crumb=${subs390.crumb.w}x${subs390.crumb.h}, refresh=${subs390.refreshBtns[0].w}x${subs390.refreshBtns[0].h}, switch=${subs390.switchBtns[0].w}x${subs390.switchBtns[0].h}`)
    await snap('05_subscriptions_390x844_light')

    // ------------------------------------------------------------------------
    // Scenario 3: 360x800 Narrow Phone (Subscriptions + Projects Home)
    // ------------------------------------------------------------------------
    console.log('[mwb-b2] stage 4: 360x800 narrow phone checks')
    await setViewport(360, 800, true)
    await new Promise((r) => setTimeout(r, 200))
    const subs360 = await evalJson(`(() => {
      let overlap = false;
      for (const card of document.querySelectorAll('.subs-card')) {
        const idR = card.querySelector('.subs-id').getBoundingClientRect();
        const rightR = card.querySelector('.subs-card-right').getBoundingClientRect();
        if (idR.right > rightR.left + 1) overlap = true;
      }
      return { overflowX: document.documentElement.scrollWidth - window.innerWidth, overlap };
    })()`)
    assert.ok(subs360.overflowX <= 1, `360px Subscriptions overflowX=${subs360.overflowX}`)
    assert.equal(subs360.overlap, false, '360px Subscriptions card header must not overlap')
    await snap('06_subscriptions_360x800_light')

    await cdp('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(`Boolean(document.querySelector('.agents-phone-list-bar[data-mwb-home="1"]'))`, '360px agents home ready')
    await new Promise((r) => setTimeout(r, 200))
    const home360 = await evalJson(`(() => {
      const q = document.querySelector('.mwb-home-quota-btn')?.getBoundingClientRect();
      const sw = document.querySelector('.agents-phone-list-bar .wb-view-switch')?.getBoundingClientRect();
      const n = document.querySelector('.mwb-home-new-btn')?.getBoundingClientRect();
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        overlap: Boolean(q && sw && n && (q.right > sw.left + 1 || sw.right > n.left + 1)),
        nRight: n ? Math.round(n.right) : 0,
      };
    })()`)
    assert.ok(home360.overflowX <= 1, `360px Agents Home overflowX=${home360.overflowX}`)
    assert.equal(home360.overlap, false, '360px Agents Home header slots must not overlap')
    assert.ok(home360.nRight <= 360, `360px + button must stay inside viewport, got right=${home360.nRight}`)
    await snap('07_home_360x800_light')

    // 390x460 kb-open (soft keyboard open on Agents Home with focused search input)
    await setViewport(390, 460, true)
    await evalJson(`(() => {
      document.documentElement.classList.add('kb-open');
      document.querySelector('input.wb-tree-search, input')?.focus();
    })()`)
    await new Promise((r) => setTimeout(r, 180))
    const kbHome = await evalJson(`(() => {
      const tabbar = document.querySelector('.tabbar, .agents-phone-tabbar');
      const bar = document.querySelector('.agents-phone-list-bar[data-mwb-home="1"]')?.getBoundingClientRect();
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        tabbarDisplay: tabbar ? getComputedStyle(tabbar).display : 'missing',
        barH: bar ? Math.round(bar.height) : 0,
      };
    })()`)
    assert.ok(kbHome.overflowX <= 1, `390x460 kb-open overflowX=${kbHome.overflowX}`)
    assert.equal(kbHome.tabbarDisplay, 'none', `390x460 kb-open must hide tabbar, got ${kbHome.tabbarDisplay}`)
    assert.ok(kbHome.barH > 0 && kbHome.barH <= 54, `390x460 kb-open header must stay <= 54px, got ${kbHome.barH}`)
    await snap('07b_home_kb_390x460_light')
    await evalJson(`(() => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      document.documentElement.classList.remove('kb-open');
    })()`)

    // ------------------------------------------------------------------------
    // Scenario 4: Dark Theme 390x844 (Agents Home + Quota Sheet + Settings Footer)
    // ------------------------------------------------------------------------
    console.log('[mwb-b2] stage 5: 390x844 dark theme verification')
    await setTheme('dark')
    await setViewport(390, 844, true)
    await cdp('Page.reload', { ignoreCache: true })
    await waitFor(`Boolean(document.querySelector('.term-root.dark') && document.querySelector('.agents-phone-list-bar[data-mwb-home="1"]'))`, 'dark 390px home ready')
    await new Promise((r) => setTimeout(r, 250))
    await snap('08_home_projects_390x844_dark')

    await evalJson(`document.querySelector('.mwb-home-quota-btn')?.click()`)
    await waitFor(`Boolean(document.querySelector('.mwb-quota-sheet .subs-card'))`, 'dark quota sheet ready')
    await new Promise((r) => setTimeout(r, 200))
    await snap('09_quota_sheet_390x844_dark')
    await evalJson(`document.querySelector('.mwb-quota-sheet .dlg-close')?.click()`)

    await cdp('Page.navigate', { url: `${baseUrl}/settings` })
    await waitFor(`Boolean(document.querySelector('.settings-mobile-pwa-foot'))`, 'dark settings home ready')
    await evalJson(`window.scrollTo(0, Math.max(document.body.scrollHeight, document.documentElement.scrollHeight))`)
    await new Promise((r) => setTimeout(r, 200))
    const darkSettingsFoot = await evalJson(`(() => {
      const foot = document.querySelector('.settings-mobile-pwa-foot')?.getBoundingClientRect();
      const rel = document.querySelector('[data-settings-action="reload-app"]')?.getBoundingClientRect();
      const tabbar = document.querySelector('.tabbar')?.getBoundingClientRect();
      return {
        footBottom: foot ? Math.round(foot.bottom) : 0,
        relBottom: rel ? Math.round(rel.bottom) : 0,
        tabbarTop: tabbar ? Math.round(tabbar.top) : 844,
      };
    })()`)
    assert.ok(darkSettingsFoot.relBottom <= darkSettingsFoot.tabbarTop - 8, `Dark Reload app button must sit >= 8px above fixed .tabbar (bottom=${darkSettingsFoot.relBottom}, tabbarTop=${darkSettingsFoot.tabbarTop})`)
    assert.ok(darkSettingsFoot.footBottom <= darkSettingsFoot.tabbarTop - 8, `Dark PWA footer card must sit >= 8px above fixed .tabbar (bottom=${darkSettingsFoot.footBottom}, tabbarTop=${darkSettingsFoot.tabbarTop})`)
    await snap('10_settings_home_footer_390x844_dark')

    // ------------------------------------------------------------------------
    // Scenario 5: 820x1180 Tablet & 1440x900 Desktop regression check
    // ------------------------------------------------------------------------
    console.log('[mwb-b2] stage 6: 820x1180 tablet & 1440x900 desktop regression')
    await setTheme('light')
    await setViewport(820, 1180, false)
    await cdp('Page.navigate', { url: `${baseUrl}/agents` })
    await waitFor(`Boolean(document.querySelector('.wb-rail') && document.querySelector('.term-root.light'))`, '820px tablet workbench ready')
    await new Promise((r) => setTimeout(r, 250))
    const m820 = await evalJson(`({
      overflowX: document.documentElement.scrollWidth - window.innerWidth,
      hasMobileHomeBar: Boolean(document.querySelector('.agents-phone-list-bar[data-mwb-home="1"]')),
      hasRail: Boolean(document.querySelector('.wb-rail')),
    })`)
    assert.ok(m820.overflowX <= 1, `820px tablet overflowX=${m820.overflowX}`)
    assert.equal(m820.hasMobileHomeBar, false, '820px tablet must not show mobile unified header')
    assert.equal(m820.hasRail, true, '820px tablet must keep workbench rail')
    await snap('11_tablet_820x1180_light')

    await setViewport(1440, 900, false)
    await new Promise((r) => setTimeout(r, 250))
    const m1440 = await evalJson(`({
      overflowX: document.documentElement.scrollWidth - window.innerWidth,
      hasDesktopProjectsHead: Boolean(document.querySelector('.wb-side-top-projects')),
    })`)
    assert.ok(m1440.overflowX <= 1, `1440px desktop overflowX=${m1440.overflowX}`)
    assert.equal(m1440.hasDesktopProjectsHead, true, '1440px desktop must keep .wb-side-top-projects')
    await snap('12_desktop_1440x900_light')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(proc)
    await closeHttpServer(srv)
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch {}
  }
}

await runBrowserChecks()
console.log('test-mobile-workbench-batch2: ALL PASSED')
