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

function invokeNavGuard(guard: NavGuard, to: string, proceed: () => void): boolean {
  const blocked = guard(to, proceed)
  if (typeof window !== 'undefined') {
    const hook = (window as unknown as { __corralNavGuardHook?: (info: { to: string; blocked: boolean }) => void })
      .__corralNavGuardHook
    hook?.({ to, blocked })
  }
  return blocked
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

function findNavEntry(
  nav: NavigationLike,
  key: string | null,
  expectedId?: string | null,
): NavigationHistoryEntryLike | null {
  if (!key) return null
  for (const e of nav.entries()) {
    if (e.key === key) {
      if (expectedId && e.id !== expectedId) return null
      return e
    }
  }
  return null
}

function swallowTransition(tr: NavigationTransitionLike | null | undefined): void {
  tr?.committed?.catch(() => {})
  tr?.finished?.catch(() => {})
}

const ROUTER_META_KEY = '__corralRouter'
const FALLBACK_TRAVERSAL_TIMEOUT_MS = 300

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

// Preserve raw history mutators before wrapping so router.ts and external callers
// (e.g. Conversation.tsx subpanels, AgentsChat.tsx mobile stack, bare pushState)
// remain synchronized without modifying those callers.
const rawPushState =
  typeof history !== 'undefined' && typeof history.pushState === 'function'
    ? history.pushState.bind(history)
    : null
const rawReplaceState =
  typeof history !== 'undefined' && typeof history.replaceState === 'function'
    ? history.replaceState.bind(history)
    : null

let inRouterHistoryCall = false

function routerPushState(data: unknown, url?: string | URL | null): void {
  if (!rawPushState) return
  inRouterHistoryCall = true
  try {
    rawPushState(data, '', url)
  } finally {
    inRouterHistoryCall = false
  }
}

function routerReplaceState(data: unknown, url?: string | URL | null): void {
  if (!rawReplaceState) return
  inRouterHistoryCall = true
  try {
    rawReplaceState(data, '', url)
  } finally {
    inRouterHistoryCall = false
  }
}

interface ShadowEntry {
  url: string
  key: string | null
}

interface NavTargetRef {
  key: string | null
  id: string | null
  url: string
  state: unknown
}

interface NavRevertState {
  prevKey: string
  prevId: string | null
  prevUrl: string
  prevState: unknown
  latestTarget: NavTargetRef
  token: number
  attempt: number
  retries: number
  proceedAfterRevert: boolean
  startProceed: () => void
}

interface NavProceedState {
  targetKey: string
  targetId: string | null
  targetUrl: string
  targetState: unknown
}

interface FallbackTargetRef {
  key: string | null
  meta: RouterEntryMeta | null
  url: string
  state: unknown
  shadowIdx: number
  delta: number
}

interface FallbackRevertState {
  prevKey: string | null
  prevMeta: RouterEntryMeta | null
  prevUrl: string
  prevState: unknown
  prevShadowIdx: number
  lastSeenIdx: number
  inFlightDelta: number
  retries: number
  latestTarget: FallbackTargetRef
  token: number
  proceedAfterRevert: boolean
  timer: ReturnType<typeof setTimeout> | null
}

interface FallbackProceedState {
  targetKey: string | null
  targetUrl: string
  targetState: unknown
  targetShadowIdx: number
  timer: ReturnType<typeof setTimeout> | null
}

interface FallbackBypassState {
  targetKey: string | null
  targetUrl: string
  targetState: unknown
  timer: ReturnType<typeof setTimeout> | null
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentNavKey: string | null = getNavigation()?.currentEntry?.key ?? null
let currentNavId: string | null = getNavigation()?.currentEntry?.id ?? null
let currentMeta: RouterEntryMeta | null = null

let shadowEntries: ShadowEntry[] = [{ url: currentUrl, key: null }]
let shadowIdx = 0

let guardToken = 0
let navRevert: NavRevertState | null = null
let navProceed: NavProceedState | null = null
let fallbackRevert: FallbackRevertState | null = null
let fallbackProceed: FallbackProceedState | null = null
let fallbackBypass: FallbackBypassState | null = null

export function isRouterTraversalPending(): boolean {
  return Boolean(navRevert || navProceed || fallbackRevert || fallbackProceed || fallbackBypass)
}

function shadowPush(url: string, key: string | null): void {
  if (shadowIdx < 0 || shadowIdx >= shadowEntries.length) {
    shadowEntries = [{ url, key }]
    shadowIdx = 0
    return
  }
  shadowEntries = shadowEntries.slice(0, shadowIdx + 1)
  shadowEntries.push({ url, key })
  shadowIdx = shadowEntries.length - 1
}

function shadowReplace(url: string, key: string | null): void {
  if (shadowIdx >= 0 && shadowIdx < shadowEntries.length) {
    shadowEntries[shadowIdx] = { url, key }
  } else {
    shadowEntries = [{ url, key }]
    shadowIdx = 0
  }
}

function resolveShadowIndex(targetUrl: string, targetKey: string | null, fromIdx: number): number {
  if (targetKey !== null) {
    for (let i = 0; i < shadowEntries.length; i++) {
      if (shadowEntries[i].key === targetKey) return i
    }
    return -1
  }
  if (fromIdx >= 0 && fromIdx < shadowEntries.length) {
    const cur = shadowEntries[fromIdx]
    if (cur.key === null && cur.url === targetUrl) return fromIdx
  }
  const matches: number[] = []
  for (let i = 0; i < shadowEntries.length; i++) {
    if (i === fromIdx) continue
    if (shadowEntries[i].key === null && shadowEntries[i].url === targetUrl) {
      matches.push(i)
    }
  }
  if (matches.length === 1) return matches[0]
  if (matches.length > 1 && fromIdx >= 0) {
    const hasPrev = matches.includes(fromIdx - 1)
    const hasNext = matches.includes(fromIdx + 1)
    if (hasPrev && !hasNext) return fromIdx - 1
    if (hasNext && !hasPrev) return fromIdx + 1
  }
  return -1
}

function computeFallbackDelta(
  prevMeta: RouterEntryMeta | null,
  prevUrl: string,
  prevShadowIdx: number,
  targetMeta: RouterEntryMeta | null,
  targetUrl: string,
): { delta: number; targetShadowIdx: number } {
  if (
    prevMeta &&
    targetMeta &&
    prevMeta.sid === sessionId &&
    targetMeta.sid === sessionId &&
    prevMeta.epoch === targetMeta.epoch &&
    targetMeta.seq !== prevMeta.seq
  ) {
    const targetShadowIdx = resolveShadowIndex(targetUrl, targetMeta.key, prevShadowIdx)
    return { delta: targetMeta.seq - prevMeta.seq, targetShadowIdx }
  }
  if (
    prevShadowIdx >= 0 &&
    prevShadowIdx < shadowEntries.length &&
    shadowEntries[prevShadowIdx].url === prevUrl &&
    shadowEntries[prevShadowIdx].key === (prevMeta?.key ?? null)
  ) {
    const targetShadowIdx = resolveShadowIndex(targetUrl, targetMeta?.key ?? null, prevShadowIdx)
    if (targetShadowIdx >= 0 && targetShadowIdx !== prevShadowIdx) {
      return { delta: targetShadowIdx - prevShadowIdx, targetShadowIdx }
    }
  }
  return { delta: 0, targetShadowIdx: -1 }
}

// In environments without window.navigation, stamp the initial entry non-destructively
// so subsequent router-driven navigations share an exact contiguous seq delta.
if (rawReplaceState && !getNavigation()) {
  const existing = readEntryMeta(currentState)
  if (existing && existing.sid === sessionId) {
    currentMeta = existing
  } else {
    const initMeta = makeMeta(epochCounter, 0)
    const stamped = withEntryMeta(currentState, initMeta)
    try {
      routerReplaceState(stamped, currentUrl || undefined)
      currentState = readHistoryState()
      currentMeta = readEntryMeta(currentState)
    } catch {
      currentMeta = null
    }
  }
  shadowEntries = [{ url: currentUrl, key: currentMeta?.key ?? null }]
  shadowIdx = 0
}

// Wrap raw history.pushState / history.replaceState once to keep router state and
// shadow cursor synchronized when callers mutate history outside navigate().
if (rawPushState && rawReplaceState) {
  try {
    history.pushState = function wrappedPushState(
      data: unknown,
      unused: string,
      url?: string | URL | null,
    ): void {
      if (inRouterHistoryCall) {
        rawPushState(data, unused, url)
        return
      }
      const nav = getNavigation()
      if (nav) {
        rawPushState(data, unused, url)
        if (!isRouterTraversalPending()) {
          syncCurrentFromBrowser()
        }
        return
      }
      // Fallback tier: if an external caller (e.g. Conversation.tsx) cloned our
      // __corralRouter metadata via `{ ...history.state, corralSub: true }`, mint
      // a fresh key and seq+1 so two distinct history entries never collide.
      let nextData = data
      let nextMeta: RouterEntryMeta | null = null
      const incomingMeta = readEntryMeta(data)
      if (incomingMeta && incomingMeta.sid === sessionId) {
        const baseEpoch = currentMeta && currentMeta.sid === sessionId ? currentMeta.epoch : incomingMeta.epoch
        const baseSeq = currentMeta && currentMeta.sid === sessionId ? currentMeta.seq : incomingMeta.seq
        nextMeta = makeMeta(baseEpoch, baseSeq + 1)
        nextData = withEntryMeta(data, nextMeta)
      }
      rawPushState(nextData, unused, url)
      const newUrl = readCurrentUrl()
      shadowPush(newUrl, nextMeta?.key ?? null)
      if (!isRouterTraversalPending()) {
        currentUrl = newUrl
        currentState = readHistoryState()
        currentMeta = nextMeta
      }
    }

    history.replaceState = function wrappedReplaceState(
      data: unknown,
      unused: string,
      url?: string | URL | null,
    ): void {
      if (inRouterHistoryCall) {
        rawReplaceState(data, unused, url)
        return
      }
      const nav = getNavigation()
      if (nav) {
        rawReplaceState(data, unused, url)
        if (!isRouterTraversalPending()) {
          syncCurrentFromBrowser()
        }
        return
      }
      let nextData = data
      let nextMeta: RouterEntryMeta | null = null
      const incomingMeta = readEntryMeta(data)
      if (incomingMeta && incomingMeta.sid === sessionId) {
        if (currentMeta && currentMeta.sid === sessionId && incomingMeta.key === currentMeta.key) {
          nextMeta = currentMeta
        } else {
          nextMeta = makeMeta(incomingMeta.epoch, incomingMeta.seq)
          nextData = withEntryMeta(data, nextMeta)
        }
      }
      rawReplaceState(nextData, unused, url)
      const newUrl = readCurrentUrl()
      shadowReplace(newUrl, nextMeta?.key ?? null)
      if (!isRouterTraversalPending()) {
        currentUrl = newUrl
        currentState = readHistoryState()
        currentMeta = nextMeta
      }
    }
  } catch {
    // Ignore read-only history properties in synthetic test environments.
  }
}

function clearFallbackRevert(): void {
  if (fallbackRevert?.timer !== null && fallbackRevert?.timer !== undefined) {
    clearTimeout(fallbackRevert.timer)
  }
  fallbackRevert = null
}

function clearFallbackProceed(): void {
  if (fallbackProceed?.timer !== null && fallbackProceed?.timer !== undefined) {
    clearTimeout(fallbackProceed.timer)
  }
  fallbackProceed = null
}

function clearFallbackBypass(): void {
  if (fallbackBypass?.timer !== null && fallbackBypass?.timer !== undefined) {
    clearTimeout(fallbackBypass.timer)
  }
  fallbackBypass = null
}

function clearPendingTraversals(): void {
  navRevert = null
  navProceed = null
  clearFallbackRevert()
  clearFallbackProceed()
  clearFallbackBypass()
}

function syncCurrentFromBrowser(opts?: { isHashPush?: boolean }): void {
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  const nav = getNavigation()
  if (nav) {
    currentNavKey = nav.currentEntry?.key ?? null
    currentNavId = nav.currentEntry?.id ?? null
  } else {
    const meta = readEntryMeta(currentState)
    currentMeta = meta && meta.sid === sessionId ? meta : null
    if (opts?.isHashPush) {
      shadowPush(currentUrl, currentMeta?.key ?? null)
    } else {
      const idx = resolveShadowIndex(currentUrl, currentMeta?.key ?? null, shadowIdx)
      if (idx >= 0) shadowIdx = idx
    }
  }
}

function commitBrowserLocation(opts?: { isHashPush?: boolean }): void {
  syncCurrentFromBrowser(opts)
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
  const pendingTraversal = isRouterTraversalPending()
  if (!pendingTraversal && to === readCurrentUrl() && to === currentUrl) {
    onCommitted?.()
    return true
  }
  if (!replace && !bypassGuard && navGuards.size > 0) {
    const proceed = () => {
      navigate(to, replace, state, true, onCommitted)
    }
    for (const guard of navGuards) {
      if (invokeNavGuard(guard, to, proceed)) return false
    }
  }
  guardToken++
  clearPendingTraversals()
  const nav = getNavigation()
  if (nav) {
    if (replace) routerReplaceState(state, to)
    else routerPushState(state, to)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentNavKey = nav.currentEntry?.key ?? null
    currentNavId = nav.currentEntry?.id ?? null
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
    if (replace) routerReplaceState(nextState, to)
    else routerPushState(nextState, to)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = nextMeta
    if (replace) shadowReplace(currentUrl, nextMeta?.key ?? null)
    else shadowPush(currentUrl, nextMeta?.key ?? null)
  }
  onCommitted?.()
  listeners.forEach((l) => l())
  return true
}

function beginNavProceed(
  nav: NavigationLike,
  targetKey: string,
  targetId: string | null,
  targetUrl: string,
  targetState: unknown,
): void {
  const proc: NavProceedState = { targetKey, targetId, targetUrl, targetState }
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

function startNavRevertTraverse(nav: NavigationLike, rev: NavRevertState): void {
  const attempt = ++rev.attempt
  const tr = nav.traverseTo(rev.prevKey)
  swallowTransition(tr)
  tr?.finished?.then(
    () => {
      if (navRevert !== rev || rev.attempt !== attempt) return
      navRevert = null
      if (rev.proceedAfterRevert) {
        rev.startProceed()
      } else {
        syncCurrentFromBrowser()
      }
    },
    () => {
      if (navRevert !== rev || rev.attempt !== attempt) return
      if (rev.proceedAfterRevert) {
        navRevert = null
        rev.startProceed()
        return
      }
      const curNav = getNavigation()
      if (curNav && curNav.currentEntry?.key !== rev.prevKey) {
        if (rev.retries < 2 && findNavEntry(curNav, rev.prevKey, rev.prevId)) {
          rev.retries++
          const curKey = curNav.currentEntry?.key ?? null
          const curId = curNav.currentEntry?.id ?? null
          const curUrl = readCurrentUrl()
          if (curKey && curKey !== rev.prevKey && curUrl !== rev.prevUrl) {
            rev.latestTarget.key = curKey
            rev.latestTarget.id = curId
            rev.latestTarget.url = curUrl
            rev.latestTarget.state = readHistoryState()
          }
          startNavRevertTraverse(curNav, rev)
          return
        }
        // Fallback recovery when traverseTo(prevKey) fails/evicts so URL & React state never diverge.
        navRevert = null
        if (readCurrentUrl() !== rev.prevUrl) {
          routerPushState(rev.prevState, rev.prevUrl)
        }
        syncCurrentFromBrowser()
        return
      }
      navRevert = null
      syncCurrentFromBrowser()
    },
  )
}

function scheduleFallbackBypass(targetKey: string | null, targetUrl: string, targetState: unknown): void {
  clearFallbackBypass()
  const bp: FallbackBypassState = {
    targetKey,
    targetUrl,
    targetState,
    timer: null,
  }
  bp.timer = setTimeout(() => {
    if (fallbackBypass !== bp) return
    clearFallbackBypass()
    if (readCurrentUrl() !== bp.targetUrl) {
      routerReplaceState(bp.targetState, bp.targetUrl)
      shadowReplace(bp.targetUrl, bp.targetKey)
    }
    commitBrowserLocation()
  }, FALLBACK_TRAVERSAL_TIMEOUT_MS)
  fallbackBypass = bp
}

function scheduleFallbackProceed(target: FallbackTargetRef): void {
  clearFallbackProceed()
  const proc: FallbackProceedState = {
    targetKey: target.key,
    targetUrl: target.url,
    targetState: target.state,
    targetShadowIdx: target.shadowIdx,
    timer: null,
  }
  proc.timer = setTimeout(() => {
    if (fallbackProceed !== proc) return
    clearFallbackProceed()
    if (readCurrentUrl() !== proc.targetUrl) {
      routerReplaceState(proc.targetState, proc.targetUrl)
      shadowReplace(proc.targetUrl, proc.targetKey)
    }
    commitBrowserLocation()
  }, FALLBACK_TRAVERSAL_TIMEOUT_MS)
  fallbackProceed = proc
}

function armFallbackRevertTimer(rev: FallbackRevertState): void {
  if (rev.timer !== null) clearTimeout(rev.timer)
  rev.timer = setTimeout(() => {
    if (fallbackRevert !== rev) return
    const liveUrl = readCurrentUrl()
    const liveMeta = readEntryMeta(readHistoryState())
    const validLive = liveMeta && liveMeta.sid === sessionId ? liveMeta : null
    const atPrev = rev.prevKey ? validLive?.key === rev.prevKey : liveUrl === rev.prevUrl
    if (atPrev) {
      clearFallbackRevert()
      currentUrl = liveUrl
      currentState = readHistoryState()
      currentMeta = validLive
      if (rev.prevShadowIdx >= 0) shadowIdx = rev.prevShadowIdx
      if (rev.proceedAfterRevert) {
        if (rev.latestTarget.delta !== 0) {
          scheduleFallbackProceed(rev.latestTarget)
          history.go(rev.latestTarget.delta)
        } else {
          routerReplaceState(rev.latestTarget.state, rev.latestTarget.url)
          commitBrowserLocation()
        }
      }
      return
    }
    // If browser dropped one of multiple queued history.go calls, try once to reach prevUrl cleanly.
    if (rev.retries < 1 && !rev.proceedAfterRevert) {
      const { delta: curToPrevDelta } = computeFallbackDelta(
        validLive,
        liveUrl,
        resolveShadowIndex(liveUrl, validLive?.key ?? null, rev.prevShadowIdx),
        rev.prevMeta,
        rev.prevUrl,
      )
      if (curToPrevDelta !== 0) {
        rev.retries++
        rev.inFlightDelta = curToPrevDelta
        armFallbackRevertTimer(rev)
        history.go(curToPrevDelta)
        return
      }
    }
    clearFallbackRevert()
    if (rev.proceedAfterRevert) {
      if (readCurrentUrl() !== rev.latestTarget.url) {
        routerReplaceState(rev.latestTarget.state, rev.latestTarget.url)
        shadowReplace(rev.latestTarget.url, rev.latestTarget.key)
      }
      commitBrowserLocation()
      return
    }
    if (readCurrentUrl() !== rev.prevUrl) {
      routerPushState(stripEntryMeta(rev.prevState), rev.prevUrl)
      shadowPush(rev.prevUrl, null)
    }
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = null
  }, FALLBACK_TRAVERSAL_TIMEOUT_MS)
}

function handleBlockedWithNavigation(
  nav: NavigationLike,
  prevUrl: string,
  prevState: unknown,
  prevKey: string | null,
  prevId: string | null,
  targetUrl: string,
  targetState: unknown,
  targetKey: string | null,
  targetId: string | null,
): boolean {
  const myToken = ++guardToken
  const canTraverseBack = Boolean(prevKey && prevKey !== targetKey && findNavEntry(nav, prevKey, prevId))
  let didPushFallback = false
  const latestTarget: NavTargetRef = {
    key: targetKey,
    id: targetId,
    url: targetUrl,
    state: targetState,
  }

  const startProceedToTarget = () => {
    const curNav = getNavigation()
    if (!curNav) {
      routerReplaceState(latestTarget.state, latestTarget.url)
      commitBrowserLocation()
      return
    }
    const curKey = curNav.currentEntry?.key ?? null
    const curId = curNav.currentEntry?.id ?? null
    if (latestTarget.key && curKey === latestTarget.key && (!latestTarget.id || curId === latestTarget.id)) {
      commitBrowserLocation()
      return
    }
    if (latestTarget.key && findNavEntry(curNav, latestTarget.key, latestTarget.id)) {
      beginNavProceed(curNav, latestTarget.key, latestTarget.id, latestTarget.url, latestTarget.state)
      return
    }
    routerReplaceState(latestTarget.state, latestTarget.url)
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
      if (curNav && latestTarget.key && findNavEntry(curNav, latestTarget.key, latestTarget.id)) {
        beginNavProceed(curNav, latestTarget.key, latestTarget.id, latestTarget.url, latestTarget.state)
        return
      }
      if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
        scheduleFallbackBypass(null, latestTarget.url, latestTarget.state)
        history.back()
        return
      }
      routerReplaceState(latestTarget.state, latestTarget.url)
      commitBrowserLocation()
      return
    }
    startProceedToTarget()
  }

  let blocked = false
  for (const guard of navGuards) {
    if (invokeNavGuard(guard, targetUrl, proceed)) {
      blocked = true
      break
    }
  }
  if (!blocked) return false

  if (canTraverseBack && prevKey) {
    const rev: NavRevertState = {
      prevKey,
      prevId,
      prevUrl,
      prevState,
      latestTarget,
      token: myToken,
      attempt: 0,
      retries: 0,
      proceedAfterRevert: false,
      startProceed: startProceedToTarget,
    }
    navRevert = rev
    startNavRevertTraverse(nav, rev)
    return true
  }

  didPushFallback = true
  routerPushState(prevState, prevUrl)
  syncCurrentFromBrowser()
  return true
}

function handleBlockedWithoutNavigation(
  prevUrl: string,
  prevState: unknown,
  prevMeta: RouterEntryMeta | null,
  prevShadowIdx: number,
  targetUrl: string,
  targetState: unknown,
  targetMeta: RouterEntryMeta | null,
): boolean {
  const myToken = ++guardToken
  const { delta, targetShadowIdx } = computeFallbackDelta(prevMeta, prevUrl, prevShadowIdx, targetMeta, targetUrl)
  const hasReversibleDelta = delta !== 0

  const latestTarget: FallbackTargetRef = {
    key: targetMeta?.key ?? null,
    meta: targetMeta,
    url: targetUrl,
    state: targetState,
    shadowIdx: targetShadowIdx,
    delta,
  }

  const startProceedWithDelta = () => {
    const liveMeta = readEntryMeta(readHistoryState())
    const validLive = liveMeta && liveMeta.sid === sessionId ? liveMeta : null
    const liveUrl = readCurrentUrl()
    const alreadyAtTarget = latestTarget.key
      ? validLive?.key === latestTarget.key
      : liveUrl === latestTarget.url && resolveShadowIndex(liveUrl, null, prevShadowIdx) === latestTarget.shadowIdx
    if (alreadyAtTarget) {
      commitBrowserLocation()
      return
    }
    const atPrev = prevMeta
      ? validLive?.key === prevMeta.key
      : liveUrl === prevUrl && (prevShadowIdx < 0 || resolveShadowIndex(liveUrl, null, prevShadowIdx) === prevShadowIdx)
    if (atPrev && latestTarget.delta !== 0) {
      scheduleFallbackProceed(latestTarget)
      history.go(latestTarget.delta)
      return
    }
    routerReplaceState(latestTarget.state, latestTarget.url)
    shadowReplace(latestTarget.url, latestTarget.key)
    commitBrowserLocation()
  }

  const proceed = () => {
    if (myToken !== guardToken) return
    guardToken++
    if (hasReversibleDelta) {
      if (fallbackRevert && fallbackRevert.token === myToken) {
        fallbackRevert.proceedAfterRevert = true
        return
      }
      startProceedWithDelta()
      return
    }
    if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
      scheduleFallbackBypass(latestTarget.key, latestTarget.url, latestTarget.state)
      history.back()
      return
    }
    routerReplaceState(latestTarget.state, latestTarget.url)
    shadowReplace(latestTarget.url, latestTarget.key)
    commitBrowserLocation()
  }

  let blocked = false
  for (const guard of navGuards) {
    if (invokeNavGuard(guard, targetUrl, proceed)) {
      blocked = true
      break
    }
  }
  if (!blocked) return false

  if (hasReversibleDelta) {
    const rev: FallbackRevertState = {
      prevKey: prevMeta?.key ?? null,
      prevMeta,
      prevUrl,
      prevState,
      prevShadowIdx,
      lastSeenIdx: targetShadowIdx >= 0 ? targetShadowIdx : prevShadowIdx + delta,
      inFlightDelta: -delta,
      retries: 0,
      latestTarget,
      token: myToken,
      proceedAfterRevert: false,
      timer: null,
    }
    fallbackRevert = rev
    armFallbackRevertTimer(rev)
    history.go(-delta)
    return true
  }

  // Last-resort emergency fallback when neither seq delta nor shadow cursor knows
  // prevUrl's position: synchronously restore prevUrl without guessing/stamping seq.
  routerPushState(stripEntryMeta(prevState), prevUrl)
  shadowPush(prevUrl, null)
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  currentMeta = null
  return true
}

function handlePopstate(): void {
  const nav = getNavigation()
  const targetUrl = readCurrentUrl()
  const targetState: unknown = readHistoryState()
  const targetMeta = readEntryMeta(targetState)
  const validTargetMeta = targetMeta && targetMeta.sid === sessionId ? targetMeta : null

  if (fallbackBypass) {
    const bp = fallbackBypass
    clearFallbackBypass()
    const matches =
      (bp.targetKey && validTargetMeta && validTargetMeta.key === bp.targetKey) ||
      targetUrl === bp.targetUrl
    if (matches) {
      clearPendingTraversals()
      commitBrowserLocation()
      return
    }
    // Unexpected entry landed while bypass was pending: do not skip guards; fall through.
  }

  if (nav) {
    const entryKey = nav.currentEntry?.key ?? null
    const entryId = nav.currentEntry?.id ?? null

    if (navRevert) {
      const rev = navRevert
      if (entryKey === rev.prevKey && (!rev.prevId || entryId === rev.prevId)) {
        navRevert = null
        syncCurrentFromBrowser()
        if (rev.proceedAfterRevert) {
          rev.startProceed()
        }
        return
      }
      // Another traversal (e.g. rapid double-Back) arrived before revert settled:
      // keep the single open guard dialog authoritative, update latest target, and snap back to prevKey.
      rev.latestTarget.key = entryKey
      rev.latestTarget.id = entryId
      rev.latestTarget.url = targetUrl
      rev.latestTarget.state = targetState
      if (findNavEntry(nav, rev.prevKey, rev.prevId)) {
        startNavRevertTraverse(nav, rev)
      } else {
        navRevert = null
        if (readCurrentUrl() !== rev.prevUrl) {
          routerPushState(rev.prevState, rev.prevUrl)
        }
        syncCurrentFromBrowser()
      }
      return
    }

    if (navProceed) {
      const proc = navProceed
      navProceed = null
      const matchesKey = Boolean(entryKey && entryKey === proc.targetKey && (!proc.targetId || entryId === proc.targetId))
      const matchesUrl = targetUrl === proc.targetUrl
      if (matchesKey || matchesUrl) {
        commitBrowserLocation()
        return
      }
      // Unexpected entry landed instead of approved proceed target: evaluate guards normally.
    }

    const prevUrl = currentUrl
    const prevState = currentState
    const prevKey = currentNavKey
    const prevId = currentNavId
    if (navGuards.size > 0 && targetUrl !== prevUrl) {
      if (handleBlockedWithNavigation(nav, prevUrl, prevState, prevKey, prevId, targetUrl, targetState, entryKey, entryId)) {
        return
      }
    }
    commitBrowserLocation()
    return
  }

  // Fallback tier (no window.navigation)
  if (fallbackRevert) {
    const rev = fallbackRevert
    const isBackAtPrev = rev.prevKey
      ? Boolean(validTargetMeta && validTargetMeta.key === rev.prevKey)
      : targetUrl === rev.prevUrl &&
        (rev.prevShadowIdx < 0 || resolveShadowIndex(targetUrl, null, rev.prevShadowIdx) === rev.prevShadowIdx)
    if (isBackAtPrev) {
      clearFallbackRevert()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = validTargetMeta
      if (rev.prevShadowIdx >= 0) shadowIdx = rev.prevShadowIdx
      if (rev.proceedAfterRevert) {
        if (rev.latestTarget.delta !== 0) {
          scheduleFallbackProceed(rev.latestTarget)
          history.go(rev.latestTarget.delta)
        } else {
          routerReplaceState(rev.latestTarget.state, rev.latestTarget.url)
          shadowReplace(rev.latestTarget.url, rev.latestTarget.key)
          commitBrowserLocation()
        }
      }
      return
    }

    // Another traversal arrived mid-revert (e.g. rapid double-Back, or an intermediate step
    // of a multi-step revert). Never bypass the leave guard and never invoke guards twice!
    const { delta: deltaFromPrev, targetShadowIdx: landedShadowIdx } = computeFallbackDelta(
      rev.prevMeta,
      rev.prevUrl,
      rev.prevShadowIdx,
      validTargetMeta,
      targetUrl,
    )
    if (deltaFromPrev !== 0) {
      const landedIdx = landedShadowIdx >= 0 ? landedShadowIdx : rev.prevShadowIdx + deltaFromPrev
      const prevDist = Math.abs(rev.lastSeenIdx - rev.prevShadowIdx)
      const curDist = Math.abs(landedIdx - rev.prevShadowIdx)
      const movedCloser = curDist < prevDist
      if (movedCloser) {
        // Consumed part of our in-flight revert delta while moving back toward prevUrl.
        const step = landedIdx - rev.lastSeenIdx
        rev.inFlightDelta -= step
      } else {
        // User navigated further away: update latest approved target for Confirm.
        rev.latestTarget.key = validTargetMeta?.key ?? null
        rev.latestTarget.meta = validTargetMeta
        rev.latestTarget.url = targetUrl
        rev.latestTarget.state = targetState
        rev.latestTarget.shadowIdx = landedShadowIdx
        rev.latestTarget.delta = deltaFromPrev
      }
      rev.lastSeenIdx = landedIdx
      const totalNeeded = -deltaFromPrev
      const additional = totalNeeded - rev.inFlightDelta
      armFallbackRevertTimer(rev)
      if (additional !== 0) {
        rev.inFlightDelta += additional
        history.go(additional)
      }
      return
    }

    // Could not compute a compensating delta: restore prevUrl cleanly without bypassing guard.
    clearFallbackRevert()
    routerPushState(stripEntryMeta(rev.prevState), rev.prevUrl)
    shadowPush(rev.prevUrl, null)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = null
    return
  }

  if (fallbackProceed) {
    const proc = fallbackProceed
    clearFallbackProceed()
    const matchesKey = Boolean(proc.targetKey && validTargetMeta && validTargetMeta.key === proc.targetKey)
    const matchesUrl = !proc.targetKey && targetUrl === proc.targetUrl
    if (matchesKey || matchesUrl) {
      commitBrowserLocation()
      return
    }
    // Unexpected entry landed instead of approved proceed target: evaluate guards normally.
  }

  const prevUrl = currentUrl
  const prevState = currentState
  const prevMeta = currentMeta
  const prevShadowIdx = shadowIdx
  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    if (
      handleBlockedWithoutNavigation(
        prevUrl,
        prevState,
        prevMeta,
        prevShadowIdx,
        targetUrl,
        targetState,
        validTargetMeta,
      )
    ) {
      return
    }
  }
  commitBrowserLocation()
}

function handleHashchange(): void {
  if (isRouterTraversalPending()) {
    return
  }
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return

  const nav = getNavigation()
  const targetState = readHistoryState()
  if (navGuards.size > 0) {
    if (nav) {
      const entryKey = nav.currentEntry?.key ?? null
      const entryId = nav.currentEntry?.id ?? null
      if (
        handleBlockedWithNavigation(
          nav,
          currentUrl,
          currentState,
          currentNavKey,
          currentNavId,
          targetUrl,
          targetState,
          entryKey,
          entryId,
        )
      ) {
        return
      }
    } else {
      const targetMeta = readEntryMeta(targetState)
      const validTargetMeta = targetMeta && targetMeta.sid === sessionId ? targetMeta : null
      // Standalone hashchange (no preceding popstate) pushes a new unmarked entry at shadowIdx + 1.
      const prevShadowIdx = shadowIdx
      shadowPush(targetUrl, validTargetMeta?.key ?? null)
      if (
        handleBlockedWithoutNavigation(
          currentUrl,
          currentState,
          currentMeta,
          prevShadowIdx,
          targetUrl,
          targetState,
          validTargetMeta,
        )
      ) {
        return
      }
      commitBrowserLocation()
      return
    }
  }
  commitBrowserLocation({ isHashPush: true })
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
