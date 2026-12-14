import type { Host, HostChoices, OpenChoice, SessionInfo } from '../api'

type RunningSession = HostChoices['running'][number]
type HerdrChoiceSession = HostChoices['choose']['herdr_sessions'][number]
type TmuxChoiceSession = HostChoices['choose']['tmux_sessions'][number]

function plainHerdrName(name?: string, isDefault = false): string {
  return isDefault || !name || name === 'default' ? '' : name
}

export function isSessionAlreadyOpen(
  running: RunningSession[],
  kind: 'herdr' | 'tmux',
  name: string,
  isDefault = false,
  tmuxSocket = '',
): boolean {
  return running.some(
    (r) =>
      r.kind === kind &&
      (kind === 'herdr'
        ? plainHerdrName(r.name) === plainHerdrName(name, isDefault)
        : (r.name ?? '') === name && (r.tmux_socket ?? '') === tmuxSocket),
  )
}

export function filterUnopenedPickerSessions(found: HostChoices): {
  herdr: HerdrChoiceSession[]
  tmux: TmuxChoiceSession[]
} {
  const targetSocket = found.choose.tmux_socket ?? ''
  return {
    herdr: found.choose.herdr_sessions.filter((s) => !isSessionAlreadyOpen(found.running, 'herdr', s.name, s.default)),
    tmux: found.choose.tmux_sessions.filter((s) => !isSessionAlreadyOpen(found.running, 'tmux', s.name, false, targetSocket)),
  }
}

export function openAnotherTabChoice(r: RunningSession): OpenChoice | null {
  if (r.kind === 'tmux' && r.name) {
    return {
      kind: 'tmux',
      name: r.name,
      ...(r.session_id ? { session_id: r.session_id } : {}),
      ...(r.tmux_socket !== undefined ? { tmux_socket: r.tmux_socket } : {}),
    }
  }
  if (r.kind === 'herdr') return { kind: 'herdr', name: r.name || 'default' }
  return null
}

// Page size for "Show more" pagination in the host open picker.
export const PICKER_PAGE_SIZE = 100

// Show the tmux session search box once the unopened list exceeds this threshold.
export const PICKER_SEARCH_THRESHOLD = 10

export interface PaginatedPickerSessions<T> {
  total: number
  filteredTotal: number
  visible: T[]
  hasMore: boolean
  remaining: number
  nextStep: number
}

// Filters sessions by case-insensitive substring on name (or display_name) and
// slices up to `limit` items (in increments of PICKER_PAGE_SIZE).
export function paginatePickerSessions<T extends { name: string; display_name?: string }>(
  items: readonly T[],
  query: string,
  limit = PICKER_PAGE_SIZE,
): PaginatedPickerSessions<T> {
  const safeLimit = Math.max(PICKER_PAGE_SIZE, limit)
  const needle = query.trim().toLowerCase()
  const filtered = needle
    ? items.filter((s) => s.name.toLowerCase().includes(needle) || (s.display_name ? s.display_name.toLowerCase().includes(needle) : false))
    : [...items]
  const visible = filtered.slice(0, safeLimit)
  const remaining = Math.max(0, filtered.length - visible.length)
  return {
    total: items.length,
    filteredTotal: filtered.length,
    visible,
    hasMore: remaining > 0,
    remaining,
    nextStep: Math.min(PICKER_PAGE_SIZE, remaining),
  }
}

export interface PickerNewOption {
  kind: 'herdr_new' | 'tmux_new' | 'shell'
  recommendedForAgents: boolean
}

// Orders new-session options by user goal (D16) and marks the recommended
// option for running coding agents without pushing existing tmux users to
// install herdr when herdr is absent.
export function resolvePickerNewOptions(opts: {
  herdr?: boolean
  tmux?: boolean
  unknown?: boolean
}): PickerNewOption[] {
  const out: PickerNewOption[] = []
  const hasHerdr = !!opts.herdr
  const hasTmux = !!opts.tmux || !!opts.unknown
  if (hasHerdr) {
    out.push({ kind: 'herdr_new', recommendedForAgents: true })
  }
  if (hasTmux) {
    out.push({ kind: 'tmux_new', recommendedForAgents: !hasHerdr && !!opts.tmux })
  }
  out.push({ kind: 'shell', recommendedForAgents: false })
  return out
}

// Derives OpenPicker-equivalent herdr/tmux availability for a saved host from
// its cached capabilities and any currently running sessions on that host.
export function hostMuxAvailability(
  host: Pick<Host, 'id' | 'capabilities'> | null | undefined,
  sessions?: readonly Pick<SessionInfo, 'host_id' | 'persistence'>[],
): { herdr: boolean; tmux: boolean; unknown: boolean } {
  if (!host) return { herdr: false, tmux: false, unknown: false }
  const caps = host.capabilities
  const hasRunningHerdr = !!sessions?.some((s) => s.host_id === host.id && s.persistence === 'herdr')
  const hasRunningTmux = !!sessions?.some((s) => s.host_id === host.id && s.persistence === 'tmux')
  const herdrCap = caps?.herdr
  const tmuxCap = caps?.tmux
  const herdr = herdrCap === 'installed' || (herdrCap !== 'missing' && herdrCap !== 'broken' && hasRunningHerdr)
  const tmux = tmuxCap === 'installed' || (tmuxCap !== 'missing' && tmuxCap !== 'broken' && hasRunningTmux)
  const tmuxUnknown = !tmuxCap || tmuxCap === 'unknown'
  const herdrUnknown = !herdrCap || herdrCap === 'unknown'
  const unknown = !tmux && tmuxUnknown && (!herdr || herdrUnknown)
  return { herdr, tmux, unknown }
}

// Reuses resolvePickerNewOptions for agent-capable session creation
// (herdr_new / tmux_new, omitting plain shell) so NewAgentDialog follows the
// exact same availability rules as OpenPicker.
export function resolveHostNewMuxOptions(
  host: Pick<Host, 'id' | 'capabilities'> | null | undefined,
  sessions?: readonly Pick<SessionInfo, 'host_id' | 'persistence'>[],
): Array<PickerNewOption & { kind: 'herdr_new' | 'tmux_new' }> {
  return resolvePickerNewOptions(hostMuxAvailability(host, sessions)).filter(
    (opt): opt is PickerNewOption & { kind: 'herdr_new' | 'tmux_new' } => opt.kind !== 'shell',
  )
}
