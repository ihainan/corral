import { noteGatewayVersion } from '../api'
import { PUSH_SUBSCRIPTION_CHANGE_EVENT, pushEndpointHash } from '../push'
import { PUSH_FOCUS_IDLE_MS, PushEventClient, type PushApprovalReceipt, type PushHostAgentsDeltaMsg, type PushInboxStateChangedMsg, type PushInPageAlert, type PushSessionStateMsg, type SocketLike } from './pushEventsLogic'

// Per-tab singleton WebSocket client for /api/events/ws hint push.

function eventsWsURL(): string {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${location.host}/api/events/ws`
}

function isPageFocused(): boolean {
  if (typeof document === 'undefined') return false
  if (document.hidden) return false
  return typeof document.hasFocus === 'function' ? document.hasFocus() : true
}

let cachedSubHash = ''
let lastInputAt = Date.now()

const client = new PushEventClient({
  createSocket: () => new WebSocket(eventsWsURL()) as unknown as SocketLike,
  isHidden: () => typeof document !== 'undefined' && document.hidden,
  isFocused: isPageFocused,
  getSubHash: () => cachedSubHash,
  getLastInputAt: () => lastInputAt,
  onVersion: noteGatewayVersion,
})

function refreshSubHash() {
  void pushEndpointHash().then((h) => {
    if (h !== cachedSubHash) {
      cachedSubHash = h
      client.syncFocus()
    }
  })
}

function noteUserInput() {
  const now = Date.now()
  const wasIdle = now - lastInputAt >= PUSH_FOCUS_IDLE_MS
  if (now - lastInputAt >= 1000 || wasIdle) {
    lastInputAt = now
    if (wasIdle) client.syncFocus()
  }
}

if (typeof window !== 'undefined') {
  refreshSubHash()
  window.addEventListener('online', () => client.reconnectNow())
  window.addEventListener(PUSH_SUBSCRIPTION_CHANGE_EVENT, refreshSubHash)
  window.addEventListener('focus', () => {
    lastInputAt = Date.now()
    if (!cachedSubHash) refreshSubHash()
    client.syncFocus()
  })
  window.addEventListener('blur', () => client.syncFocus())
  window.addEventListener('pagehide', () => client.syncFocus())
  for (const ev of ['keydown', 'pointerdown', 'pointermove', 'touchstart'] as const) {
    window.addEventListener(ev, noteUserInput, { passive: true, capture: true })
  }
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      lastInputAt = Date.now()
      if (!cachedSubHash) refreshSubHash()
    }
    client.syncFocus()
  })
}

export function setPushEventsActive(active: boolean) {
  client.setActive(active)
}

export function watchPushHosts(source: symbol, hosts: number[]): () => void {
  return client.watchHosts(source, hosts)
}

export function isPushConnected(): boolean {
  return client.isConnected()
}

export function isPushHostCovered(hostId: number | undefined): boolean {
  return client.isHostCovered(hostId)
}

export function arePushHostsCovered(hostIds: number[]): boolean {
  return client.areAllHostsCovered(hostIds)
}

export function onPushConvo(fn: (session: string, pane: string) => void): () => void {
  return client.onConvo(fn)
}

export function onPushAgents(fn: (host: number) => void): () => void {
  return client.onAgents(fn)
}

export function onPushAlertDismiss(fn: (tag: string, seq?: number) => void): () => void {
  return client.onAlertDismiss(fn)
}

export function onPushInPageAlert(fn: (alert: PushInPageAlert) => void): () => void {
  return client.onInPageAlert(fn)
}

export function onPushSessionState(fn: (msg: PushSessionStateMsg) => void): () => void {
  return client.onSessionState(fn)
}

export function onPushApprovalReceipt(fn: (receipt: PushApprovalReceipt) => void): () => void {
  return client.onApprovalReceipt(fn)
}

export function onPushHostAgentsDelta(fn: (msg: PushHostAgentsDeltaMsg) => void): () => void {
  return client.onHostAgentsDelta(fn)
}

export function onPushInboxStateChanged(fn: (msg: PushInboxStateChangedMsg) => void): () => void {
  return client.onInboxStateChanged(fn)
}

export function onPushStateChange(fn: () => void): () => void {
  return client.onStateChange(fn)
}
