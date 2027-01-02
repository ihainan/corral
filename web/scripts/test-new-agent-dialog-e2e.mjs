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
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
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

const LONG_DIR_PATH = '/home/dev/projects/corral-monorepo-workspace/packages/web/src/components/terminal'
const CUR_CONVO_DIR = '/home/dev/projects/corral-work'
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
  let host1RecentDirs = [CUR_CONVO_DIR, '/home/dev/projects/corral-api', LONG_DIR_PATH]
  let host1StaleClaudeUnknown = false
  let plainShellHost3 = false
  let betaReconnecting = false
  let extraSessionOnHost1 = false
  let repoBWorktreeAgent = false
  let claudeLaunchPreview = null // null -> default unmapped sonnet config; object -> custom override
  let seq = 1
  const requests = []

  // Deterministic server-side hold/release gates (no timing races!)
  const gates = {
    launchInfo: { held: false, arrivals: 0, waiters: [] },
    models: { held: false, arrivals: 0, waiters: [] },
    startAgent: { held: false, arrivals: 0, waiters: [] },
    sessions: { held: false, arrivals: 0, waiters: [] },
    hosts: { held: false, arrivals: 0, waiters: [] },
    probe: { held: false, arrivals: 0, waiters: [] },
    worktrees: { held: false, arrivals: 0, waiters: [] },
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
    const baseMap = agentsMapForCount(agentCount)
    const aMap = host1StaleClaudeUnknown
      ? { claude: 'unknown', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' }
      : baseMap
    const list = [
      {
        id: 1,
        name: 'host-a',
        address: '10.0.0.10',
        port: 22,
        username: 'dev',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 30,
        capabilities: {
          herdr: preflightMode === 'no_mux' ? 'missing' : 'installed',
          tmux: preflightMode === 'no_mux' ? 'missing' : 'installed',
          agents: aMap,
          checked_at: host1StaleClaudeUnknown ? nowSec - 600 : nowSec - 10,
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
    if (plainShellHost3) {
      list.push({
        id: 3,
        name: 'plain-only',
        address: '10.0.0.103',
        port: 22,
        username: 'ops',
        auth: 'key',
        credential_id: 1,
        host_key_trusted: true,
        last_connected_at: nowSec - 20,
        capabilities: {
          herdr: 'missing',
          tmux: 'missing',
          agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
          checked_at: nowSec - 10,
        },
      })
    }
    return list
  }

  const makeSessions = () => {
    const list = [
      {
        id: 'sess-a1',
        host_id: 1,
        host_name: 'host-a',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'main',
        display_name: 'Main',
        created_at: nowSec - 1800,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'host-a',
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
                  cwd: host1RecentDirs[1] ?? '/home/dev/projects/corral-api',
                  session: 'c-a1',
                },
                ...(repoBWorktreeAgent
                  ? [
                      {
                        pane_id: 'w1:p2',
                        agent: 'codex',
                        status: 'idle',
                        title: 'Repo B Linked WT',
                        since: nowMs - 30_000,
                        cwd: '/home/dev/projects/repo-b-wt',
                        worktree: {
                          path: '/home/dev/projects/repo-b-wt',
                          main: '/home/dev/projects/repo-b',
                          branch: 'feat/repo-b',
                        },
                        session: 'c-a1-wt',
                      },
                    ]
                  : []),
              ],
            },
          ],
        },
      },
      {
        id: 'sess-a2',
        host_id: 1,
        host_name: 'host-a',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'work',
        display_name: 'Work',
        created_at: nowSec - 900,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'host-a',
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
        host_name: 'host-a',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'lost-mux',
        display_name: 'Lost',
        created_at: nowSec - 300,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'host-a',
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
    if (betaReconnecting) {
      const b = list.find((x) => x.id === 'sess-b')
      b.state = 'reconnecting'
      b.meta.lost = true
    }
    if (plainShellHost3) {
      list.push({
        id: 'sess-plain3',
        host_id: 3,
        host_name: 'plain-only',
        state: 'running',
        persistence: 'none',
        display_name: 'Plain Shell',
        created_at: nowSec - 120,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'plain-only',
        meta: null,
      })
    }
    if (extraSessionOnHost1) {
      list.unshift({
        id: 'sess-a0',
        host_id: 1,
        host_name: 'host-a',
        state: 'running',
        persistence: 'herdr',
        mux_session: 'helper0',
        display_name: 'Helper0',
        created_at: nowSec - 2000,
        viewers: 1,
        cols: 120,
        rows: 40,
        title: 'host-a',
        meta: {
          t: 'herdr',
          session: 'helper0',
          version: '0.9.5',
          waiting: 0,
          workspaces: [],
        },
      })
    }
    return list
  }

  const makeConversation = (sid, pane) => {
    const isB = sid === 'sess-b'
    const isLost = sid === 'sess-lost'
    const cwd = isLost ? LOST_SESS_DIR : isB ? BETA_DIR : sid === 'sess-a1' ? '/home/dev/projects/corral-api' : CUR_CONVO_DIR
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
        if (body.host1StaleClaudeUnknown !== undefined) host1StaleClaudeUnknown = body.host1StaleClaudeUnknown
        if (body.plainShellHost3 !== undefined) plainShellHost3 = body.plainShellHost3
        if (body.betaReconnecting !== undefined) betaReconnecting = body.betaReconnecting
        if (body.extraSessionOnHost1 !== undefined) extraSessionOnHost1 = body.extraSessionOnHost1
        if (body.repoBWorktreeAgent !== undefined) repoBWorktreeAgent = body.repoBWorktreeAgent
        if (body.claudeLaunchPreview !== undefined) claudeLaunchPreview = body.claudeLaunchPreview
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
    if (p === '/api/hosts' && req.method === 'GET') {
      passGate('hosts', () => sendJson(res, makeHosts()))
      return
    }
    const hostProbeMatch = /^\/api\/hosts\/(\d+)\/probe$/.exec(p)
    if (hostProbeMatch && req.method === 'POST') {
      const hostId = Number(hostProbeMatch[1])
      requests.push({ kind: 'probe-host', hostId })
      passGate('probe', () => {
        const baseHost = makeHosts().find((x) => x.id === hostId) || makeHosts()[0]
        const h =
          preflightMode === 'all_missing'
            ? {
                ...baseHost,
                capabilities: {
                  ...baseHost.capabilities,
                  agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing', pi: 'missing' },
                  checked_at: Math.floor(Date.now() / 1000),
                },
              }
            : baseHost
        sendJson(res, { ok: true, host: h })
      })
      return
    }
    if (p === '/api/sessions' && req.method === 'GET') {
      passGate('sessions', () => sendJson(res, makeSessions()))
      return
    }
    if (p === '/api/sessions' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const body = JSON.parse(raw || '{}')
        requests.push({ kind: 'create-session', body })
        const hostId = Number(body.host_id || 1)
        const hostObj = makeHosts().find((h) => h.id === hostId) || makeHosts()[0]
        const isTmux = body.open?.kind === 'tmux_new' || body.open?.kind === 'tmux'
        const muxName = body.open?.name || (isTmux ? 'tmux-new' : 'herdr-new')
        const createdId = `sess-created-${requests.length}`
        sendJson(res, {
          id: createdId,
          host_id: hostObj.id,
          host_name: hostObj.name,
          state: 'running',
          persistence: isTmux ? 'tmux' : 'herdr',
          mux_session: muxName,
          display_name: muxName,
          created_at: nowSec,
          viewers: 1,
          cols: 120,
          rows: 40,
          title: hostObj.name,
          meta: { t: isTmux ? 'tmux' : 'herdr', session: muxName, version: '0.9.5', waiting: 0, workspaces: [] },
        })
      })
      return
    }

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
              claude: claudeLaunchPreview || { model: 'claude-sonnet-5-5', effort: 'medium', source: 'config', effort_source: 'model' },
              codex: { model: 'gpt-6.3-astra', effort: 'medium', source: 'config' },
              devin: { model: 'swe-2.1-medium', source: 'config' },
              opencode: { model: 'opencode-go/deepseek-r1', source: 'config' },
              agy: { model: 'gemini-4-neon-high', effort: 'high', source: 'config' },
            },
            preflight,
          })
        })
        return
      }

      if (rest === 'agent-models') {
        const kind = url.searchParams.get('kind') || 'claude'
        passGate('models', () => {
          const claudeEffs = [
            { level: 'low', value: 'low' },
            { level: 'medium', value: 'medium' },
            { level: 'high', value: 'high' },
            { level: 'xhigh', value: 'xhigh' },
            { level: 'max', value: 'max' },
          ]
          const codexEffs = [
            { level: 'low', value: 'low' },
            { level: 'medium', value: 'medium' },
            { level: 'high', value: 'high' },
            { level: 'xhigh', value: 'xhigh' },
            { level: 'ultra', value: 'ultra' },
            { level: 'persistent', value: 'persistent' },
          ]
          const dvEffs = (base) => [
            { level: 'low', value: `${base}-low` },
            { level: 'medium', value: `${base}-medium` },
            { level: 'high', value: `${base}-high` },
            { level: 'max', value: `${base}-max` },
          ]
          const catalog = {
            claude: [
              { value: 'opus', label: 'Opus 5.5', desc: 'Deep reasoning', efforts: claudeEffs },
              { value: 'sonnet', label: 'Sonnet 5.5', desc: 'Balanced', efforts: claudeEffs },
              { value: 'fable', label: 'Fable 5.2', desc: 'Creative', efforts: claudeEffs },
              { value: 'haiku', label: 'Haiku 4.5', desc: 'Fast', efforts: [] },
              { value: 'opus[1m]', label: 'Opus 5.5 (1M)', desc: 'Long context', efforts: claudeEffs },
            ],
            codex: [
              { value: 'gpt-6.3-astra', label: 'GPT-6.3-Astra', default_effort: 'medium', efforts: codexEffs },
              { value: 'gpt-6.2-sol', label: 'GPT-6.2-Sol', default_effort: 'medium', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6.2-astra', label: 'GPT-6.2-Astra', default_effort: 'high', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6.1-terra', label: 'GPT-6.1 Terra', default_effort: 'medium', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6.1-sol', label: 'GPT-6.1-Sol', default_effort: 'medium', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6-astra', label: 'GPT-6-Astra', default_effort: 'medium', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6-sol', label: 'GPT-6-Sol', default_effort: 'medium', efforts: codexEffs.slice(0, 4) },
              { value: 'gpt-6-luna', label: 'GPT-6-Luna', default_effort: 'low', efforts: codexEffs.slice(0, 3) },
              { value: 'gpt-5.6-luna', label: 'GPT-5.6-Luna', default_effort: 'low', efforts: codexEffs.slice(0, 3) },
            ],
            devin: [
              { value: 'adaptive', label: 'Adaptive', desc: 'adaptive' },
              { value: 'swe-2.1-medium', label: 'SWE-2.1', aliases: ['swe-2.1'], default_effort: 'medium', efforts: dvEffs('swe-2.1') },
              { value: 'swe-2-medium', label: 'SWE-2', aliases: ['swe-2'], default_effort: 'medium', efforts: dvEffs('swe-2') },
              { value: 'claude-opus-5-5-high', label: 'Claude Opus 5.5', default_effort: 'high', efforts: dvEffs('claude-opus-5-5') },
              { value: 'claude-fable-5-2-medium', label: 'Claude Fable 5.2', default_effort: 'medium', efforts: dvEffs('claude-fable-5-2') },
              { value: 'gpt-6.2-sol-medium', label: 'GPT-6.2 Sol', default_effort: 'medium', efforts: dvEffs('gpt-6.2-sol') },
              { value: 'gemini-4-argon-high', label: 'Gemini 4 Argon', default_effort: 'high', efforts: dvEffs('gemini-4-argon') },
              { value: 'grok-4.7-high', label: 'Grok 4.7', default_effort: 'high', efforts: dvEffs('grok-4.7') },
              { value: 'glm-5.3-medium', label: 'GLM-5.3', default_effort: 'medium', efforts: dvEffs('glm-5.3') },
              { value: 'deepseek-v3.2-high', label: 'DeepSeek V3.2', default_effort: 'high', efforts: dvEffs('deepseek-v3.2') },
              { value: 'kimi-k2.5-medium', label: 'Kimi K2.5', default_effort: 'medium', efforts: dvEffs('kimi-k2.5') },
              { value: 'qwen3-max-high', label: 'Qwen3 Max', default_effort: 'high', efforts: dvEffs('qwen3-max') },
            ],
            opencode: [
              { value: 'opencode-go/kimi-k2.5', label: 'kimi-k2.5' },
              { value: 'opencode-go/glm-5.3', label: 'glm-5.3' },
              { value: 'opencode-go/deepseek-r1', label: 'deepseek-r1' },
              { value: 'opencode-go/qwen3-coder-plus', label: 'qwen3-coder-plus' },
              { value: 'opencode-go/hy4-flash', label: 'hy4-flash' },
              { value: 'opencode-go/longcat-flash', label: 'longcat-flash' },
              { value: 'opencode-go/minimax-m2.5', label: 'minimax-m2.5' },
              { value: 'opencode-go/mimo-v2-pro', label: 'mimo-v2-pro' },
              { value: 'opencode/big-pickle', label: 'big-pickle' },
              { value: 'opencode/beam', label: 'beam' },
              { value: 'opencode/step-3.5-flash', label: 'step-3.5-flash' },
              { value: 'opencode/muse-spark', label: 'muse-spark' },
            ],
            agy: [
              {
                value: 'gemini-4-neon-high',
                label: 'Gemini 4 Neon',
                aliases: ['gemini-4-neon'],
                default_effort: 'high',
                efforts: [
                  { level: 'low', value: 'gemini-4-neon-low' },
                  { level: 'medium', value: 'gemini-4-neon-medium' },
                  { level: 'high', value: 'gemini-4-neon-high' },
                ],
              },
              {
                value: 'claude-opus-5-5-high',
                label: 'Claude Opus 5.5',
                aliases: ['claude-opus-5-5'],
                default_effort: 'high',
                efforts: [
                  { level: 'low', value: 'claude-opus-5-5-low' },
                  { level: 'high', value: 'claude-opus-5-5-high' },
                ],
              },
              {
                value: 'gpt-6.2-sol-medium',
                label: 'GPT-6.2 Sol',
                default_effort: 'medium',
                efforts: [
                  { level: 'medium', value: 'gpt-6.2-sol-medium' },
                  { level: 'high', value: 'gpt-6.2-sol-high' },
                ],
              },
              { value: 'nemotron-3-super', label: 'Nemotron 3 Super' },
              { value: 'mistral-large-3', label: 'Mistral Large 3' },
            ],
          }
          sendJson(res, {
            models: catalog[kind] || [],
            source: 'detected',
            can_refresh: kind !== 'claude',
            cached_at: Math.floor(Date.now() / 1000),
            stale: false,
          })
        })
        return
      }

      if (rest === 'agent-sessions/preview') {
        const reqId = url.searchParams.get('session') || url.searchParams.get('id') || 'claude-sess-001'
        const reqKind = url.searchParams.get('kind') || 'claude'
        return sendJson(res, {
          id: reqId,
          kind: reqKind,
          title: 'Merge Quick-New overlay into NewAgentDialog',
          dir: CUR_CONVO_DIR,
          repo: CUR_CONVO_DIR,
          dir_exists: true,
          modified: nowMs - 15 * 60_000,
          turns: 6,
          first: { role: 'user', text: 'Merge the Quick-New overlay into a single NewAgentDialog with clean layout' },
          tail: [
            { role: 'user', text: 'Also check mobile layout and keyboard navigation' },
            { role: 'assistant', text: 'Updated layout and verified keyboard focus transitions.' },
          ],
          found: true,
        })
      }

      if (rest === 'agent-sessions') {
        return sendJson(res, {
          sessions: [
            {
              id: 'claude-sess-001',
              kind: 'claude',
              dir: CUR_CONVO_DIR,
              repo: CUR_CONVO_DIR,
              modified: nowMs - 15 * 60_000,
              title: 'Merge Quick-New overlay into NewAgentDialog',
              first: 'Merge the Quick-New overlay into a single NewAgentDialog with clean layout',
              last: 'Also check mobile layout and keyboard navigation',
            },
            {
              id: 'codex-sess-002',
              kind: 'codex',
              dir: '/home/dev/projects/corral-api',
              repo: '/home/dev/projects/corral-api',
              modified: nowMs - 2 * 3600_000,
              title: 'Verify preflight agent-launch-info contract',
              first: 'Check preflight directory and agent checks on remote host',
            },
            {
              id: 'devin-sess-003',
              kind: 'devin',
              dir: LONG_DIR_PATH,
              repo: LONG_DIR_PATH,
              modified: nowMs - 26 * 3600_000,
              title: 'Audit mobile touch target dimensions',
              first: 'Check all interactive controls are at least 44px on mobile',
            },
          ],
          projects: [
            { path: CUR_CONVO_DIR, name: 'corral-work', last_modified: nowMs - 15 * 60_000 },
          ],
          checked: 3,
          more: false,
          auto_count: 0,
          warnings: [],
        })
      }

      if (rest === 'files') {
        const reqPath = url.searchParams.get('path') || '/home/dev'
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
        const reqDir = (url.searchParams.get('dir') || CUR_CONVO_DIR).trim()
        passGate('worktrees', () => {
          if (reqDir.startsWith('/home/dev/projects/repo-b')) {
            sendJson(res, {
              repo: true,
              dir: reqDir,
              main_path: '/home/dev/projects/repo-b',
              current_path: reqDir,
              worktrees: [
                { path: '/home/dev/projects/repo-b', branch: 'release-b', main: true },
                { path: '/home/dev/projects/repo-b-wt', branch: 'feat/repo-b' },
              ],
            })
            return
          }
          sendJson(res, {
            repo: true,
            dir: CUR_CONVO_DIR,
            main_path: CUR_CONVO_DIR,
            current_path: CUR_CONVO_DIR,
            worktrees: [
              { path: CUR_CONVO_DIR, branch: 'feat-a-main', main: true },
              { path: '/home/dev/projects/corral-wt-dialog', branch: 'feat/new-agent-dialog' },
            ],
          })
        })
        return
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
    ...testBrowserFlags,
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
  // bringToFront returns before a busy browser has given the page focus.
  await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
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
      submitDisabled: document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled,
      err: document.querySelector('.new-agent-err')?.textContent,
      fieldErr: [...document.querySelectorAll('.new-agent-field-err')].map((e) => e.textContent),
      modelText: document.querySelector('.new-agent-model-trigger')?.textContent,
      activeType: document.activeElement?.getAttribute('type'),
      openLists: [...document.querySelectorAll('.listbox-select-pop, .listbox-select-sheet, [role="menu"]')].map((e) => ({
        cls: e.className,
        query: e.querySelector('input')?.value,
        options: [...e.querySelectorAll('[role="option"], [role="menuitem"], [role="menuitemradio"]')].map((o) => o.textContent.trim()).slice(0, 40),
      })),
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
    const enterText = key === 'Enter' && (!modifiers || modifiers === 8) ? '\r' : text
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
    host1RecentDirs = [CUR_CONVO_DIR, '/home/dev/projects/corral-api', LONG_DIR_PATH],
    host1StaleClaudeUnknown = false,
    plainShellHost3 = false,
    betaReconnecting = false,
    extraSessionOnHost1 = false,
    repoBWorktreeAgent = false,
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
      host1StaleClaudeUnknown,
      plainShellHost3,
      betaReconnecting,
      extraSessionOnHost1,
      repoBWorktreeAgent,
      resetGates,
      clearRequests: true,
    })
    await setViewport(width, height, mobile, theme)
    await evalJson(`(() => {
      window.__outgoing = true;
      try {
        window.dispatchEvent(new PageTransitionEvent('pagehide'));
        localStorage.clear();
        sessionStorage.clear();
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
          `Boolean(document.querySelector('.wb-tree-new-btn, .list-new-btn'))`,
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

  // The terminal takes the focus once, as it is put on the page. Moving it to the
  // bar before then is undone, and the key that follows goes to the terminal: wait
  // for the terminal first.
  const focusTermBar = async (label) => {
    await waitFor(`Boolean(document.querySelector('.term-root .xterm textarea') && document.querySelector('.term-bar button'))`, label + ' (terminal on the page)')
    await waitFor(`(() => { const b = document.querySelector('.term-bar button'); b?.focus(); return Boolean(b) && document.activeElement === b })()`, label)
  }

  const waitForDialogOpen = async (ctx) => {
    await waitFor(
      `(() => {
        const d = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
        if (!d) return false;
        if (d.classList.contains('new-agent-draft-pane') || d.classList.contains('is-composer-sheet')) {
          const ready = Boolean(d.querySelector('#new-agent-model-select') || d.querySelector('.new-agent-none-box'));
          if (!ready) return false;
          const isTouch = Boolean(window.matchMedia?.('(pointer: coarse)')?.matches);
          return isTouch || d.contains(document.activeElement);
        }
        return Boolean(d.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') && d.contains(document.activeElement));
      })()`,
      `${ctx}: NewAgentDialog/DraftPane open`,
    )
    await assertNoQuickNew(ctx)
  }

  const isDraftPaneOpen = async () =>
    evalJson(`Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet'))`)

  const submitViaKeyboard = async () => {
    const useCtrl = await evalJson(`document.activeElement?.tagName === 'TEXTAREA' || Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet'))`)
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, ...(useCtrl ? { modifiers: 2 } : {}) })
  }

  const getSelectedAgentLabel = async () =>
    evalJson(`(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.trim() || ''`)

  const switchToHistoryTab = async () => {
    await evalJson(`(() => {
      const btn = document.querySelector('#new-agent-history-btn');
      if (btn) { btn.click(); return; }
      document.querySelectorAll('.new-agent .seg [role="tab"]')[1].click();
    })()`)
  }

  const switchToNewTab = async () => {
    await evalJson(`(() => {
      const btn = document.querySelector('#new-agent-back-to-new-btn');
      if (btn) { btn.click(); return; }
      document.querySelectorAll('.new-agent .seg [role="tab"]')[0].click();
    })()`)
  }

  const selectHarnessByIdx = async (idx) => {
    const isDraft = await isDraftPaneOpen()
    if (!isDraft) {
      await evalJson(`document.querySelectorAll('.new-agent-kinds [role="radio"]')[${idx}].click()`)
      return
    }
    const alreadyOpen = await evalJson(`Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet'))`)
    if (!alreadyOpen) {
      await evalJson(`document.getElementById('new-agent-model-select').click()`)
      await waitFor(`Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet'))`, 'HM picker opened for harness switch')
    }
    const isSheet = await evalJson(`Boolean(document.querySelector('.new-agent-hm-sheet'))`)
    if (isSheet) {
      const hasBack = await evalJson(`Boolean(document.querySelector('.new-agent-hm-sheet-back'))`)
      if (hasBack) {
        await evalJson(`document.querySelector('.new-agent-hm-sheet-back').click()`)
        await waitFor(`document.querySelectorAll('.new-agent-hm-sheet-harness-row').length >= 5`, 'HM mobile harness step')
      }
      await evalJson(`document.querySelectorAll('.new-agent-hm-sheet-harness-row')[${idx}].click()`)
    } else {
      await evalJson(`document.querySelectorAll('.new-agent-hm-rail-item')[${idx}].click()`)
    }
    await waitFor(`Boolean(document.querySelector('.new-agent-hm-model-row.is-follow'))`, 'HM picker follow-host row ready')
    await evalJson(`document.querySelector('.new-agent-hm-model-row.is-follow').click()`)
    await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'HM picker closed after harness commit')
  }

  const closeDialogViaEsc = async (ctx) => {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, `${ctx}: dialog closed`)
  }

  const waitForOption = async (selector, predicateExpr, label) => {
    await waitFor(
      `[...document.querySelectorAll(${JSON.stringify(selector)})].some((el) => (${predicateExpr}))`,
      label,
    )
  }

  const pickOption = async (selector, predicateExpr, label) => {
    await waitForOption(selector, predicateExpr, label)
    await evalJson(`(() => {
      const opts = [...document.querySelectorAll(${JSON.stringify(selector)})];
      const opt = opts.find((el) => (${predicateExpr}));
      if (!opt) throw new Error(${JSON.stringify(label)} + ': option not found in ' + JSON.stringify(opts.map((o) => o.textContent.trim())));
      opt.click();
    })()`)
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
  await evalJson(`document.querySelector('.wb-tree-new-btn, .list-new-btn').click()`)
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
  await pickOption(
    '.palette [role="option"]',
    `el.textContent.includes('beta-host') && el.textContent.toLowerCase().includes('new agent')`,
    'palette shows New agent on beta-host option',
  )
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
  const dialogCount = await evalJson(`document.querySelectorAll('.new-agent-dialog, .new-agent-draft-pane').length`)
  assert.equal(dialogCount, 1, 'Alt+N while dialog is open must not open a second dialog')
  await closeDialogViaEsc('Alt+N on /agents')

  // 1e. Global Alt+N from another route (/hosts) navigates to /agents and opens NewAgentDialog
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/hosts' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Alt+N from /hosts')
  const pathAfterAltN = await evalJson(`location.pathname`)
  assert.ok(pathAfterAltN === '/' || pathAfterAltN === '/agents', `Alt+N outside /agents must navigate to workbench (got ${pathAfterAltN})`)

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
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('GPT-6.3-Astra')`,
    'launch-info loaded for default agent codex',
  )
  const preLaunch = await evalJson(`({
    isDraft: Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')),
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirInputVal: document.getElementById('new-agent-dir-input')?.value || '',
    dirDisplayText: document.querySelector('.new-agent-dir-display-text')?.textContent || '',
    dirTitle: document.getElementById('new-agent-dir-input')?.title || '',
    activeId: document.activeElement?.id || '',
    activeRole: document.activeElement?.getAttribute('role'),
    activeLabel: document.activeElement?.textContent?.trim(),
    checkedLabel: (document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.trim(),
    cardOrder: [...document.querySelectorAll('.new-agent-kinds [role="radio"] .new-agent-kind-name')].map((el) => el.textContent.trim()),
    startKbdVisible: (() => {
      if (document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')) {
        return Boolean(document.querySelector('.new-agent-launch-circle')?.getAttribute('title')?.includes('Enter'));
      }
      const k = document.querySelector('.new-agent-start-kbd');
      return Boolean(k && getComputedStyle(k).display !== 'none');
    })(),
  })`)
  assert.ok(preLaunch.sessionText.includes('Work'), `default session must match current conversation sess-a2 (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirInputVal, CUR_CONVO_DIR, `real input must keep full absolute path (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirDisplayText, '~/projects/corral-work', `unfocused overlay displays ~/... (${JSON.stringify(preLaunch)})`)
  assert.equal(preLaunch.dirTitle, CUR_CONVO_DIR, 'dir title must contain full path')
  assert.equal(preLaunch.checkedLabel, 'Codex', `last-used agent on host 1 (Codex) must be selected (${JSON.stringify(preLaunch)})`)
  if (preLaunch.isDraft) {
    assert.equal(preLaunch.activeId, 'new-agent-first-input', `desktop draft pane must focus composer textarea (${JSON.stringify(preLaunch)})`)
    await evalJson(`document.getElementById('new-agent-model-select').click()`)
    await waitFor(`document.querySelectorAll('.new-agent-hm-rail-item').length === 5`, 'HM rail lists all 5 harnesses')
    const railOrder = await evalJson(`[...document.querySelectorAll('.new-agent-hm-rail-item .new-agent-hm-rail-name')].map((el) => el.textContent.trim())`)
    assert.deepEqual(railOrder, ['Claude Code', 'Codex', 'Devin', 'OpenCode', 'Antigravity'], 'canonical agent order must match spec')
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'HM rail closed after order check')
    await evalJson(`document.getElementById('new-agent-first-input').focus()`)
  } else {
    assert.equal(preLaunch.activeRole, 'radio', `initial focus must be on selected agent radio card (${JSON.stringify(preLaunch)})`)
    assert.equal(preLaunch.activeLabel, 'Codex', `last-used agent on host 1 (Codex) must be focused (${JSON.stringify(preLaunch)})`)
    assert.deepEqual(preLaunch.cardOrder, ['Claude Code', 'Codex', 'Devin', 'OpenCode', 'Antigravity'], 'canonical agent order must match spec')
  }
  assert.equal(preLaunch.startKbdVisible, true, 'desktop fine pointer Start button must show ↵ indicator')

  // Press Enter (or Ctrl+Enter in draft textarea) while startAgent gate is HELD, wait until request reaches server, then press again!
  await submitViaKeyboard()
  await waitForFn(async () => (await getGates()).startAgent.arrivals === 1, 'first submit reached gated start-agent endpoint')
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Start button shows busy while start-agent is in flight',
  )
  // Second submit while in flight MUST NOT send a second request
  await submitViaKeyboard()
  await setGate({ name: 'startAgent', hold: false })
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'dialog closed after gated Enter launch')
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
    const opened = await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`)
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
  await waitFor(`Boolean(document.querySelector('.term-tab-x'))`, 'agents auto-opened tab ready')
  await evalJson(`(() => {
    for (const btn of [...document.querySelectorAll('.term-tab-x')]) btn.click();
  })()`)
  await waitFor(`!document.querySelector('.term-tab-x') && !document.querySelector('.composer')`, 'no conversation in view')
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
        '1': [CUR_CONVO_DIR, '/home/dev/projects/corral-api', '~/projects/corral-api'],
      }),
    },
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('keyboard rules')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('Sonnet 5.5') && !document.querySelector('button[type="submit"]').disabled`,
    'preflight & models settled for keyboard rules',
  )

  // 5a. Modal: digits 1-5 select radio card only; Draft pane: previewing harnesses in Two-Level Picker + Escape leaves committed harness unchanged & never launches
  if (await isDraftPaneOpen()) {
    await evalJson(`document.getElementById('new-agent-model-select').click()`)
    await waitFor(`document.querySelectorAll('.new-agent-hm-rail-item').length === 5`, 'HM picker opened for preview isolation')
    await evalJson(`document.querySelectorAll('.new-agent-hm-rail-item')[1].click()`)
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet')`, 'HM picker closed on Escape')
    assert.equal(await getSelectedAgentLabel(), 'Claude Code', 'previewing another harness and pressing Escape must not mutate committed harness')
  } else {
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
  }
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'harness preview/digit keys must never launch')

  // 5b. Item 2: Session ListboxSelect open -> Enter & Ctrl+Enter act in listbox only, NEVER submit!
  await evalJson(`document.getElementById('new-agent-session-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-session-select'`, 'session select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.listbox-select-pop'))`, 'Enter on Session opens listbox')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter inside open listbox!
  await waitFor(`!document.querySelector('.listbox-select-pop')`, 'Ctrl+Enter closed/committed listbox')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'Ctrl+Enter in open Session listbox must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in open Session listbox must NEVER submit')

  // 5c. Item 2: Model picker open -> Ctrl+Enter inside portaled popover NEVER submits!
  await evalJson(`document.getElementById('new-agent-model-select').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-model-select'`, 'model select focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.new-agent-hm-pop .new-agent-hm-model-row, .listbox-select-pop [role="option"]'))`, 'Enter on Model opens picker')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter in open Model picker!
  if (await evalJson(`Boolean(document.querySelector('.new-agent-hm-pop'))`)) {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  }
  await waitFor(`!document.querySelector('.new-agent-hm-pop, .listbox-select-pop')`, 'Model picker closed')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'Ctrl+Enter in Model picker must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in Model picker must NEVER submit')

  // 5d. Item 2: Recent folders <Menu> open -> Ctrl+Enter inside portaled menu NEVER submits!
  //     AND Item 7: ~/projects/corral-api and /home/dev/projects/corral-api stay separate!
  await evalJson(`document.querySelector('.new-agent-dir-recent').click()`)
  await waitFor(`Boolean(document.querySelector('[role="menu"] [role="menuitem"]'))`, 'recent dirs menu opened')
  const recentLabels = await evalJson(
    `[...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((el) => el.textContent.trim())`,
  )
  assert.ok(
    recentLabels.includes('/home/dev/projects/corral-api') && recentLabels.includes('~/projects/corral-api'),
    `Item 7: ~/x and /home/<user>/x must NOT be merged in recent menu (${JSON.stringify(recentLabels)})`,
  )
  await evalJson(`document.querySelector('[role="menu"] [role="menuitem"]').focus()`)
  await waitFor(`document.activeElement?.getAttribute('role') === 'menuitem'`, 'recent dir menuitem focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter in portaled Recent menu!
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'Ctrl+Enter in Recent folders menu must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Ctrl+Enter in Recent folders menu must NEVER submit')
  if (await evalJson(`Boolean(document.querySelector('[role="menu"]'))`)) {
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('[role="menu"]')`, 'Recent dirs menu closed')
  }

  // 5e. Item 3: On Resume/History tab, Ctrl+Enter on filter buttons / Cancel / rows must NOT submit!
  await switchToHistoryTab()
  await waitFor(`document.querySelectorAll('.hist-list [role="option"]').length >= 1`, 'History tab loaded')
  await evalJson(`document.querySelector('.hist-list [role="option"]').click()`)
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`, 'History option selected')
  await evalJson(`document.querySelector('.hist-dd').focus()`)
  await waitFor(`document.activeElement?.classList?.contains('hist-dd')`, 'History filter button focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter on History filter button!
  await evalJson(`document.querySelector('.hist-foot-acts > button[type="button"]').focus()`)
  await waitFor(`document.activeElement?.type === 'button'`, 'History Cancel focused')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter on History Cancel!
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'Item 3: Ctrl+Enter on History tab must keep dialog open')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 3: Ctrl+Enter on History tab must NEVER submit')
  // Switch back to New tab
  await switchToNewTab()
  await waitFor(`Boolean(document.getElementById('new-agent-dir-input'))`, 'back on New tab')
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`, 'preflight ready back on New tab')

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
    setter.call(inp, '/home/dev/my   spaced   dir');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    inp.blur();
  })()`)
  await waitFor(`document.querySelector('.new-agent-dir-display-text')?.textContent === '~/my   spaced   dir'`, 'unfocused dir shows spaced path')
  const dirWhiteSpace = await evalJson(`getComputedStyle(document.querySelector('.new-agent-dir-display-text')).whiteSpace`)
  assert.equal(dirWhiteSpace, 'pre', 'Item 10: unfocused dir display must use white-space: pre to preserve space runs')
  // Focus again, set CUR_CONVO_DIR, type '/sub' -> verify '/home/dev/projects/corral-work/sub' is sent!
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
  const checkedAfterDirDigit = await getSelectedAgentLabel()
  assert.equal(checkedAfterDirDigit, 'Claude Code', 'typing inside dir input must not switch agent card')
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('Sonnet 5.5') && !document.querySelector('button[type="submit"]').disabled`,
    'preflight settled for /sub path',
  )

  // IME composing Enter (keyCode 229 / isComposing: true) on dir input & agent card/textarea -> must NOT submit
  const imePrevented = await evalJson(`(() => {
    const ev1 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    document.getElementById('new-agent-dir-input').dispatchEvent(ev1);
    const secondEl = document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.getElementById('new-agent-first-input');
    secondEl.focus();
    const ev2 = new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true });
    secondEl.dispatchEvent(ev2);
    return { dirDefaultPrevented: ev1.defaultPrevented, radioDefaultPrevented: ev2.defaultPrevented };
  })()`)
  assert.equal(imePrevented.dirDefaultPrevented, true, 'IME composing Enter in dir input must be prevented')
  assert.equal(imePrevented.radioDefaultPrevented, true, 'IME composing Enter on agent card/composer must be prevented')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'IME composing Enter must never launch')

  // Folder input native Enter submits the form with exact absolute path (Item 7: never ~/...)
  await evalJson(`document.getElementById('new-agent-dir-input').focus()`)
  await waitFor(`document.activeElement?.id === 'new-agent-dir-input'`, 'dir input focused for Enter')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Enter in dir input submits form')
  const subReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(subReqs.length, 1, 'Enter in dir input launches once')
  assert.equal(subReqs[0].body.dir, CUR_CONVO_DIR + '/sub', `Item 7: must send real absolute path ${CUR_CONVO_DIR}/sub, got ${subReqs[0].body.dir}`)

  // 5g. Textarea Enter behavior:
  // - In desktop NewAgentDraftPane under default composerEnter='send':
  //   plain Enter on empty does not launch; Shift+Enter inserts newline; plain Enter on non-empty launches;
  //   under composerEnter='newline', plain Enter inserts newline and Ctrl+Enter launches.
  // - In modal NewAgentDialog: plain Enter inserts newline and Ctrl+Enter submits.
  await setState({ clearRequests: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('More options textarea Enter / Ctrl+Enter')
  if (!(await evalJson(`Boolean(document.getElementById('new-agent-first-input'))`))) {
    await evalJson(`document.querySelector('.new-agent-more-toggle')?.click()`)
  }
  await waitFor(`Boolean(document.getElementById('new-agent-first-input'))`, 'More options expanded / inline first input ready')
  await evalJson(`document.getElementById('new-agent-first-input').focus()`)
  await waitFor(`document.activeElement?.tagName === 'TEXTAREA'`, 'textarea focused')
  if (await isDraftPaneOpen()) {
    // Plain Enter on empty draft textarea must NOT spawn an empty session
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'plain Enter on empty draft textarea must not launch')
    // Shift+Enter inserts newline without launching
    await dispatchKey({ key: 'a', code: 'KeyA', keyCode: 65, text: 'a' })
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 8 }) // Shift+Enter
    await dispatchKey({ key: 'b', code: 'KeyB', keyCode: 66, text: 'b' })
    await waitFor(`document.getElementById('new-agent-first-input').value.includes('\\n')`, 'Shift+Enter in draft textarea inserts newline')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Shift+Enter in draft textarea must not launch')
    // Plain Enter on non-empty draft textarea launches under default composerEnter='send'
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'plain Enter on non-empty draft textarea launches under composerEnter=send')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'plain Enter on non-empty draft textarea must launch once')

    // Under composerEnter='newline', plain Enter inserts newline and Ctrl+Enter launches
    await openAgentsPage({
      lang: 'en',
      theme: 'light',
      width: 1440,
      height: 900,
      mobile: false,
      seedStorage: {
        'corral.prefs.last': '1',
        'corral.prefs.1': JSON.stringify({ composerEnter: 'newline', onboardingDismissed: true }),
      },
    })
    await setState({ clearRequests: true })
    await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
    await waitForDialogOpen('Draft textarea composerEnter=newline')
    await evalJson(`document.getElementById('new-agent-first-input').focus()`)
    await dispatchKey({ key: 'a', code: 'KeyA', keyCode: 65, text: 'a' })
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
    await dispatchKey({ key: 'b', code: 'KeyB', keyCode: 66, text: 'b' })
    await waitFor(`document.getElementById('new-agent-first-input').value.includes('\\n')`, 'Enter inserts newline under composerEnter=newline')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'plain Enter must not launch under composerEnter=newline')
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Ctrl+Enter launches under composerEnter=newline')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Ctrl+Enter must submit once under composerEnter=newline')
  } else {
    await dispatchKey({ key: 'a', code: 'KeyA', keyCode: 65, text: 'a' })
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
    await dispatchKey({ key: 'b', code: 'KeyB', keyCode: 66, text: 'b' })
    await waitFor(`document.getElementById('new-agent-first-input').value.includes('\\n')`, 'Enter in textarea inserts newline')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'plain Enter in textarea must not launch')
    await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 }) // Ctrl+Enter
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Ctrl+Enter in textarea submits form')
    assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Ctrl+Enter must submit once')
  }

  // =========================================================================
  // 6. Round 2 Item 4: Starting while preflight is pending (deterministic gate!)
  // =========================================================================
  // 6a. Pending preflight fails (missing_dir) -> Start shows busy, waits, then stops with field error
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_dir' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4a pending preflight fails')
  // Submit immediately (even before 180ms debounce fires!)
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4a: Start button enters busy state while waiting for preflight',
  )
  await waitForFn(async () => (await getGates()).launchInfo.arrivals >= 1, 'Item 4a: preflight request sent immediately')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4a: must not start before preflight returns')
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`,
    'Item 4a: stopped with folder preflight error once gate released',
  )
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4a: confirmed preflight error must prevent launch')
  // Pressing Enter / Ctrl+Enter now stays blocked
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'preflight failure continues blocking Enter & Ctrl+Enter')

  // 6b. Pending preflight succeeds (ok) -> waits, double-submit sends only 1 launch after release
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'ok' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4b pending preflight ok')
  await submitViaKeyboard()
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4b: Start button shows busy while waiting',
  )
  await waitForFn(async () => (await getGates()).launchInfo.arrivals >= 1, 'Item 4b: preflight reached server')
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Item 4b: dialog launched & closed once preflight returned ok')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Item 4b: strictly 1 start sent')

  // 6c. Escape during preflight wait closes dialog and sends NOTHING when gate releases
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4c Escape during preflight wait')
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4c: busy during preflight wait',
  )
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Item 4c: Escape closed dialog during wait')
  await setGate({ name: 'launchInfo', hold: false })
  await waitForFn(async () => (await getGates()).launchInfo.pending === 0, 'Item 4c: gate drained')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4c: Escape during wait must send nothing')

  // 6d. Changing a field (switching agent) during wait cancels pending start
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4d field edit cancels wait')
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'Item 4d: busy during wait',
  )
  // Switch agent -> cancels pending start!
  await selectHarnessByIdx(1)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') !== 'true'`,
    'Item 4d: changing agent cleared waiting busy state',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('GPT-6.3-Astra')`,
    'Item 4d: launchInfo landed after cancel',
  )
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Item 4d: field edit during wait must cancel pending start')
  await closeDialogViaEsc('Item 4d')

  // 6e. Preflight hangs > 2.5s -> falls through and starts anyway
  await setState({ clearRequests: true, resetGates: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 4e preflight 2.5s timeout')
  await submitViaKeyboard()
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Item 4e: started after 2.5s preflight timeout', 8_000)
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 1, 'Item 4e: 2.5s preflight timeout must start anyway')
  await setGate({ name: 'launchInfo', hold: false })

  // =========================================================================
  // 7. Preflight focus recovery: missing_agent -> Codex; all_missing -> Re-check (Item 8)
  // =========================================================================
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'missing_agent' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight missing_agent focus recovery')
  await waitFor(
    `(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.trim() === 'Codex'`,
    'preflight missing_agent auto-switches to installed Codex',
  )
  if (await isDraftPaneOpen()) {
    await waitFor(
      `Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')?.contains(document.activeElement)) && document.activeElement !== document.body`,
      'focus stays inside draft pane instead of dropping to body',
    )
  } else {
    await waitFor(
      `document.activeElement?.getAttribute('role') === 'radio' && document.activeElement?.textContent?.trim() === 'Codex'`,
      'focus recovers to Codex radio card instead of dropping to body',
    )
  }

  // Preflight failure (no_mux backend unavailable)
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'no_mux' })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('preflight no_mux')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('button[type="submit"]').disabled`,
    'preflight no_mux error visible under Session and submit disabled',
  )
  await submitViaKeyboard()
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'no_mux must block submit')

  // Item 8: all_missing via gated preflight -> composer/cards disappear, focus MUST land on Re-check button
  // inside .new-agent-none-box (NEVER BODY), and Ctrl+Enter pressed there sends 0 launch requests!
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, preflightMode: 'all_missing' })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 8 all_missing before gate release')
  if (await isDraftPaneOpen()) {
    assert.equal(await evalJson(`document.activeElement?.id`), 'new-agent-first-input', 'draft composer initially focused before preflight')
  } else {
    assert.equal(await evalJson(`document.activeElement?.getAttribute('role')`), 'radio', 'Claude card initially focused before preflight')
  }
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-none-box')) && (!document.querySelector('button[type="submit"]') || document.querySelector('button[type="submit"]').disabled)`,
    'Item 8: all_missing renders none-installed box and disables/hides submit',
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
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), false, 'Item 5: NewAgentDialog must not open while leave guard is pending')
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
  await evalJson(`document.querySelector('a[href="/"], a[href="/agents"], .wb-rail a[href="/agents"]').click()`)
  await waitFor(`(location.pathname === '/' || location.pathname === '/agents') && Boolean(document.querySelector('.wb-tree-new-btn, .list-new-btn'))`, 'Item 5: navigated to /agents after staying')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`),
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
  await focusTermBar('Item 6a: focus on terminal bar outside .xterm')
  // 9a. Alt+N from /t/sess-b
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('Item 6a: Alt+N from /t/sess-b')
  const termAltNState = await evalJson(`({
    path: location.pathname,
    sessionText: document.getElementById('new-agent-session-select')?.textContent || '',
    dirVal: document.getElementById('new-agent-dir-input')?.value || '',
  })`)
  assert.ok(termAltNState.path === '/' || termAltNState.path === '/agents', `Item 6a: Alt+N from /t/sess-b navigates to workbench (got ${termAltNState.path})`)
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
        '1': [CUR_CONVO_DIR, '/home/dev/projects/corral-api', LONG_DIR_PATH],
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
    const m = document.querySelector('.new-agent-model, .new-agent-draft-toolbar');
    const t = document.getElementById('new-agent-model-select');
    return {
      fieldH: Math.round(m.getBoundingClientRect().height),
      triggerH: Math.round(t.getBoundingClientRect().height),
    };
  })()`)
  await setGate({ name: 'launchInfo', hold: false })
  await setGate({ name: 'models', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('Sonnet 5.5')`,
    'model info finished loading after gate release',
  )
  const modelRectAfterLoading = await evalJson(`(() => {
    const m = document.querySelector('.new-agent-model, .new-agent-draft-toolbar');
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
    `document.getElementById('new-agent-dir-input')?.value === '/home/dev/projects/corral-api'`,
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

  // 10c. Worktree control opens WorktreePickerDialog; closing returns focus to worktree trigger
  const hasInlineWtTrigger = await evalJson(`Boolean(document.getElementById('new-agent-worktree-trigger'))`)
  if (hasInlineWtTrigger) {
    await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
    await waitFor(`Boolean(document.getElementById('new-agent-wt-manage-btn'))`, 'worktree inline popover opened')
    await evalJson(`document.getElementById('new-agent-wt-manage-btn').click()`)
    await waitFor(`Boolean(document.querySelector('.wt-picker-dialog'))`, 'WorktreePickerDialog opened')
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.wt-picker-dialog')`, 'WorktreePickerDialog closed')
    await waitFor(
      `document.activeElement?.id === 'new-agent-worktree-trigger'`,
      'focus returned to worktree trigger after closing worktree picker',
    )
  } else {
    await evalJson(`document.querySelector('.new-agent-label-link').click()`)
    await waitFor(`Boolean(document.querySelector('.wt-picker-dialog'))`, 'WorktreePickerDialog opened')
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.wt-picker-dialog')`, 'WorktreePickerDialog closed')
    await waitFor(
      `document.activeElement?.classList?.contains('new-agent-label-link')`,
      'focus returned to worktree button after closing worktree picker',
    )
  }

  // 10c-2. Cross-repo worktree isolation: opening inline worktree popover on Repo A, then switching
  //        Folder to a linked worktree of Repo B while Repo B's /git/worktrees is held in-flight must
  //        NEVER leak Repo A's branch onto the trigger pill or jump back to Repo A's main_path!
  {
    await openAgentsPage({
      lang: 'en',
      theme: 'light',
      width: 1440,
      height: 900,
      mobile: false,
      repoBWorktreeAgent: true,
    })
    await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
    await waitForDialogOpen('10c-2 cross-repo worktree isolation')
    const hasInline = await evalJson(`Boolean(document.getElementById('new-agent-worktree-trigger'))`)
    if (hasInline) {
      // Load Repo A worktree list so Repo A's main_path and 'feat-a-main' are populated.
      await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
      await waitFor(
        `Boolean(document.querySelector('.new-agent-wt-pop')) && (document.querySelector('.new-agent-wt-pop')?.textContent || '').includes('feat/new-agent-dialog')`,
        '10c-2 Repo A worktree list loaded',
      )
      await waitFor(
        `(document.getElementById('new-agent-worktree-trigger')?.textContent || '').includes('feat-a-main')`,
        '10c-2 trigger shows Repo A main branch',
      )
      await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
      await waitFor(`!document.querySelector('.new-agent-wt-pop')`, '10c-2 Repo A popover closed')

      // Hold /git/worktrees for Repo B and switch Folder to Repo B's cached linked worktree.
      await setGate({ name: 'worktrees', hold: true, resetArrivals: true })
      await evalJson(`(() => {
        const inp = document.getElementById('new-agent-dir-input');
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, '/home/dev/projects/repo-b-wt');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await waitFor(
        `document.getElementById('new-agent-dir-input')?.value === '/home/dev/projects/repo-b-wt'`,
        '10c-2 dir switched to Repo B linked worktree',
      )
      const trigAfterSwitch = await evalJson(`(document.getElementById('new-agent-worktree-trigger')?.textContent || '').trim()`)
      assert.equal(
        trigAfterSwitch.includes('feat-a-main'),
        false,
        `10c-2 trigger must NOT show stale Repo A branch after switching to Repo B (got: ${trigAfterSwitch})`,
      )
      assert.ok(
        trigAfterSwitch.includes('feat/repo-b'),
        `10c-2 trigger must show Repo B cached linked worktree branch (got: ${trigAfterSwitch})`,
      )

      // Reopen popover while Repo B's /git/worktrees request is held in-flight: must not show Repo A entries
      // and clicking Current folder must resolve to Repo B's mainPath (never Repo A!).
      await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
      await waitFor(`Boolean(document.querySelector('.new-agent-wt-pop'))`, '10c-2 Repo B popover opened while held')
      await waitForFn(async () => (await getGates()).worktrees.pending >= 1, '10c-2 Repo B /git/worktrees held in-flight')
      const popTextHeld = await evalJson(`(document.querySelector('.new-agent-wt-pop')?.textContent || '')`)
      assert.equal(
        popTextHeld.includes('feat/new-agent-dialog') || popTextHeld.includes('feat-a-main'),
        false,
        `10c-2 held Repo B popover must NEVER display stale Repo A branch/worktree (got: ${popTextHeld})`,
      )
      await evalJson(`document.getElementById('new-agent-wt-opt-local').click()`)
      await waitFor(
        `document.getElementById('new-agent-dir-input')?.value === '/home/dev/projects/repo-b'`,
        '10c-2 Current folder resolved to Repo B main checkout (never Repo A)',
      )

      // Also verify New git worktree from Repo B linked worktree while held resolves to Repo B main checkout.
      await evalJson(`(() => {
        const inp = document.getElementById('new-agent-dir-input');
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, '/home/dev/projects/repo-b-wt');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      })()`)
      await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
      await waitFor(`Boolean(document.getElementById('new-agent-wt-opt-new'))`, '10c-2 Repo B popover opened for new wt')
      await evalJson(`document.getElementById('new-agent-wt-opt-new').click()`)
      await waitFor(
        `document.getElementById('new-agent-dir-input')?.value === '/home/dev/projects/repo-b'`,
        '10c-2 New git worktree resolved to Repo B main checkout (never Repo A)',
      )
      await setGate({ name: 'worktrees', hold: false })
      await waitForFn(async () => (await getGates()).worktrees.pending === 0, '10c-2 worktrees gate drained')
    }
  }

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
  // 10.5. Round 3 regression suite (Items 1-6, all gated deterministically)
  // =========================================================================

  // R3-1a. Direct /t/sess-b while /api/sessions is still pending -> Alt+N -> Enter
  //        Must NOT lose terminal target or start on Host 1; waits for /api/sessions
  //        and launches on beta-host sess-b with BETA_DIR.
  await setState({
    lang: 'en',
    theme: 'light',
    agentCount: 5,
    preflightMode: 'ok',
    lostSessMode: 'none',
    host1RecentDirs: [CUR_CONVO_DIR, '/home/dev/projects/corral-api', LONG_DIR_PATH],
    host1StaleClaudeUnknown: false,
    plainShellHost3: false,
    extraSessionOnHost1: false,
    resetGates: true,
    clearRequests: true,
  })
  await setViewport(1440, 900, false, 'light')
  await setGate({ name: 'sessions', hold: true, resetArrivals: true })
  await evalJson(`(() => { window.__outgoing = true; try { window.dispatchEvent(new PageTransitionEvent('pagehide')); localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
  await cdp('Page.navigate', { url: `${baseUrl}/t/sess-b?_r=${++navSeq}` })
  await waitFor(`!window.__outgoing && location.pathname === '/t/sess-b' && Boolean(document.querySelector('.term-bar button'))`, 'R3-1a: /t/sess-b mounted while sessions gated')
  await waitForFn(async () => (await getGates()).sessions.arrivals >= 1, 'R3-1a: /api/sessions held at server gate')
  await focusTermBar('R3-1a: focus on terminal bar')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-1a: Alt+N from /t/sess-b while /api/sessions pending')
  const r3PendingState = await evalJson(`({
    path: location.pathname,
    loadingText: document.querySelector('.new-agent-session-static[aria-busy="true"]')?.textContent || '',
    submitDisabled: Boolean(document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled),
  })`)
  assert.ok(r3PendingState.path === '/' || r3PendingState.path === '/agents', `R3-1a: navigated to workbench (got ${r3PendingState.path})`)
  assert.ok(r3PendingState.loadingText.length > 0, `R3-1a: session field must show loading state while sessions pending (${JSON.stringify(r3PendingState)})`)
  assert.equal(r3PendingState.submitDisabled, true, 'R3-1a: Start button must be disabled while resolving terminal target')
  // Enter while /api/sessions is STILL held starts nothing, then or later: which host,
  // agent and folder it would be is not known yet. What was typed meanwhile stays.
  const setField = (sel, v) => evalJson(`(() => {
    const el = document.querySelector(${JSON.stringify(sel)});
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, ${JSON.stringify(v)});
    el.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await setField('#new-agent-dir-input', '/tmp')
  await setField('#new-agent-dir-input', '~/')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  await setGate({ name: 'sessions', hold: false })
  await waitFor(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === false`, 'R3-1a: Start enabled once /api/sessions resolved')
  await new Promise((res) => setTimeout(res, 600))
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-1a: an Enter pressed while loading starts nothing later')
  assert.equal(await evalJson(`document.getElementById('new-agent-dir-input').value`), '~/', 'R3-1a: a folder typed while loading is kept, "~/" too')
  await setField('#new-agent-dir-input', BETA_DIR)
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  await waitForFn(
    async () => (await getRequests()).filter((r) => r.kind === 'start-agent').length === 1,
    'R3-1a: Enter starts it once the list is there',
  )
  const r3Launch = (await getRequests()).filter((r) => r.kind === 'start-agent')[0]
  assert.equal(r3Launch.sid, 'sess-b', `R3-1a: must start on sess-b (Host B), NOT Host A (${JSON.stringify(r3Launch)})`)
  assert.equal(r3Launch.body.dir, BETA_DIR, `R3-1a: must use Host B dir (${JSON.stringify(r3Launch)})`)

  // R3-1b. Plain shell on Host 3 (no herdr/tmux, cannot create) while Host 1 HAS running herdr sessions:
  //        Alt+N must NOT silently switch to Host 1; shows hostNoSession error and disables Start;
  //        user can still manually pick Host 1's session in the Session dropdown.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    plainShellHost3: true,
    route: '/t/sess-plain3',
  })
  await waitFor(`Boolean(document.querySelector('.term-bar button'))`, 'R3-1b: /t/sess-plain3 mounted')
  await focusTermBar('focus on terminal bar outside .xterm')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-1b: Alt+N from plain shell on Host 3')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && Boolean(document.getElementById('new-agent-session-select'))`,
    'R3-1b: shows hostNoSession alert and keeps session picker open',
  )
  const r3PlainState = await evalJson(`({
    sessionBtn: document.getElementById('new-agent-session-select')?.textContent || '',
    errText: document.querySelector('.new-agent-field-err')?.textContent || '',
    submitDisabled: Boolean(document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled),
  })`)
  assert.ok(r3PlainState.errText.includes('plain-only'), `R3-1b: error must mention plain-only host (${JSON.stringify(r3PlainState)})`)
  assert.equal(r3PlainState.sessionBtn.includes('host-a'), false, `R3-1b: must NOT auto-select Host 1 (${JSON.stringify(r3PlainState)})`)
  assert.equal(r3PlainState.submitDisabled, true, 'R3-1b: Start must be disabled when terminal host cannot create mux')
  // Pressing Enter on card & Ctrl+Enter must send zero requests
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-1b: Enter must not launch on another host')
  // User can manually pick Host 1 Main from the session dropdown
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('Main')`, 'R3-1b: session listbox Main option')
  await waitFor(
    `!document.querySelector('.new-agent-field-err') && !document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled`,
    'R3-1b: manually picking another host clears error and enables Start',
  )
  await closeDialogViaEsc('R3-1b')

  // R3-1c. The terminal's host is reconnecting: say so, keep no Enter for it (it may come
  //        back minutes later), and still let another host's session be picked.
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, betaReconnecting: true, route: '/t/sess-b' })
  await waitFor(`Boolean(document.querySelector('.term-bar button'))`, 'R3-1c: /t/sess-b mounted')
  await focusTermBar('focus on terminal bar outside .xterm')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-1c: Alt+N from a reconnecting terminal')
  await waitFor(
    `/beta-host.*reconnecting/.test(document.querySelector('.new-agent-dialog, .new-agent-draft-pane')?.textContent || '') && Boolean(document.getElementById('new-agent-session-select'))`,
    'R3-1c: says the host is reconnecting and keeps the session picker',
  )
  if (shotsDirArg) await shot('en-light-1440-reconnecting')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  const r3Reconn = await evalJson(`({
    submit: document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').textContent,
    disabled: document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled,
  })`)
  assert.equal(r3Reconn.disabled, true, 'R3-1c: Start stays disabled while the host is away')
  assert.ok(!/starting/i.test(r3Reconn.submit), `R3-1c: Enter must not be kept for a host that is away (${JSON.stringify(r3Reconn)})`)
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('Main')`, 'R3-1c: other sessions offered')
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`, 'R3-1c: picking another session enables Start')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-1c: nothing was started')
  await closeDialogViaEsc('R3-1c')

  // R3-1d. The terminal's session is gone from the list: no other host's session is put in
  //        its place; the user picks one.
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/t/sess-closed' })
  await waitFor(`Boolean(document.querySelector('.rail button, .rail a, .term-bar button'))`, 'R3-1d: page mounted')
  await evalJson(`document.activeElement?.blur()`)
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitFor(`/disconnected or closed/.test(document.querySelector('.new-agent-dialog .new-agent-field-err, .new-agent-draft-pane .new-agent-field-err')?.textContent || '')`, 'R3-1d: says the session is gone')
  assert.equal(await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`), true, 'R3-1d: Start waits for a pick')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13, modifiers: 2 })
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-1d: nothing started elsewhere')
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('Main')`, 'R3-1d: sessions offered')
  await waitFor(`!document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').disabled`, 'R3-1d: a pick enables Start')
  await closeDialogViaEsc('R3-1d')

  // R3-2a. Stale /api/hosts (claude unknown, codex installed) + /agent-models returning
  //        while waiting for preflight must NOT cancel or overwrite frozen Claude start.
  // Hold /api/hosts before navigating so the page's background host fetch does not
  // pre-populate the cached hosts list with claude=unknown before the dialog opens.
  await setState({ resetGates: true })
  await setGate({ name: 'hosts', hold: true, resetArrivals: true })
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    host1StaleClaudeUnknown: true,
    preflightMode: 'ok',
    resetGates: false,
  })
  await setGate({ name: 'models', hold: true, resetArrivals: true })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-2a: dialog opened with hosts/models/launchInfo gated')
  await waitFor(
    `(document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent?.includes('Claude')`,
    'R3-2a: initial card/harness is Claude Code',
  )
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'R3-2a: Start entered busy preflight wait',
  )
  await waitForFn(
    async () => {
      const g = await getGates()
      return g.hosts.arrivals >= 1 && g.models.arrivals >= 1 && g.launchInfo.arrivals >= 1
    },
    'R3-2a: hosts, models, and launchInfo all held at server gates',
  )
  // Release stale /api/hosts (claude=unknown, codex=installed) AND /agent-models while launchInfo is still held!
  await setGate({ name: 'hosts', hold: false })
  await setGate({ name: 'models', hold: false })
  await waitForFn(
    async () => {
      const g = await getGates()
      return g.hosts.pending === 0 && g.models.pending === 0
    },
    'R3-2a: hosts and models drained while launchInfo still held',
  )
  // Give React a frame to process hosts + models responses
  await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
  const r3Mid2a = await evalJson(`({
    checked: (document.querySelector('.new-agent-kinds [role="radio"][aria-checked="true"]') ?? document.querySelector('#new-agent-model-select .new-agent-hm-harness'))?.textContent || '',
    busy: document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy'),
  })`)
  assert.ok(r3Mid2a.checked.includes('Claude'), `R3-2a: background stale hosts must NOT flip frozen Claude selection (${JSON.stringify(r3Mid2a)})`)
  assert.equal(r3Mid2a.busy, 'true', `R3-2a: background stale hosts/models must NOT cancel waitingPreflight (${JSON.stringify(r3Mid2a)})`)
  // Release live preflight (confirms Claude is installed) -> Claude launches!
  await setGate({ name: 'launchInfo', hold: false })
  await waitForFn(
    async () => (await getRequests()).filter((r) => r.kind === 'start-agent').length === 1,
    'R3-2a: frozen Claude start completed after preflight released',
  )
  assert.equal(
    (await getRequests()).filter((r) => r.kind === 'start-agent')[0].body.kind,
    'claude',
    'R3-2a: launched agent must be frozen claude',
  )

  // R3-2b. Session list refresh changing helper session while creating a new session
  //        during preflight wait must NOT cancel the pending start.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-2b: dialog opened for new-session helper refresh')
  // Wait for initial hosts so "New herdr session" option is available
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await waitForOption('[role="listbox"] [role="option"]', `el.textContent.includes('New herdr')`, 'R3-2b: New herdr session option available')
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await evalJson(`(() => {
    const opts = [...document.querySelectorAll('[role="listbox"] [role="option"]')];
    const opt = opts.find((el) => el.textContent.includes('New herdr'));
    if (!opt) throw new Error('R3-2b: New herdr option not found in ' + JSON.stringify(opts.map((o) => o.textContent.trim())));
    opt.click();
  })()`)
  await waitFor(`Boolean(document.getElementById('new-agent-new-session-name'))`, 'R3-2b: new session name input rendered')
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-new-session-name');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(inp, 'keep-me');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'R3-2b: waitingPreflight active for new session',
  )
  await waitForFn(async () => (await getGates()).launchInfo.arrivals >= 1, 'R3-2b: launchInfo held at gate')
  // Trigger an immediate sessions refresh via visibilitychange that inserts sess-a0 ahead of sess-a1 (changing hostHelperSess!)
  await setState({ extraSessionOnHost1: true })
  await setGate({ name: 'sessions', hold: false, resetArrivals: true })
  await evalJson(`document.dispatchEvent(new Event('visibilitychange'))`)
  await waitForFn(async () => (await getGates()).sessions.arrivals >= 1, 'R3-2b: /api/sessions refreshed with sess-a0')
  await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-2b: preflight still waiting (not timed out)')
  assert.equal(
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy')`),
    'true',
    'R3-2b: background session list refresh changing helper session must NOT cancel waitingPreflight',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitForFn(
    async () => (await getRequests()).filter((r) => r.kind === 'start-agent').length === 1,
    'R3-2b: new session creation and agent start completed after launchInfo release',
  )
  const r3bCreates = (await getRequests()).filter((r) => r.kind === 'create-session')
  assert.equal(r3bCreates.length, 1, 'R3-2b: created one new herdr session')
  assert.equal(r3bCreates[0].body.open?.name, 'keep-me', 'R3-2b: created session used frozen name keep-me')

  // R3-2c. Preflight confirms frozen Claude is missing while Codex is installed:
  //        must NOT launch and MUST display a field error under Agent explaining why.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    preflightMode: 'missing_agent',
  })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-2c: dialog opened for missing_agent preflight stop')
  await submitViaKeyboard()
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'R3-2c: Start waiting for preflight',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') !== 'true'`,
    'R3-2c: wait settled after missing_agent preflight',
  )
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err'))`,
    'R3-2c: field error shown when frozen agent is confirmed missing by preflight',
  )
  const r3cErr = await evalJson(`document.querySelector('.new-agent-field-err')?.textContent || ''`)
  assert.ok(r3cErr.includes('Claude'), `R3-2c: field error must name blocked Claude agent (${r3cErr})`)
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-2c: zero start-agent requests when frozen kind missing')
  await closeDialogViaEsc('R3-2c')

  // R3-3. Editing newSessionName AND every launch-request editable field during waitingPreflight
  //       cancels the pending start immediately so stale values are never sent.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
  })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-3: dialog opened for newSessionName edit cancel')
  await evalJson(`document.getElementById('new-agent-session-select').click()`)
  await waitForOption('[role="listbox"] [role="option"]', `el.textContent.includes('New herdr')`, 'R3-3: New herdr option')
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await evalJson(`(() => {
    const opts = [...document.querySelectorAll('[role="listbox"] [role="option"]')];
    const opt = opts.find((el) => el.textContent.includes('New herdr'));
    if (!opt) throw new Error('R3-3: New herdr option not found in ' + JSON.stringify(opts.map((o) => o.textContent.trim())));
    opt.click();
  })()`)
  await waitFor(`Boolean(document.getElementById('new-agent-new-session-name'))`, 'R3-3: new session name input ready')
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-new-session-name');
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'old');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'R3-3: waitingPreflight active with newSessionName=old',
  )
  // Edit newSessionName from "old" to "new" while waiting -> must cancel!
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-new-session-name');
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'new');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') !== 'true'`,
    'R3-3: editing newSessionName cancelled waitingPreflight immediately',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitForFn(async () => (await getGates()).launchInfo.pending === 0, 'R3-3: launchInfo drained after newSessionName cancel')
  await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
  assert.equal((await getRequests()).filter((r) => r.kind === 'create-session').length, 0, 'R3-3: cancelled start must not create session with old name')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-3: cancelled start must not start agent')
  // Now submit with "new" -> must send name "new"!
  await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
  await waitForFn(async () => (await getRequests()).filter((r) => r.kind === 'start-agent').length === 1, 'R3-3: second submit launches with new name')
  assert.equal((await getRequests()).filter((r) => r.kind === 'create-session')[0].body.open?.name, 'new', 'R3-3: created session must use updated name "new"')

  // Exhaustive per-field cancellation check across all editable launch-request fields:
  const editableCancelFields = [
    {
      name: 'dir',
      edit: async () => {
        await evalJson(`(() => {
          const inp = document.getElementById('new-agent-dir-input');
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, '${CUR_CONVO_DIR}/edit');
          inp.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
      },
    },
    {
      name: 'kind',
      edit: async () => {
        await selectHarnessByIdx(1)
      },
    },
    {
      name: 'model',
      edit: async () => {
        await evalJson(`document.getElementById('new-agent-model-select').click()`)
        if (await isDraftPaneOpen()) {
          await pickOption('.new-agent-hm-model-row', `el.textContent.includes('Opus 5.5')`, 'R3-3 HM picker Opus 5.5')
        } else {
          await pickOption('.listbox-select-pop [role="option"]', `/other model|输入其他模型/i.test(el.textContent || '')`, 'R3-3 model listbox other model')
        }
      },
    },
    {
      name: 'customModel',
      setup: async () => {
        if (await isDraftPaneOpen()) {
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await waitFor(`Boolean(document.querySelector('.new-agent-hm-custom-btn'))`, 'R3-3 HM custom btn')
          await evalJson(`document.querySelector('.new-agent-hm-custom-btn').click()`)
          await waitFor(`Boolean(document.querySelector('.new-agent-model-custom'))`, 'R3-3 HM custom input')
          await evalJson(`(() => {
            const inp = document.querySelector('.new-agent-model-custom');
            Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'init-model');
            inp.dispatchEvent(new Event('input', { bubbles: true }));
          })()`)
          await evalJson(`document.querySelector('.new-agent-hm-custom-acts .btn-primary').click()`)
          await waitFor(`!document.querySelector('.new-agent-hm-pop')`, 'R3-3 HM custom committed')
        } else {
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await pickOption('.listbox-select-pop [role="option"]', `/other model|输入其他模型/i.test(el.textContent || '')`, 'R3-3 customModel setup listbox other model')
          await waitFor(`Boolean(document.querySelector('.new-agent-model-custom'))`, 'R3-3 customModel input')
        }
      },
      edit: async () => {
        if (await isDraftPaneOpen()) {
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await waitFor(`Boolean(document.querySelector('.new-agent-model-custom'))`, 'R3-3 HM custom input re-opened')
          await evalJson(`(() => {
            const inp = document.querySelector('.new-agent-model-custom');
            Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'my-model');
            inp.dispatchEvent(new Event('input', { bubbles: true }));
          })()`)
          await evalJson(`document.querySelector('.new-agent-hm-custom-acts .btn-primary').click()`)
        } else {
          await evalJson(`(() => {
            const inp = document.querySelector('.new-agent-model-custom');
            Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'my-model');
            inp.dispatchEvent(new Event('input', { bubbles: true }));
          })()`)
        }
      },
    },
    {
      name: 'label',
      setup: async () => {
        await evalJson(`document.querySelector('.new-agent-more-toggle')?.click()`)
        await waitFor(`Boolean(document.getElementById('new-agent-label-input')) && (!document.getElementById('new-agent-more-panel') || !document.getElementById('new-agent-more-panel').hidden)`, 'R3-3 label input ready')
      },
      edit: async () => {
        await evalJson(`(() => {
          const inp = document.getElementById('new-agent-label-input');
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'custom-lbl');
          inp.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
      },
    },
    {
      name: 'worktree',
      setup: async () => {
        const hasInline = await evalJson(`Boolean(document.getElementById('new-agent-worktree-trigger'))`)
        if (hasInline) {
          await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
          await waitFor(`Boolean(document.getElementById('new-agent-wt-opt-new'))`, 'R3-3 worktree inline option ready')
        } else {
          await evalJson(`document.querySelector('.new-agent-more-toggle')?.click()`)
          await waitFor(`Boolean(document.getElementById('new-agent-worktree-check')) && (!document.getElementById('new-agent-more-panel') || !document.getElementById('new-agent-more-panel').hidden)`, 'R3-3 worktree checkbox ready')
        }
      },
      edit: async () => {
        const hasInlineOpt = await evalJson(`Boolean(document.getElementById('new-agent-wt-opt-new'))`)
        if (hasInlineOpt) {
          await evalJson(`document.getElementById('new-agent-wt-opt-new').click()`)
        } else {
          await evalJson(`document.getElementById('new-agent-worktree-check').click()`)
        }
      },
    },
    {
      name: 'worktreeBranch',
      setup: async () => {
        const hasInline = await evalJson(`Boolean(document.getElementById('new-agent-worktree-trigger'))`)
        if (hasInline) {
          await evalJson(`document.getElementById('new-agent-worktree-trigger').click()`)
          await waitFor(`Boolean(document.getElementById('new-agent-wt-opt-new'))`, 'R3-3 worktree inline option ready for branch')
          await evalJson(`document.getElementById('new-agent-wt-opt-new').click()`)
          await waitFor(`Boolean(document.getElementById('new-agent-wt-branch-input'))`, 'R3-3 inline worktreeBranch input ready')
        } else {
          await evalJson(`document.querySelector('.new-agent-more-toggle')?.click()`)
          await waitFor(`Boolean(document.getElementById('new-agent-worktree-check')) && (!document.getElementById('new-agent-more-panel') || !document.getElementById('new-agent-more-panel').hidden)`, 'R3-3 worktree checkbox ready for branch')
          await evalJson(`document.getElementById('new-agent-worktree-check').click()`)
          await waitFor(`Boolean(document.querySelector('.new-agent-wt-branch input'))`, 'R3-3 worktreeBranch input ready')
        }
      },
      edit: async () => {
        await evalJson(`(() => {
          const inp = document.getElementById('new-agent-wt-branch-input') || document.querySelector('.new-agent-wt-branch input');
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'feat/x');
          inp.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
      },
    },
    {
      name: 'first',
      setup: async () => {
        if (!(await evalJson(`Boolean(document.getElementById('new-agent-first-input'))`))) {
          await evalJson(`document.querySelector('.new-agent-more-toggle')?.click()`)
        }
        await waitFor(`Boolean(document.getElementById('new-agent-first-input'))`, 'R3-3 first textarea ready')
      },
      edit: async () => {
        await evalJson(`(() => {
          const ta = document.getElementById('new-agent-first-input');
          Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(ta, 'hello');
          ta.dispatchEvent(new Event('input', { bubbles: true }));
        })()`)
      },
    },
    {
      name: 'session',
      edit: async () => {
        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('Main')`, 'R3-3 session listbox Main')
      },
    },
    {
      name: 'newSessionHost',
      setup: async () => {
        await evalJson(`document.getElementById('new-agent-session-select').click()`)
        await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('New herdr')`, 'R3-3 New herdr for host test')
        await waitFor(`Boolean(document.getElementById('new-agent-new-host-select'))`, 'R3-3 new host select ready')
      },
      edit: async () => {
        await evalJson(`document.getElementById('new-agent-new-host-select').click()`)
        await pickOption('[role="listbox"] [role="option"]', `el.textContent.includes('beta-host')`, 'R3-3 new host listbox beta-host')
      },
    },
    {
      name: 'tab',
      edit: async () => {
        await switchToHistoryTab()
      },
    },
  ]
  for (const fieldCase of editableCancelFields) {
    await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false })
    await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
    await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
    await waitForDialogOpen(`R3-3 cancel field=${fieldCase.name}`)
    if (fieldCase.setup) await fieldCase.setup()
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(
      `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
      `R3-3 field=${fieldCase.name}: waitingPreflight active`,
    )
    await fieldCase.edit()
    await waitFor(
      `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') !== 'true'`,
      `R3-3 field=${fieldCase.name}: editing field cancelled waitingPreflight`,
    )
    await setGate({ name: 'launchInfo', hold: false })
    await waitForFn(async () => (await getGates()).launchInfo.pending === 0, `R3-3 field=${fieldCase.name}: gate drained`)
    await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
    assert.equal(
      (await getRequests()).filter((r) => r.kind === 'start-agent' || r.kind === 'create-session').length,
      0,
      `R3-3 field=${fieldCase.name}: editing field during preflight wait must send zero create/start requests`,
    )
  }

  // R3-4. Rapidly editing dir A -> Ax -> A while A's preflight is in-flight, then pressing Start:
  //       Reused promise must apply not_found result to UI so field error is shown and Start is disabled.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    preflightMode: 'missing_dir',
  })
  await setGate({ name: 'launchInfo', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-4: dir A -> Ax -> A in-flight reuse')
  await waitForFn(async () => (await getGates()).launchInfo.arrivals === 1, 'R3-4: first launchInfo for dir A held at gate')
  // Rapidly mutate A -> Ax -> A synchronously before 180ms debounce fires
  await evalJson(`(() => {
    const inp = document.getElementById('new-agent-dir-input');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    const orig = inp.value;
    setter.call(inp, orig + 'x');
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    setter.call(inp, orig);
    inp.dispatchEvent(new Event('input', { bubbles: true }));
  })()`)
  assert.equal((await getGates()).launchInfo.arrivals, 1, 'R3-4: no second launchInfo sent for transient Ax')
  await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
  await waitFor(
    `document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.getAttribute('aria-busy') === 'true'`,
    'R3-4: Start entered waitingPreflight reusing in-flight promise for A',
  )
  await setGate({ name: 'launchInfo', hold: false })
  await waitFor(
    `Boolean(document.querySelector('.new-agent-field-err')) && document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]')?.disabled === true`,
    'R3-4: reused in-flight not_found must display field error and disable Start',
  )
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'R3-4: zero start-agent requests on not_found')
  await closeDialogViaEsc('R3-4')

  // R3-5a. Opened before the sessions are known, the folder is "~/" for now: it becomes the one this host's
  //        running agent works in once they are.
  await openAgentsPage({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false, route: '/agents' })
  await setGate({ name: 'sessions', hold: true, resetArrivals: true })
  await evalJson(`(() => { window.__outgoing = true; try { window.dispatchEvent(new PageTransitionEvent('pagehide')); localStorage.clear(); sessionStorage.clear(); } catch {} })()`)
  await cdp('Page.navigate', { url: `${baseUrl}/t/sess-b?_r=${++navSeq}` })
  await waitFor(`!window.__outgoing && location.pathname === '/t/sess-b' && Boolean(document.querySelector('.term-bar button'))`, 'R3-5a: /t/sess-b mounted while sessions gated')
  await waitForFn(async () => (await getGates()).sessions.arrivals >= 1, 'R3-5a: /api/sessions held at server gate')
  await focusTermBar('R3-5a: focus on terminal bar')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-5a: dialog open while sessions pending')
  assert.equal(await evalJson(`document.getElementById('new-agent-dir-input')?.value`), '~/', 'R3-5a: no folder is known yet')
  await setGate({ name: 'sessions', hold: false })
  await waitFor(`document.getElementById('new-agent-dir-input')?.value === ${JSON.stringify(BETA_DIR)}`, 'R3-5a: the folder of the running agent once the sessions are known')
  await closeDialogViaEsc('R3-5a')

  // R3-5. Legacy global corral.newAgentDirs must NOT become Host 2's default dir
  //       (Host 2 running agent dir BETA_DIR wins), while legacy dir remains at end of recent menu.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    route: '/t/sess-b',
    seedStorage: {
      'corral.u.1.newAgentDirs': JSON.stringify(['/srv/legacy-host-a-only']),
    },
  })
  await waitFor(`Boolean(document.querySelector('.term-bar button'))`, 'R3-5: /t/sess-b mounted')
  await focusTermBar('focus on terminal bar outside .xterm')
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-5: legacy global dir vs Host B default')
  // (The sessions may still be on their way when the dialog opens: see R3-5a.)
  await waitFor(`!['', '~/'].includes(document.getElementById('new-agent-dir-input')?.value ?? '')`, 'R3-5: default folder known')
  assert.equal(
    await evalJson(`document.getElementById('new-agent-dir-input')?.value`),
    BETA_DIR,
    'R3-5: Host B default dir must be its own running agent dir, NOT legacy global dir from Host A',
  )
  await evalJson(`document.querySelector('.new-agent-dir-recent').click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`, 'R3-5: recent dir menu opened')
  const r3RecentLabels = await evalJson(`[...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((el) => el.textContent.trim())`)
  assert.ok(r3RecentLabels[0].includes('beta-service'), `R3-5: Host B dir first in recent menu (${JSON.stringify(r3RecentLabels)})`)
  assert.ok(r3RecentLabels[r3RecentLabels.length - 1].includes('legacy-host-a-only'), `R3-5: legacy global dir at end of recent menu (${JSON.stringify(r3RecentLabels)})`)
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await closeDialogViaEsc('R3-5')

  // R3-6. When all agents are missing, pressing Enter on Re-check keeps focus on Re-check
  //       via aria-disabled (never disabled, never jumps to .access-tier-copy), deduplicates
  //       double-Enter during probe, and keeps focus on Re-check after probe completes.
  await openAgentsPage({
    lang: 'en',
    theme: 'light',
    width: 1440,
    height: 900,
    mobile: false,
    preflightMode: 'all_missing',
  })
  await setGate({ name: 'probe', hold: true, resetArrivals: true })
  await dispatchKey({ key: 'n', code: 'KeyN', keyCode: 78, modifiers: 1 })
  await waitForDialogOpen('R3-6: all_missing recheck focus retention')
  await waitFor(
    `Boolean(document.querySelector('.new-agent-none-box')) && Boolean(document.activeElement?.closest('.new-agent-none-box .new-agent-none-recheck, .new-agent-none-box .access-tier-acts'))`,
    'R3-6: initial focus on Re-check button inside none-box',
  )
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitForFn(async () => (await getGates()).probe.arrivals === 1, 'R3-6: probe request held at gate')
  const r3RecheckBusy = await evalJson(`(() => {
    const btn = document.querySelector('.new-agent-none-box .new-agent-none-recheck, .new-agent-none-box .access-tier-acts button');
    return {
      disabled: btn?.disabled,
      ariaDisabled: btn?.getAttribute('aria-disabled'),
      ariaBusy: btn?.getAttribute('aria-busy'),
      isFocused: document.activeElement === btn,
      isCopyFocused: Boolean(document.activeElement?.classList?.contains('access-tier-copy')),
      activeTag: document.activeElement?.tagName,
    };
  })()`)
  assert.equal(r3RecheckBusy.disabled, false, `R3-6: Re-check must NOT use disabled during probe (${JSON.stringify(r3RecheckBusy)})`)
  assert.equal(r3RecheckBusy.ariaDisabled, 'true', `R3-6: Re-check must set aria-disabled=true during probe (${JSON.stringify(r3RecheckBusy)})`)
  assert.equal(r3RecheckBusy.isFocused, true, `R3-6: focus must stay on Re-check during probe (${JSON.stringify(r3RecheckBusy)})`)
  assert.equal(r3RecheckBusy.isCopyFocused, false, 'R3-6: focus must NEVER jump to copy-command button')
  // Pressing Enter a second time while probe is in-flight must NOT fire a duplicate probe
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await evalJson(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`)
  assert.equal((await getGates()).probe.arrivals, 1, 'R3-6: second Enter during probe must be deduplicated')
  await setGate({ name: 'probe', hold: false })
  await waitFor(
    `document.querySelector('.new-agent-none-box .new-agent-none-recheck, .new-agent-none-box .access-tier-acts button')?.getAttribute('aria-disabled') !== 'true'`,
    'R3-6: probe completed and aria-disabled cleared',
  )
  const r3RecheckAfter = await evalJson(`(() => {
    const btn = document.querySelector('.new-agent-none-box .new-agent-none-recheck, .new-agent-none-box .access-tier-acts button');
    return {
      isFocused: document.activeElement === btn,
      isCopyFocused: Boolean(document.activeElement?.classList?.contains('access-tier-copy')),
    };
  })()`)
  assert.equal(r3RecheckAfter.isFocused, true, `R3-6: focus must remain on Re-check after probe completes (${JSON.stringify(r3RecheckAfter)})`)
  assert.equal(r3RecheckAfter.isCopyFocused, false, 'R3-6: focus must NOT move to copy button after probe')
  await closeDialogViaEsc('R3-6')

  // =========================================================================
  // 11. Geometry matrix: 390 / 820 / 1440 x zh-CN / en x light / dark x 5 / 4 / 3
  // =========================================================================
  const checkDialogGeometry = async ({ width, lang, theme, agentCount, mobile }) => {
    const tag = `${width} ${lang} ${theme} agents=${agentCount}`
    const m = await evalJson(`(() => {
      const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
      if (!dlg) throw new Error('dialog missing');
      const isDraft = dlg.classList.contains('new-agent-draft-pane') || dlg.classList.contains('is-composer-sheet');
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
      const installedCountAttr = dlg.querySelector('#new-agent-model-select')?.getAttribute('data-installed-count') || null;

      // Check every visible text-bearing element inside the dialog for truncation (excluding dir box)
      const dirBox = dlg.querySelector('.new-agent-dir-box, .new-agent-draft-folder-chip');
      if (!dirBox) throw new Error('missing .new-agent-dir-box / .new-agent-draft-folder-chip');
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
      const dirOverlap = isDraft
        ? browseRect.right > dirFieldRect.left + 1 || dirFieldRect.right > recentRect.left + 1
        : dirFieldRect.right > Math.min(recentRect.left, browseRect.left) + 1 || recentRect.right > browseRect.left + 1;
      const tailMinLeft = isDraft ? Math.max(dirDisplayWrap.getBoundingClientRect().left, browseRect.right) : dirDisplayWrap.getBoundingClientRect().left;
      const tailMaxRight = isDraft ? Math.min(dirDisplayWrap.getBoundingClientRect().right, recentRect.left) : Math.min(dirDisplayWrap.getBoundingClientRect().right, Math.min(recentRect.left, browseRect.left));

      // Verify via Range.getClientRects() that the trailing '/terminal' segment of the long path
      // is genuinely visible inside .new-agent-dir-display and strictly between/left of the inline buttons!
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
            r.left >= tailMinLeft - 1 &&
            r.right <= tailMaxRight + 1 &&
            r.top >= dispRect.top - 1 &&
            r.bottom <= dispRect.bottom + 1,
        );

      // Check touch targets (>= 44px effective hit height including ::after expander)
      // Fail immediately if any expected selector finds nothing!
      const requiredSelectors = isDraft
        ? [
            '#new-agent-session-select',
            '#new-agent-history-btn',
            '.new-agent-draft-folder-chip',
            '#new-agent-worktree-trigger',
            '.new-agent-dir-recent',
            '.new-agent-dir-browse',
            '#new-agent-model-select',
            '.new-agent-draft-more-btn',
            '.dialog-actions > button',
          ]
        : [
            '.seg [role="tab"]',
            '#new-agent-session-select',
            '.new-agent-dir-box',
            '.new-agent-label-link',
            '.new-agent-dir-recent',
            '.new-agent-dir-browse',
            '.new-agent-kinds [role="radio"]',
            '#new-agent-model-select',
            '#new-agent-effort-select',
            '.new-agent-more-toggle',
            '.dialog-actions > button',
          ];
      const modelTrigRect = dlg.querySelector('#new-agent-model-select')?.getBoundingClientRect();
      const effortTrigRect = dlg.querySelector('#new-agent-effort-select')?.getBoundingClientRect();
      const modelEffortAligned = isDraft
        ? Boolean(modelTrigRect && modelTrigRect.height >= 28)
        : Boolean(
            modelTrigRect &&
              effortTrigRect &&
              Math.abs(modelTrigRect.height - effortTrigRect.height) <= 1.5 &&
              Math.abs(modelTrigRect.top - effortTrigRect.top) <= 1.5 &&
              effortTrigRect.left > modelTrigRect.right,
          );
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
        isDraft,
        installedCountAttr,
        dlgW: Math.round(dlgRect.width),
        cardRects,
        rowCounts,
        textOverflows,
        dirOverlap,
        tailVisibleInBox,
        tailRects: tailRects.map((r) => ({ l: Math.round(r.left), r: Math.round(r.right) })),
        dispBounds: { l: Math.round(dispRect.left), r: Math.round(dispRect.right), minL: Math.round(tailMinLeft), maxR: Math.round(tailMaxRight) },
        dirDisplayText: rawText,
        touchIssues,
        modelEffortAligned,
        modelTrigRect: modelTrigRect ? { t: Math.round(modelTrigRect.top), h: Math.round(modelTrigRect.height), r: Math.round(modelTrigRect.right) } : null,
        effortTrigRect: effortTrigRect ? { t: Math.round(effortTrigRect.top), h: Math.round(effortTrigRect.height), l: Math.round(effortTrigRect.left) } : null,
        activeTag,
        activeRole,
        docOverflow,
        dlgOverflow,
      };
    })()`)

    if (m.isDraft) {
      assert.equal(m.installedCountAttr, String(agentCount), `[${tag}] expected data-installed-count=${agentCount}, got ${m.installedCountAttr}`)
    } else {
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

    // Model & Effort triggers sit side-by-side on the same row with equal height
    assert.equal(
      m.modelEffortAligned,
      true,
      `[${tag}] model & effort triggers must be on the same row and equal height (model=${JSON.stringify(m.modelTrigRect)} effort=${JSON.stringify(m.effortTrigRect)})`,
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
            host1RecentDirs: [LONG_DIR_PATH, CUR_CONVO_DIR, '/home/dev/projects/corral-api'],
          })
          await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
          await waitForDialogOpen(`geometry ${vp.width} ${lang} ${theme} ${agentCount}`)
          await waitFor(
            `document.querySelector('.new-agent-model-trigger')?.textContent?.includes('Sonnet 5.5')`,
            `geometry model loaded ${vp.width} ${lang} ${theme} ${agentCount}`,
          )
          await checkDialogGeometry({ width: vp.width, lang, theme, agentCount, mobile: vp.mobile })
          // Check both Model and Effort menus fit completely inside the visible viewport.
          if (agentCount === 5) {
            const hasStandaloneEffort = await evalJson(`Boolean(document.getElementById('new-agent-effort-select'))`)
            const trigIds = hasStandaloneEffort ? ['new-agent-model-select', 'new-agent-effort-select'] : ['new-agent-model-select']
            for (const trigId of trigIds) {
              await evalJson(`document.getElementById('${trigId}').click()`)
              await waitFor(
                `(() => {
                  const el = document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet');
                  if (!el) return false;
                  const opts = [...el.querySelectorAll('.new-agent-hm-model-row, [role="option"]')];
                  if (${JSON.stringify(trigId)} === 'new-agent-model-select') {
                    if (!opts.some((o) => o.textContent.includes('Opus 5.5'))) return false;
                  } else if (opts.length === 0) {
                    return false;
                  }
                  const anims = el.getAnimations ? el.getAnimations() : [];
                  return anims.every((a) => a.playState !== 'running');
                })()`,
                `open ${trigId} at ${vp.width} ${lang} ${theme}`,
              )
              const popCheck = await evalJson(`(() => {
                const el = document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet');
                if (!el) return null;
                const r = el.getBoundingClientRect();
                const vw = window.innerWidth;
                const vh = window.innerHeight;
                const opts = [...el.querySelectorAll('.new-agent-hm-model-row, [role="option"]')];
                const minRowH = opts.length ? Math.min(...opts.map((o) => o.getBoundingClientRect().height)) : 0;
                return {
                  inView: r.left >= -1 && r.top >= -1 && r.right <= vw + 1 && r.bottom <= vh + 1,
                  r: { l: Math.round(r.left), t: Math.round(r.top), r: Math.round(r.right), b: Math.round(r.bottom) },
                  vw,
                  vh,
                  optCount: opts.length,
                  minRowH: Math.round(minRowH),
                };
              })()`)
              assert.ok(popCheck && popCheck.optCount > 0, `[${vp.width} ${lang} ${theme}] ${trigId} must have options`)
              assert.equal(
                popCheck.inView,
                true,
                `[${vp.width} ${lang} ${theme}] ${trigId} menu must stay inside viewport (${JSON.stringify(popCheck)})`,
              )
              if (vp.width <= 520) {
                assert.ok(popCheck.minRowH >= 44, `[${vp.width} ${lang} ${theme}] ${trigId} phone row height ${popCheck.minRowH} must be >= 44`)
              }
              await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
              await waitFor(
                `!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet')`,
                `close ${trigId} at ${vp.width} ${lang} ${theme}`,
              )
            }
          }
        }
      }
    }
  }

  // =========================================================================
  // 11b. All 5 agents model + effort pickers, icons, grouping, pi absence,
  //      and exact launch POST request bodies
  // =========================================================================
  {
    await openAgentsPage({ lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false, agentCount: 5 })
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('5-agent model & effort audit')

    // History tab Agent dropdown has 5 agents and NO pi
    await switchToHistoryTab()
    await waitFor(`document.querySelectorAll('.hist-dd').length >= 1`, 'history filter dropdowns')
    await evalJson(`document.querySelectorAll('.hist-dd')[0].click()`)
    await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 6`, 'history agent options')
    const resumeAgents = await evalJson(`[...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map((el) => el.textContent.trim().toLowerCase())`)
    assert.ok(!resumeAgents.some((x) => x === 'pi'), `pi must not appear in history agent dropdown: ${JSON.stringify(resumeAgents)}`)
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await switchToNewTab()
    await waitFor(`Boolean(document.getElementById('new-agent-model-select'))`, 'back on new tab')

    const isDraftAudit = await isDraftPaneOpen()
    const modelRowSel = isDraftAudit ? '.new-agent-hm-model-row' : '.listbox-select-pop [role="option"]'
    const pickAgent = async (idx) => {
      await selectHarnessByIdx(idx)
    }
    const openModelMenu = async (expectedPredicateExpr = 'true', label = 'model menu opened') => {
      await evalJson(`document.getElementById('new-agent-model-select').click()`)
      await waitForOption(modelRowSel, expectedPredicateExpr, label)
    }
    const closePop = async () => {
      if (await evalJson(`Boolean(document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet'))`)) {
        await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
        await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet')`, 'menu closed')
      }
    }
    const auditModelIcons = async (agentName) => {
      const rows = await evalJson(`[...document.querySelectorAll(${JSON.stringify(modelRowSel)})].map((el) => {
        const ic = el.querySelector('.convo-model-ic, .new-agent-hm-sparkles');
        const svg = ic?.tagName?.toLowerCase() === 'svg' ? ic : ic?.querySelector('svg');
        return {
          text: el.textContent.trim(),
          family: ic?.getAttribute('data-model-family') || null,
          hasIcon: Boolean(ic && svg),
        };
      })`)
      assert.ok(rows.length >= 2, `${agentName}: expected model rows`)
      for (const r of rows) {
        assert.equal(r.hasIcon, true, `${agentName}: row "${r.text}" must render an icon`)
      }
      return rows
    }

    const pickEffort = async (labelText, desc) => {
      if (isDraftAudit) {
        await evalJson(`document.getElementById('new-agent-model-select').click()`)
        await waitForOption('.new-agent-hm-effort-row [role="radio"]', `el.textContent.trim() === ${JSON.stringify(labelText)}`, desc)
        await pickOption('.new-agent-hm-effort-row [role="radio"]', `el.textContent.trim() === ${JSON.stringify(labelText)}`, desc)
        await closePop()
      } else {
        await evalJson(`document.getElementById('new-agent-effort-select').click()`)
        await pickOption('.listbox-select-pop [role="option"]', `el.textContent.trim() === ${JSON.stringify(labelText)}`, desc)
      }
    }

    // 1) Claude: Claude icon on all Claude rows, Haiku disables effort, submit Opus + Max -> { model: 'opus', effort: 'max' }
    await pickAgent(0)
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('Sonnet 5.5')`, 'claude host default resolved to Sonnet 5.5')
    await openModelMenu(`el.textContent.includes('Haiku 4.5')`, 'claude model menu loaded')
    const claudeRows = await auditModelIcons('claude')
    assert.ok(claudeRows.some((r) => r.text.includes('Opus 5.5') && r.family === 'claude'), 'Claude Opus must use Claude icon')
    // Select Haiku 4.5 (explicitly empty efforts: []) -> effort disabled
    await pickOption(modelRowSel, `el.textContent.includes('Haiku 4.5')`, 'claude pick Haiku 4.5')
    await waitFor(
      isDraftAudit
        ? `document.getElementById('new-agent-model-select')?.getAttribute('data-effort-disabled') === '1'`
        : `document.getElementById('new-agent-effort-select').disabled === true`,
      'Haiku disables effort',
    )
    // Select Opus 5.5 + Max -> submit
    await openModelMenu(`el.textContent.includes('Opus 5.5')`, 'claude model menu for Opus 5.5')
    await pickOption(modelRowSel, `el.textContent.includes('Opus 5.5') && !el.textContent.includes('1M')`, 'claude pick Opus 5.5')
    await waitFor(
      isDraftAudit
        ? `document.getElementById('new-agent-model-select')?.getAttribute('data-effort-disabled') === '0'`
        : `document.getElementById('new-agent-effort-select').disabled === false`,
      'Opus enables effort',
    )
    await pickEffort('最高', 'claude effort menu 最高')
    await setState({ clearRequests: true })
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'claude dialog closed after submit')
    await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'claude submitted')
    const claudeReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
    assert.equal(claudeReq.kind, 'claude')
    assert.equal(claudeReq.model, 'opus')
    assert.equal(claudeReq.effort, 'max')

    // 2) Codex: 9 models, Ultra & Persistent capitalized, host config + Ultra -> { effort: 'ultra' } (no model!)
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('codex audit')
    await pickAgent(1)
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('GPT-6.3-Astra')`, 'codex loaded')
    await openModelMenu(`el.textContent.includes('GPT-6.2-Sol')`, 'codex model menu loaded')
    const codexRows = await auditModelIcons('codex')
    assert.equal(codexRows.length, 9 + (isDraftAudit ? 1 : 2), `Codex expected 9 models + default${isDraftAudit ? '' : ' + custom'}, got ${codexRows.length}`)
    if (isDraftAudit) {
      await waitForOption('.new-agent-hm-effort-row [role="radio"]', `el.textContent.trim() === 'Ultra'`, 'codex effort seg opened')
      const codexEffLabels = await evalJson(`[...document.querySelectorAll('.new-agent-hm-effort-row [role="radio"]')].map((el) => el.textContent.trim())`)
      assert.ok(codexEffLabels.includes('Ultra') && codexEffLabels.includes('Persistent'), `Codex unknown levels must be capitalized: ${JSON.stringify(codexEffLabels)}`)
      await pickOption('.new-agent-hm-effort-row [role="radio"]', `el.textContent.trim() === 'Ultra'`, 'codex pick effort Ultra')
      await closePop()
    } else {
      await closePop()
      await evalJson(`document.getElementById('new-agent-effort-select').click()`)
      await waitForOption('.listbox-select-pop [role="option"]', `el.textContent.trim() === 'Ultra'`, 'codex effort menu opened')
      const codexEffLabels = await evalJson(`[...document.querySelectorAll('.listbox-select-pop [role="option"]')].map((el) => el.textContent.trim())`)
      assert.ok(codexEffLabels.includes('Ultra') && codexEffLabels.includes('Persistent'), `Codex unknown levels must be capitalized: ${JSON.stringify(codexEffLabels)}`)
      await pickOption('.listbox-select-pop [role="option"]', `el.textContent.trim() === 'Ultra'`, 'codex pick effort Ultra')
    }
    await setState({ clearRequests: true })
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'codex dialog closed after submit')
    await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'codex submitted')
    const codexReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
    assert.equal(codexReq.kind, 'codex')
    assert.equal(codexReq.model, undefined, 'Codex following host config with effort override must omit model')
    assert.equal(codexReq.effort, 'ultra')

    // 3) Devin: 12 grouped rows (== group count), searchable, select SWE-2.1 + High -> { model: 'swe-2.1-high' } (no effort!)
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('devin audit')
    await pickAgent(2)
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('SWE-2.1')`, 'devin loaded')
    await openModelMenu(`el.textContent.trim() === 'SWE-2.1'`, 'devin model menu loaded')
    assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-hm-search-input, .listbox-select-search input'))`), true, 'Devin (>10 models) must show search box')
    const devinRows = await auditModelIcons('devin')
    assert.equal(devinRows.length, 12 + (isDraftAudit ? 1 : 2), `Devin model rows must equal group count (12) + default${isDraftAudit ? '' : ' + custom'}, got ${devinRows.length}`)
    await pickOption(modelRowSel, `el.textContent.trim() === 'SWE-2.1'`, 'devin pick SWE-2.1')
    await pickEffort('高', 'devin effort menu 高')
    await setState({ clearRequests: true })
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'devin dialog closed after submit')
    await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'devin submitted')
    const devinReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
    assert.equal(devinReq.kind, 'devin')
    assert.equal(devinReq.model, 'swe-2.1-high')
    assert.equal(devinReq.effort, undefined, 'Devin must pass variant slug via model, not effort')

    // 4) OpenCode: no effort box, prefix groups OpenCode Go & OpenCode Zen, rows strip prefix, search matches prefix, submits full value!
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('opencode audit')
    await pickAgent(3)
    await waitFor(
      isDraftAudit
        ? `document.getElementById('new-agent-model-select')?.getAttribute('data-effort-visible') === '0'`
        : `document.getElementById('new-agent-effort-select') === null`,
      'OpenCode hides effort box',
    )
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('deepseek-r1')`, 'OpenCode host default resolved')
    await openModelMenu(`el.textContent.trim() === 'kimi-k2.5'`, 'opencode model menu loaded')
    const ocGroups = await evalJson(`[...document.querySelectorAll('.new-agent-hm-group .new-agent-hm-sec-label, .listbox-select-group')].map((el) => el.textContent.trim())`)
    assert.deepEqual(ocGroups, ['OpenCode Go', 'OpenCode Zen'], `OpenCode group headers mismatch: ${JSON.stringify(ocGroups)}`)
    const ocRows = await auditModelIcons('opencode')
    assert.ok(ocRows.some((r) => r.text === 'kimi-k2.5' && r.family === 'kimi'), 'OpenCode kimi row strips prefix and uses kimi icon')
    assert.ok(ocRows.some((r) => r.text === 'hy4-flash' && r.family === 'hunyuan'), 'OpenCode hy4-flash uses hunyuan icon')
    assert.ok(ocRows.some((r) => r.text === 'big-pickle' && r.family === 'fallback'), 'OpenCode big-pickle uses neutral fallback icon')
    // Search by prefix "opencode-go"
    await evalJson(`(() => {
      const inp = document.querySelector('.new-agent-hm-search-input, .listbox-select-search input');
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(inp, 'opencode-go');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    if (isDraftAudit) {
      await waitFor(`document.querySelectorAll('.new-agent-hm-search-group .new-agent-hm-model-row').length === 8`, 'OpenCode prefix search returns the 8 OpenCode Go models')
      await pickOption('.new-agent-hm-search-group .new-agent-hm-model-row', `el.textContent.includes('kimi-k2.5')`, 'opencode pick kimi-k2.5')
    } else {
      await waitFor(`document.querySelectorAll('.listbox-select-pop [role="option"]').length === 9`, 'OpenCode prefix search keeps the host default row and the 8 OpenCode Go models')
      await pickOption('.listbox-select-pop [role="option"]', `el.textContent.trim() === 'kimi-k2.5'`, 'opencode pick kimi-k2.5')
    }
    await setState({ clearRequests: true })
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'opencode dialog closed after submit')
    await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'opencode submitted')
    const ocReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
    assert.equal(ocReq.kind, 'opencode')
    assert.equal(ocReq.model, 'opencode-go/kimi-k2.5')
    assert.equal(ocReq.effort, undefined)

    // 5) Antigravity: 5 grouped rows, select Gemini 4 Neon + Low -> { model: 'gemini-4-neon-low' }
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('agy audit')
    await pickAgent(4)
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('Gemini 4 Neon')`, 'agy loaded')
    await openModelMenu(`el.textContent.trim() === 'Gemini 4 Neon'`, 'agy model menu loaded')
    const agyRows = await auditModelIcons('agy')
    assert.equal(agyRows.length, 5 + (isDraftAudit ? 1 : 2), `Agy expected 5 grouped models + default${isDraftAudit ? '' : ' + custom'}, got ${agyRows.length}`)
    await pickOption(modelRowSel, `el.textContent.trim() === 'Gemini 4 Neon'`, 'agy pick Gemini 4 Neon')
    await pickEffort('低', 'agy effort menu 低')
    await setState({ clearRequests: true })
    await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'agy dialog closed after submit')
    await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'agy submitted')
    const agyReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
    assert.equal(agyReq.kind, 'agy')
    assert.equal(agyReq.model, 'gemini-4-neon-low')
    assert.equal(agyReq.effort, undefined)
  }

  // =========================================================================
  // 11b. Claude launch model & effort mapping E2E (unmapped vs mapped, zh-CN & en,
  //      default row, dropdown alias rows, collapsed trigger, launch command args,
  //      and responsive geometry at 390 / 820 / 1440 with long mapped model name)
  // =========================================================================
  {
    const mappedPreview = {
      model: 'gpt-6.3-astra',
      effort: 'high',
      source: 'env',
      model_env: 'ANTHROPIC_DEFAULT_FABLE_MODEL',
      effort_source: 'config',
      top_effort: 'high',
      alias_models: {
        fable: 'gpt-6.3-astra',
        opus: 'devin/claude-opus-5-5-enterprise-preview',
      },
      model_efforts: {
        sonnet: 'low',
      },
    }
    const unmappedPreview = {
      model: 'claude-fable-5-2',
      effort: 'medium',
      source: 'config',
      effort_source: 'model',
      top_effort: 'high',
    }

    const assertNoOverflow = async (ctxLabel) => {
      const check = await evalJson(`(() => {
        const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
        const mBtn = document.getElementById('new-agent-model-select');
        const eBtn = document.getElementById('new-agent-effort-select');
        const mr = mBtn.getBoundingClientRect();
        const er = eBtn ? eBtn.getBoundingClientRect() : null;
        const pop = document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet');
        const popRows = pop ? [...pop.querySelectorAll('.new-agent-hm-model-row, [role="option"]')].map((el) => {
          const r = el.getBoundingClientRect();
          return { text: el.textContent.trim(), h: Math.round(r.height), overflowX: el.scrollWidth > el.clientWidth + 1 };
        }) : [];
        return {
          dlgOverflowX: dlg.scrollWidth > dlg.clientWidth + 1,
          heightDiff: er ? Math.abs(Math.round(mr.height) - Math.round(er.height)) : 0,
          modelBtnOverflow: mBtn.scrollWidth > mBtn.clientWidth + 1,
          effortBtnOverflow: eBtn ? eBtn.scrollWidth > eBtn.clientWidth + 1 : false,
          popRows,
        };
      })()`)
      assert.equal(check.dlgOverflowX, false, `${ctxLabel}: dialog horizontal overflow`)
      assert.ok(check.heightDiff <= 1, `${ctxLabel}: model & effort triggers height mismatch (${check.heightDiff}px)`)
      assert.equal(check.modelBtnOverflow, false, `${ctxLabel}: model trigger overflow`)
      assert.equal(check.effortBtnOverflow, false, `${ctxLabel}: effort trigger overflow`)
      for (const r of check.popRows) {
        assert.equal(r.overflowX, false, `${ctxLabel}: option row "${r.text}" horizontal overflow`)
      }
    }

    // (a) Unmapped zh-CN at 1440: default row shows Fable 5.2, effort shows 中, dropdown has no "实际为"
    await setState({ claudeLaunchPreview: unmappedPreview })
    await openAgentsPage({ lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false, agentCount: 5, preflightMode: 'ok' })
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitForDialogOpen('claude unmapped zh')
    await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('Fable 5.2')`, 'unmapped default model Fable 5.2')
    const unmappedState = await evalJson(`({
      isDraft: Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')),
      mText: document.getElementById('new-agent-model-select').textContent.trim(),
      mTitle: document.getElementById('new-agent-model-select').getAttribute('title') || '',
      eText: (document.getElementById('new-agent-effort-select') || document.getElementById('new-agent-model-select')).textContent.trim(),
    })`)
    if (!unmappedState.isDraft) {
      assert.ok(unmappedState.mText.includes('来自主机配置'), `unmapped model must say 来自主机配置: ${unmappedState.mText}`)
      assert.ok(unmappedState.eText.includes('中') && unmappedState.eText.includes('模型默认'), `unmapped Fable 5.2 effort must say 中 + 模型默认: ${unmappedState.eText}`)
    } else {
      assert.ok(unmappedState.mTitle.includes('来自主机配置'), `unmapped draft model title must say 来自主机配置: ${unmappedState.mTitle}`)
      assert.ok(unmappedState.eText.includes('中'), `unmapped Fable 5.2 effort must say 中: ${unmappedState.eText}`)
    }
    const mapRowSel = unmappedState.isDraft ? '.new-agent-hm-model-row' : '.listbox-select-pop [role="option"], .listbox-select-sheet [role="option"]'
    await evalJson(`document.getElementById('new-agent-model-select').click()`)
    await waitForOption(mapRowSel, `el.textContent.includes('Opus 5.5')`, 'unmapped model menu opened')
    const unmappedHasRuns = await evalJson(`[...document.querySelectorAll(${JSON.stringify(mapRowSel)})].some((el) => el.textContent.includes('实际为'))`)
    assert.equal(unmappedHasRuns, false, 'unmapped dropdown must not show 实际为')
    await assertNoOverflow('unmapped-zh-1440')
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
    await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'close unmapped dialog')

    // (b) Mapped zh-CN & en across 390 / 820 / 1440: default row shows env var label & tooltip,
    //     dropdown Fable row shows actual model + OpenAI icon, collapsed trigger shows mapping,
    //     picked Sonnet shows modelSettings effort 'low', launch sends raw alias 'fable' (not 'gpt-6.3-astra').
    await setState({ claudeLaunchPreview: mappedPreview })
    for (const langCase of [
      { lang: 'zh-CN', envLabel: '由环境变量指定', runsPrefix: '实际为', lowLbl: '低', hostLbl: '来自主机配置', modelDefLbl: '模型默认', medLbl: '中' },
      { lang: 'en', envLabel: 'Set by an environment variable', runsPrefix: 'runs', lowLbl: 'Low', hostLbl: 'From host config', modelDefLbl: 'Model default', medLbl: 'Medium' },
    ]) {
      for (const vp of viewports) {
        await openAgentsPage({ lang: langCase.lang, theme: 'light', width: vp.width, height: vp.height, mobile: vp.mobile, agentCount: 5, preflightMode: 'ok' })
        await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
        await waitForDialogOpen(`claude mapped ${langCase.lang} ${vp.width}`)
        await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('gpt-6.3-astra')`, `mapped default gpt-6.3-astra ${langCase.lang} ${vp.width}`)
        const defCheck = await evalJson(`({
          isDraft: Boolean(document.querySelector('.new-agent-draft-pane, .new-agent-dialog.is-composer-sheet')),
          mText: document.getElementById('new-agent-model-select').textContent.trim(),
          mTitle: document.getElementById('new-agent-model-select').getAttribute('title') || '',
          mFamily: document.querySelector('#new-agent-model-select .convo-model-ic')?.getAttribute('data-model-family') || null,
          eText: (document.getElementById('new-agent-effort-select') || document.getElementById('new-agent-model-select')).textContent.trim(),
        })`)
        if (defCheck.isDraft) {
          assert.equal(defCheck.mFamily, null, `${langCase.lang} ${vp.width}: closed single-chamber draft trigger must keep single harness icon`)
        } else {
          assert.equal(defCheck.mFamily, 'openai', `${langCase.lang} ${vp.width}: mapped default must use OpenAI icon`)
        }
        assert.ok(defCheck.mTitle.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'), `${langCase.lang} ${vp.width}: trigger title must name env var`)
        if (!defCheck.isDraft && vp.width >= 820) {
          assert.ok(defCheck.mText.includes(langCase.envLabel), `${langCase.lang} ${vp.width}: expected "${langCase.envLabel}" in "${defCheck.mText}"`)
        }
        await assertNoOverflow(`mapped-default-${langCase.lang}-${vp.width}`)

        const curRowSel = defCheck.isDraft ? '.new-agent-hm-model-row' : '.listbox-select-pop [role="option"], .listbox-select-sheet [role="option"]'
        // Open model dropdown and verify Fable (OpenAI icon + runs gpt-6.3-astra) and Opus (Claude icon + runs long model)
        await evalJson(`document.getElementById('new-agent-model-select').click()`)
        await waitForOption(
          curRowSel,
          `el.textContent.includes('Fable 5.2')`,
          `mapped menu open ${langCase.lang} ${vp.width}`,
        )
        const menuRows = await evalJson(`[...document.querySelectorAll(${JSON.stringify(curRowSel)})].map((el) => ({
          text: el.textContent.trim(),
          title: el.getAttribute('title') || '',
          family: el.querySelector('.convo-model-ic')?.getAttribute('data-model-family') || null,
        }))`)
        const fableRow = menuRows.find((r) => r.text.includes('Fable 5.2'))
        assert.ok(fableRow, `${langCase.lang} ${vp.width}: expected Fable row`)
        assert.equal(fableRow.family, 'openai', `${langCase.lang} ${vp.width}: Fable row must use OpenAI icon`)
        assert.ok(fableRow.text.includes(langCase.runsPrefix) && fableRow.text.includes('gpt-6.3-astra'), `${langCase.lang} ${vp.width}: Fable row must show mapped model: ${fableRow.text}`)
        assert.ok(fableRow.title.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'), `${langCase.lang} ${vp.width}: Fable row title must name env var`)
        const opusRow = menuRows.find((r) => r.text.includes('Opus 5.5') && !r.text.includes('1M'))
        assert.ok(opusRow && opusRow.title.includes('devin/claude-opus-5-5-enterprise-preview'), `${langCase.lang} ${vp.width}: Opus row title must include full long mapped model`)
        await assertNoOverflow(`mapped-menu-${langCase.lang}-${vp.width}`)

        // Select Fable -> collapsed trigger shows mapping + OpenAI icon even on 390px!
        await pickOption(
          curRowSel,
          `el.textContent.includes('Fable 5.2')`,
          `pick Fable 5.2 (${langCase.lang} ${vp.width})`,
        )
        await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet')`, 'menu closed after picking Fable')
        const afterFable = await evalJson(`({
          mText: document.getElementById('new-agent-model-select').textContent.trim(),
          mTitle: document.getElementById('new-agent-model-select').getAttribute('title') || '',
          mFamily: document.querySelector('#new-agent-model-select .convo-model-ic')?.getAttribute('data-model-family') || null,
        })`)
        if (defCheck.isDraft) {
          assert.equal(afterFable.mFamily, null, `${langCase.lang} ${vp.width}: closed single-chamber draft trigger must keep single harness icon`)
        } else {
          assert.equal(afterFable.mFamily, 'openai', `${langCase.lang} ${vp.width}: selected Fable trigger must keep OpenAI icon`)
        }
        assert.ok(afterFable.mText.includes('Fable 5.2') && afterFable.mText.includes(langCase.runsPrefix), `${langCase.lang} ${vp.width}: collapsed trigger must show mapping: ${afterFable.mText}`)
        assert.ok(afterFable.mTitle.includes('gpt-6.3-astra') && afterFable.mTitle.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'))
        await assertNoOverflow(`mapped-picked-${langCase.lang}-${vp.width}`)

        if (vp.width === 1440 && langCase.lang === 'zh-CN') {
          // Verify launch sends raw alias 'fable', NOT 'gpt-6.3-astra', and omits effort when unchanged.
          await setState({ clearRequests: true })
          await evalJson(`document.querySelector('.new-agent-dialog button[type="submit"], .new-agent-draft-pane button[type="submit"]').click()`)
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'mapped fable submitted')
          await waitForFn(async () => (await getRequests()).some((r) => r.kind === 'start-agent'), 'mapped fable request arrived')
          const mappedReq = (await getRequests()).find((r) => r.kind === 'start-agent').body
          assert.equal(mappedReq.kind, 'claude')
          assert.equal(mappedReq.model, 'fable', 'must submit raw alias fable, never mapped model name')
          assert.equal(mappedReq.effort, undefined, 'must omit effort when user left default')

          // Also verify picking Sonnet uses modelSettings.sonnet = low, and picking Opus uses Rule 4 medium (model default)
          await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
          await waitForDialogOpen('claude picked effort check')
          await waitFor(`document.getElementById('new-agent-model-select').textContent.includes('gpt-6.3-astra')`, 'claude picked effort check launch preview gpt-6.3-astra')
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await pickOption(curRowSel, `el.textContent.trim() === 'Sonnet 5.5'`, 'open menu for sonnet')
          await waitFor(`(document.getElementById('new-agent-effort-select') || document.getElementById('new-agent-model-select')).textContent.includes(${JSON.stringify(langCase.lowLbl)})`, 'Sonnet picks modelSettings effort low')
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await pickOption(curRowSel, `el.textContent.includes('Opus 5.5') && !el.textContent.includes('1M')`, 'open menu for opus')
          await waitFor(`(document.getElementById('new-agent-effort-select') || document.getElementById('new-agent-model-select')).textContent.includes(${JSON.stringify(langCase.medLbl)})`, 'Opus mapped to devin/claude-opus-5-5 picks model default medium')
          await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane') || Boolean(document.querySelector('[role="dialog"] .btn-danger'))`, 'close or confirm picked effort dialog')
          if (await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`)) {
            await evalJson(`document.querySelector('[role="dialog"] .btn-danger, [role="dialog"] .btn-primary')?.click()`)
            await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'close picked effort dialog')
          }
        } else {
          // Selecting a non-default model marks the dialog dirty; Escape opens discard confirm, so reset to default before closing or confirm discard.
          await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
          await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane') || Boolean(document.querySelector('[role="dialog"] .btn-danger'))`, `close or discard confirm ${langCase.lang} ${vp.width}`)
          if (await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`)) {
            await evalJson(`document.querySelector('[role="dialog"] .btn-danger, [role="dialog"] .btn-primary')?.click()`)
            await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, `close mapped dialog ${langCase.lang} ${vp.width}`)
          }
        }
      }
    }
    await setState({ claudeLaunchPreview: null })
  }

  // =========================================================================
  // 12. Optional screenshot capture (.brief/shots) when --shots-dir is passed
  //     5 agents x (model menu open, effort menu open) x 390/820/1440 (zh-CN light),
  //     plus en dark at 390 & 1440.
  // =========================================================================
  if (shotsDirArg) {
    const agentSpecs = [
      { idx: 0, slug: 'claude', waitText: 'Sonnet 5.5', menuOptText: 'Opus 5.5', hasEffort: true },
      { idx: 1, slug: 'codex', waitText: 'GPT-6.3-Astra', menuOptText: 'GPT-6.2-Sol', hasEffort: true },
      { idx: 2, slug: 'devin', waitText: 'SWE-2.1', menuOptText: 'Adaptive', hasEffort: true },
      { idx: 3, slug: 'opencode', waitText: 'deepseek-r1', menuOptText: 'kimi-k2.5', hasEffort: false },
      { idx: 4, slug: 'agy', waitText: 'Gemini 4 Neon', menuOptText: 'Nemotron 3 Super', hasEffort: true },
    ]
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
        await waitForDialogOpen(`shot base ${vp.width} ${lang} ${theme}`)
        for (const ag of agentSpecs) {
          await selectHarnessByIdx(ag.idx)
          await waitFor(
            `document.querySelector('.new-agent-model-trigger')?.textContent?.includes(${JSON.stringify(ag.waitText)})`,
            `shot ${ag.slug} loaded ${vp.width} ${lang} ${theme}`,
          )
          if (ag.idx === 0) {
            await shot(`${lang}-${theme}-${vp.width}-resting`)
          }
          // Model menu open
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await waitFor(
            `(() => {
              const el = document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet');
              if (!el) return false;
              const opts = [...el.querySelectorAll('.new-agent-hm-model-row, [role="option"]')];
              if (!opts.some((o) => o.textContent.includes(${JSON.stringify(ag.menuOptText)}))) return false;
              const anims = el.getAnimations ? el.getAnimations() : [];
              return anims.every((a) => a.playState !== 'running');
            })()`,
            `shot ${ag.slug} model menu ${vp.width}`,
          )
          await shot(`${lang}-${theme}-${vp.width}-${ag.slug}-model`)
          await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
          await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet')`, `shot close ${ag.slug} model`)

          // Effort menu open (where standalone effort button exists)
          if (ag.hasEffort && (await evalJson(`Boolean(document.getElementById('new-agent-effort-select'))`))) {
            await evalJson(`document.getElementById('new-agent-effort-select').click()`)
            await waitFor(
              `(() => {
                const el = document.querySelector('.listbox-select-pop, .listbox-select-sheet');
                if (!el || el.querySelectorAll('[role="option"]').length === 0) return false;
                const anims = el.getAnimations ? el.getAnimations() : [];
                return anims.every((a) => a.playState !== 'running');
              })()`,
              `shot ${ag.slug} effort menu ${vp.width}`,
            )
            await shot(`${lang}-${theme}-${vp.width}-${ag.slug}-effort`)
            await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
            await waitFor(`!document.querySelector('.listbox-select-pop, .listbox-select-sheet')`, `shot close ${ag.slug} effort`)
          }
        }
      }
    }

    await captureSet('zh-CN', 'light', viewports)
    await captureSet('en', 'dark', [viewports[0], viewports[2]])

    // Dedicated Claude launch-model shots: 390 / 820 / 1440 x zh-CN & en x unmapped & mapped (default row + model dropdown + picked mapped alias)
    const shotUnmapped = {
      model: 'claude-fable-5-2',
      effort: 'medium',
      source: 'config',
      effort_source: 'model',
      top_effort: 'high',
    }
    const shotMapped = {
      model: 'gpt-6.3-astra',
      effort: 'high',
      source: 'env',
      model_env: 'ANTHROPIC_DEFAULT_FABLE_MODEL',
      effort_source: 'config',
      top_effort: 'high',
      alias_models: {
        fable: 'gpt-6.3-astra',
        opus: 'minimax-m4',
        sonnet: 'devin/claude-sonnet-5-5-enterprise-preview',
      },
    }
    for (const [modeSlug, preview, waitTxt] of [
      ['unmapped', shotUnmapped, 'Fable 5.2'],
      ['mapped', shotMapped, 'gpt-6.3-astra'],
    ]) {
      await setState({ claudeLaunchPreview: preview })
      for (const lang of ['zh-CN', 'en']) {
        for (const vp of viewports) {
          await openAgentsPage({ lang, theme: 'light', width: vp.width, height: vp.height, mobile: vp.mobile, agentCount: 5, preflightMode: 'ok' })
          await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
          await waitForDialogOpen(`shot claude ${modeSlug} ${lang} ${vp.width}`)
          await waitFor(
            `document.querySelector('.new-agent-model-trigger')?.textContent?.includes(${JSON.stringify(waitTxt)})`,
            `shot claude ${modeSlug} loaded ${lang} ${vp.width}`,
          )
          await shot(`claude-${modeSlug}-${lang}-${vp.width}-default`)
          await evalJson(`document.getElementById('new-agent-model-select').click()`)
          await waitFor(
            `(() => {
              const el = document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet');
              if (!el) return false;
              const opts = [...el.querySelectorAll('.new-agent-hm-model-row, [role="option"]')];
              if (!opts.some((o) => o.textContent.includes('Opus 5.5'))) return false;
              if (${JSON.stringify(modeSlug)} === 'mapped' && !opts.some((o) => o.textContent.includes('Fable 5.2'))) return false;
              const anims = el.getAnimations ? el.getAnimations() : [];
              return anims.every((a) => a.playState !== 'running');
            })()`,
            `shot claude ${modeSlug} dropdown ${lang} ${vp.width}`,
          )
          await shot(`claude-${modeSlug}-${lang}-${vp.width}-dropdown`)
          if (modeSlug === 'mapped') {
            await pickOption(
              '.new-agent-hm-model-row, .listbox-select-pop [role="option"], .listbox-select-sheet [role="option"]',
              `el.textContent.includes('Fable 5.2')`,
              `shot claude mapped pick Fable 5.2 (${lang} ${vp.width})`,
            )
            await waitFor(`!document.querySelector('.new-agent-hm-pop, .new-agent-hm-sheet, .listbox-select-pop, .listbox-select-sheet')`, 'shot picked mapped closed')
            await shot(`claude-${modeSlug}-${lang}-${vp.width}-picked`)
          } else {
            await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
          }
          await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
          if (await evalJson(`[...document.querySelectorAll('[role="dialog"]')].some((d) => !d.classList.contains('new-agent-dialog'))`)) {
            await evalJson(`[...document.querySelectorAll('[role="dialog"]')].find((d) => !d.classList.contains('new-agent-dialog'))?.querySelector('.btn-primary, .btn-danger')?.click()`)
          }
        }
      }
    }
    await setState({ claudeLaunchPreview: null })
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
