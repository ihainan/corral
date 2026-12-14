// Pure policy helpers for the conversation composer's primary Send and
// secondary Send-Now / Queue-After buttons and their instant custom tooltips.
// Kept free of React/DOM imports so Node test scripts can verify every agent,
// working state, viewport width, touch long-press / drift guard, tooltip
// placement, and keyboard/touch combination directly.

export type ComposerTipAgent = 'claude' | 'agy' | 'codex' | 'other'

export interface ComposerAltTipSpec {
  kind: 'sendNow' | 'queueAfter'
  labelKey: 'convo.claudeSendNow' | 'convo.agySendNow' | 'convo.queueAfter'
  shortLabelKey: 'convo.claudeSendNowShort' | 'convo.agySendNowShort' | 'convo.queueAfterShort'
  tipKey: 'convo.sendTip.claudeNow' | 'convo.sendTip.agyNow' | 'convo.sendTip.codexQueueAfter'
  shortcut?: string
  showTextOnWide: boolean
  showTextOnNarrow: boolean
}

export interface ComposerSendTipPlan {
  showPrimary: boolean
  primaryLabelKey: 'term.send' | 'convo.sendQueue' | 'convo.sendSteer'
  primaryShowLabel: boolean
  primaryTipKey: 'convo.sendTip.send' | 'convo.sendTip.queue' | 'convo.sendTip.agyQueue' | 'convo.sendTip.codexSteer'
  primaryShortcut?: string
  alt: ComposerAltTipSpec | null
}

// Breakpoint (px) at which "Send now" displays its text label beside the icon.
// Matches landscape tablet (1180x820) and desktop (1440); phone (390x844) and
// portrait tablet (820x1180) use the compact icon button with touch-visible tip.
export const SEND_NOW_LABEL_MIN_W = 900

// Hold duration (ms) for revealing the custom tooltip on touch without firing click.
export const SEND_TIP_LONG_PRESS_MS = 380

// Finger movement threshold (px) that cancels a pending long-press and suppresses click.
export const SEND_TIP_MOVE_PX = 10

// Duration (ms) after finger release before a touch-opened tooltip auto-dismisses.
export const SEND_TIP_AUTO_DISMISS_MS = 2000

// Max distance (px) from button bottom to composer-box top where desktop hover
// tooltips also clear the composer box; touch tooltips always clear the box.
export const SEND_TIP_DESKTOP_CLEAR_MAX_PX = 160

export function shouldShowSendNowLabel(viewportWidth: number): boolean {
  return viewportWidth >= SEND_NOW_LABEL_MIN_W
}

export function resolveComposerSendTips(opts: {
  agent: ComposerTipAgent
  working: boolean
  hasDraft: boolean
  hasUpload?: boolean
  canShowAlt: boolean
  showShortcut: boolean
  sendKey: string
  sendNowKey: string
}): ComposerSendTipPlan {
  const { agent, working, hasDraft, hasUpload = false, canShowAlt, showShortcut, sendKey, sendNowKey } = opts
  const primaryShortcut = showShortcut ? sendKey : undefined
  const hasContent = hasDraft || hasUpload

  if (!working) {
    return {
      showPrimary: true,
      primaryLabelKey: 'term.send',
      primaryShowLabel: false,
      primaryTipKey: 'convo.sendTip.send',
      primaryShortcut,
      alt: null,
    }
  }

  if (agent === 'claude') {
    return {
      showPrimary: hasContent,
      primaryLabelKey: 'convo.sendQueue',
      primaryShowLabel: true,
      primaryTipKey: 'convo.sendTip.queue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.claudeSendNow',
              shortLabelKey: 'convo.claudeSendNowShort',
              tipKey: 'convo.sendTip.claudeNow',
              shortcut: showShortcut ? sendNowKey : undefined,
              showTextOnWide: true,
              showTextOnNarrow: true,
            }
          : null,
    }
  }

  if (agent === 'agy') {
    return {
      showPrimary: hasContent,
      primaryLabelKey: 'convo.sendQueue',
      primaryShowLabel: true,
      primaryTipKey: 'convo.sendTip.agyQueue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.agySendNow',
              shortLabelKey: 'convo.agySendNowShort',
              tipKey: 'convo.sendTip.agyNow',
              shortcut: showShortcut ? sendNowKey : undefined,
              showTextOnWide: true,
              showTextOnNarrow: true,
            }
          : null,
    }
  }

  if (agent === 'codex') {
    return {
      showPrimary: hasContent,
      primaryLabelKey: 'convo.sendSteer',
      primaryShowLabel: true,
      primaryTipKey: 'convo.sendTip.codexSteer',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'queueAfter',
              labelKey: 'convo.queueAfter',
              shortLabelKey: 'convo.queueAfterShort',
              tipKey: 'convo.sendTip.codexQueueAfter',
              shortcut: undefined,
              showTextOnWide: true,
              showTextOnNarrow: true,
            }
          : null,
    }
  }

  return {
    showPrimary: hasContent,
    primaryLabelKey: 'term.send',
    primaryShowLabel: false,
    primaryTipKey: 'convo.sendTip.send',
    primaryShortcut,
    alt: null,
  }
}

// Pure touch-press state machine for ComposerActionBtn:
// - Short tap without drift -> allows click.
// - Long-press firing -> opens touch tip and swallows the subsequent click.
// - Drift beyond SEND_TIP_MOVE_PX or pointercancel -> cancels pending timer AND
//   swallows the subsequent click so releasing after drift never sends by mistake.
// - If no synthetic click arrives after pointerup (e.g. finger lifted outside
//   the button), `expireSuppress()` clears suppression so the next tap works.
export interface TouchPressState {
  active: boolean
  startX: number
  startY: number
  longPressed: boolean
  moved: boolean
  cancelled: boolean
  suppressClick: boolean
}

export function createTouchPressState(): TouchPressState {
  return {
    active: false,
    startX: 0,
    startY: 0,
    longPressed: false,
    moved: false,
    cancelled: false,
    suppressClick: false,
  }
}

export function touchPressDown(x: number, y: number): TouchPressState {
  return {
    active: true,
    startX: x,
    startY: y,
    longPressed: false,
    moved: false,
    cancelled: false,
    suppressClick: false,
  }
}

export function touchPressMove(
  state: TouchPressState,
  x: number,
  y: number,
  threshold = SEND_TIP_MOVE_PX,
): { state: TouchPressState; cancelledTimer: boolean } {
  if (!state.active || state.moved) return { state, cancelledTimer: false }
  if (Math.hypot(x - state.startX, y - state.startY) <= threshold) {
    return { state, cancelledTimer: false }
  }
  return {
    state: {
      ...state,
      moved: true,
      suppressClick: true,
    },
    cancelledTimer: !state.longPressed,
  }
}

export function touchPressLongFire(state: TouchPressState): { state: TouchPressState; opened: boolean } {
  if (!state.active || state.moved || state.cancelled) return { state, opened: false }
  return {
    state: {
      ...state,
      longPressed: true,
      suppressClick: true,
    },
    opened: true,
  }
}

export function touchPressCancel(state: TouchPressState): {
  state: TouchPressState
  startAutoDismiss: boolean
} {
  if (!state.active) return { state, startAutoDismiss: false }
  return {
    state: {
      ...state,
      active: false,
      cancelled: true,
      suppressClick: true,
    },
    startAutoDismiss: state.longPressed,
  }
}

export function touchPressUp(state: TouchPressState): {
  state: TouchPressState
  startAutoDismiss: boolean
  scheduleSuppressReset: boolean
} {
  if (!state.active) {
    return { state, startAutoDismiss: false, scheduleSuppressReset: false }
  }
  const suppressed = state.longPressed || state.moved || state.cancelled || state.suppressClick
  return {
    state: {
      ...state,
      active: false,
      suppressClick: suppressed,
    },
    startAutoDismiss: state.longPressed,
    scheduleSuppressReset: suppressed,
  }
}

export function touchPressConsumeClick(state: TouchPressState): { state: TouchPressState; allow: boolean } {
  if (state.suppressClick) {
    return {
      state: { ...state, suppressClick: false },
      allow: false,
    }
  }
  return { state, allow: true }
}

export function touchPressExpireSuppress(state: TouchPressState): TouchPressState {
  if (state.active || !state.suppressClick) return state
  return { ...state, suppressClick: false }
}

// Compute CSS `bottom` offset (px) for `.composer-tip` relative to `.composer-tip-wrap`
// so touch tooltips (and compact desktop boxes) sit cleanly above the top edge of
// `.composer-box` instead of covering draft text inside `.composer-input`.
export function computeComposerTipBottomPx(
  wrapRect: { bottom: number; height: number },
  boxRect: { top: number } | null,
  mode: 'hover' | 'focus' | 'touch',
  gap = 8,
): number {
  const base = Math.round(wrapRect.height) + gap
  if (!boxRect) return base
  const clearBox = Math.round(wrapRect.bottom - boxRect.top) + gap
  if (mode === 'touch') {
    return Math.max(base, clearBox)
  }
  if (clearBox <= SEND_TIP_DESKTOP_CLEAR_MAX_PX) {
    return Math.max(base, clearBox)
  }
  return base
}

export interface ComposerStopPlacement {
  // Keep the Stop button anchored in the composer toolbar regardless of draft
  // content or viewport size, so typing never moves Stop to the top header.
  inComposer: boolean
  // Only fall back to the top bar Stop button when the composer is hidden
  // (e.g. replaced by an approval/question card).
  inHeader: boolean
  // Bare Esc in the composer stops the agent only from an empty input outside
  // the brief post-send guard window.
  escStops: boolean
}

export function resolveComposerStopPlacement(opts: {
  pi: boolean
  canPress: boolean
  askHides: boolean
  sending: boolean
  sentAt: number
  hasDraft: boolean
  hasUpload: boolean
}): ComposerStopPlacement {
  const active = !opts.pi && opts.canPress
  return {
    inComposer: active && !opts.askHides,
    inHeader: active && opts.askHides,
    escStops: active && !opts.askHides && !opts.hasDraft && !opts.hasUpload && !opts.sending && !opts.sentAt,
  }
}

export interface ComposerStopAttrs {
  disabled: boolean
  ariaLabel: string
  title: string
}

export function resolveComposerStopAttrs(opts: {
  interruptDisabled: boolean
  stopNote?: string
  stopLabel: string
  showEscHint: boolean
}): ComposerStopAttrs {
  const note = opts.stopNote || undefined
  return {
    disabled: opts.interruptDisabled,
    ariaLabel: note ?? opts.stopLabel,
    title: note ?? (opts.stopLabel + (opts.showEscHint ? ' (Esc)' : '')),
  }
}
