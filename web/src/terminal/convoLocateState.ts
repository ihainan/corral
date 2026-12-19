import type { I18nKey } from '../i18n'

export interface ConvoNoneAgent {
  program?: string
  status?: string
  other?: string
}

export function isActiveHerdrStatus(status?: string): boolean {
  return status === 'working' || status === 'blocked' || status === 'done'
}

export function isAgyProgram(program?: string): boolean {
  return !!program && /^(?:agy|antigravity)(?:[-_]|$)/i.test(program.trim())
}

/**
 * Picks the empty-state copy key when conversation status is 'none'.
 * Only shows the "Claude Code is starting / trust folder" prompt when the
 * server reports 'no_agent' and herdr does not report an already-active status.
 */
export function convoNoneCopy(
  reason: string | undefined,
  agent?: ConvoNoneAgent | null,
  bindAgent?: string,
): { key: I18nKey; params?: Record<string, string> } {
  const isPi = bindAgent === 'pi' || (!!agent?.program && /^pi(?:[-_]|$)/i.test(agent.program.trim()))
  if (reason === 'not_told') return { key: isPi ? 'convo.piAmbiguous' : 'convo.notTold' }
  if (reason === 'no_log') return { key: isPi ? 'convo.piNoLog' : 'convo.noLog' }
  if (reason === 'unsupported') return { key: 'convo.unsupported' }
  if (reason === 'no_reader') return { key: 'convo.noReader' }
  if (reason === 'no_sqlite3') return { key: 'convo.noSqlite3' }
  if (reason === 'locating') return { key: 'convo.locating' }
  if (reason === 'not_found') return { key: 'convo.notFound' }
  if (agent?.other) return { key: 'convo.otherAgent', params: { agent: agent.other } }
  if (reason === 'no_agent' && agent?.program === 'claude') {
    if (isActiveHerdrStatus(agent.status)) return { key: 'convo.locating' }
    return { key: 'convo.claudeStarting' }
  }
  if (reason === 'no_agent' && (isAgyProgram(agent?.program) || isAgyProgram(bindAgent))) {
    return { key: 'convo.locating' }
  }
  return { key: 'convo.noAgent' }
}

/**
 * Picks the short title key for each convoNoneCopy() empty/status state.
 */
export function convoNoneTitleKey(copyKey: I18nKey): I18nKey {
  switch (copyKey) {
    case 'convo.noLog':
    case 'convo.piNoLog':
    case 'convo.readOnlyNoLog':
      return 'convo.state.newTitle'
    case 'convo.locating':
      return 'convo.state.locatingTitle'
    case 'convo.claudeStarting':
      return 'convo.state.claudeStartingTitle'
    case 'convo.notFound':
      return 'convo.state.notFoundTitle'
    case 'convo.notTold':
    case 'convo.piAmbiguous':
      return 'convo.state.ambiguousTitle'
    case 'convo.unsupported':
    case 'convo.noReader':
    case 'convo.noSqlite3':
      return 'convo.state.unavailableTitle'
    case 'convo.otherAgent':
      return 'convo.state.otherAgentTitle'
    default:
      return 'convo.state.noAgentTitle'
  }
}

/**
 * Picks the empty-state title and body copy when conversation status is 'ready'
 * with zero entries. Read-only agents (such as pi) must never prompt the user
 * to type in a non-existent composer below.
 */
export function convoReadyEmptyCopy(
  agent?: ConvoNoneAgent | null,
  bindAgent?: string,
  readOnly?: boolean,
): { titleKey: I18nKey; bodyKey: I18nKey } {
  const isPi = bindAgent === 'pi' || (!!agent?.program && /^pi(?:[-_]|$)/i.test(agent.program.trim()))
  if (isPi) return { titleKey: 'convo.state.newTitle', bodyKey: 'convo.piNoLog' }
  if (readOnly) return { titleKey: 'convo.state.newTitle', bodyKey: 'convo.readOnlyNoLog' }
  return { titleKey: 'convo.state.newTitle', bodyKey: 'convo.noLog' }
}

/**
 * Picks the composer blocked-hint copy key when the conversation is not bound yet.
 */
export function composerUnboundCopyKey(
  status: string,
  reason: string | undefined,
  agent?: Pick<ConvoNoneAgent, 'program' | 'status'> | null,
): I18nKey {
  if (status === 'loading') return 'agents.loadingSend'
  if (status === 'none' && reason === 'locating') return 'agents.locatingSend'
  if (status === 'none' && reason === 'not_found') return 'agents.notFoundSend'
  if (status === 'none' && reason === 'no_agent') {
    if (agent?.program === 'claude') {
      return isActiveHerdrStatus(agent.status) ? 'agents.locatingSend' : 'agents.claudeStartingSend'
    }
    if (isAgyProgram(agent?.program)) {
      return 'agents.locatingSend'
    }
    return 'agents.noAgentSend'
  }
  return 'agents.cannotSend'
}

/**
 * Picks the next poll delay when conversation returns available=false.
 * When reason is 'locating', keep retrying on the regular poll cadence even on
 * push-covered hosts (corrald cannot push log changes for an unlocated pane).
 */
export function convoNonePollDelay(
  reason: string | undefined,
  covered: boolean,
  pollMs: number,
  coveredMs: number,
): number {
  if (reason === 'locating') return pollMs
  return covered ? coveredMs : pollMs
}

/**
 * When a startup/trust/reply card (`ask`) is already rendered for an unbound
 * agent that has no session file yet, hide the contradictory empty-state box
 * (e.g. "Could not find the Claude Code process for this session").
 */
export function shouldHideConvoNoneForAsk(
  reason: string | undefined,
  hasAsk: boolean,
  pendingCount = 0,
): boolean {
  if (!hasAsk) return false
  if (reason === 'not_found' || reason === 'locating' || reason === 'no_agent') return true
  if (reason === 'no_log' && pendingCount === 0) return true
  return false
}
