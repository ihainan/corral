import type { MenuItem } from '../components/ui'
import type { I18nKey } from '../i18n'
import type { MuxKind } from './sessionName'
import type { TitleSource } from './tmuxRow'

// The agents page's list: its rows, their groups and their order (plain,
// for the list, the switcher and Alt+Up/Down alike; tested on its own).

export type SidebarGroup = 'status' | 'project' | 'session'
export type SidebarSort = 'recent' | 'smart' | 'name'

export interface OrderOpts {
  group?: SidebarGroup
  sort?: SidebarSort
  pinFixed?: boolean
  nestChildren?: boolean
  // Optional collapsed parent keys: used by listOrder so Alt+Up/Down follows
  // the exact visible projection (keeping rows matched by showWhenParentCollapsed visible).
  collapsedParents?: Set<string> | string[]
  // Optional parent keys whose folded idle children are expanded (in memory for the current conversation).
  expandedIdleParents?: ReadonlySet<string> | readonly string[]
  // Set false (e.g. during search) to disable idle-child folding.
  foldIdleChildren?: boolean
  // Optional full (pre-search) live agent keys so subagent identity is preserved
  // even when a search filter excludes the parent row.
  allKeys?: Set<string> | string[]
  // Optional explicitly collapsed group IDs (SIDE_FOLD_KEY) and explicitly
  // expanded default-collapsed group IDs (SIDE_UNFOLD_KEY).
  collapsedGroups?: ReadonlySet<string> | readonly string[]
  expandedDefaultCollapsedGroups?: ReadonlySet<string> | readonly string[]
  // Set true during active keyword search so default-collapsed groups (e.g. Exited)
  // auto-expand and matched historical exited rows are immediately reachable.
  searching?: boolean
}

export interface ConvoListRow {
  key: string
  title: string
  titleSource?: TitleSource
  where: string // its workspace or session (its host too, where there are several)
  now?: string // what it is about now, where known: waits to be allowed, the step under way, how its answer begins
  program?: string // the program in it, for its icon
  mux?: MuxKind // multiplexer type for session badge and group icons
  status: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  // Real-time status distinct from frozen placeAs.status so approval alerts
  // ("blocked") always surface immediately in the uncollapsible attention group.
  liveStatus?: 'working' | 'blocked' | 'done' | 'idle' | 'unknown'
  // Herdr status stream lost: keep status='unknown' so live alerts/counts do
  // not treat stale state as current, while grouping falls back to lastStatus.
  lost?: boolean
  // Gateway lost SSH to this host and is actively reconnecting: kept in the
  // list with a "Reconnecting" badge instead of disappearing.
  reconnecting?: boolean
  lastStatus?: 'working' | 'blocked' | 'done' | 'idle'
  lostAt?: number // (unix ms) when the status connection was lost
  bg?: 'running' | 'stale' // (its turn over, subagents still out)
  bgN?: number // number of pending background subagents reported by herdr/bgProber
  model?: string // (the model its last turn was answered by, where known: said on a child's row)
  failed?: string // (done, not seen yet: the API error its turn ended on — workbench 11-23)
  exited?: boolean // (latest agent process exited inside its pane, where known from backend or conversation log)
  exitAbnormal?: boolean // (abnormal exit: non-zero exit code / signal / crash -> stays in Needs you with Error tag until read)
  exitCode?: number
  exitSignal?: string
  exitUnknownReason?: string
  interrupted?: boolean // (latest ended turn was interrupted by the user: show "已中断" instead of "已完成")
  glance?: () => string // (what it is at — the step under way, or how its answer begins —, read only when its card is shown: doc UI item 9, 11-24)
  cmds?: RowCmds // (its turn over: commands it left running in the background)
  tasks?: RowTask[] // (what it set going in the background, at work or not: hung under its row — UI item 8, 11-25)
  bgOverflow?: number // live host-scanned commands truncated beyond tasks (maxCmdsShown), kept in sync with conversation header count
  since?: number // (unix ms) when its status last changed
  waitingSince?: number // (unix ms) when this row actually began waiting for user approval/input (never turn-start time)
  createdAt?: number // (unix ms) when this pane or its confirmed lineage edge was created
  current: boolean
  inSplit?: boolean // currently shown in the right split pane
  placeAs?: { status: ConvoListRow['status']; since?: number; cmds?: RowCmds } // (the one shown: where it is placed meanwhile, see asHeld)
  pinned?: number // pinned at the top: its place among the pinned (the order they were pinned)
  projectKey?: string // normalized working directory path (for "Group by project")
  hostId?: number // Corral host ID for host-filter chips
  hostName?: string // display host name for host-filter chips
  sessionGroup?: string // host + session display label (for "Group by session")
  sessionGroupKey?: string // canonical session identity key (prevents merging distinct sessions with identical labels)
  sessionGroupLegacy?: string // legacy pre-muxicon display label ("host · sessionWhich") for fold-state migration
  parentKey?: string // agentKey of confirmed herdr parent within the same server
  lineageSource?: string
  waitKind?: string // when liveStatus === 'blocked', classified wait kind matching askTextData.json
  worktree?: { label: string; title: string } // linked git worktree label shown on the row's second line when idle/working
  // (how: from a click with ⌘/Ctrl, the middle button or a menu, a new tab; with ⌥/Alt, beside the one shown; double-click, pin.)
  onPick: (how?: 'tab' | 'split' | 'pin') => void
  menu?: () => (MenuItem | null)[] // what else is done with it, from its row's menu (the side list's)

  // Projection metadata populated by buildAgentGroups on shallow row copies:
  nestDepth?: 0 | 1
  nestedParentKey?: string
  viaParentTitle?: string
  crossParentTitle?: string
  childKeys?: string[]
}

// Commands an agent left running in the background: how many, the first of
// them (what each runs, when it began, unix ms).
export interface RowCmds {
  n: number
  list: { task?: string; title?: string; desc?: string; since?: number; out?: string; agent_hint?: string }[] // (desc: what the agent said it does)
  tasks?: string[] // all task IDs counted in n when n exceeds list.length
}

// One thing an agent set going in the background, as its row lists them: a
// subagent sent off (live: at work) or a command; what it is (a subagent's
// description, a command's words), since when (unix ms), and, of a command,
// where its output goes.
// When kind === 'agent' and agent is set ('agy' | 'claude' | 'codex'), this
// task is a recognized agent CLI running inside a background command (task is
// the parent command's task id).
export interface RowTask {
  kind: 'agent' | 'cmd'
  id: string
  name: string
  cmd?: string // (a command's words, where its name is what the agent said it does)
  cmd_cut?: boolean // (true when cmd is truncated, e.g. >= 80-rune host scan title)
  fromHost?: boolean // (true when sourced from host process scan rather than conversation log)
  cwd?: string
  since?: number
  endedAt?: number
  status?: 'done' | 'failed' | 'stopped'
  code?: number
  out?: string
  live?: boolean
  agent?: string
  agentHint?: string // display-only icon hint (e.g. 'agy') for plain bg commands; never binds a clickable subagent session
  task?: string
}

export interface BgAgentLike {
  id: string
  what?: string
  since?: number
  agent?: string
  task?: string
  cmd?: string
}

// rowTasks: those of an agent's subagents and commands, the subagents first.
export function rowTasks(agents?: BgAgentLike[], cmds?: RowCmds): RowTask[] | undefined {
  const seenAgent = new Set<string>()
  const agentList: RowTask[] = []
  for (const a of agents ?? []) {
    if (!a.id) continue
    const k = (a.agent ?? '') + '\0' + a.id
    if (seenAgent.has(k)) continue
    seenAgent.add(k)
    agentList.push({
      kind: 'agent',
      id: a.id,
      name: a.what || a.cmd || '',
      cmd: a.cmd || undefined,
      since: a.since,
      live: true,
      agent: a.agent || undefined,
      task: a.task || undefined,
    })
  }
  const ownedTasks = new Set(agentList.filter((a) => a.agent && a.task).map((a) => a.task!))
  const cmdList = (cmds?.list ?? [])
    .filter((c) => c.task && !ownedTasks.has(c.task))
    .map((c): RowTask => ({
      kind: 'cmd',
      id: c.task!,
      name: c.desc || c.title || '',
      cmd: c.title || undefined,
      cmd_cut: c.title && Array.from(c.title).length >= 80 ? true : undefined,
      fromHost: true,
      since: c.since,
      out: c.out,
      live: true,
      ...(c.agent_hint ? { agentHint: c.agent_hint } : {}),
    }))
  const l: RowTask[] = [...agentList, ...cmdList]
  return l.length ? l : undefined
}

// splitRowTasks partitions background tasks into:
// - cliAgents: recognized background CLI subagents (hung as child rows with their CLI icon)
// - bgCmds: plain background commands (hung as child rows with a terminal icon, read-only)
// - bgTasks: remaining background tasks such as native non-CLI Task subagents
export function splitRowTasks(tasks?: readonly RowTask[]): { cliAgents: RowTask[]; bgCmds: RowTask[]; bgTasks: RowTask[] } {
  const cliAgents: RowTask[] = []
  const bgCmds: RowTask[] = []
  const bgTasks: RowTask[] = []
  const promotedTasks = new Set<string>()
  for (const x of tasks ?? []) {
    if (x.live !== false && x.kind === 'agent' && x.agent && x.task) promotedTasks.add(x.task)
  }
  for (const x of tasks ?? []) {
    if (x.kind === 'agent' && x.agent) cliAgents.push(x)
    else if (x.kind === 'cmd') {
      if (x.live !== false && x.id && promotedTasks.has(x.id)) continue
      bgCmds.push(x)
    } else bgTasks.push(x)
  }
  return { cliAgents, bgCmds, bgTasks }
}

// hasBgCli reports whether a row has recognized background CLI subagents running.
export const hasBgCli = (r: Pick<ConvoListRow, 'tasks'>): boolean => !!r.tasks?.some((x) => x.kind === 'agent' && !!x.agent && x.live !== false)

// hasRunningBgWork reports whether a row still has any running background work
// from any source (bg === 'running', live native/CLI/command tasks, host-truncated
// overflow, or raw cmds when tasks are absent), ignoring stale data when lost.
export function hasRunningBgWork(
  r: Pick<ConvoListRow, 'bg' | 'cmds' | 'tasks' | 'bgOverflow' | 'lost' | 'reconnecting'>,
): boolean {
  if (r.lost || r.reconnecting) return false
  if (r.bg === 'running') return true
  if (r.tasks?.some((x) => x.live !== false)) return true
  if ((r.bgOverflow ?? 0) > 0) return true
  if (!r.tasks && (r.cmds?.n ?? 0) > 0) return true
  return false
}

type QueryMatcher = (query: string, ...fields: (string | undefined)[]) => boolean

// rowMatchesQuery matches a sidebar row against a search query, checking both
// the row's own fields and any child task rows (CLI subagents and background commands) hung under it.
export function rowMatchesQuery(r: ConvoListRow, query: string, match: QueryMatcher): boolean {
  if (!query.trim()) return true
  if (match(query, r.title, r.where, r.program, r.projectKey, r.sessionGroup)) return true
  const { cliAgents, bgCmds } = splitRowTasks(r.tasks)
  return [...cliAgents, ...bgCmds].some((x) => match(query, x.name, x.cmd, x.agent))
}

// visibleCliAgents returns the background CLI sub-rows to render under row r:
// hidden when collapsed, all when not searching or when the parent matched
// directly, and only the matching CLI sub-rows when search matched via CLI fields.
export function visibleCliAgents(r: ConvoListRow, query: string, collapsed: boolean, match: QueryMatcher): RowTask[] {
  if (collapsed) return []
  const { cliAgents } = splitRowTasks(r.tasks)
  if (!query.trim() || !cliAgents.length) return cliAgents
  if (match(query, r.title, r.where, r.program, r.projectKey, r.sessionGroup)) return cliAgents
  return cliAgents.filter((x) => match(query, x.name, x.cmd, x.agent))
}

// visibleChildTasks returns all child task rows (CLI subagents followed by plain
// background commands) to render under row r using the unified subagent child style.
export function visibleChildTasks(r: ConvoListRow, query: string, collapsed: boolean, match: QueryMatcher): RowTask[] {
  if (collapsed) return []
  const { cliAgents, bgCmds } = splitRowTasks(r.tasks)
  const all = [...cliAgents, ...bgCmds]
  if (!query.trim() || !all.length) return all
  if (match(query, r.title, r.where, r.program, r.projectKey, r.sessionGroup)) return all
  return all.filter((x) => match(query, x.name, x.cmd, x.agent))
}

export const EXITED_GROUP_ID = 'convo.group.exited'
export const DEFAULT_COLLAPSED_GROUP_IDS: ReadonlySet<string> = new Set([EXITED_GROUP_ID])

export function isGroupCollapsedByDefault(groupId: string): boolean {
  return DEFAULT_COLLAPSED_GROUP_IDS.has(groupId)
}

export function isGroupCollapsed(
  group: Pick<AgentGroup, 'id' | 'collapsible' | 'legacyIds' | 'defaultCollapsed'>,
  folded?: ReadonlySet<string> | readonly string[] | null,
  expandedDefaults?: ReadonlySet<string> | readonly string[] | null,
  searching = false,
): boolean {
  if (!group.collapsible || searching) return false
  const has = (src: ReadonlySet<string> | readonly string[] | null | undefined, id: string): boolean => {
    if (!src) return false
    return Array.isArray(src) ? src.includes(id) : (src as ReadonlySet<string>).has(id)
  }
  const matchAny = (src: ReadonlySet<string> | readonly string[] | null | undefined): boolean =>
    has(src, group.id) || !!group.legacyIds?.some((lid) => has(src, lid))
  if (group.defaultCollapsed || isGroupCollapsedByDefault(group.id)) {
    return !matchAny(expandedDefaults)
  }
  return matchAny(folded)
}

export interface AgentGroup {
  id: string
  /** Legacy display-text group IDs that map to this canonical group ID (for migrating persisted fold state). */
  legacyIds?: string[]
  label?: string
  labelKey?: I18nKey
  sub?: string
  kind: 'pinned' | 'todo' | 'working' | 'idle' | 'exited' | 'other' | 'project' | 'session'
  mux?: MuxKind
  rows: ConvoListRow[]
  /** Count shown in the group header: own-status members for todo/working, top-level rows for other groups. */
  headerCount: number
  collapsible?: boolean
  defaultCollapsed?: boolean
  tree?: boolean
  blockedCount?: number
  workingCount?: number
  doneCount?: number
}

// Live blocked check: always evaluates real-time status (never frozen placeAs).
export const isLiveBlocked = (r: ConvoListRow) => (r.liveStatus ?? r.status) === 'blocked'

// Grouping status: when herdr is lost (status === 'unknown'), group by the
// last known status before disconnect instead of dumping every row into Other.
const groupStatus = (r: ConvoListRow): ConvoListRow['status'] =>
  (r.lost || r.reconnecting) && r.status === 'unknown' && r.lastStatus ? r.lastStatus : r.status
const isStaleBlocked = (r: ConvoListRow) => !!(r.lost || r.reconnecting) && r.status === 'unknown' && r.lastStatus === 'blocked'
const isDone = (r: ConvoListRow) => groupStatus(r) === 'done'
export const isUnreadAbnormalExit = (r: ConvoListRow): boolean => isDone(r) && !!r.exited && !!r.exitAbnormal
const isIdleMember = (r: ConvoListRow) => ((r.lost || r.reconnecting) && r.status === 'unknown' ? r.lastStatus === 'idle' : (r.since ?? 0) > 0)

// A confirmed subagent whose parent is present in the full live agent list.
export const isLiveSubagent = (r: ConvoListRow, liveKeys: { has(key: string): boolean }): boolean =>
  !!r.parentKey && r.parentKey !== r.key && liveKeys.has(r.parentKey)

function groupCounts(rows: ConvoListRow[], liveKeys: { has(key: string): boolean }) {
  let blockedCount = 0
  let workingCount = 0
  let doneCount = 0
  for (const r of rows) {
    if (r.lost || r.reconnecting) continue
    if (isLiveBlocked(r)) blockedCount++
    else if (r.status === 'done' && (!isLiveSubagent(r, liveKeys) || isUnreadAbnormalExit(r))) doneCount++
    else if (working(r)) workingCount++
  }
  return { blockedCount, workingCount, doneCount }
}

// What is for the person to do: one waiting for an answer, or one done and not
// looked at since (even when background subagents or commands are still running:
// unseen results stay in "For you" until viewed, then downgrade to background
// working while those tasks keep running).
const hasBgRunning = (r: ConvoListRow) =>
  !r.lost &&
  !r.reconnecting &&
  r.bg !== 'stale' &&
  (r.bg === 'running' ||
    (r.cmds?.n ?? 0) > 0 ||
    hasBgCli(r) ||
    !!r.tasks?.some((x) => x.kind === 'cmd' && x.live !== false) ||
    (r.bgOverflow ?? 0) > 0)
const working = (r: ConvoListRow) =>
  !isLiveBlocked(r) && !isStaleBlocked(r) && !isDone(r) && (groupStatus(r) === 'working' || hasBgRunning(r))
export const isWorkingRow = working
export const isWaitingForUserRow = (r: ConvoListRow): boolean => isLiveBlocked(r) || isStaleBlocked(r)
export const isUnseenDoneRow = (r: ConvoListRow, liveKeys: { has(key: string): boolean }): boolean =>
  !isWaitingForUserRow(r) && isDone(r) && (!isLiveSubagent(r, liveKeys) || isUnreadAbnormalExit(r))
export const isTodoRow = (r: ConvoListRow, liveKeys: { has(key: string): boolean }): boolean =>
  isWaitingForUserRow(r) || isUnseenDoneRow(r, liveKeys)
const forYou = (r: ConvoListRow) => isLiveBlocked(r) || isStaleBlocked(r) || isDone(r)

export type TodoReasonTag = {
  key: 'convo.reason.approve' | 'convo.reason.question' | 'convo.reason.input' | 'convo.reason.error'
  tone: 'blocked' | 'failed'
}

// Classifies the concise right-aligned reason pill shown on rows in the
// "Needs you" group using existing live status data (no screen guessing).
// Normal exits are classified as idle (leaving "Needs you"); abnormal exits
// (non-zero exit code / signal / crash) stay in "Needs you" with the Error tag
// until viewed or marked read.
export function todoReasonOf(r: Pick<ConvoListRow, 'status' | 'liveStatus' | 'lastStatus' | 'lost' | 'reconnecting' | 'waitKind' | 'failed' | 'exitAbnormal'>): TodoReasonTag | null {
  if (r.lost || r.reconnecting) {
    if (isWaitingForUserRow(r as ConvoListRow)) {
      return { key: 'convo.reason.input', tone: 'blocked' }
    }
    return null
  }
  const st = r.liveStatus ?? r.status
  if (st === 'blocked') {
    switch (r.waitKind) {
      case 'approve':
      case 'plan':
      case 'confirm':
        return { key: 'convo.reason.approve', tone: 'blocked' }
      case 'question':
        return { key: 'convo.reason.question', tone: 'blocked' }
      default:
        return { key: 'convo.reason.input', tone: 'blocked' }
    }
  }
  if (st === 'done' && (r.failed || r.exitAbnormal)) {
    return { key: 'convo.reason.error', tone: 'failed' }
  }
  return null
}

export interface HostFilterChip {
  id: number
  name: string
  total: number
  blockedCount: number
  approvalCount: number
  questionCount: number
  inputCount: number
  unreadCount: number
  todoCount: number
  hasPending: boolean
}

export type PhoneStatusFilter = 'all' | 'waiting' | 'unseen'

export interface StatusFilterChipSpec {
  id: 'waiting' | 'unseen'
  count: number
  active: boolean
}

// Uniform visibility rule for both status filter chips ("Needs you" and
// "Unseen"): render a chip only when its count is > 0 or it is currently
// selected, so zero-count inactive chips never clutter the filter strip while
// an active filter remains visible and toggleable even if its count drops to 0.
export function buildStatusFilterChips(
  waitingCount: number,
  unseenCount: number,
  activeFilter: PhoneStatusFilter,
): StatusFilterChipSpec[] {
  const chips: StatusFilterChipSpec[] = []
  if (waitingCount > 0 || activeFilter === 'waiting') {
    chips.push({ id: 'waiting', count: waitingCount, active: activeFilter === 'waiting' })
  }
  if (unseenCount > 0 || activeFilter === 'unseen') {
    chips.push({ id: 'unseen', count: unseenCount, active: activeFilter === 'unseen' })
  }
  return chips
}

// Aggregates host filter chips for the agent list when sessions span multiple
// hosts. Uses the exact same waiting/unseen predicates (`isWaitingForUserRow`
// and `isUnseenDoneRow`) as the "Needs you" group, mobile waiting count, and
// top waiting banner so disconnected stale-blocked rows follow one consistent
// inclusion rule everywhere. Also distinguishes approval vs question vs generic
// input waits for accurate screen-reader announcements.
export function buildHostFilterChips(rows: readonly ConvoListRow[], liveKeys?: { has(key: string): boolean }): HostFilterChip[] {
  const keys = liveKeys ?? new Set(rows.map((r) => r.key))
  const byHost = new Map<number, HostFilterChip>()
  for (const r of rows) {
    if (typeof r.hostId !== 'number' || r.hostId <= 0 || !r.hostName) continue
    let chip = byHost.get(r.hostId)
    if (!chip) {
      chip = {
        id: r.hostId,
        name: r.hostName,
        total: 0,
        blockedCount: 0,
        approvalCount: 0,
        questionCount: 0,
        inputCount: 0,
        unreadCount: 0,
        todoCount: 0,
        hasPending: false,
      }
      byHost.set(r.hostId, chip)
    }
    chip.total++
    if (isWaitingForUserRow(r)) {
      chip.blockedCount++
      chip.todoCount++
      chip.hasPending = true
      const reason = todoReasonOf(r)
      if (reason?.key === 'convo.reason.approve') chip.approvalCount++
      else if (reason?.key === 'convo.reason.question') chip.questionCount++
      else chip.inputCount++
    } else if (isUnseenDoneRow(r, keys)) {
      chip.unreadCount++
      chip.todoCount++
      chip.hasPending = true
    }
  }
  if (byHost.size < 2) return []
  return [...byHost.values()].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }) || a.id - b.id)
}

export function hostFilterAriaKey(
  chip: Pick<HostFilterChip, 'blockedCount' | 'unreadCount' | 'hasPending'> &
    Partial<Pick<HostFilterChip, 'approvalCount' | 'questionCount' | 'inputCount'>>,
):
  | 'convo.hostFilter.hasApprovalAndUnread'
  | 'convo.hostFilter.hasApproval'
  | 'convo.hostFilter.hasQuestionAndUnread'
  | 'convo.hostFilter.hasQuestion'
  | 'convo.hostFilter.hasWaitingAndUnread'
  | 'convo.hostFilter.hasWaiting'
  | 'convo.hostFilter.hasUnread'
  | null {
  const approvals = chip.approvalCount ?? 0
  const questions = chip.questionCount ?? 0
  const inputs = chip.inputCount ?? 0
  if (approvals > 0) {
    return chip.unreadCount > 0 ? 'convo.hostFilter.hasApprovalAndUnread' : 'convo.hostFilter.hasApproval'
  }
  if (questions > 0) {
    return chip.unreadCount > 0 ? 'convo.hostFilter.hasQuestionAndUnread' : 'convo.hostFilter.hasQuestion'
  }
  if (inputs > 0) {
    return chip.unreadCount > 0 ? 'convo.hostFilter.hasWaitingAndUnread' : 'convo.hostFilter.hasWaiting'
  }
  if (chip.blockedCount > 0) {
    return chip.unreadCount > 0 ? 'convo.hostFilter.hasApprovalAndUnread' : 'convo.hostFilter.hasApproval'
  }
  if (chip.unreadCount > 0 || chip.hasPending) return 'convo.hostFilter.hasUnread'
  return null
}

// Returns waiting agents (unified with `isWaitingForUserRow`) other than the
// conversation currently viewed (and any conversation open in a side-by-side
// split), sorted by true waiting start time (newest wait first) so turn-start
// times never misorder agents that just began waiting.
export function otherWaitingAgents(
  rows: readonly ConvoListRow[],
  currentKey: string | null,
  splitKeys?: ReadonlySet<string>,
): ConvoListRow[] {
  const waiting: ConvoListRow[] = []
  for (const r of rows) {
    if (!isWaitingForUserRow(r)) continue
    if (currentKey !== null && r.key === currentKey) continue
    if (splitKeys?.has(r.key)) continue
    if (r.current || r.inSplit) continue
    waiting.push(r)
  }
  if (waiting.length <= 1) return waiting
  const waitAt = (r: ConvoListRow) => (r.waitingSince && r.waitingSince > 0 ? r.waitingSince : r.since ?? 0)
  return waiting.sort((a, b) => waitAt(b) - waitAt(a) || a.key.localeCompare(b.key))
}

// Formats the display title and disambiguation context for the top waiting
// banner. When multiple rows share the same title, appends host/workspace so
// both visual text and screen-reader labels distinguish the target.
export function waitingBannerTarget(
  target: Pick<ConvoListRow, 'key' | 'title' | 'where' | 'hostName'>,
  allRows: readonly Pick<ConvoListRow, 'key' | 'title'>[],
): { displayTitle: string; where: string; duplicate: boolean } {
  const norm = target.title.trim().toLowerCase()
  const duplicate = norm !== '' && allRows.some((r) => r.key !== target.key && r.title.trim().toLowerCase() === norm)
  const where = (target.where || target.hostName || '').trim()
  const displayTitle = duplicate && where ? `${target.title} · ${where}` : target.title
  return { displayTitle, where, duplicate }
}

// Group header count: for status buckets where a parent tree may pull idle/other
// members into the group ("todo", "working"), count only rows whose own status
// belongs to that bucket; for other groups ("pinned", "idle", "other", "project",
// "session"), count visible top-level rows (nestDepth !== 1) so folded children
// never inflate the header or disagree with foldAt / "N more".
export function groupHeaderCount(
  group: Pick<AgentGroup, 'kind' | 'rows'>,
  liveKeys: { has(key: string): boolean },
): number {
  if (group.kind === 'todo') return group.rows.filter((r) => isTodoRow(r, liveKeys)).length
  if (group.kind === 'working') return group.rows.filter(isWorkingRow).length
  return group.rows.filter((r) => r.nestDepth !== 1).length
}

// Slice a long collapsible status group (e.g. Idle / Other / Earlier) to at most
// `limit` top-level rows while keeping current/live-blocked rows visible. Both
// `long` and `restTopCount` ("N more") count top-level rows only so expanding
// reveals exactly `restTopCount` new top-level rows.
export function sliceFoldedGroup(
  all: ConvoListRow[],
  opts: {
    tree?: boolean
    labelKey?: I18nKey
    collapsed: boolean
    opened: boolean
    searching: boolean
    limit?: number
  },
): { visible: ConvoListRow[]; long: boolean; shut: boolean; restTopCount: number; folds: boolean } {
  const limit = opts.limit ?? foldAt
  const topAll = all.filter((r) => r.nestDepth !== 1).length
  const effectiveCollapsed = opts.collapsed && !opts.searching
  const long = !opts.tree && opts.labelKey !== undefined && FOLDED.includes(opts.labelKey) && topAll > limit && !opts.searching
  const shut = long && !opts.opened
  let visible: ConvoListRow[]
  if (effectiveCollapsed) {
    if (opts.labelKey === 'convo.group.exited') {
      const kept = new Set<string>()
      for (const r of all) {
        if (r.current || r.inSplit || isLiveBlocked(r)) {
          kept.add(r.key)
          if (r.nestedParentKey) kept.add(r.nestedParentKey)
        }
      }
      visible = all.filter((r) => kept.has(r.key))
    } else {
      visible = all.filter(isLiveBlocked)
    }
  } else if (shut) {
    const kept = new Set<string>()
    let topCount = 0
    for (const r of all) {
      if (r.nestDepth !== 1) {
        if (topCount < limit) {
          kept.add(r.key)
          topCount++
        }
      } else if (r.nestedParentKey && kept.has(r.nestedParentKey)) {
        kept.add(r.key)
      }
      if (r.current || isLiveBlocked(r)) {
        kept.add(r.key)
        if (r.nestedParentKey) kept.add(r.nestedParentKey)
      }
    }
    visible = all.filter((r) => kept.has(r.key))
  } else {
    visible = all
  }
  const topVisible = visible.filter((r) => r.nestDepth !== 1).length
  const restTopCount = Math.max(0, topAll - topVisible)
  const folds = !effectiveCollapsed && shut && restTopCount > 0
  return { visible, long, shut, restTopCount, folds }
}
// (Those pinned first, whatever their status; in no other group.)
export const pinned = (r: ConvoListRow) => r.pinned !== undefined
export const GROUPS: { name: I18nKey; of: (r: ConvoListRow) => boolean }[] = [
  { name: 'convo.group.pinned', of: pinned },
  { name: 'convo.group.todo', of: (r) => !pinned(r) && forYou(r) },
  { name: 'convo.group.working', of: (r) => !pinned(r) && working(r) },
  { name: 'convo.group.recent', of: (r) => !pinned(r) && !forYou(r) && !working(r) },
]

// Priority rank for "Smart" sort: blocked -> failed -> done (unseen, even with
// background work) -> working -> background running (idle) -> idle -> unknown.
function smartRank(r: ConvoListRow): number {
  if (isLiveBlocked(r)) return 0
  if (isDone(r) && r.bg !== 'stale' && r.failed) return 1
  if (isStaleBlocked(r) || isDone(r)) return 2
  if (groupStatus(r) === 'working') return 3
  if (working(r)) return 4
  if (groupStatus(r) === 'idle') return 5
  return 6
}

// The latest to change first; those of no known time last, as they were.
const byRecent = (rows: ConvoListRow[]) => rows.map((r, i) => [r, i] as const).sort(([a, i], [b, j]) => (b.since ?? 0) - (a.since ?? 0) || i - j).map(([r]) => r)

const byName = (rows: ConvoListRow[]) =>
  rows
    .map((r, i) => [r, i] as const)
    .sort(([a, i], [b, j]) => a.title.localeCompare(b.title, undefined, { numeric: true, sensitivity: 'base' }) || a.where.localeCompare(b.where, undefined, { numeric: true, sensitivity: 'base' }) || i - j)
    .map(([r]) => r)

const bySmart = (rows: ConvoListRow[]) =>
  rows
    .map((r, i) => [r, i] as const)
    .sort(([a, i], [b, j]) => smartRank(a) - smartRank(b) || (b.since ?? 0) - (a.since ?? 0) || i - j)
    .map(([r]) => r)

const byPinOrder = (rows: ConvoListRow[]) =>
  rows
    .map((r, i) => [r, i] as const)
    .sort(([a, i], [b, j]) => (a.pinned ?? Number.MAX_SAFE_INTEGER) - (b.pinned ?? Number.MAX_SAFE_INTEGER) || i - j)
    .map(([r]) => r)

export function sortRows(rows: ConvoListRow[], sort: SidebarSort = 'recent'): ConvoListRow[] {
  if (sort === 'smart') return bySmart(rows)
  if (sort === 'name') return byName(rows)
  return byRecent(rows)
}

// Stable child ordering under a parent: children waiting for the user
// (live-blocked) come first; the rest are ordered by creation time ascending
// so switching between working and idle never causes rows to jump around.
// Ties (identical or missing createdAt) break by stable row key (never input
// index, because upstream lists are pre-sorted by live status).
export function sortChildren(kids: ConvoListRow[]): ConvoListRow[] {
  return [...kids].sort((a, b) => {
    const ab = isLiveBlocked(a) ? 0 : 1
    const bb = isLiveBlocked(b) ? 0 : 1
    if (ab !== bb) return ab - bb
    const ac = a.createdAt && a.createdAt > 0 ? a.createdAt : Number.MAX_SAFE_INTEGER
    const bc = b.createdAt && b.createdAt > 0 ? b.createdAt : Number.MAX_SAFE_INTEGER
    if (ac !== bc) return ac - bc
    return a.key.localeCompare(b.key, undefined, { numeric: true })
  })
}

// Preserves the last-turn API failure marker across `done` -> `idle` (after the
// user views the failed agent) until the agent runs again or leaves failed
// state, so failed children are never miscounted as completed and stay counted
// as failed when folded. (Unread red-dot styling in agentStatusMark checks
// `done` separately.)
export function rowFailedOf(
  r: { lost?: boolean; reconnecting?: boolean; bg?: string; a: { failed?: string } },
  st: string,
): string | undefined {
  return (!r.lost && !r.reconnecting && r.bg !== 'stale' && (st === 'done' || st === 'idle') && r.a.failed) || undefined
}

// Idle/ended child row folding under an expanded parent: ALL seen idle
// (including viewed failed) non-current, non-split, non-pinned, non-working,
// non-blocked subagent children and ALL ended (including failed, non-open)
// background tasks fold immediately into one expandable row (keep 0 outside),
// surfacing failure counts on the fold row. Unseen finished (`done`, including
// unseen failed) subagent rows stay visible outside the fold until viewed.
export const IDLE_CHILDREN_KEEP = 0

export const idleFoldKey = (parentKey: string) => `idle-fold:${parentKey}`

export function isFoldableIdleChild(r: ConvoListRow): boolean {
  if (r.current || r.inSplit || pinned(r)) return false
  if (isLiveBlocked(r) || isStaleBlocked(r)) return false
  if (working(r) || hasRunningBgWork(r)) return false
  return groupStatus(r) === 'idle'
}

// Children kept visible beneath a collapsed parent: current, in-split,
// waiting for the user (live-blocked), actively working (matching the parent
// working-indicator predicate), or finished-and-unseen (`done`, including
// unseen failed turns). Seen idle children stay hidden until expanded.
export function showWhenParentCollapsed(r: ConvoListRow): boolean {
  return (
    r.current ||
    !!r.inSplit ||
    isLiveBlocked(r) ||
    r.status === 'working' ||
    !!r.cmds ||
    hasRunningBgWork(r) ||
    isDone(r)
  )
}

const rowFoldRecency = (r: ConvoListRow): number =>
  r.since && r.since > 0 ? r.since : r.createdAt && r.createdAt > 0 ? r.createdAt : 0

const taskFoldRecency = (t: RowTask): number =>
  t.endedAt && t.endedAt > 0 ? t.endedAt : t.since && t.since > 0 ? t.since : 0

function pickNewestFoldableIndices(foldables: readonly { index: number; recency: number }[], keep: number): Set<number> {
  if (keep <= 0) return new Set<number>()
  const ranked = [...foldables].sort((a, b) => b.recency - a.recency || b.index - a.index)
  const kept = new Set<number>()
  for (let i = 0; i < Math.min(keep, ranked.length); i++) kept.add(ranked[i].index)
  return kept
}

export function splitIdleChildren(
  kids: readonly ConvoListRow[],
  expanded: boolean,
): { visible: ConvoListRow[]; folded: ConvoListRow[]; foldableCount: number } {
  const foldables: { index: number; recency: number }[] = []
  for (let i = 0; i < kids.length; i++) {
    if (isFoldableIdleChild(kids[i])) foldables.push({ index: i, recency: rowFoldRecency(kids[i]) })
  }
  const foldableCount = foldables.length
  if (expanded || foldableCount <= IDLE_CHILDREN_KEEP) {
    return { visible: [...kids], folded: [], foldableCount }
  }
  const keepIdx = pickNewestFoldableIndices(foldables, IDLE_CHILDREN_KEEP)
  const visible: ConvoListRow[] = []
  const folded: ConvoListRow[] = []
  for (let i = 0; i < kids.length; i++) {
    const k = kids[i]
    if (!isFoldableIdleChild(k) || keepIdx.has(i)) visible.push(k)
    else folded.push(k)
  }
  return { visible, folded, foldableCount }
}

// Unified child entry merging real subagent rows and background child tasks
// (CLI subagents and background commands) into the same sortChildren ordering:
// live-blocked rows first, then creation time ascending, then stable key.
export type ChildRowEntry =
  | { kind: 'row'; row: ConvoListRow }
  | { kind: 'task'; task: RowTask }

function childEntrySortKey(e: ChildRowEntry): string {
  return e.kind === 'row' ? 'r:' + e.row.key : 't:' + e.task.kind + ':' + (e.task.agent ?? '') + ':' + e.task.id
}

export function mergeAndSortChildren(kids: readonly ConvoListRow[], tasks: readonly RowTask[]): ChildRowEntry[] {
  const combined: ChildRowEntry[] = [
    ...kids.map((row): ChildRowEntry => ({ kind: 'row', row })),
    ...tasks.map((task): ChildRowEntry => ({ kind: 'task', task })),
  ]
  return combined.sort((a, b) => {
    const ab = a.kind === 'row' && isLiveBlocked(a.row) ? 0 : 1
    const bb = b.kind === 'row' && isLiveBlocked(b.row) ? 0 : 1
    if (ab !== bb) return ab - bb
    const ac = a.kind === 'row'
      ? (a.row.createdAt && a.row.createdAt > 0 ? a.row.createdAt : Number.MAX_SAFE_INTEGER)
      : (a.task.since && a.task.since > 0 ? a.task.since : Number.MAX_SAFE_INTEGER)
    const bc = b.kind === 'row'
      ? (b.row.createdAt && b.row.createdAt > 0 ? b.row.createdAt : Number.MAX_SAFE_INTEGER)
      : (b.task.since && b.task.since > 0 ? b.task.since : Number.MAX_SAFE_INTEGER)
    if (ac !== bc) return ac - bc
    return childEntrySortKey(a).localeCompare(childEntrySortKey(b), undefined, { numeric: true })
  })
}

export interface IdleFoldOpts {
  /** Task IDs currently opened in the side panel (BgPanel / SubPanel) that must not be folded. */
  openTaskIds?: ReadonlySet<string> | readonly string[]
}

function toTaskIdSet(ids?: ReadonlySet<string> | readonly string[]): ReadonlySet<string> | undefined {
  if (!ids) return undefined
  if (Array.isArray(ids)) return ids.length > 0 ? new Set(ids) : undefined
  return (ids as ReadonlySet<string>).size > 0 ? (ids as ReadonlySet<string>) : undefined
}

export const isFoldableChildEntry = (e: ChildRowEntry, openTaskIds?: ReadonlySet<string> | readonly string[]): boolean =>
  e.kind === 'row' ? isFoldableIdleChild(e.row) : isFoldableIdleTask(e.task, openTaskIds)

export function isFailedTask(x: RowTask): boolean {
  return x.live === false && (x.status === 'failed' || (x.code !== undefined && x.code !== 0))
}

export function isFailedChildEntry(e: ChildRowEntry): boolean {
  return e.kind === 'task' ? isFailedTask(e.task) : !e.row.lost && !e.row.reconnecting && !!e.row.failed
}

const childEntryFoldRecency = (e: ChildRowEntry): number =>
  e.kind === 'row' ? rowFoldRecency(e.row) : taskFoldRecency(e.task)

const isCmdChildEntry = (e: ChildRowEntry): boolean => e.kind === 'task' && e.task.kind === 'cmd'
const isEndedTaskAgentEntry = (e: ChildRowEntry): boolean => e.kind === 'task' && e.task.kind === 'agent'

export function idleFoldLabelKey(
  cmdCount: number,
  agentCount: number,
  expanded: boolean,
  endedTaskAgentCount = 0,
): I18nKey {
  const total = cmdCount + agentCount + endedTaskAgentCount
  if (cmdCount > 0 && agentCount === 0 && endedTaskAgentCount === 0) {
    if (expanded) return 'convo.lineage.idleFoldCmdsLess'
    return total === 1 ? 'convo.lineage.idleFoldCmds1' : 'convo.lineage.idleFoldCmds'
  }
  if (endedTaskAgentCount > 0 || (cmdCount > 0 && agentCount > 0)) {
    if (expanded) return 'convo.lineage.idleFoldMixedLess'
    return total === 1 ? 'convo.lineage.idleFoldMixed1' : 'convo.lineage.idleFoldMixed'
  }
  if (expanded) return 'convo.lineage.idleFoldLess'
  return total === 1 ? 'convo.lineage.idleFold1' : 'convo.lineage.idleFold'
}

export type IdleFoldTranslator = (key: I18nKey, params?: Record<string, string | number>) => string

export interface IdleFoldLabel {
  main: string
  failed?: string
  ariaLabel: string
}

export function formatIdleFoldLabel(
  cmdCount: number,
  agentCount: number,
  expanded: boolean,
  tr: IdleFoldTranslator,
  endedTaskAgentCount = 0,
  failedCount = 0,
): IdleFoldLabel {
  const total = cmdCount + agentCount + endedTaskAgentCount
  if (total <= 0) return { main: '', ariaLabel: '' }
  const failed = Math.max(0, Math.min(failedCount, total))
  const kind: 'cmds' | 'mixed' | 'agents' =
    cmdCount > 0 && agentCount === 0 && endedTaskAgentCount === 0
      ? 'cmds'
      : endedTaskAgentCount > 0 || (cmdCount > 0 && agentCount > 0)
        ? 'mixed'
        : 'agents'

  if (expanded) {
    let key: I18nKey
    if (failed === total) {
      if (kind === 'cmds') key = total === 1 ? 'convo.lineage.idleFoldCmdsFailedLess1' : 'convo.lineage.idleFoldCmdsFailedLess'
      else if (kind === 'mixed') key = total === 1 ? 'convo.lineage.idleFoldMixedFailedLess1' : 'convo.lineage.idleFoldMixedFailedLess'
      else key = total === 1 ? 'convo.lineage.idleFoldSubsFailedLess1' : 'convo.lineage.idleFoldSubsFailedLess'
    } else if (kind === 'agents' && failed > 0) {
      key = 'convo.lineage.idleFoldSubsEndedLess'
    } else {
      key = idleFoldLabelKey(cmdCount, agentCount, true, endedTaskAgentCount)
    }
    const main = tr(key)
    return { main, ariaLabel: main }
  }

  if (failed === 0) {
    const main = tr(idleFoldLabelKey(cmdCount, agentCount, false, endedTaskAgentCount), { n: total })
    return { main, ariaLabel: main }
  }

  if (failed === total) {
    let key: I18nKey
    if (kind === 'cmds') key = total === 1 ? 'convo.lineage.idleFoldCmdsFailed1' : 'convo.lineage.idleFoldCmdsFailed'
    else if (kind === 'mixed') key = total === 1 ? 'convo.lineage.idleFoldMixedFailed1' : 'convo.lineage.idleFoldMixedFailed'
    else key = total === 1 ? 'convo.lineage.idleFoldSubsFailed1' : 'convo.lineage.idleFoldSubsFailed'
    const failedText = tr(key, { n: total })
    return { main: '', failed: failedText, ariaLabel: failedText }
  }

  const baseKey: I18nKey =
    kind === 'cmds'
      ? 'convo.lineage.idleFoldCmds'
      : kind === 'mixed'
        ? 'convo.lineage.idleFoldMixed'
        : 'convo.lineage.idleFoldSubsEnded'
  const main = tr(baseKey, { n: total }) + tr('convo.lineage.idleFoldFailSep')
  const failedKey: I18nKey =
    kind === 'cmds' ? 'convo.lineage.idleFoldCmdsFailedPart' : 'convo.lineage.idleFoldItemsFailedPart'
  const failedText = tr(failedKey, { n: failed })
  return { main, failed: failedText, ariaLabel: main + failedText }
}

export function splitIdleChildEntries(
  entries: readonly ChildRowEntry[],
  expanded: boolean,
  opts?: IdleFoldOpts,
): {
  visible: ChildRowEntry[]
  folded: ChildRowEntry[]
  foldedCount: number
  foldedCmdCount: number
  foldedAgentCount: number
  foldedTaskAgentCount: number
  foldedFailedCount: number
  collapsibleCmdCount: number
  collapsibleAgentCount: number
  collapsibleTaskAgentCount: number
  collapsibleFailedCount: number
  foldableCount: number
  foldableCmdCount: number
  foldableAgentCount: number
  foldableTaskAgentCount: number
  foldableFailedCount: number
} {
  const openSet = toTaskIdSet(opts?.openTaskIds)
  const foldables: { index: number; recency: number }[] = []
  let foldableCmdCount = 0
  let foldableAgentCount = 0
  let foldableTaskAgentCount = 0
  let foldableFailedCount = 0
  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (!isFoldableChildEntry(e, openSet)) continue
    foldables.push({ index: i, recency: childEntryFoldRecency(e) })
    if (isCmdChildEntry(e)) foldableCmdCount++
    else if (isEndedTaskAgentEntry(e)) foldableTaskAgentCount++
    else foldableAgentCount++
    if (isFailedChildEntry(e)) foldableFailedCount++
  }
  const foldableCount = foldables.length
  if (foldableCount <= IDLE_CHILDREN_KEEP) {
    return {
      visible: [...entries],
      folded: [],
      foldedCount: 0,
      foldedCmdCount: 0,
      foldedAgentCount: 0,
      foldedTaskAgentCount: 0,
      foldedFailedCount: 0,
      collapsibleCmdCount: 0,
      collapsibleAgentCount: 0,
      collapsibleTaskAgentCount: 0,
      collapsibleFailedCount: 0,
      foldableCount,
      foldableCmdCount,
      foldableAgentCount,
      foldableTaskAgentCount,
      foldableFailedCount,
    }
  }
  const keepIdx = pickNewestFoldableIndices(foldables, IDLE_CHILDREN_KEEP)
  const visible: ChildRowEntry[] = []
  const folded: ChildRowEntry[] = []
  // Expanded finished items go after the live ones (just above the collapse
  // row), most recently finished first, so working rows stay on top.
  const opened: ChildRowEntry[] = []
  let collapsibleCmdCount = 0
  let collapsibleAgentCount = 0
  let collapsibleTaskAgentCount = 0
  let collapsibleFailedCount = 0
  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (!isFoldableChildEntry(e, openSet) || keepIdx.has(i)) {
      visible.push(e)
    } else {
      if (isCmdChildEntry(e)) collapsibleCmdCount++
      else if (isEndedTaskAgentEntry(e)) collapsibleTaskAgentCount++
      else collapsibleAgentCount++
      if (isFailedChildEntry(e)) collapsibleFailedCount++
      if (!expanded) folded.push(e)
      else opened.push(e)
    }
  }
  if (opened.length) {
    const recency = new Map(opened.map((e) => [e, childEntryFoldRecency(e)]))
    opened.sort((a, b) => (recency.get(b) ?? 0) - (recency.get(a) ?? 0) || childEntrySortKey(a).localeCompare(childEntrySortKey(b), undefined, { numeric: true }))
    visible.push(...opened)
  }
  return {
    visible,
    folded,
    foldedCount: folded.length,
    foldedCmdCount: expanded ? 0 : collapsibleCmdCount,
    foldedAgentCount: expanded ? 0 : collapsibleAgentCount,
    foldedTaskAgentCount: expanded ? 0 : collapsibleTaskAgentCount,
    foldedFailedCount: expanded ? 0 : collapsibleFailedCount,
    collapsibleCmdCount,
    collapsibleAgentCount,
    collapsibleTaskAgentCount,
    collapsibleFailedCount,
    foldableCount,
    foldableCmdCount,
    foldableAgentCount,
    foldableTaskAgentCount,
    foldableFailedCount,
  }
}

// Ended background child tasks (live === false), including failed ones, fold
// immediately once finished, except tasks currently opened in the detail panel.
export function isFoldableIdleTask(x: RowTask, openTaskIds?: ReadonlySet<string> | readonly string[]): boolean {
  if (x.live !== false) return false
  const openSet = toTaskIdSet(openTaskIds)
  if (openSet?.has(x.id)) return false
  return true
}

export function splitIdleChildRows(
  kids: readonly ConvoListRow[],
  tasks: readonly RowTask[],
  expanded: boolean,
  opts?: IdleFoldOpts,
): { visibleTasks: RowTask[]; visibleKids: ConvoListRow[]; foldedCount: number; foldedFailedCount: number; foldableCount: number } {
  const entries: ChildRowEntry[] = [
    ...tasks.map((task): ChildRowEntry => ({ kind: 'task', task })),
    ...kids.map((row): ChildRowEntry => ({ kind: 'row', row })),
  ]
  const res = splitIdleChildEntries(entries, expanded, opts)
  const visibleTasks: RowTask[] = []
  const visibleKids: ConvoListRow[] = []
  for (const e of res.visible) {
    if (e.kind === 'task') visibleTasks.push(e.task)
    else visibleKids.push(e.row)
  }
  return {
    visibleTasks,
    visibleKids,
    foldedCount: res.foldedCount,
    foldedFailedCount: res.foldedFailedCount,
    foldableCount: res.foldableCount,
  }
}

// A subagent counted as finished: not waiting, not working, not failed.
export function isChildCompleted(r: ConvoListRow): boolean {
  if (isLiveBlocked(r) || isStaleBlocked(r)) return false
  if (working(r) || hasRunningBgWork(r)) return false
  if (r.failed) return false
  const st = groupStatus(r)
  return st === 'done' || st === 'idle'
}

// A group's rows in their order: the latest to change first (those waiting
// before those done, in the first). Kept for status-mode callers and tests.
export const inGroup = (g: (typeof GROUPS)[number], rows: ConvoListRow[], opts?: OrderOpts) => {
  const sort = opts?.sort ?? 'recent'
  const filtered = rows.filter(g.of)
  if (g.name === 'convo.group.pinned' && opts?.pinFixed) return byPinOrder(filtered)
  const of = sortRows(filtered, sort)
  return g.name === 'convo.group.todo' ? [...of.filter(isLiveBlocked), ...of.filter((r) => !isLiveBlocked(r))] : of
}

// Normalize a working directory path for grouping (trim trailing slashes; collapse home dirs to "~").
export function normalizeProjectPath(cwd?: string): string {
  const s = (cwd ?? '').trim().replace(/\/+$/, '')
  if (!s) return ''
  if (/^(?:\/home\/[^/]+|\/Users\/[^/]+|\/root|~)$/.test(s)) return '~'
  return s
}

// Build short, disambiguated display labels for a set of normalized project paths.
// e.g. ["/work/a/web", "/work/b/web", "/work/corral"] -> {"/work/a/web": "a/web", "/work/b/web": "b/web", "/work/corral": "corral"}.
export function projectLabels(paths: string[]): Map<string, string> {
  const uniq = [...new Set(paths.filter(Boolean))]
  const baseOf = (p: string) => (p === '~' ? '~' : p.slice(p.lastIndexOf('/') + 1) || p)
  const counts = new Map<string, number>()
  for (const p of uniq) {
    const b = baseOf(p)
    counts.set(b, (counts.get(b) ?? 0) + 1)
  }
  const out = new Map<string, string>()
  for (const p of uniq) {
    const b = baseOf(p)
    if ((counts.get(b) ?? 0) <= 1 || p === '~') {
      out.set(p, b)
      continue
    }
    const parts = p.split('/').filter(Boolean)
    out.set(p, parts.length >= 2 ? parts.slice(-2).join('/') : b)
  }
  return out
}

// Flatten a bucket's eligible parent-child edges to visual depth 1.
// Non-nestable edges (missing parent in this bucket, self-loops, cycles) are
// already cut because only edges whose parent exists inside `bucketRows` are
// kept before tree flattening (e.g. A(proj X) -> B(proj Y) -> C(proj Y) cuts
// A->B so C nests cleanly under B inside proj Y, while B carries a subtle
// `crossParentTitle: A.title` hint).
interface NestedForest {
  rows: ConvoListRow[]
  trees: { root: ConvoListRow; children: ConvoListRow[]; maxSince: number; bestRank: number }[]
}

function projectNestedBucket(
  bucketRows: ConvoListRow[],
  allByKey: Map<string, ConvoListRow>,
  sort: SidebarSort,
  nestChildren: boolean,
): NestedForest {
  if (!nestChildren || !bucketRows.length) {
    const sorted = sortRows(bucketRows, sort).map((r) => stripNestMeta(r, allByKey, false))
    return {
      rows: sorted,
      trees: sorted.map((r) => ({ root: r, children: [], maxSince: r.since ?? 0, bestRank: smartRank(r) })),
    }
  }

  const inBucket = new Map<string, ConvoListRow>()
  for (const r of bucketRows) inBucket.set(r.key, r)

  // Step 1: Build clean parent pointers ONLY for edges strictly inside this bucket.
  const localParent = new Map<string, string>()
  for (const r of bucketRows) {
    if (r.parentKey && r.parentKey !== r.key && inBucket.has(r.parentKey)) {
      localParent.set(r.key, r.parentKey)
    }
  }

  // Step 2: Resolve each node to its cycle-free root inside this bucket.
  const rootOf = new Map<string, string>()
  const directParentOf = new Map<string, string>()
  for (const r of bucketRows) {
    let cur = r.key
    const seen = new Set<string>([cur])
    let root = cur
    let steps = 0
    while (localParent.has(cur) && steps < 16) {
      const next = localParent.get(cur)!
      if (seen.has(next)) {
        // Cycle: break by treating r as a root.
        root = r.key
        break
      }
      seen.add(next)
      root = next
      cur = next
      steps++
    }
    if (root !== r.key) {
      rootOf.set(r.key, root)
      directParentOf.set(r.key, localParent.get(r.key)!)
    }
  }

  const childrenByRoot = new Map<string, ConvoListRow[]>()
  const roots: ConvoListRow[] = []
  for (const r of bucketRows) {
    const root = rootOf.get(r.key)
    if (root) {
      const list = childrenByRoot.get(root) ?? []
      list.push(r)
      childrenByRoot.set(root, list)
    } else {
      roots.push(r)
    }
  }

  // Build tree entries with aggregated sort keys (so an idle parent with an active
  // child stays ordered near recent/smart activity).
  const trees = roots.map((root, idx) => {
    const rawKids = sortChildren(childrenByRoot.get(root.key) ?? [])
    const kids = rawKids.map((kid): ConvoListRow => {
      const directKey = directParentOf.get(kid.key)
      const viaParentTitle = directKey && directKey !== root.key ? inBucket.get(directKey)?.title : undefined
      return {
        ...kid,
        nestDepth: 1,
        nestedParentKey: root.key,
        viaParentTitle,
        crossParentTitle: undefined,
        childKeys: undefined,
      }
    })
    const crossParent = root.parentKey && !localParent.has(root.key) ? allByKey.get(root.parentKey)?.title : undefined
    const rootProj: ConvoListRow = {
      ...root,
      nestDepth: 0,
      nestedParentKey: undefined,
      viaParentTitle: undefined,
      crossParentTitle: crossParent,
      childKeys: kids.length ? kids.map((k) => k.key) : undefined,
    }
    let maxSince = rootProj.since ?? 0
    let bestRank = smartRank(rootProj)
    for (const k of kids) {
      if ((k.since ?? 0) > maxSince) maxSince = k.since ?? 0
      const rank = smartRank(k)
      if (rank < bestRank) bestRank = rank
    }
    return { root: rootProj, children: kids, maxSince, bestRank, idx }
  })

  trees.sort((a, b) => {
    if (sort === 'name') {
      return (
        a.root.title.localeCompare(b.root.title, undefined, { numeric: true, sensitivity: 'base' }) ||
        a.root.where.localeCompare(b.root.where, undefined, { numeric: true, sensitivity: 'base' }) ||
        a.idx - b.idx
      )
    }
    if (sort === 'smart') {
      return a.bestRank - b.bestRank || b.maxSince - a.maxSince || a.idx - b.idx
    }
    return b.maxSince - a.maxSince || a.idx - b.idx
  })

  const flat: ConvoListRow[] = []
  for (const t of trees) {
    flat.push(t.root, ...t.children)
  }
  return { rows: flat, trees }
}

function stripNestMeta(r: ConvoListRow, allByKey: Map<string, ConvoListRow>, showCross: boolean): ConvoListRow {
  const crossParentTitle = showCross && r.parentKey ? allByKey.get(r.parentKey)?.title : undefined
  if (
    r.nestDepth === undefined &&
    r.nestedParentKey === undefined &&
    r.viaParentTitle === undefined &&
    r.crossParentTitle === crossParentTitle &&
    r.childKeys === undefined
  ) {
    return r
  }
  return {
    ...r,
    nestDepth: undefined,
    nestedParentKey: undefined,
    viaParentTitle: undefined,
    crossParentTitle,
    childKeys: undefined,
  }
}

// Build the ordered list of groups for the sidebar / phone list / keyboard switcher.
// Real-time blocked agents (liveStatus ?? status === 'blocked') always surface in
// an uncollapsible top "Needs you" group (or stay unhidden inside Pinned), never
// buried inside collapsed parents or folders.
export function buildAgentGroups(rows: ConvoListRow[], opts: OrderOpts = {}): AgentGroup[] {
  const groupMode = opts.group ?? 'status'
  const sort = opts.sort ?? 'recent'
  const pinFixed = !!opts.pinFixed
  const nestChildren = opts.nestChildren ?? true

  const allByKey = new Map<string, ConvoListRow>()
  for (const r of rows) allByKey.set(r.key, r)
  const liveParentKeys = new Set<string>(opts.allKeys ? (opts.allKeys instanceof Set ? opts.allKeys : opts.allKeys) : [])
  for (const r of rows) liveParentKeys.add(r.key)

  const out: AgentGroup[] = []

  // 1. Pinned group (independent manual order; blocked pinned rows are protected in UI).
  // When nestChildren is enabled, ALL unpinned descendants of a pinned parent
  // (including live-blocked ones waiting for approval) stay nested directly
  // underneath their nearest pinned ancestor inside Pinned so subagents are
  // never ripped out of their parent's tree into "For you". Collapsed parents
  // and collapsed Pinned groups still surface live-blocked children in place.
  const pinnedRows = rows.filter(pinned)
  const pinnedKeys = new Set(pinnedRows.map((r) => r.key))
  const unpinned = rows.filter((r) => !pinned(r))

  const pinnedChildKeys = new Set<string>()
  const pinnedChildrenByRoot = new Map<string, ConvoListRow[]>()
  if (nestChildren && pinnedRows.length && unpinned.length) {
    const unpinnedByKey = new Map<string, ConvoListRow>()
    for (const r of unpinned) unpinnedByKey.set(r.key, r)

    for (const r of unpinned) {
      let curKey = r.parentKey
      const seen = new Set<string>([r.key])
      let steps = 0
      let pinnedAnc: string | undefined
      while (curKey && steps < 16) {
        if (seen.has(curKey)) break
        seen.add(curKey)
        if (pinnedKeys.has(curKey)) {
          pinnedAnc = curKey
          break
        }
        const up = unpinnedByKey.get(curKey)
        if (!up) break
        curKey = up.parentKey
        steps++
      }
      if (pinnedAnc) {
        pinnedChildKeys.add(r.key)
        const list = pinnedChildrenByRoot.get(pinnedAnc) ?? []
        list.push(r)
        pinnedChildrenByRoot.set(pinnedAnc, list)
      }
    }
  }

  if (pinnedRows.length) {
    const pBase = pinFixed ? byPinOrder(pinnedRows) : sortRows(pinnedRows, sort)
    const pProjected: ConvoListRow[] = []
    for (const p of pBase) {
      const rawKids = nestChildren ? sortChildren(pinnedChildrenByRoot.get(p.key) ?? []) : []
      const kids = rawKids.map((kid): ConvoListRow => ({
        ...kid,
        nestDepth: 1,
        nestedParentKey: p.key,
        viaParentTitle: kid.parentKey && kid.parentKey !== p.key ? allByKey.get(kid.parentKey)?.title : undefined,
        crossParentTitle: undefined,
        childKeys: undefined,
      }))
      const crossParent = nestChildren && p.parentKey ? allByKey.get(p.parentKey)?.title : undefined
      pProjected.push({
        ...p,
        nestDepth: kids.length ? 0 : undefined,
        nestedParentKey: undefined,
        viaParentTitle: undefined,
        crossParentTitle: crossParent,
        childKeys: kids.length ? kids.map((k) => k.key) : undefined,
      })
      for (const k of kids) pProjected.push(k)
    }
    out.push({
      id: 'convo.group.pinned',
      labelKey: 'convo.group.pinned',
      kind: 'pinned',
      rows: pProjected,
      headerCount: groupHeaderCount({ kind: 'pinned', rows: pProjected }, liveParentKeys),
      collapsible: true,
      ...groupCounts(pProjected, liveParentKeys),
    })
  }

  const remaining = pinnedChildKeys.size ? unpinned.filter((r) => !pinnedChildKeys.has(r.key)) : unpinned

  if (groupMode === 'status') {
    if (!nestChildren) {
      // Flat Status-mode behavior; normal subagent completion does not enter "For you",
      // while unread abnormal exits ALWAYS surface in "For you" (never buried in collapsed Exited).
      const doneForYou = (r: ConvoListRow) =>
        (isStaleBlocked(r) || (isDone(r) && (!isLiveSubagent(r, liveParentKeys) || isUnreadAbnormalExit(r)))) && !working(r)
      const blockedRows = sortRows(remaining.filter(isLiveBlocked), sort).map((r) => stripNestMeta(r, allByKey, false))
      const nonBlocked = remaining.filter((r) => !isLiveBlocked(r))
      const doneRows = sortRows(nonBlocked.filter(doneForYou), sort).map((r) => stripNestMeta(r, allByKey, false))
      const todoRows = [...blockedRows, ...doneRows]
      if (todoRows.length) {
        out.push({ id: 'convo.group.todo', labelKey: 'convo.group.todo', kind: 'todo', rows: todoRows, headerCount: groupHeaderCount({ kind: 'todo', rows: todoRows }, liveParentKeys), collapsible: false, ...groupCounts(todoRows, liveParentKeys) })
      }
      const workRows = sortRows(nonBlocked.filter(working), sort).map((r) => stripNestMeta(r, allByKey, false))
      if (workRows.length) {
        out.push({ id: 'convo.group.working', labelKey: 'convo.group.working', kind: 'working', rows: workRows, headerCount: groupHeaderCount({ kind: 'working', rows: workRows }, liveParentKeys), collapsible: true, ...groupCounts(workRows, liveParentKeys) })
      }
      const recentRows = sortRows(nonBlocked.filter((r) => !doneForYou(r) && !working(r)), sort).map((r) => stripNestMeta(r, allByKey, false))
      const exited = recentRows.filter((r) => !!r.exited)
      const nonExited = recentRows.filter((r) => !r.exited)
      const idle = nonExited.filter(isIdleMember)
      const other = nonExited.filter((p) => !isIdleMember(p))
      if (idle.length) out.push({ id: 'convo.group.idle', labelKey: 'convo.group.idle', kind: 'idle', rows: idle, headerCount: groupHeaderCount({ kind: 'idle', rows: idle }, liveParentKeys), collapsible: true, ...groupCounts(idle, liveParentKeys) })
      if (exited.length) out.push({ id: EXITED_GROUP_ID, labelKey: 'convo.group.exited', kind: 'exited', rows: exited, headerCount: groupHeaderCount({ kind: 'exited', rows: exited }, liveParentKeys), collapsible: true, defaultCollapsed: true, ...groupCounts(exited, liveParentKeys) })
      if (other.length) out.push({ id: 'convo.group.other', labelKey: 'convo.group.other', kind: 'other', rows: other, headerCount: groupHeaderCount({ kind: 'other', rows: other }, liveParentKeys), collapsible: true, ...groupCounts(other, liveParentKeys) })
      return out
    }

    // Nested Status mode: build parent-child trees over all remaining unpinned rows
    // (including live-blocked children) so a subagent waiting for approval stays
    // attached to its parent tree in "For you" instead of being detached from it.
    // Subagent completion no longer pulls the whole tree into "For you" (even
    // when a search filter excludes the parent row).
    const forest = projectNestedBucket(remaining, allByKey, sort, true)
    const blockedTrees: ConvoListRow[] = []
    const doneTrees: ConvoListRow[] = []
    const workTrees: ConvoListRow[] = []
    const idleTrees: ConvoListRow[] = []
    const exitedTrees: ConvoListRow[] = []
    const otherTrees: ConvoListRow[] = []

    for (const t of forest.trees) {
      const members = [t.root, ...t.children]
      const hasBlocked = members.some(isLiveBlocked)
      const hasUnreadAbnormal = members.some(isUnreadAbnormalExit)
      const hasDone =
        ((isStaleBlocked(t.root) || (isDone(t.root) && !isLiveSubagent(t.root, liveParentKeys))) && !working(t.root)) ||
        hasUnreadAbnormal
      const hasWorking = members.some(working)
      const hasUnreadMember = members.some(isDone)
      const isExitedTree = !!t.root.exited && !hasUnreadMember
      const hasIdle = members.some(isIdleMember)
      if (hasBlocked) blockedTrees.push(...members)
      else if (hasDone) doneTrees.push(...members)
      else if (hasWorking) workTrees.push(...members)
      else if (isExitedTree) exitedTrees.push(...members)
      else if (hasIdle) idleTrees.push(...members)
      else otherTrees.push(...members)
    }

    const todoRows = [...blockedTrees, ...doneTrees]
    if (todoRows.length) {
      out.push({ id: 'convo.group.todo', labelKey: 'convo.group.todo', kind: 'todo', rows: todoRows, headerCount: groupHeaderCount({ kind: 'todo', rows: todoRows }, liveParentKeys), collapsible: false, ...groupCounts(todoRows, liveParentKeys) })
    }
    if (workTrees.length) {
      out.push({ id: 'convo.group.working', labelKey: 'convo.group.working', kind: 'working', rows: workTrees, headerCount: groupHeaderCount({ kind: 'working', rows: workTrees }, liveParentKeys), collapsible: true, ...groupCounts(workTrees, liveParentKeys) })
    }
    if (idleTrees.length) {
      out.push({ id: 'convo.group.idle', labelKey: 'convo.group.idle', kind: 'idle', rows: idleTrees, headerCount: groupHeaderCount({ kind: 'idle', rows: idleTrees }, liveParentKeys), collapsible: true, ...groupCounts(idleTrees, liveParentKeys) })
    }
    if (exitedTrees.length) {
      out.push({ id: EXITED_GROUP_ID, labelKey: 'convo.group.exited', kind: 'exited', rows: exitedTrees, headerCount: groupHeaderCount({ kind: 'exited', rows: exitedTrees }, liveParentKeys), collapsible: true, defaultCollapsed: true, ...groupCounts(exitedTrees, liveParentKeys) })
    }
    if (otherTrees.length) {
      out.push({ id: 'convo.group.other', labelKey: 'convo.group.other', kind: 'other', rows: otherTrees, headerCount: groupHeaderCount({ kind: 'other', rows: otherTrees }, liveParentKeys), collapsible: true, ...groupCounts(otherTrees, liveParentKeys) })
    }
    return out
  }

  // Project / Session modes:
  // Top-level blocked rows (or blocked rows whose parent is in a different bucket)
  // surface in "For you"; blocked subagents whose parent lives in the same bucket
  // stay nested under their parent (and remain visible even if the bucket/parent is collapsed).
  const isProject = groupMode === 'project'
  const bucketKeyOf = (r: ConvoListRow) => {
    const rawKey = isProject ? (r.projectKey ?? '') : (r.sessionGroupKey || r.sessionGroup || '')
    return rawKey || '__other__'
  }
  const remByKey = new Map<string, ConvoListRow>()
  for (const r of remaining) remByKey.set(r.key, r)
  const staysNestedInBucket = (r: ConvoListRow): boolean => {
    if (!nestChildren || !r.parentKey) return false
    const bKey = bucketKeyOf(r)
    let curKey: string | undefined = r.parentKey
    const seen = new Set<string>([r.key])
    let steps = 0
    while (curKey && steps < 16) {
      if (seen.has(curKey)) return false
      seen.add(curKey)
      const up = remByKey.get(curKey)
      if (!up || bucketKeyOf(up) !== bKey) return false
      if (!up.parentKey) return true
      curKey = up.parentKey
      steps++
    }
    return true
  }
  const blockedRows = sortRows(
    remaining.filter((r) => isLiveBlocked(r) && !staysNestedInBucket(r)),
    sort,
  ).map((r) => stripNestMeta(r, allByKey, nestChildren))
  const blockedTopKeys = new Set(blockedRows.map((r) => r.key))
  const nonBlocked = remaining.filter((r) => !blockedTopKeys.has(r.key))

  if (blockedRows.length) {
    out.push({
      id: 'convo.group.todo',
      labelKey: 'convo.group.todo',
      kind: 'todo',
      rows: blockedRows,
      headerCount: groupHeaderCount({ kind: 'todo', rows: blockedRows }, liveParentKeys),
      collapsible: false,
      ...groupCounts(blockedRows, liveParentKeys),
    })
  }

  if (!nonBlocked.length) return out

  const labels = isProject ? projectLabels(nonBlocked.map((r) => r.projectKey ?? '')) : null
  const buckets = new Map<string, { label?: string; labelKey?: I18nKey; sub?: string; rows: ConvoListRow[]; isFallback: boolean }>()

  for (const r of nonBlocked) {
    const rawKey = isProject ? (r.projectKey ?? '') : (r.sessionGroupKey || r.sessionGroup || '')
    const isFallback = !rawKey
    const mapKey = isFallback ? '__other__' : rawKey
    let b = buckets.get(mapKey)
    if (!b) {
      b = isFallback
        ? { labelKey: 'convo.group.other', rows: [], isFallback: true }
        : isProject
          ? { label: labels?.get(rawKey) ?? rawKey, sub: rawKey === '~' ? undefined : rawKey, rows: [], isFallback: false }
          : { label: r.sessionGroup || rawKey, rows: [], isFallback: false }
      buckets.set(mapKey, b)
    }
    b.rows.push(r)
  }

  // Cut cross-bucket edges BEFORE flattening each bucket's forest!
  const entries = [...buckets.entries()].map(([k, b], idx) => {
    const forest = projectNestedBucket(b.rows, allByKey, sort, nestChildren)
    const sorted = forest.rows
    let maxSince = 0
    let bestRank = 99
    for (const r of sorted) {
      if ((r.since ?? 0) > maxSince) maxSince = r.since ?? 0
      const rank = smartRank(r)
      if (rank < bestRank) bestRank = rank
    }
    const kind = (b.isFallback ? 'other' : isProject ? 'project' : 'session') as AgentGroup['kind']
    const counts = groupCounts(sorted, liveParentKeys)
    const groupId = (isProject ? 'proj:' : 'sess:') + k
    let legacyIds: string[] | undefined
    if (kind === 'session') {
      const legacySet = new Set<string>()
      for (const r of b.rows) {
        if (r.sessionGroup) {
          const lid = 'sess:' + r.sessionGroup
          if (lid !== groupId) legacySet.add(lid)
          // Preserve fold-state migration from pre-Title-Case English labels
          // ("default session" / "session N").
          const lowerEn = r.sessionGroup.replace(/ · (Default session|Session \d+) · /, (_, m: string) => ` · ${m.toLowerCase()} · `)
          if (lowerEn !== r.sessionGroup) {
            const lidLower = 'sess:' + lowerEn
            if (lidLower !== groupId) legacySet.add(lidLower)
          }
        }
        if (r.sessionGroupLegacy) {
          const lid = 'sess:' + r.sessionGroupLegacy
          if (lid !== groupId) legacySet.add(lid)
        }
      }
      if (legacySet.size) legacyIds = [...legacySet]
    }
    return {
      k,
      idx,
      maxSince,
      bestRank,
      group: {
        id: groupId,
        ...(legacyIds ? { legacyIds } : {}),
        label: b.label,
        labelKey: b.labelKey,
        sub: b.sub,
        kind,
        mux: kind === 'session' ? sorted.find((r) => r.mux)?.mux : undefined,
        rows: sorted,
        headerCount: groupHeaderCount({ kind, rows: sorted }, liveParentKeys),
        collapsible: true,
        tree: !b.isFallback,
        ...counts,
      },
      isFallback: b.isFallback,
    }
  })

  entries.sort((a, b) => {
    if (a.isFallback !== b.isFallback) return a.isFallback ? 1 : -1
    if (sort === 'name') {
      const la = a.group.label ?? ''
      const lb = b.group.label ?? ''
      return la.localeCompare(lb, undefined, { numeric: true, sensitivity: 'base' }) || a.idx - b.idx
    }
    if (sort === 'smart') {
      return a.bestRank - b.bestRank || b.maxSince - a.maxSince || a.idx - b.idx
    }
    return b.maxSince - a.maxSince || a.idx - b.idx
  })

  for (const e of entries) out.push(e.group)
  return out
}

// Migrates saved group IDs (e.g. legacy display-text `sess:<label>` entries
// persisted before canonical `sess:<sessionGroupKey>` IDs were introduced) to
// the matching current group IDs while preserving unmatched IDs (such as
// offline hosts or project groups).
export function migrateLegacyGroupIds(
  saved: readonly string[],
  groups: readonly Pick<AgentGroup, 'id' | 'legacyIds'>[],
): { next: string[]; changed: boolean } {
  if (!saved.length || !groups.length) return { next: [...saved], changed: false }
  const legacyToNew = new Map<string, string[]>()
  for (const g of groups) {
    if (!g.legacyIds?.length) continue
    for (const lid of g.legacyIds) {
      let targets = legacyToNew.get(lid)
      if (!targets) {
        targets = []
        legacyToNew.set(lid, targets)
      }
      if (!targets.includes(g.id)) targets.push(g.id)
    }
  }
  if (!legacyToNew.size) return { next: [...saved], changed: false }
  let changed = false
  const out: string[] = []
  const seen = new Set<string>()
  const pushUnique = (id: string) => {
    if (!seen.has(id)) {
      seen.add(id)
      out.push(id)
    }
  }
  for (const id of saved) {
    const mapped = legacyToNew.get(id)
    if (mapped) {
      changed = true
      for (const nextId of mapped) pushUnique(nextId)
    } else {
      pushUnique(id)
    }
  }
  return { next: out, changed }
}

export type NavEntry =
  | { kind: 'row'; key: string; row: ConvoListRow }
  | { kind: 'idle-fold'; key: string; parentKey: string; count: number; hiddenKeys: string[] }

// Keyboard-navigable entries in visible sidebar order: skips rows hidden under
// collapsed parents and excess folded idle children, while emitting a selectable
// `idle-fold` entry for each parent with folded idle children so Up/Down can
// select it and Enter can expand it.
export function visibleNavEntries(rows: ConvoListRow[], opts?: OrderOpts): NavEntry[] {
  const collapsed = opts?.collapsedParents
    ? opts.collapsedParents instanceof Set
      ? opts.collapsedParents
      : new Set(opts.collapsedParents)
    : null
  const expandedIdle = opts?.expandedIdleParents
    ? opts.expandedIdleParents instanceof Set
      ? opts.expandedIdleParents
      : new Set(opts.expandedIdleParents)
    : null
  const foldIdle = opts?.foldIdleChildren !== false
  const searching = !!opts?.searching
  const seen = new Set<string>()
  const out: NavEntry[] = []
  for (const g of buildAgentGroups(rows.map(asHeld), opts)) {
    const groupCollapsed = isGroupCollapsed(g, opts?.collapsedGroups, opts?.expandedDefaultCollapsedGroups, searching)
    const list = groupCollapsed
      ? sliceFoldedGroup(g.rows, {
          tree: g.tree,
          labelKey: g.labelKey,
          collapsed: true,
          opened: false,
          searching,
        }).visible
      : g.rows
    for (let i = 0; i < list.length; i++) {
      const r = list[i]
      if (seen.has(r.key)) continue
      if (r.nestDepth === 1) {
        if (collapsed && r.nestedParentKey && collapsed.has(r.nestedParentKey) && !showWhenParentCollapsed(r)) {
          continue
        }
        seen.add(r.key)
        out.push({ kind: 'row', key: r.key, row: r })
        continue
      }
      seen.add(r.key)
      out.push({ kind: 'row', key: r.key, row: r })
      const kids: ConvoListRow[] = []
      while (i + 1 < list.length && list[i + 1].nestDepth === 1 && list[i + 1].nestedParentKey === r.key) {
        kids.push(list[i + 1])
        i++
      }
      if (!kids.length) continue
      const isParentCollapsed = !!collapsed?.has(r.key)
      if (isParentCollapsed) {
        for (const k of kids) {
          if (seen.has(k.key)) continue
          if (!showWhenParentCollapsed(k)) continue
          seen.add(k.key)
          out.push({ kind: 'row', key: k.key, row: k })
        }
        continue
      }
      const { visible, folded } = foldIdle ? splitIdleChildren(kids, !!expandedIdle?.has(r.key)) : { visible: kids, folded: [] }
      for (const k of visible) {
        if (seen.has(k.key)) continue
        seen.add(k.key)
        out.push({ kind: 'row', key: k.key, row: k })
      }
      if (folded.length > 0) {
        out.push({
          kind: 'idle-fold',
          key: idleFoldKey(r.key),
          parentKey: r.key,
          count: folded.length,
          hiddenKeys: folded.map((k) => k.key),
        })
      }
    }
  }
  return out
}

// The agents in their visible order on the list (for the list, the switcher and
// Alt+Up/Down alike), deduplicated by key and respecting collapsedParents and
// folded idle children while always keeping rows matching showWhenParentCollapsed reachable.
export function listOrder(rows: ConvoListRow[], opts?: OrderOpts): ConvoListRow[] {
  const out: ConvoListRow[] = []
  for (const entry of visibleNavEntries(rows, opts)) {
    if (entry.kind === 'row') out.push(entry.row)
  }
  return out
}

// Keys of rows that are visibly rendered nested underneath a parent session
// (nestDepth === 1 && nestedParentKey) under the current sidebar projection.
// Used so "Unlink from parent" appears only when the row is actually displayed
// as a child item, never on top-level rows (closed parent, flat mode, pinned
// child, cross-bucket promotion, or parent filtered out).
export function visibleNestedChildKeys(rows: ConvoListRow[], opts: OrderOpts = {}): Set<string> {
  const out = new Set<string>()
  for (const g of buildAgentGroups(rows.map(asHeld), opts)) {
    for (const r of g.rows) {
      if (r.nestDepth === 1 && r.nestedParentKey) out.add(r.key)
    }
  }
  return out
}

// Reorder a pinned agent among the currently visible pinned keys while preserving
// any offline/away pinned keys in place.
export function reorderPinned(pins: string[], key: string, visibleKeys: Set<string>, dir: 'top' | 'up' | 'down'): string[] | null {
  const visible = pins.filter((k) => visibleKeys.has(k))
  const pos = visible.indexOf(key)
  if (pos < 0 || visible.length < 2) return null
  let targetPos = pos
  if (dir === 'top') targetPos = 0
  else if (dir === 'up') targetPos = pos - 1
  else if (dir === 'down') targetPos = pos + 1
  if (targetPos < 0 || targetPos >= visible.length || targetPos === pos) return null

  const nextVisible = [...visible]
  nextVisible.splice(pos, 1)
  nextVisible.splice(targetPos, 0, key)

  // Splice the reordered visible keys back into the slots they occupied in pins.
  let vi = 0
  return pins.map((k) => (visibleKeys.has(k) ? nextVisible[vi++] : k))
}

// The one being read stays in "For you" only when opening a finished ("done")
// agent marks it seen ("idle"): that side effect of clicking it should not yank
// it out from under the pointer while it is being read or stepped through with
// Alt+Up/Down. Any real activity change (idle -> working, done -> working,
// blocked -> working, working -> idle/done, or any -> blocked) regroups
// immediately so the sidebar group matches the conversation view and live dot.
export const asHeld = (r: ConvoListRow): ConvoListRow =>
  r.placeAs &&
  r.current &&
  r.placeAs.status === 'done' &&
  (r.liveStatus ?? r.status) === 'idle' &&
  !hasBgRunning(r) &&
  r.bg !== 'stale'
    ? { ...r, liveStatus: r.liveStatus ?? r.status, status: r.placeAs.status, since: r.placeAs.since, cmds: r.placeAs.cmds }
    : r

// The rest, as the list shows them: by the day their status last changed;
// those of no known time (a tmux session, the gateway restarted) last.
// (today, yesterday: the starts of the two calendar days, a day of a clock
// change being 23 or 25 hours long.)
export const DAYS: { name: I18nKey; of: (since: number, today: number, yesterday: number) => boolean }[] = [
  { name: 'convo.group.today', of: (since, today) => since >= today },
  { name: 'convo.group.yesterday', of: (since, today, yesterday) => since >= yesterday && since < today },
  { name: 'convo.group.earlier', of: (since, _, yesterday) => since > 0 && since < yesterday },
  { name: 'convo.group.other', of: (since) => since <= 0 },
]
// The groups of old ones that are folded when long, and how many of such
// a group are shown unfolded. (Today's and yesterday's are not: they are
// what the person is at, and are short.)
export const FOLDED: I18nKey[] = ['convo.group.earlier', 'convo.group.other', 'convo.group.idle']
export const foldAt = 5

export const dayStart = (now: number) => new Date(now).setHours(0, 0, 0, 0)
export const dayBefore = (start: number) => {
  const d = new Date(start)
  d.setDate(d.getDate() - 1)
  return d.setHours(0, 0, 0, 0) // (a midnight skipped by a clock change: its first hour)
}

// Of the old ones, which group folded when long a row is in (at rest,
// unpinned, since before yesterday or since no known time); else none.
const recent = GROUPS.find((g) => g.name === 'convo.group.recent')!
export const foldedDay = (r: ConvoListRow, today: number, yesterday: number) =>
  recent.of(r) ? DAYS.find((d) => FOLDED.includes(d.name) && d.of(r.since ?? 0, today, yesterday))?.name : undefined
