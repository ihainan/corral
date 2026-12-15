// Real headless Chromium E2E test for the unified NewAgentDialog:
// 1. Entry points (+, command palette, Alt+N, cross-page Alt+N, host-targeted palette)
//    all open the same .new-agent-dialog; .quick-new never exists.
// 2. Smart defaults match the currently viewed conversation (session + dir) only when
//    that session is still available (lost/closed sessions never leak dir into another
//    session); with no conversation in view, last-used folder on the host beats running
//    agent folders; terminal page (/t/:id) Alt+N and palette plain "New agent" target
//    that terminal's host & session without leaking the agents page's last conversation.
// 3. Leave-guard safety: Alt+N / palette from real /settings/account with unsaved edits
//    drops the ask when staying, and opens the dialog only when leave is confirmed.
// 4. Deterministic gated double-Enter dedup, model-field zero-height-jump while loading,
//    and pending-preflight start wait (stops on preflight error, starts on ok, Escape/Cancel
//    or editing a field cancels pending start, 2.5s timeout starts anyway).
// 5. Keyboard rules: initial focus on checked agent card (no soft keyboard on touch),
//    digits 1-5 select only in card group without launching, canonical card order,
//    Enter on Session/Model opens dropdown without launching, Ctrl+Enter inside open
//    Session ListboxSelect / Model Menu / Recent Folders Menu NEVER submits,
//    Ctrl+Enter on Resume tab NEVER submits, Enter in Folder submits when valid,
//    Enter in Textarea inserts newline, Ctrl+Enter submits on New tab, IME composition
//    Enter never submits, all-missing preflight moves focus to Re-check (never BODY).
// 6. Folder controls: unfocused display shortens home to ~/... with white-space: pre
//    preserving space runs, focusing/editing keeps the real absolute path (never rewrites
//    to ~/ on send), ~/x and /home/<user>/x stay distinct in Recent folders <Menu>,
//    Browse opens RemoteDirPickerDialog and returns focus, Choose a worktree opens
//    WorktreePickerDialog and returns focus.
// 7. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3 agents:
//    equal card heights, 3+2 / 2x2 / 1-row phone grid, every text scrollWidth <= clientWidth
//    (excluding dir box, separately checked via Range.getClientRects that trailing '/terminal'
//    is visible inside the box and left of .new-agent-dir-recent and .new-agent-dir-browse),
//    zero horizontal overflow, touch hit targets >= 44px on coarse pointer viewports.
// Optional: pass `--shots-dir=<dir>` to capture screenshots into `.brief/shots`.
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

const LONG_DIR_PATH = '/home/ihainan/shared/projects/corral-monorepo-workspace/packages/web/src/components/terminal'
const CUR_CONVO_DIR = '/home/ihainan/shared/projects/corral-work'
const BETA_DIR = '/srv/beta-service'
const LOST_SESS_DIR = '/srv/lost-session-dir'

function createMockServerState() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)

  let lang = 'zh-CN'
  let theme = 'light'
  let agentCount = 5 // 5 | 4 | 3
  let preflightMode = 'ok' // 'ok' | 'missing_dir' | 'missing_agent' | 'all_missing' | 'no_mux'
  let lostSessMode = 'none' // 'none' | 'active' | 'lost'
  let host1RecentDirs = [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH]
  let seq = 1
  const requests = []

  // Deterministic server-side hold/release gates (no timing races!)
  const gates = {
    launchInfo: { held: false, arrivals: 0, waiters: [] },
    models: { held: false, arrivals: 0, waiters: [] },
    startAgent: { held: false, arrivals: 0, waiters: [] },
  }
  const passGate = (name, run) => {
    const g = gates[name]
    g.arrivals++
    if (!g.held) {
      run()
      return
    }
    g.waiters.push(run)
  }
  const releaseGate = (name, keepHeld = false) => {
    const g = gates[name]
    g.held = keepHeld
    const list = g.waiters.splice(0, g.waiters.length)
    for (const fn of list) fn()
  }
  const resetAllGates = () => {
    for (const k of Object.keys(gates)) {
      releaseGate(k, false)
      gates[k].arrivals = 0
    }
  }

  const agentsMapForCount = (count) => {
    if (count === 3) {
      return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'missing', agy: 'missing', pi: 'missing' }
    }
    if (count === 4) {
      return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'missing', pi: 'missing' }
    }
    return { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'installed', pi: 'missing' }
  }

  const makeHosts = () => {
    const aMap = agentsMapForCount(agentCount)
    return [
      {
        id: 1,
        name: '101',
        address: '10.0.0.101',
        port: 22,
        username: 'ihainan',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 30,
        capabilities: {
          herdr: preflightMode === 'no_mux' ? 'missing' : 'installed',
          tmux: preflightMode === 'no_mux' ? 'missing' : 'installed',
          agents: aMap,
          checked_at: nowSec - 10,
        },
      },
      {
        id: 2,
        name: 'beta-host',
        address: '10.0.0.102',
        port: 22,
        username: 'deploy',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 120,
        capabilities: {
          herdr: 'installed',
          tmux: 'installed',
          agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
          checked_at: nowSec - 10,
        },
      },
    ]
  }

  const makeSessions = () => {
    const list = [
      {
        id: 'sess-a1',
        host_id: 1,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'main',
        display_name: 'Main',
        created_at: nowSec - 1800,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '101',
        meta: {
          t: 'herdr',
          session: 'main',
          version: '0.9.5',
          waiting: 0,
          workspaces: [
            {
              id: 'ws-a1',
              label: 'corral-api',
              number: 1,
              status: 'active',
              focused: true,
              agents: [
                {
                  pane_id: 'w1:p1',
                  agent: 'claude',
                  status: 'idle',
                  title: 'API Cleanup',
                  since: nowMs - 60_000,
                  cwd: host1RecentDirs[1] ?? '/home/ihainan/shared/projects/corral-api',
                  session: 'c-a1',
                },
              ],
            },
          ],
        },
      },
      {
        id: 'sess-a2',
        host_id: 1,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'work',
        display_name: 'Work',
        created_at: nowSec - 900,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '101',
        meta: {
          t: 'herdr',
          session: 'work',
          version: '0.9.5',
          waiting: 0,
          workspaces: [
            {
              id: 'ws-a2',
              label: 'corral-work',
              number: 1,
              status: 'active',
              focused: true,
              agents: [
                {
                  pane_id: 'w2:p1',
                  agent: 'claude',
                  status: 'idle',
                  title: 'Dialog Redesign',
                  since: nowMs - 20_000,
                  cwd: host1RecentDirs[0] ?? CUR_CONVO_DIR,
                  session: 'c-a2',
                },
              ],
            },
          ],
        },
      },
      {
        id: 'sess-b',
        host_id: 2,
        host_name: 'beta-host',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'beta',
        display_name: 'Beta',
        created_at: nowSec - 600,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'beta-host',
        meta: {
          t: 'herdr',
          session: 'beta',
          version: '0.9.5',
          waiting: 0,
          workspaces: [
            {
              id: 'ws-b1',
              label: 'beta-service',
              number: 1,
              status: 'active',
              focused: true,
              agents: [
                {
                  pane_id: 'w3:p1',
                  agent: 'codex',
                  status: 'idle',
                  title: 'Beta Worker',
                  since: nowMs - 40_000,
                  cwd: BETA_DIR,
                  session: 'c-b1',
                },
              ],
            },
          ],
        },
      },
    ]
    if (lostSessMode === 'active' || lostSessMode === 'lost') {
      list.push({
        id: 'sess-lost',
        host_id: 1,
        host_name: '101',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'lost-mux',
        display_name: 'Lost',
        created_at: nowSec - 300,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: '101',
        meta: {
          t: 'herdr',
          session: 'lost-mux',
          version: '0.9.5',
          lost: lostSessMode === 'lost',
          waiting: 0,
          workspaces: [
            {
              id: 'ws-lost',
              label: 'lost-proj',
              number: 1,
              status: 'active',
              focused: true,
              agents: [
                {
                  pane_id: 'w9:p1',
                  agent: 'claude',
                  status: 'idle',
                  title: 'Lost Session Convo',
                  since: nowMs - 10_000,
                  cwd: LOST_SESS_DIR,
                  session: 'c-lost',
                },
              ],
            },
          ],
        },
      })
    }
    return list
  }

  const makeConversation = (sid, pane) => {
    const isB = sid === 'sess-b'
    const isLost = sid === 'sess-lost'
    const cwd = isLost ? LOST_SESS_DIR : isB ? BETA_DIR : sid === 'sess-a1' ? '/home/ihainan/shared/projects/corral-api' : CUR_CONVO_DIR
    return {
      available: true,
      bind: { pane: pane || 'w2:p1', pid: 4100, start: 100, session: `c-${sid}`, agent: isB ? 'codex' : 'claude' },
      agent_status: 'idle',
      title: isLost ? 'Lost Session Convo' : isB ? 'Beta Worker' : 'Dialog Redesign',
      gen: seq,
      rev: seq,
      older: false,
      running: [],
      entries: [
        {
          seq: 1,
          rev: 1,
          id: 'u-1',
          role: 'user',
          ts: new Date(nowMs - 60_000).toISOString(),
          parts: [{ kind: 'text', text: `Working in ${cwd}` }],
        },
        {
          seq: 2,
          rev: 1,
          id: 'a-1',
          role: 'assistant',
          ts: new Date(nowMs - 30_000).toISOString(),
          parts: [{ kind: 'text', text: 'Ready for the next task.' }],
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
        if (body.agentCount !== undefined) agentCount = body.agentCount
        if (body.preflightMode !== undefined) preflightMode = body.preflightMode
        if (body.lostSessMode !== undefined) lostSessMode = body.lostSessMode
        if (body.host1RecentDirs !== undefined) host1RecentDirs = body.host1RecentDirs
        if (body.resetGates) resetAllGates()
        if (body.clearRequests) requests.length = 0
        seq++
        sendJson(res, { ok: true, seq })
      })
      return
    }
    if (p === '/api/_test/gate' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        const g = gates[body.name]
        if (!g) return sendJson(res, { error: 'unknown gate' }, 400)
        if (body.resetArrivals) g.arrivals = 0
        if (body.hold === true) g.held = true
        else if (body.hold === false) releaseGate(body.name, false)
        else if (body.release) releaseGate(body.name, g.held)
        sendJson(res, { ok: true, held: g.held, arrivals: g.arrivals, pending: g.waiters.length })
      })
      return
    }
    if (p === '/api/_test/gate' && req.method === 'GET') {
      const out = {}
      for (const [k, g] of Object.entries(gates)) {
        out[k] = { held: g.held, arrivals: g.arrivals, pending: g.waiters.length }
      }
      return sendJson(res, out)
    }
    if (p === '/api/_test/requests' && req.method === 'GET') {
      return sendJson(res, requests)
    }

    const me = { id: 1, username: 'tester', display_name: 'Tester', role: 'admin', must_change_password: false }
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
      return sendJson(res, { seq, prefs: { lang, theme, onboardingDismissed: true } })
    }
    if (p === '/api/me/webhooks' || p === '/api/me/tokens' || p === '/api/credentials' || p === '/api/shared') {
      return sendJson(res, [])
    }
    if (p === '/api/hosts') return sendJson(res, makeHosts())
    if (p === '/api/sessions' && req.method === 'GET') return sendJson(res, makeSessions())

    const sessMatch = /^\/api\/sessions\/([^/]+)(?:\/(.*))?$/.exec(p)
    if (sessMatch) {
      const sid = sessMatch[1]
      const rest = sessMatch[2] || ''
      const s = makeSessions().find((x) => x.id === sid)
      if (!rest) return sendJson(res, s || makeSessions()[0])
      if (rest === 'conversation') return sendJson(res, makeConversation(sid, url.searchParams.get('pane') || 'w2:p1'))
      if (rest === 'conversation/turns') {
        return sendJson(res, { gen: seq, turns: [], more: false, scanned: 0, size: 0, cut: false, from: 0 })
      }
      if (rest === 'screen') return sendJson(res, { text: '', digest: 'd0', cols: 120, rows: 40 })

      if (rest === 'agent-launch-info') {
        const dirParam = url.searchParams.get('dir') || ''
        requests.push({ kind: 'launch-info', sid, dir: dirParam })
        passGate('launchInfo', () => {
          const aMap = agentsMapForCount(agentCount)
          const preflight = {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            agents: { ...aMap },
            checked_at: Math.floor(Date.now() / 1000),
          }
          if (preflightMode === 'missing_dir') {
            preflight.dir_ok = false
            preflight.dir_error = 'not_found'
          } else if (preflightMode === 'missing_agent') {
            preflight.agents = { ...aMap, claude: 'missing' }
          } else if (preflightMode === 'all_missing') {
            preflight.agents = { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' }
          } else if (preflightMode === 'no_mux') {
            preflight.backend_ok = false
            preflight.backend_error = 'no_mux'
          }
          sendJson(res, {
            models: {
              claude: { model: 'sonnet', effort: 'high', source: 'settings' },
              codex: { model: 'gpt-5.3-codex', effort: 'high', source: 'config' },
              devin: { model: 'swe-2', source: 'config' },
              opencode: { model: 'deepseek-v4-pro', source: 'config' },
              agy: { model: 'gemini-4-neon', effort: 'high', source: 'config' },
            },
            preflight,
          })
        })
        return
      }

      if (rest === 'agent-models') {
        const kind = url.searchParams.get('kind') || 'claude'
        passGate('models', () => {
          const catalog = {
            claude: [
              { value: 'sonnet', label: 'Sonnet 4.6', desc: 'Balanced' },
              { value: 'opus', label: 'Opus 4.6', desc: 'Deep reasoning' },
              { value: 'haiku', label: 'Haiku 4.5', desc: 'Fast' },
            ],
            codex: [
              { value: 'gpt-5.3-codex', label: 'gpt-5.3-codex', desc: 'Default coding' },
              { value: 'o4-mini', label: 'o4-mini', desc: 'Fast reasoning' },
            ],
            devin: [{ value: 'swe-2', label: 'swe-2' }],
            opencode: [{ value: 'deepseek-v4-pro', label: 'deepseek-v4-pro' }],
            agy: [{ value: 'gemini-4-neon', label: 'gemini-4-neon' }],
          }
          sendJson(res, {
            models: catalog[kind] || [],
            source: 'detected',
            can_refresh: true,
          })
        })
        return
      }

      if (rest === 'agent-sessions') {
        return sendJson(res, {
          sessions: [
            {
              id: 'claude-sess-001',
              kind: 'claude',
              dir: CUR_CONVO_DIR,
              modified: nowMs - 15 * 60_000,
              title: 'Merge Quick-New overlay into NewAgentDialog',
              first: 'Merge the Quick-New overlay into a single NewAgentDialog with clean layout',
            },
            {
              id: 'codex-sess-002',
              kind: 'codex',
              dir: '/home/ihainan/shared/projects/corral-api',
              modified: nowMs - 2 * 3600_000,
              title: 'Verify preflight agent-launch-info contract',
              first: 'Check preflight directory and agent checks on remote host',
            },
            {
              id: 'devin-sess-003',
              kind: 'devin',
              dir: LONG_DIR_PATH,
              modified: nowMs - 26 * 3600_000,
              title: 'Audit mobile touch target dimensions',
              first: 'Check all interactive controls are at least 44px on mobile',
            },
          ],
          warnings: [],
        })
      }

      if (rest === 'files') {
        const reqPath = url.searchParams.get('path') || '/home/ihainan'
        return sendJson(res, {
          path: reqPath,
          entries: [
            { name: 'projects', dir: true, size: 0, mtime: nowSec - 300 },
            { name: 'corral-work', dir: true, size: 0, mtime: nowSec - 100 },
            { name: 'README.md', dir: false, size: 1200, mtime: nowSec - 500 },
          ],
          truncated: false,
        })
      }

      if (rest === 'git/worktrees') {
        return sendJson(res, {
          repo: true,
          dir: CUR_CONVO_DIR,
          main_path: CUR_CONVO_DIR,
          current_path: CUR_CONVO_DIR,
          worktrees: [
            { path: CUR_CONVO_DIR, branch: 'main', main: true },
            { path: '/home/ihainan/shared/projects/corral-wt-dialog', branch: 'feat/new-agent-dialog' },
          ],
        })
      }

      if (rest === 'agents' && req.method === 'POST') {
        void readBody(req).then((raw) => {
          const body = JSON.parse(raw || '{}')
          requests.push({ kind: 'start-agent', sid, body })
          const idx = requests.length
          passGate('startAgent', () => {
            sendJson(res, { pane: `w9:p${idx}`, prompt_sent: false })
          })
        })
        return
      }
    }

    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
    return sendJson(res, {})
  }

  return { handler, requests }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-new-agent-dialog-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'new-agent-dialog-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

// Cache static bundle files in memory and raise Node's default 5s keepAliveTimeout
// so Chrome's pooled HTTP/1.1 sockets never race a keep-alive FIN mid-navigation
// (which previously caused occasional blank-body module load timeouts).
const staticCache = new Map()
const readStaticCached = (filePath) => {
  let buf = staticCache.get(filePath)
  if (!buf) {
    buf = readFileSync(filePath)
    staticCache.set(filePath, buf)
  }
  return buf
}

const { handler: apiHandler } = createMockServerState()
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/')) return apiHandler(req, res)
  let filePath = join(serveDir, url.pathname === '/' ? 'index.html' : url.pathname)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(serveDir, 'index.html')
  const ext = extname(filePath)
  const isHashedAsset = url.pathname.startsWith('/assets/')
  res.writeHead(200, {
    'Content-Type': MIME[ext] || 'application/octet-stream',
    'Cache-Control': isHashedAsset ? 'public, max-age=31536000, immutable' : 'no-store',
  })
  res.end(readStaticCached(filePath))
})
server.keepAliveTimeout = 120_000
server.headersTimeout = 125_000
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

// A test stopped from outside (a time limit, Ctrl+C) never reaches its finally: the browser goes with it.
const endBrowser = () => {
  try {
    proc.kill('SIGKILL')
  } catch {}
}
process.once('exit', endBrowser)
for (const [sig, code] of [['SIGTERM', 143], ['SIGINT', 130], ['SIGHUP', 129]]) process.once(sig, () => process.exit(code))

const pollDelay = (ms) => new Promise((r) => setTimeout(r, ms))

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
  await new Promise((resolveOpen, rejectOpen) => {
    ws.addEventListener('open', resolveOpen, { once: true })
    ws.addEventListener('error', rejectOpen, { once: true })
  })

  // What the page said and what it is still waiting for, told when a wait runs out.
  const pageTrouble = []
  const openRequests = new Map()
  const notePageEvent = ({ method, params }) => {
    if (method === 'Runtime.exceptionThrown') pageTrouble.push(params.exceptionDetails?.exception?.description || params.exceptionDetails?.text)
    else if (method === 'Runtime.consoleAPICalled' && params.type === 'error') pageTrouble.push(params.args?.map((a) => a.value ?? a.description).join(' '))
    else if (method === 'Network.requestWillBeSent') openRequests.set(params.requestId, params.request.url)
    else if (method === 'Network.loadingFinished') openRequests.delete(params.requestId)
    else if (method === 'Network.loadingFailed') {
      pageTrouble.push(`${params.errorText} ${openRequests.get(params.requestId) ?? ''}`)
      openRequests.delete(params.requestId)
    }
  }
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Page.javascriptDialogOpening') {
      ws.send(JSON.stringify({ id: nextId++, method: 'Page.handleJavaScriptDialog', params: { accept: true } }))
      return
    }
    notePageEvent(msg)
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
      const timer = setTimeout(() => {
        if (pending.delete(id)) rejP(new Error(`CDP timeout: ${method} ${JSON.stringify(params)}`))
      }, 15_000)
      pending.set(id, {
        resolve: (v) => {
          clearTimeout(timer)
          resP(v)
        },
        reject: (e) => {
          clearTimeout(timer)
          rejP(e)
        },
      })
      ws.send(JSON.stringify({ id, method, params }))
    })

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('DOM.enable')
  await cdp('Network.enable')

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
      await pollDelay(40)
    }
    const diag = await evalJson(`({
      path: location.pathname + location.search,
      ready: document.readyState,
      text: document.body?.innerText?.slice(0, 300),
      active: document.activeElement ? document.activeElement.tagName + '#' + document.activeElement.id + '.' + document.activeElement.className : null,
      submitDisabled: document.querySelector('.new-agent-dialog button[type="submit"]')?.disabled,
      err: document.querySelector('.new-agent-err')?.textContent,
      fieldErr: [...document.querySelectorAll('.new-agent-field-err')].map((e) => e.textContent),
      modelText: document.querySelector('.new-agent-model-trigger')?.textContent,
    })`).catch(() => null)
    const reqs = await getRequests().catch(() => null)
    throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)} reqs=${JSON.stringify(reqs)} trouble=${JSON.stringify(pageTrouble.slice(-8))} open=${JSON.stringify([...openRequests.values()].slice(-12))})`)
  }

  const waitForFn = async (fn, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await fn()) return
      await pollDelay(40)
    }
    throw new Error(`Timed out waiting for: ${label}`)
  }

  const setState = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true)
  }

  const setGate = async (payload) => {
    const res = await fetch(`${baseUrl}/api/_test/gate`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
    assert.equal(res.ok, true)
    return res.json()
  }

  const getGates = async () => {
    const res = await fetch(`${baseUrl}/api/_test/gate`)
    return res.json()
  }

  const getRequests = async () => {
    const res = await fetch(`${baseUrl}/api/_test/requests`)
    return res.json()
  }

  const dispatchKey = async ({ key, code, keyCode, modifiers = 0, text }) => {
    const enterText = key === 'Enter' && !modifiers ? '\r' : text
    await cdp('Input.dispatchKeyEvent', {
      type: enterText ? 'keyDown' : 'rawKeyDown',
      key,
      code,
      windowsVirtualKeyCode: keyCode,
      nativeVirtualKeyCode: keyCode,
      modifiers,
      ...(enterText ? { text: enterText, unmodifiedText: enterText } : {}),
    })
    await cdp('Input.dispatchKeyEvent', {
      type: 'keyUp',
      key,
      code,
      windowsVirtualKeyCode: keyCode,
      nativeVirtualKeyCode: keyCode,
      modifiers,
    })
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

  let navSeq = 0
  const openAgentsPage = async ({
    lang = 'zh-CN',
    theme = 'light',
    width = 1440,
    height = 900,
    mobile = false,
    agentCount = 5,
    preflightMode = 'ok',
    lostSessMode = 'none',
    host1RecentDirs = [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH],
    route = '/agents?s=sess-a2&pane=w2%3Ap1',
    seedStorage = null,
    resetGates = true,
  } = {}) => {
    pageTrouble.length = 0
    openRequests.clear()
    await setState({
      lang,
      theme,
      agentCount,
      preflightMode,
      lostSessMode,
      host1RecentDirs,
      resetGates,
      clearRequests: true,
    })
    await setViewport(width, height, mobile, theme)
    await evalJson(`(() => {
      window.__outgoing = true;
      try {
        localStorage.clear();
        const seed = ${JSON.stringify(seedStorage)};
        if (seed) for (const [k, v] of Object.entries(seed)) localStorage.setItem(k, v);
      } catch {}
    })()`)
    const sep = route.includes('?') ? '&' : '?'
    const nav = await cdp('Page.navigate', { url: `${baseUrl}${route}${sep}_r=${++navSeq}` })
    if (nav?.errorText) throw new Error(`Page.navigate failed for ${route}: ${nav.errorText}`)
    await waitFor(
      `!window.__outgoing && Boolean(document.querySelector('.convo-side, .agents-list, .composer, .term-bar, .hosts-page, main, .term-root'))`,
      `route ${route} loaded (${width}x${height} ${lang} ${theme})`,
    )
    if (route.startsWith('/agents')) {
      if (!mobile) {
        await waitFor(
          `Boolean(document.querySelector('.list-new-btn'))`,
          `agents list + button ready (${width}x${height})`,
        )
      }
      if (route.includes('s=sess-a2') || route.includes('s=sess-lost')) {
        await waitFor(
          `Boolean(document.querySelector('.composer') || document.querySelector('.term-bar'))`,
          `active conversation loaded`,
        )
      }
    }
    await waitViewportReady(evalJson, width, height, { mobile })
  }

  const assertNoQuickNew = async (ctx) => {
    const hasQuick = await evalJson(`Boolean(document.querySelector('.quick-new, .dialog.quick-new'))`)
    assert.equal(hasQuick, false, `${ctx}: .quick-new must never exist`)
  }

  const waitForDialogOpen = async (ctx) => {
    await waitFor(
      `(() => { const d = document.querySelector('.new-agent-dialog'); return Boolean(d && d.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') && d.contains(document.activeElement)); })()`,
      `${ctx}: NewAgentDialog open with checked radio focused`,
    )
    await assertNoQuickNew(ctx)
  }

  const closeDialogViaEsc = async (ctx) => {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-dialog')`, `${ctx}: dialog closed`)
  }

  const shot = async (name) => {
    if (!shotsDirArg) return
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  // =========================================================================
  // 1. Entry points: +, command palette, Alt+N, cross-page Alt+N, host-target
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false })
  await cdp('Page.bringToFront')

  // 1a. Click '+' button in sidebar
  await evalJson(`document.querySelector('.list-new-btn').click()`)
  await waitForDialogOpen('sidebar + button')
  await closeDialogViaEsc('sidebar + button')

  // 1b. Command palette (Ctrl+Shift+K on Linux) -> "New agent"
  await dispatchKey({ key: 'K', code: 'KeyK', keyCode: 75, modifiers: 2 | 8 })
  await waitFor(`Boolean(document.querySelector('.palette [role="combobox"]'))`, 'command palette opened')
  await evalJson(`(() => {
    const inp = document.querySelector('.palette [role="combobox"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'New agent');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.palette [role="option"]')].some((el) => el.textContent.includes('New agent'))`,
    'palette shows New agent option',
  )
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.palette [role="option"]')].find((el) => el.textContent.trim().startsWith('New agent') && !el.textContent.includes(' on '));
    if (!opt) throw new Error('New agent palette option not found');
    opt.click();
  })()`)
  await waitForDialogOpen('command palette New agent')
  await closeDialogViaEsc('command palette New agent')

  // 1c. Command palette -> host-targeted ("New agent on beta-host") must NOT leak host 1's dir
  await dispatchKey({ key: 'K', code: 'KeyK', keyCode: 75, modifiers: 2 | 8 })
  await waitFor(`Boolean(document.querySelector('.palette [role="combobox"]'))`, 'command palette opened for host target')
  await evalJson(`(() => {
    const inp = document.querySelector('.palette [role="combobox"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'beta-host');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.palette [role="option"]')].some((el) => el.textContent.includes('beta-host') && el.textContent.toLowerCase().includes('new agent'))`,
    'palette shows New agent on beta-host option',
  )
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.palette [role="option"]')].find((el) => el.textContent.includes('beta-host') && el.textContent.toLowerCase().includes('new agent'));
    opt.click();
  })()`)
  await waitForDialogOpen('command palette host-targeted')
  const betaState = await evalJson(`({
    sessionText: document.getElementById('new-agent-session-select')?.textContent || document.querySelector('.new-agent-session-static')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
    dirTitle: document.getElementById('new-agent-dir-input')?.title || '',
  })`)
  assert.ok(betaState.sessionText.includes('beta-host'), `host-targeted open must select beta-host (${JSON.stringify(betaState)})`)
  assert.ok(!betaState.dirTitle.includes('corral-work'), `host-targeted open must not leak host 1 dir (${JSON.stringify(betaState)})`)
  assert.equal(betaState.dirTitle, BETA_DIR, `host-targeted open should pick host 2 dir (${JSON.stringify(betaState)})`)
  await closeDialogViaEsc('command palette host-targeted')

  // 1d. Global Alt+N on /agents
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Alt+N on /agents')
  // Alt+N while dialog already open must be ignored (still exactly 1 dialog)
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  const dialogCount = await evalJson(`document.querySelectorAll('.new-agent-dialog').length`)
  assert.equal(dialogCount, 1, 'Alt+N while dialog is open must not open a second dialog')
  await closeDialogViaEsc('Alt+N on /agents')

  // 1e. Global Alt+N from another route (/hosts) navigates to /agents and opens NewAgentDialog
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/hosts' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Alt+N from /hosts')
  const pathAfterAltN = await evalJson(`location.pathname`)
  assert.equal(pathAfterAltN, '/agents', 'Alt+N outside /agents must navigate to /agents')

  // =========================================================================
  // 2. Smart defaults + Gated Open -> double-Enter dedup (no timing races!)
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    seedStorage: {
      'corral.u.1.newAgentKindByHost': JSON.stringify({ '1': 'codex' }),
    },
  })
  await setGate({ name: 'startAgent', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('open -> Enter launch')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('gpt-5.3-codex')`,
    'launch-info loaded for default agent codex',
  )
  const preLaunch = await evalJson(`({
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirInputVal: document.getElementById('new-agent-dir-input')?.value || '',
    dirDisplayText: document.querySelector('.new-agent-dir-display-text')?.textContent || '',
    dirTitle: document.getElementById('new-agent-dir-input')?.title || '',
    activeRole: document.activeElement?.getAttribute('role'),
    activeLabel: document.activeElement?.textContent?.trim(),
    checkedLabel: document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim(),
    cardOrder: [...document.querySelectorAll('.new-agent-kinds [role="radio"] .new-agent-kind-name')].map((el) => el.textContent.trim()),
    startKbdVisible: (() => {
      const k = document.querySelector('.new-agent-start-kbd');
      return Boolean(k && getComputedStyle(k).display !== 'none');
    })(),
  })`)
  assert.ok(preLaunch.sessionText.includes('Work'), `default session must match current conversation sess-a2 (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirInputVal, CUR_CONVO_DIR, `real input must keep full absolute path (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirDisplayText, '~/shared/projects/corral-work', `unfocused overlay displays ~/... (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirTitle, CUR_CONVO_DIR, 'dir title must contain full path')
  assert.equal(preLaunch.activeRole, 'radio', `initial focus must be on selected agent radio card (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.activeLabel, 'Codex', `last-used agent on host 1 (Codex) must be focused (${JSON.stringify(preLaunch)})`)
  assert.deepEqual(preLaunch.cardOrder, ['Claude Code', 'Codex', 'Devin', 'OpenCode', 'Antigravity'], 'canonical agent order must match spec')
  assert.equal(preLaunch.startKbdVisible, true, 'desktop fine pointer Start button must show ↵ indicator')

  // Press Enter while startAgent gate is HELD, wait until request reaches server, then press Enter again!
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitForFn(async () => (await getGates()).startAgent.arrivals === 1, 'first Enter reached gated start-agent endpoint')
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Start button shows busy while start-agent is in flight',
  )
  // Second Enter while in flight MUST NOT send a second request
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await setGate({ name: 'startAgent', hold: false })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'dialog closed after gated Enter launch')
  const startReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(startReqs.length, 1, `rapid double-Enter must send strictly 1 launch request, got ${startReqs.length}`)
  assert.equal(startReqs[0].sid, 'sess-a2')
  assert.equal(startReqs[0].body.dir, CUR_CONVO_DIR)
  assert.equal(startReqs[0].body.kind, 'codex')

  // =========================================================================
  // 3. Round 2 Item 1: lost/closed session in view must NOT leak its folder
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    lostSessMode: 'active',
    route: '/agents?s=sess-lost&pane=w9%3Ap1',
  })
  // Now mark sess-lost as lost on the server and wait for the app's session poll to see it
  await setState({ lostSessMode: 'lost', clearRequests: true })
  await waitForFn(async () => {
    await evalJson(`window.dispatchEvent(new Event('focus'))`)
    const opened = await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`)
    if (!opened) {
      await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
      await waitForDialogOpen('Item 1 poll')
    }
    const sessTxt = await evalJson(`document.getElementById('new-agent-session-select')?.textContent || ''`)
    if (sessTxt.includes('Main') || sessTxt.includes('Work')) {
      return true
    }
    await closeDialogViaEsc('Item 1 retry before lost poll landed')
    return false
  }, 'sess-lost marked lost and NewAgentDialog chose another ready session (Main/Work)')
  const lostDirVal = await evalJson(`document.getElementById('new-agent-dir-input')?.value || ''`)
  assert.notEqual(lostDirVal, LOST_SESS_DIR, `closed/lost session dir (${LOST_SESS_DIR}) must NOT be prefilled into another session`)
  await closeDialogViaEsc('Item 1 lost session')

  // =========================================================================
  // 4. Round 2 Item 9: With no conversation in view, last-used folder on host
  //    goes before the first running agent's folder
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    route: '/agents',
    seedStorage: {
      'corral.u.1.newAgentDirsByHost': JSON.stringify({ '1': ['/srv/host1-last-used'] }),
      'corral.u.1.newAgentLastSession': 'sess-a2',
    },
  })
  // Close any auto-opened conversation tab so genuinely NO conversation is in view
  await waitFor(`Boolean(document.querySelector('.term-tab-x') || !document.querySelector('.composer'))`, 'agents tabs ready')
  await evalJson(`(() => {
    for (const btn of [...document.querySelectorAll('.term-tab-x')]) btn.click();
  })()`)
  await waitFor(`!document.querySelector('.composer')`, 'no conversation in view')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 9 no convo default dir')
  const noConvoDir = await evalJson(`document.getElementById('new-agent-dir-input')?.value || ''`)
  assert.equal(noConvoDir, '/srv/host1-last-used', `with no convo in view, host last-used dir must beat running agent dir (${noConvoDir})`)
  await closeDialogViaEsc('Item 9 no convo default dir')

  // =========================================================================
  // 5. Keyboard rules + Round 2 Items 2 & 3 (Ctrl+Enter inside popups & Resume tab)
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    seedStorage: {
      'corral.u.1.newAgentDirsByHost': JSON.stringify({
        '1': [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', '~/shared/projects/corral-api'],
      }),
    },
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('keyboard rules')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet') && !document.querySelector('button[type="submit"]').disabled`,
    'preflight & models settled for keyboard rules',
  )

  // 5a. Digits 1-5 in card group select corresponding card only (no launch!)
  for (const [d, name] of [
    ['2', 'Codex'],
    ['3', 'Devin'],
    ['4', 'OpenCode'],
    ['5', 'Antigravity'],
    ['1', 'Claude Code'],
  ]) {
    await dispatchKey({ key: d, code: `Digit${d}`, keyCode: 48 + Number(d), text: d })
    await waitFor(
      `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim() === ${JSON.stringify(name)}`,
      `digit ${d} selects ${name}`,
    )
  }
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'digit keys 1-5 must never launch')

  // 5b. Item 2: Session ListboxSelect open -> Enter & Ctrl+Enter act in listbox only, NEVER submit!
  await evalJson(`document.getElementById('new-agent-session-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-session-select'`, 'session select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.listbox-select-pop'))`, 'Enter on Session opens listbox')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter inside open listbox!
  await waitFor(`!document.querySelector('.listbox-select-pop')`, 'Ctrl+Enter closed/committed listbox')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), true, 'Ctrl+Enter in open Session listbox must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in open Session listbox must NEVER submit')

  // 5c. Item 2: Model <Menu> open -> Ctrl+Enter inside portaled menu NEVER submits!
  await evalJson(`document.getElementById('new-agent-model-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-model-select'`, 'model select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('[role="menu"] [role="menuitem"]'))`, 'Enter on Model opens menu')
  await evalJson(`document.querySelector('[role="menu"] [role="menuitem"]').focus()`)
  await waitFor(`document.activeElement?.getAttribute('role') === 'menuitem'`, 'model menuitem focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter in portaled Model menu!
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), true, 'Ctrl+Enter in Model menu must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in Model menu must NEVER submit')
  if (await evalJson(`Boolean(document.querySelector('[role="menu"]'))`)) {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('[role="menu"]')`, 'Model menu closed')
  }

  // 5d. Item 2: Recent folders <Menu> open -> Ctrl+Enter inside portaled menu NEVER submits!
  //     AND Item 7: ~/shared/projects/corral-api and /home/ihainan/shared/projects/corral-api stay separate!
  await evalJson(`document.querySelector('.new-agent-dir-recent').click()`)
  await waitFor(`Boolean(document.querySelector('[role="menu"] [role="menuitem"]'))`, 'recent dirs menu opened')
  const recentLabels = await evalJson(
    `[...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((el) => el.textContent.trim())`,
  )
  assert.ok(
    recentLabels.includes('/home/ihainan/shared/projects/corral-api') && recentLabels.includes('~/shared/projects/corral-api'),
    `Item 7: ~/x and /home/<user>/x must NOT be merged in recent menu (${JSON.stringify(recentLabels)})`,
  )
  await evalJson(`document.querySelector('[role="menu"] [role="menuitem"]').focus()`)
  await waitFor(`document.activeElement?.getAttribute('role') === 'menuitem'`, 'recent dir menuitem focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter in portaled Recent menu!
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), true, 'Ctrl+Enter in Recent folders menu must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in Recent folders menu must NEVER submit')
  if (await evalJson(`Boolean(document.querySelector('[role="menu"]'))`)) {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('[role="menu"]')`, 'Recent dirs menu closed')
  }

  // 5e. Item 3: On Resume tab, Ctrl+Enter on filter buttons / Cancel / rows must NOT submit!
  await evalJson(`document.querySelectorAll('.new-agent .seg [role="tab"]')[1].click()`)
  await waitFor(`document.querySelectorAll('.new-agent-olds [role="option"]').length >= 1`, 'Resume tab loaded')
  await evalJson(`document.querySelector('.new-agent-olds [role="option"]').click()`)
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"]').disabled`, 'Resume option selected')
  await evalJson(`document.querySelector('.new-agent-chip').focus()`)
  await waitFor(`document.activeElement?.classList?.contains('new-agent-chip')`, 'Resume filter chip focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter on Resume filter chip!
  await evalJson(`document.querySelector('.dialog-actions > button[type="button"]').focus()`)
  await waitFor(`document.activeElement?.type === 'button'`, 'Resume Cancel focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter on Resume Cancel!
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), true, 'Item 3: Ctrl+Enter on Resume tab must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 3: Ctrl+Enter on Resume tab must NEVER submit')
  // Switch back to New tab
  await evalJson(`document.querySelectorAll('.new-agent .seg [role="tab"]')[0].click()`)
  await waitFor(`Boolean(document.getElementById('new-agent-dir-input'))`, 'back on New tab')
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"]').disabled`, 'preflight ready back on New tab')

  // 5f. Item 7 & Item 10: Focusing folder shows REAL absolute path, appending '/sub' sends full absolute path
  //     (never rewritten to ~/), and unfocused display keeps runs of spaces (white-space: pre).
  await evalJson(`document.getElementById('new-agent-dir-input').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-dir-input'`, 'dir input focused')
  const focusedVal = await evalJson(`document.getElementById('new-agent-dir-input').value`)
  assert.equal(focusedVal, CUR_CONVO_DIR, `Item 7: focused folder input must hold real absolute path, got ${focusedVal}`)
  // Item 10: verify space runs preserved while unfocused
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-dir-input');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, '/home/ihainan/my   spaced   dir');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.blur();
  })()`)
  await waitFor(`document.querySelector('.new-agent-dir-display-text')?.textContent === '~/my   spaced   dir'`, 'unfocused dir shows spaced path')
  const dirWhiteSpace = await evalJson(`getComputedStyle(document.querySelector('.new-agent-dir-display-text')).whiteSpace`)
  assert.equal(dirWhiteSpace, 'pre', 'Item 10: unfocused dir display must use white-space: pre to preserve space runs')
  // Focus again, set CUR_CONVO_DIR, type '/sub' -> verify '/home/ihainan/shared/projects/corral-work/sub' is sent!
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-dir-input');
    inp.focus();
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, ${JSON.stringify(CUR_CONVO_DIR)});
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.setSelectionRange(inp.value.length, inp.value.length);
  })()`)
  for (const [ch, code, kc] of [['/', 'Slash', 191], ['s', 'KeyS', 83], ['u', 'KeyU', 85], ['b', 'KeyB', 66]]) {
    await dispatchKey({ key: ch, code, keyCode: kc, text: ch })
  }
  await waitFor(
    `document.getElementById('new-agent-dir-input').value === ${JSON.stringify(CUR_CONVO_DIR + '/sub')}`,
    'typing /sub appended to real absolute path',
  )
  const checkedAfterDirDigit = await evalJson(
    `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim()`,
  )
  assert.equal(checkedAfterDirDigit, 'Claude Code', 'typing inside dir input must not switch agent card')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet') && !document.querySelector('button[type="submit"]').disabled`,
    'preflight settled for /sub path',
  )

  // IME composing Enter (keyCode 229 / isComposing: true) on dir input & agent card -> must NOT submit
  const imePrevented = await evalJson(`(() => {
    const ev1 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    document.getElementById('new-agent-dir-input').dispatchEvent(ev1);
    const radio = document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]');
    radio.focus();
    const ev2 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    radio.dispatchEvent(ev2);
    return { dirDefaultPrevented: ev1.defaultPrevented, radioDefaultPrevented: ev2.defaultPrevented };
  })()`)
  assert.equal(imePrevented.dirDefaultPrevented, true, 'IME composing Enter in dir input must be prevented')
  assert.equal(imePrevented.radioDefaultPrevented, true, 'IME composing Enter on agent card must be prevented')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'IME composing Enter must never launch')

  // Folder input native Enter submits the form with exact absolute path (Item 7: never ~/...)
  await evalJson(`document.getElementById('new-agent-dir-input').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-dir-input'`, 'dir input focused for Enter')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Enter in dir input submits form')
  const subReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(subReqs.length, 1, 'Enter in dir input launches once')
  assert.equal(subReqs[0].body.dir, CUR_CONVO_DIR + '/sub', `Item 7: must send real absolute path ${CUR_CONVO_DIR}/sub, got ${subReqs[0].body.dir}`)

  // 5g. Textarea (More options -> Initial message): Enter inserts newline; Ctrl+Enter submits on New tab
  await setState({ clearRequests: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('More options textarea Ctrl+Enter')
  await evalJson(`document.querySelector('.new-agent-more-toggle').click()`)
  await waitFor(`Boolean(document.querySelector('.new-agent-dialog textarea.input'))`, 'More options expanded')
  await evalJson(`document.querySelector('.new-agent-dialog textarea.input').focus()`)
  await waitFor(`document.activeElement?.tagName === 'TEXTAREA'`, 'textarea focused')
  await dispatchKey({ key: 'a', code: 'KeyA', keyCode: 65, text: 'a' })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'b', code: 'KeyB', keyCode: 66, text: 'b' })
  await waitFor(`document.querySelector('.new-agent-dialog textarea.input').value.includes('\\n')`, 'Enter in textarea inserts newline')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'plain Enter in textarea must not launch')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Ctrl+Enter in textarea submits form')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Ctrl+Enter must submit once')

  // =========================================================================
  // 6. Round 2 Item 4: Starting while preflight is pending (deterministic gate!)
  // =========================================================================
  // 6a. Pending preflight fails (missing_dir) -> Start shows busy, waits, then stops with field error
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_dir' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4a pending preflight fails')
  // Press Enter immediately (even before 180ms debounce fires!)
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4a: Start button enters busy state while waiting for preflight',
  )
  await waitForFn(async () => (await getGates()).launchInfo.arrivals >= 1, 'Item 4a: preflight request sent immediately')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4a: must not start before preflight returns')
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('.new-agent-dialog button[type="submit"]').disabled`,
    'Item 4a: stopped with folder preflight error once gate released',
  )
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4a: confirmed preflight error must prevent launch')
  // Pressing Enter / Ctrl+Enter now stays blocked
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'preflight failure continues blocking Enter & Ctrl+Enter')

  // 6b. Pending preflight succeeds (ok) -> waits, double-Enter sends only 1 launch after release
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'ok' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4b pending preflight ok')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4b: Start button shows busy while waiting',
  )
  await waitForFn(async () => (await getGates()).launchInfo.arrivals >= 1, 'Item 4b: preflight reached server')
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Item 4b: dialog launched & closed once preflight returned ok')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Item 4b: strictly 1 start sent')

  // 6c. Escape during preflight wait closes dialog and sends NOTHING when gate releases
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4c Escape during preflight wait')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4c: busy during preflight wait',
  )
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Item 4c: Escape closed dialog during wait')
  await setGate({ name: 'launchInfo', hold: false })
  await waitForFn(async () => (await getGates()).launchInfo.pending === 0, 'Item 4c: gate drained')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4c: Escape during wait must send nothing')

  // 6d. Changing a field (switching agent card) during wait cancels pending start
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4d field edit cancels wait')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4d: busy during wait',
  )
  // Switch agent card -> cancels pending start!
  await evalJson(`document.querySelectorAll('.new-agent-kinds [role="radio"]')[1].click()`)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"]')?.getAttribute('aria-busy') !== 'true'`,
    'Item 4d: changing agent cleared waiting busy state',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('gpt-5.3-codex')`,
    'Item 4d: launchInfo landed after cancel',
  )
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4d: field edit during wait must cancel pending start')
  await closeDialogViaEsc('Item 4d')

  // 6e. Preflight hangs > 2.5s -> falls through and starts anyway
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4e preflight 2.5s timeout')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog')`, 'Item 4e: started after 2.5s preflight timeout', 8_000)
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Item 4e: 2.5s preflight timeout must start anyway')
  await setGate({ name: 'launchInfo', hold: false })

  // =========================================================================
  // 7. Preflight focus recovery: missing_agent -> Codex; all_missing -> Re-check (Item 8)
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_agent' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight missing_agent focus recovery')
  await waitFor(
    `document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]')?.textContent?.trim() === 'Codex'`,
    'preflight missing_agent auto-switches to installed Codex',
  )
  await waitFor(
    `document.activeElement?.getAttribute('role') === 'radio' && document.activeElement?.textContent?.trim() === 'Codex'`,
    'focus recovers to Codex radio card instead of dropping to body',
  )

  // Preflight failure (no_mux backend unavailable)
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'no_mux' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight no_mux')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
    'preflight no_mux error visible under Session and submit disabled',
  )
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'no_mux must block Enter')

  // Item 8: all_missing via gated preflight -> cards disappear, focus MUST land on Re-check button
  // inside .new-agent-none-box (NEVER BODY), and Ctrl+Enter pressed there sends 0 launch requests!
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'all_missing' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 8 all_missing before gate release')
  assert.equal(await evalJson(`document.activeElement?.getAttribute('role')`), 'radio', 'Claude card initially focused before preflight')
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-none-box')) && document.querySelector('button[type="submit"]').disabled`,
    'Item 8: all_missing renders none-installed box and disables submit',
  )
  await waitFor(
    `Boolean(document.querySelector('.new-agent-none-box')?.contains(document.activeElement)) && document.activeElement?.tagName === 'BUTTON'`,
    'Item 8: focus landed on a control inside .new-agent-none-box (never BODY)',
  )
  const focusedNoneBtn = await evalJson(`({
    tag: document.activeElement?.tagName,
    text: document.activeElement?.textContent?.trim(),
    inNoneBox: Boolean(document.querySelector('.new-agent-none-box')?.contains(document.activeElement)),
  })`)
  assert.equal(focusedNoneBtn.inNoneBox, true, `Item 8: focus must be inside .new-agent-none-box (${JSON.stringify(focusedNoneBtn)})`)
  assert.ok(/re-?check/i.test(focusedNoneBtn.text || ''), `Item 8: focus should land on Re-check button (${JSON.stringify(focusedNoneBtn)})`)
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter where focus actually is!
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'all_missing must block Ctrl+Enter')

  // =========================================================================
  // 8. Round 2 Item 5: Real /settings/account with unsaved edits -> Stay drops ask
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/settings/account' })
  await waitFor(`Boolean(document.getElementById('s-display'))`, 'Settings account form loaded')
  // Dirty the display name input on the real Settings page
  await evalJson(`(() => {
    const inp = document.getElementById('s-display');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'Tester Unsaved');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.blur();
  })()`)
  await waitFor(
    `Boolean(document.querySelector('[data-setting-item="displayName"] button'))`,
    'Settings Save button appeared (dirty state committed)',
  )
  // Press Alt+N -> Settings nav guard intercepts navigation and opens unsaved-changes Confirm dialog!
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitFor(`Boolean(document.querySelector('.dialog .dialog-actions')) && location.pathname.startsWith('/settings')`, 'Item 5: leave guard confirm appeared on Alt+N')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`), false, 'Item 5: NewAgentDialog must not open while leave guard is pending')
  // Click Cancel (Stay on Settings)
  await evalJson(`document.querySelector('.dialog .dialog-actions button:first-child').click()`)
  await waitFor(`!document.querySelector('.dialog')`, 'Item 5: leave guard dismissed (stayed)')
  // Revert display name, wait until dirty state clears, then navigate to /agents -> refused ask MUST have been dropped!
  await evalJson(`(() => {
    const inp = document.getElementById('s-display');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'Tester');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.blur();
  })()`)
  await waitFor(
    `!document.querySelector('[data-setting-item="displayName"] button')`,
    'Settings dirty state cleared after reverting display name',
  )
  await evalJson(`document.querySelector('a[href="/agents"], .wb-rail a[href="/agents"]').click()`)
  await waitFor(`location.pathname === '/agents' && Boolean(document.querySelector('.list-new-btn'))`, 'Item 5: navigated to /agents after staying')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.new-agent-dialog'))`),
    false,
    'Item 5: refused Alt+N ask from dirty Settings must be dropped and NOT open when later visiting /agents',
  )

  // =========================================================================
  // 9. Round 2 Item 6: Real terminal page /t/sess-b (Host B) -> Alt+N and
  //    palette plain "New agent" open Host B & sess-b (NOT Host A's last convo)
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/agents?s=sess-a2&pane=w2%3Ap1' })
  // Navigate in-app via rail/link to real terminal page /t/sess-b (beta-host)
  await evalJson(`(() => {
    window.history.pushState(null, '', '/t/sess-b');
    window.dispatchEvent(new PopStateEvent('popstate'));
  })()`)
  await waitFor(`location.pathname === '/t/sess-b' && Boolean(document.querySelector('.term-root'))`, 'Item 6: real terminal page /t/sess-b mounted')
  // Wait until terminal page has fetched /api/sessions (knownSession('sess-b') ready)
  await waitFor(`Boolean(document.querySelector('.term-bar button'))`, 'Item 6: terminal bar ready on /t/sess-b')
  // Move focus out of .xterm canvas onto the terminal bar (since default keysFirst is 'terminal')
  await evalJson(`document.querySelector('.term-bar button').focus()`)
  await waitFor(`!document.activeElement?.closest('.xterm')`, 'Item 6a: focus on terminal bar outside .xterm')
  // 9a. Alt+N from /t/sess-b
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 6a: Alt+N from /t/sess-b')
  const termAltNState = await evalJson(`({
    path: location.pathname,
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
  })`)
  assert.equal(termAltNState.path, '/agents', 'Item 6a: Alt+N from /t/sess-b navigates to /agents')
  assert.ok(termAltNState.sessionText.includes('beta-host') && termAltNState.sessionText.includes('Beta'), `Item 6a: must select beta-host Beta (${JSON.stringify(termAltNState)})`)
  assert.equal(termAltNState.dirVal, BETA_DIR, `Item 6a: must use beta-host dir, NOT Host 1 convo dir (${JSON.stringify(termAltNState)})`)
  await closeDialogViaEsc('Item 6a')

  // 9b. Palette plain "New agent" from /t/sess-b
  await evalJson(`(() => {
    window.history.pushState(null, '', '/t/sess-b');
    window.dispatchEvent(new PopStateEvent('popstate'));
  })()`)
  await waitFor(`location.pathname === '/t/sess-b'`, 'Item 6b: back on /t/sess-b')
  await dispatchKey({ key: 'K', code: 'KeyK', keyCode: 75, modifiers: 2 | 8 })
  await waitFor(`Boolean(document.querySelector('.palette [role="combobox"]'))`, 'Item 6b: palette opened on /t/sess-b')
  await evalJson(`(() => {
    const inp = document.querySelector('.palette [role="combobox"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'New agent');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `[...document.querySelectorAll('.palette [role="option"]')].some((el) => el.textContent.trim().startsWith('New agent') && !el.textContent.includes(' on '))`,
    'Item 6b: palette shows plain New agent option',
  )
  await evalJson(`(() => {
    const opt = [...document.querySelectorAll('.palette [role="option"]')].find((el) => el.textContent.trim().startsWith('New agent') && !el.textContent.includes(' on '));
    opt.click();
  })()`)
  await waitForDialogOpen('Item 6b: palette plain New agent from /t/sess-b')
  const termPaletteState = await evalJson(`({
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
  })`)
  assert.ok(termPaletteState.sessionText.includes('beta-host') && termPaletteState.sessionText.includes('Beta'), `Item 6b: palette plain New agent from /t/sess-b must select beta-host Beta (${JSON.stringify(termPaletteState)})`)
  assert.equal(termPaletteState.dirVal, BETA_DIR, `Item 6b: must use beta-host dir, NOT Host 1 convo dir (${JSON.stringify(termPaletteState)})`)
  await closeDialogViaEsc('Item 6b')

  // =========================================================================
  // 10. Gated model height stability (zero race!) + Recent dirs / Browse / Worktree pickers
  // =========================================================================
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    seedStorage: {
      'corral.u.1.newAgentDirsByHost': JSON.stringify({
        '1': [CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api', LONG_DIR_PATH],
      }),
    },
  })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await setGate({ name: 'models', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('gated loading height stability & pickers')
  // Wait deterministically until BOTH requests actually arrived at server while held!
  await waitForFn(
    async () => {
      const g = await getGates()
      return g.launchInfo.arrivals >= 1 && g.models.arrivals >= 1
    },
    'both launchInfo and models requests held at server gate',
  )
  const modelRectWhileLoading = await evalJson(`(() => {
    const m = document.querySelector('.new-agent-model');
    const t = document.getElementById('new-agent-model-select');
    return {
      fieldH: Math.round(m.getBoundingClientRect().height),
      triggerH: Math.round(t.getBoundingClientRect().height),
    };
  })()`)
  await setGate({ name: 'launchInfo', hold: false })
  await setGate({ name: 'models', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
    'model info finished loading after gate release',
  )
  const modelRectAfterLoading = await evalJson(`(() => {
    const m = document.querySelector('.new-agent-model');
    const t = document.getElementById('new-agent-model-select');
    return {
      fieldH: Math.round(m.getBoundingClientRect().height),
      triggerH: Math.round(t.getBoundingClientRect().height),
    };
  })()`)
  assert.equal(
    modelRectWhileLoading.fieldH,
    modelRectAfterLoading.fieldH,
    `model field height must not jump while loading (${JSON.stringify(modelRectWhileLoading)} vs ${JSON.stringify(modelRectAfterLoading)})`,
  )
  assert.equal(
    modelRectWhileLoading.triggerH,
    modelRectAfterLoading.triggerH,
    `model trigger height must not jump while loading (${JSON.stringify(modelRectWhileLoading)} vs ${JSON.stringify(modelRectAfterLoading)})`,
  )

  // 10a. Recent folders <Menu> dropdown selects a dir
  await evalJson(`document.querySelector('.new-agent-dir-recent').click()`)
  await waitFor(`Boolean(document.querySelector('[role="menu"] [role="menuitem"]'))`, 'recent dirs menu opened')
  await evalJson(`(() => {
    const items = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    const target = items.find((el) => el.textContent.includes('corral-api'));
    if (!target) throw new Error('corral-api recent dir item not found');
    target.click();
  })()`)
  await waitFor(
    `document.getElementById('new-agent-dir-input')?.value === '/home/ihainan/shared/projects/corral-api'`,
    'recent dir menu updated folder value',
  )

  // 10b. Folder browse button opens RemoteDirPickerDialog; closing returns focus to browse button
  await evalJson(`document.querySelector('.new-agent-dir-browse').click()`)
  await waitFor(`Boolean(document.querySelector('.dir-picker-dialog'))`, 'RemoteDirPickerDialog opened')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.dir-picker-dialog')`, 'RemoteDirPickerDialog closed')
  await waitFor(
    `document.activeElement?.classList?.contains('new-agent-dir-browse')`,
    'focus returned to folder browse button after closing dir picker',
  )

  // 10c. Worktree link button opens WorktreePickerDialog; closing returns focus to worktree button
  await evalJson(`document.querySelector('.new-agent-label-link').click()`)
  await waitFor(`Boolean(document.querySelector('.wt-picker-dialog'))`, 'WorktreePickerDialog opened')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.wt-picker-dialog')`, 'WorktreePickerDialog closed')
  await waitFor(
    `document.activeElement?.classList?.contains('new-agent-label-link')`,
    'focus returned to worktree button after closing worktree picker',
  )

  // 10d. When a host has NO recent dirs (sessions have no cwd and storage empty), chevron is hidden
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    host1RecentDirs: ['', ''],
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('no recent dirs hides chevron')
  const hasRecentChevron = await evalJson(`Boolean(document.querySelector('.new-agent-dir-recent'))`)
  assert.equal(hasRecentChevron, false, 'recent dirs chevron must be hidden when no recent dirs exist')

  // =========================================================================
  // 11. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3
  // =========================================================================
  const checkDialogGeometry = async ({ width, lang, theme, agentCount, mobile }) => {
    const tag = `${width} ${lang} ${theme} agents=${agentCount}`
    const m = await evalJson(`(() => {
      const dlg = document.querySelector('.new-agent-dialog');
      if (!dlg) throw new Error('dialog missing');
      const dlgRect = dlg.getBoundingClientRect();
      const cards = [...dlg.querySelectorAll('.new-agent-kinds [role="radio"]')];
      const cardRects = cards.map((c) => {
        const r = c.getBoundingClientRect();
        return {
          name: c.querySelector('.new-agent-kind-name')?.textContent?.trim() || '',
          top: Math.round(r.top),
          left: Math.round(r.left),
          width: Math.round(r.width),
          height: Math.round(r.height),
        };
      });
      const rowTops = [...new Set(cardRects.map((c) => c.top))].sort((a, b) => a - b);
      const rowCounts = rowTops.map((t) => cardRects.filter((c) => Math.abs(c.top - t) <= 2).length);

      // Check every visible text-bearing element inside the dialog for truncation (excluding dir box)
      const dirBox = dlg.querySelector('.new-agent-dir-box');
      if (!dirBox) throw new Error('missing .new-agent-dir-box');
      const textOverflows = [];
      for (const el of dlg.querySelectorAll('label, span, button, p, h1, h2, h3, strong, em')) {
        if (dirBox.contains(el)) continue;
        if (el.closest('.sr-only') || el.classList.contains('sr-only')) continue;
        const cs = getComputedStyle(el);
        if (cs.display === 'none' || cs.visibility === 'hidden' || cs.opacity === '0') continue;
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        const hasDirectText = [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim().length > 0);
        if (!hasDirectText) continue;
        if (el.scrollWidth > el.clientWidth + 1) {
          textOverflows.push({
            cls: el.className,
            text: el.textContent.trim().slice(0, 60),
            sw: el.scrollWidth,
            cw: el.clientWidth,
          });
        }
      }

      // Item 11: explicitly find BOTH .new-agent-dir-recent and .new-agent-dir-browse (empty selector must fail!)
      const dirField = dlg.querySelector('.new-agent-dir-field');
      const dirDisplayWrap = dlg.querySelector('.new-agent-dir-display');
      const dirDisplay = dlg.querySelector('.new-agent-dir-display-text');
      const dirRecentBtn = dlg.querySelector('.new-agent-dir-recent');
      const dirBrowseBtn = dlg.querySelector('.new-agent-dir-browse');
      if (!dirField || !dirDisplayWrap || !dirDisplay) throw new Error('missing dir display elements');
      if (!dirRecentBtn) throw new Error('missing .new-agent-dir-recent');
      if (!dirBrowseBtn) throw new Error('missing .new-agent-dir-browse');

      const dirFieldRect = dirField.getBoundingClientRect();
      const recentRect = dirRecentBtn.getBoundingClientRect();
      const browseRect = dirBrowseBtn.getBoundingClientRect();
      const firstBtnLeft = Math.min(recentRect.left, browseRect.left);
      const dirOverlap = dirFieldRect.right > firstBtnLeft + 1 || recentRect.right > browseRect.left + 1;

      // Verify via Range.getClientRects() that the trailing '/terminal' segment of the long path
      // is genuinely visible inside .new-agent-dir-display and strictly left of the inline buttons!
      const bdi = dirDisplay.querySelector('bdi') || dirDisplay;
      const textNode = bdi.firstChild;
      if (!textNode || textNode.nodeType !== 3) throw new Error('missing text node in dir display');
      const rawText = textNode.textContent || '';
      const tailStr = '/terminal';
      const tailIdx = rawText.lastIndexOf(tailStr);
      if (tailIdx < 0) throw new Error('tail /terminal missing from dir display: ' + rawText);
      const range = document.createRange();
      range.setStart(textNode, tailIdx);
      range.setEnd(textNode, tailIdx + tailStr.length);
      const tailRects = [...range.getClientRects()].filter((r) => r.width > 0 && r.height > 0);
      const dispRect = dirDisplayWrap.getBoundingClientRect();
      const tailVisibleInBox =
        tailRects.length > 0 &&
        tailRects.every(
          (r) =>
            r.left >= dispRect.left - 1 &&
            r.right <= Math.min(dispRect.right, firstBtnLeft) + 1 &&
            r.top >= dispRect.top - 1 &&
            r.bottom <= dispRect.bottom + 1,
        );

      // Check touch targets (>= 44px effective hit height including ::after expander)
      // Fail immediately if any expected selector finds nothing!
      const requiredSelectors = [
        '.seg [role="tab"]',
        '#new-agent-session-select',
        '.new-agent-dir-box',
        '.new-agent-label-link',
        '.new-agent-dir-recent',
        '.new-agent-dir-browse',
        '.new-agent-kinds [role="radio"]',
        '#new-agent-model-select',
        '.new-agent-model-refresh',
        '.new-agent-more-toggle',
        '.dialog-actions > button',
      ];
      const interactive = [];
      for (const sel of requiredSelectors) {
        const found = [...dlg.querySelectorAll(sel)];
        if (found.length === 0) throw new Error('expected selector matched nothing: ' + sel);
        interactive.push(...found);
      }
      const touchIssues = [];
      for (const el of interactive) {
        const r = el.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) {
          touchIssues.push({ cls: el.className, id: el.id, h: 0, effH: 0 });
          continue;
        }
        const afterCs = getComputedStyle(el, '::after');
        let effH = r.height;
        if (afterCs && afterCs.content && afterCs.content !== 'none') {
          const minH = parseFloat(afterCs.minHeight) || 0;
          const topPx = parseFloat(afterCs.top);
          const botPx = parseFloat(afterCs.bottom);
          const insetH = (Number.isFinite(topPx) && topPx < 0 ? -topPx : 0) + (Number.isFinite(botPx) && botPx < 0 ? -botPx : 0);
          effH = Math.max(effH, minH, r.height + insetH);
        }
        if (effH < 43.5) {
          touchIssues.push({ cls: el.className, id: el.id, h: Math.round(r.height), effH: Math.round(effH) });
        }
      }

      const activeTag = document.activeElement?.tagName || '';
      const activeRole = document.activeElement?.getAttribute('role') || '';
      const docOverflow = document.documentElement.scrollWidth > window.innerWidth + 1;
      const dlgOverflow = dlg.scrollWidth > dlg.clientWidth + 1;

      return {
        dlgW: Math.round(dlgRect.width),
        cardRects,
        rowCounts,
        textOverflows,
        dirOverlap,
        tailVisibleInBox,
        tailRects: tailRects.map((r) => ({ l: Math.round(r.left), r: Math.round(r.right) })),
        dispBounds: { l: Math.round(dispRect.left), r: Math.round(dispRect.right), firstBtnL: Math.round(firstBtnLeft) },
        dirDisplayText: rawText,
        touchIssues,
        activeTag,
        activeRole,
        docOverflow,
        dlgOverflow,
      };
    })()`)

    // Equal card heights
    assert.equal(m.cardRects.length, agentCount, `[${tag}] expected ${agentCount} agent cards`)
    const heights = new Set(m.cardRects.map((c) => c.height))
    assert.equal(heights.size, 1, `[${tag}] all agent cards must be equal height (${JSON.stringify(m.cardRects)})`)

    // Row layout: phone (390) => 5:[3,2], 4:[2,2], 3:[3]; wider (820, 1440) => single row
    if (width <= 460) {
      const expectedRows = agentCount === 5 ? [3, 2] : agentCount === 4 ? [2, 2] : [3]
      assert.deepEqual(m.rowCounts, expectedRows, `[${tag}] phone agent grid rows mismatch (${JSON.stringify(m.rowCounts)})`)
    } else {
      assert.deepEqual(m.rowCounts, [agentCount], `[${tag}] wide agent grid must be single row (${JSON.stringify(m.rowCounts)})`)
    }

    // No text truncation anywhere except dir box
    assert.deepEqual(m.textOverflows, [], `[${tag}] unexpected text overflow: ${JSON.stringify(m.textOverflows)}`)

    // Dir box tail genuinely visible within box (Range.getClientRects) & no overlap with inline buttons
    assert.equal(m.dirOverlap, false, `[${tag}] dir input field overlaps .new-agent-dir-recent / .new-agent-dir-browse`)
    assert.equal(
      m.tailVisibleInBox,
      true,
      `[${tag}] trailing '/terminal' must be visibly rendered inside dir box (rects=${JSON.stringify(m.tailRects)} bounds=${JSON.stringify(m.dispBounds)})`,
    )

    // No horizontal overflow
    assert.equal(m.docOverflow, false, `[${tag}] document horizontal overflow`)
    assert.equal(m.dlgOverflow, false, `[${tag}] dialog horizontal overflow`)

    // Touch targets >= 44px and no soft keyboard (not focused on <input>/<textarea>) on mobile/tablet
    if (mobile) {
      assert.deepEqual(m.touchIssues, [], `[${tag}] touch controls < 44px: ${JSON.stringify(m.touchIssues)}`)
      assert.notEqual(m.activeTag, 'INPUT', `[${tag}] opening on touch device must not focus <input>`)
      assert.notEqual(m.activeTag, 'TEXTAREA', `[${tag}] opening on touch device must not focus <textarea>`)
    }
  }

  // Test full matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3 agents
  const viewports = [
    { width: 390, height: 844, mobile: true },
    { width: 820, height: 1024, mobile: true },
    { width: 1440, height: 900, mobile: false },
  ]
  for (const vp of viewports) {
    for (const lang of ['zh-CN', 'en']) {
      for (const theme of ['light', 'dark']) {
        for (const agentCount of [5, 4, 3]) {
          await openAgentsPage({
            lang,
            theme,
            width: vp.width,
            height: vp.height,
            mobile: vp.mobile,
            agentCount,
            host1RecentDirs: [LONG_DIR_PATH, CUR_CONVO_DIR, '/home/ihainan/shared/projects/corral-api'],
          })
          await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
          await waitForDialogOpen(`geometry ${vp.width} ${lang} ${theme} ${agentCount}`)
          await waitFor(
            `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
            `geometry model loaded ${vp.width} ${lang} ${theme} ${agentCount}`,
          )
          await checkDialogGeometry({ width: vp.width, lang, theme, agentCount, mobile: vp.mobile })
        }
      }
    }
  }

  // =========================================================================
  // 12. Optional screenshot capture (.brief/shots) when --shots-dir is passed
  // =========================================================================
  if (shotsDirArg) {
    const captureSet = async (lang, theme, widths) => {
      for (const vp of widths) {
        await openAgentsPage({
          lang,
          theme,
          width: vp.width,
          height: vp.height,
          mobile: vp.mobile,
          agentCount: 5,
          preflightMode: 'ok',
        })
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitForDialogOpen(`shot new ${vp.width} ${lang} ${theme}`)
        await waitFor(
          `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
          `shot model loaded ${vp.width} ${lang} ${theme}`,
        )
        await shot(`${lang}-${theme}-${vp.width}-new`)

        await evalJson(`document.querySelector('.new-agent-more-toggle').click()`)
        await waitFor(`Boolean(document.querySelector('.new-agent-dialog textarea.input'))`, `shot more ${vp.width}`)
        await shot(`${lang}-${theme}-${vp.width}-more`)

        await evalJson(`document.querySelectorAll('.new-agent .seg [role="tab"]')[1].click()`)
        await waitFor(`document.querySelectorAll('.new-agent-olds [role="option"]').length >= 1`, `shot resume ${vp.width}`)
        await shot(`${lang}-${theme}-${vp.width}-resume`)

        await openAgentsPage({
          lang,
          theme,
          width: vp.width,
          height: vp.height,
          mobile: vp.mobile,
          agentCount: 5,
          preflightMode: 'missing_dir',
        })
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitForDialogOpen(`shot preflight ${vp.width} ${lang} ${theme}`)
        await waitFor(
          `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
          `shot preflight err ${vp.width}`,
        )
        await shot(`${lang}-${theme}-${vp.width}-preflight`)
      }
    }

    await captureSet('zh-CN', 'light', viewports)
    await captureSet('en', 'dark', [viewports[0], viewports[2]])
    for (const extra of [
      { lang: 'en', theme: 'light', vp: viewports[2], name: 'en-light-1440-new' },
      { lang: 'en', theme: 'light', vp: viewports[0], name: 'en-light-390-new' },
      { lang: 'zh-CN', theme: 'dark', vp: viewports[2], name: 'zh-CN-dark-1440-new' },
    ]) {
      await openAgentsPage({
        lang: extra.lang,
        theme: extra.theme,
        width: extra.vp.width,
        height: extra.vp.height,
        mobile: extra.vp.mobile,
        agentCount: 5,
        preflightMode: 'ok',
      })
      await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
      await waitForDialogOpen(`shot ${extra.name}`)
      await waitFor(
        `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('sonnet')`,
        `shot model loaded ${extra.name}`,
      )
      await shot(extra.name)
    }
  }

  console.log('test-new-agent-dialog-e2e: all tests passed')
} finally {
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  endBrowser()
  server.close()
  removeTempDir(chromeUserDataDir)
}
