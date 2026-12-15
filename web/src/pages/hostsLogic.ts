import type { Host, OpenChoice, SessionInfo, SharedSession } from '../api'
import { usefulSessionTitle } from '../terminal/tmuxRow'

export const HOSTS_SEARCH_THRESHOLD = 6
export const SWIPE_EDGE_GUARD_PX = 20
export const SWIPE_DIRECTION_RATIO = 1.5

export interface SessionAgentSummary {
  waiting: number
  working: number
  done: number
  lost: boolean
}

export type SessionIconKind = 'agent' | 'terminal'

export interface SessionRowModel {
  id: string
  title: string
  hostName: string
  statusText: string
  subtitle: string
  needsAttention: boolean
  iconKind: SessionIconKind
  confirmLabel: string
  menuLabel: string
}

export interface HostRowMeta {
  text: string
  needsAttention: boolean
  isCount: boolean
}

export function shouldShowHostsSearch(
  hostCount: number,
  runningCount: number,
  query: string,
  sharedCount = 0,
): boolean {
  return (
    query.trim() !== '' ||
    hostCount >= HOSTS_SEARCH_THRESHOLD ||
    runningCount >= HOSTS_SEARCH_THRESHOLD ||
    sharedCount >= HOSTS_SEARCH_THRESHOLD
  )
}

export function shouldShowHostsSort(hostCount: number, isPhone: boolean): boolean {
  if (hostCount <= 0) return false
  return !isPhone || hostCount >= HOSTS_SEARCH_THRESHOLD
}

export function shouldShowEmptyRunningSection(opts: {
  runningCount: number
  hostCount: number | null
  sessionsLoaded: boolean
  sessionsFailed: boolean
  hasSearch: boolean
  onboardingVisible: boolean
}): boolean {
  if (opts.runningCount > 0) return false
  if (opts.hostCount === null || opts.hostCount <= 0) return false
  if (!opts.sessionsLoaded || opts.sessionsFailed) return false
  if (opts.hasSearch || opts.onboardingVisible) return false
  return true
}

export function formatNewSessionHostMenuHint(
  h: Host,
  allHosts: Host[],
  opts: {
    viaLabel: (name: string) => string
    relTime: (ts: number) => string
    lastConnectedLabel: (when: string) => string
    neverConnectedLabel: string
  },
): string | undefined {
  if (!hasDuplicateHostName(h.name, h.address, allHosts, h.id)) return undefined
  const disambig = hostDisambiguationText(h, allHosts, {
    relTime: opts.relTime,
    lastConnectedLabel: opts.lastConnectedLabel,
    neverConnectedLabel: opts.neverConnectedLabel,
  })
  return formatHostSubtitle(h, allHosts, opts.viaLabel, disambig)
}

export function shouldLockHorizontalSwipe(opts: {
  dx: number
  dy: number
  startX: number
  wasOpen: boolean
}): boolean {
  const { dx, dy, startX, wasOpen } = opts
  if (startX < SWIPE_EDGE_GUARD_PX) return false
  if (!(dx < 0 || wasOpen)) return false
  return Math.abs(dx) > Math.abs(dy) * SWIPE_DIRECTION_RATIO
}

export function sessionHasAgents(s: SessionInfo, ag: SessionAgentSummary | null): boolean {
  if (ag && (ag.waiting > 0 || ag.working > 0 || ag.done > 0)) return true
  if (s.meta?.t === 'herdr') {
    return s.meta.workspaces.some((w) => w.agents.length > 0)
  }
  return false
}

export function buildSessionRowModel(opts: {
  session: SessionInfo
  which: string
  agents: SessionAgentSummary | null
  stale: boolean
  relCreated: string
  tr: (key: string, params?: Record<string, string | number>) => string
}): SessionRowModel {
  const { session: s, which, agents: ag, stale, relCreated, tr } = opts
  const unknown = !!ag && (ag.lost || stale)
  const waiting = ag && !unknown ? ag.waiting : 0
  const done = ag && !unknown ? ag.done : 0
  const working = ag && !unknown ? ag.working : 0

  const statusText = unknown
    ? tr('hosts.agentsUnknown')
    : waiting > 0
      ? tr('hosts.herdrWaiting', { n: waiting })
      : done > 0
        ? tr('hosts.herdrDone', { n: done })
        : working > 0
          ? tr('hosts.herdrWorking', { n: working })
          : ''

  const hostShort = s.meta?.t === 'tmux' ? s.meta.host_short : undefined
  const extraTitle = usefulSessionTitle(s.title, { which, hostName: s.host_name, hostShort })
  // Status leads so truncation on narrow screens never hides it; keep any
  // distinct session title visible right after status (or after host when idle).
  const subtitle = statusText
    ? [statusText, extraTitle, s.host_name, relCreated].filter(Boolean).join(' · ')
    : [s.host_name, extraTitle, relCreated].filter(Boolean).join(' · ')
  const confirmLabel = `${which}${extraTitle ? ' · ' + extraTitle : ''}`
  const menuLabel = `${s.host_name} · ${which}`

  return {
    id: s.id,
    title: which,
    hostName: s.host_name,
    statusText,
    subtitle,
    needsAttention: waiting > 0,
    iconKind: sessionHasAgents(s, ag) ? 'agent' : 'terminal',
    confirmLabel,
    menuLabel,
  }
}

export function buildHostRowMeta(opts: {
  host: Host
  runningCount: number
  waitingCount: number
  busy: boolean
  relLastConnected: string
  tr: (key: string, params?: Record<string, string | number>) => string
}): HostRowMeta {
  const { runningCount, waitingCount, busy, relLastConnected, tr } = opts
  if (busy) {
    return { text: tr('hosts.connecting'), needsAttention: false, isCount: false }
  }
  if (runningCount > 0) {
    const text =
      runningCount === 1
        ? tr('hosts.sessionCountOne')
        : tr('hosts.sessionCount', { n: runningCount })
    return { text, needsAttention: waitingCount > 0, isCount: true }
  }
  if (relLastConnected) {
    return { text: tr('hosts.lastConnected', { when: relLastConnected }), needsAttention: false, isCount: false }
  }
  return { text: '', needsAttention: false, isCount: false }
}

export function formatHostSubtitle(
  h: Host,
  allHosts: Host[] | null,
  viaLabel: (name: string) => string,
  disambig?: string,
): string {
  const base = `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`
  const parts = [base]
  if (h.jump_host_id) {
    const jumpName = allHosts?.find((x) => x.id === h.jump_host_id)?.name ?? '?'
    parts.push(viaLabel(jumpName))
  }
  if (disambig) parts.push(disambig)
  return parts.join(' · ')
}

export function hostTargetKey(h: Pick<Host, 'username' | 'address' | 'port'>): string {
  return `${h.username}@${h.address}:${h.port || 22}`.toLowerCase()
}

// Check whether another saved host already uses the same effective display name.
export function hasDuplicateHostName(
  name: string,
  address: string,
  allHosts: Pick<Host, 'id' | 'name'>[] | null | undefined,
  excludeId?: number,
): string | null {
  const effective = (name.trim() || address.trim()).toLowerCase()
  if (!effective || !allHosts?.length) return null
  const dup = allHosts.find((h) => h.id !== excludeId && h.name.trim().toLowerCase() === effective)
  return dup ? dup.name : null
}

// Return an extra disambiguating label when multiple hosts share both the same
// display name and the same user@address:port target (047).
export function hostDisambiguationText(
  h: Pick<Host, 'id' | 'name' | 'username' | 'address' | 'port' | 'last_connected_at'>,
  allHosts: Pick<Host, 'id' | 'name' | 'username' | 'address' | 'port' | 'last_connected_at'>[] | null | undefined,
  opts: {
    relTime: (ts: number) => string
    lastConnectedLabel: (when: string) => string
    neverConnectedLabel: string
  },
): string {
  if (!allHosts || allHosts.length < 2) return ''
  const normName = h.name.trim().toLowerCase()
  const target = hostTargetKey(h)
  const peers = allHosts.filter(
    (other) => other.name.trim().toLowerCase() === normName && hostTargetKey(other) === target,
  )
  if (peers.length < 2) return ''
  const timeText = h.last_connected_at
    ? opts.lastConnectedLabel(opts.relTime(h.last_connected_at))
    : opts.neverConnectedLabel
  const sameTimePeers = peers.filter((p) => {
    const pText = p.last_connected_at
      ? opts.lastConnectedLabel(opts.relTime(p.last_connected_at))
      : opts.neverConnectedLabel
    return pText === timeText
  })
  return sameTimePeers.length > 1 ? `${timeText} · #${h.id}` : timeText
}

export interface HostDeleteImpact {
  sessionCount: number
  plainCount: number
  muxCount: number
  forwardCount: number
}

export function summarizeHostDeleteImpact(
  sessions: Pick<SessionInfo, 'persistence'>[],
  forwardCount: number,
): HostDeleteImpact {
  let plainCount = 0
  let muxCount = 0
  for (const s of sessions) {
    if (s.persistence === 'tmux' || s.persistence === 'herdr') muxCount++
    else plainCount++
  }
  return {
    sessionCount: sessions.length,
    plainCount,
    muxCount,
    forwardCount: Math.max(0, forwardCount),
  }
}

export function newSessionChoiceForHost(h: Host): OpenChoice {
  if (h.persistence === 'none') {
    return { kind: 'shell' }
  }
  const caps = h.capabilities
  const herdrKnown = caps?.herdr === 'installed' || caps?.herdr === 'missing' || caps?.herdr === 'broken'
  const tmuxKnown = caps?.tmux === 'installed' || caps?.tmux === 'missing'
  const herdrUsable = caps?.herdr === 'installed'
  const tmuxUsable = caps?.tmux === 'installed'

  if (h.persistence === 'herdr') {
    if (herdrUsable || !herdrKnown) return { kind: 'herdr_new' }
    if (tmuxUsable) return { kind: 'tmux_new' }
    if (!tmuxKnown) return { kind: 'auto_new' }
    return { kind: 'shell' }
  }
  if (h.persistence === 'tmux') {
    if (tmuxUsable || !tmuxKnown) return { kind: 'tmux_new' }
    if (herdrUsable) return { kind: 'herdr_new' }
    if (!herdrKnown) return { kind: 'auto_new' }
    return { kind: 'shell' }
  }
  if (herdrUsable) return { kind: 'herdr_new' }
  if (tmuxUsable) return { kind: 'tmux_new' }
  if (!herdrKnown || !tmuxKnown) return { kind: 'auto_new' }
  return { kind: 'shell' }
}

export function newSessionLabelKey(
  choice: OpenChoice,
): 'hosts.newHerdrSession' | 'hosts.newTmuxSession' | 'hosts.newPlainSession' | 'hosts.newSession' {
  if (choice.kind === 'herdr_new' || choice.kind === 'herdr') return 'hosts.newHerdrSession'
  if (choice.kind === 'tmux_new' || choice.kind === 'tmux') return 'hosts.newTmuxSession'
  if (choice.kind === 'auto_new') return 'hosts.newSession'
  return 'hosts.newPlainSession'
}

// One-shot handoff so HostsPage can toast + highlight a newly added host (065).
let justAddedHost: Host | null = null
let justAddedHostKeyNotPinned = false
export function rememberJustAddedHost(h: Host) {
  justAddedHost = h
  justAddedHostKeyNotPinned = false
}
export function rememberJustAddedHostKeyNotPinned() {
  justAddedHostKeyNotPinned = true
}
export function consumeJustAddedHost(): Host | null {
  const h = justAddedHost
  justAddedHost = null
  return h
}
export function consumeJustAddedHostKeyNotPinned(): boolean {
  const v = justAddedHostKeyNotPinned
  justAddedHostKeyNotPinned = false
  return v
}

export function filterHostsList(hosts: Host[], query: string, order: 'name' | 'recent'): Host[] {
  const needle = query.trim().toLowerCase()
  return hosts
    .filter((h) => !needle || [h.name, h.address, h.username].some((x) => x.toLowerCase().includes(needle)))
    .sort((a, b) => (order === 'recent' ? b.last_connected_at - a.last_connected_at : 0) || a.name.localeCompare(b.name) || a.id - b.id)
}

export function sortRunningSessions(
  sessions: readonly SessionInfo[],
  waitingIn: (s: SessionInfo) => number,
): SessionInfo[] {
  return [...sessions].sort(
    (a, b) => Number(waitingIn(b) > 0) - Number(waitingIn(a) > 0) || a.created_at - b.created_at || a.id.localeCompare(b.id),
  )
}

export function filterRunningSessions(sessions: SessionInfo[], whichOf: (s: SessionInfo) => string, query: string): SessionInfo[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return sessions
  return sessions.filter((s) =>
    [whichOf(s), s.host_name, s.title, s.display_name ?? '', s.mux_session ?? ''].some((x) => x.toLowerCase().includes(needle)),
  )
}

export function filterSharedSessions(shared: SharedSession[], query: string): SharedSession[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return shared
  return shared.filter((s) =>
    [s.host_name, s.title, s.owner_name].some((x) => (x ?? '').toLowerCase().includes(needle)),
  )
}

export function buildCloseSessionConfirmTitle(opts: {
  label: string
  disconnectOnly?: boolean
  tr: (key: string, params?: Record<string, string | number>) => string
}): string {
  const { label, disconnectOnly, tr } = opts
  return tr(disconnectOnly ? 'term.disconnectNamed' : 'hosts.closeSessionOf', {
    name: label,
  })
}

export function buildCloseSessionConfirmSub(opts: {
  hostName: string
  startedWhen: string
  tr: (key: string, params?: Record<string, string | number>) => string
}): string {
  const { hostName, startedWhen, tr } = opts
  const started = tr('hosts.startedAgo', { when: startedWhen })
  return hostName ? `${hostName} · ${started}` : started
}

// Picks the best active session on a host for opening the file browser directly
// from the Hosts menu (D34): prefers a connected ("running") session over one
// that is currently reconnecting.
export function pickSessionForHostFiles<S extends Pick<SessionInfo, 'id' | 'host_id' | 'state'>>(
  hostId: number,
  sessions: readonly S[],
): S | null {
  let fallback: S | null = null
  for (const s of sessions) {
    if (s.host_id !== hostId) continue
    if (s.state === 'running') return s
    if (s.state === 'reconnecting' && !fallback) fallback = s
  }
  return fallback
}

// Merges a late /api/credentials response with locally generated or imported
// keys and the currently selected credentialId so a retry finishing in the
// background never drops a key the user just created or chose.
export function mergeHostKeys<K extends { id: number }>(
  fetched: readonly K[],
  current: readonly K[],
  localAdded: readonly K[],
  selectedId: number | null,
): K[] {
  const seen = new Set<number>()
  const out: K[] = []
  for (const k of fetched) {
    if (!seen.has(k.id)) {
      seen.add(k.id)
      out.push(k)
    }
  }
  for (const k of localAdded) {
    if (!seen.has(k.id)) {
      seen.add(k.id)
      out.push(k)
    }
  }
  if (selectedId !== null && !seen.has(selectedId)) {
    const sel = current.find((k) => k.id === selectedId)
    if (sel) {
      seen.add(sel.id)
      out.push(sel)
    }
  }
  return out
}
