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

function readCurrentUrl(): string {
  if (typeof location === 'undefined') return ''
  return (location.pathname || '') + (location.search || '') + (location.hash || '')
}

function readHistoryState(): unknown {
  return typeof history !== 'undefined' ? (history.state ?? null) : null
}

let currentUrl = readCurrentUrl()
let currentState: unknown = readHistoryState()
let bypassNextPopstate = false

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
  bypassNextPopstate = false
  if (replace) history.replaceState(state, '', to)
  else history.pushState(state, '', to)
  currentUrl = readCurrentUrl()
  currentState = state
  onCommitted?.()
  listeners.forEach((l) => l())
  return true
}

window.addEventListener('popstate', () => {
  const targetUrl = readCurrentUrl()
  const targetState: unknown = readHistoryState()
  if (bypassNextPopstate) {
    bypassNextPopstate = false
    currentUrl = targetUrl
    currentState = targetState
    listeners.forEach((l) => l())
    return
  }
  const prevUrl = currentUrl
  const prevState = currentState
  if (navGuards.size > 0 && targetUrl !== prevUrl) {
    let blocked = false
    const proceed = () => {
      if (readCurrentUrl() === prevUrl && typeof history.back === 'function') {
        bypassNextPopstate = true
        history.back()
        return
      }
      history.replaceState(targetState, '', targetUrl)
      currentUrl = readCurrentUrl()
      currentState = targetState
      listeners.forEach((l) => l())
    }
    for (const guard of navGuards) {
      if (guard(targetUrl, proceed)) {
        blocked = true
        break
      }
    }
    if (blocked) {
      history.pushState(prevState, '', prevUrl)
      return
    }
  }
  currentUrl = targetUrl
  currentState = targetState
  listeners.forEach((l) => l())
})

window.addEventListener('hashchange', () => {
  const targetUrl = readCurrentUrl()
  if (targetUrl === currentUrl) return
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
