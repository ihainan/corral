// Minimal service worker: makes the app installable and keeps the shell
// available offline. API calls and sockets always go to the network.
const SHELL = 'corral-shell-v2'
// The language picked in the app (written there, see i18n.ts); kept across
// shell versions.
const PREFS = 'corral-prefs'
// The newest alert shown for each tag: one that arrives late (pushes can
// overtake each other) does not take its place.
const ALERTS = 'corral-alerts'
const ALERTS_KEPT = 200

self.addEventListener('install', (e) => {
  e.waitUntil(caches.open(SHELL).then((c) => c.addAll(['/'])).then(() => self.skipWaiting()))
})

self.addEventListener('activate', (e) => {
  e.waitUntil(
    caches.keys().then((keys) => Promise.all(keys.filter((k) => k !== SHELL && k !== PREFS && k !== ALERTS).map((k) => caches.delete(k)))).then(() => self.clients.claim()),
  )
})

self.addEventListener('fetch', (e) => {
  const url = new URL(e.request.url)
  if (e.request.method !== 'GET' || url.origin !== location.origin || url.pathname.startsWith('/api/')) return
  if (url.pathname.startsWith('/assets/')) {
    // Hashed file names never change: cache first. Refuse to serve or store
    // HTML fallback responses under /assets/ so missing chunks after a deploy
    // never poison the asset cache.
    e.respondWith(
      caches.open(SHELL).then(async (c) => {
        const hit = await c.match(e.request)
        if (hit && !(hit.headers.get('content-type') || '').toLowerCase().includes('text/html')) return hit
        if (hit) void c.delete(e.request)
        const res = await fetch(e.request)
        const ct = (res.headers.get('content-type') || '').toLowerCase()
        if (res.ok && !ct.includes('text/html')) c.put(e.request, res.clone())
        return res
      }),
    )
    return
  }
  if (e.request.mode === 'navigate') {
    // Network first so deploys show up immediately; the cached shell is the fallback.
    e.respondWith(
      fetch(e.request)
        .then((res) => {
          const copy = res.clone()
          caches.open(SHELL).then((c) => c.put('/', copy))
          return res
        })
        .catch(() => caches.match('/')),
    )
  }
})

// The language to show alerts in: the one picked in the app, else the device's.
async function chinese() {
  try {
    const r = await (await caches.open(PREFS)).match('/lang')
    if (r) return (await r.text()).startsWith('zh')
  } catch {
    /* fall back to the device language */
  }
  return (self.navigator.language || '').toLowerCase().startsWith('zh')
}

// Push: "an agent needs you" and similar alerts from the gateway, in both
// languages, one at a time in the order they came.
let pushes = Promise.resolve()
self.addEventListener('push', (e) => {
  let n = {}
  try {
    n = e.data ? e.data.json() : {}
  } catch {
    n = { title: 'Corral', body: e.data ? e.data.text() : '' }
  }
  const run = pushes.then(() => showAlert(n))
  pushes = run.catch(() => {})
  e.waitUntil(run)
})

// newest keeps the newest alert of a tag and returns what to show: this one,
// or (an older one, arriving late) the newer one again, quietly and without
// buttons; a push must show something. Kept in memory and in Cache Storage
// (the worker may be stopped between pushes), only what showing it again
// needs, for a day; the page clears it when the account changes.
const seen = new Map() // tag → the newest alert, while this worker runs (oldest first)
const KEEP_MS = 24 * 60 * 60 * 1000
// Numbers from before they were in microseconds (nanoseconds) are scaled.
const micro = (seq) => (seq > 1e17 ? Math.floor(seq / 1000) : seq)
async function newest(pushed) {
  if (!pushed.tag || typeof pushed.seq !== 'number') return pushed
  const n = { ...pushed, seq: micro(pushed.seq) }
  const targets = Array.isArray(n.targets) ? n.targets.filter((x) => typeof x === 'string' && x) : undefined
  const keep = {
    title: n.title,
    title_zh: n.title_zh,
    body: n.body,
    body_zh: n.body_zh,
    tag: n.tag,
    url: n.url,
    ...(n.host ? { host: String(n.host) } : {}),
    targets,
    seq: n.seq,
    replace: !!n.replace,
    kind: n.kind || '',
    at: Date.now(),
  }
  for (const [tag, v] of seen) if (Date.now() - v.at > KEEP_MS) seen.delete(tag)
  let prev = seen.get(n.tag)
  let superseded = false
  try {
    const c = await caches.open(ALERTS)
    const key = '/tag/' + encodeURIComponent(n.tag)
    const r = await c.match(key)
    const stored = r ? await r.json() : null
    if (stored && typeof stored.seq === 'number' && Date.now() - (stored.at || 0) < KEEP_MS && (!prev || micro(stored.seq) > prev.seq)) prev = { ...stored, seq: micro(stored.seq) }
    superseded = !!(prev && (prev.seq > n.seq || ((prev.dismissed || prev.seenInPage) && prev.seq >= n.seq)))
    if (!superseded) {
      await c.put(key, new Response(JSON.stringify(keep)))
      const keys = (await c.keys()).filter((k) => new URL(k.url, location.origin).pathname.startsWith('/tag/'))
      for (const k of keys.slice(0, Math.max(0, keys.length - ALERTS_KEPT))) await c.delete(k)
    }
  } catch {
    superseded = !!(prev && (prev.seq > n.seq || ((prev.dismissed || prev.seenInPage) && prev.seq >= n.seq)))
  }
  if (superseded) return { ...prev, quiet: true, stale: true }
  seen.delete(n.tag)
  seen.set(n.tag, keep)
  if (seen.size > ALERTS_KEPT) seen.delete(seen.keys().next().value)
  return n
}

// The page says which account is signed in (null: none), forwards a
// server-side alert_dismiss ({t:'alert_dismiss', tag, seq}) when a replacement
// push was skipped for this focused browser, or records an in-page alert
// ({t:'inpage_seen', tag, seq}) already displayed over WS so a later push for
// the same (tag, seq) is suppressed even after switching tabs. All run in the
// same serialized queue as pushes so ordering is preserved.
self.addEventListener('message', (e) => {
  const d = e.data
  if (!d) return
  if (d.t === 'account' && (d.id === null || typeof d.id === 'number')) {
    const run = pushes.then(() => setAccount(d.id))
    pushes = run.catch(() => {})
    e.waitUntil?.(run)
  } else if (d.t === 'alert_dismiss' && typeof d.tag === 'string' && d.tag && typeof d.seq === 'number') {
    const run = pushes.then(() => recordDismiss(d.tag, d.seq))
    pushes = run.catch(() => {})
    e.waitUntil?.(run)
  } else if (d.t === 'inpage_seen' && typeof d.tag === 'string' && d.tag && typeof d.seq === 'number') {
    const run = pushes.then(() => recordInPageSeen(d.tag, d.seq))
    pushes = run.catch(() => {})
    e.waitUntil?.(run)
  }
})

async function closeExistingNotifications(tag) {
  if (!tag) return
  try {
    if (typeof self.registration.getNotifications === 'function') {
      const existing = await self.registration.getNotifications({ tag })
      for (const item of existing) {
        try {
          item.close()
        } catch {
          /* ignore */
        }
      }
    }
  } catch {
    /* ignore */
  }
}

// recordInPageSeen marks (tag, rawSeq) as already displayed/covered in a
// focused tab of this browser (in memory + Cache Storage) so a matching or
// older push arriving later — even after switching tabs — is suppressed
// without forwarding or showing an OS banner, and closes any stale OS
// notification still shown for the same tag.
async function recordInPageSeen(tag, rawSeq) {
  if (!tag || typeof rawSeq !== 'number') return
  const seq = micro(rawSeq)
  const keep = {
    title: '',
    title_zh: '',
    body: '',
    body_zh: '',
    tag,
    url: '',
    seq,
    replace: false,
    kind: '',
    seenInPage: true,
    at: Date.now(),
  }
  for (const [t, v] of seen) if (Date.now() - v.at > KEEP_MS) seen.delete(t)
  let prev = seen.get(tag)
  try {
    const c = await caches.open(ALERTS)
    const key = '/tag/' + encodeURIComponent(tag)
    const r = await c.match(key)
    const stored = r ? await r.json() : null
    if (stored && typeof stored.seq === 'number' && Date.now() - (stored.at || 0) < KEEP_MS && (!prev || micro(stored.seq) > prev.seq)) {
      prev = { ...stored, seq: micro(stored.seq) }
    }
    if (prev && (prev.seq > seq || (prev.dismissed && prev.seq >= seq))) return
    await c.put(key, new Response(JSON.stringify(keep)))
    const keys = (await c.keys()).filter((k) => new URL(k.url, location.origin).pathname.startsWith('/tag/'))
    for (const k of keys.slice(0, Math.max(0, keys.length - ALERTS_KEPT))) await c.delete(k)
  } catch {
    if (prev && (prev.seq > seq || (prev.dismissed && prev.seq >= seq))) return
  }
  seen.delete(tag)
  seen.set(tag, keep)
  if (seen.size > ALERTS_KEPT) seen.delete(seen.keys().next().value)
  await closeExistingNotifications(tag)
}

// recordDismiss marks tag as handled up to rawSeq in both in-memory seen and
// Cache Storage (identical to receiving a replacement push), so any delayed
// older push with seq < rawSeq arriving later is ignored.
async function recordDismiss(tag, rawSeq) {
  if (!tag || typeof rawSeq !== 'number') return
  const seq = micro(rawSeq)
  const keep = {
    title: '',
    title_zh: '',
    body: '',
    body_zh: '',
    tag,
    url: '',
    seq,
    replace: true,
    kind: 'handled',
    dismissed: true,
    at: Date.now(),
  }
  for (const [t, v] of seen) if (Date.now() - v.at > KEEP_MS) seen.delete(t)
  let prev = seen.get(tag)
  try {
    const c = await caches.open(ALERTS)
    const key = '/tag/' + encodeURIComponent(tag)
    const r = await c.match(key)
    const stored = r ? await r.json() : null
    if (stored && typeof stored.seq === 'number' && Date.now() - (stored.at || 0) < KEEP_MS && (!prev || micro(stored.seq) > prev.seq)) {
      prev = { ...stored, seq: micro(stored.seq) }
    }
    if (prev && prev.seq > seq) return
    await c.put(key, new Response(JSON.stringify(keep)))
    const keys = (await c.keys()).filter((k) => new URL(k.url, location.origin).pathname.startsWith('/tag/'))
    for (const k of keys.slice(0, Math.max(0, keys.length - ALERTS_KEPT))) await c.delete(k)
  } catch {
    if (prev && prev.seq > seq) return
  }
  seen.delete(tag)
  seen.set(tag, keep)
  if (seen.size > ALERTS_KEPT) seen.delete(seen.keys().next().value)
  await closeExistingNotifications(tag)
}

async function setAccount(id) {
  const me = id === null ? '' : String(id)
  let owner = null
  try {
    const r = await (await caches.open(ALERTS)).match('/owner')
    owner = r ? await r.text() : null
  } catch {
    /* unknown: as for another account */
  }
  if (owner !== null && owner === me) return
  seen.clear()
  try {
    await caches.delete(ALERTS)
    if (me) await (await caches.open(ALERTS)).put('/owner', new Response(me))
  } catch {
    /* the memory went; storage stays unwritable */
  }
}

// "At the computer" in-page handoff does NOT apply on phones: phones always
// receive OS notifications even if a Corral page happens to be focused.
// Tablets (iPad / Android tablets without "Mobile") and desktop browsers are
// eligible to display alerts in-page when a Corral window is focused.
function isPhoneDevice(nav) {
  if (!nav) return false
  if (nav.userAgentData && typeof nav.userAgentData.mobile === 'boolean') {
    return nav.userAgentData.mobile
  }
  const ua = String(nav.userAgent || '')
  return /iPhone|iPod|Android.*Mobile|Windows Phone|Mobile Safari/i.test(ua) && !/iPad/i.test(ua)
}

// Web Push subscriptions require userVisibleOnly: true.
// - Chromium desktop/tablet exempts a push when a window client of this origin
//   is focused and visible (no forced background-update banner).
// - Safari (WebKit) and Firefox strictly require showNotification() on every
//   push even when focused (Safari revokes permission after 3 silent pushes).
//   On those browsers we still hand off to the focused page and also show a
//   silent fallback notification so the subscription stays valid.
function requiresSystemNotificationWhenFocused(nav) {
  const ua = String((nav && nav.userAgent) || '')
  if (!ua) return false
  if (/Firefox\//i.test(ua)) return true
  if (/Safari\//i.test(ua) && !/Chrome\/|Chromium\/|Edg\/|OPR\/|CriOS\//i.test(ua)) return true
  return false
}

function isDoneOrQuietAlert(n) {
  const k = (n && n.kind ? String(n.kind) : '').toLowerCase()
  return k === 'done' || k === 'handled' || k === 'session_ended' || !!(n && n.quiet)
}

async function showSilentAndClose(title, body, tag, url) {
  const effectiveTag = tag || `corral-silent-${Date.now()}`
  await self.registration.showNotification(title, {
    body,
    tag: effectiveTag,
    renotify: false,
    silent: true,
    icon: '/icons/icon-192.png?v=4',
    badge: '/icons/icon-192.png?v=4',
    actions: [],
    data: { url, answer: null },
  })
  try {
    if (typeof self.registration.getNotifications === 'function') {
      const shown = await self.registration.getNotifications({ tag: effectiveTag })
      for (const item of shown) {
        try {
          item.close()
        } catch {
          /* ignore */
        }
      }
    }
  } catch {
    /* ignore */
  }
}

function isEligibleFocusedClient(c) {
  if (!c || !c.focused) return false
  if (c.visibilityState && c.visibilityState !== 'visible') return false
  try {
    const p = new URL(c.url, self.location.origin).pathname
    if (p === '/login' || p === '/setup' || p.startsWith('/invite/') || p.startsWith('/w/')) return false
  } catch {
    /* allow relative or mock client URLs */
  }
  return true
}

const INPAGE_HANDOFF_MS = 1000
const INPAGE_DEADLINE_MS = 800

// Send an in-page alert to a focused client with a deadline and wait for an
// explicit ack over MessageChannel. If the page's main thread is busy past
// deadline (800ms), the page drops the message without showing a card or
// acking, and sw.js falls back to showNotification at 1000ms — preventing
// duplicate notifications.
function handoffToPage(client, alert) {
  if (typeof MessageChannel !== 'function') return Promise.resolve(false)
  return new Promise((resolve) => {
    let settled = false
    const finish = (ok) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      resolve(ok)
    }
    const ch = new MessageChannel()
    const timer = setTimeout(() => finish(false), INPAGE_HANDOFF_MS)
    const deadline = Date.now() + INPAGE_DEADLINE_MS
    ch.port1.onmessage = (e) => finish(e.data === true)
    try {
      client.postMessage({ t: 'inpage-alert', alert, deadline }, [ch.port2])
    } catch {
      finish(false)
    }
  })
}

async function showAlert(pushed) {
  const n = await newest(pushed)
  const zh = await chinese()
  const title = (zh && n.title_zh) || n.title || 'Corral'
  const body = (zh && n.body_zh) || n.body || ''
  const url = n.url || '/'
  const tag = n.tag || ''
  const host = typeof n.host === 'string' ? n.host.trim() : ''
  const notificationData = { url, answer: null, ...(host ? { host } : {}) }
  // Quick-approve action buttons on push notifications are intentionally
  // omitted so users always review the full approval card before acting.
  const actions = []

  let list = []
  try {
    list = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
  } catch {
    list = []
  }

  // A push suppressed by a page-recorded alert_dismiss (seq <= dismissedSeq)
  // only drops the delayed push itself (closing any stale OS notification); it
  // MUST NOT broadcast inpage-alert-dismiss back to pages, which could delete
  // a valid pill on the page (such as an active done or newer needs alert).
  if (n.dismissed) {
    await closeExistingNotifications(tag)
    if (requiresSystemNotificationWhenFocused(self.navigator)) {
      return showSilentAndClose(title, '', tag, url)
    }
    return
  }

  // A push whose (tag, seq) was already displayed/covered in a focused tab of
  // this browser (recorded via inpage_seen): close any stale OS notification
  // for this tag and suppress directly without forwarding to another tab or
  // showing a duplicate OS notification.
  if (n.seenInPage) {
    await closeExistingNotifications(tag)
    if (requiresSystemNotificationWhenFocused(self.navigator)) {
      return showSilentAndClose(title, '', tag, url)
    }
    return
  }

  // A replacement alert ("Handled" / "Session ended") — or a late older push
  // superseded by a cached replacement push — dismisses any matching in-page
  // alert and never recreates a pill. Upgraded "failed" and "done" alerts
  // (replace: true, kind: 'failed' | 'done') still hand off to the focused
  // page so the pill updates in-place (deduplicated with WS by (tag, seq)).
  const isDismissReplace = !!n.replace && n.kind !== 'failed' && n.kind !== 'done'
  if (isDismissReplace && tag) {
    for (const c of list) {
      try {
        c.postMessage({ t: 'inpage-alert-dismiss', tag, seq: typeof n.seq === 'number' ? n.seq : undefined })
      } catch {
        /* ignore closed client */
      }
    }
    if (!isPhoneDevice(self.navigator) && list.some(isEligibleFocusedClient)) {
      let existing = []
      try {
        if (typeof self.registration.getNotifications === 'function') {
          existing = await self.registration.getNotifications({ tag })
        }
      } catch {
        existing = []
      }
      // No OS notification was shown for this tag (it was handled in-page):
      // skip showing a redundant "Handled" OS notification (or silent+close
      // on Safari/Firefox where userVisibleOnly requires showNotification).
      if (!existing.length) {
        if (requiresSystemNotificationWhenFocused(self.navigator)) {
          return showSilentAndClose(title, body, tag, url)
        }
        return
      }
    }
  }

  // Late older push superseded by a newer non-dismiss alert: never recreate a
  // pill in-page; on focused Chromium without an existing OS notification, skip.
  if (n.stale && !isDismissReplace) {
    if (!isPhoneDevice(self.navigator) && list.some(isEligibleFocusedClient) && !requiresSystemNotificationWhenFocused(self.navigator)) {
      let existing = []
      try {
        if (tag && typeof self.registration.getNotifications === 'function') {
          existing = await self.registration.getNotifications({ tag })
        }
      } catch {
        existing = []
      }
      if (!existing.length) return
    }
  }

  // User at computer (non-phone device with a focused visible Corral window):
  // hand off to the focused page and require an explicit MessageChannel ack
  // before suppressing/silencing the OS notification.
  if (!isDismissReplace && !n.stale && !isPhoneDevice(self.navigator)) {
    const focusedClients = list.filter(isEligibleFocusedClient)
    const targets = Array.isArray(n.targets) ? n.targets.filter((x) => typeof x === 'string' && x) : undefined
    const seq = typeof n.seq === 'number' ? n.seq : undefined
    const handoffAlert = { title, body, url, targets, tag, seq, quiet: !!n.quiet, kind: n.kind || '', replace: !!n.replace }
    const detail = (zh && n.detail_zh) || n.detail || ''
    const agent = (zh && n.agent_zh) || n.agent || ''
    const parent = (zh && n.parent_zh) || n.parent || ''
    if (n.host) handoffAlert.host = n.host
    if (agent) handoffAlert.agent = agent
    if (parent) handoffAlert.parent = parent
    if (detail) handoffAlert.detail = detail
    if (typeof n.at === 'number' && Number.isFinite(n.at) && n.at > 0) handoffAlert.at = n.at
    let handedOff = false
    for (const focused of focusedClients) {
      if (await handoffToPage(focused, handoffAlert)) {
        handedOff = true
        break
      }
    }
    if (handedOff) {
      if (!requiresSystemNotificationWhenFocused(self.navigator)) {
        return
      }
      // Safari/Firefox strictly enforce userVisibleOnly on every push. For an
      // in-flight completion/quiet alert (race before server saw focus), satisfy
      // userVisibleOnly with silent: true and close immediately.
      if (isDoneOrQuietAlert(n)) {
        return showSilentAndClose(title, body, tag, url)
      }
      // For needs/failed alerts, downgrade to a single silent notification
      // without renotify/sound.
      return self.registration.showNotification(title, {
        body,
        tag: tag || undefined,
        renotify: false,
        silent: true,
        icon: '/icons/icon-192.png?v=4',
        badge: '/icons/icon-192.png?v=4',
        actions: [],
        data: notificationData,
      })
    }
  }

  return self.registration.showNotification(title, {
    body,
    tag: tag || undefined,
    // A quiet one (an agent that stopped waiting) replaces without a sound.
    renotify: !!tag && !n.quiet,
    silent: !!n.quiet,
    icon: '/icons/icon-192.png?v=4',
    badge: '/icons/icon-192.png?v=4',
    actions,
    data: notificationData,
  })
}

self.addEventListener('notificationclick', (e) => {
  e.notification.close()
  const data = e.notification.data || {}
  const url = new URL(data.url || '/', self.location.origin)
  if (url.origin !== self.location.origin) return
  if (url.pathname === '/agents' && !url.search) {
    const tag = e.notification && typeof e.notification.tag === 'string' ? e.notification.tag.trim() : ''
    if (tag) {
      url.searchParams.set('group', 'needs')
      url.searchParams.set('alert_tag', tag)
      const title = e.notification && typeof e.notification.title === 'string' ? e.notification.title.trim() : ''
      if (title) {
        url.searchParams.set('alert_title', Array.from(title).slice(0, 80).join(''))
      }
      const host = typeof data.host === 'string' ? data.host.trim() : ''
      if (host) {
        url.searchParams.set('alert_host', Array.from(host).slice(0, 80).join(''))
      }
    }
  }
  // Any tap (including legacy action buttons on notifications shown before
  // quick-reply removal) safely degrades to opening the approval card without
  // submitting an answer.
  e.waitUntil(openPage(url))
})

// Probe an /agents window to rank how well it matches a notification target:
// 3 = visible active/split pane, 2 = background tab, 1 = ready /agents window, 0 = login/modal/unready.
function probeAgentClient(c, href) {
  if (typeof MessageChannel !== 'function') return Promise.resolve(0)
  return new Promise((resolve) => {
    let settled = false
    const ch = new MessageChannel()
    const finish = (rank) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      try {
        ch.port1.close()
      } catch {
        /* ignore */
      }
      resolve(typeof rank === 'number' ? rank : 0)
    }
    const timer = setTimeout(() => finish(0), 220)
    ch.port1.onmessage = (e) => finish(e.data && typeof e.data.rank === 'number' ? e.data.rank : 0)
    try {
      c.postMessage({ t: 'probe-agent', url: href }, [ch.port2])
    } catch {
      finish(0)
    }
  })
}

// openPage shows an address of Corral in a window: one showing it already,
// one with terminal tabs, one elsewhere in Corral, or a new one.
function openPage(url) {
  return (
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(async (list) => {
      const path = (c) => new URL(c.url).pathname
      // A window already showing it comes to the front as it is.
      const sameList = list.filter((c) => path(c) === url.pathname)
      if (sameList.length) {
        let same = sameList[0]
        if (sameList.length > 1 && url.pathname === '/agents') {
          const ranks = await Promise.all(sameList.map((c) => probeAgentClient(c, url.href)))
          let bestRank = ranks[0]
          for (let i = 1; i < ranks.length; i++) {
            if (ranks[i] > bestRank) {
              bestRank = ranks[i]
              same = sameList[i]
            }
          }
        }
        const answerErr = url.searchParams.get('answer_err')
        const onlyAnswerErr = !!answerErr && [...url.searchParams.keys()].every((k) => k === 'answer_err')
        if (onlyAnswerErr) {
          // Quick-approval error without a target session: only toast in place so
          // a conversation currently open on mobile is never switched back to the list.
          same.postMessage({ t: 'answer_err', code: answerErr })
        } else if (url.search) {
          // What the address asks for (answering an agent) is passed on.
          same.postMessage({ t: 'open', url: url.href })
        }
        return same.focus()
      }
      // Else a window takes it in place, within the app (asked, as only the
      // page knows whether it can): one with terminals or the agents page
      // first, then any other. Nothing is loaded again, no terminal's
      // connection ends (tabs: it shows as one of them).
      // (A watched session's page is not asked: it keeps its connection.)
      // (The terminals' page itself, /t, is one too: the same frame, 11-24.)
      const app = (c) => path(c).startsWith('/t/') || path(c) === '/t' || path(c) === '/agents'
      const asked = list.filter((c) => !path(c).startsWith('/w/'))
      return firstAccepting([...asked.filter(app), ...asked.filter((c) => !app(c))], url.href).then(({ taker, declined }) => {
        if (taker) return taker.focus()
        // Else a window that is not on a terminal or watched session's page,
        // and did not say no (a dialog up, terminals in its tabs: all would
        // be lost), goes there: one whose page did not answer at all (not
        // started yet, say).
        const free = list.find((c) => 'navigate' in c && !path(c).startsWith('/t/') && path(c) !== '/t' && !path(c).startsWith('/w/') && !declined.has(c))
        if (free) return free.focus().then(() => free.navigate(url.href))
        return self.clients.openWindow(url.href)
      })
    })
  )
}

// The first of these windows that takes the address as a tab, or null. Each
// is asked in turn and given a moment to answer.
async function firstAccepting(clients, href) {
  const declined = new Set() // (those that answered no)
  for (const c of clients) {
    const said = await new Promise((resolve) => {
      const ch = new MessageChannel()
      const timer = setTimeout(() => resolve(undefined), 500)
      ch.port1.onmessage = (e) => {
        clearTimeout(timer)
        resolve(e.data === true)
      }
      c.postMessage({ t: 'tab', url: href }, [ch.port2])
    })
    if (said === true) return { taker: c, declined }
    if (said === false) declined.add(c)
  }
  return { taker: null, declined }
}
