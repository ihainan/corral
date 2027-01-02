// Pure state-machine, view-model, and diagnostic logic for the host helper
// daemon (corrald). Kept free of React/DOM imports so Node test scripts can
// exercise every state and transition directly.

export type CorraldState =
  | 'off'
  | 'installing'
  | 'running'
  | 'stopped'
  | 'updating'
  | 'paused'
  | 'lost'
  | 'error'
  | 'removing'
  | 'remove_pending'
  | 'rebind'
  | 'incompatible'

export type CorraldOpKind = 'install' | 'update' | 'pause' | 'resume' | 'remove'
export type CorraldOpState = 'pending' | 'running' | 'done' | 'failed' | 'cancelled' | 'unknown'

export interface CorraldLeftItem {
  path: string
  reason?: string
}

export interface CorraldOp {
  id: string
  kind: CorraldOpKind
  state: CorraldOpState
  step: string
  steps?: string[]
  cancellable?: boolean
  error_code?: string
  detail?: string
  result?: 'removed' | 'partial' | 'stop_failed' | 'pending' | string
  left?: CorraldLeftItem[]
  pid?: number
  host_info?: string
}

export interface CorraldRunning {
  pid: number
  uptime_s: number
  rss_kb: number
}

export interface CorraldUsers {
  count: number
  others: string[]
}

export interface CorraldConsent {
  by: string
  at: number | string
}

export interface CorraldScopeChange {
  target_version?: string
  added: string[]
  summary?: string
  manifest_hash?: string
  base_manifest_hash?: string
}

export interface CorraldAutoAddedScope {
  version?: string
  added: string[]
  at: number
}

export interface CorraldPendingScopeChange {
  host_id: number
  host_name: string
  target_version: string
  added: string[]
  summary?: string
  manifest_hash?: string
  base_manifest_hash?: string
  can_consent: boolean
}

export interface CorraldNoticesPayload {
  notices: CorraldUpdateNotice[]
  scope_changes: CorraldPendingScopeChange[]
}

export interface CorraldError {
  code: string
  message?: string
  detail?: string
  target_version?: string
  fallback_version?: string
  machine_id?: string
  os?: string
  arch?: string
  left?: CorraldLeftItem[]
  pid?: number
}

export interface CorraldPerfCompareItem {
  op: 'send' | 'card' | string
  after_ms: number
  before_ms: number
  after_n: number
  before_n: number
}

export interface CorraldUpdateNotice {
  id: number
  host_id: number
  host_name: string
  old_version: string
  new_version: string
  new_release: number
  success: boolean
  added_scope?: string[]
  created_at: number
}

export interface GroupedCorraldUpdateNotices {
  mergedSuccess: {
    version: string
    hostCount: number
    ids: number[]
  } | null
  failures: CorraldUpdateNotice[]
  failureIdsByNoticeId?: Record<number, number[]>
  allIds: number[]
}

export interface CorraldChangelogEntry {
  version: string
  zh: string[]
  en: string[]
}

export interface CorraldChangelog {
  current_version: string
  current_release: number
  entries: CorraldChangelogEntry[]
}

export interface CorraldAdminPolicy {
  allowed: boolean
  locked_by_env: boolean
}

export interface CorraldStatus {
  state: CorraldState
  version?: string
  release?: number
  gateway_version?: string
  manifest_hash?: string
  estimated_size_mb?: number
  agents_count?: number
  last_ok_at?: number
  running: CorraldRunning | null
  users: CorraldUsers | null
  consent: CorraldConsent | null
  op: CorraldOp | null
  caps: Record<string, string> | null
  scope_change: CorraldScopeChange | null
  error: CorraldError | null
  admin_disabled: boolean
  files: string[]
  can_replace_with_gateway?: boolean
  machine_id?: string
  perf_comparison?: CorraldPerfCompareItem[]
  auto_added_scopes?: CorraldAutoAddedScope[]
}

export interface DeleteHostOptions {
  remove_corrald: boolean
  stop_vscode: boolean
  remove_vscode: boolean
}

export interface DeleteHostResult {
  deleted?: boolean
  reachable?: boolean
  corrald?: {
    state?: 'removed' | 'partial' | 'stop_failed' | 'unreachable' | 'remove_pending' | 'skipped' | 'error' | string
    left?: CorraldLeftItem[]
    pid?: number
    error?: string
    uninstall_cmd?: string
  }
  vscode?: {
    stopped?: boolean
    removed?: boolean
    error?: string
  }
}

export const DEFAULT_UNINSTALL_CMD = '~/.local/lib/corral/corrald uninstall'
export const VSCODE_STOP_CMD =
  'kill "$(cat ~/.local/state/corral/code-server.pid)" 2>/dev/null; rm -f ~/.local/state/corral/code-server.pid'
export const VSCODE_REMOVE_CMD =
  'kill "$(cat ~/.local/state/corral/code-server.pid)" 2>/dev/null; rm -rf ~/.local/lib/corral/code-server-* ~/.local/share/corral/code-server ~/.local/state/corral/code-server.pid ~/.local/state/corral/code-server.log'

export const DEFAULT_INSTALL_STEPS = ['check', 'upload', 'verify', 'install', 'start'] as const
export const DEFAULT_REMOVE_STEPS = ['mark', 'stop', 'remove', 'verify'] as const
export const DEFAULT_UPDATE_STEPS = ['upload', 'install', 'handoff', 'verify'] as const

const NON_CANCELLABLE_STEPS = new Set(['start', 'done'])

export type CorraldFailureKind =
  | 'unsupported_os'
  | 'unsupported_arch'
  | 'home_readonly'
  | 'no_space'
  | 'sftp_unavailable'
  | 'streamlocal_unavailable'
  | 'checksum_mismatch'
  | 'checksum_unverifiable'
  | 'start_failed'
  | 'disconnected'
  | 'update_failed'
  | 'handoff_failed'
  | 'handoff_in_progress'
  | 'not_newer'
  | 'proto_mismatch'
  | 'op_unknown'
  | 'stop_failed'
  | 'partial'
  | 'removing'
  | 'other'

export type CorraldSectionMode =
  | 'admin_disabled'
  | 'installing'
  | 'updating'
  | 'removing'
  | 'off'
  | 'running'
  | 'stopped'
  | 'paused'
  | 'lost'
  | 'error'
  | 'remove_pending'
  | 'rebind'
  | 'incompatible'

export type CorraldActionId =
  | 'enable'
  | 'cancel'
  | 'pause'
  | 'resume'
  | 'remove'
  | 'retry'
  | 'rebind'
  | 'replace_gateway'

export interface CorraldProgressModel {
  kind: CorraldOpKind
  step: string
  current: number
  total: number
  percent: number
  cancellable: boolean
}

export interface CorraldFailureModel {
  kind: CorraldFailureKind
  code: string
  message?: string
  detail?: string
  os?: string
  machineId?: string
  left?: CorraldLeftItem[]
  pid?: number
  canCopyDiag: boolean
}

export interface CorraldRemoveOutcome {
  kind: 'partial' | 'stop_failed' | 'remove_pending'
  left?: CorraldLeftItem[]
  pid?: number
  cmd: string
}

export interface CorraldSectionModel {
  mode: CorraldSectionMode
  poll: boolean
  progress: CorraldProgressModel | null
  scopeChange: {
    targetVersion: string
    added: string[]
    summary?: string
    manifestHash?: string
    baseManifestHash?: string
  } | null
  degraded: string[]
  updateFailure: { targetVersion: string; fallbackVersion: string } | null
  failure: CorraldFailureModel | null
  removeOutcome: CorraldRemoveOutcome | null
  actions: CorraldActionId[]
  showDetailsRows: boolean
  showVersionRow: boolean
  showUsersRow: boolean
  showReadmeLink: boolean
  showChangelogLink: boolean
  showFiles: boolean
  perfComparison: CorraldPerfCompareItem[]
  autoAddedScopes: CorraldAutoAddedScope[]
  rssMb: number | null
  uptimeSec: number | null
  otherUsers: number
}

export interface CorraldStatusBarModel {
  kind: 'updating' | 'degraded'
  version: string
  degradedCaps: string[]
}

export interface CorraldStatusBarTextKeys {
  labelKey: 'corrald.statusBarUpdating' | 'corrald.statusBarSlower'
  titleKey:
    | 'corrald.statusBarTitleUpdating'
    | 'corrald.statusBarTitleSlower'
    | 'corrald.statusBarTitleSlowerNoVer'
    | 'corrald.statusBarHint'
  version: string
  degradedCaps: string[]
}

export type CorraldTransition =
  | { type: 'enabled'; version: string; agentsCount?: number }
  | { type: 'removed' }
  | { type: 'remove_partial'; left: CorraldLeftItem[]; cmd: string }
  | { type: 'remove_stop_failed'; pid: number; cmd: string }
  | { type: 'remove_pending'; cmd: string }
  | { type: 'updated'; version: string }
  | { type: 'install_failed'; code: string; detail?: string }
  | { type: 'install_cancelled' }
  | { type: 'lost' }
  | { type: 'error'; code: string }

export type DeleteHostOutcome =
  | { outcome: 'done' }
  | { outcome: 'removed' }
  | { outcome: 'unreachable'; cmd: string }
  | { outcome: 'partial'; left: CorraldLeftItem[]; cmd: string }
  | { outcome: 'stop_failed'; pid: number; cmd: string }
  | { outcome: 'remove_pending'; cmd: string }

export type VscodeCleanupOutcome =
  | { status: 'none' }
  | { status: 'stopped' }
  | { status: 'removed' }
  | { status: 'failed'; action: 'stop' | 'remove'; reason: string; unreachable: boolean; cmd: string }

export interface DeleteHostCleanupSummary {
  corrald: DeleteHostOutcome
  vscode: VscodeCleanupOutcome
  hasFailure: boolean
}

// Returns true for 409 {error:"corrald_unknown_result"} (mapped to ApiError.code).
export function isCorraldUnknownResult(e: unknown): boolean {
  if (!e || typeof e !== 'object') return false
  const err = e as { status?: unknown; code?: unknown }
  if (err.code !== 'corrald_unknown_result') return false
  return err.status === undefined || err.status === 409
}

export function isOpActive(op: CorraldOp | null | undefined): boolean {
  return !!op && (op.state === 'pending' || op.state === 'running')
}

// Poll every 1 s only while an operation is active (installing, updating, removing, etc.).
export function shouldPollCorrald(status: CorraldStatus | null | undefined): boolean {
  if (!status) return false
  if (isOpActive(status.op)) return true
  return status.state === 'installing' || status.state === 'updating' || status.state === 'removing'
}

// Cancellation is only valid during an active install before the daemon starts.
export function isOpCancellable(op: CorraldOp | null | undefined): boolean {
  if (!op || op.kind !== 'install' || !isOpActive(op)) return false
  if (typeof op.cancellable === 'boolean') return op.cancellable
  const step = (op.step ?? '').trim().toLowerCase()
  return !NON_CANCELLABLE_STEPS.has(step)
}

export function opProgress(op: CorraldOp | null | undefined, fallbackKind: CorraldOpKind = 'install'): CorraldProgressModel {
  const kind = op?.kind ?? fallbackKind
  const step = op?.step ?? ''
  const defaults =
    kind === 'remove'
      ? DEFAULT_REMOVE_STEPS
      : kind === 'update'
        ? DEFAULT_UPDATE_STEPS
        : DEFAULT_INSTALL_STEPS
  const steps = op?.steps && op.steps.length > 0 ? op.steps : [...defaults]
  const total = Math.max(1, steps.length)
  let idx = step ? steps.findIndex((s) => s.toLowerCase() === step.toLowerCase()) : -1
  if (idx < 0) idx = op?.state === 'done' ? total - 1 : 0
  const current = Math.min(total, Math.max(1, idx + 1))
  const percent = op?.state === 'done' ? 100 : Math.max(8, Math.min(96, Math.round((current / total) * 100)))
  return {
    kind,
    step,
    current,
    total,
    percent,
    cancellable: isOpCancellable(op),
  }
}

export function corraldFailureKind(code: string | undefined): CorraldFailureKind {
  switch ((code ?? '').trim().toLowerCase()) {
    case 'unsupported_os':
      return 'unsupported_os'
    case 'unsupported_arch':
      return 'unsupported_arch'
    case 'home_readonly':
      return 'home_readonly'
    case 'no_space':
      return 'no_space'
    case 'sftp_unavailable':
      return 'sftp_unavailable'
    case 'streamlocal_unavailable':
      return 'streamlocal_unavailable'
    case 'checksum_mismatch':
      return 'checksum_mismatch'
    case 'checksum_unverifiable':
      return 'checksum_unverifiable'
    case 'start_failed':
      return 'start_failed'
    case 'disconnected':
      return 'disconnected'
    case 'update_failed':
      return 'update_failed'
    case 'handoff_failed':
      return 'handoff_failed'
    case 'handoff_in_progress':
      return 'handoff_in_progress'
    case 'not_newer':
      return 'not_newer'
    case 'proto_mismatch':
      return 'proto_mismatch'
    case 'op_expired':
    case 'op_unknown':
    case 'corrald_unknown_result':
      return 'op_unknown'
    case 'stop_failed':
      return 'stop_failed'
    case 'partial':
      return 'partial'
    case 'removing':
      return 'removing'
    default:
      return 'other'
  }
}

export function degradedCaps(caps: Record<string, string> | null | undefined): string[] {
  if (!caps) return []
  return Object.entries(caps)
    .filter(([, v]) => v !== 'ok')
    .map(([k]) => k)
    .sort()
}

export function formatRssMb(rssKb: number | null | undefined): number | null {
  if (typeof rssKb !== 'number' || !Number.isFinite(rssKb) || rssKb <= 0) return null
  return Math.max(1, Math.round(rssKb / 1024))
}

export function otherUsersCount(users: CorraldUsers | null | undefined): number {
  if (!users) return 0
  const fromList = Array.isArray(users.others) ? users.others.length : 0
  const fromCount = typeof users.count === 'number' && users.count > 1 ? users.count - 1 : 0
  return Math.max(fromList, fromCount)
}

export function hasInstalledCorrald(status: CorraldStatus | null | undefined): boolean {
  return !!status && status.state !== 'off'
}

function shellQuote(arg: string): string {
  if (/^[a-zA-Z0-9_./~:-]+$/.test(arg)) return arg
  return `'${arg.replace(/'/g, `'\\''`)}'`
}

export function buildRemoveFilesCommand(left: CorraldLeftItem[]): string {
  const paths = left.map((x) => x.path.trim()).filter(Boolean)
  if (paths.length === 0) return DEFAULT_UNINSTALL_CMD
  return 'rm -rf -- ' + paths.map(shellQuote).join(' ')
}

export function buildStopCommand(pid?: number): string {
  if (typeof pid === 'number' && Number.isInteger(pid) && pid > 0) {
    return `kill ${pid}`
  }
  return DEFAULT_UNINSTALL_CMD
}

export function buildDiagnostics(status: CorraldStatus, hostName: string): string {
  const lines: string[] = []
  if (hostName) lines.push(`host: ${hostName}`)
  lines.push(`state: ${status.state}`)
  if (status.version) lines.push(`version: ${status.version}`)
  if (status.release) lines.push(`release: ${status.release}`)
  if (status.op) {
    const parts = [status.op.kind, status.op.id, status.op.state]
    if (status.op.step) parts.push(`step=${status.op.step}`)
    lines.push(`op: ${parts.filter(Boolean).join(' ')}`)
    if (status.op.error_code) lines.push(`op_error: ${status.op.error_code}`)
    if (status.op.detail) lines.push(`op_detail: ${status.op.detail}`)
    if (status.op.host_info) lines.push(`host_info: ${status.op.host_info}`)
  }
  if (status.error) {
    if (status.error.code) lines.push(`error: ${status.error.code}`)
    if (status.error.detail) lines.push(`detail: ${status.error.detail}`)
    if (status.error.os || status.error.arch) {
      lines.push(`system: ${[status.error.os, status.error.arch].filter(Boolean).join('/')}`)
    }
  }
  if (status.machine_id || status.error?.machine_id) {
    lines.push(`machine_id: ${status.machine_id ?? status.error?.machine_id}`)
  }
  return lines.join('\n')
}

// Pure state + op -> HostEdit section view model.
export function corraldSectionModel(
  status: CorraldStatus,
  opts?: { dismissedScopeVersion?: string },
): CorraldSectionModel {
  const poll = shouldPollCorrald(status)
  const op = status.op
  const activeOp = isOpActive(op) ? op : null
  const degraded = degradedCaps(status.caps)
  const rssMb = formatRssMb(status.running?.rss_kb)
  const uptimeSec =
    typeof status.running?.uptime_s === 'number' && status.running.uptime_s >= 0
      ? status.running.uptime_s
      : null
  const otherUsers = otherUsersCount(status.users)

  // Determine effective display mode.
  let mode: CorraldSectionMode
  if (status.admin_disabled) {
    mode = 'admin_disabled'
  } else if (activeOp?.kind === 'remove' || status.state === 'removing') {
    mode = 'removing'
  } else if (activeOp?.kind === 'install' || status.state === 'installing') {
    mode = 'installing'
  } else if (activeOp?.kind === 'update' || status.state === 'updating') {
    mode = 'updating'
  } else {
    mode = status.state
  }

  // Progress for active operations.
  let progress: CorraldProgressModel | null = null
  if (mode === 'installing') progress = opProgress(op, 'install')
  else if (mode === 'updating') progress = opProgress(op, 'update')
  else if (mode === 'removing') progress = opProgress(op, 'remove')

  // Scope change banner (shown when running/stopped/paused and not dismissed for this version+manifest_hash).
  const sc = status.scope_change
  const targetVer = sc?.target_version ?? status.gateway_version ?? ''
  const dismissTok = scopeDismissVersionToken(targetVer, sc?.manifest_hash)
  const scopeChange =
    !status.admin_disabled &&
    mode !== 'installing' &&
    mode !== 'updating' &&
    mode !== 'removing' &&
    mode !== 'off' &&
    sc &&
    Array.isArray(sc.added) &&
    sc.added.length > 0 &&
    !(opts?.dismissedScopeVersion && opts.dismissedScopeVersion === dismissTok)
      ? {
          targetVersion: targetVer,
          added: sc.added,
          summary: sc.summary,
          ...(sc.manifest_hash ? { manifestHash: sc.manifest_hash } : {}),
          ...(sc.base_manifest_hash ? { baseManifestHash: sc.base_manifest_hash } : {}),
        }
      : null

  // Remove outcomes (partial / stop_failed / remove_pending).
  let removeOutcome: CorraldRemoveOutcome | null = null
  const removeErrCode = status.error?.code ?? (op?.kind === 'remove' ? op.error_code : undefined)
  const removeResult = op?.kind === 'remove' ? op.result : undefined
  if (mode === 'remove_pending') {
    removeOutcome = { kind: 'remove_pending', cmd: DEFAULT_UNINSTALL_CMD }
  } else if (removeResult === 'partial' || corraldFailureKind(removeErrCode) === 'partial') {
    const left = op?.left ?? status.error?.left ?? []
    removeOutcome = { kind: 'partial', left, cmd: buildRemoveFilesCommand(left) }
  } else if (removeResult === 'stop_failed' || corraldFailureKind(removeErrCode) === 'stop_failed') {
    const pid = op?.pid ?? status.error?.pid ?? status.running?.pid
    removeOutcome = { kind: 'stop_failed', pid, cmd: buildStopCommand(pid) }
  }

  // Update failure notice (when rolled back to previous version and still running/stopped).
  let updateFailure: { targetVersion: string; fallbackVersion: string } | null = null
  if (
    (mode === 'running' || mode === 'stopped') &&
    (corraldFailureKind(status.error?.code) === 'update_failed' ||
      (op?.kind === 'update' && op.state === 'failed'))
  ) {
    updateFailure = {
      targetVersion: status.error?.target_version ?? status.gateway_version ?? '',
      fallbackVersion: status.error?.fallback_version ?? status.version ?? '',
    }
  }

  // General failure model (for error state, or failed install op while off).
  let failure: CorraldFailureModel | null = null
  if (!status.admin_disabled && !removeOutcome) {
    if (mode === 'error') {
      const code = status.error?.code || op?.error_code || 'other'
      failure = {
        kind: corraldFailureKind(code),
        code,
        message: status.error?.message,
        detail: status.error?.detail ?? op?.detail,
        os: status.error?.os,
        machineId: status.machine_id ?? status.error?.machine_id,
        left: status.error?.left ?? op?.left,
        pid: status.error?.pid ?? op?.pid,
        canCopyDiag: true,
      }
    } else if (mode === 'off' && ((op?.kind === 'install' && op.state === 'failed') || status.error)) {
      const code = status.error?.code || op?.error_code || 'other'
      failure = {
        kind: corraldFailureKind(code),
        code,
        message: status.error?.message,
        detail: status.error?.detail ?? op?.detail,
        os: status.error?.os,
        machineId: status.machine_id ?? status.error?.machine_id,
        left: status.error?.left ?? op?.left,
        pid: status.error?.pid ?? op?.pid,
        canCopyDiag: true,
      }
    }
  }

  // Allowed actions per mode.
  const actions: CorraldActionId[] = []
  switch (mode) {
    case 'admin_disabled':
      break
    case 'off':
      actions.push('enable')
      break
    case 'installing':
      if (progress?.cancellable) actions.push('cancel')
      break
    case 'running':
      actions.push('pause', 'remove')
      break
    case 'stopped':
      actions.push('remove')
      break
    case 'updating':
      break
    case 'paused':
      actions.push('resume', 'remove')
      break
    case 'lost':
      actions.push('remove')
      break
    case 'error':
      actions.push('retry', 'remove')
      break
    case 'removing':
      break
    case 'remove_pending':
      break
    case 'rebind':
      actions.push('rebind', 'remove')
      break
    case 'incompatible':
      actions.push('replace_gateway', 'remove')
      break
  }

  const showDetailsRows = mode === 'running'
  const showVersionRow =
    !!status.version &&
    (mode === 'running' ||
      mode === 'stopped' ||
      mode === 'updating' ||
      mode === 'paused' ||
      mode === 'lost' ||
      mode === 'incompatible')
  const showUsersRow = !!status.users && (mode === 'running' || mode === 'stopped')
  const showFiles =
    Array.isArray(status.files) &&
    status.files.length > 0 &&
    mode !== 'off' &&
    mode !== 'admin_disabled'
  const perfComparison =
    !status.admin_disabled &&
    (mode === 'running' || mode === 'stopped') &&
    Array.isArray(status.perf_comparison)
      ? status.perf_comparison.filter(
          (item) =>
            item &&
            typeof item.op === 'string' &&
            Number.isFinite(item.after_ms) &&
            Number.isFinite(item.before_ms) &&
            item.after_n >= 20 &&
            item.before_n >= 20,
        )
      : []

  const autoAddedScopes =
    !status.admin_disabled &&
    mode !== 'off' &&
    Array.isArray(status.auto_added_scopes)
      ? status.auto_added_scopes.filter(
          (entry) =>
            entry &&
            Array.isArray(entry.added) &&
            entry.added.length > 0 &&
            typeof entry.at === 'number' &&
            Number.isFinite(entry.at),
        )
      : []

  return {
    mode,
    poll,
    progress,
    scopeChange,
    degraded,
    updateFailure,
    failure,
    removeOutcome,
    actions,
    showDetailsRows,
    showVersionRow,
    showUsersRow,
    showReadmeLink: true,
    showChangelogLink: !status.admin_disabled,
    showFiles,
    perfComparison,
    autoAddedScopes,
    rssMb,
    uptimeSec,
    otherUsers,
  }
}

// Workbench status bar view model.
// Hidden while healthy & running; shown only when updating or degraded.
export function corraldStatusBarModel(status: CorraldStatus | null | undefined): CorraldStatusBarModel | null {
  if (!status || status.admin_disabled) return null
  if (status.state === 'updating' || (status.op?.kind === 'update' && isOpActive(status.op))) {
    return { kind: 'updating', version: status.version ?? '', degradedCaps: [] }
  }
  if (status.state === 'running') {
    const caps = degradedCaps(status.caps)
    if (caps.length === 0) return null
    return {
      kind: 'degraded',
      version: status.version ?? '',
      degradedCaps: caps,
    }
  }
  return null
}

// Resolve the compact status-bar label (never embedding the version string)
// and the hover tooltip (which carries affected caps and version when available).
export function corraldStatusBarTextKeys(model: CorraldStatusBarModel): CorraldStatusBarTextKeys {
  const version = model.version.trim()
  if (model.kind === 'updating') {
    return {
      labelKey: 'corrald.statusBarUpdating',
      titleKey: version ? 'corrald.statusBarTitleUpdating' : 'corrald.statusBarHint',
      version,
      degradedCaps: [],
    }
  }
  const caps = Array.isArray(model.degradedCaps) ? model.degradedCaps : []
  const titleKey =
    caps.length > 0
      ? version
        ? 'corrald.statusBarTitleSlower'
        : 'corrald.statusBarTitleSlowerNoVer'
      : 'corrald.statusBarHint'
  return {
    labelKey: 'corrald.statusBarSlower',
    titleKey,
    version,
    degradedCaps: caps,
  }
}

// Detect user-visible completion/error transitions between two polled snapshots.
export function detectCorraldTransition(
  prev: CorraldStatus | null,
  next: CorraldStatus,
): CorraldTransition | null {
  if (!prev) return null

  const wasInstalling = prev.state === 'installing' || (prev.op?.kind === 'install' && isOpActive(prev.op))
  const wasRemoving = prev.state === 'removing' || (prev.op?.kind === 'remove' && isOpActive(prev.op))
  const wasUpdating = prev.state === 'updating' || (prev.op?.kind === 'update' && isOpActive(prev.op))

  if (wasInstalling && !isOpActive(next.op) && next.state !== 'installing') {
    if (next.op?.kind === 'install' && next.op.state === 'cancelled') {
      return { type: 'install_cancelled' }
    }
    if (next.state === 'running' || (next.op?.kind === 'install' && next.op.state === 'done')) {
      return { type: 'enabled', version: next.version ?? '', agentsCount: next.agents_count }
    }
    if (next.state === 'error' || (next.op?.kind === 'install' && next.op.state === 'failed') || next.error) {
      return {
        type: 'install_failed',
        code: next.error?.code ?? next.op?.error_code ?? 'other',
        detail: next.error?.detail ?? next.op?.detail,
      }
    }
  }

  if (wasRemoving && !isOpActive(next.op) && next.state !== 'removing') {
    if (next.state === 'remove_pending' || next.op?.result === 'pending') {
      return { type: 'remove_pending', cmd: DEFAULT_UNINSTALL_CMD }
    }
    const removeCode = next.error?.code ?? next.op?.error_code
    if (next.op?.result === 'partial' || corraldFailureKind(removeCode) === 'partial') {
      const left = next.op?.left ?? next.error?.left ?? []
      return { type: 'remove_partial', left, cmd: buildRemoveFilesCommand(left) }
    }
    if (next.op?.result === 'stop_failed' || corraldFailureKind(removeCode) === 'stop_failed') {
      const pid = next.op?.pid ?? next.error?.pid ?? next.running?.pid ?? 0
      return { type: 'remove_stop_failed', pid, cmd: buildStopCommand(pid) }
    }
    if (
      next.state === 'off' &&
      !next.error &&
      next.op?.state !== 'failed' &&
      (!next.op?.result || next.op.result === 'removed')
    ) {
      return { type: 'removed' }
    }
  }

  if (wasUpdating && !isOpActive(next.op) && next.state !== 'updating') {
    const failed =
      corraldFailureKind(next.error?.code) === 'update_failed' ||
      (next.op?.kind === 'update' && next.op.state === 'failed') ||
      next.state === 'error'
    if (!failed && (next.state === 'running' || (next.op?.kind === 'update' && next.op.state === 'done'))) {
      return { type: 'updated', version: next.version ?? '' }
    }
  }

  if (prev.state !== 'lost' && next.state === 'lost') {
    return { type: 'lost' }
  }
  if (prev.state !== 'error' && next.state === 'error' && !wasInstalling && !wasRemoving) {
    return { type: 'error', code: next.error?.code ?? next.op?.error_code ?? 'other' }
  }

  return null
}

// Classify the response of DELETE /api/hosts/{id} with optional corrald cleanup.
export function classifyDeleteHostResult(
  res: DeleteHostResult | null | undefined,
  requestedRemoveCorrald: boolean,
): DeleteHostOutcome {
  if (!requestedRemoveCorrald || !res) return { outcome: 'done' }
  const c = res.corrald
  if (res.reachable === false || c?.state === 'unreachable') {
    return { outcome: 'unreachable', cmd: c?.uninstall_cmd || DEFAULT_UNINSTALL_CMD }
  }
  if (c?.state === 'partial') {
    const left = c.left ?? []
    return { outcome: 'partial', left, cmd: buildRemoveFilesCommand(left) }
  }
  if (c?.state === 'stop_failed') {
    const pid = c.pid ?? 0
    return { outcome: 'stop_failed', pid, cmd: buildStopCommand(pid) }
  }
  if (c?.state === 'remove_pending') {
    return { outcome: 'remove_pending', cmd: c.uninstall_cmd || DEFAULT_UNINSTALL_CMD }
  }
  if (c?.state === 'removed') {
    return { outcome: 'removed' }
  }
  return { outcome: 'done' }
}

// Classify both corrald and VS Code remote cleanup results from DELETE /api/hosts/{id}
// so VS Code stop/remove failures are never silently dropped.
export function classifyDeleteHostCleanup(
  res: DeleteHostResult | null | undefined,
  opts: DeleteHostOptions,
): DeleteHostCleanupSummary {
  const corrald = classifyDeleteHostResult(res, opts.remove_corrald)
  const corraldFailed =
    corrald.outcome === 'unreachable' ||
    corrald.outcome === 'partial' ||
    corrald.outcome === 'stop_failed' ||
    corrald.outcome === 'remove_pending'

  let vscode: VscodeCleanupOutcome = { status: 'none' }
  if ((opts.stop_vscode || opts.remove_vscode) && res) {
    const action: 'stop' | 'remove' = opts.remove_vscode ? 'remove' : 'stop'
    const v = res.vscode
    const err = typeof v?.error === 'string' ? v.error.trim() : ''
    const ok = action === 'remove' ? !!v?.removed && !err : !!v?.stopped && !err
    if (ok) {
      vscode = { status: action === 'remove' ? 'removed' : 'stopped' }
    } else {
      const unreachable = res.reachable === false || err === 'unreachable'
      vscode = {
        status: 'failed',
        action,
        reason: err || (unreachable ? 'unreachable' : 'failed'),
        unreachable,
        cmd: action === 'remove' ? VSCODE_REMOVE_CMD : VSCODE_STOP_CMD,
      }
    }
  }

  return {
    corrald,
    vscode,
    hasFailure: corraldFailed || vscode.status === 'failed',
  }
}

// Format measured latency in milliseconds as seconds for comparison rows
// (e.g. 300 ms -> "0.3", 1900 ms -> "1.9"; sub-0.1 s values keep two decimals).
export function formatPerfSeconds(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '0.0'
  const s = ms / 1000
  if (s < 0.095) return s.toFixed(2)
  return s.toFixed(1)
}

function compareVersionStrings(a: string, b: string): number {
  const norm = (v: string) =>
    v
      .trim()
      .replace(/^v/, '')
      .split('-')[0]
      .split('.')
      .map((p) => Number.parseInt(p, 10))
  const pa = norm(a)
  const pb = norm(b)
  const n = Math.max(pa.length, pb.length)
  for (let i = 0; i < n; i++) {
    const va = Number.isFinite(pa[i]) ? pa[i] : 0
    const vb = Number.isFinite(pb[i]) ? pb[i] : 0
    if (va !== vb) return va - vb
  }
  return a.localeCompare(b)
}

function isNewerUpdateNotice(a: CorraldUpdateNotice, b: CorraldUpdateNotice): boolean {
  if (a.new_release !== b.new_release) return a.new_release > b.new_release
  if (a.new_version !== b.new_version) {
    const cmp = compareVersionStrings(a.new_version, b.new_version)
    if (cmp !== 0) return cmp > 0
  }
  if (a.created_at !== b.created_at) return a.created_at > b.created_at
  return a.id > b.id
}

export const CORRALD_UPDATE_DEDUPE_WINDOW_SEC = 24 * 60 * 60

const MIN_RELEASE_BUILD_TS = 1577836800 // 2020-01-01T00:00:00Z
const EN_SHORT_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'] as const

export interface CorraldBuildDate {
  year: number
  month: number
  day: number
}

function isValidCalendarDate(year: number, month: number, day: number): boolean {
  if (year < 2020 || year > 2100 || month < 1 || month > 12 || day < 1 || day > 31) return false
  const d = new Date(Date.UTC(year, month - 1, day))
  return d.getUTCFullYear() === year && d.getUTCMonth() === month - 1 && d.getUTCDate() === day
}

// Extract the build calendar date from a full corrald version stamp
// (e.g. "v0.2.0-workbench-20261216-053000-abcdef12" or "2026-12-16") or from
// a Unix-second build release timestamp. Returns null when neither carries a
// real date so callers fall back to the full version string without guessing.
export function extractCorraldBuildDate(version: string, newRelease?: number): CorraldBuildDate | null {
  const v = (version || '').trim()
  if (v) {
    const compact = /-(\d{4})(\d{2})(\d{2})(?:-\d{6})?(?:-|$)/.exec(v)
    if (compact) {
      const year = Number(compact[1])
      const month = Number(compact[2])
      const day = Number(compact[3])
      if (isValidCalendarDate(year, month, day)) return { year, month, day }
    }
    const dashed = /(?:^|[^\d])(\d{4})-(\d{2})-(\d{2})(?:[^\d]|$)/.exec(v)
    if (dashed) {
      const year = Number(dashed[1])
      const month = Number(dashed[2])
      const day = Number(dashed[3])
      if (isValidCalendarDate(year, month, day)) return { year, month, day }
    }
  }
  if (typeof newRelease === 'number' && Number.isFinite(newRelease) && newRelease >= MIN_RELEASE_BUILD_TS) {
    const d = new Date(newRelease * 1000)
    const year = d.getFullYear()
    const month = d.getMonth() + 1
    const day = d.getDate()
    if (isValidCalendarDate(year, month, day)) return { year, month, day }
  }
  return null
}

// Format either the localized build date label ("12 月 16 日的版本" / "Dec 16 build")
// or the full unmodified version string when no build date is present.
export function formatCorraldBuildLabel(
  version: string,
  newRelease?: number,
  lang = 'zh-CN',
  nowYear = new Date().getFullYear(),
): string {
  const date = extractCorraldBuildDate(version, newRelease)
  if (!date) return (version || '').trim()
  const isZh = lang.toLowerCase().startsWith('zh')
  if (isZh) {
    return date.year !== nowYear
      ? `${date.year} 年 ${date.month} 月 ${date.day} 日的版本`
      : `${date.month} 月 ${date.day} 日的版本`
  }
  const mon = EN_SHORT_MONTHS[date.month - 1]
  return date.year !== nowYear ? `${mon} ${date.day}, ${date.year} build` : `${mon} ${date.day} build`
}

export function formatCorraldUpdatedBody(
  hostLabel: string,
  version: string,
  newRelease?: number,
  lang = 'zh-CN',
  nowYear = new Date().getFullYear(),
): string {
  const buildLabel = formatCorraldBuildLabel(version, newRelease, lang, nowYear)
  if (!buildLabel) return hostLabel
  return hostLabel ? `${hostLabel} · ${buildLabel}` : buildLabel
}

// Format the body line for a single- or multi-host success update notice.
// For a single host, shows host + build date (or full version string if undated).
// For multiple hosts, includes the build date only when every host's latest
// surviving notice shares the exact same calendar build date; when dates differ
// (or any host lacks a build date), returns only hostLabel ("{n} 台主机" / "{n} hosts").
export function formatCorraldMergedUpdatedBody(
  hostLabel: string,
  notices: readonly CorraldUpdateNotice[],
  fallbackVersion: string,
  fallbackRelease?: number,
  lang = 'zh-CN',
  nowYear = new Date().getFullYear(),
): string {
  const { kept } = dedupeCorraldUpdateNoticesByHost(notices)
  const latestByHost = new Map<number, CorraldUpdateNotice>()
  for (const item of kept) {
    const n = item.notice
    if (!n.success) continue
    const hostKey = n.host_id > 0 ? n.host_id : -n.id
    const prev = latestByHost.get(hostKey)
    if (!prev || isNewerUpdateNotice(n, prev)) {
      latestByHost.set(hostKey, n)
    }
  }
  const latestPerHost = [...latestByHost.values()]
  if (latestPerHost.length <= 1) {
    const one = latestPerHost[0]
    return formatCorraldUpdatedBody(
      hostLabel,
      one?.new_version || fallbackVersion,
      one?.new_release ?? fallbackRelease,
      lang,
      nowYear,
    )
  }
  const firstDate = extractCorraldBuildDate(latestPerHost[0].new_version, latestPerHost[0].new_release)
  if (!firstDate) return hostLabel
  for (let i = 1; i < latestPerHost.length; i++) {
    const d = extractCorraldBuildDate(latestPerHost[i].new_version, latestPerHost[i].new_release)
    if (!d || d.year !== firstDate.year || d.month !== firstDate.month || d.day !== firstDate.day) {
      return hostLabel
    }
  }
  return formatCorraldUpdatedBody(
    hostLabel,
    latestPerHost[0].new_version,
    latestPerHost[0].new_release,
    lang,
    nowYear,
  )
}

export interface RebuiltQueuedNotices {
  successNotices: CorraldUpdateNotice[]
  failureGroups: Array<{ failure: CorraldUpdateNotice; notices: CorraldUpdateNotice[] }>
}

// Re-group surviving notices of a queued toast after cross-tab partial seen
// confirmation so each host's outcome (success vs failure) is determined by its
// newest surviving notice rather than taking remaining[0].
export function regroupSurvivingCorraldNotices(
  notices: readonly CorraldUpdateNotice[],
  confirmedIds: ReadonlySet<number>,
): RebuiltQueuedNotices {
  const remaining = notices.filter(
    (n) => n && typeof n.id === 'number' && !confirmedIds.has(n.id),
  )
  if (remaining.length === 0) return { successNotices: [], failureGroups: [] }
  const grouped = groupCorraldUpdateNotices(remaining)
  const byId = new Map<number, CorraldUpdateNotice>()
  for (const n of remaining) byId.set(n.id, n)

  const successNotices = grouped.mergedSuccess
    ? grouped.mergedSuccess.ids
        .map((id) => byId.get(id))
        .filter((n): n is CorraldUpdateNotice => Boolean(n))
    : []

  const failureGroups = grouped.failures.map((failure) => {
    const coveredIds = grouped.failureIdsByNoticeId?.[failure.id] ?? [failure.id]
    const covered = coveredIds
      .map((id) => byId.get(id))
      .filter((n): n is CorraldUpdateNotice => Boolean(n))
    return {
      failure,
      notices: covered.length > 0 ? covered : [failure],
    }
  })

  return { successNotices, failureGroups }
}

export interface MergeCorraldUpdatePoolOptions {
  windowSec?: number
  queuedPreservedSeenIds?: readonly (ReadonlySet<number> | undefined)[]
}

// Keep only the single chronologically newest notice per host from a shown
// toast before merging so superseded older outcomes (such as an earlier failure
// on the same host) can never be resurrected when another host updates.
function latestNoticePerHost(notices: readonly CorraldUpdateNotice[]): CorraldUpdateNotice[] {
  const byHost = new Map<number, CorraldUpdateNotice>()
  for (const n of notices) {
    if (!n || typeof n.id !== 'number') continue
    const hostKey = n.host_id > 0 ? n.host_id : -n.id
    const prev = byHost.get(hostKey)
    if (!prev || isChronologicallyNewerNotice(n, prev)) {
      byHost.set(hostKey, n)
    }
  }
  return [...byHost.values()]
}

// Combine incoming unseen notices with any overlapping (same-host within 24h)
// queued or currently visible toasts so updates for one host replace that host's
// prior notice without dropping other hosts that shared a merged visible toast.
export function mergeCorraldUpdatePool(
  queuedEntries: readonly (readonly CorraldUpdateNotice[])[],
  shownEntries: readonly (readonly CorraldUpdateNotice[])[],
  freshStandard: readonly CorraldUpdateNotice[],
  confirmedSeenIds: ReadonlySet<number>,
  windowOrOpts: number | MergeCorraldUpdatePoolOptions = CORRALD_UPDATE_DEDUPE_WINDOW_SEC,
): {
  mergedPool: CorraldUpdateNotice[]
  preservedSeenIds: Set<number>
  consumedQueuedIndices: number[]
  consumedShownIndices: number[]
} {
  const windowSec =
    typeof windowOrOpts === 'number'
      ? windowOrOpts
      : (windowOrOpts.windowSec ?? CORRALD_UPDATE_DEDUPE_WINDOW_SEC)
  const queuedPreserved =
    typeof windowOrOpts === 'number' ? undefined : windowOrOpts.queuedPreservedSeenIds

  const overlapsWithin24h = (
    existing: readonly CorraldUpdateNotice[],
    incoming: readonly CorraldUpdateNotice[],
  ) =>
    existing.some(
      (oldN) =>
        oldN.host_id > 0 &&
        incoming.some(
          (newN) => newN.host_id === oldN.host_id && areNoticesWithinWindow(oldN, newN, windowSec),
        ),
    )

  const mergedPool: CorraldUpdateNotice[] = []
  const seenInPool = new Set<number>()
  const preservedSeenIds = new Set<number>()
  const consumedQueuedIndices: number[] = []
  const consumedShownIndices: number[] = []

  for (let i = 0; i < queuedEntries.length; i++) {
    const entry = queuedEntries[i]
    if (!overlapsWithin24h(entry, freshStandard)) continue
    consumedQueuedIndices.push(i)
    const entryPreserved = queuedPreserved?.[i]
    for (const n of entry) {
      if (seenInPool.has(n.id)) continue
      if (!confirmedSeenIds.has(n.id)) {
        seenInPool.add(n.id)
        mergedPool.push(n)
      } else if (entryPreserved?.has(n.id)) {
        const supersededByFresh =
          n.host_id > 0 &&
          freshStandard.some(
            (newN) => newN.host_id === n.host_id && areNoticesWithinWindow(n, newN, windowSec),
          )
        if (!supersededByFresh) {
          seenInPool.add(n.id)
          mergedPool.push(n)
          preservedSeenIds.add(n.id)
        }
      }
    }
  }

  for (const n of freshStandard) {
    if (!seenInPool.has(n.id)) {
      seenInPool.add(n.id)
      mergedPool.push(n)
    }
  }

  for (let i = 0; i < shownEntries.length; i++) {
    const latestEntry = latestNoticePerHost(shownEntries[i])
    if (!overlapsWithin24h(latestEntry, mergedPool)) continue
    consumedShownIndices.push(i)
    for (const oldN of latestEntry) {
      const superseded =
        oldN.host_id > 0 &&
        mergedPool.some(
          (newN) => newN.host_id === oldN.host_id && areNoticesWithinWindow(oldN, newN, windowSec),
        )
      if (!superseded && !seenInPool.has(oldN.id)) {
        seenInPool.add(oldN.id)
        mergedPool.push(oldN)
        preservedSeenIds.add(oldN.id)
      }
    }
  }

  return { mergedPool, preservedSeenIds, consumedQueuedIndices, consumedShownIndices }
}

function isChronologicallyNewerNotice(a: CorraldUpdateNotice, b: CorraldUpdateNotice): boolean {
  if (a.created_at !== b.created_at) return a.created_at > b.created_at
  return isNewerUpdateNotice(a, b)
}

export function areNoticesWithinWindow(a: CorraldUpdateNotice, b: CorraldUpdateNotice, windowSec = CORRALD_UPDATE_DEDUPE_WINDOW_SEC): boolean {
  if (!a.created_at || !b.created_at) return true
  return Math.abs(a.created_at - b.created_at) <= windowSec
}

export interface DeduplicatedCorraldNotice {
  notice: CorraldUpdateNotice
  ids: number[]
}

// Deduplicate multiple updates for the same host within 24 hours: keep only the
// latest notice for display, while preserving every superseded notice ID so
// mark-seen rules remain unchanged.
export function dedupeCorraldUpdateNoticesByHost(
  notices: readonly CorraldUpdateNotice[],
  windowSec = CORRALD_UPDATE_DEDUPE_WINDOW_SEC,
): { kept: DeduplicatedCorraldNotice[]; allIds: number[] } {
  const allIds: number[] = []
  const byHost = new Map<number, CorraldUpdateNotice[]>()
  for (const n of notices) {
    if (!n || typeof n.id !== 'number') continue
    allIds.push(n.id)
    const hostKey = n.host_id > 0 ? n.host_id : -n.id
    const list = byHost.get(hostKey)
    if (list) list.push(n)
    else byHost.set(hostKey, [n])
  }

  const kept: DeduplicatedCorraldNotice[] = []
  for (const list of byHost.values()) {
    // Sort newest-first so each head captures older notices within windowSec.
    const sorted = [...list].sort((a, b) => (isChronologicallyNewerNotice(a, b) ? -1 : isChronologicallyNewerNotice(b, a) ? 1 : 0))
    const hostBuckets: DeduplicatedCorraldNotice[] = []
    for (const n of sorted) {
      const bucket = hostBuckets.find((b) => areNoticesWithinWindow(b.notice, n, windowSec))
      if (bucket) {
        bucket.ids.push(n.id)
      } else {
        hostBuckets.push({ notice: n, ids: [n.id] })
      }
    }
    // Restore ascending chronological order among surviving buckets (>24h apart).
    hostBuckets.reverse()
    for (const b of hostBuckets) {
      // Keep IDs in original ascending notice order for stable deterministic arrays.
      const idSet = new Set(b.ids)
      b.ids = list.filter((x) => idSet.has(x.id)).map((x) => x.id)
      kept.push(b)
    }
  }
  return { kept, allIds }
}

// Merge all unseen successful update notices into one summary notice (showing
// the newest target version and distinct host count), while deduplicating
// same-host updates within 24 hours so only the latest outcome survives and
// superseded IDs are still marked seen together.
export function groupCorraldUpdateNotices(notices: CorraldUpdateNotice[]): GroupedCorraldUpdateNotices {
  const { kept, allIds } = dedupeCorraldUpdateNoticesByHost(notices)
  const successIdSet = new Set<number>()
  const successHosts = new Set<number>()
  let latestSuccess: CorraldUpdateNotice | null = null
  const failures: CorraldUpdateNotice[] = []
  const failureIdsByNoticeId: Record<number, number[]> = {}

  for (const item of kept) {
    const n = item.notice
    if (n.success) {
      for (const id of item.ids) successIdSet.add(id)
      successHosts.add(n.host_id > 0 ? n.host_id : -n.id)
      if (!latestSuccess || isNewerUpdateNotice(n, latestSuccess)) {
        latestSuccess = n
      }
    } else {
      failures.push(n)
      failureIdsByNoticeId[n.id] = item.ids
    }
  }

  // Preserve input order of success IDs.
  const successIds = allIds.filter((id) => successIdSet.has(id))

  return {
    mergedSuccess: latestSuccess
      ? {
          version: latestSuccess.new_version || '',
          hostCount: successHosts.size,
          ids: successIds,
        }
      : null,
    failures,
    failureIdsByNoticeId,
    allIds,
  }
}

export interface CorraldNoticeFetcherDeps {
  fetchNotices: (signal: AbortSignal) => Promise<CorraldUpdateNotice[]>
  markSeen: (ids: number[]) => Promise<void> | void
  onNotices: (grouped: GroupedCorraldUpdateNotices) => void
  onError?: (err: unknown) => void
  // Optional synchronous reader for the latest rendered userId (e.g. from a
  // React render-time ref) so responses resolving after an account switch
  // render but before useEffect runs are still rejected immediately.
  getCurrentUserId?: () => number | undefined
}

export interface CorraldNoticeFetcher {
  setUser: (userId?: number) => void
  check: () => Promise<void>
  dispose: () => void
}

// Manages unseen corrald update notice requests with per-account cancellation
// and post-response user verification so switching or signing out of an account
// immediately aborts any in-flight fetch and never displays or marks seen
// notices belonging to a previous user.
export function createCorraldNoticeFetcher(deps: CorraldNoticeFetcherDeps): CorraldNoticeFetcher {
  let activeUserId: number | undefined = undefined
  let generation = 0
  let activeController: AbortController | null = null
  let activeReqUser: number | undefined = undefined
  const shownIds = new Set<number>()

  const abortActive = () => {
    if (activeController) {
      activeController.abort()
      activeController = null
      activeReqUser = undefined
    }
  }

  return {
    setUser(userId?: number) {
      if (activeUserId === userId) return
      activeUserId = userId
      generation++
      abortActive()
      shownIds.clear()
    },

    async check() {
      const reqUser = deps.getCurrentUserId ? deps.getCurrentUserId() : activeUserId
      if (!reqUser || reqUser !== activeUserId) return
      if (activeController && activeReqUser === reqUser) return

      abortActive()
      const ctl = new AbortController()
      const reqGen = ++generation
      activeController = ctl
      activeReqUser = reqUser

      const isStale = () =>
        ctl.signal.aborted ||
        activeUserId !== reqUser ||
        generation !== reqGen ||
        (deps.getCurrentUserId !== undefined && deps.getCurrentUserId() !== reqUser)

      try {
        const raw = await deps.fetchNotices(ctl.signal)
        if (isStale()) {
          return
        }
        const fresh = raw.filter((n) => !shownIds.has(n.id))
        if (fresh.length === 0) return

        const grouped = groupCorraldUpdateNotices(fresh)
        if (grouped.allIds.length === 0) return

        for (const id of grouped.allIds) {
          shownIds.add(id)
        }
        void Promise.resolve(deps.markSeen(grouped.allIds)).catch(() => {})
        deps.onNotices(grouped)
      } catch (err) {
        if (isStale()) {
          return
        }
        deps.onError?.(err)
      } finally {
        if (activeController === ctl) {
          activeController = null
          activeReqUser = undefined
        }
      }
    },

    dispose() {
      generation++
      abortActive()
    },
  }
}

export type CorraldHintReason = 'ssh_session_full'
export type CorraldHintOp = 'status' | 'log' | 'both'

export interface CorraldHint {
  host_id: number
  host_name: string
  reason: CorraldHintReason
  op: CorraldHintOp
  count: number
  last_at: number
  generation?: number
  claimed?: boolean
}

export interface CorraldHintResponse {
  hint: CorraldHint | null
  generation: number
}

export type CorraldHintMessageKey =
  | 'corrald.hint.sshSessionStatus'
  | 'corrald.hint.sshSessionStatusOne'
  | 'corrald.hint.sshSessionLog'
  | 'corrald.hint.sshSessionLogOne'
  | 'corrald.hint.sshSessionBoth'
  | 'corrald.hint.sshSessionBothOne'

// Map a gateway CorraldHint payload to its exact i18n copy key.
export function corraldHintMessageKey(hint: CorraldHint): CorraldHintMessageKey {
  const single = hint.count <= 1
  if (hint.op === 'log') {
    return single ? 'corrald.hint.sshSessionLogOne' : 'corrald.hint.sshSessionLog'
  }
  if (hint.op === 'both') {
    return single ? 'corrald.hint.sshSessionBothOne' : 'corrald.hint.sshSessionBoth'
  }
  return single ? 'corrald.hint.sshSessionStatusOne' : 'corrald.hint.sshSessionStatus'
}

// Reports whether a host's known CorraldStatus is eligible to display the
// contextual hint bar (must be off, not admin-disabled, no active op, and not
// blocked by an unsupported OS/arch install failure).
export function isCorraldStatusHintEligible(status: CorraldStatus | null | undefined): boolean {
  if (!status) return true
  if (status.admin_disabled) return false
  if (status.state !== 'off') return false
  if (isOpActive(status.op)) return false
  const errCode =
    status.error?.code ??
    (status.op?.kind === 'install' && status.op.state === 'failed' ? status.op.error_code : undefined)
  if (errCode === 'unsupported_os' || errCode === 'unsupported_arch') return false
  return true
}

// Local pre-claim eligibility check for a hint offered by the gateway.
// Enforces master switch enabled, admin policy allowed, valid hint payload, and
// that any known corrald status for the host is still off and enableable.
export function canClaimCorraldHint(
  hint: CorraldHint | null,
  opts: {
    masterEnabled: boolean
    adminDisabled?: boolean
    hostStatus?: CorraldStatus | null
    hostUnavailable?: boolean
  },
): boolean {
  if (!hint || hint.claimed || !opts.masterEnabled || opts.adminDisabled) return false
  if (hint.host_id <= 0 || hint.count <= 0) return false
  if (opts.hostUnavailable) return false
  if (opts.hostStatus && !isCorraldStatusHintEligible(opts.hostStatus)) return false
  return true
}

export interface CorraldHintCachedStatus {
  status: CorraldStatus | null
  unavailable?: boolean
}

export interface CorraldHintControllerState {
  // Non-null ONLY after claimShown resolved with true while the host stays
  // eligible and the banner slot remains mounted.
  displayedHint: CorraldHint | null
  // Non-null when the server offered an eligible hint that has not yet been
  // claimed (used to mount the invisible claim slot inside AgentList and to
  // subscribe to live host corrald status updates).
  candidateHint: CorraldHint | null
  pendingDismissCount: number
}

export interface CorraldHintControllerDeps {
  claimShown: (hostId: number, generation: number) => Promise<boolean>
  dismiss: (hostId: number, generation: number) => Promise<void>
  readCachedStatus: (hostId: number) => CorraldHintCachedStatus | undefined
  isPermanentError?: (err: unknown) => boolean
  backoffMs?: readonly number[]
  schedule?: (fn: () => void, delayMs: number) => unknown
  cancelSchedule?: (handle: unknown) => void
  onChange?: (state: CorraldHintControllerState) => void
}

export interface CorraldHintController {
  setUser(userId?: number): void
  setMasterEnabled(enabled: boolean): void
  setAdminDisabled(disabled: boolean): void
  getState(): CorraldHintControllerState
  receiveServerHint(hint: CorraldHint | null, serverGen: number): void
  onHostStatus(hostId: number, status: CorraldStatus | null, unavailable?: boolean): void
  onSlotMounted(): void
  onSlotUnmounted(): void
  closeDisplayed(): void
  hideHost(hostId: number): void
  dismiss(hint: CorraldHint): void
  flushPendingDismisses(): Promise<void>
  dispose(): void
}

const DEFAULT_DISMISS_RETRY_BACKOFF_MS = [1000, 3000, 9000]

// Pure in-memory claim-before-display controller for contextual corrald hints.
// The server is the sole record of "shown": a hint is rendered only after
// POST /hint/shown returns { claimed: true }. No browser storage is read or
// written. Dismiss retries stay strictly in memory with backoff.
export function createCorraldHintController(deps: CorraldHintControllerDeps): CorraldHintController {
  const backoff = deps.backoffMs && deps.backoffMs.length > 0 ? [...deps.backoffMs] : DEFAULT_DISMISS_RETRY_BACKOFF_MS
  const schedule = deps.schedule ?? ((fn: () => void, ms: number) => setTimeout(fn, ms))
  const cancelSchedule = deps.cancelSchedule ?? ((h: unknown) => clearTimeout(h as ReturnType<typeof setTimeout>))

  let activeUserId: number | undefined = undefined
  let masterEnabled = true
  let adminDisabled = false
  let serverGeneration = 0
  let epoch = 0
  let claimSeq = 0
  let slotMounts = 0
  let candidateHint: CorraldHint | null = null
  let displayedHint: CorraldHint | null = null
  let claimInFlight: { hostId: number; generation: number; seq: number } | null = null
  // Host IDs claimed by THIS page in the current user & generation (added only
  // when this page's own claim POST returns claimed:true).
  const claimedByPage = new Set<number>()

  const pendingDismisses = new Map<number, { hostId: number; generation: number }>()
  const dismissInFlight = new Set<number>()
  const dismissRetryCounts = new Map<number, number>()
  const dismissRetryTimers = new Map<number, unknown>()

  const getState = (): CorraldHintControllerState => ({
    displayedHint,
    candidateHint,
    pendingDismissCount: pendingDismisses.size,
  })

  const notify = () => {
    deps.onChange?.(getState())
  }

  const clearDismissTimer = (hostId: number) => {
    const handle = dismissRetryTimers.get(hostId)
    if (handle !== undefined) {
      cancelSchedule(handle)
      dismissRetryTimers.delete(hostId)
    }
  }

  const clearAllDismisses = () => {
    for (const handle of dismissRetryTimers.values()) {
      cancelSchedule(handle)
    }
    dismissRetryTimers.clear()
    dismissRetryCounts.clear()
    dismissInFlight.clear()
    pendingDismisses.clear()
  }

  const cancelClaim = () => {
    if (claimInFlight !== null) {
      claimSeq++
      claimInFlight = null
    }
  }

  const isHostStillEligible = (hint: CorraldHint): boolean => {
    const cached = deps.readCachedStatus(hint.host_id)
    return canClaimCorraldHint(
      { ...hint, claimed: false },
      {
        masterEnabled,
        adminDisabled,
        hostStatus: cached?.status,
        hostUnavailable: cached?.unavailable,
      },
    )
  }

  const tryClaim = () => {
    if (!activeUserId || !masterEnabled || adminDisabled) return
    if (slotMounts <= 0) return
    if (displayedHint !== null) return
    if (!candidateHint) return
    if (claimInFlight !== null) return

    const h = candidateHint
    // Never claim an already-claimed hint, and re-check latest cached corrald
    // status immediately before claiming.
    if (h.claimed || !isHostStillEligible(h)) {
      candidateHint = null
      notify()
      return
    }

    const gen = h.generation ?? serverGeneration
    const mySeq = ++claimSeq
    const myEpoch = epoch
    claimInFlight = { hostId: h.host_id, generation: gen, seq: mySeq }

    void (async () => {
      let claimed = false
      try {
        claimed = await deps.claimShown(h.host_id, gen)
      } catch {
        claimed = false
      }
      if (myEpoch !== epoch || mySeq !== claimSeq) return
      claimInFlight = null
      if (!claimed || slotMounts <= 0 || !isHostStillEligible(h)) {
        candidateHint = null
        notify()
        return
      }
      claimedByPage.add(h.host_id)
      candidateHint = null
      displayedHint = h
      notify()
    })()
  }

  const attemptDismiss = async (hostId: number, fromFlush: boolean): Promise<void> => {
    const reqEpoch = epoch
    const op = pendingDismisses.get(hostId)
    if (!op || !activeUserId) return
    if (dismissInFlight.has(hostId)) return

    clearDismissTimer(hostId)
    dismissInFlight.add(hostId)
    try {
      await deps.dismiss(op.hostId, op.generation)
      if (reqEpoch !== epoch) return
      const cur = pendingDismisses.get(hostId)
      if (cur && cur.generation === op.generation) {
        pendingDismisses.delete(hostId)
        dismissRetryCounts.delete(hostId)
        notify()
      }
    } catch (err) {
      if (reqEpoch !== epoch) return
      if (deps.isPermanentError?.(err)) {
        const cur = pendingDismisses.get(hostId)
        if (cur && cur.generation === op.generation) {
          pendingDismisses.delete(hostId)
          dismissRetryCounts.delete(hostId)
          notify()
        }
        return
      }
      if (!fromFlush) {
        const count = dismissRetryCounts.get(hostId) ?? 0
        if (count < backoff.length) {
          dismissRetryCounts.set(hostId, count + 1)
          const delay = backoff[count]
          const handle = schedule(() => {
            dismissRetryTimers.delete(hostId)
            if (reqEpoch !== epoch) return
            void attemptDismiss(hostId, false)
          }, delay)
          dismissRetryTimers.set(hostId, handle)
        }
      }
    } finally {
      dismissInFlight.delete(hostId)
    }
  }

  const hideHost = (hostId: number) => {
    if (hostId <= 0) return
    claimedByPage.delete(hostId)
    let changed = false
    if (candidateHint?.host_id === hostId) {
      candidateHint = null
      changed = true
    }
    if (displayedHint?.host_id === hostId) {
      displayedHint = null
      changed = true
    }
    if (claimInFlight?.hostId === hostId) {
      cancelClaim()
    }
    if (changed) notify()
  }

  const flushPendingDismisses = async () => {
    const ids = [...pendingDismisses.keys()]
    await Promise.all(ids.map((id) => attemptDismiss(id, true)))
  }

  return {
    setUser(userId?: number) {
      if (activeUserId === userId) return
      activeUserId = userId
      epoch++
      cancelClaim()
      clearAllDismisses()
      claimedByPage.clear()
      adminDisabled = false
      serverGeneration = 0
      candidateHint = null
      displayedHint = null
      notify()
    },

    setMasterEnabled(enabled: boolean) {
      if (masterEnabled === enabled) return
      masterEnabled = enabled
      if (!enabled) {
        cancelClaim()
        claimedByPage.clear()
        if (candidateHint !== null || displayedHint !== null) {
          candidateHint = null
          displayedHint = null
          notify()
        }
      }
    },

    setAdminDisabled(disabled: boolean) {
      if (adminDisabled === disabled) return
      adminDisabled = disabled
      if (disabled) {
        cancelClaim()
        claimedByPage.clear()
        if (candidateHint !== null || displayedHint !== null) {
          candidateHint = null
          displayedHint = null
          notify()
        }
      }
    },

    getState,

    receiveServerHint(hint: CorraldHint | null, serverGen: number) {
      if (!activeUserId) return
      let changed = false

      if (Number.isFinite(serverGen) && serverGen >= 0) {
        if (serverGen > serverGeneration) {
          serverGeneration = serverGen
          claimedByPage.clear()
          for (const [hostId, op] of pendingDismisses) {
            if (op.generation < serverGen) {
              pendingDismisses.delete(hostId)
              clearDismissTimer(hostId)
              dismissRetryCounts.delete(hostId)
              changed = true
            }
          }
          if (displayedHint && (displayedHint.generation ?? 0) < serverGen) {
            displayedHint = null
            changed = true
          }
          if (claimInFlight && claimInFlight.generation < serverGen) {
            cancelClaim()
          }
        } else if (pendingDismisses.size > 0) {
          void flushPendingDismisses()
        }
      }

      if (displayedHint && !isHostStillEligible(displayedHint)) {
        claimedByPage.delete(displayedHint.host_id)
        displayedHint = null
        changed = true
      }

      if (!masterEnabled || adminDisabled) {
        claimedByPage.clear()
        if (candidateHint !== null || displayedHint !== null || claimInFlight !== null) {
          cancelClaim()
          candidateHint = null
          displayedHint = null
          changed = true
        }
        if (changed) notify()
        return
      }

      if (!hint) {
        claimedByPage.clear()
        if (candidateHint !== null || displayedHint !== null || claimInFlight !== null) {
          cancelClaim()
          candidateHint = null
          displayedHint = null
          changed = true
        }
        if (changed) notify()
        return
      }

      const normalized: CorraldHint = { ...hint, generation: hint.generation ?? serverGeneration }

      // Immediately reject if the page's cached corrald status is already ineligible.
      if (!isHostStillEligible(normalized)) {
        claimedByPage.delete(normalized.host_id)
        if (candidateHint !== null || displayedHint !== null || claimInFlight !== null) {
          cancelClaim()
          candidateHint = null
          displayedHint = null
          changed = true
        }
        if (changed) notify()
        return
      }

      const sameInFlight =
        claimInFlight !== null &&
        claimInFlight.hostId === normalized.host_id &&
        claimInFlight.generation === (normalized.generation ?? 0)

      if (normalized.claimed) {
        // If our own claim POST for this exact host is still in flight, keep
        // the candidate slot mounted and wait for that POST's answer.
        if (sameInFlight) {
          if (displayedHint !== null) {
            displayedHint = null
            changed = true
          }
          if (changed) notify()
          return
        }
        if (claimInFlight !== null) {
          cancelClaim()
        }
        if (candidateHint !== null) {
          candidateHint = null
          changed = true
        }
        // Render a claimed hint iff THIS page claimed it.
        if (claimedByPage.has(normalized.host_id)) {
          const prev = displayedHint
          const sameDisplayed =
            prev !== null &&
            prev.host_id === normalized.host_id &&
            (prev.generation ?? 0) === (normalized.generation ?? 0) &&
            prev.host_name === normalized.host_name &&
            prev.count === normalized.count &&
            prev.op === normalized.op &&
            prev.reason === normalized.reason &&
            prev.last_at === normalized.last_at &&
            prev.claimed === normalized.claimed
          if (!sameDisplayed) {
            displayedHint = normalized
            changed = true
          }
        } else if (displayedHint !== null) {
          displayedHint = null
          changed = true
        }
        if (changed) notify()
        return
      }

      // A poll read before this page's own claim was written (it says
      // claimed:false) but answered after it: the banner this page claimed
      // for the same host and generation stays, and nothing is claimed again.
      if (
        claimedByPage.has(normalized.host_id) &&
        displayedHint !== null &&
        displayedHint.host_id === normalized.host_id &&
        (displayedHint.generation ?? 0) === (normalized.generation ?? 0)
      ) {
        if (changed) notify()
        return
      }

      // GET returned claimed:false -> hide any previously displayed host and
      // claim this one (unless a claim for it is already in flight).
      if (displayedHint !== null) {
        displayedHint = null
        changed = true
      }
      if (sameInFlight) {
        candidateHint = normalized
        if (changed) notify()
        return
      }

      cancelClaim()
      candidateHint = normalized
      notify()
      tryClaim()
    },

    onHostStatus(hostId: number, status: CorraldStatus | null, unavailable = false) {
      if (unavailable || (status && !isCorraldStatusHintEligible(status))) {
        hideHost(hostId)
      }
    },

    onSlotMounted() {
      slotMounts++
      tryClaim()
    },

    onSlotUnmounted() {
      slotMounts = Math.max(0, slotMounts - 1)
      if (slotMounts === 0) {
        // Defer via microtask so React StrictMode's synchronous dev remount
        // keeps an active claim / displayed banner intact while real list
        // unmounts (mobile list -> chat -> back, picker close -> reopen) clear it.
        queueMicrotask(() => {
          if (slotMounts === 0) {
            const hadDisplay = displayedHint !== null
            const hadInFlight = claimInFlight !== null
            if (hadInFlight) {
              cancelClaim()
              candidateHint = null
            }
            if (hadDisplay) {
              claimedByPage.delete(displayedHint!.host_id)
              displayedHint = null
            }
            if (hadDisplay || hadInFlight) {
              notify()
            }
          }
        })
      }
    },

    closeDisplayed() {
      // Closing with X needs no extra write: shown_at was already recorded by
      // the server when the claim succeeded. Remove from claimedByPage so
      // subsequent claimed:true polls do not re-display it.
      if (displayedHint !== null) {
        claimedByPage.delete(displayedHint.host_id)
        displayedHint = null
        notify()
      }
    },

    hideHost,

    dismiss(hint: CorraldHint) {
      if (hint.host_id <= 0) return
      const gen = hint.generation ?? serverGeneration
      claimedByPage.delete(hint.host_id)
      if (displayedHint?.host_id === hint.host_id) displayedHint = null
      if (candidateHint?.host_id === hint.host_id) candidateHint = null
      if (claimInFlight?.hostId === hint.host_id) cancelClaim()
      pendingDismisses.set(hint.host_id, { hostId: hint.host_id, generation: gen })
      dismissRetryCounts.delete(hint.host_id)
      clearDismissTimer(hint.host_id)
      notify()
      void attemptDismiss(hint.host_id, false)
    },

    flushPendingDismisses,

    dispose() {
      epoch++
      cancelClaim()
      clearAllDismisses()
    },
  }
}

export interface ScopeItemLabelSpec {
  exactKey: string
  genericKey?: string
  params?: Record<string, string>
  fallback: string
}

// Maps a manifest scope item (as returned by proto.ScopeGrew) to its exact
// i18n key and an optional generic parameterized fallback key.
export function scopeItemLabelSpec(item: string): ScopeItemLabelSpec {
  const raw = (item ?? '').trim()
  const exactKey = 'corrald.scope.' + raw
  if (raw.startsWith('reads:agent-logs:')) {
    const name = raw.slice('reads:agent-logs:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.agentLogs', params: { name }, fallback: raw }
  } else if (raw.startsWith('reads:pane-screen:')) {
    const name = raw.slice('reads:pane-screen:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.paneScreen', params: { name }, fallback: raw }
  } else if (raw.startsWith('reads:env:')) {
    const name = raw.slice('reads:env:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.env', params: { name }, fallback: raw }
  } else if (raw.startsWith('reads:')) {
    // (Any other read without a label of its own: a sentence, never the raw id — consent-1207.)
    const name = raw.slice('reads:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.read', params: { name }, fallback: raw }
  } else if (raw.startsWith('actions:')) {
    const name = raw.slice('actions:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.action', params: { name }, fallback: raw }
  } else if (raw.startsWith('writes:')) {
    const name = raw.slice('writes:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.write', params: { name }, fallback: raw }
  } else if (raw.startsWith('egress:')) {
    const name = raw.slice('egress:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.egress', params: { name }, fallback: raw }
  } else if (raw.startsWith('optional:')) {
    const name = raw.slice('optional:'.length).trim()
    if (name) return { exactKey, genericKey: 'corrald.scope.generic.optional', params: { name }, fallback: raw }
  } else if (raw.startsWith('schema:')) {
    const version = raw.slice('schema:'.length).trim()
    if (version) return { exactKey, genericKey: 'corrald.scope.generic.schema', params: { version }, fallback: raw }
  }
  return { exactKey, fallback: raw }
}

// Formats a manifest scope item into plain human-readable text using the
// provided i18n lookup callback (returning null when a key is not defined).
export function formatScopeItem(
  item: string,
  lookup?: (key: string, params?: Record<string, string>) => string | null,
): string {
  const spec = scopeItemLabelSpec(item)
  if (lookup) {
    const exact = lookup(spec.exactKey)
    if (exact !== null) return exact
    if (spec.genericKey) {
      const generic = lookup(spec.genericKey, spec.params)
      if (generic !== null) return generic
    }
  }
  return spec.fallback
}

export const CORRALD_SCOPE_DISMISSED_KEY = 'corral.corraldScopeDismissed'

export function parseDismissedScopeMap(raw: string | null | undefined): Record<string, string> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: Record<string, string> = {}
    for (const [k, v] of Object.entries(parsed)) {
      if (typeof v === 'string' && v.trim() !== '') {
        out[k] = v
      }
    }
    return out
  } catch {
    return {}
  }
}

export function scopeDismissVersionToken(
  targetVersion: string | undefined,
  manifestHash?: string | undefined,
): string {
  const v = (targetVersion ?? '').trim() || '__pending__'
  const h = (manifestHash ?? '').trim()
  return h ? `${v}@${h}` : v
}

export function isScopeChangeDismissed(
  dismissed: Record<string, string>,
  hostId: number,
  targetVersion: string | undefined,
  manifestHash?: string | undefined,
): boolean {
  if (!hostId || hostId <= 0) return false
  const stored = dismissed[String(hostId)]
  if (!stored) return false
  return stored === scopeDismissVersionToken(targetVersion, manifestHash)
}

export function dismissScopeChangeVersion(
  dismissed: Record<string, string>,
  hostId: number,
  targetVersion: string | undefined,
  manifestHash?: string | undefined,
): Record<string, string> {
  if (!hostId || hostId <= 0) return { ...dismissed }
  return {
    ...dismissed,
    [String(hostId)]: scopeDismissVersionToken(targetVersion, manifestHash),
  }
}

export function filterVisibleScopeChanges(
  changes: readonly CorraldPendingScopeChange[],
  dismissed: Record<string, string>,
): CorraldPendingScopeChange[] {
  return changes.filter(
    (c) =>
      c &&
      typeof c.host_id === 'number' &&
      c.host_id > 0 &&
      Array.isArray(c.added) &&
      c.added.length > 0 &&
      !isScopeChangeDismissed(dismissed, c.host_id, c.target_version, c.manifest_hash),
  )
}

// Separates auto-extended low-risk scope update notices (shown as dismissible
// app-wide banners until the user closes them) from standard update toasts.
export function splitCorraldUpdateNotices(notices: readonly CorraldUpdateNotice[]): {
  autoScope: CorraldUpdateNotice[]
  standard: CorraldUpdateNotice[]
} {
  const autoScope: CorraldUpdateNotice[] = []
  const standard: CorraldUpdateNotice[] = []
  for (const n of notices) {
    if (!n || typeof n.id !== 'number') continue
    if (n.success && Array.isArray(n.added_scope) && n.added_scope.length > 0) {
      autoScope.push(n)
    } else {
      standard.push(n)
    }
  }
  return { autoScope, standard }
}

export interface CollapsedAutoScopeBanner {
  kind: 'single' | 'multi'
  hostCount: number
  noticeIds: number[]
  hostId?: number
  hostName?: string
  addedScope?: string[]
}

// Collapses multiple auto-extended low-risk scope notices into a single compact
// banner when more than one host is affected, keeping a single-host notice
// detailed with a direct link to that host.
export function collapseAutoScopeNotices(notices: readonly CorraldUpdateNotice[]): CollapsedAutoScopeBanner | null {
  if (!notices.length) return null
  const noticeIds: number[] = []
  const hostMap = new Map<number, { hostName: string; added: string[] }>()
  for (const n of notices) {
    if (!n || typeof n.id !== 'number') continue
    noticeIds.push(n.id)
    const existing = hostMap.get(n.host_id)
    if (!existing) {
      hostMap.set(n.host_id, {
        hostName: n.host_name || `#${n.host_id}`,
        added: Array.isArray(n.added_scope) ? [...n.added_scope] : [],
      })
    } else {
      if (n.host_name && existing.hostName.startsWith('#')) existing.hostName = n.host_name
      if (Array.isArray(n.added_scope)) {
        for (const item of n.added_scope) {
          if (!existing.added.includes(item)) existing.added.push(item)
        }
      }
    }
  }
  if (noticeIds.length === 0 || hostMap.size === 0) return null
  if (hostMap.size === 1) {
    const [[hostId, info]] = hostMap.entries()
    return {
      kind: 'single',
      hostCount: 1,
      noticeIds,
      hostId,
      hostName: info.hostName,
      addedScope: info.added,
    }
  }
  return {
    kind: 'multi',
    hostCount: hostMap.size,
    noticeIds,
  }
}

export interface CollapsedConsentBanner {
  kind: 'single' | 'multi'
  hostCount: number
  items: CorraldPendingScopeChange[]
  single?: CorraldPendingScopeChange
}

// Collapses multiple pending high-risk scope consent prompts into one compact
// banner with a link to the hosts page so the top bar stays at most two rows.
export function collapsePendingScopeChanges(
  changes: readonly CorraldPendingScopeChange[],
): CollapsedConsentBanner | null {
  const valid = changes.filter(
    (c) => c && typeof c.host_id === 'number' && c.host_id > 0 && Array.isArray(c.added) && c.added.length > 0,
  )
  if (valid.length === 0) return null
  if (valid.length === 1) {
    return {
      kind: 'single',
      hostCount: 1,
      items: valid,
      single: valid[0],
    }
  }
  return {
    kind: 'multi',
    hostCount: valid.length,
    items: valid,
  }
}

// States where post-SSH-connect corrald onboarding should be suggested.
// Only 'off' is eligible: 'stopped' is rejected by backend install (409 invalid_state),
// and 'rebind' requires the dedicated host-identity-change confirmation flow.
export const CORRALD_ONBOARDING_ELIGIBLE_STATES = new Set<CorraldState>(['off'])

export function shouldPromptCorraldOnboarding(
  status: CorraldStatus | null | undefined,
  opts?: { adminDisabled?: boolean; auth?: string },
): boolean {
  if (opts?.adminDisabled) return false
  if (opts?.auth === 'ask') return false
  if (!status || status.admin_disabled) return false
  return CORRALD_ONBOARDING_ELIGIBLE_STATES.has(status.state)
}

export function canStartCorraldOnboardingInstall(status: CorraldStatus | null | undefined): boolean {
  if (!status || status.admin_disabled) return false
  return status.state === 'off' || status.state === 'error'
}

export function shouldShowHostEditCorraldBanner(opts: {
  editing: boolean
  loaded: boolean
  corraldRunning: boolean
  corraldStatus?: CorraldStatus | null
  adminDisabled?: boolean
  savedAuth?: string
  hasUnsavedConnChanges: boolean
}): boolean {
  if (
    !opts.editing ||
    !opts.loaded ||
    opts.corraldRunning ||
    opts.adminDisabled ||
    opts.savedAuth === 'ask' ||
    opts.hasUnsavedConnChanges
  ) {
    return false
  }
  if (!opts.corraldStatus) return false
  return shouldPromptCorraldOnboarding(opts.corraldStatus, {
    adminDisabled: opts.adminDisabled,
    auth: opts.savedAuth,
  })
}

export function formatCorraldHostTarget(host: {
  name?: string
  username?: string
  address?: string
  port?: number
}): string {
  const user = (host.username ?? '').trim()
  const addr = (host.address ?? '').trim()
  const port = host.port && host.port !== 22 ? `:${host.port}` : ''
  if (user && addr) return `${user}@${addr}${port}`
  return (host.name ?? '').trim() || addr || ''
}

export function buildCorraldOnboardingInstallPayload(
  status: Pick<CorraldStatus, 'state' | 'manifest_hash'> | null | undefined,
): { manifest_hash?: string } {
  const payload: { manifest_hash?: string } = {}
  if (status?.manifest_hash) payload.manifest_hash = status.manifest_hash
  return payload
}

export type CorraldOnboardingPollOutcome =
  | { kind: 'continue' }
  | { kind: 'unavailable' }
  | { kind: 'admin_disabled' }
  | { kind: 'running' }
  | { kind: 'cancelled' }
  | { kind: 'off' }
  | {
      kind: 'failed'
      code: string
      detail?: string
      message?: string
      os?: string
      machineId?: string
    }

// Classify a polled CorraldStatus during onboarding install so non-polling
// terminal states (stopped/paused/rebind/lost/incompatible/remove_pending/off)
// always stop polling and surface a clear recovery or exit path.
export function classifyCorraldOnboardingPoll(next: CorraldStatus | null): CorraldOnboardingPollOutcome {
  if (next === null) return { kind: 'unavailable' }
  if (next.admin_disabled) return { kind: 'admin_disabled' }
  if (next.state === 'running') return { kind: 'running' }
  if (next.op?.state === 'cancelled') return { kind: 'cancelled' }
  if (
    next.state === 'error' ||
    next.op?.state === 'failed' ||
    (next.state === 'off' && !isOpActive(next.op) && !!next.error)
  ) {
    return {
      kind: 'failed',
      code: next.error?.code || next.op?.error_code || 'other',
      detail: next.error?.detail ?? next.op?.detail,
      message: next.error?.message,
      os: next.error?.os,
      machineId: next.machine_id ?? next.error?.machine_id,
    }
  }
  if (!shouldPollCorrald(next)) {
    if (next.state === 'off') return { kind: 'off' }
    return {
      kind: 'failed',
      code: next.error?.code || next.op?.error_code || 'other',
      detail: next.error?.detail ?? next.op?.detail,
      message: next.error?.message,
      os: next.error?.os,
      machineId: next.machine_id ?? next.error?.machine_id,
    }
  }
  return { kind: 'continue' }
}

// Module-scoped active cold-start corrald onboarding store (keyed by userKey)
// so responsive viewport resizes that swap desktop <TerminalTabs> and mobile
// <AgentsChatGate> shells preserve the in-progress onboarding step.
export interface ActiveColdStartCorraldStep<THost = unknown> {
  host: THost
  status: CorraldStatus
}

const activeColdStartCorraldSteps = new Map<string, ActiveColdStartCorraldStep<unknown>>()
const coldStartCorraldStepListeners = new Set<() => void>()

export function getActiveColdStartCorraldStep<THost = unknown>(
  userKey: string,
): ActiveColdStartCorraldStep<THost> | null {
  if (!userKey) return null
  return (activeColdStartCorraldSteps.get(userKey) as ActiveColdStartCorraldStep<THost> | undefined) ?? null
}

export function setActiveColdStartCorraldStep<THost = unknown>(
  userKey: string,
  step: ActiveColdStartCorraldStep<THost> | null,
): void {
  if (!userKey) return
  const prev = activeColdStartCorraldSteps.get(userKey) ?? null
  if (prev === step) return
  if (step === null) activeColdStartCorraldSteps.delete(userKey)
  else activeColdStartCorraldSteps.set(userKey, step)
  for (const fn of coldStartCorraldStepListeners) fn()
}

export function subscribeColdStartCorraldStep(fn: () => void): () => void {
  coldStartCorraldStepListeners.add(fn)
  return () => {
    coldStartCorraldStepListeners.delete(fn)
  }
}

export function clearActiveColdStartCorraldSteps(): void {
  if (activeColdStartCorraldSteps.size === 0) return
  activeColdStartCorraldSteps.clear()
  for (const fn of coldStartCorraldStepListeners) fn()
}
