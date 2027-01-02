// Non-blocking zoomable/pannable raster & SVG image previewer for the Right Context Dock.
// Raster images load through pictureMeta's per-session queue (object URL);
// SVG files load directly via the gateway's scriptless /files/svg endpoint
// (never routed through /files/view or a same-origin blob: URL) and scale by
// layout dimensions (baseWidth * scale) so vectors stay sharp at any zoom level.
import { useCallback, useEffect, useRef, useState, type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent, type WheelEvent as ReactWheelEvent } from 'react'
import { ArrowLeft, ChevronLeft, ChevronRight, Download, FileCode2, FolderOpen, Maximize2, Minus, Plus, Quote, RotateCw } from 'lucide-react'
import { getLang, hasKey, t } from '../i18n'
import { isDark, usePrefs } from '../prefs'
import { formatSize } from './fileSize'
import { isSvgPath } from './filePreviewMeta'
import { forgetPicture, isLogPic, lookAt, pictureError, useDownload, useObjectURL } from './pictureMeta'

const MIN_SCALE = 0.05
const MAX_SCALE = 8
const ZOOM_STEP = 1.25

function trOr(key: string, zhFallback: string, enFallback: string, params?: Record<string, string | number>): string {
  if (hasKey(key)) return t(key as Parameters<typeof t>[0], params as never)
  let out = getLang().startsWith('zh') ? zhFallback : enFallback
  if (params) {
    for (const [k, v] of Object.entries(params)) {
      out = out.replaceAll(`{${k}}`, String(v))
    }
  }
  return out
}

function clampScale(s: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, s))
}

export interface DockImagePreviewProps {
  sid: string
  path: string
  size?: number
  group?: string[]
  onGo?: (path: string) => void
  onClose: () => void
  onReveal?: () => void
  onInsert?: (path: string) => void
  onFullscreen?: (opts: { path: string; size?: number; group?: string[] }) => void
  onViewSource?: () => void
}

export function DockImagePreview({
  sid,
  path,
  size,
  group,
  onGo,
  onClose,
  onReveal,
  onInsert,
  onFullscreen,
  onViewSource,
}: DockImagePreviewProps) {
  usePrefs()
  const download = useDownload()
  const logged = isLogPic(path)
  const isSvg = !logged && isSvgPath(path)
  const name = logged ? t('picture.inLog') : path.slice(path.lastIndexOf('/') + 1)

  const [blob, setBlob] = useState<Blob | null>(null)
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  const [dims, setDims] = useState<{ path: string; w: number; h: number } | null>(null)
  const [zoomMode, setZoomMode] = useState<'fit' | 'actual' | 'custom'>('fit')
  const [scale, setScale] = useState(1)
  const [fitScale, setFitScale] = useState(1)
  const [panning, setPanning] = useState(false)

  const rootRef = useRef<HTMLDivElement>(null)
  const stageRef = useRef<HTMLDivElement>(null)
  const panRef = useRef<{ pointerId: number; x: number; y: number; sl: number; st: number } | null>(null)

  const rasterUrl = useObjectURL(isSvg ? null : blob)
  const svgUrl = isSvg ? `/api/sessions/${encodeURIComponent(sid)}/files/svg?path=${encodeURIComponent(path)}` : null
  const imgSrc = isSvg ? svgUrl : rasterUrl

  const at = group && onGo ? group.indexOf(path) : -1
  const many = at >= 0 && group!.length > 1
  const go = useCallback(
    (d: 1 | -1) => {
      if (!many) return
      onGo!(group![(at + d + group!.length) % group!.length])
    },
    [many, onGo, group, at],
  )

  useEffect(() => {
    setError('')
    setDims(null)
    setZoomMode('fit')
    setScale(1)
    if (isSvg) {
      setBlob(null)
      return
    }
    const ctl = new AbortController()
    setBlob(null)
    lookAt(sid, path, { first: true, signal: ctl.signal, fresh: true }).then(
      (b) => !ctl.signal.aborted && setBlob(b),
      (e) => !ctl.signal.aborted && setError(pictureError(e)),
    )
    return () => ctl.abort()
  }, [sid, path, again, isSvg])

  useEffect(() => {
    rootRef.current?.focus({ preventScroll: true })
  }, [path])

  const activeDims = dims && dims.path === path && dims.w > 0 && dims.h > 0 ? dims : null

  const computeFitScale = useCallback(() => {
    const stage = stageRef.current
    if (!stage || !activeDims) return 1
    const pad = 24
    const availW = Math.max(32, stage.clientWidth - pad)
    const availH = Math.max(32, stage.clientHeight - pad)
    return clampScale(Math.min(1, availW / activeDims.w, availH / activeDims.h))
  }, [activeDims])

  useEffect(() => {
    if (!activeDims) return
    const update = () => setFitScale(computeFitScale())
    update()
    const stage = stageRef.current
    if (!stage || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(update)
    ro.observe(stage)
    return () => ro.disconnect()
  }, [activeDims, computeFitScale])

  const effectiveScale = zoomMode === 'fit' ? fitScale : zoomMode === 'actual' ? 1 : scale

  const zoomBy = useCallback(
    (factor: number) => {
      const base = zoomMode === 'fit' ? fitScale : zoomMode === 'actual' ? 1 : scale
      const next = clampScale(base * factor)
      setZoomMode('custom')
      setScale(next)
    },
    [zoomMode, fitScale, scale],
  )

  const setFit = useCallback(() => {
    setZoomMode('fit')
    const st = stageRef.current
    if (st) {
      st.scrollLeft = 0
      st.scrollTop = 0
    }
  }, [])

  const setActual = useCallback(() => {
    setZoomMode('actual')
    setScale(1)
  }, [])

  const onKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (e.defaultPrevented) return
    const el = e.target as HTMLElement | null
    if (el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA')) return
    if (e.key === 'Escape') {
      e.preventDefault()
      e.stopPropagation()
      onClose()
      return
    }
    if (many && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
      e.preventDefault()
      go(e.key === 'ArrowLeft' ? -1 : 1)
      return
    }
    if (e.key === '+' || e.key === '=') {
      e.preventDefault()
      zoomBy(ZOOM_STEP)
      return
    }
    if (e.key === '-') {
      e.preventDefault()
      zoomBy(1 / ZOOM_STEP)
      return
    }
    if (e.key === '0') {
      e.preventDefault()
      setFit()
      return
    }
    if (e.key === '1') {
      e.preventDefault()
      setActual()
    }
  }

  const onStageWheel = (e: ReactWheelEvent<HTMLDivElement>) => {
    if (!e.ctrlKey && !e.metaKey) return
    e.preventDefault()
    zoomBy(e.deltaY < 0 ? ZOOM_STEP : 1 / ZOOM_STEP)
  }

  const onStagePointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || e.pointerType === 'touch') return
    const st = stageRef.current
    if (!st) return
    const scrollable = st.scrollWidth > st.clientWidth + 1 || st.scrollHeight > st.clientHeight + 1
    if (!scrollable) return
    e.preventDefault()
    panRef.current = { pointerId: e.pointerId, x: e.clientX, y: e.clientY, sl: st.scrollLeft, st: st.scrollTop }
    setPanning(true)
    try {
      st.setPointerCapture(e.pointerId)
    } catch {
      /* ignore */
    }
  }

  const onStagePointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const p = panRef.current
    const st = stageRef.current
    if (!p || !st || p.pointerId !== e.pointerId) return
    st.scrollLeft = p.sl - (e.clientX - p.x)
    st.scrollTop = p.st - (e.clientY - p.y)
  }

  const endPan = (e: ReactPointerEvent<HTMLDivElement>) => {
    const p = panRef.current
    const st = stageRef.current
    if (!p || p.pointerId !== e.pointerId) return
    panRef.current = null
    setPanning(false)
    try {
      st?.releasePointerCapture(e.pointerId)
    } catch {
      /* ignore */
    }
  }

  const fileSize = size ?? (blob ? blob.size : undefined)
  const pctLabel = `${Math.round(effectiveScale * 100)}%`
  const canPan =
    zoomMode !== 'fit' &&
    Boolean(
      activeDims &&
        stageRef.current &&
        (activeDims.w * effectiveScale > stageRef.current.clientWidth - 8 ||
          activeDims.h * effectiveScale > stageRef.current.clientHeight - 8),
    )

  const imgStyle: CSSProperties | undefined =
    zoomMode !== 'fit' && activeDims
      ? {
          width: Math.max(1, Math.round(activeDims.w * effectiveScale)),
          height: Math.max(1, Math.round(activeDims.h * effectiveScale)),
          maxWidth: 'none',
          maxHeight: 'none',
        }
      : undefined

  return (
    <div
      ref={rootRef}
      tabIndex={-1}
      className={'dock-img term-vars ' + (isDark() ? 'dark' : 'light')}
      onKeyDown={onKeyDown}
      aria-label={name}
    >
      <div className="dock-img-bar">
        <div className="dock-img-lead">
          <button
            type="button"
            className="icon-btn dock-img-back"
            onClick={onClose}
            aria-label={trOr('dock.img.back', '返回文件树', 'Back to files')}
            title={trOr('dock.img.back', '返回文件树', 'Back to files')}
          >
            <ArrowLeft size={15} aria-hidden="true" />
          </button>
          <span className="dock-img-name" title={logged ? name : path}>
            {name}
          </span>
          {many && (
            <span className="dock-img-seq tnum">
              {at + 1}/{group!.length}
            </span>
          )}
        </div>

        <div className="dock-img-controls">
          <div className="dock-img-zoom" role="group" aria-label={trOr('dock.img.zoom', '缩放', 'Zoom')}>
            <button
              type="button"
              className="icon-btn dock-img-btn"
              disabled={!imgSrc || effectiveScale <= MIN_SCALE + 0.001}
              onClick={() => zoomBy(1 / ZOOM_STEP)}
              aria-label={trOr('dock.img.zoomOut', '缩小', 'Zoom out')}
              title={trOr('dock.img.zoomOut', '缩小 (-)', 'Zoom out (-)')}
            >
              <Minus size={13} aria-hidden="true" />
            </button>
            <span className="dock-img-pct tnum" aria-live="polite">
              {pctLabel}
            </span>
            <button
              type="button"
              className="icon-btn dock-img-btn"
              disabled={!imgSrc || effectiveScale >= MAX_SCALE - 0.001}
              onClick={() => zoomBy(ZOOM_STEP)}
              aria-label={trOr('dock.img.zoomIn', '放大', 'Zoom in')}
              title={trOr('dock.img.zoomIn', '放大 (+)', 'Zoom in (+)')}
            >
              <Plus size={13} aria-hidden="true" />
            </button>
            <button
              type="button"
              className={'dock-img-chip' + (zoomMode === 'fit' ? ' is-on' : '')}
              aria-pressed={zoomMode === 'fit'}
              onClick={setFit}
              title={trOr('dock.img.fit', '适应窗口 (0)', 'Fit (0)')}
            >
              {trOr('dock.img.fitShort', '适应', 'Fit')}
            </button>
            <button
              type="button"
              className={'dock-img-chip' + (zoomMode === 'actual' ? ' is-on' : '')}
              aria-pressed={zoomMode === 'actual'}
              onClick={setActual}
              title={trOr('dock.img.actual', '原始尺寸 (1)', 'Actual size (1)')}
            >
              1:1
            </button>
          </div>

          <div className="dock-img-acts">
            {many && (
              <>
                <button
                  type="button"
                  className="icon-btn dock-img-btn"
                  onClick={() => go(-1)}
                  aria-label={t('picture.prev')}
                  title={t('picture.prev') + ' (←)'}
                >
                  <ChevronLeft size={15} aria-hidden="true" />
                </button>
                <button
                  type="button"
                  className="icon-btn dock-img-btn"
                  onClick={() => go(1)}
                  aria-label={t('picture.next')}
                  title={t('picture.next') + ' (→)'}
                >
                  <ChevronRight size={15} aria-hidden="true" />
                </button>
              </>
            )}
            {isSvg && onViewSource && (
              <button
                type="button"
                className="dock-img-chip"
                onClick={onViewSource}
                title={t('preview.source')}
              >
                <FileCode2 size={13} aria-hidden="true" />
                <span>{t('preview.source')}</span>
              </button>
            )}
            {!logged && onInsert && (
              <button
                type="button"
                className="dock-img-chip"
                onClick={() => onInsert(path)}
                title={trOr('dock.img.insertPath', '引用路径到输入框', 'Insert path into composer')}
              >
                <Quote size={12} aria-hidden="true" />
                <span>{trOr('dock.img.quote', '引用', 'Quote')}</span>
              </button>
            )}
            {!logged && onReveal && (
              <button
                type="button"
                className="icon-btn dock-img-btn"
                onClick={onReveal}
                aria-label={t('convo.path.reveal')}
                title={t('convo.path.reveal')}
              >
                <FolderOpen size={14} aria-hidden="true" />
              </button>
            )}
            <button
              type="button"
              className="icon-btn dock-img-btn"
              onClick={() => download(sid, path)}
              aria-label={t('convo.path.download')}
              title={t('convo.path.download')}
            >
              <Download size={14} aria-hidden="true" />
            </button>
            {!isSvg && onFullscreen && (
              <button
                type="button"
                className="icon-btn dock-img-btn"
                onClick={() => onFullscreen({ path, size: fileSize, group })}
                aria-label={trOr('dock.img.fullscreen', '全屏查看', 'Fullscreen lightbox')}
                title={trOr('dock.img.fullscreen', '全屏查看', 'Fullscreen lightbox')}
              >
                <Maximize2 size={14} aria-hidden="true" />
              </button>
            )}
          </div>
        </div>
      </div>

      <div
        ref={stageRef}
        className={'dock-img-stage' + (zoomMode !== 'fit' ? ' is-zoomed' : '') + (canPan ? ' is-pannable' : '') + (panning ? ' is-panning' : '')}
        onWheel={onStageWheel}
        onPointerDown={onStagePointerDown}
        onPointerMove={onStagePointerMove}
        onPointerUp={endPan}
        onPointerCancel={endPan}
      >
        {error ? (
          <div className="picture-note" role="alert">
            <p>{error}</p>
            <button type="button" className="btn" onClick={() => setAgain((n) => n + 1)}>
              <RotateCw size={14} aria-hidden="true" />
              <span>{t('common.retry')}</span>
            </button>
          </div>
        ) : imgSrc ? (
          <div className="dock-img-canvas">
            <img
              key={isSvg ? `${sid}\0${path}\0${again}` : imgSrc}
              className={'dock-img-el' + (isSvg ? ' is-svg' : '')}
              src={imgSrc}
              alt={name}
              draggable={false}
              referrerPolicy="no-referrer"
              style={imgStyle}
              onLoad={(e) => {
                const im = e.currentTarget
                const w = im.naturalWidth || im.clientWidth || 320
                const h = im.naturalHeight || im.clientHeight || 240
                setDims({ path, w, h })
              }}
              onError={() => {
                if (!isSvg) {
                  forgetPicture(sid, path)
                  setBlob(null)
                  setError(t('picture.notPicture'))
                } else {
                  setError(t('preview.svgInvalid'))
                }
              }}
            />
          </div>
        ) : (
          <p className="picture-note hint">{t('common.loading')}</p>
        )}
      </div>

      <div className="dock-img-foot">
        <span className="dock-img-meta tnum">
          {activeDims ? `${activeDims.w} × ${activeDims.h} px` : '—'}
        </span>
        {fileSize !== undefined && (
          <span className="dock-img-meta tnum">{formatSize(fileSize)}</span>
        )}
        {isSvg && <span className="dock-img-meta">SVG</span>}
      </div>
    </div>
  )
}
