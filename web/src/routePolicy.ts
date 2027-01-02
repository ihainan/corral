// Pure route & primary navigation policy for the Agent-Centric Workbench (M3).
// Zero runtime imports so pure-Node transpileModule tests can import it directly.

export type DefaultHome = 'agents' | 'hosts'
export type SidebarView = 'inbox' | 'tree'
export type RootTarget = 'agents' | 'hosts'
export type PrimaryNavKey = 'agents' | 'inbox' | 'terminals' | 'hosts' | 'recordings' | 'settings'

function cleanPath(path: string): string {
  const raw = (path || '/').split('?')[0].split('#')[0]
  return raw || '/'
}

export function resolveRootTarget(defaultHome?: string | null): RootTarget {
  return defaultHome === 'hosts' ? 'hosts' : 'agents'
}

export function primaryNavHref(key: PrimaryNavKey, defaultHome?: string | null): string {
  const root = resolveRootTarget(defaultHome)
  switch (key) {
    case 'agents':
      return root === 'agents' ? '/' : '/agents'
    case 'inbox':
      return '/inbox'
    case 'terminals':
      return '/t'
    case 'hosts':
      return '/hosts'
    case 'recordings':
      return '/recordings'
    case 'settings':
      return '/settings'
  }
}

export function isInboxPath(path: string): boolean {
  return cleanPath(path) === '/inbox'
}

export function isAgentsWorkbenchPath(path: string, defaultHome?: string | null): boolean {
  const p = cleanPath(path)
  if (p === '/agents') return true
  return p === '/' && resolveRootTarget(defaultHome) === 'agents'
}

export function isHostsListPath(path: string, defaultHome?: string | null): boolean {
  const p = cleanPath(path)
  if (p === '/hosts') return true
  return p === '/' && resolveRootTarget(defaultHome) === 'hosts'
}

export function activeNavForPath(path: string, defaultHome?: string | null): PrimaryNavKey {
  const p = cleanPath(path)
  if (p === '/') return resolveRootTarget(defaultHome)
  if (p === '/agents') return 'agents'
  if (p === '/inbox') return 'inbox'
  if (p === '/t' || p.startsWith('/t/') || p.startsWith('/w/')) return 'terminals'
  if (p === '/hosts' || p.startsWith('/hosts/') || p.startsWith('/keys') || p === '/keys') return 'hosts'
  if (p === '/recordings' || p.startsWith('/recordings/')) return 'recordings'
  if (p === '/settings' || p.startsWith('/settings/') || p === '/subscriptions' || p === '/admin' || p.startsWith('/admin/')) {
    return 'settings'
  }
  return resolveRootTarget(defaultHome)
}

export function workbenchPrimaryNavItems(opts: {
  defaultHome?: string | null
  showTerminals?: boolean
  showRecordings?: boolean
}): { key: Exclude<PrimaryNavKey, 'settings'>; href: string }[] {
  const items: { key: Exclude<PrimaryNavKey, 'settings'>; href: string }[] = [
    { key: 'agents', href: primaryNavHref('agents', opts.defaultHome) },
    { key: 'inbox', href: '/inbox' },
  ]
  if (opts.showTerminals !== false) {
    items.push({ key: 'terminals', href: '/t' })
  }
  items.push({ key: 'hosts', href: '/hosts' })
  if (opts.showRecordings) {
    items.push({ key: 'recordings', href: '/recordings' })
  }
  return items
}

export function resolveHostEditReturnPath(
  search: string,
  defaultHome?: string | null,
  opts?: { saved?: boolean },
): string {
  const raw = search.startsWith('?') ? search.slice(1) : search
  const from = new URLSearchParams(raw).get('from')
  if (from === 'workbench' || from === 'agents') {
    return primaryNavHref('agents', defaultHome)
  }
  return opts?.saved ? '/hosts' : '/hosts'
}
