import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))

// Chromium's helper processes can still be writing to the profile for a moment after
// the browser process is killed (ENOTEMPTY on a busy build server). A leftover temp
// profile must not fail a run whose checks passed.
function removeChromeProfile(dir) {
  try {
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
  } catch (err) {
    console.warn(`warning: could not remove Chromium profile ${dir}: ${err.code || err.message}`)
  }
}
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const onlyArg = cliArgs.find((a) => a.startsWith('--only='))?.slice('--only='.length) ?? ''
const repeatArg = Number(cliArgs.find((a) => a.startsWith('--repeat='))?.slice('--repeat='.length) ?? '1')
const repeatCount = Number.isFinite(repeatArg) && repeatArg >= 1 ? Math.floor(repeatArg) : 1
const onlyB3 = onlyArg === 'b3'
const onlyR9 = onlyArg === 'r9'
const onlyMux = onlyArg === 'mux'
const onlyListboxScroll = onlyArg === 'listboxscroll'
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit tests for version/commit formatting & source contracts
// ============================================================================
{
  const i18nStub = toDataUrl(
    `export const formatList = (xs) => xs.join(', ')
export const getLang = () => 'en'
export const hasKey = () => false
export const relTime = () => ''
export const t = (k) => k`,
  )
  const pageTextSrc = readSrc('../src/pages/pageText.ts')
    .replace(/from '\.\.\/i18n'/, `from '${i18nStub}'`)
    .replace(/import type \{[^}]*\} from '\.\.\/api'\r?\n?/, '')
  const { formatVersionInfo, formatVersionWithCommit } = await import(toDataUrl(transpile(pageTextSrc)))

  assert.deepEqual(
    formatVersionInfo('v0.2.0-workbench-20261213-115350-a7447430', 'a7447430'),
    {
      display: 'v0.2.0-workbench-20261213-115350-a7447430',
      copy: 'v0.2.0-workbench-20261213-115350-a7447430',
      fullCommit: null,
    },
    'must not duplicate commit already embedded in full in version',
  )
  assert.deepEqual(
    formatVersionInfo('v0.2.0-workbench-20261213-115350-56f2206b', '56f2206b9230'),
    {
      display: 'v0.2.0-workbench-20261213-115350-56f2206b',
      copy: 'v0.2.0-workbench-20261213-115350-56f2206b (56f2206b9230)',
      fullCommit: '56f2206b9230',
    },
    'must preserve longer build commit in copy and fullCommit without duplicating display',
  )
  assert.deepEqual(
    formatVersionInfo('v0.2.0', 'a7447430'),
    {
      display: 'v0.2.0 (a7447430)',
      copy: 'v0.2.0 (a7447430)',
      fullCommit: null,
    },
    'must append commit when version does not include it',
  )
  assert.equal(formatVersionWithCommit('v0.2.0', 'unknown'), 'v0.2.0')
  assert.equal(formatVersionWithCommit('', ''), 'dev')

  const adminSysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const keysSrc = readSrc('../src/pages/Keys.tsx')
  const subsSrc = readSrc('../src/pages/Subscriptions.tsx')
  const customKeysSrc = readSrc('../src/pages/CustomKeys.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

  // SystemStatusPanel and Settings About use formatVersionInfo and preserve fullCommit.
  assert.match(adminSysSrc, /formatVersionInfo\(status\.version,\s*status\.commit\)/)
  assert.match(adminSysSrc, /admin-sys-stat-sub/)
  assert.match(settingsSrc, /formatVersionInfo\(boot\?\.version,\s*boot\?\.commit\)/)
  assert.match(settingsSrc, /const versionText = versionInfo\.copy/)
  assert.match(settingsSrc, /<CopyButton text=\{versionText\}/)

  // Settings modal gating requires both width >= 820px and height >= 600px (keeps phone landscape full-page).
  assert.match(settingsSrc, /const DESKTOP_SETTINGS_MQ = '\(min-width: 820px\) and \(min-height: 600px\)'/)
  assert.doesNotMatch(settingsSrc, /!isCoarse\(\)\s*&&\s*window\.matchMedia\(DESKTOP_SETTINGS_MQ\)/)
  assert.match(settingsSrc, /data-touch-nofocus/)
  assert.match(settingsSrc, /vv\?\.addEventListener\('resize', ensureFocusedVisible\)/)

  // ToastProvider uses one unified floating stack (.toasts) with cap=3, visualViewport, ResizeObserver,
  // and no separate colliding .toasts-corner container.
  assert.match(uiSrc, /export const MAX_VISIBLE_TOASTS = 3/)
  assert.match(uiSrc, /export function selectVisibleToasts/)
  assert.doesNotMatch(uiSrc, /toasts-corner|cornerAnchor/)
  assert.match(uiSrc, /corrald-global-banners/)
  assert.match(uiSrc, /inpage-alerts/)
  assert.match(uiSrc, /vv\?\.addEventListener\('resize', schedule\)/)
  assert.match(uiSrc, /vv\?\.addEventListener\('scroll', schedule\)/)
  assert.match(uiSrc, /new ResizeObserver\(schedule\)/)
  const appCssSrc = readSrc('../src/styles/app.css')
  assert.doesNotMatch(appCssSrc, /\.toasts-corner\b|\.toast-note\b/)

  // M7: Settings.tsx uses BackButton (ChevronLeft), not ArrowLeft.
  assert.doesNotMatch(settingsSrc, /<ArrowLeft\b/)
  assert.match(settingsSrc, /<BackButton\b/)

  // M8: Settings subpages do not repeat the page heading.
  assert.doesNotMatch(readSrc('../src/pages/AccessTokens.tsx'), /<h2>\{t\('tokens\.title'\)\}<\/h2>/)
  assert.doesNotMatch(customKeysSrc, /<h2>\{t\('keybar\.customizeTitle'\)\}<\/h2>/)
  assert.match(settingsSrc, /<SubscriptionsSection via=\{props\.subscriptionsVia\} heading=\{false\} \/>/)

  // A2: Phone metadata copies on Hosts & Keys are NOT aria-hidden.
  assert.doesNotMatch(hostsSrc, /hosts-row-meta-sub[^>]*aria-hidden="true"/)
  assert.doesNotMatch(keysSrc, /hosts-row-meta-sub[^>]*aria-hidden="true"/)
  // A8: Keys CopyKey has dedicated class for phone hiding.
  assert.match(keysSrc, /keys-row-copy/)

  // A3: Subscriptions renders labeled cooldown tag only while cooling down.
  assert.match(subsSrc, /refreshBtn\.labelKind === 'cooldown'[\s\S]*?subs-cooldown-tag[\s\S]*?formatRefreshWaitButton/)

  // A9: CustomKeys arrow icon buttons use localized i18n keys in both zh-CN and en.
  assert.match(customKeysSrc, /t\('keybar\.arrowUp'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowDown'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowLeft'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowRight'\)/)
  for (const key of [
    'keybar.arrowUp',
    'keybar.arrowDown',
    'keybar.arrowLeft',
    'keybar.arrowRight',
    'settings.about.fullCommit',
    'convo.switchToTerminal',
    'convo.state.newTitle',
    'convo.state.startingTitle',
    'convo.state.claudeStartingTitle',
    'convo.state.locatingTitle',
    'convo.state.notFoundTitle',
    'convo.state.ambiguousTitle',
    'convo.state.unavailableTitle',
    'convo.state.noAgentTitle',
    'convo.state.otherAgentTitle',
    'convo.state.errorTitle',
    'convo.readOnlyNoLog',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
  }
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /convo\.switchToTerminal/)
  assert.match(convoSrc, /const switchToTerminal = canTermView && !splitShown \? \(\) => showTermView\(true\) : onShowTerminal/)
}

// ============================================================================
// 2. Real headless Chromium geometry + live app checks (390, 820, 1024, 1180, 1440)
// ============================================================================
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
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.ico': 'image/x-icon',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
  '.txt': 'text/plain; charset=utf-8',
  '.map': 'application/json; charset=utf-8',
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
      res.writeHead(404, { 'Content-Type': 'text/plain; charset=utf-8' })
      res.end('Not Found')
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(indexHtml)
  })
  srv.on('upgrade', (_req, socket) => {
    socket.destroy()
  })
  return srv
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
  const bootstrap = {
    version: 'v0.2.0-workbench-20261213-115350-56f2206b',
    commit: '56f2206b9230',
    setup_needed: false,
    user: me,
    recordings: true,
    local_login: 'all',
    default_language: 'en',
  }
  const defaultHosts = Array.from({ length: 18 }, (_, i) => ({
    id: i + 1,
    name: `prod-server-${String(i + 1).padStart(2, '0')}`,
    address: `10.0.0.${i + 10}`,
    port: 22,
    username: 'deploy',
    auth: 'key',
    credential_id: 1,
    host_key_trusted: true,
    last_connected_at: nowSec - 600,
    ...(i === 0
      ? {
          diagnostics: {
            checked_at: nowSec - 60,
            corrald_state: 'running',
            items: [{ feature: 'sqlite_convo', status: 'unavailable', reason_code: 'missing_python3_sqlite3' }],
            readiness: [{ id: 'convo_read', status: 'partial', reason_code: 'missing_python3_sqlite3' }],
          },
        }
      : {}),
  }))
  let hosts = defaultHosts
  let createSessionBehavior = { mode: 'ok', delayMs: 0, failCode: 'session_name_taken', failMsg: 'a herdr session with that name already exists' }
  let recordedSessionCreates = []
  let recordedAgentLaunches = []
  const defaultSessions = [
    {
      id: 'sess-1',
      host_id: 1,
      host_name: 'prod-server-01',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'default',
      created_at: nowSec - 300,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'corral',
      meta: {
        t: 'herdr',
        session: 'default',
        version: '0.1.0',
        waiting: 1,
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
                status: 'blocked',
                title: 'Fix mobile toast layout',
                cwd: '/srv/corral',
                since: Date.now() - 15000,
              },
              {
                pane_id: 'pane-2',
                agent: 'codex',
                status: 'running',
                title: 'Run geometry checks',
                cwd: '/srv/corral',
                since: Date.now() - 5000,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'a1b2c3d4',
      host_id: 1,
      host_name: 'prod-server-01',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'r8',
      created_at: nowSec - 200,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'r8-check',
      meta: {
        t: 'herdr',
        session: 'r8',
        version: '0.1.0',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-r8',
            label: 'r8-check',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'pane-sqlite',
                agent: 'opencode',
                status: 'idle',
                title: 'Missing sqlite3 session',
                cwd: '/srv/corral',
                since: Date.now() - 4000,
              },
              {
                pane_id: 'pane-pi',
                agent: 'pi',
                status: 'idle',
                title: 'Empty pi session',
                cwd: '/srv/corral',
                since: Date.now() - 2000,
              },
            ],
          },
        ],
      },
    },
  ]
  let sessions = defaultSessions
  let sessionsGen = 0
  let servedSessionsGen = 0
  let hostsGen = 0
  let hostsHeld = false
  const heldHostsQueue = []
  let servedHostsGen = 0
  const sysSettings = {
    settings: [
      { key: 'recording_days', env: 'CORRAL_RECORDING_DAYS', group: 'storage', type: 'int', value: 30, default_value: 30, min: 1, max: 3650, source: 'default', locked: false },
      { key: 'max_sessions_per_user', env: 'CORRAL_MAX_SESSIONS_PER_USER', group: 'sessions', type: 'int', value: 20, default_value: 20, min: 1, max: 1000, source: 'default', locked: false },
    ],
    status: {
      version: bootstrap.version,
      commit: bootstrap.commit,
      uptime_seconds: 1440,
      data_dir_bytes: 380 * 1024 * 1024,
      recordings_dir_bytes: 369 * 1024 * 1024,
      online_sessions: 4,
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
  let currentRole = 'admin'
  let currentLang = 'en'
  let currentTheme = 'light'
  let currentScheme = ''
  const currentMe = () =>
    currentRole === 'admin'
      ? me
      : {
          id: 2,
          username: 'alex.member',
          display_name: 'Alex Member',
          role: 'member',
          has_password: true,
          totp: false,
          must_change_password: false,
          mfa_required: false,
        }
  const adminUsers = [
    {
      id: 1,
      username: 'admin',
      display_name: 'Admin User',
      role: 'admin',
      disabled: false,
      totp: true,
      created_at: nowSec - 86400 * 30,
      open_sessions: 1,
      last_seen_at: nowSec - 60,
      has_password: true,
    },
    {
      id: 2,
      username: 'alex.member',
      display_name: 'Alex Member With Longer Display Name',
      role: 'member',
      disabled: false,
      totp: false,
      created_at: nowSec - 86400 * 14,
      open_sessions: 0,
      last_seen_at: nowSec - 3600,
      has_password: true,
    },
  ]
  const adminAuditEntries = [
    {
      id: 101,
      ts: nowSec - 120,
      user_id: 1,
      username: 'admin',
      action: 'login.ok',
      target: 'admin',
      ip: '192.0.2.42',
      detail: { method: 'password' },
    },
    {
      id: 100,
      ts: nowSec - 600,
      user_id: 2,
      username: 'alex.member',
      action: 'host.create',
      target: 'prod-server-01',
      ip: '192.0.2.88',
      detail: { address: '10.0.0.10' },
    },
  ]
  let corraldNoticesPayload = { notices: [], scope_changes: [] }
  let seenNoticeIds = []
  let seenNoticeRequests = []
  let filterSeenNotices = false
  let failNextSeenCount = 0
  let failNextSeenStatus = 503
  let noticesFetchCount = 0
  let rejectNextSettingsPut = false
  let signedOut = false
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
  return function mockApi(req, res, url) {
    const p = url.pathname
    if (p === '/api/_test/emit-corrald-notices') {
      corraldNoticesPayload = {
        notices: [
          {
            id: 101,
            host_id: 1,
            host_name: 'prod-server-01',
            old_version: '0.1.9',
            new_version: '0.2.0',
            new_release: 2,
            success: true,
          },
          {
            id: 102,
            host_id: 2,
            host_name: 'prod-server-02',
            old_version: '0.1.9',
            new_version: '0.2.0',
            new_release: 0,
            success: false,
          },
        ],
        scope_changes: [],
      }
      return sendJson(res, { ok: true })
    }
    if (p === '/api/_test/set-corrald-notices') {
      void readBody(req).then((raw) => {
        try {
          corraldNoticesPayload = JSON.parse(raw)
        } catch {
          corraldNoticesPayload = { notices: [], scope_changes: [] }
        }
        sendJson(res, { ok: true })
      })
      return
    }
    if (p === '/api/_test/clear-corrald-notices') {
      corraldNoticesPayload = { notices: [], scope_changes: [] }
      return sendJson(res, { ok: true })
    }
    if (p === '/api/_test/seen-corrald-notices') {
      return sendJson(res, { ids: seenNoticeIds })
    }
    if (p === '/api/_test/seen-corrald-requests') {
      return sendJson(res, { requests: seenNoticeRequests, ids: seenNoticeIds })
    }
    if (p === '/api/_test/fail-next-seen') {
      void readBody(req).then((raw) => {
        try {
          const body = JSON.parse(raw)
          failNextSeenCount = Math.max(0, Number(body?.count ?? 1) || 0)
          failNextSeenStatus = Number(body?.status ?? 503) || 503
        } catch {
          failNextSeenCount = 1
          failNextSeenStatus = 503
        }
        sendJson(res, { ok: true, count: failNextSeenCount, status: failNextSeenStatus })
      })
      return
    }
    if (p === '/api/_test/notices-fetch-count') {
      return sendJson(res, { count: noticesFetchCount })
    }
    if (p === '/api/_test/reset-seen-corrald-notices') {
      seenNoticeIds = []
      seenNoticeRequests = []
      failNextSeenCount = 0
      filterSeenNotices = false
      return sendJson(res, { ok: true })
    }
    if (p === '/api/_test/filter-seen-notices') {
      void readBody(req).then((raw) => {
        try {
          const body = JSON.parse(raw)
          filterSeenNotices = Boolean(body?.enabled)
        } catch {
          filterSeenNotices = true
        }
        sendJson(res, { ok: true, enabled: filterSeenNotices })
      })
      return
    }
    if (p === '/api/_test/reset-auth') {
      signedOut = false
      currentRole = 'admin'
      return sendJson(res, { ok: true })
    }
    if (p === '/api/_test/set-role') {
      void readBody(req).then((raw) => {
        try {
          const body = JSON.parse(raw)
          if (body?.role === 'admin' || body?.role === 'member') currentRole = body.role
          if (body?.lang === 'zh-CN' || body?.lang === 'en') currentLang = body.lang
          if (body?.theme === 'light' || body?.theme === 'dark') currentTheme = body.theme
          if (typeof body?.scheme === 'string') currentScheme = body.scheme
        } catch {
          // ignore
        }
        sendJson(res, { ok: true, role: currentRole, lang: currentLang, theme: currentTheme, scheme: currentScheme })
      })
      return
    }
    if (p === '/api/_test/set-sessions') {
      void readBody(req).then((raw) => {
        try {
          const body = JSON.parse(raw)
          if (Array.isArray(body?.sessions)) {
            sessions = body.sessions
          } else if (typeof body?.pane1Status === 'string') {
            sessions = defaultSessions.map((s) =>
              s.id !== 'sess-1'
                ? s
                : {
                    ...s,
                    meta: {
                      ...s.meta,
                      waiting: body.pane1Status === 'blocked' ? 1 : 0,
                      workspaces: s.meta.workspaces.map((w) => ({
                        ...w,
                        agents: w.agents.map((a) => (a.pane_id === 'pane-1' ? { ...a, status: body.pane1Status, since: Date.now() } : a)),
                      })),
                    },
                  },
            )
          } else {
            sessions = defaultSessions
          }
        } catch {
          sessions = defaultSessions
        }
        sessionsGen++
        sendJson(res, { ok: true, count: sessions.length, gen: sessionsGen })
      })
      return
    }
    if (p === '/api/_test/set-hosts') {
      void readBody(req).then((raw) => {
        try {
          const body = JSON.parse(raw)
          hosts = Array.isArray(body?.hosts) ? body.hosts : defaultHosts
        } catch {
          hosts = defaultHosts
        }
        hostsGen++
        sendJson(res, { ok: true, count: hosts.length, gen: hostsGen })
      })
      return
    }
    if (p === '/api/_test/hold-hosts') {
      void readBody(req).then((raw) => {
        let hold = false
        try {
          hold = JSON.parse(raw || '{}').hold === true
        } catch {}
        hostsHeld = hold
        if (!hold) heldHostsQueue.splice(0).forEach((f) => f())
        sendJson(res, { ok: true })
      })
      return
    }
    if (p === '/api/_test/sync-state') {
      return sendJson(res, { sessionsGen, servedSessionsGen, hostsGen, servedHostsGen })
    }
    if (p === '/api/_test/session-ops') {
      if (req.method === 'POST') {
        void readBody(req).then((raw) => {
          try {
            const body = JSON.parse(raw)
            if (body?.reset) {
              recordedSessionCreates = []
              recordedAgentLaunches = []
            }
            if (body?.behavior) {
              createSessionBehavior = { ...createSessionBehavior, ...body.behavior }
            }
          } catch {
            // ignore
          }
          sendJson(res, { ok: true })
        })
        return
      }
      return sendJson(res, { creates: recordedSessionCreates, launches: recordedAgentLaunches })
    }
    if (p === '/api/_test/reject-next-prefs') {
      rejectNextSettingsPut = true
      return sendJson(res, { ok: true })
    }
    if (p === '/api/logout') {
      signedOut = true
      return sendJson(res, { ok: true })
    }
    const activeMe = currentMe()
    if (p === '/api/bootstrap') return sendJson(res, signedOut ? { ...bootstrap, default_language: currentLang, user: null } : { ...bootstrap, default_language: currentLang, user: activeMe })
    if (p === '/api/me') return signedOut ? sendJson(res, { error: 'unauthorized' }, 401) : sendJson(res, activeMe)
    if (p === '/api/me/settings') {
      if (req.method === 'PUT' && rejectNextSettingsPut) {
        rejectNextSettingsPut = false
        return sendJson(res, { code: 'conflict', error: 'conflict' }, 409)
      }
      return sendJson(res, {
        seq: 1,
        prefs: { lang: currentLang, theme: currentTheme, onboardingDismissed: true },
        ...(currentScheme ? { lang: currentLang, theme: currentTheme, termTheme: currentScheme, onboardingDismissed: true } : {}),
      })
    }
    if (p === '/api/me/tokens') return sendJson(res, [])
    if (p === '/api/hosts' && hostsHeld && !req.__released) {
      req.__released = true
      heldHostsQueue.push(() => mockApi(req, res, url))
      return
    }
    if (p === '/api/hosts') {
      const gen = hostsGen
      res.once('finish', () => { servedHostsGen = Math.max(servedHostsGen, gen) }) // (the page has it, not just asked for it)
      return sendJson(res, hosts)
    }
    if (p === '/api/hosts/1') return sendJson(res, hosts[0])
    if (p === '/api/shared') return sendJson(res, [])
    if (p === '/api/sessions' && req.method === 'GET') {
      const gen = sessionsGen
      res.once('finish', () => { servedSessionsGen = Math.max(servedSessionsGen, gen) })
      return sendJson(res, sessions)
    }
    if (p === '/api/sessions' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        let body = {}
        try {
          body = JSON.parse(raw || '{}')
        } catch {
          // ignore
        }
        recordedSessionCreates.push(body)
        const finish = () => {
          if (createSessionBehavior.mode === 'fail') {
            return sendJson(res, { error: createSessionBehavior.failCode, message: createSessionBehavior.failMsg }, 409)
          }
          const hObj = hosts.find((x) => x.id === body.host_id) || hosts[0]
          const isTmux = body.open?.kind === 'tmux_new' || body.open?.kind === 'tmux'
          const created = {
            id: `s-created-${recordedSessionCreates.length}`,
            host_id: hObj.id,
            host_name: hObj.name,
            state: 'running',
            persistence: isTmux ? 'tmux' : 'herdr',
            mux_session: body.open?.name || (isTmux ? 'corral-tmux-1' : 'corral-herdr-1'),
            created_at: nowSec,
            viewers: 1,
            cols: body.cols || 120,
            rows: body.rows || 40,
            title: hObj.name,
            meta: isTmux
              ? { t: 'tmux', session: body.open?.name || 'corral-tmux-1', session_id: `$${80 + recordedSessionCreates.length}`, socket_path: '/tmp/tmux-1000/default', server_pid: 999, workspaces: [] }
              : { t: 'herdr', session: body.open?.name || 'corral-herdr-1', version: '0.9.5', waiting: 0, workspaces: [] },
          }
          sessions = [...sessions, created]
          sendJson(res, created, 201)
        }
        if (createSessionBehavior.delayMs > 0) {
          setTimeout(finish, createSessionBehavior.delayMs)
        } else {
          finish()
        }
      })
      return
    }
    if (/^\/api\/sessions\/[^/]+\/agents$/.test(p) && req.method === 'POST') {
      const targetId = p.split('/')[3]
      void readBody(req).then((raw) => {
        let body = {}
        try {
          body = JSON.parse(raw || '{}')
        } catch {
          // ignore
        }
        recordedAgentLaunches.push({ sessionId: targetId, body })
        const targetSess = sessions.find((x) => x.id === targetId)
        if (targetSess?.persistence === 'tmux') {
          return sendJson(res, {
            tmux: targetSess.mux_session || 'tmux-agent',
            tmux_session_id: '$99',
            tmux_socket: '',
            pane: '%99',
            ...(body.in_session ? { in_session: true } : {}),
          })
        }
        return sendJson(res, { workspace: 'ws-new', pane: 'w9:p1' })
      })
      return
    }
    if (/^\/api\/sessions\/[^/]+\/agent-models$/.test(p)) return sendJson(res, { models: [], source: 'none', can_refresh: false })
    if (p === '/api/sessions/sess-1') return sendJson(res, sessions.find((x) => x.id === 'sess-1') ?? defaultSessions[0])
    if (p === '/api/sessions/a1b2c3d4') return sendJson(res, sessions.find((x) => x.id === 'a1b2c3d4') ?? defaultSessions[1])
    if (/^\/api\/sessions\/[^/]+\/models$/.test(p)) return sendJson(res, { models: [], source: 'none', can_refresh: false })
    if (/^\/api\/sessions\/[^/]+\/worktrees$/.test(p)) return sendJson(res, { repo: false, worktrees: [] })
    if (p === '/api/sessions/sess-1/files/cwd') {
      return sendJson(res, { path: '/srv/corral' })
    }
    if (p === '/api/sessions/sess-1/files') {
      return sendJson(res, {
        path: url.searchParams.get('path') || '/srv/corral',
        truncated: false,
        entries: [
          { name: 'src', type: 'dir', size: 4096, mtime: nowSec - 120 },
          { name: 'README.md', type: 'file', size: 280, mtime: nowSec - 60 },
          { name: 'long-line.ts', type: 'file', size: 512, mtime: nowSec - 90 },
          { name: 'diagram.svg', type: 'file', size: 120, mtime: nowSec - 100 },
        ],
      })
    }
    if (/^\/api\/sessions\/[^/]+\/files$/.test(p)) {
      return sendJson(res, {
        path: url.searchParams.get('path') || '/home/dev',
        truncated: false,
        entries: [
          { name: 'proj-alpha', type: 'dir', link: false, size: 0, mtime: 0, mode: 'drwxr-xr-x' },
          { name: 'proj-beta', type: 'dir', link: false, size: 0, mtime: 0, mode: 'drwxr-xr-x' },
        ],
      })
    }
    if (/^\/api\/sessions\/[^/]+$/.test(p)) {
      const sid = p.slice('/api/sessions/'.length)
      const hit = sessions.find((x) => x.id === sid)
      return hit ? sendJson(res, hit) : sendJson(res, { error: 'not found' }, 404)
    }
    if (p.endsWith('/screen')) return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
    if (p === '/api/sessions/a1b2c3d4/conversation' || p === '/api/sessions/sess-1/conversation') {
      const pane = url.searchParams.get('pane') || 'pane-1'
      if (pane === 'pane-sqlite') {
        return sendJson(res, { available: false, reason: 'no_sqlite3', gen: 1, rev: 1, entries: [] })
      }
      if (pane === 'pane-pi') {
        return sendJson(res, {
          available: true,
          bind: { pane: 'pane-pi', pid: 4242, start: 100, session: 'pi-empty-1', agent: 'pi' },
          entries: [],
          gen: 1,
          rev: 1,
          older: false,
        })
      }
      const sampleTurns = [
        { at: 1, ts: '2026-12-06T10:07:00.000Z', preview: 'I want to train a DemoSpeech speech translation model (Whisper-like) and benchmark evaluation pipelines end to end.' },
        { at: 2, ts: '2026-12-06T10:26:00.000Z', preview: '1. Cap GPU quota usage at 30%. 2. Prefer reproducible scripts with clean checkpointing and resumable logs.' },
        { at: 3, ts: '2026-12-06T10:44:00.000Z', preview: 'Start the preprocessing batch before the nightly quota reset.' },
        { at: 4, ts: '2026-12-07T03:55:00.000Z', preview: 'You decide on the tokenizer vocabulary size after running the ablation.' },
        { at: 5, ts: '2026-12-07T07:30:00.000Z', preview: 'Check remaining Colab compute units and verify storage quota.' },
        { at: 6, ts: '2026-12-07T10:11:00.000Z', preview: 'How much longer is the current training epoch expected to take?' },
        { at: 7, ts: '2026-12-07T11:20:00.000Z', preview: 'Please compare WER across the validation splits and summarize regressions.' },
        { at: 8, ts: '2026-12-07T12:05:00.000Z', preview: 'Export the best checkpoint weights and write a concise evaluation note.' },
        { at: 9, ts: '2026-12-07T13:15:00.000Z', preview: 'Verify audio sample rates and resample any 44.1kHz clips to 16kHz mono.' },
        { at: 10, ts: '2026-12-07T14:40:00.000Z', preview: 'Add a smoke test for streaming inference latency under 250ms.' },
        { at: 11, ts: '2026-12-07T15:10:00.000Z', preview: 'Double-check punctuation normalization for mixed Chinese and Latin output.' },
        { at: 12, ts: '2026-12-07T16:00:00.000Z', preview: 'Prepare the final model card and release notes for review.' },
      ]
      const sampleEntries = []
      let seq = 1
      for (const turn of sampleTurns) {
        const uSeq = seq++
        sampleEntries.push({
          seq: uSeq,
          rev: 1,
          id: `u-${uSeq}`,
          role: 'user',
          ts: turn.ts,
          parts: [{ kind: 'text', text: turn.preview }],
        })
        const aSeq = seq++
        sampleEntries.push({
          seq: aSeq,
          rev: 1,
          id: `a-${aSeq}`,
          role: 'assistant',
          ts: turn.ts,
          parts: [{ kind: 'text', text: `Understood. Working on: ${turn.preview}` }],
        })
      }
      return sendJson(res, {
        available: true,
        bind: { pane: 'pane-1', pid: 4100, start: 100, session: 'claude-1', agent: 'claude' },
        entries: sampleEntries,
        gen: 1,
        rev: 1,
        older: false,
      })
    }
    if (p === '/api/sessions/a1b2c3d4/conversation/turns' || p === '/api/sessions/sess-1/conversation/turns') {
      const sampleTurns = [
        { at: 1, ts: '2026-12-06T10:07:00.000Z', preview: 'I want to train a DemoSpeech speech translation model (Whisper-like) and benchmark evaluation pipelines end to end.' },
        { at: 2, ts: '2026-12-06T10:26:00.000Z', preview: '1. Cap GPU quota usage at 30%. 2. Prefer reproducible scripts with clean checkpointing and resumable logs.' },
        { at: 3, ts: '2026-12-06T10:44:00.000Z', preview: 'Start the preprocessing batch before the nightly quota reset.' },
        { at: 4, ts: '2026-12-07T03:55:00.000Z', preview: 'You decide on the tokenizer vocabulary size after running the ablation.' },
        { at: 5, ts: '2026-12-07T07:30:00.000Z', preview: 'Check remaining Colab compute units and verify storage quota.' },
        { at: 6, ts: '2026-12-07T10:11:00.000Z', preview: 'How much longer is the current training epoch expected to take?' },
        { at: 7, ts: '2026-12-07T11:20:00.000Z', preview: 'Please compare WER across the validation splits and summarize regressions.' },
        { at: 8, ts: '2026-12-07T12:05:00.000Z', preview: 'Export the best checkpoint weights and write a concise evaluation note.' },
        { at: 9, ts: '2026-12-07T13:15:00.000Z', preview: 'Verify audio sample rates and resample any 44.1kHz clips to 16kHz mono.' },
        { at: 10, ts: '2026-12-07T14:40:00.000Z', preview: 'Add a smoke test for streaming inference latency under 250ms.' },
        { at: 11, ts: '2026-12-07T15:10:00.000Z', preview: 'Double-check punctuation normalization for mixed Chinese and Latin output.' },
        { at: 12, ts: '2026-12-07T16:00:00.000Z', preview: 'Prepare the final model card and release notes for review.' },
      ]
      return sendJson(res, {
        gen: 1,
        turns: sampleTurns,
        more: false,
        scanned: sampleTurns.length,
        size: 4096,
        cut: false,
        from: 0,
      })
    }
    if (p === '/api/sessions/sess-1/files/text') {
      const fp = url.searchParams.get('path') || ''
      if (fp.endsWith('README.md')) {
        const mdText = '# Corral Layout Test\n\nSee https://example.com/very/long/unbroken/url/segment/for/mobile/wrap/verification/index.html?token=abcdefghijklmnopqrstuvwxyz0123456789\n'
        return sendJson(res, { path: fp, size: mdText.length, text: mdText, cut: false, tail: false })
      }
      if (fp.endsWith('long-line.ts')) {
        const tsText = 'export const veryLongIdentifier = "' + 'abcdefghijklmnopqrstuvwxyz0123456789_'.repeat(12) + '"\nexport const nextLine = 1\n'
        return sendJson(res, { path: fp, size: tsText.length, text: tsText, cut: false, tail: false })
      }
      if (fp.endsWith('diagram.svg')) {
        const svgText = '<svg xmlns="http://www.w3.org/2000/svg" width="64" height="32"><rect width="64" height="32" fill="#3b68dc"/></svg>'
        return sendJson(res, { path: fp, size: svgText.length, text: svgText, cut: false, tail: false })
      }
      return sendJson(res, { path: fp, size: 6, text: 'hello\n', cut: false, tail: false })
    }
    if (p === '/api/sessions/sess-1/files/svg') {
      res.statusCode = 200
      res.setHeader('Content-Type', 'image/svg+xml')
      res.setHeader('Content-Security-Policy', "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
      res.end('<svg xmlns="http://www.w3.org/2000/svg" width="64" height="32"><rect width="64" height="32" fill="#3b68dc"/></svg>')
      return
    }
    if (p === '/api/credentials') return sendJson(res, [{ id: 1, name: 'ops-key', public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey', fingerprint: 'SHA256:abcdef123456', created_at: nowSec - 7200 }])
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    if (p.startsWith('/api/admin/')) {
      if (signedOut) return sendJson(res, { error: 'unauthorized' }, 401)
      if (activeMe.role !== 'admin') return sendJson(res, { error: 'forbidden' }, 403)
      if (p === '/api/admin/settings') return sendJson(res, sysSettings)
      if (p === '/api/admin/security-policy') return sendJson(res, securityPolicy)
      if (p === '/api/admin/users') return sendJson(res, adminUsers)
      if (p === '/api/admin/users/2') {
        return sendJson(res, {
          ...adminUsers[1],
          host_count: 2,
          recording_count: 1,
          active_logins: 1,
          active_tokens: 0,
          open_forwards: 0,
          open_code: 0,
          sessions: [],
          recent_audit: adminAuditEntries.filter((e) => e.user_id === 2),
        })
      }
      if (p === '/api/admin/sessions') return sendJson(res, [])
      if (p === '/api/admin/invites') return sendJson(res, [])
      if (p === '/api/admin/tokens') return sendJson(res, [])
      if (p === '/api/admin/audit') return sendJson(res, adminAuditEntries)
      if (p === '/api/admin/reply-refusals') {
        return sendJson(res, { records: [], total: 0, dropped: 0, max_records: 1000, retention_days: 14 })
      }
      return sendJson(res, { error: 'not_found' }, 404)
    }
    if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
    if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
    if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
    if (p === '/api/corrald/notices') {
      noticesFetchCount++
      if (filterSeenNotices && seenNoticeIds.length > 0) {
        const seenSet = new Set(seenNoticeIds)
        return sendJson(res, {
          ...corraldNoticesPayload,
          notices: (corraldNoticesPayload.notices ?? []).filter((n) => !seenSet.has(n.id)),
        })
      }
      return sendJson(res, corraldNoticesPayload)
    }
    if (p === '/api/corrald/notices/seen') {
      void readBody(req).then((raw) => {
        let ids = []
        try {
          const body = JSON.parse(raw)
          if (Array.isArray(body?.ids)) ids = body.ids
        } catch {
          // ignore
        }
        if (failNextSeenCount > 0) {
          failNextSeenCount--
          const status = failNextSeenStatus
          seenNoticeRequests.push({ ts: Date.now(), ids, status })
          sendJson(res, { error: 'service_unavailable', message: 'injected seen failure' }, status)
          return
        }
        seenNoticeIds.push(...ids)
        seenNoticeRequests.push({ ts: Date.now(), ids, status: 200 })
        sendJson(res, { ok: true })
      })
      return
    }
    return sendJson(res, {})
  }
}

async function runBrowserChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  .test-box { position: relative; }
</style>
<script>
const SVG_SM = '<svg width="16" height="16" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-width="1.5"/></svg>';
function rect(el) {
  const r = el.getBoundingClientRect();
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
}
function linesOf(el) {
  const range = document.createRange();
  range.selectNodeContents(el);
  const rects = [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5);
  if (rects.length > 0) {
    const tops = [];
    for (const r of rects) {
      if (!tops.some((t) => Math.abs(t - r.top) <= 3)) tops.push(r.top);
    }
    return tops.length;
  }
  const r = el.getBoundingClientRect();
  const lh = parseFloat(getComputedStyle(el).lineHeight) || 20;
  return Math.max(1, Math.round(r.height / lh));
}
function intersects(a, b) {
  return !(a.right <= b.left + 1 || a.left >= b.right - 1 || a.bottom <= b.top + 1 || a.top >= b.bottom - 1);
}

window.__setTheme = function(theme) {
  document.documentElement.setAttribute('data-theme', theme);
};

window.__measureToastStack = function(lang, mode, count) {
  document.documentElement.lang = lang;
  document.documentElement.classList.toggle('term-mode', mode !== 'page');
  const msg = lang === 'en'
    ? 'Corral has been updated. Reload to use the new version.'
    : 'Corral 已更新，刷新后使用新版本。';
  const linkTxt = lang === 'en' ? 'Changelog' : '更新日志';
  const actTxt = lang === 'en' ? 'Reload' : '刷新';
  const noticeTitle = lang === 'en' ? 'Helper daemon updated' : '辅助进程已更新';
  const noticeBody = lang === 'en' ? '1 host' : '1 台主机';
  const noticeAct = lang === 'en' ? "What's new" : '更新内容';
  const plainMsg = lang === 'en' ? 'Copied to clipboard' : '已复制到剪贴板';

  let bgHtml = '';
  if (mode === 'phone-list') {
    bgHtml =
      '<div class="term-root light" style="position:fixed;inset:0;display:flex;flex-direction:column;">' +
        '<header class="term-bar" style="height:44px;flex:none;display:flex;align-items:center;padding:0 12px;"><span>Agents</span></header>' +
        '<div class="agents-list agents-phone" style="flex:1;min-height:0;">' +
          '<div class="list-toolbar">' +
            '<label class="list-search"><input type="search" placeholder="Filter agents" /></label>' +
            '<div class="list-toolbar-end">' +
              '<button type="button" class="icon-btn list-order-btn">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn list-broadcast-btn">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn list-new-btn">' + SVG_SM + '</button>' +
            '</div>' +
          '</div>' +
          '<div class="convo-host-filters">' +
            '<div class="convo-filter-group" role="group">' +
              '<button type="button" class="convo-host-chip" aria-pressed="false">' + (lang === 'en' ? 'Needs you 1' : '等你处理 1') + '</button>' +
            '</div>' +
          '</div>' +
        '</div>' +
        '<nav class="tabbar agents-phone-tabbar" style="height:49px;"></nav>' +
      '</div>';
  } else if (mode === 'chat') {
    bgHtml =
      '<div class="term-root light" style="position:fixed;inset:0;display:flex;flex-direction:column;">' +
        '<div class="agent-tabs" style="height:38px;flex:none;"></div>' +
        '<div class="convo-bar" style="height:44px;flex:none;"><span>Chat Header</span></div>' +
        '<div class="convo-body" style="flex:1;min-height:0;"></div>' +
      '</div>';
  } else {
    bgHtml = '<nav class="tabbar" style="height:49px;"></nav>';
  }

  const updateHtml =
    '<div class="toast has-action has-link has-acts is-sticky is-dismissible" data-kind="update" role="status">' +
      '<span class="toast-ic">' + SVG_SM + '</span>' +
      '<span class="toast-msg">' + msg + '</span>' +
      '<div class="toast-acts">' +
        '<a class="toast-link" href="#">' + linkTxt + '</a>' +
        '<button type="button" class="toast-action">' + actTxt + '</button>' +
      '</div>' +
      '<button type="button" class="icon-btn toast-close">' + SVG_SM + '</button>' +
    '</div>';
  const noticeHtml =
    '<div class="toast is-notice has-action has-acts is-dismissible" data-kind="notice" role="status">' +
      '<span class="toast-ic">' + SVG_SM + '</span>' +
      '<div class="toast-copy">' +
        '<strong class="toast-title">' + noticeTitle + '</strong>' +
        '<span class="toast-body">' + noticeBody + '</span>' +
      '</div>' +
      '<div class="toast-acts">' +
        '<button type="button" class="toast-action">' + noticeAct + '</button>' +
      '</div>' +
      '<button type="button" class="icon-btn toast-close">' + SVG_SM + '</button>' +
    '</div>';
  const plainHtml =
    '<div class="toast" data-kind="plain" role="status">' +
      '<span class="toast-ic">' + SVG_SM + '</span>' +
      '<span class="toast-msg">' + plainMsg + '</span>' +
    '</div>';

  const chosen = count === 1 ? [updateHtml] : count === 2 ? [updateHtml, noticeHtml] : [updateHtml, noticeHtml, plainHtml];
  const isTop = mode === 'chat';
  const ordered = isTop ? [...chosen].reverse() : chosen;

  document.body.innerHTML = bgHtml +
    '<div class="toasts' + (isTop ? ' is-top' : '') + '" aria-live="polite">' +
      ordered.join('') +
    '</div>';

  const toastsEl = document.querySelector('.toasts');
  if (mode === 'chat') {
    const convoBody = document.querySelector('.convo-body');
    const cbRect = convoBody.getBoundingClientRect();
    let topBottom = Math.round(cbRect.top);
    for (const bar of document.querySelectorAll('.term-bar, .agent-tabs, .convo-bar')) {
      const br = bar.getBoundingClientRect();
      if (br.bottom > topBottom) topBottom = Math.round(br.bottom);
    }
    toastsEl.style.top = (topBottom + 8) + 'px';
    toastsEl.style.bottom = 'auto';
  }

  const els = [...document.querySelectorAll('.toasts > .toast')];
  const rects = els.map((el) => ({ kind: el.dataset.kind, ...rect(el) }));
  let anyOverlap = false;
  let minGap = Infinity;
  for (let i = 0; i < rects.length; i++) {
    for (let j = i + 1; j < rects.length; j++) {
      if (intersects(rects[i], rects[j])) anyOverlap = true;
    }
    if (i > 0) {
      minGap = Math.min(minGap, rects[i].top - rects[i - 1].bottom);
    }
  }
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const allInsideViewport = rects.every((r) => r.left >= -0.5 && r.right <= vw + 0.5 && r.top >= -0.5 && r.bottom <= vh + 0.5);

  const toolbarEl = document.querySelector('.agents-phone .list-toolbar');
  const convoBarEl = document.querySelector('.convo-bar');
  const tabbarEl = document.querySelector('.tabbar');
  const tabbarVis = tabbarEl && getComputedStyle(tabbarEl).display !== 'none' && tabbarEl.getBoundingClientRect().height > 0;
  const overlapsToolbar = toolbarEl ? rects.some((r) => intersects(r, rect(toolbarEl))) : false;
  const overlapsConvoBar = convoBarEl ? rects.some((r) => intersects(r, rect(convoBarEl))) : false;
  const overlapsTabbar = tabbarVis ? rects.some((r) => intersects(r, rect(tabbarEl))) : false;
  const aboveTabbar = tabbarVis ? rects.every((r) => r.bottom <= rect(tabbarEl).top - 4) : true;

  const updateEl = document.querySelector('.toast[data-kind="update"]');
  const noticeEl = document.querySelector('.toast[data-kind="notice"]');
  const msgEl = updateEl.querySelector('.toast-msg');
  const linkEl = updateEl.querySelector('.toast-link');
  const actEl = updateEl.querySelector('.toast-action');
  const closeEl = updateEl.querySelector('.toast-close');
  const updateCs = getComputedStyle(updateEl);
  const updateActCs = getComputedStyle(actEl);
  let styleParity = null;
  if (noticeEl) {
    const noticeCs = getComputedStyle(noticeEl);
    const noticeActEl = noticeEl.querySelector('.toast-action');
    const noticeActCs = getComputedStyle(noticeActEl);
    const titleEl = noticeEl.querySelector('.toast-title');
    const bodyEl = noticeEl.querySelector('.toast-body');
    const nRect = rect(noticeEl);
    styleParity = {
      sameBg: updateCs.backgroundColor === noticeCs.backgroundColor,
      sameRadius: updateCs.borderRadius === noticeCs.borderRadius,
      sameShadow: updateCs.boxShadow === noticeCs.boxShadow,
      sameActBg: updateActCs.backgroundColor === noticeActCs.backgroundColor,
      sameActColor: updateActCs.color === noticeActCs.color,
      sameActHeight: Math.round(rect(actEl).height) === Math.round(rect(noticeActEl).height),
      titleInside: rect(titleEl).right <= nRect.right + 1,
      bodyInside: rect(bodyEl).right <= nRect.right + 1,
    };
  }
  return {
    count: rects.length,
    rects,
    anyOverlap,
    minGap: Number.isFinite(minGap) ? Math.round(minGap) : null,
    allInsideViewport,
    overlapsToolbar,
    overlapsConvoBar,
    overlapsTabbar,
    aboveTabbar,
    toast: rect(updateEl),
    msg: rect(msgEl),
    msgLines: linesOf(msgEl),
    link: rect(linkEl),
    action: rect(actEl),
    close: rect(closeEl),
    styleParity,
  };
};

window.__measureToast = function(lang, mode) {
  return window.__measureToastStack(lang, mode, 1);
};

window.__measurePhoneToolbar = function(lang) {
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  document.body.innerHTML =
    '<div class="term-root light" style="width:100vw;">' +
      '<div class="agents-list agents-phone">' +
        '<div class="list-toolbar">' +
          '<label class="list-search"><input type="search" placeholder="' + (lang === 'en' ? 'Filter agents' : '筛选智能体') + '" /></label>' +
          '<div class="list-toolbar-end">' +
            '<button type="button" class="icon-btn list-order-btn">' + SVG_SM + '</button>' +
            '<button type="button" class="icon-btn list-broadcast-btn">' + SVG_SM + '</button>' +
            '<button type="button" class="icon-btn list-new-btn">' + SVG_SM + '</button>' +
          '</div>' +
        '</div>' +
        '<div class="convo-host-filters">' +
          '<div class="convo-filter-group" role="group">' +
            '<button type="button" class="convo-host-chip" aria-pressed="false">' + (lang === 'en' ? 'Needs you 1' : '等你处理 1') + '</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';
  const tb = document.querySelector('.agents-phone .list-toolbar');
  const items = [
    document.querySelector('.list-search'),
    document.querySelector('.list-order-btn'),
    document.querySelector('.list-broadcast-btn'),
    document.querySelector('.list-new-btn'),
  ].map((el) => rect(el));
  return {
    scrollW: tb.scrollWidth,
    clientW: tb.clientWidth,
    items,
  };
};

window.__measureVersionGrid = function(inModal) {
  document.documentElement.classList.remove('term-mode');
  const gridHtml =
    '<dl class="admin-sys-status-grid">' +
      '<div class="admin-sys-stat admin-sys-stat-version"><dt>版本与提交</dt><dd class="mono"><span>v0.2.0-workbench-20261213-115350-56f2206b</span></dd></div>' +
      '<div class="admin-sys-stat"><dt>运行时长</dt><dd class="tnum">24 分钟</dd></div>' +
      '<div class="admin-sys-stat"><dt>数据目录占用</dt><dd class="tnum">380 MB</dd></div>' +
      '<div class="admin-sys-stat"><dt>录像目录占用</dt><dd class="tnum">369 MB</dd></div>' +
      '<div class="admin-sys-stat"><dt>当前在线会话</dt><dd class="tnum">4</dd></div>' +
      '<div class="admin-sys-stat"><dt>辅助进程</dt><dd>已启用</dd></div>' +
    '</dl>';
  document.body.innerHTML = inModal
    ? '<div class="sm-body" style="max-width:670px;margin:0 auto;">' + gridHtml + '</div>'
    : '<main class="page">' + gridHtml + '</main>';
  const grid = document.querySelector('.admin-sys-status-grid');
  const cards = [...document.querySelectorAll('.admin-sys-stat')];
  const verSpan = cards[0].querySelector('dd > span');
  const card0R = rect(cards[0]);
  const verR = rect(verSpan);
  return {
    gridWidth: rect(grid).width,
    versionCardWidth: card0R.width,
    verInsideCard: verR.left >= card0R.left - 1 && verR.right <= card0R.right + 1,
    cardHeights: cards.map((c) => Math.round(rect(c).height)),
  };
};

window.__measureDirInput = function() {
  document.documentElement.classList.add('term-mode');
  document.body.innerHTML =
    '<div class="dialog new-agent-dialog" style="width:100%;max-width:520px;padding:16px;">' +
      '<div class="field"><label>Session</label><select class="select"><option>dev-host · herdr</option></select></div>' +
      '<div class="field"><label>Directory</label>' +
        '<div class="new-agent-dir-box">' +
          '<div class="new-agent-dir-field">' +
            '<input class="input new-agent-dir-input" value="/home/dev/projects/workspace" />' +
          '</div>' +
          '<button type="button" class="new-agent-dir-icon new-agent-dir-browse" aria-label="Browse"></button>' +
        '</div>' +
      '</div>' +
    '</div>';
  return {
    selectH: Math.round(rect(document.querySelector('.select')).height),
    dirInputH: Math.round(rect(document.querySelector('.new-agent-dir-box')).height),
  };
};

window.__measureMuxSessionPicker = function(lang, sheetMode) {
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const isZh = lang === 'zh-CN';
  const HERDR_SVG = '<svg class="mux-icon is-herdr session-opt-ic" viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="1.5" y="2" width="13" height="12" rx="2.2"/><path d="M5.5 2v12"/><circle cx="3.5" cy="5.5" r="0.85" fill="currentColor" stroke="none"/><circle cx="3.5" cy="8.5" r="0.85" fill="currentColor" stroke="none"/><path d="M8 6.2L9.8 8 8 9.8"/><path d="M10.6 9.8h1.7"/></svg>';
  const TMUX_SVG = '<svg class="mux-icon is-tmux session-opt-ic" viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="1.5" y="2" width="13" height="12" rx="1.8"/><path d="M1.5 11.2h13"/><rect x="2.1" y="11.6" width="11.8" height="1.8" rx="0.4" fill="currentColor" fill-opacity="0.28" stroke="none"/><path d="M8 2v9.2"/><path d="M8 6.6h6.5"/></svg>';
  const HERDR_SM = HERDR_SVG.replace(/width="16" height="16"/, 'width="12" height="12"').replace('session-opt-ic', 'mux-badge-ic');
  const TMUX_SM = TMUX_SVG.replace(/width="16" height="16"/, 'width="12" height="12"').replace('session-opt-ic', 'mux-badge-ic');
  const HERDR_G = HERDR_SVG.replace(/width="16" height="16"/, 'width="15" height="15"').replace('session-opt-ic', 'convo-list-gic');
  const TMUX_G = TMUX_SVG.replace(/width="16" height="16"/, 'width="15" height="15"').replace('session-opt-ic', 'convo-list-gic');
  const CHECK_SVG = '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>';
  const CARET_SVG = '<svg class="listbox-select-caret" viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>';

  const rows = [
    { host: 'Home Services', name: isZh ? '默认会话' : 'Default session', mux: 'herdr', selected: false },
    { host: 'dev-host', name: 'Demo Services', mux: 'herdr', selected: true },
    { host: 'dev-host', name: 'corral-dev-3-very-long-production-workspace-cluster-session-name-0123456789', mux: 'herdr', selected: false, isLong: true },
    { host: 'gpu-node-alpha', name: 'training-pipeline-multi-gpu-tmux-session-long-identifier-9876543210', mux: 'tmux', selected: false, isLong: true },
  ];
  const optRowHtml = (r) =>
    '<span class="session-opt" data-mux="' + r.mux + '">' +
      '<span class="session-opt-main mux-name">' +
        '<span class="session-opt-host">' + r.host + '</span>' +
        '<span class="session-opt-sep" aria-hidden="true"> · </span>' +
        '<span class="session-opt-name">' + r.name + '</span>' +
      '</span>' +
      '<span class="session-opt-kind" data-mux="' + r.mux + '">' + (r.mux === 'herdr' ? HERDR_SM : TMUX_SM) + '<span class="mux-badge-text">' + r.mux + '</span></span>' +
    '</span>';
  const optionsHtml = rows.map((r, i) =>
    '<div id="mux-opt-' + i + '" role="option" aria-selected="' + (r.selected ? 'true' : 'false') + '" class="listbox-select-opt' + (sheetMode ? ' is-sheet' : '') + (r.selected ? ' is-selected is-active' : '') + '"' + (r.isLong ? ' data-long="1"' : '') + '>' +
      '<span class="listbox-select-opt-body">' + optRowHtml(r) + '</span>' +
      '<span class="listbox-select-opt-check" aria-hidden="true">' + (r.selected ? CHECK_SVG : '') + '</span>' +
    '</div>'
  ).join('');

  const dialogTitle = isZh ? '新建智能体' : 'New agent';
  const fieldLabel = isZh ? '在哪个会话里' : 'Start in session';
  const cancelLabel = isZh ? '取消' : 'Cancel';

  const sidePreview = !sheetMode
    ? '<aside class="convo-side" style="position:fixed;top:16px;left:16px;width:270px;height:360px;border:1px solid var(--term-line);border-radius:var(--r-lg);padding:8px;">' +
        '<div class="convo-list-group is-tree">' +
          '<button type="button" class="convo-list-head is-tree">' +
            HERDR_G +
            '<span class="convo-list-gname mux-name">dev-host · Demo Services · herdr</span>' +
            '<span class="convo-list-gcount">1</span>' +
          '</button>' +
          '<div class="convo-list-tree">' +
            '<button type="button" class="convo-list-row is-working">' +
              '<span class="convo-list-text"><span class="convo-list-line">' +
                '<span class="convo-list-title mux-name">corral-frontend-long-workspace-title</span>' +
              '</span></span>' +
            '</button>' +
          '</div>' +
        '</div>' +
        '<div class="convo-list-group is-tree">' +
          '<button type="button" class="convo-list-head is-tree">' +
            TMUX_G +
            '<span class="convo-list-gname mux-name">gpu-node · work · tmux</span>' +
            '<span class="convo-list-gcount">1</span>' +
          '</button>' +
          '<div class="convo-list-tree">' +
            '<button type="button" class="convo-list-row is-idle">' +
              '<span class="convo-list-text"><span class="convo-list-line">' +
                '<span class="convo-list-title mux-name">train-model</span>' +
              '</span></span>' +
            '</button>' +
          '</div>' +
        '</div>' +
      '</aside>'
    : '';

  document.body.innerHTML =
    sidePreview +
    '<div class="overlay" style="background:transparent;' + (sheetMode ? 'place-items:end stretch;padding:0;' : '') + '">' +
      '<div class="dialog new-agent-dialog" style="width:min(540px,calc(100vw - 32px));padding:20px;">' +
        '<h2>' + dialogTitle + '</h2>' +
        '<div class="new-agent">' +
          '<div class="field">' +
            '<span id="mux-lbl">' + fieldLabel + '</span>' +
            '<button type="button" id="mux-trigger" role="combobox" aria-haspopup="listbox" aria-expanded="true" aria-controls="mux-list" aria-activedescendant="mux-opt-1" aria-labelledby="mux-lbl" class="input listbox-select-trigger">' +
              '<span class="listbox-select-val">' + optRowHtml(rows[1]) + '</span>' +
              CARET_SVG +
            '</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>' +
    (sheetMode
      ? '<div class="overlay sheet-mode" style="z-index:140;place-items:end stretch;padding:0;">' +
          '<div class="dialog listbox-select-sheet" role="dialog" style="width:100%;max-width:none;border-radius:var(--r-xl) var(--r-xl) 0 0;padding:16px;">' +
            '<div class="handle" aria-hidden="true"></div>' +
            '<div class="sheet-heading">' + fieldLabel + '</div>' +
            '<div id="mux-list" role="listbox" aria-label="' + fieldLabel + '" class="listbox-select-list is-sheet">' + optionsHtml + '</div>' +
            '<button type="button" class="btn btn-block">' + cancelLabel + '</button>' +
          '</div>' +
        '</div>'
      : '<div id="mux-list" role="listbox" aria-label="' + fieldLabel + '" class="listbox-select-pop">' + optionsHtml + '</div>');

  const trigger = document.getElementById('mux-trigger');
  const list = document.getElementById('mux-list');
  if (!sheetMode) {
    const tr = rect(trigger);
    const maxW = Math.max(120, window.innerWidth - 16);
    const w = Math.min(Math.max(tr.width, 180), maxW);
    const left = Math.min(Math.max(8, tr.left), window.innerWidth - w - 8);
    const top = tr.bottom + 6;
    const maxH = Math.max(96, Math.min(320, window.innerHeight - top - 8));
    list.style.top = Math.round(top) + 'px';
    list.style.left = Math.round(left) + 'px';
    list.style.width = Math.round(w) + 'px';
    list.style.maxHeight = Math.round(maxH) + 'px';
  }

  const listR = rect(list);
  const trR = rect(trigger);
  const trIc = rect(trigger.querySelector('.session-opt-kind svg'));
  const trMain = rect(trigger.querySelector('.session-opt-main'));
  const trKind = rect(trigger.querySelector('.session-opt-kind'));

  const optEls = [...list.querySelectorAll('[role="option"]')];
  const optStats = optEls.map((el) => {
    const r = rect(el);
    const ic = rect(el.querySelector('.session-opt-kind svg'));
    const mainEl = el.querySelector('.session-opt-main');
    const mainR = rect(mainEl);
    const kindR = rect(el.querySelector('.session-opt-kind'));
    const cs = getComputedStyle(mainEl);
    const icCy = ic.top + ic.height / 2;
    const mainCy = mainR.top + mainR.height / 2;
    const kindCy = kindR.top + kindR.height / 2;
    return {
      isLong: el.hasAttribute('data-long'),
      height: Math.round(r.height),
      overflowsListX: r.right > listR.right + 1 || r.left < listR.left - 1,
      iconCenterDelta: Math.abs(icCy - mainCy),
      kindCenterDelta: Math.abs(icCy - kindCy),
      kindWidth: Math.round(kindR.width),
      kindInsideRow: kindR.right <= r.right + 1 && kindR.left >= r.left - 1,
      mainScrollW: mainEl.scrollWidth,
      mainClientW: mainEl.clientWidth,
      mainTextOverflow: cs.textOverflow,
      mainOverflow: cs.overflow,
    };
  });

  const groupHeads = [...document.querySelectorAll('.convo-list-head')].map((h) => {
    const ic = rect(h.querySelector('.convo-list-gic'));
    const tx = rect(h.querySelector('.convo-list-gname'));
    return Math.abs((ic.top + ic.height / 2) - (tx.top + tx.height / 2));
  });

  return {
    vw: window.innerWidth,
    vh: window.innerHeight,
    listRect: { top: listR.top, bottom: listR.bottom, left: listR.left, right: listR.right },
    listInsideViewport: listR.left >= -1 && listR.right <= window.innerWidth + 1 && listR.top >= -1 && listR.bottom <= window.innerHeight + 1,
    listOverflowX: list.scrollWidth > list.clientWidth + 1,
    triggerIconCenterDelta: Math.abs((trIc.top + trIc.height / 2) - (trMain.top + trMain.height / 2)),
    triggerKindCenterDelta: Math.abs((trIc.top + trIc.height / 2) - (trKind.top + trKind.height / 2)),
    triggerKindVisible: trKind.width >= 24 && trKind.right <= trR.right + 1,
    optCount: optStats.length,
    optStats,
    groupHeads,
  };
};

window.__measureMuxChromeStress = function(lang) {
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const long240 = 'w'.repeat(240);
  const TMUX_13 = '<svg class="mux-icon is-tmux" viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true"><rect x="1.5" y="2" width="13" height="12" rx="1.8"/><path d="M1.5 11.2h13"/><path d="M8 2v9.2"/><path d="M8 6.6h6.5"/></svg>';
  const TMUX_16 = '<svg class="mux-icon is-tmux" viewBox="0 0 16 16" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true"><rect x="1.5" y="2" width="13" height="12" rx="1.8"/><path d="M1.5 11.2h13"/><path d="M8 2v9.2"/><path d="M8 6.6h6.5"/></svg>';
  document.body.innerHTML =
    '<div class="term-bar" style="position:fixed;top:0;left:0;right:0;height:44px;display:flex;align-items:center;gap:6px;padding:0 8px;background:var(--term-chrome);">' +
      '<nav class="term-tabs" style="flex:1;min-width:0;display:flex;align-items:center;">' +
        '<div class="term-tab has-x" id="stress-tab" aria-current="page" style="max-width:220px;">' +
          '<button type="button" class="term-tab-main">' +
            TMUX_13 +
            '<span class="term-tab-name"><span class="term-tab-host">gpu-node</span><span class="term-tab-which mux-name">' + long240 + '</span></span>' +
          '</button>' +
          '<button type="button" class="term-tab-x" id="stress-tab-x" aria-label="Close">×</button>' +
        '</div>' +
      '</nav>' +
      '<button type="button" class="icon-btn term-tab-new" id="stress-tab-new" aria-label="New">+</button>' +
    '</div>' +
    '<div class="dialog picker" id="stress-picker" style="position:fixed;top:60px;left:16px;width:min(440px,calc(100vw - 32px));">' +
      '<ul class="pick-list">' +
        '<li>' +
          '<button type="button" class="pick-item" id="stress-pick-item">' +
            '<span class="pick-icon">' + TMUX_16 + '</span>' +
            '<span class="pick-main">' +
              '<span class="pick-title-row is-nowrap">' +
                '<span class="pick-title mux-name" id="stress-pick-title">' + long240 + '</span>' +
                '<span class="sr-only">, </span>' +
                '<span class="session-opt-kind" id="stress-pick-kind">tmux</span>' +
              '</span>' +
            '</span>' +
            '<span class="pick-meta">2m</span>' +
          '</button>' +
        '</li>' +
      '</ul>' +
    '</div>' +
    '<footer class="wb-status" id="stress-status">' +
      '<div class="wb-status-left" id="stress-status-left">' +
        '<span class="wb-status-item wb-status-session" id="stress-status-sess">' +
          '<span class="wb-status-mark is-on" aria-hidden="true"></span>' +
          TMUX_13 +
          '<span class="wb-status-session-main mux-name" id="stress-status-main">gpu-node<span aria-hidden="true"> · </span>' + long240 + '</span>' +
          '<span class="wb-status-session-kind" id="stress-status-kind">tmux</span>' +
        '</span>' +
        '<button type="button" class="wb-status-item is-btn" id="stress-corrald">corrald v0.2</button>' +
      '</div>' +
      '<span class="wb-status-gap"></span>' +
      '<span class="wb-status-counts" id="stress-counts">1 working</span>' +
    '</footer>';

  const statusLeftR = rect(document.getElementById('stress-status-left'));
  const sessR = rect(document.getElementById('stress-status-sess'));
  const sessIcR = rect(document.querySelector('#stress-status-sess svg'));
  const sessMainEl = document.getElementById('stress-status-main');
  const sessKindR = rect(document.getElementById('stress-status-kind'));
  const corraldR = rect(document.getElementById('stress-corrald'));
  const tabR = rect(document.getElementById('stress-tab'));
  const tabXR = rect(document.getElementById('stress-tab-x'));
  const tabNewR = rect(document.getElementById('stress-tab-new'));
  const pickItemR = rect(document.getElementById('stress-pick-item'));
  const pickTitleEl = document.getElementById('stress-pick-title');
  const pickKindR = rect(document.getElementById('stress-pick-kind'));
  return {
    vw: window.innerWidth,
    statusLeftR: { left: Math.round(statusLeftR.left), right: Math.round(statusLeftR.right), width: Math.round(statusLeftR.width) },
    sessR: { left: Math.round(sessR.left), right: Math.round(sessR.right), width: Math.round(sessR.width) },
    corraldR: { left: Math.round(corraldR.left), right: Math.round(corraldR.right), width: Math.round(corraldR.width) },
    statusMainTruncated: sessMainEl.scrollWidth > sessMainEl.clientWidth,
    statusIcVisible: sessIcR.width >= 12 && sessIcR.right <= sessR.right + 1,
    statusKindVisible: sessKindR.width >= 24 && sessKindR.right <= sessR.right + 1,
    corraldInsideStatusLeft: corraldR.width >= 40 && corraldR.left >= statusLeftR.left - 1 && corraldR.right <= statusLeftR.right + 7,
    tabCloseVisible: tabXR.width > 0 && tabXR.right <= tabR.right + 1 && tabXR.right <= window.innerWidth + 1,
    tabNewVisible: tabNewR.width >= 20 && tabNewR.right <= window.innerWidth + 1,
    pickTitleTruncated: pickTitleEl.scrollWidth > pickTitleEl.clientWidth,
    pickKindVisible: pickKindR.width >= 24 && pickKindR.right <= pickItemR.right + 1,
  };
};

window.__measureEnHeads = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="hosts-page keys-page">' +
      '<header class="hosts-head">' +
        '<div class="page-head hosts-head-inner">' +
          '<h1>Keys</h1>' +
          '<div class="spacer"></div>' +
          '<div class="keys-head-acts">' +
            '<button type="button" class="btn keys-import-btn">' + SVG_SM + '<span class="keys-act-label">Import private key</span></button>' +
            '<button type="button" class="btn btn-primary">' + SVG_SM + 'Generate key</button>' +
          '</div>' +
        '</div>' +
      '</header>' +
    '</main>' +
    '<main class="page" id="users-page">' +
      '<div class="page-head">' +
        '<a class="icon-btn phone-back" href="#">' + SVG_SM + '</a>' +
        '<h1>Users</h1>' +
        '<div class="spacer"></div>' +
        '<button type="button" class="icon-btn">' + SVG_SM + '</button>' +
        '<button type="button" class="hosts-add-btn">' + SVG_SM + '</button>' +
      '</div>' +
    '</main>';
  const keysH1 = document.querySelector('.keys-page h1');
  const keysActs = document.querySelector('.keys-head-acts');
  const usersH1 = document.querySelector('#users-page h1');
  const usersHead = document.querySelector('#users-page .page-head');
  const usersAdd = document.querySelector('#users-page .hosts-add-btn');
  return {
    keysH1Rect: rect(keysH1),
    keysH1Lines: linesOf(keysH1),
    keysActsRect: rect(keysActs),
    usersH1Rect: rect(usersH1),
    usersAddRect: rect(usersAdd),
    usersHeadHeight: Math.round(rect(usersHead).height),
  };
};

window.__measureHostInstallAndRows = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form" id="host-edit-page">' +
      '<div class="field">' +
        '<div class="key-acts" id="install-acts">' +
          '<button type="button" id="h-key-install" class="btn">' + SVG_SM + 'Install public key with password</button>' +
        '</div>' +
      '</div>' +
      '<ul class="hosts-list">' +
        '<li class="hosts-item keys-item">' +
          '<div class="hosts-row-shell keys-row-shell">' +
            '<span class="hosts-row-body">' +
              '<span class="hosts-row-title">production-deploy-key</span>' +
              '<span class="hosts-row-sub keys-row-sub">SHA256:abcdef123456 · 2 hosts</span>' +
              '<span class="hosts-row-meta-sub" id="key-meta-sub">2h ago</span>' +
            '</span>' +
            '<span class="hosts-row-trail keys-row-trail">' +
              '<span class="hosts-row-meta" id="key-meta-trail">2h ago</span>' +
              '<button type="button" class="icon-btn hosts-row-more keys-row-copy" id="key-copy-inline">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn hosts-row-more" id="key-more-btn">' + SVG_SM + '</button>' +
            '</span>' +
          '</div>' +
        '</li>' +
      '</ul>' +
    '</main>';
  const acts = document.getElementById('install-acts');
  const btn = document.getElementById('h-key-install');
  const actsR = rect(acts);
  const btnR = rect(btn);
  const metaSub = document.getElementById('key-meta-sub');
  const metaTrail = document.getElementById('key-meta-trail');
  const copyInline = document.getElementById('key-copy-inline');
  const moreBtn = document.getElementById('key-more-btn');
  return {
    actsWidth: Math.round(actsR.width),
    btnWidth: Math.round(btnR.width),
    btnRight: btnR.right,
    actsRight: actsR.right,
    btnOverflow: btn.scrollWidth > btn.clientWidth + 1,
    metaSubVisible: getComputedStyle(metaSub).display !== 'none',
    metaTrailVisible: getComputedStyle(metaTrail).display !== 'none',
    copyInlineVisible: getComputedStyle(copyInline).display !== 'none',
    moreVisible: getComputedStyle(moreBtn).display !== 'none',
  };
};

window.__measureSubscriptionsEn = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form page-subscriptions">' +
      '<section class="subs-section">' +
        '<div class="subs-list">' +
          '<article class="subs-card" id="sub-card-1">' +
            '<header class="subs-card-head">' +
              '<div class="subs-card-top">' +
                '<div class="subs-id"><span class="subs-icon-box">' + SVG_SM + '</span><span class="subs-provider">Claude Code</span><span class="subs-plan">Max</span></div>' +
                '<div class="subs-card-right">' +
                  '<div class="subs-act">' +
                    '<button type="button" class="icon-btn subs-refresh-btn" disabled>' + SVG_SM + '</button>' +
                  '</div>' +
                  '<button type="button" class="icon-btn subs-hide-btn">' + SVG_SM + '</button>' +
                '</div>' +
              '</div>' +
              '<div class="subs-card-sub">' +
                '<div class="subs-sub-left"><span class="subs-host">dev-1</span><span class="subs-sub-dot">·</span><span class="subs-mode">Manual</span></div>' +
                '<div class="subs-sub-right">' +
                  '<span class="subs-cooldown-tag tnum" id="cd-tag">Wait 4m 12s</span>' +
                  '<span class="subs-head-meta tnum">just now</span>' +
                '</div>' +
              '</div>' +
            '</header>' +
            '<div class="subs-windows">' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">5h</span><span class="subs-win-reset tnum">· resets in 2h 10m</span></span><span class="subs-win-val tnum">42%</span><div class="subs-bar" id="sb1"></div></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">Daily</span><span class="subs-win-reset tnum">· resets in 12h</span></span><span class="subs-win-val tnum">30%</span><div class="subs-bar" id="sb2"></div></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">This week</span><span class="subs-win-reset tnum">· resets in 10h 39m</span></span><span class="subs-win-val tnum">87%</span><div class="subs-bar" id="sb3"></div></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">This month</span><span class="subs-win-reset tnum">· resets in 14d</span></span><span class="subs-win-val tnum">65%</span><div class="subs-bar" id="sb4"></div></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">Credits</span></span><span class="subs-win-val tnum">$12.50</span><div class="subs-bar" id="sb5"></div></div></div>' +
              '<div class="subs-scoped-list">' +
                '<div class="subs-win is-scoped"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-scoped-glyph">↳</span><span class="subs-win-title">Sonnet</span></span><span class="subs-win-val tnum">18%</span><div class="subs-bar is-scoped" id="sb6"></div></div></div>' +
                '<div class="subs-win is-scoped"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-scoped-glyph">↳</span><span class="subs-win-title">Opus 4.5</span></span><span class="subs-win-val tnum">5%</span><div class="subs-bar is-scoped" id="sb7"></div></div></div>' +
              '</div>' +
            '</div>' +
          '</article>' +
          '<article class="subs-card" id="sub-card-2">' +
            '<header class="subs-card-head">' +
              '<div class="subs-card-top">' +
                '<div class="subs-id"><span class="subs-icon-box">' + SVG_SM + '</span><span class="subs-provider">Codex</span><span class="subs-plan">ChatGPT Pro Lite</span></div>' +
                '<div class="subs-card-right"><button type="button" class="icon-btn subs-hide-btn">' + SVG_SM + '</button></div>' +
              '</div>' +
              '<div class="subs-card-sub">' +
                '<div class="subs-sub-left"><span class="subs-host">101</span><span class="subs-sub-dot">·</span><span class="subs-mode">Session logs</span></div>' +
                '<div class="subs-sub-right"><span class="subs-head-meta tnum">2m ago</span></div>' +
              '</div>' +
            '</header>' +
            '<div class="subs-windows">' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name"><span class="subs-win-title">This week</span><span class="subs-win-reset tnum">· resets in 5d 23h</span></span><span class="subs-win-val tnum">14%</span><div class="subs-bar"></div></div></div>' +
            '</div>' +
          '</article>' +
        '</div>' +
      '</section>' +
    '</main>';
  const card = document.getElementById('sub-card-1');
  const cardR = rect(card);
  const cdTag = document.getElementById('cd-tag');
  const cdR = rect(cdTag);
  const labels = [...card.querySelectorAll('.subs-win-row')].map((row) => {
    const el = row.querySelector('.subs-win-name');
    const val = row.querySelector('.subs-win-val');
    const bar = row.querySelector('.subs-bar');
    const r = rect(el);
    const vr = rect(val);
    const br = rect(bar);
    return {
      text: el.textContent,
      width: Math.round(r.width),
      noOverlapBar: (r.bottom <= br.top + 1 || r.top >= br.bottom - 1 || r.right <= br.left + 1 || r.left >= br.right - 1) && r.right <= vr.left + 1,
    };
  });
  const bars = ['sb1', 'sb2', 'sb3', 'sb4', 'sb5', 'sb6', 'sb7'].map((id) => rect(document.getElementById(id)));
  const minLeft = Math.min(...bars.map((b) => b.left));
  const maxLeft = Math.max(...bars.map((b) => b.left));
  const minRight = Math.min(...bars.map((b) => b.right));
  const maxRight = Math.max(...bars.map((b) => b.right));
  const minBarW = Math.min(...bars.map((b) => b.width));
  return {
    labels,
    barDeltaLeft: maxLeft - minLeft,
    barDeltaRight: maxRight - minRight,
    minBarW,
    cdVisible: cdR.width > 20 && cdR.right <= cardR.right + 1 && cdR.bottom <= cardR.bottom + 1,
    cardHeightDelta: Math.abs(rect(card).height - rect(document.getElementById('sub-card-2')).height),
  };
};

window.__measureMediumAndLight = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form" id="form-page"><div class="page-head"><h1>Add host</h1></div>' +
      '<div class="form-actions"><button class="btn">Cancel</button><button class="btn">Test</button><button class="btn btn-primary">Save</button></div>' +
    '</main>' +
    '<div class="settings-group" style="margin:12px;">' +
      '<button type="button" class="setting setting-link setting-nav-row" id="nav-sess">' +
        '<span class="setting-row-ic">' + SVG_SM + '</span>' +
        '<span class="setting-label"><span>Sessions &amp; connections</span></span>' +
        '<span class="setting-nav-summary">Up to 50 sessions/user · 7d idle</span>' +
        '<span class="chev">' + SVG_SM + '</span>' +
      '</button>' +
      '<a class="setting setting-link" id="hint-link" href="#">' +
        '<span class="setting-label"><span>Quick start</span><span class="hint">Install, first setup, and connect a host with clear step-by-step instructions</span></span>' +
        '<span class="chev">' + SVG_SM + '</span>' +
      '</a>' +
    '</div>' +
    '<div class="admin-sys-presets is-wrap" style="padding:12px;">' +
      '<button class="btn preset-chip">+ Bark</button>' +
      '<button class="btn preset-chip">+ 钉钉群机器人</button>' +
      '<button class="btn preset-chip">+ 企业微信群机器人</button>' +
      '<button class="btn preset-chip">+ Slack</button>' +
    '</div>' +
    '<table class="desk-table desk-audit"><thead><tr><th class="desk-col-time">Time</th><th class="desk-col-user">User</th><th class="desk-col-act">Act</th><th class="desk-col-target">Target</th><th>Detail</th><th class="desk-col-ip">IP</th></tr></thead>' +
      '<tbody><tr><td>12:20</td><td>dev</td><td>Sign in</td><td>dev-host</td><td>ok</td><td class="desk-col-ip tnum" id="audit-ip">198.51.100.10</td></tr></tbody></table>' +
    '<table class="desk-table desk-users"><thead><tr><th class="desk-col-user">User</th><th class="desk-col-role">Role</th><th class="desk-col-state">State</th><th class="desk-col-signIn">Sign-in</th><th class="desk-col-sessions">Sessions</th><th class="desk-col-active">Active</th><th class="desk-col-created">Created</th><th class="desk-col-menu"></th></tr></thead>' +
      '<tbody><tr><td>dev</td><td class="desk-col-role" id="user-role">Administrator</td><td>Enabled</td><td>Password</td><td>4</td><td>now</td><td>10-18</td><td></td></tr></tbody></table>';

  const formRect = rect(document.getElementById('form-page'));
  const saveBtn = rect(document.querySelector('#form-page .btn-primary'));
  const navSess = document.getElementById('nav-sess');
  const navLabel = navSess.querySelector('.setting-label');
  const navSum = navSess.querySelector('.setting-nav-summary');
  const hintLink = document.getElementById('hint-link');
  const hintChev = hintLink.querySelector('.chev');
  const chipsWrap = document.querySelector('.admin-sys-presets');
  const chipsWrapR = rect(chipsWrap);
  const chips = [...document.querySelectorAll('.admin-sys-presets > .preset-chip')].map((c) => {
    const r = rect(c);
    return {
      h: Math.round(r.height),
      insideWrap: r.left >= chipsWrapR.left - 1 && r.right <= chipsWrapR.right + 1,
      whiteSpace: getComputedStyle(c).whiteSpace,
    };
  });
  const ipCell = document.getElementById('audit-ip');
  const roleCell = document.getElementById('user-role');
  const navSessR = rect(navSess);
  const navLabelR = rect(navLabel);
  const navSumR = rect(navSum);
  return {
    formLeftMargin: Math.round(formRect.left),
    formRightMargin: Math.round(window.innerWidth - formRect.right),
    saveBtnWidth: Math.round(saveBtn.width),
    navLabelWidth: Math.round(navLabelR.width),
    navLabelBottom: navLabelR.bottom,
    navSumTop: navSumR.top,
    navSumWidth: Math.round(navSumR.width),
    navSumInsideRow: navSumR.right <= navSessR.right + 1,
    hintChevCenterDelta: Math.abs(
      (rect(hintChev).top + rect(hintChev).bottom) / 2 - (rect(hintLink).top + rect(hintLink).bottom) / 2,
    ),
    chips,
    ipColWidth: Math.round(rect(ipCell).width),
    roleColWidth: Math.round(rect(roleCell).width),
  };
};

window.__measureConvoEmptyState = function(lang, variant, narrowSplit) {
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const isZh = lang === 'zh-CN';
  const theme = document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light';
  const actionLabel = isZh ? '切换到终端视图' : 'Switch to terminal view';
  let title = isZh ? '新对话' : 'New conversation';
  let body = isZh ? '在下方输入第一条消息，对话会显示在这里。' : 'Send a message below to start the conversation.';
  let extra = '';
  let pendingHtml = '';
  if (variant === 'unavailable') {
    title = isZh ? '无法显示对话' : 'Conversation unavailable';
    body = isZh
      ? '主机上的 python3 缺少 sqlite3 模块，无法读取 OpenCode 或 Devin 的对话数据库。请安装 python3-sqlite3（例如 Alpine 运行 apk add py3-sqlite3），或切到终端直接看。'
      : 'python3 on this host is missing the sqlite3 module, so OpenCode and Devin conversations cannot be read. Install python3-sqlite3 (for example, apk add py3-sqlite3 on Alpine) or view them in the terminal.';
    extra =
      '<p class="convo-diag-hint">' +
        '<span>' + (isZh ? '诊断原因：python3 缺少 sqlite3 模块' : 'Cause: python3 is missing sqlite3') + '</span>' +
        '<a class="convo-diag-link" href="/hosts/1/diagnostics">' + (isZh ? '查看主机诊断' : 'View host diagnostics') + '</a>' +
      '</p>';
  } else if (variant === 'pending') {
    pendingHtml =
      '<div class="convo-state-pending">' +
        '<div class="convo-user convo-pending"><div class="convo-user-text">' +
          (isZh ? '帮我检查今天的部署状态' : 'Check today’s deployment status') +
        '</div></div>' +
      '</div>';
  }
  const paneStyle = narrowSplit ? 'width:340px;max-width:100%;border-right:1px solid var(--term-line);' : 'width:100%;';
  document.body.innerHTML =
    '<div class="term-root ' + theme + '" style="position:fixed;inset:0;display:flex;flex-direction:column;">' +
      '<div class="convo" style="flex:1;min-height:0;display:flex;flex-direction:column;' + paneStyle + '">' +
        '<header class="convo-bar" style="height:44px;flex:none;display:flex;align-items:center;padding:0 12px;border-bottom:1px solid var(--term-line);">' +
          '<span class="convo-bar-name">AI</span>' +
        '</header>' +
        '<div class="convo-body" style="flex:1;min-height:0;display:flex;flex-direction:column;">' +
          '<div class="convo-scroll-wrap">' +
            '<div class="convo-scroll">' +
              '<div class="convo-col">' +
                '<div class="convo-state' + (pendingHtml ? ' has-pending' : '') + '">' +
                  '<div class="convo-state-body">' +
                    '<div class="convo-state-icon" aria-hidden="true">' +
                      '<span class="agent-icon" style="width:40px;height:40px;--agent-color:#D97757;">' + SVG_SM + '</span>' +
                    '</div>' +
                    '<h2 class="convo-state-title">' + title + '</h2>' +
                    '<p class="convo-state-desc">' + body + '</p>' +
                    extra +
                    '<button type="button" class="btn convo-state-action">' + SVG_SM + '<span>' + actionLabel + '</span></button>' +
                  '</div>' +
                  pendingHtml +
                '</div>' +
              '</div>' +
            '</div>' +
          '</div>' +
          '<div class="convo-dock" style="flex:none;padding:8px 16px 14px;">' +
            '<div class="composer" style="min-height:76px;border:1px solid var(--term-line-strong);border-radius:14px;padding:12px;">' +
              (isZh ? '输入消息…' : 'Message, / commands, @ files') +
            '</div>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';
  const header = document.querySelector('.convo-bar');
  const scroll = document.querySelector('.convo-scroll');
  const col = document.querySelector('.convo-col');
  const stateBody = document.querySelector('.convo-state-body');
  const icon = document.querySelector('.convo-state-icon');
  const action = document.querySelector('.convo-state-action');
  const diagLink = document.querySelector('.convo-diag-link');
  const pendingEl = document.querySelector('.convo-state-pending');
  const dock = document.querySelector('.convo-dock');
  const hr = rect(header);
  const sr = rect(scroll);
  const cr = rect(col);
  const br = rect(stateBody);
  const ir = rect(icon);
  const ar = rect(action);
  const dr = rect(dock);
  const aCs = getComputedStyle(action);
  const aAfter = getComputedStyle(action, '::after');
  const afterTop = parseFloat(aAfter.top) || 0;
  const afterBottom = parseFloat(aAfter.bottom) || 0;
  const afterLeft = parseFloat(aAfter.left) || 0;
  const afterRight = parseFloat(aAfter.right) || 0;
  const hasAfterBox = aAfter.content && aAfter.content !== 'none';
  const hitH = hasAfterBox ? ar.height - afterTop - afterBottom : ar.height;
  const hitW = hasAfterBox ? ar.width - afterLeft - afterRight : ar.width;
  const availTop = hr.bottom;
  const availBottom = dr.top;
  const availH = availBottom - availTop;
  const stateCenterY = (br.top + br.bottom) / 2;
  const availMidY = (availTop + availBottom) / 2;
  return {
    scrollOverflowX: scroll.scrollWidth > scroll.clientWidth + 1,
    bodyInsideScrollX: br.left >= sr.left - 1 && br.right <= sr.right + 1,
    bodyInsideAvailY: br.top >= availTop - 1 && br.bottom <= availBottom + 1,
    horizCenterDelta: Math.abs((br.left + br.right) / 2 - (sr.left + sr.right) / 2),
    topGap: Math.round(br.top - availTop),
    bottomGap: Math.round(availBottom - br.bottom),
    vertOffsetRatio: availH > 0 ? Math.abs(stateCenterY - availMidY) / availH : 1,
    iconW: Math.round(ir.width),
    iconH: Math.round(ir.height),
    actionName: (action.getAttribute('aria-label') || action.textContent || '').trim(),
    actionW: Math.round(ar.width),
    actionH: Math.round(ar.height),
    actionHitW: Math.round(hitW),
    actionHitH: Math.round(hitH),
    actionInsideBody: ar.left >= br.left - 1 && ar.right <= br.right + 1,
    actionBorderW: parseFloat(aCs.borderTopWidth) || 0,
    actionBorderColor: aCs.borderTopColor,
    diagLink: diagLink
      ? {
          visible: rect(diagLink).width > 0 && rect(diagLink).height > 0,
          insideBody: rect(diagLink).left >= br.left - 1 && rect(diagLink).right <= br.right + 1,
          underline: getComputedStyle(diagLink).textDecorationLine.includes('underline'),
        }
      : null,
    pendingBelow: pendingEl
      ? rect(pendingEl).top >= br.bottom - 1 &&
        rect(pendingEl).left >= cr.left - 1 &&
        rect(pendingEl).right <= cr.right + 1
      : null,
  };
};
</script>
</head>
<body></body>
</html>`

  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const cacheBase = join(webDir, 'node_modules', '.cache', 'uipolish-build')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const BUILD_TIMEOUT_MS = 180000
  let buildTimer = null
  let buildOutDir = ''
  try {
    buildOutDir = await Promise.race([
      appDist(),
      new Promise((_, reject) => {
        buildTimer = setTimeout(
          () => reject(new Error(`Timed out building web bundle after ${BUILD_TIMEOUT_MS}ms`)),
          BUILD_TIMEOUT_MS,
        )
      }),
    ])
  } catch (err) {
    removeChromeProfile(chromeUserDataDir)
    await new Promise((resolveClose) => server.close(() => resolveClose()))
    throw err
  } finally {
    if (buildTimer) clearTimeout(buildTimer)
  }

  // Serve the prebuilt static bundle with SPA fallback and the same mocked /api/* routes.
  const appServer = createStaticAppServer(buildOutDir, createMockApiHandler())
  await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
  const appAddr = appServer.address()
  const appBaseUrl = `http://127.0.0.1:${appAddr.port}`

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
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  let chromeStderr = ''
  const appendStderr = (s) => {
    chromeStderr = (chromeStderr + s).slice(-4096)
  }

  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60000)
    proc.stderr.on('data', (chunk) => {
      appendStderr(chunk.toString())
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
  try {
    const cdpPort = new URL(wsUrl).port
    const pageTarget = await waitPageTarget(cdpPort)
    ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (ev) => rej(new Error(`CDP WebSocket failed to open: ${ev?.message ?? 'error'}`)), { once: true })
    })
    let nextId = 1
    let wsClosedReason = null
    const pending = new Map()
    const pageErrors = []
    const rejectAllPending = (reason) => {
      if (!wsClosedReason) wsClosedReason = reason
      for (const { rej } of pending.values()) rej(new Error(reason))
      pending.clear()
    }
    ws.addEventListener('close', (ev) => {
      rejectAllPending(`CDP WebSocket closed (code=${ev.code} reason=${ev.reason || 'none'})`)
    })
    ws.addEventListener('error', (ev) => {
      rejectAllPending(`CDP WebSocket error (${ev?.message ?? 'unknown'})`)
    })
    ws.addEventListener('message', (ev) => {
      let msg
      try {
        msg = JSON.parse(ev.data)
      } catch {
        return
      }
      if (msg.method === 'Runtime.exceptionThrown') {
        const desc = msg.params?.exceptionDetails?.exception?.description || msg.params?.exceptionDetails?.text || 'exception'
        pageErrors.push(String(desc).slice(0, 300))
        if (pageErrors.length > 20) pageErrors.shift()
        return
      }
      if (msg.id && pending.has(msg.id)) {
        const { res, rej } = pending.get(msg.id)
        pending.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message))
        else res(msg.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        if (wsClosedReason || ws.readyState !== WebSocket.OPEN) {
          rej(new Error(`CDP call ${method} failed: ${wsClosedReason ?? 'socket not open'}`))
          return
        }
        const id = nextId++
        pending.set(id, { res, rej })
        try {
          ws.send(JSON.stringify({ id, method, params }))
        } catch (e) {
          pending.delete(id)
          rej(e)
        }
      })
    const evalJson = async (expr) => {
      const r = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const setViewport = async (width, height, touch) => {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: touch ? 2 : 1,
        mobile: touch,
      })
      await cdp('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: touch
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
      await waitViewportReady(evalJson, width, height, { mobile: touch })
    }
    const WARMUP_TIMEOUT_MS = 60000
    const CHECK_TIMEOUT_MS = 30000
    const APP_MOUNTED_EXPR =
      "Boolean(document.querySelector('#root')?.childElementCount > 0 && document.querySelector('.toasts') && document.querySelector('.wb-rail, .agents-phone, .convo, .shell, .page, .dialog'))"

    const waitFor = async (jsCond, label, timeoutMs = CHECK_TIMEOUT_MS) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        try {
          if (await evalJson(`(async () => Boolean(${jsCond}))()`)) return
        } catch {
          // Transient execution-context destruction while a navigation commits; keep polling.
        }
        await new Promise((r) => setTimeout(r, 40))
      }
      const diag = await evalJson(
        `(async () => {
          const toasts = [...document.querySelectorAll('.toasts > .toast, .toasts > .toast-overflow')].map((el) => ({
            id: el.getAttribute('data-toast-id'),
            cls: el.className,
            text: (el.textContent || '').slice(0, 80),
          }));
          const seenReqs = await fetch('/api/_test/seen-corrald-requests').then((r) => r.json()).catch(() => null);
          return {
            href: location.href,
            readyState: document.readyState,
            visibilityState: document.visibilityState,
            cls: document.documentElement.className,
            rootChildren: document.querySelector('#root')?.childElementCount ?? -1,
            toastStack: toasts,
            toastDebug: window.__corralToastDebug?.() ?? null,
            noticesDebug: window.__corralNoticesDebug?.() ?? null,
            seenRequests: seenReqs,
            convoDiag: {
              hasMore: Boolean(document.querySelector('.convo-bar-more')),
              users: document.querySelectorAll('.convo-user').length,
              barText: (document.querySelector('.convo-bar')?.textContent || '').slice(0, 120),
              colHtml: (document.querySelector('.convo-col')?.innerHTML || '').slice(0, 300),
              lsKeys: Object.keys(localStorage),
            },
            openDialogs: [...document.querySelectorAll('[role="dialog"], .dialog')].map((d) => ({
              cls: d.className,
              title: (d.querySelector('h1, h2, .dlg-title, .dialog-title')?.textContent || d.getAttribute('aria-label') || '').trim().slice(0, 120),
            })),
            newAgentDialog: (() => {
              const d = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
              if (!d) return null;
              const submit = d.querySelector('button[type="submit"]');
              return {
                submit: submit ? { disabled: submit.disabled, text: submit.textContent.trim() } : null,
                session: (d.querySelector('#new-agent-session-select')?.textContent || '').trim().slice(0, 80),
                name: d.querySelector('#new-agent-new-session-name')?.value ?? null,
                dir: d.querySelector('#new-agent-dir-input')?.value ?? null,
                errors: [...d.querySelectorAll('[role="alert"], .new-agent-err, .field-error, #new-agent-new-session-err')].map((e) => e.textContent.trim().slice(0, 160)),
              };
            })(),
            filesDialogHtml: (document.querySelector('.files-dialog')?.outerHTML || '').slice(0, 3000),
            html: document.body.innerHTML.slice(0, 500),
          };
        })()`,
      ).catch(() => null)
      throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)}, errors=${JSON.stringify(pageErrors.slice(-5))})`)
    }

    // Navigate to the prebuilt static SPA bundle and wait for React to mount (#root populated).
    const navigateLiveApp = async (path, { warmup = false } = {}) => {
      const url = `${appBaseUrl}${path}`
      const timeoutMs = warmup ? WARMUP_TIMEOUT_MS : CHECK_TIMEOUT_MS
      await cdp('Page.navigate', { url })
      try {
        await waitFor(APP_MOUNTED_EXPR, `app mounted (${path})`, timeoutMs)
        return
      } catch (err) {
        const rootChildren = await evalJson(`document.querySelector('#root')?.childElementCount ?? -1`).catch(() => -1)
        if (rootChildren !== 0) throw err
        console.warn(`[uipolish] #root still empty after navigating to ${path}; retrying navigation once`)
        await cdp('Page.navigate', { url })
        await waitFor(APP_MOUNTED_EXPR, `app mounted retry (${path})`, timeoutMs)
      }
    }

    // In-app SPA navigation reusing the already-mounted React document.
    const spaNavigate = async (path) => {
      await evalJson(`(() => {
        window.history.pushState(null, '', ${JSON.stringify(path)});
        window.dispatchEvent(new PopStateEvent('popstate'));
      })()`)
    }

    await cdp('Page.enable')
    // bringToFront returns before a busy browser has given the page focus.
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
    await cdp('Runtime.enable')
    const cpuThrottle = Number(process.env.CORRAL_TEST_CPU_THROTTLE || '0')
    if (Number.isFinite(cpuThrottle) && cpuThrottle > 1) {
      await cdp('Emulation.setCPUThrottlingRate', { rate: cpuThrottle })
    }
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await waitFor(`typeof window.__measureToastStack === 'function'`, 'harness page ready', CHECK_TIMEOUT_MS)

    const assertStack = (res, ctx, expectedCount, mode) => {
      assert.equal(res.count, expectedCount, `${ctx} renders ${expectedCount} stacked toast(s)`)
      assert.equal(res.anyOverlap, false, `${ctx} no two toast items overlap`)
      if (expectedCount >= 2) {
        assert.ok(res.minGap !== null && res.minGap >= 6, `${ctx} stacked items have >=6px gap (got ${res.minGap})`)
      }
      assert.equal(res.allInsideViewport, true, `${ctx} all items stay inside viewport`)
      assert.equal(res.overlapsToolbar, false, `${ctx} stack must not overlap agents toolbar`)
      assert.equal(res.overlapsConvoBar, false, `${ctx} stack must not overlap chat header`)
      assert.equal(res.overlapsTabbar, false, `${ctx} stack must not overlap mobile tabbar`)
      assert.equal(res.aboveTabbar, true, `${ctx} stack stays strictly above mobile tabbar`)
      assert.equal(Math.round(res.link.height), Math.round(res.action.height), `${ctx} toast link & action heights match`)
      assert.ok(res.msg.width > 0, `${ctx} toast msg has positive width (got ${res.msg.width})`)
      assert.ok(res.msg.left >= res.toast.left - 1 && res.msg.right <= res.toast.right + 1, `${ctx} toast msg stays inside toast box`)
      if (expectedCount >= 2 && res.styleParity) {
        assert.equal(res.styleParity.sameBg, true, `${ctx} notice card & update toast share surface background`)
        assert.equal(res.styleParity.sameRadius, true, `${ctx} notice card & update toast share border radius`)
        assert.equal(res.styleParity.sameShadow, true, `${ctx} notice card & update toast share elevation shadow`)
        assert.equal(res.styleParity.sameActBg, true, `${ctx} notice action & update action share tinted primary background`)
        assert.equal(res.styleParity.sameActColor, true, `${ctx} notice action & update action share accent text color`)
        assert.equal(res.styleParity.sameActHeight, true, `${ctx} notice action & update action share height`)
        assert.equal(res.styleParity.titleInside, true, `${ctx} notice title stays inside card`)
        assert.equal(res.styleParity.bodyInside, true, `${ctx} notice body stays inside card`)
      }
    }

    // ------------------------------------------------------------------------
    // Part 2A: CSS + DOM geometry across light & dark themes (390, 820, 1024, 1440)
    //          including 1, 2, and 3 mixed toast/notice items in both zh-CN and en
    // ------------------------------------------------------------------------
    if (!onlyB3 && !onlyR9 && !onlyListboxScroll) for (const theme of ['light', 'dark']) {
      await evalJson(`window.__setTheme(${JSON.stringify(theme)})`)

      const assertMuxPicker = async (width, height, touch, sheetMode) => {
        await setViewport(width, height, touch)
        for (const lang of ['zh-CN', 'en']) {
          const m = await evalJson(`window.__measureMuxSessionPicker(${JSON.stringify(lang)}, ${JSON.stringify(sheetMode)})`)
          const ctx = `[${theme} ${lang} ${width} mux-picker]`
          assert.ok(m.optCount === 4, `${ctx} renders all 4 session options`)
          assert.equal(m.listInsideViewport, true, `${ctx} dropdown list stays inside viewport (${JSON.stringify(m.listRect)} vs ${m.vw}x${m.vh})`)
          assert.equal(m.listOverflowX, false, `${ctx} dropdown list has no horizontal scroll overflow`)
          assert.ok(m.triggerIconCenterDelta <= 1.5, `${ctx} trigger icon and text vertically centered (delta=${m.triggerIconCenterDelta.toFixed(2)})`)
          assert.ok(m.triggerKindCenterDelta <= 1.5, `${ctx} trigger icon and kind pill vertically centered (delta=${m.triggerKindCenterDelta.toFixed(2)})`)
          assert.equal(m.triggerKindVisible, true, `${ctx} trigger mux type label stays visible`)
          const heights = m.optStats.map((o) => o.height)
          assert.ok(Math.max(...heights) - Math.min(...heights) <= 1, `${ctx} long session names must not wrap/stretch option height (heights=${JSON.stringify(heights)})`)
          for (const [idx, o] of m.optStats.entries()) {
            assert.equal(o.overflowsListX, false, `${ctx} opt[${idx}] stays inside listbox width`)
            assert.ok(o.iconCenterDelta <= 1.5, `${ctx} opt[${idx}] icon and text vertically centered (delta=${o.iconCenterDelta.toFixed(2)})`)
            assert.ok(o.kindCenterDelta <= 1.5, `${ctx} opt[${idx}] icon and mux text vertically centered (delta=${o.kindCenterDelta.toFixed(2)})`)
            assert.ok(o.kindWidth >= 24 && o.kindInsideRow, `${ctx} opt[${idx}] mux type text visible inside row (w=${o.kindWidth})`)
            if (o.isLong) {
              assert.equal(o.mainTextOverflow, 'ellipsis', `${ctx} opt[${idx}] long name uses text-overflow: ellipsis`)
              assert.equal(o.mainOverflow, 'hidden', `${ctx} opt[${idx}] long name hides overflow`)
              assert.ok(o.mainScrollW > o.mainClientW, `${ctx} opt[${idx}] long name actually truncates (${o.mainScrollW} > ${o.mainClientW})`)
            }
          }
          for (const d of m.groupHeads) {
            assert.ok(d <= 1.5, `${ctx} session group header icon & label vertically centered (delta=${d.toFixed(2)})`)
          }
          if (shotsDirArg) {
            await waitGeometryStable(
              evalJson,
              `(() => {
                const el = document.querySelector('.listbox-select-pop, .listbox-select-sheet, .dialog');
                if (!el) return null;
                const r = el.getBoundingClientRect();
                return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) };
              })()`,
              `${ctx} mux-picker screenshot geometry`,
            )
            mkdirSync(shotsDirArg, { recursive: true })
            const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
            writeFileSync(join(shotsDirArg, `mux-${width}-${theme}-${lang}.png`), Buffer.from(data, 'base64'))
          }
        }
      }

      if (onlyMux) {
        await assertMuxPicker(390, 844, true, true)
        await assertMuxPicker(820, 1180, true, false)
        await assertMuxPicker(1440, 900, false, false)
        for (const [w, h, touch] of [[390, 844, true], [820, 1180, true], [1440, 900, false]]) {
          await setViewport(w, h, touch)
          const st = await evalJson(`window.__measureMuxChromeStress('en')`)
          const ctx = `[${theme} ${w} mux-240-stress]`
          assert.equal(st.statusMainTruncated, true, `${ctx} 240-char tmux name truncates in status bar`)
          assert.equal(st.statusIcVisible, true, `${ctx} status bar mux icon stays visible`)
          assert.equal(st.statusKindVisible, true, `${ctx} status bar mux kind text stays visible`)
          assert.equal(st.corraldInsideStatusLeft, true, `${ctx} following Corrald status button stays visible inside status bar`)
          assert.equal(st.tabCloseVisible, true, `${ctx} terminal tab close button stays visible`)
          assert.equal(st.tabNewVisible, true, `${ctx} terminal tab new button stays visible`)
          assert.equal(st.pickTitleTruncated, true, `${ctx} 240-char tmux name truncates in OpenPicker`)
          assert.equal(st.pickKindVisible, true, `${ctx} OpenPicker mux kind text stays visible`)
        }
        continue
      }

      await assertMuxPicker(390, 844, true, true)
      await assertMuxPicker(820, 1180, true, false)
      await assertMuxPicker(1440, 900, false, false)
      for (const [w, h, touch] of [[390, 844, true], [820, 1180, true], [1440, 900, false]]) {
        await setViewport(w, h, touch)
        const st = await evalJson(`window.__measureMuxChromeStress('en')`)
        const ctx = `[${theme} ${w} mux-240-stress]`
        assert.equal(st.statusMainTruncated, true, `${ctx} 240-char tmux name truncates in status bar`)
        assert.equal(st.statusIcVisible, true, `${ctx} status bar mux icon stays visible`)
        assert.equal(st.statusKindVisible, true, `${ctx} status bar mux kind text stays visible`)
        assert.equal(st.corraldInsideStatusLeft, true, `${ctx} following Corrald status button stays visible inside status bar`)
        assert.equal(st.tabCloseVisible, true, `${ctx} terminal tab close button stays visible`)
        assert.equal(st.tabNewVisible, true, `${ctx} terminal tab new button stays visible`)
        assert.equal(st.pickTitleTruncated, true, `${ctx} 240-char tmux name truncates in OpenPicker`)
        assert.equal(st.pickKindVisible, true, `${ctx} OpenPicker mux kind text stays visible`)
      }

      // --- Phone 390x844 (touch) ---
      await setViewport(390, 844, true)
      for (const lang of ['zh-CN', 'en']) {
        for (const mode of ['phone-list', 'page']) {
          for (const count of [1, 2, 3]) {
            const st = await evalJson(`window.__measureToastStack(${JSON.stringify(lang)}, ${JSON.stringify(mode)}, ${count})`)
            assertStack(st, `[${theme} ${lang} 390 ${mode} n=${count}]`, count, mode)
          }
        }

        const tb = await evalJson(`window.__measurePhoneToolbar(${JSON.stringify(lang)})`)
        assert.ok(tb.scrollW <= tb.clientW + 1, `[${theme} ${lang} 390] phone toolbar no horizontal overflow`)
        const top0 = tb.items[0].top
        for (let i = 1; i < tb.items.length; i++) {
          assert.ok(Math.abs(tb.items[i].top - top0) <= 2, `[${theme} ${lang} 390] toolbar item ${i} wrapped onto another row`)
        }
        assert.ok(tb.items[0].width >= 100, `[${theme} ${lang} 390] search input width >= 100 (got ${tb.items[0].width})`)
      }

      const vPhone = await evalJson(`window.__measureVersionGrid(false)`)
      assert.ok(vPhone.versionCardWidth >= vPhone.gridWidth - 2, `[${theme} 390] version card spans full row`)
      assert.equal(vPhone.verInsideCard, true, `[${theme} 390] version text stays inside full-row card`)
      assert.equal(vPhone.cardHeights[1], vPhone.cardHeights[2], `[${theme} 390] row 2 status cards equal height`)
      assert.equal(vPhone.cardHeights[3], vPhone.cardHeights[4], `[${theme} 390] row 3 status cards equal height`)

      const dir = await evalJson(`window.__measureDirInput()`)
      assert.equal(dir.dirInputH, dir.selectH, `[${theme} 390] Directory input height (${dir.dirInputH}) must equal other inputs (${dir.selectH})`)

      const heads = await evalJson(`window.__measureEnHeads()`)
      assert.ok(heads.keysH1Rect.width >= 40, `[${theme} 390 en] Keys h1 must not be crushed`)
      assert.ok(Math.abs(heads.keysH1Rect.top - heads.keysActsRect.top) <= 12, `[${theme} 390 en] Keys head stays on one row`)
      assert.ok(heads.usersH1Rect.width >= 40, `[${theme} 390 en] Users h1 must not be crushed`)
      assert.ok(Math.abs(heads.usersH1Rect.top - heads.usersAddRect.top) <= 16, `[${theme} 390 en] Users page-head keeps title and actions on one row`)

      // A5 (Install public key with password inside its box) & A2/A8 (phone Keys single copy + visible meta-sub)
      const hostRowsPhone = await evalJson(`window.__measureHostInstallAndRows()`)
      assert.equal(hostRowsPhone.btnOverflow, false, `[${theme} 390 en] Install public key with password must not overflow its button box`)
      assert.ok(hostRowsPhone.btnRight <= hostRowsPhone.actsRight + 1, `[${theme} 390 en] Install button stays inside its container`)
      assert.ok(hostRowsPhone.btnWidth >= hostRowsPhone.actsWidth - 2, `[${theme} 390 en] Install button spans full row on phone`)
      assert.equal(hostRowsPhone.metaSubVisible, true, `[${theme} 390] phone row meta-sub is visible & accessible`)
      assert.equal(hostRowsPhone.metaTrailVisible, false, `[${theme} 390] phone row trail meta is hidden (no duplicate)`)
      assert.equal(hostRowsPhone.copyInlineVisible, false, `[${theme} 390] phone Keys hides duplicate inline copy button`)
      assert.equal(hostRowsPhone.moreVisible, true, `[${theme} 390] phone Keys keeps overflow menu button`)

      // A3 & A4: Subscriptions geometry (visible labels, no bar overlap, bars aligned, cooldown inside card)
      const subs390 = await evalJson(`window.__measureSubscriptionsEn()`)
      for (const lbl of subs390.labels) {
        assert.ok(lbl.width > 0, `[${theme} 390 en] subscription label "${lbl.text}" is visible (got ${lbl.width})`)
        assert.equal(lbl.noOverlapBar, true, `[${theme} 390 en] subscription label "${lbl.text}" does not overlap bar`)
      }
      assert.ok(subs390.barDeltaLeft <= 1 && subs390.barDeltaRight <= 1, `[${theme} 390 en] subscription bars align start & end (dL=${subs390.barDeltaLeft}, dR=${subs390.barDeltaRight})`)
      assert.ok(subs390.minBarW >= 220, `[${theme} 390 en] subscription bars keep >= 220px width (got ${subs390.minBarW})`)
      assert.equal(subs390.cdVisible, true, `[${theme} 390 en] cooldown tag visible inside card`)

      const mlPhone = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(mlPhone.navLabelWidth >= 140, `[${theme} 390 en] Sessions & connections label is not crushed (got ${mlPhone.navLabelWidth})`)
      assert.ok(mlPhone.navSumTop >= mlPhone.navLabelBottom - 1, `[${theme} 390 en] nav summary sits cleanly below label`)
      assert.equal(mlPhone.navSumInsideRow, true, `[${theme} 390 en] nav summary stays inside row`)
      assert.ok(mlPhone.hintChevCenterDelta <= 2, `[${theme} 390] setting-link chevron vertically centered`)
      for (const ch of mlPhone.chips) {
        assert.equal(ch.insideWrap, true, `[${theme} 390] webhook preset chip stays inside container`)
        assert.equal(ch.whiteSpace, 'nowrap', `[${theme} 390] webhook preset chip keeps nowrap styling`)
        assert.equal(ch.h, mlPhone.chips[0].h, `[${theme} 390] webhook preset chips have equal height`)
      }

      const assertConvoState = (res, ctx, variant, touch) => {
        assert.equal(res.scrollOverflowX, false, `${ctx} no horizontal overflow`)
        assert.equal(res.bodyInsideScrollX, true, `${ctx} state fits horizontally inside scroll area`)
        assert.equal(res.bodyInsideAvailY, true, `${ctx} state sits strictly between header and composer`)
        assert.ok(res.horizCenterDelta <= 2, `${ctx} state horizontally centered (delta=${res.horizCenterDelta})`)
        assert.ok(res.iconW >= 32 && res.iconH >= 32, `${ctx} icon mark visible (${res.iconW}x${res.iconH})`)
        assert.ok(res.actionName.length > 0 && res.actionName !== 'Terminal' && res.actionName !== '终端', `${ctx} action has self-explanatory accessible name (got "${res.actionName}")`)
        assert.equal(res.actionInsideBody, true, `${ctx} action stays inside state body`)
        assert.ok(res.actionBorderW >= 1 && res.actionBorderColor !== 'rgba(0, 0, 0, 0)', `${ctx} action renders visible outline border`)
        if (touch) {
          assert.ok(res.actionHitW >= 44 && res.actionHitH >= 44, `${ctx} coarse touch hit target >= 44x44 (got ${res.actionHitW}x${res.actionHitH})`)
        }
        if (variant !== 'pending') {
          assert.ok(res.topGap > 24 && res.bottomGap > 24, `${ctx} state optically centered with clear margins (top=${res.topGap}, bottom=${res.bottomGap})`)
          assert.ok(res.vertOffsetRatio <= 0.12, `${ctx} state vertically centered between header and composer (offsetRatio=${res.vertOffsetRatio.toFixed(3)})`)
        } else {
          assert.equal(res.pendingBelow, true, `${ctx} pending messages render below empty state inside column`)
        }
        if (variant === 'unavailable') {
          assert.equal(res.diagLink?.visible, true, `${ctx} diagnostics link visible`)
          assert.equal(res.diagLink?.insideBody, true, `${ctx} diagnostics link fits inside state body`)
          assert.equal(res.diagLink?.underline, true, `${ctx} diagnostics link styled as a link`)
        }
      }
      for (const lang of ['zh-CN', 'en']) {
        for (const variant of ['new', 'unavailable', 'pending']) {
          const cs390 = await evalJson(`window.__measureConvoEmptyState(${JSON.stringify(lang)}, ${JSON.stringify(variant)}, false)`)
          assertConvoState(cs390, `[${theme} ${lang} 390 convo-state ${variant}]`, variant, true)
        }
      }

      // --- Tablet 820x1180 (touch) ---
      await setViewport(820, 1180, true)
      for (const lang of ['zh-CN', 'en']) {
        for (const mode of ['chat', 'page']) {
          for (const count of [1, 2, 3]) {
            const st = await evalJson(`window.__measureToastStack(${JSON.stringify(lang)}, ${JSON.stringify(mode)}, ${count})`)
            assertStack(st, `[${theme} ${lang} 820 ${mode} n=${count}]`, count, mode)
          }
        }
      }
      const vTab = await evalJson(`window.__measureVersionGrid(true)`)
      assert.ok(vTab.versionCardWidth >= vTab.gridWidth - 2, `[${theme} 820] modal version card spans full row`)
      assert.equal(vTab.verInsideCard, true, `[${theme} 820] modal version text stays inside card`)

      // A4: Subscriptions geometry at 820 (2-col grid) & bars aligned
      const subs820 = await evalJson(`window.__measureSubscriptionsEn()`)
      for (const lbl of subs820.labels) {
        assert.ok(lbl.width > 0, `[${theme} 820 en] subscription label "${lbl.text}" is visible (got ${lbl.width})`)
        assert.equal(lbl.noOverlapBar, true, `[${theme} 820 en] subscription label "${lbl.text}" does not overlap bar`)
      }
      assert.ok(subs820.barDeltaLeft <= 1 && subs820.barDeltaRight <= 1, `[${theme} 820 en] subscription bars align start & end`)
      assert.ok(subs820.minBarW >= 220, `[${theme} 820 en] subscription bars keep >= 220px width (got ${subs820.minBarW})`)
      assert.ok(subs820.cardHeightDelta <= 1, `[${theme} 820 en] subscription row cards equal height`)

      // A2/A8 at 820: trail meta + inline copy visible, meta-sub hidden
      const hostRows820 = await evalJson(`window.__measureHostInstallAndRows()`)
      assert.equal(hostRows820.metaSubVisible, false, `[${theme} 820] wide row hides meta-sub (no duplicate)`)
      assert.equal(hostRows820.metaTrailVisible, true, `[${theme} 820] wide row shows trail meta`)
      assert.equal(hostRows820.copyInlineVisible, true, `[${theme} 820] wide Keys shows inline copy button`)

      const mlTab = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(mlTab.saveBtnWidth <= 190, `[${theme} 820] tablet Save button capped (got ${mlTab.saveBtnWidth})`)
      for (const lang of ['zh-CN', 'en']) {
        const cs820 = await evalJson(`window.__measureConvoEmptyState(${JSON.stringify(lang)}, 'new', false)`)
        assertConvoState(cs820, `[${theme} ${lang} 820 convo-state new]`, 'new', true)
      }

      // --- Desktop 1024x768 (mouse) ---
      await setViewport(1024, 768, false)
      for (const lang of ['zh-CN', 'en']) {
        for (const mode of ['chat', 'page']) {
          for (const count of [1, 2, 3]) {
            const st = await evalJson(`window.__measureToastStack(${JSON.stringify(lang)}, ${JSON.stringify(mode)}, ${count})`)
            assertStack(st, `[${theme} ${lang} 1024 ${mode} n=${count}]`, count, mode)
          }
        }
      }
      const ml1024 = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(ml1024.ipColWidth >= 130, `[${theme} 1024] audit IP column keeps >= 130px width (got ${ml1024.ipColWidth})`)
      assert.ok(ml1024.roleColWidth >= 110, `[${theme} 1024] role column keeps >= 110px width (got ${ml1024.roleColWidth})`)

      // --- Desktop 1440x900 (mouse) ---
      await setViewport(1440, 900, false)
      for (const lang of ['zh-CN', 'en']) {
        for (const mode of ['chat', 'page']) {
          for (const count of [1, 2, 3]) {
            const st = await evalJson(`window.__measureToastStack(${JSON.stringify(lang)}, ${JSON.stringify(mode)}, ${count})`)
            assertStack(st, `[${theme} ${lang} 1440 ${mode} n=${count}]`, count, mode)
          }
        }
      }
      const vDesk = await evalJson(`window.__measureVersionGrid(false)`)
      assert.ok(vDesk.versionCardWidth >= vDesk.gridWidth - 2, `[${theme} 1440] desktop version card spans full row`)
      assert.equal(vDesk.verInsideCard, true, `[${theme} 1440] desktop version text stays inside card`)
      const mlDesk = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(Math.abs(mlDesk.formLeftMargin - mlDesk.formRightMargin) <= 2, `[${theme} 1440] page-form centered (${mlDesk.formLeftMargin} vs ${mlDesk.formRightMargin})`)
      assert.ok(mlDesk.ipColWidth >= 130, `[${theme} 1440] audit IP column keeps >= 130px width (got ${mlDesk.ipColWidth})`)
      assert.ok(mlDesk.roleColWidth >= 110, `[${theme} 1440] role column keeps >= 110px width (got ${mlDesk.roleColWidth})`)
      for (const lang of ['zh-CN', 'en']) {
        for (const variant of ['new', 'unavailable', 'pending']) {
          const cs1440 = await evalJson(`window.__measureConvoEmptyState(${JSON.stringify(lang)}, ${JSON.stringify(variant)}, false)`)
          assertConvoState(cs1440, `[${theme} ${lang} 1440 convo-state ${variant}]`, variant, false)
        }
        const csSplit = await evalJson(`window.__measureConvoEmptyState(${JSON.stringify(lang)}, 'new', true)`)
        assertConvoState(csSplit, `[${theme} ${lang} 1440-split convo-state new]`, 'new', false)
      }
    }

    // Live React interactive + Accessibility Tree checks for ListboxSelect & NewAgentDialog
    // (Findings 1, 2, 3, 6, 7, 8, 9 in real Chromium)
    if (!onlyB3 && !onlyR9) {
      const mkLiveSess = (id, hostId, hostName, persistence, muxSession, displayName) => ({
        id,
        host_id: hostId,
        host_name: hostName,
        state: 'running',
        persistence,
        mux_session: muxSession,
        ...(displayName ? { display_name: displayName } : {}),
        created_at: Math.floor(Date.now() / 1000) - 120,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: hostName,
        meta:
          persistence === 'herdr'
            ? {
                t: 'herdr',
                session: muxSession || 'default',
                version: '0.1.0',
                waiting: 0,
                workspaces: [
                  {
                    id: 'ws-' + id,
                    label: 'proj',
                    number: 1,
                    status: 'active',
                    focused: true,
                    agents: [
                      { pane_id: 'p-' + id, agent: 'claude', status: 'idle', title: 'Idle ' + id, since: Date.now() - 5000, cwd: '/srv/' + id },
                    ],
                  },
                ],
              }
            : {
                t: 'tmux',
                session: muxSession,
                session_id: '$1',
                socket_path: '/tmp/tmux-1000/default',
                server_pid: 999,
                workspaces: [
                  {
                    id: 'ws-' + id,
                    label: 'work',
                    number: 1,
                    status: 'active',
                    focused: true,
                    agents: [
                      { pane_id: '%1', agent: 'claude', status: 'idle', title: 'Tmux ' + id, since: Date.now() - 5000, cwd: '/srv/' + id },
                    ],
                  },
                ],
              },
      })

      const pressKey = async (key, code, vk, text) => {
        await cdp('Input.dispatchKeyEvent', {
          type: 'keyDown',
          key,
          code,
          windowsVirtualKeyCode: vk,
          ...(text ? { text, unmodifiedText: text } : {}),
        })
        await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: vk })
      }

      const setLiveSessions = async (list) => {
        const res = await fetch(`${appBaseUrl}/api/_test/set-sessions`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ sessions: list }),
        })
        if (!res.ok) throw new Error(`setLiveSessions failed: ${res.status}`)
      }

      const setLiveHosts = async (list) => {
        const res = await fetch(`${appBaseUrl}/api/_test/set-hosts`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ hosts: list }),
        })
        if (!res.ok) throw new Error(`setLiveHosts failed: ${res.status}`)
      }

      const setSessionOps = async (payload) => {
        const res = await fetch(`${appBaseUrl}/api/_test/session-ops`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        })
        if (!res.ok) throw new Error(`setSessionOps failed: ${res.status}`)
      }

      const getSessionOps = async () => {
        const res = await fetch(`${appBaseUrl}/api/_test/session-ops`)
        if (!res.ok) throw new Error(`getSessionOps failed: ${res.status}`)
        return res.json()
      }

      const getSyncState = async () => {
        const res = await fetch(`${appBaseUrl}/api/_test/sync-state`)
        if (!res.ok) throw new Error(`getSyncState failed: ${res.status}`)
        return res.json()
      }

      const triggerSessionsRefresh = async () => {
        const deadline = Date.now() + CHECK_TIMEOUT_MS
        while (Date.now() < deadline) {
          await evalJson(`document.dispatchEvent(new Event('visibilitychange'))`)
          const st = await getSyncState()
          if (st.servedSessionsGen >= st.sessionsGen) {
            await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
            return
          }
          await new Promise((r) => setTimeout(r, 80))
        }
        throw new Error('Timed out waiting for /api/sessions refresh to serve latest sessionsGen')
      }

      const waitHostsSynced = async () => {
        const deadline = Date.now() + CHECK_TIMEOUT_MS
        while (Date.now() < deadline) {
          const st = await getSyncState()
          if (st.servedHostsGen >= st.hostsGen) {
            await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
            return
          }
          await new Promise((r) => setTimeout(r, 40))
        }
        throw new Error('Timed out waiting for /api/hosts to serve latest hostsGen')
      }

      const focusAndWait = async (id, label) => {
        await evalJson(`document.getElementById(${JSON.stringify(id)})?.focus()`)
        await waitFor(`document.activeElement?.id === ${JSON.stringify(id)}`, label)
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        // Re-assert focus in case a post-mount focus trap effect moved it on the first frame.
        const stillFocused = await evalJson(`document.activeElement?.id === ${JSON.stringify(id)}`)
        if (!stillFocused) {
          await evalJson(`document.getElementById(${JSON.stringify(id)})?.focus()`)
          await waitFor(`document.activeElement?.id === ${JSON.stringify(id)}`, `${label} (refocus)`)
          await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        }
      }

      const openFullNewAgentDialog = async (label) => {
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitFor(`!document.querySelector('.dialog.quick-new') && Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, `${label}: NewAgentDialog opened directly`)
      }

      try {
        await setViewport(1440, 900, false)
        await navigateLiveApp('/agents', { warmup: true })
        await waitFor(`document.querySelector('.convo-side')`, 'mux live: desktop agents loaded')

        // Use hosts without new-mux options for pure existing-session Finding 1/3/8 checks
        const liveNowSec = Math.floor(Date.now() / 1000)
        await setLiveHosts([1, 2, 3, 4].map((hid) => ({
          id: hid,
          name: `h-${hid}`,
          address: `10.0.0.${hid}`,
          port: 22,
          username: 'deploy',
          auth: 'key',
          credential_id: 1,
          host_key_trusted: true,
          last_connected_at: liveNowSec - 600,
          capabilities: { herdr: 'missing', tmux: 'missing' },
        })))

        const sBeta = mkLiveSess('s-beta', 1, 'beta', 'herdr', 'default')
        const sAlpha = mkLiveSess('s-alpha', 2, 'alpha', 'herdr', 'default')
        const sAlpine = mkLiveSess('s-alpine', 3, 'alpine', 'tmux', 'work')
        const sWork = mkLiveSess('s-work', 4, 'workstation', 'tmux', 'alpha')

        await setLiveSessions([sBeta, sAlpha, sAlpine, sWork])
        await triggerSessionsRefresh()
        // Open NewAgentDialog via Quick-New -> More options...
        await openFullNewAgentDialog('mux live')
        await waitFor(
          `(document.getElementById('new-agent-session-select')?.textContent || '').includes('beta')`,
          'mux live: NewAgentDialog ListboxSelect mounted with beta',
        )
        await waitHostsSynced()
        await waitFor(
          `Boolean(document.querySelector('.new-agent-dialog [data-hosts-loaded="1"], .new-agent-draft-pane [data-hosts-loaded="1"]')) && document.getElementById('new-agent-session-select')?.getAttribute('data-option-count') === '4'`,
          'mux live: NewAgentDialog hosts loaded and 4 existing options committed',
        )

        // Finding 7 (desktop): aria-haspopup must be "listbox"
        assert.equal(
          await evalJson(`document.getElementById('new-agent-session-select')?.getAttribute('aria-haspopup')`),
          'listbox',
          '[mux live F7] desktop mouse trigger must declare aria-haspopup="listbox"',
        )

        // Finding 8: Closed Home / End jump to last / first option
        await focusAndWait('new-agent-session-select', 'mux live F8: trigger focused')
        await pressKey('End', 'End', 35)
        await waitFor(`(document.getElementById('new-agent-session-select')?.textContent || '').includes('workstation')`, 'mux live F8: closed End selects last option')
        await pressKey('Home', 'Home', 36)
        await waitFor(`(document.getElementById('new-agent-session-select')?.textContent || '').includes('beta')`, 'mux live F8: closed Home selects first option')

        // Finding 2: Closed rapid multi-char prefix "al" selects "alpha" once (never jumps to "alpine")
        await pressKey('a', 'KeyA', 65, 'a')
        await pressKey('l', 'KeyL', 76, 'l')
        await waitFor(`(document.getElementById('new-agent-session-select')?.textContent || '').includes('alpha')`, 'mux live F2: closed "al" selects alpha')
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        const afterAl = await evalJson(`document.getElementById('new-agent-session-select')?.textContent || ''`)
        assert.ok(afterAl.includes('alpha') && !afterAl.includes('alpine'), `[mux live F2] closed "al" must stay on alpha, not jump to alpine (got "${afterAl}")`)

        // Finding 6 & Finding 9: Open desktop popover -> verify DOM containment (when modal dialog) AND AX tree + separated AX names
        await pressKey('ArrowDown', 'ArrowDown', 40)
        await waitFor(`Boolean(document.querySelector('.listbox-select-pop[role="listbox"]'))`, 'mux live F6: desktop popover opened')
        const modalHostInfo = await evalJson(`(() => {
          const dlg = document.querySelector('.new-agent-dialog[aria-modal="true"]');
          const lb = document.querySelector('.listbox-select-pop[role="listbox"]');
          return { isModal: Boolean(dlg), contained: Boolean(dlg && lb && dlg.contains(lb)), hasLb: Boolean(lb) };
        })()`)
        assert.equal(modalHostInfo.hasLb, true, '[mux live F6] desktop listbox must mount')
        if (modalHostInfo.isModal) {
          assert.equal(modalHostInfo.contained, true, '[mux live F6] desktop listbox must mount inside aria-modal="true" dialog')
        }

        const axRes = await cdp('Accessibility.getFullAXTree', {})
        const axNodes = axRes.nodes || []
        const byId = new Map(axNodes.map((n) => [n.nodeId, n]))
        const lbNode = axNodes.find((n) => n.role?.value === 'listbox')
        assert.ok(lbNode, '[mux live F6] AX tree must expose listbox node')
        if (modalHostInfo.isModal) {
          let curAx = lbNode
          let insideDialogAx = false
          while (curAx?.parentId) {
            const parent = byId.get(curAx.parentId)
            if (parent?.role?.value === 'dialog') {
              insideDialogAx = true
              break
            }
            curAx = parent
          }
          assert.equal(insideDialogAx, true, '[mux live F6] listbox AX node must be a descendant of dialog AX node')
        }

        // Finding 9: AX option name for workstation / alpha / tmux must NOT concatenate host & session
        const optAxNames = axNodes.filter((n) => n.role?.value === 'option').map((n) => n.name?.value || '')
        const workOptAx = optAxNames.find((s) => s.includes('workstation'))
        assert.ok(workOptAx, `[mux live F9] workstation option present in AX tree (${JSON.stringify(optAxNames)})`)
        assert.ok(!workOptAx.includes('workstationalpha'), `[mux live F9] host and session must not concatenate in AX name (got "${workOptAx}")`)
        assert.match(workOptAx, /workstation[,\s]+alpha[,\s]+tmux/, `[mux live F9] AX name cleanly separates host, session, and mux (got "${workOptAx}")`)

        // Round 3 Item 5 (aria-owns): combobox AX value/name must NOT duplicate the selected value while desktop listbox is open
        assert.equal(
          await evalJson(`document.getElementById('new-agent-session-select')?.hasAttribute('aria-owns')`),
          false,
          '[mux live R3-5] trigger button must not set redundant aria-owns when listbox is inside modal DOM',
        )
        const comboNode = axNodes.find((n) => n.role?.value === 'combobox')
        assert.ok(comboNode, '[mux live R3-5] AX tree must expose combobox node')
        const comboText = String(comboNode.value?.value || comboNode.name?.value || '')
        const alphaHits = (comboText.match(/alpha/g) || []).length
        assert.equal(alphaHits, 1, `[mux live R3-5] combobox AX text must expose selected session value once, not twice (got "${comboText}")`)

        // Close popover via Escape without closing NewAgentDialog
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.listbox-select-pop') && Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, 'mux live: Esc closes only popover')

        // Round 3 Item 1: Short viewports (820x390, 1440x600) keep sticky Cancel/Start buttons inside dialog viewport when dropdown opens
        for (const [vw, vh] of [
          [820, 390],
          [1440, 600],
        ]) {
          await setViewport(vw, vh, false)
          await evalJson(`document.getElementById('new-agent-session-select').click()`)
          await waitFor(`Boolean(document.querySelector('.listbox-select-pop[role="listbox"]'))`, `mux live R3-1 ${vw}x${vh}: popover opened`)
          const footerCheck = await waitGeometryStable(
            evalJson,
            `(() => {
              const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
              const actions = dlg?.querySelector('.dialog-actions');
              const pop = document.querySelector('.listbox-select-pop[role="listbox"]');
              if (!dlg || !actions || !pop) return null;
              const btns = [...actions.querySelectorAll('button')];
              const dRect = dlg.getBoundingClientRect();
              const aRect = actions.getBoundingClientRect();
              const pRect = pop.getBoundingClientRect();
              const aStyle = getComputedStyle(actions);
              return {
                isDraftPane: dlg.classList.contains('new-agent-draft-pane') || dlg.classList.contains('is-composer-sheet'),
                sticky: aStyle.position === 'sticky',
                btnCount: btns.length,
                innerHeight: window.innerHeight,
                dlgTop: Math.round(dRect.top),
                dlgBottom: Math.round(dRect.bottom),
                actTop: Math.round(aRect.top),
                actBottom: Math.round(aRect.bottom),
                popTop: Math.round(pRect.top),
                popBottom: Math.round(pRect.bottom),
                actionsInsideDialog: aRect.top >= dRect.top - 1 && aRect.bottom <= dRect.bottom + 1,
                actionsInsideViewport: aRect.top >= 0 && aRect.bottom <= window.innerHeight + 1,
                btnsVisible: btns.every((b) => {
                  const r = b.getBoundingClientRect();
                  return r.height >= 28 && r.top >= dRect.top - 1 && r.bottom <= dRect.bottom + 1 && r.bottom <= window.innerHeight + 1;
                }),
              };
            })()`,
            `mux live R3-1 ${vw}x${vh} dialog footer geometry`,
          )
          assert.equal(footerCheck.sticky, true, `[mux live R3-1 ${vw}x${vh}] dialog-actions stays position:sticky with popover open`)
          assert.ok(footerCheck.btnCount >= (footerCheck.isDraftPane ? 1 : 2), `[mux live R3-1 ${vw}x${vh}] submit action button(s) present`)
          assert.equal(footerCheck.actionsInsideDialog, true, `[mux live R3-1 ${vw}x${vh}] dialog-actions stays within dialog visible rect (${JSON.stringify(footerCheck)})`)
          assert.equal(footerCheck.actionsInsideViewport, true, `[mux live R3-1 ${vw}x${vh}] dialog-actions stays within viewport (${JSON.stringify(footerCheck)})`)
          assert.equal(footerCheck.btnsVisible, true, `[mux live R3-1 ${vw}x${vh}] Cancel/Start buttons remain visible inside dialog (${JSON.stringify(footerCheck)})`)
          await pressKey('Escape', 'Escape', 27)
          await waitFor(`!document.querySelector('.listbox-select-pop')`, `mux live R3-1 ${vw}x${vh}: popover closed`)
        }

        await setViewport(1440, 900, false)

        // Finding 1: Open [sBeta, sAlpha, sAlpine], highlight sAlpha (index 1), remove sBeta -> Enter confirms sAlpha (NOT sAlpine!)
        await setLiveSessions([sBeta, sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await focusAndWait('new-agent-session-select', 'mux live F1: trigger focused')
        await pressKey('Home', 'Home', 36)
        await waitFor(`(document.getElementById('new-agent-session-select')?.textContent || '').includes('beta')`, 'mux live F1: selected beta')
        await pressKey('ArrowDown', 'ArrowDown', 40)
        await waitFor(`Boolean(document.querySelector('.listbox-select-pop'))`, 'mux live F1: opened')
        await pressKey('ArrowDown', 'ArrowDown', 40)
        await waitFor(`(document.querySelector('.listbox-select-opt.is-active')?.textContent || '').includes('alpha')`, 'mux live F1: alpha highlighted')
        await setLiveSessions([sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`document.querySelectorAll('.listbox-select-opt').length === 2`, 'mux live F1: list refreshed to 2 options')
        await pressKey('Enter', 'Enter', 13)
        await waitFor(`!document.querySelector('.listbox-select-pop')`, 'mux live F1: committed via Enter')
        const committedAfterRefresh = await evalJson(`document.getElementById('new-agent-session-select')?.textContent || ''`)
        assert.ok(committedAfterRefresh.includes('alpha') && !committedAfterRefresh.includes('alpine'), `[mux live F1] Enter after list refresh must confirm alpha, not shift to alpine (got "${committedAfterRefresh}")`)

        // Finding 3 (desktop 1440): Selected session disappears leaving 1 sole session -> pick with Enter -> focus stays inside dialog!
        await setLiveSessions([sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`Boolean(document.querySelector('.new-agent-field-err'))`, 'mux live F3 desktop: sessionGone warning visible')
        await evalJson(`document.getElementById('new-agent-session-select').focus()`)
        await pressKey('ArrowDown', 'ArrowDown', 40)
        await waitFor(`Boolean(document.querySelector('.listbox-select-pop'))`, 'mux live F3 desktop: opened sole option')
        await pressKey('Enter', 'Enter', 13)
        await waitFor(`Boolean(document.querySelector('.new-agent-session-static'))`, 'mux live F3 desktop: replaced with static session box')
        await new Promise((r) => setTimeout(r, 50))
        const focusInsideDesk = await evalJson(`(() => {
          const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
          const ae = document.activeElement;
          return { inside: Boolean(dlg && ae && dlg.contains(ae)), tag: ae?.tagName || '', cls: ae?.className || '' };
        })()`)
        assert.equal(focusInsideDesk.inside, true, `[mux live F3 desktop] focus must stay inside NewAgentDialog after sole session selected (${JSON.stringify(focusInsideDesk)})`)

        // Round 3 Item 2: Opening RemoteDirPickerDialog and refreshing sessions down to 1 must NOT steal focus from the directory picker
        await setLiveSessions([sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await waitFor(
          `Boolean(document.getElementById('new-agent-session-select')) && Boolean(document.querySelector('.new-agent-dir-browse:not(:disabled)'))`,
          'mux live R3-2: session picker restored with 2 sessions and Browse enabled',
        )
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        await evalJson(`document.querySelector('.new-agent-dir-browse:not(:disabled)').click()`)
        await waitFor(`Boolean(document.querySelector('.dir-picker-dialog'))`, 'mux live R3-2: RemoteDirPickerDialog mounted')
        await waitFor(
          `Boolean(document.querySelector('.dir-picker-list:not(.is-loading)')) && document.querySelectorAll('.dir-picker-row').length >= 1 && Boolean(document.querySelector('.dir-picker-dialog')?.contains(document.activeElement))`,
          'mux live R3-2: RemoteDirPickerDialog opened with entries and focus',
        )
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        // Drop sAlpha so only sAlpine (currently selected) remains -> NewAgentDialog replaces ListboxSelect with static label in background
        await setLiveSessions([sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`Boolean(document.querySelector('.new-agent-session-static'))`, 'mux live R3-2: background session picker collapsed to static label')
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        const dirPickerAfterRefresh = await evalJson(`(() => {
          const dp = document.querySelector('.dir-picker-dialog');
          const ae = document.activeElement;
          return {
            open: Boolean(dp),
            focusInsideDirPicker: Boolean(dp && ae && dp.contains(ae)),
            activeTag: ae?.tagName || '',
            activeCls: ae?.className || '',
          };
        })()`)
        assert.equal(dirPickerAfterRefresh.open, true, '[mux live R3-2] RemoteDirPickerDialog stays open after background session refresh')
        assert.equal(
          dirPickerAfterRefresh.focusInsideDirPicker,
          true,
          `[mux live R3-2] background session refresh must NOT steal focus from RemoteDirPickerDialog (${JSON.stringify(dirPickerAfterRefresh)})`,
        )
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.dir-picker-dialog')`, 'mux live R3-2: closed RemoteDirPickerDialog')

        // Also verify when focus IS on the session picker itself and a background refresh drops other sessions, focus still recovers cleanly to static label
        await setLiveSessions([sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`Boolean(document.getElementById('new-agent-session-select'))`, 'mux live R3-2b: session picker restored')
        await focusAndWait('new-agent-session-select', 'mux live R3-2b: session picker focused')
        await setLiveSessions([sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`Boolean(document.querySelector('.new-agent-session-static'))`, 'mux live R3-2b: collapsed to static while picker focused')
        await waitFor(
          `document.activeElement === document.querySelector('.new-agent-session-static')`,
          'mux live R3-2b: focus recovered to static label',
        )
        const recoveredToStatic = await evalJson(`(() => {
          const st = document.querySelector('.new-agent-session-static');
          return Boolean(st && document.activeElement === st);
        })()`)
        assert.equal(recoveredToStatic, true, '[mux live R3-2b] when session picker itself held focus, refresh recovers focus to static label')

        // Close dialog, test Round 3 Item 5 (510 <-> 530 resize breakpoint) on mouse narrow viewport
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'mux live: closed desktop dialog')

        await setViewport(510, 700, false)
        await setLiveSessions([sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await openFullNewAgentDialog('mux live R3-5 510px')
        await waitFor(`document.getElementById('new-agent-session-select')?.getAttribute('aria-haspopup') === 'dialog'`, 'mux live R3-5: 510px closed reports dialog')
        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await waitFor(`Boolean(document.querySelector('.listbox-select-sheet[role="dialog"]'))`, 'mux live R3-5: 510px opened sheet dialog')
        await setViewport(530, 700, false)
        const afterWiden = await evalJson(`(() => {
          const trig = document.getElementById('new-agent-session-select');
          const ctrl = document.getElementById(trig?.getAttribute('aria-controls') || '');
          return {
            hasPopup: trig?.getAttribute('aria-haspopup'),
            ctrlRole: ctrl?.getAttribute('role'),
          };
        })()`)
        assert.equal(afterWiden.hasPopup, 'dialog', `[mux live R3-5] widening 510->530 while sheet open keeps aria-haspopup="dialog" (${JSON.stringify(afterWiden)})`)
        assert.equal(afterWiden.ctrlRole, 'dialog', '[mux live R3-5] controlled popup remains role="dialog"')
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.listbox-select-sheet')`, 'mux live R3-5: sheet closed at 530px')
        await waitFor(`document.getElementById('new-agent-session-select')?.getAttribute('aria-haspopup') === 'listbox'`, 'mux live R3-5: closed at 530px switches to listbox')

        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await waitFor(`Boolean(document.querySelector('.listbox-select-pop[role="listbox"]'))`, 'mux live R3-5: 530px opened desktop listbox')
        await setViewport(510, 700, false)
        const afterNarrow = await evalJson(`(() => {
          const trig = document.getElementById('new-agent-session-select');
          const ctrl = document.getElementById(trig?.getAttribute('aria-controls') || '');
          return {
            hasPopup: trig?.getAttribute('aria-haspopup'),
            ctrlRole: ctrl?.getAttribute('role'),
          };
        })()`)
        assert.equal(afterNarrow.hasPopup, 'listbox', `[mux live R3-5] narrowing 530->510 while popover open keeps aria-haspopup="listbox" (${JSON.stringify(afterNarrow)})`)
        assert.equal(afterNarrow.ctrlRole, 'listbox', '[mux live R3-5] controlled popup remains role="listbox"')
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.listbox-select-pop')`, 'mux live R3-5: popover closed at 510px')
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'mux live R3-5: closed 510px dialog')

        // Test Finding 7, Round 3 Item 1 (390x700 touch), & Finding 3 on touch bottom sheet
        await setViewport(390, 700, true)
        await setLiveSessions([sAlpha, sAlpine])
        await triggerSessionsRefresh()
        await openFullNewAgentDialog('mux live F7 touch')
        await waitFor(`Boolean(document.getElementById('new-agent-session-select'))`, 'mux live F7 touch: dialog opened on 390x700')
        assert.equal(
          await evalJson(`document.getElementById('new-agent-session-select')?.getAttribute('aria-haspopup')`),
          'dialog',
          '[mux live F7 touch] coarse/narrow trigger must declare aria-haspopup="dialog"',
        )
        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await waitFor(`Boolean(document.querySelector('.listbox-select-sheet [role="listbox"]'))`, 'mux live F7 touch: bottom sheet opened')

        // Round 3 Item 1 (390x700 touch): both underlying dialog footer buttons and sheet Cancel remain inside their dialogs & viewport
        const touchFooterCheck = await waitGeometryStable(
          evalJson,
          `(() => {
            const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
            const actions = dlg?.querySelector('.dialog-actions');
            const sheet = document.querySelector('.listbox-select-sheet');
            const cancelBtn = sheet?.querySelector('button.btn-block');
            if (!dlg || !actions || !sheet || !cancelBtn) return null;
            const dRect = dlg.getBoundingClientRect();
            const aRect = actions.getBoundingClientRect();
            const btns = [...actions.querySelectorAll('button')];
            const sRect = sheet.getBoundingClientRect();
            const cRect = cancelBtn.getBoundingClientRect();
            const isDraftSheet = dlg.classList.contains('new-agent-draft-pane') || dlg.classList.contains('is-composer-sheet');
            return {
              innerHeight: window.innerHeight,
              dlgTop: Math.round(dRect.top),
              dlgBottom: Math.round(dRect.bottom),
              actTop: Math.round(aRect.top),
              actBottom: Math.round(aRect.bottom),
              sheetTop: Math.round(sRect.top),
              sheetBottom: Math.round(sRect.bottom),
              cancelTop: Math.round(cRect.top),
              cancelBottom: Math.round(cRect.bottom),
              dlgBtnsVisible: btns.length >= (isDraftSheet ? 1 : 2) && btns.every((b) => {
                const r = b.getBoundingClientRect();
                return r.height >= 28 && r.top >= dRect.top - 1 && r.bottom <= dRect.bottom + 1 && r.bottom <= window.innerHeight + 1;
              }),
              actionsInsideDialog: aRect.top >= dRect.top - 1 && aRect.bottom <= dRect.bottom + 1,
              sheetCancelVisible: cRect.height >= 28 && cRect.top >= sRect.top - 1 && cRect.bottom <= sRect.bottom + 1 && cRect.bottom <= window.innerHeight + 1,
            };
          })()`,
          'mux live R3-1 390x700 touch dialog & sheet geometry',
        )
        assert.equal(touchFooterCheck.actionsInsideDialog, true, `[mux live R3-1 390x700] dialog footer stays inside dialog (${JSON.stringify(touchFooterCheck)})`)
        assert.equal(touchFooterCheck.dlgBtnsVisible, true, `[mux live R3-1 390x700] Cancel/Start buttons stay inside dialog viewport (${JSON.stringify(touchFooterCheck)})`)
        assert.equal(touchFooterCheck.sheetCancelVisible, true, `[mux live R3-1 390x700] sheet Cancel button stays visible (${JSON.stringify(touchFooterCheck)})`)
        await pressKey('Tab', 'Tab', 9)
        await new Promise((r) => setTimeout(r, 50))
        const afterTab1 = await evalJson(`(() => {
          const sheet = document.querySelector('.listbox-select-sheet');
          const ae = document.activeElement;
          return { sheetOpen: Boolean(sheet), isCancel: Boolean(sheet && ae && ae.tagName === 'BUTTON' && sheet.contains(ae)), text: ae?.textContent?.trim() || '' };
        })()`)
        assert.equal(afterTab1.sheetOpen, true, '[mux live F7 touch] Tab must not close bottom sheet')
        assert.equal(afterTab1.isCancel, true, `[mux live F7 touch] Tab must move focus to Cancel button (${JSON.stringify(afterTab1)})`)
        await pressKey('Tab', 'Tab', 9)
        await new Promise((r) => setTimeout(r, 50))
        const afterTab2 = await evalJson(`document.activeElement?.getAttribute('role') || ''`)
        assert.equal(afterTab2, 'listbox', `[mux live F7 touch] second Tab wraps focus back to listbox (got "${afterTab2}")`)
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.listbox-select-sheet')`, 'mux live F7 touch: closed sheet')

        // Finding 3 (touch 390): sole session picked in sheet -> focus stays inside NewAgentDialog
        await setLiveSessions([sAlpine])
        await triggerSessionsRefresh()
        await waitFor(`Boolean(document.querySelector('.new-agent-field-err'))`, 'mux live F3 touch: sessionGone warning visible')
        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await waitFor(`Boolean(document.querySelector('.listbox-select-sheet [role="listbox"]'))`, 'mux live F3 touch: sheet opened')
        await pressKey('Enter', 'Enter', 13)
        await waitFor(`Boolean(document.querySelector('.new-agent-session-static'))`, 'mux live F3 touch: replaced with static session box')
        await new Promise((r) => setTimeout(r, 50))
        const focusInsideTouch = await evalJson(`(() => {
          const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
          const ae = document.activeElement;
          return { inside: Boolean(dlg && ae && dlg.contains(ae)), tag: ae?.tagName || '', cls: ae?.className || '' };
        })()`)
        assert.equal(focusInsideTouch.inside, true, `[mux live F3 touch] focus must stay inside NewAgentDialog after sole session selected in sheet (${JSON.stringify(focusInsideTouch)})`)
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'mux live: closed touch dialog')

        // Round 3 Item 3 (live sidebar fold migration): legacy saved display-text fold ID keeps group collapsed after upgrade and migrates to canonical key
        await setViewport(1440, 900, false)
        await setLiveSessions([sBeta, sAlpha])
        await evalJson(`(() => {
          for (const pk of ['corral.prefs.1', 'corral.prefs.last']) {
            const prefs = JSON.parse(localStorage.getItem(pk) || '{}');
            prefs.sidebarGroup = 'session';
            localStorage.setItem(pk, JSON.stringify(prefs));
          }
          const legacyFold = JSON.stringify(['sess:beta · herdr', 'sess:offline-host · kept']);
          localStorage.setItem('corral.u.1.convo.sideFold', legacyFold);
          localStorage.setItem('corral.convo.sideFold', legacyFold);
        })()`)
        await navigateLiveApp('/agents', { warmup: false })
        await waitFor(`Boolean(document.querySelector('.convo-side'))`, 'mux live R3-3: side mounted')
        await evalJson(`window.dispatchEvent(new Event('corral-open-picker'))`)
        await waitFor(`Boolean(document.querySelector('.convo-list-group[data-group="sess:1|herdr|"]'))`, 'mux live R3-3: session groups rendered')
        const foldMigrated = await evalJson(`(() => {
          const grp = document.querySelector('.convo-list-group[data-group="sess:1|herdr|"]');
          const head = grp?.querySelector('.convo-list-head');
          const rows = grp?.querySelectorAll('.convo-list-row').length ?? -1;
          const stored = JSON.parse(localStorage.getItem('corral.u.1.convo.sideFold') || '[]');
          return {
            expanded: head?.getAttribute('aria-expanded'),
            rows,
            stored,
          };
        })()`)
        assert.equal(foldMigrated.expanded, 'false', `[mux live R3-3] legacy folded session group must remain collapsed after upgrade (${JSON.stringify(foldMigrated)})`)
        assert.equal(foldMigrated.rows, 0, '[mux live R3-3] collapsed session group hides its rows')
        assert.ok(Array.isArray(foldMigrated.stored) && foldMigrated.stored.includes('sess:1|herdr|'), `[mux live R3-3] legacy fold ID migrated to canonical ID (${JSON.stringify(foldMigrated.stored)})`)
        assert.ok(foldMigrated.stored.includes('sess:offline-host · kept'), '[mux live R3-3] unrelated saved fold IDs preserved')
        assert.ok(!foldMigrated.stored.includes('sess:beta · herdr'), '[mux live R3-3] old display-text fold ID removed after migration')
        // Clicking header expands cleanly
        await evalJson(`document.querySelector('.convo-list-group[data-group="sess:1|herdr|"] .convo-list-head').click()`)
        await waitFor(`document.querySelector('.convo-list-group[data-group="sess:1|herdr|"] .convo-list-head')?.getAttribute('aria-expanded') === 'true'`, 'mux live R3-3: clicking migrated header expands group')
        await pressKey('Escape', 'Escape', 27)
        await waitFor(`!document.querySelector('.convo-picker')`, 'mux live R3-3: picker closed')
        // Restore sidebarGroup to default so subsequent checks aren't affected
        await evalJson(`(() => {
          for (const pk of ['corral.prefs.1', 'corral.prefs.last']) {
            const prefs = JSON.parse(localStorage.getItem(pk) || '{}');
            prefs.sidebarGroup = 'status';
            localStorage.setItem(pk, JSON.stringify(prefs));
          }
          localStorage.removeItem('corral.u.1.convo.sideFold');
          localStorage.removeItem('corral.convo.sideFold');
        })()`)

        // --- E2E: Hosts unified badges, statusbar single badge, and NewAgent inline session creation ---
        {
          const hostBoth = {
            id: 101,
            name: 'dev-host',
            address: '10.0.0.10',
            port: 22,
            username: 'dev',
            auth: 'key',
            credential_id: 1,
            host_key_trusted: true,
            last_connected_at: liveNowSec - 300,
            capabilities: {
              herdr: 'installed',
              tmux: 'installed',
              agents: { claude: 'installed', codex: 'installed', opencode: 'missing', agy: 'missing', devin: 'missing' },
            },
          }
          const hostTmuxOnly = {
            id: 102,
            name: 'gpu-tmux',
            address: '10.0.0.11',
            port: 22,
            username: 'dev',
            auth: 'key',
            credential_id: 1,
            host_key_trusted: true,
            last_connected_at: liveNowSec - 400,
            capabilities: {
              herdr: 'missing',
              tmux: 'installed',
              agents: { claude: 'installed', codex: 'installed', opencode: 'missing', agy: 'missing', devin: 'missing' },
            },
          }
          const hDef = mkLiveSess('sh-def', 101, 'dev-host', 'herdr', 'default')
          const hNum = mkLiveSess('sh-num', 101, 'dev-host', 'herdr', '3')
          const hRaw = mkLiveSess('sh-raw', 101, 'dev-host', 'herdr', 'corral-dev-3')
          const hNamed = mkLiveSess('sh-named', 101, 'dev-host', 'herdr', 'demo', 'Demo Services')
          const tWork = mkLiveSess('st-work', 102, 'gpu-tmux', 'tmux', 'work')
          const tDef = mkLiveSess('st-def', 102, 'gpu-tmux', 'tmux', 'default')

          await setLiveHosts([hostBoth, hostTmuxOnly])
          await setLiveSessions([hDef, hNum, hRaw, hNamed, tWork, tDef])

          // 1) Hosts page Running list: unified titles + single trailing MuxBadge on all 6 mux rows, zero leading inline herdr icons
          await navigateLiveApp('/hosts', { warmup: false })
          await waitFor(`document.querySelectorAll('.hosts-row-title').length >= 6`, 'hostsess E2E: Hosts running list rendered')
          const hostsCheck = await evalJson(`(() => {
            const runningSection = document.querySelectorAll('.hosts-section')[0] || document;
            const wraps = [...runningSection.querySelectorAll('.hosts-row-title-wrap')];
            return wraps.map((w) => ({
              title: w.querySelector('.hosts-row-title')?.textContent?.trim() || '',
              badges: w.querySelectorAll('.mux-badge').length,
              badgeText: w.querySelector('.mux-badge .mux-badge-text')?.textContent?.trim() || '',
              badgeSvgs: w.querySelectorAll('.mux-badge svg').length,
              leadingMuxIcons: w.querySelectorAll(':scope > svg.mux-icon').length,
            }));
          })()`)
          const byTitle = (a, b) => a[0].localeCompare(b[0])
          assert.deepEqual(
            hostsCheck.map((r) => [r.title, r.badgeText, r.badges, r.badgeSvgs, r.leadingMuxIcons]).sort(byTitle),
            [
              ['Default session', 'herdr', 1, 1, 0],
              ['Session 3', 'herdr', 1, 1, 0],
              ['corral-dev-3', 'herdr', 1, 1, 0],
              ['Demo Services', 'herdr', 1, 1, 0],
              ['work', 'tmux', 1, 1, 0],
              ['default', 'tmux', 1, 1, 0],
            ].sort(byTitle),
            `[hostsess E2E] Hosts running rows must show unified names and single trailing MuxBadge (${JSON.stringify(hostsCheck)})`,
          )

          // 2) AgentsChat bottom status bar: single trailing MuxBadge (zero duplicate leading MuxIcon)
          await navigateLiveApp('/agents', { warmup: false })
          await evalJson(`(() => {
            const tabs = [...document.querySelectorAll('.wb-view-switch [role="tab"]')];
            const treeTab = tabs[1];
            if (treeTab && treeTab.getAttribute('aria-selected') !== 'true') treeTab.click();
          })()`)
          await waitFor(`document.querySelectorAll('.wb-tree-session-main, .wb-inbox-card, .convo-list-row').length >= 1`, 'hostsess E2E: Agents list rendered')
          await evalJson(`document.querySelector('.wb-tree-session-main, .wb-inbox-card, .convo-list-row')?.click()`)
          await waitFor(`Boolean(document.querySelector('.wb-status-session'))`, 'hostsess E2E: Agents status bar rendered')
          const statusBarCheck = await evalJson(`(() => {
            const el = document.querySelector('.wb-status-session');
            return {
              muxIconsTotal: el?.querySelectorAll('svg.mux-icon').length ?? -1,
              badgeCount: el?.querySelectorAll('.wb-status-session-kind').length ?? -1,
              badgeSvgs: el?.querySelectorAll('.wb-status-session-kind svg.mux-icon').length ?? -1,
              hasDot: Boolean(el?.querySelector('.wb-status-mark, .wb-dot, [data-mark]')) || el?.className.includes('wb-status-item'),
            };
          })()`)
          assert.equal(statusBarCheck.muxIconsTotal, 1, `[hostsess R2] status bar must render exactly 1 mux icon (inside trailing MuxBadge), got ${JSON.stringify(statusBarCheck)}`)
          assert.equal(statusBarCheck.badgeCount, 1, '[hostsess R2] status bar renders 1 trailing MuxBadge')
          assert.equal(statusBarCheck.badgeSvgs, 1, '[hostsess R2] status bar mux icon lives inside trailing MuxBadge')

          // 3) NewAgentDialog: real mouse click after focused long-path directory input must keep dropdown open >= 500ms,
          //    unrelated sidebar scroll must not close it, then create new herdr session -> validate -> submit
          await setSessionOps({ reset: true, behavior: { mode: 'ok', delayMs: 0 } })
          await triggerSessionsRefresh()
          await cdp('Page.bringToFront')
          await openFullNewAgentDialog('hostsess E2E')
          await waitFor(`Boolean(document.getElementById('new-agent-session-select')) && Boolean(document.getElementById('new-agent-dir-input'))`, 'hostsess E2E: NewAgentDialog opened')
          await waitHostsSynced()
          await waitFor(
            `Boolean(document.querySelector('.new-agent-dialog [data-hosts-loaded="1"], .new-agent-draft-pane [data-hosts-loaded="1"]')) && Number(document.getElementById('new-agent-session-select')?.getAttribute('data-option-count') || '0') >= 8`,
            'hostsess E2E: NewAgentDialog synced 6 sessions + host capabilities',
          )
          await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
          const longDirPath = '/home/dev/projects/corral-very-long-workspace-directory-name/packages/web/src/components/terminal'
          const dirScrollPrep = await evalJson(`(async () => {
            const inp = document.getElementById('new-agent-dir-input');
            const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
            setter.call(inp, ${JSON.stringify(longDirPath)});
            inp.dispatchEvent(new Event('input', { bubbles: true }));
            inp.focus();
            inp.setSelectionRange(inp.value.length, inp.value.length);
            inp.scrollLeft = inp.scrollWidth;
            await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
            window.__naDirScrollCount = 0;
            const onS = (e) => { if (e.target === inp) window.__naDirScrollCount++; };
            window.__naDirScrollHandler && window.removeEventListener('scroll', window.__naDirScrollHandler, true);
            window.__naDirScrollHandler = onS;
            window.addEventListener('scroll', onS, true);
            return {
              focused: document.activeElement === inp,
              hasFocus: document.hasFocus(),
              scrollLeft: inp.scrollLeft,
              scrollWidth: inp.scrollWidth,
              clientWidth: inp.clientWidth,
            };
          })()`)
          assert.equal(dirScrollPrep.hasFocus, true, '[listboxscroll E2E] page must have focus after Page.bringToFront')
          assert.equal(dirScrollPrep.focused, true, '[listboxscroll E2E] directory input must be focused')
          assert.ok(dirScrollPrep.scrollLeft > 20, `[listboxscroll E2E] long dir input must be horizontally scrolled (${JSON.stringify(dirScrollPrep)})`)
          const trigPt = await evalJson(`(() => {
            const r = document.getElementById('new-agent-session-select').getBoundingClientRect();
            return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
          })()`)
          await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: trigPt.x, y: trigPt.y })
          await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x: trigPt.x, y: trigPt.y, button: 'left', clickCount: 1 })
          await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x: trigPt.x, y: trigPt.y, button: 'left', clickCount: 1 })
          await new Promise((r) => setTimeout(r, 550))
          const afterRealClick = await evalJson(`({
            popOpen: Boolean(document.querySelector('.listbox-select-pop')),
            expanded: document.getElementById('new-agent-session-select')?.getAttribute('aria-expanded'),
            dirScrollCount: window.__naDirScrollCount,
            dirScrollLeft: document.getElementById('new-agent-dir-input')?.scrollLeft,
          })`)
          assert.ok(afterRealClick.dirScrollCount >= 1, `[listboxscroll E2E] directory input blur must fire scroll event (${JSON.stringify(afterRealClick)})`)
          assert.equal(afterRealClick.popOpen, true, `[listboxscroll E2E] session dropdown must stay open >= 500ms after real mouse click (${JSON.stringify(afterRealClick)})`)
          assert.equal(afterRealClick.expanded, 'true', '[listboxscroll E2E] trigger aria-expanded stays true')
          // (The "new session" choices come with the host list, which may arrive after the dropdown opened.)
          await waitFor(`document.querySelectorAll('.listbox-select-opt').length >= 8`, '[listboxscroll E2E] dropdown shows 6 existing + 2 new options')

          // Background unrelated container scroll (sidebar list) must NOT close the open dropdown
          await evalJson(`(() => {
            const side = document.querySelector('.convo-side > .convo-list-groups');
            if (side) side.dispatchEvent(new Event('scroll'));
          })()`)
          await new Promise((r) => setTimeout(r, 80))
          assert.equal(await evalJson(`Boolean(document.querySelector('.listbox-select-pop'))`), true, '[listboxscroll E2E] unrelated sidebar scroll must not close dropdown')

          if (onlyListboxScroll && shotsDirArg) {
            await pressKey('Escape', 'Escape', 27)
            await waitFor(`!document.querySelector('.listbox-select-pop')`, 'listboxscroll shots: closed initial dropdown')
            mkdirSync(shotsDirArg, { recursive: true })
            for (const theme of ['light', 'dark']) {
              for (const lang of ['zh-CN', 'en']) {
                await evalJson(`(async () => {
                  await fetch('/api/_test/set-role', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ theme: ${JSON.stringify(theme)}, lang: ${JSON.stringify(lang)} }),
                  });
                })()`)
                for (const [w, h, touch] of [[1440, 900, false], [820, 1180, false], [390, 844, true]]) {
                  await setViewport(w, h, touch)
                  await evalJson(`(() => { localStorage.removeItem('corral.prefs.1'); localStorage.removeItem('corral.prefs.last'); localStorage.setItem('corral.theme', ${JSON.stringify(theme)}); })()`)
                  await navigateLiveApp(`/agents?shot=${w}-${theme}-${lang}`, { warmup: false })
                  await waitFor(`Boolean(document.querySelector('.agents-chat'))`, `listboxscroll shot ${w} ${theme} ${lang}: agents ready`)
                  const appliedTheme = await evalJson(`document.documentElement.getAttribute('data-theme')`)
                  assert.equal(appliedTheme, theme, `[listboxscroll shot ${w} ${theme} ${lang}] document data-theme must match ${theme} (got ${appliedTheme})`)
                  await cdp('Page.bringToFront')
                  await openFullNewAgentDialog(`listboxscroll shot ${w} ${theme} ${lang}`)
                  await waitFor(`Boolean(document.getElementById('new-agent-session-select')) && Boolean(document.getElementById('new-agent-dir-input'))`, `listboxscroll shot ${w} ${theme} ${lang}: dialog open`)
                  await waitGeometryStable(
                    evalJson,
                    `(() => {
                      const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
                      if (!dlg) return null;
                      const r = dlg.getBoundingClientRect();
                      return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) };
                    })()`,
                    `listboxscroll shot ${w} ${theme} ${lang} dialog geometry`,
                  )
                  await evalJson(`(async () => {
                    const inp = document.getElementById('new-agent-dir-input');
                    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
                    setter.call(inp, ${JSON.stringify(longDirPath)});
                    inp.dispatchEvent(new Event('input', { bubbles: true }));
                    inp.focus();
                    inp.setSelectionRange(inp.value.length, inp.value.length);
                    inp.scrollLeft = inp.scrollWidth;
                    await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
                  })()`)
                  const pt = await evalJson(`(() => {
                    const el = document.getElementById('new-agent-session-select');
                    el.scrollIntoView({ block: 'center' });
                    const r = el.getBoundingClientRect();
                    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
                  })()`)
                  await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: pt.x, y: pt.y })
                  await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x: pt.x, y: pt.y, button: 'left', clickCount: 1 })
                  await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x: pt.x, y: pt.y, button: 'left', clickCount: 1 })
                  await new Promise((r) => setTimeout(r, 550))
                  const openOk = await evalJson(`Boolean(document.querySelector('.listbox-select-pop, .listbox-select-sheet'))`)
                  assert.equal(openOk, true, `[listboxscroll shot ${w} ${theme} ${lang}] dropdown/sheet stayed open >= 500ms after real click`)
                  const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
                  writeFileSync(join(shotsDirArg, `new-agent-dropdown-${w}-${theme}-${lang}.png`), Buffer.from(data, 'base64'))
                }
              }
            }
            return
          }
          const dropCheck = await evalJson(`(() => {
            const opts = [...document.querySelectorAll('.listbox-select-opt')];
            const existing = opts.slice(0, 6);
            const actions = opts.slice(6);
            return {
              existingSingleIcon: existing.every((o) => o.querySelectorAll('svg.mux-icon').length === 1 && o.querySelectorAll('.session-opt-kind svg.mux-icon').length === 1),
              actionTexts: actions.map((o) => o.textContent?.trim() || ''),
              firstActionHasSep: actions[0]?.classList.contains('has-sep') ?? false,
            };
          })()`)
          assert.equal(dropCheck.existingSingleIcon, true, `[hostsess R2] each session dropdown option has exactly 1 mux icon inside trailing MuxBadge (${JSON.stringify(dropCheck)})`)
          assert.equal(dropCheck.firstActionHasSep, true, '[hostsess E2E] separator divides existing sessions from new-session options')
          assert.ok(dropCheck.actionTexts.some((t) => /New herdr session/i.test(t)), `[hostsess E2E] New herdr session option present (${JSON.stringify(dropCheck.actionTexts)})`)
          assert.ok(dropCheck.actionTexts.some((t) => /New tmux session/i.test(t)), `[hostsess E2E] New tmux session option present (${JSON.stringify(dropCheck.actionTexts)})`)

          // Pick "New herdr session"
          await evalJson(`(() => {
            const opt = [...document.querySelectorAll('.listbox-select-opt')].find((o) => /New herdr session/i.test(o.textContent || ''));
            opt?.click();
          })()`)
          await waitFor(`Boolean(document.getElementById('new-agent-new-session-name'))`, 'hostsess E2E: new session name input visible')

          // Invalid herdr name rejected before submit
          await evalJson(`(() => {
            const el = document.getElementById('new-agent-new-session-name');
            const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
            setter.call(el, 'bad.herdr');
            el.dispatchEvent(new Event('input', { bubbles: true }));
          })()`)
          await waitFor(`Boolean(document.getElementById('new-agent-new-session-err')) && document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === true`, 'hostsess E2E: invalid herdr name blocks submit')

          // Valid herdr name -> submit -> creates herdr session then launches agent
          await evalJson(`(() => {
            const setInput = (id, v) => {
              const el = document.getElementById(id);
              const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
              setter.call(el, v);
              el.dispatchEvent(new Event('input', { bubbles: true }));
            };
            setInput('new-agent-new-session-name', 'work_01');
            setInput('new-agent-dir-input', '/srv/project-a');
          })()`)
          await waitFor(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === false`, 'hostsess E2E: valid herdr name enables submit')
          await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'hostsess E2E: herdr create+launch closed dialog')
          const herdrOps = await getSessionOps()
          assert.equal(herdrOps.creates.length, 1, `expected 1 POST /api/sessions for herdr_new (${JSON.stringify(herdrOps)})`)
          assert.equal(herdrOps.creates[0].open?.kind, 'herdr_new')
          assert.equal(herdrOps.creates[0].open?.name, 'work_01')
          assert.equal(herdrOps.launches.length, 1, 'expected 1 POST /api/sessions/:id/agents after herdr_new')
          assert.equal(herdrOps.launches[0].sessionId, 's-created-1')
          assert.equal(herdrOps.launches[0].body.dir, '/srv/project-a')

          // 4) Tmux-only host hides "New herdr session"; selecting "New tmux session" launches with in_session=true (only 1 POST /api/sessions!)
          await setSessionOps({ reset: true, behavior: { mode: 'ok', delayMs: 0 } })
          await setLiveHosts([hostTmuxOnly])
          await setLiveSessions([])
          await triggerSessionsRefresh()
          await openFullNewAgentDialog('hostsess E2E tmux-only')
          await waitFor(`Boolean(document.getElementById('new-agent-session-select')) && Boolean(document.getElementById('new-agent-new-session-name'))`, 'hostsess E2E: empty tmux-only host opens directly into form')
          await evalJson(`document.getElementById('new-agent-session-select').click()`)
          await waitFor(`document.querySelectorAll('.listbox-select-opt').length === 1`, 'hostsess E2E: tmux-only host shows only New tmux session')
          const tmuxOnlyTexts = await evalJson(`[...document.querySelectorAll('.listbox-select-opt')].map((o) => o.textContent?.trim() || '')`)
          assert.ok(!tmuxOnlyTexts.some((t) => /herdr/i.test(t)), `tmux-only host must omit New herdr session (${JSON.stringify(tmuxOnlyTexts)})`)
          await pressKey('Escape', 'Escape', 27)
          await waitFor(`!document.querySelector('.listbox-select-pop')`, 'hostsess E2E: closed tmux-only dropdown')

          await evalJson(`(() => {
            const setInput = (id, v) => {
              const el = document.getElementById(id);
              const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
              setter.call(el, v);
              el.dispatchEvent(new Event('input', { bubbles: true }));
            };
            setInput('new-agent-new-session-name', 'gpu-run');
            setInput('new-agent-dir-input', '/srv/train');
          })()`)
          await waitFor(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === false`, 'hostsess E2E: valid tmux name enables submit')
          await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'hostsess E2E: tmux create+launch closed dialog')
          const tmuxOps = await getSessionOps()
          assert.equal(tmuxOps.creates.length, 1, `tmux_new with in_session must only call POST /api/sessions once (${JSON.stringify(tmuxOps)})`)
          assert.equal(tmuxOps.creates[0].open?.kind, 'tmux_new')
          assert.equal(tmuxOps.creates[0].open?.name, 'gpu-run')
          assert.equal(tmuxOps.launches.length, 1)
          assert.equal(tmuxOps.launches[0].body.in_session, true, 'tmux_new launch must pass in_session=true')

          // 4b) The window opens on the hosts it knew before; when the fresh list answers late with
          // another host, a folder already typed stays (only a host the user picks replaces it).
          await setSessionOps({ reset: true, behavior: { mode: 'ok', delayMs: 0 } })
          const holdHosts = async (hold) => {
            const r = await fetch(`${appBaseUrl}/api/_test/hold-hosts`, { method: 'POST', body: JSON.stringify({ hold }) })
            if (!r.ok) throw new Error(`hold-hosts failed: ${r.status}`)
          }
          await setLiveSessions([])
          await triggerSessionsRefresh()
          await holdHosts(true)
          try {
            await setLiveHosts([hostBoth])
            await openFullNewAgentDialog('hostsess E2E late host list')
            await waitFor(`Boolean(document.getElementById('new-agent-dir-input'))`, 'hostsess E2E: late-list dialog ready on the known host')
            await evalJson(`(() => {
              const el = document.getElementById('new-agent-dir-input');
              const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
              setter.call(el, '/srv/typed-first');
              el.dispatchEvent(new Event('input', { bubbles: true }));
            })()`)
          } finally {
            await holdHosts(false)
          }
          for (const deadline = Date.now() + CHECK_TIMEOUT_MS; ; ) {
            const st = await getSyncState()
            if (st.servedHostsGen >= st.hostsGen) break
            if (Date.now() > deadline) throw new Error('hostsess E2E: the held host list was never served')
            await new Promise((r) => setTimeout(r, 80))
          }
          await waitFor(
            `Boolean(document.querySelector('.new-agent-dialog [data-hosts-loaded="1"], .new-agent-draft-pane [data-hosts-loaded="1"]'))`,
            'hostsess E2E: late host list committed in NewAgentDialog',
          )
          assert.equal(await evalJson(`document.getElementById('new-agent-dir-input')?.value || ''`), '/srv/typed-first', '[hostsess E2E] a typed folder survives the host list arriving late')
          await pressKey('Escape', 'Escape', 27)
          // (A typed folder asks first whether to discard it.)
          await waitFor(`[...document.querySelectorAll('.dialog')].some((d) => d.querySelector('.btn-danger, button.danger'))`, 'hostsess E2E: discard prompt shown')
          await evalJson(`[...document.querySelectorAll('.dialog')].map((d) => d.querySelector('.btn-danger, button.danger')).find(Boolean).click()`)
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'hostsess E2E: late-list dialog closed')

          // 5) Create failure shows error AND preserves all user inputs
          await setSessionOps({ reset: true, behavior: { mode: 'fail', delayMs: 0 } })
          await setLiveHosts([hostBoth])
          await setLiveSessions([])
          await triggerSessionsRefresh()
          await openFullNewAgentDialog('hostsess E2E failure')
          await waitFor(`Boolean(document.getElementById('new-agent-new-session-name'))`, 'hostsess E2E: failure test dialog ready')
          await evalJson(`(() => {
            const setInput = (id, v) => {
              const el = document.getElementById(id);
              const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
              setter.call(el, v);
              el.dispatchEvent(new Event('input', { bubbles: true }));
            };
            setInput('new-agent-new-session-name', 'taken-name');
            setInput('new-agent-dir-input', '/srv/preserve-me');
          })()`)
          await waitFor(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === false`, 'hostsess E2E: failure test enables submit')
          await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
          await waitFor(`Boolean(document.querySelector('.new-agent-dialog .new-agent-err, .new-agent-draft-pane .new-agent-err'))`, 'hostsess E2E: create failure error displayed')
          const preserved = await evalJson(`({
            dialogOpen: Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane')),
            nameVal: document.getElementById('new-agent-new-session-name')?.value || '',
            dirVal: document.getElementById('new-agent-dir-input')?.value || '',
            errText: document.querySelector('.new-agent-dialog .new-agent-err, .new-agent-draft-pane .new-agent-err')?.textContent?.trim() || '',
          })`)
          assert.equal(preserved.dialogOpen, true, '[hostsess E2E] dialog stays open on session create failure')
          assert.equal(preserved.nameVal, 'taken-name', '[hostsess E2E] session name preserved on create failure')
          assert.equal(preserved.dirVal, '/srv/preserve-me', '[hostsess E2E] folder path preserved on create failure')
          assert.ok(preserved.errText.length > 0, '[hostsess E2E] clear error message shown on create failure')

          // 6) Rapid repeated clicks during in-flight creation only call POST /api/sessions ONCE
          await setSessionOps({ reset: true, behavior: { mode: 'ok', delayMs: 200 } })
          await evalJson(`(() => {
            const el = document.getElementById('new-agent-new-session-name');
            const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
            setter.call(el, 'dedup-sess');
            el.dispatchEvent(new Event('input', { bubbles: true }));
          })()`)
          await evalJson(`(() => {
            const form = document.querySelector('.new-agent-dialog form, .new-agent-draft-pane form');
            const btn = document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]');
            btn.click();
            btn.click();
            form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
          })()`)
          await waitFor(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === true`, 'hostsess E2E: creating state disables submit')
          const creatingBtnText = await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.textContent?.trim() || ''`)
          assert.match(creatingBtnText, /Creating session|Starting/i, `[hostsess E2E] in-progress label shown (got "${creatingBtnText}")`)
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'hostsess E2E: dedup create+launch succeeded')
          const dedupOps = await getSessionOps()
          assert.equal(dedupOps.creates.length, 1, `[hostsess E2E] rapid repeated submit clicks must only create 1 session (got ${dedupOps.creates.length})`)
          assert.equal(dedupOps.launches.length, 1, '[hostsess E2E] rapid repeated submit clicks must only launch 1 agent')
        }
      } finally {
        await setSessionOps({ reset: true, behavior: { mode: 'ok', delayMs: 0 } })
        await setLiveHosts(null)
        await setLiveSessions(null)
        await evalJson(`(() => {
          for (const k of Object.keys(localStorage)) {
            if (k.includes('agentTabs') || k.includes('agentsPick') || k.includes('recentAgents') || k.includes('newAgent') || k.includes('lastOpen') || k === 'corral.theme') {
              localStorage.removeItem(k);
            }
          }
        })()`).catch(() => {})
      }
    }

    if (onlyMux || onlyListboxScroll) return

    // ------------------------------------------------------------------------
    // Part 2B: Live React app checks in headless Chromium (one warmed SPA page)
    //   1) Phone 390x844: real ToastProvider + CorraldUpdateNotices + UpdateNotice
    //      mixed 3-item stack, zero overlap, above tabbar & visualViewport keyboard
    //   2) Desktop 1440x900: real mixed stack follows split-pane drag (ResizeObserver)
    //      and clears visible .inpage-alerts without overlapping
    //   3) Tablet 820x1180 & 1180x820 (touch/coarse): real Settings modal opened
    //      from Rail & deep link (/admin/settings#storage), >= 44px hit areas,
    //      no page-behind scroll, soft keyboard visualViewport, rotation & split-view
    // ------------------------------------------------------------------------

    // (1) Phone 390x844 touch: warm up live Vite app once on /agents
    if (!onlyR9) for (let b3Iter = 0; b3Iter < (onlyB3 ? repeatCount : 1); b3Iter++) {
    await setViewport(390, 844, true)
    await evalJson(`(async () => {
      await fetch('/api/_test/clear-corrald-notices').catch(() => {});
      await fetch('/api/_test/reset-seen-corrald-notices').catch(() => {});
    })()`).catch(() => {})
    await navigateLiveApp('/agents', { warmup: b3Iter === 0 })
    await waitFor(`document.querySelector('.agents-phone') && document.querySelector('.agents-phone-tabbar')`, 'phone agents list')

    // Install a controllable visualViewport proxy (restorable) and trigger real UpdateNotice + CorraldUpdateNotices
    await evalJson(`(async () => {
      const realVV = window.visualViewport;
      const origDesc = Object.getOwnPropertyDescriptor(window, 'visualViewport');
      const listeners = { resize: new Set(), scroll: new Set() };
      const state = { height: window.innerHeight, width: window.innerWidth, offsetTop: 0, offsetLeft: 0, scale: 1 };
      const fakeVV = {
        get height() { return state.height; },
        get width() { return state.width; },
        get offsetTop() { return state.offsetTop; },
        get offsetLeft() { return state.offsetLeft; },
        get scale() { return state.scale; },
        addEventListener(type, fn) { listeners[type]?.add(fn); realVV?.addEventListener(type, fn); },
        removeEventListener(type, fn) { listeners[type]?.delete(fn); realVV?.removeEventListener(type, fn); },
      };
      Object.defineProperty(window, 'visualViewport', { configurable: true, get: () => fakeVV });
      window.__simVisualViewport = (h, offsetTop = 0) => {
        state.height = h;
        state.offsetTop = offsetTop;
        const root = document.querySelector('.term-root');
        if (root) {
          root.style.height = h + 'px';
          root.style.transform = offsetTop ? 'translateY(' + offsetTop + 'px)' : '';
        }
        document.documentElement.style.setProperty('--vv-h', h + 'px');
        document.documentElement.style.setProperty('--vv-top', offsetTop + 'px');
        document.documentElement.classList.toggle('kb-open', window.innerHeight - h > 120);
        for (const fn of [...listeners.resize]) fn(new Event('resize'));
      };
      window.__restoreVisualViewport = () => {
        const root = document.querySelector('.term-root');
        if (root) {
          root.style.height = '';
          root.style.transform = '';
        }
        document.documentElement.style.removeProperty('--vv-h');
        document.documentElement.style.removeProperty('--vv-top');
        document.documentElement.classList.remove('kb-open');
        if (origDesc) Object.defineProperty(window, 'visualViewport', origDesc);
        else delete window.visualViewport;
      };
      // Hold auto-dismiss timers deterministically so live 3-item layout assertions
      // never race against real 6s notice timers under CI load (Item 7).
      window.__corralToastHold = true;
      window.dispatchEvent(new Event('corral.toastHoldChange'));
      // 1) Real sticky UpdateNotice toast
      window.dispatchEvent(new CustomEvent('corral.gatewayVersion', { detail: 'v9.9.9-new' }));
      // 2) Real CorraldUpdateNotices notices (merged success notice + per-host failure notice -> 3 items total)
      await fetch('/api/_test/emit-corrald-notices');
      window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
    })()`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'phone 3-item mixed toast+notice stack')
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)

    const measureLiveStack = () =>
      evalJson(`(() => {
        const els = [...document.querySelectorAll('.toasts > .toast, .toasts > .toast-overflow')];
        const cardEls = [...document.querySelectorAll('.toasts > .toast')];
        const rects = els.map((el) => {
          const r = el.getBoundingClientRect();
          return {
            cls: el.className,
            left: r.left,
            right: r.right,
            top: r.top,
            bottom: r.bottom,
            width: r.width,
            height: r.height,
          };
        });
        let anyOverlap = false;
        let minGap = Infinity;
        for (let i = 0; i < rects.length; i++) {
          for (let j = i + 1; j < rects.length; j++) {
            const a = rects[i], b = rects[j];
            if (!(a.right <= b.left + 1 || a.left >= b.right - 1 || a.bottom <= b.top + 1 || a.top >= b.bottom - 1)) {
              anyOverlap = true;
            }
          }
          if (i > 0) minGap = Math.min(minGap, rects[i].top - rects[i - 1].bottom);
        }
        const tab = document.querySelector('.agents-phone-tabbar')?.getBoundingClientRect() ?? null;
        const tb = document.querySelector('.agents-phone .list-toolbar')?.getBoundingClientRect() ?? null;
        const tbar = document.querySelector('.term-bar')?.getBoundingClientRect() ?? null;
        const topObstacleBottom = Math.max(tb ? tb.bottom : 0, tbar ? tbar.bottom : 0);
        return {
          count: cardEls.length,
          totalEls: rects.length,
          hasOverflowPill: !!document.querySelector('.toasts > .toast-overflow'),
          hasCornerContainer: !!document.querySelector('.toasts-corner'),
          hasSticky: rects.some((r) => r.cls.includes('is-sticky')),
          hasNotice: rects.some((r) => r.cls.includes('is-notice')),
          anyOverlap,
          minGap: Number.isFinite(minGap) ? Math.round(minGap) : null,
          minLeft: rects.length ? Math.min(...rects.map((r) => r.left)) : 0,
          maxRight: rects.length ? Math.max(...rects.map((r) => r.right)) : 0,
          minTop: rects.length ? Math.min(...rects.map((r) => r.top)) : 0,
          maxBottom: rects.length ? Math.max(...rects.map((r) => r.bottom)) : 0,
          tabTop: tab ? tab.top : null,
          toolbarBottom: topObstacleBottom,
        };
      })()`)

    const beforeKb = await measureLiveStack()
    assert.equal(beforeKb.count, 3, `[390 live] renders 3 mixed items (got ${beforeKb.count})`)
    assert.equal(beforeKb.hasCornerContainer, false, '[390 live] no separate .toasts-corner container exists')
    assert.equal(beforeKb.hasSticky, true, '[390 live] sticky update toast present in unified stack')
    assert.equal(beforeKb.hasNotice, true, '[390 live] corrald notice card present in unified stack')
    assert.equal(beforeKb.anyOverlap, false, '[390 live] no two items in live stack overlap')
    assert.ok(beforeKb.minGap >= 6, `[390 live] >=6px vertical gap between stacked items (got ${beforeKb.minGap})`)
    assert.ok(beforeKb.minLeft >= 0 && beforeKb.maxRight <= 390.5, `[390 live] stack stays horizontally inside 390px`)
    assert.ok(beforeKb.minTop >= beforeKb.toolbarBottom, `[390 live] stack does not overlap agents toolbar (${beforeKb.minTop} >= ${beforeKb.toolbarBottom})`)
    assert.ok(beforeKb.maxBottom <= beforeKb.tabTop - 4, `[390 live] whole stack sits strictly above tabbar (${beforeKb.maxBottom} <= ${beforeKb.tabTop})`)

    // Shrink visualViewport to 500px (344px soft keyboard)
    await evalJson(`window.__simVisualViewport(500, 0)`)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const afterKb = await measureLiveStack()
    assert.equal(afterKb.anyOverlap, false, '[390 kb] stacked items stay non-overlapping with keyboard open')
    assert.ok(afterKb.tabTop <= 460, `[390 kb] tabbar moved up with visualViewport (${afterKb.tabTop})`)
    assert.ok(afterKb.maxBottom <= afterKb.tabTop - 4, `[390 kb] whole stack moved above moved tabbar (${afterKb.maxBottom} <= ${afterKb.tabTop})`)
    assert.ok(afterKb.maxBottom < 500, `[390 kb] whole stack stays strictly above soft keyboard (${afterKb.maxBottom} < 500)`)
    assert.ok(afterKb.minTop >= afterKb.toolbarBottom - 1, `[390 kb] whole stack stays below toolbar (${afterKb.minTop} >= ${afterKb.toolbarBottom})`)
    assert.ok(afterKb.minTop >= 0, `[390 kb] whole stack never has negative top (${afterKb.minTop} >= 0)`)

    // Item 2: Extreme soft keyboard leaving only 250px visualViewport height.
    // Stack must clamp between toolbar and tabbar/keyboard (never negative top, never covering toolbar).
    await evalJson(`window.__simVisualViewport(250, 0)`)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(r))))`)
    const tightKb = await measureLiveStack()
    assert.equal(tightKb.anyOverlap, false, '[390 kb-250] clamped items stay non-overlapping')
    assert.ok(tightKb.totalEls >= 1, `[390 kb-250] renders clamped subset or collapsed pill (got ${tightKb.totalEls})`)
    assert.ok(tightKb.count < 3, `[390 kb-250] clamps fewer than 3 cards when 3 do not fit (got ${tightKb.count})`)
    assert.ok(tightKb.minTop >= 0, `[390 kb-250] stack top is never negative (got ${tightKb.minTop})`)
    assert.ok(tightKb.minTop >= tightKb.toolbarBottom - 1, `[390 kb-250] stack stays strictly below toolbar (${tightKb.minTop} >= ${tightKb.toolbarBottom})`)
    assert.ok(tightKb.maxBottom <= tightKb.tabTop - 4, `[390 kb-250] stack stays strictly above tabbar (${tightKb.maxBottom} <= ${tightKb.tabTop})`)
    assert.ok(tightKb.maxBottom <= 250, `[390 kb-250] stack stays strictly above keyboard (${tightKb.maxBottom} <= 250)`)

    // Restore visualViewport to full height -> all 3 items return intact
    await evalJson(`window.__simVisualViewport(844, 0)`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, '3-item stack restores after keyboard closes')

    // Round 5 B.2 & B.3 live checks on 390x844 phone Agents list:
    // First clear existing toasts so we start from an empty ToastProvider (testing first-render clipping).
    await evalJson(`(async () => {
      for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
      await fetch('/api/_test/clear-corrald-notices');
      await fetch('/api/_test/reset-seen-corrald-notices');
    })()`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 0`, 'empty toast stack before B.2')

    // B.2: Shrink keyboard to 160px BEFORE a new notice arrives -> 0 cards rendered, MUST NOT mark notice seen!
    await evalJson(`window.__simVisualViewport(160, 0)`)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const b2FetchBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
    await evalJson(`(async () => {
      await fetch('/api/_test/set-corrald-notices', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          notices: [{
            id: 201,
            host_id: 3,
            host_name: 'prod-server-03',
            old_version: '0.1.9',
            new_version: '0.2.0',
            new_release: 0,
            success: false,
          }],
          scope_changes: [],
        }),
      });
      window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
    })()`)
    await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${b2FetchBefore}`, 'B.2 notices fetch completed')
    await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 1`, 'B.2 notice queued in ToastProvider while clipped')
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))))`)
    const seenAt160 = await evalJson(`(async () => {
      const r = await (await fetch('/api/_test/seen-corrald-notices')).json();
      return {
        cards: document.querySelectorAll('.toasts > .toast').length,
        seenIds: r.ids,
      };
    })()`)
    assert.equal(seenAt160.cards, 0, '[390 B.2] 0 cards rendered when visualViewport=160px')
    assert.equal(seenAt160.seenIds.includes(201), false, '[390 B.2] clipped unseen notice MUST NOT be marked seen before visible')

    // Restore visualViewport to 844px -> card becomes visible AND only NOW gets marked seen
    await evalJson(`window.__simVisualViewport(844, 0)`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'B.2 notice becomes visible after keyboard closes')
    await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(201)`, 'B.2 notice marked seen once visible')

    // B.3: Older shorter failure card (201) stays visible & focused when a newer taller success card (202) arrives
    //      in a tight corridor that fits 201 (and neither 2 cards nor taller 202).
    const b3FetchBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
    const b3Setup = await evalJson(`(async () => {
      const failEl = document.querySelector('.toasts > .toast.error');
      const failClose = failEl.querySelector('.toast-close');
      const failH = Math.ceil(failEl.getBoundingClientRect().height);
      window.__b3FailClose = failClose;
      failClose.focus();
      const tb = document.querySelector('.agents-phone .list-toolbar')?.getBoundingClientRect();
      const tbar = document.querySelector('.term-bar')?.getBoundingClientRect();
      const topBottom = Math.max(tb ? tb.bottom : 0, tbar ? tbar.bottom : 0);
      const tab = document.querySelector('.agents-phone-tabbar')?.getBoundingClientRect();
      const tabH = tab ? tab.height : 49;
      // Leave room for failCard (+6px margin) so failCard fits, while 2 cards (and taller action card) do not.
      const targetAvail = failH + 6;
      const targetVvH = Math.round(topBottom + 8 + targetAvail + tabH + 12);
      window.__simVisualViewport(targetVvH, 0);
      return { failH, targetVvH, targetAvail };
    })()`)
    await waitFor(
      `parseFloat(document.querySelector('.toasts')?.style.maxHeight || '9999') <= ${b3Setup.targetAvail + 2}`,
      'B.3 tight corridor maxHeight settled',
    )
    await evalJson(`(async () => {
      await fetch('/api/_test/set-corrald-notices', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          notices: [{
            id: 202,
            host_id: 4,
            host_name: 'prod-server-04',
            old_version: '0.1.9',
            new_version: '0.2.0',
            new_release: 2,
            success: true,
          }],
          scope_changes: [],
        }),
      });
      window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
    })()`)
    await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${b3FetchBefore}`, 'B.3 notices fetch completed')
    await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 2`, 'B.3 newer notice queued in ToastProvider while clipped')
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))))`)
    const b3Res = await evalJson(`(async () => {
      const visCards = [...document.querySelectorAll('.toasts > .toast')];
      const seen = await (await fetch('/api/_test/seen-corrald-notices')).json();
      const focusKept = document.activeElement === window.__b3FailClose;
      delete window.__b3FailClose;
      return {
        ...${JSON.stringify(b3Setup)},
        visCount: visCards.length,
        failStillVisible: visCards.some((el) => el.classList.contains('error')),
        succVisible: visCards.some((el) => el.classList.contains('has-action')),
        focusKept,
        seen202WhileClipped: seen.ids.includes(202),
      };
    })()`)
    assert.equal(b3Res.visCount, 1, `[390 B.3] keeps older fitting card instead of collapsing all (${JSON.stringify(b3Res)})`)
    assert.equal(b3Res.failStillVisible, true, '[390 B.3] older shorter failure card stays visible when newer taller notice arrives')
    assert.equal(b3Res.succVisible, false, '[390 B.3] newer taller success card waits while it does not fit')
    assert.equal(b3Res.focusKept, true, '[390 B.3] keeps focus on the surviving focused card')
    assert.equal(b3Res.seen202WhileClipped, false, '[390 B.3] clipped newer notice is not marked seen while hidden')

    // Restore 844px -> both B.3 cards become visible and 202 is now marked seen.
    await evalJson(`(async () => {
      window.__simVisualViewport(844, 0);
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    })()`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 2`, 'restore 2-item stack before split drag test')
    await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(202)`, 'B.3 queued notice marked seen once visible')

    // Restore visualViewport & clear mock notices so the warmed page can be reused cleanly
    await evalJson(`(async () => {
      window.__restoreVisualViewport();
      await fetch('/api/_test/clear-corrald-notices');
    })()`)
    }
    if (onlyB3) return

    if (!onlyR9) {
    // (2) Desktop 1440x900 mouse: reuse warmed page, verify real mixed stack follows split-pane drag
    //     and clears visible .inpage-alerts without overlapping.
    //     Navigate away from /agents to /hosts BEFORE widening to desktop so AgentsChat does not mount a live pane.
    await spaNavigate('/hosts')
    await waitFor(`!document.querySelector('.agents-phone')`, 'left phone agents list')
    await setViewport(1440, 900, false)
    await waitFor(`document.querySelector('.wb-rail')`, 'desktop workbench rail')
    const splitRes = await evalJson(`(async () => {
      document.documentElement.classList.add('term-mode');
      const wrap = document.createElement('div');
      wrap.className = 'term-root light';
      wrap.id = 'test-split-root';
      wrap.style.cssText = 'position:fixed;inset:0;z-index:50;display:flex;background:var(--bg);';
      wrap.innerHTML =
        '<div class="agent-groups is-split" style="--split-pct:35%;display:flex;width:100%;height:100%;">' +
          '<div class="agent-group" style="flex:0 0 var(--split-pct);display:flex;flex-direction:column;min-width:0;">' +
            '<div class="convo-bar" style="height:44px;flex:none;"></div>' +
            '<div class="convo-body" style="flex:1;min-height:0;"></div>' +
          '</div>' +
          '<div class="agent-group" style="flex:1 1 0;min-width:0;"></div>' +
        '</div>';
      document.body.appendChild(wrap);
      const waitFrames = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 50))));
      await waitFrames();
      const cb1 = wrap.querySelector('.convo-body').getBoundingClientRect();
      const stack1 = [...document.querySelectorAll('.toasts > .toast')].map((el) => el.getBoundingClientRect());
      const c1 = stack1[0].left + stack1[0].width / 2;

      // Simulate split drag by mutating only inline --split-pct (no window.resize!)
      wrap.querySelector('.agent-groups').style.setProperty('--split-pct', '68%');
      await waitFrames();
      const cb2 = wrap.querySelector('.convo-body').getBoundingClientRect();
      const stack2 = [...document.querySelectorAll('.toasts > .toast')].map((el) => el.getBoundingClientRect());
      const c2 = stack2[0].left + stack2[0].width / 2;
      const expected2 = cb2.left + cb2.width / 2;
      const bar2 = wrap.querySelector('.convo-bar').getBoundingClientRect();
      let overlap2 = false;
      for (let i = 0; i < stack2.length; i++) {
        for (let j = i + 1; j < stack2.length; j++) {
          const a = stack2[i], b = stack2[j];
          if (!(a.right <= b.left + 1 || a.left >= b.right - 1 || a.bottom <= b.top + 1 || a.top >= b.bottom - 1)) overlap2 = true;
        }
      }

      // Also verify an overlapping .inpage-alerts card pushes the top-anchored toast stack strictly below it
      const fakeAlert = document.createElement('div');
      fakeAlert.className = 'inpage-alerts';
      fakeAlert.style.cssText = 'position:fixed;top:52px;left:0;right:0;height:68px;z-index:310;';
      document.body.appendChild(fakeAlert);
      await waitFrames();
      const alertRect = fakeAlert.getBoundingClientRect();
      const stack3Top = Math.min(...[...document.querySelectorAll('.toasts > .toast')].map((el) => el.getBoundingClientRect().top));
      fakeAlert.remove();

      // Close all visible toasts & release timer hold so workspace is clean for tablet Settings modal checks
      for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
      window.__corralToastHold = false;
      window.dispatchEvent(new Event('corral.toastHoldChange'));
      wrap.remove();
      document.documentElement.classList.remove('term-mode');
      return {
        count: stack2.length,
        overlap2,
        belowBar: Math.min(...stack2.map((r) => r.top)) >= bar2.bottom + 4,
        belowInpageAlert: stack3Top >= alertRect.bottom + 4,
        cb1W: cb1.width,
        cb2W: cb2.width,
        c1,
        c2,
        expected2,
      };
    })()`)
    assert.ok(splitRes.count >= 1, '[1440 split] toast stack present during split drag')
    assert.equal(splitRes.overlap2, false, '[1440 split] stacked items do not overlap after split drag')
    assert.equal(splitRes.belowBar, true, '[1440 split] stack stays below chat header')
    assert.equal(splitRes.belowInpageAlert, true, '[1440 split] top-anchored stack clears overlapping .inpage-alerts')
    assert.ok(splitRes.cb2W - splitRes.cb1W > 200, `[1440 split] pane grew by >200px (${splitRes.cb1W} -> ${splitRes.cb2W})`)
    assert.ok(splitRes.c2 - splitRes.c1 > 100, `[1440 split] toast followed split drag (${splitRes.c1} -> ${splitRes.c2})`)
    assert.ok(Math.abs(splitRes.c2 - splitRes.expected2) <= 4, `[1440 split] toast re-centered over resized pane (${splitRes.c2} vs ${splitRes.expected2})`)

    // (3) Tablet Settings modal at 820x1180 AND 1180x820 with hasTouch / coarse pointer
    //     Reusing the warmed SPA page, plus one real direct-load deep link check on portrait.
    for (const [vw, vh, label, directDeepLink] of [
      [820, 1180, 'tablet-portrait-820x1180', true],
      [1180, 820, 'tablet-landscape-1180x820', false],
    ]) {
      await setViewport(vw, vh, true)
      await spaNavigate('/hosts')
      await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, `${label} rail settings icon`)

      // Scroll background page first so we can verify no page-behind scroll while modal is open.
      // Wait for fonts and layout/scroll-anchoring after viewport resize + navigation to settle
      // before recording bgScrollBefore so background layout shifts do not perturb scrollY by 1-2px.
      const bgScrollBefore = await evalJson(`(async () => {
        if (document.fonts && document.fonts.ready) {
          try { await document.fonts.ready; } catch {}
        }
        const content = document.getElementById('main-content');
        if (content) content.style.minHeight = '2400px';
        window.scrollTo(0, 140);
        let prevY = -1;
        let prevH = -1;
        let stable = 0;
        for (let i = 0; i < 20 && stable < 3; i++) {
          await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 25)));
          const y = window.scrollY;
          const h = document.documentElement.scrollHeight;
          if (y === prevY && h === prevH) {
            stable++;
          } else {
            stable = 0;
            prevY = y;
            prevH = h;
          }
        }
        return window.scrollY;
      })()`)
      assert.ok(bgScrollBefore > 0, `[${label}] background page scrolled before opening modal (got ${bgScrollBefore})`)

      // Open Settings modal from the Rail icon
      await evalJson(`document.querySelector('.wb-rail a[href="/settings"]').click()`)
      await waitFor(`document.querySelector('.dialog.settings-modal')`, `${label} modal opened from rail`)
      await waitGeometryStable(
        evalJson,
        `(() => {
          const dlg = document.querySelector('.dialog.settings-modal');
          if (!dlg) return null;
          const r = dlg.getBoundingClientRect();
          return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) };
        })()`,
        `${label} settings modal geometry`,
      )

      const modalInfo = await evalJson(`(() => {
        const dlg = document.querySelector('.dialog.settings-modal');
        const overlay = dlg.closest('.overlay');
        const side = dlg.querySelector('.sm-side');
        const main = dlg.querySelector('.sm-main');
        const body = dlg.querySelector('.sm-body');
        const kbd = dlg.querySelector('.sm-search-kbd');
        const search = dlg.querySelector('.sm-search');
        const searchInput = dlg.querySelector('.sm-search input');
        const closeBtn = dlg.querySelector('.sm-close');
        const navItems = [...dlg.querySelectorAll('.sm-nav-item')];
        const hitBox = (el) => {
          const r = el.getBoundingClientRect();
          let w = r.width, h = r.height;
          for (const pseudo of ['::before', '::after']) {
            const ps = getComputedStyle(el, pseudo);
            if (ps.content && ps.content !== 'none') {
              const pw = parseFloat(ps.width);
              const ph = parseFloat(ps.height);
              if (Number.isFinite(pw) && pw > w) w = pw;
              if (Number.isFinite(ph) && ph > h) h = ph;
            }
          }
          return { w: Math.round(w), h: Math.round(h) };
        };
        const activeIsTextInput = document.activeElement && ['INPUT', 'TEXTAREA'].includes(document.activeElement.tagName);
        return {
          pathname: location.pathname,
          dlgRect: dlg.getBoundingClientRect().toJSON(),
          sideRect: side.getBoundingClientRect().toJSON(),
          mainRect: main.getBoundingClientRect().toJSON(),
          kbdHidden: !kbd || getComputedStyle(kbd).display === 'none',
          activeIsTextInput: !!activeIsTextInput,
          modalOpenClass: document.documentElement.classList.contains('modal-open'),
          htmlOverflow: getComputedStyle(document.documentElement).overflow,
          bodyOverflow: getComputedStyle(document.body).overflow,
          overlayOverscroll: getComputedStyle(overlay).overscrollBehavior,
          overlayTouchAction: getComputedStyle(overlay).touchAction,
          smBodyOverscroll: getComputedStyle(body).overscrollBehavior,
          searchHit: hitBox(search),
          searchFontPx: parseFloat(getComputedStyle(searchInput).fontSize),
          closeHit: hitBox(closeBtn),
          minNavHitH: Math.min(...navItems.map((el) => hitBox(el).h)),
          navCount: navItems.length,
        };
      })()`)

      assert.equal(modalInfo.pathname, '/hosts', `[${label}] Rail settings opens modal without navigating away from /hosts`)
      assert.ok(modalInfo.sideRect.right <= modalInfo.mainRect.left + 1, `[${label}] two-column layout: side beside main`)
      assert.equal(modalInfo.kbdHidden, true, `[${label}] keyboard-only Ctrl+F / ⌘F hint hidden on coarse pointer`)
      assert.equal(modalInfo.activeIsTextInput, false, `[${label}] opening modal on touch does not auto-focus text input`)
      assert.equal(modalInfo.modalOpenClass, true, `[${label}] html.modal-open locks background scroll`)
      assert.equal(modalInfo.htmlOverflow, 'hidden', `[${label}] html overflow hidden while modal open`)
      assert.equal(modalInfo.overlayOverscroll, 'contain', `[${label}] overlay prevents overscroll chaining`)
      assert.equal(modalInfo.overlayTouchAction, 'none', `[${label}] overlay blocks touch-drag scrolling page behind`)
      assert.equal(modalInfo.smBodyOverscroll, 'contain', `[${label}] modal body contains scrolling`)
      assert.ok(modalInfo.searchHit.h >= 44, `[${label}] search hit height >= 44 (got ${modalInfo.searchHit.h})`)
      assert.ok(modalInfo.searchFontPx >= 16, `[${label}] search input font >= 16px to prevent iOS zoom (got ${modalInfo.searchFontPx})`)
      assert.ok(modalInfo.closeHit.w >= 44 && modalInfo.closeHit.h >= 44, `[${label}] close button hit area >= 44x44 (got ${modalInfo.closeHit.w}x${modalInfo.closeHit.h})`)
      assert.ok(modalInfo.navCount >= 5 && modalInfo.minNavHitH >= 44, `[${label}] all left nav items >= 44px tall (min ${modalInfo.minNavHitH})`)

      // Switch to Account tab, verify controls >= 44px, internal scroll leaves window.scrollY untouched
      await evalJson(`(() => {
        const navs = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item')];
        const acct = navs.find((b) => /Account|账户/.test(b.textContent || ''));
        acct?.click();
      })()`)
      await waitFor(`document.querySelector('.dialog.settings-modal #s-display')`, `${label} Account display name input`)
      const acctChecks = await evalJson(`(() => {
        const body = document.querySelector('.dialog.settings-modal .sm-body');
        body.scrollTop = 60;
        const inp = document.getElementById('s-display');
        const btn = document.querySelector('.dialog.settings-modal .sm-body .btn');
        return {
          inputH: Math.round(inp.getBoundingClientRect().height),
          btnH: btn ? Math.round(btn.getBoundingClientRect().height) : 44,
          bgScrollAfter: window.scrollY,
        };
      })()`)
      assert.ok(acctChecks.inputH >= 44, `[${label}] settings text input height >= 44 (got ${acctChecks.inputH})`)
      assert.ok(acctChecks.btnH >= 44, `[${label}] settings button height >= 44 (got ${acctChecks.btnH})`)
      assert.equal(acctChecks.bgScrollAfter, bgScrollBefore, `[${label}] scrolling modal does not scroll background page`)

      // Soft keyboard inside Settings modal: shrink visualViewport.height so main.tsx
      // updates --vv-h / html.kb-open and SettingsWorkbench scrolls focused input into view.
      const kbCheck = await evalJson(`(async () => {
        const inp = document.getElementById('s-display');
        inp.focus();
        const kbH = 420;
        const vv = window.visualViewport;
        const hDesc = Object.getOwnPropertyDescriptor(vv, 'height');
        Object.defineProperty(vv, 'height', { configurable: true, get: () => kbH });
        vv.dispatchEvent(new Event('resize'));
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 60))));
        const dlgR = document.querySelector('.dialog.settings-modal').getBoundingClientRect();
        const bodyR = document.querySelector('.dialog.settings-modal .sm-body').getBoundingClientRect();
        const inpR = inp.getBoundingClientRect();
        const hasKbClass = document.documentElement.classList.contains('kb-open');
        const vvHVar = document.documentElement.style.getPropertyValue('--vv-h');
        if (hDesc) Object.defineProperty(vv, 'height', hDesc);
        else delete vv.height;
        vv.dispatchEvent(new Event('resize'));
        await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)));
        return { dlgBottom: dlgR.bottom, bodyBottom: bodyR.bottom, inpBottom: inpR.bottom, inpTop: inpR.top, kbH, hasKbClass, vvHVar };
      })()`)
      assert.equal(kbCheck.hasKbClass, true, `[${label} kb] main.tsx sets html.kb-open on visualViewport shrink`)
      assert.equal(kbCheck.vvHVar, '420px', `[${label} kb] main.tsx updates --vv-h to 420px`)
      assert.ok(kbCheck.dlgBottom <= kbCheck.kbH + 2, `[${label} kb] settings modal shrinks above keyboard (${kbCheck.dlgBottom} <= ${kbCheck.kbH})`)
      assert.ok(kbCheck.inpBottom <= kbCheck.bodyBottom + 2 && kbCheck.inpBottom <= kbCheck.kbH, `[${label} kb] focused input stays visible above keyboard (${kbCheck.inpBottom} <= ${kbCheck.kbH})`)

      // Close modal via close button -> returns to workspace at preserved scroll position
      await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
      await waitFor(`!document.querySelector('.dialog.settings-modal')`, `${label} modal closed`)
      assert.equal(await evalJson(`location.pathname`), '/hosts', `[${label}] closing modal stays on /hosts`)
      assert.equal(await evalJson(`window.scrollY`), bgScrollBefore, `[${label}] closing modal preserves background scroll position`)

      // Deep link (/admin/settings#storage) on tablet keeps URL at /admin/settings,
      // highlights Settings gear (not Hosts), and returns to / once closed.
      if (directDeepLink) {
        await navigateLiveApp('/admin/settings#storage')
      } else {
        await spaNavigate('/admin/settings#storage')
      }
      await waitFor(`document.querySelector('.dialog.settings-modal .sm-sub-back')`, `${label} deep-link modal with subpage back`)
      const deepInfo = await evalJson(`(() => {
        const dlg = document.querySelector('.dialog.settings-modal');
        const back = dlg.querySelector('.sm-sub-back');
        const ps = getComputedStyle(back, '::after');
        const backW = Math.max(back.getBoundingClientRect().width, parseFloat(ps.width) || 0);
        const backH = Math.max(back.getBoundingClientRect().height, parseFloat(ps.height) || 0);
        const activeRail = [...document.querySelectorAll('.wb-rail a[aria-current="page"]')].map((a) => a.getAttribute('href'));
        return {
          pathname: location.pathname,
          activeRail,
          crumb: dlg.querySelector('.sm-crumb')?.textContent || '',
          backW: Math.round(backW),
          backH: Math.round(backH),
        };
      })()`)
      assert.equal(deepInfo.pathname, '/admin/settings', `[${label}] /admin/settings#storage keeps sensible URL while modal is open`)
      assert.deepEqual(deepInfo.activeRail, ['/settings'], `[${label}] /admin/settings#storage highlights Settings gear, not Hosts`)
      assert.match(deepInfo.crumb, /Storage|存储/, `[${label}] deep link opens Storage subpage (got "${deepInfo.crumb}")`)
      assert.ok(deepInfo.backW >= 44 && deepInfo.backH >= 44, `[${label}] sub-back hit area >= 44x44 (got ${deepInfo.backW}x${deepInfo.backH})`)
      // Close deep-link modal -> returns cleanly to / (or /agents when workbench auto-picks a session) with primary nav highlighted
      await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
      await waitFor(`!document.querySelector('.dialog.settings-modal') && (location.pathname === '/' || location.pathname === '/agents')`, `${label} deep-link modal closed back to /`)
      const railAfterClose = await evalJson(`[...document.querySelectorAll('.wb-rail a[aria-current="page"]')].map((a) => a.getAttribute('href'))`)
      assert.deepEqual(railAfterClose, ['/'], `[${label}] closing /admin/settings modal returns to Hosts highlight`)
    }

    // (4) Rotation (820x1180 -> 1180x820) & Split View (< 820px -> 500x820) preserve open modal + unsaved edits
    //     Reuses the already-warmed SPA page without an unnecessary full Vite reload.
    await setViewport(820, 1180, true)
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, 'rotation rail')
    await evalJson(`document.querySelector('.wb-rail a[href="/settings"]').click()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'rotation modal')
    await evalJson(`(() => {
      const navs = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item')];
      navs.find((b) => /Account|账户/.test(b.textContent || ''))?.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal #s-display')`, 'rotation display input')
    await evalJson(`(() => {
      const inp = document.getElementById('s-display');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, 'Unsaved Tablet Draft');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)

    // Rotate portrait -> landscape
    await setViewport(1180, 820, true)
    const afterRotate = await evalJson(`({
      modalOpen: !!document.querySelector('.dialog.settings-modal'),
      val: document.getElementById('s-display')?.value,
      pathname: location.pathname,
    })`)
    assert.equal(afterRotate.modalOpen, true, 'rotation keeps Settings modal open')
    assert.equal(afterRotate.val, 'Unsaved Tablet Draft', 'rotation preserves unsaved input')
    assert.equal(afterRotate.pathname, '/', 'rotation does not jump to /settings full page')

    // Narrow below 820px (iPad Split View 500x820)
    await setViewport(500, 820, true)
    const afterSplitView = await waitGeometryStable(
      evalJson,
      `(() => {
        const dlg = document.querySelector('.dialog.settings-modal');
        if (!dlg) return null;
        const side = dlg.querySelector('.sm-side');
        const main = dlg.querySelector('.sm-main');
        const dr = dlg.getBoundingClientRect();
        const sr = side?.getBoundingClientRect();
        const mr = main?.getBoundingClientRect();
        return {
          modalOpen: true,
          val: document.getElementById('s-display')?.value,
          dlgW: Math.round(dr.width),
          dlgH: Math.round(dr.height),
          sideBottom: sr ? Math.round(sr.bottom) : null,
          mainTop: mr ? Math.round(mr.top) : null,
          stacked: sr && mr ? sr.bottom <= mr.top + 1 : false,
        };
      })()`,
      'split view 500x820 settings modal geometry',
    )
    assert.equal(afterSplitView.modalOpen, true, 'split view (<820px) keeps open Settings modal until closed')
    assert.equal(afterSplitView.val, 'Unsaved Tablet Draft', 'split view (<820px) preserves unsaved input')
    assert.ok(afterSplitView.dlgW <= 500, `split view modal fits within 500px (got ${afterSplitView.dlgW})`)
    assert.equal(afterSplitView.stacked, true, 'split view modal collapses sidebar above main via container query')

    // (4b) Item 4: Narrow modal (500x820) above a 170px soft keyboard uses the full visual viewport
    //      (no outer margins, compact header, search not pinned) so the focused field is fully visible.
    const narrowKb = await evalJson(`(async () => {
      const inp = document.getElementById('s-display');
      inp.focus();
      const kbH = 170;
      const vv = window.visualViewport;
      const hDesc = Object.getOwnPropertyDescriptor(vv, 'height');
      Object.defineProperty(vv, 'height', { configurable: true, get: () => kbH });
      vv.dispatchEvent(new Event('resize'));
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 60))));
      const dlgR = document.querySelector('.dialog.settings-modal').getBoundingClientRect();
      const headR = document.querySelector('.dialog.settings-modal .sm-head').getBoundingClientRect();
      const inpR = inp.getBoundingClientRect();
      if (hDesc) Object.defineProperty(vv, 'height', hDesc);
      else delete vv.height;
      vv.dispatchEvent(new Event('resize'));
      await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)));
      return {
        kbH,
        dlgTop: Math.round(dlgR.top),
        dlgBottom: Math.round(dlgR.bottom),
        dlgH: Math.round(dlgR.height),
        headH: Math.round(headR.height),
        headBottom: Math.round(headR.bottom),
        inpTop: Math.round(inpR.top),
        inpBottom: Math.round(inpR.bottom),
        inpH: Math.round(inpR.height),
      };
    })()`)
    assert.ok(narrowKb.dlgTop <= 2, `[500 kb-170] narrow modal uses full visual viewport top (got ${narrowKb.dlgTop})`)
    assert.ok(narrowKb.dlgBottom <= narrowKb.kbH + 2 && narrowKb.dlgH >= narrowKb.kbH - 4, `[500 kb-170] narrow modal fills 170px visual viewport (h=${narrowKb.dlgH})`)
    assert.ok(narrowKb.headH <= 40, `[500 kb-170] header is compact (got ${narrowKb.headH})`)
    assert.ok(narrowKb.inpH >= 40, `[500 kb-170] focused input keeps full height (got ${narrowKb.inpH})`)
    assert.ok(narrowKb.inpTop >= narrowKb.headBottom - 1 && narrowKb.inpBottom <= narrowKb.kbH + 1, `[500 kb-170] focused input is completely visible & unclipped (${narrowKb.inpTop}..${narrowKb.inpBottom} inside ${narrowKb.headBottom}..${narrowKb.kbH})`)

    // Close the dirty modal via close + discard confirmation before next checks
    await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
    await waitFor(`document.querySelector('.dialog .btn-danger')`, 'discard unsaved confirm dialog')
    await evalJson(`document.querySelector('.dialog .btn-danger').click()`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'narrow modal closed after discard')

    // (4c) Round 5 B.5: Short modal (500x170) resets .sm-shell scrollTop to 0 on subpage change & back.
    await setViewport(820, 1180, true)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, 'B.5 rail settings')
    await evalJson(`document.querySelector('.wb-rail a[href="/settings"]').click()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'B.5 modal opened')
    await evalJson(`(() => {
      const navs = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item')];
      navs.find((b) => /Account|账户/.test(b.textContent || ''))?.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal #s-display')`, 'B.5 Account open')
    await setViewport(500, 170, true)
    await waitFor(`document.querySelector('.dialog.settings-modal .sm-shell.is-short-vv')`, 'B.5 short modal active')
    const shortModalScroll = await evalJson(`(async () => {
      const shell = document.querySelector('.dialog.settings-modal .sm-shell');
      const tokenBtn = [...shell.querySelectorAll('button, a')].find((el) => /Access tokens|访问令牌/.test(el.textContent || ''));
      if (!tokenBtn) return { error: 'no token button' };
      shell.scrollTop = shell.scrollHeight;
      const beforeEnter = shell.scrollTop;
      tokenBtn.click();
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      const afterEnter = shell.scrollTop;
      shell.scrollTop = Math.min(120, shell.scrollHeight);
      const backBtn = shell.querySelector('.sm-sub-back');
      backBtn?.click();
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      const afterBack = shell.scrollTop;
      return { beforeEnter, afterEnter, afterBack };
    })()`)
    assert.ok(!shortModalScroll.error, `[B.5] found Access tokens subpage (${JSON.stringify(shortModalScroll)})`)
    assert.ok(shortModalScroll.beforeEnter > 50, `[B.5] .sm-shell scrolled down before entering subpage (got ${shortModalScroll.beforeEnter})`)
    assert.equal(shortModalScroll.afterEnter, 0, `[B.5] entering subpage in short modal resets .sm-shell.scrollTop to 0 (got ${shortModalScroll.afterEnter})`)
    assert.equal(shortModalScroll.afterBack, 0, `[B.5] returning from subpage in short modal resets .sm-shell.scrollTop to 0 (got ${shortModalScroll.afterBack})`)
    await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'B.5 modal closed')

    // (5) Item 6: Closing Settings modal via Escape after shrinking from 820px to 500px
    //     restores focus to a visible fallback (tabbar settings entry, never document.body).
    await setViewport(820, 1180, false)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, 'focus-restore rail settings')
    await evalJson(`(() => {
      const link = document.querySelector('.wb-rail a[href="/settings"]');
      link.focus();
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
      link.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'focus-restore modal open')
    await setViewport(500, 820, false)
    await waitFor(`!document.querySelector('.wb-rail') && document.querySelector('.tabbar a[href="/settings"]')`, 'phone tabbar mounted after shrink')
    await evalJson(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'focus-restore modal closed via Escape')
    const afterEscFocus = await evalJson(`(() => {
      const a = document.activeElement;
      return {
        isBody: a === document.body,
        matchesTabSettings: Boolean(a && a.matches('.tabbar a[href="/settings"]')),
        tag: a?.tagName || '',
        cls: a?.className || '',
      };
    })()`)
    assert.equal(afterEscFocus.isBody, false, '[focus-restore] Escape after shrink must not drop focus to document.body')
    assert.equal(afterEscFocus.matchesTabSettings, true, `[focus-restore] focus falls back to current layout settings entry (got ${afterEscFocus.tag}.${afterEscFocus.cls})`)

    // Tier-2 fallback: when no visible settings entry exists after shrink, focus falls back to #main-content
    await setViewport(820, 1180, false)
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, 'focus-restore-main rail')
    await evalJson(`(() => {
      const link = document.querySelector('.wb-rail a[href="/settings"]');
      link.focus();
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
      link.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'focus-restore-main modal open')
    await setViewport(500, 820, false)
    await waitFor(`!document.querySelector('.wb-rail') && document.querySelector('.tabbar')`, 'focus-restore-main shrunk')
    await evalJson(`(() => {
      const tb = document.querySelector('.tabbar');
      if (tb) tb.style.display = 'none';
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    })()`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'focus-restore-main modal closed')
    const afterEscMain = await evalJson(`(() => {
      const tb = document.querySelector('.tabbar');
      const a = document.activeElement;
      const res = { isBody: a === document.body, id: a?.id || '', tag: a?.tagName || '' };
      if (tb) tb.style.display = '';
      return res;
    })()`)
    assert.equal(afterEscMain.isBody, false, '[focus-restore-main] must not drop focus to document.body')
    assert.equal(afterEscMain.id, 'main-content', `[focus-restore-main] falls back to #main-content when settings entry is absent (got ${afterEscMain.tag}#${afterEscMain.id})`)

    // (5b) Round 5 B.7: Focus fallback on terminal page (/t/:id) when rail opener disappears after shrink.
    await setViewport(820, 1180, false)
    await spaNavigate('/t/sess-1')
    await waitFor(`document.querySelector('.term-root') && document.querySelector('.wb-rail a[href="/settings"]')`, 'B.7 terminal page with rail')
    await evalJson(`(() => {
      const link = document.querySelector('.wb-rail a[href="/settings"]');
      link.focus();
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
      link.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'B.7 terminal settings modal open')
    await setViewport(500, 820, false)
    await waitFor(`!document.querySelector('.wb-rail') && document.querySelector('.term-root .term-bar')`, 'B.7 terminal shrunk to phone layout')
    await evalJson(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'B.7 terminal settings modal closed')
    const afterTermEsc = await evalJson(`(() => {
      const a = document.activeElement;
      const inTerm = Boolean(a && a.closest('.term-root'));
      return {
        isBody: a === document.body,
        inTerm,
        tag: a?.tagName || '',
        cls: a?.className || '',
      };
    })()`)
    assert.equal(afterTermEsc.isBody, false, '[B.7 terminal focus-restore] Escape after shrink on /t/:id must not drop focus to document.body')
    assert.equal(afterTermEsc.inTerm, true, `[B.7 terminal focus-restore] focus lands inside active .term-root (got ${afterTermEsc.tag}.${afterTermEsc.cls})`)

    // (6) Item 3 + Round 5 B.6: Phone landscape (844x390) stays full page (not modal), Ctrl+,/Cmd+,
    //     opens settings in whichever presentation applies, AND crossing 820px locks only while dirty.
    await setViewport(844, 390, true)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"], .tabbar a[href="/settings"]')`, 'phone landscape settings entry')
    // B.6: Ctrl+, at 844x390 must open full-page settings (never do nothing)
    await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', ctrlKey: true, bubbles: true, cancelable: true }))`)
    await waitFor(`location.pathname === '/settings' || location.pathname.startsWith('/settings/')`, 'B.6 Ctrl+, opens full-page settings in landscape phone')
    assert.equal(await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`), false, '[844x390 B.6] Ctrl+, in landscape phone opens full-page, not modal')
    // Also Cmd+, at 844x390
    await spaNavigate('/hosts')
    await waitFor(`location.pathname === '/hosts'`, 'B.6 returned to /hosts for Cmd+, check')
    await evalJson(`window.dispatchEvent(new KeyboardEvent('keydown', { key: ',', metaKey: true, bubbles: true, cancelable: true }))`)
    await waitFor(`location.pathname === '/settings' || location.pathname.startsWith('/settings/')`, 'B.6 Cmd+, opens full-page settings in landscape phone')
    assert.equal(await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`), false, '[844x390 B.6] Cmd+, in landscape phone opens full-page, not modal')

    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"], .tabbar a[href="/settings"]')`, 'phone landscape settings entry click')
    await evalJson(`document.querySelector('.wb-rail a[href="/settings"], .tabbar a[href="/settings"]').click()`)
    await waitFor(`location.pathname === '/settings'`, 'phone landscape navigates to full-page /settings')
    const landscapeModal = await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`)
    assert.equal(landscapeModal, false, '[844x390 landscape] phone landscape must open full-page Settings, not modal')

    // Round 5 B.4: Full-page settings with NO draft immediately follows viewport across threshold.
    await setViewport(1024, 768, false)
    await spaNavigate('/settings')
    await waitFor(`document.querySelector('.page-settings-desktop .sm-nav-item')`, 'B.4 desktop full-page settings')
    await evalJson(`(() => {
      const navs = [...document.querySelectorAll('.page-settings-desktop .sm-nav-item')];
      navs.find((b) => /Account|账户/.test(b.textContent || ''))?.click();
    })()`)
    await waitFor(`document.querySelector('.page-settings-desktop #s-display')`, 'B.4 desktop Account without draft')
    await setViewport(390, 350, false)
    await waitFor(`!document.querySelector('.page-settings-desktop') && document.querySelector('.page-settings #s-display')`, 'B.4 clean full-page settings switches immediately to mobile layout on shrink')
    await setViewport(1024, 768, false)
    await waitFor(`document.querySelector('.page-settings-desktop #s-display')`, 'B.4 clean full-page settings switches immediately back to desktop layout on widen')

    // Crossing 390x844 -> 820x1180 on /settings/account preserves unsaved display name draft
    await setViewport(390, 844, true)
    await spaNavigate('/hosts')
    await waitFor(`location.pathname === '/hosts'`, 'left settings before phone draft check')
    await spaNavigate('/settings/account')
    await waitFor(`document.querySelector('.page-settings #s-display')`, 'phone full-page account display input')
    await evalJson(`(() => {
      const inp = document.getElementById('s-display');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, 'Unsaved Phone Draft');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await setViewport(820, 1180, true)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const phoneDraftAfterWiden = await evalJson(`({
      val: document.getElementById('s-display')?.value ?? null,
      modalOpen: Boolean(document.querySelector('.dialog.settings-modal')),
    })`)
    assert.equal(phoneDraftAfterWiden.modalOpen, false, '[390->820] widening while on full-page settings keeps full-page presentation')
    assert.equal(phoneDraftAfterWiden.val, 'Unsaved Phone Draft', '[390->820] crossing 820px must not lose unsaved full-page settings draft')

    // Reverse direction: desktop full-page /settings (1024x768) -> narrow (500x820) preserves unsaved draft
    await setViewport(1024, 768, false)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.dialog .btn-danger') || location.pathname === '/hosts'`, 'leave phone draft check')
    const hasLeaveConfirm = await evalJson(`Boolean(document.querySelector('.dialog .btn-danger'))`)
    if (hasLeaveConfirm) {
      await evalJson(`document.querySelector('.dialog .btn-danger').click()`)
      await waitFor(`location.pathname === '/hosts'`, 'confirmed leaving unsaved phone settings')
    }
    await spaNavigate('/settings')
    await waitFor(`document.querySelector('.page-settings-desktop .sm-nav-item')`, 'desktop full-page settings workbench')
    await evalJson(`(() => {
      const navs = [...document.querySelectorAll('.page-settings-desktop .sm-nav-item')];
      navs.find((b) => /Account|账户/.test(b.textContent || ''))?.click();
    })()`)
    await waitFor(`document.querySelector('.page-settings-desktop #s-display')`, 'desktop full-page account input')
    await evalJson(`(() => {
      const inp = document.getElementById('s-display');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, 'Unsaved Desktop Draft');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await setViewport(500, 820, false)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const deskDraftAfterNarrow = await evalJson(`document.getElementById('s-display')?.value ?? null`)
    assert.equal(deskDraftAfterNarrow, 'Unsaved Desktop Draft', '[1024->500] narrowing full-page desktop settings must not lose unsaved draft')

    // (6b) Round 7: Left rail drops admin icons (admin & member parity), Settings gear/tab highlights
    //      on /admin/*, command palette keeps admin entries without stale rail shortcuts, deep links
    //      work, and AdminBack returns to Settings Administration (desktop/tablet) or /settings (phone).
    const maybeShot = async (name) => {
      if (!shotsDirArg) return
      mkdirSync(shotsDirArg, { recursive: true })
      const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
    }
    const setRoleAndPrefs = async (role, lang, theme) => {
      await evalJson(`(async () => {
        await fetch('/api/_test/set-role', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ role: ${JSON.stringify(role)}, lang: ${JSON.stringify(lang)}, theme: ${JSON.stringify(theme)} }),
        });
        localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
        localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
        localStorage.setItem('corral.prefs', JSON.stringify({ theme: ${JSON.stringify(theme)}, onboardingDismissed: true }));
      })()`)
      await cdp('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: theme }],
      })
    }

    // Leave any unsaved desktop settings draft from earlier test cleanly first.
    await setViewport(1440, 900, false)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.dialog .btn-danger') || location.pathname === '/hosts'`, 'R7 leave previous draft')
    if (await evalJson(`Boolean(document.querySelector('.dialog .btn-danger'))`)) {
      await evalJson(`document.querySelector('.dialog .btn-danger').click()`)
      await waitFor(`location.pathname === '/hosts'`, 'R7 confirmed leaving previous draft')
    }

    const r7RailMatrix = [
      { label: '1440-light-en', w: 1440, h: 900, touch: false, lang: 'en', theme: 'light' },
      { label: '1024-dark-zh', w: 1024, h: 768, touch: false, lang: 'zh-CN', theme: 'dark' },
      { label: '820-touch-light-zh', w: 820, h: 1180, touch: true, lang: 'zh-CN', theme: 'light' },
    ]
    for (const cfg of r7RailMatrix) {
      // Compare admin vs member rail items at this viewport/theme/lang
      const railsByRole = {}
      for (const role of ['admin', 'member']) {
        await setRoleAndPrefs(role, cfg.lang, cfg.theme)
        await setViewport(cfg.w, cfg.h, cfg.touch)
        await navigateLiveApp('/')
        await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, `R7 ${cfg.label} ${role} rail`)
        const railInfo = await evalJson(`(() => {
          const rail = document.querySelector('.wb-rail');
          const keyLinks = [...rail.querySelectorAll('a[data-rail-key]')].map((a) => ({
            href: a.getAttribute('href'),
            badge: Boolean(a.querySelector('.wb-rail-badge')),
          }));
          const allHrefs = [...rail.querySelectorAll('a[href]')].map((a) => a.getAttribute('href'));
          return { keyLinks, allHrefs };
        })()`)
        railsByRole[role] = railInfo
        assert.deepEqual(
          railInfo.keyLinks.map((x) => x.href),
          ['/', '/inbox', '/t', '/hosts', '/recordings'],
          `[R7 ${cfg.label} ${role}] rail must only list non-admin navigation links`,
        )
        assert.equal(
          railInfo.allHrefs.some((h) => h && h.startsWith('/admin')),
          false,
          `[R7 ${cfg.label} ${role}] rail must not contain any /admin/* link`,
        )
        assert.equal(
          railInfo.keyLinks.filter((x) => x.href !== '/inbox' && x.badge).length,
          0,
          `[R7 ${cfg.label} ${role}] only Inbox carries a rail badge`,
        )
        if (cfg.label === '1440-light-en' || cfg.label === '1024-dark-zh') {
          await maybeShot(`r7-rail-${cfg.label}-${role}`)
        }

        // Check command palette admin entries for admin vs member
        await evalJson(`document.querySelector('.wb-rail button[aria-keyshortcuts]').click()`)
        await waitFor(`document.querySelector('.dialog.palette input[role="combobox"]')`, `R7 ${cfg.label} ${role} palette`)
        const searchTerm = cfg.lang === 'zh-CN' ? '管理' : 'Admin:'
        await evalJson(`(() => {
          const inp = document.querySelector('.dialog.palette input[role="combobox"]');
          const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
          setter.call(inp, ${JSON.stringify(searchTerm)});
          inp.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        const palEntries = await evalJson(`(() => {
          return [...document.querySelectorAll('.dialog.palette [role="option"]')].map((el) => ({
            text: (el.textContent || '').trim(),
            shortcut: (el.querySelector('.palette-kbd')?.textContent || '').trim(),
          }));
        })()`)
        if (role === 'admin') {
          const expectedTitles =
            cfg.lang === 'zh-CN'
              ? ['管理：用户', '管理：审计日志', '管理：系统设置']
              : ['Admin: Users', 'Admin: Audit log', 'Admin: System settings']
          for (const title of expectedTitles) {
            const hit = palEntries.find((e) => e.text.includes(title))
            assert.ok(hit, `[R7 ${cfg.label} admin] palette must include "${title}" (got ${JSON.stringify(palEntries)})`)
            assert.equal(hit.shortcut, '', `[R7 ${cfg.label} admin] "${title}" must not show a stale rail shortcut`)
          }
          if (cfg.lang === 'zh-CN') {
            // Confirm typing 用户管理 also finds Users in Chinese
            await evalJson(`(() => {
              const inp = document.querySelector('.dialog.palette input[role="combobox"]');
              const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
              setter.call(inp, '用户管理');
              inp.dispatchEvent(new Event('input', { bubbles: true }));
            })()`)
            await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
            const zhUsersFound = await evalJson(`[...document.querySelectorAll('.dialog.palette [role="option"]')].some((el) => (el.textContent || '').includes('管理：用户'))`)
            assert.equal(zhUsersFound, true, `[R7 ${cfg.label} admin] typing "用户管理" must match Users in palette`)
          }
          if (cfg.label === '1440-light-en' || cfg.label === '1024-dark-zh') {
            await maybeShot(`r7-palette-${cfg.label}-admin`)
          }
        } else {
          assert.equal(
            palEntries.some((e) => /Admin: Users|Admin: Audit log|Admin: System settings|管理：用户|管理：审计日志|管理：系统设置/.test(e.text)),
            false,
            `[R7 ${cfg.label} member] palette must hide admin entries (got ${JSON.stringify(palEntries)})`,
          )
        }
        await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
        await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
        await waitFor(`!document.querySelector('.dialog.palette')`, `R7 ${cfg.label} ${role} palette closed`)
      }
      assert.deepEqual(
        railsByRole.admin.allHrefs,
        railsByRole.member.allHrefs,
        `[R7 ${cfg.label}] admin and member must see identical rail links`,
      )

      // Admin deep links, Settings gear highlight, and AdminBack -> Settings modal Administration section
      await setRoleAndPrefs('admin', cfg.lang, cfg.theme)
      await setViewport(cfg.w, cfg.h, cfg.touch)
      for (const adminPath of ['/admin/users', '/admin/audit']) {
        await navigateLiveApp(adminPath)
        await waitFor(`location.pathname === ${JSON.stringify(adminPath)} && document.querySelector('.admin-back')`, `R7 ${cfg.label} ${adminPath}`)
        const adminState = await evalJson(`(() => {
          const rail = document.querySelector('.wb-rail');
          const activeHrefs = [...rail.querySelectorAll('a[aria-current="page"]')].map((a) => a.getAttribute('href'));
          const back = document.querySelector('.admin-back');
          const r = back.getBoundingClientRect();
          const afterCs = getComputedStyle(back, '::after');
          const topInset = parseFloat(afterCs.top) || 0;
          const leftInset = parseFloat(afterCs.left) || 0;
          const bottomInset = parseFloat(afterCs.bottom) || 0;
          const rightInset = parseFloat(afterCs.right) || 0;
          return {
            activeHrefs,
            backVisible: r.width > 0 && r.height > 0,
            hitW: r.width - leftInset - rightInset,
            hitH: r.height - topInset - bottomInset,
            overflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
          };
        })()`)
        assert.deepEqual(adminState.activeHrefs, ['/settings'], `[R7 ${cfg.label} ${adminPath}] rail must highlight Settings gear`)
        assert.equal(adminState.backVisible, true, `[R7 ${cfg.label} ${adminPath}] AdminBack must be visible`)
        assert.equal(adminState.overflowX, false, `[R7 ${cfg.label} ${adminPath}] no horizontal overflow`)
        if (cfg.touch) {
          assert.ok(adminState.hitW >= 43.5 && adminState.hitH >= 43.5, `[R7 ${cfg.label} ${adminPath}] AdminBack touch target >= 44x44 (got ${adminState.hitW}x${adminState.hitH})`)
        }
        await maybeShot(`r7-${adminPath.replace(/\//g, '-').slice(1)}-${cfg.label}`)

        // Click AdminBack -> opens Settings modal on Administration section (sysconf active & visible)
        await evalJson(`document.querySelector('.admin-back').click()`)
        await waitFor(`document.querySelector('.dialog.settings-modal .sm-group[data-settings-group="admin"]')`, `R7 ${cfg.label} ${adminPath} back opens Settings modal Administration`)
        const modalAdmin = await evalJson(`(() => {
          const modal = document.querySelector('.dialog.settings-modal');
          const nav = modal.querySelector('.sm-nav');
          const adminGroup = modal.querySelector('.sm-group[data-settings-group="admin"]');
          const cur = modal.querySelector('.sm-nav-item[aria-current="page"]');
          const navR = nav.getBoundingClientRect();
          const grpR = adminGroup.getBoundingClientRect();
          const curR = cur ? cur.getBoundingClientRect() : null;
          return {
            curInAdmin: Boolean(cur && adminGroup.contains(cur)),
            curText: (cur?.textContent || '').trim(),
            adminVisibleInNav: grpR.bottom > navR.top && grpR.top < navR.bottom,
            curVisibleInNav: Boolean(curR && curR.top >= navR.top - 1 && curR.bottom <= navR.bottom + 1),
          };
        })()`)
        assert.equal(modalAdmin.curInAdmin, true, `[R7 ${cfg.label} ${adminPath}] Back must land in Settings modal Administration section`)
        assert.equal(modalAdmin.adminVisibleInNav, true, `[R7 ${cfg.label} ${adminPath}] Administration section must be visible in modal nav`)
        assert.equal(modalAdmin.curVisibleInNav, true, `[R7 ${cfg.label} ${adminPath}] Active System settings nav item must stay scrolled into view`)
        if (adminPath === '/admin/users') {
          await maybeShot(`r7-back-modal-${cfg.label}`)
        }
        await evalJson(`document.querySelector('.dialog.settings-modal .sm-close')?.click()`)
        await waitFor(`!document.querySelector('.dialog.settings-modal')`, `R7 ${cfg.label} ${adminPath} modal closed`)
      }

      // User detail deep link (/admin/users/2) highlights Settings gear and goes back to /admin/users
      await navigateLiveApp('/admin/users/2')
      await waitFor(`location.pathname === '/admin/users/2' && document.querySelector('.admin-detail-page .page-head a[href="/admin/users"]')`, `R7 ${cfg.label} /admin/users/2`)
      const detailActive = await evalJson(`[...document.querySelectorAll('.wb-rail a[aria-current="page"]')].map((a) => a.getAttribute('href'))`)
      assert.deepEqual(detailActive, ['/settings'], `[R7 ${cfg.label} /admin/users/2] rail highlights Settings gear on user detail`)
      await evalJson(`document.querySelector('.admin-detail-page .page-head a[href="/admin/users"]').click()`)
      await waitFor(`location.pathname === '/admin/users'`, `R7 ${cfg.label} user detail back returns to /admin/users`)
    }

    // Verify palette admin actions actually navigate to /admin/users, /admin/audit, and open Settings sysconf
    await setRoleAndPrefs('admin', 'en', 'light')
    await setViewport(1440, 900, false)
    await navigateLiveApp('/')
    await waitFor(`document.querySelector('.wb-rail')`, 'R7 palette action nav start')
    const runPaletteAdmin = async (searchText, waitCond, label) => {
      await evalJson(`window.dispatchEvent(new Event('corral:open-palette'))`)
      await waitFor(`document.querySelector('.dialog.palette input[role="combobox"]')`, `${label} open`)
      await evalJson(`(() => {
        const inp = document.querySelector('.dialog.palette input[role="combobox"]');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, ${JSON.stringify(searchText)});
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`[...document.querySelectorAll('.dialog.palette [role="option"]')].some((el) => (el.textContent || '').includes(${JSON.stringify(searchText)}))`, `${label} match`)
      await evalJson(`[...document.querySelectorAll('.dialog.palette [role="option"]')].find((el) => (el.textContent || '').includes(${JSON.stringify(searchText)})).click()`)
      await waitFor(waitCond, `${label} navigated`)
    }
    await runPaletteAdmin('Admin: Users', `location.pathname === '/admin/users'`, 'R7 palette -> Users')
    await runPaletteAdmin('Admin: Audit log', `location.pathname === '/admin/audit'`, 'R7 palette -> Audit log')
    await runPaletteAdmin('Admin: System settings', `Boolean(document.querySelector('.dialog.settings-modal .sm-group[data-settings-group="admin"] .sm-nav-item[aria-current="page"]'))`, 'R7 palette -> System settings')
    await evalJson(`document.querySelector('.dialog.settings-modal .sm-close')?.click()`)
    await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'R7 palette sysconf modal closed')

    // Phone (390 touch, light/dark x zh/en): /admin/users and /admin/audit highlight Settings tab,
    // AdminBack navigates to /settings full page with Administration section, and member redirects away.
    for (const pCfg of [
      { label: '390-light-zh', lang: 'zh-CN', theme: 'light' },
      { label: '390-dark-en', lang: 'en', theme: 'dark' },
    ]) {
      await setRoleAndPrefs('admin', pCfg.lang, pCfg.theme)
      await setViewport(390, 844, true)
      for (const adminPath of ['/admin/users', '/admin/audit']) {
        await navigateLiveApp(adminPath)
        await waitFor(`location.pathname === ${JSON.stringify(adminPath)} && document.querySelector('.admin-back') && document.querySelector('.tabbar')`, `R7 ${pCfg.label} ${adminPath}`)
        const phoneState = await evalJson(`(() => {
          const tabs = [...document.querySelectorAll('.tabbar a[aria-current="page"]')].map((a) => a.getAttribute('href'));
          const back = document.querySelector('.admin-back');
          const r = back.getBoundingClientRect();
          return {
            activeTabs: tabs,
            backW: r.width,
            backH: r.height,
            overflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
          };
        })()`)
        assert.deepEqual(phoneState.activeTabs, ['/settings'], `[R7 ${pCfg.label} ${adminPath}] phone tabbar must highlight Settings tab`)
        assert.ok(phoneState.backW >= 43.5 && phoneState.backH >= 43.5, `[R7 ${pCfg.label} ${adminPath}] phone AdminBack >= 44x44 (got ${phoneState.backW}x${phoneState.backH})`)
        assert.equal(phoneState.overflowX, false, `[R7 ${pCfg.label} ${adminPath}] phone no horizontal overflow`)
        await maybeShot(`r7-${adminPath.replace(/\//g, '-').slice(1)}-${pCfg.label}`)

        await evalJson(`document.querySelector('.admin-back').click()`)
        await waitFor(`location.pathname === '/settings' && document.querySelector('[data-settings-section="admin"]')`, `R7 ${pCfg.label} ${adminPath} back to phone /settings`)
        const modalOpenOnPhone = await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`)
        assert.equal(modalOpenOnPhone, false, `[R7 ${pCfg.label} ${adminPath}] phone back must open full-page /settings, not modal`)
      }
      await maybeShot(`r7-phone-settings-${pCfg.label}`)
    }

    // Member deep-link to /admin/users redirects to /
    await setRoleAndPrefs('member', 'en', 'light')
    await setViewport(1024, 768, false)
    await navigateLiveApp('/admin/users')
    await waitFor(`location.pathname === '/' || location.pathname === '/agents'`, 'R7 member redirected from /admin/users to /')

    // Restore admin / en / light before Round 8 review4 checks & (7) B.1 logout test
    await setRoleAndPrefs('admin', 'en', 'light')
    await setViewport(1440, 900, false)
    await navigateLiveApp('/')
    await waitFor(`document.querySelector('.wb-rail-me')`, 'R7 restored admin before R8')

    // (6c) Round 8 (review4 findings 1-6) live Chromium checks:
    //   1) Hidden tab does NOT fire onShown / mark seen while document.visibilityState === 'hidden'
    //   2) Widening viewport invalidates cached toast heights so a card that now fits appears
    //   3) Short screen (390x380) no_sqlite3 conversation shows status title from top (never scrolled off)
    //   4) Desktop /admin/settings deep link highlights Settings gear (not Hosts), keeps sensible URL,
    //      and navigating to /admin/users from inside modal does not get overwritten by /
    //   5) Read-only pi agent with status=ready & 0 entries uses read-only copy (not "Send a message below")
    //   6) Failed mark-seen POST retries with bounded backoff and re-poll recovers without duplicating toast
    {
      // R8-4: Desktop 1440x900 /admin/settings deep link
      await setViewport(1440, 900, false)
      await navigateLiveApp('/admin/settings')
      await waitFor(`document.querySelector('.dialog.settings-modal .sm-group[data-settings-group="admin"]')`, 'R8-4 desktop /admin/settings modal')
      const r8Deep = await evalJson(`({
        pathname: location.pathname,
        activeRail: [...document.querySelectorAll('.wb-rail a[aria-current="page"]')].map((a) => a.getAttribute('href')),
      })`)
      assert.equal(r8Deep.pathname, '/admin/settings', '[R8-4] desktop /admin/settings keeps sensible URL while modal is open')
      assert.deepEqual(r8Deep.activeRail, ['/settings'], '[R8-4] desktop /admin/settings highlights Settings gear, not Hosts')
      await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
      await waitFor(`!document.querySelector('.dialog.settings-modal') && (location.pathname === '/' || location.pathname === '/agents')`, 'R8-4 desktop /admin/settings closes to /')
      const r8AfterClose = await evalJson(`[...document.querySelectorAll('.wb-rail a[aria-current="page"]')].map((a) => a.getAttribute('href'))`)
      assert.deepEqual(r8AfterClose, ['/'], '[R8-4] closing /admin/settings modal returns rail highlight to Hosts')

      // Navigating from /admin/settings modal to Users (/admin/users) must not be clobbered by /
      await spaNavigate('/admin/settings')
      await waitFor(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]')`, 'R8-4 /admin/settings Users link')
      await evalJson(`document.querySelector('.dialog.settings-modal a[href="/admin/users"]').click()`)
      await waitFor(`!document.querySelector('.dialog.settings-modal') && location.pathname === '/admin/users'`, 'R8-4 modal link lands on /admin/users')
      await new Promise((r) => setTimeout(r, 60))
      assert.equal(await evalJson(`location.pathname`), '/admin/users', '[R8-4] modal link to /admin/users is not overwritten by /')

      // R8-1: Hidden tab suppresses onShown / mark-seen until tab becomes visible
      await navigateLiveApp('/hosts')
      await waitFor(`document.querySelector('.wb-rail')`, 'R8-1 hosts page ready')
      await evalJson(`(async () => {
        window.__corralToastHold = true;
        window.dispatchEvent(new Event('corral.toastHoldChange'));
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 0`, 'R8-1 clean toast stack')
      const r8VisFetchBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
      await evalJson(`(async () => {
        window.__r8VisDesc = Object.getOwnPropertyDescriptor(Document.prototype, 'visibilityState') || Object.getOwnPropertyDescriptor(document, 'visibilityState');
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
        document.dispatchEvent(new Event('visibilitychange'));
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 203,
              host_id: 5,
              host_name: 'prod-server-05',
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${r8VisFetchBefore}`, 'R8-1 hidden notice fetched')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 120))))`)
      const seenWhileHidden = await evalJson(`(async () => (await (await fetch('/api/_test/seen-corrald-notices')).json()).ids)()`)
      assert.equal(seenWhileHidden.includes(203), false, '[R8-1] notice arriving while tab is hidden MUST NOT be marked seen')
      assert.equal(
        await evalJson(`document.querySelectorAll('.toasts > .toast').length`),
        0,
        '[R8-1] notice arriving while tab is hidden MUST NOT render prematurely before tab is visible',
      )
      await evalJson(`(() => {
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
        document.dispatchEvent(new Event('visibilitychange'));
        if (window.__r8VisDesc) {
          delete document.visibilityState;
        }
        delete window.__r8VisDesc;
      })()`)
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(203)`, 'R8-1 notice marked seen once tab becomes visible')

      // R8-2: Widening viewport invalidates cached toast height so a card that now fits appears
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 0`, 'R8-2 clean toast stack')
      // At 390x300 (mouse/desktop-like short window), a very long hostname wraps taller than availableH (~220px)
      await setViewport(390, 300, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 60))))`)
      const r8WideFetchBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
      const longHost =
        'prod-cluster-eu-west-super-long-hostname-node-alpha-beta-gamma-delta-epsilon-zeta-eta-theta-' +
        'iota-kappa-lambda-mu-nu-xi-omicron-pi-rho-sigma-tau-upsilon-phi-chi-psi-omega-' +
        '001-002-003-004-005-006-007-008-009-010-011-012-013-014-015-016-017-018-019-020-' +
        '021-022-023-024-025-026-027-028-029-030-031-032-033-034-035-036-037-038-039-040'
      await evalJson(`(async () => {
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 204,
              host_id: 6,
              host_name: ${JSON.stringify(longHost)},
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${r8WideFetchBefore}`, 'R8-2 long-host notice fetched')
      await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 1`, 'R8-2 long-host notice queued')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 100))))`)
      const at390x300 = await evalJson(`(async () => {
        const seen = await (await fetch('/api/_test/seen-corrald-notices')).json();
        return {
          cards: document.querySelectorAll('.toasts > .toast').length,
          seen204: seen.ids.includes(204),
          dbg: window.__corralToastDebug?.() ?? null,
        };
      })()`)
      assert.equal(at390x300.cards, 0, `[R8-2] long-host notice overflows 390x300 and stays clipped (got ${JSON.stringify(at390x300)})`)
      assert.equal(at390x300.seen204, false, '[R8-2] clipped long-host notice must not be marked seen at 390x300')
      // Widen ONLY width to 600px while keeping height identical (300px) -> cached height invalidated, card now fits & appears!
      await setViewport(600, 300, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R8-2 widened 600x300 reveals fitting card')
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(204)`, 'R8-2 widened card marked seen once visible')

      // R8-6: Failed mark-seen POST retries with bounded backoff, and re-poll recovers without duplicating toast
      await setViewport(1024, 768, false)
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
        await fetch('/api/_test/fail-next-seen', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ count: 2, status: 503 }),
        });
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 205,
              host_id: 7,
              host_name: 'prod-server-07',
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R8-6 retry notice visible')
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(205)`, 'R8-6 mark-seen succeeded after 503 retries')
      const retryReqs = await evalJson(`(async () => (await (await fetch('/api/_test/seen-corrald-requests')).json()).requests)()`)
      const reqs205 = retryReqs.filter((r) => Array.isArray(r.ids) && r.ids.includes(205))
      assert.equal(reqs205.filter((r) => r.status === 503).length, 2, `[R8-6] expected 2 injected 503 failures before retry success (got ${JSON.stringify(reqs205)})`)
      assert.equal(reqs205.filter((r) => r.status === 200).length, 1, `[R8-6] expected retry to succeed with 200 (got ${JSON.stringify(reqs205)})`)

      // Re-poll while server still reports already-displayed notice 205 as unseen -> re-submits seen without spawning duplicate toast
      await evalJson(`(async () => {
        await fetch('/api/_test/reset-seen-corrald-notices');
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(205)`, 'R8-6 re-poll re-submits seen for already-displayed notice')
      assert.equal(
        await evalJson(`document.querySelectorAll('.toasts > .toast').length`),
        1,
        '[R8-6] re-poll must not duplicate an already-enqueued toast',
      )

      // R8-3: Short screen (390x380) no_sqlite3 conversation shows status title & start of body from top
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
      })()`)
      await setViewport(390, 380, true)
      await navigateLiveApp('/agents?s=a1b2c3d4&pane=pane-sqlite')
      await waitFor(`document.querySelector('.convo-body .convo-state-title')`, 'R8-3 short-screen no_sqlite3 state')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 80))))`)
      const shortConvo = await evalJson(`(() => {
        const body = document.querySelector('.convo-body');
        const state = body.querySelector('.convo-state');
        const title = body.querySelector('.convo-state-title');
        const desc = body.querySelector('.convo-state-desc');
        const bR = body.getBoundingClientRect();
        const tR = title.getBoundingClientRect();
        const dR = desc.getBoundingClientRect();
        return {
          scrollTop: Math.round(body.scrollTop),
          scrollHeight: Math.round(body.scrollHeight),
          clientHeight: Math.round(body.clientHeight),
          stateH: Math.round(state.getBoundingClientRect().height),
          bodyTop: Math.round(bR.top),
          titleTop: Math.round(tR.top),
          titleBottom: Math.round(tR.bottom),
          descTop: Math.round(dR.top),
          titleText: (title.textContent || '').trim(),
          descText: (desc.textContent || '').trim(),
        };
      })()`)
      assert.equal(shortConvo.scrollTop, 0, `[R8-3] short-screen no_sqlite3 must start at scrollTop=0 (got ${JSON.stringify(shortConvo)})`)
      assert.ok(shortConvo.titleTop >= shortConvo.bodyTop - 1, `[R8-3] status title must not be scrolled above .convo-body (${shortConvo.titleTop} >= ${shortConvo.bodyTop})`)
      assert.ok(shortConvo.descTop >= shortConvo.bodyTop - 1, `[R8-3] status description start must be visible (${shortConvo.descTop} >= ${shortConvo.bodyTop})`)
      assert.match(shortConvo.descText, /sqlite3/i, '[R8-3] rendered no_sqlite3 state copy')

      // R8-5: Read-only pi agent with status=ready and 0 entries uses read-only wording (not "Send a message below")
      await setViewport(1024, 768, false)
      await navigateLiveApp('/agents?s=a1b2c3d4&pane=pane-pi')
      await waitFor(`document.querySelector('.convo-body .convo-state-desc') && document.querySelector('.composer-readonly')`, 'R8-5 empty ready pi session')
      const piEmpty = await evalJson(`({
        title: (document.querySelector('.convo-body .convo-state-title')?.textContent || '').trim(),
        desc: (document.querySelector('.convo-body .convo-state-desc')?.textContent || '').trim(),
        composerReadonly: (document.querySelector('.composer-readonly-text')?.textContent || '').trim(),
        hasTextarea: Boolean(document.querySelector('.composer textarea')),
      })`)
      assert.doesNotMatch(piEmpty.desc, /Send a message below|在下方输入第一条消息/i, `[R8-5] read-only pi empty state must not tell user to type below (got "${piEmpty.desc}")`)
      assert.match(piEmpty.desc, /This pi session has no messages yet|这个 pi 会话还没有消息/i, `[R8-5] pi empty state uses pi read-only copy (got "${piEmpty.desc}")`)
      assert.equal(piEmpty.hasTextarea, false, '[R8-5] pi session has no message textarea below')
      assert.ok(piEmpty.composerReadonly.length > 0, '[R8-5] pi read-only bar rendered below')
    }
    } // end if (!onlyR9)

      const maybeShotR9 = async (name) => {
        if (!shotsDirArg) return
        mkdirSync(shotsDirArg, { recursive: true })
        const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
        writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
      }
      await setViewport(1440, 900, false)
      await navigateLiveApp('/', { warmup: onlyR9 })
      await evalJson(`(() => {
        localStorage.removeItem('corral.u.1.agentsPick');
        localStorage.removeItem('corral.u.1.agentTabs');
        localStorage.removeItem('corral.u.1.tabOrder2');
      })()`)

      // ======================================================================
      // Round 9: "My messages" & "Search" panel boundary + 4 review5 leftovers
      // ======================================================================

      // R9-1: "My messages" panel (390x844 phone sheet, 820x1180 tablet overlay, 1440x900 desktop overlay)
      // in light and dark mode, plus "Search the conversation" panel parity.
      // Keep pane-1 idle during R9-1 overlay checks so InlineReply's 3.5s empty-screen
      // fallback timer never expands the dock mid-search on short viewports.
      await fetch(`${appBaseUrl}/api/_test/set-sessions`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ pane1Status: 'idle' }),
      })
      const waitConvoGeometryStable = async (requirePanel, requireTarget) =>
        evalJson(`(async () => {
          const snap = () => {
            const panel = document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)');
            const sc = document.querySelector('.convo-scroll');
            const target = document.querySelector('.convo-found');
            if (!sc) return null;
            if (${requirePanel ? 'true' : 'false'} && !panel) return null;
            if (${requireTarget ? 'true' : 'false'} && !target) return null;
            const pr = panel ? panel.getBoundingClientRect() : null;
            const sr = sc.getBoundingClientRect();
            const tr = target ? target.getBoundingClientRect() : null;
            return {
              panelBottom: pr ? Math.round(pr.bottom) : null,
              scrollTopEdge: Math.round(sr.top),
              scrollBottom: Math.round(sr.bottom),
              scrollTop: Math.round(sc.scrollTop),
              padTop: sc.style.paddingTop,
              padBottom: sc.style.paddingBottom,
              targetTop: tr ? Math.round(tr.top) : null,
              targetBottom: tr ? Math.round(tr.bottom) : null,
            };
          };
          const same = (a, b) =>
            a &&
            b &&
            a.panelBottom === b.panelBottom &&
            a.scrollTopEdge === b.scrollTopEdge &&
            a.scrollBottom === b.scrollBottom &&
            a.scrollTop === b.scrollTop &&
            a.padTop === b.padTop &&
            a.padBottom === b.padBottom &&
            a.targetTop === b.targetTop &&
            a.targetBottom === b.targetBottom;
          const nextFrame = () => new Promise((r) => requestAnimationFrame(r));
          const deadline = performance.now() + 5000;
          let prev = null;
          while (performance.now() < deadline) {
            await nextFrame();
            const cur = snap();
            if (same(prev, cur)) return cur;
            prev = cur;
          }
          return prev;
        })()`)
      const setViewportAndTheme = async (w, h, touch, theme) => {
        await evalJson(`(async () => {
          await fetch('/api/_test/set-role', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ role: 'admin', lang: 'en', theme: ${JSON.stringify(theme)} }),
          });
          localStorage.setItem('corral.lang', 'en');
          localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
          localStorage.setItem('corral.prefs', JSON.stringify({ theme: ${JSON.stringify(theme)}, onboardingDismissed: true }));
          localStorage.removeItem('corral.u.1.agentsPick');
          localStorage.removeItem('corral.u.1.agentTabs');
        })()`)
        await cdp('Emulation.setDeviceMetricsOverride', {
          width: w,
          height: h,
          deviceScaleFactor: touch ? 2 : 1,
          mobile: touch,
        })
        await cdp('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
        await cdp('Emulation.setEmulatedMedia', {
          features: [
            { name: 'prefers-color-scheme', value: theme },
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
          ],
        })
        await waitViewportReady(evalJson, w, h, { mobile: touch })
      }

      const openConvoMenuAndClick = async (pattern, label) => {
        for (let attempt = 0; attempt < 6; attempt++) {
          await waitFor(`Boolean(document.querySelector('.convo-bar-more'))`, `${label} more btn`)
          await evalJson(`document.querySelector('.convo-bar-more').click()`)
          for (let poll = 0; poll < 15; poll++) {
            const clicked = await evalJson(`(() => {
              const re = new RegExp(${JSON.stringify(pattern)});
              const item = [...document.querySelectorAll('[role="menuitem"]')].find((el) => re.test(el.textContent || ''));
              if (!item) return false;
              item.click();
              return true;
            })()`)
            if (clicked) return
            await evalJson(`new Promise((r) => setTimeout(r, 25))`)
          }
        }
        throw new Error(`failed to open convo menu and click ${label}`)
      }

      const panelViewports = [
        { w: 390, h: 844, touch: true, label: '390x844', isPhone: true },
        { w: 820, h: 1180, touch: false, label: '820x1180', isPhone: false },
        { w: 1440, h: 900, touch: false, label: '1440x900', isPhone: false },
      ]
      for (const vp of panelViewports) {
        for (const theme of ['light', 'dark']) {
          await setViewportAndTheme(vp.w, vp.h, vp.touch, theme)
          await navigateLiveApp('/agents?s=sess-1&pane=pane-1')
          await waitFor(
            `document.querySelector('.convo-bar-more') && document.querySelectorAll('.convo-user').length >= 1`,
            `R9-1 convo ready (${vp.label} ${theme})`,
          )
          await openConvoMenuAndClick('My messages|我发过的消息', `R9-1 turns menu item (${vp.label} ${theme})`)
          await waitFor(
            `document.querySelector('.convo-overlay-panel.convo-turns') && document.querySelectorAll('.convo-overlay-panel.convo-turns .convo-turn').length === 12`,
            `R9-1 turns panel loaded (${vp.label} ${theme})`,
          )
          await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 80))))`)
          const turnsMetrics = await evalJson(`(() => {
            const convo = document.querySelector('.convo');
            const bar = document.querySelector('.convo-bar');
            const body = document.querySelector('.convo-body');
            const scrim = document.querySelector('.convo-overlay-back');
            const panel = document.querySelector('.convo-overlay-panel.convo-turns');
            const head = panel.querySelector('.convo-overlay-head');
            const title = panel.querySelector('.convo-overlay-title');
            const closeBtn = panel.querySelector('.convo-overlay-close');
            const input = panel.querySelector('.convo-search-input');
            const hits = panel.querySelector('.convo-search-hits');
            const convoCs = getComputedStyle(convo);
            const panelCs = getComputedStyle(panel);
            const scrimCs = getComputedStyle(scrim);
            const pr = panel.getBoundingClientRect();
            const br = bar.getBoundingClientRect();
            const bodyR = body.getBoundingClientRect();
            const sr = scrim.getBoundingClientRect();
            const hr = head.getBoundingClientRect();
            const tr = title.getBoundingClientRect();
            const cr = closeBtn.getBoundingClientRect();
            return {
              vw: window.innerWidth,
              vh: window.innerHeight,
              role: panel.getAttribute('role'),
              ariaModal: panel.getAttribute('aria-modal'),
              convoBg: convoCs.backgroundColor,
              panelBg: panelCs.backgroundColor,
              borderTopW: parseFloat(panelCs.borderTopWidth) || 0,
              boxShadow: panelCs.boxShadow,
              radiusTL: parseFloat(panelCs.borderTopLeftRadius) || 0,
              radiusBL: parseFloat(panelCs.borderBottomLeftRadius) || 0,
              scrimBg: scrimCs.backgroundColor,
              scrimW: Math.round(sr.width),
              scrimH: Math.round(sr.height),
              panelRect: { left: Math.round(pr.left), right: Math.round(pr.right), top: Math.round(pr.top), bottom: Math.round(pr.bottom), width: Math.round(pr.width), height: Math.round(pr.height) },
              barBottom: Math.round(br.bottom),
              bodyRect: { left: Math.round(bodyR.left), right: Math.round(bodyR.right), top: Math.round(bodyR.top), bottom: Math.round(bodyR.bottom) },
              titleAndCloseSameRow: Math.abs((tr.top + tr.bottom) / 2 - (cr.top + cr.bottom) / 2) <= 4 && tr.right < cr.left,
              headHeight: Math.round(hr.height),
              hitsScrollable: hits.scrollHeight > hits.clientHeight || hits.clientHeight > 0,
              hitsOverflowY: getComputedStyle(hits).overflowY,
              focusInsidePanel: panel.contains(document.activeElement),
              focusIsInput: document.activeElement === input,
            };
          })()`)
          const ctx = `[R9-1 turns ${vp.label} ${theme}]`
          assert.equal(turnsMetrics.role, 'dialog', `${ctx} panel has role="dialog"`)
          assert.equal(turnsMetrics.ariaModal, 'true', `${ctx} panel has aria-modal="true"`)
          assert.notEqual(turnsMetrics.panelBg, turnsMetrics.convoBg, `${ctx} panel has distinct background token (${turnsMetrics.panelBg} vs ${turnsMetrics.convoBg})`)
          assert.ok(turnsMetrics.borderTopW >= 1, `${ctx} panel has visible border`)
          assert.ok(turnsMetrics.boxShadow && turnsMetrics.boxShadow !== 'none', `${ctx} panel has box-shadow`)
          assert.ok(turnsMetrics.radiusTL >= 12, `${ctx} panel has rounded top corners (got ${turnsMetrics.radiusTL})`)
          assert.notEqual(turnsMetrics.scrimBg, 'rgba(0, 0, 0, 0)', `${ctx} scrim dims background`)
          assert.ok(turnsMetrics.scrimW >= 300 && turnsMetrics.scrimH >= 300, `${ctx} scrim covers conversation`)
          assert.equal(turnsMetrics.titleAndCloseSameRow, true, `${ctx} header row holds title and close button`)
          assert.equal(turnsMetrics.hitsOverflowY, 'auto', `${ctx} message list scrolls internally`)
          assert.equal(turnsMetrics.focusInsidePanel, true, `${ctx} focus moves into panel on open`)
          assert.equal(turnsMetrics.focusIsInput, true, `${ctx} focus lands on filter input`)
          assert.ok(
            turnsMetrics.panelRect.left >= -1 &&
              turnsMetrics.panelRect.right <= turnsMetrics.vw + 1 &&
              turnsMetrics.panelRect.top >= -1 &&
              turnsMetrics.panelRect.bottom <= turnsMetrics.vh + 1,
            `${ctx} panel stays inside viewport (${JSON.stringify(turnsMetrics.panelRect)})`,
          )
          if (vp.isPhone) {
            assert.ok(Math.abs(turnsMetrics.panelRect.bottom - turnsMetrics.vh) <= 2, `${ctx} phone opens as bottom sheet`)
            assert.ok(turnsMetrics.radiusTL >= 16 && turnsMetrics.radiusBL === 0, `${ctx} phone bottom sheet has rounded top corners only`)
          } else {
            assert.ok(turnsMetrics.panelRect.top >= turnsMetrics.barBottom, `${ctx} desktop/tablet overlay sits under header`)
            assert.ok(turnsMetrics.panelRect.left > turnsMetrics.bodyRect.left + 4, `${ctx} overlay inset from left edge`)
            assert.ok(turnsMetrics.panelRect.right < turnsMetrics.bodyRect.right - 4, `${ctx} overlay inset from right edge`)
            assert.ok(turnsMetrics.radiusBL >= 12, `${ctx} desktop/tablet overlay has rounded bottom corners`)
          }

          await maybeShotR9(`turns-panel-${vp.label}-${theme}`)

          // Esc closes and returns focus to .convo-bar-more
          await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await waitFor(`!document.querySelector('.convo-overlay-panel.convo-turns')`, `${ctx} Esc closes panel`)
          const focusAfterEsc = await evalJson(`document.activeElement?.classList?.contains('convo-bar-more') ?? false`)
          assert.equal(focusAfterEsc, true, `${ctx} Esc returns focus to header menu button`)

          // Reopen and verify click outside (on scrim) closes and returns focus
          await openConvoMenuAndClick('My messages|我发过的消息', `${ctx} reopen menu`)
          await waitFor(`document.querySelector('.convo-overlay-panel.convo-turns')`, `${ctx} reopened turns panel`)
          await evalJson(`document.querySelector('.convo-overlay-back').click()`)
          await waitFor(`!document.querySelector('.convo-overlay-panel.convo-turns')`, `${ctx} scrim click closes panel`)
          const focusAfterScrim = await evalJson(`document.activeElement?.classList?.contains('convo-bar-more') ?? false`)
          assert.equal(focusAfterScrim, true, `${ctx} scrim click returns focus to header menu button`)
        }
      }

      // Verify in-conversation search (ConvoSearchPanel) uses the exact same boundary & focus behavior (desktop dark, already mounted)
      await openConvoMenuAndClick('Search the conversation|在对话里搜索', 'R9-1 search menu item')
      await waitFor(`document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)')`, 'R9-1 search panel open')
      const searchMetrics = await evalJson(`(() => {
        const convo = document.querySelector('.convo');
        const panel = document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)');
        const scrim = document.querySelector('.convo-overlay-back');
        const input = panel.querySelector('.convo-search-input');
        const navBtns = [...panel.querySelectorAll('.convo-search-nav')];
        const ir = input.getBoundingClientRect();
        return {
          distinctBg: getComputedStyle(panel).backgroundColor !== getComputedStyle(convo).backgroundColor,
          hasShadow: getComputedStyle(panel).boxShadow !== 'none',
          hasScrim: Boolean(scrim && getComputedStyle(scrim).backgroundColor !== 'rgba(0, 0, 0, 0)'),
          hasHead: Boolean(panel.querySelector('.convo-overlay-head .convo-overlay-title') && panel.querySelector('.convo-overlay-head .convo-overlay-close')),
          focusInInput: document.activeElement === input,
          sameRowHeights: navBtns.length === 2 && navBtns.every((b) => Math.abs(b.getBoundingClientRect().height - ir.height) <= 1),
        };
      })()`)
      assert.equal(searchMetrics.distinctBg, true, '[R9-1 search] distinct surface background')
      assert.equal(searchMetrics.hasShadow, true, '[R9-1 search] has shadow')
      assert.equal(searchMetrics.hasScrim, true, '[R9-1 search] dims conversation behind it')
      assert.equal(searchMetrics.hasHead, true, '[R9-1 search] has header row with title and close button')
      assert.equal(searchMetrics.focusInInput, true, '[R9-1 search] focuses search input on open')
      assert.equal(searchMetrics.sameRowHeights, true, '[R9-1 search] input and prev/next buttons have equal height')

      // R9-1b (Fix 3): Esc during IME composition (isComposing or keyCode 229) must NOT close the panel
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }));
        const ev229 = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
        Object.defineProperty(ev229, 'keyCode', { value: 229 });
        input.dispatchEvent(ev229);
      })()`)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
      assert.equal(
        await evalJson(`Boolean(document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)'))`),
        true,
        '[R9-1b IME] Esc during IME composition must not close search panel',
      )

      // R9-1c (Fix 2 + Round 3 Item 3a): Picking a search hit closes the panel first, and an immediate wheel
      // event on .convo-scroll right after the click must NOT cancel the jump or highlight.
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(input, 'DemoSpeech');
        input.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 1`, 'R9-1c search hit rendered')
      await evalJson(`(() => {
        document.querySelector('.convo-overlay-panel .convo-search-hit').click();
        const sc = document.querySelector('.convo-scroll');
        sc?.dispatchEvent(new WheelEvent('wheel', { deltaY: 120, bubbles: true, cancelable: true }));
      })()`)
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1c picking search hit closes panel')
      await waitFor(`Boolean(document.querySelector('.convo-found'))`, 'R9-1c search target highlighted even after immediate wheel event')
      const searchPickVis = await evalJson(`(() => {
        const sc = document.querySelector('.convo-scroll');
        const target = document.querySelector('.convo-found');
        const sr = sc.getBoundingClientRect();
        const tr = target.getBoundingClientRect();
        return {
          overlayGone: !document.querySelector('.convo-overlay-panel'),
          inView: tr.top >= sr.top - 2 && tr.top < sr.bottom - 20,
        };
      })()`)
      assert.equal(searchPickVis.overlayGone, true, '[R9-1c search] overlay closed before highlight')
      assert.equal(searchPickVis.inView, true, '[R9-1c search] jumped target is unobstructed inside scroll viewport')

      // R9-1e (Round 3 Item 3b): On a short window (1440x540), Enter / ArrowDown / Next inside the search box
      // keep the panel open AND scroll the highlighted target into the visible area BELOW the panel.
      await setViewportAndTheme(1440, 540, false, 'dark')
      await navigateLiveApp('/agents?s=sess-1&pane=pane-1')
      await waitFor(
        `document.querySelector('.convo-bar-more') && document.querySelectorAll('.convo-user').length >= 1`,
        'R9-1e convo ready at 1440x540',
      )
      await waitConvoGeometryStable(false, false)
      await openConvoMenuAndClick('Search the conversation|在对话里搜索', 'R9-1e short-window search')
      await waitFor(`document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)')`, 'R9-1e search panel open')
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(input, 'checkpoint');
        input.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 2`, 'R9-1e search hits rendered')
      await waitConvoGeometryStable(true, false)
      // Step with Enter, ArrowDown, and Next button (keeps panel open) to reach the later hit (turn 8)
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
      })()`)
      await waitFor(`Boolean(document.querySelector('.convo-found'))`, 'R9-1e Enter highlighted first hit')
      await waitConvoGeometryStable(true, true)
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        input.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
      })()`)
      await waitFor(
        `document.querySelectorAll('.convo-overlay-panel .convo-search-hit')[1]?.getAttribute('aria-current') === 'true'`,
        'R9-1e ArrowDown moved to hit 1',
      )
      await waitConvoGeometryStable(true, true)
      await evalJson(`(() => {
        const navs = document.querySelectorAll('.convo-overlay-panel .convo-search-nav');
        navs[1]?.click();
      })()`)
      await waitFor(
        `/Export the best checkpoint/.test(document.querySelector('.convo-found')?.textContent || '')`,
        'R9-1e Next highlighted later checkpoint hit (turn 8)',
      )
      await waitConvoGeometryStable(true, true)
      const shortStepMetrics = await evalJson(`(() => {
        const panel = document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)');
        const sc = document.querySelector('.convo-scroll');
        const target = document.querySelector('.convo-found');
        if (!panel || !sc || !target) return { ok: false };
        const pr = panel.getBoundingClientRect();
        const sr = sc.getBoundingClientRect();
        const tr = target.getBoundingClientRect();
        return {
          ok: true,
          panelOpen: true,
          panelBottom: Math.round(pr.bottom),
          scrollBottom: Math.round(sr.bottom),
          targetTop: Math.round(tr.top),
          belowPanel: tr.top >= pr.bottom - 2,
          aboveScrollBottom: tr.top < sr.bottom - 12,
        };
      })()`)
      assert.equal(shortStepMetrics.ok, true, `[R9-1e] panel stayed open and highlighted hit (${JSON.stringify(shortStepMetrics)})`)
      assert.equal(
        shortStepMetrics.belowPanel && shortStepMetrics.aboveScrollBottom,
        true,
        `[R9-1e] Enter/Next navigation on short window must place target in visible area below panel (${JSON.stringify(shortStepMetrics)})`,
      )
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1e closed search panel')

      // R9-1f (Leftover Item 2): Searching the VERY FIRST message on 1440x540 — Enter, ArrowDown/ArrowUp,
      // Prev/Next buttons, and clicking the result must ALL place the first message below the overlay panel
      // (never hidden behind it even when already scrolled to top).
      await openConvoMenuAndClick('Search the conversation|在对话里搜索', 'R9-1f first-message search')
      await waitFor(`document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)')`, 'R9-1f search panel open')
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(input, 'DemoSpeech');
        input.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 1`, 'R9-1f DemoSpeech hit rendered')
      await waitConvoGeometryStable(true, false)
      const assertFirstMsgVisibleBelowOverlay = async (triggerLabel, expectedHitIdx, expectAssistant) => {
        await waitFor(
          `document.querySelectorAll('.convo-overlay-panel .convo-search-hit')[${expectedHitIdx}]?.getAttribute('aria-current') === 'true'`,
          `R9-1f (${triggerLabel}) active hit index ${expectedHitIdx}`,
        )
        const targetCond = expectAssistant
          ? `/Understood\\. Working on:.*DemoSpeech/.test(document.querySelector('.convo-found')?.textContent || '')`
          : `/DemoSpeech/.test(document.querySelector('.convo-found')?.textContent || '') && !/Understood\\. Working on:/.test(document.querySelector('.convo-found')?.textContent || '')`
        await waitFor(targetCond, `R9-1f (${triggerLabel}) highlighted expected DemoSpeech message`)
        await waitConvoGeometryStable(true, true)
        const m = await evalJson(`(() => {
          const panel = document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)');
          const sc = document.querySelector('.convo-scroll');
          const target = document.querySelector('.convo-found');
          if (!panel || !sc || !target) return { ok: false };
          const pr = panel.getBoundingClientRect();
          const sr = sc.getBoundingClientRect();
          const tr = target.getBoundingClientRect();
          return {
            ok: true,
            panelBottom: Math.round(pr.bottom),
            scrollTopEdge: Math.round(sr.top),
            scrollBottom: Math.round(sr.bottom),
            targetTop: Math.round(tr.top),
            targetBottom: Math.round(tr.bottom),
            belowPanel: tr.top >= pr.bottom - 2,
            insideScroll: tr.top < sr.bottom - 12,
          };
        })()`)
        assert.equal(m.ok, true, `[R9-1f ${triggerLabel}] panel open and first message highlighted (${JSON.stringify(m)})`)
        assert.equal(
          m.belowPanel && m.insideScroll,
          true,
          `[R9-1f ${triggerLabel}] first message must sit below overlay panel in visible area (${JSON.stringify(m)})`,
        )
      }
      // 1) Enter -> hit 0 (very first user message)
      await evalJson(`document.querySelector('.convo-overlay-panel .convo-search-input').dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))`)
      await assertFirstMsgVisibleBelowOverlay('Enter', 0, false)
      // 2) ArrowDown -> hit 1 (assistant reply), ArrowUp -> hit 0 (first user message)
      await evalJson(`document.querySelector('.convo-overlay-panel .convo-search-input').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }))`)
      await assertFirstMsgVisibleBelowOverlay('ArrowDown', 1, true)
      await evalJson(`document.querySelector('.convo-overlay-panel .convo-search-input').dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', bubbles: true, cancelable: true }))`)
      await assertFirstMsgVisibleBelowOverlay('ArrowUp', 0, false)
      // 3) Prev -> wraps to hit 1, Next -> wraps back to hit 0
      await evalJson(`document.querySelectorAll('.convo-overlay-panel .convo-search-nav')[0].click()`)
      await assertFirstMsgVisibleBelowOverlay('Prev button', 1, true)
      await evalJson(`document.querySelectorAll('.convo-overlay-panel .convo-search-nav')[1].click()`)
      await assertFirstMsgVisibleBelowOverlay('Next button', 0, false)
      // 4) Click result closes panel, removes scroll top padding, and keeps first message visible
      await evalJson(`document.querySelector('.convo-overlay-panel .convo-search-hit').click()`)
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1f click hit closes panel')
      await waitFor(`/DemoSpeech/.test(document.querySelector('.convo-found')?.textContent || '')`, 'R9-1f click hit highlights first message')
      await waitConvoGeometryStable(false, true)
      const clickFirstMetrics = await evalJson(`(() => {
        const sc = document.querySelector('.convo-scroll');
        const target = document.querySelector('.convo-found');
        const sr = sc.getBoundingClientRect();
        const tr = target.getBoundingClientRect();
        return {
          padTop: sc.style.paddingTop,
          inView: tr.top >= sr.top - 2 && tr.top < sr.bottom - 20,
        };
      })()`)
      assert.equal(clickFirstMetrics.padTop, '', '[R9-1f click] scroll top padding cleared when overlay closes')
      assert.equal(clickFirstMetrics.inView, true, `[R9-1f click] first message visible (${JSON.stringify(clickFirstMetrics)})`)

      // R9-1g (Leftover Item 1): Extremely short desktop & compact viewports (1440x300, 1024x400, 390x500)
      // Both ConvoSearchPanel and ConvoTurnsPanel must keep input + >= 2 result rows visible & clickable, scrolling internally.
      for (const vp of [
        { w: 1440, h: 300, touch: false, label: '1440x300' },
        { w: 1024, h: 400, touch: false, label: '1024x400' },
        { w: 390, h: 500, touch: true, label: '390x500' },
      ]) {
        await setViewportAndTheme(vp.w, vp.h, vp.touch, 'dark')
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 60))))`)
        // Check Search panel
        await openConvoMenuAndClick('Search the conversation|在对话里搜索', `R9-1g search (${vp.label})`)
        await waitFor(`document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)')`, `R9-1g search open (${vp.label})`)
        await evalJson(`(() => {
          const input = document.querySelector('.convo-overlay-panel .convo-search-input');
          const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
          setter.call(input, 'checkpoint');
          input.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
        await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 2`, `R9-1g search hits (${vp.label})`)
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        const searchShort = await evalJson(`(() => {
          const panel = document.querySelector('.convo-overlay-panel.convo-search:not(.convo-turns)');
          const input = panel.querySelector('.convo-search-input');
          const hits = panel.querySelector('.convo-search-hits');
          const rows = [...panel.querySelectorAll('.convo-search-hit')];
          const pr = panel.getBoundingClientRect();
          const ir = input.getBoundingClientRect();
          const hr = hits.getBoundingClientRect();
          const visibleRows = rows.filter((r) => {
            const rr = r.getBoundingClientRect();
            return rr.height >= 18 && rr.top >= hr.top - 1 && rr.bottom <= Math.min(hr.bottom, pr.bottom, window.innerHeight) + 1;
          });
          return {
            vh: window.innerHeight,
            panelRect: { top: Math.round(pr.top), bottom: Math.round(pr.bottom), height: Math.round(pr.height) },
            inputVisible: ir.height >= 24 && ir.top >= pr.top && ir.bottom <= pr.bottom && ir.bottom <= window.innerHeight,
            hitsHeight: Math.round(hr.height),
            hitsOverflowY: getComputedStyle(hits).overflowY,
            totalRows: rows.length,
            visibleRowCount: visibleRows.length,
          };
        })()`)
        assert.equal(searchShort.inputVisible, true, `[R9-1g search ${vp.label}] search input visible (${JSON.stringify(searchShort)})`)
        assert.ok(searchShort.visibleRowCount >= 2, `[R9-1g search ${vp.label}] at least 2 result rows visible & clickable (${JSON.stringify(searchShort)})`)
        assert.equal(searchShort.hitsOverflowY, 'auto', `[R9-1g search ${vp.label}] results scroll internally`)
        // Click 2nd visible row to confirm it is actually interactive
        await evalJson(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit')[1].click()`)
        await waitFor(`!document.querySelector('.convo-overlay-panel')`, `R9-1g search row 2 click closes panel (${vp.label})`)

        // Check My messages (ConvoTurnsPanel)
        await openConvoMenuAndClick('My messages|我发过的消息', `R9-1g turns (${vp.label})`)
        await waitFor(`document.querySelectorAll('.convo-overlay-panel.convo-turns .convo-turn').length === 12`, `R9-1g turns loaded (${vp.label})`)
        await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
        const turnsShort = await evalJson(`(() => {
          const panel = document.querySelector('.convo-overlay-panel.convo-turns');
          const input = panel.querySelector('.convo-search-input');
          const hits = panel.querySelector('.convo-search-hits');
          const rows = [...panel.querySelectorAll('.convo-turn')];
          const pr = panel.getBoundingClientRect();
          const ir = input.getBoundingClientRect();
          const hr = hits.getBoundingClientRect();
          const visibleRows = rows.filter((r) => {
            const rr = r.getBoundingClientRect();
            return rr.height >= 18 && rr.top >= hr.top - 1 && rr.bottom <= Math.min(hr.bottom, pr.bottom, window.innerHeight) + 1;
          });
          return {
            vh: window.innerHeight,
            panelRect: { top: Math.round(pr.top), bottom: Math.round(pr.bottom), height: Math.round(pr.height) },
            inputVisible: ir.height >= 24 && ir.top >= pr.top && ir.bottom <= pr.bottom && ir.bottom <= window.innerHeight,
            hitsHeight: Math.round(hr.height),
            hitsScrollHeight: Math.round(hits.scrollHeight),
            hitsClientHeight: Math.round(hits.clientHeight),
            hitsOverflowY: getComputedStyle(hits).overflowY,
            visibleRowCount: visibleRows.length,
          };
        })()`)
        assert.equal(turnsShort.inputVisible, true, `[R9-1g turns ${vp.label}] filter input visible (${JSON.stringify(turnsShort)})`)
        assert.ok(turnsShort.visibleRowCount >= 2, `[R9-1g turns ${vp.label}] at least 2 turns visible & clickable (${JSON.stringify(turnsShort)})`)
        assert.equal(turnsShort.hitsOverflowY, 'auto', `[R9-1g turns ${vp.label}] turns list scrolls internally`)
        assert.ok(turnsShort.hitsScrollHeight > turnsShort.hitsClientHeight, `[R9-1g turns ${vp.label}] turns list actually overflows internally`)
        await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
        await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
        await waitFor(`!document.querySelector('.convo-overlay-panel')`, `R9-1g turns Esc closes (${vp.label})`)
      }
      await setViewportAndTheme(1440, 900, false, 'dark')

      // R9-1d (Fix 2 + Fix 3): My messages IME Esc stays open, and picking an older turn closes panel & highlights target
      await openConvoMenuAndClick('My messages|我发过的消息', 'R9-1d turns menu item')
      await waitFor(`document.querySelectorAll('.convo-overlay-panel.convo-turns .convo-turn').length === 12`, 'R9-1d turns loaded')
      await evalJson(`(() => {
        const input = document.querySelector('.convo-overlay-panel.convo-turns .convo-search-input');
        input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }));
      })()`)
      assert.equal(
        await evalJson(`Boolean(document.querySelector('.convo-overlay-panel.convo-turns'))`),
        true,
        '[R9-1d IME] Esc during IME composition must not close turns panel',
      )
      // Click the oldest turn (last row in newest-first list)
      await evalJson(`(() => {
        const rows = [...document.querySelectorAll('.convo-overlay-panel.convo-turns .convo-turn')];
        rows[rows.length - 1].click();
      })()`)
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1d picking a turn closes panel')
      await waitFor(
        `/DemoSpeech/.test(document.querySelector('.convo-found')?.textContent || '')`,
        'R9-1d turn target highlighted after close',
      )
      const turnPickVis = await evalJson(`(() => {
        const sc = document.querySelector('.convo-scroll');
        const target = document.querySelector('.convo-found');
        const sr = sc.getBoundingClientRect();
        const tr = target.getBoundingClientRect();
        return {
          overlayGone: !document.querySelector('.convo-overlay-panel'),
          inView: tr.top >= sr.top - 2 && tr.top < sr.bottom - 20,
          text: (target.textContent || '').slice(0, 80),
        };
      })()`)
      assert.equal(turnPickVis.overlayGone, true, '[R9-1d turns] overlay closed before highlight')
      assert.equal(turnPickVis.inView, true, '[R9-1d turns] jumped older message is visible and unobstructed')
      assert.match(turnPickVis.text, /DemoSpeech/, '[R9-1d turns] scrolled to the picked older message')

      // R9-1h (Round-2 Finding #6): Opening, growing, shrinking, and closing a desktop top overlay
      // when .convo-scroll is positioned near the bottom (un-stuck) must compensate scrollTop from
      // pre-mutation scrollTop — never double-subtract after browser clamping.
      await setViewportAndTheme(1440, 540, false, 'light')
      await navigateLiveApp('/agents?s=sess-1&pane=pane-1')
      await waitFor(
        `document.querySelector('.convo-bar-more') && document.querySelectorAll('.convo-user').length >= 1`,
        'R9-1h convo-scroll ready at 1440x540',
      )
      await waitConvoGeometryStable(false, false)
      const beforeNearBottom = await evalJson(`(async () => {
        const sc = document.querySelector('.convo-scroll');
        const maxScroll = Math.max(0, sc.scrollHeight - sc.clientHeight);
        // Position ~60px above the bottom so stuck=false AND closing a ~200px overlay will clamp if miscalculated.
        const target = Math.max(0, maxScroll - 60);
        sc.scrollTop = target;
        sc.dispatchEvent(new Event('scroll'));
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        const sr = sc.getBoundingClientRect();
        const kids = [...sc.querySelectorAll('.convo-col > :not([data-aside])')];
        // Pick a visible message near the lower half of the viewport as a visual anchor.
        const anchorIdx = kids.findIndex((k) => {
          const r = k.getBoundingClientRect();
          return r.top >= sr.top + 80 && r.bottom <= sr.bottom - 10;
        });
        const anchor = kids[anchorIdx >= 0 ? anchorIdx : kids.length - 1];
        return {
          maxScroll,
          scrollTop: Math.round(sc.scrollTop),
          padTop: parseFloat(sc.style.paddingTop || '0'),
          anchorIdx: anchorIdx >= 0 ? anchorIdx : kids.length - 1,
          anchorTop: Math.round(anchor.getBoundingClientRect().top),
        };
      })()`)
      assert.ok(beforeNearBottom.maxScroll > 200, `[R9-1h] conversation must be scrollable (${JSON.stringify(beforeNearBottom)})`)

      // 1) Open Search overlay (small height, empty query)
      await openConvoMenuAndClick('Search the conversation|在对话里搜索', 'R9-1h open search')
      await waitFor(`parseFloat(document.querySelector('.convo-scroll')?.style.paddingTop || '0') > 40`, 'R9-1h paddingTop applied on open')
      const afterOpen = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        const sc = document.querySelector('.convo-scroll');
        const ov = document.querySelector('.convo-overlay-panel');
        const kids = [...sc.querySelectorAll('.convo-col > :not([data-aside])')];
        const anchor = kids[${beforeNearBottom.anchorIdx}];
        return {
          placement: ov?.dataset.placement ?? null,
          scrollTop: Math.round(sc.scrollTop),
          padTop: parseFloat(sc.style.paddingTop || '0'),
          anchorTop: Math.round(anchor.getBoundingClientRect().top),
        };
      })()`)
      assert.equal(afterOpen.placement, 'top', '[R9-1h] desktop overlay declares data-placement=top')
      assert.ok(
        Math.abs(afterOpen.anchorTop - beforeNearBottom.anchorTop) <= 4,
        `[R9-1h open] visual content must stay stable on open (before=${beforeNearBottom.anchorTop}, after=${afterOpen.anchorTop}, open=${JSON.stringify(afterOpen)})`,
      )

      // 2) Grow overlay by typing a query with many hits
      await evalJson(`(() => {
        const inp = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, 'checkpoint');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 2`, 'R9-1h hits expanded overlay')
      const afterGrow = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))));
        const sc = document.querySelector('.convo-scroll');
        const kids = [...sc.querySelectorAll('.convo-col > :not([data-aside])')];
        const anchor = kids[${beforeNearBottom.anchorIdx}];
        return {
          scrollTop: Math.round(sc.scrollTop),
          padTop: parseFloat(sc.style.paddingTop || '0'),
          anchorTop: Math.round(anchor.getBoundingClientRect().top),
        };
      })()`)
      assert.ok(afterGrow.padTop > afterOpen.padTop + 40, `[R9-1h grow] overlay grew (${afterOpen.padTop} -> ${afterGrow.padTop})`)
      assert.ok(
        Math.abs(afterGrow.anchorTop - beforeNearBottom.anchorTop) <= 4,
        `[R9-1h grow] visual content stayed stable on grow (before=${beforeNearBottom.anchorTop}, after=${afterGrow.anchorTop})`,
      )

      // 3) Shrink overlay by typing a query with 0 hits (must NOT double-subtract near bottom!)
      await evalJson(`(() => {
        const inp = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, 'zzznomatches999');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length === 0`, 'R9-1h overlay shrunk')
      const afterShrink = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))));
        const sc = document.querySelector('.convo-scroll');
        const kids = [...sc.querySelectorAll('.convo-col > :not([data-aside])')];
        const anchor = kids[${beforeNearBottom.anchorIdx}];
        return {
          scrollTop: Math.round(sc.scrollTop),
          padTop: parseFloat(sc.style.paddingTop || '0'),
          anchorTop: Math.round(anchor.getBoundingClientRect().top),
        };
      })()`)
      assert.ok(afterShrink.padTop < afterGrow.padTop - 20, `[R9-1h shrink] overlay shrunk (${afterGrow.padTop} -> ${afterShrink.padTop})`)
      assert.ok(
        Math.abs(afterShrink.anchorTop - beforeNearBottom.anchorTop) <= 4,
        `[R9-1h shrink] visual content must NOT jump up on shrink (before=${beforeNearBottom.anchorTop}, after=${afterShrink.anchorTop}, shrink=${JSON.stringify(afterShrink)})`,
      )

      // 4) Close overlay via Escape (must NOT double-subtract near bottom!)
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1h overlay closed')
      const afterClose = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        const sc = document.querySelector('.convo-scroll');
        const kids = [...sc.querySelectorAll('.convo-col > :not([data-aside])')];
        const anchor = kids[${beforeNearBottom.anchorIdx}];
        return {
          scrollTop: Math.round(sc.scrollTop),
          padTop: parseFloat(sc.style.paddingTop || '0'),
          anchorTop: Math.round(anchor.getBoundingClientRect().top),
        };
      })()`)
      assert.equal(afterClose.padTop, 0, '[R9-1h close] paddingTop cleared to 0')
      assert.ok(
        Math.abs(afterClose.scrollTop - beforeNearBottom.scrollTop) <= 4,
        `[R9-1h close] scrollTop must return to pre-open ${beforeNearBottom.scrollTop} without double-subtraction jump (got ${afterClose.scrollTop})`,
      )
      assert.ok(
        Math.abs(afterClose.anchorTop - beforeNearBottom.anchorTop) <= 4,
        `[R9-1h close] visual content stayed stable on close (before=${beforeNearBottom.anchorTop}, after=${afterClose.anchorTop})`,
      )

      // R9-1i (Round-2 Finding #7): Tall phone bottom sheet (390x500) crossing the scroll viewport
      // vertical midpoint must STILL be treated as a bottom overlay (data-placement="bottom",
      // paddingTop='', paddingBottom > 0), and pressing Enter places the target ABOVE the sheet.
      await setViewportAndTheme(390, 500, true, 'light')
      await waitFor(`Boolean(document.querySelector('.convo-scroll'))`, 'R9-1i phone convo ready')
      await openConvoMenuAndClick('Search the conversation|在对话里搜索', 'R9-1i open phone search')
      await waitFor(`Boolean(document.querySelector('.convo-overlay-panel .convo-search-input'))`, 'R9-1i phone search input')
      await evalJson(`(() => {
        const inp = document.querySelector('.convo-overlay-panel .convo-search-input');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, 'the');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelectorAll('.convo-overlay-panel .convo-search-hit').length >= 6`, 'R9-1i phone search hits loaded')
      const phoneSheetState = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))));
        const sc = document.querySelector('.convo-scroll');
        const ov = document.querySelector('.convo-overlay-panel');
        const sr = sc.getBoundingClientRect();
        const or = ov.getBoundingClientRect();
        return {
          placement: ov?.dataset.placement ?? null,
          crossesMidline: or.top < sr.top + sr.height / 2,
          ovTop: Math.round(or.top),
          srMid: Math.round(sr.top + sr.height / 2),
          padTop: sc.style.paddingTop,
          padBottom: parseFloat(sc.style.paddingBottom || '0'),
        };
      })()`)
      assert.equal(phoneSheetState.placement, 'bottom', `[R9-1i] phone sheet declares data-placement=bottom (${JSON.stringify(phoneSheetState)})`)
      assert.equal(phoneSheetState.crossesMidline, true, `[R9-1i] test exercises tall bottom sheet crossing scroll midpoint (${JSON.stringify(phoneSheetState)})`)
      assert.equal(phoneSheetState.padTop, '', `[R9-1i] tall phone bottom sheet must NOT apply paddingTop (${JSON.stringify(phoneSheetState)})`)
      assert.ok(phoneSheetState.padBottom > 0, `[R9-1i] tall phone bottom sheet applies paddingBottom (${JSON.stringify(phoneSheetState)})`)

      // Press Enter to jump to hit while tall bottom sheet stays open -> target lands visible ABOVE ovRect.top
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13 })
      await waitFor(`Boolean(document.querySelector('.convo-found'))`, 'R9-1i Enter jumped to hit')
      const phoneHitPos = await evalJson(`(async () => {
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        const sc = document.querySelector('.convo-scroll');
        const ov = document.querySelector('.convo-overlay-panel');
        const hit = document.querySelector('.convo-found');
        const sr = sc.getBoundingClientRect();
        const or = ov.getBoundingClientRect();
        const hr = hit.getBoundingClientRect();
        return {
          srTop: Math.round(sr.top),
          hitTop: Math.round(hr.top),
          ovTop: Math.round(or.top),
        };
      })()`)
      assert.ok(
        phoneHitPos.hitTop >= phoneHitPos.srTop - 2 && phoneHitPos.hitTop < phoneHitPos.ovTop - 4,
        `[R9-1i] Enter hit must sit visible ABOVE tall phone bottom sheet (${JSON.stringify(phoneHitPos)})`,
      )
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await waitFor(`!document.querySelector('.convo-overlay-panel')`, 'R9-1i closed phone search sheet')
      // Restore default sessions after R9-1 overlay checks.
      await fetch(`${appBaseUrl}/api/_test/set-sessions`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({}),
      })

      // R9-2 (Priority): Sustained 503 on mark-seen + rapid tab switches must NOT cancel backoff
      await setViewportAndTheme(1024, 768, false, 'light')
      await navigateLiveApp('/hosts')
      await waitFor(`document.querySelector('.wb-rail')`, 'R9-2 hosts page ready')
      await evalJson(`(async () => {
        window.__corralToastHold = true;
        window.dispatchEvent(new Event('corral.toastHoldChange'));
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
        await fetch('/api/_test/fail-next-seen', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ count: 20, status: 503 }),
        });
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 210,
              host_id: 8,
              host_name: 'prod-server-08',
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(
        `(await (await fetch('/api/_test/seen-corrald-requests')).json()).requests.filter((r) => r.ids.includes(210)).length >= 2`,
        'R9-2 first retry after 500ms backoff sent (entering 1500ms backoff window)',
      )
      // Rapidly toggle visibility hidden -> visible 4 times inside the 1500ms backoff window.
      await evalJson(`(async () => {
        for (let i = 0; i < 4; i++) {
          Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
          document.dispatchEvent(new Event('visibilitychange'));
          await new Promise((r) => setTimeout(r, 25));
          Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
          document.dispatchEvent(new Event('visibilitychange'));
          await new Promise((r) => setTimeout(r, 35));
        }
        delete document.visibilityState;
      })()`)
      const duringBackoffReqs = await evalJson(
        `(async () => (await (await fetch('/api/_test/seen-corrald-requests')).json()).requests.filter((r) => r.ids.includes(210)))()`,
      )
      assert.equal(
        duringBackoffReqs.length,
        2,
        `[R9-2] rapid tab switches during 1500ms backoff must NOT cancel backoff or send immediately (got ${JSON.stringify(duringBackoffReqs)})`,
      )
      assert.ok(
        duringBackoffReqs[1].ts - duringBackoffReqs[0].ts >= 450,
        `[R9-2] second attempt waited for 500ms backoff (${duringBackoffReqs[1].ts - duringBackoffReqs[0].ts}ms)`,
      )
      // Wait for the scheduled 1500ms backoff to fire attempt #3 cleanly.
      await waitFor(
        `(await (await fetch('/api/_test/seen-corrald-requests')).json()).requests.filter((r) => r.ids.includes(210)).length >= 3`,
        'R9-2 scheduled 1500ms backoff fires attempt #3',
      )
      const afterBackoffReqs = await evalJson(
        `(async () => (await (await fetch('/api/_test/seen-corrald-requests')).json()).requests.filter((r) => r.ids.includes(210)))()`,
      )
      assert.ok(
        afterBackoffReqs[2].ts - afterBackoffReqs[1].ts >= 1350,
        `[R9-2] third attempt waited for 1500ms backoff (${afterBackoffReqs[2].ts - afterBackoffReqs[1].ts}ms)`,
      )

      // R9-3: Same notice in two REAL Chromium tabs -> Tab B sees & marks seen, Tab A must NOT show it
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
        await fetch('/api/_test/filter-seen-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ enabled: true }),
        });
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 0`, 'R9-3 clean stack on Tab A')
      const r9TabAFetchBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
      // Tab A hides, then notice 211 arrives while Tab A is hidden.
      await evalJson(`(async () => {
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
        document.dispatchEvent(new Event('visibilitychange'));
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 211,
              host_id: 9,
              host_name: 'prod-server-09',
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${r9TabAFetchBefore}`, 'R9-3 Tab A fetched while hidden')
      assert.equal(await evalJson(`document.querySelectorAll('.toasts > .toast').length`), 0, '[R9-3] hidden Tab A renders 0 toasts')

      // Open real second Chromium tab (Tab B) at the same origin -> Tab B shows notice 211 & marks seen!
      const tabBRes = await fetch(`http://127.0.0.1:${cdpPort}/json/new?${encodeURIComponent(appBaseUrl + '/hosts')}`, { method: 'PUT' })
      const tabBInfo = await tabBRes.json()
      try {
        await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(211)`, 'R9-3 Tab B displayed & marked notice 211 seen')
      } finally {
        await fetch(`http://127.0.0.1:${cdpPort}/json/close/${tabBInfo.id}`).catch(() => {})
      }

      // Now switch back to Tab A -> Tab A rechecks and MUST NOT display notice 211!
      const r9TabARecheckBefore = await evalJson(`(async () => (await (await fetch('/api/_test/notices-fetch-count')).json()).count)()`)
      await evalJson(`(() => {
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
        document.dispatchEvent(new Event('visibilitychange'));
        delete document.visibilityState;
      })()`)
      await waitFor(`(await (await fetch('/api/_test/notices-fetch-count')).json()).count > ${r9TabARecheckBefore}`, 'R9-3 Tab A refetched on visible')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 150))))`)
      assert.equal(
        await evalJson(`document.querySelectorAll('.toasts > .toast').length`),
        0,
        '[R9-3] Tab A must NOT show a notice already seen in Tab B',
      )

      // R9-3b (Fix 4 + Round 3 Item 4): Partially confirmed grouped success notice rebuilds card text,
      // drops seen IDs, AND keeps its original queue position ahead of later queued notices.
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [
              { id: 225, host_id: 1, host_name: 'filler-01', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 226, host_id: 2, host_name: 'filler-02', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 227, host_id: 3, host_name: 'filler-03', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
            ],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'R9-3b 3 filler toasts occupy visible slots')
      await evalJson(`(async () => {
        await fetch('/api/_test/reset-seen-corrald-notices');
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [
              { id: 231, host_id: 11, host_name: 'prod-alpha', old_version: '0.1.9', new_version: '0.2.0', new_release: 2, success: true },
              { id: 232, host_id: 12, host_name: 'prod-beta', old_version: '0.1.9', new_version: '0.2.0', new_release: 2, success: true },
              { id: 233, host_id: 13, host_name: 'prod-gamma-later', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
            ],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 5`, 'R9-3b grouped success + later failure queued behind 3 visible toasts')
      // Simulate another tab showing host 1 (id 231) only via BroadcastChannel
      await evalJson(`(() => {
        const bc = new BroadcastChannel('corral.corrald-notices');
        bc.postMessage({ type: 'seen', userId: 1, ids: [231] });
        bc.close();
      })()`)
      await evalJson(`new Promise((r) => setTimeout(r, 80))`)
      // Dismiss ONLY ONE filler toast: rebuilt success notice MUST promote ahead of prod-gamma-later!
      await evalJson(`document.querySelector('.toasts > .toast .toast-close').click()`)
      await waitFor(
        `[...document.querySelectorAll('.toasts > .toast')].some((el) => /Helper daemon updated|辅助进程已更新/.test(el.textContent || ''))`,
        'R9-3b rebuilt success notice promoted ahead of later queued failure notice',
      )
      const rebuiltSuccessInfo = await evalJson(`(async () => {
        const cards = [...document.querySelectorAll('.toasts > .toast')];
        const card = cards.find((el) => /Helper daemon updated|辅助进程已更新/.test(el.textContent || ''));
        const gammaShown = cards.some((el) => /prod-gamma-later/.test(el.textContent || ''));
        const seen = await (await fetch('/api/_test/seen-corrald-notices')).json();
        return {
          body: (card?.querySelector('.toast-body')?.textContent || '').trim(),
          gammaShown,
          seenIds: seen.ids,
        };
      })()`)
      assert.equal(rebuiltSuccessInfo.body, 'prod-beta · 0.2.0', `[R9-3b] partially confirmed grouped notice must rebuild to remaining host (got ${JSON.stringify(rebuiltSuccessInfo)})`)
      assert.equal(rebuiltSuccessInfo.gammaShown, false, `[R9-3b] partial confirmation must keep queue order ahead of prod-gamma-later (${JSON.stringify(rebuiltSuccessInfo)})`)
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(232)`, 'R9-3b remaining id 232 marked seen')
      const finalSeen231 = await evalJson(`(async () => (await (await fetch('/api/_test/seen-corrald-notices')).json()).ids)()`)
      assert.equal(finalSeen231.includes(231), false, '[R9-3b] already-confirmed id 231 must not be re-submitted when rebuilt card shows')

      // R9-4: Very short window widened (1-card and 3-card cases where realH < availableH < fallbackEstimate)
      // Case A: 1 failure card at 390x141 (86px wraps > 71px in en) widened to 480x141 (1-line 66px <= 71px < 76px estimate) -> MUST appear!
      for (let i = 0; i < 4; i++) {
        const closed = await evalJson(`(() => {
          const btns = [...document.querySelectorAll('.toasts .toast-close')];
          btns.forEach((b) => b.click());
          return btns.length;
        })()`)
        if (!closed) break
        await evalJson(`new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)))`)
      }
      await evalJson(`(async () => {
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await setViewport(1024, 768, false)
      await evalJson(`(async () => {
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [{
              id: 212,
              host_id: 10,
              host_name: 'prod-10',
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            }],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R9-4 1-card failure initial render')
      await setViewport(390, 141, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 120))))`)
      await setViewport(480, 141, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R9-4 widening to 480x141 reveals 66px failure card despite 76px estimate')
      const r9At480x141 = await evalJson(`({ cards: document.querySelectorAll('.toasts > .toast').length, dbg: window.__corralToastDebug?.() ?? null })`)
      assert.equal(
        r9At480x141.cards,
        1,
        `[R9-4] widening 390x141 -> 480x141 must reveal fitting card (got ${JSON.stringify(r9At480x141)})`,
      )
      assert.ok(
        r9At480x141.dbg && r9At480x141.dbg.availableH < 76,
        `[R9-4] test exercises availableH (${r9At480x141.dbg?.availableH}) below 76px fallback estimate`,
      )

      // Case B: 1 short failure card that ALREADY fits at 480x141 (66px <= 71px < 76px estimate) stays visible when widened 480x141 -> 520x141
      await setViewport(480, 141, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R9-4 short failure card fits at 480x141')
      await setViewport(520, 141, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 140))))`)
      const r9At520x141 = await evalJson(`({ cards: document.querySelectorAll('.toasts > .toast').length, dbg: window.__corralToastDebug?.() ?? null })`)
      assert.equal(
        r9At520x141.cards,
        1,
        `[R9-4] widening 480x141 -> 520x141 must keep fitting card visible below 76px fallback estimate (got ${JSON.stringify(r9At520x141)})`,
      )
      assert.ok(
        r9At520x141.dbg && r9At520x141.dbg.availableH < 76,
        `[R9-4] test exercises availableH (${r9At520x141.dbg?.availableH}) below 76px fallback estimate`,
      )

      // Case C: 3-card scenario widened (480x290 -> 520x290 where 3 * 66 + 16 = 214 <= 220 < 3 * 76 + 16 = 244)
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await setViewport(1024, 768, false)
      await evalJson(`(async () => {
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [1, 2, 3].map((k) => ({
              id: 220 + k,
              host_id: 10 + k,
              host_name: 'prod-1' + k,
              old_version: '0.1.9',
              new_version: '0.2.0',
              new_release: 0,
              success: false,
            })),
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'R9-4 3-card initial render')
      await setViewport(480, 290, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 120))))`)
      assert.equal(
        await evalJson(`document.querySelectorAll('.toasts > .toast').length`),
        3,
        '[R9-4] 3 short failure cards fit at 480x290',
      )
      await setViewport(520, 290, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 140))))`)
      const r9ThreeAt520 = await evalJson(`({ cards: document.querySelectorAll('.toasts > .toast').length, dbg: window.__corralToastDebug?.() ?? null })`)
      assert.equal(
        r9ThreeAt520.cards,
        3,
        `[R9-4] widening 480x290 -> 520x290 must keep all 3 fitting cards visible (got ${JSON.stringify(r9ThreeAt520)})`,
      )
      assert.ok(
        r9ThreeAt520.dbg && r9ThreeAt520.dbg.availableH < 3 * 76 + 16,
        `[R9-4] 3-card availableH (${r9ThreeAt520.dbg?.availableH}) is below 3*76+16=244 fallback estimate`,
      )

      // Case D (Fix 5): 3 tall wrapped long-hostname notices + 4th short fitting notice;
      // 390x141 shows "4 notices" pill, widening 390x141 -> 480x141 reveals the 4th short card!
      await evalJson(`(async () => {
        for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await setViewport(390, 141, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 80))))`)
      await evalJson(`(async () => {
        const longPrefix = 'very-long-wrapped-hostname-cluster-eu-central-production-worker-node-alpha-beta-gamma-';
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [
              { id: 241, host_id: 21, host_name: longPrefix + '01', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 242, host_id: 22, host_name: longPrefix + '02', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 243, host_id: 23, host_name: longPrefix + '03', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 244, host_id: 24, host_name: 'prod-10', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
            ],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 4`, 'R9-4d 4 notices queued at 390x141')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 120))))`)
      assert.equal(await evalJson(`document.querySelectorAll('.toasts > .toast').length`), 0, '[R9-4d] all 4 cards exceed 71px at 390x141')
      await setViewport(480, 141, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R9-4d widening 390x141 -> 480x141 reveals fitting 4th short card')
      const r9Fourth = await evalJson(`({
        text: (document.querySelector('.toasts > .toast')?.textContent || '').trim(),
        dbg: window.__corralToastDebug?.() ?? null,
      })`)
      assert.match(r9Fourth.text, /prod-10/, `[R9-4d] 4th short notice must appear when leading 3 cannot fit (got ${JSON.stringify(r9Fourth)})`)
      await waitFor(`(await (await fetch('/api/_test/seen-corrald-notices')).json()).ids.includes(244)`, 'R9-4d promoted 4th notice marked seen')

      // Case E (Round 3 Item 5a + Leftover Item 5): Focus the promoted 4th notice's close button BEFORE
      // restoring window height; when restoring height brings back earlier 1, 2, 3 and unmounts 4th,
      // keyboard focus must move to a visible notice's .toast-close (NOT drop to document.body).
      await evalJson(`document.querySelector('.toasts > .toast .toast-close')?.focus()`)
      const focusedBeforeRestore = await evalJson(`({
        isClose: document.activeElement?.classList?.contains('toast-close') ?? false,
        text: (document.activeElement?.closest('.toast')?.textContent || '').trim(),
      })`)
      assert.equal(focusedBeforeRestore.isClose, true, '[R9-4e] focus sits on promoted 4th notice close button before restore')
      assert.match(focusedBeforeRestore.text, /prod-10/, '[R9-4e] focused toast is promoted prod-10')
      await setViewport(1024, 768, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'R9-4e restoring height shows 3 notices')
      // Focus recovery runs as part of the same update, but on a slow runner the notice count can
      // reach 3 a frame before focus lands; wait for it (still a hard requirement, checked below).
      await waitFor(
        `Boolean(document.querySelector('.toasts')?.contains(document.activeElement)) && document.activeElement?.classList?.contains('toast-close')`,
        'R9-4e focus settles on a visible notice close button',
        3000,
      ).catch(() => {})
      const restoredState = await evalJson(`({
        texts: [...document.querySelectorAll('.toasts > .toast')].map((el) => (el.textContent || '').trim()),
        activeTag: document.activeElement?.tagName || '',
        activeIsClose: document.activeElement?.classList?.contains('toast-close') ?? false,
        activeInToasts: Boolean(document.querySelector('.toasts')?.contains(document.activeElement)),
        activeToastText: (document.activeElement?.closest('.toast')?.textContent || '').trim(),
      })`)
      assert.equal(
        restoredState.texts.some((t) => t.includes('prod-10')),
        false,
        `[R9-4e] restoring height must bring back earlier 1,2,3 instead of leaving 3rd queued behind 4th (${JSON.stringify(restoredState)})`,
      )
      assert.equal(
        ['-01', '-02', '-03'].every((suf) => restoredState.texts.some((t) => t.includes(suf))),
        true,
        `[R9-4e] all three earlier notices (-01, -02, -03) must return on restore (${JSON.stringify(restoredState)})`,
      )
      assert.notEqual(restoredState.activeTag, 'BODY', `[R9-4e Item 5] focus must NOT fall back to BODY (${JSON.stringify(restoredState)})`)
      assert.equal(
        restoredState.activeInToasts && restoredState.activeIsClose,
        true,
        `[R9-4e Item 5] focus must move to a visible notice's .toast-close button (${JSON.stringify(restoredState)})`,
      )
      // Also verify shrinking to 390x141 (where 0 notices fit) while focus is on .toast-close
      // moves focus to a reasonable non-BODY fallback outside .toasts.
      await setViewport(390, 141, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 0`, 'R9-4e collapsed all notices at 390x141')
      const collapsedFocus = await evalJson(`({
        activeTag: document.activeElement?.tagName || '',
        inToasts: Boolean(document.querySelector('.toasts')?.contains(document.activeElement)),
      })`)
      assert.notEqual(
        collapsedFocus.activeTag,
        'BODY',
        `[R9-4e Item 5] collapsing all notices must move focus to a sensible non-BODY fallback (${JSON.stringify(collapsedFocus)})`,
      )
      assert.equal(collapsedFocus.inToasts, false, '[R9-4e Item 5] focus left empty .toasts container')
      await setViewport(1024, 768, false)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'R9-4e restored 3 notices before Case F cleanup')

      // Case F (Round 3 Item 5b): Adding a 66px fitting 4th notice while window size is STABLE at 480x141 (71px free)
      // must immediately probe and display it without requiring another resize.
      for (let i = 0; i < 4; i++) {
        const closed = await evalJson(`(() => {
          const btns = [...document.querySelectorAll('.toasts .toast-close')];
          btns.forEach((b) => b.click());
          return btns.length;
        })()`)
        if (!closed) break
        await evalJson(`new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)))`)
      }
      await evalJson(`(async () => {
        await fetch('/api/_test/clear-corrald-notices');
        await fetch('/api/_test/reset-seen-corrald-notices');
      })()`)
      await setViewport(480, 141, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 80))))`)
      await evalJson(`(async () => {
        const longPrefix = 'very-long-wrapped-hostname-cluster-eu-central-production-worker-node-alpha-beta-gamma-';
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [
              { id: 251, host_id: 31, host_name: longPrefix + '11', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 252, host_id: 32, host_name: longPrefix + '12', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
              { id: 253, host_id: 33, host_name: longPrefix + '13', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
            ],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`Number(document.querySelector('.toasts')?.getAttribute('data-toast-count') ?? 0) === 3`, 'R9-4f 3 tall notices queued at stable 480x141')
      await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 100))))`)
      assert.equal(await evalJson(`document.querySelectorAll('.toasts > .toast').length`), 0, '[R9-4f] 3 tall notices do not fit in 71px')
      // Now add the 4th short (66px) notice WITHOUT resizing the window!
      await evalJson(`(async () => {
        await fetch('/api/_test/set-corrald-notices', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({
            notices: [
              { id: 254, host_id: 34, host_name: 'prod-10', old_version: '0.1.9', new_version: '0.2.0', new_release: 0, success: false },
            ],
            scope_changes: [],
          }),
        });
        window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
      })()`)
      await waitFor(`document.querySelectorAll('.toasts > .toast').length === 1`, 'R9-4f 66px 4th notice appears immediately at stable 480x141')
      const stableAddedText = await evalJson(`(document.querySelector('.toasts > .toast')?.textContent || '').trim()`)
      assert.match(stableAddedText, /prod-10/, `[R9-4f] newly added fitting 66px notice must show at stable 480x141 (got ${stableAddedText})`)

      // R9-5: Settings modal open, hash changed in address bar (/admin/settings#security -> #features -> #security)
      // + R9-5b (Fix 1): browser Back without unsaved changes, Back with "Keep editing", and Back confirming "Discard changes"
      await setViewport(1440, 900, false)
      await evalJson(`new Promise((r) => requestAnimationFrame(() => setTimeout(r, 40)))`)
      for (let i = 0; i < 4; i++) {
        const closed = await evalJson(`(() => {
          const btns = [...document.querySelectorAll('.toasts .toast-close')];
          btns.forEach((b) => b.click());
          return btns.length;
        })()`)
        if (!closed) break
        await evalJson(`new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)))`)
      }
      await evalJson(`fetch('/api/_test/clear-corrald-notices')`)
      await navigateLiveApp('/admin/settings#security')
      await waitFor(
        `document.querySelector('.dialog.settings-modal') && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5 /admin/settings#security opened Security subpage',
      )
      await evalJson(`(() => { location.hash = '#features'; })()`)
      await waitFor(
        `location.hash === '#features' && /Features|功能与默认值/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5 modal followed hashchange to #features',
      )
      await evalJson(`(() => { location.hash = '#security'; })()`)
      await waitFor(
        `location.hash === '#security' && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5 modal followed hashchange back to #security',
      )

      // Navigate to #storage, verify clean Back returns to #security while staying in Settings
      await evalJson(`(() => { location.hash = '#storage'; })()`)
      await waitFor(
        `location.hash === '#storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '') && Boolean(document.querySelector('.dialog.settings-modal .preset-chip'))`,
        'R9-5b /admin/settings#storage loaded',
      )
      await evalJson(`(() => { history.back(); })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#security' && Boolean(document.querySelector('.dialog.settings-modal')) && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5b clean Back returns to #security inside open modal',
      )

      // Go forward to #storage, edit retention days, press Back -> Keep editing -> stays on #storage with edit intact
      await evalJson(`(() => { history.forward(); })()`)
      await waitFor(
        `location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]'))`,
        'R9-5b forward to #storage',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]').click()`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal input[type="number"]'))`, 'R9-5b custom retention input opened')
      await evalJson(`(() => {
        const inp = document.querySelector('.dialog.settings-modal input[type="number"]');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, '42');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
        inp.dispatchEvent(new Event('change', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value === '42'`, 'R9-5b storage input edited')
      await evalJson(`(() => { history.back(); })()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'R9-5b Back with unsaved edits opens discard confirm')
      // Click Keep editing (non-danger cancel button in confirm dialog)
      await evalJson(`(() => {
        const dlg = document.querySelector('.dialog:not(.settings-modal)');
        const keepBtn = [...dlg.querySelectorAll('button')].find((b) => !b.classList.contains('btn-danger') && !b.classList.contains('icon-btn'));
        keepBtn.click();
      })()`)
      await waitFor(`!document.querySelector('.dialog:not(.settings-modal)')`, 'R9-5b Keep editing closed confirm dialog')
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#storage', '[R9-5b] Keep editing keeps address on /admin/settings#storage')
      assert.equal(await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`), '42', '[R9-5b] Keep editing preserves unsaved value')

      // Press Back again -> confirm Discard changes -> stays in Settings modal on #security (NOT exited to /)
      await evalJson(`(() => { history.back(); })()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'R9-5b second Back opens discard confirm')
      await evalJson(`document.querySelector('.dialog:not(.settings-modal) .btn-danger').click()`)
      await waitFor(
        `!document.querySelector('.dialog:not(.settings-modal)') && location.pathname === '/admin/settings' && location.hash === '#security' && Boolean(document.querySelector('.dialog.settings-modal')) && /Security|安全与登录/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5b confirming discard on Back stays in Settings modal on #security',
      )
      await new Promise((r) => setTimeout(r, 80))
      assert.equal(await evalJson(`location.pathname + location.hash`), '/admin/settings#security', '[R9-5b] Discard on Back must NOT replace /admin/settings#security with /')
      assert.equal(await evalJson(`Boolean(document.querySelector('.dialog.settings-modal'))`), true, '[R9-5b] Settings modal must stay open after Back discard')

      // Round 3 Item 2: Pressing Back ONE MORE TIME after confirmed Back must go immediately to previous entry (#features),
      // NOT be a no-op on a duplicate #security history entry.
      await evalJson(`(() => { history.back(); })()`)
      await waitFor(
        `location.pathname === '/admin/settings' && location.hash === '#features' && /Features|功能与默认值/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5b second Back after confirmed discard moves immediately to #features (no duplicate #security entry)',
      )

      // Round 3 Item 1 (R9-5c): Discard on Back within the SAME sub-page (#sys-section-storage -> #storage)
      // must reset the edited form input back to the saved server value (30, not 42).
      await evalJson(`(() => { location.hash = '#sys-section-storage'; })()`)
      await waitFor(
        `location.hash === '#sys-section-storage' && /Storage|存储与录像/.test(document.querySelector('.dialog.settings-modal .sm-head')?.textContent || '')`,
        'R9-5c opened #sys-section-storage',
      )
      await evalJson(`(() => { location.hash = '#storage'; })()`)
      await waitFor(
        `location.hash === '#storage' && Boolean(document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]'))`,
        'R9-5c moved to #storage (same sub-page)',
      )
      await evalJson(`document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]').click()`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal input[type="number"]'))`, 'R9-5c custom retention input opened')
      await evalJson(`(() => {
        const inp = document.querySelector('.dialog.settings-modal input[type="number"]');
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, '42');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
        inp.dispatchEvent(new Event('change', { bubbles: true }));
      })()`)
      await waitFor(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value === '42'`, 'R9-5c storage input edited to 42')
      await evalJson(`(() => { history.back(); })()`)
      await waitFor(`Boolean(document.querySelector('.dialog:not(.settings-modal) .btn-danger'))`, 'R9-5c Back within same subpage opens discard confirm')
      await evalJson(`document.querySelector('.dialog:not(.settings-modal) .btn-danger').click()`)
      await waitFor(
        `!document.querySelector('.dialog:not(.settings-modal)') && location.hash === '#sys-section-storage' && Boolean(document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]'))`,
        'R9-5c confirmed same-subpage discard landed on #sys-section-storage and remounted form',
      )
      // Reopen Custom chip or inspect active chip / input value: saved value is 30 (NOT 42!)
      const resetCheck = await evalJson(`(() => {
        const customBtn = document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]');
        const inp = document.querySelector('.dialog.settings-modal input[type="number"]');
        const activeChip = document.querySelector('.dialog.settings-modal .preset-chip.is-active')?.textContent?.trim() || '';
        return {
          customExpanded: customBtn?.getAttribute('aria-expanded'),
          inputVal: inp?.value ?? null,
          activeChip,
        };
      })()`)
      assert.notEqual(resetCheck.inputVal, '42', `[R9-5c] same-subpage discard must reset draft (got ${JSON.stringify(resetCheck)})`)
      assert.equal(resetCheck.customExpanded, 'false', `[R9-5c] custom input collapses back to saved preset on discard (${JSON.stringify(resetCheck)})`)
      assert.match(resetCheck.activeChip, /30/, `[R9-5c] saved retention preset (30) restored (${JSON.stringify(resetCheck)})`)
      await evalJson(`document.querySelector('.dialog.settings-modal .preset-chip[aria-expanded]').click()`)
      await waitFor(`Boolean(document.querySelector('.dialog.settings-modal input[type="number"]'))`, 'R9-5c reopen custom input after discard')
      assert.equal(
        await evalJson(`document.querySelector('.dialog.settings-modal input[type="number"]')?.value`),
        '30',
        '[R9-5c] reopened custom input must show saved value 30, not discarded 42',
      )

      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await waitFor(`!document.querySelector('.dialog.settings-modal')`, 'R9-5 closed settings modal cleanly without unsaved warning')

      if (onlyR9) return

      // (6b) Files browser & file preview layout matrix:
      //      390 / 820 / 1440 x light / dark / light-UI+dark-terminal x zh-CN / en
      //      Checks zero horizontal overflow, >= 44px touch targets, Markdown long URL wrap,
      //      code auto-wrap toggle (default ON on phone, OFF on tablet/desktop), and theme parity.
      const filesCases = [
        { width: 390, height: 844, touch: true, theme: 'light', scheme: 'corral-dark', lang: 'zh-CN', label: '390-lightUI-darkTerm-zh' },
        { width: 390, height: 844, touch: true, theme: 'dark', scheme: 'corral-dark', lang: 'en', label: '390-dark-en' },
        { width: 820, height: 1180, touch: true, theme: 'light', scheme: 'corral-light', lang: 'en', label: '820-light-en' },
        { width: 820, height: 1180, touch: true, theme: 'light', scheme: 'corral-dark', lang: 'zh-CN', label: '820-lightUI-darkTerm-zh' },
        { width: 1440, height: 900, touch: false, theme: 'light', scheme: 'corral-dark', lang: 'en', label: '1440-lightUI-darkTerm-en' },
        { width: 1440, height: 900, touch: false, theme: 'dark', scheme: 'corral-dark', lang: 'zh-CN', label: '1440-dark-zh' },
      ]
      for (const fc of filesCases) {
        await setViewport(fc.width, fc.height, fc.touch)
        await fetch(`${appBaseUrl}/api/_test/set-role`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ role: 'admin', lang: fc.lang, theme: fc.theme, scheme: fc.scheme }),
        })
        await evalJson(`localStorage.clear(); localStorage.setItem('corral.lang', ${JSON.stringify(fc.lang)})`)
        await navigateLiveApp('/t/sess-1?files=1')
        await waitFor(`document.querySelector('.files-dialog [data-name="README.md"]')`, `[Files ${fc.label}] listing mounted`)
        await waitGeometryStable(
          evalJson,
          `(() => {
            const dlg = document.querySelector('.dialog.files-dialog');
            if (!dlg) return null;
            const r = dlg.getBoundingClientRect();
            return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) };
          })()`,
          `[Files ${fc.label}] FilesDialog geometry`,
        )

        const dlgGeo = await evalJson(`(() => {
          const docOverflow = document.documentElement.scrollWidth - document.documentElement.clientWidth;
          const dlg = document.querySelector('.dialog.files-dialog');
          const dlgTitle = dlg.querySelector('.files-head h2')?.textContent?.trim() || '';
          const dlgRect = dlg.getBoundingClientRect();
          const rootCrumb = document.querySelector('.files-crumbs > .crumb')?.getBoundingClientRect();
          const twisty = document.querySelector('[data-name="src"] .files-twisty-btn')?.getBoundingClientRect();
          const more = document.querySelector('[data-name="src"] .files-more')?.getBoundingClientRect();
          const allBtns = [...dlg.querySelectorAll('button')]
            .filter((b) => {
              const r = b.getBoundingClientRect();
              const s = getComputedStyle(b);
              return (r.width > 0 || r.height > 0) && s.display !== 'none' && s.visibility !== 'hidden';
            })
            .map((b) => {
              const r = b.getBoundingClientRect();
              return { cls: b.className, label: b.getAttribute('aria-label') || b.textContent?.trim() || '', w: Math.round(r.width), h: Math.round(r.height) };
            });
          return {
            docOverflow,
            dlgTitle,
            dlgH: Math.round(dlgRect.height),
            dlgOverflow: dlg.scrollWidth - dlg.clientWidth,
            crumbW: rootCrumb ? Math.round(rootCrumb.width) : 0,
            crumbH: rootCrumb ? Math.round(rootCrumb.height) : 0,
            twistyW: twisty ? Math.round(twisty.width) : 0,
            twistyH: twisty ? Math.round(twisty.height) : 0,
            moreW: more ? Math.round(more.width) : 0,
            moreH: more ? Math.round(more.height) : 0,
            allBtns,
          };
        })()`)
        assert.equal(dlgGeo.dlgTitle, fc.lang === 'zh-CN' ? '文件' : 'Files', `[Files ${fc.label}] dialog title must match locale ${fc.lang} (got ${dlgGeo.dlgTitle})`)
        assert.ok(dlgGeo.docOverflow <= 1, `[Files ${fc.label}] page must not overflow horizontally (${dlgGeo.docOverflow})`)
        assert.ok(dlgGeo.dlgOverflow <= 1, `[Files ${fc.label}] dialog must not overflow horizontally (${dlgGeo.dlgOverflow})`)
        if (fc.width === 820 && fc.height === 1180) {
          assert.ok(dlgGeo.dlgH > 750, `[Files ${fc.label}] tablet portrait FilesDialog must exceed 680px cap (got ${dlgGeo.dlgH}px)`)
        }
        if (fc.touch) {
          assert.ok(dlgGeo.crumbW >= 44 && dlgGeo.crumbH >= 44, `[Files ${fc.label}] root '/' crumb < 44px (${dlgGeo.crumbW}x${dlgGeo.crumbH})`)
          assert.ok(dlgGeo.twistyW >= 44 && dlgGeo.twistyH >= 44, `[Files ${fc.label}] folder twisty < 44px (${dlgGeo.twistyW}x${dlgGeo.twistyH})`)
          assert.ok(dlgGeo.moreW >= 44 && dlgGeo.moreH >= 44, `[Files ${fc.label}] row more button < 44px (${dlgGeo.moreW}x${dlgGeo.moreH})`)
          assert.ok(dlgGeo.allBtns.length > 0, `[Files ${fc.label}] expected visible buttons`)
          for (const tb of dlgGeo.allBtns) {
            assert.ok(tb.w >= 44 && tb.h >= 44, `[Files ${fc.label}] button "${tb.label}" (${tb.cls}) < 44px (${tb.w}x${tb.h})`)
          }
        }

        // Open Markdown preview -> long URL wraps with zero horizontal overflow + theme matches terminal scheme
        await evalJson(`document.querySelector('.files-dialog [data-name="README.md"] .files-entry').click()`)
        await waitFor(`document.querySelector('.text-preview-md')`, `[Files ${fc.label}] Markdown preview mounted`)
        await waitGeometryStable(
          evalJson,
          `(() => {
            const dlg = document.querySelector('.text-preview-dialog');
            const box = document.querySelector('.text-preview');
            if (!dlg || !box) return null;
            const r = dlg.getBoundingClientRect();
            return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height), scrollW: box.scrollWidth, clientW: box.clientWidth };
          })()`,
          `[Files ${fc.label}] Markdown preview geometry`,
        )
        const mdGeo = await evalJson(`(() => {
          const dlg = document.querySelector('.text-preview-dialog');
          const box = document.querySelector('.text-preview');
          const bg = getComputedStyle(box).backgroundColor;
          const allBtns = [...dlg.querySelectorAll('button')]
            .filter((b) => {
              const r = b.getBoundingClientRect();
              const s = getComputedStyle(b);
              return (r.width > 0 || r.height > 0) && s.display !== 'none' && s.visibility !== 'hidden';
            })
            .map((b) => {
              const r = b.getBoundingClientRect();
              return { cls: b.className, label: b.getAttribute('aria-label') || b.textContent?.trim() || '', w: Math.round(r.width), h: Math.round(r.height) };
            });
          return { overflow: box.scrollWidth - box.clientWidth, bg, allBtns };
        })()`)
        assert.ok(mdGeo.overflow <= 1, `[Files ${fc.label}] Markdown long URL must wrap without horizontal overflow (overflow=${mdGeo.overflow})`)
        if (fc.scheme === 'corral-dark') {
          assert.equal(mdGeo.bg, 'rgb(15, 17, 21)', `[Files ${fc.label}] preview body must follow dark terminal dialog (got ${mdGeo.bg})`)
        } else {
          assert.equal(mdGeo.bg, 'rgb(255, 255, 255)', `[Files ${fc.label}] preview body must follow light terminal dialog (got ${mdGeo.bg})`)
        }
        if (fc.touch) {
          assert.ok(mdGeo.allBtns.length > 0, `[Files ${fc.label}] expected visible buttons in preview`)
          for (const hb of mdGeo.allBtns) {
            assert.ok(hb.w >= 44 && hb.h >= 44, `[Files ${fc.label}] preview button "${hb.label}" (${hb.cls}) < 44px (${hb.w}x${hb.h})`)
          }
        }
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, `[Files ${fc.label}] Markdown preview closed`)

        // Open code preview -> check default wrap state (ON on 390, OFF on 820/1440) and toggle behavior
        await evalJson(`document.querySelector('.files-dialog [data-name="long-line.ts"] .files-entry').click()`)
        await waitFor(`document.querySelector('.text-preview-code')`, `[Files ${fc.label}] code preview mounted`)
        await waitGeometryStable(
          evalJson,
          `(() => {
            const dlg = document.querySelector('.text-preview-dialog');
            const box = document.querySelector('.text-preview');
            if (!dlg || !box) return null;
            const r = dlg.getBoundingClientRect();
            return { top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height), scrollW: box.scrollWidth, clientW: box.clientWidth };
          })()`,
          `[Files ${fc.label}] code preview geometry`,
        )
        const codeGeo = await evalJson(`(async () => {
          const box = document.querySelector('.text-preview');
          const wrapBtn = [...document.querySelectorAll('.text-preview-dialog .dlg-tools .icon-btn')].find((b) => b.hasAttribute('aria-pressed'));
          const initPressed = wrapBtn?.getAttribute('aria-pressed');
          const initOverflow = box.scrollWidth - box.clientWidth;
          wrapBtn.click();
          await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
          const toggledPressed = wrapBtn.getAttribute('aria-pressed');
          const toggledOverflow = box.scrollWidth - box.clientWidth;
          return { initPressed, initOverflow, toggledPressed, toggledOverflow };
        })()`)
        const expectDefaultWrap = fc.width <= 520 ? 'true' : 'false'
        assert.equal(codeGeo.initPressed, expectDefaultWrap, `[Files ${fc.label}] code wrap initial state mismatch`)
        if (expectDefaultWrap === 'true') {
          assert.ok(codeGeo.initOverflow <= 1, `[Files ${fc.label}] wrapped code must not overflow horizontally (${codeGeo.initOverflow})`)
          assert.equal(codeGeo.toggledPressed, 'false')
          assert.ok(codeGeo.toggledOverflow > 100, `[Files ${fc.label}] unwrapped code must overflow horizontally`)
        } else {
          assert.ok(codeGeo.initOverflow > 100, `[Files ${fc.label}] unwrapped code must overflow horizontally`)
          assert.equal(codeGeo.toggledPressed, 'true')
          assert.ok(codeGeo.toggledOverflow <= 1, `[Files ${fc.label}] toggled-on wrapped code must not overflow horizontally (${codeGeo.toggledOverflow})`)
        }
        await evalJson(`document.querySelector('.text-preview-dialog .dlg-close').click()`)
        await waitFor(`!document.querySelector('.text-preview-dialog')`, `[Files ${fc.label}] code preview closed`)
      }
      await fetch(`${appBaseUrl}/api/_test/set-role`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ role: 'admin', lang: 'en', theme: 'light', scheme: '' }),
      })
      await evalJson(`localStorage.clear()`)

      await navigateLiveApp('/hosts')
      await waitFor(`document.querySelector('.wb-rail-me')`, 'R8 restored desktop /hosts before B.1')

    // (7) Round 5 B.1: Logout clears toast/notice queue and pending notices (no previous account's
    //     host names on /login).
    await setViewport(1024, 768, false)
    await spaNavigate('/hosts')
    await waitFor(`document.querySelector('.dialog .btn-danger') || location.pathname === '/hosts'`, 'B.1 leave desktop draft')
    if (await evalJson(`Boolean(document.querySelector('.dialog .btn-danger'))`)) {
      await evalJson(`document.querySelector('.dialog .btn-danger').click()`)
      await waitFor(`location.pathname === '/hosts'`, 'B.1 confirmed leaving desktop draft')
    }
    await waitFor(`document.querySelector('.wb-rail-me')`, 'B.1 desktop rail account button')
    await evalJson(`(async () => {
      window.__corralToastHold = false;
      window.dispatchEvent(new Event('corral.toastHoldChange'));
      for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click();
      await fetch('/api/_test/set-corrald-notices', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          notices: [1, 2, 3, 4].map((n) => ({
            id: 300 + n,
            host_id: 10 + n,
            host_name: 'secret-prev-host-' + n,
            old_version: '0.1.9',
            new_version: '0.2.0',
            new_release: 0,
            success: false,
          })),
          scope_changes: [],
        }),
      });
      window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'));
    })()`)
    await waitFor(`document.querySelectorAll('.toasts > .toast').length === 3`, 'B.1 3 of 4 failure notices visible before logout')
    // Sign out via Rail account menu
    await evalJson(`document.querySelector('.wb-rail-me').click()`)
    await waitFor(`[...document.querySelectorAll('[role="menuitem"]')].some((el) => /Sign out|退出登录/.test(el.textContent || ''))`, 'B.1 sign out menu item')
    await evalJson(`[...document.querySelectorAll('[role="menuitem"]')].find((el) => /Sign out|退出登录/.test(el.textContent || '')).click()`)
    await waitFor(`location.pathname === '/login'`, 'B.1 navigated to /login after logout')
    const afterLogoutTexts = await evalJson(`[...document.querySelectorAll('.toasts > .toast')].map((el) => el.textContent || '')`)
    assert.equal(
      afterLogoutTexts.some((s) => s.includes('secret-prev-host-')),
      false,
      `[B.1 logout] previous account host notices must be cleared immediately on /login (got ${JSON.stringify(afterLogoutTexts)})`,
    )
    // Dismiss any "Signed out" toast and verify no queued 4th notice ever promotes on /login
    await evalJson(`for (const btn of [...document.querySelectorAll('.toasts .toast-close')]) btn.click()`)
    await new Promise((r) => setTimeout(r, 200))
    const afterDismissLogoutTexts = await evalJson(`[...document.querySelectorAll('.toasts > .toast')].map((el) => el.textContent || '')`)
    assert.equal(
      afterDismissLogoutTexts.some((s) => s.includes('secret-prev-host-')),
      false,
      `[B.1 logout] queued 4th host notice must never appear on /login (got ${JSON.stringify(afterDismissLogoutTexts)})`,
    )
  } finally {
    if (ws && ws.readyState === WebSocket.OPEN) {
      try {
        ws.close()
      } catch {
        // ignore
      }
    }
    const exitDone = new Promise((resolveExit) => {
      if (proc.exitCode !== null || proc.killed) return resolveExit()
      proc.once('exit', resolveExit)
      setTimeout(resolveExit, 2000)
    })
    try {
      proc.kill('SIGKILL')
    } catch {
      // ignore
    }
    await exitDone
    await new Promise((resolveClose) => server.close(() => resolveClose()))
    await new Promise((resolveClose) => appServer.close(() => resolveClose()))
    removeChromeProfile(chromeUserDataDir)
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserChecks(bin)
  console.log('uipolish browser geometry & live modal checks: passed (390/500/820/1024/1180/1440 x light/dark x zh/en)')
} else {
  console.log('uipolish browser geometry checks: skipped (no headless Chromium available)')
}
console.log('uipolish-layout: all tests passed')
