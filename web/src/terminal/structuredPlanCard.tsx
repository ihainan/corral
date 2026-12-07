import { useEffect, useState } from 'react'
import { t } from '../i18n'
import type { ConvoPermissionRequest } from './conversation'
import { Markdown } from './markdown'
import { normalizeInlineText } from './sendText'
import {
  buildExitPlanDecisionPayload,
  type ExitPlanChoiceId,
  type ExitPlanDecisionPayload,
  type StructuredPlanRequest,
} from './structuredPlanLogic'

export function StructuredPlanCard({
  request,
  planReq,
  busy,
  error,
  onAct,
  onSubmit,
  onRelease,
}: {
  request: ConvoPermissionRequest
  planReq: StructuredPlanRequest
  busy: boolean
  error: string
  onAct?: () => void
  onSubmit: (payload: ExitPlanDecisionPayload) => Promise<void> | void
  onRelease: () => Promise<void> | void
}) {
  const [expanded, setExpanded] = useState(false)
  const [feedback, setFeedback] = useState('')
  const [confirmChoice, setConfirmChoice] = useState<ExitPlanChoiceId | null>(null)

  useEffect(() => {
    setExpanded(false)
    setFeedback('')
    setConfirmChoice(null)
  }, [request.id])

  const cleanFeedback = normalizeInlineText(feedback).trim()
  const shownPlan = planReq.collapsible && !expanded ? planReq.preview : planReq.plan
  const keepOption = planReq.options.find((o) => o.behavior === 'deny')

  return (
    <div className="convo-ask is-new" role="group" aria-label={t('permHook.planHeading')} aria-busy={busy}>
      {error && (
        <p className="err convo-ask-err-top" role="alert">
          {error}
        </p>
      )}
      <div className="convo-ask-structured">
        <div className="convo-ask-q">{t('permHook.planHeading')}</div>
        {(planReq.planFilePath || planReq.collapsible) && (
          <div className="convo-ask-field-head">
            <span className="convo-ask-field-label is-raw">{planReq.planFilePath ?? ''}</span>
            {planReq.collapsible && (
              <button
                type="button"
                className="link-btn convo-ask-expand-btn"
                aria-expanded={expanded}
                onClick={() => {
                  onAct?.()
                  setExpanded((v) => !v)
                }}
              >
                {expanded ? t('permHook.collapse') : t('permHook.showFull', { n: planReq.totalChars })}
              </button>
            )}
          </div>
        )}
        {planReq.plan ? (
          <div className={'convo-ask-plan convo-md' + (expanded ? ' is-expanded' : '')}>
            <Markdown text={shownPlan} />
          </div>
        ) : (
          <p className="convo-ask-hint">{t('ask.noPlan')}</p>
        )}
        {planReq.planTruncated && (
          <p className="convo-ask-hint is-warn">{t('permHook.planTruncated')}</p>
        )}
        <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
          {planReq.options.map((opt, idx) => {
            const armed = Boolean(opt.risky && confirmChoice === opt.id)
            return (
              <button
                key={opt.id}
                type="button"
                className={'convo-ask-opt' + (armed ? ' is-confirm' : '')}
                disabled={busy}
                onClick={() => {
                  if (busy) return
                  onAct?.()
                  if (opt.risky && !armed) {
                    setConfirmChoice(opt.id)
                    return
                  }
                  setConfirmChoice(null)
                  void onSubmit(buildExitPlanDecisionPayload(opt, opt.behavior === 'deny' ? cleanFeedback : undefined))
                }}
              >
                <span className="convo-ask-key is-num" aria-hidden="true">
                  {idx + 1}
                </span>
                <span className="convo-ask-what">
                  <span className="convo-ask-label">{t(opt.labelKey)}</span>
                  {opt.risky && (
                    <span className="convo-ask-desc is-lasting">
                      {t(armed ? 'convo.askDangerConfirm' : (opt.hintKey ?? 'convo.askDanger'))}
                    </span>
                  )}
                </span>
              </button>
            )
          })}
        </div>
        <form
          className="convo-ask-text convo-ask-own convo-ask-amend"
          onSubmit={(e) => {
            e.preventDefault()
            if (busy || !cleanFeedback || !keepOption) return
            setConfirmChoice(null)
            void onSubmit(buildExitPlanDecisionPayload(keepOption, cleanFeedback))
          }}
        >
          <input
            className="input"
            value={feedback}
            maxLength={2000}
            disabled={busy}
            placeholder={t('permHook.planFeedbackPlaceholder')}
            aria-label={t('permHook.planFeedbackPlaceholder')}
            autoCapitalize="none"
            autoCorrect="off"
            onChange={(e) => {
              const v = normalizeInlineText(e.target.value)
              setFeedback(v)
              if (v.trim()) onAct?.()
            }}
          />
          <div className="convo-ask-amend-acts">
            <button type="submit" className="btn" disabled={busy || !cleanFeedback}>
              {t('permHook.planKeepWithFeedback')}
            </button>
          </div>
        </form>
        <div className="convo-ask-more">
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-to-term"
            disabled={busy}
            onClick={() => void onRelease()}
          >
            {t('permHook.moveToTerminal')}
          </button>
        </div>
      </div>
    </div>
  )
}
