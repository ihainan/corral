import { useEffect, useMemo, useState, type RefObject } from 'react'
import { ChevronRight, Gauge, TriangleAlert } from 'lucide-react'
import { Dialog, DialogHead } from '../components/ui'
import { t } from '../i18n'
import { useCachedSubscriptions } from './Conversation'
import {
  isSubscriptionStale,
  providerDisplayName,
  subscriptionWindowState,
  type SubQuotaWindow,
  type SubscriptionItem,
} from './subscriptions'

export interface MobileQuotaSummary {
  hasData: boolean
  maxPct: number
  tone: '' | 'warn' | 'danger'
  worstProviderLabel: string
  providerCount: number
}

// Summarizes visible, fresh subscription quota windows across all providers
// so the mobile Agents Home header can surface an unobtrusive 1-tap quota pill
// and escalate tinting once any active 5h/daily/weekly/monthly window hits >= 80%.
export function summarizeMobileQuota(
  items: readonly SubscriptionItem[],
  nowSec: number = Date.now() / 1000,
): MobileQuotaSummary {
  const providers = new Set<string>()
  let hasData = false
  let maxPct = 0
  let worstProvider = ''

  const considerWindow = (w: SubQuotaWindow | undefined, provider: string, stale: boolean) => {
    if (!w) return
    const st = subscriptionWindowState(w, nowSec, stale)
    if (st.expired || st.tone === 'stale') return
    const pct = Math.round(st.usedPct)
    providers.add(provider)
    if (!hasData || pct > maxPct) {
      hasData = true
      maxPct = pct
      worstProvider = provider
    }
  }

  for (const item of items) {
    if (item.hidden || !item.quota?.known) continue
    const stale = isSubscriptionStale(item.updated_at, nowSec)
    if (stale) continue
    const q = item.quota
    considerWindow(q.five_hour, item.provider, false)
    considerWindow(q.daily, item.provider, false)
    considerWindow(q.weekly, item.provider, false)
    considerWindow(q.monthly, item.provider, false)
    if (q.groups) {
      for (const g of q.groups) {
        considerWindow(g.five_hour, item.provider, false)
        considerWindow(g.weekly, item.provider, false)
      }
    }
  }

  const tone: '' | 'warn' | 'danger' = !hasData
    ? ''
    : maxPct >= 95
      ? 'danger'
      : maxPct >= 80
        ? 'warn'
        : ''

  return {
    hasData,
    maxPct,
    tone,
    worstProviderLabel: worstProvider ? providerDisplayName(worstProvider) : '',
    providerCount: providers.size,
  }
}

export function MobileQuotaTriggerButton({
  active,
  onOpen,
  buttonRef,
}: {
  active: boolean
  onOpen: () => void
  buttonRef?: RefObject<HTMLButtonElement | null>
}) {
  const subs = useCachedSubscriptions(active)
  const summary = useMemo(() => summarizeMobileQuota(subs), [subs])

  const ariaLabel = summary.hasData
    ? t('mobileWb.quotaBtnAriaPct', { n: summary.maxPct })
    : t('mobileWb.quotaBtnAria')
  const title = summary.hasData
    ? t('mobileWb.quotaBtnTitlePct', { provider: summary.worstProviderLabel, n: summary.maxPct })
    : t('mobileWb.quotaBtnTitle')

  const cls =
    'icon-btn mwb-home-quota-btn' +
    (summary.hasData ? ' has-pct' : '') +
    (summary.tone ? ' is-' + summary.tone : '')

  return (
    <button
      ref={buttonRef}
      type="button"
      className={cls}
      onClick={onOpen}
      aria-label={ariaLabel}
      title={title}
      data-quota-tone={summary.tone || 'normal'}
    >
      <span className="mwb-home-quota-pill">
        {summary.tone ? (
          <TriangleAlert size={13} strokeWidth={2} aria-hidden="true" />
        ) : (
          <Gauge size={summary.hasData ? 14 : 17} strokeWidth={1.85} aria-hidden="true" />
        )}
        {summary.hasData && <span className="mwb-home-quota-pct tnum">{summary.maxPct}%</span>}
      </span>
    </button>
  )
}

type SubscriptionsMod = typeof import('../pages/Subscriptions')
let cachedSubsMod: SubscriptionsMod | null = null
let loadingSubsMod: Promise<SubscriptionsMod> | null = null

function loadSubscriptionsMod(): Promise<SubscriptionsMod> {
  if (cachedSubsMod) return Promise.resolve(cachedSubsMod)
  loadingSubsMod ??= import('../pages/Subscriptions').then(
    (m) => {
      cachedSubsMod = m
      return m
    },
    (err) => {
      loadingSubsMod = null
      throw err
    },
  )
  return loadingSubsMod
}

export function MobileQuotaSheet({
  onClose,
  onOpenSettingsSubscriptions,
  returnFocus,
}: {
  onClose: () => void
  onOpenSettingsSubscriptions: () => void
  returnFocus?: () => HTMLElement | null
}) {
  const [mod, setMod] = useState<SubscriptionsMod | null>(cachedSubsMod)
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    if (mod) return
    let live = true
    loadSubscriptionsMod().then(
      (m) => {
        if (live) setMod(() => m)
      },
      () => {
        if (live) setFailed(true)
      },
    )
    return () => {
      live = false
    }
  }, [mod])

  const SubscriptionsSection = mod?.SubscriptionsSection

  return (
    <Dialog
      sheet
      title={t('subs.title')}
      hideTitle
      onClose={onClose}
      className="dlg mwb-quota-sheet"
      returnFocus={returnFocus}
    >
      <DialogHead icon={<Gauge size={16} />} title={t('subs.title')} onClose={onClose} />
      <div className="dlg-body mwb-quota-sheet-body">
        {SubscriptionsSection ? (
          <SubscriptionsSection heading={false} />
        ) : failed ? (
          <p className="hint">{t('app.partFailed')}</p>
        ) : (
          <p className="loading">{t('common.loading')}</p>
        )}
      </div>
      <div className="mwb-quota-sheet-foot">
        <button
          type="button"
          className="mwb-quota-settings-btn"
          onClick={onOpenSettingsSubscriptions}
        >
          <span>{t('mobileWb.openFullSubscriptions')}</span>
          <ChevronRight size={15} aria-hidden="true" />
        </button>
      </div>
    </Dialog>
  )
}
