// Guided in-browser Antigravity account switch modal.
// Uses the official `agy logout` + `agy login --no-browser` host flow and
// offers 1-click batch restart for idle old-account sessions after switching.
// Lazy-loaded via `lazyRetry` to keep the main bundle lean.

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  ArrowLeftRight,
  Check,
  CheckCircle2,
  ClipboardPaste,
  Copy,
  ExternalLink,
  Loader2,
  RotateCw,
  ShieldAlert,
} from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { copyText, Dialog, isCoarse, keysInUse, LoadError, useToast } from '../components/ui'
import { t } from '../i18n'
import { emitSubscriptionQuotaInvalidate, quotaPlanLabel } from './quotaPlan'
import {
  AGY_SWITCH_BATCH_RESTART_TIMEOUT_MS,
  AGY_SWITCH_POLL_INTERVAL_MS,
  AGY_SWITCH_SUBMIT_TIMEOUT_MS,
  agySwitchCandidateKey,
  categorizeAgySwitchSessions,
  extractQuotaRemainingParts,
  getBusySessionReasons,
  isAgySwitchCancellablePhase,
  isAgySwitchGuardPhase,
  isAgySwitchPollingPhase,
  shouldOfferSharedServerRestart,
  type AgyBatchRestartRequest,
  type AgyBatchRestartResponse,
  type AgyBatchRestartResult,
  type AgySwitchCandidateSession,
  type AgySwitchFlowState,
  type AgySwitchPreviewResponse,
  type QuotaRemainingPart,
} from './agyAccountSwitchLogic'
import { emitAgyAccountSwitchCompleted, type AgyAccountSwitchRequest } from './agyAccountSwitchModal'

function formatRemainingParts(parts: readonly QuotaRemainingPart[]): string {
  if (parts.length === 0) return t('subs.noWindows')
  return parts
    .map((p) => {
      if (p.expired) {
        if (!p.activeOnHost) {
          return `${t(p.kind === 'five_hour' ? 'quota.fiveHour' : 'quota.weekly')} ${t('quota.pastResetShort')}`
        }
        return t(p.kind === 'five_hour' ? 'wb.quotaResetFiveHour' : 'wb.quotaResetWeekly')
      }
      return t(p.kind === 'five_hour' ? 'wb.quotaRemainingFiveHour' : 'wb.quotaRemainingWeekly', {
        n: p.remainingPct,
      })
    })
    .join(' · ')
}

function formatBusyReasonLabel(
  reason: ReturnType<typeof getBusySessionReasons>[number],
): string {
  switch (reason.kind) {
    case 'turn':
      return t('agySwitch.busyTurn')
    case 'subagents':
      return t('agySwitch.busySubagents', { n: reason.count ?? 1 })
    case 'bg_cmds':
      return t('agySwitch.busyBgCmds', { n: reason.count ?? 1 })
    case 'shared_server':
      return t('agySwitch.busySharedServer')
    default:
      return t('agySwitch.busyGeneric')
  }
}

function formatBatchRestartError(result: AgyBatchRestartResult): string {
  switch (result.error_code) {
    case 'shared_server_restart_failed':
      return t('agySwitch.errSharedServerRestartFailed')
    case 'host_account_changed':
      return t('agySwitch.errHostAccountChanged')
    case 'batch_timeout':
      return t('agySwitch.errBatchTimeout')
    default:
      return result.error_message || result.error_code || t('agySwitch.resultFailed')
  }
}

export interface AgyAccountSwitchBodyProps {
  loadingPreview: boolean
  previewError: string | null
  preview: AgySwitchPreviewResponse | null
  flow: AgySwitchFlowState | null
  currentAgySid?: string
  nowSec: number
  starting: boolean
  submitting: boolean
  cancelling: boolean
  restarting: boolean
  code: string
  selectedPlanIndex: number | null
  submitError: string | null
  copiedUrl: boolean
  selectedKeys: ReadonlySet<string>
  restartSharedServer: boolean
  batchResults: ReadonlyMap<string, AgyBatchRestartResult> | null
  batchError: string | null
  codeInputRef?: React.RefObject<HTMLInputElement | null>
  onRetryPreview: () => void
  onStartFlow: () => void
  onCodeChange: (next: string) => void
  onSelectPlan: (index: number) => void
  onOpenAuthUrl: () => void
  onCopyAuthUrl: () => void
  onPasteCode: () => void
  onSubmitCode: () => void
  onSubmitPlan: () => void
  onCancelFlow: () => void
  onToggleSession: (key: string) => void
  onToggleSharedServer: (checked: boolean) => void
  onBatchRestart: () => void
  onRestartFlow: () => void
  onClose: () => void
}

export function AgyAccountSwitchBody({
  loadingPreview,
  previewError,
  preview,
  flow,
  currentAgySid,
  nowSec,
  starting,
  submitting,
  cancelling,
  restarting,
  code,
  selectedPlanIndex,
  submitError,
  copiedUrl,
  selectedKeys,
  restartSharedServer,
  batchResults,
  batchError,
  codeInputRef,
  onRetryPreview,
  onStartFlow,
  onCodeChange,
  onSelectPlan,
  onOpenAuthUrl,
  onCopyAuthUrl,
  onPasteCode,
  onSubmitCode,
  onSubmitPlan,
  onCancelFlow,
  onToggleSession,
  onToggleSharedServer,
  onBatchRestart,
  onRestartFlow,
  onClose,
}: AgyAccountSwitchBodyProps) {
  if (loadingPreview) {
    return (
      <div className="agy-switch-body">
        <div className="agy-switch-status" role="status">
          <Loader2 size={16} className="spin" aria-hidden="true" />
          <span>{t('agySwitch.loadingPreview')}</span>
        </div>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>
            {t('common.cancel')}
          </button>
        </div>
      </div>
    )
  }

  if (previewError && !preview && !flow) {
    return (
      <div className="agy-switch-body">
        <LoadError text={previewError} onRetry={onRetryPreview} />
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>
            {t('common.close')}
          </button>
        </div>
      </div>
    )
  }

  // Stage 1 — Preview & Account Comparison (before any logout!)
  if (!flow) {
    const otherAccounts = preview?.other_accounts ?? []
    const sessionCount = preview?.sessions?.length ?? 0
    const currentAccount = !preview?.signed_out && preview?.current_account ? preview.current_account : ''

    return (
      <div className="agy-switch-body">
        <div className="agy-switch-card">
          <div className="agy-switch-kv">
            <span className="agy-switch-k">{t('agySwitch.currentStatusLabel')}</span>
            <span className="agy-switch-v" title={currentAccount || undefined}>
              {currentAccount || t('agySwitch.notSignedIn')}
            </span>
          </div>
          <p className="agy-switch-summary">
            {sessionCount > 0
              ? t('agySwitch.openSessionsSummary', { n: sessionCount })
              : t('agySwitch.noOpenSessionsSummary')}
          </p>
        </div>

        {otherAccounts.length > 0 && (
          <div className="agy-switch-section">
            <div className="agy-switch-section-head">{t('agySwitch.otherAccountsHeading')}</div>
            <div className="agy-switch-acct-list">
              {otherAccounts.map((other) => {
                const plan = quotaPlanLabel(other.plan)
                const parts = extractQuotaRemainingParts(
                  { groups: other.groups },
                  nowSec,
                  Boolean(other.active_on_host),
                )
                return (
                  <div key={other.account} className="agy-switch-acct-item">
                    <div className="agy-switch-acct-top">
                      <span className="agy-switch-acct-email" title={other.account}>
                        {other.account}
                      </span>
                      <span className="agy-switch-acct-badges">
                        {other.active_on_host && (
                          <span className="agy-switch-pill is-ok">{t('quota.activeOnHostBadge')}</span>
                        )}
                        {plan && (
                          <span className="agy-switch-pill" title={plan}>
                            {plan}
                          </span>
                        )}
                      </span>
                    </div>
                    <div className="agy-switch-acct-quota tnum">{formatRemainingParts(parts)}</div>
                  </div>
                )
              })}
            </div>
          </div>
        )}

        <div className="agy-switch-notice" role="note">
          <AlertTriangle size={14} className="agy-switch-notice-ic" aria-hidden="true" />
          <span>{t('agySwitch.logoutWarning')}</span>
        </div>

        {submitError && (
          <p className="agy-switch-error" role="alert">
            {submitError}
          </p>
        )}

        <div className="dialog-actions">
          <button type="button" className="btn" disabled={starting} onClick={onClose}>
            {t('common.cancel')}
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={starting}
            aria-busy={starting || undefined}
            onClick={onStartFlow}
          >
            {starting ? t('agySwitch.startingFlow') : t('agySwitch.getAuthLinkBtn')}
          </button>
        </div>
      </div>
    )
  }

  // Stage 2a — Starting or Verifying
  if (flow.phase === 'starting' || flow.phase === 'verifying') {
    const isVerifying = flow.phase === 'verifying'
    return (
      <div className="agy-switch-body">
        <div className="agy-switch-status" role="status" aria-live="polite">
          <Loader2 size={16} className="spin" aria-hidden="true" />
          <span>{isVerifying ? t('agySwitch.verifyingStatus') : t('agySwitch.startingStatus')}</span>
        </div>
        <div className="dialog-actions">
          <button
            type="button"
            className="btn"
            disabled={cancelling}
            onClick={onCancelFlow}
          >
            {cancelling ? t('agySwitch.cancelling') : t('agySwitch.cancelLogin')}
          </button>
        </div>
      </div>
    )
  }

  // Stage 2b — Awaiting OAuth code
  if (flow.phase === 'awaiting_code') {
    return (
      <form
        className="agy-switch-body"
        onSubmit={(e) => {
          e.preventDefault()
          onSubmitCode()
        }}
      >
        <div className="agy-switch-step">
          <div className="agy-switch-step-head">
            <span className="agy-switch-step-num" aria-hidden="true">1</span>
            <span>{t('agySwitch.stepOpenAuth')}</span>
          </div>
          <div className="agy-switch-link-acts">
            <button
              type="button"
              className="btn btn-primary agy-switch-open-btn"
              disabled={!flow.auth_url || submitting || cancelling}
              onClick={onOpenAuthUrl}
            >
              <ExternalLink size={14} aria-hidden="true" />
              <span>{t('agySwitch.openGoogleLogin')}</span>
            </button>
            <button
              type="button"
              className="btn agy-switch-copy-btn"
              disabled={!flow.auth_url || submitting || cancelling}
              onClick={onCopyAuthUrl}
            >
              {copiedUrl ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
              <span>{copiedUrl ? t('common.copied') : t('agySwitch.copyLink')}</span>
            </button>
          </div>
          <p className="agy-switch-hint">{t('agySwitch.copyLinkTip')}</p>
        </div>

        <div className="agy-switch-step">
          <div className="agy-switch-step-head">
            <span className="agy-switch-step-num" aria-hidden="true">2</span>
            <span>{t('agySwitch.stepPasteCode')}</span>
          </div>
          <div className="agy-switch-code-row">
            <input
              ref={codeInputRef}
              type="text"
              className="input agy-switch-code-input"
              value={code}
              onChange={(e) => onCodeChange(e.target.value)}
              placeholder={t('agySwitch.codePlaceholder')}
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              data-touch-nofocus=""
              disabled={submitting || cancelling}
              aria-label={t('agySwitch.codePlaceholder')}
            />
            <button
              type="button"
              className="btn agy-switch-paste-btn"
              disabled={submitting || cancelling}
              onClick={onPasteCode}
              title={t('agySwitch.pasteBtn')}
            >
              <ClipboardPaste size={14} aria-hidden="true" />
              <span>{t('agySwitch.pasteBtn')}</span>
            </button>
          </div>
        </div>

        {submitError && (
          <p className="agy-switch-error" role="alert">
            {submitError}
          </p>
        )}

        <div className="dialog-actions">
          <button
            type="button"
            className="btn"
            disabled={submitting || cancelling}
            onClick={onCancelFlow}
          >
            {cancelling ? t('agySwitch.cancelling') : t('agySwitch.cancelLogin')}
          </button>
          <button
            type="submit"
            className="btn btn-primary"
            disabled={!code.trim() || submitting || cancelling}
            aria-busy={submitting || undefined}
          >
            {submitting ? t('agySwitch.submittingLogin') : t('agySwitch.completeLoginBtn')}
          </button>
        </div>
      </form>
    )
  }

  // Stage 2c — Awaiting plan selection
  if (flow.phase === 'awaiting_plan') {
    const plans = flow.plans ?? []
    return (
      <form
        className="agy-switch-body"
        onSubmit={(e) => {
          e.preventDefault()
          onSubmitPlan()
        }}
      >
        <p className="agy-switch-summary">{t('agySwitch.selectPlanHint')}</p>
        <div className="agy-switch-plan-list" role="radiogroup" aria-label={t('agySwitch.selectPlanHeading')}>
          {plans.map((p) => {
            const checked = selectedPlanIndex === p.index
            return (
              <label
                key={p.index}
                className={'agy-switch-plan-opt' + (checked ? ' is-selected' : '')}
              >
                <input
                  type="radio"
                  name="agy-switch-plan"
                  checked={checked}
                  disabled={submitting || cancelling}
                  onChange={() => onSelectPlan(p.index)}
                />
                <span className="agy-switch-plan-label">{p.label}</span>
              </label>
            )
          })}
        </div>

        {submitError && (
          <p className="agy-switch-error" role="alert">
            {submitError}
          </p>
        )}

        <div className="dialog-actions">
          <button
            type="button"
            className="btn"
            disabled={submitting || cancelling}
            onClick={onCancelFlow}
          >
            {cancelling ? t('agySwitch.cancelling') : t('agySwitch.cancelLogin')}
          </button>
          <button
            type="submit"
            className="btn btn-primary"
            disabled={selectedPlanIndex === null || submitting || cancelling}
            aria-busy={submitting || undefined}
          >
            {submitting ? t('agySwitch.submittingPlan') : t('agySwitch.confirmPlanBtn')}
          </button>
        </div>
      </form>
    )
  }

  // Failed / Cancelled
  if (flow.phase === 'failed' || flow.phase === 'cancelled') {
    return (
      <div className="agy-switch-body">
        <div className="agy-switch-fail" role="alert">
          <AlertTriangle size={15} aria-hidden="true" />
          <div className="agy-switch-fail-body">
            <div className="agy-switch-fail-title">
              {flow.phase === 'cancelled' ? t('agySwitch.cancelledTitle') : t('agySwitch.failedTitle')}
            </div>
            {(flow.error_message || flow.error_code) && (
              <p className="agy-switch-fail-msg">{flow.error_message || flow.error_code}</p>
            )}
          </div>
        </div>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>
            {t('common.close')}
          </button>
          <button type="button" className="btn btn-primary" onClick={onRestartFlow}>
            {t('common.retry')}
          </button>
        </div>
      </div>
    )
  }

  // Stage 3 — Completed + 1-Click Batch Restart of Idle Old-Account Sessions
  const newAccount = flow.new_account || ''
  const planLabel = quotaPlanLabel(flow.quota?.plan)
  const freshQuotaParts = extractQuotaRemainingParts(flow.quota, nowSec, true)
  const categorized = categorizeAgySwitchSessions(
    flow.sessions ?? [],
    newAccount,
    currentAgySid,
  )
  const selectedIdleSessions = categorized.idleEligible.filter((s) =>
    selectedKeys.has(agySwitchCandidateKey(s)),
  )
  const showSharedServerCheckbox =
    !batchResults && shouldOfferSharedServerRestart(selectedIdleSessions, preview)
  const hasAnyRestartCandidates =
    categorized.idleEligible.length > 0 || categorized.busyProtected.length > 0

  return (
    <div className="agy-switch-body">
      <div className="agy-switch-done-head" role="status">
        <CheckCircle2 size={16} className="agy-switch-done-ic" aria-hidden="true" />
        <div className="agy-switch-done-info">
          <div className="agy-switch-done-title">
            <span>{t('agySwitch.switchedTo', { account: newAccount || t('agySwitch.newAccountFallback') })}</span>
            {planLabel && (
              <span className="agy-switch-pill" title={planLabel}>
                {planLabel}
              </span>
            )}
          </div>
          {freshQuotaParts.length > 0 && (
            <div className="agy-switch-done-quota tnum">{formatRemainingParts(freshQuotaParts)}</div>
          )}
        </div>
      </div>

      {categorized.idleEligible.length > 0 && (
        <div className="agy-switch-section">
          <div className="agy-switch-section-head">{t('agySwitch.idleSessionsHeading')}</div>
          <div className="agy-switch-sess-list">
            {categorized.idleEligible.map((s) => {
              const key = agySwitchCandidateKey(s)
              const checked = selectedKeys.has(key)
              const isCurrent = Boolean(currentAgySid && s.agy_sid === currentAgySid)
              const result = batchResults?.get(key)
              return (
                <label
                  key={key}
                  className={
                    'agy-switch-sess-row' +
                    (isCurrent ? ' is-current' : '') +
                    (batchResults ? ' is-locked' : '')
                  }
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    disabled={restarting || Boolean(batchResults)}
                    onChange={() => onToggleSession(key)}
                  />
                  <span className="agy-switch-sess-main">
                    <span className="agy-switch-sess-top">
                      <span className="agy-switch-sess-title" title={s.title || s.agy_sid}>
                        {s.title || s.agy_sid}
                      </span>
                      {isCurrent && (
                        <span className="agy-switch-pill is-accent">{t('agySwitch.currentSessionBadge')}</span>
                      )}
                      <span className="agy-switch-pill">{s.transport}</span>
                    </span>
                    <span className="agy-switch-sess-meta">
                      {s.bound_account && <span>{s.bound_account}</span>}
                      {s.cwd && (
                        <span className="agy-switch-sess-cwd" title={s.cwd}>
                          {s.cwd}
                        </span>
                      )}
                    </span>
                  </span>
                  {result && (
                    <span
                      className={
                        'agy-switch-res-badge' +
                        (result.ok ? ' is-ok' : result.skipped_busy ? ' is-warn' : ' is-err')
                      }
                    >
                      {result.ok ? (
                        <>
                          <Check size={12} aria-hidden="true" />
                          <span>{t('agySwitch.resultRestarted')}</span>
                        </>
                      ) : result.skipped_busy ? (
                        <span>{t('agySwitch.resultSkippedBusy')}</span>
                      ) : (
                        <span>{formatBatchRestartError(result)}</span>
                      )}
                    </span>
                  )}
                </label>
              )
            })}
          </div>
          {showSharedServerCheckbox && (
            <label className="agy-switch-shared-check">
              <input
                type="checkbox"
                checked={restartSharedServer}
                disabled={restarting}
                onChange={(e) => onToggleSharedServer(e.target.checked)}
              />
              <span>{t('agySwitch.restartSharedServerCheck')}</span>
            </label>
          )}
        </div>
      )}

      {categorized.busyProtected.length > 0 && (
        <div className="agy-switch-section">
          <div className="agy-switch-section-head">{t('agySwitch.busySessionsHeading')}</div>
          <p className="agy-switch-hint">{t('agySwitch.busySkippedNote')}</p>
          <div className="agy-switch-sess-list">
            {categorized.busyProtected.map((s) => {
              const key = agySwitchCandidateKey(s)
              const reasons = getBusySessionReasons(s, preview?.shared_server_active_turns)
              const isCurrent = Boolean(currentAgySid && s.agy_sid === currentAgySid)
              return (
                <div key={key} className={'agy-switch-sess-row is-busy' + (isCurrent ? ' is-current' : '')}>
                  <input type="checkbox" checked={false} disabled aria-hidden="true" tabIndex={-1} />
                  <span className="agy-switch-sess-main">
                    <span className="agy-switch-sess-top">
                      <span className="agy-switch-sess-title" title={s.title || s.agy_sid}>
                        {s.title || s.agy_sid}
                      </span>
                      {isCurrent && (
                        <span className="agy-switch-pill is-accent">{t('agySwitch.currentSessionBadge')}</span>
                      )}
                      {reasons.map((r, idx) => (
                        <span key={`${r.kind}-${idx}`} className="agy-switch-pill is-warn">
                          {formatBusyReasonLabel(r)}
                        </span>
                      ))}
                    </span>
                    <span className="agy-switch-sess-meta">
                      {s.bound_account && <span>{s.bound_account}</span>}
                      {s.cwd && (
                        <span className="agy-switch-sess-cwd" title={s.cwd}>
                          {s.cwd}
                        </span>
                      )}
                    </span>
                  </span>
                </div>
              )
            })}
          </div>
        </div>
      )}

      {categorized.unknownAccount.length > 0 && (
        <div className="agy-switch-unknown-note" role="note">
          <ShieldAlert size={14} aria-hidden="true" />
          <span>{t('agySwitch.unknownSessionsNote', { n: categorized.unknownAccount.length })}</span>
        </div>
      )}

      {!hasAnyRestartCandidates && categorized.unknownAccount.length === 0 && (
        <p className="agy-switch-hint">{t('agySwitch.noOldAccountSessions')}</p>
      )}

      {batchError && (
        <p className="agy-switch-error" role="alert">
          {batchError}
        </p>
      )}

      <div className="dialog-actions">
        {!batchResults && categorized.idleEligible.length > 0 ? (
          <>
            <button type="button" className="btn" disabled={restarting} onClick={onClose}>
              {t('agySwitch.skipRestartBtn')}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              disabled={selectedIdleSessions.length === 0 || restarting}
              aria-busy={restarting || undefined}
              onClick={onBatchRestart}
            >
              <RotateCw size={13} className={restarting ? 'spin' : undefined} aria-hidden="true" />
              <span>
                {restarting
                  ? t('agySwitch.restartingSessions')
                  : t('agySwitch.batchRestartBtn', { n: selectedIdleSessions.length })}
              </span>
            </button>
          </>
        ) : (
          <button type="button" className="btn btn-primary" onClick={onClose}>
            {t('agySwitch.doneBtn')}
          </button>
        )}
      </div>
    </div>
  )
}

export function AgyAccountSwitchDialog({
  request,
  onClose,
}: {
  request: AgyAccountSwitchRequest
  onClose: () => void
}) {
  const toast = useToast()
  const { hostId, hostName, currentAgySid, onCompleted } = request
  const onCompletedRef = useRef(onCompleted)
  onCompletedRef.current = onCompleted
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose

  const [loadingPreview, setLoadingPreview] = useState(true)
  const [previewError, setPreviewError] = useState<string | null>(null)
  const [preview, setPreview] = useState<AgySwitchPreviewResponse | null>(null)
  const [flow, setFlow] = useState<AgySwitchFlowState | null>(null)
  const [starting, setStarting] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [cancelling, setCancelling] = useState(false)
  const [restarting, setRestarting] = useState(false)
  const [code, setCode] = useState('')
  const [selectedPlanIndex, setSelectedPlanIndex] = useState<number | null>(null)
  const [submitError, setSubmitError] = useState<string | null>(null)
  const [copiedUrl, setCopiedUrl] = useState(false)
  const [selectedKeys, setSelectedKeys] = useState<Set<string>>(() => new Set())
  const [restartSharedServer, setRestartSharedServer] = useState(true)
  const [batchResults, setBatchResults] = useState<Map<string, AgyBatchRestartResult> | null>(null)
  const [batchError, setBatchError] = useState<string | null>(null)
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000))

  const codeInputRef = useRef<HTMLInputElement | null>(null)
  const completedEmittedFlowRef = useRef<string | null>(null)
  const copiedTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  useEffect(() => {
    return () => {
      clearTimeout(copiedTimerRef.current)
    }
  }, [])

  const loadPreview = useCallback(
    async (signal?: AbortSignal) => {
      setLoadingPreview(true)
      setPreviewError(null)
      try {
        const res = await api<AgySwitchPreviewResponse>(
          'GET',
          `/api/hosts/${hostId}/agy-switch/preview`,
          undefined,
          { signal, timeoutMs: 20000, noEarlyRetry: true },
        )
        if (signal?.aborted) return
        setPreview(res)
        setNowSec(Math.floor(Date.now() / 1000))
      } catch (err) {
        if (signal?.aborted || (err instanceof ApiError && err.code === 'aborted')) return
        setPreviewError(errorText(err))
      } finally {
        if (!signal?.aborted) setLoadingPreview(false)
      }
    },
    [hostId],
  )

  useEffect(() => {
    const ctl = new AbortController()
    completedEmittedFlowRef.current = null
    setFlow(null)
    setCode('')
    setSelectedPlanIndex(null)
    setSubmitError(null)
    setBatchResults(null)
    setBatchError(null)
    void loadPreview(ctl.signal)
    return () => ctl.abort()
  }, [loadPreview])

  // Apply phase transition side effects when flow updates.
  const applyFlowState = useCallback(
    (next: AgySwitchFlowState) => {
      setFlow(next)
      setNowSec(Math.floor(Date.now() / 1000))
      if (next.phase === 'awaiting_plan' && (next.plans?.length ?? 0) > 0) {
        setSelectedPlanIndex((prev) =>
          prev !== null && next.plans!.some((p) => p.index === prev) ? prev : next.plans![0].index,
        )
      }
      if (next.phase === 'completed' && completedEmittedFlowRef.current !== next.flow_id) {
        completedEmittedFlowRef.current = next.flow_id
        emitSubscriptionQuotaInvalidate({
          provider: 'agy',
          host_id: hostId,
          updated_at: Math.floor(Date.now() / 1000),
        })
        emitAgyAccountSwitchCompleted(hostId)
        onCompletedRef.current?.()
        const cat = categorizeAgySwitchSessions(next.sessions ?? [], next.new_account, currentAgySid)
        setSelectedKeys(new Set(cat.idleEligible.map((s) => agySwitchCandidateKey(s))))
        setRestartSharedServer(shouldOfferSharedServerRestart(cat.idleEligible, preview))
        setBatchResults(null)
        setBatchError(null)
      }
    },
    [hostId, preview, currentAgySid],
  )

  // Focus code input automatically ONLY on desktop / hardware keyboard (never on coarse touch!).
  useEffect(() => {
    if (flow?.phase !== 'awaiting_code') return
    if (keysInUse() || !isCoarse()) {
      const id = window.requestAnimationFrame(() => {
        codeInputRef.current?.focus()
      })
      return () => window.cancelAnimationFrame(id)
    }
  }, [flow?.phase, flow?.flow_id])

  // Poll GET /api/hosts/{hostId}/agy-switch/status?flow_id=... every 1.5s ONLY during starting/verifying.
  const pollFlowId = flow?.flow_id ?? ''
  const pollActive = Boolean(pollFlowId && isAgySwitchPollingPhase(flow?.phase))
  useEffect(() => {
    if (!pollActive) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let ctl: AbortController | null = null

    const tick = () => {
      if (stopped) return
      ctl = new AbortController()
      void api<AgySwitchFlowState>(
        'GET',
        `/api/hosts/${hostId}/agy-switch/status?flow_id=${encodeURIComponent(pollFlowId)}`,
        undefined,
        { signal: ctl.signal, timeoutMs: 15000, noEarlyRetry: true },
      )
        .then((next) => {
          if (stopped || ctl?.signal.aborted) return
          applyFlowState(next)
          if (isAgySwitchPollingPhase(next.phase)) {
            timer = setTimeout(tick, AGY_SWITCH_POLL_INTERVAL_MS)
          }
        })
        .catch((err) => {
          if (stopped || ctl?.signal.aborted || (err instanceof ApiError && err.code === 'aborted')) return
          timer = setTimeout(tick, AGY_SWITCH_POLL_INTERVAL_MS)
        })
    }

    timer = setTimeout(tick, AGY_SWITCH_POLL_INTERVAL_MS)
    return () => {
      stopped = true
      clearTimeout(timer)
      ctl?.abort()
    }
  }, [pollActive, pollFlowId, hostId, applyFlowState])

  const handleStartFlow = useCallback(async () => {
    if (starting) return
    setStarting(true)
    setSubmitError(null)
    try {
      const next = await api<AgySwitchFlowState>(
        'POST',
        `/api/hosts/${hostId}/agy-switch/start`,
        {},
        { timeoutMs: 25000 },
      )
      setCode('')
      setSelectedPlanIndex(null)
      applyFlowState(next)
    } catch (err) {
      setSubmitError(errorText(err))
    } finally {
      setStarting(false)
    }
  }, [hostId, starting, applyFlowState])

  const handleSubmitCode = useCallback(async () => {
    const trimmed = code.trim()
    if (!flow?.flow_id || !trimmed || submitting || cancelling) return
    setSubmitting(true)
    setSubmitError(null)
    try {
      const next = await api<AgySwitchFlowState>(
        'POST',
        `/api/hosts/${hostId}/agy-switch/submit`,
        { flow_id: flow.flow_id, code: trimmed },
        { timeoutMs: AGY_SWITCH_SUBMIT_TIMEOUT_MS },
      )
      applyFlowState(next)
    } catch (err) {
      setSubmitError(errorText(err))
    } finally {
      setSubmitting(false)
    }
  }, [code, flow?.flow_id, hostId, submitting, cancelling, applyFlowState])

  const handleSubmitPlan = useCallback(async () => {
    if (!flow?.flow_id || selectedPlanIndex === null || submitting || cancelling) return
    setSubmitting(true)
    setSubmitError(null)
    try {
      const next = await api<AgySwitchFlowState>(
        'POST',
        `/api/hosts/${hostId}/agy-switch/submit`,
        { flow_id: flow.flow_id, plan_index: selectedPlanIndex },
        { timeoutMs: AGY_SWITCH_SUBMIT_TIMEOUT_MS },
      )
      applyFlowState(next)
    } catch (err) {
      setSubmitError(errorText(err))
    } finally {
      setSubmitting(false)
    }
  }, [flow?.flow_id, selectedPlanIndex, hostId, submitting, cancelling, applyFlowState])

  const handleCancelFlow = useCallback(async () => {
    if (cancelling) return
    const activeFlowId = flow?.flow_id
    if (activeFlowId && isAgySwitchCancellablePhase(flow?.phase)) {
      setCancelling(true)
      try {
        await api<AgySwitchFlowState>(
          'POST',
          `/api/hosts/${hostId}/agy-switch/cancel`,
          { flow_id: activeFlowId },
          { timeoutMs: 15000 },
        )
      } catch {
        // Still invalidate & close even if cancel endpoint reports already-finished.
      } finally {
        emitSubscriptionQuotaInvalidate({
          provider: 'agy',
          host_id: hostId,
          updated_at: Math.floor(Date.now() / 1000),
        })
        emitAgyAccountSwitchCompleted(hostId)
        setCancelling(false)
      }
    }
    onCloseRef.current()
  }, [cancelling, flow?.flow_id, flow?.phase, hostId])

  const handleRequestClose = useCallback(() => {
    if (submitting || cancelling || restarting) return
    if (flow?.flow_id && isAgySwitchCancellablePhase(flow.phase)) {
      void handleCancelFlow()
      return
    }
    onCloseRef.current()
  }, [submitting, cancelling, restarting, flow?.flow_id, flow?.phase, handleCancelFlow])

  const handleOpenAuthUrl = useCallback(() => {
    if (!flow?.auth_url) return
    window.open(flow.auth_url, '_blank', 'noopener,noreferrer')
  }, [flow?.auth_url])

  const handleCopyAuthUrl = useCallback(() => {
    if (!flow?.auth_url) return
    void copyText(flow.auth_url).then((ok) => {
      if (ok) {
        setCopiedUrl(true)
        clearTimeout(copiedTimerRef.current)
        copiedTimerRef.current = setTimeout(() => setCopiedUrl(false), 2000)
        toast(t('agySwitch.linkCopied'))
      } else {
        toast(t('agySwitch.copyFailed'), true)
      }
    })
  }, [flow?.auth_url, toast])

  const handlePasteCode = useCallback(async () => {
    try {
      if (typeof navigator === 'undefined' || !navigator.clipboard?.readText) {
        toast(t('agySwitch.pasteUnavailable'), true)
        return
      }
      const text = (await navigator.clipboard.readText()).trim()
      if (!text) {
        toast(t('agySwitch.clipboardEmpty'), true)
        return
      }
      setCode(text)
      setSubmitError(null)
    } catch {
      toast(t('agySwitch.pasteUnavailable'), true)
    }
  }, [toast])

  const handleToggleSession = useCallback((key: string) => {
    setSelectedKeys((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }, [])

  const idleEligible = useMemo(() => {
    if (flow?.phase !== 'completed') return [] as AgySwitchCandidateSession[]
    return categorizeAgySwitchSessions(
      flow.sessions ?? [],
      flow.new_account,
      currentAgySid,
    ).idleEligible
  }, [flow?.phase, flow?.sessions, flow?.new_account, currentAgySid])

  const handleBatchRestart = useCallback(async () => {
    if (restarting || flow?.phase !== 'completed') return
    const selected = idleEligible.filter((s) => selectedKeys.has(agySwitchCandidateKey(s)))
    if (selected.length === 0) return
    const offerShared = shouldOfferSharedServerRestart(selected, preview)
    setRestarting(true)
    setBatchError(null)
    try {
      const body: AgyBatchRestartRequest = {
        targets: selected.map((s) => ({
          work_session_id: s.work_session_id,
          pane: s.pane,
          agy_sid: s.agy_sid,
        })),
        ...(offerShared ? { restart_shared_server: restartSharedServer } : {}),
        ...(flow.new_account ? { expected_host_account: flow.new_account } : {}),
      }
      const res = await api<AgyBatchRestartResponse>(
        'POST',
        `/api/hosts/${hostId}/agy-switch/batch-restart`,
        body,
        { timeoutMs: AGY_SWITCH_BATCH_RESTART_TIMEOUT_MS },
      )
      const map = new Map<string, AgyBatchRestartResult>()
      for (const r of res.results ?? []) {
        map.set(agySwitchCandidateKey(r), r)
      }
      setBatchResults(map)
      emitSubscriptionQuotaInvalidate({
        provider: 'agy',
        host_id: hostId,
        updated_at: Math.floor(Date.now() / 1000),
      })
      emitAgyAccountSwitchCompleted(hostId)
      onCompletedRef.current?.()
    } catch (err) {
      setBatchError(errorText(err))
    } finally {
      setRestarting(false)
    }
  }, [restarting, flow?.phase, flow?.new_account, idleEligible, selectedKeys, preview, hostId, restartSharedServer])

  const handleRestartFlow = useCallback(() => {
    completedEmittedFlowRef.current = null
    setFlow(null)
    setCode('')
    setSelectedPlanIndex(null)
    setSubmitError(null)
    setBatchResults(null)
    setBatchError(null)
    void loadPreview()
  }, [loadPreview])

  const displayHostName = preview?.host_name || hostName || ''
  const busy = starting || submitting || cancelling || restarting
  const guard = isAgySwitchGuardPhase(flow?.phase)

  return (
    <Dialog
      title={t('agySwitch.title')}
      sub={displayHostName ? t('agySwitch.hostSub', { host: displayHostName }) : undefined}
      icon={<ArrowLeftRight size={16} />}
      className="agy-switch-dialog"
      guard={guard}
      busy={busy}
      onClose={handleRequestClose}
      dialogProps={{ 'data-touch-nofocus': '' } as React.HTMLAttributes<HTMLDivElement>}
    >
      <AgyAccountSwitchBody
        loadingPreview={loadingPreview}
        previewError={previewError}
        preview={preview}
        flow={flow}
        currentAgySid={currentAgySid}
        nowSec={nowSec}
        starting={starting}
        submitting={submitting}
        cancelling={cancelling}
        restarting={restarting}
        code={code}
        selectedPlanIndex={selectedPlanIndex}
        submitError={submitError}
        copiedUrl={copiedUrl}
        selectedKeys={selectedKeys}
        restartSharedServer={restartSharedServer}
        batchResults={batchResults}
        batchError={batchError}
        codeInputRef={codeInputRef}
        onRetryPreview={() => void loadPreview()}
        onStartFlow={() => void handleStartFlow()}
        onCodeChange={(next) => {
          setCode(next)
          if (submitError) setSubmitError(null)
        }}
        onSelectPlan={setSelectedPlanIndex}
        onOpenAuthUrl={handleOpenAuthUrl}
        onCopyAuthUrl={handleCopyAuthUrl}
        onPasteCode={() => void handlePasteCode()}
        onSubmitCode={() => void handleSubmitCode()}
        onSubmitPlan={() => void handleSubmitPlan()}
        onCancelFlow={() => void handleCancelFlow()}
        onToggleSession={handleToggleSession}
        onToggleSharedServer={setRestartSharedServer}
        onBatchRestart={() => void handleBatchRestart()}
        onRestartFlow={handleRestartFlow}
        onClose={handleRequestClose}
      />
    </Dialog>
  )
}
