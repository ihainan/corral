import type { DiagStatus, Host, HostDiagIssue, HostDiagItem, HostDiagnostics, SessionInfo } from '../api'

export interface DiagCounts {
  available: number
  partial: number
  unavailable: number
  unknown: number
  total: number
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

export function diagSummaryCounts(diag: HostDiagnostics | null | undefined): DiagCounts {
  const counts: DiagCounts = { available: 0, partial: 0, unavailable: 0, unknown: 0, total: 0 }
  if (!diag?.items?.length) return counts
  for (const item of diag.items) {
    counts.total++
    if (item.status === 'available') counts.available++
    else if (item.status === 'partial') counts.partial++
    else if (item.status === 'unavailable') counts.unavailable++
    else counts.unknown++
  }
  return counts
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
  if (!host || (reason !== 'unsupported' && reason !== 'no_reader')) return null
  const diag = host.diagnostics

  if (reason === 'no_reader') {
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
