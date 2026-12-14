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
// `from` is always the URL being left (even during popstate, when location has already changed).
export type NavGuard = (to: string, proceed: () => void, from: string) => boolean
const navGuards = new Set<NavGuard>()

export function registerNavGuard(guard: NavGuard): () => void {
  navGuards.add(guard)
  return () => {
    navGuards.delete(guard)
  }
}

const HISTORY_IDX_KEY = '__corralIdx'
const HISTORY_GEN_KEY = '__corralGen'
const HISTORY_EID_KEY = '__corralEid'
const LEGACY_GEN = 0
const PENDING_NAV_TIMEOUT_MS = 1000

type EntryMeta = { gen: number; idx: number; eid: string | null }

type EntrySnapshot = {
  meta: EntryMeta | null
  url: string
  navId: string | null
  historyLen: number
}

type PendingRevert = {
  expectedMeta: EntryMeta | null
  expectedUrl: string
  expectedNavId: string | null
  onSettled: ((snap: EntrySnapshot) => void) | null
  afterRevert: (() => void) | null
  timer: ReturnType<typeof setTimeout> | null
}

type PendingReplay = {
  expectedMeta: EntryMeta | null
  expectedUrl: string
  expectedNavId: string | null
  timer: ReturnType<typeof setTimeout> | null
}

type BrowserNavEntry = { id?: unknown; index?: unknown }
type BrowserNavigationLike = { currentEntry?: BrowserNavEntry | null }

let eidCounter = 0
function newEntryId(): string {
  eidCounter += 1
  return `${Date.now().toString(36)}-${eidCounter.toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

function readCurrentUrl(): string {
  if (typeof location === 'undefined') return ''
  return (location.pathname || '') + (location.search || '') + (location.hash || '')
}

function readHistoryState(): unknown {
  return typeof history !== 'undefined' ? (history.state ?? null) : null
}

function readHistoryLength(): number {
  return typeof history !== 'undefined' && typeof history.length === 'number' ? history.length : 0
}

function readBrowserNavigation(): BrowserNavigationLike | null {
  const nav = (globalThis as { navigation?: BrowserNavigationLike }).navigation
  return nav && typeof nav === 'object' ? nav : null
}

function readBrowserEntryId(): string | null {
  const id = readBrowserNavigation()?.currentEntry?.id
  return typeof id === 'string' && id.length > 0 ? id : null
}

function readBrowserEntryIndex(): number | null {
  const idx = readBrowserNavigation()?.currentEntry?.index
  return typeof idx === 'number' && Number.isFinite(idx) ? idx : null
}

function samePathAndSearch(a: string, b: string): boolean {
  return a.split('#')[0] === b.split('#')[0]
}

// Legacy compatibility: tabs opened before __corralGen was introduced carry
// numeric __corralIdx without __corralGen. Recognize them as LEGACY_GEN (0)
// so multi-step Back/Forward computes exact delta without ever falling back to
// a truncating pushState.
function readMeta(state: unknown): EntryMeta | null {
  if (!state || typeof state !== 'object') return null
  const rec = state as Record<string, unknown>
  const idx = rec[HISTORY_IDX_KEY]
  if (typeof idx !== 'number' || !Number.isFinite(idx)) return null
  const rawGen = rec[HISTORY_GEN_KEY]
  let gen = LEGACY_GEN
  if (rawGen !== undefined) {
    if (typeof rawGen !== 'number' || !Number.isFinite(rawGen)) return null
    gen = rawGen
  }
  const rawEid = rec[HISTORY_EID_KEY]
  const eid = typeof rawEid === 'string' && rawEid.length > 0 ? rawEid : null
  return { gen, idx, eid }
}

function sameMeta(a: EntryMeta | null, b: EntryMeta | null): boolean {
  if (a === null || b === null) return a === b
  return a.gen === b.gen && a.idx === b.idx && a.eid === b.eid
}

function wrapState(state: unknown, meta: EntryMeta): Record<string, unknown> {
  const base = state && typeof state === 'object' && !Array.isArray(state) ? { ...(state as Record<string, unknown>) } : {}
  base[HISTORY_GEN_KEY] = meta.gen
  base[HISTORY_IDX_KEY] = meta.idx
  if (meta.eid !== null) base[HISTORY_EID_KEY] = meta.eid
  else delete base[HISTORY_EID_KEY]
  return base
}

function captureSnapshot(metaOverride?: EntryMeta | null, urlOverride?: string): EntrySnapshot {
  return {
    meta: metaOverride !== undefined ? metaOverride : readMeta(readHistoryState()),
    url: urlOverride !== undefined ? urlOverride : readCurrentUrl(),
    navId: readBrowserEntryId(),
    historyLen: readHistoryLength(),
  }
}

function isAtSnapshot(snap: EntrySnapshot): boolean {
  if (!sameMeta(readMeta(readHistoryState()), snap.meta)) return false
  if (readCurrentUrl() !== snap.url) return false
  if (snap.navId !== null && readBrowserEntryId() !== snap.navId) return false
  if (readHistoryLength() !== snap.historyLen) return false
  return true
}

function freshGen(): number {
  return Math.max(1, Date.now() * 1000 + Math.floor(Math.random() * 1000))
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentMeta: EntryMeta | null = readMeta(currentState)
let currentNavId: string | null = readBrowserEntryId()
let currentNavIdx: number | null = readBrowserEntryIndex()
let lastHistoryLen = readHistoryLength()
let activeGen = currentMeta ? currentMeta.gen : freshGen()
const maxIdxByGen = new Map<number, number>()
if (currentMeta) maxIdxByGen.set(currentMeta.gen, currentMeta.idx)
let pendingRevert: PendingRevert | null = null
let pendingReplay: PendingReplay | null = null

function noteObservedMeta(meta: EntryMeta | null) {
  if (!meta) return
  if (meta.gen > activeGen) activeGen = meta.gen
  const prevMax = maxIdxByGen.get(meta.gen)
  if (prevMax === undefined || meta.idx > prevMax) maxIdxByGen.set(meta.gen, meta.idx)
}

function notePushedMeta(meta: EntryMeta) {
  if (meta.gen > activeGen) activeGen = meta.gen
  maxIdxByGen.set(meta.gen, meta.idx)
}

function clearPendingRevert() {
  if (pendingRevert?.timer != null) clearTimeout(pendingRevert.timer)
  pendingRevert = null
}

function clearPendingReplay() {
  if (pendingReplay?.timer != null) clearTimeout(pendingReplay.timer)
  pendingReplay = null
}

function syncFromBrowser() {
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  currentMeta = readMeta(currentState)
  currentNavId = readBrowserEntryId()
  currentNavIdx = readBrowserEntryIndex()
  lastHistoryLen = readHistoryLength()
  noteObservedMeta(currentMeta)
}

function schedulePendingTimeout(kind: 'revert' | 'replay'): ReturnType<typeof setTimeout> | null {
  if (typeof setTimeout !== 'function') return null
  return setTimeout(() => {
    if (kind === 'revert') {
      if (!pendingRevert) return
      pendingRevert = null
    } else {
      if (!pendingReplay) return
      pendingReplay = null
    }
    syncFromBrowser()
  }, PENDING_NAV_TIMEOUT_MS)
}

function ensureCurrentStamped(): EntryMeta | null {
  if (typeof history === 'undefined' || typeof history.replaceState !== 'function') return currentMeta
  const rawState = readHistoryState()
  const rawMeta = readMeta(rawState)
  if (rawMeta !== null) {
    currentMeta = rawMeta
    noteObservedMeta(rawMeta)
    return rawMeta
  }
  activeGen = Math.max(activeGen + 1, 1)
  const fresh: EntryMeta = { gen: activeGen, idx: 0, eid: newEntryId() }
  try {
    history.replaceState(wrapState(rawState, fresh), '', readCurrentUrl())
    currentState = readHistoryState()
    currentMeta = readMeta(currentState) ?? fresh
    currentNavId = readBrowserEntryId()
    currentNavIdx = readBrowserEntryIndex()
    noteObservedMeta(currentMeta)
    return currentMeta
  } catch {
    return null
  }
}

ensureCurrentStamped()

// True while a guarded history.go() (either reverting a blocked popstate or
// replaying an approved popstate) is in flight.
export function isPendingHistoryNavigation(): boolean {
  return pendingReplay !== null || pendingRevert !== null
}

// Low-level history helpers for non-route history entries (e.g. mobile subagent
// back-button entry or URL query cleanup) so the router's entry index stays in sync.
export function pushHistoryState(state: unknown, url = '') {
  clearPendingRevert()
  clearPendingReplay()
  const base = ensureCurrentStamped()
  const nextMeta: EntryMeta = base
    ? { gen: base.gen, idx: base.idx + 1, eid: newEntryId() }
    : { gen: (activeGen = Math.max(activeGen + 1, 1)), idx: 0, eid: newEntryId() }
  const wrapped = wrapState(state, nextMeta)
  history.pushState(wrapped, '', url)
  notePushedMeta(nextMeta)
  syncFromBrowser()
}

export function replaceHistoryState(state: unknown, url?: string) {
  clearPendingRevert()
  clearPendingReplay()
  const existing = readMeta(readHistoryState())
  const meta: EntryMeta = existing
    ? { gen: existing.gen, idx: existing.idx, eid: existing.eid ?? newEntryId() }
    : { gen: (activeGen = Math.max(activeGen + 1, 1)), idx: 0, eid: newEntryId() }
  const wrapped = wrapState(state, meta)
  const target = url !== undefined ? url : readCurrentUrl()
  history.replaceState(wrapped, '', target)
  syncFromBrowser()
}

// state: kept with the history entry (history.state), as the agents page
// marks a conversation opened from its list.
export function navigate(to: string, replace = false, state: unknown = null, bypassGuard = false) {
  const fromUrl = currentUrl || readCurrentUrl()
  if (to === fromUrl && readCurrentUrl() === to) return
  if (!replace && !bypassGuard && navGuards.size > 0) {
    const proceed = () => navigate(to, replace, state, true)
    for (const guard of navGuards) {
      if (guard(to, proceed, fromUrl)) return
    }
  }
  clearPendingRevert()
  clearPendingReplay()
  if (replace) {
    const existing = readMeta(readHistoryState())
    const meta: EntryMeta = existing
      ? { gen: existing.gen, idx: existing.idx, eid: existing.eid ?? newEntryId() }
      : { gen: (activeGen = Math.max(activeGen + 1, 1)), idx: 0, eid: newEntryId() }
    history.replaceState(wrapState(state, meta), '', to)
  } else {
    const base = ensureCurrentStamped()
    const nextMeta: EntryMeta = base
      ? { gen: base.gen, idx: base.idx + 1, eid: newEntryId() }
      : { gen: (activeGen = Math.max(activeGen + 1, 1)), idx: 0, eid: newEntryId() }
    history.pushState(wrapState(state, nextMeta), '', to)
    notePushedMeta(nextMeta)
  }
  syncFromBrowser()
  listeners.forEach((l) => l())
}

// isNativeFragmentPush reports whether landing on an unstamped same-path hash
// entry is a new native URL fragment navigation (e.g. location.hash = '#...'
// or clicking <a href="#...">), including when it replaces the sole forward
// entry or when history.length is capped at 50 so history.length does not change.
function isNativeFragmentPush(
  prevUrl: string,
  prevMeta: EntryMeta | null,
  prevNavIdx: number | null,
  targetUrl: string,
  curNavIdx: number | null,
  historyLenChanged: boolean,
): boolean {
  if (targetUrl === prevUrl || !samePathAndSearch(prevUrl, targetUrl)) return false
  if (prevNavIdx !== null && curNavIdx !== null) {
    return curNavIdx > prevNavIdx
  }
  if (historyLenChanged) return true
  if (!prevMeta) return false
  const maxIdx = maxIdxByGen.get(prevMeta.gen) ?? prevMeta.idx
  return prevMeta.idx > 0 || prevMeta.idx < maxIdx
}

function stampFragmentEntry(
  prevMeta: EntryMeta | null,
  targetState: unknown,
  targetUrl: string,
): { state: unknown; meta: EntryMeta } | null {
  if (typeof history === 'undefined' || typeof history.replaceState !== 'function') return null
  const stampedMeta: EntryMeta = prevMeta
    ? { gen: prevMeta.gen, idx: prevMeta.idx + 1, eid: newEntryId() }
    : { gen: (activeGen = Math.max(activeGen + 1, 1)), idx: 0, eid: newEntryId() }
  try {
    history.replaceState(wrapState(targetState, stampedMeta), '', targetUrl)
    const nextState = readHistoryState()
    const nextMeta = readMeta(nextState) ?? stampedMeta
    notePushedMeta(nextMeta)
    return { state: nextState, meta: nextMeta }
  } catch {
    return null
  }
}

function matchesPendingEntry(
  expectedMeta: EntryMeta | null,
  expectedUrl: string,
  expectedNavId: string | null,
  actualMeta: EntryMeta | null,
  actualUrl: string,
  actualNavId: string | null,
): boolean {
  if (!sameMeta(actualMeta, expectedMeta)) return false
  if (actualUrl !== expectedUrl) return false
  if (expectedNavId !== null && actualNavId !== expectedNavId) return false
  return true
}

function dispatchHistoryDelta(delta: number): boolean {
  if (delta === 0) return false
  if (typeof history.go === 'function') {
    history.go(delta)
    return true
  }
  if (delta === -1 && typeof history.back === 'function') {
    history.back()
    return true
  }
  if (delta === 1 && typeof history.forward === 'function') {
    history.forward()
    return true
  }
  return false
}

window.addEventListener('popstate', () => {
  const targetUrl = readCurrentUrl()
  let targetState: unknown = readHistoryState()
  let rawTargetMeta = readMeta(targetState)
  let curNavId = readBrowserEntryId()
  let curNavIdx = readBrowserEntryIndex()
  const curHistoryLen = readHistoryLength()
  const historyLenChanged = curHistoryLen !== lastHistoryLen
  noteObservedMeta(rawTargetMeta)

  if (pendingRevert !== null) {
    const rev = pendingRevert
    if (matchesPendingEntry(rev.expectedMeta, rev.expectedUrl, rev.expectedNavId, rawTargetMeta, targetUrl, curNavId)) {
      clearPendingRevert()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = rawTargetMeta
      currentNavId = curNavId
      currentNavIdx = curNavIdx
      lastHistoryLen = curHistoryLen
      const settledSnap = captureSnapshot(rawTargetMeta, targetUrl)
      if (rev.onSettled) rev.onSettled(settledSnap)
      if (rev.afterRevert) rev.afterRevert()
      return
    }
    // A different traversal arrived before the expected revert settled (e.g. rapid
    // double Back/Forward): abandon the stale revert & queued replay, preserve the
    // last confirmed UI entry as `from`, and process this new popstate normally.
    clearPendingRevert()
  }

  if (pendingReplay !== null) {
    const rep = pendingReplay
    if (matchesPendingEntry(rep.expectedMeta, rep.expectedUrl, rep.expectedNavId, rawTargetMeta, targetUrl, curNavId)) {
      clearPendingReplay()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = rawTargetMeta
      currentNavId = curNavId
      currentNavIdx = curNavIdx
      lastHistoryLen = curHistoryLen
      listeners.forEach((l) => l())
      return
    }
    clearPendingReplay()
  }

  const prevUrl = currentUrl
  const prevMeta = currentMeta
  const prevNavId = currentNavId
  const prevNavIdx = currentNavIdx

  // Stamp brand-new native URL fragment entries (location.hash = '#...' / <a href="#...">)
  // immediately, preserving all existing history.state fields, even when replacing
  // the sole forward entry or when history.length is capped at 50.
  if (
    rawTargetMeta === null &&
    isNativeFragmentPush(prevUrl, prevMeta, prevNavIdx, targetUrl, curNavIdx, historyLenChanged)
  ) {
    const stamped = stampFragmentEntry(prevMeta, targetState, targetUrl)
    if (stamped) {
      targetState = stamped.state
      rawTargetMeta = stamped.meta
      // replaceState() assigns a new navigation.currentEntry.id in Chromium;
      // refresh curNavId/curNavIdx so subsequent revert/replay matching sees it.
      curNavId = readBrowserEntryId()
      curNavIdx = readBrowserEntryIndex()
    }
  }

  // Direction & distance are known when both source and target belong to the
  // same router generation (including LEGACY_GEN=0 for __corralIdx-only tabs)
  // OR when the browser Navigation API exposes exact session history indices.
  let delta: number | null =
    prevMeta !== null && rawTargetMeta !== null && prevMeta.gen === rawTargetMeta.gen
      ? rawTargetMeta.idx - prevMeta.idx
      : null
  if (delta === null && prevNavIdx !== null && curNavIdx !== null && curNavIdx !== prevNavIdx) {
    delta = curNavIdx - prevNavIdx
  }

  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    const interceptedSnap = captureSnapshot(rawTargetMeta, targetUrl)
    let revertedSnap: EntrySnapshot | null = null
    let didRevert = false
    let blocked = false

    const runProceed = () => {
      if (didRevert && delta !== null && delta !== 0) {
        // Verify the browser is still on the exact reverted entry (gen, idx, eid,
        // url, Navigation API entry id, and history.length) before replaying.
        // External history.pushState(history.state, '', location.href) clones state
        // but changes navId / historyLen, so stale replay is safely abandoned.
        if (!revertedSnap || !isAtSnapshot(revertedSnap)) {
          syncFromBrowser()
          return
        }
        clearPendingReplay()
        pendingReplay = {
          expectedMeta: rawTargetMeta,
          expectedUrl: targetUrl,
          expectedNavId: curNavId,
          timer: schedulePendingTimeout('replay'),
        }
        if (dispatchHistoryDelta(delta)) return
        clearPendingReplay()
      }
      // Un-revertable unstamped entry (no delta available): browser remained at
      // the intercepted target entry without mutating/truncating history. Confirm
      // only if the browser is still on that exact intercepted entry.
      if (!didRevert) {
        if (!isAtSnapshot(interceptedSnap)) {
          syncFromBrowser()
          return
        }
        syncFromBrowser()
        listeners.forEach((l) => l())
        return
      }
      syncFromBrowser()
      listeners.forEach((l) => l())
    }

    const proceed = () => {
      if (pendingRevert !== null) {
        if (matchesPendingEntry(pendingRevert.expectedMeta, pendingRevert.expectedUrl, pendingRevert.expectedNavId, prevMeta, prevUrl, prevNavId)) {
          pendingRevert.afterRevert = runProceed
        }
        return
      }
      runProceed()
    }

    for (const guard of navGuards) {
      if (guard(targetUrl, proceed, prevUrl)) {
        blocked = true
        break
      }
    }

    if (blocked) {
      // Verify the browser is still on the intercepted entry before reverting.
      if (!isAtSnapshot(interceptedSnap)) {
        syncFromBrowser()
        return
      }
      if (delta !== null && delta !== 0) {
        clearPendingRevert()
        didRevert = true
        pendingRevert = {
          expectedMeta: prevMeta,
          expectedUrl: prevUrl,
          expectedNavId: prevNavId,
          onSettled: (snap) => {
            revertedSnap = snap
          },
          afterRevert: null,
          timer: schedulePendingTimeout('revert'),
        }
        if (dispatchHistoryDelta(-delta)) return
        clearPendingRevert()
        didRevert = false
      }
      // Direction unknown (or no history.go/back/forward): NEVER call pushState
      // before user confirmation (which would delete intermediate/forward entries)
      // and NEVER mutate the unstamped entry's state. Keep mounted UI on prevUrl
      // without leaving pendingRevert stuck so hashchange stays active.
      lastHistoryLen = readHistoryLength()
      return
    }
  }

  currentUrl = targetUrl
  currentState = targetState
  currentMeta = rawTargetMeta
  currentNavId = curNavId
  currentNavIdx = curNavIdx
  lastHistoryLen = readHistoryLength()
  listeners.forEach((l) => l())
})

window.addEventListener('hashchange', () => {
  if (pendingRevert !== null || pendingReplay !== null) return
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return
  const curHistoryLen = readHistoryLength()
  const curNavIdx = readBrowserEntryIndex()
  const rawState = readHistoryState()
  const rawMeta = readMeta(rawState)
  if (
    rawMeta === null &&
    isNativeFragmentPush(currentUrl, currentMeta, currentNavIdx, targetUrl, curNavIdx, curHistoryLen !== lastHistoryLen)
  ) {
    stampFragmentEntry(currentMeta, rawState, targetUrl)
  }
  syncFromBrowser()
  listeners.forEach((l) => l())
})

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
