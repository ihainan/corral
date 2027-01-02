import { useEffect, useMemo, useSyncExternalStore } from 'react'
import { api, authGen, onAuthChange } from '../api'
import { useWaitingCount } from './agents'
import {
  DEFAULT_SNOOZE_MS,
  inboxStateLookupKey,
  inboxStatePaneFallbackKey,
  type InboxCounts,
  type InboxDeliveryRecord,
  type InboxPersistedState,
} from './inboxPolicy'
import { isPushConnected, onPushInboxStateChanged, onPushStateChange } from './pushEvents'

// Shared Inbox v2 persisted state & deliveries store backed by:
// - GET  /api/inbox/state?recent_limit=100
// - POST /api/inbox/deliveries/update
// - POST /api/inbox/snooze (legacy compatibility)
// - POST /api/inbox/mark-outcomes-read (legacy compatibility)
// - /api/events/ws { t: 'inbox_state_changed' }

export interface RawInboxSeenState {
  host_id: number
  server: string
  pane: string
  session?: string
  seen_at?: number
  mark?: string
  unread?: boolean
  version?: number
  snoozed_until?: number
  read_cursor?: string
}

interface InboxStateResponse {
  states?: RawInboxSeenState[]
  deliveries?: InboxDeliveryRecord[]
  counts?: InboxCounts
  now?: number
}

export interface InboxStoreSnapshot {
  states: ReadonlyMap<string, InboxPersistedState>
  deliveries: readonly InboxDeliveryRecord[]
  counts: InboxCounts
  loaded: boolean
  loadError: string | null
  now: number
}

const EMPTY_COUNTS: InboxCounts = {
  pending_deliveries: 0,
  snoozed_deliveries: 0,
  recent_done: 0,
}

let stateMap = new Map<string, InboxPersistedState>()
let deliveriesList: InboxDeliveryRecord[] = []
let countsState: InboxCounts = { ...EMPTY_COUNTS }
let serverNowMs = 0
let loaded = false
let loadError: string | null = null
let stateVer = 0
let snapshotCache: InboxStoreSnapshot = {
  states: stateMap,
  deliveries: deliveriesList,
  counts: countsState,
  loaded,
  loadError,
  now: serverNowMs,
}

let reqSeq = 0
let latestAppliedSeq = 0
let inFlight: Promise<void> | null = null
let dirtyWhileLoading = false
let wasPushConnected = false

const listeners = new Set<() => void>()

function emit() {
  stateVer++
  snapshotCache = {
    states: stateMap,
    deliveries: deliveriesList,
    counts: countsState,
    loaded,
    loadError,
    now: serverNowMs,
  }
  for (const fn of listeners) fn()
}

function buildMapFromRaw(raw: RawInboxSeenState[] | undefined): Map<string, InboxPersistedState> {
  const next = new Map<string, InboxPersistedState>()
  for (const r of raw ?? []) {
    if (!r || !r.host_id || !r.pane) continue
    const rec: InboxPersistedState = {
      hostId: r.host_id,
      server: r.server || '',
      pane: r.pane,
      session: r.session || '',
      seenAt: r.seen_at || 0,
      mark: r.mark || '',
      unread: !!r.unread,
      version: r.version || 0,
      snoozedUntil: r.snoozed_until || 0,
      readCursor: r.read_cursor || '',
    }
    next.set(inboxStateLookupKey(rec.hostId, rec.server, rec.pane), rec)
    if (!rec.server) {
      const fbKey = inboxStatePaneFallbackKey(rec.hostId, rec.pane)
      const prevFb = next.get(fbKey)
      if (!prevFb || (rec.version ?? 0) >= (prevFb.version ?? 0)) {
        next.set(fbKey, rec)
      }
    }
  }
  return next
}

function normalizeDeliveries(raw: InboxDeliveryRecord[] | undefined): InboxDeliveryRecord[] {
  if (!Array.isArray(raw)) return []
  return raw.filter((d): d is InboxDeliveryRecord => !!d && typeof d.id === 'number' && d.id > 0)
}

function deriveCounts(deliveries: readonly InboxDeliveryRecord[], rawCounts: InboxCounts | undefined, nowMs: number): InboxCounts {
  if (
    rawCounts &&
    typeof rawCounts.pending_deliveries === 'number' &&
    typeof rawCounts.snoozed_deliveries === 'number' &&
    typeof rawCounts.recent_done === 'number'
  ) {
    return {
      pending_deliveries: rawCounts.pending_deliveries,
      snoozed_deliveries: rawCounts.snoozed_deliveries,
      recent_done: rawCounts.recent_done,
    }
  }
  let pending = 0
  let snoozed = 0
  let recent = 0
  for (const d of deliveries) {
    if (d.state === 'done') recent++
    else if (d.state === 'snoozed' && d.snoozed_until > nowMs) snoozed++
    else pending++
  }
  return { pending_deliveries: pending, snoozed_deliveries: snoozed, recent_done: recent }
}

function resetStoreState() {
  reqSeq++
  latestAppliedSeq = reqSeq
  dirtyWhileLoading = false
  stateMap = new Map()
  deliveriesList = []
  countsState = { ...EMPTY_COUNTS }
  serverNowMs = 0
  loaded = false
  loadError = null
  emit()
}

export function refreshInboxState(): Promise<void> {
  if (inFlight) {
    dirtyWhileLoading = true
    return inFlight
  }
  const runLoop = async (): Promise<void> => {
    try {
      do {
        dirtyWhileLoading = false
        const gen = authGen()
        const seq = ++reqSeq
        try {
          const res = await api<InboxStateResponse>('GET', '/api/inbox/state?recent_limit=100')
          if (authGen() !== gen) return
          if (seq < latestAppliedSeq) continue
          latestAppliedSeq = seq
          if (Array.isArray(res?.states)) {
            stateMap = buildMapFromRaw(res.states)
          }
          if (Array.isArray(res?.deliveries)) {
            deliveriesList = normalizeDeliveries(res.deliveries)
          }
          const nowMs = typeof res?.now === 'number' && res.now > 0 ? res.now : Date.now()
          serverNowMs = nowMs
          countsState = deriveCounts(deliveriesList, res?.counts, nowMs)
          loaded = true
          loadError = null
          emit()
        } catch (err) {
          if (authGen() !== gen) return
          // Preserve previous snapshot on transient network error, but record loadError honestly.
          loadError = err instanceof Error && err.message ? err.message : 'sync_failed'
          emit()
        }
      } while (dirtyWhileLoading)
    } finally {
      inFlight = null
    }
  }
  inFlight = runLoop()
  return inFlight
}

export function getInboxStoreSnapshot(): InboxStoreSnapshot {
  return snapshotCache
}

export function nextInboxStoreSeq(): number {
  return ++reqSeq
}

export function applyInboxDeliveriesUpdate(
  seq: number,
  nextDeliveries: InboxDeliveryRecord[] | undefined,
  nextCounts: InboxCounts | undefined,
  nowMs: number,
): void {
  if (seq < latestAppliedSeq) return
  latestAppliedSeq = seq
  if (nextDeliveries) deliveriesList = nextDeliveries
  serverNowMs = nowMs
  countsState = deriveCounts(deliveriesList, nextCounts, nowMs)
  loaded = true
  emit()
}

export function applyInboxStatesUpdate(
  nextStates: Map<string, InboxPersistedState> | RawInboxSeenState[],
): void {
  stateMap = Array.isArray(nextStates) ? buildMapFromRaw(nextStates) : nextStates
  loaded = true
  emit()
}

export async function snoozeInboxAgent(opts: {
  hostId: number
  server: string
  pane: string
  session?: string
  durationMs?: number
}): Promise<{ snoozed_until: number }> {
  const duration_ms = opts.durationMs ?? DEFAULT_SNOOZE_MS
  const res = await api<{
    host_id: number
    server: string
    pane: string
    snoozed_until: number
    version: number
  }>('POST', '/api/inbox/snooze', {
    host_id: opts.hostId,
    server: opts.server,
    pane: opts.pane,
    session: opts.session ?? '',
    duration_ms,
  })
  const next = new Map(stateMap)
  const key = inboxStateLookupKey(opts.hostId, opts.server, opts.pane)
  const existing = next.get(key)
  const updated: InboxPersistedState = {
    hostId: opts.hostId,
    server: opts.server,
    pane: opts.pane,
    session: opts.session ?? existing?.session ?? '',
    seenAt: existing?.seenAt ?? Date.now(),
    mark: existing?.mark ?? '',
    unread: existing?.unread ?? false,
    version: res.version || (existing?.version ?? 0) + 1,
    snoozedUntil: res.snoozed_until || 0,
    readCursor: existing?.readCursor ?? '',
  }
  next.set(key, updated)
  if (!opts.server) {
    next.set(inboxStatePaneFallbackKey(opts.hostId, opts.pane), updated)
  }
  stateMap = next
  loaded = true
  emit()
  return { snoozed_until: res.snoozed_until || 0 }
}

if (typeof window !== 'undefined') {
  wasPushConnected = isPushConnected()
  onAuthChange(() => {
    resetStoreState()
  })
  onPushInboxStateChanged(() => {
    void refreshInboxState()
  })
  onPushStateChange(() => {
    const connected = isPushConnected()
    if (connected && !wasPushConnected && (loaded || listeners.size > 0)) {
      void refreshInboxState()
    }
    wasPushConnected = connected
  })
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && (loaded || listeners.size > 0)) {
        void refreshInboxState()
      }
    })
  }
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

function getSnapshot(): InboxStoreSnapshot {
  return snapshotCache
}

function getStatesSnapshot(): ReadonlyMap<string, InboxPersistedState> {
  return stateMap
}

export function getInboxStateVersion(): number {
  return stateVer
}

export function useInboxStore(active = true): InboxStoreSnapshot {
  const snap = useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
  useEffect(() => {
    if (active && !loaded) {
      void refreshInboxState()
    }
  }, [active])
  return snap
}

export const useInboxStoreSnapshot = useInboxStore

export function useInboxPersistedStates(active = true): ReadonlyMap<string, InboxPersistedState> {
  const map = useSyncExternalStore(subscribe, getStatesSnapshot, getStatesSnapshot)
  useEffect(() => {
    if (active && !loaded) {
      void refreshInboxState()
    }
  }, [active])
  return map
}

export interface GlobalInboxBadgeState {
  total: number
  asks: number
  pendingDeliveries: number
  hasUrgentAsks: boolean
  stale: boolean
}

// Global badge hook usable by <Rail> and <StatusBar> on ANY page (/hosts, /t, /agents, /inbox),
// independent of whether <AgentsChat> has been mounted.
export function useGlobalInboxBadge(active = true, pollSessions = false): GlobalInboxBadgeState {
  const waiting = useWaitingCount(pollSessions)
  const store = useInboxStore(active)
  return useMemo(() => {
    const asks = waiting.n ?? 0
    const pendingDeliveries = store.counts.pending_deliveries
    const total = asks + pendingDeliveries
    return {
      total,
      asks,
      pendingDeliveries,
      hasUrgentAsks: asks > 0,
      stale: waiting.stale,
    }
  }, [waiting.n, waiting.stale, store.counts.pending_deliveries])
}
