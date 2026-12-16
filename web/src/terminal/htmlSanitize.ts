// Pure-JS HTML tokenizer, tree builder, and strict allowlist sanitiser for
// README / Markdown file previews. Never touches innerHTML or DOMParser;
// produces a sanitised AST that markdown.tsx renders as React elements.

export type HtmlAlign = 'left' | 'center' | 'right'
export type ColorScheme = 'dark' | 'light'

export interface SanitizedAttrs {
  align?: HtmlAlign
  width?: string
  height?: string
  alt?: string
  title?: string
  href?: string
  src?: string
  srcset?: string
  media?: ColorScheme
}

export type HtmlNode =
  | { type: 'text'; value: string }
  | { type: 'element'; tag: string; attrs: SanitizedAttrs; children: HtmlNode[] }

export interface HtmlSanitizeOptions {
  /** Resolves a relative image path (no scheme) to a safe URL or null. */
  resolveImageSrc?: (rawRelPath: string) => string | null
}

const ALLOWED_TAGS = new Set([
  'p',
  'div',
  'span',
  'h1',
  'h2',
  'h3',
  'h4',
  'h5',
  'h6',
  'img',
  'a',
  'b',
  'strong',
  'i',
  'em',
  'br',
  'picture',
  'source',
  'sub',
  'sup',
  'details',
  'summary',
  'code',
  'kbd',
])

// Elements whose tags AND entire content are discarded.
const DROP_SUBTREE_TAGS = new Set(['script', 'style', 'iframe', 'object', 'embed'])

// Raw-text elements scanned directly to their matching closing tag.
const RAW_TEXT_TAGS = new Set(['script', 'style'])

// Standard HTML void elements (never push onto the open-element stack).
const VOID_TAGS = new Set([
  'area',
  'base',
  'br',
  'col',
  'embed',
  'hr',
  'img',
  'input',
  'link',
  'meta',
  'param',
  'source',
  'track',
  'wbr',
])

const ALIGN_TAGS = new Set(['p', 'div', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'img'])
const SIZE_TAGS = new Set(['img'])
const BLOCK_AUTOCLOSE_P = new Set(['p', 'div', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'details'])

const MAX_DEPTH = 32
const MAX_NODES = 4000

const NAMED_ENTITIES: Record<string, string> = {
  amp: '&',
  lt: '<',
  gt: '>',
  quot: '"',
  apos: "'",
  nbsp: '\u00a0',
  ndash: '\u2013',
  mdash: '\u2014',
  copy: '\u00a9',
  reg: '\u00ae',
  trade: '\u2122',
  middot: '\u00b7',
  bull: '\u2022',
  hellip: '\u2026',
  lsquo: '\u2018',
  rsquo: '\u2019',
  ldquo: '\u201c',
  rdquo: '\u201d',
  times: '\u00d7',
  minus: '\u2212',
  rarr: '\u2192',
  larr: '\u2190',
  harr: '\u2194',
  colon: ':',
  tab: '\t',
  newline: '\n',
}

export function decodeHtmlEntities(s: string): string {
  if (!s.includes('&')) return s
  return s.replace(/&(?:#[xX]([0-9a-fA-F]{1,8});?|#([0-9]{1,8});?|([a-zA-Z][a-zA-Z0-9]{1,15});)/g, (m, hex, dec, named) => {
    if (hex !== undefined) {
      const cp = parseInt(hex, 16)
      return safeCodePoint(cp)
    }
    if (dec !== undefined) {
      const cp = parseInt(dec, 10)
      return safeCodePoint(cp)
    }
    if (named !== undefined) {
      const low = named.toLowerCase()
      if (Object.hasOwn(NAMED_ENTITIES, low)) return NAMED_ENTITIES[low]
    }
    return m
  })
}

function safeCodePoint(cp: number): string {
  if (!Number.isFinite(cp) || cp <= 0 || cp > 0x10ffff || (cp >= 0xd800 && cp <= 0xdfff)) {
    return '\ufffd'
  }
  return String.fromCodePoint(cp)
}

const SCHEME_RE = /^([a-zA-Z][a-zA-Z0-9+.-]*):/
const DATA_IMAGE_RE = /^data:image\/[a-z0-9.+-]+(?:;[a-z0-9=+-]+)*,/i
const SIZE_RE = /^(\d+)(px|%)?$/i
const MEDIA_SCHEME_RE = /^\s*\(?\s*prefers-color-scheme\s*:\s*(dark|light)\s*\)?\s*$/i
const SRCSET_DESC_RE = /^(?:\d+w|\d+(?:\.\d+)?x)$/i

// Strips ASCII whitespace and control characters to test for obfuscated schemes
// such as "java\tscript:" or "&#x09;javascript:".
function compactForScheme(s: string): string {
  return s.replace(/[\x00-\x20\x7f]+/g, '')
}

export function sanitizeHref(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed || /[\x00-\x1f\x7f]/.test(trimmed)) return null
  if (trimmed.startsWith('#')) return trimmed
  const compact = compactForScheme(trimmed)
  const sm = SCHEME_RE.exec(compact)
  if (!sm) return null
  const scheme = sm[1].toLowerCase() + ':'
  if (scheme === 'mailto:') {
    return 'mailto:' + trimmed.slice(trimmed.indexOf(':') + 1)
  }
  if (scheme !== 'http:' && scheme !== 'https:') return null
  try {
    const u = new URL(trimmed)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return null
    return u.href
  } catch {
    return null
  }
}

export function sanitizeImageUrl(raw: string, resolveImageSrc?: (rel: string) => string | null): string | null {
  const trimmed = raw.trim()
  if (!trimmed || /[\x00-\x1f\x7f]/.test(trimmed)) return null
  if (trimmed.startsWith('//')) return null
  const compact = compactForScheme(trimmed)
  const sm = SCHEME_RE.exec(compact)
  if (sm) {
    const scheme = sm[1].toLowerCase() + ':'
    if (scheme === 'https:') {
      try {
        const u = new URL(trimmed)
        if (u.protocol !== 'https:') return null
        return u.href
      } catch {
        return null
      }
    }
    if (scheme === 'data:') {
      return DATA_IMAGE_RE.test(trimmed) ? trimmed : null
    }
    return null
  }
  if (resolveImageSrc) {
    const resolved = resolveImageSrc(trimmed)
    if (!resolved || /[\x00-\x1f\x7f]/.test(resolved)) return null
    return resolved
  }
  return trimmed
}

export function sanitizeSrcset(raw: string, resolveImageSrc?: (rel: string) => string | null): string | null {
  const out: string[] = []
  let i = 0
  const n = raw.length
  while (i < n) {
    while (i < n && (raw[i] === ' ' || raw[i] === '\t' || raw[i] === '\n' || raw[i] === '\r' || raw[i] === ',')) i++
    if (i >= n) break
    const urlStart = i
    const isData = raw.slice(i, i + 5).toLowerCase() === 'data:'
    if (isData) {
      // data: URIs contain a comma before the payload, so only whitespace ends the URL.
      while (i < n && !/\s/.test(raw[i])) i++
    } else {
      while (i < n && !/\s/.test(raw[i]) && raw[i] !== ',') i++
    }
    const rawUrl = raw.slice(urlStart, i)
    while (i < n && (raw[i] === ' ' || raw[i] === '\t' || raw[i] === '\n' || raw[i] === '\r')) i++
    let desc = ''
    if (i < n && raw[i] !== ',') {
      const descStart = i
      while (i < n && raw[i] !== ',') i++
      desc = raw.slice(descStart, i).trim()
    }
    if (i < n && raw[i] === ',') i++

    const safeUrl = sanitizeImageUrl(rawUrl, resolveImageSrc)
    if (!safeUrl) continue
    if (desc) {
      if (!SRCSET_DESC_RE.test(desc)) continue
      out.push(`${safeUrl} ${desc}`)
    } else {
      out.push(safeUrl)
    }
  }
  return out.length > 0 ? out.join(', ') : null
}

export function sanitizeAlign(raw: string): HtmlAlign | undefined {
  const v = raw.trim().toLowerCase()
  if (v === 'left' || v === 'center' || v === 'right') return v
  return undefined
}

export function sanitizeSize(raw: string): string | undefined {
  const m = SIZE_RE.exec(raw.trim())
  if (!m) return undefined
  const num = m[1]
  const unit = (m[2] ?? '').toLowerCase()
  return unit ? `${num}${unit}` : num
}

export function sanitizeMedia(raw: string): ColorScheme | undefined {
  const m = MEDIA_SCHEME_RE.exec(raw)
  if (!m) return undefined
  return m[1].toLowerCase() as ColorScheme
}

function sanitizeAttrs(tag: string, rawAttrs: Map<string, string>, opts: HtmlSanitizeOptions): SanitizedAttrs {
  const out: SanitizedAttrs = {}
  const title = rawAttrs.get('title')
  if (title !== undefined) out.title = title

  if (ALIGN_TAGS.has(tag)) {
    const align = rawAttrs.get('align')
    if (align !== undefined) {
      const safe = sanitizeAlign(align)
      if (safe) out.align = safe
    }
  }
  if (SIZE_TAGS.has(tag)) {
    const width = rawAttrs.get('width')
    if (width !== undefined) {
      const safe = sanitizeSize(width)
      if (safe) out.width = safe
    }
    const height = rawAttrs.get('height')
    if (height !== undefined) {
      const safe = sanitizeSize(height)
      if (safe) out.height = safe
    }
  }
  if (tag === 'img') {
    const alt = rawAttrs.get('alt')
    if (alt !== undefined) out.alt = alt
    const src = rawAttrs.get('src')
    if (src !== undefined) {
      const safe = sanitizeImageUrl(src, opts.resolveImageSrc)
      if (safe) out.src = safe
    }
    const srcset = rawAttrs.get('srcset')
    if (srcset !== undefined) {
      const safe = sanitizeSrcset(srcset, opts.resolveImageSrc)
      if (safe) out.srcset = safe
    }
  }
  if (tag === 'source') {
    const srcset = rawAttrs.get('srcset')
    if (srcset !== undefined) {
      const safe = sanitizeSrcset(srcset, opts.resolveImageSrc)
      if (safe) out.srcset = safe
    }
    const media = rawAttrs.get('media')
    if (media !== undefined) {
      const safe = sanitizeMedia(media)
      if (safe) out.media = safe
    }
  }
  if (tag === 'a') {
    const href = rawAttrs.get('href')
    if (href !== undefined) {
      const safe = sanitizeHref(href)
      if (safe) out.href = safe
    }
  }
  return out
}

// Resolves a relative image path from a previewed file's path into a session
// file API URL (/files/svg for .svg, /files/view for raster images).
export function resolvePreviewImageApiUrl(sid: string, filePath: string, rawRelSrc: string): string | null {
  const trimmed = rawRelSrc.trim()
  if (!trimmed || /[\x00-\x1f\x7f]/.test(trimmed) || trimmed.startsWith('/')) return null
  const noHash = trimmed.split('#', 1)[0]
  const noQuery = noHash.split('?', 1)[0]
  if (!noQuery) return null
  let decoded = noQuery
  try {
    decoded = decodeURIComponent(noQuery)
  } catch {
    decoded = noQuery
  }
  if (!decoded || /[\x00-\x1f\x7f]/.test(decoded) || decoded.startsWith('/')) return null

  const slash = filePath.lastIndexOf('/')
  const dir = slash >= 0 ? filePath.slice(0, slash) : ''
  const parts = [...dir.split('/').filter(Boolean), ...decoded.split('/')]
  const norm: string[] = []
  for (const seg of parts) {
    if (!seg || seg === '.') continue
    if (seg === '..') {
      if (norm.length > 0) norm.pop()
    } else {
      norm.push(seg)
    }
  }
  if (norm.length === 0) return null
  const absPath = '/' + norm.join('/')
  const endpoint = /\.svg$/i.test(absPath) ? 'svg' : 'view'
  return `/api/sessions/${encodeURIComponent(sid)}/files/${endpoint}?path=${encodeURIComponent(absPath)}`
}

interface ParsedTag {
  kind: 'open' | 'close'
  tag: string
  attrs: Map<string, string>
  selfClosing: boolean
  end: number
}

// Parses a tag starting at input[start] === '<'. Returns null if it is not a
// syntactically recognisable tag (e.g. "1 < 2" or "<https://example.com>").
// If EOF is reached mid-tag, returns { incomplete: true, end: input.length }.
function scanTag(input: string, start: number): ParsedTag | { incomplete: true; end: number } | null {
  const n = input.length
  let i = start + 1
  if (i >= n) return null

  const isClose = input[i] === '/'
  if (isClose) i++

  if (i >= n || !/[a-zA-Z]/.test(input[i])) return null
  const nameStart = i
  while (i < n && /[a-zA-Z0-9-]/.test(input[i])) i++
  const tag = input.slice(nameStart, i).toLowerCase()

  // Do not treat autolinks like <https://example.com> or <mailto:a@b> as HTML tags.
  if (!isClose && i < n && input[i] === ':') return null
  // A valid tag name must be followed by whitespace, '/', '>', or EOF.
  if (i < n && !/[\s/>]/.test(input[i])) return null

  const attrs = new Map<string, string>()
  if (isClose) {
    while (i < n && input[i] !== '>') i++
    if (i >= n) return { incomplete: true, end: n }
    return { kind: 'close', tag, attrs, selfClosing: false, end: i + 1 }
  }

  let selfClosing = false
  while (i < n) {
    while (i < n && /\s/.test(input[i])) i++
    if (i >= n) return { incomplete: true, end: n }
    if (input[i] === '>') {
      return { kind: 'open', tag, attrs, selfClosing: false, end: i + 1 }
    }
    if (input[i] === '/' && input[i + 1] === '>') {
      selfClosing = true
      return { kind: 'open', tag, attrs, selfClosing, end: i + 2 }
    }
    if (input[i] === '/') {
      i++
      continue
    }
    const attrStart = i
    while (i < n && !/[\s="'<>\/]/.test(input[i])) i++
    if (i === attrStart) {
      // Unexpected character (e.g. stray quote); advance to avoid infinite loop.
      i++
      continue
    }
    const attrName = input.slice(attrStart, i).toLowerCase()
    while (i < n && /\s/.test(input[i])) i++
    let attrVal = ''
    if (i < n && input[i] === '=') {
      i++
      while (i < n && /\s/.test(input[i])) i++
      if (i >= n) return { incomplete: true, end: n }
      const ch = input[i]
      if (ch === '"' || ch === "'") {
        i++
        const valStart = i
        while (i < n && input[i] !== ch) i++
        attrVal = decodeHtmlEntities(input.slice(valStart, i))
        if (i < n) i++ // consume closing quote
        else return { incomplete: true, end: n }
      } else {
        const valStart = i
        while (i < n && !/[\s>]/.test(input[i]) && !(input[i] === '/' && input[i + 1] === '>')) i++
        attrVal = decodeHtmlEntities(input.slice(valStart, i))
      }
    }
    if (!attrs.has(attrName)) attrs.set(attrName, attrVal)
  }
  return { incomplete: true, end: n }
}

interface StackFrame {
  tag: string
  /** null when the tag was dropped (unknown/forbidden) and its children hoist to parent. */
  node: Extract<HtmlNode, { type: 'element' }> | null
  /** true when this frame drops its entire subtree (script/style/iframe/object/embed). */
  dropSubtree: boolean
}

export function parseSanitizedHtml(input: string, opts: HtmlSanitizeOptions = {}): HtmlNode[] {
  const root: HtmlNode[] = []
  const stack: StackFrame[] = []
  let nodeCount = 0

  const isDropping = () => stack.some((f) => f.dropSubtree)

  const currentChildren = (): HtmlNode[] => {
    for (let k = stack.length - 1; k >= 0; k--) {
      if (stack[k].node) return stack[k].node!.children
    }
    return root
  }

  const pushPlainText = (text: string) => {
    if (!text || isDropping() || nodeCount >= MAX_NODES) return
    const list = currentChildren()
    const prev = list[list.length - 1]
    if (prev && prev.type === 'text') {
      prev.value += text
    } else {
      list.push({ type: 'text', value: text })
      nodeCount++
    }
  }

  const pushText = (raw: string) => {
    if (!raw || isDropping() || nodeCount >= MAX_NODES) return
    pushPlainText(decodeHtmlEntities(raw))
  }

  let i = 0
  const n = input.length
  while (i < n) {
    const lt = input.indexOf('<', i)
    if (lt < 0) {
      pushText(input.slice(i))
      break
    }
    if (lt > i) pushText(input.slice(i, lt))

    // HTML comment: <!-- ... -->
    if (input.startsWith('<!--', lt)) {
      const end = input.indexOf('-->', lt + 4)
      i = end >= 0 ? end + 3 : n
      continue
    }
    // DOCTYPE / processing instruction: <!...> or <?...>
    if (input[lt + 1] === '!' || input[lt + 1] === '?') {
      const end = input.indexOf('>', lt + 2)
      i = end >= 0 ? end + 1 : n
      continue
    }

    const parsed = scanTag(input, lt)
    if (!parsed) {
      pushText('<')
      i = lt + 1
      continue
    }
    if ('incomplete' in parsed) {
      // Unclosed tag syntax at EOF: discard cleanly without leaking raw HTML.
      i = parsed.end
      break
    }
    i = parsed.end

    if (parsed.kind === 'close') {
      for (let k = stack.length - 1; k >= 0; k--) {
        if (stack[k].tag === parsed.tag) {
          stack.length = k
          break
        }
      }
      continue
    }

    const tag = parsed.tag
    const isVoid = VOID_TAGS.has(tag) || parsed.selfClosing

    // Raw-text forbidden elements (<script>, <style>): skip to matching close tag.
    if (RAW_TEXT_TAGS.has(tag)) {
      if (!isVoid) {
        const closeRe = new RegExp(`</${tag}\\s*>`, 'i')
        const m = closeRe.exec(input.slice(i))
        i = m ? i + m.index + m[0].length : n
      }
      continue
    }

    if (isDropping()) {
      if (!isVoid && stack.length < MAX_DEPTH) {
        stack.push({ tag, node: null, dropSubtree: true })
      }
      continue
    }

    if (DROP_SUBTREE_TAGS.has(tag)) {
      if (!isVoid && stack.length < MAX_DEPTH) {
        stack.push({ tag, node: null, dropSubtree: true })
      }
      continue
    }

    // HTML5 rule: opening a block element closes an open <p>.
    if (BLOCK_AUTOCLOSE_P.has(tag) && stack.length > 0 && stack[stack.length - 1].tag === 'p') {
      stack.pop()
    }

    const allowed = ALLOWED_TAGS.has(tag) && nodeCount < MAX_NODES
    if (!allowed) {
      // Unknown / forbidden container tag: drop the tag, keep its children/text.
      if (!isVoid && stack.length < MAX_DEPTH) {
        stack.push({ tag, node: null, dropSubtree: false })
      }
      continue
    }

    const attrs = sanitizeAttrs(tag, parsed.attrs, opts)
    // Drop <img> without a valid src or srcset (keeping its alt text), and
    // <source> without valid srcset or with an unrecognised media attribute.
    if (tag === 'img' && !attrs.src && !attrs.srcset) {
      if (attrs.alt) pushPlainText(attrs.alt)
      continue
    }
    if (tag === 'source') {
      const rawMedia = parsed.attrs.get('media')
      if (!attrs.srcset || (rawMedia !== undefined && !attrs.media)) {
        continue
      }
    }
    // Drop <a> without a valid href (keep its inner children/text).
    if (tag === 'a' && !attrs.href) {
      if (!isVoid && stack.length < MAX_DEPTH) {
        stack.push({ tag, node: null, dropSubtree: false })
      }
      continue
    }

    const elNode: Extract<HtmlNode, { type: 'element' }> = {
      type: 'element',
      tag,
      attrs,
      children: [],
    }
    currentChildren().push(elNode)
    nodeCount++
    if (!isVoid && stack.length < MAX_DEPTH) {
      stack.push({ tag, node: elNode, dropSubtree: false })
    }
  }

  return root
}

// Tests whether a Markdown line starts an HTML block (up to 3 leading spaces,
// followed by an HTML comment or opening/closing tag, excluding autolinks).
const HTML_BLOCK_START_RE = /^ {0,3}(?:<!--|<\/?[a-zA-Z][a-zA-Z0-9-]*(?:[\s/>]|$))/

export function isHtmlBlockStart(line: string): boolean {
  return HTML_BLOCK_START_RE.test(line)
}

// Reports whether an accumulated HTML snippet has no open non-void tags left.
// Used so a Markdown heading/list/fence immediately after a closed HTML block
// (without a blank line) is not swallowed into the HTML block.
export function isHtmlBlockBalanced(input: string): boolean {
  const open: string[] = []
  let i = 0
  const n = input.length
  while (i < n) {
    const lt = input.indexOf('<', i)
    if (lt < 0) break
    if (input.startsWith('<!--', lt)) {
      const end = input.indexOf('-->', lt + 4)
      if (end < 0) return false
      i = end + 3
      continue
    }
    if (input[lt + 1] === '!' || input[lt + 1] === '?') {
      const end = input.indexOf('>', lt + 2)
      if (end < 0) return false
      i = end + 1
      continue
    }
    const parsed = scanTag(input, lt)
    if (!parsed) {
      i = lt + 1
      continue
    }
    if ('incomplete' in parsed) return false
    i = parsed.end
    if (parsed.kind === 'close') {
      for (let k = open.length - 1; k >= 0; k--) {
        if (open[k] === parsed.tag) {
          open.length = k
          break
        }
      }
    } else if (RAW_TEXT_TAGS.has(parsed.tag) && !parsed.selfClosing) {
      const closeRe = new RegExp(`</${parsed.tag}\\s*>`, 'i')
      const m = closeRe.exec(input.slice(i))
      if (!m) return false
      i += m.index + m[0].length
    } else if (!VOID_TAGS.has(parsed.tag) && !parsed.selfClosing) {
      open.push(parsed.tag)
    }
  }
  return open.length === 0
}

// Scans a single inline HTML construct (comment, void/self-closing tag, paired
// tag with nested same-name tags, or stray close tag) starting at s[pos] === '<'.
// Returns the end index in s, or -1 if s[pos] does not start an HTML construct.
export function scanInlineHtmlSpan(s: string, pos: number): number {
  const n = s.length
  if (pos >= n || s[pos] !== '<') return -1
  if (s.startsWith('<!--', pos)) {
    const end = s.indexOf('-->', pos + 4)
    return end >= 0 ? end + 3 : n
  }
  const first = scanTag(s, pos)
  if (!first) return -1
  if ('incomplete' in first) return first.end
  if (first.kind === 'close' || first.selfClosing || VOID_TAGS.has(first.tag)) {
    return first.end
  }
  if (RAW_TEXT_TAGS.has(first.tag)) {
    const closeRe = new RegExp(`</${first.tag}\\s*>`, 'i')
    const m = closeRe.exec(s.slice(first.end))
    return m ? first.end + m.index + m[0].length : n
  }
  // Scan forward until matching closing tag for first.tag (respecting nesting).
  let depth = 1
  let i = first.end
  while (i < n && depth > 0) {
    const lt = s.indexOf('<', i)
    if (lt < 0) return n
    if (s.startsWith('<!--', lt)) {
      const end = s.indexOf('-->', lt + 4)
      i = end >= 0 ? end + 3 : n
      continue
    }
    const next = scanTag(s, lt)
    if (!next) {
      i = lt + 1
      continue
    }
    if ('incomplete' in next) return n
    i = next.end
    if (next.kind === 'open' && !next.selfClosing && !VOID_TAGS.has(next.tag)) {
      if (next.tag === first.tag) depth++
    } else if (next.kind === 'close') {
      if (next.tag === first.tag) depth--
    }
  }
  return i
}
