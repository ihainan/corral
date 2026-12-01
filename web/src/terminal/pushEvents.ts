import { PushEventClient, type SocketLike } from './pushEventsLogic'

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

const client = new PushEventClient({
  createSocket: () => new WebSocket(eventsWsURL()) as unknown as SocketLike,
  isHidden: () => typeof document !== 'undefined' && document.hidden,
  isFocused: isPageFocused,
})

if (typeof window !== 'undefined') {
  window.addEventListener('online', () => client.reconnectNow())
  window.addEventListener('focus', () => client.syncFocus())
  window.addEventListener('blur', () => client.syncFocus())
  window.addEventListener('pagehide', () => client.syncFocus())
}
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => client.syncFocus())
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

export function onPushAlertDismiss(fn: (tag: string) => void): () => void {
  return client.onAlertDismiss(fn)
}

export function onPushStateChange(fn: () => void): () => void {
  return client.onStateChange(fn)
}
