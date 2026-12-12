import { api } from './api'
import { local } from './storage'

export type PushState = 'unsupported' | 'needs-home-screen' | 'denied' | 'off' | 'on'

export const PUSH_SUBSCRIPTION_CHANGE_EVENT = 'corral:push-subscription-change'

function notifyPushSubChange() {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new Event(PUSH_SUBSCRIPTION_CHANGE_EVENT))
  }
}

// currentPushEndpoint returns this browser's active Web Push subscription
// endpoint URL (or '' if push is not subscribed on this device).
export async function currentPushEndpoint(): Promise<string> {
  if (
    typeof navigator === 'undefined' ||
    !('serviceWorker' in navigator) ||
    typeof window === 'undefined' ||
    !('PushManager' in window)
  ) {
    return ''
  }
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    return sub?.endpoint ?? ''
  } catch {
    return ''
  }
}

// pushEndpointHash returns the lowercase SHA-256 hex digest of this browser's
// active Web Push subscription endpoint (or '' if push is not subscribed).
export async function pushEndpointHash(): Promise<string> {
  if (!globalThis.crypto?.subtle) {
    return ''
  }
  try {
    const endpoint = await currentPushEndpoint()
    if (!endpoint) return ''
    const buf = await globalThis.crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint))
    const bytes = new Uint8Array(buf)
    let hex = ''
    for (let i = 0; i < bytes.length; i++) hex += bytes[i].toString(16).padStart(2, '0')
    return hex
  } catch {
    return ''
  }
}

const isIOS = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)
const standalone = window.matchMedia('(display-mode: standalone)').matches || (navigator as any).standalone === true

export async function pushState(): Promise<PushState> {
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
    return isIOS && !standalone ? 'needs-home-screen' : 'unsupported'
  }
  if (Notification.permission === 'denied') return 'denied'
  const reg = await navigator.serviceWorker.getRegistration()
  const sub = await reg?.pushManager.getSubscription()
  return sub ? 'on' : 'off'
}

function keyBytes(b64: string): Uint8Array {
  const pad = '='.repeat((4 - (b64.length % 4)) % 4)
  const raw = atob((b64 + pad).replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(raw, (c) => c.charCodeAt(0))
}

// enablePush must be called from a tap: iOS only asks for permission then.
// The fields the gateway keeps (toJSON() also has expirationTime, which
// older gateways refused).
function subBody(sub: PushSubscription) {
  const j = sub.toJSON()
  return { endpoint: j.endpoint, keys: { p256dh: j.keys?.p256dh, auth: j.keys?.auth } }
}

export async function enablePush(publicKey: string): Promise<PushState> {
  const perm = await Notification.requestPermission()
  if (perm !== 'granted') return perm === 'denied' ? 'denied' : 'off'
  const reg = (await navigator.serviceWorker.getRegistration()) ?? (await navigator.serviceWorker.register('/sw.js'))
  await navigator.serviceWorker.ready
  const existing = await reg.pushManager.getSubscription()
  const sub = existing ?? (await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(publicKey) as BufferSource }))
  try {
    await api('POST', '/api/push/subscriptions', subBody(sub))
  } catch (e) {
    // A subscription the server does not know about would read as "on" here
    // while no alert ever arrives, so drop the one we just made.
    if (!existing) await sub.unsubscribe().catch(() => {})
    throw e
  }
  notifyPushSubChange()
  return 'on'
}

// syncPush registers this device's existing subscription to whoever is
// signed in now. The server keys subscriptions by endpoint, so after an
// account switch this moves the device to the new account. Returns false when
// the server did not take it.
export async function syncPush(): Promise<boolean> {
  if (!('serviceWorker' in navigator) || !('PushManager' in window)) return true
  try {
    const reg = await navigator.serviceWorker.getRegistration()
    const sub = await reg?.pushManager.getSubscription()
    if (!sub) return true
    await api('POST', '/api/push/subscriptions', subBody(sub))
    notifyPushSubChange()
    return true
  } catch {
    return false
  }
}

export async function disablePush(): Promise<void> {
  const reg = await navigator.serviceWorker.getRegistration()
  const sub = await reg?.pushManager.getSubscription()
  if (!sub) return
  await api('DELETE', '/api/push/subscriptions', { endpoint: sub.endpoint }).catch(() => {})
  await sub.unsubscribe()
  notifyPushSubChange()
}

export type PushOfferKind = 'none' | 'enable' | 'needs-home-screen'

export function decidePushOfferKind(opts: {
  state: PushState
  notificationPermission?: NotificationPermission | null
  serverEnabled: boolean
  hasPublicKey: boolean
}): PushOfferKind {
  if (!opts.serverEnabled) return 'none'
  if (opts.state === 'needs-home-screen') return 'needs-home-screen'
  if (opts.state === 'off' && opts.notificationPermission === 'default' && opts.hasPublicKey) return 'enable'
  return 'none'
}

// offerAlerts asks, now and then, whether this device should get alerts:
// when an agent is first seen here (or first waits for you on the agents page)
// and the browser has not been asked yet (permission neither granted nor refused),
// or when iOS Safari needs the app added to the Home Screen first.
// The prompt itself must come from a tap (iOS), so what is shown is a toast whose
// button asks. At most three times, a week apart; the setting stays in the settings page.
const OFFER_KEY = 'corral.alertOffer' // "<times>:<last ms>"
const OFFER_EVERY = 7 * 24 * 3600 * 1000
let offeredNow = false // once per page load
export async function offerAlerts(
  show: (ask: () => Promise<PushState>) => void,
  onNeedsHomeScreen?: () => void,
) {
  if (offeredNow) return
  const [times, last] = (local.get(OFFER_KEY) ?? '0:0').split(':').map(Number)
  if (times >= 3 || Date.now() - last < OFFER_EVERY) return
  offeredNow = true
  // Counted before anything is awaited (another tab may be about to offer
  // too), given back if it turns out not to be offered.
  const before = local.get(OFFER_KEY)
  local.set(OFFER_KEY, `${times + 1}:${Date.now()}`)
  const giveBack = () => {
    offeredNow = false
    if (before === null) local.remove(OFFER_KEY)
    else local.set(OFFER_KEY, before)
  }
  const st = await pushState().catch((): PushState => 'unsupported')
  if (st !== 'off' && st !== 'needs-home-screen') return giveBack()
  if (st === 'needs-home-screen' && !onNeedsHomeScreen) return giveBack()
  const perm = typeof Notification !== 'undefined' ? Notification.permission : null
  if (st === 'off' && perm !== 'default') return giveBack()
  const info = await api<{ enabled: boolean; public_key?: string }>('GET', '/api/push').catch(() => null)
  const kind = decidePushOfferKind({
    state: st,
    notificationPermission: perm,
    serverEnabled: !!info?.enabled,
    hasPublicKey: !!info?.public_key,
  })
  if (kind === 'needs-home-screen') {
    onNeedsHomeScreen?.()
    return
  }
  if (kind === 'enable' && info?.public_key) {
    const key = info.public_key
    show(() => enablePush(key))
    return
  }
  giveBack()
}
