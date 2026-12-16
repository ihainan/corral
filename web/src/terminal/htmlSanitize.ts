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

// Standard HTML tags that are recognised as HTML (not literal "<placeholder>"
// prose) and dropped while preserving their inner text content.
const KNOWN_DROPPED_TAGS = new Set([
  'abbr',
  'address',
  'applet',
  'area',
  'article',
  'aside',
  'audio',
  'base',
  'bdi',
  'bdo',
  'big',
  'blink',
  'blockquote',
  'body',
  'button',
  'canvas',
  'caption',
  'center',
  'cite',
  'col',
  'colgroup',
  'data',
  'datalist',
  'dd',
  'del',
  'dfn',
  'dialog',
  'dl',
  'dt',
  'fieldset',
  'figcaption',
  'figure',
  'font',
  'footer',
  'form',
  'frame',
  'frameset',
  'head',
  'header',
  'hgroup',
  'hr',
  'html',
  'input',
  'ins',
  'label',
  'legend',
  'li',
  'link',
  'main',
  'map',
  'mark',
  'marquee',
  'math',
  'menu',
  'meta',
  'meter',
  'nav',
  'noframes',
  'noscript',
  'ol',
  'optgroup',
  'option',
  'output',
  'param',
  'pre',
  'progress',
  'q',
  'rp',
  'rt',
  'ruby',
  's',
  'samp',
  'search',
  'section',
  'select',
  'small',
  'strike',
  'svg',
  'table',
  'tbody',
  'td',
  'template',
  'textarea',
  'tfoot',
  'th',
  'thead',
  'time',
  'title',
  'tr',
  'track',
  'tt',
  'u',
  'ul',
  'var',
  'video',
  'wbr',
])

const KNOWN_HTML_TAGS = new Set([...ALLOWED_TAGS, ...DROP_SUBTREE_TAGS, ...KNOWN_DROPPED_TAGS])

// CommonMark Type 6 block-level HTML tags (intersected with KNOWN_HTML_TAGS).
const BLOCK_HTML_TAGS = new Set([
  'address',
  'article',
  'aside',
  'base',
  'blockquote',
  'body',
  'caption',
  'center',
  'col',
  'colgroup',
  'dd',
  'details',
  'dialog',
  'div',
  'dl',
  'dt',
  'embed',
  'fieldset',
  'figcaption',
  'figure',
  'footer',
  'form',
  'frame',
  'frameset',
  'h1',
  'h2',
  'h3',
  'h4',
  'h5',
  'h6',
  'head',
  'header',
  'hgroup',
  'hr',
  'html',
  'iframe',
  'legend',
  'li',
  'link',
  'main',
  'menu',
  'nav',
  'noframes',
  'noscript',
  'object',
  'ol',
  'optgroup',
  'option',
  'p',
  'param',
  'picture',
  'pre',
  'search',
  'section',
  'summary',
  'table',
  'tbody',
  'td',
  'tfoot',
  'th',
  'thead',
  'title',
  'tr',
  'track',
  'ul',
])

// Allowed container tags that can open in one HTML block, wrap Markdown blocks
// across blank lines, and close in a later HTML block (as on GitHub).
export const CROSS_BLOCK_CONTAINERS = new Set(['div', 'details', 'p'])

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

export const MAX_HTML_DEPTH = 64
const MAX_DEPTH = MAX_HTML_DEPTH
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

// Parses a tag starting at input[start] === '<'. Returns null unless it is a
// known HTML tag name (allowed or dropped list) cleanly closed by '>' on the
// same logical run; anything else (e.g. "x<y", "a <b and c", "<file>", "<3")
// stays literal text and never drops following content.
function scanTag(input: string, start: number): ParsedTag | null {
  const n = input.length
  let i = start + 1
  if (i >= n) return null

  const isClose = input[i] === '/'
  if (isClose) i++

  if (i >= n || !/[a-zA-Z]/.test(input[i])) return null
  const nameStart = i
  while (i < n && /[a-zA-Z0-9-]/.test(input[i])) i++
  const tag = input.slice(nameStart, i).toLowerCase()

  if (!KNOWN_HTML_TAGS.has(tag)) return null
  // Do not treat autolinks like <https://example.com> or <mailto:a@b> as HTML tags.
  if (!isClose && i < n && input[i] === ':') return null
  // A valid tag name must be followed by whitespace, '/', or '>'.
  if (i >= n || !/[\s/>]/.test(input[i])) return null

  const attrs = new Map<string, string>()
  if (isClose) {
    while (i < n && /\s/.test(input[i])) i++
    if (i >= n || input[i] !== '>') return null
    return { kind: 'close', tag, attrs, selfClosing: false, end: i + 1 }
  }

  let selfClosing = false
  while (i < n) {
    while (i < n && /\s/.test(input[i])) i++
    if (i >= n) return null
    if (input[i] === '>') {
      return { kind: 'open', tag, attrs, selfClosing: false, end: i + 1 }
    }
    if (input[i] === '/' && input[i + 1] === '>') {
      selfClosing = true
      return { kind: 'open', tag, attrs, selfClosing, end: i + 2 }
    }
    if (!/[a-zA-Z_]/.test(input[i])) return null
    const attrStart = i
    while (i < n && /[a-zA-Z0-9_.:-]/.test(input[i])) i++
    const attrName = input.slice(attrStart, i).toLowerCase()
    if (i < n && !/[\s=/>]/.test(input[i])) return null
    while (i < n && /\s/.test(input[i])) i++
    let attrVal = ''
    if (i < n && input[i] === '=') {
      i++
      while (i < n && /\s/.test(input[i])) i++
      if (i >= n) return null
      const ch = input[i]
      if (ch === '"' || ch === "'") {
        i++
        const valStart = i
        while (i < n && input[i] !== ch) i++
        if (i >= n) return null
        attrVal = decodeHtmlEntities(input.slice(valStart, i))
        i++ // consume closing quote
        if (i < n && !/[\s/>]/.test(input[i])) return null
      } else {
        const valStart = i
        while (i < n && !/[\s"'=<>`]/.test(input[i]) && !(input[i] === '/' && input[i + 1] === '>')) i++
        if (i === valStart) return null
        if (i < n && /["'=<>`]/.test(input[i]) && input[i] !== '>') return null
        attrVal = decodeHtmlEntities(input.slice(valStart, i))
      }
    }
    if (!attrs.has(attrName)) attrs.set(attrName, attrVal)
  }
  return null
}

// Finds the end of a balanced inline backtick code span starting at input[pos] === '`'.
// Returns -1 if no matching closing backtick run exists before end of input.
function matchBacktickSpan(input: string, pos: number): number {
  let ticks = 0
  const n = input.length
  while (pos + ticks < n && input[pos + ticks] === '`') ticks++
  let i = pos + ticks
  while (i < n) {
    if (input[i] === '`') {
      let run = 0
      while (i + run < n && input[i + run] === '`') run++
      if (run === ticks) return i + run
      i += run
    } else {
      i++
    }
  }
  return -1
}

export type HtmlBlockEvent =
  | { kind: 'node'; node: HtmlNode }
  | { kind: 'open'; tag: string; attrs: SanitizedAttrs }
  | { kind: 'close'; tag: string }

interface StackFrame {
  tag: string
  /** null when the tag was dropped (unknown/forbidden) and its children hoist to parent. */
  node: Extract<HtmlNode, { type: 'element' }> | null
  /** true when this frame drops its entire subtree (script/style/iframe/object/embed). */
  dropSubtree: boolean
}

function parseSanitizedCore(
  input: string,
  opts: HtmlSanitizeOptions,
  trackBlockEvents: boolean,
): { root: HtmlNode[]; events: HtmlBlockEvent[] } {
  const root: HtmlNode[] = []
  const events: HtmlBlockEvent[] = []
  const stack: StackFrame[] = []
  let nodeCount = 0

  const isDropping = () => stack.some((f) => f.dropSubtree)

  const currentChildren = (): HtmlNode[] => {
    for (let k = stack.length - 1; k >= 0; k--) {
      if (stack[k].node) return stack[k].node!.children
    }
    return root
  }

  const flushRootToEvents = () => {
    if (!trackBlockEvents || stack.length > 0) return
    while (root.length > 0) {
      events.push({ kind: 'node', node: root.shift()! })
    }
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
  let nextBt = input.indexOf('`', 0)
  while (i < n) {
    const nextLt = input.indexOf('<', i)
    if (nextBt >= 0 && nextBt < i) nextBt = input.indexOf('`', i)
    const btAt = !isDropping() ? nextBt : -1
    if (btAt >= 0 && (nextLt < 0 || btAt < nextLt)) {
      const btEnd = matchBacktickSpan(input, btAt)
      if (btEnd > btAt) {
        if (btAt > i) pushText(input.slice(i, btAt))
        // Keep inline code span raw so markdown.tsx renders it as <code>.
        pushPlainText(input.slice(btAt, btEnd))
        i = btEnd
        continue
      }
      // Unmatched backtick: treat as plain text and advance past it.
      pushText(input.slice(i, btAt + 1))
      i = btAt + 1
      continue
    }
    const lt = nextLt
    if (lt < 0) {
      pushText(input.slice(i))
      break
    }
    if (lt > i) pushText(input.slice(i, lt))

    // HTML comment: <!-- ... -->
    if (input.startsWith('<!--', lt)) {
      const end = input.indexOf('-->', lt + 4)
      if (end >= 0) {
        i = end + 3
        continue
      }
      // Unclosed comment in block mode hides to end of block; inline stays text.
      if (trackBlockEvents) {
        i = n
        break
      }
      pushPlainText('<')
      i = lt + 1
      continue
    }
    // DOCTYPE / processing instruction: <!DOCTYPE ...> or <?...?>
    if (
      (input[lt + 1] === '!' && /^<!doctype\b/i.test(input.slice(lt, lt + 12))) ||
      input[lt + 1] === '?'
    ) {
      const end = input.indexOf('>', lt + 2)
      if (end >= 0) {
        i = end + 1
        continue
      }
    }

    const parsed = scanTag(input, lt)
    if (!parsed) {
      pushPlainText('<')
      i = lt + 1
      continue
    }
    i = parsed.end

    if (parsed.kind === 'close') {
      let matched = -1
      for (let k = stack.length - 1; k >= 0; k--) {
        if (stack[k].tag === parsed.tag) {
          matched = k
          break
        }
      }
      if (matched >= 0) {
        stack.length = matched
      } else if (trackBlockEvents && CROSS_BLOCK_CONTAINERS.has(parsed.tag)) {
        flushRootToEvents()
        events.push({ kind: 'close', tag: parsed.tag })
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
      // Known disallowed container tag: drop the tag, keep its children/text.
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

  if (trackBlockEvents) {
    // Identify any remaining open cross-block containers (e.g. <details>,
    // <div align="center">) so the Markdown block parser can keep them open
    // across blank lines and wrap subsequent Markdown blocks inside them.
    const openElSet = new Set<HtmlNode>()
    for (const f of stack) {
      if (f.node && CROSS_BLOCK_CONTAINERS.has(f.tag)) {
        openElSet.add(f.node)
      }
    }
    const emitList = (list: HtmlNode[]) => {
      for (const item of list) {
        if (item.type === 'element' && openElSet.has(item)) {
          events.push({ kind: 'open', tag: item.tag, attrs: item.attrs })
          emitList(item.children)
        } else {
          events.push({ kind: 'node', node: item })
        }
      }
    }
    emitList(root)
  }

  return { root, events }
}

export function parseSanitizedHtml(input: string, opts: HtmlSanitizeOptions = {}): HtmlNode[] {
  return parseSanitizedCore(input, opts, false).root
}

export function parseSanitizedHtmlBlock(input: string, opts: HtmlSanitizeOptions = {}): HtmlBlockEvent[] {
  return parseSanitizedCore(input, opts, true).events
}

// Classifies a line as starting a CommonMark HTML block:
// - 'raw':     Type 1 (<script> / <style>, ends at closing </script> / </style>)
// - 'comment': Type 2 (<!--, ends at line containing -->)
// - 'block':   Type 6 (known block-level HTML tag, ends at blank line)
// - null:      Not an HTML block start (handled as normal Markdown / inline HTML)
const RAW_BLOCK_START_RE = /^ {0,3}<(script|style)(?:[\s>]|$)/i
const COMMENT_BLOCK_START_RE = /^ {0,3}<!--/
const TAG_BLOCK_START_RE = /^ {0,3}<\/?([a-zA-Z][a-zA-Z0-9-]*)(?:[\s/>]|$)/

export function classifyHtmlBlockStart(line: string): { kind: 'raw'; tag: string } | { kind: 'comment' } | { kind: 'block' } | null {
  const rm = RAW_BLOCK_START_RE.exec(line)
  if (rm) return { kind: 'raw', tag: rm[1].toLowerCase() }
  if (COMMENT_BLOCK_START_RE.test(line)) return { kind: 'comment' }
  const tm = TAG_BLOCK_START_RE.exec(line)
  if (tm && BLOCK_HTML_TAGS.has(tm[1].toLowerCase())) {
    return { kind: 'block' }
  }
  return null
}

export function isHtmlBlockStart(line: string): boolean {
  return classifyHtmlBlockStart(line) !== null
}

// Incremental O(line.length) HTML balance tracker for multi-line HTML blocks
// and multi-line inline HTML. Skips balanced inline backtick code spans and
// unknown tag names so `<Widget />` in code never breaks Markdown hard breaks,
// and never rescans previously accumulated lines (linear time).
export interface HtmlBalanceTracker {
  feed(line: string): void
  isBalanced(): boolean
}

const KNOWN_MULTILINE_OPEN_RE = /^<([a-zA-Z][a-zA-Z0-9-]*)(?:[\s/]|$)/

export function createHtmlBalanceTracker(): HtmlBalanceTracker {
  const open: string[] = []
  let inComment = false
  let inRawTag: string | null = null
  let pendingTag = ''

  return {
    feed(rawLine: string) {
      const s = pendingTag ? pendingTag + ' ' + rawLine.trimStart() : rawLine
      pendingTag = ''
      let i = 0
      const n = s.length
      let nextBt = s.indexOf('`', 0)

      while (i < n) {
        if (inComment) {
          const end = s.indexOf('-->', i)
          if (end < 0) return
          inComment = false
          i = end + 3
          continue
        }
        if (inRawTag) {
          const closeRe = new RegExp(`</${inRawTag}\\s*>`, 'i')
          const m = closeRe.exec(s.slice(i))
          if (!m) return
          inRawTag = null
          i += m.index + m[0].length
          continue
        }
        const nextLt = s.indexOf('<', i)
        if (nextBt >= 0 && nextBt < i) nextBt = s.indexOf('`', i)
        if (nextBt >= 0 && (nextLt < 0 || nextBt < nextLt)) {
          const btEnd = matchBacktickSpan(s, nextBt)
          i = btEnd > nextBt ? btEnd : nextBt + 1
          continue
        }
        const lt = nextLt
        if (lt < 0) break
        if (s.startsWith('<!--', lt)) {
          const end = s.indexOf('-->', lt + 4)
          if (end < 0) {
            inComment = true
            return
          }
          i = end + 3
          continue
        }
        const parsed = scanTag(s, lt)
        if (!parsed) {
          // Check for a known HTML open tag whose attributes continue on the next line
          // (e.g. `<p\n  align="center"\n>` or `<img\n  src="..."\n/>`), only when no
          // '>' appears later on this line and it starts cleanly at line indent.
          if (s.indexOf('>', lt + 1) < 0 && s.slice(0, lt).trim() === '') {
            const tm = KNOWN_MULTILINE_OPEN_RE.exec(s.slice(lt))
            if (tm && KNOWN_HTML_TAGS.has(tm[1].toLowerCase())) {
              pendingTag = s.slice(lt)
              return
            }
          }
          i = lt + 1
          continue
        }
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
          const m = closeRe.exec(s.slice(i))
          if (!m) {
            inRawTag = parsed.tag
            return
          }
          i += m.index + m[0].length
        } else if (!VOID_TAGS.has(parsed.tag) && !parsed.selfClosing) {
          open.push(parsed.tag)
        }
      }
    },
    isBalanced() {
      return open.length === 0 && !inComment && !inRawTag && pendingTag === ''
    },
  }
}

export function isHtmlBlockBalanced(input: string): boolean {
  const tracker = createHtmlBalanceTracker()
  for (const line of input.split('\n')) tracker.feed(line)
  return tracker.isBalanced()
}

// Finds unmatched closing tags of cross-block containers (div/details/p) inside
// an inline paragraph or list item (skipping inline backtick code spans and comments)
// so inline closing tags like `Done.</details>` close the outer container stack.
export function findUnmatchedCrossBlockCloses(input: string): string[] {
  if (!input.includes('</')) return []
  const open: string[] = []
  const closes: string[] = []
  let i = 0
  const n = input.length
  let nextBt = input.indexOf('`', 0)
  while (i < n) {
    const nextLt = input.indexOf('<', i)
    if (nextBt >= 0 && nextBt < i) nextBt = input.indexOf('`', i)
    if (nextBt >= 0 && (nextLt < 0 || nextBt < nextLt)) {
      const btEnd = matchBacktickSpan(input, nextBt)
      i = btEnd > nextBt ? btEnd : nextBt + 1
      continue
    }
    const lt = nextLt
    if (lt < 0) break
    if (input.startsWith('<!--', lt)) {
      const end = input.indexOf('-->', lt + 4)
      if (end < 0) break
      i = end + 3
      continue
    }
    const parsed = scanTag(input, lt)
    if (!parsed) {
      i = lt + 1
      continue
    }
    i = parsed.end
    if (parsed.kind === 'close') {
      let matched = -1
      for (let k = open.length - 1; k >= 0; k--) {
        if (open[k] === parsed.tag) {
          matched = k
          break
        }
      }
      if (matched >= 0) {
        open.length = matched
      } else if (CROSS_BLOCK_CONTAINERS.has(parsed.tag)) {
        closes.push(parsed.tag)
      }
    } else if (RAW_TEXT_TAGS.has(parsed.tag) && !parsed.selfClosing) {
      const closeRe = new RegExp(`</${parsed.tag}\\s*>`, 'i')
      const m = closeRe.exec(input.slice(i))
      i = m ? i + m.index + m[0].length : n
    } else if (!VOID_TAGS.has(parsed.tag) && !parsed.selfClosing) {
      open.push(parsed.tag)
    }
  }
  return closes
}

// If a line consists exclusively of one or more cross-block closing tags
// (e.g. `  </details>` at the end of a list), returns those tag names in order.
const ONLY_CROSS_CLOSE_RE = /^\s*(?:<\/(?:div|details|p)\s*>\s*)+$/i

export function parseOnlyCrossBlockCloses(line: string): string[] | null {
  if (!ONLY_CROSS_CLOSE_RE.test(line)) return null
  const out: string[] = []
  for (const m of line.matchAll(/<\/(div|details|p)\s*>/gi)) {
    out.push(m[1].toLowerCase())
  }
  return out.length > 0 ? out : null
}

// Scans a single inline HTML construct (comment, void/self-closing tag, paired
// known tag with nested same-name tags, or stray close tag) starting at s[pos] === '<'.
// Returns the end index in s, or -1 if s[pos] does not start a valid HTML construct.
export function scanInlineHtmlSpan(s: string, pos: number): number {
  const n = s.length
  if (pos >= n || s[pos] !== '<') return -1
  if (s.startsWith('<!--', pos)) {
    const end = s.indexOf('-->', pos + 4)
    return end >= 0 ? end + 3 : -1
  }
  const first = scanTag(s, pos)
  if (!first) return -1
  if (first.kind === 'close' || first.selfClosing || VOID_TAGS.has(first.tag)) {
    return first.end
  }
  if (RAW_TEXT_TAGS.has(first.tag)) {
    const closeRe = new RegExp(`</${first.tag}\\s*>`, 'i')
    const m = closeRe.exec(s.slice(first.end))
    return m ? first.end + m.index + m[0].length : n
  }
  // Scan forward until matching closing tag for first.tag (respecting nesting
  // and skipping inline backtick code spans in linear time).
  let depth = 1
  let i = first.end
  let nextBt = s.indexOf('`', i)
  while (i < n && depth > 0) {
    const nextLt = s.indexOf('<', i)
    if (nextBt >= 0 && nextBt < i) nextBt = s.indexOf('`', i)
    if (nextBt >= 0 && (nextLt < 0 || nextBt < nextLt)) {
      const btEnd = matchBacktickSpan(s, nextBt)
      i = btEnd > nextBt ? btEnd : nextBt + 1
      continue
    }
    const lt = nextLt
    if (lt < 0) return n
    if (s.startsWith('<!--', lt)) {
      const end = s.indexOf('-->', lt + 4)
      i = end >= 0 ? end + 3 : lt + 4
      continue
    }
    const next = scanTag(s, lt)
    if (!next) {
      i = lt + 1
      continue
    }
    i = next.end
    if (next.kind === 'open' && !next.selfClosing && !VOID_TAGS.has(next.tag)) {
      if (next.tag === first.tag) depth++
    } else if (next.kind === 'close') {
      if (next.tag === first.tag) depth--
    }
  }
  return i
}

// GitHub-style heading slug: lowercase, drop punctuation except '-' and '_',
// spaces to '-', with -1 / -2 suffixes for duplicates within a document.
export function githubSlug(text: string): string {
  return text
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{M}\p{N}\s_-]+/gu, '')
    .replace(/ /g, '-')
}

export function createSlugger(): (rawText: string) => string {
  const seen = new Set<string>()
  const counts = new Map<string, number>()
  return (rawText: string): string => {
    const base = githubSlug(rawText)
    if (!base) return ''
    let candidate = base
    if (seen.has(candidate)) {
      let n = counts.get(base) ?? 1
      while (seen.has(`${base}-${n}`)) n++
      candidate = `${base}-${n}`
      counts.set(base, n + 1)
    } else {
      counts.set(base, 1)
    }
    seen.add(candidate)
    return candidate
  }
}

export function extractHtmlNodeText(node: HtmlNode): string {
  if (node.type === 'text') return node.value
  if (node.tag === 'img') return node.attrs.alt ?? ''
  return node.children.map(extractHtmlNodeText).join('')
}

export function stripMarkdownForSlug(s: string): string {
  // Preserve inline backtick code spans verbatim so generics like `List<T>`
  // keep `<T>` (becoming `listt`) instead of being stripped as HTML tags.
  // Comments, links and images first, over the whole heading: a link label
  // may itself hold a code span ([`foo`](guide.md) -> foo, as GitHub).
  s = s
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
  const parts: string[] = []
  let i = 0
  const n = s.length
  const cleanOutsideCode = (seg: string) =>
    seg
      .replace(/<\/?[a-zA-Z][a-zA-Z0-9-]*(?:\s[^>]*)?\/?>/g, '')
      .replace(/\\([!-/:-@[-`{-~])/g, '$1')
      .replace(/(\*\*\*|\*\*|~~|\*)/g, '')
  while (i < n) {
    const bt = s.indexOf('`', i)
    if (bt < 0) {
      parts.push(cleanOutsideCode(s.slice(i)))
      break
    }
    if (bt > i) parts.push(cleanOutsideCode(s.slice(i, bt)))
    const end = matchBacktickSpan(s, bt)
    if (end > bt) {
      let ticks = 0
      while (bt + ticks < n && s[bt + ticks] === '`') ticks++
      parts.push(s.slice(bt + ticks, end - ticks))
      i = end
    } else {
      parts.push('`')
      i = bt + 1
    }
  }
  return parts.join('')
}
