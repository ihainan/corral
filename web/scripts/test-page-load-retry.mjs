import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { appDist } from './app-dist.mjs'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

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
      /* ignore */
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
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
}

async function openCdpSocket(wsUrl) {
  if (typeof WebSocket === 'function') {
    const ws = new WebSocket(wsUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (e) => rej(new Error(`CDP open error: ${e?.message}`)), { once: true })
    })
    return {
      send: (text) => ws.send(text),
      onMessage: (fn) => ws.addEventListener('message', (ev) => fn(String(ev.data))),
      close: () => ws.close(),
    }
  }
  const u = new URL(wsUrl)
  const key = randomBytes(16).toString('base64')
  const socket = await new Promise((res, rej) => {
    const req = http.request({
      host: u.hostname,
      port: Number(u.port),
      path: u.pathname + u.search,
      headers: {
        Connection: 'Upgrade',
        Upgrade: 'websocket',
        'Sec-WebSocket-Key': key,
        'Sec-WebSocket-Version': '13',
      },
    })
    req.on('upgrade', (_res, sock, head) => {
      if (head && head.length) sock.unshift(head)
      res(sock)
    })
    req.on('error', rej)
    req.end()
  })
  const listeners = []
  let buf = Buffer.alloc(0)
  let fragChunks = []
  const writeFrame = (opcode, payload) => {
    const mask = randomBytes(4)
    const len = payload.length
    let header
    if (len < 126) {
      header = Buffer.alloc(6)
      header[0] = 0x80 | opcode
      header[1] = 0x80 | len
      mask.copy(header, 2)
    } else if (len < 65536) {
      header = Buffer.alloc(8)
      header[0] = 0x80 | opcode
      header[1] = 0x80 | 126
      header.writeUInt16BE(len, 2)
      mask.copy(header, 4)
    } else {
      header = Buffer.alloc(14)
      header[0] = 0x80 | opcode
      header[1] = 0x80 | 127
      header.writeBigUInt64BE(BigInt(len), 2)
      mask.copy(header, 10)
    }
    const masked = Buffer.allocUnsafe(len)
    for (let i = 0; i < len; i++) masked[i] = payload[i] ^ mask[i & 3]
    socket.write(Buffer.concat([header, masked]))
  }
  socket.on('data', (chunk) => {
    buf = Buffer.concat([buf, chunk])
    while (buf.length >= 2) {
      const fin = (buf[0] & 0x80) !== 0
      const opcode = buf[0] & 0x0f
      const masked = (buf[1] & 0x80) !== 0
      let len = buf[1] & 0x7f
      let offset = 2
      if (len === 126) {
        if (buf.length < 4) return
        len = buf.readUInt16BE(2)
        offset = 4
      } else if (len === 127) {
        if (buf.length < 10) return
        len = Number(buf.readBigUInt64BE(2))
        offset = 10
      }
      if (masked) offset += 4
      if (buf.length < offset + len) return
      const data = buf.subarray(offset, offset + len)
      buf = buf.subarray(offset + len)
      if (opcode === 0x9) {
        writeFrame(0xa, data)
      } else if (opcode === 0x8) {
        socket.end()
      } else if (opcode === 0x1 || opcode === 0x0) {
        fragChunks.push(data)
        if (fin) {
          const text = Buffer.concat(fragChunks).toString('utf8')
          fragChunks = []
          for (const fn of listeners) fn(text)
        }
      }
    }
  })
  return {
    send: (text) => writeFrame(0x1, Buffer.from(text, 'utf8')),
    onMessage: (fn) => listeners.push(fn),
    close: () => socket.destroy(),
  }
}

async function openCdp(wsUrl) {
  const ws = await openCdpSocket(wsUrl)
  let nextId = 1
  const pending = new Map()
  ws.onMessage((raw) => {
    const msg = JSON.parse(raw)
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) p.rej(new Error(msg.error.message || JSON.stringify(msg.error)))
      else p.res(msg.result)
    }
  })
  const send = (method, params = {}) =>
    new Promise((res, rej) => {
      const id = nextId++
      pending.set(id, { res, rej })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const evalJs = async (expression) => {
    const out = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
    if (out.exceptionDetails) {
      throw new Error(out.exceptionDetails.exception?.description || out.exceptionDetails.text)
    }
    return out.result?.value
  }
  return { send, evalJs, close: () => ws.close() }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

async function waitFor(label, fn, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs
  let lastErr = null
  while (Date.now() < deadline) {
    try {
      const val = await fn()
      if (val) return val
    } catch (e) {
      lastErr = e
    }
    await sleep(60)
  }
  throw new Error(`Timed out waiting for ${label}${lastErr ? `: ${lastErr.message}` : ''}`)
}

const HOST_1 = {
  id: 1,
  name: 'prod-box-01',
  address: '10.0.0.11',
  port: 22,
  username: 'alice',
  auth: 'key',
  credential_id: 1,
  jump_host_id: null,
  persistence: 'herdr',
  tmux_session: '',
  herdr_session: '',
  created_at: 1700000000,
  updated_at: 1700000000,
  last_connected_at: 1700000100,
  version: 1,
  host_key_trusted: true,
  caps: {
    probed_at: Math.floor(Date.now() / 1000),
    probe_error: '',
    os: 'linux',
    arch: 'amd64',
    herdr: true,
    tmux: true,
    claude: true,
    codex: true,
    opencode: false,
    devin: false,
    agy: false,
    pi: false,
    code_server: false,
    shell: '/bin/bash',
  },
}

const NOW_SEC = Math.floor(Date.now() / 1000)

function fixtureFor(pathname) {
  switch (pathname) {
    case '/api/bootstrap':
      return {
        version: 'v0.2.0-test',
        commit: 'test',
        instance: 'inst-page-retry',
        setup_needed: false,
        default_language: 'zh-CN',
        forwarding: false,
        code: false,
        upload_max_bytes: 1048576,
        recording: false,
        recordings: false,
        local_login: 'all',
        exited_agents: false,
        oidc: { enabled: true, button: 'SSO' },
        personal_access_tokens: true,
        user: {
          id: 7,
          username: 'alice',
          display_name: 'Alice Admin',
          role: 'admin',
          has_password: true,
          totp: false,
          must_change_password: false,
          mfa_required: false,
        },
      }
    case '/api/sessions':
      return [
        {
          id: 'sess-retry-1',
          host_id: 1,
          host_name: 'prod-box-01',
          persistence: 'tmux',
          mux_session: 'dev-session',
          display_name: 'dev-session',
          state: 'running',
          created_at: NOW_SEC - 100,
        },
      ]
    case '/api/hosts':
      return [HOST_1]
    case '/api/hosts/1':
      return HOST_1
    case '/api/credentials':
      return [{ id: 1, name: 'deploy-ed25519', fingerprint: 'SHA256:abc', created_at: NOW_SEC - 1000 }]
    case '/api/shared':
      return []
    case '/api/admin/users':
      return [
        {
          id: 7,
          username: 'alice',
          display_name: 'Alice Admin',
          role: 'admin',
          disabled: false,
          totp: true,
          has_password: true,
          open_sessions: 1,
          created_at: NOW_SEC - 5000,
        },
        {
          id: 8,
          username: 'bob',
          display_name: 'Bob Builder',
          role: 'member',
          disabled: false,
          totp: false,
          has_password: true,
          open_sessions: 0,
          created_at: NOW_SEC - 4000,
        },
      ]
    case '/api/admin/users/7':
      return {
        id: 7,
        username: 'alice',
        display_name: 'Alice Admin',
        role: 'admin',
        disabled: false,
        totp: true,
        has_password: true,
        open_sessions: 1,
        active_tokens: 1,
        active_logins: 1,
        open_forwards: 0,
        open_code: 0,
        hosts_count: 1,
        created_at: NOW_SEC - 5000,
        sessions: [],
        tokens: [],
        recent_audit: [],
      }
    case '/api/admin/sessions':
      return [
        {
          id: 'adm-sess-1',
          user_id: 7,
          username: 'alice',
          user_display_name: 'Alice Admin',
          host_name: 'admin-sess-host-01',
          persistence: 'tmux',
          mux_session: 'admin-sess-01',
          state: 'running',
          created_at: NOW_SEC - 200,
          last_activity_at: NOW_SEC - 5,
        },
      ]
    case '/api/admin/invites':
      return [
        {
          id: 'inv-11',
          role: 'member',
          status: 'unused',
          note: 'invite-for-charlie',
          created_by: 7,
          created_by_username: 'alice',
          created_by_display_name: 'Alice Admin',
          created_at: NOW_SEC - 300,
          expires_at: NOW_SEC + 86400,
        },
      ]
    case '/api/admin/tokens':
      return [
        {
          id: 21,
          user_id: 7,
          username: 'alice',
          user_display_name: 'Alice Admin',
          name: 'ci-deploy-token',
          prefix: 'crl_abc',
          scope: 'read',
          status: 'active',
          created_at: NOW_SEC - 600,
          last_used_at: 0,
          expires_at: NOW_SEC + 86400,
        },
      ]
    case '/api/admin/audit':
      return [
        {
          id: 31,
          ts: NOW_SEC - 30,
          user_id: 7,
          username: 'alice',
          action: 'host.create',
          target: 'audit-target-01',
          ip: '127.0.0.1',
          detail: {},
        },
      ]
    case '/api/admin/reply-refusals':
      return {
        records: [
          {
            id: 41,
            at: new Date((NOW_SEC - 40) * 1000).toISOString(),
            user_id: 7,
            host_id: 1,
            host_name: 'refusal-host-01',
            pane: '%1',
            agent: 'claude',
            agent_version: '2.1.340',
            gate_type: 'semantic',
            stage: 'verify',
            reason: 'prompt_changed',
            error_code: 'prompt_changed',
            error_message: 'Screen changed before reply',
            parser_version: 1,
            keys_sent: 0,
            cols: 100,
            rows: 30,
          },
        ],
        by_reason: { prompt_changed: 1 },
        hosts: ['refusal-host-01'],
        agents: ['claude'],
        retention_days: 14,
        retention_hours: 336,
        max_records: 1000,
        dropped: 0,
        total: 1,
      }
    case '/api/admin/screen-fallbacks':
      return {
        records: [
          {
            shape_hash: 'fbhash0011223344',
            agent: 'claude',
            agent_version: 'fallback-ver-01',
            rule: 'ask_unrecognized',
            fail_line: 12,
            fail_index: 2,
            fail_shape: 'fallback-shape-sample-01',
            lines: 24,
            hit_count: 5,
            user_count: 1,
            first_seen_at: new Date((NOW_SEC - 3600) * 1000).toISOString(),
            last_seen_at: new Date((NOW_SEC - 60) * 1000).toISOString(),
            last_host_name: 'fallback-host-01',
          },
        ],
        agents: ['claude'],
        rules: ['ask_unrecognized'],
        by_rule: { ask_unrecognized: 1 },
        by_agent: { claude: 1 },
        total_hits: 5,
        retention_days: 14,
        max_records: 1000,
        dropped: 0,
        total: 1,
      }
    case '/api/admin/settings':
      return {
        settings: [],
        status: {
          disk_usage_bytes: 1024,
          disk_status: 'ok',
        },
      }
    case '/api/admin/security-policy':
      return {
        require_totp: false,
        forbid_saved_password: false,
        current_admin_can_require_totp: true,
        users_without_totp: 0,
      }
    case '/api/push':
      return {
        enabled: true,
        public_key: 'BEl62iUYgUivxIkv69yViEuiBIa-Ib9-SkvMeAtA3LFgDzkrxZJjSgSnfckjBJuBkr3qBUYIHBQFLXYp5Nksh8U',
        webhooks: true,
        webhook_origins: ['https://hooks.example.com'],
      }
    case '/api/push/webhook':
      return {
        enabled: true,
        configured: true,
        channel: 'custom',
        masked_url: 'https://hooks.example.com/notify',
        server_url: 'https://hooks.example.com',
        has_secret: false,
        has_topic: false,
        webhook_origins: ['https://hooks.example.com'],
      }
    case '/api/push/deliveries':
      return {
        items: [
          {
            id: 51,
            created_at: NOW_SEC - 20,
            channel: 'webhook',
            target: 'hooks.example.com',
            kind: 'done',
            status: 'sent',
            title: 'Build finished on prod-box-01',
            reason: '',
          },
        ],
      }
    case '/api/speech/user-connection':
      return {
        source: 'user',
        allow_user: true,
        org_configured: false,
        configured: true,
        base_url: 'https://speech.example.com/v1',
        model: 'whisper-large-v3',
        language: 'zh',
        terms: '',
      }
    case '/api/me/translate':
      return {
        enabled: true,
        mode: 'translate',
        target_lang: 'zh-CN',
        aux_source: 'user',
        active_source: 'user',
        active_model: 'gpt-4o-mini',
        org_aux: { configured: false, allow_user: true },
        base_url: 'https://llm.example.com/v1',
        model: 'gpt-4o-mini',
        has_key: true,
      }
    case '/api/me':
      return {
        id: 7,
        username: 'alice',
        display_name: 'Alice Admin',
        role: 'admin',
        has_password: true,
        totp: false,
        sso: [{ issuer: 'https://idp.example.com', subject: 'sub-7', username_hint: 'alice@sso.example.com' }],
      }
    case '/api/me/totp':
      return {
        on: true,
        recovery_left: 6,
        required: false,
      }
    case '/api/me/tokens':
      return [
        {
          id: 61,
          name: 'my-laptop-pat',
          prefix: 'crl_pat1',
          scope: 'read',
          status: 'active',
          created_at: NOW_SEC - 1000,
          last_used_at: 0,
          expires_at: NOW_SEC + 86400,
        },
      ]
    case '/api/subscriptions':
      return {
        items: [
          {
            provider: 'claude',
            account_key: 'acct-1',
            account_label: 'alice@example.com',
            plan: 'Claude Max',
            host_id: 1,
            host_name: 'prod-box-01',
            hosts: [{ host_id: 1, host_name: 'prod-box-01', seen_at: NOW_SEC - 10 }],
            quota: {
              known: true,
              plan: 'Claude Max',
              updated_at: NOW_SEC - 10,
              five_hour: { used: 25, resets_at: NOW_SEC + 3600 },
            },
            updated_at: NOW_SEC - 10,
            seen_at: NOW_SEC - 10,
            can_refresh: true,
          },
        ],
      }
    case '/api/corrald/notices':
      return { notices: [], scope_changes: [] }
    case '/api/corrald/hints':
      return { hint: null, generation: 1 }
    case '/api/corrald/policy':
      return { allowed: true, locked_by_env: false }
    case '/api/hosts/1/corrald':
      return { state: 'off', running: null, users: null, consent: null, op: null, caps: null, scope_change: null, error: null, admin_disabled: false, files: [] }
    default:
      return {}
  }
}

// Table of pages/sections that MUST self-heal after 2 consecutive 503 failures
// with zero user clicks and bounded request counts across 390, 820, and 1440 widths.
const RECOVERY_CASES = [
  { name: 'terminals-entry', path: '/t', endpoint: '/api/sessions', minWidth: 700, expectText: 'dev-session', maxReqs: 7 },
  { name: 'host-edit-sessions', path: '/hosts/1/edit', endpoint: '/api/sessions', expectText: 'prod-box-01', maxReqs: 4 },
  { name: 'host-diagnostics', path: '/hosts/1/diagnostics', endpoint: '/api/hosts/1', expectText: 'prod-box-01', maxReqs: 4 },
  { name: 'admin-users', path: '/admin/users?tab=users', endpoint: '/api/admin/users', expectText: 'Bob Builder', maxReqs: 4 },
  { name: 'admin-sessions', path: '/admin/users?tab=sessions', endpoint: '/api/admin/sessions', expectText: 'admin-sess-host-01', maxReqs: 4 },
  { name: 'admin-invites', path: '/admin/users?tab=invites', endpoint: '/api/admin/invites', expectText: 'invite-for-charlie', maxReqs: 4 },
  { name: 'admin-tokens', path: '/admin/users?tab=tokens', endpoint: '/api/admin/tokens', expectText: 'ci-deploy-token', maxReqs: 4 },
  { name: 'admin-audit', path: '/admin/audit', endpoint: '/api/admin/audit', expectText: 'audit-target-01', maxReqs: 4 },
  { name: 'admin-refusals', path: '/admin/audit?tab=refusals', endpoint: '/api/admin/reply-refusals', expectText: 'refusal-host-01', maxReqs: 4 },
  { name: 'admin-fallbacks', path: '/admin/audit?tab=fallbacks', endpoint: '/api/admin/screen-fallbacks', expectText: 'fallback-ver-01', maxReqs: 4 },
  { name: 'admin-user-detail', path: '/admin/users/7', endpoint: '/api/admin/users/7', expectText: 'Alice Admin', maxReqs: 4 },
  { name: 'admin-sysconf', path: '/settings/sysconf', endpoint: '/api/admin/settings', expectSelector: '.settings-group, .sysconf-home, [data-sysconf-root], main', maxReqs: 4 },
  { name: 'settings-notifications-push', path: '/settings/notifications', endpoint: '/api/push', expectSelector: '[data-setting-item="pushDevice"], [data-setting-item="notifications"]', maxReqs: 4 },
  { name: 'settings-notifications-webhook', path: '/settings/notifications/webhook', endpoint: '/api/push/webhook', expectText: 'https://hooks.example.com/notify', maxReqs: 4 },
  { name: 'settings-notifications-deliveries', path: '/settings/notifications/deliveries', endpoint: '/api/push/deliveries', expectText: 'Build finished on prod-box-01', maxReqs: 4 },
  { name: 'settings-chat-speech', path: '/settings/chat/speech', endpoint: '/api/speech/user-connection', expectText: 'whisper-large-v3', maxReqs: 4 },
  { name: 'settings-chat-translate', path: '/settings/chat/translate', endpoint: '/api/me/translate', expectText: 'gpt-4o-mini', maxReqs: 4 },
  { name: 'settings-account-sso', path: '/settings/account', endpoint: '/api/me', expectText: 'alice@sso.example.com', maxReqs: 4 },
  { name: 'settings-account-totp', path: '/settings/account', endpoint: '/api/me/totp', expectText: '6', maxReqs: 4 },
  { name: 'settings-account-tokens', path: '/settings/account/tokens', endpoint: '/api/me/tokens', expectText: 'my-laptop-pat', maxReqs: 4 },
  { name: 'subscriptions', path: '/subscriptions', endpoint: '/api/subscriptions', expectText: 'Claude Max', maxReqs: 4 },
]

// Table of 403/404 responses that MUST NOT auto-retry (request count stays at 1).
const NO_RETRY_CASES = [
  { name: 'host-diagnostics-404', path: '/hosts/999/diagnostics', endpoint: '/api/hosts/999', status: 404 },
  { name: 'admin-users-403', path: '/admin/users?tab=users', endpoint: '/api/admin/users', status: 403 },
  { name: 'admin-user-detail-404', path: '/admin/users/999', endpoint: '/api/admin/users/999', status: 404 },
  { name: 'settings-tokens-403', path: '/settings/account/tokens', endpoint: '/api/me/tokens', status: 403 },
]

const WIDTHS = [
  { w: 390, h: 844 },
  { w: 820, h: 1024 },
  { w: 1440, h: 900 },
]

async function main() {
  const bin = findChromium()
  if (!bin) throw new Error('Chromium binary not found')
  const distDir = await appDist()
  const indexHtml = readFileSync(join(distDir, 'index.html'))

  const cacheBase = join(webDir, 'node_modules', '.cache', 'page-load-retry-test')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  let activeRule = null // { endpoint, failCount, status, count }
  let webhookMock = null // R3 #1 stateful webhook mock enforcing notify_channels.go version rules
  let appServer = null
  let proc = null
  let cdp = null

  try {
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      const sendJson = (obj, status = 200) => {
        res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store', Connection: 'close' })
        res.end(JSON.stringify(obj))
      }
      if (p.startsWith('/api/')) {
        if (webhookMock && p === '/api/push/webhook') {
          if (req.method === 'DELETE') {
            let raw = ''
            req.on('data', (c) => (raw += c))
            req.on('end', () => {
              const body = raw ? JSON.parse(raw) : {}
              if (webhookMock.hasSaved && typeof body.version === 'number' && body.version !== webhookMock.version) {
                return sendJson({ error: 'settings_conflict', message: 'settings_conflict' }, 409)
              }
              webhookMock.hasSaved = false
              webhookMock.version = 0
              webhookMock.failGetAfterDelete = true
              return sendJson({ ok: true })
            })
            return
          }
          if (req.method === 'PUT') {
            let raw = ''
            req.on('data', (c) => (raw += c))
            req.on('end', () => {
              const body = raw ? JSON.parse(raw) : {}
              webhookMock.lastPutBody = body
              if (typeof body.version === 'number') {
                if (body.version === 0 && webhookMock.hasSaved) {
                  return sendJson({ error: 'settings_conflict', message: 'settings_conflict' }, 409)
                }
                if (body.version > 0 && (!webhookMock.hasSaved || webhookMock.version !== body.version)) {
                  return sendJson({ error: 'settings_conflict', message: 'settings_conflict' }, 409)
                }
              }
              webhookMock.hasSaved = true
              webhookMock.version = (webhookMock.version || 0) + 1
              return sendJson({
                enabled: true,
                webhook_origins: ['https://hooks.example.com'],
                channel_allowed: { generic: true },
                configured: true,
                channel: body.channel || 'generic',
                masked_url: body.url || 'https://hooks.example.com/new',
                server_url: '',
                chat_id: '',
                has_url: true,
                has_topic: false,
                has_secret: false,
                legacy: false,
                version: webhookMock.version,
              })
            })
            return
          }
          if (req.method === 'GET') {
            if (webhookMock.failGetAfterDelete) {
              return sendJson({ error: 'restarting', message: 'restarting' }, 503)
            }
            return sendJson({
              enabled: true,
              webhook_origins: ['https://hooks.example.com'],
              channel_allowed: { generic: true },
              configured: webhookMock.hasSaved,
              channel: 'generic',
              masked_url: webhookMock.hasSaved ? 'https://hooks.example.com/old' : '',
              server_url: '',
              chat_id: '',
              has_url: webhookMock.hasSaved,
              has_topic: false,
              has_secret: false,
              legacy: false,
              version: webhookMock.hasSaved ? webhookMock.version : 0,
            })
          }
        }
        if (activeRule && p === activeRule.endpoint && req.method === 'GET') {
          activeRule.count++
          if (activeRule.status) {
            return sendJson({ error: activeRule.status === 404 ? 'not_found' : 'forbidden', message: 'denied' }, activeRule.status)
          }
          if (activeRule.count <= activeRule.failCount) {
            return sendJson({ error: 'restarting', message: 'restarting' }, 503)
          }
        }
        return sendJson(fixtureFor(p))
      }
      const rel = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
      const full = join(distDir, rel)
      if (existsSync(full) && !rel.endsWith('/')) {
        const body = readFileSync(full)
        res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(full)] || 'application/octet-stream' })
        res.end(body)
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(indexHtml)
    })

    await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
    const { port } = appServer.address()
    const baseUrl = `http://127.0.0.1:${port}`

    proc = spawn(bin, [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${chromeUserDataDir}`,
      'about:blank',
    ], { stdio: ['ignore', 'pipe', 'pipe'] })

    const wsBase = await new Promise((res, rej) => {
      let stderr = ''
      const timer = setTimeout(() => rej(new Error(`Chrome launch timeout: ${stderr}`)), 15000)
      proc.stderr.on('data', (chunk) => {
        stderr += String(chunk)
        const m = /DevTools listening on (ws:\/\/\S+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          res(m[1])
        }
      })
      proc.on('exit', (code) => {
        clearTimeout(timer)
        rej(new Error(`Chrome exited ${code}: ${stderr}`))
      })
    })
    const debugPort = Number(new URL(wsBase).port)
    const target = await waitPageTarget(debugPort)
    cdp = await openCdp(target.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')
    await cdp.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `window.__corralLoadRetry = { silentDelaysMs: [50, 100, 150], maxDelayMs: 300, jitter: 0 };`,
    })

    const failures = []

    for (const vp of WIDTHS) {
      await cdp.send('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: 1,
        mobile: vp.w < 700,
      })
      await waitViewportReady(cdp.evalJs, vp.w, vp.h, { mobile: vp.w < 700 })

      for (const tc of RECOVERY_CASES) {
        if (tc.minWidth && vp.w < tc.minWidth) continue
        activeRule = { endpoint: tc.endpoint, failCount: 2, status: 0, count: 0 }
        try {
          await cdp.send('Page.navigate', { url: 'about:blank' })
          await sleep(20)
          await cdp.send('Page.navigate', { url: `${baseUrl}${tc.path}` })
          await waitFor(`${tc.name}@${vp.w} recovery`, async () => {
            if (activeRule.count < 3) return false
            return cdp.evalJs(`(() => {
              const hasErr = Boolean(document.querySelector('.inline-error'))
              if (hasErr) return false
              const text = (document.body?.innerText || '') + ' ' + Array.from(document.querySelectorAll('input')).map((i) => i.value).join(' ')
              const okText = ${JSON.stringify(tc.expectText || '')} ? text.includes(${JSON.stringify(tc.expectText || '')}) : true
              const okSel = ${JSON.stringify(tc.expectSelector || '')} ? Boolean(document.querySelector(${JSON.stringify(tc.expectSelector || '')})) : true
              return okText && okSel
            })()`)
          }, 2500)
          // Wait briefly to confirm request count stays bounded (no runaway loop).
          await sleep(250)
          assert.ok(
            activeRule.count >= 3 && activeRule.count <= tc.maxReqs,
            `${tc.name}@${vp.w}: expected 3..${tc.maxReqs} reqs, got ${activeRule.count}`,
          )
        } catch (err) {
          failures.push(`${tc.name}@${vp.w}: ${err.message} (reqs=${activeRule.count})`)
          if (process.env.FAIL_FAST && failures.length >= 3) break
        }
      }
      if (process.env.FAIL_FAST && failures.length >= 3) break
    }

    // 403 / 404 must NOT auto-retry (request count must remain 1).
    await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
    for (const tc of NO_RETRY_CASES) {
      activeRule = { endpoint: tc.endpoint, failCount: 99, status: tc.status, count: 0 }
      try {
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        await cdp.send('Page.navigate', { url: `${baseUrl}${tc.path}` })
        await waitFor(`${tc.name} initial request`, () => activeRule.count >= 1, 2000)
        await sleep(500)
        assert.equal(activeRule.count, 1, `${tc.name}: status ${tc.status} must not retry (got ${activeRule.count})`)
      } catch (err) {
        failures.push(`${tc.name}: ${err.message} (reqs=${activeRule.count})`)
      }
    }

    // Round 2 #10: desktop /settings/notifications must call GET /api/push only once.
    {
      activeRule = { endpoint: '/api/push', failCount: 0, status: 0, count: 0 }
      try {
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        await cdp.send('Page.navigate', { url: `${baseUrl}/settings/notifications` })
        await waitFor('desktop-push-single-fetch', () => activeRule.count >= 1, 2000)
        await sleep(400)
        assert.equal(activeRule.count, 1, `#10: desktop /settings/notifications must fetch /api/push once, got ${activeRule.count}`)
      } catch (err) {
        failures.push(`round2-#10-single-push: ${err.message} (reqs=${activeRule.count})`)
      }
    }

    // Round 2 #9: /settings/sysconf/security must call GET /api/admin/security-policy only once.
    {
      activeRule = { endpoint: '/api/admin/security-policy', failCount: 0, status: 0, count: 0 }
      try {
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        await cdp.send('Page.navigate', { url: `${baseUrl}/settings/sysconf/security` })
        await waitFor('security-policy-single-fetch', () => activeRule.count >= 1, 2000)
        await sleep(400)
        assert.equal(activeRule.count, 1, `#9: /settings/sysconf/security must fetch /api/admin/security-policy once, got ${activeRule.count}`)
      } catch (err) {
        failures.push(`round2-#9-single-security-policy: ${err.message} (reqs=${activeRule.count})`)
      }
    }

    // Round 2 #6: switching filter on /admin/audit?tab=refusals when next GET fails must hide old rows and show LoadError.
    {
      activeRule = { endpoint: '/api/admin/reply-refusals', failCount: 0, status: 0, count: 0 }
      try {
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        await cdp.send('Page.navigate', { url: `${baseUrl}/admin/audit?tab=refusals` })
        await waitFor('refusals-initial', async () => {
          return cdp.evalJs(`(document.body?.innerText || '').includes('refusal-host-01')`)
        }, 2500)
        // Now make subsequent GET /api/admin/reply-refusals fail with 403 and switch filter.
        activeRule = { endpoint: '/api/admin/reply-refusals', failCount: 99, status: 403, count: 0 }
        const clicked = await cdp.evalJs(`(() => {
          const btn = Array.from(document.querySelectorAll('button')).find(
            (b) =>
              (b.textContent || '').includes('prompt_changed') ||
              b.getAttribute('data-reason') === 'prompt_changed' ||
              (b.title || '').includes('prompt_changed'),
          )
          if (!btn) return false
          btn.click()
          return true
        })()`)
        assert.equal(clicked, true, '#6: expected refusal reason filter button to exist')
        await waitFor('refusals-filter-error', async () => {
          return cdp.evalJs(`(() => {
            const hasErr = Boolean(document.querySelector('.inline-error'))
            const tableRows = document.querySelectorAll('tbody tr').length
            return hasErr && tableRows === 0
          })()`)
        }, 2500)
      } catch (err) {
        failures.push(`round2-#6-refusals-filter-clear: ${err.message} (reqs=${activeRule.count})`)
      }
    }

    // Round 3 #1: delete webhook -> follow-up GET fails -> immediately save new config without 409 settings_conflict.
    {
      activeRule = null
      webhookMock = { hasSaved: true, version: 5, failGetAfterDelete: false, lastPutBody: null }
      try {
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        await cdp.send('Page.navigate', { url: `${baseUrl}/settings/notifications/webhook` })
        await waitFor('webhook-initial-saved', () =>
          cdp.evalJs(`(document.body?.innerText || '').includes('https://hooks.example.com/old')`),
          2500,
        )
        // Click delete button, then confirm in dialog.
        const openedDel = await cdp.evalJs(`(() => {
          const btn = Array.from(document.querySelectorAll('button')).find((b) => /清空|清除|删除|Clear|Remove|Delete/.test(b.textContent || ''))
          if (!btn) return false
          btn.click()
          return true
        })()`)
        assert.equal(openedDel, true, 'R3 #1: expected webhook delete button')
        await waitFor('webhook-delete-confirm', () =>
          cdp.evalJs(`Boolean(document.querySelector('.dialog .btn-danger'))`),
          2000,
        )
        await cdp.evalJs(`document.querySelector('.dialog .btn-danger')?.click()`)
        await waitFor('webhook-deleted-locally', () => webhookMock.hasSaved === false, 2000)
        // The page clears its form when the answer arrives; until then the dialog covers it.
        await waitFor('webhook-delete-dialog-closed', () =>
          cdp.evalJs(`!document.querySelector('.dialog') && !(document.body?.innerText || '').includes('https://hooks.example.com/old')`),
          4000,
        )

        // Immediately enter a new URL while follow-up GET keeps failing (503) and save.
        await cdp.evalJs(`(() => {
          const inp = document.querySelector('input[type="url"], input[id*="webhook"], input[placeholder*="https://"]')
          if (!inp) throw new Error('webhook URL input not found')
          const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
          setter.call(inp, 'https://hooks.example.com/recreated')
          inp.dispatchEvent(new Event('input', { bubbles: true }))
        })()`)
        await waitFor('webhook-save-enabled', () =>
          cdp.evalJs(`(() => {
            const btn = document.querySelector('form button[type="submit"]')
            return Boolean(btn && !btn.disabled)
          })()`),
          2000,
        )
        await cdp.evalJs(`document.querySelector('form button[type="submit"]')?.click()`)
        await waitFor('webhook-resaved-ok', () =>
          cdp.evalJs(`(document.body?.innerText || '').includes('https://hooks.example.com/recreated')`),
          2500,
        )
        assert.equal(webhookMock.lastPutBody?.version, 0, 'R3 #1: immediate PUT after delete must send version 0')
        assert.equal(webhookMock.hasSaved, true)
      } catch (err) {
        failures.push(`round3-#1-webhook-delete-then-save: ${err.message} (lastPut=${JSON.stringify(webhookMock?.lastPutBody)})`)
      } finally {
        webhookMock = null
      }
    }

    if (failures.length > 0) {
      throw new Error(`page-load-retry failures (${failures.length}):\n  - ${failures.join('\n  - ')}`)
    }
    console.log(`page-load-retry browser tests: all ${RECOVERY_CASES.length} pages x 3 widths + ${NO_RETRY_CASES.length} non-retry + 4 round2/3 regression cases passed`)
  } finally {
    activeRule = null
    try { cdp?.close() } catch { /* ignore */ }
    try { proc?.kill('SIGKILL') } catch { /* ignore */ }
    try { appServer?.closeAllConnections?.() } catch { /* ignore */ }
    try { appServer?.close() } catch { /* ignore */ }
    try { rmSync(chromeUserDataDir, { recursive: true, force: true }) } catch { /* ignore */ }
  }
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
