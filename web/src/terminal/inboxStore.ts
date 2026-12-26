import { useEffect, useSyncExternalStore } from 'react'
import { api, authGen, onAuthChange } from '../api'
import {
  DEFAULT_SNOOZE_MS,
  inboxStateLookupKey,
  inboxStatePaneFallbackKey,
  type InboxPersistedState,
} from './inboxPolicy'
import { onPushInboxStateChanged } from './pushEvents'

// Shared Focus Inbox persisted state store backed by:
// - GET  /api/inbox/state
// - POST /api/inbox/snooze
// - POST /api/inbox/mark-outcomes-read
// - /api/events/ws { t: 'inbox_state_changed' }

interface RawInboxSeenState {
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
  now?: number
}

export interface MarkOutcomeReadPayloadItem {
  host_id: number
  server: string
  pane: string
  session?: string
  session_id?: string
  round?: number
  mark?: string
  read_cursor: string
}

export interface MarkOutcomesReadResponse {
  marked: number
  skipped_blocked?: string[]
  states?: RawInboxSeenState[]
  now?: number
}

let stateMap = new Map<string, InboxPersistedState>()
let stateVer = 0
let loaded = false
let inFlight: Promise<void> | null = null
const listeners = new Set<() => void>()

function emit() {
  stateVer++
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
    // Only populate the empty-server fallback slot for legacy records that
    // actually have an empty server key; never leak custom-socket state across sockets.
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

export function refreshInboxState(): Promise<void> {
  if (inFlight) return inFlight
  const gen = authGen()
  const p = api<InboxStateResponse>('GET', '/api/inbox/state')
    .then((res) => {
      if (authGen() !== gen) return
      stateMap = buildMapFromRaw(res?.states)
      loaded = true
      emit()
    })
    .catch(() => {
      // Keep previous cached map on transient network error.
    })
    .finally(() => {
      if (inFlight === p) inFlight = null
    })
  inFlight = p
  return p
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

export async function markInboxOutcomesRead(
  items: MarkOutcomeReadPayloadItem[],
): Promise<MarkOutcomesReadResponse> {
  if (items.length === 0) return { marked: 0, skipped_blocked: [] }
  const res = await api<MarkOutcomesReadResponse>('POST', '/api/inbox/mark-outcomes-read', { items })
  if (Array.isArray(res?.states)) {
    stateMap = buildMapFromRaw(res.states)
  } else {
    const next = new Map(stateMap)
    const skipped = new Set(res?.skipped_blocked ?? [])
    for (const it of items) {
      if (skipped.has(it.pane)) continue
      const key = inboxStateLookupKey(it.host_id, it.server, it.pane)
      const existing = next.get(key)
      const updated: InboxPersistedState = {
        hostId: it.host_id,
        server: it.server,
        pane: it.pane,
        session: it.session ?? existing?.session ?? '',
        seenAt: Date.now(),
        mark: it.mark ?? existing?.mark ?? '',
        unread: false,
        version: (existing?.version ?? 0) + 1,
        snoozedUntil: existing?.snoozedUntil ?? 0,
        readCursor: it.read_cursor,
      }
      next.set(key, updated)
      if (!it.server) {
        next.set(inboxStatePaneFallbackKey(it.host_id, it.pane), updated)
      }
    }
    stateMap = next
  }
  loaded = true
  emit()
  return res
}

if (typeof window !== 'undefined') {
  onAuthChange(() => {
    stateMap = new Map()
    loaded = false
    emit()
  })
  onPushInboxStateChanged(() => {
    void refreshInboxState()
  })
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn)
  return () => {
    listeners.delete(fn)
  }
}

function getSnapshot(): Map<string, InboxPersistedState> {
  return stateMap
}

export function getInboxStateVersion(): number {
  return stateVer
}

export function useInboxPersistedStates(active = true): ReadonlyMap<string, InboxPersistedState> {
  const map = useSyncExternalStore(subscribe, getSnapshot, getSnapshot)
  useEffect(() => {
    if (active && !loaded) {
      void refreshInboxState()
    }
  }, [active])
  return map
}
