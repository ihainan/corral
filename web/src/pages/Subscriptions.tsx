import { useCallback, useEffect, useId, useMemo, useState } from 'react'
import { AlertTriangle, ChevronLeft, Info, RefreshCw } from 'lucide-react'
import { api, ApiError, errorText, type Host } from '../api'
import { useConnect } from '../connect'
import { formatDateTime, getLang, t } from '../i18n'
import { navigate } from '../router'
import { LoadError, useToast } from '../components/ui'
import { AgentIcon } from '../terminal/agentIcons'
import { quotaPlanLabel } from '../terminal/quotaPlan'
import { whenText } from './pageText'
import {
  effectiveWindowTone,
  formatCooldownShort,
  formatCreditsAmount,
  formatForecastSummary,
  formatRefreshWaitButton,
  formatResetCountdown,
  hasRefreshingSubscriptions,
  isSubscriptionStale,
  isSubscriptionUnfetched,
  providerDisplayName,
  providerIconProgram,
  refreshableSubscriptions,
  refreshCooldownRemaining,
  scopedAllowancePct,
  sortSubscriptions,
  startSubscriptionRefreshPoll,
  subscriptionBackgroundErrorKey,
  subscriptionCreditsState,
  subscriptionHostsSummary,
  subscriptionPrimaryHost,
  subscriptionRefreshButtonState,
  subscriptionRefreshErrorKey,
  subscriptionRefreshResultToastKey,
  subscriptionSourceCopy,
  subscriptionUpdateMode,
  subscriptionWindowDetailMode,
  subscriptionWindowForecast,
  subscriptionWindowState,
  validWeeklyScoped,
  type ForecastWindowKind,
  type SubQuotaCredits,
  type SubQuotaScopedLimit,
  type SubQuotaWindow,
  type SubscriptionItem,
  type SubscriptionRefreshResponse,
  type SubscriptionsListResponse,
} from '../terminal/subscriptions'

function WindowRow({
  label,
  kind,
  win,
  nowSec,
  stale,
}: {
  label: string
  kind: ForecastWindowKind
  win: SubQuotaWindow
  nowSec: number
  stale: boolean
}) {
  const lang = getLang()
  const st = subscriptionWindowState(win, nowSec, stale)
  const mode = subscriptionWindowDetailMode(win.resets_at, nowSec, stale)
  const fc = subscriptionWindowForecast(kind, win.used, win.resets_at, nowSec, stale)
  const tone = effectiveWindowTone(st.tone, fc)
  const resetAtText = mode === 'countdown' && win.resets_at > 0 ? formatDateTime(win.resets_at * 1000) : ''
  const countdown = mode === 'countdown' ? formatResetCountdown(win.resets_at, nowSec, lang) : ''
  let detail: string
  let fullTitle: string
  if (mode === 'expired') {
    detail = t('subs.windowCompactReset')
    fullTitle = t('subs.windowReset', { n: st.usedPct })
  } else if (mode === 'stale') {
    detail = `${st.usedPct}%`
    fullTitle = t('subs.windowUsedStale', { n: st.usedPct })
  } else if (mode === 'countdown') {
    detail = t('subs.windowCompactUsed', { n: st.usedPct, in: countdown })
    fullTitle = resetAtText
      ? `${t('subs.windowUsed', { n: st.usedPct, in: countdown })} (${resetAtText})`
      : t('subs.windowUsed', { n: st.usedPct, in: countdown })
  } else {
    detail = `${st.usedPct}%`
    fullTitle = t('subs.windowUsedNoReset', { n: st.usedPct })
  }
  const toneCls = tone ? ` is-${tone}` : ''
  const showProj = !st.expired && fc.status !== 'none' && fc.barEndPct !== undefined && fc.barEndPct > st.usedPct
  const forecastText = formatForecastSummary(fc, nowSec, lang)
  return (
    <div className="subs-win">
      <div className="subs-win-row">
        <span className="subs-win-name">{label}</span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : st.usedPct}%` }} />
          {showProj && (
            <span
              className="subs-bar-proj"
              style={{ left: `${st.usedPct}%`, width: `${Math.max(0, fc.barEndPct! - st.usedPct)}%` }}
            />
          )}
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
      {forecastText && <div className={'subs-forecast' + (tone ? ` is-${tone}` : ' is-warn')}>{forecastText}</div>}
    </div>
  )
}

function ScopedWindowRow({ entry, nowSec, stale }: { entry: SubQuotaScopedLimit; nowSec: number; stale: boolean }) {
  const lang = getLang()
  const st = subscriptionWindowState(entry, nowSec, stale)
  const mode = subscriptionWindowDetailMode(entry.resets_at, nowSec, stale)
  const fc = subscriptionWindowForecast('weekly', entry.used, entry.resets_at, nowSec, stale)
  const tone = effectiveWindowTone(st.tone, fc)
  const cap = scopedAllowancePct(entry)
  const resetAtText = mode === 'countdown' && entry.resets_at > 0 ? formatDateTime(entry.resets_at * 1000) : ''
  const countdown = mode === 'countdown' ? formatResetCountdown(entry.resets_at, nowSec, lang) : ''
  let detail: string
  let fullTitle: string
  if (mode === 'expired') {
    detail = t('subs.windowCompactReset')
    fullTitle = cap !== undefined ? t('subs.scopedReset', { n: st.usedPct, cap }) : t('subs.windowReset', { n: st.usedPct })
  } else if (mode === 'stale') {
    detail = `${st.usedPct}%`
    fullTitle = cap !== undefined ? t('subs.scopedUsedStale', { n: st.usedPct, cap }) : t('subs.windowUsedStale', { n: st.usedPct })
  } else if (mode === 'countdown') {
    detail = t('subs.windowCompactUsed', { n: st.usedPct, in: countdown })
    const base =
      cap !== undefined
        ? t('subs.scopedUsed', { n: st.usedPct, cap, in: countdown })
        : t('subs.windowUsed', { n: st.usedPct, in: countdown })
    fullTitle = resetAtText ? `${base} (${resetAtText})` : base
  } else {
    detail = `${st.usedPct}%`
    fullTitle = cap !== undefined ? t('subs.scopedUsedNoReset', { n: st.usedPct, cap }) : t('subs.windowUsedNoReset', { n: st.usedPct })
  }
  const toneCls = tone ? ` is-${tone}` : ''
  const showProj = !st.expired && fc.status !== 'none' && fc.barEndPct !== undefined && fc.barEndPct > st.usedPct
  const forecastText = formatForecastSummary(fc, nowSec, lang)
  return (
    <div className="subs-win is-scoped">
      <div className="subs-win-row">
        <span className="subs-win-name" title={entry.name}>
          {entry.name}
        </span>
        <div className={'subs-bar is-scoped' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : st.usedPct}%` }} />
          {showProj && (
            <span
              className="subs-bar-proj"
              style={{ left: `${st.usedPct}%`, width: `${Math.max(0, fc.barEndPct! - st.usedPct)}%` }}
            />
          )}
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
      {forecastText && <div className={'subs-forecast' + (tone ? ` is-${tone}` : ' is-warn')}>{forecastText}</div>}
    </div>
  )
}

function CreditsRow({ credits, nowSec, stale }: { credits: SubQuotaCredits; nowSec: number; stale: boolean }) {
  const lang = getLang()
  const st = subscriptionCreditsState(credits, nowSec, stale)
  const amt = formatCreditsAmount(credits)
  const resetAt = credits.resets_at ?? 0
  const mode = subscriptionWindowDetailMode(resetAt, nowSec, stale)
  const resetAtText = mode === 'countdown' && resetAt > 0 ? formatDateTime(resetAt * 1000) : ''
  const countdown = mode === 'countdown' ? formatResetCountdown(resetAt, nowSec, lang) : ''
  let detail: string
  let fullTitle: string
  if (mode === 'expired') {
    detail = t('subs.windowCompactReset')
    fullTitle = t('subs.creditsReset', { amt })
  } else if (mode === 'stale') {
    detail = amt
    fullTitle = t('subs.creditsUsedStale', { amt })
  } else if (mode === 'countdown') {
    detail = t('subs.creditsCompactUsed', { amt, in: countdown })
    fullTitle = resetAtText
      ? `${t('subs.creditsUsed', { amt, in: countdown })} (${resetAtText})`
      : t('subs.creditsUsed', { amt, in: countdown })
  } else {
    detail = amt
    fullTitle = t('subs.creditsUsedNoReset', { amt })
  }
  const toneCls = st.tone ? ` is-${st.tone}` : ''
  return (
    <div className="subs-win">
      <div className="subs-win-row">
        <span className="subs-win-name">{t('subs.windowCredits')}</span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : st.usedPct}%` }} />
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
    </div>
  )
}

export function SubscriptionCard({
  item,
  nowSec,
  refreshing,
  otherRefreshing = false,
  openingHost,
  onRefresh,
  onOpenHost,
}: {
  item: SubscriptionItem
  nowSec: number
  refreshing: boolean
  otherRefreshing?: boolean
  openingHost: boolean
  onRefresh: (item: SubscriptionItem) => void
  onOpenHost: (hostId: number) => void
}) {
  const lang = getLang()
  const refreshHintId = useId()
  const unfetched = isSubscriptionUnfetched(item)
  const stale = !unfetched && isSubscriptionStale(item.updated_at, nowSec)
  const plan = quotaPlanLabel(item.plan || item.quota.plan)
  const hosts = subscriptionHostsSummary(item)
  const primaryHost = subscriptionPrimaryHost(item)
  const source = subscriptionSourceCopy(item.provider, hosts)
  const updateMode = subscriptionUpdateMode(item.provider)
  const cooldownLeft = refreshCooldownRemaining(item.next_refresh_at, nowSec)
  const isUpdating = !!item.refreshing
  const refreshBtn = subscriptionRefreshButtonState({
    provider: item.provider,
    refreshing,
    otherRefreshing,
    isUpdating,
    cooldownLeft,
  })
  const refreshTitle =
    refreshBtn.tipKey === 'subs.cooldownWait'
      ? t('subs.cooldownWait', { d: formatCooldownShort(cooldownLeft, lang) })
      : t(refreshBtn.tipKey)
  const refreshAriaLabel =
    refreshBtn.labelKind === 'refreshing'
      ? t('subs.refreshing')
      : refreshBtn.labelKind === 'cooldown'
        ? formatRefreshWaitButton(cooldownLeft, lang)
        : t('subs.refresh')
  const isOffline = item.refresh_reason === 'host_offline'
  const bgErrKey = !isUpdating ? subscriptionBackgroundErrorKey(item.refresh_error) : null
  const scopedWeekly = validWeeklyScoped(item.quota.weekly_scoped)
  const hasGroups = (item.quota.groups?.length ?? 0) > 0
  const hasWindows =
    !!item.quota.five_hour ||
    !!item.quota.daily ||
    !!item.quota.weekly ||
    !!item.quota.monthly ||
    !!item.quota.credits ||
    scopedWeekly.length > 0

  const updatedTitle = item.updated_at > 0 ? formatDateTime(item.updated_at * 1000) : ''
  const updatedWhen = item.updated_at > 0 ? whenText(item.updated_at, nowSec * 1000) : ''
  const hostShort =
    hosts.length > 1
      ? `${hosts[0]} +${hosts.length - 1}`
      : hosts.length === 1
        ? hosts[0]
        : item.provider === 'codex'
          ? t('subs.modePassive')
          : ''
  const metaText = [hostShort, unfetched ? t('subs.notRefreshedYet') : updatedWhen].filter(Boolean).join(' · ')
  const sourceFull = source ? (source.host ? t(source.key, { host: source.host }) : t(source.key)) : ''
  const metaTitle = [sourceFull, updatedTitle ? t('subs.updatedAt', { at: updatedTitle }) : ''].filter(Boolean).join(' · ')

  return (
    <article className={'subs-card' + (stale ? ' is-stale' : '') + (unfetched ? ' is-unfetched' : '')}>
      <header className="subs-card-head">
        <div className="subs-card-top">
          <div className="subs-id">
            <AgentIcon program={providerIconProgram(item.provider)} size={18} bare />
            <span className="subs-provider">{providerDisplayName(item.provider)}</span>
            {plan && <span className="subs-plan">{plan}</span>}
            {stale && (
              <span className="subs-badge is-stale" title={t('subs.staleHint')}>
                <AlertTriangle size={11} aria-hidden="true" />
                <span>{t('subs.staleBadge')}</span>
              </span>
            )}
            {unfetched && <span className="subs-badge is-unfetched">{t('subs.unfetchedBadge')}</span>}
          </div>
          <div className="subs-card-right">
            {isUpdating ? (
              <span className="subs-head-meta subs-updating" role="status">
                <RefreshCw size={11} className="spin" aria-hidden="true" />
                <span>{t('subs.updating')}</span>
              </span>
            ) : (
              metaText && (
                <span className="subs-head-meta" title={metaTitle || undefined}>
                  {metaText}
                </span>
              )
            )}
            {item.can_refresh && (
              <div className="subs-act">
                {refreshBtn.showCooldown && (
                  <span className="subs-cooldown-tag tnum" aria-hidden="true">
                    {formatCooldownShort(cooldownLeft, lang)}
                  </span>
                )}
                <button
                  type="button"
                  className="icon-btn subs-refresh-btn"
                  disabled={refreshBtn.disabled}
                  aria-busy={refreshing || undefined}
                  aria-label={refreshAriaLabel}
                  aria-describedby={refreshBtn.blockedByOther ? refreshHintId : undefined}
                  title={refreshTitle}
                  onClick={() => onRefresh(item)}
                >
                  <RefreshCw size={13} className={refreshing ? 'spin' : undefined} aria-hidden="true" />
                </button>
                {refreshBtn.blockedByOther && (
                  <span id={refreshHintId} className="sr-only">
                    {t('subs.refreshBusyOther')}
                  </span>
                )}
              </div>
            )}
          </div>
        </div>
        <div className="subs-card-sub">
          <span className="subs-mode" title={t(updateMode.tipKey)}>
            {t(updateMode.labelKey)}
          </span>
          {item.provider !== 'devin' && item.account_label && (
            <>
              <span className="subs-sub-dot" aria-hidden="true">
                ·
              </span>
              <span className="subs-account" title={item.account_label}>
                {item.account_label}
              </span>
            </>
          )}
        </div>
      </header>

      <div className="subs-windows">
        {hasGroups ? (
          item.quota.groups!.map((g) => (
            <div key={g.name} className="subs-group">
              <div className="subs-group-name">{g.name}</div>
              {g.five_hour && (
                <WindowRow label={t('quota.fiveHour')} kind="five_hour" win={g.five_hour} nowSec={nowSec} stale={stale} />
              )}
              {g.weekly && (
                <WindowRow label={t('quota.weekly')} kind="weekly" win={g.weekly} nowSec={nowSec} stale={stale} />
              )}
            </div>
          ))
        ) : hasWindows ? (
          <>
            {item.quota.five_hour && (
              <WindowRow
                label={t('quota.fiveHour')}
                kind="five_hour"
                win={item.quota.five_hour}
                nowSec={nowSec}
                stale={stale}
              />
            )}
            {item.quota.daily && (
              <WindowRow label={t('subs.windowDaily')} kind="daily" win={item.quota.daily} nowSec={nowSec} stale={stale} />
            )}
            {item.quota.weekly && (
              <WindowRow label={t('quota.weekly')} kind="weekly" win={item.quota.weekly} nowSec={nowSec} stale={stale} />
            )}
            {scopedWeekly.length > 0 && (
              <div className="subs-scoped-list">
                {scopedWeekly.map((s) => (
                  <ScopedWindowRow key={s.name} entry={s} nowSec={nowSec} stale={stale} />
                ))}
              </div>
            )}
            {item.quota.monthly && (
              <WindowRow
                label={t('subs.windowMonthly')}
                kind="monthly"
                win={item.quota.monthly}
                nowSec={nowSec}
                stale={stale}
              />
            )}
            {item.quota.credits && <CreditsRow credits={item.quota.credits} nowSec={nowSec} stale={stale} />}
          </>
        ) : unfetched ? (
          <p className="hint">
            {isUpdating
              ? t('subs.updating')
              : isOffline
                ? t('subs.unfetchedOfflineHint')
                : t('subs.unfetchedHint')}
          </p>
        ) : (
          <p className="hint">{t('subs.noWindows')}</p>
        )}
      </div>

      {(isOffline || bgErrKey) && (
        <div className="subs-card-notice">
          {isOffline && (
            <div className="subs-offline-bar">
              <span>
                {updateMode.autoOnOpen
                  ? primaryHost
                    ? t('subs.offlineAutoUpdate', { host: primaryHost.hostName })
                    : t('subs.offlineAutoUpdateGeneric')
                  : primaryHost
                    ? t('subs.offlineManualRefresh', { host: primaryHost.hostName })
                    : t('subs.offlineManualRefreshGeneric')}
              </span>
              <button
                type="button"
                className="link-btn subs-open-host"
                disabled={openingHost}
                onClick={() => onOpenHost(primaryHost?.hostId ?? 0)}
              >
                {openingHost ? t('subs.openingHost') : t('subs.openHost')}
              </button>
            </div>
          )}
          {bgErrKey && <span className="subs-meta subs-bg-error">{t(bgErrKey)}</span>}
        </div>
      )}
    </article>
  )
}

// heading: false on the standalone page, whose page head already names it.
export function SubscriptionsSection({ heading = true, via }: { heading?: boolean; via?: string } = {}) {
  const toast = useToast()
  const { connect, busyHost, dialogs } = useConnect((s) => navigate('/t/' + s.id))
  const [items, setItems] = useState<SubscriptionItem[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [bgRefreshing, setBgRefreshing] = useState(false)
  const [refreshingKey, setRefreshingKey] = useState('')
  const [refreshingAll, setRefreshingAll] = useState(false)
  const [openingHostId, setOpeningHostId] = useState<number | null>(null)
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000))

  // Local clock tick only: redraws countdowns and relative timestamps with zero
  // network or provider calls.
  useEffect(() => {
    const id = window.setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 15000)
    return () => window.clearInterval(id)
  }, [])

  // Load subscription snapshots immediately on mount; the server returns cached
  // data right away and marks `refreshing: true` while any background
  // singleflight refresh runs (Antigravity, OpenCode, Devin).
  const load = useCallback(async () => {
    setFailed(false)
    try {
      const res = await api<SubscriptionsListResponse>('GET', '/api/subscriptions')
      setItems(res.items ?? [])
      setBgRefreshing(hasRefreshingSubscriptions(res))
      setNowSec(Math.floor(Date.now() / 1000))
    } catch {
      setFailed(true)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  // Poll GET /api/subscriptions every 3s while any entry is updating in the
  // background (capped at 40s, paused while hidden, stopped on unmount).
  useEffect(() => {
    if (!bgRefreshing) return
    return startSubscriptionRefreshPoll({
      active: true,
      onPoll: async () => {
        const res = await api<SubscriptionsListResponse>('GET', '/api/subscriptions')
        const still = hasRefreshingSubscriptions(res)
        setItems(res.items ?? [])
        setBgRefreshing(still)
        setNowSec(Math.floor(Date.now() / 1000))
        return still
      },
      onStop: () => {
        setBgRefreshing(false)
        setItems((prev) => (prev ? prev.map((it) => (it.refreshing ? { ...it, refreshing: false } : it)) : prev))
      },
    })
  }, [bgRefreshing])

  const sorted = useMemo(() => (items ? sortSubscriptions(items) : []), [items])
  const refreshable = useMemo(() => refreshableSubscriptions(sorted, nowSec), [sorted, nowSec])

  const onOpenHost = async (hostId: number) => {
    if (openingHostId !== null || busyHost !== null) return
    if (hostId <= 0) {
      navigate('/')
      return
    }
    setOpeningHostId(hostId)
    try {
      const h = await api<Host>('GET', '/api/hosts/' + hostId)
      connect(h)
    } catch {
      navigate('/')
    } finally {
      setOpeningHostId(null)
    }
  }

  const refreshOne = async (
    item: SubscriptionItem,
    { silent }: { silent: boolean },
  ): Promise<'updated' | 'unchanged' | 'failed'> => {
    try {
      const res = await api<SubscriptionRefreshResponse>(
        'POST',
        '/api/subscriptions/refresh',
        {
          provider: item.provider,
          account_key: item.account_key,
        },
        { timeoutMs: 40000 },
      )
      if (res.item.account_key !== item.account_key) {
        void load()
      } else {
        setItems((prev) =>
          (prev ?? []).map((cur) =>
            cur.provider === item.provider && cur.account_key === item.account_key ? res.item : cur,
          ),
        )
      }
      setNowSec(Math.floor(Date.now() / 1000))
      if (!silent) {
        toast(t(subscriptionRefreshResultToastKey(item.provider, res.unchanged)))
      }
      return res.unchanged ? 'unchanged' : 'updated'
    } catch (err) {
      if (err instanceof ApiError && err.code === 'rate_limited') {
        const extra = err.extra as { retry_after?: number; next_refresh_at?: number } | undefined
        if (extra?.next_refresh_at) {
          setItems((prev) =>
            (prev ?? []).map((cur) =>
              cur.provider === item.provider && cur.account_key === item.account_key
                ? { ...cur, next_refresh_at: extra.next_refresh_at }
                : cur,
            ),
          )
        }
        if (!silent) {
          const wait = formatCooldownShort(extra?.retry_after ?? 60, getLang())
          toast(t('subs.cooldownWait', { d: wait }), true)
        }
      } else if (err instanceof ApiError) {
        const key = subscriptionRefreshErrorKey(err.code)
        if (err.code === 'account_changed') {
          void load()
        }
        if (!silent) {
          toast(key ? t(key) : errorText(err), true)
        }
      } else if (!silent) {
        toast(errorText(err), true)
      }
      return 'failed'
    }
  }

  const onRefresh = async (item: SubscriptionItem) => {
    const key = `${item.provider}\0${item.account_key}`
    if (refreshingKey || refreshingAll) return
    setRefreshingKey(key)
    try {
      await refreshOne(item, { silent: false })
    } finally {
      setRefreshingKey('')
    }
  }

  const onRefreshAll = async () => {
    if (refreshingKey || refreshingAll || refreshable.length === 0) return
    const targets = [...refreshable]
    setRefreshingAll(true)
    let updated = 0
    let unchanged = 0
    let failedCount = 0
    try {
      for (const item of targets) {
        const key = `${item.provider}\0${item.account_key}`
        setRefreshingKey(key)
        const outcome = await refreshOne(item, { silent: true })
        if (outcome === 'updated') updated++
        else if (outcome === 'unchanged') unchanged++
        else failedCount++
      }
      if (updated > 0 && unchanged === 0 && failedCount === 0) {
        toast(updated === 1 ? t('subs.refreshAllDoneOne') : t('subs.refreshAllDone', { updated }))
      } else if (updated === 0 && unchanged > 0 && failedCount === 0) {
        toast(t('subs.refreshAllUnchanged'))
      } else if (updated === 0 && unchanged === 0 && failedCount > 0) {
        toast(t('subs.refreshAllFailed'), true)
      } else if (updated > 0 && unchanged > 0 && failedCount === 0) {
        toast(t('subs.refreshAllPartialUnchanged', { updated, unchanged }))
      } else if (updated > 0 && unchanged === 0 && failedCount > 0) {
        toast(t('subs.refreshAllPartial', { updated, failed: failedCount }), true)
      } else if (updated === 0 && unchanged > 0 && failedCount > 0) {
        toast(t('subs.refreshAllUnchangedAndFailed', { unchanged, failed: failedCount }), true)
      } else {
        toast(t('subs.refreshAllMixed', { updated, unchanged, failed: failedCount }), true)
      }
    } finally {
      setRefreshingKey('')
      setRefreshingAll(false)
    }
  }

  const refreshAllDisabled = refreshingAll || refreshingKey !== '' || refreshable.length === 0
  const refreshAllTitle =
    refreshable.length === 0 && !refreshingAll ? t('subs.refreshAllNoneTip') : t('subs.refreshAllTip')

  return (
    <section className="section subs-section">
      <div className="subs-head">
        <div className="subs-head-text">
          {heading && <h2>{t('subs.title')}</h2>}
          <p className="hint">{t('subs.intro')}</p>
        </div>
        {sorted.length > 0 && (
          <button
            type="button"
            className="btn btn-sm subs-refresh-all-btn"
            disabled={refreshAllDisabled}
            aria-busy={refreshingAll || undefined}
            title={refreshAllTitle}
            onClick={() => onRefreshAll()}
          >
            <RefreshCw size={13} className={refreshingAll ? 'spin' : undefined} aria-hidden="true" />
            <span>{refreshingAll ? t('subs.refreshing') : t('subs.refreshAll')}</span>
          </button>
        )}
      </div>
      {via && (
        <div className="subs-via-banner" role="note">
          <Info size={14} aria-hidden="true" />
          <span>{t('subs.viaBanner', { host: via })}</span>
        </div>
      )}
      {failed ? (
        <LoadError text={t('common.loadFailed')} onRetry={() => void load()} />
      ) : items === null ? (
        <p className="loading">{t('common.loading')}</p>
      ) : sorted.length === 0 ? (
        <div className="subs-empty">
          <p className="subs-empty-title">{t('subs.emptyTitle')}</p>
          <p className="hint">{t('subs.emptyHint')}</p>
          {bgRefreshing && (
            <span className="subs-meta subs-updating" role="status">
              <RefreshCw size={12} className="spin" aria-hidden="true" />
              <span>{t('subs.updating')}</span>
            </span>
          )}
        </div>
      ) : (
        <div className="subs-list">
          {sorted.map((item) => {
            const itemKey = `${item.provider}\0${item.account_key}`
            const targetHostId = subscriptionPrimaryHost(item)?.hostId ?? 0
            return (
              <SubscriptionCard
                key={itemKey}
                item={item}
                nowSec={nowSec}
                refreshing={refreshingKey === itemKey}
                otherRefreshing={refreshingKey !== '' && refreshingKey !== itemKey}
                openingHost={targetHostId > 0 && (openingHostId === targetHostId || busyHost === targetHostId)}
                onRefresh={onRefresh}
                onOpenHost={onOpenHost}
              />
            )
          })}
        </div>
      )}
      {dialogs}
    </section>
  )
}

export function SubscriptionsPage() {
  const via = new URLSearchParams(location.search).get('via')?.trim() || undefined
  return (
    <main className="page page-form page-subscriptions">
      <div className="page-head">
        <button type="button" className="icon-btn phone-only" onClick={() => navigate('/settings')} aria-label={t('common.back')}>
          <ChevronLeft size={18} aria-hidden="true" />
        </button>
        <h1>{t('subs.title')}</h1>
      </div>
      <SubscriptionsSection heading={false} via={via} />
    </main>
  )
}
