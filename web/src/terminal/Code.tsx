import { Fragment, memo, useEffect, useMemo, useState, type CSSProperties, type ReactNode, type RefObject } from 'react'
import type { Element, Root, RootContent } from 'hast'
import type { FlatToken } from './highlight'
import type { HighlightRes } from './highlight.worker'
import type { LineSpan } from './paths'

// Code coloured by its language, in the terminal's colours (see
// terminal.css, --term-syn-*): shown as text at once, coloured once the
// grammars have come (their own chunk, fetched with the first code shown).
// A language none of them knows stays text.
//
// Conversation code blocks keep the 20 KB ceiling; file previews pass a larger
// ceiling (300 KB) and offload highlighting above 40 KB to a same-origin Web
// Worker, then hydrate chunks progressively across frames so the main thread
// stays responsive.

export const DEFAULT_HIGHLIGHT_MAX = 20_000
export const PREVIEW_HIGHLIGHT_MAX = 300_000
export const WORKER_HIGHLIGHT_FROM = 40_000
const PREVIEW_CHUNK_LINES = 160

type HighlightMod = {
  tokens: (code: string, lang: string, maxChars?: number) => Root | null
  tokensByLine: (code: string, lang: string, maxChars?: number) => FlatToken[][] | null
}
let loading: Promise<void> | null = null
let readyMod: HighlightMod | null = null
// Every code shown waits for the same load; one that failed is tried
// again by the next code shown, and its success colours all of them.
const waiting = new Set<() => void>()
const load = () =>
  (loading ??= import('./highlight').then(
    (m) => {
      readyMod = { tokens: m.tokens, tokensByLine: m.tokensByLine }
      for (const w of waiting) w()
      waiting.clear()
    },
    () => {
      loading = null // (shown as text meanwhile)
    },
  ))

// (The same code is coloured once: a poll draws its turn again.)
const done = new Map<string, ReactNode>()
const KEEP = 300

// Line-token cache for file previews (reopening or toggling wrap is instant).
const doneLines = new Map<string, FlatToken[][] | null>()
const KEEP_LINES = 12

// Lazy same-origin module Web Worker for large file highlighting (CSP: worker-src 'self').
let hlWorker: Worker | null = null
let hlWorkerFailed = false
let hlNextId = 1
const hlPending = new Map<number, (lines: FlatToken[][] | null) => void>()

function getWorker(): Worker | null {
  if (hlWorkerFailed || typeof Worker === 'undefined') return null
  if (hlWorker) return hlWorker
  try {
    const w = new Worker(new URL('./highlight.worker.ts', import.meta.url), { type: 'module' })
    w.onmessage = (ev: MessageEvent<HighlightRes>) => {
      const cb = hlPending.get(ev.data.id)
      if (!cb) return
      hlPending.delete(ev.data.id)
      cb(ev.data.lines)
    }
    w.onerror = () => {
      hlWorkerFailed = true
      hlWorker = null
      for (const cb of hlPending.values()) cb(null)
      hlPending.clear()
    }
    hlWorker = w
    return w
  } catch {
    hlWorkerFailed = true
    return null
  }
}

// (Another account signed in: none of the code it saw stays in memory.)
export function forgetColours() {
  done.clear()
  doneLines.clear()
}

function cacheLines(key: string, val: FlatToken[][] | null) {
  doneLines.set(key, val)
  if (doneLines.size > KEEP_LINES) doneLines.delete(doneLines.keys().next().value!)
}

function colour(code: string, lang: string, mod: HighlightMod, maxChars: number): ReactNode | null {
  const key = lang + '\u0000' + maxChars + '\u0000' + code
  const had = done.get(key)
  if (had !== undefined) return had
  const tree = mod.tokens(code, lang, maxChars)
  const out = tree ? tree.children.map(node) : null
  done.set(key, out)
  if (done.size > KEEP) done.delete(done.keys().next().value!)
  return out
}

function node(n: RootContent, i: number): ReactNode {
  if (n.type === 'text') return n.value
  if (n.type !== 'element') return null
  const cls = (n as Element).properties?.className
  return (
    <span key={i} className={Array.isArray(cls) ? cls.join(' ') : undefined}>
      {n.children.map(node)}
    </span>
  )
}

export function useColoured(code: string, lang: string | undefined, maxChars = DEFAULT_HIGHLIGHT_MAX): ReactNode | null {
  const [, setReady] = useState(!!readyMod)
  useEffect(() => {
    if (!lang || readyMod) return
    const onDone = () => setReady(true)
    waiting.add(onDone)
    void load()
    return () => {
      waiting.delete(onDone)
    }
  }, [lang])
  return lang && readyMod ? colour(code, lang, readyMod, maxChars) : null
}

// Highlight a file into per-line flat tokens; uses a Web Worker for large files
// (> WORKER_HIGHLIGHT_FROM) so lexing never blocks the main thread.
export function useColouredLines(code: string, lang: string | undefined, maxChars = PREVIEW_HIGHLIGHT_MAX): FlatToken[][] | null {
  const eligible = !!lang && code.length > 0 && code.length <= maxChars
  const key = eligible ? lang + '\u0000' + maxChars + '\u0000' + code : ''
  const cached = eligible ? doneLines.get(key) : undefined
  const [asyncRes, setAsyncRes] = useState<{ key: string; lines: FlatToken[][] | null } | null>(null)
  const [, setModReady] = useState(!!readyMod)

  useEffect(() => {
    if (!eligible || cached !== undefined) return
    let cancelled = false
    if (code.length > WORKER_HIGHLIGHT_FROM) {
      const w = getWorker()
      if (w) {
        const id = hlNextId++
        hlPending.set(id, (lines) => {
          cacheLines(key, lines)
          if (!cancelled) setAsyncRes({ key, lines })
        })
        w.postMessage({ id, code, lang, maxChars })
        return () => {
          cancelled = true
          hlPending.delete(id)
        }
      }
    }
    // Small file (or Worker unavailable): load main-thread highlight chunk.
    const finish = () => {
      if (cancelled || !readyMod) return
      const run = () => {
        if (cancelled || !readyMod) return
        const lines = readyMod.tokensByLine(code, lang!, maxChars)
        cacheLines(key, lines)
        setAsyncRes({ key, lines })
      }
      if (code.length > WORKER_HIGHLIGHT_FROM) {
        const timer = window.setTimeout(run, 0)
        return () => window.clearTimeout(timer)
      }
      run()
    }
    if (readyMod) {
      return finish()
    }
    const onReady = () => {
      setModReady(true)
      finish()
    }
    waiting.add(onReady)
    void load()
    return () => {
      cancelled = true
      waiting.delete(onReady)
    }
  }, [eligible, cached, key, code, lang, maxChars])

  if (!eligible) return null
  if (cached !== undefined) return cached
  return asyncRes && asyncRes.key === key ? asyncRes.lines : null
}

function renderFlatLine(tokens: FlatToken[]): ReactNode {
  if (tokens.length === 0) return ''
  return tokens.map((tok, i) =>
    typeof tok === 'string' ? tok : <span key={i} className={tok[0]}>{tok[1]}</span>,
  )
}

const PlainChunk = memo(function PlainChunk({
  rawLines,
  tokens,
}: {
  rawLines: string[]
  tokens: FlatToken[][] | null
}) {
  const style = { '--chunk-lines': rawLines.length } as CSSProperties
  if (!tokens) {
    return <div className="text-preview-chunk" style={style}>{rawLines.join('\n')}</div>
  }
  return (
    <div className="text-preview-chunk" style={style}>
      {tokens.map((line, i) => (
        <Fragment key={i}>
          {renderFlatLine(line)}
          {i < tokens.length - 1 ? '\n' : ''}
        </Fragment>
      ))}
    </div>
  )
})

const WrappedChunk = memo(function WrappedChunk({
  startLine,
  rawLines,
  tokens,
  showNums,
  marked,
  markRef,
}: {
  startLine: number
  rawLines: string[]
  tokens: FlatToken[][] | null
  showNums: boolean
  marked: LineSpan | null
  markRef: RefObject<HTMLDivElement | null>
}) {
  return (
    <div className="text-preview-wchunk" style={{ '--chunk-lines': rawLines.length } as CSSProperties}>
      {rawLines.map((raw, i) => {
        const lineNo = startLine + i
        const isMarked = !!marked && lineNo >= marked.from && lineNo <= marked.to
        const isFirstMarked = !!marked && lineNo === marked.from
        const tok = tokens?.[i]
        return (
          <div
            key={lineNo}
            ref={isFirstMarked ? markRef : undefined}
            className={'text-preview-wline' + (isMarked ? ' is-marked' : '') + (showNums ? '' : ' is-no-nums')}
          >
            {showNums && <span className="text-preview-wnum" aria-hidden="true">{lineNo}</span>}
            <span className="text-preview-wtext">{tok ? (tok.length > 0 ? renderFlatLine(tok) : '\n') : (raw || '\n')}</span>
          </div>
        )
      })}
    </div>
  )
})

// PreviewCodeBody renders a text/code file preview with optional line wrap and
// progressive chunked syntax highlighting so 300 KB files stay responsive.
export function PreviewCodeBody({
  text,
  lang,
  wrap,
  showNums,
  marked,
  markRef,
}: {
  text: string
  lang?: string
  wrap: boolean
  showNums: boolean
  marked: LineSpan | null
  markRef: RefObject<HTMLDivElement | null>
}) {
  const coloured = useColouredLines(text, lang, PREVIEW_HIGHLIGHT_MAX)
  const rawLines = useMemo(() => {
    const parts = text.split('\n')
    if (text.endsWith('\n')) parts.pop()
    return parts
  }, [text])
  const endsWithNl = text.endsWith('\n')
  void endsWithNl
  const totalChunks = Math.max(1, Math.ceil(rawLines.length / PREVIEW_CHUNK_LINES))
  const markChunk = marked ? Math.floor((marked.from - 1) / PREVIEW_CHUNK_LINES) : 0

  // Hydrate highlighted spans chunk-by-chunk across animation frames so mounting
  // tens of thousands of <span> nodes for a 300 KB file never blocks the main thread.
  const [hydrated, setHydrated] = useState<{ src: FlatToken[][] | null; count: number }>({ src: null, count: 0 })
  const paintedCount = hydrated.src === coloured ? hydrated.count : 0

  useEffect(() => {
    if (!coloured) return
    // Small files hydrate immediately; large files hydrate in small batches per frame.
    if (totalChunks <= 2) {
      setHydrated({ src: coloured, count: totalChunks })
      return
    }
    let raf = 0
    let count = 2
    setHydrated({ src: coloured, count })
    const step = () => {
      count = Math.min(totalChunks, count + 2)
      setHydrated({ src: coloured, count })
      if (count < totalChunks) raf = requestAnimationFrame(step)
    }
    raf = requestAnimationFrame(step)
    return () => cancelAnimationFrame(raf)
  }, [coloured, totalChunks])

  const chunks = useMemo(() => {
    const out: { idx: number; start: number; lines: string[] }[] = []
    for (let c = 0; c < totalChunks; c++) {
      const start = c * PREVIEW_CHUNK_LINES
      const slice = rawLines.slice(start, start + PREVIEW_CHUNK_LINES)
      out.push({ idx: c, start, lines: slice })
    }
    return out
  }, [rawLines, totalChunks])

  const colouredChunks = useMemo(
    () => (coloured ? chunks.map((c) => coloured.slice(c.start, c.start + c.lines.length)) : null),
    [coloured, chunks],
  )

  if (wrap) {
    return (
      <>
        {chunks.map((c) => {
          const useCol = !!colouredChunks && (c.idx < paintedCount || c.idx === markChunk)
          return (
            <WrappedChunk
              key={c.idx}
              startLine={c.start + 1}
              rawLines={c.lines}
              tokens={useCol ? colouredChunks[c.idx] : null}
              showNums={showNums}
              marked={marked}
              markRef={markRef}
            />
          )
        })}
      </>
    )
  }

  return (
    <pre className="text-preview-text">
      <code>
        {chunks.map((c) => {
          const useCol = !!colouredChunks && (c.idx < paintedCount || c.idx === markChunk)
          return (
            <PlainChunk
              key={c.idx}
              rawLines={c.lines}
              tokens={useCol ? colouredChunks[c.idx] : null}
            />
          )
        })}
      </code>
    </pre>
  )
}

// <code> of a code block, a command.
export function Code({ text, lang, className, maxChars }: { text: string; lang?: string; className?: string; maxChars?: number }) {
  const c = useColoured(text, lang, maxChars)
  return <code className={className}>{c ?? text}</code>
}
