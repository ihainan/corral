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
//   falls back to showing all five kinds (`known: false`).
// - When detection ran (`known: true`), only 'installed' kinds are returned.
//   If none are installed, `kinds` is empty so the dialog shows an install hint.
// - `piInstalled` tracks whether Pi (read-only / terminal-launched) is installed
//   so a Pi-only host does not falsely claim Pi was not found (B38).
export function resolveHostAgentKinds(agents: AgentCapMap): {
  kinds: StartableAgentKind[]
  known: boolean
  piInstalled: boolean
} {
  if (!agents) return { kinds: [...STARTABLE_AGENT_KINDS], known: false, piInstalled: false }
  let anyKnown = false
  const installed: StartableAgentKind[] = []
  for (const k of STARTABLE_AGENT_KINDS) {
    const st = agents[k]
    if (st === 'installed') {
      anyKnown = true
      installed.push(k)
    } else if (st === 'missing') {
      anyKnown = true
    }
  }
  const piInstalled = agents.pi === 'installed'
  if (piInstalled || agents.pi === 'missing') {
    anyKnown = true
  }
  if (!anyKnown) return { kinds: [...STARTABLE_AGENT_KINDS], known: false, piInstalled: false }
  return { kinds: installed, known: true, piInstalled }
}

// Picks the default agent kind for a host:
// 1. Last kind started on this host, if still available/installed on this host.
// 2. Otherwise the first available kind in canonical priority order:
//    Claude Code -> Codex -> OpenCode -> Antigravity -> Devin.
// 3. null when no startable agents are installed.
export function pickDefaultAgentKind(
  available: readonly StartableAgentKind[],
  lastForHost?: StartableAgentKind | null,
): StartableAgentKind | null {
  if (available.length === 0) return null
  if (lastForHost && available.includes(lastForHost)) return lastForHost
  for (const k of STARTABLE_AGENT_KINDS) {
    if (available.includes(k)) return k
  }
  return available[0]
}

export const LAST_KIND_BY_HOST_KEY = 'corral.newAgentKindByHost'

export interface KeyValueStore {
  get(key: string): string | null
  set(key: string, value: string): void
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
  kind?: StartableAgentKind
  label?: string
  dir?: string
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
