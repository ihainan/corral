import { Check, CheckCheck, ChevronDown, ChevronRight, GitBranch, GitFork, Inbox, MoreHorizontal, Pause, Play, Sparkles } from 'lucide-react'
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Menu, MenuLayer, type MenuItem } from '../components/ui'
import { t, type I18nKey } from '../i18n'
import { AgentIcon } from './agentIcons'
import { extractCleanTaskFromWhere, formatTreeShortAgo } from './hostTreePolicy'
import {
  formatInboxAskSummary,
  type GitLandedBadge,
  type InboxCard,
  type InboxProjection,
} from './inboxPolicy'
import {
  SHIFT_GUARD_MS,
  createShiftGuardState,
  recordRowPositions,
  shouldBlockShiftedClick,
  type ShiftGuardRowSnapshot,
  type ShiftGuardState,
} from './inboxViewLogic'

export interface FocusInboxViewProps {
  projection: InboxProjection
  activeKey: string | null
  singleHostMode?: boolean
  busyKeys?: ReadonlySet<string>
  markingAllOutcomes?: boolean
  menuOf?: (key: string) => (MenuItem | null)[]
  onSelectCard: (card: InboxCard, targetKey?: string) => void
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
  singleHostMode = false,
  busyKeys,
  markingAllOutcomes = false,
  menuOf,
  onSelectCard,
  onArchiveOutcome,
  onMarkAllOutcomesRead,
  onSnooze,
  onUnsnooze,
}: FocusInboxViewProps) {
  const [shelfOpen, setShelfOpen] = useState(false)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [ctxMenu, setCtxMenu] = useState<{ key: string; title: string; anchor: DOMRect; el: HTMLElement | null } | null>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const shiftGuardRef = useRef<ShiftGuardState>(createShiftGuardState())
  const voluntaryMutationRef = useRef(false)
  const cardElsRef = useRef<Map<string, HTMLElement>>(new Map())

  useEffect(() => {
    const id = setInterval(() => setNowMs(Date.now()), 30000)
    return () => clearInterval(id)
  }, [])

  const openCardContextMenu = useCallback(
    (card: InboxCard, e: React.MouseEvent<HTMLElement>) => {
      if (!menuOf || e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
      const items = menuOf(card.key).filter(Boolean) as MenuItem[]
      if (!items.length) return
      e.preventDefault()
      setCtxMenu({
        key: card.key,
        title: card.title,
        anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
        el: e.currentTarget,
      })
    },
    [menuOf],
  )

  const translateKey = useCallback((key: string) => t(key as I18nKey), [])

  const runningTotal = projection.runningActive.length + projection.runningSnoozed.length
  const snoozedTotal = projection.runningSnoozed.length

  // Snapshot vertical index AND rendered top offset across BOTH 'ask' and
  // 'outcome' rows so any non-voluntary displacement arms a 500ms ShiftGuard
  // on every shifted card and its inline archive button.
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
    (card: InboxCard, targetKey?: string) => {
      if (shouldBlockShiftedClick(shiftGuardRef.current, card.key, Date.now())) {
        return
      }
      voluntaryMutationRef.current = true
      onSelectCard(card, targetKey)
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

  const renderCardMenu = useCallback(
    (card: InboxCard) => {
      if (!menuOf) return null
      const items = menuOf(card.key).filter(Boolean) as MenuItem[]
      if (!items.length) return null
      return (
        <span className="wb-inbox-card-menu" onClick={(e) => e.stopPropagation()}>
          <Menu
            label={t('common.more')}
            heading={card.title}
            items={() => menuOf(card.key)}
            button={(open, toggle) => (
              <button
                type="button"
                className="wb-inbox-menu-btn"
                aria-label={t('common.more')}
                aria-expanded={open}
                aria-haspopup="menu"
                onClick={toggle}
              >
                <MoreHorizontal size={14} aria-hidden="true" />
              </button>
            )}
          />
        </span>
      )
    },
    [menuOf],
  )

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
            {shelfOpen ? <ChevronDown size={13} aria-hidden="true" /> : <ChevronRight size={13} aria-hidden="true" />}
            <span className="wb-inbox-shelf-dot" aria-hidden="true" />
            <span className="wb-inbox-shelf-text">
              {snoozedTotal > 0
                ? t(runningTotal === 1 ? 'inbox.runningShelfOne' : 'inbox.runningShelf', { n: runningTotal, m: snoozedTotal })
                : t(runningTotal === 1 ? 'inbox.runningShelfNoneSnoozedOne' : 'inbox.runningShelfNoneSnoozed', { n: runningTotal })}
            </span>
          </button>
          {shelfOpen && (
            <div className="wb-inbox-shelf-list" role="list">
              {[...projection.runningActive, ...projection.runningSnoozed].map((card) => {
                const busy = !!busyKeys?.has(card.key)
                const dirShort = formatShortDir(card.cwd)
                const isSelected = activeKey === card.key
                return (
                  <div
                    key={card.key}
                    className={'wb-inbox-shelf-row' + (card.isSnoozed ? ' is-snoozed' : '') + (isSelected ? ' is-selected' : '')}
                    role="listitem"
                    onContextMenu={(e) => openCardContextMenu(card, e)}
                  >
                    <button
                      type="button"
                      className="wb-inbox-shelf-main"
                      onClick={() => {
                        voluntaryMutationRef.current = true
                        onSelectCard(card)
                      }}
                    >
                      <AgentIcon program={card.program} size={14} bare />
                      <span className="wb-inbox-shelf-body">
                        <span className="wb-inbox-shelf-name">{card.title}</span>
                        {(singleHostMode ? dirShort : card.hostName || dirShort) && (
                          <span className="wb-inbox-shelf-meta">
                            {singleHostMode
                              ? dirShort
                              : [card.hostName, dirShort].filter(Boolean).join(' · ')}
                          </span>
                        )}
                      </span>
                    </button>
                    <span className="wb-inbox-shelf-trail">
                      {card.since ? (
                        <span className="wb-inbox-trail-time">{formatTreeShortAgo(card.since, nowMs)}</span>
                      ) : null}
                      {card.isSnoozed ? (
                        <button
                          type="button"
                          className="wb-inbox-mini-btn"
                          disabled={busy}
                          aria-label={t('inbox.unsnooze')}
                          title={t('inbox.snoozedUntil', { time: formatSnoozeTime(card.snoozedUntil) })}
                          onClick={() => {
                            voluntaryMutationRef.current = true
                            onUnsnooze(card)
                          }}
                        >
                          <Play size={12} aria-hidden="true" />
                          <span className="sr-only">{t('inbox.unsnooze')}</span>
                        </button>
                      ) : (
                        card.canSnooze && (
                          <button
                            type="button"
                            className="wb-inbox-mini-btn"
                            disabled={busy}
                            aria-label={t('inbox.snooze2h')}
                            title={t('inbox.snooze2h')}
                            onClick={() => {
                              voluntaryMutationRef.current = true
                              onSnooze(card)
                            }}
                          >
                            <Pause size={12} aria-hidden="true" />
                            <span className="sr-only">{t('inbox.snooze2h')}</span>
                          </button>
                        )
                      )}
                      {renderCardMenu(card)}
                    </span>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}

      <div className="wb-inbox-scroll">
        {isEmpty ? (
          runningTotal > 0 ? (
            <div className="wb-inbox-empty is-with-running">
              <span className="wb-inbox-empty-quiet">{t('inbox.emptyWithRunning')}</span>
            </div>
          ) : (
            <div className="wb-inbox-empty">
              <Inbox size={22} strokeWidth={1.5} aria-hidden="true" className="wb-inbox-empty-ico" />
              <div className="wb-inbox-empty-title">{t('inbox.emptyTitle')}</div>
              <p className="wb-inbox-empty-body">{t('inbox.emptyBody')}</p>
            </div>
          )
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
                      (!!card.aggregatedChild && activeKey === card.aggregatedChild.key) ||
                      !!card.askTargets?.some((tgt) => tgt.key === activeKey)
                    const dirShort = formatShortDir(card.cwd)
                    const cleanWhere = extractCleanTaskFromWhere(card.where, card.cwd, card.title, card.program, card.hostName)
                    const formattedAskSummary = formatInboxAskSummary(card.askSummary, translateKey)
                    const primaryTargetKey = card.askTargets?.[0]?.key ?? card.key
                    const multiTargets = card.askTargets && card.askTargets.length > 1 ? card.askTargets : null
                    const showHost = !singleHostMode && !!card.hostName
                    const askCardMenu = renderCardMenu(card)
                    return (
                      <div
                        key={card.key}
                        ref={(el) => bindCardEl(card.key, el)}
                        role="listitem"
                        className={'wb-inbox-card is-ask' + (isSelected ? ' is-selected' : '')}
                        aria-current={isSelected ? 'true' : undefined}
                        onContextMenu={(e) => openCardContextMenu(card, e)}
                      >
                        <div className="wb-inbox-card-row">
                        <button
                          type="button"
                          className="wb-inbox-card-main"
                          onClick={() => handleCardClick(card, primaryTargetKey)}
                        >
                          <span className="wb-inbox-card-top">
                            <span className="wb-inbox-dot is-ask" aria-hidden="true" />
                            <span className="wb-inbox-card-ico">
                              <AgentIcon program={card.program} size={14} bare />
                            </span>
                            <span className="wb-inbox-card-title">{card.title}</span>
                            {card.since ? (
                              <span className="wb-inbox-card-time">{formatTreeShortAgo(card.since, nowMs)}</span>
                            ) : null}
                          </span>
                          {cleanWhere && cleanWhere !== formattedAskSummary && (
                            <span className="wb-inbox-card-where" title={cleanWhere}>
                              {cleanWhere}
                            </span>
                          )}
                          {(showHost || dirShort || card.worktreeInfo?.isLinked) && (
                            <span className="wb-inbox-card-loc">
                              {showHost && <span>{card.hostName}</span>}
                              {dirShort && (
                                <>
                                  {showHost && <span aria-hidden="true"> · </span>}
                                  <span className="wb-inbox-card-dir" title={card.cwd}>
                                    {dirShort}
                                  </span>
                                </>
                              )}
                              {card.worktreeInfo?.isLinked && (
                                <>
                                  {(showHost || dirShort) && <span aria-hidden="true"> · </span>}
                                  <span
                                    className="wb-inbox-card-wt"
                                    title={
                                      [
                                        card.worktreeInfo.branch ? t('tree.worktreeBranchTip', { branch: card.worktreeInfo.branch }) : '',
                                        card.worktreeInfo.mainDir ? t('tree.worktreeMainTip', { main: card.worktreeInfo.mainDir }) : '',
                                      ]
                                        .filter(Boolean)
                                        .join('\n') || card.cwd
                                    }
                                  >
                                    <GitFork size={11} aria-hidden="true" />
                                    {card.worktreeInfo.branch ? <span>{card.worktreeInfo.branch}</span> : null}
                                  </span>
                                </>
                              )}
                            </span>
                          )}
                          {card.aggregatedChild && !multiTargets && (
                            <span className="wb-inbox-child-pill">
                              <Sparkles size={11} aria-hidden="true" />
                              <span>
                                {card.aggregatedChild.count > 1
                                  ? t('inbox.childAskCount', { n: card.aggregatedChild.count })
                                  : t('inbox.childAskBadge', { title: card.aggregatedChild.title })}
                              </span>
                            </span>
                          )}
                          {formattedAskSummary && <span className="wb-inbox-card-summary">{formattedAskSummary}</span>}
                        </button>
                        {askCardMenu && <span className="wb-inbox-card-trail is-menu-only">{askCardMenu}</span>}
                        </div>
                        {multiTargets && (
                          <div
                            className="wb-inbox-ask-targets"
                            role="group"
                            aria-label={t('inbox.askTargetsGroup', { n: multiTargets.length })}
                          >
                            {multiTargets.map((tgt, idx) => {
                              const tgtSelected = activeKey === tgt.key
                              const roleLabel = tgt.role === 'parent' ? t('inbox.targetRoleParent') : tgt.title
                              const tgtSummary = formatInboxAskSummary(tgt.summary, translateKey)
                              const showSummary = !!tgtSummary && tgtSummary !== roleLabel && tgtSummary !== tgt.title
                              return (
                                <button
                                  key={tgt.key}
                                  type="button"
                                  className={'wb-inbox-ask-target' + (tgtSelected ? ' is-active' : '')}
                                  aria-current={tgtSelected ? 'true' : undefined}
                                  title={showSummary ? `${roleLabel} — ${tgtSummary}` : roleLabel}
                                  onClick={() => handleCardClick(card, tgt.key)}
                                >
                                  <span className="wb-inbox-ask-target-idx">{idx + 1}</span>
                                  <span className="wb-inbox-ask-target-role">{roleLabel}</span>
                                  {showSummary && (
                                    <span className="wb-inbox-ask-target-sum">{tgtSummary}</span>
                                  )}
                                </button>
                              )
                            })}
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              </section>
            )}

            {projection.outcomes.length > 0 && (
              <section className="wb-inbox-sec" aria-label={t('inbox.section.outcomes', { n: projection.outcomes.length })}>
                <header className="wb-inbox-sec-head">
                  <span className="wb-inbox-sec-title">
                    {t('inbox.section.outcomes', { n: projection.outcomes.length })}
                  </span>
                  <button
                    type="button"
                    className="wb-inbox-head-act"
                    title={t('inbox.markAllOutcomesRead')}
                    disabled={markingAllOutcomes}
                    onClick={handleMarkAllClick}
                  >
                    <CheckCheck size={12} aria-hidden="true" />
                    <span>{t('inbox.markAllOutcomesRead')}</span>
                  </button>
                </header>
                <div className="wb-inbox-cards" role="list">
                  {projection.outcomes.map((card) => {
                    const isSelected = activeKey === card.key
                    const busy = !!busyKeys?.has(card.key)
                    const dirShort = formatShortDir(card.cwd)
                    const cleanWhere = extractCleanTaskFromWhere(card.where, card.cwd, card.title, card.program, card.hostName)
                    const showHost = !singleHostMode && !!card.hostName
                    return (
                      <div
                        key={card.key}
                        ref={(el) => bindCardEl(card.key, el)}
                        role="listitem"
                        className={'wb-inbox-card is-outcome' + (isSelected ? ' is-selected' : '')}
                        aria-current={isSelected ? 'true' : undefined}
                        onContextMenu={(e) => openCardContextMenu(card, e)}
                      >
                        <div className="wb-inbox-card-row">
                          <button
                            type="button"
                            className="wb-inbox-card-main"
                            onClick={() => handleCardClick(card)}
                          >
                            <span className="wb-inbox-card-top">
                              <span className="wb-inbox-dot is-outcome" aria-hidden="true" />
                              <span className="wb-inbox-card-ico">
                                <AgentIcon program={card.program} size={14} bare />
                              </span>
                              <span className="wb-inbox-card-title">{card.title}</span>
                            </span>
                            {cleanWhere && (
                              <span className="wb-inbox-card-where" title={cleanWhere}>
                                {cleanWhere}
                              </span>
                            )}
                            {(showHost || dirShort || card.worktreeInfo?.isLinked) && (
                              <span className="wb-inbox-card-loc">
                                {showHost && <span>{card.hostName}</span>}
                                {dirShort && (
                                  <>
                                    {showHost && <span aria-hidden="true"> · </span>}
                                    <span className="wb-inbox-card-dir" title={card.cwd}>
                                      {dirShort}
                                    </span>
                                  </>
                                )}
                                {card.worktreeInfo?.isLinked && (
                                  <>
                                    {(showHost || dirShort) && <span aria-hidden="true"> · </span>}
                                    <span
                                      className="wb-inbox-card-wt"
                                      title={
                                        [
                                          card.worktreeInfo.branch ? t('tree.worktreeBranchTip', { branch: card.worktreeInfo.branch }) : '',
                                          card.worktreeInfo.mainDir ? t('tree.worktreeMainTip', { main: card.worktreeInfo.mainDir }) : '',
                                        ]
                                          .filter(Boolean)
                                          .join('\n') || card.cwd
                                      }
                                    >
                                      <GitFork size={11} aria-hidden="true" />
                                      {card.worktreeInfo.branch ? <span>{card.worktreeInfo.branch}</span> : null}
                                    </span>
                                  </>
                                )}
                              </span>
                            )}
                            {(card.gitLandedBadge || (card.turnStats && (card.turnStats.added || card.turnStats.removed))) && (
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
                              </span>
                            )}
                          </button>
                          <span className="wb-inbox-card-trail">
                            {card.since ? (
                              <span className="wb-inbox-trail-time">{formatTreeShortAgo(card.since, nowMs)}</span>
                            ) : null}
                            <button
                              type="button"
                              className="wb-inbox-archive-btn"
                              disabled={busy}
                              aria-label={t('inbox.markOutcomeDone')}
                              title={t('inbox.markOutcomeDone')}
                              onClick={(e) => handleArchiveClick(card, e)}
                            >
                              <Check size={13} aria-hidden="true" />
                              <span className="sr-only">{t('inbox.markOutcomeDone')}</span>
                            </button>
                            {renderCardMenu(card)}
                          </span>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </section>
            )}
          </>
        )}
      </div>
      {ctxMenu && menuOf && (
        <MenuLayer
          label={t('common.more')}
          heading={ctxMenu.title}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.el}
          items={menuOf(ctxMenu.key).filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </div>
  )
})
