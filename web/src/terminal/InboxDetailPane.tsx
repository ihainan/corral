import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  ArrowLeft,
  ArrowUp,
  Check,
  CheckCircle2,
  ChevronLeft,
  ChevronRight,
  Clock,
  ExternalLink,
  FolderOpen,
  GitBranch,
  History,
  Inbox,
  Loader,
  Mail,
  MailOpen,
  MessageSquare,
  MoreHorizontal,
  RotateCcw,
  Server,
  Sparkles,
  XCircle,
} from 'lucide-react'
import type { HerdrAgent, SessionInfo } from '../api'
import { Menu, useToast, type MenuItem } from '../components/ui'
import { getLang, relTime, t, type I18nKey } from '../i18n'
import { AgentIcon } from './agentIcons'
import { answeredHerdr, expectSession, paneWaits, readSessionsNow, type AgentRow } from './agents'
import {
  applyConfirmedReceiptForLiveContext,
  mergeApprovalReceipts,
  receiptMatchesConversation,
} from './approvalReceiptLogic'
import { useConversation, type ConvoBind, type ConvoPermissionRequest } from './conversation'
import {
  classifyConversationSendError,
  CONVO_NO_SESSION,
  describeConversationRefusal,
  postConversationSend,
  prepareConversationSendText,
} from './conversationSend'
import {
  resolveOutcomeFallbackSummary,
  type InboxAskItem,
  type InboxDeliveryItem,
  type InboxDeliveryOutcomeKind,
  type InboxQueueItem,
} from './inboxPolicy'
import {
  computeSnoozePresets,
  formatSnoozeUntil,
  inboxItemConversationKey,
  isInboxQuickReplySessionMismatch,
  type InboxSnoozePreset,
} from './inboxViewLogic'
import { refreshInboxState } from './inboxStore'
import { onPushApprovalReceipt } from './pushEvents'
import type { PushApprovalReceipt } from './pushEventsLogic'
import { convoTarget, herdrTarget, InlineReply } from './ReplyDialog'
import {
  activeHeldPermissionRequests,
  isFallbackOutcome,
  latestConvoEntryMs,
  mergeSubagentPermRequests,
  shouldSuppressScreenCard,
} from './structuredPermLogic'
import { ApprovalStatusRow, outcomeTextFor, StructuredPermissionStack, useActivePermissionOutcome } from './structuredPermCard'
import { ConversationView, type ConvoAgent } from './Conversation'

const EMPTY_PENDING: never[] = []
const NOOP_DISMISS = (_id: number) => {}

export interface InboxLiveBinding {
  session: SessionInfo
  pane?: string
  row?: AgentRow
}

interface InboxLiveSendState {
  itemKey: string
  bind: ConvoBind | null
  agentStatus?: 'idle' | 'busy' | 'waiting'
}

export interface InboxDetailPaneProps {
  item: InboxQueueItem | null
  active: boolean
  isPhone?: boolean
  selectSeq?: number
  showBack?: boolean
  backLabel?: string
  onBack?: () => void
  selectedAskTargetKey?: string | null
  onSelectAskTargetKey?: (key: string) => void
  canPrev?: boolean
  canNext?: boolean
  onPrev?: () => void
  onNext?: () => void
  navIndex?: number
  navTotal?: number
  nowMs?: number
  resolveLiveBinding: (opts: {
    key?: string
    hostId: number
    server: string
    pane: string
    sessionId?: string
    instanceId?: string
  }) => InboxLiveBinding | null
  busy?: boolean
  quotaResetMs?: number | null
  manualUnreadHold?: ReadonlySet<string>
  suppressAutoRead?: boolean
  snoozeMenuTriggerSeq?: number
  replyFocusTriggerSeq?: number
  quickReplyDraft?: string
  onQuickReplyDraftChange?: (itemKey: string, text: string, conversationKey?: string) => void
  onQuickReplySent?: (item: InboxDeliveryItem) => void
  onFocusSelectedCard?: () => void
  onAutoMarkRead: (item: InboxDeliveryItem) => void
  onToggleRead: (item: InboxDeliveryItem) => void
  onMarkDone: (item: InboxDeliveryItem) => void
  onReopen: (item: InboxDeliveryItem) => void
  onSnooze: (item: InboxDeliveryItem, preset: InboxSnoozePreset) => void
  onUnsnooze: (item: InboxDeliveryItem) => void
  onOpenInWorkbench: (item: InboxQueueItem, explicitTargetKey?: string) => void
  onAskResolved?: (resolvedKey: string) => void
}

function outcomeBadgeMeta(kind: InboxDeliveryOutcomeKind): {
  labelKey: I18nKey
  tone: 'done' | 'warn' | 'danger'
} {
  switch (kind) {
    case 'rate_limit':
      return { labelKey: 'inbox.outcome.rateLimit', tone: 'warn' }
    case 'failed':
      return { labelKey: 'inbox.outcome.failed', tone: 'danger' }
    case 'abnormal_exit':
      return { labelKey: 'inbox.outcome.abnormalExit', tone: 'danger' }
    case 'done':
    default:
      return { labelKey: 'inbox.outcome.done', tone: 'done' }
  }
}

function OutcomeIcon({ kind, size = 14 }: { kind: InboxDeliveryOutcomeKind; size?: number }) {
  switch (kind) {
    case 'rate_limit':
      return <Clock size={size} aria-hidden="true" />
    case 'failed':
      return <AlertTriangle size={size} aria-hidden="true" />
    case 'abnormal_exit':
      return <XCircle size={size} aria-hidden="true" />
    case 'done':
    default:
      return <CheckCircle2 size={size} aria-hidden="true" />
  }
}

function formatShortDir(cwd: string): string {
  const s = (cwd || '').trim().replace(/\/+$/, '')
  if (!s || s === '~' || s === '/') return s || ''
  const parts = s.split('/').filter(Boolean)
  if (parts.length <= 2) return s
  return `${parts[parts.length - 2]}/${parts[parts.length - 1]}`
}

function formatPresetLabel(preset: InboxSnoozePreset, nowMs: number, lang: string): string {
  switch (preset.id) {
    case 'quota_reset':
      return t('inbox.snooze.quotaReset', { time: formatSnoozeUntil(preset.untilMs, nowMs, lang) })
    case '30m':
      return t('inbox.snooze.30m')
    case '2h':
      return t('inbox.snooze.2h')
    case 'tomorrow_9am':
      return t('inbox.snooze.tomorrow9')
  }
}

function formatDateTime(ms: number): string {
  if (!ms || ms <= 0) return ''
  try {
    return new Date(ms).toLocaleString(undefined, {
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
    })
  } catch {
    return ''
  }
}

// Live read-only conversation + structured approval body.
// Mounted ONLY for live asks or exact same-turn live deliveries.
// Strictly excludes Composer, draft auto-restore, terminal takeover, and tab promotion.
const InboxDetailLiveBody = memo(function InboxDetailLiveBody({
  itemKey,
  binding,
  active,
  isAsk,
  summaryFallback,
  onLiveStateChange,
  onOpenInWorkbench,
  onAskResolved,
}: {
  itemKey: string
  binding: InboxLiveBinding
  active: boolean
  isAsk: boolean
  summaryFallback: string
  onLiveStateChange?: (itemKey: string, state: Omit<InboxLiveSendState, 'itemKey'> | null) => void
  onOpenInWorkbench: () => void
  onAskResolved?: (resolvedKey: string) => void
}) {
  const toast = useToast()
  const sid = binding.session.id
  const pane = binding.pane ?? binding.row?.a.pane_id
  const hostId = binding.session.host_id
  const convo = useConversation(sid, active, pane, hostId, false)

  useEffect(() => {
    onLiveStateChange?.(itemKey, {
      bind: convo.bind ?? null,
      agentStatus: convo.agentStatus,
    })
  }, [
    onLiveStateChange,
    itemKey,
    convo.bind?.pane,
    convo.bind?.pid,
    convo.bind?.start,
    convo.bind?.session,
    convo.bind?.agent,
    convo.bind?.transport,
    convo.agentStatus,
  ])

  useEffect(() => {
    return () => {
      onLiveStateChange?.(itemKey, null)
    }
  }, [onLiveStateChange, itemKey])

  const [releasedPermIds, setReleasedPermIds] = useState<ReadonlySet<string>>(() => new Set())
  const [liveReceipts, setLiveReceipts] = useState<PushApprovalReceipt[]>([])
  const [answered, setAnswered] = useState(false)
  const [permNowMs, setPermNowMs] = useState(() => Date.now())

  const targetKey = binding.row?.key ?? `${sid}:${pane ?? ''}`

  useEffect(() => {
    setReleasedPermIds(new Set())
    setLiveReceipts([])
    setAnswered(false)
  }, [sid, pane, targetKey])

  const row = binding.row
  const herdr = binding.session.persistence === 'herdr'
  const status = row?.status ?? 'idle'
  const receiptAgentSession = convo.bind?.session || row?.a.session || ''

  const rawStructuredPerms = useMemo(
    () =>
      convo.permissionRequests && convo.permissionRequests.length > 0
        ? convo.permissionRequests
        : convo.permissionRequest
          ? [convo.permissionRequest]
          : [],
    [convo.permissionRequests, convo.permissionRequest],
  )

  useEffect(() => {
    const now = Date.now()
    setPermNowMs(now)
    let earliestWait = Infinity
    for (const r of rawStructuredPerms) {
      if (!r || releasedPermIds.has(r.id) || r.expires_at_ms <= 0) continue
      const wait =
        typeof r.remaining_ms === 'number' && Number.isFinite(r.remaining_ms)
          ? r.remaining_ms
          : r.expires_at_ms - now
      if (wait > 0 && wait < earliestWait) earliestWait = wait
    }
    if (!Number.isFinite(earliestWait)) return
    const timer = window.setTimeout(() => setPermNowMs(Date.now()), Math.min(earliestWait + 50, 60_000))
    return () => window.clearTimeout(timer)
  }, [rawStructuredPerms, releasedPermIds])

  // Listen to confirmed approval receipts pushed via /api/events/ws
  useEffect(() => {
    if (!active) return
    return onPushApprovalReceipt((receipt) => {
      if (!receiptMatchesConversation(receipt, { sessionId: sid, pane, agentSession: receiptAgentSession })) {
        return
      }
      setLiveReceipts((prev) => mergeApprovalReceipts(prev, receipt))
      readSessionsNow()
      convo.refresh()
    })
  }, [active, sid, pane, receiptAgentSession, convo.refresh])

  const receipts = liveReceipts
  const latestEntryMs = useMemo(() => latestConvoEntryMs(convo.entries), [convo.entries])
  const structuredPerms = useMemo(
    () => activeHeldPermissionRequests(rawStructuredPerms, permNowMs, releasedPermIds),
    [rawStructuredPerms, permNowMs, releasedPermIds],
  )
  const suppressScreenCard = shouldSuppressScreenCard(structuredPerms, permNowMs)
  const agentRunningForOutcome =
    convo.agentStatus !== undefined ? convo.agentStatus === 'busy' : status === 'working'
  const rawPermOutcome = !suppressScreenCard ? convo.permissionOutcome : undefined
  const permOutcome = useActivePermissionOutcome(rawPermOutcome, {
    latestEntryMs,
    agentRunning: agentRunningForOutcome,
    resetKey: `${sid} ${pane ?? ''}`,
  })

  // Double-lock P0-01: interactive approval/reply cards are strictly restricted to
  // real-time `ask` items and are NEVER mounted for historical/completed `delivery` items.
  const waits = isAsk && !answered && !row?.lost && !row?.reconnecting
  const liveReceipt = receipts[0] ?? null

  const replyTo = useMemo(() => {
    if (herdr && row?.a && !row.a.exited && !row.lost) {
      return herdrTarget(sid, row.a as HerdrAgent)
    }
    if (convo.bind && convo.bind.pane && convo.bind.pid > 0) {
      return convoTarget(sid, {
        pane: convo.bind.pane,
        pid: convo.bind.pid,
        start: convo.bind.start,
        session: convo.bind.session,
        agent: convo.bind.agent,
      })
    }
    return null
  }, [herdr, sid, row?.a, row?.lost, convo.bind])

  const handleReceiptConfirmed = useCallback(
    (receipt: PushApprovalReceipt) => {
      const ctx = {
        sessionId: sid,
        pane,
        agentSession: receiptAgentSession,
      }
      if (!applyConfirmedReceiptForLiveContext([], receipt, ctx).accepted) return
      setLiveReceipts((prev) => applyConfirmedReceiptForLiveContext(prev, receipt, ctx).next)
    },
    [sid, pane, receiptAgentSession],
  )

  const handlePermDone = useCallback(
    (requestId: string, resolvedBy?: string) => {
      if (resolvedBy === 'moved_to_terminal' || resolvedBy === 'fallback_released') {
        setReleasedPermIds((prev) => new Set(prev).add(requestId))
      } else {
        setAnswered(true)
        onAskResolved?.(targetKey)
      }
      readSessionsNow()
      convo.refresh()
    },
    [onAskResolved, targetKey, convo],
  )

  const renderSubAsk = useCallback(
    (subAgentId: string, subExtra?: readonly ConvoPermissionRequest[]) => {
      if (!isAsk) return null
      const merged = mergeSubagentPermRequests(structuredPerms, subExtra, subAgentId, releasedPermIds)
      if (merged.length === 0) return null
      return (
        <StructuredPermissionStack
          sessionId={sid}
          pane={pane}
          agentSession={receiptAgentSession}
          requests={merged}
          receipts={receipts}
          latestEntryMs={latestEntryMs}
          agentRunning={status === 'working'}
          onReceiptConfirmed={handleReceiptConfirmed}
          onDone={handlePermDone}
        />
      )
    },
    [isAsk, structuredPerms, releasedPermIds, sid, pane, receiptAgentSession, receipts, latestEntryMs, status, handleReceiptConfirmed, handlePermDone],
  )

  const askNode = !isAsk
    ? null
    : suppressScreenCard && structuredPerms.length > 0 ? (
      <StructuredPermissionStack
        sessionId={sid}
        pane={pane}
        agentSession={receiptAgentSession}
        requests={structuredPerms}
        receipts={receipts}
        latestEntryMs={latestEntryMs}
        agentRunning={status === 'working'}
        onReceiptConfirmed={handleReceiptConfirmed}
        onDone={handlePermDone}
      />
    ) : waits && replyTo ? (
      <>
        {permOutcome && isFallbackOutcome(permOutcome) ? (
          <ApprovalStatusRow text={outcomeTextFor(permOutcome)} warn />
        ) : null}
        <InlineReply
          key={replyTo.key}
          target={replyTo}
          externalReceipt={liveReceipt}
          agentSession={receiptAgentSession}
          latestEntryMs={latestEntryMs}
          agentRunning={status === 'working'}
          resizedAt={0}
          active={active}
          visible={active}
          held={() => false}
          agentVersion={convo.meta?.version}
          onRefreshStatus={() => {
            readSessionsNow()
            convo.refresh()
          }}
          onRefreshConvo={() => convo.refresh()}
          onNotWaiting={() => {
            setAnswered(true)
            if (pane) expectSession(sid, (s) => answeredHerdr(s, pane), (s) => !paneWaits(s, pane), 4000)
            readSessionsNow()
            convo.refresh()
          }}
          onAnswered={(yes) => {
            setAnswered(yes)
            if (yes) {
              onAskResolved?.(targetKey)
              if (pane) expectSession(sid, (s) => answeredHerdr(s, pane), (s) => !paneWaits(s, pane), 4000)
              readSessionsNow()
              convo.refresh()
            }
          }}
          waitSince={row?.a.since}
        />
      </>
    ) : isAsk && !answered ? (
      <div className="inbox-detail-term-fallback" role="region" aria-label={t('inbox.detail.terminalRequiredTitle')}>
        <div className="inbox-detail-term-fallback-head">
          <AlertTriangle size={15} aria-hidden="true" />
          <span>{t('inbox.detail.terminalRequiredTitle')}</span>
        </div>
        <p className="inbox-detail-term-fallback-body">
          {summaryFallback || t('inbox.detail.terminalRequiredBody')}
        </p>
        <div className="inbox-detail-term-fallback-acts">
          <button type="button" className="btn btn-primary" onClick={onOpenInWorkbench}>
            <ExternalLink size={14} aria-hidden="true" />
            <span>{t('inbox.openInWorkbench')}</span>
          </button>
        </div>
      </div>
    ) : null

  const convoAgent = useMemo((): ConvoAgent | null => {
    return {
      hostId: binding.session.host_id,
      where: row?.ws || '',
      title: row?.a.thread_title || row?.a.title || binding.session.title || '',
      program: row?.a.agent || convo.bind?.agent,
      status: row?.status ?? 'idle',
      since: row?.a.since,
      cwd: row?.a.cwd,
      failed: row?.a.failed,
      exited: row?.a.exited,
      exitAbnormal: row?.a.exit_abnormal,
    }
  }, [binding.session, row, convo.bind?.agent])

  const handleCopied = useCallback(() => {
    toast(t('common.copied'))
  }, [toast])

  return (
    <div className="inbox-detail-live-body" data-inbox-detail-mode="live">
      <ConversationView
        convo={convo}
        agent={convoAgent}
        pending={EMPTY_PENDING}
        onDismiss={NOOP_DISMISS}
        ask={askNode}
        awaitingApproval={isAsk && suppressScreenCard && structuredPerms.length > 0}
        renderSubAsk={isAsk ? renderSubAsk : undefined}
        active={active}
        keysActive={false}
        externalSide={true}
        statusSlotActive={false}
        readOnly={true}
        hideRunsFooter={true}
        initialAnchor={isAsk ? 'bottom' : 'latest-answer'}
        onShowTerminal={onOpenInWorkbench}
        onCopied={handleCopied}
      />
    </div>
  )
})

const InboxDetailSnapshotBody = memo(function InboxDetailSnapshotBody({
  item,
}: {
  item: InboxDeliveryItem
}) {
  const badge = outcomeBadgeMeta(item.outcomeKind)
  const reasonNoteKey: I18nKey =
    item.liveMatch.reason === 'next_turn_working' || item.liveMatch.reason === 'next_turn_changed'
      ? 'inbox.snapshot.nextTurnNote'
      : 'inbox.snapshot.endedNote'
  const hasDiffStats = item.linesAdded !== null || item.linesRemoved !== null || item.filesChanged !== null

  return (
    <div className="inbox-detail-snapshot" data-inbox-detail-mode="snapshot">
      <div className="inbox-snapshot-card">
        <div className="inbox-snapshot-notice" role="status">
          <History size={15} aria-hidden="true" />
          <span>{t(reasonNoteKey)}</span>
        </div>

        <div className="inbox-snapshot-head">
          <span className={'inbox-outcome-pill is-' + badge.tone}>
            <OutcomeIcon kind={item.outcomeKind} size={13} />
            <span>{t(badge.labelKey)}</span>
          </span>
          {item.createdAt > 0 && (
            <span className="inbox-snapshot-time" title={formatDateTime(item.createdAt)}>
              {t('inbox.snapshot.finishedAt', { when: relTime(item.createdAt) })}
            </span>
          )}
          {item.doneAt > 0 && (
            <span className="inbox-snapshot-time" title={formatDateTime(item.doneAt)}>
              {t('inbox.snapshot.doneAt', { when: relTime(item.doneAt) })}
            </span>
          )}
        </div>

        <div className="inbox-snapshot-summary">
          {item.summary || resolveOutcomeFallbackSummary(item.outcomeKind, (k) => t(k as I18nKey))}
        </div>

        <dl className="inbox-snapshot-meta">
          {item.hostName && (
            <div className="inbox-snapshot-meta-row">
              <dt>
                <Server size={13} aria-hidden="true" />
                <span>{t('inbox.snapshot.host')}</span>
              </dt>
              <dd>
                <span>{item.hostName}</span>
                {item.sourceLabel && item.hasMultiSourceOnHost && (
                  <span className="inbox-snapshot-sub"> · {item.sourceLabel}</span>
                )}
              </dd>
            </div>
          )}
          {item.cwd && (
            <div className="inbox-snapshot-meta-row">
              <dt>
                <FolderOpen size={13} aria-hidden="true" />
                <span>{t('inbox.snapshot.dir')}</span>
              </dt>
              <dd title={item.cwd}>{item.cwd}</dd>
            </div>
          )}
          {item.branch && (
            <div className="inbox-snapshot-meta-row">
              <dt>
                <GitBranch size={13} aria-hidden="true" />
                <span>{t('inbox.snapshot.branch')}</span>
              </dt>
              <dd>{item.branch}</dd>
            </div>
          )}
          {hasDiffStats && (
            <div className="inbox-snapshot-meta-row">
              <dt>
                <span>{t('inbox.snapshot.changes')}</span>
              </dt>
              <dd className="inbox-snapshot-diff">
                {item.filesChanged !== null && (
                  <span>{t('inbox.snapshot.filesChanged', { n: item.filesChanged })}</span>
                )}
                {(item.linesAdded !== null || item.linesRemoved !== null) && (
                  <span className="inbox-diff-stat">
                    <span className="inbox-diff-add">+{item.linesAdded ?? 0}</span>
                    <span className="inbox-diff-sep">/</span>
                    <span className="inbox-diff-del">-{item.linesRemoved ?? 0}</span>
                  </span>
                )}
              </dd>
            </div>
          )}
        </dl>
      </div>
    </div>
  )
})

export const InboxDetailPane = memo(function InboxDetailPane({
  item,
  active,
  isPhone = false,
  selectSeq = 0,
  showBack = false,
  backLabel,
  onBack,
  selectedAskTargetKey,
  onSelectAskTargetKey,
  canPrev = false,
  canNext = false,
  onPrev,
  onNext,
  navIndex = -1,
  navTotal = 0,
  nowMs,
  resolveLiveBinding,
  busy = false,
  quotaResetMs,
  manualUnreadHold,
  suppressAutoRead = false,
  snoozeMenuTriggerSeq = 0,
  replyFocusTriggerSeq = 0,
  quickReplyDraft = '',
  onQuickReplyDraftChange,
  onQuickReplySent,
  onFocusSelectedCard,
  onAutoMarkRead,
  onToggleRead,
  onMarkDone,
  onReopen,
  onSnooze,
  onUnsnooze,
  onOpenInWorkbench,
  onAskResolved,
}: InboxDetailPaneProps) {
  const toast = useToast()
  const snoozeBtnRef = useRef<HTMLButtonElement>(null)
  const quickReplyRef = useRef<HTMLTextAreaElement>(null)
  const edgeSwipeRef = useRef<{ x: number; y: number } | null>(null)
  // P1-11: track auto-read strictly per (selectSeq, item.id) — never keyed on
  // `version`, and record the open cycle even when the item starts already-read,
  // so a cross-window manual "mark unread" (read_at -> 0, version++) never gets
  // immediately overwritten back to read by this already-open window.
  const autoReadCycleRef = useRef<string>('')
  const [visTick, setVisTick] = useState(0)
  const [liveSendState, setLiveSendState] = useState<InboxLiveSendState | null>(null)
  const [sendingReply, setSendingReply] = useState(false)
  const [mobileReplyOpen, setMobileReplyOpen] = useState(false)
  const prevItemKeyRef = useRef<string | null>(item?.itemKey ?? null)

  useEffect(() => {
    const nextKey = item?.itemKey ?? null
    if (prevItemKeyRef.current !== nextKey) {
      prevItemKeyRef.current = nextKey
      setMobileReplyOpen(false)
    }
  }, [item?.itemKey])

  useEffect(() => {
    if (!active || typeof document === 'undefined') return
    const onVisOrFocus = () => {
      if (!document.hidden) setVisTick((n) => n + 1)
    }
    document.addEventListener('visibilitychange', onVisOrFocus)
    window.addEventListener('focus', onVisOrFocus)
    return () => {
      document.removeEventListener('visibilitychange', onVisOrFocus)
      window.removeEventListener('focus', onVisOrFocus)
    }
  }, [active])

  // Open snooze menu programmatically when user presses 'H' shortcut.
  useEffect(() => {
    if (snoozeMenuTriggerSeq > 0) {
      snoozeBtnRef.current?.click()
    }
  }, [snoozeMenuTriggerSeq])

  // Auto-mark delivery as read once per visible open cycle (never auto-archives,
  // respects manualUnreadHold, requires !document.hidden and window focus).
  useEffect(() => {
    if (!active || !item || item.kind !== 'delivery') return
    if (item.id <= 0 || item.pinnedCompleted) return
    if (typeof document !== 'undefined' && document.hidden) return
    if (typeof document !== 'undefined' && typeof document.hasFocus === 'function' && !document.hasFocus()) return
    const cycleKey = `${selectSeq}:${item.id}`
    if (autoReadCycleRef.current === cycleKey) return
    autoReadCycleRef.current = cycleKey
    if (!item.unread) return
    if (suppressAutoRead) return
    if (manualUnreadHold?.has(item.itemKey)) return
    onAutoMarkRead(item)
  }, [active, selectSeq, item, manualUnreadHold, suppressAutoRead, onAutoMarkRead, visTick])

  const effectiveAskTarget = useMemo(() => {
    if (!item || item.kind !== 'ask') return null
    if (selectedAskTargetKey) {
      const hit = item.askTargets.find((tgt) => tgt.key === selectedAskTargetKey)
      if (hit) return hit
    }
    return item.askTargets[0] ?? null
  }, [item, selectedAskTargetKey])

  const liveBinding = useMemo((): InboxLiveBinding | null => {
    if (!item) return null
    if (item.kind === 'ask') {
      const tgt = effectiveAskTarget
      return resolveLiveBinding({
        key: tgt?.key ?? item.key,
        hostId: item.hostId,
        server: item.server,
        pane: tgt?.pane ?? item.pane,
        sessionId: tgt?.sessionId ?? item.sessionId,
      })
    }
    return resolveLiveBinding({
      key: item.liveMatch.liveKey ?? undefined,
      hostId: item.hostId,
      server: item.server,
      pane: item.liveMatch.livePane || item.pane,
      sessionId: item.liveMatch.liveSessionId || item.sessionId,
      instanceId: item.instanceId || undefined,
    })
  }, [item, effectiveAskTarget, resolveLiveBinding])

  const canRenderLive = useMemo(() => {
    if (!item || !liveBinding) return false
    if (item.kind === 'ask') return true
    return item.liveMatch.isLive
  }, [item, liveBinding])

  const canQuickReply = Boolean(
    item &&
      item.kind === 'delivery' &&
      item.state !== 'done' &&
      !item.pinnedCompleted &&
      canRenderLive &&
      liveBinding &&
      !liveBinding.row?.a.exited &&
      !liveBinding.row?.lost,
  )

  useEffect(() => {
    if (!canQuickReply && mobileReplyOpen) {
      setMobileReplyOpen(false)
    }
  }, [canQuickReply, mobileReplyOpen])

  // Focus Quick-Reply composer when user presses 'R' shortcut on a pending delivery.
  useEffect(() => {
    if (replyFocusTriggerSeq <= 0 || !canQuickReply) return
    if (isPhone) {
      setMobileReplyOpen(true)
    } else {
      quickReplyRef.current?.focus()
    }
  }, [replyFocusTriggerSeq, canQuickReply, isPhone])

  // Auto-focus mobile Quick-Reply textarea when opened.
  useEffect(() => {
    if (!isPhone || !mobileReplyOpen || !canQuickReply) return
    const frame = window.requestAnimationFrame(() => {
      quickReplyRef.current?.focus()
    })
    return () => window.cancelAnimationFrame(frame)
  }, [isPhone, mobileReplyOpen, canQuickReply])

  // Auto-grow Quick-Reply textarea (1 to 4 lines).
  useEffect(() => {
    const el = quickReplyRef.current
    if (!el) return
    el.style.height = 'auto'
    const maxHeight = isPhone ? 104 : 96
    el.style.height = `${Math.min(el.scrollHeight, maxHeight)}px`
  }, [quickReplyDraft, canQuickReply, mobileReplyOpen, isPhone, item?.itemKey])

  const snoozePresets = useMemo(
    () => computeSnoozePresets(Date.now(), { quotaResetMs }),
    [quotaResetMs, item?.itemKey],
  )

  const handleLiveStateChange = useCallback(
    (key: string, next: Omit<InboxLiveSendState, 'itemKey'> | null) => {
      if (next === null) {
        setLiveSendState((prev) => (prev?.itemKey === key ? null : prev))
      } else {
        setLiveSendState({ itemKey: key, ...next })
      }
    },
    [],
  )

  const convKey = item ? inboxItemConversationKey(item) : ''
  const activeLiveSendState = liveSendState && item && liveSendState.itemKey === item.itemKey ? liveSendState : null
  const liveBind = activeLiveSendState?.bind ?? null
  const isAgentBusy = activeLiveSendState?.agentStatus === 'busy' || liveBinding?.row?.status === 'working'
  const isConnecting = !isAgentBusy && (!liveBind || liveBind.pid <= 0)
  const isSessionMismatch =
    item && item.kind === 'delivery'
      ? isInboxQuickReplySessionMismatch(
          item.agentSession,
          liveBind?.session,
          liveBinding?.row?.a.session,
        )
      : false
  const isQuickReplyDisabled = sendingReply || isAgentBusy || isConnecting || isSessionMismatch
  const canSubmitQuickReply = Boolean(
    canQuickReply && !isQuickReplyDisabled && quickReplyDraft.trim().length > 0,
  )

  const submitQuickReply = useCallback(
    async (openChatAfter: boolean) => {
      if (
        !item ||
        item.kind !== 'delivery' ||
        !canQuickReply ||
        !liveBinding ||
        !liveBind ||
        liveBind.pid <= 0 ||
        isAgentBusy ||
        isSessionMismatch ||
        sendingReply
      ) {
        return
      }
      const prep = prepareConversationSendText({
        rawText: quickReplyDraft,
        hostId: item.hostId,
        agent: liveBind.agent ?? item.program,
      })
      if (!prep.ok) {
        toast(prep.message, true)
        return
      }
      const requireInitialSession = liveBind.session === CONVO_NO_SESSION || !liveBind.session
      setSendingReply(true)
      try {
        await postConversationSend({
          sessionId: liveBinding.session.id,
          bind: liveBind,
          text: prep.text,
          requireInitialSession,
        })
        onQuickReplyDraftChange?.(item.itemKey, '', convKey)
        setMobileReplyOpen(false)
        readSessionsNow()
        void refreshInboxState()
        if (openChatAfter) {
          onOpenInWorkbench(item)
        } else {
          onQuickReplySent?.(item)
          toast(
            t('inbox.quickReply.sentToast', { title: item.title }),
            false,
            {
              label: t('inbox.action.viewChat'),
              run: () => onOpenInWorkbench(item),
            },
            { durationMs: 6000 },
          )
        }
      } catch (err) {
        const classified = classifyConversationSendError(err, {
          agent: liveBind.agent ?? item.program,
          session: liveBind.session,
        })
        toast(
          classified.message || describeConversationRefusal(err, { agent: liveBind.agent ?? item.program }),
          true,
        )
      } finally {
        setSendingReply(false)
      }
    },
    [
      item,
      canQuickReply,
      liveBinding,
      liveBind,
      isAgentBusy,
      isSessionMismatch,
      sendingReply,
      quickReplyDraft,
      convKey,
      onQuickReplyDraftChange,
      onOpenInWorkbench,
      onQuickReplySent,
      toast,
    ],
  )

  const quickReplyPlaceholder = isSessionMismatch
    ? t('inbox.quickReply.sessionMismatchPlaceholder')
    : isAgentBusy
      ? t('inbox.quickReply.runningPlaceholder')
      : isConnecting
        ? t('inbox.quickReply.connectingPlaceholder')
        : isPhone
          ? t('inbox.quickReply.placeholderMobile')
          : t('inbox.quickReply.placeholder')

  const handleQuickReplyKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (e.nativeEvent.isComposing || e.keyCode === 229) return
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        e.currentTarget.blur()
        if (isPhone) {
          setMobileReplyOpen(false)
        } else {
          onFocusSelectedCard?.()
        }
        return
      }
      if (!isPhone && e.key === 'Enter') {
        if (e.metaKey || e.ctrlKey) {
          e.preventDefault()
          void submitQuickReply(true)
          return
        }
        if (!e.shiftKey && !e.altKey) {
          e.preventDefault()
          void submitQuickReply(false)
        }
      }
    },
    [isPhone, onFocusSelectedCard, submitQuickReply],
  )

  if (!item) {
    return (
      <section className="inbox-detail is-empty" aria-label={t('inbox.detail.aria')}>
        <div className="inbox-detail-empty">
          <Inbox size={26} strokeWidth={1.5} aria-hidden="true" className="inbox-detail-empty-ico" />
          <div className="inbox-detail-empty-title">{t('inbox.detail.emptyTitle')}</div>
          <p className="inbox-detail-empty-body">{t('inbox.detail.emptyBody')}</p>
        </div>
      </section>
    )
  }

  const isAsk = item.kind === 'ask'
  const delivery = item.kind === 'delivery' ? item : null
  const askItem = item.kind === 'ask' ? (item as InboxAskItem) : null
  const lang = getLang()
  const effNow = nowMs ?? Date.now()
  const deliveryOutcomeBadge = delivery && delivery.outcomeKind !== 'done' ? outcomeBadgeMeta(delivery.outcomeKind) : null
  const dirShort = formatShortDir(item.cwd)
  const locParts = [
    item.hostName,
    item.hasMultiSourceOnHost ? item.sourceLabel : '',
    dirShort,
    item.branch,
  ].filter(Boolean)

  const snoozeItems = (): MenuItem[] => {
    if (!delivery) return []
    const now = Date.now()
    const nowPresets = computeSnoozePresets(now, { quotaResetMs })
    return nowPresets.map((preset) => ({
      label: formatPresetLabel(preset, now, lang),
      icon: <Clock size={14} aria-hidden="true" />,
      onSelect: () => onSnooze(delivery, preset),
    }))
  }

  const moreItems = (): (MenuItem | null)[] => {
    const out: (MenuItem | null)[] = []
    if (delivery && delivery.id > 0 && !delivery.pinnedCompleted && delivery.state !== 'done') {
      out.push({
        label: delivery.unread ? t('inbox.action.markRead') : t('inbox.action.markUnread'),
        icon: delivery.unread ? <MailOpen size={14} aria-hidden="true" /> : <Mail size={14} aria-hidden="true" />,
        onSelect: () => onToggleRead(delivery),
      })
    }
    if (delivery && delivery.state === 'snoozed') {
      out.push({
        label: t('inbox.action.unsnooze'),
        icon: <RotateCcw size={14} aria-hidden="true" />,
        onSelect: () => onUnsnooze(delivery),
      })
    }
    if (delivery && (delivery.state === 'done' || delivery.pinnedCompleted)) {
      out.push({
        label: t('inbox.action.reopen'),
        icon: <RotateCcw size={14} aria-hidden="true" />,
        onSelect: () => onReopen(delivery),
      })
    }
    if (liveBinding || isAsk) {
      out.push({
        label: canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession'),
        icon: <ExternalLink size={14} aria-hidden="true" />,
        separator: out.length > 0,
        onSelect: () => onOpenInWorkbench(item, effectiveAskTarget?.key),
      })
    }
    return out
  }

  const moreList = moreItems().filter(Boolean)

  const handleTouchStart = (e: React.TouchEvent<HTMLElement>) => {
    if (!isPhone || !showBack || !onBack || e.touches.length !== 1) {
      edgeSwipeRef.current = null
      return
    }
    const target = e.target
    if (
      target instanceof HTMLElement &&
      (target.isContentEditable ||
        target.tagName === 'INPUT' ||
        target.tagName === 'TEXTAREA' ||
        target.tagName === 'SELECT')
    ) {
      edgeSwipeRef.current = null
      return
    }
    const touch = e.touches[0]
    if (touch.clientX <= 28) {
      edgeSwipeRef.current = { x: touch.clientX, y: touch.clientY }
    } else {
      edgeSwipeRef.current = null
    }
  }

  const handleTouchEnd = (e: React.TouchEvent<HTMLElement>) => {
    const start = edgeSwipeRef.current
    edgeSwipeRef.current = null
    if (!start || !isPhone || !showBack || !onBack || e.changedTouches.length !== 1) return
    const touch = e.changedTouches[0]
    const dx = touch.clientX - start.x
    const dy = touch.clientY - start.y
    if (dx >= 64 && Math.abs(dx) > 2 * Math.abs(dy)) {
      onBack()
    }
  }

  const handleTouchCancel = () => {
    edgeSwipeRef.current = null
  }

  return (
    <section
      className={'inbox-detail' + (isPhone ? ' is-phone' : '')}
      aria-label={t('inbox.detail.aria')}
      onTouchStart={isPhone && showBack && onBack ? handleTouchStart : undefined}
      onTouchEnd={isPhone && showBack && onBack ? handleTouchEnd : undefined}
      onTouchCancel={isPhone && showBack && onBack ? handleTouchCancel : undefined}
    >
      <header className="inbox-detail-head">
        <div className="inbox-detail-head-main">
          {showBack && onBack && (
            <button
              type="button"
              className="btn btn-sm btn-ghost inbox-detail-back"
              onClick={onBack}
              aria-label={backLabel || t('inbox.backToQueue')}
              title={backLabel || t('inbox.backToQueue')}
            >
              <ArrowLeft size={16} aria-hidden="true" />
              <span className="inbox-detail-back-text">{backLabel || t('inbox.backToQueue')}</span>
            </button>
          )}
          <div className="inbox-detail-title-wrap">
            <div className="inbox-detail-title-row">
              <span className="inbox-detail-ico">
                <AgentIcon program={item.program} size={16} bare />
              </span>
              <h2 className="inbox-detail-title" title={item.title}>
                {item.title}
              </h2>
              {deliveryOutcomeBadge && (
                <span className={'inbox-tag is-' + deliveryOutcomeBadge.tone}>
                  {t(deliveryOutcomeBadge.labelKey)}
                </span>
              )}
              {isAsk && askItem?.isOrphanChild && (
                <span className="inbox-tag is-child">{t('inbox.orphanChildTag')}</span>
              )}
              {delivery?.pinnedCompleted && (
                <span className="inbox-tag is-muted">{t('inbox.pinnedDoneTag')}</span>
              )}
              {delivery && !delivery.pinnedCompleted && delivery.state === 'snoozed' && delivery.snoozedUntil > 0 && (
                <span className="inbox-tag is-muted">
                  {t('inbox.snoozedUntil', { time: formatSnoozeUntil(delivery.snoozedUntil, effNow, lang) })}
                </span>
              )}
            </div>
            {locParts.length > 0 && (
              <div className="inbox-detail-loc" title={item.cwd || locParts.join(' · ')}>
                {locParts.join(' · ')}
              </div>
            )}
          </div>
        </div>

        <div className="inbox-detail-acts">
          {!isPhone && delivery && delivery.state === 'pending' && !delivery.pinnedCompleted && (
            <button
              type="button"
              className="btn btn-sm btn-primary inbox-detail-done-btn"
              disabled={busy}
              onClick={() => onMarkDone(delivery)}
              title={`${t('inbox.action.markDone')} (E)`}
            >
              <Check size={14} aria-hidden="true" />
              <span>{t('inbox.action.markDone')}</span>
            </button>
          )}
          {!isPhone && delivery && delivery.state === 'snoozed' && (
            <button
              type="button"
              className="btn btn-sm inbox-detail-act-btn"
              disabled={busy}
              onClick={() => onUnsnooze(delivery)}
            >
              <RotateCcw size={13} aria-hidden="true" />
              <span>{t('inbox.action.unsnooze')}</span>
            </button>
          )}
          {!isPhone && delivery && (delivery.state === 'done' || delivery.pinnedCompleted) && (
            <button
              type="button"
              className="btn btn-sm inbox-detail-act-btn"
              disabled={busy}
              onClick={() => onReopen(delivery)}
              title={`${t('inbox.action.reopen')} (R)`}
            >
              <RotateCcw size={13} aria-hidden="true" />
              <span>{t('inbox.action.reopen')}</span>
            </button>
          )}
          {!isPhone && delivery && delivery.id > 0 && delivery.canSnooze && !delivery.pinnedCompleted && snoozePresets.length > 0 && (
            <Menu
              label={t('inbox.snooze.menuLabel')}
              heading={t('inbox.snooze.menuLabel')}
              items={snoozeItems}
              button={(open, toggle) => (
                <button
                  ref={snoozeBtnRef}
                  type="button"
                  className="btn btn-sm btn-ghost inbox-detail-snooze-btn"
                  disabled={busy}
                  aria-label={t('inbox.snooze.menuLabel')}
                  title={`${t('inbox.snooze.menuLabel')} (H)`}
                  aria-expanded={open}
                  aria-haspopup="menu"
                  onClick={toggle}
                >
                  <Clock size={14} aria-hidden="true" />
                  <span className="inbox-detail-snooze-label">{t('inbox.action.snoozeShort')}</span>
                </button>
              )}
            />
          )}
          {!isPhone && (liveBinding || isAsk) && (
            <button
              type="button"
              className="btn btn-sm btn-ghost inbox-detail-open-btn"
              onClick={() => onOpenInWorkbench(item, effectiveAskTarget?.key)}
              title={`${canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession')} (O)`}
            >
              <span>{canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession')}</span>
              <ExternalLink size={13} aria-hidden="true" />
            </button>
          )}
          {moreList.length > 0 && (
            <Menu
              label={t('common.more')}
              heading={item.title}
              items={moreItems}
              button={(open, toggle) => (
                <button
                  type="button"
                  className="icon-btn inbox-detail-icon-btn"
                  aria-label={t('common.more')}
                  title={t('common.more')}
                  aria-expanded={open}
                  aria-haspopup="menu"
                  onClick={toggle}
                >
                  <MoreHorizontal size={15} aria-hidden="true" />
                </button>
              )}
            />
          )}
        </div>
      </header>

      {askItem && askItem.askTargets.length > 1 && (
        <div
          className="inbox-detail-targets"
          role="tablist"
          aria-label={t('inbox.askTargetsGroup', { n: askItem.askTargets.length })}
        >
          {askItem.askTargets.map((tgt, idx) => {
            const on = effectiveAskTarget?.key === tgt.key
            const label = tgt.role === 'parent' ? t('inbox.targetRoleParent') : tgt.title
            return (
              <button
                key={tgt.key}
                type="button"
                role="tab"
                aria-selected={on}
                className={'inbox-detail-target-btn' + (on ? ' is-on' : '')}
                onClick={() => onSelectAskTargetKey?.(tgt.key)}
              >
                <Sparkles size={12} aria-hidden="true" />
                <span className="inbox-detail-target-idx">{idx + 1}</span>
                <span className="inbox-detail-target-name">{label}</span>
              </button>
            )
          })}
        </div>
      )}

      <div className="inbox-detail-body">
        {canRenderLive && liveBinding ? (
          <InboxDetailLiveBody
            key={`${item.itemKey}:${liveBinding.session.id}:${liveBinding.pane ?? ''}`}
            itemKey={item.itemKey}
            binding={liveBinding}
            active={active}
            isAsk={isAsk}
            summaryFallback={item.summary}
            onLiveStateChange={handleLiveStateChange}
            onOpenInWorkbench={() => onOpenInWorkbench(item, effectiveAskTarget?.key)}
            onAskResolved={onAskResolved}
          />
        ) : delivery ? (
          <InboxDetailSnapshotBody item={delivery} />
        ) : (
          <div className="inbox-detail-term-fallback" role="region">
            <div className="inbox-detail-term-fallback-head">
              <AlertTriangle size={15} aria-hidden="true" />
              <span>{t('inbox.detail.terminalRequiredTitle')}</span>
            </div>
            <p className="inbox-detail-term-fallback-body">{item.summary}</p>
            <div className="inbox-detail-term-fallback-acts">
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => onOpenInWorkbench(item, effectiveAskTarget?.key)}
              >
                <ExternalLink size={14} aria-hidden="true" />
                <span>{t('inbox.openInWorkbench')}</span>
              </button>
            </div>
          </div>
        )}
      </div>

      {!isPhone && canQuickReply && (
        <div className="inbox-quick-reply" role="region" aria-label={t('inbox.quickReply.aria')}>
          <div className="inbox-quick-reply-inner">
            <textarea
              ref={quickReplyRef}
              rows={1}
              data-inbox-quick-reply="true"
              className="inbox-quick-reply-input"
              value={quickReplyDraft}
              disabled={isQuickReplyDisabled}
              placeholder={quickReplyPlaceholder}
              aria-label={t('inbox.quickReply.aria')}
              onChange={(e) => onQuickReplyDraftChange?.(item.itemKey, e.target.value, convKey)}
              onKeyDown={handleQuickReplyKeyDown}
            />
            <button
              type="button"
              className="btn btn-sm btn-primary inbox-quick-reply-send"
              disabled={!canSubmitQuickReply}
              aria-busy={sendingReply || undefined}
              onClick={() => void submitQuickReply(false)}
            >
              {sendingReply ? (
                <Loader size={14} className="spin" aria-hidden="true" />
              ) : (
                <ArrowUp size={14} aria-hidden="true" />
              )}
              <span>{t('inbox.quickReply.send')}</span>
            </button>
          </div>
        </div>
      )}

      {isPhone && mobileReplyOpen && canQuickReply ? (
        <footer className="inbox-detail-mobile-reply" role="region" aria-label={t('inbox.quickReply.aria')}>
          <textarea
            ref={quickReplyRef}
            rows={1}
            data-inbox-quick-reply="true"
            className="inbox-quick-reply-input"
            value={quickReplyDraft}
            disabled={isQuickReplyDisabled}
            placeholder={quickReplyPlaceholder}
            aria-label={t('inbox.quickReply.aria')}
            onChange={(e) => onQuickReplyDraftChange?.(item.itemKey, e.target.value, convKey)}
            onKeyDown={handleQuickReplyKeyDown}
          />
          <div className="inbox-detail-mobile-reply-acts">
            <button
              type="button"
              className="btn btn-sm btn-ghost"
              disabled={sendingReply}
              onClick={() => setMobileReplyOpen(false)}
            >
              {t('inbox.quickReply.cancel')}
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary inbox-quick-reply-send"
              disabled={!canSubmitQuickReply}
              aria-busy={sendingReply || undefined}
              onClick={() => void submitQuickReply(false)}
            >
              {sendingReply ? (
                <Loader size={14} className="spin" aria-hidden="true" />
              ) : (
                <ArrowUp size={14} aria-hidden="true" />
              )}
              <span>{t('inbox.quickReply.send')}</span>
            </button>
          </div>
        </footer>
      ) : isPhone ? (
        <footer className="inbox-detail-mobile-bar" aria-label={t('inbox.detail.aria')}>
          <div className="inbox-detail-mobile-nav">
            <button
              type="button"
              className="btn btn-sm btn-ghost inbox-detail-mobile-nav-btn"
              disabled={!canPrev}
              aria-label={t('inbox.mobile.prevItem')}
              title={t('inbox.mobile.prevItem')}
              onClick={onPrev}
            >
              <ChevronLeft size={16} aria-hidden="true" />
            </button>
            {navTotal > 0 && navIndex >= 0 && (
              <span className="inbox-detail-mobile-pos" aria-live="polite">
                {navIndex + 1} / {navTotal}
              </span>
            )}
            <button
              type="button"
              className="btn btn-sm btn-ghost inbox-detail-mobile-nav-btn"
              disabled={!canNext}
              aria-label={t('inbox.mobile.nextItem')}
              title={t('inbox.mobile.nextItem')}
              onClick={onNext}
            >
              <ChevronRight size={16} aria-hidden="true" />
            </button>
          </div>
          <div className="inbox-detail-mobile-acts">
            {delivery && delivery.state === 'pending' && !delivery.pinnedCompleted && (
              <button
                type="button"
                className="btn btn-sm btn-primary inbox-detail-mobile-done inbox-detail-mobile-primary"
                disabled={busy}
                onClick={() => onMarkDone(delivery)}
              >
                <Check size={14} aria-hidden="true" />
                <span>{t('inbox.action.markDone')}</span>
              </button>
            )}
            {delivery && delivery.state === 'snoozed' && (
              <button
                type="button"
                className="btn btn-sm inbox-detail-mobile-btn inbox-detail-mobile-primary"
                disabled={busy}
                onClick={() => onUnsnooze(delivery)}
              >
                <RotateCcw size={13} aria-hidden="true" />
                <span>{t('inbox.action.unsnooze')}</span>
              </button>
            )}
            {delivery && (delivery.state === 'done' || delivery.pinnedCompleted) && (
              <button
                type="button"
                className="btn btn-sm inbox-detail-mobile-btn inbox-detail-mobile-primary"
                disabled={busy}
                onClick={() => onReopen(delivery)}
              >
                <RotateCcw size={13} aria-hidden="true" />
                <span>{t('inbox.action.reopen')}</span>
              </button>
            )}
            {canQuickReply ? (
              <button
                type="button"
                className="btn btn-sm inbox-detail-mobile-btn inbox-detail-mobile-secondary"
                disabled={busy}
                aria-label={t('inbox.action.reply')}
                title={t('inbox.action.reply')}
                onClick={() => setMobileReplyOpen(true)}
              >
                <MessageSquare size={14} aria-hidden="true" />
                <span>{t('inbox.action.reply')}</span>
              </button>
            ) : (liveBinding || isAsk) ? (
              <button
                type="button"
                className="btn btn-sm inbox-detail-mobile-btn inbox-detail-mobile-secondary"
                aria-label={canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession')}
                title={canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession')}
                onClick={() => onOpenInWorkbench(item, effectiveAskTarget?.key)}
              >
                <ExternalLink size={14} aria-hidden="true" />
                <span>{canRenderLive ? t('inbox.openInWorkbench') : t('inbox.viewCurrentSession')}</span>
              </button>
            ) : null}
            {delivery && delivery.id > 0 && delivery.canSnooze && !delivery.pinnedCompleted && snoozePresets.length > 0 && (
              <Menu
                label={t('inbox.snooze.menuLabel')}
                heading={t('inbox.snooze.menuLabel')}
                items={snoozeItems}
                button={(open, toggle) => (
                  <button
                    ref={snoozeBtnRef}
                    type="button"
                    className="btn btn-sm inbox-detail-mobile-btn inbox-detail-mobile-secondary"
                    disabled={busy}
                    aria-label={t('inbox.snooze.menuLabel')}
                    title={t('inbox.snooze.menuLabel')}
                    aria-expanded={open}
                    aria-haspopup="menu"
                    onClick={toggle}
                  >
                    <Clock size={14} aria-hidden="true" />
                    <span>{t('inbox.mobile.snoozeShort')}</span>
                  </button>
                )}
              />
            )}
          </div>
        </footer>
      ) : null}
    </section>
  )
})
