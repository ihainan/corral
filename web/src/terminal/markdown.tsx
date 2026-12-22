import ReactBase, { createContext, Fragment, useContext, useEffect, useRef, useState, type ComponentType, type CSSProperties, type KeyboardEvent, type MouseEvent, type ReactNode, type RefObject } from 'react'
import { Code } from './Code'
import { t } from '../i18n'
import { Check, ChevronLeft, ChevronRight } from 'lucide-react'
import { AppLink } from '../components/AppLink'
import { classifyLink } from '../linkPolicy'
import {
  classifyHtmlBlockStart,
  createHtmlBalanceTracker,
  createSlugger,
  extractHtmlNodeText,
  findUnmatchedCrossBlockCloses,
  githubSlug,
  MAX_HTML_DEPTH,
  parseOnlyCrossBlockCloses,
  parseSanitizedHtml,
  parseSanitizedHtmlBlock,
  scanInlineHtmlSpan,
  stripMarkdownForSlug,
  type ColorScheme,
  type HtmlNode,
  type SanitizedAttrs,
} from './htmlSanitize'

// A small Markdown renderer for an agent's answers in the conversation view:
// headings, paragraphs, lists (nested by indent), fenced code, quotes, GFM
// tables and rules; inline code, bold, italic, strike-through and links.
// The text comes from the host: it only ever becomes text nodes (never
// HTML), and links are only made for http(s) addresses. A single newline
// inside a paragraph is kept as a line break, as the agent shows it in the
// terminal (joining lines with spaces would also space Chinese apart).

// Optional search-term highlighter threaded into Markdown text, inline code,
// file links, and fenced code blocks (when a match occurs).
export const HighlightOf = createContext<((text: string) => ReactNode) | undefined>(undefined)
const HighlightQueryOf = createContext<string | undefined>(undefined)

export interface PreviewImgProps {
  src?: string
  srcSet?: string
  alt: string
  title?: string
  width?: number
  height?: number
  style?: CSSProperties
}

export interface HtmlRenderOptions {
  allowHtml: boolean
  dark: boolean
  resolveImageSrc?: (rawRelPath: string) => string | null
  ImageComponent?: ComponentType<PreviewImgProps>
  headingScope?: string
  slugger?: (rawText: string) => string
  onFragmentClick?: (e: MouseEvent<HTMLAnchorElement>, href: string) => void
}

let nextHeadingScope = 0

// Optional test-only observer for verifying committed MarkdownChunk memo hits.
let chunkRenderListener: ((chunkIndex: number) => void) | null = null
export function __setMarkdownChunkRenderListener(fn: ((chunkIndex: number) => void) | null): void {
  chunkRenderListener = fn
}

export interface MarkdownChunkSpec {
  text: string
  committed: boolean
  /**
   * Canonical snapshot of relevant heading slug state claimed by preceding chunks
   * (JSON-encoded [seen, counts] subset). Empty string when this chunk has no
   * headings or no prior collision so memo comparison stays O(1) and immutable.
   */
  priorSlugsKey: string
}

function buildPriorSlugsKey(bases: string[], seen: Set<string>, counts: Map<string, number>): string {
  if (bases.length === 0 || seen.size === 0) return ''
  const uniqueBases = [...new Set(bases.filter(Boolean))].sort()
  if (uniqueBases.length === 0) return ''
  const relSeen: string[] = []
  for (const s of seen) {
    for (const b of uniqueBases) {
      if (s === b || s.startsWith(`${b}-`)) {
        relSeen.push(s)
        break
      }
    }
  }
  if (relSeen.length === 0) return ''
  relSeen.sort()
  const relCounts: [string, number][] = []
  for (const b of uniqueBases) {
    const c = counts.get(b)
    if (c !== undefined) relCounts.push([b, c])
  }
  return JSON.stringify([relSeen, relCounts])
}

function createSeededSlugger(priorSlugsKey: string): (rawText: string) => string {
  const seen = new Set<string>()
  const counts = new Map<string, number>()
  if (priorSlugsKey) {
    const [relSeen, relCounts] = JSON.parse(priorSlugsKey) as [string[], [string, number][]]
    for (const s of relSeen) seen.add(s)
    for (const [k, v] of relCounts) counts.set(k, v)
  }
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

interface MarkdownChunkProps {
  chunkIndex: number
  text: string
  copyFn?: (code: string) => void
  copyLabel: string
  soft: boolean
  highlight?: (text: string) => ReactNode
  highlightQuery?: string
  truncated: boolean
  headingScope?: string
  priorSlugsKey: string
}

// Unified chunk component used for BOTH committed chunks and the trailing chunk
// (always keyed by stable numeric chunkIndex). Memoizing the returned <Fragment>
// element via useRef lets React 19 bail out of the entire child subtree on
// unchanged committed chunks (0 re-parses, 0 child renders) while keeping
// `typeof MarkdownChunk === 'function'` for lightweight test walkers and
// eliminating unmount/remount when a trailing chunk transitions to committed.
function MarkdownChunk({
  chunkIndex,
  text,
  copyFn,
  copyLabel,
  soft,
  highlight,
  highlightQuery,
  truncated,
  headingScope,
  priorSlugsKey,
}: MarkdownChunkProps) {
  const cacheRef = useRef<{
    text: string
    copyFn: ((code: string) => void) | undefined
    copyLabel: string
    soft: boolean
    highlight: ((text: string) => ReactNode) | undefined
    highlightQuery: string | undefined
    truncated: boolean
    headingScope: string | undefined
    priorSlugsKey: string
    out: ReactNode
  } | null>(null)
  const prev = cacheRef.current
  if (
    prev &&
    prev.text === text &&
    prev.copyFn === copyFn &&
    prev.copyLabel === copyLabel &&
    prev.soft === soft &&
    prev.highlight === highlight &&
    prev.highlightQuery === highlightQuery &&
    prev.truncated === truncated &&
    prev.headingScope === headingScope &&
    prev.priorSlugsKey === priorSlugsKey
  ) {
    return prev.out
  }
  if (chunkRenderListener) chunkRenderListener(chunkIndex)
  const copy = copyFn ? { fn: copyFn, label: copyLabel } : undefined
  const slugOpts: HtmlRenderOptions | undefined = headingScope
    ? {
        allowHtml: false,
        dark: false,
        headingScope,
        slugger: createSeededSlugger(priorSlugsKey),
      }
    : undefined
  const out = <>{blocks(text.split('\n'), copy, 0, soft, highlight, truncated, highlightQuery, slugOpts)}</>
  cacheRef.current = {
    text,
    copyFn,
    copyLabel,
    soft,
    highlight,
    highlightQuery,
    truncated,
    headingScope,
    priorSlugsKey,
    out,
  }
  return out
}

// Test-only single-pass renderer for byte-for-byte parity assertions against
// chunked Markdown rendering.
export function __renderMarkdownUnchunkedForTest({
  text,
  onCopyCode,
  copyLabel = 'Copy',
  soft = false,
  highlight,
  highlightQuery,
  truncated = false,
  headingScope,
}: {
  text: string
  onCopyCode?: (code: string) => void
  copyLabel?: string
  soft?: boolean
  highlight?: (text: string) => ReactNode
  highlightQuery?: string
  truncated?: boolean
  headingScope?: string
}): ReactNode {
  const copy = onCopyCode ? { fn: onCopyCode, label: copyLabel } : undefined
  const slugOpts: HtmlRenderOptions | undefined = headingScope
    ? {
        allowHtml: false,
        dark: false,
        headingScope,
        slugger: createSlugger(),
      }
    : undefined
  const content = <>{blocks(text.replace(/\r\n?/g, '\n').split('\n'), copy, 0, soft, highlight, truncated, highlightQuery, slugOpts)}</>
  if (!highlight) return content
  return (
    <HighlightOf.Provider value={highlight}>
      <HighlightQueryOf.Provider value={highlightQuery}>{content}</HighlightQueryOf.Provider>
    </HighlightOf.Provider>
  )
}

// soft: a paragraph's lines are one line, as Markdown files mean them (a file
// looked at); else each line break is kept, as an agent's words mean theirs.
// allowHtml: render a strict sanitised subset of inline HTML (used for Markdown
// file previews such as READMEs; off by default for agent conversation text).
export function Markdown({
  text,
  onCopyCode,
  copyLabel = 'Copy',
  soft = false,
  highlight,
  highlightQuery,
  truncated = false,
  allowHtml = false,
  dark = false,
  resolveImageSrc,
  ImageComponent,
  scrollRef,
  headingScope: headingScopeProp,
}: {
  text: string
  onCopyCode?: (code: string) => void
  copyLabel?: string
  soft?: boolean
  highlight?: (text: string) => ReactNode
  highlightQuery?: string
  truncated?: boolean
  allowHtml?: boolean
  dark?: boolean
  resolveImageSrc?: (rawRelPath: string) => string | null
  ImageComponent?: ComponentType<PreviewImgProps>
  scrollRef?: RefObject<HTMLElement | null>
  headingScope?: string
}) {
  const scopeRef = useRef<string | null>(null)
  if (allowHtml && !headingScopeProp && scopeRef.current === null) {
    scopeRef.current = `md-${++nextHeadingScope}`
  }
  const headingScope = headingScopeProp ?? (allowHtml ? scopeRef.current! : undefined)

  // Wrap onCopyCode in a ref so parent re-renders or inline arrow props never
  // invalidate React.memo on committed Markdown chunks.
  const onCopyCodeRef = useRef(onCopyCode)
  onCopyCodeRef.current = onCopyCode
  const stableCopyFnRef = useRef<((code: string) => void) | null>(null)
  if (stableCopyFnRef.current === null) {
    stableCopyFnRef.current = (code: string) => onCopyCodeRef.current?.(code)
  }
  const stableCopyFn = onCopyCode ? stableCopyFnRef.current : undefined
  const copy = stableCopyFn ? { fn: stableCopyFn, label: copyLabel } : undefined

  const splitCacheRef = useRef<{ text: string; chunks: MarkdownChunkSpec[] } | null>(null)

  const htmlOpts: HtmlRenderOptions | undefined = allowHtml
    ? {
        allowHtml: true,
        dark,
        resolveImageSrc,
        ImageComponent,
        headingScope,
        slugger: createSlugger(),
        onFragmentClick: (e, href) => {
          e.preventDefault()
          const raw = href.slice(1)
          let slug = raw
          try {
            slug = decodeURIComponent(raw)
          } catch {
            // keep raw fragment
          }
          slug = slug.trim().toLowerCase()
          if (!slug) return
          const root = (e.currentTarget as HTMLElement).closest('[data-md-scope]')
          const target =
            (root &&
              (document.getElementById(`${headingScope}-${slug}`) ??
                [...root.querySelectorAll<HTMLElement>('[data-md-slug]')].find((el) => el.getAttribute('data-md-slug') === slug))) ||
            null
          if (!target) return
          const box = scrollRef?.current ?? (target.closest('.text-preview') as HTMLElement | null)
          if (box) {
            const boxRect = box.getBoundingClientRect()
            const targetRect = target.getBoundingClientRect()
            box.scrollTop += targetRect.top - boxRect.top - 12
          } else {
            target.scrollIntoView({ block: 'start', inline: 'nearest' })
          }
        },
      }
    : undefined
  try {
    let rendered: ReactNode
    if (allowHtml) {
      rendered = blocks(text.replace(/\r\n?/g, '\n').split('\n'), copy, 0, soft, highlight, truncated, highlightQuery, htmlOpts)
    } else {
      let chunks: MarkdownChunkSpec[]
      if (splitCacheRef.current && splitCacheRef.current.text === text) {
        chunks = splitCacheRef.current.chunks
      } else {
        chunks = splitStableMarkdownChunks(text)
        splitCacheRef.current = { text, chunks }
      }
      const lastIdx = chunks.length - 1
      rendered = chunks.map((ch, idx) => (
        <MarkdownChunk
          key={idx}
          chunkIndex={idx}
          text={ch.text}
          copyFn={stableCopyFn}
          copyLabel={copyLabel}
          soft={soft}
          highlight={highlight}
          highlightQuery={highlightQuery}
          truncated={idx === lastIdx ? truncated : false}
          headingScope={headingScope}
          priorSlugsKey={ch.priorSlugsKey}
        />
      ))
    }
    const content = allowHtml ? (
      <div className="md-doc" data-md-scope={headingScope}>
        {rendered}
      </div>
    ) : (
      <>{rendered}</>
    )
    if (!highlight) return content
    return (
      <HighlightOf.Provider value={highlight}>
        <HighlightQueryOf.Provider value={highlightQuery}>{content}</HighlightQueryOf.Provider>
      </HighlightOf.Provider>
    )
  } catch {
    return <div className="md-fallback">{highlight ? highlight(text) : text}</div>
  }
}

export interface SafeMarkdownProps {
  text: string
  onCopyCode?: (code: string) => void
  copyLabel?: string
  soft?: boolean
  highlight?: (text: string) => ReactNode
  highlightQuery?: string
  truncated?: boolean
  renderImpl?: (props: {
    text: string
    onCopyCode?: (code: string) => void
    copyLabel?: string
    soft?: boolean
    highlight?: (text: string) => ReactNode
    highlightQuery?: string
    truncated?: boolean
  }) => ReactNode
}

// Error-boundary wrapper around Markdown so a renderer failure degrades to
// plain text instead of breaking the surrounding preview or dialog.
export class SafeMarkdown extends ReactBase.Component<SafeMarkdownProps, { failedText: string | null }> {
  state: { failedText: string | null } = { failedText: null }

  static getDerivedStateFromError(): { failedText: string | null } {
    return { failedText: '__err__' }
  }

  static getDerivedStateFromProps(
    nextProps: SafeMarkdownProps,
    prevState: { failedText: string | null },
  ): { failedText: string | null } | null {
    if (prevState.failedText !== null && prevState.failedText !== '__err__' && prevState.failedText !== nextProps.text) {
      return { failedText: null }
    }
    return null
  }

  componentDidCatch() {
    this.setState({ failedText: this.props.text })
  }

  render() {
    const { text, onCopyCode, copyLabel, soft, highlight, highlightQuery, truncated, renderImpl } = this.props
    if (this.state.failedText !== null) {
      return <div className="md-fallback">{highlight ? highlight(text) : text}</div>
    }
    try {
      if (renderImpl) {
        return renderImpl({ text, onCopyCode, copyLabel, soft, highlight, highlightQuery, truncated })
      }
      return (
        <Markdown
          text={text}
          onCopyCode={onCopyCode}
          copyLabel={copyLabel}
          soft={soft}
          highlight={highlight}
          highlightQuery={highlightQuery}
          truncated={truncated}
        />
      )
    } catch {
      return <div className="md-fallback">{highlight ? highlight(text) : text}</div>
    }
  }
}

type Copy = { fn: (code: string) => void; label: string } | undefined
type HighlightFn = ((text: string) => ReactNode) | undefined

// What an inline code span is drawn as, where its page has more to say of
// some (the conversation: a file's path, to be acted on); null: as code.
export const CodeSpanOf = createContext<((text: string) => ReactNode | null) | undefined>(undefined)
function InlineCode({ text }: { text: string }) {
  const draw = useContext(CodeSpanOf)
  const hl = useContext(HighlightOf)
  if (draw) {
    const custom = draw(text)
    if (custom != null) return custom
  }
  if (hl) {
    const marked = hl(text)
    if (marked !== text) return <code>{marked}</code>
  }
  return <code>{breakable(text)}</code>
}
// A long name in code (a test's, a path): may wrap after its _ / . - :, as a
// reader would break it, before it is cut anywhere (see terminal.css).
export function breakable(text: string): ReactNode {
  if (text.length < 24) return text
  const out: ReactNode[] = []
  let at = 0
  for (const m of text.matchAll(/[_/.:-](?=[^_/.:-])/g)) {
    out.push(text.slice(at, m.index + 1), <wbr key={m.index} />)
    at = m.index + 1
  }
  out.push(text.slice(at))
  return out
}
// A link to a subagent conversation, as Antigravity CLI writes them
// ("[Neon 实现子智能体](conversation://<uuid>)"): opens the subagent drawer
// when a handler is present and the target is not the current conversation itself.
export interface ConvoLinkOpenTarget {
  agent: string
  title?: string
}
export interface ConvoLinkContextValue {
  openSub?: (target: ConvoLinkOpenTarget) => void
  selfId?: string
  ancestorIds?: readonly string[] | ReadonlySet<string>
}
export const ConvoLinkOpenContext = createContext<
  ConvoLinkContextValue | ((target: ConvoLinkOpenTarget) => void) | undefined
>(undefined)

function hasAncestorId(ancestors: readonly string[] | ReadonlySet<string> | undefined, target: string): boolean {
  if (!ancestors) return false
  if (ancestors instanceof Set) {
    if (ancestors.has(target)) return true
    for (const id of ancestors) {
      if (id.toLowerCase() === target) return true
    }
    return false
  }
  for (const id of ancestors) {
    if (id.toLowerCase() === target) return true
  }
  return false
}

function stripInlineFormatting(s: string): string {
  return s
    .replace(/`([^`]*)`/g, '$1')
    .replace(/\*\*\*([^*]+)\*\*\*/g, '$1')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/~~([^~]+)~~/g, '$1')
    .replace(/\*([^*]+)\*/g, '$1')
    .trim()
}

function ConvoLink({ label, agentId }: { label: string; agentId: string }) {
  const ctx = useContext(ConvoLinkOpenContext)
  const hl = useContext(HighlightOf)
  const hlQuery = useContext(HighlightQueryOf)
  const openSub = typeof ctx === 'function' ? ctx : ctx?.openSub
  const selfId = typeof ctx === 'function' ? undefined : ctx?.selfId?.toLowerCase()
  const ancestorIds = typeof ctx === 'function' ? undefined : ctx?.ancestorIds
  const plainLabel = stripInlineFormatting(label) || label
  const isCycle = (!!selfId && selfId === agentId) || hasAncestorId(ancestorIds, agentId)
  const canOpen = !!openSub && !isCycle
  const base = canOpen ? (
    <button
      type="button"
      className="md-convo-link"
      data-convo-agent={agentId}
      title={t('sub.open')}
      onClick={() => openSub({ agent: agentId, title: plainLabel })}
    >
      {hl ? hl(plainLabel) : plainLabel}
    </button>
  ) : (
    <span className="md-convo-link is-static" data-convo-agent={agentId}>
      {hl ? hl(plainLabel) : plainLabel}
    </span>
  )
  if (hl && hasTargetOnlyHit(plainLabel, agentId, hl, hlQuery)) {
    return (
      <>
        {base}
        <span className="md-link-hit"> ({hl(agentId)})</span>
      </>
    )
  }
  return base
}

// A link to a file on the host, as Codex writes them ("[a.go:12](/home/me/a.go:12)")
// or Antigravity CLI writes them ("[a.go](file:///home/me/a.go#L12)"):
// its words, as a path to act on where the page can (null: as code, the
// whole path in its title). Never drawn as the markdown it was written in.
export const FileLinkOf = createContext<((label: string, target: string) => ReactNode | null) | undefined>(undefined)
function hasTargetOnlyHit(label: string, target: string, hl?: HighlightFn, hlQuery?: string): boolean {
  if (!hl || !target) return false
  const cleanLabel = label.replace(/[`*_~]/g, '')
  if (hlQuery) {
    const tokens = hlQuery.trim().toLowerCase().split(/\s+/).filter(Boolean)
    if (tokens.length === 0) return false
    const labelLow = cleanLabel.toLowerCase()
    const targetLow = target.toLowerCase()
    return tokens.some((tok) => targetLow.includes(tok) && !labelLow.includes(tok))
  }
  return hl(cleanLabel) === cleanLabel && hl(target) !== target
}

function FileLink({ label, target, rel = false, htmlOpts }: { label: string; target: string; rel?: boolean; htmlOpts?: HtmlRenderOptions }) {
  const draw = useContext(FileLinkOf)
  const hl = useContext(HighlightOf)
  const hlQuery = useContext(HighlightQueryOf)
  const words = label.replace(/^`(.*)`$/, '$1') // ("[`a.go`](…)": the words, not their quotes)
  // (A relative one the page cannot act on — none of a file, or no session: its words, as written.)
  const base =
    draw?.(words, target) ??
    (rel ? (
      <>{inline(label, hl, hlQuery, htmlOpts)}</>
    ) : htmlOpts?.allowHtml && label.includes('<') ? (
      <span title={target}>{inline(label, hl, hlQuery, htmlOpts)}</span>
    ) : (
      <code title={target}>{hl ? hl(words) : words}</code>
    ))
  if (hl && hasTargetOnlyHit(words, target, hl, hlQuery)) {
    return (
      <>
        {base}
        <span className="md-link-hit"> ({hl(target)})</span>
      </>
    )
  }
  return base
}
function decodeFileTarget(target: string): string {
  try {
    const d = decodeURIComponent(target)
    return /[\x00-\x1f\x7f]/.test(d) ? target : d
  } catch {
    return target
  }
}

const fence = /^\s{0,3}(`{3,}|~{3,})\s*([^`\s]*)/
const carouselFenceOpen = /^ {0,3}(`{3,}|~{3,})(.*)$/
const carouselFenceClose = /^ {0,3}(`{3,}|~{3,})[ \t]*$/
const carouselSlideSep = /^\s*<!--\s*slide(?:\s+[^>]*)?-->\s*$/i

// Split the body lines of a ````carousel fenced block on standalone
// `<!-- slide -->` comments while ignoring any `<!-- slide -->` lines nested
// inside inner fenced code blocks (following CommonMark fence rules).
export function splitCarouselSlides(lines: string[]): string[][] {
  const raw: string[][] = [[]]
  let openChar = ''
  let openLen = 0
  for (const line of lines) {
    if (openLen > 0) {
      raw[raw.length - 1].push(line)
      const cm = carouselFenceClose.exec(line)
      if (cm && cm[1][0] === openChar && cm[1].length >= openLen) {
        openChar = ''
        openLen = 0
      }
      continue
    }
    const fm = carouselFenceOpen.exec(line)
    if (fm && (fm[1][0] !== '`' || !fm[2].includes('`'))) {
      openChar = fm[1][0]
      openLen = fm[1].length
      raw[raw.length - 1].push(line)
      continue
    }
    if (carouselSlideSep.test(line)) {
      raw.push([])
      continue
    }
    raw[raw.length - 1].push(line)
  }
  const out: string[][] = []
  for (const slide of raw) {
    let s = 0
    let e = slide.length
    while (s < e && !slide[s].trim()) s++
    while (e > s && !slide[e - 1].trim()) e--
    if (s < e) out.push(slide.slice(s, e))
  }
  return out
}

function MarkdownCarousel({
  slides,
  renderSlide,
  onCopy,
}: {
  slides: string[][]
  renderSlide: (slide: string[]) => ReactNode[]
  onCopy?: Copy
}) {
  const [idx, setIdx] = useState(0)
  const cur = Math.min(Math.max(idx, 0), slides.length - 1)
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return
    if (e.altKey || e.ctrlKey || e.metaKey) return
    const target = e.target as HTMLElement | null
    if (target && target !== e.currentTarget) {
      if (target.closest('pre, code, input, textarea, select, [contenteditable]')) return
      if (!target.closest('.md-carousel-head')) return
    }
    if (e.key === 'ArrowLeft' && cur > 0) {
      e.preventDefault()
      e.stopPropagation()
      setIdx(cur - 1)
    } else if (e.key === 'ArrowRight' && cur < slides.length - 1) {
      e.preventDefault()
      e.stopPropagation()
      setIdx(cur + 1)
    }
  }
  return (
    <div
      className="md-carousel"
      role="region"
      aria-roledescription="carousel"
      aria-label={t('md.carousel.label')}
      tabIndex={0}
      onKeyDown={onKeyDown}
    >
      <div className="md-carousel-head">
        <div className="md-carousel-meta">
          <span className="md-carousel-title">{t('md.carousel.title')}</span>
          <span className="md-carousel-count" data-carousel-count="">
            {cur + 1} / {slides.length}
          </span>
        </div>
        <div className="md-carousel-controls">
          {slides.length > 1 && slides.length <= 10 && (
            <div className="md-carousel-steps">
              {slides.map((_, i) => (
                <button
                  key={i}
                  type="button"
                  className={'md-carousel-step' + (i === cur ? ' is-active' : '')}
                  aria-current={i === cur ? 'step' : undefined}
                  aria-label={t('md.carousel.page', { n: i + 1 })}
                  onClick={() => setIdx(i)}
                >
                  {i + 1}
                </button>
              ))}
            </div>
          )}
          <button
            type="button"
            className="md-carousel-btn"
            disabled={cur === 0}
            aria-label={t('md.carousel.prev')}
            onClick={() => setIdx(cur - 1)}
          >
            <ChevronLeft size={15} aria-hidden="true" />
          </button>
          <button
            type="button"
            className="md-carousel-btn"
            disabled={cur >= slides.length - 1}
            aria-label={t('md.carousel.next')}
            onClick={() => setIdx(cur + 1)}
          >
            <ChevronRight size={15} aria-hidden="true" />
          </button>
          {onCopy && (
            <button
              type="button"
              className="md-carousel-copy"
              onClick={() => onCopy.fn(slides[cur].join('\n'))}
            >
              {onCopy.label}
            </button>
          )}
        </div>
      </div>
      <div className="md-carousel-body">{renderSlide(slides[cur])}</div>
    </div>
  )
}
const heading = /^ {0,3}(#{1,6})[ \t]+(.*)$/
// Quotes and lists nest this deep at most; deeper is shown as text.
const maxDepth = 8
// A table shows at most this many columns and cells; the rows past that are
// shown as text (a few bytes a row could otherwise make millions of cells).
const maxCols = 32
const maxCells = 4000
const rule = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/
const quote = /^\s{0,3}>\s?/
const listItem = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/

// A table's line under its header ("| --- | :-: |"), checked cell by cell (a
// single pattern for it backtracks badly on a long run of spaces).
function isTableSep(line: string): boolean {
  let t = line.trim()
  if (t.startsWith('|')) t = t.slice(1)
  if (t.endsWith('|')) t = t.slice(0, -1)
  const cells = t.split('|')
  return cells.length > 0 && cells.every((c) => /^:?-+:?$/.test(c.trim()))
}

function indentOf(s: string) {
  const m = /^\s*/.exec(s)![0]
  return m.replace(/\t/g, '    ').length
}

// A heading's closing hashes ("## Title ##"), found by scanning: a pattern
// for them backtracks badly on a long run of spaces.
function headingText(s: string): string {
  let end = s.length
  while (end > 0 && (s[end - 1] === ' ' || s[end - 1] === '\t')) end--
  let h = end
  while (h > 0 && s[h - 1] === '#') h--
  if (h < end && (h === 0 || s[h - 1] === ' ' || s[h - 1] === '\t')) end = h
  while (end > 0 && (s[end - 1] === ' ' || s[end - 1] === '\t')) end--
  return s.slice(0, end)
}

function renderContainerFrame(
  frame: { tag: string; attrs: SanitizedAttrs; children: ReactNode[] },
  key: number,
): ReactNode {
  const style: CSSProperties | undefined = frame.attrs.align ? { textAlign: frame.attrs.align } : undefined
  if (frame.tag === 'details') {
    return (
      <details key={key} title={frame.attrs.title} style={style}>
        {frame.children}
      </details>
    )
  }
  // 'div' and cross-block 'p' (using <div> so wrapped block elements like <p>/<ul> are valid HTML).
  return (
    <div key={key} title={frame.attrs.title} style={style}>
      {frame.children}
    </div>
  )
}

// Lightweight heading scanner mirroring blocks() traversal (respecting fences,
// quotes, lists, tables, and carousel slide 0) so chunked heading slug numbers
// match single-pass blocks() byte-for-byte.
function collectChunkHeadingBases(lines: string[], depth: number, out: string[]): void {
  let i = 0
  while (i < lines.length) {
    const line = lines[i]
    let m: RegExpExecArray | null
    if ((m = fence.exec(line))) {
      const mark = m[1]
      const lang = m[2].slice(0, 32)
      const code: string[] = []
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith(mark)) code.push(lines[i++])
      if (i < lines.length) i++
      if (lang.toLowerCase() === 'carousel' && depth < maxDepth) {
        const slides = splitCarouselSlides(code)
        if (slides.length > 0) collectChunkHeadingBases(slides[0], depth + 1, out)
      }
      continue
    }
    if (!line.trim()) {
      i++
      continue
    }
    if ((m = heading.exec(line))) {
      out.push(githubSlug(stripMarkdownForSlug(headingText(m[2]))))
      i++
      continue
    }
    if (rule.test(line) && !listItem.test(line)) {
      i++
      continue
    }
    if (quote.test(line) && depth < maxDepth) {
      const q: string[] = []
      while (i < lines.length && quote.test(lines[i])) q.push(lines[i++].replace(quote, ''))
      collectChunkHeadingBases(q, depth + 1, out)
      continue
    }
    if (line.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1])) {
      const headCols = Math.max(1, Math.min(cells(line).length, maxCols))
      const maxRows = Math.floor(maxCells / headCols) - 1
      i += 2
      let rows = 0
      while (i < lines.length && rows < maxRows && lines[i].includes('|') && lines[i].trim()) {
        i++
        rows++
      }
      continue
    }
    if (depth < maxDepth && (m = listItem.exec(line))) {
      const base = indentOf(line)
      const ordered = /\d/.test(m[2])
      const items: string[][] = []
      while (i < lines.length) {
        const l = lines[i]
        const lm = listItem.exec(l)
        if (lm && indentOf(l) <= base + 1) {
          if (/\d/.test(lm[2]) !== ordered) break
          items.push([])
          i++
          continue
        }
        if (!l.trim()) {
          const next = lines[i + 1]
          if (next === undefined || (!(indentOf(next) > base) && !(listItem.test(next) && indentOf(next) <= base + 1))) break
          items[items.length - 1].push('')
          i++
          continue
        }
        if (indentOf(l) > base) {
          items[items.length - 1].push(l)
          i++
          continue
        }
        break
      }
      for (const rest of items) {
        const sub = dedent(rest)
        if (sub.some((s) => s.trim())) collectChunkHeadingBases(sub, depth + 1, out)
      }
      continue
    }
    i++
  }
}

const partialListMarker = /^\s*([-*+]|\d{1,9}[.)]?)$/

// Split Markdown (for allowHtml=false) into immutable CommittedChunks plus one
// TrailingChunk. Splits ONLY at top-level blank-line boundaries after the next
// block's first non-blank line has arrived (guaranteeing no open fence, list
// continuation, blockquote, or table header can retroactively mutate a prior
// chunk), and precomputes deterministic document-wide heading slugs per chunk.
export function splitStableMarkdownChunks(text: string): MarkdownChunkSpec[] {
  const normalized = text.replace(/\r\n?/g, '\n')
  const lines = normalized.split('\n')
  const rawChunks: { lines: string[]; committed: boolean }[] = []

  let chunkStart = 0
  let lastBlockEnd = -1
  let lastBlockKind: 'none' | 'fence' | 'list' | 'other' = 'none'
  let sawBlankAfterBlock = false
  let blankCountAfterBlock = 0
  let i = 0

  while (i < lines.length) {
    const line = lines[i]
    if (!line.trim()) {
      if (lastBlockEnd > chunkStart) {
        sawBlankAfterBlock = true
        blankCountAfterBlock++
      }
      i++
      continue
    }

    if (sawBlankAfterBlock && lastBlockEnd > chunkStart) {
      // Guard against a half-streamed list marker ("-", "1.") on the very last
      // line after a single blank line following a list (which could still turn
      // into a list item and merge into the preceding list on the next token).
      const holdForStreamingList =
        lastBlockKind === 'list' &&
        blankCountAfterBlock === 1 &&
        i === lines.length - 1 &&
        partialListMarker.test(line)
      if (!holdForStreamingList) {
        rawChunks.push({ lines: lines.slice(chunkStart, lastBlockEnd), committed: true })
        chunkStart = i
        lastBlockEnd = -1
        lastBlockKind = 'none'
        sawBlankAfterBlock = false
        blankCountAfterBlock = 0
      }
    }

    let m: RegExpExecArray | null
    if ((m = fence.exec(line))) {
      const mark = m[1]
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith(mark)) i++
      if (i < lines.length) i++
      lastBlockEnd = i
      lastBlockKind = 'fence'
      sawBlankAfterBlock = false
      blankCountAfterBlock = 0
      continue
    }
    if (heading.test(line)) {
      i++
      lastBlockEnd = i
      lastBlockKind = 'other'
      sawBlankAfterBlock = false
      blankCountAfterBlock = 0
      continue
    }
    if (rule.test(line) && !listItem.test(line)) {
      i++
      lastBlockEnd = i
      lastBlockKind = 'other'
      sawBlankAfterBlock = false
      blankCountAfterBlock = 0
      continue
    }
    if (quote.test(line)) {
      while (i < lines.length && quote.test(lines[i])) i++
      lastBlockEnd = i
      lastBlockKind = 'other'
      sawBlankAfterBlock = false
      blankCountAfterBlock = 0
      continue
    }
    if (line.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1])) {
      const headCols = Math.max(1, Math.min(cells(line).length, maxCols))
      const maxRows = Math.floor(maxCells / headCols) - 1
      i += 2
      let rows = 0
      while (i < lines.length && rows < maxRows && lines[i].includes('|') && lines[i].trim()) {
        i++
        rows++
      }
      lastBlockEnd = i
      lastBlockKind = 'other'
      sawBlankAfterBlock = false
      blankCountAfterBlock = 0
      continue
    }
    if ((m = listItem.exec(line))) {
      const base = indentOf(line)
      const ordered = /\d/.test(m[2])
      while (i < lines.length) {
        const l = lines[i]
        const lm = listItem.exec(l)
        if (lm && indentOf(l) <= base + 1) {
          if (/\d/.test(lm[2]) !== ordered) break
          i++
          continue
        }
        if (!l.trim()) {
          const next = lines[i + 1]
          if (next === undefined || (!(indentOf(next) > base) && !(listItem.test(next) && indentOf(next) <= base + 1))) break
          i++
          continue
        }
        if (indentOf(l) > base) {
          i++
          continue
        }
        break
      }
      // If the list broke on an indented whitespace-only line (e.g. "  ") that
      // caused a prior blank line to be absorbed into the list item, preserve
      // that witness blank line inside the list chunk so blocks() reproduces the
      // exact same trailing newline (e.g. inside an unclosed nested code fence).
      if (i < lines.length && !lines[i].trim() && indentOf(lines[i]) > base) {
        i++
        lastBlockEnd = i
        lastBlockKind = 'list'
        sawBlankAfterBlock = true
        blankCountAfterBlock = 1
      } else {
        lastBlockEnd = i
        lastBlockKind = 'list'
        sawBlankAfterBlock = false
        blankCountAfterBlock = 0
      }
      continue
    }
    i++
    lastBlockEnd = i
    lastBlockKind = 'other'
    sawBlankAfterBlock = false
    blankCountAfterBlock = 0
  }

  rawChunks.push({ lines: lines.slice(chunkStart), committed: false })

  // Deterministic document-wide heading slug state propagation across chunks.
  const seen = new Set<string>()
  const counts = new Map<string, number>()
  const out: MarkdownChunkSpec[] = []
  for (const rc of rawChunks) {
    const bases: string[] = []
    collectChunkHeadingBases(rc.lines, 0, bases)
    const priorSlugsKey = buildPriorSlugsKey(bases, seen, counts)
    for (const base of bases) {
      if (!base) continue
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
    }
    out.push({
      text: rc.lines.join('\n'),
      committed: rc.committed,
      priorSlugsKey,
    })
  }
  return out
}

function blocks(
  lines: string[],
  copy: Copy,
  depth: number,
  soft = false,
  hl?: HighlightFn,
  truncated = false,
  hlQuery?: string,
  htmlOpts?: HtmlRenderOptions,
): ReactNode[] {
  const out: ReactNode[] = []
  const containerStack: { tag: string; attrs: SanitizedAttrs; children: ReactNode[] }[] = []
  const droppedOpens: string[] = []
  const pushOut = (node: ReactNode) => {
    if (containerStack.length > 0) containerStack[containerStack.length - 1].children.push(node)
    else out.push(node)
  }
  const nextKey = () => (containerStack.length > 0 ? containerStack[containerStack.length - 1].children.length : out.length)
  const openContainer = (tag: string, attrs: SanitizedAttrs) => {
    if (containerStack.length < MAX_HTML_DEPTH && droppedOpens.length === 0) {
      containerStack.push({ tag, attrs, children: [] })
    } else {
      droppedOpens.push(tag)
    }
  }
  const hasOpenContainer = (tag: string) =>
    droppedOpens.includes(tag) || containerStack.some((f) => f.tag === tag)
  const popContainer = (closeTag?: string) => {
    if (closeTag && droppedOpens.length > 0) {
      for (let k = droppedOpens.length - 1; k >= 0; k--) {
        if (droppedOpens[k] === closeTag) {
          droppedOpens.length = k
          return
        }
      }
      // Do not close an outer real container while deeper unclosed opens remain
      // unless it explicitly matches one below them; fall through to check containerStack.
    }
    if (containerStack.length === 0) return
    let idx = containerStack.length - 1
    if (closeTag) {
      idx = -1
      for (let k = containerStack.length - 1; k >= 0; k--) {
        if (containerStack[k].tag === closeTag) {
          idx = k
          break
        }
      }
      if (idx < 0) return
      droppedOpens.length = 0
    }
    while (containerStack.length > idx) {
      const frame = containerStack.pop()!
      pushOut(renderContainerFrame(frame, nextKey()))
    }
  }
  let i = 0
  let para: string[] = []
  const flush = () => {
    if (para.length) {
      const rawPara = para
      para = []
      pushOut(<p key={nextKey()}>{inlineLines(rawPara, soft, hl, hlQuery, htmlOpts)}</p>)
      if (htmlOpts?.allowHtml && (containerStack.length > 0 || droppedOpens.length > 0)) {
        for (const closeTag of findUnmatchedCrossBlockCloses(rawPara.join('\n'))) {
          popContainer(closeTag)
        }
      }
    }
  }
  while (i < lines.length) {
    const line = lines[i]
    let m: RegExpExecArray | null
    if ((m = fence.exec(line))) {
      flush()
      const mark = m[1]
      const lang = m[2].slice(0, 32)
      const code: string[] = []
      i++
      while (i < lines.length && !lines[i].trimStart().startsWith(mark)) code.push(lines[i++])
      const closed = i < lines.length
      if (closed) i++
      const body = code.join('\n')
      // When a preview message was truncated by the server, an unclosed trailing
      // fenced code block holds partial code and must not offer a copy button.
      const blockCopy = truncated && !closed ? undefined : copy
      if (lang.toLowerCase() === 'carousel' && depth < maxDepth) {
        const slides = splitCarouselSlides(code)
        if (slides.length > 0) {
          pushOut(
            <MarkdownCarousel
              key={nextKey()}
              slides={slides}
              renderSlide={(sl) => blocks(sl, blockCopy, depth + 1, soft, hl, truncated && !closed, hlQuery, htmlOpts)}
              onCopy={blockCopy}
            />,
          )
          continue
        }
      }
      pushOut(
        <div className="md-code" key={nextKey()}>
          {/* (A bar of its own: the button covers none of the code.) */}
          {(blockCopy || lang) && (
            <div className="md-code-head">
              <span className="md-code-lang">{lang}</span>
              {blockCopy && (
                <button type="button" className="md-code-copy" onClick={() => blockCopy.fn(body)} aria-label={lang ? `${blockCopy.label} (${lang})` : blockCopy.label}>
                  {blockCopy.label}
                </button>
              )}
            </div>
          )}
          <CodePre text={body} lang={lang || undefined} closed={closed} />
        </div>,
      )
      continue
    }
    if (!line.trim()) {
      flush()
      i++
      continue
    }
    const htmlStart = htmlOpts?.allowHtml ? classifyHtmlBlockStart(line) : null
    if (htmlStart) {
      flush()
      if (htmlStart.kind === 'raw') {
        const closeRe = new RegExp(`</${htmlStart.tag}\\s*>`, 'i')
        while (i < lines.length) {
          const l = lines[i++]
          if (closeRe.test(l)) break
        }
        continue
      }
      if (htmlStart.kind === 'comment') {
        const commentLines: string[] = []
        let closed = false
        while (i < lines.length) {
          const l = lines[i++]
          commentLines.push(l)
          if (l.includes('-->')) {
            closed = true
            break
          }
        }
        // CommonMark Type 2: an unclosed `<!--` hides everything through EOF.
        if (!closed) continue
        const rendered = renderSanitizedHtml(commentLines.join('\n'), htmlOpts!, hl, hlQuery, false)
        if (rendered.length > 0) {
          pushOut(<Fragment key={nextKey()}>{rendered}</Fragment>)
        }
        continue
      }
      // CommonMark Type 6 block-level HTML tag: ends at a blank line, or when a
      // balanced HTML block is immediately followed by a Markdown block or table.
      const htmlLines: string[] = [line]
      const bal = createHtmlBalanceTracker()
      bal.feed(line)
      i++
      while (i < lines.length && lines[i].trim() && !fence.test(lines[i])) {
        const nextLine = lines[i]
        const isNextTable = nextLine.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1])
        if (
          !classifyHtmlBlockStart(nextLine) &&
          (heading.test(nextLine) || rule.test(nextLine) || quote.test(nextLine) || listItem.test(nextLine) || isNextTable) &&
          bal.isBalanced()
        ) {
          break
        }
        htmlLines.push(nextLine)
        bal.feed(nextLine)
        i++
      }
      const events = parseSanitizedHtmlBlock(htmlLines.join('\n'), { resolveImageSrc: htmlOpts!.resolveImageSrc })
      for (const ev of events) {
        if (ev.kind === 'open') {
          openContainer(ev.tag, ev.attrs)
        } else if (ev.kind === 'close') {
          popContainer(ev.tag)
        } else {
          const rendered = renderHtmlNode(ev.node, nextKey(), htmlOpts!, hl, hlQuery, false)
          if (rendered !== null) pushOut(rendered)
        }
      }
      continue
    }
    if ((m = heading.exec(line))) {
      flush()
      const level = Math.min(m[1].length + 2, 6)
      const H = `h${level}` as 'h3'
      const rawHeading = headingText(m[2])
      const slug = htmlOpts?.slugger ? htmlOpts.slugger(stripMarkdownForSlug(rawHeading)) : ''
      const headingId = slug && htmlOpts?.headingScope ? `${htmlOpts.headingScope}-${slug}` : undefined
      pushOut(
        <H key={nextKey()} id={headingId} data-md-slug={slug || undefined}>
          {inline(rawHeading, hl, hlQuery, htmlOpts)}
        </H>,
      )
      i++
      continue
    }
    if (rule.test(line) && !listItem.test(line)) {
      flush()
      pushOut(<hr key={nextKey()} />)
      i++
      continue
    }
    if (quote.test(line) && depth < maxDepth) {
      flush()
      const q: string[] = []
      while (i < lines.length && quote.test(lines[i])) q.push(lines[i++].replace(quote, ''))
      pushOut(<blockquote key={nextKey()}>{blocks(q, copy, depth + 1, soft, hl, truncated && i >= lines.length, hlQuery, htmlOpts)}</blockquote>)
      continue
    }
    if (line.includes('|') && i + 1 < lines.length && isTableSep(lines[i + 1])) {
      flush()
      const head = cells(line).slice(0, maxCols)
      const align = cells(lines[i + 1]).slice(0, maxCols).map((c) => (c.startsWith(':') && c.endsWith(':') ? 'center' : c.endsWith(':') ? 'right' : undefined))
      i += 2
      const rows: string[][] = []
      const maxRows = Math.floor(maxCells / head.length) - 1
      while (i < lines.length && rows.length < maxRows && lines[i].includes('|') && lines[i].trim()) rows.push(cells(lines[i++]).slice(0, maxCols))
      pushOut(
        <div className="md-table" key={nextKey()}>
          <table>
            <thead>
              <tr>{head.map((c, j) => <th key={j} style={{ textAlign: align[j] }}>{inline(c, hl, hlQuery, htmlOpts)}</th>)}</tr>
            </thead>
            <tbody>
              {rows.map((r, k) => (
                <tr key={k}>{head.map((_, j) => <td key={j} style={{ textAlign: align[j] }}>{inline(r[j] ?? '', hl, hlQuery, htmlOpts)}</td>)}</tr>
              ))}
            </tbody>
          </table>
        </div>,
      )
      continue
    }
    if (depth < maxDepth && (m = listItem.exec(line))) {
      flush()
      const base = indentOf(line)
      const ordered = /\d/.test(m[2])
      const items: { first: string; rest: string[]; start?: number }[] = []
      const trailingListCloses: string[] = []
      while (i < lines.length) {
        const l = lines[i]
        const lm = listItem.exec(l)
        if (lm && indentOf(l) <= base + 1) {
          if (/\d/.test(lm[2]) !== ordered) break
          items.push({ first: lm[3], rest: [], start: ordered ? parseInt(lm[2], 10) : undefined })
          i++
          continue
        }
        if (!l.trim()) {
          // A blank line ends the list unless an indented line or another item follows.
          const next = lines[i + 1]
          if (next === undefined || (!(indentOf(next) > base) && !(listItem.test(next) && indentOf(next) <= base + 1))) break
          if (htmlOpts?.allowHtml && (containerStack.length > 0 || droppedOpens.length > 0)) {
            const nextCloses = parseOnlyCrossBlockCloses(next)
            if (nextCloses && nextCloses.some(hasOpenContainer)) break
          }
          items[items.length - 1].rest.push('')
          i++
          continue
        }
        if (indentOf(l) > base) {
          if (htmlOpts?.allowHtml && (containerStack.length > 0 || droppedOpens.length > 0)) {
            const lineCloses = parseOnlyCrossBlockCloses(l)
            if (lineCloses && lineCloses.some(hasOpenContainer)) {
              trailingListCloses.push(...lineCloses)
              i++
              break
            }
          }
          items[items.length - 1].rest.push(l)
          i++
          continue
        }
        break
      }
      const List = ordered ? 'ol' : 'ul'
      pushOut(
        <List key={nextKey()} start={ordered && items[0].start !== 1 ? items[0].start : undefined}>
          {items.map((it, k) => {
            let sub = dedent(it.rest)
            // (Soft: the lines right under an item's first, before a blank
            // or a block of its own, are more of its words, as in a paragraph.)
            let n = 0
            if (soft) while (n < sub.length && sub[n].trim() && !listItem.test(sub[n]) && !rule.test(sub[n]) && !sub[n].includes('|') && !/^\s*(```|~~~|>|#{1,6}\s)/.test(sub[n])) n++
            const words = [it.first, ...sub.slice(0, n)]
            sub = sub.slice(n)
            // (A task, as GitHub writes them: "[ ] " or "[x] " first, a box to see — not to tick.)
            const task = /^\[([ xX])\]\s+/.exec(words[0])
            if (task) words[0] = words[0].slice(task[0].length)
            return (
              <li key={k} className={task ? 'md-task-item' : undefined}>
                {task && (
                  <span className={'md-task' + (task[1] !== ' ' ? ' is-done' : '')} role="img" aria-label={t(task[1] !== ' ' ? 'convo.taskDone' : 'convo.taskTodo')}>
                    {task[1] !== ' ' && <Check size={11} strokeWidth={3} aria-hidden="true" />}
                  </span>
                )}
                {n ? inlineLines(words, true, hl, hlQuery, htmlOpts) : inline(words[0], hl, hlQuery, htmlOpts)}
                {sub.some((s) => s.trim()) && blocks(sub, copy, depth + 1, soft, hl, truncated && i >= lines.length && k === items.length - 1, hlQuery, htmlOpts)}
              </li>
            )
          })}
        </List>,
      )
      if (htmlOpts?.allowHtml && (containerStack.length > 0 || droppedOpens.length > 0)) {
        for (const it of items) {
          for (const closeTag of findUnmatchedCrossBlockCloses([it.first, ...it.rest].join('\n'))) {
            popContainer(closeTag)
          }
        }
        for (const closeTag of trailingListCloses) {
          popContainer(closeTag)
        }
      }
      continue
    }
    para.push(line)
    i++
  }
  flush()
  while (containerStack.length > 0) popContainer()
  return out
}

function dedent(lines: string[]): string[] {
  // (By a loop: Math.min(...lines) of a long list goes past how many arguments a call takes — review.)
  let n = Infinity
  for (const l of lines) if (l.trim()) n = Math.min(n, indentOf(l))
  if (!isFinite(n)) return lines
  return lines.map((l) => l.replace(/\t/g, '    ').slice(n))
}

function cells(line: string): string[] {
  let s = line.trim()
  if (s.startsWith('|')) s = s.slice(1)
  if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1)
  const out: string[] = []
  let cur = ''
  let code = false
  for (let k = 0; k < s.length; k++) {
    const c = s[k]
    if (c === '\\' && s[k + 1] === '|') {
      cur += '|'
      k++
    } else if (c === '`') {
      code = !code
      cur += c
    } else if (c === '|' && !code) {
      out.push(cur.trim())
      cur = ''
    } else cur += c
  }
  out.push(cur.trim())
  return out
}

// (Soft: where a line ends in an odd run of backslashes — one escaped is no
// mark — or two spaces, the break is kept; the backslash is the mark, not shown.)
const hardEnd = (l: string) => / {2,}$/.test(l) || /(?:^|[^\\])(?:\\\\)*\\$/.test(l)
// Writing that sets no space between its words: Chinese and Japanese (CJK
// ideographs, kana, their punctuation and full-width forms). Not Korean: it
// spaces its words, so its line break is a space, as browsers make it.
const unspaced = /[\u3000-\u9fff\uf900-\ufaff\uff00-\uffef]/
// (Its last seen character, past any closing marks of emphasis or code.)
const lastSeen = (l: string) => l.trimEnd().replace(/[*_~`]+$/, '').slice(-1)
const firstSeen = (l: string) => l.trimStart().replace(/^[*_~`]+/, '').slice(0, 1)

function inlineLines(lines: string[], soft = false, hl?: HighlightFn, hlQuery?: string, htmlOpts?: HtmlRenderOptions): ReactNode {
  // When inline HTML is enabled in soft-wrapped Markdown (e.g. a README), merge
  // continuation lines of a multi-line known HTML construct in O(N) linear time
  // using an incremental balance tracker (inline code spans stay opaque so hard
  // line breaks after `<Widget />` in backticks are preserved).
  let effective = lines
  if (htmlOpts?.allowHtml && soft && lines.length > 1 && lines.some((l) => l.includes('<'))) {
    const merged: string[] = []
    let curGroup: string[] | null = null
    const bal = createHtmlBalanceTracker()
    for (const raw of lines) {
      if (curGroup !== null) {
        curGroup.push(raw.trim())
        bal.feed(raw)
        if (bal.isBalanced()) {
          merged.push(curGroup.join(' '))
          curGroup = null
        }
      } else {
        bal.feed(raw)
        if (bal.isBalanced()) {
          merged.push(raw)
        } else {
          curGroup = [raw]
        }
      }
    }
    if (curGroup !== null) merged.push(curGroup.join(' '))
    effective = merged
  }
  return effective.map((l, k) => {
    const brk = k > 0 && (!soft || hardEnd(effective[k - 1]))
    const glued = k > 0 && !brk && unspaced.test(lastSeen(effective[k - 1])) && unspaced.test(firstSeen(l))
    // (Soft, a line marked to break with a backslash: the mark goes.)
    const text = soft && k < effective.length - 1 && !/ {2,}$/.test(l) && hardEnd(l) ? l.replace(/\\$/, '') : l
    return (
      <Fragment key={k}>
        {brk ? <br /> : k > 0 && !glued ? ' ' : null}
        {inline(text.trim(), hl, hlQuery, htmlOpts)}
      </Fragment>
    )
  })
}

// Inline spans, left to right; the first match at the earliest place wins.
// Text reaches here a line at a time (no newlines). Each pattern is searched
// forward from where the text has got to, and its next match kept, so a long
// line is not searched again from the start for every span on it.
const wide = '\\u3000-\\u303f\\uff00-\\uffef' // full-width punctuation ends a bare address
interface SpanRule {
  re: RegExp
  isLink?: boolean
  isHtmlBr?: boolean
  htmlOnly?: boolean
  make: (m: RegExpExecArray, key: number, hl?: HighlightFn, hlQuery?: string, htmlOpts?: HtmlRenderOptions, inLink?: boolean) => ReactNode
}
const spans: SpanRule[] = [
  { re: /`([^`]+)`/g, make: (m, k) => <InlineCode key={k} text={m[1]} /> },
  // (A mark written to be shown as itself — \* — not as emphasis; the backslash not shown. Not in code: that is matched first.)
  { re: /\\([!-/:-@[-`{-~])/g, make: (m, k, hl) => <Fragment key={k}>{hl ? hl(m[1]) : m[1]}</Fragment> },
  // (A line break written as HTML, as in a table's cell: the one tag taken; any other stays text.)
  { re: /<br\s*\/?>/gi, isHtmlBr: true, make: (_m, k) => <br key={k} /> },
  // (A picture: never loaded from elsewhere — a link to it, by its words.)
  { re: /!\[([^\]]{0,500})\]\((https?:\/\/[^\s)]{1,2000})\)/g, isLink: true, make: (m, k, hl, hlQuery) => link(m[2], hl ? hl(m[1] || m[2]) : m[1] || m[2], k, m[1] || undefined, hl, hlQuery) },
  // (A link's words are only words: no code span in them is drawn as more — a button in a link opens both.)
  { re: /\[([^\]]{1,500})\]\((https?:\/\/[^\s)]{1,2000})\)/g, isLink: true, make: (m, k, hl, hlQuery, htmlOpts) => link(m[2], <CodeSpanOf.Provider value={undefined}>{inline(m[1], hl, hlQuery, htmlOpts, true)}</CodeSpanOf.Provider>, k, m[1], hl, hlQuery) },
  // (Fragment link inside a Markdown file preview: scrolls to the heading in the same preview.)
  {
    re: /\[([^\]]{1,500})\]\((#[^\s)]{1,200})\)/g,
    isLink: true,
    htmlOnly: true,
    make: (m, k, hl, hlQuery, htmlOpts) => (
      <a key={k} href={m[2]} onClick={(e) => htmlOpts?.onFragmentClick?.(e, m[2])}>
        {inline(m[1], hl, hlQuery, htmlOpts, true)}
      </a>
    ),
  },
  // (Its words may hold one level of [brackets] — a route's [id].ts; its path one level of (parens).)
  { re: /\[((?:[^[\]\n]|\[[^[\]\n]{0,200}\]){1,500})\]\((\/(?!\/)(?:[^\s()]|\([^\s()]{0,200}\)){1,2000})\)/g, isLink: true, make: (m, k, _hl, _hq, htmlOpts) => <FileLink key={k} label={m[1]} target={m[2]} htmlOpts={htmlOpts} /> },
  // (A file:// link to a file on the host, as Antigravity CLI writes them: "[a.go](file:///home/me/a.go#L10-L20)".)
  { re: /\[((?:[^[\]\n]|\[[^[\]\n]{0,200}\]){1,500})\]\(file:\/\/(?:localhost)?(\/(?!\/)(?:[^\s()]|\([^\s()]{0,200}\)){1,2000})\)/gi, isLink: true, make: (m, k, _hl, _hq, htmlOpts) => <FileLink key={k} label={m[1]} target={decodeFileTarget(m[2])} htmlOpts={htmlOpts} /> },
  // (A conversation:// link to a subagent conversation, as Antigravity CLI writes them: "[Neon](conversation://<uuid>)".)
  { re: /\[((?:[^[\]\n]|\[[^[\]\n]{0,200}\]){1,500})\]\(conversation:\/\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\)/gi, isLink: true, make: (m, k) => <ConvoLink key={k} label={m[1]} agentId={m[2].toLowerCase()} /> },
  // (A link to a file relative to the agent's folder, as Claude Code writes them: "[a.ts](src/a.ts#L42)". No scheme, no anchor alone.)
  { re: /\[((?:[^[\]\n]|\[[^[\]\n]{0,200}\]){1,500})\]\(((?![a-zA-Z][\w+.-]*:|#|\/)[^\s()<>]{1,1024})\)/g, isLink: true, make: (m, k, _hl, _hq, htmlOpts) => <FileLink key={k} label={m[1]} target={m[2]} rel htmlOpts={htmlOpts} /> },
  { re: new RegExp(`https?://[^\\s<>()${wide}"']{0,2000}[^\\s<>()${wide}"'.,;:!?]`, 'g'), isLink: true, make: (m, k, hl) => link(m[0], hl ? hl(m[0]) : m[0], k) },
  // (Its last a code span whole, or a mark that is neither a space nor a backtick: **`SKILL.md`** bold too — 11-13,
  // before, a bold ending in code kept its stars.)
  { re: /\*\*\*(?=[^\s*])([^*]{0,1000}?[^\s*])\*\*\*/g, make: (m, k, hl, hlQuery, htmlOpts, inLink) => <strong key={k}><em>{inline(m[1], hl, hlQuery, htmlOpts, inLink)}</em></strong> },
  { re: /\*\*(?=\S)((?:`[^`]{0,500}`|[^`]){0,1000}?(?:`[^`]{0,500}`|[^`\s]))\*\*/g, make: (m, k, hl, hlQuery, htmlOpts, inLink) => <strong key={k}>{inline(m[1], hl, hlQuery, htmlOpts, inLink)}</strong> },
  { re: /~~(?=\S)([^~]{0,2000}?\S)~~/g, make: (m, k, hl, hlQuery, htmlOpts, inLink) => <del key={k}>{inline(m[1], hl, hlQuery, htmlOpts, inLink)}</del> },
  { re: /(?<![*\w])\*(?=\S)([^*]{0,2000}?\S)\*(?![*\w])/g, make: (m, k, hl, hlQuery, htmlOpts, inLink) => <em key={k}>{inline(m[1], hl, hlQuery, htmlOpts, inLink)}</em> },
]

function link(
  href: string,
  children: ReactNode,
  key: number,
  rawLabel?: string,
  hl?: HighlightFn,
  hlQuery?: string,
) {
  const baseUrl = typeof window !== 'undefined' && window.location?.href ? window.location.href : 'http://localhost/'
  const info = classifyLink(href, baseUrl)
  if (!info.safe || !info.normalizedHref) {
    return <Fragment key={key}>{children}</Fragment>
  }
  const el = (
    <AppLink key={key} href={info.normalizedHref}>
      {children}
    </AppLink>
  )
  if (hl && rawLabel !== undefined && hasTargetOnlyHit(rawLabel, info.normalizedHref, hl, hlQuery)) {
    return (
      <Fragment key={key}>
        {el}
        <span className="md-link-hit"> ({hl(info.normalizedHref)})</span>
      </Fragment>
    )
  }
  return el
}

function cssSize(v?: string): string | undefined {
  if (!v) return undefined
  return /^\d+$/.test(v) ? `${v}px` : v
}

function renderSanitizedHtml(
  raw: string,
  htmlOpts: HtmlRenderOptions,
  hl?: HighlightFn,
  hlQuery?: string,
  inLink = false,
): ReactNode[] {
  const nodes = parseSanitizedHtml(raw, { resolveImageSrc: htmlOpts.resolveImageSrc })
  return nodes.map((n, idx) => renderHtmlNode(n, idx, htmlOpts, hl, hlQuery, inLink))
}

function renderHtmlNode(
  node: HtmlNode,
  key: number,
  htmlOpts: HtmlRenderOptions,
  hl?: HighlightFn,
  hlQuery?: string,
  inLink = false,
  inCode = false,
): ReactNode {
  if (node.type === 'text') {
    if (inCode) return hl ? <Fragment key={key}>{hl(node.value)}</Fragment> : node.value
    // Render Markdown inline emphasis/code/links inside HTML text nodes, while
    // disabling HTML re-entry (already parsed) and avoiding nested <a> tags.
    return <Fragment key={key}>{inline(node.value, hl, hlQuery, undefined, inLink)}</Fragment>
  }
  const { tag, attrs, children } = node
  if (tag === 'br') return <br key={key} />
  if (tag === 'source') return null

  if (tag === 'picture') {
    const scheme: ColorScheme = htmlOpts.dark ? 'dark' : 'light'
    let chosenSource: Extract<HtmlNode, { type: 'element' }> | null = null
    const rest: HtmlNode[] = []
    for (const ch of children) {
      if (ch.type === 'element' && ch.tag === 'source') {
        if (!chosenSource && ch.attrs.srcset && (!ch.attrs.media || ch.attrs.media === scheme)) {
          chosenSource = ch
        }
      } else {
        rest.push(ch)
      }
    }
    const hasImg = rest.some((ch) => ch.type === 'element' && ch.tag === 'img')
    if (!hasImg) {
      return <Fragment key={key}>{rest.map((ch, idx) => renderHtmlNode(ch, idx, htmlOpts, hl, hlQuery, inLink, inCode))}</Fragment>
    }
    // When a custom queued ImageComponent is in use (file preview), apply a
    // matching local <source> directly to the <img> instead of emitting a bare
    // <source srcSet="/api/..."> that would bypass the per-session transfer queue.
    const chosenSrcset = chosenSource?.attrs.srcset
    const applySourceToImg = Boolean(htmlOpts.ImageComponent && chosenSrcset && chosenSrcset.includes('/api/sessions/'))
    const chosenFirstUrl = applySourceToImg ? chosenSrcset!.split(',')[0].trim().split(/\s+/)[0] : undefined
    const effectiveRest = applySourceToImg
      ? rest.map((ch) =>
          ch.type === 'element' && ch.tag === 'img'
            ? { ...ch, attrs: { ...ch.attrs, src: chosenFirstUrl, srcset: undefined } }
            : ch,
        )
      : rest
    const renderedRest = effectiveRest.map((ch, idx) => renderHtmlNode(ch, idx, htmlOpts, hl, hlQuery, inLink, inCode))
    return (
      <picture key={`${key}-${scheme}`} title={attrs.title}>
        {chosenSource && !applySourceToImg && <source srcSet={chosenSource.attrs.srcset} />}
        {renderedRest}
      </picture>
    )
  }

  if (tag === 'img') {
    if (!attrs.src && !attrs.srcset) return null
    const style: CSSProperties = {}
    let htmlWidth: number | undefined
    let htmlHeight: number | undefined
    if (attrs.width) {
      style.width = cssSize(attrs.width)
      if (!attrs.width.endsWith('%')) htmlWidth = parseInt(attrs.width, 10)
    }
    if (attrs.height) {
      if (!attrs.width) {
        style.height = cssSize(attrs.height)
        style.width = 'auto'
      } else if (attrs.height.endsWith('%')) {
        style.height = attrs.height
      } else {
        htmlHeight = parseInt(attrs.height, 10)
      }
    }
    if (attrs.align === 'center') {
      style.display = 'block'
      style.marginInline = 'auto'
    } else if (attrs.align === 'left') {
      style.display = 'block'
      style.marginRight = 'auto'
    } else if (attrs.align === 'right') {
      style.display = 'block'
      style.marginLeft = 'auto'
    }
    const imgProps: PreviewImgProps = {
      src: attrs.src,
      srcSet: attrs.srcset,
      alt: attrs.alt ?? '',
      title: attrs.title,
      width: htmlWidth,
      height: htmlHeight,
      style: Object.keys(style).length ? style : undefined,
    }
    if (htmlOpts.ImageComponent) {
      const Img = htmlOpts.ImageComponent
      return <Img key={key} {...imgProps} />
    }
    return <img key={key} {...imgProps} referrerPolicy="no-referrer" />
  }

  const nextInLink = inLink || tag === 'a'
  const nextInCode = inCode || tag === 'code' || tag === 'kbd'
  const renderedKids = children.map((ch, idx) => renderHtmlNode(ch, idx, htmlOpts, hl, hlQuery, nextInLink, nextInCode))

  if (tag === 'a') {
    if (!attrs.href || inLink) return <Fragment key={key}>{renderedKids}</Fragment>
    if (attrs.href.startsWith('#')) {
      return (
        <a key={key} href={attrs.href} title={attrs.title} onClick={(e) => htmlOpts.onFragmentClick?.(e, attrs.href!)}>
          {renderedKids}
        </a>
      )
    }
    return (
      <AppLink key={key} href={attrs.href} title={attrs.title}>
        {renderedKids}
      </AppLink>
    )
  }

  const style: CSSProperties | undefined = attrs.align ? { textAlign: attrs.align } : undefined
  const isHeading = tag === 'h1' || tag === 'h2' || tag === 'h3' || tag === 'h4' || tag === 'h5' || tag === 'h6'
  const slug = isHeading && htmlOpts.slugger ? htmlOpts.slugger(extractHtmlNodeText(node)) : ''
  const headingId = slug && htmlOpts.headingScope ? `${htmlOpts.headingScope}-${slug}` : undefined
  const props = { key, id: headingId, 'data-md-slug': slug || undefined, title: attrs.title, style }
  switch (tag) {
    case 'p':
      return <p {...props}>{renderedKids}</p>
    case 'div':
      return <div {...props}>{renderedKids}</div>
    case 'span':
      return <span {...props}>{renderedKids}</span>
    case 'h1':
      return <h1 {...props}>{renderedKids}</h1>
    case 'h2':
      return <h2 {...props}>{renderedKids}</h2>
    case 'h3':
      return <h3 {...props}>{renderedKids}</h3>
    case 'h4':
      return <h4 {...props}>{renderedKids}</h4>
    case 'h5':
      return <h5 {...props}>{renderedKids}</h5>
    case 'h6':
      return <h6 {...props}>{renderedKids}</h6>
    case 'b':
      return <b {...props}>{renderedKids}</b>
    case 'strong':
      return <strong {...props}>{renderedKids}</strong>
    case 'i':
      return <i {...props}>{renderedKids}</i>
    case 'em':
      return <em {...props}>{renderedKids}</em>
    case 'sub':
      return <sub {...props}>{renderedKids}</sub>
    case 'sup':
      return <sup {...props}>{renderedKids}</sup>
    case 'details':
      return <details {...props}>{renderedKids}</details>
    case 'summary':
      return <summary {...props}>{renderedKids}</summary>
    case 'code':
      return <code {...props}>{renderedKids}</code>
    case 'kbd':
      return <kbd {...props}>{renderedKids}</kbd>
    default:
      return <Fragment key={key}>{renderedKids}</Fragment>
  }
}

function inline(
  s: string,
  hl?: HighlightFn,
  hlQuery?: string,
  htmlOpts?: HtmlRenderOptions,
  inLink = false,
): ReactNode[] {
  const out: ReactNode[] = []
  const next: (RegExpExecArray | null | undefined)[] = spans.map(() => undefined) // undefined: not searched yet
  let pos = 0
  while (pos < s.length) {
    let best = -1
    for (let k = 0; k < spans.length; k++) {
      const ruleSpec = spans[k]
      // Skip link spans when already inside an HTML/Markdown link to avoid nested anchors.
      if (inLink && ruleSpec.isLink) continue
      // When allowHtml is enabled, let the HTML scanner handle <br> too.
      if (htmlOpts?.allowHtml && ruleSpec.isHtmlBr) continue
      if (ruleSpec.htmlOnly && !htmlOpts?.allowHtml) continue
      let m = next[k]
      if (m === undefined || (m && m.index < pos)) {
        const re = ruleSpec.re
        re.lastIndex = pos
        m = next[k] = re.exec(s)
      }
      if (m && (best < 0 || m.index < next[best]!.index)) best = k
    }
    let htmlAt = -1
    let htmlEnd = -1
    if (htmlOpts?.allowHtml) {
      let searchFrom = pos
      const limit = best >= 0 ? next[best]!.index : s.length
      while (searchFrom < limit) {
        const lt = s.indexOf('<', searchFrom)
        if (lt < 0 || lt >= limit) break
        const end = scanInlineHtmlSpan(s, lt)
        if (end > lt) {
          htmlAt = lt
          htmlEnd = end
          break
        }
        searchFrom = lt + 1
      }
    }
    if (htmlAt >= 0) {
      if (htmlAt > pos) {
        const slice = s.slice(pos, htmlAt)
        out.push(hl ? <Fragment key={out.length}>{hl(slice)}</Fragment> : slice)
      }
      const rendered = renderSanitizedHtml(s.slice(htmlAt, htmlEnd), htmlOpts!, hl, hlQuery, inLink)
      if (rendered.length > 0) {
        out.push(<Fragment key={out.length}>{rendered}</Fragment>)
      }
      pos = htmlEnd
      continue
    }
    if (best < 0) break
    const m = next[best]!
    if (m.index > pos) {
      const slice = s.slice(pos, m.index)
      out.push(hl ? <Fragment key={out.length}>{hl(slice)}</Fragment> : slice)
    }
    out.push(spans[best].make(m, out.length, hl, hlQuery, htmlOpts, inLink))
    pos = m.index + m[0].length
  }
  if (pos < s.length) {
    const tail = s.slice(pos)
    out.push(hl ? <Fragment key={out.length}>{hl(tail)}</Fragment> : tail)
  }
  return out
}

// Module-level shared ResizeObserver for all CodePre blocks: avoids allocating
// one ResizeObserver per code block and tearing it down on every streaming token.
let sharedCodePreRO: ResizeObserver | null = null
let sharedCodePreCount = 0
const codePreCallbacks = new WeakMap<Element, () => void>()

function observeCodePreResize(el: Element, cb: () => void): () => void {
  if (typeof ResizeObserver === 'undefined') return () => {}
  if (!sharedCodePreRO) {
    sharedCodePreRO = new ResizeObserver((entries) => {
      for (const entry of entries) {
        codePreCallbacks.get(entry.target)?.()
      }
    })
  }
  codePreCallbacks.set(el, cb)
  sharedCodePreRO.observe(el)
  sharedCodePreCount++
  return () => {
    codePreCallbacks.delete(el)
    sharedCodePreRO?.unobserve(el)
    sharedCodePreCount = Math.max(0, sharedCodePreCount - 1)
    if (sharedCodePreCount === 0 && sharedCodePreRO) {
      sharedCodePreRO.disconnect()
      sharedCodePreRO = null
    }
  }
}

// A code block's lines: where they run past its right edge, that edge
// fades, so a line cut there is seen to go on (it scrolls sideways), not
// taken for its end.
function CodePre({ text, lang, closed = true }: { text: string; lang?: string; closed?: boolean }) {
  const ref = useRef<HTMLPreElement>(null)
  const [more, setMore] = useState(false)
  const rafRef = useRef<number | null>(null)
  const hl = useContext(HighlightOf)
  const highlighted = hl ? hl(text) : text
  const useHl = hl !== undefined && highlighted !== text

  const scheduleLookRef = useRef<(() => void) | null>(null)
  if (scheduleLookRef.current === null) {
    scheduleLookRef.current = () => {
      if (rafRef.current !== null) return
      const run = () => {
        rafRef.current = null
        const el = ref.current
        if (!el) return
        const next = el.scrollWidth - el.scrollLeft - el.clientWidth > 1
        setMore((prev) => (prev === next ? prev : next))
      }
      if (typeof requestAnimationFrame === 'function') {
        rafRef.current = requestAnimationFrame(run)
      } else {
        run()
      }
    }
  }

  useEffect(() => {
    const el = ref.current
    if (!el) return
    const look = scheduleLookRef.current!
    look()
    el.addEventListener('scroll', look, { passive: true })
    const unobserve = observeCodePreResize(el, look)
    return () => {
      el.removeEventListener('scroll', look)
      unobserve()
      if (rafRef.current !== null) {
        if (typeof cancelAnimationFrame === 'function') cancelAnimationFrame(rafRef.current)
        rafRef.current = null
      }
    }
  }, [])

  useEffect(() => {
    if (!ref.current) return
    scheduleLookRef.current!()
  }, [text])

  return (
    <pre ref={ref} className={more ? 'is-more' : undefined}>
      {useHl ? <code>{highlighted}</code> : <Code text={text} lang={lang} closed={closed} />}
    </pre>
  )
}
