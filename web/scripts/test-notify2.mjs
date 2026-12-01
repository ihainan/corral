import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'

const swSource = readFileSync(fileURLToPath(new URL('../public/sw.js', import.meta.url)), 'utf8')
const settingsSource = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
const appCssSource = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
const inPageSource = readFileSync(fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)), 'utf8')

function loadSw({ userAgent = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36', userAgentData, language = 'zh-CN', clients = [], existingNotifications = [] } = {}) {
  const listeners = new Map()
  const shown = []
  const openedWindows = []
  const cacheStore = new Map()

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

  return { emitPush, emitClick, shown, openedWindows }
}

// 1. Focused desktop Chromium window: hands off to page, does NOT show OS notification.
{
  const posted = []
  const focusedClient = {
    url: 'https://corral.test/agents?s=sess1&pane=w1:p1',
    focused: true,
    visibilityState: 'visible',
    postMessage: (msg) => posted.push(msg),
    focus: async () => focusedClient,
  }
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
  assert.equal(sw.shown.length, 0, 'focused desktop Chromium skips redundant OS notification')
}

// 2. Unfocused window (or no windows): shows OS notification normally.
{
  const posted = []
  const unfocusedClient = {
    url: 'https://corral.test/agents',
    focused: false,
    visibilityState: 'hidden',
    postMessage: (msg) => posted.push(msg),
  }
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

// 3. Focused desktop Safari & Firefox: hands off to page AND falls back to silent OS notification.
for (const [label, ua] of [
  ['Safari', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15'],
  ['Firefox', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:132.0) Gecko/20100101 Firefox/132.0'],
]) {
  const posted = []
  const focusedClient = {
    url: 'https://corral.test/agents',
    focused: true,
    visibilityState: 'visible',
    postMessage: (msg) => posted.push(msg),
  }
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
  const focusedClient = {
    url: 'https://corral.test/agents',
    focused: true,
    visibilityState: 'visible',
    postMessage: (msg) => posted.push(msg),
  }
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
  const client = {
    url: 'https://corral.test' + path,
    focused: true,
    visibilityState: 'visible',
    postMessage: (msg) => posted.push(msg),
  }
  const sw = loadSw({ clients: [client] })
  await sw.emitPush({ title: 'T', title_zh: '标题', body: 'B', body_zh: '正文', url: '/agents', tag: 'tag-ineligible', seq: 400 })
  assert.equal(posted.length, 0, `${path}: ineligible window skipped`)
  assert.equal(sw.shown.length, 1, `${path}: falls back to OS notification`)
}

// 6. Replacement ("Handled") alert broadcasts inpage-alert-dismiss and skips redundant OS notification when none exists.
{
  const posted = []
  const focusedClient = {
    url: 'https://corral.test/agents',
    focused: true,
    visibilityState: 'visible',
    postMessage: (msg) => posted.push(msg),
  }
  const sw = loadSw({ clients: [focusedClient], existingNotifications: [] })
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

// 8. Static contract checks: webhook hidden when info.webhooks is falsy, responsive & safe-area rules present.
assert.ok(settingsSource.includes('{info?.webhooks && ('), 'Settings hides webhook input when webhooks are not enabled')
assert.ok(appCssSource.includes('.push-webhook-input') && appCssSource.includes('overflow-wrap: anywhere'), 'Long webhook URL wraps cleanly')
assert.ok(appCssSource.includes('.inpage-alerts') && appCssSource.includes('env(safe-area-inset-bottom'), 'In-page alerts respect safe areas')
assert.ok(appCssSource.includes('html.term-mode .inpage-alerts'), 'In-page alerts avoid phone bottom composer/keybar')
assert.ok(inPageSource.includes('isSameAlertTarget'), 'InPageAlerts guards against redundant same-target alerts')

console.log('notify2 tests passed')
