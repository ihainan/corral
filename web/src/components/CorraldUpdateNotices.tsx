import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Info, TriangleAlert, X } from 'lucide-react'
import { ApiError, errorText } from '../api'
import {
  CORRALD_NOTICES_EVENT,
  getCorraldNoticesPayload,
  markCorraldNoticesSeen,
  publishHostCorrald,
  readCachedCorrald,
  triggerCorraldNoticesCheck,
  updateHostCorrald,
  type CorraldPendingScopeChange,
  type CorraldUpdateNotice,
} from '../corraldApi'
import {
  CORRALD_SCOPE_DISMISSED_KEY,
  collapseAutoScopeNotices,
  collapsePendingScopeChanges,
  dismissScopeChangeVersion,
  filterVisibleScopeChanges,
  groupCorraldUpdateNotices,
  parseDismissedScopeMap,
  splitCorraldUpdateNotices,
} from '../corraldLogic'
import { formatList, t } from '../i18n'
import { local } from '../storage'
import { AppLink } from './AppLink'
import { CorraldChangelogDialog, CorraldScopeAlert, formatScopeItem } from './CorraldDialogs'
import { onClearToasts, useToast } from './ui'

const POLL_MS = 60_000

// Fetches unseen corrald update notices and pending high-risk scope consent
// requests across the entire app:
//   - Standard update outcomes -> corner toast (merged success / per-host failure)
//   - Low-risk auto-extended updates -> compact top bar (collapsed when >1 host)
//   - High-risk scope changes -> compact top bar (collapsed when >1 host)
// The top bar publishes its measured height to --corrald-banner-h so every
// layout (desktop, tablet, phone, conversations, terminals, and standard pages)
// shifts down cleanly without ever covering page content.
export function CorraldUpdateNotices({ userId }: { userId?: number }) {
  const toast = useToast()
  const [changelogVersion, setChangelogVersion] = useState<string | null>(null)
  const [autoScopeNotices, setAutoScopeNotices] = useState<CorraldUpdateNotice[]>([])
  const [scopeChanges, setScopeChanges] = useState<CorraldPendingScopeChange[]>([])
  const [dismissedScopeMap, setDismissedScopeMap] = useState<Record<string, string>>(() =>
    parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)),
  )
  const [activeScope, setActiveScope] = useState<CorraldPendingScopeChange | null>(null)
  const [busyHostId, setBusyHostId] = useState<number | null>(null)
  const [bannerError, setBannerError] = useState<{ hostId: number; message: string } | null>(null)

  const bannerRef = useRef<HTMLDivElement | null>(null)
  const toastRef = useRef(toast)
  toastRef.current = toast
  const latestUserIdRef = useRef<number | undefined>(userId)
  latestUserIdRef.current = userId
  const shownStandardIdsRef = useRef<Set<number>>(new Set())
  const markedSeenIdsRef = useRef<Set<number>>(new Set())
  const pendingSeenIdsRef = useRef<Set<number>>(new Set())
  const seenFlushScheduledRef = useRef(false)
  const dismissedNoticeIdsRef = useRef<Set<number>>(new Set())
  const activeControllerRef = useRef<AbortController | null>(null)
  const genRef = useRef(0)

  const scheduleMarkSeen = useCallback((ids: number[]) => {
    const reqUser = latestUserIdRef.current
    if (!reqUser) return
    let added = false
    for (const id of ids) {
      if (markedSeenIdsRef.current.has(id) || pendingSeenIdsRef.current.has(id)) continue
      pendingSeenIdsRef.current.add(id)
      added = true
    }
    if (!added || seenFlushScheduledRef.current) return
    seenFlushScheduledRef.current = true
    queueMicrotask(() => {
      seenFlushScheduledRef.current = false
      if (latestUserIdRef.current !== reqUser) {
        pendingSeenIdsRef.current.clear()
        return
      }
      const batch = [...pendingSeenIdsRef.current]
      pendingSeenIdsRef.current.clear()
      if (batch.length === 0) return
      for (const id of batch) markedSeenIdsRef.current.add(id)
      void markCorraldNoticesSeen(batch).catch(() => {
        if (latestUserIdRef.current !== reqUser) return
        for (const id of batch) markedSeenIdsRef.current.delete(id)
      })
    })
  }, [])

  const resetNoticesState = useCallback((nextUserId: number | undefined) => {
    genRef.current++
    activeControllerRef.current?.abort()
    activeControllerRef.current = null
    shownStandardIdsRef.current.clear()
    markedSeenIdsRef.current.clear()
    pendingSeenIdsRef.current.clear()
    seenFlushScheduledRef.current = false
    dismissedNoticeIdsRef.current.clear()
    setChangelogVersion(null)
    setAutoScopeNotices([])
    setScopeChanges([])
    setActiveScope(null)
    setBusyHostId(null)
    setBannerError(null)
    setDismissedScopeMap(nextUserId ? parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)) : {})
  }, [])

  useLayoutEffect(() => {
    resetNoticesState(userId)
  }, [userId, resetNoticesState])

  useLayoutEffect(
    () =>
      onClearToasts(() => {
        resetNoticesState(undefined)
      }),
    [resetNoticesState],
  )

  const check = useCallback(async (force = false): Promise<CorraldPendingScopeChange[] | null> => {
    const reqUser = latestUserIdRef.current
    if (!reqUser) return null

    // Sync local dismissed scope map in case the host page updated it.
    setDismissedScopeMap(parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)))

    if (activeControllerRef.current) {
      if (!force) return null
      activeControllerRef.current.abort()
      activeControllerRef.current = null
    }
    const ctl = new AbortController()
    const reqGen = ++genRef.current
    activeControllerRef.current = ctl

    const isStale = () =>
      ctl.signal.aborted || genRef.current !== reqGen || latestUserIdRef.current !== reqUser

    try {
      const payload = await getCorraldNoticesPayload(ctl.signal)
      if (isStale()) return null

      const { autoScope, standard } = splitCorraldUpdateNotices(payload.notices)

      // 1. Standard update outcome notices -> unified toast stack, marked seen
      //    only once each notice actually becomes visible on screen.
      const freshStandard = standard.filter((n) => !shownStandardIdsRef.current.has(n.id))
      if (freshStandard.length > 0) {
        const grouped = groupCorraldUpdateNotices(freshStandard)
        if (grouped.allIds.length > 0) {
          for (const id of grouped.allIds) shownStandardIdsRef.current.add(id)

          const failIdsByKey = new Map<string, number[]>()
          for (const n of freshStandard) {
            if (n.success || typeof n.id !== 'number') continue
            const key = `${n.host_id}:${n.old_version}:${n.new_version}`
            const list = failIdsByKey.get(key)
            if (list) list.push(n.id)
            else failIdsByKey.set(key, [n.id])
          }

          if (grouped.mergedSuccess) {
            const ver = grouped.mergedSuccess.version
            const successIds = grouped.mergedSuccess.ids
            toastRef.current.notice({
              title: t('corrald.note.updatedTitle', { version: ver.replace(/^v/, '').split('-')[0] || ver }),
              body: t('corrald.note.updatedHosts', { n: grouped.mergedSuccess.hostCount }),
              action: {
                label: t('corrald.changelogLink'),
                run: () => setChangelogVersion(ver),
              },
              onShown: () => scheduleMarkSeen(successIds),
            })
          }
          for (const f of grouped.failures) {
            const key = `${f.host_id}:${f.old_version}:${f.new_version}`
            const failIds = failIdsByKey.get(key) ?? [f.id]
            toastRef.current.notice({
              title: t('corrald.note.updateFailedTitle', { host: f.host_name || `#${f.host_id}` }),
              body: t('corrald.err.updateFailed', {
                next: f.new_version || '?',
                prev: f.old_version || '?',
              }),
              error: true,
              onShown: () => scheduleMarkSeen(failIds),
            })
          }
        }
      }

      // 2. Low-risk auto-extended notices -> remain in banner until explicitly dismissed.
      const visibleAuto = autoScope.filter((n) => !dismissedNoticeIdsRef.current.has(n.id))
      setAutoScopeNotices(visibleAuto)

      // 3. Pending high-risk scope consent items.
      setScopeChanges(payload.scope_changes)
      setBannerError((prev) =>
        prev && payload.scope_changes.some((c) => c.host_id === prev.hostId) ? prev : null,
      )
      return payload.scope_changes
    } catch (e) {
      if (isStale()) return null
      if (e instanceof ApiError && (e.code === 'aborted' || e.status === 404)) return null
      return null
    } finally {
      if (activeControllerRef.current === ctl) {
        activeControllerRef.current = null
      }
    }
  }, [scheduleMarkSeen])

  useEffect(() => {
    if (!userId) return
    void check()

    const onRefresh = () => void check(true)
    const onVis = () => {
      if (document.visibilityState === 'visible') {
        void check()
      }
    }
    const timer = window.setInterval(() => {
      if (document.visibilityState === 'visible') {
        void check()
      }
    }, POLL_MS)

    window.addEventListener(CORRALD_NOTICES_EVENT, onRefresh)
    document.addEventListener('visibilitychange', onVis)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener(CORRALD_NOTICES_EVENT, onRefresh)
      document.removeEventListener('visibilitychange', onVis)
      activeControllerRef.current?.abort()
      activeControllerRef.current = null
    }
  }, [userId, check])

  const visibleScopeChanges = filterVisibleScopeChanges(scopeChanges, dismissedScopeMap)
  const consentBanner = collapsePendingScopeChanges(visibleScopeChanges)
  const autoBanner = collapseAutoScopeNotices(autoScopeNotices)
  const hasBanners = consentBanner !== null || autoBanner !== null

  useLayoutEffect(() => {
    const root = document.documentElement
    const clear = () => {
      root.style.removeProperty('--corrald-banner-h')
      root.classList.remove('has-corrald-banner')
    }
    if (!hasBanners) {
      clear()
      return
    }
    const el = bannerRef.current
    if (!el) {
      clear()
      return
    }
    const apply = () => {
      const h = Math.ceil(el.getBoundingClientRect().height)
      if (h > 0) {
        root.style.setProperty('--corrald-banner-h', `${h}px`)
        root.classList.add('has-corrald-banner')
      } else {
        clear()
      }
    }
    apply()
    if (typeof ResizeObserver === 'undefined') {
      return clear
    }
    const ro = new ResizeObserver(apply)
    ro.observe(el)
    return () => {
      ro.disconnect()
      clear()
    }
  }, [hasBanners, consentBanner?.kind, consentBanner?.hostCount, autoBanner?.kind, autoBanner?.hostCount])

  const dismissAutoBanner = (ids: number[]) => {
    if (!ids.length) return
    const idSet = new Set(ids)
    for (const id of ids) dismissedNoticeIdsRef.current.add(id)
    setAutoScopeNotices((prev) => prev.filter((n) => !idSet.has(n.id)))
    void markCorraldNoticesSeen(ids).catch(() => {})
  }

  const dismissPendingScopeItems = (items: CorraldPendingScopeChange[]) => {
    let next = dismissedScopeMap
    for (const item of items) {
      next = dismissScopeChangeVersion(next, item.host_id, item.target_version, item.manifest_hash)
    }
    setDismissedScopeMap(next)
    local.set(CORRALD_SCOPE_DISMISSED_KEY, JSON.stringify(next))
    if (activeScope && items.some((i) => i.host_id === activeScope.host_id)) {
      setActiveScope(null)
    }
    if (bannerError && items.some((i) => i.host_id === bannerError.hostId)) {
      setBannerError(null)
    }
  }

  const agreePendingScope = async (item: CorraldPendingScopeChange) => {
    if (busyHostId !== null) return
    setBusyHostId(item.host_id)
    setActiveScope(null)
    setBannerError((prev) => (prev?.hostId === item.host_id ? null : prev))
    try {
      const body: { manifest_hash?: string; base_manifest_hash?: string } = {}
      if (item.manifest_hash) body.manifest_hash = item.manifest_hash
      if (item.base_manifest_hash) body.base_manifest_hash = item.base_manifest_hash
      const op = await updateHostCorrald(item.host_id, body)
      setScopeChanges((prev) => prev.filter((c) => c.host_id !== item.host_id))
      const cached = readCachedCorrald(item.host_id)
      if (cached?.status && op) {
        publishHostCorrald(
          item.host_id,
          { ...cached.status, state: 'updating', op, scope_change: null },
          false,
        )
      }
      triggerCorraldNoticesCheck()
    } catch (e) {
      if (e instanceof ApiError && e.code === 'op_in_progress') {
        setBannerError({ hostId: item.host_id, message: t('corrald.banner.opInProgress') })
        await check(true)
      } else {
        toastRef.current(errorText(e), true)
        const latest = await check(true)
        if (e instanceof ApiError && e.code === 'manifest_changed' && latest) {
          const refreshed = latest.find((c) => c.host_id === item.host_id && c.can_consent)
          if (refreshed) setActiveScope(refreshed)
        }
      }
    } finally {
      setBusyHostId(null)
    }
  }

  return (
    <>
      {hasBanners && (
        <div
          ref={bannerRef}
          className="corrald-global-banners"
          role="region"
          aria-label={t('corrald.banner.regionLabel')}
        >
          {consentBanner &&
            (consentBanner.kind === 'single' && consentBanner.single ? (
              (() => {
                const item = consentBanner.single
                const name = item.host_name || `#${item.host_id}`
                const isBusy = busyHostId === item.host_id
                return (
                  <div
                    key={`consent-${item.host_id}-${item.target_version}-${item.manifest_hash ?? ''}`}
                    className="corrald-banner is-consent"
                    role="status"
                  >
                    <span className="corrald-banner-ic is-warn" aria-hidden="true">
                      <TriangleAlert size={15} strokeWidth={1.75} />
                    </span>
                    <p className="corrald-banner-text">
                      {item.can_consent
                        ? t('corrald.banner.needConsent', { name })
                        : t('corrald.banner.needConsentReadOnly', { name })}
                      {bannerError?.hostId === item.host_id && (
                        <span className="corrald-banner-err" role="alert">
                          {bannerError.message}
                        </span>
                      )}
                    </p>
                    <div className="corrald-banner-acts">
                      {item.can_consent && (
                        <button
                          type="button"
                          className="corrald-banner-btn is-primary"
                          disabled={isBusy}
                          onClick={() => setActiveScope(item)}
                        >
                          {t('corrald.banner.reviewConfirm')}
                        </button>
                      )}
                      <button
                        type="button"
                        className="corrald-banner-btn"
                        disabled={isBusy}
                        onClick={() => dismissPendingScopeItems([item])}
                      >
                        {t('corrald.banner.later')}
                      </button>
                    </div>
                  </div>
                )
              })()
            ) : (
              <div key="consent-multi" className="corrald-banner is-consent" role="status">
                <span className="corrald-banner-ic is-warn" aria-hidden="true">
                  <TriangleAlert size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.needConsentMulti', { n: consentBanner.hostCount })}
                </p>
                <AppLink href="/hosts" className="corrald-banner-link">
                  {t('corrald.banner.viewHosts')}
                </AppLink>
                <div className="corrald-banner-acts">
                  <button
                    type="button"
                    className="corrald-banner-btn"
                    onClick={() => dismissPendingScopeItems(consentBanner.items)}
                  >
                    {t('corrald.banner.later')}
                  </button>
                </div>
              </div>
            ))}

          {autoBanner &&
            (autoBanner.kind === 'single' && autoBanner.hostId ? (
              <div key={`auto-host-${autoBanner.hostId}`} className="corrald-banner is-auto" role="status">
                <span className="corrald-banner-ic is-info" aria-hidden="true">
                  <Info size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.autoExtended', {
                    name: autoBanner.hostName || `#${autoBanner.hostId}`,
                    items: formatList((autoBanner.addedScope ?? []).map(formatScopeItem)),
                  })}
                </p>
                <AppLink href={`/hosts/${autoBanner.hostId}/edit`} className="corrald-banner-link">
                  {t('corrald.banner.viewHost')}
                </AppLink>
                <button
                  type="button"
                  className="corrald-banner-close"
                  aria-label={t('corrald.banner.dismiss')}
                  title={t('corrald.banner.dismiss')}
                  onClick={() => dismissAutoBanner(autoBanner.noticeIds)}
                >
                  <X size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              </div>
            ) : (
              <div key="auto-multi" className="corrald-banner is-auto" role="status">
                <span className="corrald-banner-ic is-info" aria-hidden="true">
                  <Info size={15} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.autoExtendedMulti', { n: autoBanner.hostCount })}
                </p>
                <AppLink href="/hosts" className="corrald-banner-link">
                  {t('corrald.banner.viewHosts')}
                </AppLink>
                <button
                  type="button"
                  className="corrald-banner-close"
                  aria-label={t('corrald.banner.dismiss')}
                  title={t('corrald.banner.dismiss')}
                  onClick={() => dismissAutoBanner(autoBanner.noticeIds)}
                >
                  <X size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              </div>
            ))}
        </div>
      )}

      {activeScope && (
        <CorraldScopeAlert
          hostName={activeScope.host_name || `#${activeScope.host_id}`}
          targetVersion={activeScope.target_version}
          added={activeScope.added}
          summary={activeScope.summary}
          busy={busyHostId === activeScope.host_id}
          onAgree={() => void agreePendingScope(activeScope)}
          onDismiss={() => dismissPendingScopeItems([activeScope])}
          onClose={() => setActiveScope(null)}
        />
      )}

      {changelogVersion !== null && (
        <CorraldChangelogDialog
          currentVersion={changelogVersion}
          onClose={() => setChangelogVersion(null)}
        />
      )}
    </>
  )
}
