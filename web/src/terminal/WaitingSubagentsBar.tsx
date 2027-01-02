import { useEffect, useState } from 'react'
import { Bell, ChevronDown, ChevronUp, Columns2, Loader2 } from 'lucide-react'
import { getLang, t } from '../i18n'
import { subagentWaitingBannerText, subagentWaitingSummaryText, waitKindLabel } from './askText'
import type { WaitingChildCandidate, WaitingSubagentItem } from './waitingSubagents'

export interface WaitingSubagentsBarProps {
  items: readonly WaitingChildCandidate[]
  canSplit: boolean
  onSplit?: (key: string) => void
  open?: boolean
  onOpenChange?: (open: boolean) => void
  runningItems?: readonly WaitingSubagentItem[]
  onSplitItem?: (item: WaitingSubagentItem) => void
  suppressedByOverlay?: boolean
}

// In-page banner shown directly above a parent conversation's composer when
// one or more confirmed herdr child panes are waiting for the user, or a
// compact floating pill when only running subagents are active.
// - Priority rule: waiting/blocked subagents always take precedence over the
//   running pill (with an optional "+ N running" badge when running items also exist).
// - Single waiting subagent: inline bar with "Open" and (on tablet/desktop) "Split view".
// - Multiple waiting subagents: merged collapsible summary that expands upward to
//   list each waiting subagent with its wait-kind badge and actions.
// - Running-only mode (items.length === 0 && runningItems.length > 0 && !suppressedByOverlay):
//   compact centered floating pill (.convo-subwait.is-running-pill) that expands
//   .convo-subwait-fold to list running subagents with focus & optional split actions.
// - Copy comes strictly from the shared askTextData.json table via askText.ts.
// - Shown immediately regardless of notification settings' subagent push delay.
export function WaitingSubagentsBar({
  items,
  canSplit,
  onSplit,
  open: openProp,
  onOpenChange,
  runningItems,
  onSplitItem,
  suppressedByOverlay = false,
}: WaitingSubagentsBarProps) {
  const [localOpen, setLocalOpen] = useState(false)
  const runningList = runningItems ?? []
  const runningMode = items.length === 0 && runningList.length > 0 && !suppressedByOverlay
  const canExpand = items.length > 1 || runningMode
  const controlled = openProp !== undefined
  const open = controlled ? openProp : localOpen
  const setOpen = (next: boolean) => {
    if (!controlled) setLocalOpen(next)
    onOpenChange?.(next)
  }

  useEffect(() => {
    if (!canExpand) setOpen(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canExpand])

  const lang = getLang()
  const showSplit = canSplit && !!onSplit
  const handleSplit = (item: WaitingSubagentItem) => {
    if (onSplitItem) onSplitItem(item)
    else onSplit?.(item.key)
  }
  const showSplitItem = canSplit && (!!onSplitItem || !!onSplit)

  if (items.length === 0) {
    if (!runningMode) return null
    const pillLabel = t('subwait.runningCount', { n: runningList.length })
    return (
      <div
        className={'convo-subwait is-running-pill' + (open ? ' is-open' : '')}
        role="region"
        aria-label={t('subwait.runningRegion')}
      >
        <button
          type="button"
          className="convo-subwait-head is-running-pill-head"
          aria-expanded={open}
          aria-label={t('subwait.runningToggle')}
          onClick={() => setOpen(!open)}
        >
          <span className="convo-subwait-ic" aria-hidden="true">
            <Loader2 size={14} className="convo-subwait-spin" />
          </span>
          <span className="convo-subwait-sum" role="status">
            {pillLabel}
          </span>
          <ChevronDown size={14} className="convo-subwait-chev" aria-hidden="true" />
        </button>
        <div className={'convo-subwait-fold' + (open ? ' is-open' : '')} inert={!open}>
          <div className="convo-subwait-list">
            {runningList.map((item) => (
              <div key={item.key} className="convo-subwait-row">
                <div className="convo-subwait-row-info">
                  <span className="convo-subwait-row-title" title={item.title}>
                    {item.role && item.role !== item.title ? `${item.role} · ${item.title}` : item.title}
                  </span>
                  <span className="convo-subwait-row-kind">{item.detail || t('subwait.statusWorking')}</span>
                </div>
                <div className="convo-subwait-acts">
                  <button type="button" className="convo-subwait-btn is-primary" onClick={item.onPick}>
                    {t('push.inpageOpen')}
                  </button>
                  {showSplitItem && (
                    <button
                      type="button"
                      className="convo-subwait-btn"
                      onClick={() => handleSplit(item)}
                    >
                      <Columns2 size={14} aria-hidden="true" />
                      <span>{t('subwait.openSplit')}</span>
                    </button>
                  )}
                </div>
              </div>
            ))}
          </div>
        </div>
      </div>
    )
  }

  const runningBadge =
    runningList.length > 0 ? (
      <span className="convo-subwait-running-badge">{t('subwait.runningBadge', { n: runningList.length })}</span>
    ) : null

  if (items.length === 1) {
    const item = items[0]
    const text = subagentWaitingBannerText(item.title, item.waitKind, lang)
    return (
      <div className="convo-subwait" role="region" aria-label={t('convo.subwait.region')}>
        <div className="convo-subwait-single">
          <span className="convo-subwait-ic" aria-hidden="true">
            <Bell size={15} strokeWidth={1.9} />
          </span>
          <span className="convo-subwait-text" role="status">
            {text}
          </span>
          {runningBadge}
          <div className="convo-subwait-acts">
            <button type="button" className="convo-subwait-btn is-primary" onClick={item.onPick}>
              {t('push.inpageOpen')}
            </button>
            {(showSplit || showSplitItem) && (
              <button
                type="button"
                className="convo-subwait-btn"
                onClick={() => handleSplit(item)}
              >
                <Columns2 size={14} aria-hidden="true" />
                <span>{t('convo.split.withSub')}</span>
              </button>
            )}
          </div>
        </div>
      </div>
    )
  }

  const summary = subagentWaitingSummaryText(
    items.map((x) => x.title),
    lang,
  )

  return (
    <div className={'convo-subwait is-multi' + (open ? ' is-open' : '')} role="region" aria-label={t('convo.subwait.region')}>
      <button
        type="button"
        className="convo-subwait-head"
        aria-expanded={open}
        aria-label={t('convo.subwait.toggle')}
        onClick={() => setOpen(!open)}
      >
        <span className="convo-subwait-ic" aria-hidden="true">
          <Bell size={15} strokeWidth={1.9} />
        </span>
        <span className="convo-subwait-sum" role="status" title={summary}>
          {summary}
        </span>
        {runningBadge}
        <ChevronUp size={16} className="convo-subwait-chev" aria-hidden="true" />
      </button>
      <div className={'convo-subwait-fold' + (open ? ' is-open' : '')} inert={!open}>
        <div className="convo-subwait-list">
          {items.map((item) => (
            <div key={item.key} className="convo-subwait-row">
              <div className="convo-subwait-row-info">
                <span className="convo-subwait-row-title" title={item.title}>
                  {item.title}
                </span>
                <span className="convo-subwait-row-kind">{waitKindLabel(item.waitKind, lang)}</span>
              </div>
              <div className="convo-subwait-acts">
                <button type="button" className="convo-subwait-btn is-primary" onClick={item.onPick}>
                  {t('push.inpageOpen')}
                </button>
                {(showSplit || showSplitItem) && (
                  <button
                    type="button"
                    className="convo-subwait-btn"
                    onClick={() => handleSplit(item)}
                  >
                    <Columns2 size={14} aria-hidden="true" />
                    <span>{t('convo.split.withSub')}</span>
                  </button>
                )}
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}
