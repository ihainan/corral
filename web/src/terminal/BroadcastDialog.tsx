import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { Check, Clock, Loader, Send, TriangleAlert } from 'lucide-react'
import { Dialog, DialogHead } from '../components/ui'
import { t, type I18nKey } from '../i18n'
import { AgentIcon } from './agentIcons'
import type { MuxKind } from './sessionName'
import {
  broadcastIdentityHasProcess,
  broadcastIneligibleI18nKey,
  failedBroadcastKeys,
  filterEligibleSelectedKeys,
  summarizeBroadcastResults,
  type BroadcastEligibility,
  type BroadcastTargetIdentity,
  type BroadcastTargetResult,
} from './broadcastLogic'
import type { ConversationSendOutcome } from './conversationSend'
import { MAX_SEND_TEXT, utf8ByteLength } from './sendText'

export interface BroadcastTargetOption {
  key: string
  title: string
  where: string
  program?: string
  mux?: MuxKind
  identity?: BroadcastTargetIdentity
  eligibility: BroadcastEligibility
}

export function BroadcastDialog({
  targets,
  onPinTarget,
  onSendOne,
  onClose,
}: {
  targets: BroadcastTargetOption[]
  onPinTarget?: (key: string, initial?: BroadcastTargetIdentity) => Promise<BroadcastTargetIdentity | null>
  onSendOne: (key: string, text: string, pinnedIdentity?: BroadcastTargetIdentity) => Promise<ConversationSendOutcome>
  onClose: () => void
}) {
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState<Set<string>>(() => new Set())
  const [message, setMessage] = useState('')
  const [sending, setSending] = useState(false)
  const [results, setResults] = useState<BroadcastTargetResult[] | null>(null)
  const msgInputId = useId()
  const mountedRef = useRef(true)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const eligibleList = useMemo(
    () => targets.filter((item) => item.eligibility.eligible),
    [targets],
  )

  // Drop targets that become ineligible live while selecting so they cannot be sent to.
  useEffect(() => {
    if (results) return
    setSelected((prev) => {
      const filtered = filterEligibleSelectedKeys(
        prev,
        targets.map((item) => ({ key: item.key, eligible: item.eligibility.eligible })),
      )
      return filtered.size === prev.size ? prev : filtered
    })
  }, [targets, results])

  const shownTargets = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return targets
    return targets.filter(
      (item) =>
        item.title.toLowerCase().includes(q) ||
        item.where.toLowerCase().includes(q) ||
        (item.program ?? '').toLowerCase().includes(q) ||
        (item.mux ?? '').toLowerCase().includes(q),
    )
  }, [targets, query])

  const shownEligible = useMemo(
    () => shownTargets.filter((item) => item.eligibility.eligible),
    [shownTargets],
  )

  const toggle = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const selectAllVisible = () => {
    setSelected((prev) => {
      const next = new Set(prev)
      for (const item of shownEligible) next.add(item.key)
      return next
    })
  }

  const clearSelection = () => setSelected(new Set())

  const msgBytes = useMemo(() => utf8ByteLength(message), [message])
  const tooLong = msgBytes > MAX_SEND_TEXT
  const canSend = !sending && selected.size > 0 && !!message.trim() && !tooLong

  const runBroadcast = async () => {
    if (!canSend) return
    const chosen = targets.filter((item) => selected.has(item.key) && item.eligibility.eligible)
    if (!chosen.length) return
    setSending(true)
    const initial: BroadcastTargetResult[] = chosen.map((item) => ({
      key: item.key,
      title: item.title,
      where: item.where,
      program: item.program,
      mux: item.mux,
      status: 'pending',
    }))
    setResults(initial)
    const textToSend = message
    // Snapshot and pin every chosen target's concrete agent identity at
    // confirmation time (pid + start + session) before sending to any target,
    // so an agent replaced later in the queue is skipped rather than messaged.
    const pinnedIdentities: Array<
      | { ok: true; identity?: BroadcastTargetIdentity }
      | { ok: false; changed: true }
    > = await Promise.all(
      chosen.map(async (target) => {
        if (!onPinTarget || broadcastIdentityHasProcess(target.identity)) {
          return { ok: true as const, identity: target.identity }
        }
        try {
          const pinned = await onPinTarget(target.key, target.identity)
          if (pinned === null) return { ok: false as const, changed: true as const }
          return { ok: true as const, identity: pinned }
        } catch {
          return { ok: true as const, identity: target.identity }
        }
      }),
    )
    for (let i = 0; i < chosen.length; i++) {
      const target = chosen[i]
      if (!mountedRef.current) break
      const pinned = pinnedIdentities[i]
      if (!pinned.ok) {
        setResults((prev) =>
          prev
            ? prev.map((r, idx) =>
                idx === i
                  ? { ...r, status: 'skipped', reason: t('broadcast.skippedAgentChanged') }
                  : r,
              )
            : prev,
        )
        continue
      }
      setResults((prev) =>
        prev ? prev.map((r, idx) => (idx === i ? { ...r, status: 'sending' } : r)) : prev,
      )
      let outcome: ConversationSendOutcome
      try {
        outcome = await onSendOne(target.key, textToSend, pinned.identity)
      } catch {
        outcome = { ok: false, status: 'rejected', error: t('broadcast.sendFailed') }
      }
      if (!mountedRef.current) break
      setResults((prev) =>
        prev
          ? prev.map((r, idx) =>
              idx === i
                ? outcome.ok
                  ? { ...r, status: outcome.status, reason: undefined }
                  : { ...r, status: outcome.uncertain ? 'uncertain' : outcome.status, reason: outcome.error }
                : r,
            )
          : prev,
      )
    }
    if (mountedRef.current) setSending(false)
  }

  const summary = useMemo(() => (results ? summarizeBroadcastResults(results) : null), [results])

  const retryFailed = () => {
    if (!results) return
    const failed = new Set(failedBroadcastKeys(results))
    const stillEligible = filterEligibleSelectedKeys(
      failed,
      targets.map((item) => ({ key: item.key, eligible: item.eligibility.eligible })),
    )
    setSelected(stillEligible)
    setResults(null)
  }

  const startAnother = () => {
    setResults(null)
    setMessage('')
    setSelected(new Set())
  }

  return (
    <Dialog
      title={t('broadcast.title')}
      onClose={() => {
        if (!sending) onClose()
      }}
      guard={sending}
      busy={sending}
      wide
      hideTitle
      className="dlg broadcast-dialog"
    >
      <DialogHead
        icon={<Send size={18} />}
        title={t('broadcast.title')}
        sub={t('broadcast.sub')}
        onClose={() => {
          if (!sending) onClose()
        }}
      />
      <div className="dlg-body broadcast-body">
        {results && summary ? (
          <>
            <div className="broadcast-summary" role="status">
              <span>
                {sending
                  ? t('broadcast.sendingProgress', { done: summary.done, total: summary.total })
                  : summary.skipped > 0 && summary.uncertain > 0
                    ? t('broadcast.summaryWithSkippedAndUncertain', {
                        sent: summary.sent,
                        queued: summary.queued,
                        skipped: summary.skipped,
                        uncertain: summary.uncertain,
                        rejected: summary.rejected,
                      })
                    : summary.uncertain > 0
                      ? t('broadcast.summaryWithUncertain', {
                          sent: summary.sent,
                          queued: summary.queued,
                          uncertain: summary.uncertain,
                          rejected: summary.rejected,
                        })
                      : summary.skipped > 0
                        ? t('broadcast.summaryWithSkipped', {
                            sent: summary.sent,
                            queued: summary.queued,
                            skipped: summary.skipped,
                            rejected: summary.rejected,
                          })
                        : t('broadcast.summary', {
                            sent: summary.sent,
                            queued: summary.queued,
                            rejected: summary.rejected,
                          })}
              </span>
            </div>
            <div className="broadcast-results" role="list">
              {results.map((r) => (
                <div key={r.key} className={'broadcast-result is-' + r.status} role="listitem">
                  <div className="broadcast-result-main">
                    <AgentIcon program={r.program} size={16} bare />
                    <div className="broadcast-row-text">
                      <span className="broadcast-row-head">
                        <span className="broadcast-row-title">{r.title}</span>
                      </span>
                      {r.where && r.where !== r.title && (
                        <span className="broadcast-row-where">{r.where}</span>
                      )}
                    </div>
                    <span className={'broadcast-pill is-' + r.status}>
                      {r.status === 'sent' && <Check size={12} aria-hidden="true" />}
                      {r.status === 'queued' && <Clock size={12} aria-hidden="true" />}
                      {(r.status === 'rejected' || r.status === 'skipped' || r.status === 'uncertain') && <TriangleAlert size={12} aria-hidden="true" />}
                      {r.status === 'sending' && <Loader size={12} className="spin" aria-hidden="true" />}
                      <span>
                        {t(
                          r.status === 'sent'
                            ? 'broadcast.status.sent'
                            : r.status === 'queued'
                              ? 'broadcast.status.queued'
                              : r.status === 'skipped'
                                ? 'broadcast.status.skipped'
                                : r.status === 'uncertain'
                                  ? 'broadcast.status.uncertain'
                                  : r.status === 'rejected'
                                    ? 'broadcast.status.rejected'
                                    : r.status === 'sending'
                                      ? 'broadcast.status.sending'
                                      : 'broadcast.status.pending',
                        )}
                      </span>
                    </span>
                  </div>
                  {(r.status === 'rejected' || r.status === 'skipped' || r.status === 'uncertain') && r.reason && (
                    <p className="broadcast-result-reason">{r.reason}</p>
                  )}
                </div>
              ))}
            </div>
          </>
        ) : (
          <>
            <div className="broadcast-pick-head">
              <span className="broadcast-pick-count">
                {t('broadcast.selectedCount', { n: selected.size, avail: eligibleList.length })}
              </span>
              <div className="broadcast-pick-acts">
                <button
                  type="button"
                  className="link-btn"
                  disabled={shownEligible.length === 0}
                  onClick={selectAllVisible}
                >
                  {t('broadcast.selectAll')}
                </button>
                <button
                  type="button"
                  className="link-btn"
                  disabled={selected.size === 0}
                  onClick={clearSelection}
                >
                  {t('broadcast.clearSelection')}
                </button>
              </div>
            </div>
            {targets.length > 6 && (
              <input
                type="search"
                className="input broadcast-search"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={t('broadcast.searchPlaceholder')}
                aria-label={t('broadcast.searchPlaceholder')}
              />
            )}
            <div className="broadcast-list" role="group" aria-label={t('broadcast.targetListAria')}>
              {shownTargets.length === 0 ? (
                <p className="broadcast-empty">{t('broadcast.none')}</p>
              ) : (
                shownTargets.map((item) => {
                  const eligible = item.eligibility.eligible
                  const checked = eligible && selected.has(item.key)
                  const reasonText = eligible
                    ? item.eligibility.busy
                      ? t('broadcast.willQueue')
                      : ''
                    : t(broadcastIneligibleI18nKey(item.eligibility.reason) as I18nKey)
                  return (
                    <label
                      key={item.key}
                      className={
                        'broadcast-row' +
                        (checked ? ' is-checked' : '') +
                        (eligible ? '' : ' is-disabled')
                      }
                    >
                      <input
                        type="checkbox"
                        className="broadcast-check"
                        checked={checked}
                        disabled={!eligible}
                        onChange={() => eligible && toggle(item.key)}
                      />
                      <AgentIcon program={item.program} size={16} bare />
                      <span className="broadcast-row-text">
                        <span className="broadcast-row-head">
                          <span className="broadcast-row-title">{item.title}</span>
                        </span>
                        {item.where && item.where !== item.title && (
                          <span className="broadcast-row-where">{item.where}</span>
                        )}
                      </span>
                      {reasonText && (
                        <span className={'broadcast-tag' + (eligible ? ' is-busy' : ' is-blocked')}>
                          {reasonText}
                        </span>
                      )}
                    </label>
                  )
                })
              )}
            </div>
            <div className="broadcast-compose">
              <label className="broadcast-compose-label" htmlFor={msgInputId}>
                {t('broadcast.messageLabel')}
              </label>
              {tooLong && (
                <p className="gch-review-err" role="alert">
                  {t('convo.err.textTooLong')}
                </p>
              )}
              <textarea
                id={msgInputId}
                className="textarea broadcast-textarea"
                rows={4}
                value={message}
                placeholder={t('broadcast.placeholder')}
                onChange={(e) => setMessage(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && canSend) {
                    e.preventDefault()
                    void runBroadcast()
                  }
                }}
              />
            </div>
          </>
        )}
      </div>
      <div className="dlg-foot">
        {results && summary ? (
          <>
            {summary.hasRejected && !sending && (
              <button type="button" className="btn" onClick={retryFailed}>
                {t('broadcast.retryFailed')}
              </button>
            )}
            {!sending && (
              <button type="button" className="btn btn-ghost" onClick={startAnother}>
                {t('broadcast.sendAnother')}
              </button>
            )}
            <button type="button" className="btn btn-primary" disabled={sending} onClick={onClose}>
              {t('common.close')}
            </button>
          </>
        ) : (
          <>
            <button type="button" className="btn btn-ghost" onClick={onClose}>
              {t('common.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={!canSend}
              onClick={() => void runBroadcast()}
            >
              {t('broadcast.sendBtn', { n: selected.size })}
            </button>
          </>
        )}
      </div>
    </Dialog>
  )
}
