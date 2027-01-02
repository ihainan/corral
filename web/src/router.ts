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
  emptyObj?: true
}

// Inline RFC 4122 v4 fallback so single-file ts.transpileModule tests do not need extra relative import rewrites.
function routerRandomUUID(): string {
  const c = globalThis.crypto
  if (typeof c?.randomUUID === 'function') return c.randomUUID()
  if (typeof c?.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    c.getRandomValues(bytes)
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (ch) => {
    const r = (Math.random() * 16) | 0
    const v = ch === 'x' ? r : (r & 0x3) | 0x8
    return v.toString(16)
  })
}

const sessionId = routerRandomUUID()

let epochCounter = 1
let entryKeyCounter = 1

function makeMeta(epoch: number, seq: number): RouterEntryMeta {
  return { sid: sessionId, epoch, key: `${sessionId}:${entryKeyCounter++}`, seq }
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === 'object' && !Array.isArray(v)
}

function samePublicState(a: unknown, b: unknown, depth = 0): boolean {
  if (Object.is(a, b)) return true
  if (depth >= 6) return false
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return false
    for (let i = 0; i < a.length; i++) {
      if (!samePublicState(a[i], b[i], depth + 1)) return false
    }
    return true
  }
  if (isPlainObject(a) && isPlainObject(b)) {
    const ka = Object.keys(a)
    const kb = Object.keys(b)
    if (ka.length !== kb.length) return false
    for (const k of ka) {
      if (!Object.prototype.hasOwnProperty.call(b, k) || !samePublicState(a[k], b[k], depth + 1)) return false
    }
    return true
  }
  return false
}

function readEntryMeta(state: unknown): RouterEntryMeta | null {
  if (!isPlainObject(state)) return null
  const raw = state[ROUTER_META_KEY]
  if (!isPlainObject(raw)) return null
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
  if (isPlainObject(state)) {
    const publicKeys = Object.keys(state).filter((k) => k !== ROUTER_META_KEY)
    if (publicKeys.length === 0) {
      const prevRaw = state[ROUTER_META_KEY]
      const wasNullEnvelope = isPlainObject(prevRaw) && prevRaw.emptyObj !== true
      return {
        [ROUTER_META_KEY]: wasNullEnvelope ? meta : { ...meta, emptyObj: true as const },
      }
    }
    return { ...state, [ROUTER_META_KEY]: meta }
  }
  return state
}

function stripEntryMeta(state: unknown): unknown {
  if (!isPlainObject(state)) return state
  if (!(ROUTER_META_KEY in state)) return state
  const raw = state[ROUTER_META_KEY]
  const copy = { ...state }
  delete copy[ROUTER_META_KEY]
  if (Object.keys(copy).length === 0) {
    return isPlainObject(raw) && raw.emptyObj === true ? {} : null
  }
  return copy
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
const wrappedHistory = typeof history !== 'undefined' ? history : null
const rawPushState =
  wrappedHistory && typeof wrappedHistory.pushState === 'function'
    ? wrappedHistory.pushState.bind(wrappedHistory)
    : null
const rawReplaceState =
  wrappedHistory && typeof wrappedHistory.replaceState === 'function'
    ? wrappedHistory.replaceState.bind(wrappedHistory)
    : null

function readHistoryLength(): number {
  return typeof history !== 'undefined' && typeof history.length === 'number' ? history.length : 0
}

function hasHistoryGo(): boolean {
  return typeof history !== 'undefined' && typeof history.go === 'function'
}

let inRouterHistoryCall = false

function routerPushState(data: unknown, url?: string | URL | null): void {
  if (typeof history === 'undefined') return
  replacedWhileGuardedUrl = null
  inRouterHistoryCall = true
  try {
    if (history === wrappedHistory && rawPushState) {
      rawPushState(data, '', url)
    } else if (typeof history.pushState === 'function') {
      history.pushState(data, '', url)
    } else {
      return
    }
    lastHistoryLength = readHistoryLength()
  } finally {
    inRouterHistoryCall = false
  }
}

function routerReplaceState(data: unknown, url?: string | URL | null): void {
  if (typeof history === 'undefined') return
  inRouterHistoryCall = true
  try {
    if (history === wrappedHistory && rawReplaceState) {
      rawReplaceState(data, '', url)
    } else if (typeof history.replaceState === 'function') {
      history.replaceState(data, '', url)
    } else {
      return
    }
    lastHistoryLength = readHistoryLength()
  } finally {
    inRouterHistoryCall = false
  }
}

interface ShadowEntry {
  url: string
  key: string | null
  publicState: unknown
}

interface PendingNavigate {
  to: string
  replace: boolean
  state: unknown
  onCommitted?: () => void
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
  pendingNavigate: PendingNavigate | null
  startProceed: () => void
}

interface NavProceedState {
  targetKey: string | null
  targetId: string | null
  targetUrl: string
  targetState: unknown
}

interface FallbackTargetRef {
  key: string | null
  meta: RouterEntryMeta | null
  url: string
  state: unknown
  publicState: unknown
  shadowIdx: number
  delta: number
}

interface FallbackRevertState {
  prevKey: string | null
  prevMeta: RouterEntryMeta | null
  prevUrl: string
  prevState: unknown
  prevPublicState: unknown
  prevShadowIdx: number
  lastSeenIdx: number
  inFlightGoOps: number
  compensationsUsed: number
  latestTarget: FallbackTargetRef
  token: number
  proceedAfterRevert: boolean
  pendingNavigate: PendingNavigate | null
  timer: ReturnType<typeof setTimeout> | null
  settleTimer: ReturnType<typeof setTimeout> | null
}

interface FallbackProceedState {
  targetKey: string | null
  targetUrl: string
  targetState: unknown
  targetPublicState: unknown
  targetShadowIdx: number
  timer: ReturnType<typeof setTimeout> | null
}

interface FallbackBypassState {
  targetKey: string | null
  targetUrl: string
  targetState: unknown
  targetPublicState: unknown
  timer: ReturnType<typeof setTimeout> | null
}

// Committed router state (matches what React listeners last observed).
let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentNavKey: string | null = getNavigation()?.currentEntry?.key ?? null
let currentNavId: string | null = getNavigation()?.currentEntry?.id ?? null
let currentMeta: RouterEntryMeta | null = null
let committedShadowIdx = 0

// Latest browser cursor state (updated even on external pushState/replaceState calls).
let browserMeta: RouterEntryMeta | null = null
let shadowEntries: ShadowEntry[] = [{ url: currentUrl, key: null, publicState: stripEntryMeta(currentState) }]
let shadowIdx = 0
let lastHistoryLength = readHistoryLength()
let replacedWhileGuardedUrl: string | null = null
let pendingNativeFragmentUrl: string | null = null

let guardToken = 0
let navRevert: NavRevertState | null = null
let navProceed: NavProceedState | null = null
let fallbackRevert: FallbackRevertState | null = null
let fallbackProceed: FallbackProceedState | null = null
let fallbackBypass: FallbackBypassState | null = null

export function isRouterTraversalPending(): boolean {
  return Boolean(navRevert || navProceed || fallbackRevert || fallbackProceed || fallbackBypass)
}

function shadowPush(url: string, key: string | null, publicState: unknown): void {
  if (shadowIdx < 0 || shadowIdx >= shadowEntries.length) {
    shadowEntries = [{ url, key, publicState }]
    shadowIdx = 0
    return
  }
  shadowEntries = shadowEntries.slice(0, shadowIdx + 1)
  shadowEntries.push({ url, key, publicState })
  shadowIdx = shadowEntries.length - 1
}

function shadowReplace(url: string, key: string | null, publicState: unknown): void {
  if (shadowIdx >= 0 && shadowIdx < shadowEntries.length) {
    shadowEntries[shadowIdx] = { url, key, publicState }
  } else {
    shadowEntries = [{ url, key, publicState }]
    shadowIdx = 0
  }
}

// Resolves a browser history slot in fallback mode (no window.navigation).
// Fundamental browser History API limitation: when window.navigation is unavailable
// and two symmetric unmarked null-state entries share the exact same URL and state
// on both sides of fromIdx (e.g. /agents(null) <-> /settings <-> /agents(null)),
// direction cannot be proven without guessing; in that ambiguous case we return -1
// and fail safe to preserving the dirty draft on prevUrl.
function resolveShadowIndex(
  targetUrl: string,
  targetKey: string | null,
  targetPublicState: unknown,
  fromIdx: number,
): number {
  if (targetKey !== null) {
    for (let i = 0; i < shadowEntries.length; i++) {
      if (shadowEntries[i].key === targetKey) return i
    }
    return -1
  }
  if (fromIdx >= 0 && fromIdx < shadowEntries.length) {
    const cur = shadowEntries[fromIdx]
    if (cur.key === null && cur.url === targetUrl && samePublicState(cur.publicState, targetPublicState)) {
      return fromIdx
    }
  }
  const matches: number[] = []
  for (let i = 0; i < shadowEntries.length; i++) {
    if (i === fromIdx) continue
    const e = shadowEntries[i]
    if (e.key === null && e.url === targetUrl && samePublicState(e.publicState, targetPublicState)) {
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
  prevPublicState: unknown,
  prevShadowIdx: number,
  targetMeta: RouterEntryMeta | null,
  targetUrl: string,
  targetPublicState: unknown,
): { delta: number; targetShadowIdx: number } {
  if (
    prevMeta &&
    targetMeta &&
    prevMeta.sid === sessionId &&
    targetMeta.sid === sessionId &&
    prevMeta.epoch === targetMeta.epoch &&
    targetMeta.seq !== prevMeta.seq
  ) {
    const targetShadowIdx = resolveShadowIndex(targetUrl, targetMeta.key, targetPublicState, prevShadowIdx)
    return { delta: targetMeta.seq - prevMeta.seq, targetShadowIdx }
  }
  if (
    prevShadowIdx >= 0 &&
    prevShadowIdx < shadowEntries.length &&
    shadowEntries[prevShadowIdx].url === prevUrl &&
    shadowEntries[prevShadowIdx].key === (prevMeta?.key ?? null) &&
    samePublicState(shadowEntries[prevShadowIdx].publicState, prevPublicState)
  ) {
    const targetShadowIdx = resolveShadowIndex(
      targetUrl,
      targetMeta?.key ?? null,
      targetPublicState,
      prevShadowIdx,
    )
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
  browserMeta = currentMeta
  shadowEntries = [{ url: currentUrl, key: currentMeta?.key ?? null, publicState: stripEntryMeta(currentState) }]
  shadowIdx = 0
  committedShadowIdx = 0
}

// Wrap raw history.pushState / history.replaceState once to keep router cursor and
// shadow history synchronized when callers mutate history outside navigate(), without
// advancing committed currentUrl past an active dirty leave guard.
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
        const newUrl = readCurrentUrl()
        if (!isRouterTraversalPending() && (newUrl === currentUrl || navGuards.size === 0)) {
          syncCurrentFromBrowser()
        }
        return
      }
      // Fallback tier: stamp any non-null plain object (e.g. AgentsChat { agentsFromList: true }
      // or Conversation { ...history.state, corralSub: true }) with a fresh unique key/seq,
      // while leaving null/undefined state untouched so unmarked null-state entries stay null.
      const liveBefore = readEntryMeta(readHistoryState())
      const baseMeta =
        browserMeta && liveBefore && liveBefore.sid === sessionId && liveBefore.key === browserMeta.key
          ? browserMeta
          : null
      let nextData = data
      let nextMeta: RouterEntryMeta | null = null
      const publicState = stripEntryMeta(data)
      if (isPlainObject(data)) {
        nextMeta = baseMeta ? makeMeta(baseMeta.epoch, baseMeta.seq + 1) : makeMeta(++epochCounter, 0)
        nextData = withEntryMeta(data, nextMeta)
      }
      rawPushState(nextData, unused, url)
      const newUrl = readCurrentUrl()
      lastHistoryLength = readHistoryLength()
      replacedWhileGuardedUrl = null
      browserMeta = nextMeta
      shadowPush(newUrl, nextMeta?.key ?? null, publicState)
      if (!isRouterTraversalPending() && (newUrl === currentUrl || navGuards.size === 0)) {
        currentUrl = newUrl
        currentState = readHistoryState()
        currentMeta = nextMeta
        committedShadowIdx = shadowIdx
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
        const newUrl = readCurrentUrl()
        if (!isRouterTraversalPending() && (newUrl === currentUrl || navGuards.size === 0)) {
          syncCurrentFromBrowser()
        }
        return
      }
      const liveBefore = readEntryMeta(readHistoryState())
      const baseMeta =
        browserMeta && liveBefore && liveBefore.sid === sessionId && liveBefore.key === browserMeta.key
          ? browserMeta
          : null
      let nextData = data
      let nextMeta: RouterEntryMeta | null = null
      const publicState = stripEntryMeta(data)
      if (isPlainObject(data)) {
        // Always mint a fresh RouterEntryMeta.key on replaceState (never reuse baseMeta.key)
        // so an external replaceState(history.state, '', '/other') can never spoof prevKey.
        nextMeta = baseMeta ? makeMeta(baseMeta.epoch, baseMeta.seq) : makeMeta(++epochCounter, 0)
        nextData = withEntryMeta(data, nextMeta)
      }
      rawReplaceState(nextData, unused, url)
      const newUrl = readCurrentUrl()
      lastHistoryLength = readHistoryLength()
      browserMeta = nextMeta
      shadowReplace(newUrl, nextMeta?.key ?? null, publicState)
      if (!isRouterTraversalPending() && (newUrl === currentUrl || navGuards.size === 0)) {
        replacedWhileGuardedUrl = null
        currentUrl = newUrl
        currentState = readHistoryState()
        currentMeta = nextMeta
        committedShadowIdx = shadowIdx
      } else if (!isRouterTraversalPending() && newUrl !== currentUrl && navGuards.size > 0) {
        replacedWhileGuardedUrl = newUrl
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
  if (fallbackRevert?.settleTimer !== null && fallbackRevert?.settleTimer !== undefined) {
    clearTimeout(fallbackRevert.settleTimer)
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
    const curLen = readHistoryLength()
    const grewHistory = curLen > lastHistoryLength
    lastHistoryLength = curLen
    const meta = readEntryMeta(currentState)
    currentMeta = meta && meta.sid === sessionId ? meta : null
    browserMeta = currentMeta
    const publicState = stripEntryMeta(currentState)
    const matchedNativeFragment =
      pendingNativeFragmentUrl !== null && currentUrl === pendingNativeFragmentUrl && currentMeta === null
    if (matchedNativeFragment) pendingNativeFragmentUrl = null
    if (opts?.isHashPush || ((grewHistory || matchedNativeFragment) && currentMeta === null)) {
      shadowPush(currentUrl, currentMeta?.key ?? null, publicState)
    } else {
      const idx = resolveShadowIndex(currentUrl, currentMeta?.key ?? null, publicState, shadowIdx)
      if (idx >= 0) {
        shadowIdx = idx
      } else if (currentMeta === null) {
        // Native fragment navigation (<a href="#hash">) fires popstate before hashchange
        // with an unmarked null-state entry not yet present in shadowEntries; record it here.
        shadowPush(currentUrl, null, publicState)
      }
    }
    committedShadowIdx = shadowIdx
  }
}

function commitBrowserLocation(opts?: { isHashPush?: boolean }): void {
  syncCurrentFromBrowser(opts)
  listeners.forEach((l) => l())
}

function executePendingNavigate(pn: PendingNavigate): void {
  navigate(pn.to, pn.replace, pn.state, true, pn.onCommitted)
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
  // If an async revert back to prevUrl is currently in flight, queue this approved
  // navigation behind it so we push/replace from prevUrl once the revert settles
  // rather than truncating history from the transient target slot.
  if (navRevert) {
    guardToken++
    navRevert.proceedAfterRevert = false
    navRevert.pendingNavigate = { to, replace, state, onCommitted }
    return true
  }
  if (fallbackRevert) {
    guardToken++
    fallbackRevert.proceedAfterRevert = false
    fallbackRevert.pendingNavigate = { to, replace, state, onCommitted }
    return true
  }
  guardToken++
  replacedWhileGuardedUrl = null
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
      browserMeta && liveMeta && liveMeta.sid === sessionId && liveMeta.key === browserMeta.key ? browserMeta : null
    let nextMeta: RouterEntryMeta | null
    if (replace) {
      nextMeta = validCurrent ? makeMeta(validCurrent.epoch, validCurrent.seq) : null
    } else if (validCurrent) {
      nextMeta = makeMeta(validCurrent.epoch, validCurrent.seq + 1)
    } else {
      nextMeta = makeMeta(++epochCounter, 0)
    }
    const publicState = stripEntryMeta(state)
    const nextState = nextMeta ? withEntryMeta(state, nextMeta) : publicState
    if (replace) routerReplaceState(nextState, to)
    else routerPushState(nextState, to)
    lastHistoryLength = readHistoryLength()
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = nextMeta
    browserMeta = nextMeta
    if (replace) shadowReplace(currentUrl, nextMeta?.key ?? null, publicState)
    else shadowPush(currentUrl, nextMeta?.key ?? null, publicState)
    committedShadowIdx = shadowIdx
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
      syncCurrentFromBrowser()
      if (rev.pendingNavigate) {
        executePendingNavigate(rev.pendingNavigate)
      } else if (rev.proceedAfterRevert) {
        rev.startProceed()
      }
    },
    () => {
      if (navRevert !== rev || rev.attempt !== attempt) return
      if (rev.pendingNavigate) {
        const pn = rev.pendingNavigate
        navRevert = null
        syncCurrentFromBrowser()
        executePendingNavigate(pn)
        return
      }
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

function pushFreshFallbackTarget(targetUrl: string, targetState: unknown): void {
  const cleanState = stripEntryMeta(targetState)
  const freshMeta = makeMeta(++epochCounter, 0)
  const nextState = isPlainObject(cleanState) ? withEntryMeta(cleanState, freshMeta) : withEntryMeta(null, freshMeta)
  routerPushState(nextState, targetUrl)
  shadowPush(targetUrl, freshMeta.key, cleanState)
  browserMeta = freshMeta
  commitBrowserLocation()
}

function scheduleFallbackBypass(
  targetKey: string | null,
  targetUrl: string,
  targetState: unknown,
  targetPublicState: unknown,
): void {
  clearFallbackBypass()
  const bp: FallbackBypassState = {
    targetKey,
    targetUrl,
    targetState,
    targetPublicState,
    timer: null,
  }
  bp.timer = setTimeout(() => {
    if (fallbackBypass !== bp) return
    clearFallbackBypass()
    if (readCurrentUrl() === bp.targetUrl) {
      commitBrowserLocation()
      return
    }
    pushFreshFallbackTarget(bp.targetUrl, bp.targetState)
  }, FALLBACK_TRAVERSAL_TIMEOUT_MS)
  fallbackBypass = bp
}

function scheduleFallbackProceed(target: FallbackTargetRef): void {
  clearFallbackProceed()
  const proc: FallbackProceedState = {
    targetKey: target.key,
    targetUrl: target.url,
    targetState: target.state,
    targetPublicState: target.publicState,
    targetShadowIdx: target.shadowIdx,
    timer: null,
  }
  proc.timer = setTimeout(() => {
    if (fallbackProceed !== proc) return
    clearFallbackProceed()
    // Browser ignored history.go(delta): never overwrite current slot with targetState's old key/seq.
    if (readCurrentUrl() === proc.targetUrl) {
      commitBrowserLocation()
      return
    }
    pushFreshFallbackTarget(proc.targetUrl, proc.targetState)
  }, FALLBACK_TRAVERSAL_TIMEOUT_MS)
  fallbackProceed = proc
}

// Armed ONCE when fallbackRevert is created and never extended/reset on intermediate popstates.
function armFallbackRevertOnce(rev: FallbackRevertState): void {
  rev.timer = setTimeout(() => {
    if (fallbackRevert !== rev) return
    clearFallbackRevert()
    const liveUrl = readCurrentUrl()
    const liveState = readHistoryState()
    const liveMeta = readEntryMeta(liveState)
    const validLive = liveMeta && liveMeta.sid === sessionId ? liveMeta : null
    const livePublic = stripEntryMeta(liveState)
    const atPrev = rev.prevKey
      ? validLive?.key === rev.prevKey && liveUrl === rev.prevUrl
      : liveUrl === rev.prevUrl && samePublicState(livePublic, rev.prevPublicState)
    if (atPrev) {
      currentUrl = liveUrl
      currentState = liveState
      currentMeta = validLive
      browserMeta = validLive
      if (rev.prevShadowIdx >= 0) {
        shadowIdx = rev.prevShadowIdx
        committedShadowIdx = rev.prevShadowIdx
      }
      if (rev.pendingNavigate) {
        executePendingNavigate(rev.pendingNavigate)
      } else if (rev.proceedAfterRevert) {
        if (rev.latestTarget.delta !== 0 && hasHistoryGo()) {
          scheduleFallbackProceed(rev.latestTarget)
          history.go(rev.latestTarget.delta)
        } else {
          pushFreshFallbackTarget(rev.latestTarget.url, rev.latestTarget.state)
        }
      }
      return
    }
    if (rev.pendingNavigate) {
      executePendingNavigate(rev.pendingNavigate)
      return
    }
    if (rev.proceedAfterRevert) {
      if (readCurrentUrl() === rev.latestTarget.url) {
        commitBrowserLocation()
      } else {
        pushFreshFallbackTarget(rev.latestTarget.url, rev.latestTarget.state)
      }
      return
    }
    // Single-step emergency restore so dirty draft is preserved with zero further history.go calls.
    // Sync shadowIdx to the browser's actual current slot before pushing so shadowEntries stays aligned.
    const liveIdx = resolveShadowIndex(liveUrl, validLive?.key ?? null, livePublic, rev.prevShadowIdx)
    if (liveIdx >= 0) shadowIdx = liveIdx
    if (readCurrentUrl() !== rev.prevUrl) {
      const stripped = stripEntryMeta(rev.prevState)
      routerPushState(stripped, rev.prevUrl)
      shadowPush(rev.prevUrl, null, stripped)
    }
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = null
    browserMeta = null
    committedShadowIdx = shadowIdx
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
  const sameEntryInPlace = Boolean(prevKey && targetKey === prevKey && targetUrl !== prevUrl)
  const canTraverseBack = Boolean(!sameEntryInPlace && prevKey && prevKey !== targetKey && findNavEntry(nav, prevKey, prevId))
  let didPushFallback = false
  let didReplaceInPlace = false
  const latestTarget: NavTargetRef = {
    key: targetKey,
    id: targetId,
    url: targetUrl,
    state: targetState,
  }

  const startProceedToTarget = () => {
    const curNav = getNavigation()
    if (!curNav) {
      pushFreshFallbackTarget(latestTarget.url, latestTarget.state)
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
    if (didReplaceInPlace) {
      routerReplaceState(latestTarget.state, latestTarget.url)
      commitBrowserLocation()
      return
    }
    if (didPushFallback) {
      const curNav = getNavigation()
      if (curNav && latestTarget.key && findNavEntry(curNav, latestTarget.key, latestTarget.id)) {
        beginNavProceed(curNav, latestTarget.key, latestTarget.id, latestTarget.url, latestTarget.state)
        return
      }
      if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
        scheduleFallbackBypass(null, latestTarget.url, latestTarget.state, stripEntryMeta(latestTarget.state))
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

  if (sameEntryInPlace) {
    // External replaceState overwrote the current history slot in-place; restore prevUrl
    // in-place via replaceState so Forward history entries remain 100% intact.
    didReplaceInPlace = true
    routerReplaceState(prevState, prevUrl)
    syncCurrentFromBrowser()
    return true
  }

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
      pendingNavigate: null,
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
  const prevPublicState = stripEntryMeta(prevState)
  const targetPublicState = stripEntryMeta(targetState)
  const { delta, targetShadowIdx } = computeFallbackDelta(
    prevMeta,
    prevUrl,
    prevPublicState,
    prevShadowIdx,
    targetMeta,
    targetUrl,
    targetPublicState,
  )
  const isInPlaceReplace = Boolean(
    replacedWhileGuardedUrl !== null && targetUrl === replacedWhileGuardedUrl && delta === 0,
  )
  replacedWhileGuardedUrl = null
  const hasReversibleDelta = !isInPlaceReplace && delta !== 0 && hasHistoryGo()

  const latestTarget: FallbackTargetRef = {
    key: targetMeta?.key ?? null,
    meta: targetMeta,
    url: targetUrl,
    state: targetState,
    publicState: targetPublicState,
    shadowIdx: targetShadowIdx,
    delta,
  }

  const startProceedWithDelta = () => {
    const liveState = readHistoryState()
    const liveMeta = readEntryMeta(liveState)
    const validLive = liveMeta && liveMeta.sid === sessionId ? liveMeta : null
    const liveUrl = readCurrentUrl()
    const livePublic = stripEntryMeta(liveState)
    const alreadyAtTarget = latestTarget.key
      ? validLive?.key === latestTarget.key
      : validLive === null &&
        liveUrl === latestTarget.url &&
        samePublicState(livePublic, latestTarget.publicState) &&
        resolveShadowIndex(liveUrl, null, livePublic, prevShadowIdx) === latestTarget.shadowIdx
    if (alreadyAtTarget) {
      commitBrowserLocation()
      return
    }
    const atPrev = prevMeta
      ? validLive?.key === prevMeta.key && liveUrl === prevUrl
      : validLive === null &&
        liveUrl === prevUrl &&
        samePublicState(livePublic, prevPublicState) &&
        (prevShadowIdx < 0 || resolveShadowIndex(liveUrl, null, livePublic, prevShadowIdx) === prevShadowIdx)
    if (atPrev && latestTarget.delta !== 0 && hasHistoryGo()) {
      scheduleFallbackProceed(latestTarget)
      history.go(latestTarget.delta)
      return
    }
    pushFreshFallbackTarget(latestTarget.url, latestTarget.state)
  }

  const proceed = () => {
    if (myToken !== guardToken) return
    guardToken++
    if (isInPlaceReplace) {
      routerReplaceState(latestTarget.state, latestTarget.url)
      shadowReplace(latestTarget.url, latestTarget.key, latestTarget.publicState)
      commitBrowserLocation()
      return
    }
    if (hasReversibleDelta) {
      if (fallbackRevert && fallbackRevert.token === myToken) {
        fallbackRevert.proceedAfterRevert = true
        return
      }
      startProceedWithDelta()
      return
    }
    if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
      scheduleFallbackBypass(latestTarget.key, latestTarget.url, latestTarget.state, latestTarget.publicState)
      history.back()
      return
    }
    pushFreshFallbackTarget(latestTarget.url, latestTarget.state)
  }

  let blocked = false
  for (const guard of navGuards) {
    if (invokeNavGuard(guard, targetUrl, proceed)) {
      blocked = true
      break
    }
  }
  if (!blocked) return false

  if (isInPlaceReplace) {
    // External replaceState overwrote the current slot in-place; restore prevUrl in-place
    // via replaceState so Forward history entries remain 100% intact.
    routerReplaceState(prevState, prevUrl)
    shadowReplace(prevUrl, prevMeta?.key ?? null, prevPublicState)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = prevMeta
    browserMeta = prevMeta
    if (prevShadowIdx >= 0) {
      shadowIdx = prevShadowIdx
      committedShadowIdx = prevShadowIdx
    }
    return true
  }

  if (hasReversibleDelta) {
    const rev: FallbackRevertState = {
      prevKey: prevMeta?.key ?? null,
      prevMeta,
      prevUrl,
      prevState,
      prevPublicState,
      prevShadowIdx,
      lastSeenIdx: targetShadowIdx >= 0 ? targetShadowIdx : prevShadowIdx + delta,
      inFlightGoOps: 1,
      compensationsUsed: 0,
      latestTarget,
      token: myToken,
      proceedAfterRevert: false,
      pendingNavigate: null,
      timer: null,
      settleTimer: null,
    }
    fallbackRevert = rev
    armFallbackRevertOnce(rev)
    history.go(-delta)
    return true
  }

  // Last-resort emergency fallback when neither seq delta nor shadow cursor knows
  // prevUrl's position: synchronously restore prevUrl without guessing/stamping seq.
  const stripped = stripEntryMeta(prevState)
  routerPushState(stripped, prevUrl)
  shadowPush(prevUrl, null, stripped)
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  currentMeta = null
  browserMeta = null
  committedShadowIdx = shadowIdx
  return true
}

function handlePopstate(): void {
  const nav = getNavigation()
  const targetUrl = readCurrentUrl()
  const targetState: unknown = readHistoryState()
  const targetMeta = readEntryMeta(targetState)
  const validTargetMeta = targetMeta && targetMeta.sid === sessionId ? targetMeta : null
  const targetPublicState = stripEntryMeta(targetState)

  if (fallbackBypass) {
    const bp = fallbackBypass
    clearFallbackBypass()
    const matches = bp.targetKey
      ? Boolean(validTargetMeta && validTargetMeta.key === bp.targetKey)
      : validTargetMeta === null &&
        targetUrl === bp.targetUrl &&
        samePublicState(targetPublicState, bp.targetPublicState)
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
        if (rev.pendingNavigate) {
          executePendingNavigate(rev.pendingNavigate)
        } else if (rev.proceedAfterRevert) {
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
        if (rev.pendingNavigate) {
          executePendingNavigate(rev.pendingNavigate)
        }
      }
      return
    }

    if (navProceed) {
      const proc = navProceed
      navProceed = null
      const matches = proc.targetKey
        ? Boolean(entryKey && entryKey === proc.targetKey && (!proc.targetId || entryId === proc.targetId))
        : targetUrl === proc.targetUrl
      if (matches) {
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
      ? Boolean(validTargetMeta && validTargetMeta.key === rev.prevKey && targetUrl === rev.prevUrl)
      : validTargetMeta === null &&
        targetUrl === rev.prevUrl &&
        samePublicState(targetPublicState, rev.prevPublicState) &&
        (rev.prevShadowIdx < 0 || resolveShadowIndex(targetUrl, null, targetPublicState, rev.prevShadowIdx) === rev.prevShadowIdx)
    if (isBackAtPrev) {
      clearFallbackRevert()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = validTargetMeta
      browserMeta = validTargetMeta
      if (rev.prevShadowIdx >= 0) {
        shadowIdx = rev.prevShadowIdx
        committedShadowIdx = rev.prevShadowIdx
      }
      if (rev.pendingNavigate) {
        executePendingNavigate(rev.pendingNavigate)
      } else if (rev.proceedAfterRevert) {
        if (rev.latestTarget.delta !== 0 && hasHistoryGo()) {
          scheduleFallbackProceed(rev.latestTarget)
          history.go(rev.latestTarget.delta)
        } else {
          pushFreshFallbackTarget(rev.latestTarget.url, rev.latestTarget.state)
        }
      }
      return
    }

    // Another traversal arrived mid-revert (e.g. rapid double-Back, or go(-2) + Forward).
    // Strictly bounded: never reset the 300ms timer, and issue at most ONE compensation
    // history.go call total so infinite ping-pong is mathematically impossible.
    const { delta: deltaFromPrev, targetShadowIdx: landedShadowIdx } = computeFallbackDelta(
      rev.prevMeta,
      rev.prevUrl,
      rev.prevPublicState,
      rev.prevShadowIdx,
      validTargetMeta,
      targetUrl,
      targetPublicState,
    )
    if (deltaFromPrev !== 0) {
      const landedIdx = landedShadowIdx >= 0 ? landedShadowIdx : rev.prevShadowIdx + deltaFromPrev
      const prevOffset = rev.lastSeenIdx - rev.prevShadowIdx
      const curOffset = landedIdx - rev.prevShadowIdx
      const sameSide = prevOffset !== 0 && Math.sign(curOffset) === Math.sign(prevOffset)
      const movedFurtherSameSide = sameSide && Math.abs(curOffset) > Math.abs(prevOffset)
      const movedCloserSameSide = sameSide && Math.abs(curOffset) < Math.abs(prevOffset)
      const crossedOverPrev = prevOffset !== 0 && Math.sign(curOffset) !== Math.sign(prevOffset)

      if (rev.settleTimer !== null) {
        clearTimeout(rev.settleTimer)
        rev.settleTimer = null
      }

      if (movedFurtherSameSide) {
        // User navigated further away on the same side (e.g. rapid double-Back 2 -> 1 -> 0,
        // which in Chromium supersedes the earlier queued history.go): update latestTarget
        // and issue at most one full compensating history.go(-deltaFromPrev).
        rev.latestTarget.key = validTargetMeta?.key ?? null
        rev.latestTarget.meta = validTargetMeta
        rev.latestTarget.url = targetUrl
        rev.latestTarget.state = targetState
        rev.latestTarget.publicState = targetPublicState
        rev.latestTarget.shadowIdx = landedShadowIdx
        rev.latestTarget.delta = deltaFromPrev
        rev.lastSeenIdx = landedIdx
        if (rev.compensationsUsed < 1 && hasHistoryGo()) {
          rev.compensationsUsed++
          rev.inFlightGoOps = 1
          history.go(-deltaFromPrev)
        }
        return
      }

      if (movedCloserSameSide) {
        // Either our queued revert stepped closer or user moved closer (e.g. go(-2) + Forward).
        // Wait briefly to see if the original in-flight go completes; if it was superseded and
        // we remain here after 80ms (still within the single unresettable 300ms deadline), issue
        // our single allowed compensation.
        rev.lastSeenIdx = landedIdx
        if (rev.compensationsUsed < 1 && hasHistoryGo()) {
          const expectedLandedIdx = landedIdx
          const expectedDelta = -deltaFromPrev
          rev.settleTimer = setTimeout(() => {
            if (fallbackRevert !== rev || rev.compensationsUsed >= 1 || !hasHistoryGo()) return
            rev.settleTimer = null
            if (rev.lastSeenIdx === expectedLandedIdx) {
              rev.compensationsUsed++
              rev.inFlightGoOps = 1
              history.go(expectedDelta)
            }
          }, 80)
        }
        return
      }

      if (crossedOverPrev) {
        // Initial revert overshot past prevUrl (e.g. go(-2) to 0, user Forward to 1, then queued go(+2) hit 3).
        rev.inFlightGoOps = Math.max(0, rev.inFlightGoOps - 1)
        rev.lastSeenIdx = landedIdx
        if (rev.inFlightGoOps === 0 && rev.compensationsUsed < 1 && hasHistoryGo()) {
          rev.compensationsUsed++
          rev.inFlightGoOps = 1
          history.go(-deltaFromPrev)
          return
        }
      }
    }

    // Compensation budget exhausted or delta unknown: clear revert and restore prevUrl cleanly
    // without issuing further history.go calls. If we landed back on the exact same slot (e.g.
    // external replaceState overwrote prevUrl's slot with a new key/URL before Back), restore
    // prevUrl in-place via replaceState; otherwise fall back to single-step pushState.
    clearFallbackRevert()
    if (rev.pendingNavigate) {
      executePendingNavigate(rev.pendingNavigate)
      return
    }
    const sameReplacedSlot = Boolean(
      rev.prevMeta &&
        validTargetMeta &&
        validTargetMeta.epoch === rev.prevMeta.epoch &&
        validTargetMeta.seq === rev.prevMeta.seq,
    )
    if (sameReplacedSlot) {
      routerReplaceState(rev.prevState, rev.prevUrl)
      shadowReplace(rev.prevUrl, rev.prevMeta?.key ?? null, rev.prevPublicState)
      currentUrl = readCurrentUrl()
      currentState = readHistoryState()
      currentMeta = rev.prevMeta
      browserMeta = rev.prevMeta
      if (rev.prevShadowIdx >= 0) {
        shadowIdx = rev.prevShadowIdx
        committedShadowIdx = rev.prevShadowIdx
      }
      return
    }
    const curIdx = resolveShadowIndex(targetUrl, validTargetMeta?.key ?? null, targetPublicState, rev.prevShadowIdx)
    if (curIdx >= 0) shadowIdx = curIdx
    const stripped = stripEntryMeta(rev.prevState)
    routerPushState(stripped, rev.prevUrl)
    shadowPush(rev.prevUrl, null, stripped)
    currentUrl = readCurrentUrl()
    currentState = readHistoryState()
    currentMeta = null
    browserMeta = null
    committedShadowIdx = shadowIdx
    return
  }

  if (fallbackProceed) {
    const proc = fallbackProceed
    clearFallbackProceed()
    const matches = proc.targetKey
      ? Boolean(validTargetMeta && validTargetMeta.key === proc.targetKey)
      : validTargetMeta === null &&
        targetUrl === proc.targetUrl &&
        samePublicState(targetPublicState, proc.targetPublicState)
    if (matches) {
      commitBrowserLocation()
      return
    }
    // Unexpected entry landed instead of approved proceed target: evaluate guards normally.
  }

  const prevUrl = currentUrl
  const prevState = currentState
  const prevMeta = currentMeta
  const prevShadowIdx = committedShadowIdx
  // In a real browser, every pushState/replaceState mints a unique RouterEntryMeta.key,
  // so two distinct URLs cannot share validTargetMeta.key === currentMeta.key. If they
  // match on a cross-URL popstate (e.g. a single-slot test history stub that does not
  // restore per-entry state inside back()), treat the stale target metadata as null.
  const staleStubMeta = Boolean(
    targetUrl !== prevUrl && validTargetMeta && prevMeta && validTargetMeta.key === prevMeta.key,
  )
  const effectiveTargetMeta = staleStubMeta ? null : validTargetMeta
  const curLen = readHistoryLength()
  const grewHistory = curLen > lastHistoryLength
  const matchedNativeFragment =
    pendingNativeFragmentUrl !== null && targetUrl === pendingNativeFragmentUrl && effectiveTargetMeta === null
  if (matchedNativeFragment) pendingNativeFragmentUrl = null
  const isNewFragmentPush = (grewHistory || matchedNativeFragment) && effectiveTargetMeta === null
  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    if (isNewFragmentPush) {
      lastHistoryLength = curLen
      shadowPush(targetUrl, null, targetPublicState)
    }
    if (
      handleBlockedWithoutNavigation(
        prevUrl,
        prevState,
        prevMeta,
        prevShadowIdx,
        targetUrl,
        targetState,
        effectiveTargetMeta,
      )
    ) {
      return
    }
    if (isNewFragmentPush) {
      // Already pushed to shadowEntries above; commit without pushing twice.
      replacedWhileGuardedUrl = null
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = null
      browserMeta = null
      committedShadowIdx = shadowIdx
      listeners.forEach((l) => l())
      return
    }
  }
  replacedWhileGuardedUrl = null
  if (isNewFragmentPush) {
    commitBrowserLocation({ isHashPush: true })
  } else {
    commitBrowserLocation()
  }
  if (staleStubMeta) {
    currentMeta = null
    browserMeta = null
  }
}

function handleHashchange(): void {
  if (isRouterTraversalPending()) {
    return
  }
  replacedWhileGuardedUrl = null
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
      const prevShadowIdx = committedShadowIdx
      shadowPush(targetUrl, validTargetMeta?.key ?? null, stripEntryMeta(targetState))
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

function handleWindowClick(e: Event): void {
  if (getNavigation()) return
  if ((e as { defaultPrevented?: boolean }).defaultPrevented) return
  const target = e.target as { closest?: (sel: string) => Element | null } | null
  const anchor = typeof target?.closest === 'function' ? target.closest('a[href]') : null
  if (!anchor) return
  const rawHref = anchor.getAttribute('href')
  if (!rawHref) return
  if (anchor.hasAttribute('download')) return
  const targetAttr = anchor.getAttribute('target')
  if (targetAttr && targetAttr !== '_self') return
  let targetHash = ''
  if (rawHref.startsWith('#')) {
    targetHash = rawHref
  } else {
    try {
      const resolved = new URL(rawHref, location.href)
      if (
        resolved.origin !== location.origin ||
        resolved.pathname !== location.pathname ||
        resolved.search !== location.search ||
        !resolved.hash
      ) {
        return
      }
      targetHash = resolved.hash
    } catch {
      return
    }
  }
  const fragUrl = (location.pathname || '') + (location.search || '') + targetHash
  if (fragUrl === readCurrentUrl()) return
  pendingNativeFragmentUrl = fragUrl
  setTimeout(() => {
    if (pendingNativeFragmentUrl === fragUrl) pendingNativeFragmentUrl = null
  }, 0)
}

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('popstate', handlePopstate)
  window.addEventListener('hashchange', handleHashchange)
  window.addEventListener('click', handleWindowClick)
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

export function useSearch(): string {
  const [search, setSearch] = useState(location.search)
  useEffect(() => {
    const l = () => setSearch(location.search)
    listeners.add(l)
    return () => {
      listeners.delete(l)
    }
  }, [])
  return search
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
