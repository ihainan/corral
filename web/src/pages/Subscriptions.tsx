import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { AlertTriangle, Gauge, Info, RefreshCw } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, type Host } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { useConnect } from '../connect'
import { formatDateTime, getLang, t } from '../i18n'
import { navigate } from '../router'
import { BackButton, EmptyState, LoadError, useToast } from '../components/ui'
import { AgentIcon } from '../terminal/agentIcons'
import { emitSubscriptionQuotaInvalidate, emitSubscriptionQuotaSync, quotaPlanLabel } from '../terminal/quotaPlan'
import { whenText } from './pageText'
import {
  effectiveWindowTone,
  formatCooldownShort,
  formatCreditsAmount,
  formatForecastSummary,
  formatRefreshAllSummary,
  formatRefreshWaitButton,
  formatResetCountdown,
  hasRefreshingSubscriptions,
  isSubscriptionStale,
  isSubscriptionUnfetched,
  mergeSubscriptionItems,
  providerDisplayName,
  providerIconProgram,
  quotaWindowCapturedAt,
  refreshableSubscriptions,
  refreshCooldownRemaining,
  scopedAllowancePct,
  sortSubscriptions,
  startSubscriptionRefreshPoll,
  subscriptionBackgroundErrorKey,
  subscriptionCreditsState,
  subscriptionHostsSummary,
  subscriptionItemKey,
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
  capturedAt,
  nowSec,
  stale,
}: {
  label: string
  kind: ForecastWindowKind
  win: SubQuotaWindow
  capturedAt: number
  nowSec: number
  stale: boolean
}) {
  const lang = getLang()
  const st = subscriptionWindowState(win, nowSec, stale)
  const rawUsed = Number.isFinite(win.used) ? Math.max(0, Math.min(100, win.used)) : 0
  const mode = subscriptionWindowDetailMode(win.resets_at, nowSec, stale)
  const fc = subscriptionWindowForecast(kind, win.used, win.resets_at, capturedAt, nowSec, stale, {
    startsAt: win.starts_at,
    durationSec: win.duration_sec,
  })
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
  const showProj = !st.expired && fc.status !== 'none' && fc.barEndPct !== undefined && fc.barEndPct > rawUsed
  const forecastText = formatForecastSummary(fc, nowSec, lang)
  const secondaryNote = mode === 'expired' ? t('subs.windowExpiredNote', { n: st.usedPct }) : null
  return (
    <div className="subs-win">
      <div className="subs-win-row">
        <span className="subs-win-name" title={label}>{label}</span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : rawUsed}%` }} />
          {showProj && (
            <span
              className="subs-bar-proj"
              style={{ left: `${rawUsed}%`, width: `${Math.max(0, fc.barEndPct! - rawUsed)}%` }}
            />
          )}
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
      {secondaryNote && <div className="subs-win-note">{secondaryNote}</div>}
      {forecastText && (
        <div className={'subs-forecast' + (tone ? ` is-${tone}` : ' is-warn')} title={t('subs.forecastTip')}>
          {forecastText}
        </div>
      )}
    </div>
  )
}

function ScopedWindowRow({
  entry,
  capturedAt,
  nowSec,
  stale,
}: {
  entry: SubQuotaScopedLimit
  capturedAt: number
  nowSec: number
  stale: boolean
}) {
  const lang = getLang()
  const st = subscriptionWindowState(entry, nowSec, stale)
  const rawUsed = Number.isFinite(entry.used) ? Math.max(0, Math.min(100, entry.used)) : 0
  const mode = subscriptionWindowDetailMode(entry.resets_at, nowSec, stale)
  const fc = subscriptionWindowForecast('weekly', entry.used, entry.resets_at, capturedAt, nowSec, stale)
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
  const showProj = !st.expired && fc.status !== 'none' && fc.barEndPct !== undefined && fc.barEndPct > rawUsed
  const forecastText = formatForecastSummary(fc, nowSec, lang)
  const noteParts: string[] = []
  if (cap !== undefined) noteParts.push(t('subs.scopedCapNote', { cap }))
  if (mode === 'expired') noteParts.push(t('subs.windowExpiredNote', { n: st.usedPct }))
  const secondaryNote = noteParts.length > 0 ? noteParts.join(' · ') : null
  return (
    <div className="subs-win is-scoped">
      <div className="subs-win-row">
        <span className="subs-win-name" title={entry.name}>
          {entry.name}
        </span>
        <div className={'subs-bar is-scoped' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : rawUsed}%` }} />
          {showProj && (
            <span
              className="subs-bar-proj"
              style={{ left: `${rawUsed}%`, width: `${Math.max(0, fc.barEndPct! - rawUsed)}%` }}
            />
          )}
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
      {secondaryNote && <div className="subs-win-note">{secondaryNote}</div>}
      {forecastText && (
        <div className={'subs-forecast' + (tone ? ` is-${tone}` : ' is-warn')} title={t('subs.forecastTip')}>
          {forecastText}
        </div>
      )}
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
  const secondaryNote = mode === 'expired' ? t('subs.creditsExpiredNote', { amt }) : null
  return (
    <div className="subs-win">
      <div className="subs-win-row">
        <span className="subs-win-name" title={t('subs.windowCredits')}>{t('subs.windowCredits')}</span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : st.usedPct}%` }} />
        </div>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
      </div>
      {secondaryNote && <div className="subs-win-note">{secondaryNote}</div>}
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
      ? t(item.provider === 'agy' ? 'subs.cooldownWaitAgy' : 'subs.cooldownWait', { d: formatCooldownShort(cooldownLeft, lang) })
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
                {refreshBtn.labelKind === 'cooldown' && cooldownLeft > 0 && (
                  <span className="subs-cooldown-tag tnum" title={refreshTitle} aria-hidden="true">
                    {formatRefreshWaitButton(cooldownLeft, lang)}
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
                <WindowRow
                  label={t('quota.fiveHour')}
                  kind="five_hour"
                  win={g.five_hour}
                  capturedAt={quotaWindowCapturedAt(g.five_hour.at, item.updated_at)}
                  nowSec={nowSec}
                  stale={!unfetched && isSubscriptionStale(quotaWindowCapturedAt(g.five_hour.at, item.updated_at), nowSec)}
                />
              )}
              {g.weekly && (
                <WindowRow
                  label={t('quota.weekly')}
                  kind="weekly"
                  win={g.weekly}
                  capturedAt={quotaWindowCapturedAt(g.weekly.at, item.updated_at)}
                  nowSec={nowSec}
                  stale={!unfetched && isSubscriptionStale(quotaWindowCapturedAt(g.weekly.at, item.updated_at), nowSec)}
                />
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
                capturedAt={quotaWindowCapturedAt(item.quota.five_hour.at, item.updated_at)}
                nowSec={nowSec}
                stale={
                  !unfetched &&
                  isSubscriptionStale(quotaWindowCapturedAt(item.quota.five_hour.at, item.updated_at), nowSec)
                }
              />
            )}
            {item.quota.daily && (
              <WindowRow
                label={t('subs.windowDaily')}
                kind="daily"
                win={item.quota.daily}
                capturedAt={quotaWindowCapturedAt(item.quota.daily.at, item.updated_at)}
                nowSec={nowSec}
                stale={
                  !unfetched && isSubscriptionStale(quotaWindowCapturedAt(item.quota.daily.at, item.updated_at), nowSec)
                }
              />
            )}
            {item.quota.weekly && (
              <WindowRow
                label={t('quota.weekly')}
                kind="weekly"
                win={item.quota.weekly}
                capturedAt={quotaWindowCapturedAt(item.quota.weekly.at, item.updated_at)}
                nowSec={nowSec}
                stale={
                  !unfetched && isSubscriptionStale(quotaWindowCapturedAt(item.quota.weekly.at, item.updated_at), nowSec)
                }
              />
            )}
            {scopedWeekly.length > 0 && (
              <div className="subs-scoped-list">
                {scopedWeekly.map((s) => (
                  <ScopedWindowRow key={s.name} entry={s} capturedAt={item.updated_at} nowSec={nowSec} stale={stale} />
                ))}
              </div>
            )}
            {item.quota.monthly && (
              <WindowRow
                label={t('subs.windowMonthly')}
                kind="monthly"
                win={item.quota.monthly}
                capturedAt={quotaWindowCapturedAt(item.quota.monthly.at, item.updated_at)}
                nowSec={nowSec}
                stale={
                  !unfetched &&
                  isSubscriptionStale(quotaWindowCapturedAt(item.quota.monthly.at, item.updated_at), nowSec)
                }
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

// Module-level refresh coordinator so closing and reopening the Settings modal
// while a single refresh or "Refresh all" batch is in flight cannot start a
// second concurrent batch and immediately reflects the active in-progress state.
interface RefreshLockState {
  refreshingKey: string
  refreshingAll: boolean
}

type RefreshItemEvent =
  | { kind: 'item'; oldKey: string; item: SubscriptionItem }
  | { kind: 'cooldown'; key: string; nextRefreshAt: number }
  | { kind: 'reload' }

type RefreshOutcome = 'updated' | 'unchanged' | 'skipped' | 'failed'

let refreshLockState: RefreshLockState = { refreshingKey: '', refreshingAll: false }
const refreshLockListeners = new Set<() => void>()
const refreshEventListeners = new Set<(ev: RefreshItemEvent) => void>()
const latestItemsByKey = new Map<string, SubscriptionItem>()

function setRefreshLockState(next: Partial<RefreshLockState>) {
  refreshLockState = { ...refreshLockState, ...next }
  for (const fn of refreshLockListeners) fn()
}

function syncSubscriptionItemsToQuotaBar(list: readonly SubscriptionItem[]) {
  for (const item of list) {
    if (!item.quota?.known) continue
    const updatedAt = Math.max(item.quota.updated_at ?? 0, item.updated_at ?? 0)
    if (updatedAt <= 0) continue
    if (item.provider === 'agy') {
      // Antigravity subscriptions are strictly host-scoped (`account_key: "host:<host_id>"`),
      // so `item.host_id` unambiguously identifies that single host's current quota.
      if (item.host_id > 0) {
        emitSubscriptionQuotaSync({
          provider: 'agy',
          host_id: item.host_id,
          updated_at: updatedAt,
          quota: {
            known: true,
            updated_at: updatedAt,
            plan: item.quota.plan || item.plan,
            five_hour: item.quota.five_hour,
            weekly: item.quota.weekly,
            groups: item.quota.groups,
          },
        })
      }
      continue
    }
    if (item.provider === 'claude') {
      // Claude `item.hosts` retains historical host associations across account switches:
      // never push another account's payload directly into a host's status bar; emit a
      // cache-invalidation signal so mounted views re-fetch their host's actual current account.
      const hostIds = new Set<number>()
      if (item.host_id > 0) hostIds.add(item.host_id)
      for (const h of item.hosts ?? []) {
        if (h.host_id > 0) hostIds.add(h.host_id)
      }
      for (const hid of hostIds) {
        emitSubscriptionQuotaInvalidate({
          provider: 'claude',
          host_id: hid,
          updated_at: updatedAt,
        })
      }
    }
  }
}

function recordLatestItems(list: readonly SubscriptionItem[]) {
  latestItemsByKey.clear()
  for (const it of list) {
    latestItemsByKey.set(subscriptionItemKey(it), it)
  }
  syncSubscriptionItemsToQuotaBar(list)
}

function emitRefreshEvent(ev: RefreshItemEvent) {
  if (ev.kind === 'item') {
    const newKey = subscriptionItemKey(ev.item)
    if (ev.oldKey !== newKey) {
      latestItemsByKey.delete(ev.oldKey)
    }
    const cur = latestItemsByKey.get(newKey)
    const merged = cur ? mergeSubscriptionItems([cur], [ev.item])[0] : ev.item
    latestItemsByKey.set(newKey, merged)
    syncSubscriptionItemsToQuotaBar([merged])
  } else if (ev.kind === 'cooldown') {
    const cur = latestItemsByKey.get(ev.key)
    if (cur) {
      latestItemsByKey.set(ev.key, {
        ...cur,
        next_refresh_at: Math.max(cur.next_refresh_at ?? 0, ev.nextRefreshAt),
      })
    }
  }
  for (const fn of refreshEventListeners) fn(ev)
}

async function executeRefreshOne(
  item: SubscriptionItem,
  { silent, toast }: { silent: boolean; toast: (msg: string, err?: boolean) => void },
): Promise<RefreshOutcome> {
  const oldKey = subscriptionItemKey(item)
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
      emitRefreshEvent({ kind: 'reload' })
    } else {
      emitRefreshEvent({ kind: 'item', oldKey, item: res.item })
    }
    if (!silent) {
      toast(t(subscriptionRefreshResultToastKey(item.provider, res.unchanged)))
    }
    return res.unchanged ? 'unchanged' : 'updated'
  } catch (err) {
    if (err instanceof ApiError && err.code === 'rate_limited') {
      const extra = err.extra as { retry_after?: number; next_refresh_at?: number } | undefined
      if (extra?.next_refresh_at) {
        emitRefreshEvent({ kind: 'cooldown', key: oldKey, nextRefreshAt: extra.next_refresh_at })
      }
      if (!silent) {
        const wait = formatCooldownShort(extra?.retry_after ?? 60, getLang())
        toast(t('subs.cooldownWait', { d: wait }), true)
      }
      return 'skipped'
    } else if (err instanceof ApiError) {
      const key = subscriptionRefreshErrorKey(err.code)
      if (err.code === 'account_changed') {
        emitRefreshEvent({ kind: 'reload' })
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

// heading: false on the standalone page or inside Settings, whose head/breadcrumb already names it.
export function SubscriptionsSection({ heading = true, pageHead = false, via }: { heading?: boolean; pageHead?: boolean; via?: string } = {}) {
  const toast = useToast()
  const { connect, busyHost, dialogs } = useConnect((s) => navigate('/t/' + s.id))
  const [items, setItems] = useState<SubscriptionItem[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [bgRefreshing, setBgRefreshing] = useState(false)
  const [refreshLock, setRefreshLock] = useState<RefreshLockState>(() => ({ ...refreshLockState }))
  const [openingHostId, setOpeningHostId] = useState<number | null>(null)
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000))

  const refreshingKey = refreshLock.refreshingKey
  const refreshingAll = refreshLock.refreshingAll

  // Local clock tick only: redraws countdowns and relative timestamps with zero
  // network or provider calls.
  useEffect(() => {
    const id = window.setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 15000)
    return () => window.clearInterval(id)
  }, [])

  const itemsRef = useRef<SubscriptionItem[] | null>(null)
  itemsRef.current = items
  const ctlRef = useRef<LoadRetryController | null>(null)

  // Load subscription snapshots immediately on mount; the server returns cached
  // data right away and marks `refreshing: true` while any background
  // singleflight refresh runs (Antigravity, OpenCode, Devin).
  const load = useCallback(() => {
    setFailed(false)
    ctlRef.current?.retryNow()
  }, [])
  const reload = useCallback(() => {
    setFailed(false)
    ctlRef.current?.reload()
  }, [])

  useEffect(() => {
    const ctl = createLoadRetryController<SubscriptionsListResponse>({
      load: (signal) => api<SubscriptionsListResponse>('GET', '/api/subscriptions', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => itemsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (res) => {
        if (!res || typeof res !== 'object' || !Array.isArray(res.items)) throw new Error('invalid subscriptions payload')
        setItems((prev) => {
          const merged = mergeSubscriptionItems(prev, res.items ?? [])
          itemsRef.current = merged
          recordLatestItems(merged)
          return merged
        })
        setFailed(false)
        setBgRefreshing(hasRefreshingSubscriptions(res))
        setNowSec(Math.floor(Date.now() / 1000))
      },
      onError: () => {
        setFailed(true)
      },
    })
    ctlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      unbind()
      if (ctlRef.current === ctl) ctlRef.current = null
    }
  }, [])

  // Subscribe to module-level refresh lock and item updates across modal reopenings.
  useEffect(() => {
    const syncLock = () => setRefreshLock({ ...refreshLockState })
    const onEvent = (ev: RefreshItemEvent) => {
      if (ev.kind === 'reload') {
        void reload()
        return
      }
      if (ev.kind === 'item') {
        setItems((prev) => {
          if (!prev) return prev
          const next = prev.map((cur) =>
            subscriptionItemKey(cur) === ev.oldKey ? mergeSubscriptionItems([cur], [ev.item])[0] : cur,
          )
          recordLatestItems(next)
          return next
        })
        setNowSec(Math.floor(Date.now() / 1000))
        return
      }
      setItems((prev) => {
        if (!prev) return prev
        const next = prev.map((cur) =>
          subscriptionItemKey(cur) === ev.key
            ? { ...cur, next_refresh_at: Math.max(cur.next_refresh_at ?? 0, ev.nextRefreshAt) }
            : cur,
        )
        recordLatestItems(next)
        return next
      })
      setNowSec(Math.floor(Date.now() / 1000))
    }
    refreshLockListeners.add(syncLock)
    refreshEventListeners.add(onEvent)
    syncLock()
    return () => {
      refreshLockListeners.delete(syncLock)
      refreshEventListeners.delete(onEvent)
    }
  }, [reload])

  // Poll GET /api/subscriptions every 3s while any entry is updating in the
  // background (capped at 40s, paused while hidden, stopped on unmount).
  useEffect(() => {
    if (!bgRefreshing) return
    return startSubscriptionRefreshPoll({
      active: true,
      onPoll: async () => {
        const res = await api<SubscriptionsListResponse>('GET', '/api/subscriptions')
        const still = hasRefreshingSubscriptions(res)
        setItems((prev) => {
          const merged = mergeSubscriptionItems(prev, res.items ?? [])
          recordLatestItems(merged)
          return merged
        })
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

  const onRefresh = async (item: SubscriptionItem) => {
    const key = subscriptionItemKey(item)
    if (refreshLockState.refreshingKey || refreshLockState.refreshingAll) return
    setRefreshLockState({ refreshingKey: key })
    try {
      await executeRefreshOne(item, { silent: false, toast })
    } finally {
      setRefreshLockState({ refreshingKey: '' })
    }
  }

  const onRefreshAll = async () => {
    if (refreshLockState.refreshingKey || refreshLockState.refreshingAll || refreshable.length === 0) return
    const targets = [...refreshable]
    setRefreshLockState({ refreshingAll: true })
    let updated = 0
    let unchanged = 0
    let skipped = 0
    let failedCount = 0
    try {
      for (const item of targets) {
        const key = subscriptionItemKey(item)
        const latest = latestItemsByKey.get(key)
        const nowCheck = Math.floor(Date.now() / 1000)
        if (
          latest &&
          (!latest.can_refresh || latest.refreshing || refreshCooldownRemaining(latest.next_refresh_at, nowCheck) > 0)
        ) {
          skipped++
          continue
        }
        setRefreshLockState({ refreshingKey: key })
        const outcome = await executeRefreshOne(item, { silent: true, toast })
        if (outcome === 'updated') updated++
        else if (outcome === 'unchanged') unchanged++
        else if (outcome === 'skipped') skipped++
        else failedCount++
      }
      const summary = formatRefreshAllSummary({ updated, unchanged, skipped, failed: failedCount }, getLang())
      if (summary.text) {
        toast(summary.text, summary.isError)
      }
    } finally {
      setRefreshLockState({ refreshingKey: '', refreshingAll: false })
    }
  }

  const refreshAllDisabled = refreshingAll || refreshingKey !== '' || refreshable.length === 0
  const refreshAllTitle =
    refreshable.length === 0 && !refreshingAll ? t('subs.refreshAllNoneTip') : t('subs.refreshAllTip')

  const refreshAllBtn = sorted.length > 0 ? (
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
  ) : null

  return (
    <>
      {pageHead && (
        <div className="page-head">
          <BackButton className="phone-only" onClick={() => navigate('/settings')} />
          <h1>{t('subs.title')}</h1>
          <div className="spacer" />
          {refreshAllBtn}
        </div>
      )}
      <section className="section subs-section">
        <div className={'subs-head' + (pageHead ? ' is-lead-only' : '')}>
          <div className="subs-head-text">
            {heading && !pageHead && <h2>{t('subs.title')}</h2>}
            <p className="hint">{t('subs.intro')}</p>
          </div>
          {!pageHead && refreshAllBtn}
        </div>
      {via && (
        <div className="subs-via-banner" role="note">
          <Info size={14} aria-hidden="true" />
          <span>{t('subs.viaBanner', { host: via })}</span>
        </div>
      )}
      {failed && items !== null && <LoadError text={t('common.loadFailed')} onRetry={() => void load()} />}
      {failed && items === null ? (
        <LoadError text={t('common.loadFailed')} onRetry={() => void load()} />
      ) : items === null ? (
        <p className="loading">{t('common.loading')}</p>
      ) : sorted.length === 0 ? (
        <EmptyState
          icon={<Gauge size={20} strokeWidth={1.75} />}
          title={t('subs.emptyTitle')}
          body={t('subs.emptyHint')}
          action={
            bgRefreshing ? (
              <span className="subs-meta subs-updating" role="status">
                <RefreshCw size={12} className="spin" aria-hidden="true" />
                <span>{t('subs.updating')}</span>
              </span>
            ) : undefined
          }
        />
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
    </>
  )
}

export function SubscriptionsPage() {
  const via = new URLSearchParams(location.search).get('via')?.trim() || undefined
  return (
    <main className="page page-form page-subscriptions">
      <SubscriptionsSection heading={false} pageHead via={via} />
    </main>
  )
}
