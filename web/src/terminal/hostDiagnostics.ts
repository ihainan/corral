import type {
  DiagStatus,
  Host,
  HostCapabilities,
  HostDiagIssue,
  HostDiagItem,
  HostDiagnostics,
  SessionInfo,
} from '../api'

const OPTIONAL_DIAG_FEATURES = new Set(['corrald_push', 'herdr_install'])

export interface DiagCounts {
  available: number
  partial: number
  unavailable: number
  unknown: number
  neutral: number
  total: number
  coreAvailable: number
  corePartial: number
  coreUnavailable: number
  coreUnknown: number
  coreAttention: number
  coreTotal: number
}

export interface DiagSummaryMessage {
  key: string
  params?: Record<string, number>
}

export interface EmptyDiagHint {
  hostId: number
  hostName: string
  issue?: HostDiagIssue
}

export interface ConvoDiagHint {
  hostId: number
  hostName: string
  /** i18n key suffix under hostDiag.issue.* (when kind === 'issue') or hostDiag.reason.* (when kind === 'reason'). */
  textKind?: 'issue' | 'reason'
  code?: string
  params?: Record<string, string>
}

export function isOptionalDiagItem(item: Pick<HostDiagItem, 'feature' | 'optional'>): boolean {
  return item.optional ?? OPTIONAL_DIAG_FEATURES.has(item.feature)
}

export function diagSummaryCounts(diag: HostDiagnostics | null | undefined): DiagCounts {
  const counts: DiagCounts = {
    available: 0,
    partial: 0,
    unavailable: 0,
    unknown: 0,
    neutral: 0,
    total: 0,
    coreAvailable: 0,
    corePartial: 0,
    coreUnavailable: 0,
    coreUnknown: 0,
    coreAttention: 0,
    coreTotal: 0,
  }
  if (!diag?.items?.length) return counts
  for (const item of diag.items) {
    const optional = isOptionalDiagItem(item)
    counts.total++
    if (!optional) counts.coreTotal++
    if (item.status === 'available') {
      counts.available++
      if (!optional) counts.coreAvailable++
    } else if (item.status === 'partial') {
      counts.partial++
      if (!optional) counts.corePartial++
    } else if (item.status === 'unavailable') {
      if (optional) {
        counts.neutral++
      } else {
        counts.unavailable++
        counts.coreUnavailable++
      }
    } else if (item.status === 'not_enabled' || item.status === 'not_configured' || item.status === 'not_needed') {
      counts.neutral++
    } else {
      counts.unknown++
      if (!optional) counts.coreUnknown++
    }
  }
  counts.coreAttention = counts.coreUnavailable + counts.corePartial
  return counts
}

/**
 * Returns a denominator-free summary of core feature readiness so optional
 * enhancements (corrald push acceleration, one-click herdr installer) are
 * never counted as host defects, and never-checked hosts do not show "0/6".
 */
export function diagSummaryMessage(diag: HostDiagnostics | null | undefined): DiagSummaryMessage | null {
  const counts = diagSummaryCounts(diag)
  if (counts.coreTotal === 0) return null
  if (counts.coreAttention > 0) {
    return counts.coreAttention === 1
      ? { key: 'hostDiag.summaryAttentionOne', params: { count: 1 } }
      : { key: 'hostDiag.summaryAttention', params: { count: counts.coreAttention } }
  }
  if (counts.coreUnknown === counts.coreTotal) {
    return null
  }
  if (counts.coreUnknown > 0) {
    return { key: 'hostDiag.summaryPending', params: { count: counts.coreUnknown } }
  }
  return { key: 'hostDiag.summaryAllReady' }
}

/**
 * Maps a diagnostic item to the shared Settings status pill (.sm-badge) tone.
 * Optional enhancements never render in danger red.
 */
export function diagBadgeTone(item: Pick<HostDiagItem, 'feature' | 'status' | 'optional'>): '' | 'is-ok' | 'is-warn' | 'is-danger' {
  if (item.status === 'available') return 'is-ok'
  if (item.status === 'partial') return 'is-warn'
  if (item.status === 'unavailable') return isOptionalDiagItem(item) ? '' : 'is-danger'
  return ''
}

export function hasCachedCapabilities(caps: HostCapabilities | null | undefined): boolean {
  if (!caps) return false
  if (caps.checked_at && caps.checked_at > 0) return true
  if (caps.os || caps.arch || caps.machine || caps.proc_stat || caps.python3) return true
  if (caps.tmux === 'installed' || caps.tmux === 'missing') return true
  if (caps.herdr === 'installed' || caps.herdr === 'missing' || caps.herdr === 'broken') return true
  if (caps.agents && Object.keys(caps.agents).length > 0) return true
  return false
}

/**
 * Reports whether opening the diagnostics page should automatically run a
 * read-only probe: true when the host has never been probed or its cached
 * capabilities use the legacy format (missing extended diagnostic fields).
 */
export function shouldAutoProbeHost(
  host: Pick<Host, 'capabilities' | 'diagnostics'> | null | undefined,
): boolean {
  if (!host) return false
  if (typeof host.diagnostics?.needs_probe === 'boolean') {
    return host.diagnostics.needs_probe
  }
  const caps = host.capabilities
  if (!hasCachedCapabilities(caps)) return true
  if (!caps?.proc_stat || !caps?.proc_environ || !caps?.python3 || !caps?.in_container || !caps?.is_wsl) {
    return true
  }
  if (caps.tmux === 'installed' && !caps.tmux_sessions) {
    return true
  }
  return false
}

export function diagFeatureTitleKey(feature: string): string {
  return `hostDiag.feature.${feature}`
}

export function diagStatusLabelKey(status: DiagStatus | string): string {
  switch (status) {
    case 'available':
      return 'hostDiag.status.available'
    case 'partial':
      return 'hostDiag.status.partial'
    case 'unavailable':
      return 'hostDiag.status.unavailable'
    case 'not_enabled':
      return 'hostDiag.status.not_enabled'
    case 'not_configured':
      return 'hostDiag.status.not_configured'
    case 'not_needed':
      return 'hostDiag.status.not_needed'
    default:
      return 'hostDiag.status.unknown'
  }
}

export function diagReasonKey(code: string): string {
  return `hostDiag.reason.${code}`
}

export function diagSuggestKey(code: string): string {
  return `hostDiag.suggest.${code}`
}

export function diagNoteKey(code: string): string {
  return `hostDiag.note.${code}`
}

export function diagIssueKey(code: string): string {
  return `hostDiag.issue.${code}`
}

export function diagCorraldStateKey(state: string | undefined): string {
  switch (state) {
    case 'running':
      return 'hostDiag.corrald.running'
    case 'stopped':
      return 'hostDiag.corrald.stopped'
    case 'not_installed':
      return 'hostDiag.corrald.not_installed'
    case 'unsupported':
      return 'hostDiag.corrald.unsupported'
    default:
      return 'hostCaps.unknown'
  }
}

export function diagCommandParam(item: HostDiagItem): string | null {
  const cmd = item.params?.cmd?.trim()
  return cmd ? cmd : null
}

export function hostDiagnosticsHref(hostId: number): string {
  return `/hosts/${hostId}/diagnostics`
}

/**
 * Picks the most relevant host diagnostic hint to display in the Agents page
 * empty state ("no agents detected"). Prefers hosts with currently open
 * sessions, then hosts with a server-reported primary_issue.
 */
export function pickAgentsEmptyDiagHint(
  sessions: readonly Pick<SessionInfo, 'host_id'>[] | null | undefined,
  hosts: readonly Pick<Host, 'id' | 'name' | 'diagnostics'>[] | null | undefined,
): EmptyDiagHint | null {
  if (!hosts?.length) return null
  const byId = new Map<number, Pick<Host, 'id' | 'name' | 'diagnostics'>>()
  for (const h of hosts) byId.set(h.id, h)

  const openHostIds = [...new Set((sessions ?? []).map((s) => s.host_id).filter((id) => id > 0))]
  if (openHostIds.length > 0) {
    for (const id of openHostIds) {
      const h = byId.get(id)
      if (h?.diagnostics?.primary_issue) {
        return { hostId: h.id, hostName: h.name, issue: h.diagnostics.primary_issue }
      }
    }
    if (openHostIds.length === 1) {
      const h = byId.get(openHostIds[0])
      if (h) return { hostId: h.id, hostName: h.name }
    }
    return null
  }

  for (const h of hosts) {
    if (h.diagnostics?.primary_issue) {
      return { hostId: h.id, hostName: h.name, issue: h.diagnostics.primary_issue }
    }
  }
  if (hosts.length === 1) {
    return { hostId: hosts[0].id, hostName: hosts[0].name }
  }
  return null
}

/**
 * Picks the most relevant host diagnostic hint for ConversationView when
 * conversation reading reports 'unsupported' or 'no_reader'.
 */
export function pickConvoUnsupportedDiagHint(
  reason: string | undefined,
  persistence: SessionInfo['persistence'],
  host: Pick<Host, 'id' | 'name' | 'diagnostics'> | null | undefined,
): ConvoDiagHint | null {
  if (!host || (reason !== 'unsupported' && reason !== 'no_reader' && reason !== 'no_sqlite3')) return null
  const diag = host.diagnostics

  if (reason === 'no_reader' || reason === 'no_sqlite3') {
    const sqliteItem = diag?.items?.find((it) => it.feature === 'sqlite_convo')
    if (sqliteItem && sqliteItem.status !== 'available' && sqliteItem.reason_code) {
      return {
        hostId: host.id,
        hostName: host.name,
        textKind: 'reason',
        code: sqliteItem.reason_code,
        params: sqliteItem.params,
      }
    }
    if (reason === 'no_sqlite3') {
      return {
        hostId: host.id,
        hostName: host.name,
        textKind: 'reason',
        code: 'python3_no_sqlite3',
      }
    }
    if (diag?.primary_issue) {
      return {
        hostId: host.id,
        hostName: host.name,
        textKind: 'issue',
        code: diag.primary_issue.code,
        params: diag.primary_issue.params,
      }
    }
    return { hostId: host.id, hostName: host.name }
  }

  // reason === 'unsupported'
  const pi = diag?.primary_issue
  if (pi && (pi.code === 'non_linux' || pi.code === 'proc_stat_unreadable' || pi.code === 'proc_environ_unreadable')) {
    return {
      hostId: host.id,
      hostName: host.name,
      textKind: 'issue',
      code: pi.code,
      params: pi.params,
    }
  }
  if (persistence === 'none') {
    return {
      hostId: host.id,
      hostName: host.name,
      textKind: 'issue',
      code: 'plain_session',
    }
  }
  if (pi) {
    return {
      hostId: host.id,
      hostName: host.name,
      textKind: 'issue',
      code: pi.code,
      params: pi.params,
    }
  }
  return { hostId: host.id, hostName: host.name }
}
