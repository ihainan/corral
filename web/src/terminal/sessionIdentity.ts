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
 * Resolves the session ID and Claude Code SendMessage name to display in agent
 * details.
 * - Filters out empty or placeholder all-zero session IDs.
 * - Shows `sessionName` ONLY for Claude Code (`agent === 'claude'`) when a
 *   non-empty name was read from `~/.claude/sessions/<pid>.json`; omitted for
 *   all other agents and when absent.
 */
export function resolveCardSessionIdentity(input: SessionIdentityInput): SessionIdentityView {
  const rawId = (input.sessionId ?? '').trim()
  const sessionId = rawId && rawId !== UNKNOWN_SESSION_ID ? rawId : undefined
  const rawName = (input.sessionName ?? '').trim()
  const sessionName = input.agent === 'claude' && rawName ? rawName : undefined
  return { sessionId, sessionName }
}
