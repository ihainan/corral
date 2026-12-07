import { useEffect, useState } from 'react'
import { api, ApiError, errorText } from '../api'
import { t } from '../i18n'
import type { ConvoPermissionRequest } from './conversation'
import { normalizeInlineText } from './sendText'
import { buildApprovalField } from './structuredPermLogic'
import {
  buildOpenCodeFormAnswer,
  createOpenCodeFormDraft,
  formHasExternalField,
  isSinglePickOpenCodeForm,
  parseNumberInput,
  parseOpenCodeForm,
  parseOpenCodePermission,
  setOpenCodeMultiselectCustom,
  toggleOpenCodeMultiselect,
  visibleOpenCodeFormFields,
  type OpenCodeFieldErrorCode,
  type OpenCodeFormDraft,
  type OpenCodeFormField,
  type OpenCodeFormValue,
} from './opencodePermLogic'

interface PermissionDecideResponse {
  ok: boolean
  id: string
  resolved_by?: string
  behavior?: string
}

function fieldErrorText(code: OpenCodeFieldErrorCode): string {
  switch (code) {
    case 'external':
      return t('permHook.oc.externalInTerminal')
    case 'required':
      return t('permHook.oc.errRequired')
    case 'invalid_number':
      return t('permHook.oc.errNumber')
    case 'invalid_integer':
      return t('permHook.oc.errInteger')
    case 'too_small':
      return t('permHook.oc.errTooSmall')
    case 'too_large':
      return t('permHook.oc.errTooLarge')
    case 'too_short':
      return t('permHook.oc.errTooShort')
    case 'too_long':
      return t('permHook.oc.errTooLong')
    case 'invalid_pattern':
    case 'invalid_format':
      return t('permHook.oc.errFormat')
    case 'too_few_items':
      return t('permHook.oc.errTooFew')
    case 'too_many_items':
      return t('permHook.oc.errTooMany')
    case 'invalid_option':
    default:
      return t('permHook.oc.errInvalid')
  }
}

export function OpenCodePermissionCard({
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
  const form = parseOpenCodeForm(request)
  const perm = form ? null : parseOpenCodePermission(request)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [resolvedStatus, setResolvedStatus] = useState('')
  const [rejectNote, setRejectNote] = useState('')
  const [resourcesExpanded, setResourcesExpanded] = useState(false)
  const [draft, setDraft] = useState<OpenCodeFormDraft>(() =>
    form ? createOpenCodeFormDraft(form.fields) : { values: {}, rawNumbers: {}, customText: {} },
  )
  const [fieldErrors, setFieldErrors] = useState<Record<string, OpenCodeFieldErrorCode>>({})

  useEffect(() => {
    setBusy(false)
    setError('')
    setResolvedStatus('')
    setRejectNote('')
    setResourcesExpanded(false)
    setFieldErrors({})
    setDraft(form ? createOpenCodeFormDraft(form.fields) : { values: {}, rawNumbers: {}, customText: {} })
  }, [request.id])

  const submit = async (body: {
    behavior: 'once' | 'always' | 'reject' | 'answer' | 'cancel'
    message?: string
    answer?: Record<string, OpenCodeFormValue>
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
        if (by === 'terminal') {
          setResolvedStatus(t('permHook.alreadyTerminal'))
        } else if (by === 'corral') {
          setResolvedStatus(t('permHook.alreadyHere'))
        } else {
          setError(t('permHook.fallbackReleased'))
        }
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

  if (resolvedStatus) {
    return (
      <p className="convo-ask-sent" role="status">
        {resolvedStatus}
      </p>
    )
  }

  if (form) {
    const visible = visibleOpenCodeFormFields(form.fields, draft.values)
    const hasExternal = formHasExternalField(form.fields)
    const singlePick = !hasExternal && isSinglePickOpenCodeForm(visible)
    const heading = form.title || t('permHook.oc.formHeading')

    const setValue = (key: string, value: OpenCodeFormValue | undefined) => {
      onAct?.()
      setFieldErrors((prev) => {
        if (!prev[key]) return prev
        const next = { ...prev }
        delete next[key]
        return next
      })
      setDraft((prev) => ({
        ...prev,
        values: { ...prev.values, [key]: value },
      }))
    }

    const handleFormSubmit = (nextDraft = draft) => {
      if (busy || hasExternal) return
      const result = buildOpenCodeFormAnswer(form.fields, nextDraft)
      if (result.errors.length > 0) {
        const errMap: Record<string, OpenCodeFieldErrorCode> = {}
        for (const item of result.errors) {
          errMap[item.key] = item.code
        }
        setFieldErrors(errMap)
        return
      }
      setFieldErrors({})
      void submit({ behavior: 'answer', answer: result.answer })
    }

    const renderField = (field: OpenCodeFormField) => {
      const label = field.title || field.key
      const errCode = fieldErrors[field.key]

      if (field.type === 'external') {
        return (
          <div key={field.key} className="convo-ask-field convo-ask-oc-external">
            <div className="convo-ask-field-head">
              <span className="convo-ask-field-label">{label}</span>
              <span className="convo-ask-oc-badge">{t('permHook.oc.externalInTerminal')}</span>
            </div>
            {field.description && <p className="convo-ask-desc">{field.description}</p>}
            {field.url && <pre className="convo-pre convo-ask-block">{field.url}</pre>}
          </div>
        )
      }

      if (field.type === 'boolean') {
        const val = draft.values[field.key]
        const pickBool = (b: boolean) => {
          if (busy) return
          const nextDraft: OpenCodeFormDraft = {
            ...draft,
            values: { ...draft.values, [field.key]: b },
          }
          setDraft(nextDraft)
          if (singlePick) {
            handleFormSubmit(nextDraft)
          } else {
            onAct?.()
          }
        }
        return (
          <div key={field.key} className="convo-ask-field">
            <div className="convo-ask-field-head">
              <span className="convo-ask-field-label">
                {label}
                {field.required ? ' *' : ''}
              </span>
            </div>
            {field.description && <p className="convo-ask-desc">{field.description}</p>}
            <div className="convo-ask-opts" role="group" aria-label={label}>
              <button
                type="button"
                className={'convo-ask-opt' + (val === true ? ' is-ticked' : '')}
                disabled={busy || hasExternal}
                aria-pressed={val === true}
                onClick={() => pickBool(true)}
              >
                <span className="convo-ask-key is-num" aria-hidden="true">1</span>
                <span className="convo-ask-what">
                  <span className="convo-ask-label">{t('permHook.yes')}</span>
                </span>
              </button>
              <button
                type="button"
                className={'convo-ask-opt' + (val === false ? ' is-ticked' : '')}
                disabled={busy || hasExternal}
                aria-pressed={val === false}
                onClick={() => pickBool(false)}
              >
                <span className="convo-ask-key is-num" aria-hidden="true">2</span>
                <span className="convo-ask-what">
                  <span className="convo-ask-label">{t('permHook.no')}</span>
                </span>
              </button>
            </div>
            {errCode && <p className="err convo-ask-oc-field-err" role="alert">{fieldErrorText(errCode)}</p>}
          </div>
        )
      }

      if (field.type === 'string' && field.options && field.options.length > 0) {
        const curVal = typeof draft.values[field.key] === 'string' ? (draft.values[field.key] as string) : ''
        const curCustom = draft.customText[field.key] ?? ''
        const pickOpt = (optVal: string) => {
          if (busy) return
          const nextDraft: OpenCodeFormDraft = {
            ...draft,
            values: { ...draft.values, [field.key]: optVal },
            customText: { ...draft.customText, [field.key]: '' },
          }
          setDraft(nextDraft)
          if (singlePick) {
            handleFormSubmit(nextDraft)
          } else {
            onAct?.()
          }
        }
        return (
          <div key={field.key} className="convo-ask-field">
            <div className="convo-ask-field-head">
              <span className="convo-ask-field-label">
                {label}
                {field.required ? ' *' : ''}
              </span>
            </div>
            {field.description && <p className="convo-ask-desc">{field.description}</p>}
            <div className="convo-ask-opts" role="group" aria-label={label}>
              {field.options.map((o, i) => {
                const selected = curVal === o.value
                return (
                  <button
                    key={o.value}
                    type="button"
                    className={'convo-ask-opt' + (selected ? ' is-ticked' : '')}
                    disabled={busy || hasExternal}
                    aria-pressed={selected}
                    onClick={() => pickOpt(o.value)}
                  >
                    <span className="convo-ask-key is-num" aria-hidden="true">{i + 1}</span>
                    <span className="convo-ask-what">
                      <span className="convo-ask-label">{o.label}</span>
                      {o.description && <span className="convo-ask-desc">{o.description}</span>}
                    </span>
                  </button>
                )
              })}
            </div>
            {field.custom && (
              <div className="convo-ask-text convo-ask-oc-input-row">
                <input
                  className="input"
                  value={curCustom}
                  maxLength={field.maxLength ?? 4000}
                  disabled={busy || hasExternal}
                  placeholder={field.placeholder || t('permHook.oc.customPlaceholder')}
                  aria-label={field.placeholder || t('permHook.oc.customPlaceholder')}
                  onChange={(e) => {
                    const v = normalizeInlineText(e.target.value)
                    onAct?.()
                    setDraft((prev) => ({
                      ...prev,
                      customText: { ...prev.customText, [field.key]: v },
                      values: { ...prev.values, [field.key]: v.trim() ? v : undefined },
                    }))
                  }}
                />
              </div>
            )}
            {errCode && <p className="err convo-ask-oc-field-err" role="alert">{fieldErrorText(errCode)}</p>}
          </div>
        )
      }

      if (field.type === 'multiselect') {
        const selected = Array.isArray(draft.values[field.key]) ? (draft.values[field.key] as string[]) : []
        const curCustom = draft.customText[field.key] ?? ''
        return (
          <div key={field.key} className="convo-ask-field">
            <div className="convo-ask-field-head">
              <span className="convo-ask-field-label">
                {label}
                {field.required ? ' *' : ''}
              </span>
            </div>
            {field.description && <p className="convo-ask-desc">{field.description}</p>}
            <p className="convo-ask-hint">{t('ask.many')}</p>
            <div className="convo-ask-opts" role="group" aria-label={label}>
              {field.options.map((o) => {
                const isTicked = selected.includes(o.value)
                return (
                  <button
                    key={o.value}
                    type="button"
                    className={'convo-ask-opt' + (isTicked ? ' is-ticked' : '')}
                    disabled={busy || hasExternal}
                    aria-pressed={isTicked}
                    onClick={() => setValue(field.key, toggleOpenCodeMultiselect(draft.values[field.key], o.value))}
                  >
                    <span className="convo-ask-key">{isTicked ? '✓' : ''}</span>
                    <span className="convo-ask-what">
                      <span className="convo-ask-label">{o.label}</span>
                      {o.description && <span className="convo-ask-desc">{o.description}</span>}
                    </span>
                  </button>
                )
              })}
            </div>
            {field.custom && (
              <div className="convo-ask-text convo-ask-oc-input-row">
                <input
                  className="input"
                  value={curCustom}
                  maxLength={4000}
                  disabled={busy || hasExternal}
                  placeholder={t('permHook.oc.customPlaceholder')}
                  aria-label={t('permHook.oc.customPlaceholder')}
                  onChange={(e) => {
                    const v = normalizeInlineText(e.target.value)
                    onAct?.()
                    setDraft((prev) => ({
                      ...prev,
                      customText: { ...prev.customText, [field.key]: v },
                      values: {
                        ...prev.values,
                        [field.key]: setOpenCodeMultiselectCustom(prev.values[field.key], prev.customText[field.key], v),
                      },
                    }))
                  }}
                />
              </div>
            )}
            {errCode && <p className="err convo-ask-oc-field-err" role="alert">{fieldErrorText(errCode)}</p>}
          </div>
        )
      }

      if (field.type === 'number' || field.type === 'integer') {
        const rawText = draft.rawNumbers[field.key] ?? ''
        return (
          <div key={field.key} className="convo-ask-field">
            <div className="convo-ask-field-head">
              <span className="convo-ask-field-label">
                {label}
                {field.required ? ' *' : ''}
              </span>
            </div>
            {field.description && <p className="convo-ask-desc">{field.description}</p>}
            <div className="convo-ask-text convo-ask-oc-input-row">
              <input
                type="number"
                step={field.type === 'integer' ? '1' : 'any'}
                min={field.minimum}
                max={field.maximum}
                className="input"
                value={rawText}
                disabled={busy || hasExternal}
                aria-label={label}
                onChange={(e) => {
                  const raw = e.target.value
                  onAct?.()
                  setFieldErrors((prev) => {
                    if (!prev[field.key]) return prev
                    const next = { ...prev }
                    delete next[field.key]
                    return next
                  })
                  const parsed = parseNumberInput(raw, field.type === 'integer')
                  setDraft((prev) => ({
                    ...prev,
                    rawNumbers: { ...prev.rawNumbers, [field.key]: raw },
                    values: { ...prev.values, [field.key]: parsed },
                  }))
                }}
              />
            </div>
            {errCode && <p className="err convo-ask-oc-field-err" role="alert">{fieldErrorText(errCode)}</p>}
          </div>
        )
      }

      // Plain string input.
      if (field.type !== 'string') return null
      const strVal = typeof draft.values[field.key] === 'string' ? (draft.values[field.key] as string) : ''
      return (
        <div key={field.key} className="convo-ask-field">
          <div className="convo-ask-field-head">
            <span className="convo-ask-field-label">
              {label}
              {field.required ? ' *' : ''}
            </span>
          </div>
          {field.description && <p className="convo-ask-desc">{field.description}</p>}
          <div className="convo-ask-text convo-ask-oc-input-row">
            <input
              type={field.format === 'email' ? 'email' : field.format === 'uri' ? 'url' : 'text'}
              className="input"
              value={strVal}
              maxLength={field.maxLength ?? 4000}
              disabled={busy || hasExternal}
              placeholder={field.placeholder || t('own.answer')}
              aria-label={label}
              onChange={(e) => setValue(field.key, normalizeInlineText(e.target.value))}
            />
          </div>
          {errCode && <p className="err convo-ask-oc-field-err" role="alert">{fieldErrorText(errCode)}</p>}
        </div>
      )
    }

    return (
      <div className="convo-ask is-new" role="group" aria-label={heading} aria-busy={busy}>
        {error && (
          <p className="err convo-ask-err-top" role="alert">
            {error}
          </p>
        )}
        <div className="convo-ask-q">{heading}</div>
        {hasExternal && (
          <p className="convo-ask-desc is-lasting" role="status">
            {t('permHook.oc.externalHint')}
          </p>
        )}
        <form
          className="convo-ask-oc-form"
          onSubmit={(e) => {
            e.preventDefault()
            handleFormSubmit()
          }}
        >
          <div className="convo-ask-fields">{visible.map(renderField)}</div>
          <div className="convo-ask-more">
            {!singlePick && !hasExternal && (
              <button type="submit" className="btn btn-primary convo-ask-go" disabled={busy}>
                {t('permHook.submitAnswers')}
              </button>
            )}
            <button
              type="button"
              className="btn btn-ghost btn-sm convo-ask-act"
              disabled={busy}
              onClick={() => void submit({ behavior: 'cancel' })}
            >
              {t('permHook.cancel')}
            </button>
          </div>
        </form>
      </div>
    )
  }

  // OpenCode permission request card.
  const action = perm?.action || request.tool_name
  const resources = perm?.resources ?? []
  const save = perm?.save ?? []
  const message = perm?.message
  const heading = t('permHook.toolApproval', { tool: action })
  const resourceText = resources.join('\n')
  const resourceField =
    resourceText !== ''
      ? buildApprovalField('resources', t('permHook.oc.resources'), resourceText, true)
      : null
  const shownResources = resourceField
    ? resourceField.collapsible && !resourcesExpanded
      ? resourceField.preview
      : resourceField.value
    : ''
  const cleanNote = normalizeInlineText(rejectNote).trim()

  return (
    <div className="convo-ask is-new" role="group" aria-label={heading} aria-busy={busy}>
      {error && (
        <p className="err convo-ask-err-top" role="alert">
          {error}
        </p>
      )}
      <div className="convo-ask-q">{heading}</div>
      {(message || resourceField) && (
        <div className="convo-ask-asked">
          {message && <p className="convo-ask-desc">{message}</p>}
          {resourceField && (
            <div className="convo-ask-fields">
              <div className="convo-ask-field">
                <div className="convo-ask-field-head">
                  <span className="convo-ask-field-label">{resourceField.label}</span>
                  {resourceField.collapsible && (
                    <button
                      type="button"
                      className="link-btn convo-ask-expand-btn"
                      aria-expanded={resourcesExpanded}
                      onClick={() => setResourcesExpanded((v) => !v)}
                    >
                      {resourcesExpanded
                        ? t('permHook.collapse')
                        : t('permHook.showFull', { n: resourceField.totalChars })}
                    </button>
                  )}
                </div>
                <pre className={'convo-pre convo-ask-block' + (resourcesExpanded ? ' is-expanded' : '')}>
                  {shownResources}
                </pre>
              </div>
            </div>
          )}
        </div>
      )}
      <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
        <button
          type="button"
          className="convo-ask-opt"
          disabled={busy}
          onClick={() => void submit({ behavior: 'once' })}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">1</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t('permHook.oc.allowOnce')}</span>
          </span>
        </button>
        <button
          type="button"
          className="convo-ask-opt"
          disabled={busy}
          onClick={() => void submit({ behavior: 'always' })}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">2</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t('permHook.oc.allowAlways')}</span>
            {save.length > 0 && <span className="convo-ask-desc is-lasting">{save.join(', ')}</span>}
          </span>
        </button>
        <button
          type="button"
          className="convo-ask-opt"
          disabled={busy}
          onClick={() => void submit({ behavior: 'reject', ...(cleanNote ? { message: cleanNote } : {}) })}
        >
          <span className="convo-ask-key is-num" aria-hidden="true">3</span>
          <span className="convo-ask-what">
            <span className="convo-ask-label">{t('permHook.oc.reject')}</span>
          </span>
        </button>
      </div>
      <form
        className="convo-ask-text convo-ask-own convo-ask-amend"
        onSubmit={(e) => {
          e.preventDefault()
          if (!busy && cleanNote) {
            void submit({ behavior: 'reject', message: cleanNote })
          }
        }}
      >
        <input
          className="input"
          value={rejectNote}
          maxLength={2000}
          disabled={busy}
          placeholder={t('permHook.oc.rejectNotePlaceholder')}
          aria-label={t('permHook.oc.rejectNotePlaceholder')}
          autoCapitalize="none"
          autoCorrect="off"
          onChange={(e) => {
            const v = normalizeInlineText(e.target.value)
            setRejectNote(v)
            if (v.trim()) onAct?.()
          }}
        />
        <div className="convo-ask-amend-acts">
          <button type="submit" className="btn" disabled={busy || !cleanNote}>
            {t('permHook.denyWithNote')}
          </button>
        </div>
      </form>
    </div>
  )
}
