import { useCallback, useEffect, useRef, useState } from 'react'
import {
  Bot,
  Check,
  ChevronRight,
  Columns2,
  Copy,
  Database,
  Download,
  Info,
  Layers,
  RefreshCw,
  Settings2,
  TriangleAlert,
  Zap,
} from 'lucide-react'
import {
  api,
  authGen,
  errorText,
  onAuthChange,
  type Host,
  type HostCapabilities,
  type HostDiagItem,
  type HostDiagnostics,
} from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { hasKey, relTime, t, type I18nKey } from '../i18n'
import { navigate } from '../router'
import { AppLink } from '../components/AppLink'
import { BackButton, copyText, LoadError, useToast } from '../components/ui'

function useHostDiagDesk(): boolean {
  const [desk, setDesk] = useState(
    () => typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(min-width: 900px)').matches,
  )
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(min-width: 900px)')
    const onChange = () => setDesk(mq.matches)
    onChange()
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])
  return desk
}
import { checkText, type HostCheck } from './pageText'
import {
  diagBadgeTone,
  diagCommandParam,
  diagCorraldStateKey,
  diagFeatureTitleKey,
  diagNoteKey,
  diagReasonKey,
  diagStatusLabelKey,
  diagSuggestKey,
  diagSummaryMessage,
  hasCachedCapabilities,
  shouldAutoProbeHost,
} from '../terminal/hostDiagnostics'
import {
  evaluateHostAgentAnswer,
  readinessBadgeTone,
  readinessTitleKey,
  type HostAgentAnswerKind,
} from '../terminal/onboardingLogic'

type ProbeResponse = HostCheck & {
  host?: Host
  diagnostics?: HostDiagnostics
}

const AGENT_CAP_KINDS = ['claude', 'codex', 'devin', 'opencode', 'agy', 'pi'] as const

function safeT(key: string, params?: Record<string, string | number>): string {
  return hasKey(key) ? t(key as I18nKey, params) : key
}

function featureIcon(feature: string) {
  switch (feature) {
    case 'agents_convo':
    case 'agent_clis':
      return <Bot size={16} aria-hidden="true" />
    case 'tmux_panes':
      return <Columns2 size={16} aria-hidden="true" />
    case 'herdr_workbench':
      return <Layers size={16} aria-hidden="true" />
    case 'sqlite_convo':
    case 'sftp':
      return <Database size={16} aria-hidden="true" />
    case 'streamlocal':
    case 'corrald_push':
      return <Zap size={16} aria-hidden="true" />
    case 'herdr_install':
      return <Download size={16} aria-hidden="true" />
    default:
      return <Info size={16} aria-hidden="true" />
  }
}

function formatProcVal(v: string | undefined): string {
  if (v === 'readable') return t('hostDiag.env.readable')
  if (v === 'unreadable') return t('hostDiag.env.unreadable')
  if (v === 'missing') return t('hostDiag.env.missing')
  if (v === 'unknown') return t('hostCaps.unknown')
  return t('hostDiag.status.unknown')
}

function formatCapVal(state: string | undefined, ver?: string, checkBroken = false): string {
  if (state === 'broken') return t('hostCaps.broken')
  if (state === 'installed') return ver ? ver : checkBroken ? t('hostCaps.broken') : t('hostCaps.installedNoVer')
  if (state === 'missing') return t('hostCaps.missing')
  if (state === 'unknown') return t('hostCaps.unknown')
  return t('hostDiag.status.unknown')
}

function formatRuntimeEnv(caps: HostCapabilities | null | undefined): string {
  const tags: string[] = []
  if (caps?.in_container === 'yes') tags.push(t('hostDiag.env.container'))
  if (caps?.is_wsl === 'yes') tags.push(t('hostDiag.env.wsl'))
  if (tags.length > 0) return tags.join(' · ')
  if (caps?.in_container === 'no' || caps?.is_wsl === 'no') return t('hostDiag.env.standard')
  if (caps?.in_container === 'unknown' || caps?.is_wsl === 'unknown') return t('hostCaps.unknown')
  return t('hostDiag.status.unknown')
}

function formatOsArch(caps: HostCapabilities | null | undefined): string {
  if (!caps) return t('hostDiag.status.unknown')
  const os = caps.os?.trim() || ''
  const arch = caps.arch?.trim() || caps.machine?.trim() || ''
  const distro = caps.distro?.trim() || ''
  if (!os && !arch) return t('hostDiag.status.unknown')
  const parts = [os || t('hostCaps.unknown'), arch || t('hostCaps.unknown')]
  if (distro) parts.push(distro)
  return parts.join(' · ')
}

function formatAgentsVal(caps: HostCapabilities | null | undefined): string {
  if (!caps?.agents) return t('hostDiag.status.unknown')
  const installed = AGENT_CAP_KINDS.filter((k) => caps.agents?.[k] === 'installed')
  const known = AGENT_CAP_KINDS.some((k) => caps.agents?.[k] === 'installed' || caps.agents?.[k] === 'missing')
  if (!known) return t('hostDiag.status.unknown')
  if (installed.length === 0) return t('hostCaps.agentsNone')
  return installed.map((k) => t(`newAgent.kind.${k}`)).join(', ')
}

function readinessAnswerKey(kind: HostAgentAnswerKind): I18nKey {
  switch (kind) {
    case 'ready':
      return 'readiness.answer.ready'
    case 'partial':
      return 'readiness.answer.partial'
    case 'needs_mux':
      return 'readiness.answer.needsMux'
    case 'no_agent_cli':
      return 'readiness.answer.noAgentCli'
    case 'unsupported':
      return 'readiness.answer.unsupported'
    default:
      return 'readiness.answer.unchecked'
  }
}

function readinessIcon(id: string) {
  switch (id) {
    case 'terminal':
      return <Columns2 size={16} aria-hidden="true" />
    case 'files':
      return <Database size={16} aria-hidden="true" />
    case 'persistence':
      return <Layers size={16} aria-hidden="true" />
    case 'agent_detect':
    case 'convo_read':
      return <Bot size={16} aria-hidden="true" />
    case 'live_updates':
      return <Zap size={16} aria-hidden="true" />
    default:
      return <Info size={16} aria-hidden="true" />
  }
}

export function HostDiagnosticsPanel({
  host,
  diagnostics,
  probing = false,
  autoProbing = false,
  probeError = '',
  copiedCmd = null,
  onRecheck,
  onCopyCommand,
}: {
  host: Pick<Host, 'id' | 'name' | 'address' | 'port' | 'username' | 'auth' | 'capabilities'>
  diagnostics: HostDiagnostics
  probing?: boolean
  autoProbing?: boolean
  probeError?: string
  copiedCmd?: string | null
  onRecheck?: () => void
  onCopyCommand?: (cmd: string) => void
}) {
  const caps = host.capabilities
  const hasCached = hasCachedCapabilities(caps)
  const checkedAt = diagnostics.checked_at || caps?.checked_at || 0
  const showProbingState = probing && (autoProbing || !hasCached || Boolean(diagnostics.needs_probe))
  const summaryMsg = showProbingState ? null : diagSummaryMessage(diagnostics)
  const readinessItems = diagnostics.readiness ?? []
  const unavailableDetailCount = diagnostics.items.filter((item) => item.status === 'unavailable').length
  const agentAnswer = evaluateHostAgentAnswer({
    id: host.id,
    name: host.name,
    auth: host.auth,
    capabilities: host.capabilities,
    diagnostics,
  })
  const verdictTone =
    agentAnswer.kind === 'ready'
      ? 'is-ready'
      : agentAnswer.kind === 'partial' || agentAnswer.kind === 'needs_mux' || agentAnswer.kind === 'no_agent_cli'
        ? 'is-warn'
        : ''
  const target = host.port && host.port !== 22 ? `${host.username}@${host.address}:${host.port}` : `${host.username}@${host.address}`

  const checkedText = showProbingState
    ? t('hostDiag.checking')
    : checkedAt > 0
      ? t('hostDiag.checkedAt', { when: relTime(checkedAt) })
      : hasCached
        ? t('hostDiag.checkedLegacy')
        : t('hostDiag.neverChecked')

  return (
    <div className="host-diag-wrap">
      <section className="host-caps-group host-diag-summary" aria-label={t('hostDiag.pageTitle')}>
        <div className="host-diag-summary-top">
          <div className="host-diag-summary-meta">
            <div className="host-diag-host-line">
              <span className="host-diag-host-name">{host.name}</span>
              <span className="host-diag-host-target">{target}</span>
            </div>
            <div className="host-diag-meta-row">
              <span className="host-diag-checked">{checkedText}</span>
              {summaryMsg && (
                <span className="host-diag-count">{safeT(summaryMsg.key, summaryMsg.params)}</span>
              )}
            </div>
          </div>
          <div className="host-diag-summary-acts">
            {onRecheck && (
              <button
                type="button"
                className="btn btn-primary host-diag-recheck"
                disabled={probing}
                aria-busy={probing}
                onClick={onRecheck}
              >
                <RefreshCw size={15} className={probing ? 'herdr-install-spin' : undefined} aria-hidden="true" />
                {probing ? t('hostDiag.checking') : t('hostDiag.checkAgain')}
              </button>
            )}
            <AppLink className="btn host-diag-edit-btn" href={`/hosts/${host.id}/edit?tab=tools`}>
              <Settings2 size={15} aria-hidden="true" />
              {t('hostDiag.hostSettings')}
            </AppLink>
          </div>
        </div>
        {probeError && (
          <div className="host-diag-error" role="alert">
            <TriangleAlert size={16} aria-hidden="true" />
            <span>{probeError}</span>
          </div>
        )}
      </section>

      {showProbingState ? (
        <section className="host-caps-group host-diag-loading" role="status" aria-live="polite" aria-busy="true">
          <RefreshCw size={20} className="herdr-install-spin" aria-hidden="true" />
          <div className="host-diag-loading-text">
            <p className="host-diag-loading-lead">{t('hostDiag.probingLead')}</p>
            <p className="host-diag-loading-sub">{t('hostDiag.probingSub')}</p>
          </div>
        </section>
      ) : (
        <>
          {readinessItems.length > 0 && (
            <section className="host-diag-section" aria-labelledby="host-diag-readiness-h">
              <h2 id="host-diag-readiness-h" className="host-diag-h2">
                {t('readiness.sectionTitle')}
              </h2>
              <div className={'host-readiness-verdict' + (verdictTone ? ' ' + verdictTone : '')}>
                <p className="host-readiness-q">{t('readiness.question')}</p>
                <p className="host-readiness-a">{t(readinessAnswerKey(agentAnswer.kind))}</p>
              </div>
              <div className="host-caps-group host-diag-list">
                {readinessItems.map((item) => {
                  const tone = readinessBadgeTone(item.status, item.id)
                  const rKey = item.reason_code ? `readiness.reason.${item.reason_code}` : ''
                  const rText = rKey && hasKey(rKey) ? safeT(rKey, item.params) : item.reason_code ? safeT(diagReasonKey(item.reason_code), item.params) : ''
                  return (
                    <div key={item.id} className="host-diag-item" data-readiness={item.id} data-status={item.status}>
                      <div className="host-diag-item-head">
                        <span className="host-diag-item-title">
                          {readinessIcon(item.id)}
                          <span>{safeT(readinessTitleKey(item.id))}</span>
                        </span>
                        <span className={'sm-badge' + (tone ? ' ' + tone : '')}>
                          {safeT(diagStatusLabelKey(item.status))}
                        </span>
                      </div>
                      {rText && <p className="host-diag-reason">{rText}</p>}
                      {item.command && (
                        <div className="access-tier-cmd-box host-diag-cmd-box">
                          <code>{item.command}</code>
                          {onCopyCommand && (
                            <button
                              type="button"
                              className="btn access-tier-copy"
                              aria-label={copiedCmd === item.command ? t('common.copied') : t('common.copy')}
                              onClick={() => onCopyCommand(item.command!)}
                            >
                              {copiedCmd === item.command ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  )
                })}
              </div>
            </section>
          )}

          <section className="host-diag-section" aria-labelledby="host-diag-features-h">
            <details className="host-caps-group host-diag-details">
              <summary id="host-diag-features-h" className="host-diag-details-summary">
                <span className="host-diag-details-title">
                  <ChevronRight size={16} className="host-diag-details-chev" aria-hidden="true" />
                  <span>{t('hostDiag.detailsTitle', { count: diagnostics.items.length })}</span>
                </span>
                {unavailableDetailCount > 0 && (
                  <span className="sm-badge is-danger">
                    {t('hostDiag.detailsUnavailable', { count: unavailableDetailCount })}
                  </span>
                )}
              </summary>
              <div className="host-diag-details-body">
                {diagnostics.items.map((item) => (
                  <DiagFeatureRow
                    key={item.feature}
                    item={item}
                    copiedCmd={copiedCmd}
                    onCopyCommand={onCopyCommand}
                  />
                ))}
              </div>
            </details>
          </section>

          <section className="host-diag-section" aria-labelledby="host-diag-notes-h">
            <h2 id="host-diag-notes-h" className="host-diag-h2">
              {t('hostDiag.notesTitle')}
            </h2>
            <div className="host-caps-group host-diag-notes">
              {(diagnostics.notes ?? []).map((note) => (
                <div key={note.code} className="host-diag-note-row">
                  <Info size={15} aria-hidden="true" />
                  <span>{safeT(diagNoteKey(note.code), note.params)}</span>
                </div>
              ))}
              <div className="host-diag-note-row">
                <Info size={15} aria-hidden="true" />
                <span>{t('hostDiag.scopeNote')}</span>
              </div>
            </div>
          </section>

          <section className="host-diag-section" aria-labelledby="host-diag-env-h">
            <h2 id="host-diag-env-h" className="host-diag-h2">
              {t('hostDiag.envTitle')}
            </h2>
            <dl className="host-caps-group host-diag-env">
              <div className="host-diag-env-row">
                <dt>{t('hostCaps.sysArch')}</dt>
                <dd>{formatOsArch(caps)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.procStat')}</dt>
                <dd>{formatProcVal(caps?.proc_stat)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.procEnviron')}</dt>
                <dd>{formatProcVal(caps?.proc_environ)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>tmux</dt>
                <dd>{formatCapVal(caps?.tmux, caps?.tmux_version)}</dd>
              </div>
              {caps?.tmux === 'installed' && (
                <div className="host-diag-env-row">
                  <dt>{t('hostDiag.env.tmuxSessions')}</dt>
                  <dd>
                    {caps.tmux_sessions === 'yes'
                      ? t('hostDiag.env.hasSessions')
                      : caps.tmux_sessions === 'no'
                        ? t('hostDiag.env.noSessions')
                        : caps.tmux_sessions === 'unknown'
                          ? t('hostCaps.unknown')
                          : t('hostDiag.status.unknown')}
                  </dd>
                </div>
              )}
              <div className="host-diag-env-row">
                <dt>herdr</dt>
                <dd>{formatCapVal(caps?.herdr, caps?.herdr_version, true)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostCaps.agents')}</dt>
                <dd>{formatAgentsVal(caps)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.python3')}</dt>
                <dd>{formatCapVal(caps?.python3, caps?.python3_version)}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.python3Sqlite')}</dt>
                <dd>
                  {caps?.python3_sqlite3 === 'installed'
                    ? t('hostDiag.status.available')
                    : caps?.python3_sqlite3 === 'missing'
                      ? t('hostCaps.missing')
                      : caps?.python3_sqlite3 === 'unknown'
                        ? t('hostCaps.unknown')
                        : t('hostDiag.status.unknown')}
                </dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.corrald')}</dt>
                <dd>{safeT(diagCorraldStateKey(diagnostics.corrald_state))}</dd>
              </div>
              <div className="host-diag-env-row">
                <dt>{t('hostDiag.env.runtime')}</dt>
                <dd>{formatRuntimeEnv(caps)}</dd>
              </div>
            </dl>
          </section>
        </>
      )}
    </div>
  )
}

function DiagFeatureRow({
  item,
  copiedCmd,
  onCopyCommand,
}: {
  item: HostDiagItem
  copiedCmd: string | null
  onCopyCommand?: (cmd: string) => void
}) {
  const cmd = diagCommandParam(item)
  const tone = diagBadgeTone(item)

  return (
    <div className="host-diag-item" data-feature={item.feature} data-status={item.status}>
      <div className="host-diag-item-head">
        <span className="host-diag-item-title">
          {featureIcon(item.feature)}
          <span>{safeT(diagFeatureTitleKey(item.feature))}</span>
        </span>
        <span className={'sm-badge' + (tone ? ' ' + tone : '')}>
          {safeT(diagStatusLabelKey(item.status))}
        </span>
      </div>
      {item.reason_code && (
        <p className="host-diag-reason">{safeT(diagReasonKey(item.reason_code), item.params)}</p>
      )}
      {item.suggestion_code && (
        <p className="host-diag-suggest">
          <span className="host-diag-suggest-label">{t('hostDiag.suggestLabel')}</span>
          <span>{safeT(diagSuggestKey(item.suggestion_code), item.params)}</span>
        </p>
      )}
      {cmd && (
        <div className="access-tier-cmd-box host-diag-cmd-box">
          <code>{cmd}</code>
          {onCopyCommand && (
            <button
              type="button"
              className="btn access-tier-copy"
              aria-label={copiedCmd === cmd ? t('common.copied') : t('common.copy')}
              onClick={() => onCopyCommand(cmd)}
            >
              {copiedCmd === cmd ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

export function HostDiagnosticsPage({ id }: { id: number }) {
  const desk = useHostDiagDesk()
  const toast = useToast()
  const [host, setHost] = useState<Host | null>(null)
  const [failed, setFailed] = useState(false)
  const [probing, setProbing] = useState(false)
  const [autoProbing, setAutoProbing] = useState(false)
  const [probeError, setProbeError] = useState('')
  const [copiedCmd, setCopiedCmd] = useState<string | null>(null)
  const reqSeqRef = useRef(0)
  const autoProbedIdRef = useRef<number | null>(null)
  const probingRef = useRef(false)

  const runProbe = useCallback(async (targetHost: Host, seq: number, isAuto: boolean) => {
    if (probingRef.current) return
    probingRef.current = true
    setProbing(true)
    setAutoProbing(isAuto)
    setProbeError('')
    try {
      const res = await api<ProbeResponse>('POST', `/api/hosts/${targetHost.id}/probe`, undefined, { timeoutMs: 60000 })
      if (reqSeqRef.current !== seq) return
      if (res.host) {
        hostRef.current = res.host
        setHost(res.host)
        setFailed(false)
        hostCtlRef.current?.markLoaded()
      } else if (res.diagnostics || res.capabilities) {
        setHost((cur) => {
          const next = cur
            ? {
                ...cur,
                capabilities: res.capabilities ?? cur.capabilities,
                diagnostics: res.diagnostics ?? cur.diagnostics,
              }
            : cur
          hostRef.current = next
          return next
        })
        hostCtlRef.current?.markLoaded()
      }
      if (!res.ok) {
        setProbeError(checkText(res, targetHost.auth))
      }
    } catch (e) {
      if (reqSeqRef.current !== seq) return
      setProbeError(errorText(e))
    } finally {
      if (reqSeqRef.current === seq) {
        probingRef.current = false
        setProbing(false)
        setAutoProbing(false)
      }
    }
  }, [])

  const hostRef = useRef<Host | null>(null)
  const toastRef = useRef(toast)
  toastRef.current = toast
  const runProbeRef = useRef(runProbe)
  runProbeRef.current = runProbe
  const hostCtlRef = useRef<LoadRetryController | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    hostCtlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    if (!Number.isFinite(id) || id <= 0) {
      navigate('/', true)
      return
    }
    autoProbedIdRef.current = null
    hostRef.current = null
    setHost(null)
    setFailed(false)
    setProbeError('')
    setProbing(false)
    setAutoProbing(false)
    probingRef.current = false
    const seq = ++reqSeqRef.current
    const ctl = createLoadRetryController<Host>({
      load: (signal) => api<Host>('GET', '/api/hosts/' + id, undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => hostRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (h) => {
        if (reqSeqRef.current !== seq) return
        if (!h || typeof h !== 'object' || typeof h.id !== 'number') throw new Error('invalid host payload')
        hostRef.current = h
        setHost(h)
        setFailed(false)
        if (autoProbedIdRef.current !== h.id && shouldAutoProbeHost(h)) {
          autoProbedIdRef.current = h.id
          void runProbeRef.current(h, seq, true)
        }
      },
      onError: ({ error: e, initial }) => {
        if (reqSeqRef.current !== seq) return
        if (initial) {
          toastRef.current(errorText(e), true)
          setFailed(true)
        }
      },
    })
    hostCtlRef.current = ctl
    const unbind = bindLoadRetryBrowserEvents(ctl, onAuthChange)
    ctl.trigger()
    return () => {
      reqSeqRef.current++
      probingRef.current = false
      unbind()
      if (hostCtlRef.current === ctl) hostCtlRef.current = null
    }
  }, [id])

  const recheck = () => {
    if (!host || probingRef.current) return
    void runProbe(host, reqSeqRef.current, false)
  }

  const handleCopyCommand = async (cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedCmd(cmd)
      window.setTimeout(() => setCopiedCmd((cur) => (cur === cmd ? null : cur)), 1500)
    }
  }

  return (
    <main className={'page page-form host-diag-page' + (desk ? ' is-desk' : '')}>
      {desk ? (
        <header className="desk-bar host-form-bar">
          <div className="page-head host-form-bar-head">
            <BackButton href={`/hosts/${id}/edit`} />
            <h1>{t('hostDiag.pageTitle')}</h1>
          </div>
        </header>
      ) : (
        <div className="page-head">
          <BackButton href={`/hosts/${id}/edit`} />
          <h1>{t('hostDiag.pageTitle')}</h1>
        </div>
      )}
      <div className="host-diag-canvas">
      {failed && !host ? (
        <LoadError onRetry={load} />
      ) : !host ? (
        <p className="loading">{t('common.loading')}</p>
      ) : (
        <HostDiagnosticsPanel
          host={host}
          diagnostics={
            host.diagnostics ?? {
              corrald_state: 'not_installed',
              items: [],
            }
          }
          probing={probing}
          autoProbing={autoProbing}
          probeError={probeError}
          copiedCmd={copiedCmd}
          onRecheck={recheck}
          onCopyCommand={(cmd) => void handleCopyCommand(cmd)}
        />
      )}
      </div>
    </main>
  )
}
