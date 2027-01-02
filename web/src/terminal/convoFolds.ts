import { getI18nRev, t, type I18nKey } from '../i18n'
import type { ConvoEvent } from './conversation'
import { category, type Item } from './convoItems'
import { itemKey } from './convoSearch'
import { summarizeFoldSteps, type FoldStepSummary } from './stepFormat'

export interface FoldEntry {
  key: string
  label: string
  summary: FoldStepSummary
}

export interface ConvoFolds {
  // Index in `list` of the first item of each fold -> its FoldLine metadata.
  at: Map<number, FoldEntry>
  // Every folded item -> its fold key.
  of: Map<Item, string>
}

const WAKE_EVENT_KINDS = new Set<ConvoEvent['kind']>(['peer', 'task', 'scheduled'])
const WAKE_SAID_ICONS = new Set(['monitor', 'bg', 'agent', 'goal'])

/**
 * Whether a `note` item is an external wake-up notification that prompts the
 * model to speak again within the same user turn (subagent/peer hand-back,
 * background command/agent/monitor task completion, monitor stream event,
 * scheduled task firing, goal check-in/judgement, or notice-level wake-up
 * notifications such as AGY background command / timer notices).
 */
export function isWakeNote(it: Item): boolean {
  if (it.kind !== 'note') return false
  for (const p of it.e.parts) {
    if (p.kind !== 'event' || !p.event) continue
    const ev = p.event
    if (WAKE_EVENT_KINDS.has(ev.kind)) return true
    if (ev.kind === 'goal' && !ev.set) return true
    if (ev.kind === 'notice' && (!ev.level || ev.level === 'notice')) return true
    if (ev.kind === 'said' && !!ev.ic && WAKE_SAID_ICONS.has(ev.ic)) return true
  }
  return false
}

export interface ComputeFoldsOpts {
  /** Also fold the latest turn once it is no longer live (turn ended). */
  foldLatest?: boolean
  /** Cache key (e.g. current UI language) for per-turn fold memoization. */
  lang?: string
  /** Dictionary revision from getI18nRev() so async locale loads invalidate cached summaries. */
  i18nRev?: number
}

// Per-turn memoization keyed by the turn's first user Item reference so long
// conversations (hundreds of finished turns) reuse earlier turns' folds in O(1).
interface CachedTurnFold {
  endItem: Item | null
  foldLatest: boolean
  lang: string
  i18nRev: number
  at: [number, FoldEntry][] // offsets relative to turnStart
  of: [number, string][] // offsets relative to turnStart
}
const turnFoldCache = new WeakMap<Item, CachedTurnFold>()

/**
 * Computes per-segment folds for finished turns (a non-mid user message
 * followed by a later non-mid user message, plus the latest turn when
 * `opts.foldLatest` is true). Within a finished turn, wake-up notes split the
 * turn into segments: each segment keeps its trailing `text` (or `answer` /
 * `turnFooter`) visible and folds its preceding `work`/`text` items.
 */
export function computeFolds(
  list: readonly Item[],
  tr: (key: I18nKey, params?: Record<string, string | number>) => string = t,
  opts?: ComputeFoldsOpts,
): ConvoFolds {
  const at = new Map<number, FoldEntry>()
  const of = new Map<Item, string>()
  const foldLatest = !!opts?.foldLatest
  const lang = opts?.lang ?? (tr === t ? '' : 'custom')
  const i18nRev = opts?.i18nRev ?? (tr === t ? getI18nRev() : 0)
  const starts: number[] = []
  for (let i = 0; i < list.length; i++) {
    const it = list[i]
    if (it.kind === 'user' && !it.e.mid) starts.push(i)
  }

  const foldSegment = (
    segStart: number,
    segEnd: number,
    isLast: boolean,
    outAt: [number, FoldEntry][],
    outOf: [number, string][],
    baseIdx: number,
  ) => {
    let cut = -1
    for (let j = segEnd - 1; j >= segStart; j--) {
      if (list[j].kind === 'answer' || list[j].kind === 'turnFooter') {
        cut = j
        break
      }
    }
    if (cut < 0) {
      if (isLast) return
      let tail = segEnd
      while (tail > segStart && (list[tail - 1].kind === 'note' || list[tail - 1].kind === 'summary')) tail--
      cut = tail
      while (cut > segStart && list[cut - 1].kind === 'text') cut--
    }
    const way: number[] = []
    for (let j = segStart; j < cut; j++) {
      if (list[j].kind === 'work' || list[j].kind === 'text') way.push(j)
    }
    if (way.length === 0) return
    const tools: { id?: string; call_group?: string; name: string; error?: boolean; rejected?: boolean }[] = []
    let textCount = 0
    for (const j of way) {
      const it = list[j]
      if (it.kind === 'text') {
        textCount++
        continue
      }
      if (it.kind !== 'work') continue
      for (const st of it.steps) if ('kind' in st && st.kind === 'tool' && st.tool) tools.push(st.tool)
    }
    // Classic segment fold requires >= 2 items; when foldLatest is enabled on a
    // finished turn, also fold a single Work item containing >= 2 tool calls or
    // any rejected tool so the finished turn always collapses into one summary line.
    const singleMultiWork = foldLatest && way.length === 1 && list[way[0]].kind === 'work' && (tools.length >= 2 || tools.some((tl) => tl.rejected))
    if (way.length < 2 && !singleMultiWork) return
    const key = 'fold:' + itemKey(list[way[0]])
    const summary = summarizeFoldSteps(
      tools,
      (name) => category(name),
      (c, cnt) => tr(`convo.n.${c}${cnt === 1 ? '1' : ''}` as I18nKey, { n: cnt }),
      (c, f) => tr(c === 'cmd' ? 'convo.fold.errCmdPart' : 'convo.fold.errPart', { n: f }),
      textCount,
      (c, r) => tr(c === 'cmd' ? 'convo.fold.rejCmdPart' : 'convo.fold.rejPart', { n: r }),
    )
    const label = summary.parts.length
      ? summary.parts.map((p) => p.text + (p.failedText ?? '') + (p.rejectedText ?? '')).join(tr('convo.listSep'))
      : tr('convo.fold.way')
    outAt.push([way[0] - baseIdx, { key, label, summary }])
    for (const j of way) outOf.push([j - baseIdx, key])
  }

  for (let s = 0; s < starts.length; s++) {
    const a = starts[s]
    const nextStart = starts[s + 1]
    if (nextStart === undefined && !foldLatest) continue // (latest turn stays unfolded unless foldLatest)
    const b = nextStart ?? list.length
    const isCompletedTurn = nextStart !== undefined
    const turnAnchor = list[a]
    const endItem = b > a + 1 ? list[b - 1] : null
    if (isCompletedTurn && tr === t && lang !== 'custom') {
      const cached = turnFoldCache.get(turnAnchor)
      if (cached && cached.endItem === endItem && cached.foldLatest === foldLatest && cached.lang === lang && cached.i18nRev === i18nRev) {
        for (const [off, entry] of cached.at) at.set(a + off, entry)
        for (const [off, k] of cached.of) of.set(list[a + off], k)
        continue
      }
    }
    const localAt: [number, FoldEntry][] = []
    const localOf: [number, string][] = []
    let segStart = a + 1
    for (let j = a + 1; j < b; j++) {
      if (isWakeNote(list[j])) {
        if (j > segStart) foldSegment(segStart, j, false, localAt, localOf, a)
        segStart = j + 1
      }
    }
    if (segStart < b) foldSegment(segStart, b, true, localAt, localOf, a)
    for (const [off, entry] of localAt) at.set(a + off, entry)
    for (const [off, k] of localOf) of.set(list[a + off], k)
    if (isCompletedTurn && tr === t && lang !== 'custom') {
      turnFoldCache.set(turnAnchor, { endItem, foldLatest, lang, i18nRev, at: localAt, of: localOf })
    }
  }

  return { at, of }
}
