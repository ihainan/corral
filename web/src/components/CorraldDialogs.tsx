import { useCallback, useEffect, useState } from 'react'
import { Check, ChevronRight, Copy, Sparkles, TriangleAlert } from 'lucide-react'
import { api, ApiError, errorText, type Forward, type Host, type SessionInfo } from '../api'
import {
  deleteHostWithOptions,
  getCorraldChangelog,
  getCorraldReadme,
  getHostCorrald,
  markCorraldChangelogSeen,
  type CorraldChangelog,
  type CorraldLeftItem,
  type CorraldReadme,
  type CorraldStatus,
  type DeleteHostCleanupSummary,
  type DeleteHostOptions,
} from '../corraldApi'
import {
  buildDiagnostics,
  classifyDeleteHostCleanup,
  corraldFailureKind,
  formatScopeItem as formatScopeItemLogic,
  hasInstalledCorrald,
  otherUsersCount,
  type CorraldFailureKind,
  type CorraldProgressModel,
  type CorraldRemoveOutcome,
} from '../corraldLogic'
import { summarizeHostDeleteImpact } from '../pages/hostsLogic'
import { getLang, hasKey, t, type I18nKey } from '../i18n'
import { Alert, copyText, Dialog, DialogHead, LoadError, useToast } from './ui'
import { Markdown } from '../terminal/markdown'

// Localized step label for corrald operations.
export function corraldStepLabel(step: string): string {
  const clean = step.trim().toLowerCase()
  const key = 'corrald.step.' + clean
  if (clean && hasKey(key)) return t(key as I18nKey)
  return step || t('corrald.step.working')
}

// Localized failure message per consent-design.md "失败处理".
export function corraldFailureText(
  kind: CorraldFailureKind,
  opts?: { os?: string; machineId?: string; message?: string; pid?: number; targetVersion?: string; fallbackVersion?: string },
): { body: string; residue?: string } {
  switch (kind) {
    case 'unsupported_os':
      return {
        body: opts?.os ? t('corrald.err.unsupportedOsNamed', { os: opts.os }) : t('corrald.err.unsupportedOs'),
        residue: t('corrald.residue.none'),
      }
    case 'unsupported_arch':
      return {
        body: t('corrald.err.unsupportedArch'),
        residue: t('corrald.residue.none'),
      }
    case 'home_readonly':
      return {
        body: t('corrald.err.homeReadonly'),
        residue: t('corrald.residue.stageRemoved'),
      }
    case 'no_space':
      return {
        body: t('corrald.err.noSpace'),
        residue: t('corrald.residue.noSpace'),
      }
    case 'sftp_unavailable':
      return {
        body: t('corrald.err.sftpUnavailable'),
        residue: t('corrald.residue.none'),
      }
    case 'streamlocal_unavailable':
      return {
        body: t('corrald.err.streamlocalUnavailable'),
      }
    case 'checksum_mismatch':
      return {
        body: t('corrald.err.checksumMismatch'),
        residue: t('corrald.residue.stageRemoved'),
      }
    case 'checksum_unverifiable':
      return {
        body: t('corrald.err.checksumUnverifiable'),
        residue: t('corrald.residue.stageRemoved'),
      }
    case 'start_failed':
      return {
        body: t('corrald.err.startFailed', { mid: opts?.machineId || '<machine-id>' }),
        residue: t('corrald.residue.startFailed'),
      }
    case 'disconnected':
      return {
        body: t('corrald.err.disconnected'),
        residue: t('corrald.residue.disconnected'),
      }
    case 'update_failed':
      return {
        body: t('corrald.err.updateFailed', {
          next: opts?.targetVersion || '?',
          prev: opts?.fallbackVersion || '?',
        }),
      }
    case 'handoff_failed':
      return {
        body: t('corrald.err.handoffFailed'),
      }
    case 'handoff_in_progress':
      return {
        body: t('corrald.err.handoffInProgress'),
      }
    case 'not_newer':
      return {
        body: t('corrald.err.notNewer'),
      }
    case 'proto_mismatch':
      return {
        body: t('corrald.err.protoMismatch'),
      }
    case 'op_unknown':
      return {
        body: t('corrald.err.opUnknown'),
      }
    case 'stop_failed':
      return {
        body: opts?.pid ? t('corrald.err.stopFailedPid', { pid: opts.pid }) : t('corrald.err.stopFailed'),
      }
    case 'partial':
      return {
        body: t('corrald.err.partial'),
      }
    case 'removing':
      return {
        body: t('corrald.err.removing'),
      }
    default:
      return {
        body: opts?.message || t('corrald.err.other'),
      }
  }
}

// Human-readable label for a manifest scope item (reads/actions/writes/egress/budget/optional).
export function formatScopeItem(item: string): string {
  return formatScopeItemLogic(item, (key, params) => (hasKey(key) ? t(key as I18nKey, params) : null))
}

export function formatCapName(cap: string): string {
  const key = 'corrald.cap.' + cap
  if (hasKey(key)) return t(key as I18nKey)
  return cap
}

export function CorraldCommandBox({ cmd }: { cmd: string }) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    if (await copyText(cmd)) {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    }
  }
  return (
    <div className="alert-cmd">
      <code>{cmd}</code>
      <button
        type="button"
        className="alert-cmd-copy"
        onClick={() => void copy()}
        aria-label={copied ? t('common.copied') : t('common.copy')}
        title={copied ? t('common.copied') : t('common.copy')}
      >
        {copied ? <Check size={14} /> : <Copy size={14} />}
      </button>
    </div>
  )
}

function LeftList({ left }: { left?: CorraldLeftItem[] }) {
  if (!left || left.length === 0) return null
  return (
    <ul className="alert-list">
      {left.map((x, i) => (
        <li key={i}>
          <code>{x.path}</code>
          {x.reason ? ` — ${x.reason}` : ''}
        </li>
      ))}
    </ul>
  )
}

// Detailed documentation dialog backed by GET /api/corrald/readme.
// Used both directly from HostEdit and as the second screen from the Consent Alert.
export function CorraldReadmeDialog({ onClose, onBack }: { onClose: () => void; onBack?: () => void }) {
  const [readme, setReadme] = useState<CorraldReadme | null>(null)
  const [loading, setLoading] = useState(true)
  const [unavailable, setUnavailable] = useState(false)
  const [failed, setFailed] = useState(false)

  const load = useCallback((signal?: AbortSignal) => {
    setLoading(true)
    setFailed(false)
    setUnavailable(false)
    getCorraldReadme(signal, getLang())
      .then((r) => {
        setReadme(r)
        setLoading(false)
      })
      .catch((e) => {
        if (e instanceof ApiError && e.code === 'aborted') return
        if (e instanceof ApiError && e.status === 404) {
          setUnavailable(true)
          setLoading(false)
          return
        }
        setFailed(true)
        setLoading(false)
      })
  }, [])

  useEffect(() => {
    const ctl = new AbortController()
    load(ctl.signal)
    return () => ctl.abort()
  }, [load])

  return (
    <Dialog title={readme?.title || t('corrald.readmeTitle')} onClose={onClose} wide hideTitle className="dlg corrald-readme-dialog">
      <DialogHead title={readme?.title || t('corrald.readmeTitle')} onClose={onClose} />
      <div className="dlg-body">
        {loading ? (
          <p className="loading">{t('common.loading')}</p>
        ) : unavailable ? (
          <p className="hint">{t('corrald.readmeUnavailable')}</p>
        ) : failed ? (
          <LoadError onRetry={() => load()} />
        ) : readme?.format === 'markdown' ? (
          <div className="corrald-readme-md">
            <Markdown text={readme.content} onCopyCode={(c) => void copyText(c)} copyLabel={t('common.copy')} soft />
          </div>
        ) : (
          <pre className="corrald-readme-pre">{readme?.content ?? ''}</pre>
        )}
      </div>
      <div className="dlg-foot">
        {onBack && (
          <button type="button" className="btn" onClick={onBack}>
            {t('common.back')}
          </button>
        )}
        <button type="button" className="btn btn-primary" onClick={onClose}>
          {t('common.close')}
        </button>
      </div>
    </Dialog>
  )
}

/** The release date in a build stamp such as v0.2.0-workbench-20261207-111238-23113366 ("2026-12-07"), or "". */
export function buildDateOf(v: string): string {
  const m = /-(\d{4})(\d{2})(\d{2})-\d{6}-/.exec(v)
  return m ? `${m[1]}-${m[2]}-${m[3]}` : ''
}

// Release notes dialog backed by GET /api/corrald/changelog.
// Displays the current version and any versions released since the user last
// viewed release notes; marks the current version as seen once loaded.
export function CorraldChangelogDialog({ currentVersion, onClose }: { currentVersion?: string; onClose: () => void }) {
  const [data, setData] = useState<CorraldChangelog | null>(null)
  const [loading, setLoading] = useState(true)
  const [failed, setFailed] = useState(false)

  const load = useCallback(
    (signal?: AbortSignal) => {
      setLoading(true)
      setFailed(false)
      getCorraldChangelog(currentVersion, signal)
        .then((res) => {
          setData(res)
          setLoading(false)
          if (res.current_version) {
            void markCorraldChangelogSeen(res.current_version, res.current_release).catch(() => {})
          }
        })
        .catch((e) => {
          if (e instanceof ApiError && e.code === 'aborted') return
          setFailed(true)
          setLoading(false)
        })
    },
    [currentVersion],
  )

  useEffect(() => {
    const ctl = new AbortController()
    load(ctl.signal)
    return () => ctl.abort()
  }, [load])

  const lang = getLang()
  const isZh = lang.toLowerCase().startsWith('zh')
  const linesOf = (entry: NonNullable<CorraldChangelog['entries']>[number]) =>
    isZh ? (entry.zh?.length ? entry.zh : entry.en) : (entry.en?.length ? entry.en : entry.zh)
  const entries = (data?.entries ?? []).filter((entry) => {
    const lines = linesOf(entry)
    return Array.isArray(lines) && lines.length > 0
  })
  const latest = entries[0]
  const older = entries.slice(1)
  const isCurrentEntry = (entry: (typeof entries)[number], idx: number) =>
    idx === 0 &&
    !!data?.current_version &&
    (entry.version === data.current_version ||
      entry.version.replace(/^v/, '') === data.current_version.replace(/^v/, '').split('-')[0] ||
      // (Entries are dated; the gateway sends the one for this build first: v0.2.0-workbench-YYYYMMDD-….)
      (/^\d{4}-\d{2}-\d{2}$/.test(entry.version) && buildDateOf(data.current_version) >= entry.version))
  const countLabel = (n: number) =>
    n === 1 ? t('corrald.changelogCountOne') : t('corrald.changelogCount', { n })

  return (
    <Dialog title={t('corrald.changelogTitle')} onClose={onClose} wide hideTitle className="dlg corrald-changelog-dialog">
      <DialogHead
        title={t('corrald.changelogTitle')}
        sub={data?.current_version ? t('corrald.changelogSub', { version: data.current_version }) : undefined}
        icon={<Sparkles size={18} />}
        tile
        onClose={onClose}
      />
      <div className="dlg-body">
        {loading ? (
          <p className="loading">{t('common.loading')}</p>
        ) : failed ? (
          <LoadError onRetry={() => load()} />
        ) : !latest ? (
          <p className="hint">{t('corrald.changelogEmpty')}</p>
        ) : (
          <div className="corrald-changelog">
            <section className="corrald-changelog-ver is-latest" key={latest.version}>
              <div className="corrald-changelog-ver-head">
                <div className="corrald-changelog-ver-id">
                  <h3 className="corrald-changelog-ver-num">{latest.version}</h3>
                  {isCurrentEntry(latest, 0) && (
                    <span className="corrald-changelog-tag">{t('corrald.changelogCurrent')}</span>
                  )}
                </div>
                <span className="corrald-changelog-count">{countLabel(linesOf(latest).length)}</span>
              </div>
              <ul className="corrald-changelog-list">
                {linesOf(latest).map((line, i) => (
                  <li key={i}>
                    <span className="corrald-changelog-dot" aria-hidden="true" />
                    <span className="corrald-changelog-item-text">{line}</span>
                  </li>
                ))}
              </ul>
            </section>
            {older.length > 0 && (
              <div className="corrald-changelog-older">
                <p className="corrald-changelog-older-label">{t('corrald.changelogOlder')}</p>
                {older.map((entry) => {
                  const lines = linesOf(entry)
                  return (
                    <details className="corrald-changelog-ver is-older" key={entry.version}>
                      <summary className="corrald-changelog-summary">
                        <ChevronRight size={16} className="corrald-changelog-chev" aria-hidden="true" />
                        <span className="corrald-changelog-ver-num">{entry.version}</span>
                        <span className="corrald-changelog-count">{countLabel(lines.length)}</span>
                      </summary>
                      <ul className="corrald-changelog-list is-older">
                        {lines.map((line, i) => (
                          <li key={i}>
                            <span className="corrald-changelog-dot" aria-hidden="true" />
                            <span className="corrald-changelog-item-text">{line}</span>
                          </li>
                        ))}
                      </ul>
                    </details>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </div>
      <div className="dlg-foot">
        <button type="button" className="btn btn-primary" onClick={onClose}>
          {t('common.close')}
        </button>
      </div>
    </Dialog>
  )
}

// Scope change details alert ("更新内容").
export function CorraldScopeAlert({
  hostName,
  added,
  summary,
  busy,
  onAgree,
  onDismiss,
  onClose,
}: {
  hostName?: string
  /** (Not shown: the version string means nothing to the reader; the host and the new permissions do.) */
  targetVersion: string
  added: string[]
  summary?: string
  busy: boolean
  onAgree: () => void
  onDismiss: () => void
  onClose: () => void
}) {
  return (
    <Alert
      // (Named by the host, not the version string: "0.2.0-workbench-… requires your approval" said nothing — 1207.)
      title={hostName ? t('corrald.scopeTitle', { host: hostName }) : t('corrald.scopeTitleGeneric')}
      onClose={onClose}
      actions={[
        { label: t('corrald.scopeLater'), onClick: onDismiss, disabled: busy },
        { label: t('corrald.scopeAgree'), tone: 'primary', onClick: onAgree, disabled: busy },
      ]}
    >
      {summary && <p className="alert-body">{summary}</p>}
      <p className="alert-sec">{t('corrald.scopeAddedLead')}</p>
      <ul className="alert-list">
        {added.map((item) => (
          <li key={item}>• {formatScopeItem(item)}</li>
        ))}
      </ul>
    </Alert>
  )
}

// Authorization, installation progress, failure, and second-screen readme alert.
export function CorraldConsentAlert({
  hostName,
  status,
  progress,
  rebind,
  busy,
  cancelling,
  failedError,
  onConfirm,
  onCancelInstall,
  onClose,
}: {
  hostName: string
  status: CorraldStatus
  progress: CorraldProgressModel | null
  rebind?: boolean
  busy: boolean
  cancelling: boolean
  failedError: { code: string; detail?: string; message?: string; os?: string; machineId?: string } | null
  onConfirm: () => void
  onCancelInstall: () => void
  onClose: () => void
}) {
  const [showReadme, setShowReadme] = useState(false)
  const [copiedDiag, setCopiedDiag] = useState(false)

  if (showReadme) {
    return <CorraldReadmeDialog onBack={() => setShowReadme(false)} onClose={onClose} />
  }

  // Installing progress view (03-installing.png)
  if (progress && progress.kind === 'install') {
    const stepText = t('corrald.stepCounter', {
      step: corraldStepLabel(progress.step),
      i: progress.current,
      n: progress.total,
    })
    return (
      <Alert
        title={t('corrald.installingTitle')}
        viewKey="installing"
        onClose={onClose}
        live={stepText}
        actions={
          progress.cancellable
            ? [{ label: t('common.cancel'), onClick: onCancelInstall, disabled: cancelling }]
            : [{ label: t('common.close'), onClick: onClose }]
        }
      >
        <div className="alert-bar" role="progressbar" aria-valuenow={progress.percent} aria-valuemin={0} aria-valuemax={100}>
          <span className="alert-bar-fill" style={{ width: `${progress.percent}%` }} />
        </div>
        <p className="alert-sec">{stepText}</p>
      </Alert>
    )
  }

  // Failure view (consent-design.md "失败处理")
  if (failedError) {
    const kind = corraldFailureKind(failedError.code)
    const msg = corraldFailureText(kind, {
      os: failedError.os,
      machineId: failedError.machineId ?? status.machine_id,
      message: failedError.message,
    })
    const copyDiag = async () => {
      const text = buildDiagnostics(
        { ...status, error: status.error ?? { code: failedError.code, detail: failedError.detail, message: failedError.message } },
        hostName,
      )
      if (await copyText(text)) {
        setCopiedDiag(true)
        setTimeout(() => setCopiedDiag(false), 1500)
      }
    }
    return (
      <Alert
        title={t('corrald.installFailedTitle')}
        viewKey="failed"
        onClose={onClose}
        live={msg.body}
        actions={[
          { label: copiedDiag ? t('common.copied') : t('corrald.copyDiag'), onClick: () => void copyDiag() },
          { label: t('common.close'), tone: 'primary', onClick: onClose },
        ]}
      >
        <p className="alert-body">{msg.body}</p>
        {msg.residue && <p className="alert-sec">{msg.residue}</p>}
      </Alert>
    )
  }

  // Consent view (02-consent.png, 02-consent-dark.png, 14-consent-phone.png)
  const sizeMb = status.estimated_size_mb ?? 10
  return (
    <Alert
      title={t(rebind ? 'corrald.rebindTitle' : 'corrald.consentTitle', { host: hostName })}
      viewKey="consent"
      onClose={onClose}
      actions={[
        { label: t('corrald.consentDecline'), onClick: onClose, disabled: busy },
        { label: t('corrald.consentEnable'), tone: 'primary', onClick: onConfirm, disabled: busy },
      ]}
    >
      <p className="alert-body">{t(rebind ? 'corrald.rebindBody' : 'corrald.consentBody')}</p>
      <p className="alert-sec">
        {t('corrald.consentNote', { size: sizeMb })}{' '}
        <button type="button" className="alert-link" onClick={() => setShowReadme(true)}>
          {t('corrald.readmeLink')}
        </button>
      </p>
    </Alert>
  )
}

// Delete helper confirmation, progress, and outcome alert (06-delete-helper.png).
export function CorraldRemoveAlert({
  hostName,
  status,
  progress,
  outcome,
  busy,
  onConfirm,
  onClose,
}: {
  hostName: string
  status: CorraldStatus
  progress: CorraldProgressModel | null
  outcome: CorraldRemoveOutcome | null
  busy: boolean
  onConfirm: () => void
  onClose: () => void
}) {
  const [copiedCmd, setCopiedCmd] = useState(false)

  if (outcome) {
    const copyCmd = async () => {
      if (await copyText(outcome.cmd)) {
        setCopiedCmd(true)
        setTimeout(() => setCopiedCmd(false), 1500)
      }
    }
    const title =
      outcome.kind === 'partial'
        ? t('corrald.removePartialTitle')
        : outcome.kind === 'stop_failed'
          ? t('corrald.removeStopFailedTitle')
          : t('corrald.removePendingTitle')
    const body =
      outcome.kind === 'partial'
        ? t('corrald.err.partial')
        : outcome.kind === 'stop_failed'
          ? outcome.pid
            ? t('corrald.err.stopFailedPid', { pid: outcome.pid })
            : t('corrald.err.stopFailed')
          : t('corrald.state.removePending')
    return (
      <Alert
        title={title}
        viewKey={`remove-${outcome.kind}`}
        onClose={onClose}
        live={body}
        actions={[
          { label: copiedCmd ? t('common.copied') : t('corrald.copyCmd'), onClick: () => void copyCmd() },
          { label: t('common.ok'), tone: 'primary', onClick: onClose },
        ]}
      >
        <p className="alert-body">{body}</p>
        {outcome.kind === 'partial' && <LeftList left={outcome.left} />}
        <p className="alert-sec">{t('corrald.runOnHost')}</p>
        <CorraldCommandBox cmd={outcome.cmd} />
      </Alert>
    )
  }

  if (progress && progress.kind === 'remove') {
    const stepText = t('corrald.stepCounter', {
      step: corraldStepLabel(progress.step),
      i: progress.current,
      n: progress.total,
    })
    return (
      <Alert
        title={t('corrald.removingTitle')}
        viewKey="removing"
        onClose={onClose}
        live={stepText}
        actions={[{ label: t('common.close'), onClick: onClose }]}
      >
        <div className="alert-bar" role="progressbar" aria-valuenow={progress.percent} aria-valuemin={0} aria-valuemax={100}>
          <span className="alert-bar-fill" style={{ width: `${progress.percent}%` }} />
        </div>
        <p className="alert-sec">{stepText}</p>
      </Alert>
    )
  }

  const others = otherUsersCount(status.users)
  const sizeMb = status.estimated_size_mb ?? 20
  return (
    <Alert
      title={t('corrald.removeTitle', { host: hostName })}
      viewKey="remove-confirm"
      onClose={onClose}
      actions={[
        { label: t('common.cancel'), onClick: onClose, disabled: busy },
        { label: t('common.delete'), tone: 'danger', onClick: onConfirm, disabled: busy },
      ]}
    >
      <p className="alert-body">{t('corrald.removeBody', { size: sizeMb })}</p>
      {others > 0 && <p className="alert-sec">{others === 1 ? t('corrald.removeOthersOne') : t('corrald.removeOthers', { n: others })}</p>}
    </Alert>
  )
}

// Delete host confirmation + unreachable/partial cleanup alert (005, 059).
export function DeleteHostAlert({
  host,
  codeEnabled,
  forwardingEnabled,
  sessions = [],
  returnFocus,
  onDeleted,
  onClose,
}: {
  host: Host
  codeEnabled: boolean
  forwardingEnabled?: boolean
  sessions?: SessionInfo[]
  returnFocus?: () => HTMLElement | null
  onDeleted: () => void
  onClose: () => void
}) {
  const toast = useToast()
  const [corrald, setCorrald] = useState<CorraldStatus | null>(null)
  const [forwardCount, setForwardCount] = useState(0)
  const [removeCorrald, setRemoveCorrald] = useState(true)
  const [stopVscode, setStopVscode] = useState(false)
  const [removeVscode, setRemoveVscode] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [cleanupSummary, setCleanupSummary] = useState<{
    opts: DeleteHostOptions
    summary: DeleteHostCleanupSummary
  } | null>(null)

  useEffect(() => {
    const ctl = new AbortController()
    getHostCorrald(host.id, ctl.signal)
      .then((s) => setCorrald(s))
      .catch(() => {})
    if (forwardingEnabled) {
      api<Forward[]>('GET', '/api/forwards', undefined, { signal: ctl.signal })
        .then((list) => setForwardCount(list.filter((f) => f.host_id === host.id).length))
        .catch(() => {})
    }
    return () => ctl.abort()
  }, [host.id, forwardingEnabled])

  const hasCorrald = hasInstalledCorrald(corrald)
  const others = otherUsersCount(corrald?.users)
  const sizeMb = corrald?.estimated_size_mb ?? 20
  const impact = summarizeHostDeleteImpact(sessions, forwardCount)

  const submit = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    const opts: DeleteHostOptions = {
      remove_corrald: hasCorrald && removeCorrald,
      stop_vscode: codeEnabled && (stopVscode || removeVscode),
      remove_vscode: codeEnabled && removeVscode,
    }
    try {
      const res = await deleteHostWithOptions(host.id, opts)
      onDeleted()
      const summary = classifyDeleteHostCleanup(res, opts)
      if (!summary.hasFailure) {
        if (summary.corrald.outcome === 'removed') {
          toast.notice({
            title: t('corrald.note.removedTitle'),
            body: t('corrald.note.removedBody', { host: host.name }),
          })
        }
        toast(t('hosts.deleted', { name: host.name }))
        onClose()
        return
      }
      setCleanupSummary({ opts, summary })
      setBusy(false)
    } catch (e) {
      setError(errorText(e))
      setBusy(false)
    }
  }

  if (cleanupSummary) {
    const { opts, summary } = cleanupSummary
    const c = summary.corrald
    const v = summary.vscode
    const corraldErrText =
      c.outcome === 'unreachable'
        ? t('hosts.deleteResult.corraldUnreachable')
        : c.outcome === 'partial'
          ? t('corrald.err.partial')
          : c.outcome === 'stop_failed'
            ? c.pid
              ? t('corrald.err.stopFailedPid', { pid: c.pid })
              : t('corrald.err.stopFailed')
            : c.outcome === 'remove_pending'
              ? t('corrald.state.removePending')
              : ''
    const corraldCmd =
      c.outcome === 'unreachable' || c.outcome === 'partial' || c.outcome === 'stop_failed' || c.outcome === 'remove_pending'
        ? c.cmd
        : ''
    const vscodeErrText =
      v.status === 'failed'
        ? v.unreachable
          ? t(v.action === 'remove' ? 'hosts.deleteResult.vscodeRemoveUnreachable' : 'hosts.deleteResult.vscodeStopUnreachable')
          : t(v.action === 'remove' ? 'hosts.deleteResult.vscodeRemoveFailed' : 'hosts.deleteResult.vscodeStopFailed', {
              reason: v.reason,
            })
        : ''

    return (
      <Dialog
        title={t('hosts.deleteResult.title', { name: host.name })}
        icon={<TriangleAlert size={18} />}
        tone="warn"
        onClose={onClose}
        returnFocus={returnFocus}
        className="delete-host-result-dialog"
      >
        <p className="lead">{t('hosts.deleteResult.lead')}</p>
        <ul className="delete-result-list">
          <li className="delete-result-item is-ok">
            <div className="delete-result-head">
              <span className="delete-result-name">{t('hosts.deleteResult.hostLabel')}</span>
              <span className="delete-result-status">{t('hosts.deleteResult.hostDeleted')}</span>
            </div>
          </li>
          {opts.remove_corrald && (
            <li className={'delete-result-item ' + (corraldErrText ? 'is-fail' : 'is-ok')}>
              <div className="delete-result-head">
                <span className="delete-result-name">{t('corrald.title')}</span>
                <span className="delete-result-status">
                  {corraldErrText ? t('hosts.deleteResult.failedStatus') : t('hosts.deleteResult.removedStatus')}
                </span>
              </div>
              {corraldErrText && <p className="delete-result-detail">{corraldErrText}</p>}
              {c.outcome === 'partial' && <LeftList left={c.left} />}
              {corraldCmd && (
                <div className="delete-result-cmd">
                  <p className="hint">{t('hosts.unreachableRun')}</p>
                  <CorraldCommandBox cmd={corraldCmd} />
                </div>
              )}
            </li>
          )}
          {(opts.stop_vscode || opts.remove_vscode) && (
            <li className={'delete-result-item ' + (v.status === 'failed' ? 'is-fail' : 'is-ok')}>
              <div className="delete-result-head">
                <span className="delete-result-name">VS Code</span>
                <span className="delete-result-status">
                  {v.status === 'failed'
                    ? t('hosts.deleteResult.failedStatus')
                    : v.status === 'removed'
                      ? t('hosts.deleteResult.removedStatus')
                      : t('hosts.deleteResult.stoppedStatus')}
                </span>
              </div>
              {vscodeErrText && <p className="delete-result-detail">{vscodeErrText}</p>}
              {v.status === 'failed' && (
                <div className="delete-result-cmd">
                  <p className="hint">{t('hosts.unreachableRun')}</p>
                  <CorraldCommandBox cmd={v.cmd} />
                </div>
              )}
            </li>
          )}
        </ul>
        <div className="dialog-actions">
          <button type="button" className="btn btn-primary" onClick={onClose}>
            {t('common.ok')}
          </button>
        </div>
      </Dialog>
    )
  }

  const activeLine =
    impact.sessionCount > 0 && impact.forwardCount > 0
      ? t('hosts.deleteActiveBoth', {
          sessions: impact.sessionCount === 1 ? t('hosts.activeSessionCountOne') : t('hosts.activeSessionCount', { n: impact.sessionCount }),
          forwards: impact.forwardCount === 1 ? t('hosts.portForwardCountOne') : t('hosts.portForwardCount', { n: impact.forwardCount }),
        })
      : impact.sessionCount > 0
        ? impact.sessionCount === 1
          ? t('hosts.deleteActiveSessionsOne')
          : t('hosts.deleteActiveSessions', { sessions: impact.sessionCount })
        : impact.forwardCount > 0
          ? impact.forwardCount === 1
            ? t('hosts.deleteActiveForwardsOne')
            : t('hosts.deleteActiveForwards', { forwards: impact.forwardCount })
          : ''

  const sessionImpactLine =
    impact.plainCount > 0 && impact.muxCount > 0
      ? t('hosts.deleteImpactBoth')
      : impact.plainCount > 0
        ? t('hosts.deleteImpactPlain')
        : impact.muxCount > 0
          ? t('hosts.deleteImpactMux')
          : t('hosts.deleteImpactIdle')

  return (
    <Dialog
      title={t('hosts.deleteTitle', { name: host.name })}
      icon={<TriangleAlert size={18} />}
      tone="danger"
      onClose={() => !busy && onClose()}
      busy={busy}
      returnFocus={returnFocus}
      className="delete-host-dialog"
    >
      <p className="lead">
        {t(host.auth === 'password' ? 'hosts.deleteBodyPassword' : 'hosts.deleteBody')}
      </p>
      {activeLine && <p className="delete-host-active">{activeLine}</p>}
      <p className="hint delete-host-note">{sessionImpactLine}</p>
      <p className="hint delete-host-note">{t('hosts.deleteKeepKeys')}</p>
      {(hasCorrald || codeEnabled) && (
        <div className="alert-checks">
          {hasCorrald && (
            <label>
              <input
                type="checkbox"
                checked={removeCorrald}
                disabled={busy}
                onChange={(e) => setRemoveCorrald(e.target.checked)}
              />
              <span>
                {t('hosts.deleteCorrald')}
                <small>
                  {others > 0
                    ? others === 1
                      ? t('hosts.deleteCorraldSubOthersOne', { size: sizeMb })
                      : t('hosts.deleteCorraldSubOthers', { size: sizeMb, n: others })
                    : t('hosts.deleteCorraldSub', { size: sizeMb })}
                </small>
              </span>
            </label>
          )}
          {codeEnabled && (
            <>
              <label>
                <input
                  type="checkbox"
                  checked={stopVscode || removeVscode}
                  disabled={busy || removeVscode}
                  onChange={(e) => setStopVscode(e.target.checked)}
                />
                <span>{t('hosts.deleteStopVscode')}</span>
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={removeVscode}
                  disabled={busy}
                  onChange={(e) => setRemoveVscode(e.target.checked)}
                />
                <span>
                  {t('hosts.deleteRemoveVscode')}
                  <small>{t('hosts.deleteVscodeSize')}</small>
                </span>
              </label>
            </>
          )}
        </div>
      )}
      {error && (
        <p className="err" role="alert">
          {error}
        </p>
      )}
      <div className="dialog-actions">
        <button type="button" className="btn" onClick={onClose} disabled={busy}>
          {t('common.cancel')}
        </button>
        <button type="button" className="btn btn-danger" onClick={() => void submit()} disabled={busy}>
          {t('common.delete')}
        </button>
      </div>
    </Dialog>
  )
}
