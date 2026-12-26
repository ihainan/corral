import { Check, CheckCheck, ChevronDown, ChevronRight, Clock, GitBranch, Inbox, Pause, Play, Sparkles } from 'lucide-react'
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { t } from '../i18n'
import { AgentIcon } from './agentIcons'
import {
  SHIFT_GUARD_MS,
  createShiftGuardState,
  recordRowPositions,
  shouldBlockShiftedClick,
  type GitLandedBadge,
  type InboxCard,
  type InboxProjection,
  type ShiftGuardRowSnapshot,
  type ShiftGuardState,
} from './inboxPolicy'

export interface FocusInboxViewProps {
  projection: InboxProjection
  activeKey: string | null
  busyKeys?: ReadonlySet<string>
  markingAllOutcomes?: boolean
  onSelectCard: (card: InboxCard) => void
  onArchiveOutcome: (card: InboxCard) => void
  onMarkAllOutcomesRead: () => void
  onSnooze: (card: InboxCard) => void
  onUnsnooze: (card: InboxCard) => void
}

function formatShortDir(cwd: string): string {
  const s = (cwd || '').trim().replace(/\/+$/, '')
  if (!s || s === '~' || s === '/') return s || ''
  const parts = s.split('/').filter(Boolean)
  if (parts.length <= 2) return s
  return `${parts[parts.length - 2]}/${parts[parts.length - 1]}`
}

function formatSnoozeTime(ms: number): string {
  if (!ms || ms <= 0) return ''
  const d = new Date(ms)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

function renderGitLandedLabel(badge: GitLandedBadge): string {
  if (badge.kind === 'dirty') {
    return badge.count > 0 ? t('gitLanded.dirty', { n: badge.count }) : t('gitLanded.dirtyNoCount')
  }
  if (badge.kind === 'ahead') {
    return t('gitLanded.ahead', { base: badge.baseBranch, n: badge.count })
  }
  return t('gitLanded.landed', { base: badge.baseBranch })
}

export const FocusInboxView = memo(function FocusInboxView({
  projection,
  activeKey,
  busyKeys,
  markingAllOutcomes = false,
  onSelectCard,
  onArchiveOutcome,
  onMarkAllOutcomesRead,
  onSnooze,
  onUnsnooze,
}: FocusInboxViewProps) {
  const [shelfOpen, setShelfOpen] = useState(false)
  const listRef = useRef<HTMLDivElement>(null)
  const shiftGuardRef = useRef<ShiftGuardState>(createShiftGuardState())
  const voluntaryMutationRef = useRef(false)
  const cardElsRef = useRef<Map<string, HTMLElement>>(new Map())

  const runningTotal = projection.runningActive.length + projection.runningSnoozed.length
  const snoozedTotal = projection.runningSnoozed.length

  // Snapshot vertical index AND rendered top offset across BOTH 'ask' and
  // 'outcome' rows so any non-voluntary displacement arms a 500ms ShiftGuard
  // on every shifted card and its inline "办结收起" button.
  const trackedSnapshots = useMemo((): ShiftGuardRowSnapshot[] => {
    const out: ShiftGuardRowSnapshot[] = []
    let idx = 0
    for (const c of projection.asks) {
      out.push({ key: c.key, index: idx++, section: 'ask' })
    }
    for (const c of projection.outcomes) {
      out.push({ key: c.key, index: idx++, section: 'outcome' })
    }
    return out
  }, [projection.asks, projection.outcomes])

  useLayoutEffect(() => {
    const nowMs = Date.now()
    const measured: ShiftGuardRowSnapshot[] = trackedSnapshots.map((row) => {
      const el = cardElsRef.current.get(row.key)
      return el ? { ...row, top: Math.round(el.getBoundingClientRect().top) } : row
    })
    const voluntary = voluntaryMutationRef.current
    voluntaryMutationRef.current = false
    shiftGuardRef.current = recordRowPositions(shiftGuardRef.current, measured, nowMs, {
      voluntary,
      guardMs: SHIFT_GUARD_MS,
    })
  }, [trackedSnapshots])

  useEffect(() => {
    return () => {
      cardElsRef.current.clear()
    }
  }, [])

  const bindCardEl = useCallback((key: string, el: HTMLElement | null) => {
    if (el) cardElsRef.current.set(key, el)
    else cardElsRef.current.delete(key)
  }, [])

  const handleCardClick = useCallback(
    (card: InboxCard) => {
      if (shouldBlockShiftedClick(shiftGuardRef.current, card.key, Date.now())) {
        return
      }
      voluntaryMutationRef.current = true
      onSelectCard(card)
    },
    [onSelectCard],
  )

  const handleArchiveClick = useCallback(
    (card: InboxCard, e: React.MouseEvent<HTMLButtonElement>) => {
      e.stopPropagation()
      if (shouldBlockShiftedClick(shiftGuardRef.current, card.key, Date.now())) {
        return
      }
      voluntaryMutationRef.current = true
      onArchiveOutcome(card)
    },
    [onArchiveOutcome],
  )

  const handleMarkAllClick = useCallback(() => {
    voluntaryMutationRef.current = true
    onMarkAllOutcomesRead()
  }, [onMarkAllOutcomesRead])

  const isEmpty = projection.asks.length === 0 && projection.outcomes.length === 0

  return (
    <div className="wb-inbox" ref={listRef} data-testid="focus-inbox">
      {runningTotal > 0 && (
        <div className="wb-inbox-shelf">
          <button
            type="button"
            className="wb-inbox-shelf-toggle"
            aria-expanded={shelfOpen}
            onClick={() => setShelfOpen((v) => !v)}
          >
            {shelfOpen ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
            <span className="wb-inbox-shelf-dot" aria-hidden="true" />
            <span className="wb-inbox-shelf-text">
              {snoozedTotal > 0
                ? t('inbox.runningShelf', { n: runningTotal, m: snoozedTotal })
                : t('inbox.runningShelfNoneSnoozed', { n: runningTotal })}
            </span>
          </button>
          {shelfOpen && (
            <div className="wb-inbox-shelf-list" role="list">
              {[...projection.runningActive, ...projection.runningSnoozed].map((card) => {
                const busy = !!busyKeys?.has(card.key)
                const dirShort = formatShortDir(card.cwd)
                return (
                  <div key={card.key} className={'wb-inbox-shelf-row' + (card.isSnoozed ? ' is-snoozed' : '')} role="listitem">
                    <button
                      type="button"
                      className="wb-inbox-shelf-main"
                      onClick={() => {
                        voluntaryMutationRef.current = true
                        onSelectCard(card)
                      }}
                    >
                      <AgentIcon program={card.program} size={14} bare />
                      <span className="wb-inbox-shelf-name">{card.title}</span>
                      <span className="wb-inbox-shelf-meta">
                        {card.hostName}
                        {dirShort ? ` · ${dirShort}` : ''}
                      </span>
                    </button>
                    {card.isSnoozed ? (
                      <button
                        type="button"
                        className="wb-inbox-mini-btn"
                        disabled={busy}
                        title={t('inbox.snoozedUntil', { time: formatSnoozeTime(card.snoozedUntil) })}
                        onClick={() => {
                          voluntaryMutationRef.current = true
                          onUnsnooze(card)
                        }}
                      >
                        <Play size={12} aria-hidden="true" />
                        <span>{t('inbox.unsnooze')}</span>
                      </button>
                    ) : (
                      card.canSnooze && (
                        <button
                          type="button"
                          className="wb-inbox-mini-btn"
                          disabled={busy}
                          onClick={() => {
                            voluntaryMutationRef.current = true
                            onSnooze(card)
                          }}
                        >
                          <Pause size={12} aria-hidden="true" />
                          <span>{t('inbox.snooze2h')}</span>
                        </button>
                      )
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}

      <div className="wb-inbox-scroll">
        {isEmpty ? (
          <div className="wb-inbox-empty">
            <Inbox size={24} strokeWidth={1.5} aria-hidden="true" className="wb-inbox-empty-ico" />
            <div className="wb-inbox-empty-title">{t('inbox.emptyTitle')}</div>
            <p className="wb-inbox-empty-body">{t('inbox.emptyBody')}</p>
          </div>
        ) : (
          <>
            {projection.asks.length > 0 && (
              <section className="wb-inbox-sec" aria-label={t('inbox.section.asks', { n: projection.asks.length })}>
                <header className="wb-inbox-sec-head">
                  <span className="wb-inbox-sec-title is-ask">
                    {t('inbox.section.asks', { n: projection.asks.length })}
                  </span>
                </header>
                <div className="wb-inbox-cards" role="list">
                  {projection.asks.map((card) => {
                    const isSelected =
                      activeKey === card.key ||
                      (!!card.aggregatedChild && activeKey === card.aggregatedChild.key)
                    const dirShort = formatShortDir(card.cwd)
                    return (
                      <div
                        key={card.key}
                        ref={(el) => bindCardEl(card.key, el)}
                        role="listitem"
                        className={'wb-inbox-card is-ask' + (isSelected ? ' is-selected' : '')}
                        aria-current={isSelected ? 'true' : undefined}
                      >
                        <button
                          type="button"
                          className="wb-inbox-card-main"
                          onClick={() => handleCardClick(card)}
                        >
                          <span className="wb-inbox-card-top">
                            <span className="wb-inbox-card-ico">
                              <AgentIcon program={card.program} size={15} bare />
                            </span>
                            <span className="wb-inbox-card-title">{card.title}</span>
                          </span>
                          <span className="wb-inbox-card-loc">
                            <span>{card.hostName}</span>
                            {dirShort && (
                              <>
                                <span aria-hidden="true"> · </span>
                                <span className="wb-inbox-card-dir" title={card.cwd}>
                                  {dirShort}
                                </span>
                              </>
                            )}
                            {card.sourceLabel && (
                              <>
                                <span aria-hidden="true"> · </span>
                                <span className="wb-inbox-card-src">{card.sourceLabel}</span>
                              </>
                            )}
                          </span>
                          {card.aggregatedChild && (
                            <span className="wb-inbox-child-pill">
                              <Sparkles size={12} aria-hidden="true" />
                              <span>
                                {card.aggregatedChild.count > 1
                                  ? t('inbox.childAskCount', { n: card.aggregatedChild.count })
                                  : t('inbox.childAskBadge', { title: card.aggregatedChild.title })}
                              </span>
                            </span>
                          )}
                          {card.askSummary && <span className="wb-inbox-card-summary">{card.askSummary}</span>}
                        </button>
                      </div>
                    )
                  })}
                </div>
              </section>
            )}

            <section className="wb-inbox-sec" aria-label={t('inbox.section.outcomes', { n: projection.outcomes.length })}>
              <header className="wb-inbox-sec-head">
                <span className="wb-inbox-sec-title">
                  {t('inbox.section.outcomes', { n: projection.outcomes.length })}
                </span>
                <button
                  type="button"
                  className="wb-inbox-head-act"
                  disabled={projection.outcomes.length === 0 || markingAllOutcomes}
                  onClick={handleMarkAllClick}
                >
                  <CheckCheck size={13} aria-hidden="true" />
                  <span>{t('inbox.markAllOutcomesRead')}</span>
                </button>
              </header>
              {projection.outcomes.length > 0 && (
                <div className="wb-inbox-cards" role="list">
                  {projection.outcomes.map((card) => {
                    const isSelected = activeKey === card.key
                    const busy = !!busyKeys?.has(card.key)
                    const dirShort = formatShortDir(card.cwd)
                    return (
                      <div
                        key={card.key}
                        ref={(el) => bindCardEl(card.key, el)}
                        role="listitem"
                        className={'wb-inbox-card is-outcome' + (isSelected ? ' is-selected' : '')}
                        aria-current={isSelected ? 'true' : undefined}
                      >
                        <div className="wb-inbox-card-row">
                          <button
                            type="button"
                            className="wb-inbox-card-main"
                            onClick={() => handleCardClick(card)}
                          >
                            <span className="wb-inbox-card-top">
                              <span className="wb-inbox-card-ico">
                                <AgentIcon program={card.program} size={15} bare />
                              </span>
                              <span className="wb-inbox-card-title">{card.title}</span>
                            </span>
                            <span className="wb-inbox-card-loc">
                              <span>{card.hostName}</span>
                              {dirShort && (
                                <>
                                  <span aria-hidden="true"> · </span>
                                  <span className="wb-inbox-card-dir" title={card.cwd}>
                                    {dirShort}
                                  </span>
                                </>
                              )}
                              {card.sourceLabel && (
                                <>
                                  <span aria-hidden="true"> · </span>
                                  <span className="wb-inbox-card-src">{card.sourceLabel}</span>
                                </>
                              )}
                            </span>
                            <span className="wb-inbox-card-foot">
                              {card.gitLandedBadge && (
                                <span className={'wb-inbox-git-pill is-' + card.gitLandedBadge.tone}>
                                  <GitBranch size={11} aria-hidden="true" />
                                  <span>{renderGitLandedLabel(card.gitLandedBadge)}</span>
                                </span>
                              )}
                              {card.turnStats && (card.turnStats.added || card.turnStats.removed) ? (
                                <span className="wb-inbox-diff-pill">
                                  +{card.turnStats.added ?? 0} / -{card.turnStats.removed ?? 0}
                                </span>
                              ) : null}
                              {card.since ? (
                                <span className="wb-inbox-time">
                                  <Clock size={11} aria-hidden="true" />
                                  <span>{formatSnoozeTime(card.since)}</span>
                                </span>
                              ) : null}
                            </span>
                          </button>
                          <button
                            type="button"
                            className="wb-inbox-archive-btn"
                            disabled={busy}
                            onClick={(e) => handleArchiveClick(card, e)}
                          >
                            <Check size={12} aria-hidden="true" />
                            <span>{t('inbox.markOutcomeDone')}</span>
                          </button>
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </section>
          </>
        )}
      </div>
    </div>
  )
})
