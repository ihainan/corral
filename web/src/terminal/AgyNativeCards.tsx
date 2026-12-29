import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ApiError, errorText } from '../api'
import { t } from '../i18n'

function useMountedRef() {
  const ref = useRef(true)
  useEffect(() => {
    ref.current = true
    return () => {
      ref.current = false
    }
  }, [])
  return ref
}

function renderCardShell(
  className: string,
  heading: string,
  busy: boolean,
  kind: string,
  digestAttr: Record<string, string>,
  children: ReactNode,
) {
  return (
    <div className={className} role="group" aria-label={heading} aria-busy={busy} data-card-kind={kind} {...digestAttr}>
      {children}
    </div>
  )
}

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

function formatAgyCardError(
  e: unknown,
  screenChangedKey: 'agy.trust.screenChanged' | 'agy.survey.screenChanged' | 'startup.update.screenChanged',
  notWaitingKey: 'agy.trust.notWaiting' | 'agy.survey.notWaiting' | 'startup.update.notWaiting',
): string {
  if (e instanceof ApiError) {
    if (e.code === 'screen_changed') return t(screenChangedKey)
    if (e.code === 'not_waiting') return t(notWaitingKey)
    if (e.code === 'agent_changed') return t('agents.changedRefresh')
  }
  return errorText(e)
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
  const mountedRef = useMountedRef()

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
      setError(formatAgyCardError(e, 'agy.trust.screenChanged', 'agy.trust.notWaiting'))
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

  return renderCardShell(
    inDialog
      ? 'convo-agy-trust is-dialog'
      : 'convo-ask convo-agy-trust' + (aboveComposer ? ' is-above-composer' : '') + (fresh ? ' is-new' : ''),
    heading,
    busy,
    'agy_workspace_trust',
    { 'data-trust-digest': trustDigest },
    inner,
  )
}

export type AgySurveyChoice = '1' | '2' | '3' | '0'

export interface AgyProactiveFeedbackCardProps {
  surveyDigest: string
  onSubmitChoice?: (choice: AgySurveyChoice) => Promise<void>
  onDismiss?: () => Promise<void>
  onOpenTerminal?: () => void
  onRefresh?: () => void
  fresh?: boolean
  inDialog?: boolean
  aboveComposer?: boolean
}

const AGY_SURVEY_OPTIONS: ReadonlyArray<
  readonly [AgySurveyChoice, 'good' | 'fine' | 'bad' | 'skip', 'agy.survey.good' | 'agy.survey.fine' | 'agy.survey.bad' | 'agy.survey.skip']
> = [
  ['1', 'good', 'agy.survey.good'],
  ['2', 'fine', 'agy.survey.fine'],
  ['3', 'bad', 'agy.survey.bad'],
  ['0', 'skip', 'agy.survey.skip'],
]

// Native 4-choice experience feedback card for Antigravity CLI's
// `ProactiveFeedbackModel` ([1] Good, [2] Fine, [3] Bad, [0] Skip). Calls
// POST /api/sessions/{id}/conversation/agy-dismiss-survey with the chosen key,
// and shows an "Open terminal" escape hatch only when an error is displayed.
export function AgyProactiveFeedbackCard({
  surveyDigest,
  onSubmitChoice,
  onDismiss,
  onOpenTerminal,
  onRefresh,
  fresh = false,
  inDialog = false,
  aboveComposer = false,
}: AgyProactiveFeedbackCardProps) {
  const [busyChoice, setBusyChoice] = useState<AgySurveyChoice | null>(null)
  const [error, setError] = useState('')
  const inFlightRef = useRef(false)
  const mountedRef = useMountedRef()

  useEffect(() => {
    setError('')
  }, [surveyDigest])

  const busy = busyChoice !== null
  const heading = t('agy.survey.title')

  const handleChoice = async (choice: AgySurveyChoice) => {
    if (inFlightRef.current || busy) return
    if (!onSubmitChoice && !(choice === '0' && onDismiss)) return
    inFlightRef.current = true
    setBusyChoice(choice)
    setError('')
    try {
      if (onSubmitChoice) {
        await onSubmitChoice(choice)
      } else if (choice === '0' && onDismiss) {
        await onDismiss()
      }
    } catch (e) {
      if (!mountedRef.current) return
      setError(formatAgyCardError(e, 'agy.survey.screenChanged', 'agy.survey.notWaiting'))
      onRefresh?.()
    } finally {
      inFlightRef.current = false
      if (mountedRef.current) setBusyChoice(null)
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
      <div className="convo-agy-survey-acts" role="group" aria-label={heading}>
        {AGY_SURVEY_OPTIONS.map(([choice, action, labelKey]) => {
          const isBusyThis = busyChoice === choice
          return (
            <button
              key={choice}
              type="button"
              className={
                'btn btn-ghost convo-agy-survey-btn' +
                (action === 'skip' ? ' is-skip' : '') +
                (isBusyThis ? ' is-sending' : '')
              }
              disabled={busy}
              data-survey-action={action}
              data-survey-choice={choice}
              onClick={() => void handleChoice(choice)}
            >
              <kbd className="convo-agy-survey-kbd">{choice}</kbd>
              <span>
                {isBusyThis
                  ? t(choice === '0' ? 'agy.survey.skipping' : 'agy.survey.submitting')
                  : t(labelKey)}
              </span>
            </button>
          )
        })}
        {Boolean(error) && Boolean(onOpenTerminal) && (
          <button
            type="button"
            className="btn btn-ghost convo-agy-survey-btn"
            disabled={busy}
            data-survey-action="terminal"
            onClick={() => onOpenTerminal?.()}
          >
            {t('convo.openTerminal')}
          </button>
        )}
      </div>
    </>
  )

  return renderCardShell(
    inDialog
      ? 'convo-agy-survey is-dialog'
      : (aboveComposer ? 'convo-agy-survey is-above-composer' : 'convo-ask convo-agy-survey') + (fresh ? ' is-new' : ''),
    heading,
    busy,
    'agy_proactive_feedback',
    { 'data-survey-digest': surveyDigest },
    inner,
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
  const mountedRef = useMountedRef()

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
      setError(formatAgyCardError(e, 'startup.update.screenChanged', 'startup.update.notWaiting'))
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

  return renderCardShell(
    inDialog
      ? 'convo-agy-survey is-dialog'
      : (aboveComposer ? 'convo-agy-survey is-above-composer' : 'convo-ask convo-agy-survey') + (fresh ? ' is-new' : ''),
    heading,
    busy,
    'startup_update',
    { 'data-update-digest': updateDigest },
    inner,
  )
}
