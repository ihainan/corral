import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitPageTarget } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const distDir = join(webDir, 'dist')
const shotDir = process.env.ALMA3_SHOT_DIR ? resolve(process.env.ALMA3_SHOT_DIR) : ''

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

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
  '.json': 'application/json; charset=utf-8',
  '.ico': 'image/x-icon',
}

function createStubGateway() {
  const nowSec = Math.floor(Date.now() / 1000)
  const nowMs = Date.now()
  const state = {
    lang: 'zh-CN',
    theme: 'light',
    launched: [],
    launchInfoCalls: [],
    createdSessions: [],
    failNextTmuxAttachOnce: false,
    autoTmuxSeq: 0,
  }

  const hosts = [
    {
      id: 1,
      name: 'prod-gpu-cluster-east-us-01.internal.example.net',
      addr: '10.20.30.40',
      port: 22,
      user: 'alice',
      auth: 'key',
      has_key: true,
      capabilities: {
        tmux: 'installed',
        herdr: 'installed',
        herdr_version: '0.9.5',
        agents: {
          claude: 'installed',
          codex: 'installed',
          devin: 'missing',
          opencode: 'missing',
          agy: 'installed',
        },
        checked_at: nowSec,
      },
    },
    {
      id: 2,
      name: 'dev-box',
      addr: '10.20.30.41',
      port: 22,
      user: 'alice',
      auth: 'key',
      has_key: true,
      capabilities: {
        tmux: 'installed',
        herdr: 'installed',
        herdr_version: '0.9.5',
        agents: {
          claude: 'installed',
          codex: 'installed',
          devin: 'installed',
          opencode: 'installed',
          agy: 'installed',
        },
        checked_at: nowSec,
      },
    },
    {
      id: 3,
      name: 'tmux-box',
      addr: '10.20.30.42',
      port: 22,
      user: 'alice',
      auth: 'key',
      has_key: true,
      capabilities: {
        tmux: 'installed',
        herdr: 'missing',
        agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec,
      },
    },
    {
      id: 4,
      name: 'fresh-tmux-box',
      addr: '10.20.30.43',
      port: 22,
      user: 'alice',
      auth: 'key',
      has_key: true,
      capabilities: {
        tmux: 'installed',
        herdr: 'missing',
        agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec,
      },
    },
    {
      id: 5,
      name: 'plain-only-box',
      addr: '10.20.30.44',
      port: 22,
      user: 'alice',
      auth: 'key',
      has_key: true,
      capabilities: {
        tmux: 'missing',
        herdr: 'missing',
        agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec,
      },
    },
  ]

  const baseSessions = [
    {
      id: 's-prod',
      host_id: 1,
      host_name: hosts[0].name,
      state: 'running',
      created_at: nowSec - 3600,
      viewers: 1,
      cols: 140,
      rows: 40,
      title: 'herdr',
      persistence: 'herdr',
      mux_session: '',
      meta: {
        t: 'herdr',
        session: '',
        version: '0.9.5',
        waiting: 0,
        focused_agent: 'claude',
        focused_pane: 'w1:p1',
        workspaces: [
          {
            id: 'w1',
            label: 'payments-gateway-v3',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: 'Refactor config loader to support YAML and TOML',
                cwd: '/home/alice/work/monorepo/services/payments-gateway-v3',
                session: 'sess-claude-001',
                since: nowMs - 180_000,
                round: 3,
                model: 'claude-opus-5-5',
              },
              {
                pane_id: 'w1:p2',
                agent: 'codex',
                status: 'working',
                title: 'Add integration tests for webhook retries',
                cwd: '/home/alice/work/monorepo/services/payments-gateway-v3',
                session: 'sess-codex-002',
                since: nowMs - 45_000,
                round: 2,
                model: 'gpt-6.3-astra',
              },
            ],
          },
        ],
      },
    },
    {
      id: 's-dev',
      host_id: 2,
      host_name: hosts[1].name,
      state: 'running',
      created_at: nowSec - 1800,
      viewers: 0,
      cols: 140,
      rows: 40,
      title: 'herdr',
      persistence: 'herdr',
      mux_session: '',
      meta: {
        t: 'herdr',
        session: '',
        version: '0.9.5',
        waiting: 0,
        focused_agent: 'agy',
        focused_pane: 'w2:p1',
        workspaces: [
          {
            id: 'w2',
            label: 'api',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w2:p1',
                agent: 'agy',
                status: 'done',
                title: 'Fix failing login redirect on mobile Safari',
                cwd: '/home/alice/api',
                session: 'sess-agy-003',
                since: nowMs - 600_000,
                round: 1,
                model: 'gemini-4-neon',
              },
            ],
          },
        ],
      },
    },
    {
      id: 's-plain-3',
      host_id: 3,
      host_name: 'tmux-box',
      state: 'running',
      created_at: nowSec - 900,
      viewers: 0,
      cols: 120,
      rows: 36,
      title: 'bash',
      persistence: 'none',
      mux_session: '',
      meta: null,
    },
    {
      id: 's-tmux-3',
      host_id: 3,
      host_name: 'tmux-box',
      state: 'running',
      created_at: nowSec - 800,
      viewers: 0,
      cols: 120,
      rows: 36,
      title: 'main',
      persistence: 'tmux',
      mux_session: 'main',
      meta: { t: 'tmux', session: 'main', session_id: '$1', socket_path: '', workspaces: [] },
    },
  ]
  const sessions = baseSessions.map((x) => structuredClone(x))
  const resetDynamicSessions = () => {
    sessions.length = 0
    for (const s of baseSessions) sessions.push(structuredClone(s))
  }

  const conversationBody = {
    available: true,
    agent_status: 'idle',
    title: 'Refactor config loader to support YAML and TOML',
    bind: {
      pane: 'w1:p1',
      pid: 4210,
      start: 1000,
      session: 'sess-claude-001',
      agent: 'claude',
      cwd: '/home/alice/work/monorepo/services/payments-gateway-v3',
      model: 'claude-opus-5-5',
      effort: 'high',
      mode: 'default',
    },
    meta: {
      branch: 'feat/config-loader',
      model: 'claude-opus-5-5',
      effort: 'high',
      ctx_used: 42000,
      ctx_max: 200000,
      cost_usd: 0.42,
    },
    gen: 1,
    rev: 4,
    reset: true,
    entries: [
      {
        seq: 1,
        rev: 1,
        id: 'e-1',
        role: 'user',
        ts: new Date(nowMs - 240_000).toISOString(),
        parts: [
          {
            kind: 'text',
            text: 'Refactor the config loader to support YAML and TOML with strict size limits.',
          },
        ],
      },
      {
        seq: 2,
        rev: 2,
        id: 'e-2',
        role: 'assistant',
        ts: new Date(nowMs - 190_000).toISOString(),
        parts: [
          { kind: 'tool', tool: { id: 't1', name: 'Read', title: 'internal/config/loader.go', done: true } },
          { kind: 'tool', tool: { id: 't2', name: 'Edit', title: 'internal/config/loader.go', add: 42, del: 11, done: true } },
          { kind: 'tool', tool: { id: 't3', name: 'Bash', title: 'go test ./internal/config', done: true } },
          {
            kind: 'text',
            text: 'I updated the config loader to parse both YAML and TOML safely, capped file reads at 64 KiB, and added unit tests covering invalid syntax and external symlinks.',
          },
        ],
        duration_ms: 48_000,
      },
    ],
  }

  const sendJSON = (res, status, obj) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(JSON.stringify(obj))
  }

  const readBody = (req) =>
    new Promise((resolveBody) => {
      const chunks = []
      req.on('data', (c) => chunks.push(c))
      req.on('end', () => {
        try {
          resolveBody(JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}'))
        } catch {
          resolveBody({})
        }
      })
    })

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/bootstrap') {
      return sendJSON(res, 200, {
        version: '0.2.0-dev',
        instance: 'stub-1',
        setup_needed: false,
        default_language: state.lang,
        forwarding: false,
        code: false,
        upload_max_bytes: 10 << 20,
        recording: false,
        user: { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true },
      })
    }
    if (p === '/api/me/settings') {
      if (req.method === 'PATCH') {
        const body = await readBody(req)
        if (body?.set?.lang) state.lang = body.set.lang
        if (body?.set?.theme) state.theme = body.set.theme
        return sendJSON(res, 200, { ok: true })
      }
      return sendJSON(res, 200, { lang: state.lang, theme: state.theme })
    }
    if (p === '/api/hosts') {
      return sendJSON(res, 200, hosts)
    }
    const hostMatch = /^\/api\/hosts\/(\d+)$/.exec(p)
    if (hostMatch) {
      const h = hosts.find((x) => x.id === Number(hostMatch[1]))
      return h ? sendJSON(res, 200, h) : sendJSON(res, 404, { error: 'not_found' })
    }
    if (p === '/api/sessions') {
      if (req.method === 'POST') {
        const body = await readBody(req)
        state.createdSessions.push(body)
        if (body?.open?.kind === 'tmux' && body?.open?.name === 'corral-codex-9' && state.failNextTmuxAttachOnce) {
          state.failNextTmuxAttachOnce = false
          return sendJSON(res, 429, { error: 'busy', message: 'too many concurrent attaches' })
        }
        const host = hosts.find((h) => h.id === body.host_id) || hosts[0]
        const id = `s-created-${++state.autoTmuxSeq}`
        const isTmux = body?.open?.kind === 'tmux' || body?.open?.kind === 'tmux_new'
        const isHerdr = body?.open?.kind === 'herdr' || body?.open?.kind === 'herdr_new'
        const muxName = body?.open?.name || `corral-${state.autoTmuxSeq}`
        const created = {
          id,
          host_id: host.id,
          host_name: host.name,
          state: 'running',
          created_at: Math.floor(Date.now() / 1000),
          viewers: 1,
          cols: body.cols || 120,
          rows: body.rows || 36,
          title: isTmux ? muxName : isHerdr ? 'herdr' : 'bash',
          persistence: isTmux ? 'tmux' : isHerdr ? 'herdr' : 'none',
          mux_session: isTmux ? muxName : '',
          tmux_session_id: isTmux ? (body?.open?.session_id || `$${10 + state.autoTmuxSeq}`) : '',
          tmux_socket: body?.open?.tmux_socket ?? '',
          meta: isTmux
            ? { t: 'tmux', session: muxName, session_id: body?.open?.session_id || `$${10 + state.autoTmuxSeq}`, socket_path: '', workspaces: [] }
            : isHerdr
              ? { t: 'herdr', session: '', version: '0.9.5', waiting: 0, workspaces: [] }
              : null,
        }
        sessions.push(created)
        return sendJSON(res, 201, created)
      }
      return sendJSON(res, 200, sessions)
    }
    const launchInfoMatch = /^\/api\/sessions\/([^/]+)\/agent-launch-info$/.exec(p)
    if (launchInfoMatch) {
      const sid = launchInfoMatch[1]
      const dir = url.searchParams.get('dir') || '~/'
      state.launchInfoCalls.push({ sid, dir })
      const isDev = sid === 's-dev'
      const isTmux3 = sid === 's-tmux-3'
      const agents = isDev
        ? { claude: 'installed', codex: 'installed', devin: 'installed', opencode: 'installed', agy: 'installed' }
        : isTmux3
          ? { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' }
          : { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'installed' }
      const models = {
        claude: { model: 'anthropic/claude-opus-5-5-extended-20261201', effort: 'high', source: 'config' },
        codex: { model: 'gpt-6.3-astra', effort: 'high', source: 'config' },
        agy: { model: 'gemini-4-neon', effort: 'high', source: 'config' },
      }
      if (dir.includes('no-codex')) {
        return sendJSON(res, 200, {
          models,
          inferred_from_config: true,
          preflight: {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'installed' },
            checked_at: nowSec,
          },
        })
      }
      if (dir.includes('missing-backend')) {
        return sendJSON(res, 200, {
          inferred_from_config: true,
          preflight: {
            dir_ok: true,
            backend: 'herdr',
            backend_ok: true,
            preflight_failed: true,
            agents,
            checked_at: nowSec,
          },
        })
      }
      if (dir.includes('deleted-service')) {
        return sendJSON(res, 200, {
          models,
          inferred_from_config: true,
          preflight: {
            dir_ok: false,
            dir_error: 'not_found',
            backend: 'herdr',
            backend_ok: true,
            agents,
            checked_at: nowSec,
          },
        })
      }
      return sendJSON(res, 200, {
        models,
        inferred_from_config: true,
        preflight: {
          dir_ok: true,
          backend: isTmux3 ? 'tmux' : 'herdr',
          backend_ok: true,
          agents,
          checked_at: nowSec,
        },
      })
    }
    const startAgentMatch = /^\/api\/sessions\/([^/]+)\/agents$/.exec(p)
    if (startAgentMatch && req.method === 'POST') {
      const sid = startAgentMatch[1]
      const body = await readBody(req)
      state.launched.push({ sid, ...body })
      if (String(body.dir || '').includes('missing-backend')) {
        return sendJSON(res, 400, { error: 'bad_folder', message: 'no such folder', extra: { reason: 'not_found' } })
      }
      if (sid === 's-tmux-3' && !body.in_session) {
        return sendJSON(res, 200, {
          tmux: 'corral-codex-9',
          tmux_session_id: '$9',
          tmux_socket: '',
          in_session: false,
          ...(body.kind === 'terminal' ? { terminal: true } : {}),
        })
      }
      if (body.in_session) {
        const s = sessions.find((x) => x.id === sid)
        if (s && s.persistence === 'tmux') {
          s.meta = {
            t: 'tmux',
            session: s.mux_session,
            session_id: s.tmux_session_id || '$11',
            socket_path: '',
            workspaces: body.kind === 'terminal'
              ? []
              : [
                  {
                    id: '@2',
                    label: 'auto-tmux-codex',
                    number: 2,
                    status: 'active',
                    focused: true,
                    agents: [
                      {
                        pane_id: '%2',
                        agent: body.kind,
                        status: 'idle',
                        title: `Auto tmux ${body.kind} reconciled`,
                        cwd: body.dir || '~/',
                        session: 'sess-auto-tmux-2',
                        since: Date.now(),
                        round: 1,
                        model: 'gpt-6.3-astra',
                      },
                    ],
                  },
                ],
          }
        }
        return sendJSON(res, 200, {
          pane: '%2',
          in_session: true,
          ...(body.kind === 'terminal' ? { terminal: true } : {}),
        })
      }
      return sendJSON(res, 200, { workspace: 'w-new', pane: 'w-new:p1', ...(body.kind === 'terminal' ? { terminal: true } : {}) })
    }
    const convoMatch = /^\/api\/sessions\/([^/]+)\/conversation$/.exec(p)
    if (convoMatch) {
      return sendJSON(res, 200, conversationBody)
    }
    if (p.startsWith('/api/sessions/') && p.includes('/agent-models')) {
      return sendJSON(res, 200, { models: [], updated_at: nowSec })
    }
    if (p.startsWith('/api/')) {
      return sendJSON(res, 200, {})
    }

    // Serve real built static assets from web/dist/ (SPA fallback to index.html)
    const cleanPath = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
    const candidate = resolve(distDir, cleanPath)
    const filePath = candidate.startsWith(distDir) && existsSync(candidate) && !cleanPath.endsWith('/') ? candidate : join(distDir, 'index.html')
    const ext = extname(filePath)
    res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
    res.end(readFileSync(filePath))
  })
  server.on('upgrade', (_req, socket) => {
    try { socket.end('HTTP/1.1 400 Bad Request\r\n\r\n') } catch {}
    socket.destroy()
  })

  return { server, state, resetDynamicSessions }
}

async function runBrowserChecks(bin) {
  if (!existsSync(join(distDir, 'index.html'))) {
    console.log('SKIP alma3 layout checks: web/dist/index.html missing (run pnpm --dir web run build first)')
    process.exit(0)
  }

  const { server, state, resetDynamicSessions } = createStubGateway()
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const cacheBase = join(webDir, 'node_modules', '.cache', 'alma3-layout')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  let chromeStderr = ''
  let ws = null
  try {
    const devToolsWs = await new Promise((resolveWs, rejectWs) => {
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
    const cdpPort = new URL(devToolsWs).port
    const pageTarget = await waitPageTarget(cdpPort, 20000)
    ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((resolveOpen, rejectOpen) => {
      ws.addEventListener('open', resolveOpen, { once: true })
      ws.addEventListener('error', (ev) => rejectOpen(new Error(`CDP WS open error: ${ev?.message ?? 'error'}`)), { once: true })
    })

    let msgId = 0
    const pending = new Map()
    const pageErrors = []
    ws.addEventListener('message', (ev) => {
      const data = JSON.parse(String(ev.data))
      if (data.method === 'Page.javascriptDialogOpening') {
        void cdp('Page.handleJavaScriptDialog', { accept: true }).catch(() => {})
      }
      if (data.method === 'Runtime.exceptionThrown') {
        const d = data.params?.exceptionDetails
        pageErrors.push(d?.exception?.description || d?.text || 'exception')
      }
      if (data.id && pending.has(data.id)) {
        const { resolve: res, reject: rej } = pending.get(data.id)
        pending.delete(data.id)
        if (data.error) rej(new Error(data.error.message))
        else res(data.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { resolve: res, reject: rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) {
        const desc = r.exceptionDetails.exception?.description || r.exceptionDetails.text || 'JS error'
        throw new Error(desc)
      }
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 10000) => {
      const deadline = Date.now() + timeoutMs
      for (;;) {
        try {
          const v = await evalJS(expr)
          if (v) return v
        } catch (err) {
          if (!/navigated|context|destroyed|execution/i.test(String(err?.message || err))) throw err
        }
        if (Date.now() > deadline) throw new Error(`Timed out waiting for: ${label}`)
        await new Promise((r) => setTimeout(r, 80))
      }
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    if (shotDir) mkdirSync(shotDir, { recursive: true })

    // Seed user-scoped recent targets (normal long dir, missing dir, backend-missing dir, second host)
    const seedTargets = [
      { hostId: 1, hostName: 'prod-gpu-cluster-east-us-01.internal.example.net', dir: '/home/alice/work/monorepo/services/payments-gateway-v3', usedAt: 4000 },
      { hostId: 1, hostName: 'prod-gpu-cluster-east-us-01.internal.example.net', dir: '/home/alice/work/deleted-service', usedAt: 3000 },
      { hostId: 1, hostName: 'prod-gpu-cluster-east-us-01.internal.example.net', dir: '/home/alice/work/missing-backend', usedAt: 2500 },
      { hostId: 2, hostName: 'dev-box', dir: '/home/alice/api', usedAt: 2000 },
    ]

    const loadAgentsPage = async (vp, theme, lang, opts = {}) => {
      state.lang = lang
      state.theme = theme
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.width,
        height: vp.height,
        deviceScaleFactor: 1,
        mobile: vp.mobile,
      })
      await cdp('Emulation.setTouchEmulationEnabled', vp.mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: theme }],
      })
      pageErrors.length = 0
      const targetUrl = `${baseUrl}/agents${opts.openConvo ? '?s=s-prod&p=w1%3Ap1' : ''}`
      await cdp('Page.navigate', { url: targetUrl })
      await waitFor(`location.origin === ${JSON.stringify(baseUrl)} && document.readyState === 'complete'`, 'origin + document complete')
      await evalJS(`(() => {
        localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
        localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
        localStorage.setItem('corral.u.1.quickNewTargets.v1', ${JSON.stringify(JSON.stringify(seedTargets))});
        localStorage.removeItem('corral.u.1.agentTabs');
        localStorage.removeItem('corral.u.1.agentsPick');
        window.__alma3Marker = 'old';
      })()`)
      await cdp('Page.reload', { ignoreCache: true })
      await waitFor(`window.__alma3Marker !== 'old' && document.readyState === 'complete'`, 'reloaded document complete')
      const waitSel = opts.openConvo
        ? '.convo-compose, .composer, textarea, .list-new-btn'
        : '.list-new-btn, .convo-side-btn'
      try {
        await waitFor(`!!document.querySelector(${JSON.stringify(waitSel)})`, `real /agents UI (${waitSel})`, 12000)
      } catch (err) {
        const diag = await evalJS(`({ href: location.href, text: document.body.innerText.slice(0, 400), html: document.body.innerHTML.slice(0, 600) })`)
        throw new Error(`${err.message} | errors=${JSON.stringify(pageErrors)} | diag=${JSON.stringify(diag)}`)
      }
      // Give agent list & conversation a moment to finish initial render
      await new Promise((r) => setTimeout(r, 400))
    }

    const measureOverlay = async () =>
      evalJS(`(() => {
        function parseColor(str) {
          const m = /rgba?\\((\\d+),\\s*(\\d+),\\s*(\\d+)(?:,\\s*([\\d.]+))?\\)/.exec(str || '');
          return m ? { r: +m[1], g: +m[2], b: +m[3], a: m[4] === undefined ? 1 : +m[4] } : null;
        }
        function composite(fg, bg) {
          const a = fg.a;
          return { r: fg.r * a + bg.r * (1 - a), g: fg.g * a + bg.g * (1 - a), b: fg.b * a + bg.b * (1 - a), a: 1 };
        }
        function lum(c) {
          const t = (v) => { const s = v / 255; return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4); };
          return 0.2126 * t(c.r) + 0.7152 * t(c.g) + 0.0722 * t(c.b);
        }
        function contrast(el) {
          const fg = parseColor(getComputedStyle(el).color);
          let bg = { r: 255, g: 255, b: 255, a: 1 };
          const chain = [];
          for (let cur = el; cur; cur = cur.parentElement) chain.push(cur);
          chain.reverse();
          for (const node of chain) {
            const c = parseColor(getComputedStyle(node).backgroundColor);
            if (c && c.a > 0) bg = composite(c, bg);
          }
          const l1 = lum(composite(fg, bg)), l2 = lum(bg);
          return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
        }
        function linesOf(el) {
          const range = document.createRange();
          range.selectNodeContents(el);
          const rs = [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5);
          if (rs.length > 0) {
            const ys = [];
            for (const r of rs) if (!ys.some((y) => Math.abs(y - r.top) < 4)) ys.push(r.top);
            return ys.length;
          }
          const r = el.getBoundingClientRect();
          const lh = parseFloat(getComputedStyle(el).lineHeight) || 18;
          return Math.max(1, Math.round(r.height / lh));
        }
        function hitH(el) {
          const r = el.getBoundingClientRect();
          const a = getComputedStyle(el, '::after');
          if (!a || a.content === 'none' || a.position !== 'absolute') return r.height;
          return Math.max(r.height, r.height - (parseFloat(a.top) || 0) - (parseFloat(a.bottom) || 0));
        }

        const overlay = document.querySelector('.overlay:has(> .dialog.quick-new)') || document.querySelector('.overlay');
        const dlg = document.querySelector('.dialog.quick-new');
        if (!dlg) return { exists: false };
        const dr = dlg.getBoundingClientRect();
        const rows = [...dlg.querySelectorAll('.quick-new-row')];
        const names = [...dlg.querySelectorAll('.quick-new-name')];
        const models = [...dlg.querySelectorAll('.quick-new-model')];
        const digits = [...dlg.querySelectorAll('.quick-new-digit')];
        const hostEl = dlg.querySelector('.quick-new-target-host');
        const dirEl = dlg.querySelector('.quick-new-target-dir');
        const navBtns = [...dlg.querySelectorAll('.quick-new-nav')];
        const alertEl = dlg.querySelector('.quick-new-alert p');
        const alertHint = dlg.querySelector('.quick-new-alert-hint');
        const svgPaths = rows.map((r) => {
          const svg = r.querySelector('.quick-new-ic svg');
          return svg ? svg.innerHTML.slice(0, 80) : '';
        });
        const uninstalledFilters = [...dlg.querySelectorAll('.quick-new-row.is-uninstalled .quick-new-ic')].map((el) => getComputedStyle(el).filter);
        const blockedFilters = [...dlg.querySelectorAll('.quick-new-row.is-blocked .quick-new-ic')].map((el) => getComputedStyle(el).filter);
        const blockedCount = dlg.querySelectorAll('.quick-new-row.is-blocked').length;
        const headEl = dlg.querySelector('.quick-new-head');
        const listEl = dlg.querySelector('.quick-new-list');
        const alertBox = dlg.querySelector('.quick-new-alert');
        const accentColor = parseColor(getComputedStyle(document.documentElement).getPropertyValue('--accent').trim()) ||
          (() => {
            const probe = document.createElement('span');
            probe.style.color = 'var(--accent)';
            dlg.appendChild(probe);
            const c = parseColor(getComputedStyle(probe).color);
            probe.remove();
            return c;
          })();
        const isAccentLike = (str) => {
          if (!str || str === 'none') return false;
          const matches = [...str.matchAll(/rgba?\((\d+),\s*(\d+),\s*(\d+)(?:,\s*([\d.]+))?\)/g)];
          return matches.some((m) => {
            const a = m[4] === undefined ? 1 : +m[4];
            if (a < 0.05 || !accentColor) return false;
            return Math.abs(+m[1] - accentColor.r) < 40 && Math.abs(+m[2] - accentColor.g) < 40 && Math.abs(+m[3] - accentColor.b) < 40;
          });
        };
        const headStyle = headEl ? getComputedStyle(headEl) : null;
        const listStyle = listEl ? getComputedStyle(listEl) : null;
        const alertStyle = alertBox ? getComputedStyle(alertBox) : null;
        // Check no element or accent-colored border/box-shadow sits between header and list after loading completes
        const headerListAccentLine =
          (headStyle && (isAccentLike(headStyle.borderBottomColor) || isAccentLike(headStyle.boxShadow))) ||
          (alertStyle && (isAccentLike(alertStyle.borderTopColor) || isAccentLike(alertStyle.borderBottomColor) || isAccentLike(alertStyle.boxShadow))) ||
          (listStyle && (isAccentLike(listStyle.borderTopColor) || isAccentLike(listStyle.boxShadow) || (listStyle.outlineStyle !== 'none' && isAccentLike(listStyle.outlineColor)))) ||
          false;
        const shellChildrenBetween = headEl && listEl
          ? [...dlg.querySelector('.quick-new-shell').children].filter((el) => {
              const r = el.getBoundingClientRect();
              return r.top >= headEl.getBoundingClientRect().bottom - 1 && r.bottom <= listEl.getBoundingClientRect().top + 1 && el !== alertBox;
            }).length
          : 0;
        const activeEl = document.activeElement;
        const activeRole = activeEl ? activeEl.getAttribute('role') : null;
        const activeClass = activeEl ? String(activeEl.className || '') : '';
        const navFocusVisible = navBtns.some((b) => b.matches(':focus-visible'));
        const listFocusVisible = !!(listEl && listEl.matches(':focus-visible'));
        const selectedRowEl = dlg.querySelector('.quick-new-row.is-selected');
        const selectedRowOutline = selectedRowEl ? getComputedStyle(selectedRowEl).outlineStyle : 'none';
        const composer = document.querySelector('.convo-compose, .composer, .convo-dock');
        const overlayZ = overlay ? Number(getComputedStyle(overlay).zIndex) || 0 : 0;
        const composerZ = composer ? Number(getComputedStyle(composer).zIndex) || 0 : 0;
        const overlayRect = overlay ? overlay.getBoundingClientRect() : null;
        const overlayBg = overlay ? parseColor(getComputedStyle(overlay).backgroundColor) : null;
        // Check if dialog center and bottom are hit-testable (not covered by composer or nav)
        const midPt = document.elementFromPoint(dr.left + dr.width / 2, dr.top + dr.height / 2);
        const botPt = document.elementFromPoint(dr.left + dr.width / 2, Math.min(window.innerHeight - 4, dr.bottom - 8));

        return {
          exists: true,
          rowCount: rows.length,
          distinctIcons: new Set(svgPaths.filter(Boolean)).size,
          svgCount: svgPaths.filter(Boolean).length,
          uninstalledFilters,
          blockedFilters,
          blockedCount,
          dlgOverflowX: dlg.scrollWidth > dlg.clientWidth + 1,
          docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
          rowOverflows: rows.filter((r) => r.scrollWidth > r.clientWidth + 1).length,
          maxNameLines: Math.max(0, ...names.map(linesOf)),
          maxModelLines: models.length ? Math.max(...models.map(linesOf)) : 0,
          hostLines: hostEl ? linesOf(hostEl) : 0,
          dirLines: dirEl ? linesOf(dirEl) : 0,
          minRowHeight: Math.min(...rows.map((r) => r.getBoundingClientRect().height)),
          navMinHit: navBtns.length ? Math.min(...navBtns.map(hitH)) : 44,
          digitsInside: digits.every((d) => {
            const r = d.getBoundingClientRect();
            return r.right <= dr.right + 1 && r.width >= 20;
          }),
          nameContrast: names[0] ? contrast(names[0]) : 0,
          modelContrast: models[0] ? contrast(models[0]) : 7,
          alertContrast: alertEl ? contrast(alertEl) : null,
          hasAlertHint: !!alertHint,
          overlayHasScrim: !!(overlayBg && overlayBg.a > 0.1),
          overlayZ,
          composerZ,
          midInsideDlg: !!(midPt && dlg.contains(midPt)),
          botInsideDlg: !!(botPt && dlg.contains(botPt)),
          dlgBottom: dr.bottom,
          vpHeight: window.innerHeight,
          headerListAccentLine,
          shellChildrenBetween,
          listBoxShadow: listStyle ? listStyle.boxShadow : '',
          activeRole,
          activeClass,
          navFocusVisible,
          listFocusVisible,
          selectedRowOutline,
        };
      })()`)

    // =========================================================================
    // A. Desktop 1440x900: Real /agents page interactive flows (3 entry points,
    //    icons, missing-dir blocking, backend missing-dir error, Esc focus, More options)
    // =========================================================================
    const desktopVP = { name: 'desktop-1440', width: 1440, height: 900, mobile: false }
    await loadAgentsPage(desktopVP, 'light', 'zh-CN')

    // Verify we are on the real /agents workbench with agent rows & composer
    const wbDiag = await evalJS(`({
      href: location.href,
      hasNewBtn: !!document.querySelector('.list-new-btn'),
      classes: [...document.querySelectorAll('body > div, #root > div, main, nav')].map(e => e.className),
      text: document.body.innerText.slice(0, 300),
    })`)
    assert.equal(wbDiag.hasNewBtn, true, 'real /agents workbench must be mounted: ' + JSON.stringify({ wbDiag, pageErrors }))

    // Entry 1: Shortcut Alt+N from focused .list-new-btn
    await evalJS(`document.querySelector('.list-new-btn')?.focus()`)
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1 })
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'Alt+N opens Quick-New overlay')
    // Wait for agent-launch-info response so models & uninstalled state are hydrated
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-model')`, 'models loaded in Quick-New')

    const mDesktop = await measureOverlay()
    assert.equal(mDesktop.rowCount, 6, 'expected 6 rows (5 agents + Terminal)')
    assert.equal(mDesktop.svgCount, 6, 'all 6 rows must render real SVG icons')
    assert.equal(mDesktop.distinctIcons, 6, 'all 6 rows must have distinct AgentGlyph / SquareTerminal icons (not identical grey dots)')
    assert.ok(mDesktop.uninstalledFilters.length >= 2, 'expected at least 2 uninstalled rows on host 1')
    for (const f of mDesktop.uninstalledFilters) {
      assert.match(f, /grayscale\(1\)/, `uninstalled agent icon must be grayscaled, got: ${f}`)
    }
    assert.equal(mDesktop.overlayHasScrim, true, 'overlay must have visible backdrop scrim over /agents')
    assert.equal(mDesktop.midInsideDlg, true, 'dialog center must sit on top of /agents')
    assert.equal(mDesktop.botInsideDlg, true, 'dialog bottom must not be obscured')
    assert.equal(mDesktop.headerListAccentLine, false, 'desktop: no accent border or box-shadow line between header and list')
    assert.equal(mDesktop.shellChildrenBetween, 0, 'desktop: no stray loading bar between header and list')
    assert.equal(mDesktop.listBoxShadow, 'none', 'desktop: focused listbox must not draw outer box-shadow')
    assert.equal(mDesktop.activeRole, 'listbox', 'desktop: initial focus must be on listbox')
    assert.equal(mDesktop.navFocusVisible, false, 'desktop: prev/next nav button must not show focus ring on open')

    // Uninstalled agent (digit 3 = Devin) expands install guide and does NOT launch
    state.launched.length = 0
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '3', code: 'Digit3' })
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-install')`, 'Devin install guide expands on digit 3')
    assert.equal(state.launched.length, 0, 'uninstalled agent must NOT launch on digit press')

    // Capture desktop 1440 light zh-CN (opened via Alt+N with real AgentGlyph icons + Devin install guide)
    if (shotDir) {
      const shot = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotDir, 'alma3-desktop-1440-light-zh-CN.png'), Buffer.from(shot.data, 'base64'))
    }

    // Finding #11: Keyboard Tab must reach .quick-new-copy and .quick-new-more (not trapped on listbox)
    const tabTrail = []
    for (let i = 0; i < 8; i++) {
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 })
      const cls = await evalJS(`document.activeElement?.className || ''`)
      tabTrail.push(cls)
    }
    assert.ok(tabTrail.some((c) => c.includes('quick-new-copy')), `Tab must reach .quick-new-copy, got: ${JSON.stringify(tabTrail)}`)
    assert.ok(tabTrail.some((c) => c.includes('quick-new-more')), `Tab must reach .quick-new-more, got: ${JSON.stringify(tabTrail)}`)
    // Return focus to listbox via ArrowUp so subsequent keyboard checks work normally
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowUp', code: 'ArrowUp' })

    // Switch target right (ArrowRight) -> ~/work/deleted-service (missing dir!)
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-alert-hint')`, 'missing dir alert + recovery hint shown')

    const mMissing = await measureOverlay()
    assert.equal(mMissing.hasAlertHint, true, 'missing dir must show actionable recovery hint below error')
    assert.equal(mMissing.headerListAccentLine, false, 'missing-dir: no accent border/shadow line between alert and list')
    assert.equal(mMissing.listBoxShadow, 'none', 'missing-dir: focused listbox must not draw outer box-shadow')
    assert.equal(mMissing.blockedCount, 4, 'installed agents (3) + terminal (1) must be marked .is-blocked when dir is missing')
    for (const f of mMissing.blockedFilters) {
      assert.match(f, /grayscale\(1\)/, `blocked row icon must be grayscaled, got: ${f}`)
    }
    // Pressing digit 1 or Enter while dir is missing must NOT launch!
    state.launched.length = 0
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '1', code: 'Digit1' })
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter' })
    await new Promise((r) => setTimeout(r, 150))
    assert.equal(state.launched.length, 0, 'digit 1 and Enter must be no-op when directory does not exist')

    if (shotDir) {
      const shot = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotDir, 'alma3-missing-dir-desktop-1440-light-zh-CN.png'), Buffer.from(shot.data, 'base64'))
    }

    // Switch target right again -> ~/work/missing-backend (preflight degraded, backend launch returns 400 bad_folder)
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
    await waitFor(`document.querySelector('.quick-new-target-dir')?.textContent?.includes('missing-backend')`, 'switched to missing-backend target')
    await new Promise((r) => setTimeout(r, 200))
    state.launched.length = 0
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '1', code: 'Digit1' })
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-alert')`, 'backend missing-dir error surfaced')
    const backendErrText = await evalJS(`document.querySelector('.dialog.quick-new .quick-new-alert')?.textContent || ''`)
    assert.ok(backendErrText.includes('missing-backend') && backendErrText.includes('不存在'), `expected clear dir-missing error, got: ${backendErrText}`)
    assert.ok(await evalJS(`!!document.querySelector('.dialog.quick-new .quick-new-alert-hint')`), 'backend dir-missing error must also show recovery hint')

    // Esc closes overlay and restores focus back to .list-new-btn
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'Esc closes overlay')
    const focusedClass = await evalJS(`document.activeElement?.className || ''`)
    assert.ok(focusedClass.includes('list-new-btn'), `Esc must restore focus to .list-new-btn, got: ${focusedClass}`)

    // Entry 2: Command Palette (Ctrl+Shift+K on Linux -> "新建智能体")
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'K', code: 'KeyK', modifiers: 10 })
    await waitFor(`!!document.querySelector('.palette')`, 'Ctrl+Shift+K opens Command Palette')
    await evalJS(`(() => {
      const inp = document.querySelector('.palette input');
      if (inp) {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
        setter.call(inp, '新建智能体');
        inp.dispatchEvent(new Event('input', { bubbles: true }));
      }
    })()`)
    await waitFor(`document.querySelector('.palette-list')?.textContent?.includes('Alt+N')`, 'Command Palette shows Alt+N shortcut on New agent item')
    if (shotDir) {
      const shot = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotDir, 'alma3-palette-desktop-1440-light-zh-CN.png'), Buffer.from(shot.data, 'base64'))
    }
    await evalJS(`(() => {
      const rows = [...document.querySelectorAll('.palette-row')];
      const hit = rows.find((r) => r.textContent?.includes('新建智能体'));
      hit?.click();
    })()`)
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'Command Palette New agent opens Quick-New overlay')

    // Test "More options..." handoff into real NewAgentDialog carrying host/dir/kind,
    // plus Findings #6 & #12 (live preflight disables submit on missing dir / missing agent)
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowDown', code: 'ArrowDown' }) // select Codex
    await evalJS(`document.querySelector('.quick-new-more')?.click()`)
    await waitFor(`!document.querySelector('.dialog.quick-new') && !!document.querySelector('.dialog')`, 'More options opens full NewAgentDialog')
    const fullDirVal = await evalJS(`document.querySelector('#new-agent-dir-input')?.value || ''`)
    assert.ok(fullDirVal.includes('payments-gateway-v3'), `full dialog should inherit dir, got: ${fullDirVal}`)
    // Switch dir to deleted-service -> live preflight must show dir error & disable Submit
    await evalJS(`(() => {
      const inp = document.querySelector('#new-agent-dir-input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, '/home/alice/work/deleted-service');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await waitFor(`!!document.querySelector('.dialog button[type="submit"]')?.disabled`, 'NewAgentDialog disables submit when preflight dir is missing')
    const fullWarn = await evalJS(`document.querySelector('.dialog .new-agent-field-err')?.textContent || ''`)
    assert.ok(fullWarn.includes('deleted-service'), `NewAgentDialog should show missing dir error, got: ${fullWarn}`)
    // Restore original dir -> stale missing-dir warning must clear and Submit must re-enable (Finding #12)
    await evalJS(`(() => {
      const inp = document.querySelector('#new-agent-dir-input');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, ${JSON.stringify(fullDirVal)});
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
    await waitFor(`!document.querySelector('.dialog button[type="submit"]')?.disabled && !document.querySelector('.dialog .new-agent-field-err')`, 'NewAgentDialog clears stale dir warning and re-enables submit')
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    await waitFor(`!document.querySelector('.dialog')`, 'close full dialog')

    // Test actual digit '2' (Codex) launch on normal dir + Finding #8 (auto-focus new agent instead of staying on Claude)
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1 })
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-model')`, 'reopen Quick-New for launch test')
    state.launched.length = 0
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '2', code: 'Digit2' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'digit 2 launches and closes overlay')
    assert.equal(state.launched.length, 1, 'digit 2 should send exactly 1 launch request')
    assert.equal(state.launched[0].kind, 'codex', 'digit 2 should launch codex')
    // Verify /agents auto-focused the newly started Codex (URL switches to w-new:p1 and no "already started" toast)
    try {
      await waitFor(
        `new URLSearchParams(location.search).get('pane') === 'w-new:p1'`,
        'Finding #8: Quick-New launch must auto-focus newly started Codex on /agents',
        5000,
      )
    } catch (err) {
      const diag = await evalJS(`({ href: location.href, toasts: [...document.querySelectorAll('.toast, [role="status"]')].map(e => e.textContent), activeTab: document.querySelector('[aria-selected="true"]')?.textContent })`)
      throw new Error(`${err.message} | diag=${JSON.stringify(diag)}`)
    }
    const toastAfterStart = await evalJS(`[...document.querySelectorAll('.toast')].map(e => e.textContent).join(' | ')`)
    assert.ok(!/切换|Switch to it/i.test(toastAfterStart), `Finding #8: should auto-focus instead of only showing toast: ${toastAfterStart}`)

    // =========================================================================
    // B. Full 3x2x2 Real /agents Matrix Checks & Screenshots:
    //    390x844 (mobile New button), 820x1180 (tablet New button), 1440x900 (Alt+N)
    //    x light/dark x zh-CN/en
    // =========================================================================
    const viewports = [
      { name: 'mobile-390', width: 390, height: 844, mobile: true },
      { name: 'tablet-820', width: 820, height: 1180, mobile: true },
      { name: 'desktop-1440', width: 1440, height: 900, mobile: false },
    ]

    for (const vp of viewports) {
      for (const theme of ['light', 'dark']) {
        for (const lang of ['zh-CN', 'en']) {
          // Skip re-shooting desktop-1440/light/zh-CN already captured above unless needed — still assert all cells!
          await loadAgentsPage(vp, theme, lang)

          // Entry point per device class:
          // - Phone & Tablet: open via real pointer tap on ".list-new-btn" (on tablet 820px, open the switcher drawer first via .convo-side-btn)
          // - Desktop: press Alt+N shortcut
          const tapSelector = async (sel) => {
            const pt = await evalJS(`(() => {
              const el = document.querySelector(${JSON.stringify(sel)});
              if (!el) return null;
              const r = el.getBoundingClientRect();
              return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
            })()`)
            if (!pt) return false
            await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x: pt.x, y: pt.y, button: 'left', clickCount: 1 })
            await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x: pt.x, y: pt.y, button: 'left', clickCount: 1 })
            return true
          }
          if (vp.mobile) {
            const hasDirect = await evalJS(`!!document.querySelector('.list-new-btn')`)
            if (!hasDirect) {
              const openedSide = await tapSelector('.convo-side-btn')
              assert.equal(openedSide, true, `${vp.name}/${theme}/${lang}: .convo-side-btn must exist when sidebar is collapsed`)
              await waitFor(`!!document.querySelector('.list-new-btn')`, `${vp.name}/${theme}/${lang}: switcher .list-new-btn`)
              await new Promise((r) => setTimeout(r, 150))
            }
            const clicked = await tapSelector('.list-new-btn')
            assert.equal(clicked, true, `${vp.name}/${theme}/${lang}: real .list-new-btn must exist and open Quick-New`)
          } else {
            await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1 })
          }
          await waitFor(`!!document.querySelector('.dialog.quick-new')`, `${vp.name}/${theme}/${lang}: Quick-New opens`)
          await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-model')`, `${vp.name}/${theme}/${lang}: models loaded`)
          await new Promise((r) => setTimeout(r, 260)) // allow 200ms rise/fade dialog animation to settle

          // Verify initial focus & zero focus-visible ring on touch/pointer open BEFORE expanding any row
          const mInit = await measureOverlay()
          const tag = `${vp.name}/${theme}/${lang}`
          assert.equal(mInit.activeRole, 'listbox', `${tag}: initial focus must be on listbox, got ${mInit.activeClass}`)
          assert.equal(mInit.navFocusVisible, false, `${tag}: "<" target button must NOT show focus ring on open`)
          assert.equal(mInit.headerListAccentLine, false, `${tag}: no accent border/shadow line between header and list`)
          assert.equal(mInit.shellChildrenBetween, 0, `${tag}: no stray element between header and list`)
          assert.equal(mInit.listBoxShadow, 'none', `${tag}: listbox must not show outer box-shadow`)
          if (vp.mobile) {
            assert.equal(mInit.selectedRowOutline, 'none', `${tag}: touch open must NOT show focus outline on row`)
            assert.equal(mInit.listFocusVisible, false, `${tag}: pointer/touch open must NOT trigger :focus-visible ring`)
          } else {
            assert.equal(mInit.selectedRowOutline, 'solid', `${tag}: keyboard Alt+N open should show focus outline on selected row`)
          }

          // Expand uninstalled Devin on desktop/tablet to show full state; keep compact on mobile so all 6 rows are visible
          if (vp.width >= 820) {
            await evalJS(`document.getElementById('qn-opt-devin')?.click()`)
            await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-install')`, `${vp.name}: expand Devin guide`)
          }

          const m = await measureOverlay()
          assert.equal(m.exists, true, `${tag}: dialog missing`)
          assert.equal(m.headerListAccentLine, false, `${tag}: no accent border/shadow line between header and list after interaction`)
          assert.equal(m.listBoxShadow, 'none', `${tag}: listbox must not show outer box-shadow after interaction`)
          assert.equal(m.rowCount, 6, `${tag}: expected 6 rows`)
          assert.equal(m.distinctIcons, 6, `${tag}: distinct agent & terminal icons required`)
          assert.equal(m.dlgOverflowX, false, `${tag}: dialog horizontal overflow`)
          assert.equal(m.docOverflowX, false, `${tag}: document horizontal overflow`)
          assert.equal(m.rowOverflows, 0, `${tag}: row horizontal overflow`)
          assert.equal(m.maxNameLines, 1, `${tag}: agent name wrapped`)
          assert.equal(m.maxModelLines, 1, `${tag}: long model wrapped`)
          assert.equal(m.hostLines, 1, `${tag}: long host wrapped`)
          assert.equal(m.dirLines, 1, `${tag}: long dir wrapped`)
          assert.equal(m.digitsInside, true, `${tag}: digit badge clipped`)
          assert.ok(m.minRowHeight >= 44, `${tag}: row height ${m.minRowHeight} < 44px`)
          assert.ok(m.navMinHit >= 44, `${tag}: nav hit target ${m.navMinHit} < 44px`)
          assert.ok(m.nameContrast >= 4.5, `${tag}: name contrast ${m.nameContrast.toFixed(2)} < 4.5`)
          assert.ok(m.modelContrast >= 4.5, `${tag}: model contrast ${m.modelContrast.toFixed(2)} < 4.5`)
          assert.equal(m.overlayHasScrim, true, `${tag}: backdrop scrim missing`)
          assert.equal(m.midInsideDlg, true, `${tag}: dialog center covered`)
          assert.equal(m.botInsideDlg, true, `${tag}: dialog bottom covered`)
          assert.ok(m.dlgBottom <= m.vpHeight + 1, `${tag}: dialog extends past viewport bottom`)

          if (shotDir) {
            const shot = await cdp('Page.captureScreenshot', { format: 'png' })
            writeFileSync(join(shotDir, `alma3-${vp.name}-${theme}-${lang}.png`), Buffer.from(shot.data, 'base64'))
          }

          // Also capture dark English missing-dir state on desktop
          if (shotDir && vp.name === 'desktop-1440' && theme === 'dark' && lang === 'en') {
            await evalJS(`document.querySelectorAll('.quick-new-nav')[1]?.click()`)
            await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-alert-hint')`, 'dark/en missing-dir alert')
            const md = await measureOverlay()
            assert.equal(md.blockedCount, 4, 'dark/en missing-dir blockedCount must be 4')
            const shot = await cdp('Page.captureScreenshot', { format: 'png' })
            writeFileSync(join(shotDir, 'alma3-missing-dir-desktop-1440-dark-en.png'), Buffer.from(shot.data, 'base64'))
          }
        }
      }
    }

    // =========================================================================
    // C. Phone 390x844 inside an OPEN CONVERSATION (verify bottom sheet sits
    //    cleanly ABOVE the bottom composer without being occluded!)
    // =========================================================================
    const mobileVP = viewports[0]
    for (const [theme, lang] of [
      ['light', 'zh-CN'],
      ['dark', 'en'],
    ]) {
      await loadAgentsPage(mobileVP, theme, lang, { openConvo: true })
      // Establish real touch/pointer interaction on the conversation (as when a mobile user taps a button)
      // before opening the overlay so :focus-visible reflects touch modality.
      await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x: 195, y: 200, button: 'left', clickCount: 1 })
      await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x: 195, y: 200, button: 'left', clickCount: 1 })
      await new Promise((r) => setTimeout(r, 100))
      // Open Quick-New overlay while conversation + bottom composer are active (after pointer interaction)
      await evalJS(`window.dispatchEvent(new Event('corral:open-quick-new'))`)
      await waitFor(`!!document.querySelector('.dialog.quick-new')`, `mobile convo ${theme}/${lang}: Quick-New opens`)
      await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-model')`, `mobile convo ${theme}/${lang}: models loaded`)
      await new Promise((r) => setTimeout(r, 260)) // allow 200ms sheet rise animation to settle

      const mc = await measureOverlay()
      assert.equal(mc.activeRole, 'listbox', `mobile convo ${theme}/${lang}: initial focus must be on listbox, got ${mc.activeClass}`)
      assert.equal(mc.navFocusVisible, false, `mobile convo ${theme}/${lang}: "<" button must NOT show focus ring on open`)
      assert.equal(mc.selectedRowOutline, 'none', `mobile convo ${theme}/${lang}: touch open must NOT show focus ring on row`)
      assert.equal(mc.headerListAccentLine, false, `mobile convo ${theme}/${lang}: no accent border/shadow line between header and list`)
      assert.equal(mc.midInsideDlg, true, `mobile convo ${theme}/${lang}: sheet center occluded`)
      assert.equal(mc.botInsideDlg, true, `mobile convo ${theme}/${lang}: sheet bottom occluded by composer`)
      assert.ok(mc.overlayZ >= mc.composerZ, `mobile convo ${theme}/${lang}: overlay z-index (${mc.overlayZ}) < composer (${mc.composerZ})`)

      if (shotDir) {
        const shot = await cdp('Page.captureScreenshot', { format: 'png' })
        writeFileSync(join(shotDir, `alma3-mobile-390-convo-${theme}-${lang}.png`), Buffer.from(shot.data, 'base64'))
      }
    }

    // =========================================================================
    // D. Review 4 End-to-End Stub Flows (#1, #4, #5, #9)
    // =========================================================================
    // D1 (#4 + #1): Host 3 has both plain shell (s-plain-3) and tmux (s-tmux-3).
    // Quick-New must use s-tmux-3 (not s-plain-3). On tmux attach 429 busy,
    // retrying must NOT call POST /agents a second time.
    console.log('running D1 (#4 + #1)...')
    resetDynamicSessions()
    await loadAgentsPage(desktopVP, 'light', 'zh-CN')
    await evalJS(`localStorage.setItem('corral.u.1.quickNewTargets.v1', ${JSON.stringify(JSON.stringify([{ hostId: 3, hostName: 'tmux-box', dir: '/work/tmux-proj', usedAt: 9000 }]))})`)
    state.launchInfoCalls.length = 0
    state.launched.length = 0
    state.createdSessions.length = 0
    state.failNextTmuxAttachOnce = true
    await evalJS(`window.dispatchEvent(new CustomEvent('corral:open-quick-new'))`)
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'D1: Quick-New opens')
    // Switch target to tmux-box via ArrowRight until host label shows tmux-box
    for (let i = 0; i < 6; i++) {
      const h = await evalJS(`document.querySelector('.quick-new-target-host')?.textContent || ''`)
      if (h === 'tmux-box') break
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
      await new Promise((r) => setTimeout(r, 80))
    }
    await waitFor(`document.querySelector('.quick-new-target-host')?.textContent === 'tmux-box'`, 'D1: selected tmux-box')
    await waitFor(`true`, 'D1: settle')
    await new Promise((r) => setTimeout(r, 250))
    assert.ok(
      state.launchInfoCalls.some((c) => c.sid === 's-tmux-3'),
      `D1 (#4): expected launch-info on s-tmux-3, got: ${JSON.stringify(state.launchInfoCalls)}`,
    )
    assert.ok(
      !state.launchInfoCalls.some((c) => c.sid === 's-plain-3'),
      `D1 (#4): must NOT call launch-info on plain shell s-plain-3, got: ${JSON.stringify(state.launchInfoCalls)}`,
    )
    // First try: POST /agents succeeds, POST /api/sessions attach returns 429 busy
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '2', code: 'Digit2' })
    await waitFor(`!!document.querySelector('.dialog.quick-new .quick-new-alert')`, 'D1 (#1): attach 429 error surfaced')
    assert.equal(state.launched.length, 1, 'D1 (#1): POST /agents called once')
    // Second try: retries ONLY POST /api/sessions attach, NOT POST /agents!
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '2', code: 'Digit2' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'D1 (#1): retry attach succeeds and closes overlay')
    assert.equal(state.launched.length, 1, 'D1 (#1): retry after 429 attach must NOT duplicate POST /agents')
    assert.equal(
      state.createdSessions.filter((x) => x?.open?.name === 'corral-codex-9').length,
      2,
      'D1 (#1): expected 2 attach attempts (first 429, second 201) for the single created tmux session',
    )

    // D2 (#9): Host 4 (fresh-tmux-box) has NO running session, tmux installed.
    // Launching Codex auto-creates tmux session + posts in_session: true returning pane '%2'.
    // /agents must reconcile to the real pane '%2' entry cleanly.
    console.log('running D2 (#9)...')
    resetDynamicSessions()
    await loadAgentsPage(desktopVP, 'light', 'zh-CN')
    await evalJS(`localStorage.setItem('corral.u.1.quickNewTargets.v1', ${JSON.stringify(JSON.stringify([{ hostId: 4, hostName: 'fresh-tmux-box', dir: '/work/auto-tmux', usedAt: 9000 }]))})`)
    state.launched.length = 0
    state.createdSessions.length = 0
    await evalJS(`window.dispatchEvent(new Event('corral:open-quick-new'))`)
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'D2: Quick-New opens')
    for (let i = 0; i < 6; i++) {
      const h = await evalJS(`document.querySelector('.quick-new-target-host')?.textContent || ''`)
      if (h === 'fresh-tmux-box') break
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
      await new Promise((r) => setTimeout(r, 80))
    }
    await waitFor(`document.querySelector('.quick-new-target-host')?.textContent === 'fresh-tmux-box'`, 'D2: selected fresh-tmux-box')
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '2', code: 'Digit2' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'D2 (#9): auto-tmux Codex launched')
    assert.equal(state.launched.length, 1, 'D2 (#9): expected 1 /agents call')
    assert.equal(state.launched[0].in_session, true, 'D2 (#9): expected in_session: true on newly created tmux session')
    assert.equal(state.launched[0].kind, 'codex', 'D2 (#9): expected codex')
    // Verify /agents reconciles the arriving pane '%2' entry to the live row (not stuck on provisional)
    await waitFor(
      `document.body.innerText.includes('Auto tmux codex reconciled')`,
      'D2 (#9): /agents must reconcile auto-created tmux in_session pane %2 into live row',
      6000,
    )

    // D3 (#5): Terminal with no running mux session:
    // (a) mux-capable host (fresh-tmux-box) in /work/project -> creates mux + calls POST /agents { kind: 'terminal', dir: '/work/project' }
    console.log('running D3a (#5 mux)...')
    resetDynamicSessions()
    await loadAgentsPage(desktopVP, 'light', 'zh-CN')
    await evalJS(`localStorage.setItem('corral.u.1.quickNewTargets.v1', ${JSON.stringify(JSON.stringify([{ hostId: 4, hostName: 'fresh-tmux-box', dir: '/work/project', usedAt: 9500 }, { hostId: 5, hostName: 'plain-only-box', dir: '/work/ignored-dir', usedAt: 9000 }]))})`)
    state.launched.length = 0
    state.createdSessions.length = 0
    await evalJS(`window.dispatchEvent(new Event('corral:open-quick-new'))`)
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'D3a: Quick-New opens')
    for (let i = 0; i < 6; i++) {
      const h = await evalJS(`document.querySelector('.quick-new-target-host')?.textContent || ''`)
      if (h === 'fresh-tmux-box') break
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
      await new Promise((r) => setTimeout(r, 80))
    }
    await waitFor(`document.querySelector('.quick-new-target-host')?.textContent === 'fresh-tmux-box'`, 'D3a: selected fresh-tmux-box')
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '6', code: 'Digit6' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'D3a (#5): Terminal launched via mux')
    assert.equal(state.launched.length, 1, 'D3a (#5): mux-capable host should create mux and launch terminal via /agents so dir is respected')
    assert.equal(state.launched[0].kind, 'terminal', 'D3a (#5): expected kind=terminal')
    assert.equal(state.launched[0].dir, '/work/project', 'D3a (#5): expected /work/project preserved')

    // (b) plain-shell-only host (plain-only-box) in /work/ignored-dir -> opens plain shell and records '~/' in MRU
    console.log('running D3b (#5 plain shell)...')
    resetDynamicSessions()
    await loadAgentsPage(desktopVP, 'light', 'zh-CN')
    await evalJS(`localStorage.setItem('corral.u.1.quickNewTargets.v1', ${JSON.stringify(JSON.stringify([{ hostId: 5, hostName: 'plain-only-box', dir: '/work/ignored-dir', usedAt: 9500 }]))})`)
    state.launched.length = 0
    state.createdSessions.length = 0
    await evalJS(`window.dispatchEvent(new Event('corral:open-quick-new'))`)
    await waitFor(`!!document.querySelector('.dialog.quick-new')`, 'D3b: Quick-New opens')
    for (let i = 0; i < 6; i++) {
      const h = await evalJS(`document.querySelector('.quick-new-target-host')?.textContent || ''`)
      if (h === 'plain-only-box') break
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
      await new Promise((r) => setTimeout(r, 80))
    }
    await waitFor(`document.querySelector('.quick-new-target-host')?.textContent === 'plain-only-box'`, 'D3b: selected plain-only-box')
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '6', code: 'Digit6' })
    await waitFor(`!document.querySelector('.dialog.quick-new')`, 'D3b (#5): plain shell terminal launched')
    assert.equal(state.launched.length, 0, 'D3b (#5): plain-only host opens plain shell without /agents')
    assert.equal(state.createdSessions.at(-1)?.open?.kind, 'shell', 'D3b (#5): expected open.kind=shell')
    const savedMRU = await evalJS(`JSON.parse(localStorage.getItem('corral.u.1.quickNewTargets.v1') || '[]')`)
    assert.equal(savedMRU[0]?.hostId, 5, 'D3b (#5): MRU head should be host 5')
    assert.equal(savedMRU[0]?.dir, '~/', `D3b (#5): plain shell must record '~/' in MRU, not ignored dir; got ${savedMRU[0]?.dir}`)

    console.log('alma3 real /agents layout & interaction checks (390/820/1440 x light/dark x zh-CN/en + 3 entry points + Review4 E2E): ok')
  } finally {
    try { ws?.close() } catch {}
    try { proc.kill('SIGTERM') } catch {}
    await new Promise((r) => {
      const t = setTimeout(r, 1500)
      proc.once('exit', () => { clearTimeout(t); r() })
    })
    server.close()
    server.closeAllConnections?.()
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch {}
  }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  console.log('SKIP alma3 layout checks: requires headless Chromium + global WebSocket (Node 22+ or --experimental-websocket)')
  process.exit(0)
}
await runBrowserChecks(bin)
