import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}) {
  let code = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    code = code.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText: js } = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

// Browser globals for importing router, i18n, pageText, and TermConnection.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'en', onLine: true }, configurable: true, writable: true })
globalThis.document = {
  documentElement: { lang: 'en' },
  visibilityState: 'visible',
  addEventListener: () => {},
  removeEventListener: () => {},
}
globalThis.window = {
  location: { origin: 'https://ssh.example.com', protocol: 'https:', host: 'ssh.example.com', pathname: '/t/s1', search: '' },
  addEventListener: () => {},
  removeEventListener: () => {},
  setTimeout: globalThis.setTimeout.bind(globalThis),
  clearTimeout: globalThis.clearTimeout.bind(globalThis),
  setInterval: () => 0,
  clearInterval: () => {},
}
globalThis.location = globalThis.window.location

// Stub React for router.ts import (only pure helpers are exercised).
const reactStubUrl = 'data:text/javascript;base64,' + Buffer.from('export const useEffect = () => {}; export const useState = (v) => [v, () => {}];').toString('base64')
const linkPolicyUrl = loadTs('../src/linkPolicy.ts')
const routerUrl = loadTs('../src/router.ts', { react: reactStubUrl, './linkPolicy': linkPolicyUrl })
const i18nUrl = loadTs('../src/i18n.ts')
const apiUrl = loadTs('../src/api.ts', { './i18n': i18nUrl })
const pageTextUrl = loadTs('../src/pages/pageText.ts', { '../i18n': i18nUrl, '../api': apiUrl })

const router = await import(routerUrl)
const i18n = await import(i18nUrl)
const pageText = await import(pageTextUrl)

// ============================================================================
// A29: safeNextPath & isServerRoute for /fwd/{id} return after password login
// ============================================================================
{
  assert.equal(router.safeNextPath('?next=%2Ffwd%2Fabc123%3Freturn%3D%2Fhello'), '/fwd/abc123?return=/hello')
  assert.equal(router.safeNextPath('?next=%2Fhosts'), '/hosts')
  assert.equal(router.safeNextPath('?next=//evil.example/x'), '/')
  assert.equal(router.safeNextPath('?next=/\\evil.example'), '/')
  assert.equal(router.safeNextPath('?next=https://evil.example'), '/')
  assert.equal(router.safeNextPath('?next=/ok\nLocation:x'), '/')
  assert.equal(router.safeNextPath(''), '/')

  assert.equal(router.isServerRoute('/fwd/abc123'), true)
  assert.equal(router.isServerRoute('/fwd/abc123?return=%2Ffoo'), true)
  assert.equal(router.isServerRoute('/fwd/abc123#section'), true)
  assert.equal(router.isServerRoute('/fwd/abc123/extra'), false)
  assert.equal(router.isServerRoute('/fwd/abc123/extra?return=%2Ffoo'), false)
  assert.equal(router.isServerRoute('/fwd/abc123/'), false)
  assert.equal(router.isServerRoute('/fwd/'), false)
  assert.equal(router.isServerRoute('/fwd'), false)
  assert.equal(router.isServerRoute('/hosts'), false)
  assert.equal(router.isServerRoute('/'), false)

  const authSrc = readFileSync(fileURLToPath(new URL('../src/pages/Auth.tsx', import.meta.url)), 'utf8')
  const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
  assert.match(authSrc, /isServerRoute\(dest\)[\s\S]*location\.replace\(dest\)/)
  assert.match(appSrc, /if \(isServerRoute\(to\)\)[\s\S]*location\.replace\(to\)/)
  assert.match(appSrc, /if \(isServerRoute\(path\)\) return <Redirect to=\{path \+ location\.search\} \/>/)
}

// ============================================================================
// A11 & A13: AccountForm username hint, PasswordInput toggle & confirm field
// ============================================================================
{
  const authSrc = readFileSync(fileURLToPath(new URL('../src/pages/Auth.tsx', import.meta.url)), 'utf8')
  assert.match(authSrc, /htmlFor="acct-user"\s+hint=\{t\('setup\.usernameHint'\)\}/)
  assert.match(authSrc, /<PasswordInput id="acct-pass"/)
  assert.match(authSrc, /<PasswordInput id="acct-pass-again"/)
  assert.match(authSrc, /<PasswordInput id="np-cur"/)
  assert.match(authSrc, /<PasswordInput id="np-new"/)
  assert.match(authSrc, /<PasswordInput id="np-again"/)
  assert.equal(/id="acct-pass"[^>]*type="password"/.test(authSrc), false)

  i18n.setLang('zh-CN')
  assert.match(i18n.t('setup.usernameHint'), /显示名称/)
  assert.match(i18n.t('error.bad_setup_token'), /重启/)
  assert.match(i18n.t('login.forgotHint'), /corral reset-password/)
  assert.match(i18n.t('term.wsProxyHint'), /反向代理/)

  i18n.setLang('en')
  assert.match(i18n.t('setup.usernameHint'), /Display name/)
  assert.match(i18n.t('error.bad_setup_token'), /Restarting/i)
  assert.match(i18n.t('login.forgotHint'), /corral reset-password/)
  assert.match(i18n.t('term.wsProxyHint'), /reverse proxy/i)
}

// ============================================================================
// A15: Host check loopback error text in zh and en
// ============================================================================
{
  i18n.setLang('en')
  const enLoop = pageText.checkText({ ok: false, stage: 'address', reason: 'forbidden_loopback', field: 'address' }, 'key')
  assert.match(enLoop, /127\.0\.0\.1/)
  assert.match(enLoop, /Docker/)

  i18n.setLang('zh-CN')
  const zhLoop = pageText.checkText({ ok: false, stage: 'address', reason: 'forbidden_loopback', field: 'address' }, 'key')
  assert.match(zhLoop, /127\.0\.0\.1/)
  assert.match(zhLoop, /Docker/)
}

// ============================================================================
// A23: TermConnection detects repeated initial WebSocket handshake failures
//      when regular HTTP /api/sessions still succeeds
// ============================================================================
{
  const leaveStubUrl = 'data:text/javascript;base64,' + Buffer.from(
    'export const allowLeave = () => {}; export const isActiveTerminalStatus = () => true; export const setLeaveGuardTerminal = () => {};',
  ).toString('base64')
  const storageStubUrl = 'data:text/javascript;base64,' + Buffer.from(
    'export const clearUserStorage = async () => {}; export const setStorageUser = () => {};',
  ).toString('base64')
  const connUrl = loadTs('../src/terminal/connection.ts', {
    '../leaveGuard': leaveStubUrl,
    '../storage': storageStubUrl,
  })
  const { TermConnection, WS_HANDSHAKE_WARN_THRESHOLD } = await import(connUrl)

  const sockets = []
  class MockWebSocket {
    static OPEN = 1
    static CLOSED = 3
    readyState = 0
    binaryType = ''
    constructor(url) {
      this.url = url
      sockets.push(this)
    }
    send() {}
    close() {
      this.readyState = 3
    }
    failHandshake() {
      this.readyState = 3
      this.onclose?.({ code: 1006 })
    }
    acceptHello() {
      this.readyState = 1
      this.onmessage?.({ data: JSON.stringify({ t: 'hello', offset: 0, reset: false }) })
    }
  }
  globalThis.WebSocket = MockWebSocket

  // Override setTimeout to capture scheduled reconnects deterministically.
  const timers = []
  globalThis.window.setTimeout = (fn) => {
    const id = timers.length + 1
    timers.push({ id, fn, cleared: false })
    return id
  }
  globalThis.clearTimeout = (id) => {
    const t = timers.find((x) => x.id === id)
    if (t) t.cleared = true
  }
  const flushNextTimer = () => {
    const next = timers.find((x) => !x.cleared)
    assert.ok(next, 'expected scheduled reconnect timer')
    next.cleared = true
    next.fn()
  }

  // Case 1: HTTP succeeds (session alive) while WebSocket handshakes keep failing.
  let httpOk = true
  globalThis.fetch = async () => {
    if (!httpOk) return { ok: false, status: 502 }
    return { ok: true, status: 200, json: async () => [{ id: 'sess-1' }] }
  }

  const warnings = []
  const conn = new TermConnection('sess-1', {
    onReset: () => true,
    onData: () => true,
    onStatus: () => {},
    onEnd: () => {},
    onLatency: () => {},
    onWsHandshakeFailed: (v) => warnings.push(v),
  })

  // Fail WS_HANDSHAKE_WARN_THRESHOLD handshakes.
  for (let i = 0; i < WS_HANDSHAKE_WARN_THRESHOLD; i++) {
    sockets[sockets.length - 1].failHandshake()
    await new Promise((r) => setImmediate(r))
    if (i < WS_HANDSHAKE_WARN_THRESHOLD - 1) flushNextTimer()
  }
  assert.deepEqual(warnings, [true], 'must warn after repeated handshake failures when HTTP is reachable')

  // retry() clears the warning and opens a new socket immediately.
  const countBeforeRetry = sockets.length
  conn.retry()
  assert.equal(sockets.length, countBeforeRetry + 1)
  assert.deepEqual(warnings, [true, false])

  // If handshakes fail again and then hello succeeds, warning fires then clears.
  for (let i = 0; i < WS_HANDSHAKE_WARN_THRESHOLD; i++) {
    sockets[sockets.length - 1].failHandshake()
    await new Promise((r) => setImmediate(r))
    if (i < WS_HANDSHAKE_WARN_THRESHOLD - 1) flushNextTimer()
  }
  assert.deepEqual(warnings, [true, false, true])
  flushNextTimer()
  sockets[sockets.length - 1].acceptHello()
  assert.deepEqual(warnings, [true, false, true, false])
  conn.dispose()

  // Case 2: HTTP also fails (gateway unreachable / 502) -> do NOT blame WebSocket proxy headers.
  sockets.length = 0
  timers.length = 0
  httpOk = false
  const warnings2 = []
  const conn2 = new TermConnection('sess-1', {
    onReset: () => true,
    onData: () => true,
    onStatus: () => {},
    onEnd: () => {},
    onLatency: () => {},
    onWsHandshakeFailed: (v) => warnings2.push(v),
  })
  for (let i = 0; i < WS_HANDSHAKE_WARN_THRESHOLD + 1; i++) {
    sockets[sockets.length - 1].failHandshake()
    await new Promise((r) => setImmediate(r))
    if (i < WS_HANDSHAKE_WARN_THRESHOLD) flushNextTimer()
  }
  assert.deepEqual(warnings2, [], 'must not warn about WebSocket proxy headers when HTTP itself is failing')
  conn2.dispose()
}

console.log('deploy-onboarding-ux: all tests passed')
