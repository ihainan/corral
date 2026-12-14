// Pure path, filtering, sorting, git detection, and error classification helpers
// for RemoteDirPickerDialog. Kept React-free so Node unit tests can import directly.
import type { FileEntry, FileListing } from '../api'

const dirCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })

export function cleanDirPath(p: string): string {
  const out: string[] = []
  for (const part of p.split('/')) {
    if (part === '' || part === '.') continue
    if (part === '..') out.pop()
    else out.push(part)
  }
  return '/' + out.join('/')
}

export function parentDirPath(p: string): string {
  const cleaned = cleanDirPath(p)
  if (cleaned === '/') return '/'
  const idx = cleaned.lastIndexOf('/')
  return idx <= 0 ? '/' : cleaned.slice(0, idx)
}

export function joinDirPath(dir: string, name: string): string {
  const base = cleanDirPath(dir)
  return base === '/' ? '/' + name : base + '/' + name
}

export interface BreadcrumbItem {
  label: string
  path: string
}

export function buildBreadcrumbs(p: string | null): BreadcrumbItem[] {
  if (!p) return []
  const cleaned = cleanDirPath(p)
  const parts = cleaned.split('/').filter(Boolean)
  const items: BreadcrumbItem[] = [{ label: '/', path: '/' }]
  let acc = ''
  for (const part of parts) {
    acc += '/' + part
    items.push({ label: part, path: acc })
  }
  return items
}

export type InitialPathPlan =
  | { mode: 'home' }
  | { mode: 'tilde'; sub: string }
  | { mode: 'abs'; path: string }

export function planInitialDirPath(raw: string): InitialPathPlan {
  const s = raw.trim()
  if (!s || s === '~' || s === '~/') return { mode: 'home' }
  if (s.startsWith('~/')) {
    const sub = s.slice(2).replace(/^\/+/, '').replace(/\/+$/, '')
    return sub ? { mode: 'tilde', sub } : { mode: 'home' }
  }
  if (s.startsWith('/')) {
    return { mode: 'abs', path: cleanDirPath(s) }
  }
  return { mode: 'home' }
}

export function extractVisibleDirs(
  listing: FileListing | null,
  showHidden: boolean,
): {
  dirs: FileEntry[]
  hiddenDirCount: number
  isGitRepo: boolean
} {
  if (!listing) return { dirs: [], hiddenDirCount: 0, isGitRepo: false }
  const isGitRepo = listing.entries.some((e) => e.name === '.git' && (e.type === 'dir' || e.type === 'file'))
  const allDirs = listing.entries.filter((e) => e.type === 'dir')
  let hiddenDirCount = 0
  const visible: FileEntry[] = []
  for (const d of allDirs) {
    if (d.name.startsWith('.')) {
      hiddenDirCount++
      if (!showHidden) continue
    }
    visible.push(d)
  }
  visible.sort((a, b) => dirCollator.compare(a.name, b.name) || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
  return { dirs: visible, hiddenDirCount, isGitRepo }
}

export function shouldFallbackToHome(code: string | undefined): boolean {
  return code === 'file_not_found' || code === 'not_a_folder' || code === 'bad_path'
}

export type DirErrorKind = 'permission' | 'not_found' | 'failed'

export function classifyDirError(code: string | undefined): DirErrorKind {
  if (code === 'permission_denied') return 'permission'
  if (code === 'file_not_found' || code === 'not_a_folder') return 'not_found'
  return 'failed'
}
