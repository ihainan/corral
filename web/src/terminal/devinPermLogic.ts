import type { I18nKey } from '../i18n'
import { formatDevinReceiptText, isDevinReceipt } from './approvalReceiptLogic'
import type { ConvoPermissionOutcome, ConvoPermissionRequest } from './conversation'

export { formatDevinReceiptText, isDevinReceipt }

// Pure, DOM-independent helpers for Devin structured approval cards and
// separated lifecycle receipts (v4 §3, v5 §2 & §5).

const REJECT_MARKER_RE = /\s*\[corral:[0-9a-fA-F]{16,128}\]/g

export function isDevinPermissionRequest(req: ConvoPermissionRequest | undefined | null): boolean {
  return !!req && req.agent_kind === 'devin'
}

export function stripDevinRejectMarker(s: string): string {
  if (!s || !s.includes('[corral:')) return s
  return s.replace(REJECT_MARKER_RE, '').trim()
}

export function devinPermDeadlineMs(req: ConvoPermissionRequest | undefined | null, nowMs: number): number {
  if (!req) return 0
  if (typeof req.remaining_ms === 'number' && Number.isFinite(req.remaining_ms)) {
    return nowMs + Math.max(0, req.remaining_ms)
  }
  if (typeof req.web_submit_deadline_ms === 'number' && req.web_submit_deadline_ms > 0) {
    return req.web_submit_deadline_ms
  }
  return req.expires_at_ms > 0 ? req.expires_at_ms : 0
}

// Formats transient outcomes (timeout / release / disconnect) for Devin per v5 §5.2:
// Never claims "已交回终端" and never writes a receipt.
export function formatDevinOutcomeText(
  outcome: Pick<ConvoPermissionOutcome, 'reason' | 'behavior'>,
  tr: (k: I18nKey, p?: Record<string, string | number>) => string,
): string {
  switch (outcome.reason) {
    case 'corral':
      return outcome.behavior === 'deny'
        ? tr('permHook.devin.submittedDeny')
        : tr('permHook.devin.submittedAllow')
    case 'circuit_breaker':
      return tr('permHook.devin.circuitBrokenOutcome')
    case 'timeout':
    case 'to_terminal':
    case 'no_web_client':
    case 'binding_lost':
    case 'closed':
    case 'disconnected':
    case 'shutdown':
    default:
      return tr('permHook.devin.timedOutHandledByDevin')
  }
}
