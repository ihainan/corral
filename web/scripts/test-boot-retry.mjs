import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

function readSrc(rel) {
  return readFileSync(resolve(here, rel), 'utf8')
}

// ---------------------------------------------------------------------------
// 1. Pure-function unit tests (web/src/bootRetry.ts)
// ---------------------------------------------------------------------------
async function runUnitTests() {
  const modUrl = toDataUrl(transpile(readSrc('../src/bootRetry.ts')))
  const m = await import(modUrl)

  // Constants sanity
  assert.equal(m.BOOT_TIMEOUT_MS, 20000)
  assert.equal(m.BOOT_ERROR_REVEAL_MS, 3000)
  assert.equal(m.BOOT_RETRY_BASE_MS, 500)
  assert.ok(m.BOOT_RETRY_MAX_MS >= 10000 && m.BOOT_RETRY_MAX_MS <= 15000, 'max backoff must be in 10–15s')
  assert.ok(m.BOOT_RETRY_AFTER_MAX_MS > m.BOOT_RETRY_MAX_MS && m.BOOT_RETRY_AFTER_MAX_MS <= 120000)

  // Retryable error classification
  assert.equal(m.isRetryableBootError({ status: 0, code: 'network' }), true, 'network/timeout error is retryable')
  assert.equal(m.isRetryableBootError({ status: 502, code: 'internal' }), true, '502 is retryable')
  assert.equal(m.isRetryableBootError({ status: 503, code: 'restarting' }), true, '503 is retryable')
  assert.equal(m.isRetryableBootError({ status: 504, code: 'internal' }), true, '504 is retryable')
  assert.equal(m.isRetryableBootError({ status: 429, code: 'rate_limited' }), true, '429 is retryable')

  // Non-retryable errors
  assert.equal(m.isRetryableBootError({ status: 0, code: 'aborted' }), false, 'aborted is not retryable')
  assert.equal(m.isBootAbortError({ status: 0, code: 'aborted' }), true)
  assert.equal(m.isBootAbortError({ status: 0, code: 'network' }), false)
  assert.equal(m.isRetryableBootError({ status: 401, code: 'unauthorized' }), false, '401 is not retryable')
  assert.equal(m.isBootUnauthorizedError({ status: 401, code: 'unauthorized' }), true)
  assert.equal(m.isBootUnauthorizedError({ status: 403, code: 'forbidden' }), false)
  assert.equal(m.isRetryableBootError({ status: 400, code: 'bad_request' }), false, '400 is not retryable')
  assert.equal(m.isRetryableBootError({ status: 403, code: 'forbidden' }), false, '403 is not retryable')
  assert.equal(m.isRetryableBootError({ status: 404, code: 'not_found' }), false, '404 is not retryable')
  assert.equal(m.isRetryableBootError({ status: 500, code: 'internal' }), false, '500 is not retryable')
  assert.equal(m.isRetryableBootError({ status: 501, code: 'internal' }), false, '501 is not retryable')
  assert.equal(m.isRetryableBootError(new Error('unexpected')), false, 'non-ApiError is not retryable')
  assert.equal(m.isRetryableBootError(null), false)
  assert.equal(m.isRetryableBootError(undefined), false)

  // Backoff progression (midpoint random = 0.5 -> exact base)
  const mid = { random: () => 0.5 }
  assert.equal(m.computeBootRetryDelayMs(0, undefined, mid), 500)
  assert.equal(m.computeBootRetryDelayMs(1, undefined, mid), 1000)
  assert.equal(m.computeBootRetryDelayMs(2, undefined, mid), 2000)
  assert.equal(m.computeBootRetryDelayMs(3, undefined, mid), 4000)
  assert.equal(m.computeBootRetryDelayMs(4, undefined, mid), 8000)
  assert.equal(m.computeBootRetryDelayMs(5, undefined, mid), m.BOOT_RETRY_MAX_MS)
  assert.equal(m.computeBootRetryDelayMs(20, undefined, mid), m.BOOT_RETRY_MAX_MS)

  // Jitter bounds across attempts and cap
  for (let attempt = 0; attempt <= 8; attempt++) {
    const lo = m.computeBootRetryDelayMs(attempt, undefined, { random: () => 0 })
    const hi = m.computeBootRetryDelayMs(attempt, undefined, { random: () => 1 })
    const center = m.computeBootRetryDelayMs(attempt, undefined, { random: () => 0.5 })
    assert.ok(lo < center && center < hi, `attempt ${attempt} jitter must bracket center: ${lo} < ${center} < ${hi}`)
    assert.ok(lo >= Math.floor(center * (1 - m.BOOT_RETRY_JITTER) - 1), `attempt ${attempt} lo within jitter`)
    assert.ok(hi <= Math.ceil(center * (1 + m.BOOT_RETRY_JITTER) + 1), `attempt ${attempt} hi within jitter`)
    if (attempt >= 5) {
      assert.ok(lo >= 10000 && hi <= 15000, `capped jitter [${lo}, ${hi}] must stay in 10–15s`)
    }
  }

  // Retry-After parsing (delta-seconds, HTTP-date, cap, invalid)
  const now = Date.UTC(2026, 11, 15, 10, 0, 0)
  assert.equal(m.parseRetryAfterMs('3', now), 3000)
  assert.equal(m.parseRetryAfterMs(' 7 ', now), 7000)
  assert.equal(m.parseRetryAfterMs('0', now), 0)
  assert.equal(m.parseRetryAfterMs('999', now), m.BOOT_RETRY_AFTER_MAX_MS, 'delta-seconds must be capped')
  assert.equal(m.parseRetryAfterMs('999', now, 15000), 15000, 'custom cap respected')
  assert.equal(m.parseRetryAfterMs(new Date(now + 4500).toUTCString(), now), 4000, 'HTTP-date delta-seconds')
  assert.equal(m.parseRetryAfterMs(new Date(now + 600_000).toUTCString(), now), m.BOOT_RETRY_AFTER_MAX_MS, 'HTTP-date capped')
  assert.equal(m.parseRetryAfterMs(new Date(now - 5000).toUTCString(), now), 0, 'past HTTP-date clamps to 0')
  assert.equal(m.parseRetryAfterMs('-5', now), null, 'negative delta invalid')
  assert.equal(m.parseRetryAfterMs('not-a-date', now), null, 'garbage invalid')
  assert.equal(m.parseRetryAfterMs('', now), null)
  assert.equal(m.parseRetryAfterMs(undefined, now), null)

  // 429 uses Retry-After header or extra.retry_after, falls back to backoff when 0/missing/invalid
  assert.equal(
    m.computeBootRetryDelayMs(0, { status: 429, code: 'rate_limited', retryAfter: '4' }, { nowMs: now, random: () => 0.5 }),
    4000,
  )
  assert.equal(
    m.computeBootRetryDelayMs(0, { status: 429, code: 'rate_limited', retryAfter: '3600' }, { nowMs: now, random: () => 0.5 }),
    m.BOOT_RETRY_AFTER_MAX_MS,
  )
  assert.equal(
    m.computeBootRetryDelayMs(0, { status: 429, code: 'rate_limited', extra: { retry_after: 5 } }, { nowMs: now, random: () => 0.5 }),
    5000,
  )
  assert.equal(
    m.computeBootRetryDelayMs(1, { status: 429, code: 'rate_limited', retryAfter: '0' }, { nowMs: now, random: () => 0.5 }),
    1000,
    'Retry-After: 0 falls back to backoff instead of spinning at 0ms',
  )
  assert.equal(
    m.computeBootRetryDelayMs(2, { status: 429, code: 'rate_limited' }, { nowMs: now, random: () => 0.5 }),
    2000,
    '429 without Retry-After uses normal backoff',
  )

  // Controller state machine unit test with fake clock & fake timers
  {
    let clock = 0
    let nextTid = 1
    const timers = new Map()
    const setTimer = (fn, ms) => {
      const id = nextTid++
      timers.set(id, { at: clock + ms, fn })
      return id
    }
    const clearTimer = (id) => {
      timers.delete(id)
    }
    const advance = async (ms) => {
      const target = clock + ms
      while (true) {
        let soonestId = null
        let soonestAt = Infinity
        for (const [id, t] of timers) {
          if (t.at <= target && t.at < soonestAt) {
            soonestAt = t.at
            soonestId = id
          }
        }
        if (soonestId === null) break
        const entry = timers.get(soonestId)
        timers.delete(soonestId)
        clock = entry.at
        entry.fn()
        await Promise.resolve()
        await Promise.resolve()
      }
      clock = target
    }

    let hidden = false
    let fetches = 0
    let pending = null
    let successCount = 0
    const errorStates = []
    const runner = m.createBootRetryRunner({
      fetchBootstrap: (signal) => {
        fetches++
        return new Promise((resolveP, rejectP) => {
          pending = { resolve: resolveP, reject: rejectP, signal }
          signal.addEventListener('abort', () => rejectP({ status: 0, code: 'aborted' }), { once: true })
        })
      },
      isHidden: () => hidden,
      setTimer,
      clearTimer,
      now: () => clock,
      random: () => 0.5,
      onSuccess: () => {
        successCount++
      },
      onErrorStateChange: (s) => {
        errorStates.push({ at: clock, state: s })
      },
      onUnauthorized: () => {
        throw new Error('unexpected unauthorized')
      },
    })

    runner.start()
    assert.equal(fetches, 1)

    // Multiple triggers while in-flight must coalesce (no 2nd fetch)
    runner.retryNow()
    runner.onOnline()
    runner.onPageShow(true)
    runner.onPageShow(false)
    assert.equal(fetches, 1, 'triggers while in-flight must coalesce')

    // Fail attempt 1 at t=0: error UI must stay hidden during first 3s
    pending.reject({ status: 503, code: 'restarting' })
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(errorStates.length, 0, 'error must not reveal before 3s')

    // Advance 500ms -> attempt 2 fires
    await advance(500)
    assert.equal(fetches, 2)
    pending.reject({ status: 502, code: 'internal' })
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(errorStates.length, 0, 'still inside 3s grace period')

    // Hide tab before attempt 3 fires (scheduled at +1000ms = t=1500)
    hidden = true
    runner.onVisibilityChange()
    await advance(2600) // now t=3100 (> 3000ms)
    assert.equal(fetches, 2, 'must not retry while hidden')
    assert.equal(errorStates.length, 1, 'reveal timer fires after 3s')
    assert.equal(errorStates[0].state.retrying, true)

    // Return to foreground -> immediate retry!
    hidden = false
    runner.onVisibilityChange()
    assert.equal(fetches, 3, 'returning to foreground retries immediately')

    // Succeed -> onSuccess called once, error cleared
    pending.resolve({ version: 'v1', user: null, setup_needed: false })
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(successCount, 1)
    assert.equal(errorStates.at(-1).state, null)

    // Subsequent events after success do nothing
    runner.retryNow()
    runner.onOnline()
    runner.onVisibilityChange()
    assert.equal(fetches, 3)
  }

  // Cancel aborts in-flight request and ignores late resolution
  {
    let aborted = false
    let resolveLate = null
    let successCount = 0
    const runner = m.createBootRetryRunner({
      fetchBootstrap: (signal) =>
        new Promise((res) => {
          resolveLate = res
          signal.addEventListener('abort', () => {
            aborted = true
          })
        }),
      isHidden: () => false,
      onSuccess: () => {
        successCount++
      },
      onErrorStateChange: () => {},
      onUnauthorized: () => {},
    })
    runner.start()
    runner.cancel()
    assert.equal(aborted, true, 'cancel must abort in-flight request')
    resolveLate({ version: 'v1', user: null, setup_needed: false })
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(successCount, 0, 'late response after cancel must not take effect')
  }

  console.log('boot-retry unit tests: ok')
}

// ---------------------------------------------------------------------------
// 2. Real Chrome behavioral tests + optional 12-screenshot capture
// ---------------------------------------------------------------------------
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

// Minimal RFC 6455 client fallback for Node 20 (where global WebSocket is
// behind --experimental-websocket); uses native WebSocket on Node 22+.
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

async function runBrowserTests() {
  const bin = findChromium()
  if (!bin) {
    if (process.env.SCREENSHOT_DIR) {
      throw new Error('Chromium binary is required when SCREENSHOT_DIR is set')
    }
    console.log('boot-retry browser tests: skipped (no Chromium found)')
    return
  }

  const distDir = resolve(webDir, 'dist')
  assert.ok(existsSync(join(distDir, 'index.html')), 'web/dist/index.html missing; run pnpm --dir web run build first')

  const screenshotDir = process.env.SCREENSHOT_DIR ? resolve(process.env.SCREENSHOT_DIR) : ''
  if (screenshotDir) mkdirSync(screenshotDir, { recursive: true })

  const cacheBase = join(webDir, 'node_modules', '.cache', 'boot-retry-test')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const bootPayload = () => ({
    version: 'v0.2.0-test',
    commit: 'test',
    setup_needed: false,
    default_language: 'zh-CN',
    forwarding: false,
    code: false,
    upload_max_bytes: 1048576,
    recording: false,
    recordings: false,
    local_login: 'all',
    exited_agents: false,
    user: {
      id: 7,
      username: 'alice',
      display_name: 'Alice',
      role: 'admin',
      has_password: true,
      totp: false,
      must_change_password: false,
      mfa_required: false,
    },
  })

  const sendJson = (res, obj, status = 200, extraHeaders = {}) => {
    res.writeHead(status, {
      'Content-Type': 'application/json; charset=utf-8',
      'Cache-Control': 'no-store',
      Connection: 'close',
      ...extraHeaders,
    })
    res.end(JSON.stringify(obj))
  }

  // Mutable per-scenario mock server state
  let scenario = {
    bootstrapHandler: (_req, res) => sendJson(res, bootPayload()),
    sessionsFailCount: 0,
    hostsFailCount: 0,
    sharedFailCount: 0,
  }
  const stats = {
    bootstrapReqs: 0,
    bootstrapTimestamps: [],
    bootstrapInFlight: 0,
    bootstrapMaxInFlight: 0,
    sessionsReqs: 0,
    hostsReqs: 0,
    sharedReqs: 0,
    openHolders: [],
  }
  const resetStats = () => {
    for (const close of stats.openHolders) {
      try {
        close()
      } catch {
        /* ignore */
      }
    }
    stats.openHolders = []
    stats.bootstrapReqs = 0
    stats.bootstrapTimestamps = []
    stats.bootstrapInFlight = 0
    stats.bootstrapMaxInFlight = 0
    stats.sessionsReqs = 0
    stats.hostsReqs = 0
    stats.sharedReqs = 0
  }

  let appServer = null
  let proc = null
  let ws = null
  try {
    const indexHtml = readFileSync(join(distDir, 'index.html'))
    appServer = http.createServer((req, res) => {
      const url = new URL(req.url || '/', 'http://127.0.0.1')
      const p = url.pathname
      if (p === '/api/bootstrap') {
        stats.bootstrapReqs++
        stats.bootstrapTimestamps.push(Date.now())
        stats.bootstrapInFlight++
        if (stats.bootstrapInFlight > stats.bootstrapMaxInFlight) {
          stats.bootstrapMaxInFlight = stats.bootstrapInFlight
        }
        let decremented = false
        const done = () => {
          if (decremented) return
          decremented = true
          stats.bootstrapInFlight--
        }
        res.on('close', done)
        res.on('finish', done)
        return scenario.bootstrapHandler(req, res, stats.bootstrapReqs)
      }
      if (p.startsWith('/api/')) {
        if (p === '/api/sessions') {
          stats.sessionsReqs++
          if (stats.sessionsReqs <= scenario.sessionsFailCount) {
            return sendJson(res, { error: 'restarting', message: 'restarting' }, 503)
          }
          return sendJson(res, [])
        }
        if (p === '/api/hosts') {
          stats.hostsReqs++
          if (stats.hostsReqs <= scenario.hostsFailCount) {
            return sendJson(res, { error: 'restarting', message: 'restarting' }, 503)
          }
          return sendJson(res, [
            {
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
              last_connected_at: 0,
              version: 1,
              host_key_trusted: true,
            },
          ])
        }
        if (p === '/api/shared') {
          stats.sharedReqs++
          if (stats.sharedReqs <= scenario.sharedFailCount) {
            return sendJson(res, { error: 'restarting', message: 'restarting' }, 503)
          }
          return sendJson(res, [])
        }
        if (p === '/api/credentials') return sendJson(res, [])
        if (p === '/api/me') return sendJson(res, bootPayload().user)
        if (p === '/api/me/settings' || p === '/api/prefs') return sendJson(res, {})
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        if (p === '/api/corrald/notices') return sendJson(res, { notices: [], scope_changes: [] })
        return sendJson(res, {})
      }
      const rel = p === '/' ? 'index.html' : decodeURIComponent(p).replace(/^\/+/, '')
      const abs = resolve(distDir, rel)
      if (abs.startsWith(distDir + '/') && existsSync(abs) && statSync(abs).isFile()) {
        res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs).toLowerCase()] || 'application/octet-stream' })
        res.end(readFileSync(abs))
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(indexHtml)
    })
    await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
    const baseUrl = `http://127.0.0.1:${appServer.address().port}`

    proc = spawn(
      bin,
      ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${chromeUserDataDir}`, '--remote-debugging-port=0', 'about:blank'],
      { stdio: ['ignore', 'pipe', 'pipe'] },
    )
    let stderr = ''
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timeout: ${stderr}`)), 30000)
      proc.stderr.on('data', (d) => {
        stderr = (stderr + d.toString()).slice(-4096)
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          resolveWs(m[1])
        }
      })
      proc.on('exit', (code, sig) => {
        clearTimeout(timer)
        rejectWs(new Error(`Chromium exited early (${code}/${sig}): ${stderr}`))
      })
    })
    const cdpPort = new URL(wsUrl).port
    const target = await waitPageTarget(cdpPort)
    ws = await openCdpSocket(target.webSocketDebuggerUrl)

    let cid = 1
    const pend = new Map()
    const pageErrors = []
    ws.onMessage((raw) => {
      const msg = JSON.parse(raw)
      if (msg.method === 'Runtime.exceptionThrown') {
        pageErrors.push(msg.params?.exceptionDetails?.exception?.description || msg.params?.exceptionDetails?.text || JSON.stringify(msg.params))
      }
      if (msg.id && pend.has(msg.id)) {
        const { res, rej } = pend.get(msg.id)
        pend.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message || JSON.stringify(msg.error)))
        else res(msg.result)
      }
    })
    const send = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = cid++
        pend.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || JSON.stringify(r.exceptionDetails))
      return r.result?.value
    }
    const waitFor = async (fnExpr, label, timeoutMs = 15000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        try {
          const val = await evalJS(fnExpr)
          if (val) return val
        } catch {
          /* page may still be navigating */
        }
        await new Promise((r) => setTimeout(r, 50))
      }
      const diag = await evalJS(`({ href: location.href, text: document.body?.innerText?.slice(0, 600) || '' })`).catch(() => ({}))
      throw new Error(`Timed out waiting for ${label}; diag=${JSON.stringify(diag)}; stats=${JSON.stringify({ bootstrapReqs: stats.bootstrapReqs, inFlight: stats.bootstrapInFlight })}; errors=${JSON.stringify(pageErrors)}`)
    }
    const waitCondition = async (pred, label, timeoutMs = 15000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        if (pred()) return
        await new Promise((r) => setTimeout(r, 40))
      }
      throw new Error(`Timed out waiting for ${label}; stats=${JSON.stringify({ bootstrapReqs: stats.bootstrapReqs, inFlight: stats.bootstrapInFlight })}`)
    }

    await send('Page.enable')
    await send('Runtime.enable')
    await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false })

    let preloadScriptId = null
    const openScenario = async (path, bootCfg = {}, extraInit = '') => {
      if (preloadScriptId) {
        await send('Page.removeScriptToEvaluateOnNewDocument', { identifier: preloadScriptId })
        preloadScriptId = null
      }
      const initSource = `
        window.__bootPageToken = 'page-' + Math.random().toString(36).slice(2);
        window.__bootSuccessCount = 0;
        window.__bootRetryCfg = ${JSON.stringify(bootCfg)};
        window.__corralBootRetry = Object.assign({}, window.__bootRetryCfg, {
          onBootSuccess: () => { window.__bootSuccessCount++; }
        });
        ${extraInit}
      `
      const added = await send('Page.addScriptToEvaluateOnNewDocument', { source: initSource })
      preloadScriptId = added.identifier
      // Navigate to about:blank first so fresh navigation state is guaranteed
      await send('Page.navigate', { url: 'about:blank' })
      await waitFor(`location.href === 'about:blank'`, 'about:blank')
      resetStats()
      pageErrors.length = 0
      await send('Page.navigate', { url: baseUrl + path })
    }

    const assertNoReloadAndSingleBoot = async (expectedPathWithQueryHash, tokenBefore) => {
      const info = await evalJS(`({
        full: location.pathname + location.search + location.hash,
        token: window.__bootPageToken,
        bootSuccess: window.__bootSuccessCount,
        navCount: performance.getEntriesByType('navigation').length,
      })`)
      assert.equal(info.full, expectedPathWithQueryHash, 'original URL with query & hash must be preserved')
      assert.equal(info.bootSuccess, 1, 'bootstrap success logic must execute exactly once')
      assert.equal(info.navCount, 1, 'must not trigger full page reload')
      if (tokenBefore) assert.equal(info.token, tokenBefore, 'same document instance (no full page reload)')
      assert.deepEqual(pageErrors, [], 'no uncaught page exceptions')
    }

    // -----------------------------------------------------------------------
    // Scenario 1: First request dropped (socket destroy) -> auto-recovers
    //             within grace period, never flashes error screen, keeps URL
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?filter=prod&sort=name#key-anchor'
      scenario = {
        bootstrapHandler: (req, res, n) => {
          if (n === 1) {
            req.socket.destroy()
            return
          }
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 120, maxMs: 500, revealErrorMs: 3000 })
      await waitFor(`document.querySelector('.shell') !== null`, 'S1 app shell after socket drop')
      assert.ok(stats.bootstrapReqs >= 2, 'S1 must have retried after socket drop')
      await assertNoReloadAndSingleBoot(dest)
      console.log('S1 (socket drop -> auto-recover): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 2: 502 then 503 -> shows retrying error UI after revealErrorMs
    //             with role="status", then recovers on 200 without reload
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?mode=502-503#hash-2'
      let allowSuccess = false
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (allowSuccess) return sendJson(res, bootPayload())
          sendJson(res, { error: 'restarting', message: 'restarting' }, n % 2 === 1 ? 502 : 503)
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 120, maxMs: 300, revealErrorMs: 250 })
      await waitFor(
        `!!document.querySelector('[role="status"]') && !!document.querySelector('button.btn')`,
        'S2 retrying error screen after revealErrorMs',
      )
      const errSnap = await evalJS(`(() => {
        const st = document.querySelector('[role="status"]');
        window.__statusMutations = 0;
        if (st) {
          new MutationObserver(() => { window.__statusMutations++; }).observe(st, { childList: true, subtree: true, characterData: true });
        }
        return {
          token: window.__bootPageToken,
          title: document.querySelector('h1')?.textContent || '',
          status: st?.textContent || '',
          live: st?.getAttribute('aria-live') || '',
        };
      })()`)
      assert.ok(errSnap.title.includes('无法连接服务器') || errSnap.title.includes('Cannot reach'), `unexpected title: ${errSnap.title}`)
      assert.ok(errSnap.status.includes('自动重试') || errSnap.status.toLowerCase().includes('retrying'), `unexpected status: ${errSnap.status}`)
      assert.equal(errSnap.live, 'polite', 'status region must be polite')
      await waitCondition(() => stats.bootstrapReqs >= 4, 'S2 multiple retries before recovery')
      const statusMutations = await evalJS(`window.__statusMutations`)
      assert.equal(statusMutations, 0, 'role="status" text must stay stable across retries (no repeated announcements)')
      // Switch server to healthy; verify automatic recovery without reload
      allowSuccess = true
      await waitFor(`document.querySelector('.shell') !== null`, 'S2 auto-recover into app')
      assert.equal(await evalJS(`document.querySelector('[role="status"]')?.textContent?.includes('自动重试') || false`), false, 'must not flash back to error screen')
      await assertNoReloadAndSingleBoot(dest, errSnap.token)
      console.log('S2 (502/503 -> error UI -> auto-recover): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 3: Hanging request times out (injected short timeoutMs=220)
    //             then auto-retries and enters original URL
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=timeout#t-anchor'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) {
            stats.openHolders.push(() => res.destroy())
            return // hang forever until client aborts on timeout
          }
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { timeoutMs: 220, baseMs: 120, maxMs: 400, revealErrorMs: 3000 })
      await waitFor(`document.querySelector('.shell') !== null`, 'S3 recover after timeout')
      assert.ok(stats.bootstrapReqs >= 2, 'S3 must retry after timeout')
      await assertNoReloadAndSingleBoot(dest)
      console.log('S3 (hang timeout -> auto-recover): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 4: Continuous N=4 failures (drop, 502, 503, 504) + early
    //             /api/hosts, /api/sessions, /api/shared also fail initially;
    //             recovers cleanly and HostsPage loads with zero error state
    // -----------------------------------------------------------------------
    {
      const dest = '/?q=prod#hosts-top'
      scenario = {
        bootstrapHandler: (req, res, n) => {
          if (n === 1) {
            req.socket.destroy()
            return
          }
          if (n === 2) return sendJson(res, { error: 'restarting' }, 502)
          if (n === 3) return sendJson(res, { error: 'restarting' }, 503)
          if (n === 4) return sendJson(res, { error: 'restarting' }, 504)
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 1,
        hostsFailCount: 1,
        sharedFailCount: 1,
      }
      await openScenario(dest, { baseMs: 100, maxMs: 300, revealErrorMs: 250 })
      await waitFor(`document.body.innerText.includes('prod-box-01')`, 'S4 HostsPage rendered host after recovery')
      assert.equal(stats.bootstrapReqs, 5, 'S4 should succeed on 5th attempt after 4 failures')
      const hasInlineError = await evalJS(`!!document.querySelector('.inline-error')`)
      assert.equal(hasInlineError, false, 'S4 HostsPage must not stay stuck in error state after early requests failed')
      await assertNoReloadAndSingleBoot(dest)
      console.log('S4 (4 consecutive failures + askEarly siblings -> clean recovery): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 5: 429 with Retry-After respected -> recovers cleanly
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=429#ra'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) {
            return sendJson(res, { error: 'rate_limited', message: 'slow down' }, 429, { 'Retry-After': '1' })
          }
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 80, maxMs: 200, revealErrorMs: 3000 })
      await waitFor(`document.querySelector('.shell') !== null`, 'S5 recover after 429')
      assert.equal(stats.bootstrapReqs, 2, 'S5 should succeed on 2nd attempt')
      const gap = stats.bootstrapTimestamps[1] - stats.bootstrapTimestamps[0]
      assert.ok(gap >= 850, `S5 429 must respect Retry-After: 1 (actual gap=${gap}ms)`)
      await assertNoReloadAndSingleBoot(dest)
      console.log(`S5 (429 Retry-After respected, gap=${gap}ms): ok`)
    }

    // -----------------------------------------------------------------------
    // Scenario 6: Background tab (document.hidden=true) does NOT retry;
    //             returning to foreground immediately retries
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=hidden#vis'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      const hiddenHook = `
        window.__fakeHidden = true;
        Object.defineProperty(document, 'hidden', { configurable: true, get: () => window.__fakeHidden });
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (window.__fakeHidden ? 'hidden' : 'visible') });
      `
      await openScenario(dest, { baseMs: 100, maxMs: 200, revealErrorMs: 100 }, hiddenHook)
      await waitCondition(() => stats.bootstrapReqs === 1 && stats.bootstrapInFlight === 0, 'S6 first attempt finished')
      // Wait well past baseMs (100ms) while hidden -> must NOT retry
      await new Promise((r) => setTimeout(r, 450))
      assert.equal(stats.bootstrapReqs, 1, 'S6 hidden tab must not auto-retry')
      const tokenBefore = await evalJS(`window.__bootPageToken`)
      // Return to foreground -> immediate retry!
      await evalJS(`window.__fakeHidden = false; document.dispatchEvent(new Event('visibilitychange'))`)
      await waitFor(`document.querySelector('.shell') !== null`, 'S6 immediate retry on visibilitychange')
      assert.equal(stats.bootstrapReqs, 2)
      await assertNoReloadAndSingleBoot(dest, tokenBefore)
      console.log('S6 (hidden tab paused, visible immediately retries): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 7: online event triggers immediate retry (even with 30s backoff)
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=online#net'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 30000, maxMs: 30000, revealErrorMs: 100 })
      await waitFor(`!!document.querySelector('[role="status"]')`, 'S7 error screen visible')
      assert.equal(stats.bootstrapReqs, 1)
      const tokenBefore = await evalJS(`window.__bootPageToken`)
      await evalJS(`window.dispatchEvent(new Event('online'))`)
      await waitFor(`document.querySelector('.shell') !== null`, 'S7 immediate retry on online event')
      assert.equal(stats.bootstrapReqs, 2)
      await assertNoReloadAndSingleBoot(dest, tokenBefore)
      console.log('S7 (online event immediately retries): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 8: Click Retry button immediately retries (no full reload) +
    //             concurrent triggers coalesce to strictly 1 in-flight request
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=manual#btn'
      let releaseSecond = null
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          if (n === 2) {
            releaseSecond = () => sendJson(res, bootPayload())
            stats.openHolders.push(() => res.destroy())
            return
          }
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 30000, maxMs: 30000, revealErrorMs: 100 })
      await waitFor(`!!document.querySelector('button.btn')`, 'S8 Retry button visible')
      const tokenBefore = await evalJS(`window.__bootPageToken`)
      // Fire Retry button click + online + pageshow(persisted=true) + more clicks together
      await evalJS(`(() => {
        const btn = document.querySelector('button.btn');
        btn.click();
        btn.click();
        window.dispatchEvent(new Event('online'));
        const ps = new Event('pageshow');
        Object.defineProperty(ps, 'persisted', { value: true });
        window.dispatchEvent(ps);
        btn.click();
      })()`)
      await waitCondition(() => stats.bootstrapReqs === 2 && releaseSecond !== null, 'S8 2nd request in-flight')
      await new Promise((r) => setTimeout(r, 150))
      assert.equal(stats.bootstrapInFlight, 1, 'S8 strictly 1 request in flight')
      assert.equal(stats.bootstrapMaxInFlight, 1, 'S8 max concurrent in-flight must be 1')
      assert.equal(stats.bootstrapReqs, 2, 'S8 simultaneous triggers must coalesce')
      releaseSecond()
      await waitFor(`document.querySelector('.shell') !== null`, 'S8 recover into app after manual retry')
      await assertNoReloadAndSingleBoot(dest, tokenBefore)
      console.log('S8 (manual retry + single in-flight coalescing): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 9: 401 navigates to /login?next=... normally, zero auto-retries
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?from=401#sec'
      scenario = {
        bootstrapHandler: (_req, res) => sendJson(res, { error: 'unauthorized', message: 'sign in' }, 401),
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 100, maxMs: 200, revealErrorMs: 100 })
      await waitFor(`location.pathname === '/login' && !!document.querySelector('#login-user')`, 'S9 login page rendered on 401')
      const loginInfo = await evalJS(`({
        path: location.pathname,
        next: new URLSearchParams(location.search).get('next'),
      })`)
      assert.equal(loginInfo.path, '/login')
      assert.equal(loginInfo.next, dest, 'S9 login next param must preserve original path, query & hash')
      await new Promise((r) => setTimeout(r, 350))
      assert.equal(stats.bootstrapReqs, 1, 'S9 401 must not auto-retry')
      console.log('S9 (401 -> login page, zero retries): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 10: 500 does NOT high-frequency auto-retry; manual Retry works
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=500#err'
      let recover = false
      scenario = {
        bootstrapHandler: (_req, res) => {
          if (!recover) return sendJson(res, { error: 'internal', message: 'boom' }, 500)
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 100, maxMs: 200, revealErrorMs: 3000 })
      await waitFor(`!!document.querySelector('[role="status"]') && !!document.querySelector('button.btn')`, 'S10 500 error screen shown immediately')
      const s10Text = await evalJS(`document.querySelector('[role="status"]')?.textContent || ''`)
      assert.ok(!s10Text.includes('自动重试') && !s10Text.toLowerCase().includes('retrying'), `S10 500 must not claim auto-retrying: ${s10Text}`)
      await new Promise((r) => setTimeout(r, 450))
      assert.equal(stats.bootstrapReqs, 1, 'S10 500 must not auto-retry')
      const tokenBefore = await evalJS(`window.__bootPageToken`)
      recover = true
      await evalJS(`document.querySelector('button.btn').click()`)
      await waitFor(`document.querySelector('.shell') !== null`, 'S10 manual retry recovers from 500')
      assert.equal(stats.bootstrapReqs, 2)
      await assertNoReloadAndSingleBoot(dest, tokenBefore)
      console.log('S10 (500 non-retryable + manual retry works): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 11: pageshow (bfcache persisted=true) retries immediately;
    //              non-persisted pageshow is ignored
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=pageshow#bf'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          sendJson(res, bootPayload())
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 30000, maxMs: 30000, revealErrorMs: 100 })
      await waitFor(`!!document.querySelector('[role="status"]')`, 'S11 error screen visible')
      const tokenBefore = await evalJS(`window.__bootPageToken`)
      await evalJS(`(() => {
        const ps0 = new Event('pageshow');
        Object.defineProperty(ps0, 'persisted', { value: false });
        window.dispatchEvent(ps0);
      })()`)
      await new Promise((r) => setTimeout(r, 150))
      assert.equal(stats.bootstrapReqs, 1, 'S11 pageshow(persisted=false) must not trigger retry')
      await evalJS(`(() => {
        const ps1 = new Event('pageshow');
        Object.defineProperty(ps1, 'persisted', { value: true });
        window.dispatchEvent(ps1);
      })()`)
      await waitFor(`document.querySelector('.shell') !== null`, 'S11 immediate retry on bfcache pageshow')
      assert.equal(stats.bootstrapReqs, 2)
      await assertNoReloadAndSingleBoot(dest, tokenBefore)
      console.log('S11 (bfcache pageshow retries immediately): ok')
    }

    // -----------------------------------------------------------------------
    // Scenario 12: must_change_password and mfa_required flows unchanged
    // -----------------------------------------------------------------------
    {
      const dest = '/keys?case=gates#g'
      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          const p = bootPayload()
          p.user.must_change_password = true
          sendJson(res, p)
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 100, maxMs: 200, revealErrorMs: 3000 })
      await waitFor(`!!document.querySelector('#np-cur')`, 'S12a NewPasswordPage rendered after retry')
      await assertNoReloadAndSingleBoot(dest)

      scenario = {
        bootstrapHandler: (_req, res, n) => {
          if (n === 1) return sendJson(res, { error: 'restarting' }, 503)
          const p = bootPayload()
          p.user.mfa_required = true
          sendJson(res, p)
        },
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      await openScenario(dest, { baseMs: 100, maxMs: 200, revealErrorMs: 3000 })
      await waitFor(`!!document.querySelector('.auth h1') && !document.querySelector('.shell')`, 'S12b RequireTwoStepPage rendered after retry')
      await assertNoReloadAndSingleBoot(dest)
      console.log('S12 (must_change_password & mfa_required flows unchanged): ok')
    }

    // -----------------------------------------------------------------------
    // Optional: 12 error-page screenshots (390/820/1440 x light/dark x zh/en)
    // -----------------------------------------------------------------------
    if (screenshotDir) {
      scenario = {
        bootstrapHandler: (_req, res) => sendJson(res, { error: 'restarting' }, 503),
        sessionsFailCount: 0,
        hostsFailCount: 0,
        sharedFailCount: 0,
      }
      const viewports = [
        { w: 390, h: 844, mobile: true },
        { w: 820, h: 1180, mobile: false },
        { w: 1440, h: 900, mobile: false },
      ]
      const themes = ['light', 'dark']
      const langs = ['zh-CN', 'en']
      for (const theme of themes) {
        for (const lang of langs) {
          for (const vp of viewports) {
            await send('Emulation.setDeviceMetricsOverride', {
              width: vp.w,
              height: vp.h,
              deviceScaleFactor: 2,
              mobile: vp.mobile,
            })
            const prefInit = `
              localStorage.setItem('corral.theme', ${JSON.stringify(theme)});
              localStorage.setItem('corral.lang', ${JSON.stringify(lang)});
            `
            await openScenario('/', { baseMs: 60000, maxMs: 60000, revealErrorMs: 50 }, prefInit)
            await waitViewportReady(evalJS, vp.w, vp.h, { mobile: vp.mobile })
            await waitFor(`!!document.querySelector('[role="status"]') && !!document.querySelector('button.btn')`, `shot ${vp.w} ${theme} ${lang}`)
            const geom = await evalJS(`(() => {
              const h1 = document.querySelector('h1');
              const p = document.querySelector('[role="status"]');
              const btn = document.querySelector('button.btn');
              const card = document.querySelector('.auth');
              const hs = h1 ? getComputedStyle(h1) : null;
              const ps = p ? getComputedStyle(p) : null;
              const cs = card ? getComputedStyle(card) : null;
              const bs = btn ? getComputedStyle(btn) : null;
              return {
                overflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth,
                h1Text: h1?.textContent || '',
                pText: p?.textContent || '',
                btnText: btn?.textContent || '',
                h1Rect: h1?.getBoundingClientRect().toJSON(),
                pRect: p?.getBoundingClientRect().toJSON(),
                btnRect: btn?.getBoundingClientRect().toJSON(),
                colors: { h1: hs?.color, p: ps?.color, cardBg: cs?.backgroundColor, btnColor: bs?.color, btnBg: bs?.backgroundColor },
              };
            })()`)
            assert.equal(geom.overflowX, false, `shot ${vp.w} ${theme} ${lang} must not overflow horizontally`)
            assert.ok(geom.h1Rect && geom.h1Rect.width > 40 && geom.h1Rect.height > 14, `shot ${vp.w} ${theme} ${lang} h1 visible`)
            assert.ok(geom.pRect && geom.pRect.width > 80 && geom.pRect.height > 14, `shot ${vp.w} ${theme} ${lang} status visible`)
            assert.ok(geom.btnRect && geom.btnRect.width > 60 && geom.btnRect.height >= 32, `shot ${vp.w} ${theme} ${lang} button visible`)
            assert.notEqual(geom.colors.h1, geom.colors.cardBg, `shot ${vp.w} ${theme} ${lang} h1 contrast`)
            assert.notEqual(geom.colors.p, geom.colors.cardBg, `shot ${vp.w} ${theme} ${lang} status contrast`)
            const { data } = await send('Page.captureScreenshot', { format: 'png' })
            const shotPath = join(screenshotDir, `boot-error-${vp.w}-${theme}-${lang}.png`)
            writeFileSync(shotPath, Buffer.from(data, 'base64'))
          }
        }
      }
      console.log(`boot-retry screenshots: wrote 12 shots to ${screenshotDir}`)
    }

    console.log('boot-retry browser tests: all passed')
  } finally {
    resetStats()
    if (ws) {
      try {
        ws.close()
      } catch {
        /* ignore */
      }
    }
    if (proc) {
      const exited = new Promise((res) => {
        if (proc.exitCode !== null || proc.signalCode !== null) return res()
        const tm = setTimeout(res, 2000)
        proc.once('exit', () => {
          clearTimeout(tm)
          res()
        })
      })
      try {
        proc.kill('SIGKILL')
      } catch {
        /* ignore */
      }
      await exited
    }
    if (appServer) {
      await new Promise((r) => appServer.close(r))
    }
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
    } catch {
      /* ignore leftover lock files */
    }
  }
}

await runUnitTests()
await runBrowserTests()
