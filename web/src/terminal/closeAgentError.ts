// Pure error classifier for ending an agent (POST /api/sessions/:id/herdr close_pane).
// Kept free of React/DOM imports so Node test scripts can verify every known
// failure category and its recovery hint directly.

export interface CloseAgentErrorLike {
  status?: number
  code?: string
  message?: string
}

export type CloseAgentErrorResult =
  | {
      kind: 'key'
      key:
        | 'herdr.busy'
        | 'agents.closeErr.sessionLost'
        | 'agents.closeErr.unreachable'
        | 'agents.closeErr.notFound'
        | 'agents.closeErr.paneGone'
        | 'agents.closeErr.herdrError'
        | 'agents.closeErr.failed'
        | 'error.pane_gone'
        | 'error.network'
        | 'error.internal'
      shouldRefresh: boolean
    }
  | {
      kind: 'api_error'
      shouldRefresh: boolean
    }

const PANE_GONE_RE = /not\s+found|no\s+such|does\s+not\s+exist|unknown\s+pane|already\s+closed/i

export function classifyCloseAgentError(
  err: CloseAgentErrorLike | null | undefined,
  hasErrorKey?: (code: string) => boolean,
): CloseAgentErrorResult {
  if (!err || typeof err !== 'object') {
    return { kind: 'key', key: 'agents.closeErr.failed', shouldRefresh: false }
  }
  const code = typeof err.code === 'string' ? err.code : ''
  const status = typeof err.status === 'number' ? err.status : -1
  const message = typeof err.message === 'string' ? err.message : ''

  if (code === 'herdr_busy' || code === 'busy') {
    return { kind: 'key', key: 'herdr.busy', shouldRefresh: false }
  }
  if (code === 'herdr_unavailable') {
    return status === 409
      ? { kind: 'key', key: 'agents.closeErr.sessionLost', shouldRefresh: true }
      : { kind: 'key', key: 'agents.closeErr.unreachable', shouldRefresh: false }
  }
  if (code === 'not_found' || status === 404) {
    return { kind: 'key', key: 'agents.closeErr.notFound', shouldRefresh: true }
  }
  if (code === 'pane_gone') {
    return { kind: 'key', key: 'error.pane_gone', shouldRefresh: true }
  }
  if (code === 'herdr_error') {
    return PANE_GONE_RE.test(message)
      ? { kind: 'key', key: 'agents.closeErr.paneGone', shouldRefresh: true }
      : { kind: 'key', key: 'agents.closeErr.herdrError', shouldRefresh: false }
  }
  if (code === 'network' || code === 'timeout' || code === 'aborted' || status === 0) {
    return { kind: 'key', key: 'error.network', shouldRefresh: false }
  }
  if (code === 'unauthorized' || code === 'forbidden' || status === 401 || status === 403) {
    return { kind: 'api_error', shouldRefresh: false }
  }
  if (code && hasErrorKey?.(code)) {
    return { kind: 'api_error', shouldRefresh: false }
  }
  if (status >= 500) {
    return { kind: 'key', key: 'error.internal', shouldRefresh: false }
  }
  return { kind: 'key', key: 'agents.closeErr.failed', shouldRefresh: false }
}
