import { useCallback, useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from 'react'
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
import { observeMainContentAnchor, type MainContentAnchor } from './inPageAlertAnchor'
import { useToast } from './ui'

const POLL_MS = 60_000

// Fetches unseen corrald update notices and pending high-risk scope consent
// requests across the entire app:
//   - Standard update outcomes -> corner toast (merged success / per-host failure)
//   - Low-risk auto-extended updates -> dismissible app-wide top banner with host link
//   - High-risk scope changes -> app-wide top banner with review/confirm or info line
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
  const [anchor, setAnchor] = useState<MainContentAnchor>({ top: 0, right: 0, left: 0 })

  const toastRef = useRef(toast)
  toastRef.current = toast
  const latestUserIdRef = useRef<number | undefined>(userId)
  latestUserIdRef.current = userId
  const shownStandardIdsRef = useRef<Set<number>>(new Set())
  const dismissedNoticeIdsRef = useRef<Set<number>>(new Set())
  const activeControllerRef = useRef<AbortController | null>(null)
  const genRef = useRef(0)

  useLayoutEffect(() => {
    genRef.current++
    activeControllerRef.current?.abort()
    activeControllerRef.current = null
    shownStandardIdsRef.current.clear()
    dismissedNoticeIdsRef.current.clear()
    setChangelogVersion(null)
    setAutoScopeNotices([])
    setScopeChanges([])
    setActiveScope(null)
    setBusyHostId(null)
    setDismissedScopeMap(userId ? parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)) : {})
  }, [userId])

  const check = useCallback(async () => {
    const reqUser = latestUserIdRef.current
    if (!reqUser) return

    // Sync local dismissed scope map in case the host page updated it.
    setDismissedScopeMap(parseDismissedScopeMap(local.get(CORRALD_SCOPE_DISMISSED_KEY)))

    if (activeControllerRef.current) return
    const ctl = new AbortController()
    const reqGen = ++genRef.current
    activeControllerRef.current = ctl

    const isStale = () =>
      ctl.signal.aborted || genRef.current !== reqGen || latestUserIdRef.current !== reqUser

    try {
      const payload = await getCorraldNoticesPayload(ctl.signal)
      if (isStale()) return

      const { autoScope, standard } = splitCorraldUpdateNotices(payload.notices)

      // 1. Standard update outcome notices -> corner toasts, marked seen immediately.
      const freshStandard = standard.filter((n) => !shownStandardIdsRef.current.has(n.id))
      if (freshStandard.length > 0) {
        const grouped = groupCorraldUpdateNotices(freshStandard)
        if (grouped.allIds.length > 0) {
          for (const id of grouped.allIds) shownStandardIdsRef.current.add(id)
          void markCorraldNoticesSeen(grouped.allIds).catch(() => {})

          if (grouped.mergedSuccess) {
            const ver = grouped.mergedSuccess.version
            toastRef.current.notice({
              title: t('corrald.note.updatedTitle', { version: ver.replace(/^v/, '').split('-')[0] || ver }),
              body: t('corrald.note.updatedHosts', { n: grouped.mergedSuccess.hostCount }),
              action: {
                label: t('corrald.changelogLink'),
                run: () => setChangelogVersion(ver),
              },
            })
          }
          for (const f of grouped.failures) {
            toastRef.current.notice({
              title: t('corrald.note.updateFailedTitle', { host: f.host_name || `#${f.host_id}` }),
              body: t('corrald.err.updateFailed', {
                next: f.new_version || '?',
                prev: f.old_version || '?',
              }),
              error: true,
            })
          }
        }
      }

      // 2. Low-risk auto-extended notices -> remain in banner until explicitly dismissed.
      const visibleAuto = autoScope.filter((n) => !dismissedNoticeIdsRef.current.has(n.id))
      setAutoScopeNotices(visibleAuto)

      // 3. Pending high-risk scope consent items.
      setScopeChanges(payload.scope_changes)
    } catch (e) {
      if (isStale()) return
      if (e instanceof ApiError && (e.code === 'aborted' || e.status === 404)) return
    } finally {
      if (activeControllerRef.current === ctl) {
        activeControllerRef.current = null
      }
    }
  }, [])

  useEffect(() => {
    if (!userId) return
    void check()

    const onRefresh = () => void check()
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
  const hasBanners = autoScopeNotices.length > 0 || visibleScopeChanges.length > 0

  useEffect(() => {
    if (!hasBanners) return
    return observeMainContentAnchor(setAnchor)
  }, [hasBanners])

  const dismissAutoNotice = (notice: CorraldUpdateNotice) => {
    dismissedNoticeIdsRef.current.add(notice.id)
    setAutoScopeNotices((prev) => prev.filter((n) => n.id !== notice.id))
    void markCorraldNoticesSeen([notice.id]).catch(() => {})
  }

  const dismissPendingScope = (item: CorraldPendingScopeChange) => {
    const next = dismissScopeChangeVersion(dismissedScopeMap, item.host_id, item.target_version)
    setDismissedScopeMap(next)
    local.set(CORRALD_SCOPE_DISMISSED_KEY, JSON.stringify(next))
    if (activeScope?.host_id === item.host_id) setActiveScope(null)
  }

  const agreePendingScope = async (item: CorraldPendingScopeChange) => {
    if (busyHostId !== null) return
    setBusyHostId(item.host_id)
    setActiveScope(null)
    try {
      const op = await updateHostCorrald(
        item.host_id,
        item.manifest_hash ? { manifest_hash: item.manifest_hash } : {},
      )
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
      toastRef.current(errorText(e), true)
      void check()
    } finally {
      setBusyHostId(null)
    }
  }

  const bannerStyle = {
    '--corrald-banner-top': `${anchor.top}px`,
    '--corrald-banner-right': `${anchor.right}px`,
    '--corrald-banner-left': `${anchor.left}px`,
  } as CSSProperties

  return (
    <>
      {hasBanners && (
        <div
          className="corrald-global-banners"
          style={bannerStyle}
          role="region"
          aria-label={t('corrald.banner.regionLabel')}
        >
          {visibleScopeChanges.map((item) => {
            const name = item.host_name || `#${item.host_id}`
            const isBusy = busyHostId === item.host_id
            return (
              <div
                key={`consent-${item.host_id}-${item.target_version}`}
                className="corrald-banner is-consent"
                role="status"
              >
                <span className="corrald-banner-ic is-warn" aria-hidden="true">
                  <TriangleAlert size={16} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {item.can_consent
                    ? t('corrald.banner.needConsent', { name })
                    : t('corrald.banner.needConsentReadOnly', { name })}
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
                    onClick={() => dismissPendingScope(item)}
                  >
                    {t('corrald.banner.later')}
                  </button>
                </div>
              </div>
            )
          })}

          {autoScopeNotices.map((notice) => {
            const name = notice.host_name || `#${notice.host_id}`
            const items = formatList((notice.added_scope ?? []).map(formatScopeItem))
            return (
              <div key={`auto-${notice.id}`} className="corrald-banner is-auto" role="status">
                <span className="corrald-banner-ic is-info" aria-hidden="true">
                  <Info size={16} strokeWidth={1.75} />
                </span>
                <p className="corrald-banner-text">
                  {t('corrald.banner.autoExtended', { name, items })}{' '}
                  <AppLink
                    href={`/hosts/${notice.host_id}/edit`}
                    className="corrald-banner-link"
                  >
                    {t('corrald.banner.viewHost')}
                  </AppLink>
                </p>
                <button
                  type="button"
                  className="corrald-banner-close"
                  aria-label={t('corrald.banner.dismiss')}
                  title={t('corrald.banner.dismiss')}
                  onClick={() => dismissAutoNotice(notice)}
                >
                  <X size={14} strokeWidth={1.75} aria-hidden="true" />
                </button>
              </div>
            )
          })}
        </div>
      )}

      {activeScope && (
        <CorraldScopeAlert
          targetVersion={activeScope.target_version}
          added={activeScope.added}
          summary={activeScope.summary}
          busy={busyHostId === activeScope.host_id}
          onAgree={() => void agreePendingScope(activeScope)}
          onDismiss={() => dismissPendingScope(activeScope)}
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
