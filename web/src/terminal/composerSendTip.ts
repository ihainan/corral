// Pure policy helpers for the conversation composer's primary Send and
// secondary Send-Now / Queue-After buttons and their instant custom tooltips.
// Kept free of React/DOM imports so Node test scripts can verify every agent,
// working state, viewport width, and keyboard/touch combination directly.

export type ComposerTipAgent = 'claude' | 'agy' | 'codex' | 'other'

export interface ComposerAltTipSpec {
  kind: 'sendNow' | 'queueAfter'
  labelKey: 'convo.claudeSendNow' | 'convo.agySendNow' | 'convo.queueAfter'
  tipKey: 'convo.sendTip.claudeNow' | 'convo.sendTip.agyNow' | 'convo.sendTip.codexQueueAfter'
  shortcut?: string
  showTextOnWide: boolean
}

export interface ComposerSendTipPlan {
  primaryLabelKey: 'term.send'
  primaryTipKey: 'convo.sendTip.send' | 'convo.sendTip.queue' | 'convo.sendTip.codexSteer'
  primaryShortcut?: string
  alt: ComposerAltTipSpec | null
}

// Breakpoint (px) at which "Send now" displays its text label beside the icon.
// Matches landscape tablet (1180x820) and desktop (1440); phone (390x844) and
// portrait tablet (820x1180) use the compact icon button with touch-visible tip.
export const SEND_NOW_LABEL_MIN_W = 900

// Hold duration (ms) for revealing the custom tooltip on touch without firing click.
export const SEND_TIP_LONG_PRESS_MS = 380

export function shouldShowSendNowLabel(viewportWidth: number): boolean {
  return viewportWidth >= SEND_NOW_LABEL_MIN_W
}

export function resolveComposerSendTips(opts: {
  agent: ComposerTipAgent
  working: boolean
  hasDraft: boolean
  canShowAlt: boolean
  showShortcut: boolean
  sendKey: string
  sendNowKey: string
}): ComposerSendTipPlan {
  const { agent, working, hasDraft, canShowAlt, showShortcut, sendKey, sendNowKey } = opts
  const primaryShortcut = showShortcut ? sendKey : undefined

  if (!working) {
    return {
      primaryLabelKey: 'term.send',
      primaryTipKey: 'convo.sendTip.send',
      primaryShortcut,
      alt: null,
    }
  }

  if (agent === 'claude') {
    return {
      primaryLabelKey: 'term.send',
      primaryTipKey: 'convo.sendTip.queue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.claudeSendNow',
              tipKey: 'convo.sendTip.claudeNow',
              shortcut: showShortcut ? sendNowKey : undefined,
              showTextOnWide: true,
            }
          : null,
    }
  }

  if (agent === 'agy') {
    return {
      primaryLabelKey: 'term.send',
      primaryTipKey: 'convo.sendTip.queue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.agySendNow',
              tipKey: 'convo.sendTip.agyNow',
              shortcut: showShortcut ? sendNowKey : undefined,
              showTextOnWide: true,
            }
          : null,
    }
  }

  if (agent === 'codex') {
    return {
      primaryLabelKey: 'term.send',
      primaryTipKey: 'convo.sendTip.codexSteer',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'queueAfter',
              labelKey: 'convo.queueAfter',
              tipKey: 'convo.sendTip.codexQueueAfter',
              shortcut: undefined,
              showTextOnWide: false,
            }
          : null,
    }
  }

  return {
    primaryLabelKey: 'term.send',
    primaryTipKey: 'convo.sendTip.send',
    primaryShortcut,
    alt: null,
  }
}
