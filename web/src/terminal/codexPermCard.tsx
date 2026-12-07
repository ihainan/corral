import { useEffect, useState } from 'react'
import { api, ApiError, errorText } from '../api'
import { t } from '../i18n'
import { OwnBox } from './askCard'
import type { ConvoPermissionRequest } from './conversation'
import {
  areAllCodexQuestionsAnswered,
  buildCodexQuestionAnswersPayload,
  buildElicitationFormPayload,
  initialElicitationFormValues,
  isCodexQuestionAnswered,
  parseCodexCommandRequest,
  parseCodexElicitationRequest,
  parseCodexFileChangeRequest,
  parseCodexPermissionsRequest,
  parseCodexQuestions,
  type CodexDecisionBehavior,
} from './codexPermLogic'
import {
  buildApprovalField,
  createQuestionDrafts,
  getQuestionDraft,
  setQuestionDraft,
  type QuestionAnswerDraft,
} from './structuredPermLogic'

interface PermissionDecideResponse {
  ok: boolean
  id: string
  resolved_by?: string
  behavior?: string
}

interface PermissionReleaseResponse {
  ok: boolean
  id: string
  resolved_by?: string
}

export function CodexPermissionCard({
  sessionId,
  pane,
  request,
  onAct,
  onDone,
}: {
  sessionId: string
  pane?: string
  request: ConvoPermissionRequest
  onAct?: () => void
  onDone?: (resolvedBy?: string) => void
}) {
  const commandView = parseCodexCommandRequest(request)
  const fileChangeView = parseCodexFileChangeRequest(request)
  const questions = parseCodexQuestions(request)
  const permissionsView = parseCodexPermissionsRequest(request)
  const elicitationView = parseCodexElicitationRequest(request)

  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [tab, setTab] = useState(0)
  const [drafts, setDrafts] = useState<Map<number, QuestionAnswerDraft>>(() => createQuestionDrafts())
  const [secretText, setSecretText] = useState('')
  const [expandedKeys, setExpandedKeys] = useState<Set<string>>(() => new Set())
  const [formValues, setFormValues] = useState<Record<string, string | boolean>>(() =>
    elicitationView?.simple ? initialElicitationFormValues(elicitationView.fields) : {},
  )

  useEffect(() => {
    setBusy(false)
    setError('')
    setResolvedStatus('')
    setTab(0)
    setDrafts(createQuestionDrafts())
    setSecretText('')
    setExpandedKeys(new Set())
    const ev = parseCodexElicitationRequest(request)
    setFormValues(ev?.simple ? initialElicitationFormValues(ev.fields) : {})
  }, [request.id])

  const toggleExpand = (key: string) => {
    setExpandedKeys((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  const submitDecision = async (body: {
    behavior: CodexDecisionBehavior
    answers?: ReturnType<typeof buildCodexQuestionAnswersPayload>
    form_values?: Record<string, unknown>
  }) => {
    if (busy) return
    onAct?.()
    setBusy(true)
    setError('')
    try {
      const res = await api<PermissionDecideResponse>('POST', `/api/sessions/${sessionId}/conversation/permission`, {
        request_id: request.id,
        ...(pane ? { pane } : {}),
        ...body,
      })
      setResolvedStatus(t('permHook.answeredHere'))
      onDone?.(res.resolved_by ?? 'corral')
    } catch (e) {
      if (e instanceof ApiError && e.code === 'already_resolved') {
        const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        if (by === 'terminal') setResolvedStatus(t('permHook.alreadyTerminal'))
        else if (by === 'corral') setResolvedStatus(t('permHook.alreadyHere'))
        else setError(t('permHook.fallbackReleased'))
        onDone?.(by || 'closed')
      } else if (e instanceof ApiError && e.code === 'hook_unavailable') {
        setError(t('permHook.unavailable'))
        onDone?.('disconnected')
      } else {
        setError(errorText(e))
      }
    } finally {
      setBusy(false)
    }
  }

  const releaseToTerminal = async () => {
    if (busy) return
    onAct?.()
    setBusy(true)
    setError('')
    try {
      const res = await api<PermissionReleaseResponse>('POST', `/api/sessions/${sessionId}/conversation/permission/release`, {
        request_id: request.id,
        ...(pane ? { pane } : {}),
      })
      onDone?.(res.resolved_by ?? 'to_terminal')
    } catch (e) {
      if (e instanceof ApiError && e.code === 'already_resolved') {
        const by = typeof e.extra?.resolved_by === 'string' ? e.extra.resolved_by : ''
        if (by === 'terminal') setResolvedStatus(t('permHook.alreadyTerminal'))
        else if (by === 'corral') setResolvedStatus(t('permHook.alreadyHere'))
        onDone?.(by || 'to_terminal')
      } else if (e instanceof ApiError && e.code === 'hook_unavailable') {
        setError(t('permHook.unavailable'))
        onDone?.('disconnected')
      } else {
        setError(errorText(e))
      }
    } finally {
      setBusy(false)
    }
  }

  if (resolvedStatus) {
    return (
      <p className="convo-ask-sent" role="status">
        {resolvedStatus}
      </p>
    )
  }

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
          {commandView.decisions.map((opt, idx) => (
            <button
              key={opt.behavior}
              type="button"
              className="convo-ask-opt"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: opt.behavior })}
            >
              <span className="convo-ask-key is-num" aria-hidden="true">{idx + 1}</span>
              <span className="convo-ask-what">
                <span className="convo-ask-label">{t(opt.labelKey)}</span>
              </span>
            </button>
          ))}
        </div>
      </div>
    )
  }

  // 2. File change approval
  if (fileChangeView) {
    return (
      <div className="convo-ask is-new" role="group" aria-label={t('permHook.codex.fileChangeTitle')} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{t('permHook.codex.fileChangeTitle')}</div>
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
                  const diffField = f.diff ? buildApprovalField(key, f.path, f.diff, true) : null
                  const expanded = expandedKeys.has(key)
                  const kindLabel =
                    f.kind === 'add'
                      ? t('permHook.codex.fileAdd')
                      : f.kind === 'delete'
                        ? t('permHook.codex.fileDelete')
                        : t('permHook.codex.fileUpdate')
                  const pathText = f.movePath ? `${f.path} → ${f.movePath}` : f.path
                  return (
                    <div key={key} className="convo-ask-field">
                      <div className="convo-ask-field-head">
                        <span className="convo-ask-field-label is-raw">{`${kindLabel} · ${pathText}`}</span>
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
          {fileChangeView.decisions.map((opt, idx) => (
            <button
              key={opt.behavior}
              type="button"
              className="convo-ask-opt"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: opt.behavior })}
            >
              <span className="convo-ask-key is-num" aria-hidden="true">{idx + 1}</span>
              <span className="convo-ask-what">
                <span className="convo-ask-label">{t(opt.labelKey)}</span>
              </span>
            </button>
          ))}
        </div>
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

    const advanceOrSubmit = (nextDrafts: Map<number, QuestionAnswerDraft>) => {
      setDrafts(nextDrafts)
      if (!multiQuestion) {
        void submitDecision({
          behavior: 'allow',
          answers: buildCodexQuestionAnswersPayload(questions, nextDrafts),
        })
        return
      }
      const nextUnanswered = questions.findIndex((_, i) => i > safeIdx && !isCodexQuestionAnswered(nextDrafts.get(i)))
      if (nextUnanswered >= 0) {
        setTab(nextUnanswered)
        setSecretText('')
      }
    }

    const pickOption = (label: string) => {
      if (busy) return
      advanceOrSubmit(setQuestionDraft(drafts, safeIdx, { selected: [label], text: '' }))
    }

    const submitOwn = (text: string) => {
      if (busy) return
      const clean = text.trim()
      if (!clean) return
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
                return (
                  <li key={q.id} className={(i === safeIdx ? 'is-now' : '') + (done ? ' is-done' : '')} aria-current={i === safeIdx || undefined}>
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => {
                        setTab(i)
                        setSecretText('')
                      }}
                    >
                      {q.header || t('ask.nth', { n: i + 1 })}
                      {done && <span className="sr-only">{' · ' + t('ask.answered')}</span>}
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
                      disabled={busy}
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
              className="convo-ask-text convo-ask-own convo-ask-amend"
              onSubmit={(e) => {
                e.preventDefault()
                submitOwn(secretText)
              }}
            >
              <input
                type="password"
                className="input"
                value={secretText}
                maxLength={4000}
                disabled={busy}
                placeholder={t('permHook.codex.secretPlaceholder')}
                aria-label={t('permHook.codex.secretPlaceholder')}
                autoComplete="off"
                onChange={(e) => {
                  setSecretText(e.target.value)
                  if (e.target.value.trim()) onAct?.()
                }}
              />
              <div className="convo-ask-amend-acts">
                <button type="submit" className="btn btn-primary" disabled={busy || !secretText.trim()}>
                  {multiQuestion ? t('ask.goOn') : t('permHook.submitAnswers')}
                </button>
              </div>
            </form>
          ) : (
            (curQ.isOther || curQ.options.length === 0) && (
              <OwnBox label={t('own.answer')} busy={busy} onTyped={onAct} onGo={submitOwn} />
            )
          )}
        </div>
        <div className="convo-ask-more">
          {multiQuestion && (
            <button
              type="button"
              className="btn btn-primary convo-ask-go"
              disabled={busy || !allReady}
              onClick={() => {
                if (!busy && allReady) {
                  void submitDecision({
                    behavior: 'allow',
                    answers: buildCodexQuestionAnswersPayload(questions, drafts),
                  })
                }
              }}
            >
              {t('permHook.submitAnswers')}
            </button>
          )}
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={busy}
            onClick={() => void submitDecision({ behavior: 'cancel' })}
          >
            {t('permHook.cancelTurn')}
          </button>
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={busy}
            onClick={() => void releaseToTerminal()}
          >
            {t('permHook.handleInTerminal')}
          </button>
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
          {permissionsView.decisions.map((opt, idx) => (
            <button
              key={opt.behavior}
              type="button"
              className="convo-ask-opt"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: opt.behavior })}
            >
              <span className="convo-ask-key is-num" aria-hidden="true">{idx + 1}</span>
              <span className="convo-ask-what">
                <span className="convo-ask-label">{t(opt.labelKey)}</span>
              </span>
            </button>
          ))}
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
              disabled={busy}
              onClick={() => void releaseToTerminal()}
            >
              {t('permHook.handleInTerminal')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: 'deny' })}
            >
              {t('permHook.deny')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: 'cancel' })}
            >
              {t('permHook.cancelTurn')}
            </button>
          </div>
        </div>
      )
    }

    const built = buildElicitationFormPayload(elicitationView.fields, formValues)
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
            if (!busy && built.valid) {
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
                return (
                  <div key={f.name} className="convo-ask-field">
                    {f.type === 'boolean' ? (
                      <label className="convo-ask-check">
                        <input
                          type="checkbox"
                          checked={Boolean(cur)}
                          disabled={busy}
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
                            value={typeof cur === 'string' ? cur : ''}
                            disabled={busy}
                            onChange={(e) => {
                              onAct?.()
                              setFormValues((prev) => ({ ...prev, [f.name]: e.target.value }))
                            }}
                          >
                            <option value="">{t('permHook.codex.selectPlaceholder')}</option>
                            {f.options.map((o) => (
                              <option key={o.value} value={o.value}>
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
                            disabled={busy}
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
            <button type="submit" className="btn btn-primary convo-ask-go" disabled={busy || !built.valid}>
              {t('permHook.allow')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: 'deny' })}
            >
              {t('permHook.deny')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void submitDecision({ behavior: 'cancel' })}
            >
              {t('permHook.cancelTurn')}
            </button>
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void releaseToTerminal()}
            >
              {t('permHook.handleInTerminal')}
            </button>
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
      <div className="convo-ask-q">{request.tool_name}</div>
      <div className="convo-ask-more">
        <button type="button" className="btn btn-primary convo-ask-go" disabled={busy} onClick={() => void releaseToTerminal()}>
          {t('permHook.handleInTerminal')}
        </button>
      </div>
    </div>
  )
}
