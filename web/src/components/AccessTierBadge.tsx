import { useEffect, useState, type SyntheticEvent } from 'react'
import { Check, ChevronRight, Copy, Download, KeyRound, Layers, PlugZap, Plus, RotateCw, Settings2, Stethoscope, Terminal } from 'lucide-react'
import { api, errorText, type HerdrInstallStatus, type Host, type HostCapabilities, type HostDiagnostics } from '../api'
import { useSession } from '../app'
import { hasKey, relTime, t, type I18nKey } from '../i18n'
import { navigate } from '../router'
import { openSettingsModal } from '../pages/settingsModal'
import { usePrefs } from '../prefs'
import { AppLink } from './AppLink'
import { LazyDialogSlot, lazyRetry } from './lazyDialog'
import { copyText, Dialog, useToast } from './ui'
import { diagIssueKey, diagSummaryMessage, hasCachedCapabilities, hostDiagnosticsHref } from '../terminal/hostDiagnostics'

const CorraldSection = lazyRetry(() =>
  import('./CorraldSection').then((m) => ({ default: m.CorraldSection })),
)
const HerdrInstallDialog = lazyRetry(() =>
  import('./HerdrInstallDialog').then((m) => ({ default: m.HerdrInstallDialog })),
)
import {
  dismissPlainHintHost,
  hostExperienceLevel,
  restorePlainHintHost,
  tierBadgeKey,
  tierMissingItems,
  tmuxInstallCommand,
  type ExperienceLevel,
} from '../terminal/accessHint'
import { herdrStepLabelKey, shouldOfferHerdrInstall } from '../terminal/herdrInstallLogic'

export interface AccessTierContext {
  hostId?: number
  hostName?: string
  hostTarget?: string
  hostVersion?: number
  level: ExperienceLevel
  auth?: 'password' | 'key' | 'ask'
  credentialUnreadable?: boolean
  tmux?: string
  tmuxVersion?: string
  herdr?: string
  herdrVersion?: string
  os?: string
  procStat?: string
  distro?: string
  corraldRunning?: boolean
  corraldAdminDisabled?: boolean
  sessionPersistence?: 'none' | 'tmux' | 'herdr' | 'acp'
  isPlainSession?: boolean
  installHintsMuted?: boolean
}

// Stop React synthetic events fired inside a portaled Dialog from bubbling up
// the React component tree into clickable ancestor rows (e.g. Hosts table rows).
const stopPortalEvent = (e: SyntheticEvent) => {
  e.stopPropagation()
}

export function AccessTierBadge({
  ctx,
  mode = 'dialog',
  expanded,
  onToggle,
  onHostEdit,
  onCheckHost,
  onSwitchToKey,
  onReopen,
  onInstallHerdr,
  onHerdrInstalled,
  onMuted,
  className,
}: {
  ctx: AccessTierContext
  mode?: 'dialog' | 'inline'
  expanded?: boolean
  onToggle?: () => void
  onHostEdit?: () => void
  onCheckHost?: () => void
  onSwitchToKey?: () => void
  onReopen?: (kind: 'herdr' | 'mux') => void
  onInstallHerdr?: () => void
  onHerdrInstalled?: (st: HerdrInstallStatus) => void
  onMuted?: () => void
  className?: string
}) {
  const toast = useToast()
  const [open, setOpen] = useState(false)
  const [installOpen, setInstallOpen] = useState(false)
  const badgeKey = tierBadgeKey(ctx.level)
  if (!badgeKey && !installOpen) return null

  const label = badgeKey ? t(badgeKey) : ''
  const isBasic = ctx.level === 'basic'
  const isOpen = mode === 'inline' ? !!expanded : open

  const triggerInstallHerdr = () => {
    setOpen(false)
    if (onInstallHerdr) {
      onInstallHerdr()
    } else if (ctx.hostId) {
      setInstallOpen(true)
    }
  }

  return (
    <>
      {badgeKey && (
        <button
          type="button"
          className={'access-tier-badge ' + (isBasic ? 'is-basic' : 'is-standard') + (className ? ' ' + className : '')}
          aria-expanded={isOpen}
          aria-label={t('access.badge.aria', { level: label })}
          onPointerDown={stopPortalEvent}
          onMouseDown={stopPortalEvent}
          onDoubleClick={stopPortalEvent}
          onClick={(e) => {
            e.preventDefault()
            e.stopPropagation()
            if (mode === 'inline') {
              onToggle?.()
            } else {
              setOpen(true)
            }
          }}
        >
          {label}
        </button>
      )}
      {mode === 'dialog' && open && (
        <span
          className="access-tier-portal-stop"
          onClick={stopPortalEvent}
          onDoubleClick={stopPortalEvent}
          onPointerDown={stopPortalEvent}
          onPointerUp={stopPortalEvent}
          onMouseDown={stopPortalEvent}
          onKeyDown={stopPortalEvent}
        >
          <Dialog
            title={t(isBasic ? 'access.detail.basicTitle' : 'access.detail.standardTitle')}
            sub={ctx.hostName}
            icon={isBasic ? <Terminal size={18} /> : <Layers size={18} />}
            onClose={() => setOpen(false)}
            className="access-tier-dialog"
          >
            <AccessTierDetails
              ctx={ctx}
              onActionDone={() => setOpen(false)}
              onHostEdit={onHostEdit}
              onCheckHost={onCheckHost}
              onSwitchToKey={onSwitchToKey}
              onReopen={onReopen}
              onInstallHerdr={ctx.hostId || onInstallHerdr ? triggerInstallHerdr : undefined}
              onMuted={onMuted}
            />
            <div className="dialog-actions">
              <button type="button" className="btn" onClick={() => setOpen(false)}>
                {t('common.close')}
              </button>
            </div>
          </Dialog>
        </span>
      )}
      {installOpen && ctx.hostId && (
        <LazyDialogSlot
          reset={HerdrInstallDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setInstallOpen(false)
          }}
        >
          <HerdrInstallDialog
            hostId={ctx.hostId}
            hostName={ctx.hostName || ''}
            auth={ctx.auth}
            hostTarget={ctx.hostTarget}
            expectedVersion={ctx.hostVersion}
            onInstalled={onHerdrInstalled}
            onOpenHerdr={onReopen ? () => onReopen('herdr') : undefined}
            onClose={() => setInstallOpen(false)}
          />
        </LazyDialogSlot>
      )}
    </>
  )
}

export function AccessTierDetails({
  ctx,
  onActionDone,
  onHostEdit,
  onCheckHost,
  onSwitchToKey,
  onReopen,
  onInstallHerdr,
  onMuted,
}: {
  ctx: AccessTierContext
  onActionDone?: () => void
  onHostEdit?: () => void
  onCheckHost?: () => void
  onSwitchToKey?: () => void
  onReopen?: (kind: 'herdr' | 'mux') => void
  onInstallHerdr?: () => void
  onMuted?: () => void
}) {
  const { boot } = useSession()
  const [copied, setCopied] = useState<'tmux' | null>(null)
  const [muting, setMuting] = useState(false)
  const corraldAdminDisabled = ctx.corraldAdminDisabled ?? !!boot?.corrald_admin_disabled
  const items = tierMissingItems({
    level: ctx.level,
    auth: ctx.auth,
    credential_unreadable: ctx.credentialUnreadable,
    os: ctx.os,
    proc_stat: ctx.procStat,
    tmux: ctx.tmux,
    tmux_version: ctx.tmuxVersion,
    herdr: ctx.herdr,
    herdr_version: ctx.herdrVersion,
    corrald_running: ctx.corraldRunning,
    corrald_admin_disabled: corraldAdminDisabled,
    sessionPersistence: ctx.sessionPersistence,
    isPlainSession: ctx.isPlainSession,
  })
  const tmuxCmd = tmuxInstallCommand(ctx.os, ctx.distro)

  const copyCmd = async (cmd: string) => {
    if (await copyText(cmd)) {
      setCopied('tmux')
      window.setTimeout(() => setCopied((cur) => (cur === 'tmux' ? null : cur)), 1500)
    }
  }

  const goHostSettings = (tab?: 'tools') => {
    onActionDone?.()
    if (onHostEdit && !tab) {
      onHostEdit()
    } else if (ctx.hostId) {
      navigate(tab ? `/hosts/${ctx.hostId}/edit?tab=${tab}` : `/hosts/${ctx.hostId}/edit`)
    }
  }

  const goCheckHost = () => {
    onActionDone?.()
    if (onCheckHost) {
      onCheckHost()
    } else if (ctx.hostId) {
      navigate(`/hosts/${ctx.hostId}/edit?check=1`)
    }
  }

  const goSwitchToKey = () => {
    onActionDone?.()
    if (onSwitchToKey) {
      onSwitchToKey()
    } else if (ctx.hostId) {
      navigate(`/hosts/${ctx.hostId}/edit?switchKey=1`)
    }
  }

  const triggerReopen = (kind: 'herdr' | 'mux') => {
    onActionDone?.()
    onReopen?.(kind)
  }

  const muteHost = async () => {
    if (!ctx.hostId || muting) return
    setMuting(true)
    dismissPlainHintHost(ctx.hostId)
    try {
      await api('PUT', `/api/hosts/${ctx.hostId}/install-hints`, { muted: true })
    } catch {
      /* local dismissal already persisted */
    } finally {
      setMuting(false)
      onMuted?.()
      onActionDone?.()
    }
  }

  return (
    <div className="access-tier-detail">
      <p className="access-tier-lead">
        {items.length === 0 && corraldAdminDisabled
          ? t('corrald.adminDisabled')
          : t(ctx.level === 'standard' ? 'access.detail.nextFull' : 'access.detail.nextStandard')}
      </p>
      <ul className="access-tier-list">
        {items.map((item) => (
          <li key={item.id} className="access-tier-item">
            <p className="access-tier-desc">
              {item.id === 'non_linux' && ctx.os
                ? t('access.missing.nonLinux', { os: ctx.os })
                : t(item.descKey)}
            </p>
            {(item.action === 'install_herdr' || item.action === 'install_mux') && (
              <div className="access-tier-cmds">
                {onInstallHerdr && boot?.herdr_install !== false && (
                  <div className="access-tier-acts">
                    <button
                      type="button"
                      className="btn btn-primary"
                      onClick={() => {
                        onActionDone?.()
                        onInstallHerdr()
                      }}
                    >
                      <Download size={15} aria-hidden="true" />
                      {item.id === 'herdr_broken' ? t('herdrInstall.reinstallBtn') : t('herdrInstall.btn')}
                    </button>
                  </div>
                )}
                {item.action === 'install_mux' && (
                  <div className="access-tier-cmd">
                    <span className="access-tier-cmd-label">{t('term.plainHint.tmuxLabel')}</span>
                    <div className="access-tier-cmd-box">
                      <code>{tmuxCmd}</code>
                      <button
                        type="button"
                        className="btn access-tier-copy"
                        aria-label={t('common.copy')}
                        onClick={() => void copyCmd(tmuxCmd)}
                      >
                        {copied === 'tmux' ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                      </button>
                    </div>
                  </div>
                )}
              </div>
            )}
            {item.action === 'check_host' && ctx.auth !== 'ask' && (ctx.hostId || onCheckHost) && (
              <div className="access-tier-acts">
                <button type="button" className="btn" onClick={goCheckHost}>
                  <PlugZap size={15} aria-hidden="true" />
                  {t('access.act.checkHost')}
                </button>
              </div>
            )}
            {item.action === 'switch_to_key' && (ctx.hostId || onSwitchToKey) && (
              <div className="access-tier-acts">
                <button type="button" className="btn" onClick={goSwitchToKey}>
                  <KeyRound size={15} aria-hidden="true" />
                  {t('host.switchKeyBtn')}
                </button>
              </div>
            )}
            {(item.action === 'reopen_herdr' || item.action === 'reopen_mux') && onReopen && (
              <>
                <div className="access-tier-acts">
                  <button
                    type="button"
                    className="btn btn-primary"
                    onClick={() => triggerReopen(item.action === 'reopen_herdr' ? 'herdr' : 'mux')}
                  >
                    {item.action === 'reopen_herdr' ? (
                      <Plus size={15} aria-hidden="true" />
                    ) : (
                      <RotateCw size={15} aria-hidden="true" />
                    )}
                    {t(
                      item.id === 'plain_session_herdr'
                        ? 'access.act.reopenInHerdr'
                        : item.action === 'reopen_herdr'
                          ? 'access.act.reopenHerdr'
                          : 'access.act.reopenMux',
                    )}
                  </button>
                </div>
                {item.id === 'tmux_on_herdr_host' && (
                  <p className="access-tier-note">{t('access.act.newHerdrNote')}</p>
                )}
              </>
            )}
            {(item.action === 'edit_auth' || item.action === 'reenter_cred' || item.action === 'enable_corrald') && ctx.hostId && (
              <div className="access-tier-acts">
                <button
                  type="button"
                  className="btn"
                  onClick={() => goHostSettings(item.action === 'enable_corrald' ? 'tools' : undefined)}
                >
                  <Settings2 size={15} aria-hidden="true" />
                  {t(
                    item.action === 'reenter_cred'
                      ? 'access.act.reenterCred'
                      : item.action === 'enable_corrald'
                        ? 'access.act.enableCorrald'
                        : 'access.act.hostSettings',
                  )}
                </button>
              </div>
            )}
          </li>
        ))}
      </ul>
      {ctx.hostId && (
        <div className="access-tier-foot">
          <button
            type="button"
            className="link-btn access-tier-diag-link"
            onClick={() => {
              onActionDone?.()
              navigate(hostDiagnosticsHref(ctx.hostId!))
            }}
          >
            {t('hostDiag.viewLink')}
          </button>
          {!ctx.installHintsMuted && items.some((i) => i.action === 'install_herdr' || i.action === 'install_mux') && (
            <button type="button" className="link-btn access-tier-mute" disabled={muting} onClick={() => void muteHost()}>
              {t('access.act.muteHost')}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

function capChipStatus(state: string | undefined, version?: string): 'ok' | 'missing' | 'unknown' {
  if (state === 'broken') return 'missing'
  if (state === 'installed') return version === '' ? 'missing' : 'ok'
  if (state === 'missing') return 'missing'
  return 'unknown'
}

function capValueText(state: string | undefined, version: string | undefined): string {
  if (state === 'broken') return t('hostCaps.broken')
  if (state === 'installed') {
    return version ? version : t('hostCaps.broken')
  }
  if (state === 'missing') return t('hostCaps.missing')
  return t('hostCaps.unknown')
}

function osArchText(caps: HostCapabilities | null | undefined): string {
  if (!caps) return t('hostCaps.unknown')
  const os = caps.os?.trim() || ''
  const arch = caps.arch?.trim() || caps.machine?.trim() || ''
  if (!os && !arch) return t('hostCaps.unknown')
  return `${os || t('hostCaps.unknown')} · ${arch || t('hostCaps.unknown')}`
}

export function HostCapabilitiesSection({
  hostId,
  hostName,
  hostTarget,
  savedHostVersion,
  unsavedConnChanges = false,
  editing,
  auth,
  credentialUnreadable,
  caps,
  diagnostics,
  corraldRunning,
  onCorraldRunningChange,
  installHintsMuted,
  onInstallHintsMutedChange,
  checking,
  hasActiveSession = false,
  hasRunningAgents,
  onRecheck,
  onOpenTerminal,
  onOpenHerdr,
  onSwitchToKey,
  onCapsChange,
}: {
  hostId?: number
  hostName: string
  hostTarget?: string
  savedHostVersion?: number
  unsavedConnChanges?: boolean
  editing: boolean
  auth: 'password' | 'key' | 'ask'
  credentialUnreadable?: boolean
  caps: HostCapabilities | null
  diagnostics?: HostDiagnostics | null
  corraldRunning: boolean
  onCorraldRunningChange: (running: boolean) => void
  installHintsMuted: boolean
  onInstallHintsMutedChange: (muted: boolean) => void
  checking: boolean
  hasActiveSession?: boolean
  hasRunningAgents?: boolean
  onRecheck: () => void
  onOpenTerminal?: () => void
  onOpenHerdr?: () => void
  onSwitchToKey?: () => void
  onCapsChange?: (caps: HostCapabilities, host?: Host) => void
}) {
  const { boot } = useSession()
  const toast = useToast()
  const prefs = usePrefs()
  const [savingMute, setSavingMute] = useState(false)
  const [herdrInstallOpen, setHerdrInstallOpen] = useState(false)
  const [herdrJob, setHerdrJob] = useState<HerdrInstallStatus | null>(null)
  const [copiedTmux, setCopiedTmux] = useState(false)

  // Check if a herdr installation is already running or just completed on this
  // host (e.g. user left the page during installation and came back).
  useEffect(() => {
    if (!editing || hostId === undefined) return
    let alive = true
    const loadJob = async () => {
      try {
        const st = await api<HerdrInstallStatus>('GET', `/api/hosts/${hostId}/install-herdr`)
        if (!alive) return
        setHerdrJob(st)
        if (st.state === 'succeeded' && st.capabilities) {
          onCapsChange?.(st.capabilities, st.host)
        }
      } catch {
        /* ignore */
      }
    }
    void loadJob()
    return () => {
      alive = false
    }
  }, [editing, hostId])

  useEffect(() => {
    if (!editing || hostId === undefined || herdrJob?.state !== 'running') return
    let alive = true
    const timer = window.setInterval(async () => {
      try {
        const st = await api<HerdrInstallStatus>('GET', `/api/hosts/${hostId}/install-herdr`)
        if (!alive) return
        setHerdrJob(st)
        if (st.state === 'succeeded' && st.capabilities) {
          onCapsChange?.(st.capabilities, st.host)
        }
      } catch {
        /* ignore */
      }
    }, 600)
    return () => {
      alive = false
      window.clearInterval(timer)
    }
  }, [editing, hostId, herdrJob?.state, onCapsChange])

  const level = hostExperienceLevel({
    auth,
    credential_unreadable: credentialUnreadable,
    capabilities: caps,
    corrald_running: corraldRunning,
  })
  const tierLabel =
    level === 'full'
      ? t('access.tier.full')
      : level === 'standard'
        ? t('access.tier.standard')
        : level === 'basic'
          ? t('access.tier.basic')
          : t('access.tier.unknown')
  const herdrRunning = herdrJob?.state === 'running'
  const diagHerdrInstallStatus = diagnostics?.items?.find((it) => it.feature === 'herdr_install')?.status
  const herdrGatewayAvailable = herdrJob !== null ? herdrJob.available : boot?.herdr_install !== false
  const herdrBroken = caps?.herdr === 'broken' || (caps?.herdr === 'installed' && !caps?.herdr_version)
  const showHerdrAction =
    editing &&
    hostId !== undefined &&
    (herdrRunning ||
      shouldOfferHerdrInstall(caps, {
        gatewayAvailable: herdrGatewayAvailable,
        diagHerdrInstallStatus,
      }))
  const tmuxCmd = tmuxInstallCommand(caps?.os, caps?.distro)
  const copyTmux = async () => {
    if (await copyText(tmuxCmd)) {
      setCopiedTmux(true)
      window.setTimeout(() => setCopiedTmux(false), 1500)
    }
  }

  const toggleHostHints = async (enabled: boolean) => {
    if (!editing || !hostId || savingMute) return
    const nextMuted = !enabled
    setSavingMute(true)
    onInstallHintsMutedChange(nextMuted)
    if (nextMuted) dismissPlainHintHost(hostId)
    else restorePlainHintHost(hostId)
    try {
      await api('PUT', `/api/hosts/${hostId}/install-hints`, { muted: nextMuted })
    } catch {
      onInstallHintsMutedChange(!nextMuted)
      if (nextMuted) restorePlainHintHost(hostId)
      else dismissPlainHintHost(hostId)
      toast(t('error.internal'), true)
    } finally {
      setSavingMute(false)
    }
  }

  return (
    <section className="host-caps-sec" aria-labelledby="host-caps-title">
      <div className="host-caps-head">
        <div className="host-caps-head-text">
          <h3 id="host-caps-title">{t('hostCaps.title')}</h3>
          <span className="host-caps-checked">
            {caps?.checked_at
              ? t('hostCaps.checkedAt', { when: relTime(caps.checked_at) })
              : auth === 'ask'
                ? t('access.missing.askUncheckedCaps')
                : t('hostCaps.neverChecked')}
          </span>
        </div>
        {auth === 'ask' ? (
          <div className="host-caps-head-acts">
            {hasActiveSession ? (
              <button
                type="button"
                className="btn host-caps-recheck"
                onClick={onRecheck}
                disabled={checking || unsavedConnChanges}
              >
                <PlugZap size={16} aria-hidden="true" />
                {checking ? t('hostCaps.checking') : caps?.checked_at ? t('hostCaps.checkNow') : t('hostCaps.checkFirst')}
              </button>
            ) : (
              onOpenTerminal && (
                <button
                  type="button"
                  className="btn host-caps-recheck"
                  onClick={onOpenTerminal}
                  disabled={checking || unsavedConnChanges}
                >
                  <Terminal size={16} aria-hidden="true" />
                  {t('hostCaps.openTerminalToCheck')}
                </button>
              )
            )}
            {onSwitchToKey && (
              <button
                type="button"
                className="btn host-caps-recheck"
                onClick={onSwitchToKey}
                disabled={checking || unsavedConnChanges}
              >
                <KeyRound size={16} aria-hidden="true" />
                {t('host.switchKeyBtn')}
              </button>
            )}
          </div>
        ) : (
          <button
            type="button"
            className="btn host-caps-recheck"
            onClick={onRecheck}
            disabled={checking || unsavedConnChanges}
          >
            <PlugZap size={16} aria-hidden="true" />
            {checking ? t('hostCaps.checking') : caps?.checked_at ? t('hostCaps.checkNow') : t('hostCaps.checkFirst')}
          </button>
        )}
      </div>

      <div className="host-caps-group">
        <div className="host-caps-row">
          <span className="host-caps-k">{t('access.tier.label')}</span>
          <span className={'host-caps-tier is-' + (level || 'unknown')}>{tierLabel}</span>
        </div>

        <div className="host-caps-row is-chips">
          <div className="host-cap-chips">
            <span className={'host-cap-chip is-' + capChipStatus(caps?.herdr, caps?.herdr_version ?? '')}>
              <span className="host-cap-dot" aria-hidden="true" />
              <span className="host-cap-name">herdr</span>
              <span className="host-cap-val">{capValueText(caps?.herdr, caps?.herdr_version)}</span>
            </span>
            <span className={'host-cap-chip is-' + capChipStatus(caps?.tmux)}>
              <span className="host-cap-dot" aria-hidden="true" />
              <span className="host-cap-name">tmux</span>
              <span className="host-cap-val">{capValueText(caps?.tmux, caps?.tmux_version)}</span>
            </span>
            <span className={'host-cap-chip is-' + (caps?.os || caps?.arch || caps?.machine ? 'info' : 'unknown')}>
              <span className="host-cap-name">{t('hostCaps.sysArch')}</span>
              <span className="host-cap-val">{osArchText(caps)}</span>
            </span>
            {caps?.agents && (() => {
              const all = ['claude', 'codex', 'devin', 'opencode', 'agy', 'pi'] as const
              const installed = all.filter((k) => caps.agents?.[k] === 'installed')
              const known = all.some((k) => caps.agents?.[k] === 'installed' || caps.agents?.[k] === 'missing')
              if (!known) return null
              const chipState = installed.length > 0 ? 'ok' : hasRunningAgents ? 'info' : 'missing'
              const chipVal =
                installed.length > 0
                  ? installed.map((k) => t(`newAgent.kind.${k}`)).join(', ')
                  : hasRunningAgents
                    ? t('hostCaps.agentsNoneRunning')
                    : t('hostCaps.agentsNone')
              return (
                <span className={'host-cap-chip is-' + chipState}>
                  <span className="host-cap-dot" aria-hidden="true" />
                  <span className="host-cap-name">{t('hostCaps.agents')}</span>
                  <span className="host-cap-val">{chipVal}</span>
                </span>
              )
            })()}
          </div>
        </div>

        {editing && hostId !== undefined && (() => {
          const summaryMsg = diagSummaryMessage(diagnostics)
          const pi = diagnostics?.primary_issue
          const piKey = pi ? diagIssueKey(pi.code) : ''
          const subText =
            pi && hasKey(piKey)
              ? t(piKey as I18nKey, pi.params)
              : summaryMsg && hasCachedCapabilities(caps) && hasKey(summaryMsg.key)
                ? t(summaryMsg.key as I18nKey, summaryMsg.params)
                : t('hostDiag.entrySubUnchecked')
          return (
            <div className="host-caps-row is-nav">
              <AppLink className="host-caps-diag-row" href={hostDiagnosticsHref(hostId)}>
                <span className="host-caps-diag-icon" aria-hidden="true">
                  <Stethoscope size={16} />
                </span>
                <span className="host-caps-diag-text">
                  <span className="host-caps-diag-title">{t('hostDiag.title')}</span>
                  <span className="host-caps-diag-sub">{subText}</span>
                </span>
                <ChevronRight size={16} className="host-caps-diag-chev" aria-hidden="true" />
              </AppLink>
            </div>
          )
        })()}

        {showHerdrAction && (
          <div className="host-caps-row">
            <div className="host-caps-herdr-row">
              <div className="host-caps-herdr-info">
                <span className="host-caps-herdr-title">
                  {herdrRunning
                    ? t('herdrInstall.runningBanner', { step: t(herdrStepLabelKey(herdrJob?.step)) })
                    : herdrBroken
                      ? t('herdrInstall.reinstallBtn')
                      : caps?.herdr === 'installed'
                        ? t('herdrInstall.upgradeBtn')
                        : t('herdrInstall.btn')}
                </span>
                <span className="host-caps-herdr-sub">
                  {t('herdrInstall.factPath')} · {t('herdrInstall.factNoRoot')}
                </span>
              </div>
              <button
                type="button"
                className={'btn host-caps-herdr-btn' + (herdrRunning ? '' : ' btn-primary')}
                disabled={unsavedConnChanges}
                onClick={() => setHerdrInstallOpen(true)}
              >
                <Download size={15} aria-hidden="true" />
                {herdrRunning
                  ? t('herdrInstall.viewProgress')
                  : herdrBroken
                    ? t('herdrInstall.reinstallBtn')
                    : caps?.herdr === 'installed'
                      ? t('herdrInstall.upgradeBtn')
                      : t('herdrInstall.btn')}
              </button>
            </div>
          </div>
        )}

        {caps?.tmux === 'missing' && (
          <div className="host-caps-row">
            <div className="access-tier-cmd" style={{ width: '100%' }}>
              <span className="access-tier-cmd-label">{t('term.plainHint.tmuxLabel')}</span>
              <div className="access-tier-cmd-box">
                <code>{tmuxCmd}</code>
                <button
                  type="button"
                  className="btn access-tier-copy"
                  aria-label={copiedTmux ? t('common.copied') : t('common.copy')}
                  onClick={() => void copyTmux()}
                >
                  {copiedTmux ? <Check size={14} aria-hidden="true" /> : <Copy size={14} aria-hidden="true" />}
                </button>
              </div>
            </div>
          </div>
        )}

        {editing && hostId !== undefined && (
          <div className="host-caps-row is-switch">
            <label className="setting">
              <span className="setting-label">
                <span>{t('hostCaps.installHints')}</span>
                <span className="hint">
                  {prefs.installHints === 'never' ? t('hostCaps.globalOff') : t('hostCaps.installHintsHint')}
                </span>
              </span>
              <span className="setting-control">
                <input
                  type="checkbox"
                  role="switch"
                  className="switch"
                  checked={!installHintsMuted}
                  disabled={savingMute}
                  onChange={(e) => void toggleHostHints(e.target.checked)}
                />
              </span>
            </label>
            {prefs.installHints === 'never' && (
              <button
                type="button"
                className="btn host-caps-settings-btn"
                onClick={() => openSettingsModal('notifications', 'advanced', 'installHints')}
              >
                {t('hostCaps.openSettings')}
              </button>
            )}
          </div>
        )}
      </div>

      {editing && hostId !== undefined && (
        <LazyDialogSlot
          fallback={null}
          reset={CorraldSection.reset}
          onError={(err) => toast(errorText(err), true)}
        >
          <CorraldSection
            hostId={hostId}
            hostName={hostName}
            embedded
            disabled={unsavedConnChanges}
            onRunningChange={onCorraldRunningChange}
          />
        </LazyDialogSlot>
      )}
      {herdrInstallOpen && editing && hostId !== undefined && !unsavedConnChanges && (
        <LazyDialogSlot
          reset={HerdrInstallDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setHerdrInstallOpen(false)
          }}
        >
          <HerdrInstallDialog
            hostId={hostId}
            hostName={hostName}
            auth={auth}
            hostTarget={hostTarget}
            expectedVersion={savedHostVersion}
            onOpenHerdr={onOpenHerdr}
            onInstalled={(st) => {
              setHerdrJob(st)
              if (st.capabilities) {
                onCapsChange?.(st.capabilities, st.host)
              }
            }}
            onClose={() => {
              setHerdrInstallOpen(false)
              void api<HerdrInstallStatus>('GET', `/api/hosts/${hostId}/install-herdr`)
                .then((st) => setHerdrJob(st))
                .catch(() => {})
            }}
          />
        </LazyDialogSlot>
      )}
    </section>
  )
}
