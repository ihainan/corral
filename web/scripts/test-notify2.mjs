import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'

const swSource = readFileSync(fileURLToPath(new URL('../public/sw.js', import.meta.url)), 'utf8')
const settingsSource = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const appCssSource = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
const inPageSource = readFileSync(fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)), 'utf8')

// Lightweight MessageChannel polyfill for VM sandbox tests.
class MockMessageChannel {
  constructor() {
    this.port1 = {
      onmessage: null,
      postMessage: (data) => {
        if (this.port2.onmessage) this.port2.onmessage({ data })
      },
    }
    this.port2 = {
      onmessage: null,
      postMessage: (data) => {
        if (this.port1.onmessage) this.port1.onmessage({ data })
      },
    }
  }
}

function loadSw({
  userAgent = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36',
  userAgentData,
  language = 'zh-CN',
  clients = [],
  existingNotifications = [],
  sharedCaches = null,
} = {}) {
  const listeners = new Map()
  const shown = []
  const openedWindows = []
  const cacheStore = sharedCaches ?? new Map()

  const makeCache = (name) => {
    if (!cacheStore.has(name)) cacheStore.set(name, new Map())
    const m = cacheStore.get(name)
    return {
      async match(key) {
        const k = typeof key === 'string' ? key : key.url
        return m.get(k) ?? undefined
      },
      async put(key, resp) {
        const k = typeof key === 'string' ? key : key.url
        m.set(k, resp)
      },
      async keys() {
        return [...m.keys()].map((url) => ({ url }))
      },
      async delete(key) {
        const k = typeof key === 'string' ? key : key.url
        return m.delete(k)
      },
    }
  }

  const selfObj = {
    location: { origin: 'https://corral.test' },
    navigator: { language, userAgent, ...(userAgentData ? { userAgentData } : {}) },
    skipWaiting: () => Promise.resolve(),
    addEventListener(type, fn) {
      listeners.set(type, fn)
    },
    clients: {
      claim: () => Promise.resolve(),
      matchAll: async () => clients,
      openWindow: async (url) => {
        openedWindows.push(url)
        return { url }
      },
    },
    registration: {
      showNotification: async (title, options) => {
        shown.push({ title, options })
      },
      getNotifications: async ({ tag } = {}) => {
        if (!tag) return existingNotifications
        return existingNotifications.filter((n) => n.tag === tag)
      },
    },
  }

  const sandbox = {
    self: selfObj,
    location: selfObj.location,
    URL,
    Promise,
    Map,
    Set,
    Date,
    Math,
    Array,
    Object,
    String,
    Number,
    MessageChannel: MockMessageChannel,
    encodeURIComponent,
    setTimeout,
    clearTimeout,
    Response: class {
      constructor(body) {
        this._body = String(body)
      }
      async text() {
        return this._body
      }
      async json() {
        return JSON.parse(this._body)
      }
    },
    caches: {
      open: async (name) => makeCache(name),
      keys: async () => [...cacheStore.keys()],
      delete: async (name) => cacheStore.delete(name),
    },
    fetch: async () => ({ ok: true }),
  }

  vm.runInNewContext(swSource, sandbox, { filename: 'sw.js' })

  async function emitPush(payload) {
    let waited = Promise.resolve()
    const fn = listeners.get('push')
    assert.ok(fn, 'push listener registered')
    fn({
      data: {
        json: () => payload,
        text: () => JSON.stringify(payload),
      },
      waitUntil: (p) => {
        waited = p
      },
    })
    await waited
  }

  async function emitClick(notification, action = '') {
    let waited = Promise.resolve()
    const fn = listeners.get('notificationclick')
    assert.ok(fn, 'notificationclick listener registered')
    fn({
      action,
      notification: { ...notification, close() {} },
      waitUntil: (p) => {
        waited = p
      },
    })
    await waited
  }

  return { emitPush, emitClick, shown, openedWindows, cacheStore }
}

function makeAckingClient(url, posted, { focused = true, visibilityState = 'visible', ack = true } = {}) {
  const c = {
    url,
    focused,
    visibilityState,
    postMessage(msg, transfer = []) {
      posted.push(msg)
      if (msg && msg.t === 'inpage-alert' && ack !== null && transfer[0]) {
        transfer[0].postMessage(ack)
      }
    },
    focus: async () => c,
  }
  return c
}

// 1a. Focused desktop Chromium window that ACKs via MessageChannel: skips OS notification.
{
  const posted = []
  const focusedClient = makeAckingClient('https://corral.test/agents?s=sess1&pane=w1:p1', posted, { ack: true })
  const sw = loadSw({ clients: [focusedClient] })
  await sw.emitPush({
    title: 'Approval needed: Fix bug',
    title_zh: '需要批准：修复问题',
    body: 'Claude Code wants to run: npm test\nClaude Code · 101',
    body_zh: 'Claude Code 要运行命令：npm test\nClaude Code · 101',
    url: '/agents?s=sess1&pane=w1:p2',
    tag: 'herdr-sess1-w1-p2',
    seq: 100,
  })
  assert.equal(posted.length, 1, 'focused desktop page receives in-page alert')
  assert.equal(posted[0].t, 'inpage-alert')
  assert.equal(posted[0].alert.title, '需要批准：修复问题')
  assert.equal(posted[0].alert.url, '/agents?s=sess1&pane=w1:p2')
  assert.equal(sw.shown.length, 0, 'acked desktop Chromium handoff skips OS notification')
}

// 1b. Focused desktop window that DOES NOT ACK (old frontend / loading): falls back to OS notification after ~1s with original sound settings.
{
  const posted = []
  const silentOldClient = makeAckingClient('https://corral.test/agents', posted, { ack: null })
  const sw = loadSw({ clients: [silentOldClient] })
  const started = Date.now()
  await sw.emitPush({
    title: 'Approval needed: Fix bug',
    title_zh: '需要批准：未确认回退',
    body: 'Run npm test',
    body_zh: '运行 npm test',
    url: '/agents?s=sess1&pane=w1:p2',
    tag: 'herdr-sess1-noack',
    quiet: false,
    actions: [{ action: '1', title: 'Yes', title_zh: '允许' }],
    answer: 'tok123',
    seq: 105,
  })
  const elapsed = Date.now() - started
  assert.ok(elapsed >= 900, `unacked handoff waited ~1s (elapsed=${elapsed}ms)`)
  assert.equal(posted.length, 1, 'attempted handoff to focused client')
  assert.equal(sw.shown.length, 1, 'unacked handoff fell back to OS notification')
  assert.equal(sw.shown[0].title, '需要批准：未确认回退')
  assert.equal(sw.shown[0].options.silent, false, 'preserves original non-silent sound setting')
  assert.equal(sw.shown[0].options.renotify, true, 'preserves original renotify setting')
  assert.equal(sw.shown[0].options.actions.length, 1, 'preserves original action buttons')
}

// 2. Unfocused window (or no windows): shows OS notification normally without waiting.
{
  const posted = []
  const unfocusedClient = makeAckingClient('https://corral.test/agents', posted, { focused: false, visibilityState: 'hidden', ack: true })
  const sw = loadSw({ clients: [unfocusedClient] })
  await sw.emitPush({
    title: 'Approval needed: Fix bug',
    title_zh: '需要批准：修复问题',
    body: 'body',
    body_zh: '正文',
    url: '/agents?s=sess1&pane=w1:p2',
    tag: 'herdr-sess1-w1-p2',
    seq: 101,
  })
  assert.equal(posted.length, 0, 'unfocused client does not receive in-page alert')
  assert.equal(sw.shown.length, 1, 'unfocused window still shows OS notification')
  assert.equal(sw.shown[0].title, '需要批准：修复问题')
  assert.equal(sw.shown[0].options.silent, false)
}

// 3. Focused desktop Safari & Firefox with ack: hands off to page AND falls back to silent OS notification.
for (const [label, ua] of [
  ['Safari', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15'],
  ['Firefox', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:132.0) Gecko/20100101 Firefox/132.0'],
]) {
  const posted = []
  const focusedClient = makeAckingClient('https://corral.test/agents', posted, { ack: true })
  const sw = loadSw({ userAgent: ua, clients: [focusedClient] })
  await sw.emitPush({
    title: 'Approval needed: A',
    title_zh: '需要批准：A',
    body: 'Run npm test',
    body_zh: '运行 npm test',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-strict',
    seq: 200,
  })
  assert.equal(posted.length, 1, `${label}: focused page receives in-page alert`)
  assert.equal(sw.shown.length, 1, `${label}: falls back to silent OS notification`)
  assert.equal(sw.shown[0].options.silent, true, `${label}: fallback notification is silent`)
  assert.equal(sw.shown[0].options.renotify, false, `${label}: fallback notification has renotify=false`)
}

// 4. Phone devices (iPhone, Android Mobile, userAgentData.mobile=true): always show OS notification even when focused.
for (const [label, opt] of [
  ['iPhone', { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1' }],
  ['Android Mobile', { userAgent: 'Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36' }],
  ['UA-CH mobile', { userAgentData: { mobile: true } }],
]) {
  const posted = []
  const focusedClient = makeAckingClient('https://corral.test/agents', posted, { ack: true })
  const sw = loadSw({ ...opt, clients: [focusedClient] })
  await sw.emitPush({
    title: 'Approval needed: A',
    title_zh: '需要批准：A',
    body: 'Run npm test',
    body_zh: '运行 npm test',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-phone',
    seq: 300,
  })
  assert.equal(posted.length, 0, `${label}: phone does not hand off to in-page alert`)
  assert.equal(sw.shown.length, 1, `${label}: phone always shows OS notification`)
  assert.equal(sw.shown[0].options.silent, false, `${label}: phone notification is not silenced`)
}

// 5. Focused /login or /w/ watch window is NOT eligible for in-page handoff.
for (const path of ['/login', '/w/abc123']) {
  const posted = []
  const client = makeAckingClient('https://corral.test' + path, posted, { ack: true })
  const sw = loadSw({ clients: [client] })
  await sw.emitPush({ title: 'T', title_zh: '标题', body: 'B', body_zh: '正文', url: '/agents', tag: 'tag-ineligible', seq: 400 })
  assert.equal(posted.length, 0, `${path}: ineligible window skipped`)
  assert.equal(sw.shown.length, 1, `${path}: falls back to OS notification`)
}

// 6. Replacement ("Handled") alert broadcasts inpage-alert-dismiss; late older
// push arriving afterwards (even after SW restart from Cache Storage) MUST NOT
// rebuild the dismissed in-page card.
{
  const posted = []
  const focusedClient = makeAckingClient('https://corral.test/agents', posted, { ack: true })
  const sharedCaches = new Map()
  const sw = loadSw({ clients: [focusedClient], existingNotifications: [], sharedCaches })
  await sw.emitPush({
    title: 'Handled: A',
    title_zh: '已处理：A',
    body: '',
    body_zh: '',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-handled',
    quiet: true,
    replace: true,
    seq: 500,
  })
  assert.equal(posted.length, 1)
  assert.equal(posted[0].t, 'inpage-alert-dismiss')
  assert.equal(posted[0].tag, 'tag-handled')
  assert.equal(sw.shown.length, 0, 'no redundant OS notification when handled in-page only')

  // Late older push (seq 450 < 500) arrives in the same worker: must NOT recreate card.
  await sw.emitPush({
    title: 'Approval needed: A',
    title_zh: '需要批准：A',
    body: 'Old prompt',
    body_zh: '旧问题',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-handled',
    quiet: false,
    seq: 450,
  })
  assert.ok(!posted.some((m) => m.t === 'inpage-alert'), 'late older push in same SW must not recreate dismissed card')
  assert.equal(sw.shown.length, 0, 'late older push after in-page handled replacement stays silent/skipped')

  // Simulate SW restart (empty in-memory seen Map, reading replace=true from Cache Storage).
  const postedAfterRestart = []
  const client2 = makeAckingClient('https://corral.test/agents', postedAfterRestart, { ack: true })
  const swRestarted = loadSw({ clients: [client2], existingNotifications: [], sharedCaches })
  await swRestarted.emitPush({
    title: 'Approval needed: A',
    title_zh: '需要批准：A',
    body: 'Even older prompt',
    body_zh: '更旧问题',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-handled',
    quiet: false,
    seq: 400,
  })
  assert.ok(!postedAfterRestart.some((m) => m.t === 'inpage-alert'), 'late older push after SW restart must not recreate dismissed card')
  assert.ok(postedAfterRestart.some((m) => m.t === 'inpage-alert-dismiss' && m.tag === 'tag-handled'), 'cached replace=true preserved across SW restart')
}

// 7. Summary notification click opens /agents?group=needs (not terminal page).
{
  const posted = []
  let focused = false
  const agentsClient = {
    url: 'https://corral.test/agents',
    focused: false,
    visibilityState: 'hidden',
    postMessage: (msg) => posted.push(msg),
    focus: async () => {
      focused = true
      return agentsClient
    },
  }
  const sw = loadSw({ clients: [agentsClient] })
  await sw.emitClick({ data: { url: '/agents?group=needs', answer: null } })
  assert.equal(focused, true, 'existing /agents window focused')
  assert.equal(posted.length, 1)
  assert.equal(posted[0].t, 'open')
  assert.equal(posted[0].url, 'https://corral.test/agents?group=needs')

  // When no window exists, opens /agents?group=needs directly.
  const sw2 = loadSw({ clients: [] })
  await sw2.emitClick({ data: { url: '/agents?group=needs', answer: null } })
  assert.deepEqual(sw2.openedWindows, ['https://corral.test/agents?group=needs'])
}

// 8. Static contract checks: webhook hidden when info.webhooks is falsy,
// responsive & safe-area rules present, input pages avoid bottom composer at
// 390 / 820 / 1180 / 1440 widths, and InPageAlerts sends MessageChannel ack.
assert.ok(settingsSource.includes('{info?.webhooks && ('), 'Settings hides webhook input when webhooks are not enabled')
assert.ok(appCssSource.includes('.push-webhook-input') && appCssSource.includes('overflow-wrap: anywhere'), 'Long webhook URL wraps cleanly')
assert.ok(appCssSource.includes('.inpage-alerts') && appCssSource.includes('env(safe-area-inset-bottom'), 'In-page alerts respect safe areas')
assert.ok(appCssSource.includes('html.term-mode .inpage-alerts {\n  top: calc(env(safe-area-inset-top, 0px) + 88px);'), 'Desktop/tablet term-mode in-page alerts sit top-right below top bars to avoid composer/send button')
assert.ok(appCssSource.includes('@media (pointer: coarse) and (min-width: 760px) {\n  html.term-mode .inpage-alerts {\n    top: calc(env(safe-area-inset-top, 0px) + 104px);'), 'Coarse tablet term-mode in-page alerts clear taller touch header bars')
assert.ok(appCssSource.includes('top: calc(env(safe-area-inset-top, 0px) + 52px);'), 'Phone term-mode in-page alerts avoid bottom composer/keybar')
assert.ok(inPageSource.includes('e.ports?.[0]?.postMessage(ack)'), 'InPageAlerts sends explicit MessageChannel ack back to sw.js')
assert.ok(inPageSource.includes('isSameAlertTarget'), 'InPageAlerts guards against redundant same-target alerts')

console.log('notify2 tests passed')
