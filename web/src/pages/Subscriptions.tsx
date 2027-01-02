import { useCallback, useEffect, useId, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent } from 'react'
import { AlertTriangle, ArrowLeftRight, ChevronRight, Copy, Eye, EyeOff, Gauge, Info, RefreshCw } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, type Host } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { useConnect } from '../connect'
import { formatDateTime, getLang, t } from '../i18n'
import { navigate } from '../router'
import { BackButton, EmptyState, LoadError, MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { AgentIcon } from '../terminal/agentIcons'
import { AGY_ACCOUNT_SWITCH_COMPLETED, openAgyAccountSwitchModal } from '../terminal/agyAccountSwitchModal'
import { emitSubscriptionQuotaInvalidate, quotaPlanLabel } from '../terminal/quotaPlan'
import { whenText } from './pageText'
import {
  consumePendingPaletteAction,
  consumePendingPaletteActionEntry,
  currentPaletteUid,
  PALETTE_ACTION_EVENT,
  PENDING_PALETTE_ACTION_TTL_MS,
  type PaletteAction,
  type PendingPaletteActionEntry,
} from '../paletteLogic'
import {
  applyAuthoritativeHiddenItem,
  dedupedSubscriptionAccountLabel,
  effectiveWindowTone,
  formatCooldownShort,
  formatCreditsAmount,
  formatForecastSummary,
  formatRefreshAllSummary,
  formatRefreshWaitButton,
  formatResetCountdown,
  hasRefreshingSubscriptions,
  isSubscriptionAccountInactive,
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
  subscriptionDisplayName,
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
  type SubscriptionHiddenResponse,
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
  inactive = false,
}: {
  label: string
  kind: ForecastWindowKind
  win: SubQuotaWindow
  capturedAt: number
  nowSec: number
  stale: boolean
  inactive?: boolean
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
    if (inactive) {
      detail = t('subs.windowPastResetShort')
      fullTitle = t('subs.windowInactiveExpiredNote')
    } else {
      detail = t('subs.windowCompactReset')
      fullTitle = t('subs.windowReset', { n: st.usedPct })
    }
  } else if (mode === 'stale') {
    detail = `${st.usedPct}%`
    fullTitle = t('subs.windowUsedStale', { n: st.usedPct })
  } else if (mode === 'countdown') {
    detail = `${st.usedPct}%`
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
  const secondaryNote =
    mode === 'expired'
      ? inactive
        ? t('subs.windowInactiveExpiredNote')
        : t('subs.windowExpiredNote', { n: st.usedPct })
      : null
  return (
    <div className="subs-win">
      <div className="subs-win-row">
        <span className="subs-win-name" title={fullTitle}>
          <span className="subs-win-title">{label}</span>
          {mode === 'countdown' && countdown && (
            <span className="subs-win-reset tnum">{t('subs.resetsInShort', { in: countdown })}</span>
          )}
        </span>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : rawUsed}%` }} />
          {showProj && (
            <span
              className="subs-bar-proj"
              style={{ left: `${rawUsed}%`, width: `${Math.max(0, fc.barEndPct! - rawUsed)}%` }}
            />
          )}
        </div>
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
    detail = `${st.usedPct}%`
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
        <span className="subs-win-name" title={fullTitle}>
          <span className="subs-scoped-glyph" aria-hidden="true">↳</span>
          <span className="subs-win-title">{entry.name}</span>
          {mode === 'countdown' && countdown && (
            <span className="subs-win-reset tnum">{t('subs.resetsInShort', { in: countdown })}</span>
          )}
        </span>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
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
    detail = amt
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
        <span className="subs-win-name" title={fullTitle}>
          <span className="subs-win-title">{t('subs.windowCredits')}</span>
          {mode === 'countdown' && countdown && (
            <span className="subs-win-reset tnum">{t('subs.resetsInShort', { in: countdown })}</span>
          )}
        </span>
        <span className={'subs-win-val tnum' + toneCls} title={fullTitle}>
          {detail}
        </span>
        <div className={'subs-bar' + toneCls} aria-hidden="true">
          <span className="subs-bar-used" style={{ width: `${st.expired ? 0 : st.usedPct}%` }} />
        </div>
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
  hiding = false,
  multiAgyAccounts = false,
  onRefresh,
  onOpenHost,
  onHide,
  onSwitchAccount,
  onContextMenu,
}: {
  item: SubscriptionItem
  nowSec: number
  refreshing: boolean
  otherRefreshing?: boolean
  openingHost: boolean
  hiding?: boolean
  multiAgyAccounts?: boolean
  onRefresh: (item: SubscriptionItem) => void
  onOpenHost: (hostId: number) => void
  onHide?: (item: SubscriptionItem) => void
  onSwitchAccount?: (hostId: number, hostName: string) => void
  onContextMenu?: (e: ReactMouseEvent<HTMLElement>) => void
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
  const isAccountInactive = isSubscriptionAccountInactive(item)
  const isActiveAgyOnHost = item.provider === 'agy' && item.active_on_host === true && multiAgyAccounts
  const isOffline = !isAccountInactive && item.refresh_reason === 'host_offline'
  const switchHostId =
    item.provider === 'agy' ? (item.host_id > 0 ? item.host_id : (primaryHost?.hostId ?? 0)) : 0
  const switchHostName = primaryHost?.hostName || item.host_name || ''
  const canSwitchAgy = item.provider === 'agy' && switchHostId > 0 && !isOffline && Boolean(onSwitchAccount)
  const canSwitchAgyInline = canSwitchAgy && !isAccountInactive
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
  const modeLabel = t(updateMode.labelKey)
  const hostShort =
    hosts.length > 1
      ? `${hosts[0]} +${hosts.length - 1}`
      : hosts.length === 1
        ? hosts[0]
        : ''
  const showHost = !!hostShort && hostShort !== modeLabel
  const dedupedAccount = dedupedSubscriptionAccountLabel(item, hosts)
  const freshnessText = unfetched ? t('subs.notRefreshedYet') : updatedWhen
  const sourceFull = source ? (source.host ? t(source.key, { host: source.host }) : t(source.key)) : ''
  const metaTitle = [sourceFull, updatedTitle ? t('subs.updatedAt', { at: updatedTitle }) : ''].filter(Boolean).join(' · ')

  const showCooldown = item.can_refresh && refreshBtn.labelKind === 'cooldown' && cooldownLeft > 0
  const showSubRight = stale || unfetched || isAccountInactive || isActiveAgyOnHost || showCooldown || isUpdating || !!freshnessText

  return (
    <article
      className={'subs-card' + (stale ? ' is-stale' : '') + (unfetched ? ' is-unfetched' : '') + (isAccountInactive ? ' is-inactive' : '')}
      onContextMenu={onContextMenu}
    >
      <header className="subs-card-head">
        <div className="subs-card-top">
          <div className="subs-id">
            <span className="subs-icon-box" aria-hidden="true">
              <AgentIcon program={providerIconProgram(item.provider)} size={16} bare />
            </span>
            <span className="subs-provider">{providerDisplayName(item.provider)}</span>
            {plan && (
              <span className="subs-plan" title={plan}>
                {plan}
              </span>
            )}
          </div>
          <div className="subs-card-right">
            {canSwitchAgyInline && (
              <button
                type="button"
                className="subs-switch-btn"
                aria-label={t('agySwitch.switchAction')}
                title={t('agySwitch.switchActionHint')}
                onClick={() => onSwitchAccount!(switchHostId, switchHostName)}
              >
                <ArrowLeftRight size={12} aria-hidden="true" />
                <span>{t('agySwitch.switchAction')}</span>
              </button>
            )}
            {item.can_refresh && (
              <div className="subs-act">
                <button
                  type="button"
                  className="icon-btn subs-refresh-btn"
                  disabled={refreshBtn.disabled}
                  aria-busy={refreshing || isUpdating || undefined}
                  aria-label={refreshAriaLabel}
                  aria-describedby={refreshBtn.blockedByOther ? refreshHintId : undefined}
                  title={refreshTitle}
                  onClick={() => onRefresh(item)}
                >
                  <RefreshCw size={13} className={refreshing || isUpdating ? 'spin' : undefined} aria-hidden="true" />
                </button>
                {refreshBtn.blockedByOther && (
                  <span id={refreshHintId} className="sr-only">
                    {t('subs.refreshBusyOther')}
                  </span>
                )}
              </div>
            )}
            {onHide && (
              <button
                type="button"
                className="icon-btn subs-hide-btn"
                disabled={hiding}
                aria-label={t('subs.hide')}
                title={t('subs.hide')}
                onClick={() => onHide(item)}
              >
                <EyeOff size={13} aria-hidden="true" />
              </button>
            )}
          </div>
        </div>
        <div className="subs-card-sub">
          <div className="subs-sub-left">
            {showHost && (
              <>
                <span className="subs-host" title={sourceFull || hostShort}>
                  {hostShort}
                </span>
                <span className="subs-sub-dot" aria-hidden="true">
                  ·
                </span>
              </>
            )}
            <span className="subs-mode" title={t(updateMode.tipKey)}>
              {modeLabel}
            </span>
            {dedupedAccount && (
              <>
                <span className="subs-sub-dot" aria-hidden="true">
                  ·
                </span>
                <span className="subs-account" title={dedupedAccount}>
                  {dedupedAccount}
                </span>
              </>
            )}
          </div>
          {showSubRight && (
            <div className="subs-sub-right">
              {isActiveAgyOnHost && <span className="subs-badge is-active-host">{t('subs.activeOnHost')}</span>}
              {isAccountInactive && (
                <span className="subs-badge is-inactive" title={t('subs.accountInactiveHint')}>
                  {t('subs.accountInactive')}
                </span>
              )}
              {stale && (
                <span className="subs-badge is-stale" title={t('subs.staleHint')}>
                  <AlertTriangle size={11} aria-hidden="true" />
                  <span>{t('subs.staleBadge')}</span>
                </span>
              )}
              {unfetched && <span className="subs-badge is-unfetched">{t('subs.unfetchedBadge')}</span>}
              {item.can_refresh && refreshBtn.labelKind === 'cooldown' && cooldownLeft > 0 && (
                <span className="subs-cooldown-tag tnum" title={refreshTitle} aria-hidden="true">
                  {formatRefreshWaitButton(cooldownLeft, lang)}
                </span>
              )}
              {isUpdating ? (
                <span className="subs-head-meta subs-updating" role="status">
                  <span className="subs-updating-dot" aria-hidden="true" />
                  <span>{t('subs.updating')}</span>
                </span>
              ) : (
                freshnessText && (
                  <span className="subs-head-meta tnum" title={metaTitle || undefined}>
                    {freshnessText}
                  </span>
                )
              )}
            </div>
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
                  inactive={isAccountInactive}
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
                  inactive={isAccountInactive}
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
                inactive={isAccountInactive}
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
                inactive={isAccountInactive}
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
                inactive={isAccountInactive}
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
    if (item.provider === 'agy' || item.provider === 'claude') {
      // Both Antigravity and Claude can have multiple accounts on the same host
      // (and `item.hosts` retains historical associations across account switches):
      // never push one account's payload directly into another session's status bar.
      // Emit a cache-invalidation signal so each open conversation re-fetches its
      // own session-bound cached quota snapshot.
      const hostIds = new Set<number>()
      if (item.host_id > 0) hostIds.add(item.host_id)
      for (const h of item.hosts ?? []) {
        if (h.host_id > 0) hostIds.add(h.host_id)
      }
      for (const hid of hostIds) {
        emitSubscriptionQuotaInvalidate({
          provider: item.provider,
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
      if (err.code === 'account_changed' || err.code === 'signed_out') {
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
  const [showHidden, setShowHidden] = useState(false)
  const [togglingKeys, setTogglingKeys] = useState<Record<string, boolean>>({})
  const [ctxMenu, setCtxMenu] = useState<{ item: SubscriptionItem; anchor: DOMRect; trigger: HTMLElement | null } | null>(null)
  const hiddenSectionRef = useRef<HTMLDivElement | null>(null)
  const codexRecheckDoneRef = useRef(false)
  const pendingHiddenByKeyRef = useRef<Map<string, number>>(new Map())

  const getPendingHiddenKeys = useCallback((): ReadonlySet<string> | undefined => {
    if (pendingHiddenByKeyRef.current.size === 0) return undefined
    return new Set(pendingHiddenByKeyRef.current.keys())
  }, [])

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
  const lastLoadedAtRef = useRef<number>(0)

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
        lastLoadedAtRef.current = Date.now()
        setItems((prev) => {
          const merged = mergeSubscriptionItems(prev, res.items ?? [], getPendingHiddenKeys())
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
          const pending = getPendingHiddenKeys()
          const next = prev.map((cur) =>
            subscriptionItemKey(cur) === ev.oldKey ? mergeSubscriptionItems([cur], [ev.item], pending)[0] : cur,
          )
          itemsRef.current = next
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

  // Reload subscriptions list whenever an Antigravity account switch completes or cancels.
  useEffect(() => {
    const onSwitchCompleted = () => {
      void reload()
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener(AGY_ACCOUNT_SWITCH_COMPLETED, onSwitchCompleted)
      return () => window.removeEventListener(AGY_ACCOUNT_SWITCH_COMPLETED, onSwitchCompleted)
    }
  }, [reload])

  const onSwitchAccount = useCallback(
    (hostId: number, hostName: string) => {
      openAgyAccountSwitchModal({
        hostId,
        hostName: hostName || undefined,
        onCompleted: () => void reload(),
      })
    },
    [reload],
  )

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
          const merged = mergeSubscriptionItems(prev, res.items ?? [], getPendingHiddenKeys())
          itemsRef.current = merged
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
  const visibleItems = useMemo(() => sorted.filter((it) => !it.hidden), [sorted])
  const multiAgyAccounts = useMemo(
    () => visibleItems.filter((it) => it.provider === 'agy').length >= 2,
    [visibleItems],
  )
  const hiddenItems = useMemo(() => sorted.filter((it) => !!it.hidden), [sorted])
  const refreshable = useMemo(() => refreshableSubscriptions(visibleItems, nowSec), [visibleItems, nowSec])

  // If any visible Codex card is shown on initial mount, schedule one quiet
  // re-fetch 1.5s later so any background logout sweep for Codex is reflected
  // without marking passive Codex cards as refreshing.
  const hasVisibleCodex = useMemo(
    () => visibleItems.some((it) => it.provider === 'codex'),
    [visibleItems],
  )
  useEffect(() => {
    if (!hasVisibleCodex || codexRecheckDoneRef.current) return
    codexRecheckDoneRef.current = true
    const id = window.setTimeout(() => {
      void api<SubscriptionsListResponse>('GET', '/api/subscriptions')
        .then((res) => {
          if (!res || typeof res !== 'object' || !Array.isArray(res.items)) return
          setItems((prev) => {
            const merged = mergeSubscriptionItems(prev, res.items ?? [], getPendingHiddenKeys())
            itemsRef.current = merged
            recordLatestItems(merged)
            return merged
          })
          setNowSec(Math.floor(Date.now() / 1000))
        })
        .catch(() => {})
    }, 1500)
    return () => window.clearTimeout(id)
  }, [hasVisibleCodex])

  // Collapse the hidden disclosure automatically if the last hidden item is restored.
  useEffect(() => {
    if (hiddenItems.length === 0 && showHidden) {
      setShowHidden(false)
    }
  }, [hiddenItems.length, showHidden])

  // Re-check freshness silently on window focus or tab return when the page
  // has been open for more than 5 minutes with no refresh currently running.
  useEffect(() => {
    const checkFresh = () => {
      if (typeof document !== 'undefined' && document.hidden) return
      if (lastLoadedAtRef.current <= 0 || Date.now() - lastLoadedAtRef.current < 5 * 60_000) return
      if (bgRefreshing || refreshLockState.refreshingKey || refreshLockState.refreshingAll) return
      if (ctlRef.current?.isInFlight()) return
      ctlRef.current?.trigger({ source: 'poll' })
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener('focus', checkFresh)
    }
    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
      document.addEventListener('visibilitychange', checkFresh)
    }
    return () => {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener('focus', checkFresh)
      }
      if (typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
        document.removeEventListener('visibilitychange', checkFresh)
      }
    }
  }, [bgRefreshing])

  const setItemHidden = useCallback(
    async (item: SubscriptionItem, hidden: boolean, opts?: { showToast?: boolean }) => {
      const key = subscriptionItemKey(item)
      const currentItem = itemsRef.current?.find((cur) => subscriptionItemKey(cur) === key) ?? item
      const prevHidden = !!currentItem.hidden
      const prevHiddenAt = currentItem.hidden_at
      const prevHiddenUpdatedAt = currentItem.hidden_updated_at
      const nowSecLocal = Math.floor(Date.now() / 1000)
      const optimisticAt = hidden ? nowSecLocal : 0
      const optimisticRev = Math.max(nowSecLocal, (currentItem.hidden_updated_at ?? 0) + 1)

      pendingHiddenByKeyRef.current.set(key, (pendingHiddenByKeyRef.current.get(key) ?? 0) + 1)
      let released = false
      const releasePending = () => {
        if (released) return
        released = true
        const rem = (pendingHiddenByKeyRef.current.get(key) ?? 1) - 1
        if (rem <= 0) pendingHiddenByKeyRef.current.delete(key)
        else pendingHiddenByKeyRef.current.set(key, rem)
      }

      setTogglingKeys((prev) => ({ ...prev, [key]: true }))
      setItems((prev) => {
        if (!prev) return prev
        const next = prev.map((cur) =>
          subscriptionItemKey(cur) === key
            ? {
                ...cur,
                hidden: hidden || undefined,
                hidden_at: optimisticAt || undefined,
                hidden_updated_at: optimisticRev,
              }
            : cur,
        )
        itemsRef.current = next
        recordLatestItems(next)
        return next
      })
      try {
        const res = await api<SubscriptionHiddenResponse>('POST', '/api/subscriptions/hidden', {
          provider: item.provider,
          account_key: item.account_key,
          hidden,
        })
        releasePending()
        setItems((prev) => {
          const next = applyAuthoritativeHiddenItem(prev, key, res.item)
          if (!next) return prev
          itemsRef.current = next
          recordLatestItems(next)
          return next
        })
        if (hidden && opts?.showToast) {
          const name = subscriptionDisplayName(res.item)
          toast(t('subs.hiddenToast', { name }), false, {
            label: t('common.undo'),
            run: () => void setItemHidden(res.item, false),
          })
        }
      } catch (err) {
        releasePending()
        setItems((prev) => {
          if (!prev) return prev
          const next = prev.map((cur) =>
            subscriptionItemKey(cur) === key
              ? {
                  ...cur,
                  hidden: prevHidden || undefined,
                  hidden_at: prevHiddenAt,
                  hidden_updated_at: prevHiddenUpdatedAt,
                }
              : cur,
          )
          itemsRef.current = next
          recordLatestItems(next)
          return next
        })
        toast(errorText(err), true)
      } finally {
        releasePending()
        setTogglingKeys((prev) => {
          if (!prev[key]) return prev
          const copy = { ...prev }
          delete copy[key]
          return copy
        })
      }
    },
    [toast],
  )

  const onHide = useCallback(
    (item: SubscriptionItem) => {
      void setItemHidden(item, true, { showToast: true })
    },
    [setItemHidden],
  )

  const onShowAllHidden = useCallback(async () => {
    const list = [...hiddenItems]
    await Promise.allSettled(list.map((it) => setItemHidden(it, false)))
  }, [hiddenItems, setItemHidden])

  const onOpenHost = async (hostId: number) => {
    if (openingHostId !== null || busyHost !== null) return
    if (hostId <= 0) {
      navigate('/hosts')
      return
    }
    setOpeningHostId(hostId)
    try {
      const h = await api<Host>('GET', '/api/hosts/' + hostId)
      connect(h)
    } catch {
      navigate('/hosts')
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
          (latest.hidden || !latest.can_refresh || latest.refreshing || refreshCooldownRemaining(latest.next_refresh_at, nowCheck) > 0)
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

  const onToggleHiddenPanel = () => {
    const next = !showHidden
    setShowHidden(next)
    if (next) {
      window.requestAnimationFrame(() => {
        hiddenSectionRef.current?.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      })
    }
  }

  const pendingSubsActionRef = useRef<PendingPaletteActionEntry<Extract<PaletteAction, { type: 'subs-refresh-all' }>> | null>(null)
  const subsPaletteRef = useRef<(a: PaletteAction) => void>(() => {})
  subsPaletteRef.current = (a) => {
    if (a.type === 'subs-refresh-all') {
      if (itemsRef.current !== null) void onRefreshAll()
    } else if (a.type === 'subs-toggle-hidden') {
      if (hiddenItems.length > 0) onToggleHiddenPanel()
    }
  }
  useEffect(() => {
    const initial = consumePendingPaletteActionEntry(
      (a): a is Extract<PaletteAction, { type: 'subs-refresh-all' }> => a.type === 'subs-refresh-all',
    )
    if (initial) pendingSubsActionRef.current = initial
    const onAct = (e: Event) => {
      const detail = (e as CustomEvent<PaletteAction>).detail
      if (!detail) return
      if (detail.type === 'subs-refresh-all') {
        const queued = consumePendingPaletteActionEntry(
          (a): a is Extract<PaletteAction, { type: 'subs-refresh-all' }> => a.type === 'subs-refresh-all',
        )
        if (itemsRef.current !== null) {
          pendingSubsActionRef.current = null
          subsPaletteRef.current(detail)
        } else {
          const now = Date.now()
          pendingSubsActionRef.current = queued ?? {
            action: detail,
            uid: currentPaletteUid(),
            queuedAt: now,
            expiresAt: now + PENDING_PALETTE_ACTION_TTL_MS,
          }
        }
      } else if (detail.type === 'subs-toggle-hidden') {
        subsPaletteRef.current(detail)
      }
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener(PALETTE_ACTION_EVENT, onAct)
    }
    return () => {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener(PALETTE_ACTION_EVENT, onAct)
      }
      consumePendingPaletteAction(
        (a): a is Extract<PaletteAction, { type: 'subs-refresh-all' | 'subs-toggle-hidden' }> =>
          a.type === 'subs-refresh-all' || a.type === 'subs-toggle-hidden',
      )
    }
  }, [])
  const subsLoaded = items !== null
  useEffect(() => {
    if (!subsLoaded) return
    const now = Date.now()
    const cached = pendingSubsActionRef.current
    pendingSubsActionRef.current = null
    const validCached =
      cached && cached.uid === currentPaletteUid() && now <= cached.expiresAt && now >= cached.queuedAt ? cached : null
    const entry =
      validCached ??
      consumePendingPaletteActionEntry(
        (a): a is Extract<PaletteAction, { type: 'subs-refresh-all' }> => a.type === 'subs-refresh-all',
        now,
      )
    if (entry && entry.uid === currentPaletteUid() && now <= entry.expiresAt && now >= entry.queuedAt) {
      subsPaletteRef.current(entry.action)
    }
  }, [subsLoaded])

  const headActions =
    sorted.length > 0 ? (
      <div className="subs-head-actions">
        {hiddenItems.length > 0 && (
          <button
            type="button"
            className={'subs-toolbar-btn subs-hidden-toggle-btn' + (showHidden ? ' is-active' : '')}
            aria-expanded={showHidden}
            title={t('subs.hiddenToggleTip')}
            onClick={onToggleHiddenPanel}
          >
            <EyeOff size={12} aria-hidden="true" />
            <span>{t('subs.hiddenCount', { n: hiddenItems.length })}</span>
          </button>
        )}
        {visibleItems.length > 0 && (
          <button
            type="button"
            className="subs-toolbar-btn subs-refresh-all-btn"
            disabled={refreshAllDisabled}
            aria-busy={refreshingAll || undefined}
            title={refreshAllTitle}
            onClick={() => onRefreshAll()}
          >
            <RefreshCw size={12} className={refreshingAll ? 'spin' : undefined} aria-hidden="true" />
            <span>{refreshingAll ? t('subs.refreshing') : t('subs.refreshAll')}</span>
            {!refreshingAll && refreshable.length > 0 && (
              <span className="subs-toolbar-count tnum" aria-hidden="true">
                {refreshable.length}
              </span>
            )}
          </button>
        )}
      </div>
    ) : null

  return (
    <>
      {pageHead && (
        <div className="page-head">
          <BackButton className="phone-only" onClick={() => navigate('/settings')} />
          <h1>{t('subs.title')}</h1>
          <div className="spacer" />
          {headActions}
        </div>
      )}
      <section className="section subs-section">
        <div className={'subs-head' + (pageHead ? ' is-lead-only' : '')}>
          <div className="subs-head-text">
            {heading && !pageHead && <h2>{t('subs.title')}</h2>}
            <p className="hint">{t('subs.intro')}</p>
          </div>
          {!pageHead && headActions}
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
        <>
          {visibleItems.length > 0 ? (
            <div className="subs-list">
              {visibleItems.map((item) => {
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
                    hiding={!!togglingKeys[itemKey]}
                    multiAgyAccounts={multiAgyAccounts}
                    onRefresh={onRefresh}
                    onOpenHost={onOpenHost}
                    onHide={onHide}
                    onSwitchAccount={onSwitchAccount}
                    onContextMenu={(e) => {
                      if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                      e.preventDefault()
                      setCtxMenu({
                        item,
                        anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                        trigger: e.currentTarget,
                      })
                    }}
                  />
                )
              })}
            </div>
          ) : (
            <div className="subs-all-hidden">
              <div className="subs-all-hidden-icon" aria-hidden="true">
                <EyeOff size={18} strokeWidth={1.75} />
              </div>
              <div className="subs-all-hidden-body">
                <div className="subs-all-hidden-title">
                  {hiddenItems.length === 1
                    ? t('subs.allHiddenTitleOne')
                    : t('subs.allHiddenTitle', { n: hiddenItems.length })}
                </div>
                <p className="hint">{t('subs.allHiddenHint')}</p>
              </div>
              <div className="subs-all-hidden-actions">
                <button
                  type="button"
                  className={'subs-toolbar-btn' + (showHidden ? ' is-active' : '')}
                  aria-expanded={showHidden}
                  onClick={() => setShowHidden((v) => !v)}
                >
                  <Eye size={12} aria-hidden="true" />
                  <span>{showHidden ? t('subs.collapseHidden') : t('subs.manageHidden')}</span>
                </button>
                <button type="button" className="subs-toolbar-btn" onClick={() => void onShowAllHidden()}>
                  <span>{t('subs.showAll')}</span>
                </button>
              </div>
            </div>
          )}

          {hiddenItems.length > 0 && (
            <div ref={hiddenSectionRef} className={'subs-hidden-disclosure' + (showHidden ? ' is-open' : '')}>
              <div className="subs-hidden-bar">
                <button
                  type="button"
                  className="subs-hidden-trigger"
                  aria-expanded={showHidden}
                  onClick={() => setShowHidden((v) => !v)}
                >
                  <ChevronRight
                    size={14}
                    className={'subs-hidden-chev' + (showHidden ? ' is-open' : '')}
                    aria-hidden="true"
                  />
                  <span>
                    {hiddenItems.length === 1
                      ? t('subs.hiddenSectionLabelOne')
                      : t('subs.hiddenSectionLabel', { n: hiddenItems.length })}
                  </span>
                </button>
                {showHidden && hiddenItems.length > 1 && (
                  <button type="button" className="link-btn subs-show-all-btn" onClick={() => void onShowAllHidden()}>
                    {t('subs.showAll')}
                  </button>
                )}
              </div>
              {showHidden && (
                <div className="subs-hidden-list">
                  {hiddenItems.map((item) => {
                    const itemKey = subscriptionItemKey(item)
                    const plan = quotaPlanLabel(item.plan || item.quota.plan)
                    const hosts = subscriptionHostsSummary(item)
                    const hostLabel = hosts.length > 1 ? `${hosts[0]} +${hosts.length - 1}` : hosts[0] ?? ''
                    const accountLabel = item.provider !== 'devin' ? (item.account_label ?? '') : ''
                    const updatedWhen =
                      item.updated_at > 0 ? whenText(item.updated_at, nowSec * 1000) : t('subs.notRefreshedYet')
                    const detailParts = [accountLabel, hostLabel, updatedWhen].filter(Boolean)
                    return (
                      <div
                        key={itemKey}
                        className="subs-hidden-row"
                        onContextMenu={(e) => {
                          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                          e.preventDefault()
                          setCtxMenu({
                            item,
                            anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                            trigger: e.currentTarget,
                          })
                        }}
                      >
                        <div className="subs-hidden-main">
                          <div className="subs-hidden-title">
                            <AgentIcon program={providerIconProgram(item.provider)} size={16} bare />
                            <span className="subs-hidden-provider">{providerDisplayName(item.provider)}</span>
                            {plan && <span className="subs-plan">{plan}</span>}
                          </div>
                          {detailParts.length > 0 && (
                            <div className="subs-hidden-meta" title={detailParts.join(' · ')}>
                              {detailParts.join(' · ')}
                            </div>
                          )}
                        </div>
                        <button
                          type="button"
                          className="subs-toolbar-btn subs-unhide-btn"
                          disabled={!!togglingKeys[itemKey]}
                          onClick={() => void setItemHidden(item, false)}
                        >
                          <Eye size={12} aria-hidden="true" />
                          <span>{t('subs.show')}</span>
                        </button>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </>
      )}
      {ctxMenu && (() => {
        const it = ctxMenu.item
        const key = subscriptionItemKey(it)
        const hosts = subscriptionHostsSummary(it)
        const copyVal = dedupedSubscriptionAccountLabel(it, hosts) || hosts[0] || subscriptionDisplayName(it)
        const refreshDisabled =
          refreshingAll ||
          refreshingKey !== '' ||
          !!it.refreshing ||
          refreshCooldownRemaining(it.next_refresh_at, nowSec) > 0
        const menuTitle = subscriptionDisplayName(it)
        const ctxPrimaryHost = subscriptionPrimaryHost(it)
        const ctxSwitchHostId =
          it.provider === 'agy' ? (it.host_id > 0 ? it.host_id : (ctxPrimaryHost?.hostId ?? 0)) : 0
        const ctxSwitchHostName = ctxPrimaryHost?.hostName || it.host_name || ''
        const ctxIsOffline = !isSubscriptionAccountInactive(it) && it.refresh_reason === 'host_offline'
        return (
          <MenuLayer
            label={menuTitle}
            heading={menuTitle}
            anchor={ctxMenu.anchor}
            at="point"
            sheet={false}
            trigger={() => ctxMenu.trigger}
            items={[
              !it.hidden && it.provider === 'agy' && ctxSwitchHostId > 0 && !ctxIsOffline
                ? {
                    label: t('agySwitch.switchAction'),
                    icon: <ArrowLeftRight size={16} />,
                    onSelect: () => onSwitchAccount(ctxSwitchHostId, ctxSwitchHostName),
                  }
                : null,
              !it.hidden && it.can_refresh
                ? {
                    label: t('subs.refresh'),
                    icon: <RefreshCw size={16} />,
                    disabled: refreshDisabled,
                    onSelect: () => void onRefresh(it),
                  }
                : null,
              it.hidden
                ? {
                    label: t('subs.show'),
                    icon: <Eye size={16} />,
                    disabled: !!togglingKeys[key],
                    onSelect: () => void setItemHidden(it, false),
                  }
                : {
                    label: t('subs.hide'),
                    icon: <EyeOff size={16} />,
                    disabled: !!togglingKeys[key],
                    onSelect: () => onHide(it),
                  },
              {
                label: t('common.copy'),
                icon: <Copy size={16} />,
                separator: true,
                onSelect: () => {
                  void copyText(copyVal).then((ok) => {
                    if (ok) toast(t('common.copied'))
                  })
                },
              },
            ].filter(Boolean) as MenuItem[]}
            onClose={() => setCtxMenu(null)}
          />
        )
      })()}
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
