import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import ts from 'typescript-api'

function loadTS(relPath, transforms = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(full, 'utf8')
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const pushMod = await loadTS('../src/terminal/pushEventsLogic.ts')
const logicMod = await loadTS('../src/components/inPageAlertsLogic.ts')
const anchorMod = await loadTS('../src/components/inPageAlertAnchor.ts', [
  ["import { onNavigate } from '../router'", 'const onNavigate = () => () => {}'],
])
const inPageSource = readFileSync(
  fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)),
  'utf8',
)
const anchorSource = readFileSync(
  fileURLToPath(new URL('../src/components/inPageAlertAnchor.ts', import.meta.url)),
  'utf8',
)
const swSource = readFileSync(fileURLToPath(new URL('../public/sw.js', import.meta.url)), 'utf8')

function makeClock() {
  let now = 1_000_000
  let nextId = 1
  const tasks = new Map()
  return {
    now: () => now,
    timers: {
      setTimeout(fn, ms) {
        const id = nextId++
        tasks.set(id, { at: now + ms, fn })
        return id
      },
      clearTimeout(id) {
        tasks.delete(id)
      },
    },
    advance(ms) {
      const target = now + ms
      while (true) {
        let bestId = null
        let bestAt = Infinity
        for (const [id, t] of tasks) {
          if (t.at <= target && t.at < bestAt) {
            bestAt = t.at
            bestId = id
          }
        }
        if (bestId === null) break
        const t = tasks.get(bestId)
        tasks.delete(bestId)
        now = t.at
        t.fn()
      }
      now = target
    },
  }
}

function makeFakeSocket() {
  const sent = []
  return {
    readyState: 0,
    sent,
    closed: false,
    onopen: null,
    onmessage: null,
    onerror: null,
    onclose: null,
    send(data) {
      sent.push(data)
    },
    close() {
      if (this.closed) return
      this.closed = true
      this.readyState = 3
      this.onclose?.()
    },
    emitOpen() {
      this.readyState = pushMod.SOCKET_OPEN
      this.onopen?.()
    },
    emitMsg(obj) {
      this.onmessage?.({ data: typeof obj === 'string' ? obj : JSON.stringify(obj) })
    },
  }
}

// 1. PushEventClient: parse/dispatch inpage_alert & report focus without push subscription.
{
  const { PushEventClient, PUSH_FOCUS_IDLE_MS, PUSH_PING_EVERY, PUSH_PONG_TIMEOUT, parsePushMessage } = pushMod

  const parsed = parsePushMessage(
    JSON.stringify({
      t: 'inpage_alert',
      title: 'Done: Build',
      title_zh: '已完成：Build',
      body: 'All tests passed',
      body_zh: '全部测试通过',
      url: '/agents?s=s1&pane=w1%3Ap2',
      targets: ['/agents?s=s1&pane=w1%3Ap2'],
      tag: 'herdr-s1-w1-p2',
      seq: 1733110000123456,
      quiet: true,
      kind: 'done',
      replace: false,
    }),
  )
  assert.deepEqual(parsed, {
    t: 'inpage_alert',
    title: 'Done: Build',
    title_zh: '已完成：Build',
    body: 'All tests passed',
    body_zh: '全部测试通过',
    url: '/agents?s=s1&pane=w1%3Ap2',
    targets: ['/agents?s=s1&pane=w1%3Ap2'],
    tag: 'herdr-s1-w1-p2',
    seq: 1733110000123456,
    quiet: true,
    kind: 'done',
    replace: false,
  })
  const parsedRich = parsePushMessage(
    JSON.stringify({
      t: 'inpage_alert',
      title: 'Done: Build',
      title_zh: '已完成：构建',
      task: 'Build Full Name',
      task_zh: '构建完整任务名',
      host: 'prod-dev-box',
      agent: 'Claude Code',
      agent_zh: 'Claude Code',
      parent: 'Main Session',
      parent_zh: '主会话',
      detail: 'All tests passed.',
      detail_zh: '全部测试通过。',
      at: 1733110000000,
      url: '/agents?s=s1&pane=w1%3Ap2',
      tag: 'herdr-s1-w1-p2',
      seq: 1733110000123456,
      kind: 'done',
    }),
  )
  assert.equal(parsedRich.host, 'prod-dev-box')
  assert.equal(parsedRich.agent, 'Claude Code')
  assert.equal(parsedRich.parent_zh, '主会话')
  assert.equal(parsedRich.detail_zh, '全部测试通过。')
  assert.equal(parsedRich.task_zh, '构建完整任务名')
  assert.equal(parsedRich.at, 1733110000000)
  assert.equal(parsePushMessage('{"t":"inpage_alert"}'), null)

  // Focus reporting WITHOUT a Web Push subscription (getSubHash returns '').
  const clock = makeClock()
  const sockets = []
  let focused = true
  let lastInputAt = clock.now()
  const received = []
  const client = new PushEventClient({
    createSocket: () => {
      const s = makeFakeSocket()
      sockets.push(s)
      return s
    },
    isFocused: () => focused,
    getSubHash: () => '',
    getLastInputAt: () => lastInputAt,
    now: () => clock.now(),
    focusIdleMs: PUSH_FOCUS_IDLE_MS,
    timers: clock.timers,
    pingEveryMs: PUSH_PING_EVERY,
    pongTimeoutMs: PUSH_PONG_TIMEOUT,
  })
  client.onInPageAlert((a) => received.push(a))

  client.setActive(true)
  sockets[0].emitOpen()
  assert.deepEqual(sockets[0].sent, ['{"t":"focus","focused":true}'])

  // Active ping renews focus without sub hash.
  clock.advance(PUSH_PING_EVERY)
  assert.equal(sockets[0].sent.at(-1), '{"t":"ping","focused":true}')
  sockets[0].emitMsg({ t: 'pong' })

  // Incoming inpage_alert dispatches payload cleanly without the `t` discriminant.
  sockets[0].emitMsg({
    t: 'inpage_alert',
    title: 'Done: Worker',
    title_zh: '已完成：Worker',
    url: '/agents?s=s1&pane=p1',
    tag: 'tag-1',
    seq: 4200,
    quiet: true,
    kind: 'done',
  })
  assert.equal(received.length, 1)
  assert.equal(received[0].kind, 'done')
  assert.equal(received[0].tag, 'tag-1')
  assert.equal(received[0].seq, 4200)
  assert.equal('t' in received[0], false)

  // Blur reports focused=false.
  focused = false
  client.syncFocus()
  assert.equal(sockets[0].sent.at(-1), '{"t":"focus","focused":false}')

  // Re-focus, then stay idle >= 5m -> ping stops renewing focus.
  focused = true
  client.syncFocus()
  assert.equal(sockets[0].sent.at(-1), '{"t":"focus","focused":true}')
  for (let i = 0; i < 10; i++) {
    clock.advance(PUSH_PING_EVERY)
    sockets[0].emitMsg({ t: 'pong' })
  }
  assert.equal(sockets[0].sent.at(-1), '{"t":"ping","focused":false}')
  client.setActive(false)
}

// 2. Unified handler: deduplicate WS inpage_alert and Service Worker inpage-alert by (tag, seq).
{
  const {
    createDismissedAlertMemory,
    dismissAlertQueueByTag,
    dismissAlertQueueItem,
    evaluateInPageAlert,
    pushAlertQueue,
  } = logicMod

  function makePageHarness({ lang = 'zh-CN', currentUrl = 'https://corral.test/agents?s=other&pane=p0' } = {}) {
    const dismissed = createDismissedAlertMemory()
    const seen = createDismissedAlertMemory({ max: 200 })
    let queue = []
    let nextId = 1
    const swDismisses = []
    const swSeen = []

    const isSame = (cur, tgt) => {
      const c = new URL(cur, 'https://corral.local')
      const t = new URL(tgt, c.origin)
      return c.pathname === t.pathname && c.searchParams.get('s') === t.searchParams.get('s') && c.searchParams.get('pane') === t.searchParams.get('pane')
    }

    const pushAlert = (raw, now = 1_000_000) => {
      const dec = evaluateInPageAlert(raw, {
        lang,
        isPhone: false,
        isCovered: (url, targets) =>
          targets && targets.length > 0 ? targets.every((u) => isSame(currentUrl, u)) : isSame(currentUrl, url),
        dismissed,
        seen,
        now,
      })
      if (dec.forwardSwDismiss) swDismisses.push(dec.forwardSwDismiss)
      if (dec.notifySeen) swSeen.push(dec.notifySeen)
      if (dec.action === 'dismiss' && dec.dismissTag) {
        queue = dismissAlertQueueByTag(queue, dec.dismissTag, dec.dismissSeq)
        return dec.ack
      }
      if (dec.action === 'show' && dec.item) {
        queue = pushAlertQueue(queue, { id: nextId++, ...dec.item })
      }
      return dec.ack
    }

    const onAlertDismiss = (tag, seq, now = 1_000_000) => {
      if (typeof seq === 'number' && Number.isFinite(seq)) dismissed.record(tag, seq, now)
      queue = dismissAlertQueueByTag(queue, tag, seq)
    }

    const onSyncSeen = (tag, seq, now = 1_000_000) => {
      seen.record(tag, seq, now)
    }

    return {
      pushAlert,
      onAlertDismiss,
      onSyncSeen,
      dismissId: (id) => {
        queue = dismissAlertQueueItem(queue, id)
      },
      getQueue: () => queue,
      swDismisses,
      swSeen,
    }
  }

  // 2a. WS arrives first, then SW delivers the exact same (tag, seq): shown once, SW still gets ACK true.
  {
    const page = makePageHarness()
    const wsPayload = {
      title: 'Approval needed: Task A',
      title_zh: '需要批准：任务 A',
      body: 'Run tests',
      body_zh: '运行测试',
      url: '/agents?s=s1&pane=p1',
      tag: 'herdr-s1-p1',
      seq: 5000,
      kind: 'needs',
    }
    const swPayload = {
      title: '需要批准：任务 A',
      body: '运行测试',
      url: '/agents?s=s1&pane=p1',
      tag: 'herdr-s1-p1',
      seq: 5000,
      kind: 'needs',
    }

    assert.equal(page.pushAlert(wsPayload), true)
    assert.equal(page.getQueue().length, 1)
    const firstId = page.getQueue()[0].id
    assert.equal(page.getQueue()[0].title, '需要批准：任务 A')

    // Duplicate from SW with same (tag, seq) must ACK true and NOT replace/re-add pill.
    assert.equal(page.pushAlert(swPayload), true)
    assert.equal(page.getQueue().length, 1)
    assert.equal(page.getQueue()[0].id, firstId, 'duplicate SW handoff must not recreate pill')

    // Even after user manually closes the pill, late duplicate SW delivery does not resurrect it.
    page.dismissId(firstId)
    assert.equal(page.getQueue().length, 0)
    assert.equal(page.pushAlert(swPayload), true)
    assert.equal(page.getQueue().length, 0, 'duplicate must not resurrect dismissed pill')

    // Stale older seq from SW is also suppressed with ACK true.
    assert.equal(page.pushAlert({ ...swPayload, seq: 4999 }), true)
    assert.equal(page.getQueue().length, 0)

    // Newer seq on the same tag displays normally.
    assert.equal(page.pushAlert({ ...wsPayload, seq: 6000 }), true)
    assert.equal(page.getQueue().length, 1)
  }

  // 2b. SW arrives first, then WS delivers the exact same (tag, seq): shown once.
  {
    const page = makePageHarness()
    const swPayload = {
      title: '出错停止：任务 B',
      body: '限流',
      url: '/agents?s=s1&pane=p2',
      tag: 'herdr-s1-p2',
      seq: 7000,
      kind: 'failed',
    }
    const wsPayload = {
      title: 'Stopped with an error: Task B',
      title_zh: '出错停止：任务 B',
      body: 'Rate limit',
      body_zh: '限流',
      url: '/agents?s=s1&pane=p2',
      tag: 'herdr-s1-p2',
      seq: 7000,
      kind: 'failed',
    }
    assert.equal(page.pushAlert(swPayload), true)
    assert.equal(page.getQueue().length, 1)
    const firstId = page.getQueue()[0].id

    assert.equal(page.pushAlert(wsPayload), true)
    assert.equal(page.getQueue().length, 1)
    assert.equal(page.getQueue()[0].id, firstId, 'duplicate WS inpage_alert must not recreate pill')
  }

  // 2c. alert_dismiss suppresses both WS inpage_alert and SW inpage-alert with seq <= dismissedSeq;
  //     newer seq > dismissedSeq displays normally.
  {
    const page = makePageHarness()
    page.onAlertDismiss('herdr-s1-p3', 9000)

    assert.equal(
      page.pushAlert({
        title: 'Approval needed: Stale WS',
        title_zh: '需要批准：旧 WS',
        url: '/agents?s=s1&pane=p3',
        tag: 'herdr-s1-p3',
        seq: 8500,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 0, 'WS alert older than alert_dismiss must not display')

    assert.equal(
      page.pushAlert({
        title: '需要批准：同 seq SW',
        url: '/agents?s=s1&pane=p3',
        tag: 'herdr-s1-p3',
        seq: 9000,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 0, 'SW alert equal to alert_dismiss must not display')

    assert.equal(
      page.pushAlert({
        title: 'Approval needed: Fresh',
        title_zh: '需要批准：新等待',
        url: '/agents?s=s1&pane=p3',
        tag: 'herdr-s1-p3',
        seq: 9001,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 1, 'alert newer than alert_dismiss displays normally')
  }

  // 2d. WS inpage_alert with kind='handled' or 'session_ended' dismisses existing pill
  //     and suppresses subsequent older/equal alerts (essential for users without push subscriptions).
  {
    const page = makePageHarness()
    assert.equal(
      page.pushAlert({
        title: 'Approval needed: P4',
        title_zh: '需要批准：P4',
        url: '/agents?s=s1&pane=p4',
        tag: 'herdr-s1-p4',
        seq: 10000,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 1)

    assert.equal(
      page.pushAlert({
        title: 'Handled: P4',
        title_zh: '已处理：P4',
        url: '/agents?s=s1&pane=p4',
        tag: 'herdr-s1-p4',
        seq: 11000,
        kind: 'handled',
        replace: true,
        quiet: true,
      }),
      true,
    )
    assert.equal(page.getQueue().length, 0, 'handled inpage_alert removes existing pill')
    assert.deepEqual(page.swDismisses, [{ tag: 'herdr-s1-p4', seq: 11000 }])

    // Older seq after handled inpage_alert is suppressed.
    assert.equal(
      page.pushAlert({
        title: '需要批准：P4',
        url: '/agents?s=s1&pane=p4',
        tag: 'herdr-s1-p4',
        seq: 10500,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 0)
  }

  // 2e. Done alerts (including quiet:true and replace:true) display as 'done' pill
  //     when viewing another conversation, and are suppressed when already viewing that agent.
  {
    const pageOther = makePageHarness({ currentUrl: 'https://corral.test/agents?s=s1&pane=p1' })
    assert.equal(
      pageOther.pushAlert({
        title: 'Done: Build',
        title_zh: '已完成：Build',
        body: 'All green',
        body_zh: '全部通过',
        url: '/agents?s=s1&pane=p2',
        tag: 'herdr-s1-p2',
        seq: 12000,
        quiet: true,
        kind: 'done',
        replace: true,
      }),
      true,
    )
    assert.equal(pageOther.getQueue().length, 1)
    assert.equal(pageOther.getQueue()[0].kind, 'done')
    assert.equal(pageOther.getQueue()[0].title, '已完成：Build')
    assert.deepEqual(pageOther.swDismisses, [], 'done(replace) must NOT write alert_dismiss to SW')
    assert.deepEqual(pageOther.swSeen, [{ tag: 'herdr-s1-p2', seq: 12000 }], 'done(replace) records inpage_seen instead')

    // Same conversation currently open -> done pill is NOT shown.
    const pageSame = makePageHarness({ currentUrl: 'https://corral.test/agents?s=s1&pane=p2' })
    assert.equal(
      pageSame.pushAlert({
        title: 'Done: Build',
        title_zh: '已完成：Build',
        url: '/agents?s=s1&pane=p2',
        tag: 'herdr-s1-p2',
        seq: 12001,
        quiet: true,
        kind: 'done',
      }),
      true,
    )
    assert.equal(pageSame.getQueue().length, 0, 'currently open agent does not show done pill')
  }

  // 2f. Fix 1 regression: stale dismiss (SW inpage-alert-dismiss, WS alert_dismiss,
  //     or handled/session_ended with seq < displayed seq, OR unsequenced legacy
  //     dismiss) MUST NOT delete a newer sequenced alert on the same tag.
  {
    const page = makePageHarness()
    assert.equal(
      page.pushAlert({
        title: 'Approval needed: Fresh',
        title_zh: '需要批准：新等待',
        url: '/agents?s=s1&pane=p9',
        tag: 'tag-race-seq',
        seq: 300,
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 1)
    assert.equal(page.getQueue()[0].seq, 300)

    // Delayed older SW/WS dismiss with seq=200 < 300 MUST keep needs(seq=300).
    page.onAlertDismiss('tag-race-seq', 200)
    assert.equal(page.getQueue().length, 1, 'older alert_dismiss(seq=200) must not delete needs(seq=300)')
    assert.equal(page.getQueue()[0].seq, 300)

    // Delayed older handled inpage_alert with seq=250 < 300 MUST keep needs(seq=300).
    assert.equal(
      page.pushAlert({
        title: 'Handled: Old',
        title_zh: '已处理：旧',
        tag: 'tag-race-seq',
        seq: 250,
        kind: 'handled',
        replace: true,
        quiet: true,
      }),
      true,
    )
    assert.equal(page.getQueue().length, 1, 'older handled(seq=250) must not delete needs(seq=300)')

    // Legacy unsequenced dismiss (seq=undefined) MUST NOT delete sequenced needs(seq=300).
    page.onAlertDismiss('tag-race-seq', undefined)
    assert.equal(page.getQueue().length, 1, 'unsequenced dismiss must not delete sequenced alert')

    // Equal or newer dismiss (seq=300) DOES remove needs(seq=300).
    page.onAlertDismiss('tag-race-seq', 300)
    assert.equal(page.getQueue().length, 0, 'matching seq=300 dismiss removes needs(seq=300)')

    // Legacy unsequenced alert (no seq) IS still dismissed by unsequenced dismiss.
    assert.equal(
      page.pushAlert({
        title: '需要批准：无序号旧提醒',
        url: '/agents?s=s1&pane=p9',
        tag: 'tag-legacy',
        kind: 'needs',
      }),
      true,
    )
    assert.equal(page.getQueue().length, 1)
    page.onAlertDismiss('tag-legacy', undefined)
    assert.equal(page.getQueue().length, 0, 'unsequenced dismiss still clears unsequenced alert')
  }
}

// Helper to run real web/public/sw.js inside a VM sandbox for Fix 3 & Fix 4 tests.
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

function loadRealSw({ clients = [], sharedCaches = null, existingNotifications = [] } = {}) {
  const listeners = new Map()
  const shown = []
  const cacheStore = sharedCaches ?? new Map()
  const makeCache = (name) => {
    if (!cacheStore.has(name)) cacheStore.set(name, new Map())
    const m = cacheStore.get(name)
    return {
      async match(key) {
        return m.get(typeof key === 'string' ? key : key.url) ?? undefined
      },
      async put(key, resp) {
        m.set(typeof key === 'string' ? key : key.url, resp)
      },
      async keys() {
        return [...m.keys()].map((url) => ({ url }))
      },
      async delete(key) {
        return m.delete(typeof key === 'string' ? key : key.url)
      },
    }
  }
  const selfObj = {
    location: { origin: 'https://corral.test' },
    navigator: {
      language: 'zh-CN',
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36',
    },
    skipWaiting: () => Promise.resolve(),
    addEventListener(type, fn) {
      listeners.set(type, fn)
    },
    clients: {
      claim: () => Promise.resolve(),
      matchAll: async () => clients,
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
  return {
    shown,
    cacheStore,
    async emitPush(payload) {
      let waited = Promise.resolve()
      listeners.get('push')({
        data: { json: () => payload, text: () => JSON.stringify(payload) },
        waitUntil: (p) => {
          waited = p
        },
      })
      await waited
    },
    async emitMessage(data) {
      let waited = Promise.resolve()
      listeners.get('message')({
        data,
        waitUntil: (p) => {
          waited = p
        },
      })
      await waited
    },
  }
}

// 3. Fix 3 regression (real sw.js + InPageAlerts logic):
//    - WS displays done(seq=2, replace=true) -> sends inpage_seen(tag, 2) to SW.
//      Delayed older push needs(seq=1) arrives at SW -> suppressed completely (no
//      OS notification, no inpage-alert, no inpage-alert-dismiss), so the valid
//      done(seq=2) capsule stays visible!
//    - Even when SW holds a real alert_dismiss(tag, seq=2) record, a delayed
//      push needs(seq=1) is suppressed silently WITHOUT broadcasting
//      inpage-alert-dismiss back to pages.
{
  const posted = []
  const focusedTab = {
    url: 'https://corral.test/agents?s=other&pane=p0',
    focused: true,
    visibilityState: 'visible',
    postMessage(msg, transfer = []) {
      posted.push(msg)
      if (msg.t === 'inpage-alert' && transfer[0]) transfer[0].postMessage(true)
    },
  }
  const sw = loadRealSw({ clients: [focusedTab] })

  // 3a. Page displays done(seq=2, replace=true) and reports inpage_seen to SW.
  await sw.emitMessage({ t: 'inpage_seen', tag: 'tag-done-race', seq: 2 })
  await sw.emitPush({
    title: 'Approval needed: Old',
    title_zh: '需要批准：旧',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-done-race',
    kind: 'needs',
    seq: 1,
  })
  assert.equal(sw.shown.length, 0, 'older needs(seq=1) after done(seq=2) must not show OS notification')
  assert.equal(posted.length, 0, 'older needs(seq=1) must NOT broadcast inpage-alert or inpage-alert-dismiss')

  // 3b. Page sends alert_dismiss(tag, seq=2) to SW; delayed needs(seq=1) arrives.
  await sw.emitMessage({ t: 'alert_dismiss', tag: 'tag-dismiss-nobroadcast', seq: 2 })
  await sw.emitPush({
    title: 'Approval needed: Old',
    title_zh: '需要批准：旧',
    url: '/agents?s=s1&pane=p2',
    tag: 'tag-dismiss-nobroadcast',
    kind: 'needs',
    seq: 1,
  })
  assert.equal(sw.shown.length, 0, 'suppressed push must not show OS notification')
  assert.equal(
    posted.some((m) => m.t === 'inpage-alert-dismiss'),
    false,
    'SW alert_dismiss suppression must NOT broadcast inpage-alert-dismiss back to pages',
  )
}

// 4. Fix 4 regression (cross-tab dedup via SW inpage_seen + BroadcastChannel):
//    Tab A displays WS needs(tag, seq=10) -> user switches focus to Tab B ->
//    delayed Web Push for (tag, seq=10) arrives at SW -> suppressed directly
//    (even across SW restart), so Tab B NEVER displays the same alert twice!
{
  const sharedCaches = new Map()
  const postedB = []
  const tabA = {
    url: 'https://corral.test/agents?s=s1&pane=p0',
    focused: false, // user switched away from Tab A
    visibilityState: 'hidden',
    postMessage() {
      throw new Error('hidden tab A should not receive handoff')
    },
  }
  const tabB = {
    url: 'https://corral.test/hosts',
    focused: true, // user switched to Tab B
    visibilityState: 'visible',
    postMessage(msg, transfer = []) {
      postedB.push(msg)
      if (msg.t === 'inpage-alert' && transfer[0]) transfer[0].postMessage(true)
    },
  }

  const sw = loadRealSw({ clients: [tabA, tabB], sharedCaches })
  // Tab A displayed (tag-xtab, seq=10) via WS and notified SW via inpage_seen.
  await sw.emitMessage({ t: 'inpage_seen', tag: 'tag-xtab', seq: 10 })

  // Same (tag-xtab, seq=10) Web Push arrives after user switched to Tab B.
  await sw.emitPush({
    title: 'Approval needed: CrossTab',
    title_zh: '需要批准：跨标签页',
    url: '/agents?s=s1&pane=p5',
    tag: 'tag-xtab',
    kind: 'needs',
    seq: 10,
  })
  assert.equal(postedB.length, 0, 'Tab B must NOT receive duplicate inpage-alert for already-seen (tag, seq)')
  assert.equal(sw.shown.length, 0, 'already-seen (tag, seq) must NOT fall back to OS notification')

  // Even after SW restarts (reading from Cache Storage), same (tag, seq=10) stays suppressed.
  const swRestarted = loadRealSw({ clients: [tabA, tabB], sharedCaches })
  await swRestarted.emitPush({
    title: 'Approval needed: CrossTab',
    title_zh: '需要批准：跨标签页',
    url: '/agents?s=s1&pane=p5',
    tag: 'tag-xtab',
    kind: 'needs',
    seq: 10,
  })
  assert.equal(postedB.length, 0, 'after SW restart, Tab B still must not receive duplicate (tag, seq=10)')
  assert.equal(swRestarted.shown.length, 0)

  // A strictly newer alert (seq=11) on the same tag IS delivered to focused Tab B.
  await swRestarted.emitPush({
    title: 'Approval needed: Newer',
    title_zh: '需要批准：更新提醒',
    url: '/agents?s=s1&pane=p5',
    tag: 'tag-xtab',
    kind: 'needs',
    seq: 11,
  })
  assert.equal(postedB.length, 1, 'newer seq=11 still hands off to focused Tab B')
  assert.equal(postedB[0].alert.seq, 11)

  // BroadcastChannel fallback: even if an in-flight SW handoff reaches Tab B
  // before SW finishes processing inpage_seen, Tab B already recorded (tag, seq)
  // via cross-tab sync and ACKs true without displaying a duplicate pill.
  const tabBDismissed = logicMod.createDismissedAlertMemory()
  const tabBSeen = logicMod.createDismissedAlertMemory({ max: 200 })
  tabBSeen.record('tag-xtab-bc', 20, 1_000_000)
  const decB = logicMod.evaluateInPageAlert(
    {
      title: '需要批准：跨标签竞争',
      url: '/agents?s=s1&pane=p6',
      tag: 'tag-xtab-bc',
      kind: 'needs',
      seq: 20,
    },
    {
      lang: 'zh-CN',
      isPhone: false,
      isCovered: () => false,
      dismissed: tabBDismissed,
      seen: tabBSeen,
      now: 1_000_050,
    },
  )
  assert.equal(decB.ack, true, 'Tab B still ACKs SW so OS notification does not fire')
  assert.equal(decB.action, 'ignore', 'Tab B does not display alert already seen on Tab A')

  // Round-2 Fix 1 regression: concurrent WS delivery to two tabs before
  // BroadcastChannel sync arrives -> both tabs initially display (tag, seq=30).
  // Once seen(tag, seq=30) arrives over BroadcastChannel, the unfocused/hidden
  // tab drops its duplicate capsule while the focused tab keeps its capsule.
  // Unfocused tab keeps any strictly newer seq or unrelated tag.
  {
    const { reconcileRemoteSeen } = logicMod
    const dupItem = {
      id: 1,
      kind: 'needs',
      title: '需要批准：并发任务',
      body: 'Run test',
      url: '/agents?s=s1&pane=p7',
      tag: 'tag-concurrent',
      seq: 30,
    }
    const newerItem = { ...dupItem, id: 2, seq: 31 }
    const otherTagItem = { ...dupItem, id: 3, tag: 'tag-other', seq: 30 }

    // Focused tab keeps its capsule upon receiving sibling seen(tag, 30).
    const focusedAfter = reconcileRemoteSeen([dupItem], 'tag-concurrent', 30, true)
    assert.equal(focusedAfter.length, 1, 'focused tab retains its capsule')
    assert.equal(focusedAfter[0].seq, 30)

    // Unfocused/hidden tab removes the duplicate (tag, 30) capsule.
    const unfocusedAfter = reconcileRemoteSeen([dupItem, otherTagItem], 'tag-concurrent', 30, false)
    assert.equal(unfocusedAfter.length, 1, 'unfocused tab drops duplicate (tag, seq) capsule')
    assert.equal(unfocusedAfter[0].tag, 'tag-other', 'unrelated tag is preserved')

    // Unfocused tab preserves a strictly newer seq on the same tag.
    const unfocusedNewer = reconcileRemoteSeen([newerItem], 'tag-concurrent', 30, false)
    assert.equal(unfocusedNewer.length, 1, 'unfocused tab does not drop newer seq')
    assert.equal(unfocusedNewer[0].seq, 31)
  }

  // Round-2 Fix 2 regression (real sw.js):
  // An existing OS "needs" notification for tag-stale-os is active.
  // 1) Page displays done(seq=3, replace=true) and sends inpage_seen(tag, 3)
  //    to SW -> SW immediately closes the stale OS notification.
  // 2) If a stale OS notification is still present when a delayed push
  //    needs(seq=2) arrives at SW (even after SW restart from Cache Storage),
  //    SW closes it too while still suppressing the push and NOT broadcasting
  //    inpage-alert-dismiss to wipe out the page's active done(seq=3) pill.
  {
    const shared = new Map()
    const posted = []
    const focused = {
      url: 'https://corral.test/agents?s=s1&pane=p0',
      focused: true,
      visibilityState: 'visible',
      postMessage(msg, transfer = []) {
        posted.push(msg)
        if (msg.t === 'inpage-alert' && transfer[0]) transfer[0].postMessage(true)
      },
    }
    let closedCount = 0
    const activeNotes = [
      {
        tag: 'tag-stale-os',
        close() {
          closedCount++
        },
      },
    ]
    const swStale = loadRealSw({ clients: [focused], sharedCaches: shared, existingNotifications: activeNotes })
    await swStale.emitMessage({ t: 'inpage_seen', tag: 'tag-stale-os', seq: 3 })
    assert.equal(closedCount, 1, 'recordInPageSeen closes existing stale OS notification for tag')

    // Simulate SW restart with a lingering OS notification when delayed needs(seq=2) arrives.
    const lingering = [
      {
        tag: 'tag-stale-os',
        close() {
          closedCount++
        },
      },
    ]
    const swAfterRestart = loadRealSw({ clients: [focused], sharedCaches: shared, existingNotifications: lingering })
    await swAfterRestart.emitPush({
      title: 'Approval needed: Delayed',
      title_zh: '需要批准：迟到',
      url: '/agents?s=s1&pane=p8',
      tag: 'tag-stale-os',
      kind: 'needs',
      seq: 2,
    })
    assert.equal(closedCount, 2, 'inpage_seen push suppression also closes lingering stale OS notification')
    assert.equal(swAfterRestart.shown.length, 0, 'delayed needs(seq=2) does not show a new OS notification')
    assert.equal(posted.length, 0, 'delayed needs(seq=2) does not broadcast inpage-alert or inpage-alert-dismiss')
  }
}

// 5. Fix 6 regression: capsule anchor avoids ALL page header controls (search
//    inputs, filter selects, action buttons, running-session strip, right aside)
//    across Hosts, Keys, Recordings, Users, Audit, Settings, HostEdit, and
//    Agents/Terminal at 820, 1180, and 1440px widths.
{
  const { computeContentPageAnchor, computeTopRightAnchor } = anchorMod
  const rect = (top, left, width, height) => ({ top, left, right: left + width, bottom: top + height, width, height })
  const PILL_H = 34
  const PILL_GAP_TOP = 10
  const PILL_GAP_RIGHT = 12
  const PILL_W = 240

  const assertPillClears = (label, anchor, vw, controls) => {
    const pillTop = anchor.top + PILL_GAP_TOP
    const pillBottom = pillTop + PILL_H
    const pillRight = vw - anchor.right - PILL_GAP_RIGHT
    const pillLeft = pillRight - PILL_W
    assert.ok(pillLeft >= anchor.left, `${label}: pill stays within left bound (${pillLeft} >= ${anchor.left})`)
    assert.ok(pillRight <= vw, `${label}: pill stays within viewport right (${pillRight} <= ${vw})`)
    for (const c of controls) {
      const overlaps =
        pillLeft < c.right && pillRight > c.left && pillTop < c.bottom && pillBottom > c.top
      assert.equal(
        overlaps,
        false,
        `${label}: pill [${pillLeft},${pillTop},${pillRight},${pillBottom}] must not overlap control ${c.name} [${c.left},${c.top},${c.right},${c.bottom}]`,
      )
    }
  }

  for (const vw of [820, 1180, 1440]) {
    const railW = 52
    const contentW = vw - railW

    // Hosts desktop (.desk-bar + .desk-strip)
    if (vw >= 1180) {
      const contentR = rect(0, railW, contentW, 900)
      const deskBar = rect(0, railW, contentW, 48)
      const deskStrip = rect(48, railW, contentW, 44)
      const anchor = computeContentPageAnchor(contentR, [deskBar, deskStrip], vw)
      assert.equal(anchor.top, 92, `Hosts ${vw}px: sits below .desk-bar (48) and .desk-strip (92)`)
      assertPillClears(`Hosts ${vw}px`, anchor, vw, [
        { name: 'search-input', ...rect(8, vw - 310, 180, 32) },
        { name: 'add-host-btn', ...rect(8, vw - 118, 102, 32) },
        { name: 'running-strip', ...deskStrip },
      ])
    } else {
      // Hosts tablet 820px (.page-head at top + .page-tools far below running sessions)
      const contentR = rect(0, railW, contentW, 900)
      const pageHead = rect(20, railW + 24, contentW - 48, 44)
      const farTools = rect(420, railW + 24, contentW - 48, 40)
      const anchor = computeContentPageAnchor(contentR, [pageHead, farTools], vw)
      assert.equal(anchor.top, 64, 'Hosts 820px: clears .page-head without jumping down to distant .page-tools')
      assertPillClears('Hosts 820px', anchor, vw, [
        { name: 'add-host-btn', ...rect(24, vw - 140, 100, 36) },
      ])
    }

    // Keys / Admin Users / Admin Audit desktop (.desk-bar + optional open .desk-aside)
    if (vw >= 1180) {
      const contentR = rect(0, railW, contentW, 900)
      const deskBar = rect(0, railW, contentW, 48)
      const aside = rect(48, vw - 340, 340, 852)
      const anchor = computeContentPageAnchor(contentR, [deskBar], vw, aside)
      assert.equal(anchor.top, 48)
      assert.equal(anchor.right, 340, `Desk page with aside ${vw}px: stops left of .desk-aside`)
      assertPillClears(`Desk+Aside ${vw}px`, anchor, vw, [
        { name: 'desk-bar-actions', ...rect(8, vw - 400, 384, 32) },
        { name: 'desk-aside-close', ...rect(56, vw - 44, 32, 32) },
      ])
    } else {
      // Admin Users / Admin Audit / Recordings tablet 820px (.page-head + immediately adjacent .page-tools)
      const contentR = rect(0, railW, contentW, 900)
      const pageHead = rect(20, railW + 24, contentW - 48, 44)
      const pageTools = rect(72, railW + 24, contentW - 48, 44)
      const anchor = computeContentPageAnchor(contentR, [pageHead, pageTools], vw)
      assert.equal(anchor.top, 116, 'Admin/Recordings 820px: clears both .page-head and adjacent .page-tools')
      assertPillClears('Admin/Recordings 820px', anchor, vw, [
        { name: 'header-btn', ...rect(24, vw - 160, 120, 36) },
        { name: 'tools-filter', ...rect(76, vw - 220, 180, 36) },
      ])
    }

    // Settings desktop (.sm-shell.is-page > .sm-main + .sm-head) vs tablet (.page-head)
    if (vw >= 1180) {
      const smSideW = 240
      const smMain = rect(0, railW + smSideW, vw - railW - smSideW, 900)
      const smHead = rect(0, railW + smSideW, vw - railW - smSideW, 48)
      const anchor = computeContentPageAnchor(smMain, [smHead], vw)
      assert.equal(anchor.top, 48)
      assert.equal(anchor.left, railW + smSideW)
      assertPillClears(`Settings ${vw}px`, anchor, vw, [
        { name: 'sm-head', ...smHead },
      ])
    } else {
      const contentR = rect(0, railW, contentW, 900)
      const pageHead = rect(20, railW + 24, contentW - 48, 44)
      const anchor = computeContentPageAnchor(contentR, [pageHead], vw)
      assertPillClears('Settings 820px', anchor, vw, [{ name: 'page-head', ...pageHead }])
    }

    // Agents / Terminal (.convo-body / .term-body strictly below .term-bar)
    const termBar = rect(0, railW, contentW, 44)
    const convoBody = rect(44, railW + 220, contentW - 220, 856)
    const termAnchor = computeTopRightAnchor([convoBody], vw)
    assertPillClears(`Agents/Terminal ${vw}px`, termAnchor, vw, [{ name: 'term-bar', ...termBar }])
  }

  // Static check: measureMainContentAnchor inspects all desktop/tablet headers & asides.
  assert.ok(
    anchorSource.includes('.desk-bar') &&
      anchorSource.includes('.desk-strip') &&
      anchorSource.includes('.sm-shell.is-page > .sm-main') &&
      anchorSource.includes('.sm-head') &&
      anchorSource.includes('.page-tools') &&
      anchorSource.includes('.desk-aside'),
    'inPageAlertAnchor must measure .desk-bar, .desk-strip, .sm-head, .page-tools, and .desk-aside',
  )
}

// 6. Static contracts: unified pushAlert handler, seq-aware dismiss, cross-tab sync, and SW inpage_seen.
{
  assert.ok(
    inPageSource.includes("d.t === 'inpage-alert'") &&
      inPageSource.includes('const ack = pushAlert(d.alert)') &&
      inPageSource.includes('onPushInPageAlert((alert) => {\n      pushAlert(alert)\n    })'),
    'InPageAlerts must route both SW handoff and WS inpage_alert through the same pushAlert handler',
  )
  assert.ok(
    inPageSource.includes('dismissAlertQueueByTag(xs, tag, seq)') &&
      inPageSource.includes('dismissByTag(d.tag, seq)') &&
      inPageSource.includes('dismissByTag(tag, validSeq)') &&
      inPageSource.includes('dismissByTag(decision.dismissTag, decision.dismissSeq)'),
    'All dismiss paths in InPageAlerts must pass seq to dismissByTag',
  )
  assert.ok(
    inPageSource.includes('forwardSeenToSw(') &&
      inPageSource.includes('new BroadcastChannel(INPAGE_SYNC_CHANNEL)') &&
      inPageSource.includes('reconcileRemoteSeen(xs, msg.tag, msg.seq, false)'),
    'InPageAlerts must share seen (tag, seq) with Service Worker and reconcile concurrent duplicates on unfocused tabs',
  )
}

console.log('notify4 tests: ok')
