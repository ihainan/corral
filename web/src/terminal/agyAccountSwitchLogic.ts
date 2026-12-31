// Pure types and state helpers for the guided Antigravity account switch flow.
// Kept React-free so both AgyAccountSwitchDialog.tsx and Node unit tests share
// the exact same categorization, busy-reason, and quota-summary rules.

import type { AgyOtherAccountQuota, ConvoQuota, ConvoQuotaWindow, ConvoTrouble } from './conversation'
import { pickMostUsedQuotaWindow } from './quotaPlan'

export interface AgySwitchCandidateSession {
  work_session_id: string
  pane: string
  transport: 'herdr' | 'tmux' | 'acp'
  agy_sid: string
  title: string
  cwd?: string
  bound_account?: string
  account_state: 'confirmed' | 'unknown'
  idle: boolean
  turn_active?: boolean
  active_subagents?: number
  bg_cmds?: number
  shared_server?: boolean
}

export interface AgySwitchPreviewResponse {
  host_id: number
  host_name: string
  current_account?: string
  signed_out?: boolean
  shared_server_running?: boolean
  shared_server_active_turns?: number
  sessions: AgySwitchCandidateSession[]
  other_accounts?: AgyOtherAccountQuota[]
}

export interface AgySwitchPlanOption {
  index: number
  label: string
}

export type AgySwitchFlowPhase =
  | 'starting'
  | 'awaiting_code'
  | 'awaiting_plan'
  | 'verifying'
  | 'completed'
  | 'failed'
  | 'cancelled'

export interface AgySwitchQuotaGroup {
  name: string
  five_hour?: ConvoQuotaWindow
  weekly?: ConvoQuotaWindow
}

export type AgySwitchQuota = ConvoQuota & {
  known?: boolean
  groups?: AgySwitchQuotaGroup[]
}

export interface AgySwitchFlowState {
  flow_id: string
  phase: AgySwitchFlowPhase
  auth_url?: string
  plans?: AgySwitchPlanOption[]
  previous_account?: string
  new_account?: string
  quota?: AgySwitchQuota
  sessions?: AgySwitchCandidateSession[]
  error_code?: string
  error_message?: string
}

export interface AgyBatchRestartTarget {
  work_session_id: string
  pane: string
  agy_sid: string
}

export interface AgyBatchRestartResult {
  work_session_id: string
  pane: string
  agy_sid: string
  ok: boolean
  skipped_busy?: boolean
  error_code?: string
  error_message?: string
}

export interface AgyBatchRestartResponse {
  results: AgyBatchRestartResult[]
}

export const AGY_SWITCH_POLL_INTERVAL_MS = 1500
export const AGY_SWITCH_SUBMIT_TIMEOUT_MS = 30000
export const AGY_SWITCH_BATCH_RESTART_TIMEOUT_MS = 60000

export function isAgySwitchPollingPhase(phase?: AgySwitchFlowPhase): boolean {
  return phase === 'starting' || phase === 'verifying'
}

export function isAgySwitchCancellablePhase(phase?: AgySwitchFlowPhase): boolean {
  return phase === 'starting' || phase === 'awaiting_code' || phase === 'awaiting_plan' || phase === 'verifying'
}

export function isAgySwitchGuardPhase(phase?: AgySwitchFlowPhase): boolean {
  return phase === 'starting' || phase === 'awaiting_code' || phase === 'awaiting_plan' || phase === 'verifying'
}

export function agySwitchCandidateKey(
  s: Pick<AgySwitchCandidateSession, 'work_session_id' | 'pane' | 'agy_sid'>,
): string {
  return `${s.work_session_id}\0${s.pane}\0${s.agy_sid}`
}

export interface CategorizedAgySwitchSessions {
  idleEligible: AgySwitchCandidateSession[]
  busyProtected: AgySwitchCandidateSession[]
  unknownAccount: AgySwitchCandidateSession[]
  alreadyCurrent: AgySwitchCandidateSession[]
}

export function categorizeAgySwitchSessions(
  sessions: readonly AgySwitchCandidateSession[] | undefined,
  newAccount: string | undefined,
  currentAgySid?: string,
): CategorizedAgySwitchSessions {
  const idleEligible: AgySwitchCandidateSession[] = []
  const busyProtected: AgySwitchCandidateSession[] = []
  const unknownAccount: AgySwitchCandidateSession[] = []
  const alreadyCurrent: AgySwitchCandidateSession[] = []
  const normNew = (newAccount ?? '').trim().toLowerCase()
  const normCurSid = (currentAgySid ?? '').trim()

  for (const s of sessions ?? []) {
    if (s.account_state === 'unknown') {
      unknownAccount.push(s)
      continue
    }
    const bound = (s.bound_account ?? '').trim()
    if (!bound || (normNew && bound.toLowerCase() === normNew)) {
      alreadyCurrent.push(s)
      continue
    }
    if (s.idle) {
      idleEligible.push(s)
    } else {
      busyProtected.push(s)
    }
  }

  if (normCurSid) {
    const sortCurrentFirst = (a: AgySwitchCandidateSession, b: AgySwitchCandidateSession) => {
      const aCur = a.agy_sid === normCurSid ? 0 : 1
      const bCur = b.agy_sid === normCurSid ? 0 : 1
      return aCur - bCur
    }
    idleEligible.sort(sortCurrentFirst)
    busyProtected.sort(sortCurrentFirst)
  }

  return { idleEligible, busyProtected, unknownAccount, alreadyCurrent }
}

export interface BusySessionReason {
  kind: 'turn' | 'subagents' | 'bg_cmds' | 'shared_server' | 'busy'
  count?: number
}

export function getBusySessionReasons(
  s: AgySwitchCandidateSession,
  sharedServerActiveTurns?: number,
): BusySessionReason[] {
  const out: BusySessionReason[] = []
  if (s.turn_active) {
    out.push({ kind: 'turn' })
  }
  if (typeof s.active_subagents === 'number' && s.active_subagents > 0) {
    out.push({ kind: 'subagents', count: Math.floor(s.active_subagents) })
  }
  if (typeof s.bg_cmds === 'number' && s.bg_cmds > 0) {
    out.push({ kind: 'bg_cmds', count: Math.floor(s.bg_cmds) })
  }
  if (s.shared_server && typeof sharedServerActiveTurns === 'number' && sharedServerActiveTurns > 0) {
    out.push({ kind: 'shared_server', count: Math.floor(sharedServerActiveTurns) })
  }
  if (out.length === 0 && !s.idle) {
    if (s.shared_server) out.push({ kind: 'shared_server' })
    else out.push({ kind: 'busy' })
  }
  return out
}

export function shouldOfferSharedServerRestart(
  selectedSessions: readonly AgySwitchCandidateSession[],
  preview?: Pick<AgySwitchPreviewResponse, 'shared_server_running' | 'shared_server_active_turns'> | null,
): boolean {
  if (selectedSessions.length === 0) return false
  if ((preview?.shared_server_active_turns ?? 0) > 0) return false
  if (selectedSessions.some((s) => s.shared_server === true)) return true
  if (preview?.shared_server_running === true && selectedSessions.every((s) => s.shared_server !== false)) {
    return true
  }
  return false
}

export interface QuotaRemainingPart {
  kind: 'five_hour' | 'weekly'
  expired: boolean
  activeOnHost: boolean
  remainingPct: number
}

export function extractQuotaRemainingParts(
  quota:
    | {
        five_hour?: ConvoQuotaWindow
        weekly?: ConvoQuotaWindow
        groups?: readonly AgySwitchQuotaGroup[]
      }
    | undefined,
  nowSec: number,
  activeOnHost: boolean,
): QuotaRemainingPart[] {
  if (!quota) return []
  const five = quota.five_hour ?? pickMostUsedQuotaWindow(quota.groups, (g) => g.five_hour, nowSec)
  const weekly = quota.weekly ?? pickMostUsedQuotaWindow(quota.groups, (g) => g.weekly, nowSec)
  const out: QuotaRemainingPart[] = []
  const push = (kind: 'five_hour' | 'weekly', w: ConvoQuotaWindow | undefined) => {
    if (!w) return
    const expired = w.resets_at > 0 && w.resets_at <= nowSec
    const used = Math.round(Math.max(0, Math.min(100, w.used)))
    const remainingPct = expired ? 100 : Math.max(0, Math.min(100, 100 - used))
    out.push({ kind, expired, activeOnHost, remainingPct })
  }
  push('five_hour', five)
  push('weekly', weekly)
  return out
}

const QUOTA_LIMIT_TEXT_RE = /\b429\b|RESOURCE_EXHAUSTED|rate[_\s-]?limit|quota/i

export function isAgyQuotaLimitTrouble(tr: ConvoTrouble | undefined): boolean {
  if (!tr) return false
  if (tr.kind === 'limit') return true
  if (tr.kind === 'api') {
    if (tr.status === 429) return true
    if (tr.text && QUOTA_LIMIT_TEXT_RE.test(tr.text)) return true
  }
  return false
}

export function isAgyQuotaLimitApiError(err: { status?: string | number; headline?: string; raw?: string }): boolean {
  if (String(err.status ?? '').trim() === '429') return true
  return QUOTA_LIMIT_TEXT_RE.test(`${err.headline ?? ''} ${err.raw ?? ''}`)
}
