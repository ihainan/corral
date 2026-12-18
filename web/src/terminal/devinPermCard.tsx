import { useEffect, useRef, useState } from 'react'
import { api, ApiError, errorText } from '../api'
import { t } from '../i18n'
import { receiptMatchesStructuredRequest } from './approvalReceiptLogic'
import type { ConvoPermissionRequest } from './conversation'
import type { PushApprovalReceipt } from './pushEventsLogic'
import {
  formatDevinReceiptText,
  resolveDevinPermDeadlineMs,
  stripDevinRejectMarker,
} from './devinPermLogic'
import {
  beginStructuredPermSubmit,
  claimStructuredPermTimeout,
  formatToolApprovalView,
  isLocalResolvedStatusActive,
  isStructuredPermSubmitting,
  PERM_OUTCOME_TTL_MS,
  remainingSubagentSeconds,
  sameStructuredCardCtx,
  settleStructuredPermDeadline,
  structuredPermSubmitKey,
  subscribeStructuredPermSubmitting,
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

// Structured approval card for AgentKind=devin (v4 §2–3, v5 §2 & §5).
// Single-decision only (no session-wide auto-allow), authoritative 600s deadline
// display (reconnect never extends), optional deny reason (markers stripped),
// and conservative receipt wording strictly backed by delivery + DB/PostToolUse evidence.
export function DevinPermissionCard({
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
  const [busy, setBusy] = useState(false)
  const [sendingBehavior, setSendingBehavior] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [resolvedAtMs, setResolvedAtMs] = useState(0)
  const [resolvedWarn, setResolvedWarn] = useState(false)
  const [receipt, setReceipt] = useState<PushApprovalReceipt | null>(null)
  const [denyNote, setDenyNote] = useState('')
  const [expandedFields, setExpandedFields] = useState<Set<number>>(() => new Set())
  const [deadlineMs, setDeadlineMs] = useState(() => resolveDevinPermDeadlineMs(request, Date.now()))
  const [nowMs, setNowMs] = useState(() => Date.now())

  const expiredFiredRef = useRef(false)
  const mountedRef = useRef(true)
  const activeSubmitReleasesRef = useRef<Set<() => void>>(new Set())
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone
  const onReceiptConfirmedRef = useRef(onReceiptConfirmed)
  onReceiptConfirmedRef.current = onReceiptConfirmed
  const liveCtxRef = useRef({ sessionId, pane, agentSession, requestId: request.id })
  liveCtxRef.current = { sessionId, pane, agentSession, requestId: request.id }

  const submitKey = structuredPermSubmitKey(sessionId, request.id)
  const [sharedSubmitting, setSharedSubmitting] = useState(() => isStructuredPermSubmitting(submitKey))
  useEffect(() => {
    setSharedSubmitting(isStructuredPermSubmitting(submitKey))
    return subscribeStructuredPermSubmitting(submitKey, () => {
      setSharedSubmitting(isStructuredPermSubmitting(submitKey))
    })
  }, [submitKey])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      for (const rel of activeSubmitReleasesRef.current) rel()
      activeSubmitReleasesRef.current.clear()
    }
  }, [])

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
    setReceipt(null)
    setDenyNote('')
    setExpandedFields(new Set())
    setDeadlineMs(resolveDevinPermDeadlineMs(request, now))
    setNowMs(now)
    expiredFiredRef.current = false
  }, [sessionId, pane, agentSession, request.id])

  // Display countdown only (corrald enforces authoritative deadline; reconnect never extends).
  useEffect(() => {
    if (deadlineMs <= 0 || resolvedStatus) return
    const tick = () => {
      const now = Date.now()
      setNowMs(now)
      if (now >= deadlineMs && !expiredFiredRef.current && !isStructuredPermSubmitting(submitKey)) {
        if (claimStructuredPermTimeout(submitKey, deadlineMs)) {
          expiredFiredRef.current = true
          setResolvedStatus(t('permHook.devin.timedOutHandledByDevin'))
          setResolvedAtMs(now)
          setResolvedWarn(true)
          onDoneRef.current?.('timeout')
        }
      }
    }
    tick()
    const iv = window.setInterval(tick, 1000)
    return () => window.clearInterval(iv)
  }, [deadlineMs, resolvedStatus, submitKey])

  const anySubmitting = busy || sharedSubmitting
  const remainingSec = deadlineMs > 0 ? remainingSubagentSeconds(deadlineMs, nowMs) : 0
  const expired = deadlineMs > 0 && !anySubmitting && remainingSec <= 0
  const controlsDisabled = busy || expired

  const matchingExternal =
    externalReceipt &&
    receiptMatchesStructuredRequest(externalReceipt, { sessionId, pane, agentSession, requestId: request.id })
      ? externalReceipt
      : null
  const matchingLocal =
    receipt &&
    receiptMatchesStructuredRequest(receipt, { sessionId, pane, agentSession, requestId: request.id })
      ? receipt
      : null
  const activeReceipt = matchingExternal ?? matchingLocal

  const markResolved = (statusText: string, warn = false) => {
    const at = Date.now()
    setResolvedStatus(statusText)
    setResolvedAtMs(at)
    setResolvedWarn(warn)
    setNowMs(at)
  }

  const submitDecision = async (behavior: 'allow' | 'deny') => {
    if (controlsDisabled || anySubmitting) return
    if (behavior === 'allow' && request.allow_disabled) return
    const rel = beginStructuredPermSubmit(submitKey)
    if (!rel) return
    activeSubmitReleasesRef.current.add(rel)
    const snapCtx = { sessionId, pane, agentSession, requestId: request.id }
    setBusy(true)
    setSendingBehavior(behavior)
    setError('')
    onAct?.()
    try {
      const body: Record<string, unknown> = {
        request_id: request.id,
        behavior,
        ...(pane ? { pane } : {}),
      }
      if (behavior === 'deny') {
        const cleanNote = stripDevinRejectMarker(denyNote).trim()
        if (cleanNote) body.message = cleanNote
      }
      const res = await api<PermissionDecideResponse>(
        'POST',
        `/api/sessions/${encodeURIComponent(sessionId)}/conversation/permission`,
        body,
      )
      if (!mountedRef.current || !sameStructuredCardCtx(snapCtx, liveCtxRef.current)) return
      if (res.receipt) {
        setReceipt(res.receipt)
        onReceiptConfirmedRef.current?.(res.receipt)
      }
      markResolved(
        t(behavior === 'deny' ? 'permHook.devin.submittedDeny' : 'permHook.devin.submittedAllow'),
        false,
      )
      onDoneRef.current?.(res.resolved_by || 'corral')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(snapCtx, liveCtxRef.current)) return
      if (e instanceof ApiError && (e.code === 'already_resolved' || e.code === 'not_found' || e.code === 'session_ended')) {
        const resolvedBy = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        if (resolvedBy === 'corral') {
          markResolved(t('permHook.alreadyHere'), false)
        } else {
          markResolved(t('permHook.devin.timedOutHandledByDevin'), true)
        }
        onDoneRef.current?.(resolvedBy || 'timeout')
      } else {
        setError(errorText(e))
        if (deadlineMs > 0 && Date.now() >= deadlineMs) {
          settleStructuredPermDeadline(submitKey, deadlineMs)
          markResolved(t('permHook.devin.timedOutHandledByDevin'), true)
          onDoneRef.current?.('timeout')
        }
      }
    } finally {
      rel()
      activeSubmitReleasesRef.current.delete(rel)
      if (mountedRef.current) {
        setBusy(false)
        setSendingBehavior(null)
      }
    }
  }

  const releaseToDevin = async () => {
    if (controlsDisabled || anySubmitting) return
    const rel = beginStructuredPermSubmit(submitKey)
    if (!rel) return
    activeSubmitReleasesRef.current.add(rel)
    const snapCtx = { sessionId, pane, agentSession, requestId: request.id }
    setBusy(true)
    setSendingBehavior('release')
    setError('')
    onAct?.()
    try {
      const res = await api<PermissionReleaseResponse>(
        'POST',
        `/api/sessions/${encodeURIComponent(sessionId)}/conversation/permission/release`,
        {
          request_id: request.id,
          ...(pane ? { pane } : {}),
        },
      )
      if (!mountedRef.current || !sameStructuredCardCtx(snapCtx, liveCtxRef.current)) return
      markResolved(t('permHook.devin.timedOutHandledByDevin'), true)
      onDoneRef.current?.(res.resolved_by || 'to_terminal')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(snapCtx, liveCtxRef.current)) return
      if (e instanceof ApiError && (e.code === 'already_resolved' || e.code === 'not_found')) {
        markResolved(t('permHook.devin.timedOutHandledByDevin'), true)
        onDoneRef.current?.('timeout')
      } else {
        setError(errorText(e))
      }
    } finally {
      rel()
      activeSubmitReleasesRef.current.delete(rel)
      if (mountedRef.current) {
        setBusy(false)
        setSendingBehavior(null)
      }
    }
  }

  if (activeReceipt) {
    const isWarn =
      activeReceipt.verdict === 'delivery_failed' ||
      activeReceipt.verdict === 'delivery_unknown' ||
      activeReceipt.choice_key === 'input_mismatch' ||
      activeReceipt.choice_key === 'failed'
    return (
      <div className={isWarn ? 'convo-ask-receipt is-warn' : 'convo-ask-receipt'} role="status">
        <span>{formatDevinReceiptText(activeReceipt, t)}</span>
      </div>
    )
  }

  if (
    resolvedStatus &&
    isLocalResolvedStatusActive(resolvedAtMs, {
      nowMs,
      ttlMs: PERM_OUTCOME_TTL_MS,
      latestEntryMs: latestEntryMs ?? 0,
      agentRunning: !!agentRunning,
    })
  ) {
    return (
      <div className={resolvedWarn ? 'convo-ask-receipt is-warn' : 'convo-ask-receipt'} role="status">
        <span>{resolvedStatus}</span>
      </div>
    )
  }

  const view = formatToolApprovalView(request, t)
  const heading = t('permHook.devin.heading', { tool: view.heading })
  const toggleExpand = (idx: number) => {
    setExpandedFields((prev) => {
      const next = new Set(prev)
      if (next.has(idx)) next.delete(idx)
      else next.add(idx)
      return next
    })
  }

  return (
    <div className="convo-ask" role="group" aria-label={heading}>
      <div className="convo-ask-field-head">
        <span className="convo-ask-q">{heading}</span>
        {deadlineMs > 0 && remainingSec > 0 && (
          <span className="convo-ask-sub-countdown" aria-live="off">
            {t('permHook.devin.countdown', { sec: remainingSec })}
          </span>
        )}
      </div>

      {view.description && <p className="convo-ask-desc">{view.description}</p>}

      {view.isRawJson ? (
        <pre className="convo-pre convo-ask-block">{view.rawJson}</pre>
      ) : (
        <div className="convo-ask-fields">
          {view.fields.map((field, idx) => {
            const isExpanded = expandedFields.has(idx)
            const shown = field.collapsible && !isExpanded ? field.preview : field.value
            return (
              <div key={field.key + ':' + idx} className="convo-ask-field">
                <div className="convo-ask-field-label">{field.label}</div>
                {field.code ? (
                  <pre className="convo-pre convo-ask-block">{shown}</pre>
                ) : (
                  <div className="convo-ask-field-val">{shown}</div>
                )}
                {field.collapsible && (
                  <button
                    type="button"
                    className="link-btn"
                    onClick={() => toggleExpand(idx)}
                  >
                    {isExpanded
                      ? t('permHook.collapse')
                      : t('permHook.showFull', { n: field.totalChars })}
                  </button>
                )}
              </div>
            )
          })}
        </div>
      )}

      {request.allow_disabled && (
        <p className="hint" role="note">
          {t('permHook.devin.allowDisabledHint')}
        </p>
      )}

      <div className="convo-ask-deny-note">
        <input
          type="text"
          className="input"
          value={denyNote}
          onChange={(e) => setDenyNote(e.target.value)}
          placeholder={t('permHook.devin.denyPlaceholder')}
          disabled={controlsDisabled}
          aria-label={t('permHook.devin.denyPlaceholder')}
        />
      </div>

      {error && (
        <p className="err" role="alert">
          {error}
        </p>
      )}

      <div className="convo-ask-more">
        {!request.allow_disabled && (
          <button
            type="button"
            className="btn btn-primary"
            disabled={controlsDisabled}
            aria-busy={sendingBehavior === 'allow'}
            onClick={() => void submitDecision('allow')}
          >
            {t('permHook.allow')}
          </button>
        )}
        <button
          type="button"
          className="btn btn-danger"
          disabled={controlsDisabled}
          aria-busy={sendingBehavior === 'deny'}
          onClick={() => void submitDecision('deny')}
        >
          {t('permHook.deny')}
        </button>
        <button
          type="button"
          className="btn btn-ghost"
          disabled={controlsDisabled}
          aria-busy={sendingBehavior === 'release'}
          onClick={() => void releaseToDevin()}
        >
          {t('permHook.devin.releaseBtn')}
        </button>
      </div>
    </div>
  )
}
