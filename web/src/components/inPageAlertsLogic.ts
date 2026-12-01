// Pure classification, formatting, and queue logic for InPageAlerts (top-right
// single-line pill with +N unseen dropdown). Kept DOM- and React-free so Node
// unit tests can execute it directly.

export type InPageAlertRawKind = 'needs' | 'failed' | 'done' | 'handled' | 'session_ended' | 'test' | string

export interface InPageAlertPayload {
  title: string
  body?: string
  url?: string
  targets?: string[]
  tag?: string
  seq?: number
  quiet?: boolean
  kind?: InPageAlertRawKind
}

export type InPageDisplayKind = 'needs' | 'failed'
export type InPageAlertDisposition = InPageDisplayKind | 'suppress' | 'passthrough'

export interface InPageAlertItem {
  id: number
  kind: InPageDisplayKind
  title: string
  body: string
  url: string
  targets?: string[]
  tag: string
}

export const INPAGE_AUTO_DISMISS_MS = 10_000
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
// displaying a pill (while still returning ACK to sw.js).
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

const DONE_OR_SILENT_TITLE_RE =
  /^(?:Done|Sub-agent done|Handled|Sub-agent handled|Session ended|已完成|子智能体已完成|已处理|子智能体已处理|会话已结束)(?:[:：\s]|$)/i

const FAILED_TITLE_RE =
  /^(?:Stopped with an error|Sub-agent stopped with an error|\d+\s+agents?\s+stopped with an error|出错停止|子智能体出错停止|\d+\s*个智能体出错停止)(?:[:：\s]|$)/i

const TEST_TITLE_RE = /^Corral\s*(?:测试通知|test notification)$/i

const SUMMARY_TITLE_RE = /^\d+\s*(?:个|agents?\b|tasks?\b)/i

// classifyInPageAlert decides how a focused Corral window handles an incoming
// push handoff:
//   - 'needs' / 'failed': display as the top-right pill and ack sw.js (true).
//   - 'suppress': do NOT display (done / handled / session_ended / quiet) AND
//     still ack sw.js (true) so sw.js does not fall back to an OS banner after 1s.
//   - 'passthrough': return false to sw.js (e.g. Settings "Send test notification")
//     so the user still gets the OS test notification on desktop.
export function classifyInPageAlert(raw: InPageAlertPayload): InPageAlertDisposition {
  const kind = (raw.kind || '').trim().toLowerCase()
  if (kind === 'needs') return 'needs'
  if (kind === 'failed') return 'failed'
  if (kind === 'done' || kind === 'handled' || kind === 'session_ended') return 'suppress'
  if (kind === 'test') return 'passthrough'

  // Backward-compatible fallback for pushes without an explicit kind field.
  if (raw.quiet) return 'suppress'
  const title = (raw.title || '').trim()
  if (!title || DONE_OR_SILENT_TITLE_RE.test(title)) return 'suppress'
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

// formatPillLabel renders the compact single-line capsule label:
//   zh-CN: "需要你：{task}" / "出错停止：{task}"
//   en:    "Needs you: {task}" / "Stopped with an error: {task}"
// Multi-agent summary titles (e.g. "3 个智能体需要你：A、B、C") are kept intact.
export function formatPillLabel(title: string, kind: InPageDisplayKind, lang: 'zh-CN' | 'en'): string {
  const trimmed = title.trim()
  if (SUMMARY_TITLE_RE.test(trimmed)) return trimmed
  const task = extractTaskName(trimmed)
  if (lang === 'zh-CN') {
    const prefix = kind === 'failed' ? '出错停止' : '需要你'
    return task ? `${prefix}：${task}` : prefix
  }
  const prefix = kind === 'failed' ? 'Stopped with an error' : 'Needs you'
  return task ? `${prefix}: ${task}` : prefix
}

// formatPillTooltip combines the full original title and body lines (reason,
// host, agent) for the native title hover tooltip.
export function formatPillTooltip(title: string, body?: string): string {
  const parts = [title.trim()]
  if (body) {
    for (const line of body.split('\n')) {
      const t = line.trim()
      if (t) parts.push(t)
    }
  }
  return parts.filter(Boolean).join('\n')
}

// pushAlertQueue puts the newest alert at index 0 (replacing the visible pill),
// deduplicating any previous item with the same non-empty tag, and keeping at
// most INPAGE_MAX_OVERFLOW (5) unseen items behind the visible head.
export function pushAlertQueue(queue: readonly InPageAlertItem[], next: InPageAlertItem): InPageAlertItem[] {
  const rest = next.tag ? queue.filter((x) => x.tag !== next.tag) : [...queue]
  return [next, ...rest].slice(0, INPAGE_MAX_QUEUE)
}

export function dismissAlertQueueItem(queue: readonly InPageAlertItem[], id: number): InPageAlertItem[] {
  return queue.filter((x) => x.id !== id)
}

export function dismissAlertQueueByTag(queue: readonly InPageAlertItem[], tag: string): InPageAlertItem[] {
  if (!tag) return [...queue]
  return queue.filter((x) => x.tag !== tag)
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
// covered to suppress the pill; partial coverage still displays the summary.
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

export interface AutoDismissPauseState {
  hovered: boolean
  focused: boolean
  menuOpen: boolean
}

// shouldPauseAutoDismiss pauses the 10s auto-dismiss timer while either mouse
// hover, keyboard focus inside the pill/dropdown region, or the +N dropdown is
// active. Hover and focus are tracked independently so moving the pointer away
// while keyboard focus stays inside the capsule keeps the timer paused.
export function shouldPauseAutoDismiss(state: AutoDismissPauseState): boolean {
  return state.hovered || state.focused || state.menuOpen
}
