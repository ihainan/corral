// Pure policy for Blank "新对话 ×" Draft Tabs, CLI capability matrix,
// mandatory high-risk auto-approve reset guard, running-history dedup,
// honest first-message launch button copy, and launch_intent recovery UX (M3).
// Zero runtime imports so pure-Node transpileModule tests can import it directly.

import type { SessionInfo } from '../api'

export type DraftAgentKind = 'claude' | 'codex' | 'devin' | 'opencode' | 'agy'
export type DraftPermissionMode = 'default' | 'accept-edits' | 'plan' | 'auto'
export type FirstMessageDeliveryMode = 'composer_draft' | 'direct_send'

export const DRAFT_TAB_KEY_PREFIX = 'draft:'

export function makeDraftTabKey(id: string): string {
  return DRAFT_TAB_KEY_PREFIX + id
}

export function isDraftTabKey(key: string | null | undefined): boolean {
  return typeof key === 'string' && key.startsWith(DRAFT_TAB_KEY_PREFIX)
}

export function hasUnsavedDraftContent(
  snap: Partial<DraftTabSnapshot> | null | undefined,
  fallbackDefaultDir?: string,
): boolean {
  if (!snap) return false
  if (
    snap.first?.trim() ||
    (snap.uploadingCount !== undefined && snap.uploadingCount > 0) ||
    snap.label?.trim() ||
    snap.newSessionName?.trim() ||
    snap.worktree ||
    snap.worktreeBranch?.trim() ||
    snap.activeIntentId ||
    snap.pendingReqKey ||
    snap.launchRecovery
  ) {
    return true
  }
  const baseDir = snap.defaultDir ?? fallbackDefaultDir
  if (baseDir !== undefined && (snap.dir ?? '').trim() !== baseDir.trim()) return true
  const mc = (snap.modelChoice ?? '').trim()
  if (mc !== '' && (mc !== '__custom__' || Boolean(snap.customModel?.trim()))) return true
  if ((snap.effortChoice ?? '').trim() !== '') return true
  if (
    snap.kind === 'agy' &&
    ((snap.permissionMode !== undefined && snap.permissionMode !== 'default') ||
      Boolean(snap.agySandbox) ||
      snap.agyTransport === 'acp' ||
      snap.agyAcpSandbox === false)
  ) {
    return true
  }
  return false
}

// Focused close-protection predicate for single-tab close & beforeunload:
// returns true ONLY when the user has entered actual content or an active
// operation — NOT merely changing model/effort/folder dropdowns.
export function hasSubstantialDraftInput(
  snap: Partial<DraftTabSnapshot> | null | undefined,
): boolean {
  if (!snap) return false
  return Boolean(
    snap.first?.trim() ||
      (snap.uploadingCount ?? 0) > 0 ||
      snap.label?.trim() ||
      snap.newSessionName?.trim() ||
      snap.worktreeBranch?.trim() ||
      snap.activeIntentId ||
      snap.pendingReqKey ||
      snap.launchRecovery,
  )
}

export type DraftComposerEnterAction = 'ignore' | 'block' | 'submit' | 'newline'

export function decideDraftComposerEnterAction(opts: {
  isDraftComposer: boolean
  isCoarsePointer: boolean
  composerEnter: 'send' | 'newline'
  key: string
  ctrlKey: boolean
  metaKey: boolean
  shiftKey: boolean
  altKey: boolean
  isComposing: boolean
  dictationBusy: boolean
  hasText: boolean
  submitDisabled: boolean
}): DraftComposerEnterAction {
  if (opts.isComposing || opts.key !== 'Enter' || opts.altKey) return 'ignore'
  if (opts.dictationBusy) return 'block'
  if ((opts.ctrlKey || opts.metaKey) && !opts.shiftKey) {
    return opts.submitDisabled ? 'block' : 'submit'
  }
  if (opts.isDraftComposer && !opts.isCoarsePointer && opts.composerEnter === 'send' && !opts.shiftKey && !opts.ctrlKey && !opts.metaKey) {
    if (!opts.hasText) return 'block'
    return opts.submitDisabled ? 'block' : 'submit'
  }
  return 'newline'
}

export function isLaunchableAgentKind(kind: string): kind is DraftAgentKind {
  return kind === 'claude' || kind === 'codex' || kind === 'devin' || kind === 'opencode' || kind === 'agy'
}

export interface CliDraftCapabilities {
  kind: DraftAgentKind
  supportsModel: boolean
  supportsEffort: boolean
  effortDisplay: 'selectable' | 'tool_default'
  supportsWorktree: boolean
  permissionModes: readonly DraftPermissionMode[]
  permissionDisplay: 'selectable' | 'post_launch_only'
  defaultPermissionMode: DraftPermissionMode
  firstMessageDelivery: FirstMessageDeliveryMode
}

const CLI_CAPABILITIES: Record<DraftAgentKind, CliDraftCapabilities> = {
  claude: {
    kind: 'claude',
    supportsModel: true,
    supportsEffort: true,
    effortDisplay: 'selectable',
    supportsWorktree: true,
    permissionModes: ['default'],
    permissionDisplay: 'post_launch_only',
    defaultPermissionMode: 'default',
    firstMessageDelivery: 'direct_send',
  },
  codex: {
    kind: 'codex',
    supportsModel: true,
    supportsEffort: true,
    effortDisplay: 'selectable',
    supportsWorktree: true,
    permissionModes: ['default'],
    permissionDisplay: 'post_launch_only',
    defaultPermissionMode: 'default',
    firstMessageDelivery: 'direct_send',
  },
  agy: {
    kind: 'agy',
    supportsModel: true,
    supportsEffort: true,
    effortDisplay: 'selectable',
    supportsWorktree: true,
    permissionModes: ['default', 'accept-edits', 'plan', 'auto'],
    permissionDisplay: 'selectable',
    defaultPermissionMode: 'default',
    firstMessageDelivery: 'direct_send',
  },
  opencode: {
    kind: 'opencode',
    supportsModel: true,
    supportsEffort: false,
    effortDisplay: 'tool_default',
    supportsWorktree: false,
    permissionModes: ['default'],
    permissionDisplay: 'post_launch_only',
    defaultPermissionMode: 'default',
    firstMessageDelivery: 'direct_send',
  },
  devin: {
    kind: 'devin',
    supportsModel: true,
    supportsEffort: false,
    effortDisplay: 'tool_default',
    supportsWorktree: false,
    permissionModes: ['default'],
    permissionDisplay: 'post_launch_only',
    defaultPermissionMode: 'default',
    firstMessageDelivery: 'direct_send',
  },
}

export function getCliDraftCapabilities(kind: DraftAgentKind): CliDraftCapabilities {
  return CLI_CAPABILITIES[kind] ?? CLI_CAPABILITIES.claude
}

const HIGH_RISK_PERMISSION_MODES = new Set([
  'auto',
  'yolo',
  'bypasspermissions',
  'full-auto',
  'dangerous',
  'dangerously-skip-permissions',
])

export function isHighRiskPermissionMode(mode: string | null | undefined): boolean {
  if (!mode) return false
  return HIGH_RISK_PERMISSION_MODES.has(mode.trim().toLowerCase())
}

function normDraftDir(dir: string | null | undefined): string {
  const s = (dir ?? '').trim().replace(/\/+$/, '')
  return s || ''
}

export interface DraftPermissionContext {
  hostId?: number | null
  dir?: string | null
  worktree?: boolean
  kind: DraftAgentKind
  permissionMode: DraftPermissionMode | string
}

export interface DraftPermissionResetResult {
  permissionMode: DraftPermissionMode
  didResetHighRisk: boolean
  changedDimensions: ('host' | 'dir' | 'worktree' | 'kind' | 'fresh')[]
}

// Mandatory High-Risk Auto-Approve Reset Guard:
// Whenever Host, Directory, Worktree, or Agent CLI tool changes inside a draft
// tab — or when creating a fresh "+" draft tab — any high-risk auto-approve /
// bypass permission selection MUST automatically reset to the tool's safe
// default permission mode.
export function resetHighRiskPermissionOnContextChange(
  prev: DraftPermissionContext,
  next: Omit<DraftPermissionContext, 'permissionMode'> & { permissionMode?: DraftPermissionMode | string; freshDraft?: boolean },
): DraftPermissionResetResult {
  const nextCaps = getCliDraftCapabilities(next.kind)
  const currentMode = next.permissionMode ?? prev.permissionMode
  const changedDimensions: ('host' | 'dir' | 'worktree' | 'kind' | 'fresh')[] = []
  if (next.freshDraft) changedDimensions.push('fresh')
  if ((prev.hostId ?? 0) !== (next.hostId ?? 0)) changedDimensions.push('host')
  if (normDraftDir(prev.dir) !== normDraftDir(next.dir)) changedDimensions.push('dir')
  if (Boolean(prev.worktree) !== Boolean(next.worktree)) changedDimensions.push('worktree')
  if (prev.kind !== next.kind) changedDimensions.push('kind')

  const isHighRisk = isHighRiskPermissionMode(currentMode)
  if (changedDimensions.length > 0 && isHighRisk) {
    return {
      permissionMode: nextCaps.defaultPermissionMode,
      didResetHighRisk: true,
      changedDimensions,
    }
  }
  if (!nextCaps.permissionModes.includes(currentMode as DraftPermissionMode)) {
    return {
      permissionMode: nextCaps.defaultPermissionMode,
      didResetHighRisk: isHighRisk,
      changedDimensions,
    }
  }
  return {
    permissionMode: currentMode as DraftPermissionMode,
    didResetHighRisk: false,
    changedDimensions,
  }
}

export interface PendingDiscoveredShellSnapshot {
  host_id: number
  host_name: string
  mux_kind: 'herdr' | 'tmux'
  session_name: string
  session_id?: string
  socket_path?: string
}

export interface DraftTabSnapshot {
  tabMode: 'new' | 'resume'
  hostId?: number
  sessionId?: string
  newSessionName?: string
  userPickedSession?: boolean
  discoveredShellTarget?: PendingDiscoveredShellSnapshot | null
  inSessionTargetIds?: string[]
  createdSessions?: SessionInfo[]
  dir: string
  defaultDir?: string
  kind?: DraftAgentKind
  modelChoice: string
  customModel: string
  effortChoice: string
  permissionMode: DraftPermissionMode
  worktree: boolean
  worktreeBranch: string
  agyTransport?: 'terminal' | 'acp'
  agySandbox: boolean
  agyAcpSandbox?: boolean
  label: string
  first: string
  uploadingCount?: number
  historyHostScope: 'current' | 'all'
  activeIntentId?: string
  pendingReqKey?: string
  pendingReqSig?: string
  launchRecovery?: LaunchIntentRecoveryUi | null
}

// Creates a fresh draft tab snapshot (e.g., when clicking "+" after a launch).
// Always starts in safe 'default' permission mode and never carries over a
// high-risk auto-approve mode from a previous launch or draft.
// Leaves `kind` undefined unless explicitly seeded so NewAgentDialog can honor
// the host's remembered CLI tool on first mount while still restoring the
// user's selected kind across subsequent tab-switch remounts.
export function createFreshDraftState(seed?: Partial<DraftTabSnapshot>): DraftTabSnapshot {
  const kind: DraftAgentKind | undefined = seed?.kind && isLaunchableAgentKind(seed.kind) ? seed.kind : undefined
  return {
    tabMode: seed?.tabMode === 'resume' ? 'resume' : 'new',
    hostId: seed?.hostId,
    sessionId: seed?.sessionId,
    newSessionName: seed?.newSessionName ?? '',
    userPickedSession: seed?.userPickedSession,
    discoveredShellTarget: seed?.discoveredShellTarget ?? null,
    inSessionTargetIds: seed?.inSessionTargetIds ? [...seed.inSessionTargetIds] : undefined,
    createdSessions: seed?.createdSessions ? [...seed.createdSessions] : undefined,
    dir: seed?.dir ?? '',
    ...(seed?.defaultDir !== undefined ? { defaultDir: seed.defaultDir } : {}),
    kind,
    modelChoice: seed?.modelChoice ?? '',
    customModel: seed?.customModel ?? '',
    effortChoice: seed?.effortChoice ?? '',
    permissionMode: getCliDraftCapabilities(kind ?? 'claude').defaultPermissionMode,
    worktree: false,
    worktreeBranch: '',
    agyTransport: seed?.agyTransport === 'acp' ? 'acp' : 'terminal',
    agySandbox: false,
    agyAcpSandbox: seed?.agyAcpSandbox ?? true,
    label: seed?.label ?? '',
    first: seed?.first ?? '',
    historyHostScope: seed?.historyHostScope === 'all' ? 'all' : 'current',
    activeIntentId: undefined,
    pendingReqKey: undefined,
    pendingReqSig: undefined,
    launchRecovery: null,
  }
}

export type LaunchButtonCopyKey =
  | 'newAgent.start'
  | 'newAgent.startWithDraft'
  | 'newAgent.startAndSend'
  | 'newAgent.resume'
  | 'newAgent.openRunning'
  | 'newAgent.history.copyStart'

// Honest first-message launch button copy:
// - All five startable agents auto-send the initial prompt ("启动并发送"),
//   while keeping composer-staged fallback copy key available if needed.
export function resolveLaunchButtonCopyKey(opts: {
  kind: DraftAgentKind
  hasFirstMessage: boolean
  tabMode: 'new' | 'resume'
  isFork?: boolean
  isRunningHistory?: boolean
}): LaunchButtonCopyKey {
  if (opts.tabMode === 'resume') {
    if (opts.isRunningHistory && !opts.isFork) return 'newAgent.openRunning'
    if (opts.isFork) return 'newAgent.history.copyStart'
    return 'newAgent.resume'
  }
  if (!opts.hasFirstMessage) return 'newAgent.start'
  const caps = getCliDraftCapabilities(opts.kind)
  return caps.firstMessageDelivery === 'direct_send' ? 'newAgent.startAndSend' : 'newAgent.startWithDraft'
}

export interface HistoryDedupCandidate {
  id: string
  kind: string
  dir: string
  hostId?: number
}

export interface RunningHistoryMatchLike<S = unknown> {
  match: 'exact' | 'possible'
  s: S
  pane: string
}

export type HistorySelectAction<S = unknown> =
  | { action: 'switch_live'; session: S; pane: string }
  | { action: 'confirm_possible'; session: S; pane: string }
  | { action: 'resume_bound'; hostId?: number; dir: string }

// Clicking a historical conversation that is already running switches directly
// to that live pane instead of spawning a duplicate agent; otherwise binds
// strictly to the history record's own host and directory environment.
export function resolveHistorySelectAction<S>(
  item: HistoryDedupCandidate,
  runningMatch: RunningHistoryMatchLike<S> | undefined,
  opts?: { wantFork?: boolean; confirmedPossible?: boolean },
): HistorySelectAction<S> {
  const wantFork = !!opts?.wantFork
  if (!wantFork && runningMatch) {
    if (runningMatch.match === 'exact') {
      return { action: 'switch_live', session: runningMatch.s, pane: runningMatch.pane }
    }
    if (runningMatch.match === 'possible' && !opts?.confirmedPossible) {
      return { action: 'confirm_possible', session: runningMatch.s, pane: runningMatch.pane }
    }
  }
  return { action: 'resume_bound', hostId: item.hostId, dir: item.dir }
}

export function filterHistoryByHostAndDir<T extends { hostId?: number; dir: string }>(
  items: readonly T[],
  opts: { hostScope: 'current' | 'all'; currentHostId?: number; dirFilter?: string },
): T[] {
  const wantDir = normDraftDir(opts.dirFilter)
  return items.filter((item) => {
    if (opts.hostScope === 'current' && opts.currentHostId && item.hostId !== undefined && item.hostId !== opts.currentHostId) {
      return false
    }
    if (wantDir && normDraftDir(item.dir) !== wantDir) {
      return false
    }
    return true
  })
}

export interface LaunchIntentStatusResponse {
  intent_id: string
  mux_step: string
  cli_step: string
  prompt_step: string
  has_first_turn: boolean
  status: string
  can_auto_retry: boolean
  reconciling_prompt: boolean
  lock_resend: boolean
  session_id?: string
  pane_id?: string
}

export interface LaunchIntentRecoveryUi {
  lockResend: boolean
  canAutoRetry: boolean
  showReconcilingBanner: boolean
  bannerKey: 'newAgent.intentReconcilingPrompt' | 'newAgent.intentChecking' | null
}

export function resolveLaunchIntentRecoveryUi(resp: LaunchIntentStatusResponse | null | undefined): LaunchIntentRecoveryUi {
  if (!resp) {
    return { lockResend: false, canAutoRetry: false, showReconcilingBanner: false, bannerKey: null }
  }
  if (resp.reconciling_prompt && resp.lock_resend) {
    return {
      lockResend: true,
      canAutoRetry: false,
      showReconcilingBanner: true,
      bannerKey: 'newAgent.intentReconcilingPrompt',
    }
  }
  if (resp.lock_resend) {
    return {
      lockResend: true,
      canAutoRetry: false,
      showReconcilingBanner: true,
      bannerKey: 'newAgent.intentChecking',
    }
  }
  return {
    lockResend: false,
    canAutoRetry: !!resp.can_auto_retry,
    showReconcilingBanner: false,
    bannerKey: null,
  }
}

export interface PendingAutoSendRecord {
  reqId: string
  text: string
  createdAt: number
  attempts: number
  inFlight: boolean
  nextAttemptAt?: number
  pinnedPid?: number
  pinnedStart?: number
  pinnedAgent?: string
  pinnedSession?: string
  requireInitialSession?: boolean
}

export const AUTO_SEND_ACTIVE_WINDOW_MS = 20_000
export const AUTO_SEND_RETRY_WINDOW_MS = 12_000
export const AUTO_SEND_MAX_ATTEMPTS = 4
export const AUTO_SEND_RETRY_DELAY_MS = 750
export const FIRST_MSG_REFRESH_DELAYS_MS = [650, 1500, 2800, 4500] as const
export const FIRST_MSG_SESSION_REFRESH_DELAYS_MS = [1200, 3000] as const

const AUTO_SEND_TRANSIENT_CODES = new Set([
  'no_input',
  'busy',
  'ssh_channels_busy',
  'host_error',
  'cannot_verify',
  'no_screen',
  'initial_session_rebind',
])

const AUTO_SEND_BLOCKER_CODES = new Set([
  'workspace_trust',
  'agent_waiting',
  'picker',
  'opencode_picker_open',
  'dialog_open',
  'proactive_feedback',
  'draft',
  'box_draft',
])

export function matchesPinnedAutoSendBind(
  rec: PendingAutoSendRecord,
  bind: { pid: number; start: number; agent?: string; session?: string },
): boolean {
  if (rec.pinnedPid === undefined) return true
  return (
    bind.pid === rec.pinnedPid &&
    bind.start === rec.pinnedStart &&
    (!rec.pinnedAgent || bind.agent === rec.pinnedAgent) &&
    (!rec.pinnedSession || bind.session === rec.pinnedSession)
  )
}

export function isPendingAutoSendActive(
  rec: PendingAutoSendRecord | null | undefined,
  nowMs = Date.now(),
): boolean {
  if (!rec) return false
  return rec.inFlight || nowMs - rec.createdAt < AUTO_SEND_ACTIVE_WINDOW_MS
}

export function isTransientAutoSendStartupError(code: string | undefined): boolean {
  if (!code) return false
  if (AUTO_SEND_BLOCKER_CODES.has(code)) return false
  return AUTO_SEND_TRANSIENT_CODES.has(code)
}

export function shouldRetryAutoSend(opts: {
  rec: PendingAutoSendRecord
  errorCode?: string
  uncertain?: boolean
  nowMs?: number
}): boolean {
  if (opts.uncertain) return false
  const nowMs = opts.nowMs ?? Date.now()
  if (nowMs - opts.rec.createdAt >= AUTO_SEND_RETRY_WINDOW_MS) return false
  if (opts.rec.attempts >= AUTO_SEND_MAX_ATTEMPTS) return false
  return isTransientAutoSendStartupError(opts.errorCode)
}
