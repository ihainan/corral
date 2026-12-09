import { t, type I18nKey } from '../i18n'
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
 * scheduled task firing, or goal check-in/judgement).
 */
export function isWakeNote(it: Item): boolean {
  if (it.kind !== 'note') return false
  for (const p of it.e.parts) {
    if (p.kind !== 'event' || !p.event) continue
    const ev = p.event
    if (WAKE_EVENT_KINDS.has(ev.kind)) return true
    if (ev.kind === 'goal' && !ev.set) return true
    if (ev.kind === 'said' && !!ev.ic && WAKE_SAID_ICONS.has(ev.ic)) return true
  }
  return false
}

/**
 * Computes per-segment folds for finished turns (a non-mid user message
 * followed by a later non-mid user message). Within a finished turn, wake-up
 * notes split the turn into segments: each segment keeps its trailing `text`
 * (or `answer`) visible and folds only its preceding `work`/`text` items when
 * there are at least 2 of them.
 */
export function computeFolds(
  list: readonly Item[],
  tr: (key: I18nKey, params?: Record<string, string | number>) => string = t,
): ConvoFolds {
  const at = new Map<number, FoldEntry>()
  const of = new Map<Item, string>()
  const starts: number[] = []
  list.forEach((it, i) => {
    if (it.kind === 'user' && !it.e.mid) starts.push(i)
  })

  const foldSegment = (segStart: number, segEnd: number, isLast: boolean) => {
    let cut = -1
    for (let j = segEnd - 1; j >= segStart; j--) {
      if (list[j].kind === 'answer') {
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
    if (way.length < 2) return
    const key = 'fold:' + itemKey(list[way[0]])
    const tools: { name: string; error?: boolean }[] = []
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
    const summary = summarizeFoldSteps(
      tools,
      (name) => category(name),
      (c, cnt) => tr(`convo.n.${c}${cnt === 1 ? '1' : ''}` as I18nKey, { n: cnt }),
      (c, f) => tr(c === 'cmd' ? 'convo.fold.errCmdPart' : 'convo.fold.errPart', { n: f }),
      textCount,
    )
    const label = summary.parts.length
      ? summary.parts.map((p) => p.text + (p.failedText ?? '')).join(tr('convo.listSep'))
      : tr('convo.fold.way')
    at.set(way[0], { key, label, summary })
    for (const j of way) of.set(list[j], key)
  }

  starts.forEach((a, s) => {
    const b = starts[s + 1]
    if (b === undefined) return // (the latest turn: as it is)
    let segStart = a + 1
    for (let j = a + 1; j < b; j++) {
      if (isWakeNote(list[j])) {
        if (j > segStart) foldSegment(segStart, j, false)
        segStart = j + 1
      }
    }
    if (segStart < b) foldSegment(segStart, b, true)
  })

  return { at, of }
}
