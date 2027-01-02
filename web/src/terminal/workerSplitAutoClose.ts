// Pure, deterministic state machine for workspace-owned secondary split worker
// auto-close (P0-2). Zero runtime imports so Node unit tests import it directly.

export const GRACE_MS = 120_000
export const WORKER_SPLIT_GRACE_MS = GRACE_MS

export type WorkerSplitStatus =
  | 'working'
  | 'busy'
  | 'active'
  | 'blocked'
  | 'waiting'
  | 'done'
  | 'idle'
  | 'ended'
  | 'failed'
  | 'settled'
  | 'unknown'
  | string
export type NormalizedWorkerLifecycleStatus = 'active' | 'blocked' | 'settled' | 'unknown'

export function normalizeWorkerLifecycleStatus(
  raw: WorkerSplitStatus | null | undefined,
): NormalizedWorkerLifecycleStatus {
  const s = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (s === 'working' || s === 'busy' || s === 'active') return 'active'
  if (s === 'blocked' || s === 'waiting') return 'blocked'
  if (s === 'done' || s === 'idle' || s === 'ended' || s === 'failed' || s === 'settled') return 'settled'
  return 'unknown'
}

// Reconcile both live pane status and polled row status so a stale liveStatus='idle'
// can NEVER mask an active row.status='working'|'blocked' (P1-4).
export function reconcileWorkerLifecycleStatus(
  liveRaw: WorkerSplitStatus | null | undefined,
  rowRaw: WorkerSplitStatus | null | undefined,
  hasEntry: boolean,
): NormalizedWorkerLifecycleStatus {
  if (!hasEntry) return 'unknown'
  const a = normalizeWorkerLifecycleStatus(liveRaw)
  const b = normalizeWorkerLifecycleStatus(rowRaw)
  if (a === 'blocked' || b === 'blocked') return 'blocked'
  if (a === 'active' || b === 'active') return 'active'
  if (a === 'settled' || b === 'settled') return 'settled'
  return 'unknown'
}

export interface WorkerSplitIdentity {
  tabId: string
  groupId: string
  childKey: string
  parentKey: string
}

export interface WorkerSplitAutoCloseEntry {
  identity: WorkerSplitIdentity
  autoCloseEligible: boolean
  /** True only after observing working/blocked or explicit armedOnOpenWhileRunning. */
  observedActive: boolean
  lastStatus: WorkerSplitStatus
  /** Unix ms timestamp when split should auto-close, or null when inactive/suspended. */
  deadlineMs: number | null
  /** Permanently disables auto-close for this { tabId, childKey } pair. */
  keptOpen: boolean
}

export interface WorkerSplitAutoCloseState {
  entries: Record<string, WorkerSplitAutoCloseEntry>
}

export interface WorkerSplitGroupSnapshot {
  id: string
  frontTabId: string | null
  tabs: readonly { id: string; key: string }[]
}

export interface WorkerSplitWorkspaceSnapshot {
  visibleGroups: readonly WorkerSplitGroupSnapshot[]
  primaryGroupId?: string
  isBlockedOnInput?: boolean
  /** Live child status read synchronously right before commit (P1-4). */
  currentChildStatus?: WorkerSplitStatus | null
}

export interface WorkerSplitBannerView {
  mode: 'running' | 'countdown' | 'suspended'
  remainingMs: number | null
  countdownText: string | null
}

export function workerSplitEntryKey(tabId: string, childKey: string): string {
  return `${tabId}\0${childKey}`
}

export function isActiveWorkerStatus(status: WorkerSplitStatus | null | undefined): boolean {
  const norm = normalizeWorkerLifecycleStatus(status)
  return norm === 'active' || norm === 'blocked'
}

export function isSettledWorkerStatus(status: WorkerSplitStatus | null | undefined): boolean {
  return normalizeWorkerLifecycleStatus(status) === 'settled'
}

export function createWorkerSplitAutoCloseState(): WorkerSplitAutoCloseState {
  return { entries: {} }
}

export function formatWorkerSplitCountdown(remainingMs: number): string {
  const totalSec = Math.max(0, Math.ceil((Number.isFinite(remainingMs) ? remainingMs : 0) / 1000))
  const m = Math.floor(totalSec / 60)
  const s = totalSec % 60
  return `${m}:${String(s).padStart(2, '0')}`
}

export function registerWorkerSplit(
  state: WorkerSplitAutoCloseState,
  params: {
    identity: WorkerSplitIdentity
    autoCloseEligible: boolean
    status: WorkerSplitStatus
    armedOnOpenWhileRunning?: boolean
    isBlockedOnInput?: boolean
    nowMs: number
    graceMs?: number
  },
): WorkerSplitAutoCloseState {
  const { identity, autoCloseEligible, status, armedOnOpenWhileRunning = false, isBlockedOnInput = false, nowMs } = params
  const graceMs = params.graceMs ?? GRACE_MS
  const k = workerSplitEntryKey(identity.tabId, identity.childKey)
  const prev = state.entries[k]

  if (prev?.keptOpen) {
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          identity,
          lastStatus: status,
          deadlineMs: null,
        },
      },
    }
  }

  if (!autoCloseEligible) {
    return {
      entries: {
        ...state.entries,
        [k]: {
          identity,
          autoCloseEligible: false,
          observedActive: false,
          lastStatus: status,
          deadlineMs: null,
          keptOpen: false,
        },
      },
    }
  }

  const activeNow = isActiveWorkerStatus(status)
  const observedActive = Boolean(prev?.observedActive || activeNow || armedOnOpenWhileRunning)
  const shouldCountdown = observedActive && !activeNow && isSettledWorkerStatus(status) && !isBlockedOnInput
  const deadlineMs = shouldCountdown ? (prev?.deadlineMs ?? nowMs + graceMs) : null

  return {
    entries: {
      ...state.entries,
      [k]: {
        identity,
        autoCloseEligible: true,
        observedActive,
        lastStatus: status,
        deadlineMs,
        keptOpen: false,
      },
    },
  }
}

export function syncWorkerSplitStatus(
  state: WorkerSplitAutoCloseState,
  params: {
    identity: WorkerSplitIdentity
    status: WorkerSplitStatus
    isBlockedOnInput?: boolean
    nowMs: number
    graceMs?: number
  },
): WorkerSplitAutoCloseState {
  const { identity, status, isBlockedOnInput = false, nowMs } = params
  const graceMs = params.graceMs ?? GRACE_MS
  const k = workerSplitEntryKey(identity.tabId, identity.childKey)
  const prev = state.entries[k]
  if (!prev) return state

  if (!prev.autoCloseEligible || prev.keptOpen) {
    if (prev.lastStatus === status && prev.deadlineMs === null) return state
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          lastStatus: status,
          deadlineMs: null,
        },
      },
    }
  }

  // If the parent-child pairing changed (e.g. primary split switched away),
  // suspend any countdown without erasing eligibility metadata.
  const sameSplit =
    prev.identity.groupId === identity.groupId &&
    prev.identity.parentKey === identity.parentKey

  if (!sameSplit) {
    if (prev.deadlineMs === null && prev.lastStatus === status) return state
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          lastStatus: status,
          deadlineMs: null,
        },
      },
    }
  }

  // Immediately suspend whenever worker is active (working/blocked) or blocked on input.
  if (isActiveWorkerStatus(status)) {
    if (prev.observedActive && prev.lastStatus === status && prev.deadlineMs === null) return state
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          observedActive: true,
          lastStatus: status,
          deadlineMs: null,
        },
      },
    }
  }

  if (isBlockedOnInput) {
    if (prev.lastStatus === status && prev.deadlineMs === null) return state
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          lastStatus: status,
          deadlineMs: null,
        },
      },
    }
  }

  // Settled (done/idle/ended) with no input blocker:
  // Arm a fresh GRACE_MS countdown ONLY if we observed live activity (or armedOnOpenWhileRunning).
  if (isSettledWorkerStatus(status) && prev.observedActive) {
    const nextDeadline = prev.deadlineMs !== null ? prev.deadlineMs : nowMs + graceMs
    if (prev.lastStatus === status && prev.deadlineMs === nextDeadline) return state
    return {
      entries: {
        ...state.entries,
        [k]: {
          ...prev,
          lastStatus: status,
          deadlineMs: nextDeadline,
        },
      },
    }
  }

  if (prev.lastStatus === status && prev.deadlineMs === null) return state
  return {
    entries: {
      ...state.entries,
      [k]: {
        ...prev,
        lastStatus: status,
        deadlineMs: null,
      },
    },
  }
}

export function keepWorkerSplitOpen(
  state: WorkerSplitAutoCloseState,
  identityOrTabId: WorkerSplitIdentity | string,
  childKeyArg?: string,
): WorkerSplitAutoCloseState {
  const tabId = typeof identityOrTabId === 'string' ? identityOrTabId : identityOrTabId.tabId
  const childKey = typeof identityOrTabId === 'string' ? (childKeyArg ?? '') : identityOrTabId.childKey
  const k = workerSplitEntryKey(tabId, childKey)
  const prev = state.entries[k]
  const identity: WorkerSplitIdentity =
    typeof identityOrTabId === 'string'
      ? (prev?.identity ?? { tabId, groupId: '', childKey, parentKey: '' })
      : identityOrTabId

  if (prev?.keptOpen && prev.deadlineMs === null) return state
  return {
    entries: {
      ...state.entries,
      [k]: {
        identity,
        autoCloseEligible: prev?.autoCloseEligible ?? false,
        observedActive: prev?.observedActive ?? false,
        lastStatus: prev?.lastStatus ?? 'idle',
        deadlineMs: null,
        keptOpen: true,
      },
    },
  }
}

export function removeWorkerSplitEntry(
  state: WorkerSplitAutoCloseState,
  tabId: string,
  childKey: string,
): WorkerSplitAutoCloseState {
  const k = workerSplitEntryKey(tabId, childKey)
  if (!(k in state.entries)) return state
  const next = { ...state.entries }
  delete next[k]
  return { entries: next }
}

export function getWorkerSplitEntry(
  state: WorkerSplitAutoCloseState,
  tabId: string,
  childKey: string,
): WorkerSplitAutoCloseEntry | null {
  return state.entries[workerSplitEntryKey(tabId, childKey)] ?? null
}

export function getWorkerSplitBannerView(
  entry: WorkerSplitAutoCloseEntry | null | undefined,
  nowMs: number,
  isBlockedOnInput = false,
): WorkerSplitBannerView | null {
  if (!entry || !entry.autoCloseEligible || entry.keptOpen || !entry.observedActive) return null
  const norm = normalizeWorkerLifecycleStatus(entry.lastStatus)
  if (norm === 'active' || norm === 'blocked') {
    return { mode: 'running', remainingMs: null, countdownText: null }
  }
  if (norm === 'unknown' || isBlockedOnInput || entry.deadlineMs === null) {
    return { mode: 'suspended', remainingMs: null, countdownText: null }
  }
  const remainingMs = Math.max(0, entry.deadlineMs - nowMs)
  return {
    mode: 'countdown',
    remainingMs,
    countdownText: formatWorkerSplitCountdown(remainingMs),
  }
}

// Re-validates workspace state at expiry before committing a split close (P0-2).
export function shouldCommitWorkerSplitClose(
  entry: WorkerSplitAutoCloseEntry | null | undefined,
  snapshot: WorkerSplitWorkspaceSnapshot,
  nowMs: number,
): boolean {
  if (!entry) return false
  if (!entry.autoCloseEligible || !entry.observedActive || entry.keptOpen) return false
  if (entry.deadlineMs === null || !Number.isFinite(nowMs) || nowMs < entry.deadlineMs) return false
  if (snapshot.isBlockedOnInput) return false
  const effectiveStatus = snapshot.currentChildStatus !== undefined ? snapshot.currentChildStatus : entry.lastStatus
  if (!isSettledWorkerStatus(effectiveStatus)) return false
  if (snapshot.visibleGroups.length !== 2) return false

  const childGroup = snapshot.visibleGroups.find((g) => g.id === entry.identity.groupId)
  if (!childGroup) return false
  const primaryGroup = snapshot.primaryGroupId
    ? snapshot.visibleGroups.find((g) => g.id === snapshot.primaryGroupId)
    : snapshot.visibleGroups.find((g) => g.id !== entry.identity.groupId)
  if (!primaryGroup || primaryGroup.id === childGroup.id) return false

  // Exact tabId in childGroup must still be visible and hold childKey.
  if (childGroup.frontTabId !== entry.identity.tabId) return false
  const childTab = childGroup.tabs.find((tab) => tab.id === entry.identity.tabId)
  if (!childTab || childTab.key !== entry.identity.childKey) return false

  // Primary group must still hold parentKey as its front tab.
  const primaryTab = primaryGroup.tabs.find((tab) => tab.id === primaryGroup.frontTabId)
  if (!primaryTab || primaryTab.key !== entry.identity.parentKey) return false

  return true
}
