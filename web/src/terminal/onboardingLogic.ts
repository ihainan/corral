// Pure first-run onboarding checklist, host readiness verdict, and Agents
// empty-state decision logic (D04 & Getting Started checklist).
// Kept free of React and DOM imports so Node unit tests can import it directly.

import type { DiagStatus, Host, HostReadinessItem, SessionInfo } from '../api'

export type OnboardingStepId = 'add_host' | 'readiness' | 'open_session' | 'start_agent' | 'enable_push'
export type OnboardingStepState = 'done' | 'current' | 'pending'

export type HostAgentAnswerKind = 'ready' | 'partial' | 'unchecked' | 'needs_mux' | 'no_agent_cli' | 'unsupported'

export interface HostAgentAnswer {
  kind: HostAgentAnswerKind
  reasonCode?: string
  params?: Record<string, string>
  canInstallHerdr: boolean
}

export type OnboardingHostLike = Pick<
  Host,
  'id' | 'name' | 'auth' | 'capabilities' | 'diagnostics' | 'corrald_running'
>

export type OnboardingSessionLike = Pick<SessionInfo, 'id' | 'host_id' | 'persistence' | 'state' | 'meta'> & {
  no_mux?: boolean
}

function findReadiness(
  host: OnboardingHostLike | null | undefined,
  id: string,
): HostReadinessItem | undefined {
  return host?.diagnostics?.readiness?.find((r) => r.id === id)
}

function isHostHerdrUsable(host: OnboardingHostLike): boolean {
  const caps = host.capabilities
  if (!caps || caps.herdr !== 'installed') return false
  if (caps.herdr_version) return true
  return !caps.os && !caps.proc_stat
}

function isHostTmuxUsable(host: OnboardingHostLike): boolean {
  const caps = host.capabilities
  if (!caps || caps.tmux !== 'installed') return false
  const ver = caps.tmux_version
  if (!ver) return true
  const m = /(\d+)\.(\d+)/.exec(ver)
  if (!m) return true
  const maj = Number(m[1])
  const min = Number(m[2])
  return maj > 3 || (maj === 3 && min >= 0)
}

function isNonLinux(os?: string): boolean {
  const s = (os ?? '').trim().toLowerCase()
  return s !== '' && !s.includes('linux')
}

// Directly answers "Can this server run coding agents?" from the host's
// canonical 6-item readiness model (falling back to capabilities when a
// fixture omits diagnostics.readiness).
export function evaluateHostAgentAnswer(
  host: OnboardingHostLike | null | undefined,
  opts: { gatewayHerdrAvailable?: boolean } = {},
): HostAgentAnswer {
  if (!host) {
    return { kind: 'unchecked', canInstallHerdr: false }
  }
  const persist = findReadiness(host, 'persistence')
  const agent = findReadiness(host, 'agent_detect')
  const convo = findReadiness(host, 'convo_read')
  const gwHerdr = opts.gatewayHerdrAvailable !== false

  if (persist && agent) {
    const canInstallHerdr =
      gwHerdr &&
      (persist.next_action === 'install_herdr' ||
        persist.next_action === 'reinstall_herdr' ||
        agent.next_action === 'install_herdr')

    if (agent.status === 'unknown' || persist.status === 'unknown') {
      return {
        kind: 'unchecked',
        reasonCode: agent.reason_code || persist.reason_code,
        params: agent.params ?? persist.params,
        canInstallHerdr: false,
      }
    }
    if (agent.reason_code === 'non_linux' || agent.reason_code === 'proc_stat_unreadable') {
      return {
        kind: 'unsupported',
        reasonCode: agent.reason_code,
        params: agent.params,
        canInstallHerdr: false,
      }
    }
    if (persist.status === 'unavailable' || agent.reason_code === 'agents_no_mux') {
      return {
        kind: 'needs_mux',
        reasonCode: persist.reason_code || agent.reason_code,
        params: persist.params ?? agent.params,
        canInstallHerdr,
      }
    }
    if (agent.status === 'unavailable' && agent.reason_code === 'agents_none_installed') {
      return {
        kind: 'no_agent_cli',
        reasonCode: agent.reason_code,
        params: agent.params,
        canInstallHerdr: false,
      }
    }
    if (agent.status === 'unavailable') {
      return {
        kind: 'unsupported',
        reasonCode: agent.reason_code,
        params: agent.params,
        canInstallHerdr: false,
      }
    }
    if (
      agent.status === 'partial' ||
      convo?.status === 'unavailable' ||
      convo?.status === 'partial'
    ) {
      const code =
        agent.status === 'partial'
          ? agent.reason_code
          : convo?.reason_code
      return {
        kind: 'partial',
        reasonCode: code,
        params: agent.status === 'partial' ? agent.params : convo?.params,
        canInstallHerdr,
      }
    }
    return {
      kind: 'ready',
      reasonCode: persist.reason_code,
      params: persist.params,
      canInstallHerdr: false,
    }
  }

  // Fallback when diagnostics.readiness is not populated.
  const caps = host.capabilities
  if (!caps || (!caps.checked_at && !caps.os && !caps.tmux && !caps.herdr)) {
    return { kind: 'unchecked', canInstallHerdr: false }
  }
  if (isNonLinux(caps.os)) {
    return { kind: 'unsupported', reasonCode: 'non_linux', params: caps.os ? { os: caps.os } : undefined, canInstallHerdr: false }
  }
  if (caps.proc_stat === 'missing' || caps.proc_stat === 'unreadable') {
    return { kind: 'unsupported', reasonCode: 'proc_stat_unreadable', canInstallHerdr: false }
  }
  const hasMux = isHostHerdrUsable(host) || isHostTmuxUsable(host)
  if (!hasMux) {
    if (caps.herdr === 'missing' || caps.herdr === 'broken' || caps.tmux === 'missing') {
      return {
        kind: 'needs_mux',
        reasonCode: caps.herdr === 'broken' ? 'herdr_broken' : 'agents_no_mux',
        canInstallHerdr: gwHerdr && !isNonLinux(caps.os),
      }
    }
    return { kind: 'unchecked', canInstallHerdr: false }
  }
  if (caps.agents) {
    const vals = Object.values(caps.agents)
    const known = vals.some((v) => v === 'installed' || v === 'missing')
    const anyInstalled = vals.some((v) => v === 'installed')
    if (known && !anyInstalled) {
      return { kind: 'no_agent_cli', reasonCode: 'agents_none_installed', canInstallHerdr: false }
    }
  }
  return { kind: 'ready', canInstallHerdr: false }
}

export function readinessTitleKey(id: string): string {
  return `readiness.item.${id}`
}

export function readinessBadgeTone(status: DiagStatus | string, id?: string): '' | 'is-ok' | 'is-warn' | 'is-danger' {
  if (status === 'available') return 'is-ok'
  if (status === 'partial') return 'is-warn'
  if (status === 'unavailable') return id === 'live_updates' ? '' : 'is-danger'
  return ''
}

export interface OnboardingStep {
  id: OnboardingStepId
  state: OnboardingStepState
  optional?: boolean
}

export interface OnboardingNextAction {
  kind:
    | 'add_host'
    | 'open_readiness'
    | 'install_herdr'
    | 'open_session'
    | 'start_agent'
    | 'enable_push'
    | 'none'
  hostId?: number
  hostName?: string
  sessionKind?: 'herdr' | 'tmux' | 'picker'
  answerKind?: HostAgentAnswerKind
}

export interface OnboardingChecklistModel {
  visible: boolean
  steps: OnboardingStep[]
  completedCoreCount: number
  totalCoreCount: 4
  coreDone: boolean
  currentStepId: OnboardingStepId | null
  nextAction: OnboardingNextAction
  // Target host relevant to the current step (when hosts exist).
  focusHostId?: number
  focusHostName?: string
  focusAnswer?: HostAgentAnswer
}

export interface OnboardingPushInfo {
  enabled?: boolean
  devices?: readonly unknown[] | null
  webhook_configured?: boolean
}

// Push onboarding step is complete when a webhook is configured, or when the
// gateway has Web Push enabled and either this browser or another device has an
// active subscription. When Web Push is disabled on the gateway (enabled=false),
// browser subscriptions or leftover device records do not count.
export function isOnboardingPushDone(
  browserState: string,
  info: OnboardingPushInfo | null | undefined,
): boolean {
  if (!info) return false
  if (info.webhook_configured) return true
  if (info.enabled !== true) return false
  return browserState === 'on' || (info.devices?.length ?? 0) > 0
}

export function sessionListHasAgents(sessions: readonly OnboardingSessionLike[] | null | undefined): boolean {
  if (!sessions?.length) return false
  for (const s of sessions) {
    if (s.state && s.state !== 'running' && s.state !== 'reconnecting') continue
    if (s.meta?.t === 'herdr' || s.meta?.t === 'tmux') {
      if (s.meta.workspaces?.some((w) => (w.agents?.length ?? 0) > 0)) return true
    }
  }
  return false
}

export function computeOnboardingChecklist(opts: {
  hosts: readonly OnboardingHostLike[] | null
  sessions: readonly OnboardingSessionLike[] | null
  hasAgents?: boolean
  pushEnabled: boolean
  dismissed: boolean
  prefsReady?: boolean
  forceShow?: boolean
  gatewayHerdrAvailable?: boolean
}): OnboardingChecklistModel {
  const {
    hosts,
    sessions,
    pushEnabled,
    dismissed,
    prefsReady = true,
    forceShow = false,
    gatewayHerdrAvailable = true,
  } = opts
  const activeSessions = (sessions ?? []).filter((s) => !s.state || s.state === 'running' || s.state === 'reconnecting')
  const hasMuxSession = activeSessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux')
  const hasAgents = opts.hasAgents ?? sessionListHasAgents(activeSessions)

  if (hosts === null) {
    return {
      visible: false,
      steps: [
        { id: 'add_host', state: 'pending' },
        { id: 'readiness', state: 'pending' },
        { id: 'open_session', state: 'pending' },
        { id: 'start_agent', state: 'pending' },
        { id: 'enable_push', state: pushEnabled ? 'done' : 'pending', optional: true },
      ],
      completedCoreCount: 0,
      totalCoreCount: 4,
      coreDone: false,
      currentStepId: null,
      nextAction: { kind: 'none' },
    }
  }

  const hasHost = hosts.length > 0
  const evaluated = hosts.map((h) => ({
    host: h,
    answer: evaluateHostAgentAnswer(h, { gatewayHerdrAvailable }),
  }))
  const readyEntries = evaluated.filter((e) => e.answer.kind === 'ready' || e.answer.kind === 'partial')
  const readinessDone = hasHost && readyEntries.length > 0
  const sessionDone = hasHost && (hasMuxSession || hasAgents)
  const agentDone = hasHost && hasAgents
  const coreDone = hasHost && readinessDone && sessionDone && agentDone

  let currentStepId: OnboardingStepId | null = null
  if (!hasHost) currentStepId = 'add_host'
  else if (!readinessDone) currentStepId = 'readiness'
  else if (!sessionDone) currentStepId = 'open_session'
  else if (!agentDone) currentStepId = 'start_agent'

  const stepState = (id: OnboardingStepId, done: boolean): OnboardingStepState => {
    if (done) return 'done'
    if (currentStepId === id) return 'current'
    return 'pending'
  }

  const steps: OnboardingStep[] = [
    { id: 'add_host', state: stepState('add_host', hasHost) },
    { id: 'readiness', state: stepState('readiness', readinessDone) },
    { id: 'open_session', state: stepState('open_session', sessionDone) },
    { id: 'start_agent', state: stepState('start_agent', agentDone) },
    { id: 'enable_push', state: pushEnabled ? 'done' : 'pending', optional: true },
  ]

  const completedCoreCount = [hasHost, readinessDone, sessionDone, agentDone].filter(Boolean).length

  let nextAction: OnboardingNextAction = { kind: 'none' }
  let focusHostId: number | undefined
  let focusHostName: string | undefined
  let focusAnswer: HostAgentAnswer | undefined

  if (currentStepId === 'add_host') {
    nextAction = { kind: 'add_host' }
  } else if (currentStepId === 'readiness') {
    // Prefer a host that can be fixed directly (needs_mux / no_agent_cli / unchecked) over unsupported.
    const picked =
      evaluated.find((e) => e.answer.kind === 'needs_mux') ??
      evaluated.find((e) => e.answer.kind === 'no_agent_cli') ??
      evaluated.find((e) => e.answer.kind === 'unchecked') ??
      evaluated[0]
    if (picked) {
      focusHostId = picked.host.id
      focusHostName = picked.host.name
      focusAnswer = picked.answer
      nextAction =
        picked.answer.kind === 'needs_mux' && picked.answer.canInstallHerdr
          ? {
              kind: 'install_herdr',
              hostId: picked.host.id,
              hostName: picked.host.name,
              answerKind: picked.answer.kind,
            }
          : {
              kind: 'open_readiness',
              hostId: picked.host.id,
              hostName: picked.host.name,
              answerKind: picked.answer.kind,
            }
    }
  } else if (currentStepId === 'open_session') {
    // Prefer a host that already has herdr or tmux ready; never force tmux users onto herdr.
    const picked =
      readyEntries.find((e) => isHostHerdrUsable(e.host)) ??
      readyEntries.find((e) => isHostTmuxUsable(e.host)) ??
      readyEntries[0] ??
      evaluated[0]
    if (picked) {
      focusHostId = picked.host.id
      focusHostName = picked.host.name
      focusAnswer = picked.answer
      const sessionKind: 'herdr' | 'tmux' | 'picker' = isHostHerdrUsable(picked.host)
        ? 'herdr'
        : isHostTmuxUsable(picked.host)
          ? 'tmux'
          : 'picker'
      nextAction = {
        kind: 'open_session',
        hostId: picked.host.id,
        hostName: picked.host.name,
        sessionKind,
      }
    }
  } else if (currentStepId === 'start_agent') {
    nextAction = { kind: 'start_agent' }
  } else if (!pushEnabled) {
    nextAction = { kind: 'enable_push' }
  }

  const visible = forceShow || (prefsReady && !dismissed && (!hasHost || !coreDone))

  return {
    visible,
    steps,
    completedCoreCount,
    totalCoreCount: 4,
    coreDone,
    currentStepId,
    nextAction,
    focusHostId,
    focusHostName,
    focusAnswer,
  }
}

export type AgentsEmptyNextStep =
  | 'add_host'
  | 'start_agent'
  | 'reopen_mux'
  | 'open_herdr'
  | 'open_tmux'
  | 'install_herdr'
  | 'open_readiness'
  | 'to_hosts'

export interface AgentsEmptyPlan {
  step: AgentsEmptyNextStep
  messageKey:
    | 'agents.noHosts'
    | 'agents.chatNone'
    | 'agents.noneNeedsReadiness'
    | 'agents.noneNeedsMux'
    | 'agents.noneTmuxReady'
    | 'agents.noneNoAgentCli'
    | 'agents.plainOnly'
    | 'agents.noneInMux'
  hostId?: number
  hostName?: string
}

// Single source of truth for the Agents page empty state: aligns with the
// Getting Started checklist and host readiness data so zero-host users are
// guided straight to "Add your first server" (D04) and tmux-ready users are
// never pushed to install herdr.
export function resolveAgentsEmptyPlan(opts: {
  hosts: readonly OnboardingHostLike[] | null
  sessions: readonly OnboardingSessionLike[]
  gatewayHerdrAvailable?: boolean
}): AgentsEmptyPlan {
  const { hosts, sessions, gatewayHerdrAvailable = true } = opts
  const hasMux = sessions.some((s) => s.persistence === 'herdr' || s.persistence === 'tmux')
  if (hasMux) {
    return { step: 'start_agent', messageKey: 'agents.noneInMux' }
  }
  if (sessions.length > 0) {
    // Only plain terminal sessions are open.
    return { step: 'reopen_mux', messageKey: 'agents.plainOnly' }
  }
  // Zero open sessions.
  if (hosts === null) {
    return { step: 'to_hosts', messageKey: 'agents.chatNone' }
  }
  if (hosts.length === 0) {
    return { step: 'add_host', messageKey: 'agents.noHosts' }
  }
  const evaluated = hosts.map((h) => ({
    host: h,
    answer: evaluateHostAgentAnswer(h, { gatewayHerdrAvailable }),
  }))
  const herdrReady = evaluated.find((e) => isHostHerdrUsable(e.host) && (e.answer.kind === 'ready' || e.answer.kind === 'partial'))
  if (herdrReady) {
    return { step: 'open_herdr', messageKey: 'agents.chatNone', hostId: herdrReady.host.id, hostName: herdrReady.host.name }
  }
  // Even if herdr host has no agent CLI yet or unknown, if herdr is installed keep existing C01 open-herdr path.
  const anyHerdr = evaluated.find((e) => isHostHerdrUsable(e.host))
  if (anyHerdr) {
    return { step: 'open_herdr', messageKey: 'agents.chatNone', hostId: anyHerdr.host.id, hostName: anyHerdr.host.name }
  }
  // Existing tmux host: do NOT push herdr install; offer opening a persistent session directly.
  const tmuxReady = evaluated.find((e) => isHostTmuxUsable(e.host) && (e.answer.kind === 'ready' || e.answer.kind === 'partial'))
  if (tmuxReady) {
    return { step: 'open_tmux', messageKey: 'agents.noneTmuxReady', hostId: tmuxReady.host.id, hostName: tmuxReady.host.name }
  }
  const needsMux = evaluated.find((e) => e.answer.kind === 'needs_mux')
  if (needsMux) {
    if (needsMux.answer.canInstallHerdr) {
      return { step: 'install_herdr', messageKey: 'agents.noneNeedsMux', hostId: needsMux.host.id, hostName: needsMux.host.name }
    }
    return { step: 'open_readiness', messageKey: 'agents.noneNeedsMux', hostId: needsMux.host.id, hostName: needsMux.host.name }
  }
  const noCli = evaluated.find((e) => e.answer.kind === 'no_agent_cli')
  if (noCli) {
    return { step: 'open_readiness', messageKey: 'agents.noneNoAgentCli', hostId: noCli.host.id, hostName: noCli.host.name }
  }
  const unchecked = evaluated.find((e) => e.answer.kind === 'unchecked')
  if (unchecked) {
    return { step: 'open_readiness', messageKey: 'agents.noneNeedsReadiness', hostId: unchecked.host.id, hostName: unchecked.host.name }
  }
  return { step: 'to_hosts', messageKey: 'agents.chatNone' }
}

export type ColdStartHostLike = OnboardingHostLike & {
  access_state?: Host['access_state']
  credential_id?: Host['credential_id']
  credential_unreadable?: Host['credential_unreadable']
  host_key_trusted?: Host['host_key_trusted']
}

export type WorkbenchColdStartState =
  | { kind: 'loading' }
  | { kind: 'no_hosts' }
  | { kind: 'needs_host_repair'; hosts: ColdStartHostLike[] }
  | { kind: 'ready_for_draft'; hostId: number; hostName: string; mux: 'herdr' | 'tmux' }
  | { kind: 'needs_mux_install'; hostId: number; hostName: string; canInstallHerdr: boolean }
  | { kind: 'ready_other' }

function isHostCredentialReady(h: ColdStartHostLike): boolean {
  if (h.access_state) return h.access_state === 'ready'
  if (h.auth === 'ask') return false
  if (h.credential_unreadable) return false
  if (h.host_key_trusted === false) return false
  return true
}

// Classifies the Agents Workbench empty state for seamless zero-hook cold start:
// - 0 hosts -> inline SSH connection card ('no_hosts')
// - hosts exist, none ready -> inline repair card ('needs_host_repair')
// - ready host with herdr OR usable tmux (>= 3.0) -> 'ready_for_draft' (NEVER nags herdr install!)
// - ready host with neither herdr nor usable tmux (and agent CLI installed) -> 'needs_mux_install'
export function classifyWorkbenchColdStart(opts: {
  hosts: readonly ColdStartHostLike[] | null
  gatewayHerdrAvailable?: boolean
}): WorkbenchColdStartState {
  const { hosts, gatewayHerdrAvailable = true } = opts
  if (hosts === null) return { kind: 'loading' }
  if (hosts.length === 0) return { kind: 'no_hosts' }
  const readyHosts = hosts.filter(isHostCredentialReady)
  if (readyHosts.length === 0) {
    return { kind: 'needs_host_repair', hosts: [...hosts] }
  }
  const herdrHost = readyHosts.find((h) => isHostHerdrUsable(h))
  if (herdrHost) {
    return { kind: 'ready_for_draft', hostId: herdrHost.id, hostName: herdrHost.name, mux: 'herdr' }
  }
  const tmuxHost = readyHosts.find((h) => isHostTmuxUsable(h))
  if (tmuxHost) {
    return { kind: 'ready_for_draft', hostId: tmuxHost.id, hostName: tmuxHost.name, mux: 'tmux' }
  }
  for (const h of readyHosts) {
    const ans = evaluateHostAgentAnswer(h, { gatewayHerdrAvailable })
    if (ans.kind === 'needs_mux') {
      return { kind: 'needs_mux_install', hostId: h.id, hostName: h.name, canInstallHerdr: ans.canInstallHerdr }
    }
  }
  return { kind: 'ready_other' }
}

export type ColdStartErrorField = 'address' | 'port' | 'username' | 'password' | 'credential_id' | ''

// Maps a backend HostCheck or ApiError `field` name to the matching visible
// field key on ColdStartHostCard so validation/network errors render directly
// under the offending input instead of falling down underneath the SSH key selector.
export function coldStartErrorField(
  field: string | undefined,
  auth: 'password' | 'key',
): ColdStartErrorField {
  switch (field) {
    case 'address':
    case 'port':
    case 'username':
      return field
    case 'password':
    case 'install_password':
      return auth === 'password' ? 'password' : ''
    case 'credential_id':
      return auth === 'key' ? 'credential_id' : ''
    default:
      return ''
  }
}
