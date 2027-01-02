import { api, authGen } from '../api'
import {
  inboxStateLookupKey,
  inboxStatePaneFallbackKey,
  type InboxCounts,
  type InboxDeliveryRecord,
  type InboxDeliveryUpdateAction,
  type InboxDeliveryUpdateItem,
  type InboxDeliveryUpdatedEntry,
  type InboxPersistedState,
} from './inboxPolicy'
import {
  applyInboxDeliveriesUpdate,
  applyInboxStatesUpdate,
  getInboxStoreSnapshot,
  nextInboxStoreSeq,
  refreshInboxState,
  type RawInboxSeenState,
} from './inboxStore'

// Lazy `/inbox`-only write actions (updateInboxDeliveries, markInboxOutcomesRead).
// Kept out of `inboxStore.ts` so eager badge/store consumers (`workbench.tsx`,
// `AgentsChat.tsx`) do not bundle `/inbox` mutation logic into `index-*.js`.

export const INBOX_UPDATE_CHUNK_SIZE = 200
export const MAX_INBOX_ATOMIC_BATCH = 256

export interface InboxDeliveriesUpdatePayload {
  action: InboxDeliveryUpdateAction
  items: InboxDeliveryUpdateItem[]
  duration_ms?: number
  until_ms?: number
  atomic?: boolean
  only_outcome_done?: boolean
}

export interface InboxDeliveriesUpdateResponse {
  updated: InboxDeliveryUpdatedEntry[]
  skipped_conflict: number[]
  skipped_blocked: number[]
  skipped_not_found: number[]
  deliveries?: InboxDeliveryRecord[]
  counts?: InboxCounts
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

export async function updateInboxDeliveries(
  payload: InboxDeliveriesUpdatePayload,
): Promise<InboxDeliveriesUpdateResponse> {
  const allItems = payload.items.filter((x) => x && Number.isFinite(x.id) && x.id > 0)
  if (allItems.length === 0) {
    const snap = getInboxStoreSnapshot()
    return {
      updated: [],
      skipped_conflict: [],
      skipped_blocked: [],
      skipped_not_found: [],
      deliveries: [...snap.deliveries],
      counts: snap.counts,
      now: snap.now || Date.now(),
    }
  }
  if (payload.atomic && allItems.length > MAX_INBOX_ATOMIC_BATCH) {
    throw new Error(`atomic inbox update exceeds max batch size (${MAX_INBOX_ATOMIC_BATCH})`)
  }
  const gen = authGen()
  const updated: InboxDeliveryUpdatedEntry[] = []
  const skippedConflict: number[] = []
  const skippedBlocked: number[] = []
  const skippedNotFound: number[] = []
  let lastDeliveries: InboxDeliveryRecord[] | undefined
  let lastCounts: InboxCounts | undefined
  let lastNow = Date.now()

  const chunkSize = payload.atomic ? allItems.length : INBOX_UPDATE_CHUNK_SIZE
  for (let i = 0; i < allItems.length; i += chunkSize) {
    const chunk = allItems.slice(i, i + chunkSize)
    const body: Record<string, unknown> = {
      action: payload.action,
      items: chunk,
    }
    if (payload.duration_ms !== undefined && payload.duration_ms > 0) {
      body.duration_ms = payload.duration_ms
    }
    if (payload.until_ms !== undefined && payload.until_ms > 0) {
      body.until_ms = payload.until_ms
    }
    if (payload.atomic) {
      body.atomic = true
    }
    if (payload.only_outcome_done) {
      body.only_outcome_done = true
    }
    const seq = nextInboxStoreSeq()
    const res = await api<InboxDeliveriesUpdateResponse>('POST', '/api/inbox/deliveries/update', body)
    if (authGen() !== gen) {
      return {
        updated,
        skipped_conflict: skippedConflict,
        skipped_blocked: skippedBlocked,
        skipped_not_found: skippedNotFound,
      }
    }
    if (Array.isArray(res?.updated)) updated.push(...res.updated)
    if (Array.isArray(res?.skipped_conflict)) skippedConflict.push(...res.skipped_conflict)
    if (Array.isArray(res?.skipped_blocked)) skippedBlocked.push(...res.skipped_blocked)
    if (Array.isArray(res?.skipped_not_found)) skippedNotFound.push(...res.skipped_not_found)
    if (typeof res?.now === 'number' && res.now > 0) lastNow = res.now
    if (Array.isArray(res?.deliveries)) {
      lastDeliveries = res.deliveries.filter(
        (d): d is InboxDeliveryRecord => !!d && typeof d.id === 'number' && d.id > 0,
      )
    }
    if (res?.counts) lastCounts = res.counts

    if (lastDeliveries || lastCounts) {
      applyInboxDeliveriesUpdate(seq, lastDeliveries, lastCounts, lastNow)
    }
  }

  const snap = getInboxStoreSnapshot()
  return {
    updated,
    skipped_conflict: skippedConflict,
    skipped_blocked: skippedBlocked,
    skipped_not_found: skippedNotFound,
    deliveries: lastDeliveries ?? [...snap.deliveries],
    counts: lastCounts ?? snap.counts,
    now: lastNow,
  }
}

export async function markInboxOutcomesRead(
  items: MarkOutcomeReadPayloadItem[],
): Promise<MarkOutcomesReadResponse> {
  if (items.length === 0) return { marked: 0, skipped_blocked: [] }
  const res = await api<MarkOutcomesReadResponse>('POST', '/api/inbox/mark-outcomes-read', { items })
  if (Array.isArray(res?.states)) {
    applyInboxStatesUpdate(res.states)
  } else {
    const next = new Map(getInboxStoreSnapshot().states)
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
    applyInboxStatesUpdate(next)
  }
  void refreshInboxState()
  return res
}
