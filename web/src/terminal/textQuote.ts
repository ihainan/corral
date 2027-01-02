// Pure helpers for quoting selected source code lines from TextPreview into
// the conversation composer draft (with short path, line range, and length cap).

export const CODE_QUOTE_MAX_LINES = 120
export const CODE_QUOTE_MAX_CHARS = 4000

export function shortQuotePath(path: string): string {
  const norm = path.trim().replace(/\/+/g, '/').replace(/\/+$/, '')
  if (!norm) return path
  const homeShort = norm.replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)/, '~')
  const parts = homeShort.split('/').filter(Boolean)
  if (parts.length <= 4) return homeShort
  return parts.slice(-4).join('/')
}

export function extForQuoteFence(path: string, lang?: string): string {
  if (lang && /^[a-z0-9_+-]+$/i.test(lang)) return lang
  const base = path.slice(path.lastIndexOf('/') + 1)
  const dot = base.lastIndexOf('.')
  if (dot > 0 && dot < base.length - 1) {
    const ext = base.slice(dot + 1).toLowerCase()
    if (/^[a-z0-9_+-]{1,12}$/.test(ext)) return ext
  }
  return ''
}

export function formatCodeSelectionQuote(opts: {
  path: string
  fromLine: number
  toLine: number
  text: string
  lang?: string
}): string {
  const from = Math.max(1, Math.trunc(opts.fromLine))
  const to = Math.max(from, Math.trunc(opts.toLine))
  const label = shortQuotePath(opts.path)
  const rangeTag = from === to ? `L${from}` : `L${from}-L${to}`
  const fence = extForQuoteFence(opts.path, opts.lang)

  let body = opts.text.replace(/\r\n?/g, '\n')
  const lines = body.split('\n')
  let cut = false
  if (lines.length > CODE_QUOTE_MAX_LINES) {
    body = lines.slice(0, CODE_QUOTE_MAX_LINES).join('\n')
    cut = true
  }
  if (body.length > CODE_QUOTE_MAX_CHARS) {
    body = body.slice(0, CODE_QUOTE_MAX_CHARS)
    cut = true
  }
  if (cut) {
    body = body.replace(/\s+$/, '') + '\n…'
  }
  // Ensure fence does not collide with triple backticks inside the quoted text.
  const tickRun = body.includes('```') ? '````' : '```'
  return `> [引用] ${label}:${rangeTag}\n${tickRun}${fence}\n${body}\n${tickRun}`
}

export interface PreviewSelectionQuote {
  fromLine: number
  toLine: number
  rangeLabel: string
  text: string
}

function countNewlines(s: string): number {
  let n = 0
  for (let i = 0; i < s.length; i++) {
    if (s.charCodeAt(i) === 10) n++
  }
  return n
}

function lineNumberAtDomPoint(node: Node, offset: number, codeRoot: HTMLElement): number | null {
  const el = node.nodeType === 1 ? (node as Element) : node.parentElement
  if (!el || !codeRoot.contains(el)) return null

  const wline = el.closest<HTMLElement>('[data-line]')
  if (wline && codeRoot.contains(wline)) {
    const n = Number(wline.dataset.line)
    if (Number.isFinite(n) && n >= 1) return n
  }

  const chunk = el.closest<HTMLElement>('[data-first-line]')
  if (chunk && codeRoot.contains(chunk)) {
    const first = Number(chunk.dataset.firstLine)
    if (Number.isFinite(first) && first >= 1) {
      try {
        const r = document.createRange()
        r.setStart(chunk, 0)
        r.setEnd(node, offset)
        return first + countNewlines(r.toString())
      } catch {
        return first
      }
    }
  }
  return null
}

// Resolves a live browser Selection inside `.text-preview-code` into 1-based
// [fromLine..toLine] and selected text (ignoring empty selections or selections
// outside codeRoot).
export function resolvePreviewSelectionQuote(
  codeRoot: HTMLElement | null,
  fullText: string,
): PreviewSelectionQuote | null {
  if (!codeRoot || typeof window === 'undefined' || typeof window.getSelection !== 'function') return null
  const sel = window.getSelection()
  if (!sel || sel.isCollapsed || sel.rangeCount === 0) return null
  const range = sel.getRangeAt(0)
  if (!codeRoot.contains(range.commonAncestorContainer)) return null

  const rawText = sel.toString()
  if (!rawText || !rawText.trim()) return null
  const cleaned = rawText.replace(/\r\n?/g, '\n').replace(/\n+$/, '')
  if (!cleaned.trim()) return null

  let fromLine = lineNumberAtDomPoint(range.startContainer, range.startOffset, codeRoot)
  let toLine = lineNumberAtDomPoint(range.endContainer, range.endOffset, codeRoot)

  if (fromLine === null || toLine === null) {
    const idx = fullText.indexOf(cleaned)
    if (idx >= 0) {
      fromLine = countNewlines(fullText.slice(0, idx)) + 1
      toLine = fromLine + countNewlines(cleaned)
    } else {
      fromLine = 1
      toLine = 1 + countNewlines(cleaned)
    }
  }
  if (toLine < fromLine) {
    const tmp = fromLine
    fromLine = toLine
    toLine = tmp
  }
  const rangeLabel = fromLine === toLine ? `L${fromLine}` : `L${fromLine}-L${toLine}`
  return { fromLine, toLine, rangeLabel, text: cleaned }
}
