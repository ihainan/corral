import { useEffect, useRef, useState } from 'react'
import { Bot, Check, ChevronDown, ChevronUp, Download, Plus, SquareTerminal, Stethoscope } from 'lucide-react'
import { t } from '../i18n'
import { navigate } from '../router'
import { AppLink } from './AppLink'
import type { OnboardingChecklistModel, OnboardingStep } from '../terminal/onboardingLogic'
import { isDesktopSettings, openSettingsModal } from '../pages/settingsModal'

export function GettingStartedCard({
  model,
  busy = false,
  defaultCollapsed = false,
  onOpenSession,
  onInstallHerdr,
  onHide,
}: {
  model: OnboardingChecklistModel
  busy?: boolean
  defaultCollapsed?: boolean
  onOpenSession?: (hostId: number, sessionKind: 'herdr' | 'tmux' | 'picker') => void
  onInstallHerdr?: (hostId: number) => void
  onHide: () => void
}) {
  const userToggledRef = useRef(false)
  const [expanded, setExpanded] = useState(!defaultCollapsed)

  useEffect(() => {
    if (!defaultCollapsed) {
      setExpanded(true)
      userToggledRef.current = false
    } else if (!userToggledRef.current) {
      setExpanded(false)
    }
  }, [defaultCollapsed])

  if (!model.visible) return null

  const isCollapsed = defaultCollapsed && !expanded
  if (isCollapsed) {
    return (
      <section className="onboarding-section is-collapsed" aria-labelledby="onboarding-title">
        <div className="onboarding-card is-collapsed">
          <div className="onboarding-banner-row">
            <div className="onboarding-banner-main">
              <h2 id="onboarding-title">{t('onboarding.title')}</h2>
              <span className="onboarding-progress">
                {t('onboarding.progress', {
                  done: model.completedCoreCount,
                  total: model.totalCoreCount,
                })}
              </span>
            </div>
            <div className="onboarding-banner-acts">
              <button
                type="button"
                className="btn btn-ghost onboarding-toggle-btn"
                aria-expanded={false}
                onClick={() => {
                  userToggledRef.current = true
                  setExpanded(true)
                }}
              >
                <span>{t('onboarding.expand')}</span>
                <ChevronDown size={15} aria-hidden="true" />
              </button>
              <button
                type="button"
                className="btn btn-ghost onboarding-hide-btn"
                title={t('onboarding.hideHint')}
                onClick={onHide}
              >
                {t('onboarding.hide')}
              </button>
            </div>
          </div>
        </div>
      </section>
    )
  }

  const act = model.nextAction
  const coreSteps = model.steps.filter((s) => !s.optional)
  const pushStep = model.steps.find((s) => s.id === 'enable_push')
  const pushDone = pushStep?.state === 'done'
  const openPushSettings = () => {
    if (isDesktopSettings()) openSettingsModal('notifications')
    else navigate('/settings/notifications')
  }

  const renderPrimaryAction = () => {
    switch (act.kind) {
      case 'add_host':
        return (
          <AppLink className="btn btn-primary" href="/hosts/new">
            <Plus size={16} aria-hidden="true" />
            {t('onboarding.act.addHost')}
          </AppLink>
        )
      case 'install_herdr':
        if (act.hostId && onInstallHerdr) {
          return (
            <>
              <button
                type="button"
                className="btn btn-primary"
                disabled={busy}
                onClick={() => onInstallHerdr(act.hostId!)}
              >
                <Download size={16} aria-hidden="true" />
                {t('onboarding.act.installHerdr', { host: act.hostName ?? '' })}
              </button>
              <AppLink className="btn" href={`/hosts/${act.hostId}/diagnostics`}>
                <Stethoscope size={16} aria-hidden="true" />
                {t('hosts.readinessCheck')}
              </AppLink>
            </>
          )
        }
        return act.hostId ? (
          <AppLink className="btn btn-primary" href={`/hosts/${act.hostId}/diagnostics`}>
            <Stethoscope size={16} aria-hidden="true" />
            {t('onboarding.act.checkReadiness', { host: act.hostName ?? '' })}
          </AppLink>
        ) : null
      case 'open_readiness':
        return act.hostId ? (
          <AppLink className="btn btn-primary" href={`/hosts/${act.hostId}/diagnostics`}>
            <Stethoscope size={16} aria-hidden="true" />
            {t('onboarding.act.checkReadiness', { host: act.hostName ?? '' })}
          </AppLink>
        ) : null
      case 'open_session':
        if (act.hostId && onOpenSession) {
          const label =
            act.sessionKind === 'herdr'
              ? t('onboarding.act.openHerdr', { host: act.hostName ?? '' })
              : act.sessionKind === 'tmux'
                ? t('onboarding.act.openTmux', { host: act.hostName ?? '' })
                : t('onboarding.act.openSession', { host: act.hostName ?? '' })
          return (
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy}
              onClick={() => onOpenSession(act.hostId!, act.sessionKind ?? 'picker')}
            >
              <SquareTerminal size={16} aria-hidden="true" />
              {label}
            </button>
          )
        }
        return null
      case 'start_agent':
        return (
          <AppLink className="btn btn-primary" href="/agents">
            <Bot size={16} aria-hidden="true" />
            {t('onboarding.act.startAgent')}
          </AppLink>
        )
      default:
        return null
    }
  }

  const primaryAction = renderPrimaryAction()
  const showMuxGlossary =
    model.currentStepId === 'readiness' ||
    model.currentStepId === 'open_session' ||
    model.currentStepId === 'add_host'

  return (
    <section className="onboarding-section" aria-labelledby="onboarding-title">
      <div className="onboarding-card">
        <div className="onboarding-head">
          <div className="onboarding-head-text">
            <div className="onboarding-title-row">
              <h2 id="onboarding-title">{t('onboarding.title')}</h2>
              <span className="onboarding-progress">
                {t('onboarding.progress', {
                  done: model.completedCoreCount,
                  total: model.totalCoreCount,
                })}
              </span>
            </div>
            <p className="onboarding-sub">
              {model.coreDone ? t('onboarding.allDone') : t('onboarding.subtitle')}
            </p>
          </div>
          <div className="onboarding-head-acts">
            {defaultCollapsed && (
              <button
                type="button"
                className="btn btn-ghost onboarding-toggle-btn"
                aria-expanded={true}
                onClick={() => {
                  userToggledRef.current = true
                  setExpanded(false)
                }}
              >
                <span>{t('onboarding.collapse')}</span>
                <ChevronUp size={15} aria-hidden="true" />
              </button>
            )}
            <button
              type="button"
              className="btn btn-ghost onboarding-hide-btn"
              title={t('onboarding.hideHint')}
              onClick={onHide}
            >
              {t('onboarding.hide')}
            </button>
          </div>
        </div>

        <ol className="onboarding-steps">
          {coreSteps.map((step: OnboardingStep, idx: number) => (
            <li
              key={step.id}
              className={
                'onboarding-step' +
                (step.state === 'current' ? ' is-current' : '') +
                (step.state === 'done' ? ' is-done' : '')
              }
              aria-current={step.state === 'current' ? 'step' : undefined}
            >
              <div className="onboarding-step-top">
                <span className="onboarding-step-num" aria-hidden="true">
                  {step.state === 'done' ? <Check size={13} strokeWidth={2.25} /> : idx + 1}
                </span>
                <span className="onboarding-step-title" title={t(`onboarding.step.${step.id}.title`)}>{t(`onboarding.step.${step.id}.title`)}</span>
              </div>
              <p className="onboarding-step-sub">{t(`onboarding.step.${step.id}.sub`)}</p>
            </li>
          ))}
        </ol>

        {showMuxGlossary && (
          <div className="onboarding-glossary">
            <p>{t('onboarding.glossary.herdr')}</p>
            <p>{t('onboarding.glossary.tmux')}</p>
          </div>
        )}

        {primaryAction && (
          <div className="onboarding-foot">
            <div className="onboarding-acts">{primaryAction}</div>
          </div>
        )}

        {pushStep && (
          <div className={'onboarding-opt-row' + (pushDone ? ' is-done' : '')}>
            <span className={'onboarding-opt-icon' + (pushDone ? ' is-done' : '')} aria-hidden="true">
              <Check size={12} strokeWidth={2.25} />
            </span>
            <span className="onboarding-opt-text">{t('onboarding.optPush.note')}</span>
            <button type="button" className="link-btn onboarding-opt-link" onClick={openPushSettings}>
              {t(pushDone ? 'onboarding.optPush.manage' : 'onboarding.optPush.enable')}
            </button>
          </div>
        )}
      </div>
    </section>
  )
}
