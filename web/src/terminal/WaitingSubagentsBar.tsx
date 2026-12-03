import { useEffect, useState } from 'react'
import { Bell, ChevronUp, Columns2 } from 'lucide-react'
import { getLang, t } from '../i18n'
import { subagentWaitingBannerText, subagentWaitingSummaryText, waitKindLabel } from './askText'
import type { WaitingChildCandidate } from './waitingSubagents'

export interface WaitingSubagentsBarProps {
  items: readonly WaitingChildCandidate[]
  canSplit: boolean
  onSplit?: (key: string) => void
  open?: boolean
  onOpenChange?: (open: boolean) => void
}

// In-page banner shown directly above a parent conversation's composer when
// one or more confirmed herdr child panes are waiting for the user.
// - Single waiting sub-agent: inline bar with "Open" and (on tablet/desktop) "Split view".
// - Multiple waiting sub-agents: merged collapsible summary ("2 sub-agents waiting for you: A, B")
//   that expands upward to list each waiting sub-agent with its wait-kind badge and actions.
// - Copy comes strictly from the shared askTextData.json table via askText.ts.
// - Shown immediately regardless of notification settings' subagent push delay.
export function WaitingSubagentsBar({ items, canSplit, onSplit, open: openProp, onOpenChange }: WaitingSubagentsBarProps) {
  const [localOpen, setLocalOpen] = useState(false)
  const many = items.length > 1
  const controlled = openProp !== undefined
  const open = controlled ? openProp : localOpen
  const setOpen = (next: boolean) => {
    if (!controlled) setLocalOpen(next)
    onOpenChange?.(next)
  }

  useEffect(() => {
    if (!many) setOpen(false)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [many])

  if (items.length === 0) return null

  const lang = getLang()
  const showSplit = canSplit && !!onSplit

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
          <div className="convo-subwait-acts">
            <button type="button" className="convo-subwait-btn is-primary" onClick={item.onPick}>
              {t('push.inpageOpen')}
            </button>
            {showSplit && (
              <button
                type="button"
                className="convo-subwait-btn"
                onClick={() => onSplit(item.key)}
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
                {showSplit && (
                  <button
                    type="button"
                    className="convo-subwait-btn"
                    onClick={() => onSplit(item.key)}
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
