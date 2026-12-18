import type { I18nKey } from '../i18n'
import { formatDevinReceiptText, isDevinReceipt } from './approvalReceiptLogic'
import type { ConvoPermissionOutcome, ConvoPermissionRequest } from './conversation'

export { formatDevinReceiptText, isDevinReceipt }

// Pure, DOM-independent helpers for Devin structured approval cards and
// separated lifecycle receipts (v4 §3, v5 §2 & §5).

const REJECT_MARKER_RE = /[ \t]*\[corral:[0-9a-fA-F]{32,128}\]/g

// Module-level bounded cache of first-observed local deadlines keyed by request ID.
// Ensures remounting DevinPermissionCard or receiving stale remaining_ms values
// can NEVER extend the authoritative 600s submit countdown (P2-08).
const MAX_DEVIN_DEADLINE_CACHE = 256
const devinDeadlineCache = new Map<string, number>()

export function resetDevinPermDeadlineCacheForTest(): void {
  devinDeadlineCache.clear()
}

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

// Resolves the monotonically non-increasing local deadline for a Devin request.
// First sight anchors the deadline from relative remaining_ms; subsequent
// remounts or updates may only tighten (never extend) the deadline (P2-08).
export function resolveDevinPermDeadlineMs(req: ConvoPermissionRequest | undefined | null, nowMs: number): number {
  if (!req) return 0
  const computed = devinPermDeadlineMs(req, nowMs)
  if (!req.id) return computed
  const cached = devinDeadlineCache.get(req.id)
  let next = computed
  if (cached !== undefined && cached > 0) {
    next = computed > 0 ? Math.min(cached, computed) : cached
  }
  if (next > 0) {
    if (devinDeadlineCache.size >= MAX_DEVIN_DEADLINE_CACHE && !devinDeadlineCache.has(req.id)) {
      const oldest = devinDeadlineCache.keys().next().value
      if (oldest !== undefined) devinDeadlineCache.delete(oldest)
    }
    devinDeadlineCache.set(req.id, next)
  }
  return next
}

export interface DevinTransientNotice {
  key: string
  requestId: string
  reason: string
  behavior?: string
  atMs: number
}

export const DEVIN_TRANSIENT_NOTICE_TTL_MS = 120_000

export function createDevinTransientNotice(
  scopeKey: string,
  requestId: string,
  reason: string,
  atMs: number,
  behavior?: string,
): DevinTransientNotice | null {
  const r = (reason || '').trim()
  if (!scopeKey || !r || r === 'corral') return null
  return { key: scopeKey, requestId, reason: r, behavior, atMs }
}

export function isDevinTransientNoticeActive(
  notice: DevinTransientNotice | null | undefined,
  scopeKey: string,
  nowMs: number,
  ttlMs: number = DEVIN_TRANSIENT_NOTICE_TTL_MS,
): boolean {
  if (!notice || notice.key !== scopeKey) return false
  return nowMs >= notice.atMs && nowMs - notice.atMs <= ttlMs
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
