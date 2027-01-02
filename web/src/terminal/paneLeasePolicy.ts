// Pure 5-state single-controller lease and read-only auto-reply isolation policy
// for PaneTerminal. Kept strictly free of runtime imports (import type only) so
// pure-Node unit tests can transpile and verify every state x action cell.

export type PaneLeaseState = 'control' | 'readonly' | 'replaced' | 'connecting' | 'closed'
export type EffectivePaneLeaseState = 'control' | 'readonly' | 'replaced'
export type PaneActionKind = 'input' | 'auto_reply' | 'resize'

export interface PaneLeaseSnapshot {
  lease: PaneLeaseState
  lastEffectiveLease: EffectivePaneLeaseState | null
  hasActiveController: boolean
  historyReplaying: boolean
  tabActive: boolean
}

export type PaneLeaseEvent =
  | { type: 'connecting' }
  | { type: 'lease'; state: EffectivePaneLeaseState; hasController: boolean }
  | { type: 'replay_start' }
  | { type: 'replay_end' }
  | { type: 'closed' }
  | { type: 'tab_active'; active: boolean }
  | { type: 'explicit_reclaim_arm' }

export function initialPaneLease(tabActive = true): PaneLeaseSnapshot {
  return {
    lease: 'connecting',
    lastEffectiveLease: null,
    hasActiveController: false,
    historyReplaying: false,
    tabActive,
  }
}

export function applyPaneLeaseEvent(prev: PaneLeaseSnapshot, ev: PaneLeaseEvent): PaneLeaseSnapshot {
  switch (ev.type) {
    case 'connecting':
      return {
        ...prev,
        lease: 'connecting',
        historyReplaying: false,
      }
    case 'lease':
      return {
        ...prev,
        lease: ev.state,
        lastEffectiveLease: ev.state,
        hasActiveController: ev.hasController,
      }
    case 'replay_start':
      return {
        ...prev,
        historyReplaying: true,
      }
    case 'replay_end':
      return {
        ...prev,
        historyReplaying: false,
      }
    case 'closed':
      return {
        ...prev,
        lease: 'closed',
        historyReplaying: false,
      }
    case 'tab_active':
      return {
        ...prev,
        tabActive: ev.active,
      }
    case 'explicit_reclaim_arm':
      return {
        ...prev,
        lastEffectiveLease: null,
      }
  }
}

// Strict 5-state x 3-action transmission gate:
// ONLY an active controller on the foreground active tab outside history replay
// may transmit user input, xterm automatic query replies, or PTY resize frames.
export function canTransmitPaneAction(state: PaneLeaseSnapshot, _action: PaneActionKind): boolean {
  return state.lease === 'control' && !state.historyReplaying && state.tabActive
}

// Once a controller is displaced by another device ("replaced"), it MUST remain
// passive on reconnect and never silently steal control back until the user
// explicitly clicks "重新接管" / "Reclaim control".
export function shouldAutoReclaimOnReconnect(lease: PaneLeaseState): boolean {
  return lease === 'control'
}

export function shouldRequestReadonlyOnConnect(opts: {
  initialReadonly?: boolean
  priorSnapshot?: Pick<PaneLeaseSnapshot, 'lease' | 'lastEffectiveLease'>
  priorLease?: PaneLeaseState
}): boolean {
  if (opts.initialReadonly) return true
  const eff = opts.priorSnapshot?.lastEffectiveLease
  if (eff === 'replaced' || eff === 'readonly') return true
  if (opts.priorLease === 'replaced' || opts.priorLease === 'readonly') return true
  return false
}

// Matches a single or concatenated sequence of xterm.js automatic terminal
// query responses:
// - DA1 / DA2 / DA3: ESC [ ? ... c, ESC [ > ... c, ESC [ = ... c
// - DSR / CPR:       ESC [ ... n, ESC [ ? ... n, ESC [ row ; col R
// - DECRPM:          ESC [ ? Ps ; Pm $ y, ESC [ Ps ; Pm $ y
// - XTVERSION:       ESC P > | ... ST
// - OSC 4/10/11/12/52 query replies: ESC ] (4|10|11|12|52) ; ... (BEL | ST)
const AUTO_REPLY_UNIT =
  '(?:' +
  '\\x1b\\[[?>=][0-9;]*c' +
  '|\\x1b\\[\\??[0-9;]*n' +
  '|\\x1b\\[\\d+;\\d+R' +
  '|\\x1b\\[\\??[0-9;]+\\$y' +
  '|\\x1bP>\\|[^\\x1b\\x07]*(?:\\x1b\\\\|\\x07)' +
  '|\\x1b\\](?:4|10|11|12|52);[^\\x07\\x1b]*(?:\\x07|\\x1b\\\\)' +
  ')'

const AUTO_REPLY_RE = new RegExp(`^${AUTO_REPLY_UNIT}+$`)

export function isTerminalAutoReplyPayload(data: string): boolean {
  if (!data || data.charCodeAt(0) !== 0x1b) return false
  return AUTO_REPLY_RE.test(data)
}

export type PaneLeaseBannerAction = 'takeover' | 'reclaim' | 'release' | 'reconnect' | null

export interface PaneLeaseBannerSpec {
  tone: 'control' | 'readonly' | 'replaced' | 'connecting' | 'closed'
  labelKey:
    | 'paneLease.control'
    | 'paneLease.readonlyOther'
    | 'paneLease.readonlyNone'
    | 'paneLease.replaced'
    | 'paneLease.connecting'
    | 'paneLease.closed'
  action: PaneLeaseBannerAction
  actionKey: 'paneLease.takeover' | 'paneLease.reclaim' | 'paneLease.release' | 'paneLease.reconnect' | null
}

export function describePaneLeaseBanner(state: PaneLeaseSnapshot): PaneLeaseBannerSpec {
  if (state.lease === 'control') {
    return {
      tone: 'control',
      labelKey: 'paneLease.control',
      action: 'release',
      actionKey: 'paneLease.release',
    }
  }
  if (state.lease === 'readonly') {
    return {
      tone: 'readonly',
      labelKey: state.hasActiveController ? 'paneLease.readonlyOther' : 'paneLease.readonlyNone',
      action: 'takeover',
      actionKey: 'paneLease.takeover',
    }
  }
  if (state.lease === 'replaced') {
    return {
      tone: 'replaced',
      labelKey: 'paneLease.replaced',
      action: 'reclaim',
      actionKey: 'paneLease.reclaim',
    }
  }
  if (state.lease === 'closed') {
    return {
      tone: 'closed',
      labelKey: 'paneLease.closed',
      action: 'reconnect',
      actionKey: 'paneLease.reconnect',
    }
  }
  return {
    tone: 'connecting',
    labelKey: 'paneLease.connecting',
    action: null,
    actionKey: null,
  }
}
