import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import ts from 'typescript-api'

function loadTS(relPath) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const corraldAlertMod = await loadTS('../src/terminal/corraldAlertTarget.ts')

const swSource = readFileSync(fileURLToPath(new URL('../public/sw.js', import.meta.url)), 'utf8')
const settingsSource = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const appCssSource = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
const inPageSource = readFileSync(fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)), 'utf8')
const anchorSource = readFileSync(fileURLToPath(new URL('../src/components/inPageAlertAnchor.ts', import.meta.url)), 'utf8')
const conversationSource = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const terminalPageSource = readFileSync(fileURLToPath(new URL('../src/pages/Terminal.tsx', import.meta.url)), 'utf8')
const keyBarSource = readFileSync(fileURLToPath(new URL('../src/terminal/KeyBar.tsx', import.meta.url)), 'utf8')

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

  async function emitMessage(data) {
    let waited = Promise.resolve()
    const fn = listeners.get('message')
    assert.ok(fn, 'message listener registered')
    fn({
      data,
      waitUntil: (p) => {
        waited = p
      },
    })
    await waited
  }

  return { emitPush, emitClick, emitMessage, shown, openedWindows, cacheStore, selfObj }
}

// Mirror of InPageAlerts.tsx shouldAcceptHandoff(deadline, now).
function shouldAcceptHandoff(deadline, now = Date.now()) {
  return typeof deadline !== 'number' || now < deadline
}

function makeAckingClient(
  url,
  posted,
  { focused = true, visibilityState = 'visible', ack = true, delayMs = 0, displayed = null } = {},
) {
  const c = {
    url,
    focused,
    visibilityState,
    postMessage(msg, transfer = []) {
      posted.push(msg)
      if (msg && msg.t === 'inpage-alert') {
        const handle = () => {
          if (ack === null) return
          if (!shouldAcceptHandoff(msg.deadline, Date.now())) return
          if (displayed) displayed.push(msg.alert)
          if (transfer[0]) transfer[0].postMessage(ack)
        }
        if (delayMs > 0) {
          setTimeout(handle, delayMs)
        } else {
          handle()
        }
      }
    },
    focus: async () => c,
  }
  return c
}

// 1a. Focused desktop Chromium window that handles message BEFORE deadline:
// card shown + ACK sent, OS notification skipped.
{
  const posted = []
  const displayed = []
  const focusedClient = makeAckingClient('https://corral.test/agents?s=sess1&pane=w1:p1', posted, { ack: true, displayed })
  const sw = loadSw({ clients: [focusedClient] })
  const before = Date.now()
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
  assert.equal(typeof posted[0].deadline, 'number', 'handoff carries numeric deadline')
  assert.ok(
    posted[0].deadline >= before + 700 && posted[0].deadline <= before + 950,
    `deadline is ~800ms after send (got ${posted[0].deadline - before}ms)`,
  )
  assert.equal(posted[0].alert.title, '需要批准：修复问题')
  assert.equal(posted[0].alert.url, '/agents?s=sess1&pane=w1:p2')
  assert.equal(displayed.length, 1, 'card displayed before deadline')
  assert.equal(sw.shown.length, 0, 'acked desktop Chromium handoff skips OS notification')
}

// 1b. Focused desktop window whose main thread is busy PAST deadline (850ms > 800ms):
// page drops the expired message (no card, no ack), sw.js falls back to OS notification
// at 1000ms -> ONLY OS notification, NO card (no duplicate).
{
  const posted = []
  const displayed = []
  const busyClient = makeAckingClient('https://corral.test/agents?s=sess1&pane=w1:p1', posted, {
    ack: true,
    delayMs: 850,
    displayed,
  })
  const sw = loadSw({ clients: [busyClient] })
  const started = Date.now()
  await sw.emitPush({
    title: 'Approval needed: Busy',
    title_zh: '需要批准：主线程卡顿',
    body: 'Run npm test',
    body_zh: '运行 npm test',
    url: '/agents?s=sess1&pane=w1:p2',
    tag: 'herdr-sess1-busy',
    quiet: false,
    seq: 103,
  })
  const elapsed = Date.now() - started
  assert.ok(elapsed >= 900, `expired handoff waited for 1s fallback (elapsed=${elapsed}ms)`)
  assert.equal(posted.length, 1, 'handoff message was sent')
  assert.equal(displayed.length, 0, 'page dropped expired handoff without showing card')
  assert.equal(sw.shown.length, 1, 'sw.js fell back to OS notification')
  assert.equal(sw.shown[0].title, '需要批准：主线程卡顿')
  assert.equal(sw.shown[0].options.silent, false)

  // Boundary check for shouldAcceptHandoff.
  assert.equal(shouldAcceptHandoff(1000, 999), true)
  assert.equal(shouldAcceptHandoff(1000, 1000), false)
  assert.equal(shouldAcceptHandoff(1000, 1001), false)
}

// 1c. Focused desktop window that DOES NOT ACK (old frontend / loading): falls back to OS notification after ~1s with original sound settings.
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
  // Quick-answer buttons were removed (2026-12-14): even a payload that still carries them shows none.
  assert.equal(sw.shown[0].options.actions.length, 0, 'drops quick-answer buttons from old payloads')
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

// 7b. Done alert with focused window hands off with kind='done'; once the page
// ACKs (without showing a pill), sw.js must NOT fall back to an OS notification.
// With no focused window, sw.js still delivers the OS notification as usual.
{
  const posted = []
  const focusedClient = makeAckingClient('https://corral.test/agents', posted, { ack: true })
  const swFocused = loadSw({ clients: [focusedClient] })
  await swFocused.emitPush({
    title: 'Done: Build',
    title_zh: '已完成：Build',
    body: 'web · Claude Code',
    body_zh: 'web · Claude Code',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-done-focused',
    kind: 'done',
    seq: 600,
  })
  assert.equal(posted.length, 1, 'focused window receives done alert handoff')
  assert.equal(posted[0].t, 'inpage-alert')
  assert.equal(posted[0].alert.kind, 'done', 'sw.js forwards kind to in-page handler')
  assert.equal(swFocused.shown.length, 0, 'acknowledged done alert suppresses OS notification when focused')

  const swUnfocused = loadSw({ clients: [] })
  await swUnfocused.emitPush({
    title: 'Done: Build',
    title_zh: '已完成：Build',
    body: 'web · Claude Code',
    body_zh: 'web · Claude Code',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-done-unfocused',
    kind: 'done',
    seq: 601,
  })
  assert.equal(swUnfocused.shown.length, 1, 'done alert still delivers OS notification when no window is focused')

  // Upgraded failure replacement (replace: true, kind: 'failed') still hands off
  // to the focused page instead of silently dismissing.
  const postedFail = []
  const focusedFail = makeAckingClient('https://corral.test/agents', postedFail, { ack: true })
  const swFail = loadSw({ clients: [focusedFail] })
  await swFail.emitPush({
    title: 'Stopped with an error: Build',
    title_zh: '出错停止：Build',
    body: 'Rate limit reached',
    body_zh: '已触发限流',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-fail-replace',
    kind: 'failed',
    replace: true,
    seq: 602,
  })
  assert.equal(postedFail.length, 1)
  assert.equal(postedFail[0].t, 'inpage-alert')
  assert.equal(postedFail[0].alert.kind, 'failed')
  assert.equal(swFail.shown.length, 0)

  // Summary notification forwards targets array in handoffToPage.
  const postedSum = []
  const focusedSum = makeAckingClient('https://corral.test/agents', postedSum, { ack: true })
  const swSum = loadSw({ clients: [focusedSum] })
  await swSum.emitPush({
    title: '2 agents need you: A, B',
    title_zh: '2 个智能体需要你：A、B',
    body: 'Tap to view',
    body_zh: '点击查看',
    url: '/agents?group=needs',
    targets: ['/agents?s=s1&pane=w1%3Ap2', '/agents?s=s1&pane=w1%3Ap3'],
    tag: 'summary',
    kind: 'needs',
    seq: 603,
  })
  assert.equal(postedSum.length, 1)
  assert.deepEqual(postedSum[0].alert.targets, ['/agents?s=s1&pane=w1%3Ap2', '/agents?s=s1&pane=w1%3Ap3'])

  // Defense-in-depth: if an in-flight done alert reaches focused Safari or
  // Firefox, sw.js satisfies userVisibleOnly with silent: true and immediately
  // closes the notification.
  for (const [label, ua] of [
    ['Safari', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15'],
    ['Firefox', 'Mozilla/5.0 (X11; Linux x86_64; rv:132.0) Gecko/20100101 Firefox/132.0'],
  ]) {
    const postedSF = []
    const focusedSF = makeAckingClient('https://corral.test/agents', postedSF, { ack: true })
    let closedCount = 0
    const activeNotes = []
    const swSF = loadSw({ userAgent: ua, clients: [focusedSF], existingNotifications: activeNotes })
    // Override showNotification / getNotifications tracking so close() is observable.
    const origShow = swSF.selfObj.registration.showNotification
    swSF.selfObj.registration.showNotification = async (title, options) => {
      await origShow(title, options)
      activeNotes.push({ tag: options.tag, close: () => { closedCount++ } })
    }
    await swSF.emitPush({
      title: 'Done: Build',
      title_zh: '已完成：Build',
      body: 'web · Claude Code',
      body_zh: 'web · Claude Code',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-done-sf',
      kind: 'done',
      seq: 604,
    })
    assert.equal(swSF.shown.length, 1, `${label}: calls showNotification for userVisibleOnly`)
    assert.equal(swSF.shown[0].options.silent, true, `${label}: silent=true`)
    assert.equal(closedCount, 1, `${label}: immediately closes done notification`)
  }

  // 7c. WS alert_dismiss forwarded from the focused page to sw.js records
  // (tag, seq) in seen + Cache Storage so a delayed older "needs" push with
  // smaller seq does NOT reappear (even across SW restart), while a newer wait
  // with higher seq still displays normally.
  {
    const sharedCaches = new Map()
    const posted = []
    const focused = makeAckingClient('https://corral.test/agents', posted, { ack: true })
    const sw = loadSw({ clients: [focused], sharedCaches })

    await sw.emitMessage({ t: 'alert_dismiss', tag: 'tag-race', seq: 2000 })

    // Delayed older "needs" push arrives after alert_dismiss -> must NOT show.
    await sw.emitPush({
      title: 'Approval needed: A',
      title_zh: '需要批准：A',
      body: 'Run rm -rf',
      body_zh: '运行命令',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-race',
      kind: 'needs',
      seq: 1500,
    })
    assert.ok(!posted.some((m) => m.t === 'inpage-alert'), 'delayed older push after alert_dismiss must not recreate pill')
    assert.equal(sw.shown.length, 0, 'delayed older push after alert_dismiss must not show OS banner on Chromium')

    // Simulate SW restart (empty in-memory seen Map, reads from Cache Storage).
    const postedRestart = []
    const focused2 = makeAckingClient('https://corral.test/agents', postedRestart, { ack: true })
    const sw2 = loadSw({ clients: [focused2], sharedCaches })
    await sw2.emitPush({
      title: 'Approval needed: A',
      title_zh: '需要批准：A',
      body: 'Even older push',
      body_zh: '更旧的推送',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-race',
      kind: 'needs',
      seq: 1200,
    })
    assert.ok(!postedRestart.some((m) => m.t === 'inpage-alert'), 'delayed older push after SW restart must not recreate pill')
    assert.equal(sw2.shown.length, 0)

    // A brand-new wait with seq > 2000 still displays normally and forwards seq.
    await sw2.emitPush({
      title: 'Approval needed: A',
      title_zh: '需要批准：A',
      body: 'New wait',
      body_zh: '新的等待',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-race',
      kind: 'needs',
      seq: 3000,
    })
    const handed = postedRestart.find((m) => m.t === 'inpage-alert' && m.alert.tag === 'tag-race')
    assert.ok(handed, 'newer seq > handled seq still displays')
    assert.equal(handed.alert.seq, 3000, 'handoffToPage forwards alert seq so page can reject stale in-flight handoffs')
  }

  // 7d. Race where SW already entered showAlert for an older needs push (seq 1500)
  // while the page received WS alert_dismiss (seq 2000) before the handoff arrived:
  // page rejects the stale seq without displaying a pill AND returns ACK true so
  // sw.js does NOT fall back to an OS notification; a newer seq (2500) displays.
  {
    const pageDismissed = new Map([['tag-inflight', 2000]])
    const displayed = []
    const posted = []
    const racingClient = {
      url: 'https://corral.test/agents',
      focused: true,
      visibilityState: 'visible',
      postMessage(msg, transfer) {
        posted.push(msg)
        if (msg.t === 'inpage-alert') {
          const { tag, seq } = msg.alert
          const prev = pageDismissed.get(tag)
          if (typeof prev === 'number' && typeof seq === 'number' && seq <= prev) {
            // Suppressed on page, still ACK true so SW does not fall back to OS.
            transfer[0].postMessage(true)
            return
          }
          displayed.push(msg.alert)
          transfer[0].postMessage(true)
        }
      },
    }
    const sw = loadSw({ clients: [racingClient] })
    await sw.emitPush({
      title: 'Approval needed: A',
      title_zh: '需要批准：A',
      body: 'Old prompt',
      body_zh: '旧提示',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-inflight',
      kind: 'needs',
      seq: 1500,
    })
    assert.equal(displayed.length, 0, 'page suppresses older in-flight handoff after WS alert_dismiss')
    assert.equal(sw.shown.length, 0, 'page ACK prevents OS fallback notification')

    await sw.emitPush({
      title: 'Approval needed: A',
      title_zh: '需要批准：A',
      body: 'New prompt',
      body_zh: '新提示',
      url: '/agents?s=s1&pane=p2',
      tag: 'tag-inflight',
      kind: 'needs',
      seq: 2500,
    })
    assert.equal(displayed.length, 1, 'newer seq > dismissed seq displays normally')
    assert.equal(displayed[0].seq, 2500)
  }

  // 7e. SW receiving { t: 'alert_dismiss', tag, seq } closes any existing OS
  // notifications for that tag (via registration.getNotifications({ tag })),
  // while an older/stale dismiss seq does not close a newer active notification.
  {
    let closedTags = []
    let queriedTags = []
    const existing = [
      { tag: 'herdr-12345678-w1-p1', close() { closedTags.push('herdr-12345678-w1-p1') } },
      { tag: 'herdr-12345678-w1-p2', close() { closedTags.push('herdr-12345678-w1-p2') } },
    ]
    const sw = loadSw({ existingNotifications: existing })
    const origGet = sw.selfObj.registration.getNotifications
    sw.selfObj.registration.getNotifications = async (opts = {}) => {
      queriedTags.push(opts.tag)
      return origGet(opts)
    }

    await sw.emitMessage({ t: 'alert_dismiss', tag: 'herdr-12345678-w1-p1', seq: 5000 })
    assert.deepEqual(queriedTags, ['herdr-12345678-w1-p1'], 'alert_dismiss queries getNotifications({ tag })')
    assert.deepEqual(closedTags, ['herdr-12345678-w1-p1'], 'alert_dismiss closes matching existing OS notification only')

    // A stale dismiss with lower seq than a newer notification must NOT close it.
    closedTags = []
    await sw.emitPush({
      title: 'proj needs you',
      body: '101 · Antigravity CLI\nContinue?',
      url: '/agents',
      tag: 'herdr-12345678-w1-p2',
      kind: 'needs',
      seq: 8000,
    })
    await sw.emitMessage({ t: 'alert_dismiss', tag: 'herdr-12345678-w1-p2', seq: 7000 })
    assert.deepEqual(closedTags, [], 'stale alert_dismiss with lower seq must not close newer notification')
  }

  // 7f. Clicking a corrald notification (data.url === '/agents') with a tag
  // appends group=needs, alert_tag, alert_title, and alert_host (when present)
  // so even an already-open /agents window receives a postMessage({ t: 'open', url })
  // to locate the target agent or show feedback.
  {
    const posted = []
    let focused = 0
    const openAgentsClient = {
      url: 'https://corral.test/agents',
      focused: false,
      visibilityState: 'hidden',
      postMessage(msg) {
        posted.push(msg)
      },
      focus: async () => {
        focused++
        return openAgentsClient
      },
    }
    const sw = loadSw({ clients: [openAgentsClient] })
    await sw.emitPush({
      title: 'proj needs you',
      body: '101 · Antigravity CLI\nContinue?',
      url: '/agents',
      host: '101',
      tag: 'herdr-12345678-w1-p1',
      kind: 'needs',
      seq: 9000,
    })
    assert.equal(sw.shown.length, 1, 'unfocused corrald push displays OS notification')
    assert.deepEqual({ ...sw.shown[0].options.data }, { url: '/agents', answer: null, host: '101' }, 'showAlert stores host in notification data')

    await sw.emitClick({
      tag: 'herdr-12345678-w1-p1',
      title: 'proj needs you',
      data: sw.shown[0].options.data,
    })
    assert.equal(focused, 1, 'existing /agents window is focused')
    assert.equal(posted.length, 1, 'existing /agents window receives open postMessage')
    assert.equal(posted[0].t, 'open')
    const openedUrl = new URL(posted[0].url)
    assert.equal(openedUrl.pathname, '/agents')
    assert.equal(openedUrl.searchParams.get('group'), 'needs')
    assert.equal(openedUrl.searchParams.get('alert_tag'), 'herdr-12345678-w1-p1')
    assert.equal(openedUrl.searchParams.get('alert_title'), 'proj needs you')
    assert.equal(openedUrl.searchParams.get('alert_host'), '101')

    // Safari focused silent downgrade also preserves host in notification data.
    const sfPosted = []
    const sfClient = makeAckingClient('https://corral.test/agents', sfPosted, { ack: true })
    const swSafari = loadSw({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15',
      clients: [sfClient],
    })
    await swSafari.emitPush({
      title: 'proj needs you',
      body: '101 · Antigravity CLI\nContinue?',
      url: '/agents',
      host: '101',
      tag: 'herdr-12345678-w1-p1',
      kind: 'needs',
      seq: 9001,
    })
    assert.equal(swSafari.shown.length, 1)
    assert.deepEqual({ ...swSafari.shown[0].options.data }, { url: '/agents', answer: null, host: '101' })
  }

  // 7g. P1-1 regression: exact server-issued alert_tag_prefix / alert_tag
  // matching eliminates all cross-socket, cross-host, workspace-name, and
  // privacy-mode heuristic collisions.
  {
    const { resolveCorraldAlertTarget, evaluateCorraldAlertClick, entryAlertTag, primaryAlertName } = corraldAlertMod
    const herdrAlpha = {
      key: 'herdr:s1:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-aaaa1111', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w1:p1', label: 'alpha', agent: 'claude' } },
    }
    const herdrNoPrefix = {
      key: 'herdr:noprefix:w1:p1',
      pane: 'w1:p1',
      s: { persistence: 'herdr', host_name: '101', state: 'running', meta: { t: 'herdr', workspaces: [{ id: 'w1' }] } },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude' } },
    }
    const tmuxBeta = {
      key: 'tmux:s2:%1',
      pane: 'w1:p1',
      s: { persistence: 'tmux', host_name: '101', state: 'running', meta: { t: 'tmux' } },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude' } },
    }
    const herdrBetaOtherPane = {
      key: 'herdr:s1:w2:p3',
      pane: 'w2:p3',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-aaaa1111', workspaces: [{ id: 'w2' }] },
      },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w2:p3', label: 'beta', agent: 'claude' } },
    }
    const herdrAlphaOtherHost = {
      key: 'herdr:s3:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '102',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-20202020', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'alpha', a: { pane_id: 'w1:p1', label: 'alpha', agent: 'claude' } },
    }

    assert.equal(entryAlertTag(herdrAlpha), 'herdr-aaaa1111-w1-p1')
    assert.equal(entryAlertTag(herdrNoPrefix), '', 'entries without server alert_tag_prefix must never synthesize a tag')
    assert.equal(primaryAlertName(herdrAlpha), 'alpha', 'pane label takes precedence over workspace matching agentAlertLabels')

    // Round 2 P1-1a: same host 101, same pane w1:p1; attached instance A has
    // label='alpha', ws='beta' (prefix herdr-aaaa1111). Unattached instance B
    // sends "beta needs you" with tag herdr-bbbb2222-w1-p1 -> MUST NOT open
    // instance A, prefix-less entry, tmux beta, or herdr w2:p3.
    const unattachedHit = resolveCorraldAlertTarget(
      { tag: 'herdr-bbbb2222-w1-p1', title: 'beta needs you', host: '101' },
      [herdrAlpha, herdrNoPrefix, tmuxBeta, herdrBetaOtherPane],
    )
    assert.equal(unattachedHit, null, 'must never match another herdr instance even when ws name and pane id collide')

    // Even with the same prefix, label='alpha' + ws='beta' has primaryAlertName='alpha',
    // so "beta needs you" must not silently open the 'alpha' blocked prompt.
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-aaaa1111-w1-p1', title: 'beta needs you', host: '101' }, [herdrAlpha]),
      null,
      'specific task name mismatch against primaryAlertName (label > ws) must not match',
    )

    // Matching attached herdr w1:p1 ("alpha") on exact tag succeeds.
    const exactHit = resolveCorraldAlertTarget(
      { tag: 'herdr-aaaa1111-w1-p1', title: 'alpha needs you', host: '101' },
      [herdrAlpha, tmuxBeta, herdrAlphaOtherHost],
    )
    assert.ok(exactHit, 'exact alert_tag + task match succeeds')
    assert.equal(exactHit.entry.key, herdrAlpha.key)
    assert.equal(exactHit.alreadyHandled, false)

    // Chinese title format matches the same entry.
    const zhHit = resolveCorraldAlertTarget(
      { tag: 'herdr-aaaa1111-w1-p1', title: 'alpha 在等你处理', host: '101' },
      [herdrAlpha, tmuxBeta],
    )
    assert.equal(zhHit?.entry.key, herdrAlpha.key)
    assert.equal(zhHit?.alreadyHandled, false)

    // Round 2 P1-1b: notifyTitleOnly privacy mode strips host and workspace
    // ("Approval needed: Codex", no host). Host 101 alert herdr-10101010-w1-p1
    // MUST NEVER open host 102 Codex pane herdr-20202020-w1-p1!
    const herdrCodex101 = {
      key: 'herdr:h101:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-10101010', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'proj-a', a: { pane_id: 'w1:p1', agent: 'codex' } },
    }
    const herdrCodex102 = {
      key: 'herdr:h102:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '102',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-20202020', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'proj-b', a: { pane_id: 'w1:p1', agent: 'codex' } },
    }
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-10101010-w1-p1', title: 'Approval needed: Codex' }, [herdrCodex102]),
      null,
      'privacy-mode Codex alert from host 101 must never open host 102 Codex pane',
    )
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-10101010-w1-p1', title: 'Approval needed: Codex' }, [herdrCodex102, herdrCodex101])?.entry.key,
      herdrCodex101.key,
      'privacy-mode Codex alert opens exact matching host 101 pane by alert_tag_prefix',
    )

    // Privacy-mode Antigravity CLI program display name matches exact tag + program,
    // and rejects a different CLI program on the same exact tag.
    const herdrAgy = {
      key: 'herdr:s4:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-11223344', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'secret-repo', a: { pane_id: 'w1:p1', agent: 'agy' } },
    }
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-11223344-w1-p1', title: 'Approval needed: Antigravity CLI' }, [herdrAgy])?.entry.key,
      herdrAgy.key,
    )
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-11223344-w1-p1', title: '需要批准：Antigravity CLI' }, [herdrAgy])?.entry.key,
      herdrAgy.key,
    )
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-aaaa1111-w1-p1', title: 'Approval needed: Antigravity CLI' }, [herdrAlpha]),
      null,
      'program-only privacy title must not match a different CLI program even on same exact tag',
    )

    // Generic privacy titles match the exact alert_tag cleanly without cross-instance ambiguity.
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-aaaa1111-w1-p1', title: 'An agent needs you', host: '101' }, [herdrAlpha, herdrAgy])?.entry.key,
      herdrAlpha.key,
    )
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-11223344-w1-p1', title: '有智能体在等你处理', host: '101' }, [herdrAlpha, herdrAgy])?.entry.key,
      herdrAgy.key,
    )

    // Same exact pane cohort disambiguation: old 'alpha' exited while new 'gamma' is
    // live/blocked in the same pane -> clicking "alpha needs you" opens exited 'alpha'
    // with alreadyHandled=true instead of opening 'gamma'.
    const herdrGammaSamePane = {
      key: 'herdr:s1:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-aaaa1111', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'gamma', a: { pane_id: 'w1:p1', label: 'gamma', agent: 'claude' } },
    }
    const exitedAlphaSamePane = {
      key: 'exited-inst|1|herdr-alpha-old',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-aaaa1111-w1-p1',
      },
      row: { status: 'idle', ws: 'alpha', a: { pane_id: 'w1:p1', label: 'alpha', agent: 'claude', exited: true, since: 1000 } },
    }
    const samePaneDisambig = resolveCorraldAlertTarget(
      { tag: 'herdr-aaaa1111-w1-p1', title: 'alpha needs you', host: '101' },
      [herdrGammaSamePane, exitedAlphaSamePane],
    )
    assert.ok(samePaneDisambig, 'same-pane exited alpha should be selected over new gamma')
    assert.equal(samePaneDisambig.entry.key, exitedAlphaSamePane.key)
    assert.equal(samePaneDisambig.alreadyHandled, true)

    // Standalone exited tmux record must NEVER match, while standalone exited herdr
    // matches ONLY when its server-issued alert_tag equals req.tag.
    const exitedTmuxBeta = {
      key: 'exited-inst|1|tmux-beta',
      pane: 'w1:p1',
      s: { persistence: 'tmux', host_name: '101', state: 'running', standalone_exited: true },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude', exited: true } },
    }
    const exitedHerdrBeta = {
      key: 'exited-inst|1|herdr-beta',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-bbbb2222-w1-p1',
      },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude', exited: true } },
    }
    const exitedHerdrNoTag = {
      key: 'exited-inst|1|herdr-notag',
      pane: 'w1:p1',
      s: { persistence: 'herdr', host_name: '101', state: 'running', standalone_exited: true },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude', exited: true } },
    }
    assert.equal(
      resolveCorraldAlertTarget({ tag: 'herdr-bbbb2222-w1-p1', title: 'beta needs you', host: '101' }, [exitedTmuxBeta, exitedHerdrNoTag]),
      null,
      'tmux exited record and herdr exited record without exact alert_tag must not match',
    )

    // 7h. P1-2 regression: readiness gating waits for initial /api/exited-agents,
    // in-flight refreshExitedAgents() even when exitedSettled=true, missing herdr
    // summary, and transient initial OnLost empty herdr summary.
    const reqBeta = { tag: 'herdr-bbbb2222-w1-p1', title: 'beta needs you', host: '101' }
    const waitWhileExitedInitial = evaluateCorraldAlertClick(reqBeta, [herdrAlpha], {
      exitedAgentsOn: true,
      exitedSettled: false,
      exitedLoading: true,
      sessions: [herdrAlpha.s],
    })
    assert.deepEqual(waitWhileExitedInitial, {
      action: 'wait',
      waitingExited: true,
      waitingHerdrSummary: false,
    })

    // Round 2 gap #3: page was already open (exitedSettled=true), user clicked a
    // push notification which triggered refreshExitedAgents() (exitedLoading=true):
    // MUST keep waiting instead of prematurely concluding 'gone'!
    const waitWhileExitedRefreshing = evaluateCorraldAlertClick(reqBeta, [herdrAlpha], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: true,
      sessions: [herdrAlpha.s],
    })
    assert.deepEqual(waitWhileExitedRefreshing, {
      action: 'wait',
      waitingExited: true,
      waitingHerdrSummary: false,
    })

    // Once refresh finishes (exitedLoading=false) and includes exitedHerdrBeta,
    // open it immediately as alreadyHandled.
    const openAfterExitedRefresh = evaluateCorraldAlertClick(reqBeta, [herdrAlpha, exitedTmuxBeta, exitedHerdrBeta], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [herdrAlpha.s],
    })
    assert.equal(openAfterExitedRefresh.action, 'open')
    assert.equal(openAfterExitedRefresh.entry.key, exitedHerdrBeta.key)
    assert.equal(openAfterExitedRefresh.alreadyHandled, true)

    // Once settled and not loading with no matching entry, return 'gone'.
    const goneAfterSettled = evaluateCorraldAlertClick(reqBeta, [herdrAlpha], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [herdrAlpha.s],
    })
    assert.deepEqual(goneAfterSettled, { action: 'gone' })

    // Active (non-exited) match opens immediately without waiting for /api/exited-agents.
    const immediateActiveOpen = evaluateCorraldAlertClick(
      { tag: 'herdr-aaaa1111-w1-p1', title: 'alpha needs you', host: '101' },
      [herdrAlpha],
      {
        exitedAgentsOn: true,
        exitedSettled: false,
        exitedLoading: true,
        sessions: [herdrAlpha.s],
      },
    )
    assert.equal(immediateActiveOpen.action, 'open')
    assert.equal(immediateActiveOpen.entry.key, herdrAlpha.key)
    assert.equal(immediateActiveOpen.alreadyHandled, false)

    // Missing herdr summary keeps waiting until summary arrives or timedOut=true.
    const pendingHerdrSession = { persistence: 'herdr', host_name: '101', state: 'running', meta: null }
    const waitWhileSummaryMissing = evaluateCorraldAlertClick(reqBeta, [], {
      exitedAgentsOn: false,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [pendingHerdrSession],
    })
    assert.deepEqual(waitWhileSummaryMissing, {
      action: 'wait',
      waitingExited: false,
      waitingHerdrSummary: true,
    })

    // Round 2 gap #4: initial herdr summary transiently failed and triggered OnLost
    // with meta: { t: 'herdr', lost: true, workspaces: [] } -> MUST stay 'wait',
    // open target once real summary recovers, and settle to 'gone' after 4s timeout.
    const initialLostHerdrSession = {
      persistence: 'herdr',
      host_name: '101',
      state: 'running',
      meta: { t: 'herdr', alert_tag_prefix: 'herdr-bbbb2222', lost: true, workspaces: [] },
    }
    const waitDuringInitialLost = evaluateCorraldAlertClick(reqBeta, [], {
      exitedAgentsOn: false,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [initialLostHerdrSession],
    })
    assert.deepEqual(waitDuringInitialLost, {
      action: 'wait',
      waitingExited: false,
      waitingHerdrSummary: true,
    })

    // Once summary recovers with the real pane, open immediately.
    const recoveredHerdrBeta = {
      key: 'herdr:sB:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-bbbb2222', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w1:p1', label: 'beta', agent: 'claude' } },
    }
    const openAfterInitialLostRecovers = evaluateCorraldAlertClick(reqBeta, [recoveredHerdrBeta], {
      exitedAgentsOn: false,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [recoveredHerdrBeta.s],
    })
    assert.equal(openAfterInitialLostRecovers.action, 'open')
    assert.equal(openAfterInitialLostRecovers.entry.key, recoveredHerdrBeta.key)
    assert.equal(openAfterInitialLostRecovers.alreadyHandled, false)

    // After 4s timeout while still initial-lost, settle cleanly to 'gone'.
    const goneAfterInitialLostTimeout = evaluateCorraldAlertClick(reqBeta, [], {
      exitedAgentsOn: false,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [initialLostHerdrSession],
      timedOut: true,
    })
    assert.deepEqual(goneAfterInitialLostTimeout, { action: 'gone' })

    // 7i. Round 3 boundary regressions:
    // (1) herdr serializes Pane.Label into a.name (no a.label); both live and exited
    // herdr entries with name='alpha', ws='beta' must report primaryAlertName='alpha'
    // and never be mis-hit by "beta needs you".
    const herdrNamedLive = {
      key: 'herdr:s-name:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-cccc3333', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'beta', a: { pane_id: 'w1:p1', name: 'alpha', agent: 'claude' } },
    }
    const herdrNamedExited = {
      key: 'exited-inst|1|herdr-name-old',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-cccc3333-w1-p1',
      },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', name: 'alpha', agent: 'claude', exited: true, since: 1000 } },
    }
    assert.equal(primaryAlertName(herdrNamedLive), 'alpha', 'herdr live a.name takes precedence over ws')
    assert.equal(primaryAlertName(herdrNamedExited), 'alpha', 'herdr exited a.name takes precedence over ws')
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-cccc3333-w1-p1', title: 'beta needs you', host: '101' },
        [herdrNamedLive, herdrNamedExited],
      ),
      null,
      'herdr entries with a.name="alpha" and ws="beta" must not be mis-hit by "beta needs you"',
    )
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-cccc3333-w1-p1', title: 'alpha needs you', host: '101' },
        [herdrNamedLive, herdrNamedExited],
      )?.entry.key,
      herdrNamedLive.key,
    )

    // (2) Workspace named lowercase 'codex' or 'pi' must NOT fall through to
    // broadly match a newer process with a different pane name (e.g. name='gamma').
    const herdrNewCodexGamma = {
      key: 'herdr:s-codex:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-dddd4444', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'other', a: { pane_id: 'w1:p1', name: 'gamma', agent: 'codex' } },
    }
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-dddd4444-w1-p1', title: 'codex needs you', host: '101' },
        [herdrNewCodexGamma],
      ),
      null,
      'lowercase "codex needs you" is a specific workspace/pane name and must not match name="gamma" Codex',
    )
    const exitedClaudeInCodexWs = {
      key: 'exited-inst|1|claude-in-codex-ws',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-dddd4444-w1-p1',
      },
      row: { status: 'idle', ws: 'codex', a: { pane_id: 'w1:p1', agent: 'claude', exited: true, since: 1500 } },
    }
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-dddd4444-w1-p1', title: 'codex needs you', host: '101' },
        [herdrNewCodexGamma, exitedClaudeInCodexWs],
      )?.entry.key,
      exitedClaudeInCodexWs.key,
      'lowercase "codex needs you" selects exited Claude in ws="codex" over live Codex name="gamma"',
    )

    // Lowercase canonical program "pi": prefer exact primaryAlertName === 'pi' over
    // a newer pi process named 'gamma', and reject 'gamma' even if exited 'pi' is absent.
    const herdrNewPiGamma = {
      key: 'herdr:s-pi:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-eeee5555', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: 'other', a: { pane_id: 'w1:p1', name: 'gamma', agent: 'pi' } },
    }
    const exitedClaudeInPiWs = {
      key: 'exited-inst|1|claude-in-pi-ws',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-eeee5555-w1-p1',
      },
      row: { status: 'idle', ws: 'pi', a: { pane_id: 'w1:p1', agent: 'claude', exited: true, since: 1500 } },
    }
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-eeee5555-w1-p1', title: 'pi needs you', host: '101' },
        [herdrNewPiGamma, exitedClaudeInPiWs],
      )?.entry.key,
      exitedClaudeInPiWs.key,
      '"pi needs you" prefers exact primaryAlertName="pi" over live pi process named "gamma"',
    )
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-eeee5555-w1-p1', title: 'pi needs you', host: '101' },
        [herdrNewPiGamma],
      ),
      null,
      'unprefixed "pi needs you" must not broadly match a pi process with primaryAlertName="gamma"',
    )
    // Privacy-prefixed "Approval needed: pi" / "需要批准：pi" still matches by program.
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-eeee5555-w1-p1', title: 'Approval needed: pi' },
        [herdrNewPiGamma],
      )?.entry.key,
      herdrNewPiGamma.key,
    )
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-eeee5555-w1-p1', title: '需要批准：pi' },
        [herdrNewPiGamma],
      )?.entry.key,
      herdrNewPiGamma.key,
    )
    // Unprefixed "Codex needs you" still matches an unnamed Codex pane in ws='~'.
    const herdrUnnamedCodex = {
      key: 'herdr:s-codex-tilde:w1:p1',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        meta: { t: 'herdr', alert_tag_prefix: 'herdr-ffff6666', workspaces: [{ id: 'w1' }] },
      },
      row: { status: 'blocked', ws: '~', a: { pane_id: 'w1:p1', agent: 'codex' } },
    }
    assert.equal(
      resolveCorraldAlertTarget(
        { tag: 'herdr-ffff6666-w1-p1', title: 'Codex needs you', host: '101' },
        [herdrUnnamedCodex],
      )?.entry.key,
      herdrUnnamedCodex.key,
    )

    // (3) While exitedLoading=true (refresh in flight), do NOT prematurely open a
    // cached older exited entry for the same pane; wait until refresh finishes so
    // a newly exited same-name instance can win.
    const exitedOldBeta = {
      key: 'exited-inst|1|herdr-beta-old',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-bbbb2222-w1-p1',
      },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', name: 'beta', agent: 'claude', exited: true, since: 1000 } },
    }
    const exitedNewBeta = {
      key: 'exited-inst|1|herdr-beta-new',
      pane: 'w1:p1',
      s: {
        persistence: 'herdr',
        host_name: '101',
        state: 'running',
        standalone_exited: true,
        alert_tag: 'herdr-bbbb2222-w1-p1',
      },
      row: { status: 'idle', ws: 'beta', a: { pane_id: 'w1:p1', name: 'beta', agent: 'claude', exited: true, since: 2000 } },
    }
    const waitWhileCachedExitedRefreshing = evaluateCorraldAlertClick(reqBeta, [exitedOldBeta], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: true,
      sessions: [herdrAlpha.s],
    })
    assert.deepEqual(waitWhileCachedExitedRefreshing, {
      action: 'wait',
      waitingExited: true,
      waitingHerdrSummary: false,
    })
    const openNewestExitedAfterRefresh = evaluateCorraldAlertClick(reqBeta, [exitedOldBeta, exitedNewBeta], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: false,
      sessions: [herdrAlpha.s],
    })
    assert.equal(openNewestExitedAfterRefresh.action, 'open')
    assert.equal(openNewestExitedAfterRefresh.entry.key, exitedNewBeta.key)
    assert.equal(openNewestExitedAfterRefresh.alreadyHandled, true)
    // On timeout while still refreshing, fall back to opening the cached exited entry.
    const openCachedExitedOnTimeout = evaluateCorraldAlertClick(reqBeta, [exitedOldBeta], {
      exitedAgentsOn: true,
      exitedSettled: true,
      exitedLoading: true,
      sessions: [herdrAlpha.s],
      timedOut: true,
    })
    assert.equal(openCachedExitedOnTimeout.action, 'open')
    assert.equal(openCachedExitedOnTimeout.entry.key, exitedOldBeta.key)
  }
}

// 8. Static contract checks: webhook hidden when info.webhooks is falsy,
// responsive & safe-area rules present, in-page pill anchors to the top-right
// of the active main content area via live-measured --inpage-top/--inpage-right
// (no hardcoded header pixel offsets and no dead --composer-top code), and
// InPageAlerts enforces the handoff deadline before acking.
assert.ok(settingsSource.includes('{info?.webhooks && ('), 'Settings hides webhook input when webhooks are not enabled')
assert.ok(appCssSource.includes('.push-webhook-input') && appCssSource.includes('overflow-wrap: anywhere'), 'Long webhook URL wraps cleanly')
assert.ok(appCssSource.includes('.inpage-alerts') && appCssSource.includes('env(safe-area-inset-right'), 'In-page alerts respect safe areas')
assert.ok(
  appCssSource.includes('top: calc(var(--inpage-top, 0px) + 12px);') &&
    appCssSource.includes('right: calc(var(--inpage-right, 0px) + env(safe-area-inset-right, 0px) + 12px);'),
  'In-page alerts anchor to top-right of active main content area via live CSS vars',
)
assert.ok(!appCssSource.includes('--composer-top'), 'Dead --composer-top CSS rules removed')
assert.ok(!conversationSource.includes('trackComposerElement'), 'Conversation no longer imports composerTop')
assert.ok(!terminalPageSource.includes('trackComposerElement'), 'Terminal no longer imports composerTop')
assert.ok(!keyBarSource.includes('trackComposerElement'), 'KeyBar no longer imports composerTop')
assert.ok(anchorSource.includes('new ResizeObserver('), 'inPageAlertAnchor observes live header/content layout changes')
assert.ok(inPageSource.includes('shouldAcceptHandoff(d.deadline)'), 'InPageAlerts enforces handoff deadline before displaying/acking')
assert.ok(inPageSource.includes('e.ports?.[0]?.postMessage(ack)'), 'InPageAlerts sends explicit MessageChannel ack back to sw.js')
assert.ok(inPageSource.includes('isSameAlertTarget'), 'InPageAlerts guards against redundant same-target alerts')

console.log('notify2 tests passed')
