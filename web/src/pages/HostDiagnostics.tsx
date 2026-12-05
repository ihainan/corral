import { useCallback, useEffect, useState } from 'react'
import {
  Bot,
  Check,
  ChevronLeft,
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
  errorText,
  type Host,
  type HostCapabilities,
  type HostDiagItem,
  type HostDiagnostics,
} from '../api'
import { hasKey, relTime, t, type I18nKey } from '../i18n'
import { navigate } from '../router'
import { AppLink } from '../components/AppLink'
import { copyText, LoadError, useToast } from '../components/ui'
import { checkText, type HostCheck } from './pageText'
import {
  diagCommandParam,
  diagCorraldStateKey,
  diagFeatureTitleKey,
  diagNoteKey,
  diagReasonKey,
  diagStatusLabelKey,
  diagSuggestKey,
  diagSummaryCounts,
} from '../terminal/hostDiagnostics'

type ProbeResponse = HostCheck & {
  host?: Host
  diagnostics?: HostDiagnostics
}

function safeT(key: string, params?: Record<string, string | number>): string {
  return hasKey(key) ? t(key as I18nKey, params) : key
}

function featureIcon(feature: string) {
  switch (feature) {
    case 'agents_convo':
      return <Bot size={16} aria-hidden="true" />
    case 'tmux_panes':
      return <Columns2 size={16} aria-hidden="true" />
    case 'herdr_workbench':
      return <Layers size={16} aria-hidden="true" />
    case 'sqlite_convo':
      return <Database size={16} aria-hidden="true" />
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
  return t('hostCaps.unknown')
}

function formatCapVal(state: string | undefined, ver?: string): string {
  if (state === 'installed') return ver ? ver : t('hostCaps.installedNoVer')
  if (state === 'missing') return t('hostCaps.missing')
  return t('hostCaps.unknown')
}

function formatRuntimeEnv(caps: HostCapabilities | null | undefined): string {
  const tags: string[] = []
  if (caps?.in_container === 'yes') tags.push(t('hostDiag.env.container'))
  if (caps?.is_wsl === 'yes') tags.push(t('hostDiag.env.wsl'))
  if (tags.length > 0) return tags.join(' · ')
  if (caps?.in_container === 'no' || caps?.is_wsl === 'no') return t('hostDiag.env.standard')
  return t('hostCaps.unknown')
}

function formatOsArch(caps: HostCapabilities | null | undefined): string {
  if (!caps) return t('hostCaps.unknown')
  const os = caps.os?.trim() || ''
  const arch = caps.arch?.trim() || caps.machine?.trim() || ''
  const distro = caps.distro?.trim() || ''
  if (!os && !arch) return t('hostCaps.unknown')
  const parts = [os || t('hostCaps.unknown'), arch || t('hostCaps.unknown')]
  if (distro) parts.push(distro)
  return parts.join(' · ')
}

export function HostDiagnosticsPanel({
  host,
  diagnostics,
  probing = false,
  probeError = '',
  copiedCmd = null,
  onRecheck,
  onCopyCommand,
}: {
  host: Pick<Host, 'id' | 'name' | 'address' | 'port' | 'username' | 'auth' | 'capabilities'>
  diagnostics: HostDiagnostics
  probing?: boolean
  probeError?: string
  copiedCmd?: string | null
  onRecheck?: () => void
  onCopyCommand?: (cmd: string) => void
}) {
  const counts = diagSummaryCounts(diagnostics)
  const caps = host.capabilities
  const checkedAt = diagnostics.checked_at || caps?.checked_at || 0
  const target = host.port && host.port !== 22 ? `${host.username}@${host.address}:${host.port}` : `${host.username}@${host.address}`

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
              <span className="host-diag-checked">
                {checkedAt ? t('hostDiag.checkedAt', { when: relTime(checkedAt) }) : t('hostDiag.neverChecked')}
              </span>
              {counts.total > 0 && (
                <span className="host-diag-count">
                  {t('hostDiag.summaryCount', { available: counts.available, total: counts.total })}
                </span>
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
            <AppLink className="btn host-diag-edit-btn" href={`/hosts/${host.id}/edit`}>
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

      <section className="host-diag-section" aria-labelledby="host-diag-features-h">
        <h2 id="host-diag-features-h" className="host-diag-h2">
          {t('hostDiag.featuresTitle')}
        </h2>
        <div className="host-caps-group host-diag-list">
          {diagnostics.items.map((item) => (
            <DiagFeatureRow
              key={item.feature}
              item={item}
              copiedCmd={copiedCmd}
              onCopyCommand={onCopyCommand}
            />
          ))}
        </div>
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
                    : t('hostCaps.unknown')}
              </dd>
            </div>
          )}
          <div className="host-diag-env-row">
            <dt>herdr</dt>
            <dd>{formatCapVal(caps?.herdr, caps?.herdr_version)}</dd>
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
                  : t('hostCaps.unknown')}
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
  const statusClass =
    item.status === 'available'
      ? 'is-available'
      : item.status === 'partial'
        ? 'is-partial'
        : item.status === 'unavailable'
          ? 'is-unavailable'
          : 'is-unknown'

  return (
    <div className="host-diag-item" data-feature={item.feature} data-status={item.status}>
      <div className="host-diag-item-head">
        <span className="host-diag-item-title">
          {featureIcon(item.feature)}
          <span>{safeT(diagFeatureTitleKey(item.feature))}</span>
        </span>
        <span className={'host-diag-badge ' + statusClass}>
          <span className="host-diag-dot" aria-hidden="true" />
          <span>{safeT(diagStatusLabelKey(item.status))}</span>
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
  const toast = useToast()
  const [host, setHost] = useState<Host | null>(null)
  const [failed, setFailed] = useState(false)
  const [probing, setProbing] = useState(false)
  const [probeError, setProbeError] = useState('')
  const [copiedCmd, setCopiedCmd] = useState<string | null>(null)

  const load = useCallback(() => {
    setFailed(false)
    api<Host>('GET', '/api/hosts/' + id)
      .then((h) => {
        setHost(h)
      })
      .catch((e) => {
        toast(errorText(e), true)
        setFailed(true)
      })
  }, [id, toast])

  useEffect(() => {
    if (!Number.isFinite(id) || id <= 0) {
      navigate('/', true)
      return
    }
    load()
  }, [id, load])

  const recheck = async () => {
    if (probing || !host) return
    setProbing(true)
    setProbeError('')
    try {
      const res = await api<ProbeResponse>('POST', `/api/hosts/${host.id}/probe`, undefined, { timeoutMs: 60000 })
      if (res.host) {
        setHost(res.host)
      } else if (res.diagnostics || res.capabilities) {
        setHost((cur) =>
          cur
            ? {
                ...cur,
                capabilities: res.capabilities ?? cur.capabilities,
                diagnostics: res.diagnostics ?? cur.diagnostics,
              }
            : cur,
        )
      }
      if (!res.ok) {
        setProbeError(checkText(res, host.auth))
      }
    } catch (e) {
      setProbeError(errorText(e))
    } finally {
      setProbing(false)
    }
  }

  const handleCopyCommand = async (cmd: string) => {
    if (await copyText(cmd)) {
      setCopiedCmd(cmd)
      window.setTimeout(() => setCopiedCmd((cur) => (cur === cmd ? null : cur)), 1500)
    }
  }

  return (
    <main className="page page-form host-diag-page">
      <div className="page-head">
        <AppLink className="icon-btn" href={`/hosts/${id}/edit`} aria-label={t('common.back')}>
          <ChevronLeft size={20} />
        </AppLink>
        <h1>{t('hostDiag.pageTitle')}</h1>
      </div>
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
          probeError={probeError}
          copiedCmd={copiedCmd}
          onRecheck={() => void recheck()}
          onCopyCommand={(cmd) => void handleCopyCommand(cmd)}
        />
      )}
    </main>
  )
}
