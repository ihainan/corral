import { Fragment, memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from 'react'
import type { Element, Root, RootContent } from 'hast'
import type { PackedHighlights } from './highlight'
import type { HighlightReq, HighlightRes } from './highlight.worker'
import type { LineSpan } from './paths'

// Code coloured by its language, in the terminal's colours (see
// terminal.css, --term-syn-*): shown as text at once, coloured once the
// grammars have come (their own chunk, fetched with the first code shown).
// A language none of them knows stays text.
//
// Conversation code blocks keep the 20 KB ceiling; file previews pass a larger
// ceiling (300 KB) and offload highlighting above 40 KB to a same-origin Web
// Worker with timeout/cancel/terminate recovery and exponential backoff on
// load errors. Large files are windowed vertically (both wrapped and unwrapped)
// and horizontally (ultra-long single lines) so neither high line counts nor
// minified single-line files ever block the main thread.

export const DEFAULT_HIGHLIGHT_MAX = 20_000
export const PREVIEW_HIGHLIGHT_MAX = 300_000
export const WORKER_HIGHLIGHT_FROM = 40_000
export const WORKER_TIMEOUT_MS = 5_000
export const WORKER_BACKOFF_BASE_MS = 1_500
export const WORKER_BACKOFF_MAX_MS = 30_000
export const CHAT_STREAM_HIGHLIGHT_MAX = 4_000
export const CHAT_STREAM_THROTTLE_MS = 180
export const CHAT_WORKER_HIGHLIGHT_FROM = 8_000

const PLAIN_CHUNK_LINES = 120
const WRAP_BLOCK_LINES = 80
const WRAP_BLOCK_CHARS = 4_000
const WRAP_LONG_SEG_CHARS = 2_000
const UNWRAPPED_HORIZ_FROM = 4_000
const UNWRAPPED_HORIZ_PAD_CHARS = 400
const UNWRAPPED_HORIZ_STEP_PX = 640
const EST_CHAR_PX = 8
const DEFAULT_LINE_H = 18

type HighlightMod = {
  tokens: (code: string, lang: string, maxChars?: number) => Root | null
  packTokens: (code: string, lang: string, maxChars?: number) => PackedHighlights | null
}
let loading: Promise<void> | null = null
let readyMod: HighlightMod | null = null
// Every code shown waits for the same load; one that failed is tried
// again by the next code shown, and its success colours all of them.
const waiting = new Set<() => void>()
const load = () =>
  (loading ??= import('./highlight').then(
    (m) => {
      readyMod = { tokens: m.tokens, packTokens: m.packTokens }
      for (const w of waiting) w()
      waiting.clear()
    },
    () => {
      loading = null // (shown as text meanwhile)
    },
  ))

// (The same code is coloured once: a poll draws its turn again. True LRU.)
const done = new Map<string, ReactNode>()
const KEEP = 300

function getCachedColour(key: string): ReactNode | undefined {
  if (!done.has(key)) return undefined
  const val = done.get(key)
  done.delete(key)
  done.set(key, val)
  return val
}

function setCachedColour(key: string, val: ReactNode): void {
  done.delete(key)
  done.set(key, val)
  if (done.size > KEEP) done.delete(done.keys().next().value!)
}

export function getColourCacheInfo(): { size: number; max: number } {
  return { size: done.size, max: KEEP }
}

export function hasCachedColour(code: string, lang: string, maxChars = DEFAULT_HIGHLIGHT_MAX): boolean {
  return done.has(lang + '\u0000' + maxChars + '\u0000' + code)
}

// Successful packed-highlight cache for file previews (only successes are cached;
// worker errors, timeouts, and cancellations are NEVER cached).
const donePacked = new Map<string, PackedHighlights>()
const KEEP_PACKED = 12

function cachePacked(key: string, val: PackedHighlights) {
  donePacked.delete(key)
  donePacked.set(key, val)
  if (donePacked.size > KEEP_PACKED) donePacked.delete(donePacked.keys().next().value!)
}

export interface WorkerLike {
  onmessage: ((ev: MessageEvent<HighlightRes>) => void) | null
  onerror: ((ev: Event) => void) | null
  postMessage: (msg: HighlightReq) => void
  terminate: () => void
}

type WorkerJob = {
  id: number
  key: string
  code: string
  lang: string
  maxChars: number
  onDone: (res: { ok: boolean; packed: PackedHighlights | null }) => void
}

// Exported for unit tests: manages one reusable same-origin Web Worker with
// per-job timeout, cancel+terminate on file switch, exponential backoff on
// transient load errors, and no caching of failures.
export function createHighlightScheduler(opts?: {
  createWorker?: () => WorkerLike | null
  timeoutMs?: number
  backoffBaseMs?: number
  backoffMaxMs?: number
  now?: () => number
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimer?: (t: ReturnType<typeof setTimeout>) => void
  cache?: Map<string, PackedHighlights>
}) {
  const createWorker =
    opts?.createWorker ??
    (() => {
      if (typeof Worker === 'undefined') return null
      return new Worker(new URL('./highlight.worker.ts', import.meta.url), { type: 'module' }) as unknown as WorkerLike
    })
  const timeoutMs = opts?.timeoutMs ?? WORKER_TIMEOUT_MS
  const backoffBaseMs = opts?.backoffBaseMs ?? WORKER_BACKOFF_BASE_MS
  const backoffMaxMs = opts?.backoffMaxMs ?? WORKER_BACKOFF_MAX_MS
  const now = opts?.now ?? (() => Date.now())
  const setTimer = opts?.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = opts?.clearTimer ?? ((t) => clearTimeout(t))
  const cache = opts?.cache ?? donePacked

  let worker: WorkerLike | null = null
  let nextId = 1
  let active: (WorkerJob & { timer: ReturnType<typeof setTimeout> }) | null = null
  const queue: WorkerJob[] = []
  let failCount = 0
  let backoffUntil = 0

  const putCache = (key: string, packed: PackedHighlights) => {
    cache.delete(key)
    cache.set(key, packed)
    if (cache.size > KEEP_PACKED) cache.delete(cache.keys().next().value!)
  }

  const dropWorker = () => {
    if (!worker) return
    const w = worker
    worker = null
    w.onmessage = null
    w.onerror = null
    try {
      w.terminate()
    } catch {
      // ignore
    }
  }

  const recordWorkerFailure = () => {
    failCount++
    const delay = Math.min(backoffMaxMs, backoffBaseMs * 2 ** (failCount - 1))
    backoffUntil = now() + delay
    dropWorker()
    if (active) {
      const a = active
      active = null
      clearTimer(a.timer)
      a.onDone({ ok: false, packed: null })
    }
    while (queue.length > 0) {
      queue.shift()!.onDone({ ok: false, packed: null })
    }
  }

  const ensureWorker = (): WorkerLike | null => {
    if (worker) return worker
    if (now() < backoffUntil) return null
    try {
      const w = createWorker()
      if (!w) return null
      w.onmessage = (ev: MessageEvent<HighlightRes>) => {
        if (!active || ev.data.id !== active.id) return
        const job = active
        active = null
        clearTimer(job.timer)
        // A valid reply proves the Worker is healthy; clear any prior backoff.
        failCount = 0
        backoffUntil = 0
        if (ev.data.ok && ev.data.packed) {
          putCache(job.key, ev.data.packed)
          job.onDone({ ok: true, packed: ev.data.packed })
        } else {
          // Do NOT cache failures or unsupported languages.
          job.onDone({ ok: false, packed: null })
        }
        pump()
      }
      w.onerror = () => {
        if (worker !== w) return
        recordWorkerFailure()
      }
      worker = w
      return w
    } catch {
      recordWorkerFailure()
      return null
    }
  }

  const pump = () => {
    if (active || queue.length === 0) return
    if (now() < backoffUntil) {
      while (queue.length > 0) queue.shift()!.onDone({ ok: false, packed: null })
      return
    }
    const w = ensureWorker()
    if (!w) {
      while (queue.length > 0) queue.shift()!.onDone({ ok: false, packed: null })
      return
    }
    const job = queue.shift()!
    const timer = setTimer(() => {
      if (!active || active.id !== job.id) return
      active = null
      // Terminate stuck Worker and allow immediate recreation for subsequent files.
      dropWorker()
      job.onDone({ ok: false, packed: null })
      pump()
    }, timeoutMs)
    active = { ...job, timer }
    try {
      w.postMessage({ id: job.id, code: job.code, lang: job.lang, maxChars: job.maxChars })
    } catch {
      recordWorkerFailure()
    }
  }

  return {
    enqueue(key: string, code: string, lang: string, maxChars: number, onDone: WorkerJob['onDone']): () => void {
      const cached = cache.get(key)
      if (cached) {
        onDone({ ok: true, packed: cached })
        return () => {}
      }
      if (now() < backoffUntil) {
        onDone({ ok: false, packed: null })
        return () => {}
      }
      const id = nextId++
      queue.push({ id, key, code, lang, maxChars, onDone })
      pump()
      return () => {
        if (active && active.id === id) {
          clearTimer(active.timer)
          active = null
          // File switched/closed while Worker was busy: terminate so a slow
          // highlight cannot stall subsequent files (does not trigger backoff).
          dropWorker()
          pump()
          return
        }
        const qi = queue.findIndex((j) => j.id === id)
        if (qi >= 0) queue.splice(qi, 1)
      }
    },
    reset() {
      if (active) {
        clearTimer(active.timer)
        active = null
      }
      queue.length = 0
      failCount = 0
      backoffUntil = 0
      dropWorker()
    },
    getState() {
      return { failCount, backoffUntil, hasWorker: !!worker, hasActive: !!active, queued: queue.length }
    },
  }
}

const scheduler = createHighlightScheduler()

export type ChatHighlightResult =
  | { ok: true; packed: PackedHighlights | null }
  | { ok: false; reason: 'timeout' | 'error' | 'unavailable' }

type ChatWorkerJob = {
  id: number
  code: string
  lang: string
  maxChars: number
  cancelled: boolean
  onDone: (res: ChatHighlightResult) => void
}

// Independent shared Web Worker queue for closed chat code blocks (> 8 KB).
// Unlike PreviewCodeBody's createHighlightScheduler, cancelling one message's
// code block NEVER terminates the shared Worker (other messages may be queued);
// the Worker is only recreated if a single job exceeds timeoutMs (5s) or errors.
export function createChatHighlightQueue(opts?: {
  createWorker?: () => WorkerLike | null
  timeoutMs?: number
  backoffBaseMs?: number
  backoffMaxMs?: number
  now?: () => number
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>
  clearTimer?: (t: ReturnType<typeof setTimeout>) => void
}) {
  const createWorker =
    opts?.createWorker ??
    (() => {
      if (typeof Worker === 'undefined') return null
      return new Worker(new URL('./highlight.worker.ts', import.meta.url), { type: 'module' }) as unknown as WorkerLike
    })
  const timeoutMs = opts?.timeoutMs ?? WORKER_TIMEOUT_MS
  const backoffBaseMs = opts?.backoffBaseMs ?? WORKER_BACKOFF_BASE_MS
  const backoffMaxMs = opts?.backoffMaxMs ?? WORKER_BACKOFF_MAX_MS
  const now = opts?.now ?? (() => Date.now())
  const setTimer = opts?.setTimer ?? ((fn, ms) => setTimeout(fn, ms))
  const clearTimer = opts?.clearTimer ?? ((t) => clearTimeout(t))

  let worker: WorkerLike | null = null
  let nextId = 1
  let active: { job: ChatWorkerJob; timer: ReturnType<typeof setTimeout> } | null = null
  const queue: ChatWorkerJob[] = []
  let failCount = 0
  let backoffUntil = 0

  const dropWorker = () => {
    if (!worker) return
    const w = worker
    worker = null
    w.onmessage = null
    w.onerror = null
    try {
      w.terminate()
    } catch {
      // ignore
    }
  }

  const failAll = (reason: 'error' | 'unavailable') => {
    if (active) {
      const a = active
      active = null
      clearTimer(a.timer)
      if (!a.job.cancelled) a.job.onDone({ ok: false, reason })
    }
    while (queue.length > 0) {
      const j = queue.shift()!
      if (!j.cancelled) j.onDone({ ok: false, reason })
    }
  }

  const recordWorkerFailure = () => {
    failCount++
    const delay = Math.min(backoffMaxMs, backoffBaseMs * 2 ** (failCount - 1))
    backoffUntil = now() + delay
    dropWorker()
    failAll('error')
  }

  const ensureWorker = (): { worker: WorkerLike | null; reason?: 'error' | 'unavailable' } => {
    if (worker) return { worker }
    if (now() < backoffUntil) return { worker: null, reason: 'error' }
    try {
      const w = createWorker()
      if (!w) return { worker: null, reason: 'unavailable' }
      w.onmessage = (ev: MessageEvent<HighlightRes>) => {
        if (!active || ev.data.id !== active.job.id) return
        const { job, timer } = active
        active = null
        clearTimer(timer)
        failCount = 0
        backoffUntil = 0
        if (!job.cancelled) {
          if (ev.data.ok) job.onDone({ ok: true, packed: ev.data.packed })
          else job.onDone({ ok: false, reason: 'error' })
        }
        pump()
      }
      w.onerror = () => {
        if (worker !== w) return
        recordWorkerFailure()
      }
      worker = w
      return { worker: w }
    } catch {
      recordWorkerFailure()
      return { worker: null, reason: 'error' }
    }
  }

  const pump = () => {
    while (!active && queue.length > 0) {
      if (queue[0].cancelled) {
        queue.shift()
        continue
      }
      const ensured = ensureWorker()
      if (!ensured.worker) {
        failAll(ensured.reason ?? 'unavailable')
        return
      }
      const job = queue.shift()!
      const timer = setTimer(() => {
        if (!active || active.job.id !== job.id) return
        active = null
        dropWorker()
        if (!job.cancelled) job.onDone({ ok: false, reason: 'timeout' })
        pump()
      }, timeoutMs)
      active = { job, timer }
      try {
        ensured.worker.postMessage({ id: job.id, code: job.code, lang: job.lang, maxChars: job.maxChars })
      } catch {
        recordWorkerFailure()
      }
      return
    }
  }

  return {
    enqueue(code: string, lang: string, maxChars: number, onDone: (res: ChatHighlightResult) => void): () => void {
      const id = nextId++
      const job: ChatWorkerJob = { id, code, lang, maxChars, cancelled: false, onDone }
      queue.push(job)
      pump()
      return () => {
        job.cancelled = true
        const qi = queue.indexOf(job)
        if (qi >= 0) queue.splice(qi, 1)
      }
    },
    reset() {
      if (active) {
        clearTimer(active.timer)
        active = null
      }
      queue.length = 0
      failCount = 0
      backoffUntil = 0
      dropWorker()
    },
    getState() {
      return { failCount, backoffUntil, hasWorker: !!worker, hasActive: !!active, queued: queue.length }
    },
  }
}

const defaultChatQueue = createChatHighlightQueue()
let activeChatQueue = defaultChatQueue

export function __setChatHighlightQueueForTest(q: ReturnType<typeof createChatHighlightQueue> | null): void {
  activeChatQueue = q ?? defaultChatQueue
}

export function __setHighlightModForTest(mod: HighlightMod | null): void {
  readyMod = mod
  loading = mod ? Promise.resolve() : null
}

// Convert Worker PackedHighlights into flat ReactNode spans for chat <Code>.
export function renderPackedToNodes(code: string, packed: PackedHighlights): ReactNode {
  const toks = packed.tokens
  const classes = packed.classes
  const totalToks = toks.length / 3
  if (totalToks === 0) return code
  const out: ReactNode[] = []
  let cursor = 0
  for (let i = 0; i < totalToks; i++) {
    const s = toks[i * 3]
    const e = toks[i * 3 + 1]
    const clsId = toks[i * 3 + 2]
    if (s > cursor) out.push(code.slice(cursor, s))
    if (e > s) {
      out.push(
        <span key={i} className={classes[clsId]}>
          {code.slice(s, e)}
        </span>,
      )
      cursor = e
    }
  }
  if (cursor < code.length) out.push(code.slice(cursor))
  return out
}

function scheduleIdle(fn: () => void): () => void {
  const g = globalThis as unknown as {
    requestIdleCallback?: (cb: () => void, opts?: { timeout?: number }) => number
    cancelIdleCallback?: (id: number) => void
  }
  if (typeof g.requestIdleCallback === 'function') {
    const id = g.requestIdleCallback(fn, { timeout: 200 })
    return () => g.cancelIdleCallback?.(id)
  }
  const id = setTimeout(fn, 0)
  return () => clearTimeout(id)
}

// (Another account signed in: none of the code it saw stays in memory.)
export function forgetColours() {
  done.clear()
  donePacked.clear()
  scheduler.reset()
  activeChatQueue.reset()
}

function colour(code: string, lang: string, mod: HighlightMod, maxChars: number, writeCache = true): ReactNode | null {
  const key = lang + '\u0000' + maxChars + '\u0000' + code
  const had = writeCache ? getCachedColour(key) : done.get(key)
  if (had !== undefined) return had
  const tree = mod.tokens(code, lang, maxChars)
  const out = tree ? tree.children.map(node) : null
  if (writeCache) setCachedColour(key, out)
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

export function useColoured(
  code: string,
  lang: string | undefined,
  maxChars = DEFAULT_HIGHLIGHT_MAX,
  closed = true,
): ReactNode | null {
  const eligible = !!lang && code.length > 0 && code.length <= maxChars
  const key = eligible ? lang + '\u0000' + maxChars + '\u0000' + code : ''
  const cached = eligible && closed ? getCachedColour(key) : undefined

  const useWorkerPath = eligible && closed && code.length > CHAT_WORKER_HIGHLIGHT_FROM && cached === undefined
  const useStreamThrottlePath = eligible && !closed && code.length <= CHAT_STREAM_HIGHLIGHT_MAX
  const useSyncClosedPath = eligible && closed && code.length <= CHAT_WORKER_HIGHLIGHT_FROM && cached === undefined

  const [, setModReady] = useState(!!readyMod)
  const [asyncRes, setAsyncRes] = useState<{ key: string; nodes: ReactNode | null } | null>(null)
  const [streamSnap, setStreamSnap] = useState<{ lang: string; maxChars: number; code: string; nodes: ReactNode | null } | null>(null)

  const streamLatestRef = useRef<{ code: string; lang: string; maxChars: number } | null>(null)
  const streamLastAtRef = useRef(0)
  const streamTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  useEffect(() => {
    if ((!useSyncClosedPath && !useStreamThrottlePath) || readyMod) return
    const onDone = () => setModReady(true)
    waiting.add(onDone)
    void load()
    return () => {
      waiting.delete(onDone)
    }
  }, [useSyncClosedPath, useStreamThrottlePath])

  useEffect(() => {
    if (!useStreamThrottlePath || !lang) {
      streamLatestRef.current = null
      if (streamTimerRef.current !== null) {
        clearTimeout(streamTimerRef.current)
        streamTimerRef.current = null
      }
      return
    }
    streamLatestRef.current = { code, lang, maxChars }
    if (!readyMod) return
    const runHighlight = () => {
      streamTimerRef.current = null
      const latest = streamLatestRef.current
      if (!latest || !readyMod) return
      streamLastAtRef.current = Date.now()
      // Unclosed streaming code MUST NOT write to the global `done` LRU cache.
      const nodes = colour(latest.code, latest.lang, readyMod, latest.maxChars, false)
      setStreamSnap({ lang: latest.lang, maxChars: latest.maxChars, code: latest.code, nodes })
    }
    if (streamTimerRef.current !== null) return
    const elapsed = Date.now() - streamLastAtRef.current
    if (elapsed >= CHAT_STREAM_THROTTLE_MS) {
      runHighlight()
    } else {
      streamTimerRef.current = setTimeout(runHighlight, CHAT_STREAM_THROTTLE_MS - elapsed)
    }
  }, [useStreamThrottlePath, code, lang, maxChars, !!readyMod])

  useEffect(() => {
    return () => {
      if (streamTimerRef.current !== null) {
        clearTimeout(streamTimerRef.current)
        streamTimerRef.current = null
      }
    }
  }, [])

  useEffect(() => {
    if (!useWorkerPath || !lang) return
    let cancelled = false
    let cancelFallback: (() => void) | null = null
    let onWaitReady: (() => void) | null = null

    const runFallback = () => {
      if (cancelled) return
      const finish = () => {
        if (cancelled || !readyMod) return
        const nodes = colour(code, lang, readyMod, maxChars, true)
        setAsyncRes({ key, nodes })
      }
      if (readyMod) {
        cancelFallback = scheduleIdle(finish)
      } else {
        onWaitReady = () => {
          onWaitReady = null
          setModReady(true)
          if (!cancelled) cancelFallback = scheduleIdle(finish)
        }
        waiting.add(onWaitReady)
        void load()
      }
    }

    const cancelJob = activeChatQueue.enqueue(code, lang, maxChars, (res) => {
      if (cancelled) return
      if (res.ok) {
        const nodes = res.packed ? renderPackedToNodes(code, res.packed) : null
        setCachedColour(key, nodes)
        setAsyncRes({ key, nodes })
        return
      }
      if (res.reason === 'unavailable' || res.reason === 'error') {
        runFallback()
      }
    })

    return () => {
      cancelled = true
      cancelJob()
      cancelFallback?.()
      if (onWaitReady) waiting.delete(onWaitReady)
    }
  }, [useWorkerPath, key, code, lang, maxChars])

  if (!eligible) return null
  if (!closed) {
    if (code.length > CHAT_STREAM_HIGHLIGHT_MAX) return null
    if (streamSnap && streamSnap.lang === lang && streamSnap.maxChars === maxChars && streamSnap.nodes !== null) {
      if (code === streamSnap.code) return streamSnap.nodes
      if (code.startsWith(streamSnap.code)) {
        return (
          <>
            {streamSnap.nodes}
            {code.slice(streamSnap.code.length)}
          </>
        )
      }
    }
    return null
  }
  if (cached !== undefined) return cached
  if (code.length > CHAT_WORKER_HIGHLIGHT_FROM) {
    return asyncRes && asyncRes.key === key ? asyncRes.nodes : null
  }
  return readyMod ? colour(code, lang!, readyMod, maxChars, true) : null
}

export type HighlightState = 'plain' | 'pending' | 'ready' | 'failed'

// Highlight a file into compact PackedHighlights. Large files (> WORKER_HIGHLIGHT_FROM)
// run exclusively in the Web Worker (staying plain text if the Worker fails or times out,
// never blocking the main thread and never caching failures).
function useColouredPackedState(
  code: string,
  lang: string | undefined,
  maxChars = PREVIEW_HIGHLIGHT_MAX,
): { packed: PackedHighlights | null; state: HighlightState } {
  const eligible = !!lang && code.length > 0 && code.length <= maxChars
  const key = eligible ? lang + '\u0000' + maxChars + '\u0000' + code : ''
  const cached = eligible ? donePacked.get(key) : undefined
  const [asyncRes, setAsyncRes] = useState<{ key: string; packed: PackedHighlights | null; state: HighlightState } | null>(null)
  const [, setModReady] = useState(!!readyMod)

  useEffect(() => {
    if (!eligible || cached !== undefined) return
    let cancelled = false
    if (code.length > WORKER_HIGHLIGHT_FROM) {
      const cancelJob = scheduler.enqueue(key, code, lang!, maxChars, (res) => {
        if (cancelled) return
        if (res.ok && res.packed) setAsyncRes({ key, packed: res.packed, state: 'ready' })
        else setAsyncRes({ key, packed: null, state: res.ok ? 'plain' : 'failed' })
      })
      return () => {
        cancelled = true
        cancelJob()
      }
    }
    // Small file (<= 40 KB): load main-thread highlight chunk.
    const finish = () => {
      if (cancelled || !readyMod) return
      const packed = readyMod.packTokens(code, lang!, maxChars)
      if (packed) {
        cachePacked(key, packed)
        setAsyncRes({ key, packed, state: 'ready' })
      } else {
        setAsyncRes({ key, packed: null, state: 'plain' })
      }
    }
    if (readyMod) {
      finish()
      return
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

  if (!eligible) return { packed: null, state: 'plain' }
  if (cached !== undefined) return { packed: cached, state: 'ready' }
  if (asyncRes && asyncRes.key === key) return { packed: asyncRes.packed, state: asyncRes.state }
  return { packed: null, state: 'pending' }
}

export function useColouredPacked(code: string, lang: string | undefined, maxChars = PREVIEW_HIGHLIGHT_MAX): PackedHighlights | null {
  return useColouredPackedState(code, lang, maxChars).packed
}

// Fast O(N) newline index scan without allocating an array of 85,000 strings.
export function indexLines(text: string): { starts: Uint32Array; ends: Uint32Array; count: number } {
  if (!text) return { starts: new Uint32Array(0), ends: new Uint32Array(0), count: 0 }
  const starts: number[] = []
  const ends: number[] = []
  let pos = 0
  const len = text.length
  while (pos < len) {
    const nl = text.indexOf('\n', pos)
    if (nl < 0) {
      starts.push(pos)
      ends.push(len)
      break
    }
    starts.push(pos)
    ends.push(nl)
    pos = nl + 1
  }
  return { starts: Uint32Array.from(starts), ends: Uint32Array.from(ends), count: starts.length }
}

// Binary search & render highlighted spans for a character range [charFrom, charTo]
// within logical line `lineIdx`. Returns plain text if no packed highlights apply.
function renderPackedRange(
  text: string,
  packed: PackedHighlights | null,
  lineIdx: number,
  charFrom: number,
  charTo: number,
): ReactNode {
  if (charFrom >= charTo) return ''
  if (!packed || lineIdx + 1 >= packed.lineTokStart.length) return text.slice(charFrom, charTo)
  const tStart = packed.lineTokStart[lineIdx]
  const tEnd = packed.lineTokStart[lineIdx + 1]
  if (tStart >= tEnd) return text.slice(charFrom, charTo)

  const toks = packed.tokens
  const classes = packed.classes
  // Binary search first token whose endChar > charFrom.
  let lo = tStart
  let hi = tEnd
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (toks[mid * 3 + 1] <= charFrom) lo = mid + 1
    else hi = mid
  }

  const out: ReactNode[] = []
  let cursor = charFrom
  for (let i = lo; i < tEnd; i++) {
    const s = toks[i * 3]
    const e = toks[i * 3 + 1]
    if (s >= charTo) break
    const segS = s < charFrom ? charFrom : s
    const segE = e > charTo ? charTo : e
    if (segS > cursor) out.push(text.slice(cursor, segS))
    if (segE > segS) {
      out.push(
        <span key={i} className={classes[toks[i * 3 + 2]]}>
          {text.slice(segS, segE)}
        </span>,
      )
      cursor = segE
    }
  }
  if (cursor < charTo) out.push(text.slice(cursor, charTo))
  return out.length === 1 ? out[0] : out
}

type WrapBlock =
  | { kind: 'lines'; firstLine: number; lineCount: number; charCount: number }
  | { kind: 'seg'; lineIdx: number; charFrom: number; charTo: number; isFirst: boolean }

export function buildWrapBlocks(starts: Uint32Array, ends: Uint32Array, count: number): WrapBlock[] {
  const blocks: WrapBlock[] = []
  let i = 0
  while (i < count) {
    const lineLen = ends[i] - starts[i]
    if (lineLen > WRAP_LONG_SEG_CHARS) {
      let c = starts[i]
      const lineEnd = ends[i]
      let first = true
      while (c < lineEnd) {
        const next = Math.min(lineEnd, c + WRAP_LONG_SEG_CHARS)
        blocks.push({ kind: 'seg', lineIdx: i, charFrom: c, charTo: next, isFirst: first })
        c = next
        first = false
      }
      i++
      continue
    }
    const firstLine = i
    let chars = 0
    let lines = 0
    while (i < count && lines < WRAP_BLOCK_LINES) {
      const l = ends[i] - starts[i]
      if (l > WRAP_LONG_SEG_CHARS) break
      if (lines > 0 && chars + l > WRAP_BLOCK_CHARS) break
      chars += l + 1
      lines++
      i++
    }
    blocks.push({ kind: 'lines', firstLine, lineCount: lines, charCount: chars })
  }
  return blocks
}

function blockAtOffset(offsets: Float64Array, y: number): number {
  let lo = 0
  let hi = offsets.length - 2
  if (hi < 0 || y <= 0) return 0
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (offsets[mid + 1] <= y) lo = mid + 1
    else hi = mid
  }
  return lo
}

// Render line numbers for [startLine..endLine] (1-based inclusive), marking any
// overlap with `marked`.
function renderNumSlice(startLine: number, endLine: number, marked: LineSpan | null): ReactNode {
  if (startLine > endLine) return null
  const run = (a: number, b: number) => Array.from({ length: Math.max(0, b - a + 1) }, (_, i) => a + i).join('\n')
  if (!marked || marked.to < startLine || marked.from > endLine) return run(startLine, endLine)
  const mFrom = Math.max(startLine, marked.from)
  const mTo = Math.min(endLine, marked.to)
  return (
    <>
      {mFrom > startLine && run(startLine, mFrom - 1) + '\n'}
      <span className="is-marked">{run(mFrom, mTo)}</span>
      {mTo < endLine && run(mTo + 1, endLine)}
    </>
  )
}

const PlainChunk = memo(function PlainChunk({
  text,
  starts,
  ends,
  firstLine,
  lineCount,
  packed,
  horizFrom,
  horizTo,
}: {
  text: string
  starts: Uint32Array
  ends: Uint32Array
  firstLine: number
  lineCount: number
  packed: PackedHighlights | null
  horizFrom: number
  horizTo: number
}) {
  const style = { '--chunk-lines': lineCount } as CSSProperties
  let hasUltraLong = false
  for (let offset = 0; offset < lineCount; offset++) {
    const li = firstLine + offset
    if (ends[li] - starts[li] > UNWRAPPED_HORIZ_FROM) {
      hasUltraLong = true
      break
    }
  }
  if (!packed && !hasUltraLong) {
    const sliceStart = starts[firstLine]
    const sliceEnd = ends[firstLine + lineCount - 1]
    return <div className="text-preview-chunk" data-first-line={firstLine + 1} style={style}>{text.slice(sliceStart, sliceEnd)}</div>
  }
  const rows: ReactNode[] = []
  for (let offset = 0; offset < lineCount; offset++) {
    const li = firstLine + offset
    const ls = starts[li]
    const le = ends[li]
    const lineLen = le - ls
    let body: ReactNode
    if (lineLen > UNWRAPPED_HORIZ_FROM) {
      const cFrom = ls + Math.min(lineLen, horizFrom)
      const cTo = ls + Math.min(lineLen, horizTo)
      body = (
        <>
          {cFrom > ls && <span className="text-preview-hspacer" style={{ width: `${cFrom - ls}ch` }} aria-hidden="true" />}
          {packed ? renderPackedRange(text, packed, li, cFrom, cTo) : text.slice(cFrom, cTo)}
          {cTo < le && <span className="text-preview-hspacer" style={{ width: `${le - cTo}ch` }} aria-hidden="true" />}
        </>
      )
    } else {
      body = packed ? renderPackedRange(text, packed, li, ls, le) : text.slice(ls, le)
    }
    rows.push(
      <Fragment key={li}>
        {body}
        {offset < lineCount - 1 ? '\n' : ''}
      </Fragment>,
    )
  }
  return <div className="text-preview-chunk" data-first-line={firstLine + 1} style={style}>{rows}</div>
})

const WrappedBlockView = memo(function WrappedBlockView({
  idx,
  block,
  text,
  starts,
  ends,
  packed,
  highlightState,
  showNums,
  marked,
  markRef,
  onMeasure,
}: {
  idx: number
  block: WrapBlock
  text: string
  starts: Uint32Array
  ends: Uint32Array
  packed: PackedHighlights | null
  highlightState: HighlightState
  showNums: boolean
  marked: LineSpan | null
  markRef: RefObject<HTMLDivElement | null>
  onMeasure: (idx: number, height: number) => void
}) {
  const refCb = useCallback(
    (el: HTMLDivElement | null) => {
      if (el) onMeasure(idx, el.offsetHeight)
    },
    [idx, onMeasure],
  )
  if (block.kind === 'seg') {
    const lineNo = block.lineIdx + 1
    const isMarked = !!marked && lineNo >= marked.from && lineNo <= marked.to
    const isFirstMarked = !!marked && block.isFirst && lineNo === marked.from
    return (
      <div className="text-preview-wchunk" data-highlight-state={highlightState} ref={refCb}>
        <div
          ref={isFirstMarked ? markRef : undefined}
          data-line={lineNo}
          className={'text-preview-wline' + (isMarked ? ' is-marked' : '') + (showNums ? '' : ' is-no-nums')}
        >
          {showNums && <span className="text-preview-wnum" aria-hidden="true">{block.isFirst ? lineNo : ''}</span>}
          <span className="text-preview-wtext">
            {renderPackedRange(text, packed, block.lineIdx, block.charFrom, block.charTo)}
          </span>
        </div>
      </div>
    )
  }
  const rows: ReactNode[] = []
  for (let o = 0; o < block.lineCount; o++) {
    const li = block.firstLine + o
    const lineNo = li + 1
    const ls = starts[li]
    const le = ends[li]
    const isMarked = !!marked && lineNo >= marked.from && lineNo <= marked.to
    const isFirstMarked = !!marked && lineNo === marked.from
    rows.push(
      <div
        key={lineNo}
        ref={isFirstMarked ? markRef : undefined}
        data-line={lineNo}
        className={'text-preview-wline' + (isMarked ? ' is-marked' : '') + (showNums ? '' : ' is-no-nums')}
      >
        {showNums && <span className="text-preview-wnum" aria-hidden="true">{lineNo}</span>}
        <span className="text-preview-wtext">{le > ls ? renderPackedRange(text, packed, li, ls, le) : '\n'}</span>
      </div>,
    )
  }
  return <div className="text-preview-wchunk" data-highlight-state={highlightState} ref={refCb}>{rows}</div>
})

// PreviewCodeBody renders a text/code file preview with virtualized chunking
// (both wrapped and unwrapped), horizontal token windowing for ultra-long single
// lines, and Web Worker syntax highlighting.
export function PreviewCodeBody({
  text,
  lang,
  wrap,
  showNums,
  marked,
  markRef,
  scrollRef,
  scrollToEnd = false,
}: {
  text: string
  lang?: string
  wrap: boolean
  showNums: boolean
  marked: LineSpan | null
  markRef: RefObject<HTMLDivElement | null>
  scrollRef: RefObject<HTMLDivElement | null>
  scrollToEnd?: boolean
}) {
  const { packed, state: highlightState } = useColouredPackedState(text, lang, PREVIEW_HIGHLIGHT_MAX)
  const { starts, ends, count: lineCount } = useMemo(() => indexLines(text), [text])
  const wrapBlocks = useMemo(() => (wrap ? buildWrapBlocks(starts, ends, lineCount) : []), [wrap, starts, ends, lineCount])
  const plainChunkCount = Math.max(1, Math.ceil(lineCount / PLAIN_CHUNK_LINES))

  // Track scroll container metrics & actual CSS line height in one state object
  // so initial mount never cascades multiple synchronous useLayoutEffect renders.
  const [vp, setVp] = useState<{ top: number; leftStep: number; h: number; w: number; lineH: number }>({
    top: 0,
    leftStep: 0,
    h: 700,
    w: 390,
    lineH: DEFAULT_LINE_H,
  })
  const lineH = vp.lineH

  useLayoutEffect(() => {
    const box = scrollRef.current
    if (!box) return
    const sync = () => {
      const top = box.scrollTop
      const leftStep = Math.floor(box.scrollLeft / UNWRAPPED_HORIZ_STEP_PX)
      const h = box.clientHeight || 700
      const w = box.clientWidth || 390
      let nextLineH = DEFAULT_LINE_H
      const el = box.querySelector<HTMLElement>('.text-preview-code')
      if (el && typeof getComputedStyle === 'function') {
        const lh = parseFloat(getComputedStyle(el).lineHeight)
        if (Number.isFinite(lh) && lh > 8) nextLineH = lh
      }
      setVp((prev) =>
        prev.top === top && prev.leftStep === leftStep && prev.h === h && prev.w === w && Math.abs(prev.lineH - nextLineH) <= 0.25
          ? prev
          : { top, leftStep, h, w, lineH: Math.abs(prev.lineH - nextLineH) <= 0.25 ? prev.lineH : nextLineH },
      )
    }
    sync()
    box.addEventListener('scroll', sync, { passive: true })
    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(sync)
      ro.observe(box)
    }
    return () => {
      box.removeEventListener('scroll', sync)
      ro?.disconnect()
    }
  }, [scrollRef, text, wrap])

  // Measured block heights for variable-height wrapped virtualisation.
  const blockHeightsRef = useRef<{ key: string; heights: Float64Array }>({ key: '', heights: new Float64Array(0) })
  const [measureVer, setMeasureVer] = useState(0)
  const wrapKey = wrap ? `${text.length}\0${wrapBlocks.length}\0${Math.round(vp.w / 40)}\0${lineH}` : ''

  const heights = useMemo(() => {
    if (!wrap) return new Float64Array(0)
    if (blockHeightsRef.current.key === wrapKey && blockHeightsRef.current.heights.length === wrapBlocks.length) {
      return blockHeightsRef.current.heights
    }
    const charsPerRow = Math.max(20, Math.floor(Math.max(120, vp.w - (showNums ? 76 : 32)) / EST_CHAR_PX))
    const arr = new Float64Array(wrapBlocks.length)
    for (let i = 0; i < wrapBlocks.length; i++) {
      const b = wrapBlocks[i]
      if (b.kind === 'seg') {
        arr[i] = Math.max(1, Math.ceil((b.charTo - b.charFrom) / charsPerRow)) * lineH
      } else {
        const estVisual = Math.max(b.lineCount, Math.ceil(b.charCount / charsPerRow))
        arr[i] = estVisual * lineH
      }
    }
    blockHeightsRef.current = { key: wrapKey, heights: arr }
    return arr
  }, [wrap, wrapKey, wrapBlocks, vp.w, showNums, lineH])

  const wrapOffsets = useMemo(() => {
    void measureVer
    if (!wrap) return new Float64Array(0)
    const out = new Float64Array(heights.length + 1)
    let acc = 0
    for (let i = 0; i < heights.length; i++) {
      out[i] = acc
      acc += heights[i]
    }
    out[heights.length] = acc
    return out
  }, [wrap, heights, measureVer])

  const onMeasureWrap = useCallback((idx: number, h: number) => {
    if (!h || idx < 0 || idx >= blockHeightsRef.current.heights.length) return
    const prev = blockHeightsRef.current.heights[idx]
    if (Math.abs(prev - h) > 1) {
      blockHeightsRef.current.heights[idx] = h
      setMeasureVer((v) => v + 1)
    }
  }, [])

  // Snap scroll position to the marked line or bottom (tail) when content changes.
  useLayoutEffect(() => {
    const box = scrollRef.current
    if (!box) return
    if (scrollToEnd) {
      const target = wrap ? Math.max(0, (wrapOffsets[wrapOffsets.length - 1] ?? 0) - (box.clientHeight || vp.h)) : Math.max(0, lineCount * lineH - (box.clientHeight || vp.h))
      box.scrollTop = target
      setVp((prev) => ({ ...prev, top: target }))
      return
    }
    if (marked) {
      if (wrap) {
        const bi = wrapBlocks.findIndex((b) =>
          b.kind === 'seg' ? b.isFirst && b.lineIdx + 1 === marked.from : marked.from >= b.firstLine + 1 && marked.from <= b.firstLine + b.lineCount,
        )
        if (bi >= 0) {
          const target = Math.max(0, wrapOffsets[bi] - Math.floor((box.clientHeight || vp.h) / 3))
          box.scrollTop = target
          setVp((prev) => ({ ...prev, top: target }))
        }
      } else {
        const target = Math.max(0, (marked.from - 1) * lineH - Math.floor((box.clientHeight || vp.h) / 3))
        box.scrollTop = target
        setVp((prev) => ({ ...prev, top: target }))
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text, scrollToEnd, marked?.from, marked?.to, wrap])

  if (wrap) {
    const totalBlocks = wrapBlocks.length
    const totalH = wrapOffsets[totalBlocks] ?? 0
    const virtualise = totalBlocks > 5
    const viewTop = scrollToEnd && vp.top === 0 && totalH > vp.h ? Math.max(0, totalH - vp.h) : vp.top
    const rawStart = virtualise ? blockAtOffset(wrapOffsets, viewTop) : 0
    const rawEnd = virtualise ? blockAtOffset(wrapOffsets, viewTop + vp.h) + 1 : totalBlocks
    const startIdx = virtualise ? Math.max(0, rawStart - 2) : 0
    const endIdx = virtualise ? Math.min(totalBlocks, rawEnd + 2) : totalBlocks
    const markBlockIdx = marked
      ? wrapBlocks.findIndex((b) =>
          b.kind === 'seg' ? b.isFirst && b.lineIdx + 1 === marked.from : marked.from >= b.firstLine + 1 && marked.from <= b.firstLine + b.lineCount,
        )
      : -1
    const effStart = markBlockIdx >= 0 && markBlockIdx < startIdx ? markBlockIdx : startIdx
    const effEnd = markBlockIdx >= 0 && markBlockIdx >= endIdx ? markBlockIdx + 1 : endIdx
    const topPad = virtualise ? (wrapOffsets[effStart] ?? 0) : 0
    const bottomPad = virtualise ? Math.max(0, totalH - (wrapOffsets[effEnd] ?? totalH)) : 0

    return (
      <>
        {topPad > 0 && <div className="text-preview-vspacer" aria-hidden="true" style={{ height: topPad }} />}
        {wrapBlocks.slice(effStart, effEnd).map((b, i) => (
          <WrappedBlockView
            key={b.kind === 'seg' ? `s:${b.lineIdx}:${b.charFrom}` : `l:${b.firstLine}`}
            idx={effStart + i}
            block={b}
            text={text}
            starts={starts}
            ends={ends}
            packed={packed}
            highlightState={highlightState}
            showNums={showNums}
            marked={marked}
            markRef={markRef}
            onMeasure={onMeasureWrap}
          />
        ))}
        {bottomPad > 0 && <div className="text-preview-vspacer" aria-hidden="true" style={{ height: bottomPad }} />}
      </>
    )
  }

  // Unwrapped mode: fixed line height -> exact vertical chunk windowing for BOTH
  // line numbers and code, plus horizontal token windowing for ultra-long lines.
  const totalH = lineCount * lineH
  const virtualise = plainChunkCount > 5
  const chunkH = PLAIN_CHUNK_LINES * lineH
  const viewTop = scrollToEnd && vp.top === 0 && totalH > vp.h ? Math.max(0, totalH - vp.h) : vp.top
  const rawStart = virtualise ? Math.floor(viewTop / chunkH) : 0
  const rawEnd = virtualise ? Math.ceil((viewTop + vp.h) / chunkH) : plainChunkCount
  const startChunk = virtualise ? Math.max(0, rawStart - 2) : 0
  const endChunk = virtualise ? Math.min(plainChunkCount, rawEnd + 2) : plainChunkCount
  const startLineIdx = startChunk * PLAIN_CHUNK_LINES
  const endLineIdx = Math.min(lineCount, endChunk * PLAIN_CHUNK_LINES)
  const topPad = startLineIdx * lineH
  const bottomPad = Math.max(0, (lineCount - endLineIdx) * lineH)

  const horizStartPx = vp.leftStep * UNWRAPPED_HORIZ_STEP_PX
  const horizFrom = Math.max(0, Math.floor(horizStartPx / EST_CHAR_PX) - UNWRAPPED_HORIZ_PAD_CHARS)
  const horizSpanChars = Math.ceil((vp.w + UNWRAPPED_HORIZ_STEP_PX) / EST_CHAR_PX) + UNWRAPPED_HORIZ_PAD_CHARS * 2
  const horizTo = horizFrom + horizSpanChars

  const mountedChunks: { idx: number; firstLine: number; lineCount: number }[] = []
  for (let c = startChunk; c < endChunk; c++) {
    const fl = c * PLAIN_CHUNK_LINES
    const lc = Math.min(PLAIN_CHUNK_LINES, lineCount - fl)
    if (lc > 0) mountedChunks.push({ idx: c, firstLine: fl, lineCount: lc })
  }

  return (
    <>
      {marked && (
        <div
          className="text-preview-mark"
          ref={markRef}
          aria-hidden="true"
          style={{ '--mark-at': marked.from - 1, '--mark-n': marked.to - marked.from + 1 } as CSSProperties}
        />
      )}
      {showNums && (
        <pre className="text-preview-nums" aria-hidden="true">
          {topPad > 0 && <div className="text-preview-vspacer" style={{ height: topPad }} />}
          {renderNumSlice(startLineIdx + 1, endLineIdx, marked)}
          {bottomPad > 0 && <div className="text-preview-vspacer" style={{ height: bottomPad }} />}
        </pre>
      )}
      <pre className="text-preview-text" data-highlight-state={highlightState}>
        <code>
          {topPad > 0 && <div className="text-preview-vspacer" aria-hidden="true" style={{ height: topPad }} />}
          {mountedChunks.map((c) => (
            <PlainChunk
              key={c.idx}
              text={text}
              starts={starts}
              ends={ends}
              firstLine={c.firstLine}
              lineCount={c.lineCount}
              packed={packed}
              horizFrom={horizFrom}
              horizTo={horizTo}
            />
          ))}
          {bottomPad > 0 && <div className="text-preview-vspacer" aria-hidden="true" style={{ height: bottomPad }} />}
        </code>
      </pre>
    </>
  )
}

// <code> of a code block, a command.
export function Code({
  text,
  lang,
  className,
  maxChars,
  closed = true,
}: {
  text: string
  lang?: string
  className?: string
  maxChars?: number
  closed?: boolean
}) {
  const c = useColoured(text, lang, maxChars, closed)
  return <code className={className}>{c ?? text}</code>
}
