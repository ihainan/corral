// Per-window agent workspace ownership & cross-window coordination (Model A).
// Each browser/PWA window holds an exclusive Web Lock (`corral:win:<uid>:<winId>`),
// persisting full state (+ safe draft form inputs) to `sessionStorage` and durable
// non-draft tabs to `localStorage['corral.agentWindow.<winId>']` indexed by MRU
// registry `corral.agentWindows`.

import { authGen, onAuthChange } from '../api'
import { local, session, userStorageKey } from '../storage'
import {
  createEmptyWorkspace,
  deserializeWorkspace,
  serializeWorkspace,
  type AgentTabLike,
  type AgentWorkspaceState,
  type PersistedWorkspaceV2,
} from './agentTabPolicy'
import {
  createFreshDraftState,
  getCliDraftCapabilities,
  isDraftTabKey,
  isLaunchableAgentKind,
  type DraftAgentKind,
  type DraftPermissionMode,
  type DraftTabSnapshot,
  type LaunchIntentRecoveryUi,
  type PendingDiscoveredShellSnapshot,
} from './draftTabPolicy'

export const WIN_INDEX_KEY = 'corral.agentWindows'
export const WIN_LOCAL_PREFIX = 'corral.agentWindow.'
export const WIN_XFER_ACK_PREFIX = 'corral.winXferAck.'
export const WIN_ID_SESSION_KEY = 'corral.agentWinId'
export const WIN_STATE_SESSION_KEY = 'corral.agentWindow'
export const LEGACY_TABS_KEY = 'corral.agentTabs'
export const MAX_INACTIVE_WINDOWS = 8
export const WORKSPACE_CHANGED_EVENT = 'corral:workspace-changed'
export const XFER_CHANNEL_NAME = 'corral:win-xfer'
export const XFER_TIMEOUT_MS = 8000

const PING_CHANNEL_NAME = 'corral:win-ping'
const PERM_MODES = new Set<string>(['default', 'accept-edits', 'plan', 'auto'])

const RECOVERY_BANNERS = new Set<string>(['newAgent.intentReconcilingPrompt', 'newAgent.intentChecking'])

export interface PersistedDraftTabForm {
  tabMode?: 'new' | 'resume'
  hostId?: number
  sessionId?: string
  newSessionName?: string
  userPickedSession?: boolean
  discoveredShellTarget?: PendingDiscoveredShellSnapshot | null
  inSessionTargetIds?: string[]
  cwd?: string
  dir?: string
  defaultDir?: string
  program?: DraftAgentKind
  kind?: DraftAgentKind
  model?: string
  modelChoice?: string
  customModel?: string
  effort?: string
  effortChoice?: string
  mode?: DraftPermissionMode
  permissionMode?: DraftPermissionMode
  worktree?: boolean
  worktreeBranch?: string
  agyTransport?: 'terminal' | 'acp'
  agySandbox?: boolean
  agyAcpSandbox?: boolean
  label?: string
  promptText?: string
  first?: string
  historyHostScope?: 'current' | 'all'
  activeIntentId?: string
  pendingReqKey?: string
  pendingReqSig?: string
  launchRecovery?: LaunchIntentRecoveryUi | null
}

export interface PersistedSessionWindow<T extends AgentTabLike = AgentTabLike> {
  v: 1
  user: number
  winId: string
  workspace: PersistedWorkspaceV2<T>
  draftTabs?: Record<string, PersistedDraftTabForm>
}

export interface PersistedLocalWindow<T extends AgentTabLike = AgentTabLike> {
  v: 1
  user: number
  winId: string
  workspace: PersistedWorkspaceV2<T>
  savedAt: number
}

export interface WindowRegistryEntry {
  id: string
  lastFocusedAt: number
  updatedAt: number
}

export interface WindowRegistry {
  v: 1
  order: WindowRegistryEntry[]
}

export type AgentWindowBootMode =
  | 'new'
  | 'reload'
  | 'duplicate'
  | 'fresh-alongside'
  | 'cold-restore'
  | 'cold-migrate'

export interface AgentWindowBootInfo<T extends AgentTabLike = AgentTabLike> {
  user: number
  accountGen: number
  winId: string
  bootMode: AgentWindowBootMode
  workspace: AgentWorkspaceState<T> | null
  migrated: boolean
  ever: boolean
  suppressLastPickFallback: boolean
  draftTabs: Record<string, PersistedDraftTabForm>
  pendingXferId: string | null
}

export interface WindowTransferAck {
  t: 'win-xfer-ack'
  xferId: string
  uid: number
  tabKey: string
  targetWinId: string
}

const randId = () => Math.random().toString(36).slice(2, 10)
export const newWinId = () => 'w-' + randId()
const winLockName = (uid: number, winId: string) => `corral:win:${uid}:${winId}`
const hasLocks = () => typeof navigator !== 'undefined' && !!navigator.locks?.request
const getBC = (): (new (name: string) => BroadcastChannel) | null => {
  const c = typeof window !== 'undefined' ? (window as unknown as { BroadcastChannel?: new (n: string) => BroadcastChannel }).BroadcastChannel : undefined
  return typeof c === 'function' ? c : null
}

export function emitWorkspaceChanged(): void {
  if (typeof window !== 'undefined' && typeof Event === 'function') {
    window.dispatchEvent(new Event(WORKSPACE_CHANGED_EVENT))
  }
}

export function appendNewWindowParams(address: string, xferId?: string): string {
  const base = typeof location !== 'undefined' && location.origin && location.origin !== 'null' ? location.origin : 'http://localhost'
  const u = new URL(address, base)
  u.searchParams.set('new_win', '1')
  if (xferId) u.searchParams.set('win_xfer', xferId)
  return /^https?:\/\//i.test(address) ? u.href : u.pathname + u.search + u.hash
}

const pickStr = (a: unknown, b?: unknown): string | undefined =>
  typeof a === 'string' && a ? a : typeof b === 'string' && b ? b : undefined

function sanitizeShellTarget(raw: unknown): PendingDiscoveredShellSnapshot | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const o = raw as Record<string, unknown>
  if (
    typeof o.host_id !== 'number' ||
    !Number.isSafeInteger(o.host_id) ||
    o.host_id <= 0 ||
    typeof o.host_name !== 'string' ||
    (o.mux_kind !== 'herdr' && o.mux_kind !== 'tmux') ||
    typeof o.session_name !== 'string'
  ) {
    return undefined
  }
  const out: PendingDiscoveredShellSnapshot = {
    host_id: o.host_id,
    host_name: o.host_name,
    mux_kind: o.mux_kind,
    session_name: o.session_name,
  }
  if (typeof o.session_id === 'string' && o.session_id) out.session_id = o.session_id
  if (typeof o.socket_path === 'string' && o.socket_path) out.socket_path = o.socket_path
  return out
}

function sanitizeRecovery(raw: unknown): LaunchIntentRecoveryUi | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const o = raw as Record<string, unknown>
  if (typeof o.lockResend !== 'boolean' || typeof o.canAutoRetry !== 'boolean' || typeof o.showReconcilingBanner !== 'boolean') {
    return undefined
  }
  const bannerKey =
    o.bannerKey === null
      ? null
      : typeof o.bannerKey === 'string' && RECOVERY_BANNERS.has(o.bannerKey)
        ? (o.bannerKey as LaunchIntentRecoveryUi['bannerKey'])
        : null
  return {
    lockResend: o.lockResend,
    canAutoRetry: o.canAutoRetry,
    showReconcilingBanner: o.showReconcilingBanner,
    bannerKey,
  }
}

// Persist all serializable DraftTabSnapshot fields (including isolation flags
// worktree/agySandbox and same-window reload recovery fields). When cloning for
// Duplicate Tab (`forDuplicate: true`), reset permissionMode to safe default and
// strip activeIntentId/pendingReqKey/pendingReqSig/launchRecovery so a duplicated
// tab never double-launches or inherits elevated auto-approve permissions.
export function sanitizeDraftTabForm(raw: unknown, opts?: { forDuplicate?: boolean }): PersistedDraftTabForm {
  if (!raw || typeof raw !== 'object') return {}
  const s = raw as Record<string, unknown>
  const out: PersistedDraftTabForm = {}
  if (s.tabMode === 'resume' || s.tabMode === 'new') out.tabMode = s.tabMode
  if (typeof s.hostId === 'number' && Number.isSafeInteger(s.hostId) && s.hostId > 0) out.hostId = s.hostId
  const sid = pickStr(s.sessionId)
  if (sid) out.sessionId = sid
  const newSess = pickStr(s.newSessionName)
  if (newSess) out.newSessionName = newSess
  if (typeof s.userPickedSession === 'boolean') out.userPickedSession = s.userPickedSession
  const shellTarget = sanitizeShellTarget(s.discoveredShellTarget)
  if (shellTarget) out.discoveredShellTarget = shellTarget
  if (Array.isArray(s.inSessionTargetIds)) {
    const ids = s.inSessionTargetIds.filter((x): x is string => typeof x === 'string' && x.length > 0)
    if (ids.length) out.inSessionTargetIds = ids
  }
  const cwd = pickStr(s.cwd, s.dir)
  if (cwd) out.cwd = cwd
  if (typeof s.defaultDir === 'string') out.defaultDir = s.defaultDir.trim()
  const prog = pickStr(s.program, s.kind)
  if (prog && isLaunchableAgentKind(prog)) out.program = prog
  const model = pickStr(s.model, s.modelChoice)
  if (model) out.model = model
  const customModel = pickStr(s.customModel)
  if (customModel) out.customModel = customModel
  const effort = pickStr(s.effort, s.effortChoice)
  if (effort) out.effort = effort
  const caps = getCliDraftCapabilities(out.program ?? 'claude')
  const mode = pickStr(s.mode, s.permissionMode)
  if (opts?.forDuplicate) {
    out.mode = caps.defaultPermissionMode
  } else if (mode && PERM_MODES.has(mode) && caps.permissionModes.includes(mode as DraftPermissionMode)) {
    out.mode = mode as DraftPermissionMode
  }
  if (typeof s.worktree === 'boolean') out.worktree = s.worktree
  const wtBranch = pickStr(s.worktreeBranch)
  if (wtBranch) out.worktreeBranch = wtBranch
  if (s.agyTransport === 'acp' || s.agyTransport === 'terminal') out.agyTransport = opts?.forDuplicate ? 'terminal' : s.agyTransport
  if (typeof s.agySandbox === 'boolean') out.agySandbox = s.agySandbox
  if (typeof s.agyAcpSandbox === 'boolean') out.agyAcpSandbox = s.agyAcpSandbox
  const label = pickStr(s.label)
  if (label) out.label = label
  const promptText = pickStr(s.promptText, s.first)
  if (promptText) out.promptText = promptText
  if (s.historyHostScope === 'all' || s.historyHostScope === 'current') out.historyHostScope = s.historyHostScope
  if (!opts?.forDuplicate) {
    const intentId = pickStr(s.activeIntentId)
    if (intentId) out.activeIntentId = intentId
    const reqKey = pickStr(s.pendingReqKey)
    if (reqKey) out.pendingReqKey = reqKey
    const reqSig = pickStr(s.pendingReqSig)
    if (reqSig) out.pendingReqSig = reqSig
    const rec = sanitizeRecovery(s.launchRecovery)
    if (rec) out.launchRecovery = rec
  }
  return out
}

export function sanitizeDraftTabMap(raw: unknown, opts?: { forDuplicate?: boolean }): Record<string, PersistedDraftTabForm> {
  if (!raw || typeof raw !== 'object') return {}
  const out: Record<string, PersistedDraftTabForm> = {}
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    if (isDraftTabKey(k)) out[k] = sanitizeDraftTabForm(v, opts)
  }
  return out
}

export const snapshotToDraftForm = (snap: DraftTabSnapshot): PersistedDraftTabForm => sanitizeDraftTabForm(snap)

export function draftFormToSnapshot(form: PersistedDraftTabForm, opts?: { forDuplicate?: boolean }): DraftTabSnapshot {
  const s = sanitizeDraftTabForm(form, opts)
  const snap = createFreshDraftState({
    tabMode: s.tabMode,
    hostId: s.hostId,
    sessionId: s.sessionId,
    newSessionName: s.newSessionName,
    userPickedSession: s.userPickedSession,
    discoveredShellTarget: s.discoveredShellTarget ?? null,
    inSessionTargetIds: s.inSessionTargetIds,
    dir: s.cwd,
    ...(s.defaultDir !== undefined ? { defaultDir: s.defaultDir } : {}),
    kind: s.program,
    modelChoice: s.model,
    customModel: s.customModel,
    effortChoice: s.effort,
    label: s.label,
    first: s.promptText,
    historyHostScope: s.historyHostScope,
  })
  snap.worktree = Boolean(s.worktree)
  snap.worktreeBranch = s.worktreeBranch ?? ''
  snap.agyTransport = opts?.forDuplicate ? 'terminal' : (s.agyTransport === 'acp' ? 'acp' : 'terminal')
  snap.agySandbox = Boolean(s.agySandbox)
  snap.agyAcpSandbox = typeof s.agyAcpSandbox === 'boolean' ? s.agyAcpSandbox : true
  const caps = getCliDraftCapabilities(snap.kind ?? 'claude')
  snap.permissionMode = opts?.forDuplicate
    ? caps.defaultPermissionMode
    : s.mode && caps.permissionModes.includes(s.mode)
      ? s.mode
      : caps.defaultPermissionMode
  if (!opts?.forDuplicate) {
    snap.activeIntentId = s.activeIntentId
    snap.pendingReqKey = s.pendingReqKey
    snap.pendingReqSig = s.pendingReqSig
    snap.launchRecovery = s.launchRecovery ?? null
  }
  return snap
}

export function stripDraftTabsFromWorkspace<T extends AgentTabLike>(state: AgentWorkspaceState<T>): AgentWorkspaceState<T> {
  const groups = state.groups
    .map((g) => {
      const tabs = g.tabs.filter((t) => !isDraftTabKey(t.key))
      return { ...g, tabs, front: tabs.some((t) => t.id === g.front) ? g.front : (tabs[0]?.id ?? null) }
    })
    .filter((g, i) => i === 0 || g.tabs.length > 0)
  return {
    ...state,
    groups,
    focusedGroupId: groups.some((g) => g.id === state.focusedGroupId) ? state.focusedGroupId : (groups[0]?.id ?? state.focusedGroupId),
  }
}

export function readWindowRegistry(): WindowRegistry {
  try {
    const p = JSON.parse(local.get(WIN_INDEX_KEY) ?? 'null') as Partial<WindowRegistry> | null
    if (!p || p.v !== 1 || !Array.isArray(p.order)) return { v: 1, order: [] }
    const seen = new Set<string>()
    const order: WindowRegistryEntry[] = []
    for (const x of p.order) {
      if (!x || typeof x.id !== 'string' || !x.id || seen.has(x.id)) continue
      seen.add(x.id)
      order.push({
        id: x.id,
        lastFocusedAt: typeof x.lastFocusedAt === 'number' && Number.isFinite(x.lastFocusedAt) ? x.lastFocusedAt : 0,
        updatedAt: typeof x.updatedAt === 'number' && Number.isFinite(x.updatedAt) ? x.updatedAt : 0,
      })
    }
    order.sort((a, b) => b.lastFocusedAt - a.lastFocusedAt || b.updatedAt - a.updatedAt)
    return { v: 1, order }
  } catch {
    return { v: 1, order: [] }
  }
}

export function readLocalWindow<T extends AgentTabLike>(user: number, winId: string): { state: AgentWorkspaceState<T>; savedAt: number } | null {
  try {
    const p = JSON.parse(local.get(WIN_LOCAL_PREFIX + winId) ?? 'null') as Partial<PersistedLocalWindow<T>> | null
    if (!p || p.v !== 1 || p.user !== user || p.winId !== winId || !p.workspace) return null
    const res = deserializeWorkspace<T>(p.workspace, user, {}, randId)
    return res ? { state: res.state, savedAt: typeof p.savedAt === 'number' ? p.savedAt : 0 } : null
  } catch {
    return null
  }
}

export function readSessionWindow<T extends AgentTabLike>(
  user: number,
): { winId: string; state: AgentWorkspaceState<T>; draftTabs: Record<string, PersistedDraftTabForm> } | null {
  try {
    const p = JSON.parse(session.get(WIN_STATE_SESSION_KEY) ?? 'null') as Partial<PersistedSessionWindow<T>> | null
    if (!p || p.v !== 1 || p.user !== user || typeof p.winId !== 'string' || !p.winId) return null
    const res = deserializeWorkspace<T>(p.workspace, user, {}, randId)
    return res ? { winId: p.winId, state: res.state, draftTabs: sanitizeDraftTabMap(p.draftTabs) } : null
  } catch {
    return null
  }
}

const readLegacyWorkspace = <T extends AgentTabLike>(user: number) => {
  const raw = local.get(LEGACY_TABS_KEY)
  if (!raw) return null
  let view: { focusedGroupId?: string; fronts?: Record<string, string | null> } | null = null
  try {
    const p = JSON.parse(session.get('corral.agentViewState') ?? 'null')
    if (p && typeof p === 'object') view = p as { focusedGroupId?: string; fronts?: Record<string, string | null> }
  } catch { /* ignore */ }
  return deserializeWorkspace<T>(
    raw,
    user,
    {
      frontId: session.get('corral.agentFront'),
      splitDir: local.get('corral.convoSplitDir'),
      splitPctRow: local.get('corral.convoSplitPct'),
      splitPctCol: local.get('corral.convoSplitPctV'),
      windowFocusedGroupId: view?.focusedGroupId ?? null,
      windowGroupFronts: view?.fronts ?? null,
    },
    randId,
  )
}

export function tryHoldWindowLock(uid: number, winId: string): Promise<{ acquired: boolean; release: () => void }> {
  if (!hasLocks()) return Promise.resolve({ acquired: true, release: () => {} })
  return new Promise((resolve) => {
    let rel = () => {}
    const released = new Promise<void>((r) => (rel = r))
    let done = false
    const finish = (acquired: boolean, release: () => void) => {
      if (done) return
      done = true
      resolve({ acquired, release })
    }
    try {
      void navigator.locks
        .request(winLockName(uid, winId), { ifAvailable: true }, async (lock) => {
          if (!lock) return finish(false, () => {})
          finish(true, rel)
          await released
        })
        .catch(() => finish(false, () => {}))
    } catch {
      finish(false, () => {})
    }
  })
}

async function queryHeldWindowIds(uid: number, candidateIds: readonly string[]): Promise<Set<string>> {
  const held = new Set<string>()
  const prefix = `corral:win:${uid}:`
  if (hasLocks() && typeof navigator.locks.query === 'function') {
    try {
      for (const l of (await navigator.locks.query()).held ?? []) {
        if (l.name?.startsWith(prefix)) held.add(l.name.slice(prefix.length))
      }
      return held
    } catch {
      /* fall through to probing */
    }
  }
  if (hasLocks()) {
    await Promise.all(
      candidateIds.map(async (id) => {
        const r = await tryHoldWindowLock(uid, id)
        if (r.acquired) r.release()
        else held.add(id)
      }),
    )
    return held
  }
  const BC = getBC()
  if (!BC) return held
  try {
    const ch = new BC(PING_CHANNEL_NAME)
    const reqId = randId()
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 35)
      ch.onmessage = (e: MessageEvent) => {
        const d = e.data as { t?: string; uid?: number; reqId?: string; ownerWinId?: string } | null
        if (d?.t === 'pong' && d.uid === uid && d.reqId === reqId && d.ownerWinId) held.add(d.ownerWinId)
      }
      ch.postMessage({ t: 'ping', uid, reqId })
    })
    ch.close()
  } catch {
    /* ignore */
  }
  return held
}

export async function updateWindowRegistry(
  uid: number,
  winId: string,
  opts: { touchFocus?: boolean; accountGen?: number; now?: number } = {},
): Promise<void> {
  const run = async () => {
    if (opts.accountGen !== undefined && authGen() !== opts.accountGen) return
    const now = opts.now ?? Date.now()
    const reg = readWindowRegistry()
    const prev = reg.order.find((x) => x.id === winId)
    const merged: WindowRegistryEntry[] = [
      { id: winId, lastFocusedAt: opts.touchFocus ? now : (prev?.lastFocusedAt ?? now), updatedAt: now },
      ...reg.order.filter((x) => x.id !== winId),
    ].sort((a, b) => b.lastFocusedAt - a.lastFocusedAt || b.updatedAt - a.updatedAt)

    const held = await queryHeldWindowIds(uid, merged.map((x) => x.id))
    if (opts.accountGen !== undefined && authGen() !== opts.accountGen) return
    held.add(winId)

    const kept: WindowRegistryEntry[] = []
    let inactive = 0
    for (const entry of merged) {
      if (held.has(entry.id)) kept.push(entry)
      else if (inactive < MAX_INACTIVE_WINDOWS) (kept.push(entry), inactive++)
      else local.remove(WIN_LOCAL_PREFIX + entry.id)
    }
    local.set(WIN_INDEX_KEY, JSON.stringify({ v: 1, order: kept } satisfies WindowRegistry))
  }
  if (hasLocks()) {
    try {
      await navigator.locks.request(`corral:win-reg:${uid}`, run)
      return
    } catch {
      /* fallback */
    }
  }
  await run()
}

interface ActiveOwnership {
  user: number
  accountGen: number
  winId: string
  release: () => void
  info: AgentWindowBootInfo<AgentTabLike>
  needsReacquire: boolean
  pingCh: BroadcastChannel | null
}

let activeOwn: ActiveOwnership | null = null
let inflightOwn: { user: number; accountGen: number; promise: Promise<AgentWindowBootInfo<AgentTabLike> | null> } | null = null
let lifecycleBound = false
let lastSessRaw = ''
let lastLocalRaw = ''

function startPingResponder(uid: number, winId: string): BroadcastChannel | null {
  if (hasLocks()) return null
  const BC = getBC()
  if (!BC) return null
  try {
    const ch = new BC(PING_CHANNEL_NAME)
    ch.onmessage = (e: MessageEvent) => {
      const d = e.data as { t?: string; uid?: number; reqId?: string } | null
      if (d?.t === 'ping' && d.uid === uid && d.reqId && activeOwn?.winId === winId && activeOwn.user === uid) {
        ch.postMessage({ t: 'pong', uid, reqId: d.reqId, ownerWinId: winId })
      }
    }
    return ch
  } catch {
    return null
  }
}

export function releaseAgentWindowOwnership(): void {
  const prev = activeOwn
  activeOwn = null
  inflightOwn = null
  lastSessRaw = ''
  lastLocalRaw = ''
  if (prev) {
    try { prev.release() } catch { /* ignore */ }
    try { prev.pingCh?.close() } catch { /* ignore */ }
  }
}

const canWriteFor = (user: number) =>
  activeOwn && activeOwn.user === user && !activeOwn.needsReacquire && authGen() === activeOwn.accountGen ? activeOwn : null

function installLifecycle(): void {
  if (lifecycleBound) return
  lifecycleBound = true
  onAuthChange(() => {
    releaseAgentWindowOwnership()
    cancelAllPendingTransfers()
  })
  if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') return
  window.addEventListener('pagehide', (e: PageTransitionEvent) => {
    const own = activeOwn
    if (!own) return
    try { own.release() } catch { /* ignore */ }
    own.release = () => {}
    try { own.pingCh?.close() } catch { /* ignore */ }
    own.pingCh = null
    if (e.persisted) own.needsReacquire = true
    else (activeOwn = null), (inflightOwn = null)
  })
  window.addEventListener('pageshow', (e: PageTransitionEvent) => {
    const own = activeOwn
    if (!e.persisted || !own?.needsReacquire) return
    const { user, accountGen, winId } = own
    void (async () => {
      let lock = await tryHoldWindowLock(user, winId)
      if (authGen() !== accountGen || activeOwn !== own) return lock.release()
      let nextId = winId
      if (!lock.acquired) {
        const fresh = await acquireFreshLock(user)
        if (authGen() !== accountGen || activeOwn !== own) return fresh.release()
        nextId = fresh.winId
        lock = { acquired: true, release: fresh.release }
        own.winId = nextId
        own.info = { ...own.info, winId: nextId }
        lastSessRaw = ''
        lastLocalRaw = ''
        if (own.info.workspace) {
          persistPayload(user, nextId, own.info.workspace, own.info.draftTabs, {
            touchFocus: true,
            accountGen,
            writeLocal: own.info.ever,
            emit: false,
          })
        } else {
          session.set(WIN_ID_SESSION_KEY, nextId)
          void updateWindowRegistry(user, nextId, { touchFocus: true, accountGen })
        }
      } else {
        void updateWindowRegistry(user, nextId, { touchFocus: true, accountGen })
      }
      own.release = lock.release
      own.pingCh = startPingResponder(user, nextId)
      own.needsReacquire = false
    })()
  })
  window.addEventListener('focus', () => {
    const own = activeOwn
    if (own && !own.needsReacquire && authGen() === own.accountGen) {
      void updateWindowRegistry(own.user, own.winId, { touchFocus: true, accountGen: own.accountGen })
    }
  })
}

async function acquireFreshLock(uid: number): Promise<{ winId: string; release: () => void }> {
  for (let i = 0; i < 6; i++) {
    const winId = newWinId()
    const r = await tryHoldWindowLock(uid, winId)
    if (r.acquired) return { winId, release: r.release }
  }
  return { winId: newWinId(), release: () => {} }
}

function readAndStripBootParams(): { newWin: boolean; xferId: string | null } {
  if (typeof location === 'undefined') return { newWin: false, xferId: null }
  const q = new URLSearchParams(location.search)
  const newWin = q.get('new_win') === '1'
  const xferId = q.get('win_xfer')?.trim() || null
  if (newWin || xferId) {
    q.delete('new_win')
    q.delete('win_xfer')
    const qs = q.toString()
    try {
      history.replaceState(history.state, '', location.pathname + (qs ? '?' + qs : '') + location.hash)
    } catch {
      /* ignore */
    }
  }
  return { newWin, xferId }
}

function persistPayload<T extends AgentTabLike>(
  user: number,
  winId: string,
  state: AgentWorkspaceState<T>,
  draftTabs: Record<string, PersistedDraftTabForm>,
  opts: { touchFocus?: boolean; accountGen?: number; writeLocal?: boolean; emit?: boolean } = {},
): boolean {
  const safeDrafts = sanitizeDraftTabMap(draftTabs)
  const nextSess = JSON.stringify({
    v: 1,
    user,
    winId,
    workspace: serializeWorkspace(user, state),
    ...(Object.keys(safeDrafts).length ? { draftTabs: safeDrafts } : {}),
  } satisfies PersistedSessionWindow<T>)
  let changed = false
  if (session.get(WIN_ID_SESSION_KEY) !== winId) session.set(WIN_ID_SESSION_KEY, winId)
  if (nextSess !== lastSessRaw || session.get(WIN_STATE_SESSION_KEY) !== nextSess) {
    session.set(WIN_STATE_SESSION_KEY, nextSess)
    lastSessRaw = nextSess
    changed = true
  }
  if (opts.writeLocal !== false) {
    const durable = serializeWorkspace(user, stripDraftTabsFromWorkspace(state))
    const cmp = JSON.stringify(durable)
    if (cmp !== lastLocalRaw) {
      local.set(WIN_LOCAL_PREFIX + winId, JSON.stringify({ v: 1, user, winId, workspace: durable, savedAt: Date.now() } satisfies PersistedLocalWindow<T>))
      lastLocalRaw = cmp
      changed = true
      void updateWindowRegistry(user, winId, { touchFocus: !!opts.touchFocus, accountGen: opts.accountGen })
    } else if (opts.touchFocus) {
      void updateWindowRegistry(user, winId, { touchFocus: true, accountGen: opts.accountGen })
    }
  } else if (opts.touchFocus) {
    void updateWindowRegistry(user, winId, { touchFocus: true, accountGen: opts.accountGen })
  }
  if (changed && opts.emit !== false) emitWorkspaceChanged()
  return changed
}

export function ensureAgentWindowOwnership<T extends AgentTabLike = AgentTabLike>(
  user: number,
  accountGen: number = authGen(),
): Promise<AgentWindowBootInfo<T> | null> {
  installLifecycle()
  if (activeOwn && activeOwn.user === user && activeOwn.accountGen === accountGen && !activeOwn.needsReacquire) {
    return Promise.resolve(activeOwn.info as AgentWindowBootInfo<T>)
  }
  if (inflightOwn && inflightOwn.user === user && inflightOwn.accountGen === accountGen) {
    return inflightOwn.promise as Promise<AgentWindowBootInfo<T> | null>
  }
  if (activeOwn) releaseAgentWindowOwnership()

  const bootParams = readAndStripBootParams()
  const run = (async (): Promise<AgentWindowBootInfo<T> | null> => {
    const stale = () => authGen() !== accountGen
    if (stale()) return null

    const commit = (
      winId: string,
      release: () => void,
      bootMode: AgentWindowBootMode,
      workspace: AgentWorkspaceState<T> | null,
      opts: { migrated?: boolean; ever?: boolean; suppressLastPickFallback?: boolean; draftTabs?: Record<string, PersistedDraftTabForm> } = {},
    ): AgentWindowBootInfo<T> | null => {
      if (stale()) {
        release()
        return null
      }
      const ever = opts.ever ?? workspace !== null
      const draftTabs = opts.draftTabs ?? {}
      const info: AgentWindowBootInfo<T> = {
        user,
        accountGen,
        winId,
        bootMode,
        workspace,
        migrated: !!opts.migrated,
        ever,
        suppressLastPickFallback: !!opts.suppressLastPickFallback,
        draftTabs,
        pendingXferId: bootParams.xferId,
      }
      activeOwn = {
        user,
        accountGen,
        winId,
        release,
        info: info as AgentWindowBootInfo<AgentTabLike>,
        needsReacquire: false,
        pingCh: startPingResponder(user, winId),
      }
      if (workspace) {
        persistPayload(user, winId, workspace, draftTabs, { touchFocus: true, accountGen, writeLocal: ever, emit: false })
      } else {
        session.set(WIN_ID_SESSION_KEY, winId)
        void updateWindowRegistry(user, winId, { touchFocus: true, accountGen })
      }
      return info
    }

    const commitFreshEmpty = async (mode: 'new' | 'fresh-alongside') => {
      const f = await acquireFreshLock(user)
      return commit(f.winId, f.release, mode, createEmptyWorkspace<T>(), { ever: true, suppressLastPickFallback: true })
    }

    // Case 1: Explicit New Window (?new_win=1)
    if (bootParams.newWin) return commitFreshEmpty('new')

    // Case 2 & 3: Existing sessionStorage winId -> F5 Reload vs Browser Duplicate Tab
    const sessionWin = readSessionWindow<T>(user)
    const savedWinId = session.get(WIN_ID_SESSION_KEY) || sessionWin?.winId || null
    if (savedWinId) {
      let lock = await tryHoldWindowLock(user, savedWinId)
      if (stale()) return (lock.release(), null)
      if (!lock.acquired) {
        await new Promise((r) => setTimeout(r, 50))
        if (stale()) return null
        lock = await tryHoldWindowLock(user, savedWinId)
        if (stale()) return (lock.release(), null)
      }
      const bcDup = lock.acquired && !hasLocks() && (await queryHeldWindowIds(user, [savedWinId])).has(savedWinId)
      if (stale()) return (lock.release(), null)
      if (lock.acquired && !bcDup) {
        // Case 2: F5 Reload — valid sessionWin / localWindow ALWAYS takes precedence
        // over legacy corral.agentTabs so an un-upgraded tab can never clobber this window.
        if (sessionWin && sessionWin.winId === savedWinId) {
          return commit(savedWinId, lock.release, 'reload', sessionWin.state, { draftTabs: sessionWin.draftTabs, ever: true })
        }
        const loc = readLocalWindow<T>(user, savedWinId)
        if (loc) return commit(savedWinId, lock.release, 'reload', loc.state, { ever: true })
        // Empty-boot savedWinId with no persisted window yet: migrate legacy corral.agentTabs if present.
        const leg = readLegacyWorkspace<T>(user)
        if (leg) {
          local.remove(LEGACY_TABS_KEY)
          return commit(savedWinId, lock.release, 'cold-migrate', leg.state, { migrated: leg.migrated, ever: true })
        }
        return commit(savedWinId, lock.release, 'reload', null, { ever: false })
      }
      // Case 3: Browser Duplicate Tab
      lock.release()
      const f = await acquireFreshLock(user)
      const cloned = sessionWin?.state ?? readLocalWindow<T>(user, savedWinId)?.state ?? createEmptyWorkspace<T>()
      return commit(f.winId, f.release, 'duplicate', cloned, {
        draftTabs: sanitizeDraftTabMap(sessionWin?.draftTabs, { forDuplicate: true }),
        ever: true,
      })
    }

    // Case 4 & 5: Empty sessionStorage -> Fresh alongside live window vs Cold restart
    const reg = readWindowRegistry()
    const held = await queryHeldWindowIds(user, reg.order.map((e) => e.id))
    if (stale()) return null
    if (held.size > 0) return commitFreshEmpty('fresh-alongside')

    // Case 5: Cold App Launch / Full Reopen
    for (const entry of reg.order) {
      const lock = await tryHoldWindowLock(user, entry.id)
      if (stale()) return (lock.release(), null)
      if (!lock.acquired) return commitFreshEmpty('fresh-alongside')
      const saved = readLocalWindow<T>(user, entry.id)
      if (saved) return commit(entry.id, lock.release, 'cold-restore', saved.state, { ever: true })
      lock.release()
    }

    const legacy = readLegacyWorkspace<T>(user)
    const f = await acquireFreshLock(user)
    if (stale()) return (f.release(), null)
    if (legacy) {
      local.remove(LEGACY_TABS_KEY)
      return commit(f.winId, f.release, 'cold-migrate', legacy.state, { migrated: legacy.migrated, ever: true })
    }
    return commit(f.winId, f.release, 'cold-restore', null, { ever: false })
  })().finally(() => {
    if (inflightOwn?.promise === run) inflightOwn = null
  })

  inflightOwn = { user, accountGen, promise: run as Promise<AgentWindowBootInfo<AgentTabLike> | null> }
  return run
}

export const isAgentWindowReady = (user: number): boolean => !!canWriteFor(user)

export function getCurrentAgentWindow<T extends AgentTabLike = AgentTabLike>(user: number): AgentWindowBootInfo<T> | null {
  return activeOwn && activeOwn.user === user ? (activeOwn.info as AgentWindowBootInfo<T>) : null
}

export const getCurrentWindowId = (user: number): string | null => getCurrentAgentWindow(user)?.winId ?? null

export function clearPendingWindowXferId(user: number): void {
  if (activeOwn && activeOwn.user === user) activeOwn.info = { ...activeOwn.info, pendingXferId: null }
}

export function readCurrentWindowWorkspace<T extends AgentTabLike>(
  user: number,
): { state: AgentWorkspaceState<T>; migrated: boolean; draftTabs: Record<string, PersistedDraftTabForm> } | null {
  const own = activeOwn
  if (own && own.user === user) {
    const s = readSessionWindow<T>(user)
    if (s && s.winId === own.winId) return { state: s.state, migrated: false, draftTabs: s.draftTabs }
    const l = readLocalWindow<T>(user, own.winId)
    if (l) return { state: l.state, migrated: false, draftTabs: {} }
    return own.info.workspace
      ? { state: own.info.workspace as AgentWorkspaceState<T>, migrated: own.info.migrated, draftTabs: own.info.draftTabs }
      : null
  }
  const s = readSessionWindow<T>(user)
  if (s) return { state: s.state, migrated: false, draftTabs: s.draftTabs }
  for (const e of readWindowRegistry().order) {
    const l = readLocalWindow<T>(user, e.id)
    if (l) return { state: l.state, migrated: false, draftTabs: {} }
  }
  const leg = readLegacyWorkspace<T>(user)
  return leg ? { state: leg.state, migrated: leg.migrated, draftTabs: {} } : null
}

export function writeCurrentWindowWorkspace<T extends AgentTabLike>(
  user: number,
  state: AgentWorkspaceState<T>,
  draftTabs: Record<string, PersistedDraftTabForm> = {},
): boolean {
  const own = canWriteFor(user)
  if (own) {
    const safeDrafts = sanitizeDraftTabMap(draftTabs)
    own.info = { ...own.info, workspace: state as AgentWorkspaceState<AgentTabLike>, draftTabs: safeDrafts, ever: true }
    return persistPayload(user, own.winId, state, safeDrafts, { touchFocus: false, accountGen: own.accountGen, writeLocal: true, emit: true })
  }
  if (activeOwn) return false
  const next = JSON.stringify(serializeWorkspace(user, stripDraftTabsFromWorkspace(state)))
  if (local.get(LEGACY_TABS_KEY) === next) return false
  local.set(LEGACY_TABS_KEY, next)
  emitWorkspaceChanged()
  return true
}

export function writeCurrentWindowDraftTabs<T extends AgentTabLike>(
  user: number,
  state: AgentWorkspaceState<T>,
  draftTabs: Record<string, PersistedDraftTabForm>,
): void {
  const own = canWriteFor(user)
  if (!own) return
  const safeDrafts = sanitizeDraftTabMap(draftTabs)
  own.info = { ...own.info, workspace: state as AgentWorkspaceState<AgentTabLike>, draftTabs: safeDrafts }
  persistPayload(user, own.winId, state, safeDrafts, { touchFocus: false, accountGen: own.accountGen, writeLocal: false, emit: false })
}

// ============================================================================
// Move-to-New-Window Safe ACK Handshake (BroadcastChannel + localStorage)
// ============================================================================

const pendingTransfers = new Map<string, () => void>()

export function cancelAllPendingTransfers(): void {
  for (const fn of [...pendingTransfers.values()]) fn()
  pendingTransfers.clear()
}

export function startWindowTabTransfer(opts: {
  uid: number
  tabId: string
  tabKey: string
  sourceWinId: string
  xferId?: string
  timeoutMs?: number
  onValidAck: (ack: WindowTransferAck) => void
}): { xferId: string; cancel: () => void } {
  const xferId = opts.xferId || Math.random().toString(36).slice(2, 12)
  const timeoutMs = opts.timeoutMs ?? XFER_TIMEOUT_MS
  const expiresAt = Date.now() + timeoutMs
  const ackKey = userStorageKey(WIN_XFER_ACK_PREFIX + xferId, opts.uid)
  const BC = getBC()
  let ch: BroadcastChannel | null = null
  let done = false

  const cleanup = () => {
    if (done) return
    done = true
    pendingTransfers.delete(xferId)
    clearTimeout(timer)
    try { ch?.close() } catch { /* ignore */ }
    ch = null
    if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
      window.removeEventListener('storage', onStorage)
    }
  }

  const accept = (raw: unknown) => {
    if (done || Date.now() > expiresAt || !raw || typeof raw !== 'object') return
    const a = raw as Partial<WindowTransferAck>
    if (
      a.t !== 'win-xfer-ack' ||
      a.xferId !== xferId ||
      a.uid !== opts.uid ||
      typeof a.targetWinId !== 'string' ||
      !a.targetWinId ||
      a.targetWinId === opts.sourceWinId ||
      (a.tabKey && a.tabKey !== opts.tabKey)
    ) {
      return
    }
    cleanup()
    local.remove(WIN_XFER_ACK_PREFIX + xferId)
    opts.onValidAck(a as WindowTransferAck)
  }

  const onStorage = (e: StorageEvent) => {
    if (e.key !== ackKey || !e.newValue) return
    try { accept(JSON.parse(e.newValue)) } catch { /* ignore */ }
  }

  if (BC) {
    try {
      ch = new BC(XFER_CHANNEL_NAME)
      ch.onmessage = (e: MessageEvent) => accept(e.data)
    } catch {
      ch = null
    }
  }
  if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
    window.addEventListener('storage', onStorage)
  }
  const timer = setTimeout(cleanup, timeoutMs)
  pendingTransfers.set(xferId, cleanup)
  return { xferId, cancel: cleanup }
}

export function emitWindowTabTransferAck(params: {
  xferId: string
  uid: number
  tabKey: string
  targetWinId: string
}): void {
  const payload: WindowTransferAck = { t: 'win-xfer-ack', ...params }
  const BC = getBC()
  if (BC) {
    try {
      const ch = new BC(XFER_CHANNEL_NAME)
      ch.postMessage(payload)
      ch.close()
    } catch { /* ignore */ }
  }
  const key = WIN_XFER_ACK_PREFIX + params.xferId
  local.set(key, JSON.stringify(payload))
  const tm = setTimeout(() => local.remove(key), 2000)
  if (typeof tm === 'object' && tm && 'unref' in tm) (tm as { unref?: () => void }).unref?.()
}
