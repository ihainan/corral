import { useContext, useEffect, useRef, useState } from 'react'
import { api, ApiError, errorText } from '../api'
import { getLang, relTime, t } from '../i18n'
import { formatReceiptText, receiptMatchesStructuredRequest } from './approvalReceiptLogic'
import { OwnBox } from './askCard'
import { choiceText } from './askText'
import type { ConvoPermissionRequest } from './conversation'
import type { PushApprovalReceipt } from './pushEventsLogic'
import { ShowTerminal } from './showTerminal'
import {
  areAllCodexQuestionsAnswered,
  buildCodexQuestionAnswersPayload,
  buildElicitationFormPayload,
  classifyCodexPermSubmitError,
  codexDecisionHintKey,
  codexDecisionNeedsConfirm,
  codexFileChangeAllowsQuickApprove,
  codexPermDeadlineMs,
  codexQuestionDraftKey,
  formatCodexFilePath,
  hasEdgeWhitespace,
  initialElicitationFormValues,
  invalidElicitationFieldLabels,
  isCodexQuestionAnswered,
  parseCodexCommandRequest,
  parseCodexElicitationRequest,
  parseCodexFileChangeRequest,
  parseCodexPermissionsRequest,
  parseCodexQuestions,
  type CodexDecisionBehavior,
  type CodexDecisionOption,
} from './codexPermLogic'
import {
  beginStructuredPermSubmit,
  buildApprovalField,
  buildQuestionActionView,
  claimStructuredPermTimeout,
  createQuestionDrafts,
  findInvalidQuestionCustomDraft,
  findNextUnansweredQuestion,
  getQuestionDraft,
  isLocalResolvedStatusActive,
  isStructuredPermSubmitting,
  MAX_OWN_ANSWER_RUNES,
  MAX_SECRET_ANSWER_RUNES,
  PERM_OUTCOME_TTL_MS,
  questionTabLabel,
  sameStructuredCardCtx,
  setQuestionDraft,
  settleStructuredPermDeadline,
  structuredPermSubmitKey,
  subscribeStructuredPermSubmitting,
  updateQuestionCustomDraft,
  type QuestionAnswerDraft,
} from './structuredPermLogic'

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

export function CodexPermissionCard({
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
}: {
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
}) {
  const showTerminal = useContext(ShowTerminal)
  const commandView = parseCodexCommandRequest(request)
  const fileChangeView = parseCodexFileChangeRequest(request)
  const questions = parseCodexQuestions(request)
  const permissionsView = parseCodexPermissionsRequest(request)
  const elicitationView = parseCodexElicitationRequest(request)

  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [resolvedAtMs, setResolvedAtMs] = useState(0)
  const [resolvedWarn, setResolvedWarn] = useState(false)
  const dismissedResolvedAtRef = useRef(0)
  const doneFiredRef = useRef(false)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [receipt, setReceipt] = useState<PushApprovalReceipt | null>(null)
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
  const [deadlineMs, setDeadlineMs] = useState(() => codexPermDeadlineMs(request, Date.now()))
  const [expired, setExpired] = useState(() => {
    const dl = codexPermDeadlineMs(request, Date.now())
    return dl > 0 && Date.now() >= dl
  })
  const [tab, setTab] = useState(0)
  const [drafts, setDrafts] = useState<Map<number, QuestionAnswerDraft>>(() => createQuestionDrafts())
  const [secretDrafts, setSecretDrafts] = useState<Record<number, string>>({})
  const [expandedKeys, setExpandedKeys] = useState<Set<string>>(() => new Set())
  const [confirmBehavior, setConfirmBehavior] = useState<CodexDecisionBehavior | null>(null)
  const [formValues, setFormValues] = useState<Record<string, string | boolean>>(() =>
    elicitationView?.simple ? initialElicitationFormValues(elicitationView.fields) : {},
  )

  const matchingExternal =
    externalReceipt &&
    receiptMatchesStructuredRequest(externalReceipt, { sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id })
      ? externalReceipt
      : null
  const matchingLocal =
    receipt && receiptMatchesStructuredRequest(receipt, { sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id })
      ? receipt
      : null
  const activeReceipt = matchingExternal ?? matchingLocal

  useEffect(() => {
    for (const rel of activeSubmitReleasesRef.current) rel()
    activeSubmitReleasesRef.current.clear()
    const now = Date.now()
    setBusy(false)
    setError('')
    const dl = codexPermDeadlineMs(request, now)
    setDeadlineMs(dl)
    setExpired(false)
    setResolvedStatus('')
    setResolvedAtMs(0)
    setResolvedWarn(false)
    dismissedResolvedAtRef.current = 0
    doneFiredRef.current = false
    setNowMs(now)
    setReceipt(null)
    setTab(0)
    setDrafts(createQuestionDrafts())
    setSecretDrafts({})
    setExpandedKeys(new Set())
    setConfirmBehavior(null)
    const ev = parseCodexElicitationRequest(request)
    setFormValues(ev?.simple ? initialElicitationFormValues(ev.fields) : {})
  }, [sessionId, pane, agentSession, request.id, request.expires_at_ms, request.remaining_ms])

  const fireTimeout = () => {
    if (doneFiredRef.current || isStructuredPermSubmitting(submitKey)) return
    const expiredAt = Date.now()
    doneFiredRef.current = true
    setExpired(true)
    setResolvedStatus(t('permHook.alreadyElsewhereOrExpired'))
    setResolvedAtMs(expiredAt)
    setResolvedWarn(true)
    setNowMs(expiredAt)
    if (claimStructuredPermTimeout(submitKey, deadlineMs)) {
      onDoneRef.current?.('timeout')
    }
  }

  useEffect(() => {
    if (deadlineMs <= 0) return
    if (resolvedStatus || activeReceipt) {
      settleStructuredPermDeadline(submitKey, deadlineMs)
      return
    }
    if (expired || anySubmitting || doneFiredRef.current) return
    const now = Date.now()
    const waitMs = deadlineMs - now
    if (waitMs <= 0) {
      fireTimeout()
      return
    }
    const timer = window.setTimeout(fireTimeout, waitMs)
    return () => window.clearTimeout(timer)
  }, [deadlineMs, expired, resolvedStatus, activeReceipt, anySubmitting, submitKey])

  useEffect(() => {
    if (!resolvedStatus || resolvedAtMs <= 0) return
    const waitMs = Math.max(0, resolvedAtMs + PERM_OUTCOME_TTL_MS - Date.now())
    const timer = window.setTimeout(() => setNowMs(Date.now()), waitMs + 50)
    return () => window.clearTimeout(timer)
  }, [resolvedStatus, resolvedAtMs])

  const controlsDisabled = busy || expired

  const toggleExpand = (key: string) => {
    setExpandedKeys((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const handleActionError = (e: unknown, reqSubmitKey?: string) => {
    if (e instanceof ApiError) {
      const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
      const action = classifyCodexPermSubmitError(e.code, by)
      if (action.collapse && action.statusKey) {
        const at = Date.now()
        dismissedResolvedAtRef.current = 0
        if (reqSubmitKey) settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
        doneFiredRef.current = true
        setResolvedStatus(t(action.statusKey))
        setResolvedAtMs(at)
        setResolvedWarn(by !== 'corral' && by !== 'terminal')
        setNowMs(at)
        onDoneRef.current?.(action.doneReason ?? 'closed')
        return
      }
      if (action.errorKey) {
        setError(t(action.errorKey))
        if (action.doneReason) {
          if (reqSubmitKey) settleStructuredPermDeadline(reqSubmitKey, deadlineMs)
          doneFiredRef.current = true
          onDoneRef.current?.(action.doneReason)
        }
        return
      }
    }
    setError(errorText(e))
  }

  const submitDecision = async (body: {
    behavior: CodexDecisionBehavior
    answers?: ReturnType<typeof buildCodexQuestionAnswersPayload>
    form_values?: Record<string, unknown>
  }) => {
    if (controlsDisabled) return
    if (deadlineMs > 0 && Date.now() >= deadlineMs) {
      fireTimeout()
      return
    }
    const reqCtx = { ...liveReceiptCtxRef.current }
    const reqSubmitKey = structuredPermSubmitKey(reqCtx.sessionId, reqCtx.requestId)
    const releaseSubmit = beginStructuredPermSubmit(reqSubmitKey)
    activeSubmitReleasesRef.current.add(releaseSubmit)
    onAct?.()
    setBusy(true)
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
      const at = Date.now()
      dismissedResolvedAtRef.current = 0
      doneFiredRef.current = true
      setResolvedStatus(t('permHook.answeredHere'))
      setResolvedAtMs(at)
      setResolvedWarn(false)
      setNowMs(at)
      onDoneRef.current?.(res.resolved_by ?? 'corral')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      handleActionError(e, reqSubmitKey)
    } finally {
      activeSubmitReleasesRef.current.delete(releaseSubmit)
      releaseSubmit()
      if (mountedRef.current && sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) {
        setBusy(false)
      }
    }
  }

  const releaseToTerminal = async () => {
    if (controlsDisabled) return
    if (deadlineMs > 0 && Date.now() >= deadlineMs) {
      fireTimeout()
      return
    }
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
      doneFiredRef.current = true
      onDoneRef.current?.(res.resolved_by ?? 'to_terminal')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) return
      handleActionError(e, reqSubmitKey)
    } finally {
      activeSubmitReleasesRef.current.delete(releaseSubmit)
      releaseSubmit()
      if (mountedRef.current && sameStructuredCardCtx(reqCtx, liveReceiptCtxRef.current)) {
        setBusy(false)
      }
    }
  }

  if (activeReceipt) {
    return (
      <div className="convo-ask-receipt" role="status">
        <svg className="convo-ask-receipt-ic" width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
          <circle cx="8" cy="8" r="6.25" stroke="currentColor" strokeWidth="1.5" />
          <path d="M5.2 8.2l1.9 1.9 3.7-4" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
        <span>{formatReceiptText(activeReceipt, Date.now(), t, choiceText, relTime)}</span>
      </div>
    )
  }

  if (resolvedStatus) {
    const active =
      dismissedResolvedAtRef.current !== resolvedAtMs &&
      isLocalResolvedStatusActive(resolvedAtMs, { nowMs: Math.max(nowMs, Date.now()), latestEntryMs, agentRunning })
    if (!active) {
      if (resolvedAtMs > 0) dismissedResolvedAtRef.current = resolvedAtMs
      return null
    }
    return (
      <div className={resolvedWarn ? 'convo-ask-receipt is-warn' : 'convo-ask-receipt'} role="status">
        {resolvedWarn ? (
          <svg className="convo-ask-receipt-ic" width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
            <circle cx="8" cy="8" r="6.25" stroke="currentColor" strokeWidth="1.5" />
            <path d="M8 4.8v3.7" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
            <circle cx="8" cy="11.2" r="0.85" fill="currentColor" />
          </svg>
        ) : (
          <svg className="convo-ask-receipt-ic" width="14" height="14" viewBox="0 0 16 16" fill="none" aria-hidden="true">
            <circle cx="8" cy="8" r="6.25" stroke="currentColor" strokeWidth="1.5" />
            <path d="M5.2 8.2l1.9 1.9 3.7-4" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        )}
        <span>{resolvedStatus}</span>
      </div>
    )
  }

  const renderDecisionButtons = (decisions: readonly CodexDecisionOption[]) =>
    decisions.map((opt, idx) => {
      const risky = codexDecisionNeedsConfirm(opt.behavior)
      const armed = risky && confirmBehavior === opt.behavior
      const hintKey = codexDecisionHintKey(opt.behavior, armed)
      return (
        <button
          key={opt.behavior}
          type="button"
          className={'convo-ask-opt' + (armed ? ' is-confirm' : '')}
          disabled={controlsDisabled}
          onClick={() => {
            if (controlsDisabled) return
            if (risky && !armed) {
              onAct?.()
              setConfirmBehavior(opt.behavior)
              return
            }
            setConfirmBehavior(null)
            void submitDecision({ behavior: opt.behavior })
          }}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">{idx + 1}</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t(opt.labelKey)}</span>
            {hintKey && <span className="convo-ask-desc is-lasting">{t(hintKey)}</span>}
          </span>
        </button>
      )
    })

  // 1. Command execution approval
  if (commandView) {
    const cmdField = commandView.command ? buildApprovalField('command', t('permHook.field.command'), commandView.command, true) : null
    const cmdExpanded = expandedKeys.has('command')
    return (
      <div className="convo-ask is-new" role="group" aria-label={t('permHook.codex.commandTitle')} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{t('permHook.codex.commandTitle')}</div>
        <div className="convo-ask-asked">
          {commandView.reason && <p className="convo-ask-desc">{commandView.reason}</p>}
          <div className="convo-ask-fields">
            {commandView.cwd && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.cwd')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{commandView.cwd}</pre>
              </div>
            )}
            {cmdField && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{cmdField.label}</span>
                  {cmdField.collapsible && (
                    <button
                      type="button"
                      className="link-btn convo-ask-expand-btn"
                      aria-expanded={cmdExpanded}
                      onClick={() => toggleExpand('command')}
                    >
                      {cmdExpanded ? t('permHook.collapse') : t('permHook.showFull', { n: cmdField.totalChars })}
                    </button>
                  )}
                </div>
                <pre className={'convo-pre convo-ask-block' + (cmdExpanded ? ' is-expanded' : '')}>
                  {cmdField.collapsible && !cmdExpanded ? cmdField.preview : cmdField.value}
                </pre>
              </div>
            )}
            {commandView.networkHost && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.network')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{commandView.networkHost}</pre>
              </div>
            )}
          </div>
        </div>
        <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
          {renderDecisionButtons(commandView.decisions)}
        </div>
        {commandView.fallbackOnly && (
          <div className="convo-ask-more">
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void releaseToTerminal()}
            >
              {t('permHook.handleInTerminal')}
            </button>
          </div>
        )}
      </div>
    )
  }

  // 2. File change approval
  if (fileChangeView) {
    const isZh = getLang() === 'zh-CN'
    const omittedKB =
      fileChangeView.originalBytes && fileChangeView.originalBytes > 0
        ? Math.max(1, Math.round(fileChangeView.originalBytes / 1024))
        : 0
    const diffOmittedNotice = isZh
      ? omittedKB > 0
        ? `改动太大，差异没有显示，已停用网页直接批准，请到终端查看处理（原始大小约 ${omittedKB} KB）。`
        : '改动太大，差异没有显示，已停用网页直接批准，请到终端查看处理。'
      : omittedKB > 0
        ? `Changes are too large to display diffs; direct web approval is disabled — review in the terminal (~${omittedKB} KB).`
        : 'Changes are too large to display diffs; direct web approval is disabled — review in the terminal.'
    const viewInTerminalLabel = isZh ? '在终端查看' : 'View in terminal'
    const visibleDecisions = codexFileChangeAllowsQuickApprove(fileChangeView)
      ? fileChangeView.decisions
      : fileChangeView.decisions.filter((d) => d.behavior !== 'allow' && d.behavior !== 'allow_session')
    return (
      <div className="convo-ask is-new" role="group" aria-label={t('permHook.codex.fileChangeTitle')} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{t('permHook.codex.fileChangeTitle')}</div>
        {fileChangeView.diffOmitted && (
          <p className="reply-changed" role="alert">
            {diffOmittedNotice}
          </p>
        )}
        <div className="convo-ask-asked">
          {fileChangeView.reason && <p className="convo-ask-desc">{fileChangeView.reason}</p>}
          <div className="convo-ask-fields">
            {fileChangeView.grantRoot && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.grantRoot')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{fileChangeView.grantRoot}</pre>
              </div>
            )}
            {fileChangeView.files.length > 0 && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.files')}</span>
                </div>
                {fileChangeView.files.map((f, idx) => {
                  const key = `file:${idx}`
                  const diffField = f.diff ? buildApprovalField(key, formatCodexFilePath(f.path), f.diff, true) : null
                  const expanded = expandedKeys.has(key)
                  const kindLabel =
                    f.kind === 'add'
                      ? t('permHook.codex.fileAdd')
                      : f.kind === 'delete'
                        ? t('permHook.codex.fileDelete')
                        : t('permHook.codex.fileUpdate')
                  const formattedPath = formatCodexFilePath(f.path)
                  const formattedMove = f.movePath ? formatCodexFilePath(f.movePath) : ''
                  const pathText = formattedMove ? `${formattedPath} → ${formattedMove}` : formattedPath
                  const preserveSpaces = hasEdgeWhitespace(f.path) || (!!f.movePath && hasEdgeWhitespace(f.movePath))
                  return (
                    <div key={key} className="convo-ask-field">
                      <div className="convo-ask-field-head">
                        <span
                          className="convo-ask-field-label is-raw"
                          style={preserveSpaces ? { whiteSpace: 'pre-wrap' } : undefined}
                        >
                          {`${kindLabel} · ${pathText}`}
                        </span>
                        {diffField && (
                          <button
                            type="button"
                            className="link-btn convo-ask-expand-btn"
                            aria-expanded={expanded}
                            onClick={() => toggleExpand(key)}
                          >
                            {expanded ? t('permHook.collapse') : t('permHook.showFull', { n: diffField.totalChars })}
                          </button>
                        )}
                      </div>
                      {diffField && expanded && (
                        <pre className="convo-pre convo-ask-block is-expanded">{diffField.value}</pre>
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>
        <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
          {renderDecisionButtons(visibleDecisions)}
        </div>
        {fileChangeView.diffOmitted && (
          <div className="convo-ask-more">
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => {
                if (showTerminal) showTerminal()
                else void releaseToTerminal()
              }}
            >
              {viewInTerminalLabel}
            </button>
          </div>
        )}
      </div>
    )
  }

  // 3. Questions (item/tool/requestUserInput, 1–3 questions)
  if (questions) {
    const safeIdx = Math.min(tab, questions.length - 1)
    const curQ = questions[safeIdx]
    const curDraft = getQuestionDraft(drafts, safeIdx)
    const multiQuestion = questions.length > 1
    const allReady = areAllCodexQuestionsAnswered(questions, drafts)
    const action = buildQuestionActionView(questions, safeIdx, (i) => isCodexQuestionAnswered(drafts.get(i)), t)

    const curSecretText = secretDrafts[safeIdx] ?? ''
    const advanceOrSubmit = (nextDrafts: Map<number, QuestionAnswerDraft>) => {
      setDrafts(nextDrafts)
      if (!multiQuestion) {
        void submitDecision({
          behavior: 'allow',
          answers: buildCodexQuestionAnswersPayload(questions, nextDrafts),
        })
        return
      }
      const nextUnanswered = findNextUnansweredQuestion(questions.length, safeIdx, (i) =>
        isCodexQuestionAnswered(nextDrafts.get(i)),
      )
      if (nextUnanswered >= 0) {
        setTab(nextUnanswered)
      }
    }

    const pickOption = (label: string) => {
      if (controlsDisabled) return
      advanceOrSubmit(setQuestionDraft(drafts, safeIdx, { selected: [label], text: '' }))
    }

    const submitOwn = (text: string) => {
      if (controlsDisabled) return
      const clean = text.trim()
      if (!clean) return
      const maxRunes = curQ.isSecret ? MAX_SECRET_ANSWER_RUNES : MAX_OWN_ANSWER_RUNES
      if ([...clean].length > maxRunes) {
        setError(t('own.tooLong'))
        return
      }
      setError('')
      advanceOrSubmit(setQuestionDraft(drafts, safeIdx, { selected: [], text: clean }))
    }

    return (
      <div className="convo-ask is-new" role="group" aria-label={t('convo.waiting', { agent: 'Codex' })} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-structured">
          {multiQuestion && (
            <ol className="convo-ask-tabs" aria-label={t('ask.questions')}>
              {questions.map((q, i) => {
                const done = isCodexQuestionAnswered(drafts.get(i))
                const tabTitle = questionTabLabel(q, i, t)
                return (
                  <li key={q.id} className={(i === safeIdx ? 'is-now ' : '') + (done ? 'is-done' : 'is-todo')} aria-current={i === safeIdx || undefined}>
                    <button
                      type="button"
                      className="link-btn"
                      title={tabTitle}
                      onClick={() => {
                        setTab(i)
                      }}
                    >
                      {tabTitle}
                      <span className="sr-only">{' · ' + t(done ? 'ask.answered' : 'ask.unanswered')}</span>
                    </button>
                  </li>
                )
              })}
            </ol>
          )}
          <div className="convo-ask-q">{curQ.question}</div>
          {curQ.options.length > 0 && (
            <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
              {curQ.options.map((o, i) => {
                const selected = curDraft.selected.includes(o.label)
                return (
                  <div key={i} className="convo-ask-opt-wrap">
                    <button
                      type="button"
                      className={'convo-ask-opt' + (selected ? ' is-ticked' : '')}
                      disabled={controlsDisabled}
                      aria-pressed={multiQuestion ? selected : undefined}
                      onClick={() => pickOption(o.label)}
                    >
                      <span className="convo-ask-key is-num" aria-hidden="true">{i + 1}</span>
                      <span className="convo-ask-what">
                        <span className="convo-ask-label">{o.label}</span>
                        {o.description && <span className="convo-ask-desc">{o.description}</span>}
                      </span>
                    </button>
                  </div>
                )
              })}
            </div>
          )}
          {curQ.isSecret ? (
            <form
              key={codexQuestionDraftKey(request.id, curQ.id, safeIdx)}
              className="convo-ask-text convo-ask-own convo-ask-amend"
              onSubmit={(e) => {
                e.preventDefault()
                submitOwn(curSecretText)
              }}
            >
              <input
                type="password"
                className="input"
                value={curSecretText}
                maxLength={4000}
                disabled={controlsDisabled}
                placeholder={t('permHook.codex.secretPlaceholder')}
                aria-label={t('permHook.codex.secretPlaceholder')}
                autoComplete="off"
                onChange={(e) => {
                  const val = e.target.value
                  setError('')
                  setSecretDrafts((prev) => ({ ...prev, [safeIdx]: val }))
                  if (multiQuestion) {
                    setDrafts((prev) => updateQuestionCustomDraft(prev, safeIdx, val, false))
                  }
                  if (val.trim()) onAct?.()
                }}
              />
              <div className="convo-ask-amend-acts">
                <button
                  type="submit"
                  className="btn btn-primary"
                  disabled={controlsDisabled || !curSecretText.trim() || [...curSecretText.trim()].length > MAX_SECRET_ANSWER_RUNES}
                >
                  {multiQuestion ? t('own.useThis') : t('permHook.submitAnswers')}
                </button>
              </div>
              {[...curSecretText.trim()].length > MAX_SECRET_ANSWER_RUNES && (
                <p className="convo-ask-hint is-warn">{t('own.tooLong')}</p>
              )}
            </form>
          ) : (
            (curQ.isOther || curQ.options.length === 0) && (
              <OwnBox
                key={codexQuestionDraftKey(request.id, curQ.id, safeIdx)}
                keep={codexQuestionDraftKey(request.id, curQ.id, safeIdx)}
                defaultValue={curDraft.text}
                label={t('own.answer')}
                goLabel={t('own.useThis')}
                busy={controlsDisabled}
                onTyped={onAct}
                onChange={
                  multiQuestion
                    ? (v) => {
                        setError('')
                        setDrafts((prev) => updateQuestionCustomDraft(prev, safeIdx, v, false))
                      }
                    : undefined
                }
                onGo={submitOwn}
              />
            )
          )}
        </div>
        <div className="convo-ask-more">
          {multiQuestion && (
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
                  return
                }
                if (allReady) {
                  const invalid = findInvalidQuestionCustomDraft(questions, drafts)
                  if (invalid) {
                    onAct?.()
                    setTab(invalid.index)
                    setError(t('own.tooLong'))
                    return
                  }
                  void submitDecision({
                    behavior: 'allow',
                    answers: buildCodexQuestionAnswersPayload(questions, drafts),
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
            onClick={() => void submitDecision({ behavior: 'cancel' })}
          >
            {t('permHook.cancelTurn')}
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={controlsDisabled}
            onClick={() => void releaseToTerminal()}
          >
            {t('permHook.handleInTerminal')}
          </button>
          {multiQuestion && action.hint && (
            <span className={'convo-ask-progress' + (action.complete ? ' is-done' : '')} role="status">
              {action.hint}
            </span>
          )}
        </div>
      </div>
    )
  }

  // 4. Permissions approval (item/permissions/requestApproval)
  if (permissionsView) {
    return (
      <div className="convo-ask is-new" role="group" aria-label={t('permHook.codex.permissionsTitle')} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{t('permHook.codex.permissionsTitle')}</div>
        <div className="convo-ask-asked">
          {permissionsView.reason && <p className="convo-ask-desc">{permissionsView.reason}</p>}
          <div className="convo-ask-fields">
            {permissionsView.cwd && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.cwd')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{permissionsView.cwd}</pre>
              </div>
            )}
            {permissionsView.networkEnabled !== undefined && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.network')}</span>
                </div>
                <p className="convo-ask-desc">{permissionsView.networkEnabled ? t('permHook.yes') : t('permHook.no')}</p>
              </div>
            )}
            {permissionsView.readPaths.length > 0 && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.fsRead')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{permissionsView.readPaths.join('\n')}</pre>
              </div>
            )}
            {permissionsView.writePaths.length > 0 && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.fsWrite')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{permissionsView.writePaths.join('\n')}</pre>
              </div>
            )}
            {permissionsView.otherEntries.length > 0 && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.codex.fsEntries')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{permissionsView.otherEntries.join('\n')}</pre>
              </div>
            )}
          </div>
        </div>
        <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
          {renderDecisionButtons(permissionsView.decisions)}
        </div>
      </div>
    )
  }

  // 5. MCP Server elicitation (simple form vs complex -> "在终端处理")
  if (elicitationView) {
    const title = elicitationView.serverName
      ? t('permHook.codex.elicitationTitle', { server: elicitationView.serverName })
      : t('permHook.codex.elicitationTitleAnon')

    if (elicitationView.complex) {
      return (
        <div className="convo-ask is-new" role="group" aria-label={title} aria-busy={busy}>
          {error && (
            <p className="err convo-ask-err-top" role="alert">
              {error}
            </p>
          )}
          <div className="convo-ask-q">{title}</div>
          <div className="convo-ask-asked">
            {elicitationView.message && <p className="convo-ask-desc">{elicitationView.message}</p>}
            {elicitationView.url && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.field.url')}</span>
                </div>
                <pre className="convo-pre convo-ask-block">{elicitationView.url}</pre>
              </div>
            )}
            <p className="convo-ask-hint">{t('permHook.codex.complexElicitationHint')}</p>
          </div>
          <div className="convo-ask-more">
            <button
              type="button"
              className="btn btn-primary convo-ask-go"
              disabled={controlsDisabled}
              onClick={() => void releaseToTerminal()}
            >
              {t('permHook.handleInTerminal')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void submitDecision({ behavior: 'deny' })}
            >
              {t('permHook.deny')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void submitDecision({ behavior: 'cancel' })}
            >
              {t('permHook.cancelTurn')}
            </button>
          </div>
        </div>
      )
    }

    const built = buildElicitationFormPayload(elicitationView.fields, formValues)
    const invalidLabels = built.valid ? [] : invalidElicitationFieldLabels(elicitationView.fields, formValues)
    return (
      <div className="convo-ask is-new" role="group" aria-label={title} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{title}</div>
        <form
          className="convo-ask-asked"
          onSubmit={(e) => {
            e.preventDefault()
            if (!controlsDisabled && built.valid) {
              void submitDecision({ behavior: 'allow', form_values: built.payload })
            }
          }}
        >
          {elicitationView.message && <p className="convo-ask-desc">{elicitationView.message}</p>}
          {elicitationView.fields.length > 0 && (
            <div className="convo-ask-fields">
              {elicitationView.fields.map((f) => {
                const label = (f.title || f.name) + (f.required ? ' *' : '')
                const cur = formValues[f.name]
                const selectedEnumIdx =
                  f.type === 'enum' && f.options && typeof cur === 'string'
                    ? f.options.findIndex((o) => o.value === cur)
                    : -1
                return (
                  <div key={f.name} className="convo-ask-field">
                    {f.type === 'boolean' ? (
                      <label className="convo-ask-check">
                        <input
                          type="checkbox"
                          checked={Boolean(cur)}
                          disabled={controlsDisabled}
                          onChange={(e) => {
                            onAct?.()
                            setFormValues((prev) => ({ ...prev, [f.name]: e.target.checked }))
                          }}
                        />
                        <span>{label}</span>
                      </label>
                    ) : (
                      <>
                        <label className="convo-ask-field-label" htmlFor={`cx-elicit-${request.id}-${f.name}`}>
                          {label}
                        </label>
                        {f.type === 'enum' && f.options ? (
                          <select
                            id={`cx-elicit-${request.id}-${f.name}`}
                            className="input"
                            value={selectedEnumIdx >= 0 ? String(selectedEnumIdx) : ''}
                            disabled={controlsDisabled}
                            onChange={(e) => {
                              onAct?.()
                              const rawIdx = e.target.value
                              setFormValues((prev) => {
                                const next = { ...prev }
                                if (rawIdx === '') {
                                  delete next[f.name]
                                } else {
                                  const opt = f.options?.[Number(rawIdx)]
                                  if (opt) next[f.name] = opt.value
                                }
                                return next
                              })
                            }}
                          >
                            <option value="">{t('permHook.codex.selectPlaceholder')}</option>
                            {f.options.map((o, idx) => (
                              <option key={idx} value={String(idx)}>
                                {o.label}
                              </option>
                            ))}
                          </select>
                        ) : (
                          <input
                            id={`cx-elicit-${request.id}-${f.name}`}
                            type={f.type === 'number' || f.type === 'integer' ? 'number' : f.format === 'email' ? 'email' : f.format === 'uri' ? 'url' : f.format === 'date' ? 'date' : 'text'}
                            step={f.type === 'integer' ? 1 : 'any'}
                            min={f.minimum}
                            max={f.maximum}
                            className="input"
                            value={typeof cur === 'string' ? cur : ''}
                            disabled={controlsDisabled}
                            onChange={(e) => {
                              onAct?.()
                              setFormValues((prev) => ({ ...prev, [f.name]: e.target.value }))
                            }}
                          />
                        )}
                      </>
                    )}
                    {f.description && <p className="convo-ask-desc">{f.description}</p>}
                  </div>
                )
              })}
            </div>
          )}
          <div className="convo-ask-more">
            <button type="submit" className="btn btn-primary convo-ask-go" disabled={controlsDisabled || !built.valid}>
              {t('permHook.allow')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void submitDecision({ behavior: 'deny' })}
            >
              {t('permHook.deny')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void submitDecision({ behavior: 'cancel' })}
            >
              {t('permHook.cancelTurn')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={controlsDisabled}
              onClick={() => void releaseToTerminal()}
            >
              {t('permHook.handleInTerminal')}
            </button>
            {!built.valid && invalidLabels.length > 0 && (
              <span className="convo-ask-progress" role="status">
                {t('permHook.codex.completeRequired', { missing: invalidLabels.join(t('ask.listSep')) })}
              </span>
            )}
          </div>
        </form>
      </div>
    )
  }

  // Fallback for unrecognized Codex tool payloads: offer "在终端处理".
  return (
    <div className="convo-ask is-new" role="group" aria-label={t('convo.waiting', { agent: 'Codex' })} aria-busy={busy}>
      {error && (
        <p className="err convo-ask-err-top" role="alert">
          {error}
        </p>
      )}
      <div className="convo-ask-q">{t('permHook.codex.fallbackTitle')}</div>
      <div className="convo-ask-more">
        <button type="button" className="btn btn-primary convo-ask-go" disabled={controlsDisabled} onClick={() => void releaseToTerminal()}>
          {t('permHook.handleInTerminal')}
        </button>
      </div>
    </div>
  )
}
