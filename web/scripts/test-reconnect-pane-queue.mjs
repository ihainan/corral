import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}

function loadTs(relPath, replacements = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(`'${from}'`, `'${to}'`).replaceAll(`"${from}"`, `"${to}"`)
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
globalThis.location = { protocol: 'https:', host: 'example.test', pathname: '/sessions/s-pane', search: '' }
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
  const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
    `export const RotateCw = () => null\n`,
  ).toString('base64')}`

  const i18nUrl = loadTs('../src/i18n.ts', { './storage': storageStubUrl })
  const i18n = await import(i18nUrl)
  const connUrl = loadTs('../src/terminal/connection.ts', {
    '../leaveGuard': leaveStubUrl,
    '../storage': storageStubUrl,
  })
  const { TermConnection } = await import(connUrl)
  const bannerLogicUrl = loadTs('../src/terminal/reconnectBanner.ts')
  const bannerUrl = loadTs(
    '../src/terminal/ReconnectBanner.tsx',
    {
      '../i18n': i18nUrl,
      './reconnectBanner': bannerLogicUrl,
      'lucide-react': lucideStubUrl,
      react: `data:text/javascript;base64,${Buffer.from(`export const useEffect = globalThis.__TEST_REACT__.useEffect; export const useState = globalThis.__TEST_REACT__.useState;`).toString('base64')}`,
    },
    true,
  )
  const { InputRejectedNotice } = await import(bannerUrl)

  const rejections = []
  let droppedCount = 0
  const conn = new TermConnection('s-pane', {
    onReset: () => true,
    onData: () => true,
    onStatus: () => {},
    onEnd: () => {},
    onLatency: () => {},
    onDropped: () => {
      droppedCount++
    },
    onInputRejected: (reason, detail) => {
      rejections.push({ reason, detail })
    },
  })

  // 1. Connect on herdr pane w1:p1 at offset=100, conn_gen=1.
  const ws1 = instances.at(-1)
  ws1.onmessage({
    data: JSON.stringify({
      t: 'hello',
      offset: 100,
      reset: false,
      state: 'running',
      conn_gen: 1,
      pane_target: 'herdr:main:w1:p1',
      version: '1',
      instance: 'a',
    }),
  })
  ws1.onmessage({ data: JSON.stringify({ t: 'live', pane_target: 'herdr:main:w1:p1' }) })
  sentFrames.length = 0

  // Browser WS drops while SSH stays online; user queues input aimed at w1:p1.
  ws1.onclose({ code: 1006 })
  assert.equal(conn.send('rm -rf build\r'), 'queued')

  // Reconnect: same offset=100, same conn_gen=1, but foreground pane switched to w1:p2!
  conn.open()
  const ws2 = instances.at(-1)
  ws2.onmessage({
    data: JSON.stringify({
      t: 'hello',
      offset: 100,
      reset: false,
      state: 'running',
      conn_gen: 1,
      pane_target: 'herdr:main:w1:p1',
      version: '1',
      instance: 'a',
    }),
  })
  // Pane switched right before live (meta + live carry w1:p2).
  ws2.onmessage({
    data: JSON.stringify({ t: 'herdr', session: 'main', focused_pane: 'w1:p2', workspaces: [] }),
  })
  ws2.onmessage({ data: JSON.stringify({ t: 'live', pane_target: 'herdr:main:w1:p2' }) })

  // Queued input MUST NOT be sent (neither binary nor queued_input); user notified with pane_changed.
  const sentInputs = sentFrames.filter((f) => typeof f !== 'string' || JSON.parse(f).t === 'queued_input')
  assert.equal(sentInputs.length, 0, `queued input must not flush after pane switch: ${JSON.stringify(sentInputs)}`)
  assert.ok(droppedCount >= 1, 'onDropped must be called')
  assert.equal(rejections.length, 1)
  assert.equal(rejections[0].reason, 'pane_changed')
  assert.equal(rejections[0].detail?.unsent, 'rm -rf build\r')

  // 2. When pane stays the same (tmux %1) and offset/conn_gen match, queued input flushes as bound queued_input.
  sentFrames.length = 0
  ws2.onmessage({
    data: JSON.stringify({
      t: 'tmux',
      session: 'work',
      session_id: '$1',
      server_pid: '555',
      socket_path: '/tmp/tmux/default',
      focused_pane: '%1',
      workspaces: [],
    }),
  })
  ws2.onclose({ code: 1006 })
  assert.equal(conn.send('echo ok\r'), 'queued')
  conn.open()
  const ws3 = instances.at(-1)
  const tmuxTarget = 'tmux:555:/tmp/tmux/default:$1:%1'
  ws3.onmessage({
    data: JSON.stringify({
      t: 'hello',
      offset: 100,
      reset: false,
      state: 'running',
      conn_gen: 1,
      pane_target: tmuxTarget,
      version: '1',
      instance: 'a',
    }),
  })
  ws3.onmessage({ data: JSON.stringify({ t: 'live', pane_target: tmuxTarget }) })
  const queuedMsgs = sentFrames
    .filter((f) => typeof f === 'string')
    .map((f) => JSON.parse(f))
    .filter((m) => m.t === 'queued_input')
  assert.equal(queuedMsgs.length, 1, `expected bound queued_input frame, got ${JSON.stringify(sentFrames)}`)
  assert.equal(queuedMsgs[0].pane_target, tmuxTarget)
  assert.equal(Buffer.from(queuedMsgs[0].data, 'base64').toString('utf8'), 'echo ok\r')

  // 3. When mux meta is lost (pane_target === ''), queued input is refused on reconnect.
  sentFrames.length = 0
  ws3.onclose({ code: 1006 })
  assert.equal(conn.send('echo lost\r'), 'queued')
  conn.open()
  const ws4 = instances.at(-1)
  ws4.onmessage({
    data: JSON.stringify({
      t: 'hello',
      offset: 100,
      reset: false,
      state: 'running',
      conn_gen: 1,
      pane_target: '',
      version: '1',
      instance: 'a',
    }),
  })
  ws4.onmessage({ data: JSON.stringify({ t: 'live', pane_target: '' }) })
  const lostSent = sentFrames.filter((f) => typeof f !== 'string' || JSON.parse(f).t === 'queued_input')
  assert.equal(lostSent.length, 0, 'must not flush when pane target is unknown/lost')
  assert.equal(rejections.at(-1)?.reason, 'pane_changed')

  // 4. Server-side input_rejected with reason='pane_changed' is recognized and renders in zh-CN & en.
  ws4.onmessage({
    data: JSON.stringify({
      t: 'input_rejected',
      reason: 'pane_changed',
      unsent: 'deploy.sh\r',
      unsent_bytes: 10,
    }),
  })
  assert.equal(rejections.at(-1)?.reason, 'pane_changed')

  i18n.setLang('zh-CN')
  const zhHtml = renderToStaticMarkup(
    React.createElement(InputRejectedNotice, {
      reason: 'pane_changed',
      unsent: 'deploy.sh\r',
      unsentBytes: 10,
      onDismiss: () => {},
    }),
  )
  assert.ok(zhHtml.includes('窗格'), `zh pane_changed notice should mention pane: ${zhHtml}`)
  assert.ok(zhHtml.includes('deploy.sh'), `zh pane_changed notice should include preview: ${zhHtml}`)

  i18n.setLang('en')
  const enHtml = renderToStaticMarkup(
    React.createElement(InputRejectedNotice, {
      reason: 'pane_changed',
      unsent: 'deploy.sh\r',
      unsentBytes: 10,
      onDismiss: () => {},
    }),
  )
  assert.ok(/pane/i.test(enHtml), `en pane_changed notice should mention pane: ${enHtml}`)
  assert.ok(enHtml.includes('deploy.sh'), `en pane_changed notice should include preview: ${enHtml}`)

  conn.dispose()
  console.log('test-reconnect-pane-queue: ok')
} finally {
  globalThis.WebSocket = origWS
  globalThis.window = origWin
  globalThis.location = origLoc
  globalThis.document = origDoc
}
