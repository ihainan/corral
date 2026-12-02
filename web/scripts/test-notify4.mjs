import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

function loadTS(relPath) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const pushMod = await loadTS('../src/terminal/pushEventsLogic.ts')
const logicMod = await loadTS('../src/components/inPageAlertsLogic.ts')
const inPageSource = readFileSync(
  fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)),
  'utf8',
)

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
      if (dec.action === 'dismiss' && dec.dismissTag) {
        queue = dismissAlertQueueByTag(queue, dec.dismissTag)
        return dec.ack
      }
      if (dec.action === 'show' && dec.item) {
        queue = pushAlertQueue(queue, { id: nextId++, ...dec.item })
      }
      return dec.ack
    }

    const onAlertDismiss = (tag, seq, now = 1_000_000) => {
      if (typeof seq === 'number') dismissed.record(tag, seq, now)
      queue = dismissAlertQueueByTag(queue, tag)
    }

    return {
      pushAlert,
      onAlertDismiss,
      dismissId: (id) => {
        queue = dismissAlertQueueItem(queue, id)
      },
      getQueue: () => queue,
      swDismisses,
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
    assert.deepEqual(pageOther.swDismisses, [{ tag: 'herdr-s1-p2', seq: 12000 }])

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
}

// 3. Static contract: InPageAlerts routes BOTH SW inpage-alert and WS inpage_alert through pushAlert.
{
  assert.ok(
    inPageSource.includes("d.t === 'inpage-alert'") &&
      inPageSource.includes('const ack = pushAlert(d.alert)') &&
      inPageSource.includes('onPushInPageAlert((alert) => {\n      pushAlert(alert)\n    })'),
    'InPageAlerts must route both SW handoff and WS inpage_alert through the same pushAlert handler',
  )
}

console.log('notify4 tests: ok')
