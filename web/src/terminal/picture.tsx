import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { saveURL, type Saved } from '../saveFile'
import { ChevronLeft, ChevronRight, Copy, Download, FolderOpen } from 'lucide-react'
import { ApiError, authGen, errorText, onAuthChange } from '../api'
import { t } from '../i18n'
import { copyText, Dialog, DialogHead, HeadTool, useToast } from '../components/ui'
import { isSafeImageBlob, isSafeRasterImageType, SAFE_RASTER_IMAGE_TYPES, toSafeImageBlob } from '../imageBlob'
import { FileTypeIcon } from './fileIcons'
import { formatSize } from './fileSize'

export { isSafeImageBlob, isSafeRasterImageType, SAFE_RASTER_IMAGE_TYPES, toSafeImageBlob }

// Pictures of a session's host shown on the page (files/view). Asked for one
// at a time a session — each is a transfer, and a host's file channels are
// few — what is looked at now before what is only shown small. What came is
// kept a little while (a few, half a minute: the file may be written again)
// to be shown small again (looked at, it is asked for afresh), and dropped at once on signing in or out; whoever
// shows one makes its own object URL of it, and lets it go. The browser's
// own cache never has them (no-store): a look after signing out is asked
// again, and refused.

// A picture of the conversation that no file of the host is told for (one
// sent while the agent worked, one pasted in its terminal): its bytes are in
// the log only, asked of the gateway by the row and its place there (11-14;
// the gateway's conversation/image). Passed about as a path is, marked.
export const LOG_PIC = 'logimg:'
export const isLogPic = (p: string) => p.startsWith(LOG_PIC)
export const logPic = (pane: string, from: string) => LOG_PIC + new URLSearchParams(pane ? { pane, from } : { from }).toString()
const picURL = (sid: string, p: string) => (isLogPic(p) ? `/api/sessions/${sid}/conversation/image?` + p.slice(LOG_PIC.length) : `/api/sessions/${sid}/files/view?path=` + encodeURIComponent(p))
const picName = (p: string) => (isLogPic(p) ? 'picture-' + (new URLSearchParams(p.slice(LOG_PIC.length)).get('from') ?? '').slice(0, 8) : p.slice(p.lastIndexOf('/') + 1))

// downloadPath saves a file of the session's host on the device (saveURL:
// the save dialog where there is one), and says what became of it.
export function downloadPath(sessionId: string, p: string): Promise<Saved> {
  return saveURL(picName(p), isLogPic(p) ? picURL(sessionId, p) : `/api/sessions/${sessionId}/files/download?path=` + encodeURIComponent(p))
}

// A host file's download, said when it is done, or handed to the browser,
// or failed — never nothing to be seen.
export function useDownload() {
  const toast = useToast()
  return useCallback(
    (sessionId: string, p: string) => {
      const name = picName(p)
      void downloadPath(sessionId, p).then((s) => {
        if (s.how === 'saved') toast(t('file.saved', { name: s.as }))
        else if (s.how === 'started') toast(t('file.started', { name }))
        else if (s.how === 'failed') toast(t('file.downloadFailed', { name }), true)
      })
    },
    [toast],
  )
}

type Job = { sid: string; path: string; resolve: (b: Blob) => void; reject: (e: unknown) => void; signal?: AbortSignal; gen: number; fresh?: boolean; n: number }
type SvgJob = { sid: string; path: string; resolve: (dataUrl: string) => void; reject: (e: unknown) => void; signal?: AbortSignal; gen: number; fresh?: boolean; n: number }
type QueueEntry = { kind: 'raster'; job: Job } | { kind: 'svg'; job: SvgJob }

const KEEP = 24
const FRESH_MS = 30_000
const kept = new Map<string, { blob: Blob; at: number; n: number }>() // (the oldest first; n: in the order they came)
const keptSvg = new Map<string, { url: string; at: number; n: number }>()
let came = 0
const queues = new Map<string, QueueEntry[]>()
const running = new Set<string>()

const keyOf = (sid: string, path: string) => sid + '\0' + path

function keep(key: string, blob: Blob) {
  kept.delete(key)
  kept.set(key, { blob, at: Date.now(), n: ++came })
  while (kept.size > KEEP) kept.delete(kept.keys().next().value!)
}

function keepSvg(key: string, url: string) {
  keptSvg.delete(key)
  keptSvg.set(key, { url, at: Date.now(), n: ++came })
  while (keptSvg.size > KEEP) keptSvg.delete(keptSvg.keys().next().value!)
}

// (Signed in or out: none of it is shown again, nor what was asked as before.)
onAuthChange(() => {
  kept.clear()
  keptSvg.clear()
  for (const q of queues.values()) for (const entry of q.splice(0)) entry.job.reject(new ApiError(401, 'unauthorized', 'signed out'))
})

// forgetPicture drops what is kept of one (the browser could not show it).
export const forgetPicture = (sid: string, path: string) => {
  kept.delete(keyOf(sid, path))
  keptSvg.delete(keyOf(sid, path))
}

// lookAt is the picture; first: put before the others waiting; fresh: not
// what is kept of it.
export function lookAt(sid: string, path: string, opts: { first?: boolean; signal?: AbortSignal; fresh?: boolean } = {}): Promise<Blob> {
  const had = kept.get(keyOf(sid, path))
  if (had && !opts.fresh && Date.now() - had.at < FRESH_MS) return Promise.resolve(had.blob)
  return new Promise((resolve, reject) => {
    const q = queues.get(sid) ?? []
    const entry: QueueEntry = { kind: 'raster', job: { sid, path, resolve, reject, signal: opts.signal, gen: authGen(), fresh: opts.fresh, n: came } }
    if (opts.first) q.unshift(entry)
    else q.push(entry)
    queues.set(sid, q)
    void work(sid)
  })
}

// lookAtSvgDataUrl loads a host SVG through /files/svg using the same per-session
// sequential queue (files/svg is also a host transfer subject to the 2-transfer
// concurrency limit) and returns a scriptless data:image/svg+xml;base64 URL so we
// never create a same-origin blob: URL for SVG content.
export function lookAtSvgDataUrl(sid: string, path: string, opts: { first?: boolean; signal?: AbortSignal; fresh?: boolean } = {}): Promise<string> {
  const had = keptSvg.get(keyOf(sid, path))
  if (had && !opts.fresh && Date.now() - had.at < FRESH_MS) return Promise.resolve(had.url)
  return new Promise((resolve, reject) => {
    const q = queues.get(sid) ?? []
    const entry: QueueEntry = { kind: 'svg', job: { sid, path, resolve, reject, signal: opts.signal, gen: authGen(), fresh: opts.fresh, n: came } }
    if (opts.first) q.unshift(entry)
    else q.push(entry)
    queues.set(sid, q)
    void work(sid)
  })
}

async function work(sid: string) {
  if (running.has(sid)) return
  running.add(sid)
  try {
    for (;;) {
      const entry = queues.get(sid)?.shift()
      if (!entry) break
      if (entry.job.signal?.aborted) {
        entry.job.reject(new ApiError(0, 'aborted', 'aborted'))
        continue
      }
      if (entry.kind === 'svg') {
        const { job } = entry
        const had = keptSvg.get(keyOf(sid, job.path))
        if (had && (job.fresh ? had.n > job.n : Date.now() - had.at < 1000)) {
          job.resolve(had.url)
          continue
        }
        try {
          job.resolve(await fetchSvgDataUrl(job))
        } catch (e) {
          job.reject(e)
        }
        continue
      }
      const { job } = entry
      // (Asked for twice while waiting: the second has it from the first — one asked afresh, only if it came after the asking.)
      const had = kept.get(keyOf(sid, job.path))
      if (had && (job.fresh ? had.n > job.n : Date.now() - had.at < 1000)) {
        job.resolve(had.blob)
        continue
      }
      try {
        job.resolve(await fetchPicture(job))
      } catch (e) {
        job.reject(e)
      }
    }
  } finally {
    running.delete(sid)
    queues.delete(sid)
  }
}

function bytesToBase64(bytes: Uint8Array): string {
  let bin = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(bin)
}

async function fetchSvgDataUrl(job: SvgJob): Promise<string> {
  const url = `/api/sessions/${encodeURIComponent(job.sid)}/files/svg?path=${encodeURIComponent(job.path)}`
  for (let i = 0; ; i++) {
    const res = await fetch(url, { credentials: 'same-origin', signal: job.signal })
    if (job.gen !== authGen()) throw new ApiError(401, 'unauthorized', 'signed out')
    if (res.ok) {
      const ct = (res.headers.get('content-type') ?? '').split(';', 1)[0].trim().toLowerCase()
      if (ct !== 'image/svg+xml') throw new ApiError(415, 'not_an_image', 'unsupported image type')
      const buf = await res.arrayBuffer()
      if (job.gen !== authGen()) throw new ApiError(401, 'unauthorized', 'signed out')
      const dataUrl = `data:image/svg+xml;base64,${bytesToBase64(new Uint8Array(buf))}`
      keepSvg(keyOf(job.sid, job.path), dataUrl)
      return dataUrl
    }
    let code = 'failed'
    let message = res.statusText
    try {
      const j = await res.json()
      code = j.error ?? code
      message = j.message ?? message
    } catch {
      // ignore
    }
    if (res.status === 429 && i < 3) {
      await new Promise((r) => setTimeout(r, 800 * 2 ** i))
      continue
    }
    throw new ApiError(res.status, code, message)
  }
}

// (Busy — another transfer of the session's under way — is asked again a
// few times, a little later each time.)
async function fetchPicture(job: Job): Promise<Blob> {
  for (let i = 0; ; i++) {
    const res = await fetch(picURL(job.sid, job.path), { credentials: 'same-origin', signal: job.signal })
    if (job.gen !== authGen()) throw new ApiError(401, 'unauthorized', 'signed out') // (asked as another sign-in)
    if (res.ok) {
      const headerType = res.headers.get('content-type') ?? ''
      if (!isSafeRasterImageType(headerType)) throw new ApiError(415, 'not_an_image', 'unsupported image type')
      const raw = await res.blob()
      if (job.gen !== authGen()) throw new ApiError(401, 'unauthorized', 'signed out')
      const blob = toSafeImageBlob(raw, headerType)
      if (!blob) throw new ApiError(415, 'not_an_image', 'unsupported image type')
      keep(keyOf(job.sid, job.path), blob)
      return blob
    }
    let code = 'failed'
    let message = res.statusText
    try {
      const j = await res.json()
      code = j.error ?? code
      message = j.message ?? message
    } catch {
      // (not said: as failed)
    }
    if (res.status === 429 && i < 3) {
      await new Promise((r) => setTimeout(r, 800 * 2 ** i))
      continue
    }
    throw new ApiError(res.status, code, message)
  }
}

// useObjectURL is an object URL of a raster picture while it is shown.
// Non-raster or unknown MIME types (e.g. image/svg+xml, text/html, empty) are
// refused so a same-origin blob: URL can never execute scripts if opened in a
// new tab.
export function useObjectURL(blob: Blob | null): string | null {
  const [url, setUrl] = useState<string | null>(null)
  useEffect(() => {
    if (!isSafeImageBlob(blob)) return setUrl(null)
    const u = URL.createObjectURL(blob)
    setUrl(u)
    return () => URL.revokeObjectURL(u)
  }, [blob])
  return url
}

export interface PreviewImageToken {
  loaded: Set<string>
}

export function createPreviewImageToken(): PreviewImageToken {
  return { loaded: new Set() }
}

const SESSION_IMG_RE = /^\/api\/sessions\/([^/]+)\/files\/(view|svg)\?path=(.+)$/

function parseSessionImageApiUrl(raw?: string): { kind: 'view' | 'svg'; sid: string; path: string } | null {
  if (!raw) return null
  const m = SESSION_IMG_RE.exec(raw)
  if (!m) return null
  try {
    return { kind: m[2] as 'view' | 'svg', sid: decodeURIComponent(m[1]), path: decodeURIComponent(m[3]) }
  } catch {
    return null
  }
}

export interface QueuedPreviewImgProps {
  src?: string
  srcSet?: string
  alt: string
  title?: string
  width?: number
  height?: number
  style?: CSSProperties
  freshToken?: PreviewImageToken
}

// Loads relative README images through picture.tsx's per-session transfer queue
// (lookAt + useObjectURL for rasters, lookAtSvgDataUrl for SVGs) so multiple
// local images load sequentially and never hit the server's 429 busy limit.
// Each preview mount supplies its own freshToken so reopening a file within 30s
// requests images afresh while reusing them while the same preview stays open.
export function QueuedPreviewImg({ src, srcSet, alt, title, width, height, style, freshToken }: QueuedPreviewImgProps) {
  const local = useMemo(() => parseSessionImageApiUrl(src), [src])
  const [blob, setBlob] = useState<Blob | null>(null)
  const [svgUrl, setSvgUrl] = useState<string | null>(null)
  const objectUrl = useObjectURL(blob)

  useEffect(() => {
    if (!local) {
      setBlob(null)
      setSvgUrl(null)
      return
    }
    const ac = new AbortController()
    let alive = true
    const fresh = freshToken ? !freshToken.loaded.has(local.path) : true
    if (local.kind === 'view') {
      setSvgUrl(null)
      void lookAt(local.sid, local.path, { signal: ac.signal, fresh })
        .then((b) => {
          if (!alive) return
          freshToken?.loaded.add(local.path)
          setBlob(b)
        })
        .catch(() => {
          if (alive) setBlob(null)
        })
    } else {
      setBlob(null)
      void lookAtSvgDataUrl(local.sid, local.path, { signal: ac.signal, fresh })
        .then((u) => {
          if (!alive) return
          freshToken?.loaded.add(local.path)
          setSvgUrl(u)
        })
        .catch(() => {
          if (alive) setSvgUrl(null)
        })
    }
    return () => {
      alive = false
      ac.abort()
    }
  }, [local, freshToken])

  if (local) {
    const resolved = local.kind === 'view' ? objectUrl : svgUrl
    return (
      <img
        src={resolved ?? undefined}
        data-preview-src={src}
        alt={alt}
        title={title}
        width={width}
        height={height}
        style={style}
        referrerPolicy="no-referrer"
      />
    )
  }
  return (
    <img
      src={src}
      srcSet={srcSet}
      alt={alt}
      title={title}
      width={width}
      height={height}
      style={style}
      referrerPolicy="no-referrer"
    />
  )
}

export function pictureError(e: unknown): string {
  const code = e instanceof ApiError ? e.code : ''
  switch (code) {
    case 'file_not_found':
      return t('picture.gone')
    case 'too_large':
      return t('picture.tooLarge')
    case 'not_an_image':
      return t('picture.notPicture')
    case 'busy':
      return t('picture.busy')
    case 'session_ended':
      return t('picture.ended')
  }
  return errorText(e)
}

// Where a file of the host is, under its name in a viewer's head: its folder
// by the last parts of it (the whole is on hover, and copied), with what else
// is said of it after (its size, say).
export function fileWhere(path: string, ...more: (string | false | undefined)[]): string {
  const dir = path.slice(0, path.lastIndexOf('/') + 1) || '/'
  const parts = dir.split('/').filter(Boolean)
  const short = parts.length > 3 ? '…/' + parts.slice(-3).join('/') + '/' : dir
  return [short, ...more.filter(Boolean)].join(' · ')
}

// What can be done with a file looked at, as the viewer's head holds it:
// copy its path, show it in the file panel, download it. (extra: the
// viewer's own, before them.)
export function FileTools({ sid, path, onReveal, extra }: { sid: string; path: string; onReveal?: () => void; extra?: ReactNode }) {
  const download = useDownload()
  const toast = useToast()
  // (A picture of the log alone: no path to copy, no folder to show it in.)
  if (isLogPic(path))
    return (
      <>
        {extra}
        <HeadTool label={t('convo.path.download')} onClick={() => download(sid, path)}>
          <Download size={16} />
        </HeadTool>
      </>
    )
  return (
    <>
      {extra}
      <HeadTool
        label={t('convo.path.copy')}
        onClick={async () => {
          if (await copyText(path)) toast(t('common.copied'))
        }}
      >
        <Copy size={16} />
      </HeadTool>
      {onReveal && (
        <HeadTool label={t('convo.path.reveal')} onClick={onReveal}>
          <FolderOpen size={16} />
        </HeadTool>
      )}
      <HeadTool label={t('convo.path.download')} onClick={() => download(sid, path)}>
        <Download size={16} />
      </HeadTool>
    </>
  )
}

// A picture of the host, looked at: fitted to the window, where it is, and
// what else can be done with it.
// group: the pictures sent with it (a message's), gone through here — by the
// buttons at its sides, the arrow keys, a swipe on a phone — "2 of 3" said
// over its name. A tap on the picture shows it at its own size, to be
// scrolled about; another, the whole of it again.
export function PictureDialog({ sid, path, size, group, onGo, onClose, onReveal }: { sid: string; path: string; size?: number; group?: string[]; onGo?: (path: string) => void; onClose: () => void; onReveal?: () => void }) {
  const [blob, setBlob] = useState<Blob | null>(null)
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  const [whole, setWhole] = useState(false) // (at its own size)
  const [big, setBig] = useState(false) // (larger than it is shown: worth a tap)
  const [dims, setDims] = useState<{ path: string; w: number; h: number } | null>(null)
  const url = useObjectURL(blob)
  const at = group && onGo ? group.indexOf(path) : -1
  const many = at >= 0 && group!.length > 1
  const go = (d: 1 | -1) => many && onGo!(group![(at + d + group!.length) % group!.length])
  const goRef = useRef(go)
  goRef.current = go
  useEffect(() => {
    if (!many) return
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight')) return
      const el = e.target as HTMLElement | null
      if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA')) return
      e.preventDefault()
      goRef.current(e.key === 'ArrowLeft' ? -1 : 1)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [many])
  // (A swipe across, on a touch screen, not one that scrolls a picture shown at its size.)
  const swipe = useRef<{ x: number; y: number } | null>(null)
  useEffect(() => {
    const ctl = new AbortController()
    setBlob(null)
    setError('')
    setWhole(false)
    setDims(null)
    lookAt(sid, path, { first: true, signal: ctl.signal, fresh: true }).then(
      (b) => !ctl.signal.aborted && setBlob(b),
      (e) => !ctl.signal.aborted && setError(pictureError(e)),
    )
    return () => ctl.abort()
  }, [sid, path, again])
  const logged = isLogPic(path)
  const name = logged ? t('picture.inLog') : path.slice(path.lastIndexOf('/') + 1)
  const fileSize = size ?? (blob ? blob.size : undefined)
  const dimText = dims && dims.path === path && dims.w > 0 && dims.h > 0 ? `${dims.w} × ${dims.h}` : undefined
  const sub = logged
    ? [t('picture.inLogSub'), fileSize !== undefined ? formatSize(fileSize) : undefined, dimText].filter(Boolean).join(' · ')
    : fileWhere(path, fileSize !== undefined ? formatSize(fileSize) : undefined, dimText)
  return (
    <Dialog title={name} onClose={onClose} wide hideTitle className="dlg picture-dialog">
      <DialogHead icon={<FileTypeIcon name={logged ? 'x.png' : name} />} eyebrow={many ? t('picture.ofN', { i: at + 1, n: group!.length }) : undefined} title={name} titleText={logged ? undefined : path} oneLine sub={sub} subText={logged ? undefined : path} tools={<FileTools sid={sid} path={path} onReveal={logged ? undefined : onReveal} />} onClose={onClose} />
      {/* (Its buttons over the stage, not in what scrolls: a picture at its own size is scrolled about under them.) */}
      <div className="picture-stage">
        {many && (
        <>
          <button type="button" className="picture-step is-prev" onClick={() => go(-1)} aria-label={t('picture.prev')} title={t('picture.prev') + ' (←)'}>
            <ChevronLeft size={20} aria-hidden="true" />
          </button>
          <button type="button" className="picture-step is-next" onClick={() => go(1)} aria-label={t('picture.next')} title={t('picture.next') + ' (→)'}>
            <ChevronRight size={20} aria-hidden="true" />
          </button>
        </>
      )}
      <div
        className={'picture-body' + (whole ? ' is-whole' : '')}
        onPointerDown={(e) => (swipe.current = e.pointerType === 'touch' && !whole ? { x: e.clientX, y: e.clientY } : null)}
        onPointerUp={(e) => {
          const s0 = swipe.current
          swipe.current = null
          if (!s0) return
          const dx = e.clientX - s0.x
          if (Math.abs(dx) > 48 && Math.abs(dx) > 2 * Math.abs(e.clientY - s0.y)) go(dx < 0 ? 1 : -1)
        }}
      >
        {error ? (
          <div className="picture-note" role="alert">
            <p>{error}</p>
            <button type="button" className="btn" onClick={() => setAgain((n) => n + 1)}>{t('common.retry')}</button>
          </div>
        ) : url ? (
          <img
            className={'picture-img' + (big ? ' is-big' : '')}
            src={url}
            alt={name}
            onLoad={(e) => {
              const im = e.currentTarget
              setBig(im.naturalWidth > im.clientWidth + 1 || im.naturalHeight > im.clientHeight + 1)
              setDims({ path, w: im.naturalWidth, h: im.naturalHeight })
            }}
            onClick={() => (big || whole) && setWhole(!whole)}
            onError={() => {
              // (Not to be shown by the browser after all: said so, and asked again on retry.)
              forgetPicture(sid, path)
              setBlob(null)
              setError(t('picture.notPicture'))
            }}
          />
        ) : (
          <p className="picture-note hint">{t('common.loading')}</p>
        )}
      </div>
      </div>
    </Dialog>
  )
}
