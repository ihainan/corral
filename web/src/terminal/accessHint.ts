// Pure logic for access-mode hints and empty states (access1):
// - Plain-terminal top banner visibility and per-host dismissal memory
//   (backed by browser storage with an in-memory fallback when storage fails)
// - Agents page empty-state classification and new-agent eligibility (tmux + herdr)
// - Missing feature keys for ask-password authentication mode
// - Safe generated credential name truncation (respecting 64-character limit)
// Kept free of React and DOM imports so Node unit tests can import it directly.

export interface StorageLike {
  get(key: string): string | null
  set(key: string, value: string): void
}

export const PLAIN_HINT_STORAGE_KEY = 'corral.plainHintDismissed'
export const PLAIN_HINT_EVENT = 'corral:plain-hint-change'
export const CREDENTIAL_NAME_MAX = 64

const MAX_DISMISSED_HOSTS = 200

// In-memory mirror so dismissing the banner keeps working within the current
// page session even when localStorage is blocked or throws QuotaExceededError.
const memoryDismissedHosts = new Set<number>()
// Monotonic sequence tracking local dismiss/restore operations and server GET
// start epochs so a stale host GET response that started BEFORE a local mute or
// unmute cannot overwrite the user's newer local action.
let installHintSeq = 0
const localInstallHintOps = new Map<number, { seq: number; muted: boolean }>()

export function clearPlainHintMemory() {
  memoryDismissedHosts.clear()
  localInstallHintOps.clear()
  installHintSeq = 0
}

// Capture a monotonic sequence number right before issuing a server fetch whose
// response will later be reconciled via syncHostInstallHintMuted.
export function installHintSyncSeq(): number {
  return ++installHintSeq
}

const browserStorage: StorageLike = {
  get(key: string): string | null {
    try {
      return typeof window !== 'undefined' ? window.localStorage.getItem(key) : null
    } catch {
      return null
    }
  },
  set(key: string, value: string) {
    try {
      if (typeof window !== 'undefined') window.localStorage.setItem(key, value)
    } catch {
      /* unavailable or full */
    }
  },
}

function rememberInMemory(hostId: number) {
  memoryDismissedHosts.delete(hostId)
  memoryDismissedHosts.add(hostId)
  while (memoryDismissedHosts.size > MAX_DISMISSED_HOSTS) {
    const oldest = memoryDismissedHosts.values().next().value
    if (oldest === undefined) break
    memoryDismissedHosts.delete(oldest)
  }
}

function plainHintStorageKey(): string {
  const uid = (globalThis as { __corralStorageUid?: number | null }).__corralStorageUid
  if (typeof uid !== 'number' || !Number.isFinite(uid)) return PLAIN_HINT_STORAGE_KEY
  return `corral.u.${uid}.plainHintDismissed`
}

export function readDismissedPlainHosts(store: StorageLike = browserStorage): number[] {
  const seen = new Set<number>()
  const out: number[] = []
  try {
    const raw = store.get(plainHintStorageKey())
    if (raw) {
      const parsed: unknown = JSON.parse(raw)
      if (Array.isArray(parsed)) {
        for (const v of parsed) {
          if (typeof v === 'number' && Number.isInteger(v) && v > 0 && !seen.has(v)) {
            seen.add(v)
            out.push(v)
          }
        }
      }
    }
  } catch {
    /* storage unavailable or corrupted; fall back to in-memory set */
  }
  for (const id of memoryDismissedHosts) {
    if (!seen.has(id)) {
      seen.add(id)
      out.push(id)
    }
  }
  return out
}

export function isPlainHintDismissed(hostId: number, store: StorageLike = browserStorage): boolean {
  if (!Number.isInteger(hostId) || hostId <= 0) return false
  if (memoryDismissedHosts.has(hostId)) return true
  return readDismissedPlainHosts(store).includes(hostId)
}

export function dismissPlainHintHost(hostId: number, store: StorageLike = browserStorage): number[] {
  if (!Number.isInteger(hostId) || hostId <= 0) return readDismissedPlainHosts(store)
  localInstallHintOps.set(hostId, { seq: ++installHintSeq, muted: true })
  rememberInMemory(hostId)
  const cur = readDismissedPlainHosts(store)
  const next = [...cur.filter((id) => id !== hostId), hostId].slice(-MAX_DISMISSED_HOSTS)
  try {
    store.set(plainHintStorageKey(), JSON.stringify(next))
  } catch {
    /* unavailable or full; kept in memoryDismissedHosts for this page session */
  }
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof Event === 'function') {
    window.dispatchEvent(new Event(PLAIN_HINT_EVENT))
  }
  return next
}

function clearLocalDismissal(hostId: number, store: StorageLike): number[] {
  memoryDismissedHosts.delete(hostId)
  const cur = readDismissedPlainHosts(store)
  const next = cur.filter((id) => id !== hostId)
  try {
    store.set(plainHintStorageKey(), JSON.stringify(next))
  } catch {
    /* ignore */
  }
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof Event === 'function') {
    window.dispatchEvent(new Event(PLAIN_HINT_EVENT))
  }
  return next
}

export function restorePlainHintHost(hostId: number, store: StorageLike = browserStorage): number[] {
  if (!Number.isInteger(hostId) || hostId <= 0) return readDismissedPlainHosts(store)
  localInstallHintOps.set(hostId, { seq: ++installHintSeq, muted: false })
  return clearLocalDismissal(hostId, store)
}

export interface PlainHintSession {
  host_id: number
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  no_mux?: boolean
}

export type ExperienceLevel = 'full' | 'standard' | 'basic' | ''
export type InstallHintsMode = 'ask' | 'never'
export type CapState = 'installed' | 'missing' | 'broken' | 'unknown'

export const HERDR_INSTALL_CMD = 'curl -fsSL https://herdr.dev/install.sh | sh'

export const TMUX_MULTI_DISTRO_CMD =
  'sudo apt install tmux  # Debian/Ubuntu\nsudo dnf install tmux  # RHEL/Fedora\napk add tmux           # Alpine'

export function tmuxInstallCommand(os?: string, distro?: string): string {
  if (os && /darwin|mac/i.test(os)) return 'brew install tmux'
  if (os && /freebsd/i.test(os)) return 'sudo pkg install tmux'
  const d = (distro ?? '').toLowerCase()
  if (/\b(debian|ubuntu|pop|linuxmint|raspbian|kali)\b/.test(d)) return 'sudo apt install tmux'
  if (/\b(alpine)\b/.test(d)) return 'sudo apk add tmux'
  if (/\b(arch|manjaro|endeavouros|garuda)\b/.test(d)) return 'sudo pacman -S tmux'
  if (/\b(fedora|rhel|centos|rocky|almalinux|alma|ol|amzn)\b/.test(d)) return 'sudo dnf install tmux'
  if (/\b(opensuse|suse|sles)\b/.test(d)) return 'sudo zypper install tmux'
  return TMUX_MULTI_DISTRO_CMD
}

export function isNonLinuxOS(os?: string): boolean {
  const s = (os ?? '').trim().toLowerCase()
  if (!s) return false
  return !s.includes('linux')
}

export function isTmuxVersionAtLeast3(ver?: string): boolean | null {
  if (!ver) return null
  const m = /(\d+)\.(\d+)/.exec(ver)
  if (!m) return null
  const maj = Number(m[1])
  const min = Number(m[2])
  if (!Number.isFinite(maj) || !Number.isFinite(min)) return null
  return maj > 3 || (maj === 3 && min >= 0)
}

export interface HostTierInput {
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  capabilities?: {
    tmux?: string
    tmux_version?: string
    herdr?: string
    herdr_version?: string
    os?: string
    proc_stat?: string
  } | null
  corrald_running?: boolean
  experience_level?: ExperienceLevel
}

function capsHerdrUsable(caps: NonNullable<HostTierInput['capabilities']>): boolean {
  return caps.herdr === 'installed'
}

function capsTmuxUsable(caps: NonNullable<HostTierInput['capabilities']>): boolean {
  if (caps.tmux !== 'installed') return false
  const ok3 = isTmuxVersionAtLeast3(caps.tmux_version)
  if (ok3 === false) return false
  return true
}

// Compute the environment capability tier a host supports. Mirrors Go's
// HostExperienceLevel (internal/web/host_caps.go) so server and client agree.
// Credential/access state (auth mode, unreadable vault ciphertext) is decoupled
// onto Host.access_state and does not force the environment tier down to basic.
export function hostExperienceLevel(h: HostTierInput | null | undefined): ExperienceLevel {
  if (!h) return ''
  const caps = h.capabilities
  if (!caps) return h.experience_level ?? ''
  if (isNonLinuxOS(caps.os) || caps.proc_stat === 'missing' || caps.proc_stat === 'unreadable') {
    return 'basic'
  }
  const herdrOK = capsHerdrUsable(caps)
  if (herdrOK && h.corrald_running) return 'full'
  const tmuxOK = capsTmuxUsable(caps)
  if (herdrOK || tmuxOK) return 'standard'
  const herdrNo = caps.herdr === 'missing' || caps.herdr === 'broken' || (caps.herdr === 'installed' && !herdrOK)
  const tmuxNo = caps.tmux === 'missing' || (caps.tmux === 'installed' && !tmuxOK)
  if (herdrNo && tmuxNo) return 'basic'
  return ''
}

// Compute the active experience tier of an opened terminal session from how
// it was actually opened plus the host's credential and helper daemon state.
export function sessionExperienceLevel(opts: {
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  corrald_running?: boolean
}): ExperienceLevel {
  if (opts.auth === 'ask' || opts.credential_unreadable || !opts.persistence || opts.persistence === 'none') {
    return 'basic'
  }
  if (opts.persistence === 'herdr' && opts.corrald_running) return 'full'
  if (opts.persistence === 'tmux' || opts.persistence === 'herdr') return 'standard'
  return 'basic'
}

// Badge text key for Hosts list, OpenPicker, and Terminal tabs:
// full / unknown -> null (not shown), standard -> '标准' / 'Standard', basic -> '基础' / 'Basic'.
export function tierBadgeKey(level: ExperienceLevel): 'access.badge.standard' | 'access.badge.basic' | null {
  if (level === 'standard') return 'access.badge.standard'
  if (level === 'basic') return 'access.badge.basic'
  return null
}

// Effective helper daemon running state, shared between CorraldSection,
// Terminal live updates, and backend ListCorraldRunningHostIDs (admin_disabled
// or per-user paused -> not running).
export function isCorraldEffectivelyRunning(
  status: { state?: string; admin_disabled?: boolean } | null | undefined,
): boolean {
  return !!status && !status.admin_disabled && status.state === 'running'
}

// Reconcile server-authoritative install_hints_muted with local storage and
// in-flight local mutations:
// - If a local dismiss/restore happened AFTER this server request started
//   (requestedAtSeq < localOp.seq), ignore the stale server value and return
//   the newer local muted state so callers do not flip UI state backwards.
// - Otherwise accept the server value: when false, clear any stale local
//   dismissal so suggestions re-enabled on another device resume here too.
export function syncHostInstallHintMuted(
  hostId: number,
  muted: boolean,
  requestedAtSeq?: number,
  store: StorageLike = browserStorage,
): boolean {
  if (!Number.isInteger(hostId) || hostId <= 0) return muted
  const localOp = localInstallHintOps.get(hostId)
  if (localOp && requestedAtSeq !== undefined && requestedAtSeq < localOp.seq) {
    return localOp.muted
  }
  if (localOp) {
    localInstallHintOps.delete(hostId)
  }
  if (!muted && isPlainHintDismissed(hostId, store)) {
    clearLocalDismissal(hostId, store)
  }
  return muted
}

export type TierMissingAction =
  | 'edit_auth'
  | 'switch_to_key'
  | 'reenter_cred'
  | 'install_herdr'
  | 'install_mux'
  | 'enable_corrald'
  | 'check_host'
  | 'reopen_herdr'
  | 'reopen_mux'
  | 'none'

export type TierMissingDescKey =
  | 'access.missing.unreadableCred'
  | 'access.missing.askAuth'
  | 'access.missing.askUncheckedCaps'
  | 'access.missing.nonLinux'
  | 'access.missing.procUnreadable'
  | 'access.missing.tmuxTooOld'
  | 'access.missing.herdrBroken'
  | 'access.missing.noMux'
  | 'access.missing.plainSession'
  | 'access.missing.plainSessionHerdr'
  | 'access.missing.plainSessionMux'
  | 'access.missing.tmuxOnHerdrHost'
  | 'access.missing.uncheckedCaps'
  | 'access.missing.noHerdr'
  | 'access.missing.noCorrald'

export interface TierMissingItem {
  id: string
  descKey: TierMissingDescKey
  action: TierMissingAction
}

export interface TierMissingInput {
  level: ExperienceLevel
  auth?: 'password' | 'key' | 'ask'
  credential_unreadable?: boolean
  os?: string
  proc_stat?: string
  tmux?: string
  tmux_version?: string
  herdr?: string
  herdr_version?: string
  corrald_running?: boolean
  corrald_admin_disabled?: boolean
  sessionPersistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  isPlainSession?: boolean
}

// Single source of truth for what is missing compared to the next tier up,
// shared across Hosts list, OpenPicker, and Terminal (both badge and banner).
// Never treats unknown/unchecked capabilities as missing; never suggests
// installing a multiplexer when one is already installed and the current
// session simply opened in a lower mode; never suggests enabling corrald when
// globally disabled by the administrator.
export function tierMissingItems(ctx: TierMissingInput): TierMissingItem[] {
  const items: TierMissingItem[] = []
  const isPlain = ctx.isPlainSession || ctx.sessionPersistence === 'none'
  const herdrBroken = ctx.herdr === 'broken'
  const herdrUsable = ctx.herdr === 'installed' && !herdrBroken
  const tmuxTooOld = ctx.tmux === 'installed' && isTmuxVersionAtLeast3(ctx.tmux_version) === false

  if (ctx.credential_unreadable) {
    items.push({ id: 'unreadable', descKey: 'access.missing.unreadableCred', action: 'reenter_cred' })
  } else if (ctx.auth === 'ask') {
    items.push({ id: 'ask', descKey: 'access.missing.askAuth', action: 'switch_to_key' })
  }

  if (ctx.level === 'full' || ctx.level === '') return items

  if (ctx.level === 'basic') {
    if (isNonLinuxOS(ctx.os)) {
      items.push({ id: 'non_linux', descKey: 'access.missing.nonLinux', action: 'none' })
      return items
    }
    if (ctx.proc_stat === 'missing' || ctx.proc_stat === 'unreadable') {
      items.push({ id: 'proc_unreadable', descKey: 'access.missing.procUnreadable', action: 'none' })
      return items
    }
    if (isPlain) {
      if (herdrUsable) {
        items.push({ id: 'plain_session_herdr', descKey: 'access.missing.plainSessionHerdr', action: 'reopen_herdr' })
      } else if (ctx.tmux === 'installed' && !tmuxTooOld) {
        items.push({ id: 'plain_session_mux', descKey: 'access.missing.plainSessionMux', action: 'reopen_mux' })
      } else if (herdrBroken && ctx.tmux !== 'installed') {
        items.push({ id: 'herdr_broken', descKey: 'access.missing.herdrBroken', action: 'install_herdr' })
      } else if (tmuxTooOld && !herdrUsable) {
        items.push({ id: 'tmux_too_old', descKey: 'access.missing.tmuxTooOld', action: 'install_mux' })
      } else if (ctx.tmux === 'missing' && ctx.herdr === 'missing') {
        items.push({ id: 'no_mux', descKey: 'access.missing.noMux', action: 'install_mux' })
      } else if (ctx.auth !== 'ask') {
        items.push({ id: 'unchecked_caps', descKey: 'access.missing.uncheckedCaps', action: 'check_host' })
      }
    } else {
      if (herdrBroken && ctx.tmux !== 'installed') {
        items.push({ id: 'herdr_broken', descKey: 'access.missing.herdrBroken', action: 'install_herdr' })
      } else if (tmuxTooOld && !herdrUsable) {
        items.push({ id: 'tmux_too_old', descKey: 'access.missing.tmuxTooOld', action: 'install_mux' })
      } else if (ctx.tmux === 'missing' && ctx.herdr === 'missing') {
        items.push({ id: 'no_mux', descKey: 'access.missing.noMux', action: 'install_mux' })
      } else if (!herdrUsable && ctx.tmux !== 'installed' && ctx.auth !== 'ask') {
        items.push({ id: 'unchecked_caps', descKey: 'access.missing.uncheckedCaps', action: 'check_host' })
      }
    }
  }

  if (ctx.level === 'standard') {
    if (ctx.sessionPersistence === 'tmux' && herdrUsable) {
      items.push({ id: 'tmux_on_herdr_host', descKey: 'access.missing.tmuxOnHerdrHost', action: 'reopen_herdr' })
    } else if (herdrBroken) {
      items.push({ id: 'herdr_broken', descKey: 'access.missing.herdrBroken', action: 'install_herdr' })
    } else if (ctx.herdr === 'missing') {
      items.push({ id: 'no_herdr', descKey: 'access.missing.noHerdr', action: 'install_herdr' })
    } else if (!herdrUsable) {
      items.push({ id: 'unchecked_caps', descKey: 'access.missing.uncheckedCaps', action: 'check_host' })
    }
    if (!ctx.corrald_running && !ctx.corrald_admin_disabled) {
      items.push({ id: 'no_corrald', descKey: 'access.missing.noCorrald', action: 'enable_corrald' })
    }
  }

  return items
}

// Reports whether an AgentsChat "plain_only" empty state should offer
// installing herdr/tmux as the primary action instead of "Reopen in tmux or herdr"
// (which would just open another plain shell when neither tool is installed — B35).
export function plainOnlyNeedsMuxInstall(
  sessions: readonly Pick<PlainHintSession, 'host_id' | 'persistence' | 'no_mux'>[] | null | undefined,
  hosts: readonly { id: number; capabilities?: { tmux?: string; herdr?: string } | null }[] | null | undefined,
): boolean {
  if (!sessions || sessions.length === 0) return false
  const byId = new Map<number, { tmux?: string; herdr?: string } | null>()
  for (const h of hosts ?? []) byId.set(h.id, h.capabilities ?? null)
  return sessions.every((s) => {
    if (s.no_mux) return true
    const caps = byId.get(s.host_id)
    if (!caps) return false
    const noTmux = caps.tmux === 'missing'
    const noHerdr = caps.herdr === 'missing' || caps.herdr === 'broken'
    return noTmux && noHerdr
  })
}

// Server-authoritative install suggestion gating:
// - globalMode === 'never' -> hidden
// - hostMuted === true -> hidden
// - hostMuted === false -> shown (server explicitly re-enabled, overrides stale local dismissal)
// - hostMuted === undefined -> fall back to local dismissal cache until host metadata loads
export function shouldShowInstallSuggestions(
  opts: { hostId: number; globalMode?: InstallHintsMode; hostMuted?: boolean },
  store: StorageLike = browserStorage,
): boolean {
  if (opts.globalMode === 'never') return false
  if (!Number.isInteger(opts.hostId) || opts.hostId <= 0) return false
  if (opts.hostMuted === true) return false
  if (opts.hostMuted === false) return true
  return !isPlainHintDismissed(opts.hostId, store)
}

export function shouldShowPlainHint(
  info: PlainHintSession | null | undefined,
  opts: { watch?: boolean; ended?: boolean; globalMode?: InstallHintsMode; hostMuted?: boolean } = {},
  store: StorageLike = browserStorage,
): boolean {
  if (!info || opts.watch || opts.ended) return false
  if (info.persistence !== 'none' || !info.no_mux) return false
  return shouldShowInstallSuggestions(
    { hostId: info.host_id, globalMode: opts.globalMode, hostMuted: opts.hostMuted },
    store,
  )
}

export interface PlainTerminalBannerModel {
  show: boolean
  item: TierMissingItem | null
}

// Unified model for the plain-terminal top banner: delegates directly to
// shouldShowPlainHint + sessionExperienceLevel + tierMissingItems so the banner
// and the tier badge share one judgment and one set of copy.
export function plainTerminalBannerModel(
  info: PlainHintSession | null | undefined,
  opts: {
    watch?: boolean
    ended?: boolean
    globalMode?: InstallHintsMode
    hostMuted?: boolean
    auth?: 'password' | 'key' | 'ask'
    credential_unreadable?: boolean
    tmux?: string
    herdr?: string
    corrald_running?: boolean
  } = {},
  store: StorageLike = browserStorage,
): PlainTerminalBannerModel {
  if (!shouldShowPlainHint(info, opts, store) || !info) {
    return { show: false, item: null }
  }
  const level = sessionExperienceLevel({
    persistence: info.persistence,
    auth: opts.auth,
    credential_unreadable: opts.credential_unreadable,
    corrald_running: opts.corrald_running,
  })
  const items = tierMissingItems({
    level,
    auth: opts.auth,
    credential_unreadable: opts.credential_unreadable,
    tmux: opts.tmux,
    herdr: opts.herdr,
    corrald_running: opts.corrald_running,
    sessionPersistence: 'none',
    isPlainSession: true,
  })
  const primary =
    items.find(
      (i) =>
        i.id === 'plain_session_herdr' ||
        i.id === 'plain_session_mux' ||
        i.id === 'no_mux' ||
        i.id === 'ask_unchecked_caps' ||
        i.id === 'unchecked_caps',
    ) ??
    items[0] ??
    null
  return { show: primary !== null, item: primary }
}

export function shouldShowPickerHerdrHint(
  opts: {
    tmux?: boolean
    herdr?: boolean
    unknown?: boolean
    hostId: number
    globalMode?: InstallHintsMode
    hostMuted?: boolean
  },
  store: StorageLike = browserStorage,
): boolean {
  if (!opts.tmux || opts.herdr || opts.unknown) return false
  return shouldShowInstallSuggestions(
    { hostId: opts.hostId, globalMode: opts.globalMode, hostMuted: opts.hostMuted },
    store,
  )
}

export type AgentsEmptyKind = 'none' | 'plain_only' | 'mux_empty'

export function classifyAgentsEmptyState(sessions: { persistence?: string }[]): AgentsEmptyKind {
  if (sessions.length === 0) return 'none'
  if (sessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux' || s.persistence === 'acp')) return 'mux_empty'
  return 'plain_only'
}

export function canCreateAgentInSessions(sessions: { persistence?: string }[]): boolean {
  return sessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux')
}

export interface EmptyHostLike {
  id: number
  capabilities?: { herdr?: string } | null
}

// Hosts that already have herdr installed and can open a herdr session directly.
export function pickHerdrReadyHosts<H extends EmptyHostLike>(hosts: readonly H[]): H[] {
  return hosts.filter((h) => h.capabilities?.herdr === 'installed')
}

// Picks a host that still needs herdr installed. Never returns a host where
// herdr is already confirmed installed, so empty states never push "Install
// herdr" when all hosts already have it.
export function pickInstallHerdrTarget<H extends EmptyHostLike>(
  hosts: readonly H[],
  sessions?: readonly { host_id?: number }[] | null,
): H | null {
  if (!hosts.length) return null
  const needInstall = hosts.filter((h) => h.capabilities?.herdr !== 'installed')
  if (!needInstall.length) return null
  const plainHostIds = [...new Set((sessions ?? []).map((x) => x.host_id ?? 0).filter((id) => id > 0))]
  if (plainHostIds.length === 1) {
    const found = needInstall.find((h) => h.id === plainHostIds[0])
    if (found) return found
  }
  return needInstall[0] ?? null
}

// Unique positive host IDs from plain-terminal sessions, in order of appearance.
export function pickPlainSessionHostIds(
  sessions?: readonly { host_id?: number; persistence?: string }[] | null,
): number[] {
  return [...new Set((sessions ?? []).map((x) => x.host_id ?? 0).filter((id) => id > 0))]
}

export function agentsEmptyMessageKey(kind: AgentsEmptyKind): 'agents.chatNone' | 'agents.plainOnly' | 'agents.noneInMux' {
  switch (kind) {
    case 'plain_only':
      return 'agents.plainOnly'
    case 'mux_empty':
      return 'agents.noneInMux'
    default:
      return 'agents.chatNone'
  }
}

export const ASK_AUTH_MISSING_KEYS = [
  'host.askMissing.restore',
  'host.askMissing.background',
  'host.askMissing.services',
] as const

// Build a generated SSH key name that always fits within the server's
// 64-character credential name limit by truncating the host name prefix
// by Unicode code points while preserving the " key" suffix.
export function generatedKeyName(hostName: string, maxChars = CREDENTIAL_NAME_MAX): string {
  const suffix = ' key'
  const trimmed = hostName.trim()
  if (!trimmed) return 'corral key'
  const limit = Math.max(0, maxChars - [...suffix].length)
  const base = [...trimmed].slice(0, limit).join('').trimEnd()
  return base ? base + suffix : 'corral key'
}

export interface SessionFallbackMeta {
  t: 'meta'
  persistence?: 'none' | 'tmux' | 'herdr'
  mux_session?: string
  no_mux?: boolean
}

export function isSessionFallbackMeta(m: unknown): m is SessionFallbackMeta {
  if (!m || typeof m !== 'object') return false
  const rec = m as Record<string, unknown>
  return rec.t === 'meta' && (rec.persistence === 'none' || rec.no_mux === true)
}

export function applySessionFallbackMeta<T extends PlainHintSession & { mux_session?: string }>(
  cur: T | null,
  m: unknown,
): T | null {
  if (!cur || !isSessionFallbackMeta(m)) return cur
  return {
    ...cur,
    persistence: m.persistence ?? 'none',
    mux_session: m.mux_session ?? '',
    no_mux: m.no_mux ?? true,
  }
}

export interface SessionInfoGuard {
  beginFetch(): number
  currentSeq(): number
  canAcceptFetch(seq: number): boolean
  acceptFetch(seq: number): boolean
  applyFallback(): number
  invalidate(upToSeq?: number): void
}

// Sequence guard for session metadata queries. A response is accepted when
// it was sent after the last plain-shell fallback notice (or unmount) and is
// newer than the last response applied. A newer request still in flight does
// not discard it: when every query takes longer than the poll interval, each
// response arrives after the next request has started, and dropping those
// would leave the page never updating. acceptFetch records the accepted
// response, so call it once per response.
export function createSessionInfoGuard(): SessionInfoGuard {
  let latest = 0 // last sequence handed out
  let cut = 0 // responses at or below this were sent before a fallback/invalidation
  let applied = 0 // last sequence whose response was applied
  return {
    beginFetch() {
      latest += 1
      return latest
    },
    currentSeq() {
      return latest
    },
    canAcceptFetch(seq: number) {
      return seq > cut && seq > applied
    },
    acceptFetch(seq: number) {
      if (seq <= cut || seq <= applied) return false
      applied = seq
      return true
    },
    applyFallback() {
      cut = latest
      return cut
    },
    invalidate(upToSeq?: number) {
      const target = upToSeq === undefined ? latest : Math.min(latest, upToSeq)
      if (target > cut) cut = target
    },
  }
}

export interface LiveTmuxSnapshot<M> {
  live: boolean
  meta: M | null
  instance?: string | null
}

export interface LatestTmuxState<M> {
  meta: M
  instance: string | null
  atReqId: number
  wsLive: boolean
}

interface TmuxSummaryLike {
  t?: string
  session_id?: string
  server_pid?: string
  scan_seq?: number
  lost?: boolean
}

function isTmuxSummaryMeta(m: unknown): m is TmuxSummaryLike {
  return typeof m === 'object' && m !== null && (m as { t?: string }).t === 'tmux'
}

function positiveScanSeq(m: unknown): number {
  if (!isTmuxSummaryMeta(m)) return 0
  return typeof m.scan_seq === 'number' && Number.isFinite(m.scan_seq) && m.scan_seq > 0 ? m.scan_seq : 0
}

function normalizeInstance(inst: string | null | undefined): string | null {
  return inst ? inst : null
}

export function isSameTmuxIdentity(
  a: unknown,
  b: unknown,
  instA?: string | null,
  instB?: string | null,
): boolean {
  if (!isTmuxSummaryMeta(a) || !isTmuxSummaryMeta(b)) return false
  const na = normalizeInstance(instA)
  const nb = normalizeInstance(instB)
  if (na && nb && na !== nb) return false
  const sameServer = !a.server_pid || !b.server_pid || a.server_pid === b.server_pid
  const sameSession = !a.session_id || !b.session_id || a.session_id === b.session_id
  return sameServer && sameSession
}

export function preferTmuxMeta<M>(
  liveTmux: LiveTmuxSnapshot<M> | undefined,
  incomingMeta: M | undefined,
  incomingInstance: string | null | undefined,
  protectByReqSeq: boolean,
): M | undefined {
  if (!liveTmux?.live) {
    if (
      liveTmux?.meta &&
      incomingMeta &&
      isSameTmuxIdentity(liveTmux.meta, incomingMeta, liveTmux.instance, incomingInstance)
    ) {
      const wsSeq = positiveScanSeq(liveTmux.meta)
      const incSeq = positiveScanSeq(incomingMeta)
      if (wsSeq > 0 && incSeq > 0 && wsSeq > incSeq) {
        return liveTmux.meta
      }
    }
    return incomingMeta
  }
  const wsMeta = liveTmux.meta
  if (!isTmuxSummaryMeta(wsMeta)) return incomingMeta
  if (isTmuxSummaryMeta(incomingMeta)) {
    const wsInst = normalizeInstance(liveTmux.instance)
    const incInst = normalizeInstance(incomingInstance)
    if (wsInst && incInst && wsInst !== incInst) {
      return protectByReqSeq ? (wsMeta as M) : incomingMeta
    }
    if (isSameTmuxIdentity(wsMeta, incomingMeta, wsInst, incInst)) {
      const wsSeq = positiveScanSeq(wsMeta)
      const incSeq = positiveScanSeq(incomingMeta)
      if (wsSeq > 0 && incSeq > 0) {
        if (incSeq > wsSeq) return incomingMeta
        if (wsSeq > incSeq) return wsMeta as M
        return protectByReqSeq ? (wsMeta as M) : incomingMeta
      }
    }
  }
  return protectByReqSeq ? (wsMeta as M) : incomingMeta
}

export function selectTerminalChatMeta<M>({
  connected,
  liveTmux,
  infoMeta,
  feedInstance,
}: {
  connected: boolean
  liveTmux?: LiveTmuxSnapshot<M>
  infoMeta?: M
  feedInstance?: string | null
}): M | undefined {
  if (!connected || !liveTmux?.live || !liveTmux.meta) {
    return preferTmuxMeta(liveTmux ? { ...liveTmux, live: false } : undefined, infoMeta, feedInstance, false)
  }
  return preferTmuxMeta(liveTmux, infoMeta, feedInstance, true)
}

export interface TerminalInfoCoordinator<T extends { meta?: M }, M = unknown> {
  beginFetch(): number
  currentFetchSeq(): number
  canAcceptFetch(seq: number): boolean
  acceptWatchFetch(seq: number): boolean
  invalidate(upToSeq?: number): void
  resetForSession(reqSeq: number): void
  onRenamed(reqSeq: number, upToFetchSeq?: number): void
  onFallback(reqSeq: number): void
  acceptWsTmux<W extends M>(wsMeta: W, wsInstance: string | null | undefined, reqSeq: number): W
  onWsDisconnected(): void
  onTmuxMeta(reqSeq: number): void
  clearLiveTmux(): void
  acceptLoadInfo(
    seq: number,
    reqId: number,
    noteAccepted: boolean,
    session: T | undefined,
    liveTmux?: LiveTmuxSnapshot<M>,
    respInstance?: string | null,
  ): T | null
  acceptSharedFeed(
    reqId: number,
    session: T | undefined,
    liveTmux?: LiveTmuxSnapshot<M>,
    respInstance?: string | null,
  ): T | null
  state(): {
    minFeedReqId: number
    tmuxMetaReqId: number
    lastFeedSession: T | null
    latestTmux: LatestTmuxState<M> | null
  }
}

// Unified pure state coordinator for Terminal.tsx session metadata updates.
// Coordinates loadInfo(), shared useSessionsFeed snapshots, optimistic local
// renames, plain-shell fallbacks, and bidirectional WebSocket/HTTP tmux
// summaries so:
// - Stale in-flight loadInfo() responses rejected by noteSessions() or
//   predating a local rename/fallback never overwrite state or reconnect cache.
// - Unchanged session object references emitted by unrelated session pushes
//   are skipped without re-applying older metadata (including across WS
//   disconnects).
// - Same-instance, same-tmux-identity summaries advance monotonically by
//   scan_seq across BOTH HTTP and WebSocket paths, while disconnect revokes
//   live WS precedence without discarding the remembered watermark/scan_seq.
export function createTerminalInfoCoordinator<T extends { meta?: M }, M = unknown>(
  initialReqSeq = 0,
): TerminalInfoCoordinator<T, M> {
  const guard = createSessionInfoGuard()
  let minFeedReqId = initialReqSeq
  let tmuxMetaReqId = 0
  let lastFeedSession: T | null = null
  let latestTmux: LatestTmuxState<M> | null = null
  let pendingLegacyWsSync = false

  function acceptWsTmux<W extends M>(wsMeta: W, wsInstance: string | null | undefined, reqSeq: number): W {
    pendingLegacyWsSync = false
    const normInst = normalizeInstance(wsInstance)
    const isTmux = isTmuxSummaryMeta(wsMeta)
    const live = isTmux && !wsMeta.lost
    if (latestTmux && isTmux && isSameTmuxIdentity(latestTmux.meta, wsMeta, latestTmux.instance, normInst)) {
      const prevSeq = positiveScanSeq(latestTmux.meta)
      const wsSeq = positiveScanSeq(wsMeta)
      if (prevSeq > 0 && wsSeq > 0 && wsSeq < prevSeq) {
        const nextAtReqId = Math.max(latestTmux.atReqId, reqSeq)
        latestTmux = {
          ...latestTmux,
          instance: latestTmux.instance ?? normInst,
          atReqId: nextAtReqId,
          wsLive: live,
        }
        if (live && nextAtReqId > tmuxMetaReqId) tmuxMetaReqId = nextAtReqId
        return latestTmux.meta as W
      }
    }
    if (isTmux) {
      const nextAtReqId = Math.max(latestTmux?.atReqId ?? 0, reqSeq)
      latestTmux = {
        meta: wsMeta,
        instance: normInst,
        atReqId: nextAtReqId,
        wsLive: live,
      }
      if (live && nextAtReqId > tmuxMetaReqId) tmuxMetaReqId = nextAtReqId
    } else {
      latestTmux = null
    }
    return wsMeta
  }

  function onWsDisconnected() {
    pendingLegacyWsSync = false
    if (latestTmux) {
      latestTmux = { ...latestTmux, wsLive: false }
    }
  }

  function mergeTmux(
    session: T,
    reqId: number,
    liveTmux?: LiveTmuxSnapshot<M>,
    respInstance?: string | null,
  ): T {
    if (pendingLegacyWsSync && liveTmux?.live && isTmuxSummaryMeta(liveTmux.meta)) {
      acceptWsTmux(liveTmux.meta, liveTmux.instance, tmuxMetaReqId)
    }
    const curTmux: LatestTmuxState<M> | null =
      latestTmux ??
      (liveTmux?.live && isTmuxSummaryMeta(liveTmux.meta)
        ? {
            meta: liveTmux.meta,
            instance: normalizeInstance(liveTmux.instance),
            atReqId: tmuxMetaReqId,
            wsLive: true,
          }
        : null)
    const inc = session.meta
    const incInst = normalizeInstance(respInstance)

    if (!curTmux) {
      if (isTmuxSummaryMeta(inc) && !inc.lost) {
        latestTmux = { meta: inc, instance: incInst, atReqId: reqId, wsLive: false }
      }
      return session
    }

    const keepCur = (): T => (curTmux.meta === inc ? session : { ...session, meta: curTmux.meta })

    // Cross-instance: do not compare scan_seq across gateway restarts.
    if (curTmux.instance && incInst && curTmux.instance !== incInst) {
      if (reqId <= curTmux.atReqId) return keepCur()
      latestTmux = isTmuxSummaryMeta(inc) ? { meta: inc, instance: incInst, atReqId: reqId, wsLive: false } : null
      return session
    }

    // Same tmux identity: advance monotonically on scan_seq (even when !wsLive).
    if (isSameTmuxIdentity(curTmux.meta, inc, curTmux.instance, incInst)) {
      const curSeq = positiveScanSeq(curTmux.meta)
      const incSeq = positiveScanSeq(inc)
      if (curSeq > 0 && incSeq > 0) {
        if (incSeq > curSeq) {
          latestTmux = {
            meta: inc as M,
            instance: incInst ?? curTmux.instance,
            atReqId: Math.max(curTmux.atReqId, reqId),
            wsLive: curTmux.wsLive,
          }
          return session
        }
        if (incSeq < curSeq) return keepCur()
        if (curTmux.wsLive || reqId <= curTmux.atReqId) return keepCur()
        latestTmux = {
          meta: inc as M,
          instance: incInst ?? curTmux.instance,
          atReqId: reqId,
          wsLive: false,
        }
        return session
      }
      if (curTmux.wsLive || reqId <= curTmux.atReqId) return keepCur()
      latestTmux = {
        meta: inc as M,
        instance: incInst ?? curTmux.instance,
        atReqId: reqId,
        wsLive: false,
      }
      return session
    }

    // Different tmux identity (e.g. tmux server restarted with new server_pid/session_id)
    // or non-tmux incoming metadata.
    if (reqId <= curTmux.atReqId) return keepCur()
    latestTmux = isTmuxSummaryMeta(inc) ? { meta: inc, instance: incInst, atReqId: reqId, wsLive: false } : null
    return session
  }

  return {
    beginFetch() {
      return guard.beginFetch()
    },
    currentFetchSeq() {
      return guard.currentSeq()
    },
    canAcceptFetch(seq: number) {
      return guard.canAcceptFetch(seq)
    },
    acceptWatchFetch(seq: number) {
      return guard.acceptFetch(seq)
    },
    invalidate(upToSeq?: number) {
      guard.invalidate(upToSeq)
    },
    resetForSession(reqSeq: number) {
      minFeedReqId = reqSeq
      guard.invalidate()
      tmuxMetaReqId = 0
      lastFeedSession = null
      latestTmux = null
      pendingLegacyWsSync = false
    },
    onRenamed(reqSeq: number, upToFetchSeq?: number) {
      if (reqSeq > minFeedReqId) minFeedReqId = reqSeq
      guard.invalidate(upToFetchSeq)
      lastFeedSession = null
    },
    onFallback(reqSeq: number) {
      if (reqSeq > minFeedReqId) minFeedReqId = reqSeq
      guard.applyFallback()
      tmuxMetaReqId = 0
      lastFeedSession = null
      latestTmux = null
      pendingLegacyWsSync = false
    },
    acceptWsTmux,
    onWsDisconnected,
    onTmuxMeta(reqSeq: number) {
      if (reqSeq > tmuxMetaReqId) tmuxMetaReqId = reqSeq
      pendingLegacyWsSync = true
    },
    clearLiveTmux() {
      onWsDisconnected()
    },
    acceptLoadInfo(seq, reqId, noteAccepted, session, liveTmux, respInstance) {
      if (!noteAccepted || reqId <= minFeedReqId) return null
      if (!guard.acceptFetch(seq)) return null
      if (!session) return null
      return mergeTmux(session, reqId, liveTmux, respInstance)
    },
    acceptSharedFeed(reqId, session, liveTmux, respInstance) {
      if (!session || reqId <= minFeedReqId) return null
      if (session === lastFeedSession) return null
      lastFeedSession = session
      return mergeTmux(session, reqId, liveTmux, respInstance)
    },
    state() {
      return { minFeedReqId, tmuxMetaReqId, lastFeedSession, latestTmux }
    },
  }
}
