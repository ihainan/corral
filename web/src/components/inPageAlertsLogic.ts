// Pure classification, formatting, auto-dismiss, hover-pause, and queue logic
// for InPageAlerts (top-right alert card with +N unseen dropdown). Kept DOM-
// and React-free so Node unit tests can execute it directly.

export type InPageAlertRawKind = 'needs' | 'failed' | 'done' | 'diagnostic' | 'handled' | 'session_ended' | 'test' | string

export interface InPageAlertPayload {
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
  kind?: InPageAlertRawKind
  replace?: boolean
}

export type InPageDisplayKind = 'needs' | 'failed' | 'done' | 'diagnostic'
export type InPageAlertDisposition = InPageDisplayKind | 'suppress' | 'passthrough'

export interface InPageAlertItem {
  id: number
  kind: InPageDisplayKind
  title: string
  body: string
  task?: string
  host?: string
  agent?: string
  parent?: string
  detail?: string
  at?: number
  url: string
  targets?: string[]
  tag: string
  seq?: number
}

export const INPAGE_AUTO_DISMISS_MS = 12_000
export const INPAGE_MAX_OVERFLOW = 5
export const INPAGE_MAX_QUEUE = 1 + INPAGE_MAX_OVERFLOW
export const INPAGE_DISMISS_MAX = 50
export const INPAGE_DISMISS_TTL_MS = 10 * 60 * 1000

// Mirror sw.js micro(): scale nanosecond seqs down to microseconds so seqs
// coming from WS and SW compare identically.
export function normalizeAlertSeq(seq: number): number {
  return seq > 1e17 ? Math.floor(seq / 1000) : seq
}

export interface DismissedAlertMemory {
  record(tag: string, seq: number, now?: number): void
  isSuperseded(tag: string | undefined, seq: number | undefined, now?: number): boolean
  clear(): void
  size(): number
}

// createDismissedAlertMemory remembers recent alert_dismiss (tag -> seq)
// entries on the page (up to 50 entries, 10 minutes TTL) so an in-flight older
// SW handoff arriving right after a WS alert_dismiss is dropped without
// displaying a card (while still returning ACK to sw.js).
export function createDismissedAlertMemory(opts?: { max?: number; ttlMs?: number }): DismissedAlertMemory {
  const max = opts?.max ?? INPAGE_DISMISS_MAX
  const ttlMs = opts?.ttlMs ?? INPAGE_DISMISS_TTL_MS
  const entries = new Map<string, { seq: number; at: number }>()

  const prune = (now: number) => {
    for (const [tag, e] of entries) {
      if (now - e.at > ttlMs) entries.delete(tag)
    }
  }

  return {
    record(tag: string, seq: number, now = Date.now()) {
      if (!tag || typeof seq !== 'number' || !Number.isFinite(seq)) return
      prune(now)
      const norm = normalizeAlertSeq(seq)
      const prev = entries.get(tag)
      if (prev && prev.seq > norm) return
      entries.delete(tag)
      entries.set(tag, { seq: norm, at: now })
      while (entries.size > max) {
        const oldest = entries.keys().next().value
        if (oldest === undefined) break
        entries.delete(oldest)
      }
    },
    isSuperseded(tag: string | undefined, seq: number | undefined, now = Date.now()): boolean {
      if (!tag || typeof seq !== 'number' || !Number.isFinite(seq)) return false
      const entry = entries.get(tag)
      if (!entry) return false
      if (now - entry.at > ttlMs) {
        entries.delete(tag)
        return false
      }
      return normalizeAlertSeq(seq) <= entry.seq
    },
    clear() {
      entries.clear()
    },
    size() {
      return entries.size
    },
  }
}

const DONE_TITLE_RE = /^(?:Done|Sub-?agent done|已完成|子智能体已完成)(?:[:：\s]|$)/i

const SILENT_DISMISS_TITLE_RE =
  /^(?:Handled|Sub-?agent handled|Session ended|已处理|子智能体已处理|会话已结束)(?:[:：\s]|$)/i

const FAILED_TITLE_RE =
  /^(?:Stopped with an error|Sub-?agent stopped with an error|\d+\s+agents?\s+stopped with an error|出错停止|子智能体出错停止|\d+\s*个智能体出错停止)(?:[:：\s]|$)/i

const TEST_TITLE_RE = /^Corral\s*(?:测试通知|test notification)$/i

const SUMMARY_TITLE_RE = /^\d+\s*(?:个|agents?\b|tasks?\b)/i

const KNOWN_AGENT_PROGRAMS = new Set([
  'claude code',
  'claude',
  'codex',
  'opencode',
  'gemini cli',
  'antigravity cli',
  'antigravity',
  'agy',
  'devin',
  'devin-cli',
  'pi',
  'pi-coding-agent',
  'terminal',
  '终端',
])

function isParentAttribution(part: string): boolean {
  return part.startsWith('由「') || /^Started by\s/i.test(part)
}

function extractParentName(part: string): string {
  const trimmed = part.trim()
  const zhMatch = /^由「([^」]+)」派出$/.exec(trimmed)
  if (zhMatch) return zhMatch[1].trim()
  const enQuoted = /^Started by\s+['"]([^'"]+)['"]$/i.exec(trimmed)
  if (enQuoted) return enQuoted[1].trim()
  const enPlain = /^Started by\s+(.+)$/i.exec(trimmed)
  if (enPlain) return enPlain[1].trim()
  return ''
}

export function isDismissAlertKind(kind: string | undefined): boolean {
  const k = (kind || '').trim().toLowerCase()
  return k === 'handled' || k === 'session_ended'
}

// resolveAlertText picks the localized title and body for an alert payload.
// Service Worker handoffs already carry pre-localized title/body (without
// title_zh/body_zh), while /api/events/ws inpage_alert messages carry both
// English and Chinese fields.
export function resolveAlertText(
  raw: InPageAlertPayload,
  lang: 'zh-CN' | 'en',
): { title: string; body: string } {
  const zh = lang === 'zh-CN'
  const title = ((zh && raw.title_zh) || raw.title || '').trim()
  const body = (zh && raw.body_zh) || raw.body || ''
  return { title, body }
}

// resolveAlertFields picks all localized text fields from an alert payload,
// falling back to English / unlocalized fields when *_zh counterparts are absent.
export function resolveAlertFields(
  raw: InPageAlertPayload,
  lang: 'zh-CN' | 'en',
): {
  title: string
  body: string
  task: string
  host: string
  agent: string
  parent: string
  detail: string
} {
  const zh = lang === 'zh-CN'
  const { title, body } = resolveAlertText(raw, lang)
  const task = ((zh && raw.task_zh) || raw.task || '').trim()
  const host = (typeof raw.host === 'string' ? raw.host : '').trim()
  const agent = ((zh && raw.agent_zh) || raw.agent || '').trim()
  const parent = ((zh && raw.parent_zh) || raw.parent || '').trim()
  const detail = ((zh && raw.detail_zh) || raw.detail || '').trim()
  return { title, body, task, host, agent, parent, detail }
}

// classifyInPageAlert decides how a Corral window handles an incoming alert
// (from either /api/events/ws inpage_alert or Service Worker handoff):
//   - 'needs' / 'failed' / 'done': display as the top-right card and ack sw.js (true).
//   - 'suppress': do NOT display (handled / session_ended / other quiet alerts) AND
//     still ack sw.js (true) so sw.js does not fall back to an OS banner after 1s.
//   - 'passthrough': return false to sw.js (e.g. Settings "Send test notification")
//     so the user still gets the OS test notification on desktop.
export function classifyInPageAlert(raw: InPageAlertPayload): InPageAlertDisposition {
  const kind = (raw.kind || '').trim().toLowerCase()
  if (kind === 'needs') return 'needs'
  if (kind === 'failed') return 'failed'
  if (kind === 'done') return 'done'
  if (kind === 'diagnostic') return 'diagnostic'
  if (kind === 'handled' || kind === 'session_ended') return 'suppress'
  if (kind === 'test') return 'passthrough'

  // Backward-compatible fallback for pushes without an explicit kind field.
  const title = (raw.title || raw.title_zh || '').trim()
  if (!title || SILENT_DISMISS_TITLE_RE.test(title)) return 'suppress'
  if (DONE_TITLE_RE.test(title)) return 'done'
  if (raw.quiet) return 'suppress'
  if (TEST_TITLE_RE.test(title)) return 'passthrough'
  if (FAILED_TITLE_RE.test(title)) return 'failed'
  return 'needs'
}

// extractTaskName pulls the task name after the first "：" or ": " in an alert
// title (e.g. "需要批准：WP2 下载按钮" -> "WP2 下载按钮").
export function extractTaskName(title: string): string {
  const trimmed = title.trim()
  const zhIdx = trimmed.indexOf('：')
  const enIdx = trimmed.indexOf(': ')
  let sepIdx = -1
  let sepLen = 0
  if (zhIdx >= 0 && (enIdx < 0 || zhIdx < enIdx)) {
    sepIdx = zhIdx
    sepLen = 1
  } else if (enIdx >= 0) {
    sepIdx = enIdx
    sepLen = 2
  }
  if (sepIdx >= 0) {
    const rest = trimmed.slice(sepIdx + sepLen).trim()
    if (rest) return rest
  }
  return trimmed
}

export interface ParsedAlertBody {
  host: string
  agent: string
  parent: string
  detail: string
}

// parseAlertBodyContext splits an alert's legacy multi-line body into structured
// context metadata (host, agent program, sub-agent parent session) and body
// detail text. Matches internal/web/notify_text.go alertContextLine /
// subagentContextLine as well as two-line terminal alerts.
export function parseAlertBodyContext(body?: string, taskName?: string): ParsedAlertBody {
  if (!body) return { host: '', agent: '', parent: '', detail: '' }
  const lines = body
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
  if (lines.length === 0) return { host: '', agent: '', parent: '', detail: '' }
  const last = lines[lines.length - 1]
  const cleanTask = (taskName || '').trim()

  const pickHost = (candidate: string): string => {
    const c = candidate.trim()
    if (!c || c === cleanTask || isParentAttribution(c) || KNOWN_AGENT_PROGRAMS.has(c.toLowerCase())) {
      return ''
    }
    return c
  }

  if (last.includes(' · ')) {
    const parts = last
      .split(' · ')
      .map((p) => p.trim())
      .filter(Boolean)
    let parent = ''
    let agent = ''
    let host = ''
    const progIdx = parts.findIndex((p) => KNOWN_AGENT_PROGRAMS.has(p.toLowerCase()))
    for (const p of parts) {
      if (!parent && isParentAttribution(p)) {
        parent = extractParentName(p)
      }
    }
    if (progIdx >= 0) {
      agent = parts[progIdx]
      if (progIdx + 1 < parts.length) host = pickHost(parts[progIdx + 1])
      if (!host && progIdx > 0) host = pickHost(parts[progIdx - 1])
    } else if (lines.length >= 2 && parts.length > 0) {
      host = pickHost(parts[0])
    }

    const isContextLine = lines.length >= 2 ? !!(agent || parent || host) : !!(agent || parent)
    if (isContextLine) {
      return {
        host,
        agent,
        parent,
        detail: lines.slice(0, -1).join(' ').trim(),
      }
    }
  }

  // Two-line body where line 2 is a standalone host name (e.g. terminal bell)
  // or a standalone known agent program.
  if (lines.length >= 2 && last.length <= 48 && !/\s{2,}/.test(last)) {
    if (KNOWN_AGENT_PROGRAMS.has(last.toLowerCase())) {
      return { host: '', agent: last, parent: '', detail: lines.slice(0, -1).join(' ').trim() }
    }
    const h = pickHost(last)
    if (h) {
      return { host: h, agent: '', parent: '', detail: lines.slice(0, -1).join(' ').trim() }
    }
  }

  return { host: '', agent: '', parent: '', detail: lines.join(' ').trim() }
}

// extractAlertHost extracts the host name from an alert's structured context
// line (see internal/web/notify_text.go alertContextLine / subagentContextLine:
// "<prog> · <host> [· <ws>]" or "由「...」派出 · <prog> · <host>", as well as
// terminal alerts where the second line is just the host name).
export function extractAlertHost(body?: string, taskName?: string): string {
  return parseAlertBodyContext(body, taskName).host
}

// formatStatusLabel returns the localized status label for the card header row.
export function formatStatusLabel(kind: InPageDisplayKind, lang: 'zh-CN' | 'en'): string {
  if (lang === 'zh-CN') {
    if (kind === 'failed') return '出错停止'
    if (kind === 'done') return '已完成'
    if (kind === 'diagnostic') return '诊断提醒'
    return '需要你'
  }
  if (kind === 'failed') return 'Stopped with an error'
  if (kind === 'done') return 'Done'
  if (kind === 'diagnostic') return 'Diagnostic'
  return 'Needs you'
}

// formatRelativeTime renders a concise relative timestamp for an alert card
// (e.g. "刚刚" / "2 分钟前" / "just now" / "2 min ago").
export function formatRelativeTime(at: number | undefined, now: number, lang: 'zh-CN' | 'en'): string {
  if (typeof at !== 'number' || !Number.isFinite(at) || at <= 0) return ''
  const diffMs = Math.max(0, now - at)
  const mins = Math.floor(diffMs / 60_000)
  if (mins < 1) return lang === 'zh-CN' ? '刚刚' : 'just now'
  if (mins < 60) return lang === 'zh-CN' ? `${mins} 分钟前` : `${mins} min ago`
  const hours = Math.floor(mins / 60)
  if (hours < 24) return lang === 'zh-CN' ? `${hours} 小时前` : `${hours} h ago`
  const days = Math.floor(hours / 24)
  return lang === 'zh-CN' ? `${days} 天前` : `${days} d ago`
}

export function formatParentLabel(parent: string, lang: 'zh-CN' | 'en'): string {
  const p = parent.trim()
  if (!p) return ''
  return lang === 'zh-CN' ? `父会话：${p}` : `Parent: ${p}`
}

export interface FormatCardExtra {
  task?: string
  agent?: string
  parent?: string
  detail?: string
  at?: number
  now?: number
}

export interface FormattedAlertCard {
  status: string
  time: string
  task: string
  host: string
  agent: string
  parent: string
  parentLabel: string
  metaLine: string
  statusMetaLine: string
  detail: string
}

// formatCardText splits an alert into the rich card display fields:
//   - status: localized status word ("需要你" / "出错停止" / "已完成", etc.)
//   - time: relative timestamp ("刚刚" / "2 分钟前" / "just now", etc.)
//   - task: full agent/task name (up to 2 lines in UI; summary titles kept intact)
//   - host / agent / parent / parentLabel / metaLine / statusMetaLine: muted metadata row
//   - detail: 1-2 line summary (waiting reason, error reason, or done reply digest)
export function formatCardText(
  title: string,
  body: string | undefined,
  kind: InPageDisplayKind,
  lang: 'zh-CN' | 'en',
  explicitHost?: string,
  extra?: FormatCardExtra,
): FormattedAlertCard {
  const status = formatStatusLabel(kind, lang)
  const trimmed = title.trim()
  const explicitTask = (extra?.task || '').trim()
  const task = SUMMARY_TITLE_RE.test(trimmed) ? trimmed : explicitTask || extractTaskName(trimmed)
  const parsed = parseAlertBodyContext(body, task)
  const rawHost = (explicitHost || '').trim()
  const host = rawHost && rawHost !== task ? rawHost : parsed.host
  const agent = (extra?.agent || '').trim() || parsed.agent
  const parent = (extra?.parent || '').trim() || parsed.parent
  const parentLabel = formatParentLabel(parent, lang)
  const metaLine = [host, agent, parentLabel].filter(Boolean).join(' · ')
  const statusMetaLine = [status, host, agent, parentLabel].filter(Boolean).join(' · ')
  const detail = (extra?.detail || '').trim() || parsed.detail
  const time = formatRelativeTime(extra?.at, extra?.now ?? Date.now(), lang)
  return { status, time, task, host, agent, parent, parentLabel, metaLine, statusMetaLine, detail }
}

export const INPAGE_SWIPE_X_PX = 56
export const INPAGE_SWIPE_UP_PX = 36

export type SwipeDismissDirection = 'horizontal' | 'up' | null

// evaluateSwipeDismiss determines whether a touch/pointer drag on a mobile
// alert banner crossed the dismiss threshold (swipe left/right or swipe up).
export function evaluateSwipeDismiss(dx: number, dy: number): SwipeDismissDirection {
  const ax = Math.abs(dx)
  const ay = Math.abs(dy)
  if (ax >= INPAGE_SWIPE_X_PX && ax >= ay * 1.2) return 'horizontal'
  if (dy <= -INPAGE_SWIPE_UP_PX && ay >= ax * 1.2) return 'up'
  return null
}

// computeSwipeOffset clamps live drag feedback to the dominant axis (left/right
// or upward only, never dragging downward over page content).
export function computeSwipeOffset(dx: number, dy: number): { x: number; y: number; active: boolean } {
  const ax = Math.abs(dx)
  const ay = Math.abs(dy)
  if (ax < 8 && ay < 8) return { x: 0, y: 0, active: false }
  if (ax >= ay) return { x: dx, y: 0, active: true }
  if (dy < 0) return { x: 0, y: dy, active: true }
  return { x: 0, y: 0, active: false }
}

// formatPillLabel renders a compact single-line label (also used for accessible
// labels and single-line summaries):
//   zh-CN: "需要你：{task}" / "出错停止：{task}" / "已完成：{task}"
//   en:    "Needs you: {task}" / "Stopped with an error: {task}" / "Done: {task}"
// Multi-agent summary titles (e.g. "3 个智能体需要你：A、B、C") are kept intact.
export function formatPillLabel(title: string, kind: InPageDisplayKind, lang: 'zh-CN' | 'en'): string {
  const trimmed = title.trim()
  if (SUMMARY_TITLE_RE.test(trimmed)) return trimmed
  const task = extractTaskName(trimmed)
  const prefix = formatStatusLabel(kind, lang)
  if (lang === 'zh-CN') {
    return task ? `${prefix}：${task}` : prefix
  }
  return task ? `${prefix}: ${task}` : prefix
}

// formatCardAccessibleLabel builds the screen-reader accessible name for the
// main alert card button so the alert status is always announced (including on
// phone portrait where the visual meta line is hidden via display:none) without
// relying on the native title attribute.
export function formatCardAccessibleLabel(card: FormattedAlertCard): string {
  return [card.status, card.task, card.detail, card.metaLine, card.time].filter(Boolean).join(' · ')
}

// formatOverflowAccessibleLabel builds the screen-reader accessible name for a
// compact expanded overflow list item button, including the localized status so
// alerts with the same task name remain distinguishable to screen readers.
export function formatOverflowAccessibleLabel(card: FormattedAlertCard): string {
  return [card.status, card.task, card.time].filter(Boolean).join(' · ')
}

// formatPillTooltip combines the full original title, detail, and body lines
// (reason, host, agent) for the native title hover tooltip.
export function formatPillTooltip(title: string, body?: string, detail?: string): string {
  const parts = [title.trim()]
  const cleanDetail = (detail || '').trim()
  const bodyLines: string[] = []
  if (body) {
    for (const line of body.split('\n')) {
      const t = line.trim()
      if (t) bodyLines.push(t)
    }
  }
  if (cleanDetail && !bodyLines.some((l) => l.includes(cleanDetail))) {
    parts.push(cleanDetail)
  }
  parts.push(...bodyLines)
  return parts.filter(Boolean).join('\n')
}

// pushAlertQueue puts the newest alert at index 0 (replacing the visible card),
// deduplicating any previous item with the same non-empty tag, and keeping at
// most INPAGE_MAX_OVERFLOW (5) unseen items behind the visible head.
export function pushAlertQueue(queue: readonly InPageAlertItem[], next: InPageAlertItem): InPageAlertItem[] {
  const rest = next.tag ? queue.filter((x) => x.tag !== next.tag) : [...queue]
  return [next, ...rest].slice(0, INPAGE_MAX_QUEUE)
}

export function dismissAlertQueueItem(queue: readonly InPageAlertItem[], id: number): InPageAlertItem[] {
  return queue.filter((x) => x.id !== id)
}

// dismissAlertQueueByTag removes matching items for `tag` whose seq is <=
// dismissSeq. Items with a strictly newer seq (> dismissSeq) are preserved so a
// delayed older dismiss can never wipe out a newer alert. Legacy dismisses that
// carry no seq never remove sequenced items (only unsequenced items).
export function dismissAlertQueueByTag(
  queue: readonly InPageAlertItem[],
  tag: string,
  dismissSeq?: number,
): InPageAlertItem[] {
  if (!tag) return [...queue]
  const hasDismissSeq = typeof dismissSeq === 'number' && Number.isFinite(dismissSeq)
  const normDismiss = hasDismissSeq ? normalizeAlertSeq(dismissSeq) : undefined
  return queue.filter((x) => {
    if (x.tag !== tag) return true
    const hasItemSeq = typeof x.seq === 'number' && Number.isFinite(x.seq)
    if (hasDismissSeq) {
      if (!hasItemSeq) return false
      return normalizeAlertSeq(x.seq!) > normDismiss!
    }
    // Unsequenced dismiss: never dismiss a sequenced (newer) alert.
    return hasItemSeq
  })
}

// reconcileRemoteSeen handles a sibling tab's BroadcastChannel `seen(tag, seq)`
// notice during a concurrent WS delivery window: if THIS tab is not currently
// focused/visible, drop its duplicate card for the same (tag, seq) while
// leaving the focused tab's card (and any newer seq) intact.
export function reconcileRemoteSeen(
  queue: readonly InPageAlertItem[],
  tag: string,
  seq: number,
  isFocused: boolean,
): InPageAlertItem[] {
  if (isFocused || !tag || typeof seq !== 'number' || !Number.isFinite(seq)) {
    return [...queue]
  }
  const norm = normalizeAlertSeq(seq)
  return queue.filter((x) => {
    if (x.tag !== tag) return true
    if (typeof x.seq !== 'number' || !Number.isFinite(x.seq)) return true
    return normalizeAlertSeq(x.seq) !== norm
  })
}

export function normalizeAlertTargets(raw: unknown): string[] | undefined {
  if (!Array.isArray(raw) || raw.length === 0) return undefined
  const out: string[] = []
  for (const x of raw) {
    if (typeof x === 'string' && x.trim()) out.push(x.trim())
  }
  return out.length > 0 ? out : undefined
}

// isAlertCoveredByTargets reports whether an alert is fully covered by the
// currently viewed page or waiting-subagent banner. For rate-limit summary
// alerts that carry a complete list of covered targets, ALL targets must be
// covered to suppress the card; partial coverage still displays the summary.
export function isAlertCoveredByTargets(
  url: string,
  targets: readonly string[] | undefined,
  isCovered: (targetUrl: string) => boolean,
): boolean {
  if (targets && targets.length > 0) {
    return targets.every((u) => !!u && isCovered(u))
  }
  return isCovered(url)
}

// Only "done" alerts auto-dismiss; "needs" and "failed" stay visible until
// opened, closed, or resolved by tag dismissal.
export function shouldAutoDismissKind(kind: InPageDisplayKind): boolean {
  return kind === 'done'
}

// shouldTrackHoverPause gates hover-based auto-dismiss pause to real mouse
// pointers on hover-capable devices so touch taps (which synthesize mouseenter
// without a paired mouseleave when a card closes) never leave hover stuck.
export function shouldTrackHoverPause(pointerType: string | undefined, canHover: boolean): boolean {
  if (!canHover) return false
  return pointerType === 'mouse'
}

export interface AutoDismissPauseState {
  hovered: boolean
  focused: boolean
  menuOpen: boolean
  modalOpen?: boolean
  pageVisible?: boolean
  pageFocused?: boolean
}

// shouldPauseAutoDismiss pauses the 12s "done" auto-dismiss timer whenever the
// page is hidden or unfocused, a modal dialog/alert covers the card, or while
// mouse hover, keyboard focus inside the card/+N dropdown region, or the +N
// dropdown is active.
export function shouldPauseAutoDismiss(state: AutoDismissPauseState): boolean {
  if (state.pageVisible === false || state.pageFocused === false || state.modalOpen) return true
  return state.hovered || state.focused || state.menuOpen
}

export interface AutoDismissTimerState {
  id: number
  remainingMs: number
  startedAt: number | null
}

// createAutoDismissTimer initializes a pause-resumable countdown for auto-
// dismissing alerts ("done" only; returns null for "needs" and "failed").
export function createAutoDismissTimer(
  id: number,
  kind: InPageDisplayKind,
  durationMs = INPAGE_AUTO_DISMISS_MS,
): AutoDismissTimerState | null {
  if (!shouldAutoDismissKind(kind)) return null
  return { id, remainingMs: Math.max(0, durationMs), startedAt: null }
}

// syncAutoDismissTimer transitions the timer between paused and running at
// timestamp `now`, preserving remaining time across tab hide/blur/hover pauses.
export function syncAutoDismissTimer(
  state: AutoDismissTimerState | null,
  paused: boolean,
  now: number,
): AutoDismissTimerState | null {
  if (!state) return null
  if (paused) {
    if (state.startedAt === null) return state
    const elapsed = Math.max(0, now - state.startedAt)
    return {
      ...state,
      remainingMs: Math.max(0, state.remainingMs - elapsed),
      startedAt: null,
    }
  }
  if (state.startedAt !== null) return state
  return { ...state, startedAt: now }
}

export function remainingAutoDismissMs(state: AutoDismissTimerState | null, now: number): number | null {
  if (!state) return null
  if (state.startedAt === null) return state.remainingMs
  return Math.max(0, state.remainingMs - Math.max(0, now - state.startedAt))
}

export interface InPageAlertDecision {
  ack: boolean
  action: 'show' | 'dismiss' | 'ignore'
  item?: Omit<InPageAlertItem, 'id'>
  dismissTag?: string
  dismissSeq?: number
  forwardSwDismiss?: { tag: string; seq: number }
  notifySeen?: { tag: string; seq: number }
}

// evaluateInPageAlert is the unified decision function for alerts arriving
// from either /api/events/ws (`inpage_alert`) or Service Worker (`inpage-alert`).
// It enforces classification, alert_dismiss superseding, (tag, seq) dedup
// between WS and SW, and same-target / parent-banner coverage.
export function evaluateInPageAlert(
  raw: InPageAlertPayload,
  opts: {
    lang: 'zh-CN' | 'en'
    isPhone?: boolean
    isCovered: (url: string, targets?: readonly string[]) => boolean
    dismissed: DismissedAlertMemory
    seen: DismissedAlertMemory
    now?: number
  },
): InPageAlertDecision {
  const now = opts.now ?? Date.now()
  const fields = resolveAlertFields(raw, opts.lang)
  const { title, body } = fields
  const tag = typeof raw.tag === 'string' ? raw.tag : ''
  const seq = typeof raw.seq === 'number' && Number.isFinite(raw.seq) ? raw.seq : undefined
  const normSeq = seq !== undefined ? normalizeAlertSeq(seq) : undefined

  const disposition = classifyInPageAlert({ ...raw, title })
  if (disposition === 'passthrough') {
    return { ack: false, action: 'ignore' }
  }
  if (disposition === 'suppress') {
    if (tag && (raw.replace || isDismissAlertKind(raw.kind))) {
      if (seq !== undefined) {
        opts.dismissed.record(tag, seq, now)
      }
      return {
        ack: true,
        action: 'dismiss',
        dismissTag: tag,
        dismissSeq: seq,
        forwardSwDismiss: seq !== undefined ? { tag, seq } : undefined,
      }
    }
    return { ack: true, action: 'ignore' }
  }

  if (!title) return { ack: false, action: 'ignore' }
  if (opts.isPhone) return { ack: false, action: 'ignore' }

  if (opts.dismissed.isSuperseded(tag, seq, now)) {
    return { ack: true, action: 'ignore' }
  }
  if (opts.seen.isSuperseded(tag, seq, now)) {
    return { ack: true, action: 'ignore' }
  }

  const url = typeof raw.url === 'string' && raw.url ? raw.url : '/'
  const targets = normalizeAlertTargets(raw.targets)
  if (opts.isCovered(url, targets)) {
    if (tag && seq !== undefined) {
      opts.seen.record(tag, seq, now)
    }
    return {
      ack: true,
      action: 'ignore',
      notifySeen: tag && seq !== undefined ? { tag, seq } : undefined,
    }
  }

  if (tag && seq !== undefined) {
    opts.seen.record(tag, seq, now)
  }
  const at = typeof raw.at === 'number' && Number.isFinite(raw.at) && raw.at > 0 ? raw.at : now
  return {
    ack: true,
    action: 'show',
    item: {
      kind: disposition,
      title,
      body,
      ...(fields.task ? { task: fields.task } : {}),
      ...(fields.host ? { host: fields.host } : {}),
      ...(fields.agent ? { agent: fields.agent } : {}),
      ...(fields.parent ? { parent: fields.parent } : {}),
      ...(fields.detail ? { detail: fields.detail } : {}),
      at,
      url,
      targets,
      tag,
      seq: normSeq,
    },
    notifySeen: tag && seq !== undefined ? { tag, seq } : undefined,
  }
}
