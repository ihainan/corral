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
const PENDING_NAV_TIMEOUT_MS = 1000

type EntryMeta = { gen: number; idx: number }

type PendingRevert = {
  expectedMeta: EntryMeta
  expectedUrl: string
  afterRevert: (() => void) | null
  timer: ReturnType<typeof setTimeout> | null
}

type PendingReplay = {
  expectedMeta: EntryMeta | null
  expectedUrl: string
  timer: ReturnType<typeof setTimeout> | null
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

function samePathAndSearch(a: string, b: string): boolean {
  return a.split('#')[0] === b.split('#')[0]
}

function readMeta(state: unknown): EntryMeta | null {
  if (!state || typeof state !== 'object') return null
  const rec = state as Record<string, unknown>
  const idx = rec[HISTORY_IDX_KEY]
  const gen = rec[HISTORY_GEN_KEY]
  if (typeof idx !== 'number' || !Number.isFinite(idx)) return null
  if (typeof gen !== 'number' || !Number.isFinite(gen)) return null
  return { gen, idx }
}

function sameMeta(a: EntryMeta | null, b: EntryMeta | null): boolean {
  if (a === null || b === null) return a === b
  return a.gen === b.gen && a.idx === b.idx
}

function wrapState(state: unknown, meta: EntryMeta): Record<string, unknown> {
  if (state && typeof state === 'object' && !Array.isArray(state)) {
    return { ...(state as Record<string, unknown>), [HISTORY_GEN_KEY]: meta.gen, [HISTORY_IDX_KEY]: meta.idx }
  }
  return { [HISTORY_GEN_KEY]: meta.gen, [HISTORY_IDX_KEY]: meta.idx }
}

function isAtBrowserEntry(expectedMeta: EntryMeta | null, expectedUrl: string): boolean {
  return sameMeta(readMeta(readHistoryState()), expectedMeta) && readCurrentUrl() === expectedUrl
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentMeta: EntryMeta | null = readMeta(currentState)
let lastHistoryLen = readHistoryLength()
let activeGen = currentMeta ? currentMeta.gen : Date.now() * 1000 + Math.floor(Math.random() * 1000)
let pendingRevert: PendingRevert | null = null
let pendingReplay: PendingReplay | null = null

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
  lastHistoryLen = readHistoryLength()
  if (currentMeta && currentMeta.gen > activeGen) activeGen = currentMeta.gen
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
  const rawMeta = readMeta(readHistoryState())
  if (rawMeta !== null) {
    currentMeta = rawMeta
    if (rawMeta.gen > activeGen) activeGen = rawMeta.gen
    return rawMeta
  }
  activeGen += 1
  const fresh: EntryMeta = { gen: activeGen, idx: 0 }
  try {
    history.replaceState(wrapState(readHistoryState(), fresh), '', readCurrentUrl())
    currentState = readHistoryState()
    currentMeta = readMeta(currentState) ?? fresh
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
  const nextMeta: EntryMeta = base ? { gen: base.gen, idx: base.idx + 1 } : { gen: ++activeGen, idx: 0 }
  const wrapped = wrapState(state, nextMeta)
  history.pushState(wrapped, '', url)
  syncFromBrowser()
}

export function replaceHistoryState(state: unknown, url?: string) {
  clearPendingRevert()
  clearPendingReplay()
  const existing = readMeta(readHistoryState())
  const meta: EntryMeta = existing ?? { gen: ++activeGen, idx: 0 }
  const wrapped = wrapState(state, meta)
  const target = url !== undefined ? url : readCurrentUrl()
  history.replaceState(wrapped, '', target)
  syncFromBrowser()
}

// state: kept with the history entry (history.state), as the agents page
// marks a conversation opened from its list.
export function navigate(to: string, replace = false, state: unknown = null, bypassGuard = false) {
  const fromUrl = readCurrentUrl()
  if (to === fromUrl) return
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
    const meta: EntryMeta = existing ?? { gen: ++activeGen, idx: 0 }
    history.replaceState(wrapState(state, meta), '', to)
  } else {
    const base = ensureCurrentStamped()
    const nextMeta: EntryMeta = base ? { gen: base.gen, idx: base.idx + 1 } : { gen: ++activeGen, idx: 0 }
    history.pushState(wrapState(state, nextMeta), '', to)
  }
  syncFromBrowser()
  listeners.forEach((l) => l())
}

window.addEventListener('popstate', () => {
  const targetUrl = readCurrentUrl()
  let targetState: unknown = readHistoryState()
  let rawTargetMeta = readMeta(targetState)
  const curHistoryLen = readHistoryLength()
  const historyLenChanged = curHistoryLen !== lastHistoryLen
  if (rawTargetMeta && rawTargetMeta.gen > activeGen) activeGen = rawTargetMeta.gen

  if (pendingRevert !== null) {
    const rev = pendingRevert
    if (sameMeta(rawTargetMeta, rev.expectedMeta) && targetUrl === rev.expectedUrl) {
      clearPendingRevert()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = rawTargetMeta
      lastHistoryLen = curHistoryLen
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
    if (sameMeta(rawTargetMeta, rep.expectedMeta) && targetUrl === rep.expectedUrl) {
      clearPendingReplay()
      currentUrl = targetUrl
      currentState = targetState
      currentMeta = rawTargetMeta
      lastHistoryLen = curHistoryLen
      listeners.forEach((l) => l())
      return
    }
    clearPendingReplay()
  }

  const prevUrl = currentUrl
  const prevState = currentState
  const prevMeta = currentMeta

  // Direction & distance are ONLY known when both source and target carry
  // stamps from the same router generation. Never guess direction or mutate
  // history.state on unstamped entries (pre-Corral history, external pushState).
  const delta =
    prevMeta !== null && rawTargetMeta !== null && prevMeta.gen === rawTargetMeta.gen
      ? rawTargetMeta.idx - prevMeta.idx
      : null

  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    let blocked = false
    let fallbackTempMeta: EntryMeta | null = null

    const runProceed = () => {
      if (delta !== null && delta !== 0 && prevMeta !== null && rawTargetMeta !== null) {
        // Verify the browser is still on the exact reverted entry before replaying.
        if (!isAtBrowserEntry(prevMeta, prevUrl)) {
          syncFromBrowser()
          return
        }
        if (typeof history.go === 'function') {
          clearPendingReplay()
          pendingReplay = {
            expectedMeta: rawTargetMeta,
            expectedUrl: targetUrl,
            timer: schedulePendingTimeout('replay'),
          }
          history.go(delta)
          return
        }
        if (delta === -1 && typeof history.back === 'function') {
          clearPendingReplay()
          pendingReplay = {
            expectedMeta: rawTargetMeta,
            expectedUrl: targetUrl,
            timer: schedulePendingTimeout('replay'),
          }
          history.back()
          return
        }
        if (delta === 1 && typeof history.forward === 'function') {
          clearPendingReplay()
          pendingReplay = {
            expectedMeta: rawTargetMeta,
            expectedUrl: targetUrl,
            timer: schedulePendingTimeout('replay'),
          }
          history.forward()
          return
        }
      }
      if (fallbackTempMeta !== null) {
        // Verify we are still on the temporary restoration entry before stepping back.
        if (!isAtBrowserEntry(fallbackTempMeta, prevUrl)) {
          syncFromBrowser()
          return
        }
        if (typeof history.back === 'function') {
          clearPendingReplay()
          pendingReplay = {
            expectedMeta: rawTargetMeta,
            expectedUrl: targetUrl,
            timer: schedulePendingTimeout('replay'),
          }
          history.back()
          return
        }
      }
      history.replaceState(targetState, '', targetUrl)
      syncFromBrowser()
      listeners.forEach((l) => l())
    }

    const proceed = () => {
      if (pendingRevert !== null) {
        if (prevMeta !== null && sameMeta(pendingRevert.expectedMeta, prevMeta) && pendingRevert.expectedUrl === prevUrl) {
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
      if (!isAtBrowserEntry(rawTargetMeta, targetUrl)) {
        syncFromBrowser()
        return
      }
      if (delta !== null && delta !== 0 && prevMeta !== null) {
        if (typeof history.go === 'function') {
          clearPendingRevert()
          pendingRevert = {
            expectedMeta: prevMeta,
            expectedUrl: prevUrl,
            afterRevert: null,
            timer: schedulePendingTimeout('revert'),
          }
          history.go(-delta)
          return
        }
        if (delta === -1 && typeof history.forward === 'function') {
          clearPendingRevert()
          pendingRevert = {
            expectedMeta: prevMeta,
            expectedUrl: prevUrl,
            afterRevert: null,
            timer: schedulePendingTimeout('revert'),
          }
          history.forward()
          return
        }
        if (delta === 1 && typeof history.back === 'function') {
          clearPendingRevert()
          pendingRevert = {
            expectedMeta: prevMeta,
            expectedUrl: prevUrl,
            afterRevert: null,
            timer: schedulePendingTimeout('revert'),
          }
          history.back()
          return
        }
      }
      // Unstamped or cross-epoch target (or no history.go): never guess direction
      // and never mutate the target entry's state. Restore prevUrl with a tracked
      // temporary entry so there is no pendingRevert and hashchange stays active.
      activeGen += 1
      fallbackTempMeta = { gen: activeGen, idx: 0 }
      history.pushState(wrapState(prevState, fallbackTempMeta), '', prevUrl)
      syncFromBrowser()
      return
    }
  }

  // For an unblocked brand-new native hash push (location.hash = '#...'),
  // history.length strictly changes (back/forward/go NEVER change history.length)
  // while pathname+search stays identical. Stamp it in the current generation so
  // subsequent guarded Back/Forward across hash sections knows the exact delta.
  if (
    rawTargetMeta === null &&
    prevMeta !== null &&
    historyLenChanged &&
    targetUrl !== prevUrl &&
    samePathAndSearch(prevUrl, targetUrl) &&
    typeof history !== 'undefined' &&
    typeof history.replaceState === 'function'
  ) {
    const stampedMeta: EntryMeta = { gen: prevMeta.gen, idx: prevMeta.idx + 1 }
    try {
      history.replaceState(wrapState(targetState, stampedMeta), '', targetUrl)
      targetState = readHistoryState()
      rawTargetMeta = readMeta(targetState) ?? stampedMeta
    } catch {
      // ignore in restricted environments
    }
  }

  currentUrl = targetUrl
  currentState = targetState
  currentMeta = rawTargetMeta
  lastHistoryLen = readHistoryLength()
  listeners.forEach((l) => l())
})

window.addEventListener('hashchange', () => {
  if (pendingRevert !== null || pendingReplay !== null) return
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return
  const curHistoryLen = readHistoryLength()
  const rawMeta = readMeta(readHistoryState())
  if (
    rawMeta === null &&
    currentMeta !== null &&
    curHistoryLen !== lastHistoryLen &&
    samePathAndSearch(currentUrl, targetUrl) &&
    typeof history !== 'undefined' &&
    typeof history.replaceState === 'function'
  ) {
    const stampedMeta: EntryMeta = { gen: currentMeta.gen, idx: currentMeta.idx + 1 }
    try {
      history.replaceState(wrapState(readHistoryState(), stampedMeta), '', targetUrl)
    } catch {
      // ignore
    }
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
