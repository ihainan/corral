import { formatList, hasKey, t } from './i18n'

export interface Me {
  id: number
  username: string
  display_name: string
  role: 'admin' | 'member'
  totp?: boolean // two-step sign-in is on
  must_change_password?: boolean // an administrator set the password: choose one's own first
  mfa_required?: boolean // security policy requires setting up two-step sign-in first
  has_password?: boolean // false: single sign-on is its only way in
  sso?: SSOIdentity[] // its bindings to single sign-on (GET /api/me)
  avatar_at?: number // when its picture was set (none: it has none — its initial is shown)
}

// An account's binding to an identity of the single sign-on provider.
export interface SSOIdentity {
  issuer: string
  subject: string
  user_id: number
  username_hint: string
  email: string
  name: string
  created_at: number
  last_login_at: number
}

export interface Bootstrap {
  version: string
  commit?: string
  instance?: string // this run of the gateway (a restart changes it)
  setup_needed: boolean
  default_language: string
  forwarding: boolean
  code: boolean // hosts can be opened in VS Code (code-server)
  upload_max_bytes: number
  recording: boolean // sessions are recorded
  recording_days?: number // configured retention days while recording is enabled
  recordings?: boolean // there are recordings this user may see (or sessions are recorded)
  user: Me | null
  oidc?: { enabled: boolean; button: string } // single sign-on is set up
  local_login?: 'all' | 'admins' | 'off' // who may sign in with a password
  herdr_install?: boolean // gateway bundles herdr binaries for one-click install
  herdr_version?: string // bundled herdr version (e.g. "0.9.5")
  corrald_admin_disabled?: boolean // administrator globally disabled the corrald helper daemon
  require_totp?: boolean // security policy: require two-step sign-in for password logins
  forbid_saved_password?: boolean // security policy: forbid saving host passwords
  personal_access_tokens?: boolean // whether personal access tokens (/api/v1) are allowed
  exited_agents?: boolean // retain exited agent rows (CORRAL_EXITED_AGENTS, experimental, disabled by default)
}

export type CapState = 'installed' | 'missing' | 'broken' | 'unknown'
export type ProtoState = 'available' | 'unavailable' | 'unknown'
export type ProcState = 'readable' | 'unreadable' | 'missing' | 'unknown'
export type TriState = 'yes' | 'no' | 'unknown'
export type DiagStatus =
  | 'available'
  | 'partial'
  | 'unavailable'
  | 'unknown'
  | 'not_enabled'
  | 'not_configured'
  | 'not_needed'
export type CorraldDiagState = 'running' | 'stopped' | 'not_installed' | 'unsupported'
export type DiagFeature =
  | 'agents_convo'
  | 'agent_clis'
  | 'tmux_panes'
  | 'herdr_workbench'
  | 'sqlite_convo'
  | 'sftp'
  | 'streamlocal'
  | 'corrald_push'
  | 'herdr_install'
export type ReadinessId =
  | 'terminal'
  | 'files'
  | 'persistence'
  | 'agent_detect'
  | 'convo_read'
  | 'live_updates'
export type AgentCapKind = 'claude' | 'codex' | 'opencode' | 'agy' | 'devin' | 'pi'
export type ExperienceLevel = 'full' | 'standard' | 'basic' | ''

export interface HostCapabilities {
  tmux: CapState
  tmux_version?: string
  tmux_sessions?: TriState
  herdr: CapState
  herdr_version?: string
  os?: string
  arch?: string
  machine?: string
  distro?: string
  proc_stat?: ProcState
  proc_environ?: ProcState
  python3?: CapState
  python3_version?: string
  python3_sqlite3?: CapState
  in_container?: TriState
  is_wsl?: TriState
  sftp?: ProtoState
  streamlocal?: ProtoState
  agents?: Partial<Record<AgentCapKind, CapState>>
  agent_versions?: Partial<Record<AgentCapKind, string>>
  checked_at?: number
}

export interface HostReadinessItem {
  id: ReadinessId | string
  status: DiagStatus
  reason_code?: string
  next_action?: string
  command?: string
  params?: Record<string, string>
}

export interface HostDiagIssue {
  code: string
  params?: Record<string, string>
}

export interface HostDiagItem {
  feature: DiagFeature | string
  status: DiagStatus
  optional?: boolean
  reason_code?: string
  suggestion_code?: string
  params?: Record<string, string>
}

export interface HostDiagnostics {
  checked_at?: number
  needs_probe?: boolean
  corrald_state: CorraldDiagState
  primary_issue?: HostDiagIssue
  notes?: HostDiagIssue[]
  items: HostDiagItem[]
  readiness?: HostReadinessItem[]
}

export interface HerdrInstallStatus {
  available: boolean
  bundled_version?: string
  target?: string
  version?: number
  state: 'idle' | 'running' | 'succeeded' | 'failed'
  step?: string
  op_id?: string
  installed_version?: string
  installed_path?: string
  error?: string
  detail?: string
  os?: string
  arch?: string
  machine?: string
  distro?: string
  existing_version?: string
  can_replace?: boolean
  expected?: string
  got?: string
  corrald_enabled?: boolean
  host?: Host
  capabilities?: HostCapabilities
  updated_at?: number
}

export interface Host {
  id: number
  name: string
  address: string
  port: number
  username: string
  auth: 'password' | 'key' | 'ask'
  credential_id: number | null
  jump_host_id: number | null // reached through this host of the user's
  persistence: 'none' | 'tmux' | 'herdr'
  tmux_session: string
  tmux_socket?: string
  herdr_session: string
  created_at: number
  updated_at: number
  last_connected_at: number
  version: number // changes with every saved edit; sent back with an edit
  shared_account?: boolean // true when another Corral user binds the same host account
  capabilities?: HostCapabilities
  install_hints_muted?: boolean
  auto_discover_agents?: boolean
  access_reason?: string
  credential_kind?: 'private_key' | 'password' | 'none'
  access_state?: 'ready' | 'needs_credential' | 'legacy_ask' | 'credential_unreadable' | 'host_key_unverified' | 'jump_unavailable'
  credential_unreadable?: boolean
  host_key_trusted?: boolean
  corrald_running?: boolean
  agy_acp_available?: boolean
  agy_acp_reason?: string
  experience_level?: ExperienceLevel
  diagnostics?: HostDiagnostics
}

export interface KeyCred {
  id: number
  name: string
  kind: 'private_key'
  public_key: string
  fingerprint: string // SHA256:…, as ssh-keygen -l shows it ('' for one not parsed)
  created_at: number
  unreadable?: boolean
}

export interface SessionMetaNotice {
  t: 'meta'
  persistence?: 'none' | 'tmux' | 'herdr'
  mux_session?: string
  no_mux?: boolean
}

export interface ObservedIdentity {
  host_id: number
  mux_kind: 'herdr' | 'tmux' | string
  socket_path?: string
  server_id?: string
  session_id?: string
  session_name?: string
  session_dir?: string
}

export interface GitLandedInfo {
  state: 'dirty' | 'ahead' | 'landed' | 'unknown'
  branch?: string
  base_branch?: string
  ahead?: number
  dirty_count?: number
  checked_at: number
}

export interface DiscoveredShell {
  host_id: number
  host_name: string
  mux_kind: 'herdr' | 'tmux'
  session_name: string
  session_id?: string
  socket_path?: string
  server_id?: string
  session_dir?: string
  source_label?: string
  panes: number
  attached_session_id?: string
}

export interface SessionInfo {
  id: string
  host_id: number
  host_name: string
  state: 'running' | 'reconnecting' | 'exited' | 'lost' | 'closed'
  created_at: number
  viewers: number
  cols: number
  rows: number
  title: string
  recording?: boolean // its output is being recorded
  watching?: number // windows of others watching it
  meta?: HerdrSummary | TmuxSummary
  // Client-only marker for synthetic SessionInfo wrappers built from /api/exited-agents
  // when the original tmux/herdr session is no longer running.
  standalone_exited?: boolean | SessionMetaNotice // last side information published by the session
  // Client-only exact corrald alert tag ("herdr-<8hex>-<pane>") propagated from
  // /api/exited-agents for standalone exited herdr records.
  alert_tag?: string
  persistence?: 'none' | 'tmux' | 'herdr' | 'acp' // what the shell runs in
  mux_session?: string // the tmux or herdr session ('' for herdr's default)
  tmux_session_id?: string // immutable tmux #{session_id} ($N)
  tmux_socket?: string // actual tmux socket recorded for this terminal ('' = default)
  no_mux?: boolean // plain shell opened because tmux/herdr is missing on the host
  ephemeral?: boolean // standalone /t ad-hoc SSH terminal (not backed by a saved host)
  observed?: boolean // lightweight HostObserver session (zero PTY, zero ring buffer)
  source_label?: string // human-readable multiplexer instance label (e.g. "herdr:default", "tmux:main")
  inbox_server_key?: string // collision-free canonical server key for Focus Inbox persistence
  identity_tuple?: ObservedIdentity // verified remote identity tuple for on-demand PTY attach
  display_name?: string // optional Corral display name (e.g. herdr alias or plain shell name)
  tmux_prefix?: string // detected tmux prefix key (e.g. "C-a", "M-a"); defaults to "C-b"
  preview_rev?: number // counts the screens windows sent (see SessionPreview)
  reconnect_attempt?: number // 1-based attempt number while state === 'reconnecting'
  next_retry_at?: number // unix ms of next scheduled reconnect attempt
  reason?: string // disconnect / stop reason
  reason_code?: string // machine-readable stop reason code
}

export function isActiveSessionState(state: SessionInfo['state']): boolean {
  return state === 'running' || state === 'reconnecting'
}

// What one of the owner's windows last showed of a session's screen, as text.
export interface SessionPreview {
  cols: number
  lines: string[]
  at: number // unix seconds
  rev: number // as preview_rev
}

// What to open on a host (see the picker).
export interface OpenChoice {
  kind: 'shell' | 'tmux' | 'tmux_new' | 'herdr' | 'herdr_new' | 'auto_new'
  name?: string
  session_id?: string
  tmux_socket?: string
  listed_socket?: string
}

// What a host has to open, as the gateway found it.
export interface HostChoices {
  choose: {
    tmux: boolean
    tmux_socket?: string
    tmux_sessions: { id?: string; name: string; windows: number; attached: boolean }[]
    herdr: boolean
    herdr_sessions: { name: string; display_name?: string; default: boolean; running: boolean }[]
    unknown?: boolean
    corrald_running?: boolean
    experience_level?: ExperienceLevel
  }
  running: { id: string; kind: 'shell' | 'tmux' | 'herdr'; name: string; session_id?: string; tmux_socket?: string; display_name?: string; title: string; created_at: number }[]
  pending: string
}

// choiceOf is what a running terminal was opened as.
export function choiceOf(s: SessionInfo): OpenChoice | undefined {
  if (s.persistence === 'tmux') {
    const sessionId = s.tmux_session_id || (s.meta?.t === 'tmux' ? s.meta.session_id : undefined)
    return {
      kind: 'tmux',
      name: s.mux_session ?? '',
      ...(sessionId ? { session_id: sessionId } : {}),
      ...(s.tmux_socket !== undefined ? { tmux_socket: s.tmux_socket } : {}),
    }
  }
  if (s.persistence === 'herdr') return { kind: 'herdr', name: s.mux_session ?? '' }
  if (s.persistence === 'none') return { kind: 'shell' }
  return undefined
}

export interface AdminUser {
  id: number
  username: string
  display_name: string
  role: 'admin' | 'member'
  disabled: boolean
  totp: boolean
  created_at: number
  open_sessions: number
  last_seen_at?: number // its sign-ins kept: when one was last used (unix seconds)
  avatar_at?: number // when its picture was set (none: its initial is shown)
  has_password: boolean // false: single sign-on its only way in
  sso?: SSOIdentity[] // its bindings to single sign-on
}

// Metadata only: never includes terminal content, window title, screen preview, or agent state.
export interface AdminSession {
  id: string
  user_id: number
  username: string
  user_display_name: string
  user_avatar_at?: number
  host_name: string
  persistence: 'none' | 'tmux' | 'herdr'
  mux_session?: string
  state?: 'running' | 'reconnecting'
  reconnect_attempt?: number
  created_at: number
  last_activity_at: number
}

export type AdminInviteStatus = 'unused' | 'used' | 'expired' | 'revoked'

export type TokenScope = 'read' | 'write'
export type TokenStatus = 'active' | 'expired' | 'revoked'

export interface PersonalAccessToken {
  id: number
  name: string
  prefix: string
  scope: TokenScope
  created_at: number
  expires_at?: number
  last_used_at?: number
  last_used_ip?: string
  revoked_at?: number
  status: TokenStatus
}

export interface CreatedPersonalAccessToken extends PersonalAccessToken {
  token: string
}

export interface AdminPersonalAccessToken extends PersonalAccessToken {
  user_id: number
  username: string
  user_display_name: string
}

export interface AdminInvite {
  id: string
  role: 'admin' | 'member'
  note: string
  created_by: number
  created_by_username: string
  created_by_display_name: string
  created_at: number
  expires_at: number
  used_at?: number
  used_by_username?: string
  revoked_at?: number
  status: AdminInviteStatus
}

export interface AuditEntry {
  id: number
  ts: number
  user_id: number | null
  username: string
  user_deleted?: boolean
  action: string
  target: string
  ip: string
  detail: Record<string, unknown>
}

export interface ReplyRefusalLogExpected {
  source?: string
  instance_id?: string
  kind?: string
  tool?: string
  input?: unknown
  cwd?: string
  version?: string
}

export interface ReplyRefusalRecord {
  id: number
  at: string
  user_id?: number
  host_id: number
  host_name: string
  pane: string
  agent: string
  agent_version?: string
  cols?: number
  rows?: number
  gate_type: string
  stage: string
  key_index?: number
  reason: string
  error_code?: string
  error_message?: string
  parser_version: number
  keys_sent: number
  prompt_struct?: Record<string, unknown>
  prompt_region?: string
  screen_text?: string
  screen_source?: string
  log_expected?: ReplyRefusalLogExpected
}

export interface AdminReplyRefusalsResponse {
  records: ReplyRefusalRecord[]
  total: number
  dropped?: number
  by_reason: Record<string, number>
  hosts: string[]
  agents: string[]
  retention_days: number
  retention_hours: number
  max_records: number
}

export interface ScreenFallbackDailyCount {
  day: string
  count: number
}

export interface ScreenFallbackSummary {
  shape_hash: string
  agent: string
  agent_version?: string
  rule: string
  fail_line: number
  fail_index: number
  fail_shape: string
  lines: number
  first_seen_at: string
  last_seen_at: string
  hit_count: number
  user_count: number
  last_user_id?: number
  last_host_id?: number
  last_host_name?: string
}

export interface ScreenFallbackDetail extends ScreenFallbackSummary {
  shapes: string[]
  daily: ScreenFallbackDailyCount[]
}

export interface AdminScreenFallbacksResponse {
  records: ScreenFallbackSummary[]
  total: number
  total_hits: number
  by_rule: Record<string, number>
  by_agent: Record<string, number>
  agents: string[]
  rules: string[]
  retention_days: number
  max_records: number
  dropped?: number
}

export interface AdminUserDetail {
  id: number
  username: string
  display_name: string
  role: 'admin' | 'member'
  disabled: boolean
  has_password: boolean
  sso?: SSOIdentity[]
  totp: boolean
  created_at: number
  last_login_at?: number
  last_login_ip?: string
  last_seen_at?: number
  avatar_at?: number
  host_count: number
  recording_count: number
  open_sessions: number
  active_logins?: number
  active_tokens?: number
  open_forwards?: number
  open_code?: number
  sessions: AdminSession[]
  recent_audit: AuditEntry[]
}

export interface SavedPasswordUserImpact {
  user_id: number
  username: string
  display_name: string
  count: number
}

export interface SavedPasswordJumpHostImpact {
  host_id: number
  host_name: string
  owner_id: number
  owner_username: string
  owner_display_name: string
  dependent_count: number
  dependent_names: string[]
}

export interface SavedPasswordImpact {
  total_hosts: number
  downstream_blocked_count?: number
  active_session_count?: number
  by_user: SavedPasswordUserImpact[]
  jump_hosts: SavedPasswordJumpHostImpact[]
}

export interface ClearedPasswordsSummary {
  hosts_cleared: number
  credentials_deleted: number
  disconnected_sessions?: number
  jump_hosts?: SavedPasswordJumpHostImpact[]
}

export interface AdminSecurityPolicy {
  require_totp: boolean
  forbid_saved_password: boolean
  updated_at?: number
  users_without_totp: number
  current_admin_can_require_totp: boolean
  current_login_is_sso: boolean
  login_idle_timeout_seconds: number
  login_max_age_seconds: number
  login_idle_timeout_locked?: boolean
  login_max_age_locked?: boolean
  saved_password_impact?: SavedPasswordImpact
  cleared?: ClearedPasswordsSummary
}

export interface AdminSSOLastFailure {
  at: number
  reason: string
  detail?: string
  link?: boolean
}

export interface AdminSystemStatus {
  version: string
  commit: string
  started_at: number
  uptime_seconds: number
  data_dir_bytes: number
  recordings_dir_bytes: number
  disk_usage_updated_at?: number
  disk_usage_calculating?: boolean
  online_sessions: number
  corrald_enabled: boolean
  corrald_available: boolean
  webhook_prefixes?: string[]
  sso_configured?: boolean
  sso_last_failure?: AdminSSOLastFailure
}

export type AdminSettingSource = 'env' | 'db' | 'default'
export type AdminSettingLockReason = '' | 'env' | 'key_env_override' | 'restart_required'
export type AdminSettingType = 'bool' | 'int' | 'duration' | 'enum' | 'string' | 'secret'

export interface AdminSettingItem {
  key: string
  env: string
  group: string
  type: AdminSettingType
  unit?: string
  value: boolean | number | string
  default_value: boolean | number | string
  secret_hint?: string
  min?: number
  max?: number
  options?: string[]
  source: AdminSettingSource
  locked: boolean
  lock_reason?: AdminSettingLockReason
  updated_at?: number
  updated_by?: string
}

export interface AdminAuxLLMTestResult {
  ok: boolean
  mode?: string
  original?: string
  sample: string
  latency_ms: number
}

export interface AdminSystemSettingsResponse {
  status: AdminSystemStatus
  settings: AdminSettingItem[]
}

export class ApiError extends Error {
  status: number
  code: string
  extra: Record<string, unknown>
  retryAfter?: string
  constructor(status: number, code: string, message: string, extra?: Record<string, unknown>, retryAfter?: string | null) {
    super(message)
    this.status = status
    this.code = code
    this.extra = extra ?? {}
    if (retryAfter) this.retryAfter = retryAfter
  }
  // A sentence for the user, from the error code when we have a translation.
  get human(): string {
    if (this.code === 'typed_check_failed' && this.extra.stage === 'after_enter') return t('error.typed_check_failed_after_enter')
    if (this.code === 'locked') return t('error.locked', { s: Number(this.extra.retry_after ?? 60) })
    if (this.code === 'bad_origin') {
      const here = typeof window !== 'undefined' && window.location?.origin ? window.location.origin : ''
      return t('error.bad_origin', { here })
    }
    if (this.code === 'in_use') return t('error.in_use', { hosts: formatList((this.extra.hosts as string[]) ?? []) })
    if (this.code === 'jump_in_use') return t('error.jump_in_use', { hosts: formatList((this.extra.hosts as string[]) ?? []) })
    if (this.code === 'jump_failed') {
      const hop = this.extra.hop
      const base =
        hop === 'jump'
          ? t('error.jump_failed_jump')
          : hop === 'target'
            ? t('error.jump_failed_target')
            : t('error.jump_failed')
      const why = 'reason.' + String(this.extra.reason ?? '')
      return base + (hasKey(why) ? t('reason.wrap', { reason: t(why as Parameters<typeof t>[0]) }) : '')
    }
    if (this.code === 'auth_not_offered') {
      return t(this.extra.auth === 'key' ? 'error.auth_not_offered_key' : 'error.auth_not_offered_password')
    }
    if (this.code === 'invalid_field') {
      if (this.extra.reason === 'wrong_passphrase') return t('keys.error.wrongPassphrase')
      if (this.extra.reason === 'missing_passphrase') return t('keys.error.missingPassphrase')
      if (this.extra.reason === 'invalid_private_key') return t('keys.error.invalidPrivateKey')
    }
    if (this.code === 'credential_unreadable' && typeof this.extra.jump_host_name === 'string' && this.extra.jump_host_name) {
      return t('error.jump_credential_unreadable_named', { name: this.extra.jump_host_name })
    }
    if (this.code === 'target_forbidden' && this.extra.reason === 'loopback') {
      return t('error.target_forbidden_loopback')
    }
    if (this.code === 'invalid_session_name') {
      if (this.extra.reason === 'tmux_hash') return t('sessionRename.tmuxNoHash')
      if (this.extra.reason === 'tmux_trailing_semicolon') return t('sessionRename.tmuxNoTrailingSemicolon')
    }
    const key = 'error.' + this.code
    if (hasKey(key)) return t(key)
    if (this.code === 'network') return t('error.network')
    return this.message || t('error.internal')
  }
  get field(): string | undefined {
    return this.extra.field as string | undefined
  }
}

let onUnauthorized: (() => void) | null = null
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}
let onMFARequired: (() => void) | null = null
export function setMFARequiredHandler(fn: () => void) {
  onMFARequired = fn
}

// Counts sign-ins and sign-outs on this page. A 401 only signs the page out
// if no sign-in or sign-out happened since its request was sent: a late
// answer to a request of an earlier sign-in must not end the current one.
let authGeneration = 0
let requestAuthGeneration = 0
export const authGen: (() => number) & { req?: () => number } = Object.assign(() => authGeneration, {
  req: () => requestAuthGeneration,
})
export const reqAuthGen = () => requestAuthGeneration
// startup: who is signed in learnt as the page starts, which changes no
// one: what was asked for early was asked as them, and is kept.
// onAuthChange: told of each sign-in and sign-out (what was kept of the one before let go).
const authListeners = new Set<() => void>()
export function onAuthChange(f: () => void): () => void {
  authListeners.add(f)
  return () => void authListeners.delete(f)
}
export function bumpAuthGen(startup = false) {
  authGeneration++
  requestAuthGeneration++
  if (!startup) for (const f of authListeners) f()
  if (!startup) clearEarly() // (asked for as another sign-in, or none)
  else for (const e of early.values()) e.gen = requestAuthGeneration
}
export function bumpSameUserAuthGen() {
  requestAuthGeneration++
  clearEarly()
}

// What every page asks for first, asked for as the page starts (askEarly),
// all at once, rather than each once the app is up and the one before has
// answered. The first ask of each takes that answer, while it is fresh and
// of the same sign-in. (Not a preload link: WebKit asks again for those.)
type Early = { at: number; gen: number; res: Promise<Response>; ctl: AbortController }
const early = new Map<string, Early>()
const EARLY_MS = 5000
export function askEarly(paths: string[]) {
  for (const p of paths) {
    const ctl = new AbortController()
    const res = fetch(p, { credentials: 'same-origin', signal: ctl.signal })
    res.catch(() => {}) // (one never taken may fail unseen; the one taking it asks again)
    early.set(p, { at: Date.now(), gen: requestAuthGeneration, res, ctl })
  }
}
export function clearEarly() {
  for (const e of early.values()) e.ctl.abort()
  early.clear()
}
function takeEarly(path: string): Early | undefined {
  const e = early.get(path)
  if (!e) return undefined
  early.delete(path)
  return e.gen === requestAuthGeneration && Date.now() - e.at <= EARLY_MS ? e : undefined
}
export function unauthorized(sentAt: number) {
  if (sentAt === requestAuthGeneration && onUnauthorized) onUnauthorized()
}
export function mfaRequired(sentAt: number) {
  if (sentAt === requestAuthGeneration && onMFARequired) onMFARequired()
}

export const VERSION_EVENT = 'corral.gatewayVersion'

let lastDispatchedVersion = ''
export function syncGatewayVersion(raw: string | null | undefined) {
  const v = raw?.trim() ?? ''
  if (v) lastDispatchedVersion = v
}
export function noteGatewayVersion(raw: string | null | undefined) {
  const v = raw?.trim() ?? ''
  if (!v || v === lastDispatchedVersion) return
  lastDispatchedVersion = v
  if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function') {
    window.dispatchEvent(new CustomEvent(VERSION_EVENT, { detail: v }))
  }
}

export interface ApiOptions {
  signal?: AbortSignal
  timeoutMs?: number
  onResponse?: (res: Response) => void // (its headers, as it came)
  noEarlyRetry?: boolean // surface an early request's failure directly instead of re-fetching immediately
}

export async function api<T>(method: string, path: string, body?: unknown, opts: ApiOptions = {}): Promise<T> {
  let res: Response
  const sentAt = requestAuthGeneration
  const ctl = new AbortController()
  const onAbort = () => ctl.abort()
  if (opts.signal?.aborted) ctl.abort() // (cancelled before it was asked: not asked at all)
  opts.signal?.addEventListener('abort', onAbort)
  const timer = opts.timeoutMs ? setTimeout(() => ctl.abort(), opts.timeoutMs) : undefined
  let data: any = null
  try {
    try {
      const asked = method === 'GET' && body === undefined ? takeEarly(path) : undefined
      // (Its time out and its cancelling are this request's, as if asked now.)
      if (asked) {
        if (ctl.signal.aborted) asked.ctl.abort()
        else ctl.signal.addEventListener('abort', () => asked.ctl.abort(), { once: true })
      }
      const fresh = () =>
        fetch(path, {
          method,
          credentials: 'same-origin',
          signal: ctl.signal,
          // (A Blob goes as its own bytes — an account's picture —, anything else as JSON.)
          headers: body === undefined ? undefined : { 'Content-Type': body instanceof Blob ? body.type || 'application/octet-stream' : 'application/json' },
          body: body === undefined ? undefined : body instanceof Blob ? body : JSON.stringify(body),
        })
      // (One answered with a refusal is asked again: it may be of a moment
      // before — a password changed since, say. Callers with their own retry
      // policy can opt out via noEarlyRetry.)
      res = asked ? (opts.noEarlyRetry ? await asked.res : await asked.res.then((r) => (r.ok ? r : fresh()), fresh)) : await fresh()
      noteGatewayVersion(res.headers?.get('X-Corral-Version'))
      opts.onResponse?.(res)
      // The timeout and cancellation cover reading the body too.
      const text = await res.text()
      try {
        data = text ? JSON.parse(text) : null
      } catch {
        /* not JSON */
      }
    } catch {
      if (opts.signal?.aborted) throw new ApiError(0, 'aborted', '')
      throw new ApiError(0, 'network', t('error.network'))
    }
  } finally {
    clearTimeout(timer)
    opts.signal?.removeEventListener('abort', onAbort)
  }
  if (!res.ok) {
    if (res.status === 401 && path !== '/api/login') unauthorized(sentAt)
    if (res.status === 403 && data?.error === 'mfa_required' && path !== '/api/me/totp/disable' && !(method === 'POST' && path === '/api/me/tokens')) mfaRequired(sentAt)
    throw new ApiError(res.status, fallbackErrorCode(res.status, data), data?.message ?? '', data?.extra, res.headers?.get('Retry-After'))
  }
  return data as T
}

export type UploadResult = {
  path: string
  bytes?: number
  type?: string
  prefix?: string
}

// prefix: what to type before the path for the program in front ("@" for
// Gemini CLI), as the gateway saw it.
export async function uploadFile(sessionId: string, file: Blob, onProgress?: (p: number) => void, signal?: AbortSignal): Promise<UploadResult> {
  return postFile<UploadResult>(`/api/sessions/${sessionId}/upload`, file, onProgress, signal)
}

export async function uploadHostFile(
  hostId: number,
  file: File | Blob,
  onProgress?: (loaded: number, total: number) => void,
  signal?: AbortSignal,
  hostVersion?: number,
): Promise<UploadResult> {
  const qs =
    typeof hostVersion === 'number' && hostVersion > 0
      ? `?host_version=${encodeURIComponent(String(hostVersion))}`
      : ''
  return postFile<UploadResult>(
    `/api/hosts/${encodeURIComponent(String(hostId))}/upload${qs}`,
    file,
    onProgress ? (_p, loaded, total) => onProgress(loaded, total) : undefined,
    signal,
  )
}

let activePostFiles = 0
export function hasActiveUploads(): boolean {
  return activePostFiles > 0
}
export function beginActiveUpload(): () => void {
  activePostFiles++
  let done = false
  return () => {
    if (done) return
    done = true
    activePostFiles = Math.max(0, activePostFiles - 1)
  }
}

// postFile sends one file as a multipart upload, reporting progress; aborting
// the signal stops it (and rejects with code 'aborted').
export async function postFile<T = { path: string }>(
  url: string,
  file: Blob,
  onProgress?: (p: number, loaded: number, total: number) => void,
  signal?: AbortSignal,
): Promise<T> {
  const sentAt = requestAuthGeneration
  if (signal?.aborted) throw new ApiError(0, 'aborted', '')
  const endUpload = beginActiveUpload()
  try {
    return await new Promise<T>((resolve, reject) => {
      const xhr = new XMLHttpRequest()
      xhr.open('POST', url)
      xhr.withCredentials = true
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable && onProgress) onProgress(e.loaded / e.total, e.loaded, e.total)
      }
      xhr.onload = () => {
        noteGatewayVersion(xhr.getResponseHeader?.('X-Corral-Version'))
        let data: any = null
        try {
          data = JSON.parse(xhr.responseText)
        } catch {
          /* ignore */
        }
        if (xhr.status >= 200 && xhr.status < 300) return resolve(data)
        if (xhr.status === 401) unauthorized(sentAt)
        if (xhr.status === 403 && data?.error === 'mfa_required') mfaRequired(sentAt)
        reject(new ApiError(xhr.status, fallbackErrorCode(xhr.status, data), data?.message ?? '', data?.extra, xhr.getResponseHeader?.('Retry-After')))
      }
      xhr.onerror = () => reject(new ApiError(0, 'network', t('error.network')))
      xhr.onabort = () => reject(new ApiError(0, 'aborted', ''))
      if (signal?.aborted) return reject(new ApiError(0, 'aborted', ''))
      signal?.addEventListener('abort', () => xhr.abort(), { once: true })
      const fd = new FormData()
      fd.append('file', file, 'upload')
      xhr.send(fd)
    })
  } finally {
    endUpload()
  }
}

export function fallbackErrorCode(status: number, data: { error?: string; code?: string } | null | undefined): string {
  return data?.error ?? data?.code ?? (status === 413 ? 'proxy_too_large' : 'internal')
}

export function errorText(e: unknown): string {
  if (e instanceof ApiError) return e.human
  return t('error.internal')
}

export interface AgentWorktree {
  path: string
  main?: string
  branch?: string
}

export interface HerdrAgent {
  pane_id: string
  agent: string
  agy_transport?: 'terminal' | 'acp'
  status: string
  title: string
  cwd: string
  session?: string // what runs there, as herdr says (Claude Code's session id)
  since?: number // (unix ms) when its status last changed, as the gateway saw it
  round?: number // which round of its status (what marking it seen names)
  turn_mark?: string // deterministic per-turn marker matching inbox_deliveries.turn_mark
  // Claude Code done or idle: what it left running (subagents out: "running", bg_n of them, since bg_since).
  bg?: 'checking' | 'none' | 'running' | 'unknown'
  bg_n?: number
  bg_since?: number
  // Claude Code done or idle: the kind of the API error its turn ended on ("rate_limit", "server_error", …).
  failed?: string
  // Exited process metadata (herdr / tmux): instance identity, normal vs abnormal exit.
  instance_id?: string
  exited?: boolean
  exit_code?: number
  exit_signal?: string
  exit_unknown_reason?: string
  exit_abnormal?: boolean
  // Claude Code: the model its last turn read was answered by (once one has been read).
  model?: string
  // Commands it left running in the background (done or idle): how many, the first listed.
  bg_cmds?: number
  bg_cmd_list?: { task: string; title?: string; desc?: string; since?: number; out?: string }[]
  bg_cmd_tasks?: string[]
  // (Claude Code at work: bg_cmds and bg_cmd_list tell those it set going in the background only.)
  // Claude Code: the subagents it sent off in the background still at it, the latest first
  // (also includes recognized agent CLIs running inside background commands, with agent/task/cmd).
  bg_agent_list?: { id: string; what?: string; since?: number; agent?: string; task?: string; cmd?: string }[]
  // Its tab, the tab's name, how many tabs its workspace has; the name the pane was given (if one was).
  tab?: string
  tab_label?: string
  tabs?: number
  label?: string
  // How many times it finished, came to need the person, as the gateway counts (the page's sound).
  chime_done?: number
  chime_needs?: number
  // A Codex's or Antigravity CLI's: its title names only the folder/command it runs (bare_title);
  // its thread/session subtitle as resolved by the gateway (thread_title).
  thread_title?: string
  bare_title?: boolean
  // Terminal instance id and confirmed parent-child lineage within the same herdr server.
  name?: string
  terminal_id?: string
  parent_pane?: string
  parent_term_id?: string
  parent_session?: string
  lineage_source?: 'corral_spawn' | 'metadata' | 'tool_log' | 'manual'
  created_at?: number // (unix ms) when this pane or its lineage edge was created
  // When status === 'blocked', the classified wait kind matching askTextData.json.
  wait_kind?: 'approve' | 'question' | 'plan' | 'confirm' | 'relogin' | 'waiting'
  // Optional sanitized single-paragraph summary of the current wait prompt or last completed turn.
  wait_summary?: string
  last_summary?: string
  // True when the pane's latest ended turn was interrupted by the user.
  interrupted?: boolean
  // Tmux-only pane metadata (omitted for herdr panes).
  pane_index?: number
  current_cmd?: string
  // Linked git worktree metadata resolved by the gateway in the background
  // (omitted for main checkouts, non-repos, or while unknown).
  worktree?: AgentWorktree
  // Local-only (zero-network) git landed classification resolved by HostObserver.
  git_landed?: GitLandedInfo
}

export interface ExitedAgentItem {
  host_id: number
  host_name: string
  backend: 'herdr' | 'tmux'
  mux_session?: string
  session_id?: string
  workspace_id?: string
  workspace_label?: string
  workspace_num?: number
  alert_tag?: string
  agent: HerdrAgent
}

export interface HerdrWorkspace {
  id: string
  label: string
  number: number
  status: string
  focused: boolean
  auto_rename?: boolean // tmux #{automatic-rename} option (omitted for herdr)
  agents: HerdrAgent[]
}

export interface HerdrSummary {
  t: 'herdr'
  session: string
  version: string
  alert_tag_prefix?: string
  workspaces: HerdrWorkspace[]
  waiting: number
  focused_agent?: string // the agent in the focused pane ("claude", "codex"…)
  focused_pane?: string
  scan_seq?: number
  fg_input_seq?: number
  lost?: boolean // the gateway lost herdr after this: it is what was so then
  lost_at?: number // (unix ms) when the current disconnect began
  lost_reason?: string // optional reason (e.g. "streamlocal_prohibited")
  keys?: Record<string, string> // bindings the host's herdr config sets (the shortcut panel's)
  keys_unknown?: boolean // not read (yet, or it failed): the panel presses none of herdr's keys
  git_landed_by_cwd?: Record<string, GitLandedInfo>
}

export interface TmuxSummary {
  t: 'tmux'
  session: string
  session_id?: string
  server_pid?: string
  socket_path?: string
  host_short?: string
  workspaces: HerdrWorkspace[]
  waiting: number
  focused_window?: string
  focused_pane?: string
  focused_agent?: string
  focused_cmd?: string
  scan_seq?: number
  fg_input_seq?: number
  lost?: boolean
  lost_at?: number
  git_landed_by_cwd?: Record<string, GitLandedInfo>
}

export interface Forward {
  id: string
  host_id: number
  port: number
  sharing: 'private' | 'users'
  created_at: number
  url: string
}

export interface ListeningPort {
  port: number
  address: string
}

export interface FileEntry {
  name: string
  type: 'dir' | 'file' | 'other' // for a link, what it points to
  link: boolean
  size: number
  mtime: number
  mode: string
}

export interface FileListing {
  path: string
  entries: FileEntry[]
  truncated: boolean
}

export interface Recording {
  id: string
  owner_id: number
  owner_name: string
  host_id: number
  host_name: string
  session_name?: string
  started_at: number
  ended_at: number // 0 while recording
  bytes: number
  truncated: boolean
  gaps: boolean
}

// A user the owner lets watch a session.
export interface Share {
  user_id: number
  username: string
  display_name: string
  watching: boolean
}

// A session someone else lets this user watch.
export interface SharedSession {
  id: string
  host_name: string
  owner_name: string
  state: string
  created_at: number
  title: string
}

// The start-up answer, or null when the gateway does not answer (within 5 s).
export async function probeBootstrap(): Promise<{ instance?: string; user?: { id: number } | null } | null> {
  const ctl = new AbortController()
  const tm = setTimeout(() => ctl.abort(), 5000)
  try {
    const r = await fetch('/api/bootstrap', { credentials: 'same-origin', cache: 'no-store', signal: ctl.signal })
    noteGatewayVersion(r.headers?.get('X-Corral-Version'))
    return r.ok ? await r.json() : null
  } catch {
    return null
  } finally {
    clearTimeout(tm)
  }
}
