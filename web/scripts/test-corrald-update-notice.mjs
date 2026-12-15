// Tests for Item C: Corrald update notice title, build date/full-version body,
// changelog entry link, and 24-hour per-host deduplication (unit + browser).

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import crypto from 'node:crypto'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = path.join(os.homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch { /* ignore */ }
  }
  return candidates.find((p) => existsSync(p)) || null
}

const rootDir = fileURLToPath(new URL('..', import.meta.url))
const distDir = path.join(rootDir, 'dist')

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function toDataUrl(tsCode) {
  const js = ts.transpileModule(tsCode, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.React,
    },
  }).outputText
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

async function runUnitTests() {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'zh-CN' } }
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
  const storageStub = toDataUrl(`export const local = { get: () => null, set: () => {} }\n`)
  const logicMod = await import(toDataUrl(readSrc('../src/corraldLogic.ts')))
  const i18nMod = await import(
    toDataUrl(readSrc('../src/i18n.ts').replace(/from ['"]\.\/storage['"]/, `from '${storageStub}'`)),
  )

  // 1. i18n title must no longer include truncated "{version}" (0.2.0).
  i18nMod.setLang('zh-CN')
  assert.equal(i18nMod.t('corrald.note.updatedTitle'), '辅助进程已更新')
  i18nMod.setLang('en')
  assert.equal(i18nMod.t('corrald.note.updatedTitle'), 'Helper daemon updated')

  // 2. Build date extraction & body formatting (relative to current year).
  const nowYear = new Date().getFullYear()
  assert.equal(typeof logicMod.extractCorraldBuildDate, 'function', 'extractCorraldBuildDate must be exported')
  assert.equal(typeof logicMod.formatCorraldBuildLabel, 'function', 'formatCorraldBuildLabel must be exported')
  assert.equal(typeof logicMod.formatCorraldUpdatedBody, 'function', 'formatCorraldUpdatedBody must be exported')

  // 2a. Full version stamp with YYYYMMDD-HHMMSS.
  const stampVer = `v0.2.0-workbench-${nowYear}1216-053000-23113366`
  assert.deepEqual(logicMod.extractCorraldBuildDate(stampVer), { year: nowYear, month: 12, day: 16 })
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', stampVer, 0, 'zh-CN', nowYear),
    'host-a · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', stampVer, 0, 'en', nowYear),
    'host-a · Dec 16 build',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('2 台主机', stampVer, 0, 'zh-CN', nowYear),
    '2 台主机 · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('2 hosts', stampVer, 0, 'en', nowYear),
    '2 hosts · Dec 16 build',
  )

  // 2b. Different year includes year.
  const prevYear = nowYear - 1
  const prevStamp = `v0.2.0-workbench-${prevYear}0305-100000-abcdef12`
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', prevStamp, 0, 'zh-CN', nowYear),
    `host-a · ${prevYear} 年 3 月 5 日的版本`,
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', prevStamp, 0, 'en', nowYear),
    `host-a · Mar 5, ${prevYear} build`,
  )

  // 2c. No date in version string, valid Unix timestamp in new_release -> use new_release date.
  const relTs = Math.floor(new Date(nowYear, 11, 16, 12, 0, 0).getTime() / 1000)
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-dev', relTs, 'zh-CN', nowYear),
    'host-a · 12 月 16 日的版本',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-dev', relTs, 'en', nowYear),
    'host-a · Dec 16 build',
  )

  // 2d. No date anywhere (small synthetic release like 2000 or 0) -> show FULL version string, never fabricate or truncate to 0.2.0.
  assert.equal(logicMod.extractCorraldBuildDate('v0.2.0-custom-abc123', 2000), null)
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-custom-abc123', 2000, 'zh-CN', nowYear),
    'host-a · v0.2.0-custom-abc123',
  )
  assert.equal(
    logicMod.formatCorraldUpdatedBody('host-a', 'v0.2.0-custom-abc123', 0, 'en', nowYear),
    'host-a · v0.2.0-custom-abc123',
  )
  assert.equal(logicMod.formatCorraldUpdatedBody('host-a', '', 0, 'zh-CN', nowYear), 'host-a')

  // 3. 24-hour per-host deduplication in groupCorraldUpdateNotices.
  const nowSec = Math.floor(Date.now() / 1000)
  // 3a. Same host fails twice with different target versions within 24h -> keep ONLY latest failure, include both IDs in allIds & failureIds.
  const gTwoFails = logicMod.groupCorraldUpdateNotices([
    { id: 10, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 7200 },
    { id: 11, host_id: 1, host_name: 'host-a', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: false, created_at: nowSec - 600 },
  ])
  assert.equal(gTwoFails.failures.length, 1, 'two failures for same host within 24h must collapse to 1')
  assert.equal(gTwoFails.failures[0].id, 11, 'must keep latest failure')
  assert.deepEqual(gTwoFails.allIds.sort((a, b) => a - b), [10, 11])
  assert.deepEqual(gTwoFails.failureIdsByNoticeId?.[11]?.slice().sort((a, b) => a - b), [10, 11])

  // 3b. Same host fails then succeeds within 24h -> keep ONLY latest success, no stale failure toast, both IDs marked seen together.
  const gFailThenOk = logicMod.groupCorraldUpdateNotices([
    { id: 20, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 3600 },
    { id: 21, host_id: 2, host_name: 'host-b', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: true, created_at: nowSec - 300 },
  ])
  assert.equal(gFailThenOk.failures.length, 0, 'older failure superseded by success within 24h must not stack')
  assert.ok(gFailThenOk.mergedSuccess)
  assert.equal(gFailThenOk.mergedSuccess.hostCount, 1)
  assert.equal(gFailThenOk.mergedSuccess.version, 'v0.2.0-c')
  assert.deepEqual(gFailThenOk.mergedSuccess.ids.slice().sort((a, b) => a - b), [20, 21])

  // 3c. Same host fails >24h apart -> both kept (outside 24h window).
  const gOver24h = logicMod.groupCorraldUpdateNotices([
    { id: 30, host_id: 3, host_name: 'host-c', old_version: 'v0.2.0-a', new_version: 'v0.2.0-b', new_release: 100, success: false, created_at: nowSec - 90000 },
    { id: 31, host_id: 3, host_name: 'host-c', old_version: 'v0.2.0-a', new_version: 'v0.2.0-c', new_release: 200, success: false, created_at: nowSec - 100 },
  ])
  assert.equal(gOver24h.failures.length, 2, 'updates more than 24h apart are not collapsed')

  // 3d. Different hosts within 24h both remain distinct.
  const gTwoHosts = logicMod.groupCorraldUpdateNotices([
    { id: 40, host_id: 4, host_name: 'host-d', old_version: 'v0.2.0-a', new_version: stampVer, new_release: 100, success: true, created_at: nowSec - 500 },
    { id: 41, host_id: 5, host_name: 'host-e', old_version: 'v0.2.0-a', new_version: stampVer, new_release: 100, success: true, created_at: nowSec - 400 },
  ])
  assert.equal(gTwoHosts.mergedSuccess?.hostCount, 2)
  assert.deepEqual(gTwoHosts.mergedSuccess?.ids.slice().sort((a, b) => a - b), [40, 41])

  console.log('corrald-update-notice unit tests: passed')
}

// --- Browser test helpers ---
const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
  '.json': 'application/json',
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms))
}

async function waitFor(label, fn, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    const v = await fn()
    if (v) return v
    await sleep(30)
  }
  throw new Error(`Timed out waiting for ${label}`)
}

function openCdpSocket(wsUrl) {
  const u = new URL(wsUrl)
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64')
    const socket = net.connect(Number(u.port), u.hostname)
    let handshakeDone = false
    let buf = Buffer.alloc(0)
    const listeners = []
    let fragChunks = []

    const writeFrame = (opcode, payload) => {
      const len = payload.length
      const mask = crypto.randomBytes(4)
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

    socket.on('connect', () => {
      socket.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\nHost: ${u.host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: ${key}\r\nSec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    socket.on('error', (err) => {
      if (!handshakeDone) reject(err)
    })
    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!handshakeDone) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        buf = buf.subarray(end + 4)
        handshakeDone = true
        resolve({
          send: (text) => writeFrame(0x1, Buffer.from(text, 'utf8')),
          onMessage: (fn) => listeners.push(fn),
          close: () => socket.destroy(),
        })
      }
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
        if (opcode === 0x9) writeFrame(0xa, data)
        else if (opcode === 0x8) socket.end()
        else if (opcode === 0x1 || opcode === 0x0) {
          fragChunks.push(data)
          if (fin) {
            const text = Buffer.concat(fragChunks).toString('utf8')
            fragChunks = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    })
  })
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

async function runBrowserTests() {
  const chromePath = findChrome()
  if (!chromePath) throw new Error('Chrome not found for corrald-update-notice browser test')

  const nowYear = new Date().getFullYear()
  const nowSec = Math.floor(Date.now() / 1000)
  const ver1 = `v0.2.0-workbench-${nowYear}1215-090000-aaaa1111`
  const ver2 = `v0.2.0-workbench-${nowYear}1216-053000-bbbb2222`

  let currentNotices = []
  const seenBatches = []
  const changelogReqs = []

  const appServer = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = u.pathname
    if (p === '/api/bootstrap') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        instance: 'inst-c',
        setup: false,
        user: { id: 7, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true },
        oidc: { enabled: false, button: '' },
        allow_password: true,
        require_totp: false,
        version: 'v0.2.0',
      }))
      return
    }
    if (p === '/api/hosts') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify([{ id: 10, name: 'host-a', address: '10.0.0.10', port: 22, username: 'dev', auth: 'key', status: 'online' }]))
      return
    }
    if (p === '/api/sessions' || p === '/api/shared' || p === '/api/credentials') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('[]')
      return
    }
    if (p === '/api/corrald/notices') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ notices: currentNotices, scope_changes: [] }))
      return
    }
    if (p === '/api/corrald/notices/seen' && req.method === 'POST') {
      let body = ''
      req.on('data', (c) => (body += c))
      req.on('end', () => {
        const parsed = JSON.parse(body || '{}')
        const ids = Array.isArray(parsed.ids) ? parsed.ids : []
        seenBatches.push(ids)
        currentNotices = currentNotices.filter((n) => !ids.includes(n.id))
        res.writeHead(200, { 'Content-Type': 'application/json' })
        res.end('{"ok":true}')
      })
      return
    }
    if (p === '/api/corrald/changelog') {
      changelogReqs.push(u.searchParams.get('version') || '')
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        current_version: u.searchParams.get('version') || ver2,
        current_release: 100,
        entries: [
          {
            version: `${nowYear}-12-16`,
            zh: ['修复了命令补全面板的等待时机。'],
            en: ['Improved slash-command palette wait handling.'],
          },
        ],
      }))
      return
    }
    if (p === '/api/corrald/changelog/seen') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{"ok":true}')
      return
    }
    if (p.startsWith('/api/')) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{}')
      return
    }
    const fp = path.join(distDir, p === '/' ? 'index.html' : p.replace(/^\/+/, ''))
    try {
      const data = readFileSync(fp)
      res.writeHead(200, { 'Content-Type': MIME[path.extname(fp)] || 'application/octet-stream' })
      res.end(data)
    } catch {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(readFileSync(path.join(distDir, 'index.html')))
    }
  })

  await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
  const port = appServer.address().port
  const baseUrl = `http://127.0.0.1:${port}`
  const userDataDir = mkdtempSync(path.join(os.tmpdir(), 'corral-c-notice-'))
  let proc = null
  let cdp = null

  try {
    proc = spawn(chromePath, [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ], {
      stdio: ['ignore', 'pipe', 'pipe'],
      env: { ...process.env, XDG_CONFIG_HOME: userDataDir, XDG_CACHE_HOME: userDataDir },
    })
    const wsUrl = await new Promise((resolve, reject) => {
      let stderr = ''
      const timer = setTimeout(() => reject(new Error(`Chrome start timeout: ${stderr}`)), 15000)
      proc.stderr.on('data', (d) => {
        stderr += d.toString()
        const m = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/)
        if (m) {
          clearTimeout(timer)
          resolve(m[1])
        }
      })
    })
    const pageTarget = await waitPageTarget(Number(new URL(wsUrl).port))
    cdp = await openCdp(pageTarget.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')

    // Seed origin once so localStorage is writable without racing notice polls.
    await cdp.send('Page.navigate', { url: `${baseUrl}/` })
    await waitFor('origin ready', () => cdp.evalJs(`location.origin === ${JSON.stringify(baseUrl)}`))

    for (const lang of ['zh-CN', 'en']) {
      for (const vp of [{ w: 390, h: 844 }, { w: 820, h: 1180 }, { w: 1440, h: 900 }]) {
        seenBatches.length = 0
        changelogReqs.length = 0
        currentNotices = []
        await cdp.send('Emulation.setDeviceMetricsOverride', {
          width: vp.w,
          height: vp.h,
          deviceScaleFactor: 1,
          mobile: vp.w < 700,
        })
        await cdp.evalJs(`localStorage.setItem('corral.lang', ${JSON.stringify(lang)})`)
        await cdp.send('Page.navigate', { url: 'about:blank' })
        await sleep(20)
        currentNotices = [
          {
            id: 101,
            host_id: 10,
            host_name: 'host-a',
            old_version: 'v0.2.0-old',
            new_version: ver1,
            new_release: 100,
            success: true,
            created_at: nowSec - 1800,
          },
        ]
        await cdp.send('Page.navigate', { url: `${baseUrl}/hosts` })
        await waitViewportReady(cdp.evalJs, vp.w, vp.h, { mobile: vp.w < 700 })

        // Wait for first toast to render and be marked seen.
        const firstToast = await waitFor(`toast1 (${lang}@${vp.w})`, async () => {
          return cdp.evalJs(`(() => {
            const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
            if (nodes.length === 0) return null
            return nodes.map((el) => ({
              title: el.querySelector('.toast-title')?.textContent?.trim() || '',
              body: el.querySelector('.toast-body')?.textContent?.trim() || '',
              action: el.querySelector('.toast-action')?.textContent?.trim() || '',
              rect: el.getBoundingClientRect().toJSON(),
            }))
          })()`)
        })
        assert.equal(firstToast.length, 1, `${lang}@${vp.w}: expected 1 toast`)
        assert.equal(
          firstToast[0].title,
          lang === 'zh-CN' ? '辅助进程已更新' : 'Helper daemon updated',
          `${lang}@${vp.w}: title must not contain 0.2.0`,
        )
        assert.equal(
          firstToast[0].body,
          lang === 'zh-CN' ? 'host-a · 12 月 15 日的版本' : 'host-a · Dec 15 build',
        )
        assert.equal(
          firstToast[0].action,
          lang === 'zh-CN' ? '更新内容' : 'Release notes',
          `${lang}@${vp.w}: action button must show changelog link label`,
        )
        assert.ok(firstToast[0].rect.right <= vp.w + 1, `${lang}@${vp.w}: toast must not overflow right edge`)
        await waitFor('seen1', () => seenBatches.flat().includes(101))

        // Now deliver a SECOND update for the SAME host within 24h while toast #1 is still visible!
        currentNotices = [
          {
            id: 102,
            host_id: 10,
            host_name: 'host-a',
            old_version: ver1,
            new_version: ver2,
            new_release: 200,
            success: true,
            created_at: nowSec - 60,
          },
        ]
        await cdp.evalJs(`window.dispatchEvent(new CustomEvent('corral.corraldNoticesRefresh'))`)
        const secondToast = await waitFor(`toast2 replaced (${lang}@${vp.w})`, async () => {
          return cdp.evalJs(`(() => {
            const nodes = Array.from(document.querySelectorAll('.toast.is-notice'))
            const bodies = nodes.map((el) => el.querySelector('.toast-body')?.textContent?.trim() || '')
            if (!bodies.some((b) => b.includes('16'))) return null
            return nodes.map((el) => ({
              title: el.querySelector('.toast-title')?.textContent?.trim() || '',
              body: el.querySelector('.toast-body')?.textContent?.trim() || '',
            }))
          })()`)
        })
        assert.equal(
          secondToast.length,
          1,
          `${lang}@${vp.w}: second update for same host within 24h must REPLACE, not stack (got ${JSON.stringify(secondToast)})`,
        )
        assert.equal(
          secondToast[0].body,
          lang === 'zh-CN' ? 'host-a · 12 月 16 日的版本' : 'host-a · Dec 16 build',
        )
        await waitFor('seen2', () => seenBatches.flat().includes(102))

        // Click the changelog link on the toast -> opens CorraldChangelogDialog for ver2.
        const expectEntry = lang === 'zh-CN' ? '修复了命令补全面板的等待时机' : 'Improved slash-command palette wait handling'
        await cdp.evalJs(`document.querySelector('.toast.is-notice .toast-action')?.click()`)
        const dlgText = await waitFor(`changelog dialog (${lang}@${vp.w})`, async () => {
          const txt = await cdp.evalJs(`document.querySelector('.corrald-changelog-dialog')?.innerText || ''`)
          return txt.includes(expectEntry) ? txt : ''
        })
        assert.ok(changelogReqs.includes(ver2), `${lang}@${vp.w}: changelog request must pass full version ${ver2}`)
        assert.ok(dlgText.includes(expectEntry), `${lang}@${vp.w}: changelog dialog must display matching entry`)
      }
    }
    console.log('corrald-update-notice browser tests (zh-CN + en x 390/820/1440): passed')
  } finally {
    try { cdp?.close() } catch { /* ignore */ }
    try { proc?.kill('SIGKILL') } catch { /* ignore */ }
    try { appServer?.closeAllConnections?.() } catch { /* ignore */ }
    try { appServer?.close() } catch { /* ignore */ }
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch { /* ignore */ }
  }
}

await runUnitTests()
await runBrowserTests()
