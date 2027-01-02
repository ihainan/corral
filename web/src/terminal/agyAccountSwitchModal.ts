// Lightweight opener event for the guided Antigravity account switch modal.
// Keeps callers (Conversation, QuotaChipPopover, Subscriptions) decoupled from
// the lazy-loaded AgyAccountSwitchDialog chunk so the main bundle stays lean.

export const OPEN_AGY_ACCOUNT_SWITCH = 'corral.openAgyAccountSwitch'
export const AGY_ACCOUNT_SWITCH_COMPLETED = 'corral.agyAccountSwitchCompleted'

export interface AgyAccountSwitchRequest {
  hostId: number
  hostName?: string
  currentAgySid?: string
  onCompleted?: () => void
}

export function openAgyAccountSwitchModal(req: AgyAccountSwitchRequest): void {
  if (!req || !Number.isFinite(req.hostId) || req.hostId <= 0) return
  if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') return
  window.dispatchEvent(new CustomEvent<AgyAccountSwitchRequest>(OPEN_AGY_ACCOUNT_SWITCH, { detail: req }))
}

export function emitAgyAccountSwitchCompleted(hostId: number): void {
  if (!Number.isFinite(hostId) || hostId <= 0) return
  if (typeof window === 'undefined' || typeof window.dispatchEvent !== 'function') return
  window.dispatchEvent(new CustomEvent<{ hostId: number }>(AGY_ACCOUNT_SWITCH_COMPLETED, { detail: { hostId } }))
}
