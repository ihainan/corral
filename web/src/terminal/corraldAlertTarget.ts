// Pure matching and readiness gating for corrald push notification clicks
// (/agents?group=needs&alert_tag=...&alert_title=...&alert_host=...).
// Kept DOM/React-free so Node regression tests can import it directly.

export const ALERT_TAG_HERDR_RE = /^(herdr-[0-9a-f]{8})-(.+)$/

// Upper bound to wait for /api/exited-agents or initial herdr summaries before
// concluding a clicked corrald notification target is gone.
export const CORRALD_ALERT_WAIT_TIMEOUT_MS = 4000
export const CORRALD_ALERT_EXITED_POLL_MS = 150

export interface CorraldAlertRequest {
  tag: string
  title: string
  host?: string
}

export interface CorraldAlertAgentLike {
  pane_id?: string
  label?: string
  name?: string
  agent?: string
  title?: string
  thread_title?: string
  exited?: boolean
  since?: number
}

export interface CorraldAlertRowLike {
  status?: string
  ws?: string
  a: CorraldAlertAgentLike
}

export interface CorraldAlertSessionLike {
  persistence?: string
  host_name?: string
  state?: string
  meta?: {
    t?: string
    alert_tag_prefix?: string
    lost?: boolean
    workspaces?: readonly unknown[]
  } | null
  standalone_exited?: unknown
  alert_tag?: string
}

export interface CorraldAlertEntry {
  key: string
  pane?: string
  s: CorraldAlertSessionLike
  row?: CorraldAlertRowLike
}

export interface CorraldAlertResolveOptions<T extends CorraldAlertEntry> {
  rowTitleByKey?: ReadonlyMap<string, string>
  paneNameOf?: (entry: T) => string
}

export interface CorraldAlertWaitState {
  exitedAgentsOn: boolean
  exitedSettled: boolean
  exitedLoading?: boolean
  sessions: readonly CorraldAlertSessionLike[]
  timedOut?: boolean
}

export type CorraldAlertResolution<T extends CorraldAlertEntry> =
  | { action: 'open'; entry: T; alreadyHandled: boolean }
  | { action: 'wait'; waitingExited: boolean; waitingHerdrSummary: boolean }
  | { action: 'gone' }

const TITLE_ONLY_PREFIX_RE =
  /^(?:(?:Approval needed|Needs your attention|Needs you|Handled|Session ended|Stopped with an error|Done|Notification)\s*:\s*|(?:需要批准|需要你处理|已处理|会话已结束|出错停止|已完成|新提醒)\s*[：:]\s*)/i

const NEEDS_SUFFIX_RE = /(?:\s+needs\s+you(?:r\s+attention)?|\s*(?:在等你处理|需要你处理))\s*$/i

const GENERIC_ALERT_TASKS = new Set(['an agent', '有智能体', 'corral'])

// Exact case-sensitive display names emitted by corrald's agentProgram() /
// ApplyTitleOnly() for the 7 recognized coding agents. Used for unprefixed
// "<task> needs you" titles so a lowercase workspace name like "codex" stays
// a specific name rather than broadly matching any Codex process.
const CANONICAL_PROGRAM_DISPLAY: Readonly<Record<string, string>> = {
  'Claude Code': 'claude',
  Codex: 'codex',
  OpenCode: 'opencode',
  'Gemini CLI': 'gemini',
  'Antigravity CLI': 'agy',
  Devin: 'devin',
  pi: 'pi',
}

export function normalizeAlertProgram(raw?: string): string | null {
  const low = (raw ?? '').trim().toLowerCase()
  if (!low) return null
  if (low === 'claude' || low === 'claude code') return 'claude'
  if (low === 'codex') return 'codex'
  if (low === 'opencode') return 'opencode'
  if (low === 'gemini' || low === 'gemini cli') return 'gemini'
  if (low === 'agy' || low === 'antigravity' || low === 'antigravity cli') return 'agy'
  if (low === 'devin' || low === 'devin-cli') return 'devin'
  if (low === 'pi' || low === 'pi-coding-agent') return 'pi'
  if (low === 'terminal' || low === '终端') return 'terminal'
  return null
}

export function extractAlertTaskName(rawTitle: string): string {
  const trimmed = rawTitle.trim()
  if (!trimmed) return ''
  const withoutPrefix = trimmed.replace(TITLE_ONLY_PREFIX_RE, '').trim()
  return withoutPrefix.replace(NEEDS_SUFFIX_RE, '').trim()
}

export interface ParsedAlertTask {
  kind: 'generic' | 'program' | 'specific'
  taskName: string
  program: string | null
  fromTitleOnlyPrefix: boolean
}

export function parseAlertTask(rawTitle: string): ParsedAlertTask {
  const trimmed = rawTitle.trim()
  const fromTitleOnlyPrefix = TITLE_ONLY_PREFIX_RE.test(trimmed)
  const taskName = extractAlertTaskName(trimmed)
  const low = taskName.toLowerCase()
  if (!low || GENERIC_ALERT_TASKS.has(low)) {
    return { kind: 'generic', taskName, program: null, fromTitleOnlyPrefix }
  }
  if (fromTitleOnlyPrefix) {
    const program = normalizeAlertProgram(taskName)
    if (program) {
      return { kind: 'program', taskName, program, fromTitleOnlyPrefix }
    }
    return { kind: 'specific', taskName, program: null, fromTitleOnlyPrefix }
  }
  const canonicalProgram = Object.prototype.hasOwnProperty.call(CANONICAL_PROGRAM_DISPLAY, taskName)
    ? CANONICAL_PROGRAM_DISPLAY[taskName]
    : null
  if (canonicalProgram) {
    return { kind: 'program', taskName, program: canonicalProgram, fromTitleOnlyPrefix }
  }
  return { kind: 'specific', taskName, program: null, fromTitleOnlyPrefix }
}

export function isExitedAlertEntry(e: CorraldAlertEntry): boolean {
  return !!(e.row?.a.exited || e.s.standalone_exited || e.s.state === 'exited')
}

function isActiveBlocked(e: CorraldAlertEntry): boolean {
  return !isExitedAlertEntry(e) && e.row?.status === 'blocked'
}

function isHerdrEntry(e: CorraldAlertEntry): boolean {
  return e.s.persistence === 'herdr'
}

function entryProgramKind(e: CorraldAlertEntry): string | null {
  if (!e.row) return null
  const raw = (e.row.a.agent ?? '').trim()
  if (!raw) return 'terminal'
  return normalizeAlertProgram(raw)
}

// Compute the exact server-issued corrald alert tag ("herdr-<8hex>-<pane>")
// for a herdr entry:
//   - live or in-session exited entries derive it from herdrSummary.alert_tag_prefix
//   - standalone exited entries carry the exact alert_tag from /api/exited-agents
// Entries without an exact server prefix/tag return "" and are never guessed.
export function entryAlertTag(e: CorraldAlertEntry): string {
  if (!isHerdrEntry(e)) return ''
  if (e.s.meta?.t === 'herdr') {
    const prefix = e.s.meta.alert_tag_prefix?.trim() ?? ''
    const rawPane = (e.pane ?? e.row?.a.pane_id ?? '').trim()
    if (prefix && rawPane) {
      return `${prefix}-${rawPane.replace(/:/g, '-')}`
    }
  }
  if (isExitedAlertEntry(e)) {
    const tag = e.s.alert_tag?.trim() ?? ''
    if (tag) return tag
  }
  return ''
}

// Primary user-facing label matching corrald's agentAlertLabels priority:
// pane name/label when non-empty (herdr serializes Pane.Label into a.name;
// tmux uses a.label), else workspace when not "~", else empty (meaning
// agentAlertLabels fell back to agentProgram).
export function primaryAlertName(e: CorraldAlertEntry): string {
  const name = (e.row?.a.name ?? '').trim()
  if (name) return name
  const label = (e.row?.a.label ?? '').trim()
  if (label) return label
  const ws = (e.row?.ws ?? '').trim()
  if (ws && ws !== '~') return ws
  return ''
}

function pickBest<T extends CorraldAlertEntry>(
  list: readonly T[],
  reqHost: string,
): { entry: T; alreadyHandled: boolean } | null {
  if (!list.length) return null
  const rank = (e: T): number => {
    if (isActiveBlocked(e)) return 0
    if (!isExitedAlertEntry(e)) return 1
    return 2
  }
  const hostScore = (e: T): number => (reqHost && (e.s.host_name ?? '').trim() === reqHost ? 0 : 1)
  const sorted = [...list].sort((a, b) => {
    const r = rank(a) - rank(b)
    if (r !== 0) return r
    const h = hostScore(a) - hostScore(b)
    if (h !== 0) return h
    return (b.row?.a.since ?? 0) - (a.row?.a.since ?? 0)
  })
  const top = sorted[0]
  return { entry: top, alreadyHandled: !isActiveBlocked(top) }
}

// Resolve a corrald notification click to the exact matching herdr entry.
// Strict 1:1 identity contract:
// 1. req.tag must match /^herdr-[0-9a-f]{8}-.+$/ and only entries whose exact
//    server-issued entryAlertTag(e) === req.tag are eligible — no cross-socket,
//    cross-host, or prefix-less pane-slug guessing.
// 2. Within the exact (user, hostAccount, socket, pane) cohort, disambiguate
//    multiple processes (e.g. an exited process and a new process in the same
//    pane) using corrald's exact agentAlertLabels naming priority:
//    pane label > workspace (excluding "~") > CLI program.
export function resolveCorraldAlertTarget<T extends CorraldAlertEntry>(
  req: CorraldAlertRequest,
  entries: readonly T[],
  _options: CorraldAlertResolveOptions<T> = {},
): { entry: T; alreadyHandled: boolean } | null {
  const tag = req.tag.trim()
  if (!ALERT_TAG_HERDR_RE.test(tag)) return null

  const scoped = entries.filter((e) => entryAlertTag(e) === tag)
  if (!scoped.length) return null

  const reqHost = (req.host ?? '').trim()
  const parsed = parseAlertTask(req.title)

  if (parsed.kind === 'generic') {
    return pickBest(scoped, reqHost)
  }

  if (parsed.kind === 'program') {
    if (parsed.fromTitleOnlyPrefix) {
      const matched = scoped.filter((e) => entryProgramKind(e) === parsed.program)
      return pickBest(matched, reqHost)
    }
    // Unprefixed canonical program name (e.g. "Codex needs you" or "pi needs you"):
    // if any candidate in this exact pane cohort has primaryAlertName === taskName
    // (such as a workspace/pane literally named "pi"), match it specifically and
    // never fall through to match an unrelated process with a different pane name
    // (e.g. name='gamma'). Otherwise only match entries whose primaryAlertName is
    // empty (where agentAlertLabels actually fell back to agentProgram).
    const exactNamed = scoped.filter((e) => primaryAlertName(e) === parsed.taskName)
    if (exactNamed.length) {
      return pickBest(exactNamed, reqHost)
    }
    const matched = scoped.filter((e) => entryProgramKind(e) === parsed.program && primaryAlertName(e) === '')
    return pickBest(matched, reqHost)
  }

  const want = parsed.taskName.toLowerCase()
  const nameMatched = scoped.filter((e) => primaryAlertName(e).toLowerCase() === want)
  return pickBest(nameMatched, reqHost)
}

// Evaluate whether a pending corrald alert click should open an entry now,
// wait for unsettled/in-flight asynchronous data (/api/exited-agents or initial
// herdr summaries, including transient initial OnLost empty summaries), or
// conclude the target is gone.
export function evaluateCorraldAlertClick<T extends CorraldAlertEntry>(
  req: CorraldAlertRequest,
  entries: readonly T[],
  waitState: CorraldAlertWaitState,
  options: CorraldAlertResolveOptions<T> = {},
): CorraldAlertResolution<T> {
  const tag = req.tag.trim()
  const m = ALERT_TAG_HERDR_RE.exec(tag)
  const reqPrefix = m ? m[1] : ''
  const timedOut = !!waitState.timedOut
  const waitingExited =
    !timedOut &&
    waitState.exitedAgentsOn &&
    (!waitState.exitedSettled || !!waitState.exitedLoading)
  const waitingHerdrSummary =
    !timedOut &&
    waitState.sessions.some((x) => {
      if (x.persistence !== 'herdr' || x.state === 'exited') return false
      if (x.meta?.t !== 'herdr') return true
      if (x.meta.lost && (x.meta.workspaces?.length ?? 0) === 0) {
        const prefix = x.meta.alert_tag_prefix?.trim() ?? ''
        return !prefix || !reqPrefix || prefix === reqPrefix
      }
      return false
    })

  const hit = resolveCorraldAlertTarget(req, entries, options)
  if (hit) {
    if (!isExitedAlertEntry(hit.entry)) {
      if (!waitingHerdrSummary) {
        return { action: 'open', entry: hit.entry, alreadyHandled: hit.alreadyHandled }
      }
      return { action: 'wait', waitingExited, waitingHerdrSummary }
    }
    if (waitingExited || waitingHerdrSummary) {
      return { action: 'wait', waitingExited, waitingHerdrSummary }
    }
    return { action: 'open', entry: hit.entry, alreadyHandled: true }
  }

  if (waitingExited || waitingHerdrSummary) {
    return { action: 'wait', waitingExited, waitingHerdrSummary }
  }
  return { action: 'gone' }
}
