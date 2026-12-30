import { useEffect, useRef, useState } from 'react'
import { api, ApiError, errorText } from '../api'
import { relTime, t } from '../i18n'
import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'
import { isAgyAcpPermissionRequest } from './agyAcpPermLogic'
import { formatReceiptText, receiptMatchesStructuredRequest } from './approvalReceiptLogic'
import { choiceText } from './askText'
import type { PushApprovalReceipt } from './pushEventsLogic'
import { OwnBox } from './askCard'
import { CodexPermissionCard } from './codexPermCard'
import { isCodexPermissionRequest } from './codexPermLogic'
import { DevinPermissionCard } from './devinPermCard'
import { formatDevinOutcomeText, isDevinPermissionRequest } from './devinPermLogic'
import type { ConvoPermissionOutcome, ConvoPermissionRequest } from './conversation'
import { OpenCodePermissionCard } from './opencodePermCard'
import { isOpenCodePermissionRequest } from './opencodePermLogic'
import { normalizeInlineText } from './sendText'
import { StructuredPlanCard } from './structuredPlanCard'
import { parseStructuredPlanRequest, type ExitPlanApproveMode } from './structuredPlanLogic'
import {
  areAllQuestionsAnswered,
  beginStructuredPermSubmit,
  buildQuestionActionView,
  buildQuestionAnswersPayload,
  claimStructuredPermTimeout,
  classifyPermissionOutcome,
  createQuestionDrafts,
  findInvalidQuestionCustomDraft,
  findNextUnansweredQuestion,
  formatPermissionCardHeading,
  formatToolApprovalView,
  getQuestionDraft,
  initialSubagentDeadlineMs,
  isLocalResolvedStatusActive,
  isQuestionAnswered,
  isStructuredPermSubmitting,
  isSubagentPermissionRequest,
  parseStructuredAskQuestions,
  PERM_OUTCOME_TTL_MS,
  questionTabLabel,
  remainingSubagentSeconds,
  resolveActivePermissionOutcome,
  sameStructuredCardCtx,
  setQuestionDraft,
  settleStructuredPermDeadline,
  structuredPermSubmitKey,
  subscribeStructuredPermSubmitting,
  updateQuestionCustomDraft,
  type QuestionAnswerDraft,
} from './structuredPermLogic'

const LazyAgyAcpPermissionCard = lazyRetry(() =>
  import('./agyAcpPermCard').then((m) => ({ default: m.AgyAcpPermissionCard })),
)

interface PermissionDecideResponse {
  ok: boolean
  id: string
  resolved_by?: string
  behavior?: string
  receipt?: PushApprovalReceipt
}

interface PermissionReleaseResponse {
  ok: boolean
  id: string
  resolved_by?: string
}

export function outcomeTextFor(outcome: ConvoPermissionOutcome): string {
  if (outcome.agent_kind === 'devin') {
    return formatDevinOutcomeText(outcome, t)
  }
  const kind = classifyPermissionOutcome(outcome)
  switch (kind) {
    case 'answered_here':
      return t('permHook.answeredHere')
    case 'answered_terminal':
      return t('permHook.answeredTerminal')
    case 'moved_to_terminal':
      return t('permHook.movedToTerminal')
    case 'fallback_timeout':
      return t('permHook.fallbackTimeout')
    case 'fallback_disconnected':
      return t('permHook.fallbackDisconnected')
    case 'fallback_released':
    default:
      return t('permHook.fallbackReleased')
  }
}

export function ApprovalStatusIcon({ warn = false }: { warn?: boolean }) {
  if (warn) {
    return (
      <svg className="convo-ask-receipt-ic" width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
        <circle cx="8" cy="8" r="6.25" stroke="currentColor" strokeWidth="1.5" />
        <path d="M8 4.8v3.7" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
        <circle cx="8" cy="11.2" r="0.85" fill="currentColor" />
      </svg>
    )
  }
  return (
    <svg className="convo-ask-receipt-ic" width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
      <circle cx="8" cy="8" r="6.25" stroke="currentColor" strokeWidth="1.5" />
      <path d="M5.2 8.2l1.9 1.9 3.7-4" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

export function ApprovalStatusRow({ text, warn = false }: { text: string; warn?: boolean }) {
  return (
    <div className={warn ? 'convo-ask-receipt is-warn' : 'convo-ask-receipt'} role="status">
      <ApprovalStatusIcon warn={warn} />
      <span>{text}</span>
    </div>
  )
}

export function useActivePermissionOutcome(
  rawPermOutcome: ConvoPermissionOutcome | undefined,
  opts: { latestEntryMs: number; agentRunning: boolean; resetKey: string },
): ConvoPermissionOutcome | undefined {
  const [nowMs, setNowMs] = useState(() => Date.now())
  useEffect(() => {
    const now = Date.now()
    setNowMs(now)
    if (!rawPermOutcome || !rawPermOutcome.at_ms) return
    const wait = PERM_OUTCOME_TTL_MS - (now - rawPermOutcome.at_ms)
    if (wait <= 0) return
    const timer = window.setTimeout(() => setNowMs(Date.now()), wait + 50)
    return () => window.clearTimeout(timer)
  }, [rawPermOutcome?.id, rawPermOutcome?.reason, rawPermOutcome?.at_ms, opts.resetKey])
  return resolveActivePermissionOutcome(
    undefined,
    rawPermOutcome,
    {
      nowMs: Math.max(nowMs, Date.now()),
      latestEntryMs: opts.latestEntryMs,
      agentRunning: opts.agentRunning,
    },
    opts.resetKey,
  )
}

interface StructuredPermissionCardProps {
  sessionId: string
  pane?: string
  agentSession?: string
  request: ConvoPermissionRequest
  externalReceipt?: PushApprovalReceipt | null
  latestEntryMs?: number
  agentRunning?: boolean
  onReceiptConfirmed?: (receipt: PushApprovalReceipt) => void
  onAct?: () => void
  onDone?: (resolvedBy?: string) => void
}

export function StructuredPermissionCard({
  sessionId,
  pane,
  agentSession,
  request,
  externalReceipt,
  latestEntryMs,
  agentRunning,
  onReceiptConfirmed,
  onAct,
  onDone,
}: StructuredPermissionCardProps) {
  if (isAgyAcpPermissionRequest(request)) {
    const cancelFallback = () => {
      void api('POST', `/api/sessions/${encodeURIComponent(sessionId)}/conversation/permission`, {
        request_id: request.id,
        ...(pane ? { pane } : {}),
        behavior: 'cancel',
      })
        .then(() => onDone?.('corral'))
        .catch(() => {})
    }
    return (
      <LazyDialogSlot
        reset={LazyAgyAcpPermissionCard.reset}
        fallback={
          <div className="convo-ask is-new" role="status" aria-live="polite">
            <p className="hint">{t('common.loading')}</p>
          </div>
        }
        errorFallback={
          <div className="convo-ask is-new" role="alert">
            <p className="err">{t('permHook.agyAcp.loadFailed')}</p>
            <div className="convo-ask-more">
              <button type="button" className="btn btn-sm" onClick={() => window.location.reload()}>
                {t('common.retry')}
              </button>
              <button type="button" className="btn btn-ghost btn-sm" onClick={cancelFallback}>
                {t('common.cancel')}
              </button>
            </div>
          </div>
        }
      >
        <LazyAgyAcpPermissionCard
          sessionId={sessionId}
          pane={pane}
          agentSession={agentSession}
          request={request}
          externalReceipt={externalReceipt}
          latestEntryMs={latestEntryMs}
          agentRunning={agentRunning}
          onReceiptConfirmed={onReceiptConfirmed}
          onAct={onAct}
          onDone={onDone}
        />
      </LazyDialogSlot>
    )
  }
  if (isOpenCodePermissionRequest(request)) {
    return (
      <OpenCodePermissionCard
        sessionId={sessionId}
        pane={pane}
        agentSession={agentSession}
        request={request}
        externalReceipt={externalReceipt}
        latestEntryMs={latestEntryMs}
        agentRunning={agentRunning}
        onReceiptConfirmed={onReceiptConfirmed}
        onAct={onAct}
        onDone={onDone}
      />
    )
  }
  if (isCodexPermissionRequest(request)) {
    return (
      <CodexPermissionCard
        sessionId={sessionId}
        pane={pane}
        agentSession={agentSession}
        request={request}
        externalReceipt={externalReceipt}
        latestEntryMs={latestEntryMs}
        agentRunning={agentRunning}
        onReceiptConfirmed={onReceiptConfirmed}
        onAct={onAct}
        onDone={onDone}
      />
    )
  }
  if (isDevinPermissionRequest(request)) {
    return (
      <DevinPermissionCard
        sessionId={sessionId}
        pane={pane}
        agentSession={agentSession}
        request={request}
        externalReceipt={externalReceipt}
        latestEntryMs={latestEntryMs}
        agentRunning={agentRunning}
        onReceiptConfirmed={onReceiptConfirmed}
        onAct={onAct}
        onDone={onDone}
      />
    )
  }
  const questions = parseStructuredAskQuestions(request)
  const planReq = parseStructuredPlanRequest(request)
  const isSubagent = isSubagentPermissionRequest(request)
  const [busy, setBusy] = useState(false)
  const [sendingBehavior, setSendingBehavior] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [resolvedAtMs, setResolvedAtMs] = useState(0)
  const [resolvedWarn, setResolvedWarn] = useState(false)
  const dismissedResolvedAtRef = useRef(0)
  const [receipt, setReceipt] = useState<PushApprovalReceipt | null>(null)
  const [tab, setTab] = useState(0)
  const [preview, setPreview] = useState(-1)
  const [drafts, setDrafts] = useState<Map<number, QuestionAnswerDraft>>(() => createQuestionDrafts())
  const [expandedFields, setExpandedFields] = useState<Set<number>>(() => new Set())
  const [denyNote, setDenyNote] = useState('')
  const [deadlineMs, setDeadlineMs] = useState(() => (isSubagent ? initialSubagentDeadlineMs(request, Date.now()) : 0))
  const [nowMs, setNowMs] = useState(() => Date.now())
  const expiredFiredRef = useRef(false)
  const mountedRef = useRef(true)
  const activeSubmitReleasesRef = useRef<Set<() => void>>(new Set())
  const submitKey = structuredPermSubmitKey(sessionId, request.id)
  const [sharedSubmitting, setSharedSubmitting] = useState(() => isStructuredPermSubmitting(submitKey))
  useEffect(() => {
    setSharedSubmitting(isStructuredPermSubmitting(submitKey))
    return subscribeStructuredPermSubmitting(submitKey, () => {
      setSharedSubmitting(isStructuredPermSubmitting(submitKey))
    })
  }, [submitKey])
  const anySubmitting = busy || sharedSubmitting
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      for (const rel of activeSubmitReleasesRef.current) rel()
      activeSubmitReleasesRef.current.clear()
    }
  }, [])
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone
  const onReceiptConfirmedRef = useRef(onReceiptConfirmed)
  onReceiptConfirmedRef.current = onReceiptConfirmed
  const liveReceiptCtxRef = useRef({ sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id })
  liveReceiptCtxRef.current = { sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id }

  const markResolved = (statusText: string, warn = false) => {
    const at = Date.now()
    dismissedResolvedAtRef.current = 0
    setResolvedStatus(statusText)
    setResolvedAtMs(at)
    setResolvedWarn(warn)
    setNowMs(at)
  }

  // Reset local card state whenever conversation, pane, agent session, or request id changes.
  useEffect(() => {
    for (const rel of activeSubmitReleasesRef.current) rel()
    activeSubmitReleasesRef.current.clear()
    const now = Date.now()
    setBusy(false)
    setSendingBehavior(null)
    setError('')
    setResolvedStatus('')
    setResolvedAtMs(0)
    setResolvedWarn(false)
    dismissedResolvedAtRef.current = 0
    setReceipt(null)
    setTab(0)
    setPreview(-1)
    setDrafts(createQuestionDrafts())
    setExpandedFields(new Set())
    setDenyNote('')
    setDeadlineMs(isSubagent ? initialSubagentDeadlineMs(request, now) : 0)
    setNowMs(now)
    expiredFiredRef.current = false
  }, [sessionId, pane, agentSession, request.id, isSubagent])

  useEffect(() => {
    if (!resolvedStatus || resolvedAtMs <= 0) return
    const waitMs = Math.max(0, resolvedAtMs + PERM_OUTCOME_TTL_MS - Date.now())
    const timer = window.setTimeout(() => setNowMs(Date.now()), waitMs + 50)
    return () => window.clearTimeout(timer)
  }, [resolvedStatus, resolvedAtMs])

  const matchingLocalReceipt =
    receipt &&
    receiptMatchesStructuredRequest(receipt, {
      sessionId,
      pane,
      agentSession,
      requestId: request.id,
      toolUseId: request.tool_use_id,
    })
      ? receipt
      : null
  const matchingExternalReceipt =
    externalReceipt &&
    receiptMatchesStructuredRequest(externalReceipt, {
      sessionId,
      pane,
      agentSession,
      requestId: request.id,
      toolUseId: request.tool_use_id,
    })
      ? externalReceipt
      : null
  const activeReceipt = matchingExternalReceipt ?? matchingLocalReceipt

  const remainingSec = isSubagent && deadlineMs > 0 ? remainingSubagentSeconds(deadlineMs, nowMs) : 0
  const subagentExpired = isSubagent && deadlineMs > 0 && !anySubmitting && remainingSec <= 0
  const controlsDisabled = busy || subagentExpired

  const fireSubagentTimeout = () => {
    if (expiredFiredRef.current) return
    expiredFiredRef.current = true
    if (claimStructuredPermTimeout(submitKey, deadlineMs)) {
      onDoneRef.current?.('timeout')
    }
  }

  useEffect(() => {
    if (!isSubagent || deadlineMs <= 0) return
    if (resolvedStatus || activeReceipt) {
      settleStructuredPermDeadline(submitKey, deadlineMs)
      return
    }
    if (expiredFiredRef.current) return
    const cur0 = Date.now()
    setNowMs(cur0)
    if (!anySubmitting && !isStructuredPermSubmitting(submitKey) && remainingSubagentSeconds(deadlineMs, cur0) <= 0) {
      fireSubagentTimeout()
      return
    }
    let exactTimer: number | undefined
    if (!anySubmitting) {
      const waitMs = deadlineMs - cur0
      if (waitMs > 0) {
        exactTimer = window.setTimeout(() => {
          const cur = Date.now()
          setNowMs(cur)
          if (!isStructuredPermSubmitting(submitKey) && remainingSubagentSeconds(deadlineMs, cur) <= 0) {
            fireSubagentTimeout()
          }
        }, waitMs)
      }
    }
    const timer = window.setInterval(() => {
      const cur = Date.now()
      setNowMs(cur)
      if (!anySubmitting && !isStructuredPermSubmitting(submitKey) && remainingSubagentSeconds(deadlineMs, cur) <= 0 && !expiredFiredRef.current) {
        fireSubagentTimeout()
      }
    }, 250)
    return () => {
      if (exactTimer !== undefined) window.clearTimeout(exactTimer)
      window.clearInterval(timer)
    }
  }, [isSubagent, deadlineMs, resolvedStatus, activeReceipt, anySubmitting, submitKey])

  const checkSubagentExpiredBeforeSubmit = (): boolean => {
    if (!isSubagent || deadlineMs <= 0) return false
    const now = Date.now()
    setNowMs(now)
    if (remainingSubagentSeconds(deadlineMs, now) <= 0) {
      if (!isStructuredPermSubmitting(submitKey)) {
        fireSubagentTimeout()
      }
      return true
    }
    return false
  }

  const releaseToTerminal = async () => {
    if (busy) return
    if (checkSubagentExpiredBeforeSubmit()) return
    const reqCtx = { ...liveReceiptCtxRef.current }
    const reqSubmitKey = structuredPermSubmitKey(reqCtx.sessionId, reqCtx.requestId)
    const releaseSubmit = beginStructuredPermSubmit(reqSubmitKey)
    activeSubmitReleasesRef.current.add(releaseSubmit)
    onAct?.()
    setBusy(true)
    setError('')
    try {
      const res = await api<PermissionReleaseResponse>('POST', `/api/sessions/${reqCtx.sessionId}/conversation/permission/release`, {
        request_id: reqCtx.requestId,
        ...(reqCtx.pane ? { pane: reqCtx.pane } : {}),
      })
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
      expiredFiredRef.current = true
      onDoneRef.current?.(res.resolved_by ?? 'to_terminal')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      if (e instanceof ApiError && e.code === 'already_resolved') {
        const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        if (by === 'terminal') {
          markResolved(t('permHook.alreadyTerminal'), false)
        } else if (by === 'corral') {
          markResolved(t('permHook.alreadyHere'), false)
        } else if (by === 'timeout') {
          markResolved(t('permHook.fallbackTimeout'), true)
        } else if (by === 'to_terminal') {
          markResolved(t('permHook.movedToTerminal'), true)
        } else {
          markResolved(t('permHook.fallbackReleased'), true)
        }
        settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
        expiredFiredRef.current = true
        onDoneRef.current?.(by || 'to_terminal')
      } else if (e instanceof ApiError && e.code === 'hook_unavailable') {
        setError(t('permHook.unavailable'))
        settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
        onDoneRef.current?.('disconnected')
      } else {
        setError(errorText(e))
      }
    } finally {
      activeSubmitReleasesRef.current.delete(releaseSubmit)
      releaseSubmit()
      if (mountedRef.current && sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) {
        setBusy(false)
        setNowMs(Date.now())
      }
    }
  }

  const subagentBar = isSubagent ? (
    <div className="convo-ask-sub-bar">
      <span className="convo-ask-sub-countdown" aria-live="off">
        {t('permHook.subagentCountdown', { n: remainingSec })}
      </span>
      <button
        type="button"
        className="btn btn-ghost btn-sm convo-ask-to-term"
        disabled={controlsDisabled}
        onClick={() => void releaseToTerminal()}
      >
        {t('permHook.moveToTerminal')}
      </button>
    </div>
  ) : null

  const submitDecision = async (body: {
    behavior: 'allow' | 'deny'
    message?: string
    answers?: ReturnType<typeof buildQuestionAnswersPayload>
    mode?: ExitPlanApproveMode
  }) => {
    if (busy) return
    if (checkSubagentExpiredBeforeSubmit()) return
    const reqCtx = { ...liveReceiptCtxRef.current }
    const reqSubmitKey = structuredPermSubmitKey(reqCtx.sessionId, reqCtx.requestId)
    const releaseSubmit = beginStructuredPermSubmit(reqSubmitKey)
    activeSubmitReleasesRef.current.add(releaseSubmit)
    onAct?.()
    setBusy(true)
    setSendingBehavior(body.behavior)
    setError('')
    try {
      const res = await api<PermissionDecideResponse>('POST', `/api/sessions/${reqCtx.sessionId}/conversation/permission`, {
        request_id: reqCtx.requestId,
        ...(reqCtx.pane ? { pane: reqCtx.pane } : {}),
        ...body,
      })
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
      if (res.receipt && receiptMatchesStructuredRequest(res.receipt, liveReceiptCtxRef.current)) {
        setReceipt(res.receipt)
        onReceiptConfirmedRef.current?.(res.receipt)
      }
      expiredFiredRef.current = true
      markResolved(t('permHook.answeredHere'), false)
      onDoneRef.current?.(res.resolved_by ?? 'corral')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      if (e instanceof ApiError && e.code === 'already_resolved') {
        const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        if (by === 'terminal') {
          markResolved(t('permHook.alreadyTerminal'), false)
        } else if (by === 'corral') {
          markResolved(t('permHook.alreadyHere'), false)
        } else if (by === 'timeout') {
          markResolved(t('permHook.fallbackTimeout'), true)
        } else if (by === 'to_terminal') {
          markResolved(t('permHook.movedToTerminal'), true)
        } else {
          markResolved(t('permHook.fallbackReleased'), true)
        }
        settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
        expiredFiredRef.current = true
        onDoneRef.current?.(by || 'closed')
      } else if (e instanceof ApiError && e.code === 'hook_unavailable') {
        setError(t('permHook.unavailable'))
        settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
        onDoneRef.current?.('disconnected')
      } else {
        setError(errorText(e))
      }
    } finally {
      activeSubmitReleasesRef.current.delete(releaseSubmit)
      releaseSubmit()
      if (mountedRef.current && sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) {
        setBusy(false)
        setSendingBehavior(null)
        setNowMs(Date.now())
      }
    }
  }

  if (activeReceipt) {
    return <ApprovalStatusRow text={formatReceiptText(activeReceipt, Date.now(), t, choiceText, relTime)} />
  }

  if (resolvedStatus) {
    const active =
      dismissedResolvedAtRef.current !== resolvedAtMs &&
      isLocalResolvedStatusActive(resolvedAtMs, { nowMs: Math.max(nowMs, Date.now()), latestEntryMs, agentRunning })
    if (!active) {
      if (resolvedAtMs > 0) dismissedResolvedAtRef.current = resolvedAtMs
      return null
    }
    return <ApprovalStatusRow text={resolvedStatus} warn={resolvedWarn} />
  }

  if (planReq) {
    return (
      <StructuredPlanCard
        request={request}
        planReq={planReq}
        busy={controlsDisabled}
        error={error}
        onAct={onAct}
        onSubmit={submitDecision}
        onRelease={releaseToTerminal}
      />
    )
  }

  if (questions) {
    const safeIdx = Math.min(tab, questions.length - 1)
    const curQ = questions[safeIdx]
    const curDraft = getQuestionDraft(drafts, safeIdx)
    const multiQuestion = questions.length > 1
    const allReady = areAllQuestionsAnswered(questions, drafts)
    const action = buildQuestionActionView(questions, safeIdx, (i) => isQuestionAnswered(questions[i], drafts.get(i)), t)

    const updateDraft = (index: number, next: QuestionAnswerDraft) => {
      setDrafts((prev) => setQuestionDraft(prev, index, next))
    }

    const pickSingle = (label: string) => {
      if (controlsDisabled) return
      const nextDrafts = setQuestionDraft(drafts, safeIdx, { selected: [label], text: '' })
      setDrafts(nextDrafts)
      if (!multiQuestion) {
        void submitDecision({
          behavior: 'allow',
          answers: buildQuestionAnswersPayload(questions, nextDrafts),
        })
        return
      }
      const nextUnanswered = findNextUnansweredQuestion(questions.length, safeIdx, (i) =>
        isQuestionAnswered(questions[i], nextDrafts.get(i)),
      )
      if (nextUnanswered >= 0) {
        setTab(nextUnanswered)
        setPreview(-1)
      }
    }

    const toggleMulti = (label: string) => {
      if (busy) return
      onAct?.()
      const has = curDraft.selected.includes(label)
      const selected = has ? curDraft.selected.filter((x) => x !== label) : [...curDraft.selected, label]
      updateDraft(safeIdx, { ...curDraft, selected })
    }

    const submitOwn = (text: string) => {
      if (busy) return
      const nextDrafts = setQuestionDraft(
        drafts,
        safeIdx,
        curQ.multiSelect ? { ...curDraft, text } : { selected: [], text },
      )
      setDrafts(nextDrafts)
      if (!multiQuestion && !curQ.multiSelect) {
        void submitDecision({
          behavior: 'allow',
          answers: buildQuestionAnswersPayload(questions, nextDrafts),
        })
        return
      }
      if (multiQuestion) {
        const nextUnanswered = findNextUnansweredQuestion(questions.length, safeIdx, (i) =>
          isQuestionAnswered(questions[i], nextDrafts.get(i)),
        )
        if (nextUnanswered >= 0) {
          setTab(nextUnanswered)
          setPreview(-1)
        }
      }
    }

    const subQuestionHeading = formatPermissionCardHeading(request, '', true, t)

    return (
      <div className="convo-ask is-new" role="group" aria-label={subQuestionHeading || t('convo.waiting', { agent: 'Claude Code' })} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        {subQuestionHeading && <div className="convo-ask-sub-heading">{subQuestionHeading}</div>}
        {subagentBar}
        <div className="convo-ask-structured">
          {multiQuestion && (
            <ol className="convo-ask-tabs" aria-label={t('ask.questions')}>
              {questions.map((q, i) => {
                const done = isQuestionAnswered(q, drafts.get(i))
                const tabLabel = questionTabLabel(q, i, t)
                return (
                  <li key={i} className={(i === safeIdx ? 'is-now ' : '') + (done ? 'is-done' : 'is-todo')} aria-current={i === safeIdx || undefined}>
                    <button
                      type="button"
                      className="link-btn"
                      title={tabLabel}
                      onClick={() => {
                        setTab(i)
                        setPreview(-1)
                      }}
                    >
                      {tabLabel}
                      <span className="sr-only">{' · ' + t(done ? 'ask.answered' : 'ask.unanswered')}</span>
                    </button>
                  </li>
                )
              })}
            </ol>
          )}
          <div className="convo-ask-q">{curQ.question}</div>
          {curQ.multiSelect && <p className="convo-ask-hint">{t('ask.many')}</p>}
          <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
            {curQ.options.map((o, i) => {
              const n = i + 1
              const selected = curDraft.selected.includes(o.label)
              return (
                <div key={i} className="convo-ask-opt-wrap">
                  <button
                    type="button"
                    className={'convo-ask-opt' + (selected ? ' is-ticked' : '')}
                    disabled={controlsDisabled}
                    aria-pressed={curQ.multiSelect || multiQuestion ? selected : undefined}
                    onClick={() => (curQ.multiSelect ? toggleMulti(o.label) : pickSingle(o.label))}
                  >
                    <span className={'convo-ask-key' + (curQ.multiSelect ? '' : ' is-num')} aria-hidden={curQ.multiSelect ? undefined : true}>
                      {curQ.multiSelect ? (selected ? '✓' : '') : n}
                    </span>
                    <span className="convo-ask-what">
                      <span className="convo-ask-label">{o.label}</span>
                      {o.description && <span className="convo-ask-desc">{o.description}</span>}
                    </span>
                  </button>
                  {o.preview && (
                    <button type="button" className="link-btn convo-ask-preview-btn" aria-expanded={preview === n} onClick={() => setPreview(preview === n ? -1 : n)}>
                      {t(preview === n ? 'ask.hidePreview' : 'ask.preview')}
                    </button>
                  )}
                  {o.preview && preview === n && <pre className="convo-pre convo-ask-preview">{o.preview}</pre>}
                </div>
              )
            })}
          </div>
          <OwnBox
            key={`${request.id}:${safeIdx}`}
            defaultValue={curDraft.text}
            label={t('own.answer')}
            goLabel={t('own.useThis')}
            busy={controlsDisabled}
            onTyped={onAct}
            onChange={
              multiQuestion || curQ.multiSelect
                ? (v) => {
                    setError('')
                    setDrafts((prev) => updateQuestionCustomDraft(prev, safeIdx, v, curQ.multiSelect))
                  }
                : undefined
            }
            onGo={submitOwn}
          />
        </div>
        <div className="convo-ask-more">
          {(curQ.multiSelect || multiQuestion) && (
            <button
              type="button"
              className="btn btn-primary convo-ask-go"
              title={action.kind === 'next' ? action.label : undefined}
              disabled={controlsDisabled || action.disabledWhenIdle}
              onClick={() => {
                if (controlsDisabled) return
                if (action.kind === 'next' && action.targetIndex >= 0) {
                  onAct?.()
                  setTab(action.targetIndex)
                  setPreview(-1)
                  return
                }
                if (allReady) {
                  const invalid = findInvalidQuestionCustomDraft(questions, drafts)
                  if (invalid) {
                    onAct?.()
                    setTab(invalid.index)
                    setPreview(-1)
                    setError(t('own.tooLong'))
                    return
                  }
                  void submitDecision({
                    behavior: 'allow',
                    answers: buildQuestionAnswersPayload(questions, drafts),
                  })
                }
              }}
            >
              <span className="convo-ask-go-label">{action.label}</span>
            </button>
          )}
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={controlsDisabled}
            onClick={() => void submitDecision({ behavior: 'deny' })}
          >
            {t('permHook.declineAnswer')}
          </button>
          {action.hint && (
            <span className={'convo-ask-progress' + (action.complete ? ' is-done' : '')} role="status">
              {action.hint}
            </span>
          )}
        </div>
      </div>
    )
  }

  // Ordinary tool approval card (allow / deny with optional message).
  const view = formatToolApprovalView(request, t)
  const approvalHeading = formatPermissionCardHeading(request, view.heading, false, t)
  const cleanNote = normalizeInlineText(denyNote).trim()
  const toggleFieldExpanded = (idx: number) => {
    setExpandedFields((prev) => {
      const next = new Set(prev)
      if (next.has(idx)) {
        next.delete(idx)
      } else {
        next.add(idx)
      }
      return next
    })
  }

  return (
    <div className="convo-ask is-new" role="group" aria-label={approvalHeading || t('convo.waiting', { agent: 'Claude Code' })} aria-busy={busy}>
      {error && (
        <p className="err convo-ask-err-top" role="alert">
          {error}
        </p>
      )}
      <div className="convo-ask-q">{approvalHeading}</div>
      {subagentBar}
      {(view.description || view.fields.length > 0) && (
        <div className="convo-ask-asked">
          {view.description && <p className="convo-ask-desc">{view.description}</p>}
          {view.fields.length > 0 && (
            <div className="convo-ask-fields">
              {view.fields.map((field, idx) => {
                const expanded = expandedFields.has(idx)
                const shownText = field.collapsible && !expanded ? field.preview : field.value
                return (
                  <div key={idx} className="convo-ask-field">
                    <div className="convo-ask-field-head">
                      <span className={'convo-ask-field-label' + (field.isRawLabel ? ' is-raw' : '')}>{field.label}</span>
                      {field.collapsible && (
                        <button
                          type="button"
                          className="link-btn convo-ask-expand-btn"
                          aria-expanded={expanded}
                          onClick={() => toggleFieldExpanded(idx)}
                        >
                          {expanded ? t('permHook.collapse') : t('permHook.showFull', { n: field.totalChars })}
                        </button>
                      )}
                    </div>
                    {field.code ? (
                      <pre className={'convo-pre convo-ask-block' + (expanded ? ' is-expanded' : '')}>{shownText}</pre>
                    ) : (
                      <p className="convo-ask-desc">{shownText}</p>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}
      <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
        <button
          type="button"
          className={'convo-ask-opt' + (busy && sendingBehavior === 'allow' ? ' is-sending' : '')}
          disabled={controlsDisabled}
          onClick={() => void submitDecision({ behavior: 'allow' })}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">1</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t('permHook.allow')}</span>
          </span>
          {busy && sendingBehavior === 'allow' && <span className="convo-ask-sending-tag">{t('reply.sendingChoice')}</span>}
        </button>
        <button
          type="button"
          className={'convo-ask-opt' + (busy && sendingBehavior === 'deny' ? ' is-sending' : '')}
          disabled={controlsDisabled}
          onClick={() => void submitDecision({ behavior: 'deny', ...(cleanNote ? { message: cleanNote } : {}) })}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">2</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t('permHook.deny')}</span>
          </span>
          {busy && sendingBehavior === 'deny' && <span className="convo-ask-sending-tag">{t('reply.sendingChoice')}</span>}
        </button>
      </div>
      <form
        className="convo-ask-text convo-ask-own convo-ask-amend"
        onSubmit={(e) => {
          e.preventDefault()
          if (!controlsDisabled && cleanNote) {
            void submitDecision({ behavior: 'deny', message: cleanNote })
          }
        }}
      >
        <input
          className="input"
          value={denyNote}
          maxLength={2000}
          disabled={controlsDisabled}
          placeholder={t('permHook.denyNotePlaceholder')}
          aria-label={t('permHook.denyNotePlaceholder')}
          autoCapitalize="none"
          autoCorrect="off"
          onChange={(e) => {
            const v = normalizeInlineText(e.target.value)
            setDenyNote(v)
            if (v.trim()) onAct?.()
          }}
        />
        <div className="convo-ask-amend-acts">
          <button type="submit" className="btn" disabled={controlsDisabled || !cleanNote}>
            {t('permHook.denyWithNote')}
          </button>
        </div>
      </form>
    </div>
  )
}

export function StructuredPermissionStack({
  sessionId,
  pane,
  agentSession,
  requests,
  receipts,
  latestEntryMs,
  agentRunning,
  onReceiptConfirmed,
  onAct,
  onDone,
}: {
  sessionId: string
  pane?: string
  agentSession?: string
  requests: readonly ConvoPermissionRequest[]
  receipts?: readonly PushApprovalReceipt[]
  latestEntryMs?: number
  agentRunning?: boolean
  onReceiptConfirmed?: (receipt: PushApprovalReceipt) => void
  onAct?: () => void
  onDone?: (requestId: string, resolvedBy?: string, ctx?: { sessionId: string; pane?: string; agentSession?: string }) => void
}) {
  if (requests.length === 0) return null
  const receiptFor = (req: ConvoPermissionRequest) =>
    receipts?.find((r) => receiptMatchesStructuredRequest(r, { sessionId, pane, agentSession, requestId: req.id, toolUseId: req.tool_use_id })) ?? null
  const cardKey = (id: string) => `${sessionId}:${pane ?? ''}:${agentSession ?? ''}:${id}`
  const doneCtx = { sessionId, pane, agentSession }
  // Always use the same wrapper tree for 1 or N cards so adding/removing sibling
  // cards within the same session never unmounts an in-flight card or drops its RPC.
  return (
    <div className="convo-ask-stack">
      {requests.map((req) => (
        <StructuredPermissionCard
          key={cardKey(req.id)}
          sessionId={sessionId}
          pane={pane}
          agentSession={agentSession}
          request={req}
          externalReceipt={receiptFor(req)}
          latestEntryMs={latestEntryMs}
          agentRunning={agentRunning}
          onReceiptConfirmed={onReceiptConfirmed}
          onAct={onAct}
          onDone={(resolvedBy) => onDone?.(req.id, resolvedBy, doneCtx)}
        />
      ))}
    </div>
  )
}
