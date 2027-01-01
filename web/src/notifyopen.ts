import { modalShown } from './shown'
import { navigate } from './router'

// A notification tapped while a window already shows its page: the service
// worker brings that window to the front and passes the address on (it may
// ask for more, such as answering an agent: ?reply=<pane>). The address is
// the one place this is kept, as it survives what memory does not on the way
// (being sent to sign in, a reload, the page still starting): it is written
// there, and the page reads it from there. Listening starts as the app loads.

const listeners = new Set<() => void>()

// A page with terminal tabs takes an address of another terminal, or the
// agents page's, as a tab: the service worker asks before it opens a window
// for it. A page that says nothing of it (the hosts page, the agents page on
// a phone, settings) goes there within the app, unless a dialog is up; a
// terminal's or a watched session's page without a say keeps its
// connection, the sign-in page what is typed in it.
let tabTaker: ((url: URL) => boolean) | null = null
export function takeTabs(f: ((url: URL) => boolean) | null) {
  tabTaker = f
}
export type AgentsWindowProbeRank = 0 | 1 | 2 | 3
let agentsWindowProbe: ((url: URL) => { rank: AgentsWindowProbeRank }) | null = null
export function setAgentsWindowProbe(f: ((url: URL) => { rank: AgentsWindowProbeRank }) | null) {
  agentsWindowProbe = f
}
export function probeAgentsWindow(rawUrl: string): { rank: AgentsWindowProbeRank } {
  if (typeof location === 'undefined' || location.pathname === '/login' || modalShown()) {
    return { rank: 0 }
  }
  try {
    const u = new URL(rawUrl, location.origin)
    if (u.origin !== location.origin) return { rank: 0 }
    if (agentsWindowProbe) return agentsWindowProbe(u)
  } catch {
    return { rank: 0 }
  }
  return { rank: 0 }
}
export const agentsAddress = (u: URL) => u.pathname === '/agents' || u.pathname === '/inbox'
const takeElsewhere = (u: URL) => {
  if (/^\/(t|w)\//.test(location.pathname) || location.pathname === '/t' || location.pathname === '/login' || modalShown()) return false
  if (!agentsAddress(u) && !/^\/t\/[0-9a-f]+$/.test(u.pathname)) return false
  navigate(u.pathname + u.search)
  return true
}

export function isAnswerErrOnlyUrl(u: URL): boolean {
  if (!u.searchParams.has('answer_err')) return false
  for (const k of u.searchParams.keys()) {
    if (k !== 'answer_err') return false
  }
  return true
}

const answerErrListeners = new Set<(key: AlertAnswerErrorI18nKey) => void>()
let pendingAnswerErr: AlertAnswerErrorI18nKey | null = null

function emitAnswerErr(code: string | null | undefined) {
  const key = alertAnswerErrorKey(code)
  if (!key) return
  if (answerErrListeners.size > 0) {
    answerErrListeners.forEach((l) => l(key))
  } else {
    pendingAnswerErr = key
  }
}

export function onAlertAnswerError(f: (key: AlertAnswerErrorI18nKey) => void): () => void {
  answerErrListeners.add(f)
  if (pendingAnswerErr) {
    const key = pendingAnswerErr
    pendingAnswerErr = null
    f(key)
  }
  return () => {
    answerErrListeners.delete(f)
  }
}

export function handleServiceWorkerNotificationMessage(d: { t?: string; url?: string; code?: string } | null): 'answer_err' | 'open' | 'ignored' {
  if (d?.t === 'answer_err' && typeof d.code === 'string') {
    emitAnswerErr(d.code)
    return 'answer_err'
  }
  if (d?.t !== 'open' || typeof d.url !== 'string') return 'ignored'
  const u = new URL(d.url, location.origin)
  if (u.origin !== location.origin) return 'ignored'
  if (location.pathname === u.pathname) {
    // Error-only quick-approval fallback (e.g. /agents?answer_err=already_answered
    // with no session target): show the toast in place without clobbering the
    // currently open conversation URL or switching mobile chat back to the list.
    if (isAnswerErrOnlyUrl(u)) {
      emitAnswerErr(u.searchParams.get('answer_err'))
      return 'answer_err'
    }
    // (A dialog is up — a fork being filled in, say: the page is not taken
    // from under it, nor its address changed; it is told one is there, and
    // takes it when the person says so — see takeHeld. Review B18.)
    if (u.pathname === '/agents' && modalShown()) {
      held = u
      heldListeners.forEach((l) => l())
      return 'open'
    }
    // (Gone to one: an older one held is let go of — it is not to be gone back to.)
    if (held) (held = null), heldListeners.forEach((l) => l())
    history.replaceState(history.state, '', u.pathname + u.search)
  } else if (location.pathname === '/login') {
    // Sent to sign in first: where it returns to carries it.
    const q = new URLSearchParams(location.search)
    const next = q.get('next')
    if (!next || new URL(next, location.origin).pathname !== u.pathname) return 'ignored'
    q.set('next', u.pathname + u.search)
    history.replaceState(history.state, '', '/login?' + q.toString())
    return 'open'
  } else return 'ignored'
  listeners.forEach((l) => l())
  return 'open'
}

if (typeof navigator !== 'undefined' && 'serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('message', (e: MessageEvent) => {
    const d = e.data as { t?: string; url?: string; code?: string } | null
    if (d?.t === 'probe-agent' && typeof d.url === 'string') {
      e.ports[0]?.postMessage(probeAgentsWindow(d.url))
      return
    }
    if (d?.t === 'tab' && typeof d.url === 'string') {
      const u = new URL(d.url, location.origin)
      if (u.origin === location.origin && isAnswerErrOnlyUrl(u) && location.pathname === u.pathname) {
        emitAnswerErr(u.searchParams.get('answer_err'))
        e.ports[0]?.postMessage(true)
        return
      }
      e.ports[0]?.postMessage(u.origin === location.origin && !!(tabTaker ?? takeElsewhere)(u))
      return
    }
    handleServiceWorkerNotificationMessage(d)
  })
}

// A request held back while a dialog was up (see above): the latest only.
let held: URL | null = null
const heldListeners = new Set<() => void>()
export const heldOpen = () => held
// onHeldOpen calls f when one is held, or let go of (taken or dropped).
export function onHeldOpen(f: () => void): () => void {
  heldListeners.add(f)
  return () => {
    heldListeners.delete(f)
  }
}
// takeHeld does what was held: its address written, the page told. drop:
// let go of without.
export function takeHeld(drop = false) {
  const u = held
  held = null
  heldListeners.forEach((l) => l())
  if (!u || drop || location.pathname !== u.pathname) return
  history.replaceState(history.state, '', u.pathname + u.search)
  listeners.forEach((l) => l())
}

// openAlertDestination opens a same-origin Corral alert URL in-app (reusing
// TerminalTabs' tab taker when mounted so open terminals are not disturbed).
export function openAlertDestination(rawUrl: string) {
  let u: URL
  try {
    u = new URL(rawUrl, location.origin)
  } catch {
    return
  }
  if (u.origin !== location.origin) return
  if (tabTaker && tabTaker(u)) return
  navigate(u.pathname + u.search)
}

// onOpenRequest calls f when such a request has been written into the
// address of the page the window shows.
export function onOpenRequest(f: () => void): () => void {
  listeners.add(f)
  return () => {
    listeners.delete(f)
  }
}

export type AlertAnswerErrorI18nKey =
  | 'push.answerErr.gone'
  | 'push.answerErr.alreadyAnswered'
  | 'push.answerErr.sessionEnded'
  | 'push.answerErr.reconnecting'
  | 'push.answerErr.changed'
  | 'push.answerErr.unauthorized'
  | 'push.answerErr.failed'

export function alertAnswerErrorKey(code: string | null | undefined): AlertAnswerErrorI18nKey | null {
  if (!code) return null
  switch (code) {
    case 'already_answered':
      return 'push.answerErr.alreadyAnswered'
    case 'alert_gone':
    case 'already_resolved':
      return 'push.answerErr.gone'
    case 'session_ended':
      return 'push.answerErr.sessionEnded'
    case 'session_reconnecting':
      return 'push.answerErr.reconnecting'
    case 'menu_changed':
    case 'changed':
    case 'screen_changed':
    case 'prompt_changed':
    case 'prompt_content_mismatch':
    case 'instance_changed':
    case 'state_changed':
      return 'push.answerErr.changed'
    case 'unauthenticated':
    case 'unauthorized':
      return 'push.answerErr.unauthorized'
    default:
      return 'push.answerErr.failed'
  }
}

// Reads and removes ?answer_err=<code> added by the service worker when a
// notification quick-approval action failed, returning the matching i18n key.
export function consumeAlertAnswerError(): AlertAnswerErrorI18nKey | null {
  if (pendingAnswerErr) {
    const k = pendingAnswerErr
    pendingAnswerErr = null
    return k
  }
  if (typeof location === 'undefined') return null
  const q = new URLSearchParams(location.search)
  const code = q.get('answer_err')
  if (!code) return null
  q.delete('answer_err')
  const qs = q.toString()
  history.replaceState(history.state, '', location.pathname + (qs ? `?${qs}` : '') + location.hash)
  return alertAnswerErrorKey(code)
}
