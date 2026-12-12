// Pure policy helpers for NewAgentDialog: host-filtered agent kinds,
// per-host default kind selection, and startup --model validation.

export type StartableAgentKind = 'claude' | 'codex' | 'opencode' | 'agy' | 'devin'

export const STARTABLE_AGENT_KINDS: readonly StartableAgentKind[] = [
  'claude',
  'codex',
  'opencode',
  'agy',
  'devin',
]

export type AgentCapMap = Partial<Record<string, 'installed' | 'missing' | 'broken' | 'unknown'>> | null | undefined

export function isStartableAgentKind(v: unknown): v is StartableAgentKind {
  return v === 'claude' || v === 'codex' || v === 'opencode' || v === 'agy' || v === 'devin'
}

export interface AgentInstallGuide {
  kind: StartableAgentKind
  cmd: string
}

// Official server-side installation commands shown when no startable coding
// agents are detected on the remote host (B37).
export const AGENT_INSTALL_GUIDES: readonly AgentInstallGuide[] = [
  { kind: 'claude', cmd: 'npm install -g @anthropic-ai/claude-code' },
  { kind: 'codex', cmd: 'npm install -g @openai/codex' },
  { kind: 'opencode', cmd: 'curl -fsSL https://opencode.ai/install | bash' },
  { kind: 'devin', cmd: 'curl -fsSL https://cli.devin.ai/install.sh | bash' },
]

// Filters startable agent kinds by a host's capability probe result.
// - Unknown/missing probe data (old cache, unchecked host, or all 'unknown')
//   falls back to showing all five kinds (`known: false`, `unknownKinds: []`).
// - When detection ran (`known: true`), confirmed 'missing' kinds are excluded,
//   while both 'installed' and 'unknown' (incomplete/older cache) kinds stay
//   selectable; the latter are listed in `unknownKinds` so the UI can mark them
//   as unchecked instead of silently hiding them.
// - If all five are confirmed 'missing', `kinds` is empty so the dialog shows
//   an install hint.
// - `piInstalled` tracks whether Pi (read-only / terminal-launched) is installed
//   so a Pi-only host does not falsely claim Pi was not found (B38).
export function resolveHostAgentKinds(agents: AgentCapMap): {
  kinds: StartableAgentKind[]
  known: boolean
  unknownKinds: StartableAgentKind[]
  piInstalled: boolean
} {
  if (!agents) return { kinds: [...STARTABLE_AGENT_KINDS], known: false, unknownKinds: [], piInstalled: false }
  let anyKnown = false
  const kinds: StartableAgentKind[] = []
  const unknownKinds: StartableAgentKind[] = []
  for (const k of STARTABLE_AGENT_KINDS) {
    const st = agents[k]
    if (st === 'installed') {
      anyKnown = true
      kinds.push(k)
    } else if (st === 'missing') {
      anyKnown = true
    } else {
      kinds.push(k)
      unknownKinds.push(k)
    }
  }
  const piInstalled = agents.pi === 'installed'
  if (piInstalled || agents.pi === 'missing') {
    anyKnown = true
  }
  if (!anyKnown) return { kinds: [...STARTABLE_AGENT_KINDS], known: false, unknownKinds: [], piInstalled: false }
  return { kinds, known: true, unknownKinds, piInstalled }
}

// Picks the default agent kind for a host:
// 1. Last kind started on this host, if still available on this host.
// 2. Otherwise the first confirmed-installed kind in canonical priority order:
//    Claude Code -> Codex -> OpenCode -> Antigravity -> Devin.
// 3. Otherwise the first available (unchecked) kind in canonical priority order.
// 4. null when no startable agents are available.
export function pickDefaultAgentKind(
  available: readonly StartableAgentKind[],
  lastForHost?: StartableAgentKind | null,
  unknownKinds?: readonly StartableAgentKind[],
): StartableAgentKind | null {
  if (available.length === 0) return null
  if (lastForHost && available.includes(lastForHost)) return lastForHost
  if (unknownKinds && unknownKinds.length > 0) {
    const unknownSet = new Set(unknownKinds)
    for (const k of STARTABLE_AGENT_KINDS) {
      if (available.includes(k) && !unknownSet.has(k)) return k
    }
  }
  for (const k of STARTABLE_AGENT_KINDS) {
    if (available.includes(k)) return k
  }
  return available[0]
}

export const LAST_KIND_BY_HOST_KEY = 'corral.newAgentKindByHost'
export const RECENT_DIRS_BY_HOST_KEY = 'corral.newAgentDirsByHost'

export interface KeyValueStore {
  get(key: string): string | null
  set(key: string, value: string): void
}

export function parseRecentDirsByHost(raw: string | null): Record<string, string[]> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: Record<string, string[]> = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (!Array.isArray(v)) continue
      const list = v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0).slice(0, 10)
      if (list.length > 0) out[k] = list
    }
    return out
  } catch {
    return {}
  }
}

export function readRecentDirsForHost(store: KeyValueStore, hostId: number | undefined): string[] {
  if (!hostId || hostId <= 0) return []
  const map = parseRecentDirsByHost(store.get(RECENT_DIRS_BY_HOST_KEY))
  return map[String(hostId)] ?? []
}

export function writeRecentDirForHost(store: KeyValueStore, hostId: number | undefined, dir: string): void {
  const clean = dir.trim()
  if (!hostId || hostId <= 0 || !clean) return
  try {
    const map = parseRecentDirsByHost(store.get(RECENT_DIRS_BY_HOST_KEY))
    const prev = map[String(hostId)] ?? []
    map[String(hostId)] = [clean, ...prev.filter((x) => x !== clean)].slice(0, 10)
    store.set(RECENT_DIRS_BY_HOST_KEY, JSON.stringify(map))
  } catch {
    // ignore storage quota errors
  }
}

export interface MuxAgentLike {
  pane_id: string
  cwd?: string
  session?: string
}

export interface MuxSessionLike {
  id: string
  host_id: number
  persistence?: string
  state?: string
  mux_session?: string
  meta?: {
    t?: string
    lost?: boolean
    workspaces?: { agents?: MuxAgentLike[] }[]
  } | null
}

export function isReadyHerdrMeta(s: MuxSessionLike): boolean {
  return s.persistence === 'herdr' && s.meta?.t === 'herdr' && !s.meta.lost
}

export function isReadyMuxMeta(s: MuxSessionLike): boolean {
  if (s.persistence === 'herdr') return s.meta?.t === 'herdr' && !s.meta.lost
  if (s.persistence === 'tmux') return s.meta?.t === 'tmux' && !s.meta.lost
  return false
}

export function collectSessionAgentDirs(sess: MuxSessionLike | null | undefined): string[] {
  if (!sess || !isReadyMuxMeta(sess)) return []
  const seen = (sess.meta?.workspaces ?? [])
    .flatMap((w) => (w.agents ?? []).map((a) => a.cwd ?? ''))
    .filter((d) => d.trim().length > 0)
  return [...new Set(seen)]
}

export function computeHostDirs(
  sess: MuxSessionLike | null | undefined,
  store: KeyValueStore,
  parentDir?: string,
): string[] {
  const seen = collectSessionAgentDirs(sess)
  const recent = readRecentDirsForHost(store, sess?.host_id)
  return [...new Set([...(parentDir ? [parentDir] : []), ...seen, ...recent])].slice(0, 12)
}

export function computeHostDefaultDir(
  sess: MuxSessionLike | null | undefined,
  store: KeyValueStore,
  parentDir?: string,
): string {
  return parentDir || computeHostDirs(sess, store)[0] || '~/'
}

// Mirrors backend agentDir: accepts "~", "~/...", or "/..." up to 4096 bytes
// with no control characters.
export function isValidAgentDir(dir: string): boolean {
  const d = dir.trim()
  if (!d || d.length > 4096 || /[\x00-\x1f\x7f]/.test(d)) return false
  return d === '~' || d.startsWith('~/') || d.startsWith('/')
}

export function isBadFolderFormatError(
  dir: string,
  err?: { code?: string; message?: string; extra?: Record<string, unknown> },
): boolean {
  if (!isValidAgentDir(dir)) return true
  if (err?.extra?.reason === 'format') return true
  if (err?.code === 'bad_folder' && /full path|under ~\//i.test(err.message ?? '')) return true
  return false
}

export type NewAgentSessionPendingState = 'none' | 'loading' | 'reconnecting'

// Classifies sessions for NewAgentDialog so a herdr session whose summary has
// not arrived yet (or is temporarily disconnected) reports loading/reconnecting
// instead of contradicting the page with "no available sessions".
export function classifyNewAgentSessions<S extends MuxSessionLike>(
  sessions: readonly S[],
  opts?: { parentSessionId?: string; hostLock?: number },
): { ready: S[]; pendingState: NewAgentSessionPendingState } {
  const parentSessionId = opts?.parentSessionId
  const hostLock = opts?.hostLock
  const scope = parentSessionId
    ? sessions.filter((s) => s.id === parentSessionId)
    : hostLock && hostLock > 0
      ? sessions.filter((s) => s.host_id === hostLock)
      : sessions
  const ready = parentSessionId
    ? scope.filter((s) => isReadyHerdrMeta(s))
    : scope.filter((s) => isReadyHerdrMeta(s) || s.persistence === 'tmux')
  if (ready.length > 0) return { ready, pendingState: 'none' }
  const pendingHerdrs = scope.filter((s) => s.persistence === 'herdr' && !isReadyHerdrMeta(s))
  if (pendingHerdrs.length === 0) return { ready, pendingState: 'none' }
  const hasLoading = pendingHerdrs.some(
    (s) => s.state !== 'reconnecting' && (!s.meta || s.meta.t !== 'herdr'),
  )
  return { ready, pendingState: hasLoading ? 'loading' : 'reconnecting' }
}

// Collects running agent conversation IDs across BOTH herdr and tmux sessions
// so Resume -> "Ended only" never misses an active tmux conversation.
export function collectRunningAgentSessions<S extends MuxSessionLike>(
  sessions: readonly S[],
  hostId?: number,
): Map<string, { s: S; pane: string }> {
  const out = new Map<string, { s: S; pane: string }>()
  for (const s of sessions) {
    if (hostId && hostId > 0 && s.host_id !== hostId) continue
    if (!isReadyMuxMeta(s)) continue
    for (const w of s.meta?.workspaces ?? []) {
      for (const a of w.agents ?? []) {
        if (a.session && !out.has(a.session)) {
          out.set(a.session, { s, pane: a.pane_id })
        }
      }
    }
  }
  return out
}

export function parseLastKindByHost(raw: string | null): Record<string, StartableAgentKind> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: Record<string, StartableAgentKind> = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (isStartableAgentKind(v)) out[k] = v
    }
    return out
  } catch {
    return {}
  }
}

export function readLastKindForHost(store: KeyValueStore, hostId: number | undefined): StartableAgentKind | null {
  if (!hostId || hostId <= 0) return null
  const map = parseLastKindByHost(store.get(LAST_KIND_BY_HOST_KEY))
  return map[String(hostId)] ?? null
}

export function writeLastKindForHost(store: KeyValueStore, hostId: number | undefined, kind: StartableAgentKind): void {
  if (!hostId || hostId <= 0) return
  try {
    const map = parseLastKindByHost(store.get(LAST_KIND_BY_HOST_KEY))
    map[String(hostId)] = kind
    store.set(LAST_KIND_BY_HOST_KEY, JSON.stringify(map))
  } catch {
    // ignore storage quota errors
  }
}

// All five startable agents support `--model <name>` at startup.
const STARTUP_MODEL_KINDS = new Set<StartableAgentKind>(['claude', 'codex', 'opencode', 'agy', 'devin'])

export function agentSupportsStartupModel(kind: StartableAgentKind | null | undefined): boolean {
  return !!kind && STARTUP_MODEL_KINDS.has(kind)
}

// OpenCode and Antigravity automatically fetch their model list once when a
// host has no cached list yet.
export function shouldAutoFetchAgentModels(kind: StartableAgentKind | null | undefined): boolean {
  return kind === 'opencode' || kind === 'agy'
}

export function agentModelFlightKey(hostId: number, sessionId: string, kind: StartableAgentKind): string {
  return hostId > 0 ? `h:${hostId}:${kind}` : `s:${sessionId}:${kind}`
}

export type ModelRefreshErrorKey =
  | 'newAgent.modelRefreshCommandNotFound'
  | 'newAgent.modelRefreshTimeout'
  | 'newAgent.modelRefreshBusy'
  | 'newAgent.modelRefreshEmpty'
  | 'newAgent.modelRefreshParseFailed'
  | 'newAgent.modelRefreshCommandFailed'
  | 'newAgent.modelRefreshNotFound'
  | 'newAgent.modelRefreshPermission'
  | 'newAgent.modelRefreshFailed'

export function modelRefreshErrorKey(kind: StartableAgentKind, refreshError?: string): ModelRefreshErrorKey {
  if (shouldAutoFetchAgentModels(kind)) {
    switch (refreshError) {
      case 'command_not_found':
        return 'newAgent.modelRefreshCommandNotFound'
      case 'timeout':
        return 'newAgent.modelRefreshTimeout'
      case 'ssh_channels_busy':
        return 'newAgent.modelRefreshBusy'
      case 'empty':
        return 'newAgent.modelRefreshEmpty'
      case 'parse_failed':
        return 'newAgent.modelRefreshParseFailed'
      default:
        return 'newAgent.modelRefreshCommandFailed'
    }
  }
  switch (refreshError) {
    case 'not_found':
    case 'empty':
      return 'newAgent.modelRefreshNotFound'
    case 'permission_denied':
      return 'newAgent.modelRefreshPermission'
    case 'ssh_channels_busy':
      return 'newAgent.modelRefreshBusy'
    default:
      return 'newAgent.modelRefreshFailed'
  }
}

// Per-(host, kind) in-flight promise deduplicator for model list refreshes so
// switching kinds or reopening the dialog while a fetch is still running never
// triggers a duplicate remote request.
export class AgentModelFlightTracker<T = unknown> {
  private inflight = new Map<string, Promise<T>>()

  get(key: string): Promise<T> | undefined {
    return this.inflight.get(key)
  }

  has(key: string): boolean {
    return this.inflight.has(key)
  }

  run(key: string, fn: () => Promise<T>): Promise<T> {
    const existing = this.inflight.get(key)
    if (existing) return existing
    let base: Promise<T>
    try {
      base = Promise.resolve(fn())
    } catch (err) {
      base = Promise.reject(err)
    }
    const p = base.finally(() => {
      if (this.inflight.get(key) === p) {
        this.inflight.delete(key)
      }
    })
    this.inflight.set(key, p)
    return p
  }

  clear(): void {
    this.inflight.clear()
  }
}

// Mirrors backend sideModel / agentModelOK: starts with ASCII alnum, allows
// model-name characters only, <= 128 chars (empty means "default").
const STARTUP_MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9._:/@[\]-]{0,127}$/

export function isValidStartupModel(model: string): boolean {
  const m = model.trim()
  return m === '' || STARTUP_MODEL_RE.test(m)
}

export interface NewAgentStartMeta {
  kind: StartableAgentKind
  label?: string
  dir?: string
}

export interface ProvisionalSessionRef {
  id: string
  host_id?: number
  persistence?: string
  mux_session?: string
}

export interface ProvisionalPick {
  s: string
  pane?: string
  key?: string
}

export interface ProvisionalEntryLike<S extends ProvisionalSessionRef = ProvisionalSessionRef> {
  key: string
  s: S
  pane?: string
}

export interface ArrivingAgentState<S extends ProvisionalSessionRef = ProvisionalSessionRef> {
  s: S
  pane: string
  key: string
  until: number
  late?: boolean
  openInSplit?: boolean
  parentKey?: string
  kind?: StartableAgentKind
  label?: string
  dir?: string
}

// Finds the real list entry corresponding to a newly started agent.
// For tmux launches, `started()` initially keys the provisional entry by
// `tmuxKey(s)` (no pane), while `listAgents()` upgrades the session into an
// agent pane row keyed by `agentKey(s, pane_id)` once the agent is detected.
export function findArrivingEntry<
  S extends ProvisionalSessionRef,
  E extends ProvisionalEntryLike<S>,
>(entries: readonly E[], arriving: ArrivingAgentState<S>): E | undefined {
  if (arriving.s.persistence === 'tmux' && !arriving.pane) {
    const paneMatch = entries.find(
      (e) =>
        !!e.pane &&
        (e.s.id === arriving.s.id ||
          (e.s.persistence === 'tmux' &&
            e.s.host_id === arriving.s.host_id &&
            !!arriving.s.mux_session &&
            e.s.mux_session === arriving.s.mux_session)),
    )
    if (paneMatch) return paneMatch
    return undefined
  }
  return entries.find((e) => e.key === arriving.key)
}

// Decides whether an arriving agent that just appeared in the list should be
// auto-selected, or whether the user already manually navigated away and should
// receive a non-intrusive toast instead of losing their current view.
export function shouldAutoFocusArriving(opts: {
  arrivingKey: string
  openInSplit?: boolean
  parentKey?: string
  focusedKey?: string | null
  onPhoneList?: boolean
}): boolean {
  if (opts.onPhoneList) return false
  if (opts.openInSplit) {
    return !!opts.parentKey && opts.focusedKey === opts.parentKey
  }
  return opts.focusedKey === opts.arrivingKey
}

// Resolves a newly launched agent as the active provisional entry before
// herdr's summary / sessions poll catches up, so switching to a newly started
// agent happens immediately instead of staying on the previously open agent.
export function resolveProvisionalEntry<S extends ProvisionalSessionRef>(
  pick: ProvisionalPick | null,
  picked: ProvisionalEntryLike<S> | undefined,
  arriving: ArrivingAgentState<S> | null,
): ProvisionalEntryLike<S> | undefined {
  if (picked || !pick || !arriving || arriving.openInSplit) return undefined
  const paneMatches = (pick.pane ?? '') === (arriving.pane ?? '')
  const sessionMatches = pick.s === arriving.s.id
  const keyMatches = !!pick.key && pick.key === arriving.key
  if (!((sessionMatches && paneMatches) || keyMatches)) return undefined
  return {
    key: arriving.key,
    s: arriving.s,
    pane: arriving.pane || undefined,
  }
}
