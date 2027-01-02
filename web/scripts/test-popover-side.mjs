// Unit + real headless Chromium E2E tests for Popover / Menu / Runs horizontal side placement:
// 1) Pure unit tests for `placePopoverLeft`: left half, right half, exact center, near edges,
//    wider than viewport, content widening after open (`lockedSide`), custom margin, zoomed visualViewport.
// 2) Real headless Chromium E2E across 390 / 820 / 1440 x zh-CN / en verifying:
//    - Sidebar sort button (must align to button, fit in viewport, and NEVER cover `.wb-rail`)
//    - Sidebar agent row `⋯`
//    - Tab bar "All tabs" menu
//    - Hosts page menus (help/sort/row `⋯`)
//    - Keys page inline row `⋯`
//    - New agent dialog menus (session listbox, model menu, recent folders menu)
//    - Conversation message `⋯`
//    - Conversation top bar `⋯`
//    - Admin users row `⋯`
//    - Conversation status bar `Runs` context popup (`.convo-runs-ctx`)
//    - Right-click `at === 'point'` context menu (unchanged point behavior)
//    - Phone coarse-pointer bottom sheet (unchanged bottom sheet behavior)
// Optional: pass `--shots-dir=<dir>` to save light & dark screenshots for visual inspection.

import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { appDist } from './app-dist.mjs'
import { testBrowserFlags, waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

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

function transpile(code) {
  return ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

// ============================================================================
// 1. Pure unit tests for placePopoverLeft
// ============================================================================
{
  const modPath = join(webDir, 'src/components/popoverScroll.ts')
  const code = transpile(readFileSync(modPath, 'utf8'))
  const mod = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`)
  const { placePopoverLeft } = mod
  assert.equal(typeof placePopoverLeft, 'function', 'placePopoverLeft must be exported from popoverScroll.ts')

  // Left half (user.png sidebar sort repro: button at 196..224 in 1440px viewport, 320px menu)
  {
    const r = placePopoverLeft({ left: 196, right: 224 }, 320, 0, 1440)
    assert.deepEqual(r, { left: 196, side: 'left' }, 'left-half button opens rightward from button left edge')
  }

  // Right half (top-right ⋯ button at 1388..1420 in 1440px viewport, 240px menu)
  {
    const r = placePopoverLeft({ left: 1388, right: 1420 }, 240, 0, 1440)
    assert.deepEqual(r, { left: 1180, side: 'right' }, 'right-half button opens leftward from button right edge')
  }

  // Exact center (button center === viewport midpoint 720)
  {
    const r = placePopoverLeft({ left: 700, right: 740 }, 260, 0, 1440)
    assert.deepEqual(r, { left: 700, side: 'left' }, 'exact-center button aligns cleanly to its left edge')
  }

  // Near left edge: button left is inside 8px margin (e.g. 2..34), neither side fits -> clamped to 8
  {
    const r = placePopoverLeft({ left: 2, right: 34 }, 240, 0, 1440)
    assert.deepEqual(r, { left: 8, side: 'left' }, 'near-left-edge narrow button clamps cleanly to left margin 8')
  }

  // Near left edge: wide button where left edge is within 8px margin (2..280) -> flips to right edge which fits
  {
    const r = placePopoverLeft({ left: 2, right: 280 }, 240, 0, 1440)
    assert.deepEqual(r, { left: 40, side: 'right' }, 'wide button touching left margin flips to right edge when it fits')
  }

  // Near right edge: button right is within 8px margin (1404..1436), neither side fits -> clamped to 1440 - 8 - 240
  {
    const r = placePopoverLeft({ left: 1404, right: 1436 }, 240, 0, 1440)
    assert.deepEqual(r, { left: 1192, side: 'right' }, 'near-right-edge narrow button clamps cleanly to right margin')
  }

  // Near right edge: wide button touching right margin (1180..1436) with 220px menu -> flips to left edge which fits
  {
    const r = placePopoverLeft({ left: 1180, right: 1436 }, 220, 0, 1440)
    assert.deepEqual(r, { left: 1180, side: 'left' }, 'wide button touching right margin flips to left edge when it fits')
  }

  // Neither side fits in narrow viewport (390px viewport, button at 140..176, 320px menu) -> clamped within [8, 382]
  {
    const r = placePopoverLeft({ left: 140, right: 176 }, 320, 0, 390)
    assert.deepEqual(r, { left: 62, side: 'left' }, 'narrow viewport clamps inside [8, vw - w - 8]')
    assert.ok(r.left >= 8 && r.left + 320 <= 382)
  }

  // Wider than viewport (menu 420px in 390px viewport) -> clamps to left margin 8, never negative
  {
    const r = placePopoverLeft({ left: 200, right: 236 }, 420, 0, 390)
    assert.deepEqual(r, { left: 8, side: 'right' }, 'menu wider than viewport clamps to viewportLeft + margin')
  }

  // Content widens while open: keeps locked side while it still fits
  {
    const open1 = placePopoverLeft({ left: 460, right: 500 }, 200, 0, 1000)
    assert.deepEqual(open1, { left: 460, side: 'left' })
    const open2 = placePopoverLeft({ left: 460, right: 500 }, 360, 0, 1000, { lockedSide: open1.side })
    assert.deepEqual(open2, { left: 460, side: 'left' }, 'widening keeps locked left side while it still fits')
  }

  // Content widens while open on right side: keeps right edge pinned
  {
    const open1 = placePopoverLeft({ left: 700, right: 740 }, 200, 0, 1000)
    assert.deepEqual(open1, { left: 540, side: 'right' })
    const open2 = placePopoverLeft({ left: 700, right: 740 }, 360, 0, 1000, { lockedSide: open1.side })
    assert.deepEqual(open2, { left: 380, side: 'right' }, 'widening keeps locked right edge pinned while it fits')
  }

  // Content widens while open until locked side no longer fits -> flips to opposite side when opposite fits
  {
    const flipped = placePopoverLeft({ left: 460, right: 520 }, 360, 0, 800, { lockedSide: 'left' })
    assert.deepEqual(flipped, { left: 160, side: 'right' }, 'flips from locked side to opposite side when locked side overflows and opposite fits')
  }

  // Content widens while open and neither side fits -> keeps side and clamps inside viewport
  {
    const clamped = placePopoverLeft({ left: 160, right: 200 }, 360, 0, 500, { lockedSide: 'left' })
    assert.deepEqual(clamped, { left: 132, side: 'left' }, 'clamps cleanly when widening overflows both sides')
  }

  // Custom margin (e.g. Conversation.tsx Runs pad = 12)
  {
    const r = placePopoverLeft({ left: 500, right: 540 }, 320, 0, 820, { margin: 12 })
    assert.deepEqual(r, { left: 220, side: 'right' })
    const nearEdge = placePopoverLeft({ left: 780, right: 814 }, 320, 0, 820, { margin: 12 })
    assert.deepEqual(nearEdge, { left: 488, side: 'right' }, 'respects custom 12px margin')
  }

  // Zoomed / panned visualViewport: visible slice [720, 1440] (midpoint 1080), button at 750..790
  {
    const r = placePopoverLeft({ left: 750, right: 790 }, 300, 720, 1440)
    assert.deepEqual(r, { left: 750, side: 'left' }, 'respects zoomed visualViewport offsetLeft and width')
  }

  // Zoomed visualViewport right half: visible slice [360, 1080] (midpoint 720), button at 760..800
  {
    const r = placePopoverLeft({ left: 760, right: 800 }, 240, 360, 1080)
    assert.deepEqual(r, { left: 560, side: 'right' }, 'aligns right inside right half of zoomed visualViewport')
  }

  console.log('popover-side: unit tests passed')
}

// ============================================================================
// 2. Real headless Chromium E2E across 390 / 820 / 1440 x zh-CN / en
// ============================================================================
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
  let lang = 'zh-CN'
  let theme = 'light'
  let seq = 1

  const agentSpecs = [
    { id: 'w1:p1', title: 'Fix login redirect', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/sample-app' },
    { id: 'w1:p2', title: 'Add export button', agent: 'claude', status: 'working', cwd: '/home/dev/projects/sample-api' },
    { id: 'w1:p3', title: 'Trace slow query', agent: 'codex', status: 'idle', cwd: '/home/dev/projects/reports' },
    { id: 'w1:p4', title: 'Update API docs', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/gateway' },
    { id: 'w1:p5', title: 'Frontend Menu Alignment', agent: 'codex', status: 'idle', cwd: '/home/dev/projects/sample-web' },
    { id: 'w1:p6', title: 'Review invoice form', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/billing' },
    { id: 'w1:p7', title: 'Storage Sync Verification', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/storage' },
    { id: 'w1:p8', title: 'Release Pipeline Checks', agent: 'codex', status: 'idle', cwd: '/home/dev/projects/release' },
    { id: 'w1:p9', title: 'Telemetry Dashboard Fix', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/telemetry' },
    { id: 'w1:p10', title: 'Auth Session Cleanup', agent: 'claude', status: 'idle', cwd: '/home/dev/projects/auth' },
  ]

  const hosts = [
    {
      id: 1,
      name: 'prod-node-101',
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
        agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
        checked_at: nowSec - 30,
      },
    },
    {
      id: 2,
      name: 'staging-node-202',
      address: '10.0.0.202',
      port: 22,
      username: 'dev',
      auth: 'key',
      credential_id: 1,
      host_key_trusted: true,
      last_connected_at: nowSec - 120,
      capabilities: {
        herdr: 'installed',
        tmux: 'installed',
        agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
        checked_at: nowSec - 30,
      },
    },
  ]

  const sessions = [
    {
      id: 'sess-main',
      host_id: 1,
      host_name: 'prod-node-101',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'work',
      display_name: 'Work',
      created_at: nowSec - 3600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'prod-node-101',
      meta: {
        t: 'herdr',
        session: 'work',
        version: '0.9.5',
        waiting: 0,
        workspaces: [
          {
            id: 'ws-1',
            label: 'sample-app',
            number: 1,
            status: 'active',
            focused: true,
            agents: agentSpecs.map((a, idx) => ({
              pane_id: a.id,
              agent: a.agent,
              status: a.status,
              title: a.title,
              since: nowMs - (idx + 1) * 60_000,
              cwd: a.cwd,
              session: `c-${a.id}`,
            })),
          },
        ],
      },
    },
    {
      id: 'sess-stage',
      host_id: 2,
      host_name: 'staging-node-202',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'stage',
      display_name: 'Stage',
      created_at: nowSec - 1800,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'staging-node-202',
      meta: {
        t: 'herdr',
        session: 'stage',
        version: '0.9.5',
        waiting: 0,
        workspaces: [],
      },
    },
  ]

  const credentials = [
    {
      id: 1,
      name: 'prod-ed25519-deploy-key',
      kind: 'private_key',
      public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockTestPublicKeyMaterialForLayoutChecksOnly tester@corral',
      fingerprint: 'SHA256:MockFingerprintAbCdEfGhIjKlMnOpQrStUvWxYz01234',
      created_at: nowSec - 86400 * 7,
    },
    {
      id: 2,
      name: 'staging-rsa-backup-key',
      kind: 'private_key',
      public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockTestPublicKeyMaterialSecondaryForTesting tester@corral',
      fingerprint: 'SHA256:MockFingerprintSecondKey567890AbCdEfGhIjKlMnOp',
      created_at: nowSec - 86400 * 2,
    },
  ]

  const adminUsers = [
    {
      id: 1,
      username: 'tester',
      display_name: 'Admin Tester',
      role: 'admin',
      disabled: false,
      totp: true,
      created_at: nowSec - 86400 * 30,
      open_sessions: 2,
      last_seen_at: nowSec - 30,
      has_password: true,
    },
    {
      id: 2,
      username: 'alice.chen',
      display_name: 'Alice Chen (Platform Infrastructure)',
      role: 'member',
      disabled: false,
      totp: false,
      created_at: nowSec - 86400 * 14,
      open_sessions: 1,
      last_seen_at: nowSec - 300,
      has_password: true,
    },
    {
      id: 3,
      username: 'bob.zhang',
      display_name: 'Bob Zhang',
      role: 'member',
      disabled: true,
      totp: false,
      created_at: nowSec - 86400 * 5,
      open_sessions: 0,
      last_seen_at: nowSec - 86400,
      has_password: true,
    },
  ]

  const makeConversation = (sid, pane) => {
    const spec = agentSpecs.find((a) => a.id === pane) || agentSpecs[0]
    return {
      available: true,
      bind: { pane: spec.id, pid: 4100, start: 100, session: `c-${spec.id}`, agent: spec.agent },
      agent_status: 'idle',
      title: spec.title,
      gen: seq,
      rev: seq,
      older: false,
      running: [],
      meta: {
        model: 'claude-sonnet-4-5',
        mode: 'default',
        effort: 'medium',
        context: 42000,
        window: 200000,
        branch: 'feat/menu-side',
      },
      entries: [
        {
          seq: 1,
          rev: 1,
          id: 'u-1',
          role: 'user',
          ts: new Date(nowMs - 120_000).toISOString(),
          parts: [{ kind: 'text', text: 'Please inspect the popover horizontal positioning rules across all views.' }],
        },
        {
          seq: 2,
          rev: 1,
          id: 'a-1',
          role: 'assistant',
          ts: new Date(nowMs - 60_000).toISOString(),
          parts: [{ kind: 'text', text: 'Checked Popover in ui.tsx: buttons in the left half now open rightward from the button left edge, while right-half buttons open leftward.' }],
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
        if (body.lang !== undefined) lang = body.lang
        if (body.theme !== undefined) theme = body.theme
        seq++
        sendJson(res, { ok: true, seq })
      })
      return
    }

    const me = { id: 1, username: 'tester', display_name: 'Admin Tester', role: 'admin', must_change_password: false }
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
      if (req.method === 'PUT' || req.method === 'POST') {
        void readBody(req).then(() => sendJson(res, { seq: ++seq, prefs: { lang, theme, onboardingDismissed: true } }))
        return
      }
      return sendJson(res, { seq, prefs: { lang, theme, onboardingDismissed: true } })
    }
    if (p === '/api/credentials') return sendJson(res, credentials)
    if (p === '/api/hosts') return sendJson(res, hosts)
    if (p === '/api/sessions') return sendJson(res, sessions)
    if (p === '/api/shared' || p === '/api/me/webhooks' || p === '/api/me/tokens' || p === '/api/recordings') return sendJson(res, [])
    if (p === '/api/admin/users') return sendJson(res, adminUsers)
    const adminUserMatch = /^\/api\/admin\/users\/(\d+)$/.exec(p)
    if (adminUserMatch) {
      const uid = Number(adminUserMatch[1])
      const u = adminUsers.find((x) => x.id === uid) || adminUsers[0]
      return sendJson(res, { ...u, host_count: 2, recording_count: 0, sessions: [], recent_audit: [] })
    }
    if (p === '/api/admin/sessions' || p === '/api/admin/invites' || p === '/api/admin/tokens' || p === '/api/admin/audit') return sendJson(res, [])
    if (p === '/api/admin/reply-refusals') return sendJson(res, { items: [], total: 0 })
    if (p === '/api/admin/screen-fallbacks') return sendJson(res, { items: [], total: 0 })

    const sessMatch = /^\/api\/sessions\/([^/]+)(?:\/(.*))?$/.exec(p)
    if (sessMatch) {
      const sid = sessMatch[1]
      const rest = sessMatch[2] || ''
      const s = sessions.find((x) => x.id === sid) || sessions[0]
      if (!rest) return sendJson(res, s)
      if (rest === 'conversation') return sendJson(res, makeConversation(sid, url.searchParams.get('pane') || 'w1:p1'))
      if (rest === 'conversation/turns') return sendJson(res, { gen: seq, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
      if (rest === 'screen') return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })
      if (rest === 'agent-launch-info') {
        return sendJson(res, {
          models: {
            claude: {
              models: [
                { value: 'claude-sonnet-4-5', label: 'Claude Sonnet 4.5', current: true },
                { value: 'claude-opus-4-1', label: 'Claude Opus 4.1 (Extended Context)' },
              ],
              source: 'cli',
              can_refresh: false,
            },
            codex: {
              models: [{ value: 'gpt-5.4', label: 'GPT-5.4', current: true }],
              source: 'cli',
              can_refresh: false,
            },
          },
          recent_dirs: [
            '/home/dev/projects/sample-app',
            '/home/dev/projects/sample-monorepo-workspace/packages/web/src/components',
            '/srv/beta-service',
          ],
          preflight: {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
            checked_at: nowSec,
          },
        })
      }
      if (rest === 'agent-models') {
        return sendJson(res, {
          models: [
            { value: 'claude-sonnet-4-5', label: 'Claude Sonnet 4.5', current: true },
            { value: 'claude-opus-4-1', label: 'Claude Opus 4.1 (Extended Context)' },
          ],
          source: 'cli',
          can_refresh: false,
        })
      }
      if (rest === 'agent-modes') return sendJson(res, { modes: ['default', 'plan', 'acceptEdits'] })
      if (rest === 'quota') return sendJson(res, { available: false })
      if (rest === 'git') return sendJson(res, { ok: false })
      if (rest === 'files') return sendJson(res, { dir: '/home/dev/projects/sample-app', entries: [] })
      if (rest === 'bg-commands') return sendJson(res, { commands: [] })
      return sendJson(res, { ok: true })
    }

    if (p.startsWith('/api/')) return sendJson(res, {})
    return null
  }

  return { handler, agentSpecs }
}

const chromeBin = findChromium()
if (!chromeBin || typeof WebSocket !== 'function') {
  const msg = 'popover-side: skipped browser checks (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) throw new Error(msg)
  console.log(msg)
  process.exit(0)
}

const distDir = await appDist()
const mock = createMockServer()
const apiDelayMs = Number(process.env.CORRAL_TEST_API_DELAY_MS || '0')
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/') && url.pathname !== '/api/_test/state' && apiDelayMs > 0) {
    setTimeout(() => {
      mock.handler(req, res)
    }, apiDelayMs)
    return
  }
  const handled = mock.handler(req, res)
  if (handled !== null) return
  const rel = url.pathname === '/' ? '/index.html' : url.pathname
  const filePath = join(distDir, rel)
  const target = existsSync(filePath) && !filePath.endsWith('/') ? filePath : join(distDir, 'index.html')
  const ext = extname(target)
  res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
  res.end(readFileSync(target))
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const { port } = server.address()
const baseUrl = `http://127.0.0.1:${port}`

const userDataDir = mkdtempSync(join(webDir, 'node_modules', '.cache', 'chrome-popover-side-'))
const chrome = spawn(
  chromeBin,
  [
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    ...testBrowserFlags,
    '--remote-debugging-port=0',
    `--user-data-dir=${userDataDir}`,
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'] },
)

let cdpUrl = ''
const cdpReady = new Promise((resolveReady, rejectReady) => {
  let buf = ''
  const timer = setTimeout(() => rejectReady(new Error(`Timed out waiting for Chrome DevTools URL. stderr:\n${buf}`)), 20_000)
  chrome.stderr.on('data', (chunk) => {
    buf += chunk.toString()
    const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(buf)
    if (m) {
      clearTimeout(timer)
      resolveReady(m[1])
    }
  })
  chrome.on('exit', (code) => {
    clearTimeout(timer)
    rejectReady(new Error(`Chrome exited early (${code}). stderr:\n${buf}`))
  })
})

let ws
try {
  cdpUrl = await cdpReady
  const cdpPort = Number(new URL(cdpUrl).port)
  const target = await waitPageTarget(cdpPort)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((res, rej) => {
    ws.addEventListener('open', res, { once: true })
    ws.addEventListener('error', rej, { once: true })
  })

  let msgId = 1
  const pending = new Map()
  const loadWaiters = []
  ws.addEventListener('message', (ev) => {
    const data = JSON.parse(String(ev.data))
    if (data.method === 'Page.loadEventFired') {
      while (loadWaiters.length) loadWaiters.shift()()
    }
    if (data.id && pending.has(data.id)) {
      const { resolve: res, reject: rej } = pending.get(data.id)
      pending.delete(data.id)
      if (data.error) rej(new Error(data.error.message || JSON.stringify(data.error)))
      else res(data.result)
    }
  })
  const waitLoadEvent = (timeoutMs = 15_000) =>
    new Promise((res, rej) => {
      const done = () => {
        clearTimeout(timer)
        res()
      }
      const timer = setTimeout(() => {
        const idx = loadWaiters.indexOf(done)
        if (idx >= 0) loadWaiters.splice(idx, 1)
        rej(new Error(`Timed out waiting for Page.loadEventFired after ${timeoutMs}ms`))
      }, timeoutMs)
      loadWaiters.push(done)
    })
  const send = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = msgId++
      pending.set(id, { resolve: res, reject: rej })
      ws.send(JSON.stringify({ id, method, params }))
    })

  await send('Page.enable')
  // bringToFront returns before a busy browser has given the page focus.
  await send('Emulation.setFocusEmulationEnabled', { enabled: true })
  await send('Runtime.enable')
  await send('DOM.enable')
  await send('Page.bringToFront')
  const cpuThrottle = Number(process.env.CORRAL_TEST_CPU_THROTTLE || '0')
  if (Number.isFinite(cpuThrottle) && cpuThrottle > 1) {
    await send('Emulation.setCPUThrottlingRate', { rate: cpuThrottle })
  }

  const evalJson = async (expr) => {
    const res = await send('Runtime.evaluate', {
      expression: `(() => { return (${expr}); })()`,
      returnByValue: true,
      awaitPromise: true,
    })
    if (res.exceptionDetails) {
      throw new Error(`eval failed: ${res.exceptionDetails.text || JSON.stringify(res.exceptionDetails)}`)
    }
    return res.result?.value
  }

  const waitFor = async (expr, label, timeoutMs = 10_000) => {
    const start = Date.now()
    while (Date.now() - start < timeoutMs) {
      const v = await evalJson(expr)
      if (v) return v
      await new Promise((r) => setTimeout(r, 50))
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  const realClick = async (x, y, button = 'left') => {
    const buttons = button === 'right' ? 2 : 1
    await send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y, button: 'none', buttons: 0 })
    await send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button, buttons, clickCount: 1 })
    await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button, buttons: 0, clickCount: 1 })
  }

  const clickSelector = async (sel, label) => {
    await waitFor(
      `(() => {
        const el = document.querySelector(${JSON.stringify(sel)});
        if (!el) return false;
        el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        const r = el.getBoundingClientRect();
        return r.width > 0 && r.height > 0;
      })()`,
      `visible ${label || sel}`,
    )
    // Wait for scrollIntoView's scroll event and any concurrent layout shift to settle
    // across two animation frames before capturing coordinates and clicking.
    const rect = await waitGeometryStable(
      evalJson,
      `(() => {
        const el = document.querySelector(${JSON.stringify(sel)});
        if (!el) return null;
        const r = el.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0) return null;
        return {
          left: Math.round(r.left * 2) / 2,
          right: Math.round(r.right * 2) / 2,
          top: Math.round(r.top * 2) / 2,
          bottom: Math.round(r.bottom * 2) / 2,
          width: Math.round(r.width * 2) / 2,
          height: Math.round(r.height * 2) / 2,
        };
      })()`,
      `stable ${label || sel}`,
    )
    await realClick(rect.left + rect.width / 2, rect.top + rect.height / 2)
    return rect
  }

  const closeAnyMenu = async () => {
    await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
    await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
    await waitFor(`!document.querySelector('[role="menu"], [role="listbox"].listbox-select-pop, .new-agent-hm-pop, .new-agent-hm-sheet, .convo-runs-pop, .agent-tabs-overflow-pop')`, 'menu closed', 4000)
  }

  const setViewport = async (width, height, opts = {}) => {
    const coarse = !!opts.coarse
    const noHover = !!opts.noHover
    await send('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: 2,
      mobile: coarse,
    })
    await send('Emulation.setTouchEmulationEnabled', coarse ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    await send('Emulation.setEmulatedMedia', {
      media: 'screen',
      features: [
        { name: 'pointer', value: coarse ? 'coarse' : 'fine' },
        { name: 'any-pointer', value: coarse ? 'coarse' : 'fine' },
        { name: 'hover', value: noHover || coarse ? 'none' : 'hover' },
        { name: 'any-hover', value: noHover || coarse ? 'none' : 'hover' },
        { name: 'prefers-reduced-motion', value: 'reduce' },
      ],
    })
    await waitViewportReady(evalJson, width, height, { mobile: coarse })
  }

  const setAppState = async ({ lang, theme }) => {
    await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ lang, theme }),
    })
  }

  const seedTabs = async () => {
    // Seed 10 open agent tabs so the tab bar overflows and shows the "All tabs" dropdown button.
    const tabs = mock.agentSpecs.map((a, i) => ({
      id: `t-${i + 1}`,
      key: `h:1:herdr:work:${a.id}`,
      s: 'sess-main',
      pane: a.id,
      title: a.title,
      program: a.agent,
    }))
    const workspace = {
      v: 2,
      user: 1,
      groups: [{ id: 'g-1', tabs, front: 't-1' }],
      focusedGroupId: 'g-1',
      direction: 'row',
      ratioRow: 0.5,
      ratioCol: 0.5,
    }
    await evalJson(`(() => {
      localStorage.setItem('corral.u.1.agentTabs', ${JSON.stringify(JSON.stringify(workspace))});
      localStorage.setItem('corral.convoSide', '1');
      localStorage.setItem('corral.u.1.convoSide', '1');
      sessionStorage.setItem('corral.u.1.agentFront', 't-1');
      sessionStorage.setItem('corral.u.1.agentViewState', JSON.stringify({ focusedGroupId: 'g-1', fronts: { 'g-1': 't-1' } }));
      return true;
    })()`)
  }

  const navigateAndWait = async (path, label) => {
    const loaded = waitLoadEvent()
    await send('Page.navigate', { url: `${baseUrl}${path}` })
    await loaded
    const targetPath = new URL(path, baseUrl).pathname
    await waitFor(
      `location.pathname === ${JSON.stringify(targetPath)} && document.readyState === 'complete' && Boolean(document.getElementById('root')?.firstElementChild)`,
      label,
    )
  }

  const goto = async (path, { lang, theme, seedAgentTabs = false }) => {
    await setAppState({ lang, theme })
    const curOrigin = await evalJson(`location.origin`)
    if (curOrigin !== baseUrl) {
      await navigateAndWait(path, `boot ${path}`)
    }
    await evalJson(`(() => {
      localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
      localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
      localStorage.setItem('corral.prefs.1', JSON.stringify({ lang: ${JSON.stringify(lang)}, onboardingDismissed: true }));
      localStorage.setItem('corral.prefs.last', JSON.stringify({ lang: ${JSON.stringify(lang)}, onboardingDismissed: true }));
      return true;
    })()`)
    if (seedAgentTabs) await seedTabs()
    await navigateAndWait(path, `load ${path}`)
  }

  const captureShot = async (name) => {
    if (!shotsDirArg) return
    mkdirSync(shotsDirArg, { recursive: true })
    const { data } = await send('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  const assertMenuGeometry = async ({ label, btnRect, menuSel = '.menu[role="menu"]', margin = 8, checkNotCoverRail = false, expectSide = null }) => {
    const geom = await waitGeometryStable(
      evalJson,
      `(() => {
        const m = document.querySelector(${JSON.stringify(menuSel)});
        if (!m) return null;
        const r = m.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0 || r.left < -1000) return null;
        const railEl = document.querySelector('.wb-rail');
        const rail = railEl ? railEl.getBoundingClientRect() : null;
        return {
          menu: {
            left: Math.round(r.left * 2) / 2,
            right: Math.round(r.right * 2) / 2,
            top: Math.round(r.top * 2) / 2,
            bottom: Math.round(r.bottom * 2) / 2,
            width: Math.round(r.width * 2) / 2,
            height: Math.round(r.height * 2) / 2,
          },
          rail: rail && rail.width > 0 ? { left: rail.left, right: rail.right, width: rail.width } : null,
          vw: window.visualViewport ? window.visualViewport.width : window.innerWidth,
          vl: window.visualViewport ? window.visualViewport.offsetLeft : 0,
          vh: window.visualViewport ? window.visualViewport.height : window.innerHeight,
        };
      })()`,
      `positioned ${label} (${menuSel})`,
      10_000,
    )

    const { menu, rail, vw, vl, vh } = geom
    const vr = vl + vw
    const minLeft = vl + margin
    const maxRight = vr - margin

    // 1. Menu completely within viewport horizontally and vertically
    assert.ok(
      menu.left >= vl - 0.5 && menu.right <= vr + 0.5,
      `${label}: menu horizontally outside viewport [${vl}, ${vr}] -> [${menu.left}, ${menu.right}]`,
    )
    assert.ok(
      menu.top >= -0.5 && menu.bottom <= vh + 0.5,
      `${label}: menu vertically outside viewport [0, ${vh}] -> [${menu.top}, ${menu.bottom}]`,
    )

    // 2. Edge alignment with trigger button (within 2px) whenever either side fits within viewport margin
    const canFitLeft = btnRect.left >= minLeft - 0.5 && btnRect.left + menu.width <= maxRight + 0.5
    const canFitRight = btnRect.right - menu.width >= minLeft - 0.5 && btnRect.right <= maxRight + 0.5
    const leftDiff = Math.abs(menu.left - btnRect.left)
    const rightDiff = Math.abs(menu.right - btnRect.right)
    const btnMid = (btnRect.left + btnRect.right) / 2
    const vpMid = (vl + vr) / 2

    if (canFitLeft || canFitRight) {
      assert.ok(
        Math.min(leftDiff, rightDiff) <= 2,
        `${label}: neither edge aligns within 2px of button (btn=[${btnRect.left.toFixed(1)}, ${btnRect.right.toFixed(1)}], menu=[${menu.left.toFixed(1)}, ${menu.right.toFixed(1)}], leftDiff=${leftDiff.toFixed(1)}, rightDiff=${rightDiff.toFixed(1)})`,
      )
      if (expectSide === 'left' && canFitLeft) {
        assert.ok(leftDiff <= 2, `${label}: expected left-edge alignment, got leftDiff=${leftDiff.toFixed(1)}`)
      } else if (expectSide === 'right' && canFitRight) {
        assert.ok(rightDiff <= 2, `${label}: expected right-edge alignment, got rightDiff=${rightDiff.toFixed(1)}`)
      } else if (!expectSide) {
        if (btnMid <= vpMid && canFitLeft) {
          assert.ok(
            leftDiff <= 2,
            `${label}: button in left half (mid=${btnMid.toFixed(1)} <= ${vpMid.toFixed(1)}) should align left edge (leftDiff=${leftDiff.toFixed(1)})`,
          )
        } else if (btnMid > vpMid && canFitRight) {
          assert.ok(
            rightDiff <= 2,
            `${label}: button in right half (mid=${btnMid.toFixed(1)} > ${vpMid.toFixed(1)}) should align right edge (rightDiff=${rightDiff.toFixed(1)})`,
          )
        }
      }
    }

    // 3. Sidebar sort menu must NEVER cover left navigation rail
    if (checkNotCoverRail && rail) {
      assert.ok(
        menu.left >= rail.right - 1,
        `${label}: menu left (${menu.left.toFixed(1)}) covers left navigation rail (rail.right=${rail.right.toFixed(1)})`,
      )
    }

    return geom
  }

  let checks = 0
  const widths = [390, 820, 1440]
  const langs = ['zh-CN', 'en']
  // Run full 390/820/1440 x zh-CN/en matrix in light mode; also capture dark theme shots when --shots-dir is passed.
  const themes = shotsDirArg ? ['light', 'dark'] : ['light']

  for (const theme of themes) {
    for (const lang of langs) {
      for (const vw of widths) {
        // Only run dark mode screenshots for the primary visual check widths (all 3 widths in zh-CN + 1440 in en) to keep runtime brisk while covering full light+dark sets.
        if (theme === 'dark' && lang === 'en' && vw !== 1440) continue

        const vh = vw === 390 ? 844 : 900
        const tag = `${theme}-${lang}-${vw}`
        await setViewport(vw, vh)

        // --- A. Agents page: Sidebar sort (when present), Sidebar row `⋯`, All tabs, Top bar `⋯`, Message `⋯`, New agent dialog menus, Runs ctx ---
        await goto('/agents', { lang, theme, seedAgentTabs: true })
        await waitFor(`Boolean(document.querySelector('.wb-tree-menu-btn, .list-order-btn, .convo-bar-more'))`, `${tag}: agents view loaded`)

        // On 390px, /agents may open directly into the active conversation or the phone list.
        // Ensure we visit the list view first if the sidebar row menu button isn't currently visible.
        const hasSideNow = await evalJson(`(() => { const el = document.querySelector('.wb-tree-menu-btn, .list-order-btn'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`)
        if (!hasSideNow) {
          // Open picker/list on narrow screen
          const backOrPick = await evalJson(`(() => {
            const el = document.querySelector('.convo-bar-pick, .convo-side-btn, a[href="/"], a[href="/agents"]');
            if (!el) return null;
            const r = el.getBoundingClientRect();
            return r.width > 0 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null;
          })()`)
          if (backOrPick) {
            await realClick(backOrPick.x, backOrPick.y)
            await waitFor(`(() => { const el = document.querySelector('.wb-tree-menu-btn, .list-order-btn'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`, `${tag}: sidebar menu btn visible`)
          }
        }

        // 1. Sidebar sort menu (legacy AgentList only; HostProjectTree uses status-invariant ordering)
        const hasSortBtn = await evalJson(`(() => { const el = document.querySelector('.list-order-btn'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`)
        if (hasSortBtn) {
          const btnRect = await clickSelector('.list-order-btn', `${tag}: sidebar sort`)
          await assertMenuGeometry({ label: `${tag}/sidebar-sort`, btnRect, checkNotCoverRail: true })
          checks++
          if (vw === 1440 || (lang === 'zh-CN' && (vw === 820 || vw === 390))) {
            await captureShot(`sidebar-sort-${tag}`)
          }
          await closeAnyMenu()
        }

        // 2. Sidebar agent row `⋯`
        {
          const btnRect = await clickSelector('.wb-tree-menu-btn, .convo-list-dots', `${tag}: sidebar row dots`)
          await assertMenuGeometry({ label: `${tag}/sidebar-row-dots`, btnRect, checkNotCoverRail: true })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`sidebar-row-dots-${tag}`)
          }
          await closeAnyMenu()
        }

        // 2b. Right-click `at === 'point'` context menu on sidebar row (verify point placement unchanged, desktop)
        if (vw === 1440 && lang === 'zh-CN' && theme === 'light') {
          const hasLegacyRow = await evalJson(`(() => { const el = document.querySelector('.convo-list-row'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`)
          if (hasLegacyRow) {
            const rowPt = await waitFor(
              `(() => {
                const el = document.querySelector('.convo-list-row');
                if (!el) return null;
                const r = el.getBoundingClientRect();
                return r.width > 0 ? { x: Math.round(r.left + 80), y: Math.round(r.top + r.height / 2) } : null;
              })()`,
              `${tag}: sidebar row for context menu`,
            )
            await realClick(rowPt.x, rowPt.y, 'right')
            const ptGeom = await waitFor(
              `(() => {
                const m = document.querySelector('.menu[role="menu"]');
                if (!m) return null;
                const r = m.getBoundingClientRect();
                return r.width > 0 && r.left > -1000 ? { left: r.left, top: r.top } : null;
              })()`,
              `${tag}: point context menu`,
            )
            assert.ok(Math.abs(ptGeom.left - rowPt.x) <= 2, `${tag}/point-menu: expected left near click x=${rowPt.x}, got ${ptGeom.left}`)
            checks++
            await closeAnyMenu()
          }
        }

        // Ensure picker overlay or workbench slide-over drawer is closed and conversation is open before testing conversation chrome
        const hasOpenPicker = await evalJson(`Boolean(document.querySelector('.convo-picker, .convo-side.is-drawer'))`)
        if (hasOpenPicker) {
          await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await waitFor(`!document.querySelector('.convo-picker, .convo-side.is-drawer')`, `${tag}: picker closed`)
        }
        const hasConvoBar = await evalJson(`(() => { const el = document.querySelector('.convo-bar-more'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`)
        if (!hasConvoBar) {
          await clickSelector('button.wb-tree-session-main, button.convo-list-row[data-row]', `${tag}: open first agent convo`)
          await waitFor(`(() => { const el = document.querySelector('.convo-bar-more'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`, `${tag}: convo bar visible`)
        }

        // 3. Tab bar "All tabs" menu (visible on desktop/tablet workbench when tabs overflow)
        const hasAllTabs = await evalJson(`(() => {
          const el = document.querySelector('.agent-tabs-all-btn, .term-tab-new[aria-haspopup="menu"]');
          return Boolean(el && el.getBoundingClientRect().width > 0);
        })()`)
        if (hasAllTabs) {
          const btnRect = await clickSelector('.agent-tabs-all-btn, .term-tab-new[aria-haspopup="menu"]', `${tag}: all tabs`)
          await assertMenuGeometry({ label: `${tag}/tabs-all`, btnRect, menuSel: '.agent-tabs-overflow-pop, .menu[role="menu"]' })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`tabs-all-${tag}`)
          }
          await closeAnyMenu()
        } else if (vw >= 820) {
          throw new Error(`${tag}: expected "All tabs" button to be visible at width ${vw}`)
        }

        // 4. Conversation top bar `⋯`
        {
          const btnRect = await clickSelector('.convo-bar-more', `${tag}: convo top bar dots`)
          await assertMenuGeometry({ label: `${tag}/convo-bar-dots`, btnRect })
          checks++
          if (lang === 'zh-CN' && (vw === 1440 || vw === 390)) {
            await captureShot(`convo-bar-dots-${tag}`)
          }
          await closeAnyMenu()
        }

        // 5. Conversation status bar `Runs` context popup (`.convo-runs-ctx`; sheet on <= 640px, popover above 640px)
        const hasCtxBtn = await evalJson(`(() => {
          const el = document.querySelector('.convo-runs-ctx');
          return Boolean(el && el.getBoundingClientRect().width > 0);
        })()`)
        if (hasCtxBtn && vw > 640) {
          const btnRect = await clickSelector('.convo-runs-ctx', `${tag}: runs ctx btn`)
          await assertMenuGeometry({ label: `${tag}/runs-ctx`, btnRect, menuSel: '.convo-runs-pop:not(.is-sheet)', margin: 12 })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`runs-ctx-${tag}`)
          }
          await closeAnyMenu()
        }

        // 6. Conversation message `⋯` (`.convo-meta-more`: shown under @media (hover: none), keep pointer: fine so Popover is tested)
        {
          await setViewport(vw, vh, { noHover: true })
          const btnRect = await clickSelector('.convo-meta-more', `${tag}: message dots`)
          await assertMenuGeometry({ label: `${tag}/convo-msg-dots`, btnRect })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`convo-msg-dots-${tag}`)
          }
          await closeAnyMenu()
          await setViewport(vw, vh)
        }

        // 7. New Agent Dialog / Draft Pane menus (Session listbox, Model menu, Recent folders menu)
        {
          const openNewBtn = await evalJson(`(() => {
            const el = document.querySelector('.wb-tree-new-btn, .list-new-btn');
            if (!el) return null;
            const r = el.getBoundingClientRect();
            return r.width > 0 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null;
          })()`)
          if (openNewBtn) {
            await realClick(openNewBtn.x, openNewBtn.y)
          } else {
            // Trigger global Alt+N shortcut when sidebar list is collapsed (e.g. 390/820 convo view)
            await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1, windowsVirtualKeyCode: 78 })
            await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'n', code: 'KeyN', modifiers: 1, windowsVirtualKeyCode: 78 })
          }
          await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, `${tag}: new agent dialog open`)
          await waitFor(`Boolean(document.querySelector('#new-agent-model-select'))`, `${tag}: model select rendered`)
          // Cached host capabilities must already show the 2 installed agents on open
          // so the sheet never jumps when /agent-launch-info confirms them.
          const openCheck = await evalJson(`(() => {
            const kinds = document.querySelector('.new-agent-kinds');
            const modelBtn = document.querySelector('#new-agent-model-select');
            const browse = document.querySelector('.new-agent-dir-browse');
            const br = browse ? browse.getBoundingClientRect() : null;
            return {
              isDraft: Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')),
              count: kinds ? kinds.getAttribute('data-count') : (modelBtn ? modelBtn.getAttribute('data-installed-count') : null),
              top: br ? br.top : null,
            };
          })()`)
          assert.equal(openCheck.count, '2', `${tag}: expected cached 2 installed agents immediately on open, got ${openCheck.count}`)
          assert.ok(openCheck.top !== null, `${tag}: expected folder browse button immediately on open`)

          // 7a. Session select inside NewAgentDialog (ListboxSelect on desktop/tablet; sheet dialog on <=520px)
          const sessBtn = await waitFor(
            `(() => {
              const el = document.querySelector('#new-agent-session-select');
              if (!el) return null;
              const r = el.getBoundingClientRect();
              return r.width > 0 ? { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height } : null;
            })()`,
            `${tag}: new agent session select`,
          )
          if (vw > 520) {
            await realClick(sessBtn.left + sessBtn.width / 2, sessBtn.top + sessBtn.height / 2)
            await assertMenuGeometry({ label: `${tag}/new-agent-session`, btnRect: sessBtn, menuSel: '.listbox-select-pop[role="listbox"]', expectSide: 'left' })
            checks++
            await closeAnyMenu()
          }

          // 7b. Model and thinking-level fields (Two-Level Picker .new-agent-hm-pop in draft pane, ListboxSelect in modal; bottom sheet on <=520px/560px)
          if (vw > 520) {
            const modelMenuSel = openCheck.isDraft && vw >= 560 ? '.new-agent-hm-pop' : '.listbox-select-pop'
            const listSel = '.listbox-select-pop'
            const modelRect = await clickSelector('#new-agent-model-select', `${tag}: new agent model list`)
            await assertMenuGeometry({ label: `${tag}/new-agent-model`, btnRect: modelRect, menuSel: modelMenuSel, expectSide: 'left' })
            checks++
            if (openCheck.isDraft && vw >= 560) {
              const inlineEffortOk = await evalJson(`(() => {
                const pop = document.querySelector('.new-agent-hm-pop');
                const row = pop?.querySelector('.new-agent-hm-effort-row');
                if (!pop || !row) return false;
                const pr = pop.getBoundingClientRect();
                const rr = row.getBoundingClientRect();
                return rr.width > 0 && rr.left >= pr.left - 1 && rr.right <= pr.right + 1 && rr.bottom <= pr.bottom + 1;
              })()`)
              assert.equal(inlineEffortOk, true, `${tag}/new-agent-inline-effort must stay inside .new-agent-hm-pop`)
              checks++
            }
            if (lang === 'zh-CN' && vw === 1440) {
              await captureShot(`new-agent-model-${tag}`)
            }
            await closeAnyMenu()
            const effortReady = await evalJson(`(() => { const el = document.querySelector('#new-agent-effort-select'); return Boolean(el && !el.disabled && el.getBoundingClientRect().width > 0); })()`)
            if (effortReady) {
              const effortRect = await clickSelector('#new-agent-effort-select', `${tag}: new agent thinking level list`)
              await assertMenuGeometry({ label: `${tag}/new-agent-effort`, btnRect: effortRect, menuSel: listSel, expectSide: 'left' })
              checks++
              await closeAnyMenu()
            }
          }

          // 7c. Recent folders `<Menu>` inside NewAgentDialog
          const hasRecent = await evalJson(`(() => { const el = document.querySelector('.new-agent-dir-recent'); return Boolean(el && el.getBoundingClientRect().width > 0); })()`)
          if (hasRecent) {
            const btnRect = await clickSelector('.new-agent-dir-recent', `${tag}: new agent recent dirs`)
            await assertMenuGeometry({ label: `${tag}/new-agent-recent`, btnRect })
            checks++
            await closeAnyMenu()
          }
          const settleTop = await evalJson(`(() => {
            const browse = document.querySelector('.new-agent-dir-browse');
            return browse ? browse.getBoundingClientRect().top : null;
          })()`)
          assert.ok(settleTop !== null && Math.abs(settleTop - openCheck.top) <= 0.5, `${tag}: folder button moved from ${openCheck.top} to ${settleTop}`)

          // Close NewAgentDialog / Draft Pane
          await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, `${tag}: new agent dialog closed`)
        }

        // --- B. Hosts page: help menu, sort menu (when present), and row `⋯` menu ---
        await goto('/hosts', { lang, theme })
        await waitFor(
          `Boolean(document.querySelector('.hosts-help-btn')) && Boolean(document.querySelector('.hosts-row-more:not(.is-sr-focus)'))`,
          `${tag}: hosts page and rows loaded`,
        )
        {
          const btnRect = await clickSelector('.hosts-help-btn', `${tag}: hosts help menu`)
          await assertMenuGeometry({ label: `${tag}/hosts-help`, btnRect })
          checks++
          await closeAnyMenu()
        }
        const hasHostsSort = await evalJson(`(() => {
          const el = document.querySelector('.hosts-sort-btn');
          return Boolean(el && el.getBoundingClientRect().width > 0);
        })()`)
        if (hasHostsSort) {
          const btnRect = await clickSelector('.hosts-sort-btn', `${tag}: hosts sort menu`)
          await assertMenuGeometry({ label: `${tag}/hosts-sort`, btnRect })
          checks++
          await closeAnyMenu()
        }
        const hasHostRowMore = await evalJson(`(() => {
          const el = document.querySelector('.hosts-row-more:not(.is-sr-focus)');
          return Boolean(el && el.getBoundingClientRect().width > 0);
        })()`)
        if (hasHostRowMore) {
          const btnRect = await clickSelector('.hosts-row-more:not(.is-sr-focus)', `${tag}: hosts row dots`)
          await assertMenuGeometry({ label: `${tag}/hosts-row-dots`, btnRect })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`hosts-row-dots-${tag}`)
          }
          await closeAnyMenu()
        }

        // --- C. Keys page: inline row `⋯` ---
        await goto('/keys', { lang, theme })
        await waitFor(`Boolean(document.querySelector('.hosts-row-more:not(.keys-row-copy)'))`, `${tag}: keys page loaded`)
        {
          const btnRect = await clickSelector('.hosts-row-more:not(.keys-row-copy)', `${tag}: keys row dots`)
          await assertMenuGeometry({ label: `${tag}/keys-row-dots`, btnRect })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`keys-row-dots-${tag}`)
          }
          await closeAnyMenu()
        }

        // --- D. Admin users page: user row `⋯` ---
        await goto('/admin/users', { lang, theme })
        const adminRowSel = '.desk-col-menu .icon-btn, .row-actions .icon-btn'
        // Wait for both user rows AND the concurrent CorraldPolicyStatus banner (.admin-policy)
        // that renders above the list; otherwise .admin-policy mounting between measurement and
        // click shifts the row down ~90px and causes the click to miss .icon-btn.
        await waitFor(
          `(() => {
            const el = document.querySelector(${JSON.stringify(adminRowSel)});
            const policy = document.querySelector('.admin-policy');
            return Boolean(el && el.getBoundingClientRect().width > 0 && policy && policy.getBoundingClientRect().height > 0);
          })()`,
          `${tag}: admin users and policy banner loaded`,
        )
        {
          // On desktop table view, selecting a row opens the right-hand detail aside and shifts the table;
          // select the row first so the ⋯ button is visible and stationary before clicking it.
          const hasDeskRow = await evalJson(`Boolean(document.querySelector('tr[data-user="2"] .desk-col-menu .icon-btn'))`)
          let targetSel = adminRowSel
          if (hasDeskRow) {
            await clickSelector('tr[data-user="2"] .desk-col-user', `${tag}: select admin user row`)
            await waitFor(`Boolean(document.querySelector('tr[data-user="2"].is-sel'))`, `${tag}: admin row selected`)
            targetSel = 'tr[data-user="2"] .desk-col-menu .icon-btn'
          }
          const btnRect = await clickSelector(targetSel, `${tag}: admin user row dots`)
          await assertMenuGeometry({ label: `${tag}/admin-user-row`, btnRect })
          checks++
          if (lang === 'zh-CN' && vw === 1440) {
            await captureShot(`admin-user-row-${tag}`)
          }
          await closeAnyMenu()
        }
      }
    }
  }

  // --- E. Phone coarse-pointer check: Menu still opens as bottom sheet Dialog, unchanged ---
  {
    await setViewport(390, 844, { coarse: true })
    await goto('/hosts', { lang: 'zh-CN', theme: 'light' })
    await waitFor(`Boolean(document.querySelector('.hosts-help-btn'))`, 'coarse: hosts loaded')
    await clickSelector('.hosts-help-btn', 'coarse: hosts help menu')
    const isSheet = await waitFor(
      `Boolean(document.querySelector('[role="dialog"] .sheet-list[role="menu"]'))`,
      'coarse: bottom sheet dialog rendered',
    )
    assert.equal(isSheet, true, 'coarse touch screen must keep opening bottom sheet dialog')
    checks++
  }

  assert.ok(checks >= 70, `popover-side: expected at least 70 geometry assertions, got ${checks}`)
  console.log(`popover-side: real Chromium E2E passed (${checks} menu geometry assertions across 390/820/1440 x zh-CN/en)`)
} finally {
  try {
    ws?.close()
  } catch {
    // ignore
  }
  chrome.kill('SIGTERM')
  server.close()
  removeTempDir(userDataDir)
}
