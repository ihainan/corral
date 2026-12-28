import { useEffect, useRef, useState } from 'react'
import { ApiError, errorText } from '../api'
import { t } from '../i18n'

export interface AgyWorkspaceTrustCardProps {
  agent?: string
  workspacePath: string
  trustDigest: string
  onSubmit: (action: 'trust' | 'exit') => Promise<void>
  onOpenTerminal?: () => void
  onRefresh?: () => void
  fresh?: boolean
  inDialog?: boolean
  aboveComposer?: boolean
}

function startupCardAgentDisplayName(agent?: string): string | null {
  const kind = (agent ?? '').trim().toLowerCase()
  if (kind === 'claude') return 'Claude Code'
  if (kind === 'codex') return 'Codex'
  return null
}

// Native interactive workspace trust confirmation card for Antigravity CLI,
// Claude Code, and Codex. Calls POST /api/sessions/{id}/conversation/agy-trust
// with action "trust" or "exit", keeping a secondary "Open terminal" escape hatch.
export function AgyWorkspaceTrustCard({
  agent,
  workspacePath,
  trustDigest,
  onSubmit,
  onOpenTerminal,
  onRefresh,
  fresh = false,
  inDialog = false,
  aboveComposer = false,
}: AgyWorkspaceTrustCardProps) {
  const [sendingAction, setSendingAction] = useState<'' | 'trust' | 'exit'>('')
  const [error, setError] = useState('')
  const inFlightRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  // Reset stale error when backend delivers a refreshed prompt digest or path.
  useEffect(() => {
    setError('')
  }, [trustDigest, workspacePath])

  const busy = sendingAction !== ''
  const heading = t('agy.trust.title')
  const agentLabel = startupCardAgentDisplayName(agent)
  const trustDesc = agentLabel ? t('agy.trust.descForAgent', { agent: agentLabel }) : t('agy.trust.desc')
  const exitDesc = agentLabel ? t('agy.trust.exitDescForAgent', { agent: agentLabel }) : t('agy.trust.exitDesc')

  const handleAction = async (action: 'trust' | 'exit') => {
    if (inFlightRef.current || busy) return
    inFlightRef.current = true
    setSendingAction(action)
    setError('')
    try {
      await onSubmit(action)
    } catch (e) {
      if (!mountedRef.current) return
      if (e instanceof ApiError && e.code === 'screen_changed') {
        setError(t('agy.trust.screenChanged'))
      } else if (e instanceof ApiError && e.code === 'not_waiting') {
        setError(t('agy.trust.notWaiting'))
      } else if (e instanceof ApiError && e.code === 'agent_changed') {
        setError(t('agents.changedRefresh'))
      } else {
        setError(errorText(e))
      }
      onRefresh?.()
    } finally {
      inFlightRef.current = false
      if (mountedRef.current) setSendingAction('')
    }
  }

  const inner = (
    <>
      {error && (
        <div className="convo-ask-conflict convo-ask-err-top" role="alert">
          <p className="convo-ask-conflict-text">{error}</p>
          {onRefresh && (
            <div className="convo-ask-conflict-actions">
              <button
                type="button"
                className="btn btn-sm convo-ask-act"
                disabled={busy}
                onClick={() => onRefresh()}
              >
                {t('reply.refresh')}
              </button>
            </div>
          )}
        </div>
      )}
      <div className="convo-agy-card-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{trustDesc}</p>
      </div>
      <div className="convo-agy-trust-path-wrap">
        <span className="convo-agy-trust-path-label">{t('agy.trust.pathLabel')}</span>
        <code className="convo-agy-trust-path" data-workspace-path={workspacePath}>
          {workspacePath}
        </code>
      </div>
      <div className="convo-ask-opts convo-agy-trust-opts" role="group" aria-label={heading}>
        <button
          type="button"
          className={'convo-ask-opt' + (sendingAction === 'trust' ? ' is-sending' : '')}
          disabled={busy}
          data-trust-action="trust"
          onClick={() => void handleAction('trust')}
        >
          <span className="convo-ask-what">
            <span className="convo-ask-label">
              {sendingAction === 'trust' ? t('agy.trust.trusting') : t('agy.trust.allow')}
            </span>
            <span className="convo-ask-desc">{t('agy.trust.allowDesc')}</span>
          </span>
        </button>
        <button
          type="button"
          className={'convo-ask-opt is-danger' + (sendingAction === 'exit' ? ' is-sending' : '')}
          disabled={busy}
          data-trust-action="exit"
          onClick={() => void handleAction('exit')}
        >
          <span className="convo-ask-what">
            <span className="convo-ask-label">
              {sendingAction === 'exit' ? t('agy.trust.exiting') : t('agy.trust.exit')}
            </span>
            <span className="convo-ask-desc">{exitDesc}</span>
          </span>
        </button>
      </div>
      {onOpenTerminal && (
        <div className="convo-ask-more">
          <button
            type="button"
            className="btn btn-ghost btn-sm convo-ask-act"
            disabled={busy}
            data-trust-action="terminal"
            onClick={() => onOpenTerminal()}
          >
            {t('convo.openTerminal')}
          </button>
        </div>
      )}
    </>
  )

  if (inDialog) {
    return (
      <div
        className="convo-agy-trust is-dialog"
        role="group"
        aria-label={heading}
        aria-busy={busy}
        data-card-kind="agy_workspace_trust"
        data-trust-digest={trustDigest}
      >
        {inner}
      </div>
    )
  }

  return (
    <div
      className={
        'convo-ask convo-agy-trust' +
        (aboveComposer ? ' is-above-composer' : '') +
        (fresh ? ' is-new' : '')
      }
      role="group"
      aria-label={heading}
      aria-busy={busy}
      data-card-kind="agy_workspace_trust"
      data-trust-digest={trustDigest}
    >
      {inner}
    </div>
  )
}

export interface AgyProactiveFeedbackCardProps {
  surveyDigest: string
  onDismiss: () => Promise<void>
  onOpenTerminal?: () => void
  onRefresh?: () => void
  fresh?: boolean
  inDialog?: boolean
  aboveComposer?: boolean
}

// Native one-click skip card for Antigravity CLI's experience feedback prompt
// (`ProactiveFeedbackModel`). Strictly exposes ONLY "Skip prompt" (sends single
// `'0'` via POST /api/sessions/{id}/conversation/agy-dismiss-survey) and a
// secondary "Open terminal" button — never exposes 1/2/3 rating buttons.
export function AgyProactiveFeedbackCard({
  surveyDigest,
  onDismiss,
  onOpenTerminal,
  onRefresh,
  fresh = false,
  inDialog = false,
  aboveComposer = false,
}: AgyProactiveFeedbackCardProps) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const inFlightRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    setError('')
  }, [surveyDigest])

  const heading = t('agy.survey.title')

  const handleSkip = async () => {
    if (inFlightRef.current || busy) return
    inFlightRef.current = true
    setBusy(true)
    setError('')
    try {
      await onDismiss()
    } catch (e) {
      if (!mountedRef.current) return
      if (e instanceof ApiError && e.code === 'screen_changed') {
        setError(t('agy.survey.screenChanged'))
      } else if (e instanceof ApiError && e.code === 'not_waiting') {
        setError(t('agy.survey.notWaiting'))
      } else if (e instanceof ApiError && e.code === 'agent_changed') {
        setError(t('agents.changedRefresh'))
      } else {
        setError(errorText(e))
      }
      onRefresh?.()
    } finally {
      inFlightRef.current = false
      if (mountedRef.current) setBusy(false)
    }
  }

  const inner = (
    <>
      {error && (
        <p className="convo-agy-survey-err" role="alert">
          {error}
        </p>
      )}
      <div className="convo-agy-card-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{t('agy.survey.desc')}</p>
      </div>
      <div className="convo-agy-survey-acts">
        <button
          type="button"
          className="btn btn-primary convo-agy-survey-btn"
          disabled={busy}
          data-survey-action="skip"
          onClick={() => void handleSkip()}
        >
          {busy ? t('agy.survey.skipping') : t('agy.survey.skip')}
        </button>
        {onOpenTerminal && (
          <button
            type="button"
            className="btn btn-ghost convo-agy-survey-btn"
            disabled={busy}
            data-survey-action="terminal"
            onClick={() => onOpenTerminal()}
          >
            {t('convo.openTerminal')}
          </button>
        )}
      </div>
    </>
  )

  if (inDialog) {
    return (
      <div
        className="convo-agy-survey is-dialog"
        role="group"
        aria-label={heading}
        aria-busy={busy}
        data-card-kind="agy_proactive_feedback"
        data-survey-digest={surveyDigest}
      >
        {inner}
      </div>
    )
  }

  return (
    <div
      className={
        (aboveComposer ? 'convo-agy-survey is-above-composer' : 'convo-ask convo-agy-survey') +
        (fresh ? ' is-new' : '')
      }
      role="group"
      aria-label={heading}
      aria-busy={busy}
      data-card-kind="agy_proactive_feedback"
      data-survey-digest={surveyDigest}
    >
      {inner}
    </div>
  )
}

export interface StartupUpdateSkipCardProps {
  agent?: string
  updateTitle?: string
  updateDigest: string
  onSkip: () => Promise<void>
  onOpenTerminal?: () => void
  onRefresh?: () => void
  fresh?: boolean
  inDialog?: boolean
  aboveComposer?: boolean
}

// Native one-click skip card for startup "Update available" prompts (e.g. Codex,
// Claude Code). Calls POST /api/sessions/{id}/conversation/skip-update with the
// current update_digest and keeps a secondary "Open terminal" escape hatch.
export function StartupUpdateSkipCard({
  agent,
  updateTitle,
  updateDigest,
  onSkip,
  onOpenTerminal,
  onRefresh,
  fresh = false,
  inDialog = false,
  aboveComposer = false,
}: StartupUpdateSkipCardProps) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const inFlightRef = useRef(false)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  useEffect(() => {
    setError('')
  }, [updateDigest, updateTitle])

  const heading = updateTitle?.trim() || t('startup.update.title')
  const agentLabel = startupCardAgentDisplayName(agent)
  const desc = agentLabel ? t('startup.update.descForAgent', { agent: agentLabel }) : t('startup.update.desc')

  const handleSkip = async () => {
    if (inFlightRef.current || busy) return
    inFlightRef.current = true
    setBusy(true)
    setError('')
    try {
      await onSkip()
    } catch (e) {
      if (!mountedRef.current) return
      if (e instanceof ApiError && e.code === 'screen_changed') {
        setError(t('startup.update.screenChanged'))
      } else if (e instanceof ApiError && e.code === 'not_waiting') {
        setError(t('startup.update.notWaiting'))
      } else if (e instanceof ApiError && e.code === 'agent_changed') {
        setError(t('agents.changedRefresh'))
      } else {
        setError(errorText(e))
      }
      onRefresh?.()
    } finally {
      inFlightRef.current = false
      if (mountedRef.current) setBusy(false)
    }
  }

  const inner = (
    <>
      {error && (
        <p className="convo-agy-survey-err" role="alert">
          {error}
        </p>
      )}
      <div className="convo-agy-card-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{desc}</p>
      </div>
      <div className="convo-agy-survey-acts">
        <button
          type="button"
          className="btn btn-primary convo-agy-survey-btn"
          disabled={busy}
          data-update-action="skip"
          onClick={() => void handleSkip()}
        >
          {busy ? t('startup.update.skipping') : t('startup.update.skip')}
        </button>
        {onOpenTerminal && (
          <button
            type="button"
            className="btn btn-ghost convo-agy-survey-btn"
            disabled={busy}
            data-update-action="terminal"
            onClick={() => onOpenTerminal()}
          >
            {t('convo.openTerminal')}
          </button>
        )}
      </div>
    </>
  )

  if (inDialog) {
    return (
      <div
        className="convo-agy-survey is-dialog"
        role="group"
        aria-label={heading}
        aria-busy={busy}
        data-card-kind="startup_update"
        data-update-digest={updateDigest}
      >
        {inner}
      </div>
    )
  }

  return (
    <div
      className={
        (aboveComposer ? 'convo-agy-survey is-above-composer' : 'convo-ask convo-agy-survey') +
        (fresh ? ' is-new' : '')
      }
      role="group"
      aria-label={heading}
      aria-busy={busy}
      data-card-kind="startup_update"
      data-update-digest={updateDigest}
    >
      {inner}
    </div>
  )
}
