import type { ConvoEvent } from './conversation'
import type { Verb } from './convoItems'

export type TaskIconKind = 'cmd' | 'agent' | 'monitor'

export interface TaskEventMeta {
  icon: TaskIconKind
  headKey: string
  isCode: boolean
}

const KNOWN_CLI = /^(?:cd|ls|cat|head|tail|grep|rg|fd|find|sed|awk|echo|printf|env|export|sh|bash|zsh|fish|go|git|gh|npm|pnpm|yarn|npx|node|bun|deno|python|python3|pip|uv|pytest|cargo|rustc|make|cmake|docker|kubectl|helm|ssh|scp|rsync|curl|wget|tar|zip|unzip|chmod|chown|cp|mv|rm|mkdir|touch|ln|kill|ps|ss|lsof|tmux|herdr|playwright|vite|tsc|eslint|prettier)\b/

// Whether a background command's text is a raw shell command (rendered in
// monospace) rather than a human-readable description (rendered in UI font).
export function looksLikeShellCommand(raw: string): boolean {
  const s = raw.trim()
  if (!s) return false
  if (s.includes('\n')) return true
  if (/^(?:\.\.?\/|\/|~\/|\$\s|[A-Z_][A-Z0-9_]*=\S)/.test(s)) return true
  if (/(?:&&|\|\||[;|]\s|>>?|2>&1|\$\(|`)/.test(s)) return true
  const first = s.split(/\s+/)[0]
  if (/^[a-z0-9._-]+$/.test(first)) {
    if (KNOWN_CLI.test(s)) return true
    if (/\s(?:--?[a-zA-Z0-9]|\.\.?\/|\/|~\/)/.test(s)) return true
  }
  return false
}

// Structured presentation metadata for background task events (ConvoEvent
// with kind === 'task'): icon kind, i18n key for the status prefix, and
// whether the task's name should use monospace (only raw shell commands).
export function taskEventMeta(ev: Pick<ConvoEvent, 'task' | 'status' | 'text'>): TaskEventMeta {
  const icon: TaskIconKind = ev.task === 'agent' || ev.task === 'monitor' ? ev.task : 'cmd'
  const status = ev.status === 'failed' || ev.status === 'stopped' || ev.status === 'waiting' ? ev.status : 'done'
  return {
    icon,
    headKey: `convo.task.${icon}.${status}`,
    isCode: icon === 'cmd' && looksLikeShellCommand(ev.text ?? ''),
  }
}

// Whether a tool row's object text should use monospace: strictly limited to
// raw shell commands, file paths, and code search patterns (Grep/Glob).
export function toolObjectIsCode(name: string, verb: Verb | null, hasTitle: boolean, hasStdin: boolean): boolean {
  if (hasStdin || hasTitle) return false
  if (verb === 'cmd' || verb === 'read' || verb === 'edit' || verb === 'write') return true
  return name === 'Grep' || name === 'Glob'
}

export interface FoldStepPart {
  cat: string
  text: string
  failed: number
  failedText?: string
  rejected: number
  rejectedText?: string
}

export interface FoldStepSummary {
  parts: FoldStepPart[]
  failedTotal: number
  rejectedTotal: number
}

const FOLD_CATEGORY_ORDER = ['cmd', 'edit', 'read', 'search', 'web', 'agent', 'other'] as const

/**
 * Normalizes a tool's call ID so multi-file patch records split by the parser
 * (e.g. OpenCode `call_1` / `call_1#1` or Codex shared `call_1`) map to the
 * same logical invocation when counting calls, errors, and user rejections.
 */
export interface FoldToolInput {
  id?: string
  call_group?: string
  name: string
  error?: boolean
  rejected?: boolean
}

/**
 * Collapses per-file Tool entries that were explicitly split from a single
 * multi-file invocation (sharing a non-empty `call_group`) into one call.
 * Independent invocations whose raw IDs happen to contain `#N` or share an
 * outer code-mode script ID keep `call_group` empty or distinct and are never
 * merged.
 */
export function deduplicateToolCalls<T extends FoldToolInput>(
  tools: readonly T[],
  categoryOf: (name: string) => string,
): { cat: string; error: boolean; rejected: boolean }[] {
  const out: { cat: string; error: boolean; rejected: boolean }[] = []
  const byGroup = new Map<string, number>()
  for (const tl of tools) {
    const cat = categoryOf(tl.name)
    const grp = tl.call_group?.trim() ?? ''
    if (grp) {
      const k = `${cat}\0${grp}`
      const idx = byGroup.get(k)
      if (idx !== undefined) {
        if (tl.rejected) out[idx].rejected = true
        if (tl.error) out[idx].error = true
        continue
      }
      byGroup.set(k, out.length)
    }
    out.push({ cat, error: !!tl.error, rejected: !!tl.rejected })
  }
  return out
}

/**
 * Summarizes tools hidden behind an outer turn fold, surfacing per-category
 * failure and user-rejection counts so errors and denials are never hidden.
 * Multi-file tool invocations sharing a callID count once as a single call and
 * at most once as failed/rejected (per-file counts live separately in edits).
 */
export function summarizeFoldSteps(
  tools: readonly FoldToolInput[],
  categoryOf: (name: string) => string,
  countText: (cat: string, n: number) => string,
  failedPartText: (cat: string, failed: number) => string,
  textCount = 0,
  rejectedPartText?: (cat: string, rejected: number) => string,
): FoldStepSummary {
  const counts = new Map<string, number>()
  const errs = new Map<string, number>()
  const rejs = new Map<string, number>()
  let failedTotal = 0
  let rejectedTotal = 0
  for (const call of deduplicateToolCalls(tools, categoryOf)) {
    const c = call.cat
    counts.set(c, (counts.get(c) ?? 0) + 1)
    if (call.rejected) {
      rejs.set(c, (rejs.get(c) ?? 0) + 1)
      rejectedTotal++
    } else if (call.error) {
      errs.set(c, (errs.get(c) ?? 0) + 1)
      failedTotal++
    }
  }
  const parts: FoldStepPart[] = []
  for (const c of FOLD_CATEGORY_ORDER) {
    const n = counts.get(c)
    if (!n) continue
    const f = errs.get(c) ?? 0
    const r = rejs.get(c) ?? 0
    parts.push({
      cat: c,
      text: countText(c, n),
      failed: f,
      failedText: f > 0 ? failedPartText(c, f) : undefined,
      rejected: r,
      rejectedText: r > 0 && rejectedPartText ? rejectedPartText(c, r) : undefined,
    })
  }
  if (textCount > 0) {
    parts.push({
      cat: 'text',
      text: countText('text', textCount),
      failed: 0,
      rejected: 0,
    })
  }
  return { parts, failedTotal, rejectedTotal }
}
