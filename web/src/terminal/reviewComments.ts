import { local, onClearUserStorage } from '../storage'
import type { ConvoHunk } from './conversation'

export type ReviewLineKind = 'add' | 'del' | 'ctx'
export type ReviewAgainst = 'work' | 'base'

export interface ReviewCommentScope {
  sid: string
  pane: string
  against: ReviewAgainst
}

export interface ReviewComment {
  id: string
  path: string
  kind: ReviewLineKind
  line: number
  code: string
  text: string
  stale?: boolean
  createdAt: number
}

export interface ReviewDiffFile {
  path: string
  hunks?: ConvoHunk[]
  cut?: boolean
  omitted?: boolean
  binary?: boolean
}

export interface ReviewCommentStorageLike {
  get(key: string): string | null
  set(key: string, value: string): void
  remove(key: string): void
}

export const REVIEW_COMMENTS_PREFIX = 'corral.reviewComments.'
export const REVIEW_COMMENTS_EVENT = 'corral:review-comments'

export function reviewCommentScopeKey(scope: ReviewCommentScope): string {
  return `${REVIEW_COMMENTS_PREFIX}${encodeURIComponent(scope.sid)}|${encodeURIComponent(scope.pane)}|${scope.against}`
}

export function diffLineKindFromPrefix(prefix: string): ReviewLineKind {
  if (prefix === '+') return 'add'
  if (prefix === '-') return 'del'
  return 'ctx'
}

// Deleted lines take the old file line number; added and context lines take the new file line number.
export function diffLineNumber(kind: ReviewLineKind, oldLine: number, newLine: number): number {
  return kind === 'del' ? oldLine : newLine
}

export function reviewCommentSide(kind: ReviewLineKind): 'del' | 'new' {
  return kind === 'del' ? 'del' : 'new'
}

export function reviewCommentSideKey(kind: ReviewLineKind, line: number): string {
  return `${reviewCommentSide(kind)}\x00${line}`
}

export function reviewCommentLineId(path: string, kind: ReviewLineKind, line: number): string {
  return `${path}\x00${reviewCommentSide(kind)}\x00${line}`
}

export function collectDiffLines(hunks: readonly ConvoHunk[]): {
  lines: Map<string, string>
  maxOld: number
  maxNew: number
} {
  const lines = new Map<string, string>()
  let maxOld = 0
  let maxNew = 0
  for (const h of hunks) {
    let o = h.old_start
    let n = h.new_start
    for (const raw of h.lines) {
      const kind = diffLineKindFromPrefix(raw[0] ?? ' ')
      const line = diffLineNumber(kind, o, n)
      if (kind === 'del') {
        if (o > maxOld) maxOld = o
        o++
      } else if (kind === 'add') {
        if (n > maxNew) maxNew = n
        n++
      } else {
        if (o > maxOld) maxOld = o
        if (n > maxNew) maxNew = n
        o++
        n++
      }
      lines.set(reviewCommentSideKey(kind, line), raw.slice(1))
    }
  }
  return { lines, maxOld, maxNew }
}

// Reconcile stored comments against a freshly loaded diff. Comments whose line
// disappeared or changed content stay preserved with `stale: true` and keep
// their original `code` intact so sending still quotes the reviewed line.
export function reconcileReviewComments(
  comments: readonly ReviewComment[],
  files: readonly ReviewDiffFile[],
  opts?: { more?: boolean },
): ReviewComment[] {
  if (!comments.length) return comments as ReviewComment[]
  const fileMap = new Map<string, ReviewDiffFile>()
  for (const f of files) fileMap.set(f.path, f)

  const lineCache = new Map<string, ReturnType<typeof collectDiffLines>>()
  const linesOf = (f: ReviewDiffFile) => {
    let hit = lineCache.get(f.path)
    if (!hit) {
      hit = collectDiffLines(f.hunks ?? [])
      lineCache.set(f.path, hit)
    }
    return hit
  }

  let changed = false
  const next = comments.map((c) => {
    const f = fileMap.get(c.path)
    if (!f) {
      if (opts?.more) return c
      if (c.stale) return c
      changed = true
      return { ...c, stale: true }
    }
    if (f.binary) {
      if (c.stale) return c
      changed = true
      return { ...c, stale: true }
    }
    if (f.omitted && (!f.hunks || f.hunks.length === 0)) {
      return c
    }
    const { lines, maxOld, maxNew } = linesOf(f)
    const key = reviewCommentSideKey(c.kind, c.line)
    if (lines.has(key)) {
      const stale = lines.get(key) !== c.code
      if (Boolean(c.stale) === stale) return c
      changed = true
      return stale ? { ...c, stale: true } : { ...c, stale: false }
    }
    if (f.cut && (c.kind === 'del' ? c.line > maxOld : c.line > maxNew)) {
      return c
    }
    if (c.stale) return c
    changed = true
    return { ...c, stale: true }
  })
  return changed ? next : (comments as ReviewComment[])
}

export function upsertReviewComment(
  comments: readonly ReviewComment[],
  input: {
    path: string
    kind: ReviewLineKind
    line: number
    code: string
    text: string
    now?: number
    keepOriginalCode?: boolean
  },
): ReviewComment[] {
  const id = reviewCommentLineId(input.path, input.kind, input.line)
  const trimmed = input.text.trim()
  if (!trimmed) {
    return comments.filter((c) => c.id !== id)
  }
  const idx = comments.findIndex((c) => c.id === id)
  if (idx >= 0) {
    const prev = comments[idx]
    const updated: ReviewComment = {
      ...prev,
      text: trimmed,
      code: input.keepOriginalCode || prev.stale ? prev.code : input.code,
      stale: input.keepOriginalCode || prev.stale ? prev.stale : false,
    }
    return comments.map((c, i) => (i === idx ? updated : c))
  }
  const created: ReviewComment = {
    id,
    path: input.path,
    kind: input.kind,
    line: input.line,
    code: input.code,
    text: trimmed,
    stale: false,
    createdAt: input.now ?? Date.now(),
  }
  return [...comments, created]
}

export function removeReviewComment(comments: readonly ReviewComment[], id: string): ReviewComment[] {
  const next = comments.filter((c) => c.id !== id)
  return next.length === comments.length ? (comments as ReviewComment[]) : next
}

export function removeReviewCommentsByIds(
  comments: readonly ReviewComment[],
  ids: ReadonlySet<string>,
): ReviewComment[] {
  if (ids.size === 0) return comments as ReviewComment[]
  const next = comments.filter((c) => !ids.has(c.id))
  return next.length === comments.length ? (comments as ReviewComment[]) : next
}

// Removes only comments whose id AND text still match the exact snapshot that
// was sent, so editing a comment on the same line while the send request is in
// flight never loses the user's newer revision.
export function removeMatchingReviewComments(
  comments: readonly ReviewComment[],
  sentTextsById: ReadonlyMap<string, string>,
): ReviewComment[] {
  if (sentTextsById.size === 0) return comments as ReviewComment[]
  const next = comments.filter((c) => !(sentTextsById.has(c.id) && sentTextsById.get(c.id) === c.text))
  return next.length === comments.length ? (comments as ReviewComment[]) : next
}

export function sortReviewComments(
  comments: readonly ReviewComment[],
  fileOrder?: readonly string[],
): ReviewComment[] {
  const rank = new Map<string, number>()
  if (fileOrder) {
    fileOrder.forEach((p, i) => {
      if (!rank.has(p)) rank.set(p, i)
    })
  }
  return [...comments].sort((a, b) => {
    const ra = rank.has(a.path) ? rank.get(a.path)! : Number.MAX_SAFE_INTEGER
    const rb = rank.has(b.path) ? rank.get(b.path)! : Number.MAX_SAFE_INTEGER
    if (ra !== rb) return ra - rb
    if (a.path !== b.path) return a.path < b.path ? -1 : 1
    if (a.line !== b.line) return a.line - b.line
    const sa = a.kind === 'del' ? 0 : 1
    const sb = b.kind === 'del' ? 0 : 1
    if (sa !== sb) return sa - sb
    if (a.createdAt !== b.createdAt) return a.createdAt - b.createdAt
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
  })
}

// Canonical English-punctuated format shared across zh and en UI so agents parse
// file paths, line numbers, quoted code, and comments reliably.
export function formatReviewCommentsMessage(
  comments: readonly ReviewComment[],
  fileOrder?: readonly string[],
): string {
  const sorted = sortReviewComments(comments, fileOrder)
  if (!sorted.length) return ''
  const blocks = sorted.map((c, i) => {
    const loc = c.kind === 'del' ? `${c.path}:${c.line} (removed line)` : `${c.path}:${c.line}`
    const quoted = `   > ${c.code}`
    const body = c.text
      .replace(/\r\n?/g, '\n')
      .split('\n')
      .map((line) => `   ${line}`)
      .join('\n')
    return `${i + 1}. ${loc}\n${quoted}\n${body}`
  })
  return `Review comments on the current changes:\n\n${blocks.join('\n\n')}`
}

export interface ParsedReviewCommentsMessage {
  commentCount: number
  files: { path: string; baseName: string; count: number }[]
}

const REVIEW_MSG_HEADER = 'Review comments on the current changes:\n\n'
const REVIEW_BLOCK_HEAD_RX = /^(\d+)\. ([^\n]+?):(\d+)(?: \(removed line\))?$/

// Strictly recognizes messages generated by `formatReviewCommentsMessage`.
// Returns null for ordinary user prose so hand-written messages are never folded.
export function parseReviewCommentsMessage(text: string): ParsedReviewCommentsMessage | null {
  if (!text) return null
  const norm = text.replace(/\r\n?/g, '\n').replace(/\s+$/, '')
  if (!norm.startsWith(REVIEW_MSG_HEADER)) return null
  const body = norm.slice(REVIEW_MSG_HEADER.length)
  if (!body) return null

  const lines = body.split('\n')
  const fileCounts = new Map<string, number>()
  const fileOrder: string[] = []
  let expectedIndex = 1
  let i = 0

  while (i < lines.length) {
    const head = REVIEW_BLOCK_HEAD_RX.exec(lines[i])
    if (!head) return null
    const num = Number(head[1])
    const path = head[2].trim()
    const lineNo = Number(head[3])
    if (num !== expectedIndex || !path || !Number.isFinite(lineNo) || lineNo < 1) return null
    i++

    // Line 2 MUST be the 3-space indented quote line (`   > ...`).
    if (i >= lines.length || !lines[i].startsWith('   > ')) return null
    i++

    // Following lines MUST be 3-space indented comment body lines (at least one non-empty).
    let hasBody = false
    while (i < lines.length) {
      const l = lines[i]
      if (l === '') {
        // Blank line either separates blocks (next line starts the next numbered item)
        // or is an internal blank line inside a multi-paragraph comment (next line starts with '   ').
        if (i + 1 >= lines.length) return null
        if (REVIEW_BLOCK_HEAD_RX.test(lines[i + 1])) {
          i++
          break
        }
        if (lines[i + 1].startsWith('   ')) {
          i++
          continue
        }
        return null
      }
      if (!l.startsWith('   ')) return null
      if (l.trim().length > 0) hasBody = true
      i++
    }
    if (!hasBody) return null

    if (!fileCounts.has(path)) {
      fileCounts.set(path, 0)
      fileOrder.push(path)
    }
    fileCounts.set(path, (fileCounts.get(path) ?? 0) + 1)
    expectedIndex++
  }

  const commentCount = expectedIndex - 1
  if (commentCount <= 0) return null
  const files = fileOrder.map((path) => {
    const slash = path.lastIndexOf('/')
    return {
      path,
      baseName: slash >= 0 ? path.slice(slash + 1) || path : path,
      count: fileCounts.get(path) ?? 1,
    }
  })
  return { commentCount, files }
}

function parseStoredComments(raw: string | null): ReviewComment[] | null {
  if (raw === null) return null
  try {
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const out: ReviewComment[] = []
    for (const item of parsed) {
      if (!item || typeof item !== 'object') continue
      const r = item as Record<string, unknown>
      if (typeof r.path !== 'string' || !r.path) continue
      const kind: ReviewLineKind = r.kind === 'add' || r.kind === 'del' || r.kind === 'ctx' ? r.kind : 'ctx'
      if (typeof r.line !== 'number' || !Number.isFinite(r.line) || r.line < 1) continue
      if (typeof r.code !== 'string') continue
      if (typeof r.text !== 'string' || !r.text.trim()) continue
      const line = Math.trunc(r.line)
      const id = typeof r.id === 'string' && r.id ? r.id : reviewCommentLineId(r.path, kind, line)
      const createdAt = typeof r.createdAt === 'number' && Number.isFinite(r.createdAt) ? r.createdAt : 0
      out.push({
        id,
        path: r.path,
        kind,
        line,
        code: r.code,
        text: r.text.trim(),
        stale: r.stale === true,
        createdAt,
      })
    }
    return out
  } catch {
    return []
  }
}

export function createReviewCommentStore(storage?: ReviewCommentStorageLike | null) {
  const mem = new Map<string, ReviewComment[]>()
  const memOnly = new Set<string>()

  const notify = (key: string) => {
    if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
      window.dispatchEvent(new CustomEvent(REVIEW_COMMENTS_EVENT, { detail: { key } }))
    }
  }

  return {
    load(scope: ReviewCommentScope): ReviewComment[] {
      const key = reviewCommentScopeKey(scope)
      if (!storage || memOnly.has(key)) {
        return [...(mem.get(key) ?? [])]
      }
      try {
        const raw = storage.get(key)
        if (raw === null) {
          if (mem.has(key)) return [...mem.get(key)!]
          return []
        }
        const parsed = parseStoredComments(raw) ?? []
        mem.set(key, parsed)
        return [...parsed]
      } catch {
        memOnly.add(key)
        return [...(mem.get(key) ?? [])]
      }
    },

    save(scope: ReviewCommentScope, comments: readonly ReviewComment[]): void {
      const key = reviewCommentScopeKey(scope)
      const copy = comments.map((c) => ({ ...c }))
      if (!copy.length) {
        mem.delete(key)
        memOnly.delete(key)
        if (storage) {
          try {
            storage.remove(key)
          } catch {
            /* ignore unavailable storage */
          }
        }
        notify(key)
        return
      }
      mem.set(key, copy)
      if (storage) {
        const serialized = JSON.stringify(copy)
        try {
          storage.set(key, serialized)
          const verified = storage.get(key)
          if (verified === serialized) memOnly.delete(key)
          else memOnly.add(key)
        } catch {
          memOnly.add(key)
        }
      } else {
        memOnly.add(key)
      }
      notify(key)
    },

    removeIds(scope: ReviewCommentScope, ids: ReadonlySet<string>): ReviewComment[] {
      const latest = this.load(scope)
      const remaining = removeReviewCommentsByIds(latest, ids)
      this.save(scope, remaining)
      return remaining
    },

    removeMatching(scope: ReviewCommentScope, sentTextsById: ReadonlyMap<string, string>): ReviewComment[] {
      const latest = this.load(scope)
      const remaining = removeMatchingReviewComments(latest, sentTextsById)
      this.save(scope, remaining)
      return remaining
    },

    clear(scope: ReviewCommentScope): void {
      const key = reviewCommentScopeKey(scope)
      mem.delete(key)
      memOnly.delete(key)
      if (storage) {
        try {
          storage.remove(key)
        } catch {
          /* ignore unavailable storage */
        }
      }
      notify(key)
    },

    clearMemory(): void {
      mem.clear()
      memOnly.clear()
    },
  }
}

export const reviewCommentStore = createReviewCommentStore(local)
onClearUserStorage(() => reviewCommentStore.clearMemory())
