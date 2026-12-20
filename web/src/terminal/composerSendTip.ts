// Pure policy helpers for the conversation composer's single primary action
// button (Send / Queue / Steer / Stop), its secondary action menu, instant
// desktop tooltips, touch long-press guard, and post-switch accidental-click guard.
// Kept free of React/DOM imports so Node test scripts can verify every agent,
// working state, touch long-press / drift guard, tooltip placement, and
// keyboard/touch combination directly.

export type ComposerTipAgent = 'claude' | 'agy' | 'codex' | 'other'

export interface ComposerAltTipSpec {
  kind: 'sendNow' | 'queueAfter'
  labelKey: 'convo.claudeSendNow' | 'convo.agySendNow' | 'convo.queueAfter'
  shortcut?: string
}

export interface ComposerSendTipPlan {
  showPrimary: boolean
  primaryLabelKey: 'term.send' | 'convo.sendQueue' | 'convo.sendSteer'
  primaryShowLabel: boolean
  primaryTipKey: 'convo.sendTip.send' | 'convo.sendTip.queue' | 'convo.sendTip.agyQueue' | 'convo.sendTip.codexSteer'
  primaryShortcut?: string
  alt: ComposerAltTipSpec | null
}

// Hold duration (ms) for opening the secondary action menu on touch without firing send.
export const SEND_TIP_LONG_PRESS_MS = 380

// Finger movement threshold (px) that cancels a pending long-press and suppresses click.
export const SEND_TIP_MOVE_PX = 10

// Max distance (px) from button bottom to composer-box top where desktop hover
// tooltips also clear the composer box.
export const SEND_TIP_DESKTOP_CLEAR_MAX_PX = 160

// Brief guard window (ms) after the single primary button switches between Stop
// and Send/Queue/Steer during which pointer clicks are ignored so an in-flight
// tap cannot accidentally trigger the newly swapped action (keyboard unaffected).
export const COMPOSER_MODE_SWITCH_GUARD_MS = 250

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
      primaryShowLabel: false,
      primaryTipKey: 'convo.sendTip.queue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.claudeSendNow',
              shortcut: showShortcut ? sendNowKey : undefined,
            }
          : null,
    }
  }

  if (agent === 'agy') {
    return {
      showPrimary: hasContent,
      primaryLabelKey: 'convo.sendQueue',
      primaryShowLabel: false,
      primaryTipKey: 'convo.sendTip.agyQueue',
      primaryShortcut,
      alt:
        canShowAlt && hasDraft
          ? {
              kind: 'sendNow',
              labelKey: 'convo.agySendNow',
              shortcut: showShortcut ? sendNowKey : undefined,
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
              shortcut: undefined,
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

export function formatComposerSendTip(
  plan: ComposerSendTipPlan,
  translate: (
    key:
      | ComposerSendTipPlan['primaryTipKey']
      | ComposerAltTipSpec['labelKey']
      | 'convo.sendTip.keyWrap',
    params?: { key: string },
  ) => string,
): string {
  const primary =
    translate(plan.primaryTipKey) +
    (plan.primaryShortcut ? translate('convo.sendTip.keyWrap', { key: plan.primaryShortcut }) : '')
  if (plan.alt?.shortcut) {
    return `${primary} · ${translate(plan.alt.labelKey)}${translate('convo.sendTip.keyWrap', { key: plan.alt.shortcut })}`
  }
  return primary
}

export function shouldIgnoreComposerClick(opts: {
  isPointer: boolean
  switchedAt: number
  now: number
  guardMs?: number
}): boolean {
  if (!opts.isPointer || !opts.switchedAt) return false
  const guard = opts.guardMs ?? COMPOSER_MODE_SWITCH_GUARD_MS
  return opts.now - opts.switchedAt < guard
}

// Pure touch-press state machine for ComposerActionBtn:
// - Short tap without drift -> allows click.
// - Long-press firing -> opens secondary action menu and swallows the subsequent click.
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
} {
  if (!state.active) return { state }
  return {
    state: {
      ...state,
      active: false,
      cancelled: true,
      suppressClick: true,
    },
  }
}

export function touchPressUp(state: TouchPressState): {
  state: TouchPressState
  scheduleSuppressReset: boolean
} {
  if (!state.active) {
    return { state, scheduleSuppressReset: false }
  }
  const suppressed = state.longPressed || state.moved || state.cancelled || state.suppressClick
  return {
    state: {
      ...state,
      active: false,
      suppressClick: suppressed,
    },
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
// so compact desktop boxes place the hover/focus tooltip cleanly above `.composer-box`.
export function computeComposerTipBottomPx(
  wrapRect: { bottom: number; height: number },
  boxRect: { top: number } | null,
  _mode: 'hover' | 'focus',
  gap = 8,
): number {
  const base = Math.round(wrapRect.height) + gap
  if (!boxRect) return base
  const clearBox = Math.round(wrapRect.bottom - boxRect.top) + gap
  if (clearBox <= SEND_TIP_DESKTOP_CLEAR_MAX_PX) {
    return Math.max(base, clearBox)
  }
  return base
}

export interface ComposerStopPlacement {
  // Show the Stop button in the composer's single primary slot only while
  // working with an empty draft and no pending upload.
  inComposer: boolean
  // Fall back to the top bar Stop button when the composer is hidden
  // (e.g. replaced by an approval/question card).
  inHeader: boolean
  // Keep Stop always reachable in the conversation header ⋮ menu while working,
  // including when the composer holds a draft or upload.
  inHeaderMenu: boolean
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
  const hasContent = opts.hasDraft || opts.hasUpload
  return {
    inComposer: active && !opts.askHides && !hasContent,
    inHeader: active && opts.askHides,
    inHeaderMenu: active,
    escStops: active && !opts.askHides && !hasContent && !opts.sending && !opts.sentAt,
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
