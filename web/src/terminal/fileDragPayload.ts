// Pure per-page signed drag-and-drop payload helpers for dragging remote files
// or folders from the Right-Dock Files explorer into the conversation composer.

export const CORRAL_FILE_DRAG_MIME = 'application/x-corral-file-path'

function makePageDragToken(): string {
  const c = globalThis.crypto
  if (typeof c?.getRandomValues === 'function') {
    const bytes = new Uint8Array(16)
    c.getRandomValues(bytes)
    return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  }
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
}

const PAGE_DRAG_TOKEN = makePageDragToken()

export interface CorralFileDragPayload {
  sessionId: string
  hostId?: number
  fullPath: string
  isDir: boolean
}

interface WireDragPayload extends CorralFileDragPayload {
  v: 1
  token: string
}

export function encodeCorralFileDrag(payload: CorralFileDragPayload): string {
  const wire: WireDragPayload = {
    v: 1,
    token: PAGE_DRAG_TOKEN,
    sessionId: payload.sessionId,
    hostId: typeof payload.hostId === 'number' && payload.hostId > 0 ? payload.hostId : undefined,
    fullPath: payload.fullPath,
    isDir: Boolean(payload.isDir),
  }
  return JSON.stringify(wire)
}

export function decodeCorralFileDrag(
  raw: string | null | undefined,
  expected?: { sessionId?: string; hostId?: number },
): CorralFileDragPayload | null {
  if (!raw || typeof raw !== 'string') return null
  try {
    const parsed = JSON.parse(raw) as Partial<WireDragPayload> | null
    if (!parsed || parsed.v !== 1 || parsed.token !== PAGE_DRAG_TOKEN) return null
    if (typeof parsed.sessionId !== 'string' || !parsed.sessionId) return null
    if (typeof parsed.fullPath !== 'string' || !parsed.fullPath) return null
    if (typeof parsed.isDir !== 'boolean') return null
    const hostId = typeof parsed.hostId === 'number' && Number.isFinite(parsed.hostId) && parsed.hostId > 0 ? parsed.hostId : undefined
    if (expected) {
      if (typeof expected.hostId === 'number' && expected.hostId > 0 && hostId !== undefined) {
        if (hostId !== expected.hostId) return null
      } else if (expected.sessionId && parsed.sessionId !== expected.sessionId) {
        return null
      }
    }
    return {
      sessionId: parsed.sessionId,
      hostId,
      fullPath: parsed.fullPath,
      isDir: parsed.isDir,
    }
  } catch {
    return null
  }
}

export function hasCorralFileDrag(dt: Pick<DataTransfer, 'types'> | null | undefined): boolean {
  if (!dt?.types) return false
  return Array.from(dt.types).includes(CORRAL_FILE_DRAG_MIME)
}

export function writeCorralFileDrag(dt: Pick<DataTransfer, 'setData' | 'effectAllowed'>, payload: CorralFileDragPayload): void {
  dt.setData(CORRAL_FILE_DRAG_MIME, encodeCorralFileDrag(payload))
  dt.setData('text/plain', payload.fullPath)
  try {
    dt.effectAllowed = 'copy'
  } catch {
    /* ignore read-only effectAllowed in test mocks */
  }
}

export function readCorralFileDrag(
  dt: Pick<DataTransfer, 'getData' | 'types'> | null | undefined,
  expected?: { sessionId?: string; hostId?: number },
): CorralFileDragPayload | null {
  if (!dt || !hasCorralFileDrag(dt)) return null
  return decodeCorralFileDrag(dt.getData(CORRAL_FILE_DRAG_MIME), expected)
}
