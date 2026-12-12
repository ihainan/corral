import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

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
const { appendUnsent, reconnectBannerModel, reconnectSecondsLeft } = await import(bannerLogicUrl)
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
const { formatUnsentPreview, InputRejectedNotice, ReconnectBanner } = await import(compUrl)
const endPolicyUrl = loadTs('../src/terminal/endSessionPolicy.ts', {
  './sessionName': `data:text/javascript;base64,${Buffer.from('export const sessionWhich = () => ""\n').toString('base64')}`,
})
const { adminEndSessionToastKey } = await import(endPolicyUrl)
const pageTextUrl = loadTs('../src/pages/pageText.ts', {
  '../i18n': i18nUrl,
  '../format': `data:text/javascript;base64,${Buffer.from('export const relTime = () => ""\n').toString('base64')}`,
})
const { adminEndSessionCopy } = await import(pageTextUrl)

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
  assert.ok(htmlZh.includes('断开连接'), `zh disconnect btn: ${htmlZh}`)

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
  assert.ok(!htmlWatch.includes('断开连接'), 'watcher must not see disconnect button')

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
  assert.ok(htmlEn.includes('Disconnect'), `en disconnect btn: ${htmlEn}`)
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
  assert.deepEqual(
    endedBannerModel({ ...base, end: { state: 'lost', code: -1, reason: 'cannot verify remote session identity', reasonCode: 'identity_unbound' } }),
    { textKey: 'term.ended.reconnectIdentityUnbound', actionKey: 'term.reopen' },
  )
  i18n.setLang('zh-CN')
  assert.ok(i18n.t('term.ended.reconnectIdentityUnbound').includes('无法确认远端会话身份'))
  i18n.setLang('en')
  assert.ok(i18n.t('term.ended.reconnectIdentityUnbound').includes('identity'))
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

// 6. Round-3 #1 & #5: offline queue cleared with notice on reconnecting, never
//    replayed when browser misses the entire reconnecting state (conn_gen changed
//    with unchanged offset), gen ack sent on running, and late input_rejected
//    after running renders standalone InputRejectedNotice in zh-CN & en.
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
  globalThis.location = { protocol: 'https:', host: 'example.test', pathname: '/sessions/s2', search: '' }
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

    const rejections = []
    let droppedCount = 0
    let hostState = null
    const conn = new TermConnection('s2', {
      onReset: () => true,
      onData: () => true,
      onStatus: () => {},
      onEnd: () => {},
      onLatency: () => {},
      onHostReconnect: (s) => {
        hostState = s
      },
      onDropped: () => {
        droppedCount++
      },
      onInputRejected: (reason, detail) => {
        rejections.push({ reason, detail })
      },
    })

    // 6a. Initial connect on conn_gen=1 at offset=10.
    const ws1 = instances.at(-1)
    ws1.onmessage({ data: JSON.stringify({ t: 'hello', offset: 10, reset: false, state: 'running', conn_gen: 1, version: '1', instance: 'a' }) })
    ws1.onmessage({ data: JSON.stringify({ t: 'live' }) })
    sentFrames.length = 0

    // Browser WS drops while user types offline input; host reconnects from gen 1 -> gen 2
    // BEFORE browser reconnects (browser misses the entire 'reconnecting' state, offset stays 10!).
    ws1.onclose({ code: 1006 })
    assert.equal(conn.send('rm -rf /tmp/offline-miss\r'), 'queued')
    assert.equal(sentFrames.length, 0)

    // Reconnect WS: hello reports state='running', SAME offset=10, but NEW conn_gen=2!
    conn.open()
    const ws2 = instances.at(-1)
    ws2.onmessage({ data: JSON.stringify({ t: 'hello', offset: 10, reset: false, state: 'running', conn_gen: 2, version: '1', instance: 'a' }) })
    ws2.onmessage({ data: JSON.stringify({ t: 'live' }) })

    // Offline queued input MUST NOT be replayed onto gen 2, and user must be notified what was not sent.
    const binarySent = sentFrames.filter((f) => typeof f !== 'string')
    assert.equal(binarySent.length, 0, 'offline queue must not replay after missed host reconnect')
    assert.ok(droppedCount >= 1, 'onDropped must be called')
    assert.equal(rejections.length, 1)
    assert.equal(rejections[0].reason, 'stale_generation')
    assert.equal(rejections[0].detail?.unsent, 'rm -rf /tmp/offline-miss\r')

    // 6b. Local offline queue cleared & reported when 'reconnecting' arrives.
    ws2.onclose({ code: 1006 })
    assert.equal(conn.send('echo pending-before-reconn\r'), 'queued')
    conn.open()
    const ws3 = instances.at(-1)
    ws3.onmessage({ data: JSON.stringify({ t: 'hello', offset: 10, reset: false, state: 'reconnecting', conn_gen: 2, attempt: 1, next_retry_at: Date.now() + 5000, version: '1', instance: 'a' }) })
    assert.equal(rejections.length, 2)
    assert.equal(rejections[1].reason, 'reconnecting')
    assert.equal(rejections[1].detail?.unsent, 'echo pending-before-reconn\r')

    // 6c. When state='running' with conn_gen=3 arrives, browser sends {"t":"gen","gen":3},
    //     unmounts ReconnectBanner (hostState === null), and a LATE input_rejected arriving
    //     AFTER running still triggers onInputRejected and renders standalone InputRejectedNotice!
    sentFrames.length = 0
    ws3.onmessage({ data: JSON.stringify({ t: 'state', state: 'running', conn_gen: 3 }) })
    assert.equal(hostState, null, 'ReconnectBanner unmounted when running arrives')
    assert.ok(
      sentFrames.some((f) => typeof f === 'string' && JSON.parse(f).t === 'gen' && JSON.parse(f).gen === 3),
      `expected {"t":"gen","gen":3} frame, got: ${JSON.stringify(sentFrames)}`,
    )

    // Late input_rejected arrives AFTER state='running' (banner already gone).
    ws3.onmessage({ data: JSON.stringify({ t: 'input_rejected', reason: 'stale_generation', unsent: 'late-unsent-cmd\r', unsent_bytes: 16 }) })
    assert.equal(rejections.length, 3)
    assert.equal(rejections[2].reason, 'stale_generation')
    assert.equal(rejections[2].detail?.unsent, 'late-unsent-cmd\r')

    // Standalone InputRejectedNotice renders in zh-CN & en independently of ReconnectBanner.
    i18n.setLang('zh-CN')
    const noticeZh = renderToStaticMarkup(
      React.createElement(InputRejectedNotice, {
        unsent: rejections[2].detail.unsent,
        unsentBytes: rejections[2].detail.unsentBytes,
        onDismiss: () => {},
      }),
    )
    assert.ok(noticeZh.includes('late-unsent-cmd'), `zh notice preview: ${noticeZh}`)
    assert.ok(noticeZh.includes('未能发送'), `zh notice text: ${noticeZh}`)
    assert.ok(noticeZh.includes('关闭'), `zh notice close btn: ${noticeZh}`)

    i18n.setLang('en')
    const noticeEn = renderToStaticMarkup(
      React.createElement(InputRejectedNotice, {
        unsent: rejections[2].detail.unsent,
        unsentBytes: rejections[2].detail.unsentBytes,
        onDismiss: () => {},
      }),
    )
    assert.ok(noticeEn.includes('late-unsent-cmd'), `en notice preview: ${noticeEn}`)
    assert.ok(noticeEn.includes('not sent'), `en notice text: ${noticeEn}`)
    assert.ok(noticeEn.includes('Close'), `en notice close btn: ${noticeEn}`)

    conn.dispose()
  } finally {
    globalThis.WebSocket = origWS
    globalThis.window = origWin
    globalThis.location = origLoc
    globalThis.document = origDoc
  }
}

// 7. Round-3 #7: Admin end-session copy and toast for reconnecting tmux/herdr
//    truthfully state only the Corral session is closed and remote keeps running.
{
  i18n.setLang('zh-CN')
  const tmuxCopyZh = adminEndSessionCopy({
    username: 'carol',
    host_name: 'prod-1',
    persistence: 'tmux',
    mux_session: 'work',
    state: 'reconnecting',
  })
  assert.ok(tmuxCopyZh.body.includes('只关闭 Corral 会话') && tmuxCopyZh.body.includes('仍在运行'), `zh tmux copy: ${tmuxCopyZh.body}`)
  assert.equal(adminEndSessionToastKey('local_closed', 'tmux'), 'admin.sessions.endLocalClosedTmux')
  assert.equal(i18n.t(adminEndSessionToastKey('local_closed', 'tmux')), '已关闭 Corral 会话，远端 tmux 会话仍在运行')

  const herdrCopyZh = adminEndSessionCopy({
    username: 'carol',
    host_name: 'prod-1',
    persistence: 'herdr',
    mux_session: 'dev',
    state: 'reconnecting',
  })
  assert.ok(herdrCopyZh.body.includes('只关闭 Corral 会话') && herdrCopyZh.body.includes('仍在运行'), `zh herdr copy: ${herdrCopyZh.body}`)
  assert.equal(adminEndSessionToastKey('local_closed', 'herdr'), 'admin.sessions.endLocalClosedHerdr')
  assert.equal(i18n.t(adminEndSessionToastKey('local_closed', 'herdr')), '已关闭 Corral 会话，远端 herdr 会话仍在运行')

  i18n.setLang('en')
  const tmuxCopyEn = adminEndSessionCopy({
    username: 'carol',
    host_name: 'prod-1',
    persistence: 'tmux',
    mux_session: 'work',
    state: 'reconnecting',
  })
  assert.ok(tmuxCopyEn.body.includes('only closes the Corral session') && tmuxCopyEn.body.includes('keep running'), `en tmux copy: ${tmuxCopyEn.body}`)
  assert.ok(i18n.t(adminEndSessionToastKey('local_closed', 'tmux')).includes('remote tmux session is still running'))
  assert.ok(i18n.t(adminEndSessionToastKey('local_closed', 'herdr')).includes('remote herdr session is still running'))
}

// 8. Unsent-input accumulation concatenates per-keystroke pieces without inserting spaces,
//    preserves typed spaces and multi-byte CJK text, and caps to the last 512 characters.
{
  const pieces = [...'echo during-x', '\r']
  const acc = pieces.reduce((prev, piece) => appendUnsent(prev, piece), '')
  assert.equal(acc, 'echo during-x\r')
  assert.equal(formatUnsentPreview(acc), 'echo during-x')

  i18n.setLang('zh-CN')
  const renderedNotice = renderToStaticMarkup(
    React.createElement(InputRejectedNotice, { unsent: acc, unsentBytes: acc.length, onDismiss: () => {} }),
  )
  assert.ok(renderedNotice.includes('「echo during-x」'), `expected intact preview in notice: ${renderedNotice}`)

  // Multi-byte CJK piece stays intact (including alongside ASCII and spaces).
  const cjkAcc = ['echo ', '你好世界', '\r'].reduce((prev, piece) => appendUnsent(prev, piece), '')
  assert.equal(cjkAcc, 'echo 你好世界\r')
  assert.equal(formatUnsentPreview(cjkAcc), 'echo 你好世界')

  // Empty piece leaves previous unsent text untouched.
  assert.equal(appendUnsent('abc', ''), 'abc')

  // Keeps the last 512 characters without splitting surrogate pairs.
  const longAcc = appendUnsent('a'.repeat(500), 'b'.repeat(20))
  assert.equal(longAcc.length, 512)
  assert.equal(longAcc, 'a'.repeat(492) + 'b'.repeat(20))

  const emojiLead = appendUnsent('🚀' + 'x'.repeat(511), 'y')
  assert.equal(Array.from(emojiLead).length, 512)
  assert.equal(emojiLead, 'x'.repeat(511) + 'y')
}

// 9. Reconnect & input-rejected ghost buttons use terminal palette tokens with >= 4.5:1 contrast.
{
  const schemesUrl = loadTs('../src/terminal/schemes.ts')
  const themesUrl = loadTs('../src/terminal/themes.ts', { './schemes': schemesUrl })
  const { allSchemes, chromeVars, contrast } = await import(themesUrl)

  const css = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')
  assert.ok(css.includes('.term-root .host-reconnect-banner .host-reconnect-btn.btn-ghost'), 'reconnect banner ghost button styled')
  assert.ok(css.includes('.term-root .host-input-rejected-banner .host-reconnect-btn.btn-ghost'), 'input-rejected close button styled')
  assert.ok(css.includes('.host-reconnect-btn.btn-ghost:hover:not(:disabled)'), 'banner ghost button hover styled')
  assert.ok(css.includes('.host-reconnect-btn:focus-visible'), 'banner button focus-visible styled')

  // Verify dark & light terminal.css tokens meet >= 4.5:1 on both rest (--term-key) and hover (--term-key-active).
  const tokenBlock = (sel) => {
    const start = css.indexOf(sel)
    assert.ok(start >= 0, `missing selector ${sel}`)
    const end = css.indexOf('}', start)
    const block = css.slice(start, end)
    const get = (name) => {
      const m = new RegExp(`${name}:\\s*(#[0-9a-fA-F]{6})`).exec(block)
      assert.ok(m, `missing ${name} in ${sel}`)
      return m[1]
    }
    return { fg: get('--term-fg'), key: get('--term-key'), keyActive: get('--term-key-active'), chrome: get('--term-chrome') }
  }
  for (const sel of ['.term-root.dark, .term-vars.dark', '.term-root.light, .term-vars.light']) {
    const tok = tokenBlock(sel)
    assert.ok(contrast(tok.fg, tok.key) >= 4.5, `${sel} rest contrast ${contrast(tok.fg, tok.key)}`)
    assert.ok(contrast(tok.fg, tok.keyActive) >= 4.5, `${sel} hover contrast ${contrast(tok.fg, tok.keyActive)}`)
    assert.ok(contrast(tok.fg, tok.chrome) >= 4.5, `${sel} chrome contrast ${contrast(tok.fg, tok.chrome)}`)
  }
  for (const s of allSchemes) {
    const vars = chromeVars(s)
    if (!vars['--term-fg']) continue
    assert.ok(contrast(vars['--term-fg'], vars['--term-key']) >= 4.5, `${s.id} rest contrast`)
    assert.ok(contrast(vars['--term-fg'], vars['--term-key-active']) >= 4.5, `${s.id} hover contrast`)
  }
}

// 10. F6: Terminal WebSocket ignores non-JSON, unknown types, and unknown `state` values
//     without throwing or ending the session; unknown `input_rejected` reasons display
//     generic copy without claiming disconnect/switch and keep the session alive.
{
  const origWS = globalThis.WebSocket
  const origWin = globalThis.window
  const origLoc = globalThis.location
  const origDoc = globalThis.document

  const instances = []
  let closedCount = 0
  class FakeWS {
    static OPEN = 1
    static CLOSED = 3
    constructor(url) {
      this.url = url
      this.readyState = 1
      this.binaryType = ''
      instances.push(this)
    }
    send() {}
    close() {
      this.readyState = 3
      closedCount++
    }
  }

  globalThis.WebSocket = FakeWS
  globalThis.window = {
    addEventListener() {},
    removeEventListener() {},
    setTimeout: () => 0,
    setInterval: () => 0,
  }
  globalThis.location = { protocol: 'http:', host: 'localhost:8080' }
  globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} }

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

    const endedCalls = []
    const statuses = []
    const rejections = []
    const conn = new TermConnection('s-f6', {
      onReset: () => true,
      onData: () => true,
      onStatus: (s) => statuses.push(s),
      onEnd: (info) => endedCalls.push(info),
      onLatency: () => {},
      onInputRejected: (reason, detail) => rejections.push({ reason, detail }),
    })

    const ws = instances.at(-1)
    ws.onmessage({ data: JSON.stringify({ t: 'hello', offset: 0, reset: false, state: 'running', version: '1', instance: 'a' }) })
    ws.onmessage({ data: JSON.stringify({ t: 'live' }) })
    assert.equal(conn.status, 'open')

    // Non-JSON text, non-object JSON, missing type, and unknown message type must not throw or end session.
    for (const bad of ['not valid json {', 'null', '42', '[1,2]', '{}', JSON.stringify({ t: 'future_event', x: 1 })]) {
      assert.doesNotThrow(() => ws.onmessage({ data: bad }), `must ignore malformed ws payload: ${bad}`)
    }
    assert.equal(endedCalls.length, 0)
    assert.equal(closedCount, 0)
    assert.equal(conn.status, 'open')

    // Unknown `state` values must be ignored and must NOT close the socket or call onEnd.
    for (const badState of [
      { t: 'state', state: 'paused' },
      { t: 'state', state: 'unknown_future_state' },
      { t: 'state', state: 123 },
      { t: 'state' },
    ]) {
      ws.onmessage({ data: JSON.stringify(badState) })
    }
    assert.equal(endedCalls.length, 0, 'unknown state must not end session')
    assert.equal(closedCount, 0, 'unknown state must not close WebSocket')
    assert.equal(conn.status, 'open')

    // Unknown `input_rejected` reason must report reason='unknown' (NOT 'reconnecting') and keep session alive.
    ws.onmessage({
      data: JSON.stringify({ t: 'input_rejected', reason: 'policy_hold', unsent: 'echo hi', unsent_bytes: 7 }),
    })
    assert.equal(endedCalls.length, 0, 'unknown input_rejected must not end session')
    assert.equal(closedCount, 0, 'unknown input_rejected must not close WebSocket')
    assert.equal(conn.status, 'open')
    assert.equal(rejections.length, 1)
    assert.equal(rejections[0].reason, 'unknown')
    assert.equal(rejections[0].detail?.reason, 'unknown')
    assert.equal(rejections[0].detail?.unsent, 'echo hi')

    // InputRejectedNotice with reason='unknown' displays generic copy without specific disconnect reason.
    i18n.setLang('zh-CN')
    const genericZh = renderToStaticMarkup(
      React.createElement(InputRejectedNotice, {
        reason: 'unknown',
        unsent: 'echo hi',
        unsentBytes: 7,
        onDismiss: () => {},
      }),
    )
    assert.ok(genericZh.includes('未能发送'), `generic zh notice: ${genericZh}`)
    assert.ok(!genericZh.includes('主机断线'), `generic zh notice must not claim disconnect: ${genericZh}`)

    const genericZhNoPreview = renderToStaticMarkup(
      React.createElement(InputRejectedNotice, { reason: 'unknown', onDismiss: () => {} }),
    )
    assert.ok(genericZhNoPreview.includes('刚才有输入未能发送'), `generic zh no-preview: ${genericZhNoPreview}`)
    assert.ok(!genericZhNoPreview.includes('主机断线'))

    i18n.setLang('en')
    const genericEn = renderToStaticMarkup(
      React.createElement(InputRejectedNotice, {
        reason: 'unknown',
        unsent: 'echo hi',
        unsentBytes: 7,
        onDismiss: () => {},
      }),
    )
    assert.ok(genericEn.includes('not sent'), `generic en notice: ${genericEn}`)
    assert.ok(!genericEn.includes('dropped or switched'), `generic en notice must not claim disconnect: ${genericEn}`)

    // Valid ended state ('exited') still ends the session cleanly.
    ws.onmessage({ data: JSON.stringify({ t: 'state', state: 'exited', code: 0, reason: 'done' }) })
    assert.equal(endedCalls.length, 1)
    assert.equal(endedCalls[0].state, 'exited')
    assert.equal(conn.status, 'ended')

    conn.dispose()
  } finally {
    globalThis.WebSocket = origWS
    globalThis.window = origWin
    globalThis.location = origLoc
    globalThis.document = origDoc
  }
}

console.log('reconnectBanner: all tests passed')
