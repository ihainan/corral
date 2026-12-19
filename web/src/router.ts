import { useEffect, useState } from 'react'
import { isPlainPrimaryClick } from './linkPolicy'

// A minimal history router: the app has a handful of flat routes.

// safeNextPath extracts a safe same-origin relative path from ?next=...,
// rejecting protocol-relative URLs, backslashes, and control characters.
export function safeNextPath(search = location.search): string {
  const n = new URLSearchParams(search).get('next')
  if (!n || !n.startsWith('/') || n.startsWith('//') || /[\\\x00-\x1f\x7f]/.test(n)) return '/'
  return n
}

// isServerRoute reports whether a path is handled directly by the gateway HTTP
// server rather than the SPA router (for example forwarded-port auth redirects
// registered as GET /fwd/{id}).
export function isServerRoute(to: string): boolean {
  return /^\/fwd\/[^/?#]+(?:[?#]|$)/.test(to)
}

const listeners = new Set<() => void>()

// Optional in-app leave guards (e.g., full-page Settings forms with unsaved edits).
// Returning true intercepts the navigation and takes responsibility for calling proceed().
type NavGuard = (to: string, proceed: () => void) => boolean
const navGuards = new Set<NavGuard>()

export function registerNavGuard(guard: NavGuard): () => void {
  navGuards.add(guard)
  return () => {
    navGuards.delete(guard)
  }
}

interface NavigationHistoryEntryLike {
  readonly key: string
  readonly id: string
  readonly url: string | null
  readonly index: number
}

interface NavigationTransitionLike {
  committed?: Promise<unknown>
  finished?: Promise<unknown>
}

interface NavigationLike {
  readonly currentEntry: NavigationHistoryEntryLike | null
  entries(): NavigationHistoryEntryLike[]
  traverseTo(key: string): NavigationTransitionLike
}

function getNavigation(): NavigationLike | null {
  if (typeof window === 'undefined') return null
  const nav = (window as unknown as { navigation?: NavigationLike }).navigation
  if (!nav || typeof nav.entries !== 'function' || typeof nav.traverseTo !== 'function') return null
  return nav
}

function findNavEntry(nav: NavigationLike, key: string | null): NavigationHistoryEntryLike | null {
  if (!key) return null
  for (const e of nav.entries()) {
    if (e.key === key) return e
  }
  return null
}

function swallowTransition(tr: NavigationTransitionLike | null | undefined): void {
  tr?.committed?.catch(() => {})
  tr?.finished?.catch(() => {})
}

const ROUTER_META_KEY = '__corralRouter'

interface RouterEntryMeta {
  sid: string
  epoch: number
  key: string
  seq: number
}

const sessionId =
  typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
    ? crypto.randomUUID()
    : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`

let epochCounter = 1
let entryKeyCounter = 1

function makeMeta(epoch: number, seq: number): RouterEntryMeta {
  return { sid: sessionId, epoch, key: `${sessionId}:${entryKeyCounter++}`, seq }
}

function readEntryMeta(state: unknown): RouterEntryMeta | null {
  if (!state || typeof state !== 'object' || Array.isArray(state)) return null
  const raw = (state as Record<string, unknown>)[ROUTER_META_KEY]
  if (!raw || typeof raw !== 'object') return null
  const m = raw as Partial<RouterEntryMeta>
  if (
    typeof m.sid !== 'string' ||
    typeof m.epoch !== 'number' ||
    !Number.isFinite(m.epoch) ||
    typeof m.key !== 'string' ||
    typeof m.seq !== 'number' ||
    !Number.isFinite(m.seq)
  ) {
    return null
  }
  return m as RouterEntryMeta
}

function withEntryMeta(state: unknown, meta: RouterEntryMeta): unknown {
  if (state === null || state === undefined) {
    return { [ROUTER_META_KEY]: meta }
  }
  if (typeof state === 'object' && !Array.isArray(state)) {
    return { ...(state as Record<string, unknown>), [ROUTER_META_KEY]: meta }
  }
  return state
}

function stripEntryMeta(state: unknown): unknown {
  if (!state || typeof state !== 'object' || Array.isArray(state)) return state
  if (!(ROUTER_META_KEY in (state as Record<string, unknown>))) return state
  const copy = { ...(state as Record<string, unknown>) }
  delete copy[ROUTER_META_KEY]
  return Object.keys(copy).length === 0 ? null : copy
}

function readCurrentUrl(): string {
  if (typeof location === 'undefined') return ''
  return (location.pathname || '') + (location.search || '') + (location.hash || '')
}

function readHistoryState(): unknown {
  return typeof history !== 'undefined' ? (history.state ?? null) : null
}

interface NavRevertState {
  prevKey: string
  prevUrl: string
  prevState: unknown
  targetKey: string | null
  targetUrl: string
  targetState: unknown
  token: number
  proceedAfterRevert: boolean
}

interface NavProceedState {
  targetKey: string
  targetUrl: string
  targetState: unknown
}

interface FallbackRevertState {
  prevKey: string
  prevMeta: RouterEntryMeta
  prevUrl: string
  prevState: unknown
  targetKey: string
  targetMeta: RouterEntryMeta
  targetUrl: string
  targetState: unknown
  delta: number
  token: number
  proceedAfterRevert: boolean
}

interface FallbackProceedState {
  targetKey: string
  targetUrl: string
  targetState: unknown
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentNavKey: string | null = getNavigation()?.currentEntry?.key ?? null
let currentMeta: RouterEntryMeta | null = null

let guardToken = 0
let navRevert: NavRevertState | null = null
let navProceed: NavProceedState | null = null
let fallbackRevert: FallbackRevertState | null = null
let fallbackProceed: FallbackProceedState | null = null
let fallbackBypassOnce = false

// In environments without window.navigation, stamp the initial entry non-destructively
// so subsequent router-driven navigations share an exact contiguous seq delta.
if (typeof history !== 'undefined' && typeof history.replaceState === 'function' && !getNavigation()) {
  const existing = readEntryMeta(currentState)
  if (existing && existing.sid === sessionId) {
    currentMeta = existing
  } else {
    const initMeta = makeMeta(epochCounter, 0)
    const stamped = withEntryMeta(currentState, initMeta)
    try {
      history.replaceState(stamped, '', currentUrl || undefined)
      currentState = readHistoryState()
      currentMeta = readEntryMeta(currentState)
    } catch {
      currentMeta = null
    }
  }
}

function clearPendingTraversals(): void {
  navRevert = null
  navProceed = null
  fallbackRevert = null
  fallbackProceed = null
  fallbackBypassOnce = false
}

function syncCurrentFromBrowser(): void {
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  const nav = getNavigation()
  if (nav) {
    currentNavKey = nav.currentEntry?.key ?? null
  } else {
    const meta = readEntryMeta(currentState)
    currentMeta = meta && meta.sid === sessionId ? meta : null
  }
}

function commitBrowserLocation(): void {
  syncCurrentFromBrowser()
  listeners.forEach((l) => l())
}

// state: kept with the history entry (history.state), as the agents page
// marks a conversation opened from its list.
// onCommitted: optional callback invoked only when navigation actually commits
// (never when intercepted and cancelled by a nav guard).
export function navigate(
  to: string,
  replace = false,
  state: unknown = null,
  bypassGuard = false,
  onCommitted?: () => void,
): boolean {
  if (to === readCurrentUrl()) {
    onCommitted?.()
    return true
  }
  if (!replace && !bypassGuard && navGuards.size > 0) {
    const proceed = () => {
      navigate(to, replace, state, true, onCommitted)
    }
    for (const guard of navGuards) {
      if (guard(to, proceed)) return false
    }
  }
  guardToken++
  clearPendingTraversals()
  const nav = getNavigation()
  if (nav) {
    if (replace) history.replaceState(state, '', to)
    else history.pushState(state, '', to)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentNavKey = nav.currentEntry?.key ?? null
  } else {
    const liveMeta = readEntryMeta(readHistoryState())
    const validCurrent =
      currentMeta && liveMeta && liveMeta.sid === sessionId && liveMeta.key === currentMeta.key ? currentMeta : null
    let nextMeta: RouterEntryMeta | null
    if (replace) {
      nextMeta = validCurrent ? makeMeta(validCurrent.epoch, validCurrent.seq) : null
    } else if (validCurrent) {
      nextMeta = makeMeta(validCurrent.epoch, validCurrent.seq + 1)
    } else {
      nextMeta = makeMeta(++epochCounter, 0)
    }
    const nextState = nextMeta ? withEntryMeta(state, nextMeta) : stripEntryMeta(state)
    if (replace) history.replaceState(nextState, '', to)
    else history.pushState(nextState, '', to)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = nextMeta
  }
  onCommitted?.()
  listeners.forEach((l) => l())
  return true
}

function beginNavProceed(nav: NavigationLike, targetKey: string, targetUrl: string, targetState: unknown): void {
  const proc: NavProceedState = { targetKey, targetUrl, targetState }
  navProceed = proc
  const tr = nav.traverseTo(targetKey)
  swallowTransition(tr)
  tr?.finished?.then(
    () => {
      if (navProceed !== proc) return
      navProceed = null
      commitBrowserLocation()
    },
    () => {
      if (navProceed !== proc) return
      navProceed = null
    },
  )
}

function handleBlockedWithNavigation(
  nav: NavigationLike,
  prevUrl: string,
  prevState: unknown,
  prevKey: string | null,
  targetUrl: string,
  targetState: unknown,
  targetKey: string | null,
): boolean {
  const myToken = ++guardToken
  const canTraverseBack = Boolean(prevKey && prevKey !== targetKey && findNavEntry(nav, prevKey))
  let didPushFallback = false

  const startProceedToTarget = () => {
    const curNav = getNavigation()
    if (!curNav) {
      history.replaceState(targetState, '', targetUrl)
      commitBrowserLocation()
      return
    }
    const curKey = curNav.currentEntry?.key ?? null
    if (targetKey && curKey === targetKey) {
      commitBrowserLocation()
      return
    }
    if (targetKey && findNavEntry(curNav, targetKey)) {
      beginNavProceed(curNav, targetKey, targetUrl, targetState)
      return
    }
    history.replaceState(targetState, '', targetUrl)
    commitBrowserLocation()
  }

  const proceed = () => {
    if (myToken !== guardToken) return
    guardToken++
    if (navRevert && navRevert.token === myToken) {
      navRevert.proceedAfterRevert = true
      return
    }
    if (didPushFallback) {
      const curNav = getNavigation()
      if (curNav && targetKey && findNavEntry(curNav, targetKey)) {
        beginNavProceed(curNav, targetKey, targetUrl, targetState)
        return
      }
      if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
        fallbackBypassOnce = true
        history.back()
        return
      }
      history.replaceState(targetState, '', targetUrl)
      commitBrowserLocation()
      return
    }
    startProceedToTarget()
  }

  let blocked = false
  for (const guard of navGuards) {
    if (guard(targetUrl, proceed)) {
      blocked = true
      break
    }
  }
  if (!blocked) return false

  if (canTraverseBack && prevKey) {
    const rev: NavRevertState = {
      prevKey,
      prevUrl,
      prevState,
      targetKey,
      targetUrl,
      targetState,
      token: myToken,
      proceedAfterRevert: false,
    }
    navRevert = rev
    const tr = nav.traverseTo(prevKey)
    swallowTransition(tr)
    tr?.finished?.then(
      () => {
        if (navRevert !== rev) return
        navRevert = null
        if (rev.proceedAfterRevert) {
          startProceedToTarget()
        } else {
          syncCurrentFromBrowser()
        }
      },
      () => {
        if (navRevert !== rev) return
        navRevert = null
        if (rev.proceedAfterRevert) {
          startProceedToTarget()
        }
      },
    )
    return true
  }

  didPushFallback = true
  history.pushState(prevState, '', prevUrl)
  syncCurrentFromBrowser()
  return true
}

function handleBlockedWithoutNavigation(
  prevUrl: string,
  prevState: unknown,
  prevMeta: RouterEntryMeta | null,
  targetUrl: string,
  targetState: unknown,
  targetMeta: RouterEntryMeta | null,
): boolean {
  const myToken = ++guardToken
  const hasExactDelta = Boolean(
    prevMeta &&
      targetMeta &&
      prevMeta.sid === sessionId &&
      targetMeta.sid === sessionId &&
      prevMeta.epoch === targetMeta.epoch &&
      targetMeta.seq !== prevMeta.seq,
  )
  const delta = hasExactDelta && prevMeta && targetMeta ? targetMeta.seq - prevMeta.seq : 0

  const startProceedWithDelta = () => {
    if (!prevMeta || !targetMeta || delta === 0) return
    const liveMeta = readEntryMeta(readHistoryState())
    if (liveMeta && liveMeta.sid === sessionId && liveMeta.key === targetMeta.key) {
      commitBrowserLocation()
      return
    }
    if (liveMeta && liveMeta.sid === sessionId && liveMeta.key === prevMeta.key) {
      fallbackProceed = { targetKey: targetMeta.key, targetUrl, targetState }
      history.go(delta)
      return
    }
    history.replaceState(targetState, '', targetUrl)
    commitBrowserLocation()
  }

  const proceed = () => {
    if (myToken !== guardToken) return
    guardToken++
    if (hasExactDelta) {
      if (fallbackRevert && fallbackRevert.token === myToken) {
        fallbackRevert.proceedAfterRevert = true
        return
      }
      startProceedWithDelta()
      return
    }
    if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
      fallbackBypassOnce = true
      history.back()
      return
    }
    history.replaceState(targetState, '', targetUrl)
    commitBrowserLocation()
  }

  let blocked = false
  for (const guard of navGuards) {
    if (guard(targetUrl, proceed)) {
      blocked = true
      break
    }
  }
  if (!blocked) return false

  if (hasExactDelta && prevMeta && targetMeta && delta !== 0) {
    fallbackRevert = {
      prevKey: prevMeta.key,
      prevMeta,
      prevUrl,
      prevState,
      targetKey: targetMeta.key,
      targetMeta,
      targetUrl,
      targetState,
      delta,
      token: myToken,
      proceedAfterRevert: false,
    }
    history.go(-delta)
    return true
  }

  // Unmarked or cross-epoch entry without window.navigation: never guess/stamp seq
  // and never loop history.go(±1). Synchronously restore prevUrl in one operation.
  history.pushState(stripEntryMeta(prevState), '', prevUrl)
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  currentMeta = null
  return true
}

function handlePopstate(): void {
  const nav = getNavigation()
  const targetUrl = readCurrentUrl()
  const targetState: unknown = readHistoryState()

  if (fallbackBypassOnce) {
    fallbackBypassOnce = false
    clearPendingTraversals()
    commitBrowserLocation()
    return
  }

  if (nav) {
    const entryKey = nav.currentEntry?.key ?? null
    if (navRevert) {
      const rev = navRevert
      if (entryKey === rev.prevKey) {
        navRevert = null
        syncCurrentFromBrowser()
        if (rev.proceedAfterRevert) {
          if (rev.targetKey && findNavEntry(nav, rev.targetKey)) {
            beginNavProceed(nav, rev.targetKey, rev.targetUrl, rev.targetState)
          } else {
            history.replaceState(rev.targetState, '', rev.targetUrl)
            commitBrowserLocation()
          }
        }
        return
      }
      navRevert = null
    }
    if (navProceed) {
      navProceed = null
      commitBrowserLocation()
      return
    }

    const prevUrl = currentUrl
    const prevState = currentState
    const prevKey = currentNavKey
    if (navGuards.size > 0 && targetUrl !== prevUrl) {
      if (handleBlockedWithNavigation(nav, prevUrl, prevState, prevKey, targetUrl, targetState, entryKey)) {
        return
      }
    }
    commitBrowserLocation()
    return
  }

  const targetMeta = readEntryMeta(targetState)
  const validTargetMeta = targetMeta && targetMeta.sid === sessionId ? targetMeta : null

  if (fallbackRevert) {
    const rev = fallbackRevert
    fallbackRevert = null
    if (validTargetMeta && validTargetMeta.key === rev.prevKey) {
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = validTargetMeta
      if (rev.proceedAfterRevert) {
        fallbackProceed = { targetKey: rev.targetKey, targetUrl: rev.targetUrl, targetState: rev.targetState }
        history.go(rev.delta)
      }
      return
    }
    commitBrowserLocation()
    return
  }

  if (fallbackProceed) {
    fallbackProceed = null
    commitBrowserLocation()
    return
  }

  const prevUrl = currentUrl
  const prevState = currentState
  const prevMeta = currentMeta
  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    if (handleBlockedWithoutNavigation(prevUrl, prevState, prevMeta, targetUrl, targetState, validTargetMeta)) {
      return
    }
  }
  commitBrowserLocation()
}

function handleHashchange(): void {
  if (navRevert || navProceed || fallbackRevert || fallbackProceed || fallbackBypassOnce) {
    return
  }
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return

  const nav = getNavigation()
  const targetState = readHistoryState()
  if (navGuards.size > 0) {
    if (nav) {
      const entryKey = nav.currentEntry?.key ?? null
      if (handleBlockedWithNavigation(nav, currentUrl, currentState, currentNavKey, targetUrl, targetState, entryKey)) {
        return
      }
    } else {
      const targetMeta = readEntryMeta(targetState)
      const validTargetMeta = targetMeta && targetMeta.sid === sessionId ? targetMeta : null
      if (handleBlockedWithoutNavigation(currentUrl, currentState, currentMeta, targetUrl, targetState, validTargetMeta)) {
        return
      }
    }
  }
  commitBrowserLocation()
}

if (typeof window !== 'undefined') {
  window.addEventListener('popstate', handlePopstate)
  window.addEventListener('hashchange', handleHashchange)
}

// onNavigate calls f after each change of the address (navigate, back and forward).
export function onNavigate(f: () => void): () => void {
  listeners.add(f)
  return () => {
    listeners.delete(f)
  }
}

export function usePath(): string {
  const [path, setPath] = useState(location.pathname)
  useEffect(() => {
    const l = () => setPath(location.pathname)
    listeners.add(l)
    return () => {
      listeners.delete(l)
    }
  }, [])
  return path
}

export function useHash(): string {
  const [hash, setHash] = useState(location.hash)
  useEffect(() => {
    const l = () => setHash(location.hash)
    listeners.add(l)
    return () => {
      listeners.delete(l)
    }
  }, [])
  return hash
}

// match('/hosts/:id/edit', '/hosts/3/edit') → { id: '3' }
export function match(pattern: string, path: string): Record<string, string> | null {
  const p = pattern.split('/').filter(Boolean)
  const s = path.split('/').filter(Boolean)
  if (p.length !== s.length) return null
  const out: Record<string, string> = {}
  for (let i = 0; i < p.length; i++) {
    if (p[i].startsWith(':')) out[p[i].slice(1)] = decodeURIComponent(s[i])
    else if (p[i] !== s[i]) return null
  }
  return out
}

export function linkHandler(to: string) {
  return (e: React.MouseEvent) => {
    if (!isPlainPrimaryClick(e)) return
    e.preventDefault()
    navigate(to)
  }
}
