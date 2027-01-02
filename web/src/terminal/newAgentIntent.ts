import type { StartableAgentKind } from './newAgentPolicy'

// Lightweight new-agent intent bus kept out of newAgent.tsx so entry modules
// (app.tsx, palette.tsx, Conversation.tsx, HostProjectTree.tsx, AgentsChat.tsx)
// never statically pull the full NewAgentDialog / NewAgentDraftPane chunk into
// the main bundle.
export const NEW_AGENT = 'corral:new-agent'

export type NewAgentAsk = {
  hostId?: number
  hostName?: string
  sessionId?: string
  terminalSessionId?: string
  dir?: string
  kind?: StartableAgentKind
  lockHost?: boolean
  skipCurrentDir?: boolean
  initialTab?: 'new' | 'resume'
  initialResumeQuery?: string
  initialDraft?: string
  agyTransport?: 'terminal' | 'acp'
}

export interface NewSubagentParent {
  sessionId: string
  pane: string
  title: string
  dir: string
  ws?: string
}

let newAgentAsked: NewAgentAsk | null = null

export function askNewAgent(opts?: NewAgentAsk) {
  newAgentAsked = opts ? { ...opts } : {}
  window.dispatchEvent(new Event(NEW_AGENT))
}

export function takeNewAgentAsk(): NewAgentAsk | null {
  const v = newAgentAsked
  newAgentAsked = null
  return v
}

export function hasPendingNewAgentAsk(): boolean {
  return newAgentAsked !== null
}

export function clearNewAgentAsk() {
  newAgentAsked = null
}
