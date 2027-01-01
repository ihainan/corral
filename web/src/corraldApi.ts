// REST client for the host helper daemon (corrald), matching spec section 8.
import { api, ApiError, authGen, onAuthChange } from './api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from './loadRetry'
import {
  clearActiveColdStartCorraldSteps,
  getActiveColdStartCorraldStep,
  setActiveColdStartCorraldStep,
  subscribeColdStartCorraldStep,
  type CorraldAdminPolicy,
  type CorraldChangelog,
  type CorraldHint,
  type CorraldHintResponse,
  type CorraldNoticesPayload,
  type CorraldOp,
  type CorraldPendingScopeChange,
  type CorraldStatus,
  type CorraldUpdateNotice,
  type DeleteHostOptions,
  type DeleteHostResult,
} from './corraldLogic'

export {
  clearActiveColdStartCorraldSteps,
  getActiveColdStartCorraldStep,
  setActiveColdStartCorraldStep,
  subscribeColdStartCorraldStep,
}

export type {
  ActiveColdStartCorraldStep,
  CorraldActionId,
  CorraldAdminPolicy,
  CorraldAutoAddedScope,
  CorraldChangelog,
  CorraldChangelogEntry,
  CorraldConsent,
  CorraldError,
  CorraldFailureKind,
  CorraldFailureModel,
  CorraldHint,
  CorraldHintCachedStatus,
  CorraldHintController,
  CorraldHintControllerDeps,
  CorraldHintControllerState,
  CorraldHintMessageKey,
  CorraldHintOp,
  CorraldHintReason,
  CorraldHintResponse,
  CorraldLeftItem,
  CorraldNoticesPayload,
  CorraldOp,
  CorraldOpKind,
  CorraldOpState,
  CorraldPendingScopeChange,
  CorraldPerfCompareItem,
  CorraldProgressModel,
  CorraldRemoveOutcome,
  CorraldRunning,
  CorraldScopeChange,
  CorraldSectionMode,
  CorraldSectionModel,
  CorraldState,
  CorraldStatus,
  CorraldStatusBarModel,
  CorraldTransition,
  CorraldUpdateNotice,
  CorraldUsers,
  DeleteHostCleanupSummary,
  DeleteHostOptions,
  DeleteHostOutcome,
  DeleteHostResult,
  GroupedCorraldUpdateNotices,
  ScopeItemLabelSpec,
  VscodeCleanupOutcome,
} from './corraldLogic'

export interface CorraldReadme {
  content: string
  title?: string
  manifest_hash?: string
  format: 'markdown' | 'text'
}

// Returns null when the gateway reports corrald unavailable (404/403 or null body).
export async function getHostCorrald(hostId: number, signal?: AbortSignal): Promise<CorraldStatus | null> {
  try {
    const res = await api<CorraldStatus | null>('GET', `/api/hosts/${hostId}/corrald`, undefined, {
      timeoutMs: 15000,
      signal,
      noEarlyRetry: true,
    })
    return res ?? null
  } catch (e) {
    if (e instanceof ApiError && (e.status === 404 || e.status === 403)) return null
    throw e
  }
}

export async function installHostCorrald(
  hostId: number,
  body: { manifest_hash?: string; rebind?: boolean } = {},
): Promise<CorraldOp> {
  const op = await api<CorraldOp>('POST', `/api/hosts/${hostId}/corrald/install`, body)
  triggerCorraldHintsCheck()
  return op
}

export async function cancelHostCorrald(hostId: number): Promise<CorraldOp> {
  return api<CorraldOp>('POST', `/api/hosts/${hostId}/corrald/cancel`)
}

export async function pauseHostCorrald(hostId: number): Promise<void> {
  await api('POST', `/api/hosts/${hostId}/corrald/pause`)
}

export async function resumeHostCorrald(hostId: number): Promise<void> {
  await api('POST', `/api/hosts/${hostId}/corrald/resume`)
}

export async function removeHostCorrald(hostId: number): Promise<CorraldOp> {
  return api<CorraldOp>('POST', `/api/hosts/${hostId}/corrald/remove`)
}

export async function updateHostCorrald(
  hostId: number,
  body: { manifest_hash?: string; base_manifest_hash?: string; replace?: boolean } = {},
): Promise<CorraldOp> {
  return api<CorraldOp>('POST', `/api/hosts/${hostId}/corrald/update`, body)
}

export async function retryHostCorrald(hostId: number): Promise<CorraldOp> {
  return api<CorraldOp>('POST', `/api/hosts/${hostId}/corrald/retry`)
}

export async function deleteHostWithOptions(
  hostId: number,
  opts?: DeleteHostOptions,
): Promise<DeleteHostResult | null> {
  return api<DeleteHostResult | null>('DELETE', `/api/hosts/${hostId}`, opts)
}

export async function getCorraldReadme(signal?: AbortSignal, lang?: string): Promise<CorraldReadme> {
  const qs = lang ? `?lang=${encodeURIComponent(lang)}` : ''
  return api<CorraldReadme>('GET', '/api/corrald/readme' + qs, undefined, { signal })
}

export async function getCorraldChangelog(version?: string, signal?: AbortSignal): Promise<CorraldChangelog> {
  const qs = version ? `?version=${encodeURIComponent(version)}` : ''
  return api<CorraldChangelog>('GET', '/api/corrald/changelog' + qs, undefined, { signal })
}

export async function markCorraldChangelogSeen(version: string, release?: number): Promise<void> {
  await api('POST', '/api/corrald/changelog/seen', { version, ...(release ? { release } : {}) })
}

export async function getCorraldNoticesPayload(signal?: AbortSignal): Promise<CorraldNoticesPayload> {
  const res = await api<{ notices?: CorraldUpdateNotice[]; scope_changes?: CorraldPendingScopeChange[] }>(
    'GET',
    '/api/corrald/notices',
    undefined,
    { signal },
  )
  return {
    notices: Array.isArray(res?.notices) ? res.notices : [],
    scope_changes: Array.isArray(res?.scope_changes) ? res.scope_changes : [],
  }
}

export async function getCorraldNotices(signal?: AbortSignal): Promise<CorraldUpdateNotice[]> {
  const res = await getCorraldNoticesPayload(signal)
  return res.notices
}

export async function markCorraldNoticesSeen(ids: number[]): Promise<void> {
  if (ids.length === 0) return
  await api('POST', '/api/corrald/notices/seen', { ids })
}

export async function getAdminCorraldPolicy(signal?: AbortSignal): Promise<CorraldAdminPolicy> {
  return api<CorraldAdminPolicy>('GET', '/api/admin/corrald', undefined, { signal })
}

export async function setAdminCorraldPolicy(allowed: boolean): Promise<CorraldAdminPolicy> {
  const res = await api<CorraldAdminPolicy>('PUT', '/api/admin/corrald', { allowed })
  if (!res.allowed) {
    for (const [hostId, entry] of cache) {
      if (entry.status) {
        publishHostCorrald(hostId, { ...entry.status, admin_disabled: true }, entry.unavailable)
      }
    }
    for (const fn of adminPolicyListeners) fn(true)
  } else {
    for (const fn of adminPolicyListeners) fn(false)
  }
  triggerCorraldHintsCheck()
  return res
}

export const CORRALD_NOTICES_EVENT = 'corral.corraldNoticesRefresh'
export const CORRALD_HINTS_EVENT = 'corral.corraldHintsRefresh'

export function triggerCorraldNoticesCheck() {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent(CORRALD_NOTICES_EVENT))
  }
}

export function triggerCorraldHintsCheck(detail?: { resetSession?: boolean }) {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent(CORRALD_HINTS_EVENT, { detail }))
  }
}

// Fetch the single most recent eligible contextual corrald hint and current
// per-user reset generation.
export async function getCorraldHint(signal?: AbortSignal): Promise<CorraldHintResponse> {
  try {
    const res = await api<{ hint?: CorraldHint | null; generation?: number }>('GET', '/api/corrald/hints', undefined, { signal })
    const generation = typeof res?.generation === 'number' && Number.isFinite(res.generation) ? res.generation : 0
    return { hint: res?.hint ?? null, generation }
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { hint: null, generation: 0 }
    throw e
  }
}

export async function claimCorraldHintShown(hostId: number, generation = 0): Promise<boolean> {
  const res = await api<{ claimed?: boolean }>('POST', `/api/hosts/${hostId}/corrald/hint/shown`, { generation })
  return res?.claimed === true
}

export async function dismissCorraldHint(hostId: number, generation = 0): Promise<void> {
  await api('POST', `/api/hosts/${hostId}/corrald/hint/dismiss`, { generation })
}

// Lightweight shared pub/sub cache per host so HostEdit, the workbench
// status bar, and the contextual hint bar stay in sync without duplicate fetches.
type Listener = (status: CorraldStatus | null, unavailable?: boolean) => void
type AdminPolicyListener = (adminDisabled: boolean) => void
const cache = new Map<number, { at: number; status: CorraldStatus | null; unavailable?: boolean }>()
const listeners = new Map<number, Set<Listener>>()
const adminPolicyListeners = new Set<AdminPolicyListener>()
const CACHE_TTL_MS = 30_000

export function readCachedCorrald(hostId: number): { status: CorraldStatus | null; unavailable?: boolean } | undefined {
  const hit = cache.get(hostId)
  if (!hit) return undefined
  if (Date.now() - hit.at > CACHE_TTL_MS && !hit.unavailable) return undefined
  return { status: hit.status, unavailable: hit.unavailable }
}

type FirstLoadEntry = {
  refs: number
  answered: boolean
  ctl: LoadRetryController
  unbind: () => void
}
const firstLoads = new Map<number, FirstLoadEntry>()

// Shared ref-counted first-load retry per host using loadRetry.ts so
// CorraldStatusBarItem and CorraldSection never double requests for the same host.
// refreshIfCached (the host page) asks once more even when an answer is known, "unavailable" too: the
// administrator may have turned the component on since.
export function acquireHostCorraldFirstLoad(
  hostId: number,
  opts?: { refreshIfCached?: boolean },
): () => void {
  const cached = readCachedCorrald(hostId)
  if (cached?.unavailable && !opts?.refreshIfCached) return () => {}
  let entry = firstLoads.get(hostId)
  if (entry) {
    entry.refs++
    // (An answer older than the cache is gone for the one that mounts now: ask again.)
    if ((opts?.refreshIfCached || !cached) && entry.answered && !entry.ctl.isInFlight()) {
      entry.ctl.trigger()
    }
  } else {
    const created: FirstLoadEntry = {
      refs: 1,
      answered: cached !== undefined,
      ctl: null as unknown as LoadRetryController,
      unbind: () => {},
    }
    created.ctl = createLoadRetryController<CorraldStatus | null>({
      load: (signal) => getHostCorrald(hostId, signal),
      hasData: () => created.answered,
      isHidden: () => typeof document !== 'undefined' && document.hidden,
      selfRetry: false,
      getAuthGen: authGen,
      onSuccess: (s) => {
        created.answered = true
        publishHostCorrald(hostId, s, s === null)
      },
      onError: () => {},
    })
    created.unbind = bindLoadRetryBrowserEvents(created.ctl, (cb) =>
      onAuthChange(() => {
        if (firstLoads.get(hostId) === created) firstLoads.delete(hostId)
        cb()
        created.unbind()
      }),
    )
    firstLoads.set(hostId, created)
    entry = created
    if (!created.answered || opts?.refreshIfCached) {
      created.ctl.trigger()
    }
  }
  const own = entry
  let released = false
  return () => {
    if (released) return
    released = true
    const cur = firstLoads.get(hostId)
    if (cur !== own) return
    cur.refs--
    if (cur.refs <= 0) {
      firstLoads.delete(hostId)
      cur.unbind()
    }
  }
}

export function publishHostCorrald(hostId: number, status: CorraldStatus | null, unavailable = false) {
  cache.set(hostId, { at: Date.now(), status, unavailable })
  const entry = firstLoads.get(hostId)
  if (entry && !entry.answered) {
    entry.answered = true
    entry.ctl.markLoaded()
  }
  for (const fn of listeners.get(hostId) ?? []) fn(status, unavailable)
}

export function subscribeHostCorrald(hostId: number, fn: Listener): () => void {
  let set = listeners.get(hostId)
  if (!set) {
    set = new Set()
    listeners.set(hostId, set)
  }
  set.add(fn)
  return () => {
    set!.delete(fn)
    if (set!.size === 0) listeners.delete(hostId)
  }
}

export function subscribeAdminCorraldPolicy(fn: AdminPolicyListener): () => void {
  adminPolicyListeners.add(fn)
  return () => {
    adminPolicyListeners.delete(fn)
  }
}

export function forgetCorraldCache() {
  cache.clear()
  for (const entry of firstLoads.values()) entry.unbind()
  firstLoads.clear()
  clearActiveColdStartCorraldSteps()
}
