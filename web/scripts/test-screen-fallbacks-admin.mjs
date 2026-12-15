import assert from 'node:assert/strict'
import { appDist } from './app-dist.mjs'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const distDir = await appDist()
const shotDir = process.env.FALLBACK_SHOT_DIR ? resolve(process.env.FALLBACK_SHOT_DIR) : ''
const shotPrefix = process.env.FALLBACK_SHOT_PREFIX || ''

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

function makeDaily(nowMs, countsByDaysAgo) {
  const out = []
  const todayUTC = new Date(nowMs)
  todayUTC.setUTCHours(0, 0, 0, 0)
  for (let i = 13; i >= 0; i--) {
    const d = new Date(todayUTC.getTime() - i * 86400_000)
    const day = d.toISOString().slice(0, 10)
    out.push({ day, count: countsByDaysAgo[i] ?? 0 })
  }
  return out
}

function createStubGateway() {
  const nowMs = Date.now()
  const baseRecords = [
    {
      shape_hash: 'a1b2c3d4e5f60718',
      agent: 'claude',
      agent_version: '2.1.346-beta.20261215',
      rule: 'review_bad_tail',
      fail_line: 9,
      fail_index: 6,
      fail_shape: '──── AAAA AAAAAAAA 9999 # AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA ────────────────────',
      lines: 10,
      first_seen_at: new Date(nowMs - 5 * 86400_000).toISOString(),
      last_seen_at: new Date(nowMs - 15 * 60_000).toISOString(),
      hit_count: 127,
      user_count: 4,
      last_user_id: 2,
      last_host_id: 1,
      last_host_name: 'prod-gpu-cluster-east-01.internal.example.net',
      shapes: [
        '←  ☒ AAAA  ☒ AAAA  ✔ AAAAAA  →',
        'AAAAAA AAAA AAAAAAA',
        '  ● AAAAAAAAAAAAAAAA#',
        '    → AA',
        '❯ 9# AAAAAA AAAAAAA',
        '  9# AAAAAA',
        '──── AAAA AAAAAAAA 9999 # AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA ────────────────────',
      ],
      daily: makeDaily(nowMs, { 0: 42, 1: 31, 2: 19, 3: 14, 5: 21 }),
    },
    {
      shape_hash: 'b2c3d4e5f6071829',
      agent: 'codex',
      agent_version: '0.168.0',
      rule: 'codex_plan_bad_tail',
      fail_line: 4,
      fail_index: 4,
      fail_shape: 'AAAAA AA AAAAAA · AAA AA AAAAAA · AAAA AA AAAA',
      lines: 5,
      first_seen_at: new Date(nowMs - 2 * 86400_000).toISOString(),
      last_seen_at: new Date(nowMs - 3 * 3600_000).toISOString(),
      hit_count: 14,
      user_count: 2,
      last_user_id: 1,
      last_host_id: 2,
      last_host_name: 'dev-box',
      shapes: [
        'AAAAAAAAA AAAA AAAA#',
        '› 9# AAA  AAAAAAAAA AAAA AAAA',
        '  9# AA# AAAA AAAAAAAA',
        '────────────────────────────────────────────────────────────',
        'AAAAA AA AAAAAA · AAA AA AAAAAA · AAAA AA AAAA',
      ],
      daily: makeDaily(nowMs, { 0: 6, 1: 5, 2: 3 }),
    },
    {
      shape_hash: 'c3d4e5f60718293a',
      agent: 'claude',
      agent_version: '',
      rule: 'ask_unexpected_after_options',
      fail_line: 2,
      fail_index: -1,
      fail_shape: 'AAAA AAAA AAAA AAAA # AAAAAAAAAA',
      lines: 6,
      first_seen_at: new Date(nowMs - 86400_000).toISOString(),
      last_seen_at: new Date(nowMs - 7 * 3600_000).toISOString(),
      hit_count: 3,
      user_count: 1,
      last_user_id: 1,
      last_host_id: 2,
      last_host_name: 'dev-box',
      shapes: [
        '☐ AAAAAA',
        '❯ 9# AAAA AAAA',
        '  9# AAAA AAAA',
        'AAAA AAAA AAAA AAAA # AAAAAAAAAA',
      ],
      daily: makeDaily(nowMs, { 0: 1, 1: 2 }),
    },
  ]

  let records = structuredClone(baseRecords)
  const state = {
    lang: 'zh-CN',
    theme: 'light',
    failNextListOnce: false,
    failNextDetailOnce: false,
    holdNextList: null,
    holdNextDetail: null,
    delivered: [],
  }

  const holdOnce = (fn) => {
    let release
    const promise = new Promise((r) => { release = r })
    fn(promise)
    return () => release()
  }

  const resetRecords = () => {
    records = structuredClone(baseRecords)
  }

  const sendJSON = (res, status, obj, tag) => {
    const payload = JSON.stringify(obj)
    if (tag) {
      res.on('finish', () => {
        state.delivered.push({ ...tag, status })
      })
    }
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(payload)
  }

  const server = http.createServer((req, res) => {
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
        let raw = ''
        req.on('data', (c) => { raw += c })
        req.on('end', () => {
          try {
            const b = JSON.parse(raw || '{}')
            if (b?.set?.lang) state.lang = b.set.lang
            if (b?.set?.theme) state.theme = b.set.theme
          } catch {
            // ignore
          }
          sendJSON(res, 200, { ok: true })
        })
        return
      }
      return sendJSON(res, 200, { lang: state.lang, theme: state.theme })
    }
    if (p === '/api/admin/users') {
      return sendJSON(res, 200, [
        { id: 1, username: 'alice', display_name: 'Alice', role: 'admin', disabled: false },
        { id: 2, username: 'bob-very-long-engineer', display_name: 'Bob Engineer', role: 'member', disabled: false },
      ])
    }
    if (p === '/api/admin/audit') {
      return sendJSON(res, 200, [])
    }
    if (p === '/api/admin/reply-refusals') {
      return sendJSON(res, 200, {
        records: [],
        total: 0,
        dropped: 0,
        by_reason: {},
        hosts: [],
        agents: [],
        retention_days: 14,
        retention_hours: 336,
        max_records: 1000,
      })
    }
    if (p === '/api/admin/screen-fallbacks' && req.method === 'GET') {
      const finishList = () => {
        if (state.failNextListOnce) {
          state.failNextListOnce = false
          return sendJSON(res, 500, { error: 'internal', message: 'db temporarily busy' }, { kind: 'list_error' })
        }
        const filterAgent = (url.searchParams.get('agent') || '').trim()
        const filterRule = (url.searchParams.get('rule') || '').trim()
        const byRule = {}
        const byAgent = {}
        let totalHits = 0
        const filtered = []
        for (const r of records) {
          totalHits += r.hit_count
          byRule[r.rule] = (byRule[r.rule] || 0) + 1
          byAgent[r.agent] = (byAgent[r.agent] || 0) + 1
          if (filterAgent && r.agent !== filterAgent) continue
          if (filterRule && r.rule !== filterRule) continue
          const { shapes: _s, daily: _d, ...summary } = r
          filtered.push(summary)
        }
        return sendJSON(
          res,
          200,
          {
            records: filtered,
            total: records.length,
            total_hits: totalHits,
            by_rule: byRule,
            by_agent: byAgent,
            agents: Object.keys(byAgent).sort(),
            rules: Object.keys(byRule).sort(),
            retention_days: 90,
            max_records: 1000,
          },
          { kind: 'list', agent: filterAgent, rule: filterRule, count: filtered.length },
        )
      }
      if (state.holdNextList) {
        const pHold = state.holdNextList
        state.holdNextList = null
        pHold.then(finishList)
        return
      }
      return finishList()
    }
    if (p === '/api/admin/screen-fallbacks' && req.method === 'DELETE') {
      const deleted = records.length
      records = []
      return sendJSON(res, 200, { ok: true, deleted }, { kind: 'clear', deleted })
    }
    const exportMatch = /^\/api\/admin\/screen-fallbacks\/([0-9a-f]+)\/export$/.exec(p)
    if (exportMatch && req.method === 'GET') {
      const rec = records.find((r) => r.shape_hash === exportMatch[1])
      if (!rec) return sendJSON(res, 404, { error: 'not_found', message: 'not found' })
      const fixture = {
        format: 'corral-screen-fallback-v1',
        shape_hash: rec.shape_hash,
        agent: rec.agent,
        agent_version: rec.agent_version,
        rule: rec.rule,
        lines: rec.lines,
        fail_line: rec.fail_line,
        fail_index: rec.fail_index,
        fail_shape: rec.fail_shape,
        shapes: rec.shapes,
        first_seen_at: rec.first_seen_at,
        last_seen_at: rec.last_seen_at,
        hit_count: rec.hit_count,
        daily: rec.daily,
      }
      const filename = `screen-fallback-${rec.agent}-${rec.rule}-${rec.shape_hash}.json`
      res.on('finish', () => {
        state.delivered.push({ kind: 'export', hash: rec.shape_hash, filename, status: 200 })
      })
      res.writeHead(200, {
        'Content-Type': 'application/json; charset=utf-8',
        'Cache-Control': 'no-store',
        'Content-Disposition': `attachment; filename="${filename}"`,
      })
      res.end(JSON.stringify(fixture, null, 2) + '\n')
      return
    }
    const detailMatch = /^\/api\/admin\/screen-fallbacks\/([0-9a-f]+)$/.exec(p)
    if (detailMatch && req.method === 'GET') {
      const finishDetail = () => {
        if (state.failNextDetailOnce) {
          state.failNextDetailOnce = false
          return sendJSON(res, 500, { error: 'internal', message: 'detail error' }, { kind: 'detail_error', hash: detailMatch[1] })
        }
        const rec = records.find((r) => r.shape_hash === detailMatch[1])
        if (!rec) return sendJSON(res, 404, { error: 'not_found', message: 'not found' })
        return sendJSON(res, 200, rec, { kind: 'detail', hash: rec.shape_hash })
      }
      if (state.holdNextDetail && state.holdNextDetail.hash === detailMatch[1]) {
        const pHold = state.holdNextDetail.promise
        state.holdNextDetail = null
        pHold.then(finishDetail)
        return
      }
      return finishDetail()
    }
    if (p === '/api/admin/settings' && req.method === 'GET') {
      return sendJSON(res, 200, {
        status: {
          version: '0.2.0-dev',
          commit: 'abcdef1',
          started_at: Math.floor(nowMs / 1000) - 3600,
          uptime_seconds: 3600,
          data_dir_bytes: 1024 * 1024,
          recordings_dir_bytes: 0,
          online_sessions: 1,
          corrald_enabled: true,
          corrald_available: true,
        },
        settings: [
          { key: 'code_server', group: 'features', type: 'bool', value: false, default_value: false, source: 'default', locked: false },
          { key: 'corrald_enabled', group: 'features', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
          { key: 'default_language', group: 'features', type: 'enum', value: 'zh-CN', default_value: 'zh-CN', options: ['zh-CN', 'en'], source: 'default', locked: false },
          { key: 'webhook_prefixes', group: 'features', type: 'string', value: '', default_value: '', source: 'default', locked: false },
          { key: 'reply_refusal_notify', group: 'features', type: 'bool', value: true, default_value: true, source: 'default', locked: false },
        ],
      })
    }
    if (p === '/api/hosts' || p === '/api/sessions') {
      return sendJSON(res, 200, [])
    }
    if (p.startsWith('/api/')) {
      return sendJSON(res, 200, {})
    }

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

  return {
    server,
    state,
    resetRecords,
    setEmpty: () => { records = [] },
    bumpFirstRecordFailShape: (nextShape) => {
      if (records[0]) {
        records[0].hit_count += 1
        records[0].last_seen_at = new Date(Date.now()).toISOString()
        records[0].fail_shape = nextShape
        records[0].shapes = [...records[0].shapes.slice(0, -1), nextShape]
      }
    },
    holdNextList: () => holdOnce((p) => { state.holdNextList = p }),
    holdNextDetail: (hash) => holdOnce((p) => { state.holdNextDetail = { hash, promise: p } }),
  }
}

async function runBrowserTests(bin) {

  const gw = createStubGateway()
  await new Promise((r) => gw.server.listen(0, '127.0.0.1', r))
  const port = gw.server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const cacheBase = join(webDir, 'node_modules', '.cache', 'screen-fallbacks-admin')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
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
        throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text || 'JS error')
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
        await new Promise((r) => setTimeout(r, 60))
      }
    }
    const waitDelivered = async (pred, label, timeoutMs = 10000) => {
      const deadline = Date.now() + timeoutMs
      for (;;) {
        const hit = gw.state.delivered.find(pred)
        if (hit) return hit
        if (Date.now() > deadline) throw new Error(`Timed out waiting for delivered: ${label}`)
        await new Promise((r) => setTimeout(r, 50))
      }
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    if (shotDir) mkdirSync(shotDir, { recursive: true })

    // Prime origin localStorage once before any test hits API endpoints.
    await cdp('Page.navigate', { url: `${baseUrl}/` })
    await waitFor(`location.origin === ${JSON.stringify(baseUrl)} && document.readyState === 'complete'`, 'initial origin ready')

    const setViewportAndOpen = async (width, height, theme, lang, path = '/admin/audit?tab=fallbacks') => {
      gw.state.theme = theme
      gw.state.lang = lang
      const isMobile = width < 760
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 2,
        mobile: isMobile,
      })
      await cdp('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: theme }],
      })
      await evalJS(`(() => {
        localStorage.setItem('corral.theme', ${JSON.stringify(theme)})
        localStorage.setItem('corral.lang', ${JSON.stringify(lang)})
        window.__fbNavMarker = 'prev'
      })()`)
      await cdp('Page.navigate', { url: `${baseUrl}${path}` })
      await waitFor(
        `window.__fbNavMarker !== 'prev' && document.readyState === 'complete' && !!document.querySelector('main.page')`,
        `audit page loaded (${width} ${theme} ${lang})`,
      )
      await waitViewportReady(evalJS, width, height, { mobile: isMobile })
    }

    const assertLayoutGeometry = async (label, width) => {
      const metrics = await evalJS(`(() => {
        const docOverflow = document.documentElement.scrollWidth - window.innerWidth
        const bodyOverflow = document.body.scrollWidth - window.innerWidth
        const main = document.querySelector('main.page')
        const mainRect = main ? main.getBoundingClientRect() : null
        const tabs = [...document.querySelectorAll('[role="tab"]')].map((el) => {
          const r = el.getBoundingClientRect()
          return { text: el.textContent?.trim() || '', w: r.width, h: r.height, left: r.left, right: r.right }
        })
        const buttons = [...document.querySelectorAll('main.page button:not([disabled])')].map((el) => {
          const r = el.getBoundingClientRect()
          const s = getComputedStyle(el)
          return {
            text: el.textContent?.trim() || el.getAttribute('aria-label') || '',
            w: r.width,
            h: r.height,
            sw: el.scrollWidth,
            cw: el.clientWidth,
            visible: r.width > 0 && r.height > 0 && s.visibility !== 'hidden',
          }
        }).filter((b) => b.visible)
        // Check no narrow vertical-column text squishing in list headings / table cells.
        const squished = []
        for (const el of document.querySelectorAll('.desk-fallbacks td, .fallback-item .action, .fallback-section-title')) {
          const r = el.getBoundingClientRect()
          const txt = (el.textContent || '').trim()
          if (txt.length >= 6 && r.width > 0 && r.width < 36 && r.height > 60) {
            squished.push({ text: txt.slice(0, 20), w: r.width, h: r.height })
          }
        }
        return { docOverflow, bodyOverflow, mainRect, tabs, buttons, squished }
      })()`)
      assert.ok(metrics.tabs.length >= 3, `${label}: expected >= 3 audit tabs, got ${metrics.tabs.length}`)
      assert.ok(
        metrics.docOverflow <= 1 && metrics.bodyOverflow <= 1,
        `${label} (${width}px): horizontal page overflow doc=${metrics.docOverflow} body=${metrics.bodyOverflow}`,
      )
      assert.equal(metrics.squished.length, 0, `${label} (${width}px): squished vertical text: ${JSON.stringify(metrics.squished)}`)
      // Check tab buttons do not overlap horizontally.
      for (let i = 1; i < metrics.tabs.length; i++) {
        assert.ok(
          metrics.tabs[i].left >= metrics.tabs[i - 1].right - 1,
          `${label}: tab overlap between ${metrics.tabs[i - 1].text} and ${metrics.tabs[i].text}`,
        )
      }
      // Check buttons are not truncated beyond tolerance (ignoring icon-only / badge buttons).
      for (const b of metrics.buttons) {
        if (b.cw > 0 && b.sw > b.cw + 2) {
          throw new Error(`${label} (${width}px): clipped button "${b.text}" scrollWidth=${b.sw} clientWidth=${b.cw}`)
        }
      }
    }

    const saveShot = async (name) => {
      if (!shotDir) return
      const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotDir, `${shotPrefix}${name}.png`), Buffer.from(data, 'base64'))
    }

    // =========================================================================
    // 1. Load error + Retry flow (desktop 1440 zh-CN)
    // =========================================================================
    gw.state.delivered.length = 0
    gw.state.failNextListOnce = true
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`!!document.querySelector('.inline-error button')`, 'list load error alert')
    await waitDelivered((d) => d.kind === 'list_error', 'list error response finished')
    await evalJS(`document.querySelector('.inline-error button').click()`)
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'retry loaded 3 rows')
    await waitDelivered((d) => d.kind === 'list' && d.count === 3, 'retry list delivered')

    // Verify list renders human-readable reason (not raw rule code), hit count, and hint.
    const listText = await evalJS(`(() => {
      const cells = [...document.querySelectorAll('.desk-fallbacks tbody tr')].map((tr) => [...tr.querySelectorAll('td')].map((td) => td.textContent.trim()))
      const hint = document.querySelector('.desk-body .hint')?.textContent || ''
      return { cells, hint }
    })()`)
    assert.equal(listText.cells.length, 3)
    assert.ok(listText.cells[0][1].includes('回答确认页底部出现无法识别的内容'), `expected human-readable reason, got: ${listText.cells[0][1]}`)
    assert.ok(!listText.cells[0][1].includes('review_bad_tail'), `list must show human-readable reason, not raw code: ${listText.cells[0][1]}`)
    assert.equal(listText.cells[0][2], '127')
    assert.ok(listText.hint.includes('10 分钟'), `hint must explain 10-minute dedup counting: ${listText.hint}`)

    // Verify spacing consistency against adjacent refusals tab.
    const tabMetricsFb = await evalJS(`(() => {
      const bar = document.querySelector('.desk-bar')?.getBoundingClientRect()
      const tabs = document.querySelector('.admin-users-tabs')?.getBoundingClientRect()
      return { barH: bar?.height, tabsTop: tabs?.top, tabsH: tabs?.height }
    })()`)
    await evalJS(`document.querySelectorAll('[role="tab"]')[1].click()`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[1].getAttribute('aria-selected') === 'true'`, 'refusals tab active')
    const tabMetricsRef = await evalJS(`(() => {
      const bar = document.querySelector('.desk-bar')?.getBoundingClientRect()
      const tabs = document.querySelector('.admin-users-tabs')?.getBoundingClientRect()
      return { barH: bar?.height, tabsTop: tabs?.top, tabsH: tabs?.height }
    })()`)
    assert.equal(Math.round(tabMetricsFb.barH), Math.round(tabMetricsRef.barH), 'desk-bar height must match adjacent refusals tab')
    assert.equal(Math.round(tabMetricsFb.tabsTop), Math.round(tabMetricsRef.tabsTop), 'tabs top must match adjacent refusals tab')
    assert.equal(Math.round(tabMetricsFb.tabsH), Math.round(tabMetricsRef.tabsH), 'tabs height must match adjacent refusals tab')
    await evalJS(`document.querySelectorAll('[role="tab"]')[2].click()`)
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'back on fallbacks tab')

    // =========================================================================
    // 2. Filtering (Agent + Reason + Clear filters)
    // =========================================================================
    gw.state.delivered.length = 0
    await evalJS(`(() => {
      const sel = document.querySelector('select[aria-label="按智能体筛选"]')
      const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')
      desc.set.call(sel, 'codex')
      sel.dispatchEvent(new Event('change', { bubbles: true }))
    })()`)
    await waitDelivered((d) => d.kind === 'list' && d.agent === 'codex', 'agent=codex filter delivered')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 1`, 'filtered to 1 codex row')

    // Filter by mismatched rule -> no match -> click clear filters.
    await evalJS(`(() => {
      const sel = document.querySelector('select[aria-label="按原因筛选"]')
      const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')
      desc.set.call(sel, 'review_bad_tail')
      sel.dispatchEvent(new Event('change', { bubbles: true }))
    })()`)
    await waitFor(`!!document.querySelector('.page-none button')`, 'no match state shown')
    await evalJS(`document.querySelector('.page-none button').click()`)
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'filters cleared')

    // =========================================================================
    // 3. Detail load error + retry, failing line highlight, horizontal scroll, Export JSON
    // =========================================================================
    gw.state.delivered.length = 0
    gw.state.failNextDetailOnce = true
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
    await waitDelivered((d) => d.kind === 'detail_error' && d.hash === 'a1b2c3d4e5f60718', 'detail error finished')
    await waitFor(`!!document.querySelector('.desk-aside .inline-error button')`, 'detail load error shown')
    await evalJS(`document.querySelector('.desk-aside .inline-error button').click()`)
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'a1b2c3d4e5f60718', 'detail retry finished')
    await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, 'detail failing line highlighted')

    const detailCheck = await evalJS(`(() => {
      const aside = document.querySelector('.desk-aside')
      const text = aside?.textContent || ''
      const box = aside?.querySelector('.fallback-screen-box')
      const failRows = aside?.querySelectorAll('[data-fail-line="true"]') || []
      const failRowNum = failRows[0]?.querySelector('.fallback-screen-num')?.textContent?.trim() || ''
      const failTag = aside?.querySelector('.fallback-fail-tag')?.textContent?.trim() || ''
      const dailyCols = aside?.querySelectorAll('.fallback-daily-col').length || 0
      return {
        hasRuleCode: text.includes('review_bad_tail'),
        hasLatestSampleNote: text.includes('最近一次样本'),
        failRowCount: failRows.length,
        failRowNum,
        failTag,
        screenScrollable: box ? box.scrollWidth > box.clientWidth : false,
        dailyCols,
      }
    })()`)
    assert.equal(detailCheck.hasRuleCode, true, 'detail must display raw rule code')
    assert.equal(detailCheck.hasLatestSampleNote, true, 'detail must state full-screen shape is the latest sample')
    assert.equal(detailCheck.failRowCount, 1, 'detail must highlight exact single fail_index row')
    assert.equal(detailCheck.failRowNum, '7', 'detail must highlight row #7 (fail_index=6, NOT fail_line=9)')
    assert.ok(detailCheck.failTag.includes('#7'), `fail badge must match fail_index #7, got: ${detailCheck.failTag}`)
    assert.equal(detailCheck.screenScrollable, true, 'full-screen shape box must scroll horizontally for 80-char line')
    assert.equal(detailCheck.dailyCols, 14, 'detail must render 14-day daily chart')

    // Export JSON button
    gw.state.delivered.length = 0
    await evalJS(`document.querySelector('.desk-aside .refusal-actions button').click()`)
    const expDeliv = await waitDelivered((d) => d.kind === 'export' && d.hash === 'a1b2c3d4e5f60718', 'export JSON delivered')
    assert.equal(expDeliv.filename, 'screen-fallback-claude-review_bad_tail-a1b2c3d4e5f60718.json')

    // Select record 3 (fail_index = -1, even though fail_line = 2 < shapes.length) ->
    // MUST highlight 0 rows and MUST NOT show the fail badge!
    gw.state.delivered.length = 0
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="c3d4e5f60718293a"]').click()`)
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'c3d4e5f60718293a', 'record 3 detail delivered')
    await waitFor(
      `document.querySelector('.desk-aside')?.textContent?.includes('ask_unexpected_after_options') && document.querySelectorAll('.desk-aside .fallback-screen-line').length === 4`,
      'record 3 detail rendered',
    )
    const noFailCheck = await evalJS(`(() => {
      const aside = document.querySelector('.desk-aside')
      return {
        failRows: aside?.querySelectorAll('[data-fail-line="true"]').length ?? -1,
        failTags: aside?.querySelectorAll('.fallback-fail-tag').length ?? -1,
        screenLines: aside?.querySelectorAll('.fallback-screen-line').length ?? 0,
      }
    })()`)
    assert.equal(noFailCheck.screenLines, 4, 'record 3 must render its 4 screen shape lines')
    assert.equal(noFailCheck.failRows, 0, 'fail_index=-1 must NOT highlight any row even when fail_line < shapes.length')
    assert.equal(noFailCheck.failTags, 0, 'fail_index=-1 must NOT render a fail badge')
    await saveShot('zh-detail-nofail-1440-light')

    // =========================================================================
    // 4. Screenshots & layout geometry across 390 / 820 / 1440 × light / dark (zh-CN + en)
    // =========================================================================
    const zhMatrix = [
      { w: 1440, h: 900, tag: '1440' },
      { w: 820, h: 1024, tag: '820' },
      { w: 390, h: 844, tag: '390' },
    ]
    for (const theme of ['light', 'dark']) {
      for (const vp of zhMatrix) {
        gw.resetRecords()
        await setViewportAndOpen(vp.w, vp.h, theme, 'zh-CN')
        if (vp.w >= 1024) {
          await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, `list ${vp.tag} ${theme}`)
        } else {
          await waitFor(`document.querySelectorAll('.fallback-item').length === 3`, `list ${vp.tag} ${theme}`)
        }
        await assertLayoutGeometry(`zh-list-${vp.tag}-${theme}`, vp.w)
        await saveShot(`zh-list-${vp.tag}-${theme}`)

        // Open detail
        if (vp.w >= 1024) {
          await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
          await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, `detail ${vp.tag} ${theme}`)
        } else {
          await evalJS(`document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] summary').click()`)
          await waitFor(`!!document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] [data-fail-line="true"]')`, `detail ${vp.tag} ${theme}`)
        }
        await assertLayoutGeometry(`zh-detail-${vp.tag}-${theme}`, vp.w)
        await saveShot(`zh-detail-${vp.tag}-${theme}`)

        // Empty state
        gw.setEmpty()
        await setViewportAndOpen(vp.w, vp.h, theme, 'zh-CN')
        await waitFor(`!!document.querySelector('.empty h2') && !!document.querySelector('.empty p')`, `empty ${vp.tag} ${theme}`)
        await assertLayoutGeometry(`zh-empty-${vp.tag}-${theme}`, vp.w)
        await saveShot(`zh-empty-${vp.tag}-${theme}`)
      }
    }

    // English verification + screenshots at all three widths (390, 820, 1440)
    for (const vp of zhMatrix) {
      gw.resetRecords()
      await setViewportAndOpen(vp.w, vp.h, 'light', 'en')
      if (vp.w >= 1024) {
        await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, `en list ${vp.tag}`)
        await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
        await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, `en detail ${vp.tag}`)
      } else {
        await waitFor(`document.querySelectorAll('.fallback-item').length === 3`, `en list ${vp.tag}`)
        await evalJS(`document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] summary').click()`)
        await waitFor(`!!document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] [data-fail-line="true"]')`, `en detail ${vp.tag}`)
      }
      const enText = await evalJS(`document.querySelector('main.page')?.textContent || ''`)
      assert.ok(enText.includes('Terminal fallbacks'), `en heading missing at ${vp.tag}`)
      assert.ok(enText.includes('Unexpected content appeared below the review option menu'), `en human-readable rule missing at ${vp.tag}`)
      assert.ok(enText.includes('latest sample'), `en latest-sample label missing at ${vp.tag}`)
      assert.ok(enText.includes('10 minutes'), `en dedup hint missing at ${vp.tag}`)
      await assertLayoutGeometry(`en-detail-${vp.tag}-light`, vp.w)
      await saveShot(`en-detail-${vp.tag}-light`)
    }

    // Verify updated reply_refusal_notify setting label & description in Settings (zh-CN and en).
    for (const lang of ['zh-CN', 'en']) {
      await setViewportAndOpen(1440, 900, 'light', lang, '/settings/sysconf/features')
      const expectLabel =
        lang === 'zh-CN'
          ? '对话页无法识别或回答被拒时通知管理员'
          : 'Notify administrators on terminal fallbacks or answer refusals'
      await waitFor(
        `(document.querySelector('main.page')?.textContent || '').includes(${JSON.stringify(expectLabel)})`,
        `settings reply_refusal_notify label (${lang})`,
      )
      await saveShot(`${lang === 'zh-CN' ? 'zh' : 'en'}-settings-notify-1440-light`)
    }

    // =========================================================================
    // 5. Clear all confirmation dialog (cancel preserves records, confirm clears to empty state)
    // =========================================================================
    gw.resetRecords()
    gw.state.delivered.length = 0
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'ready to test clear')
    await evalJS(`(() => {
      const btns = [...document.querySelectorAll('.desk-bar button')]
      const clr = btns.find((b) => b.textContent.includes('清空'))
      clr.click()
    })()`)
    await waitFor(`!!document.querySelector('[role="dialog"], dialog[open], .dialog')`, 'clear confirm dialog open')
    // Cancel first -> records stay intact.
    await evalJS(`(() => {
      const dlg = document.querySelector('[role="dialog"], dialog[open], .dialog')
      const cancelBtn = [...dlg.querySelectorAll('button')].find((b) => b.textContent.includes('取消'))
      cancelBtn.click()
    })()`)
    await waitFor(`!document.querySelector('[role="dialog"], dialog[open], .dialog')`, 'clear confirm dialog closed')
    assert.equal(await evalJS(`document.querySelectorAll('.desk-fallbacks tbody tr').length`), 3, 'cancel must not clear records')

    // Confirm clear -> DELETE delivered -> empty state displayed with explanation body.
    await evalJS(`(() => {
      const btns = [...document.querySelectorAll('.desk-bar button')]
      const clr = btns.find((b) => b.textContent.includes('清空'))
      clr.click()
    })()`)
    await waitFor(`!!document.querySelector('[role="dialog"], dialog[open], .dialog')`, 'clear confirm dialog reopen')
    await evalJS(`(() => {
      const dlg = document.querySelector('[role="dialog"], dialog[open], .dialog')
      const okBtn = [...dlg.querySelectorAll('button')].find((b) => b.classList.contains('btn-danger') || b.textContent.trim() === '清空')
      okBtn.click()
    })()`)
    await waitDelivered((d) => d.kind === 'clear' && d.deleted === 3, 'DELETE screen-fallbacks finished')
    await waitFor(`!!document.querySelector('.empty h2') && !!document.querySelector('.empty p')`, 'empty state after clear')
    const emptyCopy = await evalJS(`({
      title: document.querySelector('.empty h2')?.textContent?.trim() || '',
      body: document.querySelector('.empty p')?.textContent?.trim() || '',
    })`)
    assert.ok(emptyCopy.title.includes('退回终端'), `empty title = ${emptyCopy.title}`)
    assert.ok(emptyCopy.body.includes('留下一条记录') && emptyCopy.body.includes('原文'), `empty body must explain what appears here: ${emptyCopy.body}`)

    // =========================================================================
    // 6. Round 3 regression checks (Items 8, 9, 11, 12)
    // =========================================================================

    // Item 12: Keyboard scrollability & accessible names on failing-line and full-screen shape boxes.
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'item 12 ready')
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
    await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, 'item 12 detail loaded')
    const kbdScrollCheck = await evalJS(`(() => {
      const pre = document.querySelector('.desk-aside .fallback-fail-pre')
      const box = document.querySelector('.desk-aside .fallback-screen-box')
      if (!pre || !box) return null
      pre.focus()
      const preStyle = getComputedStyle(pre)
      box.focus()
      const boxStyle = getComputedStyle(box)
      return {
        preTabIndex: pre.tabIndex,
        preLabel: pre.getAttribute('aria-label') || '',
        preRole: pre.getAttribute('role') || '',
        preShadow: preStyle.boxShadow,
        boxTabIndex: box.tabIndex,
        boxLabel: box.getAttribute('aria-label') || '',
        boxRole: box.getAttribute('role') || '',
        boxShadow: boxStyle.boxShadow,
      }
    })()`)
    assert.ok(kbdScrollCheck, 'scroll boxes missing')
    assert.equal(kbdScrollCheck.preTabIndex, 0, 'fallback-fail-pre must have tabIndex=0 for keyboard scrolling')
    assert.ok(kbdScrollCheck.preLabel.length > 0, 'fallback-fail-pre must have aria-label')
    assert.equal(kbdScrollCheck.boxTabIndex, 0, 'fallback-screen-box must have tabIndex=0 for keyboard scrolling')
    assert.ok(kbdScrollCheck.boxLabel.length > 0, 'fallback-screen-box must have aria-label')

    // Item 8 (Desktop): During an in-flight refresh, switching selection to row 2 must
    // reload detail for row 2 (latest selection, NOT stale row 1) and discard stale row 1 detail.
    gw.state.delivered.length = 0
    const releaseList = gw.holdNextList()
    await evalJS(`(() => {
      const btn = [...document.querySelectorAll('.desk-bar button')].find((b) => b.textContent.includes('刷新'))
      btn.click()
    })()`)
    // Switch selection from row 1 to row 2 while list refresh is still in flight.
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="b2c3d4e5f6071829"]').click()`)
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'b2c3d4e5f6071829', 'row 2 initial detail delivered')
    gw.state.delivered.length = 0
    releaseList()
    await waitDelivered((d) => d.kind === 'list', 'held refresh list delivered')
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'b2c3d4e5f6071829', 'refresh must reload latest selected row 2 detail')
    assert.equal(
      gw.state.delivered.some((d) => d.kind === 'detail' && d.hash === 'a1b2c3d4e5f60718'),
      false,
      'refresh must NOT reload stale row 1 detail after user switched to row 2',
    )

    // Item 8 (Narrow 390px): Expanding an item and clicking Refresh must keep it expanded
    // and reload its detail (never leaving it blank!).
    gw.resetRecords()
    await setViewportAndOpen(390, 844, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.fallback-item').length === 3`, 'mobile item 8 ready')
    await evalJS(`document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] summary').click()`)
    await waitFor(`!!document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] .fallback-screen-line')`, 'mobile item 1 expanded')
    gw.bumpFirstRecordFailShape('──── UPDATED 9999 ────')
    gw.state.delivered.length = 0
    await evalJS(`document.querySelector('button[aria-label="刷新"]').click()`)
    await waitDelivered((d) => d.kind === 'list', 'mobile refresh list delivered')
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'a1b2c3d4e5f60718', 'mobile expanded item detail reloaded on refresh')
    await waitFor(
      `document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"]')?.open === true && (document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] .fallback-fail-pre')?.textContent || '').includes('UPDATED')`,
      'mobile expanded item stays open with fresh detail after refresh',
    )

    // Item 9: Filter failure must NOT keep showing old records as if they matched the new filter,
    // and must show LoadError with retry; Clear success must immediately drop old list/details even if reload fails.
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'item 9 ready')
    gw.state.delivered.length = 0
    gw.state.failNextListOnce = true
    await evalJS(`(() => {
      const sel = document.querySelector('select[aria-label="按智能体筛选"]')
      const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')
      desc.set.call(sel, 'codex')
      sel.dispatchEvent(new Event('change', { bubbles: true }))
    })()`)
    await waitDelivered((d) => d.kind === 'list_error', 'filter error delivered')
    await waitFor(`!!document.querySelector('.inline-error button')`, 'filter failure must render LoadError with retry')
    assert.equal(
      await evalJS(`document.querySelectorAll('.desk-fallbacks tbody tr').length`),
      0,
      'filter failure must not leave stale pre-filter rows visible',
    )
    // Click retry -> filtered codex row loads!
    await evalJS(`document.querySelector('.inline-error button').click()`)
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 1`, 'filter retry loaded 1 codex row')

    // Clear succeeds, then follow-up GET fails -> old rows & detail must already be cleared and LoadError shown!
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'item 9 clear ready')
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
    await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, 'item 9 detail open before clear')
    gw.state.delivered.length = 0
    gw.state.failNextListOnce = true
    await evalJS(`(() => {
      const clr = [...document.querySelectorAll('.desk-bar button')].find((b) => b.textContent.includes('清空'))
      clr.click()
    })()`)
    await waitFor(`!!document.querySelector('[role="dialog"], dialog[open], .dialog')`, 'clear dialog open for item 9')
    await evalJS(`(() => {
      const dlg = document.querySelector('[role="dialog"], dialog[open], .dialog')
      const okBtn = [...dlg.querySelectorAll('button')].find((b) => b.classList.contains('btn-danger') || b.textContent.trim() === '清空')
      okBtn.click()
    })()`)
    await waitDelivered((d) => d.kind === 'clear', 'item 9 DELETE finished')
    await waitDelivered((d) => d.kind === 'list_error', 'item 9 post-clear GET failed')
    await waitFor(`!!document.querySelector('.inline-error button')`, 'post-clear reload error must render LoadError')
    assert.equal(
      await evalJS(`document.querySelectorAll('.desk-fallbacks tbody tr').length`),
      0,
      'cleared rows must not stay visible when post-clear GET fails',
    )
    assert.equal(
      await evalJS(`document.querySelectorAll('.desk-aside').length`),
      0,
      'detail aside must be cleared when clear succeeds',
    )

    // Item 11: When already on /admin/audit, changing URL ?tab= (e.g. clicking an alert or
    // popstate) must switch active tab to fallbacks / refusals / audit; manual click still works.
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN', '/admin/audit')
    await waitFor(`document.querySelectorAll('[role="tab"]')[0]?.getAttribute('aria-selected') === 'true'`, 'starts on audit log tab')
    await evalJS(`(() => {
      history.pushState(null, '', '/admin/audit?tab=fallbacks')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })()`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[2]?.getAttribute('aria-selected') === 'true'`, 'URL change to ?tab=fallbacks switches tab')
    await evalJS(`(() => {
      history.pushState(null, '', '/admin/audit?tab=refusals')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })()`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[1]?.getAttribute('aria-selected') === 'true'`, 'URL change to ?tab=refusals switches tab')
    // Manual click syncs URL via replaceState (no history push) so clicking a notification
    // for the original tab later still navigates and switches tabs (Round 4 Item 6 Trigger 1).
    const histLenBefore = await evalJS(`history.length`)
    await evalJS(`document.querySelectorAll('[role="tab"]')[0].click()`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[0]?.getAttribute('aria-selected') === 'true'`, 'manual click switches back to audit tab')
    const afterManual = await evalJS(`({ search: location.search, len: history.length })`)
    assert.equal(afterManual.search, '', 'manual switch to audit tab must sync URL search (remove ?tab=)')
    assert.equal(afterManual.len, histLenBefore, 'manual tab switch must use replaceState (no extra history entry)')

    // Round 4 Item 6 Trigger 2: Service Worker `open` message (notifyopen onOpenRequest path)
    // updates URL via replaceState and switches active tab to fallbacks / refusals immediately.
    await evalJS(`navigator.serviceWorker.dispatchEvent(new MessageEvent('message', { data: { t: 'open', url: '/admin/audit?tab=fallbacks' } }))`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[2]?.getAttribute('aria-selected') === 'true'`, 'SW open message switches to fallbacks tab')
    await evalJS(`navigator.serviceWorker.dispatchEvent(new MessageEvent('message', { data: { t: 'open', url: '/admin/audit?tab=refusals' } }))`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[1]?.getAttribute('aria-selected') === 'true'`, 'SW open message switches to refusals tab')

    // Round 4 Item 5: Filter change & tab re-entry must invalidate stale detail cache when
    // hit_count / last_seen_at changed and refetch visible detail.
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, 'r4 item 5 ready')
    await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
    await waitFor(`!!document.querySelector('.desk-aside [data-fail-line="true"]')`, 'r4 item 5 initial detail')
    gw.bumpFirstRecordFailShape('──── FILTER_FRESH 8888 ────')
    gw.state.delivered.length = 0
    await evalJS(`(() => {
      const sel = document.querySelector('select[aria-label="按智能体筛选"]')
      const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')
      desc.set.call(sel, 'claude')
      sel.dispatchEvent(new Event('change', { bubbles: true }))
    })()`)
    await waitDelivered((d) => d.kind === 'list' && d.agent === 'claude', 'r4 item 5 filtered list delivered')
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'a1b2c3d4e5f60718', 'r4 item 5 detail refetched after filter')
    await waitFor(
      `(document.querySelector('.desk-aside .fallback-fail-pre')?.textContent || '').includes('FILTER_FRESH')`,
      'r4 item 5 detail updated after filter',
    )
    // Switch tab away and back after another update -> detail must refetch again!
    await evalJS(`document.querySelectorAll('[role="tab"]')[0].click()`)
    await waitFor(`document.querySelectorAll('[role="tab"]')[0]?.getAttribute('aria-selected') === 'true'`, 'switched to audit tab')
    gw.bumpFirstRecordFailShape('──── REENTER_FRESH 9999 ────')
    gw.state.delivered.length = 0
    await evalJS(`document.querySelectorAll('[role="tab"]')[2].click()`)
    await waitDelivered((d) => d.kind === 'list', 'r4 item 5 re-enter list delivered')
    await waitDelivered((d) => d.kind === 'detail' && d.hash === 'a1b2c3d4e5f60718', 'r4 item 5 detail refetched after tab re-entry')
    await waitFor(
      `(document.querySelector('.desk-aside .fallback-fail-pre')?.textContent || '').includes('REENTER_FRESH')`,
      'r4 item 5 detail updated after tab re-entry',
    )

    // Round 4 Item 8: Activating a reason filter chip keeps chips mounted and preserves
    // keyboard focus during loading (does not drop focus to document.body).
    gw.resetRecords()
    await setViewportAndOpen(1440, 900, 'light', 'zh-CN')
    await waitFor(`document.querySelectorAll('.fallback-chip').length === 3`, 'r4 item 8 chips ready')
    const releaseChipList = gw.holdNextList()
    const chipFocusWhileLoading = await evalJS(`(() => {
      const chip = document.querySelector('.fallback-chip')
      chip.focus()
      chip.click()
      return {
        chipCount: document.querySelectorAll('.fallback-chip').length,
        sameFocused: document.activeElement === chip,
        tag: document.activeElement?.tagName || '',
      }
    })()`)
    // Wait one tick for React re-render while list request is still held.
    await new Promise((r) => setTimeout(r, 80))
    const chipFocusAfterRender = await evalJS(`(() => {
      const active = document.activeElement
      return {
        chipCount: document.querySelectorAll('.fallback-chip').length,
        isChipFocused: !!active && active.classList.contains('fallback-chip'),
        tag: active?.tagName || '',
      }
    })()`)
    releaseChipList()
    await waitDelivered((d) => d.kind === 'list', 'r4 item 8 chip list delivered')
    assert.ok(chipFocusWhileLoading.chipCount >= 3 && chipFocusAfterRender.chipCount >= 3, 'reason filter chips must stay mounted during loading')
    assert.equal(chipFocusAfterRender.isChipFocused, true, `keyboard focus must remain on chip during loading, got activeElement=${chipFocusAfterRender.tag}`)

    assert.equal(pageErrors.length, 0, `unexpected browser runtime errors: ${pageErrors.join('; ')}`)
    console.log('test-screen-fallbacks-admin: all real Chrome behavior and layout checks passed')
  } finally {
    try { ws?.close() } catch {}
    if (proc.exitCode === null) {
      const exited = new Promise((r) => proc.once('exit', r))
      try { proc.kill('SIGKILL') } catch {}
      await Promise.race([exited, new Promise((r) => setTimeout(r, 2000))])
    }
    try { gw.server.close() } catch {}
    try { rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {}
  }
}

const chromeBin = findChromium()
if (!chromeBin || typeof WebSocket === 'undefined') {
  if (shotDir) {
    throw new Error('headless Chromium and global WebSocket (Node 22+ or --experimental-websocket) are required when FALLBACK_SHOT_DIR is set')
  }
  console.log('SKIP test-screen-fallbacks-admin: requires headless Chromium + global WebSocket (Node 22+ or --experimental-websocket)')
  process.exit(0)
}

await runBrowserTests(chromeBin)
