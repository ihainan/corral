// Shared attachment upload queue & clipboard/path helpers for NewAgentDraftPane
// and NewAgentDialog, matching ComposerBox behavior while supporting cold-host
// uploads via POST /api/hosts/{id}/upload when no running session is selected.

import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, authGen, errorText, uploadFile, uploadHostFile, type UploadResult } from '../api'
import { t } from '../i18n'
import { registerReloadBlocker } from '../leaveGuard'
import { attach, PICTURE_PATH, type Going } from './attach'
import { geminiPath, shellPath } from './paths'
import { hostPicKey, seedPictureBlob } from './pictureMeta'

export const DRAFT_PASTE_LINES = 12
export const DRAFT_PASTE_CHARS = 2000

export type DraftUploadTarget =
  | { mode: 'session'; sessionId: string; hostId: number }
  | { mode: 'host'; hostId: number; hostVersion?: number }
  | null

export function extractClipboardFiles(data: DataTransfer | null | undefined): File[] {
  if (!data) return []
  const direct = [...(data.files ?? [])].filter(Boolean)
  if (direct.length > 0) return direct
  const items = [...(data.items ?? [])]
  const out: File[] = []
  for (const item of items) {
    if (item && item.kind === 'file' && typeof item.getAsFile === 'function') {
      const f = item.getAsFile()
      if (f) out.push(f)
    }
  }
  return out
}

export function resolveDraftUploadTarget(opts: {
  sess?: { id: string; host_id: number; persistence?: string } | null
  activeHostId: number
  hostVersion?: number
}): DraftUploadTarget {
  const { sess, activeHostId, hostVersion } = opts
  if (sess && sess.id && sess.persistence !== 'acp' && sess.host_id > 0 && (activeHostId <= 0 || sess.host_id === activeHostId)) {
    return { mode: 'session', sessionId: sess.id, hostId: sess.host_id }
  }
  if (activeHostId > 0) {
    return typeof hostVersion === 'number' && hostVersion > 0
      ? { mode: 'host', hostId: activeHostId, hostVersion }
      : { mode: 'host', hostId: activeHostId }
  }
  return null
}

export function formatDraftUploadedPath(opts: {
  path: string
  prefix?: string
  kind?: string
  agyTransport?: string
}): string | null {
  const useGemini = opts.prefix === '@' || (!opts.prefix && opts.kind === 'agy' && opts.agyTransport !== 'acp')
  return useGemini ? geminiPath(opts.path) : shellPath(opts.path)
}

export function isActionableUploadAuthError(e: unknown): 'auth' | 'host_key' | null {
  if (!(e instanceof ApiError)) return null
  if (e.code === 'interactive_auth_required' || e.code === 'password_required') return 'auth'
  if (e.code === 'host_key_untrusted' || e.code === 'host_key_unknown' || e.code === 'host_key_changed') return 'host_key'
  return null
}

export function formatDraftUploadError(e: unknown): string {
  const authKind = isActionableUploadAuthError(e)
  if (authKind === 'auth') return t('newAgent.uploadAuthRequired')
  if (authKind === 'host_key') return t('newAgent.uploadHostKeyUntrusted')
  return errorText(e)
}

type DraftUploadItem = Going & {
  file: File
  abort?: AbortController
  pinnedTarget: DraftUploadTarget
  pinnedGen: number
}

export interface DraftUploadController {
  items: Going[]
  inFlightCount: number
  hasInFlight: boolean
  enqueue: (files: File[]) => void
  retry: (id: number) => void
  cancel: (id: number) => void
}

export function useDraftUploads(opts: {
  target: DraftUploadTarget
  kind: string
  agyTransport: string
  onAttached: (labelWithSpace: string) => void
  onToast: (msg: string, err?: boolean) => void
}): DraftUploadController {
  const { target, kind, agyTransport, onAttached, onToast } = opts
  const [items, setItemsRaw] = useState<DraftUploadItem[]>([])
  const itemsRef = useRef<DraftUploadItem[]>(items)
  const seqRef = useRef(0)
  const aliveRef = useRef(true)
  const activeAbortRef = useRef<AbortController | null>(null)
  const targetRef = useRef(target)
  targetRef.current = target
  const kindRef = useRef(kind)
  kindRef.current = kind
  const agyTransportRef = useRef(agyTransport)
  agyTransportRef.current = agyTransport
  const onAttachedRef = useRef(onAttached)
  onAttachedRef.current = onAttached
  const onToastRef = useRef(onToast)
  onToastRef.current = onToast

  const setItems = useCallback((nextOrFn: DraftUploadItem[] | ((prev: DraftUploadItem[]) => DraftUploadItem[])) => {
    const next = typeof nextOrFn === 'function' ? nextOrFn(itemsRef.current) : nextOrFn
    itemsRef.current = next
    setItemsRaw(next)
  }, [])

  useEffect(() => {
    aliveRef.current = true
    const off = registerReloadBlocker('transfer', () =>
      itemsRef.current.some((u) => u.state === 'wait' || u.state === 'going'),
    )
    return () => {
      aliveRef.current = false
      activeAbortRef.current?.abort()
      activeAbortRef.current = null
      off()
    }
  }, [])

  const pumpRef = useRef<() => void>(() => {})
  pumpRef.current = () => {
    if (!aliveRef.current) return
    const cur = itemsRef.current
    if (cur.some((u) => u.state === 'going')) return
    const next = cur.find((u) => u.state === 'wait')
    if (!next) return
    const updateMine = (fn: (x: DraftUploadItem) => DraftUploadItem | null) =>
      setItems((list) => list.flatMap((x) => (x.id === next.id ? (fn(x) ?? []) : [x])))
    if (authGen() !== next.pinnedGen) {
      updateMine(() => null)
      queueMicrotask(() => pumpRef.current())
      return
    }
    const resolvedTarget = next.pinnedTarget
    if (!resolvedTarget) {
      const msg = t('newAgent.uploadNoTarget')
      updateMine((x) => ({ ...x, state: 'failed', error: msg, abort: undefined }))
      onToastRef.current(msg, true)
      queueMicrotask(() => pumpRef.current())
      return
    }
    const abort = new AbortController()
    activeAbortRef.current = abort
    updateMine((x) => ({ ...x, state: 'going', p: 0, error: undefined, abort }))
    const req: Promise<UploadResult> =
      resolvedTarget.mode === 'session'
        ? uploadFile(resolvedTarget.sessionId, next.file, (p) => updateMine((x) => ({ ...x, p })), abort.signal)
        : uploadHostFile(
            resolvedTarget.hostId,
            next.file,
            (loaded, total) => updateMine((x) => ({ ...x, p: total > 0 ? Math.min(1, loaded / total) : 0 })),
            abort.signal,
            resolvedTarget.hostVersion,
          )
    req.then(
      (res) => {
        if (!aliveRef.current) return
        if (activeAbortRef.current === abort) activeAbortRef.current = null
        updateMine(() => null)
        if (authGen() !== next.pinnedGen) {
          queueMicrotask(() => pumpRef.current())
          return
        }
        // Seed local raster thumbnail cache for 0ms preview without extra SFTP round-trip.
        if (resolvedTarget.mode === 'session') {
          seedPictureBlob(resolvedTarget.sessionId, res.path, next.file)
        }
        if (resolvedTarget.hostId > 0) {
          seedPictureBlob(hostPicKey(resolvedTarget.hostId), res.path, next.file)
        }
        const quoted = formatDraftUploadedPath({
          path: res.path,
          prefix: res.prefix,
          kind: kindRef.current,
          agyTransport: agyTransportRef.current,
        })
        if (quoted) {
          onAttachedRef.current(attach(next.file, res.path, quoted, resolvedTarget.hostId) + ' ')
        } else {
          onToastRef.current(res.path)
        }
        queueMicrotask(() => pumpRef.current())
      },
      (err) => {
        if (!aliveRef.current) return
        if (activeAbortRef.current === abort) activeAbortRef.current = null
        if (authGen() !== next.pinnedGen || (err instanceof ApiError && err.code === 'aborted')) {
          updateMine(() => null)
        } else {
          const msg = formatDraftUploadError(err)
          updateMine((x) => ({ ...x, state: 'failed', error: msg, abort: undefined }))
          if (isActionableUploadAuthError(err)) {
            onToastRef.current(msg, true)
          }
        }
        queueMicrotask(() => pumpRef.current())
      },
    )
  }

  const enqueue = useCallback(
    (files: File[]) => {
      if (!files.length) return
      const pinnedTarget = targetRef.current
      const pinnedGen = authGen()
      setItems((list) => [
        ...list,
        ...files.map((f) => {
          const name = f.name || 'image'
          return {
            id: ++seqRef.current,
            name,
            image: /^image\//.test(f.type) || PICTURE_PATH.test(name),
            size: f.size,
            p: 0,
            state: 'wait' as const,
            file: f,
            pinnedTarget,
            pinnedGen,
          }
        }),
      ])
      queueMicrotask(() => pumpRef.current())
    },
    [setItems],
  )

  const retry = useCallback(
    (id: number) => {
      const curGen = authGen()
      setItems((list) =>
        list.flatMap((x) => {
          if (x.id !== id) return [x]
          if (x.pinnedGen !== curGen) return []
          return [{ ...x, state: 'wait' as const, p: 0, error: undefined }]
        }),
      )
      queueMicrotask(() => pumpRef.current())
    },
    [setItems],
  )

  const cancel = useCallback(
    (id: number) => {
      setItems((list) => {
        list.find((x) => x.id === id)?.abort?.abort()
        return list.filter((x) => x.id !== id)
      })
      queueMicrotask(() => pumpRef.current())
    },
    [setItems],
  )

  const inFlightCount = items.filter((u) => u.state === 'wait' || u.state === 'going').length

  return {
    items,
    inFlightCount,
    hasInFlight: inFlightCount > 0,
    enqueue,
    retry,
    cancel,
  }
}
