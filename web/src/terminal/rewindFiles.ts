import type { ConvoEntry } from './conversation'

// Claude Code's built-in file editing tools whose changes are tracked by
// Claude Code's own Rewind checkpoints (Bash changes are NOT undone by Rewind).
export function isEditTool(name: string): boolean {
  return name === 'Edit' || name === 'MultiEdit' || name === 'Write' || name === 'NotebookEdit'
}

export function rewindFileBase(path: string): string {
  const first = path.split('\n')[0].trim().replace(/[\\/]+$/, '')
  if (!first) return ''
  return first.split(/[\\/]/).pop()?.trim() ?? ''
}

export interface RewindEditedFile {
  path: string
  name: string
}

// rewindEditedFiles collects the distinct files modified by Claude's edit
// tools (Write/Edit/MultiEdit/NotebookEdit) in active entries strictly after
// the target user message, preserving first-seen order. Failed tool calls,
// Bash edits, and already-gone entries are ignored.
export function rewindEditedFiles(entries: readonly ConvoEntry[], targetId: string): RewindEditedFile[] {
  if (!targetId) return []
  let targetIdx = -1
  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (e.role === 'user' && !e.gone && !e.mid && e.id === targetId) {
      targetIdx = i
      break
    }
  }
  if (targetIdx < 0) return []

  const seen = new Set<string>()
  const out: RewindEditedFile[] = []
  for (let i = targetIdx + 1; i < entries.length; i++) {
    const e = entries[i]
    if (e.gone) continue
    for (const p of e.parts) {
      if (p.kind !== 'tool' || !p.tool || p.tool.error) continue
      if (!isEditTool(p.tool.name)) continue
      const rawPath = (p.tool.detail ?? '').split('\n')[0].trim().replace(/[\\/]+$/, '')
      if (!rawPath || seen.has(rawPath)) continue
      const name = rewindFileBase(rawPath)
      if (!name) continue
      seen.add(rawPath)
      out.push({ path: rawPath, name })
    }
  }
  return out
}

export const REWIND_FILES_MAX_SHOWN = 5

export interface FormattedRewindFiles {
  shown: { label: string; path: string }[]
  more: number
  total: number
}

// formatRewindFiles prepares edited files for display in the rewind confirm
// dialog: shows basenames (disambiguating duplicate basenames with their parent
// directory), capped at maxShown with the remainder reported in `more`.
export function formatRewindFiles(
  files: readonly RewindEditedFile[],
  maxShown = REWIND_FILES_MAX_SHOWN,
): FormattedRewindFiles {
  const nameCounts = new Map<string, number>()
  for (const f of files) {
    nameCounts.set(f.name, (nameCounts.get(f.name) ?? 0) + 1)
  }
  const limit = Math.max(0, maxShown)
  const shown = files.slice(0, limit).map((f) => {
    let label = f.name
    if ((nameCounts.get(f.name) ?? 0) > 1) {
      const segs = f.path.replace(/[\\/]+$/, '').split(/[\\/]/).filter(Boolean)
      if (segs.length >= 2) label = segs.slice(-2).join('/')
    }
    return { label, path: f.path }
  })
  return {
    shown,
    more: Math.max(0, files.length - shown.length),
    total: files.length,
  }
}

export type RewindMode = 'conversation' | 'code'

export interface RewindDialogState {
  hasCodeOption: boolean
  mode: RewindMode
  danger: boolean
  bodyKey: 'rewind.confirmBody' | 'rewind.confirmCodeBody'
  confirmKey: 'rewind.confirmTitle' | 'rewind.confirmCode'
}

export function rewindDialogState(mode: RewindMode, filesCount: number): RewindDialogState {
  const hasCodeOption = filesCount > 0
  const effective: RewindMode = hasCodeOption && mode === 'code' ? 'code' : 'conversation'
  const danger = effective === 'code'
  return {
    hasCodeOption,
    mode: effective,
    danger,
    bodyKey: danger ? 'rewind.confirmCodeBody' : 'rewind.confirmBody',
    confirmKey: danger ? 'rewind.confirmCode' : 'rewind.confirmTitle',
  }
}

// Warn in the rewind confirmation dialog when the composer holds an unsent
// draft that differs from the rewound message that will be filled in.
export function shouldWarnRewindDraft(currentDraft: string, targetText: string): boolean {
  return currentDraft.trim().length > 0 && currentDraft !== targetText
}

// Preserve the current composer draft before rewind overwrites it, returning
// null when the composer is empty or already matches the restored message.
export function stashRewindDraft(currentDraft: string, restoredText: string): string | null {
  return shouldWarnRewindDraft(currentDraft, restoredText) ? currentDraft : null
}

// Combine restored image attachment labels (in original message order) with the
// rewound text for the web composer.
export function composeRewindDraft(text: string, imageLabels: readonly string[]): string {
  const labels = imageLabels.filter(Boolean)
  if (labels.length === 0) return text
  const head = labels.join(' ')
  return text ? `${head} ${text}` : `${head} `
}

// Whether a user entry in the conversation log can be rewound to: requires a
// stable ID, not mid-turn, not already gone, not marked no_rewind by the
// backend, and either non-empty text or at least one image attachment.
export function canRewindUserEntry(
  entry: Pick<ConvoEntry, 'id' | 'mid' | 'gone' | 'parts' | 'no_rewind'>,
  text: string,
): boolean {
  if (!entry.id || entry.mid || entry.gone || entry.no_rewind) return false
  if (text.trim().length > 0) return true
  return entry.parts.some((p) => p.kind === 'image')
}

// Single shared pattern for attachment labels generated by attach.tsx
// (i18n attach.image / attach.file in zh-CN & en, plus legacy "#id: name").
// Kept in rewindFiles.ts (zero runtime imports) so both attach.tsx and
// standalone node scripts share the exact same rule without duplicating regexes.
const ATTACH_LEGACY_SRC = String.raw`\[(?:图片|文件|Attached (?:image|file)) #[0-9a-zA-Z_-]+[：:] ?[^\]\n]{1,60}\]`
const ATTACH_NUM_SRC = String.raw`\d+(?:-[0-9a-z]+)?`
export const ATTACH_FILE_LABEL_RE = new RegExp(`${ATTACH_LEGACY_SRC}|\\[(?:文件|File) ${ATTACH_NUM_SRC}\\]`, 'g')
export const ATTACH_GUARD_LABEL_RE = new RegExp(
  `${ATTACH_LEGACY_SRC}|\\[(?:文件|File) ${ATTACH_NUM_SRC}\\]|\\[(?:图片|Picture) \\d+-[0-9a-z]+\\]`,
  'g',
)
export const ATTACH_ALL_LABEL_RE = new RegExp(`${ATTACH_LEGACY_SRC}|\\[(?:图片|Picture|文件|File) ${ATTACH_NUM_SRC}\\]`, 'g')

function normLinesRtrim(s: string): string[] {
  const lines = s
    .replace(/\r\n?/g, '\n')
    .split('\n')
    .map((line) => line.replace(/[ \t]+$/, ''))
  while (lines.length > 0 && lines[lines.length - 1] === '') lines.pop()
  return lines
}

function hasExactLineSlice(haystack: readonly string[], needle: readonly string[]): boolean {
  if (needle.length === 0 || needle.every((l) => l === '')) return false
  const limit = haystack.length - needle.length
  for (let i = 0; i <= limit; i++) {
    let ok = true
    for (let j = 0; j < needle.length; j++) {
      if (haystack[i + j] !== needle[j]) {
        ok = false
        break
      }
    }
    if (ok) return true
  }
  return false
}

// Remove attachment labels from raw that already appear verbatim in currentDraft
// (so clicking Resend never inserts a duplicate copy of the same attachment),
// while preserving leading indentation on non-attachment lines.
function stripExistingAttachLabels(raw: string, currentDraft: string): string {
  const existing = new Set<string>()
  for (const m of currentDraft.matchAll(ATTACH_ALL_LABEL_RE)) {
    existing.add(m[0])
  }
  if (existing.size === 0) return raw
  let removed = false
  const next = raw.replace(ATTACH_ALL_LABEL_RE, (m, offset, full) => {
    if (!existing.has(m)) return m
    removed = true
    // Consume a single trailing space inserted by attach() + ' ' when removing
    // the label, without eating leading indentation on subsequent lines.
    return full[offset + m.length] === ' ' ? '\x00' : ''
  })
  if (!removed) return raw
  return next.replace(/\x00 /g, '').replace(/\x00/g, '')
}

// Merge a pending message being put back into the composer on "Resend" without
// appending a second duplicate copy when auto-putBack already restored it.
// Leading indentation is preserved (only trailing horizontal whitespace per
// line is ignored); trailing space after an attachment label does not break
// matching and duplicate attachment labels are never inserted twice. When
// uncertain whether raw is already in currentDraft, raw is appended rather
// than silently dropped.
export function mergeResendDraft(currentDraft: string, raw: string, was?: string): string {
  if (!currentDraft.trim()) return raw
  const curLines = normLinesRtrim(currentDraft)
  const rawLines = normLinesRtrim(raw)
  if (hasExactLineSlice(curLines, rawLines)) return currentDraft
  if (was) {
    const wasLines = normLinesRtrim(was)
    if (hasExactLineSlice(curLines, wasLines)) return currentDraft
  }
  const deduped = stripExistingAttachLabels(raw, currentDraft)
  if (!deduped.trim()) return currentDraft
  const dedupLines = normLinesRtrim(deduped)
  if (hasExactLineSlice(curLines, dedupLines)) return currentDraft
  return currentDraft.replace(/\s+$/, '') + '\n' + deduped
}
