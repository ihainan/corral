// Pure helper for displaying agent session identity (session ID + Claude Code
// SendMessage session name) in agent details (SessionCard / Dock Info).

export const UNKNOWN_SESSION_ID = '00000000-0000-0000-0000-000000000000'

export interface SessionIdentityInput {
  sessionId?: string
  agent?: string
  sessionName?: string
}

export interface SessionIdentityView {
  sessionId?: string
  sessionName?: string
}

/**
 * Resolves the session ID and custom session name to display in agent details.
 * - Filters out empty or placeholder all-zero session IDs.
 * - Shows `sessionName` for Claude Code (`agent === 'claude'`) and Antigravity
 *   (`agent === 'agy'`) when a non-empty name is present; omitted for other
 *   agents and when absent.
 */
export function resolveCardSessionIdentity(input: SessionIdentityInput): SessionIdentityView {
  const rawId = (input.sessionId ?? '').trim()
  const sessionId = rawId && rawId !== UNKNOWN_SESSION_ID ? rawId : undefined
  const rawName = (input.sessionName ?? '').trim()
  const sessionName = (input.agent === 'claude' || input.agent === 'agy') && rawName ? rawName : undefined
  return { sessionId, sessionName }
}
