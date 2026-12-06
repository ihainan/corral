import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)
const bannerLogicUrl = loadTs('../src/terminal/reconnectBanner.ts')
const { reconnectBannerModel, reconnectSecondsLeft } = await import(bannerLogicUrl)
const endedBannerUrl = loadTs('../src/terminal/endedBanner.ts')
const { endedBannerModel } = await import(endedBannerUrl)
const pushLogicUrl = loadTs('../src/terminal/pushEventsLogic.ts')
const { parsePushMessage } = await import(pushLogicUrl)
const agentOrderUrl = loadTs('../src/terminal/agentOrder.ts')
const { buildAgentGroups, isLiveBlocked } = await import(agentOrderUrl)

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export function RotateCw(props) { return React.createElement('svg', { className: props.className }) }
`,
).toString('base64')}`

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const useEffect = React.useEffect
export const useState = React.useState
export default React
`,
).toString('base64')}`

const compUrl = loadTs(
  '../src/terminal/ReconnectBanner.tsx',
  {
    react: reactStubUrl,
    'lucide-react': lucideStubUrl,
    '../i18n': i18nUrl,
    './reconnectBanner': bannerLogicUrl,
  },
  true,
)
const { ReconnectBanner } = await import(compUrl)

// 1. Pure countdown and banner model formatting.
{
  const now = 1_700_000_000_000
  assert.equal(reconnectSecondsLeft(now + 9_100, now), 10)
  assert.equal(reconnectSecondsLeft(now - 500, now), 0)
  assert.equal(reconnectSecondsLeft(0, now), 0)

  const m1 = reconnectBannerModel({ attempt: 3, nextRetryAt: now + 9_500, nowMs: now })
  assert.equal(m1.textKey, 'term.hostReconnecting')
  assert.deepEqual(m1.textParams, { n: 3, m: 10 })

  const m2 = reconnectBannerModel({ attempt: 2, nextRetryAt: 0, nowMs: now })
  assert.equal(m2.textKey, 'term.hostReconnectingNow')
  assert.deepEqual(m2.textParams, { n: 2 })
}

// 2. Rendered ReconnectBanner in zh-CN & en with buttons, attempting state, and watcher mode.
{
  const now = 1_700_000_000_000
  i18n.setLang('zh-CN')
  const htmlZh = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 3,
      nextRetryAt: now + 10_000,
      nowMs: now,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlZh.includes('与主机的连接已断开，正在重连（第 3 次，10 秒后重试）'), `zh text: ${htmlZh}`)
  assert.ok(htmlZh.includes('立即重试'), `zh retry btn: ${htmlZh}`)
  assert.ok(htmlZh.includes('结束会话'), `zh end btn: ${htmlZh}`)

  const htmlZhNow = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 4,
      nextRetryAt: 0,
      nowMs: now,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlZhNow.includes('与主机的连接已断开，正在重连（第 4 次，正在尝试…）'), `zh attempting text: ${htmlZhNow}`)

  // Watchers see the status message without Retry / End buttons.
  const htmlWatch = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 2,
      nextRetryAt: now + 5_000,
      nowMs: now,
      watch: true,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlWatch.includes('与主机的连接已断开，正在重连（第 2 次，5 秒后重试）'))
  assert.ok(!htmlWatch.includes('立即重试'), 'watcher must not see retry button')
  assert.ok(!htmlWatch.includes('结束会话'), 'watcher must not see end button')

  i18n.setLang('en')
  const htmlEn = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 3,
      nextRetryAt: now + 10_000,
      nowMs: now,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlEn.includes('Connection to the host was lost. Reconnecting (attempt 3, retrying in 10 s)'), `en text: ${htmlEn}`)
  assert.ok(htmlEn.includes('Retry now'), `en retry btn: ${htmlEn}`)
  assert.ok(htmlEn.includes('End session'), `en end btn: ${htmlEn}`)
}

// 3. endedBannerModel maps reconnect failure reason codes to clear stop reasons.
{
  const base = {
    status: 'ended',
    watch: false,
    gatewayStopped: false,
    adminEnded: false,
    goneByRestart: false,
    persistence: 'tmux',
    muxName: 'work',
  }
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'authentication failed', reasonCode: 'auth_failed' } }),
    { textKey: 'term.ended.reconnectAuthFailed', actionKey: 'term.reopen' },
  )
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'host key mismatch', reasonCode: 'host_key_mismatch' } }),
    { textKey: 'term.ended.reconnectHostKey', actionKey: 'term.reopen' },
  )
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'session gone', reasonCode: 'session_not_found' } }),
    { textKey: 'term.ended.reconnectSessionGone', actionKey: 'term.newSameName' },
  )
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'window exceeded', reasonCode: 'window_exceeded' } }),
    { textKey: 'term.ended.reconnectWindowExceeded', actionKey: 'term.reopen' },
  )
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'host configuration changed', reasonCode: 'host_changed' } }),
    { textKey: 'term.ended.reconnectHostChanged', actionKey: 'term.reopen' },
  )
}

// 3b. ReconnectBanner shows the input-not-sent hint beneath the banner in zh-CN & en.
{
  const now = 1_700_000_000_000
  i18n.setLang('zh-CN')
  const htmlZhWarn = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 1,
      nextRetryAt: now + 5_000,
      nowMs: now,
      inputNotSent: true,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlZhWarn.includes('主机正在重连，刚才的输入未发送，也不会自动补发。'), `zh input warn: ${htmlZhWarn}`)

  i18n.setLang('en')
  const htmlEnWarn = renderToStaticMarkup(
    React.createElement(ReconnectBanner, {
      attempt: 1,
      nextRetryAt: now + 5_000,
      nowMs: now,
      inputNotSent: true,
      onRetryNow: () => {},
      onEndSession: () => {},
    }),
  )
  assert.ok(htmlEnWarn.includes('Host is reconnecting — your input was not sent and will not be replayed.'), `en input warn: ${htmlEnWarn}`)
}

// 3c. TermConnection rejects input during host reconnection without queuing or replaying.
{
  const sentFrames = []
  const instances = []
  class FakeWebSocket {
    static OPEN = 1
    static CONNECTING = 0
    static CLOSED = 3
    readyState = FakeWebSocket.OPEN
    binaryType = 'arraybuffer'
    onmessage = null
    onclose = null
    onerror = null
    constructor(url) {
      this.url = url
      instances.push(this)
    }
    send(d) {
      sentFrames.push(d)
    }
    close() {
      this.readyState = FakeWebSocket.CLOSED
    }
  }
  const origWS = globalThis.WebSocket
  const origWin = globalThis.window
  const origLoc = globalThis.location
  const origDoc = globalThis.document
  globalThis.WebSocket = FakeWebSocket
  globalThis.location = { protocol: 'https:', host: 'example.test', pathname: '/sessions/s1', search: '' }
  globalThis.window = {
    addEventListener: () => {},
    removeEventListener: () => {},
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
  }
  globalThis.document = {
    documentElement: { lang: 'en' },
    visibilityState: 'visible',
    addEventListener: () => {},
    removeEventListener: () => {},
  }
  try {
    const leaveStubUrl = `data:text/javascript;base64,${Buffer.from(
      `export const allowLeave = () => {}\nexport const isActiveTerminalStatus = () => false\nexport const setLeaveGuardTerminal = () => {}\n`,
    ).toString('base64')}`
    const storageStubUrl = `data:text/javascript;base64,${Buffer.from(
      `export const clearUserStorage = async () => {}\nexport const setStorageUser = () => {}\n`,
    ).toString('base64')}`
    const connUrl = loadTs('../src/terminal/connection.ts', {
      '../leaveGuard': leaveStubUrl,
      '../storage': storageStubUrl,
    })
    const { TermConnection } = await import(connUrl)

    let rejected = 0
    let hostState = null
    const conn = new TermConnection('s1', {
      onReset: () => true,
      onData: () => true,
      onStatus: () => {},
      onEnd: () => {},
      onLatency: () => {},
      onHostReconnect: (s) => {
        hostState = s
      },
      onInputRejected: (reason) => {
        assert.equal(reason, 'reconnecting')
        rejected++
      },
    })
    const ws = instances.at(-1)
    ws.onmessage({ data: JSON.stringify({ t: 'hello', offset: 0, reset: false, state: 'running', version: '1', instance: 'a' }) })
    ws.onmessage({ data: JSON.stringify({ t: 'live' }) })
    sentFrames.length = 0

    // Enter host reconnecting state.
    ws.onmessage({ data: JSON.stringify({ t: 'state', state: 'reconnecting', attempt: 1, next_retry_at: Date.now() + 5000 }) })
    assert.ok(hostState !== null)
    assert.equal(conn.isHostReconnecting(), true)
    assert.equal(conn.goesAtOnce(), false)

    // Input during host reconnecting must return 'reconnecting' (not 'sent'/'queued'),
    // trigger onInputRejected, and never transmit or buffer.
    assert.equal(conn.send('rm -rf /tmp/test\r'), 'reconnecting')
    assert.equal(conn.sendNow('ls\r'), false)
    assert.equal(rejected, 2)
    assert.equal(sentFrames.length, 0)

    // Server-side input_rejected message also invokes onInputRejected.
    ws.onmessage({ data: JSON.stringify({ t: 'input_rejected', reason: 'reconnecting' }) })
    assert.equal(rejected, 3)

    // When host returns to running, nothing from the reconnecting period is replayed.
    ws.onmessage({ data: JSON.stringify({ t: 'state', state: 'running' }) })
    assert.equal(hostState, null)
    assert.equal(conn.isHostReconnecting(), false)
    assert.equal(sentFrames.length, 0)

    // Fresh input after recovery sends normally.
    assert.equal(conn.send('echo ok\r'), 'sent')
    assert.equal(sentFrames.length, 1)

    conn.dispose()
  } finally {
    globalThis.WebSocket = origWS
    globalThis.window = origWin
    globalThis.location = origLoc
    globalThis.document = origDoc
  }
}

// 4. Push event parser handles session_state messages.
{
  const m = parsePushMessage(
    JSON.stringify({
      t: 'session_state',
      session: 's1',
      host: 42,
      state: 'reconnecting',
      attempt: 2,
      next_retry_at: 1700000005000,
      reason: 'connection lost',
    }),
  )
  assert.deepEqual(m, {
    t: 'session_state',
    session: 's1',
    host: 42,
    state: 'reconnecting',
    attempt: 2,
    next_retry_at: 1700000005000,
    reason: 'connection lost',
  })

  const r = parsePushMessage(JSON.stringify({ t: 'session_state', session: 's1', host: 42, state: 'running' }))
  assert.deepEqual(r, { t: 'session_state', session: 's1', host: 42, state: 'running' })

  assert.equal(parsePushMessage(JSON.stringify({ t: 'session_state', session: 's1', host: 42, state: 'bogus' })), null)
}

// 5. Reconnecting agents stay visible in agentOrder groups without inflating live counts.
{
  const row = (p) => ({ where: '', status: 'idle', current: false, onPick: () => {}, ...p })
  const rows = [
    row({ key: 'liveWork', title: 'Live Work', status: 'working', since: 500 }),
    row({ key: 'reconnWork', title: 'Reconnecting Work', status: 'unknown', reconnecting: true, lastStatus: 'working', since: 450 }),
    row({ key: 'reconnBlocked', title: 'Reconnecting Blocked', status: 'unknown', reconnecting: true, lastStatus: 'blocked', since: 400 }),
  ]
  assert.equal(isLiveBlocked(rows[2]), false)
  const groups = buildAgentGroups(rows, { group: 'status', sort: 'recent', nestChildren: true })
  const byKind = new Map(groups.map((g) => [g.kind, g]))
  assert.deepEqual(byKind.get('working').rows.map((r) => r.key), ['liveWork', 'reconnWork'])
  assert.equal(byKind.get('working').workingCount, 1)
  assert.deepEqual(byKind.get('todo').rows.map((r) => r.key), ['reconnBlocked'])
  assert.equal(byKind.get('todo').blockedCount, 0)
}

console.log('reconnectBanner: all tests passed')
