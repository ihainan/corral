// Pure policy helpers for NewAgentDialog: host-filtered agent kinds,
// per-host default kind selection, and startup --model validation.

export type StartableAgentKind = 'claude' | 'codex' | 'devin' | 'opencode' | 'agy'

export const STARTABLE_AGENT_KINDS: readonly StartableAgentKind[] = [
  'claude',
  'codex',
  'devin',
  'opencode',
  'agy',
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
  { kind: 'devin', cmd: 'curl -fsSL https://cli.devin.ai/install.sh | bash' },
  { kind: 'opencode', cmd: 'curl -fsSL https://opencode.ai/install | bash' },
  { kind: 'agy', cmd: 'curl -fsSL https://antigravity.google/cli/install.sh | bash' },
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
//    Claude Code -> Codex -> Devin -> OpenCode -> Antigravity.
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
export const LEGACY_RECENT_DIRS_KEY = 'corral.newAgentDirs'

export interface KeyValueStore {
  get(key: string): string | null
  set(key: string, value: string): void
}

export function parseLegacyRecentDirs(raw: string | null): string[] {
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed
      .filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
      .slice(0, 10)
  } catch {
    return []
  }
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

export function readOwnedRecentDirsForHost(store: KeyValueStore, hostId: number | undefined): string[] {
  if (!hostId || hostId <= 0) return []
  const map = parseRecentDirsByHost(store.get(RECENT_DIRS_BY_HOST_KEY))
  return map[String(hostId)] ?? []
}

export function readRecentDirsForHost(store: KeyValueStore, hostId: number | undefined): string[] {
  const owned = readOwnedRecentDirsForHost(store, hostId)
  if (owned.length > 0) return owned
  if (!hostId || hostId <= 0) return []
  return parseLegacyRecentDirs(store.get(LEGACY_RECENT_DIRS_KEY))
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
  agent?: string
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
  const owned = readOwnedRecentDirsForHost(store, sess?.host_id)
  const seen = collectSessionAgentDirs(sess)
  // Legacy global dirs (corral.newAgentDirs) have no host ownership: keep them
  // at the end of the recent-folders menu as manual choices only, never ahead
  // of this host's own history or running agents.
  const legacy =
    sess?.host_id && sess.host_id > 0 && owned.length === 0
      ? parseLegacyRecentDirs(store.get(LEGACY_RECENT_DIRS_KEY))
      : []
  return [...new Set([...(parentDir ? [parentDir] : []), ...owned, ...seen, ...legacy])].slice(0, 12)
}

export function computeHostDefaultDir(
  sess: MuxSessionLike | null | undefined,
  store: KeyValueStore,
  parentDir?: string,
): string {
  const owned = readOwnedRecentDirsForHost(store, sess?.host_id)
  const seen = collectSessionAgentDirs(sess)
  return parentDir || owned[0] || seen[0] || '~/'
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

export const ZERO_SESSION_ID = '00000000-0000-0000-0000-000000000000'

export function isUnknownSessionId(sid?: string): boolean {
  const s = (sid ?? '').trim()
  return !s || s === ZERO_SESSION_ID
}

export function normalizeMatchDir(dir?: string): string {
  const s = (dir ?? '').trim()
  if (!s) return ''
  return s.replace(/\/+$/, '') || '/'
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
    const isLiveAcp = s.persistence === 'acp' && s.meta?.t === 'herdr' && !s.meta.lost
    if (!isReadyMuxMeta(s) && !isLiveAcp) continue
    for (const w of s.meta?.workspaces ?? []) {
      for (const a of w.agents ?? []) {
        if (a.session && !isUnknownSessionId(a.session) && !out.has(a.session)) {
          out.set(a.session, { s, pane: a.pane_id })
        }
      }
    }
  }
  return out
}

// Collects working directories of running OpenCode panes whose active
// conversation ID is empty or all-zeros (typical for tmux OpenCode panes).
export function collectRunningOpenCodeDirs<S extends MuxSessionLike>(
  sessions: readonly S[],
  hostId?: number,
): Map<string, { s: S; pane: string }> {
  const out = new Map<string, { s: S; pane: string }>()
  for (const s of sessions) {
    if (hostId && hostId > 0 && s.host_id !== hostId) continue
    if (!isReadyMuxMeta(s)) continue
    for (const w of s.meta?.workspaces ?? []) {
      for (const a of w.agents ?? []) {
        if (!/opencode/i.test(a.agent ?? '')) continue
        if (!isUnknownSessionId(a.session)) continue
        const dir = normalizeMatchDir(a.cwd)
        if (dir && !out.has(dir)) {
          out.set(dir, { s, pane: a.pane_id })
        }
      }
    }
  }
  return out
}

export type RunningSessionMatch<S> = { s: S; pane: string; match: 'exact' | 'possible' }

export function matchRunningAgentSession<S extends MuxSessionLike>(
  item: { id: string; kind: string; dir: string },
  exactRunning: ReadonlyMap<string, { s: S; pane: string }>,
  openCodeDirs: ReadonlyMap<string, { s: S; pane: string }>,
): RunningSessionMatch<S> | undefined {
  const exact = exactRunning.get(item.id)
  if (exact) return { ...exact, match: 'exact' }
  if (item.kind === 'opencode') {
    const dirHit = openCodeDirs.get(normalizeMatchDir(item.dir))
    if (dirHit) return { ...dirHit, match: 'possible' }
  }
  return undefined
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

export interface AgentModelEffort {
  level: string
  value?: string
}

export interface AgentModelChoice {
  value: string
  label: string
  desc?: string
  provider?: string
  efforts?: AgentModelEffort[]
  default_effort?: string
  aliases?: string[]
}

export const CLAUDE_EFFORT_LEVELS = ['low', 'medium', 'high', 'xhigh', 'max'] as const
export const CODEX_GENERIC_EFFORT_LEVELS = ['low', 'medium', 'high', 'xhigh'] as const
export const AGY_EFFORT_LEVELS = ['none', 'low', 'medium', 'high', 'xhigh', 'max'] as const
export const AGY_STARTUP_MODES = ['accept-edits', 'auto', 'plan'] as const
export type AgyStartupMode = '' | (typeof AGY_STARTUP_MODES)[number]
export const AGENT_MODEL_STALE_MS = 12 * 60 * 60 * 1000

const STARTUP_EFFORT_RE = /^[a-z]{1,32}$/
const AGY_EFFORT_SET: ReadonlySet<string> = new Set(AGY_EFFORT_LEVELS)
const AGY_MODE_SET: ReadonlySet<string> = new Set(AGY_STARTUP_MODES)

export function agentSupportsStandaloneEffort(kind: StartableAgentKind | null | undefined): boolean {
  return kind === 'claude' || kind === 'codex' || kind === 'agy'
}

export function agentSupportsEffortPicker(kind: StartableAgentKind | null | undefined): boolean {
  return kind === 'claude' || kind === 'codex' || kind === 'devin' || kind === 'agy'
}

export function isValidStartupEffort(kind: StartableAgentKind | null | undefined, effort: string): boolean {
  const e = effort.trim()
  if (!e) return true
  if (!agentSupportsStandaloneEffort(kind)) return false
  if (kind === 'agy') return AGY_EFFORT_SET.has(e)
  return STARTUP_EFFORT_RE.test(e)
}

export function isValidStartupMode(kind: StartableAgentKind | null | undefined, mode: string): boolean {
  const m = mode.trim()
  if (!m) return true
  return kind === 'agy' && AGY_MODE_SET.has(m)
}

export function canCreateNewAgentWorktree(opts: {
  tab: 'new' | 'resume'
  isSplit: boolean
  isHerdr: boolean
  kind: StartableAgentKind
}): boolean {
  if (opts.tab !== 'new' || opts.isSplit) return false
  if (opts.isHerdr) return true
  return opts.kind === 'claude' || opts.kind === 'codex' || opts.kind === 'agy'
}

export function isAgentModelCacheStale(
  res: { stale?: boolean; cached_at?: number },
  nowMs = Date.now(),
): boolean {
  if (res.stale === true) return true
  if (res.stale === false) return false
  if (typeof res.cached_at === 'number' && Number.isFinite(res.cached_at) && res.cached_at > 0) {
    return nowMs - res.cached_at * 1000 > AGENT_MODEL_STALE_MS
  }
  return false
}

// Codex, Devin, OpenCode, and Antigravity automatically fetch their model list
// once when a host has no detected list yet (none/fallback) or when the cached
// list is older than 12 hours.
export function shouldAutoFetchAgentModels(kind: StartableAgentKind | null | undefined): boolean {
  return kind === 'codex' || kind === 'devin' || kind === 'opencode' || kind === 'agy'
}

const OPENCODE_PROVIDER_TITLES: Record<string, string> = {
  'opencode-go': 'OpenCode Go',
  opencode: 'OpenCode Zen',
  'opencode-zen': 'OpenCode Zen',
  anthropic: 'Anthropic',
  openai: 'OpenAI',
  google: 'Google',
  deepseek: 'DeepSeek',
  xai: 'xAI',
  mistral: 'Mistral',
  moonshot: 'Moonshot',
  moonshotai: 'Moonshot',
  zhipu: 'Zhipu',
  zhipuai: 'Zhipu',
  openrouter: 'OpenRouter',
  ollama: 'Ollama',
  groq: 'Groq',
  minimax: 'MiniMax',
  qwen: 'Qwen',
  dashscope: 'Bailian',
  bailian: 'Bailian',
}

export function openCodeGroupInfo(value: string): { key: string; title: string; shortName: string } | null {
  const v = value.trim()
  const slash = v.indexOf('/')
  if (slash <= 0 || slash + 1 >= v.length) return null
  const prefix = v.slice(0, slash)
  const shortName = v.slice(slash + 1)
  const key = prefix.toLowerCase()
  const title = Object.hasOwn(OPENCODE_PROVIDER_TITLES, key) ? OPENCODE_PROVIDER_TITLES[key] : prefix
  return { key, title, shortName }
}

export function openCodeDisplayModelName(choice: Pick<AgentModelChoice, 'value' | 'label' | 'desc'>): string {
  const info = openCodeGroupInfo(choice.value)
  const rawLabel = (choice.label || '').trim()
  if (info) {
    if (rawLabel) {
      const lSlash = rawLabel.indexOf('/')
      if (lSlash > 0 && rawLabel.slice(0, lSlash).toLowerCase() === info.key && lSlash + 1 < rawLabel.length) {
        return rawLabel.slice(lSlash + 1)
      }
      if (!rawLabel.includes('/')) return rawLabel
    }
    return info.shortName
  }
  return rawLabel || choice.value
}

// Claude Code built-in alias mapping and models whose top-level settings
// `effortLevel` does not apply (they default to `medium` unless overridden by
// CLAUDE_CODE_EFFORT_LEVEL or `modelSettings`). Verified against Claude Code
// 2.1.348; update this block when Claude Code bumps its default alias targets.
export type ClaudeAliasKey = 'fable' | 'opus' | 'sonnet' | 'haiku'

export const CLAUDE_BUILTIN_ALIAS_MODELS: Readonly<Record<ClaudeAliasKey, string>> = {
  fable: 'claude-fable-5-2',
  opus: 'claude-opus-5-5',
  sonnet: 'claude-sonnet-5-5',
  haiku: 'claude-haiku-5-5',
}

export const CLAUDE_ALIAS_ENV_VARS: Readonly<Record<ClaudeAliasKey, string>> = {
  fable: 'ANTHROPIC_DEFAULT_FABLE_MODEL',
  opus: 'ANTHROPIC_DEFAULT_OPUS_MODEL',
  sonnet: 'ANTHROPIC_DEFAULT_SONNET_MODEL',
  haiku: 'ANTHROPIC_DEFAULT_HAIKU_MODEL',
}

const CLAUDE_ALIAS_RE = /^(?:(default)|(best|fable|opus|sonnet|haiku)(\[1m\])?)$/i
const CLAUDE_VER_MODEL_RE = /(?:^|[/.])claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2})(?=$|\[|-|@|:))?(?:$|\[|-|@|:)/i
const CLAUDE_EFFORT_RANK: Readonly<Record<string, number>> = {
  low: 0,
  medium: 1,
  high: 2,
  xhigh: 3,
  max: 4,
}
const CLAUDE_FOUR_EFFORT_LEVELS = ['low', 'medium', 'high', 'max'] as const

function parseClaudeModelVersion(model?: string): { fam: string; maj: number; minor: number } | null {
  const s = (model ?? '').trim()
  if (!s) return null
  const m = CLAUDE_VER_MODEL_RE.exec(s)
  if (!m) return null
  return {
    fam: m[1].toLowerCase(),
    maj: Number(m[2]),
    minor: m[3] ? Number(m[3]) : 0,
  }
}

// Returns the documented supported effort levels for a versioned Claude model:
// - non-empty array when supported (5 levels for Fable / Opus 4.7+ / Sonnet 5+ / Haiku 5.5+;
//   4 levels without xhigh for Opus 4.6 / Sonnet 4.6)
// - empty array [] when confirmed unsupported (older Claude models such as Haiku 4.5, Sonnet 4.5)
// - null when the model string is not a recognized versioned Claude model ID (unknown)
export function claudeModelSupportedEffortLevels(model?: string): readonly string[] | null {
  const v = parseClaudeModelVersion(model)
  if (!v) return null
  if (v.fam === 'fable') return CLAUDE_EFFORT_LEVELS
  if (v.fam === 'opus') {
    if (v.maj > 4 || (v.maj === 4 && v.minor >= 7)) return CLAUDE_EFFORT_LEVELS
    if (v.maj === 4 && v.minor === 6) return CLAUDE_FOUR_EFFORT_LEVELS
    return []
  }
  if (v.fam === 'sonnet') {
    if (v.maj >= 5) return CLAUDE_EFFORT_LEVELS
    if (v.maj === 4 && v.minor === 6) return CLAUDE_FOUR_EFFORT_LEVELS
    return []
  }
  if (v.fam === 'haiku') {
    if (v.maj > 5 || (v.maj === 5 && v.minor >= 5)) return CLAUDE_EFFORT_LEVELS
    return []
  }
  return []
}

function clampClaudeEffort(
  level: string,
  maxEffort: string | undefined,
  actualModel: string,
): { effort: string; capped: boolean } {
  if (!level) return { effort: '', capped: false }
  let cur = level
  let capped = false
  const cleanMax = (maxEffort ?? '').trim().toLowerCase()
  if (cleanMax && cur in CLAUDE_EFFORT_RANK && cleanMax in CLAUDE_EFFORT_RANK) {
    if (CLAUDE_EFFORT_RANK[cur] > CLAUDE_EFFORT_RANK[cleanMax]) {
      cur = cleanMax
      capped = true
    }
  }
  const supported = claudeModelSupportedEffortLevels(actualModel)
  if (supported !== null) {
    if (supported.length === 0) return { effort: '', capped }
    if (!supported.includes(cur)) {
      const curRank = CLAUDE_EFFORT_RANK[cur]
      if (curRank === undefined) return { effort: '', capped }
      let best = ''
      for (const lvl of supported) {
        const r = CLAUDE_EFFORT_RANK[lvl]
        if (r !== undefined && r <= curRank) best = lvl
      }
      cur = best
    }
  }
  return { effort: cur, capped }
}

export function isClaudeDefaultMediumModel(model?: string): boolean {
  const v = parseClaudeModelVersion(model)
  if (!v) return false
  if (v.fam === 'fable') {
    return v.maj > 5 || (v.maj === 5 && v.minor >= 2)
  }
  return v.maj > 5 || (v.maj === 5 && v.minor >= 5)
}

export function claudeModelDefaultEffort(model?: string): 'medium' | 'xhigh' | 'high' {
  if (isClaudeDefaultMediumModel(model)) return 'medium'
  const v = parseClaudeModelVersion(model)
  if (v && v.fam === 'opus' && v.maj === 4 && v.minor === 7) return 'xhigh'
  return 'high'
}

export function parseClaudeAlias(raw?: string): { alias: ClaudeAliasKey; has1m: boolean } | null {
  const m = /^(fable|opus|sonnet|haiku)(\[1m\])?$/i.exec((raw ?? '').trim().toLowerCase())
  return m ? { alias: m[1] as ClaudeAliasKey, has1m: !!m[2] } : null
}

export interface ClaudeAliasResolution {
  actualModel: string
  mappedByEnv: boolean
  envVar?: string
  alias?: ClaudeAliasKey
  unknown?: boolean
}

export function resolveClaudeAliasModel(
  raw: string | undefined,
  aliasModels?: Readonly<Record<string, string>> | null,
  aliasTargets?: Readonly<Record<string, string>> | null,
): ClaudeAliasResolution {
  const s = (raw ?? '').trim()
  const m = CLAUDE_ALIAS_RE.exec(s)
  if (!m) return { actualModel: s, mappedByEnv: false }
  const key = (m[1] || m[2]).toLowerCase()
  const has1m = !!m[3]
  const add1m = (t: string) => (has1m && !t.toLowerCase().endsWith('[1m]') ? `${t}[1m]` : t)

  if (aliasTargets) {
    const target = (aliasTargets[key] ?? '').trim()
    if (!target || target.toLowerCase() === 'unknown') {
      return { actualModel: '', mappedByEnv: false, unknown: true }
    }
    const fam: ClaudeAliasKey | undefined = key === 'best' ? 'opus' : key === 'default' ? undefined : (key as ClaudeAliasKey)
    const mappedByEnv = !!(fam && (aliasModels?.[fam] ?? '').trim())
    return {
      actualModel: add1m(target),
      mappedByEnv,
      envVar: mappedByEnv && fam ? CLAUDE_ALIAS_ENV_VARS[fam] : undefined,
      alias: fam,
    }
  }

  // No host answer yet: only the four plain aliases are known here.
  if (key === 'default' || key === 'best') return { actualModel: s, mappedByEnv: false }
  const ak = key as ClaudeAliasKey
  const envTarget = (aliasModels?.[ak] ?? '').trim()
  if (envTarget) {
    return { actualModel: add1m(envTarget), mappedByEnv: true, envVar: CLAUDE_ALIAS_ENV_VARS[ak], alias: ak }
  }
  return { actualModel: add1m(CLAUDE_BUILTIN_ALIAS_MODELS[ak]), mappedByEnv: false, alias: ak }
}

export function formatClaudeModelDisplay(raw?: string): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  const m = /^claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?(\[1m\])?$/i.exec(s)
  if (m) {
    const fam = m[1][0].toUpperCase() + m[1].slice(1).toLowerCase()
    const ver = m[3] ? `${m[2]}.${m[3]}` : m[2]
    return `${fam} ${ver}${m[4] ? ' (1M)' : ''}`
  }
  return s
}

export interface ClaudeResolvedEffort {
  effort?: string
  origin?: 'host' | 'env' | 'model'
  envVar?: string
}

export function resolveClaudeEffortForModel(
  rawModel: string,
  hostInfo?: LaunchModelInfo | null,
): ClaudeResolvedEffort {
  if (hostInfo?.effort_unset) {
    return {}
  }
  const raw = rawModel.trim()
  const aliasRes = raw
    ? resolveClaudeAliasModel(raw, hostInfo?.alias_models, hostInfo?.alias_targets)
    : { actualModel: '', mappedByEnv: false }
  if (aliasRes.unknown) return {}
  const actual = aliasRes.actualModel

  const finalize = (
    effort: string,
    origin: 'host' | 'env' | 'model',
    envVar?: string,
  ): ClaudeResolvedEffort => {
    const { effort: clamped, capped } = clampClaudeEffort(effort, hostInfo?.max_effort, actual)
    if (!clamped) return {}
    if (capped) return { effort: clamped, origin: 'host' }
    return envVar ? { effort: clamped, origin, envVar } : { effort: clamped, origin }
  }

  if (hostInfo?.effort_env === 'CLAUDE_CODE_EFFORT_LEVEL' && hostInfo.effort) {
    const clean = hostInfo.effort.trim().toLowerCase()
    if (clean === 'auto' || clean === 'unset') return {}
    if (clean && clean !== 'default') {
      return finalize(clean, 'env', 'CLAUDE_CODE_EFFORT_LEVEL')
    }
  }

  if (!raw) return {}

  const modelEfforts = hostInfo?.model_efforts

  const lookup = (key: string): string => {
    if (!modelEfforts || !key) return ''
    const low = key.toLowerCase()
    if (modelEfforts[low]) return modelEfforts[low].trim().toLowerCase()
    for (const [k, v] of Object.entries(modelEfforts)) {
      if (k.toLowerCase() === low && v) return v.trim().toLowerCase()
    }
    return ''
  }

  const strip1m = (v: string): string => (v.toLowerCase().endsWith('[1m]') ? v.slice(0, -4) : v)

  const preKeys = [raw, strip1m(raw)]
  if (aliasRes.alias && !preKeys.some((k) => k.toLowerCase() === aliasRes.alias)) {
    preKeys.push(aliasRes.alias)
  }
  for (const k of preKeys) {
    const eff = lookup(k)
    if (eff && eff !== 'default') return finalize(eff, 'host')
  }
  for (const k of [actual, strip1m(actual)]) {
    const eff = lookup(k)
    if (eff && eff !== 'default') return finalize(eff, 'host')
  }
  const proj = (hostInfo?.project_effort ?? '').trim().toLowerCase()
  if (proj && proj !== 'default') {
    return finalize(proj, 'host')
  }
  const top = (hostInfo?.top_effort ?? '').trim().toLowerCase()
  if (top && top !== 'default' && !isClaudeDefaultMediumModel(actual)) {
    return finalize(top, 'host')
  }
  return finalize(claudeModelDefaultEffort(actual), 'model')
}

export function matchHostConfigModel(
  choices: readonly AgentModelChoice[],
  rawModel?: string,
): { choice: AgentModelChoice; matchedEffort?: string } | null {
  const raw = (rawModel ?? '').trim()
  if (!raw) return null
  const low = raw.toLowerCase()
  if (low === 'default' || low === 'auto') return null

  for (const c of choices) {
    if (c.value.toLowerCase() === low) return { choice: c }
  }
  for (const c of choices) {
    if (!c.efforts) continue
    for (const e of c.efforts) {
      if (e.value && e.value.toLowerCase() === low) {
        return { choice: c, matchedEffort: e.level }
      }
    }
  }
  for (const c of choices) {
    if (c.aliases?.some((a) => a.toLowerCase() === low)) {
      return { choice: c }
    }
  }
  for (const c of choices) {
    if (c.label && c.label.toLowerCase() === low) return { choice: c }
  }
  // Claude full ID matches an alias choice ("sonnet", "opus[1m]", etc.) ONLY
  // when it corresponds to that alias's current built-in target (e.g.
  // "claude-sonnet-5-5" -> "sonnet", never "claude-opus-5" -> "Opus 5.5").
  const want1m = low.endsWith('[1m]')
  const baseLow = want1m ? low.slice(0, -4) : low
  for (const [alias, builtin] of Object.entries(CLAUDE_BUILTIN_ALIAS_MODELS)) {
    if (baseLow === builtin || (baseLow.startsWith(`${builtin}-`) && /^-\d{8}$/.test(baseLow.slice(builtin.length)))) {
      const aliasVal = want1m ? `${alias}[1m]` : alias
      const hit = choices.find((c) => c.value.toLowerCase() === aliasVal)
      if (hit) return { choice: hit }
    }
  }
  return null
}

export type ResolvedEffortOrigin = 'host' | 'env' | 'model' | 'default' | 'recent'

export interface ResolvedEffortState {
  visible: boolean
  disabled: boolean
  disabledReason?: 'unsupported' | 'unmatched_host' | 'needs_model'
  efforts: AgentModelEffort[]
  defaultEffort?: string
  defaultOrigin?: ResolvedEffortOrigin
  defaultEnvVar?: string
  followHostFallback?: boolean
  matchedHost: { choice: AgentModelChoice; matchedEffort?: string } | null
}

export function resolveEffortState(opts: {
  kind: StartableAgentKind
  modelChoice: string
  isCustom: boolean
  cachedModels: readonly AgentModelChoice[]
  hostModelRaw?: string
  hostEffortRaw?: string
  hostLaunchInfo?: LaunchModelInfo | null
  customModelRaw?: string
}): ResolvedEffortState {
  const { kind, modelChoice, isCustom, cachedModels, hostModelRaw, hostEffortRaw, hostLaunchInfo, customModelRaw } = opts
  const effectiveHostModel = (hostLaunchInfo?.model ?? hostModelRaw ?? '').trim()
  const matchedHost = matchHostConfigModel(cachedModels, effectiveHostModel)
  const cleanHostEffort = (hostLaunchInfo?.effort ?? hostEffortRaw ?? '').trim().toLowerCase()
  const validHostEffort = cleanHostEffort && cleanHostEffort !== 'default' ? cleanHostEffort : ''

  if (!agentSupportsEffortPicker(kind)) {
    return { visible: false, disabled: true, efforts: [], matchedHost }
  }

  const mapHostEffortOrigin = (src?: LaunchModelInfo['effort_source']): ResolvedEffortOrigin =>
    src === 'env' || src === 'model' || src === 'default' || src === 'recent' ? src : 'host'

  if (kind === 'claude') {
    const rawTarget = isCustom ? (customModelRaw ?? '').trim() : modelChoice || effectiveHostModel
    const aliasRes = rawTarget
      ? resolveClaudeAliasModel(rawTarget, hostLaunchInfo?.alias_models, hostLaunchInfo?.alias_targets)
      : { actualModel: '', mappedByEnv: false }
    const selected = isCustom
      ? null
      : modelChoice
        ? (aliasRes.mappedByEnv ? matchHostConfigModel(cachedModels, aliasRes.actualModel)?.choice : null) ??
          cachedModels.find((c) => c.value === modelChoice) ??
          null
        : matchedHost?.choice ?? null
    const hostAnswered = !!hostLaunchInfo?.alias_targets
    let effs: AgentModelEffort[]
    if (isCustom || aliasRes.unknown) {
      effs = CLAUDE_EFFORT_LEVELS.map((l) => ({ level: l, value: l }))
    } else if (!hostAnswered && !aliasRes.mappedByEnv && selected && Array.isArray(selected.efforts) && selected.value.toLowerCase() === rawTarget.toLowerCase()) {
      effs = selected.efforts
    } else {
      const known = claudeModelSupportedEffortLevels(aliasRes.actualModel)
      if (known !== null) {
        effs =
          known.length === 0
            ? []
            : selected && Array.isArray(selected.efforts) && selected.efforts.length > 0 && selected.value.toLowerCase() === aliasRes.actualModel.toLowerCase()
              ? selected.efforts
              : known.map((l) => ({ level: l, value: l }))
      } else {
        effs = selected && Array.isArray(selected.efforts) ? selected.efforts : CLAUDE_EFFORT_LEVELS.map((l) => ({ level: l, value: l }))
      }
    }
    if (effs.length === 0) {
      return { visible: true, disabled: true, disabledReason: 'unsupported', efforts: [], matchedHost }
    }
    let resolved: ClaudeResolvedEffort = {}
    if (!aliasRes.unknown && !hostLaunchInfo?.effort_unset) {
      if (!isCustom && !modelChoice && validHostEffort) {
        const { effort: clamped, capped } = clampClaudeEffort(validHostEffort, hostLaunchInfo?.max_effort, aliasRes.actualModel)
        if (clamped) {
          const orig = hostLaunchInfo?.effort_source
            ? mapHostEffortOrigin(hostLaunchInfo.effort_source)
            : hostLaunchInfo?.source === 'env'
              ? 'env'
              : 'host'
          resolved = capped
            ? { effort: clamped, origin: 'host' }
            : {
                effort: clamped,
                origin: orig === 'env' || orig === 'model' ? orig : 'host',
                envVar: orig === 'env' ? hostLaunchInfo?.effort_env || undefined : undefined,
              }
        }
      } else {
        resolved = resolveClaudeEffortForModel(rawTarget, hostLaunchInfo)
      }
    }
    const followHostFallback = !!(aliasRes.unknown || hostLaunchInfo?.effort_unset)
    const fallbackDef = isCustom || followHostFallback ? undefined : selected?.default_effort || undefined
    return {
      visible: true,
      disabled: false,
      efforts: effs,
      defaultEffort: resolved.effort || fallbackDef,
      defaultOrigin: resolved.effort ? resolved.origin : fallbackDef ? 'model' : undefined,
      defaultEnvVar: resolved.envVar,
      followHostFallback: followHostFallback || undefined,
      matchedHost,
    }
  }

  if (isCustom) {
    if (kind === 'codex') {
      return {
        visible: true,
        disabled: false,
        efforts: CODEX_GENERIC_EFFORT_LEVELS.map((l) => ({ level: l, value: l })),
        matchedHost,
      }
    }
    if (kind === 'agy') {
      return {
        visible: true,
        disabled: false,
        efforts: AGY_EFFORT_LEVELS.map((l) => ({ level: l, value: l })),
        matchedHost,
      }
    }
    // Devin: hide effort picker when entering a custom model.
    return { visible: false, disabled: true, efforts: [], matchedHost }
  }

  if (modelChoice !== '') {
    const selected = cachedModels.find((c) => c.value === modelChoice) ?? null
    const effs =
      kind === 'codex'
        ? selected && Array.isArray(selected.efforts)
          ? selected.efforts
          : CODEX_GENERIC_EFFORT_LEVELS.map((l) => ({ level: l, value: l }))
        : kind === 'agy'
          ? selected && Array.isArray(selected.efforts) && selected.efforts.length > 0
            ? selected.efforts
            : AGY_EFFORT_LEVELS.map((l) => ({ level: l, value: l }))
          : selected?.efforts ?? []
    if (effs.length === 0) {
      return { visible: true, disabled: true, disabledReason: 'unsupported', efforts: [], matchedHost }
    }
    return {
      visible: true,
      disabled: false,
      efforts: effs,
      defaultEffort: selected?.default_effort || undefined,
      defaultOrigin: selected?.default_effort ? 'model' : undefined,
      matchedHost,
    }
  }

  // Following host config (modelChoice === '') for Codex / Devin / Antigravity.
  if (kind === 'codex') {
    const codexHostOrigin: ResolvedEffortOrigin | undefined = validHostEffort
      ? mapHostEffortOrigin(hostLaunchInfo?.effort_source)
      : undefined
    if (matchedHost) {
      if (Array.isArray(matchedHost.choice.efforts)) {
        if (matchedHost.choice.efforts.length === 0) {
          return { visible: true, disabled: true, disabledReason: 'unsupported', efforts: [], matchedHost }
        }
        return {
          visible: true,
          disabled: false,
          efforts: matchedHost.choice.efforts,
          defaultEffort: validHostEffort || matchedHost.choice.default_effort || undefined,
          defaultOrigin: validHostEffort ? codexHostOrigin : matchedHost.choice.default_effort ? 'model' : undefined,
          matchedHost,
        }
      }
    }
    return {
      visible: true,
      disabled: false,
      efforts: CODEX_GENERIC_EFFORT_LEVELS.map((l) => ({ level: l, value: l })),
      defaultEffort: validHostEffort || undefined,
      defaultOrigin: codexHostOrigin,
      matchedHost,
    }
  }

  // Antigravity when following host config: prefer matched model's effort list,
  // or fall back to standalone --effort levels so effort can always be chosen.
  if (kind === 'agy') {
    const agyHostOrigin: ResolvedEffortOrigin | undefined = validHostEffort
      ? mapHostEffortOrigin(hostLaunchInfo?.effort_source)
      : undefined
    if (matchedHost && Array.isArray(matchedHost.choice.efforts) && matchedHost.choice.efforts.length > 0) {
      const defEff = validHostEffort || matchedHost.matchedEffort || matchedHost.choice.default_effort || undefined
      const defOrigin: ResolvedEffortOrigin | undefined = validHostEffort
        ? agyHostOrigin
        : matchedHost.matchedEffort
          ? 'host'
          : matchedHost.choice.default_effort
            ? 'model'
            : undefined
      return {
        visible: true,
        disabled: false,
        efforts: matchedHost.choice.efforts,
        defaultEffort: defEff,
        defaultOrigin: defOrigin,
        matchedHost,
      }
    }
    return {
      visible: true,
      disabled: false,
      efforts: AGY_EFFORT_LEVELS.map((l) => ({ level: l, value: l })),
      defaultEffort: validHostEffort || undefined,
      defaultOrigin: agyHostOrigin,
      matchedHost,
    }
  }

  // Devin when following host config: can only change effort if
  // host config's model matches a listed group with effort variants.
  if (matchedHost) {
    const effs = matchedHost.choice.efforts ?? []
    if (effs.length === 0) {
      return { visible: true, disabled: true, disabledReason: 'unsupported', efforts: [], matchedHost }
    }
    const defEff = validHostEffort || matchedHost.matchedEffort || matchedHost.choice.default_effort || undefined
    const defOrigin: ResolvedEffortOrigin | undefined = validHostEffort
      ? mapHostEffortOrigin(hostLaunchInfo?.effort_source)
      : matchedHost.matchedEffort
        ? 'host'
        : matchedHost.choice.default_effort
          ? 'model'
          : undefined
    return {
      visible: true,
      disabled: false,
      efforts: effs,
      defaultEffort: defEff,
      defaultOrigin: defOrigin,
      matchedHost,
    }
  }

  return {
    visible: true,
    disabled: true,
    disabledReason: effectiveHostModel && effectiveHostModel.toLowerCase() !== 'default' && effectiveHostModel.toLowerCase() !== 'auto'
      ? 'unmatched_host'
      : 'needs_model',
    efforts: [],
    matchedHost,
  }
}

export function resolveNewAgentLaunchParams(opts: {
  kind: StartableAgentKind
  modelChoice: string
  customModel: string
  effortChoice: string
  isCustom: boolean
  cachedModels: readonly AgentModelChoice[]
  hostModelRaw?: string
}): { model: string; effort: string } {
  const { kind, modelChoice, customModel, effortChoice, isCustom, cachedModels, hostModelRaw } = opts
  const eff = effortChoice.trim()

  if (!agentSupportsStartupModel(kind)) {
    return { model: '', effort: '' }
  }
  if (kind === 'opencode') {
    return {
      model: isCustom ? customModel.trim() : modelChoice.trim(),
      effort: '',
    }
  }
  if (kind === 'agy') {
    if (isCustom) {
      return { model: customModel.trim(), effort: eff }
    }
    if (modelChoice !== '') {
      const selected = cachedModels.find((c) => c.value === modelChoice) ?? null
      if (eff && selected?.efforts) {
        const hit = selected.efforts.find((e) => e.level === eff)
        if (hit?.value && hit.value !== eff) return { model: hit.value, effort: '' }
      }
      return { model: modelChoice.trim(), effort: eff }
    }
    if (eff) {
      const matched = matchHostConfigModel(cachedModels, hostModelRaw)
      const hit = matched?.choice.efforts?.find((e) => e.level === eff)
      if (hit?.value && hit.value !== eff) return { model: hit.value, effort: '' }
      return { model: '', effort: eff }
    }
    return { model: '', effort: '' }
  }
  if (agentSupportsStandaloneEffort(kind)) {
    return {
      model: isCustom ? customModel.trim() : modelChoice.trim(),
      effort: eff,
    }
  }
  // Devin: effort selects a variant slug passed via --model.
  if (isCustom) {
    return { model: customModel.trim(), effort: '' }
  }
  if (modelChoice !== '') {
    const selected = cachedModels.find((c) => c.value === modelChoice) ?? null
    if (eff && selected?.efforts) {
      const hit = selected.efforts.find((e) => e.level === eff)
      if (hit?.value) return { model: hit.value, effort: '' }
    }
    return { model: modelChoice.trim(), effort: '' }
  }
  if (eff) {
    const matched = matchHostConfigModel(cachedModels, hostModelRaw)
    const hit = matched?.choice.efforts?.find((e) => e.level === eff)
    if (hit?.value) return { model: hit.value, effort: '' }
  }
  return { model: '', effort: '' }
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
  if (kind === 'opencode' || kind === 'agy') {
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
  kind?: StartableAgentKind
  label?: string
  dir?: string
  initialPromptSent?: boolean
  autoSendFirst?: boolean
  originFocusedKey?: string | null
  originOnPhoneList?: boolean
}

export interface NewAgentBrowseTarget {
  sessionId?: string
  hostId?: number
  preferHostApi: boolean
}

// Align directory & worktree browsing 1-to-1 with the actual launch target (P1-1):
// - Launching into an explicitly selected existing session -> use that exact session's API.
// - Creating a new session on a selected host -> use host-scoped /api/hosts/{hostId}/* API
//   (which verifies host config / ConnVersion on the backend), never blindly borrowing an
//   unrelated running session that may still point to a pre-edit IP.
// - Interactive-ask-only hosts without a chosen session fall back to helperSessionId if present.
export function resolveNewAgentBrowseTarget(opts: {
  chosenSessionId?: string | null
  chosenSessionHostId?: number | null
  activeHostId?: number | null
  hostAuth?: string | null
  helperSessionId?: string | null
  helperSessionHostId?: number | null
}): NewAgentBrowseTarget {
  const chosenId = (opts.chosenSessionId ?? '').trim()
  if (chosenId) {
    const hid =
      typeof opts.chosenSessionHostId === 'number' && opts.chosenSessionHostId > 0
        ? opts.chosenSessionHostId
        : typeof opts.activeHostId === 'number' && opts.activeHostId > 0
          ? opts.activeHostId
          : undefined
    return {
      sessionId: chosenId,
      hostId: hid,
      preferHostApi: false,
    }
  }
  const activeHostId = typeof opts.activeHostId === 'number' && opts.activeHostId > 0 ? opts.activeHostId : undefined
  if (activeHostId && opts.hostAuth !== 'ask') {
    return {
      sessionId: undefined,
      hostId: activeHostId,
      preferHostApi: true,
    }
  }
  const helperId = (opts.helperSessionId ?? '').trim() || undefined
  const helperHostId =
    typeof opts.helperSessionHostId === 'number' && opts.helperSessionHostId > 0
      ? opts.helperSessionHostId
      : activeHostId
  return {
    sessionId: helperId,
    hostId: helperHostId,
    preferHostApi: false,
  }
}

export interface ProvisionalSessionRef {
  id: string
  host_id?: number
  persistence?: string
  mux_session?: string
  tmux_session_id?: string
  tmux_socket?: string
  meta?: {
    t?: string
    session_id?: string
    socket_path?: string
  } | null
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
  reqId?: string
  s: S
  pane: string
  key: string
  startedAt?: number
  until: number
  late?: boolean
  openInSplit?: boolean
  hasInitialPrompt?: boolean
  parentKey?: string
  kind?: StartableAgentKind
  label?: string
  dir?: string
  notified?: boolean
  tabClosed?: boolean
}

function tmuxSocketMatch(a: ProvisionalSessionRef, b: ProvisionalSessionRef): boolean {
  if (a.tmux_socket !== undefined || b.tmux_socket !== undefined) {
    if ((a.tmux_socket ?? '') !== (b.tmux_socket ?? '')) return false
  }
  const aPath = a.meta?.t === 'tmux' ? a.meta.socket_path : undefined
  const bPath = b.meta?.t === 'tmux' ? b.meta.socket_path : undefined
  if (aPath && bPath && aPath !== bPath) return false
  return true
}

function tmuxSessionIdOf(s: ProvisionalSessionRef): string {
  return s.tmux_session_id || (s.meta?.t === 'tmux' ? (s.meta.session_id ?? '') : '')
}

// Finds the real list entry corresponding to a newly started agent.
// For tmux launches, `started()` initially keys the provisional entry by
// `tmuxKey(s)` (no pane), while `listAgents()` upgrades the session into an
// agent pane row keyed by `agentKey(s, pane_id)` once the agent is detected.
// Exact Corral session ID match is always preferred before falling back to
// same-host, same-socket tmux identity so same-named sessions on different
// sockets never cross-match.
export function findArrivingEntry<
  S extends ProvisionalSessionRef,
  E extends ProvisionalEntryLike<S>,
>(entries: readonly E[], arriving: ArrivingAgentState<S>): E | undefined {
  if (arriving.s.persistence === 'tmux') {
    const exact = entries.find((e) => !!e.pane && e.key === arriving.key)
    if (exact) return exact
    const wantPane = arriving.pane || ''
    const byId = entries.find((e) => !!e.pane && e.s.id === arriving.s.id && (!wantPane || e.pane === wantPane))
    if (byId) return byId
    const wantTmuxId = tmuxSessionIdOf(arriving.s)
    return entries.find((e) => {
      if (!e.pane || e.s.persistence !== 'tmux' || e.s.host_id !== arriving.s.host_id) return false
      if (wantPane && e.pane !== wantPane) return false
      if (!tmuxSocketMatch(e.s, arriving.s)) return false
      const candTmuxId = tmuxSessionIdOf(e.s)
      if (wantTmuxId && candTmuxId) return candTmuxId === wantTmuxId
      return !!arriving.s.mux_session && e.s.mux_session === arriving.s.mux_session
    })
  }
  return entries.find((e) => e.key === arriving.key)
}

// Decides whether an arriving agent should be auto-focused, or whether the
// user already manually navigated away (to another conversation or back to the
// phone list) and should receive a non-intrusive toast instead.
// When `forStarted` is true, compares current focus against the user's focus
// snapshot captured when the launch/resume/fork request started.
export function shouldAutoFocusArriving(opts: {
  arrivingKey: string
  openInSplit?: boolean
  parentKey?: string
  focusedKey?: string | null
  onPhoneList?: boolean
  originFocusedKey?: string | null
  originOnPhoneList?: boolean
  forStarted?: boolean
}): boolean {
  if (opts.forStarted) {
    if (opts.originOnPhoneList) {
      return !!opts.onPhoneList
    }
    if (opts.onPhoneList) return false
    if (opts.openInSplit) {
      return !!opts.parentKey && opts.focusedKey === opts.parentKey
    }
    return (opts.focusedKey ?? null) === (opts.originFocusedKey ?? null)
  }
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
  arriving:
    | ArrivingAgentState<S>
    | ReadonlyMap<string, ArrivingAgentState<S>>
    | readonly ArrivingAgentState<S>[]
    | null,
): ProvisionalEntryLike<S> | undefined {
  if (picked || !pick || !arriving) return undefined
  const list: readonly ArrivingAgentState<S>[] =
    arriving instanceof Map
      ? [...arriving.values()]
      : Array.isArray(arriving)
        ? arriving
        : [arriving]
  for (const item of list) {
    if (item.openInSplit) continue
    const paneMatches = (pick.pane ?? '') === (item.pane ?? '')
    const sessionMatches = pick.s === item.s.id
    const keyMatches = !!pick.key && pick.key === item.key
    if ((sessionMatches && paneMatches) || keyMatches) {
      return {
        key: item.key,
        s: item.s,
        pane: item.pane || undefined,
      }
    }
  }
  return undefined
}

// --- New-agent uncertain launch reconciliation & duplicate-start protection ---

const DEFINITE_NEW_AGENT_ERROR_CODES = new Set([
  'bad_folder',
  'not_a_folder',
  'file_not_found',
  'file_exists',
  'not_a_file',
  'permission_denied',
  'sftp_unavailable',
  'sftp_timeout',
  'sftp_failed',
  'herdr_unavailable',
  'invalid_model',
  'invalid_effort',
  'read_only_agent',
  'no_session',
  'bad_message',
  'ssh_channels_busy',
  'herdr_busy',
  'start_failed',
  'busy',
  'recent_uncertain',
  'gone',
  'bad_request',
  'not_found',
  'unsupported',
  'not_running',
  'forbidden',
  'unauthorized',
])

// Reports whether an error from POST /api/sessions/{id}/agents leaves the
// launch outcome uncertain (network/frontend timeout, reverse proxy 502/504,
// 502 unknown, 502 uncertain, in_progress, etc.) so the client should reconcile
// via POST /api/sessions/{id}/agents/check using the launch idempotency key.
export function isUncertainNewAgentError(code: string | undefined): boolean {
  if (!code) return true
  return !DEFINITE_NEW_AGENT_ERROR_CODES.has(code)
}

const PRE_PANE_CREATE_STAGES = new Set(['create_workspace', 'split_pane', 'create_worktree'])

// Reports whether a server-reported failure stage occurred before herdr
// returned a pane ID (workspace.create, pane.split, or worktree.create).
export function isPrePaneCreateStage(stage: unknown): boolean {
  return typeof stage === 'string' && PRE_PANE_CREATE_STAGES.has(stage)
}

// Reports whether an uncertain launch error happened before herdr returned a
// pane ID. Without a pane ID, POST /agents/check cannot reconcile the launch,
// so the client skips futile polling, discards the dead idempotency key, and
// offers Retry alongside View agent list instead of a broken Check again button.
export function isPrePaneUnknownNewAgentError(err?: { code?: string; extra?: Record<string, unknown> }): boolean {
  if (!err || err.code !== 'unknown' || !err.extra) return false
  const pane = typeof err.extra.pane === 'string' ? err.extra.pane.trim() : ''
  if (pane) return false
  if (err.extra.pane === '') return true
  if (isPrePaneCreateStage(err.extra.stage)) return true
  return 'workspace' in err.extra
}

// Reports whether the client should preserve the original idempotency key so
// retrying Start/Fork replays or checks the prior attempt. Only uncertain
// outcomes keep the key; definite failures (pre-pane errors like
// herdr_unavailable / sftp_timeout, confirmed start_failed with closed bool,
// gone, or pre-pane unknown errors where no pane ID exists to reconcile)
// discard the key so the next click starts fresh with a new key.
export function shouldPreserveNewAgentKey(err?: { code?: string; extra?: Record<string, unknown> }): boolean {
  if (!err || !err.code) return true
  if (err.code === 'start_failed') {
    return typeof err.extra?.closed !== 'boolean'
  }
  if (isPrePaneUnknownNewAgentError(err)) {
    return false
  }
  return isUncertainNewAgentError(err.code)
}

// Computes the idempotency signature for a new-agent / fork request payload,
// excluding `confirm_duplicate` so that a retry with `confirm_duplicate: true`
// that later fails post-pane (preserving its key) keeps the exact same
// signature when the user clicks normal Start / Fork again.
export function newAgentRequestSig(body: Record<string, unknown>, sessionId?: string): string {
  const { confirm_duplicate: _ignored, ...rest } = body
  const json = JSON.stringify(rest)
  return sessionId !== undefined ? `${sessionId}\n${json}` : json
}

// Builds the POST /api/sessions open payload for a forked tmux session.
// Normal forks omit session_id so opening does not trigger an extra remote
// display-message SSH probe; uncertain/reconciled paths include session_id
// to verify session identity before attaching.
export function buildForkTmuxOpen(
  r: { tmux: string; tmux_session_id?: string; tmux_socket?: string },
  fromCheck = false,
): { kind: 'tmux'; name: string; session_id?: string; tmux_socket?: string } {
  return {
    kind: 'tmux',
    name: r.tmux,
    ...(fromCheck && r.tmux_session_id ? { session_id: r.tmux_session_id } : {}),
    ...(r.tmux_socket !== undefined ? { tmux_socket: r.tmux_socket } : {}),
  }
}

export type CodexForkToastKey = 'fork.notRewound' | 'fork.rewoundAlike' | 'fork.leftInTerminal' | 'fork.notNamed'

// Resolves post-fork warning/info toasts for Codex forks. When a rewind to a
// chosen turn was requested (or the server explicitly returned rewound=false),
// never claim the copy was rewound unless rewound === true.
export function resolveCodexForkToasts(opts: {
  kind: string
  rewindRequested: boolean
  rewindAlike?: boolean
  rewindClear?: boolean
  rewound?: boolean
  rewoundCleared?: boolean
  named?: boolean
}): { key: CodexForkToastKey; error: boolean }[] {
  const notRewound = opts.rewound === false || (opts.rewindRequested && opts.rewound !== true)
  if (notRewound) {
    return [{ key: 'fork.notRewound', error: true }]
  }
  const out: { key: CodexForkToastKey; error: boolean }[] = []
  if (opts.kind === 'codex' && opts.named === false) {
    out.push({ key: 'fork.notNamed', error: true })
  }
  if (opts.rewindRequested) {
    if (opts.rewindAlike) out.push({ key: 'fork.rewoundAlike', error: true })
    else if (!opts.rewindClear || opts.rewoundCleared === false) out.push({ key: 'fork.leftInTerminal', error: false })
  }
  return out
}

export interface UncertainNewAgentRef {
  sessionId: string
  dir: string
  kind: StartableAgentKind
  key: string
  workspace?: string
  pane?: string
  stage?: string
  noPane?: boolean
}

export interface NewAgentCheckResult {
  status: 'found' | 'in_progress' | 'failed' | 'gone' | 'uncertain' | 'not_found'
  workspace?: string
  pane?: string
  tmux?: string
  tmux_session_id?: string
  tmux_socket?: string
  in_session?: boolean
  terminal?: boolean
  prompt_sent?: boolean
  prompt_unknown?: boolean
  prompt?: string
  rewound?: boolean
  rewound_cleared?: boolean
  named?: boolean
  worktree_path?: string
  worktree_branch?: string
  error?: string
  message?: string
  extra?: Record<string, unknown>
}

// Resolves the initial composer draft for a launched or reconciled agent.
// For Devin when prompt_sent === false, strictly prefers the server-returned
// original prompt and never substitutes the current dialog's input on a
// reconciled check (so cross-tab or post-refresh checks never mix prompts).
// When promptUnknown === true, delivery state is uncertain — never re-populate
// a sendable composer draft so the user cannot accidentally duplicate-send.
export function resolveNewAgentDraft(opts: {
  kind: StartableAgentKind
  resume: string
  fork: boolean
  dialogFirst: string
  promptSent?: boolean
  promptUnknown?: boolean
  returnedPrompt?: string
  fromCheck?: boolean
  fromDupCheck?: boolean
}): string {
  if (opts.kind === 'devin') {
    if (opts.promptUnknown) return ''
    if (opts.promptSent !== false) return ''
    if (typeof opts.returnedPrompt === 'string') return opts.returnedPrompt.trim()
    return opts.fromCheck ? '' : opts.dialogFirst.trim()
  }
  if (opts.fromDupCheck) return ''
  return !opts.resume || opts.fork ? opts.dialogFirst.trim() : ''
}

export type ReconcileNewAgentOutcome =
  | { outcome: 'found'; result: NewAgentCheckResult }
  | { outcome: 'gone' }
  | { outcome: 'failed'; error: string; message: string; extra?: Record<string, unknown> }
  | { outcome: 'unknown' }

export async function reconcileUncertainNewAgent(opts: {
  check: () => Promise<NewAgentCheckResult>
  maxAttempts?: number
  delayMs?: number
  sleep?: (ms: number) => Promise<void>
  isAlive?: () => boolean
}): Promise<ReconcileNewAgentOutcome> {
  const maxAttempts = Math.max(1, opts.maxAttempts ?? 4)
  const delayMs = opts.delayMs ?? 1200
  const sleep = opts.sleep ?? ((ms: number) => new Promise((r) => setTimeout(r, ms)))
  const isAlive = opts.isAlive ?? (() => true)

  for (let i = 0; i < maxAttempts; i++) {
    if (!isAlive()) return { outcome: 'unknown' }
    if (i > 0 && delayMs > 0) {
      await sleep(delayMs)
      if (!isAlive()) return { outcome: 'unknown' }
    }
    let res: NewAgentCheckResult
    try {
      res = await opts.check()
    } catch {
      continue
    }
    if (res.status === 'found' && (res.pane || res.tmux)) {
      return { outcome: 'found', result: res }
    }
    if (res.status === 'gone') {
      return { outcome: 'gone' }
    }
    if (res.status === 'failed' && res.error) {
      return { outcome: 'failed', error: res.error, message: res.message ?? '', extra: res.extra }
    }
    if (res.status === 'in_progress' || res.status === 'uncertain') {
      continue
    }
    // status === 'not_found': give herdr one quick retry if we haven't checked twice yet,
    // because pane agent detection can lag briefly behind launch.
    if (i >= 1) {
      return { outcome: 'unknown' }
    }
  }
  return { outcome: 'unknown' }
}

// --- New-agent global shortcut, preflight merge, and model/directory formatting ---

export interface NewAgentKeyEvent {
  key: string
  code?: string
  altKey: boolean
  ctrlKey: boolean
  metaKey: boolean
  shiftKey: boolean
  isComposing?: boolean
  keyCode?: number
  repeat?: boolean
  defaultPrevented?: boolean
}

export interface NewAgentKeyContext {
  modalOpen: boolean
  mac: boolean
  standalone: boolean
  inTextField: boolean
  inTerminal: boolean
  keysFirst: 'terminal' | 'corral' | undefined
}

export type NewAgentKeyDecision =
  | { action: 'ignore' }
  | { action: 'open'; notifyTakenFromTerminal: boolean; shortcutLabel: string }

export function newAgentShortcutLabel(mac: boolean): string {
  return mac ? '⌥N' : 'Alt+N'
}

export const NEW_AGENT_IS_MAC = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)
export const NEW_AGENT_KEY = newAgentShortcutLabel(NEW_AGENT_IS_MAC)

// Decides whether a keydown event opens the New Agent dialog.
// - Default everywhere (Chrome/Edge/Firefox/Safari normal tabs): Alt+N (⌥N on macOS).
//   Matched via physical code `KeyN` so macOS Option dead-key output still matches.
//   Inside a regular non-terminal text input on macOS, ⌥N types the tilde dead key
//   (ñ/ã/õ) and is never hijacked.
// - Extra shortcut in installed standalone PWA windows: ⌘N (macOS) / Ctrl+N (Win/Linux),
//   where browsers allow intercepting the new-window chord.
// - Inside a focused terminal (.xterm): follows Corral's existing terminalHasKeys /
//   takenFromTerminal rule so terminal keys (Alt+N / Ctrl+N) are never swallowed
//   when keysFirst !== 'corral'.
export function decideNewAgentKey(
  e: NewAgentKeyEvent,
  ctx: NewAgentKeyContext,
): NewAgentKeyDecision {
  if (ctx.modalOpen || e.defaultPrevented || e.repeat) return { action: 'ignore' }
  if (e.isComposing || e.keyCode === 229) return { action: 'ignore' }
  const isN = e.code ? e.code === 'KeyN' : e.key.toLowerCase() === 'n'
  if (!isN) return { action: 'ignore' }

  // Default shortcut: Alt+N (⌥N on macOS), excluding Ctrl+Alt (AltGr on Windows).
  if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
    if (ctx.mac && ctx.inTextField && !ctx.inTerminal) return { action: 'ignore' }
    if (ctx.inTerminal && ctx.keysFirst !== 'corral') return { action: 'ignore' }
    return {
      action: 'open',
      notifyTakenFromTerminal: ctx.inTerminal,
      shortcutLabel: newAgentShortcutLabel(ctx.mac),
    }
  }

  // Standalone PWA bonus shortcut: ⌘N on macOS, Ctrl+N on Windows/Linux.
  if (ctx.standalone && !e.altKey && !e.shiftKey) {
    const modMatch = ctx.mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey
    if (modMatch) {
      // On non-Mac, Ctrl+N is bash/readline next-history in a terminal.
      if (!ctx.mac && ctx.inTerminal && ctx.keysFirst !== 'corral') return { action: 'ignore' }
      return {
        action: 'open',
        notifyTakenFromTerminal: !ctx.mac && ctx.inTerminal,
        shortcutLabel: ctx.mac ? '⌘N' : 'Ctrl+N',
      }
    }
  }

  return { action: 'ignore' }
}

export interface LaunchModelInfo {
  model?: string
  effort?: string
  source?: 'config' | 'env' | 'default' | 'recent'
  model_env?: string
  effort_source?: 'config' | 'env' | 'model' | 'default' | 'recent'
  effort_env?: string
  top_effort?: string
  project_effort?: string
  max_effort?: string
  effort_unset?: boolean
  alias_models?: Record<string, string>
  alias_targets?: Record<string, string>
  model_efforts?: Record<string, string>
}

export interface LaunchPreflightLike {
  dir_ok: boolean
  dir_error?: string
  agents?: AgentCapMap
  backend?: string
  backend_ok: boolean
  backend_error?: string
  preflight_failed?: boolean
  checked_at?: number
  agy_acp_available?: boolean
  agy_acp_reason?: string
}

export interface AgentLaunchInfoResponse {
  models?: Record<string, LaunchModelInfo>
  preflight?: LaunchPreflightLike
  inferred_from_config?: boolean
  agy_acp_available?: boolean
  agy_acp_reason?: string
}

export type AgyTransportMode = 'terminal' | 'acp'

export function resolveAgyAcpAvailability(opts: {
  launchInfo?: AgentLaunchInfoResponse | null
  host?: { agy_acp_available?: boolean; agy_acp_reason?: string } | null
}): { available: boolean; reason: string } {
  const li = opts.launchInfo
  if (typeof li?.agy_acp_available === 'boolean') {
    return { available: li.agy_acp_available, reason: li.agy_acp_reason ?? '' }
  }
  const liReason = (li?.agy_acp_reason ?? '').trim()
  if (liReason) {
    return { available: false, reason: liReason }
  }
  if (typeof li?.preflight?.agy_acp_available === 'boolean') {
    return { available: li.preflight.agy_acp_available, reason: li.preflight.agy_acp_reason ?? '' }
  }
  const preReason = (li?.preflight?.agy_acp_reason ?? '').trim()
  if (preReason) {
    return { available: false, reason: preReason }
  }
  if (typeof opts.host?.agy_acp_available === 'boolean') {
    return { available: opts.host.agy_acp_available, reason: opts.host.agy_acp_reason ?? '' }
  }
  const hostReason = (opts.host?.agy_acp_reason ?? '').trim()
  if (hostReason) {
    return { available: false, reason: hostReason }
  }
  return { available: true, reason: '' }
}

export type AgyCorraldSetupActionKind = 'enable' | 'update' | 'consent'

export function agyCorraldSetupActionForReason(reason: string | undefined): AgyCorraldSetupActionKind | null {
  switch ((reason ?? '').trim()) {
    case 'corrald_not_running':
      return 'enable'
    case 'corrald_outdated':
      return 'update'
    case 'corrald_needs_consent':
      return 'consent'
    default:
      return null
  }
}

export function agyCorraldSetupCtaI18nKey(action: AgyCorraldSetupActionKind): string {
  switch (action) {
    case 'enable':
      return 'newAgent.agyAcpCta.enableCorrald'
    case 'update':
      return 'newAgent.agyAcpCta.updateCorrald'
    case 'consent':
      return 'newAgent.agyAcpCta.consentCorrald'
  }
}

export function isHostAcpEntryEligible(host: {
  agy_acp_available?: boolean
  agy_acp_reason?: string
  capabilities?: { agents?: Record<string, string | undefined> } | null
}): boolean {
  if (resolveAgyAcpAvailability({ host }).available) return true
  const agyCap = host.capabilities?.agents?.agy
  if (agyCap === 'missing' || agyCap === 'broken') return false
  return agyCorraldSetupActionForReason(host.agy_acp_reason) !== null
}

export function agyAcpReasonI18nKey(reason: string | undefined): string {
  switch ((reason ?? '').trim()) {
    case 'corrald_not_running':
      return 'newAgent.agyAcpReason.corraldNotRunning'
    case 'corrald_outdated':
      return 'newAgent.agyAcpReason.corraldOutdated'
    case 'corrald_needs_consent':
      return 'newAgent.agyAcpReason.corraldNeedsConsent'
    case 'corrald_admin_disabled':
      return 'corrald.adminDisabled'
    case 'agy_not_installed':
      return 'newAgent.agyAcpReason.agyNotInstalled'
    case 'agy_acp_unsupported':
      return 'newAgent.agyAcpReason.agyAcpUnsupported'
    default:
      return 'newAgent.agyAcpReason.unavailable'
  }
}

// Normalizes a raw /agent-launch-info response in one place: any empty, null,
// or malformed payload (such as HTTP 204 or an empty/invalid 200 body) becomes
// a failed preflight so nothing stays pending and expired 'missing' caps reopen.
export function normalizeLaunchInfoResponse(raw: unknown): AgentLaunchInfoResponse {
  const failed = (): AgentLaunchInfoResponse => ({
    preflight: { dir_ok: true, backend_ok: true, preflight_failed: true },
    inferred_from_config: true,
  })
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return failed()
  }
  const obj = raw as Record<string, unknown>
  const pre = obj.preflight
  if (!pre || typeof pre !== 'object' || Array.isArray(pre)) {
    return failed()
  }
  const preObj = pre as Record<string, unknown>
  const hasKnownField =
    typeof preObj.preflight_failed === 'boolean' ||
    typeof preObj.dir_ok === 'boolean' ||
    typeof preObj.backend_ok === 'boolean' ||
    (preObj.agents !== undefined && preObj.agents !== null && typeof preObj.agents === 'object' && !Array.isArray(preObj.agents))
  if (!hasKnownField) {
    return failed()
  }
  return raw as AgentLaunchInfoResponse
}

// Host capability cache freshness TTL (5 minutes, matching backend hostAgentCapsFreshTTL).
export const HOST_CAP_FRESH_SEC = 300

export function isHostAgentCapsFresh(
  checkedAt?: number | null,
  nowSec = Math.floor(Date.now() / 1000),
): boolean {
  return (
    typeof checkedAt === 'number' &&
    Number.isFinite(checkedAt) &&
    checkedAt > 0 &&
    nowSec - checkedAt <= HOST_CAP_FRESH_SEC
  )
}

// Merges live preflight agent availability onto cached host capabilities for
// NewAgentDialog:
// - If a newer host probe (e.g. clicking Recheck) has a strictly newer
//   checked_at than the cached preflight, the newer probe wins.
// - Otherwise live non-failed preflight results override older host caps, unless
//   that answer repeats a check older than 5 minutes: then it counts as stale too.
// - When host caps are stale (>5m) and a live preflight check is still in flight
//   (`opts.preflightPending`), keep the last known set (stale 'missing' stays
//   hidden) so the dialog does not jump when the live answer confirms it, while
//   still keeping any already-picked or explicitly requested agent (`keepKinds`)
//   selectable as 'unknown'.
// - When no live preflight covers an agent and live preflight failed/timed out
//   or is not running (`!opts.preflightPending`), stale 'missing'/'broken'
//   entries turn into 'unknown' so an expired cache never blocks launch.
export function mergePreflightAgents(
  hostAgents?: AgentCapMap,
  preflight?: LaunchPreflightLike | null,
  hostCapsCheckedAt?: number | null,
  nowSec = Math.floor(Date.now() / 1000),
  opts?: {
    preflightPending?: boolean
    keepKinds?: readonly StartableAgentKind[]
  },
): AgentCapMap | undefined {
  const probeNewerThanPreflight =
    typeof hostCapsCheckedAt === 'number' &&
    hostCapsCheckedAt > 0 &&
    typeof preflight?.checked_at === 'number' &&
    hostCapsCheckedAt > preflight.checked_at
  const preflightStale =
    typeof preflight?.checked_at === 'number' &&
    preflight.checked_at > 0 &&
    !isHostAgentCapsFresh(preflight.checked_at, nowSec)
  if (
    !probeNewerThanPreflight &&
    !preflightStale &&
    preflight &&
    !preflight.preflight_failed &&
    preflight.agents &&
    Object.keys(preflight.agents).length > 0
  ) {
    const out: AgentCapMap = { ...(hostAgents ?? {}) }
    for (const [k, v] of Object.entries(preflight.agents)) {
      if (v === 'installed' || v === 'missing' || v === 'broken' || v === 'unknown') {
        out[k] = v
      }
    }
    return out
  }
  const staleCaps =
    hostCapsCheckedAt !== undefined
      ? !isHostAgentCapsFresh(hostCapsCheckedAt, nowSec)
      : !!preflight?.preflight_failed || preflightStale
  if (staleCaps && hostAgents) {
    if (opts?.preflightPending && !preflight?.preflight_failed) {
      const keep = opts.keepKinds && opts.keepKinds.length > 0 ? opts.keepKinds : null
      if (!keep) return hostAgents
      let changed = false
      const out: AgentCapMap = { ...hostAgents }
      for (const k of keep) {
        if (out[k] === 'missing' || out[k] === 'broken') {
          out[k] = 'unknown'
          changed = true
        }
      }
      return changed ? out : hostAgents
    }
    const out: AgentCapMap = {}
    for (const [k, v] of Object.entries(hostAgents)) {
      out[k] = v === 'missing' || v === 'broken' ? 'unknown' : v
    }
    return out
  }
  return hostAgents
}

export function formatLaunchModelParts(
  model?: string,
  effort?: string,
  formatEffort?: (e: string) => string,
): { model: string; effort: string } | null {
  const m = (model ?? '').trim()
  if (!m || m.toLowerCase() === 'default' || m.toLowerCase() === 'auto') return null
  const eRaw = (effort ?? '').trim().toLowerCase()
  const e = eRaw && eRaw !== 'default' ? (formatEffort ? formatEffort(eRaw) : eRaw) : ''
  return { model: m, effort: e }
}

export function formatLaunchModel(
  model?: string,
  effort?: string,
  formatEffort?: (e: string) => string,
): string {
  const parts = formatLaunchModelParts(model, effort, formatEffort)
  if (!parts) return ''
  return parts.effort ? `${parts.model} · ${parts.effort}` : parts.model
}

export function normalizeLaunchDir(dir: string): string {
  const s = dir.trim()
  if (!s || s === '~' || s === '~/') return '~/'
  if (s === '/') return '/'
  return s.replace(/\/+$/, '') || '/'
}

export function formatShortDir(dir: string): string {
  const s = normalizeLaunchDir(dir).replace(/^\/(?:home|Users)\/[^/]+/, '~')
  if (s === '~' || s === '~/') return '~/'
  return s
}

// Formats a directory under the target host user's home directory as `~/...`
// when the host username is known. Leaves paths outside that user's home
// (and any path when username is unknown) untouched so semantics never shift.
export function formatDisplayDir(dir: string, username?: string | null): string {
  const raw = dir.trim()
  if (!raw) return ''
  if (raw === '~' || raw === '~/') return '~/'
  if (raw.startsWith('~/')) return raw
  const user = (username ?? '').trim()
  if (!user) return raw
  const prefixes = user === 'root' ? ['/root'] : [`/home/${user}`, `/Users/${user}`]
  for (const prefix of prefixes) {
    if (raw === prefix || raw === prefix + '/') return '~/'
    if (raw.startsWith(prefix + '/')) return '~/' + raw.slice(prefix.length + 1)
  }
  return raw
}

// Deduplicates recent/session directory candidates strictly by their normalized
// literal path (never merging `~/x` with `/home/<user>/x`, since `/home/<user>`
// is only a display guess and the host's real $HOME may differ).
export function dedupeHostDirs(dirs: readonly string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const d of dirs) {
    const clean = d.trim()
    if (!clean) continue
    const key = normalizeLaunchDir(clean)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(clean)
  }
  return out
}

// Builds a NewAgentDialog ask targeting the active terminal session when
// Alt+N or the palette's plain "New agent" is invoked from a terminal page.
// Always preserves terminalSessionId when invoked from /t/:id so the dialog can
// wait for /api/sessions if session metadata has not arrived yet.
export function buildTerminalNewAgentAsk(
  sess: { id: string; host_id: number; host_name?: string; persistence?: string } | null | undefined,
  terminalSessionId?: string,
): {
  hostId?: number
  hostName?: string
  sessionId?: string
  terminalSessionId?: string
  lockHost: false
  skipCurrentDir: true
} | undefined {
  const termId = terminalSessionId?.trim() || sess?.id?.trim() || ''
  if (!sess) {
    if (!termId) return undefined
    return { terminalSessionId: termId, lockHost: false, skipCurrentDir: true }
  }
  const isMux = sess.persistence === 'herdr' || sess.persistence === 'tmux'
  const hostId = sess.host_id > 0 ? sess.host_id : undefined
  const hostName = sess.host_name || undefined
  const sessionId = isMux ? sess.id : undefined
  if (!hostId && !sessionId && !termId) return undefined
  return {
    hostId,
    hostName,
    sessionId,
    ...(termId ? { terminalSessionId: termId } : {}),
    lockHost: false,
    skipCurrentDir: true,
  }
}

// --- Historical conversation browser helpers (Resume / History tab) ---

export interface HistorySessionItem {
  id: string
  kind: StartableAgentKind
  dir: string
  repo?: string
  worktree?: string
  modified: number
  title?: string
  first?: string
  last?: string
  snippet?: string
  auto?: boolean
  long_first?: boolean
}

export interface HistoryBodyHit extends HistorySessionItem {
  snippet: string
  hit_role?: 'user' | 'assistant' | ''
  hit_loc?: string
}

export interface HistoryProjectOption {
  path: string
  name: string
  last_modified: number
}

export interface HistoryPreviewMessage {
  role: 'user' | 'assistant'
  text: string
  is_hit?: boolean
  truncated?: boolean
}

export interface HistoryPreviewData {
  id: string
  kind: StartableAgentKind
  title?: string
  dir?: string
  repo?: string
  worktree?: string
  dir_exists: boolean
  modified?: number
  turns?: number
  omitted_turns?: number
  has_gap?: boolean
  tail_only_tools?: boolean
  first?: HistoryPreviewMessage
  tail?: HistoryPreviewMessage[]
  hit_context?: HistoryPreviewMessage[]
  found: boolean
}

export type HistoryTimePreset = 'all' | 'today' | '7d' | '30d' | 'custom'

export function historyRowKey(item: { kind: string; id: string }): string {
  return `${item.kind}:${item.id}`
}

export function canForkHistoryKind(kind: StartableAgentKind): boolean {
  return kind === 'claude' || kind === 'codex'
}

// Formats a local YYYY-MM-DD day key in the user's timezone for stable React grouping.
export function localDayKey(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return 'unknown'
  const d = new Date(ms)
  const y = d.getFullYear()
  const m = String(d.getMonth() + 1).padStart(2, '0')
  const day = String(d.getDate()).padStart(2, '0')
  return `${y}-${m}-${day}`
}

export function computeHistoryTimeBounds(
  preset: HistoryTimePreset,
  customFrom: string,
  customTo: string,
  nowMs = Date.now(),
): { since: number; until: number } {
  if (preset === 'all') return { since: 0, until: 0 }
  const now = new Date(nowMs)
  if (preset === 'today') {
    const start = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
    return { since: start, until: 0 }
  }
  if (preset === '7d') {
    return { since: nowMs - 7 * 86400 * 1000, until: 0 }
  }
  if (preset === '30d') {
    return { since: nowMs - 30 * 86400 * 1000, until: 0 }
  }
  // Custom date range (YYYY-MM-DD in user local timezone).
  // Swap raw YYYY-MM-DD strings BEFORE converting to day start/end so inverted
  // inputs still cover the full inclusive date range rather than 2 milliseconds.
  let fromStr = /^\d{4}-\d{2}-\d{2}$/.test(customFrom) ? customFrom : ''
  let toStr = /^\d{4}-\d{2}-\d{2}$/.test(customTo) ? customTo : ''
  if (fromStr && toStr && fromStr > toStr) {
    const tmp = fromStr
    fromStr = toStr
    toStr = tmp
  }
  let since = 0
  let until = 0
  if (fromStr) {
    const [y, m, d] = fromStr.split('-').map(Number)
    since = new Date(y, m - 1, d, 0, 0, 0, 0).getTime()
  }
  if (toStr) {
    const [y, m, d] = toStr.split('-').map(Number)
    until = new Date(y, m - 1, d, 23, 59, 59, 999).getTime()
  }
  return { since, until }
}

// Formats project display parts so linked worktrees render as "repo / worktree"
// and truncation always preserves the trailing leaf segment.
export function formatHistoryProjectParts(item: { dir: string; repo?: string; worktree?: string }): {
  repoName: string
  worktreeName: string
  fullLabel: string
} {
  const leaf = (p: string) => {
    const clean = p.replace(/\/+$/, '')
    if (!clean) return '/'
    const i = clean.lastIndexOf('/')
    return i >= 0 ? clean.slice(i + 1) : clean
  }
  const repoBase = item.repo ? leaf(item.repo) : leaf(item.dir)
  const wt = (item.worktree ?? '').trim()
  if (wt && wt !== repoBase) {
    return { repoName: repoBase, worktreeName: wt, fullLabel: `${repoBase} / ${wt}` }
  }
  return { repoName: repoBase, worktreeName: '', fullLabel: repoBase }
}

// Splits text into alternating plain/highlighted segments for case-insensitive
// token highlighting without dangerouslySetInnerHTML.
export function splitHighlightSegments(
  text: string,
  query: string,
): { text: string; hit: boolean }[] {
  if (!text) return []
  const tokens = query
    .trim()
    .split(/\s+/)
    .filter((tok) => tok.length > 0)
    .sort((a, b) => b.length - a.length)
  if (tokens.length === 0) return [{ text, hit: false }]
  const escaped = tokens.map((tok) => tok.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
  const rx = new RegExp(`(${escaped.join('|')})`, 'gi')
  const parts = text.split(rx)
  const out: { text: string; hit: boolean }[] = []
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i]
    if (!part) continue
    out.push({ text: part, hit: i % 2 === 1 })
  }
  return out
}

function visualWidthUnits(ch: string): number {
  const cp = ch.codePointAt(0) ?? 0
  return cp > 0xff ? 2 : 1
}

// Centers a single-line snippet around the first matched query token (preferring
// tokens from preferQuery when provided) so the match stays visible before
// single-line ellipsis even on 390px viewports.
export function centerHitSnippet(text: string, query: string, preferQuery?: string, maxLeadUnits = 12): string {
  if (!text || !query.trim()) return text
  let segs = preferQuery?.trim() ? splitHighlightSegments(text, preferQuery) : []
  let hitIdx = segs.findIndex((s) => s.hit)
  if (hitIdx < 0) {
    segs = splitHighlightSegments(text, query)
    hitIdx = segs.findIndex((s) => s.hit)
  }
  if (hitIdx < 0) return text
  let beforeLen = 0
  for (let i = 0; i < hitIdx; i++) beforeLen += segs[i].text.length
  const before = text.slice(0, beforeLen)
  const chars = Array.from(before)
  let totalUnits = 0
  for (const ch of chars) totalUnits += visualWidthUnits(ch)
  if (totalUnits <= maxLeadUnits) return text
  let keepUnits = 0
  let startIdx = chars.length
  for (let i = chars.length - 1; i >= 0; i--) {
    const w = visualWidthUnits(chars[i])
    if (keepUnits + w > maxLeadUnits) break
    keepUnits += w
    startIdx = i
  }
  const lead = chars.slice(startIdx).join('').replace(/^\s+/, '')
  return '…' + lead + text.slice(beforeLen)
}

function uniqueLowerTokens(query: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const tok of query.trim().split(/\s+/)) {
    const low = tok.toLowerCase()
    if (!low || seen.has(low)) continue
    seen.add(low)
    out.push(low)
  }
  return out
}

function countMatchedTokens(text: string, tokens: readonly string[]): number {
  if (!text || tokens.length === 0) return 0
  const low = text.toLowerCase()
  let n = 0
  for (const tok of tokens) {
    if (low.includes(tok)) n++
  }
  return n
}

export interface HistorySearchRowMatch {
  titleText: string
  secondLineText: string
  secondLineIsFirst: boolean
  dirPathSnippet: string
  dirShowProj: boolean
  repoText: string
  worktreeText: string
  matchedIdText: string
}

// Decides what to display on line 1, line 2, and the directory line of a History row:
// - Outside search mode: keeps the default title, last-message preview, and repo/worktree label.
// - In search mode:
//   - Centers long titles around the matched token (leaving near-start matches unchanged).
//   - Body/server snippets reuse centerHitSnippet.
//   - Title hits keep the last message when title already matches every token.
//   - Otherwise picks between (last, first) by: (1) count of matched tokens missing from title,
//     (2) total matched token count, (3) prefer last on tie; centered around the hit and marked
//     with secondLineIsFirst when showing the opening message.
//   - Surfaces centered parent path and/or repo/worktree (keeping both when both match) or
//     conversation ID in the dir row when those fields explain a match.
export function resolveHistorySearchRow(opts: {
  title: string
  first?: string
  last?: string
  dir: string
  repo?: string
  worktree?: string
  id: string
  snippet?: string
  query: string
}): HistorySearchRowMatch {
  const projParts = formatHistoryProjectParts({
    dir: opts.dir,
    repo: opts.repo,
    worktree: opts.worktree,
  })
  const lastCand = opts.last && opts.last !== opts.title ? opts.last : ''
  const firstCand = opts.first && opts.first !== opts.title ? opts.first : ''
  const tokens = uniqueLowerTokens(opts.query)

  if (tokens.length === 0) {
    const fallback = lastCand || firstCand
    return {
      titleText: opts.title,
      secondLineText: opts.snippet || fallback,
      secondLineIsFirst: false,
      dirPathSnippet: '',
      dirShowProj: false,
      repoText: projParts.repoName,
      worktreeText: projParts.worktreeName,
      matchedIdText: '',
    }
  }

  const titleText = centerHitSnippet(opts.title, opts.query)

  let secondLineText = ''
  let secondLineIsFirst = false
  let chosenSourceText = ''

  const titleLowerForLine = (opts.title || '').toLowerCase()
  const missingInTitle = tokens.filter((tok) => !titleLowerForLine.includes(tok))

  if (opts.snippet) {
    secondLineText = centerHitSnippet(opts.snippet, opts.query, missingInTitle.join(' ') || opts.query)
    chosenSourceText = opts.snippet
  } else {
    if (missingInTitle.length === 0) {
      if (lastCand) {
        chosenSourceText = lastCand
        secondLineText = lastCand
        secondLineIsFirst = false
      } else if (firstCand) {
        chosenSourceText = firstCand
        secondLineText = firstCand
        secondLineIsFirst = true
      }
    } else {
      const lastHits = countMatchedTokens(lastCand, tokens)
      const firstHits = countMatchedTokens(firstCand, tokens)
      const lastNewHits = countMatchedTokens(lastCand, missingInTitle)
      const firstNewHits = countMatchedTokens(firstCand, missingInTitle)
      let pickFirst = false
      if (firstNewHits > lastNewHits) {
        pickFirst = true
      } else if (lastNewHits > firstNewHits) {
        pickFirst = false
      } else if (firstHits > lastHits) {
        pickFirst = true
      } else if (lastHits > firstHits) {
        pickFirst = false
      } else {
        pickFirst = !lastCand && !!firstCand
      }
      const chosen = pickFirst ? firstCand : lastCand || firstCand
      secondLineIsFirst = pickFirst ? !!firstCand : !lastCand && !!firstCand
      chosenSourceText = chosen
      const chosenHits = pickFirst ? firstHits : lastCand ? lastHits : firstHits
      if (chosen && chosenHits > 0) {
        const chosenLower = chosen.toLowerCase()
        const preferTokens = missingInTitle.filter((tok) => chosenLower.includes(tok))
        secondLineText = centerHitSnippet(chosen, opts.query, preferTokens.join(' ') || opts.query)
      } else {
        secondLineText = chosen
      }
    }
  }

  const repoHasHit = countMatchedTokens(projParts.repoName, tokens) > 0
  const wtHasHit = countMatchedTokens(projParts.worktreeName, tokens) > 0
  let repoText = centerHitSnippet(projParts.repoName, opts.query)
  let worktreeText = projParts.worktreeName ? centerHitSnippet(projParts.worktreeName, opts.query) : ''

  const projVisibleLower = `${projParts.repoName} ${projParts.worktreeName}`.toLowerCase()
  const dirLower = (opts.dir || '').toLowerCase()
  const repoLower = (opts.repo || '').toLowerCase()
  const dirOnlyTokens = tokens.filter(
    (tok) => !projVisibleLower.includes(tok) && (dirLower.includes(tok) || repoLower.includes(tok)),
  )
  let dirPathSnippet = ''
  let dirShowProj = false
  if (dirOnlyTokens.length > 0) {
    const sourcePath = dirOnlyTokens.some((tok) => dirLower.includes(tok)) ? opts.dir : opts.repo || opts.dir
    dirShowProj = repoHasHit || wtHasHit
    if (dirShowProj) {
      const cleanSrc = sourcePath.replace(/\/+$/, '')
      const slashIdx = cleanSrc.lastIndexOf('/')
      const parentPath = slashIdx > 0 ? cleanSrc.slice(0, slashIdx) : ''
      const parentWithSlash = parentPath ? `${parentPath}/` : ''
      let dirBase = sourcePath
      if (parentPath && dirOnlyTokens.every((tok) => parentPath.toLowerCase().includes(tok))) {
        dirBase = parentPath
      } else if (parentWithSlash && dirOnlyTokens.every((tok) => parentWithSlash.toLowerCase().includes(tok))) {
        dirBase = parentWithSlash
      }
      dirPathSnippet = centerHitSnippet(dirBase, opts.query, dirOnlyTokens.join(' '), 6)
      if (repoHasHit && !wtHasHit) {
        repoText = centerHitSnippet(projParts.repoName, opts.query, undefined, 6)
        worktreeText = ''
      } else if (!repoHasHit && wtHasHit) {
        repoText = ''
        worktreeText = centerHitSnippet(projParts.worktreeName, opts.query, undefined, 6)
      } else {
        repoText = centerHitSnippet(projParts.repoName, opts.query, undefined, 6)
        worktreeText = projParts.worktreeName ? centerHitSnippet(projParts.worktreeName, opts.query, undefined, 6) : ''
      }
    } else {
      dirPathSnippet = centerHitSnippet(sourcePath, opts.query, dirOnlyTokens.join(' '))
    }
  }

  const titleLower = (opts.title || '').toLowerCase()
  const lineLower = chosenSourceText.toLowerCase()
  const wtLower = (opts.worktree || '').toLowerCase()
  const idLower = (opts.id || '').toLowerCase()
  const idOnlyTokens = tokens.filter(
    (tok) =>
      idLower.includes(tok) &&
      !titleLower.includes(tok) &&
      !lineLower.includes(tok) &&
      !dirLower.includes(tok) &&
      !repoLower.includes(tok) &&
      !wtLower.includes(tok),
  )
  const matchedIdText = idOnlyTokens.length > 0 ? centerHitSnippet(opts.id, opts.query, idOnlyTokens.join(' ')) : ''

  return {
    titleText,
    secondLineText,
    secondLineIsFirst,
    dirPathSnippet,
    dirShowProj,
    repoText,
    worktreeText,
    matchedIdText,
  }
}

// Preserves selection by stable key (`kind:id`) across list refreshes; falls back
// to the first item only when autoPickFirst is true (desktop dual-pane).
export function resolveHistorySelection<T extends { kind: string; id: string }>(
  items: readonly T[],
  currentKey: string | null,
  autoPickFirst: boolean,
): T | null {
  if (items.length === 0) return null
  if (currentKey) {
    const hit = items.find((item) => historyRowKey(item) === currentKey)
    if (hit) return hit
  }
  return autoPickFirst ? items[0] : null
}

// Resolves the Enter key action in the History tab:
// - When focus is inside the search input, Enter ONLY triggers search (never
//   launches a conversation, even on repeated Enter presses).
// - Otherwise Enter opens/resumes the focused/selected conversation (or enters
//   preview on narrow screens when in list mode).
export function decideHistoryEnterAction(opts: {
  inSearchInput: boolean
  query: string
  bodySearchDirty: boolean
  hasSelected: boolean
  narrowListMode: boolean
}): 'body_search' | 'open_preview' | 'submit' | 'none' {
  if (opts.inSearchInput) {
    return opts.query.trim().length > 0 ? 'body_search' : 'none'
  }
  if (!opts.hasSelected) return 'none'
  if (opts.narrowListMode) return 'open_preview'
  return 'submit'
}

// Elements that handle Enter natively (links, buttons, disclosure summaries,
// form controls, editable regions, and ARIA interactive widgets). Form-level
// Enter shortcuts must not hijack focus on these elements.
export const INTERACTIVE_ENTER_SELECTOR = [
  'a[href]',
  'area[href]',
  'button',
  'summary',
  'input',
  'textarea',
  'select',
  '[contenteditable]:not([contenteditable="false"])',
  '[role="button"]',
  '[role="link"]',
  '[role="tab"]',
  '[role="menuitem"]',
  '[role="menuitemcheckbox"]',
  '[role="menuitemradio"]',
  '[role="checkbox"]',
  '[role="switch"]',
  '[role="radio"]',
  '[role="combobox"]',
  '[role="option"]',
].join(', ')

export function isInteractiveEnterTarget(
  target: { parentElement?: Element | null; closest?: (sel: string) => Element | null } | null | undefined,
): boolean {
  if (!target) return false
  const el =
    typeof target.closest === 'function'
      ? target
      : target.parentElement && typeof target.parentElement.closest === 'function'
        ? target.parentElement
        : null
  if (!el || typeof el.closest !== 'function') return false
  return Boolean(el.closest(INTERACTIVE_ENTER_SELECTOR))
}

// --- Pure-shell discovered herdr/tmux sessions in NewAgent session selector ---

export const DISCOVERED_SHELL_PREFIX = '__corral_discovered_shell__:'

export interface DiscoveredShellLike {
  host_id: number
  host_name: string
  mux_kind: 'herdr' | 'tmux'
  session_name: string
  session_id?: string
  socket_path?: string
  attached_session_id?: string
}

export interface DiscoveredShellExistingSessionLike {
  id: string
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  mux_session?: string
  tmux_session_id?: string
  tmux_socket?: string
  meta?: { t: 'tmux'; session_id?: string; socket_path?: string } | { t: 'herdr' } | unknown
}

export type DiscoveredShellOpenChoice =
  | { kind: 'herdr'; name: string }
  | { kind: 'tmux'; name: string; session_id?: string; tmux_socket?: string }

const DEFAULT_TMUX_SOCKET_RE = /^\/(?:private\/)?tmp\/tmux-[0-9]+\/default$/

// Normalizes tmux socket paths for equivalence comparisons matching backend
// `isDefaultTmuxSocketPath`: empty string and standard default tmux socket
// paths (/tmp/tmux-<uid>/default or /private/tmp/tmux-<uid>/default) normalize
// to "", while custom socket paths remain strictly isolated.
export function normalizeComparableTmuxSocket(sock?: string | null): string {
  const s = (sock ?? '').trim()
  if (!s || DEFAULT_TMUX_SOCKET_RE.test(s)) return ''
  return s
}

function normalizeHerdrSessionName(name?: string): string {
  const s = (name ?? '').trim()
  return s === '' || s === 'default' ? '' : s
}

export function isDiscoveredShellChoice(v: string): boolean {
  return v.startsWith(DISCOVERED_SHELL_PREFIX)
}

export function discoveredShellOptionValue(sh: DiscoveredShellLike): string {
  const sock = sh.mux_kind === 'tmux' ? normalizeComparableTmuxSocket(sh.socket_path) : (sh.socket_path ?? '')
  const identity =
    sh.mux_kind === 'tmux'
      ? sh.session_id || sh.session_name
      : normalizeHerdrSessionName(sh.session_name)
  return `${DISCOVERED_SHELL_PREFIX}${sh.host_id}|${sh.mux_kind}|${sock}|${identity}`
}

export function buildDiscoveredShellOpenChoice(sh: DiscoveredShellLike): DiscoveredShellOpenChoice {
  if (sh.mux_kind === 'herdr') {
    return { kind: 'herdr', name: normalizeHerdrSessionName(sh.session_name) }
  }
  return {
    kind: 'tmux',
    name: sh.session_name,
    ...(sh.session_id ? { session_id: sh.session_id } : {}),
    ...(sh.socket_path ? { tmux_socket: sh.socket_path } : {}),
  }
}

function existingSessionMatchesDiscoveredShell(
  s: DiscoveredShellExistingSessionLike,
  sh: DiscoveredShellLike,
): boolean {
  if (s.host_id !== sh.host_id || s.persistence !== sh.mux_kind) return false
  if (sh.mux_kind === 'herdr') {
    return normalizeHerdrSessionName(s.mux_session) === normalizeHerdrSessionName(sh.session_name)
  }
  const metaTmux =
    s.meta && typeof s.meta === 'object' && 't' in s.meta && (s.meta as { t?: unknown }).t === 'tmux'
      ? (s.meta as { session_id?: string; socket_path?: string })
      : undefined
  const sSock = normalizeComparableTmuxSocket(metaTmux?.socket_path || s.tmux_socket)
  const shSock = normalizeComparableTmuxSocket(sh.socket_path)
  if (sSock !== shSock) return false
  const sTmuxId = (s.tmux_session_id || metaTmux?.session_id || '').trim()
  const shTmuxId = (sh.session_id || '').trim()
  if (shTmuxId && sTmuxId) return shTmuxId === sTmuxId
  return !!sh.session_name && (s.mux_session ?? '') === sh.session_name
}

export function findExistingSessionForDiscoveredShell<S extends DiscoveredShellExistingSessionLike>(
  sessions: readonly S[],
  shell: DiscoveredShellLike | null | undefined,
): S | undefined {
  if (!shell) return undefined
  return sessions.find((s) => existingSessionMatchesDiscoveredShell(s, shell))
}

export function filterAttachableDiscoveredShells<T extends DiscoveredShellLike>(
  shells: readonly T[],
  existingSessions: readonly DiscoveredShellExistingSessionLike[],
  opts?: { hostLock?: number; eligibleHostIds?: ReadonlySet<number> },
): T[] {
  const seen = new Set<string>()
  const out: T[] = []
  for (const sh of shells) {
    if (!sh || sh.host_id <= 0) continue
    if (sh.mux_kind !== 'herdr' && sh.mux_kind !== 'tmux') continue
    if (sh.attached_session_id) continue
    if (opts?.hostLock && sh.host_id !== opts.hostLock) continue
    if (opts?.eligibleHostIds && opts.eligibleHostIds.size > 0 && !opts.eligibleHostIds.has(sh.host_id)) continue
    if (existingSessions.some((s) => existingSessionMatchesDiscoveredShell(s, sh))) continue
    const val = discoveredShellOptionValue(sh)
    if (seen.has(val)) continue
    seen.add(val)
    out.push(sh)
  }
  return out
}

export function findMatchingDiscoveredShellForName<T extends DiscoveredShellLike>(
  shells: readonly T[],
  opts: { hostId: number; createKind: 'herdr_new' | 'tmux_new'; name: string; listedSocket?: string },
): T | undefined {
  const trimmed = opts.name.trim()
  if (!trimmed || opts.hostId <= 0) return undefined
  const wantKind: 'herdr' | 'tmux' = opts.createKind === 'tmux_new' ? 'tmux' : 'herdr'
  const wantSock = wantKind === 'tmux' ? normalizeComparableTmuxSocket(opts.listedSocket) : ''
  return shells.find((sh) => {
    if (sh.host_id !== opts.hostId || sh.mux_kind !== wantKind) return false
    if (wantKind === 'herdr') {
      return normalizeHerdrSessionName(sh.session_name) === normalizeHerdrSessionName(trimmed)
    }
    if (normalizeComparableTmuxSocket(sh.socket_path) !== wantSock) return false
    return sh.session_name === trimmed
  })
}

// --- Change 08: Cross-host same-name repo path recommendation & startup stages ---

export function extractRepoBasename(dir: string | null | undefined): string {
  const raw = (dir ?? '').trim().replace(/\/+$/, '')
  if (!raw || raw === '~' || raw === '/' || raw === '.') return ''
  const idx = raw.lastIndexOf('/')
  const seg = idx >= 0 ? raw.slice(idx + 1) : raw
  if (!seg || seg === '~' || seg === '.' || seg === '..') return ''
  return seg
}

// Strips common linked-worktree folder suffixes (e.g. "-wt-fix", ".wt-1",
// "_worktree_abc") to yield a canonical secondary match key while never
// conflating unrelated directories.
export function stripWorktreeRepoSuffix(name: string): string {
  const trimmed = name.trim()
  if (!trimmed) return ''
  const stripped = trimmed.replace(/(?:[-._](?:wt|worktree)(?:[-._][A-Za-z0-9._-]+)?)$/i, '')
  return stripped || trimmed
}

function normalizeCrossHostDirKey(dir: string): string {
  const trimmed = dir.trim()
  if (trimmed === '/' || trimmed === '~/' || trimmed === '~') return trimmed
  return trimmed.replace(/\/+$/, '')
}

// Finds candidate directories on a newly switched host whose repo basename
// matches `prevDir` (exact basename first, then canonical worktree-stripped
// basename). Returns `[]` if `targetDefaultDir` already matches `prevDir` so
// we never nag redundantly and never silently overwrite single-host memory.
export function findCrossHostMatchingDirs(
  prevDir: string,
  targetHostDirs: readonly string[],
  targetDefaultDir: string,
  limit = 4,
): string[] {
  const prevBase = extractRepoBasename(prevDir)
  if (!prevBase) return []
  const prevExact = prevBase.toLowerCase()
  const prevCanon = stripWorktreeRepoSuffix(prevBase).toLowerCase()

  const defBase = extractRepoBasename(targetDefaultDir)
  if (defBase) {
    const defExact = defBase.toLowerCase()
    const defCanon = stripWorktreeRepoSuffix(defBase).toLowerCase()
    if (defExact === prevExact || (prevCanon && defCanon === prevCanon)) {
      return []
    }
  }

  const defKey = normalizeCrossHostDirKey(targetDefaultDir)
  const seen = new Set<string>()
  const exactMatches: string[] = []
  const canonRootMatches: string[] = []
  const canonWtMatches: string[] = []

  for (const cand of targetHostDirs) {
    const trimmed = cand.trim()
    if (!trimmed) continue
    const normKey = normalizeCrossHostDirKey(trimmed)
    if (!normKey || normKey === defKey || seen.has(normKey)) continue
    const candBase = extractRepoBasename(trimmed)
    if (!candBase) continue
    const candExact = candBase.toLowerCase()
    const candCanon = stripWorktreeRepoSuffix(candBase).toLowerCase()
    if (candExact === prevExact) {
      seen.add(normKey)
      exactMatches.push(trimmed)
    } else if (prevCanon && candExact === prevCanon) {
      seen.add(normKey)
      canonRootMatches.push(trimmed)
    } else if (prevCanon && candCanon === prevCanon) {
      seen.add(normKey)
      canonWtMatches.push(trimmed)
    }
  }

  return [...exactMatches, ...canonRootMatches, ...canonWtMatches].slice(0, Math.max(1, limit))
}

// Resolves a quiet target-path hint for each host option inside the host/session
// selector using strictly local cached directories (zero extra SSH calls).
export function resolveHostOptionDirHint(
  currentDir: string,
  hostDirs: readonly string[],
  hostDefaultDir: string,
): { path: string; matched: boolean } {
  const curBase = extractRepoBasename(currentDir)
  if (curBase) {
    const curExact = curBase.toLowerCase()
    const curCanon = stripWorktreeRepoSuffix(curBase).toLowerCase()
    let canonRootHit = ''
    let canonWtHit = ''
    for (const d of hostDirs) {
      const trimmed = d.trim()
      if (!trimmed) continue
      const b = extractRepoBasename(trimmed)
      if (!b) continue
      const be = b.toLowerCase()
      if (be === curExact) return { path: trimmed, matched: true }
      if (!canonRootHit && curCanon && be === curCanon) {
        canonRootHit = trimmed
      } else if (!canonWtHit && curCanon && stripWorktreeRepoSuffix(b).toLowerCase() === curCanon) {
        canonWtHit = trimmed
      }
    }
    if (canonRootHit) return { path: canonRootHit, matched: true }
    if (canonWtHit) return { path: canonWtHit, matched: true }
  }
  const def = hostDefaultDir.trim()
  return { path: def || '~/', matched: false }
}

export type NewAgentLaunchPhase = 'idle' | 'preflight' | 'worktree' | 'launch'

export type NewAgentStageLabelKey =
  | 'newAgent.stage.checkDir'
  | 'newAgent.stage.createWorktree'
  | 'newAgent.stage.startProcess'
  | 'newAgent.stage.checkingResult'

export interface NewAgentLaunchStageItem {
  id: 'preflight' | 'worktree' | 'launch'
  labelKey: NewAgentStageLabelKey
  state: 'done' | 'active' | 'pending'
}

// Derives the honest multi-stage progress steps while launching an agent.
// Stage 2 ("createWorktree") is shown ONLY when `worktree === true`.
// When `checkingUncertain === true`, the final stage accurately switches to
// "checkingResult" without falsely claiming delivery.
export function resolveNewAgentLaunchStages(opts: {
  busy: boolean
  waitingPreflight?: boolean
  checkingUncertain?: boolean
  worktree: boolean
  phase: NewAgentLaunchPhase
}): NewAgentLaunchStageItem[] {
  if (!opts.busy && !opts.waitingPreflight && !opts.checkingUncertain) {
    return []
  }
  const activePhase: 'preflight' | 'worktree' | 'launch' = opts.checkingUncertain
    ? 'launch'
    : opts.waitingPreflight || opts.phase === 'preflight'
      ? 'preflight'
      : opts.phase === 'worktree' && opts.worktree
        ? 'worktree'
        : 'launch'

  const stages: NewAgentLaunchStageItem[] = [
    {
      id: 'preflight',
      labelKey: 'newAgent.stage.checkDir',
      state: activePhase === 'preflight' ? 'active' : 'done',
    },
  ]
  if (opts.worktree) {
    stages.push({
      id: 'worktree',
      labelKey: 'newAgent.stage.createWorktree',
      state:
        activePhase === 'preflight'
          ? 'pending'
          : activePhase === 'worktree'
            ? 'active'
            : 'done',
    })
  }
  stages.push({
    id: 'launch',
    labelKey: opts.checkingUncertain ? 'newAgent.stage.checkingResult' : 'newAgent.stage.startProcess',
    state: activePhase === 'launch' ? 'active' : 'pending',
  })
  return stages
}

// Returns true only when the model's vendor mark is visually identical to the
// harness brand mark (Claude Code + Claude family, Devin + Devin family), so
// the closed split-chamber trigger avoids showing two identical logos side by side.
export function isSameGlyphAsHarness(
  kind: StartableAgentKind | null | undefined,
  family: string | null | undefined,
): boolean {
  if (!kind || !family) return false
  return (kind === 'claude' && family === 'claude') || (kind === 'devin' && family === 'devin')
}

// Decides whether the right chamber of the closed Harness + Model split-chamber
// pill should render a ModelGlyph beside the model name. Only returns true when
// a known model vendor family is resolved AND it differs from the harness mark.
export function shouldShowDualModelGlyph(
  kind: StartableAgentKind | null | undefined,
  family: string | null | undefined,
): boolean {
  if (!kind || !family) return false
  return !isSameGlyphAsHarness(kind, family)
}



