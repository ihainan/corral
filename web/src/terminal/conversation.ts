import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { shouldCarryConvo } from './convoCarry'
import { api, ApiError, authGen } from '../api'
import { triggerCorraldHintsCheck } from '../corraldApi'

function convoRandomUUID(): string {
  const c = globalThis.crypto
  if (typeof c?.randomUUID === 'function') return c.randomUUID()
  if (typeof c?.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    c.getRandomValues(bytes)
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (ch) => {
    const r = (Math.random() * 16) | 0
    return (ch === 'x' ? r : (r & 0x3) | 0x8).toString(16)
  })
}
import type { RowCmds } from './agentOrder'
import { currentHerdrSnapshot, knownSession, persistAgentTitle, readSessionsNow, registerKeptConvoReader } from './agents'
import { isPaneOwnershipErrorCode } from './busyCode'
import { classifyConvoExit, isInterruptedTurn } from './interruptDraft'
import { nextConvoPeers, type ConvoPeerInfo } from './peerSender'
import { isPushHostCovered, onPushConvo, onPushStateChange, watchPushHosts } from './pushEvents'
import { CONVO_POLL_COVERED, convoNextPollDelay, matchesConvoHint, type ConvoRequestSource } from './pushEventsLogic'
import { convoNonePollDelay } from './convoLocateState'
import { endedNativeSubagentsOf, nextConvoReadAt, OPTIMISTIC_RENAME_TTL_MS, resolveKeptLogTitle, resolveWorkingSince, shouldKeepReadForSidebar, type PendingRenameTitle } from './sideState'
import { carryDismissedPermissionOutcomes, clearDismissedPermissionOutcomes, latestConvoEntryMs, resolveActivePermissionOutcome } from './structuredPermLogic'

// The conversation view's data: the agent's own log of the session in the
// focused (herdr) or active (tmux) pane, as the gateway reads it
// (internal/web/conversation.go). Polled while the view is shown and the
// page visible; each answer brings the entries changed since the last one.

export interface ConvoTool {
  id?: string
  call_group?: string // explicit group key for multi-file patch splits from one invocation
  name: string
  title?: string
  detail?: string
  // (Codex's write_stdin) what was put to a command still running: the keys
  // pressed by name, else how many characters were typed (never what).
  stdin?: { session: string; keys?: string[]; chars?: number }
  old?: string
  new?: string
  add?: number // (an edit) lines added and removed
  del?: number
  patch?: ConvoHunk[] // (an edit) as Claude Code reported making it; then old and new are not sent
  patch_cut?: boolean
  same?: boolean // (an edit that changed nothing: a file written over with what it held)
  // The files a command changed, each with its own patch (a shell command
  // that edits); more_files: it changed that many more than are here.
  files?: ConvoToolFile[]
  more_files?: number
  done?: boolean
  running?: boolean
  started_at?: string
  error?: boolean
  rejected?: boolean
  result?: string
  result_lines?: number
  // truncated: result is the start of it; result_tail, its end (where kept),
  // with omitted whole lines left out between (0: not told in lines).
  truncated?: boolean
  result_tail?: string
  omitted?: number
  // (AskUserQuestion) its questions as asked, and once answered, what to each
  asks?: ConvoAsk[]
  answers?: string[]
  agent_id?: string // (Agent, Task) the subagent it sent off: its own conversation can be read
  report?: string // (a subagent's last call) what it hands back
  report_cut?: boolean
  // (ExitPlanMode) the plan put to the person (plan_cut: only its start), its file
  plan?: string
  plan_cut?: boolean
  plan_path?: string
  swarm?: ConvoSwarm // (Antigravity swarm tool call args and parsed roster status)
  images?: number // (pictures read: a screenshot, a PDF's pages)
  refs?: number // (tools a search found)
}

export interface ConvoSwarmMember {
  name: string
  model?: string
  state?: string // waiting, working, stopped, killed
}

export interface ConvoSwarm {
  action: string
  name?: string
  title?: string
  model?: string
  workspace?: string
  fork?: string
  count?: number
  tasks?: string[]
  brief?: string
  all?: boolean
  members?: ConvoSwarmMember[]
}

// A question of an AskUserQuestion (cut: more of it than is kept).
export interface ConvoAsk {
  header?: string
  question: string
  multi?: boolean
  options: { label: string; description?: string; preview?: string; preview_cut?: boolean }[]
  cut?: boolean
}

export interface ConvoReadonlyApprovalCandidate {
  tool_name: string
  command?: string
  cwd?: string
  description?: string
  bypass_sandbox?: boolean
}

export interface ConvoReadonlyApprovalSummary {
  complete: boolean
  tool_name?: string
  command?: string
  cwd?: string
  description?: string
  bypass_sandbox?: boolean
  tool_input?: Record<string, unknown>
  tool_input_truncated?: boolean
  candidates?: ConvoReadonlyApprovalCandidate[]
  asks?: ConvoAsk[]
  source?: 'agy_log' | 'devin_db' | 'none' | string
}

export interface ConvoWaitingSubagent {
  id: string
  agent_name?: string
  title?: string
  pane?: string
  session_id?: string
}

export interface ConvoScreen {
  text: string
  ansi_text?: string
  digest: string
  cut?: boolean
  waiting?: boolean
  pid?: number
  start?: number
  session?: string
  instance_id?: string
  instance_status?: string
  prompt_kind?: string
  workspace_path?: string
  trust_digest?: string
  update_title?: string
  update_digest?: string
  proactive_feedback?: boolean
  survey_digest?: string
  screen_digest?: string
  log_tool_name?: string
  log_command_kind?: string
  log_command?: string
  log_description?: string
  log_cwd?: string
  log_bypass_sandbox?: boolean
  log_tool_input?: Record<string, unknown>
  log_tool_input_truncated?: boolean
  log_asks?: ConvoAsk[]
  log_question_cur?: number
  log_question_total?: number
  content_mismatch?: boolean
  own_draft_corrald_outdated?: boolean
  own_draft_corrald_sem_outdated?: boolean
  focused_choice?: string
  approval_readonly?: boolean
  approval_readonly_reason?: string
  approval_summary?: ConvoReadonlyApprovalSummary | null
  security_warning?: string
  screen_not_ready?: boolean
  screen_not_ready_reason?: string
}

// One file a call changed.
export interface ConvoToolFile {
  path: string
  add?: number
  del?: number
  patch?: ConvoHunk[]
  patch_cut?: boolean
}

// A run of an edit's lines (" " kept, "-" removed, "+" added), from these line numbers.
export interface ConvoHunk {
  old_start: number
  new_start: number
  lines: string[]
}

export interface ConvoPart {
  kind: 'text' | 'thinking' | 'tool' | 'image' | 'noted' | 'trouble' | 'event' | 'shell'
  text?: string
  truncated?: boolean
  tool?: ConvoTool
  noted?: ConvoNoted
  trouble?: ConvoTrouble
  event?: ConvoEvent
  shell?: ConvoShell
  path?: string // (an image the person sent) the file it came from, where its agent told it
  from?: string // (an image of Claude Code's log) its row and place there, "<uuid>.<n>": its bytes asked of the gateway where no path is told
}

// What a command the person ran with "!" printed (internal/convo Shell):
// its output's start and end where long, stderr apart.
export interface ConvoShell {
  out?: string
  out_tail?: string
  omitted?: number
  truncated?: boolean
  err?: string
  err_cut?: boolean
  exit_code?: number
}

// Something that happened to the session itself (internal/convo/convo.go
// Event): it was compacted (trigger "auto" or "manual"; the tokens before
// and after; how long it took), a notice that that was while it sat idle,
// a scheduled task (or a loop's) set a turn going with its prompt.
export interface ConvoEvent {
  kind: 'compact' | 'idle_compact' | 'scheduled' | 'limit' | 'limit_wait' | 'limit_reset' | 'limit_cancelled' | 'recap' | 'goal' | 'notice' | 'task' | 'model' | 'said' | 'peer'
  from?: string // (peer) the session that wrote, by its name
  relayed?: boolean // (peer) it said it may pass on words others wrote
  peer_pid?: number // (peer) verified sender PID from origin
  peer_start?: number // (peer) verified sender /proc/<pid>/stat field 22 from origin
  trigger?: string
  pre?: number
  post?: number
  ms?: number
  text?: string
  cut?: boolean
  loop?: boolean
  echo?: boolean // (scheduled) told by the turn's own row: right after its firing, the same turn
  goal?: string // (goal) its condition, set or judged met (or not), and why
  model?: string // (model: made here, from /model and Claude Code's answer to it) the model set or kept, its effort, for this session only
  effort?: string
  session?: boolean
  kept?: boolean
  saved?: boolean // (model) made the default for new sessions too
  ic?: string // (said: made here, Claude Code's word on a command of its own, in the page's) which mark it takes
  set?: boolean
  met?: boolean
  why?: string
  level?: string // (notice) "notice" or "warning"
  resets_at?: number // (limit) when it resets, Unix seconds
  limit_kind?: string // (limit) "five_hour", "seven_day"…
  task?: 'cmd' | 'agent' | 'monitor' // (task) work set going in the background, ended or waiting: what it was,
  task_id?: string // (task) background task ID when reported in <task-notification>
  status?: 'done' | 'failed' | 'stopped' | 'waiting' // how it ended,
  code?: number // its exit code, if said (text: its name, a command whole where it had no description)
}

// Something that went wrong which the thread would otherwise not show: the
// agent is seen falling silent, or answering half a sentence, with nothing
// said of why (internal/convo/convo.go Trouble).
export interface ConvoTrouble {
  kind: 'refused' | 'api' | 'cut' | 'hook' | 'limit' | 'big'
  text?: string // what was said of it, in the words it was said in
  name?: string // the model it went on with, or the hook that failed
  status?: number // the interface's status code, or the hook's exit code
  secs?: number // how long a hook was given before it was cut off
  again?: boolean // it was tried again (by name), or the hook held the agent back
  cut?: boolean // text is only the start of what was said
  attempt?: number // (api) it is tried again: this time, of max
  max?: number
  retry_ms?: number
  until?: string // (limit) when it can be used again, as the agent said it (its host's time)
  resets_at?: number // (limit) Unix seconds when it resets, formatted in browser local time
  bytes?: number
}

// Files the turn was given without the conversation saying so: ones that
// changed while the agent worked ('changed': by whom cannot be told), or
// the ones the person referred to in what they wrote ('brought').
export interface ConvoNoted {
  kind: 'changed' | 'brought'
  paths: string[]
  more?: number
}

export interface ConvoEntry {
  seq: number
  rev: number
  id: string
  role: 'user' | 'assistant' | 'summary' | 'note'
  ts?: string
  parts: ConvoPart[]
  mid?: boolean // (a message sent while the agent worked, taken in during its turn)
  gone?: boolean // (taken back: the conversation was rewound to before it; the agent no longer has it)
  duration_ms?: number // (explicit turn duration in ms when reported by the agent log, e.g. Claude turn_duration)
  no_rewind?: boolean // (true when the entry has no displayable text in Claude Code's Rewind picker)
}

// A message the person sent while the agent worked, not taken in yet.
export interface ConvoQueued {
  text: string
  ts?: string
  from?: string // (another session's agent, where it is not the person's own)
  note?: boolean // (a notice, not anyone's message)
  peer_pid?: number
  peer_start?: number
}

// Work the agent set going and left to itself: a command in the
// background, a subagent on its own.
export interface ConvoRunning {
  id: string
  what: string
  kind: string // 'cmd' | 'agent'
  ts?: string
  note?: string // (the latest it has said of itself)
  cmd?: string // (a command: the whole of it)
  cmd_cut?: boolean // (true when cmd is truncated/incomplete)
  fromHost?: boolean // (true when cmd came only from host process scan, not conversation log)
  cwd?: string // (a command: working directory recorded in the log when started)
  out?: string // (a command: the file its output goes to, on the host)
  output?: string // (a command: recent output captured from the conversation log)
  output_cut?: boolean // (true when output was truncated to its tail)
  agent?: string // (a background CLI subagent: 'agy' | 'claude' | 'codex')
  agent_hint?: string // (display-only icon hint for plain background commands, e.g. 'agy')
  task?: string // (the parent background command's task id it was promoted from)
}

// A background command from the conversation log that has finished (metadata only).
export interface ConvoEndedCmd {
  id: string
  what: string
  ts?: string
  ended_at?: string
  status?: 'done' | 'failed' | 'stopped'
  code?: number
  cmd?: string
  cmd_cut?: boolean
  cwd?: string
  out?: string
}

// An item of the agent's task list.
export interface ConvoTask {
  subject: string
  status: 'pending' | 'in_progress' | 'completed'
}

// Where a session's model came from before the first message is logged.
export type ConvoModelSource = 'log' | 'screen' | 'cmdline'

// What the session runs with, as its log last said it (internal/convo Meta).
export interface ConvoMeta {
  model?: string // the model's id, as the API named it
  model_name?: string // optional display name (e.g. OpenCode catalog name "Kimi K3" for "opencode-go/kimi-k3")
  model_source?: ConvoModelSource // before the first message: 'screen' | 'cmdline'; omitted once logged
  mode?: string // the permission mode: default, acceptEdits, plan, auto, ...
  collab?: string // (Codex) its collaboration mode: default, plan
  approvals_reviewer?: string // (Codex) who reviews approval requests: 'user' | 'auto_review'
  effort?: string // how hard it is asked to think: low, medium, high, xhigh, max
  branch?: string
  version?: string // the agent's version as the session log last said it (Claude Code's "version" field)
  forked?: boolean // a copy of another (Codex's): its log has only what came after; before, in the other's
  history_partial?: boolean // a rewind's rollout contains only the new messages
  context?: number // tokens the latest request sent
  window?: number // the model's context window, where it is known: as the log says it (Codex's), or of the model (Claude's)
  window_by?: 'log' | 'model' | 'request' // how: said by the log, the model's own, the 1M its requests asked for
  auto_compact?: number // configured auto-compact threshold (e.g. Claude Code settings.json autoCompactWindow)
  auto_compact_by?: 'setting'
  cost?: ConvoCost // the latest of what the session used, as the log read said it (convo.Cost)
  quota?: ConvoQuota // the subscription's use, as the log last said it (Codex's; convo.Quota)
  answer?: ConvoAnswer // the latest answer read: its tokens and how long it took (Claude Code's; convo.Answer)
  turn_out?: number // tokens written in the turn under way, as Claude Code's spinner counts them (convo.Meta's TurnOut)
}

// The session's latest answer, of the log's own rows (convo.Answer): the
// tokens the model wrote, and how long from the request going out to the
// answer being whole — the wait for the first token among it, and nought
// where it is not known. Of one answer, not of a turn of work: the time
// the agent spent running tools is not in it.
export interface ConvoAnswer {
  out: number // tokens written, what it thought among them
  ms?: number // absent or 0: not known
}

// A subscription's use of its 5-hour and weekly windows (convo.Quota).
export interface ConvoQuotaWindow {
  used: number // percent
  resets_at: number // unix seconds
  at?: number // when it was said (unix seconds)
}
export interface AgyOtherAccountQuota {
  account: string
  plan?: string
  active_on_host?: boolean
  updated_at?: number
  groups?: { name: string; five_hour?: ConvoQuotaWindow; weekly?: ConvoQuotaWindow }[]
}
export interface ConvoQuota {
  updated_at?: number // when the older of its windows was said (unix seconds)
  plan?: string
  account?: string
  remaining_credits?: number
  five_hour?: ConvoQuotaWindow
  weekly?: ConvoQuotaWindow
  account_state?: 'confirmed' | 'unknown'
  pre_login?: boolean
  host_account?: string
  host_signed_out?: boolean
  account_mismatch?: boolean
  shared_server?: boolean
  account_count?: number
  other_accounts?: AgyOtherAccountQuota[]
}

// What a session used so far, as Claude Code's log last said it (running
// totals; usd its own estimate at list prices).
export interface ConvoCost {
  usd: number
  acu?: number // Devin CLI: total_acu_cost
  credits?: number // Devin CLI: total_credit_cost
  unknown?: boolean // some model's price not known: usd short of it
  added?: number
  removed?: number
  api_ms?: number
  at?: number // about when (unix ms)
  models?: { model: string; in?: number; out?: number; cache_read?: number; cache_write?: number; usd?: number }[]
}

// What the entries are of (internal/web/conversation.go convoBind).
export interface ConvoBind {
  pane: string
  terminal_id?: string
  pid: number
  start: number
  session: string
  session_name?: string // (Claude Code) sessions/<pid>.json "name" used by SendMessage
  agent?: string // "claude", "codex", "opencode" or "agy": whose process it is
  title?: string
  via?: string
  auth?: string
  transport?: 'terminal' | 'acp'
  worker_instance_id?: string
  sandbox?: 'enabled' | 'disabled' | 'unknown'
}

export interface ConvoAcpLiveTool {
  tool_call_id: string
  name: string
  title?: string
  kind?: string
  status: string
  locations?: string[]
}

export interface ConvoAcpLive {
  worker_instance_id: string
  turn_id: string
  revision: number
  phase: 'streaming' | 'draining'
  thought?: string
  text?: string
  tools?: ConvoAcpLiveTool[]
}

export interface ConvoPermissionSuggestion {
  type?: string
  mode?: string
  destination?: string
  option_id?: string
  name?: string
  kind?: string
}

export interface ConvoPermissionRequest {
  id: string
  agent_kind?: string
  kind?: string
  tool_use_id?: string
  tool_name: string
  tool_input?: unknown
  permission_mode?: string
  permission_suggestions?: ConvoPermissionSuggestion[]
  available_modes?: string[]
  plan_truncated?: boolean
  allow_disabled?: boolean
  agent_id?: string
  agent_type?: string
  created_at_ms: number
  expires_at_ms: number
  web_submit_deadline_ms?: number
  remaining_ms?: number
}

export interface ConvoPermissionOutcome {
  id: string
  agent_kind?: string
  kind?: string
  tool_name: string
  agent_id?: string
  agent_type?: string
  reason: string
  behavior?: string
  at_ms: number
}

interface Answer {
  available: boolean
  reason?: string
  bind?: ConvoBind
  agent_status?: 'busy' | 'idle' | 'waiting'
  waiting_for?: string // (with waiting: "permission prompt", "input needed", "sandbox request", "worker request", "dialog open", "other")
  bg_cmds?: number // (tmux) a Claude Code at rest: the commands it left running in the background
  bg_cmd_list?: { task: string; title?: string; desc?: string; since?: number; out?: string; agent_hint?: string }[]
  bg_cmd_tasks?: string[]
  bg_agent_list?: { id: string; what?: string; since?: number; agent?: string; task?: string; cmd?: string }[]
  quiet_ms?: number // (how long since its log last grew, by the gateway's clock)
  title?: string
  tasks?: ConvoTask[]
  meta?: ConvoMeta
  queued?: ConvoQueued[]
  running?: ConvoRunning[]
  ended_cmds?: ConvoEndedCmd[]
  waiting_subagents?: ConvoWaitingSubagent[]
  default_changed?: boolean // (a model switch here left the default of new sessions changed)
  peers?: Record<string, ConvoPeerInfo> // resolved Corral peer identities keyed by "<pid>:<proc_start>"
  permission_request?: ConvoPermissionRequest
  permission_requests?: ConvoPermissionRequest[]
  permission_outcome?: ConvoPermissionOutcome
  acp_live?: ConvoAcpLive
  acp_auth_required?: boolean
  acp_sandbox?: 'enabled' | 'disabled' | 'unknown'
  gen: number
  rev: number
  reset?: boolean
  older?: boolean
  older_cut?: boolean // (what is before cannot be read in as well)
  more?: boolean
  entries: ConvoEntry[]
}

// (tmux) What a Claude Code at rest left running, as the answer says it.
const cmdsOf = (a: { bg_cmds?: number; bg_cmd_list?: { task: string; title?: string; desc?: string; since?: number; out?: string; agent_hint?: string }[]; bg_cmd_tasks?: string[] }): RowCmds | undefined =>
  a.bg_cmds ? { n: a.bg_cmds, list: (a.bg_cmd_list ?? []).map((c) => ({ task: c.task, title: c.title, desc: c.desc, since: c.since, out: c.out, ...(c.agent_hint ? { agent_hint: c.agent_hint } : {}) })), tasks: a.bg_cmd_tasks } : undefined

export type ConvoStatus = 'loading' | 'ready' | 'none' | 'error'

export interface Convo {
  status: ConvoStatus
  reason?: string // with 'none': no_agent, locating, not_found, no_log, not_told, unsupported, no_reader
  entries: ConvoEntry[] // (the same array while nothing in it changed)
  older: boolean // the conversation began before the first entry
  olderCut: boolean // and what is before cannot be read in as well
  loadingOlder: boolean // the part before is being read in (see loadOlder)
  // Reads in the part of the log before the first entry (its entries come
  // first, with lower seqs); while one is on its way, nothing more.
  loadOlder: () => void
  refresh: (onSettled?: () => void) => void // read now (a message sent: what it brings, at once)
  // When this view last read an answer (ms; 0: none yet), whether or not it
  // changed what shows — okAt stays as it was where nothing did.
  readAt: () => number
  gen: number
  bind?: ConvoBind
  agentStatus?: 'busy' | 'idle' | 'waiting' // (tmux) as Claude Code's file for the process says
  waitingFor?: string // (with waiting) what for
  bgCmds?: RowCmds // (tmux) commands it left running in the background, at rest
  bgAgents?: { id: string; what?: string; since?: number; agent?: string; task?: string; cmd?: string }[] // background CLI subagents from host scan
  // When its log last grew (ms, this page's clock: told as how long since,
  // so no clocks are compared); kept while it moves by less than a few
  // seconds, so a poll that brings nothing new changes nothing.
  quietAt?: number
  title?: string // the session's own title (Claude Code's, or the person's)
  tasks?: ConvoTask[] // the agent's task list (the same array while it did not change)
  meta?: ConvoMeta // (the same object while it did not change)
  queued?: ConvoQueued[] // (likewise)
  running?: ConvoRunning[] // (likewise)
  endedCmds?: ConvoEndedCmd[] // finished background commands from the conversation log
  waitingSubagents?: ConvoWaitingSubagent[] // subagents waiting for user input/approval (reference-preserved across polls)
  defaultChanged?: boolean // (a model switch here left the default of new sessions changed, lately)
  peers?: Record<string, ConvoPeerInfo> // resolved Corral peer identities keyed by "<pid>:<proc_start>"
  permissionRequest?: ConvoPermissionRequest
  permissionRequests?: ConvoPermissionRequest[]
  permissionOutcome?: ConvoPermissionOutcome
  acpLive?: ConvoAcpLive
  acpAuthRequired?: boolean
  acpSandbox?: 'enabled' | 'disabled' | 'unknown'
  // Reading has failed since okAt (ms): what shows may be out of date.
  failing: boolean
  okAt: number
  changedAt: number // (ms) when an entry was last added or changed
  of?: string // (the session and pane it is of: see kept)
}

const noop = () => {}
const initial = (of?: string): Convo => ({ status: 'loading', entries: [], older: false, olderCut: false, loadingOlder: false, loadOlder: noop, refresh: noop, readAt: () => 0, gen: 0, failing: false, okAt: 0, changedAt: Date.now(), of })

// What was last read of a session's pane, for this page's life: shown at
// once when it is in front again (its tab back to the front, the pane
// focused again, a tab of it opened again), then brought up to date from
// where it was. Without it, each switch drew "reading…" first: a flash.
// (All of it from the same answer, kept when it is read: what shows from it
// is made from it again, never from a state not yet drawn.)
export interface KeptConvoState {
  at: number
  // Monotonic generation of the session's herdr summary at the moment this
  // snapshot was read; cache is valid for herdr rows only while equal.
  herdrGen?: number
  available: boolean
  bind?: ConvoBind
  agentStatus?: 'busy' | 'idle' | 'waiting'
  waitingFor?: string
  asking?: boolean
  title?: string
  model?: string
  running?: ConvoRunning[]
  endedCmds?: ConvoEndedCmd[]
  endedNativeAgents?: Record<string, number>
  bgCmds?: RowCmds
  bgAgents?: { id: string; what?: string; since?: number; agent?: string; task?: string; cmd?: string }[]
  workingSince?: number
  interrupted?: boolean
  exited?: boolean
  exitedAt?: number
  exitAbnormal?: boolean
  exitReason?: string
}

interface Kept {
  gen: number
  rev: number
  at: number // (ms) when it was kept
  entries: ConvoEntry[] // full entries, oldest first (kept sorted incrementally)
  tail: ConvoEntry[] // its last entries, oldest first (see keptEntries)
  byseq: Map<number, ConvoEntry>
  a: Omit<Answer, 'entries' | 'gen' | 'rev' | 'reset' | 'more'>
  summary: KeptConvoState
  sig: string
  rawTitle?: string
  paneTitle?: string
  supersededTitle?: string
  pendingRename?: PendingRenameTitle
}
const kept = new Map<string, Kept>()
const keptScreens = new Map<string, { text: string; agent?: string; at: number }>()
const pendingRenames = new Map<string, PendingRenameTitle>()
const KEEP = 40 // (as many as the agents' page keeps drawn — 20 tabs, each of two with a split — see its tabs)
const keyOf = (session: string, pane?: string) => session + ' ' + (pane ?? '')
let keptVersion = 0
const keptListeners = new Set<() => void>()
const subscribeKept = (fn: () => void) => {
  keptListeners.add(fn)
  return () => void keptListeners.delete(fn)
}
const notifyKept = () => {
  keptVersion++
  for (const fn of keptListeners) fn()
}
export function useKeptConvoVersion(): number {
  return useSyncExternalStore(subscribeKept, () => keptVersion, () => keptVersion)
}

function keptSig(summary: KeptConvoState): string {
  return JSON.stringify({
    herdrGen: summary.herdrGen,
    available: summary.available,
    bind: summary.bind,
    agentStatus: summary.agentStatus,
    waitingFor: summary.waitingFor,
    asking: summary.asking,
    title: summary.title,
    model: summary.model,
    running: summary.running,
    endedCmds: summary.endedCmds,
    endedNativeAgents: summary.endedNativeAgents,
    bgCmds: summary.bgCmds,
    bgAgents: summary.bgAgents,
    workingSince: summary.workingSince,
    interrupted: summary.interrupted,
    exited: summary.exited,
    exitedAt: summary.exitedAt,
    exitAbnormal: summary.exitAbnormal,
    exitReason: summary.exitReason,
  })
}

function buildKeptSummary(
  at: number,
  herdrGen: number | undefined,
  paneTitle: string | undefined,
  allEntries: ConvoEntry[],
  tail: ConvoEntry[],
  facts: Omit<Answer, 'entries' | 'gen' | 'rev' | 'reset' | 'more'>,
  prev?: Kept,
  pending?: PendingRenameTitle,
): { summary: KeptConvoState; sig: string; rawTitle?: string; paneTitle?: string; supersededTitle?: string; pendingRename?: PendingRenameTitle } {
  const bgCmds = cmdsOf(facts)
  const bgAgents = facts.bg_agent_list?.length ? facts.bg_agent_list : undefined
  const running = facts.running?.length ? facts.running : undefined
  const endedCmds = facts.ended_cmds?.length ? facts.ended_cmds : undefined
  const endedNativeMap = endedNativeSubagentsOf(allEntries)
  const endedNativeAgents = endedNativeMap.size > 0 ? Object.fromEntries(endedNativeMap) : undefined
  const workingSince = resolveWorkingSince(allEntries, prev?.summary, facts.bind)
  const interrupted = isInterruptedTurn(tail)
  const exitInfo = classifyConvoExit(tail)
  const exited = exitInfo.exited
  const exitedAt = exitInfo.at
  const exitAbnormal = exitInfo.abnormal
  const exitReason = exitInfo.reason
  const ask = asking(tail)
  const rawTitle = facts.title || undefined
  const titleRes = resolveKeptLogTitle({
    rawTitle,
    paneTitle,
    session: facts.bind?.session ?? '',
    now: at,
    pendingRename: pending ?? prev?.pendingRename,
    prev: prev ? { rawTitle: prev.rawTitle, paneTitle: prev.paneTitle, supersededTitle: prev.supersededTitle } : undefined,
  })
  const summary: KeptConvoState = {
    at,
    herdrGen,
    available: facts.available,
    bind: facts.bind,
    agentStatus: facts.agent_status,
    waitingFor: facts.waiting_for,
    asking: ask || undefined,
    title: titleRes.title,
    model: facts.meta?.model || undefined,
    running,
    endedCmds,
    endedNativeAgents,
    bgCmds,
    bgAgents,
    workingSince,
    interrupted: interrupted || undefined,
    exited: exited || undefined,
    exitedAt,
    exitAbnormal: exitAbnormal || undefined,
    exitReason,
  }
  return {
    summary,
    sig: keptSig(summary),
    rawTitle,
    paneTitle,
    supersededTitle: titleRes.supersededTitle,
    pendingRename: titleRes.pendingRename,
  }
}

type KeptFacts = Omit<Answer, 'entries' | 'gen' | 'rev' | 'reset' | 'more'>

function sameKeptFacts(prev: KeptFacts, next: KeptFacts): boolean {
  if (prev === next) return true
  return (
    prev.available === next.available &&
    prev.reason === next.reason &&
    sameBind(prev.bind, next.bind) &&
    prev.agent_status === next.agent_status &&
    prev.waiting_for === next.waiting_for &&
    prev.title === next.title &&
    sameMeta(prev.meta, next.meta) &&
    prev.older === next.older &&
    prev.older_cut === next.older_cut &&
    prev.default_changed === next.default_changed &&
    prev.bg_cmds === next.bg_cmds &&
    sameJsonValue(prev.bg_cmd_list, next.bg_cmd_list) &&
    sameJsonValue(prev.bg_cmd_tasks, next.bg_cmd_tasks) &&
    sameJsonValue(prev.bg_agent_list, next.bg_agent_list) &&
    sameJsonValue(prev.tasks, next.tasks) &&
    sameJsonValue(prev.queued, next.queued) &&
    sameJsonValue(prev.running, next.running) &&
    sameJsonValue(prev.ended_cmds, next.ended_cmds) &&
    sameJsonValue(prev.waiting_subagents, next.waiting_subagents) &&
    sameJsonValue(prev.peers, next.peers) &&
    sameJsonValue(prev.permission_request, next.permission_request) &&
    sameJsonValue(prev.permission_requests, next.permission_requests) &&
    sameJsonValue(prev.permission_outcome, next.permission_outcome) &&
    sameJsonValue(prev.acp_live, next.acp_live) &&
    prev.acp_auth_required === next.acp_auth_required &&
    prev.acp_sandbox === next.acp_sandbox
  )
}

function remember(
  key: string,
  gen: number,
  rev: number,
  byseq: Map<number, ConvoEntry>,
  a: Answer,
  snap?: { gen: number; paneTitle: string },
) {
  const { entries: _e, gen: _g, rev: _r, reset: _x, more: _m, ...facts } = a
  const prev = kept.get(key)
  // Reuse the sorted array attached by mergeConvoEntries; fall back only for synthetic test Maps.
  const entries = (byseq as Map<number, ConvoEntry> & { _sorted?: ConvoEntry[] })._sorted ?? Array.from(byseq.values()).sort((x, y) => x.seq - y.seq)
  const at = Date.now()
  const pending = pendingRenames.get(key)
  // Fast-path empty-delta polls: when entries, rev/gen, herdr snapshot, pending
  // rename, and all persisted facts are unchanged, refresh the LRU position and
  // timestamp in-place without rebuilding the summary or running JSON.stringify.
  if (
    prev &&
    prev.gen === gen &&
    prev.rev === rev &&
    prev.entries === entries &&
    prev.summary.herdrGen === snap?.gen &&
    prev.paneTitle === snap?.paneTitle &&
    prev.pendingRename === pending &&
    (!pending || at < pending.until) &&
    sameKeptFacts(prev.a, facts)
  ) {
    prev.at = at
    prev.summary.at = at
    if (prev.summary.title && prev.summary.bind?.session) {
      persistAgentTitle(prev.summary.bind.session, prev.summary.title)
    }
    kept.delete(key)
    kept.set(key, prev)
    return
  }
  kept.delete(key) // (the latest last: the map keeps its order of use)
  const tail = entries.slice(-TAIL)
  const built = buildKeptSummary(at, snap?.gen, snap?.paneTitle, entries, tail, facts, prev, pending)
  if (built.summary.title && built.summary.bind?.session) {
    persistAgentTitle(built.summary.bind.session, built.summary.title)
  }
  if (built.pendingRename) pendingRenames.set(key, built.pendingRename)
  else pendingRenames.delete(key)
  kept.set(key, {
    gen,
    rev,
    at,
    entries,
    tail,
    byseq,
    a: facts,
    summary: built.summary,
    sig: built.sig,
    rawTitle: built.rawTitle,
    paneTitle: built.paneTitle,
    supersededTitle: built.supersededTitle,
    pendingRename: built.pendingRename,
  })
  let evicted = false
  while (kept.size > KEEP) {
    kept.delete(kept.keys().next().value!)
    evicted = true
  }
  if (!prev || prev.sig !== built.sig || evicted) notifyKept()
}

// Optimistically update the cached title immediately after an explicit local
// `/rename` command, bound to the log session (`bind.session`) so a subsequent
// `/clear` into a new log session discards it immediately.
export function noteOptimisticConvoTitle(
  sessionId: string,
  pane: string | undefined,
  title: string,
  bindSession?: string,
  now = Date.now(),
) {
  const key = keyOf(sessionId, pane)
  const nextTitle = title.trim() || undefined
  if (!nextTitle) return
  const cur = kept.get(key)
  const session = bindSession ?? cur?.summary.bind?.session
  const pending: PendingRenameTitle = { title: nextTitle, until: now + OPTIMISTIC_RENAME_TTL_MS, session }
  pendingRenames.set(key, pending)
  if (!cur) return
  const summary: KeptConvoState = { ...cur.summary, title: nextTitle }
  kept.set(key, {
    ...cur,
    summary,
    sig: keptSig(summary),
    supersededTitle: undefined,
    pendingRename: pending,
  })
  notifyKept()
}

// prefetchConversation reads a pane's conversation into what is kept, as a
// view of it reads it first, so that a view of it opened next shows it at
// once (and goes on from there). Not one kept already, nor where a view
// read it meanwhile (its own is the newer), nor across a change of account.
// True when it was read.
export async function prefetchConversation(sessionId: string, pane: string | undefined, signal?: AbortSignal): Promise<boolean> {
  const key = keyOf(sessionId, pane)
  if (kept.has(key)) return false
  const account = authGen()
  const snapBefore = currentHerdrSnapshot(sessionId, pane)
  const q = new URLSearchParams({ gen: '0', rev: '0' })
  if (pane) q.set('pane', pane)
  const a = await api<Answer>('GET', `/api/sessions/${sessionId}/conversation?${q}`, undefined, {
    signal,
    timeoutMs: 25000,
  })
  if (kept.has(key) || authGen() !== account) return false
  const snapAfter = currentHerdrSnapshot(sessionId, pane)
  if (!shouldKeepReadForSidebar(snapBefore?.gen, snapAfter?.gen)) return false
  if (!a.available) {
    remember(key, a.gen, 0, new Map(), a, snapBefore)
    return true
  }
  const merged = mergeConvoEntries([], new Map(), a.entries, true, MAX)
  remember(key, a.gen, a.rev, merged.byseq, a, snapBefore)
  return true
}

// conversationReadable reads whether a pane's conversation can be read at
// all: false where it cannot (no log found, or not told whose), all its
// view would show being that. Not a view (nothing is marked looked at by
// it). What it read is kept, as a prefetch's, where nothing is.
export async function conversationReadable(sessionId: string, pane: string | undefined, signal?: AbortSignal): Promise<boolean> {
  const key = keyOf(sessionId, pane)
  const account = authGen()
  const snapBefore = currentHerdrSnapshot(sessionId, pane)
  const q = new URLSearchParams({ gen: '0', rev: '0' })
  if (pane) q.set('pane', pane)
  const a = await api<Answer>('GET', `/api/sessions/${sessionId}/conversation?${q}`, undefined, {
    signal,
    timeoutMs: 25000,
  })
  if (authGen() !== account) throw new ApiError(0, 'aborted', 'signed out meanwhile')
  if (!kept.has(key)) {
    const snapAfter = currentHerdrSnapshot(sessionId, pane)
    if (shouldKeepReadForSidebar(snapBefore?.gen, snapAfter?.gen)) {
      const merged = a.available ? mergeConvoEntries([], new Map(), a.entries, true, MAX) : { entries: [] as ConvoEntry[], byseq: new Map<number, ConvoEntry>() }
      remember(key, a.gen, a.available ? a.rev : 0, merged.byseq, a, snapBefore)
    }
  }
  return a.available
}

export interface FetchedConversationBind {
  available: boolean
  reason?: string
  bind?: ConvoBind
  agentStatus?: 'busy' | 'idle' | 'waiting'
  waitingFor?: string
  asking: boolean
  gen: number
  lastSeq: number
  lastTs?: string
  queued?: ConvoQueued[]
}

// Read the latest conversation bind and tail metadata for an unmounted pane
// (used by multi-agent broadcast before calling POST .../conversation/send).
export async function fetchConversationBind(
  sessionId: string,
  pane: string | undefined,
  signal?: AbortSignal,
): Promise<FetchedConversationBind> {
  const key = keyOf(sessionId, pane)
  const account = authGen()
  const snapBefore = currentHerdrSnapshot(sessionId, pane)
  const q = new URLSearchParams({ gen: '0', rev: '0' })
  if (pane) q.set('pane', pane)
  const a = await api<Answer>('GET', `/api/sessions/${sessionId}/conversation?${q}`, undefined, {
    signal,
    timeoutMs: 25000,
  })
  if (authGen() !== account) throw new ApiError(0, 'aborted', 'signed out meanwhile')
  const merged = a.available ? mergeConvoEntries([], new Map(), a.entries, true, MAX) : { entries: [] as ConvoEntry[], byseq: new Map<number, ConvoEntry>() }
  const entries = merged.entries
  const snapAfter = currentHerdrSnapshot(sessionId, pane)
  if (shouldKeepReadForSidebar(snapBefore?.gen, snapAfter?.gen)) {
    remember(key, a.gen, a.available ? a.rev : 0, merged.byseq, a, snapBefore)
  }
  const last = entries.length ? entries[entries.length - 1] : undefined
  return {
    available: a.available,
    reason: a.reason,
    bind: a.bind,
    agentStatus: a.agent_status,
    waitingFor: a.waiting_for,
    asking: asking(entries.slice(-TAIL)),
    gen: a.gen,
    lastSeq: last ? last.seq : 0,
    lastTs: last?.ts,
    queued: a.queued,
  }
}

// The last entries kept of a pane's conversation (read by a view or a
// prefetch), oldest first; null when none is kept. For a glance at what it
// is doing from the list: nothing read for it.
// at: when it was kept (ms), for one to tell it is older than what it is to say.
const TAIL = 40
export function keptEntries(
  sessionId: string,
  pane: string | undefined,
): { entries: ConvoEntry[]; at: number; peers?: Record<string, ConvoPeerInfo>; agent?: string; permissionRequest?: ConvoPermissionRequest } | null {
  const k = kept.get(keyOf(sessionId, pane))
  if (!k || !k.tail.length) return null
  return {
    entries: k.tail,
    at: k.at,
    peers: k.a.peers,
    agent: k.a.bind?.agent,
    permissionRequest: k.a.permission_request,
  }
}

export function keptEndedCmds(sessionId: string, pane: string | undefined): ConvoEndedCmd[] | undefined {
  const k = kept.get(keyOf(sessionId, pane))
  return k?.a.ended_cmds?.length ? k.a.ended_cmds : undefined
}

export function keptConvoState(sessionId: string, pane: string | undefined): KeptConvoState | undefined {
  return kept.get(keyOf(sessionId, pane))?.summary
}
registerKeptConvoReader(keptConvoState)

// Remember the latest terminal screen text already read by ReplyDialog / InlineReply
// so blocked sidebar rows can show the exact prompt without extra remote calls.
export function noteKeptScreen(sessionId: string, pane: string | undefined, text: string, agent?: string) {
  const key = keyOf(sessionId, pane)
  const prev = keptScreens.get(key)
  const at = Date.now()
  if (prev && prev.text === text && prev.agent === agent) {
    prev.at = at
    return
  }
  keptScreens.delete(key)
  keptScreens.set(key, { text, agent, at })
  while (keptScreens.size > KEEP) keptScreens.delete(keptScreens.keys().next().value!)
  notifyKept()
}

export function clearKeptScreen(sessionId: string, pane: string | undefined) {
  if (keptScreens.delete(keyOf(sessionId, pane))) notifyKept()
}

export function keptScreen(sessionId: string, pane: string | undefined, since?: number): { text: string; agent?: string; at: number } | undefined {
  const item = keptScreens.get(keyOf(sessionId, pane))
  if (!item || (since && item.at < since)) return undefined
  return item
}

const forgetListeners = new Set<() => void>()
export function onForgetConversations(fn: () => void): () => void {
  forgetListeners.add(fn)
  return () => {
    forgetListeners.delete(fn)
  }
}

// (Another account signed in, or none: nothing of the one before stays.)
export function forgetConversations() {
  pendingRenames.clear()
  clearDismissedPermissionOutcomes()
  for (const fn of [...forgetListeners]) fn()
  const had = kept.size > 0 || keptScreens.size > 0
  kept.clear()
  keptScreens.clear()
  if (!had) return
  notifyKept()
}

const sameBind = (a?: ConvoBind, b?: ConvoBind) =>
  a === b || (!!a && !!b && a.pane === b.pane && a.terminal_id === b.terminal_id && a.pid === b.pid && a.start === b.start && a.session === b.session && a.session_name === b.session_name && a.title === b.title && a.agent === b.agent && a.via === b.via && a.auth === b.auth && a.transport === b.transport && a.worker_instance_id === b.worker_instance_id && a.sandbox === b.sandbox)

const sameMeta = (a?: ConvoMeta, b?: ConvoMeta) =>
  a === b ||
  (!!a &&
    !!b &&
    a.model === b.model &&
    a.model_name === b.model_name &&
    a.model_source === b.model_source &&
    a.version === b.version &&
    a.mode === b.mode &&
    a.collab === b.collab &&
    a.approvals_reviewer === b.approvals_reviewer &&
    a.effort === b.effort &&
    a.branch === b.branch &&
    a.forked === b.forked &&
    a.history_partial === b.history_partial &&
    a.context === b.context &&
    a.window === b.window &&
    a.window_by === b.window_by &&
    a.auto_compact === b.auto_compact &&
    a.auto_compact_by === b.auto_compact_by &&
    sameJsonValue(a.cost, b.cost) &&
    sameJsonValue(a.quota, b.quota) &&
    sameJsonValue(a.answer, b.answer) &&
    a.turn_out === b.turn_out)

const POLL = 2000
const RETRY = 5000
const MAX = 6000 // (entries kept, as the gateway keeps at most)

function nextPermRequests(
  prev: ConvoPermissionRequest[] | undefined,
  rawList: ConvoPermissionRequest[] | undefined,
  rawSingle: ConvoPermissionRequest | undefined,
): ConvoPermissionRequest[] | undefined {
  const incoming = rawList?.length ? rawList : rawSingle ? [rawSingle] : undefined
  if (!incoming || incoming.length === 0) return undefined
  if (prev && prev.length === incoming.length && prev.every((item, i) => item.id === incoming[i].id)) {
    return prev
  }
  const prevById = prev ? new Map(prev.map((item) => [item.id, item])) : undefined
  return incoming.map((item) => prevById?.get(item.id) ?? item)
}

function convoFromKept(key: string, was: Kept): Convo {
  const sp = key.indexOf(' ')
  if (sp > 0 && sp < key.length - 1) {
    const from = key.slice(0, sp + 1)
    const pane = key.slice(sp + 1)
    const fromKept = kept.get(from)
    if (fromKept && shouldCarryConvo(undefined, pane, fromKept.a.bind?.pane)) {
      carryDismissedPermissionOutcomes(from, key)
    }
  }
  const now = Date.now()
  const k = was.a
  const permReqs = nextPermRequests(undefined, k.permission_requests, k.permission_request)
  if (!k.available) {
    const permOut = resolveActivePermissionOutcome(
      undefined,
      k.permission_outcome,
      {
        nowMs: now,
        agentRunning: k.agent_status === 'busy',
      },
      key,
    )
    return { ...initial(key), status: 'none', reason: k.reason, gen: was.gen, bind: k.bind, meta: k.meta, queued: k.queued?.length ? k.queued : undefined, waitingSubagents: k.waiting_subagents?.length ? k.waiting_subagents : undefined, agentStatus: k.agent_status, waitingFor: k.waiting_for, permissionRequest: permReqs?.[0], permissionRequests: permReqs, permissionOutcome: permOut, acpLive: k.acp_live, acpAuthRequired: k.acp_auth_required, acpSandbox: k.acp_sandbox, okAt: was.at, changedAt: was.at }
  }
  const entries = was.entries ?? (was.byseq as Map<number, ConvoEntry> & { _sorted?: ConvoEntry[] })._sorted ?? Array.from(was.byseq.values()).sort((x, y) => x.seq - y.seq)
  const older = !!k.older || entries.length === MAX
  const freshPeers = now - was.at <= 10 * 60 * 1000 ? nextConvoPeers(undefined, k.peers) : undefined
  // Only foreground agent_status === 'busy' counts as agent running; independent
  // background tasks (`k.running`) may coexist with a foreground waiting prompt.
  const permOut = resolveActivePermissionOutcome(
    undefined,
    k.permission_outcome,
    {
      nowMs: now,
      latestEntryMs: latestConvoEntryMs(entries),
      agentRunning: k.agent_status === 'busy',
    },
    key,
  )
  return {
    ...initial(key),
    status: 'ready',
    entries,
    older,
    olderCut: older && (!!k.older_cut || entries.length === MAX),
    gen: was.gen,
    bind: k.bind,
    agentStatus: k.agent_status,
    waitingFor: k.waiting_for,
    bgCmds: cmdsOf(k),
    bgAgents: k.bg_agent_list?.length ? k.bg_agent_list : undefined,
    title: k.title || undefined,
    tasks: k.tasks?.length ? k.tasks : undefined,
    meta: k.meta,
    queued: k.queued?.length ? k.queued : undefined,
    running: k.running?.length ? k.running : undefined,
    endedCmds: k.ended_cmds?.length ? k.ended_cmds : undefined,
    waitingSubagents: k.waiting_subagents?.length ? k.waiting_subagents : undefined,
    peers: freshPeers,
    permissionRequest: permReqs?.[0],
    permissionRequests: permReqs,
    permissionOutcome: permOut,
    acpLive: k.acp_live,
    acpAuthRequired: k.acp_auth_required,
    acpSandbox: k.acp_sandbox,
    failing: false,
    okAt: was.at,
    changedAt: was.at,
    of: key,
  }
}

export function useConversation(sessionId: string, enabled: boolean, pane: string | undefined, hostId?: number, slowPoll = false): Convo {
  const initKey = enabled ? keyOf(sessionId, pane) : ''
  const initKept = initKey ? kept.get(initKey) : undefined
  const hydratedRef = useRef<{ key: string; kept: Kept } | null>(initKept ? { key: initKey, kept: initKept } : null)
  const [convo, setConvo] = useState<Convo>(() => (initKept ? convoFromKept(initKey, initKept) : initial()))
  const paneRef = useRef(pane)
  paneRef.current = pane
  const effectiveHostId = hostId ?? knownSession(sessionId)?.host_id
  const hostIdRef = useRef<number | undefined>(effectiveHostId)
  hostIdRef.current = effectiveHostId
  const slowPollRef = useRef(slowPoll)
  slowPollRef.current = slowPoll
  const poke = useRef<() => void>(() => {})
  const lastOk = useRef(initKept?.at ?? 0) // (ms) the last answer, whatever it brought
  // The part before asked for (by the reading of its gen), until an answer to that came.
  const wantOlder = useRef<number | null>(null)
  const pokeOlder = useRef<() => void>(() => {})
  const pokeNow = useRef<(onSettled?: () => void) => void>(() => {})

  useEffect(() => {
    if (!enabled || !effectiveHostId) return
    const src = Symbol('convo')
    return watchPushHosts(src, [effectiveHostId])
  }, [enabled, effectiveHostId])

  useEffect(() => {
    if (!enabled) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let scheduledMs: number | null = null
    let ctl: AbortController | null = null
    let gen = 0
    let rev = 0
    let byseq = new Map<number, ConvoEntry>()
    let entriesArr: ConvoEntry[] = []
    let again = false // (asked for while one was on its way: once it is answered)
    let againSrc: ConvoRequestSource = 'other'
    let nextWaiters: Array<() => void> = []
    const flushWaiters = (ws: Array<() => void>) => {
      for (const fn of ws) {
        try {
          fn()
        } catch {
          // ignore refresh waiter errors
        }
      }
    }
    let lastActive = false
    let lastMore = false
    let lastLocating = false
    let lastError = false
    // The agent read as looked at (look): told it is no longer when another
    // is in front, the page is hidden or the view goes, so that it is
    // alerted about again at once. Each time it is shown is named (a reading
    // of a time over, come late, is not taken).
    let look = ''
    let looked: { pane: string; look: string } | undefined
    const unlook = () => {
      const l = looked
      looked = undefined
      look = ''
      if (l)
        void fetch(`/api/sessions/${sessionId}/conversation/unlook`, { method: 'POST', credentials: 'same-origin', keepalive: true, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(l) }).catch(() => {})
    }
    const schedule = (ms: number, src: ConvoRequestSource) => {
      if (stopped) return
      clearTimeout(timer)
      scheduledMs = ms
      timer = setTimeout(() => {
        timer = undefined
        scheduledMs = null
        void run(src)
      }, ms)
    }
    const currentHostId = () => hostIdRef.current ?? knownSession(sessionId)?.host_id
    const run = async (src: ConvoRequestSource = 'other') => {
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      if (stopped || document.hidden) return // (visibilitychange starts it again; keep refresh waiters until a real read completes)
      const myWaiters = nextWaiters
      nextWaiters = []
      const mine = new AbortController()
      ctl = mine
      let completed = false
      const pane = paneRef.current
      const key = keyOf(sessionId, pane)
      const q = new URLSearchParams({ gen: String(gen), rev: String(rev) })
      if (pane) q.set('pane', pane)
      if (src === 'push' || src === 'poll') q.set('src', src)
      // (Read only while shown — the agents page in front, its chat on
      // screen, the page not hidden: the agent is looked at, and the gateway
      // does not alert about it meanwhile.)
      // (Use self-contained convoRandomUUID in app builds; keep safe fallback when unit tests slice useConversation standalone.)
      if (!look) {
        look =
          typeof convoRandomUUID === 'function'
            ? convoRandomUUID()
            : typeof globalThis.crypto?.randomUUID === 'function'
              ? globalThis.crypto.randomUUID()
              : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
      }
      q.set('look', look)
      if (pane) looked = { pane, look }
      const asksOlder = wantOlder.current !== null && wantOlder.current === gen
      if (asksOlder) q.set('older', '1')
      let next = isPushHostCovered(currentHostId()) ? CONVO_POLL_COVERED : POLL
      try {
        const snapBefore = currentHerdrSnapshot(sessionId, pane)
        const a = await api<Answer>('GET', `/api/sessions/${sessionId}/conversation?${q}`, undefined, {
          signal: mine.signal,
          timeoutMs: 25000,
        })
        if (stopped || mine.signal.aborted) return
        const snapAfter = currentHerdrSnapshot(sessionId, pane)
        const keepForSidebar = shouldKeepReadForSidebar(snapBefore?.gen, snapAfter?.gen)
        if (!keepForSidebar) {
          // Herdr summary generation changed while this request was in flight:
          // do NOT write this response into the sidebar cache under the new
          // generation — only schedule an immediate follow-up read to fetch a
          // snapshot guaranteed to be after the new summary generation.
          again = true
        }
        // (An answer for the pane that was in front: ask again for this one.)
        const now = Date.now()
        lastOk.current = nextConvoReadAt({
          prev: lastOk.current,
          now,
          samePane: pane === paneRef.current,
          // (No summary row on either side, e.g. a tmux session not listed as an agent yet: there is no
          // generation to cross, so the read counts; only a generation seen to move holds readAt back.)
          keepForSidebar: keepForSidebar || (snapBefore === undefined && snapAfter === undefined),
        })
        lastError = false
        const covered = isPushHostCovered(currentHostId())
        if (pane !== paneRef.current) {
          lastActive = false
          lastMore = false
          lastLocating = false
          next = 0
        } else if (!a.available) {
          wantOlder.current = null // (nothing to read before: what was asked of is gone)
          gen = a.gen
          rev = 0
          byseq = new Map()
          entriesArr = []
          lastActive = false
          lastMore = false
          lastLocating = a.reason === 'locating'
          next = convoNonePollDelay(a.reason, covered, POLL, CONVO_POLL_COVERED)
          setConvo((c) => {
            const meta = a.meta ? (sameMeta(a.meta, c.meta) ? c.meta : a.meta) : undefined
            const queued = a.queued?.length ? (sameJsonValue(a.queued, c.queued) ? c.queued : a.queued) : undefined
            const waitingSubagents = a.waiting_subagents?.length ? (sameJsonValue(a.waiting_subagents, c.waitingSubagents) ? c.waitingSubagents : a.waiting_subagents) : undefined
            const permReqs = nextPermRequests(c.permissionRequests, a.permission_requests, a.permission_request)
            const permReq = permReqs?.[0]
            const permOut = resolveActivePermissionOutcome(
              c.permissionOutcome,
              a.permission_outcome,
              {
                nowMs: now,
                agentRunning: a.agent_status === 'busy',
              },
              key,
            )
            const acpLive = a.acp_live ? (sameJsonValue(a.acp_live, c.acpLive) ? c.acpLive : a.acp_live) : undefined
            // (A new conversation's agent says what it does too: a dialog of its own open, say, or its configured default model.)
            return c.of === key && c.status === 'none' && c.reason === a.reason && c.gen === a.gen && sameBind(c.bind, a.bind) && c.meta === meta && c.queued === queued && c.waitingSubagents === waitingSubagents && !c.failing && c.defaultChanged === a.default_changed && c.agentStatus === a.agent_status && c.waitingFor === a.waiting_for && c.permissionRequest === permReq && c.permissionRequests === permReqs && c.permissionOutcome === permOut && c.acpLive === acpLive && c.acpAuthRequired === a.acp_auth_required && c.acpSandbox === a.acp_sandbox
              ? c
              : { ...initial(key), status: 'none', reason: a.reason, gen: a.gen, bind: a.bind, meta, queued, waitingSubagents, agentStatus: a.agent_status, waitingFor: a.waiting_for, permissionRequest: permReq, permissionRequests: permReqs, permissionOutcome: permOut, acpLive, acpAuthRequired: a.acp_auth_required, acpSandbox: a.acp_sandbox, okAt: now, changedAt: now, defaultChanged: a.default_changed }
          })
          if (keepForSidebar) remember(key, gen, rev, byseq, a, snapBefore)
        } else {
          const fresh = a.reset || a.gen !== gen
          // (Answered, or another reading: asked of that no more. Asked of a
          // reading before this one, though it is still this gen: that too.)
          if (asksOlder || fresh || (wantOlder.current !== null && wantOlder.current !== a.gen)) wantOlder.current = null
          gen = a.gen
          rev = a.rev
          const changed = fresh || a.entries.length > 0
          let entries: ConvoEntry[] | null = null
          if (changed) {
            const merged = mergeConvoEntries(entriesArr, byseq, a.entries, fresh, MAX)
            entriesArr = merged.entries
            byseq = merged.byseq
            entries = entriesArr
          }
          // Nothing new: the same state (no rendering), unless its facts changed.
          setConvo((c) => {
            const older = !!a.older || (entries ?? c.entries).length === MAX
            const olderCut = older && (!!a.older_cut || (entries ?? c.entries).length === MAX)
            const loadingOlder = wantOlder.current !== null
            const tasks = a.tasks?.length ? (sameJsonValue(a.tasks, c.tasks) ? c.tasks : a.tasks) : undefined
            const meta = a.meta ? (sameMeta(a.meta, c.meta) ? c.meta : a.meta) : undefined
            const queued = a.queued?.length ? (sameJsonValue(a.queued, c.queued) ? c.queued : a.queued) : undefined
            const running = a.running?.length ? (sameJsonValue(a.running, c.running) ? c.running : a.running) : undefined
            const endedCmds = a.ended_cmds?.length ? (sameJsonValue(a.ended_cmds, c.endedCmds) ? c.endedCmds : a.ended_cmds) : undefined
            const waitingSubagents = a.waiting_subagents?.length ? (sameJsonValue(a.waiting_subagents, c.waitingSubagents) ? c.waitingSubagents : a.waiting_subagents) : undefined
            const told = a.quiet_ms !== undefined ? now - a.quiet_ms : undefined
            const fresh = cmdsOf(a)
            const bgCmds = fresh && sameJsonValue(fresh, c.bgCmds) ? c.bgCmds : fresh
            const bgAgents = a.bg_agent_list?.length ? (sameJsonValue(a.bg_agent_list, c.bgAgents) ? c.bgAgents : a.bg_agent_list) : undefined
            const peers = nextConvoPeers(c.peers, a.peers)
            const permReqs = nextPermRequests(c.permissionRequests, a.permission_requests, a.permission_request)
            const permReq = permReqs?.[0]
            const nextEntries = entries ?? c.entries
            const permOut = resolveActivePermissionOutcome(
              c.permissionOutcome,
              a.permission_outcome,
              {
                nowMs: now,
                latestEntryMs: latestConvoEntryMs(nextEntries),
                agentRunning: a.agent_status === 'busy',
              },
              key,
            )
            const acpLive = a.acp_live ? (sameJsonValue(a.acp_live, c.acpLive) ? c.acpLive : a.acp_live) : undefined
            const quietAt = told !== undefined && c.quietAt !== undefined && Math.abs(told - c.quietAt) < 3000 ? c.quietAt : told
            if (!entries && c.of === key && c.status === 'ready' && c.quietAt === quietAt && c.gen === a.gen && c.older === older && c.olderCut === olderCut && c.loadingOlder === loadingOlder && sameBind(c.bind, a.bind) && c.agentStatus === a.agent_status && c.waitingFor === a.waiting_for && c.bgCmds === bgCmds && c.bgAgents === bgAgents && c.title === a.title && c.tasks === tasks && c.meta === meta && c.queued === queued && c.running === running && c.endedCmds === endedCmds && c.waitingSubagents === waitingSubagents && c.peers === peers && c.permissionRequest === permReq && c.permissionRequests === permReqs && c.permissionOutcome === permOut && c.acpLive === acpLive && c.acpAuthRequired === a.acp_auth_required && c.acpSandbox === a.acp_sandbox && !c.failing && c.defaultChanged === a.default_changed) return c
            return { ...initial(key), status: 'ready', entries: entries ?? c.entries, older, olderCut, loadingOlder, gen: a.gen, bind: a.bind, agentStatus: a.agent_status, waitingFor: a.waiting_for, bgCmds, bgAgents, quietAt, title: a.title || undefined, tasks, meta, queued, running, endedCmds, waitingSubagents, peers, permissionRequest: permReq, permissionRequests: permReqs, permissionOutcome: permOut, acpLive, acpAuthRequired: a.acp_auth_required, acpSandbox: a.acp_sandbox, failing: false, okAt: now, changedAt: entries ? now : c.changedAt, of: key, defaultChanged: a.default_changed }
          })
          if (keepForSidebar) remember(key, gen, rev, byseq, a, snapBefore)
          lastActive = (a.entries.length > 0 && !fresh) || !!a.acp_live
          lastMore = !!a.more
          lastLocating = false
          next = convoNextPollDelay({ covered, active: lastActive, more: lastMore })
          if (wantOlder.current !== null) next = 0 // (asked for meanwhile)
          else if (slowPollRef.current) next = Math.max(next, 12000)
        }
        completed = true
      } catch (e) {
        if (stopped || mine.signal.aborted || (e instanceof ApiError && e.code === 'aborted')) return
        if (e instanceof ApiError && isPaneOwnershipErrorCode(e.code)) {
          readSessionsNow()
        }
        if (e instanceof ApiError && (e.code === 'ssh_channels_busy' || e.code === 'host_error' || e.code === 'sftp_unavailable')) {
          triggerCorraldHintsCheck()
        }
        lastError = true
        next = RETRY
        setConvo((c) => (c.failing && !c.peers ? c : { ...c, status: c.entries.length ? c.status : 'error', failing: true, peers: undefined, okAt: lastOk.current || c.okAt }))
        completed = true
      } finally {
        if (ctl === mine) ctl = null
        if (!stopped && completed && myWaiters.length) flushWaiters(myWaiters)
      }
      if (again) {
        const nextSrc = againSrc
        again = false
        againSrc = 'other'
        schedule(0, nextSrc)
        return
      }
      if (!stopped) schedule(next, next === 0 ? 'other' : 'poll')
    }
    const onVisible = () => {
      if (document.hidden) unlook()
      else if (!ctl && (nextWaiters.length || !timer)) {
        clearTimeout(timer)
        timer = undefined
        scheduledMs = null
        void run('other')
      }
    }
    const offConvoHint = onPushConvo((hintSession, hintPane) => {
      if (stopped || document.hidden) return
      if (!matchesConvoHint(sessionId, paneRef.current, hintSession, hintPane)) return
      if (ctl) {
        again = true
        againSrc = 'push'
        return
      }
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      void run('push')
    })
    const offPushState = onPushStateChange(() => {
      if (stopped || document.hidden || ctl || timer === undefined || lastError) return
      const baseWant = lastLocating ? POLL : convoNextPollDelay({ covered: isPushHostCovered(currentHostId()), active: lastActive, more: lastMore })
      const want = !lastLocating && slowPollRef.current ? Math.max(baseWant, 12000) : baseWant
      if (scheduledMs !== null && want !== scheduledMs) {
        schedule(want, 'poll')
      }
    })
    // What shows first of the pane in front: what was last read of it, if
    // anything (its entries as read up to where reading goes on from), else
    // "reading". Nothing of another pane shows meanwhile.
    const begin = () => {
      wantOlder.current = null // (of the pane before)
      const key = keyOf(sessionId, paneRef.current)
      const was = kept.get(key)
      if (was) {
        gen = was.gen
        rev = was.rev
        entriesArr = was.entries ?? (was.byseq as Map<number, ConvoEntry> & { _sorted?: ConvoEntry[] })._sorted ?? Array.from(was.byseq.values()).sort((x, y) => x.seq - y.seq)
        byseq = new Map()
        for (let i = 0; i < entriesArr.length; i++) byseq.set(entriesArr[i].seq, entriesArr[i])
        Object.defineProperty(byseq, '_sorted', { value: entriesArr, configurable: true, writable: true })
        lastOk.current = was.at
        if (hydratedRef.current && hydratedRef.current.key === key && hydratedRef.current.kept === was) {
          hydratedRef.current = null
          return
        }
        hydratedRef.current = null
        setConvo(convoFromKept(key, was))
      } else {
        hydratedRef.current = null
        gen = 0
        rev = 0
        byseq = new Map()
        entriesArr = []
        lastOk.current = 0
        setConvo(initial(key))
      }
    }
    // The part before, asked for: read now, or once what is on its way is answered.
    pokeOlder.current = () => {
      if (ctl || stopped) return
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      void run('other')
    }
    // Read now: at once, or as soon as what is on its way is answered.
    pokeNow.current = (onSettled?: () => void) => {
      if (stopped) {
        onSettled?.()
        return
      }
      if (onSettled) nextWaiters.push(onSettled)
      if (ctl) {
        again = true
        if (againSrc !== 'push') againSrc = 'other'
        return
      }
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      void run('other')
    }
    // Another pane in front: what is on its way is for the old one.
    poke.current = () => {
      unlook()
      clearTimeout(timer)
      timer = undefined
      scheduledMs = null
      ctl?.abort()
      ctl = null
      begin()
      void run('other')
    }
    document.addEventListener('visibilitychange', onVisible)
    begin()
    void run('other')
    return () => {
      stopped = true
      clearTimeout(timer)
      ctl?.abort()
      unlook()
      offConvoHint()
      offPushState()
      document.removeEventListener('visibilitychange', onVisible)
      poke.current = () => {}
      pokeOlder.current = () => {}
      pokeNow.current = () => {}
    }
  }, [sessionId, enabled])

  // Another pane in front: read at once rather than at the next tick.
  // (Not on the first: the reading begun above is for it already.)
  // (Nor as it is shown again from a tab behind: the reading begun above is for it too.)
  const paneSeen = useRef<string | undefined | null>(null)
  useEffect(() => {
    const was = paneSeen.current
    paneSeen.current = pane
    if (was === pane) return
    if ((was === undefined || was === null) && pane) {
      const from = keyOf(sessionId, undefined)
      const to = keyOf(sessionId, pane)
      const k = kept.get(from)
      if (k && shouldCarryConvo(undefined, pane, k.a.bind?.pane)) {
        carryDismissedPermissionOutcomes(from, to)
        if (was === undefined && !kept.has(to)) {
          kept.set(to, k)
          const pr = pendingRenames.get(from)
          if (pr && !pendingRenames.has(to)) pendingRenames.set(to, pr)
          const sc = keptScreens.get(from)
          if (sc && !keptScreens.has(to)) keptScreens.set(to, sc)
        }
      }
    }
    if (was === null) return
    poke.current()
  }, [pane])

  const prevSlowPollRef = useRef(slowPoll)
  useEffect(() => {
    const was = prevSlowPollRef.current
    prevSlowPollRef.current = slowPoll
    if (was && !slowPoll) {
      pokeNow.current()
    }
  }, [slowPoll])

  const loadOlder = useCallback(() => {
    if (wantOlder.current !== null) return
    setConvo((c) => {
      if (c.status !== 'ready' || !c.older || c.olderCut || c.loadingOlder) return c
      wantOlder.current = c.gen
      return { ...c, loadingOlder: true }
    })
    // (After the state above: the request goes with what it asks for.)
    setTimeout(() => pokeOlder.current())
  }, [])
  const refresh = useCallback((onSettled?: () => void) => pokeNow.current(onSettled), [])
  const readAt = useCallback(() => lastOk.current, [])
  return useMemo(() => ({ ...convo, loadOlder, refresh, readAt }), [convo, loadOlder, refresh, readAt])
}

function isJsonOmitted(v: unknown): boolean {
  return v === undefined || typeof v === 'function' || typeof v === 'symbol'
}

// Zero-allocation structural equality for JSON data structures (primitives,
// arrays, plain objects, null, object properties with omitted values such as
// undefined/function/symbol ignored, and NaN/Infinity treated as null).
// Unlike byte-for-byte JSON.stringify comparison, object key comparison is
// property-order-independent, matching JSON value equivalence for polling
// arrays and metadata payloads.
function sameJsonValue(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (typeof a === 'number' && !Number.isFinite(a)) a = null
  if (typeof b === 'number' && !Number.isFinite(b)) b = null
  if (a === b) return true
  if (isJsonOmitted(a) && isJsonOmitted(b)) return true
  if (a === null || b === null || typeof a !== 'object' || typeof b !== 'object') return false

  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false
    for (let i = 0; i < a.length; i++) {
      const av = isJsonOmitted(a[i]) ? null : a[i]
      const bv = isJsonOmitted(b[i]) ? null : b[i]
      if (!sameJsonValue(av, bv)) return false
    }
    return true
  }

  const ao = a as Record<string, unknown>
  const bo = b as Record<string, unknown>
  let aCount = 0
  for (const k in ao) {
    if (!Object.prototype.hasOwnProperty.call(ao, k)) continue
    const av = ao[k]
    if (isJsonOmitted(av)) continue
    aCount++
    if (!Object.prototype.hasOwnProperty.call(bo, k)) return false
    const bv = bo[k]
    if (isJsonOmitted(bv)) return false
    if (!sameJsonValue(av, bv)) return false
  }
  let bCount = 0
  for (const k in bo) {
    if (!Object.prototype.hasOwnProperty.call(bo, k)) continue
    if (isJsonOmitted(bo[k])) continue
    bCount++
  }
  return aCount === bCount
}

// Incrementally merge incoming conversation entries into an already-sorted array
// + seq index map, avoiding full O(N log N) copies/sorts on streaming tail
// appends and in-place updates while keeping exact seq ordering and max windowing.
function mergeConvoEntries(
  prevSorted: readonly ConvoEntry[],
  byseq: Map<number, ConvoEntry>,
  incoming: readonly ConvoEntry[],
  fresh: boolean,
  max = MAX,
): { entries: ConvoEntry[]; byseq: Map<number, ConvoEntry> } {
  const limit = Math.max(0, max)
  if (fresh) {
    const nextMap = new Map<number, ConvoEntry>()
    let strictlyInc = true
    let prevSeq = -Infinity
    for (let i = 0; i < incoming.length; i++) {
      const e = incoming[i]
      if (!(e.seq > prevSeq)) strictlyInc = false
      prevSeq = e.seq
      nextMap.set(e.seq, e)
    }
    let next = strictlyInc ? incoming.slice() : [...nextMap.values()].sort((x, y) => x.seq - y.seq)
    if (next.length > limit) {
      const drop = next.length - limit
      for (let i = 0; i < drop; i++) nextMap.delete(next[i].seq)
      next = next.slice(drop)
    }
    Object.defineProperty(nextMap, '_sorted', { value: next, configurable: true, writable: true })
    return { entries: next, byseq: nextMap }
  }

  if (incoming.length === 0) {
    const entries = prevSorted as ConvoEntry[]
    Object.defineProperty(byseq, '_sorted', { value: entries, configurable: true, writable: true })
    return { entries, byseq }
  }

  let next = prevSorted.slice()
  let needSort = false
  for (let i = 0; i < incoming.length; i++) {
    const e = incoming[i]
    if (needSort) {
      byseq.set(e.seq, e)
      continue
    }
    const len = next.length
    if (len === 0 || e.seq > next[len - 1].seq) {
      next.push(e)
      byseq.set(e.seq, e)
    } else if (e.seq === next[len - 1].seq) {
      next[len - 1] = e
      byseq.set(e.seq, e)
    } else if (byseq.has(e.seq)) {
      let lo = 0
      let hi = len - 1
      let idx = -1
      while (lo <= hi) {
        const mid = (lo + hi) >>> 1
        const midSeq = next[mid].seq
        if (midSeq === e.seq) {
          idx = mid
          break
        }
        if (midSeq < e.seq) lo = mid + 1
        else hi = mid - 1
      }
      byseq.set(e.seq, e)
      if (idx >= 0) next[idx] = e
      else needSort = true
    } else {
      byseq.set(e.seq, e)
      needSort = true
    }
  }
  if (needSort) {
    next = [...byseq.values()].sort((x, y) => x.seq - y.seq)
  }
  if (next.length > limit) {
    const drop = next.length - limit
    for (let i = 0; i < drop; i++) byseq.delete(next[i].seq)
    next = next.slice(drop)
  }
  Object.defineProperty(byseq, '_sorted', { value: next, configurable: true, writable: true })
  return { entries: next, byseq }
}

// Whether the agent is asking the person something (AskUserQuestion, not
// come back): the last thing it did (notes may have come since).
// answerable: what Claude Code waits for (its session file's waitingFor)
// is answered with the card: a permission, a question, a request of its
// sandbox or of a worker's; not a dialog of its own (a picker), nor one
// not known.
export const answerable = (w?: string) => w === 'permission prompt' || w === 'input needed' || w === 'sandbox request' || w === 'worker request'

// Whether a call of the agent's own is still out (a command run in the
// foreground, a subagent it waits on there): the last thing it did, as
// asking reads it. Then a quiet turn is that call's, not one left waiting on
// the work it set going in the background.
export function callOut(entries: ConvoEntry[]): boolean {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.role === 'note' || e.gone) continue
    return e.role === 'assistant' && e.parts.some((p) => !!p.tool && !p.tool.done)
  }
  return false
}

export function asking(entries: ConvoEntry[]): boolean {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e.role === 'note' || e.gone) continue
    const p = e.role === 'assistant' ? e.parts[e.parts.length - 1] : undefined
    // (Claude Code's question; Codex's request for the person's input.)
    return !!p?.tool && (p.tool.name === 'AskUserQuestion' || p.tool.name.startsWith('request_user_input')) && !p.tool.done
  }
  return false
}

export { mergeConvoEntries, remember, sameJsonValue }
