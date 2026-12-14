import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'

const here = dirname(fileURLToPath(import.meta.url))
const swSource = readFileSync(resolve(here, '../public/sw.js'), 'utf8')

function loadSW() {
  const listeners = new Map()
  const shown = []
  const opened = []
  const fetched = []
  const cacheStore = new Map()

  const makeCache = (name) => {
    if (!cacheStore.has(name)) cacheStore.set(name, new Map())
    const m = cacheStore.get(name)
    return {
      async match(k) {
        return m.get(String(k))
      },
      async put(k, v) {
        m.set(String(k), v)
      },
      async keys() {
        return [...m.keys()].map((url) => ({ url }))
      },
      async delete(k) {
        return m.delete(String(k))
      },
      async addAll() {},
    }
  }

  const sandbox = {
    URL,
    Response,
    Headers,
    Request,
    MessageChannel,
    setTimeout,
    clearTimeout,
    console,
    navigator: { userAgent: 'Mozilla/5.0 (Linux; Android 14; Pixel 8) Chrome/130.0.0.0 Mobile' },
    location: { origin: 'https://corral.test' },
    caches: {
      async open(name) {
        return makeCache(name)
      },
      async keys() {
        return [...cacheStore.keys()]
      },
      async delete(name) {
        return cacheStore.delete(name)
      },
    },
    fetch: async (url, init) => {
      fetched.push({ url: String(url), init })
      throw new Error('unexpected fetch: ' + url)
    },
  }

  const selfObj = {
    location: sandbox.location,
    navigator: sandbox.navigator,
    addEventListener(type, fn) {
      listeners.set(type, fn)
    },
    skipWaiting: async () => {},
    registration: {
      async showNotification(title, opts) {
        shown.push({ title, opts })
      },
      async getNotifications() {
        return []
      },
    },
    clients: {
      async matchAll() {
        return []
      },
      async openWindow(url) {
        opened.push(String(url))
        return { url: String(url) }
      },
      async claim() {},
    },
  }
  sandbox.self = selfObj

  vm.runInNewContext(swSource, sandbox, { filename: 'sw.js' })
  return { listeners, shown, opened, fetched }
}

async function main() {
  const { listeners, shown, opened, fetched } = loadSW()

  // 1. Push event carrying legacy actions + answer token MUST strip actions and answer.
  const pushHandler = listeners.get('push')
  assert.ok(pushHandler, 'push handler registered')
  let pushDone
  pushHandler({
    data: {
      json: () => ({
        title: 'Task: Request to run npm test',
        body: 'npm test',
        url: '/agents?s=sess1&pane=w1:p1',
        tag: 'herdr-sess1-w1-p1',
        kind: 'needs',
        answer: 'legacy-token-123',
        actions: [
          { action: '1', title: 'Allow', title_zh: '允许' },
          { action: '2', title: 'Deny', title_zh: '拒绝' },
        ],
      }),
    },
    waitUntil(p) {
      pushDone = p
    },
  })
  await pushDone
  assert.equal(shown.length, 1)
  assert.equal(Array.isArray(shown[0].opts.actions) || shown[0].opts.actions.length === 0, true)
  assert.equal(shown[0].opts.actions.length, 0)
  assert.equal(shown[0].opts.data.answer, null)
  assert.equal(shown[0].opts.data.url, '/agents?s=sess1&pane=w1:p1')

  // 2. Clicking a residual action button ("1" = Allow) on an older notification
  //    MUST NOT call fetch('/api/alerts/answer') and MUST safely open the card URL.
  const clickHandler = listeners.get('notificationclick')
  assert.ok(clickHandler, 'notificationclick handler registered')
  let closed = false
  let clickDone
  clickHandler({
    action: '1',
    notification: {
      close() {
        closed = true
      },
      data: {
        url: '/agents?s=sess1&pane=w1:p1',
        answer: 'stale-token-from-old-notification',
      },
    },
    waitUntil(p) {
      clickDone = p
    },
  })
  await clickDone
  assert.equal(closed, true)
  assert.equal(fetched.length, 0, 'legacy action button must NEVER POST /api/alerts/answer')
  assert.deepEqual(opened, ['https://corral.test/agents?s=sess1&pane=w1:p1'])

  // 3. Normal body tap also opens the card without calling fetch.
  opened.length = 0
  clickHandler({
    action: '',
    notification: {
      close() {},
      data: { url: '/agents?s=sess1&pane=w1:p2' },
    },
    waitUntil(p) {
      clickDone = p
    },
  })
  await clickDone
  assert.equal(fetched.length, 0)
  assert.deepEqual(opened, ['https://corral.test/agents?s=sess1&pane=w1:p2'])

  console.log('alma2 push sw.js degradation tests: all passed')
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
