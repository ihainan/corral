// Lightweight picture metadata, transfer queue, and download helpers extracted
// from picture.tsx so heavy dialog UI (PictureDialog) can be lazy-loaded
// without keeping its JSX/icons in the main bundle.
import { useCallback, useEffect, useState } from 'react'
import { ApiError, authGen, errorText, onAuthChange } from '../api'
import { useToast } from '../components/ui'
import { t } from '../i18n'
import { isSafeImageBlob, isSafeRasterImageType, SAFE_RASTER_IMAGE_TYPES, toSafeImageBlob } from '../imageBlob'
import { saveURL, type Saved } from '../saveFile'

export { isSafeImageBlob, isSafeRasterImageType, SAFE_RASTER_IMAGE_TYPES, toSafeImageBlob }

// A picture of the conversation that no file of the host is told for (one
// sent while the agent worked, one pasted in its terminal): its bytes are in
// the log only, asked of the gateway by the row and its place there (11-14;
// the gateway's conversation/image). Passed about as a path is, marked.
export const LOG_PIC = 'logimg:'
export const HOST_PIC_PREFIX = 'host:'
export const isLogPic = (p: string) => p.startsWith(LOG_PIC)
export const isHostPicKey = (sid: string) => sid.startsWith(HOST_PIC_PREFIX)
export const hostPicKey = (hostId: number) => HOST_PIC_PREFIX + String(hostId)
export const logPic = (pane: string, from: string) => LOG_PIC + new URLSearchParams(pane ? { pane, from } : { from }).toString()
export const picURL = (sid: string, p: string) => {
  if (sid.startsWith('host:')) {
    return `/api/hosts/${encodeURIComponent(sid.slice(5))}/files/view?path=${encodeURIComponent(p)}`
  }
  return isLogPic(p) ? `/api/sessions/${sid}/conversation/image?` + p.slice(LOG_PIC.length) : `/api/sessions/${sid}/files/view?path=` + encodeURIComponent(p)
}
export const picName = (p: string) =>
  isLogPic(p) ? 'picture-' + (new URLSearchParams(p.slice(LOG_PIC.length)).get('from') ?? '').slice(0, 8) : p.slice(p.lastIndexOf('/') + 1)

// downloadPath saves a file of the session's host on the device (saveURL:
// the save dialog where there is one), and says what became of it.
export function downloadPath(sessionId: string, p: string): Promise<Saved> {
  if (isHostPicKey(sessionId)) {
    return saveURL(picName(p), picURL(sessionId, p))
  }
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
const kept = new Map<string, { blob: Blob; at: number; n: number }>()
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

// Signed in or out: none of it is shown again, nor what was asked as before.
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

const MAX_SEED_BLOB_BYTES = 20 * 1024 * 1024

// seedPictureBlob pre-populates the local raster thumbnail cache right after a
// safe local image File/Blob finishes uploading so AttachChip renders at 0ms
// without waiting on a redundant SFTP round-trip. Oversized images fall back
// to server /files/view byte & pixel validation.
export function seedPictureBlob(targetKey: string, path: string, raw: Blob): boolean {
  if (!targetKey || !path || raw.size > MAX_SEED_BLOB_BYTES) return false
  const safe = toSafeImageBlob(raw, raw.type)
  if (!safe) return false
  keep(keyOf(targetKey, path), safe)
  return true
}

// lookAtHost loads a raster image directly via GET /api/hosts/{id}/files/view
// when no running terminal session is active yet (e.g. cold host in NewAgent).
export function lookAtHost(hostId: number, path: string, opts: { first?: boolean; signal?: AbortSignal; fresh?: boolean } = {}): Promise<Blob> {
  return lookAt(hostPicKey(hostId), path, opts)
}

// lookAt is the picture; first: put before the others waiting; fresh: not what is kept of it.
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
// sequential queue and returns a scriptless data:image/svg+xml;base64 URL so we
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

async function fetchPicture(job: Job): Promise<Blob> {
  for (let i = 0; ; i++) {
    const res = await fetch(picURL(job.sid, job.path), { credentials: 'same-origin', signal: job.signal })
    if (job.gen !== authGen()) throw new ApiError(401, 'unauthorized', 'signed out')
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
      // ignore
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

export function readError(e: unknown): string {
  switch (e instanceof ApiError ? e.code : '') {
    case 'not_text':
      return t('preview.notText')
    case 'file_not_found':
      return t('preview.gone')
    case 'not_a_file':
      return t('preview.notFile')
    case 'busy':
      return t('picture.busy')
    case 'session_ended':
      return t('preview.ended')
  }
  return errorText(e)
}
