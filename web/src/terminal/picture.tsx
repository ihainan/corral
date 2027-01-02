import { useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import { ChevronLeft, ChevronRight, Copy, Download, FolderOpen } from 'lucide-react'
import { t } from '../i18n'
import { copyText, Dialog, DialogHead, HeadTool, useToast } from '../components/ui'
import { FileTypeIcon } from './fileIcons'
import { formatSize } from './fileSize'
import {
  downloadPath,
  forgetPicture,
  hostPicKey,
  isHostPicKey,
  isLogPic,
  isSafeImageBlob,
  isSafeRasterImageType,
  LOG_PIC,
  logPic,
  lookAt,
  lookAtHost,
  lookAtSvgDataUrl,
  pictureError,
  SAFE_RASTER_IMAGE_TYPES,
  seedPictureBlob,
  toSafeImageBlob,
  useDownload,
  useObjectURL,
} from './pictureMeta'

export {
  downloadPath,
  forgetPicture,
  hostPicKey,
  isHostPicKey,
  isLogPic,
  isSafeImageBlob,
  isSafeRasterImageType,
  LOG_PIC,
  logPic,
  lookAt,
  lookAtHost,
  lookAtSvgDataUrl,
  pictureError,
  SAFE_RASTER_IMAGE_TYPES,
  seedPictureBlob,
  toSafeImageBlob,
  useDownload,
  useObjectURL,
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
export function PictureDialog({ sid, hostId, path, size, group, onGo, onClose, onReveal }: { sid: string; hostId?: number; path: string; size?: number; group?: string[]; onGo?: (path: string) => void; onClose: () => void; onReveal?: () => void }) {
  const effectiveSid = sid || (hostId && hostId > 0 ? hostPicKey(hostId) : '')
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
    if (!effectiveSid) return
    const ctl = new AbortController()
    setBlob(null)
    setError('')
    setWhole(false)
    setDims(null)
    const fresh = again > 0 || !isHostPicKey(effectiveSid)
    lookAt(effectiveSid, path, { first: true, signal: ctl.signal, fresh }).then(
      (b) => !ctl.signal.aborted && setBlob(b),
      (e) => !ctl.signal.aborted && setError(pictureError(e)),
    )
    return () => ctl.abort()
  }, [effectiveSid, path, again])
  const logged = isLogPic(path)
  const name = logged ? t('picture.inLog') : path.slice(path.lastIndexOf('/') + 1)
  const fileSize = size ?? (blob ? blob.size : undefined)
  const dimText = dims && dims.path === path && dims.w > 0 && dims.h > 0 ? `${dims.w} × ${dims.h}` : undefined
  const sub = logged
    ? [t('picture.inLogSub'), fileSize !== undefined ? formatSize(fileSize) : undefined, dimText].filter(Boolean).join(' · ')
    : fileWhere(path, fileSize !== undefined ? formatSize(fileSize) : undefined, dimText)
  return (
    <Dialog title={name} onClose={onClose} wide hideTitle className="dlg picture-dialog">
      <DialogHead icon={<FileTypeIcon name={logged ? 'x.png' : name} />} eyebrow={many ? t('picture.ofN', { i: at + 1, n: group!.length }) : undefined} title={name} titleText={logged ? undefined : path} oneLine sub={sub} subText={logged ? undefined : path} tools={<FileTools sid={effectiveSid} path={path} onReveal={logged || isHostPicKey(effectiveSid) ? undefined : onReveal} />} onClose={onClose} />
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
              forgetPicture(effectiveSid, path)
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
