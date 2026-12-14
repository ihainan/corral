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

function readCurrentUrl(): string {
  if (typeof location === 'undefined') return ''
  return (location.pathname || '') + (location.search || '') + (location.hash || '')
}

function readHistoryState(): unknown {
  return typeof history !== 'undefined' ? (history.state ?? null) : null
}

function readIdx(state: unknown): number | null {
  if (!state || typeof state !== 'object') return null
  const v = (state as Record<string, unknown>)[HISTORY_IDX_KEY]
  return typeof v === 'number' && Number.isFinite(v) ? v : null
}

function wrapState(state: unknown, idx: number): Record<string, unknown> {
  if (state && typeof state === 'object' && !Array.isArray(state)) {
    return { ...(state as Record<string, unknown>), [HISTORY_IDX_KEY]: idx }
  }
  return { [HISTORY_IDX_KEY]: idx }
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let currentIdx = readIdx(currentState) ?? 0
let bypassNextPopstate = false
let pendingRevert: { expectedIdx: number; afterRevert: (() => void) | null } | null = null

function ensureCurrentStamped() {
  if (typeof history === 'undefined' || typeof history.replaceState !== 'function') return
  const rawIdx = readIdx(readHistoryState())
  if (rawIdx !== null) {
    currentIdx = rawIdx
    return
  }
  try {
    history.replaceState(wrapState(readHistoryState(), currentIdx), '', readCurrentUrl())
    currentState = readHistoryState()
  } catch {
    // ignore in restricted environments
  }
}

ensureCurrentStamped()

// True while a guarded history.go() (either reverting a blocked popstate or
// replaying an approved popstate) is in flight.
export function isPendingHistoryNavigation(): boolean {
  return bypassNextPopstate || pendingRevert !== null
}

// Low-level history helpers for non-route history entries (e.g. mobile subagent
// back-button entry or URL query cleanup) so the router's entry index stays in sync.
export function pushHistoryState(state: unknown, url = '') {
  ensureCurrentStamped()
  currentIdx += 1
  const wrapped = wrapState(state, currentIdx)
  history.pushState(wrapped, '', url)
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
}

export function replaceHistoryState(state: unknown, url?: string) {
  const rawIdx = readIdx(readHistoryState())
  if (rawIdx !== null) currentIdx = rawIdx
  const wrapped = wrapState(state, currentIdx)
  const target = url !== undefined ? url : readCurrentUrl()
  history.replaceState(wrapped, '', target)
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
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
  bypassNextPopstate = false
  pendingRevert = null
  if (replace) {
    const rawIdx = readIdx(readHistoryState())
    if (rawIdx !== null) currentIdx = rawIdx
    history.replaceState(wrapState(state, currentIdx), '', to)
  } else {
    ensureCurrentStamped()
    currentIdx += 1
    history.pushState(wrapState(state, currentIdx), '', to)
  }
  currentUrl = readCurrentUrl()
  currentState = readHistoryState()
  listeners.forEach((l) => l())
}

window.addEventListener('popstate', () => {
  const targetUrl = readCurrentUrl()
  let targetState: unknown = readHistoryState()
  const rawTargetIdx = readIdx(targetState)
  if (pendingRevert !== null) {
    const rev = pendingRevert
    pendingRevert = null
    currentUrl = targetUrl
    currentState = targetState
    currentIdx = rawTargetIdx ?? rev.expectedIdx
    if (rev.afterRevert) rev.afterRevert()
    return
  }
  if (bypassNextPopstate) {
    bypassNextPopstate = false
    currentUrl = targetUrl
    currentState = targetState
    if (rawTargetIdx !== null) currentIdx = rawTargetIdx
    listeners.forEach((l) => l())
    return
  }
  const prevUrl = currentUrl
  const prevState = currentState
  const prevIdx = currentIdx
  let targetIdx: number
  let delta: number
  if (rawTargetIdx !== null) {
    targetIdx = rawTargetIdx
    delta = targetIdx - prevIdx
  } else {
    // Unstamped entry pushed natively (e.g. location.hash = '#...').
    targetIdx = prevIdx + 1
    delta = 1
    if (typeof history !== 'undefined' && typeof history.replaceState === 'function') {
      try {
        history.replaceState(wrapState(targetState, targetIdx), '', targetUrl)
        targetState = readHistoryState()
      } catch {
        // ignore
      }
    }
  }
  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    let blocked = false
    const runProceed = () => {
      if (delta !== 0 && typeof history.go === 'function') {
        bypassNextPopstate = true
        history.go(delta)
        return
      }
      if (delta === -1 && typeof history.back === 'function') {
        bypassNextPopstate = true
        history.back()
        return
      }
      if (delta === 1 && typeof history.forward === 'function') {
        bypassNextPopstate = true
        history.forward()
        return
      }
      history.replaceState(wrapState(targetState, targetIdx), '', targetUrl)
      currentUrl = readCurrentUrl()
      currentState = readHistoryState()
      currentIdx = targetIdx
      listeners.forEach((l) => l())
    }
    const proceed = () => {
      if (pendingRevert !== null) {
        pendingRevert.afterRevert = runProceed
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
      if (delta !== 0 && typeof history.go === 'function') {
        pendingRevert = { expectedIdx: prevIdx, afterRevert: null }
        history.go(-delta)
        return
      }
      if (delta === -1 && typeof history.forward === 'function') {
        pendingRevert = { expectedIdx: prevIdx, afterRevert: null }
        history.forward()
        return
      }
      if (delta === 1 && typeof history.back === 'function') {
        pendingRevert = { expectedIdx: prevIdx, afterRevert: null }
        history.back()
        return
      }
      history.pushState(prevState, '', prevUrl)
      return
    }
  }
  currentUrl = targetUrl
  currentState = targetState
  currentIdx = targetIdx
  listeners.forEach((l) => l())
})

window.addEventListener('hashchange', () => {
  if (pendingRevert !== null || bypassNextPopstate) return
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return
  const rawIdx = readIdx(readHistoryState())
  if (rawIdx === null) {
    currentIdx += 1
    if (typeof history !== 'undefined' && typeof history.replaceState === 'function') {
      try {
        history.replaceState(wrapState(readHistoryState(), currentIdx), '', targetUrl)
      } catch {
        // ignore
      }
    }
  } else {
    currentIdx = rawIdx
  }
  currentUrl = targetUrl
  currentState = readHistoryState()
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
