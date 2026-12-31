import type { RefObject } from 'react'
import { AlertTriangle, ArrowLeftRight, ArrowUpRight, RotateCw } from 'lucide-react'
import { getLang, relTime, t, type I18nKey } from '../i18n'
import { openSettingsModal } from '../pages/settingsModal'
import { openAgyAccountSwitchModal } from './agyAccountSwitchModal'
import { AgentIcon, ModelGlyph } from './agentIcons'
import type { ConvoQuota, ConvoQuotaWindow } from './conversation'
import { hhmm } from './convoTime'
import type { QuotaDisplayMode } from './quotaDisplay'
import { pickMostUsedQuotaWindow, quotaPlanLabel, quotaTitleText } from './quotaPlan'
import {
  dedupedSubscriptionAccountLabel,
  effectiveWindowTone,
  formatCreditsAmount,
  formatForecastSummary,
  isSubscriptionStale,
  providerIconProgram,
  quotaWindowCapturedAt,
  scopedAllowancePct,
  subscriptionCreditsState,
  subscriptionHostsSummary,
  subscriptionWindowForecast,
  validWeeklyScoped,
  type ForecastWindowKind,
  type SubQuotaCredits,
  type SubQuotaScopedLimit,
  type SubscriptionItem,
} from './subscriptions'

export type QuotaPopoverProvider = 'agy' | 'claude' | 'codex'

export interface QuotaPopoverGroup {
  name: string
  five_hour?: ConvoQuotaWindow
  weekly?: ConvoQuotaWindow
}

export interface AgyOtherAccountQuota {
  account: string
  plan?: string
  active_on_host?: boolean
  updated_at?: number
  groups?: QuotaPopoverGroup[]
}

export interface QuotaPopoverData {
  known: boolean
  updated_at?: number
  plan?: string
  account?: string
  remaining_credits?: number
  five_hour?: ConvoQuotaWindow
  daily?: ConvoQuotaWindow
  weekly?: ConvoQuotaWindow
  monthly?: ConvoQuotaWindow
  weekly_scoped?: SubQuotaScopedLimit[]
  groups?: QuotaPopoverGroup[]
  credits?: SubQuotaCredits
  read_failed?: boolean
  account_state?: 'confirmed' | 'unknown'
  pre_login?: boolean
  host_account?: string
  host_signed_out?: boolean
  account_mismatch?: boolean
  shared_server?: boolean
  account_count?: number
  other_accounts?: AgyOtherAccountQuota[]
}

export interface GlobalQuotaWinSummary {
  kind: 'five_hour' | 'daily' | 'weekly' | 'monthly'
  nameKey: I18nKey
  used: number
  pct: number
  remainingPct: number
  isExpired: boolean
  end: number
  tone: '' | 'warn' | 'danger'
  usedText: string
  remainingText: string
  resetText: string
  groupName?: string
}

export interface GlobalQuotaPlatformSummary {
  provider: string
  label: string
  plan?: string
  primary: GlobalQuotaWinSummary
  windows: GlobalQuotaWinSummary[]
  tone: '' | 'warn' | 'danger'
}

function popQuotaClock(sec: number) {
  const d = new Date(sec * 1000)
  const time = hhmm(d)
  return d.toDateString() === new Date().toDateString()
    ? time
    : [
        d.toLocaleDateString(getLang(), { month: 'short', day: 'numeric' }),
        d.toLocaleDateString(getLang(), { weekday: 'short' }),
        time,
      ].join(' ')
}

function popUntilShort(sec: number) {
  const m = Math.max(1, Math.round(sec / 60))
  const d = Math.floor(m / 1440)
  const h = Math.floor((m % 1440) / 60)
  const min = m % 60
  return d
    ? h
      ? t('wb.untilDH', { d, h })
      : t('wb.untilD', { d })
    : h
      ? min
        ? t('wb.untilHM', { h, m: min })
        : t('wb.untilH', { h })
      : t('wb.untilM', { m: min })
}

function popResetClock(sec: number) {
  const d = new Date(sec * 1000)
  const time = hhmm(d)
  if (d.toDateString() === new Date().toDateString()) return time
  const week = d.toLocaleDateString(getLang(), { weekday: 'short' })
  return sec * 1000 - Date.now() < 7 * 86400000
    ? [week, time].join(' ')
    : [d.toLocaleDateString(getLang(), { month: 'short', day: 'numeric' }), week, time].join(' ')
}

export function QuotaModeToggle({
  mode,
  onChange,
}: {
  mode: QuotaDisplayMode
  onChange: (next: QuotaDisplayMode) => void
}) {
  return (
    <div
      className="wb-quota-mode-seg"
      role="group"
      aria-label={t('quota.modeToggleLabel')}
      onMouseDown={(e) => e.preventDefault()}
      onPointerDown={(e) => e.stopPropagation()}
    >
      <button
        type="button"
        className={'wb-quota-mode-btn' + (mode === 'used' ? ' is-active' : '')}
        aria-pressed={mode === 'used'}
        onMouseDown={(e) => e.preventDefault()}
        onClick={(e) => {
          e.preventDefault()
          e.stopPropagation()
          onChange('used')
        }}
      >
        {t('quota.modeUsed')}
      </button>
      <button
        type="button"
        className={'wb-quota-mode-btn' + (mode === 'remaining' ? ' is-active' : '')}
        aria-pressed={mode === 'remaining'}
        onMouseDown={(e) => e.preventDefault()}
        onClick={(e) => {
          e.preventDefault()
          e.stopPropagation()
          onChange('remaining')
        }}
      >
        {t('quota.modeRemaining')}
      </button>
    </div>
  )
}

export function resolveQuotaAccountLabel(
  shownAccount: string | undefined,
  provider: QuotaPopoverProvider,
  hostId: number | undefined,
  globalSubs: SubscriptionItem[] | null,
  accountState?: 'confirmed' | 'unknown',
): string {
  if (provider === 'agy' && accountState === 'unknown') return ''
  const matched = globalSubs?.find(
    (item) =>
      item.provider === provider &&
      (!hostId || item.host_id === hostId || item.hosts?.some((h) => h.host_id === hostId)),
  )
  const direct = (shownAccount ?? '').trim()
  if (direct && !/^host:\d+$/.test(direct)) {
    if (matched) {
      const hosts = subscriptionHostsSummary(matched)
      if (hosts.some((h) => h.trim() === direct)) return ''
    }
    return direct
  }
  if (provider === 'agy') return ''
  if (!matched) return ''
  return dedupedSubscriptionAccountLabel(matched, subscriptionHostsSummary(matched))
}

function formatOtherAccountSummary(
  other: AgyOtherAccountQuota,
  now: number,
  quotaMode: QuotaDisplayMode,
): string {
  const five = pickMostUsedQuotaWindow(other.groups, (g) => g.five_hour, now)
  const weekly = pickMostUsedQuotaWindow(other.groups, (g) => g.weekly, now)
  const parts: string[] = []
  const fmtWin = (kind: 'five_hour' | 'weekly', w: ConvoQuotaWindow | undefined) => {
    if (!w) return
    const expired = w.resets_at > 0 && w.resets_at <= now
    if (expired) {
      if (!other.active_on_host) {
        parts.push(`${t(kind === 'five_hour' ? 'quota.fiveHour' : 'quota.weekly')} ${t('quota.pastResetShort')}`)
      } else {
        parts.push(t(kind === 'five_hour' ? 'wb.quotaResetFiveHour' : 'wb.quotaResetWeekly'))
      }
      return
    }
    const used = Math.round(Math.max(0, Math.min(100, w.used)))
    const rem = Math.max(0, Math.min(100, 100 - used))
    parts.push(
      quotaMode === 'remaining'
        ? t(kind === 'five_hour' ? 'wb.quotaRemainingFiveHour' : 'wb.quotaRemainingWeekly', { n: rem })
        : t(kind === 'five_hour' ? 'wb.quotaUsedFiveHour' : 'wb.quotaUsedWeekly', { n: used }),
    )
  }
  fmtWin('five_hour', five)
  fmtWin('weekly', weekly)
  return parts.length > 0 ? parts.join(' · ') : t('subs.noWindows')
}

function QuotaPopWindowRow({
  label,
  modelBadge,
  showModelGlyph = false,
  kind,
  used,
  end,
  winAt,
  now,
  failed,
  lang,
  quotaMode,
  capPct,
}: {
  label: string
  modelBadge?: string
  showModelGlyph?: boolean
  kind: ForecastWindowKind
  used: number
  end: number
  winAt: number
  now: number
  failed: boolean
  lang: string
  quotaMode: QuotaDisplayMode
  capPct?: number
}) {
  const isExpired = end > 0 && end <= now
  const effectiveUsed = isExpired ? 0 : Math.max(0, Math.min(100, used))
  const winStale = failed || winAt <= 0 || isSubscriptionStale(winAt, now)
  const fc = subscriptionWindowForecast(kind, effectiveUsed, end, winAt, now, winStale)
  const baseTone = isExpired ? '' : effectiveUsed >= 95 ? 'danger' : effectiveUsed >= 80 ? 'warn' : ''
  const tone = isExpired ? '' : effectiveWindowTone(baseTone, fc)
  const fcText = isExpired ? null : formatForecastSummary(fc, now, lang)
  const pct = Math.round(effectiveUsed)
  const remainingPct = isExpired ? 100 : Math.max(0, Math.min(100, 100 - pct))
  const barPct = isExpired
    ? quotaMode === 'remaining'
      ? 100
      : 0
    : quotaMode === 'remaining'
      ? remainingPct
      : pct
  const popPctText = isExpired
    ? t('wb.quotaOverviewReset')
    : quotaMode === 'remaining'
      ? t('wb.quotaOverviewRemaining', { n: remainingPct })
      : t('wb.quotaOverviewUsed', { n: pct })
  const baseLeftMeta =
    quotaMode === 'remaining'
      ? t('wb.quotaOverviewUsed', { n: isExpired ? 0 : pct })
      : t('wb.quotaOverviewRemaining', { n: remainingPct })
  const leftMeta =
    capPct !== undefined ? `${baseLeftMeta} · ${t('subs.scopedCapNote', { cap: capPct })}` : baseLeftMeta
  const rightMeta = isExpired
    ? t('wb.quotaOverviewReset')
    : end > now
      ? `${t('wb.quotaResetsIn', { d: popUntilShort(end - now) })} · ${popResetClock(end)}`
      : remainingPct >= 100
        ? t('quota.available')
        : ''
  return (
    <div className={'wb-quota-pop-row' + (tone ? ' is-' + tone : '')}>
      <div className="wb-quota-pop-row-top">
        <span className="wb-quota-pop-name">
          {showModelGlyph && modelBadge && <ModelGlyph model={modelBadge} size={12} />}
          {!showModelGlyph && <span className="wb-quota-pop-win">{label}</span>}
          {modelBadge && (
            <span className="wb-quota-pop-model" title={modelBadge}>
              {modelBadge}
            </span>
          )}
          {showModelGlyph && <span className="wb-quota-pop-win-sub">{label}</span>}
        </span>
        <span className="wb-quota-pop-pct">{popPctText}</span>
      </div>
      <div className="wb-quota-pop-track" aria-hidden="true">
        <div className="wb-quota-pop-fill" style={{ width: `${Math.max(0, Math.min(100, barPct))}%` }} />
      </div>
      <div className="wb-quota-pop-meta">
        <span>{leftMeta}</span>
        {rightMeta && <span>{rightMeta}</span>}
      </div>
      {fcText && <div className={'wb-quota-pop-fc' + (tone ? ' is-' + tone : '')}>{fcText}</div>}
    </div>
  )
}

export function QuotaChipPopover({
  popRef,
  popPos,
  agentProgram,
  agentName,
  activeProvider,
  hostId,
  currentAgySid,
  codex,
  shown,
  rawQuota,
  globalSubs,
  failed,
  at,
  now,
  lang,
  quotaMode,
  setQuotaMode,
  refreshing,
  refreshNow,
  onRestartSession,
  onBindToHost,
  onClose,
}: {
  popRef: RefObject<HTMLDivElement | null>
  popPos: { left: number; bottom: number }
  agentProgram: string
  agentName: string
  activeProvider: QuotaPopoverProvider
  hostId?: number
  currentAgySid?: string
  codex: boolean
  shown?: ConvoQuota | QuotaPopoverData
  rawQuota?: QuotaPopoverData
  globalSubs: SubscriptionItem[] | null
  failed: boolean
  at?: number
  now: number
  lang: string
  quotaMode: QuotaDisplayMode
  setQuotaMode: (next: QuotaDisplayMode) => void
  refreshing: boolean
  refreshNow: () => void
  onRestartSession?: () => void
  onBindToHost?: () => void
  onClose: () => void
}) {
  const planLabel = quotaPlanLabel(shown?.plan)
  const accountLabel = resolveQuotaAccountLabel(
    shown?.account,
    activeProvider,
    hostId,
    globalSubs,
    rawQuota?.account_state,
  )
  const isAgyUnknown = activeProvider === 'agy' && rawQuota?.account_state === 'unknown'
  const isAgyPreLogin = isAgyUnknown && rawQuota?.pre_login === true
  const isAgyMismatch = activeProvider === 'agy' && rawQuota?.account_mismatch === true
  const otherAccounts = activeProvider === 'agy' ? rawQuota?.other_accounts ?? [] : []
  const groups = rawQuota?.groups
  const hasGroups = !!(groups && groups.length > 0)
  const scopedWeekly = hasGroups ? [] : validWeeklyScoped(rawQuota?.weekly_scoped)
  const flatWindows: readonly [I18nKey, ForecastWindowKind, ConvoQuotaWindow | undefined][] = [
    ['quota.fiveHour', 'five_hour', shown?.five_hour],
    ['quota.daily', 'daily', rawQuota?.daily],
    ['quota.weekly', 'weekly', shown?.weekly],
    ['quota.monthly', 'monthly', rawQuota?.monthly],
  ]
  const hasFlatWindows = flatWindows.some(([, , w]) => !!w)
  const remCredits =
    typeof shown?.remaining_credits === 'number' &&
    Number.isFinite(shown.remaining_credits) &&
    shown.remaining_credits > 0
      ? shown.remaining_credits
      : undefined
  const spendCredits = remCredits === undefined ? rawQuota?.credits : undefined
  const spendCreditsState =
    spendCredits && spendCredits.limit > 0
      ? subscriptionCreditsState(spendCredits, now, failed || isSubscriptionStale(at ?? 0, now))
      : undefined

  return (
    <div
      ref={popRef}
      className="wb-quota-pop"
      role="dialog"
      aria-label={quotaTitleText(t('quota.title'), shown?.plan)}
      style={{ left: `${popPos.left}px`, bottom: `${popPos.bottom}px` }}
    >
      <div className="wb-quota-pop-top">
        <div className="wb-quota-pop-head">
          <div className="wb-quota-pop-id">
            <span className="wb-quota-pop-brand" aria-hidden="true">
              <AgentIcon program={agentProgram} size={16} bare />
            </span>
            <span className="wb-quota-pop-title" title={quotaTitleText(agentName, shown?.plan)}>
              {agentName}
            </span>
            {planLabel && (
              <span className="wb-quota-pop-plan" title={planLabel}>
                {planLabel}
              </span>
            )}
          </div>
          <div className="wb-quota-pop-toolbar">
            <QuotaModeToggle mode={quotaMode} onChange={setQuotaMode} />
            {!codex && (
              <button
                type="button"
                className="wb-quota-pop-refresh"
                disabled={refreshing}
                onClick={refreshNow}
                title={t('preview.reload')}
                aria-label={t('preview.reload')}
              >
                <RotateCw size={13} className={refreshing ? 'spin' : undefined} aria-hidden="true" />
              </button>
            )}
          </div>
        </div>
        {accountLabel && (
          <div className="wb-quota-pop-acct" title={accountLabel}>
            {accountLabel}
          </div>
        )}
        {isAgyUnknown && (rawQuota?.host_account || rawQuota?.host_signed_out) && (
          <div className="wb-quota-pop-note">
            <span>
              {rawQuota.host_account
                ? t(isAgyPreLogin ? 'quota.agyPreLoginHostNote' : 'quota.agyUnknownHostNote', {
                    host: rawQuota.host_account,
                  })
                : t('quota.agyUnknownSignedOutNote')}
            </span>
            {rawQuota.host_account && !rawQuota.host_signed_out && (onBindToHost || onRestartSession) && (
              <div className="wb-quota-pop-note-acts">
                {onBindToHost && (
                  <button
                    type="button"
                    className="wb-quota-pop-bind-act"
                    onClick={() => {
                      onClose()
                      onBindToHost()
                    }}
                  >
                    {t('quota.bindToHost', { host: rawQuota.host_account })}
                  </button>
                )}
                {onRestartSession && (
                  <button
                    type="button"
                    className="wb-quota-pop-mismatch-act"
                    onClick={() => {
                      onClose()
                      onRestartSession()
                    }}
                  >
                    {t('quota.restartSession')}
                  </button>
                )}
              </div>
            )}
          </div>
        )}
        {isAgyMismatch && (
          <div className="wb-quota-pop-mismatch" role="status">
            <div className="wb-quota-pop-mismatch-row">
              <AlertTriangle size={13} className="wb-quota-pop-mismatch-ic" aria-hidden="true" />
              <span className="wb-quota-pop-mismatch-text">
                {!rawQuota?.host_signed_out && rawQuota?.host_account
                  ? t('quota.agyMismatchSwitched', {
                      sessionAcct: accountLabel || rawQuota.account || '',
                      hostAcct: rawQuota.host_account,
                    })
                  : accountLabel || rawQuota?.account
                    ? t('quota.agyMismatchSignedOut', { sessionAcct: accountLabel || rawQuota?.account || '' })
                    : t('quota.agyMismatchSignedOutBare')}
              </span>
            </div>
            {!rawQuota?.host_signed_out && rawQuota?.host_account && onRestartSession && (
              <button
                type="button"
                className="wb-quota-pop-mismatch-act"
                onClick={() => {
                  onClose()
                  onRestartSession()
                }}
              >
                {t('quota.restartToSwitch')}
              </button>
            )}
          </div>
        )}
      </div>

      {hasGroups ? (
        <div className="wb-quota-pop-groups">
          {groups!.map((g) => {
            const groupWins = (
              [
                ['quota.fiveHour', 'five_hour' as ForecastWindowKind, g.five_hour],
                ['quota.weekly', 'weekly' as ForecastWindowKind, g.weekly],
              ] as const
            ).filter(([, , w]) => !!w)
            if (groupWins.length === 0) return null
            return (
              <div key={g.name} className="wb-quota-pop-group">
                <div className="wb-quota-pop-ghead">
                  <ModelGlyph model={g.name} size={13} />
                  <span className="wb-quota-pop-model" title={g.name}>
                    {g.name}
                  </span>
                </div>
                <div className="wb-quota-pop-rows">
                  {groupWins.map(([nameKey, kind, w]) => (
                    <QuotaPopWindowRow
                      key={kind}
                      label={t(nameKey)}
                      kind={kind}
                      used={w!.used}
                      end={w!.resets_at}
                      winAt={quotaWindowCapturedAt(w!.at, shown?.updated_at)}
                      now={now}
                      failed={failed}
                      lang={lang}
                      quotaMode={quotaMode}
                    />
                  ))}
                </div>
              </div>
            )
          })}
        </div>
      ) : hasFlatWindows || scopedWeekly.length > 0 ? (
        <>
          {hasFlatWindows && (
            <div className="wb-quota-pop-rows">
              {flatWindows.map(([nameKey, kind, w]) =>
                !w ? null : (
                  <QuotaPopWindowRow
                    key={kind}
                    label={t(nameKey)}
                    kind={kind}
                    used={w.used}
                    end={w.resets_at}
                    winAt={quotaWindowCapturedAt(w.at, shown?.updated_at)}
                    now={now}
                    failed={failed}
                    lang={lang}
                    quotaMode={quotaMode}
                  />
                ),
              )}
            </div>
          )}
          {scopedWeekly.length > 0 && (
            <div className="wb-quota-pop-scoped">
              {scopedWeekly.map((sc) => (
                <QuotaPopWindowRow
                  key={sc.name}
                  label={t('quota.weekly')}
                  modelBadge={sc.name}
                  showModelGlyph
                  kind="weekly"
                  used={sc.used}
                  end={sc.resets_at}
                  winAt={shown?.updated_at ?? 0}
                  now={now}
                  failed={failed}
                  lang={lang}
                  quotaMode={quotaMode}
                  capPct={scopedAllowancePct(sc)}
                />
              ))}
            </div>
          )}
        </>
      ) : null}

      {remCredits !== undefined ? (
        <div className="wb-quota-pop-credits">
          <span className="wb-quota-pop-credits-label">{t('wb.quotaAiCredits')}</span>
          <span className="wb-quota-pop-credits-val">
            {t('wb.quotaCreditsLeft', { n: Math.round(remCredits).toLocaleString(lang) })}
          </span>
        </div>
      ) : (
        spendCredits &&
        spendCreditsState && (
          <div
            className={
              'wb-quota-pop-credits' +
              (spendCreditsState.tone && spendCreditsState.tone !== 'stale' ? ' is-' + spendCreditsState.tone : '')
            }
          >
            <span className="wb-quota-pop-credits-label">{t('subs.windowCredits')}</span>
            <span className="wb-quota-pop-credits-val">{formatCreditsAmount(spendCredits)}</span>
          </div>
        )
      )}

      {otherAccounts.length > 0 && (
        <div className="wb-quota-pop-others">
          <div className="wb-quota-pop-others-title">
            {t(isAgyUnknown ? 'quota.recordedAccounts' : 'quota.otherAccounts')}
          </div>
          <div className="wb-quota-pop-others-list">
            {otherAccounts.map((other) => {
              const otherPlan = quotaPlanLabel(other.plan)
              const summary = formatOtherAccountSummary(other, now, quotaMode)
              return (
                <div key={other.account} className="wb-quota-pop-other">
                  <div className="wb-quota-pop-other-top">
                    <span className="wb-quota-pop-other-acct" title={other.account}>
                      {other.account}
                    </span>
                    <span className="wb-quota-pop-other-badges">
                      {other.active_on_host && (
                        <span className="wb-quota-pop-other-active">{t('quota.activeOnHostBadge')}</span>
                      )}
                      {otherPlan && (
                        <span className="wb-quota-pop-plan" title={otherPlan}>
                          {otherPlan}
                        </span>
                      )}
                    </span>
                  </div>
                  <div className="wb-quota-pop-other-sum">{summary}</div>
                </div>
              )
            })}
          </div>
        </div>
      )}

      <div className="wb-quota-pop-foot">
        {failed && at ? (
          <span className="wb-quota-pop-updated is-warn" title={t('quota.failedKept', { at: popQuotaClock(at) })}>
            {t('quota.failedKept', { at: popQuotaClock(at) })}
          </span>
        ) : at && at > 0 ? (
          <span className="wb-quota-pop-updated" title={popQuotaClock(at)}>
            {t('quota.updatedAt', { at: relTime(at) })}
          </span>
        ) : (
          <span />
        )}
        <div className="wb-quota-pop-foot-acts">
          {activeProvider === 'agy' && hostId && hostId > 0 && (
            <button
              type="button"
              className="wb-quota-pop-switch"
              onClick={() => {
                onClose()
                openAgyAccountSwitchModal({ hostId, currentAgySid })
              }}
            >
              <ArrowLeftRight size={12} aria-hidden="true" />
              <span>{t('agySwitch.switchAction')}</span>
            </button>
          )}
          <button
            type="button"
            className="wb-quota-pop-manage"
            onClick={() => {
              onClose()
              openSettingsModal('subscriptions')
            }}
          >
            <span>{t('nav.subscriptions')}</span>
            <ArrowUpRight size={12} aria-hidden="true" />
          </button>
        </div>
      </div>
    </div>
  )
}

export function GlobalQuotaOverviewPopover({
  popRef,
  popPos,
  platforms,
  nowSec,
  quotaMode,
  setQuotaMode,
  onClose,
}: {
  popRef: RefObject<HTMLDivElement | null>
  popPos: { left: number; bottom: number }
  platforms: GlobalQuotaPlatformSummary[]
  nowSec: number
  quotaMode: QuotaDisplayMode
  setQuotaMode: (next: QuotaDisplayMode) => void
  onClose: () => void
}) {
  return (
    <div
      ref={popRef}
      className="wb-quota-pop wb-quota-pop-global"
      role="dialog"
      aria-label={t('wb.quotaOverviewTitle')}
      style={{ left: `${popPos.left}px`, bottom: `${popPos.bottom}px` }}
    >
      <div className="wb-quota-pop-top">
        <div className="wb-quota-pop-head">
          <span className="wb-quota-pop-title" title={t('wb.quotaOverviewTitle')}>
            {t('wb.quotaOverviewTitle')}
          </span>
          <div className="wb-quota-pop-toolbar">
            <QuotaModeToggle mode={quotaMode} onChange={setQuotaMode} />
          </div>
        </div>
      </div>
      <div className="wb-quota-pop-groups">
        {platforms.map((p) => {
          const pPlan = quotaPlanLabel(p.plan)
          return (
            <div key={p.provider} className="wb-quota-pop-group">
              <div className="wb-quota-pop-group-title">
                <span className="wb-quota-pop-brand" aria-hidden="true">
                  <AgentIcon program={providerIconProgram(p.provider)} size={14} bare />
                </span>
                <span className="wb-quota-pop-group-name">{p.label}</span>
                {pPlan && (
                  <span className="wb-quota-pop-plan" title={pPlan}>
                    {pPlan}
                  </span>
                )}
              </div>
              <div className="wb-quota-pop-rows">
                {p.windows.map((w) => {
                  const barPct = w.isExpired
                    ? quotaMode === 'remaining'
                      ? 100
                      : 0
                    : quotaMode === 'remaining'
                      ? w.remainingPct
                      : w.pct
                  const popPctText = w.isExpired
                    ? t('wb.quotaOverviewReset')
                    : quotaMode === 'remaining'
                      ? t('wb.quotaOverviewRemaining', { n: w.remainingPct })
                      : t('wb.quotaOverviewUsed', { n: w.pct })
                  const leftMeta =
                    quotaMode === 'remaining'
                      ? t('wb.quotaOverviewUsed', { n: w.isExpired ? 0 : w.pct })
                      : t('wb.quotaOverviewRemaining', { n: w.remainingPct })
                  const rightMeta = w.isExpired
                    ? t('wb.quotaOverviewReset')
                    : w.end > nowSec
                      ? `${t('wb.quotaResetsIn', { d: popUntilShort(w.end - nowSec) })} · ${popResetClock(w.end)}`
                      : w.remainingPct >= 100
                        ? t('quota.available')
                        : ''
                  return (
                    <div key={w.kind} className={'wb-quota-pop-row' + (w.tone ? ' is-' + w.tone : '')}>
                      <div className="wb-quota-pop-row-top">
                        <span className="wb-quota-pop-name">
                          <span className="wb-quota-pop-win">{t(w.nameKey)}</span>
                          {w.groupName && (
                            <span className="wb-quota-pop-model" title={w.groupName}>
                              {w.groupName}
                            </span>
                          )}
                        </span>
                        <span className="wb-quota-pop-pct">{popPctText}</span>
                      </div>
                      <div className="wb-quota-pop-track" aria-hidden="true">
                        <div className="wb-quota-pop-fill" style={{ width: `${Math.max(0, Math.min(100, barPct))}%` }} />
                      </div>
                      <div className="wb-quota-pop-meta">
                        <span>{leftMeta}</span>
                        {rightMeta && <span>{rightMeta}</span>}
                      </div>
                    </div>
                  )
                })}
              </div>
            </div>
          )
        })}
      </div>
      <div className="wb-quota-pop-foot">
        <span />
        <button
          type="button"
          className="wb-quota-pop-manage"
          onClick={() => {
            onClose()
            openSettingsModal('subscriptions')
          }}
        >
          <span>{t('nav.subscriptions')}</span>
          <ArrowUpRight size={12} aria-hidden="true" />
        </button>
      </div>
    </div>
  )
}
