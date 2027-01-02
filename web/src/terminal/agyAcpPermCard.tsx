import { useEffect, useMemo, useRef, useState } from 'react'
import { ShieldAlert, TriangleAlert } from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { relTime, t, type I18nKey } from '../i18n'
import { formatReceiptText, receiptMatchesStructuredRequest } from './approvalReceiptLogic'
import { choiceText } from './askText'
import type { ConvoPermissionRequest } from './conversation'
import type { PushApprovalReceipt } from './pushEventsLogic'
import {
  buildAgyAcpAnswersMap,
  initialAgyAcpFormValues,
  isAgyAcpAllowOption,
  isAgyAcpFormRequest,
  isAgyAcpRejectOption,
  localizeAgyAcpOptionLabel,
  parseAgyAcpFormView,
  parseAgyAcpPermissionView,
  validateAgyAcpFormValues,
} from './agyAcpPermLogic'
import {
  beginStructuredPermSubmit,
  isLocalResolvedStatusActive,
  isStructuredPermSubmitting,
  PERM_OUTCOME_TTL_MS,
  sameStructuredCardCtx,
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

export function AgyAcpPermissionCard({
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
  const isForm = isAgyAcpFormRequest(request)
  const formView = useMemo(() => (isForm ? parseAgyAcpFormView(request) : null), [isForm, request])
  const permView = useMemo(() => (!isForm ? parseAgyAcpPermissionView(request) : null), [isForm, request])

  const [busy, setBusy] = useState(false)
  const [sendingTag, setSendingTag] = useState<string | null>(null)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [resolvedAtMs, setResolvedAtMs] = useState(0)
  const [resolvedWarn, setResolvedWarn] = useState(false)
  const [nowMs, setNowMs] = useState(() => Date.now())
  const [receipt, setReceipt] = useState<PushApprovalReceipt | null>(null)
  const [diffOpen, setDiffOpen] = useState(false)
  const [rawOpen, setRawOpen] = useState(false)
  const [formValues, setFormValues] = useState<Record<string, unknown>>(() =>
    formView ? initialAgyAcpFormValues(formView.fields) : {},
  )

  const mountedRef = useRef(true)
  const activeSubmitReleasesRef = useRef<Set<() => void>>(new Set())
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone
  const onReceiptConfirmedRef = useRef(onReceiptConfirmed)
  onReceiptConfirmedRef.current = onReceiptConfirmed
  const liveCtxRef = useRef({ sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id })
  liveCtxRef.current = { sessionId, pane, agentSession, requestId: request.id, toolUseId: request.tool_use_id }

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
    setSendingTag(null)
    setError('')
    setResolvedStatus('')
    setResolvedAtMs(0)
    setResolvedWarn(false)
    setNowMs(now)
    setReceipt(null)
    setDiffOpen(false)
    setRawOpen(false)
    const nextForm = isAgyAcpFormRequest(request) ? parseAgyAcpFormView(request) : null
    setFormValues(nextForm ? initialAgyAcpFormValues(nextForm.fields) : {})
  }, [sessionId, pane, agentSession, request.id])

  useEffect(() => {
    if (!resolvedStatus || resolvedAtMs <= 0) return
    const waitMs = Math.max(0, resolvedAtMs + PERM_OUTCOME_TTL_MS - Date.now())
    const timer = window.setTimeout(() => setNowMs(Date.now()), waitMs + 50)
    return () => window.clearTimeout(timer)
  }, [resolvedStatus, resolvedAtMs])

  const anySubmitting = busy || sharedSubmitting
  const matchingExternal =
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
  const matchingLocal =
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
  const activeReceipt = matchingExternal ?? matchingLocal

  const markResolved = (statusText: string, warn = false) => {
    const at = Date.now()
    setResolvedStatus(statusText)
    setResolvedAtMs(at)
    setResolvedWarn(warn)
    setNowMs(at)
  }

  const submitPayload = async (
    body: {
      behavior: 'select_option' | 'answer' | 'decline' | 'cancel'
      option_id?: string
      answers_map?: Record<string, unknown>
    },
    tag: string,
  ) => {
    if (anySubmitting) return
    const reqCtx = { ...liveCtxRef.current }
    const reqSubmitKey = structuredPermSubmitKey(reqCtx.sessionId, reqCtx.requestId)
    const releaseSubmit = beginStructuredPermSubmit(reqSubmitKey)
    activeSubmitReleasesRef.current.add(releaseSubmit)
    onAct?.()
    setBusy(true)
    setSendingTag(tag)
    setError('')
    try {
      const res = await api<PermissionDecideResponse>(
        'POST',
        `/api/sessions/${encodeURIComponent(reqCtx.sessionId)}/conversation/permission`,
        {
          request_id: reqCtx.requestId,
          ...(reqCtx.pane ? { pane: reqCtx.pane } : {}),
          ...body,
        },
      )
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveCtxRef.current)) return
      if (res.receipt && receiptMatchesStructuredRequest(res.receipt, liveCtxRef.current)) {
        setReceipt(res.receipt)
        onReceiptConfirmedRef.current?.(res.receipt)
      }
      markResolved(t('permHook.answeredHere'), false)
      onDoneRef.current?.(res.resolved_by ?? 'corral')
    } catch (e) {
      if (!mountedRef.current || !sameStructuredCardCtx(reqCtx, liveCtxRef.current)) return
      if (e instanceof ApiError && (e.code === 'already_resolved' || e.code === 'not_found' || e.code === 'session_ended')) {
        const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        markResolved(t(by === 'corral' ? 'permHook.alreadyHere' : 'permHook.alreadyElsewhereOrExpired'), by !== 'corral')
        onDoneRef.current?.(by || 'closed')
      } else {
        setError(errorText(e))
      }
    } finally {
      activeSubmitReleasesRef.current.delete(releaseSubmit)
      releaseSubmit()
      if (mountedRef.current && sameStructuredCardCtx(reqCtx, liveCtxRef.current)) {
        setBusy(false)
        setSendingTag(null)
        setNowMs(Date.now())
      }
    }
  }

  if (activeReceipt) {
    return (
      <div className="convo-ask-receipt" role="status">
        <span>{formatReceiptText(activeReceipt, Date.now(), t, choiceText, relTime)}</span>
      </div>
    )
  }

  if (resolvedStatus) {
    const active = isLocalResolvedStatusActive(resolvedAtMs, {
      nowMs: Math.max(nowMs, Date.now()),
      latestEntryMs,
      agentRunning,
    })
    if (!active) return null
    return (
      <div className={resolvedWarn ? 'convo-ask-receipt is-warn' : 'convo-ask-receipt'} role="status">
        <span>{resolvedStatus}</span>
      </div>
    )
  }

  // Form / Elicitation (`elicitation/create`)
  if (formView) {
    const validation = validateAgyAcpFormValues(formView.fields, formValues)
    const setField = (key: string, value: unknown) => {
      onAct?.()
      setError('')
      setFormValues((prev) => ({ ...prev, [key]: value }))
    }
    const toggleMultiChoice = (key: string, value: string, maxItems?: number) => {
      onAct?.()
      setError('')
      setFormValues((prev) => {
        const cur = Array.isArray(prev[key]) ? (prev[key] as string[]) : []
        if (cur.includes(value)) {
          return { ...prev, [key]: cur.filter((x) => x !== value) }
        }
        if (maxItems !== undefined && cur.length >= maxItems) {
          return prev
        }
        return { ...prev, [key]: [...cur, value] }
      })
    }

    return (
      <div
        className="convo-ask is-new acp-perm-card is-form"
        role="group"
        aria-label={formView.message || t('permHook.agyAcp.formHeading')}
        aria-busy={anySubmitting}
      >
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{formView.message || t('permHook.agyAcp.formHeading')}</div>
        <div className="acp-form-fields">
          {formView.fields.map((f) => {
            const val = formValues[f.key]
            const isMissing = validation.missingKeys.includes(f.key)
            const isInvalid = validation.invalidKeys.includes(f.key)
            let fieldHint = ''
            if (isInvalid) {
              if (f.fieldKind === 'number' || f.fieldKind === 'integer') {
                if (f.minimum !== undefined && f.maximum !== undefined) {
                  fieldHint = t('permHook.agyAcp.numRange', { min: f.minimum, max: f.maximum })
                } else if (f.minimum !== undefined) {
                  fieldHint = t('permHook.agyAcp.numMin', { min: f.minimum })
                } else if (f.maximum !== undefined) {
                  fieldHint = t('permHook.agyAcp.numMax', { max: f.maximum })
                } else {
                  fieldHint = t(f.fieldKind === 'integer' ? 'permHook.agyAcp.invalidInteger' : 'permHook.agyAcp.invalidNumber')
                }
              } else if (f.fieldKind === 'multi_select') {
                if (f.minItems !== undefined && f.maxItems !== undefined) {
                  fieldHint = t('permHook.agyAcp.selectRange', { min: f.minItems, max: f.maxItems })
                } else if (f.minItems !== undefined) {
                  fieldHint = t('permHook.agyAcp.selectMin', { min: f.minItems })
                } else if (f.maxItems !== undefined) {
                  fieldHint = t('permHook.agyAcp.selectMax', { max: f.maxItems })
                }
              }
            } else if (isMissing) {
              fieldHint = t('permHook.agyAcp.requiredHint')
            }
            return (
              <div key={f.key} className={'acp-form-field' + (isInvalid ? ' is-invalid' : '')}>
                {f.fieldKind !== 'boolean' && (
                  <div className="acp-form-field-head">
                    <span className="acp-form-field-label">
                      {f.title}
                      {f.required && <span className="acp-form-req" aria-hidden="true"> *</span>}
                    </span>
                    {f.fieldKind === 'multi_select' && (f.minItems !== undefined || f.maxItems !== undefined) && (
                      <span className="acp-form-field-range">
                        {f.minItems !== undefined && f.maxItems !== undefined
                          ? t('permHook.agyAcp.selectRange', { min: f.minItems, max: f.maxItems })
                          : f.minItems !== undefined
                            ? t('permHook.agyAcp.selectMin', { min: f.minItems })
                            : t('permHook.agyAcp.selectMax', { max: f.maxItems ?? 0 })}
                      </span>
                    )}
                  </div>
                )}
                {f.fieldKind !== 'boolean' && f.description && <p className="convo-ask-desc">{f.description}</p>}

                {f.fieldKind === 'single_select' && f.choices && (
                  <div className="convo-ask-opts" role="radiogroup" aria-label={f.title}>
                    {f.choices.map((c, idx) => {
                      const selected = val === c.value
                      return (
                        <button
                          key={c.value}
                          type="button"
                          role="radio"
                          aria-checked={selected}
                          className={'convo-ask-opt' + (selected ? ' is-ticked' : '')}
                          disabled={anySubmitting}
                          onClick={() => setField(f.key, c.value)}
                        >
                          <span className="convo-ask-key is-num" aria-hidden="true">
                            {selected ? '✓' : idx + 1}
                          </span>
                          <span className="convo-ask-what">
                            <span className="convo-ask-label">{c.label}</span>
                            {c.description && <span className="convo-ask-desc">{c.description}</span>}
                          </span>
                        </button>
                      )
                    })}
                  </div>
                )}

                {f.fieldKind === 'multi_select' && f.choices && (
                  <div className="convo-ask-opts" role="group" aria-label={f.title}>
                    {f.choices.map((c) => {
                      const arr = Array.isArray(val) ? (val as string[]) : []
                      const selected = arr.includes(c.value)
                      const atLimit = !selected && f.maxItems !== undefined && arr.length >= f.maxItems
                      return (
                        <button
                          key={c.value}
                          type="button"
                          aria-pressed={selected}
                          className={'convo-ask-opt' + (selected ? ' is-ticked' : '')}
                          disabled={anySubmitting || atLimit}
                          onClick={() => toggleMultiChoice(f.key, c.value, f.maxItems)}
                        >
                          <span className="convo-ask-key" aria-hidden="true">
                            {selected ? '✓' : ''}
                          </span>
                          <span className="convo-ask-what">
                            <span className="convo-ask-label">{c.label}</span>
                            {c.description && <span className="convo-ask-desc">{c.description}</span>}
                          </span>
                        </button>
                      )
                    })}
                  </div>
                )}

                {f.fieldKind === 'boolean' && (
                  <>
                    <label className="check acp-form-check">
                      <input
                        type="checkbox"
                        checked={Boolean(val)}
                        disabled={anySubmitting}
                        onChange={(e) => setField(f.key, e.target.checked)}
                      />
                      <span>
                        {f.title}
                        {f.required && <span className="acp-form-req" aria-hidden="true"> *</span>}
                      </span>
                    </label>
                    {f.description && <p className="convo-ask-desc">{f.description}</p>}
                  </>
                )}

                {(f.fieldKind === 'number' || f.fieldKind === 'integer') && (
                  <input
                    type="number"
                    className="input acp-form-input"
                    step={f.fieldKind === 'integer' ? '1' : 'any'}
                    min={f.minimum}
                    max={f.maximum}
                    value={typeof val === 'string' || typeof val === 'number' ? String(val) : ''}
                    disabled={anySubmitting}
                    aria-invalid={isInvalid || undefined}
                    onChange={(e) => setField(f.key, e.target.value)}
                  />
                )}

                {f.fieldKind === 'string' && (
                  <input
                    type="text"
                    className="input acp-form-input"
                    value={typeof val === 'string' ? val : ''}
                    disabled={anySubmitting}
                    aria-invalid={(isMissing && error !== '') || undefined}
                    onChange={(e) => setField(f.key, e.target.value)}
                  />
                )}

                {fieldHint && (
                  <p className={isInvalid ? 'acp-form-field-err' : 'acp-form-field-hint'} role={isInvalid ? 'alert' : undefined}>
                    {fieldHint}
                  </p>
                )}
              </div>
            )
          })}
        </div>
        <div className="convo-ask-more acp-perm-actions">
          <button
            type="button"
            className="btn btn-primary convo-ask-go"
            disabled={anySubmitting || !validation.valid}
            onClick={() =>
              void submitPayload(
                { behavior: 'answer', answers_map: buildAgyAcpAnswersMap(formView.fields, formValues) },
                'answer',
              )
            }
          >
            {sendingTag === 'answer' ? t('common.saving') : t('permHook.agyAcp.submitForm')}
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={anySubmitting}
            onClick={() => void submitPayload({ behavior: 'decline' }, 'decline')}
          >
            {t('permHook.agyAcp.decline')}
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={anySubmitting}
            onClick={() => void submitPayload({ behavior: 'cancel' }, 'cancel')}
          >
            {t('common.cancel')}
          </button>
        </div>
      </div>
    )
  }

  // Tool permission card (`session/request_permission`)
  const view = permView!
  const heading = t('permHook.agyAcp.permHeading', { tool: view.title })
  const rawInputJson =
    view.rawInput && Object.keys(view.rawInput).length > 0 ? JSON.stringify(view.rawInput, null, 2) : ''

  return (
    <div
      className="convo-ask is-new acp-perm-card"
      role="group"
      aria-label={heading}
      aria-busy={anySubmitting}
    >
      {error && (
        <p className="err convo-ask-err-top" role="alert">
          {error}
        </p>
      )}
      <div className="convo-ask-q">{heading}</div>

      {view.sandboxBypass && (
        <div className="acp-perm-warn is-danger" role="alert">
          <ShieldAlert size={15} aria-hidden="true" />
          <span>{t('permHook.agyAcp.sandboxBypassWarn')}</span>
        </div>
      )}

      {view.truncated && (
        <div className="acp-perm-warn is-caution" role="status">
          <TriangleAlert size={15} aria-hidden="true" />
          <span>{t('permHook.agyAcp.truncatedWarn')}</span>
        </div>
      )}

      {(view.command || view.filePath || view.cwd || view.locations.length > 0 || view.diff || rawInputJson) && (
        <div className="convo-ask-asked">
          <div className="convo-ask-fields">
            {view.command && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.field.command')}</span>
                </div>
                <pre className="convo-pre acp-perm-code">{view.command}</pre>
              </div>
            )}
            {view.filePath && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.field.file_path')}</span>
                </div>
                <code className="acp-perm-path">{view.filePath}</code>
              </div>
            )}
            {view.cwd && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.field.cwd')}</span>
                </div>
                <code className="acp-perm-path">{view.cwd}</code>
              </div>
            )}
            {view.locations.length > 0 && !view.filePath && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.field.file_path')}</span>
                </div>
                <code className="acp-perm-path">{view.locations.join(', ')}</code>
              </div>
            )}
            {view.diff && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.agyAcp.diffLabel')}</span>
                  <button
                    type="button"
                    className="link-btn convo-ask-expand-btn"
                    aria-expanded={diffOpen}
                    onClick={() => setDiffOpen((v) => !v)}
                  >
                    {t(diffOpen ? 'permHook.collapse' : 'permHook.agyAcp.showDiff')}
                  </button>
                </div>
                {diffOpen && <pre className="convo-pre acp-perm-diff">{view.diff}</pre>}
              </div>
            )}
            {rawInputJson && !view.command && !view.filePath && !view.diff && (
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{t('permHook.agyAcp.detailsLabel')}</span>
                  <button
                    type="button"
                    className="link-btn convo-ask-expand-btn"
                    aria-expanded={rawOpen}
                    onClick={() => setRawOpen((v) => !v)}
                  >
                    {t(rawOpen ? 'permHook.collapse' : 'permHook.agyAcp.showDetails')}
                  </button>
                </div>
                {rawOpen && <pre className="convo-pre acp-perm-code">{rawInputJson}</pre>}
              </div>
            )}
          </div>
        </div>
      )}

      <div className="convo-ask-more acp-perm-actions">
        {view.options.map((opt) => {
          const isAllow = isAgyAcpAllowOption(opt)
          const isReject = isAgyAcpRejectOption(opt)
          const disabled = anySubmitting || (isAllow && view.allowDisabled)
          const label = localizeAgyAcpOptionLabel(opt, (k) => t(k as I18nKey), choiceText)
          const btnCls = isAllow
            ? opt.kind === 'allow_once'
              ? 'btn btn-primary btn-sm convo-ask-act'
              : 'btn btn-sm convo-ask-act'
            : isReject
              ? 'btn btn-ghost btn-sm convo-ask-act is-reject'
              : 'btn btn-ghost btn-sm convo-ask-act'
          return (
            <button
              key={opt.option_id}
              type="button"
              className={btnCls}
              disabled={disabled}
              onClick={() =>
                void submitPayload({ behavior: 'select_option', option_id: opt.option_id }, opt.option_id)
              }
            >
              {label}
            </button>
          )
        })}
        <button
          type="button"
          className="btn btn-ghost btn-sm convo-ask-act"
          disabled={anySubmitting}
          onClick={() => void submitPayload({ behavior: 'cancel' }, 'cancel')}
        >
          {t('common.cancel')}
        </button>
      </div>
    </div>
  )
}
