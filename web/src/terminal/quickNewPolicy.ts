// Pure policy helpers for the Quick-New overlay (Alma Batch 3):
// - Browser-safe default shortcut (Alt+N / ⌥N) + standalone PWA Ctrl+N / ⌘N
// - Per-user recent (host, dir) combination history (only user-launched)
// - Stable-ID item list, keyboard navigation, model/effort formatting, and
//   official CLI install commands.
//
// Kept free of React/DOM imports so Node test scripts can import it directly.

import type { AgentCapMap, KeyValueStore, StartableAgentKind } from './newAgentPolicy'

export type QuickNewItemId = StartableAgentKind | 'terminal'

export const QUICK_NEW_AGENT_ORDER: readonly StartableAgentKind[] = [
  'claude',
  'codex',
  'devin',
  'opencode',
  'agy',
]

export const QUICK_NEW_ALL_ITEMS: readonly QuickNewItemId[] = [
  ...QUICK_NEW_AGENT_ORDER,
  'terminal',
]

// Official server-side CLI installation commands (verified from official docs).
// Corral never installs CLIs automatically; these are shown read-only for the
// user to copy and run on the target host if desired.
export const QUICK_NEW_INSTALL_CMDS: Record<StartableAgentKind, string> = {
  claude: 'npm install -g @anthropic-ai/claude-code',
  codex: 'npm install -g @openai/codex',
  devin: 'curl -fsSL https://cli.devin.ai/install.sh | bash',
  opencode: 'curl -fsSL https://opencode.ai/install | bash',
  agy: 'curl -fsSL https://antigravity.google/cli/install.sh | bash',
}

export interface QuickNewKeyEvent {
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

export interface QuickNewKeyContext {
  modalOpen: boolean
  mac: boolean
  standalone: boolean
  inTextField: boolean
  inTerminal: boolean
  keysFirst: 'terminal' | 'corral' | undefined
}

export type QuickNewKeyDecision =
  | { action: 'ignore' }
  | { action: 'open'; notifyTakenFromTerminal: boolean; shortcutLabel: string }

export function quickNewShortcutLabel(mac: boolean): string {
  return mac ? '⌥N' : 'Alt+N'
}

export function quickNewAriaKeyshortcuts(): string {
  return 'Alt+N'
}

// Decides whether a keydown event opens the Quick-New overlay.
// - Default everywhere (Chrome/Edge/Firefox/Safari normal tabs): Alt+N (⌥N on macOS).
//   Matched via physical code `KeyN` so macOS Option dead-key output still matches.
//   Inside a regular non-terminal text input on macOS, ⌥N types the tilde dead key
//   (ñ/ã/õ) and is never hijacked.
// - Extra shortcut in installed standalone PWA windows: ⌘N (macOS) / Ctrl+N (Win/Linux),
//   where browsers allow intercepting the new-window chord.
// - Inside a focused terminal (.xterm): follows Corral's existing terminalHasKeys /
//   takenFromTerminal rule so terminal keys (Alt+N / Ctrl+N) are never swallowed
//   when keysFirst !== 'corral'.
export function decideQuickNewKey(
  e: QuickNewKeyEvent,
  ctx: QuickNewKeyContext,
): QuickNewKeyDecision {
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
      shortcutLabel: quickNewShortcutLabel(ctx.mac),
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

// --- Recent (host, dir) combinations (per-user via storage.ts) ---

export const QUICK_NEW_RECENT_TARGETS_KEY = 'corral.quickNewTargets.v1'
const RECENT_DIRS_BY_HOST_COMPAT_KEY = 'corral.newAgentDirsByHost'
const MAX_RECENT_TARGETS = 16

export interface StoredQuickNewTarget {
  hostId: number
  hostName: string
  dir: string
  usedAt: number
}

export interface QuickNewTarget {
  key: string
  hostId: number
  hostName: string
  dir: string
  sessionId?: string
}

export function normalizeQuickNewDir(dir: string): string {
  const s = dir.trim()
  if (!s || s === '~' || s === '~/') return '~/'
  if (s === '/') return '/'
  return s.replace(/\/+$/, '') || '/'
}

export function quickNewTargetKey(hostId: number, dir: string): string {
  return `${hostId}\u0000${normalizeQuickNewDir(dir)}`
}

export function parseStoredQuickNewTargets(raw: string | null): StoredQuickNewTarget[] {
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const seen = new Set<string>()
    const out: StoredQuickNewTarget[] = []
    for (const item of parsed) {
      if (!item || typeof item !== 'object') continue
      const hostId = Number((item as { hostId?: unknown }).hostId)
      const hostName = typeof (item as { hostName?: unknown }).hostName === 'string'
        ? (item as { hostName: string }).hostName.trim()
        : ''
      const dirRaw = typeof (item as { dir?: unknown }).dir === 'string'
        ? (item as { dir: string }).dir.trim()
        : ''
      const usedAt = Number((item as { usedAt?: unknown }).usedAt) || 0
      if (!Number.isFinite(hostId) || hostId <= 0 || !dirRaw) continue
      const dir = normalizeQuickNewDir(dirRaw)
      const k = quickNewTargetKey(hostId, dir)
      if (seen.has(k)) continue
      seen.add(k)
      out.push({ hostId, hostName, dir, usedAt })
      if (out.length >= MAX_RECENT_TARGETS) break
    }
    return out
  } catch {
    return []
  }
}

export function readRecentQuickNewTargets(store: KeyValueStore): StoredQuickNewTarget[] {
  return parseStoredQuickNewTargets(store.get(QUICK_NEW_RECENT_TARGETS_KEY))
}

// Records a user-initiated launch target at the front of the per-user MRU list.
export function recordQuickNewTarget(
  store: KeyValueStore,
  target: { hostId: number; hostName: string; dir: string },
  now = Date.now(),
): void {
  if (!target.hostId || target.hostId <= 0 || !target.dir.trim()) return
  const dir = normalizeQuickNewDir(target.dir)
  const k = quickNewTargetKey(target.hostId, dir)
  try {
    const prev = readRecentQuickNewTargets(store)
    const next: StoredQuickNewTarget[] = [
      { hostId: target.hostId, hostName: target.hostName.trim(), dir, usedAt: now },
      ...prev.filter((x) => quickNewTargetKey(x.hostId, x.dir) !== k),
    ].slice(0, MAX_RECENT_TARGETS)
    store.set(QUICK_NEW_RECENT_TARGETS_KEY, JSON.stringify(next))
  } catch {
    // ignore storage quota errors
  }
}

function readCompatDirsByHost(store: KeyValueStore): Record<string, string[]> {
  try {
    const parsed = JSON.parse(store.get(RECENT_DIRS_BY_HOST_COMPAT_KEY) ?? '{}')
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: Record<string, string[]> = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (!Array.isArray(v)) continue
      const dirs = v.filter((x): x is string => typeof x === 'string' && x.trim().length > 0)
      if (dirs.length) out[k] = dirs
    }
    return out
  } catch {
    return {}
  }
}

export interface QuickNewHostLike {
  id: number
  name: string
}

export interface QuickNewSessionLike {
  id: string
  host_id: number
  host_name: string
  state?: string
  persistence?: string
  meta?: { t?: string; lost?: boolean } | null
}

// Builds the ordered, deduplicated list of (host, dir) combinations for the
// Quick-New header switcher (←/→):
// 1. Explicit preferredHostId (e.g. "New agent on Host B") if provided.
// 2. Current active session's (host, dir) so pressing Alt+N defaults to where
//    the user is working right now.
// 3. User's previously launched (host, dir) combinations (plus legacy
//    per-host recent dirs on upgrade).
// 4. Any remaining known hosts (defaulting to ~/) so users can switch hosts
//    even before their first launch.
export function buildQuickNewTargets(opts: {
  current?: { hostId: number; hostName?: string; dir?: string; sessionId?: string } | null
  preferredHostId?: number
  preferredHostName?: string
  hosts: readonly QuickNewHostLike[]
  sessions: readonly QuickNewSessionLike[]
  store: KeyValueStore
}): QuickNewTarget[] {
  const hostNameById = new Map<number, string>()
  for (const h of opts.hosts) hostNameById.set(h.id, h.name)
  for (const s of opts.sessions) {
    if (s.host_id > 0 && !hostNameById.has(s.host_id)) hostNameById.set(s.host_id, s.host_name)
  }
  const isAgentCapableSession = (s: QuickNewSessionLike): boolean =>
    (!s.state || s.state === 'running') &&
    ((s.persistence === 'herdr' && s.meta?.t === 'herdr' && !s.meta.lost) || s.persistence === 'tmux')
  const bestSessionForHost = (hostId: number, preferSid?: string): string | undefined => {
    if (preferSid) {
      const exact = opts.sessions.find((s) => s.id === preferSid && s.host_id === hostId)
      if (exact && isAgentCapableSession(exact)) return exact.id
    }
    const herdr = opts.sessions.find(
      (s) => s.host_id === hostId && (!s.state || s.state === 'running') && s.persistence === 'herdr' && s.meta?.t === 'herdr' && !s.meta.lost,
    )
    if (herdr) return herdr.id
    const tmux = opts.sessions.find(
      (s) => s.host_id === hostId && (!s.state || s.state === 'running') && s.persistence === 'tmux',
    )
    if (tmux) return tmux.id
    return undefined
  }

  const out: QuickNewTarget[] = []
  const seen = new Set<string>()
  const add = (hostId: number, fallbackName: string, dirRaw: string, preferSid?: string) => {
    if (!hostId || hostId <= 0) return
    const name = hostNameById.get(hostId) || fallbackName || `#${hostId}`
    const dir = normalizeQuickNewDir(dirRaw || '~/')
    const key = quickNewTargetKey(hostId, dir)
    if (seen.has(key)) return
    seen.add(key)
    out.push({
      key,
      hostId,
      hostName: name,
      dir,
      sessionId: bestSessionForHost(hostId, preferSid),
    })
  }

  const recent = readRecentQuickNewTargets(opts.store)
  const compatDirs = readCompatDirsByHost(opts.store)

  if (opts.preferredHostId && opts.preferredHostId > 0) {
    const fromCurrent =
      opts.current?.hostId === opts.preferredHostId && opts.current.dir ? opts.current.dir : ''
    const fromRecent = recent.find((x) => x.hostId === opts.preferredHostId)?.dir ?? ''
    const fromCompat = compatDirs[String(opts.preferredHostId)]?.[0] ?? ''
    add(
      opts.preferredHostId,
      opts.preferredHostName ?? '',
      fromCurrent || fromRecent || fromCompat || '~/',
      opts.current?.hostId === opts.preferredHostId ? opts.current.sessionId : undefined,
    )
  }

  if (opts.current && opts.current.hostId > 0) {
    const dir =
      opts.current.dir ||
      recent.find((x) => x.hostId === opts.current!.hostId)?.dir ||
      compatDirs[String(opts.current.hostId)]?.[0] ||
      '~/'
    add(opts.current.hostId, opts.current.hostName ?? '', dir, opts.current.sessionId)
  }

  for (const r of recent) {
    if (opts.hosts.length > 0 && !hostNameById.has(r.hostId)) continue
    add(r.hostId, r.hostName, r.dir)
  }

  // Upgrade compatibility: seed from legacy per-host recent dirs if not already added.
  for (const [hidStr, dirs] of Object.entries(compatDirs)) {
    const hid = Number(hidStr)
    if (!Number.isFinite(hid) || hid <= 0 || !hostNameById.has(hid)) continue
    for (const d of dirs.slice(0, 3)) {
      add(hid, '', d)
    }
  }

  // Ensure every known host appears at least once so users can cycle across hosts.
  for (const h of opts.hosts) {
    if (out.some((x) => x.hostId === h.id)) continue
    add(h.id, h.name, '~/')
  }
  for (const s of opts.sessions) {
    if (s.host_id <= 0 || out.some((x) => x.hostId === s.host_id)) continue
    add(s.host_id, s.host_name, '~/', s.id)
  }

  return out
}

export function stepQuickNewTarget(
  targets: readonly QuickNewTarget[],
  currentKey: string,
  delta: -1 | 1,
): QuickNewTarget | null {
  if (targets.length === 0) return null
  const idx = targets.findIndex((t) => t.key === currentKey)
  if (idx < 0) return targets[0]
  return targets[(idx + delta + targets.length) % targets.length]
}

// --- Item rows, model formatting, and stable-ID selection ---

export interface QuickNewModelInfo {
  model?: string
  effort?: string
  source?: 'config' | 'env'
}

export interface QuickNewItemRow {
  id: QuickNewItemId
  digit: number
  isAgent: boolean
  installed: boolean
  unchecked: boolean
  model?: string
  effort?: string
  modelSource?: 'config' | 'env'
  installCmd?: string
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

export function buildQuickNewItems(opts: {
  hostAgents?: AgentCapMap
  hostCapsCheckedAt?: number | null
  preflightAgents?: AgentCapMap
  preflightFailed?: boolean
  nowSec?: number
  models?: Partial<Record<string, QuickNewModelInfo>> | null
}): QuickNewItemRow[] {
  const hostCapsUsable =
    opts.hostCapsCheckedAt !== undefined
      ? isHostAgentCapsFresh(opts.hostCapsCheckedAt, opts.nowSec)
      : !opts.preflightFailed
  const merged = (kind: StartableAgentKind): 'installed' | 'missing' | 'broken' | 'unknown' | undefined => {
    const pre = opts.preflightAgents?.[kind]
    if (pre === 'installed' || pre === 'missing' || pre === 'broken') return pre
    const hc = opts.hostAgents?.[kind]
    if (!hostCapsUsable && (hc === 'missing' || hc === 'broken')) return 'unknown'
    if (hc === 'installed' || hc === 'missing' || hc === 'broken') return hc
    return pre ?? hc
  }

  const anyKnown = QUICK_NEW_AGENT_ORDER.some((k) => {
    const st = merged(k)
    return st === 'installed' || st === 'missing' || st === 'broken'
  })

  const rows: QuickNewItemRow[] = QUICK_NEW_AGENT_ORDER.map((kind, idx) => {
    const st = merged(kind)
    const missing = st === 'missing' || st === 'broken'
    const unchecked = anyKnown && st !== 'installed' && !missing
    const mInfo = opts.models?.[kind]
    return {
      id: kind,
      digit: idx + 1,
      isAgent: true,
      installed: !missing,
      unchecked,
      model: !missing ? mInfo?.model : undefined,
      effort: !missing ? mInfo?.effort : undefined,
      modelSource: !missing ? mInfo?.source : undefined,
      installCmd: QUICK_NEW_INSTALL_CMDS[kind],
    }
  })

  rows.push({
    id: 'terminal',
    digit: rows.length + 1,
    isAgent: false,
    installed: true,
    unchecked: false,
  })
  return rows
}

export function pickInitialQuickNewItem(
  items: readonly QuickNewItemRow[],
  lastKindForHost?: StartableAgentKind | null,
): QuickNewItemId {
  if (lastKindForHost) {
    const hit = items.find((x) => x.id === lastKindForHost && x.installed)
    if (hit) return hit.id
  }
  const firstInstalled = items.find((x) => x.installed)
  return firstInstalled?.id ?? items[0]?.id ?? 'terminal'
}

export function stepQuickNewItem(
  items: readonly QuickNewItemRow[],
  currentId: QuickNewItemId,
  delta: -1 | 1,
): QuickNewItemId {
  if (items.length === 0) return currentId
  const idx = items.findIndex((x) => x.id === currentId)
  if (idx < 0) return items[0].id
  return items[(idx + delta + items.length) % items.length].id
}

export function formatQuickNewModel(
  model?: string,
  effort?: string,
  formatEffort?: (e: string) => string,
): string {
  const m = (model ?? '').trim()
  if (!m || m.toLowerCase() === 'default' || m.toLowerCase() === 'auto') return ''
  const eRaw = (effort ?? '').trim().toLowerCase()
  const e = eRaw && eRaw !== 'default' ? (formatEffort ? formatEffort(eRaw) : eRaw) : ''
  return e ? `${m} · ${e}` : m
}

export function formatShortQuickDir(dir: string): string {
  const s = normalizeQuickNewDir(dir).replace(/^\/(?:home|Users)\/[^/]+/, '~')
  if (s === '~' || s === '~/') return '~/'
  return s
}

export interface QuickNewPreflightLike {
  dir_ok: boolean
  dir_error?: string
  agents?: AgentCapMap
  backend_ok: boolean
  backend_error?: string
  preflight_failed?: boolean
  checked_at?: number
}

// Merges live preflight agent availability onto cached host capabilities for
// the full NewAgentDialog:
// - If a newer host probe (e.g. clicking Recheck) has a strictly newer
//   checked_at than the cached preflight, the newer probe wins.
// - Otherwise live non-failed preflight results override older host caps.
// - When no live preflight covers an agent and host caps are stale (>5m),
//   cached 'missing'/'broken' entries are cleared so an expired cache never
//   blocks launch.
export function mergePreflightAgents(
  hostAgents?: AgentCapMap,
  preflight?: QuickNewPreflightLike | null,
  hostCapsCheckedAt?: number | null,
  nowSec = Math.floor(Date.now() / 1000),
): AgentCapMap | undefined {
  const probeNewerThanPreflight =
    typeof hostCapsCheckedAt === 'number' &&
    hostCapsCheckedAt > 0 &&
    typeof preflight?.checked_at === 'number' &&
    hostCapsCheckedAt > preflight.checked_at
  if (
    !probeNewerThanPreflight &&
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
      : !!preflight?.preflight_failed
  if (staleCaps && hostAgents) {
    const out: AgentCapMap = {}
    for (const [k, v] of Object.entries(hostAgents)) {
      out[k] = v === 'missing' || v === 'broken' ? 'unknown' : v
    }
    return out
  }
  return hostAgents
}

// Plans how to open Terminal from Quick-New when no mux session is currently
// running on the target host:
// - If the host supports herdr/tmux, create a mux session first so the target
//   working directory is honored instead of silently dropping it.
// - Otherwise (plain-shell-only host), open a plain SSH shell and record '~/'
//   in MRU rather than falsely recording an ignored non-home directory.
export function resolveTerminalNoMuxPlan(opts: {
  dir: string
  hasMuxOption: boolean
}): { mode: 'create_mux' | 'plain_shell'; recordDir: string } {
  if (opts.hasMuxOption) {
    return { mode: 'create_mux', recordDir: normalizeQuickNewDir(opts.dir) }
  }
  return { mode: 'plain_shell', recordDir: '~/' }
}

// True when preflight ran cleanly and reported that the target directory does
// not exist, is not a directory, is inaccessible, or has an invalid format.
export function isQuickNewDirBlocked(preflight?: QuickNewPreflightLike | null): boolean {
  return !!(preflight && !preflight.preflight_failed && !preflight.dir_ok)
}

// True when an installed row (agent or terminal) cannot be launched due to a
// confirmed preflight problem (missing/bad directory, or unavailable backend
// for agents) or a backend missing-dir launch failure on the current target.
export function isQuickNewRowBlocked(
  item: Pick<QuickNewItemRow, 'id' | 'isAgent' | 'installed'>,
  preflight?: QuickNewPreflightLike | null,
  backendDirBlocked?: boolean,
): boolean {
  if (!item.installed && item.isAgent) return false
  if (backendDirBlocked || isQuickNewDirBlocked(preflight)) return true
  if (preflight && !preflight.preflight_failed && !preflight.backend_ok && item.id !== 'terminal') {
    return true
  }
  return false
}

export type LaunchDirErrorKind = 'not_found' | 'not_dir' | 'not_accessible' | 'bad_format'

// Maps backend launch errors (400 bad_folder, 404 not_found, 403 permission_denied,
// or 422 start_failed with a missing-directory message) to a specific directory
// error kind so the UI explains the cause clearly instead of generic "Could not start".
export function classifyLaunchDirError(err?: {
  code?: string
  message?: string
  extra?: Record<string, unknown>
} | null): LaunchDirErrorKind | null {
  if (!err) return null
  const code = err.code ?? ''
  const msg = err.message ?? ''
  const reason = typeof err.extra?.reason === 'string' ? err.extra.reason : ''
  if (code === 'bad_folder') {
    if (reason === 'format' || /full path|under ~\//i.test(msg)) return 'bad_format'
    if (reason === 'not_dir' || /not a directory/i.test(msg)) return 'not_dir'
    return 'not_found'
  }
  if (code === 'not_found' && /folder|dir|path|file/i.test(msg)) return 'not_found'
  if (code === 'permission_denied' && /folder|dir|path/i.test(msg)) return 'not_accessible'
  if (code === 'start_failed') {
    if (/not a directory/i.test(msg)) return 'not_dir'
    if (/(?:no such file|no such folder|does not exist|chdir.*(?:no such|not found))/i.test(msg)) return 'not_found'
    if (/(?:permission denied|cannot access|not accessible).*(?:dir|folder|chdir|cd\b)/i.test(msg)) return 'not_accessible'
  }
  return null
}
