// Pure, DOM-independent push event client & polling policy helpers for the
// browser <-> gateway /api/events/ws hint channel. Kept free of browser/React
// globals so Node test scripts can exercise every state transition directly.

export interface PushInPageAlertMsg {
  t: 'inpage_alert'
  title: string
  title_zh?: string
  body?: string
  body_zh?: string
  task?: string
  task_zh?: string
  host?: string
  agent?: string
  agent_zh?: string
  parent?: string
  parent_zh?: string
  detail?: string
  detail_zh?: string
  at?: number
  url?: string
  targets?: string[]
  tag?: string
  seq?: number
  quiet?: boolean
  kind?: string
  replace?: boolean
}

export type PushInPageAlert = Omit<PushInPageAlertMsg, 't'>

export interface PushSessionStateMsg {
  t: 'session_state'
  session: string
  host: number
  state: 'running' | 'reconnecting' | 'exited' | 'lost' | 'closed'
  attempt?: number
  next_retry_at?: number
  reason?: string
  reason_code?: string
}

export interface PushApprovalReceipt {
  id: number
  session_id: string
  owner_id?: number
  host_id?: number
  pane?: string
  agent_session?: string
  instance_id?: string
  tool_name?: string
  command?: string
  choice_key?: string
  choice_label: string
  user_id?: number
  username: string
  created_at: number
  evidence_source?: string
  verdict?: string
  actor_source?: string
  receipt_version?: number
}

export interface PushApprovalReceiptMsg {
  t: 'approval_receipt'
  receipt: PushApprovalReceipt
}

export interface PushHostAgentsDeltaMsg {
  t: 'host_agents_delta'
  host: number
  upserts: Record<string, unknown>[]
  removed: string[]
  shell_count: number
}

export interface PushInboxStateChangedMsg {
  t: 'inbox_state_changed'
  reason?: string
  host?: number
  pane?: string
}

export type PushServerMsg =
  | { t: 'convo'; session: string; pane: string }
  | { t: 'agents'; host: number }
  | { t: 'cover'; hosts: number[]; version?: string }
  | { t: 'alert_dismiss'; tag: string; seq?: number }
  | PushInPageAlertMsg
  | PushSessionStateMsg
  | PushApprovalReceiptMsg
  | PushHostAgentsDeltaMsg
  | PushInboxStateChangedMsg
  | { t: 'pong' }

export type ConvoRequestSource = 'push' | 'poll' | 'other'

export const PUSH_RECONNECT_BACKOFFS = [1000, 2000, 5000, 10000, 30000] as const

export const CONVO_POLL_DEFAULT = 2000
export const CONVO_POLL_ACTIVE = 1000
export const CONVO_POLL_COVERED = 10000
export const CONVO_POLL_RETRY = 5000
export const CONVO_POLL_MORE = 300

export const AGENTS_VISIBLE_DEFAULT = 15000
export const AGENTS_HIDDEN_DEFAULT = 30000
export const AGENTS_IDLE_UNCOVERED_POLL = 10000
export const AGENTS_COVERED_POLL = 60000
export const AGENTS_COALESCE_MS = 300
export const AGENTS_COVER_GAIN_THROTTLE_MS = 2500

export const PUSH_PING_EVERY = 30000
export const PUSH_PONG_TIMEOUT = 10000
export const PUSH_FOCUS_IDLE_MS = 5 * 60 * 1000

export function nextReconnectDelay(attempt: number): number {
  const idx = Math.max(0, Math.min(attempt, PUSH_RECONNECT_BACKOFFS.length - 1))
  return PUSH_RECONNECT_BACKOFFS[idx]
}

export function parsePushMessage(raw: string): PushServerMsg | null {
  try {
    const v = JSON.parse(raw) as Record<string, unknown>
    if (!v || typeof v !== 'object' || typeof v.t !== 'string') return null
    switch (v.t) {
      case 'convo':
        if (typeof v.session === 'string' && typeof v.pane === 'string') {
          return { t: 'convo', session: v.session, pane: v.pane }
        }
        return null
      case 'agents':
        if (typeof v.host === 'number' && Number.isFinite(v.host) && v.host > 0) {
          return { t: 'agents', host: v.host }
        }
        return null
      case 'cover':
        if (Array.isArray(v.hosts)) {
          const hosts = v.hosts
            .filter((x): x is number => typeof x === 'number' && Number.isFinite(x) && x > 0)
            .sort((a, b) => a - b)
          const version = typeof v.version === 'string' ? v.version.trim() : ''
          return version ? { t: 'cover', hosts, version } : { t: 'cover', hosts }
        }
        return null
      case 'alert_dismiss':
        if (typeof v.tag === 'string' && v.tag) {
          const seq = typeof v.seq === 'number' && Number.isFinite(v.seq) ? v.seq : undefined
          return seq !== undefined ? { t: 'alert_dismiss', tag: v.tag, seq } : { t: 'alert_dismiss', tag: v.tag }
        }
        return null
      case 'inpage_alert': {
        const title = typeof v.title === 'string' ? v.title : ''
        const titleZh = typeof v.title_zh === 'string' ? v.title_zh : undefined
        const tag = typeof v.tag === 'string' ? v.tag : undefined
        const kind = typeof v.kind === 'string' ? v.kind : undefined
        if (!title && !titleZh && !tag) return null
        const msg: PushInPageAlertMsg = { t: 'inpage_alert', title }
        if (titleZh) msg.title_zh = titleZh
        if (typeof v.body === 'string' && v.body) msg.body = v.body
        if (typeof v.body_zh === 'string' && v.body_zh) msg.body_zh = v.body_zh
        if (typeof v.task === 'string' && v.task) msg.task = v.task
        if (typeof v.task_zh === 'string' && v.task_zh) msg.task_zh = v.task_zh
        if (typeof v.host === 'string' && v.host) msg.host = v.host
        if (typeof v.agent === 'string' && v.agent) msg.agent = v.agent
        if (typeof v.agent_zh === 'string' && v.agent_zh) msg.agent_zh = v.agent_zh
        if (typeof v.parent === 'string' && v.parent) msg.parent = v.parent
        if (typeof v.parent_zh === 'string' && v.parent_zh) msg.parent_zh = v.parent_zh
        if (typeof v.detail === 'string' && v.detail) msg.detail = v.detail
        if (typeof v.detail_zh === 'string' && v.detail_zh) msg.detail_zh = v.detail_zh
        if (typeof v.at === 'number' && Number.isFinite(v.at) && v.at > 0) msg.at = v.at
        if (typeof v.url === 'string' && v.url) msg.url = v.url
        if (Array.isArray(v.targets)) {
          const targets = v.targets.filter((x): x is string => typeof x === 'string' && x.length > 0)
          if (targets.length > 0) msg.targets = targets
        }
        if (tag) msg.tag = tag
        if (typeof v.seq === 'number' && Number.isFinite(v.seq)) msg.seq = v.seq
        if (typeof v.quiet === 'boolean') msg.quiet = v.quiet
        if (kind) msg.kind = kind
        if (typeof v.replace === 'boolean') msg.replace = v.replace
        return msg
      }
      case 'session_state': {
        const st = v.state
        if (
          typeof v.session === 'string' &&
          v.session &&
          typeof v.host === 'number' &&
          Number.isFinite(v.host) &&
          (st === 'running' || st === 'reconnecting' || st === 'exited' || st === 'lost' || st === 'closed')
        ) {
          const msg: PushSessionStateMsg = { t: 'session_state', session: v.session, host: v.host, state: st }
          if (typeof v.attempt === 'number' && Number.isFinite(v.attempt)) msg.attempt = v.attempt
          if (typeof v.next_retry_at === 'number' && Number.isFinite(v.next_retry_at)) msg.next_retry_at = v.next_retry_at
          if (typeof v.reason === 'string' && v.reason) msg.reason = v.reason
          if (typeof v.reason_code === 'string' && v.reason_code) msg.reason_code = v.reason_code
          return msg
        }
        return null
      }
      case 'approval_receipt': {
        const rec = v.receipt as Record<string, unknown> | undefined
        if (
          rec &&
          typeof rec === 'object' &&
          typeof rec.session_id === 'string' &&
          typeof rec.choice_label === 'string' &&
          rec.choice_label &&
          typeof rec.username === 'string' &&
          typeof rec.created_at === 'number' &&
          Number.isFinite(rec.created_at)
        ) {
          const receipt: PushApprovalReceipt = {
            id: typeof rec.id === 'number' && Number.isFinite(rec.id) ? rec.id : 0,
            session_id: rec.session_id,
            choice_label: rec.choice_label,
            username: rec.username,
            created_at: rec.created_at,
          }
          if (typeof rec.owner_id === 'number' && Number.isFinite(rec.owner_id)) receipt.owner_id = rec.owner_id
          if (typeof rec.host_id === 'number' && Number.isFinite(rec.host_id)) receipt.host_id = rec.host_id
          if (typeof rec.pane === 'string' && rec.pane) receipt.pane = rec.pane
          if (typeof rec.agent_session === 'string' && rec.agent_session) receipt.agent_session = rec.agent_session
          if (typeof rec.instance_id === 'string' && rec.instance_id) receipt.instance_id = rec.instance_id
          if (typeof rec.tool_name === 'string' && rec.tool_name) receipt.tool_name = rec.tool_name
          if (typeof rec.command === 'string' && rec.command) receipt.command = rec.command
          if (typeof rec.choice_key === 'string' && rec.choice_key) receipt.choice_key = rec.choice_key
          if (typeof rec.user_id === 'number' && Number.isFinite(rec.user_id)) receipt.user_id = rec.user_id
          if (typeof rec.evidence_source === 'string' && rec.evidence_source) receipt.evidence_source = rec.evidence_source
          if (typeof rec.verdict === 'string' && rec.verdict) receipt.verdict = rec.verdict
          if (typeof rec.actor_source === 'string' && rec.actor_source) receipt.actor_source = rec.actor_source
          if (typeof rec.receipt_version === 'number' && Number.isFinite(rec.receipt_version)) {
            receipt.receipt_version = rec.receipt_version
          }
          return { t: 'approval_receipt', receipt }
        }
        return null
      }
      case 'host_agents_delta': {
        if (typeof v.host === 'number' && Number.isFinite(v.host) && v.host > 0) {
          const upserts = Array.isArray(v.upserts)
            ? v.upserts.filter((x): x is Record<string, unknown> => !!x && typeof x === 'object' && typeof (x as Record<string, unknown>).id === 'string')
            : []
          const removed = Array.isArray(v.removed)
            ? v.removed.filter((x): x is string => typeof x === 'string' && x.length > 0)
            : []
          const shellCount = typeof v.shell_count === 'number' && Number.isFinite(v.shell_count) && v.shell_count >= 0 ? v.shell_count : 0
          return { t: 'host_agents_delta', host: v.host, upserts, removed, shell_count: shellCount }
        }
        return null
      }
      case 'inbox_state_changed': {
        const msg: PushInboxStateChangedMsg = { t: 'inbox_state_changed' }
        if (typeof v.reason === 'string' && v.reason) msg.reason = v.reason
        if (typeof v.host === 'number' && Number.isFinite(v.host) && v.host > 0) msg.host = v.host
        if (typeof v.pane === 'string' && v.pane) msg.pane = v.pane
        return msg
      }
      case 'pong':
        return { t: 'pong' }
      default:
        return null
    }
  } catch {
    return null
  }
}

export function matchesConvoHint(
  sessionId: string,
  pane: string | undefined,
  hintSession: string,
  hintPane: string,
): boolean {
  if (hintSession !== sessionId) return false
  if (!pane) return true // tmux session: active pane
  if (!hintPane) return true
  return hintPane === pane
}

export function convoNextPollDelay(opts: {
  covered: boolean
  active: boolean
  more: boolean
}): number {
  if (opts.more) return CONVO_POLL_MORE
  if (opts.covered) return CONVO_POLL_COVERED
  return opts.active ? CONVO_POLL_ACTIVE : CONVO_POLL_DEFAULT
}

// Single explicit rule for slowing /api/sessions polling:
// Slower delays (60s when every visible host is covered, or 10s when every
// host with active sessions or exited records is covered while some idle host
// is uncovered / host list unknown / empty) may be used ONLY while the list is
// known to be current — i.e., the last SUCCESSFUL list request STARTED strictly
// after the latest moment at which something could have been missed (push
// first/re-connect, host gaining push cover, any agents/session_state hint,
// page visible/online) and did not fail. Otherwise a catch-up read is due at
// once (coalesced), and until it succeeds the normal fast interval applies.
export interface SessionsFreshnessState {
  seq: number
  dirtySeq: number
  lastSuccessStartSeq: number
  lastFailed: boolean
}

export function createSessionsFreshness(): SessionsFreshnessState {
  return { seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }
}

export function markSessionsDirty(state: SessionsFreshnessState): SessionsFreshnessState {
  const seq = state.seq + 1
  return { ...state, seq, dirtySeq: seq }
}

export function beginSessionsRead(state: SessionsFreshnessState): {
  state: SessionsFreshnessState
  startSeq: number
} {
  const seq = state.seq + 1
  return { state: { ...state, seq }, startSeq: seq }
}

export function succeedSessionsRead(
  state: SessionsFreshnessState,
  startSeq: number,
): SessionsFreshnessState {
  return {
    ...state,
    lastSuccessStartSeq: Math.max(state.lastSuccessStartSeq, startSeq),
    lastFailed: false,
  }
}

export function failSessionsRead(state: SessionsFreshnessState): SessionsFreshnessState {
  return { ...state, lastFailed: true }
}

export function isSessionsListCurrent(state: SessionsFreshnessState): boolean {
  return state.lastSuccessStartSeq > 0 && state.lastSuccessStartSeq > state.dirtySeq && !state.lastFailed
}

export function needsSessionsCatchUp(state: SessionsFreshnessState): boolean {
  return state.dirtySeq > 0 && state.lastSuccessStartSeq <= state.dirtySeq
}

export interface AgentsPollCoverageOpts {
  connected: boolean
  sessionsLoaded?: boolean
  visibleHostsLoaded?: boolean
  visibleHosts?: number[]
  sessionHosts: number[]
  exitedHosts?: number[]
  isHostCovered: (hostId: number) => boolean
}

// Three-step polling interval for /api/sessions:
// - 60s (AGENTS_COVERED_POLL): list current, push connected, visible hosts
//   loaded, at least one host, and EVERY visible, session, and exited host
//   covered (matching origin/main).
// - 10s (AGENTS_IDLE_UNCOVERED_POLL): list current, push connected, every host
//   with active sessions or exited records covered, while some idle visible
//   host is uncovered (or visible hosts are not yet loaded, or there are no
//   hosts). Never faster than defaultEvery.
// - defaultEvery: otherwise. Hidden tabs always use AGENTS_HIDDEN_DEFAULT.
export function agentsNextPollDelay(
  opts:
    | {
        defaultEvery: number
        hidden: boolean
        allCovered: boolean
        activeCovered?: boolean
        current?: boolean
      }
    | ({
        defaultEvery: number
        hidden: boolean
        current?: boolean
      } & AgentsPollCoverageOpts),
): number {
  if (opts.hidden) return AGENTS_HIDDEN_DEFAULT
  if (opts.current === false) return opts.defaultEvery
  if ('isHostCovered' in opts) {
    if (!opts.connected || opts.sessionsLoaded === false) return opts.defaultEvery
    for (const id of opts.sessionHosts) {
      if (Number.isFinite(id) && id > 0 && !opts.isHostCovered(id)) return opts.defaultEvery
    }
    if (opts.exitedHosts) {
      for (const id of opts.exitedHosts) {
        if (Number.isFinite(id) && id > 0 && !opts.isHostCovered(id)) return opts.defaultEvery
      }
    }
    if (allVisibleHostsCovered(opts)) return Math.max(opts.defaultEvery, AGENTS_COVERED_POLL)
    return Math.max(opts.defaultEvery, AGENTS_IDLE_UNCOVERED_POLL)
  }
  if (opts.allCovered) return Math.max(opts.defaultEvery, AGENTS_COVERED_POLL)
  if (opts.activeCovered) return Math.max(opts.defaultEvery, AGENTS_IDLE_UNCOVERED_POLL)
  return opts.defaultEvery
}

// List polling slows to 60s ONLY when the push channel is connected, the
// session list and visible host list have been loaded, there is at least one
// visible/session/exited host, and EVERY single one of them (including idle
// hosts) is in cover.
export function allVisibleHostsCovered(opts: AgentsPollCoverageOpts): boolean {
  if (!opts.connected || !opts.visibleHostsLoaded || opts.sessionsLoaded === false) return false
  const all = new Set<number>()
  for (const id of opts.visibleHosts ?? []) if (Number.isFinite(id) && id > 0) all.add(id)
  for (const id of opts.sessionHosts) if (Number.isFinite(id) && id > 0) all.add(id)
  for (const id of opts.exitedHosts ?? []) if (Number.isFinite(id) && id > 0) all.add(id)
  if (all.size === 0) return false
  for (const id of all) {
    if (!opts.isHostCovered(id)) return false
  }
  return true
}

export interface SerializedRefresher {
  trigger: () => Promise<void>
  inFlight: () => boolean
  stop: () => void
}

// Runs at most one async refresh at a time. Any triggers arriving while a
// refresh is in flight collapse into a single follow-up run once it settles.
export function createSerializedRefresher(runOnce: () => Promise<unknown>): SerializedRefresher {
  let stopped = false
  let busy = false
  let again = false
  let current: Promise<void> | null = null

  const trigger = (): Promise<void> => {
    if (stopped) return Promise.resolve()
    if (busy) {
      again = true
      return current ?? Promise.resolve()
    }
    busy = true
    current = (async () => {
      try {
        do {
          again = false
          if (stopped) break
          try {
            await runOnce()
          } catch {
            // Caller updates its own error state.
          }
        } while (again && !stopped)
      } finally {
        busy = false
        current = null
      }
    })()
    return current
  }

  return {
    trigger,
    inFlight: () => busy,
    stop() {
      stopped = true
      again = false
    },
  }
}

export interface SocketLike {
  readyState: number
  send(data: string): void
  close(code?: number, reason?: string): void
  onopen: ((ev?: unknown) => void) | null
  onmessage: ((ev: { data: unknown }) => void) | null
  onerror: ((ev?: unknown) => void) | null
  onclose: ((ev?: unknown) => void) | null
}

export const SOCKET_OPEN = 1

export interface TimerAPI {
  setTimeout: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimeout: (id: ReturnType<typeof setTimeout> | undefined) => void
}

const defaultTimers: TimerAPI = {
  setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
  clearTimeout: (id) => {
    if (id !== undefined) globalThis.clearTimeout(id)
  },
}

export interface PushEventClientOptions {
  createSocket: () => SocketLike
  isHidden?: () => boolean
  isFocused?: () => boolean
  getSubHash?: () => string
  getLastInputAt?: () => number
  onVersion?: (version: string) => void
  now?: () => number
  focusIdleMs?: number
  timers?: TimerAPI
  pingEveryMs?: number
  pongTimeoutMs?: number
}

function sameSortedNumbers(a: number[], b: number[]): boolean {
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false
  return true
}

function sameNumberSet(a: Set<number>, b: number[]): boolean {
  if (a.size !== b.length) return false
  for (const x of b) if (!a.has(x)) return false
  return true
}

export class PushEventClient {
  private ws: SocketLike | null = null
  private gen = 0
  private active = false
  private connected = false
  private attempt = 0
  private reconnectTimer: ReturnType<typeof setTimeout> | undefined
  private pingTimer: ReturnType<typeof setTimeout> | undefined
  private pongTimer: ReturnType<typeof setTimeout> | undefined
  private coveredHosts = new Set<number>()
  private watchSources = new Map<symbol, number[]>()
  private watchedUnion: number[] = []
  private convoListeners = new Set<(session: string, pane: string) => void>()
  private agentsListeners = new Set<(host: number) => void>()
  private alertDismissListeners = new Set<(tag: string, seq?: number) => void>()
  private inPageAlertListeners = new Set<(alert: PushInPageAlert) => void>()
  private sessionStateListeners = new Set<(msg: PushSessionStateMsg) => void>()
  private approvalReceiptListeners = new Set<(receipt: PushApprovalReceipt) => void>()
  private hostAgentsDeltaListeners = new Set<(msg: PushHostAgentsDeltaMsg) => void>()
  private inboxStateListeners = new Set<(msg: PushInboxStateChangedMsg) => void>()
  private versionListeners = new Set<(version: string) => void>()
  private stateListeners = new Set<() => void>()
  private readonly createSocket: () => SocketLike
  private readonly isHidden: () => boolean
  private readonly isFocused: (() => boolean) | undefined
  private readonly getSubHash: (() => string) | undefined
  private readonly getLastInputAt: (() => number) | undefined
  private readonly now: () => number
  private readonly focusIdleMs: number
  private lastFocused: boolean | undefined
  private lastFocusedSub: string | undefined
  private readonly timers: TimerAPI
  private readonly pingEveryMs: number
  private readonly pongTimeoutMs: number

  constructor(opts: PushEventClientOptions) {
    this.createSocket = opts.createSocket
    this.isHidden = opts.isHidden ?? (() => false)
    this.isFocused = opts.isFocused
    this.getSubHash = opts.getSubHash
    this.getLastInputAt = opts.getLastInputAt
    this.now = opts.now ?? (() => Date.now())
    this.focusIdleMs = opts.focusIdleMs ?? PUSH_FOCUS_IDLE_MS
    this.timers = opts.timers ?? defaultTimers
    this.pingEveryMs = opts.pingEveryMs ?? PUSH_PING_EVERY
    this.pongTimeoutMs = opts.pongTimeoutMs ?? PUSH_PONG_TIMEOUT
    if (opts.onVersion) this.versionListeners.add(opts.onVersion)
  }

  isConnected(): boolean {
    return this.connected
  }

  coveredList(): number[] {
    return [...this.coveredHosts].sort((a, b) => a - b)
  }

  isHostCovered(hostId: number | undefined): boolean {
    return this.connected && hostId !== undefined && this.coveredHosts.has(hostId)
  }

  areAllHostsCovered(hostIds: number[]): boolean {
    if (!this.connected || hostIds.length === 0) return false
    for (const id of hostIds) {
      if (!this.coveredHosts.has(id)) return false
    }
    return true
  }

  setActive(active: boolean) {
    if (this.active === active) return
    this.active = active
    if (active) {
      this.attempt = 0
      this.open()
    } else {
      this.timers.clearTimeout(this.reconnectTimer)
      this.reconnectTimer = undefined
      this.dropSocket(true)
    }
  }

  reconnectNow() {
    if (!this.active || this.ws) return
    this.timers.clearTimeout(this.reconnectTimer)
    this.reconnectTimer = undefined
    this.attempt = 0
    this.open()
  }

  watchHosts(source: symbol, hosts: number[]): () => void {
    const clean = [...new Set(hosts.filter((h) => Number.isFinite(h) && h > 0))].sort((a, b) => a - b)
    if (clean.length === 0) this.watchSources.delete(source)
    else this.watchSources.set(source, clean)
    this.syncWatch()
    return () => {
      if (this.watchSources.delete(source)) this.syncWatch()
    }
  }

  onConvo(fn: (session: string, pane: string) => void): () => void {
    this.convoListeners.add(fn)
    return () => void this.convoListeners.delete(fn)
  }

  onAgents(fn: (host: number) => void): () => void {
    this.agentsListeners.add(fn)
    return () => void this.agentsListeners.delete(fn)
  }

  onApprovalReceipt(fn: (receipt: PushApprovalReceipt) => void): () => void {
    this.approvalReceiptListeners.add(fn)
    return () => void this.approvalReceiptListeners.delete(fn)
  }

  onAlertDismiss(fn: (tag: string, seq?: number) => void): () => void {
    this.alertDismissListeners.add(fn)
    return () => void this.alertDismissListeners.delete(fn)
  }

  onInPageAlert(fn: (alert: PushInPageAlert) => void): () => void {
    this.inPageAlertListeners.add(fn)
    return () => void this.inPageAlertListeners.delete(fn)
  }

  onSessionState(fn: (msg: PushSessionStateMsg) => void): () => void {
    this.sessionStateListeners.add(fn)
    return () => void this.sessionStateListeners.delete(fn)
  }

  onHostAgentsDelta(fn: (msg: PushHostAgentsDeltaMsg) => void): () => void {
    this.hostAgentsDeltaListeners.add(fn)
    return () => void this.hostAgentsDeltaListeners.delete(fn)
  }

  onInboxStateChanged(fn: (msg: PushInboxStateChangedMsg) => void): () => void {
    this.inboxStateListeners.add(fn)
    return () => void this.inboxStateListeners.delete(fn)
  }

  onVersion(fn: (version: string) => void): () => void {
    this.versionListeners.add(fn)
    return () => void this.versionListeners.delete(fn)
  }

  onStateChange(fn: () => void): () => void {
    this.stateListeners.add(fn)
    return () => void this.stateListeners.delete(fn)
  }

  private computeFocusState(): { focused: boolean; sub: string } {
    if (!this.isFocused || !this.isFocused()) {
      return { focused: false, sub: '' }
    }
    if (this.getLastInputAt && this.focusIdleMs > 0) {
      const elapsed = this.now() - this.getLastInputAt()
      if (elapsed >= this.focusIdleMs) {
        return { focused: false, sub: '' }
      }
    }
    const sub = this.getSubHash ? this.getSubHash().trim() : ''
    return { focused: true, sub }
  }

  syncFocus(force = false) {
    if (!this.isFocused) return
    if (!this.ws || this.ws.readyState !== SOCKET_OPEN) return
    const { focused, sub } = this.computeFocusState()
    if (!force && this.lastFocused === focused && this.lastFocusedSub === sub) return
    this.lastFocused = focused
    this.lastFocusedSub = sub
    try {
      const msg: Record<string, unknown> = { t: 'focus', focused }
      if (focused && sub) msg.sub = sub
      this.ws.send(JSON.stringify(msg))
    } catch {
      // ignore send errors; close handler will reconnect
    }
  }

  private notifyState() {
    this.stateListeners.forEach((fn) => fn())
  }

  private syncWatch() {
    const set = new Set<number>()
    for (const list of this.watchSources.values()) {
      for (const id of list) set.add(id)
    }
    const next = [...set].sort((a, b) => a - b)
    if (sameSortedNumbers(this.watchedUnion, next)) return
    this.watchedUnion = next
    this.sendWatch()
  }

  private sendWatch() {
    if (this.ws && this.ws.readyState === SOCKET_OPEN) {
      try {
        this.ws.send(JSON.stringify({ t: 'watch', hosts: this.watchedUnion }))
      } catch {
        // ignore send errors; close handler will reconnect
      }
    }
  }

  private clearPongTimer() {
    this.timers.clearTimeout(this.pongTimer)
    this.pongTimer = undefined
  }

  private schedulePing(g: number) {
    this.timers.clearTimeout(this.pingTimer)
    if (this.pingEveryMs <= 0) return
    this.pingTimer = this.timers.setTimeout(() => {
      if (g !== this.gen || !this.ws || this.ws.readyState !== SOCKET_OPEN) return
      try {
        if (this.isFocused) {
          // Heartbeat carries explicit focus state (false after 5m idle) so the
          // server only renews focus when the page is genuinely focused and active.
          const { focused, sub } = this.computeFocusState()
          this.lastFocused = focused
          this.lastFocusedSub = sub
          const msg: Record<string, unknown> = { t: 'ping', focused }
          if (focused && sub) msg.sub = sub
          this.ws.send(JSON.stringify(msg))
        } else {
          this.ws.send(JSON.stringify({ t: 'ping' }))
        }
      } catch {
        this.handleTransportDown(g)
        return
      }
      if (this.pongTimeoutMs > 0 && this.pongTimer === undefined) {
        this.pongTimer = this.timers.setTimeout(() => {
          this.pongTimer = undefined
          this.handleTransportDown(g)
        }, this.pongTimeoutMs)
      }
      this.schedulePing(g)
    }, this.pingEveryMs)
  }

  private handleTransportDown(g: number) {
    if (g !== this.gen) return
    const stale = this.ws
    this.dropSocket(false)
    if (stale) {
      try {
        stale.close()
      } catch {
        // ignore
      }
    }
    if (this.active) this.scheduleReconnect()
  }

  private open() {
    if (!this.active || this.ws) return
    const g = ++this.gen
    let ws: SocketLike
    try {
      ws = this.createSocket()
    } catch {
      this.scheduleReconnect()
      return
    }
    this.ws = ws
    ws.onopen = () => {
      if (g !== this.gen) return
      this.attempt = 0
      this.connected = true
      if (this.watchedUnion.length > 0) this.sendWatch()
      this.syncFocus(true)
      this.schedulePing(g)
      this.notifyState()
    }
    ws.onmessage = (ev) => {
      if (g !== this.gen || typeof ev.data !== 'string') return
      this.clearPongTimer()
      const msg = parsePushMessage(ev.data)
      if (!msg) return
      switch (msg.t) {
        case 'cover':
          if (msg.version) {
            this.versionListeners.forEach((fn) => fn(msg.version!))
          }
          if (!sameNumberSet(this.coveredHosts, msg.hosts)) {
            this.coveredHosts = new Set(msg.hosts)
            this.notifyState()
          }
          break
        case 'convo':
          if (!this.isHidden()) {
            this.convoListeners.forEach((fn) => fn(msg.session, msg.pane))
          }
          break
        case 'agents':
          if (!this.isHidden()) {
            this.agentsListeners.forEach((fn) => fn(msg.host))
          }
          break
        case 'alert_dismiss':
          this.alertDismissListeners.forEach((fn) => fn(msg.tag, msg.seq))
          break
        case 'inpage_alert': {
          const { t: _t, ...alert } = msg
          this.inPageAlertListeners.forEach((fn) => fn(alert))
          break
        }
        case 'session_state': {
          this.sessionStateListeners.forEach((fn) => fn(msg))
          break
        }
        case 'approval_receipt': {
          this.approvalReceiptListeners.forEach((fn) => fn(msg.receipt))
          break
        }
        case 'host_agents_delta': {
          this.hostAgentsDeltaListeners.forEach((fn) => fn(msg))
          break
        }
        case 'inbox_state_changed': {
          this.inboxStateListeners.forEach((fn) => fn(msg))
          break
        }
        case 'pong':
          break
      }
    }
    const onDown = () => {
      if (g !== this.gen) return
      this.dropSocket(false)
      if (this.active) this.scheduleReconnect()
    }
    ws.onclose = onDown
    ws.onerror = () => {
      if (g !== this.gen) return
      try {
        ws.close()
      } catch {
        // ignore
      }
    }
  }

  private dropSocket(intentional: boolean) {
    this.gen++
    this.timers.clearTimeout(this.pingTimer)
    this.pingTimer = undefined
    this.clearPongTimer()
    this.lastFocused = undefined
    this.lastFocusedSub = undefined
    const ws = this.ws
    this.ws = null
    if (ws) {
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      if (intentional) {
        try {
          ws.close(1000)
        } catch {
          // ignore
        }
      }
    }
    const changed = this.connected || this.coveredHosts.size > 0
    this.connected = false
    this.coveredHosts.clear()
    if (changed) this.notifyState()
  }

  private scheduleReconnect() {
    if (!this.active || this.reconnectTimer !== undefined) return
    const delay = nextReconnectDelay(this.attempt++)
    this.reconnectTimer = this.timers.setTimeout(() => {
      this.reconnectTimer = undefined
      this.open()
    }, delay)
  }
}

export interface AgentsCoalescer {
  trigger: () => void
  cancel: () => void
}

export function createAgentsHintCoalescer(opts: {
  delayMs?: number
  isHidden: () => boolean
  onFlush: () => void
  timers?: TimerAPI
}): AgentsCoalescer {
  const delay = opts.delayMs ?? AGENTS_COALESCE_MS
  const timers = opts.timers ?? defaultTimers
  let timer: ReturnType<typeof setTimeout> | undefined
  return {
    trigger() {
      if (opts.isHidden()) return
      if (timer !== undefined) return
      timer = timers.setTimeout(() => {
        timer = undefined
        if (!opts.isHidden()) opts.onFlush()
      }, delay)
    },
    cancel() {
      timers.clearTimeout(timer)
      timer = undefined
    },
  }
}

// Serialized push+poll scheduler for conversation fetching: never allows
// concurrent requests; if a push hint arrives while a fetch is in flight,
// triggers an immediate follow-up push fetch as soon as the in-flight request
// finishes. Switching out of coverage immediately shortens a pending 10s poll
// back to the default interval.
export interface ConvoScheduler {
  start: () => void
  onPushHint: () => void
  onCoverageChange: () => void
  onVisible: () => void
  refreshNow: () => void
  stop: () => void
}

export function createConvoScheduler(opts: {
  fetchOnce: (src: ConvoRequestSource) => Promise<{ active: boolean; more: boolean; error?: boolean }>
  isCovered: () => boolean
  isHidden: () => boolean
  timers?: TimerAPI
}): ConvoScheduler {
  const timers = opts.timers ?? defaultTimers
  let stopped = false
  let inFlight = false
  let again = false
  let againSrc: ConvoRequestSource = 'other'
  let timer: ReturnType<typeof setTimeout> | undefined
  let scheduledMs: number | null = null
  let lastActive = false
  let lastMore = false
  let lastError = false

  const clearPoll = () => {
    timers.clearTimeout(timer)
    timer = undefined
    scheduledMs = null
  }

  const schedulePoll = (ms: number) => {
    if (stopped || opts.isHidden()) return
    clearPoll()
    scheduledMs = ms
    timer = timers.setTimeout(() => {
      timer = undefined
      scheduledMs = null
      void run('poll')
    }, ms)
  }

  const run = async (src: ConvoRequestSource) => {
    clearPoll()
    if (stopped || opts.isHidden()) return
    if (inFlight) {
      again = true
      if (src === 'push' || againSrc !== 'push') againSrc = src
      return
    }
    inFlight = true
    let next = CONVO_POLL_DEFAULT
    try {
      const res = await opts.fetchOnce(src)
      if (stopped) return
      lastError = !!res.error
      lastActive = !!res.active
      lastMore = !!res.more
      if (res.error) next = CONVO_POLL_RETRY
      else next = convoNextPollDelay({ covered: opts.isCovered(), active: lastActive, more: lastMore })
    } catch {
      if (stopped) return
      lastError = true
      next = CONVO_POLL_RETRY
    } finally {
      inFlight = false
    }
    if (stopped || opts.isHidden()) return
    if (again) {
      const nextSrc = againSrc
      again = false
      againSrc = 'other'
      void run(nextSrc)
      return
    }
    schedulePoll(next)
  }

  return {
    start() {
      stopped = false
      void run('other')
    },
    onPushHint() {
      if (stopped || opts.isHidden()) return
      if (inFlight) {
        again = true
        againSrc = 'push'
        return
      }
      clearPoll()
      void run('push')
    },
    onCoverageChange() {
      if (stopped || opts.isHidden() || inFlight || timer === undefined || lastError) return
      const want = convoNextPollDelay({ covered: opts.isCovered(), active: lastActive, more: lastMore })
      if (scheduledMs !== null && want !== scheduledMs) {
        schedulePoll(want)
      }
    },
    onVisible() {
      if (stopped || opts.isHidden()) return
      if (!inFlight && timer === undefined) void run('other')
    },
    refreshNow() {
      if (stopped) return
      if (inFlight) {
        again = true
        if (againSrc !== 'push') againSrc = 'other'
        return
      }
      clearPoll()
      void run('other')
    },
    stop() {
      stopped = true
      clearPoll()
    },
  }
}
