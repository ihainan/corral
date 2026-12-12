import { useEffect, useState } from 'react'
import { isPlainPrimaryClick } from './linkPolicy'

// A minimal history router: the app has a handful of flat routes.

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

// state: kept with the history entry (history.state), as the agents page
// marks a conversation opened from its list.
export function navigate(to: string, replace = false, state: unknown = null, bypassGuard = false) {
  if (to === location.pathname + location.search) return
  if (!replace && !bypassGuard && navGuards.size > 0) {
    const proceed = () => navigate(to, replace, state, true)
    for (const guard of navGuards) {
      if (guard(to, proceed)) return
    }
  }
  if (replace) history.replaceState(state, '', to)
  else history.pushState(state, '', to)
  listeners.forEach((l) => l())
}

window.addEventListener('popstate', () => listeners.forEach((l) => l()))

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
