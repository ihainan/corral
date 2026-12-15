import type { ConvoEntry, ConvoHunk, ConvoPart, ConvoTool, ConvoToolFile } from './conversation'
import type { Category, Step } from './convoItems'
import { isTaskToolName } from './activeStep'

export interface VisibleStepEntry {
  step: Step
  /** Stable React key (never bare array index when a step/part/tool id exists). */
  key: string
  /** Stable key for persisted open/full tool state (unique within the group). */
  storageKey: string
  /** True when the tool carried an explicit non-empty tool.id from the log. */
  hasExplicitToolId: boolean
  /** Deduplicated/merged tool payload when isTool is true. */
  tool?: ConvoTool
  isBusy: boolean
  isTool: boolean
  isThinking: boolean
  isNote: boolean
}

export interface WorkGroupVisibility {
  /** Renderable steps after dropping empty thinking blocks, non-error task-list calls,
   *  empty notes, unsupported non-rendering parts, and strictly verified duplicate
   *  records of the same tool call. */
  visibleSteps: VisibleStepEntry[]
  /** Steps rendered inside `.convo-work-body` when expanded. */
  bodySteps: VisibleStepEntry[]
  /** Single tool step rendered directly as a standalone ToolRow (no outer group header). */
  solo: VisibleStepEntry | null
  /** Live status shown directly on the solo ToolRow when the single tool is unfinished. */
  soloStatus: 'waiting' | 'running' | null
}

export interface CollectVisibleWorkStepsOpts {
  busy?: ConvoPart
  showBusyInHead: boolean
  live: boolean
  moving: boolean
  partKeyOf?: (part: ConvoPart) => string | undefined
}

const isEntryNote = (s: Step): s is ConvoEntry => 'role' in s

function isNoteRenderable(e: ConvoEntry): boolean {
  if (e.role === 'summary') return true
  if (e.parts[0]?.event) return true
  if (e.parts.some((p) => !!p.shell)) return true
  if (e.parts[0]?.trouble) return true
  return e.parts.some((p) => !!p.noted || !!p.text?.trim())
}

function sameHunks(a?: readonly ConvoHunk[], b?: readonly ConvoHunk[]): boolean {
  const al = a?.length ?? 0
  const bl = b?.length ?? 0
  if (al !== bl) return false
  for (let i = 0; i < al; i++) {
    const ha = a![i]
    const hb = b![i]
    if (ha.old_start !== hb.old_start || ha.new_start !== hb.new_start || ha.lines.length !== hb.lines.length) {
      return false
    }
    for (let j = 0; j < ha.lines.length; j++) {
      if (ha.lines[j] !== hb.lines[j]) return false
    }
  }
  return true
}

function sameToolFiles(a?: readonly ConvoToolFile[], b?: readonly ConvoToolFile[]): boolean {
  const al = a?.length ?? 0
  const bl = b?.length ?? 0
  if (al !== bl) return false
  for (let i = 0; i < al; i++) {
    const fa = a![i]
    const fb = b![i]
    if (fa.path !== fb.path || (fa.add ?? 0) !== (fb.add ?? 0) || (fa.del ?? 0) !== (fb.del ?? 0)) return false
    if (!sameHunks(fa.patch, fb.patch)) return false
  }
  return true
}

function compatibleText(a?: string, b?: string): boolean {
  const ta = (a ?? '').trim()
  const tb = (b ?? '').trim()
  return !ta || !tb || ta === tb
}

function compatibleOptional(a: string | undefined, b: string | undefined): boolean {
  return a === undefined || b === undefined || a === b
}

function compatibleHunks(a?: readonly ConvoHunk[], b?: readonly ConvoHunk[]): boolean {
  if (!a?.length || !b?.length) return true
  return sameHunks(a, b)
}

function compatibleFiles(a?: readonly ConvoToolFile[], b?: readonly ConvoToolFile[]): boolean {
  if (!a?.length || !b?.length) return true
  return sameToolFiles(a, b)
}

// Conservative duplicate-record check: ONLY merges when two records are
// demonstrably snapshots of the exact same single tool invocation (same
// non-empty id & name, NEITHER carries a call_group, title/detail/patch/old/new/
// files match or one side is empty, and at least one is a progression from
// unfinished -> finished or an exact byte-for-byte replay).
// Whenever in doubt (e.g. Codex code-mode calling apply_patch twice on the
// same file with the same outer call_id, or distinct multi-file splits), returns
// false so NO content or diff lines are ever lost.
export function isDuplicateToolRecord(prev: ConvoTool, next: ConvoTool): boolean {
  const prevId = prev.id?.trim() ?? ''
  const nextId = next.id?.trim() ?? ''
  if (!prevId || prevId !== nextId) return false
  if (prev.name !== next.name) return false
  // Multi-file splits / grouped invocations must NEVER be collapsed into one row.
  if (prev.call_group?.trim() || next.call_group?.trim()) return false
  if (!compatibleText(prev.title, next.title)) return false
  if (!compatibleText(prev.detail, next.detail)) return false
  if (!compatibleOptional(prev.old, next.old)) return false
  if (!compatibleOptional(prev.new, next.new)) return false
  if (!compatibleHunks(prev.patch, next.patch)) return false
  if (!compatibleFiles(prev.files, next.files)) return false

  // Progression from an unfinished record to a later snapshot (running or done)
  // of the exact same call.
  if (!prev.done) return true

  // Both are already done: ONLY treat as a duplicate replay if every meaningful
  // payload field is identical (or empty on one side without conflicting edits).
  if (!next.done) return false
  if (Boolean(prev.error) !== Boolean(next.error)) return false
  if (Boolean(prev.rejected) !== Boolean(next.rejected)) return false
  if (Boolean(prev.same) !== Boolean(next.same)) return false
  if ((prev.add ?? 0) !== (next.add ?? 0) || (prev.del ?? 0) !== (next.del ?? 0)) return false
  if ((prev.patch?.length ?? 0) !== (next.patch?.length ?? 0)) return false
  if ((prev.files?.length ?? 0) !== (next.files?.length ?? 0)) return false
  if ((prev.old ?? '') !== (next.old ?? '') || (prev.new ?? '') !== (next.new ?? '')) return false
  if ((prev.title ?? '').trim() !== (next.title ?? '').trim()) return false
  if ((prev.detail ?? '').trim() !== (next.detail ?? '').trim()) return false
  if ((prev.result ?? '') !== (next.result ?? '')) return false
  return true
}

function mergeDuplicateTool(prev: ConvoTool, next: ConvoTool): ConvoTool {
  const nextHasRes = !!(next.result && next.result.trim())
  const prevHasRes = !!(prev.result && prev.result.trim())
  return {
    ...prev,
    ...next,
    title: next.title || prev.title,
    detail: next.detail || prev.detail,
    agent_id: next.agent_id || prev.agent_id,
    done: Boolean(prev.done || next.done),
    error: next.error !== undefined ? next.error : prev.error,
    rejected: next.rejected !== undefined ? next.rejected : prev.rejected,
    result: nextHasRes ? next.result : prevHasRes ? prev.result : (next.result ?? prev.result),
    result_tail: next.result_tail ?? prev.result_tail,
    patch: next.patch?.length ? next.patch : prev.patch,
    files: next.files?.length ? next.files : prev.files,
    old: next.old !== undefined ? next.old : prev.old,
    new: next.new !== undefined ? next.new : prev.new,
    add: next.add !== undefined ? next.add : prev.add,
    del: next.del !== undefined ? next.del : prev.del,
    started_at: prev.started_at || next.started_at,
  }
}

function allocateUniqueKey(base: string, used: Set<string>, disambiguator?: string): string {
  if (!used.has(base)) {
    used.add(base)
    return base
  }
  if (disambiguator) {
    const withDis = `${base}#${disambiguator}`
    if (!used.has(withDis)) {
      used.add(withDis)
      return withDis
    }
  }
  let n = 2
  while (used.has(`${base}#${n}`)) n++
  const key = `${base}#${n}`
  used.add(key)
  return key
}

// Scopes persisted ToolRow open/full state to the owning conversation so steps
// without an explicit tool.id (keyed by seq.part) never collide across sessions,
// while still remembering open state when switching away and back to the same
// conversation. When no conversation scope is available, steps lacking an
// explicit tool.id return '' so they are never written into the shared map.
export function toolShownStorageKey(
  scope: string | undefined,
  stepKey: string,
  hasExplicitToolId: boolean,
): string {
  const k = stepKey.trim()
  if (!k) return ''
  const s = scope?.trim() ?? ''
  if (s) return `${s}\0${k}`
  return hasExplicitToolId ? k : ''
}

// Classifies a work group's renderable steps and decides whether it renders as
// a standalone single ToolRow (solo) or a collapsible group.
// Rules:
// - Invisible/non-rendering items (empty thinking blocks, non-error task-list
//   calls, empty notes, image/non-step parts, and strictly verified duplicate
//   records of the same tool call) never turn a single tool into a collapsible group.
// - Turn liveness (`live`) does NOT block solo rendering: a single visible tool
//   step renders directly as ToolRow whether the turn is finished, still live
//   waiting for the next step, waiting for approval, or running without a
//   bottom RunningStatusBar.
export function collectVisibleWorkSteps(
  steps: readonly Step[],
  opts: CollectVisibleWorkStepsOpts,
): WorkGroupVisibility {
  const visibleSteps: VisibleStepEntry[] = []
  const usedKeys = new Set<string>()
  const toolEntriesById = new Map<string, VisibleStepEntry[]>()

  for (let i = 0; i < steps.length; i++) {
    const s = steps[i]
    if (isEntryNote(s)) {
      if (!isNoteRenderable(s)) continue
      const tr = s.parts[0]?.trouble
      const noteBase = 'note:' + (s.id || ('e' + s.seq)) + (tr ? ':' + [tr.kind, tr.name ?? '', tr.status ?? ''].join('|') : '')
      const key = allocateUniqueKey(noteBase, usedKeys, String(s.seq))
      visibleSteps.push({
        step: s,
        key,
        storageKey: key,
        hasExplicitToolId: false,
        isBusy: false,
        isTool: false,
        isThinking: false,
        isNote: true,
      })
      continue
    }

    if (s.tool) {
      if (isTaskToolName(s.tool.name) && !s.tool.error) continue
      const toolId = s.tool.id?.trim() ?? ''
      if (toolId) {
        const existingList = toolEntriesById.get(toolId)
        const dup = existingList?.find((e) => e.tool && isDuplicateToolRecord(e.tool, s.tool!))
        if (dup && dup.tool) {
          dup.tool = mergeDuplicateTool(dup.tool, s.tool)
          dup.isBusy = dup.isBusy || s === opts.busy
          continue
        }
      }
      const pk = opts.partKeyOf?.(s)
      const baseKey = toolId ? `tool:${toolId}` : `tool-part:${pk ?? i}`
      const key = allocateUniqueKey(baseKey, usedKeys, pk ?? (s.tool.detail?.trim() || undefined))
      const entry: VisibleStepEntry = {
        step: s,
        key,
        storageKey: key,
        hasExplicitToolId: !!toolId,
        tool: s.tool,
        isBusy: s === opts.busy,
        isTool: true,
        isThinking: false,
        isNote: false,
      }
      visibleSteps.push(entry)
      if (toolId) {
        const list = toolEntriesById.get(toolId)
        if (list) list.push(entry)
        else toolEntriesById.set(toolId, [entry])
      }
      continue
    }

    if (s.kind === 'thinking') {
      if (!s.text?.trim()) continue
      const pk = opts.partKeyOf?.(s)
      const key = allocateUniqueKey(`think:${pk ?? i}`, usedKeys)
      visibleSteps.push({
        step: s,
        key,
        storageKey: key,
        hasExplicitToolId: false,
        isBusy: s === opts.busy,
        isTool: false,
        isThinking: true,
        isNote: false,
      })
    }
  }

  let solo: VisibleStepEntry | null = null
  let soloStatus: 'waiting' | 'running' | null = null
  if (visibleSteps.length === 1 && visibleSteps[0].isTool && visibleSteps[0].tool) {
    const only = visibleSteps[0]
    const tl = only.tool!
    if (tl.done) {
      solo = only
      soloStatus = null
    } else if (opts.live && !opts.moving) {
      solo = only
      soloStatus = 'waiting'
    } else if (opts.live && opts.moving && opts.showBusyInHead) {
      solo = only
      soloStatus = 'running'
    } else if (!opts.live) {
      solo = only
      soloStatus = null
    }
  }

  const bodySteps = solo
    ? [solo]
    : opts.showBusyInHead
      ? visibleSteps.filter((e) => !e.isBusy)
      : visibleSteps

  return { visibleSteps, bodySteps, solo, soloStatus }
}

export function normalizeStepText(s: string): string {
  return s.replace(/\s+/g, ' ').trim().toLowerCase()
}

export interface ResolveWorkHeaderOpts {
  open: boolean
  summaryTools: readonly ConvoTool[]
  /** First thinking text when summaryTools is empty (thinking-only group). */
  thoughtTitleText?: string
  /** Number of visible thinking blocks in bodySteps (for thinking-only expanded header). */
  thoughtCount: number
  /** Number of visible note entries in bodySteps (for note-only fallback). */
  noteCount: number
  /** Normalized or raw visible/accessible texts of every rendered child row in bodySteps. */
  childRowTexts: readonly string[]
  /** When the group has no summary tools and no thinking text (e.g. live between steps). */
  fallbackHead: string
  categoryOf: (name: string) => Category
  saidOf: (cat: Category, tools: ConvoTool[]) => string
  countOf: (cat: Category, n: number) => string
  sep: string
  thinkingLabel: string
  thinkingCountLabel: (n: number) => string
  noteCountLabel: (n: number) => string
  stepsLabel: string
}

export interface ResolvedWorkHeader {
  text: string
  /** True when showing a collapsed thinking-only title (so sr-only "Thinking " prefix applies). */
  isThoughtTitle: boolean
}

const CATEGORY_ORDER: readonly Category[] = ['edit', 'cmd', 'read', 'search', 'web', 'agent', 'other']

function uniqueEditFileCount(editTools: readonly ConvoTool[]): number {
  const paths = new Set<string>()
  for (const tl of editTools) {
    const p = (tl.detail ?? '').split('\n')[0].trim()
    if (p) paths.add(p)
  }
  return paths.size
}

// Resolves the collapsible work group header text for both collapsed and expanded
// states. Collapsed wording stays unchanged; expanded wording switches to count
// phrasing whenever the specific summary would duplicate (or repeat the single
// command/single edited file/thinking title of) any rendered child row.
export function resolveWorkHeaderText(opts: ResolveWorkHeaderOpts): ResolvedWorkHeader {
  const { summaryTools, open, categoryOf, saidOf, countOf, sep } = opts
  const counts = new Map<Category, number>()
  const byCat = new Map<Category, ConvoTool[]>()
  for (const tl of summaryTools) {
    const c = categoryOf(tl.name)
    counts.set(c, (counts.get(c) ?? 0) + 1)
    const arr = byCat.get(c)
    if (arr) arr.push(tl)
    else byCat.set(c, [tl])
  }

  const activeCats = CATEGORY_ORDER.filter((c) => counts.has(c))
  if (activeCats.length > 0) {
    const collapsedSum = activeCats.map((c) => saidOf(c, byCat.get(c)!)).join(sep)
    if (!open) {
      return { text: collapsedSum, isThoughtTitle: false }
    }
    const childSet = new Set(opts.childRowTexts.map(normalizeStepText).filter(Boolean))
    const countSum = activeCats.map((c) => countOf(c, counts.get(c)!)).join(sep)

    let useCount = childSet.has(normalizeStepText(collapsedSum))
    if (!useCount && activeCats.length === 1) {
      const onlyCat = activeCats[0]
      const onlyTools = byCat.get(onlyCat)!
      if (onlyCat === 'cmd' && onlyTools.length === 1) {
        useCount = true
      } else if (onlyCat === 'edit' && uniqueEditFileCount(onlyTools) === 1) {
        useCount = true
      }
    }

    let candidate = useCount ? countSum : collapsedSum
    if (childSet.has(normalizeStepText(candidate))) {
      candidate = countSum
    }
    if (childSet.has(normalizeStepText(candidate))) {
      candidate = opts.stepsLabel
    }
    if (childSet.has(normalizeStepText(candidate))) {
      candidate = `${opts.stepsLabel} (${summaryTools.length})`
    }
    return { text: candidate, isThoughtTitle: false }
  }

  if (opts.thoughtTitleText !== undefined) {
    if (!open) {
      return {
        text: opts.thoughtTitleText || opts.thinkingLabel,
        isThoughtTitle: !!opts.thoughtTitleText,
      }
    }
    const childSet = new Set(opts.childRowTexts.map(normalizeStepText).filter(Boolean))
    let candidate = opts.thinkingCountLabel(Math.max(1, opts.thoughtCount))
    if (childSet.has(normalizeStepText(candidate))) {
      candidate = opts.stepsLabel
    }
    return { text: candidate, isThoughtTitle: false }
  }

  if (!open) {
    return { text: opts.fallbackHead, isThoughtTitle: false }
  }
  const childSet = new Set(opts.childRowTexts.map(normalizeStepText).filter(Boolean))
  let candidate = opts.fallbackHead
  if (childSet.has(normalizeStepText(candidate))) {
    candidate = opts.noteCount > 0 ? opts.noteCountLabel(opts.noteCount) : opts.stepsLabel
  }
  if (childSet.has(normalizeStepText(candidate))) {
    candidate = `${opts.stepsLabel} (${Math.max(1, opts.noteCount)})`
  }
  return { text: candidate, isThoughtTitle: false }
}
